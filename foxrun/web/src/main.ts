/*
 * fox.run: a fast little endless runner hiding in the rainbow.
 * Double-click the rainbow to play (or long-press it on a touch screen).
 * Everything (art, track, music) is generated here.
 * A link to #fox.run/<room> opens it straight into an online room.
 */

import { Game } from './game';
import { normSeed } from './util';

let game: Game | null = null;

function open(room?: string): void {
  if (!game) game = new Game({ room, onClose: () => (game = null) });
}

/** The room in a #fox.run/<room> link, if this is one. */
const roomInHash = (): string | undefined => {
  const m = /^#fox\.run\/([A-Za-z0-9]{1,16})$/.exec(location.hash);
  return m ? normSeed(m[1]) : undefined;
};

// --- the trigger

/**
 * The rainbow sits behind the page (z-index -1), so clicks land on whatever
 * covers it. Hit-test the quarter ring by geometry instead.
 */
function onRainbow(x: number, y: number): boolean {
  const outer = document.getElementById('pride-b1');
  const cut = document.getElementById('pride-cutout');
  if (!outer || !cut) return false;
  const o = outer.getBoundingClientRect();
  const r = Math.hypot(o.right - x, o.bottom - y);
  return x <= o.right && y <= o.bottom && r <= o.width && r >= cut.getBoundingClientRect().width;
}

const interactive = (el: EventTarget | null): boolean => el instanceof Element && !!el.closest('a, label, input, button, img');

const trigger = (): void => {
  window.getSelection()?.removeAllRanges();
  open();
};

// Keep the double-click from selecting text on its way to opening the game.
document.addEventListener('mousedown', (e) => {
  if (e.detail > 1 && !interactive(e.target) && onRainbow(e.clientX, e.clientY)) e.preventDefault();
});
document.addEventListener('dblclick', (e) => {
  if (game || interactive(e.target) || !onRainbow(e.clientX, e.clientY)) return;
  trigger();
});

// On touch screens a double tap zooms, so a long press on the ring opens it.
let hold: { x: number; y: number; timer: number } | null = null;
const cancelHold = (): void => {
  if (hold) clearTimeout(hold.timer);
  hold = null;
};
document.addEventListener('pointerdown', (e) => {
  cancelHold();
  if (e.pointerType === 'mouse' || !e.isPrimary || game || interactive(e.target) || !onRainbow(e.clientX, e.clientY)) return;
  hold = {
    x: e.clientX,
    y: e.clientY,
    timer: window.setTimeout(() => {
      hold = null;
      navigator.vibrate?.(15);
      trigger();
    }, 500),
  };
});
document.addEventListener('pointermove', (e) => {
  if (hold && Math.hypot(e.clientX - hold.x, e.clientY - hold.y) > 12) cancelHold();
});
document.addEventListener('pointerup', cancelHold);
document.addEventListener('pointercancel', cancelHold);
// No long-press menu or text selection on the ring.
for (const type of ['contextmenu', 'selectstart']) {
  document.addEventListener(type, (e) => {
    if (hold || (game && type === 'contextmenu')) e.preventDefault();
  });
}

// A shared room link opens the game in that room.
const linked = roomInHash();
if (linked) open(linked);
window.addEventListener('hashchange', () => {
  const room = roomInHash();
  if (room && !game) open(room);
});
