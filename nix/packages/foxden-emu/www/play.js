// FoxDen retro player: runs a ROM from the NAS in a libretro core (RetroArch's
// Emscripten build, driven by Nostalgist.js).
//
// URL: ?system=<id>&rom=<URL path of the ROM on this site>. jsindex links here
// from its listing (src/roms.ts decides the system). Cores are served next to
// this file (cores/<core>_libretro.{js,wasm}), nothing is fetched off-site.
//
// Battery saves (SRAM) and save states live in this browser's IndexedDB, keyed
// by the ROM's SHA-1, so renaming or moving a ROM keeps its saves.
// The ?v= key is filled in at build time from the pinned versions (package.nix), so a
// long-cached nostalgist.js or core never pairs with a newer player.
import { Nostalgist } from './nostalgist.js?v=@cacheKey@';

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

async function sha1Hex(buffer) {
    const digest = await crypto.subtle.digest('SHA-1', buffer);
    return Array.from(new Uint8Array(digest), (b) => b.toString(16).padStart(2, '0')).join('');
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

async function fetchWithProgress(url, onProgress) {
    const res = await fetch(url, { credentials: 'same-origin' });
    if (!res.ok) {
        throw new Error(`HTTP ${res.status}`);
    }
    const total = Number(res.headers.get('Content-Length')) || 0;
    if (!res.body || !total) {
        return new Uint8Array(await res.arrayBuffer());
    }
    const reader = res.body.getReader();
    const chunks = [];
    let got = 0;
    for (;;) {
        const { done, value } = await reader.read();
        if (done) {
            break;
        }
        chunks.push(value);
        got += value.length;
        onProgress(got / total);
    }
    const out = new Uint8Array(got);
    let pos = 0;
    for (const c of chunks) {
        out.set(c, pos);
        pos += c.length;
    }
    return out;
}

/* ---------- Player ---------- */

const params = new URLSearchParams(location.search);
const systemId = params.get('system') || '';
const romParam = params.get('rom') || '';
const system = Object.hasOwn(SYSTEMS, systemId) ? SYSTEMS[systemId] : null;

let romUrl = null;
let romFileName = '';
try {
    // Only ever load from this site. Checking the parsed origin (not the string) also
    // catches what the URL parser rewrites, like "/\evil.com" or "/%09/evil.com".
    const url = new URL(romParam, location.origin);
    if (romParam.startsWith('/') && url.origin === location.origin) {
        romUrl = url;
        romFileName = decodeURIComponent(url.pathname.split('/').pop());
    }
} catch {
    romUrl = null;
    romFileName = '';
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
        await saves.put(stateKey(n), { blob: state, thumbnail, time: Date.now() });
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
    $('btn-pause').textContent = p ? 'Resume' : 'Pause';
}

function toggleFullscreen() {
    if (document.fullscreenElement) {
        document.exitFullscreen();
    } else {
        $('stage').requestFullscreen?.().catch(() => {});
    }
}

async function start(rom) {
    $('btn-start').hidden = true;
    $('status').textContent = `Starting ${system.name}…`;

    const sram = await saves.get(`${romHash}:sram`).catch(() => null);
    lastSram = sram?.blob || null;

    emu = await Nostalgist.launch({
        element: canvas,
        core: system.core,
        rom: { fileName: romFileName, fileContent: new Blob([rom]) },
        sram: lastSram || undefined,
        style: { width: '100%', height: '100%', backgroundColor: 'black' },
        resolveCoreJs: (core) => new URL(`cores/${core}_libretro.js?v=${CACHE_KEY}`, import.meta.url).href,
        resolveCoreWasm: (core) => new URL(`cores/${core}_libretro.wasm?v=${CACHE_KEY}`, import.meta.url).href,
        retroarchConfig: {
            // F1 is our help; RetroArch's menu would only confuse (nothing in it persists)
            input_menu_toggle: 'nul',
            savestate_auto_load: false,
            video_smooth: false,
        },
    });

    window.foxdenEmu = emu; // for poking at it from the console
    $('overlay').hidden = true;
    for (const id of ['btn-save', 'btn-load', 'btn-pause', 'btn-reset', 'slot']) {
        $(id).disabled = false;
    }
    canvas.focus();
    setInterval(saveSram, SRAM_INTERVAL_MS);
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
        const handlers = {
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

    if (!system || !romUrl) {
        fail('Nothing to play: this page needs a ROM link from the NAS listing.');
        return;
    }
    document.title = `${gameName} (${system.name})`;
    $('game-name').textContent = gameName;
    $('system-name').textContent = system.name;

    let rom;
    try {
        $('status').textContent = `Downloading ${romFileName}…`;
        $('progress').hidden = false;
        rom = await fetchWithProgress(romUrl, (f) => { $('progress').value = f; });
        romHash = await sha1Hex(rom);
    } catch (err) {
        fail(`Couldn't load ${romFileName}: ${err.message}`);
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
        start(rom).catch((err) => fail(`The emulator failed to start: ${err.message}`));
    }, { once: true });
}

main();
