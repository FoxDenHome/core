//! A directory listing: reads the directory and renders it as a list or a grid.

use std::cell::OnceCell;
use std::collections::HashSet;
use std::fmt::Write;
use std::fs;
use std::io;
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::MetadataExt;
use std::path::Path;

use crate::encode;
use crate::format;
use crate::roms;
use crate::sorting::Sort;
use crate::template::Template;

/// Images the thumbnailer (nasweb's) can render.
const IMAGE_EXTS: &[&str] = &[
    "jpg", "jpeg", "png", "gif", "webp", "avif", "bmp", "svg", "ico", "apng", "jxl", "heic", "heif", "tif",
    "tiff",
];
/// Images a browser shows as they are (without thumbnails, the grid uses the file itself).
const BROWSER_IMAGE_EXTS: &[&str] = &[
    "jpg", "jpeg", "png", "gif", "webp", "avif", "bmp", "svg", "ico", "apng",
];
const VIDEO_EXTS: &[&str] = &["mp4", "webm", "m4v", "mov", "ogv", "mkv"];

/// The thumbnail sizes the thumbnailer makes.
pub const THUMB_SIZES: &[&str] = &["small", "large"];

/// Smaller than any ROM the player supports (SG-1000 and Vectrex carts start at 8 KiB), so a
/// README.md in a Mega Drive folder doesn't look like one.
const MIN_ROM_SIZE: u64 = 4096;

/// A directory entry.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Entry {
    pub name: Vec<u8>,
    pub is_dir: bool,
    /// `None` when it couldn't be stat'ed
    pub size: Option<u64>,
    /// Milliseconds since the epoch
    pub mtime: Option<i64>,
}

impl Entry {
    fn stat(name: Vec<u8>, path: &Path) -> Self {
        match fs::metadata(path) {
            Ok(meta) => Self {
                name,
                is_dir: meta.is_dir(),
                size: Some(meta.len()),
                mtime: Some(meta.mtime() * 1000 + meta.mtime_nsec() / 1_000_000),
            },
            Err(_) => Self {
                name,
                is_dir: false,
                size: None,
                mtime: None,
            },
        }
    }

    fn name_lossy(&self) -> String {
        String::from_utf8_lossy(&self.name).into_owned()
    }
}

/// How a location lists (its directives).
#[derive(Debug, Clone)]
pub struct Settings {
    pub header: Template,
    pub footer: Template,
    /// Paths (from the base URL, like "/tmp") not to list
    pub ignore: Vec<String>,
    pub grid: bool,
    /// Grid thumbnails from the thumbnailer (`?thumb=`)
    pub thumbs: bool,
    /// The player's URL, for Play links on ROMs
    pub emu: Option<String>,
    /// Buttons that make share links (`?mkshare=y`, nasweb's)
    pub share_links: bool,
    /// Where browse.css and browse.js are
    pub static_uri: String,
}

impl Default for Settings {
    fn default() -> Self {
        Self {
            header: Template::builtin("header").expect("built-in header"),
            footer: Template::builtin("footer").expect("built-in footer"),
            ignore: Vec::new(),
            grid: false,
            thumbs: false,
            emu: None,
            share_links: false,
            static_uri: "/_jsindex-static/".to_owned(),
        }
    }
}

/// One listing request.
#[derive(Debug, Clone, Copy)]
pub struct Request<'a> {
    /// The directory to list
    pub dir: &'a Path,
    /// The directory `base_url` shows: the listing's path is `dir` from here
    pub base: &'a Path,
    pub base_url: &'a str,
    pub title_prefix: &'a str,
    /// `?view=`
    pub view: Option<&'a str>,
    /// `?sort=`
    pub sort: Option<&'a str>,
    /// `?order=`
    pub order: Option<&'a str>,
}

#[derive(Debug)]
pub enum Error {
    /// The directory isn't below the base
    BadRequest,
    NotFound,
    Forbidden,
    Io(io::Error),
}

