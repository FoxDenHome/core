// The game: a run from the title screen to the crash, the camera following
// the fox, the score, and (online) the room and the other players in it.

import {
  CATCHUP_FROM,
  CATCHUP_FULL,
  CATCHUP_SURGE,
  DASH_BOOST,
  METRE,
  SPAWN_BEHIND,
  STEP,
  bpmFor,
  cruiseAt,
  stageAt,
  THEME_EVERY,
} from './config';
import { Effects } from './effects';
import { Input } from './input';
import { Online, SEND_EVERY, cleanName } from './net';
import type { RunState } from './net';
import { Player } from './player';
import type { PlayerHost } from './player';
import { Prompt } from './prompt';
import { THEMES, ThemeDeck } from './themes';
import type { Theme } from './themes';
import { Renderer } from './render';
import { Sound } from './sound';
import type { Crystal } from './track';
import { clamp, lerp, normSeed, pick, rand, randomSeed, smoothstep, store } from './util';
import { World } from './world';

export type State = RunState | 'paused';

const NAMES = ['kit', 'fennec', 'arctic', 'swift', 'ember', 'vixen', 'tod', 'corsac', 'zorro', 'reynard'];

export interface GameOptions {
  /** Join this room straight away. */
  room?: string;
  /** Called once the game has closed. */
  onClose(): void;
}

export class Game implements PlayerHost {
  readonly sound: Sound;
  readonly fx = new Effects();
  readonly renderer: Renderer;
  private readonly input: Input;

  world = new World();
  player: Player;
  state: State = 'ready';
  /** Time in the current state. */
  stateT = 0;
  private resumeTo: State = 'ready';
  /** The clock: runs while the game is open. */
  t = 0;

  // The view, in CSS pixels, and the camera on the world.
  W = 0;
  H = 0;
  private baseScale = 1;
  zoom = 1;
  scale = 1;
  viewW = 0;
  viewH = 0;
  camX = 0;
  camY = 0;

  // The run.
  cruise = cruiseAt(0);
  dashBoost = DASH_BOOST;
  /** Speed now, and how fast that is, 0..1. */
  speed = 0;
  sf = 0;
  score = 0;
  private extra = 0;
  got = 0;
  combo = 0;
  lastPick = -9;
  stage = 1;
  best: number = store.get('best', 0);
  newBest = false;
  why = '';
  seed = '';
  /** A seed the player chose, used for every run until cleared. */
  pinned: string | null = null;
  private retrySeed: string | null = null;
  /** Runs started, so others can tell a new run from a jump back. */
  private epoch = 0;
  /** Where the score starts counting (a run online may start part way along). */
  private scoreFrom = 0;

  private themes = new ThemeDeck();
  themeIdx = this.themes.next();
  prevTheme = this.themeIdx;
  themeFade = 1;

  // Online.
  online: Online | null = null;
  name: string = cleanName(store.get('name', '')) || `${pick(NAMES)}${Math.floor(rand(10, 100))}`;
  /** 0..1: how hard the catch-up is pulling, and how far behind the leader we are. */
  catchup = 0;
  behind = 0;
  private sendT = 0;

  prompt: Prompt | null = null;
  private closing = false;
  private raf = 0;
  private last = performance.now();
  private acc = 0;

  private readonly onResize = (): void => this.resize();
  /** Steps the game while its tab is hidden (and frames stop), online. */
  private background = 0;

  private readonly onBlur = (): void => this.pause(true);
  private readonly onVisibility = (): void => {
    if (document.hidden) this.pause(true);
    // Online the run goes on unseen: browsers stop drawing frames in a
    // hidden tab, but still run timers (if only about once a second).
    clearInterval(this.background);
    if (document.hidden && this.online) this.background = window.setInterval(() => this.step(performance.now()), 250);
  };

  constructor(private readonly opts: GameOptions) {
    this.sound = new Sound(store.get('muted', false));
    this.renderer = new Renderer(this);
    this.input = new Input(this, this.renderer.canvas);
    this.resize();
    this.player = this.reset();

    window.addEventListener('resize', this.onResize);
    window.addEventListener('blur', this.onBlur);
    document.addEventListener('visibilitychange', this.onVisibility);
    if (opts.room) this.join(opts.room);
    this.raf = requestAnimationFrame((n) => this.frame(n));
  }

  close(): void {
    if (this.closing) return;
    this.closing = true;
    this.prompt?.close(false);
    this.leave();
    this.sound.close();
    this.input.close();
    window.removeEventListener('resize', this.onResize);
    clearInterval(this.background);
    window.removeEventListener('blur', this.onBlur);
    document.removeEventListener('visibilitychange', this.onVisibility);
    this.renderer.fadeOut(() => {
      cancelAnimationFrame(this.raf);
      this.opts.onClose();
    });
  }

