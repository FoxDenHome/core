//! HTML and URL escaping, as the listing's links and attributes need it.

use std::fmt::Write;

/// Escapes `& < > " '` for HTML text and attribute values.
#[must_use]
pub fn html(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    html_into(&mut out, s);
    out
}

/// [`html`], appending to `out`.
pub fn html_into(out: &mut String, s: &str) {
    for c in s.chars() {
        match c {
            '&' => out.push_str("&amp;"),
            '<' => out.push_str("&lt;"),
            '>' => out.push_str("&gt;"),
            '"' => out.push_str("&quot;"),
            '\'' => out.push_str("&#39;"),
            _ => out.push(c),
        }
    }
}

/// What JavaScript's `encodeURIComponent` leaves alone.
fn is_unreserved(b: u8) -> bool {
    b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'.' | b'!' | b'~' | b'*' | b'\'' | b'(' | b')')
}

/// Percent-encodes everything but the unreserved characters, like `encodeURIComponent`, but
/// over bytes: a file name that isn't UTF-8 still gets a link that leads back to it.
#[must_use]
pub fn uri_component(bytes: &[u8]) -> String {
    let mut out = String::with_capacity(bytes.len());
    for &b in bytes {
        if is_unreserved(b) {
            out.push(char::from(b));
        } else {
            // Writing to a String can't fail
            let _ = write!(out, "%{b:02X}");
        }
    }
    out
}

/// [`uri_component`] of every segment of a path, keeping the slashes.
#[must_use]
pub fn path(bytes: &[u8]) -> String {
    let mut out = String::with_capacity(bytes.len());
    for (i, part) in bytes.split(|&b| b == b'/').enumerate() {
        if i > 0 {
            out.push('/');
        }
        out.push_str(&uri_component(part));
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn html_escapes_all_five() {
        assert_eq!(
            html(r#"<a href="x">Tom & Jerry's</a>"#),
            "&lt;a href=&quot;x&quot;&gt;Tom &amp; Jerry&#39;s&lt;/a&gt;"
        );
        assert_eq!(html("plain ünïcode"), "plain ünïcode");
    }

    #[test]
    fn uri_component_matches_encode_uri_component() {
        assert_eq!(uri_component(b"a b/c?d=e&f#g"), "a%20b%2Fc%3Fd%3De%26f%23g");
        assert_eq!(uri_component(b"-_.!~*'()"), "-_.!~*'()");
        assert_eq!(uri_component("Pokémon".as_bytes()), "Pok%C3%A9mon");
        assert_eq!(uri_component(b"100%"), "100%25");
        // Not UTF-8: still one escape per byte
        assert_eq!(uri_component(b"\xff\xfe"), "%FF%FE");
    }

    #[test]
    fn path_keeps_slashes() {
        assert_eq!(
            path(b"/games/Mega Drive/Sonic (USA).md"),
            "/games/Mega%20Drive/Sonic%20(USA).md"
        );
        assert_eq!(path(b"/"), "/");
        assert_eq!(path(b""), "");
        assert_eq!(path(b"a?b/c#d/"), "a%3Fb/c%23d/");
    }
}
