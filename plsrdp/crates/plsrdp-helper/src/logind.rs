//! logind queries via `loginctl`, and the conflict/reuse rule from docs/spikes/S4.md.

use std::{collections::HashMap, path::Path, process::Command};

use anyhow::{Context, bail};
use serde::Deserialize;

/// The PAM service name our sessions are opened under; logind records it as `Service`.
pub const PAM_SERVICE: &str = "plsrdp";

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SessionInfo {
    pub id: String,
    pub class: String,
    pub kind: String, // logind "Type"
    pub state: String,
    pub service: String,
}

#[derive(Debug, PartialEq, Eq)]
pub enum Decision {
    /// A plsrdp session for this user already exists; attach to it.
    Reuse(String),
    /// The user has another graphical session; refuse (one user manager per user, see S4).
    Conflict,
    /// Nothing relevant; create a new session.
    Create,
}

impl SessionInfo {
    /// A graphical login session (Plasma or any other desktop) that is not ending.
    pub fn is_graphical_user(&self) -> bool {
        self.class == "user"
            && matches!(self.kind.as_str(), "wayland" | "x11" | "mir")
            && self.state != "closing"
    }

    /// A session plsrdp-helper created.
    pub fn is_ours(&self) -> bool {
        self.service == PAM_SERVICE
    }
}

#[cfg_attr(not(test), allow(dead_code))] // plsrdp-pam-hook includes this module too
pub fn decide(sessions: &[SessionInfo]) -> Decision {
    let graphical: Vec<_> = sessions.iter().filter(|s| s.is_graphical_user()).collect();
    if graphical.iter().any(|s| !s.is_ours()) {
        return Decision::Conflict;
    }
    match graphical.first() {
        Some(s) => Decision::Reuse(s.id.clone()),
        None => Decision::Create,
    }
}

#[derive(Deserialize)]
struct ListEntry {
    session: String,
    uid: u32,
}

/// All sessions of `uid`, with the properties `decide` needs.
pub fn sessions_of(loginctl: &Path, uid: u32) -> anyhow::Result<Vec<SessionInfo>> {
    let out = Command::new(loginctl)
        .args(["list-sessions", "--json=short", "--no-pager"])
        .output()
        .context("running loginctl list-sessions")?;
    if !out.status.success() {
        bail!(
            "loginctl list-sessions failed: {}",
            String::from_utf8_lossy(&out.stderr).trim()
        );
    }
    let list: Vec<ListEntry> = serde_json::from_slice(&out.stdout).context("parsing loginctl JSON")?;
    let mut result = Vec::new();
    for e in list.into_iter().filter(|e| e.uid == uid) {
        let out = Command::new(loginctl)
            .args([
                "show-session",
                &e.session,
                "-p",
                "Class",
                "-p",
                "Type",
                "-p",
                "State",
                "-p",
                "Service",
            ])
            .output()
            .context("running loginctl show-session")?;
        if !out.status.success() {
            // The session may have ended between the two calls.
            continue;
        }
        let props = parse_props(&String::from_utf8_lossy(&out.stdout));
        let get = |k: &str| props.get(k).cloned().unwrap_or_default();
        result.push(SessionInfo {
            id: e.session,
            class: get("Class"),
            kind: get("Type"),
            state: get("State"),
            service: get("Service"),
        });
    }
    Ok(result)
}

/// End a session (`loginctl terminate-session`).
#[allow(dead_code)] // used by plsrdp-pam-hook only
pub fn terminate(loginctl: &Path, id: &str) -> anyhow::Result<()> {
    let out = Command::new(loginctl)
        .args(["terminate-session", id])
        .output()
        .context("running loginctl terminate-session")?;
    if !out.status.success() {
        bail!(
            "loginctl terminate-session {id} failed: {}",
            String::from_utf8_lossy(&out.stderr).trim()
        );
    }
    Ok(())
}

fn parse_props(s: &str) -> HashMap<String, String> {
    s.lines()
        .filter_map(|l| l.split_once('='))
        .map(|(k, v)| (k.to_string(), v.to_string()))
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn s(id: &str, class: &str, kind: &str, state: &str, service: &str) -> SessionInfo {
        SessionInfo {
            id: id.into(),
            class: class.into(),
            kind: kind.into(),
            state: state.into(),
            service: service.into(),
        }
    }

    #[test]
    fn nothing_creates() {
        assert_eq!(decide(&[]), Decision::Create);
    }

    #[test]
    fn tty_and_manager_sessions_are_ignored() {
        let v = [
            s("1", "user", "tty", "active", "login"),
            s("2", "manager", "unspecified", "active", "systemd-user"),
        ];
        assert_eq!(decide(&v), Decision::Create);
    }

    #[test]
    fn own_session_is_reused() {
        let v = [
            s("2", "manager", "unspecified", "active", "systemd-user"),
            s("5", "user", "wayland", "online", PAM_SERVICE),
        ];
        assert_eq!(decide(&v), Decision::Reuse("5".into()));
    }

    #[test]
    fn closing_own_session_is_not_reused() {
        let v = [s("5", "user", "wayland", "closing", PAM_SERVICE)];
        assert_eq!(decide(&v), Decision::Create);
    }

    #[test]
    fn local_graphical_session_conflicts() {
        for kind in ["wayland", "x11"] {
            let v = [s("3", "user", kind, "active", "sddm-autologin")];
            assert_eq!(decide(&v), Decision::Conflict, "{kind}");
        }
    }

    #[test]
    fn conflict_wins_over_reuse() {
        let v = [
            s("5", "user", "wayland", "online", PAM_SERVICE),
            s("3", "user", "wayland", "active", "sddm"),
        ];
        assert_eq!(decide(&v), Decision::Conflict);
    }

    #[test]
    fn greeter_does_not_conflict() {
        let v = [s("c1", "greeter", "wayland", "active", "sddm-greeter")];
        assert_eq!(decide(&v), Decision::Create);
    }

    #[test]
    fn props_parse() {
        let p = parse_props("Class=user\nType=wayland\nState=online\nService=plsrdp\n");
        assert_eq!(p["Type"], "wayland");
        assert_eq!(p["Service"], "plsrdp");
    }
}
