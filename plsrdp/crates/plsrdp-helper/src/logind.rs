//! logind queries via `loginctl`, and the rule for a remote login (docs/spikes/S4.md,
//! S7.md).

#![allow(dead_code)] // shared by the binaries, each using part of it

use std::{collections::HashMap, path::Path, process::Command};

use anyhow::{Context, bail};
use serde::Deserialize;

/// The PAM service name our sessions are opened under; logind records it as `Service`.
pub const PAM_SERVICE: &str = "plsrdp";
/// The only seat with VTs, and the one a seat session lives on.
pub const SEAT: &str = "seat0";

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct SessionInfo {
    pub id: String,
    pub uid: u32,
    pub user: String,
    pub class: String,
    pub kind: String, // logind "Type"
    pub state: String,
    pub service: String,
    /// Empty for a session without a seat (plsrdp's virtual sessions).
    pub seat: String,
    pub vtnr: u32,
    pub active: bool,
    pub locked: bool,
}

#[derive(Debug, PartialEq, Eq)]
pub enum Decision {
    /// The user's seatless plsrdp session; attach to it.
    Reuse(String),
    /// The user's session on the seat (from the display manager, or a plsrdp seat
    /// session): plsrdp-guard holds the seat, then the client attaches to it.
    Hold(String),
    /// Refuse: the user has a graphical session that cannot be used remotely, or someone
    /// else is using the seat the user's session is on.
    Conflict,
    /// Nothing to attach to; start a session, on the seat if `seat`.
    Create { seat: bool },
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

    /// On the seat with the monitors.
    pub fn on_seat(&self) -> bool {
        self.seat == SEAT
    }

    /// The display manager's login screen on the seat.
    pub fn is_greeter(&self) -> bool {
        self.class == "greeter" && self.on_seat() && self.state != "closing"
    }
}

/// What a remote login of the user should do.
///
/// `mine` are the user's sessions, `seat` all sessions on the seat. `takeover` is
/// `conflictPolicy = "takeover"`; `seat_sessions` whether a new session may start on the
/// seat (the option is on and the seat can show graphics).
pub fn decide(mine: &[SessionInfo], seat: &[SessionInfo], takeover: bool, seat_sessions: bool) -> Decision {
    let graphical: Vec<_> = mine.iter().filter(|s| s.is_graphical_user()).collect();
    let uid = mine.first().map(|s| s.uid);
    let others_on_seat: Vec<_> = seat
        .iter()
        .filter(|s| s.is_graphical_user() && s.on_seat() && Some(s.uid) != uid)
        .collect();
    if let Some(s) = graphical.iter().find(|s| s.on_seat()) {
        // One graphical session per user (S4), so this is the one. Whoever is using the
        // seat right now must not be thrown off it.
        if !takeover || others_on_seat.iter().any(|o| o.active) {
            return Decision::Conflict;
        }
        return Decision::Hold(s.id.clone());
    }
    if graphical.iter().any(|s| !s.is_ours()) {
        return Decision::Conflict;
    }
    match graphical.first() {
        Some(s) => Decision::Reuse(s.id.clone()),
        // On the seat only where nobody else has a desktop: plsrdp-guard hands the seat
        // back only when all the sessions it holds are one user's.
        None => Decision::Create {
            seat: takeover && seat_sessions && others_on_seat.is_empty(),
        },
    }
}

#[derive(Deserialize)]
struct ListEntry {
    session: String,
    uid: u32,
}

fn list(loginctl: &Path) -> anyhow::Result<Vec<ListEntry>> {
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
    serde_json::from_slice(&out.stdout).context("parsing loginctl JSON")
}

/// One session's properties, or `None` once it is gone.
pub fn session(loginctl: &Path, id: &str) -> anyhow::Result<Option<SessionInfo>> {
    let mut args = vec!["show-session", id];
    for p in [
        "User",
        "Name",
        "Class",
        "Type",
        "State",
        "Service",
        "Seat",
        "VTNr",
        "Active",
        "LockedHint",
    ] {
        args.extend(["-p", p]);
    }
    let out = Command::new(loginctl)
        .args(&args)
        .output()
        .context("running loginctl show-session")?;
    if !out.status.success() {
        return Ok(None);
    }
    Ok(Some(from_props(id, &String::from_utf8_lossy(&out.stdout))))
}

