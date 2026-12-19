//! plsrdp-agent: runs as the user inside a plsrdp session, and, with takeover, in every
//! Plasma session on the machine's seat. Captures a KWin output, injects input, and serves
//! RDP (ironrdp-server) on connections that plsrdpd hands over after redeeming a one-time
//! token.
//!
//! In a session on the seat, the output is a virtual one KWin adds for the stream, made
//! when a client connects while plsrdp-guard holds the seat and removed once the session
//! is back on the monitors (docs/spikes/S7.md).

use std::{
    cell::{Cell, RefCell},
    os::{fd::OwnedFd, unix::fs::MetadataExt},
    path::{Path, PathBuf},
    rc::Rc,
    sync::{Arc, OnceLock},
    time::Duration,
};

use anyhow::{Context, bail};
use clap::Parser;
use ironrdp_server::{
    CredentialDecision, CredentialValidationError, CredentialValidator, Credentials, DesktopSize, ErrorInfo,
    RdpServer, ServerEvent, TransportTls,
};
use plsrdp_ipc::{
    agent::{AgentToDaemon, DaemonToAgent, MAX_PACKET, PROTOCOL_VERSION, Secret},
    seqpacket::SeqPacket,
};
use subtle::ConstantTimeEq;
use tokio::{
    net::UnixStream,
    signal::unix::{SignalKind, signal},
    sync::{
        Notify,
        mpsc::{UnboundedSender, unbounded_channel},
    },
};
use tokio_rustls::TlsAcceptor;

mod audio;
mod capture;
mod clipboard;
mod display;
mod gfx;
mod input;
mod output;
mod scale;
mod session;
mod vaapi;

#[derive(Debug, Parser)]
#[command(version, about)]
struct Args {
    /// plsrdpd's agent registry socket.
    #[arg(long, env = "PLSRDP_AGENT_SOCKET", default_value = plsrdp_ipc::agent::DEFAULT_REGISTRY_SOCKET)]
    registry: PathBuf,
    /// Sync the clipboard (plain text) with clients.
    #[arg(long, env = "PLSRDP_CLIPBOARD", default_value_t = true, action = clap::ArgAction::Set)]
    clipboard: bool,
    /// Play the session's audio on clients (RDPSND).
    #[arg(long, env = "PLSRDP_AUDIO", default_value_t = true, action = clap::ArgAction::Set)]
    audio: bool,
    /// Offer H.264 (AVC420 over the graphics pipeline) to clients that support it.
    #[arg(long, env = "PLSRDP_H264", default_value_t = true, action = clap::ArgAction::Set)]
    h264: bool,
    /// Target H.264 bitrate in kbit/s.
    #[arg(long, env = "PLSRDP_H264_BITRATE_KBPS", default_value_t = 10_000,
          value_parser = clap::value_parser!(u32).range(100..=1_000_000))]
    h264_bitrate_kbps: u32,
    /// H.264 encoder: `auto` (VA-API if the device works, else OpenH264), `vaapi` or
    /// `software` (OpenH264).
    #[arg(long, env = "PLSRDP_H264_ENCODER", default_value = "auto",
          value_parser = ["auto", "vaapi", "software"])]
    h264_encoder: String,
    /// DRM render node for VA-API.
    #[arg(long, env = "PLSRDP_VAAPI_DEVICE", default_value = "/dev/dri/renderD128")]
    vaapi_device: PathBuf,
    /// Log the session out after it has had no client for this many minutes.
    #[arg(long, env = "PLSRDP_IDLE_LOGOUT_MINUTES",
          value_parser = clap::value_parser!(u32).range(1..=525_600))]
    idle_logout_minutes: Option<u32>,
    /// Serve sessions on the machine's seat too (`conflictPolicy = "takeover"`).
    #[arg(long, env = "PLSRDP_TAKEOVER", default_value_t = false, action = clap::ArgAction::Set)]
    takeover: bool,
}

/// Size of a seat session's virtual output until the client asks for its own.
const SEAT_DEFAULT_SIZE: (u32, u32) = (1920, 1080);

