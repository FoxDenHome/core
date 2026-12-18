//! plsrdp-testclient: protocol-level RDP client for the VM tests.
//!
//! `gateway` connects like the IronRDP web client: WSS to plsrdpd's `/rdp`, one
//! RDCleanPath request carrying the X.224 Connection Request and the one-time token, then
//! plain RDP inside the WebSocket (TLS is skipped; the agent runs `TransportTls::AlreadyDone`).
//! `native` connects like a native client (FreeRDP) to plsrdpd's RDP port: TLS, the
//! user's password in the Client Info PDU, then it follows the Server Redirection PDU to
//! its session (IronRDP's connector does not, so this part is done by hand).
//! It collects frames while running scripted input, then writes the last image as PNG
//! plus JSON stats.

use std::{
    collections::{HashSet, VecDeque},
    net::SocketAddr,
    path::PathBuf,
    sync::{Arc, Mutex},
    time::{Duration, Instant},
};

use anyhow::{Context, bail};
use clap::{Parser, Subcommand};
use futures_util::{SinkExt, StreamExt};
use ironrdp_connector::{
    self as connector, BitmapConfig, ClientConnector, ConnectionResult, Credentials, Sequence as _,
    ServerName,
};
use ironrdp_core::WriteBuf;
use ironrdp_graphics::image_processing::PixelFormat;
use ironrdp_pdu::{
    gcc::KeyboardType,
    input::{
        fast_path::{FastPathInputEvent, KeyboardFlags},
        mouse::{MousePdu, PointerFlags},
    },
    rdp::{
        capability_sets::{MajorPlatformType, client_codecs_capabilities},
        client_info::{PerformanceFlags, TimezoneInfo},
    },
};
use ironrdp_rdcleanpath::{DetectionResult, RDCleanPathMessage, RDCleanPathPdu};
use ironrdp_session::{ActiveStage, ActiveStageBuilder, ActiveStageOutput, image::DecodedImage};
use ironrdp_tokio::{FramedWrite, NetworkClient, TokioFramed};
use serde::Serialize;
use tokio::io::DuplexStream;
use tokio_tungstenite::tungstenite::Message;

#[derive(Parser)]
#[command(version, about)]
struct Cli {
    #[command(subcommand)]
    cmd: Cmd,
}

#[derive(Subcommand)]
enum Cmd {
    /// Connect through plsrdpd's WebSocket/RDCleanPath gateway with a token from /login.
    Gateway {
        /// host[:port] of plsrdpd (its certificate is not verified).
        #[arg(long, default_value = "localhost:443")]
        host: String,
        /// One-time token from POST /login. Used as RDCleanPath proxy_auth and as the
        /// RDP password unless --password is given.
        #[arg(long)]
        token: String,
        #[command(flatten)]
        session: SessionArgs,
    },
    /// Connect like a native RDP client to plsrdpd's RDP port: log in with --password,
    /// follow the redirection to the session.
    Native {
        /// host[:port] of plsrdpd's RDP listener (its certificate is not verified).
        #[arg(long, default_value = "localhost:3389")]
        host: String,
        /// Skip the login: connect with this routing token (a token from /login, or one a
        /// redirection carried). Also the RDP password unless --password is given.
        #[arg(long)]
        routing_token: Option<String>,
        /// Only log in: print the redirection (routing token, user name, password) as JSON
        /// and stop without connecting to the session.
        #[arg(long, conflicts_with = "routing_token")]
        redirect_only: bool,
        #[command(flatten)]
        session: SessionArgs,
    },
}

#[derive(clap::Args)]
struct SessionArgs {
    #[arg(long)]
    username: String,
    /// RDP password; defaults to the token.
    #[arg(long)]
    password: Option<String>,
    #[arg(long, default_value_t = 1280)]
    width: u16,
    #[arg(long, default_value_t = 800)]
    height: u16,
    /// Desktop scale factor (percent) to send, like the web client on a HiDPI screen; 0
    /// sends none.
    #[arg(long, default_value_t = 0)]
    scale: u32,
    /// How long to collect frames.
    #[arg(long, default_value_t = 10)]
    seconds: u64,
    /// Fail unless at least this many graphics updates arrive.
    #[arg(long, default_value_t = 1)]
    min_updates: usize,
    /// Input script, steps separated by ';': `wait MS`, `key MOD+KEY`, `type TEXT`,
    /// `move X Y`, `click left|right|middle`, `scroll NOTCHES` (positive is up),
    /// `resize W H [SCALE]` (display control request, like resizing the browser window;
    /// SCALE in percent),
    /// `clip-set TEXT` (copy TEXT on the client), `clip-get` (paste the server's text into
    /// stats.clipboard_received).
    #[arg(long, default_value = "")]
    actions: String,
    /// Accept audio (RDPSND, 16-bit PCM like the web client) and report on it.
    #[arg(long)]
    audio: bool,
    /// Directory for last.png and stats.json.
    #[arg(long, default_value = ".")]
    out: PathBuf,
}

#[derive(Serialize)]
struct Stats {
    graphics_updates: usize,
    pdus: usize,
    width: u16,
    height: u16,
    seconds: f64,
    distinct_colors_sampled: usize,
    uniform: bool,
    input_steps: usize,
    input_steps_done: usize,
    /// Deactivation-reactivation sequences run (the server changed the desktop size).
    reactivations: usize,
    /// How the session ended: "timeout" (we stopped after --seconds) or the server's reason.
    ended: String,
    /// Whether the server opened the clipboard channel.
    clipboard_channel: bool,
    /// Text from the last `clip-get`.
    clipboard_received: Option<String>,
    /// Format IDs the server announced on its last copy.
    clipboard_server_formats: Vec<u32>,
    /// Copy announcements (format lists) the server sent.
    clipboard_announcements: usize,
    /// Times the server fetched our `clip-set` text.
    clipboard_requests_served: usize,
    /// Sample rate of the waves received (0: none).
    audio_rate: u32,
    audio_channels: u16,
    /// Waves (audio blocks) received, and their PCM bytes.
    audio_waves: usize,
    audio_bytes: usize,
    /// Largest absolute sample value received: 0 is silence.
    audio_peak: u16,
    /// Whether we got here by following a Server Redirection PDU (`native`).
    redirected: bool,
}

// ---------------------------------------------------------------- audio

/// What the RDPSND backend saw; ironrdp calls it while processing PDUs.
#[derive(Default, Debug)]
struct AudioShared {
    rate: u32,
    channels: u16,
    waves: usize,
    bytes: usize,
    peak: u16,
}

/// The formats the IronRDP web client advertises (crates/ironrdp-web/src/audio.rs).
fn web_client_audio_formats() -> Vec<ironrdp_rdpsnd::pdu::AudioFormat> {
    use ironrdp_rdpsnd::pdu::{AudioFormat, WaveFormat};
    [48_000, 44_100, 22_050]
        .into_iter()
        .map(|rate| AudioFormat {
            format: WaveFormat::PCM,
            n_channels: 2,
            n_samples_per_sec: rate,
            n_avg_bytes_per_sec: rate * 4,
            n_block_align: 4,
            bits_per_sample: 16,
            data: None,
        })
        .collect()
}