fn from_props(id: &str, text: &str) -> SessionInfo {
    let props = parse_props(text);
    let get = |k: &str| props.get(k).cloned().unwrap_or_default();
    SessionInfo {
        id: id.to_string(),
        uid: get("User").parse().unwrap_or(u32::MAX),
        user: get("Name"),
        class: get("Class"),
        kind: get("Type"),
        state: get("State"),
        service: get("Service"),
        seat: get("Seat"),
        vtnr: get("VTNr").parse().unwrap_or(0),
        active: get("Active") == "yes",
        locked: get("LockedHint") == "yes",
    }
}

/// All sessions of `uid`.
pub fn sessions_of(loginctl: &Path, uid: u32) -> anyhow::Result<Vec<SessionInfo>> {
    let mut result = Vec::new();
    for e in list(loginctl)?.into_iter().filter(|e| e.uid == uid) {
        result.extend(session(loginctl, &e.session)?);
    }
    Ok(result)
}

/// All sessions on the seat (graphical or not, greeters included).
pub fn seat_sessions(loginctl: &Path) -> anyhow::Result<Vec<SessionInfo>> {
    let mut result = Vec::new();
    for e in list(loginctl)? {
        result.extend(session(loginctl, &e.session)?.filter(SessionInfo::on_seat));
    }
    Ok(result)
}

/// Whether the seat has a graphics device (logind's `CanGraphical`).
pub fn seat_can_graphical(loginctl: &Path) -> bool {
    Command::new(loginctl)
        .args(["show-seat", SEAT, "-p", "CanGraphical", "--value"])
        .output()
        .is_ok_and(|o| o.status.success() && String::from_utf8_lossy(&o.stdout).trim() == "yes")
}

fn loginctl_do(loginctl: &Path, verb: &str, id: &str) -> anyhow::Result<()> {
    let out = Command::new(loginctl)
        .args([verb, id])
        .output()
        .with_context(|| format!("running loginctl {verb}"))?;
    if !out.status.success() {
        bail!(
            "loginctl {verb} {id} failed: {}",
            String::from_utf8_lossy(&out.stderr).trim()
        );
    }
    Ok(())
}

/// End a session (`loginctl terminate-session`).
pub fn terminate(loginctl: &Path, id: &str) -> anyhow::Result<()> {
    loginctl_do(loginctl, "terminate-session", id)
}

/// Bring a session on a seat to the front (`loginctl activate`).
pub fn activate(loginctl: &Path, id: &str) -> anyhow::Result<()> {
    loginctl_do(loginctl, "activate", id)
}

/// Unlock a session's screen (`loginctl unlock-session`, which Plasma's locker obeys).
pub fn unlock(loginctl: &Path, id: &str) -> anyhow::Result<()> {
    loginctl_do(loginctl, "unlock-session", id)
}

/// Poll `id` until `cond` holds or `timeout` passes; whether it held.
pub fn wait_for(
    loginctl: &Path,
    id: &str,
    timeout: std::time::Duration,
    cond: impl Fn(&SessionInfo) -> bool,
) -> anyhow::Result<bool> {
    let until = std::time::Instant::now() + timeout;
    loop {
        match session(loginctl, id)? {
            Some(s) if cond(&s) => return Ok(true),
            None => return Ok(false),
            Some(_) => {}
        }
        if std::time::Instant::now() >= until {
            return Ok(false);
        }
        std::thread::sleep(std::time::Duration::from_millis(100));
    }
}

fn parse_props(s: &str) -> HashMap<String, String> {
    s.lines()
        .filter_map(|l| l.split_once('='))
        .map(|(k, v)| (k.to_string(), v.to_string()))
        .collect()
}

#[cfg(test)]
pub mod tests {
    use super::*;

    /// A session for tests; `seat` empty for none.
    pub fn s(
        id: &str,
        uid: u32,
        class: &str,
        kind: &str,
        service: &str,
        seat: &str,
        active: bool,
    ) -> SessionInfo {
        SessionInfo {
            id: id.into(),
            uid,
            user: format!("user{uid}"),
            class: class.into(),
            kind: kind.into(),
            state: if active { "active" } else { "online" }.into(),
            service: service.into(),
            seat: seat.into(),
            vtnr: if seat.is_empty() { 0 } else { 2 },
            active,
            locked: false,
        }
    }

    fn decide_all(mine: &[SessionInfo], seat: &[SessionInfo]) -> Decision {
        decide(mine, seat, true, true)
    }

    #[test]
    fn nothing_creates_on_the_seat() {
        assert_eq!(decide_all(&[], &[]), Decision::Create { seat: true });
        let greeter = [s("c1", 990, "greeter", "wayland", "sddm-greeter", SEAT, true)];
        assert_eq!(decide_all(&[], &greeter), Decision::Create { seat: true });
    }

