// FoxDen retro player: runs a ROM from the NAS in a libretro core (RetroArch's
// Emscripten build, driven by Nostalgist.js).
//
// URL: ?system=<id>&rom=<URL path of the ROM on this site>[&bios=<URL path of a
// BIOS folder>]. jsindex links here from its listing (src/roms.ts decides the
// system). Cores are served next to this file (cores/<core>_libretro.{js,wasm}),
// nothing is fetched off-site. content.js loads the ROM, CD images and BIOS files.
//
// Battery saves (SRAM) and save states live in this browser's IndexedDB, keyed
// by the ROM's SHA-1, so renaming or moving a ROM keeps its saves.
// The ?v= key is filled in at build time from the pinned versions (package.nix), so a
// long-cached nostalgist.js or core never pairs with a newer player.
import { Nostalgist } from './nostalgist.js?v=@cacheKey@';
import { loadGame, MissingBiosError, writeContent } from './content.js';

const CACHE_KEY = '@cacheKey@';

const SYSTEMS = {
    nes: { name: 'NES', core: 'fceumm' },
    snes: { name: 'SNES', core: 'snes9x' },
    megadrive: { name: 'Mega Drive', core: 'genesis_plus_gx' },
    mastersystem: { name: 'Master System', core: 'genesis_plus_gx' },
    gamegear: { name: 'Game Gear', core: 'genesis_plus_gx' },
    sg1000: { name: 'SG-1000', core: 'genesis_plus_gx' },
    '32x': { name: '32X', core: 'picodrive' },
    gb: { name: 'Game Boy', core: 'gambatte' },
    gbc: { name: 'Game Boy Color', core: 'gambatte' },
    gba: { name: 'Game Boy Advance', core: 'mgba' },
    pce: { name: 'PC Engine', core: 'mednafen_pce_fast' },
    ngp: { name: 'Neo Geo Pocket', core: 'mednafen_ngp' },
    wswan: { name: 'WonderSwan', core: 'mednafen_wswan' },
    vectrex: { name: 'Vectrex', core: 'vecx' },
    virtualboy: { name: 'Virtual Boy', core: 'mednafen_vb' },
    // These look for a BIOS (content.js)
    megacd: { name: 'Sega CD', core: 'genesis_plus_gx' },
    pcecd: { name: 'PC Engine CD', core: 'mednafen_pce_fast' },
    fds: { name: 'Famicom Disk System', core: 'fceumm' },
    lynx: { name: 'Lynx', core: 'handy' },
    coleco: { name: 'ColecoVision', core: 'gearcoleco' },
    atari2600: { name: 'Atari 2600', core: 'stella2014' },
    atari7800: { name: 'Atari 7800', core: 'prosystem' },
    // Amiga games use the whole keyboard (F1-F10, P, ...): our keys stay off it
    amiga: {
        name: 'Amiga',
        core: 'puae',
        gameKeys: true,
        // RetroArch keeps keys bound to the RetroPad from the core, so the Amiga gets
        // every key but these: the joystick on the arrow keys with fire on Right Ctrl and
        // Right Alt (the Amiga's Right Amiga and Right Alt are also the Windows key and
        // Left Alt), and the touch pad's other buttons on keys the Amiga doesn't have.
        retroarch: {
            input_player1_b: 'rctrl',
            input_player1_a: 'ralt',
            input_player1_x: 'numlock', // Space (PUAE's RetroPad X)
            input_player1_y: 'nul',
            input_player1_l: 'nul',
            input_player1_r: 'nul',
            input_player1_l2: 'f12', // mouse buttons
            input_player1_r2: 'print_screen',
            input_player1_l3: 'nul',
            input_player1_r3: 'nul',
            input_player1_start: 'nul',
            input_player1_select: 'scroll_lock', // PUAE's on-screen keyboard
            input_menu_toggle: 'nul',
            input_restart: 'nul',
            input_shader_toggle: 'nul',
        },
    },
};