#[derive(Debug)]
struct AudioBackend {
    formats: Vec<ironrdp_rdpsnd::pdu::AudioFormat>,
    shared: Arc<Mutex<AudioShared>>,
}

impl ironrdp_rdpsnd::client::RdpsndClientHandler for AudioBackend {
    fn get_formats(&self) -> &[ironrdp_rdpsnd::pdu::AudioFormat] {
        &self.formats
    }

    fn wave(&mut self, f: &ironrdp_rdpsnd::pdu::AudioFormat, _ts: u32, data: std::borrow::Cow<'_, [u8]>) {
        let mut s = self.shared.lock().unwrap();
        s.rate = f.n_samples_per_sec;
        s.channels = f.n_channels;
        s.waves += 1;
        s.bytes += data.len();
        let (samples, _) = data.as_chunks::<2>();
        let peak = samples
            .iter()
            .map(|b| i16::from_le_bytes(*b).unsigned_abs())
            .max()
            .unwrap_or(0);
        s.peak = s.peak.max(peak);
    }

    fn set_volume(&mut self, _: ironrdp_rdpsnd::pdu::VolumePdu) {}

    fn set_pitch(&mut self, _: ironrdp_rdpsnd::pdu::PitchPdu) {}

    fn close(&mut self) {}
}

// ---------------------------------------------------------------- clipboard

/// State shared with the CLIPRDR backend, which ironrdp calls while processing PDUs.
#[derive(Default, Debug)]
struct ClipShared {
    ready: bool,
    local: Option<String>,
    received: Option<String>,
    server_formats: Vec<u32>,
    announcements: usize,
    pending_requests: usize,
    served: usize,
    /// The server's Monitor Ready: we owe it our (initial) format list.
    want_format_list: bool,
}

#[derive(Debug)]
struct ClipBackend(Arc<Mutex<ClipShared>>);

impl ironrdp_core::AsAny for ClipBackend {
    fn as_any(&self) -> &dyn std::any::Any {
        self
    }
    fn as_any_mut(&mut self) -> &mut dyn std::any::Any {
        self
    }
}

fn decode_unicode_text(data: &[u8]) -> String {
    let (units, _) = data.as_chunks::<2>();
    let units: Vec<u16> = units
        .iter()
        .map(|c| u16::from_le_bytes(*c))
        .take_while(|&u| u != 0)
        .collect();
    String::from_utf16_lossy(&units)
}

