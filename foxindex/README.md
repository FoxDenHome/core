# foxindex

Directory listings for nginx, as an nginx module in Rust ([ngx-rust](https://github.com/nginx/ngx-rust)),
configured with directives like autoindex and fancyindex. It replaced the njs jsindex on the
mirror (icefox) and nasweb (bengalfox, icefox), which now run without njs. On top of a plain
listing it has a grid view with thumbnails, Play links on ROMs (foxden-emu) and anonymous share
links; those are nasweb's and off unless a config turns them on.

- `crates/foxindex-core`: everything that doesn't need nginx: templates, the listing, sorting,
  ROM detection (`roms.rs`, the system ids foxden-emu and nasweb's thumbnailer use), share
  tokens and the revocation list. Unit tests.
- `crates/foxindex-module`: the module (`ngx_http_foxindex_module`): directives, the content
  handler, nginx variables.
- `crates/foxindex-nginx-tests`: tests against a real nginx with the module (the binary in
  `FOXINDEX_TEST_NGINX`; they skip without it).
- `templates/`: the built-in templates, `web/browse.ts` and `www/`: the listing's script, styles
  and icons, served at `/_jsindex-static/` (`pkgs.foxindex.www`, `pkgs.foxindex.nginxConf`).
- `config`, `config.make`, `auto/rust` (from ngx-rust): nginx's build of the module.

nix builds it with nginx (`nix/packages/foxindex`): `pkgs.nginx.override { modules = [ pkgs.foxindex ]; }`
makes it a dynamic module, loaded with `include <nginx>/etc/nginx/dynamic-modules.conf;`, which
`foxDenLib.services.http` adds by itself. Dynamic because a second Rust module linked into the
binary (nginx-acme is one) would bring a second copy of Rust's std, which doesn't link.

```sh
# from foxindex/: the dev shell has a configured nginx tree for ngx's bindings, and an nginx
# with the module for the tests
nix develop ../nix#foxindex -c sh -c 'cargo fmt --all --check && cargo clippy --workspace --all-targets -- -D warnings && cargo test --workspace'
nix build ../nix#foxindex.tests.nginx   # the same tests in the sandbox, against nginx built with it
```

## Directives

All of them go in `http`, `server` or `location` and are inherited.

| Directive | Default | |
|---|---|---|
| `foxindex on\|off` | off | List directories (URIs ending with `/`) here. Files stay the static module's. A directory is listed even if it has an index.html. |
| `foxindex_header file` | built-in | The page above the listing, a template (below). |
| `foxindex_footer file` | built-in | The page below it. |
| `foxindex_ignore /path ...` | none | Paths (from the base) not to list. Names starting with a dot never are. |
| `foxindex_grid on\|off` | off | Offer a grid view (`?view=grid`). |
| `foxindex_thumbs uri\|off` | off | Grid thumbnails: `?thumb=small\|large` on a file is redirected internally to `<uri><size><file's path>` (with `?boxart=<system>` for a ROM when `foxindex_emu` is on), nasweb's thumbnailer. |
| `foxindex_emu uri\|off` | off | Play links on ROMs, to the player at `uri` (`?system=&rom=&bios=`). |
| `foxindex_static uri` | `/_jsindex-static/` | Where browse.css and browse.js are. |
| `foxindex_base value` | the root | The directory the base URL shows; the listing's path is from here. Takes variables. |
| `foxindex_base_url value` | `/` | The base URL (the canonical link, "Root directory"). Takes variables. |
| `foxindex_title_prefix value` | empty | `{{titlePrefix}}`. Takes variables. |
| `foxindex_share_links on\|off` | off | Share buttons, and `?mkshare=y[&duration=<s>]` on a file or directory makes a share link (POST: JSON `{expiry, pathPrefix, url}`; GET: a 307 to it). Needs `foxindex_share_key`. |
| `foxindex_share_view on\|off` | off | This location (`/_share/`) serves share links: the token is the access. A shared directory is listed without share buttons or Play links; files go to `foxindex_share_files`, thumbnails to `foxindex_thumbs`; `?revoke=y` revokes the link. Needs `foxindex_share_key`. |
| `foxindex_share_key file` | none | The share key: 16 bytes, raw or base64. A new key ends every share link. |
| `foxindex_share_revocations file` | none | The revoked links, which the workers write (so it must be writable by them). Without it links can't be revoked. |
| `foxindex_share_files uri` | `/_jsindex-static/_share` | A shared file is redirected internally to `<uri><file's path>`: an internal location that aliases `/`. |

Share links last at most a week (`MAX_DURATION` in `shares.rs`, and in `web/browse.ts`).

## Templates

HTML with `{{name}}` (escaped) and `{{{name}}}` (as is). A name is a listing value (`path`,
`titlePrefix`, `rootUrl`, `rootUrlNoSlash`, `pathActions`, `viewToggle`, `staticUri`, ...:
`HEADER_VARS` in `template.rs`) or, with a `$`, an nginx variable: `{{$host}}`. `[[file]]`
includes a file (relative to the including one), `[[@name]]` a built-in template, usually
`[[@header_pre]]` and `[[@header_post]]` around a header's own part (see the mirror's and
nasweb's). They're read when nginx loads its config, and an unknown name fails it.
