/*
 * fox.run: a fast little endless runner hiding in the rainbow.
 * Double-click the rainbow to play. Everything (art, track, music) is generated here.
 */
(() => {
  'use strict';

  // Same flags, same colours as the rainbow in style.css (outermost band first).
  const FLAGS = [
    { name: 'pride', colors: ['#444444', '#784f17', '#ee2824', '#f46d1d', '#f5f011', '#52bf37', '#2851a9', '#9c158f'] },
    { name: 'non-binary', colors: ['#fff430', '#ffffff', '#9c59d1', '#444444'] },
    { name: 'pan', colors: ['#ff218c', '#ffd800', '#21b1ff'] },
    { name: 'trans', colors: ['#5bcefa', '#f5a9b8', '#ffffff', '#f5a9b8', '#5bcefa'] },
  ];

  // Physics, in world units (the view is ~720 units tall) and seconds.
  const G = 2600; // gravity in the air
  const G_SLOPE = 1700; // gravity along the track: downhill speeds up, uphill slows
  const JUMP_V = 950;
  const DJUMP_V = 850;
  const JUMP_CUT = 420;
  const ACCEL = 900; // auto-run acceleration up to cruise speed
  const DRAG = 0.35; // how fast extra speed bleeds back to cruise
  const MAX_V = 2600;
  const LOOP_MIN = 900;
  const COYOTE = 0.1;
  const BUFFER = 0.13;
  const DASH_T = 0.28;
  const DASH_BOOST = 520;
  const DASH_CD = 0.55; // between dashes
  // Wings: flap to climb, through gaps in firewall pylons, at a fixed speed.
  const WING_G = 1700;
  const FLAP_V = 640;
  const WING_FALL = 900;
  const PYLON_W = 56;
  // Ball: momentum only. No running, just rolling, and jumping.
  const BALL_G = 2300; // gravity along the track
  const BALL_FRIC = 40;
  const BALL_LOSS = BALL_FRIC / BALL_G; // height of momentum lost per unit rolled
  const BALL_SAFE = 70; // the least height of momentum the track leaves the ball
  const BALL_STALL = 60;
  const BALL_R = 21;
  const STEP = 1 / 120;
  const DS = 6; // track sample spacing
  const HB_W = 40;
  const HB_H = 40;
  const FLAG_EVERY = 40;
  // Distance at which each music level (1..5) kicks in.
  const STAGES = [0, 7000, 22000, 45000, 80000];
  const FONT = 'ui-monospace, Menlo, Consolas, "DejaVu Sans Mono", monospace';

  const TAU = Math.PI * 2;
  const clamp = (v, a, b) => (v < a ? a : v > b ? b : v);
  const lerp = (a, b, t) => a + (b - a) * t;
  const rand = (a, b) => a + Math.random() * (b - a);
  const pick = (arr) => arr[Math.floor(Math.random() * arr.length)];
  const angDiff = (a, b) => {
    let d = (a - b) % TAU;
    if (d > Math.PI) d -= TAU;
    if (d < -Math.PI) d += TAU;
    return d;
  };
  const rgb = (h) => [1, 3, 5].map((i) => parseInt(h.slice(i, i + 2), 16));
  const rgbaMemo = new Map();
  const rgba = (h, a) => {
    const k = h + a;
    let v = rgbaMemo.get(k);
    if (v === undefined) rgbaMemo.set(k, (v = `rgba(${rgb(h).join(',')},${a})`));
    return v;
  };
  const bright = (h) => {
    const [r, g, b] = rgb(h);
    return (0.2126 * r + 0.7152 * g + 0.0722 * b) / 255 > 0.3;
  };
  for (const f of FLAGS) f.bright = f.colors.filter(bright);
  const canvas = (w, h) => {
    const c = document.createElement('canvas');
    c.width = Math.max(1, Math.ceil(w));
    c.height = Math.max(1, Math.ceil(h));
    return c;
  };
  // Seeds: the track is generated from a seed, so a run can be played again.
  const SEED_CHARS = '23456789ABCDEFGHJKLMNPQRSTUVWXYZ';
  const randomSeed = () => Array.from({ length: 6 }, () => SEED_CHARS[Math.floor(Math.random() * SEED_CHARS.length)]).join('');
  const normSeed = (s) =>
    String(s || '')
      .toUpperCase()
      .replace(/[^A-Z0-9]/g, '')
      .slice(0, 16);
  const hashSeed = (str) => {
    let h = 1779033703 ^ str.length;
    for (let i = 0; i < str.length; i++) {
      h = Math.imul(h ^ str.charCodeAt(i), 3432918353);
      h = (h << 13) | (h >>> 19);
    }
    h = Math.imul(h ^ (h >>> 16), 2246822507);
    h = Math.imul(h ^ (h >>> 13), 3266489909);
    return (h ^ (h >>> 16)) >>> 0;
  };
  const mulberry32 = (a) => () => {
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
  const cruiseAt = (run) => 650 + 850 * (1 - Math.exp(-Math.max(0, run) / 150000));
  const bpmFor = (cruise) => Math.round(128 + ((cruise - 650) / 850) * 50);
  const store = {
    get(k, def) {
      try {
        const v = localStorage.getItem('foxrun.' + k);
        return v === null ? def : JSON.parse(v);
      } catch {
        return def;
      }
    },
    set(k, v) {
      try {
        localStorage.setItem('foxrun.' + k, JSON.stringify(v));
      } catch {}
    },
  };

  // ---------------------------------------------------------------- audio

  const PROG = [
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
  const mtof = (m) => 440 * Math.pow(2, (m - 69) / 12);

  class Sound {
    constructor(muted) {
      const AC = window.AudioContext || window.webkitAudioContext;
      this.ac = AC ? new AC() : null;
      this.muted = muted;
      if (!this.ac) return;
      const ac = this.ac;
      this.bpm = 128;
      this.level = 0;
      this.target = 0;
      this.riseBar = -1;

      const gain = (v, ...dests) => {
        const g = ac.createGain();
        g.gain.value = v;
        for (const d of dests) g.connect(d);
        return g;
      };
      this.gain = gain;

      const comp = ac.createDynamicsCompressor();
      comp.threshold.value = -14;
      comp.knee.value = 8;
      comp.ratio.value = 4;
      comp.attack.value = 0.003;
      comp.release.value = 0.15;
      comp.connect(ac.destination);
      this.out = gain(muted ? 0 : 0.55, comp);

      // Dying muffles the music (not the sound effects).
      this.muffle = ac.createBiquadFilter();
      this.muffle.type = 'lowpass';
      this.muffle.frequency.value = 18000;
      this.muffle.connect(this.out);
      this.mix = gain(1, this.muffle);
      this.drums = gain(1, this.mix);
      this.duck = gain(1, this.mix); // sidechained to the kick

      this.verb = ac.createConvolver();
      this.verb.buffer = this.impulse(2.4, 3);
      this.verb.connect(gain(0.3, this.mix));

      this.delay = ac.createDelay(2);
      this.delay.delayTime.value = (60 / this.bpm / 4) * 3;
      const fbLp = ac.createBiquadFilter();
      fbLp.type = 'lowpass';
      fbLp.frequency.value = 3000;
      this.delay.connect(fbLp);
      fbLp.connect(gain(0.35, this.delay));
      fbLp.connect(gain(0.35, this.duck, this.verb));

      this.sfx = gain(0.85, this.out);

      const len = ac.sampleRate * 2;
      this.noise = ac.createBuffer(1, len, ac.sampleRate);
      const d = this.noise.getChannelData(0);
      for (let i = 0; i < len; i++) d[i] = Math.random() * 2 - 1;

      this.chord = PROG[0];
      this.motif = this.makeMotif();
      this.step = 0;
      this.nextT = ac.currentTime + 0.1;
      this.timer = setInterval(() => this.tick(), 25);
    }

    impulse(sec, decay) {
      const ac = this.ac;
      const len = Math.floor(ac.sampleRate * sec);
      const buf = ac.createBuffer(2, len, ac.sampleRate);
      for (let c = 0; c < 2; c++) {
        const d = buf.getChannelData(c);
        for (let i = 0; i < len; i++) d[i] = (Math.random() * 2 - 1) * Math.pow(1 - i / len, decay);
      }
      return buf;
    }

    makeMotif() {
      const out = new Array(32).fill(null);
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
      let last = null;
      for (let i = 0; i < 32; i++) {
        if (out[i]) last = out[i];
        else if (last && last.len < 3) last.len++;
      }
      return out;
    }

    tick() {
      const ac = this.ac;
      if (ac.state !== 'running') return;
      if (this.nextT < ac.currentTime) this.nextT = ac.currentTime + 0.05;
      while (this.nextT < ac.currentTime + 0.2) {
        this.schedule(this.step, this.nextT);
        this.nextT += 60 / this.bpm / 4;
        this.step++;
      }
    }

    schedule(step, t) {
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

    barStart(bar, t, sx) {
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

    voice(type, freq, t, stop, dest, detune = 0) {
      const o = this.ac.createOscillator();
      o.type = type;
      o.frequency.value = freq;
      o.detune.value = detune;
      o.connect(dest);
      o.start(t);
      o.stop(stop);
      return o;
    }

    lowpass(freq, q = 0.7) {
      const f = this.ac.createBiquadFilter();
      f.type = 'lowpass';
      f.frequency.value = freq;
      f.Q.value = q;
      return f;
    }

    kick(t, beat) {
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

    noiseHit(t, { type = 'highpass', freq = 7000, freqTo, q = 1, peak, dur, dest, attack = 0 }) {
      const ac = this.ac;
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
      g.connect(dest || this.drums);
      src.start(t, Math.random() * 1.5);
      src.stop(t + dur + 0.05);
      return g;
    }

    clap(t) {
      for (const dt of [0, 0.011, 0.022]) this.noiseHit(t + dt, { type: 'bandpass', freq: 1400, q: 1.1, peak: 0.5, dur: 0.025 });
      const tail = this.noiseHit(t + 0.033, { type: 'bandpass', freq: 1300, q: 0.9, peak: 0.4, dur: 0.2 });
      tail.connect(this.verb);
    }

    snare(t, peak) {
      this.noiseHit(t, { type: 'bandpass', freq: 2200, q: 0.8, peak, dur: 0.12 });
      const g = this.gain(0, this.drums);
      g.gain.setValueAtTime(peak * 0.8, t);
      g.gain.exponentialRampToValueAtTime(0.001, t + 0.1);
      const o = this.voice('triangle', 210, t, t + 0.12, g);
      o.frequency.exponentialRampToValueAtTime(150, t + 0.1);
    }

    hat(t, open, peak) {
      this.noiseHit(t, { freq: 8500, peak, dur: open ? 0.22 : 0.045 });
    }

    crash(t) {
      const g = this.noiseHit(t, { freq: 4500, peak: 0.22, dur: 1.8 });
      g.connect(this.verb);
    }

    riser(t, dur) {
      this.noiseHit(t, { type: 'bandpass', freq: 300, freqTo: 9000, q: 3, peak: 0.3, dur, attack: dur * 0.95, dest: this.mix });
      const g = this.gain(0, this.mix);
      g.gain.setValueAtTime(0.0001, t);
      g.gain.exponentialRampToValueAtTime(0.05, t + dur * 0.95);
      g.gain.linearRampToValueAtTime(0, t + dur);
      const o = this.voice('sawtooth', mtof(45), t, t + dur, g);
      o.frequency.exponentialRampToValueAtTime(mtof(69), t + dur);
    }

    bass(n, t, len, L) {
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

    pad(notes, t, len, L) {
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

    arp(n, t, L) {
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

    lead(n, t, len) {
      const f = this.lowpass(3400, 1.5);
      const g = this.gain(0, this.mix, this.delay, this.verb);
      g.gain.setValueAtTime(0, t);
      g.gain.linearRampToValueAtTime(0.06, t + 0.01);
      g.gain.setValueAtTime(0.06, t + len);
      g.gain.linearRampToValueAtTime(0, t + len + 0.08);
      f.connect(g);
      const lfo = this.ac.createOscillator();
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

    bonk() {
      if (this.ok()) this.sweep(190, 70, 0.12, 0.09, 'triangle');
    }

    shimmer(n, t, len) {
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

    bell(n, t, peak = 0.1) {
      const g = this.gain(0, this.sfx, this.verb);
      g.gain.setValueAtTime(0, t);
      g.gain.linearRampToValueAtTime(peak, t + 0.003);
      g.gain.exponentialRampToValueAtTime(0.0005, t + 0.5);
      for (const [mul, amp] of [
        [1, 1],
        [2.01, 0.4],
        [3.99, 0.15],
      ]) {
        this.voice('sine', mtof(n) * mul, t, t + 0.55, this.gain(amp, g));
      }
    }

    sweep(from, to, dur, peak, type = 'sine') {
      const t = this.ac.currentTime;
      const g = this.gain(0, this.sfx);
      g.gain.setValueAtTime(peak, t);
      g.gain.exponentialRampToValueAtTime(0.0005, t + dur);
      const o = this.voice(type, from, t, t + dur + 0.05, g);
      o.frequency.exponentialRampToValueAtTime(to, t + dur);
    }

    // --- game events
    ok() {
      return this.ac && this.ac.state === 'running' && !this.muted;
    }
    pickup(combo) {
      if (this.ok()) this.bell(PENTA[Math.min(combo - 1, PENTA.length - 1)], this.ac.currentTime);
    }
    jump(second) {
      if (!this.ok()) return;
      if (second) this.sweep(500, 1100, 0.14, 0.05, 'triangle');
      else this.sweep(260, 560, 0.12, 0.06, 'triangle');
    }
    dash() {
      if (this.ok()) this.noiseHit(this.ac.currentTime, { type: 'bandpass', freq: 600, freqTo: 6000, q: 2, peak: 0.4, dur: 0.3, dest: this.sfx });
    }
    boost() {
      if (!this.ok()) return;
      this.sweep(300, 1800, 0.18, 0.05, 'square');
      this.noiseHit(this.ac.currentTime, { type: 'bandpass', freq: 2000, freqTo: 8000, q: 1, peak: 0.15, dur: 0.2, dest: this.sfx });
    }
    whoosh() {
      if (this.ok()) this.noiseHit(this.ac.currentTime, { type: 'bandpass', freq: 400, freqTo: 3000, q: 1.5, peak: 0.25, dur: 0.6, attack: 0.3, dest: this.sfx });
    }
    smash() {
      if (!this.ok()) return;
      const t = this.ac.currentTime;
      this.noiseHit(t, { type: 'lowpass', freq: 3000, freqTo: 200, peak: 0.5, dur: 0.35, dest: this.sfx });
      this.bell(PENTA[8], t, 0.06);
      this.bell(PENTA[10], t + 0.06, 0.05);
    }
    die() {
      if (!this.ac) return;
      if (this.ok()) this.sweep(420, 50, 0.9, 0.12, 'sawtooth');
      this.level = 0;
      this.target = 0;
      this.riseBar = -1;
      const t = this.ac.currentTime;
      this.muffle.frequency.cancelScheduledValues(t);
      this.muffle.frequency.setTargetAtTime(420, t, 0.2);
    }
    revive(level) {
      if (!this.ac) return;
      const t = this.ac.currentTime;
      this.muffle.frequency.cancelScheduledValues(t);
      this.muffle.frequency.setTargetAtTime(18000, t, 0.3);
      this.level = level;
      this.target = level;
      this.riseBar = -1;
      this.crash(t + 0.02);
    }
    flag() {
      if (!this.ok()) return;
      const t = this.ac.currentTime;
      [0, 2, 4, 7].forEach((i, k) => this.bell(PENTA[i] + 12, t + k * 0.07, 0.07));
    }
    flap() {
      if (!this.ok()) return;
      this.noiseHit(this.ac.currentTime, { type: 'bandpass', freq: 1400, freqTo: 350, q: 1.2, peak: 0.22, dur: 0.14, dest: this.sfx });
      this.sweep(330, 520, 0.09, 0.03, 'triangle');
    }
    power() {
      if (!this.ok()) return;
      const t = this.ac.currentTime;
      [0, 2, 4, 5, 7, 9].forEach((i, k) => this.bell(PENTA[i], t + k * 0.05, 0.08));
      this.noiseHit(t, { type: 'bandpass', freq: 800, freqTo: 7000, q: 1.5, peak: 0.2, dur: 0.35, dest: this.sfx });
    }
    powerEnd() {
      if (!this.ok()) return;
      const t = this.ac.currentTime;
      [7, 4, 2].forEach((i, k) => this.bell(PENTA[i], t + k * 0.06, 0.06));
    }
    setMuted(m) {
      this.muted = m;
      if (!this.ac) return;
      const t = this.ac.currentTime;
      this.out.gain.cancelScheduledValues(t);
      this.out.gain.setTargetAtTime(m ? 0 : 0.55, t, 0.05);
    }
    suspend() {
      if (this.ac) this.ac.suspend();
    }
    resume() {
      if (this.ac && this.ac.state === 'suspended') this.ac.resume();
    }
    close() {
      if (!this.ac) return;
      clearInterval(this.timer);
      const ac = this.ac;
      this.out.gain.setTargetAtTime(0, ac.currentTime, 0.1);
      setTimeout(() => ac.close(), 600);
    }
  }

  // ---------------------------------------------------------------- track

  // Index of the last x in the ascending array `xs` (through `ix`, if given) at or before x.
  const search = (xs, x, n, ix) => {
    let lo = 0;
    let hi = n - 1;
    while (hi - lo > 1) {
      const m = (lo + hi) >> 1;
      if (xs[ix ? ix[m] : m] <= x) lo = m;
      else hi = m;
    }
    return lo;
  };

  // One unbroken run of track, sampled every DS units along its length.
  // Points inside loops are flagged; the rest (the "floor") always moves
  // rightwards, so it can be looked up by x for landings.
  // A piece is solid down to the bottom of the world, unless it is `thick`:
  // then it is a floating slab (a fork's upper path) with a tunnel beneath.
  class Piece {
    constructor(x, y, thick = 0) {
      this.xs = [x];
      this.ys = [y];
      this.as = [0];
      this.loop = [false];
      this.floor = [0];
      this.loops = []; // [i0, i1]: the points of each loop, with the floor point either side
      this.boosts = [];
      this.zones = []; // { s0, s1, v }: minimum speed while grounded in [s0, s1]
      this.minY = y;
      this.maxY = y;
      this.h = 0; // heading of the pen while generating
      this.thick = thick;
    }
    get n() {
      return this.xs.length;
    }
    get len() {
      return (this.xs.length - 1) * DS;
    }
    get x0() {
      return this.xs[0];
    }
    get x1() {
      return this.xs[this.xs.length - 1];
    }
    get y1() {
      return this.ys[this.ys.length - 1];
    }
    push(x, y, a, loop) {
      this.xs.push(x);
      this.ys.push(y);
      this.as.push(a);
      this.loop.push(loop);
      if (!loop) this.floor.push(this.xs.length - 1);
      if (y < this.minY) this.minY = y;
      if (y > this.maxY) this.maxY = y;
    }
    at(s) {
      const f = clamp(s / DS, 0, this.n - 1.000001);
      const i = Math.floor(f);
      const t = f - i;
      return {
        x: lerp(this.xs[i], this.xs[i + 1], t),
        y: lerp(this.ys[i], this.ys[i + 1], t),
        a: this.as[i] + angDiff(this.as[i + 1], this.as[i]) * t,
        loop: this.loop[i] || this.loop[i + 1],
      };
    }
    curv(s) {
      const i = clamp(Math.floor(s / DS), 0, this.n - 2);
      return angDiff(this.as[i + 1], this.as[i]) / DS;
    }
    // Index into `floor` of the last floor point at or before x.
    floorIdx(x) {
      return search(this.xs, x, this.floor.length, this.floor);
    }
    floorAt(x) {
      const F = this.floor;
      const xs = this.xs;
      if (x < xs[F[0]] || x > xs[F[F.length - 1]]) return null;
      const lo = this.floorIdx(x);
      const ia = F[lo];
      const ib = F[Math.min(lo + 1, F.length - 1)];
      const dx = xs[ib] - xs[ia];
      const t = dx > 1e-6 ? clamp((x - xs[ia]) / dx, 0, 1) : 0;
      // Across a loop the floor skips the loop: land after it.
      const s = (ib === ia + 1 ? ia + t : ib - 1 + t) * DS;
      return { y: lerp(this.ys[ia], this.ys[ib], t), s, a: lerp(this.as[ia], this.as[ib], t) };
    }
  }

  // A ceiling over the track `under`, solid above the line: a cave's roof, or
  // the underside of a fork's upper path (`slab`, which draws it).
  class Roof {
    constructor(xs, ys, under, slab = null) {
      this.xs = xs;
      this.ys = ys;
      this.under = under;
      this.slab = slab;
      this.x0 = xs[0];
      this.x1 = xs[xs.length - 1];
    }
    idx(x) {
      return search(this.xs, x, this.xs.length);
    }
    at(x) {
      const { xs, ys } = this;
      if (x < this.x0 || x > this.x1) return null;
      const i = this.idx(x);
      const j = Math.min(i + 1, xs.length - 1);
      const dx = xs[j] - xs[i];
      return dx > 1e-6 ? lerp(ys[i], ys[j], (x - xs[i]) / dx) : ys[i];
    }
  }

  // ---------------------------------------------------------------- game

  let game = null;

  class Game {
    constructor() {
      const c = (this.canvas = document.createElement('canvas'));
      c.setAttribute('aria-label', 'fox.run, an endless runner. Press Escape to close.');
      Object.assign(c.style, {
        position: 'fixed',
        left: '0',
        top: '0',
        width: '100vw',
        height: '100vh',
        zIndex: '2147483000',
        background: '#05000c',
        opacity: '0',
        transition: 'opacity 0.6s ease',
        touchAction: 'none',
        userSelect: 'none',
        cursor: 'pointer',
      });
      // Opaque: the page never shows through, and the browser can skip blending it.
      this.ctx = c.getContext('2d', { alpha: false });
      // Scanlines and vignette never change: the browser composites them over
      // the canvas, instead of the game painting them over every pixel each frame.
      const fx = (this.fx = document.createElement('div'));
      Object.assign(fx.style, {
        position: 'fixed',
        left: '0',
        top: '0',
        width: '100vw',
        height: '100vh',
        zIndex: '2147483001',
        pointerEvents: 'none',
        opacity: '0',
        transition: 'opacity 0.6s ease',
      });
      document.body.appendChild(c);
      document.body.appendChild(fx);
      this.prevOverflow = document.documentElement.style.overflow;
      document.documentElement.style.overflow = 'hidden';
      requestAnimationFrame(() => (c.style.opacity = fx.style.opacity = '1'));

      this.best = store.get('best', 0);
      this.sound = new Sound(store.get('muted', false));
      this.flagIdx = 3;
      this.prevFlag = 3;
      this.flagFade = 1;
      this.t = 0;
      this.stars = Array.from({ length: 140 }, () => ({ x: Math.random(), y: Math.random() * 0.62, z: rand(0.2, 1), p: rand(0, TAU) }));
      this.streaks = Array.from({ length: 26 }, () => ({ y: Math.random(), o: Math.random(), l: rand(0.08, 0.25), v: rand(0.8, 1.6) }));
      this.texts = new Map();
      this.res = 1; // render resolution, lowered if frames come too slowly
      this.ivs = [];
      this.perfSkip = 1;
      this.pinned = null; // a seed the player chose, used for every run until cleared
      this.retrySeed = null;
      this.seed = '';
      this.rng = Math.random; // only the title screen's flat track uses this
      this.hits = []; // buttons drawn by the HUD: { id, x0, y0, x1, y1 }
      this.hitDown = null;
      this.seedInput = null;

      this.resize();
      this.reset();
      this.state = 'ready';
      this.stateT = 0;

      this.onResize = () => this.resize();
      this.onKeyDown = (e) => this.keyDown(e);
      this.onKeyUp = (e) => this.keyUp(e);
      this.onPointerDown = (e) => this.pointerDown(e);
      this.onPointerUp = (e) => this.pointerUp(e);
      this.onVisibility = () => document.hidden && this.pause(true);
      this.onBlur = () => this.pause(true);
      this.onContext = (e) => e.preventDefault();
      window.addEventListener('resize', this.onResize);
      window.addEventListener('keydown', this.onKeyDown, true);
      window.addEventListener('keyup', this.onKeyUp, true);
      window.addEventListener('blur', this.onBlur);
      document.addEventListener('visibilitychange', this.onVisibility);
      c.addEventListener('pointerdown', this.onPointerDown);
      c.addEventListener('pointerup', this.onPointerUp);
      c.addEventListener('pointercancel', this.onPointerUp);
      c.addEventListener('contextmenu', this.onContext);

      this.last = performance.now();
      this.acc = 0;
      this.raf = requestAnimationFrame((n) => this.frame(n));
    }

    close() {
      if (this.closing) return;
      this.closing = true;
      this.closeSeed(false);
      this.sound.close();
      window.removeEventListener('resize', this.onResize);
      window.removeEventListener('keydown', this.onKeyDown, true);
      window.removeEventListener('keyup', this.onKeyUp, true);
      window.removeEventListener('blur', this.onBlur);
      document.removeEventListener('visibilitychange', this.onVisibility);
      this.canvas.style.opacity = this.fx.style.opacity = '0';
      setTimeout(() => {
        cancelAnimationFrame(this.raf);
        this.canvas.remove();
        this.fx.remove();
        document.documentElement.style.overflow = this.prevOverflow;
        game = null;
      }, 600);
    }

    resize() {
      this.W = window.innerWidth;
      this.H = window.innerHeight;
      const { W, H } = this;
      this.applyRes();
      // ~720 world units tall, but at least ~900 wide on narrow screens.
      this.baseScale = Math.min(H / 720, W / 900);
      this.zoom = this.zoom || 1;
      this.applyZoom();
      const r0 = Math.min(W, H) * 0.35;
      const r1 = Math.max(W, H) * 0.75;
      this.fx.style.background = `repeating-linear-gradient(rgba(0,0,0,0.22) 0 1px, transparent 1px 3px), radial-gradient(circle closest-corner, rgba(0,0,0,0) ${r0}px, rgba(0,0,0,0.55) ${r1}px)`;
      this.fx.style.backgroundSize = 'auto, 100% 100%';
    }

    // Canvas pixels per CSS pixel: the device's, times `res`.
    applyRes() {
      const px = Math.min(window.devicePixelRatio || 1, 2) * this.res;
      this.canvas.width = Math.round(this.W * px);
      this.canvas.height = Math.round(this.H * px);
      this.px = this.canvas.width / this.W;
      this.sprites = {};
      this.texts.clear();
    }

    // Too slow for the screen (under ~45 fps)? Draw fewer pixels.
    perf(iv) {
      if (this.state === 'paused' || iv > 250) return;
      this.ivs.push(iv);
      if (this.ivs.length < 40) return;
      const med = this.ivs.sort((a, b) => a - b)[20];
      this.ivs.length = 0;
      if (this.perfSkip > 0) return this.perfSkip--;
      const dpr = Math.min(window.devicePixelRatio || 1, 2);
      if (med > 22 && dpr * this.res > 0.65) {
        this.res = Math.max(0.65 / dpr, this.res * 0.8);
        this.applyRes();
        this.perfSkip = 1;
      }
    }

    applyZoom() {
      this.scale = this.baseScale * this.zoom;
      this.viewW = this.W / this.scale;
      this.viewH = this.H / this.scale;
    }

    reset() {
      this.pieces = [];
      this.roofs = [];
      this.newPiece(-1200, 400);
      this.arc(2400, 0);
      this.crystals = [];
      this.walls = [];
      this.pylons = []; // wings sections: firewall columns, solid from y0 down to y1
      this.powers = []; // power-ups: { kind, x0, y0, x1, v, voidY, taken }
      this.lastWallX = -Infinity;
      this.particles = [];
      this.trail = [];
      this.ghosts = [];
      this.toasts = [];
      this.crystalN = 0;
      this.lastFeature = '';
      const pc = this.pieces[0];
      this.p = {
        x: 0,
        y: 400,
        vx: 0,
        vy: 0,
        ground: pc,
        s: 1200,
        v: cruiseAt(0),
        rot: 0,
        jumps: 0,
        coyote: 0,
        buffer: 0,
        dashT: 0,
        dashReady: true,
        dashCd: 0,
        phase: 0,
        airPh: 0,
        held: false,
        squash: 0,
        inLoop: false,
        mode: null, // 'wings' or 'ball' while a power-up lasts
        zone: null, // the power-up behind the mode
        flapT: 0,
        roll: 0,
      };
      this.startX = 0;
      this.cruise = cruiseAt(0);
      this.speed = this.cruise;
      this.sf = 0;
      this.camX = -this.viewW * 0.28;
      this.camY = 400 - this.viewH * 0.6;
      this.score = 0;
      this.bonus = 0;
      this.got = 0;
      this.combo = 0;
      this.lastPick = -9;
      this.shake = 0;
      this.flash = 0;
      this.stage = 1;
      this.newBest = false;
      this.dashWas = true;
      this.dashFlash = 0;
    }

    setState(s) {
      this.state = s;
      this.stateT = 0;
    }

    // The title screen runs on flat track only: cut it a fixed distance ahead of
    // the fox, and generate everything after from the seed, so a seed always
    // plays the same however long the title screen was up.
    begin() {
      this.seed = this.retrySeed || this.pinned || randomSeed();
      this.retrySeed = null;
      this.rng = mulberry32(hashSeed(this.seed));
      const p = this.p;
      const pc = p.ground;
      const cut = Math.ceil((p.s + 900) / DS);
      if (pc.n - 1 < cut) this.arc((cut - (pc.n - 1)) * DS, 0, false, pc);
      for (const k of ['xs', 'ys', 'as', 'loop']) pc[k].length = cut + 1;
      pc.floor.length = cut + 1;
      pc.h = 0;
      this.pieces = [pc];
      this.startX = pc.x1 - 900;
      this.setState('play');
      this.sound.revive(1);
    }

    restart() {
      this.reset();
      this.begin();
      this.toast(`reconnected · seed ${this.seed}`);
    }

    retry() {
      this.retrySeed = this.seed;
      this.restart();
    }

    // A text box over the canvas to type a seed into.
    openSeed() {
      if (this.seedInput || (this.state !== 'ready' && this.state !== 'dead')) return;
      const el = (this.seedInput = document.createElement('input'));
      el.type = 'text';
      el.maxLength = 16;
      el.value = this.pinned || (this.state === 'dead' ? this.seed : '');
      el.placeholder = 'random';
      el.spellcheck = false;
      el.autocomplete = 'off';
      el.setAttribute('autocapitalize', 'characters');
      el.setAttribute('aria-label', 'seed (empty for random)');
      Object.assign(el.style, {
        position: 'fixed',
        left: '50%',
        top: '50%',
        transform: 'translate(-50%, -50%)',
        zIndex: '2147483002',
        font: `bold 24px ${FONT}`,
        color: '#ffd6ff',
        background: 'rgba(5,0,12,0.94)',
        border: '2px solid #ff5cf4',
        borderRadius: '6px',
        padding: '10px 16px',
        width: '11em',
        textAlign: 'center',
        textTransform: 'uppercase',
        outline: 'none',
        boxShadow: '0 0 18px rgba(255,60,240,0.6)',
      });
      el.addEventListener('blur', () => this.closeSeed(true));
      document.body.appendChild(el);
      el.focus();
      el.select();
    }

    closeSeed(commit) {
      const el = this.seedInput;
      if (!el) return;
      this.seedInput = null;
      const v = normSeed(el.value);
      el.remove();
      if (!commit || this.closing) return;
      this.pinned = v || null;
      if (this.state === 'dead') this.restart();
      else this.toast(v ? `seed ${v}` : 'random seeds');
    }

    pause(on) {
      if (this.closing) return;
      if (on && this.state !== 'paused') {
        this.resumeTo = this.state;
        this.setState('paused');
        this.sound.suspend();
      } else if (!on && this.state === 'paused') {
        this.setState(this.resumeTo);
        this.sound.resume();
        this.last = performance.now();
      }
    }

    // --- input

    pressJump() {
      this.sound.resume();
      if (this.state === 'paused') return this.pause(false);
      if (this.state === 'ready') this.begin();
      if (this.state === 'dead') {
        if (this.stateT > 0.7) this.restart();
        return;
      }
      this.p.held = true;
      this.p.buffer = BUFFER;
    }

    releaseJump() {
      const p = this.p;
      p.held = false;
      if (!p.ground && !p.mode && p.vy < -JUMP_CUT && p.dashT <= 0) p.vy = -JUMP_CUT;
    }

    pressDash() {
      this.sound.resume();
      if (this.state === 'ready') this.begin();
      if (this.state !== 'play') return this.pressJump();
      const p = this.p;
      // No dash with a power-up: with wings it flaps, as a ball it does nothing.
      if (p.mode === 'wings') return this.pressJump();
      if (p.mode || p.dashT > 0 || !p.dashReady || p.dashCd > 0) return;
      p.dashT = DASH_T;
      p.dashCd = DASH_CD;
      if (p.ground) p.v = Math.min(MAX_V, Math.max(p.v, this.cruise) + DASH_BOOST);
      else {
        p.dashReady = false;
        p.vx = Math.min(MAX_V, Math.max(p.vx, this.cruise) + DASH_BOOST);
        p.vy = 0;
      }
      this.shake = Math.max(this.shake, 4);
      this.sound.dash();
      for (let i = 0; i < 14; i++) this.particle(p.x - 20, p.y - rand(5, 35), rand(-500, -150), rand(-60, 60), 0.4, this.flagColor(i), 4);
    }

    keyDown(e) {
      if (this.seedInput) {
        // Typing a seed: only Enter and Escape are ours.
        if (e.key === 'Enter' || e.key === 'Escape') {
          this.closeSeed(e.key === 'Enter');
          e.preventDefault();
        }
        e.stopPropagation();
        return;
      }
      if (e.ctrlKey || e.metaKey || e.altKey) return;
      const k = e.key.length === 1 ? e.key.toLowerCase() : e.key;
      let handled = true;
      if (k === 'Escape') this.close();
      else if (k === 's' && (this.state === 'ready' || this.state === 'dead')) this.openSeed();
      else if (k === 'r' && this.state === 'dead' && this.stateT > 0.7) this.retry();
      else if (k === ' ' || k === 'ArrowUp' || k === 'w' || k === 'z' || k === 'k') {
        if (!e.repeat) this.pressJump();
      } else if (k === 'Shift' || k === 'x' || k === 'ArrowRight' || k === 'd' || k === 'j') {
        if (!e.repeat) this.pressDash();
      } else if (k === 'm') {
        this.sound.setMuted(!this.sound.muted);
        store.set('muted', this.sound.muted);
        this.toast(this.sound.muted ? 'music off' : 'music on');
      } else if (k === 'p') this.pause(this.state !== 'paused');
      else if (k === 'f') this.nextFlag();
      else handled = false;
      if (handled) {
        e.preventDefault();
        e.stopPropagation();
      }
    }

    keyUp(e) {
      if (this.seedInput) return;
      const k = e.key.length === 1 ? e.key.toLowerCase() : e.key;
      if (k === ' ' || k === 'ArrowUp' || k === 'w' || k === 'z' || k === 'k') {
        this.releaseJump();
        e.preventDefault();
      }
    }

    hitAt(x, y) {
      const h = this.hits.find((b) => x >= b.x0 && x <= b.x1 && y >= b.y0 && y <= b.y1);
      return h ? h.id : null;
    }

    pointerDown(e) {
      e.preventDefault();
      const x = e.clientX;
      const y = e.clientY;
      if (this.seedInput) return this.closeSeed(true);
      // HUD buttons act on release (a text box can only take focus then on phones).
      this.hitDown = this.hitAt(x, y);
      if (this.hitDown) return;
      if (x > this.W - 56 && y < 56) return this.close();
      if (x > this.W - 112 && x <= this.W - 56 && y < 56) {
        this.sound.setMuted(!this.sound.muted);
        store.set('muted', this.sound.muted);
        return;
      }
      if (e.pointerType === 'mouse') {
        if (e.button === 2) this.pressDash();
        else if (e.button === 0) this.pressJump();
      } else if (x > this.W * 0.7) this.pressDash();
      else this.pressJump();
    }

    pointerUp(e) {
      const down = this.hitDown;
      this.hitDown = null;
      if (down) {
        if (e.type === 'pointerup' && this.hitAt(e.clientX, e.clientY) === down) {
          if (down === 'seed') this.openSeed();
          else if (down === 'retry' && this.state === 'dead') this.retry();
        }
        return;
      }
      if (e.pointerType !== 'mouse' || e.button === 0) this.releaseJump();
    }

    // --- flags & effects

    flag() {
      return FLAGS[this.flagIdx];
    }

    flagColor(i) {
      const cs = this.flag().bright;
      return cs[((i % cs.length) + cs.length) % cs.length];
    }

    nextFlag() {
      this.prevFlag = this.flagIdx;
      this.flagIdx = (this.flagIdx + 1) % FLAGS.length;
      this.flagFade = 0;
      this.sound.flag();
      this.toast(`♥ ${this.flag().name} ♥`);
      const p = this.p;
      for (let i = 0; i < 40; i++) {
        const a = rand(0, TAU);
        const s = rand(150, 520);
        this.particle(p.x, p.y - 20, Math.cos(a) * s, Math.sin(a) * s, 0.9, this.flagColor(i), 5);
      }
    }

    toast(text) {
      this.toasts = [{ text, t: 0 }];
    }

    particle(x, y, vx, vy, life, color, size, g = 0) {
      if (this.particles.length > 700) return;
      this.particles.push({ x, y, vx, vy, life, max: life, color, size, g });
    }

    // --- track generation

    get cur() {
      return this.pieces[this.pieces.length - 1];
    }

    newPiece(x, y) {
      this.pieces.push(new Piece(x, y));
    }

    // Steer the pen: `len` units of track while turning by `turn` radians.
    arc(len, turn, loop = false, pc = this.cur) {
      const n = Math.max(1, Math.round(len / DS));
      const da = turn / n;
      let x = pc.x1;
      let y = pc.y1;
      let a = pc.h;
      for (let k = 0; k < n; k++) {
        const am = a + da / 2;
        x += Math.cos(am) * DS;
        y += Math.sin(am) * DS;
        a += da;
        pc.push(x, y, a, loop);
      }
      pc.h = a;
    }

    generate(untilX) {
      while (this.cur.x1 < untilX) this.feature();
    }

    feature() {
      const pc = this.cur;
      const run = pc.x1 - this.startX;
      const y = pc.y1;
      // The title screen's track: flat, so begin() can cut it anywhere.
      if (this.state === 'ready') return this.arc(600, 0);
      const d = 1 - Math.exp(-run / 60000);
      const last = this.lastFeature;
      const big = ['loop', 'loop2', 'ramp', 'gap', 'cave', 'fork', 'wings', 'ball'].includes(last);
      let opts = [
        ['wings', run > 5000 && !big && y < 450 && y > -150 ? 0.45 : 0],
        ['ball', run > 3500 && !big && y < 350 && y > -250 ? 0.55 : 0],
        ['cave', run > 3000 && !big ? 0.6 : 0],
        ['fork', run > 4500 && !big && y < 420 && y > -250 ? 0.6 : 0],
        ['flat', 0.8],
        ['hill', 1.6],
        ['valley', 1.2],
        ['waves', 0.9],
        ['down', y < 350 ? 1.4 : 0.3],
        ['up', y > 150 ? 1.0 : 0.2],
        ['drop', y < 250 ? 0.6 : 0],
        ['loop', run > 1500 && !big ? 0.9 : 0],
        ['loop2', run > 20000 && !big ? 0.35 : 0],
        ['ramp', run > 800 && !big ? 1.0 : 0],
        ['gap', run > 500 && last !== 'gap' ? 1.0 + d : 0],
      ];
      if (y > 650) opts = [['up', 1], ['ramp', 1]];
      else if (y < -350) opts = [['down', 1], ['drop', 1]];
      let r = this.rng() * opts.reduce((a, o) => a + o[1], 0);
      let f = opts[0][0];
      for (const [name, w] of opts) {
        if ((r -= w) <= 0) {
          f = name;
          break;
        }
      }
      this.lastFeature = f;
      const sign = this.rng() < 0.5 ? 1 : -1;
      switch (f) {
        case 'flat':
          return this.fFlat(this.rand(400, 900), true);
        case 'hill':
          return this.fHill(this.rand(450, 900), this.rand(0.35, 0.65), true);
        case 'valley':
          return this.fHill(this.rand(450, 900), -this.rand(0.35, 0.7), true);
        case 'waves':
          for (let k = 2 + Math.floor(this.rng() * 3); k > 0; k--) this.fHill(this.rand(260, 360), this.rand(0.3, 0.45) * sign, true);
          return;
        case 'down':
          return this.fSlope(this.rand(600, 1100), this.rand(0.35, 0.6), 1);
        case 'up':
          return this.fSlope(this.rand(500, 900), this.rand(0.3, 0.5), -1);
        case 'drop':
          return this.fSlope(this.rand(400, 600), this.rand(0.8, 1.0), 1);
        case 'loop':
          return this.fLoop(1);
        case 'loop2':
          return this.fLoop(2);
        case 'ramp':
          return this.fRamp(y);
        case 'gap':
          return this.fGap(y, d);
        case 'cave':
          return this.fCave(d);
        case 'fork':
          return this.fFork(d);
        case 'wings':
          return this.fWings(d);
        case 'ball':
          return this.fBall(d);
      }
    }

    // The seeded generator: everything that shapes the track draws from it.
    rand(a, b) {
      return a + this.rng() * (b - a);
    }

    // Pick a name from [name, weight] pairs.
    choose(opts) {
      let r = this.rng() * opts.reduce((a, o) => a + o[1], 0);
      for (const [name, w] of opts) if ((r -= w) <= 0) return name;
      return opts[0][0];
    }

    run(x) {
      return x - this.startX;
    }

    addBoost(pc, s) {
      const run = this.run(pc.at(s).x);
      pc.boosts.push({ s, v: Math.max(1300, cruiseAt(run) * 1.45) });
    }

    surfCrystals(pc, s0, s1, spacing, h) {
      for (let s = s0; s <= s1; s += spacing) {
        const pt = pc.at(s);
        this.crystals.push({ x: pt.x + Math.sin(pt.a) * h, y: pt.y - Math.cos(pt.a) * h, i: this.crystalN++ });
      }
    }

    fFlat(L, hazards) {
      const pc = this.cur;
      const s0 = pc.len;
      this.arc(L, 0);
      const run = this.run(pc.x1);
      const d = 1 - Math.exp(-run / 60000);
      const pt = pc.at(s0 + L * this.rand(0.45, 0.6));
      if (hazards && L >= 500 && run > 2500 && this.rng() < 0.3 + 0.4 * d && this.wallRoom(pt.x)) {
        const h = this.rand(60, 85);
        this.addWall(pt.x, pt.y, h);
        for (let k = -2; k <= 2; k++) this.crystals.push({ x: pt.x + k * 45, y: pt.y - h - 45 + Math.abs(k) * 18, i: this.crystalN++ });
      } else if (this.rng() < 0.5) this.surfCrystals(pc, s0 + 60, s0 + L - 40, 55, 38);
    }

    fHill(L, alpha, crystals) {
      const pc = this.cur;
      const s0 = pc.len;
      this.arc(L / 4, -alpha);
      this.arc(L / 2, 2 * alpha);
      this.arc(L / 4, -alpha);
      pc.h = 0;
      if (crystals && this.rng() < 0.6) this.surfCrystals(pc, s0 + 30, pc.len - 30, 55, 38);
    }

    fSlope(L, alpha, dir) {
      const pc = this.cur;
      const s0 = pc.len;
      if (dir < 0 && this.rng() < 0.6) this.addBoost(pc, s0);
      this.arc(L / 4, alpha * dir);
      this.arc(L / 2, 0);
      this.arc(L / 4, -alpha * dir);
      pc.h = 0;
      if (this.rng() < 0.5) this.surfCrystals(pc, s0 + 40, pc.len - 40, 60, 40);
    }

    fLoop(count) {
      const pc = this.cur;
      this.addBoost(pc, pc.len + 30);
      this.arc(240, 0);
      for (let k = 0; k < count; k++) {
        const R = this.rand(130, 185);
        const s0 = pc.len;
        const i0 = pc.n - 1;
        this.arc(TAU * R, -TAU, true);
        pc.h = 0;
        pc.as[pc.n - 1] = 0;
        pc.loops.push([i0, pc.n - 1]);
        this.surfCrystals(pc, s0 + 40, pc.len - 40, 48, 38);
        this.arc(k < count - 1 ? 90 : 280, 0);
      }
    }

    // Boost, kicker, gap; the next piece sits where the launch comes down.
    fRamp(y) {
      const pc = this.cur;
      this.addBoost(pc, pc.len + 30);
      this.arc(220, 0);
      const beta = this.rand(0.45, 0.8);
      this.arc(180, -beta);
      const boost = pc.boosts[pc.boosts.length - 1];
      // Hold boost speed up to the lip, even if a crest throws us past the pad.
      pc.zones.push({ s0: boost.s - 600, s1: pc.len, v: boost.v });
      const vL = boost.v;
      const vx = vL * Math.cos(beta);
      const vy0 = -vL * Math.sin(beta);
      const apexH = (vy0 * vy0) / (2 * G);
      const x0 = pc.x1;
      const y0 = pc.y1;
      let dY = this.rand(-0.4 * apexH, 260);
      if (y0 + dY > 650) dY = 650 - y0;
      if (y0 + dY < -350) dY = -350 - y0;
      dY = Math.max(dY, -0.6 * apexH);
      const t = (-vy0 + Math.sqrt(vy0 * vy0 + 2 * G * dY)) / G;
      const tApex = -vy0 / G;
      const landX = x0 + vx * t;
      const back = clamp(vx * (t - tApex) * 0.6, 60, 260);
      const startX = Math.max(x0 + 140, landX - back);
      for (let tt = 0.05; tt < t - 0.04; tt += 0.06) {
        this.crystals.push({ x: x0 + vx * tt, y: y0 + vy0 * tt + (G * tt * tt) / 2 - 22, i: this.crystalN++ });
      }
      this.newPiece(startX, y0 + dY);
      this.arc(landX - startX + 500, 0);
    }

    fGap(y, d) {
      const pc = this.cur;
      this.arc(300, 0);
      const x0 = pc.x1;
      const v = cruiseAt(this.run(x0));
      const hMax = (JUMP_V * JUMP_V) / (2 * G);
      const dY = clamp(this.rand(-0.6 * hMax, 170), -350 - y, 650 - y);
      const t = JUMP_V / G + Math.sqrt((2 * Math.max(0, hMax + dY)) / G);
      const gap = lerp(0.3, 0.55 + 0.3 * d, this.rng()) * v * t;
      const takeoff = x0 - v * 0.08;
      for (let tt = 0.06; tt < t; tt += 0.07) {
        const cy = y - (JUMP_V * tt - (G * tt * tt) / 2) - HB_H / 2;
        if (tt > JUMP_V / G && cy > y + dY - HB_H / 2 - 10) break;
        this.crystals.push({ x: takeoff + v * tt, y: cy, i: this.crystalN++ });
      }
      this.newPiece(x0 + gap, y + dY);
      this.arc(450, 0);
    }

    // Firewalls stand far enough apart that the dash is ready again for the
    // next one, with time to react, even at boosted speed.
    wallRoom(x) {
      return x - this.lastWallX > 1.6 * cruiseAt(this.run(x)) + 400;
    }

    addWall(x, y, h) {
      this.walls.push({ x: x - 13, y, w: 26, h, alive: true });
      this.lastWallX = x;
    }

    // A firewall from floor to `roof`: plainly no way over, only a dash gets
    // through. Returns false, placing nothing, if it would follow another too closely.
    gate(pc, s, roof) {
      const pt = pc.at(s);
      if (!this.wallRoom(pt.x)) return false;
      this.addWall(pt.x, pt.y, pt.y - roof.at(pt.x) + 4);
      return true;
    }

    // A tunnel: the track runs on under a ceiling, with a sloping mouth at each end.
    fCave(d) {
      const pc = this.cur;
      const mouth = 260;
      const sA = pc.len;
      this.arc(mouth, 0);
      const s0 = pc.len;
      const flats = [];
      const sign = this.rng() < 0.5 ? 1 : -1;
      for (let L = this.rand(1400, 2400); L > 0; ) {
        if (this.rng() < 0.5) {
          const l = this.rand(350, 550);
          flats.push([pc.len, l]);
          this.arc(l, 0);
          L -= l;
        } else {
          const l = this.rand(600, 850);
          this.fHill(l, this.rand(0.08, 0.18) * (this.rng() < 0.5 ? sign : -sign), false);
          L -= l;
        }
      }
      const s1 = pc.len;
      this.arc(mouth, 0);
      // The roof hangs `C` above the floor, wobbling a little, and lifts away at the mouths.
      const C = this.rand(165, 200);
      const ph = this.rand(0, TAU);
      const xs = [];
      const ys = [];
      for (let s = sA; s <= pc.len; s += DS * 4) {
        const pt = pc.at(s);
        const m = s < s0 ? (s0 - s) / mouth : s > s1 ? (s - s1) / mouth : 0;
        const e = m * m * (3 - 2 * m);
        xs.push(pt.x);
        ys.push(pt.y - C - 18 * Math.sin(s * 0.005 + ph) * (1 - e) - 420 * e);
      }
      const roof = new Roof(xs, ys, pc);
      // The shade inside fades in and out over the mouths.
      roof.fade = [pc.at(s0).x, pc.at(s1).x];
      this.roofs.push(roof);
      const gates = this.run(pc.at(s0).x) > 2500;
      for (const [s, l] of flats) {
        if (gates && this.rng() < 0.3 + 0.4 * d && this.gate(pc, s + l * this.rand(0.45, 0.6), roof)) {
          this.surfCrystals(pc, s + 40, s + l * 0.35, 45, 38);
        } else this.surfCrystals(pc, s + 40, s + l - 40, 55, 38);
      }
    }

    // A fork: the track dips into a tunnel under an upper path. Jump at the fork
    // to take the high road, or run on to take the low one.
    fFork(d) {
      const pc = this.cur;
      this.arc(220, 0);
      const y = pc.y1;
      const sF = pc.len;
      const dip = (dir) => {
        const L = 520;
        this.arc(L / 4, 0.5 * dir);
        this.arc(L / 2, 0);
        this.arc(L / 4, -0.5 * dir);
        pc.h = 0;
      };
      dip(1);
      const sLow = pc.len;
      this.arc(this.rand(1100, 1800), 0);
      const sRise = pc.len;
      dip(-1);
      this.arc(200, 0);

      // The upper path: a slab whose underside stays clear of the low road's runner.
      const T = 46;
      const top = y - this.rand(70, 100);
      const need = top + T + HB_H + 28;
      let sa = sF;
      while (pc.at(sa).y < need) sa += DS;
      let sb = sRise;
      while (pc.at(sb + DS).y >= need) sb += DS;
      const xa = pc.at(sa).x;
      const slab = new Piece(xa, top, T);
      this.arc(pc.at(sb).x - xa, 0, false, slab);
      this.pieces.splice(this.pieces.length - 1, 0, slab);
      const roof = new Roof(slab.xs, slab.ys.map((v) => v + T), pc, slab);
      this.roofs.push(roof);

      // Crystals trace the jump up onto it, then line the high road.
      const v = cruiseAt(this.run(pc.at(sF).x));
      const takeoff = pc.at(sF).x - v * 0.06;
      for (let tt = 0.08; tt < 1; tt += 0.07) {
        const x = takeoff + v * tt;
        const cy = y - (JUMP_V * tt - (G * tt * tt) / 2) - HB_H / 2;
        if (x > xa + 40 || (tt > JUMP_V / G && cy > top - HB_H / 2)) break;
        this.crystals.push({ x, y: cy, i: this.crystalN++ });
      }
      this.surfCrystals(slab, 80, slab.len - 60, 55, 38);
      // The low road: a firewall gate to dash through, or a few crystals.
      const lowMid = (sLow + sRise) / 2;
      if (!(this.rng() < 0.4 + 0.4 * d && this.gate(pc, lowMid, roof))) this.surfCrystals(pc, sLow + 80, sRise - 80, 140, 38);
    }

    // Wings: a power-up on a runway that ends at a cliff. Beyond it, no ground,
    // only firewall pylons standing up from the void and hanging from a ceiling,
    // with a gap in each to flap through, then a platform to land on.
    fWings(d) {
      const pc = this.cur;
      this.arc(560, 0);
      const y = pc.y1;
      const pick = pc.at(pc.len - 320);
      const v = 560 + 180 * d; // flying speed, fixed: the gaps are timed for it
      const gapH = lerp(310, 240, d);
      const step = v / 620;
      const n = 6 + Math.floor(this.rng() * 3 + d * 4);
      const gates = [];
      let x = pc.x1 + v * 1.1;
      let c = y - 110;
      for (let k = 0; k < n; k++) {
        if (k) c = clamp(c + this.rand(-1, 1) * (110 + 90 * d), y - 380, y + 200);
        gates.push({ x, c });
        x += this.rand(430, 540) * step;
      }
      const lastG = gates[n - 1];
      const landX = lastG.x + PYLON_W + this.rand(240, 320) * step;
      const landY = clamp(lastG.c + gapH / 2 + 50, -300, 640);

      // The ceiling: high over the runway, down over the pylons, and up again over the landing.
      const kx = [pick.x - 300];
      const ky = [y - 560];
      gates.forEach((g, i) => {
        const near = gates.slice(Math.max(0, i - 1), i + 2).map((o) => o.c);
        kx.push(g.x + PYLON_W / 2);
        ky.push(Math.min(...near) - gapH / 2 - 170);
      });
      kx.push(landX + 150);
      ky.push(landY - 560);
      const xs = [];
      const ys = [];
      for (let i = 0; i < kx.length - 1; i++) {
        for (let xx = kx[i]; xx < kx[i + 1]; xx += 24) {
          const t = (xx - kx[i]) / (kx[i + 1] - kx[i]);
          xs.push(xx);
          ys.push(lerp(ky[i], ky[i + 1], (1 - Math.cos(Math.PI * t)) / 2));
        }
      }
      xs.push(kx[kx.length - 1]);
      ys.push(ky[ky.length - 1]);
      const roof = new Roof(xs, ys, null);
      this.roofs.push(roof);

      gates.forEach((g, i) => {
        this.pylons.push({ x: g.x, w: PYLON_W, y0: roof.at(g.x + PYLON_W / 2) - 30, y1: g.c - gapH / 2, end: 1 });
        this.pylons.push({ x: g.x, w: PYLON_W, y0: g.c + gapH / 2, y1: g.c + gapH / 2 + 1800, end: 0 });
        this.crystals.push({ x: g.x + PYLON_W / 2, y: g.c, i: this.crystalN++ });
        const o = gates[i + 1];
        if (o) this.crystals.push({ x: (g.x + o.x + PYLON_W) / 2, y: (g.c + o.c) / 2, i: this.crystalN++ });
      });

      this.newPiece(landX, landY);
      this.arc(1000, 0);
      const lowest = Math.max(y, landY, ...gates.map((g) => g.c + gapH / 2));
      this.powers.push({ kind: 'wings', x0: pick.x, y0: pick.y, x1: landX + 260, v, voidY: lowest + 450, taken: false });
      this.surfCrystals(this.cur, 300, 700, 55, 38);
    }

    // Ball: a power-up, then a run of track built for momentum. The generator
    // keeps the ball's energy (as the height it could still roll up, less
    // friction) and never asks it to climb higher than that.
    fBall(d) {
      const pc = this.cur;
      this.arc(460, 0);
      const pick = pc.at(pc.len - 320);
      const v0 = Math.max(1000, cruiseAt(this.run(pick.x)) * 1.1);
      // Where the ball would come to rest: the track must stay BALL_SAFE below it.
      let eY = pick.y - (v0 * v0) / (2 * BALL_G) + 320 * BALL_LOSS;
      const room = () => this.cur.y1 - eY - BALL_SAFE;
      const roll = (L) => (eY += L * BALL_LOSS);
      // Cap the design speed: the ball tops out at MAX_V.
      const cap = () => (eY = Math.max(eY, this.cur.y1 - (2100 * 2100) / (2 * BALL_G)));
      // Height of a hill (fHill) of length L and slope a, and of a slope (fSlope).
      const hillH = (L, a) => ((L / 2) * (1 - Math.cos(a))) / a;
      const slopeH = (L, a) => ((L / 2) * (1 - Math.cos(a))) / a + (L / 2) * Math.sin(a);
      const solve = (f, L, h, max) => {
        let lo = 0.01;
        let hi = max;
        for (let k = 0; k < 30; k++) {
          const m = (lo + hi) / 2;
          if (f(L, m) < h) lo = m;
          else hi = m;
        }
        return lo;
      };
      const slope = (L, a, dir) => {
        const c = this.cur;
        const s0 = c.len;
        this.arc(L / 4, a * dir);
        this.arc(L / 2, 0);
        this.arc(L / 4, -a * dir);
        c.h = 0;
        this.surfCrystals(c, s0 + 40, c.len - 40, 60, 40);
        roll(L);
      };

      let last = '';
      const n = 5 + Math.floor(this.rng() * 3 + d * 3);
      for (let k = 0; k <= n; k++) {
        const y = this.cur.y1;
        const r = room();
        // Start with a drop to get rolling.
        const f =
          k === 0 && y < 350
            ? 'drop'
            : this.choose([
                ['drop', y < 350 ? 1.2 : 0],
                ['hump', r > 90 ? 1.6 : 0],
                ['climb', r > 150 && y > -200 ? 0.8 : 0],
                ['dip', 0.9],
                ['gap', last !== 'gap' && y < 520 ? 1.0 : 0],
                ['hurdle', last !== 'hurdle' ? 0.6 + d : 0],
                ['boost', r < 170 ? 3 : 0.15],
              ]);
        last = f;
        if (f === 'drop') {
          const L = this.rand(500, 800);
          const h = Math.min(this.rand(150, 300), 600 - y);
          slope(L, solve(slopeH, L, h, 0.9), 1);
        } else if (f === 'climb') {
          const L = this.rand(600, 900);
          slope(L, solve(slopeH, L, Math.min(this.rand(0.35, 0.55) * r, 280, y + 300), 0.7), -1);
        } else if (f === 'hump' || f === 'dip') {
          const L = this.rand(500, 800);
          const a = f === 'hump' ? solve(hillH, L, Math.min(this.rand(0.35, 0.6) * r, 220), 0.75) : -this.rand(0.3, 0.6);
          this.fHill(L, a, this.rng() < 0.7);
          roll(L);
        } else if (f === 'gap') {
          // Lands lower, never higher: the fall's height is lost, the speed kept.
          // The runway is long enough to come down from a crest and jump.
          const c = this.cur;
          const v = Math.sqrt(2 * BALL_G * Math.max(0, y - eY));
          const run = Math.max(260, v * 0.75);
          this.arc(run, 0);
          roll(run);
          const x0 = c.x1;
          const hMax = (JUMP_V * JUMP_V) / (2 * G);
          const dY = Math.min(this.rand(0, 160), 620 - y);
          const t = JUMP_V / G + Math.sqrt((2 * (hMax + dY)) / G);
          const gap = Math.max(160, this.rand(0.3, 0.5) * v * t);
          for (let tt = 0.06; tt < t; tt += 0.06) {
            const cy = y - (JUMP_V * tt - (G * tt * tt) / 2) - HB_H / 2;
            if (tt > JUMP_V / G && cy > y + dY - HB_H / 2 - 10) break;
            this.crystals.push({ x: x0 + v * tt, y: cy, i: this.crystalN++ });
          }
          this.newPiece(x0 + gap, y + dY);
          this.arc(400, 0);
          eY += dY;
          roll(400);
        } else if (f === 'hurdle') {
          // A low firewall to hop: no dash to smash it.
          const c = this.cur;
          const v = Math.sqrt(2 * BALL_G * Math.max(0, y - eY));
          const lead = Math.max(260, v * 0.75);
          const L = lead + this.rand(250, 350);
          const s0 = c.len;
          this.arc(L, 0);
          roll(L);
          const pt = c.at(s0 + lead);
          if (this.wallRoom(pt.x)) {
            const h = this.rand(40, 55);
            this.addWall(pt.x, pt.y, h);
            for (let q = -2; q <= 2; q++) this.crystals.push({ x: pt.x + q * 55, y: pt.y - h - 60 + Math.abs(q) * 20, i: this.crystalN++ });
          }
        } else {
          // Far enough along to be rolling again after a crest: pads only work on the ground.
          const c = this.cur;
          const v = Math.sqrt(2 * BALL_G * Math.max(0, y - eY));
          const lead = Math.max(200, v * 0.75);
          const vB = Math.max(v, this.rand(1200, 1500));
          c.boosts.push({ s: c.len + lead, v: vB });
          this.arc(lead + 200, 0);
          eY = Math.min(eY, y - (vB * vB) / (2 * BALL_G));
          roll(lead + 200);
        }
        cap();
      }
      this.arc(300, 0);
      const end = this.cur.x1;
      this.arc(300, 0);
      this.powers.push({ kind: 'ball', x0: pick.x, y0: pick.y, x1: end, v: v0, taken: false });
    }

    // --- simulation

    update(dt) {
      this.t += dt;
      this.flagFade = Math.min(1, this.flagFade + dt * 1.2);
      for (const ts of this.toasts) ts.t += dt;
      this.toasts = this.toasts.filter((ts) => ts.t < 2.2);
      if (this.state === 'paused') return;
      this.stateT += dt;
      const p = this.p;

      this.cruise = cruiseAt(this.state === 'play' ? this.run(p.x) : 0);
      if (this.state !== 'dead') this.updatePlayer(dt);

      this.generate(this.camX + this.viewW + 1600);

      if (this.state === 'play') {
        const run = this.run(p.x);
        this.score = Math.max(this.score, Math.floor(run / 10) + this.bonus);
        let stage = 1;
        while (stage < STAGES.length && run >= STAGES[stage]) stage++;
        if (stage > this.stage) {
          this.stage = stage;
          this.sound.target = stage;
          this.toast(`stage ${stage} · ${bpmFor(this.cruise)} bpm`);
        }
      }
      if (this.sound.ac) this.sound.bpm = bpmFor(this.cruise);

      // Camera: pull back as speed rises, follow height smoothly.
      this.speed = p.ground ? p.v : Math.hypot(p.vx, p.vy);
      this.sf = clamp((this.speed - 650) / 1100, 0, 1);
      if (this.state !== 'dead') {
        this.zoom += (1 - 0.2 * this.sf - this.zoom) * Math.min(1, dt * 1.5);
        this.applyZoom();
        const tx = p.x - this.viewW * 0.28;
        this.camX += (tx - this.camX) * Math.min(1, dt * 12);
        const ty = p.y - this.viewH * 0.6;
        this.camY += (ty - this.camY) * Math.min(1, dt * 4);
      }

      const ps = this.particles;
      let n = 0;
      for (const q of ps) {
        q.life -= dt;
        if (q.life <= 0) continue;
        q.vy += q.g * dt;
        q.x += q.vx * dt;
        q.y += q.vy * dt;
        q.vx *= 1 - 1.5 * dt;
        ps[n++] = q;
      }
      ps.length = n;
      this.shake = Math.max(0, this.shake - dt * 30);
      this.flash = Math.max(0, this.flash - dt * 3);
    }

    // Once a frame: drop what has scrolled out of sight.
    tidy() {
      const cut = this.camX - 1500;
      const keep = (o) => o.x > cut;
      const last = this.cur;
      this.pieces = this.pieces.filter((pc) => pc.x1 >= cut || pc === last || pc === this.p.ground);
      this.roofs = this.roofs.filter((r) => r.x1 >= cut);
      this.crystals = this.crystals.filter((c) => keep(c) && !c.taken);
      this.walls = this.walls.filter(keep);
      this.pylons = this.pylons.filter((o) => o.x + o.w > cut);
      this.powers = this.powers.filter((z) => z.x1 > cut);
    }

    updatePlayer(dt) {
      const p = this.p;
      const prevX = p.x;
      const prevY = p.y;
      p.coyote -= dt;
      p.buffer -= dt;
      p.dashCd -= dt;
      // Flash the dash meter as the dash comes back.
      const avail = this.dashAvail();
      if (avail && !this.dashWas) this.dashFlash = 0.45;
      this.dashWas = avail;
      this.dashFlash = Math.max(0, this.dashFlash - dt);
      p.squash = Math.max(0, p.squash - dt * 5);
      p.flapT = Math.max(0, p.flapT - dt);
      const mode = p.mode;
      const dashing = p.dashT > 0;
      if (dashing) p.dashT -= dt;

      if (p.ground) {
        const pc = p.ground;
        let pt = pc.at(p.s);
        if (mode === 'ball') {
          // Rolling: no legs to run with, only the slope and a little friction.
          p.v += (BALL_G * Math.sin(pt.a) - BALL_FRIC) * dt;
        } else {
          p.v += G_SLOPE * Math.sin(pt.a) * dt;
          if (p.v < this.cruise) p.v += ACCEL * dt;
          else p.v -= (p.v - this.cruise) * DRAG * dt;
        }
        for (const z of pc.zones) if (p.s >= z.s0 && p.s <= z.s1) p.v = Math.max(p.v, z.v);
        if (mode === 'wings') p.v = p.zone.v;
        if (pt.loop) {
          p.v = Math.max(p.v, LOOP_MIN);
          if (!p.inLoop) this.sound.whoosh();
        }
        p.inLoop = pt.loop;
        p.v = clamp(p.v, mode === 'ball' ? 0 : 150, MAX_V);
        if (mode === 'ball' && p.v < BALL_STALL) return this.die('ran out of momentum');
        const s0 = p.s;
        p.s += p.v * dt;
        for (const b of pc.boosts) {
          if (s0 < b.s && p.s >= b.s && p.v < b.v + 200) {
            p.v = Math.max(p.v, b.v);
            this.flash = 0.6;
            this.shake = Math.max(this.shake, 3);
            this.sound.boost();
          }
        }
        if (p.s >= pc.len) {
          const e = pc.at(pc.len);
          const over = p.s - pc.len;
          p.x = e.x + Math.cos(e.a) * over;
          p.y = e.y + Math.sin(e.a) * over;
          this.leaveGround(e.a);
        } else {
          pt = pc.at(p.s);
          p.x = pt.x;
          p.y = pt.y;
          p.rot = pt.a;
          // Too fast for a crest: the ground falls away and we fly.
          const k = pc.curv(p.s);
          // A ball hugs the track harder: it rolls over most crests.
          if (!pt.loop && k > 0 && p.v * p.v * k > G * Math.cos(pt.a) * (mode === 'ball' ? 4 : 1)) this.leaveGround(pt.a);
        }
        p.phase += (dt * p.v) / 125;
        p.roll += (dt * p.v) / BALL_R;
      } else {
        p.inLoop = false;
        if (mode === 'wings') {
          p.vy = Math.min(p.vy + WING_G * dt, WING_FALL);
          p.vx = p.zone.v;
        } else {
          if (dashing) p.vy = Math.min(p.vy, 0) * 0.5;
          else p.vy = Math.min(p.vy + G * dt, 2000);
          if (!mode && p.vx < this.cruise * 0.75) p.vx += 500 * dt;
        }
        p.roll += (dt * p.vx) / BALL_R;
        p.x += p.vx * dt;
        p.y += p.vy * dt;
        const target = clamp(Math.atan2(p.vy, p.vx) * 0.5, -0.5, 0.7);
        p.rot += angDiff(target, p.rot) * Math.min(1, dt * 8);
        p.airPh += ((p.vy < 0 ? 0.0 : 0.42) - p.airPh) * Math.min(1, dt * 6);
        if (this.airCollide(prevX, prevY)) return;
        if (!p.ground) this.ceiling();
      }

      // Power-ups reach from the void to the sky: crossing one's line takes it.
      for (const z of this.powers) if (!z.taken && prevX < z.x0 && p.x >= z.x0) this.powerUp(z);
      if (p.mode && p.x >= p.zone.x1) this.powerDown();

      if (p.buffer > 0 && this.tryJump()) p.buffer = 0;

      // Firewalls (only ever on flat ground, so no rotation to worry about).
      const left = p.x - HB_W / 2;
      const right = p.x + HB_W / 2;
      for (const w of this.walls) {
        if (!w.alive || right < w.x || left > w.x + w.w || p.y < w.y - w.h || p.y - HB_H > w.y) continue;
        if (p.dashT > 0) {
          w.alive = false;
          this.bonus += 50;
          this.shake = 10;
          this.sound.smash();
          for (let i = 0; i < 30; i++) {
            this.particle(w.x + rand(0, w.w), w.y - rand(0, w.h), rand(100, 700), rand(-400, 200), rand(0.4, 0.9), i % 3 ? '#ff2a6d' : '#ffb000', rand(3, 7), 1400);
          }
          this.toast('firewall bypassed +50');
        } else return this.die('blocked by a firewall');
      }
      for (const o of this.pylons) {
        if (right - 4 < o.x || left + 4 > o.x + o.w || p.y - 4 < o.y0 || p.y - HB_H + 4 > o.y1) continue;
        return this.die('fried by a firewall');
      }

      const cx = p.x + Math.sin(p.rot) * 20;
      const cy = p.y - Math.cos(p.rot) * 20;
      const reach = p.dashT > 0 ? 62 : 38;
      for (const c of this.crystals) {
        if (c.taken) continue;
        const dx = c.x - cx;
        const dy = c.y - cy;
        if (dx * dx + dy * dy < reach * reach) this.pick(c);
      }

      const tr = this.trailRoot();
      this.trail.push(tr);
      if (this.trail.length > 44) this.trail.shift();
      const lg = this.ghosts[this.ghosts.length - 1];
      if (p.dashT > 0 && (!lg || Math.hypot(p.x - lg.x, p.y - lg.y) > 36)) this.ghosts.push({ x: p.x, y: p.y, rot: p.rot, life: 0.2 });
      for (const g of this.ghosts) g.life -= dt;
      this.ghosts = this.ghosts.filter((g) => g.life > 0);

      if (!p.ground && p.y > this.voidY(p.x)) this.die('fell into the void');
    }

    voidY(x) {
      for (const z of this.powers) if (z.voidY && x >= z.x0 && x <= z.x1) return z.voidY;
      let m = -Infinity;
      for (const pc of this.pieces) if (pc.x1 > x - 2500 && pc.x0 < x + 2500) m = Math.max(m, pc.maxY);
      return (m === -Infinity ? 700 : m) + 700;
    }

    powerUp(z) {
      const p = this.p;
      z.taken = true;
      p.mode = z.kind;
      p.zone = z;
      p.dashT = 0;
      if (z.kind === 'wings') {
        if (p.ground) p.v = z.v;
        else p.vx = z.v;
        p.jumps = 0;
        this.toast('wings! tap to flap');
      } else {
        // Rolled up with a shove: from here on, momentum is all there is.
        if (p.ground) p.v = Math.max(p.v, z.v);
        else p.vx = Math.max(p.vx, z.v);
        this.toast('ball! keep your momentum');
      }
      this.flash = 0.5;
      this.sound.power();
      this.bonus += 25;
      for (let i = 0; i < 36; i++) {
        const a = rand(0, TAU);
        const s = rand(120, 480);
        this.particle(p.x, p.y - 20, Math.cos(a) * s, Math.sin(a) * s, 0.7, z.kind === 'wings' ? '#bff0ff' : '#ffa64d', 4);
      }
    }

    powerDown() {
      const p = this.p;
      const was = p.mode;
      p.mode = null;
      p.zone = null;
      // One jump left to sort out the landing.
      if (!p.ground) p.jumps = 1;
      this.sound.powerEnd();
      for (let i = 0; i < 20; i++) {
        this.particle(p.x + rand(-20, 20), p.y - rand(0, 40), rand(-200, 200), rand(-250, 50), 0.6, was === 'wings' ? '#ffffff' : '#ffa64d', 4, 900);
      }
    }

    leaveGround(a) {
      const p = this.p;
      p.vx = p.v * Math.cos(a);
      p.vy = p.v * Math.sin(a);
      p.ground = null;
      p.coyote = COYOTE;
      p.airPh = 0.1;
    }

    airCollide(prevX, prevY) {
      const p = this.p;
      for (const pc of this.pieces) {
        if (p.x < pc.x0 || p.x > pc.x1) continue;
        const f1 = pc.floorAt(p.x);
        if (!f1 || p.y < f1.y) continue;
        // Under a slab: running the low road beneath it.
        if (pc.thick && p.y - HB_H > f1.y + pc.thick - 8) continue;
        const f0 = prevX >= pc.x0 ? pc.floorAt(prevX) : null;
        if (f0 && prevY <= f0.y + 4) {
          this.land(pc, f1);
          return false;
        }
        if (!f0) {
          // Came in from the side of this piece.
          if (p.y - f1.y < 24 + pc.thick * 0.4) {
            this.land(pc, f1);
            return false;
          }
          if (pc.thick) {
            // The nose of a slab only knocks you down onto the low road.
            this.bonk(f1.y + pc.thick);
            continue;
          }
          this.die('crashed into a wall');
          return true;
        }
      }
      return false;
    }

    // Hit a ceiling at `ry`: pushed down below it, rising speed lost.
    bonk(ry) {
      const p = this.p;
      p.y = ry + HB_H;
      if (p.vy > -200) {
        p.vy = Math.max(p.vy, 0);
        return;
      }
      p.vy = 80;
      this.shake = Math.max(this.shake, 3);
      this.sound.bonk();
      for (let i = 0; i < 8; i++) this.particle(p.x + rand(-12, 12), ry + 2, rand(-160, 160), rand(40, 220), 0.3, '#ff5cf4', 3, 900);
    }

    ceiling() {
      const p = this.p;
      for (const r of this.roofs) {
        if (p.x < r.x0 || p.x > r.x1) continue;
        const ry = r.at(p.x);
        if (ry < p.y - 4 && p.y - HB_H < ry) this.bonk(ry);
      }
    }

    land(pc, f) {
      const p = this.p;
      const impact = p.vy;
      p.ground = pc;
      p.s = f.s;
      const pt = pc.at(p.s);
      p.x = pt.x;
      p.y = pt.y;
      p.rot = pt.a;
      p.v = p.vx * Math.cos(pt.a) + p.vy * Math.sin(pt.a);
      // A ball bounces its way into the roll: it keeps most of the speed a runner would lose.
      if (p.mode === 'ball') p.v = Math.max(p.v, 0) + 0.85 * (Math.hypot(p.vx, p.vy) - Math.max(p.v, 0));
      p.v = clamp(p.v, 200, MAX_V);
      p.jumps = 0;
      p.dashReady = true;
      p.coyote = COYOTE;
      p.squash = clamp(impact / 1400, 0, 1);
      if (impact > 700) {
        for (let i = 0; i < 10; i++) this.particle(p.x + rand(-20, 20), p.y, rand(-250, 150), rand(-200, -40), 0.35, '#ff5cf4', 3, 900);
      }
    }

    tryJump() {
      const p = this.p;
      if (p.mode === 'wings') return this.flap();
      if (p.ground || p.coyote > 0) {
        if (p.ground) {
          const a = p.ground.at(p.s).a;
          p.vx = p.v * Math.cos(a) + Math.sin(a) * JUMP_V;
          p.vy = p.v * Math.sin(a) - Math.cos(a) * JUMP_V;
          p.ground = null;
          p.airPh = 0;
        } else p.vy = Math.min(p.vy, 0) - JUMP_V;
        p.jumps = 1;
        this.sound.jump(false);
      } else if (p.mode === 'ball') {
        // A ball only jumps off the ground.
        return false;
      } else if (p.jumps === 0) {
        p.vy = Math.min(p.vy, 0) - JUMP_V;
        p.jumps = 1;
        this.sound.jump(false);
      } else if (p.jumps < 2) {
        p.vy = -DJUMP_V;
        p.jumps = 2;
        this.sound.jump(true);
        for (let i = 0; i < 16; i++) {
          const a = (i / 16) * TAU;
          this.particle(p.x, p.y - 10, Math.cos(a) * 220, Math.sin(a) * 90 + 120, 0.35, this.flagColor(i), 3);
        }
      } else return false;
      p.coyote = 0;
      p.dashT = 0;
      if (!p.held) p.vy = Math.max(p.vy, -JUMP_CUT * 1.5);
      return true;
    }

    flap() {
      const p = this.p;
      if (p.ground) {
        const a = p.ground.at(p.s).a;
        p.vx = p.v * Math.cos(a);
        p.ground = null;
        p.airPh = 0;
      }
      p.vy = -FLAP_V;
      p.flapT = 0.22;
      p.coyote = 0;
      this.sound.flap();
      for (let i = 0; i < 6; i++) this.particle(p.x - 10 + rand(-12, 12), p.y - 30, rand(-220, -60), rand(80, 260), 0.45, i % 2 ? '#ffffff' : '#bff0ff', 3, 600);
      return true;
    }

    pick(c) {
      c.taken = true;
      this.combo = this.t - this.lastPick < 0.9 ? this.combo + 1 : 1;
      this.lastPick = this.t;
      const mult = Math.min(8, 1 + Math.floor(this.combo / 5));
      this.bonus += 10 * mult;
      this.got++;
      this.sound.pickup(this.combo);
      const col = this.flagColor(c.i);
      for (let i = 0; i < 8; i++) {
        const a = rand(0, TAU);
        this.particle(c.x, c.y, Math.cos(a) * rand(60, 220), Math.sin(a) * rand(60, 220), 0.45, col, 3);
      }
      if (this.got % FLAG_EVERY === 0) this.nextFlag();
    }

    die(why) {
      const p = this.p;
      this.setState('dead');
      this.why = why;
      this.shake = 16;
      this.sound.die();
      for (let i = 0; i < 80; i++) {
        const a = rand(0, TAU);
        const s = rand(80, 650);
        this.particle(p.x, p.y - 20, Math.cos(a) * s, Math.sin(a) * s - 200, rand(0.6, 1.4), this.flagColor(i), rand(3, 7), 900);
      }
      if (this.score > this.best) {
        this.best = this.score;
        this.newBest = true;
        store.set('best', this.best);
      }
    }

    // --- rendering

    frame(now) {
      if (this.closing && !this.canvas.isConnected) return;
      this.perf(now - this.last);
      const dt = Math.min(0.1, (now - this.last) / 1000);
      this.last = now;
      this.acc += dt;
      while (this.acc >= STEP) {
        this.update(STEP);
        this.acc -= STEP;
      }
      this.tidy();
      this.render();
      this.raf = requestAnimationFrame((n) => this.frame(n));
    }

    render() {
      const { ctx, px, W, H } = this;
      // The background is all soft glow and distant hills: on a sharp screen,
      // draw it at one canvas pixel per CSS pixel and scale it up.
      const bpx = Math.min(px, 1);
      if (bpx < px) {
        const bg = this.bg || (this.bg = canvas(1, 1));
        const bw = Math.round(W * bpx);
        const bh = Math.round(H * bpx);
        if (bg.width !== bw || bg.height !== bh) {
          bg.width = bw;
          bg.height = bh;
        }
        const b = bg.getContext('2d', { alpha: false });
        b.setTransform(bpx, 0, 0, bpx, 0, 0);
        this.drawBackground(b);
        ctx.setTransform(1, 0, 0, 1, 0, 0);
        ctx.drawImage(bg, 0, 0, this.canvas.width, this.canvas.height);
      } else {
        ctx.setTransform(px, 0, 0, px, 0, 0);
        this.drawBackground(ctx);
      }

      const sx = this.shake ? rand(-this.shake, this.shake) : 0;
      const sy = this.shake ? rand(-this.shake, this.shake) : 0;
      const s = this.scale * px;
      ctx.setTransform(s, 0, 0, s, (-this.camX * this.scale + sx) * px, (-this.camY * this.scale + sy) * px);
      this.drawWorld();

      ctx.setTransform(px, 0, 0, px, 0, 0);
      this.drawStreaks();
      if (this.flash > 0) {
        ctx.fillStyle = `rgba(120,230,255,${this.flash * 0.18})`;
        ctx.fillRect(0, 0, W, H);
      }
      this.drawHud();
    }

    // A small canvas drawn once and reused, kept until the next resize.
    sprite(key, w, h, draw) {
      let c = this.sprites[key];
      if (!c) {
        c = this.sprites[key] = canvas(w * this.px, h * this.px);
        const x = c.getContext('2d');
        x.scale(c.width / w, c.height / h);
        draw(x);
      }
      return c;
    }

    drawStreaks() {
      const { ctx, W, H } = this;
      const a = this.state === 'dead' ? 0 : (this.sf - 0.25) * 0.5;
      if (a <= 0) return;
      const img = this.sprite('streak', 64, 1, (x) => {
        const g = x.createLinearGradient(0, 0, 64, 0);
        g.addColorStop(0, 'rgba(255,200,255,1)');
        g.addColorStop(1, 'rgba(255,200,255,0)');
        x.fillStyle = g;
        x.fillRect(0, 0, 64, 1);
      });
      ctx.save();
      ctx.globalCompositeOperation = 'lighter';
      ctx.globalAlpha = Math.min(1, a);
      for (const s of this.streaks) {
        const len = s.l * W * (0.5 + this.sf);
        const x = W - ((((this.t * s.v * 1.8 + s.o) % 1.3) * (W + len * 2)) | 0) + len;
        ctx.drawImage(img, x, s.y * H, len, 1.5);
      }
      ctx.restore();
    }

    drawBackground(ctx) {
      const { W, H, t } = this;
      const yRef = this.camY + this.viewH * 0.6 - 400;
      const hz = clamp(H * 0.62 - yRef * this.scale * 0.08, H * 0.4, H * 0.8);
      const sky = ctx.createLinearGradient(0, 0, 0, hz);
      sky.addColorStop(0, '#05000c');
      sky.addColorStop(0.7, '#14002a');
      sky.addColorStop(1, '#2a0040');
      ctx.fillStyle = sky;
      ctx.fillRect(0, 0, W, hz);
      ctx.fillStyle = '#07000f';
      ctx.fillRect(0, hz, W, H - hz);

      const cam = this.camX * this.scale;
      for (const s of this.stars) {
        const x = (((s.x * W - cam * 0.015 * s.z) % W) + W) % W;
        const a = 0.35 + 0.35 * Math.sin(t * 1.5 + s.p);
        ctx.fillStyle = `rgba(255,220,255,${a * s.z})`;
        ctx.fillRect(x, s.y * H, s.z * 2, s.z * 2);
      }

      // Synthwave sun, striped in the current flag, pulsing with the beat.
      const beat = this.sound.ac ? Math.pow(1 - ((this.sound.ac.currentTime * this.sound.bpm) / 60) % 1, 3) : 0;
      const lvl = Math.min(1, this.sound.level || 0);
      const r0 = Math.min(W, H) * 0.24;
      const r = r0 * (1 + 0.015 * beat * lvl);
      const cx = W * 0.68;
      const cy = hz - r * 0.3;
      ctx.save();
      ctx.beginPath();
      ctx.rect(0, 0, W, hz);
      ctx.clip();
      if (this.flagFade < 1) this.drawSun(ctx, cx, cy, r0, r, this.prevFlag, 1 - this.flagFade);
      this.drawSun(ctx, cx, cy, r0, r, this.flagIdx, this.flagFade);
      ctx.restore();

      for (const [par, base, amp, col, fill] of [
        [0.04, 0.05, 0.11, 'rgba(160,40,200,0.45)', '#0b0018'],
        [0.09, 0.02, 0.07, 'rgba(255,60,240,0.7)', '#090014'],
      ]) {
        ctx.beginPath();
        ctx.moveTo(0, hz);
        for (let x = 0; x <= W + 16; x += 16) {
          const u = (x + cam * par) / 140;
          const y = hz - H * base - H * amp * (0.5 + 0.3 * Math.sin(u) + 0.15 * Math.sin(u * 2.3 + 1) + 0.08 * Math.sin(u * 5.1 + 2));
          ctx.lineTo(x, y);
        }
        ctx.lineTo(W, hz);
        ctx.closePath();
        ctx.fillStyle = fill;
        ctx.fill();
        ctx.strokeStyle = col;
        ctx.lineWidth = 1.5;
        ctx.stroke();
      }

      ctx.save();
      ctx.beginPath();
      ctx.rect(0, hz, W, H - hz);
      ctx.clip();
      ctx.strokeStyle = `rgba(200,0,200,${0.3 + 0.2 * beat * lvl})`;
      ctx.lineWidth = 1;
      const depth = H - hz;
      ctx.beginPath();
      for (let i = 1; i < 26; i++) {
        const y = hz + depth * (1 / (1 + (26 - i) * 0.35)) ** 1.15;
        ctx.moveTo(0, y);
        ctx.lineTo(W, y);
      }
      const spacing = 90;
      const off = (cam * 0.6) % spacing;
      const vx = W / 2;
      for (let x = -W * 3 - off; x < W * 4; x += spacing) {
        ctx.moveTo(vx + (x - vx) * 0.02, hz);
        ctx.lineTo(x, H);
      }
      ctx.stroke();
      const glow = ctx.createLinearGradient(0, hz - 2, 0, hz + 30);
      glow.addColorStop(0, 'rgba(255,60,240,0.5)');
      glow.addColorStop(1, 'rgba(255,60,240,0)');
      ctx.fillStyle = glow;
      ctx.fillRect(0, hz - 2, W, 32);
      ctx.restore();
    }

    // The sun of flag `fi`, drawn once at radius r0 and scaled to r.
    drawSun(ctx, cx, cy, r0, r, fi, alpha) {
      const colors = FLAGS[fi].colors;
      const n = colors.length;
      const d = 2 * r0;
      const disc = this.sprite('sun' + fi, d, d, (x) => {
        x.beginPath();
        x.arc(r0, r0, r0, 0, TAU);
        x.clip();
        const bh = d / n;
        for (let i = 0; i < n; i++) {
          x.fillStyle = colors[i];
          x.fillRect(0, i * bh, d, bh + 1);
        }
        x.globalCompositeOperation = 'destination-out';
        for (let k = 0; k < 7; k++) x.fillRect(0, r0 * (1.05 + k * 0.14), d, 1 + k * 1.6);
      });
      const h = 3.2 * r0;
      const halo = this.sprite('halo' + fi, h, h, (x) => {
        const mid = colors[Math.floor(n / 2)];
        const g = x.createRadialGradient(h / 2, h / 2, r0 * 0.8, h / 2, h / 2, r0 * 1.6);
        g.addColorStop(0, rgba(mid, 0.6));
        g.addColorStop(1, rgba(mid, 0));
        x.fillStyle = g;
        x.fillRect(0, 0, h, h);
      });
      const k = r / r0;
      ctx.globalAlpha = alpha * 0.85;
      ctx.drawImage(disc, cx - r, cy - r, d * k, d * k);
      ctx.globalAlpha = alpha * 0.35;
      ctx.globalCompositeOperation = 'lighter';
      ctx.drawImage(halo, cx - h * k * 0.5, cy - h * k * 0.5, h * k, h * k);
      ctx.globalCompositeOperation = 'source-over';
      ctx.globalAlpha = 1;
    }

    drawPiece(pc, left, right, bottom) {
      const { ctx, t } = this;
      const F = pc.floor;
      const xs = pc.xs;
      const ys = pc.ys;
      const T = pc.thick;
      // Visible floor range.
      const a = pc.floorIdx(left);
      const b = Math.min(F.length - 1, pc.floorIdx(right) + 1);

      const path = () => {
        ctx.beginPath();
        ctx.moveTo(xs[F[a]], ys[F[a]]);
        for (let k = a + 1; k <= b; k++) ctx.lineTo(xs[F[k]], ys[F[k]]);
      };

      // Body of the ground: down out of sight, or a slab's thickness.
      const g = ctx.createLinearGradient(0, pc.minY, 0, T ? pc.maxY + T : pc.maxY + 600);
      g.addColorStop(0, 'rgba(40,0,70,0.96)');
      g.addColorStop(0.3, 'rgba(16,0,34,0.94)');
      g.addColorStop(1, T ? 'rgba(16,0,34,0.94)' : 'rgba(5,0,12,0.75)');
      path();
      if (T) for (let k = b; k >= a; k--) ctx.lineTo(xs[F[k]], ys[F[k]] + T);
      else {
        ctx.lineTo(xs[F[b]], bottom);
        ctx.lineTo(xs[F[a]], bottom);
      }
      ctx.closePath();
      ctx.fillStyle = g;
      ctx.fill();

      if (T) {
        // The slab's underside: the low road's ceiling.
        ctx.beginPath();
        ctx.moveTo(xs[F[a]], ys[F[a]] + T);
        for (let k = a + 1; k <= b; k++) ctx.lineTo(xs[F[k]], ys[F[k]] + T);
        ctx.strokeStyle = 'rgba(160,40,200,0.8)';
        ctx.lineWidth = 2.5;
        ctx.stroke();
      } else {
        // Circuit traces hanging off the surface.
        ctx.strokeStyle = 'rgba(200,0,200,0.28)';
        ctx.lineWidth = 2;
        ctx.beginPath();
        const dots = [];
        for (let k = a; k <= b; k++) {
          const i = F[k];
          if (i % 8) continue;
          const h = 30 + ((i * 37) % 90);
          const jog = (i % 3) - 1;
          const x = xs[i];
          const y = ys[i];
          ctx.moveTo(x, y + 10);
          ctx.lineTo(x, y + h * 0.5);
          ctx.lineTo(x + jog * 14, y + h * 0.5 + 14);
          ctx.lineTo(x + jog * 14, y + h);
          dots.push(x + jog * 14, y + h);
        }
        ctx.stroke();
        ctx.fillStyle = 'rgba(255,90,240,0.45)';
        for (let k = 0; k < dots.length; k += 2) ctx.fillRect(dots[k] - 3, dots[k + 1] - 3, 6, 6);
      }

      // Loops: a ring of track standing on the floor.
      for (const [i0, i1] of pc.loops) {
        if (xs[i0] < right + 400 && xs[i0] > left - 400) this.drawLoop(pc, i0, i1);
      }

      // Neon edge, drawn wide-and-faint then thin-and-bright instead of shadowBlur.
      path();
      ctx.strokeStyle = 'rgba(255,60,240,0.2)';
      ctx.lineWidth = 12;
      ctx.lineJoin = 'round';
      ctx.stroke();
      ctx.strokeStyle = '#ff5cf4';
      ctx.lineWidth = 3;
      ctx.stroke();
      // Cliff faces at the ends.
      ctx.beginPath();
      if (xs[F[a]] >= left - 20 && a === 0) {
        ctx.moveTo(pc.x0, T ? pc.ys[0] + T : bottom);
        ctx.lineTo(pc.x0, pc.ys[0]);
      }
      if (b === F.length - 1 && xs[F[b]] <= right + 20) {
        ctx.moveTo(pc.x1, pc.y1);
        ctx.lineTo(pc.x1, T ? pc.y1 + T : bottom);
      }
      ctx.stroke();

      // Data pulses racing along the surface.
      if (!this.pulse) {
        this.pulse = ctx.createLinearGradient(-50, 0, 0, 0);
        this.pulse.addColorStop(0, 'rgba(255,255,255,0)');
        this.pulse.addColorStop(1, 'rgba(255,255,255,0.9)');
      }
      for (let q = 0; q < 2; q++) {
        const s = (t * 900 + q * 700 + pc.x0) % (pc.len + 300);
        if (s > pc.len) continue;
        const pt = pc.at(s);
        if (pt.loop || pt.x < left || pt.x > right) continue;
        ctx.save();
        ctx.translate(pt.x, pt.y);
        ctx.rotate(pt.a);
        ctx.fillStyle = this.pulse;
        ctx.fillRect(-50, -1.5, 50, 3);
        ctx.restore();
      }

      // Boost pads.
      for (const bo of pc.boosts) {
        const pt = pc.at(bo.s);
        if (pt.x < left || pt.x > right) continue;
        ctx.save();
        ctx.translate(pt.x, pt.y);
        ctx.rotate(pt.a);
        ctx.globalCompositeOperation = 'lighter';
        for (let c = 0; c < 3; c++) {
          const on = (Math.floor(t * 12) - c) % 3 === 0;
          ctx.strokeStyle = on ? '#ffffff' : '#5bcefa';
          ctx.globalAlpha = on ? 1 : 0.6;
          ctx.lineWidth = 4;
          ctx.beginPath();
          const x = -20 + c * 16;
          ctx.moveTo(x, -16);
          ctx.lineTo(x + 10, -6);
          ctx.lineTo(x, 4);
          ctx.stroke();
        }
        ctx.restore();
      }
    }

    drawLoop(pc, i0, i1) {
      const { ctx } = this;
      const xs = pc.xs;
      const ys = pc.ys;
      const as = pc.as;
      let cx = 0;
      let cy = 0;
      for (let i = i0; i <= i1; i++) {
        cx += xs[i];
        cy += ys[i];
      }
      cx /= i1 - i0 + 1;
      cy /= i1 - i0 + 1;
      const R = Math.hypot(xs[i0] - cx, ys[i0] - cy);
      // Faint spokes and the ring's body outside the running surface.
      ctx.strokeStyle = 'rgba(200,0,200,0.18)';
      ctx.lineWidth = 2;
      ctx.beginPath();
      for (let k = 0; k < 12; k++) {
        const a = (k / 12) * TAU + this.t * 0.4;
        ctx.moveTo(cx + Math.cos(a) * R * 0.15, cy + Math.sin(a) * R * 0.15);
        ctx.lineTo(cx + Math.cos(a) * R, cy + Math.sin(a) * R);
      }
      ctx.stroke();
      ctx.beginPath();
      ctx.arc(cx, cy, R + 11, 0, TAU);
      ctx.strokeStyle = 'rgba(30,0,55,0.97)';
      ctx.lineWidth = 22;
      ctx.stroke();
      ctx.beginPath();
      ctx.arc(cx, cy, R + 22, 0, TAU);
      ctx.strokeStyle = 'rgba(160,40,200,0.6)';
      ctx.lineWidth = 2;
      ctx.stroke();
      ctx.beginPath();
      ctx.moveTo(xs[i0], ys[i0]);
      for (let i = i0 + 1; i <= i1; i++) ctx.lineTo(xs[i], ys[i]);
      ctx.strokeStyle = 'rgba(255,60,240,0.2)';
      ctx.lineWidth = 12;
      ctx.stroke();
      ctx.strokeStyle = '#ff5cf4';
      ctx.lineWidth = 3;
      ctx.stroke();
      // Chevrons around the ring, chasing in the running direction.
      ctx.fillStyle = 'rgba(91,206,250,0.8)';
      const n = i1 - i0;
      for (let k = 0; k < 16; k++) {
        const i = i0 + Math.floor(((k / 16 + this.t * 0.25) % 1) * n);
        ctx.save();
        ctx.translate(xs[i] - Math.sin(as[i]) * 11, ys[i] + Math.cos(as[i]) * 11);
        ctx.rotate(as[i]);
        ctx.fillRect(-4, -2, 8, 4);
        ctx.restore();
      }
    }

    // A cave's roof: rock from the line up out of sight.
    drawRoof(r, left, right, top) {
      const { ctx } = this;
      const { xs, ys } = r;
      const a = r.idx(left);
      const b = Math.min(xs.length - 1, r.idx(right) + 1);
      let low = -Infinity;
      for (let k = a; k <= b; k++) low = Math.max(low, ys[k]);
      const g = ctx.createLinearGradient(0, low - 500, 0, low);
      g.addColorStop(0, 'rgba(5,0,12,0.9)');
      g.addColorStop(0.7, 'rgba(16,0,34,0.95)');
      g.addColorStop(1, 'rgba(40,0,70,0.97)');
      ctx.beginPath();
      ctx.moveTo(xs[a], top);
      for (let k = a; k <= b; k++) ctx.lineTo(xs[k], ys[k]);
      ctx.lineTo(xs[b], top);
      ctx.closePath();
      ctx.fillStyle = g;
      ctx.fill();

      // Circuit traces running up into the rock.
      ctx.strokeStyle = 'rgba(200,0,200,0.22)';
      ctx.lineWidth = 2;
      ctx.beginPath();
      for (let k = a; k <= b; k++) {
        const i = Math.round(xs[k] / (DS * 4));
        if (i % 2) continue;
        const h = 25 + ((i * 53) % 80);
        const jog = (i % 3) - 1;
        ctx.moveTo(xs[k], ys[k] - 10);
        ctx.lineTo(xs[k], ys[k] - h * 0.5);
        ctx.lineTo(xs[k] + jog * 14, ys[k] - h * 0.5 - 14);
        ctx.lineTo(xs[k] + jog * 14, ys[k] - h);
      }
      ctx.stroke();

      ctx.beginPath();
      if (a === 0) ctx.moveTo(xs[0], top);
      else ctx.moveTo(xs[a], ys[a]);
      for (let k = a; k <= b; k++) ctx.lineTo(xs[k], ys[k]);
      if (b === xs.length - 1) ctx.lineTo(xs[b], top);
      ctx.lineJoin = 'round';
      ctx.strokeStyle = 'rgba(255,60,240,0.2)';
      ctx.lineWidth = 12;
      ctx.stroke();
      ctx.strokeStyle = '#ff5cf4';
      ctx.lineWidth = 3;
      ctx.stroke();
    }

    drawWorld() {
      const { ctx, t } = this;
      const left = this.camX - 60;
      const right = this.camX + this.viewW + 60;
      const top = this.camY - 40;
      const bottom = this.camY + this.viewH + 40;

      // Shade the inside of tunnels.
      for (const r of this.roofs) {
        if (!r.under || r.x0 > right || r.x1 < left) continue;
        const { xs, ys } = r;
        if (r.fade) {
          const g = ctx.createLinearGradient(r.x0, 0, r.x1, 0);
          const w = r.x1 - r.x0;
          g.addColorStop(0, 'rgba(5,0,12,0)');
          g.addColorStop((r.fade[0] - r.x0) / w, 'rgba(5,0,12,0.5)');
          g.addColorStop((r.fade[1] - r.x0) / w, 'rgba(5,0,12,0.5)');
          g.addColorStop(1, 'rgba(5,0,12,0)');
          ctx.fillStyle = g;
        } else ctx.fillStyle = 'rgba(5,0,12,0.5)';
        const a = r.idx(left);
        const b = Math.min(xs.length - 1, r.idx(right) + 1);
        const step = r.slab ? 4 : 1;
        ctx.beginPath();
        ctx.moveTo(xs[a], ys[a]);
        for (let k = a; k <= b; k += step) ctx.lineTo(xs[k], ys[k]);
        ctx.lineTo(xs[b], ys[b]);
        for (let k = b; k >= a; k -= step) {
          const f = r.under.floorAt(xs[k]);
          ctx.lineTo(xs[k], f ? f.y : ys[k]);
        }
        ctx.fill();
      }
      for (const pc of this.pieces) {
        if (pc.x0 > right + 400 || pc.x1 < left - 400) continue;
        this.drawPiece(pc, left, right, bottom);
      }
      for (const r of this.roofs) {
        if (r.slab || r.x0 > right || r.x1 < left) continue;
        this.drawRoof(r, left, right, top);
      }

      for (const w of this.walls) {
        if (!w.alive || w.x > right || w.x + w.w < left) continue;
        ctx.fillStyle = 'rgba(255,42,109,0.18)';
        ctx.fillRect(w.x - 6, w.y - w.h - 6, w.w + 12, w.h + 6);
        ctx.fillStyle = 'rgba(255,42,109,0.25)';
        ctx.fillRect(w.x, w.y - w.h, w.w, w.h);
        ctx.strokeStyle = '#ff2a6d';
        ctx.lineWidth = 2.5;
        ctx.strokeRect(w.x, w.y - w.h, w.w, w.h);
        ctx.fillStyle = 'rgba(255,170,60,0.8)';
        for (let y = w.y - w.h + 6; y < w.y - 4; y += 9) {
          ctx.globalAlpha = 0.3 + 0.35 * (1 + Math.sin(t * 20 + y * 0.7 + w.x));
          ctx.fillRect(w.x + 4, y, w.w - 8, 2.5);
        }
        ctx.globalAlpha = 1;
      }

      for (const o of this.pylons) {
        if (o.x > right || o.x + o.w < left) continue;
        this.drawPylon(o, top, bottom);
      }
      for (const z of this.powers) {
        if (z.taken || z.x0 > right + 60 || z.x0 < left - 60) continue;
        this.drawPower(z, top);
      }

      for (const c of this.crystals) {
        if (c.x > right || c.x < left) continue;
        const col = this.flagColor(c.i);
        const y = c.y + Math.sin(t * 3 + c.x * 0.02) * 4;
        const hw = 3 + 9 * Math.abs(Math.cos(t * 2.2 + c.x * 0.013));
        ctx.fillStyle = rgba(col, 0.22);
        ctx.beginPath();
        ctx.arc(c.x, y, 17, 0, TAU);
        ctx.fill();
        ctx.fillStyle = col;
        ctx.beginPath();
        ctx.moveTo(c.x, y - 15);
        ctx.lineTo(c.x + hw, y);
        ctx.lineTo(c.x, y + 15);
        ctx.lineTo(c.x - hw, y);
        ctx.closePath();
        ctx.fill();
        ctx.strokeStyle = 'rgba(255,255,255,0.85)';
        ctx.lineWidth = 1.2;
        ctx.stroke();
      }

      this.drawTrail();

      const p = this.p;
      if (this.state !== 'dead') {
        for (const g of this.ghosts) this.drawFox(g.x, g.y, g.rot, (g.life / 0.2) * 0.35, 1.2);
        this.drawFox(p.x, p.y, p.rot, 1, p.dashT > 0 ? 1.2 : 1);
        if (this.state === 'play') this.drawDashMeter();
      }

      ctx.save();
      ctx.globalCompositeOperation = 'lighter';
      for (const q of this.particles) {
        ctx.globalAlpha = Math.max(0, q.life / q.max);
        ctx.fillStyle = q.color;
        ctx.fillRect(q.x - q.size / 2, q.y - q.size / 2, q.size, q.size);
      }
      ctx.restore();
    }

    // A firewall pylon, cut to what is on screen. `end` says which end faces the gap.
    drawPylon(o, top, bottom) {
      const { ctx, t } = this;
      const y0 = Math.max(o.y0, top - 20);
      const y1 = Math.min(o.y1, bottom + 20);
      if (y1 <= y0) return;
      ctx.fillStyle = 'rgba(255,42,109,0.16)';
      ctx.fillRect(o.x - 6, y0, o.w + 12, y1 - y0);
      ctx.fillStyle = 'rgba(40,0,30,0.9)';
      ctx.fillRect(o.x, y0, o.w, y1 - y0);
      ctx.strokeStyle = '#ff2a6d';
      ctx.lineWidth = 2.5;
      ctx.beginPath();
      ctx.moveTo(o.x, y0);
      ctx.lineTo(o.x, y1);
      ctx.moveTo(o.x + o.w, y0);
      ctx.lineTo(o.x + o.w, y1);
      ctx.stroke();
      // Crackling bands near the gap, and a lip across it.
      const gy = o.end ? o.y1 : o.y0;
      const dir = o.end ? -1 : 1;
      ctx.fillStyle = 'rgba(255,170,60,0.8)';
      for (let k = 1; k < 9; k++) {
        const y = gy + dir * k * 10;
        if (y < y0 || y > y1) continue;
        ctx.globalAlpha = (0.3 + 0.35 * (1 + Math.sin(t * 20 + k * 0.9 + o.x))) * (1 - k / 10);
        ctx.fillRect(o.x + 5, y, o.w - 10, 2.5);
      }
      ctx.globalAlpha = 1;
      if (gy >= top - 20 && gy <= bottom + 20) {
        ctx.fillStyle = '#ff2a6d';
        ctx.fillRect(o.x - 7, o.end ? gy - 12 : gy, o.w + 14, 12);
        ctx.fillStyle = 'rgba(255,200,220,0.9)';
        ctx.fillRect(o.x - 7, o.end ? gy - 3 : gy, o.w + 14, 3);
      }
    }

    // A power-up: a beam of light from the ground up, with its icon floating in it.
    drawPower(z, top) {
      const { ctx, t } = this;
      const col = z.kind === 'wings' ? '#5bcefa' : '#ffa64d';
      const g = ctx.createLinearGradient(0, z.y0, 0, Math.max(top, z.y0 - 900));
      g.addColorStop(0, rgba(col, 0.45));
      g.addColorStop(1, rgba(col, 0));
      ctx.fillStyle = g;
      ctx.fillRect(z.x0 - 22, Math.max(top, z.y0 - 900), 44, z.y0 - Math.max(top, z.y0 - 900));
      ctx.fillStyle = rgba(col, 0.9);
      ctx.fillRect(z.x0 - 1.5, Math.max(top, z.y0 - 900), 3, z.y0 - Math.max(top, z.y0 - 900));
      const cy = z.y0 - 90 + Math.sin(t * 3) * 8;
      ctx.save();
      ctx.globalCompositeOperation = 'lighter';
      ctx.fillStyle = rgba(col, 0.25 + 0.1 * Math.sin(t * 6));
      ctx.beginPath();
      ctx.arc(z.x0, cy, 34, 0, TAU);
      ctx.fill();
      ctx.restore();
      ctx.save();
      ctx.translate(z.x0, cy);
      if (z.kind === 'wings') {
        ctx.translate(6, 10);
        ctx.scale(-0.8, 0.8);
        this.drawWing(0.3 + 0.25 * Math.sin(t * 7), '#ffffff', '#5bcefa');
        ctx.scale(-1, 1);
        ctx.translate(16, 0);
        this.drawWing(0.3 + 0.25 * Math.sin(t * 7), '#ffffff', '#5bcefa');
      } else {
        this.drawCurl(17, t * 4);
      }
      ctx.restore();
    }

    // A wing with its root at (0, 0), reaching back and up; `ang` raises it.
    drawWing(ang, fill, edge) {
      const { ctx } = this;
      ctx.save();
      ctx.rotate(ang);
      ctx.beginPath();
      ctx.moveTo(0, -2);
      ctx.quadraticCurveTo(-10, -18, -30, -24);
      ctx.quadraticCurveTo(-42, -26, -48, -21);
      ctx.lineTo(-37, -14);
      ctx.lineTo(-42, -8);
      ctx.lineTo(-28, -8);
      ctx.lineTo(-31, -1);
      ctx.lineTo(-17, -3);
      ctx.lineTo(-15, 4);
      ctx.closePath();
      ctx.fillStyle = fill;
      ctx.globalAlpha *= 0.9;
      ctx.fill();
      ctx.strokeStyle = edge;
      ctx.lineWidth = 1.6;
      ctx.stroke();
      ctx.beginPath();
      ctx.moveTo(-6, -6);
      ctx.quadraticCurveTo(-20, -14, -38, -19);
      ctx.stroke();
      ctx.restore();
    }

    // The fox curled up, centred on (0, 0) and turned by `spin`.
    drawCurl(r, spin) {
      const { ctx } = this;
      ctx.save();
      ctx.rotate(spin);
      const fills = this.ballFills || (this.ballFills = {});
      if (!fills[r]) {
        fills[r] = ctx.createRadialGradient(-r * 0.35, -r * 0.35, 1, 0, 0, r);
        fills[r].addColorStop(0, '#ffb565');
        fills[r].addColorStop(1, '#d9561a');
      }
      ctx.fillStyle = fills[r];
      ctx.beginPath();
      ctx.arc(0, 0, r, 0, TAU);
      ctx.fill();
      // Ears poking out.
      ctx.fillStyle = '#c2551a';
      for (const a of [-0.5, -0.1]) {
        ctx.beginPath();
        ctx.moveTo(Math.cos(a - 0.2) * r * 0.9, Math.sin(a - 0.2) * r * 0.9);
        ctx.lineTo(Math.cos(a) * r * 1.35, Math.sin(a) * r * 1.35);
        ctx.lineTo(Math.cos(a + 0.2) * r * 0.9, Math.sin(a + 0.2) * r * 0.9);
        ctx.fill();
      }
      // The tail wrapped around, white tip and all.
      ctx.lineCap = 'round';
      ctx.strokeStyle = '#f2781f';
      ctx.lineWidth = r * 0.42;
      ctx.beginPath();
      ctx.arc(0, 0, r * 0.62, 0.9, 3.6);
      ctx.stroke();
      ctx.strokeStyle = '#fff3e6';
      ctx.beginPath();
      ctx.arc(0, 0, r * 0.62, 3.0, 3.6);
      ctx.stroke();
      // A cyber stripe and a closed eye.
      ctx.strokeStyle = 'rgba(91,206,250,0.9)';
      ctx.lineWidth = 1.3;
      ctx.beginPath();
      ctx.arc(0, 0, r * 0.88, 4.2, 5.4);
      ctx.stroke();
      ctx.strokeStyle = '#1c0705';
      ctx.lineWidth = 1.4;
      ctx.beginPath();
      ctx.arc(r * 0.25, -r * 0.05, r * 0.18, 0.2, Math.PI - 0.2);
      ctx.stroke();
      ctx.restore();
    }

    dashAvail() {
      const p = this.p;
      return p.dashT <= 0 && p.dashCd <= 0 && p.dashReady;
    }

    // A small bar over the fox: fills while the dash recharges, flashes when it
    // is back, then fades away. After an air dash it stays, dim, until landing.
    drawDashMeter() {
      const { ctx } = this;
      const p = this.p;
      if (p.mode) {
        // With a power-up the bar shows how much of it is left; as a ball it
        // turns red when the momentum runs low.
        const z = p.zone;
        const w = 46;
        const x = p.x - w / 2;
        const y = p.y - (p.mode === 'ball' ? 66 : 84);
        const fill = clamp((z.x1 - p.x) / (z.x1 - z.x0), 0, 1);
        const low = p.mode === 'ball' && p.ground && p.v < 380;
        ctx.save();
        ctx.fillStyle = 'rgba(5,0,12,0.7)';
        ctx.fillRect(x - 2, y - 2, w + 4, 10);
        ctx.fillStyle = low ? (Math.sin(this.t * 30) > 0 ? '#ff2a6d' : '#ffb000') : p.mode === 'wings' ? '#bff0ff' : '#ffa64d';
        ctx.fillRect(x, y, w * fill, 6);
        ctx.strokeStyle = low ? '#ff2a6d' : 'rgba(255,255,255,0.7)';
        ctx.lineWidth = 1.5;
        ctx.strokeRect(x - 2, y - 2, w + 4, 10);
        ctx.restore();
        return;
      }
      const locked = !p.dashReady && p.dashCd <= 0;
      const charging = p.dashCd > 0;
      const flash = this.dashFlash;
      if (!charging && !locked && flash <= 0) return;
      const w = 46;
      const h = 6;
      const x = p.x - w / 2;
      const y = p.y - 84;
      const fill = charging ? 1 - p.dashCd / DASH_CD : 1;
      ctx.save();
      ctx.globalAlpha = charging || locked ? 1 : flash / 0.45;
      ctx.fillStyle = 'rgba(5,0,12,0.7)';
      ctx.fillRect(x - 2, y - 2, w + 4, h + 4);
      if (locked) {
        ctx.fillStyle = 'rgba(160,40,200,0.35)';
        ctx.fillRect(x, y, w, h);
      } else {
        ctx.fillStyle = flash > 0 ? '#ffffff' : '#5bcefa';
        ctx.fillRect(x, y, w * fill, h);
      }
      ctx.strokeStyle = locked ? 'rgba(255,92,244,0.5)' : flash > 0 ? 'rgba(255,255,255,0.9)' : 'rgba(91,206,250,0.8)';
      ctx.lineWidth = 1.5;
      ctx.strokeRect(x - 2, y - 2, w + 4, h + 4);
      ctx.restore();
    }

    // Where the trail starts, in world space: inside the fox's rump, so its
    // front end is always hidden under the body, whatever the tail is doing.
    trailRoot() {
      const p = this.p;
      const ball = p.mode === 'ball';
      const lx = ball ? 0 : -6 * 1.1;
      const ly = ball ? -BALL_R : -28 * 1.1;
      const c = Math.cos(p.rot);
      const s = Math.sin(p.rot);
      return { x: p.x + c * lx - s * ly, y: p.y + s * lx + c * ly };
    }

    drawTrail() {
      const { ctx, trail } = this;
      const n = trail.length;
      if (n < 4 || this.state === 'dead') return;
      const colors = this.flag().colors;
      const m = colors.length;
      const thick = 22;
      // Smooth the path the tail took (it kinks when the fox lands or turns),
      // then give each point a normal so the ribbon bends through loops.
      const cx = new Float32Array(n);
      const cy = new Float32Array(n);
      for (let k = 0; k < n; k++) {
        let sx = 0;
        let sy = 0;
        let w = 0;
        for (let j = Math.max(0, k - 2); j <= Math.min(n - 1, k + 2); j++) {
          sx += trail[j].x;
          sy += trail[j].y;
          w++;
        }
        // Keep the head pinned to the tail so the ribbon doesn't detach.
        const f = (n - 1 - k) / 3;
        const keep = f < 1 ? 1 - f : 0;
        cx[k] = lerp(sx / w, trail[k].x, keep);
        cy[k] = lerp(sy / w, trail[k].y, keep);
      }
      const nx = new Float32Array(n);
      const ny = new Float32Array(n);
      for (let k = 0; k < n; k++) {
        const a = Math.max(0, k - 2);
        const b = Math.min(n - 1, k + 2);
        const dx = cx[b] - cx[a];
        const dy = cy[b] - cy[a];
        const l = Math.hypot(dx, dy) || 1;
        nx[k] = -dy / l;
        ny[k] = dx / l;
      }
      // Each stripe's edges: the ribbon fans out a little and ripples as it ages,
      // then narrows to a point.
      const edge = (j, k, out) => {
        const age = (n - 1 - k) / (n - 1);
        // Narrow at the front too, to fit under the body.
        const front = Math.min(1, 0.3 + (n - 1 - k) * 0.2);
        const w = thick * (1 + age * 0.6) * Math.min(1, (1 - age) * 3) * front;
        const o = (j / m - 0.5) * w + Math.sin(k * 0.45 - this.t * 14) * 4 * age + out;
        return [cx[k] + nx[k] * o, cy[k] + ny[k] * o];
      };
      // Draw a curve through the points with quadratic midpoints, so it has no corners.
      const curve = (pts, start) => {
        if (start) ctx.moveTo(pts[0][0], pts[0][1]);
        else ctx.lineTo(pts[0][0], pts[0][1]);
        for (let i = 1; i < pts.length - 1; i++) {
          ctx.quadraticCurveTo(pts[i][0], pts[i][1], (pts[i][0] + pts[i + 1][0]) / 2, (pts[i][1] + pts[i + 1][1]) / 2);
        }
        const e = pts[pts.length - 1];
        ctx.lineTo(e[0], e[1]);
      };
      // One gradient along the ribbon fades every stripe out the same way.
      const hx = cx[n - 1];
      const hy = cy[n - 1];
      let tx = cx[0];
      let ty = cy[0];
      if (Math.hypot(tx - hx, ty - hy) < 1) tx = hx - 1;
      const lower = [];
      const upper = [];
      for (let i = 0; i < m; i++) {
        lower.length = upper.length = 0;
        for (let k = n - 1; k >= 0; k--) {
          // Stripes overlap the next by a hair, which it then covers: no seams.
          lower.push(edge(i, k, 0));
          upper.push(edge(i + 1, k, i < m - 1 ? 0.6 : 0));
        }
        upper.reverse();
        const g = ctx.createLinearGradient(hx, hy, tx, ty);
        g.addColorStop(0, rgba(colors[i], 0.95));
        g.addColorStop(0.55, rgba(colors[i], 0.6));
        g.addColorStop(1, rgba(colors[i], 0));
        ctx.beginPath();
        curve(lower, true);
        curve(upper, false);
        ctx.closePath();
        ctx.fillStyle = g;
        ctx.fill();
      }
    }

    // The fox, facing right with its feet at (0, 0) before rotation.
    drawFox(x, y, rot, alpha, stretch) {
      const { ctx } = this;
      const p = this.p;
      const air = !p.ground;
      const ph = air ? p.airPh : p.phase % 1;
      const sp = this.sf || 0;
      const g = (1 - Math.cos(TAU * ph)) / 2; // 0 = stretched out, 1 = gathered
      const bob = air ? 0 : -2.5 * g;
      const sq = p.squash;

      ctx.save();
      ctx.globalAlpha = alpha;
      ctx.translate(x, y);
      ctx.rotate(rot);
      if (p.mode === 'ball') {
        ctx.translate(0, -BALL_R * (1 - 0.15 * sq));
        ctx.scale(1 + 0.15 * sq, 1 - 0.15 * sq);
        this.drawCurl(BALL_R, p.roll);
        ctx.restore();
        return;
      }
      ctx.scale(1.1 * stretch * (1 + 0.12 * sq), (1.1 * (1 - 0.2 * sq)) / Math.sqrt(stretch));

      const hip = { x: -15 + 4 * g, y: -27 - 1.5 * g + bob };
      const sh = { x: 15 - 3 * g, y: -28 + bob };

      // A leg: stockinged lower segments and paw, then a muscled upper segment over them.
      const seg = (pts, widths, colors) => {
        ctx.lineCap = 'round';
        for (let i = 1; i < pts.length - 1; i++) {
          ctx.strokeStyle = colors[i];
          ctx.lineWidth = widths[i];
          ctx.beginPath();
          ctx.moveTo(pts[i].x, pts[i].y);
          ctx.lineTo(pts[i + 1].x, pts[i + 1].y);
          ctx.stroke();
        }
        const f = pts[pts.length - 1];
        ctx.fillStyle = '#1c0705';
        ctx.beginPath();
        ctx.ellipse(f.x + 1.5, f.y, 3.6, 2.4, 0, 0, TAU);
        ctx.fill();
        const a = pts[0];
        const b = pts[1];
        ctx.fillStyle = colors[0];
        ctx.beginPath();
        ctx.ellipse((a.x + b.x) / 2, (a.y + b.y) / 2 - 1, Math.hypot(b.x - a.x, b.y - a.y) / 2 + 3, widths[0] / 2, Math.atan2(b.y - a.y, b.x - a.x), 0, TAU);
        ctx.fill();
      };
      const dir = (o, a, l) => ({ x: o.x + Math.sin(a) * l, y: o.y + Math.cos(a) * l });
      // Front leg: shoulder swings, wrist folds on the way forward.
      const front = (q, near) => {
        const c = Math.cos(TAU * q);
        const s = Math.sin(TAU * q);
        const a1 = 0.1 + 0.8 * c;
        const fold = air ? 0.3 : Math.max(0, -s);
        const knee = dir(sh, a1, 14);
        const paw = dir(knee, a1 - 0.15 - fold * 1.7, 13);
        seg([{ x: sh.x, y: sh.y - 2 }, knee, paw], [9, 4.5], near ? ['#ee7420', '#2a0d08'] : ['#a8461a', '#1a0605']);
      };
      // Back leg: thigh, shin and the long hind foot.
      const back = (q, near) => {
        const c = Math.cos(TAU * (q + 0.5));
        const s = Math.sin(TAU * (q + 0.5));
        const a = -0.15 + 0.85 * c;
        const fold = air ? 0.2 : Math.max(0, -s);
        const knee = dir(hip, a + 0.45 + fold * 0.5, 12);
        const hock = dir(knee, a - 0.6 - fold * 0.9, 11);
        const paw = dir(hock, a + 0.1 - fold * 0.2, 7);
        seg([{ x: hip.x, y: hip.y - 3 }, knee, hock, paw], [15, 4.5, 4], near ? ['#ee7420', '#2a0d08', '#2a0d08'] : ['#a8461a', '#1a0605', '#1a0605']);
      };

      // Wings: a downstroke on every flap, a slow beat while gliding, folded on the ground.
      const wings = p.mode === 'wings';
      const root = { x: (hip.x + sh.x) / 2 + 3, y: Math.min(hip.y, sh.y) - 9 };
      const wingAng = !wings ? 0 : p.flapT > 0 ? 0.5 - 1.25 * Math.sin((1 - p.flapT / 0.22) * Math.PI) : air ? 0.35 + 0.12 * Math.sin(this.t * 5) : 0.05;
      if (wings) {
        ctx.save();
        ctx.translate(root.x + 4, root.y - 1);
        this.drawWing(wingAng + 0.18, '#9fdcf5', '#2851a9');
        ctx.restore();
      }

      back(ph + 0.09, false);
      front(ph + 0.09, false);

      // Tail: a tapered, streaming brush.
      const tp = [{ x: hip.x - 9, y: hip.y - 5 }];
      let ang = Math.PI + 0.3 - 0.12 * sp + (air ? clamp(p.vy / 2500, -0.25, 0.25) : 0);
      for (let i = 1; i < 8; i++) {
        ang += -0.045 + Math.sin(this.t * 10 - i * 0.8) * 0.08 * (0.3 + i / 8) * (1 - 0.5 * sp);
        const prev = tp[i - 1];
        tp.push({ x: prev.x + Math.cos(ang) * 7, y: prev.y + Math.sin(ang) * 7 });
      }
      const tw = [3, 5.5, 7.5, 8.5, 8.5, 8, 6, 2.5];
      const tailShape = (from, color) => {
        const L = [];
        const R = [];
        for (let i = from; i < tp.length; i++) {
          const a = tp[Math.max(0, i - 1)];
          const b = tp[Math.min(tp.length - 1, i + 1)];
          const dx = b.x - a.x;
          const dy = b.y - a.y;
          const l = Math.hypot(dx, dy) || 1;
          L.push({ x: tp[i].x - (dy / l) * tw[i], y: tp[i].y + (dx / l) * tw[i] });
          R.push({ x: tp[i].x + (dy / l) * tw[i], y: tp[i].y - (dx / l) * tw[i] });
        }
        const e = tp[tp.length - 1];
        const e2 = tp[tp.length - 2];
        const tip = { x: e.x + (e.x - e2.x) * 0.8, y: e.y + (e.y - e2.y) * 0.8 };
        const pts = L.concat([tip], R.reverse());
        ctx.fillStyle = color;
        ctx.beginPath();
        ctx.moveTo(pts[0].x, pts[0].y);
        for (let i = 1; i < pts.length - 1; i++) {
          const mx = (pts[i].x + pts[i + 1].x) / 2;
          const my = (pts[i].y + pts[i + 1].y) / 2;
          ctx.quadraticCurveTo(pts[i].x, pts[i].y, mx, my);
        }
        ctx.closePath();
        ctx.fill();
      };
      tailShape(0, '#f2781f');
      tailShape(5, '#fff3e6');

      // Body: rump, arched back, deep chest, tucked belly.
      const mx = (hip.x + sh.x) / 2;
      if (!this.foxBody) {
        this.foxBody = ctx.createLinearGradient(0, -42, 0, -14);
        this.foxBody.addColorStop(0, '#ffa64d');
        this.foxBody.addColorStop(1, '#e0601a');
      }
      ctx.fillStyle = this.foxBody;
      ctx.beginPath();
      ctx.moveTo(hip.x - 11, hip.y + 4);
      ctx.quadraticCurveTo(hip.x - 13, hip.y - 9, hip.x - 1, hip.y - 10);
      ctx.quadraticCurveTo(mx, hip.y - 11 - 4 * g, sh.x - 1, sh.y - 9);
      ctx.quadraticCurveTo(sh.x + 11, sh.y - 7, sh.x + 9, sh.y + 5);
      ctx.quadraticCurveTo(sh.x + 2, sh.y + 10, sh.x - 4, sh.y + 8);
      ctx.quadraticCurveTo(mx, hip.y + 3 - 2 * g, hip.x + 5, hip.y + 8);
      ctx.quadraticCurveTo(hip.x - 6, hip.y + 11, hip.x - 11, hip.y + 4);
      ctx.fill();
      // Cyber marking along the flank.
      ctx.strokeStyle = 'rgba(91,206,250,0.9)';
      ctx.lineWidth = 1.3;
      ctx.beginPath();
      ctx.moveTo(hip.x + 1, hip.y - 3);
      ctx.lineTo(mx - 2, hip.y - 4 - 2 * g);
      ctx.lineTo(mx + 3, sh.y - 1);
      ctx.lineTo(sh.x - 5, sh.y - 1);
      ctx.stroke();
      ctx.fillStyle = '#bff0ff';
      ctx.fillRect(hip.x, hip.y - 4, 2.2, 2.2);
      ctx.fillRect(sh.x - 6, sh.y - 2, 2.2, 2.2);

      back(ph, true);
      front(ph, true);
      if (wings) {
        ctx.save();
        ctx.translate(root.x, root.y);
        this.drawWing(wingAng, '#ffffff', '#5bcefa');
        ctx.restore();
      }

      // Neck and head.
      const hb = air ? -1 : Math.sin(TAU * ph + 1) * 1.6;
      const hc = { x: sh.x + 13, y: sh.y - 11 + hb };
      const earBack = air ? 0.8 : 0.3 + 0.7 * sp;
      ctx.fillStyle = '#f2781f';
      ctx.beginPath();
      ctx.moveTo(sh.x - 4, sh.y - 8);
      ctx.quadraticCurveTo(hc.x - 8, hc.y - 8, hc.x - 3, hc.y - 6);
      ctx.lineTo(hc.x + 3, hc.y + 6);
      ctx.quadraticCurveTo(sh.x + 10, sh.y + 2, sh.x + 7, sh.y + 4);
      ctx.closePath();
      ctx.fill();
      ctx.fillStyle = '#fff3e6';
      ctx.beginPath();
      ctx.moveTo(hc.x - 6, hc.y + 3);
      ctx.quadraticCurveTo(hc.x + 2, hc.y + 9, sh.x + 10, sh.y + 2);
      ctx.quadraticCurveTo(sh.x + 9, sh.y + 7, sh.x + 2, sh.y + 7);
      ctx.quadraticCurveTo(sh.x + 3, sh.y - 2, hc.x - 6, hc.y + 3);
      ctx.fill();
      const ear = (bx, color, inner) => {
        const tipX = bx - 1 - earBack * 7;
        const tipY = hc.y - 21 + earBack * 4;
        ctx.fillStyle = color;
        ctx.beginPath();
        ctx.moveTo(bx - 4, hc.y - 5);
        ctx.lineTo(tipX, tipY);
        ctx.lineTo(bx + 4, hc.y - 6);
        ctx.closePath();
        ctx.fill();
        ctx.fillStyle = inner;
        ctx.beginPath();
        ctx.moveTo(bx - 1.5, hc.y - 6.5);
        ctx.lineTo(lerp(bx, tipX, 0.75), lerp(hc.y - 6, tipY, 0.75));
        ctx.lineTo(bx + 2, hc.y - 7);
        ctx.closePath();
        ctx.fill();
        ctx.fillStyle = '#1c0705';
        ctx.beginPath();
        ctx.moveTo(lerp(bx - 4, tipX, 0.7), lerp(hc.y - 5, tipY, 0.7));
        ctx.lineTo(tipX, tipY);
        ctx.lineTo(lerp(bx + 4, tipX, 0.7), lerp(hc.y - 6, tipY, 0.7));
        ctx.closePath();
        ctx.fill();
      };
      ear(hc.x - 5, '#c2551a', '#5a1d0a');
      ctx.fillStyle = '#f7842a';
      ctx.beginPath();
      ctx.ellipse(hc.x, hc.y, 9, 7.5, -0.1, 0, TAU);
      ctx.fill();
      ctx.beginPath();
      ctx.moveTo(hc.x + 3, hc.y - 6);
      ctx.quadraticCurveTo(hc.x + 12, hc.y - 4, hc.x + 20, hc.y + 1);
      ctx.quadraticCurveTo(hc.x + 14, hc.y + 6, hc.x + 2, hc.y + 6);
      ctx.closePath();
      ctx.fill();
      ctx.fillStyle = '#fff3e6';
      ctx.beginPath();
      ctx.moveTo(hc.x - 7, hc.y + 1);
      ctx.quadraticCurveTo(hc.x + 4, hc.y + 1.5, hc.x + 20, hc.y + 1.5);
      ctx.quadraticCurveTo(hc.x + 12, hc.y + 7, hc.x + 1, hc.y + 8.5);
      ctx.quadraticCurveTo(hc.x - 7, hc.y + 8, hc.x - 7, hc.y + 1);
      ctx.fill();
      ctx.fillStyle = '#1c0705';
      ctx.beginPath();
      ctx.arc(hc.x + 20, hc.y + 1.3, 2.3, 0, TAU);
      ctx.fill();
      ctx.strokeStyle = '#1c0705';
      ctx.lineWidth = 1.1;
      ctx.beginPath();
      ctx.moveTo(hc.x + 7.5, hc.y - 1.5);
      ctx.lineTo(hc.x + 10.5, hc.y + 0.8);
      ctx.stroke();
      ctx.fillStyle = rgba(this.state === 'dead' ? '#ff2a6d' : '#5bcefa', 0.35);
      ctx.beginPath();
      ctx.arc(hc.x + 4.5, hc.y - 2.5, 4.5, 0, TAU);
      ctx.fill();
      ctx.fillStyle = this.state === 'dead' ? '#ff2a6d' : '#7fe0ff';
      ctx.beginPath();
      ctx.ellipse(hc.x + 4.8, hc.y - 2.6, 2.8, 1.6, 0.25, 0, TAU);
      ctx.fill();
      ear(hc.x - 1, '#f7842a', '#5a1d0a');

      ctx.restore();
    }

    // Text with a neon glow. A shadow blur is slow to draw, so each glowing
    // string is drawn once into a small canvas and reused while it is shown.
    // `flag` paints it in the flag's colours, from x + flag[0] to x + flag[1].
    text(str, x, y, size, { color = '#ffd6ff', align = 'center', glow = '#c800c8', weight = 'bold', flag } = {}) {
      const { ctx, texts } = this;
      const font = `${weight} ${size}px ${FONT}`;
      if (glow === 'transparent') {
        ctx.font = font;
        ctx.textAlign = align;
        ctx.textBaseline = 'middle';
        ctx.fillStyle = color;
        ctx.fillText(str, x, y);
        return;
      }
      const key = `${str}|${font}|${color}|${align}|${glow}|${flag ? this.flagIdx + ':' + flag : ''}`;
      let e = texts.get(key);
      if (e) texts.delete(key);
      else {
        ctx.font = font;
        const w = ctx.measureText(str).width;
        const pad = size;
        // Reuse the least recently shown canvas once there are plenty.
        let c = null;
        if (texts.size >= 40) {
          const [k0, e0] = texts.entries().next().value;
          texts.delete(k0);
          c = e0.c;
        }
        const cw = w + pad * 2;
        const ch = size * 1.4 + pad * 2;
        c = c || canvas(1, 1);
        c.width = Math.ceil(cw * this.px);
        c.height = Math.ceil(ch * this.px);
        const g = c.getContext('2d');
        g.scale(this.px, this.px);
        g.font = font;
        g.textAlign = 'left';
        g.textBaseline = 'middle';
        g.shadowColor = glow;
        g.shadowBlur = size * 0.5;
        const dx = align === 'center' ? w / 2 : align === 'right' ? w : 0;
        if (flag) {
          const fg = g.createLinearGradient(pad + dx + flag[0], 0, pad + dx + flag[1], 0);
          const cs = this.flag().bright;
          cs.forEach((col, i) => fg.addColorStop(cs.length === 1 ? 0 : i / (cs.length - 1), col));
          g.fillStyle = fg;
        } else g.fillStyle = color;
        g.fillText(str, pad, ch / 2);
        e = { c, w: cw, h: ch, dx: dx + pad };
      }
      texts.set(key, e);
      ctx.drawImage(e.c, x - e.dx, y - e.h / 2, e.w, e.h);
    }

    // A row of buttons centred on (cx, y): [id, label] pairs, tappable or clicked.
    buttons(list, cx, y, size) {
      const { ctx } = this;
      ctx.font = `normal ${size}px ${FONT}`;
      const pad = size * 0.9;
      const gap = size;
      const ws = list.map(([, label]) => ctx.measureText(label).width + pad * 2);
      const h = size * 2.1;
      let x = cx - (ws.reduce((a, b) => a + b, 0) + gap * (list.length - 1)) / 2;
      list.forEach(([id, label], i) => {
        const w = ws[i];
        const hot = this.hitDown === id;
        ctx.fillStyle = hot ? 'rgba(255,60,240,0.35)' : 'rgba(40,0,70,0.65)';
        ctx.fillRect(x, y - h / 2, w, h);
        ctx.strokeStyle = 'rgba(255,92,244,0.75)';
        ctx.lineWidth = 1.5;
        ctx.strokeRect(x, y - h / 2, w, h);
        this.text(label, x + w / 2, y, size, { weight: 'normal', color: '#ffd6ff', glow: 'transparent' });
        this.hits.push({ id, x0: x, y0: y - h / 2, x1: x + w, y1: y + h / 2 });
        x += w + gap;
      });
    }

    drawHud() {
      const { ctx, W, H } = this;
      const u = clamp(Math.min(W / 900, H / 600), 0.6, 1.4);
      this.hits.length = 0;
      ctx.save();

      ctx.strokeStyle = 'rgba(255,200,255,0.75)';
      ctx.lineWidth = 2;
      ctx.beginPath();
      ctx.moveTo(W - 38, 18);
      ctx.lineTo(W - 18, 38);
      ctx.moveTo(W - 18, 18);
      ctx.lineTo(W - 38, 38);
      ctx.stroke();
      this.text(this.sound.muted ? '♪̸' : '♪', W - 84, 29, 22, { color: this.sound.muted ? 'rgba(255,200,255,0.35)' : 'rgba(255,200,255,0.75)' });

      if (this.state !== 'ready') {
        this.text(this.score.toLocaleString('en-US'), 24, 34 * u, 30 * u, { align: 'left' });
        const m = Math.max(0, Math.floor(this.run(this.p.x) / 60));
        this.text(`${m} m  ·  ◆ ${this.got}  ·  ${Math.round(this.speed / 10)} Mb/s`, 24, 68 * u, 15 * u, { align: 'left', weight: 'normal', color: 'rgba(255,214,255,0.8)' });
        if (this.combo > 1 && this.t - this.lastPick < 0.9) {
          const mult = Math.min(8, 1 + Math.floor(this.combo / 5));
          this.text(`combo ${this.combo}${mult > 1 ? `  ×${mult}` : ''}`, 24, 94 * u, 15 * u, { align: 'left', weight: 'normal', flag: [0, 160 * u] });
        }
        this.text(`stage ${this.stage} · ${this.sound.bpm || bpmFor(this.cruise)} bpm`, W - 126, 29, 13, { align: 'right', weight: 'normal', color: 'rgba(255,214,255,0.6)', glow: 'transparent' });
        this.text(`seed ${this.seed}`, W - 126, 47, 13, { align: 'right', weight: 'normal', color: 'rgba(255,214,255,0.45)', glow: 'transparent' });
      }

      const cx = W / 2;
      if (this.state === 'ready') {
        const a = Math.min(1, this.stateT * 1.5);
        ctx.globalAlpha = a;
        this.text('fox.run', cx, H * 0.2, 64 * u, { flag: [-150 * u, 150 * u], glow: '#ff3cf0' });
        this.text('full speed through the wires', cx, H * 0.2 + 48 * u, 16 * u, { weight: 'normal' });
        const hint = [
          'space / click / tap — jump (again in mid-air)',
          'shift / x / right-click / tap right side — dash: speed burst, smashes firewalls',
          'hit the boost pads, ride the loops, fly off the ramps',
          'at a fork, jump for the high road or run the tunnel below',
          'wings: flap through the pylons  ·  ball: no running, only momentum',
          `every ${FLAG_EVERY} crystals the flag changes ♥`,
          'm — music    p — pause    esc — back to the site',
        ];
        hint.forEach((h, i) => this.text(h, cx, H * 0.2 + (92 + i * 24) * u, 14 * u, { weight: 'normal', color: 'rgba(255,214,255,0.8)', glow: 'transparent' }));
        ctx.globalAlpha = a * (0.6 + 0.4 * Math.sin(this.t * 4));
        this.text('jump to start', cx, H * 0.2 + 278 * u, 20 * u);
        if (this.best > 0) {
          ctx.globalAlpha = a * 0.7;
          this.text(`best ${this.best.toLocaleString('en-US')}`, cx, H * 0.2 + 308 * u, 14 * u, { weight: 'normal' });
        }
        ctx.globalAlpha = a;
        if (!this.seedInput) this.buttons([['seed', `seed: ${this.pinned || 'random'}  ✎ (s)`]], cx, H * 0.2 + 346 * u, 14 * u);
        ctx.globalAlpha = 1;
      } else if (this.state === 'dead') {
        const a = Math.min(1, this.stateT * 2);
        ctx.globalAlpha = a;
        ctx.fillStyle = 'rgba(5,0,12,0.45)';
        ctx.fillRect(0, 0, W, H);
        this.text('connection lost', cx, H * 0.32, 46 * u, { color: '#ff7ab0', glow: '#ff2a6d' });
        this.text(this.why || '', cx, H * 0.32 + 40 * u, 16 * u, { weight: 'normal', color: 'rgba(255,214,255,0.8)', glow: 'transparent' });
        this.text(this.score.toLocaleString('en-US'), cx, H * 0.32 + 96 * u, 40 * u, { flag: [-100 * u, 100 * u] });
        this.text(this.newBest ? '★ new best ★' : `best ${this.best.toLocaleString('en-US')}`, cx, H * 0.32 + 136 * u, 16 * u, { weight: 'normal' });
        this.text(`seed ${this.seed}`, cx, H * 0.32 + 162 * u, 14 * u, { weight: 'normal', color: 'rgba(255,214,255,0.8)', glow: 'transparent' });
        if (this.stateT > 0.7) {
          if (!this.seedInput) {
            this.buttons(
              [
                ['retry', `↻ retry ${this.seed} (r)`],
                ['seed', '✎ set seed (s)'],
              ],
              cx,
              H * 0.32 + 200 * u,
              14 * u,
            );
          }
          ctx.globalAlpha = 0.6 + 0.4 * Math.sin(this.t * 4);
          const again = this.pinned ? `jump to run ${this.pinned} again` : 'jump for a new run';
          this.text(`${again}  ·  esc to leave`, cx, H * 0.32 + 246 * u, 16 * u, { weight: 'normal' });
        }
        ctx.globalAlpha = 1;
      } else if (this.state === 'paused') {
        ctx.fillStyle = 'rgba(5,0,12,0.5)';
        ctx.fillRect(0, 0, W, H);
        this.text('paused', cx, H * 0.4, 46 * u);
        this.text('jump or p to resume', cx, H * 0.4 + 44 * u, 16 * u, { weight: 'normal' });
      }

      for (const ts of this.toasts) {
        ctx.globalAlpha = Math.min(1, ts.t * 5, (2.2 - ts.t) * 2);
        this.text(ts.text, cx, H * 0.8 - ts.t * 14, 20 * u, { flag: [-120 * u, 120 * u] });
      }
      ctx.restore();
    }
  }

  function open() {
    if (!game) game = new Game();
  }

  // ---------------------------------------------------------------- trigger

  // The rainbow sits behind the page (z-index -1), so clicks land on whatever
  // covers it. Hit-test the quarter ring by geometry instead.
  function onRainbow(x, y) {
    const outer = document.getElementById('pride-b1');
    const cut = document.getElementById('pride-cutout');
    if (!outer || !cut) return false;
    const o = outer.getBoundingClientRect();
    const r = Math.hypot(o.right - x, o.bottom - y);
    return x <= o.right && y <= o.bottom && r <= o.width && r >= cut.getBoundingClientRect().width;
  }

  const interactive = (el) => el instanceof Element && el.closest('a, label, input, button, img');

  // Keep the double-click from selecting text on its way to opening the game.
  document.addEventListener('mousedown', (e) => {
    if (e.detail > 1 && !interactive(e.target) && onRainbow(e.clientX, e.clientY)) e.preventDefault();
  });
  const trigger = () => {
    const sel = window.getSelection && window.getSelection();
    if (sel) sel.removeAllRanges();
    open();
  };
  document.addEventListener('dblclick', (e) => {
    if (game || interactive(e.target) || !onRainbow(e.clientX, e.clientY)) return;
    trigger();
  });

  // On touch screens a double tap zooms, so a long press on the ring opens it.
  let hold = null;
  const cancelHold = () => {
    if (hold) clearTimeout(hold.timer);
    hold = null;
  };
  document.addEventListener('pointerdown', (e) => {
    cancelHold();
    if (e.pointerType === 'mouse' || !e.isPrimary || game || interactive(e.target) || !onRainbow(e.clientX, e.clientY)) return;
    hold = {
      x: e.clientX,
      y: e.clientY,
      timer: setTimeout(() => {
        hold = null;
        if (navigator.vibrate) navigator.vibrate(15);
        trigger();
      }, 500),
    };
  });
  document.addEventListener('pointermove', (e) => {
    if (hold && Math.hypot(e.clientX - hold.x, e.clientY - hold.y) > 12) cancelHold();
  });
  document.addEventListener('pointerup', cancelHold);
  document.addEventListener('pointercancel', cancelHold);
  // No long-press menu or text selection on the ring.
  for (const type of ['contextmenu', 'selectstart']) {
    document.addEventListener(type, (e) => {
      if (hold || (game && type === 'contextmenu')) e.preventDefault();
    });
  }
})();