/// Accepts exactly the session user with the password plsrdpd handed over with this
/// connection: the one-time token (web clients) or the separate password from a native
/// client's redirection. plsrdpd already redeemed the token; this is defence in depth, and
/// for native clients the only check of the secret that never crossed the wire unencrypted.
struct TokenValidator {
    user: String,
    token: Secret,
    /// What a redirected client sent back instead of a password; see `scale`.
    cookie: scale::PasswordCookie,
}

impl TokenValidator {
    /// The token as a redirection carried it and a redirected client echoes it: NUL-terminated
    /// UTF-16LE, like plsrdpd's `redirection_pdu`.
    fn cookie_ok(&self) -> bool {
        let Some(cookie) = self.cookie.lock().unwrap().clone() else {
            return false;
        };
        let want = zeroize::Zeroizing::new(
            self.token
                .0
                .encode_utf16()
                .chain([0])
                .flat_map(u16::to_le_bytes)
                .collect::<Vec<u8>>(),
        );
        bool::from(cookie.as_slice().ct_eq(want.as_slice()))
    }
}

#[async_trait::async_trait]
impl CredentialValidator for TokenValidator {
    async fn validate(&self, c: &Credentials) -> Result<CredentialDecision, CredentialValidationError> {
        let user_ok = c.username == self.user;
        let token_ok = if c.password.is_empty() {
            self.cookie_ok()
        } else {
            bool::from(c.password.as_bytes().ct_eq(self.token.0.as_bytes()))
        };
        Ok(if user_ok && token_ok {
            CredentialDecision::Accept
        } else {
            tracing::warn!(username = %c.username, user_ok, token_ok, "rejecting RDP credentials");
            CredentialDecision::Reject
        })
    }
}

/// `TransportTls::AlreadyDone` never handshakes, but `with_tls` is what makes X.224 select
/// PROTOCOL_SSL (what the web client expects behind RDCleanPath). See docs/spikes/S5.md.
fn placeholder_tls() -> anyhow::Result<TlsAcceptor> {
    let cert = rcgen::generate_simple_self_signed(vec!["plsrdp-agent".to_string()])?;
    let key = rustls::pki_types::PrivateKeyDer::try_from(cert.signing_key.serialize_der())
        .map_err(|e| anyhow::anyhow!("key: {e}"))?;
    let provider = Arc::new(rustls::crypto::aws_lc_rs::default_provider());
    let config = rustls::ServerConfig::builder_with_provider(provider)
        .with_safe_default_protocol_versions()?
        .with_no_client_auth()
        .with_single_cert(vec![cert.cert.der().clone()], key)?;
    Ok(TlsAcceptor::from(Arc::new(config)))
}

static FATAL: OnceLock<UnboundedSender<String>> = OnceLock::new();

/// A worker thread lost something the agent cannot run without (KWin, PipeWire). The main
/// task disconnects the client cleanly and exits with an error, so systemd restarts us.
pub fn fatal(msg: String) {
    tracing::error!("{msg}");
    if FATAL.get().is_none_or(|tx| tx.send(msg).is_err()) {
        std::process::exit(1);
    }
}

/// Why we end a connection, as the RDP error code the client is told
/// (MS-RDPBCGR 2.2.5.1.1).
#[derive(Clone, Copy, Debug)]
enum Goodbye {
    /// A newer client took over.
    Replaced,
    /// The user logged out of the session.
    Logoff,
    /// The agent was stopped or restarted (by an administrator).
    Stopped,
    /// KWin or the screencast went away.
    DisplayGone,
    /// The user logged in at the machine; the session is on its monitors now.
    TakenAtMachine,
}

impl Goodbye {
    fn code(self) -> ironrdp_pdu::rdp::server_error_info::ProtocolIndependentCode {
        use ironrdp_pdu::rdp::server_error_info::ProtocolIndependentCode as C;
        match self {
            Goodbye::Replaced => C::DisconnectedByOtherconnection,
            Goodbye::Logoff => C::LogoffByUser,
            Goodbye::Stopped => C::RpcInitiatedDisconnect,
            Goodbye::DisplayGone => C::ServerDwmCrash,
            Goodbye::TakenAtMachine => C::RpcInitiatedDisconnectByuser,
        }
    }
}