// On-screen gamepad per system. Buttons are RetroPad names, so this is where a
// core's own labelling is mapped back (genesis_plus_gx/picodrive: Mega Drive
// A = RetroPad Y, B = B, C = A; the SMS/GG/SG-1000 buttons 1 and 2 = B and A).
// face: [label, RetroPad button] in the order of the face layout (FACE_LAYOUTS),
// shoulders: [left, right], start/select: label, absent when the console has none.
const CONTROLS = {
    nes: { face: [['B', 'b'], ['A', 'a']], start: 'Start', select: 'Select' },
    gb: { face: [['B', 'b'], ['A', 'a']], start: 'Start', select: 'Select' },
    gbc: { face: [['B', 'b'], ['A', 'a']], start: 'Start', select: 'Select' },
    snes: {
        face: [['X', 'x'], ['Y', 'y'], ['A', 'a'], ['B', 'b']],
        shoulders: [['L', 'l'], ['R', 'r']],
        start: 'Start',
        select: 'Select',
    },
    gba: {
        face: [['B', 'b'], ['A', 'a']],
        shoulders: [['L', 'l'], ['R', 'r']],
        start: 'Start',
        select: 'Select',
    },
    megadrive: { face: [['A', 'y'], ['B', 'b'], ['C', 'a']], start: 'Start' },
    '32x': { face: [['A', 'y'], ['B', 'b'], ['C', 'a']], start: 'Start' },
    mastersystem: { face: [['1', 'b'], ['2', 'a']], start: 'Start' },
    gamegear: { face: [['1', 'b'], ['2', 'a']], start: 'Start' },
    sg1000: { face: [['1', 'b'], ['2', 'a']], start: 'Start' },
    // PC Engine: II = RetroPad B, I = RetroPad A
    pce: { face: [['II', 'b'], ['I', 'a']], start: 'Run', select: 'Select' },
    ngp: { face: [['B', 'b'], ['A', 'a']], start: 'Option' },
    // Horizontal play: the d-pad is the X pad. Games played upright need the Y pad
    // (not on screen).
    wswan: { face: [['B', 'b'], ['A', 'a']], start: 'Start' },
    virtualboy: {
        face: [['B', 'b'], ['A', 'a']],
        shoulders: [['L', 'l'], ['R', 'r']],
        start: 'Start',
        select: 'Select',
    },
    vectrex: { face: [['1', 'a'], ['2', 'b'], ['3', 'x'], ['4', 'y']], layout: 'quad' },
    megacd: { face: [['A', 'y'], ['B', 'b'], ['C', 'a']], start: 'Start' },
    pcecd: { face: [['II', 'b'], ['I', 'a']], start: 'Run', select: 'Select' },
    fds: { face: [['B', 'b'], ['A', 'a']], start: 'Start', select: 'Select' },
    // From the cores' input descriptors (handy, Gearcoleco, stella2014, prosystem)
    lynx: { face: [['B', 'b'], ['A', 'a']], shoulders: [['Opt 1', 'l'], ['Opt 2', 'r']], start: 'Pause' },
    // Left/right fire; * and # on Start/Select. The number keypad (Y X L R L2 R2 ...) has no room here.
    coleco: { face: [['L', 'b'], ['R', 'a']], start: '*', select: '#' },
    atari2600: { face: [['Fire', 'b']], start: 'Reset', select: 'Select' },
    atari7800: { face: [['1', 'b'], ['2', 'a']], start: 'Pause', select: 'Select' },
    // PUAE's RetroPad: B fire, A second fire, X Space, L2/R2 mouse buttons, Select its
    // on-screen keyboard
    amiga: {
        face: [['Spc', 'x'], ['Fire', 'b'], ['2nd', 'a']],
        shoulders: [['LMB', 'l2'], ['RMB', 'r2']],
        select: 'Keyboard',
    },
};

// Centre of each face button within its square, 0..1, by layout (button count or name)
const FACE_LAYOUTS = {
    1: [[0.5, 0.5]],
    2: [[0.22, 0.64], [0.78, 0.36]],
    // An arc, its buttons a little smaller (play.css .face-3) so they don't overlap
    3: [[0.18, 0.74], [0.5, 0.5], [0.82, 0.26]],
    // SNES diamond: X top, Y left, A right, B bottom
    4: [[0.5, 0.17], [0.17, 0.5], [0.83, 0.5], [0.5, 0.83]],
    quad: [[0.25, 0.7], [0.75, 0.7], [0.25, 0.25], [0.75, 0.25]],
};

