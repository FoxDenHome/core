// Pure module (no njs imports) so it can be tested in plain node.
// njs only supports default exports and imports: use it as roms.romSystem(...).
// Maps a file to the emulator system that plays it, see foxden-emu.

// Extensions that only ever mean a ROM
const EXT_SYSTEMS: Record<string, string[]> = {
  nes: ['nes', 'unf', 'unif'],
  snes: ['sfc', 'smc'],
  mastersystem: ['sms'],
  gamegear: ['gg'],
  '32x': ['32x'],
  gb: ['gb'],
  gbc: ['gbc'],
  gba: ['gba'],
  pce: ['pce'],
  ngp: ['ngp', 'ngc'],
  wswan: ['wsc'],
  fds: ['fds'],
  lynx: ['lnx'],
  coleco: ['col'],
  atari2600: ['a26'],
  atari7800: ['a78'],
  amiga: ['adf', 'adz', 'dms'],
};

// Extensions that are also something else (README.md, Visual Basic's .vb, ...):
// a ROM only if the directory names one of these systems. null: any system.
// CD systems (CD_SYSTEMS) take only cue sheets, CHDs and zips of those, never a
// track .bin.
const AMBIGUOUS_EXTS: Record<string, string[] | null> = {
  zip: null,
  bin: null,
  cue: ['megacd', 'pcecd'],
  chd: ['megacd', 'pcecd'],
  md: ['megadrive'],
  gen: ['megadrive'],
  smd: ['megadrive'],
  swc: ['snes'],
  fig: ['snes'],
  sg: ['sg1000'],
  ws: ['wswan'],
  vec: ['vectrex'],
  vb: ['virtualboy'],
};

// Short names for the grid tile's badge
const SYSTEM_LABELS: Record<string, string> = {
  nes: 'NES',
  snes: 'SNES',
  megadrive: 'MD',
  mastersystem: 'SMS',
  gamegear: 'GG',
  sg1000: 'SG-1000',
  '32x': '32X',
  gb: 'GB',
  gbc: 'GBC',
  gba: 'GBA',
  pce: 'PCE',
  ngp: 'NGP',
  wswan: 'WS',
  vectrex: 'Vectrex',
  virtualboy: 'VB',
  megacd: 'MCD',
  pcecd: 'PCE-CD',
  fds: 'FDS',
  lynx: 'Lynx',
  coleco: 'Coleco',
  atari2600: '2600',
  atari7800: '7800',
  amiga: 'Amiga',
};

const CD_SYSTEMS = ['megacd', 'pcecd'];
const CD_EXTS = ['cue', 'chd', 'zip'];

// Systems whose player looks for a BIOS: their Play link carries the BIOS folder (biosDir)
const BIOS_SYSTEMS = ['megacd', 'pcecd', 'fds', 'lynx', 'coleco', 'amiga'];

// Disk N of a game on several floppies ("(Disk 2 of 3)", "_Disk2"). The player loads
// every disk of the set from disk 1, so the others get no Play link (isLaterDisk).
// Same as the player's (foxden-emu content.js).
const DISK_NUMBER = /(?:\(\s*disk\s*(\d+)(?:\s*of\s*\d+)?[^)]*\)|[\s_-]disk[\s_-]*(\d+))/i;
const MULTI_DISK_SYSTEMS = ['amiga'];

// Systems whose zips the player can't use: No-Intro's Amiga zips hold IPFs, which it
// can't read
const NO_ZIP_SYSTEMS = ['amiga'];

// Directory names (normalized) that say which system the ROMs in them are for. No
// short ones that are also ordinary folder names (md, vb, ws, gg, ...): any ancestor counts.
const DIR_SYSTEMS: Record<string, string[]> = {
  nes: ['nes', 'famicom', 'nintendoentertainmentsystem'],
  snes: ['snes', 'superfamicom', 'supernintendo'],
  megadrive: ['genesis', 'megadrive', 'segagenesis', 'segamegadrive'],
  mastersystem: ['sms', 'mastersystem', 'segamastersystem'],
  gamegear: ['gamegear', 'segagamegear'],
  sg1000: ['sg1000'],
  '32x': ['32x', 's32x', 'sega32x'],
  gb: ['gb', 'gameboy'],
  gbc: ['gbc', 'gameboycolor'],
  gba: ['gba', 'gameboyadvance'],
  pce: ['pce', 'pcengine', 'tg16', 'turbografx16', 'turbografx'],
  ngp: ['ngp', 'ngpc', 'neogeopocket', 'neogeopocketcolor'],
  wswan: ['wonderswan', 'wonderswancolor'],
  vectrex: ['vectrex'],
  virtualboy: ['virtualboy'],
  megacd: ['megacd', 'segacd', 'segamegacd'],
  pcecd: ['pcecd', 'pcenginecd', 'pcenginecdrom', 'tgcd', 'turbografxcd', 'turbografx16cd'],
  fds: ['fds', 'famicomdisksystem'],
  lynx: ['lynx', 'atarilynx'],
  coleco: ['coleco', 'colecovision'],
  atari2600: ['atari2600', 'a2600'],
  atari7800: ['atari7800', 'a7800'],
  amiga: ['amiga', 'commodoreamiga'],
};

