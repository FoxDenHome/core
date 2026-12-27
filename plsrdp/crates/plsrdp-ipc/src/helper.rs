//! Messages between `plsrdpd` and the root `plsrdp-helper`.

use serde::{Deserialize, Serialize};
use zeroize::{Zeroize, ZeroizeOnDrop};

/// Upper bound for any daemon↔helper frame. Requests carry only short strings.
pub const MAX_FRAME: usize = 8192;
pub const MAX_USERNAME: usize = 256;
pub const MAX_PASSWORD: usize = 1024;
/// Authorization codes can be encrypted tokens (Kanidm's are), so well above a random string.
pub const MAX_OAUTH_CODE: usize = 4096;
/// RFC 7636's limits for a PKCE code verifier.
pub const MIN_OAUTH_VERIFIER: usize = 43;
pub const MAX_OAUTH_VERIFIER: usize = 128;
pub const MAX_OAUTH_NONCE: usize = 128;
pub const MAX_RHOST: usize = 256;
pub const MAX_DIMENSION: u16 = 8192;
pub const MIN_DIMENSION: u16 = 200;

/// A password (or other credential) that is wiped from memory when dropped and never printed.
#[derive(Clone, Serialize, Deserialize, Zeroize, ZeroizeOnDrop)]
pub struct Secret(pub String);

impl std::fmt::Debug for Secret {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("Secret(<redacted>)")
    }
}