const SLOTS = 4;
const SRAM_INTERVAL_MS = 15 * 1000;
// A game without battery RAM never produces a save file, and Nostalgist waits
// about a minute before giving up, so don't keep asking after that.
const SRAM_MISSING_BACKOFF_MS = 5 * 60 * 1000;

const $ = (id) => document.getElementById(id);
// Nostalgist/Emscripten take the canvas over (and change its id), so keep a handle
const canvas = $('screen');

/* ---------- Saves (IndexedDB) ---------- */

const DB_NAME = 'foxden-emu';
const DB_STORE = 'saves';

function openDb() {
    return new Promise((resolve, reject) => {
        const req = indexedDB.open(DB_NAME, 1);
        req.onupgradeneeded = () => req.result.createObjectStore(DB_STORE);
        req.onsuccess = () => resolve(req.result);
        req.onerror = () => reject(req.error);
    });
}

async function dbOp(mode, fn) {
    const db = await openDb();
    try {
        return await new Promise((resolve, reject) => {
            const tx = db.transaction(DB_STORE, mode);
            const req = fn(tx.objectStore(DB_STORE));
            tx.oncomplete = () => resolve(req?.result);
            tx.onerror = () => reject(tx.error);
            tx.onabort = () => reject(tx.error);
        });
    } finally {
        db.close();
    }
}

const saves = {
    get: (key) => dbOp('readonly', (s) => s.get(key)),
    put: (key, value) => dbOp('readwrite', (s) => s.put(value, key)),
};

/* ---------- Helpers ---------- */

function sleep(ms) {
    return new Promise((resolve) => setTimeout(resolve, ms));
}

let toastTimer;
function toast(text) {
    const el = $('toast');
    el.textContent = text;
    el.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => { el.hidden = true; }, 2500);
}

function fail(text) {
    $('overlay').hidden = false;
    $('progress').hidden = true;
    $('btn-start').hidden = true;
    $('status').textContent = text;
    $('status').classList.add('error');
}

async function sameBytes(a, b) {
    if (!a || !b || a.size !== b.size) {
        return false;
    }
    const [x, y] = await Promise.all([a.arrayBuffer(), b.arrayBuffer()]);
    const u = new Uint8Array(x);
    const v = new Uint8Array(y);
    for (let i = 0; i < u.length; i++) {
        if (u[i] !== v[i]) {
            return false;
        }
    }
    return true;
}

/* ---------- Player ---------- */

const params = new URLSearchParams(location.search);
const systemId = params.get('system') || '';
const romParam = params.get('rom') || '';
const system = Object.hasOwn(SYSTEMS, systemId) ? SYSTEMS[systemId] : null;

// Only ever load from this site. Checking the parsed origin (not the string) also
// catches what the URL parser rewrites, like "/\evil.com" or "/%09/evil.com".
function sameSiteUrl(param) {
    try {
        const url = new URL(param, location.origin);
        return param.startsWith('/') && url.origin === location.origin ? url : null;
    } catch {
        return null;
    }
}

let romUrl = sameSiteUrl(romParam);
let romFileName = '';
try {
    romFileName = romUrl ? decodeURIComponent(romUrl.pathname.split('/').pop()) : '';
} catch {
    romUrl = null;
}
// A folder: its listing is read for the BIOS files
const biosUrl = sameSiteUrl(params.get('bios') || '');
if (biosUrl && !biosUrl.pathname.endsWith('/')) {
    biosUrl.pathname += '/';
}

const gameName = romFileName.replace(/\.[^.]+$/, '');
const backHref = romUrl ? romUrl.pathname.replace(/[^/]*$/, '') : '/';

let emu = null;
let romHash = null;
let lastSram = null;
let sramMissingUntil = 0;
// The SRAM save in flight, so leaving the page can wait for it
let sramSaving = null;
let busy = false;
let paused = false;

function slot() {
    return Number($('slot').value) || 1;
}

function stateKey(n) {
    return `${romHash}:state:${n}`;
}

