use std::ffi::OsStr;
use std::fs;
use std::os::unix::ffi::OsStrExt;
use std::path::Path;

use super::*;
use crate::template::HEADER_VARS;

struct Fixture {
    dir: tempfile::TempDir,
}

impl Fixture {
    fn new() -> Self {
        Self {
            dir: tempfile::tempdir().unwrap(),
        }
    }

    fn root(&self) -> &Path {
        self.dir.path()
    }

    fn file(&self, rel: &str, size: usize) -> &Self {
        let path = self.root().join(rel);
        fs::create_dir_all(path.parent().unwrap()).unwrap();
        fs::write(path, vec![b'x'; size]).unwrap();
        self
    }

    fn dir(&self, rel: &str) -> &Self {
        fs::create_dir_all(self.root().join(rel)).unwrap();
        self
    }

    fn render(&self, settings: &Settings, rel: &str, query: &[(&str, &str)]) -> Result<String, Error> {
        let dir = self.root().join(rel.trim_start_matches('/'));
        let arg = |name: &str| query.iter().find(|(k, _)| *k == name).map(|(_, v)| *v);
        let request = Request {
            dir: &dir,
            base: self.root(),
            base_url: "/",
            title_prefix: "",
            view: arg("view"),
            sort: arg("sort"),
            order: arg("order"),
        };
        render(settings, &request, |name| {
            (name == "host").then(|| "files.example".to_owned())
        })
    }

    fn ok(&self, settings: &Settings, rel: &str, query: &[(&str, &str)]) -> String {
        self.render(settings, rel, query).unwrap()
    }
}

fn settings() -> Settings {
    Settings::default()
}

/// The `href`s of the list's rows, in order.
fn row_links(html: &str) -> Vec<String> {
    let body = html.split("<tbody>").nth(1).expect("a list");
    body.split("<a\n              href=\"")
        .skip(1)
        .map(|s| s[..s.find('"').unwrap()].to_owned())
        .collect()
}

