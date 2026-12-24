// Finds out when a person has finished speaking, and gives their words once. It
// joins the segmenter and the queue, and has no browser dependencies.
import {TranscriptionQueue} from "./queue.mjs";
import {Segmenter} from "./segmenter.mjs";

// Words at the end that usually have something after them. Words that often end
// a sentence, such as "on" or "that", are left out.
const more = new Set(["and", "or", "but", "because", "with", "the", "a", "an", "to", "of", "for", "if",
  "um", "uh", "er", "hmm", "그리고", "그런데", "근데", "그래서", "하지만", "그러면", "또", "음", "어", "그", "저", "저기"]);
// Korean verb endings that join a sentence to the next one.
const joining = /(는데|은데|인데|한데|하고|해서|면서|지만|니까|려고|거나)$/;

// Whether a text looks complete. It is only a hint, because speech recognition
// often adds a period to half a sentence.
export function looksFinished(text) {
  text = text.trim();
  if (/[?!？！]["'”’)]*$/.test(text)) return true;
  if (/(,|…|\.\.\.|-|–|—|:)$/.test(text)) return false;
  const last = text.normalize("NFC").toLowerCase().match(/([\p{L}\p{M}'’]+)[^\p{L}\p{M}]*$/u)?.[1];
  if (last && (more.has(last) || joining.test(last))) return false;
  return /[.。]["'”’)]*$/.test(text);
}

export class TurnController {
  // The callbacks:
  //   onSpeechStart()       someone began to speak, or went on
  //   onSpeechEnd(reason)   "pause": the turn may go on; "noise": it was nothing;
  //                         "ignored": see ignore()
  //   onPartial(text)       the turn's text so far
  //   onTurn(text, turn)    the whole text, once for each turn. turn is {start, end,
  //                         incomplete}: times in seconds, and whether sound was
  //                         lost because too much was waiting
  //   onEmpty()             a turn without words
  //   onError(error)        a piece failed; everything waits for retry() or cancel()
  //   onFull(full)          too much audio waits, and more is lost
  // finished(text) says whether a text looks complete, and may give a promise.
  constructor({sampleRate, transcribe, finished = looksFinished, short = 1.2, long = 2.5, longest = 600, segmenter = {}, queue = {},
    onSpeechStart = () => {}, onSpeechEnd = () => {}, onPartial = () => {}, onTurn = () => {}, onEmpty = () => {}, onError = () => {}, onFull = () => {}}) {
    Object.assign(this, {finished, short, long, longest, onSpeechStart, onSpeechEnd, onPartial, onTurn, onEmpty, onError, onFull});
    this.queue = new TranscriptionQueue({...queue, transcribe, onFull: (full) => this.onFull(full), onError: (e) => this.onError(e),
      onText: (text, segment) => this.#text(text, segment)});
    this.segmenter = new Segmenter(sampleRate, {...segmenter,
      onSpeechStart: (at) => {
        this.turn ??= newTurn(at);
        this.onSpeechStart();
      },
      onSegment: (segment) => this.#segment(segment)});
    this.ignored = false;
    this.turn = null; // the one that speech belongs to
    this.closed = []; // earlier ones that only wait for their text
  }

  // Whether there is speech that has not become a turn.
  get open() { return Boolean(this.turn || this.closed.length); }
  get text() { return textOf(this.closed[0] ?? this.turn); }
  get transcribing() { return this.queue.pending > 0; }

  push(block) {
    if (this.ignored) return;
    this.segmenter.push(block);
    this.#check(this.turn);
  }

  // Ends the turn now. Its text follows once everything is transcribed. Speech
  // from here on is a new turn.
  finish() {
    if (!this.turn) return;
    this.segmenter.flush();
    this.#close();
  }

  // Forgets everything that has not become a turn.
  cancel() {
    this.queue.cancel();
    this.segmenter.reset();
    this.turn = null;
    this.closed = [];
  }

  // Forgets only the turn that is still open. Turns that ended by finish(),
  // ignore() or their length still get their text.
  discard() {
    const {turn} = this;
    this.segmenter.reset();
    this.turn = null;
    if (turn) this.queue.drop((segment) => segment.turn === turn);
  }

  retry() { this.queue.retry(); }

  // While on, all sound is ignored, because it is the client's own. Speech that
  // was only half heard is dropped. What came before it is a whole turn, because
  // nothing can follow.
  ignore(on) {
    if (on === this.ignored) return;
    this.ignored = on;
    if (!on) return;
    const speaking = this.segmenter.speaking;
    this.segmenter.reset();
    if (this.turn?.pieces) this.#close();
    else this.turn = null;
    if (speaking) this.onSpeechEnd("ignored");
  }

  #segment(segment) {
    const turn = this.turn ??= newTurn(segment.start);
    turn.end = segment.end;
    turn.wait = turn.question = null;
    turn.pieces++;
    segment.turn = turn;
    if (this.queue.add(segment)) {
      turn.waiting++;
    } else {
      turn.incomplete = true;
    }
    if (!segment.more) this.onSpeechEnd("pause");
    if (segment.end - turn.start >= this.longest && this.turn === turn) this.#close();
  }

  // Takes the turn away from the microphone. It ends when its text is known.
  #close() {
    const {turn} = this;
    if (!turn) return;
    this.turn = null;
    this.closed.push(turn);
    this.#check(turn);
  }

  #text(text, {turn}) {
    turn.waiting--;
    if (text) {
      turn.texts.push(text);
      this.onPartial(textOf(turn));
    }
    this.#check(turn);
  }

  // Ends the turn if everything is known and it has been quiet for long enough.
  #check(turn) {
    if (!turn || turn.waiting) return;
    const closed = this.closed.includes(turn);
    if (!closed && (turn !== this.turn || this.segmenter.speaking)) return; // forgotten, or not over
    const text = textOf(turn);
    if (text && !closed) {
      if (turn.wait === null) return this.#ask(turn);
      if (this.segmenter.silence < turn.wait - 1e-9) return;
    }
    if (closed) this.closed.splice(this.closed.indexOf(turn), 1);
    else this.turn = null;
    if (text) return this.onTurn(text, {start: turn.start, end: turn.end, incomplete: turn.incomplete});
    // It only sounded like speech. Someone may be speaking again by now.
    if (!turn.incomplete && !this.segmenter.speaking) this.onSpeechEnd("noise");
    this.onEmpty();
  }

  async #ask(turn) {
    if (turn.question) return;
    const mine = turn.question = {};
    let done = false;
    try {
      const answer = this.finished(textOf(turn));
      done = answer instanceof Promise ? await answer : answer;
    } catch { /* then it waits for longer */ }
    if (turn.question !== mine) return; // there is more now
    turn.wait = done ? this.short : this.long;
    this.#check(turn);
  }
}

// pieces counts its segments, and waiting those without a text so far. wait is
// how many seconds of quiet end the turn, once that is known, and question
// stands for asking finished().
const newTurn = (at) => ({start: at, end: at, texts: [], pieces: 0, waiting: 0, incomplete: false, wait: null, question: null});
const textOf = (turn) => turn?.texts.join(" ") ?? "";