async function saveSramNow() {
    // saveSRAM works while paused too (it's a RetroArch command, not an emulated frame)
    const status = emu?.getStatus();
    if (Date.now() < sramMissingUntil || (status !== 'running' && status !== 'paused')) {
        return;
    }
    try {
        const blob = await emu.saveSRAM();
        if (blob.size > 0 && !(await sameBytes(blob, lastSram))) {
            await saves.put(`${romHash}:sram`, { blob, time: Date.now() });
            lastSram = blob;
        }
    } catch {
        sramMissingUntil = Date.now() + SRAM_MISSING_BACKOFF_MS;
    }
}

// Periodic save: skipped if one is already running
function saveSram() {
    if (!sramSaving) {
        sramSaving = saveSramNow().finally(() => { sramSaving = null; });
    }
    return sramSaving;
}

// Before leaving: let a running save finish (it may predate the latest writes), then save again
async function flushSram() {
    await sramSaving;
    await saveSram();
}

async function saveState() {
    if (!emu || busy) {
        return;
    }
    busy = true;
    try {
        const n = slot();
        const { state, thumbnail } = await emu.saveState();
        await saves.put(stateKey(n), { blob: state, thumbnail, time: Date.now(), disk: diskShown });
        toast(`Saved to slot ${n}`);
        updateSlotLabels();
    } catch (err) {
        toast(`Saving failed: ${err.message}`);
    } finally {
        busy = false;
    }
}

async function loadState() {
    if (!emu || busy) {
        return;
    }
    busy = true;
    try {
        const n = slot();
        const saved = await saves.get(stateKey(n));
        if (!saved) {
            toast(`Slot ${n} is empty`);
            return;
        }
        await emu.loadState(saved.blob);
        // The state puts its disks back into the drives; RetroArch's disk index stays
        if (typeof saved.disk === 'number') {
            diskShown = saved.disk;
            $('disk').value = String(diskShown);
        }
        toast(`Loaded slot ${n}`);
    } catch (err) {
        toast(`Loading failed: ${err.message}`);
    } finally {
        busy = false;
    }
}

async function updateSlotLabels() {
    const opts = $('slot').options;
    for (let n = 1; n <= SLOTS; n++) {
        const saved = await saves.get(stateKey(n)).catch(() => null);
        opts[n - 1].textContent = saved
            ? `Slot ${n} (${new Date(saved.time).toLocaleString(undefined, { dateStyle: 'short', timeStyle: 'short' })})`
            : `Slot ${n}`;
    }
}

// Recently played, for library.html (this browser only)
const RECENT_KEY = 'foxden-emu-recent';
const RECENT_MAX = 48;

function recordRecent() {
    try {
        const recent = JSON.parse(localStorage.getItem(RECENT_KEY) || '[]').filter((g) => g.rom !== romUrl.pathname);
        recent.unshift({ rom: romUrl.pathname, bios: biosUrl?.pathname, system: systemId, name: gameName, time: Date.now() });
        localStorage.setItem(RECENT_KEY, JSON.stringify(recent.slice(0, RECENT_MAX)));
    } catch {
        // Storage full or disabled: not worth bothering the player about
    }
}

function setPaused(p) {
    if (!emu) {
        return;
    }
    paused = p;
    if (p) {
        emu.pause();
    } else {
        emu.resume();
    }
    $('btn-pause').querySelector('.lbl').textContent = p ? 'Resume' : 'Pause';
    $('btn-pause').querySelector('.ico').innerHTML = p ? '&#9654;' : '&#9208;';
}

// Fullscreen takes the stage together with the touch controls. Where the browser has
// no element fullscreen (iPhone Safari), just hide the toolbar.
function toggleFullscreen() {
    const play = $('play');
    if (document.fullscreenElement) {
        document.exitFullscreen();
    } else if (play.requestFullscreen) {
        play.requestFullscreen().catch(() => {});
    } else {
        document.body.classList.toggle('pseudo-fs');
    }
}

/* ---------- Touch gamepad ---------- */

const PAD_KEY = 'foxden-emu-pad';
const coarse = window.matchMedia('(pointer: coarse)');
let touchSeen = coarse.matches;
const padOwners = new Map(); // "zone:pointerId" -> Set of RetroPad buttons
const padDown = new Set(); // what the core has been told is held

