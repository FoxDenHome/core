//! The listing's templates: HTML with `{{name}}` (HTML-escaped) and `{{{name}}}` (as is).
//!
//! A name is one of the listing's values ([`HEADER_VARS`], [`ENTRY_VARS`]) or, with a `$`, an
//! nginx variable (`{{$host}}`). `[[file]]` includes another template file (a path relative to
//! the including one, or absolute) and `[[@name]]` one of the built-in ones, like
//! `[[@header_pre]]`. Templates are read and checked once, when nginx loads its config.

use std::fs;
use std::path::{Path, PathBuf};
use std::sync::LazyLock;

/// What the header, footer and the list or grid around the entries can use.
pub const HEADER_VARS: &[&str] = &[
    "rootUrl",
    "rootUrlNoSlash",
    "titlePrefix",
    "path",
    "pathActions",
    "viewToggle",
    "viewQuery",
    "dirQuery",
    "staticUri",
    "sort_namedirfirst_next",
    "sort_namedirfirst_icon",
    "sort_name_next",
    "sort_name_icon",
    "sort_sizedirfirst_next",
    "sort_sizedirfirst_icon",
    "sort_size_next",
    "sort_size_icon",
    "sort_timedirfirst_next",
    "sort_timedirfirst_icon",
    "sort_time_next",
    "sort_time_icon",
];

/// What an entry (a row of the list, a tile of the grid) can use.
pub const ENTRY_VARS: &[&str] = &[
    "file_name",
    "file_url",
    "file_size",
    "file_mtime",
    "file_type",
    "file_kind",
    "file_actions",
    "file_thumb",
    "file_media",
];

const BUILTINS: &[(&str, &str)] = &[
    ("header", include_str!("../../../templates/header.html")),
    ("header_pre", include_str!("../../../templates/header_pre.html")),
    ("header_post", include_str!("../../../templates/header_post.html")),
    ("footer", include_str!("../../../templates/footer.html")),
    ("list_pre", include_str!("../../../templates/list_pre.html")),
    ("list_post", include_str!("../../../templates/list_post.html")),
    ("grid_pre", include_str!("../../../templates/grid_pre.html")),
    ("grid_post", include_str!("../../../templates/grid_post.html")),
    ("entry", include_str!("../../../templates/entry.html")),
    ("entry_grid", include_str!("../../../templates/entry_grid.html")),
];

static PARSED_BUILTINS: LazyLock<Vec<(&'static str, Template)>> = LazyLock::new(|| {
    BUILTINS
        .iter()
        .map(|(name, _)| (*name, Template::builtin(name).expect("built-in templates parse")))
        .collect()
});

/// How deep `[[...]]` may nest, against include loops.
const MAX_INCLUDE_DEPTH: usize = 16;

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Segment {
    Text(String),
    /// A listing value or (with a leading `$`) an nginx variable
    Var {
        name: String,
        raw: bool,
    },
}

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct Template {
    segments: Vec<Segment>,
}

impl Template {
    /// A built-in template, by name (`header`, `footer`, `entry`, ...).
    pub fn builtin(name: &str) -> Result<Self, String> {
        Self::parse(
            &expand_includes(builtin_source(name)?, None, 0)?,
            &[HEADER_VARS, ENTRY_VARS].concat(),
        )
    }

