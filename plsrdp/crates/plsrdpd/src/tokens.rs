//! One-time connection tokens: issued by `POST /login`, redeemed by the RDP gateway.
//!
//! A token is 256 random bits, hex-encoded, valid for one use within its TTL and bound
//! to the user and session it was issued for. Lookups compare in constant time.
//!
//! Each token also carries the RDP password the client must log in with, which plsrdpd
//! passes to the agent. For the web client that is the token itself: both travel inside
//! WSS. A native client's token is the routing token of its reconnect, which is sent
//! before TLS starts, so it gets a separate random password that only travels inside TLS
//! (in the redirection). Seeing the routing token on the wire is then not enough to log in.

use std::{
    sync::Mutex,
    time::{Duration, Instant},
};

use plsrdp_ipc::agent::Secret;
use subtle::ConstantTimeEq;
use zeroize::Zeroizing;

pub const TOKEN_BYTES: usize = 32;

/// What a redeemed token grants: a connection to this user's session agent.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Grant {
    pub uid: u32,
    pub username: String,
    pub session_id: String,
}

struct Entry {
    secret: Zeroizing<[u8; TOKEN_BYTES]>,
    grant: Grant,
    /// What the client must send as its RDP password.
    password: Secret,
    expires: Instant,
}

/// A newly issued token and the RDP password that goes with it.
pub struct Issued {
    pub token: String,
    pub password: Secret,
}

/// Which RDP password goes with a token.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Password {
    /// The token itself (the web client: token and password both travel inside WSS).
    SameAsToken,
    /// A separate random secret (native clients: the token is sent before TLS).
    Separate,
}

pub struct TokenStore {
    ttl: Duration,
    max_live: usize,
    entries: Mutex<Vec<Entry>>,
}

fn random_secret() -> Zeroizing<[u8; TOKEN_BYTES]> {
    let mut b = Zeroizing::new([0u8; TOKEN_BYTES]);
    rustls::crypto::aws_lc_rs::default_provider()
        .secure_random
        .fill(&mut b[..])
        .expect("the system random number generator failed");
    b
}

fn to_hex(b: &[u8]) -> String {
    b.iter().map(|x| format!("{x:02x}")).collect()
}

fn from_hex(s: &str) -> Option<Zeroizing<[u8; TOKEN_BYTES]>> {
    let s = s.as_bytes();
    if s.len() != TOKEN_BYTES * 2 {
        return None;
    }
    let mut out = Zeroizing::new([0u8; TOKEN_BYTES]);
    for (i, pair) in s.as_chunks::<2>().0.iter().enumerate() {
        let digit = |c: u8| (c as char).to_digit(16);
        out[i] = (digit(pair[0])? * 16 + digit(pair[1])?) as u8;
    }
    Some(out)
}

impl TokenStore {
    pub fn new(ttl: Duration, max_live: usize) -> Self {
        TokenStore {
            ttl,
            max_live,
            entries: Mutex::default(),
        }
    }

    pub fn issue(&self, grant: Grant, password: Password, now: Instant) -> Issued {
        let secret = random_secret();
        let token = to_hex(&secret[..]);
        let password = Secret(match password {
            Password::SameAsToken => token.clone(),
            Password::Separate => to_hex(&random_secret()[..]),
        });
        let mut entries = self.entries.lock().unwrap_or_else(|e| e.into_inner());
        entries.retain(|e| e.expires > now);
        if entries.len() >= self.max_live {
            // Oldest first; it is the closest to expiring anyway.
            entries.remove(0);
        }
        entries.push(Entry {
            secret,
            grant,
            password: password.clone(),
            expires: now + self.ttl,
        });
        Issued { token, password }
    }

    /// Consume `token`: what it grants, and the RDP password the client must use. `None` if
    /// it is malformed, unknown, expired or already used.
    pub fn redeem(&self, token: &str, now: Instant) -> Option<(Grant, Secret)> {
        let wanted = from_hex(token.trim())?;
        let mut entries = self.entries.lock().unwrap_or_else(|e| e.into_inner());
        entries.retain(|e| e.expires > now);
        let i = entries
            .iter()
            .position(|e| bool::from(e.secret[..].ct_eq(&wanted[..])))?;
        let e = entries.remove(i);
        Some((e.grant, e.password.clone()))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn grant(uid: u32) -> Grant {
        Grant {
            uid,
            username: format!("user{uid}"),
            session_id: format!("{uid}"),
        }
    }

    fn store() -> TokenStore {
        TokenStore::new(Duration::from_secs(60), 4)
    }

    fn issue(s: &TokenStore, g: Grant, t: Instant) -> String {
        s.issue(g, Password::SameAsToken, t).token
    }

    fn redeem(s: &TokenStore, tok: &str, t: Instant) -> Option<Grant> {
        s.redeem(tok, t).map(|(g, _)| g)
    }

    #[test]
    fn single_use() {
        let s = store();
        let t = Instant::now();
        let tok = issue(&s, grant(1000), t);
        assert_eq!(tok.len(), 64);
        assert_eq!(redeem(&s, &tok, t), Some(grant(1000)));
        assert_eq!(redeem(&s, &tok, t), None, "second use must fail");
    }

    #[test]
    fn expires_after_ttl() {
        let s = store();
        let t = Instant::now();
        let tok = issue(&s, grant(1), t);
        assert_eq!(redeem(&s, &tok, t + Duration::from_secs(60)), None);
        let tok = issue(&s, grant(1), t);
        assert!(redeem(&s, &tok, t + Duration::from_secs(59)).is_some());
    }

    #[test]
    fn tokens_are_bound_to_their_grant() {
        let s = store();
        let t = Instant::now();
        let a = issue(&s, grant(1000), t);
        let b = issue(&s, grant(1001), t);
        assert_ne!(a, b);
        assert_eq!(redeem(&s, &b, t).unwrap().uid, 1001);
        assert_eq!(redeem(&s, &a, t).unwrap().uid, 1000);
    }

    #[test]
    fn malformed_and_unknown_tokens_fail() {
        let s = store();
        let t = Instant::now();
        let tok = issue(&s, grant(1), t);
        for bad in [
            "",
            "zz",
            &tok[..63],
            &format!("{tok}0"),
            &"0".repeat(64),
            &tok.replace(|_| true, "g"),
        ] {
            assert_eq!(redeem(&s, bad, t), None, "{bad:?}");
        }
        // Case-insensitive hex is the same token.
        assert!(redeem(&s, &tok.to_uppercase(), t).is_some());
    }

    #[test]
    fn passwords() {
        let s = store();
        let t = Instant::now();
        let web = s.issue(grant(1), Password::SameAsToken, t);
        assert_eq!(web.password.0, web.token);
        let native = s.issue(grant(1), Password::Separate, t);
        assert_ne!(native.password.0, native.token);
        assert_eq!(native.password.0.len(), 64);
        let (_, pw) = s.redeem(&native.token, t).unwrap();
        assert_eq!(
            pw.0, native.password.0,
            "the redeemer learns the password to expect"
        );
        assert!(
            s.redeem(&native.password.0, t).is_none(),
            "the password is not a token"
        );
    }

    #[test]
    fn live_tokens_are_bounded() {
        let s = store();
        let t = Instant::now();
        let first = issue(&s, grant(1), t);
        let rest: Vec<_> = (0..4).map(|i| issue(&s, grant(i), t)).collect();
        assert_eq!(redeem(&s, &first, t), None, "oldest is evicted");
        for r in rest {
            assert!(redeem(&s, &r, t).is_some());
        }
    }
}
