import test, {beforeEach, mock} from "node:test";
import assert from "node:assert/strict";
import {captureProblem, startCapture} from "../ui/capture.mjs";

let track, context, node, permission;

beforeEach(() => {
  track = {stopped: false, stop() { this.stopped = true; }};
  node = null;
  permission = Promise.withResolvers();
  globalThis.isSecureContext = true;
  Object.defineProperty(globalThis, "navigator", {configurable: true, value: {
    mediaDevices: {getUserMedia: () => permission.promise}}});
  globalThis.AudioContext = class {
    sampleRate = 48000;
    closed = false;
    audioWorklet = {addModule: async () => {}};
    constructor() { context = this; }
    async resume() {}
    async close() { this.closed = true; }
    createMediaStreamSource() { return {connect() {}}; }
  };
  globalThis.AudioWorkletNode = class {
    port = {};
    constructor() { node = this; }
  };
});

const allow = () => permission.resolve({getTracks: () => [track], getAudioTracks: () => [track]});
const released = () => assert.ok(track.stopped && context.closed);

test("passes blocks on until it is stopped", async () => {
  allow();
  const blocks = [];
  const capture = await startCapture({onBlock: (b) => blocks.push(b)});
  assert.equal(capture.sampleRate, 48000);
  node.port.onmessage({data: "one"});
  capture.stop();
  capture.stop();
  assert.equal(node.port.onmessage, null);
  assert.deepEqual(blocks, ["one"]);
  released();
});

test("stopping while permission is pending releases the microphone", async () => {
  const abort = new AbortController();
  const starting = startCapture({onBlock() {}, signal: abort.signal});
  abort.abort();
  allow();
  await assert.rejects(starting, {name: "AbortError"});
  assert.equal(node, null);
  released();
});

test("a refusal closes the context and is explained", async () => {
  permission.reject(new DOMException("no", "NotAllowedError"));
  const error = await startCapture({onBlock() {}}).catch((e) => e);
  assert.match(captureProblem(error), /blocked/);
  assert.ok(context.closed);
});

test("a microphone that ends is reported once and released", async () => {
  allow();
  let lost = 0;
  await startCapture({onBlock() {}, onLost: () => lost++});
  const {onended} = track;
  onended();
  assert.equal(lost, 1);
  assert.equal(track.onended, null);
  released();
});

test("a microphone that sends nothing counts as lost", async (t) => {
  mock.timers.enable({apis: ["setInterval"]});
  t.after(() => mock.timers.reset());
  allow();
  let lost = 0;
  await startCapture({onBlock() {}, onLost: () => lost++});
  mock.timers.tick(3000);
  node.port.onmessage({data: ""});
  mock.timers.tick(3000);
  assert.equal(lost, 0);
  mock.timers.tick(5000);
  assert.equal(lost, 1);
  released();
});

test("an insecure page is explained", async () => {
  globalThis.isSecureContext = false;
  const error = await startCapture({onBlock() {}}).catch((e) => e);
  assert.match(captureProblem(error), /HTTPS/);
});
