'use strict';

// A classic script (templates/header_pre.html), not a module: makeShare is called from
// the listing's onclick attributes (foxindex-core's listing.rs), so its functions stay globals.

interface ShareDialog {
    dialog: HTMLDialogElement;
    openFor(link: HTMLAnchorElement): void;
}

interface Lightbox {
    dialog: HTMLDialogElement;
    items: HTMLAnchorElement[];
    index: number;
    show(index: number): void;
}

interface Share {
    url: string;
    expiry: number;
}

function find<T extends Element>(parent: ParentNode, selector: string, type: { new (): T; prototype: T }): T {
    const el = parent.querySelector(selector);
    if (!(el instanceof type)) {
        throw new Error(`${selector} is missing`);
    }
    return el;
}

function errorMessage(err: unknown): string {
    return err instanceof Error ? err.message : String(err);
}

/* ---------- Durations ---------- */

const SHARE_MAX_SECONDS = 7 * 24 * 3600; // keep in sync with MAX_DURATION in foxindex-core's shares.rs
const SHARE_MIN_SECONDS = 60;
const SHARE_DEFAULT = '1h';
const SHARE_PRESETS: [string, string][] = [
    ['15 min', '15m'],
    ['1 hour', '1h'],
    ['8 hours', '8h'],
    ['1 day', '1d'],
    ['3 days', '3d'],
    ['1 week', '1w'],
];
const SHARE_LAST_DURATION_KEY = 'jsindex-share-duration';

const UNIT_SECONDS: Record<string, number> = {
    s: 1, sec: 1, secs: 1, second: 1, seconds: 1,
    m: 60, min: 60, mins: 60, minute: 60, minutes: 60,
    h: 3600, hr: 3600, hrs: 3600, hour: 3600, hours: 3600,
    d: 86400, day: 86400, days: 86400,
    w: 604800, wk: 604800, wks: 604800, week: 604800, weeks: 604800,
};
const UNIT_NAMES: [string, number][] = [['week', 604800], ['day', 86400], ['hour', 3600], ['minute', 60], ['second', 1]];

// Accepts things like "90m", "2 hours", "1d 12h", "1h30m", "an hour", "half a day", "1:30" or a bare number of hours
function parseDuration(text: string): number | null {
    let s = text.trim().toLowerCase();
    if (!s) {
        return null;
    }

    const clock = /^(\d+):([0-5]\d)$/.exec(s);
    if (clock) {
        return parseInt(clock[1] ?? '0', 10) * 3600 + parseInt(clock[2] ?? '0', 10) * 60;
    }
    if (/^\d+(\.\d+)?$/.test(s)) {
        return Math.round(parseFloat(s) * 3600);
    }

    s = s.replace(/\bhalf (an?|1) /g, '0.5 ')
        .replace(/\ban?\b/g, '1')
        .replace(/\band\b|,|\+/g, ' ');

    const re = /(\d+(?:\.\d+)?)\s*([a-z]+)/g;
    let total = 0;
    let last = 0;
    let match: RegExpExecArray | null;
    while ((match = re.exec(s)) !== null) {
        if (s.slice(last, match.index).trim()) {
            return null;
        }
        const unit = Object.hasOwn(UNIT_SECONDS, match[2] ?? '') ? UNIT_SECONDS[match[2] ?? ''] : undefined;
        if (!unit) {
            return null;
        }
        total += parseFloat(match[1] ?? '0') * unit;
        last = re.lastIndex;
    }
    if (last === 0 || s.slice(last).trim()) {
        return null;
    }
    return Math.round(total);
}

function formatDurationLong(seconds: number): string {
    const parts: string[] = [];
    let rest = Math.round(seconds);
    for (const [name, size] of UNIT_NAMES) {
        const n = Math.floor(rest / size);
        if (n > 0) {
            parts.push(`${n} ${name}${n === 1 ? '' : 's'}`);
            rest -= n * size;
        }
        if (parts.length === 2) {
            break;
        }
    }
    return parts.join(' ') || '0 seconds';
}

function formatDurationShort(seconds: number): string {
    let rest = Math.max(SHARE_MIN_SECONDS, Math.round(seconds / 60) * 60);
    const parts: string[] = [];
    for (const [suffix, size] of [['d', 86400], ['h', 3600], ['m', 60]] as const) {
        const n = Math.floor(rest / size);
        if (n > 0) {
            parts.push(`${n}${suffix}`);
            rest -= n * size;
        }
    }
    return parts.join(' ');
}

function formatDateTime(date: Date): string {
    return date.toLocaleString(undefined, {
        weekday: 'short',
        month: 'short',
        day: 'numeric',
        hour: '2-digit',
        minute: '2-digit',
    });
}