// Shown by default once a touch screen shows itself; the toolbar toggle is remembered
function padWanted() {
    return localStorage.getItem(PAD_KEY) !== '0';
}

function updatePad() {
    const has = !!CONTROLS[systemId];
    const show = touchSeen && has && padWanted();
    $('btn-pad').hidden = !(touchSeen && has);
    $('btn-pad').setAttribute('aria-pressed', String(show));
    $('pad').hidden = !show;
    if (!show) {
        padReleaseAll();
    }
}

// Make the core's held buttons match the union of what every finger holds
function padSync() {
    const want = new Set();
    for (const set of padOwners.values()) {
        for (const b of set) {
            want.add(b);
        }
    }
    let pressedNew = false;
    for (const b of [...padDown]) {
        if (!want.has(b)) {
            padDown.delete(b);
            emu?.pressUp(b);
        }
    }
    if (emu) {
        for (const b of want) {
            if (!padDown.has(b)) {
                padDown.add(b);
                emu.pressDown(b);
                pressedNew = true;
            }
        }
    }
    if (pressedNew) {
        navigator.vibrate?.(10);
    }
    for (const el of $('pad').querySelectorAll('[data-btn]')) {
        el.classList.toggle('on', padDown.has(el.dataset.btn));
    }
}

function padReleaseAll() {
    padOwners.clear();
    padSync();
}

// A zone is one touch target; hit(x, y) says which buttons a pointer at that
// position holds. Every pointer is tracked on its own, so several fingers work and
// a finger can slide from one button (or d-pad direction) to the next.
let zoneCount = 0;
function makeZone(el, hit) {
    const zone = zoneCount++;
    el.classList.add('zone');
    const keyOf = (ev) => `${zone}:${ev.pointerId}`;
    const release = (ev) => {
        if (padOwners.delete(keyOf(ev))) {
            padSync();
        }
    };
    el.addEventListener('pointerdown', (ev) => {
        if (ev.pointerType === 'mouse' && ev.button !== 0) {
            return;
        }
        ev.preventDefault();
        try {
            el.setPointerCapture(ev.pointerId);
        } catch { /* pointer already gone */ }
        padOwners.set(keyOf(ev), hit(ev.clientX, ev.clientY));
        padSync();
    });
    el.addEventListener('pointermove', (ev) => {
        if (padOwners.has(keyOf(ev))) {
            padOwners.set(keyOf(ev), hit(ev.clientX, ev.clientY));
            padSync();
        }
    });
    el.addEventListener('pointerup', release);
    el.addEventListener('pointercancel', release);
    el.addEventListener('lostpointercapture', release);
}

function padEl(cls, text, btn) {
    const el = document.createElement('div');
    el.className = cls;
    if (text) {
        el.textContent = text;
    }
    if (btn) {
        el.dataset.btn = btn;
    }
    return el;
}

