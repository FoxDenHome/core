// The HUD, in screen space over the world: score, the title and game-over
// screens, and, online, the room: who is in it, and where they are.

import { THEME_EVERY, METRE, bpmFor } from './config';
import { TOAST_T } from './effects';
import type { Game } from './game';
import type { Renderer } from './render';
import { clamp } from './util';

const DIM = 'rgba(255,214,255,0.8)';

export function drawHud(r: Renderer, g: Game): void {
  const { ctx } = r;
  const { W, H } = g;
  const u = clamp(Math.min(W / 900, H / 600), 0.6, 1.4);
  ctx.save();

  // Close and mute, top right.
  ctx.strokeStyle = 'rgba(255,200,255,0.75)';
  ctx.lineWidth = 2;
  ctx.beginPath();
  ctx.moveTo(W - 38, 18);
  ctx.lineTo(W - 18, 38);
  ctx.moveTo(W - 18, 18);
  ctx.lineTo(W - 38, 38);
  ctx.stroke();
  r.text(g.sound.muted ? '♪̸' : '♪', W - 84, 29, 22, { color: g.sound.muted ? 'rgba(255,200,255,0.35)' : 'rgba(255,200,255,0.75)' });

  if (g.state !== 'ready') drawRunInfo(r, g, u);
  if (g.online) {
    drawRivalMarks(r, g, u);
    drawRoster(r, g);
  }

  const cx = W / 2;
  if (g.state === 'ready') drawTitle(r, g, u);
  else if (g.state === 'dead') drawGameOver(r, g, u);
  else if (g.state === 'paused') {
    ctx.fillStyle = 'rgba(5,0,12,0.5)';
    ctx.fillRect(0, 0, W, H);
    r.panel(cx, H * 0.4 - 50 * u, 360 * u, H * 0.4 + 72 * u);
    r.text('paused', cx, H * 0.4, 46 * u);
    r.text('jump or p to resume', cx, H * 0.4 + 44 * u, 16 * u, { weight: 'normal' });
  }

  for (const ts of g.fx.toasts) {
    ctx.globalAlpha = Math.min(1, ts.t * 5, (TOAST_T - ts.t) * 2);
    const y = H * 0.8 - ts.t * 14;
    r.panel(cx, y - 24 * u, r.measure(ts.text, 20 * u) + 56 * u, y + 24 * u);
    r.text(ts.text, cx, y, 20 * u, { flag: [-120 * u, 120 * u] });
  }
  ctx.restore();
}

/** Score, distance, speed; the stage, theme and seed. */
function drawRunInfo(r: Renderer, g: Game, u: number): void {
  const { W } = g;
  r.text(g.score.toLocaleString('en-US'), 24, 34 * u, 30 * u, { align: 'left' });
  const m = Math.max(0, Math.floor(g.world.run(g.player.x) / METRE));
  r.text(`${m} m  ·  ◆ ${g.got}  ·  ${Math.round(g.speed / 10)} Mb/s`, 24, 68 * u, 15 * u, { align: 'left', weight: 'normal', color: DIM });
  let y = 94 * u;
  if (g.combo > 1 && g.t - g.lastPick < 0.9) {
    const mult = g.comboMult;
    r.text(`combo ${g.combo}${mult > 1 ? `  ×${mult}` : ''}`, 24, y, 15 * u, { align: 'left', weight: 'normal', flag: [0, 160 * u] });
    y += 24 * u;
  }
  if (g.catchup > 0.02 && g.state === 'play') {
    // Rounded so the cached glowing text changes rarely.
    const pct = Math.round(g.catchup * 10) * 10;
    const behind = Math.round(g.behind / METRE / 10) * 10;
    withAlpha(r, 0.6 + 0.4 * g.catchup, () =>
      r.text(`»» slipstream ${pct}%  ·  ${behind} m behind`, 24, y, 15 * u, { align: 'left', weight: 'normal', color: '#7fe0ff', glow: '#2851a9' }),
    );
  }
  const plain = { align: 'right', weight: 'normal', glow: 'transparent' } as const;
  r.text(`stage ${g.stage} · ${g.sound.bpm || bpmFor(g.cruise)} bpm`, W - 126, 29, 13, { ...plain, color: 'rgba(255,214,255,0.6)' });
  const theme = `♥ ${g.theme.name}`;
  // Fades in when it changes, painted in its own colours.
  withAlpha(r, 0.45 + 0.55 * g.themeFade, () =>
    r.text(theme, W - 126, 47, 13, { align: 'right', weight: 'normal', glow: 'rgba(5,0,12,0.8)', flag: [-r.measure(theme, 13, 'normal'), 0] }),
  );
  r.text(g.online ? `room ${g.online.room}` : `seed ${g.seed}`, W - 126, 65, 13, { ...plain, color: 'rgba(255,214,255,0.45)' });
}

