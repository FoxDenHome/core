//! Messages between `plsrdpd` and the root `plsrdp-helper`.

use serde::{Deserialize, Serialize};
use zeroize::{Zeroize, ZeroizeOnDrop};

/// Upper bound for any daemon↔helper frame. Requests carry only short strings.
pub const MAX_FRAME: usize = 4096;
pub const MAX_USERNAME: usize = 256;
pub const MAX_PASSWORD: usize = 1024;
pub const MAX_RHOST: usize = 256;
pub const MAX_DIMENSION: u16 = 8192;
pub const MIN_DIMENSION: u16 = 200;

/// A password that is wiped from memory when dropped and never printed.
#[derive(Clone, Serialize, Deserialize, Zeroize, ZeroizeOnDrop)]
pub struct Secret(pub String);

impl std::fmt::Debug for Secret {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("Secret(<redacted>)")
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub enum HelperRequest {
    /// Authenticate `username` and, if no session exists yet, start one at the given size.
    Login {
        username: String,
        password: Secret,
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
    },
    AuthFailed,
    /// Authenticated, but the user is not in the allowed list.
    NotAllowed,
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

impl HelperRequest {
    /// Check every field against its limits. The helper calls this before acting on a request.
    pub fn validate(&self) -> Result<(), ValidationError> {
        match self {
            HelperRequest::Login {
                username,
                password,
                rhost,
                width,
                height,
            } => {
                if !valid_username(username) {
                    return Err(ValidationError::Username);
                }
                if password.0.is_empty() || password.0.len() > MAX_PASSWORD || password.0.contains('\0') {
                    return Err(ValidationError::Password);
                }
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
            username: username.into(),
            password: Secret(password.into()),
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

    #[test]
    fn secret_debug_is_redacted() {
        let s = format!("{:?}", login("a", "hunter2", 800, 600));
        assert!(!s.contains("hunter2"), "{s}");
    }

    #[test]
    fn max_request_fits_frame() {
        let req = HelperRequest::Login {
            username: "a".repeat(MAX_USERNAME),
            password: Secret("p".repeat(MAX_PASSWORD)),
            rhost: "h".repeat(MAX_RHOST),
            width: MAX_DIMENSION,
            height: MAX_DIMENSION,
        };
        assert!(postcard::to_stdvec(&req).unwrap().len() <= MAX_FRAME);
    }
}
