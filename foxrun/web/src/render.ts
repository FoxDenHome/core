// Drawing a frame: the synthwave sky, the world, the other players, the fox,
// then the HUD (hud.ts) over it all.

import { DASH_CD, DASH_T, DS, FONT, METRE } from './config';
import { THEMES } from './themes';
import { drawCurl, drawFox, drawWing } from './fox';
import type { Game } from './game';
import { drawHud } from './hud';
import type { Rival } from './net';
import type { Piece, Power, Pylon, Roof } from './track';
import { TAU, clamp, ctx2d, lerp, makeCanvas, rand, rgba } from './util';

interface TextEntry {
  c: HTMLCanvasElement;
  w: number;
  h: number;
  dx: number;
}

export interface TextStyle {
  color?: string;
  align?: CanvasTextAlign;
  /** 'transparent' draws plain text, straight to the canvas. */
  glow?: string;
  weight?: string;
  /** Paint it in the flag's colours, from x + flag[0] to x + flag[1]. */
  flag?: [number, number];
}

interface Hit {
  id: string;
  x0: number;
  y0: number;
  x1: number;
  y1: number;
}

/** A rival on screen, for the HUD to label (screen coordinates). */
export interface RivalMark {
  rival: Rival;
  x: number;
  y: number;
  /** How far ahead of us, in metres (negative: behind). */
  ahead: number;
  onScreen: boolean;
}

const RIVAL_ALPHA = 0.5;

export class Renderer {
  readonly canvas: HTMLCanvasElement;
  readonly ctx: CanvasRenderingContext2D;
  /** Scanlines and vignette over the canvas. */
  private readonly overlay: HTMLDivElement;
  /** The page's overflow style, hidden while the game is up. */
  private readonly prevOverflow: string;
  /** Canvas pixels per CSS pixel. */
  px = 1;
  /** Render resolution, lowered if frames come too slowly. */
  private res = 1;
  private ivs: number[] = [];
  private perfSkip = 1;
  private sprites = new Map<string, HTMLCanvasElement>();
  private texts = new Map<string, TextEntry>();
  /** Buttons the HUD drew this frame. */
  private hits: Hit[] = [];
  private bg: HTMLCanvasElement | null = null;
  private pulse: CanvasGradient | null = null;
  /**
   * How far the background has scrolled, in screen pixels. Summed frame by
   * frame: camX * scale would run backwards when the camera zooms out, as
   * the drop in scale outweighs the move once camX is large.
   */
  private scroll = 0;
  private scrollCamX = 0;
  private readonly stars = Array.from({ length: 140 }, () => ({ x: Math.random(), y: Math.random() * 0.62, z: rand(0.2, 1), p: rand(0, TAU) }));
  private readonly streaks = Array.from({ length: 26 }, () => ({ y: Math.random(), o: Math.random(), l: rand(0.08, 0.25), v: rand(0.8, 1.6) }));
  /** The rivals this frame, for the HUD. */
  marks: RivalMark[] = [];

  constructor(private readonly g: Game) {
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
    this.ctx = ctx2d(c, { alpha: false });
    // Scanlines and vignette never change: the browser composites them over
    // the canvas, instead of the game painting them over every pixel each frame.
    const fx = (this.overlay = document.createElement('div'));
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
  }

  fadeOut(then: () => void): void {
    this.canvas.style.opacity = this.overlay.style.opacity = '0';
    setTimeout(() => {
      this.canvas.remove();
      this.overlay.remove();
      document.documentElement.style.overflow = this.prevOverflow;
      then();
    }, 600);
  }

  resize(): void {
    const { W, H } = this.g;
    this.applyRes();
    const r0 = Math.min(W, H) * 0.35;
    const r1 = Math.max(W, H) * 0.75;
    this.overlay.style.background = `repeating-linear-gradient(rgba(0,0,0,0.22) 0 1px, transparent 1px 3px), radial-gradient(circle closest-corner, rgba(0,0,0,0) ${r0}px, rgba(0,0,0,0.55) ${r1}px)`;
    this.overlay.style.backgroundSize = 'auto, 100% 100%';
  }

