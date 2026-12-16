//! plsrdp-agent: runs as the user inside a plsrdp session. Captures the KWin virtual
//! output, injects input, and serves RDP (ironrdp-server) on connections that plsrdpd
//! hands over after redeeming a one-time token.

use std::{
    cell::{Cell, RefCell},
    io::Write,
    os::{fd::OwnedFd, unix::fs::MetadataExt},
    path::{Path, PathBuf},
    rc::Rc,
    sync::{Arc, OnceLock},
    time::Duration,
};

use anyhow::{Context, bail};
use clap::Parser;
use ironrdp_server::{
    CredentialDecision, CredentialValidationError, CredentialValidator, Credentials, RdpServer, ServerEvent,
    TransportTls,
    tokio_rustls::{TlsAcceptor, rustls},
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

mod audio;
mod capture;
mod clipboard;
mod display;
mod gfx;
mod input;
mod output;
mod scale;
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
}

/// Accepts exactly the session user with the password plsrdpd handed over with this
/// connection: the one-time token (web clients) or the separate password from a native
/// client's redirection. plsrdpd already redeemed the token; this is defence in depth, and
/// for native clients the only check of the secret that never crossed the wire unencrypted.
struct TokenValidator {
    user: String,
    token: Secret,
}

#[async_trait::async_trait]
impl CredentialValidator for TokenValidator {
    async fn validate(&self, c: &Credentials) -> Result<CredentialDecision, CredentialValidationError> {
        let user_ok = c.username == self.user;
        let token_ok = bool::from(c.password.as_bytes().ct_eq(self.token.0.as_bytes()));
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
}

impl Goodbye {
    fn code(self) -> ironrdp_pdu::rdp::server_error_info::ProtocolIndependentCode {
        use ironrdp_pdu::rdp::server_error_info::ProtocolIndependentCode as C;
        match self {
            Goodbye::Replaced => C::DisconnectedByOtherconnection,
            Goodbye::Logoff => C::LogoffByUser,
            Goodbye::Stopped => C::RpcInitiatedDisconnect,
            Goodbye::DisplayGone => C::ServerDwmCrash,
        }
    }
}

/// The connection being served.
struct Current {
    id: u64,
    events: UnboundedSender<ServerEvent>,
    /// Set when we end it ourselves; the client is then told why.
    kicked: Rc<Cell<Option<Goodbye>>>,
}

impl Current {
    fn kick(&self, why: Goodbye) {
        self.kicked.set(Some(why));
        let _ = self.events.send(ServerEvent::Quit(format!("{why:?}")));
    }
}

struct Ctx {
    user: String,
    frames: capture::FrameRx,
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

/// MCS channel IDs ironrdp-acceptor 0.10 always assigns (its private `IO_CHANNEL_ID` and
/// `USER_CHANNEL_ID`); the share ID is always 0. vm-logout and vm-reconnect check that the
/// client accepts what we send.
const IO_CHANNEL_ID: u16 = 1003;
const USER_CHANNEL_ID: u16 = 1002;

/// The server side of a graceful disconnect (MS-RDPBCGR 1.3.1.4.2): Set Error Info with the
/// reason, then an MCS Disconnect Provider Ultimatum.
fn goodbye_bytes(why: Goodbye) -> anyhow::Result<Vec<u8>> {
    use ironrdp_pdu::{
        mcs::{DisconnectProviderUltimatum, DisconnectReason, SendDataIndication},
        rdp::{
            client_info::CompressionType,
            headers::{
                CompressionFlags, ShareControlHeader, ShareControlPdu, ShareDataHeader, ShareDataPdu,
                StreamPriority,
            },
            server_error_info::{ErrorInfo, ServerSetErrorInfoPdu},
        },
        x224::X224,
    };
    let info = ShareControlHeader {
        share_id: 0,
        pdu_source: IO_CHANNEL_ID,
        share_control_pdu: ShareControlPdu::Data(ShareDataHeader {
            share_data_pdu: ShareDataPdu::ServerSetErrorInfo(ServerSetErrorInfoPdu(
                ErrorInfo::ProtocolIndependentCode(why.code()),
            )),
            stream_priority: StreamPriority::Undefined,
            compression_flags: CompressionFlags::empty(),
            compression_type: CompressionType::K8,
        }),
    };
    let mut out = ironrdp_pdu::encode_vec(&X224(SendDataIndication {
        initiator_id: USER_CHANNEL_ID,
        channel_id: IO_CHANNEL_ID,
        user_data: ironrdp_pdu::encode_vec(&info)?.into(),
    }))?;
    out.extend(ironrdp_pdu::encode_vec(&X224(
        DisconnectProviderUltimatum::from_reason(DisconnectReason::ProviderInitiated),
    ))?);
    Ok(out)
}

/// ironrdp-server just drops the stream on `ServerEvent::Quit`. Tell the client why, so it
/// reports a disconnect rather than an I/O error.
fn say_goodbye(wire: OwnedFd, why: Goodbye) {
    match goodbye_bytes(why) {
        // A few bytes into an idle socket; if even that does not fit, the client is gone.
        Ok(bytes) => {
            let _ = std::os::unix::net::UnixStream::from(wire).write_all(&bytes);
        }
        Err(e) => tracing::warn!("encoding the disconnect PDUs: {e:#}"),
    }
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

/// ironrdp-server shuts the stream down when a connection ends, which would also stop us
/// writing the goodbye through our duplicate fd. Here shutdown only flushes; the socket
/// closes once every handle to it is dropped.
struct KeepOpen<S>(S);

impl<S: tokio::io::AsyncRead + Unpin> tokio::io::AsyncRead for KeepOpen<S> {
    fn poll_read(
        mut self: std::pin::Pin<&mut Self>,
        cx: &mut std::task::Context<'_>,
        buf: &mut tokio::io::ReadBuf<'_>,
    ) -> std::task::Poll<std::io::Result<()>> {
        std::pin::Pin::new(&mut self.0).poll_read(cx, buf)
    }
}

impl<S: tokio::io::AsyncWrite + Unpin> tokio::io::AsyncWrite for KeepOpen<S> {
    fn poll_write(
        mut self: std::pin::Pin<&mut Self>,
        cx: &mut std::task::Context<'_>,
        buf: &[u8],
    ) -> std::task::Poll<std::io::Result<usize>> {
        std::pin::Pin::new(&mut self.0).poll_write(cx, buf)
    }
    fn poll_flush(
        mut self: std::pin::Pin<&mut Self>,
        cx: &mut std::task::Context<'_>,
    ) -> std::task::Poll<std::io::Result<()>> {
        std::pin::Pin::new(&mut self.0).poll_flush(cx)
    }
    fn poll_shutdown(
        mut self: std::pin::Pin<&mut Self>,
        cx: &mut std::task::Context<'_>,
    ) -> std::task::Poll<std::io::Result<()>> {
        std::pin::Pin::new(&mut self.0).poll_flush(cx)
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
    // Our own handle on the socket, to say goodbye after ironrdp-server let go of it.
    let wire = fd.try_clone().context("dup connection fd")?;
    let std = std::os::unix::net::UnixStream::from(fd);
    std.set_nonblocking(true)?;
    let stream = UnixStream::from_std(std)?;
    let h264 = gfx::Active::default();
    let client_scale = scale::ClientScale::default();
    let id = ctx.next_id.get();
    ctx.next_id.set(id + 1);
    let mut server =
        RdpServer::builder()
            .with_addr(([127, 0, 0, 1], 3389))
            .with_tls(ctx.tls.clone())
            .with_input_handler(input::Forwarder::new(ctx.input.clone()))
            .with_display_handler(display::Display::new(
                ctx.frames.clone(),
                ctx.resizer.clone(),
                h264.clone(),
                client_scale.clone(),
            ))
            // A (re)connecting client gets the session resized to its window.
            .with_honor_client_desktop_size(true)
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
                    ctx.frames.clone(),
                    bitrate,
                    ctx.h264_encoder.clone(),
                    h264.clone(),
                )) as Box<dyn ironrdp_server::GfxServerFactory>
            }))
            .with_credential_validator(Some(Arc::new(TokenValidator {
                user: ctx.user.clone(),
                token,
            })))
            .build();
    // One viewer at a time: the newest connection wins.
    let kicked = Rc::new(Cell::new(None));
    let me = Current {
        id,
        events: server.event_sender().clone(),
        kicked: kicked.clone(),
    };
    ctx.unattended_since.set(None);
    if let Some(old) = ctx.current.replace(Some(me)) {
        tracing::info!("a new connection replaces the current one");
        old.kick(Goodbye::Replaced);
    }
    tracing::info!(%client, "RDP connection from plsrdpd");
    let r = server
        .run_connection_with(
            KeepOpen(scale::Sniff::new(stream, client_scale)),
            TransportTls::AlreadyDone,
        )
        .await;
    drop(server);
    match kicked.get() {
        Some(why) => say_goodbye(wire, why),
        None => drop(wire),
    }
    if ctx.current.borrow().as_ref().is_some_and(|c| c.id == id) {
        ctx.current.replace(None);
        ctx.unattended_since.set(Some(tokio::time::Instant::now()));
    }
    ctx.idle.notify_waiters();
    r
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

    let (frames, size_hint) = capture::start().context("starting capture")?;
    let output_scale = output::OutputScale::default();
    let resizer = output::start(
        move |w, h| {
            let _ = size_hint.send((w, h));
        },
        output_scale.clone(),
    )
    .inspect_err(|e| tracing::warn!("resizing will not be possible: {e:#}"))
    .ok();
    let ctx = Rc::new(Ctx {
        user,
        frames,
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

    #[test]
    fn goodbye_is_error_info_then_ultimatum() {
        use ironrdp_pdu::{
            mcs::{DisconnectReason, McsMessage},
            rdp::{
                headers::{IoChannelPdu, ShareDataPdu, decode_io_channel},
                server_error_info::{ErrorInfo, ProtocolIndependentCode, ServerSetErrorInfoPdu},
            },
        };
        use std::io::Read;
        let (a, mut b) = std::os::unix::net::UnixStream::pair().unwrap();
        say_goodbye(OwnedFd::from(a), Goodbye::Logoff);
        let mut bytes = Vec::new();
        b.read_to_end(&mut bytes).unwrap(); // EOF: say_goodbye closed its end

        // Two TPKT frames; the length is in bytes 2..4.
        let first = usize::from(u16::from_be_bytes([bytes[2], bytes[3]]));
        let (info, ultimatum) = bytes.split_at(first);
        let ctx = ironrdp_pdu::mcs::decode_send_data_indication(info).unwrap();
        assert_eq!(
            (ctx.initiator_id, ctx.channel_id),
            (USER_CHANNEL_ID, IO_CHANNEL_ID)
        );
        match decode_io_channel(ctx).unwrap() {
            IoChannelPdu::Data(d) => assert!(matches!(
                d.pdu,
                ShareDataPdu::ServerSetErrorInfo(ServerSetErrorInfoPdu(ErrorInfo::ProtocolIndependentCode(
                    ProtocolIndependentCode::LogoffByUser
                )))
            )),
            _ => panic!("not a Share Data PDU"),
        }
        let pdu: ironrdp_pdu::x224::X224<McsMessage<'_>> = ironrdp_pdu::decode(ultimatum).unwrap();
        match pdu.0 {
            McsMessage::DisconnectProviderUltimatum(u) => {
                assert_eq!(u.reason, DisconnectReason::ProviderInitiated)
            }
            other => panic!("unexpected {other:?}"),
        }
    }

    #[tokio::test]
    async fn validator_needs_user_and_token() {
        let v = TokenValidator {
            user: "alice".into(),
            token: Secret("tok123".into()),
        };
        let ok = |d| matches!(d, CredentialDecision::Accept);
        assert!(ok(v.validate(&creds("alice", "tok123")).await.unwrap()));
        assert!(!ok(v.validate(&creds("bob", "tok123")).await.unwrap()));
        assert!(!ok(v.validate(&creds("alice", "tok12")).await.unwrap()));
        assert!(!ok(v.validate(&creds("alice", "")).await.unwrap()));
    }
}
