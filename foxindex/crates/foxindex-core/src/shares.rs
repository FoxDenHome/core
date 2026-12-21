//! Anonymous share links (nasweb's): `?mkshare=y` on a file or directory makes a link
//! `/_share/<token>/[<file name>]` that works without a login until it expires (at most a
//! week) or is revoked (`?revoke=y` on it).
//!
//! The token is the shared path and its expiry, encrypted and authenticated with AES-128-GCM
//! under the server's key: a random 16-byte IV, then the ciphertext and tag of the expiry
//! (6 bytes, little-endian Unix seconds) followed by the path, all base64url. The IV is the
//! share's id in the revocation list.

use std::fmt::Write as _;
use std::fs::{self, File, OpenOptions};
use std::io::{self, Read, Seek, Write};
use std::os::fd::AsRawFd;
use std::path::{Path, PathBuf};

use aes_gcm::AesGcm;
use aes_gcm::aead::generic_array::GenericArray;
use aes_gcm::aead::generic_array::typenum::U16;
use aes_gcm::aead::{Aead, KeyInit};
use aes_gcm::aes::Aes128;
use base64::Engine;
use base64::engine::DecodePaddingMode;
use base64::engine::general_purpose::{GeneralPurpose, GeneralPurposeConfig, STANDARD, URL_SAFE_NO_PAD};

/// The longest a share may last.
pub const MAX_DURATION: u64 = 7 * 24 * 3600;
/// How long a share lasts without `?duration=`.
pub const DEFAULT_DURATION: u64 = 3600;

const IV_LEN: usize = 16;
const EXPIRY_LEN: usize = 6;

type Cipher = AesGcm<Aes128, U16>;

/// base64url, with or without padding.
const URL_SAFE_LENIENT: GeneralPurpose = GeneralPurpose::new(
    &base64::alphabet::URL_SAFE,
    GeneralPurposeConfig::new().with_decode_padding_mode(DecodePaddingMode::Indifferent),
);

/// The server's share key.
#[derive(Clone)]
pub struct Key(Cipher);

impl std::fmt::Debug for Key {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("Key(..)")
    }
}

impl Key {
    #[must_use]
    pub fn new(raw: &[u8; 16]) -> Self {
        Self(Cipher::new(GenericArray::from_slice(raw)))
    }

    /// Reads a key file: 16 raw bytes, or their base64 (a line of text).
    pub fn load(path: &Path) -> Result<Self, String> {
        let data = fs::read(path).map_err(|e| format!("{}: {e}", path.display()))?;
        let raw = if data.len() == 16 {
            data
        } else {
            STANDARD
                .decode(data.trim_ascii())
                .map_err(|_| format!("{}: neither 16 bytes nor their base64", path.display()))?
        };
        let raw: [u8; 16] = raw
            .try_into()
            .map_err(|_| format!("{}: the key must be 16 bytes", path.display()))?;
        Ok(Self::new(&raw))
    }

    /// Makes the token of a share of `path_prefix` (a directory's ends with a `/`).
    #[must_use]
    pub fn seal(&self, path_prefix: &[u8], expiry: u64, iv: &[u8; IV_LEN]) -> String {
        let mut plain = expiry.to_le_bytes()[..EXPIRY_LEN].to_vec();
        plain.extend_from_slice(path_prefix);
        let sealed = self
            .0
            .encrypt(GenericArray::from_slice(iv), plain.as_slice())
            .expect("AES-GCM encrypts");
        let mut token = iv.to_vec();
        token.extend_from_slice(&sealed);
        URL_SAFE_NO_PAD.encode(token)
    }

