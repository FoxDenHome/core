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
};

// Extensions that are also something else (README.md, Visual Basic's .vb, ...):
// a ROM only if the directory names one of these systems. null: any system.
const AMBIGUOUS_EXTS: Record<string, string[] | null> = {
  zip: null,
  bin: null,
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
};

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

// dirPath: decoded directory path of the file ("/games/Roms/NES/All/S/"), fileName: decoded name
function romSystem(dirPath: string, fileName: string): string | null {
  const dirs = dirPath.split('/').map(normalizeDir).filter((d) => !!d);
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
      return !allowed || allowed.indexOf(system) !== -1 ? system : null;
    }
  }
  return null;
}

export default { romSystem, SYSTEM_LABELS };