/// The connection being served.
struct Current {
    id: u64,
    events: UnboundedSender<ServerEvent>,
}

impl Current {
    fn kick(&self, why: Goodbye) {
        // Set Error Info with the reason, then the Disconnect Provider Ultimatum, so the
        // client reports why rather than a lost connection.
        let _ = self
            .events
            .send(ServerEvent::Disconnect(ErrorInfo::ProtocolIndependentCode(
                why.code(),
            )));
    }
}

struct Ctx {
    user: String,
    /// What is captured: the session's only output from the start, or (seat session) a
    /// virtual output made for clients.
    capture: RefCell<Option<capture::Capture>>,
    /// The seat session, whose virtual output comes and goes; `None` for a virtual session.
    seat: Option<String>,
    /// Where the resizer sends new sizes: the current capture's.
    size_hint: Arc<std::sync::Mutex<Option<capture::SizeHint>>>,
    resizer: Option<output::Resizer>,
    clipboard: Option<clipboard::Clipboard>,
    audio: Option<audio::Audio>,
    /// H.264 bitrate in bit/s, or `None` with H.264 off.
    h264_bitrate: Option<u32>,
    h264_encoder: gfx::EncoderChoice,
    input: std::sync::mpsc::Sender<input::Cmd>,
    tls: TlsAcceptor,
    /// One viewer at a time: a new connection replaces this one.
    current: RefCell<Option<Current>>,
    next_id: Cell<u64>,
    /// Notified when the current connection ends.
    idle: Notify,
    /// Since when no client has been connected (`None` while one is).
    unattended_since: Cell<Option<tokio::time::Instant>>,
}

/// Stopped with the graphical session (logout), or on its own (restart by an admin)?
///
/// Being stopped with the session is the normal case, so that is the answer unless the
/// job list positively shows a stop of this agent alone: our own stop or restart job queued, none
/// for `graphical-session.target`. A failed or empty query (seen under heavy load) counts
/// as logout; the worst outcome of guessing wrong is a slightly off farewell message.
async fn why_stopped() -> Goodbye {
    let out = tokio::time::timeout(
        Duration::from_secs(2),
        tokio::process::Command::new("systemctl")
            .args(["--user", "list-jobs", "--plain", "--no-legend"])
            .output(),
    )
    .await;
    let jobs = match out {
        Ok(Ok(o)) => {
            if !o.status.success() {
                tracing::warn!(status = %o.status, stderr = %String::from_utf8_lossy(&o.stderr).trim(), "systemctl list-jobs");
            }
            String::from_utf8_lossy(&o.stdout).into_owned()
        }
        Ok(Err(e)) => {
            tracing::warn!("systemctl: {e}");
            String::new()
        }
        Err(_) => {
            tracing::warn!("systemctl list-jobs timed out");
            String::new()
        }
    };
    tracing::info!(jobs = %jobs.trim(), "stopping; queued systemd jobs");
    classify_stop(&jobs)
}

fn classify_stop(jobs: &str) -> Goodbye {
    let stopping = |unit: &str| {
        jobs.lines().any(|l| {
            let f: Vec<_> = l.split_whitespace().collect();
            matches!(f.as_slice(), [_, u, "stop" | "restart", ..] if *u == unit)
        })
    };
    if stopping("plsrdp-agent.service") && !stopping("graphical-session.target") {
        Goodbye::Stopped
    } else {
        Goodbye::Logoff
    }
}

impl Ctx {
    /// The frames for a new connection, starting a seat session's virtual output if needed.
    fn frames(&self) -> anyhow::Result<capture::FrameRx> {
        if let Some(c) = self.capture.borrow().as_ref() {
            return Ok(c.frames.clone());
        }
        let Some(session) = &self.seat else {
            bail!("the capture is gone");
        };
        if session::active(session) != Some(false) {
            bail!("the session is on the machine's monitors, not held by plsrdp-guard");
        }
        let (width, height) = SEAT_DEFAULT_SIZE;
        let c = capture::start(capture::Source::VirtualOutput { width, height })
            .context("adding a virtual output")?;
        let frames = c.frames.clone();
        *self.size_hint.lock().unwrap() = Some(c.hint.clone());
        self.capture.replace(Some(c));
        Ok(frames)
    }