    /// Opens a token: what it shares, if it's ours, unexpired at `now` and not revoked.
    pub fn open(
        &self,
        token: &str,
        now: u64,
        revocations: Option<&Revocations>,
    ) -> Result<Share, ShareError> {
        let token = URL_SAFE_LENIENT
            .decode(token)
            .map_err(|_| ShareError::Malformed)?;
        if token.len() <= IV_LEN {
            return Err(ShareError::Malformed);
        }
        let (iv, sealed) = token.split_at(IV_LEN);
        let id = URL_SAFE_NO_PAD.encode(iv);
        if revocations.is_some_and(|r| r.contains(&id, now)) {
            return Err(ShareError::Revoked);
        }
        let plain = self
            .0
            .decrypt(GenericArray::from_slice(iv), sealed)
            .map_err(|_| ShareError::Invalid)?;
        if plain.len() <= EXPIRY_LEN {
            return Err(ShareError::Invalid);
        }
        let mut expiry = [0u8; 8];
        expiry[..EXPIRY_LEN].copy_from_slice(&plain[..EXPIRY_LEN]);
        let expiry = u64::from_le_bytes(expiry);
        if expiry <= now {
            return Err(ShareError::Expired);
        }
        Ok(Share {
            id,
            expiry,
            path_prefix: plain[EXPIRY_LEN..].to_vec(),
        })
    }
}

/// An opened share.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Share {
    /// Its id in the revocation list
    pub id: String,
    /// Unix seconds
    pub expiry: u64,
    /// The shared file, or directory (ending with a `/`)
    pub path_prefix: Vec<u8>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ShareError {
    Malformed,
    Invalid,
    Revoked,
    Expired,
}

impl ShareError {
    /// The HTTP status and message for it.
    #[must_use]
    pub fn response(self) -> (u16, &'static str) {
        match self {
            Self::Malformed => (400, "Truncated or malformed token"),
            Self::Invalid => (400, "Invalid token"),
            Self::Revoked => (403, "This share has been revoked"),
            Self::Expired => (403, "Share outside of validity window"),
        }
    }
}

/// `?duration=` in seconds: leading digits, 1 up to [`MAX_DURATION`].
#[must_use]
pub fn parse_duration(arg: Option<&str>) -> Option<u64> {
    let Some(arg) = arg.filter(|a| !a.is_empty()) else {
        return Some(DEFAULT_DURATION);
    };
    let digits = arg
        .find(|c: char| !c.is_ascii_digit())
        .map_or(arg, |end| &arg[..end]);
    let duration: u64 = digits.parse().ok()?;
    (1..=MAX_DURATION).contains(&duration).then_some(duration)
}

/// The share link of a token: a file's carries its name, so a download gets it.
#[must_use]
pub fn share_url(token: &str, target: &[u8], is_dir: bool) -> String {
    let name: &[u8] = if is_dir {
        b""
    } else {
        target.rsplit(|&b| b == b'/').next().unwrap_or(target)
    };
    format!("/_share/{token}/{}", crate::encode::uri_component(name))
}

/// A JSON string literal.
#[must_use]
pub fn json_string(s: &str) -> String {
    let mut out = String::with_capacity(s.len() + 2);
    out.push('"');
    for c in s.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            c if u32::from(c) < 0x20 => {
                let _ = write!(out, "\\u{:04x}", u32::from(c));
            }
            c => out.push(c),
        }
    }
    out.push('"');
    out
}

/// What a request under `/_share/` gets.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum View {
    /// `?revoke=y`
    Revoke(Share),
    /// The shared file, or one in the shared directory
    File(Vec<u8>),
    /// A thumbnail of it
    Thumb(Vec<u8>),
    /// A directory in the share
    Listing {
        dir: Vec<u8>,
        base: Vec<u8>,
        base_url: String,
        title_prefix: String,
    },
}

