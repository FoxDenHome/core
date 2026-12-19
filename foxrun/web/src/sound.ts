// The soundtrack and the sound effects, all synthesised. The music has five
// levels: each stage of a run adds a layer (kick, claps and hats, lead, ...),
// and its tempo follows the fox's cruise speed.

import { clamp, pick } from './util';

interface Chord {
  root: number;
  notes: readonly number[];
}

const PROG: readonly Chord[] = [
  { root: 33, notes: [57, 60, 64] }, // Am
  { root: 29, notes: [53, 57, 60] }, // F
  { root: 36, notes: [55, 60, 64] }, // C
  { root: 31, notes: [55, 59, 62] }, // G
];
const SCALE = [57, 60, 62, 64, 67, 69, 72, 74, 76, 79, 81, 84]; // A minor pentatonic
const RHYTHMS = [
  [1, 0, 0, 1, 0, 0, 1, 0, 0, 0, 1, 0, 1, 0, 0, 0],
  [1, 0, 1, 0, 0, 1, 0, 0, 1, 0, 0, 1, 0, 0, 1, 0],
  [1, 0, 0, 0, 1, 0, 0, 1, 0, 0, 1, 0, 0, 1, 0, 0],
  [0, 0, 1, 0, 1, 0, 0, 1, 0, 1, 0, 0, 1, 0, 1, 0],
  [1, 0, 0, 1, 0, 0, 1, 0, 1, 0, 0, 1, 0, 0, 1, 0],
];
const ARP = [0, 1, 2, 1, 2, 0, 1, 2, 0, 2, 1, 2, 0, 1, 2, 1];
const PENTA = [69, 72, 74, 76, 79, 81, 84, 86, 88, 91, 93, 96];
const mtof = (m: number): number => 440 * Math.pow(2, (m - 69) / 12);

interface Note {
  n: number;
  len: number;
}

interface NoiseHit {
  type?: BiquadFilterType;
  freq?: number;
  freqTo?: number;
  q?: number;
  peak: number;
  dur: number;
  dest?: AudioNode;
  attack?: number;
}

export class Sound {
  readonly ac: AudioContext | null;
  muted: boolean;
  bpm = 128;
  /** The music's level (0..5) now, and the one it is heading for. */
  level = 0;
  target = 0;
  private riseBar = -1;

  // The mixer. Only there with an AudioContext: every method checks `ac` first.
  private out!: GainNode;
  private muffle!: BiquadFilterNode;
  private mix!: GainNode;
  private drums!: GainNode;
  private duck!: GainNode;
  private verb!: ConvolverNode;
  private delay!: DelayNode;
  private sfx!: GainNode;
  private noise!: AudioBuffer;

  private chord: Chord = PROG[0];
  private motif: (Note | null)[] = [];
  private step = 0;
  private nextT = 0;
  private timer = 0;