    /// Remove a seat session's virtual output.
    fn drop_capture(&self) {
        if self.seat.is_some() && self.capture.replace(None).is_some() {
            self.size_hint.lock().unwrap().take();
            tracing::info!("virtual output removed");
        }
    }
}

/// End the current connection (if any) cleanly and wait, briefly, until it is gone.
async fn kick_current(ctx: &Ctx, why: Goodbye) {
    let gone = ctx.idle.notified();
    match ctx.current.borrow().as_ref() {
        Some(c) => c.kick(why),
        None => return,
    }
    if tokio::time::timeout(Duration::from_secs(3), gone).await.is_err() {
        tracing::warn!("the connection did not end in time");
    }
}

async fn serve(ctx: Rc<Ctx>, fd: OwnedFd, token: Secret, client: String) -> anyhow::Result<()> {
    let frames = ctx.frames()?;
    let std = std::os::unix::net::UnixStream::from(fd);
    std.set_nonblocking(true)?;
    let stream = UnixStream::from_std(std)?;
    let h264 = gfx::Active::default();
    let client_scale = scale::ClientScale::default();
    let cookie = scale::PasswordCookie::default();
    let id = ctx.next_id.get();
    ctx.next_id.set(id + 1);
    let mut server =
        RdpServer::builder()
            .with_addr(([127, 0, 0, 1], 3389))
            .with_tls(ctx.tls.clone())
            .with_input_handler(input::Forwarder::new(ctx.input.clone()))
            .with_display_handler(display::Display::new(
                frames.clone(),
                ctx.resizer.clone(),
                h264.clone(),
                client_scale.clone(),
            ))
            // A (re)connecting client gets the session resized to its window.
            .with_honor_client_desktop_size(Some(DesktopSize {
                width: output::MAX_SIZE as u16,
                height: output::MAX_SIZE as u16,
            }))
            .with_cliprdr_factory(ctx.clipboard.clone().map(|c| {
                Box::new(clipboard::Factory::new(c)) as Box<dyn ironrdp_server::CliprdrServerFactory>
            }))
            .with_sound_factory(
                ctx.audio.clone().map(|a| {
                    Box::new(audio::Factory::new(a, id)) as Box<dyn ironrdp_server::SoundServerFactory>
                }),
            )
            .with_gfx_factory(ctx.h264_bitrate.map(|bitrate| {
                Box::new(gfx::Factory::new(
                    frames.clone(),
                    bitrate,
                    ctx.h264_encoder.clone(),
                    h264.clone(),
                )) as Box<dyn ironrdp_server::GfxServerFactory>
            }))
            .with_credential_validator(Some(Arc::new(TokenValidator {
                user: ctx.user.clone(),
                token,
                cookie: cookie.clone(),
            })))
            .build();
    // One viewer at a time: the newest connection wins.
    let me = Current {
        id,
        events: server.event_sender().clone(),
    };
    ctx.unattended_since.set(None);
    if let Some(old) = ctx.current.replace(Some(me)) {
        tracing::info!("a new connection replaces the current one");
        old.kick(Goodbye::Replaced);
    }
    tracing::info!(%client, "RDP connection from plsrdpd");
    let r = server
        .run_connection_with(
            scale::Sniff::new(stream, client_scale, cookie),
            TransportTls::AlreadyDone,
        )
        .await;
    drop(server);
    if ctx.current.borrow().as_ref().is_some_and(|c| c.id == id) {
        ctx.current.replace(None);
        ctx.unattended_since.set(Some(tokio::time::Instant::now()));
    }
    ctx.idle.notify_waiters();
    Ok(r?)
}

/// Only the owner of the registry's directory can have created the socket; insist that
/// we talk to that user (plsrdpd), not something that squatted the path.
fn check_registry_peer(path: &Path, sock: &SeqPacket) -> anyhow::Result<()> {
    let dir = path.parent().context("registry socket path has no directory")?;
    let meta = std::fs::metadata(dir).with_context(|| format!("stat {}", dir.display()))?;
    if meta.mode() & 0o022 != 0 {
        bail!("{} is writable by others", dir.display());
    }
    let peer = sock.peer()?;
    if peer.uid != meta.uid() {
        bail!(
            "registry peer uid {} does not own {} (uid {})",
            peer.uid,
            dir.display(),
            meta.uid()
        );
    }
    Ok(())
}