/// Where a share request goes. `rest` is the request's (decoded) URI after `/_share/`:
/// "<token>/<path in the share>".
pub fn plan_view(
    key: &Key,
    revocations: Option<&Revocations>,
    rest: &[u8],
    now: u64,
    revoke: bool,
    thumb: bool,
) -> Result<View, ShareError> {
    let (token, inner) = match rest.iter().position(|&b| b == b'/') {
        Some(slash) => (&rest[..slash], &rest[slash + 1..]),
        None => (rest, &b""[..]),
    };
    let token = std::str::from_utf8(token).map_err(|_| ShareError::Malformed)?;
    let share = key.open(token, now, revocations)?;
    if revoke {
        return Ok(View::Revoke(share));
    }
    let prefix = share.path_prefix;
    if prefix.last() != Some(&b'/') {
        // A file: whatever the name after the token
        return Ok(if thumb {
            View::Thumb(prefix)
        } else {
            View::File(prefix)
        });
    }
    // nginx has resolved dot segments already; never leave the share anyway
    if inner.split(|&b| b == b'/').any(|part| part == b"..") || inner.contains(&0) {
        return Err(ShareError::Malformed);
    }
    let mut target = prefix.clone();
    target.extend_from_slice(inner);
    if target.last() == Some(&b'/') {
        let trimmed = prefix.strip_suffix(b"/").unwrap_or(&prefix);
        let name = String::from_utf8_lossy(trimmed.rsplit(|&b| b == b'/').next().unwrap_or(b""));
        let name = if name.is_empty() { "SHARE".into() } else { name };
        return Ok(View::Listing {
            dir: target,
            base: prefix.clone(),
            base_url: format!("/_share/{token}/"),
            title_prefix: format!("[{name}]"),
        });
    }
    Ok(if thumb {
        View::Thumb(target)
    } else {
        View::File(target)
    })
}

/// The revoked shares, in a file every nginx worker reads and writes (one "<id> <expiry>"
/// per line, under an flock). Expired ones are dropped when the next one is revoked.
#[derive(Debug, Clone)]
pub struct Revocations {
    path: PathBuf,
}

/// Holds an flock until dropped.
struct Locked(File);

impl Locked {
    fn new(file: File, exclusive: bool) -> io::Result<Self> {
        let op = if exclusive { libc::LOCK_EX } else { libc::LOCK_SH };
        // SAFETY: flock on an open file descriptor
        if unsafe { libc::flock(file.as_raw_fd(), op) } != 0 {
            return Err(io::Error::last_os_error());
        }
        Ok(Self(file))
    }
}

impl Drop for Locked {
    fn drop(&mut self) {
        // SAFETY: as above; closing would unlock too
        unsafe { libc::flock(self.0.as_raw_fd(), libc::LOCK_UN) };
    }
}

fn parse_revocations(text: &str, now: u64) -> impl Iterator<Item = (&str, u64)> {
    text.lines().filter_map(move |line| {
        let (id, expiry) = line.split_once(' ')?;
        let expiry: u64 = expiry.trim().parse().ok()?;
        (expiry > now).then_some((id, expiry))
    })
}

impl Revocations {
    #[must_use]
    pub fn new(path: PathBuf) -> Self {
        Self { path }
    }

    fn read(file: &mut File) -> io::Result<String> {
        let mut text = String::new();
        file.read_to_string(&mut text)?;
        Ok(text)
    }

    /// Whether the share `id` is revoked (an unreadable list counts as everything revoked).
    #[must_use]
    pub fn contains(&self, id: &str, now: u64) -> bool {
        let check = || -> io::Result<bool> {
            let file = match File::open(&self.path) {
                Ok(file) => file,
                Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok(false),
                Err(e) => return Err(e),
            };
            let mut locked = Locked::new(file, false)?;
            let text = Self::read(&mut locked.0)?;
            Ok(parse_revocations(&text, now).any(|(i, _)| i == id))
        };
        check().unwrap_or(true)
    }

    /// Revokes a share until it would have expired anyway.
    pub fn revoke(&self, share: &Share, now: u64) -> io::Result<()> {
        let file = OpenOptions::new()
            .read(true)
            .write(true)
            .create(true)
            .truncate(false)
            .open(&self.path)?;
        let mut locked = Locked::new(file, true)?;
        let text = Self::read(&mut locked.0)?;
        let mut out = String::new();
        for (id, expiry) in parse_revocations(&text, now) {
            if id != share.id {
                let _ = writeln!(out, "{id} {expiry}");
            }
        }
        let _ = writeln!(out, "{} {}", share.id, share.expiry);
        locked.0.set_len(0)?;
        locked.0.rewind()?;
        locked.0.write_all(out.as_bytes())?;
        locked.0.sync_data()
    }
}

