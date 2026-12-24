import test from "node:test";
import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import {TurnController} from "../ui/controller.mjs";
import {TranscriptionQueue} from "../ui/queue.mjs";
import {Segmenter} from "../ui/segmenter.mjs";

const rate = 16000;
const settle = async () => { for (let i = 0; i < 30; i++) await null; };
const failure = (code, retryAfter) => Object.assign(new Error(code), {code, retryAfter});

// Makes sound from parts of [seconds, level].
function sound(...parts) {
  const out = new Float32Array(Math.round(parts.reduce((n, [s]) => n + s, 0) * rate));
  let at = 0;
  for (const [s, level] of parts) for (const end = at + Math.round(s * rate); at < end; at++) out[at] = at % 2 ? level : -level;
  return out;
}

function split(samples, {block = 320, flush = false, ...options} = {}) {
  const r = {segments: [], starts: [], noises: 0};
  const s = new Segmenter(rate, {onSegment: (x) => r.segments.push(x), onSpeechStart: (at) => r.starts.push(at), onNoise: () => r.noises++, ...options});
  for (let at = 0; at < samples.length; at += block) s.push(samples.subarray(at, at + block));
  if (flush) s.flush();
  return Object.assign(r, {segmenter: s});
}
const near = (a, b, by = 0.05) => assert.ok(Math.abs(a - b) <= by, `${a} is not near ${b}`);

test("silence and steady noise have no speech, and are not kept", () => {
  const r = split(sound([5, 0], [60, 0.006]));
  assert.deepEqual([r.segments, r.starts], [[], []]);
  assert.ok(r.segmenter.frames.length <= 16);
});

test("two sentences are two segments, with the sound from before them", () => {
  const samples = sound([2, 0], [1, 0.1], [1, 0], [2, 0.1], [2, 0]);
  const {segments, starts} = split(samples);
  assert.equal(segments.length, 2);
  near(segments[0].start, 1.7); near(segments[0].end, 3.6); near(segments[1].start, 3.7); near(segments[1].end, 6.6);
  near(starts[0], 1.7);
  for (const s of segments) assert.deepEqual(s.samples, samples.slice(Math.round(s.start * rate), Math.round(s.end * rate)));
});

test("a short dip stays in the sentence, and a click is dropped", () => {
  assert.equal(split(sound([1, 0], [1, 0.1], [0.4, 0], [1, 0.1], [1, 0])).segments.length, 1);
  const r = split(sound([1, 0], [0.1, 0.3], [2, 0]));
  assert.deepEqual([r.segments, r.starts, r.noises], [[], [], 1]);
});

test("70 seconds of sound are cut at quiet places, and nothing is lost or repeated", () => {
  const syllables = Array.from({length: 280}, (_, i) => i === 108 ? [0.25, 0.01] : [0.25, i % 2 ? 0.1 : 0.03]);
  const samples = sound(...syllables).map((x, i) => x * (1 + (i % 977) / 5000));
  const {segments} = split(samples, {flush: true});
  assert.equal(segments.length, 3);
  near(segments[0].end, 27.1, 0.15);
  assert.deepEqual(segments.map((s) => s.more), [true, true, false]);
  const all = segments.flatMap((s) => [...s.samples]);
  assert.equal(all.length, samples.length);
  assert.ok(all.every((x, i) => x === samples[i]));
  for (const s of segments) assert.ok(s.samples.length <= 30 * rate);
});

test("the size of the blocks makes no difference", () => {
  const samples = sound([1, 0.001], [1, 0.1], [1, 0.001], [1.3, 0.1], [1, 0.001]);
  const want = split(samples).segments;
  for (const block of [1, 128, 441, 5000, samples.length]) assert.deepEqual(split(samples, {block}).segments, want);
});

test("flush gives what is there, and reset forgets it", () => {
  const r = split(sound([1, 0], [1, 0.1]), {flush: true});
  assert.equal(r.segments.length, 1);
  r.segmenter.push(sound([1, 0.1])); r.segmenter.reset(); r.segmenter.push(sound([2, 0]));
  assert.equal(r.segments.length, 1);
});

// A queue whose requests and timers are under the test's control.
function queue(options) {
  const r = {asked: [], texts: [], errors: [], full: [], timers: []};
  r.queue = new TranscriptionQueue({
    transcribe: (segment, {signal}) => new Promise((resolve, reject) => { r.asked.push({name: segment.name, resolve, reject, signal}); }),
    onText: (text, segment) => r.texts.push([segment.name, text]), onError: (e) => r.errors.push(e.code), onFull: (f) => r.full.push(f),
    setTimer: (fn, ms) => { r.timers.push({fn, ms}); return r.timers.length; }, clearTimer: () => { r.timers = []; }, ...options,
  });
  r.add = (name, seconds = 1) => r.queue.add({name, start: 0, end: seconds});
  r.tick = async () => { r.timers.shift().fn(); await settle(); };
  return r;
}