async fn registered(ctx: &Rc<Ctx>, path: &Path) -> anyhow::Result<()> {
    let sock = SeqPacket::connect(path)
        .await
        .with_context(|| format!("connecting to {}", path.display()))?;
    check_registry_peer(path, &sock)?;
    sock.send_msg(
        &AgentToDaemon::Hello {
            version: PROTOCOL_VERSION,
        },
        None,
        MAX_PACKET,
    )
    .await?;
    tracing::info!(registry = %path.display(), "registered with plsrdpd");
    loop {
        let Some((msg, fds)) = sock.recv_msg::<DaemonToAgent>(MAX_PACKET).await? else {
            bail!("plsrdpd closed the registry connection");
        };
        let DaemonToAgent::Connection { password, client } = msg;
        let Ok([fd]) = <[OwnedFd; 1]>::try_from(fds) else {
            tracing::warn!("connection message without exactly one fd; ignoring");
            continue;
        };
        let ctx = ctx.clone();
        tokio::task::spawn_local(async move {
            match serve(ctx, fd, password, client).await {
                Ok(()) => tracing::info!("RDP connection ended"),
                Err(e) => tracing::warn!("RDP connection failed: {e:#}"),
            }
        });
    }
}

// ironrdp-server's connection future is !Send (Rc inside), so connections run as local
// tasks on one thread. Encoding still fans out through rayon.
#[tokio::main(flavor = "current_thread")]
async fn main() -> anyhow::Result<()> {
    tokio::task::LocalSet::new().run_until(run()).await
}

async fn run() -> anyhow::Result<()> {
    tracing_subscriber::fmt()
        // Plain text in the journal, so log lines can be grepped.
        .with_ansi(std::io::IsTerminal::is_terminal(&std::io::stdout()))
        .with_env_filter(
            tracing_subscriber::EnvFilter::try_from_default_env().unwrap_or_else(|_| "info".into()),
        )
        .init();
    let args = Args::parse();
    rustls::crypto::aws_lc_rs::default_provider()
        .install_default()
        .map_err(|_| anyhow::anyhow!("a rustls crypto provider was already installed"))?;
    let user = std::env::var("USER").context("USER is not set")?;
    let (fatal_tx, mut fatal_rx) = unbounded_channel();
    FATAL.set(fatal_tx).expect("set once");

    // SAFETY: getuid cannot fail.
    let uid = unsafe { libc::getuid() };
    let kind = session::detect(uid);
    tracing::info!(?kind, "session");
    let seat = match kind {
        session::Kind::Virtual => None,
        session::Kind::Seat { session } if args.takeover => Some(session),
        session::Kind::Seat { .. } | session::Kind::Other => {
            tracing::info!("not a session plsrdp serves; nothing to do");
            return Ok(());
        }
    };
    let capture = match seat {
        None => Some(capture::start(capture::Source::FirstOutput).context("starting capture")?),
        Some(_) => None,
    };
    let size_hint = Arc::new(std::sync::Mutex::new(capture.as_ref().map(|c| c.hint.clone())));
    let output_scale = output::OutputScale::default();
    let hint = size_hint.clone();
    let resizer = output::start(
        move |w, h| {
            if let Some(tx) = hint.lock().unwrap().as_ref() {
                let _ = tx.send((w, h));
            }
        },
        output_scale.clone(),
        seat.as_ref().map(|_| capture::VIRTUAL_OUTPUT_NAME),
    )
    .inspect_err(|e| tracing::warn!("resizing will not be possible: {e:#}"))
    .ok();
    let ctx = Rc::new(Ctx {
        user,
        capture: RefCell::new(capture),
        seat: seat.clone(),
        size_hint,
        resizer,
        clipboard: if args.clipboard {
            clipboard::start()
                .inspect_err(|e| tracing::warn!("clipboard sync will not be possible: {e:#}"))
                .ok()
        } else {
            tracing::info!("clipboard sync is disabled");
            None
        },
        audio: if args.audio {
            audio::start()
                .inspect_err(|e| tracing::warn!("audio will not be possible: {e:#}"))
                .ok()
        } else {
            tracing::info!("audio is disabled");
            None
        },
        h264_bitrate: if args.h264 {
            Some(args.h264_bitrate_kbps * 1000)
        } else {
            tracing::info!("H.264 is disabled");
            None
        },
        h264_encoder: match args.h264_encoder.as_str() {
            "software" => gfx::EncoderChoice::Software,
            "vaapi" => gfx::EncoderChoice::Vaapi(args.vaapi_device.clone()),
            _ => gfx::EncoderChoice::Auto(args.vaapi_device.clone()),
        },
        input: input::start(output_scale).context("starting input")?,
        tls: placeholder_tls()?,
        current: RefCell::new(None),
        next_id: Cell::new(0),
        idle: Notify::new(),
        unattended_since: Cell::new(Some(tokio::time::Instant::now())),
    });
    let idle_logout = args
        .idle_logout_minutes
        .map(|m| Duration::from_secs(u64::from(m) * 60));

    let mut term = signal(SignalKind::terminate())?;
    let mut int = signal(SignalKind::interrupt())?;
    tokio::select! {
        r = register_forever(&ctx, &args.registry) => r,
        () = async {
            match &seat {
                Some(session) => watch_seat(&ctx, session).await,
                None => std::future::pending().await,
            }
        } => Ok(()),
        () = async {
            match idle_logout {
                Some(after) => idle_logout_forever(&ctx, after).await,
                None => std::future::pending().await,
            }
        } => Ok(()),
        _ = term.recv() => {
            // Logout: systemd stops us with the graphical session.
            let why = why_stopped().await;
            tracing::info!(?why, "stopping");
            kick_current(&ctx, why).await;
            Ok(())
        }
        _ = int.recv() => {
            kick_current(&ctx, Goodbye::Stopped).await;
            Ok(())
        }
        Some(_) = fatal_rx.recv() => {
            kick_current(&ctx, Goodbye::DisplayGone).await;
            std::process::exit(1);
        }
    }
}

