// Sends pieces of speech straight to an Earshot server, for a page that it
// serves. Another app should send them through its own backend instead, which
// keeps the token.
import {encodeWAV} from "./wav.mjs";

// Returns the transcribe function that a TurnController takes. An error has the
// contract's code, or "network", and retryAfter in seconds if the server said.
export function transcriber({endpoint, sampleRate, language = "", token = "", fetch = globalThis.fetch}) {
  return async ({samples}, {signal}) => {
    const form = new FormData();
    form.set("file", new File([encodeWAV([samples], sampleRate)], "speech.wav", {type: "audio/wav"}));
    if (language) form.set("language", language);
    let response;
    try {
      response = await fetch(endpoint, {method: "POST", body: form, signal, cache: "no-store", redirect: "error",
        headers: token ? {Authorization: "Bearer " + token} : {}});
    } catch (error) {
      signal.throwIfAborted();
      throw failure("network", error);
    }
    const body = await response.json().catch(() => null);
    signal.throwIfAborted();
    if (response.ok && typeof body?.text === "string") return body.text;
    // A proxy without a server behind it answers without the contract's code.
    const error = failure(body?.error?.code ?? (response.status >= 502 ? "unavailable" : "bad_response"));
    error.retryAfter = Number(response.headers.get("Retry-After")) || 0;
    throw error;
  };
}

const failure = (code, cause) => Object.assign(new Error(`Transcription failed: ${code}`, {cause}), {code});
