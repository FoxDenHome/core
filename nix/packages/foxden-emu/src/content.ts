import type { Nostalgist } from './nostalgist.js';

// Loads what a game needs before the core starts: the ROM (or a CD image: a cue sheet
// and its tracks, a CHD, or a zip of either) and the BIOS files from the NAS.
//
// BIOS files: foxindex passes the nearest "BIOS" folder above the ROM (&bios=, or where
// one should go if there is none). We read that folder's listing and pick the files by
// name, so both the core's own names (bios_CD_U.bin) and dump names (No-Intro's
// "Sega CD 2 (USA) (v2.00).bin", "us_scd2_9306.bin") work. The core gets them under its
// own name.

// Where Nostalgist puts the content (RetroArch's content directory). Nostalgist only
// exports its main class, so this is copied from it (EmulatorFileSystem.contentDirectory).
const CONTENT_DIR = '/home/web_user/retroarch/userdata/content';

// Systems that run CD images: their tracks are written into the emulator's file system
// directly (Nostalgist would copy every file several times, and CDs reach 700 MB).
const CD_SYSTEMS = ['megacd', 'pcecd'];

type Region = 'usa' | 'europe' | 'japan';

interface BiosSpec {
    file: string;
    what: string;
    match: RegExp[];
    region?: Region;
}

interface SystemBios {
    byRegion?: boolean;
    optional?: boolean;
    files: BiosSpec[];
}

export type OnStatus = (text: string) => void;
export type OnProgress = (fraction: number) => void;

// A file for the emulator's file system (writeContent)
export interface ContentFile {
    name: string;
    data: Uint8Array<ArrayBuffer>;
}

// A file as Nostalgist takes it (rom, bios)
export interface NostalgistFile {
    fileName: string;
    fileContent: Blob;
}

export interface Disk {
    name: string;
    number: number;
}

export interface Game {
    rom: NostalgistFile | NostalgistFile[];
    files: ContentFile[];
    bios: NostalgistFile[];
    hash: string;
    disks?: Disk[];
}

interface ZipEntry {
    name: string;
    method: number;
    compSize: number;
    size: number;
    start: number;
}

// The part of Emscripten's FS that writeContent uses
interface EmscriptenFS {
    writeFile(path: string, data: Uint8Array, opts: { canOwn: boolean }): void;
}

export function errorMessage(err: unknown): string {
    return err instanceof Error ? err.message : String(err);
}

