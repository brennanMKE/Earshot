// Checks live listening in a real browser, from a file in place of a microphone
// to the text of a turn.
//
//   node scripts/check-ui.mjs <chromium> <base URL> <clip.wav> [word in each turn]...
//
// The base URL is a running server, such as http://127.0.0.1:8090. If it needs a
// token, set EARSHOT_TOKEN. It uses the page's own buttons, then uploads the clip
// with the form. The page is opened through a proxy under /earshot/, to
// show that no path assumes the root. The browser is headless with a temporary
// profile and a fake microphone and keychain, so it causes no system prompts.
import {spawn} from "node:child_process";
import {mkdtempSync, readFileSync, rmSync} from "node:fs";
import http from "node:http";
import {tmpdir} from "node:os";
import {join, resolve} from "node:path";

const [browser, base, clip, ...expected] = process.argv.slice(2);
if (!clip) throw new Error("usage: check-ui.mjs <chromium> <base URL> <clip.wav> [word in each turn]...");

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
  const result = await evaluate(`(${inPage})(${JSON.stringify([process.env.EARSHOT_TOKEN ?? "", Math.max(1, expected.length), readFileSync(clip, "base64")]).slice(1, -1)})`);
  console.log(JSON.stringify(result, null, 2));
  if (result.tracks.some((state) => state !== "ended")) throw new Error("The microphone stayed on.");
  if (!result.locked) throw new Error("Upload and recording stayed available while listening.");
  if (result.refusals.length) throw new Error("The Content-Security-Policy refused something.");
  if (result.problem || result.state) throw new Error(`The page says: ${result.problem || result.state}`);
  if (result.turns.length !== Math.max(1, expected.length)) throw new Error("The number of turns is wrong.");
  expected.forEach((word, i) => {
    if (!result.turns[i].toLowerCase().includes(word)) throw new Error(`Turn ${i + 1} lacks "${word}".`);
  });
  if (!result.upload) throw new Error("The upload gave no transcript.");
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
async function inPage(token, count, clip) {
  const refusals = [], tracks = [], states = [];
  document.addEventListener("securitypolicyviolation", (e) => refusals.push(`${e.violatedDirective} ${e.blockedURI}`));
  const open = navigator.mediaDevices.getUserMedia.bind(navigator.mediaDevices);
  navigator.mediaDevices.getUserMedia = async (options) => {
    const stream = await open(options);
    tracks.push(...stream.getTracks());
    return stream;
  };
  const $ = (id) => document.getElementById(id);
  const until = async (done) => {
    for (let i = 0; i < 400 && !done(); i++) await new Promise((next) => setTimeout(next, 100));
  };
  const began = performance.now();
  new MutationObserver(() => {
    if ($("live-state").textContent) states.push(`${((performance.now() - began) / 1000).toFixed(1)} s ${$("live-state").textContent}`);
  }).observe($("live-state"), {childList: true});
  if ($("token")) $("token").value = token;
  $("listen").click();
  await until(() => $("turns").children.length >= count || $("live-problem").textContent);
  const locked = $("audio").disabled && $("record").disabled && $("language").disabled;
  $("listen").click();
  await until(() => !$("listen").disabled);
  const result = {tracks: tracks.map((track) => track.readyState), refusals, states, locked,
    state: $("live-state").textContent, problem: $("live-problem").textContent,
    turns: [...$("turns").children].map((item) => item.textContent)};

  const files = new DataTransfer();
  files.items.add(new File([Uint8Array.from(atob(clip), (c) => c.charCodeAt(0))], "clip.wav", {type: "audio/wav"}));
  $("audio").files = files.files;
  $("audio").dispatchEvent(new Event("change"));
  $("submit").click();
  await until(() => !$("result").hidden || $("status").hasAttribute("data-error"));
  return {...result, upload: $("text").value, uploadStatus: $("status").textContent};
}