    /// A built-in template, parsed once.
    ///
    /// # Panics
    /// If there's no built-in template of that name.
    #[must_use]
    pub fn builtin_ref(name: &str) -> &'static Self {
        PARSED_BUILTINS
            .iter()
            .find(|(n, _)| *n == name)
            .map(|(_, t)| t)
            .expect("a built-in template")
    }

    /// Reads a template file and the files it includes.
    pub fn load(path: &Path) -> Result<Self, String> {
        let source = fs::read_to_string(path).map_err(|e| format!("{}: {e}", path.display()))?;
        let text = expand_includes(&source, path.parent(), 0)?;
        Self::parse(&text, HEADER_VARS).map_err(|e| format!("{}: {e}", path.display()))
    }

    /// Parses expanded template text, allowing the listing values in `known`.
    fn parse(text: &str, known: &[&str]) -> Result<Self, String> {
        let mut segments = Vec::new();
        let mut rest = text;
        while let Some(start) = rest.find("{{") {
            let raw = rest[start..].starts_with("{{{");
            let open = if raw { 3 } else { 2 };
            let inner = &rest[start + open..];
            let end = inner
                .find('}')
                .ok_or_else(|| format!("unclosed tag {:?}", &rest[start..]))?;
            let name = inner[..end].trim();
            let closing = inner[end..].bytes().take(3).take_while(|&b| b == b'}').count();
            if closing != open {
                return Err(format!(
                    "mismatched braces in {:?}",
                    &rest[start..start + open + end + closing]
                ));
            }
            if name.is_empty() {
                return Err("empty tag".to_owned());
            }
            if !name.starts_with('$') && !known.contains(&name) {
                return Err(format!(
                    "unknown value {{{{{name}}}}} (an nginx variable needs a $)"
                ));
            }
            if !rest[..start].is_empty() {
                segments.push(Segment::Text(rest[..start].to_owned()));
            }
            segments.push(Segment::Var {
                name: name.to_owned(),
                raw,
            });
            rest = &inner[end + closing..];
        }
        if !rest.is_empty() {
            segments.push(Segment::Text(rest.to_owned()));
        }
        Ok(Self { segments })
    }

    #[must_use]
    pub fn segments(&self) -> &[Segment] {
        &self.segments
    }

    /// The nginx variables (without the `$`) the template uses.
    pub fn nginx_variables(&self) -> impl Iterator<Item = &str> {
        self.segments.iter().filter_map(|s| match s {
            Segment::Var { name, .. } => name.strip_prefix('$'),
            Segment::Text(_) => None,
        })
    }

    /// Renders into `out`; `lookup` gives each value (`None`: empty).
    pub fn render_into<F>(&self, out: &mut String, mut lookup: F)
    where
        F: FnMut(&str) -> Option<String>,
    {
        for segment in &self.segments {
            match segment {
                Segment::Text(text) => out.push_str(text),
                Segment::Var { name, raw } => {
                    if let Some(value) = lookup(name) {
                        if *raw {
                            out.push_str(&value);
                        } else {
                            crate::encode::html_into(out, &value);
                        }
                    }
                }
            }
        }
    }
}

fn builtin_source(name: &str) -> Result<&'static str, String> {
    BUILTINS
        .iter()
        .find(|(n, _)| *n == name)
        .map(|(_, s)| *s)
        .ok_or_else(|| format!("no built-in template {name:?}"))
}