// file: the name the core looks for in its system folder, what: how to call it in the UI,
// match: what a dump of it is called (tried in order, after `file` itself; a leading
// "[BIOS] " is ignored), region: for byRegion, which games need it.
// optional: the core runs without it (Lynx: Handy emulates the boot ROM).
const BIOS: Record<string, SystemBios> = {
    megacd: {
        // genesis_plus_gx picks the BIOS by the disc's region, so every region we have is
        // passed, but the game's own one (from its name) has to be there.
        byRegion: true,
        files: [
            { file: 'bios_CD_U.bin', region: 'usa', what: 'Sega CD BIOS (USA)', match: [/^us_scd/i, /^sega cd.*\(usa\)/i] },
            { file: 'bios_CD_E.bin', region: 'europe', what: 'Mega-CD BIOS (Europe)', match: [/^eu_mcd/i, /^(mega-cd|multi-mega).*\(europe\)/i] },
            { file: 'bios_CD_J.bin', region: 'japan', what: 'Mega-CD BIOS (Japan)', match: [/^jp_mcd/i, /^mega-cd.*\(japan\)/i] },
        ],
    },
    pcecd: {
        files: [
            { file: 'syscard3.pce', what: 'PC Engine CD System Card 3.0', match: [/^syscard3/i, /super cd-rom.*system.*\(v?3/i, /super system card/i] },
        ],
    },
    fds: {
        files: [
            { file: 'disksys.rom', what: 'Famicom Disk System BIOS', match: [/disksys/i, /disk ?system/i] },
        ],
    },
    lynx: {
        optional: true,
        files: [
            { file: 'lynxboot.img', what: 'Atari Lynx boot ROM', match: [/lynx/i] },
        ],
    },
    coleco: {
        files: [
            { file: 'colecovision.rom', what: 'ColecoVision BIOS', match: [/coleco/i] },
        ],
    },
};

// No-Intro/Redump name tags -> the BIOS region (World and unknown tags: any)
const REGION_TAGS: Record<string, Region> = {
    usa: 'usa',
    brazil: 'usa',
    canada: 'usa',
    europe: 'europe',
    uk: 'europe',
    germany: 'europe',
    france: 'europe',
    spain: 'europe',
    italy: 'europe',
    netherlands: 'europe',
    sweden: 'europe',
    scandinavia: 'europe',
    australia: 'europe',
    japan: 'japan',
    asia: 'japan',
    korea: 'japan',
};

/* ---------- Downloads ---------- */

export class MissingBiosError extends Error {}

async function fetchWithProgress(url: URL, onProgress: OnProgress): Promise<Uint8Array<ArrayBuffer>> {
    const res = await fetch(url, { credentials: 'same-origin' });
    if (!res.ok) {
        throw new Error(`HTTP ${res.status}`);
    }
    const total = Number(res.headers.get('Content-Length')) || 0;
    if (!res.body || !total) {
        return new Uint8Array(await res.arrayBuffer());
    }
    const reader = res.body.getReader();
    // Fill one buffer instead of collecting chunks: a CD track is hundreds of MB
    let out = new Uint8Array(total);
    let got = 0;
    for (;;) {
        const { done, value } = await reader.read();
        if (done) {
            break;
        }
        if (got + value.length > out.length) {
            const bigger = new Uint8Array(Math.max(out.length * 2, got + value.length));
            bigger.set(out.subarray(0, got));
            out = bigger;
        }
        out.set(value, got);
        got += value.length;
        onProgress(Math.min(got / total, 1));
    }
    return got === out.length ? out : out.slice(0, got);
}

async function sha1Hex(buffer: Uint8Array<ArrayBuffer>): Promise<string> {
    const digest = await crypto.subtle.digest('SHA-1', buffer);
    return Array.from(new Uint8Array(digest), (b) => b.toString(16).padStart(2, '0')).join('');
}

function fileExt(name: string): string {
    const idx = name.lastIndexOf('.');
    return idx > 0 ? name.substring(idx + 1).toLowerCase() : '';
}

// A file name from a cue sheet or zip must stay in its folder
function safeName(name: string | undefined): name is string {
    return !!name && name !== '.' && name !== '..' && !/[/\\\0]/.test(name);
}

/* ---------- Zip (stored or deflated, no zip64) ---------- */

async function inflateRaw(data: Uint8Array<ArrayBuffer>, size: number): Promise<Uint8Array<ArrayBuffer>> {
    const ds = new DecompressionStream('deflate-raw');
    const writer = ds.writable.getWriter();
    writer.write(data).catch(() => {});
    writer.close().catch(() => {});
    const reader = ds.readable.getReader();
    const out = new Uint8Array(size);
    let got = 0;
    for (;;) {
        const { done, value } = await reader.read();
        if (done) {
            break;
        }
        if (got + value.length > size) {
            throw new Error('zip entry is bigger than it says');
        }
        out.set(value, got);
        got += value.length;
    }
    if (got !== size) {
        throw new Error('zip entry is smaller than it says');
    }
    return out;
}

// Most a zip may unpack to: a CD is at most ~900 MB, and the tab needs room for the zip too
const MAX_UNZIPPED = 1.5 * 1024 * 1024 * 1024;

// The zip's directory -> [{ name, method, compSize, size, start }], files only, named
// without their folders in the zip. Nothing is unpacked yet (zipExtract).
function zipEntries(zip: Uint8Array<ArrayBuffer>): ZipEntry[] {
    const view = new DataView(zip.buffer, zip.byteOffset, zip.byteLength);
    let eocd = -1;
    for (let i = zip.length - 22; i >= Math.max(0, zip.length - 22 - 0xffff); i--) {
        if (view.getUint32(i, true) === 0x06054b50) {
            eocd = i;
            break;
        }
    }
    if (eocd < 0) {
        throw new Error('not a zip file');
    }
    const count = view.getUint16(eocd + 10, true);
    let pos = view.getUint32(eocd + 16, true);
    if (count === 0xffff || pos === 0xffffffff) {
        throw new Error('zip64 archives are not supported');
    }
    const names = new TextDecoder();
    const entries: ZipEntry[] = [];
    for (let n = 0; n < count; n++) {
        if (pos + 46 > zip.length || view.getUint32(pos, true) !== 0x02014b50) {
            throw new Error('broken zip directory');
        }
        const flags = view.getUint16(pos + 8, true);
        const method = view.getUint16(pos + 10, true);
        const compSize = view.getUint32(pos + 20, true);
        const size = view.getUint32(pos + 24, true);
        const nameLen = view.getUint16(pos + 28, true);
        const extraLen = view.getUint16(pos + 30, true);
        const commentLen = view.getUint16(pos + 32, true);
        const local = view.getUint32(pos + 42, true);
        const path = names.decode(zip.subarray(pos + 46, pos + 46 + nameLen));
        pos += 46 + nameLen + extraLen + commentLen;

        const name = path.split('/').pop();
        if (!name) {
            continue; // a folder
        }
        if (flags & 1) {
            throw new Error(`${name} is encrypted`);
        }
        if (compSize === 0xffffffff || size === 0xffffffff || local === 0xffffffff) {
            throw new Error('zip64 archives are not supported');
        }
        if (local + 30 > zip.length || view.getUint32(local, true) !== 0x04034b50) {
            throw new Error('broken zip entry');
        }
        const start = local + 30 + view.getUint16(local + 26, true) + view.getUint16(local + 28, true);
        if (start + compSize > zip.length) {
            throw new Error('broken zip entry');
        }
        if (method !== 0 && method !== 8) {
            throw new Error(`${name} uses an unsupported compression (${method})`);
        }
        if (method === 0 && size !== compSize) {
            throw new Error('broken zip entry');
        }
        entries.push({ name, method, compSize, size, start });
    }
    return entries;
}

async function zipExtract(zip: Uint8Array<ArrayBuffer>, entry: ZipEntry): Promise<ContentFile> {
    const data = zip.subarray(entry.start, entry.start + entry.compSize);
    return { name: entry.name, data: entry.method === 0 ? data.slice() : await inflateRaw(data, entry.size) };
}

// A CD from a zip: its .cue and the tracks that names, else its .chd. Only those are
// unpacked (a zip may hold more), and only if they fit in MAX_UNZIPPED as declared.
async function cdFromZip(zip: Uint8Array<ArrayBuffer>, zipName: string, onStatus: OnStatus): Promise<ContentFile[]> {
    const entries = zipEntries(zip).filter((e) => safeName(e.name));
    const find = (name: string) => entries.find((e) => e.name === name);
    let wanted: ZipEntry[];
    const cueEntry = entries.find((e) => fileExt(e.name) === 'cue');
    if (cueEntry) {
        if (cueEntry.size > 1024 * 1024) {
            throw new Error(`${cueEntry.name} is too big for a cue sheet`);
        }
        const cue = await zipExtract(zip, cueEntry);
        const names = [...new Set(cueFiles(new TextDecoder().decode(cue.data)))];
        if (!names.length) {
            throw new Error(`${cue.name} has no tracks`);
        }
        wanted = names.map((name) => {
            const e = find(name);
            if (!e) {
                throw new Error(`${cue.name} refers to ${name}, which isn't in ${zipName}`);
            }
            return e;
        });
        wanted.unshift(cueEntry);
    } else {
        const chd = entries.find((e) => fileExt(e.name) === 'chd');
        if (!chd) {
            throw new Error(`there is no .cue or .chd in ${zipName}`);
        }
        wanted = [chd];
    }
    const total = wanted.reduce((sum, e) => sum + e.size, 0);
    if (total > MAX_UNZIPPED) {
        throw new Error(`${zipName} unpacks to ${Math.round(total / 1048576)} MB, more than this player handles`);
    }
    onStatus(`Unpacking ${zipName}…`);
    const files: ContentFile[] = [];
    for (const e of wanted) {
        files.push(await zipExtract(zip, e));
    }
    return files;
}

// Separate, so nothing holds on to the zip once it is unpacked
async function fetchAndUnzip(url: URL, fileName: string, onStatus: OnStatus, onProgress: OnProgress): Promise<ContentFile[]> {
    onStatus(`Downloading ${fileName}…`);
    const zip = await fetchWithProgress(url, onProgress);
    return cdFromZip(zip, fileName, onStatus);
}

/* ---------- CD images ---------- */

// The files a cue sheet refers to, in order
function cueFiles(text: string): string[] {
    const out: string[] = [];
    for (const line of text.split(/\r?\n/)) {
        const m = /^\s*FILE\s+(?:"([^"]*)"|(\S+))/i.exec(line);
        if (m) {
            const name = m[1] ?? m[2];
            if (name !== undefined) {
                out.push(name);
            }
        }
    }
    return out;
}

