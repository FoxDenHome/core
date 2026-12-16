//! H.264 (AVC420) over the graphics pipeline (MS-RDPEGFX).
//!
//! When the client opens the EGFX channel and offers AVC420, a thread per connection
//! encodes captured frames (on the GPU with VA-API, see [`crate::vaapi`], or with
//! OpenH264) and sends them as frames on one surface the size
//! of the session. Until then, and for clients without H.264, [`crate::display`] keeps
//! sending bitmaps; it stops once [`Active`] is set.

use std::{
    path::PathBuf,
    sync::{
        Arc, Mutex,
        atomic::{AtomicBool, Ordering},
    },
    time::Duration,
};

use anyhow::Context as _;
use ironrdp_egfx::{
    pdu::{Avc420Region, CapabilitiesAdvertisePdu, CapabilitySet},
    server::{GraphicsPipelineHandler, GraphicsPipelineServer},
};
use ironrdp_server::{
    EgfxServerMessage, GfxContext, GfxDvcBridge, GfxServerFactory, GfxServerHandle, ServerEvent,
    ServerEventSender,
};
use openh264::{
    OpenH264API,
    encoder::{BitRate, Encoder, EncoderConfig, FrameRate, Profile, RateControlMode, UsageType, VuiConfig},
    formats::YUVSource,
};
use tokio::{
    sync::{mpsc::UnboundedSender, watch},
    time::Instant,
};

use crate::{
    capture::{Frame, FrameRx},
    display::MIN_FRAME_INTERVAL,
};

type Events = UnboundedSender<ServerEvent>;

/// Set while frames go out as H.264, so the display handler stops sending bitmaps.
pub type Active = Arc<AtomicBool>;

/// Which encoder makes the H.264 stream (`services.plsrdp.h264.encoder`).
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum EncoderChoice {
    /// VA-API on this render node if it works, OpenH264 otherwise.
    Auto(PathBuf),
    /// VA-API only; without it, clients get bitmaps.
    Vaapi(PathBuf),
    /// OpenH264 only.
    Software,
}

/// An H.264 encoder for one picture size.
enum H264 {
    Software { encoder: Box<Encoder>, yuv: Yuv },
    Vaapi(crate::vaapi::Encoder),
}

impl H264 {
    fn new(choice: &EncoderChoice, width: u16, height: u16, bitrate: u32) -> anyhow::Result<Self> {
        let software = || -> anyhow::Result<Self> {
            Ok(H264::Software {
                encoder: Box::new(new_encoder(bitrate)?),
                yuv: Yuv::new(width.into(), height.into()),
            })
        };
        let device = match choice {
            EncoderChoice::Software => {
                tracing::info!("H.264 encoder: OpenH264");
                return software();
            }
            EncoderChoice::Auto(d) | EncoderChoice::Vaapi(d) => d,
        };
        match crate::vaapi::Encoder::new(device, width, height, bitrate) {
            Ok(e) => {
                tracing::info!(device = %device.display(), profile = e.profile, "H.264 encoder: VA-API");
                Ok(H264::Vaapi(e))
            }
            Err(e) if matches!(choice, EncoderChoice::Auto(_)) => {
                tracing::info!(device = %device.display(), "H.264 encoder: OpenH264 (VA-API unavailable: {e:#})");
                software()
            }
            Err(e) => Err(e.context(format!("VA-API H.264 encoder on {}", device.display()))),
        }
    }

    fn encode(&mut self, f: &Frame) -> anyhow::Result<Vec<u8>> {
        match self {
            H264::Software { encoder, yuv } => {
                yuv.fill(f);
                Ok(encoder.encode(&*yuv).context("H.264 encoding")?.to_vec())
            }
            H264::Vaapi(e) => e.encode(f),
        }
    }

    fn force_intra_frame(&mut self) {
        match self {
            H264::Software { encoder, .. } => encoder.force_intra_frame(),
            H264::Vaapi(e) => e.force_intra_frame(),
        }
    }
}

/// How long to wait for a frame acknowledgement before checking the connection again.
const ACK_WAIT: Duration = Duration::from_secs(1);
/// Quantization parameter reported to the client with each frame (informational).
const REPORTED_QP: u8 = 22;

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
enum Phase {
    #[default]
    Waiting,
    Ready,
    Closed,
}

