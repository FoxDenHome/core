// Playing online: a room on the relay (see foxrun/internal/relay), where
// everyone runs the same track, the room's code being its seed. Each player
// sends where their fox is a few times a second; the relay passes it to the
// others, who draw it running along with them.
//
// Positions go out relative to where the run started (`x` is the distance
// into the run): the track is the same for everyone, but where it starts in
// the world depends on how long each title screen was up.

import type { FoxPose } from './fox';
import { THEMES } from './themes';
import type { PowerKind } from './track';
import { TAU, angDiff, clamp, lerp } from './util';

export type RunState = 'ready' | 'play' | 'dead';

/** What we tell the room about our fox. */
export interface Status {
  name: string;
  state: RunState;
  /** Counts the runs we have started: a new one is not a jump back in time. */
  epoch: number;
  x: number;
  y: number;
  rot: number;
  vx: number;
  vy: number;
  pose: FoxPose;
  dashing: boolean;
  score: number;
  theme: number;
  why: string;
}

/** One status, as we heard it. */
interface Snapshot {
  /** When it arrived (performance.now()). */
  at: number;
  x: number;
  y: number;
  rot: number;
  vx: number;
  vy: number;
  pose: FoxPose;
  dashing: boolean;
}

export interface Rival {
  id: number;
  name: string;
  color: string;
  state: RunState;
  epoch: number;
  score: number;
  theme: number;
  why: string;
  heard: number;
  snaps: Snapshot[];
}

/** A rival's fox, where to draw it now. */
export interface RivalView {
  x: number;
  y: number;
  rot: number;
  pose: FoxPose;
  dashing: boolean;
}

export type Link = 'connecting' | 'online' | 'offline';

export interface OnlineEvents {
  toast(text: string): void;
  peer(joined: boolean): void;
}

export const PLAYER_COLORS = ['#5bcefa', '#ff5cf4', '#ffd800', '#52bf37', '#ff7a3d', '#b48cff', '#ff2a6d', '#7fffd4'];

/** How often our status goes out. */
export const SEND_EVERY = 1 / 15;
/** Others are drawn this far in the past, to have two statuses to draw between. */
const DELAY = 140;
/** And at most this far past the last status heard, guessing from its speed. */
const EXTRAPOLATE = 300;
const MAX_NAME = 16;
const STATES: readonly RunState[] = ['ready', 'play', 'dead'];
const MODES: readonly (PowerKind | null)[] = [null, 'wings', 'ball'];

const colorOf = (id: number): string => PLAYER_COLORS[(id - 1) % PLAYER_COLORS.length];

/** A finite number from the wire, kept within [lo, hi]. */
const num = (v: unknown, lo: number, hi: number): number => (typeof v === 'number' && Number.isFinite(v) ? clamp(v, lo, hi) : 0);
/** The shortest way from one stride phase (0..1) to another. */
const wrap = (d: number): number => d - Math.round(d);
const r1 = (v: number): number => Math.round(v * 10) / 10;
const r3 = (v: number): number => Math.round(v * 1000) / 1000;

/** Names are shown as they are, but only printable and short. */
export const cleanName = (s: unknown): string =>
  String(s ?? '')
    .replace(/[\p{C}]/gu, '')
    .trim()
    .slice(0, MAX_NAME);

// The wire format: short keys, a few times a second for everyone.
interface Wire {
  k: 's';
  n: string;
  st: number;
  e: number;
  x: number;
  y: number;
  r: number;
  vx: number;
  vy: number;
  a: 0 | 1;
  ph: number;
  ap: number;
  sq: number;
  m: number;
  fl: number;
  rl: number;
  d: 0 | 1;
  sc: number;
  f: number;
  w?: string;
}

const encode = (s: Status): Wire => ({
  k: 's',
  n: s.name,
  st: STATES.indexOf(s.state),
  e: s.epoch,
  x: r1(s.x),
  y: r1(s.y),
  r: r3(s.rot),
  vx: r1(s.vx),
  vy: r1(s.vy),
  a: s.pose.air ? 1 : 0,
  ph: r3(s.pose.phase % 1),
  ap: r3(s.pose.airPh),
  sq: r3(s.pose.squash),
  m: MODES.indexOf(s.pose.mode),
  fl: r3(s.pose.flapT),
  rl: r3(s.pose.roll % TAU),
  d: s.dashing ? 1 : 0,
  sc: Math.round(s.score),
  f: s.theme,
  ...(s.state === 'dead' ? { w: s.why } : {}),
});

const BIG = 1e7;

export class Online {
  link: Link = 'connecting';
  /** Our id in the room, once the relay has said hello. */
  me = 0;
  readonly rivals = new Map<number, Rival>();

  private ws: WebSocket | null = null;
  private closed = false;
  private retry = 1000;
  private timer = 0;

  constructor(
    readonly room: string,
    private readonly events: OnlineEvents,
  ) {
    this.connect();
  }

  get color(): string {
    return this.me ? colorOf(this.me) : PLAYER_COLORS[0];
  }

  /** The link to share: opens the game straight into this room. */
  get shareUrl(): string {
    return `${location.origin}${location.pathname}#fox.run/${this.room}`;
  }

  private connect(): void {
    if (this.closed) return;
    this.link = 'connecting';
    const proto = location.protocol === 'https:' ? 'wss' : 'ws';
    let ws: WebSocket;
    try {
      ws = new WebSocket(`${proto}://${location.host}/relay/${this.room}`);
    } catch {
      this.reconnect();
      return;
    }
    this.ws = ws;
    ws.onmessage = (e) => this.receive(e.data);
    ws.onclose = () => {
      if (this.ws !== ws) return;
      this.ws = null;
      this.link = 'offline';
      this.me = 0;
      this.rivals.clear();
      this.reconnect();
    };
  }