impl ironrdp_cliprdr::backend::CliprdrBackend for ClipBackend {
    fn temporary_directory(&self) -> &str {
        "/nonexistent"
    }
    fn client_capabilities(&self) -> ironrdp_cliprdr::pdu::ClipboardGeneralCapabilityFlags {
        ironrdp_cliprdr::pdu::ClipboardGeneralCapabilityFlags::USE_LONG_FORMAT_NAMES
    }
    fn on_ready(&mut self) {
        self.0.lock().unwrap().ready = true;
    }
    fn on_request_format_list(&mut self) {
        self.0.lock().unwrap().want_format_list = true;
    }
    fn on_process_negotiated_capabilities(
        &mut self,
        _: ironrdp_cliprdr::pdu::ClipboardGeneralCapabilityFlags,
    ) {
    }
    fn on_remote_copy(&mut self, formats: &[ironrdp_cliprdr::pdu::ClipboardFormat]) {
        let mut s = self.0.lock().unwrap();
        s.server_formats = formats.iter().map(|f| f.id().value()).collect();
        s.announcements += 1;
    }
    fn on_format_data_request(&mut self, _: ironrdp_cliprdr::pdu::FormatDataRequest) {
        self.0.lock().unwrap().pending_requests += 1;
    }
    fn on_format_data_response(&mut self, r: ironrdp_cliprdr::pdu::FormatDataResponse<'_>) {
        let text = if r.is_error() {
            "<error>".to_string()
        } else {
            decode_unicode_text(r.data())
        };
        self.0.lock().unwrap().received = Some(text);
    }
    fn on_file_contents_request(&mut self, _: ironrdp_cliprdr::pdu::FileContentsRequest) {}
    fn on_file_contents_response(&mut self, _: ironrdp_cliprdr::pdu::FileContentsResponse<'_>) {}
    fn on_lock(&mut self, _: ironrdp_cliprdr::pdu::LockDataId) {}
    fn on_unlock(&mut self, _: ironrdp_cliprdr::pdu::LockDataId) {}
}

type Cliprdr = ironrdp_cliprdr::CliprdrClient;

/// Encode and send what the clipboard channel produced.
async fn send_clip(
    framed: &mut TokioFramed<DuplexStream>,
    stage: &ActiveStage,
    msgs: ironrdp_cliprdr::CliprdrSvcMessages<ironrdp_cliprdr::Client>,
) -> anyhow::Result<()> {
    let frame = stage.process_svc_processor_messages(msgs)?;
    framed.write_all(&frame).await.context("writing clipboard PDU")?;
    Ok(())
}

/// Answer the server's clipboard requests: our format list, our text.
async fn serve_clip(
    framed: &mut TokioFramed<DuplexStream>,
    stage: &mut ActiveStage,
    shared: &Mutex<ClipShared>,
) -> anyhow::Result<()> {
    let initial = {
        let mut s = shared.lock().unwrap();
        std::mem::take(&mut s.want_format_list).then(|| s.local.is_some())
    };
    if let Some(has_text) = initial
        && let Some(c) = stage.get_svc_processor_mut::<Cliprdr>()
    {
        let formats: &[_] = if has_text {
            &[ironrdp_cliprdr::pdu::ClipboardFormat::new(
                ironrdp_cliprdr::pdu::ClipboardFormatId::CF_UNICODETEXT,
            )]
        } else {
            &[]
        };
        let msgs = c.initiate_copy(formats)?;
        send_clip(framed, stage, msgs).await?;
    }
    loop {
        let text = {
            let mut s = shared.lock().unwrap();
            if s.pending_requests == 0 {
                return Ok(());
            }
            s.pending_requests -= 1;
            s.served += 1;
            s.local.clone()
        };
        let resp = match text {
            Some(t) => ironrdp_cliprdr::pdu::FormatDataResponse::new_unicode_string(&t),
            None => ironrdp_cliprdr::pdu::FormatDataResponse::new_error(),
        };
        let Some(c) = stage.get_svc_processor::<Cliprdr>() else {
            return Ok(());
        };
        let msgs = c.submit_format_data(resp)?;
        send_clip(framed, stage, msgs).await?;
    }
}

/// Kerberos would need this; we never do CredSSP.
struct NoNetwork;

impl NetworkClient for NoNetwork {
    async fn send(
        &mut self,
        _: &ironrdp_connector::sspi::generator::NetworkRequest,
    ) -> connector::ConnectorResult<Vec<u8>> {
        Err(connector::general_err!("network access is not supported"))
    }
}

fn config(
    a: &SessionArgs,
    password: String,
    routing_token: Option<&str>,
) -> anyhow::Result<connector::Config> {
    Ok(connector::Config {
        credentials: Credentials::UsernamePassword {
            username: a.username.clone(),
            password,
        },
        domain: None,
        // PROTOCOL_SSL without CredSSP: what the web client negotiates (enableCredssp(false)).
        enable_tls: true,
        enable_credssp: false,
        keyboard_type: KeyboardType::IBM_ENHANCED,
        keyboard_subtype: 0,
        keyboard_layout: 0,
        keyboard_functional_keys_count: 12,
        ime_file_name: String::new(),
        dig_product_id: String::new(),
        desktop_size: connector::DesktopSize {
            width: a.width,
            height: a.height,
        },
        // Like the web client: RemoteFX only.
        bitmap: Some(BitmapConfig {
            lossy_compression: true,
            color_depth: 32,
            codecs: client_codecs_capabilities(&[]).map_err(anyhow::Error::msg)?,
            drawing_orders: false,
        }),
        client_build: 0,
        client_name: "plsrdp-testclient".to_owned(),
        client_dir: String::new(),
        platform: MajorPlatformType::UNIX,
        enable_server_pointer: false,
        request_data: routing_token.map(|t| ironrdp_pdu::nego::NegoRequestData::routing_token(t.to_string())),
        autologon: false,
        // Deprecated, but the struct has no Default; audio_playback_mode decides.
        #[expect(deprecated, reason = "Config has no Default, so every field must be named")]
        enable_audio_playback: a.audio,
        audio_playback_mode: Some(if a.audio {
            connector::AudioPlaybackMode::Client
        } else {
            connector::AudioPlaybackMode::Disabled
        }),
        enable_audio_capture: false,
        compression_type: None,
        pointer_software_rendering: true,
        multitransport_flags: None,
        performance_flags: PerformanceFlags::default(),
        desktop_scale_factor: a.scale,
        hardware_id: None,
        license_cache: None,
        timezone_info: TimezoneInfo::default(),
        dynamic_time_zone: None,
        // rdpsnd only, no ironrdp-rdpaudio channels.
        redirect_multiple_audio_devices: false,
        alternate_shell: String::new(),
        work_dir: String::new(),
        monitor_layout: None,
        desktop_physical_size: None,
        desktop_orientation: None,
        device_scale_factor: None,
        monitor_extended_layout: None,
        relative_mouse_input: false,
        enable_standard_rdp_security: false,
        connection_type: ironrdp_pdu::gcc::ConnectionType::Lan,
        remote_application_mode: false,
        rail_support_level: ironrdp_pdu::rdp::capability_sets::RailSupportLevel::empty(),
        support_dyn_vc_gfx_protocol: false,
        rdp_version: ironrdp_pdu::gcc::RdpVersion::V5_PLUS,
    })
}

// ---------------------------------------------------------------- input script

/// One scheduled batch of input events.
#[derive(Debug, PartialEq)]
struct Step {
    delay: Duration,
    events: Vec<Ev>,
    special: Option<Special>,
}

#[derive(Debug, Clone, PartialEq)]
enum Special {
    Resize(u32, u32, Option<u32>),
    ClipSet(String),
    ClipGet,
}

#[derive(Debug, Clone, Copy, PartialEq)]
enum Ev {
    Key { code: u8, extended: bool, down: bool },
    Move { x: u16, y: u16 },
    Button { flag: PointerFlags, down: bool },
    Wheel { units: i16 },
}

const SHIFT: (u8, bool) = (0x2a, false);
/// Pause between typed characters, so the receiving app sees ordinary typing speed.
const TYPE_DELAY: Duration = Duration::from_millis(30);

/// US layout: character to (scan code, needs shift).
fn char_key(c: char) -> Option<(u8, bool)> {
    const ROW_Q: &str = "qwertyuiop";
    const ROW_A: &str = "asdfghjkl";
    const ROW_Z: &str = "zxcvbnm";
    const SHIFTED: &str = "!@#$%^&*()_+{}:\"~|<>?";
    const PLAIN: &str = "1234567890-=[];'`\\,./";
    let lower = c.to_ascii_lowercase();
    let shift = c.is_ascii_uppercase();
    for (row, base) in [(ROW_Q, 0x10u8), (ROW_A, 0x1e), (ROW_Z, 0x2c)] {
        if let Some(i) = row.find(lower) {
            return Some((base + i as u8, shift));
        }
    }
    let plain_code = |p: char| -> Option<u8> {
        Some(match p {
            '1'..='9' => 0x02 + (p as u8 - b'1'),
            '0' => 0x0b,
            '-' => 0x0c,
            '=' => 0x0d,
            '[' => 0x1a,
            ']' => 0x1b,
            ';' => 0x27,
            '\'' => 0x28,
            '`' => 0x29,
            '\\' => 0x2b,
            ',' => 0x33,
            '.' => 0x34,
            '/' => 0x35,
            _ => return None,
        })
    };
    match c {
        ' ' => Some((0x39, false)),
        '\n' => Some((0x1c, false)),
        _ => {
            if let Some(i) = SHIFTED.find(c) {
                return plain_code(PLAIN.chars().nth(i)?).map(|k| (k, true));
            }
            plain_code(c).map(|k| (k, false))
        }
    }
}

fn named_key(name: &str) -> Option<(u8, bool)> {
    let n = name.to_ascii_lowercase();
    Some(match n.as_str() {
        "alt" => (0x38, false),
        "ctrl" | "control" => (0x1d, false),
        "shift" => SHIFT,
        "meta" | "super" => (0x5b, true),
        "enter" | "return" => (0x1c, false),
        "space" => (0x39, false),
        "tab" => (0x0f, false),
        "esc" | "escape" => (0x01, false),
        "backspace" => (0x0e, false),
        "up" => (0x48, true),
        "down" => (0x50, true),
        "left" => (0x4b, true),
        "right" => (0x4d, true),
        "delete" => (0x53, true),
        "home" => (0x47, true),
        "end" => (0x4f, true),
        "pageup" => (0x49, true),
        "pagedown" => (0x51, true),
        _ if n.len() > 1 && n.starts_with('f') => {
            let f: u8 = n[1..].parse().ok()?;
            match f {
                1..=10 => (0x3a + f, false),
                11 => (0x57, false),
                12 => (0x58, false),
                _ => return None,
            }
        }
        _ => {
            let mut cs = n.chars();
            let (c, None) = (cs.next()?, cs.next()) else {
                return None;
            };
            let (code, false) = char_key(c)? else {
                return None;
            };
            (code, false)
        }
    })
}

fn key(code: (u8, bool), down: bool) -> Ev {
    Ev::Key {
        code: code.0,
        extended: code.1,
        down,
    }
}

fn parse_actions(s: &str) -> anyhow::Result<Vec<Step>> {
    let mut steps = Vec::new();
    let mut pending = Duration::ZERO;
    for raw in s.split(';') {
        let raw = raw.trim_start();
        if raw.trim().is_empty() {
            continue;
        }
        let (verb, arg) = raw.split_once(' ').unwrap_or((raw.trim(), ""));
        let mut push = |events: Vec<Ev>, pending: &mut Duration| {
            steps.push(Step {
                delay: std::mem::take(pending),
                events,
                special: None,
            })
        };
        match verb {
            "wait" => pending += Duration::from_millis(arg.trim().parse().context("wait MS")?),
            "key" => {
                let keys = arg
                    .trim()
                    .split('+')
                    .map(|k| named_key(k).with_context(|| format!("unknown key {k:?}")))
                    .collect::<anyhow::Result<Vec<_>>>()?;
                let mut ev: Vec<_> = keys.iter().map(|&k| key(k, true)).collect();
                ev.extend(keys.iter().rev().map(|&k| key(k, false)));
                push(ev, &mut pending);
            }
            "type" => {
                for c in arg.chars() {
                    let (code, shift) = char_key(c).with_context(|| format!("cannot type {c:?}"))?;
                    let mut ev = Vec::new();
                    if shift {
                        ev.push(key(SHIFT, true));
                    }
                    ev.push(key((code, false), true));
                    ev.push(key((code, false), false));
                    if shift {
                        ev.push(key(SHIFT, false));
                    }
                    push(ev, &mut pending);
                    pending = TYPE_DELAY;
                }
                pending = Duration::ZERO;
            }
            "move" => {
                let mut it = arg.split_whitespace().map(str::parse::<u16>);
                let (Some(Ok(x)), Some(Ok(y))) = (it.next(), it.next()) else {
                    bail!("move X Y");
                };
                push(vec![Ev::Move { x, y }], &mut pending);
            }
            "click" => {
                let flag = match arg.trim() {
                    "left" | "" => PointerFlags::LEFT_BUTTON,
                    "right" => PointerFlags::RIGHT_BUTTON,
                    "middle" => PointerFlags::MIDDLE_BUTTON_OR_WHEEL,
                    b => bail!("unknown button {b:?}"),
                };
                push(
                    vec![Ev::Button { flag, down: true }, Ev::Button { flag, down: false }],
                    &mut pending,
                );
            }
            "scroll" => {
                let notches: i16 = arg.trim().parse().context("scroll NOTCHES")?;
                push(vec![Ev::Wheel { units: notches * 120 }], &mut pending);
            }
            "resize" => {
                let mut it = arg.split_whitespace().map(str::parse::<u32>);
                let (Some(Ok(w)), Some(Ok(h))) = (it.next(), it.next()) else {
                    bail!("resize W H [SCALE]");
                };
                let scale = it.next().transpose().context("resize W H [SCALE]")?;
                steps.push(Step {
                    delay: std::mem::take(&mut pending),
                    events: Vec::new(),
                    special: Some(Special::Resize(w, h, scale)),
                });
            }
            "clip-set" => steps.push(Step {
                delay: std::mem::take(&mut pending),
                events: Vec::new(),
                special: Some(Special::ClipSet(arg.to_string())),
            }),
            "clip-get" => steps.push(Step {
                delay: std::mem::take(&mut pending),
                events: Vec::new(),
                special: Some(Special::ClipGet),
            }),
            v => bail!("unknown action {v:?}"),
        }
    }
    Ok(steps)
}

fn to_fastpath(events: &[Ev], last_pos: &mut (u16, u16)) -> Vec<FastPathInputEvent> {
    events
        .iter()
        .map(|e| match *e {
            Ev::Key { code, extended, down } => {
                let mut f = KeyboardFlags::empty();
                if extended {
                    f |= KeyboardFlags::EXTENDED;
                }
                if !down {
                    f |= KeyboardFlags::RELEASE;
                }
                FastPathInputEvent::KeyboardEvent(f, code)
            }
            Ev::Move { x, y } => {
                *last_pos = (x, y);
                FastPathInputEvent::MouseEvent(MousePdu {
                    flags: PointerFlags::MOVE,
                    number_of_wheel_rotation_units: 0,
                    x_position: x,
                    y_position: y,
                })
            }
            Ev::Button { flag, down } => FastPathInputEvent::MouseEvent(MousePdu {
                flags: if down { flag | PointerFlags::DOWN } else { flag },
                number_of_wheel_rotation_units: 0,
                x_position: last_pos.0,
                y_position: last_pos.1,
            }),
            Ev::Wheel { units } => FastPathInputEvent::MouseEvent(MousePdu {
                flags: PointerFlags::VERTICAL_WHEEL,
                number_of_wheel_rotation_units: units,
                x_position: last_pos.0,
                y_position: last_pos.1,
            }),
        })
        .collect()
}

// ---------------------------------------------------------------- transport

/// Accepts any certificate: plsrdpd uses a self-signed one in the tests.
#[derive(Debug)]
struct NoVerify(Arc<rustls::crypto::CryptoProvider>);

impl rustls::client::danger::ServerCertVerifier for NoVerify {
    fn verify_server_cert(
        &self,
        _: &rustls::pki_types::CertificateDer<'_>,
        _: &[rustls::pki_types::CertificateDer<'_>],
        _: &rustls::pki_types::ServerName<'_>,
        _: &[u8],
        _: rustls::pki_types::UnixTime,
    ) -> Result<rustls::client::danger::ServerCertVerified, rustls::Error> {
        Ok(rustls::client::danger::ServerCertVerified::assertion())
    }

    fn verify_tls12_signature(
        &self,
        message: &[u8],
        cert: &rustls::pki_types::CertificateDer<'_>,
        dss: &rustls::DigitallySignedStruct,
    ) -> Result<rustls::client::danger::HandshakeSignatureValid, rustls::Error> {
        rustls::crypto::verify_tls12_signature(message, cert, dss, &self.0.signature_verification_algorithms)
    }

    fn verify_tls13_signature(
        &self,
        message: &[u8],
        cert: &rustls::pki_types::CertificateDer<'_>,
        dss: &rustls::DigitallySignedStruct,
    ) -> Result<rustls::client::danger::HandshakeSignatureValid, rustls::Error> {
        rustls::crypto::verify_tls13_signature(message, cert, dss, &self.0.signature_verification_algorithms)
    }

    fn supported_verify_schemes(&self) -> Vec<rustls::SignatureScheme> {
        self.0.signature_verification_algorithms.supported_schemes()
    }
}

type Ws = tokio_tungstenite::WebSocketStream<tokio_rustls::client::TlsStream<tokio::net::TcpStream>>;
type Tls = tokio_rustls::client::TlsStream<tokio::net::TcpStream>;

/// `host` with `port` added if it has none, and the name to present in TLS.
fn address(host: &str, port: u16) -> (String, String) {
    let addr = if host.contains(':') {
        host.to_string()
    } else {
        format!("{host}:{port}")
    };
    let name = addr
        .rsplit_once(':')
        .map_or(addr.as_str(), |(h, _)| h)
        .to_string();
    (addr, name)
}

async fn tls_connect(tcp: tokio::net::TcpStream, name: &str) -> anyhow::Result<Tls> {
    let provider = Arc::new(rustls::crypto::aws_lc_rs::default_provider());
    let tls = rustls::ClientConfig::builder_with_provider(provider.clone())
        .with_safe_default_protocol_versions()?
        .dangerous()
        .with_custom_certificate_verifier(Arc::new(NoVerify(provider)))
        .with_no_client_auth();
    tokio_rustls::TlsConnector::from(Arc::new(tls))
        .connect(rustls::pki_types::ServerName::try_from(name.to_string())?, tcp)
        .await
        .context("TLS handshake")
}

async fn open_ws(host: &str) -> anyhow::Result<Ws> {
    let (addr, name) = address(host, 443);
    let tcp = tokio::net::TcpStream::connect(&addr)
        .await
        .with_context(|| format!("connecting to {addr}"))?;
    let tls = tls_connect(tcp, &name).await?;
    let (ws, _) = tokio_tungstenite::client_async(format!("wss://{addr}/rdp"), tls)
        .await
        .context("WebSocket handshake")?;
    Ok(ws)
}

async fn recv_cleanpath(ws: &mut Ws) -> anyhow::Result<RDCleanPathPdu> {
    let mut buf = Vec::new();
    loop {
        if let DetectionResult::Detected { total_length, .. } = RDCleanPathPdu::detect(&buf)
            && buf.len() >= total_length
        {
            return RDCleanPathPdu::from_der(&buf[..total_length]).context("decoding RDCleanPath reply");
        }
        match ws.next().await {
            Some(Ok(Message::Binary(b))) => buf.extend_from_slice(&b),
            Some(Ok(Message::Close(_))) | None => bail!("gateway closed the connection without replying"),
            Some(Ok(_)) => {}
            Some(Err(e)) => return Err(e.into()),
        }
    }
}

/// The channels we take part in: display control, clipboard and (with --audio) sound.
fn channels(
    connector: ClientConnector,
    a: &SessionArgs,
    clip: &Arc<Mutex<ClipShared>>,
    audio: &Arc<Mutex<AudioShared>>,
) -> ClientConnector {
    // Display control (MS-RDPEDISP) rides on the dynamic channel; needed for `resize`.
    let mut connector = connector
        .with_static_channel(ironrdp_dvc::DrdynvcClient::new().with_dynamic_channel(
            ironrdp_displaycontrol::client::DisplayControlClient::new(|_| Ok(Vec::new())),
        ))
        .with_static_channel(Cliprdr::new(Box::new(ClipBackend(clip.clone()))));
    if a.audio {
        connector.attach_static_channel(ironrdp_rdpsnd::client::Rdpsnd::new(Box::new(AudioBackend {
            formats: web_client_audio_formats(),
            shared: audio.clone(),
        })));
    }
    connector
}

/// RDCleanPath exchange, then pump the WebSocket to/from an in-memory stream for the
/// RDP connector to use.
async fn connect_gateway(
    host: &str,
    token: &str,
    a: &SessionArgs,
    clip: &Arc<Mutex<ClipShared>>,
    audio: &Arc<Mutex<AudioShared>>,
) -> anyhow::Result<(
    ConnectionResult,
    TokioFramed<DuplexStream>,
    tokio::task::JoinHandle<()>,
)> {
    let password = a.password.clone().unwrap_or_else(|| token.to_string());
    let client_addr: SocketAddr = ([127, 0, 0, 1], 0).into();
    let mut connector = channels(
        ClientConnector::new(config(a, password, None)?, client_addr),
        a,
        clip,
        audio,
    );

    let mut buf = WriteBuf::new();
    let n = connector
        .step_no_input(&mut buf)?
        .size()
        .context("connector produced no X.224 request")?;
    let x224_request = buf.filled()[..n].to_vec();

    let mut ws = open_ws(host).await?;
    let req = RDCleanPathPdu::new_request(x224_request, "plsrdp".into(), token.into(), None)
        .context("building RDCleanPath request")?;
    ws.send(Message::Binary(req.to_der()?.into())).await?;
    let confirm = match recv_cleanpath(&mut ws).await?.into_message() {
        Ok(RDCleanPathMessage::Response {
            x224_connection_response,
            ..
        }) => x224_connection_response.as_bytes().to_vec(),
        Ok(RDCleanPathMessage::GeneralErr(e)) => bail!(
            "gateway refused: error {} HTTP {:?}",
            e.error_code,
            e.http_status_code
        ),
        other => bail!("unexpected RDCleanPath reply: {other:?}"),
    };
    buf.clear();
    connector
        .step(&confirm, None, &mut buf)
        .context("X.224 confirm")?;
    if !connector.should_perform_security_upgrade() {
        bail!("server did not select TLS security");
    }

    // ws <-> duplex pump
    let (ours, theirs) = tokio::io::duplex(1 << 20);
    let (mut rd, mut wr) = tokio::io::split(theirs);
    let (mut sink, mut stream) = ws.split();
    tokio::spawn(async move {
        use tokio::io::AsyncWriteExt;
        while let Some(Ok(m)) = stream.next().await {
            if let Message::Binary(b) = m
                && wr.write_all(&b).await.is_err()
            {
                break;
            }
        }
        let _ = wr.shutdown().await;
    });
    let writer = tokio::spawn(async move {
        use tokio::io::AsyncReadExt;
        let mut b = vec![0u8; 64 * 1024];
        while let Ok(n) = rd.read(&mut b).await {
            if n == 0 || sink.send(Message::Binary(b[..n].to_vec().into())).await.is_err() {
                break;
            }
        }
        let _ = sink.close().await;
    });

    let mut framed = TokioFramed::new(ours);
    let upgraded =
        ironrdp_tokio::mark_as_upgraded(ironrdp_tokio::skip_connect_begin(&mut connector), &mut connector);
    let result = ironrdp_tokio::connect_finalize(
        upgraded,
        connector,
        &mut framed,
        &mut NoNetwork,
        ServerName::new("plsrdp"),
        Vec::new(),
        None,
    )
    .await
    .context("finalizing connection")?
    .into_connected()
    .context("finalizing connection")?;
    Ok((result, framed, writer))
}

// ---------------------------------------------------------------- native

/// Where a login connection sent us.
struct Redirect {
    routing_token: String,
    username: String,
    password: String,
}

/// The server refused the login: its Set Error Info code.
#[derive(Debug)]
struct Refused(String);

impl std::fmt::Display for Refused {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "the server refused the connection: {}", self.0)
    }
}

