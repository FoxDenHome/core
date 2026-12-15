// A text box over the canvas, for typing a seed, a room code or a name.

import { FONT } from './config';

export interface PromptOptions {
  value: string;
  placeholder: string;
  label: string;
  maxLength: number;
  /** Shown in capitals (seeds and room codes are). */
  upper?: boolean;
  /** Called once: with the text on Enter (or on leaving the box), with null on Escape. */
  done(value: string | null): void;
}

export class Prompt {
  private readonly el: HTMLInputElement;
  private closed = false;

  constructor(private readonly opts: PromptOptions) {
    const el = (this.el = document.createElement('input'));
    el.type = 'text';
    el.maxLength = opts.maxLength;
    el.value = opts.value;
    el.placeholder = opts.placeholder;
    el.spellcheck = false;
    el.autocomplete = 'off';
    if (opts.upper) el.setAttribute('autocapitalize', 'characters');
    el.setAttribute('aria-label', opts.label);
    Object.assign(el.style, {
      position: 'fixed',
      left: '50%',
      top: '50%',
      transform: 'translate(-50%, -50%)',
      zIndex: '2147483002',
      font: `bold 24px ${FONT}`,
      color: '#ffd6ff',
      background: 'rgba(5,0,12,0.94)',
      border: '2px solid #ff5cf4',
      borderRadius: '6px',
      padding: '10px 16px',
      width: '11em',
      textAlign: 'center',
      textTransform: opts.upper ? 'uppercase' : 'none',
      outline: 'none',
      boxShadow: '0 0 18px rgba(255,60,240,0.6)',
    });
    el.addEventListener('blur', () => this.close(true));
    document.body.appendChild(el);
    el.focus();
    el.select();
  }

  get label(): string {
    return this.opts.label;
  }

  /** Close it, handing over what was typed if `commit`. */
  close(commit: boolean): void {
    if (this.closed) return;
    this.closed = true;
    const v = this.el.value;
    this.el.remove();
    this.opts.done(commit ? v : null);
  }

  /** While open, keys belong to the box: only Enter and Escape are ours. */
  key(e: KeyboardEvent): void {
    if (e.key === 'Enter' || e.key === 'Escape') {
      this.close(e.key === 'Enter');
      e.preventDefault();
    }
    e.stopPropagation();
  }
}