  private applyRes(): void {
    const px = Math.min(window.devicePixelRatio || 1, 2) * this.res;
    this.canvas.width = Math.round(this.g.W * px);
    this.canvas.height = Math.round(this.g.H * px);
    this.px = this.canvas.width / this.g.W;
    this.sprites.clear();
    this.texts.clear();
  }

  /** Too slow for the screen (under ~45 fps)? Draw fewer pixels. */
  perf(iv: number, paused: boolean): void {
    if (paused || iv > 250) return;
    this.ivs.push(iv);
    if (this.ivs.length < 40) return;
    const med = this.ivs.sort((a, b) => a - b)[20];
    this.ivs.length = 0;
    if (this.perfSkip > 0) {
      this.perfSkip--;
      return;
    }
    const dpr = Math.min(window.devicePixelRatio || 1, 2);
    if (med > 22 && dpr * this.res > 0.65) {
      this.res = Math.max(0.65 / dpr, this.res * 0.8);
      this.applyRes();
      this.perfSkip = 1;
    }
  }

  render(now: number): void {
    const { ctx, px, g } = this;
    const { W, H } = g;
    const moved = g.camX - this.scrollCamX;
    this.scrollCamX = g.camX;
    // A jump (a new run, dropped in near the leader) isn't scrolling.
    if (Math.abs(moved) < g.viewW) this.scroll += moved * g.scale;
    // The background is all soft glow and distant hills: on a sharp screen,
    // draw it at one canvas pixel per CSS pixel and scale it up.
    const bpx = Math.min(px, 1);
    if (bpx < px) {
      const bg = this.bg ?? (this.bg = makeCanvas(1, 1));
      const bw = Math.round(W * bpx);
      const bh = Math.round(H * bpx);
      if (bg.width !== bw || bg.height !== bh) {
        bg.width = bw;
        bg.height = bh;
      }
      const b = ctx2d(bg, { alpha: false });
      b.setTransform(bpx, 0, 0, bpx, 0, 0);
      this.drawBackground(b);
      ctx.setTransform(1, 0, 0, 1, 0, 0);
      ctx.drawImage(bg, 0, 0, this.canvas.width, this.canvas.height);
    } else {
      ctx.setTransform(px, 0, 0, px, 0, 0);
      this.drawBackground(ctx);
    }

    const shake = g.fx.shake;
    const sx = shake ? rand(-shake, shake) : 0;
    const sy = shake ? rand(-shake, shake) : 0;
    const s = g.scale * px;
    ctx.setTransform(s, 0, 0, s, (-g.camX * g.scale + sx) * px, (-g.camY * g.scale + sy) * px);
    this.drawWorld(now);

    ctx.setTransform(px, 0, 0, px, 0, 0);
    this.drawStreaks();
    if (g.fx.flash > 0) {
      ctx.fillStyle = `rgba(120,230,255,${g.fx.flash * 0.18})`;
      ctx.fillRect(0, 0, W, H);
    }
    this.hits.length = 0;
    drawHud(this, g);
  }

  // --- helpers for the HUD

  /** A small canvas drawn once and reused, kept until the next resize. */
  sprite(key: string, w: number, h: number, draw: (x: CanvasRenderingContext2D) => void): HTMLCanvasElement {
    let c = this.sprites.get(key);
    if (!c) {
      c = makeCanvas(w * this.px, h * this.px);
      const x = ctx2d(c);
      x.scale(c.width / w, c.height / h);
      draw(x);
      this.sprites.set(key, c);
    }
    return c;
  }