impl std::error::Error for Refused {}

fn utf16z_to_string(b: &[u8]) -> String {
    decode_unicode_text(b)
}

/// MS-RDPBCGR 2.2.13.1, the fields we asked plsrdpd for.
fn parse_redirection(r: &[u8]) -> anyhow::Result<Redirect> {
    let u16_at = |at: usize| -> anyhow::Result<u16> {
        Ok(u16::from_le_bytes(
            r.get(at..at + 2).context("short")?.try_into()?,
        ))
    };
    let u32_at = |at: usize| -> anyhow::Result<u32> {
        Ok(u32::from_le_bytes(
            r.get(at..at + 4).context("short")?.try_into()?,
        ))
    };
    if u16_at(0)? != 0x0400 {
        bail!("not a redirection packet");
    }
    let flags = u32_at(8)?;
    let mut at = 12;
    let mut next = |flag: u32| -> anyhow::Result<Option<Vec<u8>>> {
        if flags & flag == 0 {
            return Ok(None);
        }
        let n = u32_at(at)? as usize;
        let f = r.get(at + 4..at + 4 + n).context("short field")?.to_vec();
        at += 4 + n;
        Ok(Some(f))
    };
    if next(0x1)?.is_some() {
        bail!("redirected to another address");
    }
    let lb = next(0x2)?.context("no load balance info")?;
    let user = next(0x4)?.context("no user name")?;
    if next(0x8)?.is_some() {
        bail!("unexpected domain");
    }
    let pass = next(0x10)?.context("no password")?;
    let lb = String::from_utf8(lb)?;
    let token = lb
        .strip_prefix("Cookie: msts=")
        .and_then(|t| t.strip_suffix("\r\n"))
        .with_context(|| format!("unexpected load balance info {lb:?}"))?;
    Ok(Redirect {
        routing_token: token.to_string(),
        username: utf16z_to_string(&user),
        password: utf16z_to_string(&pass),
    })
}