function withAlpha(r: Renderer, a: number, draw: () => void): void {
  const prev = r.ctx.globalAlpha;
  r.ctx.globalAlpha = prev * a;
  draw();
  r.ctx.globalAlpha = prev;
}

/** Who is in the room, furthest first, under the stage, theme and seed. */
function drawRoster(r: Renderer, g: Game): void {
  const online = g.online;
  if (!online) return;
  const { W } = g;
  const now = performance.now();
  const status = online.link === 'online' ? '' : online.link === 'connecting' ? '  · connecting…' : '  · offline, retrying';
  const plain = { align: 'right', weight: 'normal', glow: 'transparent' } as const;
  let y = g.state === 'ready' ? 29 : 89;
  if (g.state === 'ready' || status) {
    r.text(`room ${online.room}${status}`, W - 126, y, 13, { ...plain, color: 'rgba(255,214,255,0.6)' });
    y += 18;
  }
  const rows = [
    { name: g.name, color: online.color, state: g.state === 'paused' ? 'play' : g.state, run: g.state === 'ready' ? -1 : g.world.run(g.player.x), me: true },
    ...[...online.rivals.values()]
      .filter((rv) => rv.name)
      .map((rv) => ({ name: rv.name, color: rv.color, state: rv.state, run: rv.state === 'ready' ? -1 : online.runOf(rv, now), me: false })),
  ].sort((a, b) => b.run - a.run);
  for (const row of rows) {
    const where = row.state === 'ready' ? 'waiting' : `${row.state === 'dead' ? '✕ ' : ''}${Math.max(0, Math.floor(row.run / METRE))} m`;
    r.text(`${row.me ? '▸ ' : ''}${row.name}  ${where}`, W - 126, y, 13, { ...plain, color: row.state === 'dead' ? 'rgba(255,214,255,0.4)' : row.color });
    y += 17;
  }
}

/** Names over the others' foxes, and arrows at the edge for those off screen. */
function drawRivalMarks(r: Renderer, g: Game, u: number): void {
  const { ctx } = r;
  const { W, H } = g;
  if (g.state === 'ready') return;
  const plain = { weight: 'normal', glow: 'transparent' } as const;
  let edgeL = 0;
  let edgeR = 0;
  for (const m of r.marks) {
    const rv = m.rival;
    const dead = rv.state === 'dead';
    if (m.onScreen) {
      withAlpha(r, dead ? 0.4 : 0.85, () => r.text(dead ? `✕ ${rv.name}` : rv.name, m.x, m.y, 12 * u, { ...plain, color: rv.color }));
      continue;
    }
    if (dead) continue;
    // Off screen: an arrow at the side they are off to, at their height.
    const right = m.ahead > 0;
    const k = right ? edgeR++ : edgeL++;
    const y = clamp(m.y, 90 * u + k * 22, H - 60 - k * 22);
    const x = right ? W - 16 : 16;
    const label = right ? `${rv.name} +${Math.round(m.ahead)} m ▶` : `◀ ${rv.name} ${Math.round(m.ahead)} m`;
    ctx.fillStyle = 'rgba(5,0,12,0.55)';
    ctx.font = `normal ${12 * u}px monospace`;
    const w = ctx.measureText(label).width + 12;
    ctx.fillRect(right ? x - w + 6 : x - 6, y - 10 * u, w, 20 * u);
    r.text(label, x, y, 12 * u, { ...plain, color: rv.color, align: right ? 'right' : 'left' });
  }
}