test("one request at a time, in order, and no speech is an empty text", async () => {
  const r = queue();
  r.add("a"); r.add("b"); r.add("c"); await settle();
  assert.equal(r.asked.length, 1);
  r.asked[0].resolve(" One. "); await settle();
  r.asked[1].reject(failure("no_speech")); await settle();
  r.asked[2].resolve("Three."); await settle();
  assert.deepEqual([r.texts, r.queue.pending, r.errors], [[["a", "One."], ["b", ""], ["c", "Three."]], 0, []]);
});

test("a busy server is asked again, later each time", async () => {
  const r = queue({attempts: 4});
  r.add("a"); await settle();
  r.asked[0].reject(failure("busy")); await settle();
  assert.equal(r.timers[0].ms, 500); await r.tick();
  r.asked[1].reject(failure("unavailable", 7)); await settle();
  assert.equal(r.timers[0].ms, 7000); await r.tick();
  r.asked[2].resolve("Yes."); await settle();
  assert.deepEqual([r.texts, r.errors], [[["a", "Yes."]], []]);
});

test("a final failure keeps the piece until someone decides", async () => {
  const r = queue({attempts: 2});
  r.add("a"); r.add("b"); await settle();
  r.asked[0].reject(failure("network")); await settle(); await r.tick();
  r.asked[1].reject(failure("network")); await settle();
  assert.deepEqual([r.errors, r.timers.length, r.asked.length], [["network"], 0, 2]);
  r.queue.retry(); await settle();
  r.asked[2].reject(failure("unauthorized")); await settle();
  assert.deepEqual([r.errors, r.timers.length], [["network", "unauthorized"], 0]); // not tried again by itself
  r.queue.skip(); await settle();
  assert.deepEqual([r.texts, r.asked.at(-1).name], [[["a", ""]], "b"]);
});

test("cancel aborts, and a late text is ignored", async () => {
  const r = queue();
  r.add("a"); r.add("b"); await settle();
  r.queue.cancel();
  assert.equal(r.asked[0].signal.aborted, true);
  r.asked[0].resolve("Late."); await settle();
  assert.deepEqual([r.texts, r.queue.pending], [[], 0]);
  r.add("c"); await settle();
  assert.equal(r.asked.at(-1).name, "c");
});

test("the waiting audio is limited", async () => {
  const r = queue({limit: 10});
  assert.deepEqual([r.add("a", 6), r.add("b", 5), r.full], [true, false, [true]]);
  await settle(); r.asked[0].resolve("x"); await settle();
  assert.deepEqual([r.add("c", 5), r.full], [true, [true, false]]);
});

// A controller that hears made-up sound; texts are the answers in order.
function controller(texts, options = {}) {
  const r = {turns: [], partial: [], events: [], asked: 0, slow: null};
  r.turn = new TurnController({sampleRate: rate, queue: {attempts: 1},
    transcribe: async () => {
      const text = texts[r.asked++];
      if (r.slow) await r.slow;
      if (text instanceof Error) throw text;
      return text;
    },
    onTurn: (text) => { r.turns.push(text); r.events.push("turn"); }, onPartial: (t) => r.partial.push(t), onSpeechStart: () => r.events.push("start"),
    onSpeechEnd: (why) => r.events.push(why), onEmpty: () => r.events.push("empty"), onError: (e) => r.events.push(e.code), ...options});
  // Lets the texts arrive after each 20 ms of sound.
  r.hear = async (...parts) => { const s = sound(...parts); for (let at = 0; at < s.length; at += 320) { r.turn.push(s.subarray(at, at + 320)); await settle(); } };
  return r;
}

test("one sentence and silence are one turn", async () => {
  const r = controller(["Run the tests."]);
  await r.hear([1, 0], [1, 0.1], [0.8, 0]); // 0.6 s end the piece, and its text comes at once
  assert.deepEqual([r.turns, r.partial], [[], ["Run the tests."]]);
  await r.hear([0.1, 0]);
  assert.deepEqual([r.turns, r.events, r.turn.open], [["Run the tests."], ["start", "pause", "turn"], false]);
  await r.hear([5, 0]);
  assert.equal(r.turns.length, 1);
});

