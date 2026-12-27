//! One login request: authenticate, then reuse / refuse / create a session.

use std::{
    collections::BTreeMap,
    ffi::CString,
    fs::OpenOptions,
    os::{
        fd::{AsRawFd, FromRawFd},
        unix::net::UnixStream,
    },
    time::Duration,
};

use anyhow::Context;
use nix::{
    fcntl::{Flock, FlockArg},
    sys::{
        signal::{SigHandler, SigSet, SigmaskHow, Signal, signal, sigprocmask},
        wait::{WaitStatus, waitpid},
    },
    unistd::{ForkResult, Gid, Pid, Uid, User, chdir, execve, fork, initgroups, setgid, setsid, setuid},
};
use plsrdp_ipc::{
    helper::{Credentials, HelperRequest, HelperResponse, MAX_FRAME},
    oauth::ExchangeResponse,
    read_frame_sync, write_frame_sync,
};

use crate::{
    Config, log,
    logind::{self, Decision},
    oauth,
    pam::{self, Pam, PamError},
    seat,
};

pub fn run(cfg: &Config) -> anyhow::Result<()> {
    // SAFETY: the main process gave us the connection as stdin and nothing else uses fd 0.
    let mut conn = unsafe { UnixStream::from_raw_fd(0) };
    conn.set_read_timeout(Some(Duration::from_secs(10)))?;
    conn.set_write_timeout(Some(Duration::from_secs(10)))?;

    let req: HelperRequest = match read_frame_sync(&mut conn, MAX_FRAME) {
        Ok(Some(r)) => r,
        Ok(None) => return Ok(()),
        Err(e) => {
            log!("bad request: {e}");
            return reply(&mut conn, HelperResponse::InvalidRequest);
        }
    };
    if let Err(e) = req.validate() {
        log!("invalid request: {e}");
        return reply(&mut conn, HelperResponse::InvalidRequest);
    }
    let HelperRequest::Login {
        credentials,
        rhost,
        width,
        height,
    } = req;

    let Authenticated {
        mut pam,
        username,
        user,
    } = match authenticate(cfg, credentials, &rhost)? {
        Ok(a) => a,
        Err(refusal) => return reply(&mut conn, refusal),
    };
    let uid = user.uid.as_raw();

    // Serialise concurrent logins of the same user between the logind check and session creation.
    let lock_path = cfg.lock_dir.join(format!("user-{uid}.lock"));
    let lock_file = OpenOptions::new()
        .create(true)
        .truncate(false)
        .write(true)
        .open(&lock_path)?;
    let _lock = Flock::lock(lock_file, FlockArg::LockExclusive).map_err(|(_, e)| e)?;

    let mine = logind::sessions_of(&cfg.loginctl, uid)?;
    let seat = if cfg.takeover {
        logind::seat_sessions(&cfg.loginctl)?
    } else {
        Vec::new()
    };
    let seat_ok = cfg.seat_sessions && cfg.takeover && logind::seat_can_graphical(&cfg.loginctl);
    let on_seat = match logind::decide(&mine, &seat, cfg.takeover, seat_ok) {
        Decision::Conflict => {
            log!("{username:?} has a local graphical session; refusing");
            return reply(&mut conn, HelperResponse::LocalSessionConflict);
        }
        Decision::Reuse(session_id) => {
            log!("{username:?} reattaching to session {session_id}");
            return reply(
                &mut conn,
                HelperResponse::Ok {
                    session_id,
                    uid,
                    username,
                },
            );
        }
        Decision::Hold(session_id) => {
            log!("{username:?} takes over session {session_id} on the seat");
            return match seat::hold(cfg, &session_id) {
                Ok(()) => reply(
                    &mut conn,
                    HelperResponse::Ok {
                        session_id,
                        uid,
                        username,
                    },
                ),
                Err(e) => {
                    log!("taking over session {session_id} failed: {e:#}");
                    reply(&mut conn, HelperResponse::InternalError)
                }
            };
        }
        Decision::Create { seat } => seat,
    };

    for (k, v) in [
        ("XDG_SESSION_TYPE", "wayland"),
        ("XDG_SESSION_CLASS", "user"),
        ("XDG_SESSION_DESKTOP", "KDE"),
        ("XDG_CURRENT_DESKTOP", "KDE"),
    ] {
        pam.putenv(k, v)
            .map_err(|e| anyhow::anyhow!("pam_putenv: {}", pam.strerror(e)))?;
    }
    // A session on the seat: on a VT of its own, and local (it is shown at the machine
    // once handed back; polkit and logind treat remote sessions differently).
    let vt = if on_seat {
        match seat::prepare(cfg) {
            Ok(vt) => {
                let n = vt.n.to_string();
                pam.putenv("XDG_SEAT", logind::SEAT)
                    .and_then(|()| pam.putenv("XDG_VTNR", &n))
                    .and_then(|()| pam.clear_rhost())
                    .map_err(|e| anyhow::anyhow!("PAM: {}", pam.strerror(e)))?;
                Some(vt)
            }
            Err(e) => {
                log!("cannot start {username:?} on the seat, starting a virtual session: {e:#}");
                None
            }
        }
    } else {
        None
    };
    if let Err(e) = pam.open_session() {
        log!("opening session for {username:?} failed: {}", pam.strerror(e));
        return reply(&mut conn, HelperResponse::InternalError);
    }
    let Some(session_id) = pam.getenv("XDG_SESSION_ID") else {
        log!("pam_systemd did not register a logind session for {username:?}");
        let _ = pam.close_session();
        return reply(&mut conn, HelperResponse::InternalError);
    };
    if vt.is_some() {
        // On screen before KWin starts: it needs DRM master once (S7). It starts locked.
        if let Err(e) = logind::activate(&cfg.loginctl, &session_id) {
            log!("bringing session {session_id} to the front: {e:#}");
        }
    }

    let env = session_env(&pam, &user, width, height, vt.is_some());
    // SAFETY: this worker is single-threaded, so fork is safe; the child only execs.
    let child = match unsafe { fork() } {
        Ok(ForkResult::Child) => exec_session(&user, &cfg.session_command, &env),
        Ok(ForkResult::Parent { child }) => child,
        Err(e) => {
            log!("fork failed: {e}");
            let _ = pam.close_session();
            return reply(&mut conn, HelperResponse::InternalError);
        }
    };
    log!("started session {session_id} for {username:?} ({width}x{height}), leader pid {child}");
    if let Some(vt) = vt
        && let Err(e) = seat::hold_new(cfg, &session_id, uid, vt)
    {
        // A session that did not come up locked, or that the guard could not take off the
        // monitors, is ended rather than left on screen.
        log!("session {session_id} did not come up on the seat, ending it: {e:#}");
        let _ = logind::terminate(&cfg.loginctl, &session_id);
        let _ = reply(&mut conn, HelperResponse::InternalError);
        drop(conn);
        drop(_lock);
        let status = wait_for(child);
        log!("session {session_id} ended ({status:?}); closing PAM session");
        let _ = pam.close_session();
        return Ok(());
    }
    reply(
        &mut conn,
        HelperResponse::Ok {
            session_id: session_id.clone(),
            uid,
            username,
        },
    )?;
    drop(conn);
    drop(_lock);

    let status = wait_for(child);
    log!("session {session_id} ended ({status:?}); closing PAM session");
    if let Err(e) = pam.close_session() {
        log!("pam close_session for {session_id} failed: {}", pam.strerror(e));
    } else {
        log!("closed PAM session {session_id}");
    }
    Ok(())
}