/// A seat session back on the monitors (the user logged in at plsrdp-guard): end the
/// connection and remove the virtual output. Returns when the session is gone.
async fn watch_seat(ctx: &Ctx, session: &str) {
    let mut was = session::active(session);
    loop {
        tokio::time::sleep(Duration::from_millis(250)).await;
        let now = session::active(session);
        match now {
            None => {
                tracing::info!("the session has ended");
                return std::future::pending().await; // systemd stops us with it
            }
            Some(true) if was != Some(true) => {
                tracing::info!("the session is on the machine's monitors now");
                kick_current(ctx, Goodbye::TakenAtMachine).await;
                ctx.drop_capture();
            }
            Some(true) if ctx.capture.borrow().is_some() && ctx.current.borrow().is_none() => {
                ctx.drop_capture();
            }
            _ => {}
        }
        was = now;
    }
}

/// Whether a session unattended since `since` should be logged out now.
fn idle_expired(since: Option<tokio::time::Instant>, now: tokio::time::Instant, after: Duration) -> bool {
    since.is_some_and(|t| now.saturating_duration_since(t) >= after)
}

/// `services.plsrdp.idleLogoutMinutes`: log out a session nobody has been connected to
/// for that long. Plasma logs out as if the user chose to (and the agent is stopped with it).
async fn idle_logout_forever(ctx: &Ctx, after: Duration) {
    const CHECK: Duration = Duration::from_secs(10);
    tracing::info!(minutes = after.as_secs() / 60, "idle logout is on");
    loop {
        tokio::time::sleep(CHECK).await;
        if !idle_expired(ctx.unattended_since.get(), tokio::time::Instant::now(), after) {
            continue;
        }
        tracing::info!(
            minutes = after.as_secs() / 60,
            "no client for too long; logging the session out"
        );
        let r = tokio::process::Command::new("busctl")
            .args([
                "--user",
                "call",
                "org.kde.Shutdown",
                "/Shutdown",
                "org.kde.Shutdown",
                "logout",
            ])
            .kill_on_drop(true)
            .status()
            .await;
        match r {
            Ok(s) if s.success() => {}
            Ok(s) => tracing::warn!("asking Plasma to log out failed: {s}"),
            Err(e) => tracing::warn!("asking Plasma to log out failed: {e}"),
        }
        // If the logout does not happen, try again after another full period.
        ctx.unattended_since.set(Some(tokio::time::Instant::now()));
    }
}