/// The PDU that ends a login connection: a redirection, or an error.
fn redirect_or_refusal(pdu: &[u8]) -> anyhow::Result<Redirect> {
    use ironrdp_pdu::rdp::headers::{IoChannelPdu, ShareDataPdu, decode_io_channel};
    let ind =
        ironrdp_pdu::mcs::decode_send_data_indication(pdu).context("expected a Send Data Indication")?;
    let data: &[u8] = ind.user_data;
    if data.len() >= 8 && u16::from_le_bytes([data[2], data[3]]) & 0xf == 0xa {
        return parse_redirection(&data[8..]);
    }
    match decode_io_channel(ind).context("decoding the server's reply")? {
        IoChannelPdu::Data(d) => match d.pdu {
            ShareDataPdu::ServerSetErrorInfo(ironrdp_pdu::rdp::server_error_info::ServerSetErrorInfoPdu(
                ironrdp_pdu::rdp::server_error_info::ErrorInfo::ProtocolIndependentCode(code),
            )) => Err(Refused(format!("{code:?}")).into()),
            other => bail!("unexpected data PDU {other:?}"),
        },
        _ => bail!("unexpected I/O channel PDU"),
    }
}

/// The login connection: TLS, credentials, then the server's verdict instead of Demand Active.
async fn native_login(host: &str, a: &SessionArgs) -> anyhow::Result<Redirect> {
    use connector::ClientConnectorState;
    let password = a.password.clone().context("--password is needed to log in")?;
    let (addr, name) = address(host, 3389);
    let tcp = tokio::net::TcpStream::connect(&addr)
        .await
        .with_context(|| format!("connecting to {addr}"))?;
    let client_addr = tcp.local_addr()?;
    let mut framed = TokioFramed::new(tcp);
    let mut connector = ClientConnector::new(config(a, password, None)?, client_addr);
    let should_upgrade = ironrdp_tokio::connect_begin(&mut framed, &mut connector)
        .await
        .context("X.224")?;
    let tls = tls_connect(framed.into_inner_no_leftover(), &name).await?;
    let _upgraded = ironrdp_tokio::mark_as_upgraded(should_upgrade, &mut connector);
    let mut framed = TokioFramed::new(tls);
    let mut buf = WriteBuf::new();
    // Stop before the connector reads the server's verdict: it would take a Set Error Info
    // for a failed activation.
    while !matches!(
        connector.state,
        ClientConnectorState::MultitransportBootstrapping { .. }
            | ClientConnectorState::CapabilitiesExchange { .. }
    ) {
        ironrdp_tokio::single_sequence_step(&mut framed, &mut connector, &mut buf)
            .await
            .context("connecting")?;
    }
    let (_, pdu) = framed
        .read_pdu()
        .await
        .context("waiting for the server's reply")?;
    redirect_or_refusal(&pdu)
}

