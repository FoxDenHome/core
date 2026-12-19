//! plsrdp-guard: holds the machine's seat while desktops on it are used remotely
//! (docs/spikes/S7.md).
//!
//! A session on the seat that is used over plsrdp is not on screen: its VT is in the
//! background, and KWin streams it through a virtual output. It is unlocked, so anyone
//! at the machine who switched to it (Ctrl+Alt+F<n>) would be in it. While such sessions
//! exist, the guard keeps a text VT of its own in front and locks VT switching
//! (VT_LOCKSWITCH): the kernel then refuses every switch, from the keyboard, `chvt` and
//! logind alike. The lock outlives the guard, so if the guard dies, the seat stays put.
//!
//! On its VT the guard asks for a password. When the user whose desktop it holds logs in,
//! it unlocks switching and brings that session to the front; when no desktop is left on
//! the seat, it hands the seat to the display manager's login screen.
//!
//! Run as root by `plsrdp-guard.service`; plsrdp-helper starts it before it hands a
//! session on the seat to a remote client.

use std::{
    collections::BTreeSet,
    path::{Path, PathBuf},
    process::Command,
    sync::atomic::{AtomicBool, Ordering},
    time::{Duration, Instant},
};

use anyhow::bail;
use clap::Parser;
use nix::sys::signal::{SaFlags, SigAction, SigHandler, SigSet, Signal, sigaction};

mod logind;
mod pam;
mod vt;

use logind::SessionInfo;
use vt::{Console, Tty};

macro_rules! log {
    ($($t:tt)*) => { eprintln!($($t)*) };
}

#[derive(Debug, Parser)]
#[command(version, about)]
struct Args {
    #[arg(long, default_value = "loginctl")]
    loginctl: PathBuf,
    #[arg(long, default_value = "busctl")]
    busctl: PathBuf,
    /// PAM service for the password asked on the guard's screen.
    #[arg(long, default_value = "plsrdp-guard")]
    pam_service: String,
    /// How long to keep the seat with no desktop on it: plsrdp-helper starts the guard
    /// just before the session it is for.
    #[arg(long, default_value_t = 30)]
    grace_secs: u64,
    /// Emergency only: allow VT switching again and exit, whatever is on the seat.
    #[arg(long)]
    unlock: bool,
}

/// Exists while a guard holds the seat (read by the module's Ctrl+Alt+Del unit).
const HELD_DIR: &str = "/run/plsrdp-guard";
const HELD_MARK: &str = "/run/plsrdp-guard/holding";

static STOP: AtomicBool = AtomicBool::new(false);

extern "C" fn on_stop(_: libc::c_int) {
    STOP.store(true, Ordering::Relaxed);
}

fn main() {
    let args = Args::parse();
    if args.unlock {
        match Console::open().and_then(|c| c.unlock_switching()) {
            Ok(()) => {
                let _ = std::fs::remove_file(HELD_MARK);
                log!("VT switching is allowed again");
            }
            Err(e) => {
                log!("{e:#}");
                std::process::exit(1);
            }
        }
        return;
    }
    // No SA_RESTART: a signal ends the poll on the terminal, and the loop sees STOP.
    let action = SigAction::new(SigHandler::Handler(on_stop), SaFlags::empty(), SigSet::empty());
    for sig in [Signal::SIGTERM, Signal::SIGINT, Signal::SIGHUP] {
        // SAFETY: the handler only stores to an atomic.
        let _ = unsafe { sigaction(sig, &action) };
    }
    if let Err(e) = Guard::new(args).and_then(|mut g| g.run()) {
        log!("fatal: {e:#}");
        std::process::exit(1);
    }
}

/// `sd_notify` to the service manager, if it asked.
fn notify(state: &str) {
    let Some(path) = std::env::var_os("NOTIFY_SOCKET") else {
        return;
    };
    let sock = match std::os::unix::net::UnixDatagram::unbound() {
        Ok(s) => s,
        Err(_) => return,
    };
    let bytes = path.as_encoded_bytes();
    let r = if let Some(name) = bytes.strip_prefix(b"@") {
        use std::os::linux::net::SocketAddrExt;
        std::os::unix::net::SocketAddr::from_abstract_name(name)
            .and_then(|a| sock.send_to_addr(state.as_bytes(), &a))
    } else {
        sock.send_to(state.as_bytes(), Path::new(&path))
    };
    if let Err(e) = r {
        log!("sd_notify: {e}");
    }
}

