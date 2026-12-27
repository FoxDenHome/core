//! plsrdp-helper: the only root component.
//!
//! The main process accepts connections on a systemd-provided socket, checks with
//! `SO_PEERCRED` that the peer is the `plsrdpd` user, and hands each connection to a
//! freshly exec'd single-threaded worker (`--worker`, connection on stdin). The worker
//! does PAM, decides between reuse / conflict / new session, and for a new session stays
//! alive holding the PAM handle until the session's process tree exits, then closes it.
//! See docs/security.md.

use std::{
    os::{
        fd::{FromRawFd, OwnedFd},
        unix::net::{UnixListener, UnixStream},
    },
    path::PathBuf,
    process::{Command, Stdio},
};

use anyhow::{Context, bail};
use clap::Parser;
use nix::{
    fcntl::{FcntlArg, FdFlag, fcntl},
    sys::socket::{getsockopt, sockopt::PeerCredentials},
    unistd::User,
};

mod logind;
mod oauth;
mod pam;
mod seat;
mod vt;
mod worker;

macro_rules! log {
    ($($t:tt)*) => { eprintln!("[{}] {}", std::process::id(), format!($($t)*)) };
}
pub(crate) use log;

#[derive(Debug, Clone, Parser)]
#[command(version, about)]
pub struct Config {
    /// Executable run as the user inside a new session (starts Plasma).
    #[arg(long, env = "PLSRDP_SESSION_COMMAND")]
    session_command: PathBuf,
    /// Path to loginctl.
    #[arg(long, env = "PLSRDP_LOGINCTL", default_value = "loginctl")]
    loginctl: PathBuf,
    /// Path to systemctl (starts plsrdp-guard).
    #[arg(long, env = "PLSRDP_SYSTEMCTL", default_value = "systemctl")]
    systemctl: PathBuf,
    /// Take over the user's desktop on the machine's seat instead of refusing the login
    /// (`conflictPolicy = "takeover"`, docs/spikes/S7.md).
    #[arg(long, env = "PLSRDP_TAKEOVER", default_value_t = false, action = clap::ArgAction::Set)]
    takeover: bool,
    /// With `takeover`: start new sessions on the seat when nobody else has a desktop
    /// there, so they can be taken back at the machine.
    #[arg(long, env = "PLSRDP_SEAT_SESSIONS", default_value_t = false, action = clap::ArgAction::Set)]
    seat_sessions: bool,
    /// Users allowed to log in. Empty means any user PAM accepts.
    #[arg(long = "allowed-user", env = "PLSRDP_ALLOWED_USERS", value_delimiter = ',')]
    allowed_users: Vec<String>,
    #[command(flatten)]
    oauth: oauth::Settings,
    /// The only non-root user allowed to talk to us.
    #[arg(long, env = "PLSRDP_DAEMON_USER", default_value = "plsrdp")]
    daemon_user: String,
    /// Directory for per-user lock files.
    #[arg(long, env = "RUNTIME_DIRECTORY", default_value = "/run/plsrdp-helper")]
    lock_dir: PathBuf,
    /// Internal: handle one connection on stdin.
    #[arg(long, hide = true)]
    worker: bool,
}

impl Config {
    /// Whether `user` (with `uid`) may log in. An empty list (including
    /// `PLSRDP_ALLOWED_USERS=""`, which clap parses as one empty entry) allows everyone
    /// except root: a root desktop over the network must be asked for by name.
    pub fn is_allowed(&self, user: &str, uid: u32) -> bool {
        let mut list = self.allowed_users.iter().filter(|u| !u.is_empty()).peekable();
        if uid == 0 {
            return self.is_listed(user);
        }
        list.peek().is_none() || self.is_listed(user)
    }

    /// Whether `user` is allowed by name. OAuth logins need this: with an empty list, an
    /// account at the provider named like a service account here would get a session as it.
    pub fn is_listed(&self, user: &str) -> bool {
        !user.is_empty() && self.allowed_users.iter().any(|u| u == user)
    }
}

fn main() {
    let cfg = Config::parse();
    let result = if cfg.worker {
        worker::run(&cfg)
    } else {
        serve(&cfg)
    };
    if let Err(e) = result {
        log!("fatal: {e:#}");
        std::process::exit(1);
    }
}