impl From<io::Error> for Error {
    fn from(err: io::Error) -> Self {
        match err.kind() {
            io::ErrorKind::NotFound | io::ErrorKind::NotADirectory => Self::NotFound,
            io::ErrorKind::PermissionDenied => Self::Forbidden,
            _ => Self::Io(err),
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Kind {
    Directory,
    Image,
    Video,
    Rom,
    File,
}

impl Kind {
    fn of(name: &str, is_dir: bool) -> Self {
        if is_dir {
            return Self::Directory;
        }
        let ext = roms::extension(name);
        if IMAGE_EXTS.contains(&ext.as_str()) {
            Self::Image
        } else if VIDEO_EXTS.contains(&ext.as_str()) {
            Self::Video
        } else {
            Self::File
        }
    }

    fn as_str(self) -> &'static str {
        match self {
            Self::Directory => "directory",
            Self::Image => "image",
            Self::Video => "video",
            Self::Rom => "rom",
            Self::File => "file",
        }
    }
}

/// The path of `dir` from `base` ("/" for the base itself), with a trailing slash.
fn relative(dir: &Path, base: &Path) -> Option<Vec<u8>> {
    let dir = dir.as_os_str().as_bytes();
    let mut base = base.as_os_str().as_bytes().to_vec();
    if base.last() != Some(&b'/') {
        base.push(b'/');
    }
    let rest = dir
        .strip_prefix(base.as_slice())
        .or_else(|| (dir == &base[..base.len() - 1]).then_some(&[][..]))?;
    let mut rel = Vec::with_capacity(rest.len() + 2);
    if rest.first() != Some(&b'/') {
        rel.push(b'/');
    }
    rel.extend_from_slice(rest);
    if rel.last() != Some(&b'/') {
        rel.push(b'/');
    }
    Some(rel)
}

fn join_url(base: &[u8], name: &[u8]) -> Vec<u8> {
    let mut url = base.to_vec();
    if url.last() != Some(&b'/') {
        url.push(b'/');
    }
    url.extend_from_slice(name);
    url
}

fn join_query(parts: &[&str]) -> String {
    parts
        .iter()
        .filter(|p| !p.is_empty())
        .copied()
        .collect::<Vec<_>>()
        .join("&")
}

/// Everything one listing renders from.
struct Listing<'a> {
    settings: &'a Settings,
    /// From the base, with a trailing slash
    path: Vec<u8>,
    base: &'a Path,
    grid: bool,
    sort: Sort,
    /// Keeps view and sort on directory links ("" or "?...")
    dir_query: String,
    /// The nearest BIOS folder, looked up once and only if needed
    bios_dir: OnceCell<Option<Vec<u8>>>,
    first_disks: HashSet<String>,
}

impl Listing<'_> {
    fn path_lossy(&self) -> String {
        String::from_utf8_lossy(&self.path).into_owned()
    }

    /// The nearest "BIOS" folder in this directory or above it.
    fn nearest_bios_dir(&self) -> Option<Vec<u8>> {
        self.bios_dir
            .get_or_init(|| {
                let parts: Vec<&[u8]> = self
                    .path
                    .split(|&b| b == b'/')
                    .filter(|p| !p.is_empty())
                    .collect();
                (0..=parts.len()).rev().find_map(|n| {
                    let mut rel = b"/".to_vec();
                    for part in &parts[..n] {
                        rel.extend_from_slice(part);
                        rel.push(b'/');
                    }
                    rel.extend_from_slice(b"BIOS");
                    let mut fs_path = self.base.as_os_str().as_bytes().to_vec();
                    while fs_path.last() == Some(&b'/') {
                        fs_path.pop();
                    }
                    fs_path.extend_from_slice(&rel);
                    fs::metadata(Path::new(std::ffi::OsStr::from_bytes(&fs_path)))
                        .is_ok_and(|m| m.is_dir())
                        .then(|| {
                            rel.push(b'/');
                            rel
                        })
                })
            })
            .clone()
    }

    /// Where the player finds (or, if missing, asks for) the BIOS of a system.
    fn bios_dir_for(&self, system: &str) -> Option<Vec<u8>> {
        if !roms::needs_bios(system) {
            return None;
        }
        Some(
            self.nearest_bios_dir()
                .unwrap_or_else(|| roms::default_bios_dir(&self.path, system)),
        )
    }

    /// The player's URL for a ROM. `rom` is the URL path, percent-encoded and then encoded
    /// again as a query value, so the player's `URLSearchParams` gives back an encoded path.
    fn play_url(&self, emu: &str, name: &[u8], system: &str) -> String {
        let rom = encode::path(&join_url(&self.path, name));
        let bios = self
            .bios_dir_for(system)
            .map(|dir| format!("&bios={}", encode::uri_component(encode::path(&dir).as_bytes())))
            .unwrap_or_default();
        format!(
            "{emu}?system={system}&rom={}{bios}",
            encode::uri_component(rom.as_bytes())
        )
    }