/// The desktops the guard keeps off screen: every graphical session on the seat.
fn held(seat: &[SessionInfo]) -> Vec<&SessionInfo> {
    seat.iter().filter(|s| s.is_graphical_user()).collect()
}

/// What the guard does after `user` typed the right password.
#[derive(Debug, PartialEq, Eq)]
enum Handover {
    /// Bring this session to the front.
    To(String),
    /// The user has no desktop here.
    NothingOfTheirs,
    /// Someone else's desktop is held too: it would be one Ctrl+Alt+F<n> away from the
    /// user once switching works again.
    OthersHeld,
}

fn handover(held: &[&SessionInfo], user: &str) -> Handover {
    if held.iter().any(|s| s.user != user) {
        if held.iter().any(|s| s.user == user) {
            return Handover::OthersHeld;
        }
        return Handover::NothingOfTheirs;
    }
    match held.first() {
        Some(s) => Handover::To(s.id.clone()),
        None => Handover::NothingOfTheirs,
    }
}

fn owners(held: &[&SessionInfo]) -> Vec<String> {
    held.iter()
        .map(|s| s.user.clone())
        .collect::<BTreeSet<_>>()
        .into_iter()
        .collect()
}

#[derive(Debug, Clone, PartialEq, Eq)]
enum Prompt {
    User,
    Password(String),
}

struct Guard {
    args: Args,
    console: Console,
    tty: Option<Tty>,
    hostname: String,
}

impl Guard {
    fn new(args: Args) -> anyhow::Result<Self> {
        Ok(Guard {
            args,
            console: Console::open()?,
            tty: None,
            hostname: std::fs::read_to_string("/proc/sys/kernel/hostname")
                .map(|h| h.trim().to_string())
                .unwrap_or_default(),
        })
    }

    fn seat(&self) -> anyhow::Result<Vec<SessionInfo>> {
        logind::seat_sessions(&self.args.loginctl)
    }

    /// Put our own VT in front and lock switching. A VT in front that no session owns
    /// (ours, from before a restart, or a bare console) is taken as it is.
    fn take_seat(&mut self) -> anyhow::Result<()> {
        for attempt in 0..3 {
            let front = self.console.active()?;
            let seat = self.seat()?;
            let owned = seat.iter().any(|s| s.vtnr == front && s.state != "closing");
            let tty = if owned {
                let n = self.console.free()?;
                let tty = Tty::open(n)?; // open, so nobody else is handed it as free
                if !self.console.switch_to(n, Duration::from_secs(5))? {
                    // Switching may be locked by someone else; we are about to lock it anyway.
                    log!("VT {n} did not come to the front (attempt {attempt}); unlocking and retrying");
                    self.console.unlock_switching()?;
                    continue;
                }
                tty
            } else {
                Tty::open(front)?
            };
            self.console.lock_switching()?;
            if self.console.active()? != tty.n {
                // Something switched away between the switch and the lock.
                self.console.unlock_switching()?;
                continue;
            }
            log!("holding the seat on VT {}; VT switching is locked", tty.n);
            self.tty = Some(tty);
            return Ok(());
        }
        bail!("could not put a VT of our own in front")
    }

    /// Mark the seat as held: plsrdp-ctrl-alt-del.service (Ctrl+Alt+Del) then does not
    /// reboot, which on a text VT is habit at a login screen and would end the remote
    /// desktop. Like the VT lock, the mark outlives us (fails closed); only a release
    /// removes it.
    fn mark_held(&self) {
        let r = std::fs::create_dir_all(HELD_DIR).and_then(|()| std::fs::write(HELD_MARK, b""));
        if let Err(e) = r {
            log!("could not write {HELD_MARK}: {e}; Ctrl+Alt+Del reboots");
        }
    }