function invert(table: Record<string, string[]>): Record<string, string> {
  const out: Record<string, string> = {};
  for (const system of Object.keys(table)) {
    for (const key of table[system]) {
      out[key] = system;
    }
  }
  return out;
}

const BY_EXT = invert(EXT_SYSTEMS);
const BY_DIR = invert(DIR_SYSTEMS);

function normalizeDir(name: string): string {
  return name.toLowerCase().replace(/[^a-z0-9]/g, '');
}

function splitDirs(dirPath: string): string[] {
  return dirPath.split('/').map(normalizeDir).filter((d) => !!d);
}

// dirPath: decoded directory path of the file ("/games/Roms/NES/All/S/"), fileName: decoded name
function romSystem(dirPath: string, fileName: string): string | null {
  const dirs = splitDirs(dirPath);
  if (dirs.indexOf('bios') !== -1) {
    return null;
  }
  const idx = fileName.lastIndexOf('.');
  const ext = idx > 0 ? fileName.substring(idx + 1).toLowerCase() : '';
  if (Object.prototype.hasOwnProperty.call(BY_EXT, ext)) {
    return BY_EXT[ext];
  }
  if (!Object.prototype.hasOwnProperty.call(AMBIGUOUS_EXTS, ext)) {
    return null;
  }
  const allowed = AMBIGUOUS_EXTS[ext];
  for (let i = dirs.length - 1; i >= 0; i--) {
    if (Object.prototype.hasOwnProperty.call(BY_DIR, dirs[i])) {
      const system = BY_DIR[dirs[i]];
      if (CD_SYSTEMS.indexOf(system) !== -1 && CD_EXTS.indexOf(ext) === -1) {
        return null; // a track of a cue sheet
      }
      if (ext === 'zip' && NO_ZIP_SYSTEMS.indexOf(system) !== -1) {
        return null;
      }
      return !allowed || allowed.indexOf(system) !== -1 ? system : null;
    }
  }
  return null;
}

// The set a disk belongs to (its name without the disk tag and extension) and its
// number; a name without a tag is disk 1 of its own name's set
function diskOf(fileName: string): { key: string, number: number } {
  const dot = fileName.lastIndexOf('.');
  const stem = dot > 0 ? fileName.substring(0, dot) : fileName;
  const m = DISK_NUMBER.exec(stem);
  if (!m) {
    return { key: `${stem.trim().toLowerCase()}\0`, number: 1 };
  }
  const before = stem.substring(0, m.index).trim();
  const after = stem.substring(m.index + m[0].length).trim();
  return { key: `${before}\0${after}`.toLowerCase(), number: parseInt(m[1] || m[2], 10) };
}

// The sets whose disk 1 is among a folder's file names
function firstDisks(names: string[]): Record<string, boolean> {
  const out: Record<string, boolean> = {};
  for (const name of names) {
    const ext = name.substring(name.lastIndexOf('.') + 1).toLowerCase();
    if (MULTI_DISK_SYSTEMS.indexOf(BY_EXT[ext]) !== -1) {
      const disk = diskOf(name);
      if (disk.number === 1) {
        out[disk.key] = true;
      }
    }
  }
  return out;
}

// Disk 2+ of a set whose disk 1 is in the same folder (first: firstDisks of the folder)
function isLaterDisk(system: string, fileName: string, first: Record<string, boolean>): boolean {
  if (MULTI_DISK_SYSTEMS.indexOf(system) === -1) {
    return false;
  }
  const disk = diskOf(fileName);
  return disk.number > 1 && Object.prototype.hasOwnProperty.call(first, disk.key);
}

function needsBios(system: string): boolean {
  return BIOS_SYSTEMS.indexOf(system) !== -1;
}

// Where to tell the user to put a missing BIOS, when no ancestor has a BIOS folder yet:
// "<the system's folder>/BIOS/", or "<dirPath>BIOS/" if no ancestor names the system.
function defaultBiosDir(dirPath: string, system: string): string {
  const parts = dirPath.split('/');
  for (let i = parts.length - 1; i >= 0; i--) {
    const d = normalizeDir(parts[i]);
    if (d && d !== 'bios' && BY_DIR[d] === system) {
      return `${parts.slice(0, i + 1).join('/')}/BIOS/`;
    }
  }
  return `${dirPath.replace(/\/*$/, '')}/BIOS/`;
}

export default { romSystem, firstDisks, isLaterDisk, needsBios, defaultBiosDir, SYSTEM_LABELS };