function drawTitle(r: Renderer, g: Game, u: number): void {
  const { ctx } = r;
  const { W, H } = g;
  const cx = W / 2;
  const top = H * 0.2;
  const a = Math.min(1, g.stateT * 1.5);
  ctx.globalAlpha = a;
  const hint = [
    'space / click / tap — jump (again in mid-air)',
    'shift / x / right-click / tap right side — dash: speed burst, smashes firewalls',
    'hit the boost pads, ride the loops, fly off the ramps',
    'at a fork, jump for the high road or run the tunnel below',
    'wings: flap through the pylons  ·  ball: no running, only momentum',
    `every ${THEME_EVERY} crystals the flag changes ♥`,
    g.online ? 'm — music    esc — back to the site    (no pausing online: the others run on)' : 'm — music    p — pause    esc — back to the site',
  ];
  const menu = titleMenu(g);
  const wide = Math.max(...hint.map((h) => r.measure(h, 14 * u, 'normal')), r.buttonsWidth(menu, 14 * u), 320 * u);
  r.panel(cx, top - 54 * u, wide + 64 * u, top + (g.prompt ? 326 : 376) * u);
  r.text('fox.run', cx, top, 64 * u, { flag: [-150 * u, 150 * u], glow: '#ff3cf0' });
  r.text('full speed through the wires', cx, top + 48 * u, 16 * u, { weight: 'normal' });
  hint.forEach((h, i) => r.text(h, cx, top + (92 + i * 24) * u, 14 * u, { weight: 'normal', color: DIM, glow: 'transparent' }));
  ctx.globalAlpha = a * (0.6 + 0.4 * Math.sin(g.t * 4));
  r.text(g.online ? `jump to run room ${g.online.room}` : 'jump to start', cx, top + 278 * u, 20 * u);
  if (g.best > 0) {
    ctx.globalAlpha = a * 0.7;
    r.text(`best ${g.best.toLocaleString('en-US')}`, cx, top + 308 * u, 14 * u, { weight: 'normal' });
  }
  ctx.globalAlpha = a;
  if (!g.prompt) {
    const y = top + 346 * u;
    r.buttons(menu, cx, y, 14 * u, g.pressedButton);
    if (g.online) {
      r.text('everyone in the room runs the same track · fall behind and the slipstream pulls you back', cx, y + 34 * u, 12 * u, {
        weight: 'normal',
        color: 'rgba(255,214,255,0.6)',
        glow: 'transparent',
      });
    }
  }
  ctx.globalAlpha = 1;
}

function titleMenu(g: Game): [string, string][] {
  return g.online
    ? [
        ['c', `⧉ copy link (c)`],
        ['n', `name: ${g.name} ✎ (n)`],
        ['o', `✕ leave room (o)`],
      ]
    : [
        ['s', `seed: ${g.pinned ?? 'random'} ✎ (s)`],
        ['o', `⇄ run with friends (o)`],
      ];
}

/** The game-over buttons, in rows. */
function gameOverMenu(g: Game): [string, string][][] {
  return g.online
    ? [
        [
          ['r', `↻ run again (r)`],
          ['c', '⧉ copy link (c)'],
          ['o', '✕ leave room (o)'],
        ],
      ]
    : [
        [
          ['r', `↻ restart same seed ${g.seed} (r)`],
          ['a', '⚄ restart new random seed (a)'],
        ],
        [
          ['s', '✎ set seed (s)'],
          ['o', '⇄ run with friends (o)'],
        ],
      ];
}

function drawGameOver(r: Renderer, g: Game, u: number): void {
  const { ctx } = r;
  const { W, H } = g;
  const cx = W / 2;
  const top = H * 0.32;
  const a = Math.min(1, g.stateT * 2);
  ctx.globalAlpha = a;
  ctx.fillStyle = 'rgba(5,0,12,0.45)';
  ctx.fillRect(0, 0, W, H);
  const rows = gameOverMenu(g);
  const again = g.online ? 'jump to run again and catch the pack' : g.pinned ? `jump to run ${g.pinned} again` : 'jump for a new random seed';
  const hint = `${again}  ·  esc to leave`;
  const hintY = top + (200 + rows.length * 44 + 2) * u;
  const wide = Math.max(r.measure(hint, 16 * u, 'normal'), r.measure(g.why, 16 * u, 'normal'), ...rows.map((row) => r.buttonsWidth(row, 14 * u)));
  r.panel(cx, top - 40 * u, wide + 64 * u, hintY + 24 * u);
  r.text('connection lost', cx, top, 46 * u, { color: '#ff7ab0', glow: '#ff2a6d' });
  r.text(g.why, cx, top + 40 * u, 16 * u, { weight: 'normal', color: DIM, glow: 'transparent' });
  r.text(g.score.toLocaleString('en-US'), cx, top + 96 * u, 40 * u, { flag: [-100 * u, 100 * u] });
  r.text(g.newBest ? '★ new best ★' : `best ${g.best.toLocaleString('en-US')}`, cx, top + 136 * u, 16 * u, { weight: 'normal' });
  r.text(g.online ? `room ${g.seed}` : `seed ${g.seed}`, cx, top + 162 * u, 14 * u, { weight: 'normal', color: DIM, glow: 'transparent' });
  // Shown with the rest, though they only answer after a moment (Game.button,
  // Game.pressJump), so a jump mashed at the crash doesn't restart at once.
  if (!g.prompt) rows.forEach((row, i) => r.buttons(row, cx, top + (200 + i * 44) * u, 14 * u, g.pressedButton));
  ctx.globalAlpha = a * (0.6 + 0.4 * Math.sin(g.t * 4));
  r.text(hint, cx, hintY, 16 * u, { weight: 'normal' });
  ctx.globalAlpha = 1;
}