/// A user who proved who they are and may log in here.
struct Authenticated {
    pam: Pam,
    username: String,
    user: User,
}

/// Check the credentials, that they belong to a user of this machine who may log in, and
/// the account. The inner error is the answer to a login that is refused.
fn authenticate(
    cfg: &Config,
    credentials: Credentials,
    rhost: &str,
) -> anyhow::Result<Result<Authenticated, HelperResponse>> {
    let (username, password) = match credentials {
        Credentials::Password { username, password } => (username, Some(password)),
        Credentials::OAuth {
            code,
            verifier,
            nonce,
        } => match oauth::exchange(&cfg.oauth, code, verifier, nonce) {
            Ok(Some(ExchangeResponse::User(username))) => (username, None),
            Ok(Some(ExchangeResponse::Rejected)) => {
                log!("OAuth login from {rhost} failed");
                return Ok(Err(HelperResponse::AuthFailed));
            }
            Ok(Some(ExchangeResponse::Unavailable)) => return Ok(Err(HelperResponse::ProviderUnavailable)),
            Ok(None) => {
                log!("OAuth login from {rhost}, but OAuth is off");
                return Ok(Err(HelperResponse::InvalidRequest));
            }
            Err(e) => {
                log!("OAuth login from {rhost}: {e:#}");
                return Ok(Err(HelperResponse::InternalError));
            }
        },
    };

    let secret = password.as_ref().map_or("", |p| p.0.as_str());
    let mut pam = match Pam::start(logind::PAM_SERVICE, &username, secret) {
        Ok(p) => p,
        Err(PamError(rc)) => {
            log!("pam_start failed: {rc}");
            return Ok(Err(HelperResponse::InternalError));
        }
    };
    let by_password = password.is_some();
    drop(password);
    if !rhost.is_empty() {
        let _ = pam.set_rhost(rhost);
    }
    if by_password && let Err(e) = pam.authenticate() {
        log!(
            "authentication for {username:?} from {rhost} failed: {}",
            pam.strerror(e)
        );
        return Ok(Err(map_auth_error(e)));
    }
    let Some(user) = User::from_name(&username)? else {
        log!("{username:?} authenticated but has no passwd entry");
        return Ok(Err(if by_password {
            HelperResponse::InternalError
        } else {
            HelperResponse::NotAllowed
        }));
    };
    let uid = user.uid.as_raw();
    if !cfg.is_allowed(&username, uid) || !(by_password || cfg.is_listed(&username)) {
        log!("{username:?} (uid {uid}) authenticated but may not log in (allowedUsers; root only by name)");
        return Ok(Err(HelperResponse::NotAllowed));
    }
    // With a password, `Pam::authenticate` did this.
    if !by_password && let Err(e) = pam.account() {
        log!("account {username:?} may not be used: {}", pam.strerror(e));
        return Ok(Err(map_auth_error(e)));
    }
    Ok(Ok(Authenticated { pam, username, user }))
}