  /**
   * Text with a neon glow. A shadow blur is slow to draw, so each glowing
   * string is drawn once into a small canvas and reused while it is shown.
   */
  text(str: string, x: number, y: number, size: number, { color = '#ffd6ff', align = 'center', glow = '#c800c8', weight = 'bold', flag }: TextStyle = {}): void {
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
    const key = `${str}|${font}|${color}|${align}|${glow}|${flag ? this.g.themeIdx + ':' + flag.join(',') : ''}`;
    let e = texts.get(key);
    if (e) texts.delete(key);
    else {
      ctx.font = font;
      const w = ctx.measureText(str).width;
      const pad = size;
      // Reuse the least recently shown canvas once there are plenty.
      let c: HTMLCanvasElement | null = null;
      if (texts.size >= 40) {
        const [k0, e0] = texts.entries().next().value as [string, TextEntry];
        texts.delete(k0);
        c = e0.c;
      }
      const cw = w + pad * 2;
      const ch = size * 1.4 + pad * 2;
      c = c ?? makeCanvas(1, 1);
      c.width = Math.ceil(cw * this.px);
      c.height = Math.ceil(ch * this.px);
      // Drawn in device pixels, with no transform: WebKit (iOS Safari)
      // misplaces a blurred text shadow under a scaled context, leaving
      // the glow below the text and cut off by the canvas edge.
      const px = this.px;
      const t = ctx2d(c);
      t.font = `${weight} ${size * px}px ${FONT}`;
      t.textAlign = 'left';
      t.textBaseline = 'middle';
      t.shadowColor = glow;
      // Shadows ignore the transform anyway, so this is the same blur as before.
      t.shadowBlur = size * 0.5;
      const dx = align === 'center' ? w / 2 : align === 'right' ? w : 0;
      if (flag) {
        const fg = t.createLinearGradient((pad + dx + flag[0]) * px, 0, (pad + dx + flag[1]) * px, 0);
        const cs = this.g.theme.pieces;
        cs.forEach((col, i) => fg.addColorStop(cs.length === 1 ? 0 : i / (cs.length - 1), col));
        t.fillStyle = fg;
      } else t.fillStyle = color;
      t.fillText(str, pad * px, (ch / 2) * px);
      e = { c, w: cw, h: ch, dx: dx + pad };
    }
    texts.set(key, e);
    ctx.drawImage(e.c, x - e.dx, y - e.h / 2, e.w, e.h);
  }

  /** The width of a string in the HUD's font. */
  measure(str: string, size: number, weight = 'bold'): number {
    this.ctx.font = `${weight} ${size}px ${FONT}`;
    return this.ctx.measureText(str).width;
  }

  /**
   * A dark frame with a neon edge like the track's, centred on cx, to set
   * menus and messages off from the busy world behind them. Kept on screen.
   */
  panel(cx: number, y0: number, w: number, y1: number): void {
    const { ctx } = this;
    const { W, H } = this.g;
    w = Math.min(w, W - 12);
    const x0 = cx - w / 2;
    y0 = Math.max(y0, 6);
    const h = Math.min(y1, H - 6) - y0;
    ctx.fillStyle = 'rgba(8,0,18,0.82)';
    ctx.fillRect(x0, y0, w, h);
    ctx.strokeStyle = 'rgba(255,60,240,0.2)';
    ctx.lineWidth = 8;
    ctx.strokeRect(x0, y0, w, h);
    ctx.strokeStyle = '#ff5cf4';
    ctx.lineWidth = 2;
    ctx.strokeRect(x0, y0, w, h);
  }

  /** The width of a row of buttons. */
  buttonsWidth(list: [string, string][], size: number): number {
    return this.buttonWidths(list, size).reduce((a, b) => a + b, 0) + size * (list.length - 1);
  }

  private buttonWidths(list: [string, string][], size: number): number[] {
    return list.map(([, label]) => this.measure(label, size, 'normal') + size * 1.8);
  }

  /** A row of buttons centred on (cx, y): [key, label] pairs, tappable or clicked. */
  buttons(list: [string, string][], cx: number, y: number, size: number, pressed: string | null): void {
    const { ctx } = this;
    const gap = size;
    const ws = this.buttonWidths(list, size);
    const h = size * 2.1;
    let x = cx - this.buttonsWidth(list, size) / 2;
    list.forEach(([id, label], i) => {
      const w = ws[i];
      ctx.fillStyle = pressed === id ? 'rgba(255,60,240,0.35)' : 'rgba(40,0,70,0.65)';
      ctx.fillRect(x, y - h / 2, w, h);
      ctx.strokeStyle = 'rgba(255,92,244,0.75)';
      ctx.lineWidth = 1.5;
      ctx.strokeRect(x, y - h / 2, w, h);
      this.text(label, x + w / 2, y, size, { weight: 'normal', glow: 'transparent' });
      this.hits.push({ id, x0: x, y0: y - h / 2, x1: x + w, y1: y + h / 2 });
      x += w + gap;
    });
  }