/// A random IV for a new token.
pub fn random_iv() -> io::Result<[u8; IV_LEN]> {
    let mut iv = [0u8; IV_LEN];
    File::open("/dev/urandom")?.read_exact(&mut iv)?;
    Ok(iv)
}

#[cfg(test)]
mod tests {
    use super::*;

    const NOW: u64 = 1_700_000_000;

    fn key() -> Key {
        Key::new(b"0123456789abcdef")
    }

    fn token(prefix: &[u8], expiry: u64) -> String {
        key().seal(prefix, expiry, &[7; 16])
    }

    #[test]
    fn round_trip() {
        let t = token(b"/data/photos/", NOW + 60);
        assert!(!t.contains('=') && !t.contains('+') && !t.contains('/'), "{t}");
        let share = key().open(&t, NOW, None).unwrap();
        assert_eq!(share.path_prefix, b"/data/photos/");
        assert_eq!(share.expiry, NOW + 60);
        assert_eq!(share.id, URL_SAFE_NO_PAD.encode([7; 16]));
        // Padded base64url is fine too
        let padded = URL_SAFE_LENIENT.encode(URL_SAFE_LENIENT.decode(&t).unwrap());
        let padded =
            base64::engine::general_purpose::URL_SAFE.encode(URL_SAFE_LENIENT.decode(&padded).unwrap());
        assert!(key().open(&padded, NOW, None).is_ok());
    }

    #[test]
    fn rejects() {
        let t = token(b"/data/x", NOW + 60);
        assert_eq!(key().open(&t, NOW + 60, None), Err(ShareError::Expired));
        assert_eq!(
            Key::new(b"fedcba9876543210").open(&t, NOW, None),
            Err(ShareError::Invalid)
        );
        assert_eq!(key().open("!!!", NOW, None), Err(ShareError::Malformed));
        assert_eq!(
            key().open(&URL_SAFE_NO_PAD.encode([1; 16]), NOW, None),
            Err(ShareError::Malformed)
        );
        // A flipped bit
        let mut raw = URL_SAFE_NO_PAD.decode(&t).unwrap();
        raw[20] ^= 1;
        assert_eq!(
            key().open(&URL_SAFE_NO_PAD.encode(raw), NOW, None),
            Err(ShareError::Invalid)
        );
        assert_eq!(
            ShareError::Revoked.response(),
            (403, "This share has been revoked")
        );
    }

    #[test]
    fn key_files() {
        let dir = tempfile::tempdir().unwrap();
        let raw = dir.path().join("raw");
        fs::write(&raw, b"0123456789abcdef").unwrap();
        let b64 = dir.path().join("b64");
        fs::write(&b64, format!("{}\n", STANDARD.encode(b"0123456789abcdef"))).unwrap();
        let t = token(b"/x", NOW + 1);
        assert!(Key::load(&raw).unwrap().open(&t, NOW, None).is_ok());
        assert!(Key::load(&b64).unwrap().open(&t, NOW, None).is_ok());
        let short = dir.path().join("short");
        fs::write(&short, STANDARD.encode(b"short")).unwrap();
        assert!(Key::load(&short).unwrap_err().contains("16 bytes"));
        assert!(Key::load(&dir.path().join("none")).is_err());
        assert_eq!(format!("{:?}", key()), "Key(..)");
    }

    #[test]
    fn durations() {
        assert_eq!(parse_duration(None), Some(3600));
        assert_eq!(parse_duration(Some("")), Some(3600));
        assert_eq!(parse_duration(Some("60")), Some(60));
        assert_eq!(parse_duration(Some("90s")), Some(90));
        assert_eq!(parse_duration(Some("604800")), Some(604_800));
        assert_eq!(parse_duration(Some("604801")), None);
        assert_eq!(parse_duration(Some("0")), None);
        assert_eq!(parse_duration(Some("-5")), None);
        assert_eq!(parse_duration(Some("x")), None);
    }