// Saves are keyed by this instead of the whole image's hash: hashing 700 MB takes a
// while (and the whole image in one buffer). The start of the first file (the data
// track: header, region, serial) plus every file's size tells games apart, and
// renaming the files keeps it.
async function cdHash(files: ContentFile[]): Promise<string> {
    const first = files[0];
    if (!first) {
        throw new Error('the disc has no files');
    }
    const head = first.data.subarray(0, 1024 * 1024);
    const sizes = new TextEncoder().encode(files.map((f) => f.data.length).join(','));
    const buf = new Uint8Array(head.length + sizes.length);
    buf.set(head);
    buf.set(sizes, head.length);
    return `cd:${await sha1Hex(buf)}`;
}

// -> { launch: file name, files: [{ name, data }] in launch order (the launched one first) }
function cdFromFiles(files: ContentFile[], what: string): { launch: string; files: ContentFile[] } {
    const cue = files.find((f) => fileExt(f.name) === 'cue');
    if (cue) {
        const text = new TextDecoder().decode(cue.data);
        const tracks = cueFiles(text).map((name) => {
            const f = files.find((x) => x.name === name);
            if (!f) {
                throw new Error(`${cue.name} refers to ${name}, which isn't in ${what}`);
            }
            return f;
        });
        if (!tracks.length) {
            throw new Error(`${cue.name} has no tracks`);
        }
        return { launch: cue.name, files: [cue, ...tracks] };
    }
    const chd = files.find((f) => fileExt(f.name) === 'chd');
    if (chd) {
        return { launch: chd.name, files: [chd] };
    }
    throw new Error(`there is no .cue or .chd in ${what}`);
}

