// The fox you play: its state and its physics. It runs along the track it is
// on (`ground`, `s` along it, at speed `v`), or flies free (`vx`, `vy`).

import {
  ACCEL,
  BALL_FRIC,
  BALL_G,
  BALL_R,
  BALL_STALL,
  BUFFER,
  COYOTE,
  DASH_CD,
  DASH_T,
  DJUMP_V,
  DRAG,
  FLAP_V,
  G,
  G_SLOPE,
  HB_H,
  HB_W,
  JUMP_CUT,
  JUMP_V,
  LOOP_MIN,
  MAX_V,
  WING_FALL,
  WING_G,
} from './config';
import type { Effects } from './effects';
import type { FoxPose } from './fox';
import type { Sound } from './sound';
import type { Crystal, FloorPoint, Piece, Power, PowerKind } from './track';
import { TAU, angDiff, clamp, rand } from './util';
import type { World } from './world';

/** What the fox needs from the game around it. */
export interface PlayerHost {
  readonly world: World;
  readonly sound: Sound;
  readonly fx: Effects;
  /** The speed the fox runs at, by itself. */
  readonly cruise: number;
  /** What a dash adds to it. */
  readonly dashBoost: number;
  pieceColor(i: number): string;
  die(why: string): void;
  pick(c: Crystal): void;
  bonus(points: number): void;
}

export interface Ghost {
  x: number;
  y: number;
  rot: number;
  life: number;
}

const GHOST_LIFE = 0.2;
const TRAIL_LEN = 44;
const FLAP_T = 0.22;

export class Player implements FoxPose {
  x = 0;
  y: number;
  vx = 0;
  vy = 0;
  rot = 0;
  /** The piece of track it runs on, or null in the air. */
  ground: Piece | null;
  /** Distance along `ground`, and speed along it. */
  s = 1200;
  v: number;

  jumps = 0;
  coyote = 0;
  /** A jump pressed a moment too early still happens on landing. */
  buffer = 0;
  held = false;
  dashT = 0;
  dashReady = true;
  dashCd = 0;
  /** Flashes the dash meter as the dash comes back. */
  dashFlash = 0;
  private dashWas = true;

  phase = 0;
  airPh = 0;
  squash = 0;
  inLoop = false;
  /** A power-up's mode while it lasts, and the power-up behind it. */
  mode: PowerKind | null = null;
  zone: Power | null = null;
  flapT = 0;
  roll = 0;

  /** Where the tail has been, for the rainbow trail. */
  trail: { x: number; y: number }[] = [];
  /** Afterimages left by a dash. */
  ghosts: Ghost[] = [];

  constructor(
    private readonly host: PlayerHost,
    pc: Piece,
    v: number,
  ) {
    this.ground = pc;
    this.y = pc.at(this.s).y;
    this.v = v;
  }

  /** Put the fox down `s` along `pc`, running at `v`. */
  placeOn(pc: Piece, s: number, v: number): void {
    const pt = pc.at(s);
    this.ground = pc;
    this.s = s;
    this.x = pt.x;
    this.y = pt.y;
    this.rot = pt.a;
    this.v = v;
    this.trail.length = 0;
  }

  get air(): boolean {
    return !this.ground;
  }

  /** Speed, whichever way it is going. */
  get speed(): number {
    return this.ground ? this.v : Math.hypot(this.vx, this.vy);
  }

  get dashing(): boolean {
    return this.dashT > 0;
  }

  dashAvail(): boolean {
    return this.dashT <= 0 && this.dashCd <= 0 && this.dashReady;
  }

  // --- controls

  pressJump(): void {
    this.held = true;
    this.buffer = BUFFER;
  }

  releaseJump(): void {
    this.held = false;
    if (!this.ground && !this.mode && this.vy < -JUMP_CUT && this.dashT <= 0) this.vy = -JUMP_CUT;
  }

  /** Dash: a burst of speed that smashes firewalls. Once in the air until landing. */
  dash(): void {
    const { host } = this;
    // No dash with a power-up: with wings it flaps, as a ball it does nothing.
    if (this.mode === 'wings') return this.pressJump();
    if (this.mode || this.dashT > 0 || !this.dashReady || this.dashCd > 0) return;
    this.dashT = DASH_T;
    this.dashCd = DASH_CD;
    if (this.ground) this.v = Math.min(MAX_V, Math.max(this.v, host.cruise) + host.dashBoost);
    else {
      this.dashReady = false;
      this.vx = Math.min(MAX_V, Math.max(this.vx, host.cruise) + host.dashBoost);
      this.vy = 0;
    }
    host.fx.shakeAtLeast(4);
    host.sound.dash();
    for (let i = 0; i < 14; i++) host.fx.particle(this.x - 20, this.y - rand(5, 35), rand(-500, -150), rand(-60, 60), 0.4, host.pieceColor(i), 4);
  }