/// Replaces every `[[...]]` with the template it names, recursively.
fn expand_includes(text: &str, dir: Option<&Path>, depth: usize) -> Result<String, String> {
    if depth > MAX_INCLUDE_DEPTH {
        return Err("includes nest too deep (a loop?)".to_owned());
    }
    let mut out = String::with_capacity(text.len());
    let mut rest = text;
    while let Some(start) = rest.find("[[") {
        let end = rest[start..]
            .find("]]")
            .ok_or_else(|| format!("unclosed include {:?}", &rest[start..]))?
            + start;
        let target = rest[start + 2..end].trim();
        out.push_str(&rest[..start]);
        if let Some(name) = target.strip_prefix('@') {
            out.push_str(&expand_includes(builtin_source(name)?, None, depth + 1)?);
        } else {
            let path = match dir {
                Some(dir) => dir.join(target),
                None => PathBuf::from(target),
            };
            let source = fs::read_to_string(&path).map_err(|e| format!("include {}: {e}", path.display()))?;
            out.push_str(&expand_includes(&source, path.parent(), depth + 1)?);
        }
        rest = &rest[end + 2..];
    }
    out.push_str(rest);
    Ok(out)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn render(t: &Template, values: &[(&str, &str)]) -> String {
        let mut out = String::new();
        t.render_into(&mut out, |name| {
            values
                .iter()
                .find(|(n, _)| *n == name)
                .map(|(_, v)| (*v).to_owned())
        });
        out
    }

    #[test]
    fn escapes_double_and_keeps_triple() {
        let t = Template::parse("<p>{{path}}</p>{{{ pathActions }}}", HEADER_VARS).unwrap();
        assert_eq!(
            render(&t, &[("path", "<b>"), ("pathActions", "<i>")]),
            "<p>&lt;b&gt;</p><i>"
        );
        // Missing values render as nothing
        assert_eq!(render(&t, &[]), "<p></p>");
    }

    #[test]
    fn nginx_variables() {
        let t = Template::parse("{{$host}} {{{$arch_mirror_id}}} {{path}}", HEADER_VARS).unwrap();
        assert_eq!(
            t.nginx_variables().collect::<Vec<_>>(),
            ["host", "arch_mirror_id"]
        );
        assert_eq!(
            render(&t, &[("$host", "a&b"), ("$arch_mirror_id", "<x>"), ("path", "/")]),
            "a&amp;b <x> /"
        );
    }

    #[test]
    fn rejects_bad_tags() {
        assert!(
            Template::parse("{{nope}}", HEADER_VARS)
                .unwrap_err()
                .contains("unknown value")
        );
        assert!(
            Template::parse("{{file_name}}", HEADER_VARS).is_err(),
            "entry values aren't in the header"
        );
        assert!(
            Template::parse("{{{path}}", HEADER_VARS)
                .unwrap_err()
                .contains("mismatched")
        );
        assert!(
            Template::parse("{{path}}}", HEADER_VARS)
                .unwrap_err()
                .contains("mismatched")
        );
        assert!(
            Template::parse("{{path", HEADER_VARS)
                .unwrap_err()
                .contains("unclosed")
        );
        assert!(Template::parse("{{ }}", HEADER_VARS).is_err());
        // Single braces are plain text (CSS, scripts)
        assert_eq!(
            Template::parse("a { b } }", HEADER_VARS).unwrap().segments(),
            [Segment::Text("a { b } }".to_owned())]
        );
    }

    #[test]
    fn builtins_parse() {
        for (name, _) in BUILTINS {
            Template::builtin(name).unwrap_or_else(|e| panic!("{name}: {e}"));
        }
        assert!(Template::builtin("nope").is_err());
    }

    #[test]
    fn includes_files_and_builtins() {
        let dir = tempfile::tempdir().unwrap();
        std::fs::create_dir(dir.path().join("sub")).unwrap();
        std::fs::write(
            dir.path().join("sub/part.html"),
            "<i>{{path}}</i>[[../leaf.html]]",
        )
        .unwrap();
        std::fs::write(dir.path().join("leaf.html"), "leaf").unwrap();
        let main = dir.path().join("main.html");
        std::fs::write(&main, "[[@footer]]|[[ sub/part.html ]]|{{$host}}").unwrap();
        let t = Template::load(&main).unwrap();
        assert_eq!(
            render(&t, &[("path", "/x/"), ("$host", "h")]),
            "  </body>\n</html>\n|<i>/x/</i>leaf|h"
        );

        // Absolute includes too
        let abs = dir.path().join("abs.html");
        std::fs::write(&abs, format!("[[{}]]", dir.path().join("leaf.html").display())).unwrap();
        assert_eq!(render(&Template::load(&abs).unwrap(), &[]), "leaf");
    }

    #[test]
    fn include_errors() {
        let dir = tempfile::tempdir().unwrap();
        let looped = dir.path().join("loop.html");
        std::fs::write(&looped, "[[loop.html]]").unwrap();
        assert!(Template::load(&looped).unwrap_err().contains("too deep"));

        let missing = dir.path().join("missing.html");
        std::fs::write(&missing, "[[nothere.html]]").unwrap();
        assert!(Template::load(&missing).unwrap_err().contains("nothere.html"));

        let unclosed = dir.path().join("unclosed.html");
        std::fs::write(&unclosed, "[[x.html").unwrap();
        assert!(
            Template::load(&unclosed)
                .unwrap_err()
                .contains("unclosed include")
        );

        let bad = dir.path().join("bad.html");
        std::fs::write(&bad, "{{typo}}").unwrap();
        let err = Template::load(&bad).unwrap_err();
        assert!(err.contains("bad.html") && err.contains("typo"), "{err}");

        assert!(Template::load(&dir.path().join("none.html")).is_err());
    }
}