/// What the channel handler tells the encoder thread.
#[derive(Clone, Copy, Debug, Default)]
struct Status {
    phase: Phase,
    /// Bumped on every frame acknowledgement, to wake a thread waiting on backpressure.
    acks: u64,
}

/// Per-connection factory: `ironrdp_server` asks it for the EGFX channel.
pub struct Factory {
    frames: FrameRx,
    bitrate: u32,
    encoder: EncoderChoice,
    active: Active,
    events: Option<Events>,
    status: Arc<watch::Sender<Status>>,
}

impl Factory {
    pub fn new(frames: FrameRx, bitrate: u32, encoder: EncoderChoice, active: Active) -> Self {
        Factory {
            frames,
            bitrate,
            encoder,
            active,
            events: None,
            status: Arc::new(watch::Sender::new(Status::default())),
        }
    }
}

impl Drop for Factory {
    /// The connection is over: stop the encoder thread.
    fn drop(&mut self) {
        self.status.send_modify(|s| s.phase = Phase::Closed);
    }
}

impl ServerEventSender for Factory {
    fn set_sender(&mut self, sender: Events) {
        self.events = Some(sender);
    }
}

impl GfxServerFactory for Factory {
    fn build_gfx_handler(&self, _ctx: GfxContext) -> Box<dyn GraphicsPipelineHandler> {
        Box::new(Handler {
            status: self.status.clone(),
        })
    }

    fn build_server_with_handle(&self, ctx: GfxContext) -> Option<(GfxDvcBridge, GfxServerHandle)> {
        let Some(events) = self.events.clone() else {
            tracing::warn!("no server event channel; H.264 is off for this connection");
            return None;
        };
        let server: GfxServerHandle = Arc::new(Mutex::new(GraphicsPipelineServer::new(
            self.build_gfx_handler(ctx),
        )));
        let encoder = Encoding {
            server: server.clone(),
            frames: self.frames.clone(),
            status: self.status.subscribe(),
            events,
            bitrate: self.bitrate,
            encoder: self.encoder.clone(),
            active: self.active.clone(),
        };
        let spawned = std::thread::Builder::new()
            .name("plsrdp-h264".into())
            .spawn(move || encoder.run());
        if let Err(e) = spawned {
            tracing::warn!("cannot start the H.264 encoder thread: {e}");
            return None;
        }
        Some((GfxDvcBridge::new(server.clone()), server))
    }
}

/// Called by `GraphicsPipelineServer` under its lock.
struct Handler {
    status: Arc<watch::Sender<Status>>,
}

impl GraphicsPipelineHandler for Handler {
    fn capabilities_advertise(&mut self, pdu: &CapabilitiesAdvertisePdu) {
        tracing::debug!(
            sets = pdu.0.len(),
            "client advertised graphics pipeline capabilities"
        );
    }

    fn on_ready(&mut self, negotiated: &CapabilitySet) {
        tracing::debug!(?negotiated, "graphics pipeline ready");
        self.status.send_modify(|s| s.phase = Phase::Ready);
    }

    fn on_frame_ack(&mut self, _frame_id: u32, _queue_depth: u32, _total_frames_decoded: u32) {
        self.status.send_modify(|s| s.acks = s.acks.wrapping_add(1));
    }

    fn on_close(&mut self) {
        self.status.send_modify(|s| s.phase = Phase::Closed);
    }
}

struct Encoding {
    server: GfxServerHandle,
    frames: FrameRx,
    status: watch::Receiver<Status>,
    events: Events,
    bitrate: u32,
    encoder: EncoderChoice,
    active: Active,
}

/// The encoder for one surface; replaced when the session size changes.
struct Stream {
    size: (u16, u16),
    surface: u16,
    encoder: H264,
}

impl Encoding {
    fn run(mut self) {
        let rt = match tokio::runtime::Builder::new_current_thread()
            .enable_time()
            .build()
        {
            Ok(rt) => rt,
            Err(e) => {
                tracing::warn!("H.264 encoder runtime: {e}");
                return;
            }
        };
        if let Err(e) = rt.block_on(self.stream()) {
            tracing::warn!("H.264 stream stopped: {e:#}");
        }
        // Bitmaps again, if the connection still runs (the client closed the channel).
        self.active.store(false, Ordering::Release);
    }