  private resize(): void {
    this.W = window.innerWidth;
    this.H = window.innerHeight;
    // ~720 world units tall, but at least ~900 wide on narrow screens.
    this.baseScale = Math.min(this.H / 720, this.W / 900);
    this.applyZoom();
    this.renderer.resize();
  }

  private applyZoom(): void {
    this.scale = this.baseScale * this.zoom;
    this.viewW = this.W / this.scale;
    this.viewH = this.H / this.scale;
  }

  /** A fresh world and fox, on the title screen's track. */
  private reset(): Player {
    this.world = new World();
    this.fx.clear();
    this.player = new Player(this, this.world.pieces[0], cruiseAt(0));
    this.cruise = cruiseAt(0);
    this.speed = this.cruise;
    this.sf = 0;
    this.camX = -this.viewW * 0.28;
    this.camY = 400 - this.viewH * 0.6;
    this.score = 0;
    this.scoreFrom = 0;
    this.extra = 0;
    this.got = 0;
    this.combo = 0;
    this.lastPick = -9;
    this.stage = 1;
    this.newBest = false;
    this.catchup = 0;
    this.behind = 0;
    return this.player;
  }

  private setState(s: State): void {
    this.state = s;
    this.stateT = 0;
  }

  /** The seed of the next run: the room's online, else a retry, the pinned seed, or a new one. */
  private nextSeed(): string {
    const s = this.online?.room ?? this.retrySeed ?? this.pinned ?? randomSeed();
    this.retrySeed = null;
    return s;
  }

  /** Start a run. True if it starts part way along, near the leader. */
  private begin(): boolean {
    this.seed = this.nextSeed();
    this.world.start(this.seed, this.player.ground ?? this.world.pieces[0], this.player.s);
    this.epoch++;
    const dropped = this.spawnNearLeader();
    this.setState('play');
    this.sound.revive(this.stage);
    return dropped;
  }

  private restart(): void {
    this.reset();
    // Dropped in near the leader says so itself.
    if (!this.begin()) this.fx.toast(this.online ? `reconnected · room ${this.seed}` : `reconnected · seed ${this.seed}`);
  }

  /** Run the same track again. */
  private retry(): void {
    this.retrySeed = this.seed;
    this.restart();
  }

  /** Run a new random track, and keep doing so: unpins a chosen seed. */
  private reroll(): void {
    if (this.pinned) this.fx.toast('random seeds');
    this.pinned = null;
    this.restart();
  }

  /** The HUD button being pressed. */
  get pressedButton(): string | null {
    return this.input.pressed;
  }

