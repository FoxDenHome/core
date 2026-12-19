//! plsrdp-pam-hook: run by `pam_exec` in the account phase of the display manager's PAM
//! service (SDDM, or its fork Plasma Login Manager), as root, after the user typed the
//! right password at the greeter.
//!
//! The display manager would start a second Plasma for a user who already has one, in
//! the same systemd user manager, which cannot hold two (S4). So:
//!
//! - A session of the user on the seat that the display manager will not reuse itself (a
//!   plsrdp seat session, or an autologin session) is brought to the front and unlocked,
//!   and the login is refused: the user is back in their desktop (docs/spikes/S7.md).
//! - A plsrdp session without a seat runs on KWin's virtual backend and cannot move to
//!   the monitors: it is ended before the display manager starts Plasma. Logging in at the machine
//!   wins; unsaved work in the remote session is lost, as with any logout.
//!
//! Otherwise the exit status is 0: a broken plsrdp must never keep anyone from logging in
//! at the machine. The login is refused only once the user's own session is in front.

use std::{
    fs::OpenOptions,
    path::{Path, PathBuf},
    process::Command,
    time::{Duration, Instant},
};

use clap::Parser;
use nix::{
    fcntl::{Flock, FlockArg},
    unistd::User,
};

mod logind;

use logind::SessionInfo;

/// Log to syslog (the journal, `-t plsrdp-pam-hook`): pam_exec discards our stdout and
/// stderr.
macro_rules! say {
    ($($t:tt)*) => { crate::syslog(&format!($($t)*)) };
}

fn syslog(msg: &str) {
    static IDENT: &std::ffi::CStr = c"plsrdp-pam-hook";
    let Ok(msg) = std::ffi::CString::new(msg) else {
        return;
    };
    // SAFETY: IDENT is static, as openlog requires; "%s" with one C string argument.
    unsafe {
        libc::openlog(IDENT.as_ptr(), libc::LOG_PID, libc::LOG_AUTHPRIV);
        libc::syslog(libc::LOG_NOTICE, c"%s".as_ptr(), msg.as_ptr());
    }
}

#[derive(Debug, Parser)]
#[command(version, about)]
struct Args {
    #[arg(long, default_value = "loginctl")]
    loginctl: PathBuf,
    #[arg(long, default_value = "systemctl")]
    systemctl: PathBuf,
    /// plsrdp-helper's lock directory, to serialise with a remote login of the same user.
    #[arg(long, default_value = "/run/plsrdp-helper")]
    lock_dir: PathBuf,
}

/// The user's plsrdp sessions that must end before a local login.
fn remote_sessions(sessions: &[SessionInfo]) -> Vec<String> {
    sessions
        .iter()
        .filter(|s| s.is_graphical_user() && s.is_ours() && !s.on_seat())
        .map(|s| s.id.clone())
        .collect()
}

/// The user's session on the seat to bring back instead of a new one: the display
/// manager reuses only sessions it started from a password login (`ReuseSession`, PAM
/// service `sddm` or `plasmalogin`), not autologin ones (`*-autologin`) or ours.
fn seat_session(sessions: &[SessionInfo]) -> Option<&SessionInfo> {
    sessions.iter().find(|s| {
        s.is_graphical_user()
            && s.on_seat()
            && !s.active
            && (s.is_ours() || s.service.ends_with("-autologin"))
    })
}

fn main() {
    let args = Args::parse();
    // pam_exec runs us for every phase it is listed in; we only belong in "account".
    if std::env::var("PAM_TYPE").as_deref() != Ok("account") {
        return;
    }
    let Ok(user) = std::env::var("PAM_USER") else {
        say!("PAM_USER is not set");
        return;
    };
    match run(&args, &user) {
        Ok(true) => std::process::exit(1),
        Ok(false) => {}
        Err(e) => say!("{user}: {e:#}"),
    }
}

/// Whether to refuse the login (because the user's own session is in front now).
fn run(args: &Args, username: &str) -> anyhow::Result<bool> {
    let Some(user) = User::from_name(username)? else {
        return Ok(false);
    };
    let uid = user.uid.as_raw();
    // Serialise with plsrdp-helper starting a session for the same user right now.
    let _lock = if args.lock_dir.is_dir() {
        let f = OpenOptions::new()
            .create(true)
            .truncate(false)
            .write(true)
            .open(args.lock_dir.join(format!("user-{uid}.lock")))?;
        Some(Flock::lock(f, FlockArg::LockExclusive).map_err(|(_, e)| e)?)
    } else {
        None
    };
    let sessions = logind::sessions_of(&args.loginctl, uid)?;
    if let Some(s) = seat_session(&sessions) {
        say!("{} logs in locally; bringing back session {}", user.name, s.id);
        if bring_back(&args.loginctl, &s.id)? {
            say!(
                "session {} of {} is in front; refusing the display manager's login",
                s.id,
                user.name
            );
            return Ok(true);
        }
        say!("session {} of {} did not come to the front", s.id, user.name);
        return Ok(false);
    }
    let ids = remote_sessions(&sessions);
    if !ids.is_empty() {
        end_remote(&args.loginctl, &args.systemctl, &user, &ids)?;
    }
    Ok(false)
}

