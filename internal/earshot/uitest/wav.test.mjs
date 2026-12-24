import test from "node:test";
import assert from "node:assert/strict";
import {encodeWAV} from "../ui/wav.mjs";

test("WAV has a correct header and clipped samples", () => {
  const wav = encodeWAV([new Float32Array([0, 1, -1]), new Float32Array([2, -2])], 48000);
  const view = new DataView(wav.buffer);
  assert.equal(Buffer.from(wav.subarray(0, 4)).toString(), "RIFF");
  assert.equal(Buffer.from(wav.subarray(8, 16)).toString(), "WAVEfmt ");
  assert.equal(view.getUint32(4, true), wav.length - 8);
  assert.equal(view.getUint32(24, true), 48000);
  assert.equal(view.getUint32(28, true), 96000);
  assert.equal(view.getUint32(40, true), 10);
  assert.deepEqual([0, 1, 2, 3, 4].map((i) => view.getInt16(44 + i * 2, true)),
    [0, 32767, -32768, 32767, -32768]);
});