  /** Pause or resume. Not online: the others don't wait, so neither does the game. */
  pause(on: boolean): void {
    if (this.closing || (on && this.online)) return;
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

  // --- controls

  pressJump(): void {
    this.sound.resume();
    if (this.state === 'paused') return this.pause(false);
    if (this.state === 'ready') this.begin();
    if (this.state === 'dead') {
      if (this.stateT > 0.7) this.restart();
      return;
    }
    this.player.pressJump();
  }

  releaseJump(): void {
    this.player.releaseJump();
  }

  pressDash(): void {
    this.sound.resume();
    if (this.state === 'ready') this.begin();
    if (this.state !== 'play') return this.pressJump();
    this.player.dash();
  }

  toggleMute(): void {
    this.sound.setMuted(!this.sound.muted);
    store.set('muted', this.sound.muted);
    this.fx.toast(this.sound.muted ? 'music off' : 'music on');
  }

  /**
   * A menu button, by its key: s(eed), r(etry), a(nother seed), o(nline), n(ame), c(opy link).
   * False if it does nothing here.
   */
  button(k: string): boolean {
    const menu = this.state === 'ready' || this.state === 'dead';
    if (!menu || this.prompt) return false;
    switch (k) {
      case 's':
        if (this.online) return false;
        this.ask({ label: 'seed (empty for random)', value: this.pinned ?? (this.state === 'dead' ? this.seed : ''), placeholder: 'random', maxLength: 16, upper: true }, (v) => {
          const seed = normSeed(v);
          this.pinned = seed || null;
          if (this.state === 'dead') this.restart();
          else this.fx.toast(seed ? `seed ${seed}` : 'random seeds');
        });
        return true;
      case 'r':
        if (this.state !== 'dead' || this.stateT <= 0.7) return false;
        this.retry();
        return true;
      case 'a':
        if (this.online || this.state !== 'dead' || this.stateT <= 0.7) return false;
        this.reroll();
        return true;
      case 'o':
        if (this.online) {
          this.leave();
          this.fx.toast('offline');
        } else {
          this.ask({ label: 'room code (empty for a new room)', value: '', placeholder: 'new room', maxLength: 16, upper: true }, (v) => {
            this.join(normSeed(v) || randomSeed());
            if (this.state === 'dead') this.restart();
          });
        }
        return true;
      case 'n':
        this.ask({ label: 'your name', value: this.name, placeholder: 'name', maxLength: 16 }, (v) => {
          const name = cleanName(v);
          if (!name) return;
          this.name = name;
          store.set('name', name);
          this.fx.toast(`hi, ${name}`);
        });
        return true;
      case 'c':
        if (!this.online) return false;
        this.copyLink();
        return true;
    }
    return false;
  }

  private ask(o: { label: string; value: string; placeholder: string; maxLength: number; upper?: boolean }, then: (v: string) => void): void {
    this.prompt = new Prompt({
      ...o,
      done: (v) => {
        this.prompt = null;
        if (v !== null && !this.closing) then(v);
      },
    });
  }

  // --- online

  /** Join a room: its code is the seed everyone in it runs. */
  join(room: string): void {
    this.leave();
    this.online = new Online(room, {
      toast: (text) => this.fx.toast(text),
      peer: (joined) => this.sound.peer(joined),
    });
    this.pinned = null;
    history.replaceState(null, '', `#fox.run/${room}`);
    this.fx.toast(`room ${room} · share the link to run together`);
  }

  private leave(): void {
    if (!this.online) return;
    this.online.close();
    this.online = null;
    this.catchup = 0;
    this.behind = 0;
    history.replaceState(null, '', location.pathname + location.search);
  }

  private copyLink(): void {
    const url = this.online?.shareUrl;
    if (!url) return;
    // No clipboard outside secure contexts: show the link instead
    if (navigator.clipboard) {
      navigator.clipboard.writeText(url).then(
        () => this.fx.toast('link copied'),
        () => this.fx.toast(url),
      );
    } else {
      this.fx.toast(url);
    }
  }

  /**
   * Online, nobody starts hopelessly far behind: past SPAWN_BEHIND behind the
   * leader, a run starts there (score 0), and the slipstream does the rest.
   */
  private spawnNearLeader(): boolean {
    const lead = this.online?.leader(performance.now()) ?? -Infinity;
    if (lead <= SPAWN_BEHIND) return false;
    const sp = this.world.spawnPoint(lead - SPAWN_BEHIND);
    if (!sp) return false;
    const p = this.player;
    const x = sp.pc.at(sp.s).x;
    this.scoreFrom = this.world.run(x);
    this.stage = stageAt(this.scoreFrom);
    p.placeOn(sp.pc, sp.s, cruiseAt(this.scoreFrom));
    this.camX = p.x - this.viewW * 0.28;
    this.camY = p.y - this.viewH * 0.6;
    this.world.tidy(this.camX - 1500, p.ground);
    this.fx.toast(`dropped in ${Math.round((lead - this.scoreFrom) / METRE)} m behind the leader`);
    return true;
  }

  /** Tell the room where we are. */
  private sendStatus(): void {
    const p = this.player;
    const state: RunState = this.state === 'paused' ? (this.resumeTo as RunState) : this.state;
    this.online?.send({
      name: this.name,
      state,
      epoch: this.epoch,
      x: this.world.run(p.x),
      y: p.y,
      rot: p.rot,
      vx: p.ground ? p.v * Math.cos(p.rot) : p.vx,
      vy: p.ground ? p.v * Math.sin(p.rot) : p.vy,
      pose: p,
      dashing: p.dashing,
      score: this.score,
      theme: this.themeIdx,
      why: this.why,
    });
  }

  /**
   * Far behind whoever leads, the fox runs at the leader's pace and then some,
   * and dashes harder: a way back to the pack, not an easier run.
   */
  private catchUp(run: number, now: number): void {
    const own = cruiseAt(run);
    const lead = this.online && this.state === 'play' ? this.online.leader(now) : -Infinity;
    this.behind = Math.max(0, lead - run);
    const k = smoothstep(CATCHUP_FROM, CATCHUP_FULL, this.behind);
    this.catchup = k;
    const pace = k > 0 ? Math.max(own, lerp(own, cruiseAt(lead), Math.min(1, k * 3))) : own;
    this.cruise = pace * (1 + CATCHUP_SURGE * k);
    this.dashBoost = DASH_BOOST * (1 + k);
  }

  // --- themes & scoring

  get theme(): Theme {
    return THEMES[this.themeIdx];
  }

  pieceColor(i: number): string {
    const cs = this.theme.pieces;
    return cs[((i % cs.length) + cs.length) % cs.length];
  }

  nextTheme(): void {
    this.prevTheme = this.themeIdx;
    this.themeIdx = this.themes.next();
    this.themeFade = 0;
    this.sound.flag();
    const p = this.player;
    this.fx.burst(p.x, p.y - 20, 40, [150, 520], 0.9, (i) => this.pieceColor(i), 5);
  }

  bonus(points: number): void {
    this.extra += points;
  }

  pick(c: Crystal): void {
    c.taken = true;
    this.combo = this.t - this.lastPick < 0.9 ? this.combo + 1 : 1;
    this.lastPick = this.t;
    this.extra += 10 * this.comboMult;
    this.got++;
    this.sound.pickup(this.combo);
    const col = this.pieceColor(c.i);
    for (let i = 0; i < 8; i++) {
      const a = rand(0, Math.PI * 2);
      this.fx.particle(c.x, c.y, Math.cos(a) * rand(60, 220), Math.sin(a) * rand(60, 220), 0.45, col, 3);
    }
    if (this.got % THEME_EVERY === 0) this.nextTheme();
  }

  get comboMult(): number {
    return Math.min(8, 1 + Math.floor(this.combo / 5));
  }

  die(why: string): void {
    const p = this.player;
    this.setState('dead');
    this.why = why;
    this.fx.shake = 16;
    this.sound.die();
    for (let i = 0; i < 80; i++) {
      const a = rand(0, Math.PI * 2);
      const s = rand(80, 650);
      this.fx.particle(p.x, p.y - 20, Math.cos(a) * s, Math.sin(a) * s - 200, rand(0.6, 1.4), this.pieceColor(i), rand(3, 7), 900);
    }
    if (this.score > this.best) {
      this.best = this.score;
      this.newBest = true;
      store.set('best', this.best);
    }
    this.sendStatus();
  }

  // --- the loop

  private update(dt: number, now: number): void {
    this.t += dt;
    this.themeFade = Math.min(1, this.themeFade + dt * 1.2);
    this.fx.tick(dt);
    if (this.state === 'paused') return;
    this.stateT += dt;
    const p = this.player;

    const run = this.state === 'play' ? this.world.run(p.x) : 0;
    this.catchUp(run, now);
    if (this.state !== 'dead') p.update(dt);
    this.world.generate(this.camX + this.viewW + 1600);

    if (this.state === 'play') {
      const run = this.world.run(p.x);
      this.score = Math.max(this.score, Math.floor((run - this.scoreFrom) / 10) + this.extra);
      const stage = stageAt(run);
      if (stage > this.stage) {
        this.stage = stage;
        this.sound.target = stage;
        this.fx.toast(`stage ${stage} · ${bpmFor(this.cruise)} bpm`);
      }
    }
    if (this.sound.ac) this.sound.bpm = bpmFor(this.cruise);

    // Camera: pull back as speed rises, follow height smoothly.
    this.speed = p.speed;
    this.sf = clamp((this.speed - 650) / 1100, 0, 1);
    if (this.state !== 'dead') {
      this.zoom += (1 - 0.2 * this.sf - this.zoom) * Math.min(1, dt * 1.5);
      this.applyZoom();
      const tx = p.x - this.viewW * 0.28;
      this.camX += (tx - this.camX) * Math.min(1, dt * 12);
      const ty = p.y - this.viewH * 0.6;
      this.camY += (ty - this.camY) * Math.min(1, dt * 4);
    }
    this.fx.update(dt);
  }

  private frame(now: number): void {
    if (this.closing && !this.renderer.canvas.isConnected) return;
    this.renderer.perf(now - this.last, this.state === 'paused');
    this.step(now);
    this.renderer.render(now);
    this.raf = requestAnimationFrame((n) => this.frame(n));
  }

  /** Simulate up to `now`, and tell the room. */
  private step(now: number): void {
    // Offline, a long gap (a stall, a hidden tab) is skipped; online the run
    // carries on through it, as it did for everyone else.
    const dt = Math.min(this.online ? 2 : 0.1, Math.max(0, now - this.last) / 1000);
    this.last = now;
    this.acc += dt;
    while (this.acc >= STEP) {
      this.update(STEP, now);
      this.acc -= STEP;
    }
    this.world.tidy(this.camX - 1500, this.player.ground);
    if (this.online) {
      this.online.prune(now);
      // Often while running; now and then otherwise, to stay on the roster.
      this.sendT -= dt;
      if (this.sendT <= 0) {
        this.sendStatus();
        this.sendT = this.state === 'play' ? SEND_EVERY : 1;
      }
    }
  }
}
