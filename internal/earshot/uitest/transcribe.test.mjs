import test from "node:test";
import assert from "node:assert/strict";
import {transcriber} from "../ui/transcribe.mjs";

const segment = {samples: new Float32Array(480)};
const {signal} = new AbortController();
const ask = (answer, options = {}) => transcriber({endpoint: "http://x/v1/transcribe", sampleRate: 48000, fetch: answer, ...options});
const reply = (status, body, headers) => async () => new Response(typeof body === "string" ? body : JSON.stringify(body), {status, headers});

test("sends a WAV with the language and token, and gives the text", async () => {
  let sent;
  const send = ask(async (url, options) => { sent = {url, ...options}; return Response.json({text: "안녕하세요."}); }, {language: "ko", token: "secret"});
  assert.equal(await send(segment, {signal}), "안녕하세요.");
  assert.equal(sent.headers.Authorization, "Bearer secret");
  assert.equal(sent.body.get("language"), "ko");
  assert.deepEqual([sent.body.get("file").type, sent.body.get("file").size], ["audio/wav", 44 + 960]);
});

test("errors have a code", async () => {
  const code = (status, body, headers) => ask(reply(status, body, headers))(segment, {signal}).catch((e) => [e.code, e.retryAfter]);
  assert.deepEqual(await code(503, {error: {code: "busy"}}, {"Retry-After": "1"}), ["busy", 1]);
  assert.deepEqual(await code(422, {error: {code: "no_speech"}}), ["no_speech", 0]);
  assert.deepEqual(await code(502, "<html>"), ["unavailable", 0]);
  assert.deepEqual(await code(200, "<html>"), ["bad_response", 0]);
  await assert.rejects(ask(async () => { throw new TypeError("fetch failed"); })(segment, {signal}), {code: "network"});
});

test("an aborted request is not a network failure", async () => {
  const abort = new AbortController();
  const asking = ask(async () => { abort.abort(); throw new Error("x"); })(segment, {signal: abort.signal});
  await assert.rejects(asking, {name: "AbortError"});
});
