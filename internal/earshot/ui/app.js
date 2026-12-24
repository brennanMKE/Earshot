import {captureProblem, supported} from "./capture.mjs";
import {Listening} from "./listening.mjs";

const form = document.querySelector("#transcription");
const audio = document.querySelector("#audio");
const token = document.querySelector("#token");
const button = document.querySelector("#submit");
const record = document.querySelector("#record");
const recordHelp = document.querySelector("#record-help");
const preview = document.querySelector("#preview");
const maxBytes = Number(form.dataset.maxBytes);
const maxSeconds = Number(form.dataset.maxSeconds);
const canRecord = window.isSecureContext &&
  typeof navigator.mediaDevices?.getUserMedia === "function" &&
  typeof window.MediaRecorder === "function";
let active = null;
let recordedFile = null;
let previewURL = null;
let awaitingMic = false;
let uploading = false;
let captureRequest = 0;
const status = document.querySelector("#status");
const result = document.querySelector("#result");
const transcript = document.querySelector("#text");
const details = document.querySelector("#details");
const endpoint = new URL("../v1/transcribe", window.location.href);
const languages = typeof Intl.DisplayNames === "function" ?
  new Intl.DisplayNames([navigator.language], {type: "language"}) : null;
const problems = {
  unauthorized: "The access token is missing or invalid.",
  too_large: "That clip exceeds the upload size or duration limit.",
  no_speech: "No speech was detected in that clip.",
  unsupported_media: "Earshot couldn’t decode that audio file.",
  busy: "Earshot is busy. Please try again shortly.",
  unavailable: "Earshot is unavailable. Please try again shortly.",
  network: "Couldn’t reach Earshot. Check your connection and try again.",
};
const language = document.querySelector("#language");
const listen = document.querySelector("#listen");
const done = document.querySelector("#done");
const retry = document.querySelector("#retry");
const discard = document.querySelector("#discard");
const liveState = document.querySelector("#live-state");
const liveProblem = document.querySelector("#live-problem");
const turns = document.querySelector("#turns");
const partial = document.querySelector("#partial");
const automatic = document.querySelector("#automatic");
const wait = document.querySelector("#wait");
const states = {
  off: "", starting: "Allow microphone access to start listening.", listening: "Listening.", hearing: "Hearing speech…",
  transcribing: "Transcribing…", waiting: "Waiting in case there is more…", failed: "Speech is waiting to be transcribed.",
};

function showStatus(message, error = false) {
  status.textContent = message;
  status.hidden = !message;
  status.toggleAttribute("data-error", error);
}

function updateControls() {
  const listening = live.state !== "off";
  audio.disabled = listening || uploading || awaitingMic || Boolean(active);
  record.disabled = listening || uploading || awaitingMic || Boolean(active?.stopping);
  record.textContent = awaitingMic ? "Waiting for microphone…" :
    active ? "Stop recording" : "Record audio";
  button.disabled = listening || uploading || awaitingMic || Boolean(active) ||
    !(recordedFile || audio.files[0]);
  language.disabled = listening;
  // A refused token can be corrected before trying again.
  if (token) token.disabled = listening && live.failure?.code !== "unauthorized";
  updateListening();
}

const live = new Listening({endpoint, maxBytes, maxSeconds, onChange: updateControls,
  onTurn: (text, {incomplete}) => {
    const item = document.createElement("li");
    item.textContent = text + (incomplete ? " (Some speech is missing here.)" : "");
    if (language.value) item.lang = language.value;
    turns.append(item);
    turns.hidden = false;
  },
  onLost: () => { liveProblem.textContent = "The microphone stopped, so listening ended. Check it and start again."; },
  onFull: (full) => {
    liveProblem.textContent = full ? "Too much speech is waiting for Earshot. What you say now is lost." : "";
  }});

// The browser may refuse to keep settings. Then they last as long as the page.
function loadSettings() {
  try {
    automatic.checked = localStorage.getItem("earshot.automatic") !== "false";
    const saved = localStorage.getItem("earshot.wait");
    if ([...wait.options].some(({value}) => value === saved)) wait.value = saved;
  } catch { /* the defaults */ }
}