    /// The Play and share buttons of an entry (or, with `path` the listing's, the directory).
    fn actions(&self, path: &[u8], name: &str, play_url: Option<&str>) -> String {
        let mut out = String::new();
        if let Some(url) = play_url {
            let _ = write!(
                out,
                r#"<a class="play-action" title="Play in browser" href="{}"><span class="icon icon-play">&nbsp;</span><span class="text">Play</span></a>"#,
                encode::html(url)
            );
        }
        if !self.settings.share_links {
            return out;
        }
        let is_dir = path.last() == Some(&b'/');
        let mut trimmed = path;
        while let Some(rest) = trimmed.strip_suffix(b"/") {
            trimmed = rest;
        }
        let link = format!("{}?mkshare=y&duration=3600", encode::path(trimmed));
        let _ = write!(
            out,
            r#"<a class="share-action" onclick="javascript:makeShare(event);" title="Create anonymous share link" data-name="{}" data-dir="{}" href="{}"><span class="icon icon-share">&nbsp;</span></a>"#,
            encode::html(name),
            if is_dir { "y" } else { "n" },
            encode::html(&link),
        );
        out
    }

    fn thumb(&self, kind: Kind, url: &str, ext: &str) -> String {
        let thumbs = self.settings.thumbs;
        match kind {
            // Box art from the thumbnailer; the file icon stays for ROMs without any
            Kind::Rom if thumbs => format!(
                r#"<span class="icon icon-file icon-large">&nbsp;</span><img class="boxart" loading="lazy" decoding="async" alt="" src="{}" onerror="this.remove()">"#,
                encode::html(&format!("{url}?thumb=small"))
            ),
            Kind::Image | Kind::Video if thumbs => {
                format!(
                    r#"<img loading="lazy" decoding="async" alt="" src="{}">"#,
                    encode::html(&format!("{url}?thumb=small"))
                )
            }
            Kind::Image if BROWSER_IMAGE_EXTS.contains(&ext) => {
                format!(
                    r#"<img loading="lazy" decoding="async" alt="" src="{}">"#,
                    encode::html(url)
                )
            }
            Kind::Directory => r#"<span class="icon icon-directory icon-large">&nbsp;</span>"#.to_owned(),
            _ => r#"<span class="icon icon-file icon-large">&nbsp;</span>"#.to_owned(),
        }
    }

    fn media_attrs(&self, kind: Kind, url: &str, ext: &str) -> String {
        match kind {
            Kind::Video => r#"data-media="video""#.to_owned(),
            Kind::Image if self.settings.thumbs => {
                format!(
                    r#"data-media="image" data-preview="{}""#,
                    encode::html(&format!("{url}?thumb=large"))
                )
            }
            Kind::Image if BROWSER_IMAGE_EXTS.contains(&ext) => r#"data-media="image""#.to_owned(),
            _ => String::new(),
        }
    }

