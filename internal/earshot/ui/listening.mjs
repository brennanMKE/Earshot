// Hands-free listening, apart from the page: joins the microphone, the turn
// controller and the requests to the server, and says what is going on.
import {startCapture} from "./capture.mjs";
import {TurnController} from "./controller.mjs";
import {transcriber} from "./transcribe.mjs";

export class Listening {
  // onChange() follows whenever state, text or failure may have changed.
  // onTurn(text, turn) gives each finished turn. onLost() says that the
  // microphone ended by itself; speech from before that is still transcribed.
  // onFull(full) says whether too much audio waits, so that more is lost.
  // automatic and wait are the turn controller's.
  constructor({endpoint, maxBytes, maxSeconds, automatic = true, wait = 0.25, onChange = () => {}, onTurn = () => {}, onLost = () => {}, onFull = () => {},
    capture = startCapture, connect = transcriber}) {
    Object.assign(this, {endpoint, maxBytes, maxSeconds, automatic, wait, onChange, onTurn, onLost, onFull, capture, connect});
    this.#clear();
  }

  // "off", "starting", "listening", "hearing", "transcribing", "waiting" for
  // more of a turn, or "failed": a piece waits for retry() or discard().
  get state() {
    if (this.starting) return "starting";
    if (!this.controller) return "off";
    if (this.failure) return "failed";
    if (this.controller.segmenter.speaking) return "hearing";
    if (this.controller.transcribing) return "transcribing";
    return this.controller.open ? "waiting" : "listening";
  }

  // Changes when a turn ends, also while listening.
  set({automatic, wait}) {
    Object.assign(this, {automatic, wait});
    if (this.controller) Object.assign(this.controller, {automatic, wait});
  }

  get text() { return this.controller?.text ?? ""; }

  // Whether the microphone is on, or about to be.
  get open() { return Boolean(this.starting || this.microphone); }

  // Rejects if the microphone cannot be used. Call it directly from a click.
  async start({language = "", token = ""} = {}) {
    if (this.state !== "off") return;
    const starting = this.starting = new AbortController();
    this.onChange();
    let microphone;
    try {
      microphone = await this.capture({signal: starting.signal, onBlock: (block) => this.#hear(block), onLost: () => {
        this.#finish();
        this.onLost();
      }});
    } catch (error) {
      if (starting.signal.aborted) return; // stopped meanwhile
      this.#clear();
      this.onChange();
      throw error;
    }
    if (starting.signal.aborted) return microphone.stop();
    this.starting = null;
    this.microphone = microphone;
    const {sampleRate} = microphone;
    this.connection = {endpoint: this.endpoint, sampleRate, language, token};
    this.send = this.connect(this.connection);
    // No piece may be larger than the server takes. A form needs some space too.
    const longest = Math.min(30, this.maxSeconds - 1, (this.maxBytes - 2048) / 2 / sampleRate);
    this.controller = new TurnController({sampleRate, automatic: this.automatic, wait: this.wait, segmenter: {longest},
      transcribe: (segment, options) => this.send(segment, options),
      onPartial: () => this.#changed(),
      onEmpty: () => this.#changed(),
      onError: (error) => {
        this.failure = error;
        this.#changed();
      },
      onFull: this.onFull,
      onTurn: (text, turn) => {
        this.onTurn(text, turn);
        this.#changed();
      }});
    this.shown = "";
    this.onChange();
  }

  // Turns the microphone off. Speech so far still becomes a turn.
  stop() {
    if (this.starting) return this.close();
    this.microphone?.stop();
    this.#finish();
  }

  // Ends the turn without waiting for quiet, and goes on listening.
  finish() {
    this.controller?.finish();
    this.#changed();
  }

  // Forgets what has not become a turn, and goes on listening.
  discard() {
    this.controller?.cancel();
    this.failure = null;
    this.#changed();
  }

  // Tries a failed piece again, with another token if there is one.
  retry(token = this.connection?.token) {
    if (!this.failure) return;
    this.failure = null;
    this.send = this.connect(this.connection = {...this.connection, token});
    this.controller.retry();
    this.#changed();
  }

  // Ends everything at once, and forgets it.
  close() {
    this.starting?.abort();
    this.microphone?.stop();
    this.controller?.cancel();
    this.#clear();
    this.onChange();
  }

  #clear() {
    this.starting = this.microphone = this.controller = this.failure = this.connection = this.send = null;
  }

  #finish() {
    this.microphone = null;
    this.controller?.finish();
    this.#changed();
  }

  #hear(block) {
    if (!this.controller) return;
    this.controller.push(block);
    this.#changed();
  }

  // Calls onChange only if there is something new, as this runs for each block.
  #changed() {
    if (this.controller && !this.microphone && !this.controller.open) this.#clear();
    const now = `${this.state} ${this.open} ${this.text}`;
    if (now === this.shown) return;
    this.shown = now;
    this.onChange();
  }
}