function applySettings() {
  live.set({automatic: automatic.checked, wait: Number(wait.value)});
  wait.disabled = !automatic.checked;
  document.querySelector("#manual-help").hidden = automatic.checked;
  updateListening();
}

for (const control of [automatic, wait]) {
  control.addEventListener("change", () => {
    try {
      localStorage.setItem("earshot.automatic", automatic.checked);
      localStorage.setItem("earshot.wait", wait.value);
    } catch { /* see above */ }
    applySettings();
  });
}

function updateListening() {
  const {state, failure} = live;
  listen.textContent = live.open ? "Stop listening" : "Start listening";
  // After a stop, the last speech may still need a moment.
  listen.disabled = uploading || awaitingMic || Boolean(active) || (state !== "off" && !live.open);
  done.hidden = !automatic.checked || !["hearing", "transcribing", "waiting"].includes(state) || !live.open;
  discard.hidden = !["hearing", "transcribing", "waiting", "failed"].includes(state);
  retry.hidden = !failure;
  const says = state === "waiting" && !automatic.checked ? "Listening. Select Stop listening when you are done." : states[state];
  if (liveState.textContent !== says) liveState.textContent = says;
  if (failure) {
    liveProblem.textContent = problems[failure.code] ?? "Transcription failed. Try again, or discard this speech.";
    liveProblem.dataset.failure = "";
  } else if ("failure" in liveProblem.dataset) {
    liveProblem.textContent = "";
    delete liveProblem.dataset.failure;
  }
  partial.textContent = live.text;
  partial.hidden = !live.text;
}

listen.addEventListener("click", async () => {
  if (live.open) return live.stop();
  if (token && !token.reportValidity()) return;
  liveProblem.textContent = "";
  try {
    await live.start({language: language.value, token: token?.value.trim()});
  } catch (error) {
    liveProblem.textContent = captureProblem(error);
  }
});
done.addEventListener("click", () => live.finish());
discard.addEventListener("click", () => live.discard());
retry.addEventListener("click", () => {
  if (!token || token.disabled || token.reportValidity()) live.retry(token?.value.trim());
});
loadSettings();
applySettings();
listen.hidden = !supported();
if (!supported()) {
  document.querySelector("#live-help").textContent = window.isSecureContext ?
    "This browser can’t listen live. You can still record or upload a clip." :
    "To talk hands-free, open this page over HTTPS.";
}

function clearRecording() {
  recordedFile = null;
  if (previewURL) {
    URL.revokeObjectURL(previewURL);
    previewURL = null;
  }
  preview.hidden = true;
  preview.removeAttribute("src");
  preview.load();
}

function stopTracks(stream) {
  stream.getTracks().forEach((track) => track.stop());
}

function finishCapture(capture) {
  clearTimeout(capture.timer);
  stopTracks(capture.stream);
  if (active !== capture) return;
  active = null;
  if (capture.error) {
    showStatus(capture.error, true);
  } else if (!capture.bytes) {
    showStatus("No audio was recorded. Try making a longer recording.", true);
  } else {
    const mime = capture.chunks[0].type || capture.recorder.mimeType;
    const extensions = {"audio/webm": "webm", "audio/ogg": "ogg", "audio/mp4": "m4a"};
    const extension = extensions[mime.split(";")[0]] || "audio";
    recordedFile = new File(capture.chunks, "recording." + extension, {type: mime});
    audio.value = "";
    previewURL = URL.createObjectURL(recordedFile);
    preview.src = previewURL;
    preview.hidden = false;
    showStatus("Recording ready. Play it back or select Transcribe.");
  }
  updateControls();
}

function stopCapture(capture) {
  if (active !== capture || capture.stopping) return;
  capture.stopping = true;
  if (capture.recorder.state !== "inactive") capture.recorder.stop();
  updateControls();
}

function createRecorder(stream) {
  const candidates = ["audio/webm;codecs=opus", "audio/mp4", "audio/ogg;codecs=opus"];
  for (const mimeType of candidates) {
    if (!MediaRecorder.isTypeSupported?.(mimeType)) continue;
    try {
      return new MediaRecorder(stream, {mimeType});
    } catch {
      // Try the next supported container or the browser's default.
    }
  }
  return new MediaRecorder(stream);
}