  /** The button at (x, y), if any. */
  hitAt(x: number, y: number): string | null {
    return this.hits.find((b) => x >= b.x0 && x <= b.x1 && y >= b.y0 && y <= b.y1)?.id ?? null;
  }

  // --- the sky

  private drawStreaks(): void {
    const { ctx, g } = this;
    const { W, H } = g;
    // Speed lines; brighter while catching up.
    const a = g.state === 'dead' ? 0 : (g.sf - 0.25) * 0.5 + g.catchup * 0.4;
    if (a <= 0) return;
    const img = this.sprite('streak', 64, 1, (x) => {
      const gr = x.createLinearGradient(0, 0, 64, 0);
      gr.addColorStop(0, 'rgba(255,200,255,1)');
      gr.addColorStop(1, 'rgba(255,200,255,0)');
      x.fillStyle = gr;
      x.fillRect(0, 0, 64, 1);
    });
    ctx.save();
    ctx.globalCompositeOperation = 'lighter';
    ctx.globalAlpha = Math.min(1, a);
    for (const s of this.streaks) {
      const len = s.l * W * (0.5 + g.sf);
      const x = W - ((((g.t * s.v * 1.8 + s.o) % 1.3) * (W + len * 2)) | 0) + len;
      ctx.drawImage(img, x, s.y * H, len, 1.5);
    }
    ctx.restore();
  }

