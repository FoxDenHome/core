// Small helpers shared by everything: maths, colours, storage, seeds.

export const TAU = Math.PI * 2;

export const clamp = (v: number, a: number, b: number): number => (v < a ? a : v > b ? b : v);
export const lerp = (a: number, b: number, t: number): number => a + (b - a) * t;
export const smoothstep = (a: number, b: number, v: number): number => {
  const t = clamp((v - a) / (b - a), 0, 1);
  return t * t * (3 - 2 * t);
};
/** Not seeded: for effects only, never for anything that shapes the track. */
export const rand = (a: number, b: number): number => a + Math.random() * (b - a);
export const pick = <T>(arr: readonly T[]): T => arr[Math.floor(Math.random() * arr.length)];

/** The signed difference a - b of two angles, in (-π, π]. */
export const angDiff = (a: number, b: number): number => {
  let d = (a - b) % TAU;
  if (d > Math.PI) d -= TAU;
  if (d < -Math.PI) d += TAU;
  return d;
};

// --- colours

const rgb = (h: string): number[] => [1, 3, 5].map((i) => parseInt(h.slice(i, i + 2), 16));

const rgbaMemo = new Map<string, string>();
/** `#rrggbb` at alpha `a`, as a CSS colour. */
export const rgba = (h: string, a: number): string => {
  const k = h + a;
  let v = rgbaMemo.get(k);
  if (v === undefined) rgbaMemo.set(k, (v = `rgba(${rgb(h).join(',')},${a})`));
  return v;
};

/** Bright enough to read against the night sky. */
export const bright = (h: string): boolean => {
  const [r, g, b] = rgb(h);
  return (0.2126 * r + 0.7152 * g + 0.0722 * b) / 255 > 0.3;
};

export const makeCanvas = (w: number, h: number): HTMLCanvasElement => {
  const c = document.createElement('canvas');
  c.width = Math.max(1, Math.ceil(w));
  c.height = Math.max(1, Math.ceil(h));
  return c;
};

/** A 2D context that is never null (it only is for a canvas already given another kind). */
export const ctx2d = (c: HTMLCanvasElement, opts?: CanvasRenderingContext2DSettings): CanvasRenderingContext2D => {
  const x = c.getContext('2d', opts);
  if (!x) throw new Error('no 2d canvas');
  return x;
};

// --- storage

export const store = {
  get<T>(k: string, def: T): T {
    try {
      const v = localStorage.getItem('foxrun.' + k);
      return v === null ? def : (JSON.parse(v) as T);
    } catch {
      return def;
    }
  },
  set(k: string, v: unknown): void {
    try {
      localStorage.setItem('foxrun.' + k, JSON.stringify(v));
    } catch {
      // Private mode or full: forget it.
    }
  },
};

// --- seeds: the track is generated from a seed, so a run can be played again.

const SEED_CHARS = '23456789ABCDEFGHJKLMNPQRSTUVWXYZ';

export const randomSeed = (): string =>
  Array.from({ length: 6 }, () => SEED_CHARS[Math.floor(Math.random() * SEED_CHARS.length)]).join('');

/** What a seed may be: up to 16 of A-Z and 0-9. Also what a room code may be. */
export const normSeed = (s: unknown): string =>
  String(s ?? '')
    .toUpperCase()
    .replace(/[^A-Z0-9]/g, '')
    .slice(0, 16);

const hashSeed = (str: string): number => {
  let h = 1779033703 ^ str.length;
  for (let i = 0; i < str.length; i++) {
    h = Math.imul(h ^ str.charCodeAt(i), 3432918353);
    h = (h << 13) | (h >>> 19);
  }
  h = Math.imul(h ^ (h >>> 16), 2246822507);
  h = Math.imul(h ^ (h >>> 13), 3266489909);
  return (h ^ (h >>> 16)) >>> 0;
};

export type Rng = () => number;

/** A seeded generator of numbers in [0, 1). */
export const seededRng = (seed: string): Rng => {
  let a = hashSeed(seed);
  return () => {
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
};
