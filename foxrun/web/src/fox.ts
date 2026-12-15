// Drawing the fox: running, flying with wings, or curled into a ball. Pure
// drawing from a pose, so it draws the other players' foxes just the same.

import { BALL_R } from './config';
import type { PowerKind } from './track';
import { TAU, clamp, lerp, rgba } from './util';

/** All drawing needs to know of a fox, besides where it is. */
export interface FoxPose {
  air: boolean;
  /** Stride, counting up a cycle per stride. */
  phase: number;
  /** Legs in the air: 0 tucked up (rising) to 0.42 reaching (falling). */
  airPh: number;
  /** Landing squash, 0..1. */
  squash: number;
  mode: PowerKind | null;
  /** Time left of a wing flap. */
  flapT: number;
  /** The ball's spin. */
  roll: number;
  vy: number;
}

export interface FoxLook {
  alpha: number;
  /** Stretched along the run while dashing. */
  stretch: number;
  /** 0..1, how fast it is going: ears and tail lie back. */
  speed: number;
  /** The clock, for the tail's sway. */
  t: number;
  /** Colour of the visor and markings. */
  tint: string;
  dead: boolean;
}

const MARK = '#5bcefa';

// Gradients belong to a context: one set per context.
const bodies = new WeakMap<CanvasRenderingContext2D, CanvasGradient>();
const balls = new WeakMap<CanvasRenderingContext2D, Map<number, CanvasGradient>>();

type Pt = { x: number; y: number };