    #[test]
    fn no_seat_session_without_takeover_or_the_option() {
        assert_eq!(decide(&[], &[], false, true), Decision::Create { seat: false });
        assert_eq!(decide(&[], &[], true, false), Decision::Create { seat: false });
    }

    #[test]
    fn another_user_on_the_seat_means_a_virtual_session() {
        let bob = [s("3", 1001, "user", "wayland", "sddm", SEAT, false)];
        assert_eq!(decide_all(&[], &bob), Decision::Create { seat: false });
        // Someone else's text login does not count.
        let tty = [s("4", 1001, "user", "tty", "login", SEAT, true)];
        assert_eq!(decide_all(&[], &tty), Decision::Create { seat: true });
    }

    #[test]
    fn tty_and_manager_sessions_are_ignored() {
        let v = [
            s("1", 1000, "user", "tty", "login", SEAT, true),
            s("2", 1000, "manager", "unspecified", "systemd-user", "", false),
        ];
        assert_eq!(decide_all(&v, &v[..1]), Decision::Create { seat: true });
    }

    #[test]
    fn own_virtual_session_is_reused() {
        let v = [
            s("2", 1000, "manager", "unspecified", "systemd-user", "", false),
            s("5", 1000, "user", "wayland", PAM_SERVICE, "", false),
        ];
        assert_eq!(decide_all(&v, &[]), Decision::Reuse("5".into()));
        assert_eq!(decide(&v, &[], false, false), Decision::Reuse("5".into()));
    }

    #[test]
    fn closing_session_is_not_reused() {
        let mut v = s("5", 1000, "user", "wayland", PAM_SERVICE, "", false);
        v.state = "closing".into();
        assert_eq!(decide_all(&[v], &[]), Decision::Create { seat: true });
    }

    #[test]
    fn session_on_the_seat_is_held_with_takeover() {
        for kind in ["wayland", "x11"] {
            for active in [true, false] {
                let v = [s("3", 1000, "user", kind, "sddm-autologin", SEAT, active)];
                assert_eq!(decide_all(&v, &v), Decision::Hold("3".into()), "{kind} {active}");
            }
        }
        let ours = [s("7", 1000, "user", "wayland", PAM_SERVICE, SEAT, false)];
        assert_eq!(decide_all(&ours, &ours), Decision::Hold("7".into()));
    }

    #[test]
    fn session_on_the_seat_conflicts_without_takeover() {
        let v = [s("3", 1000, "user", "wayland", "sddm", SEAT, true)];
        assert_eq!(decide(&v, &v, false, false), Decision::Conflict);
    }

    #[test]
    fn someone_else_on_screen_blocks_the_hold() {
        let mine = [s("3", 1000, "user", "wayland", "sddm", SEAT, false)];
        let seat = [
            mine[0].clone(),
            s("8", 1001, "user", "wayland", "sddm", SEAT, true),
        ];
        assert_eq!(decide_all(&mine, &seat), Decision::Conflict);
        // Switched away from (and locked by Plasma) it does not.
        let seat = [
            mine[0].clone(),
            s("8", 1001, "user", "wayland", "sddm", SEAT, false),
        ];
        assert_eq!(decide_all(&mine, &seat), Decision::Hold("3".into()));
    }

    #[test]
    fn graphical_session_elsewhere_conflicts() {
        let v = [s("3", 1000, "user", "x11", "xrdp", "", false)];
        assert_eq!(decide_all(&v, &[]), Decision::Conflict);
        let v = [
            s("5", 1000, "user", "wayland", PAM_SERVICE, "", false),
            s("3", 1000, "user", "wayland", "xrdp", "", false),
        ];
        assert_eq!(decide_all(&v, &[]), Decision::Conflict);
    }

    #[test]
    fn greeter_is_not_a_desktop() {
        let g = s("c1", 990, "greeter", "wayland", "sddm-greeter", SEAT, true);
        assert!(g.is_greeter());
        assert!(!g.is_graphical_user());
    }

    #[test]
    fn props_parse() {
        let i = from_props(
            "5",
            "User=1000\nName=alice\nClass=user\nType=wayland\nState=online\nService=plsrdp\nSeat=seat0\nVTNr=2\nActive=no\nLockedHint=yes\n",
        );
        assert_eq!((i.uid, i.user.as_str(), i.vtnr), (1000, "alice", 2));
        assert!(i.on_seat() && i.is_ours() && i.is_graphical_user() && !i.active && i.locked);
    }
}