#[test]
fn lists_a_directory() {
    let f = Fixture::new();
    f.file("b.txt", 1536)
        .file("a.txt", 10)
        .dir("sub")
        .file(".hidden", 1)
        .dir(".git");
    let html = f.ok(&settings(), "/", &[]);
    assert!(html.starts_with("<!DOCTYPE html>"), "{html}");
    assert!(html.contains("<title> Index of /</title>"));
    assert!(html.contains(r#"<link rel="stylesheet" href="/_jsindex-static/browse.css">"#));
    assert!(html.contains(r#"<link rel="canonical" href="/">"#));
    assert!(html.contains("Current directory: / "));
    // Directories first, then by name; no parent at the root; nothing hidden
    assert_eq!(row_links(&html), ["sub/", "a.txt", "b.txt"]);
    assert!(html.contains(r#"<td class="numeric-cell">1.50 kB</td>"#));
    assert!(
        html.contains(r#"<span class="icon icon-directory">&nbsp;</span> <span class="text">sub/</span>"#)
    );
    assert!(!html.contains("hidden") && !html.contains(".git"));
    assert!(html.trim_end().ends_with("</html>"));
    // No grid, shares or Play unless asked for
    assert!(!html.contains("view-toggle") && !html.contains("share-action") && !html.contains("play-action"));
}

#[test]
fn subdirectories_have_a_parent_link() {
    let f = Fixture::new();
    f.file("sub/deeper/x.bin", 3);
    let html = f.ok(&settings(), "/sub/deeper/", &[]);
    assert_eq!(row_links(&html), ["../", "x.bin"]);
    assert!(html.contains(".. (parent directory)"));
    assert!(html.contains("Current directory: /sub/deeper/"));
    assert!(html.contains(r#"<link rel="canonical" href="/sub/deeper/">"#));
}

#[test]
fn escapes_names() {
    let f = Fixture::new();
    f.file("<b>&'x\".txt", 1).file("a b#c?.txt", 1);
    let bad = OsStr::from_bytes(b"latin1-\xe9.txt");
    fs::write(f.root().join(bad), b"x").unwrap();
    let html = f.ok(&settings(), "/", &[]);
    assert!(html.contains("&lt;b&gt;&amp;&#39;x&quot;.txt"), "{html}");
    assert!(!html.contains("<b>&"));
    let links = row_links(&html);
    assert!(links.contains(&"%3Cb%3E%26&#39;x%22.txt".to_owned()), "{links:?}");
    assert!(links.contains(&"a%20b%23c%3F.txt".to_owned()));
    // Not UTF-8: shown lossily, linked by its bytes
    assert!(links.contains(&"latin1-%E9.txt".to_owned()));
    assert!(html.contains("latin1-\u{FFFD}.txt"));
}

#[test]
fn ignores_configured_paths() {
    let f = Fixture::new();
    f.dir("archlinux")
        .dir("keep")
        .file("CACHEDIR.TAG", 1)
        .file("keep/archlinux", 1);
    let s = Settings {
        ignore: vec!["/archlinux".to_owned(), "/CACHEDIR.TAG".to_owned()],
        ..settings()
    };
    assert_eq!(row_links(&f.ok(&s, "/", &[])), ["keep/"]);
    // Only that path, not the same name elsewhere
    assert_eq!(row_links(&f.ok(&s, "/keep/", &[])), ["../", "archlinux"]);
}

#[test]
fn errors() {
    let f = Fixture::new();
    f.file("file.txt", 1);
    assert!(matches!(
        f.render(&settings(), "/nope/", &[]),
        Err(Error::NotFound)
    ));
    assert!(matches!(
        f.render(&settings(), "/file.txt/", &[]),
        Err(Error::NotFound)
    ));

    let other = tempfile::tempdir().unwrap();
    let request = Request {
        dir: other.path(),
        base: f.root(),
        base_url: "/",
        title_prefix: "",
        view: None,
        sort: None,
        order: None,
    };
    assert!(matches!(
        render(&settings(), &request, |_| None),
        Err(Error::BadRequest)
    ));

    let err: Error = io::Error::from(io::ErrorKind::PermissionDenied).into();
    assert!(matches!(err, Error::Forbidden));
    let err: Error = io::Error::other("x").into();
    assert!(matches!(err, Error::Io(_)));
}

#[test]
fn sorting_links_and_order() {
    let f = Fixture::new();
    f.file("small", 1).file("big", 5000).dir("dir");
    let html = f.ok(&settings(), "/", &[("sort", "sizedirfirst"), ("order", "desc")]);
    assert_eq!(
        row_links(&html),
        ["dir/?sort=sizedirfirst&amp;order=desc", "big", "small"]
    );
    assert!(html.contains("?sort=sizedirfirst&order=asc"));
    assert!(html.contains("?sort=namedirfirst&order=asc"));
    assert!(html.contains("icon-small icon-arrow-down"));

    let html = f.ok(&settings(), "/", &[("sort", "size"), ("order", "asc")]);
    // Not directories first: the directory goes by its own size
    let links = row_links(&html);
    let pos = |name: &str| links.iter().position(|l| l == name).unwrap();
    assert!(pos("small") < pos("big"), "{links:?}");
    let html = f.ok(&settings(), "/", &[("sort", "time"), ("order", "asc")]);
    assert!(html.contains("?sort=time&order=desc"), "the active column flips");
    assert!(html.contains("icon-small icon-arrow-up"));
}

#[test]
fn grid_view() {
    let f = Fixture::new();
    f.dir("album")
        .file("photo.JPG", 100)
        .file("raw.heic", 100)
        .file("clip.mp4", 100)
        .file("doc.pdf", 100);

    // Without the grid enabled, ?view=grid stays a list
    assert!(f.ok(&settings(), "/", &[("view", "grid")]).contains("<tbody>"));

    let s = Settings {
        grid: true,
        ..settings()
    };
    let list = f.ok(&s, "/", &[]);
    assert!(
        list.contains(r#"<a class="view-option active" href="?view=list">List</a>"#),
        "{list}"
    );
    assert!(list.contains(r#"<a class="view-option" href="?view=grid">Grid</a>"#));

    let html = f.ok(&s, "/", &[("view", "grid"), ("sort", "name")]);
    assert!(!html.contains("<tbody>"));
    assert!(html.contains(r#"<div class="grid">"#));
    assert!(
        html.contains(
            r#"<a class="view-option active" href="?view=grid&amp;sort=name&amp;order=asc">Grid</a>"#
        )
    );
    // Directories keep view and sort, sort links keep the view
    assert!(html.contains(r#"href="album/?view=grid&amp;sort=name&amp;order=asc""#));
    assert!(html.contains("?sort=namedirfirst&order=asc&amp;view=grid"));
    assert!(html.contains(r#"<div class="tile tile-directory">"#));
    // Without thumbnails, only what a browser shows gets a picture
    assert!(html.contains(r#"<img loading="lazy" decoding="async" alt="" src="photo.JPG">"#));
    assert!(html.contains(r#"<div class="tile tile-image">"#));
    assert!(!html.contains(r#"src="raw.heic""#));
    assert!(html.contains(r#"title="photo.JPG&#10;"#));
    assert!(html.contains(r#"data-media="image""#));
    assert!(html.contains(r#"data-media="video""#));
    assert!(html.contains(r#"<div class="tile tile-file">"#));

    let s = Settings { thumbs: true, ..s };
    let html = f.ok(&s, "/", &[("view", "grid")]);
    assert!(html.contains(r#"src="photo.JPG?thumb=small""#));
    assert!(html.contains(r#"src="raw.heic?thumb=small""#));
    assert!(html.contains(r#"src="clip.mp4?thumb=small""#));
    assert!(html.contains(r#"data-media="image" data-preview="raw.heic?thumb=large""#));
    assert!(!html.contains(r#"src="doc.pdf?thumb"#));
}

#[test]
fn share_links() {
    let f = Fixture::new();
    f.file("sub/a file.txt", 1);
    let s = Settings {
        share_links: true,
        ..settings()
    };
    let html = f.ok(&s, "/sub/", &[]);
    assert!(html.contains(
        r#"<a class="share-action" onclick="javascript:makeShare(event);" title="Create anonymous share link" data-name="a file.txt" data-dir="n" href="a%20file.txt?mkshare=y&amp;duration=3600">"#
    ), "{html}");
    // The directory itself
    assert!(html.contains(r#"data-name="sub" data-dir="y" href="/sub?mkshare=y&amp;duration=3600""#));
    // Not on the parent link
    assert_eq!(html.matches("share-action").count(), 2);

    let root = f.ok(&s, "/", &[]);
    assert!(root.contains(r#"data-name="root directory" data-dir="y" href="?mkshare=y&amp;duration=3600""#));
    assert!(root.contains(r#"data-name="sub" data-dir="y" href="sub?mkshare=y&amp;duration=3600""#));
}

#[test]
fn play_links() {
    let f = Fixture::new();
    f.file("Roms/NES/Mario (USA).nes", 40_000)
        .file("Roms/NES/tiny.nes", 100)
        .file("Roms/Mega Drive/README.md", 5000)
        .file("Roms/Mega Drive/Sonic.md", 5000)
        .file("Roms/Sega CD/Game.cue", 200)
        .file("Roms/Sega CD/Game (Track 1).bin", 100_000)
        .file("Roms/Amiga/Game (Disk 1 of 2).adf", 900_000)
        .file("Roms/Amiga/Game (Disk 2 of 2).adf", 900_000)
        .dir("Roms/BIOS");
    let s = Settings {
        emu: Some("/_jsindex-static/emu/".to_owned()),
        ..settings()
    };

    let html = f.ok(&s, "/Roms/NES/", &[]);
    assert!(
        html.contains(
            r#"href="/_jsindex-static/emu/?system=nes&amp;rom=%2FRoms%2FNES%2FMario%2520(USA).nes""#
        ),
        "{html}"
    );
    assert_eq!(html.matches("play-action").count(), 1, "too small to be a ROM");
    // README.md is big enough but the Mega Drive folder still takes it: only by name
    let md = f.ok(&s, "/Roms/Mega Drive/", &[]);
    assert_eq!(md.matches("play-action").count(), 2);

    // Cue sheets count however small; their tracks never; the BIOS folder is found above
    let cd = f.ok(&s, "/Roms/Sega CD/", &[]);
    assert_eq!(cd.matches("play-action").count(), 1);
    assert!(
        cd.contains("system=megacd&amp;rom=%2FRoms%2FSega%2520CD%2FGame.cue&amp;bios=%2FRoms%2FBIOS%2F"),
        "{cd}"
    );

    // Only disk 1 of a set plays
    let amiga = f.ok(&s, "/Roms/Amiga/", &[]);
    assert_eq!(amiga.matches("play-action").count(), 1);
    assert!(amiga.contains("Disk%25201%2520of%25202"));

    // Without a BIOS folder: where it should go
    fs::remove_dir(f.root().join("Roms/BIOS")).unwrap();
    let cd = f.ok(&s, "/Roms/Sega CD/", &[]);
    assert!(cd.contains("&amp;bios=%2FRoms%2FSega%2520CD%2FBIOS%2F"), "{cd}");

    // Off: no Play links
    assert!(!f.ok(&settings(), "/Roms/NES/", &[]).contains("play-action"));
}

#[test]
fn rom_tiles() {
    let f = Fixture::new();
    f.file("NES/Zelda.nes", 40_000);
    let s = Settings {
        emu: Some("/emu/".to_owned()),
        grid: true,
        thumbs: true,
        ..settings()
    };
    let html = f.ok(&s, "/NES/", &[("view", "grid")]);
    assert!(html.contains(r#"<div class="tile tile-rom">"#), "{html}");
    // The tile plays
    assert!(html.contains(r#"<a class="tile-link" href="/emu/?system=nes&amp;rom=%2FNES%2FZelda.nes""#));
    assert!(html.contains(r#"<img class="boxart" loading="lazy" decoding="async" alt="" src="Zelda.nes?thumb=small" onerror="this.remove()">"#));
    assert!(html.contains(r#"<span class="rom-system">NES</span>"#));

    // Without thumbnails: the file icon
    let s = Settings { thumbs: false, ..s };
    let html = f.ok(&s, "/NES/", &[("view", "grid")]);
    assert!(!html.contains("boxart"));
    assert!(html.contains(r#"<span class="tile-thumb"><span class="icon icon-file icon-large">&nbsp;</span><span class="rom-system">NES</span></span>"#));
}

#[test]
fn custom_header_values() {
    let f = Fixture::new();
    f.dir("sub");
    let header_path = f.root().join("header.html");
    fs::write(
        &header_path,
        "[[@header_pre]]<title>{{titlePrefix}} {{path}} on {{$host}} {{$missing}}</title>[[@header_post]]",
    )
    .unwrap();
    let s = Settings {
        header: Template::load(&header_path).unwrap(),
        static_uri: "/static/".to_owned(),
        ..settings()
    };
    let dir = f.root().join("sub");
    let request = Request {
        dir: &dir,
        base: f.root(),
        base_url: "/_share/token/",
        title_prefix: "[shared]",
        view: None,
        sort: None,
        order: None,
    };
    let html = render(&s, &request, |name| (name == "host").then(|| "a&b".to_owned())).unwrap();
    assert!(
        html.contains("<title>[shared] /sub/ on a&amp;b </title>"),
        "{html}"
    );
    assert!(html.contains(r#"<link rel="canonical" href="/_share/token/sub/">"#));
    assert!(html.contains(r#"href="/static/browse.css""#));
}

#[test]
fn base_with_trailing_slash() {
    let f = Fixture::new();
    f.dir("a");
    let base = format!("{}/", f.root().display());
    let dir = f.root().join("a");
    let request = Request {
        dir: &dir,
        base: Path::new(&base),
        base_url: "/",
        title_prefix: "",
        view: None,
        sort: None,
        order: None,
    };
    assert!(
        render(&settings(), &request, |_| None)
            .unwrap()
            .contains("Current directory: /a/")
    );
    let request = Request {
        dir: Path::new(&base),
        ..request
    };
    assert!(
        render(&settings(), &request, |_| None)
            .unwrap()
            .contains("Current directory: / ")
    );
}

#[test]
fn thumb_redirects() {
    let prefix = "/_jsindex-static/_thumb/";
    assert_eq!(
        thumb_redirect(prefix, "small", b"/data/pics/a b.jpg", b"/pics/a b.jpg", false),
        Some((
            b"/_jsindex-static/_thumb/small/data/pics/a b.jpg".to_vec(),
            String::new()
        ))
    );
    assert_eq!(
        thumb_redirect("/thumb", "large", b"/data/NES/Zelda.nes", b"/NES/Zelda.nes", true),
        Some((
            b"/thumb/large/data/NES/Zelda.nes".to_vec(),
            "boxart=nes".to_owned()
        ))
    );
    // Box art only with the player on
    assert_eq!(
        thumb_redirect(prefix, "small", b"/d/NES/Zelda.nes", b"/NES/Zelda.nes", false)
            .unwrap()
            .1,
        ""
    );
    assert_eq!(
        thumb_redirect(prefix, "huge", b"/d/x.jpg", b"/x.jpg", false),
        None
    );
    assert_eq!(
        thumb_redirect(prefix, "small", b"/d/x\0.jpg", b"/x.jpg", false),
        None
    );
    assert_eq!(
        thumb_redirect(prefix, "small", b"relative.jpg", b"/x.jpg", false),
        None
    );
}

#[test]
fn header_vars_cover_sorting() {
    for var in sort_vars() {
        assert!(HEADER_VARS.contains(&var.as_str()), "{var}");
    }
}