  // --- simulation

  update(dt: number): void {
    const { host } = this;
    const { world, fx, sound } = host;
    const prevX = this.x;
    const prevY = this.y;
    this.coyote -= dt;
    this.buffer -= dt;
    this.dashCd -= dt;
    const avail = this.dashAvail();
    if (avail && !this.dashWas) this.dashFlash = 0.45;
    this.dashWas = avail;
    this.dashFlash = Math.max(0, this.dashFlash - dt);
    this.squash = Math.max(0, this.squash - dt * 5);
    this.flapT = Math.max(0, this.flapT - dt);
    const dashing = this.dashT > 0;
    if (dashing) this.dashT -= dt;

    if (this.ground) {
      if (!this.run(dt)) return;
    } else {
      this.fly(dt, dashing);
      if (this.airCollide(prevX, prevY)) return;
      if (!this.ground) this.ceiling();
    }

    // Power-ups reach from the void to the sky: crossing one's line takes it.
    for (const z of world.powers) if (!z.taken && prevX < z.x0 && this.x >= z.x0) this.powerUp(z);
    if (this.zone && this.x >= this.zone.x1) this.powerDown();

    if (this.buffer > 0 && this.tryJump()) this.buffer = 0;

    // Firewalls (only ever on flat ground, so no rotation to worry about).
    const left = this.x - HB_W / 2;
    const right = this.x + HB_W / 2;
    for (const w of world.walls) {
      if (!w.alive || right < w.x || left > w.x + w.w || this.y < w.y - w.h || this.y - HB_H > w.y) continue;
      if (this.dashT <= 0) return host.die('blocked by a firewall');
      w.alive = false;
      host.bonus(50);
      fx.shake = 10;
      sound.smash();
      for (let i = 0; i < 30; i++) {
        fx.particle(w.x + rand(0, w.w), w.y - rand(0, w.h), rand(100, 700), rand(-400, 200), rand(0.4, 0.9), i % 3 ? '#ff2a6d' : '#ffb000', rand(3, 7), 1400);
      }
      fx.toast('firewall bypassed +50');
    }
    for (const o of world.pylons) {
      if (right - 4 < o.x || left + 4 > o.x + o.w || this.y - 4 < o.y0 || this.y - HB_H + 4 > o.y1) continue;
      return host.die('fried by a firewall');
    }

    const cx = this.x + Math.sin(this.rot) * 20;
    const cy = this.y - Math.cos(this.rot) * 20;
    const reach = this.dashT > 0 ? 62 : 38;
    for (const c of world.crystals) {
      if (c.taken) continue;
      const dx = c.x - cx;
      const dy = c.y - cy;
      if (dx * dx + dy * dy < reach * reach) host.pick(c);
    }

    this.trail.push(this.trailRoot());
    if (this.trail.length > TRAIL_LEN) this.trail.shift();
    const lg = this.ghosts[this.ghosts.length - 1];
    if (this.dashT > 0 && (!lg || Math.hypot(this.x - lg.x, this.y - lg.y) > 36)) this.ghosts.push({ x: this.x, y: this.y, rot: this.rot, life: GHOST_LIFE });
    for (const g of this.ghosts) g.life -= dt;
    this.ghosts = this.ghosts.filter((g) => g.life > 0);

    if (!this.ground && this.y > world.voidY(this.x)) host.die('fell into the void');
  }

  /** Running (or rolling) along the ground. False if that was the end of it. */
  private run(dt: number): boolean {
    const { host } = this;
    const pc = this.ground as Piece;
    const mode = this.mode;
    let pt = pc.at(this.s);
    if (mode === 'ball') {
      // Rolling: no legs to run with, only the slope and a little friction.
      this.v += (BALL_G * Math.sin(pt.a) - BALL_FRIC) * dt;
    } else {
      this.v += G_SLOPE * Math.sin(pt.a) * dt;
      if (this.v < host.cruise) this.v += ACCEL * dt;
      else this.v -= (this.v - host.cruise) * DRAG * dt;
    }
    for (const z of pc.zones) if (this.s >= z.s0 && this.s <= z.s1) this.v = Math.max(this.v, z.v);
    if (mode === 'wings' && this.zone) this.v = this.zone.v;
    if (pt.loop) {
      this.v = Math.max(this.v, LOOP_MIN);
      if (!this.inLoop) host.sound.whoosh();
    }
    this.inLoop = pt.loop;
    this.v = clamp(this.v, mode === 'ball' ? 0 : 150, MAX_V);
    if (mode === 'ball' && this.v < BALL_STALL) {
      host.die('ran out of momentum');
      return false;
    }
    const s0 = this.s;
    this.s += this.v * dt;
    for (const b of pc.boosts) {
      if (s0 < b.s && this.s >= b.s && this.v < b.v + 200) {
        this.v = Math.max(this.v, b.v);
        host.fx.flash = 0.6;
        host.fx.shakeAtLeast(3);
        host.sound.boost();
      }
    }
    if (this.s >= pc.len) {
      const e = pc.at(pc.len);
      const over = this.s - pc.len;
      this.x = e.x + Math.cos(e.a) * over;
      this.y = e.y + Math.sin(e.a) * over;
      this.leaveGround(e.a);
    } else {
      pt = pc.at(this.s);
      this.x = pt.x;
      this.y = pt.y;
      this.rot = pt.a;
      // Too fast for a crest: the ground falls away and we fly.
      const k = pc.curv(this.s);
      // A ball hugs the track harder: it rolls over most crests.
      if (!pt.loop && k > 0 && this.v * this.v * k > G * Math.cos(pt.a) * (mode === 'ball' ? 4 : 1)) this.leaveGround(pt.a);
    }
    this.phase += (dt * this.v) / 125;
    this.roll += (dt * this.v) / BALL_R;
    return true;
  }

