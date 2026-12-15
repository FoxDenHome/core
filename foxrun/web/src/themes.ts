// The themes the game moves through, a new one every THEME_EVERY crystals:
// pride flags, in a random order (see ThemeDeck). A theme paints the sun and the fox's trail in its stripes, and the
// crystals, sparks and lettering (its "pieces") in its colours.
//
// To add one, add an entry to THEME_DEFS: a name and the flag's stripes, top
// first, in their real colours. The game makes them work on its night sky by
// itself (see `theme` below); give `sun` or `pieces` only to override that.

/** A theme as written down. */
export interface ThemeDef {
  /** Shown on the HUD. */
  name: string;
  /** The flag's stripes, top first, in its real colours (`#rrggbb`). */
  colors: readonly string[];
  /** The sun's and the trail's stripes, if not `colors` with the darkest lifted off the sky. */
  sun?: readonly string[];
  /** The crystals', sparks' and lettering's colours, if not `colors` made to read on the sky. */
  pieces?: readonly string[];
}

/** A theme as the game draws it. */
export interface Theme {
  name: string;
  sun: readonly string[];
  pieces: readonly string[];
}

export const THEME_DEFS: readonly ThemeDef[] = [
  { name: 'pride', colors: ['#000000', '#784f17', '#e40303', '#ff8c00', '#ffed00', '#008026', '#004dff', '#750787'] },
  { name: 'non-binary', colors: ['#fcf434', '#ffffff', '#9c59d1', '#2c2c2c'] },
  { name: 'pan', colors: ['#ff218c', '#ffd800', '#21b1ff'] },
  { name: 'trans', colors: ['#5bcefa', '#f5a9b8', '#ffffff', '#f5a9b8', '#5bcefa'] },
  { name: 'lesbian', colors: ['#d52d00', '#ff9a56', '#ffffff', '#d362a4', '#a30262'] },
  { name: 'bi', colors: ['#d60270', '#d60270', '#9b4f96', '#0038a8', '#0038a8'] },
  { name: 'gay', colors: ['#078d70', '#26ceaa', '#98e8c1', '#ffffff', '#7bade2', '#5049cc', '#3d1a78'] },
  { name: 'ace', colors: ['#000000', '#a3a3a3', '#ffffff', '#800080'] },
  { name: 'aro', colors: ['#3da542', '#a7d379', '#ffffff', '#a9a9a9', '#000000'] },
  { name: 'genderfluid', colors: ['#ff76a4', '#ffffff', '#c011d7', '#000000', '#2f3cbe'] },
  { name: 'genderqueer', colors: ['#b57edc', '#ffffff', '#4a8123'] },
  { name: 'agender', colors: ['#000000', '#bcc4c7', '#ffffff', '#b7f684', '#ffffff', '#bcc4c7', '#000000'] },
  { name: 'polysexual', colors: ['#f714ba', '#01d66a', '#1594f6'] },
];

/** A theme comes back no sooner than this many changes after it was shown. */
export const THEME_GAP = Math.floor(THEME_DEFS.length / 2);

// --- fitting a flag to the night sky

const rgb = (h: string): number[] => [1, 3, 5].map((i) => parseInt(h.slice(i, i + 2), 16));
const hex = (c: number[]): string => '#' + c.map((v) => Math.round(v).toString(16).padStart(2, '0')).join('');
const luma = (c: number[]): number => (0.2126 * c[0] + 0.7152 * c[1] + 0.0722 * c[2]) / 255;

/** Mixed with white just enough to reach luma `min` (unchanged if already there). */
export const lift = (h: string, min: number): string => {
  const c = rgb(h);
  const l = luma(c);
  if (l >= min) return h;
  const t = (min - l) / (1 - l);
  return hex(c.map((v) => v + (255 - v) * t));
};

/** Black and greys have no hue to keep: lifted, they would only be grey. */
const grey = (h: string): boolean => {
  const c = rgb(h);
  return Math.max(...c) - Math.min(...c) < 24 && luma(c) < 0.5;
};

/** Stripes darker than this vanish into the sky behind the sun: black becomes #2b2b2b, about the non-binary flag's own black (#2c2c2c). */
const SUN_MIN = 0.17;
/** Pieces darker than this do not read against the sky. */
const PIECE_MIN = 0.3;

export const theme = (d: ThemeDef): Theme => {
  const pieces = d.pieces ?? d.colors.filter((c) => !grey(c)).map((c) => lift(c, PIECE_MIN));
  return {
    name: d.name,
    sun: d.sun ?? d.colors.map((c) => lift(c, SUN_MIN)),
    pieces: [...new Set(pieces)],
  };
};

export const THEMES: readonly Theme[] = THEME_DEFS.map(theme);

/**
 * Deals themes in a random order without quick repeats: each is drawn from
 * those not among the last THEME_GAP dealt (not seeded: themes do not shape
 * the track).
 */
export class ThemeDeck {
  private recent: number[] = [];

  next(): number {
    const free = THEMES.map((_, i) => i).filter((i) => !this.recent.includes(i));
    const i = free[Math.floor(Math.random() * free.length)];
    this.recent.push(i);
    if (this.recent.length > Math.min(THEME_GAP, THEMES.length - 1)) this.recent.shift();
    return i;
  }
}
