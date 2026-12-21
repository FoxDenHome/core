//! The listing's sort orders (`?sort=<method>&order=asc|desc`).

use std::cmp::Ordering;

use crate::listing::Entry;

pub const DEFAULT: &str = "namedirfirst";

/// Every method, as the templates' `sort_<method>_next` and `sort_<method>_icon` name them.
pub const METHODS: &[&str] = &[
    "namedirfirst",
    "name",
    "sizedirfirst",
    "size",
    "timedirfirst",
    "time",
];

fn dir_first(a: &Entry, b: &Entry) -> Ordering {
    b.is_dir.cmp(&a.is_dir)
}

fn by_name(a: &Entry, b: &Entry) -> Ordering {
    a.name.cmp(&b.name)
}

fn by_size(a: &Entry, b: &Entry) -> Ordering {
    a.size.unwrap_or(0).cmp(&b.size.unwrap_or(0))
}

fn by_time(a: &Entry, b: &Entry) -> Ordering {
    a.mtime.unwrap_or(0).cmp(&b.mtime.unwrap_or(0))
}

/// The sort a request asked for: the method (the default for an unknown one) and whether
/// it's ascending.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Sort {
    pub method: &'static str,
    pub ascending: bool,
    /// Whether the request named a sort at all (then links keep it)
    pub explicit: bool,
}

impl Sort {
    #[must_use]
    pub fn from_args(sort: Option<&str>, order: Option<&str>) -> Self {
        let sort = sort.filter(|s| !s.is_empty());
        Self {
            method: sort
                .and_then(|s| METHODS.iter().find(|m| **m == s))
                .copied()
                .unwrap_or(DEFAULT),
            ascending: order != Some("desc"),
            explicit: sort.is_some(),
        }
    }

    /// The query that keeps this sort on links ("" for the default URL).
    #[must_use]
    pub fn query(&self) -> String {
        if self.explicit {
            format!(
                "sort={}&order={}",
                self.method,
                if self.ascending { "asc" } else { "desc" }
            )
        } else {
            String::new()
        }
    }

    /// The order a header link of `method` asks for next.
    #[must_use]
    pub fn next(&self, method: &str) -> &'static str {
        if method == self.method && self.ascending {
            "desc"
        } else {
            "asc"
        }
    }

    /// The arrow by a header link of `method`.
    #[must_use]
    pub fn icon(&self, method: &str) -> &'static str {
        match (method == self.method, self.ascending) {
            (false, _) => "",
            (true, true) => "icon-arrow-up",
            (true, false) => "icon-arrow-down",
        }
    }

    pub fn apply(&self, entries: &mut [Entry]) {
        let key: fn(&Entry, &Entry) -> Ordering = match self.method {
            "sizedirfirst" | "size" => by_size,
            "timedirfirst" | "time" => by_time,
            _ => by_name,
        };
        let dirs_first = self.method.ends_with("dirfirst");
        let ascending = self.ascending;
        entries.sort_by(|a, b| {
            let first = if dirs_first {
                dir_first(a, b)
            } else {
                Ordering::Equal
            };
            first.then_with(|| if ascending { key(a, b) } else { key(b, a) })
        });
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn entry(name: &str, is_dir: bool, size: u64, mtime: i64) -> Entry {
        Entry {
            name: name.as_bytes().to_vec(),
            is_dir,
            size: Some(size),
            mtime: Some(mtime),
        }
    }

    fn names(entries: &[Entry]) -> Vec<String> {
        entries
            .iter()
            .map(|e| String::from_utf8_lossy(&e.name).into_owned())
            .collect()
    }

    fn sorted(sort: &str, order: &str) -> Vec<String> {
        let mut entries = vec![
            entry("b.txt", false, 10, 300),
            entry("A-dir", true, 4096, 100),
            entry("a.txt", false, 30, 200),
            entry("c-dir", true, 4096, 50),
            Entry {
                name: b"broken".to_vec(),
                is_dir: false,
                size: None,
                mtime: None,
            },
        ];
        Sort::from_args(Some(sort), Some(order)).apply(&mut entries);
        names(&entries)
    }

    #[test]
    fn orders() {
        assert_eq!(
            sorted("namedirfirst", "asc"),
            ["A-dir", "c-dir", "a.txt", "b.txt", "broken"]
        );
        assert_eq!(
            sorted("namedirfirst", "desc"),
            ["c-dir", "A-dir", "broken", "b.txt", "a.txt"]
        );
        assert_eq!(
            sorted("name", "asc"),
            ["A-dir", "a.txt", "b.txt", "broken", "c-dir"]
        );
        assert_eq!(
            sorted("size", "asc"),
            ["broken", "b.txt", "a.txt", "A-dir", "c-dir"]
        );
        assert_eq!(
            sorted("sizedirfirst", "desc"),
            ["A-dir", "c-dir", "a.txt", "b.txt", "broken"]
        );
        assert_eq!(
            sorted("time", "desc"),
            ["b.txt", "a.txt", "A-dir", "c-dir", "broken"]
        );
        assert_eq!(
            sorted("timedirfirst", "asc"),
            ["c-dir", "A-dir", "broken", "a.txt", "b.txt"]
        );
        // Unknown methods sort by the default
        assert_eq!(sorted("bogus", "asc"), sorted("namedirfirst", "asc"));
    }

    #[test]
    fn links() {
        let default = Sort::from_args(None, None);
        assert_eq!(
            default,
            Sort {
                method: DEFAULT,
                ascending: true,
                explicit: false
            }
        );
        assert_eq!(default.query(), "");
        assert_eq!(default.next("namedirfirst"), "desc");
        assert_eq!(default.next("time"), "asc");
        assert_eq!(default.icon("namedirfirst"), "icon-arrow-up");
        assert_eq!(default.icon("time"), "");

        let time_desc = Sort::from_args(Some("time"), Some("desc"));
        assert_eq!(time_desc.query(), "sort=time&order=desc");
        assert_eq!(time_desc.next("time"), "asc");
        assert_eq!(time_desc.icon("time"), "icon-arrow-down");

        // An unknown method is named in links as the default it fell back to
        assert_eq!(
            Sort::from_args(Some("x"), Some("up")).query(),
            "sort=namedirfirst&order=asc"
        );
        assert!(!Sort::from_args(Some(""), None).explicit);
    }
}