function toLocalInputValue(date: Date): string {
    const pad = (n: number) => String(n).padStart(2, '0');
    return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

function storageGet(key: string): string | null {
    try {
        return window.localStorage.getItem(key);
    } catch {
        return null;
    }
}

function storageSet(key: string, value: string): void {
    try {
        window.localStorage.setItem(key, value);
    } catch {
        // Not important, it's just a remembered default
    }
}

/* ---------- Dialog helpers ---------- */

function closeOnBackdropClick(dialog: HTMLDialogElement): void {
    dialog.addEventListener('click', (e) => {
        if (e.target !== dialog) {
            return;
        }
        const rect = dialog.getBoundingClientRect();
        const inside = e.clientX >= rect.left && e.clientX <= rect.right && e.clientY >= rect.top && e.clientY <= rect.bottom;
        if (!inside) {
            dialog.close();
        }
    });
}

/* ---------- Share dialog ---------- */

let shareDialog: ShareDialog | undefined;

function getShareDialog(): ShareDialog {
    if (shareDialog) {
        return shareDialog;
    }

    const d = document.createElement('dialog');
    d.className = 'share-dialog';
    d.innerHTML = `
<form class="share-form" novalidate>
  <h2>Share <span class="share-name"></span></h2>
  <label for="share-duration">Link stays valid for</label>
  <input type="text" id="share-duration" autocomplete="off" spellcheck="false" placeholder="e.g. 2h, 3 days, 1w, 1h 30m">
  <div class="presets" role="group" aria-label="Common durations"></div>
  <label for="share-until">…or until</label>
  <input type="datetime-local" id="share-until">
  <p class="hint" aria-live="polite"></p>
  <label class="share-grid-option checkbox"><input type="checkbox"> Open the folder in grid view</label>
  <div class="dialog-buttons">
    <button type="button" class="cancel">Cancel</button>
    <button type="submit" class="primary create">Create link</button>
  </div>
</form>
<div class="share-result" hidden>
  <h2>Link created</h2>
  <label for="share-url">Anyone with this link can view <span class="share-name"></span></label>
  <div class="share-url-row">
    <input type="text" id="share-url" readonly>
    <button type="button" class="primary copy">Copy</button>
  </div>
  <p class="hint result-hint" aria-live="polite"></p>
  <div class="dialog-buttons">
    <button type="button" class="done">Done</button>
  </div>
</div>`;
    document.body.appendChild(d);

    const form = find(d, '.share-form', HTMLFormElement);
    const durationInput = find(d, '#share-duration', HTMLInputElement);
    const untilInput = find(d, '#share-until', HTMLInputElement);
    const hint = find(form, '.hint', HTMLElement);
    const presets = find(d, '.presets', HTMLElement);
    const createButton = find(d, '.create', HTMLButtonElement);
    const gridOption = find(d, '.share-grid-option', HTMLElement);
    const gridCheckbox = find(gridOption, 'input', HTMLInputElement);
    const result = find(d, '.share-result', HTMLElement);
    const urlInput = find(d, '#share-url', HTMLInputElement);
    const resultHint = find(d, '.result-hint', HTMLElement);
    // The entry the dialog is open for
    let shareLink: HTMLAnchorElement | null = null;

    for (const [label, value] of SHARE_PRESETS) {
        const button = document.createElement('button');
        button.type = 'button';
        button.textContent = label;
        button.dataset['seconds'] = String(parseDuration(value));
        button.addEventListener('click', () => {
            durationInput.value = value;
            update(true);
            durationInput.focus();
        });
        presets.appendChild(button);
    }

    // Returns seconds if valid, shows why not otherwise
    function update(syncUntil: boolean): number | null {
        const text = durationInput.value;
        const seconds = parseDuration(text);
        let error = '';
        if (!text.trim()) {
            error = 'Enter how long the link should work.';
        } else if (seconds === null) {
            error = 'Couldn\'t read that. Try something like 90m, 2 hours or 1d 12h.';
        } else if (seconds < SHARE_MIN_SECONDS) {
            error = 'Links must last at least a minute.';
        } else if (seconds > SHARE_MAX_SECONDS) {
            error = `Links can last at most ${formatDurationLong(SHARE_MAX_SECONDS)}.`;
        }

        for (const button of presets.querySelectorAll('button')) {
            button.classList.toggle('selected', !error && Number(button.dataset['seconds']) === seconds);
        }

        const now = Date.now();
        untilInput.min = toLocalInputValue(new Date(now + SHARE_MIN_SECONDS * 1000));
        untilInput.max = toLocalInputValue(new Date(now + SHARE_MAX_SECONDS * 1000));

        durationInput.setAttribute('aria-invalid', error ? 'true' : 'false');
        hint.classList.toggle('error', !!error);
        createButton.disabled = !!error;
        if (error || seconds === null) {
            hint.textContent = error;
            return null;
        }

        const expiry = new Date(now + seconds * 1000);
        if (syncUntil) {
            untilInput.value = toLocalInputValue(expiry);
        }
        hint.textContent = `Expires ${formatDateTime(expiry)} (in ${formatDurationLong(seconds)})`;
        return seconds;
    }

    durationInput.addEventListener('input', () => update(true));
    untilInput.addEventListener('input', () => {
        if (!untilInput.value) {
            return;
        }
        const until = new Date(untilInput.value);
        durationInput.value = formatDurationShort((until.getTime() - Date.now()) / 1000);
        update(false);
    });

    form.addEventListener('submit', (e) => {
        e.preventDefault();
        const seconds = update(false);
        if (seconds === null || !shareLink) {
            durationInput.focus();
            return;
        }
        createButton.disabled = true;
        createButton.textContent = 'Creating…';
        createShare(shareLink, seconds, !gridOption.hidden && gridCheckbox.checked)
            .then(async (share) => {
                storageSet(SHARE_LAST_DURATION_KEY, durationInput.value.trim());
                form.hidden = true;
                result.hidden = false;
                urlInput.value = share.url;
                const expires = `Expires ${formatDateTime(new Date(share.expiry * 1000))}.`;
                resultHint.textContent = expires;
                urlInput.focus();
                urlInput.select();
                if (await copyText(share.url)) {
                    resultHint.textContent = `Copied to clipboard. ${expires}`;
                }
            })
            .catch((err: unknown) => {
                console.error('Error creating link:', err);
                hint.textContent = `Couldn't create the link: ${errorMessage(err)}`;
                hint.classList.add('error');
            })
            .finally(() => {
                createButton.disabled = false;
                createButton.textContent = 'Create link';
            });
    });

    find(d, '.cancel', HTMLButtonElement).addEventListener('click', () => d.close());
    find(d, '.done', HTMLButtonElement).addEventListener('click', () => d.close());
    find(d, '.copy', HTMLButtonElement).addEventListener('click', async () => {
        urlInput.select();
        if (await copyText(urlInput.value)) {
            resultHint.textContent = 'Copied to clipboard.';
        }
    });
    closeOnBackdropClick(d);

    const openFor = (link: HTMLAnchorElement) => {
        shareLink = link;
        for (const el of d.querySelectorAll('.share-name')) {
            el.textContent = `“${link.dataset['name'] || 'this'}”`;
        }
        const isDir = link.dataset['dir'] === 'y';
        const gridAvailable = isDir && !!document.querySelector('.view-toggle');
        gridOption.hidden = !gridAvailable;
        gridCheckbox.checked = gridAvailable && !!document.querySelector('.grid');

        form.hidden = false;
        result.hidden = true;
        durationInput.value = storageGet(SHARE_LAST_DURATION_KEY) || SHARE_DEFAULT;
        update(true);
        d.showModal();
        durationInput.focus();
        durationInput.select();
    };

    shareDialog = { dialog: d, openFor };
    return shareDialog;
}

async function copyText(text: string): Promise<boolean> {
    try {
        await navigator.clipboard.writeText(text);
        return true;
    } catch {
        return false;
    }
}

async function createShare(link: HTMLAnchorElement, seconds: number, gridView: boolean): Promise<Share> {
    const url = new URL(link.href);
    url.searchParams.set('duration', String(seconds));
    const response = await fetch(url.href, {
        method: 'POST',
    });
    let data: unknown;
    try {
        data = await response.json();
    } catch {
        throw new Error(`HTTP ${response.status}`);
    }
    const fields: Record<string, unknown> = typeof data === 'object' && data !== null ? { ...data } : {};
    if (!response.ok) {
        throw new Error((typeof fields['error'] === 'string' && fields['error']) || `HTTP ${response.status}`);
    }
    if (typeof fields['url'] !== 'string' || typeof fields['expiry'] !== 'number') {
        throw new Error('the server sent no link');
    }
    const absUrl = new URL(fields['url'], document.location.href);
    if (gridView) {
        absUrl.searchParams.set('view', 'grid');
    }
    return {
        url: absUrl.href,
        expiry: fields['expiry'],
    };
}

// Called from the listing's onclick attributes, hence the global
// oxlint-disable-next-line no-unused-vars
function makeShare(e: MouseEvent): void {
    e.preventDefault();
    if (e.currentTarget instanceof HTMLAnchorElement) {
        getShareDialog().openFor(e.currentTarget);
    }
}

/* ---------- Grid view and lightbox ---------- */

let lightbox: Lightbox | undefined;

function getLightbox(): Lightbox {
    if (lightbox) {
        return lightbox;
    }

    const d = document.createElement('dialog');
    d.className = 'lightbox';
    d.innerHTML = `
<div class="lightbox-stage"></div>
<button type="button" class="lightbox-nav lightbox-prev" aria-label="Previous">&#8249;</button>
<button type="button" class="lightbox-nav lightbox-next" aria-label="Next">&#8250;</button>
<button type="button" class="lightbox-close" aria-label="Close">&#10005;</button>
<div class="lightbox-bar">
  <span class="lightbox-name"></span>
  <span class="lightbox-count"></span>
  <a class="lightbox-original" target="_blank" rel="noopener">Open original</a>
</div>`;
    document.body.appendChild(d);

    const stage = find(d, '.lightbox-stage', HTMLElement);
    const lb: Lightbox = { dialog: d, items: [], index: 0, show };

    function show(index: number): void {
        const count = lb.items.length;
        lb.index = (index + count) % count;
        const link = lb.items[lb.index];
        if (!link) {
            return;
        }

        stage.textContent = '';
        let media: HTMLVideoElement | HTMLImageElement;
        if (link.dataset['media'] === 'video') {
            const video = document.createElement('video');
            video.controls = true;
            video.autoplay = true;
            video.playsInline = true;
            video.src = link.href;
            media = video;
        } else {
            const img = document.createElement('img');
            img.alt = '';
            img.src = link.dataset['preview'] || link.href;
            media = img;
        }
        media.addEventListener('error', () => {
            const note = document.createElement('p');
            note.className = 'lightbox-error';
            note.textContent = 'No preview available for this file. Use "Open original" to download it.';
            media.replaceWith(note);
        });
        stage.appendChild(media);

        find(d, '.lightbox-name', HTMLElement).textContent = find(link, '.tile-name', HTMLElement).textContent;
        find(d, '.lightbox-count', HTMLElement).textContent = `${lb.index + 1} / ${count}`;
        find(d, '.lightbox-original', HTMLAnchorElement).href = link.href;
        for (const nav of d.querySelectorAll<HTMLElement>('.lightbox-nav')) {
            nav.hidden = count < 2;
        }

        // Warm up the neighbours so flipping through feels instant
        for (const offset of [1, -1]) {
            const next = lb.items[(lb.index + offset + count) % count];
            if (next && next.dataset['media'] === 'image') {
                new Image().src = next.dataset['preview'] || next.href;
            }
        }
    }

    find(d, '.lightbox-prev', HTMLButtonElement).addEventListener('click', () => show(lb.index - 1));
    find(d, '.lightbox-next', HTMLButtonElement).addEventListener('click', () => show(lb.index + 1));
    find(d, '.lightbox-close', HTMLButtonElement).addEventListener('click', () => d.close());
    stage.addEventListener('click', (e) => {
        if (e.target === stage) {
            d.close();
        }
    });
    d.addEventListener('keydown', (e) => {
        if (e.key === 'ArrowLeft') {
            e.preventDefault();
            show(lb.index - 1);
        } else if (e.key === 'ArrowRight') {
            e.preventDefault();
            show(lb.index + 1);
        }
    });
    d.addEventListener('close', () => {
        stage.textContent = ''; // stops videos
    });

    let touchX: number | null = null;
    stage.addEventListener('touchstart', (e) => {
        touchX = e.touches.length === 1 ? (e.touches[0]?.clientX ?? null) : null;
    }, { passive: true });
    stage.addEventListener('touchend', (e) => {
        const touch = e.changedTouches[0];
        if (touchX === null || e.changedTouches.length !== 1 || !touch) {
            return;
        }
        const dx = touch.clientX - touchX;
        touchX = null;
        if (Math.abs(dx) > 50) {
            show(lb.index + (dx < 0 ? 1 : -1));
        }
    });

    lightbox = lb;
    return lb;
}

function initGrid(): void {
    const grid = document.querySelector<HTMLElement>('.grid');
    if (!grid) {
        return;
    }

    // Thumbnails that can't be rendered fall back to the plain file icon
    grid.addEventListener('error', (e) => {
        const el = e.target;
        if (!(el instanceof HTMLImageElement)) {
            return;
        }
        const thumb = el.closest('.tile-thumb');
        if (thumb) {
            thumb.innerHTML = '<span class="icon icon-file icon-large">&nbsp;</span>';
        }
    }, true);

    grid.addEventListener('click', (e) => {
        if (e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) {
            return;
        }
        const link = e.target instanceof Element ? e.target.closest('a.tile-link[data-media]') : null;
        if (!(link instanceof HTMLAnchorElement)) {
            return;
        }
        e.preventDefault();
        const lb = getLightbox();
        lb.items = Array.from(grid.querySelectorAll<HTMLAnchorElement>('a.tile-link[data-media]'));
        lb.dialog.showModal();
        lb.show(lb.items.indexOf(link));
    });
}

document.addEventListener('DOMContentLoaded', initGrid);