/// The session connection: the routing token in X.224, then TLS and RDP as usual.
async fn connect_native(
    host: &str,
    routing_token: &str,
    username: &str,
    password: String,
    a: &SessionArgs,
    clip: &Arc<Mutex<ClipShared>>,
    audio: &Arc<Mutex<AudioShared>>,
) -> anyhow::Result<(
    ConnectionResult,
    TokioFramed<DuplexStream>,
    tokio::task::JoinHandle<()>,
)> {
    let (addr, name) = address(host, 3389);
    let tcp = tokio::net::TcpStream::connect(&addr)
        .await
        .with_context(|| format!("connecting to {addr}"))?;
    let client_addr = tcp.local_addr()?;
    let mut cfg = config(a, password, Some(routing_token))?;
    if let Credentials::UsernamePassword { username: u, .. } = &mut cfg.credentials {
        *u = username.to_string();
    }
    let mut connector = channels(ClientConnector::new(cfg, client_addr), a, clip, audio);
    let mut framed = TokioFramed::new(tcp);
    let should_upgrade = ironrdp_tokio::connect_begin(&mut framed, &mut connector)
        .await
        .context("X.224 with the routing token")?;
    let tls = tls_connect(framed.into_inner_no_leftover(), &name).await?;
    let upgraded = ironrdp_tokio::mark_as_upgraded(should_upgrade, &mut connector);

    // Through an in-memory pipe, so the session code has one stream type.
    let (ours, theirs) = tokio::io::duplex(1 << 20);
    let pump = tokio::spawn(async move {
        let (mut tls, mut theirs) = (tls, theirs);
        let _ = tokio::io::copy_bidirectional(&mut tls, &mut theirs).await;
    });
    let mut framed = TokioFramed::new(ours);
    let result = ironrdp_tokio::connect_finalize(
        upgraded,
        connector,
        &mut framed,
        &mut NoNetwork,
        ServerName::new(name),
        Vec::new(),
        None,
    )
    .await
    .context("finalizing connection")?
    .into_connected()
    .context("finalizing connection")?;
    Ok((result, framed, pump))
}

// ---------------------------------------------------------------- session

enum Flow {
    Continue,
    Reactivate,
    Ended(String),
}