async function loadCd(romUrl: URL, romFileName: string, onStatus: OnStatus, onProgress: OnProgress): Promise<Omit<Game, 'bios'>> {
    const ext = fileExt(romFileName);
    let disc: { launch: string; files: ContentFile[] };
    if (ext === 'cue') {
        onStatus(`Downloading ${romFileName}…`);
        const cue = { name: romFileName, data: await fetchWithProgress(romUrl, onProgress) };
        const names = cueFiles(new TextDecoder().decode(cue.data));
        if (!names.length) {
            throw new Error(`${romFileName} has no tracks`);
        }
        const files: ContentFile[] = [cue];
        for (const [i, name] of names.entries()) {
            if (!safeName(name)) {
                throw new Error(`${romFileName} refers to ${name}, which isn't in the same folder`);
            }
            if (files.some((f) => f.name === name)) {
                continue;
            }
            onStatus(`Downloading ${name} (${i + 1}/${names.length})…`);
            onProgress(0);
            try {
                files.push({ name, data: await fetchWithProgress(new URL(encodeURIComponent(name), romUrl), onProgress) });
            } catch (err) {
                throw new Error(`${name} (from ${romFileName}): ${errorMessage(err)}`);
            }
        }
        disc = cdFromFiles(files, 'its folder');
    } else if (ext === 'zip') {
        disc = cdFromFiles(await fetchAndUnzip(romUrl, romFileName, onStatus, onProgress), romFileName);
    } else {
        onStatus(`Downloading ${romFileName}…`);
        disc = { launch: romFileName, files: [{ name: romFileName, data: await fetchWithProgress(romUrl, onProgress) }] };
    }
    // The tracks come after the cue sheet; hash the first one
    const tracks = disc.files.length > 1 ? disc.files.slice(1) : disc.files;
    return {
        // Nostalgist only gets an empty stand-in under the right name, so it launches it;
        // the real files are written before the core starts (writeContent)
        rom: { fileName: disc.launch, fileContent: new Blob([]) },
        files: disc.files,
        hash: await cdHash(tracks),
    };
}

/* ---------- BIOS ---------- */

// File names in a folder, from its HTML listing (any index page that links its files)
async function listFolder(url: URL): Promise<string[]> {
    const res = await fetch(url, { credentials: 'same-origin' });
    if (res.status === 404) {
        return [];
    }
    if (!res.ok) {
        throw new Error(`HTTP ${res.status}`);
    }
    const doc = new DOMParser().parseFromString(await res.text(), 'text/html');
    const names = new Set<string>();
    for (const a of doc.querySelectorAll('a[href]')) {
        let u: URL;
        try {
            u = new URL(a.getAttribute('href') ?? '', url);
        } catch {
            continue;
        }
        if (u.origin !== url.origin || u.search || u.pathname.endsWith('/')) {
            continue;
        }
        const slash = u.pathname.lastIndexOf('/') + 1;
        if (u.pathname.substring(0, slash) === url.pathname) {
            try {
                names.add(decodeURIComponent(u.pathname.substring(slash)));
            } catch {
                // not a valid name, skip
            }
        }
    }
    return [...names];
}

function findBiosFile(spec: BiosSpec, names: string[]): string | null {
    const exact = names.find((n) => n.toLowerCase() === spec.file.toLowerCase());
    if (exact) {
        return exact;
    }
    const dumps = names
        .filter((n) => !/\.(zip|7z|rar|txt|nfo|dat|xml|py|exe)$/i.test(n))
        .sort()
        .reverse(); // the latest revision first
    for (const re of spec.match) {
        const hit = dumps.find((n) => re.test(n.replace(/^\[BIOS\]\s*/i, '')));
        if (hit) {
            return hit;
        }
    }
    return null;
}