    fn closed(&self) -> bool {
        self.status.borrow().phase == Phase::Closed
    }

    async fn stream(&mut self) -> anyhow::Result<()> {
        loop {
            match self.status.borrow_and_update().phase {
                Phase::Waiting => {}
                Phase::Ready => break,
                Phase::Closed => return Ok(()),
            }
            if self.status.changed().await.is_err() {
                return Ok(());
            }
        }
        if !self.server.lock().expect("gfx lock").supports_avc420() {
            tracing::info!("the client does not offer H.264; sending bitmaps");
            return Ok(());
        }
        tracing::info!(bitrate = self.bitrate, "sending H.264 over the graphics pipeline");
        let start = Instant::now();
        let mut stream: Option<Stream> = None;
        let mut next_send = Instant::now();
        self.frames.mark_changed();
        loop {
            tokio::select! {
                r = self.frames.changed() => if r.is_err() { return Ok(()) },
                r = self.status.changed() => {
                    if r.is_err() || self.closed() { return Ok(()) }
                    continue;
                }
            }
            tokio::time::sleep_until(next_send).await;
            // Flow control: wait for the client to catch up instead of queueing frames.
            while self.server.lock().expect("gfx lock").should_backpressure() {
                if self.closed() {
                    return Ok(());
                }
                if let Ok(Err(_)) = tokio::time::timeout(ACK_WAIT, self.status.changed()).await {
                    return Ok(());
                }
            }
            let Some(frame) = self.frames.borrow_and_update().clone() else {
                continue;
            };
            next_send = Instant::now() + MIN_FRAME_INTERVAL;
            let ts = u32::try_from(start.elapsed().as_millis()).unwrap_or(u32::MAX);
            self.send(&frame, &mut stream, ts)?;
            self.active.store(true, Ordering::Release);
        }
    }

    fn send(&mut self, f: &Frame, stream: &mut Option<Stream>, ts: u32) -> anyhow::Result<()> {
        let size = (f.width, f.height);
        if stream.as_ref().map(|s| s.size) != Some(size) {
            // Before touching the surfaces: without an encoder the client keeps bitmaps.
            let encoder = H264::new(&self.encoder, f.width, f.height, self.bitrate)?;
            let mut server = self.server.lock().expect("gfx lock");
            // ResetGraphics with the size (deleting any old surface). With one monitor: FreeRDP
            // rejects a ResetGraphics without any, which is what IronRDP sends by default.
            server.resize_with_monitors(f.width, f.height, vec![primary_monitor(f.width, f.height)]);
            let surface = server
                .create_surface(f.width, f.height)
                .context("cannot create a graphics surface")?;
            server.map_surface_to_output(surface, 0, 0);
            drop(server);
            tracing::info!(width = f.width, height = f.height, "new H.264 surface");
            *stream = Some(Stream {
                size,
                surface,
                encoder,
            });
        }
        let s = stream.as_mut().expect("stream was just set");
        let data = s.encoder.encode(f)?;

        let mut server = self.server.lock().expect("gfx lock");
        if !data.is_empty() {
            let region = Avc420Region::full_frame(f.width, f.height, REPORTED_QP);
            if server
                .send_avc420_frame(s.surface, &data, &[region], ts)
                .is_none()
            {
                // Not sent: the next frame must not refer to this one.
                s.encoder.force_intra_frame();
            }
        }
        let messages = server.drain_output();
        let channel = server.channel_id();
        drop(server);
        if messages.is_empty() {
            return Ok(());
        }
        let channel = channel.context("graphics channel has no ID")?;
        let messages =
            ironrdp_dvc::encode_dvc_messages(channel, messages, ironrdp_svc::ChannelFlags::SHOW_PROTOCOL)
                .map_err(|e| anyhow::anyhow!("encoding graphics PDUs: {e}"))?;
        self.events
            .send(ServerEvent::Egfx(EgfxServerMessage::SendMessages { messages }))
            .map_err(|_| anyhow::anyhow!("the connection has ended"))
    }
}