async fn write_outputs(
    framed: &mut TokioFramed<DuplexStream>,
    outs: Vec<ActiveStageOutput>,
    updates: &mut usize,
) -> anyhow::Result<Flow> {
    let mut flow = Flow::Continue;
    for out in outs {
        match out {
            ActiveStageOutput::ResponseFrame(f) => framed.write_all(&f).await.context("writing response")?,
            ActiveStageOutput::GraphicsUpdate(_) => *updates += 1,
            ActiveStageOutput::Terminate(reason) => {
                tracing::info!(?reason, "server ended the session");
                return Ok(Flow::Ended(format!("{reason:?}")));
            }
            ActiveStageOutput::DeactivateAll => flow = Flow::Reactivate,
            _ => {}
        }
    }
    Ok(flow)
}

/// Deactivation-Reactivation Sequence (the server changed the desktop size).
async fn reactivate(
    framed: &mut TokioFramed<DuplexStream>,
    stage: &mut ActiveStage,
    factory: &connector::connection_activation::ConnectionActivationFactory,
) -> anyhow::Result<DecodedImage> {
    use connector::connection_activation::ConnectionActivationState;
    let mut seq = factory.create();
    let mut buf = WriteBuf::new();
    loop {
        ironrdp_tokio::single_sequence_step(framed, &mut seq, &mut buf)
            .await
            .context("reactivation")?;
        if let ConnectionActivationState::Finalized {
            desktop_size,
            share_id,
            enable_server_pointer,
            pointer_software_rendering,
            ..
        } = seq.connection_activation_state()
        {
            tracing::info!(?desktop_size, "reactivated");
            stage.set_fastpath_processor(
                ironrdp_session::fast_path::ProcessorBuilder {
                    io_channel_id: factory.io_channel_id(),
                    user_channel_id: factory.user_channel_id(),
                    share_id,
                    enable_server_pointer,
                    pointer_software_rendering,
                }
                .build(),
            );
            stage.set_share_id(share_id);
            stage.set_enable_server_pointer(enable_server_pointer);
            return Ok(DecodedImage::new(
                PixelFormat::RgbA32,
                desktop_size.width,
                desktop_size.height,
            ));
        }
    }
}

async fn run_session(
    result: ConnectionResult,
    mut framed: TokioFramed<DuplexStream>,
    a: &SessionArgs,
    clip: Arc<Mutex<ClipShared>>,
    audio: Arc<Mutex<AudioShared>>,
) -> anyhow::Result<Stats> {
    let mut image = DecodedImage::new(
        PixelFormat::RgbA32,
        result.desktop_size.width,
        result.desktop_size.height,
    );
    let mut stage: ActiveStage = ActiveStageBuilder {
        static_channels: result.static_channels,
        user_channel_id: result.user_channel_id,
        io_channel_id: result.io_channel_id,
        message_channel_id: result.message_channel_id,
        share_id: result.share_id,
        compression_type: result.compression_type,
        enable_server_pointer: result.enable_server_pointer,
        pointer_software_rendering: result.pointer_software_rendering,
    }
    .build();

    let mut steps: VecDeque<Step> = parse_actions(&a.actions)?.into();
    let input_steps = steps.len();
    let mut last_pos = (0u16, 0u16);

    let factory = result.activation_factory;
    let start = Instant::now();
    let deadline = start + Duration::from_secs(a.seconds);
    let mut next_step = steps.front().map(|s| start + s.delay);
    let (mut updates, mut pdus, mut reactivations) = (0usize, 0usize, 0usize);
    let mut ended = "timeout".to_string();
    loop {
        let now = Instant::now();
        if now >= deadline {
            break;
        }
        let wake = next_step.map_or(deadline, |t| t.min(deadline));
        let flow = tokio::select! {
            r = framed.read_pdu() => {
                let (action, payload) = r.context("reading PDU")?;
                pdus += 1;
                let outs = stage.process(&mut image, action, &payload, framed.last_read_at())?;
                let flow = write_outputs(&mut framed, outs, &mut updates).await?;
                serve_clip(&mut framed, &mut stage, &clip).await?;
                flow
            }
            _ = tokio::time::sleep_until(wake.into()) => {
                if next_step.is_some_and(|t| t <= Instant::now()) {
                    let step = steps.pop_front().expect("scheduled step exists");
                    let mut flow = Flow::Continue;
                    if let Some(special) = step.special {
                        match special {
                            Special::Resize(w, h, scale) => match stage.encode_resize(w, h, scale, None) {
                                Some(frame) => framed.write_all(&frame?).await.context("writing resize")?,
                                None => bail!("the display control channel is not open"),
                            },
                            Special::ClipSet(text) => {
                                clip.lock().unwrap().local = Some(text);
                                let c = stage.get_svc_processor_mut::<Cliprdr>().context("no clipboard channel")?;
                                let msgs = c.initiate_copy(&[ironrdp_cliprdr::pdu::ClipboardFormat::new(
                                    ironrdp_cliprdr::pdu::ClipboardFormatId::CF_UNICODETEXT,
                                )])?;
                                send_clip(&mut framed, &stage, msgs).await?;
                            }
                            Special::ClipGet => {
                                let c = stage.get_svc_processor_mut::<Cliprdr>().context("no clipboard channel")?;
                                let msgs = c.initiate_paste(ironrdp_cliprdr::pdu::ClipboardFormatId::CF_UNICODETEXT)?;
                                send_clip(&mut framed, &stage, msgs).await?;
                            }
                        }
                    } else {
                        let events = to_fastpath(&step.events, &mut last_pos);
                        let outs = stage.process_fastpath_input(&mut image, &events)?;
                        flow = write_outputs(&mut framed, outs, &mut updates).await?;
                    }
                    next_step = steps.front().map(|s| Instant::now() + s.delay);
                    flow
                } else {
                    Flow::Continue
                }
            }
        };
        match flow {
            Flow::Continue => {}
            Flow::Reactivate => {
                image = reactivate(&mut framed, &mut stage, &factory).await?;
                reactivations += 1;
            }
            Flow::Ended(reason) => {
                ended = reason;
                break;
            }
        }
    }

    // Say goodbye like a real client, then close our end.
    if ended == "timeout"
        && let Ok(outs) = stage.graceful_shutdown()
    {
        let _ = write_outputs(&mut framed, outs, &mut updates).await;
    }
    drop(framed);

    let out = &a.out;
    std::fs::create_dir_all(out)?;
    let (w, h) = (image.width(), image.height());
    let png: image::RgbaImage =
        image::ImageBuffer::from_raw(u32::from(w), u32::from(h), image.data().to_vec())
            .context("image buffer size mismatch")?;
    png.save(out.join("last.png")).context("writing last.png")?;

    // Sample on a grid; a desktop has many colours, a blank/black frame has one.
    let mut colors = HashSet::new();
    for y in (0..h).step_by(8) {
        for x in (0..w).step_by(8) {
            colors.insert(png.get_pixel(u32::from(x), u32::from(y)).0);
        }
    }
    // One lock: guards in a struct literal would live to the end of the statement.
    let clip_state = std::mem::take(&mut *clip.lock().unwrap());
    let audio = std::mem::take(&mut *audio.lock().unwrap());
    let stats = Stats {
        graphics_updates: updates,
        pdus,
        width: w,
        height: h,
        seconds: start.elapsed().as_secs_f64(),
        distinct_colors_sampled: colors.len(),
        uniform: colors.len() <= 1,
        input_steps,
        input_steps_done: input_steps - steps.len(),
        reactivations,
        ended: ended.clone(),
        clipboard_channel: clip_state.ready,
        clipboard_received: clip_state.received,
        clipboard_server_formats: clip_state.server_formats,
        clipboard_requests_served: clip_state.served,
        clipboard_announcements: clip_state.announcements,
        audio_rate: audio.rate,
        audio_channels: audio.channels,
        audio_waves: audio.waves,
        audio_bytes: audio.bytes,
        audio_peak: audio.peak,
        redirected: false,
    };
    std::fs::write(out.join("stats.json"), serde_json::to_vec_pretty(&stats)?)?;
    Ok(stats)
}

