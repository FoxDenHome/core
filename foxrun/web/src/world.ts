// The world: the track and everything on it, generated ahead of the fox as it
// runs. Everything that shapes the track draws from one seeded generator, in
// order, so a seed always builds the same track (in coordinates relative to
// `startX`, where the run starts): that is what lets runs be replayed, and
// lets players online run the same track.

import { BALL_G, BALL_LOSS, BALL_SAFE, DS, G, HB_H, JUMP_V, PYLON_W, cruiseAt } from './config';
import { Piece, Roof } from './track';
import type { Crystal, Power, Pylon, Wall } from './track';
import { TAU, clamp, lerp, seededRng } from './util';
import type { Rng } from './util';

type Feature = 'flat' | 'hill' | 'valley' | 'waves' | 'down' | 'up' | 'drop' | 'loop' | 'loop2' | 'ramp' | 'gap' | 'cave' | 'fork' | 'wings' | 'ball';

const BIG: readonly Feature[] = ['loop', 'loop2', 'ramp', 'gap', 'cave', 'fork', 'wings', 'ball'];

export class World {
  pieces: Piece[] = [];
  roofs: Roof[] = [];
  crystals: Crystal[] = [];
  walls: Wall[] = [];
  pylons: Pylon[] = [];
  powers: Power[] = [];
  /** Where the run started: distances along the run count from here. */
  startX = 0;

  private rng: Rng = Math.random;
  /** Only flat track, for the title screen (where the run can start anywhere). */
  private flat = true;
  private lastFeature: Feature | '' = '';
  private lastWallX = -Infinity;
  private crystalN = 0;

  constructor() {
    this.newPiece(-1200, 400);
    this.arc(2400, 0);
  }

  /** The piece being generated. */
  get cur(): Piece {
    return this.pieces[this.pieces.length - 1];
  }

  /** Whether a run has started (else this is the title screen's track). */
  get started(): boolean {
    return !this.flat;
  }

  /** How far x is into the run. */
  run(x: number): number {
    return x - this.startX;
  }

  /**
   * Start a run on `seed`, with the fox `s` along the title screen's flat
   * piece. That track is cut a fixed distance ahead of the fox, and everything
   * after it generated from the seed, so a seed always plays the same however
   * long the title screen was up.
   */
  start(seed: string, pc: Piece, s: number): void {
    this.rng = seededRng(seed);
    this.flat = false;
    const cut = Math.ceil((s + 900) / DS);
    if (pc.n - 1 < cut) this.arc((cut - (pc.n - 1)) * DS, 0, false, pc);
    pc.truncate(cut + 1);
    pc.h = 0;
    this.pieces = [pc];
    this.startX = pc.x1 - 900;
  }

  /** Generate track up to x. */
  generate(untilX: number): void {
    while (this.cur.x1 < untilX) this.feature();
  }

  /** Drop what is left of x = cut, but the piece `keep` (the fox's). */
  tidy(cut: number, keep: Piece | null): void {
    const past = (o: { x: number }): boolean => o.x > cut;
    const last = this.cur;
    this.pieces = this.pieces.filter((pc) => pc.x1 >= cut || pc === last || pc === keep);
    this.roofs = this.roofs.filter((r) => r.x1 >= cut);
    this.crystals = this.crystals.filter((c) => past(c) && !c.taken);
    this.walls = this.walls.filter(past);
    this.pylons = this.pylons.filter((o) => o.x + o.w > cut);
    this.powers = this.powers.filter((z) => z.x1 > cut);
  }

  /**
   * A safe place to start a run part way along it, at least `run` into it:
   * flat open ground, not in a power-up's stretch, with no firewall soon and
   * a couple of seconds' run before the piece ends: time to get going.
   * Generates the track up to there.
   */
  spawnPoint(run: number): { pc: Piece; s: number } | null {
    for (let x = this.startX + run; x < this.startX + run + 20000; x += 40) {
      const room = 2 * cruiseAt(this.run(x)) + 300;
      this.generate(x + room + 2000);
      if (this.powers.some((z) => x >= z.x0 - 300 && x <= z.x1 + 200)) continue;
      if (this.walls.some((w) => w.x > x - 100 && w.x < x + room + 500)) continue;
      if (this.roofs.some((r) => r.slab && r.x0 < x + 400 && r.x1 > x - 100)) continue;
      for (const pc of this.pieces) {
        if (pc.thick || x < pc.x0 + 100 || x > pc.x1 - room) continue;
        const f = pc.floorAt(x);
        if (!f) continue;
        const pt = pc.at(f.s);
        if (pt.loop || Math.abs(pt.a) > 0.25) continue;
        if (pc.loops.some(([i0, i1]) => pc.xs[i0] < x + 600 && pc.xs[i1] > x - 100)) continue;
        return { pc, s: f.s };
      }
    }
    return null;
  }

