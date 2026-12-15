// Keyboard, mouse and touch, turned into what the game does.

import type { Game } from './game';

const JUMP_KEYS = new Set([' ', 'ArrowUp', 'w', 'z', 'k']);
const DASH_KEYS = new Set(['Shift', 'x', 'ArrowRight', 'd', 'j']);

/** The close and mute buttons in the top-right corner, in CSS pixels. */
const CORNER = 56;

export class Input {
  private readonly onKeyDown = (e: KeyboardEvent): void => this.keyDown(e);
  private readonly onKeyUp = (e: KeyboardEvent): void => this.keyUp(e);
  private readonly onPointerDown = (e: PointerEvent): void => this.pointerDown(e);
  private readonly onPointerUp = (e: PointerEvent): void => this.pointerUp(e);
  private readonly onContext = (e: Event): void => e.preventDefault();
  /** The HUD button a press started on: buttons act on release. */
  private buttonDown: string | null = null;

  constructor(
    private readonly game: Game,
    private readonly canvas: HTMLCanvasElement,
  ) {
    window.addEventListener('keydown', this.onKeyDown, true);
    window.addEventListener('keyup', this.onKeyUp, true);
    canvas.addEventListener('pointerdown', this.onPointerDown);
    canvas.addEventListener('pointerup', this.onPointerUp);
    canvas.addEventListener('pointercancel', this.onPointerUp);
    canvas.addEventListener('contextmenu', this.onContext);
  }

  /** The button being pressed, to light it up. */
  get pressed(): string | null {
    return this.buttonDown;
  }

  close(): void {
    window.removeEventListener('keydown', this.onKeyDown, true);
    window.removeEventListener('keyup', this.onKeyUp, true);
    const c = this.canvas;
    c.removeEventListener('pointerdown', this.onPointerDown);
    c.removeEventListener('pointerup', this.onPointerUp);
    c.removeEventListener('pointercancel', this.onPointerUp);
    c.removeEventListener('contextmenu', this.onContext);
  }

  private keyDown(e: KeyboardEvent): void {
    const g = this.game;
    if (g.prompt) return g.prompt.key(e);
    if (e.ctrlKey || e.metaKey || e.altKey) return;
    const k = e.key.length === 1 ? e.key.toLowerCase() : e.key;
    const menu = g.state === 'ready' || g.state === 'dead';
    let handled = true;
    if (k === 'Escape') g.close();
    else if (JUMP_KEYS.has(k)) {
      if (!e.repeat) g.pressJump();
    } else if (DASH_KEYS.has(k)) {
      if (!e.repeat) g.pressDash();
    } else if (k === 'm') g.toggleMute();
    else if (k === 'p') g.pause(g.state !== 'paused');
    else if (k === 'f') g.nextTheme();
    else if (menu && g.button(k)) {
      // A menu button's key.
    } else handled = false;
    if (handled) {
      e.preventDefault();
      e.stopPropagation();
    }
  }

  private keyUp(e: KeyboardEvent): void {
    if (this.game.prompt) return;
    const k = e.key.length === 1 ? e.key.toLowerCase() : e.key;
    if (JUMP_KEYS.has(k)) {
      this.game.releaseJump();
      e.preventDefault();
    }
  }

  private pointerDown(e: PointerEvent): void {
    e.preventDefault();
    const g = this.game;
    const x = e.clientX;
    const y = e.clientY;
    if (g.prompt) return g.prompt.close(true);
    // HUD buttons act on release (a text box can only take focus then on phones).
    this.buttonDown = g.renderer.hitAt(x, y);
    if (this.buttonDown) return;
    if (y < CORNER && x > g.W - CORNER) return g.close();
    if (y < CORNER && x > g.W - 2 * CORNER) return g.toggleMute();
    if (e.pointerType === 'mouse') {
      if (e.button === 2) g.pressDash();
      else if (e.button === 0) g.pressJump();
    } else if (x > g.W * 0.7) g.pressDash();
    else g.pressJump();
  }

  private pointerUp(e: PointerEvent): void {
    const down = this.buttonDown;
    this.buttonDown = null;
    if (down) {
      if (e.type === 'pointerup' && this.game.renderer.hitAt(e.clientX, e.clientY) === down) this.game.button(down);
      return;
    }
    if (e.pointerType !== 'mouse' || e.button === 0) this.game.releaseJump();
  }
}