  private reconnect(): void {
    if (this.closed) return;
    this.link = 'offline';
    clearTimeout(this.timer);
    this.timer = window.setTimeout(() => this.connect(), this.retry);
    this.retry = Math.min(15000, this.retry * 2);
  }

  close(): void {
    this.closed = true;
    clearTimeout(this.timer);
    const ws = this.ws;
    this.ws = null;
    ws?.close();
    this.rivals.clear();
  }

  send(s: Status): void {
    if (this.ws?.readyState === WebSocket.OPEN) this.ws.send(JSON.stringify(encode(s)));
  }

  private rival(id: number): Rival {
    let r = this.rivals.get(id);
    if (!r) {
      r = { id, name: '', color: colorOf(id), state: 'ready', epoch: -1, score: 0, theme: 0, why: '', heard: performance.now(), snaps: [] };
      this.rivals.set(id, r);
    }
    return r;
  }

  private receive(data: unknown): void {
    if (typeof data !== 'string') return;
    let m: { t?: unknown; id?: unknown; peers?: unknown; from?: unknown; d?: unknown };
    try {
      m = JSON.parse(data);
    } catch {
      return;
    }
    const id = num(m.id, 0, 0xffffffff);
    switch (m.t) {
      case 'hello':
        this.me = id;
        this.link = 'online';
        this.retry = 1000;
        this.rivals.clear();
        if (Array.isArray(m.peers)) for (const p of m.peers) this.rival(num(p, 0, 0xffffffff));
        return;
      case 'join':
        this.rival(id);
        this.events.peer(true);
        return;
      case 'leave': {
        const r = this.rivals.get(id);
        this.rivals.delete(id);
        if (r) {
          this.events.peer(false);
          if (r.name) this.events.toast(`${r.name} left`);
        }
        return;
      }
      case 'msg':
        this.status(num(m.from, 0, 0xffffffff), m.d);
        return;
    }
  }

  private status(from: number, d: unknown): void {
    if (!from || typeof d !== 'object' || d === null) return;
    const w = d as Partial<Record<keyof Wire, unknown>>;
    if (w.k !== 's') return;
    const r = this.rival(from);
    const now = performance.now();
    const name = cleanName(w.n) || `fox ${from}`;
    if (!r.name) this.events.toast(`${name} is here`);
    r.name = name;
    const state = STATES[num(w.st, 0, 2)];
    const epoch = num(w.e, 0, BIG);
    // A new run, or back to the start: no drawing between there and here.
    if (epoch !== r.epoch || state !== r.state) r.snaps.length = 0;
    r.state = state;
    r.epoch = epoch;
    r.score = num(w.sc, 0, 1e9);
    r.theme = num(w.f, 0, THEMES.length - 1);
    r.why = state === 'dead' ? cleanName(String(w.w ?? '').slice(0, 40)) : '';
    r.heard = now;
    r.snaps.push({
      at: now,
      x: num(w.x, -BIG, BIG),
      y: num(w.y, -BIG, BIG),
      rot: num(w.r, -100, 100),
      vx: num(w.vx, -5000, 5000),
      vy: num(w.vy, -5000, 5000),
      dashing: w.d === 1,
      pose: {
        air: w.a === 1,
        phase: num(w.ph, 0, 1),
        airPh: num(w.ap, 0, 1),
        squash: num(w.sq, 0, 1),
        mode: MODES[num(w.m, 0, 2)],
        flapT: num(w.fl, 0, 1),
        roll: num(w.rl, -TAU, TAU),
        vy: num(w.vy, -5000, 5000),
      },
    });
    while (r.snaps.length > 8) r.snaps.shift();
  }

  /** Forget anyone not heard from in a while (the relay normally says when they go). */
  prune(now: number): void {
    for (const [id, r] of this.rivals) if (now - r.heard > 15000) this.rivals.delete(id);
  }

  /** Where to draw a rival's fox now, between the statuses heard. */
  view(r: Rival, now: number): RivalView | null {
    const sn = r.snaps;
    if (!sn.length) return null;
    const t = now - DELAY;
    let i = sn.length - 1;
    while (i > 0 && sn[i].at > t) i--;
    const a = sn[i];
    const b = sn[i + 1];
    if (b && t >= a.at) {
      const k = clamp((t - a.at) / Math.max(1, b.at - a.at), 0, 1);
      return {
        x: lerp(a.x, b.x, k),
        y: lerp(a.y, b.y, k),
        rot: a.rot + angDiff(b.rot, a.rot) * k,
        pose: { ...b.pose, phase: a.pose.phase + wrap(b.pose.phase - a.pose.phase) * k, roll: a.pose.roll + angDiff(b.pose.roll, a.pose.roll) * k },
        dashing: b.dashing,
      };
    }
    // Past the last one: carry on in its direction for a moment.
    const dt = clamp(t - a.at, 0, EXTRAPOLATE) / 1000;
    const moving = r.state === 'play';
    return { x: a.x + (moving ? a.vx * dt : 0), y: a.y + (moving ? a.vy * dt : 0), rot: a.rot, pose: a.pose, dashing: a.dashing };
  }

  /** How far into the run a rival is now. */
  runOf(r: Rival, now: number): number {
    const a = r.snaps[r.snaps.length - 1];
    if (!a) return 0;
    const dt = r.state === 'play' ? clamp(now - a.at, 0, 1000) / 1000 : 0;
    return a.x + a.vx * dt;
  }

  /** The furthest anyone still running is into the run (or -Infinity). */
  leader(now: number): number {
    let best = -Infinity;
    for (const r of this.rivals.values()) if (r.state === 'play' && now - r.heard < 3000) best = Math.max(best, this.runOf(r, now));
    return best;
  }
}