test("a pause to think is part of the turn", async () => {
  const r = controller(["Take the first file and", "delete it."], {wait: 1.5});
  await r.hear([1, 0.1], [2, 0], [1, 0.1], [2.2, 0]);
  assert.deepEqual([r.turns, r.partial], [["Take the first file and delete it."], ["Take the first file and", "Take the first file and delete it."]]);
});

test("speech that begins in the last moment is part of the turn, and a click is not", async () => {
  const r = controller(["One,", "two."]);
  await r.hear([1, 0.1], [0.75, 0], [1, 0.1], [2, 0]); // 0.15 s after the text
  assert.deepEqual(r.turns, ["One, two."]);
  const click = controller(["One."]);
  await click.hear([1, 0.1], [0.75, 0], [0.1, 0.1], [0.7, 0]);
  assert.deepEqual(click.turns, ["One."]);
});

test("the wait begins when the text comes", async () => {
  const r = controller(["One."]);
  let ready; r.slow = new Promise((resolve) => { ready = resolve; });
  await r.hear([1, 0.1], [3, 0]);
  ready(); await settle();
  await r.hear([0.2, 0]);
  assert.deepEqual(r.turns, []);
  await r.hear([0.1, 0]);
  assert.deepEqual(r.turns, ["One."]);
});

test("the wait can change meanwhile", async () => {
  const r = controller(["One."], {wait: 5});
  await r.hear([1, 0.1], [2, 0]);
  assert.deepEqual(r.turns, []);
  r.turn.wait = 0; await r.hear([0.02, 0]);
  assert.deepEqual(r.turns, ["One."]);
});

test("without end-of-turn detection only finish ends a turn", async () => {
  const r = controller(["One.", "Two."], {automatic: false});
  await r.hear([1, 0.1], [20, 0], [1, 0.1], [20, 0]);
  assert.deepEqual([r.turns, r.turn.text], [[], "One. Two."]);
  r.turn.finish(); await settle();
  assert.deepEqual(r.turns, ["One. Two."]);
});

test("a slow transcription delays the turn, and speech meanwhile belongs to it", async () => {
  const r = controller(["One.", "Two."]);
  let ready; r.slow = new Promise((resolve) => { ready = resolve; });
  await r.hear([1, 0.1], [2, 0], [1, 0.1], [3, 0]);
  assert.deepEqual([r.turns, r.turn.transcribing], [[], true]);
  ready(); await settle(); await r.hear([0.3, 0]);
  assert.deepEqual(r.turns, ["One. Two."]);
});

test("two turns, and noise alone gives none", async () => {
  const r = controller(["One.", "Two.", ""]);
  await r.hear([1, 0.1], [2, 0], [1, 0.1], [2, 0]);
  assert.deepEqual(r.turns, ["One.", "Two."]);
  r.events.length = 0;
  await r.hear([1, 0.1], [3, 0]);
  assert.deepEqual([r.turns.length, r.events], [2, ["start", "pause", "noise", "empty"]]);
});

test("finish and cancel", async () => {
  const r = controller(["One.", "Two."]);
  await r.hear([1, 0.1]);
  r.turn.finish(); await settle();
  assert.deepEqual(r.turns, ["One."]);
  await r.hear([1, 0.1], [0.7, 0]);
  r.turn.cancel(); await r.hear([3, 0]);
  assert.deepEqual([r.turns, r.turn.open], [["One."], false]);
  r.turn.finish(); await settle(); // nothing to end
  assert.equal(r.turns.length, 1);
});

test("a piece that fails holds the turn", async () => {
  const r = controller(["First,", failure("unavailable"), "second."]);
  await r.hear([1, 0.1], [0.8, 0], [1, 0.1], [4, 0]);
  assert.deepEqual([r.turns, r.events.at(-1), r.turn.open], [[], "unavailable", true]);
  r.turn.retry(); await settle(); await r.hear([0.3, 0]);
  assert.deepEqual(r.turns, ["First, second."]);
});

test("the client's own sound is ignored", async () => {
  const r = controller(["One.", "Two."]);
  await r.hear([0.5, 0.1]);
  r.turn.ignore(true);
  await r.hear([3, 0.2]);
  assert.deepEqual([r.turns, r.events, r.asked, r.turn.open], [[], ["start", "ignored"], 0, false]);
  r.turn.ignore(false);
  await r.hear([1, 0], [1, 0.1], [2, 0]);
  assert.deepEqual(r.turns, ["One."]);
});

test("steady noise above the start level becomes the room's noise", () => {
  const r = split(sound([60, 0.02], [1, 0.2], [1, 0.02]));
  assert.equal(r.segments.length, 2); // the noise once, then the speech
  assert.ok(r.segments[0].end < 7);
  near(r.segments[1].start, 59.7);
});