/// What a client proves who it is with.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub enum Credentials {
    /// Checked with PAM.
    Password { username: String, password: Secret },
    /// An authorization code from the OAuth provider, which the helper redeems itself: who
    /// logged in is the provider's word, not plsrdpd's.
    OAuth {
        code: Secret,
        verifier: Secret,
        nonce: String,
    },
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub enum HelperRequest {
    /// Authenticate a user and, if they have no session yet, start one at the given size.
    Login {
        credentials: Credentials,
        rhost: String,
        width: u16,
        height: u16,
    },
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub enum HelperResponse {
    /// Authenticated; the logind session ID the caller should attach to.
    Ok {
        session_id: String,
        uid: u32,
        username: String,
    },
    AuthFailed,
    /// Authenticated, but not a user who may log in here (or, with OAuth, no user at all).
    NotAllowed,
    /// The OAuth provider could not be asked.
    ProviderUnavailable,
    AccountUnavailable,
    LocalSessionConflict,
    InvalidRequest,
    InternalError,
}

#[derive(Debug, thiserror::Error, PartialEq, Eq)]
pub enum ValidationError {
    #[error("username is empty, too long or has forbidden characters")]
    Username,
    #[error("password is empty or too long")]
    Password,
    #[error("OAuth code, verifier or nonce has a bad length or forbidden characters")]
    OAuth,
    #[error("remote host is too long or has forbidden characters")]
    Rhost,
    #[error("resolution out of range")]
    Resolution,
}

/// POSIX portable username characters, plus a leading-dash ban so it cannot look like an option.
pub fn valid_username(u: &str) -> bool {
    !u.is_empty()
        && u.len() <= MAX_USERNAME
        && !u.starts_with('-')
        && u.bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-'))
}

/// Printable ASCII without spaces, `min..=max` characters.
fn valid_opaque(s: &str, min: usize, max: usize) -> bool {
    (min..=max).contains(&s.len()) && s.bytes().all(|b| b.is_ascii_graphic())
}

impl Credentials {
    fn validate(&self) -> Result<(), ValidationError> {
        match self {
            Credentials::Password { username, password } => {
                if !valid_username(username) {
                    return Err(ValidationError::Username);
                }
                if password.0.is_empty() || password.0.len() > MAX_PASSWORD || password.0.contains('\0') {
                    return Err(ValidationError::Password);
                }
            }
            Credentials::OAuth {
                code,
                verifier,
                nonce,
            } => {
                if !valid_opaque(&code.0, 1, MAX_OAUTH_CODE)
                    || !valid_opaque(&verifier.0, MIN_OAUTH_VERIFIER, MAX_OAUTH_VERIFIER)
                    || !valid_opaque(nonce, 1, MAX_OAUTH_NONCE)
                {
                    return Err(ValidationError::OAuth);
                }
            }
        }
        Ok(())
    }
}

impl HelperRequest {
    /// Check every field against its limits. The helper calls this before acting on a request.
    pub fn validate(&self) -> Result<(), ValidationError> {
        match self {
            HelperRequest::Login {
                credentials,
                rhost,
                width,
                height,
            } => {
                credentials.validate()?;
                if rhost.len() > MAX_RHOST || !rhost.bytes().all(|b| b.is_ascii_graphic()) {
                    return Err(ValidationError::Rhost);
                }
                let range = MIN_DIMENSION..=MAX_DIMENSION;
                if !range.contains(width) || !range.contains(height) {
                    return Err(ValidationError::Resolution);
                }
                Ok(())
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn login(username: &str, password: &str, w: u16, h: u16) -> HelperRequest {
        HelperRequest::Login {
            credentials: Credentials::Password {
                username: username.into(),
                password: Secret(password.into()),
            },
            rhost: "192.0.2.1".into(),
            width: w,
            height: h,
        }
    }

    #[test]
    fn accepts_normal_login() {
        assert_eq!(login("alice", "pw", 1920, 1080).validate(), Ok(()));
    }

    #[test]
    fn rejects_bad_usernames() {
        for u in [
            "",
            "-rf",
            "a/b",
            "root\n",
            "ali ce",
            &"a".repeat(MAX_USERNAME + 1),
        ] {
            assert_eq!(
                login(u, "pw", 800, 600).validate(),
                Err(ValidationError::Username),
                "{u:?}"
            );
        }
    }

    #[test]
    fn rejects_bad_passwords() {
        assert_eq!(
            login("a", "", 800, 600).validate(),
            Err(ValidationError::Password)
        );
        assert_eq!(
            login("a", "x\0y", 800, 600).validate(),
            Err(ValidationError::Password)
        );
        let long = "x".repeat(MAX_PASSWORD + 1);
        assert_eq!(
            login("a", &long, 800, 600).validate(),
            Err(ValidationError::Password)
        );
    }

    #[test]
    fn rejects_bad_resolution() {
        assert_eq!(
            login("a", "pw", 0, 600).validate(),
            Err(ValidationError::Resolution)
        );
        assert_eq!(
            login("a", "pw", 800, MAX_DIMENSION + 1).validate(),
            Err(ValidationError::Resolution)
        );
    }

    fn oauth(code: &str, verifier: &str, nonce: &str) -> HelperRequest {
        HelperRequest::Login {
            credentials: Credentials::OAuth {
                code: Secret(code.into()),
                verifier: Secret(verifier.into()),
                nonce: nonce.into(),
            },
            rhost: "192.0.2.1".into(),
            width: 800,
            height: 600,
        }
    }

    #[test]
    fn oauth_fields_are_checked() {
        let v = "v".repeat(MIN_OAUTH_VERIFIER);
        assert_eq!(oauth("code", &v, "nonce").validate(), Ok(()));
        let long = "c".repeat(MAX_OAUTH_CODE + 1);
        for r in [
            oauth("", &v, "nonce"),
            oauth(&long, &v, "nonce"),
            oauth("co de", &v, "nonce"),
            oauth("code", "short", "nonce"),
            oauth("code", &v, ""),
            oauth("code", &v, "non\nce"),
        ] {
            assert_eq!(r.validate(), Err(ValidationError::OAuth), "{r:?}");
        }
        assert!(!format!("{:?}", oauth("hunter2", &v, "n")).contains("hunter2"));
    }

    #[test]
    fn secret_debug_is_redacted() {
        let s = format!("{:?}", login("a", "hunter2", 800, 600));
        assert!(!s.contains("hunter2"), "{s}");
    }

    #[test]
    fn max_request_fits_frame() {
        for credentials in [
            Credentials::Password {
                username: "a".repeat(MAX_USERNAME),
                password: Secret("p".repeat(MAX_PASSWORD)),
            },
            Credentials::OAuth {
                code: Secret("c".repeat(MAX_OAUTH_CODE)),
                verifier: Secret("v".repeat(MAX_OAUTH_VERIFIER)),
                nonce: "n".repeat(MAX_OAUTH_NONCE),
            },
        ] {
            let req = HelperRequest::Login {
                credentials,
                rhost: "h".repeat(MAX_RHOST),
                width: MAX_DIMENSION,
                height: MAX_DIMENSION,
            };
            assert!(postcard::to_stdvec(&req).unwrap().len() <= MAX_FRAME);
        }
    }
}