    fn release(&mut self) -> anyhow::Result<()> {
        let _ = std::fs::remove_file(HELD_MARK);
        if let Some(tty) = &self.tty {
            tty.write("\x1b[2J\x1b[H");
        }
        self.console.unlock_switching()
    }

    /// No desktop left on the seat: give it to the display manager's login screen.
    fn release_to_greeter(&mut self) -> anyhow::Result<()> {
        self.release()?;
        let seat = self.seat()?;
        if let Some(g) = seat.iter().find(|s| s.is_greeter()) {
            log!(
                "no desktop left on the seat; back to the login screen (session {})",
                g.id
            );
            return logind::activate(&self.args.loginctl, &g.id);
        }
        log!("no desktop left on the seat; asking the display manager for a login screen");
        let n: u32 = logind::SEAT.trim_start_matches("seat").parse().unwrap_or(0);
        let r = Command::new(&self.args.busctl)
            .args([
                "call",
                "org.freedesktop.DisplayManager",
                &format!("/org/freedesktop/DisplayManager/Seat{n}"),
                "org.freedesktop.DisplayManager.Seat",
                "SwitchToGreeter",
            ])
            .status();
        if !r.is_ok_and(|s| s.success()) {
            log!("the display manager did not answer; the seat shows a text console");
        }
        Ok(())
    }

    /// Bring session `id` to the front. On failure the seat is held again.
    fn hand_to(&mut self, id: &str) -> anyhow::Result<bool> {
        log!("handing the seat to session {id}");
        self.release()?;
        let shown = logind::activate(&self.args.loginctl, id).is_ok()
            && logind::wait_for(&self.args.loginctl, id, Duration::from_secs(10), |s| s.active)?;
        if !shown {
            log!("session {id} did not come to the front; holding the seat again");
            if let Some(tty) = &self.tty {
                let _ = self.console.switch_to(tty.n, Duration::from_secs(5));
            }
            self.tty = None;
            self.take_seat()?;
            self.mark_held();
            return Ok(false);
        }
        // They typed their password at the machine.
        if let Err(e) = logind::unlock(&self.args.loginctl, id) {
            log!("unlocking session {id}: {e:#}");
        }
        Ok(true)
    }

    fn draw(&self, owners: &[String], prompt: &Prompt, note: &str) {
        let Some(tty) = &self.tty else { return };
        let who = match owners {
            [] => "nobody".to_string(),
            [one] => one.clone(),
            [rest @ .., last] => format!("{} and {last}", rest.join(", ")),
        };
        let ask = match prompt {
            Prompt::User => "User: ".to_string(),
            Prompt::Password(u) => format!("Password for {u}: "),
        };
        let note = if note.is_empty() {
            String::new()
        } else {
            format!("  {note}\r\n\r\n")
        };
        tty.write(&format!(
            "\x1b[2J\x1b[H\r\n  {host}\r\n\r\n  This computer is in use remotely by {who}.\r\n  To use it here, log in.\r\n\r\n{note}  {ask}",
            host = self.hostname,
        ));
        let _ = tty.set_input(matches!(prompt, Prompt::User));
    }

    fn authenticate(&self, user: &str, password: &str) -> bool {
        let tty = self
            .tty
            .as_ref()
            .map(|t| format!("tty{}", t.n))
            .unwrap_or_default();
        let mut pam = match pam::Pam::start(&self.args.pam_service, user, password) {
            Ok(p) => p,
            Err(e) => {
                log!("pam_start: {}", e.0);
                return false;
            }
        };
        let _ = pam.set_tty(&tty);
        match pam.authenticate() {
            Ok(()) => true,
            Err(e) => {
                log!("authentication of {user:?} failed: {}", pam.strerror(e));
                false
            }
        }
    }