function buildPad() {
    const ctl = CONTROLS[systemId];
    const pad = $('pad');
    if (!ctl) {
        return;
    }
    pad.addEventListener('contextmenu', (ev) => ev.preventDefault());

    // D-pad: direction from the pointer's offset from the centre, so diagonals and
    // slides between directions come for free
    const dpad = padEl('pad-dpad');
    for (const [b, glyph] of [['up', '▲'], ['down', '▼'], ['left', '◀'], ['right', '▶']]) {
        dpad.append(padEl('pad-arrow', glyph, b));
    }
    makeZone(dpad, (x, y) => {
        const r = dpad.getBoundingClientRect();
        const dx = (x - (r.left + r.width / 2)) / (r.width / 2);
        const dy = (y - (r.top + r.height / 2)) / (r.height / 2);
        const out = new Set();
        if (Math.hypot(dx, dy) < 0.2) {
            return out;
        }
        if (dy < -0.38) {
            out.add('up');
        } else if (dy > 0.38) {
            out.add('down');
        }
        if (dx < -0.38) {
            out.add('left');
        } else if (dx > 0.38) {
            out.add('right');
        }
        return out;
    });
    pad.append(dpad);

    // Face buttons: every button whose circle the pointer is in (a thumb between two
    // presses both)
    const face = padEl(`pad-face face-${ctl.layout || ctl.face.length}`);
    const layout = FACE_LAYOUTS[ctl.layout || ctl.face.length];
    ctl.face.forEach(([label, btn], i) => {
        const el = padEl('pad-round', label, btn);
        el.style.left = `${layout[i][0] * 100}%`;
        el.style.top = `${layout[i][1] * 100}%`;
        face.append(el);
    });
    makeZone(face, (x, y) => {
        const out = new Set();
        for (const el of face.children) {
            const r = el.getBoundingClientRect();
            if (Math.hypot(x - (r.left + r.width / 2), y - (r.top + r.height / 2)) <= r.width * 0.62) {
                out.add(el.dataset.btn);
            }
        }
        return out;
    });
    pad.append(face);

    // Single buttons (some slack around them so a thumb sliding off doesn't flicker)
    const single = (cls, label, btn) => {
        const el = padEl(`pad-key ${cls}`, label, btn);
        makeZone(el, (x, y) => {
            const r = el.getBoundingClientRect();
            const m = r.height * 0.4;
            const inside = x >= r.left - m && x <= r.right + m && y >= r.top - m && y <= r.bottom + m;
            return new Set(inside ? [btn] : []);
        });
        return el;
    };
    if (ctl.shoulders) {
        pad.append(single('pad-sh-l', ctl.shoulders[0][0], ctl.shoulders[0][1]));
        pad.append(single('pad-sh-r', ctl.shoulders[1][0], ctl.shoulders[1][1]));
    }
    if (ctl.start || ctl.select) {
        const mid = padEl('pad-mid');
        if (ctl.select) {
            mid.append(single('', ctl.select, 'select'));
        }
        if (ctl.start) {
            mid.append(single('', ctl.start, 'start'));
        }
        pad.append(mid);
    }

    // Nothing may stay held when the page loses the touches
    window.addEventListener('blur', padReleaseAll);
    window.addEventListener('pagehide', padReleaseAll);
    document.addEventListener('visibilitychange', () => {
        if (document.visibilityState === 'hidden') {
            padReleaseAll();
        }
    });
    window.addEventListener('pointerdown', (ev) => {
        if (ev.pointerType === 'touch' && !touchSeen) {
            touchSeen = true;
            updatePad();
        }
    }, { capture: true, passive: true });
    coarse.addEventListener?.('change', (ev) => {
        touchSeen = touchSeen || ev.matches;
        updatePad();
    });
    $('btn-pad').addEventListener('click', () => {
        localStorage.setItem(PAD_KEY, padWanted() ? '0' : '1');
        updatePad();
    });
    updatePad();
}

async function start(game) {
    $('btn-start').hidden = true;
    $('status').textContent = `Starting ${system.name}…`;

    const sram = await saves.get(`${romHash}:sram`).catch(() => null);
    lastSram = sram?.blob || null;

    emu = await Nostalgist.launch({
        element: canvas,
        core: system.core,
        rom: game.rom,
        bios: game.bios,
        sram: lastSram || undefined,
        style: { width: '100%', height: '100%', backgroundColor: 'black' },
        resolveCoreJs: (core) => new URL(`cores/${core}_libretro.js?v=${CACHE_KEY}`, import.meta.url).href,
        resolveCoreWasm: (core) => new URL(`cores/${core}_libretro.wasm?v=${CACHE_KEY}`, import.meta.url).href,
        // Drive sounds from the start: the toggle can only reach the core once it runs
        retroarchCoreConfig: hasPuaeControls()
            ? { puae_floppy_sound: String(drivesOn() ? DRIVE_VOLUME_ON : DRIVE_VOLUME_OFF) }
            : {},
        retroarchConfig: {
            // F1 is our help; RetroArch's menu would only confuse (nothing in it persists)
            input_menu_toggle: 'nul',
            savestate_auto_load: false,
            video_smooth: false,
            ...system.retroarch,
        },
        beforeLaunch: (nostalgist) => writeContent(nostalgist, game.files),
    });

    window.foxdenEmu = emu; // for poking at it from the console
    recordRecent();
    setupDisks(game.disks || []);
    if (hasPuaeControls()) {
        setupPuaeControls();
    }
    $('overlay').hidden = true;
    for (const id of ['btn-save', 'btn-load', 'btn-pause', 'btn-reset', 'slot']) {
        $(id).disabled = false;
    }
    canvas.focus();
    setInterval(saveSram, SRAM_INTERVAL_MS);
}

