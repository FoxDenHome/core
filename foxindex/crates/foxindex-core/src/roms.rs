//! Which emulator system plays a file, for the Play links (see foxden-emu, whose ids these
//! are, and nasweb's thumbnailer, which picks box art by them).

use std::collections::HashSet;
use std::hash::BuildHasher;
use std::sync::LazyLock;

use regex::Regex;

/// Extensions that only ever mean a ROM.
const EXT_SYSTEMS: &[(&str, &[&str])] = &[
    ("nes", &["nes", "unf", "unif"]),
    ("snes", &["sfc", "smc"]),
    ("mastersystem", &["sms"]),
    ("gamegear", &["gg"]),
    ("32x", &["32x"]),
    ("gb", &["gb"]),
    ("gbc", &["gbc"]),
    ("gba", &["gba"]),
    ("pce", &["pce"]),
    ("ngp", &["ngp", "ngc"]),
    ("wswan", &["wsc"]),
    ("fds", &["fds"]),
    ("lynx", &["lnx"]),
    ("coleco", &["col"]),
    ("atari2600", &["a26"]),
    ("atari7800", &["a78"]),
    ("amiga", &["adf", "adz", "dms", "ipf"]),
];

/// Extensions that are also something else (README.md, Visual Basic's .vb, ...): a ROM only
/// if the directory names one of these systems. `None`: any system. CD systems take only cue
/// sheets, CHDs and zips of those, never a track .bin.
const AMBIGUOUS_EXTS: &[(&str, Option<&[&str]>)] = &[
    ("zip", None),
    ("bin", None),
    ("cue", Some(&["megacd", "pcecd"])),
    ("chd", Some(&["megacd", "pcecd"])),
    ("md", Some(&["megadrive"])),
    ("gen", Some(&["megadrive"])),
    ("smd", Some(&["megadrive"])),
    ("swc", Some(&["snes"])),
    ("fig", Some(&["snes"])),
    ("sg", Some(&["sg1000"])),
    ("ws", Some(&["wswan"])),
    ("vec", Some(&["vectrex"])),
    ("vb", Some(&["virtualboy"])),
];

/// Short names for the grid tile's badge.
const SYSTEM_LABELS: &[(&str, &str)] = &[
    ("nes", "NES"),
    ("snes", "SNES"),
    ("megadrive", "MD"),
    ("mastersystem", "SMS"),
    ("gamegear", "GG"),
    ("sg1000", "SG-1000"),
    ("32x", "32X"),
    ("gb", "GB"),
    ("gbc", "GBC"),
    ("gba", "GBA"),
    ("pce", "PCE"),
    ("ngp", "NGP"),
    ("wswan", "WS"),
    ("vectrex", "Vectrex"),
    ("virtualboy", "VB"),
    ("megacd", "MCD"),
    ("pcecd", "PCE-CD"),
    ("fds", "FDS"),
    ("lynx", "Lynx"),
    ("coleco", "Coleco"),
    ("atari2600", "2600"),
    ("atari7800", "7800"),
    ("amiga", "Amiga"),
];

const CD_SYSTEMS: &[&str] = &["megacd", "pcecd"];
const CD_EXTS: &[&str] = &["cue", "chd", "zip"];

/// Systems whose player looks for a BIOS: their Play link says where (`bios=`).
const BIOS_SYSTEMS: &[&str] = &["megacd", "pcecd", "fds", "lynx", "coleco", "amiga"];

/// Systems whose games come on several disks, all loaded from disk 1.
const MULTI_DISK_SYSTEMS: &[&str] = &["amiga"];