fn reply(conn: &mut UnixStream, resp: HelperResponse) -> anyhow::Result<()> {
    write_frame_sync(conn, &resp, MAX_FRAME).context("writing reply")
}

fn map_auth_error(e: PamError) -> HelperResponse {
    match e.0 {
        pam::PAM_AUTH_ERR
        | pam::PAM_USER_UNKNOWN
        | pam::PAM_MAXTRIES
        | pam::PAM_CRED_INSUFFICIENT
        | pam::PAM_AUTHINFO_UNAVAIL => HelperResponse::AuthFailed,
        pam::PAM_ACCT_EXPIRED | pam::PAM_PERM_DENIED | pam::PAM_NEW_AUTHTOK_REQD => {
            HelperResponse::AccountUnavailable
        }
        _ => HelperResponse::InternalError,
    }
}

fn session_env(pam: &Pam, user: &User, width: u16, height: u16, on_seat: bool) -> Vec<CString> {
    let mut env = BTreeMap::new();
    let home = user.dir.to_string_lossy().into_owned();
    let shell = user.shell.to_string_lossy().into_owned();
    env.insert("HOME".to_string(), home);
    env.insert("USER".to_string(), user.name.clone());
    env.insert("LOGNAME".to_string(), user.name.clone());
    env.insert("SHELL".to_string(), shell);
    env.insert(
        "PATH".to_string(),
        "/run/wrappers/bin:/run/current-system/sw/bin".to_string(),
    );
    for entry in pam.envlist() {
        if let Some((k, v)) = entry.to_string_lossy().split_once('=') {
            env.insert(k.to_string(), v.to_string());
        }
    }
    env.insert("PLSRDP_SESSION".to_string(), "1".to_string());
    if on_seat {
        env.insert("PLSRDP_SEAT".to_string(), "1".to_string());
    }
    env.insert("PLSRDP_WIDTH".to_string(), width.to_string());
    env.insert("PLSRDP_HEIGHT".to_string(), height.to_string());
    env.into_iter()
        .filter_map(|(k, v)| CString::new(format!("{k}={v}")).ok())
        .collect()
}

/// In the forked child: drop to the user and exec the session command. Never returns.
fn exec_session(user: &User, command: &std::path::Path, env: &[CString]) -> ! {
    let fail = |what: &str, e: nix::Error| -> ! {
        eprintln!("[{}] session child: {what}: {e}", std::process::id());
        // SAFETY: _exit is always safe and skips destructors of the parent's state.
        unsafe { libc::_exit(127) }
    };
    if let Err(e) = setsid() {
        fail("setsid", e);
    }
    let name = CString::new(user.name.clone()).unwrap_or_default();
    if let Err(e) = initgroups(&name, user.gid) {
        fail("initgroups", e);
    }
    if let Err(e) = setgid(user.gid) {
        fail("setgid", e);
    }
    if let Err(e) = setuid(user.uid) {
        fail("setuid", e);
    }
    if Uid::current() != user.uid || Uid::effective() != user.uid || Gid::effective() != user.gid {
        fail("privilege drop did not stick", nix::Error::EPERM);
    }
    if chdir(&user.dir).is_err() {
        let _ = chdir("/");
    }
    // Rust ignores SIGPIPE at startup and that would be inherited across exec.
    // SAFETY: resetting dispositions to default in a single-threaded child before exec.
    unsafe {
        let _ = signal(Signal::SIGPIPE, SigHandler::SigDfl);
    }
    let _ = sigprocmask(SigmaskHow::SIG_SETMASK, Some(&SigSet::empty()), None);
    match OpenOptions::new().read(true).open("/dev/null") {
        Ok(null) => {
            // SAFETY: replacing stdin (the helper connection) with /dev/null.
            unsafe { libc::dup2(null.as_raw_fd(), 0) };
        }
        Err(_) => fail("opening /dev/null", nix::Error::ENOENT),
    }
    let path = match CString::new(command.as_os_str().as_encoded_bytes()) {
        Ok(p) => p,
        Err(_) => fail("session command path", nix::Error::EINVAL),
    };
    let Err(e) = execve(&path, std::slice::from_ref(&path), env);
    fail("execve", e)
}

fn wait_for(pid: Pid) -> Option<WaitStatus> {
    loop {
        match waitpid(pid, None) {
            Ok(s @ (WaitStatus::Exited(..) | WaitStatus::Signaled(..))) => return Some(s),
            Ok(_) | Err(nix::Error::EINTR) => continue,
            Err(_) => return None,
        }
    }
}
