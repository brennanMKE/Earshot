# Hands-free turns in your own app

A person talks without pressing anything, and your app gets their words once they
have finished. Earshot's page at `/ui/` does this, and
[Shotcaller](https://github.com/brennanMKE/Shotcaller) is a complete app that
also speaks its replies.

The browser finds the pauses and sends each piece of speech to Earshot as a
normal clip. The server knows nothing about turns.

## Get the modules

Copy these files from [`internal/earshot/ui/`](../internal/earshot/ui) at a
pinned commit, and note the commit. Keep the [MIT license](../LICENSE) with
them. Send fixes here, not into the copy.

| File | What it does | Needs |
| --- | --- | --- |
| `segmenter.mjs` | finds speech and pauses by loudness | nothing |
| `queue.mjs` | transcribes one piece at a time, in order, with retries | nothing |
| `controller.mjs` | joins both, and decides when a turn is over | the two above |
| `capture.mjs`, `capture-worklet.js` | gets samples from the microphone | a browser, over HTTPS or on localhost |
| `wav.mjs` | turns samples into a WAV file | nothing |

`listening.mjs` and `transcribe.mjs` belong to Earshot's own page, but they are a
good example.

They are files to copy, not an API to load from an Earshot server: it sends no
CORS headers. Send the audio through your own backend, which adds the access
token as [CONTRACT.md](../CONTRACT.md) describes. A token in a page is
readable by everyone who can open the page.

## Example

```js
import {captureProblem, startCapture} from "./capture.mjs";
import {TurnController} from "./controller.mjs";
import {encodeWAV} from "./wav.mjs";

let microphone, controller;

// Call this directly from a click.
export async function listen({onTurn, onProblem, stopReply}) {
  try {
    microphone = await startCapture({
      onBlock: (block) => controller?.push(block),
      onLost: () => { controller.finish(); onProblem("The microphone stopped."); },
    });
  } catch (error) {
    return onProblem(captureProblem(error));
  }
  const {sampleRate} = microphone;
  controller = new TurnController({
    sampleRate,
    transcribe: (segment, {signal}) => transcribe(segment, sampleRate, signal),
    onSpeechStart: stopReply, // the person has more to say
    onTurn: (text, {incomplete}) => {
      if (incomplete) onProblem("Some speech was lost. Please say it again.");
      else onTurn(text);
    },
    onError: (error) => onProblem(`Not transcribed: ${error.code}`), // then controller.retry() or cancel()
  });
}

export function stop() {
  microphone?.stop();
  controller?.finish(); // the last words still become a turn
}

async function transcribe({samples}, sampleRate, signal) {
  const form = new FormData();
  form.set("file", new File([encodeWAV([samples], sampleRate)], "speech.wav", {type: "audio/wav"}));
  let response;
  try {
    response = await fetch("/my-backend/transcribe", {method: "POST", body: form, signal});
  } catch (cause) {
    throw Object.assign(new Error("no connection", {cause}), {code: "network"});
  }
  const body = await response.json().catch(() => null);
  if (response.ok && typeof body?.text === "string") return body.text;
  throw Object.assign(new Error("not transcribed"), {
    code: body?.error?.code ?? "unavailable",
    retryAfter: Number(response.headers.get("Retry-After")) || 0,
  });
}
```

Your backend should pass on Earshot's status, error code and `Retry-After`. The
queue tries `busy`, `unavailable` and `network` again by itself. For
`no_speech` it goes on with the next piece. Every other code goes to `onError`.

## The controller

| Method | Effect |
| --- | --- |
| `push(samples)` | takes a `Float32Array` of mono samples, of any length |
| `finish()` | ends the turn now; `onTurn` follows once its text is known |
| `cancel()` | forgets everything that is not a turn yet |
| `discard()` | forgets only the turn that is still open |
| `retry()` | tries the failed piece again |
| `ignore(on)` | ignores all sound while on; see below |

`open` says whether there is speech that has not become a turn, `text` is the text
so far, and `transcribing` says whether a request is under way.

| Callback | When |
| --- | --- |
| `onSpeechStart()` | someone began to speak, or went on |
| `onSpeechEnd(reason)` | `"pause"`: the turn may go on; `"noise"`: there were no words; `"ignored"`: `ignore(true)` dropped it |
| `onPartial(text)` | the turn has more text |
| `onTurn(text, {start, end, incomplete})` | the turn is over; exactly once for each |
| `onEmpty()` | a turn had no words |
| `onError(error)` | a piece failed; later pieces wait for `retry()` or `cancel()` |
| `onFull(full)` | more than 5 minutes of audio wait, and new speech is lost |

Speech after `finish()` is a new turn, so `onTurn` can come while someone speaks.
If `incomplete` is true, part of the speech was lost: don't act on that text.

## When a turn is over

A pause of 0.6 s ends a piece of speech, which is transcribed at once. When its
text is back, the person has another 0.25 s to go on. If they begin to speak, that
belongs to the same turn. If not, the turn is over. So the time from the last word
to the turn is 0.6 s, the transcription and 0.25 s.

Offer `automatic` and `wait` as settings in your app. Both are also properties of
the controller that you can change while it listens. With `automatic` off, a person
taps to start and taps to stop: call `finish()` then.

| Option | Default | Meaning |
| --- | --- | --- |
| `automatic` | true | whether a pause ends a turn; if not, only `finish()` does |
| `wait` | 0.25 | seconds to go on speaking after the text is back |
| `longest` | 600 | seconds after which a turn ends in any case |
| `segmenter.pause` | 0.6 | quiet that ends a piece |
| `segmenter.longest` | 30 | seconds after which a piece is cut; keep it below the server's limit |

These defaults are estimates. They have been tested with recorded and generated
sound, not yet with people in different rooms. Issue 0006 tracks that.

The segmenter goes by loudness alone. It learns a steady noise, such as a fan,
within about 5 s, and ignores typing. It cannot tell the user from another person
nearby, or from a television. Loud music can join the start of a turn.

## If your app speaks

The microphone hears your app's voice. Echo cancellation helps, but don't rely on
it: it depends on the browser, the speakers and the room, and may not know about
sound from another process.

- **With speakers:** call `ignore(true)` before the app speaks, and
  `ignore(false)` about 0.3 s after it stops. The person cannot interrupt by voice
  then, so offer a button.
- **With a headset:** leave sound on, and stop the reply in `onSpeechStart`. A
  cough does that too. If that matters, wait for `onPartial` instead, which
  takes longer.

`ignore(true)` drops speech that is only half heard. A piece from before it
becomes a turn at once.

## Check it by voice

For each combination of English and Korean, laptop microphone and headset, quiet
room and background noise, say:

1. one short sentence;
2. a sentence with a pause to think in the middle;
3. "yes" or "네" alone;
4. two requests, about 5 s apart;
5. nothing for a minute, with a few clicks, a cough and typing.

Count turns that were cut early, joined by mistake, missed, or made from noise.
Note the time from the last word to the text. Keep the counts, not recordings or
transcripts of people.