/* ---------- Mouse and drive sounds (Amiga) ---------- */

// The Amiga only counts how far the mouse moves. "follow": PUAE steers the Amiga's
// pointer (hardware sprite 0, which Workbench and most games use) to ours and ours hides
// while it does (patches/puae-foxden.patch). "capture", for games that draw their own
// pointer: clicking the game hands it the mouse (pointer lock), Esc takes it back.
const MOUSE_KEY = 'foxden-emu-amiga-mouse';
const DRIVES_KEY = 'foxden-emu-amiga-drives';
// PUAE's floppy volume (puae_floppy_sound): 100 is mute, its default 80 plays them at 20%
const DRIVE_VOLUME_ON = 80;
const DRIVE_VOLUME_OFF = 100;

const hasPuaeControls = () => system?.core === 'puae';
const mouseFollows = () => localStorage.getItem(MOUSE_KEY) !== 'capture';
const drivesOn = () => localStorage.getItem(DRIVES_KEY) !== '0';
// The core's own functions (package.nix exportedFunctions)
const puae = () => emu?.getEmscripten().Module;

function applyMouseMode() {
    const follow = mouseFollows();
    $('btn-mouse').textContent = follow ? 'Mouse: follow' : 'Mouse: capture';
    puae()?._foxden_set_mouse_absolute(follow ? 1 : 0);
    if (follow && document.pointerLockElement === canvas) {
        document.exitPointerLock();
    }
}

function applyDriveSounds() {
    const on = drivesOn();
    $('btn-drives').setAttribute('aria-pressed', String(on));
    puae()?._foxden_set_floppy_volume(on ? DRIVE_VOLUME_ON : DRIVE_VOLUME_OFF);
}

function setupPuaeControls() {
    $('btn-mouse').hidden = false;
    $('btn-drives').hidden = false;
    $('btn-mouse').addEventListener('click', () => {
        localStorage.setItem(MOUSE_KEY, mouseFollows() ? 'capture' : 'follow');
        applyMouseMode();
        toast(mouseFollows() ? 'The Amiga pointer follows yours' : 'Click the game to capture the mouse, Esc to let go');
    });
    $('btn-drives').addEventListener('click', () => {
        localStorage.setItem(DRIVES_KEY, drivesOn() ? '0' : '1');
        applyDriveSounds();
    });
    canvas.addEventListener('mousedown', () => {
        if (!mouseFollows() && document.pointerLockElement !== canvas) {
            // A promise in Chrome, nothing in Firefox
            canvas.requestPointerLock()?.catch?.(() => {});
        }
    });
    // Ours hides only while the core finds the Amiga's to steer
    setInterval(() => {
        canvas.classList.toggle('amiga-pointer', mouseFollows() && !!puae()?._foxden_mouse_tracking());
    }, 100);
    applyMouseMode();
    applyDriveSounds();
}

/* ---------- Disks (Amiga) ---------- */

// RetroArch's disk index (what DISK_NEXT/PREV step from), and the disk in DF0: they
// differ after loading a state saved with another disk in
let diskIndex = 0;
let diskShown = 0;
let diskBusy = false;

// RetroArch's disk control: open the drive, step to the disk, close it. PUAE swaps DF0.
async function insertDisk(index) {
    if (!emu || diskBusy || (index === diskIndex && index === diskShown)) {
        return;
    }
    diskBusy = true;
    $('disk').disabled = true;
    try {
        emu.sendCommand('DISK_EJECT_TOGGLE');
        await sleep(200);
        for (; diskIndex < index; diskIndex++) {
            emu.sendCommand('DISK_NEXT');
            await sleep(100);
        }
        for (; diskIndex > index; diskIndex--) {
            emu.sendCommand('DISK_PREV');
            await sleep(100);
        }
        emu.sendCommand('DISK_EJECT_TOGGLE');
        diskShown = index;
        toast(`Inserted ${$('disk').options[index].textContent.toLowerCase()}`);
    } finally {
        diskBusy = false;
        $('disk').disabled = false;
        $('disk').value = String(diskShown);
        canvas.focus();
    }
}