// Reads a 16 kHz mono clip and makes it sound as a microphone at rate would.
function clip(name, rate) {
  const wav = readFileSync(new URL(`../../../testdata/${name}`, import.meta.url));
  const data = wav.indexOf("data") + 8;
  const at = (i) => i * 2 + data + 1 < wav.length ? wav.readInt16LE(data + i * 2) / 32768 : 0;
  return Float32Array.from({length: Math.floor((wav.length - data) / 2 * rate / 16000)}, (_, i) => {
    const x = i * 16000 / rate, n = Math.floor(x);
    return at(n) + (at(n + 1) - at(n)) * (x - n);
  });
}

for (const rate of [44100, 48000]) {
  for (const name of ["en.wav", "ko.wav"]) {
    test(`${name} is speech at ${rate} Hz`, () => {
      const speech = clip(name, rate), quiet = 2 * rate;
      const samples = new Float32Array(speech.length + 2 * quiet);
      samples.set(speech, quiet);
      const segments = [];
      const s = new Segmenter(rate, {onSegment: (x) => segments.push(x)});
      for (let at = 0; at < samples.length; at += 960) s.push(samples.subarray(at, at + 960));
      assert.ok(segments.length >= 1);
      near(segments[0].start, 1.8, 0.3);
      // Everything audible is in some segment.
      const kept = segments.reduce((n, x) => n + x.samples.reduce((a, v) => a + v * v, 0), 0);
      assert.ok(kept / speech.reduce((a, v) => a + v * v, 0) > 0.999);
    });
  }
}

test("short dips do not add up to the end of a turn", async () => {
  const r = controller(["Done."]);
  await r.hear([1, 0.1], [0.4, 0], [1, 0.1], [0.4, 0], [1, 0.1], [0.4, 0], [1, 0.1], [0.8, 0]);
  assert.deepEqual(r.turns, []);
  await r.hear([0.1, 0]);
  assert.deepEqual(r.turns, ["Done."]);
});

test("speech after finish is a turn of its own", async () => {
  const r = controller(["One.", "Two."]);
  let ready; r.slow = new Promise((resolve) => { ready = resolve; });
  await r.hear([1, 0.1]);
  r.turn.finish();
  await r.hear([0.5, 0.1]);
  ready(); await settle();
  assert.deepEqual(r.turns, ["One."]);
  await r.hear([0.5, 0.1], [2, 0]);
  assert.deepEqual(r.turns, ["One.", "Two."]);
});

test("a turn that gets too long ends, and the speech goes on in the next", async () => {
  const r = controller(["a.", "b.", "c.", "d.", "e.", "f."], {longest: 2, segmenter: {longest: 1, look: 0.3}});
  await r.hear([4, 0.1], [2, 0]);
  assert.ok(r.turns.length > 1);
  assert.equal(r.turns.join(" "), r.turns.join(" ").slice(0, r.asked * 3 - 1)); // each piece once
  assert.equal(r.events.filter((e) => e === "pause").length, 1); // a cut is no pause
});

test("ignoring sound ends a turn that has everything", async () => {
  const r = controller(["One."]);
  await r.hear([1, 0.1], [0.8, 0]);
  r.turn.ignore(true);
  assert.deepEqual([r.turns, r.turn.open], [["One."], false]);
});

test("a turn that lost sound says so", async () => {
  const turns = [];
  const r = controller(["One."], {queue: {attempts: 1, limit: 1}, onTurn: (text, turn) => turns.push([text, turn.incomplete])});
  let ready; r.slow = new Promise((resolve) => { ready = resolve; });
  await r.hear([1, 0.1], [0.7, 0], [1, 0.1], [0.7, 0]);
  ready(); await settle(); await r.hear([2, 0]);
  assert.deepEqual(turns, [["One.", true]]);
});

test("retry works without more sound", async () => {
  for (const [last, event] of [["Yes.", "turn"], ["", "empty"], [failure("unauthorized"), "unauthorized"]]) {
    const r = controller([failure("network"), last]);
    await r.hear([1, 0.1]);
    r.turn.finish(); await settle();
    assert.equal(r.events.at(-1), "network");
    r.turn.retry(); r.turn.finish(); await settle();
    assert.equal(r.events.at(-1), event);
    assert.equal(r.turn.open, event === "unauthorized");
  }
});

test("speaking again can retry", async () => {
  const r = controller([failure("network"), "One.", "Two."], {onSpeechStart: () => r.turn.retry()});
  await r.hear([1, 0.1], [1, 0], [1, 0.1], [2, 0]);
  assert.deepEqual(r.turns, ["One. Two."]);
});

