"""Single-process MLX Whisper worker. Standard output carries responses only."""

import io
import json
import sys
import types
import wave
import zlib
from importlib.metadata import version


def stand_in(name, **attributes):
    """mlx_whisper imports some large packages that only word timestamps and
    downloads need. Earshot uses neither, so it neither loads nor installs them."""
    sys.modules[name] = types.ModuleType(name)
    vars(sys.modules[name]).update(attributes)


stand_in("numba", jit=lambda **_: lambda function: function)
stand_in("scipy", signal=None)
stand_in("huggingface_hub", snapshot_download=None)

import mlx.core as mx
import mlx_whisper
import mlx_whisper.decoding
import numpy as np
from mlx_whisper.transcribe import ModelHolder
from mlx_whisper.tokenizer import LANGUAGES


def compression_ratio(text, original=mlx_whisper.decoding.compression_ratio):
    """Whisper decodes again, up to five times, when text compresses so well that
    it must be a loop. It counts UTF-8 bytes. The letters of Hindi, Thai and other
    alphabets from U+0900 to U+1FFF have three bytes there, of which two hardly
    change, so normal sentences look like loops. Count one byte for each letter."""
    if not any("\u0900" <= letter <= "\u1fff" for letter in text):
        return original(text)
    numbers = {}
    letters = bytes(numbers.setdefault(letter, len(numbers)) & 255 for letter in text)
    return min(original(text), len(letters) / len(zlib.compress(letters)))


mlx_whisper.decoding.compression_ratio = compression_ratio

SAMPLE_RATE = 16000
SILENCE_PEAK = 32
NO_SPEECH_THRESHOLD = 0.6
model = sys.argv[1]
engine = "mlx-whisper " + version("mlx-whisper")
ModelHolder.get_model(model, mx.float16)
if "warm" in sys.argv[2:]:
    # The first inference is slower than the next ones. Do it before anyone waits.
    # Noise, because silence would be a special case for the model.
    mlx_whisper.transcribe(
        np.random.default_rng(0).normal(0, 0.05, SAMPLE_RATE).astype(np.float32),
        path_or_hf_repo=model,
        temperature=0.0,  # one attempt only
        sample_len=8,
        verbose=None,
    )
print(json.dumps({"ready": True, "engine": engine, "languages": sorted(LANGUAGES)}), flush=True)

incoming = sys.stdin.buffer
for line in incoming:
    request = json.loads(line)
    wav = incoming.read(request["size"])
    if len(wav) != request["size"]:
        break
    language = request.get("language")
    if language and language not in LANGUAGES:
        print(json.dumps({"error": "bad_language"}), flush=True)
        continue
    try:
        with wave.open(io.BytesIO(wav), "rb") as normalized:
            # Piped WAV carries a placeholder length. Count received samples.
            pcm = normalized.readframes(normalized.getnframes())
        samples = np.frombuffer(pcm, dtype="<i2")
        duration = len(samples) / SAMPLE_RATE
        if duration > request["max_seconds"]:
            print(json.dumps({"error": "too_large"}), flush=True)
            continue
        if samples.max(initial=0) < SILENCE_PEAK and samples.min(initial=0) > -SILENCE_PEAK:
            print(json.dumps({"error": "no_speech"}), flush=True)
            continue
        audio = samples.astype(np.float32) / 32768.0
        result = mlx_whisper.transcribe(
            audio,
            path_or_hf_repo=model,
            language=language or None,
            initial_prompt=request.get("prompt") or None,
            condition_on_previous_text=False,
            verbose=None,
        )
        segments = [
            {"start": segment["start"], "end": segment["end"], "text": segment["text"]}
            for segment in result["segments"]
            if segment["text"].strip() and segment["no_speech_prob"] < NO_SPEECH_THRESHOLD
        ]
        if segments:
            reply = {
                "text": "".join(segment["text"] for segment in segments).strip(),
                "language": result["language"],
                "duration_s": duration,
                "segments": segments,
                "engine": engine,
            }
        else:
            reply = {"error": "no_speech"}
        print(json.dumps(reply, allow_nan=False), flush=True)
    except Exception:
        print(json.dumps({"error": "unavailable"}), flush=True)
