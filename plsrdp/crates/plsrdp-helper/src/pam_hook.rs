//! plsrdp-pam-hook: run by `pam_exec` in the account phase of SDDM's PAM service, as
//! root, after the user typed the right password at the greeter.
//!
//! If that user has a plsrdp session, it is ended before SDDM starts Plasma: both would
//! run in the same systemd user manager, which cannot hold two Plasma sessions (S4), and
//! a plsrdp session runs on KWin's virtual backend, so it cannot move to the monitors.
//! Logging in at the machine always wins; unsaved work in the remote session is lost, as
//! with any logout.
//!
//! The exit status is always 0: a broken plsrdp must never keep anyone from logging in
//! at the machine.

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
        .filter(|s| s.is_graphical_user() && s.is_ours())
        .map(|s| s.id.clone())
        .collect()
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
    if let Err(e) = run(&args, &user) {
        say!("{user}: {e:#}");
    }
}

fn run(args: &Args, username: &str) -> anyhow::Result<()> {
    let Some(user) = User::from_name(username)? else {
        return Ok(());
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
    let ids = remote_sessions(&logind::sessions_of(&args.loginctl, uid)?);
    if !ids.is_empty() {
        end_remote(&args.loginctl, &args.systemctl, &user, &ids)?;
    }
    Ok(())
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
    use logind::PAM_SERVICE;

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
    fn only_live_plsrdp_desktops_are_ended() {
        let v = [
            s("1", "user", "tty", "active", "login"),
            s("2", "manager", "unspecified", "active", "systemd-user"),
            s("3", "user", "wayland", "online", "sddm"),
            s("5", "user", "wayland", "online", PAM_SERVICE),
            s("6", "user", "wayland", "closing", PAM_SERVICE),
        ];
        assert_eq!(remote_sessions(&v), vec!["5".to_string()]);
        assert!(remote_sessions(&[]).is_empty());
    }

    #[test]
    fn wrapped_program_names() {
        assert_eq!(program_name(".plasmashell-wrapped"), "plasmashell");
        assert_eq!(program_name("kwin_wayland"), "kwin_wayland");
        assert_eq!(program_name(".x"), ".x");
    }
}