    fn run(&mut self) -> anyhow::Result<()> {
        self.take_seat()?;
        self.mark_held();
        notify("READY=1");
        let grace = Duration::from_secs(self.args.grace_secs);
        let mut empty_since: Option<Instant> = None;
        let mut shown: Option<(Vec<String>, Prompt, String)> = None;
        let mut prompt = Prompt::User;
        let mut note = String::new();
        loop {
            let seat = self.seat()?;
            let held = held(&seat);
            if STOP.load(Ordering::Relaxed) {
                if held.is_empty() {
                    return self.release_to_greeter();
                }
                log!(
                    "stopping with desktops held ({}); VT switching stays locked",
                    owners(&held).join(", ")
                );
                return Ok(());
            }
            if held.is_empty() {
                let since = *empty_since.get_or_insert_with(Instant::now);
                if since.elapsed() >= grace {
                    return self.release_to_greeter();
                }
            } else {
                empty_since = None;
            }
            // The lock should make this impossible; if it happens anyway, take it back.
            let front = self.console.active()?;
            if self.tty.as_ref().is_some_and(|t| t.n != front) {
                log!("VT {front} came to the front despite the lock; taking the seat back");
                self.tty = None;
                self.take_seat()?;
                shown = None;
            }
            let who = owners(&held);
            if let (Prompt::Password(_), [one]) = (&prompt, who.as_slice())
                && prompt != Prompt::Password(one.clone())
            {
                prompt = Prompt::User;
            }
            if prompt == Prompt::User && who.len() == 1 {
                prompt = Prompt::Password(who[0].clone());
            }
            let state = (who.clone(), prompt.clone(), note.clone());
            if shown.as_ref() != Some(&state) {
                self.draw(&who, &prompt, &note);
                shown = Some(state);
            }
            let Some(tty) = &self.tty else { continue };
            let Some(line) = tty.read_line(Duration::from_secs(1))? else {
                continue;
            };
            note.clear();
            let user = match &prompt {
                Prompt::User => {
                    let u = line.trim();
                    if !u.is_empty() {
                        prompt = Prompt::Password(u.to_string());
                    }
                    shown = None;
                    continue;
                }
                Prompt::Password(u) => u.clone(),
            };
            if who.len() != 1 {
                prompt = Prompt::User;
            }
            shown = None;
            if !self.authenticate(&user, &line) {
                std::thread::sleep(Duration::from_secs(2));
                note = "Login incorrect.".into();
                continue;
            }
            match handover(&held, &user) {
                Handover::To(id) => {
                    if self.hand_to(&id)? {
                        return Ok(());
                    }
                    note = "Could not switch to the desktop; try again.".into();
                }
                Handover::NothingOfTheirs => {
                    log!("{user} logged in at the guard, but has no desktop here");
                    note = format!("{user} has no desktop on this computer.");
                }
                Handover::OthersHeld => {
                    log!("{user} logged in at the guard, but other users' desktops are held too");
                    note = "Other users' desktops here are in use remotely too; \
                            this computer can be used here once they end."
                        .into();
                }
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use logind::{SEAT, tests::s};

    #[test]
    fn holds_desktops_on_the_seat_only() {
        let seat = [
            s("c1", 990, "greeter", "wayland", "sddm-greeter", SEAT, false),
            s("1", 1000, "user", "wayland", "sddm-autologin", SEAT, false),
            s("2", 1001, "user", "tty", "login", SEAT, false),
        ];
        let h = held(&seat);
        assert_eq!(h.len(), 1);
        assert_eq!(h[0].id, "1");
        assert_eq!(owners(&h), vec!["user1000".to_string()]);
    }

    #[test]
    fn hands_over_only_when_all_held_desktops_are_the_users() {
        let a = s("1", 1000, "user", "wayland", "plsrdp", SEAT, false);
        let b = s("2", 1001, "user", "wayland", "sddm", SEAT, false);
        assert_eq!(handover(&[&a], "user1000"), Handover::To("1".into()));
        assert_eq!(handover(&[&a], "user1001"), Handover::NothingOfTheirs);
        assert_eq!(handover(&[&a, &b], "user1000"), Handover::OthersHeld);
        assert_eq!(handover(&[&a, &b], "root"), Handover::NothingOfTheirs);
        assert_eq!(handover(&[], "user1000"), Handover::NothingOfTheirs);
    }
}