/// Directory names (normalized) that say which system the ROMs in them are for. No short ones
/// that are also ordinary folder names (md, vb, ws, gg, ...): any ancestor counts.
const DIR_SYSTEMS: &[(&str, &[&str])] = &[
    ("nes", &["nes", "famicom", "nintendoentertainmentsystem"]),
    ("snes", &["snes", "superfamicom", "supernintendo"]),
    (
        "megadrive",
        &["genesis", "megadrive", "segagenesis", "segamegadrive"],
    ),
    ("mastersystem", &["sms", "mastersystem", "segamastersystem"]),
    ("gamegear", &["gamegear", "segagamegear"]),
    ("sg1000", &["sg1000"]),
    ("32x", &["32x", "s32x", "sega32x"]),
    ("gb", &["gb", "gameboy"]),
    ("gbc", &["gbc", "gameboycolor"]),
    ("gba", &["gba", "gameboyadvance"]),
    ("pce", &["pce", "pcengine", "tg16", "turbografx16", "turbografx"]),
    ("ngp", &["ngp", "ngpc", "neogeopocket", "neogeopocketcolor"]),
    ("wswan", &["wonderswan", "wonderswancolor"]),
    ("vectrex", &["vectrex"]),
    ("virtualboy", &["virtualboy"]),
    ("megacd", &["megacd", "segacd", "segamegacd"]),
    (
        "pcecd",
        &[
            "pcecd",
            "pcenginecd",
            "pcenginecdrom",
            "tgcd",
            "turbografxcd",
            "turbografx16cd",
        ],
    ),
    ("fds", &["fds", "famicomdisksystem"]),
    ("lynx", &["lynx", "atarilynx"]),
    ("coleco", &["coleco", "colecovision"]),
    ("atari2600", &["atari2600", "a2600"]),
    ("atari7800", &["atari7800", "a7800"]),
    ("amiga", &["amiga", "commodoreamiga"]),
];

/// Disk N of a game on several floppies ("(Disk 2 of 3)", "_Disk2"). The same as the
/// player's (foxden-emu src/content.ts).
static DISK_NUMBER: LazyLock<Regex> = LazyLock::new(|| {
    Regex::new(r"(?i)(?:\(\s*disk\s*([0-9]+)(?:\s*of\s*[0-9]+)?[^)]*\)|[\s_-]disk[\s_-]*([0-9]+))")
        .expect("DISK_NUMBER is a valid regex")
});

fn system_by_ext(ext: &str) -> Option<&'static str> {
    EXT_SYSTEMS
        .iter()
        .find(|(_, exts)| exts.contains(&ext))
        .map(|(system, _)| *system)
}

fn system_by_dir(dir: &str) -> Option<&'static str> {
    DIR_SYSTEMS
        .iter()
        .find(|(_, dirs)| dirs.contains(&dir))
        .map(|(system, _)| *system)
}

/// The badge of a system.
#[must_use]
pub fn label(system: &str) -> &str {
    SYSTEM_LABELS
        .iter()
        .find(|(s, _)| *s == system)
        .map_or(system, |(_, l)| l)
}

/// A file name's extension, lowercased ("" without one; a leading dot doesn't count).
#[must_use]
pub fn extension(name: &str) -> String {
    match name.rfind('.') {
        Some(idx) if idx > 0 => name[idx + 1..].to_lowercase(),
        _ => String::new(),
    }
}

fn normalize_dir(name: &str) -> String {
    name.to_lowercase()
        .chars()
        .filter(char::is_ascii_alphanumeric)
        .collect()
}

fn split_dirs(dir_path: &str) -> Vec<String> {
    dir_path
        .split('/')
        .map(normalize_dir)
        .filter(|d| !d.is_empty())
        .collect()
}

/// The system that plays `file_name` in `dir_path` (the decoded directory path of the file,
/// "/games/Roms/NES/All/S/"), if any.
#[must_use]
pub fn system(dir_path: &str, file_name: &str) -> Option<&'static str> {
    let dirs = split_dirs(dir_path);
    if dirs.iter().any(|d| d == "bios") {
        return None;
    }
    let ext = extension(file_name);
    if let Some(system) = system_by_ext(&ext) {
        return Some(system);
    }
    let allowed = AMBIGUOUS_EXTS.iter().find(|(e, _)| *e == ext)?.1;
    let system = dirs.iter().rev().find_map(|d| system_by_dir(d))?;
    if CD_SYSTEMS.contains(&system) && !CD_EXTS.contains(&ext.as_str()) {
        return None; // a track of a cue sheet
    }
    match allowed {
        Some(allowed) if !allowed.contains(&system) => None,
        _ => Some(system),
    }
}

