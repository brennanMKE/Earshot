// Splits live audio into pieces of speech, by loudness alone. Time is counted in
// samples, never by a clock. It has no browser dependencies.

const defaults = {
  frame: 0.02, // seconds of sound that are judged together
  start: 3, // times the noise floor that begin speech
  end: 2, // times the noise floor below which sound is quiet again
  minStart: 0.008, minEnd: 0.005, // the same, in a room without noise
  pause: 0.6, // seconds of quiet that end a segment
  before: 0.3, // seconds kept from before the speech
  shortest: 0.25, // seconds of speech; less is a click
  longest: 30, // seconds; longer speech is cut
  look: 5, // the last seconds in which the quietest frame is the cut
  steady: 5, // seconds of loud sound that hardly changes; that is a machine
};

export class Segmenter {
  // onSpeechStart(at) follows as soon as a sound counts as speech, and
  // onSegment({samples, start, end, more}) when a pause or a cut ends a piece;
  // more says that it was cut and the speech goes on.
  // onNoise() says that a sound which had begun was too short. Times are seconds
  // since the first sample.
  constructor(sampleRate, {onSpeechStart = () => {}, onSegment = () => {}, onNoise = () => {}, ...options} = {}) {
    Object.assign(this, defaults, options, {sampleRate, onSpeechStart, onSegment, onNoise});
    this.size = Math.max(1, Math.round(sampleRate * this.frame));
    this.floor = 0.003;
    this.time = 0; // samples in whole frames so far
    this.partial = new Float32Array(this.size); // a frame that is not full yet
    this.reset();
  }

  // Forgets the sound so far, but not the time and the room's noise.
  reset() {
    this.used = 0;
    this.frames = []; // {samples, level}, from before the speech until now
    this.loud = false;
    this.run = null; // {frames, low, high} of loud sound without a quiet frame
    this.speech = 0; // seconds of loud sound in this segment
    this.quiet = 0; // seconds since then
    this.started = false; // onSpeechStart was called for this segment
    this.sinceSpeech = Infinity; // seconds of quiet since the last speech ended
  }

  get speaking() { return this.started; }

  // Seconds of quiet since someone last spoke; Infinity if nobody has.
  get silence() { return this.started ? this.quiet : this.sinceSpeech; }

  push(block) {
    for (let at = 0; at < block.length;) {
      const n = Math.min(this.size - this.used, block.length - at);
      this.partial.set(block.subarray(at, at + n), this.used);
      this.used += n;
      at += n;
      if (this.used < this.size) return;
      this.used = 0;
      this.#frame(this.partial.slice());
    }
  }

  // Ends an open segment now, without waiting for quiet.
  flush() {
    if (this.used) {
      const rest = this.partial.slice(0, this.used);
      this.used = 0;
      this.#add(rest, rms(rest));
    }
    if (this.started) this.#cut(this.frames.length);
    this.#clear();
  }

  #add(samples, level) {
    this.frames.push({samples, level});
    this.time += samples.length;
  }

  #frame(samples) {
    const level = rms(samples), seconds = this.size / this.sampleRate;
    this.loud = level > (this.loud ? Math.max(this.minEnd, this.floor * this.end) : Math.max(this.minStart, this.floor * this.start));
    // Follow the room's noise: down quickly, up slowly, and very slowly during
    // what may be speech.
    if (!this.loud) this.floor += (level - this.floor) * (level < this.floor ? 0.2 : 0.02);
    else this.floor *= 1 + 0.02 * seconds;
    this.#watch(level);
    this.#add(samples, level);
    if (this.loud) {
      this.speech += seconds;
      this.quiet = 0;
      if (!this.started && this.speech >= this.shortest - 1e-9) {
        this.started = true;
        this.onSpeechStart((this.time - this.#length()) / this.sampleRate);
      }
      if (this.started) this.sinceSpeech = 0;
    } else {
      this.quiet += seconds;
      this.sinceSpeech += seconds;
    }
    if (this.started) {
      if (this.quiet >= this.pause - 1e-9) {
        this.#cut(this.frames.length);
        this.#clear();
      } else if (this.#length() >= this.longest * this.sampleRate) {
        this.#cut(this.#quietest(), true);
      }
      return;
    }
    if (this.speech && this.quiet > this.before) { // a click
      this.speech = 0;
      this.onNoise();
    }
    const keep = Math.round(this.before / this.frame);
    if (!this.speech && this.frames.length > keep) this.frames.splice(0, this.frames.length - keep);
  }

  // Speech has gaps between its syllables, and a fan has none. Sound that stays
  // loud and hardly changes becomes the room's noise.
  #watch(level) {
    if (!this.loud) return void (this.run = null);
    const run = this.run ??= {frames: 0, low: level, high: level};
    run.frames++;
    run.low = Math.min(run.low, level);
    run.high = Math.max(run.high, level);
    if (run.frames * this.frame < this.steady) return;
    if (run.low > run.high / 2) this.floor = Math.max(this.floor, run.low);
    this.run = null;
  }

  #length() { return this.frames.reduce((n, f) => n + f.samples.length, 0); }

  // The number of frames up to the quietest of the last seconds. The search
  // leaves something on both sides.
  #quietest() {
    const from = Math.max(1, this.frames.length - Math.round(this.look / this.frame));
    let best = from;
    for (let i = from; i < this.frames.length - 1; i++) if (this.frames[i].level < this.frames[best].level) best = i;
    return best + 1;
  }

  // Hands out the first frames. The rest stays, so nothing is lost or repeated.
  #cut(count, more = false) {
    const frames = this.frames.splice(0, count);
    const rest = this.#length();
    const samples = new Float32Array(frames.reduce((n, f) => n + f.samples.length, 0));
    let at = 0;
    for (const f of frames) { samples.set(f.samples, at); at += f.samples.length; }
    const end = this.time - rest;
    this.onSegment({samples, start: (end - samples.length) / this.sampleRate, end: end / this.sampleRate, more});
  }

  // Waits for the next segment. The last quiet frames may be the time before it.
  #clear() {
    this.frames = [];
    this.speech = this.quiet = 0;
    this.started = this.loud = false;
    this.run = null;
  }
}

function rms(samples) {
  let sum = 0;
  for (const s of samples) sum += s * s;
  return samples.length ? Math.sqrt(sum / samples.length) : 0;
}
