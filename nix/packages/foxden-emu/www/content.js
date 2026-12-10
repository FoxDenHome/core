// Loads what a game needs before the core starts: the ROM (or a CD image: a cue sheet
// and its tracks, a CHD, or a zip of either) and the BIOS files from the NAS.
//
// BIOS files: jsindex passes the nearest "BIOS" folder above the ROM (&bios=, or where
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

// file: the name the core looks for in its system folder, what: how to call it in the UI,
// match: what a dump of it is called (tried in order, after `file` itself; a leading
// "[BIOS] " is ignored), region: for byRegion, which games need it.
// optional: the core runs without it (Lynx: Handy emulates the boot ROM).
const BIOS = {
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
const REGION_TAGS = {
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

async function sha1Hex(buffer) {
    const digest = await crypto.subtle.digest('SHA-1', buffer);
    return Array.from(new Uint8Array(digest), (b) => b.toString(16).padStart(2, '0')).join('');
}

function fileExt(name) {
    const idx = name.lastIndexOf('.');
    return idx > 0 ? name.substring(idx + 1).toLowerCase() : '';
}

// A file name from a cue sheet or zip must stay in its folder
function safeName(name) {
    return !!name && name !== '.' && name !== '..' && !/[/\\\0]/.test(name);
}

/* ---------- Zip (stored or deflated, no zip64) ---------- */

async function inflateRaw(data, size) {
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
function zipEntries(zip) {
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
    const entries = [];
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

async function zipExtract(zip, entry) {
    const data = zip.subarray(entry.start, entry.start + entry.compSize);
    return { name: entry.name, data: entry.method === 0 ? data.slice() : await inflateRaw(data, entry.size) };
}

// A CD from a zip: its .cue and the tracks that names, else its .chd. Only those are
// unpacked (a zip may hold more), and only if they fit in MAX_UNZIPPED as declared.
async function cdFromZip(zip, zipName, onStatus) {
    const entries = zipEntries(zip).filter((e) => safeName(e.name));
    const find = (name) => entries.find((e) => e.name === name);
    let wanted;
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
    const files = [];
    for (const e of wanted) {
        files.push(await zipExtract(zip, e));
    }
    return files;
}

// Separate, so nothing holds on to the zip once it is unpacked
async function fetchAndUnzip(url, fileName, onStatus, onProgress) {
    onStatus(`Downloading ${fileName}…`);
    const zip = await fetchWithProgress(url, onProgress);
    return cdFromZip(zip, fileName, onStatus);
}

/* ---------- CD images ---------- */

// The files a cue sheet refers to, in order
function cueFiles(text) {
    const out = [];
    for (const line of text.split(/\r?\n/)) {
        const m = /^\s*FILE\s+(?:"([^"]*)"|(\S+))/i.exec(line);
        if (m) {
            out.push(m[1] ?? m[2]);
        }
    }
    return out;
}

// Saves are keyed by this instead of the whole image's hash: hashing 700 MB takes a
// while (and the whole image in one buffer). The start of the first file (the data
// track: header, region, serial) plus every file's size tells games apart, and
// renaming the files keeps it.
async function cdHash(files) {
    const head = files[0].data.subarray(0, 1024 * 1024);
    const sizes = new TextEncoder().encode(files.map((f) => f.data.length).join(','));
    const buf = new Uint8Array(head.length + sizes.length);
    buf.set(head);
    buf.set(sizes, head.length);
    return `cd:${await sha1Hex(buf)}`;
}

// -> { launch: file name, files: [{ name, data }] in launch order (the launched one first) }
function cdFromFiles(files, what) {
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

async function loadCd(romUrl, romFileName, onStatus, onProgress) {
    const ext = fileExt(romFileName);
    let disc;
    if (ext === 'cue') {
        onStatus(`Downloading ${romFileName}…`);
        const cue = { name: romFileName, data: await fetchWithProgress(romUrl, onProgress) };
        const names = cueFiles(new TextDecoder().decode(cue.data));
        if (!names.length) {
            throw new Error(`${romFileName} has no tracks`);
        }
        const files = [cue];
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
                throw new Error(`${name} (from ${romFileName}): ${err.message}`);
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
async function listFolder(url) {
    const res = await fetch(url, { credentials: 'same-origin' });
    if (res.status === 404) {
        return [];
    }
    if (!res.ok) {
        throw new Error(`HTTP ${res.status}`);
    }
    const doc = new DOMParser().parseFromString(await res.text(), 'text/html');
    const names = new Set();
    for (const a of doc.querySelectorAll('a[href]')) {
        let u;
        try {
            u = new URL(a.getAttribute('href'), url);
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

function findBiosFile(spec, names) {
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

function gameRegions(gameName) {
    const out = new Set();
    for (const [, group] of gameName.matchAll(/\(([^)]*)\)/g)) {
        for (const tag of group.split(',')) {
            const region = REGION_TAGS[tag.trim().toLowerCase()];
            if (region) {
                out.add(region);
            }
        }
    }
    return out;
}

function prettyPath(url) {
    try {
        return decodeURIComponent(url.pathname);
    } catch {
        return url.pathname;
    }
}

// -> [{ fileName, fileContent }] for Nostalgist's `bios`. Throws MissingBiosError with
// what to put where if a needed file isn't there.
async function loadBios(systemId, gameName, biosUrl, onStatus) {
    const spec = BIOS[systemId];
    if (!spec) {
        return [];
    }
    let needed = spec.files;
    if (spec.byRegion) {
        const regions = gameRegions(gameName);
        const ours = spec.files.filter((f) => regions.has(f.region));
        if (ours.length) {
            needed = ours;
        }
    }
    if (!biosUrl) {
        if (spec.optional) {
            return [];
        }
        throw new MissingBiosError(`This game needs the ${needed[0].what}. Open it from the NAS listing again, so the player knows where the BIOS folder is.`);
    }

    onStatus('Looking for the BIOS…');
    let names;
    try {
        names = await listFolder(biosUrl);
    } catch (err) {
        throw new Error(`Couldn't read the BIOS folder ${prettyPath(biosUrl)}: ${err.message}`);
    }
    const found = spec.files
        .map((f) => ({ spec: f, name: findBiosFile(f, names) }))
        .filter((f) => f.name);
    if (!spec.optional && !found.some((f) => needed.includes(f.spec))) {
        const want = needed[0];
        throw new MissingBiosError(`This game needs the ${want.what}. Put it into ${prettyPath(biosUrl)} as ${want.file}.`);
    }

    const out = [];
    for (const f of found) {
        onStatus(`Downloading ${f.name}…`);
        try {
            const data = await fetchWithProgress(new URL(encodeURIComponent(f.name), biosUrl), () => {});
            out.push({ fileName: f.spec.file, fileContent: new Blob([data]) });
        } catch (err) {
            throw new Error(`Couldn't load the BIOS ${f.name}: ${err.message}`);
        }
    }
    return out;
}

/* ---------- Entry point ---------- */

// -> { rom: Nostalgist rom, files: CD files to write (writeContent), bios, hash }
export async function loadGame({ systemId, romUrl, romFileName, gameName, biosUrl, onStatus, onProgress }) {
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
export function writeContent(nostalgist, files) {
    const FS = nostalgist.getEmscriptenFS();
    for (const f of files) {
        FS.writeFile(`${CONTENT_DIR}/${f.name}`, f.data, { canOwn: true });
    }
}