/// The set a disk belongs to (its name without the disk tag and extension) and its number; a
/// name without a tag is disk 1 of its own name's set.
fn disk_of(file_name: &str) -> (String, u64) {
    let stem = match file_name.rfind('.') {
        Some(dot) if dot > 0 => &file_name[..dot],
        _ => file_name,
    };
    let Some(caps) = DISK_NUMBER.captures(stem) else {
        return (format!("{}\0", stem.trim().to_lowercase()), 1);
    };
    let whole = caps.get(0).expect("a match has group 0");
    let number = caps
        .get(1)
        .or_else(|| caps.get(2))
        .map_or(0, |m| m.as_str().parse().unwrap_or(u64::MAX));
    let before = stem[..whole.start()].trim();
    let after = stem[whole.end()..].trim();
    (format!("{before}\0{after}").to_lowercase(), number)
}

/// The disk sets whose disk 1 is among a folder's file names.
#[must_use]
pub fn first_disks<'a>(names: impl IntoIterator<Item = &'a str>) -> HashSet<String> {
    let mut out = HashSet::new();
    for name in names {
        let ext = name
            .rfind('.')
            .map_or(name, |idx| &name[idx + 1..])
            .to_lowercase();
        if system_by_ext(&ext).is_some_and(|s| MULTI_DISK_SYSTEMS.contains(&s)) {
            let (key, number) = disk_of(name);
            if number == 1 {
                out.insert(key);
            }
        }
    }
    out
}

/// Disk 2+ of a set whose disk 1 is in the same folder (`first`: its [`first_disks`]); those
/// get no Play link of their own.
#[must_use]
pub fn is_later_disk<S: BuildHasher>(system: &str, file_name: &str, first: &HashSet<String, S>) -> bool {
    if !MULTI_DISK_SYSTEMS.contains(&system) {
        return false;
    }
    let (key, number) = disk_of(file_name);
    number > 1 && first.contains(&key)
}

/// Whether a system's player looks for a BIOS.
#[must_use]
pub fn needs_bios(system: &str) -> bool {
    BIOS_SYSTEMS.contains(&system)
}

/// Where to tell the user to put a missing BIOS when no ancestor has a BIOS folder yet:
/// "<the system's folder>/BIOS/", or "<`dir_path`>BIOS/" if no ancestor names the system.
#[must_use]
pub fn default_bios_dir(dir_path: &[u8], system: &str) -> Vec<u8> {
    let parts: Vec<&[u8]> = dir_path.split(|&b| b == b'/').collect();
    for i in (0..parts.len()).rev() {
        let d = normalize_dir(&String::from_utf8_lossy(parts[i]));
        if !d.is_empty() && d != "bios" && system_by_dir(&d) == Some(system) {
            let mut out = parts[..=i].join(&b'/');
            out.extend_from_slice(b"/BIOS/");
            return out;
        }
    }
    let mut out = dir_path.to_vec();
    while out.last() == Some(&b'/') {
        out.pop();
    }
    out.extend_from_slice(b"/BIOS/");
    out
}