  constructor(muted: boolean) {
    const AC: typeof AudioContext | undefined =
      window.AudioContext ?? (window as unknown as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext;
    this.ac = AC ? new AC() : null;
    this.muted = muted;
    if (!this.ac) return;
    const ac = this.ac;

    const comp = ac.createDynamicsCompressor();
    comp.threshold.value = -14;
    comp.knee.value = 8;
    comp.ratio.value = 4;
    comp.attack.value = 0.003;
    comp.release.value = 0.15;
    comp.connect(ac.destination);
    this.out = this.gain(muted ? 0 : 0.55, comp);

    // Dying muffles the music (not the sound effects).
    this.muffle = ac.createBiquadFilter();
    this.muffle.type = 'lowpass';
    this.muffle.frequency.value = 18000;
    this.muffle.connect(this.out);
    this.mix = this.gain(1, this.muffle);
    this.drums = this.gain(1, this.mix);
    this.duck = this.gain(1, this.mix); // sidechained to the kick

    this.verb = ac.createConvolver();
    this.verb.buffer = this.impulse(2.4, 3);
    this.verb.connect(this.gain(0.3, this.mix));

    this.delay = ac.createDelay(2);
    this.delay.delayTime.value = (60 / this.bpm / 4) * 3;
    const fbLp = ac.createBiquadFilter();
    fbLp.type = 'lowpass';
    fbLp.frequency.value = 3000;
    this.delay.connect(fbLp);
    fbLp.connect(this.gain(0.35, this.delay));
    fbLp.connect(this.gain(0.35, this.duck, this.verb));

    this.sfx = this.gain(0.85, this.out);

    const len = ac.sampleRate * 2;
    this.noise = ac.createBuffer(1, len, ac.sampleRate);
    const d = this.noise.getChannelData(0);
    for (let i = 0; i < len; i++) d[i] = Math.random() * 2 - 1;

    this.motif = this.makeMotif();
    this.nextT = ac.currentTime + 0.1;
    this.timer = window.setInterval(() => this.tick(), 25);
  }

  // --- building blocks

  private get a(): AudioContext {
    return this.ac as AudioContext;
  }

  private gain(v: number, ...dests: AudioNode[]): GainNode {
    const g = this.a.createGain();
    g.gain.value = v;
    for (const d of dests) g.connect(d);
    return g;
  }

  private impulse(sec: number, decay: number): AudioBuffer {
    const ac = this.a;
    const len = Math.floor(ac.sampleRate * sec);
    const buf = ac.createBuffer(2, len, ac.sampleRate);
    for (let c = 0; c < 2; c++) {
      const d = buf.getChannelData(c);
      for (let i = 0; i < len; i++) d[i] = (Math.random() * 2 - 1) * Math.pow(1 - i / len, decay);
    }
    return buf;
  }

  private voice(type: OscillatorType, freq: number, t: number, stop: number, dest: AudioNode, detune = 0): OscillatorNode {
    const o = this.a.createOscillator();
    o.type = type;
    o.frequency.value = freq;
    o.detune.value = detune;
    o.connect(dest);
    o.start(t);
    o.stop(stop);
    return o;
  }

  private lowpass(freq: number, q = 0.7): BiquadFilterNode {
    const f = this.a.createBiquadFilter();
    f.type = 'lowpass';
    f.frequency.value = freq;
    f.Q.value = q;
    return f;
  }

  private noiseHit(t: number, { type = 'highpass', freq = 7000, freqTo, q = 1, peak, dur, dest, attack = 0 }: NoiseHit): GainNode {
    const ac = this.a;
    const src = ac.createBufferSource();
    src.buffer = this.noise;
    src.loop = true;
    const f = ac.createBiquadFilter();
    f.type = type;
    f.Q.value = q;
    f.frequency.setValueAtTime(freq, t);
    if (freqTo) f.frequency.exponentialRampToValueAtTime(freqTo, t + dur);
    const g = ac.createGain();
    if (attack) {
      g.gain.setValueAtTime(0.0001, t);
      g.gain.exponentialRampToValueAtTime(peak, t + attack);
      g.gain.setValueAtTime(peak, t + dur - 0.01);
      g.gain.linearRampToValueAtTime(0, t + dur);
    } else {
      g.gain.setValueAtTime(peak, t);
      g.gain.exponentialRampToValueAtTime(0.0005, t + dur);
    }
    src.connect(f);
    f.connect(g);
    g.connect(dest ?? this.drums);
    src.start(t, Math.random() * 1.5);
    src.stop(t + dur + 0.05);
    return g;
  }

  // --- the sequencer

  private makeMotif(): (Note | null)[] {
    const out = Array.from({ length: 32 }, (): Note | null => null);
    let deg = 5 + Math.floor(Math.random() * 3);
    const hook = pick(RHYTHMS);
    for (let b = 0; b < 2; b++) {
      const r = b === 0 || Math.random() < 0.5 ? hook : pick(RHYTHMS);
      for (let s = 0; s < 16; s++) {
        if (!r[s]) continue;
        deg = clamp(deg + pick([-2, -1, -1, 0, 1, 1, 2, 3]), 3, SCALE.length - 1);
        out[b * 16 + s] = { n: SCALE[deg] + 12, len: 1 };
      }
    }
    let last: Note | null = null;
    for (let i = 0; i < 32; i++) {
      const o = out[i];
      if (o) last = o;
      else if (last && last.len < 3) last.len++;
    }
    return out;
  }

  private tick(): void {
    const ac = this.a;
    if (ac.state !== 'running') return;
    if (this.nextT < ac.currentTime) this.nextT = ac.currentTime + 0.05;
    while (this.nextT < ac.currentTime + 0.2) {
      this.schedule(this.step, this.nextT);
      this.nextT += 60 / this.bpm / 4;
      this.step++;
    }
  }

  private schedule(step: number, t: number): void {
    const s = step % 16;
    const bar = Math.floor(step / 16);
    const sx = 60 / this.bpm / 4;
    if (s === 0) this.barStart(bar, t, sx);
    const L = this.level;
    const ch = this.chord;

    if (L >= 1 && s % 4 === 0) this.kick(t, sx * 4);
    if (L >= 2 && (s === 4 || s === 12)) this.clap(t);
    if (L >= 4 && bar % 8 === 7 && s >= 8 && (s % 2 === 0 || s >= 12)) this.snare(t, 0.12 + (s - 8) * 0.03);
    if (L >= 2) {
      if (s % 4 === 2) this.hat(t, L >= 3, L >= 3 ? 0.07 : 0.1);
      else if (L >= 3 && s % 2 === 1) this.hat(t, false, 0.035);
      else if (L >= 4) this.hat(t, false, 0.02);
    }

    if (L >= 4) this.bass(ch.root + (s % 4 === 2 ? 12 : 0), t, sx * 0.85, L);
    else if (L >= 1 && s % 2 === 0) this.bass(ch.root + (s % 4 === 2 ? 12 : 0), t, sx * 1.7, L);

    const every = L >= 2 ? 1 : 2;
    if (s % every === 0) {
      const up = L >= 3 && Math.floor(s / 4) % 2 ? 12 : 0;
      this.arp(ch.notes[ARP[s]] + 12 + up, t, L);
    }

    if (L >= 3) {
      const m = this.motif[(bar % 2) * 16 + s];
      if (m) {
        this.lead(m.n, t, m.len * sx);
        // The last stage adds a soft glassy echo of the hook an octave up.
        if (L >= 5 && bar % 4 >= 2) this.shimmer(m.n + 12, t, m.len * sx);
      }
    }
  }

  private barStart(bar: number, t: number, sx: number): void {
    this.chord = PROG[bar % PROG.length];
    this.delay.delayTime.setTargetAtTime(sx * 3, t, 0.05);
    if (bar % 8 === 0) this.motif = this.makeMotif();
    // Level changes land on a bar line: a bar of riser, then the drop.
    if (this.target > this.level) {
      if (this.riseBar < 0) {
        this.riseBar = bar;
        this.riser(t, sx * 16);
      } else if (bar > this.riseBar) {
        this.level = this.target;
        this.riseBar = -1;
        this.crash(t);
      }
    }
    this.pad(this.chord.notes, t, sx * 16, this.level);
  }

  // --- instruments

  private kick(t: number, beat: number): void {
    const g = this.gain(0, this.drums);
    g.gain.setValueAtTime(1, t);
    g.gain.exponentialRampToValueAtTime(0.001, t + 0.42);
    const o = this.voice('sine', 150, t, t + 0.45, g);
    o.frequency.setValueAtTime(150, t);
    o.frequency.exponentialRampToValueAtTime(44, t + 0.11);
    this.noiseHit(t, { freq: 3500, peak: 0.25, dur: 0.015, dest: this.drums });
    const d = this.duck.gain;
    d.setValueAtTime(0.25, t);
    d.linearRampToValueAtTime(1, t + beat * 0.6);
  }

  private clap(t: number): void {
    for (const dt of [0, 0.011, 0.022]) this.noiseHit(t + dt, { type: 'bandpass', freq: 1400, q: 1.1, peak: 0.5, dur: 0.025 });
    const tail = this.noiseHit(t + 0.033, { type: 'bandpass', freq: 1300, q: 0.9, peak: 0.4, dur: 0.2 });
    tail.connect(this.verb);
  }

  private snare(t: number, peak: number): void {
    this.noiseHit(t, { type: 'bandpass', freq: 2200, q: 0.8, peak, dur: 0.12 });
    const g = this.gain(0, this.drums);
    g.gain.setValueAtTime(peak * 0.8, t);
    g.gain.exponentialRampToValueAtTime(0.001, t + 0.1);
    const o = this.voice('triangle', 210, t, t + 0.12, g);
    o.frequency.exponentialRampToValueAtTime(150, t + 0.1);
  }

  private hat(t: number, open: boolean, peak: number): void {
    this.noiseHit(t, { freq: 8500, peak, dur: open ? 0.22 : 0.045 });
  }

  private crash(t: number): void {
    const g = this.noiseHit(t, { freq: 4500, peak: 0.22, dur: 1.8 });
    g.connect(this.verb);
  }

  private riser(t: number, dur: number): void {
    this.noiseHit(t, { type: 'bandpass', freq: 300, freqTo: 9000, q: 3, peak: 0.3, dur, attack: dur * 0.95, dest: this.mix });
    const g = this.gain(0, this.mix);
    g.gain.setValueAtTime(0.0001, t);
    g.gain.exponentialRampToValueAtTime(0.05, t + dur * 0.95);
    g.gain.linearRampToValueAtTime(0, t + dur);
    const o = this.voice('sawtooth', mtof(45), t, t + dur, g);
    o.frequency.exponentialRampToValueAtTime(mtof(69), t + dur);
  }

  private bass(n: number, t: number, len: number, L: number): void {
    const f = this.lowpass(0, 4);
    f.frequency.setValueAtTime(500 + 350 * L, t);
    f.frequency.exponentialRampToValueAtTime(150, t + len + 0.03);
    const g = this.gain(0, this.duck);
    g.gain.setValueAtTime(0, t);
    g.gain.linearRampToValueAtTime(0.2, t + 0.004);
    g.gain.setValueAtTime(0.2, t + len * 0.8);
    g.gain.linearRampToValueAtTime(0, t + len);
    f.connect(g);
    const end = t + len + 0.02;
    this.voice('sawtooth', mtof(n), t, end, f, -8);
    this.voice('sawtooth', mtof(n), t, end, f, 8);
    this.voice('sine', mtof(n), t, end, g);
  }

  private pad(notes: readonly number[], t: number, len: number, L: number): void {
    const f = this.lowpass(L === 0 ? 700 : 900 + 450 * L, 0.8);
    const g = this.gain(0, this.duck, this.verb);
    g.gain.setValueAtTime(0, t);
    g.gain.linearRampToValueAtTime(0.03, t + 0.04);
    g.gain.setValueAtTime(0.03, t + len);
    g.gain.linearRampToValueAtTime(0, t + len + 0.25);
    f.connect(g);
    for (const n of notes) {
      for (const det of [-11, 0, 11]) this.voice('sawtooth', mtof(n), t, t + len + 0.3, f, det);
    }
  }

  private arp(n: number, t: number, L: number): void {
    const f = this.lowpass(L === 0 ? 1600 : 2400 + 500 * L, 2);
    const g = this.gain(0, this.duck, this.delay, this.verb);
    const peak = L === 0 ? 0.05 : 0.055;
    g.gain.setValueAtTime(0, t);
    g.gain.linearRampToValueAtTime(peak, t + 0.003);
    g.gain.exponentialRampToValueAtTime(0.0008, t + 0.2);
    f.connect(g);
    this.voice('square', mtof(n), t, t + 0.22, f);
    this.voice('sawtooth', mtof(n) * 2, t, t + 0.22, f, 5);
  }

  private lead(n: number, t: number, len: number): void {
    const f = this.lowpass(3400, 1.5);
    const g = this.gain(0, this.mix, this.delay, this.verb);
    g.gain.setValueAtTime(0, t);
    g.gain.linearRampToValueAtTime(0.06, t + 0.01);
    g.gain.setValueAtTime(0.06, t + len);
    g.gain.linearRampToValueAtTime(0, t + len + 0.08);
    f.connect(g);
    const lfo = this.a.createOscillator();
    lfo.frequency.value = 5.5;
    const depth = this.gain(0);
    depth.gain.setValueAtTime(0, t);
    depth.gain.linearRampToValueAtTime(12, t + Math.min(0.3, len));
    lfo.connect(depth);
    lfo.start(t);
    lfo.stop(t + len + 0.1);
    for (const det of [-12, 12]) {
      const o = this.voice('sawtooth', mtof(n), t, t + len + 0.1, f, det);
      depth.connect(o.detune);
    }
  }

  private shimmer(n: number, t: number, len: number): void {
    const f = this.lowpass(4500, 0.5);
    const g = this.gain(0, this.duck, this.delay, this.verb);
    g.gain.setValueAtTime(0, t);
    g.gain.linearRampToValueAtTime(0.035, t + 0.02);
    g.gain.exponentialRampToValueAtTime(0.004, t + len + 0.25);
    g.gain.linearRampToValueAtTime(0, t + len + 0.3);
    f.connect(g);
    this.voice('triangle', mtof(n), t, t + len + 0.32, f, -4);
    this.voice('sine', mtof(n) * 2, t, t + len + 0.32, this.gain(0.3, f), 4);
  }

  private bell(n: number, t: number, peak = 0.1): void {
    const g = this.gain(0, this.sfx, this.verb);
    g.gain.setValueAtTime(0, t);
    g.gain.linearRampToValueAtTime(peak, t + 0.003);
    g.gain.exponentialRampToValueAtTime(0.0005, t + 0.5);
    for (const [mul, amp] of [
      [1, 1],
      [2.01, 0.4],
      [3.99, 0.15],
    ] as const) {
      this.voice('sine', mtof(n) * mul, t, t + 0.55, this.gain(amp, g));
    }
  }

  private sweep(from: number, to: number, dur: number, peak: number, type: OscillatorType = 'sine'): void {
    const t = this.a.currentTime;
    const g = this.gain(0, this.sfx);
    g.gain.setValueAtTime(peak, t);
    g.gain.exponentialRampToValueAtTime(0.0005, t + dur);
    const o = this.voice(type, from, t, t + dur + 0.05, g);
    o.frequency.exponentialRampToValueAtTime(to, t + dur);
  }

  // --- game events

  /** Sound effects play: there is audio, running, and not muted. */
  private ok(): this is { ac: AudioContext } {
    return !!this.ac && this.ac.state === 'running' && !this.muted;
  }

  /** The current beat's pulse, 1 on the beat fading to 0. */
  beat(): number {
    return this.ac ? Math.pow(1 - ((this.ac.currentTime * this.bpm) / 60) % 1, 3) : 0;
  }

  pickup(combo: number): void {
    if (this.ok()) this.bell(PENTA[Math.min(combo - 1, PENTA.length - 1)], this.ac.currentTime);
  }

  jump(second: boolean): void {
    if (!this.ok()) return;
    if (second) this.sweep(500, 1100, 0.14, 0.05, 'triangle');
    else this.sweep(260, 560, 0.12, 0.06, 'triangle');
  }

  dash(): void {
    if (this.ok()) this.noiseHit(this.ac.currentTime, { type: 'bandpass', freq: 600, freqTo: 6000, q: 2, peak: 0.4, dur: 0.3, dest: this.sfx });
  }

  boost(): void {
    if (!this.ok()) return;
    this.sweep(300, 1800, 0.18, 0.05, 'square');
    this.noiseHit(this.ac.currentTime, { type: 'bandpass', freq: 2000, freqTo: 8000, q: 1, peak: 0.15, dur: 0.2, dest: this.sfx });
  }

  whoosh(): void {
    if (this.ok()) this.noiseHit(this.ac.currentTime, { type: 'bandpass', freq: 400, freqTo: 3000, q: 1.5, peak: 0.25, dur: 0.6, attack: 0.3, dest: this.sfx });
  }

  bonk(): void {
    if (this.ok()) this.sweep(190, 70, 0.12, 0.09, 'triangle');
  }

  smash(): void {
    if (!this.ok()) return;
    const t = this.ac.currentTime;
    this.noiseHit(t, { type: 'lowpass', freq: 3000, freqTo: 200, peak: 0.5, dur: 0.35, dest: this.sfx });
    this.bell(PENTA[8], t, 0.06);
    this.bell(PENTA[10], t + 0.06, 0.05);
  }

  die(): void {
    if (!this.ac) return;
    if (this.ok()) this.sweep(420, 50, 0.9, 0.12, 'sawtooth');
    this.level = 0;
    this.target = 0;
    this.riseBar = -1;
    const t = this.ac.currentTime;
    this.muffle.frequency.cancelScheduledValues(t);
    this.muffle.frequency.setTargetAtTime(420, t, 0.2);
  }

  revive(level: number): void {
    if (!this.ac) return;
    const t = this.ac.currentTime;
    this.muffle.frequency.cancelScheduledValues(t);
    this.muffle.frequency.setTargetAtTime(18000, t, 0.3);
    this.level = level;
    this.target = level;
    this.riseBar = -1;
    this.crash(t + 0.02);
  }

  flag(): void {
    if (!this.ok()) return;
    const t = this.ac.currentTime;
    [0, 2, 4, 7].forEach((i, k) => this.bell(PENTA[i] + 12, t + k * 0.07, 0.07));
  }

  flap(): void {
    if (!this.ok()) return;
    this.noiseHit(this.ac.currentTime, { type: 'bandpass', freq: 1400, freqTo: 350, q: 1.2, peak: 0.22, dur: 0.14, dest: this.sfx });
    this.sweep(330, 520, 0.09, 0.03, 'triangle');
  }

  power(): void {
    if (!this.ok()) return;
    const t = this.ac.currentTime;
    [0, 2, 4, 5, 7, 9].forEach((i, k) => this.bell(PENTA[i], t + k * 0.05, 0.08));
    this.noiseHit(t, { type: 'bandpass', freq: 800, freqTo: 7000, q: 1.5, peak: 0.2, dur: 0.35, dest: this.sfx });
  }

  powerEnd(): void {
    if (!this.ok()) return;
    const t = this.ac.currentTime;
    [7, 4, 2].forEach((i, k) => this.bell(PENTA[i], t + k * 0.06, 0.06));
  }

  /** Someone joined (rising) or left (falling) the room. */
  peer(joined: boolean): void {
    if (!this.ok()) return;
    const t = this.ac.currentTime;
    (joined ? [0, 4] : [4, 0]).forEach((i, k) => this.bell(PENTA[i] + 12, t + k * 0.09, 0.05));
  }

  setMuted(m: boolean): void {
    this.muted = m;
    if (!this.ac) return;
    const t = this.ac.currentTime;
    this.out.gain.cancelScheduledValues(t);
    this.out.gain.setTargetAtTime(m ? 0 : 0.55, t, 0.05);
  }

  suspend(): void {
    void this.ac?.suspend();
  }

  resume(): void {
    if (this.ac && this.ac.state === 'suspended') void this.ac.resume();
  }

  close(): void {
    const ac = this.ac;
    if (!ac) return;
    clearInterval(this.timer);
    this.out.gain.setTargetAtTime(0, ac.currentTime, 0.1);
    setTimeout(() => void ac.close(), 600);
  }
}