    /// Renders one entry. `display` overrides the shown name (the parent's), `actions` off
    /// drops its buttons.
    fn render_entry(
        &self,
        out: &mut String,
        template: &Template,
        entry: &Entry,
        display: Option<&str>,
        actions: bool,
    ) {
        let name = entry.name_lossy();
        let is_parent = entry.name == b"..";
        let mut link_name = entry.name.clone();
        if entry.is_dir {
            link_name.push(b'/');
        }
        let encoded = if is_parent {
            "..".to_owned()
        } else {
            encode::uri_component(&entry.name)
        };
        let ext = roms::extension(&name);

        // Play links only where the player is on (never in share views)
        let big_enough = entry.size.unwrap_or(0) >= MIN_ROM_SIZE || ext == "cue";
        let mut system = match &self.settings.emu {
            Some(_) if !entry.is_dir && !is_parent && big_enough => roms::system(&self.path_lossy(), &name),
            _ => None,
        };
        if system.is_some_and(|s| roms::is_later_disk(s, &name, &self.first_disks)) {
            system = None; // played from its disk 1
        }
        let play_url = match (system, self.settings.emu.clone()) {
            (Some(system), Some(emu)) => Some(self.play_url(&emu, &entry.name, system)),
            _ => None,
        };
        let kind = if system.is_some() && self.grid {
            Kind::Rom
        } else {
            Kind::of(&name, entry.is_dir)
        };

        let mut file_url = if entry.is_dir {
            format!("{encoded}/{}", self.dir_query)
        } else {
            encoded.clone()
        };
        let file_actions = if actions {
            self.actions(&link_name, &name, play_url.as_deref())
        } else {
            String::new()
        };
        let (mut file_thumb, mut file_media) = (String::new(), String::new());
        if self.grid {
            if let (Kind::Rom, Some(url)) = (kind, &play_url) {
                file_url.clone_from(url); // the tile plays; the list view downloads
            }
            file_thumb = self.thumb(kind, &encoded, &ext);
            if let (Kind::Rom, Some(system)) = (kind, system) {
                let _ = write!(
                    file_thumb,
                    r#"<span class="rom-system">{}</span>"#,
                    encode::html(roms::label(system))
                );
            }
            file_media = self.media_attrs(kind, &encoded, &ext);
        }

        let file_name =
            display.map_or_else(|| String::from_utf8_lossy(&link_name).into_owned(), str::to_owned);
        template.render_into(out, |var| {
            Some(match var {
                "file_name" => file_name.clone(),
                "file_url" => file_url.clone(),
                "file_size" => {
                    if entry.is_dir {
                        "-".to_owned()
                    } else {
                        format::size(entry.size)
                    }
                }
                "file_mtime" => format::date(entry.mtime),
                "file_type" => if entry.is_dir { "directory" } else { "file" }.to_owned(),
                "file_kind" => kind.as_str().to_owned(),
                "file_actions" => file_actions.clone(),
                "file_thumb" => file_thumb.clone(),
                "file_media" => file_media.clone(),
                _ => return None,
            })
        });
    }
}

/// The listing's entries: not hidden, not ignored.
fn read_entries(settings: &Settings, dir: &Path, path: &[u8]) -> Result<Vec<Entry>, Error> {
    let mut entries = Vec::new();
    for dirent in fs::read_dir(dir)? {
        let dirent = dirent?;
        let name = dirent.file_name().as_bytes().to_vec();
        if name.first() == Some(&b'.') {
            continue; // hidden
        }
        let url = String::from_utf8_lossy(&join_url(path, &name)).into_owned();
        if settings.ignore.contains(&url) {
            continue;
        }
        entries.push(Entry::stat(name, &dirent.path()));
    }
    Ok(entries)
}

/// The List/Grid switch (with the grid enabled), keeping the sort.
fn view_toggle(grid: bool, sort_query: &str) -> String {
    let link = |view: &str, label: &str| {
        let query = join_query(&[&format!("view={view}"), sort_query]);
        let active = if (view == "grid") == grid { " active" } else { "" };
        format!(
            r#"<a class="view-option{active}" href="?{}">{label}</a>"#,
            encode::html(&query)
        )
    };
    format!(
        r#"<nav class="view-toggle" aria-label="View"><span>View:</span>{}{}</nav>"#,
        link("list", "List"),
        link("grid", "Grid")
    )
}

/// The values of the header, footer and what's around the entries.
struct HeaderValues<'a> {
    request: &'a Request<'a>,
    path: String,
    path_actions: String,
    view_toggle: String,
}

impl HeaderValues<'_> {
    fn get(&self, listing: &Listing<'_>, var: &str) -> Option<String> {
        if let Some(rest) = var.strip_prefix("sort_") {
            let (method, what) = rest.rsplit_once('_')?;
            return match what {
                "next" => Some(listing.sort.next(method).to_owned()),
                "icon" => Some(listing.sort.icon(method).to_owned()),
                _ => None,
            };
        }
        let root_url = self.request.base_url;
        Some(match var {
            "rootUrl" => root_url.to_owned(),
            "rootUrlNoSlash" => root_url.trim_end_matches('/').to_owned(),
            "titlePrefix" => self.request.title_prefix.to_owned(),
            "path" => self.path.clone(),
            "pathActions" => self.path_actions.clone(),
            "viewToggle" => self.view_toggle.clone(),
            "viewQuery" => if listing.grid { "&view=grid" } else { "" }.to_owned(),
            "dirQuery" => listing.dir_query.clone(),
            "staticUri" => listing.settings.static_uri.clone(),
            _ => return None,
        })
    }
}