    #[test]
    fn urls_and_json() {
        assert_eq!(share_url("tok", b"/data/a b.txt", false), "/_share/tok/a%20b.txt");
        assert_eq!(share_url("tok", b"/data/dir", true), "/_share/tok/");
        assert_eq!(json_string("a\"b\\c\nd\u{1}é"), r#""a\"b\\c\nd\u0001é""#);
    }

    #[test]
    fn views() {
        let k = key();
        let dir = token(b"/data/Photos/", NOW + 60);
        let file = token(b"/data/doc.pdf", NOW + 60);
        let plan = |rest: String, revoke, thumb| plan_view(&k, None, rest.as_bytes(), NOW, revoke, thumb);

        assert_eq!(
            plan(format!("{dir}/"), false, false),
            Ok(View::Listing {
                dir: b"/data/Photos/".to_vec(),
                base: b"/data/Photos/".to_vec(),
                base_url: format!("/_share/{dir}/"),
                title_prefix: "[Photos]".to_owned(),
            })
        );
        assert!(
            matches!(plan(format!("{dir}/2024/"), false, false), Ok(View::Listing { dir, .. }) if dir == b"/data/Photos/2024/")
        );
        assert_eq!(
            plan(format!("{dir}/2024/a.jpg"), false, false),
            Ok(View::File(b"/data/Photos/2024/a.jpg".to_vec()))
        );
        assert_eq!(
            plan(format!("{dir}/a.jpg"), false, true),
            Ok(View::Thumb(b"/data/Photos/a.jpg".to_vec()))
        );
        assert_eq!(
            plan(format!("{dir}/../secret"), false, false),
            Err(ShareError::Malformed)
        );
        // A shared file, whatever the name after the token
        assert_eq!(
            plan(format!("{file}/doc.pdf"), false, false),
            Ok(View::File(b"/data/doc.pdf".to_vec()))
        );
        assert_eq!(
            plan(format!("{file}/other"), false, true),
            Ok(View::Thumb(b"/data/doc.pdf".to_vec()))
        );
        assert!(
            matches!(plan(file.clone(), true, false), Ok(View::Revoke(s)) if s.path_prefix == b"/data/doc.pdf")
        );
        // The root of the filesystem shared: no name
        let root = token(b"/", NOW + 60);
        assert!(
            matches!(plan(format!("{root}/"), false, false), Ok(View::Listing { title_prefix, .. }) if title_prefix == "[SHARE]")
        );
    }

    #[test]
    fn revocation_list() {
        let dir = tempfile::tempdir().unwrap();
        let list = Revocations::new(dir.path().join("revoked"));
        let k = key();
        let t = token(b"/data/x", NOW + 100);
        let share = k.open(&t, NOW, Some(&list)).unwrap();
        list.revoke(&share, NOW).unwrap();
        assert_eq!(k.open(&t, NOW, Some(&list)), Err(ShareError::Revoked));
        // Revoking again keeps one line
        list.revoke(&share, NOW).unwrap();
        assert_eq!(
            fs::read_to_string(dir.path().join("revoked"))
                .unwrap()
                .lines()
                .count(),
            1
        );

        // Expired entries go with the next revocation
        let other = Share {
            id: "other".to_owned(),
            expiry: NOW + 500,
            path_prefix: b"/y".to_vec(),
        };
        list.revoke(&other, NOW + 200).unwrap();
        assert_eq!(
            fs::read_to_string(dir.path().join("revoked")).unwrap(),
            format!("other {}\n", NOW + 500)
        );
        assert!(list.contains("other", NOW + 200));
        assert!(!list.contains("other", NOW + 500));

        // Unreadable: nothing passes
        let broken = Revocations::new(dir.path().to_path_buf());
        assert!(broken.contains("anything", NOW));
        assert_ne!(random_iv().unwrap(), random_iv().unwrap());
    }
}
