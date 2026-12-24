// Checks live listening in a real browser, from a file in place of a microphone
// to the text of a turn.
//
//   node scripts/check-ui.mjs <chromium> <base URL> <clip.wav> [expected word]
//
// The base URL is a running server without a token, such as
// http://127.0.0.1:8090. The page is opened through a proxy under /earshot/, to
// show that no path assumes the root. The browser is headless with a temporary
// profile and a fake microphone and keychain, so it causes no system prompts.
import {spawn} from "node:child_process";
import {mkdtempSync, rmSync} from "node:fs";
import http from "node:http";
import {tmpdir} from "node:os";
import {join, resolve} from "node:path";

const [browser, base, clip, expected] = process.argv.slice(2);
if (!clip) throw new Error("usage: check-ui.mjs <chromium> <base URL> <clip.wav> [expected word]");

const proxy = http.createServer((req, res) => {
  if (!req.url.startsWith("/earshot/")) return res.writeHead(404).end();
  const onward = http.request(new URL(req.url.slice("/earshot".length), base),
    {method: req.method, headers: req.headers}, (answer) => {
      res.writeHead(answer.statusCode, answer.headers);
      answer.pipe(res);
    });
  onward.on("error", () => res.writeHead(502).end());
  req.pipe(onward);
});
await new Promise((done) => proxy.listen(0, "127.0.0.1", done));
const page = `http://127.0.0.1:${proxy.address().port}/earshot/ui/`;

const profile = mkdtempSync(join(tmpdir(), "earshot-ui-"));
const chrome = spawn(browser, ["--headless", "--use-mock-keychain", "--password-store=basic", "--mute-audio",
  "--use-fake-ui-for-media-stream", "--use-fake-device-for-media-stream",
  `--use-file-for-fake-audio-capture=${resolve(clip)}%noloop`, "--remote-debugging-port=0",
  // Its audio sandbox may not read the clip, and gives silence without a word.
  "--disable-features=AudioServiceSandbox,AudioServiceOutOfProcess",
  `--user-data-dir=${profile}`, "--no-first-run", page], {stdio: ["ignore", "ignore", "pipe"]});
const limit = setTimeout(() => {
  console.error("The check took longer than 60 s.");
  chrome.kill("SIGKILL");
  process.exit(1);
}, 60000);

try {
  const port = await new Promise((done, fail) => {
    let log = "";
    chrome.on("error", fail);
    chrome.on("exit", () => fail(new Error(`The browser ended early:\n${log}`)));
    chrome.stderr.on("data", (data) => {
      log += data;
      const match = log.match(/ws:\/\/127\.0\.0\.1:(\d+)/);
      if (match) done(match[1]);
    });
  });
  let target;
  while (!target) {
    const targets = await (await fetch(`http://127.0.0.1:${port}/json`)).json();
    target = targets.find((t) => t.type === "page" && t.url === page);
  }
  const socket = new WebSocket(target.webSocketDebuggerUrl);
  await new Promise((done, fail) => { socket.onopen = done; socket.onerror = fail; });
  const evaluate = (expression) => new Promise((done, fail) => {
    socket.onmessage = ({data}) => {
      const {result, error} = JSON.parse(data);
      const problem = error?.message ?? result.exceptionDetails?.exception?.description;
      if (problem) fail(new Error(problem));
      else done(result.result.value);
    };
    socket.send(JSON.stringify({id: 1, method: "Runtime.evaluate",
      params: {expression, awaitPromise: true, returnByValue: true, userGesture: true}}));
  });
  // The browser lists the page before it has loaded it.
  while (await evaluate("location.href + document.readyState") !== page + "complete") await new Promise((done) => setTimeout(done, 50));
  const result = await evaluate(`(${inPage})()`);
  console.log(JSON.stringify(result, null, 2));
  if (result.tracks.some((state) => state !== "ended")) throw new Error("The microphone stayed on.");
  if (result.refusals.length) throw new Error("The Content-Security-Policy refused something.");
  if (result.blocksAfterStop) throw new Error("Samples came after stop.");
  if (result.turns.length !== 1) throw new Error("The clip should be one turn.");
  if (expected && !result.turns[0].toLowerCase().includes(expected)) throw new Error(`The text lacks "${expected}".`);
  console.log("Live listening works.");
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
} finally {
  clearTimeout(limit);
  chrome.removeAllListeners("exit");
  if (chrome.pid && chrome.exitCode === null) { // it may not have started
    const ended = new Promise((done) => chrome.once("exit", done));
    chrome.kill();
    const force = setTimeout(() => chrome.kill("SIGKILL"), 2000); // it can ignore the first
    await ended;
    clearTimeout(force);
  }
  rmSync(profile, {recursive: true, force: true, maxRetries: 5});
  proxy.close();
  proxy.closeAllConnections();
}

// Runs in the page.
async function inPage() {
  const refusals = [];
  document.addEventListener("securitypolicyviolation", (e) => refusals.push(`${e.violatedDirective} ${e.blockedURI}`));
  const tracks = [];
  const open = navigator.mediaDevices.getUserMedia.bind(navigator.mediaDevices);
  navigator.mediaDevices.getUserMedia = async (options) => {
    const stream = await open(options);
    tracks.push(...stream.getTracks());
    return stream;
  };
  const load = (name) => import(new URL(name, document.baseURI));
  const [{startCapture}, {TurnController}, {transcriber}] =
    await Promise.all(["capture.mjs", "controller.mjs", "transcribe.mjs"].map(load));
  const turns = [], events = [], began = performance.now();
  const note = (name) => events.push(`${((performance.now() - began) / 1000).toFixed(1)} s ${name}`);
  let controller = null, blocks = 0, blockSize = 0;
  const capture = await startCapture({onLost: () => note("lost"), onBlock: (block) => {
    blocks++;
    blockSize = block.length;
    controller?.push(block);
  }});
  await new Promise((done) => {
    controller = new TurnController({sampleRate: capture.sampleRate,
      transcribe: transcriber({endpoint: new URL("../v1/transcribe", document.baseURI), sampleRate: capture.sampleRate}),
      onSpeechStart: () => note("speech"), onSpeechEnd: note, onPartial: (text) => note(`partial: ${text}`),
      onError: (error) => { note(`error ${error.code}`); done(); },
      onTurn: (text) => { note("turn"); turns.push(text); done(); }});
    setTimeout(done, 30000);
  });
  capture.stop();
  const count = blocks;
  await new Promise((done) => setTimeout(done, 200));
  return {sampleRate: capture.sampleRate, blockSize, blocksAfterStop: blocks - count,
    tracks: tracks.map((track) => track.readyState), refusals, events, turns};
}