function gameRegions(gameName: string): Set<Region> {
    const out = new Set<Region>();
    for (const [, group] of gameName.matchAll(/\(([^)]*)\)/g)) {
        for (const tag of (group ?? '').split(',')) {
            const region = REGION_TAGS[tag.trim().toLowerCase()];
            if (region) {
                out.add(region);
            }
        }
    }
    return out;
}

function prettyPath(url: URL): string {
    try {
        return decodeURIComponent(url.pathname);
    } catch {
        return url.pathname;
    }
}

// -> [{ fileName, fileContent }] for Nostalgist's `bios`. Throws MissingBiosError with
// what to put where if a needed file isn't there.
async function loadBios(systemId: string, gameName: string, biosUrl: URL | null, onStatus: OnStatus): Promise<NostalgistFile[]> {
    const spec = Object.hasOwn(BIOS, systemId) ? BIOS[systemId] : undefined;
    if (!spec) {
        return [];
    }
    let needed = spec.files;
    if (spec.byRegion) {
        const regions = gameRegions(gameName);
        const ours = spec.files.filter((f) => f.region !== undefined && regions.has(f.region));
        if (ours.length) {
            needed = ours;
        }
    }
    if (!biosUrl) {
        if (spec.optional) {
            return [];
        }
        throw new MissingBiosError(`This game needs the ${needed[0]?.what ?? 'BIOS'}. Open it from the NAS listing again, so the player knows where the BIOS folder is.`);
    }

    onStatus('Looking for the BIOS…');
    let names: string[];
    try {
        names = await listFolder(biosUrl);
    } catch (err) {
        throw new Error(`Couldn't read the BIOS folder ${prettyPath(biosUrl)}: ${errorMessage(err)}`);
    }
    const found: { spec: BiosSpec; name: string }[] = [];
    for (const f of spec.files) {
        const name = findBiosFile(f, names);
        if (name) {
            found.push({ spec: f, name });
        }
    }
    const want = needed[0];
    if (!spec.optional && want && !found.some((f) => needed.includes(f.spec))) {
        throw new MissingBiosError(`This game needs the ${want.what}. Put it into ${prettyPath(biosUrl)} as ${want.file}.`);
    }

    const out: NostalgistFile[] = [];
    for (const f of found) {
        onStatus(`Downloading ${f.name}…`);
        try {
            const data = await fetchWithProgress(new URL(encodeURIComponent(f.name), biosUrl), () => {});
            out.push({ fileName: f.spec.file, fileContent: new Blob([data]) });
        } catch (err) {
            throw new Error(`Couldn't load the BIOS ${f.name}: ${errorMessage(err)}`);
        }
    }
    return out;
}

/* ---------- Amiga: Kickstart ROMs and multi-disk games ---------- */

// PUAE picks the model from tags in the game's path (Automatic model; libretro-core.c
// retro_load_game), and loads the model's Kickstart from its system folder by these
// names. The SHA-1s are from its ROM table (rommgr.c): Kickstarts are found by content,
// so whatever the files are called (kick13.rom, "Kickstart v1.3 rev 34.5 ...").
interface Kickstart {
    file: string;
    what: string;
    sha1: string[];
}

const KICKSTARTS: Kickstart[] = [
    { file: 'kick33180.A500', what: 'Kickstart 1.2 (33.180)', sha1: ['11f9e62cf299f72184835b7b2a70a16333fc0d88'] },
    { file: 'kick34005.A500', what: 'Kickstart 1.3 (34.005, A500)', sha1: ['891e9a547772fe0c6c19b610baf8bc4ea7fcb785'] },
    { file: 'kick37175.A500', what: 'Kickstart 2.04 (37.175, A500+)', sha1: ['c5839f5cb98a7a8947065c3ed2f14f5f42e334a1'] },
    { file: 'kick40063.A600', what: 'Kickstart 3.1 (40.063, A600)', sha1: ['3b7f1493b27e212830f989f26ca76c02049f09ca'] },
    { file: 'kick40068.A1200', what: 'Kickstart 3.1 (40.068, A1200)', sha1: ['e21545723fe8374e91342617604f1b3d703094f1'] },
];