/// Every system id, for tests of the tables.
#[cfg(test)]
fn all_systems() -> impl Iterator<Item = &'static str> {
    DIR_SYSTEMS.iter().map(|(s, _)| *s)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn unambiguous_extensions_anywhere() {
        assert_eq!(system("/", "Super Mario Bros (World).nes"), Some("nes"));
        assert_eq!(system("/stuff/", "Zelda.SFC"), Some("snes"));
        assert_eq!(system("/x/", "Workbench.adf"), Some("amiga"));
        assert_eq!(system("/x/", "notes.txt"), None);
        assert_eq!(system("/x/", "noextension"), None);
        assert_eq!(system("/x/", ".nes"), None, "a leading dot is no extension");
    }

    #[test]
    fn ambiguous_extensions_need_the_folder() {
        assert_eq!(system("/docs/", "README.md"), None);
        assert_eq!(system("/Roms/Mega Drive/", "Sonic.md"), Some("megadrive"));
        assert_eq!(system("/Roms/Sega Genesis/USA/", "Sonic.gen"), Some("megadrive"));
        assert_eq!(
            system("/Roms/SNES/", "Sonic.md"),
            None,
            ".md only for the Mega Drive"
        );
        assert_eq!(system("/Roms/SNES/", "game.zip"), Some("snes"));
        assert_eq!(system("/Roms/NES/", "game.bin"), Some("nes"));
        assert_eq!(system("/Downloads/", "game.zip"), None);
        // The innermost folder that names a system wins
        assert_eq!(system("/SNES/Genesis/", "x.bin"), Some("megadrive"));
        assert_eq!(system("/Roms/Virtual Boy/", "Wario.vb"), Some("virtualboy"));
        assert_eq!(system("/src/", "Module1.vb"), None);
    }

    #[test]
    fn cd_systems_take_only_cue_chd_and_zip() {
        assert_eq!(system("/Roms/Sega CD/", "Sonic CD.cue"), Some("megacd"));
        assert_eq!(system("/Roms/Sega CD/", "Sonic CD.chd"), Some("megacd"));
        assert_eq!(system("/Roms/PC Engine CD/", "game.zip"), Some("pcecd"));
        assert_eq!(system("/Roms/Sega CD/", "Sonic CD (Track 1).bin"), None);
        assert_eq!(system("/Roms/Mega Drive/", "x.cue"), None);
    }

    #[test]
    fn nothing_under_a_bios_folder() {
        assert_eq!(system("/Roms/Lynx/BIOS/", "lynxboot.img"), None);
        assert_eq!(system("/Roms/NES/bios/", "x.nes"), None);
    }

    #[test]
    fn labels() {
        assert_eq!(label("megadrive"), "MD");
        assert_eq!(label("pcecd"), "PCE-CD");
        assert_eq!(label("unknown"), "unknown");
        for system in all_systems() {
            assert_ne!(label(system), system, "{system} has no label");
        }
    }

    #[test]
    fn tables_agree() {
        let systems: Vec<_> = all_systems().collect();
        for (system, _) in EXT_SYSTEMS {
            assert!(systems.contains(system), "{system}");
        }
        for (_, allowed) in AMBIGUOUS_EXTS {
            for system in allowed.unwrap_or_default() {
                assert!(systems.contains(system), "{system}");
            }
        }
        for system in BIOS_SYSTEMS.iter().chain(CD_SYSTEMS).chain(MULTI_DISK_SYSTEMS) {
            assert!(systems.contains(system), "{system}");
        }
    }

    #[test]
    fn disks() {
        assert_eq!(disk_of("Game (Disk 2 of 3).adf"), ("game\0".to_owned(), 2));
        assert_eq!(
            disk_of("Game (Disk 1 of 3)[cr].adf"),
            ("game\0[cr]".to_owned(), 1)
        );
        assert_eq!(disk_of("Game_Disk3.adf"), ("game\0".to_owned(), 3));
        assert_eq!(
            disk_of("Game - Disk 2 (Europe).adf"),
            ("game -\0(europe)".to_owned(), 2)
        );
        assert_eq!(disk_of("Game (Europe).adf"), ("game (europe)\0".to_owned(), 1));

        let names = [
            "Game (Disk 1 of 2).adf",
            "Game (Disk 2 of 2).adf",
            "Other (Disk 2 of 2).adf",
            "readme.txt",
        ];
        let first = first_disks(names);
        assert!(!is_later_disk("amiga", "Game (Disk 1 of 2).adf", &first));
        assert!(is_later_disk("amiga", "Game (Disk 2 of 2).adf", &first));
        // Disk 1 isn't here: disk 2 keeps its Play link
        assert!(!is_later_disk("amiga", "Other (Disk 2 of 2).adf", &first));
        // Only multi-disk systems
        assert!(!is_later_disk(
            "nes",
            "Game (Disk 2 of 2).nes",
            &first_disks(["Game (Disk 1 of 2).nes"])
        ));
    }

    #[test]
    fn bios() {
        assert!(needs_bios("megacd"));
        assert!(!needs_bios("nes"));
        assert_eq!(
            default_bios_dir(b"/Roms/Sega CD/USA/", "megacd"),
            b"/Roms/Sega CD/BIOS/"
        );
        assert_eq!(default_bios_dir(b"/Roms/Misc/", "lynx"), b"/Roms/Misc/BIOS/");
        assert_eq!(default_bios_dir(b"/", "lynx"), b"/BIOS/");
        assert_eq!(default_bios_dir(b"/Lynx/", "lynx"), b"/Lynx/BIOS/");
    }
}