fn new_encoder(bitrate: u32) -> anyhow::Result<Encoder> {
    let config = EncoderConfig::new()
        .usage_type(UsageType::ScreenContentRealTime)
        .profile(Profile::Baseline)
        .rate_control_mode(RateControlMode::Bitrate)
        .bitrate(BitRate::from_bps(bitrate))
        .max_frame_rate(FrameRate::from_hz(30.0))
        // Frames only come when the screen changes; never drop one.
        .skip_frames(false)
        // Matches the conversion in `Yuv::fill`.
        .vui(VuiConfig::bt601());
    Encoder::with_api_config(OpenH264API::from_source(), config).context("starting the H.264 encoder")
}

/// A frame in I420 (BT.601, limited range), padded to even dimensions.
pub(crate) struct Yuv {
    pub(crate) width: usize,
    pub(crate) height: usize,
    pub(crate) y: Vec<u8>,
    pub(crate) u: Vec<u8>,
    pub(crate) v: Vec<u8>,
}

impl Yuv {
    pub(crate) fn new(width: usize, height: usize) -> Self {
        let (w, h) = ((width + 1) & !1, (height + 1) & !1);
        Yuv {
            width: w,
            height: h,
            y: vec![16; w * h],
            u: vec![128; w * h / 4],
            v: vec![128; w * h / 4],
        }
    }

    /// Convert `f` (any 32-bit format, any stride); pads by repeating the last row and column.
    pub(crate) fn fill(&mut self, f: &Frame) {
        let (fw, fh) = (usize::from(f.width), usize::from(f.height));
        if fw == 0 || fh == 0 {
            return;
        }
        let stride = f.stride.get();
        let [ro, go, bo, _] = f.format.channel_offsets();
        let data = &f.data[..];
        let rgb = |x: usize, y: usize| -> (i32, i32, i32) {
            let p = y.min(fh - 1) * stride + x.min(fw - 1) * 4;
            match data.get(p..p + 4) {
                Some(px) => (i32::from(px[ro]), i32::from(px[go]), i32::from(px[bo])),
                None => (0, 0, 0),
            }
        };
        let cw = self.width / 2;
        for by in 0..self.height / 2 {
            for bx in 0..cw {
                let (mut rs, mut gs, mut bs) = (0, 0, 0);
                for (dx, dy) in [(0, 0), (1, 0), (0, 1), (1, 1)] {
                    let (x, y) = (bx * 2 + dx, by * 2 + dy);
                    let (r, g, b) = rgb(x, y);
                    self.y[y * self.width + x] = luma(r, g, b);
                    rs += r;
                    gs += g;
                    bs += b;
                }
                let (u, v) = chroma(rs / 4, gs / 4, bs / 4);
                self.u[by * cw + bx] = u;
                self.v[by * cw + bx] = v;
            }
        }
    }
}

pub(crate) fn luma(r: i32, g: i32, b: i32) -> u8 {
    (((66 * r + 129 * g + 25 * b + 128) >> 8) + 16) as u8
}

fn chroma(r: i32, g: i32, b: i32) -> (u8, u8) {
    let u = ((-38 * r - 74 * g + 112 * b + 128) >> 8) + 128;
    let v = ((112 * r - 94 * g - 18 * b + 128) >> 8) + 128;
    (u.clamp(0, 255) as u8, v.clamp(0, 255) as u8)
}

impl YUVSource for Yuv {
    fn dimensions(&self) -> (usize, usize) {
        (self.width, self.height)
    }

    fn strides(&self) -> (usize, usize, usize) {
        (self.width, self.width / 2, self.width / 2)
    }

    fn y(&self) -> &[u8] {
        &self.y
    }

    fn u(&self) -> &[u8] {
        &self.u
    }

    fn v(&self) -> &[u8] {
        &self.v
    }
}

/// The whole desktop as the one, primary monitor (inclusive bounds).
fn primary_monitor(width: u16, height: u16) -> ironrdp_pdu::gcc::Monitor {
    ironrdp_pdu::gcc::Monitor {
        left: 0,
        top: 0,
        right: i32::from(width) - 1,
        bottom: i32::from(height) - 1,
        flags: ironrdp_pdu::gcc::MonitorFlags::PRIMARY,
    }
}

