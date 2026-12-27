//! Failed-login limiter, keyed independently by client IP and by username
//! (which an OAuth login does not have yet, so that is limited by IP only).
//!
//! Only authentication failures count. Once a key has `max_failures` failures inside
//! `window`, attempts for it are refused until the oldest failure ages out.
//!
//! An attempt counts as a failure from the moment it starts ([`RateLimiter::begin`]) and is
//! only taken back once it is known not to have failed ([`RateLimiter::succeeded`]). So
//! attempts sent all at once cannot get past the limit while PAM is still checking the
//! earlier ones.

use std::{
    collections::{HashMap, VecDeque},
    net::IpAddr,
    sync::Mutex,
    time::{Duration, Instant},
};

#[derive(Debug, Clone, Copy)]
pub struct Limits {
    pub max_failures: usize,
    pub window: Duration,
}

impl Default for Limits {
    fn default() -> Self {
        Limits {
            max_failures: 10,
            window: Duration::from_secs(15 * 60),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Hash)]
enum Key {
    Ip(IpAddr),
    User(String),
}

/// A started attempt. Dropping it without [`RateLimiter::succeeded`] keeps it as a failure.
#[must_use]
pub struct Attempt {
    keys: Vec<Key>,
    at: Instant,
}

#[derive(Debug, Default)]
pub struct RateLimiter {
    limits: Limits,
    failures: Mutex<HashMap<Key, VecDeque<Instant>>>,
}

impl RateLimiter {
    pub fn new(limits: Limits) -> Self {
        RateLimiter {
            limits,
            failures: Mutex::default(),
        }
    }

    fn keys(ip: IpAddr, user: Option<&str>) -> Vec<Key> {
        let user = user.map(|u| Key::User(u.to_ascii_lowercase()));
        std::iter::once(Key::Ip(ip)).chain(user).collect()
    }

    /// Start an attempt from `ip` for `user` (if known): `None` if it is refused, otherwise a
    /// reservation that counts as a failure until [`RateLimiter::succeeded`] takes it back.
    pub fn begin(&self, ip: IpAddr, user: Option<&str>, now: Instant) -> Option<Attempt> {
        let mut map = self.failures.lock().unwrap_or_else(|e| e.into_inner());
        let keys = Self::keys(ip, user);
        let blocked = keys.iter().any(|k| match map.get_mut(k) {
            Some(q) => {
                Self::expire(q, now, self.limits.window);
                q.len() >= self.limits.max_failures
            }
            None => false,
        });
        if blocked {
            return None;
        }
        for k in &keys {
            map.entry(k.clone()).or_default().push_back(now);
        }
        // Bound memory under a spray of distinct keys.
        if map.len() > 100_000 {
            map.retain(|_, q| {
                Self::expire(q, now, self.limits.window);
                !q.is_empty()
            });
        }
        Some(Attempt { keys, at: now })
    }

    /// The attempt did not fail authentication: it no longer counts.
    pub fn succeeded(&self, attempt: Attempt) {
        let mut map = self.failures.lock().unwrap_or_else(|e| e.into_inner());
        for k in &attempt.keys {
            if let Some(q) = map.get_mut(k) {
                if let Some(i) = q.iter().rposition(|t| *t == attempt.at) {
                    q.remove(i);
                }
                if q.is_empty() {
                    map.remove(k);
                }
            }
        }
    }

    fn expire(q: &mut VecDeque<Instant>, now: Instant, window: Duration) {
        while q.front().is_some_and(|t| now.duration_since(*t) >= window) {
            q.pop_front();
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const IP1: IpAddr = IpAddr::V4(std::net::Ipv4Addr::new(192, 0, 2, 1));
    const IP2: IpAddr = IpAddr::V4(std::net::Ipv4Addr::new(192, 0, 2, 2));

    fn rl() -> RateLimiter {
        RateLimiter::new(Limits {
            max_failures: 3,
            window: Duration::from_secs(60),
        })
    }

    fn fail(r: &RateLimiter, ip: IpAddr, user: &str, t: Instant) {
        drop(r.begin(ip, Some(user), t).expect("not blocked yet"));
    }

    #[test]
    fn blocks_after_max_failures_per_ip() {
        let r = rl();
        let t = Instant::now();
        for i in 0..3 {
            fail(&r, IP1, &format!("user{i}"), t);
        }
        assert!(
            r.begin(IP1, Some("fresh"), t).is_none(),
            "IP must be blocked regardless of username"
        );
        assert!(r.begin(IP2, Some("fresh"), t).is_some());
    }

    #[test]
    fn blocks_username_across_ips() {
        let r = rl();
        let t = Instant::now();
        for i in 0..3u8 {
            fail(&r, IpAddr::V4(std::net::Ipv4Addr::new(10, 0, 0, i)), "Alice", t);
        }
        assert!(
            r.begin(IP2, Some("alice"), t).is_none(),
            "username key is case-insensitive"
        );
    }

    #[test]
    fn attempts_without_a_username_only_count_for_the_ip() {
        let r = rl();
        let t = Instant::now();
        for _ in 0..3 {
            drop(r.begin(IP1, None, t).expect("not blocked yet"));
        }
        assert!(r.begin(IP1, None, t).is_none());
        assert!(r.begin(IP2, None, t).is_some());
    }

    #[test]
    fn failures_age_out() {
        let r = rl();
        let t = Instant::now();
        for _ in 0..3 {
            fail(&r, IP1, "a", t);
        }
        assert!(r.begin(IP1, Some("a"), t + Duration::from_secs(59)).is_none());
        assert!(r.begin(IP1, Some("a"), t + Duration::from_secs(60)).is_some());
    }

    #[test]
    fn attempts_in_flight_count_until_they_succeed() {
        let r = rl();
        let t = Instant::now();
        // Three attempts at once, none finished yet: the fourth is refused.
        let pending: Vec<_> = (0..3).map(|_| r.begin(IP1, Some("a"), t).unwrap()).collect();
        assert!(r.begin(IP1, Some("a"), t).is_none());
        assert!(
            r.begin(IP2, Some("a"), t).is_none(),
            "the username is blocked too"
        );
        // Successes are taken back; the slots free up again.
        for p in pending {
            r.succeeded(p);
        }
        assert!(r.begin(IP1, Some("a"), t).is_some());
    }
}