/// Reads `request.dir` and renders its listing. `variable` gives the nginx variables the
/// templates use (by name, without the `$`).
pub fn render<F>(settings: &Settings, request: &Request<'_>, mut variable: F) -> Result<String, Error>
where
    F: FnMut(&str) -> Option<String>,
{
    let path = relative(request.dir, request.base).ok_or(Error::BadRequest)?;
    let mut entries = read_entries(settings, request.dir, &path)?;

    let grid = settings.grid && request.view == Some("grid");
    let sort = Sort::from_args(request.sort, request.order);
    sort.apply(&mut entries);
    let sort_query = sort.query();
    let keep_query = join_query(&[if grid { "view=grid" } else { "" }, &sort_query]);

    let listing = Listing {
        settings,
        path,
        base: request.base,
        grid,
        sort,
        dir_query: if keep_query.is_empty() {
            String::new()
        } else {
            format!("?{keep_query}")
        },
        bios_dir: OnceCell::new(),
        first_disks: roms::first_disks(entries.iter().map(|e| std::str::from_utf8(&e.name).unwrap_or(""))),
    };

    let path_str = listing.path_lossy();
    let dir_name = match path_str.trim_end_matches('/').rsplit('/').next() {
        Some("") | None => "root directory".to_owned(),
        Some(name) => name.to_owned(),
    };
    let header = HeaderValues {
        request,
        path_actions: listing.actions(&listing.path, &dir_name, None),
        path: path_str,
        view_toggle: if settings.grid {
            view_toggle(grid, &sort_query)
        } else {
            String::new()
        },
    };
    let mut value = |var: &str| match var.strip_prefix('$') {
        Some(name) => variable(name),
        None => header.get(&listing, var),
    };

    let (pre, entry, post) = if grid {
        ("grid_pre", "entry_grid", "grid_post")
    } else {
        ("list_pre", "entry", "list_post")
    };
    let mut out = String::with_capacity(4096 + entries.len() * 512);
    settings.header.render_into(&mut out, &mut value);
    Template::builtin_ref(pre).render_into(&mut out, &mut value);

    let entry_template = Template::builtin_ref(entry);
    if listing.path != b"/" {
        let parent = Entry::stat(b"..".to_vec(), &request.dir.join(".."));
        listing.render_entry(
            &mut out,
            entry_template,
            &parent,
            Some(".. (parent directory)"),
            false,
        );
    }
    for e in &entries {
        listing.render_entry(&mut out, entry_template, e, None, true);
    }

    Template::builtin_ref(post).render_into(&mut out, &mut value);
    settings.footer.render_into(&mut out, &mut value);
    Ok(out)
}

/// Where a `?thumb=<size>` request goes: the thumbnailer's location `<prefix><size><fs path>`
/// and its query (`boxart=<system>` for a ROM when `emu`). `uri` is the request's (decoded)
/// path, `fs_path` the file's. `None`: a bad request.
#[must_use]
pub fn thumb_redirect(
    prefix: &str,
    size: &str,
    fs_path: &[u8],
    uri: &[u8],
    emu: bool,
) -> Option<(Vec<u8>, String)> {
    if !THUMB_SIZES.contains(&size) || fs_path.contains(&0) || fs_path.first() != Some(&b'/') {
        return None;
    }
    let mut target = prefix.trim_end_matches('/').as_bytes().to_vec();
    target.push(b'/');
    target.extend_from_slice(size.as_bytes());
    target.extend_from_slice(fs_path);
    let mut args = String::new();
    if emu {
        let slash = uri.iter().rposition(|&b| b == b'/').map_or(0, |i| i + 1);
        let dir = String::from_utf8_lossy(&uri[..slash]);
        let name = String::from_utf8_lossy(&uri[slash..]);
        if let Some(system) = roms::system(&dir, &name) {
            args = format!("boxart={system}");
        }
    }
    Some((target, args))
}

/// Keeps `sorting::METHODS` and the templates' `sort_*` values in step.
#[cfg(test)]
pub(crate) fn sort_vars() -> Vec<String> {
    crate::sorting::METHODS
        .iter()
        .flat_map(|m| [format!("sort_{m}_next"), format!("sort_{m}_icon")])
        .collect()
}

#[cfg(test)]
mod tests;