  private drawBackground(ctx: CanvasRenderingContext2D): void {
    const { g } = this;
    const { W, H, t } = g;
    const yRef = g.camY + g.viewH * 0.6 - 400;
    const hz = clamp(H * 0.62 - yRef * g.scale * 0.08, H * 0.4, H * 0.8);
    const sky = ctx.createLinearGradient(0, 0, 0, hz);
    sky.addColorStop(0, '#05000c');
    sky.addColorStop(0.7, '#14002a');
    sky.addColorStop(1, '#2a0040');
    ctx.fillStyle = sky;
    ctx.fillRect(0, 0, W, hz);
    ctx.fillStyle = '#07000f';
    ctx.fillRect(0, hz, W, H - hz);

    const cam = this.scroll;
    for (const s of this.stars) {
      const x = (((s.x * W - cam * 0.015 * s.z) % W) + W) % W;
      const a = 0.35 + 0.35 * Math.sin(t * 1.5 + s.p);
      ctx.fillStyle = `rgba(255,220,255,${a * s.z})`;
      ctx.fillRect(x, s.y * H, s.z * 2, s.z * 2);
    }

    // Synthwave sun, striped in the current theme, pulsing with the beat.
    const beat = g.sound.beat();
    const lvl = Math.min(1, g.sound.level);
    const r0 = Math.min(W, H) * 0.24;
    const r = r0 * (1 + 0.015 * beat * lvl);
    const cx = W * 0.68;
    const cy = hz - r * 0.3;
    ctx.save();
    ctx.beginPath();
    ctx.rect(0, 0, W, hz);
    ctx.clip();
    if (g.themeFade < 1) this.drawSun(ctx, cx, cy, r0, r, g.prevTheme, 1 - g.themeFade);
    this.drawSun(ctx, cx, cy, r0, r, g.themeIdx, g.themeFade);
    ctx.restore();

    // Two ranges of hills, the far one slower.
    for (const [par, base, amp, col, fill] of [
      [0.04, 0.05, 0.11, 'rgba(160,40,200,0.45)', '#0b0018'],
      [0.09, 0.02, 0.07, 'rgba(255,60,240,0.7)', '#090014'],
    ] as const) {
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

    // The grid floor.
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

  /** The sun of theme `fi`, drawn once at radius r0 and scaled to r. */
  private drawSun(ctx: CanvasRenderingContext2D, cx: number, cy: number, r0: number, r: number, fi: number, alpha: number): void {
    const colors = THEMES[fi].sun;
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
      const gr = x.createRadialGradient(h / 2, h / 2, r0 * 0.8, h / 2, h / 2, r0 * 1.6);
      gr.addColorStop(0, rgba(mid, 0.6));
      gr.addColorStop(1, rgba(mid, 0));
      x.fillStyle = gr;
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

  // --- the world

  private drawWorld(now: number): void {
    const { ctx, g } = this;
    const { world, t } = g;
    const left = g.camX - 60;
    const right = g.camX + g.viewW + 60;
    const top = g.camY - 40;
    const bottom = g.camY + g.viewH + 40;

    this.drawTunnelShade(left, right);
    // The others run in the background: behind the track's edge, as if on a lane further back.
    this.drawRivals(now);
    for (const pc of world.pieces) {
      if (pc.x0 > right + 400 || pc.x1 < left - 400) continue;
      this.drawPiece(pc, left, right, bottom);
    }
    for (const r of world.roofs) {
      if (r.slab || r.x0 > right || r.x1 < left) continue;
      this.drawRoof(r, left, right, top);
    }

    for (const w of world.walls) {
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

    for (const o of world.pylons) {
      if (o.x > right || o.x + o.w < left) continue;
      this.drawPylon(o, top, bottom);
    }
    for (const z of world.powers) {
      if (z.taken || z.x0 > right + 60 || z.x0 < left - 60) continue;
      this.drawPower(z, top);
    }

    for (const c of world.crystals) {
      if (c.x > right || c.x < left) continue;
      const col = g.pieceColor(c.i);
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

    const p = g.player;
    if (g.state !== 'dead') {
      const look = { speed: g.sf, t, tint: '#5bcefa', dead: false };
      for (const gh of p.ghosts) drawFox(ctx, gh.x, gh.y, gh.rot, p, { ...look, alpha: (gh.life / 0.2) * 0.35, stretch: 1.2 });
      drawFox(ctx, p.x, p.y, p.rot, p, { ...look, alpha: 1, stretch: p.dashing ? 1.2 : 1 });
      if (p.dashing) this.drawDashShield();
      if (g.state === 'play') this.drawDashMeter();
    }

    ctx.save();
    ctx.globalCompositeOperation = 'lighter';
    for (const q of g.fx.particles) {
      ctx.globalAlpha = Math.max(0, q.life / q.max);
      ctx.fillStyle = q.color;
      ctx.fillRect(q.x - q.size / 2, q.y - q.size / 2, q.size, q.size);
    }
    ctx.restore();
  }

  /** The other players' foxes, where they are on this same track. */
  private drawRivals(now: number): void {
    const { ctx, g } = this;
    this.marks.length = 0;
    const online = g.online;
    // On the title screen, the track under us is not the run's.
    const running = g.state === 'play' || g.state === 'dead' || g.state === 'paused';
    if (!online || !running || !g.world.started) return;
    const myRun = g.world.run(g.player.x);
    for (const r of online.rivals.values()) {
      if (r.state === 'ready') continue;
      const v = online.view(r, now);
      if (!v) continue;
      const x = v.x + g.world.startX;
      const onScreen = x > g.camX - 80 && x < g.camX + g.viewW + 80 && v.y > g.camY - 120 && v.y < g.camY + g.viewH + 120;
      if (onScreen) {
        const dead = r.state === 'dead';
        drawFox(ctx, x, v.y, v.rot, v.pose, {
          alpha: dead ? RIVAL_ALPHA * 0.4 : RIVAL_ALPHA,
          stretch: v.dashing ? 1.2 : 1,
          speed: 0.5,
          t: g.t + r.id,
          tint: r.color,
          dead,
        });
      }
      this.marks.push({
        rival: r,
        x: (x - g.camX) * g.scale,
        y: (v.y - 70 - g.camY) * g.scale,
        ahead: (v.x - myRun) / METRE,
        onScreen,
      });
    }
  }

  /** Shade the inside of tunnels. */
  private drawTunnelShade(left: number, right: number): void {
    const { ctx } = this;
    for (const r of this.g.world.roofs) {
      if (!r.under || r.x0 > right || r.x1 < left) continue;
      const { xs, ys } = r;
      if (r.fade) {
        const gr = ctx.createLinearGradient(r.x0, 0, r.x1, 0);
        const w = r.x1 - r.x0;
        gr.addColorStop(0, 'rgba(5,0,12,0)');
        gr.addColorStop((r.fade[0] - r.x0) / w, 'rgba(5,0,12,0.5)');
        gr.addColorStop((r.fade[1] - r.x0) / w, 'rgba(5,0,12,0.5)');
        gr.addColorStop(1, 'rgba(5,0,12,0)');
        ctx.fillStyle = gr;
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
  }

  private drawPiece(pc: Piece, left: number, right: number, bottom: number): void {
    const { ctx } = this;
    const { t } = this.g;
    const F = pc.floor;
    const xs = pc.xs;
    const ys = pc.ys;
    const T = pc.thick;
    // Visible floor range.
    const a = pc.floorIdx(left);
    const b = Math.min(F.length - 1, pc.floorIdx(right) + 1);

    const path = (): void => {
      ctx.beginPath();
      ctx.moveTo(xs[F[a]], ys[F[a]]);
      for (let k = a + 1; k <= b; k++) ctx.lineTo(xs[F[k]], ys[F[k]]);
    };

    // Body of the ground: down out of sight, or a slab's thickness.
    const gr = ctx.createLinearGradient(0, pc.minY, 0, T ? pc.maxY + T : pc.maxY + 600);
    gr.addColorStop(0, 'rgba(40,0,70,0.96)');
    gr.addColorStop(0.3, 'rgba(16,0,34,0.94)');
    gr.addColorStop(1, T ? 'rgba(16,0,34,0.94)' : 'rgba(5,0,12,0.75)');
    path();
    if (T) for (let k = b; k >= a; k--) ctx.lineTo(xs[F[k]], ys[F[k]] + T);
    else {
      ctx.lineTo(xs[F[b]], bottom);
      ctx.lineTo(xs[F[a]], bottom);
    }
    ctx.closePath();
    ctx.fillStyle = gr;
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
      const dots: number[] = [];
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

  private drawLoop(pc: Piece, i0: number, i1: number): void {
    const { ctx } = this;
    const { t } = this.g;
    const { xs, ys, as } = pc;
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
      const a = (k / 12) * TAU + t * 0.4;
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
      const i = i0 + Math.floor(((k / 16 + t * 0.25) % 1) * n);
      ctx.save();
      ctx.translate(xs[i] - Math.sin(as[i]) * 11, ys[i] + Math.cos(as[i]) * 11);
      ctx.rotate(as[i]);
      ctx.fillRect(-4, -2, 8, 4);
      ctx.restore();
    }
  }

  /** A cave's roof: rock from the line up out of sight. */
  private drawRoof(r: Roof, left: number, right: number, top: number): void {
    const { ctx } = this;
    const { xs, ys } = r;
    const a = r.idx(left);
    const b = Math.min(xs.length - 1, r.idx(right) + 1);
    let low = -Infinity;
    for (let k = a; k <= b; k++) low = Math.max(low, ys[k]);
    const gr = ctx.createLinearGradient(0, low - 500, 0, low);
    gr.addColorStop(0, 'rgba(5,0,12,0.9)');
    gr.addColorStop(0.7, 'rgba(16,0,34,0.95)');
    gr.addColorStop(1, 'rgba(40,0,70,0.97)');
    ctx.beginPath();
    ctx.moveTo(xs[a], top);
    for (let k = a; k <= b; k++) ctx.lineTo(xs[k], ys[k]);
    ctx.lineTo(xs[b], top);
    ctx.closePath();
    ctx.fillStyle = gr;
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

  /** A firewall pylon, cut to what is on screen. `end` says which end faces the gap. */
  private drawPylon(o: Pylon, top: number, bottom: number): void {
    const { ctx } = this;
    const { t } = this.g;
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

  /** A power-up: a beam of light from the ground up, with its icon floating in it. */
  private drawPower(z: Power, top: number): void {
    const { ctx } = this;
    const { t } = this.g;
    const col = z.kind === 'wings' ? '#5bcefa' : '#ffa64d';
    const beamTop = Math.max(top, z.y0 - 900);
    const gr = ctx.createLinearGradient(0, z.y0, 0, beamTop);
    gr.addColorStop(0, rgba(col, 0.45));
    gr.addColorStop(1, rgba(col, 0));
    ctx.fillStyle = gr;
    ctx.fillRect(z.x0 - 22, beamTop, 44, z.y0 - beamTop);
    ctx.fillStyle = rgba(col, 0.9);
    ctx.fillRect(z.x0 - 1.5, beamTop, 3, z.y0 - beamTop);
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
      drawWing(ctx, 0.3 + 0.25 * Math.sin(t * 7), '#ffffff', '#5bcefa');
      ctx.scale(-1, 1);
      ctx.translate(16, 0);
      drawWing(ctx, 0.3 + 0.25 * Math.sin(t * 7), '#ffffff', '#5bcefa');
    } else {
      drawCurl(ctx, 17, t * 4);
    }
    ctx.restore();
  }

  /**
   * While a dash can break firewalls, a red-hot shield in front of the fox,
   * fading as that window closes.
   */
  private drawDashShield(): void {
    const { ctx } = this;
    const p = this.g.player;
    const k = clamp(p.dashT / DASH_T, 0, 1);
    ctx.save();
    ctx.translate(p.x, p.y);
    ctx.rotate(p.rot);
    ctx.translate(26, -26);
    ctx.globalCompositeOperation = 'lighter';
    ctx.lineCap = 'round';
    const flicker = 0.85 + 0.15 * Math.sin(this.g.t * 60);
    for (const [r, width, color, a] of [
      [48, 14, '#ff2a6d', 0.35],
      [48, 4, '#ffb000', 0.9],
      [42, 2, '#ffffff', 0.7],
    ] as const) {
      ctx.globalAlpha = a * k * flicker;
      ctx.strokeStyle = color;
      ctx.lineWidth = width;
      ctx.beginPath();
      // The arc shrinks from the sides as the window closes.
      ctx.arc(0, 0, r, -0.35 - 0.75 * k, 0.35 + 0.75 * k);
      ctx.stroke();
    }
    ctx.restore();
  }

  /**
   * A bar over the fox for the dash, in two phases. The hit: red-hot, full,
   * and draining for as long as the dash breaks firewalls. The recharge: blue,
   * filling until the dash is back, when it flashes white and fades away.
   * After an air dash it stays, dim, until landing.
   * With a power-up it shows how much of it is left; as a ball it turns red
   * when the momentum runs low.
   */
  private drawDashMeter(): void {
    const { ctx } = this;
    const p = this.g.player;
    const w = 46;
    const x = p.x - w / 2;
    if (p.mode && p.zone) {
      const z = p.zone;
      const y = p.y - (p.mode === 'ball' ? 66 : 84);
      const fill = clamp((z.x1 - p.x) / (z.x1 - z.x0), 0, 1);
      const low = p.mode === 'ball' && p.ground && p.v < 380;
      ctx.save();
      ctx.fillStyle = 'rgba(5,0,12,0.7)';
      ctx.fillRect(x - 2, y - 2, w + 4, 10);
      ctx.fillStyle = low ? (Math.sin(this.g.t * 30) > 0 ? '#ff2a6d' : '#ffb000') : p.mode === 'wings' ? '#bff0ff' : '#ffa64d';
      ctx.fillRect(x, y, w * fill, 6);
      ctx.strokeStyle = low ? '#ff2a6d' : 'rgba(255,255,255,0.7)';
      ctx.lineWidth = 1.5;
      ctx.strokeRect(x - 2, y - 2, w + 4, 10);
      ctx.restore();
      return;
    }
    const h = 6;
    const y = p.y - 84;
    ctx.save();
    if (p.dashing) {
      // The hit: wider and taller, in the firewalls' colours, draining.
      const hw = w + 12;
      const hx = p.x - hw / 2;
      const hy = y - 2;
      const fill = clamp(p.dashT / DASH_T, 0, 1);
      ctx.fillStyle = 'rgba(5,0,12,0.75)';
      ctx.fillRect(hx - 2, hy - 2, hw + 4, h + 8);
      const gr = ctx.createLinearGradient(hx, 0, hx + hw, 0);
      gr.addColorStop(0, '#ff2a6d');
      gr.addColorStop(1, '#ffb000');
      ctx.fillStyle = gr;
      ctx.fillRect(hx, hy, hw * fill, h + 4);
      ctx.strokeStyle = '#ffb000';
      ctx.lineWidth = 2;
      ctx.strokeRect(hx - 2, hy - 2, hw + 4, h + 8);
      ctx.restore();
      return;
    }
    const locked = !p.dashReady && p.dashCd <= 0;
    const charging = p.dashCd > 0;
    const flash = p.dashFlash;
    if (!charging && !locked && flash <= 0) {
      ctx.restore();
      return;
    }
    // The recharge: the cooldown runs from the start of the dash, so it fills
    // over what is left of it once the hit is over.
    const fill = charging ? clamp(1 - p.dashCd / (DASH_CD - DASH_T), 0, 1) : 1;
    ctx.globalAlpha = charging || locked ? 1 : flash / 0.45;
    ctx.fillStyle = 'rgba(5,0,12,0.7)';
    ctx.fillRect(x - 2, y - 2, w + 4, h + 4);
    if (locked) {
      ctx.fillStyle = 'rgba(160,40,200,0.35)';
      ctx.fillRect(x, y, w, h);
    } else {
      ctx.fillStyle = flash > 0 ? '#ffffff' : 'rgba(91,206,250,0.75)';
      ctx.fillRect(x, y, w * fill, h);
    }
    ctx.strokeStyle = locked ? 'rgba(255,92,244,0.5)' : flash > 0 ? 'rgba(255,255,255,0.9)' : 'rgba(91,206,250,0.6)';
    ctx.lineWidth = 1.5;
    ctx.strokeRect(x - 2, y - 2, w + 4, h + 4);
    ctx.restore();
  }

  /** The rainbow trail streaming from the fox's tail. */
  private drawTrail(): void {
    const { ctx, g } = this;
    const trail = g.player.trail;
    const n = trail.length;
    if (n < 4 || g.state === 'dead') return;
    const colors = g.theme.sun;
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
    const edge = (j: number, k: number, out: number): [number, number] => {
      const age = (n - 1 - k) / (n - 1);
      // Narrow at the front too, to fit under the body.
      const front = Math.min(1, 0.3 + (n - 1 - k) * 0.2);
      const w = thick * (1 + age * 0.6) * Math.min(1, (1 - age) * 3) * front;
      const o = (j / m - 0.5) * w + Math.sin(k * 0.45 - g.t * 14) * 4 * age + out;
      return [cx[k] + nx[k] * o, cy[k] + ny[k] * o];
    };
    // Draw a curve through the points with quadratic midpoints, so it has no corners.
    const curve = (pts: [number, number][], start: boolean): void => {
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
    const ty = cy[0];
    if (Math.hypot(tx - hx, ty - hy) < 1) tx = hx - 1;
    const lower: [number, number][] = [];
    const upper: [number, number][] = [];
    for (let i = 0; i < m; i++) {
      lower.length = upper.length = 0;
      for (let k = n - 1; k >= 0; k--) {
        // Stripes overlap the next by a hair, which it then covers: no seams.
        lower.push(edge(i, k, 0));
        upper.push(edge(i + 1, k, i < m - 1 ? 0.6 : 0));
      }
      upper.reverse();
      const gr = ctx.createLinearGradient(hx, hy, tx, ty);
      gr.addColorStop(0, rgba(colors[i], 0.95));
      gr.addColorStop(0.55, rgba(colors[i], 0.6));
      gr.addColorStop(1, rgba(colors[i], 0));
      ctx.beginPath();
      curve(lower, true);
      curve(upper, false);
      ctx.closePath();
      ctx.fillStyle = gr;
      ctx.fill();
    }
  }
}
