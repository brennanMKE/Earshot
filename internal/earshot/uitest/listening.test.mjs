import test from "node:test";
import assert from "node:assert/strict";
import {Listening} from "../ui/listening.mjs";

const rate = 16000;
const settle = async () => { for (let i = 0; i < 40; i++) await null; };
const failure = (code) => Object.assign(new Error(code), {code});

// A session with made-up sound; answers are the server's, in order.
function session(answers = [], options = {}) {
  const r = {turns: [], states: [], lost: 0, stopped: 0, tokens: [], lengths: [], hold: null};
  r.live = new Listening({endpoint: "x", maxBytes: 25e6, maxSeconds: 300,
    capture: async ({onBlock, onLost}) => {
      Object.assign(r, {onBlock, onLost});
      return {sampleRate: rate, stop: () => r.stopped++};
    },
    connect: ({token}) => async (segment) => {
      r.tokens.push(token); r.lengths.push(segment.samples.length / rate);
      const answer = answers.shift();
      if (r.hold) await r.hold;
      if (answer instanceof Error) throw answer;
      return answer;
    },
    onChange: () => { if (r.states.at(-1) !== r.live.state) r.states.push(r.live.state); },
    onTurn: (text) => r.turns.push(text), onLost: () => r.lost++, ...options});
  r.hear = async (...parts) => {
    for (const [seconds, level] of parts) for (let i = 0; i < seconds * 50; i++) {
      r.onBlock(Float32Array.from({length: rate / 50}, (_, n) => n % 2 ? level : -level));
      await settle();
    }
  };
  return r;
}

test("turns arrive while it goes on listening", async () => {
  const r = session(["One.", "Two."]);
  await r.live.start();
  await r.hear([1, 0.1], [2, 0], [1, 0.1], [2, 0]);
  assert.deepEqual([r.turns, r.live.state, r.live.open], [["One.", "Two."], "listening", true]);
  assert.deepEqual(r.states.slice(0, 6), ["starting", "listening", "hearing", "transcribing", "waiting", "listening"]);
});

test("stop turns the microphone off, and transcribes what was said", async () => {
  const r = session(["One."]);
  let ready; r.hold = new Promise((done) => { ready = done; });
  await r.live.start();
  await r.hear([1, 0.1]);
  r.live.stop();
  assert.deepEqual([r.stopped, r.live.open, r.live.state], [1, false, "transcribing"]);
  ready(); await settle();
  assert.deepEqual([r.turns, r.live.state], [["One."], "off"]);
  await r.live.start(); r.live.stop(); // nothing was said
  assert.equal(r.live.state, "off");
});

test("a lost microphone keeps the speech", async () => {
  const r = session(["One."]);
  await r.live.start();
  await r.hear([1, 0.1]);
  r.onLost(); await settle();
  assert.deepEqual([r.lost, r.turns, r.live.state], [1, ["One."], "off"]);
});

test("a failure waits for retry, also after stop, and can take a new token", async () => {
  const r = session([failure("unauthorized"), "One."]);
  await r.live.start({token: "old"});
  await r.hear([1, 0.1]);
  r.live.stop(); await settle();
  assert.deepEqual([r.live.state, r.live.failure.code], ["failed", "unauthorized"]);
  r.live.retry("new"); await settle();
  assert.deepEqual([r.turns, r.tokens, r.live.state], [["One."], ["old", "new"], "off"]);
});

test("done and discard", async () => {
  const r = session(["One.", "Two.", failure("bad_response")]);
  await r.live.start();
  await r.hear([1, 0.1]); r.live.finish(); await settle();
  assert.deepEqual([r.turns, r.live.open], [["One."], true]);
  await r.hear([1, 0.1], [0.7, 0]); r.live.discard();
  await r.hear([3, 0]);
  assert.deepEqual([r.turns, r.live.state], [["One."], "listening"]);
  await r.hear([1, 0.1], [0.7, 0]);
  assert.equal(r.live.state, "failed");
  r.live.stop(); r.live.discard();
  assert.equal(r.live.state, "off");
});

test("stopping or closing while permission is pending", async () => {
  let allow;
  const r = session([], {capture: () => new Promise((done) => { allow = done; })});
  let stopped = 0;
  const starting = r.live.start();
  r.live.stop();
  allow({sampleRate: rate, stop: () => stopped++}); await starting;
  assert.deepEqual([stopped, r.live.state], [1, "off"]);
});

test("a microphone that cannot be used is an error, and it can start again", async () => {
  const r = session([], {capture: async () => { throw new DOMException("no", "NotAllowedError"); }});
  await assert.rejects(r.live.start(), {name: "NotAllowedError"});
  assert.equal(r.live.state, "off");
});

test("pieces stay within the server's limits", async () => {
  const r = session(Array(9).fill("x"), {maxSeconds: 4});
  await r.live.start();
  for (let i = 0; i < 20; i++) await r.hear([0.25, 0.1], [0.25, 0.03]);
  r.live.stop(); await settle();
  assert.ok(r.lengths.length >= 3 && r.lengths.every((n) => n <= 3.1), String(r.lengths));
});

test("without end-of-turn detection all speech until stop is one turn", async () => {
  const r = session(["One.", "Two.", "Three."], {automatic: false});
  await r.live.start();
  await r.hear([1, 0.1], [5, 0], [1, 0.1], [5, 0]);
  assert.deepEqual([r.turns, r.live.state, r.live.text], [[], "waiting", "One. Two."]);
  r.live.stop(); await settle();
  assert.deepEqual([r.turns, r.live.state], [["One. Two."], "off"]);
  await r.live.start();
  r.live.set({automatic: true, wait: 0}); // also while listening
  await r.hear([1, 0.1], [0.7, 0]);
  assert.deepEqual(r.turns, ["One. Two.", "Three."]);
});