  private fly(dt: number, dashing: boolean): void {
    this.inLoop = false;
    if (this.mode === 'wings' && this.zone) {
      this.vy = Math.min(this.vy + WING_G * dt, WING_FALL);
      this.vx = this.zone.v;
    } else {
      if (dashing) this.vy = Math.min(this.vy, 0) * 0.5;
      else this.vy = Math.min(this.vy + G * dt, 2000);
      if (!this.mode && this.vx < this.host.cruise * 0.75) this.vx += 500 * dt;
    }
    this.roll += (dt * this.vx) / BALL_R;
    this.x += this.vx * dt;
    this.y += this.vy * dt;
    const target = clamp(Math.atan2(this.vy, this.vx) * 0.5, -0.5, 0.7);
    this.rot += angDiff(target, this.rot) * Math.min(1, dt * 8);
    this.airPh += ((this.vy < 0 ? 0.0 : 0.42) - this.airPh) * Math.min(1, dt * 6);
  }

  private powerUp(z: Power): void {
    const { fx } = this.host;
    z.taken = true;
    this.mode = z.kind;
    this.zone = z;
    this.dashT = 0;
    if (z.kind === 'wings') {
      if (this.ground) this.v = z.v;
      else this.vx = z.v;
      this.jumps = 0;
      fx.toast('wings! tap to flap');
    } else {
      // Rolled up with a shove: from here on, momentum is all there is.
      if (this.ground) this.v = Math.max(this.v, z.v);
      else this.vx = Math.max(this.vx, z.v);
      fx.toast('ball! keep your momentum');
    }
    fx.flash = 0.5;
    this.host.sound.power();
    this.host.bonus(25);
    fx.burst(this.x, this.y - 20, 36, [120, 480], 0.7, () => (z.kind === 'wings' ? '#bff0ff' : '#ffa64d'), 4);
  }

  private powerDown(): void {
    const was = this.mode;
    this.mode = null;
    this.zone = null;
    // One jump left to sort out the landing.
    if (!this.ground) this.jumps = 1;
    this.host.sound.powerEnd();
    for (let i = 0; i < 20; i++) {
      this.host.fx.particle(this.x + rand(-20, 20), this.y - rand(0, 40), rand(-200, 200), rand(-250, 50), 0.6, was === 'wings' ? '#ffffff' : '#ffa64d', 4, 900);
    }
  }

  private leaveGround(a: number): void {
    this.vx = this.v * Math.cos(a);
    this.vy = this.v * Math.sin(a);
    this.ground = null;
    this.coyote = COYOTE;
    this.airPh = 0.1;
  }

  /** Landing, or crashing into the side of a piece. True if that was fatal. */
  private airCollide(prevX: number, prevY: number): boolean {
    for (const pc of this.host.world.pieces) {
      if (this.x < pc.x0 || this.x > pc.x1) continue;
      const f1 = pc.floorAt(this.x);
      if (!f1 || this.y < f1.y) continue;
      // Under a slab: running the low road beneath it.
      if (pc.thick && this.y - HB_H > f1.y + pc.thick - 8) continue;
      const f0 = prevX >= pc.x0 ? pc.floorAt(prevX) : null;
      if (f0 && prevY <= f0.y + 4) {
        this.land(pc, f1);
        return false;
      }
      if (!f0) {
        // Came in from the side of this piece.
        if (this.y - f1.y < 24 + pc.thick * 0.4) {
          this.land(pc, f1);
          return false;
        }
        if (pc.thick) {
          // The nose of a slab only knocks you down onto the low road.
          this.bonk(f1.y + pc.thick);
          continue;
        }
        this.host.die('crashed into a wall');
        return true;
      }
    }
    return false;
  }