test("finish and cancel during a request", async () => {
  const r = controller(["One.", "Two.", "Three."]);
  let ready; r.slow = new Promise((resolve) => { ready = resolve; });
  await r.hear([1, 0.1], [0.8, 0]);
  assert.equal(r.turn.transcribing, true);
  r.turn.cancel();
  await r.hear([1, 0.1], [0.8, 0]);
  r.turn.finish(); r.turn.finish();
  ready(); await settle();
  assert.deepEqual([r.turns, r.turn.open], [["Two."], false]);
});

// Room noise, made up, under the English and then the Korean clip.
const noises = {
  fan(n, random) {
    let last = 0;
    return Float32Array.from({length: n}, () => last = 0.95 * last + 0.05 * random());
  },
  typing(n, random) {
    const out = new Float32Array(n);
    for (let at = 0; at < n; at += Math.round((0.24 + 0.12 * random()) * rate)) {
      for (let i = 0; i < 0.03 * rate && at + i < n; i++) out[at + i] = random() * Math.exp(-i / (0.006 * rate));
    }
    return out;
  },
  music(n) {
    const out = new Float32Array(n), notes = [220, 277, 330, 440, 392, 330];
    for (let k = 0; k * 0.4 * rate < n; k++) {
      for (let i = 0, at = Math.round(k * 0.4 * rate); i < 0.8 * rate && at + i < n; i++) {
        for (const h of [1, 2, 3]) out[at + i] += Math.sin(2 * Math.PI * notes[k % 6] * h * i / rate) / h * Math.exp(-i / (0.35 * rate));
      }
    }
    return out;
  },
};
const loudness = (x) => Math.sqrt(x.reduce((n, v) => n + v * v, 0) / x.length);

// ratio is how many decibels the speech is louder. Loud, lasting noise counts as
// speech until the segmenter knows the room, so that part is not checked.
for (const [name, ratio] of [["fan", 20], ["fan", 10], ["fan", 5], ["typing", 20], ["typing", 10], ["music", 20]]) {
  test(`speech ${ratio} dB above ${name} is two turns' worth, and ends`, () => {
    let seed = 1;
    const random = () => { seed = (seed * 1103515245 + 12345) % 2 ** 31; return seed / 2 ** 30 - 1; };
    const clips = [clip("en.wav", rate), clip("ko.wav", rate)];
    const starts = [6 * rate, 10 * rate + clips[0].length], length = starts[1] + clips[1].length + 4 * rate;
    const noise = noises[name](length, random), quieter = 0.05 / 10 ** (ratio / 20) / loudness(noise);
    const samples = noise.map((x) => x * quieter);
    clips.forEach((speech, k) => {
      const gain = 0.05 / loudness(speech);
      speech.forEach((x, i) => { samples[starts[k] + i] += x * gain; });
    });
    const r = split(samples);
    const found = r.segments.filter((s) => s.end > 5.5);
    assert.equal(found.length, 2);
    clips.forEach((speech, k) => {
      near(found[k].start, starts[k] / rate - 0.3, 0.3);
      near(found[k].end, (starts[k] + speech.length) / rate + 0.4, 0.5);
    });
    assert.equal(r.segmenter.speaking, false);
  });
}

test("discard forgets only the open turn", async () => {
  const r = controller(["One.", "Two.", "Three."]);
  let ready; r.slow = new Promise((resolve) => { ready = resolve; });
  await r.hear([1, 0.1]);
  r.turn.finish(); // waits for its text
  await r.hear([1, 0.1], [0.7, 0], [0.5, 0.1]);
  r.turn.discard();
  assert.equal(r.turn.open, true);
  r.slow = null; ready(); await settle(); await r.hear([3, 0]);
  assert.deepEqual([r.turns, r.asked, r.turn.open], [["One."], 1, false]);
  await r.hear([1, 0.1], [2, 0]);
  assert.deepEqual(r.turns, ["One.", "Two."]);
});

test("discard aborts a request, or a failure, of the open turn", async () => {
  const r = queue();
  r.add("a"); r.add("b"); r.add("c"); await settle();
  r.queue.drop((s) => s.name !== "c"); await settle();
  assert.equal(r.asked[0].signal.aborted, true);
  r.asked[0].resolve("Late."); r.asked[1].reject(failure("unauthorized")); await settle();
  assert.deepEqual([r.asked[1].name, r.errors, r.texts], ["c", ["unauthorized"], []]);
  r.add("d"); r.queue.drop((s) => s.name === "c"); await settle();
  r.asked[2].resolve("Four."); await settle();
  assert.deepEqual([r.texts, r.queue.pending], [[["d", "Four."]], 0]);
});