record.hidden = !canRecord;
recordHelp.hidden = canRecord;
recordHelp.textContent = window.isSecureContext ?
  "Recording is unavailable in this browser. You can still upload a file." :
  "To record from your microphone, open this page over HTTPS.";

record.addEventListener("click", async () => {
  if (active) {
    stopCapture(active);
    return;
  }
  if (!canRecord || awaitingMic || uploading) return;
  const request = ++captureRequest;
  let stream;
  awaitingMic = true;
  updateControls();
  showStatus("Allow microphone access to start recording.");
  try {
    stream = await navigator.mediaDevices.getUserMedia({audio: true});
    if (request !== captureRequest) {
      stopTracks(stream);
      return;
    }
    const recorder = createRecorder(stream);
    const capture = {recorder, stream, chunks: [], bytes: 0};
    recorder.addEventListener("dataavailable", ({data}) => {
      if (!data.size || capture.error) return;
      capture.bytes += data.size;
      if (capture.bytes > maxBytes) {
        capture.error = "Recording exceeded the upload size limit. Try a shorter clip.";
        stopCapture(capture);
      } else {
        capture.chunks.push(data);
      }
    });
    recorder.addEventListener("stop", () => finishCapture(capture));
    recorder.addEventListener("error", () => {
      capture.error = "The browser couldn’t finish recording. Try again.";
      finishCapture(capture);
    });
    recorder.start(1000);
    clearRecording();
    active = capture;
    capture.timer = window.setTimeout(() => stopCapture(capture),
      Math.max(250, maxSeconds * 1000 - 300));
    showStatus("Recording… Select Stop recording when you’re done.");
  } catch (error) {
    if (stream) stopTracks(stream);
    if (request === captureRequest) {
      showStatus(error.name === "NotAllowedError" ?
        "Microphone access was blocked. Allow it in your browser’s site settings or upload a file." :
        "Couldn’t start recording. Check your microphone or upload a file.", true);
    }
  } finally {
    if (request === captureRequest) {
      awaitingMic = false;
      updateControls();
    }
  }
});

audio.addEventListener("change", () => {
  if (audio.files[0]) clearRecording();
  showStatus("");
  updateControls();
});

window.addEventListener("pagehide", () => {
  captureRequest++;
  awaitingMic = false;
  if (active) {
    const capture = active;
    active = null;
    clearTimeout(capture.timer);
    stopTracks(capture.stream);
  }
  clearRecording();
  live.close();
  turns.replaceChildren();
  turns.hidden = true;
  liveProblem.textContent = "";
  updateControls();
});

form.addEventListener("submit", async (event) => {
  event.preventDefault();
  const clip = recordedFile || audio.files[0];
  if (!clip || button.disabled) return;

  const data = new FormData(form);
  data.set("file", clip);
  if (!data.get("language")) data.delete("language");
  const headers = {};
  if (token?.value.trim()) headers.Authorization = "Bearer " + token.value.trim();

  uploading = true;
  updateControls();
  button.textContent = "Transcribing…";
  result.hidden = true;
  transcript.value = "";
  showStatus("Uploading " + clip.name + " and waiting for the transcript…");

  try {
    const response = await fetch(endpoint, {
      method: "POST",
      body: data,
      headers,
      cache: "no-store",
      redirect: "error",
    });
    const payload = await response.json().catch(() => null);
    if (!response.ok) {
      showStatus(problems[payload?.error?.code] ??
        "Transcription failed (HTTP " + response.status + ").", true);
      return;
    }
    if (typeof payload?.text !== "string") {
      showStatus("Earshot returned an invalid transcript response.", true);
      return;
    }
    transcript.value = payload.text;
    details.textContent = (languages?.of(payload.language) ?? payload.language) + " · " +
      payload.duration_s.toFixed(1) + " s of audio";
    result.hidden = false;
    showStatus("Transcription complete.");
  } catch {
    showStatus(problems.network, true);
  } finally {
    uploading = false;
    updateControls();
    button.textContent = "Transcribe";
  }
});
