//! foxindex in a real nginx: the directives, the handler and what it hands to other modules.

use foxindex_nginx_tests::{Site, json_field, nginx_binary};

#[test]
fn lists_directories_and_leaves_files_alone() {
    let Some(nginx) = nginx_binary() else { return };
    let site = Site::new();
    site.file("a.txt", b"hello")
        .file("sub/index.html", b"<p>index</p>")
        .file(".hidden", b"x");
    let n = site.start(&nginx, "location / { foxindex on; }");

    let root = n.get("/");
    assert_eq!(root.status, 200);
    assert_eq!(root.header("content-type"), Some("text/html; charset=utf-8"));
    let html = root.text();
    assert!(
        html.contains(r#"href="a.txt""#) && html.contains(r#"href="sub/""#),
        "{html}"
    );
    assert!(!html.contains(".hidden"));
    assert_eq!(
        root.header("content-length"),
        Some(root.body.len().to_string().as_str())
    );

    // Listed even with an index.html in it
    let sub = n.get("/sub/").text();
    assert!(
        sub.contains("Current directory: /sub/") && sub.contains(r#"href="index.html""#),
        "{sub}"
    );
    assert!(sub.contains(".. (parent directory)"));

    // Files and the slash redirect are the static module's
    assert_eq!(n.get("/a.txt").text(), "hello");
    assert_eq!(n.get("/sub").status, 301);
    assert_eq!(n.get("/missing/").status, 404);
    assert_eq!(n.get("/a.txt/").status, 404);

    let head = n.request("HEAD", "/");
    assert_eq!(head.status, 200);
    assert_eq!(head.body, b"");
    assert!(!n.request("POST", "/").text().contains("Current directory"));
}

#[test]
fn off_unless_enabled() {
    let Some(nginx) = nginx_binary() else { return };
    let site = Site::new();
    site.file("sub/index.html", b"<p>index</p>")
        .file("other/x.txt", b"x");
    let n = site.start(
        &nginx,
        "foxindex on; location /sub/ { foxindex off; } location /other/ { }",
    );
    assert_eq!(n.get("/sub/").text(), "<p>index</p>");
    // Inherited from the server
    assert!(n.get("/other/").text().contains("x.txt"));
}

#[test]
fn headers_variables_sort_and_ignore() {
    let Some(nginx) = nginx_binary() else { return };
    let site = Site::new();
    site.file("small.txt", b"1")
        .file("big.txt", &[b'x'; 5000])
        .file("secret/x", b"x");
    let header = site.aux(
        "header.html",
        b"[[@header_pre]]<title>{{titlePrefix}} {{path}} for {{$who}} at {{$host}}</title></head><body><div>[[@header_post]]",
    );
    let footer = site.aux("footer.html", b"<footer>{{{$who}}}</footer></body></html>");
    let n = site.start(
        &nginx,
        &format!(
            r#"set $who "<fox>";
            foxindex_header {};
            foxindex_footer {};
            foxindex_ignore /secret /nothing;
            foxindex_static /static/;
            location / {{ foxindex on; }}"#,
            header.display(),
            footer.display()
        ),
    );
    let html = n.get("/?sort=size&order=desc").text();
    assert!(
        html.contains("<title> / for &lt;fox&gt; at test.example</title>"),
        "{html}"
    );
    assert!(html.contains("<footer><fox></footer>"));
    assert!(html.contains(r#"href="/static/browse.css""#));
    assert!(!html.contains("secret"));
    assert!(html.find("big.txt").unwrap() < html.find("small.txt").unwrap());
    assert!(html.contains("4.88 kB"));
}

#[test]
fn grid_thumbnails_and_play_links() {
    let Some(nginx) = nginx_binary() else { return };
    let site = Site::new();
    site.file("pics/a b.jpg", b"jpeg")
        .file("NES/Zelda.nes", &vec![0; 40_000])
        .file("pics/note.txt", b"x");
    let n = site.start(
        &nginx,
        r#"foxindex_grid on;
        foxindex_thumbs /_thumb/;
        foxindex_emu /emu/;
        location / { foxindex on; }
        location /_thumb/ { internal; return 200 "$uri|$args"; }"#,
    );
    let data = site.data();
    let data = data.display();
    assert_eq!(
        n.get("/pics/a%20b.jpg?thumb=small").text(),
        format!("/_thumb/small{data}/pics/a b.jpg|")
    );
    assert_eq!(
        n.get("/NES/Zelda.nes?thumb=large").text(),
        format!("/_thumb/large{data}/NES/Zelda.nes|boxart=nes")
    );
    assert_eq!(n.get("/pics/a%20b.jpg?thumb=huge").status, 400);
    // Without ?thumb, the file itself
    assert_eq!(n.get("/pics/a%20b.jpg").text(), "jpeg");

    let grid = n.get("/pics/?view=grid").text();
    assert!(grid.contains(r#"src="a%20b.jpg?thumb=small""#), "{grid}");
    assert!(grid.contains(r#"<a class="view-option active" href="?view=grid">Grid</a>"#));
    let roms = n.get("/NES/").text();
    assert!(
        roms.contains(r#"href="/emu/?system=nes&amp;rom=%2FNES%2FZelda.nes""#),
        "{roms}"
    );
}

#[test]
fn share_links() {
    let Some(nginx) = nginx_binary() else { return };
    let site = Site::new();
    site.file("photos/a.jpg", b"jpeg")
        .file("photos/2024/b.jpg", b"b")
        .file("doc.txt", b"doc");
    site.file("NES/Zelda.nes", &vec![0; 40_000]);
    let key = site.aux("share.key", b"0123456789abcdef");
    let revocations = site.path().join("revoked");
    let n = site.start(
        &nginx,
        &format!(
            r#"foxindex_share_key {};
            foxindex_share_revocations {};
            foxindex_thumbs /_thumb/;
            foxindex_emu /emu/;
            location / {{ foxindex on; foxindex_share_links on; }}
            location /plain/ {{ alias {}/; foxindex on; }}
            location /_share/ {{ foxindex_share_view on; }}
            location ~ ^/_jsindex-static/_share/(.+)$ {{ internal; alias /$1; }}
            location /_thumb/ {{ internal; return 200 "$uri|$args"; }}"#,
            key.display(),
            revocations.display(),
            site.data().display(),
        ),
    );

    assert!(n.get("/").text().contains("share-action"));
    // Only where share links are on
    assert!(!n.get("/plain/").text().contains("share-action"));
    assert_eq!(n.get("/plain/doc.txt?mkshare=y").text(), "doc");

    let made = n.request("POST", "/photos?mkshare=y&duration=60");
    assert_eq!(made.status, 200, "{}", made.text());
    assert_eq!(made.header("content-type"), Some("application/json"));
    let json = made.text();
    let url = json_field(&json, "url").unwrap();
    assert!(url.starts_with("/_share/") && url.ends_with('/'), "{json}");
    assert_eq!(
        json_field(&json, "pathPrefix").unwrap(),
        format!("{}/photos/", site.data().display())
    );
    assert!(json_field(&json, "expiry").unwrap().parse::<u64>().is_ok());

    // The shared directory: read-only, without share buttons or Play links
    let listing = n.get(&url).text();
    assert!(listing.contains("[photos] Index of /"), "{listing}");
    assert!(listing.contains(r#"href="a.jpg""#) && !listing.contains("share-action"));
    assert!(listing.contains(&format!(r#"<link rel="canonical" href="{url}">"#)));
    assert!(
        n.get(&format!("{url}2024/"))
            .text()
            .contains("[photos] Index of /2024/")
    );
    assert_eq!(n.get(&format!("{url}a.jpg")).text(), "jpeg");
    assert_eq!(n.get(&format!("{url}2024/b.jpg")).text(), "b");
    assert_eq!(
        n.get(&format!("{url}a.jpg?thumb=small")).text(),
        format!("/_thumb/small{}/photos/a.jpg|", site.data().display())
    );
    assert_eq!(n.get(&format!("{url}nothere/")).status, 404);

    // A file by GET: a redirect to its link
    let redirect = n.get("/doc.txt?mkshare=y");
    assert_eq!(redirect.status, 307);
    let location = redirect.header("location").unwrap().to_owned();
    assert!(location.ends_with("/doc.txt"), "{location}");
    assert_eq!(
        redirect.header("share-path-prefix"),
        Some(format!("{}/doc.txt", site.data().display()).as_str())
    );
    assert_eq!(n.get(&location).text(), "doc");

    // Revoked
    let revoked = n.get(&format!("{url}?revoke=y"));
    assert_eq!(revoked.status, 200);
    assert_eq!(revoked.text(), r#"{"message":"Share revoked"}"#);
    let gone = n.get(&url);
    assert_eq!(gone.status, 403);
    assert_eq!(gone.text(), r#"{"error":"This share has been revoked"}"#);
    assert_eq!(n.get(&location).text(), "doc", "only that share");

    assert_eq!(n.get("/_share/garbage/").status, 400);
    assert_eq!(
        n.request("POST", "/photos?mkshare=y&duration=99999999").status,
        400
    );
    assert_eq!(n.request("POST", "/nothere?mkshare=y").status, 400);
}

#[test]
fn config_errors() {
    let Some(nginx) = nginx_binary() else { return };
    let site = Site::new();
    let (ok, log) = site.check(&nginx, "foxindex on;");
    assert!(ok, "{log}");

    let (ok, log) = site.check(&nginx, "foxindex_share_links on;");
    assert!(!ok && log.contains("need foxindex_share_key"), "{log}");

    let typo = site.aux("typo.html", b"{{pathh}}");
    let (ok, log) = site.check(&nginx, &format!("foxindex_header {};", typo.display()));
    assert!(!ok && log.contains("pathh"), "{log}");

    let (ok, log) = site.check(&nginx, "foxindex_thumbs relative;");
    assert!(!ok && log.contains("needs a URI"), "{log}");

    let bad_key = site.aux("bad.key", b"short");
    let (ok, log) = site.check(&nginx, &format!("foxindex_share_key {};", bad_key.display()));
    assert!(!ok && log.contains("16 bytes"), "{log}");

    let (ok, log) = site.check(&nginx, "foxindex on; foxindex on;");
    assert!(!ok && log.contains("is duplicate"), "{log}");
}