  /** Below this, at x, the fox has fallen into the void. */
  voidY(x: number): number {
    for (const z of this.powers) if (z.voidY && x >= z.x0 && x <= z.x1) return z.voidY;
    let m = -Infinity;
    for (const pc of this.pieces) if (pc.x1 > x - 2500 && pc.x0 < x + 2500) m = Math.max(m, pc.maxY);
    return (m === -Infinity ? 700 : m) + 700;
  }

  // --- the pen

  private newPiece(x: number, y: number): void {
    this.pieces.push(new Piece(x, y));
  }

  /** Steer the pen: `len` units of track while turning by `turn` radians. */
  private arc(len: number, turn: number, loop = false, pc = this.cur): void {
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

  /** A seeded number in [a, b). */
  private rand(a: number, b: number): number {
    return a + this.rng() * (b - a);
  }

  /** Pick a name from [name, weight] pairs. */
  private choose<T extends string>(opts: readonly (readonly [T, number])[]): T {
    let r = this.rng() * opts.reduce((a, o) => a + o[1], 0);
    for (const [name, w] of opts) if ((r -= w) <= 0) return name;
    return opts[0][0];
  }

  // --- features: each adds a stretch of track to the end

  private feature(): void {
    const pc = this.cur;
    const run = this.run(pc.x1);
    const y = pc.y1;
    if (this.flat) return this.arc(600, 0);
    const d = 1 - Math.exp(-run / 60000); // difficulty, 0..1
    const last = this.lastFeature;
    const big = last !== '' && BIG.includes(last);
    let opts: [Feature, number][] = [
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
    if (y > 650)
      opts = [
        ['up', 1],
        ['ramp', 1],
      ];
    else if (y < -350)
      opts = [
        ['down', 1],
        ['drop', 1],
      ];
    const f = this.choose(opts);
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
        return this.fRamp();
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

  private addBoost(pc: Piece, s: number): void {
    const run = this.run(pc.at(s).x);
    pc.boosts.push({ s, v: Math.max(1300, cruiseAt(run) * 1.45) });
  }

  private crystal(x: number, y: number): void {
    this.crystals.push({ x, y, i: this.crystalN++ });
  }

  /** A line of crystals `h` over the track, from s0 to s1. */
  private surfCrystals(pc: Piece, s0: number, s1: number, spacing: number, h: number): void {
    for (let s = s0; s <= s1; s += spacing) {
      const pt = pc.at(s);
      this.crystal(pt.x + Math.sin(pt.a) * h, pt.y - Math.cos(pt.a) * h);
    }
  }

  private fFlat(L: number, hazards: boolean): void {
    const pc = this.cur;
    const s0 = pc.len;
    this.arc(L, 0);
    const run = this.run(pc.x1);
    const d = 1 - Math.exp(-run / 60000);
    const pt = pc.at(s0 + L * this.rand(0.45, 0.6));
    if (hazards && L >= 500 && run > 2500 && this.rng() < 0.3 + 0.4 * d && this.wallRoom(pt.x)) {
      const h = this.rand(60, 85);
      this.addWall(pt.x, pt.y, h);
      for (let k = -2; k <= 2; k++) this.crystal(pt.x + k * 45, pt.y - h - 45 + Math.abs(k) * 18);
    } else if (this.rng() < 0.5) this.surfCrystals(pc, s0 + 60, s0 + L - 40, 55, 38);
  }

  private fHill(L: number, alpha: number, crystals: boolean): void {
    const pc = this.cur;
    const s0 = pc.len;
    this.arc(L / 4, -alpha);
    this.arc(L / 2, 2 * alpha);
    this.arc(L / 4, -alpha);
    pc.h = 0;
    if (crystals && this.rng() < 0.6) this.surfCrystals(pc, s0 + 30, pc.len - 30, 55, 38);
  }

  private fSlope(L: number, alpha: number, dir: number): void {
    const pc = this.cur;
    const s0 = pc.len;
    if (dir < 0 && this.rng() < 0.6) this.addBoost(pc, s0);
    this.arc(L / 4, alpha * dir);
    this.arc(L / 2, 0);
    this.arc(L / 4, -alpha * dir);
    pc.h = 0;
    if (this.rng() < 0.5) this.surfCrystals(pc, s0 + 40, pc.len - 40, 60, 40);
  }

  private fLoop(count: number): void {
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

  /** Boost, kicker, gap; the next piece sits where the launch comes down. */
  private fRamp(): void {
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
    for (let tt = 0.05; tt < t - 0.04; tt += 0.06) this.crystal(x0 + vx * tt, y0 + vy0 * tt + (G * tt * tt) / 2 - 22);
    this.newPiece(startX, y0 + dY);
    this.arc(landX - startX + 500, 0);
  }

  private fGap(y: number, d: number): void {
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
      this.crystal(takeoff + v * tt, cy);
    }
    this.newPiece(x0 + gap, y + dY);
    this.arc(450, 0);
  }

  /**
   * Firewalls stand far enough apart that the dash is ready again for the
   * next one, with time to react, even at boosted speed.
   */
  private wallRoom(x: number): boolean {
    return x - this.lastWallX > 1.6 * cruiseAt(this.run(x)) + 400;
  }

  private addWall(x: number, y: number, h: number): void {
    this.walls.push({ x: x - 13, y, w: 26, h, alive: true });
    this.lastWallX = x;
  }

  /**
   * A firewall from floor to `roof`: plainly no way over, only a dash gets
   * through. Returns false, placing nothing, if it would follow another too closely.
   */
  private gate(pc: Piece, s: number, roof: Roof): boolean {
    const pt = pc.at(s);
    if (!this.wallRoom(pt.x)) return false;
    this.addWall(pt.x, pt.y, pt.y - (roof.at(pt.x) ?? pt.y - 200) + 4);
    return true;
  }

  /** A tunnel: the track runs on under a ceiling, with a sloping mouth at each end. */
  private fCave(d: number): void {
    const pc = this.cur;
    const mouth = 260;
    const sA = pc.len;
    this.arc(mouth, 0);
    const s0 = pc.len;
    const flats: [number, number][] = [];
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
    const xs: number[] = [];
    const ys: number[] = [];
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

  /**
   * A fork: the track dips into a tunnel under an upper path. Jump at the fork
   * to take the high road, or run on to take the low one.
   */
  private fFork(d: number): void {
    const pc = this.cur;
    this.arc(220, 0);
    const y = pc.y1;
    const sF = pc.len;
    const dip = (dir: number): void => {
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
    const roof = new Roof(
      slab.xs,
      slab.ys.map((v) => v + T),
      pc,
      slab,
    );
    this.roofs.push(roof);

    // Crystals trace the jump up onto it, then line the high road.
    const v = cruiseAt(this.run(pc.at(sF).x));
    const takeoff = pc.at(sF).x - v * 0.06;
    for (let tt = 0.08; tt < 1; tt += 0.07) {
      const x = takeoff + v * tt;
      const cy = y - (JUMP_V * tt - (G * tt * tt) / 2) - HB_H / 2;
      if (x > xa + 40 || (tt > JUMP_V / G && cy > top - HB_H / 2)) break;
      this.crystal(x, cy);
    }
    this.surfCrystals(slab, 80, slab.len - 60, 55, 38);
    // The low road: a firewall gate to dash through, or a few crystals.
    const lowMid = (sLow + sRise) / 2;
    if (!(this.rng() < 0.4 + 0.4 * d && this.gate(pc, lowMid, roof))) this.surfCrystals(pc, sLow + 80, sRise - 80, 140, 38);
  }

  /**
   * Wings: a power-up on a runway that ends at a cliff. Beyond it, no ground,
   * only firewall pylons standing up from the void and hanging from a ceiling,
   * with a gap in each to flap through, then a platform to land on.
   */
  private fWings(d: number): void {
    const pc = this.cur;
    this.arc(560, 0);
    const y = pc.y1;
    const pick = pc.at(pc.len - 320);
    const v = 560 + 180 * d; // flying speed, fixed: the gaps are timed for it
    const gapH = lerp(310, 240, d);
    const step = v / 620;
    const n = 6 + Math.floor(this.rng() * 3 + d * 4);
    const gates: { x: number; c: number }[] = [];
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
    const xs: number[] = [];
    const ys: number[] = [];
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
      const roofY = roof.at(g.x + PYLON_W / 2) ?? g.c - gapH / 2 - 170;
      this.pylons.push({ x: g.x, w: PYLON_W, y0: roofY - 30, y1: g.c - gapH / 2, end: 1 });
      this.pylons.push({ x: g.x, w: PYLON_W, y0: g.c + gapH / 2, y1: g.c + gapH / 2 + 1800, end: 0 });
      this.crystal(g.x + PYLON_W / 2, g.c);
      const o = gates[i + 1];
      if (o) this.crystal((g.x + o.x + PYLON_W) / 2, (g.c + o.c) / 2);
    });

    this.newPiece(landX, landY);
    this.arc(1000, 0);
    const lowest = Math.max(y, landY, ...gates.map((g) => g.c + gapH / 2));
    this.powers.push({ kind: 'wings', x0: pick.x, y0: pick.y, x1: landX + 260, v, voidY: lowest + 450, taken: false });
    this.surfCrystals(this.cur, 300, 700, 55, 38);
  }

  /**
   * Ball: a power-up, then a run of track built for momentum. The generator
   * keeps the ball's energy (as the height it could still roll up, less
   * friction) and never asks it to climb higher than that.
   */
  private fBall(d: number): void {
    const pc = this.cur;
    this.arc(460, 0);
    const pick = pc.at(pc.len - 320);
    const v0 = Math.max(1000, cruiseAt(this.run(pick.x)) * 1.1);
    // Where the ball would come to rest: the track must stay BALL_SAFE below it.
    let eY = pick.y - (v0 * v0) / (2 * BALL_G) + 320 * BALL_LOSS;
    const room = (): number => this.cur.y1 - eY - BALL_SAFE;
    const roll = (L: number): void => {
      eY += L * BALL_LOSS;
    };
    // Cap the design speed: the ball tops out at MAX_V.
    const cap = (): void => {
      eY = Math.max(eY, this.cur.y1 - (2100 * 2100) / (2 * BALL_G));
    };
    // The speed the ball has at height y.
    const speedAt = (y: number): number => Math.sqrt(2 * BALL_G * Math.max(0, y - eY));
    // Height of a hill (fHill) of length L and slope a, and of a slope (fSlope).
    const hillH = (L: number, a: number): number => ((L / 2) * (1 - Math.cos(a))) / a;
    const slopeH = (L: number, a: number): number => ((L / 2) * (1 - Math.cos(a))) / a + (L / 2) * Math.sin(a);
    const solve = (f: (L: number, a: number) => number, L: number, h: number, max: number): number => {
      let lo = 0.01;
      let hi = max;
      for (let k = 0; k < 30; k++) {
        const m = (lo + hi) / 2;
        if (f(L, m) < h) lo = m;
        else hi = m;
      }
      return lo;
    };
    const slope = (L: number, a: number, dir: number): void => {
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
            ] as const);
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
        const v = speedAt(y);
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
          this.crystal(x0 + v * tt, cy);
        }
        this.newPiece(x0 + gap, y + dY);
        this.arc(400, 0);
        eY += dY;
        roll(400);
      } else if (f === 'hurdle') {
        // A low firewall to hop: no dash to smash it.
        const c = this.cur;
        const lead = Math.max(260, speedAt(y) * 0.75);
        const L = lead + this.rand(250, 350);
        const s0 = c.len;
        this.arc(L, 0);
        roll(L);
        const pt = c.at(s0 + lead);
        if (this.wallRoom(pt.x)) {
          const h = this.rand(40, 55);
          this.addWall(pt.x, pt.y, h);
          for (let q = -2; q <= 2; q++) this.crystal(pt.x + q * 55, pt.y - h - 60 + Math.abs(q) * 20);
        }
      } else {
        // Far enough along to be rolling again after a crest: pads only work on the ground.
        const c = this.cur;
        const v = speedAt(y);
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
}