  /** Hit a ceiling at `ry`: pushed down below it, rising speed lost. */
  private bonk(ry: number): void {
    this.y = ry + HB_H;
    if (this.vy > -200) {
      this.vy = Math.max(this.vy, 0);
      return;
    }
    this.vy = 80;
    this.host.fx.shakeAtLeast(3);
    this.host.sound.bonk();
    for (let i = 0; i < 8; i++) this.host.fx.particle(this.x + rand(-12, 12), ry + 2, rand(-160, 160), rand(40, 220), 0.3, '#ff5cf4', 3, 900);
  }

  private ceiling(): void {
    for (const r of this.host.world.roofs) {
      const ry = r.at(this.x);
      if (ry !== null && ry < this.y - 4 && this.y - HB_H < ry) this.bonk(ry);
    }
  }

  private land(pc: Piece, f: FloorPoint): void {
    const impact = this.vy;
    this.ground = pc;
    this.s = f.s;
    const pt = pc.at(this.s);
    this.x = pt.x;
    this.y = pt.y;
    this.rot = pt.a;
    this.v = this.vx * Math.cos(pt.a) + this.vy * Math.sin(pt.a);
    // A ball bounces its way into the roll: it keeps most of the speed a runner would lose.
    if (this.mode === 'ball') this.v = Math.max(this.v, 0) + 0.85 * (Math.hypot(this.vx, this.vy) - Math.max(this.v, 0));
    this.v = clamp(this.v, 200, MAX_V);
    this.jumps = 0;
    this.dashReady = true;
    this.coyote = COYOTE;
    this.squash = clamp(impact / 1400, 0, 1);
    if (impact > 700) {
      for (let i = 0; i < 10; i++) this.host.fx.particle(this.x + rand(-20, 20), this.y, rand(-250, 150), rand(-200, -40), 0.35, '#ff5cf4', 3, 900);
    }
  }

  /** Jump if it can: off the ground, a moment after leaving it, or once more in the air. */
  private tryJump(): boolean {
    const { sound } = this.host;
    if (this.mode === 'wings') return this.flap();
    if (this.ground || this.coyote > 0) {
      if (this.ground) {
        const a = this.ground.at(this.s).a;
        this.vx = this.v * Math.cos(a) + Math.sin(a) * JUMP_V;
        this.vy = this.v * Math.sin(a) - Math.cos(a) * JUMP_V;
        this.ground = null;
        this.airPh = 0;
      } else this.vy = Math.min(this.vy, 0) - JUMP_V;
      this.jumps = 1;
      sound.jump(false);
    } else if (this.mode === 'ball') {
      // A ball only jumps off the ground.
      return false;
    } else if (this.jumps === 0) {
      this.vy = Math.min(this.vy, 0) - JUMP_V;
      this.jumps = 1;
      sound.jump(false);
    } else if (this.jumps < 2) {
      this.vy = -DJUMP_V;
      this.jumps = 2;
      sound.jump(true);
      for (let i = 0; i < 16; i++) {
        const a = (i / 16) * TAU;
        this.host.fx.particle(this.x, this.y - 10, Math.cos(a) * 220, Math.sin(a) * 90 + 120, 0.35, this.host.pieceColor(i), 3);
      }
    } else return false;
    this.coyote = 0;
    this.dashT = 0;
    if (!this.held) this.vy = Math.max(this.vy, -JUMP_CUT * 1.5);
    return true;
  }

  private flap(): boolean {
    if (this.ground) {
      const a = this.ground.at(this.s).a;
      this.vx = this.v * Math.cos(a);
      this.ground = null;
      this.airPh = 0;
    }
    this.vy = -FLAP_V;
    this.flapT = FLAP_T;
    this.coyote = 0;
    this.host.sound.flap();
    for (let i = 0; i < 6; i++) {
      this.host.fx.particle(this.x - 10 + rand(-12, 12), this.y - 30, rand(-220, -60), rand(80, 260), 0.45, i % 2 ? '#ffffff' : '#bff0ff', 3, 600);
    }
    return true;
  }

  /**
   * Where the trail starts, in world space: inside the fox's rump, so its
   * front end is always hidden under the body, whatever the tail is doing.
   */
  private trailRoot(): { x: number; y: number } {
    const ball = this.mode === 'ball';
    const lx = ball ? 0 : -6 * 1.1;
    const ly = ball ? -BALL_R : -28 * 1.1;
    const c = Math.cos(this.rot);
    const s = Math.sin(this.rot);
    return { x: this.x + c * lx - s * ly, y: this.y + s * lx + c * ly };
  }
}