/// The listening socket passed by systemd (`plsrdp-helper.socket`).
fn listener_from_systemd() -> anyhow::Result<UnixListener> {
    let pid_ok = std::env::var("LISTEN_PID")
        .ok()
        .and_then(|p| p.parse::<u32>().ok())
        == Some(std::process::id());
    if !pid_ok || std::env::var("LISTEN_FDS").as_deref() != Ok("1") {
        bail!("expected exactly one socket from systemd (LISTEN_FDS=1)");
    }
    // SAFETY: systemd hands us fd 3 as the listening socket; we take sole ownership.
    let fd = unsafe { OwnedFd::from_raw_fd(3) };
    // Workers must not inherit the listening socket.
    fcntl(&fd, FcntlArg::F_SETFD(FdFlag::FD_CLOEXEC)).context("setting FD_CLOEXEC")?;
    Ok(UnixListener::from(fd))
}

fn serve(cfg: &Config) -> anyhow::Result<()> {
    let daemon_uid = User::from_name(&cfg.daemon_user)?
        .with_context(|| format!("daemon user {} does not exist", cfg.daemon_user))?
        .uid
        .as_raw();
    let listener = listener_from_systemd()?;
    let exe = std::env::current_exe().context("locating own executable")?;
    log!("ready; accepting requests from uid {daemon_uid}");

    for conn in listener.incoming() {
        let conn = match conn {
            Ok(c) => c,
            Err(e) => {
                log!("accept failed: {e}");
                continue;
            }
        };
        match getsockopt(&conn, PeerCredentials) {
            Ok(cred) if cred.uid() == daemon_uid => {}
            Ok(cred) => {
                log!("rejecting connection from uid {} pid {}", cred.uid(), cred.pid());
                continue;
            }
            Err(e) => {
                log!("SO_PEERCRED failed: {e}");
                continue;
            }
        }
        if let Err(e) = spawn_worker(&exe, conn) {
            log!("spawning worker failed: {e:#}");
        }
    }
    Ok(())
}

fn spawn_worker(exe: &std::path::Path, conn: UnixStream) -> anyhow::Result<()> {
    let mut child = Command::new(exe)
        .arg("--worker")
        .env_remove("LISTEN_PID")
        .env_remove("LISTEN_FDS")
        .env_remove("LISTEN_FDNAMES")
        .stdin(Stdio::from(OwnedFd::from(conn)))
        .spawn()
        .context("spawning worker")?;
    // Reap it whenever it finishes (which for a new session is when the session ends).
    std::thread::spawn(move || {
        let _ = child.wait();
    });
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn cfg(args: &[&str]) -> Config {
        let mut v = vec!["plsrdp-helper", "--session-command", "/bin/true"];
        v.extend_from_slice(args);
        Config::try_parse_from(v).unwrap()
    }

    #[test]
    fn empty_allowed_list_allows_everyone_but_root() {
        assert!(cfg(&[]).is_allowed("alice", 1000));
        // Regression: the NixOS module passes an empty string when allowedUsers = [ ].
        assert!(cfg(&["--allowed-user", ""]).is_allowed("alice", 1000));
        assert!(!cfg(&[]).is_allowed("root", 0));
        assert!(!cfg(&["--allowed-user", ""]).is_allowed("root", 0));
        // Any name that resolves to uid 0 counts as root.
        assert!(!cfg(&[]).is_allowed("toor", 0));
    }

    #[test]
    fn allowed_list_restricts() {
        let c = cfg(&["--allowed-user", "alice,carol"]);
        assert!(c.is_allowed("alice", 1000));
        assert!(c.is_allowed("carol", 1002));
        assert!(!c.is_allowed("bob", 1001));
        assert!(!c.is_allowed("", 1003));
        assert!(!c.is_allowed("root", 0));
    }

    #[test]
    fn listed_needs_the_name() {
        assert!(cfg(&["--allowed-user", "alice"]).is_listed("alice"));
        assert!(!cfg(&["--allowed-user", "alice"]).is_listed("bob"));
        assert!(!cfg(&[]).is_listed("alice"));
        assert!(!cfg(&["--allowed-user", ""]).is_listed(""));
    }

    #[test]
    fn root_only_by_name() {
        assert!(cfg(&["--allowed-user", "root"]).is_allowed("root", 0));
        assert!(!cfg(&["--allowed-user", "root"]).is_allowed("toor", 0));
    }
}