#[cfg(test)]
pub(crate) mod tests {
    use std::num::NonZeroUsize;

    use bytes::Bytes;
    use ironrdp_server::PixelFormat;
    use openh264::decoder::Decoder;

    use super::*;

    /// A BgrX frame: left half red, right half white; `pad` extra bytes per row.
    pub(crate) fn frame(w: u16, h: u16, pad: usize) -> Frame {
        let stride = usize::from(w) * 4 + pad;
        let mut data = vec![0u8; stride * usize::from(h)];
        for y in 0..usize::from(h) {
            for x in 0..usize::from(w) {
                let px = if x < usize::from(w) / 2 {
                    [0, 0, 255, 0]
                } else {
                    [255, 255, 255, 0]
                };
                data[y * stride + x * 4..][..4].copy_from_slice(&px);
            }
        }
        Frame {
            width: w,
            height: h,
            stride: NonZeroUsize::new(stride).unwrap(),
            format: PixelFormat::BgrX32,
            data: Bytes::from(data),
        }
    }

    #[test]
    fn bt601_limited_range() {
        assert_eq!(luma(0, 0, 0), 16);
        assert_eq!(luma(255, 255, 255), 235);
        assert_eq!(chroma(255, 255, 255), (128, 128));
        assert_eq!(chroma(0, 0, 0), (128, 128));
        let (u, v) = chroma(255, 0, 0);
        assert!(u < 128 && v > 230, "{u} {v}");
    }

    #[test]
    fn converts_with_stride_and_pads_odd_sizes() {
        let f = frame(7, 5, 12);
        let mut yuv = Yuv::new(7, 5);
        yuv.fill(&f);
        assert_eq!(yuv.dimensions(), (8, 6));
        // Top-left is red, the padded right column repeats white, the padded row repeats row 4.
        assert_eq!(yuv.y[0], luma(255, 0, 0));
        assert_eq!(yuv.y[7], 235);
        assert_eq!(yuv.y[5 * 8 + 7], 235);
        assert_eq!(yuv.y[5 * 8], luma(255, 0, 0));
        assert_eq!(yuv.u.len(), 4 * 3);
    }

    #[test]
    fn the_desktop_is_one_primary_monitor() {
        // FreeRDP refuses a ResetGraphics PDU without monitors.
        let m = primary_monitor(1280, 800);
        assert_eq!((m.left, m.top, m.right, m.bottom), (0, 0, 1279, 799));
        assert_eq!(m.flags, ironrdp_pdu::gcc::MonitorFlags::PRIMARY);
    }

    #[test]
    fn auto_falls_back_to_openh264() {
        let missing = PathBuf::from("/nonexistent/renderD128");
        let e = H264::new(&EncoderChoice::Auto(missing.clone()), 64, 48, 1_000_000).unwrap();
        assert!(matches!(e, H264::Software { .. }));
        assert!(H264::new(&EncoderChoice::Vaapi(missing), 64, 48, 1_000_000).is_err());
        let e = H264::new(&EncoderChoice::Software, 64, 48, 1_000_000).unwrap();
        assert!(matches!(e, H264::Software { .. }));
    }

    /// Encoding and decoding again with OpenH264 gives back the picture.
    #[test]
    fn encodes_decodable_h264() {
        let f = frame(64, 48, 0);
        let mut yuv = Yuv::new(64, 48);
        yuv.fill(&f);
        let mut encoder = new_encoder(5_000_000).unwrap();
        let data = encoder.encode(&yuv).unwrap().to_vec();
        assert!(!data.is_empty());
        let mut decoder = Decoder::new().unwrap();
        let out = decoder.decode(&data).unwrap().expect("a decoded picture");
        assert_eq!(out.dimensions(), (64, 48));
        let (ys, _, _) = out.strides();
        let (left, right) = (out.y()[10 * ys + 5], out.y()[10 * ys + 60]);
        assert!(left.abs_diff(luma(255, 0, 0)) <= 4, "{left}");
        assert!(right.abs_diff(235) <= 4, "{right}");
    }
}