// The Kickstart the game's model needs, as PUAE picks the model; fallback: one that
// stands in for it if it's missing
function amigaKickstart(gameName: string): { want: string; fallback?: string } {
    const has = (re: RegExp) => re.test(gameName);
    if (has(/\((A1200(OG|NF)?|A40[34]0|0[34]0)\)/) || has(/AGA|AmigaCD|CD32/)) {
        // The A600's 3.1 runs most AGA games too
        return { want: 'kick40068.A1200', fallback: 'kick40063.A600' };
    }
    if (has(/\((A600(OG|NF)?)\)/) || (!has(/\(A500(OG|ECS)?\)|\(512KB?\)/) && has(/ECS/))) {
        return { want: 'kick40063.A600' };
    }
    if (has(/\(A500(\+|PLUS)\)/)) {
        return { want: 'kick37175.A500' };
    }
    return { want: 'kick34005.A500' };
}

// Files in a folder listing that may be Kickstart ROMs (each one is downloaded and
// hashed): likely names first, as a shared BIOS folder holds other systems' .bin/.rom
const KICKSTART_LIKELY = /kick|amiga|\.a(500|600|1200)$/i;
const KICKSTART_MAYBE = /\.(rom|bin)$/i;
const MAX_KICKSTART_CANDIDATES = 8; // per folder
const KICKSTART_MAX_SIZE = 512 * 1024;

// The file's bytes if it's at most `max` bytes, else null (stops downloading past it)
async function fetchSmall(url: URL, max: number): Promise<Uint8Array<ArrayBuffer> | null> {
    const res = await fetch(url, { credentials: 'same-origin' });
    if (!res.ok || Number(res.headers.get('Content-Length') || 0) > max) {
        res.body?.cancel().catch(() => {});
        return null;
    }
    if (!res.body) {
        return new Uint8Array(await res.arrayBuffer());
    }
    const reader = res.body.getReader();
    const out = new Uint8Array(max);
    let got = 0;
    for (;;) {
        const { done, value } = await reader.read();
        if (done) {
            return out.slice(0, got);
        }
        if (got + value.length > max) {
            reader.cancel().catch(() => {});
            return null;
        }
        out.set(value, got);
        got += value.length;
    }
}

// -> Nostalgist `bios` entries for every Kickstart found, under PUAE's names. Looks in the
// BIOS folder foxindex passed, the folder above it (the system's folder: /Roms/Amiga/BIOS/
// -> /Roms/Amiga/) and the game's own folder.
async function loadKickstarts(gameName: string, biosUrl: URL | null, romUrl: URL, onStatus: OnStatus): Promise<NostalgistFile[]> {
    const need = amigaKickstart(gameName);
    const folders: URL[] = [];
    for (const u of [biosUrl, biosUrl && new URL('..', biosUrl), new URL('.', romUrl)]) {
        if (u && !folders.some((f) => f.href === u.href)) {
            folders.push(u);
        }
    }
    onStatus('Looking for the Kickstart…');
    const candidates: URL[] = [];
    for (const folder of folders) {
        let names: string[];
        try {
            names = await listFolder(folder);
        } catch {
            continue; // e.g. a folder we may not list
        }
        names = names.filter((n) => !DISK_EXTS.includes(fileExt(n)));
        const likely = names.filter((n) => KICKSTART_LIKELY.test(n)).sort();
        const maybe = names.filter((n) => !KICKSTART_LIKELY.test(n) && KICKSTART_MAYBE.test(n)).sort();
        for (const name of [...likely, ...maybe].slice(0, MAX_KICKSTART_CANDIDATES)) {
            candidates.push(new URL(encodeURIComponent(name), folder));
        }
    }

    const found = new Map<string, Uint8Array<ArrayBuffer>>(); // PUAE file name -> data
    for (const url of candidates) {
        if (found.has(need.want)) {
            break;
        }
        let data: Uint8Array<ArrayBuffer> | null;
        try {
            // Kickstarts are 256 or 512 KB: don't download anything bigger
            data = await fetchSmall(url, KICKSTART_MAX_SIZE);
        } catch {
            continue;
        }
        if (!data || (data.length !== 262144 && data.length !== 524288)) {
            continue;
        }
        // A 256 KB ROM is often dumped twice over into 512 KB
        const half = data.subarray(0, 262144);
        const doubled = data.length === 524288 && half.every((b, i) => b === data[262144 + i]);
        const hashes = [await sha1Hex(data), ...(doubled ? [await sha1Hex(half)] : [])];
        const ks = KICKSTARTS.find((k) => k.sha1.some((h) => hashes.includes(h)));
        if (ks && !found.has(ks.file)) {
            found.set(ks.file, doubled ? half.slice() : data);
        }
    }

    if (!found.has(need.want)) {
        const fallback = need.fallback ? found.get(need.fallback) : undefined;
        if (fallback) {
            found.set(need.want, fallback);
        } else {
            const what = KICKSTARTS.find((k) => k.file === need.want)?.what ?? need.want;
            const folder = folders.length > 1 ? folders[1] : folders[0];
            const where = folder ? prettyPath(folder) : 'the BIOS folder';
            throw new MissingBiosError(`This game needs ${what}. Put it into ${where} (any file name ending in .rom).`);
        }
    }
    return [...found].map(([fileName, data]) => ({ fileName, fileContent: new Blob([data]) }));
}