async fn register_forever(ctx: &Rc<Ctx>, registry: &Path) -> anyhow::Result<()> {
    // plsrdpd may restart; keep re-registering.
    const MIN_BACKOFF: Duration = Duration::from_millis(500);
    let mut backoff = MIN_BACKOFF;
    loop {
        let started = tokio::time::Instant::now();
        if let Err(e) = registered(ctx, registry).await {
            tracing::warn!("registry: {e:#}");
        }
        if started.elapsed() > Duration::from_secs(30) {
            backoff = MIN_BACKOFF; // it was up for a while; this is a fresh failure
        }
        tokio::time::sleep(backoff).await;
        backoff = (backoff * 2).min(Duration::from_secs(5));
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn creds(user: &str, pw: &str) -> Credentials {
        Credentials {
            username: user.into(),
            password: pw.into(),
            domain: None,
        }
    }

    #[test]
    fn idle_expiry() {
        let now = tokio::time::Instant::now();
        let min = Duration::from_secs(60);
        assert!(!idle_expired(None, now + min * 10, min), "a client is connected");
        assert!(!idle_expired(Some(now), now + min / 2, min));
        assert!(idle_expired(Some(now), now + min, min));
        assert!(!idle_expired(Some(now + min), now, min), "clock before the start");
    }

    #[test]
    fn stop_classification() {
        let logout = "456 graphical-session.target stop waiting\n460 plsrdp-agent.service stop running\n";
        assert!(matches!(classify_stop(logout), Goodbye::Logoff));
        let stop = "470 plsrdp-agent.service stop running\n";
        assert!(matches!(classify_stop(stop), Goodbye::Stopped));
        let restart = "372 plsrdp-agent.service restart running\n";
        assert!(matches!(classify_stop(restart), Goodbye::Stopped));
        assert!(matches!(classify_stop(""), Goodbye::Logoff));
    }

    #[tokio::test]
    async fn validator_needs_user_and_token() {
        let v = TokenValidator {
            user: "alice".into(),
            token: Secret("tok123".into()),
            cookie: scale::PasswordCookie::default(),
        };
        let ok = |d| matches!(d, CredentialDecision::Accept);
        assert!(ok(v.validate(&creds("alice", "tok123")).await.unwrap()));
        assert!(!ok(v.validate(&creds("bob", "tok123")).await.unwrap()));
        assert!(!ok(v.validate(&creds("alice", "tok12")).await.unwrap()));
        assert!(!ok(v.validate(&creds("alice", "")).await.unwrap()));
    }

    #[tokio::test]
    async fn validator_takes_the_token_echoed_as_a_cookie() {
        let utf16z = |s: &str| {
            s.encode_utf16()
                .chain([0])
                .flat_map(u16::to_le_bytes)
                .collect::<Vec<u8>>()
        };
        let v = TokenValidator {
            user: "alice".into(),
            token: Secret("tok123".into()),
            cookie: scale::PasswordCookie::default(),
        };
        let ok = |d| matches!(d, CredentialDecision::Accept);
        let set = |b: Vec<u8>| *v.cookie.lock().unwrap() = Some(zeroize::Zeroizing::new(b));
        set(utf16z("tok123"));
        assert!(ok(v.validate(&creds("alice", "")).await.unwrap()));
        assert!(!ok(v.validate(&creds("bob", "")).await.unwrap()));
        // A typed password still has to be the token, whatever the cookie says.
        assert!(!ok(v.validate(&creds("alice", "wrong")).await.unwrap()));
        set(utf16z("tok12"));
        assert!(!ok(v.validate(&creds("alice", "")).await.unwrap()));
        set(b"tok123".to_vec());
        assert!(!ok(v.validate(&creds("alice", "")).await.unwrap()));
    }
}