#[tokio::main(flavor = "current_thread")]
async fn main() -> anyhow::Result<()> {
    tracing_subscriber::fmt()
        .with_env_filter(
            tracing_subscriber::EnvFilter::try_from_default_env().unwrap_or_else(|_| "info".into()),
        )
        .with_writer(std::io::stderr)
        .init();
    let cli = Cli::parse();
    let (stats, min) = match cli.cmd {
        Cmd::Gateway { host, token, session } => {
            let clip = Arc::new(Mutex::new(ClipShared::default()));
            let audio = Arc::new(Mutex::new(AudioShared::default()));
            let (result, framed, writer) = connect_gateway(&host, &token, &session, &clip, &audio).await?;
            tracing::info!(size = ?result.desktop_size, "connected");
            let stats = run_session(result, framed, &session, clip, audio).await?;
            // The session dropped its end; let the pump send the WebSocket close frame.
            let _ = tokio::time::timeout(Duration::from_secs(2), writer).await;
            (stats, session.min_updates)
        }
        Cmd::Native {
            host,
            routing_token,
            redirect_only,
            session,
        } => {
            let (token, username, password, redirected) = match routing_token {
                Some(t) => {
                    let password = session.password.clone().unwrap_or_else(|| t.clone());
                    (t, session.username.clone(), password, false)
                }
                None => match native_login(&host, &session).await {
                    Ok(r) if redirect_only => {
                        println!(
                            "{}",
                            serde_json::json!({
                                "routing_token": r.routing_token,
                                "username": r.username,
                                "password": r.password,
                            })
                        );
                        return Ok(());
                    }
                    Ok(r) => {
                        tracing::info!(username = %r.username, "redirected");
                        (r.routing_token, r.username, r.password, true)
                    }
                    Err(e) => {
                        if let Some(Refused(code)) = e.downcast_ref::<Refused>() {
                            println!("{}", serde_json::json!({ "refused": code }));
                        }
                        return Err(e);
                    }
                },
            };
            let clip = Arc::new(Mutex::new(ClipShared::default()));
            let audio = Arc::new(Mutex::new(AudioShared::default()));
            let (result, framed, pump) =
                connect_native(&host, &token, &username, password, &session, &clip, &audio).await?;
            tracing::info!(size = ?result.desktop_size, "connected");
            let mut stats = run_session(result, framed, &session, clip, audio).await?;
            stats.redirected = redirected;
            let _ = tokio::time::timeout(Duration::from_secs(2), pump).await;
            (stats, session.min_updates)
        }
    };
    println!("{}", serde_json::to_string(&stats)?);
    if stats.graphics_updates < min {
        bail!(
            "only {} graphics updates (wanted at least {min})",
            stats.graphics_updates
        );
    }
    if stats.uniform {
        bail!("the received image is a single colour");
    }
    if stats.input_steps_done < stats.input_steps {
        bail!(
            "only {} of {} input steps ran before --seconds elapsed",
            stats.input_steps_done,
            stats.input_steps
        );
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn us_layout_characters() {
        assert_eq!(char_key('a'), Some((0x1e, false)));
        assert_eq!(char_key('T'), Some((0x14, true)));
        assert_eq!(char_key('/'), Some((0x35, false)));
        assert_eq!(char_key('?'), Some((0x35, true)));
        assert_eq!(char_key('-'), Some((0x0c, false)));
        assert_eq!(char_key('_'), Some((0x0c, true)));
        assert_eq!(char_key('0'), Some((0x0b, false)));
        assert_eq!(char_key(')'), Some((0x0b, true)));
        assert_eq!(char_key('~'), Some((0x29, true)));
        assert_eq!(char_key('é'), None);
    }

    #[test]
    fn parses_a_script() {
        let s = parse_actions("wait 500; key alt+space; type a B;move 3 4; click; scroll -2").unwrap();
        assert_eq!(s[0].delay, Duration::from_millis(500));
        assert_eq!(
            s[0].events,
            vec![
                key((0x38, false), true),
                key((0x39, false), true),
                key((0x39, false), false),
                key((0x38, false), false)
            ]
        );
        // "a B": three characters, the uppercase one wrapped in shift.
        assert_eq!(s[1].events.len(), 2);
        assert_eq!(s[2].delay, TYPE_DELAY);
        assert_eq!(s[3].events.len(), 4);
        assert_eq!(s[3].events[0], key(SHIFT, true));
        assert_eq!(s[4].delay, Duration::ZERO);
        assert_eq!(s[4].events, vec![Ev::Move { x: 3, y: 4 }]);
        assert_eq!(s[6].events, vec![Ev::Wheel { units: -240 }]);
        let r = parse_actions("wait 10; resize 1600 900; clip-set héllo wörld; clip-get; resize 800 600 200")
            .unwrap();
        assert_eq!(r[0].special, Some(Special::Resize(1600, 900, None)));
        assert_eq!(r[1].special, Some(Special::ClipSet("héllo wörld".into())));
        assert_eq!(r[2].special, Some(Special::ClipGet));
        assert_eq!(r[3].special, Some(Special::Resize(800, 600, Some(200))));
        assert_eq!(r[0].delay, Duration::from_millis(10));
        assert!(parse_actions("key nosuchkey").is_err());
        assert!(parse_actions("dance").is_err());
        assert!(parse_actions("").unwrap().is_empty());
    }

    #[test]
    fn function_and_extended_keys() {
        assert_eq!(named_key("F1"), Some((0x3b, false)));
        assert_eq!(named_key("f10"), Some((0x44, false)));
        assert_eq!(named_key("f12"), Some((0x58, false)));
        assert_eq!(named_key("meta"), Some((0x5b, true)));
        assert_eq!(named_key("x"), Some((0x2d, false)));
    }
}