/// Activate session `id` and unlock it (the user just typed their password).
fn bring_back(loginctl: &Path, id: &str) -> anyhow::Result<bool> {
    logind::activate(loginctl, id)?;
    if !logind::wait_for(loginctl, id, Duration::from_secs(10), |s| s.active)? {
        return Ok(false);
    }
    if let Err(e) = logind::unlock(loginctl, id) {
        say!("unlocking session {id}: {e:#}");
    }
    Ok(true)
}

/// Log the plsrdp sessions out and wait until their Plasma is gone.
fn end_remote(loginctl: &Path, systemctl: &Path, user: &User, ids: &[String]) -> anyhow::Result<()> {
    say!(
        "{} logs in locally; ending remote session(s) {}",
        user.name,
        ids.join(" ")
    );
    // Plasma's units are PartOf=graphical-session.target: stopping it is Plasma's logout.
    // Terminating the session scope alone would leave them running in the user manager,
    // which the new local session shares.
    let _ = Command::new(systemctl)
        .args([
            "--user",
            &format!("--machine={}@", user.name),
            "stop",
            "graphical-session.target",
        ])
        .status();
    for id in ids {
        if let Err(e) = logind::terminate(loginctl, id) {
            say!("terminating session {id}: {e:#}");
        }
    }
    let uid = user.uid.as_raw();
    let until = Instant::now() + Duration::from_secs(30);
    loop {
        let left = !remote_sessions(&logind::sessions_of(loginctl, uid)?).is_empty();
        if !left && !plasma_running(uid) {
            say!("the remote session of {} has ended", user.name);
            return Ok(());
        }
        if Instant::now() >= until {
            say!("the remote session of {} is still ending; continuing", user.name);
            return Ok(());
        }
        std::thread::sleep(Duration::from_millis(200));
    }
}

/// Whether `uid` still runs KWin or plasmashell.
fn plasma_running(uid: u32) -> bool {
    let Ok(dir) = std::fs::read_dir("/proc") else {
        return false;
    };
    dir.flatten().any(|e| {
        let p = e.path();
        let is_plasma = std::fs::read_link(p.join("exe"))
            .ok()
            .and_then(|exe| exe.file_name().map(|n| n.to_string_lossy().into_owned()))
            .is_some_and(|n| matches!(program_name(&n), "kwin_wayland" | "plasmashell"));
        if !is_plasma {
            return false;
        }
        std::fs::read_to_string(p.join("status"))
            .ok()
            .and_then(|s| {
                s.lines()
                    .find_map(|l| l.strip_prefix("Uid:"))
                    .and_then(|v| v.split_whitespace().next()?.parse::<u32>().ok())
            })
            .is_some_and(|u| u == uid)
    })
}

/// A program's name without nixpkgs' wrapper decoration (`.plasmashell-wrapped`).
fn program_name(file: &str) -> &str {
    file.strip_prefix('.')
        .and_then(|f| f.strip_suffix("-wrapped"))
        .unwrap_or(file)
}

#[cfg(test)]
mod tests {
    use super::*;
    use logind::{PAM_SERVICE, SEAT, tests::s};

    #[test]
    fn only_live_virtual_plsrdp_desktops_are_ended() {
        let mut closing = s("6", 1000, "user", "wayland", PAM_SERVICE, "", false);
        closing.state = "closing".into();
        let v = [
            s("1", 1000, "user", "tty", "login", SEAT, true),
            s("2", 1000, "manager", "unspecified", "systemd-user", "", false),
            s("3", 1000, "user", "wayland", "sddm", SEAT, false),
            s("5", 1000, "user", "wayland", PAM_SERVICE, "", false),
            closing,
            s("7", 1000, "user", "wayland", PAM_SERVICE, SEAT, false),
        ];
        assert_eq!(remote_sessions(&v), vec!["5".to_string()]);
        assert!(remote_sessions(&[]).is_empty());
    }

    #[test]
    fn seat_sessions_the_display_manager_does_not_reuse_are_brought_back() {
        let ours = s("7", 1000, "user", "wayland", PAM_SERVICE, SEAT, false);
        let auto = s("8", 1000, "user", "wayland", "sddm-autologin", SEAT, false);
        let plm = s(
            "10",
            1000,
            "user",
            "wayland",
            "plasmalogin-autologin",
            SEAT,
            false,
        );
        assert_eq!(seat_session(&[plm]).map(|s| s.id.as_str()), Some("10"));
        let sddm = s("9", 1000, "user", "wayland", "sddm", SEAT, false);
        let virt = s("5", 1000, "user", "wayland", PAM_SERVICE, "", false);
        assert_eq!(
            seat_session(std::slice::from_ref(&ours)).map(|s| s.id.as_str()),
            Some("7")
        );
        assert_eq!(seat_session(&[auto]).map(|s| s.id.as_str()), Some("8"));
        assert_eq!(seat_session(&[sddm]), None);
        assert_eq!(seat_session(&[virt]), None);
        let mut active = ours;
        active.active = true;
        assert_eq!(seat_session(&[active]), None);
    }

    #[test]
    fn wrapped_program_names() {
        assert_eq!(program_name(".plasmashell-wrapped"), "plasmashell");
        assert_eq!(program_name("kwin_wayland"), "kwin_wayland");
        assert_eq!(program_name(".x"), ".x");
    }
}