// Disk N of a game on several floppies; matches foxindex's roms.rs (DISK_NUMBER, diskOf)
const DISK_NUMBER = /(?:\(\s*disk\s*(\d+)(?:\s*of\s*\d+)?[^)]*\)|[\s_-]disk[\s_-]*(\d+))/i;
const DISK_EXTS = ['adf', 'adz', 'dms', 'ipf'];
// Most a zip of floppies may unpack to
const MAX_FLOPPY_ZIP = 64 * 1024 * 1024;
// PUAE's disk control holds at most this many (libretro-dc.h DC_MAX_SIZE)
const MAX_DISKS = 20;

// The set a disk belongs to (its name without the disk tag and extension), its number
// and the game's name; a name without a tag is disk 1 of its own name's set
function diskOf(fileName: string): { key: string; number: number; base: string } {
    const dot = fileName.lastIndexOf('.');
    const stem = dot > 0 ? fileName.substring(0, dot) : fileName;
    const m = DISK_NUMBER.exec(stem);
    if (!m) {
        return { key: `${stem.trim().toLowerCase()}\0`, number: 1, base: stem.trim() };
    }
    const before = stem.substring(0, m.index).trim();
    const after = stem.substring(m.index + m[0].length).trim();
    return {
        key: `${before}\0${after}`.toLowerCase(),
        number: parseInt(m[1] || m[2] || '1', 10),
        base: `${before} ${after}`.trim(),
    };
}

// A floppy game: the disk, or every disk of its set from the same folder, in an m3u.
// PUAE puts up to four into drives DF0-DF3 (Floppy MultiDrive), and the toolbar's disk
// menu swaps DF0 (disks).
async function loadFloppies(romUrl: URL, romFileName: string, onStatus: OnStatus, onProgress: OnProgress): Promise<Omit<Game, 'bios'>> {
    if (!safeName(romFileName)) {
        throw new Error(`${romFileName} is not a file name`);
    }
    const zipped = fileExt(romFileName) === 'zip';
    const disks = zipped
        ? await floppiesFromZip(romUrl, romFileName, onStatus, onProgress)
        : await floppiesFromFolder(romUrl, romFileName, onStatus, onProgress);

    // The set's first disk: saves are the same whichever disk was clicked
    const first = disks[0];
    if (!first) {
        throw new Error(`there is no disk in ${romFileName}`);
    }
    const hash = await sha1Hex(first.data);
    if (disks.length === 1) {
        return { rom: { fileName: first.name, fileContent: new Blob([first.data]) }, files: [], disks: [], hash };
    }
    // Named after the game, so PUAE still sees its tags (AGA, ...)
    const base = zipped ? romFileName.substring(0, romFileName.length - 4) : diskOf(romFileName).base;
    const m3u = `${base.replace(/[/\\]/g, '_') || 'disks'}.m3u`;
    return {
        // Nostalgist takes an m3u as [the m3u, its first disk] (and would load the others
        // only when asked to switch); PUAE puts them into drives at boot, so the others
        // are written before it starts (writeContent)
        rom: [
            { fileName: m3u, fileContent: new Blob([disks.map((d) => d.name).join('\n') + '\n']) },
            { fileName: first.name, fileContent: new Blob([first.data]) },
        ],
        files: disks.slice(1).map(({ name, data }) => ({ name, data })),
        disks: disks.map(({ name, number }) => ({ name, number })),
        hash,
    };
}

