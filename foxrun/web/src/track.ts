// What the world is made of: pieces of track, roofs over them, and the
// things placed along them.

import { DS } from './config';
import { angDiff, clamp, lerp } from './util';

export interface TrackPoint {
  x: number;
  y: number;
  /** Heading of the track: 0 runs right, positive turns down. */
  a: number;
  loop: boolean;
}

export interface FloorPoint {
  y: number;
  /** Distance along the piece. */
  s: number;
  a: number;
}

/** A boost pad at `s` along a piece: running over it brings the fox up to `v`. */
export interface Boost {
  s: number;
  v: number;
}

/** The least speed while grounded between s0 and s1 on a piece. */
export interface SpeedZone {
  s0: number;
  s1: number;
  v: number;
}

export interface Crystal {
  x: number;
  y: number;
  /** Its number: picks its colour from the theme. */
  i: number;
  taken?: boolean;
}

/** A firewall standing on the ground at (x..x+w, y), `h` tall: dash through it. */
export interface Wall {
  x: number;
  y: number;
  w: number;
  h: number;
  alive: boolean;
}

/** A wings section's firewall column, solid from y0 down to y1. `end` is 1 if its gap is below it. */
export interface Pylon {
  x: number;
  w: number;
  y0: number;
  y1: number;
  end: 0 | 1;
}

export type PowerKind = 'wings' | 'ball';

/** A power-up: taken by crossing x0, it lasts until x1. */
export interface Power {
  kind: PowerKind;
  x0: number;
  y0: number;
  x1: number;
  /** Wings: the fixed flying speed. Ball: the shove it starts rolling with. */
  v: number;
  /** Wings: where falling is fatal, under the pylons. */
  voidY?: number;
  taken: boolean;
}

/** Index of the last x in the ascending array `xs` (through `ix`, if given) at or before x. */
export const search = (xs: readonly number[], x: number, n: number, ix?: readonly number[]): number => {
  let lo = 0;
  let hi = n - 1;
  while (hi - lo > 1) {
    const m = (lo + hi) >> 1;
    if (xs[ix ? ix[m] : m] <= x) lo = m;
    else hi = m;
  }
  return lo;
};

/**
 * One unbroken run of track, sampled every DS units along its length.
 * Points inside loops are flagged; the rest (the "floor") always moves
 * rightwards, so it can be looked up by x for landings.
 * A piece is solid down to the bottom of the world, unless it is `thick`:
 * then it is a floating slab (a fork's upper path) with a tunnel beneath.
 */
export class Piece {
  readonly xs: number[];
  readonly ys: number[];
  readonly as: number[];
  readonly loop: boolean[];
  /** Indices of the floor points. */
  readonly floor: number[];
  /** [i0, i1]: the points of each loop, with the floor point either side. */
  readonly loops: [number, number][] = [];
  readonly boosts: Boost[] = [];
  readonly zones: SpeedZone[] = [];
  minY: number;
  maxY: number;
  /** Heading of the pen while generating. */
  h = 0;

  constructor(
    x: number,
    y: number,
    readonly thick = 0,
  ) {
    this.xs = [x];
    this.ys = [y];
    this.as = [0];
    this.loop = [false];
    this.floor = [0];
    this.minY = y;
    this.maxY = y;
  }

  get n(): number {
    return this.xs.length;
  }
  get len(): number {
    return (this.xs.length - 1) * DS;
  }
  get x0(): number {
    return this.xs[0];
  }
  get x1(): number {
    return this.xs[this.xs.length - 1];
  }
  get y1(): number {
    return this.ys[this.ys.length - 1];
  }

  push(x: number, y: number, a: number, loop: boolean): void {
    this.xs.push(x);
    this.ys.push(y);
    this.as.push(a);
    this.loop.push(loop);
    if (!loop) this.floor.push(this.xs.length - 1);
    if (y < this.minY) this.minY = y;
    if (y > this.maxY) this.maxY = y;
  }

  /** Cut the piece after point `n - 1`. */
  truncate(n: number): void {
    for (const arr of [this.xs, this.ys, this.as, this.loop, this.floor]) arr.length = n;
  }

  /** The point `s` along the piece. */
  at(s: number): TrackPoint {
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

  /** Curvature at `s`: radians turned per unit. */
  curv(s: number): number {
    const i = clamp(Math.floor(s / DS), 0, this.n - 2);
    return angDiff(this.as[i + 1], this.as[i]) / DS;
  }

  /** Index into `floor` of the last floor point at or before x. */
  floorIdx(x: number): number {
    return search(this.xs, x, this.floor.length, this.floor);
  }

  /** The floor under x, if the piece reaches there. */
  floorAt(x: number): FloorPoint | null {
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

/**
 * A ceiling over the track `under`, solid above the line: a cave's roof, or
 * the underside of a fork's upper path (`slab`, which draws it).
 */
export class Roof {
  readonly x0: number;
  readonly x1: number;
  /** Where the shade inside fades in and out (a cave's mouths). */
  fade: [number, number] | null = null;

  constructor(
    readonly xs: readonly number[],
    readonly ys: readonly number[],
    readonly under: Piece | null,
    readonly slab: Piece | null = null,
  ) {
    this.x0 = xs[0];
    this.x1 = xs[xs.length - 1];
  }

  idx(x: number): number {
    return search(this.xs, x, this.xs.length);
  }

  at(x: number): number | null {
    const { xs, ys } = this;
    if (x < this.x0 || x > this.x1) return null;
    const i = this.idx(x);
    const j = Math.min(i + 1, xs.length - 1);
    const dx = xs[j] - xs[i];
    return dx > 1e-6 ? lerp(ys[i], ys[j], (x - xs[i]) / dx) : ys[i];
  }
}
