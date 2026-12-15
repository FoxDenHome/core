// Things that only look good: particles, screen shake, flashes, toasts.

export interface Particle {
  x: number;
  y: number;
  vx: number;
  vy: number;
  life: number;
  max: number;
  color: string;
  size: number;
  /** Gravity on it. */
  g: number;
}

export interface Toast {
  text: string;
  t: number;
}

export const TOAST_T = 2.2;

export class Effects {
  particles: Particle[] = [];
  toasts: Toast[] = [];
  shake = 0;
  flash = 0;

  particle(x: number, y: number, vx: number, vy: number, life: number, color: string, size: number, g = 0): void {
    if (this.particles.length > 700) return;
    this.particles.push({ x, y, vx, vy, life, max: life, color, size, g });
  }

  /** A burst of `n` particles flying out from (x, y) every which way. */
  burst(x: number, y: number, n: number, speed: [number, number], life: number, color: (i: number) => string, size: number, g = 0): void {
    for (let i = 0; i < n; i++) {
      const a = Math.random() * Math.PI * 2;
      const s = speed[0] + Math.random() * (speed[1] - speed[0]);
      this.particle(x, y, Math.cos(a) * s, Math.sin(a) * s, life, color(i), size, g);
    }
  }

  /** Show `text` for a moment (replacing what was shown). */
  toast(text: string): void {
    this.toasts = [{ text, t: 0 }];
  }

  shakeAtLeast(v: number): void {
    this.shake = Math.max(this.shake, v);
  }

  /** Time passing, even when paused (toasts). */
  tick(dt: number): void {
    for (const ts of this.toasts) ts.t += dt;
    this.toasts = this.toasts.filter((ts) => ts.t < TOAST_T);
  }

  update(dt: number): void {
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

  clear(): void {
    this.particles = [];
    this.toasts = [];
    this.shake = 0;
    this.flash = 0;
  }
}