// The disk, or every disk of its set from the same folder -> [{ name, number, data }]
async function floppiesFromFolder(romUrl: URL, romFileName: string, onStatus: OnStatus, onProgress: OnProgress): Promise<(Disk & ContentFile)[]> {
    const set = DISK_EXTS.includes(fileExt(romFileName)) ? diskOf(romFileName) : null;
    let disks: Disk[] = [{ name: romFileName, number: set?.number || 1 }];
    if (set) {
        let listing: string[] = [];
        try {
            listing = await listFolder(new URL('.', romUrl));
        } catch {
            // play the one disk
        }
        const byNumber = new Map([[set.number, romFileName]]);
        for (const name of listing) {
            const other = DISK_EXTS.includes(fileExt(name)) && safeName(name) ? diskOf(name) : null;
            if (other && other.key === set.key && !byNumber.has(other.number)) {
                byNumber.set(other.number, name);
            }
        }
        disks = [...byNumber].sort((a, b) => a[0] - b[0]).map(([number, name]) => ({ name, number }));
        if (disks.length > MAX_DISKS) {
            throw new Error(`it has ${disks.length} disks, more than the emulator takes (${MAX_DISKS})`);
        }
    }
    const out: (Disk & ContentFile)[] = [];
    for (const [i, disk] of disks.entries()) {
        onStatus(disks.length > 1 ? `Downloading ${disk.name} (${i + 1}/${disks.length})…` : `Downloading ${disk.name}…`);
        onProgress(0);
        const url = disk.name === romFileName ? romUrl : new URL(encodeURIComponent(disk.name), romUrl);
        try {
            out.push({ ...disk, data: await fetchWithProgress(url, onProgress) });
        } catch (err) {
            throw new Error(`${disk.name}: ${errorMessage(err)}`);
        }
    }
    return out;
}

// The floppies in a zip (No-Intro's: "Game (Europe) (Disk 1).ipf", ...), in disk order
async function floppiesFromZip(romUrl: URL, romFileName: string, onStatus: OnStatus, onProgress: OnProgress): Promise<(Disk & ContentFile)[]> {
    onStatus(`Downloading ${romFileName}…`);
    const zip = await fetchWithProgress(romUrl, onProgress);
    const entries = zipEntries(zip).filter((e) => safeName(e.name) && DISK_EXTS.includes(fileExt(e.name)));
    if (!entries.length) {
        throw new Error(`there is no disk image (${DISK_EXTS.join(', ')}) in ${romFileName}`);
    }
    if (entries.length > MAX_DISKS) {
        throw new Error(`it has ${entries.length} disks, more than the emulator takes (${MAX_DISKS})`);
    }
    if (entries.reduce((sum, e) => sum + e.size, 0) > MAX_FLOPPY_ZIP) {
        throw new Error(`${romFileName} unpacks to more than ${MAX_FLOPPY_ZIP / 1048576} MB, too much for floppies`);
    }
    const disks = entries
        .map((e) => ({ entry: e, name: e.name, number: diskOf(e.name).number }))
        .sort((a, b) => a.number - b.number || (a.name < b.name ? -1 : 1));
    onStatus(`Unpacking ${romFileName}…`);
    const out: (Disk & ContentFile)[] = [];
    for (const disk of disks) {
        out.push({ name: disk.name, number: disk.number, data: (await zipExtract(zip, disk.entry)).data });
    }
    return out;
}

/* ---------- Entry point ---------- */

// -> { rom: Nostalgist rom, files: CD files to write (writeContent), bios, hash }
export interface LoadGameOptions {
    systemId: string;
    romUrl: URL;
    romFileName: string;
    gameName: string;
    biosUrl: URL | null;
    onStatus: OnStatus;
    onProgress: OnProgress;
}

export async function loadGame({ systemId, romUrl, romFileName, gameName, biosUrl, onStatus, onProgress }: LoadGameOptions): Promise<Game> {
    if (systemId === 'amiga') {
        const bios = await loadKickstarts(romFileName, biosUrl, romUrl, onStatus);
        return { ...(await loadFloppies(romUrl, romFileName, onStatus, onProgress)), bios };
    }
    // The BIOS first: if it's missing, say so before downloading a whole CD
    const bios = await loadBios(systemId, gameName, biosUrl, onStatus);
    if (CD_SYSTEMS.includes(systemId)) {
        const cd = await loadCd(romUrl, romFileName, onStatus, onProgress);
        return { ...cd, bios };
    }
    onStatus(`Downloading ${romFileName}…`);
    const rom = await fetchWithProgress(romUrl, onProgress);
    return {
        rom: { fileName: romFileName, fileContent: new Blob([rom]) },
        files: [],
        bios,
        hash: await sha1Hex(rom),
    };
}

// For Nostalgist's beforeLaunch: put the CD files next to the stand-in it wrote. canOwn
// hands the buffers to the file system as they are, without copying them.
export function writeContent(nostalgist: Nostalgist, files: ContentFile[]): void {
    const FS: EmscriptenFS = nostalgist.getEmscriptenFS();
    for (const f of files) {
        FS.writeFile(`${CONTENT_DIR}/${f.name}`, f.data, { canOwn: true });
    }
}
