//! Sessions on the seat (docs/spikes/S7.md): taking one off the monitors for a remote
//! client, and starting one for a remote login.
//!
//! Either way plsrdp-guard (a system service) ends up holding the seat: its own VT in
//! front, VT switching locked, until the user logs in at the machine.

use std::{
    process::Command,
    time::{Duration, Instant},
};

use anyhow::{Context, bail};

use crate::{Config, log, logind, vt};

pub const GUARD_UNIT: &str = "plsrdp-guard.service";

fn systemctl(cfg: &Config, args: &[&str]) -> anyhow::Result<()> {
    let out = Command::new(&cfg.systemctl)
        .args(args)
        .output()
        .context("running systemctl")?;
    if !out.status.success() {
        bail!(
            "systemctl {} failed: {}",
            args.join(" "),
            String::from_utf8_lossy(&out.stderr).trim()
        );
    }
    Ok(())
}

/// Have the guard hold the seat. Returns once it does (the unit is `Type=notify`).
fn start_guard(cfg: &Config) -> anyhow::Result<()> {
    systemctl(cfg, &["start", GUARD_UNIT])
}

/// Take the user's session on the seat off the monitors and unlock it for the remote
/// client, who just gave the user's password.
pub fn hold(cfg: &Config, id: &str) -> anyhow::Result<()> {
    start_guard(cfg)?;
    if !logind::wait_for(&cfg.loginctl, id, Duration::from_secs(10), |s| !s.active)? {
        bail!("session {id} is still on screen (or gone) with the guard running");
    }
    logind::unlock(&cfg.loginctl, id).context("unlocking the session")
}

/// Before a new session on the seat: a VT for it, held open until the session has it.
///
/// The guard may still hold the seat from a session that just ended; it lets go when
/// stopped with no desktop left (`decide` only starts a seat session when nobody else
/// has one on the seat).
pub fn prepare(cfg: &Config) -> anyhow::Result<vt::Tty> {
    let _ = systemctl(cfg, &["stop", GUARD_UNIT]);
    let console = vt::Console::open()?;
    let n = console.free()?;
    vt::Tty::open(n)
}

/// After forking the new session (already in front): wait until KWin runs, locked, then
/// have the guard take the seat and unlock the session for the remote client.
///
/// KWin cannot start off screen: it needs DRM master once to set up its outputs, and
/// does not recover if it never had it (S7). With `--lockscreen` (the KWin launcher
/// passes it for seat sessions) it is locked before its first client starts, so the
/// monitors only ever show the lock screen.
pub fn hold_new(cfg: &Config, id: &str, uid: u32, vt: vt::Tty) -> anyhow::Result<()> {
    // Within plsrdpd's 60 s for the whole login.
    let until = Instant::now() + Duration::from_secs(50);
    loop {
        if user_runs(uid, "kscreenlocker_greet") {
            break;
        }
        match logind::session(&cfg.loginctl, id)? {
            None => bail!("session {id} ended while starting"),
            Some(s) if s.locked => break,
            Some(_) => {}
        }
        if Instant::now() >= until {
            bail!("KWin did not come up locked in time");
        }
        std::thread::sleep(Duration::from_millis(200));
    }
    // Plasma must finish starting on the (locked) monitors: plasmashell builds a new
    // user's first layout from the screens it sees, and crashes when there are none
    // (KWin drops them once the guard takes the seat). Startup is done once plasmashell
    // runs and the splash screen is gone.
    loop {
        if user_runs(uid, "plasmashell") && !user_runs(uid, "ksplashqml") {
            break;
        }
        if logind::session(&cfg.loginctl, id)?.is_none() {
            bail!("session {id} ended while starting");
        }
        if Instant::now() >= until {
            log!("session {id}: Plasma has not finished starting; taking the seat anyway");
            break;
        }
        std::thread::sleep(Duration::from_millis(200));
    }
    log!(
        "session {id} is up and locked on VT {}; the guard takes the seat",
        vt.n
    );
    drop(vt);
    hold(cfg, id)
}

/// Whether a process of `uid` runs the program `name` (nixpkgs wrappers included).
pub fn user_runs(uid: u32, name: &str) -> bool {
    let Ok(dir) = std::fs::read_dir("/proc") else {
        return false;
    };
    dir.flatten().any(|e| {
        let p = e.path();
        let matches = std::fs::read_link(p.join("exe"))
            .ok()
            .and_then(|exe| exe.file_name().map(|n| n.to_string_lossy().into_owned()))
            .is_some_and(|n| program_name(&n) == name);
        matches
            && std::fs::read_to_string(p.join("status"))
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
pub fn program_name(file: &str) -> &str {
    file.strip_prefix('.')
        .and_then(|f| f.strip_suffix("-wrapped"))
        .unwrap_or(file)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn wrapped_program_names() {
        assert_eq!(program_name(".plasmashell-wrapped"), "plasmashell");
        assert_eq!(program_name("kwin_wayland"), "kwin_wayland");
        assert_eq!(program_name(".x"), ".x");
    }
}