/** The fox, facing right with its feet at (x, y) before rotating by `rot`. */
export function drawFox(ctx: CanvasRenderingContext2D, x: number, y: number, rot: number, p: FoxPose, look: FoxLook): void {
  const { air } = p;
  const ph = air ? p.airPh : p.phase % 1;
  const sp = look.speed;
  const g = (1 - Math.cos(TAU * ph)) / 2; // 0 = stretched out, 1 = gathered
  const bob = air ? 0 : -2.5 * g;
  const sq = p.squash;
  const mark = look.tint;

  ctx.save();
  ctx.globalAlpha = look.alpha;
  ctx.translate(x, y);
  ctx.rotate(rot);
  if (p.mode === 'ball') {
    ctx.translate(0, -BALL_R * (1 - 0.15 * sq));
    ctx.scale(1 + 0.15 * sq, 1 - 0.15 * sq);
    drawCurl(ctx, BALL_R, p.roll, mark);
    ctx.restore();
    return;
  }
  ctx.scale(1.1 * look.stretch * (1 + 0.12 * sq), (1.1 * (1 - 0.2 * sq)) / Math.sqrt(look.stretch));

  const hip = { x: -15 + 4 * g, y: -27 - 1.5 * g + bob };
  const sh = { x: 15 - 3 * g, y: -28 + bob };

  // A leg: stockinged lower segments and paw, then a muscled upper segment over them.
  const seg = (pts: Pt[], widths: number[], colors: string[]): void => {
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
  const dir = (o: Pt, a: number, l: number): Pt => ({ x: o.x + Math.sin(a) * l, y: o.y + Math.cos(a) * l });
  // Front leg: shoulder swings, wrist folds on the way forward.
  const front = (q: number, near: boolean): void => {
    const c = Math.cos(TAU * q);
    const s = Math.sin(TAU * q);
    const a1 = 0.1 + 0.8 * c;
    const fold = air ? 0.3 : Math.max(0, -s);
    const knee = dir(sh, a1, 14);
    const paw = dir(knee, a1 - 0.15 - fold * 1.7, 13);
    seg([{ x: sh.x, y: sh.y - 2 }, knee, paw], [9, 4.5], near ? ['#ee7420', '#2a0d08'] : ['#a8461a', '#1a0605']);
  };
  // Back leg: thigh, shin and the long hind foot.
  const back = (q: number, near: boolean): void => {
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
  const wingAng = !wings ? 0 : p.flapT > 0 ? 0.5 - 1.25 * Math.sin((1 - p.flapT / 0.22) * Math.PI) : air ? 0.35 + 0.12 * Math.sin(look.t * 5) : 0.05;
  if (wings) {
    ctx.save();
    ctx.translate(root.x + 4, root.y - 1);
    drawWing(ctx, wingAng + 0.18, '#9fdcf5', '#2851a9');
    ctx.restore();
  }

  back(ph + 0.09, false);
  front(ph + 0.09, false);

  // Tail: a tapered, streaming brush.
  const tp: Pt[] = [{ x: hip.x - 9, y: hip.y - 5 }];
  let ang = Math.PI + 0.3 - 0.12 * sp + (air ? clamp(p.vy / 2500, -0.25, 0.25) : 0);
  for (let i = 1; i < 8; i++) {
    ang += -0.045 + Math.sin(look.t * 10 - i * 0.8) * 0.08 * (0.3 + i / 8) * (1 - 0.5 * sp);
    const prev = tp[i - 1];
    tp.push({ x: prev.x + Math.cos(ang) * 7, y: prev.y + Math.sin(ang) * 7 });
  }
  const tw = [3, 5.5, 7.5, 8.5, 8.5, 8, 6, 2.5];
  const tailShape = (from: number, color: string): void => {
    const L: Pt[] = [];
    const R: Pt[] = [];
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
  let body = bodies.get(ctx);
  if (!body) {
    body = ctx.createLinearGradient(0, -42, 0, -14);
    body.addColorStop(0, '#ffa64d');
    body.addColorStop(1, '#e0601a');
    bodies.set(ctx, body);
  }
  ctx.fillStyle = body;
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
  ctx.strokeStyle = rgba(mark, 0.9);
  ctx.lineWidth = 1.3;
  ctx.beginPath();
  ctx.moveTo(hip.x + 1, hip.y - 3);
  ctx.lineTo(mx - 2, hip.y - 4 - 2 * g);
  ctx.lineTo(mx + 3, sh.y - 1);
  ctx.lineTo(sh.x - 5, sh.y - 1);
  ctx.stroke();
  ctx.fillStyle = mark === MARK ? '#bff0ff' : mark;
  ctx.fillRect(hip.x, hip.y - 4, 2.2, 2.2);
  ctx.fillRect(sh.x - 6, sh.y - 2, 2.2, 2.2);

  back(ph, true);
  front(ph, true);
  if (wings) {
    ctx.save();
    ctx.translate(root.x, root.y);
    drawWing(ctx, wingAng, '#ffffff', '#5bcefa');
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
  const ear = (bx: number, color: string, inner: string): void => {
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
  // The visor: red once the connection is lost.
  ctx.fillStyle = rgba(look.dead ? '#ff2a6d' : mark, 0.35);
  ctx.beginPath();
  ctx.arc(hc.x + 4.5, hc.y - 2.5, 4.5, 0, TAU);
  ctx.fill();
  ctx.fillStyle = look.dead ? '#ff2a6d' : mark === MARK ? '#7fe0ff' : mark;
  ctx.beginPath();
  ctx.ellipse(hc.x + 4.8, hc.y - 2.6, 2.8, 1.6, 0.25, 0, TAU);
  ctx.fill();
  ear(hc.x - 1, '#f7842a', '#5a1d0a');

  ctx.restore();
}

/** A wing with its root at (0, 0), reaching back and up; `ang` raises it. */
export function drawWing(ctx: CanvasRenderingContext2D, ang: number, fill: string, edge: string): void {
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

/** The fox curled up, centred on (0, 0) and turned by `spin`. */
export function drawCurl(ctx: CanvasRenderingContext2D, r: number, spin: number, mark = MARK): void {
  ctx.save();
  ctx.rotate(spin);
  let fills = balls.get(ctx);
  if (!fills) balls.set(ctx, (fills = new Map()));
  let fill = fills.get(r);
  if (!fill) {
    fill = ctx.createRadialGradient(-r * 0.35, -r * 0.35, 1, 0, 0, r);
    fill.addColorStop(0, '#ffb565');
    fill.addColorStop(1, '#d9561a');
    fills.set(r, fill);
  }
  ctx.fillStyle = fill;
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
  ctx.strokeStyle = rgba(mark, 0.9);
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