function setupDisks(disks) {
    const sel = $('disk');
    if (disks.length < 2) {
        return;
    }
    sel.replaceChildren(...disks.map(({ name, number }, i) => {
        const o = document.createElement('option');
        o.value = String(i);
        o.textContent = `Disk ${number}`;
        o.title = name;
        return o;
    }));
    sel.value = '0';
    sel.hidden = false;
    sel.disabled = false;
    sel.addEventListener('change', () => insertDisk(Number(sel.value)));
}

function bindUi() {
    $('back').href = backHref;
    $('back').addEventListener('click', async (ev) => {
        // Flush the battery save before leaving
        if (emu) {
            ev.preventDefault();
            $('back').textContent = 'Saving…';
            await Promise.race([flushSram(), sleep(5000)]);
            location.href = backHref;
        }
    });
    $('btn-save').addEventListener('click', saveState);
    $('btn-load').addEventListener('click', loadState);
    $('btn-pause').addEventListener('click', () => setPaused(!paused));
    $('btn-reset').addEventListener('click', () => emu?.restart());
    $('btn-fullscreen').addEventListener('click', toggleFullscreen);
    $('btn-help').addEventListener('click', () => $('help').showModal());
    // The "..." menu of the compact toolbar
    const bar = document.querySelector('.bar');
    const setMenu = (open) => {
        bar.classList.toggle('open', open);
        $('btn-more').setAttribute('aria-expanded', String(open));
    };
    $('btn-more').addEventListener('click', (ev) => {
        ev.stopPropagation();
        setMenu(!bar.classList.contains('open'));
    });
    document.addEventListener('click', (ev) => {
        if (!ev.target.closest('select')) {
            setMenu(false);
        }
    });
    // Keep focus on the game after clicking toolbar buttons, so keys keep working
    for (const b of document.querySelectorAll('.bar button, .bar select')) {
        b.addEventListener('change', () => canvas.focus());
        b.addEventListener('click', () => {
            if (b.tagName === 'BUTTON' && b.id !== 'btn-help') {
                canvas.focus();
            }
        });
    }

    window.addEventListener('keydown', (ev) => {
        if ($('help').open) {
            return;
        }
        const handlers = system?.gameKeys ? { F11: toggleFullscreen } : {
            F1: () => $('help').showModal(),
            F2: saveState,
            F4: loadState,
            F11: toggleFullscreen,
            p: () => setPaused(!paused),
        };
        const h = handlers[ev.key];
        if (h && !ev.ctrlKey && !ev.altKey && !ev.metaKey) {
            ev.preventDefault();
            h();
        }
    }, { capture: true });

    document.addEventListener('visibilitychange', () => {
        if (document.visibilityState === 'hidden') {
            saveSram();
        }
    });
}

async function main() {
    bindUi();
    buildPad();

    if (!system || !romUrl) {
        fail('Nothing to play: this page needs a ROM link from the NAS listing.');
        return;
    }
    document.title = `${gameName} (${system.name})`;
    $('game-name').textContent = gameName;
    $('system-name').textContent = system.name;

    let game;
    try {
        $('progress').hidden = false;
        game = await loadGame({
            systemId,
            romUrl,
            romFileName,
            gameName,
            biosUrl,
            onStatus: (text) => { $('status').textContent = text; },
            onProgress: (f) => { $('progress').value = f; },
        });
        romHash = game.hash;
    } catch (err) {
        fail(err instanceof MissingBiosError ? err.message : `Couldn't load ${romFileName}: ${err.message}`);
        return;
    }
    $('progress').hidden = true;
    updateSlotLabels();

    // Browsers only start audio after a click or key press
    $('status').textContent = gameName;
    const btn = $('btn-start');
    btn.hidden = false;
    btn.focus();
    btn.addEventListener('click', () => {
        start(game).catch((err) => fail(`The emulator failed to start: ${err.message}`));
    }, { once: true });
}

main();
