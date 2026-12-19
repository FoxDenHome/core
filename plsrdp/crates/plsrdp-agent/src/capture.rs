//! Screen capture: KWin `zkde_screencast_unstable_v1` gives a PipeWire node for an
//! output; a PipeWire stream consumes it as SHM frames.
//!
//! In a plsrdp session on KWin's virtual backend that is the session's only output. In a
//! session on the machine's seat it is a virtual output KWin adds for the stream, which
//! lives as long as the [`Capture`] (docs/spikes/S6.md, S7.md).
//!
//! Both run on dedicated OS threads (Wayland dispatch, PipeWire main loop). The newest
//! frame is published through a `tokio::sync::watch` channel.

use std::{
    num::NonZeroUsize,
    sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
    },
    thread,
};

use anyhow::{Context, bail};
use bytes::Bytes;
use ironrdp_server::PixelFormat;
use pipewire as pw;
use pw::spa;
use tokio::sync::watch;
use wayland_client::{
    Connection, Dispatch, EventQueue, QueueHandle,
    globals::{GlobalListContents, registry_queue_init},
    protocol::{wl_callback::WlCallback, wl_output::WlOutput, wl_registry::WlRegistry},
};
use wayland_protocols_plasma::screencast::v1::client::{
    zkde_screencast_stream_unstable_v1::{self, ZkdeScreencastStreamUnstableV1},
    zkde_screencast_unstable_v1::{self, ZkdeScreencastUnstableV1},
};

/// One captured frame, tightly described for `ironrdp_server::BitmapUpdate`.
#[derive(Debug)]
pub struct Frame {
    pub width: u16,
    pub height: u16,
    pub stride: NonZeroUsize,
    pub format: PixelFormat,
    pub data: Bytes,
}

pub type FrameRx = watch::Receiver<Option<Arc<Frame>>>;

/// Tells the capture the output's new size, so it asks KWin for frames of that size
/// instead of having the output scaled to the old one.
pub type SizeHint = pw::channel::Sender<(u32, u32)>;

/// Cursor drawn into the frames for now; cursor metadata → RDP pointer updates comes later.
const POINTER_EMBEDDED: u32 = 2;

/// The name KWin gives the virtual output of a seat session's stream (`Virtual-<name>`).
pub const VIRTUAL_OUTPUT: &str = "plsrdp";
pub const VIRTUAL_OUTPUT_NAME: &str = "Virtual-plsrdp";

/// What to stream.
#[derive(Debug, Clone, Copy)]
pub enum Source {
    /// The compositor's first output (KWin's virtual backend has exactly one).
    FirstOutput,
    /// A new virtual output of this size, for as long as the capture runs.
    VirtualOutput { width: u32, height: u32 },
}

/// A running capture. Dropping it ends the stream (and removes a virtual output).
pub struct Capture {
    pub frames: FrameRx,
    pub hint: SizeHint,
    stopping: Arc<AtomicBool>,
    wake: (Connection, QueueHandle<WlState>),
}

impl Drop for Capture {
    fn drop(&mut self) {
        self.stopping.store(true, Ordering::SeqCst);
        // Wake the Wayland thread, which closes the stream, and quit PipeWire's loop.
        let (conn, qh) = &self.wake;
        conn.display().sync(qh, ());
        let _ = conn.flush();
        let _ = self.hint.send(STOP);
    }
}

/// Sent on the size-hint channel: quit PipeWire's loop.
const STOP: (u32, u32) = (0, 0);

#[derive(Default)]
struct WlState {
    node: Option<u32>,
    /// Current mode of the output, in pixels.
    output_size: Option<(i32, i32)>,
    failed: Option<String>,
    closed: bool,
}

impl Dispatch<WlRegistry, GlobalListContents> for WlState {
    fn event(
        _: &mut Self,
        _: &WlRegistry,
        _: <WlRegistry as wayland_client::Proxy>::Event,
        _: &GlobalListContents,
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
    }
}

impl Dispatch<WlOutput, ()> for WlState {
    fn event(
        state: &mut Self,
        _: &WlOutput,
        event: <WlOutput as wayland_client::Proxy>::Event,
        _: &(),
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
        use wayland_client::{WEnum, protocol::wl_output};
        if let wl_output::Event::Mode {
            flags: WEnum::Value(flags),
            width,
            height,
            ..
        } = event
            && flags.contains(wl_output::Mode::Current)
        {
            state.output_size = Some((width, height));
        }
    }
}

impl Dispatch<WlCallback, ()> for WlState {
    fn event(
        _: &mut Self,
        _: &WlCallback,
        _: <WlCallback as wayland_client::Proxy>::Event,
        _: &(),
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
    }
}

impl Dispatch<ZkdeScreencastUnstableV1, ()> for WlState {
    fn event(
        _: &mut Self,
        _: &ZkdeScreencastUnstableV1,
        _: zkde_screencast_unstable_v1::Event,
        _: &(),
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
    }
}

impl Dispatch<ZkdeScreencastStreamUnstableV1, ()> for WlState {
    fn event(
        state: &mut Self,
        _: &ZkdeScreencastStreamUnstableV1,
        event: zkde_screencast_stream_unstable_v1::Event,
        _: &(),
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
        match event {
            zkde_screencast_stream_unstable_v1::Event::Created { node } => state.node = Some(node),
            zkde_screencast_stream_unstable_v1::Event::Failed { error } => state.failed = Some(error),
            zkde_screencast_stream_unstable_v1::Event::Closed => state.closed = true,
            _ => {}
        }
    }
}

/// Ask KWin for the stream; returns the PipeWire node id and the output size. The
/// returned connection, queue and stream must be kept alive (and the queue dispatched)
/// for the stream to persist.
#[allow(clippy::type_complexity)]
fn request_stream(
    source: Source,
) -> anyhow::Result<(
    u32,
    (u32, u32),
    Connection,
    EventQueue<WlState>,
    WlState,
    ZkdeScreencastStreamUnstableV1,
)> {
    let conn = Connection::connect_to_env().context("connecting to the Wayland compositor")?;
    let (globals, mut queue) = registry_queue_init::<WlState>(&conn).context("reading Wayland globals")?;
    let qh = queue.handle();
    let mut state = WlState::default();
    let (stream, size) = match source {
        Source::FirstOutput => {
            let output: WlOutput = globals.bind(&qh, 1..=4, ()).context("no wl_output")?;
            let screencast: ZkdeScreencastUnstableV1 = globals
                .bind(&qh, 1..=4, ())
                .context("KWin does not offer zkde_screencast_unstable_v1 to us")?;
            // The mode events of the freshly bound output arrive with this roundtrip.
            queue.roundtrip(&mut state).context("Wayland roundtrip")?;
            let size = state
                .output_size
                .and_then(|(w, h)| Some((u32::try_from(w).ok()?, u32::try_from(h).ok()?)))
                .filter(|&(w, h)| w > 0 && h > 0)
                .context("the output reported no current mode")?;
            (screencast.stream_output(&output, POINTER_EMBEDDED, &qh, ()), size)
        }
        Source::VirtualOutput { width, height } => {
            let screencast: ZkdeScreencastUnstableV1 = globals
                .bind(&qh, 2..=4, ())
                .context("KWin does not offer zkde_screencast_unstable_v1 version 2+ to us")?;
            let stream = screencast.stream_virtual_output(
                VIRTUAL_OUTPUT.into(),
                i32::try_from(width).context("width")?,
                i32::try_from(height).context("height")?,
                1.0,
                POINTER_EMBEDDED,
                &qh,
                (),
            );
            (stream, (width, height))
        }
    };
    while state.node.is_none() {
        queue.blocking_dispatch(&mut state).context("Wayland dispatch")?;
        if let Some(e) = state.failed.take() {
            bail!("KWin refused the screencast: {e}");
        }
        if state.closed {
            bail!("KWin closed the screencast stream");
        }
    }
    Ok((state.node.unwrap_or_default(), size, conn, queue, state, stream))
}

fn spa_to_pixel_format(f: spa::param::video::VideoFormat) -> Option<PixelFormat> {
    use spa::param::video::VideoFormat as V;
    // SPA names are byte order in memory; IronRDP's are too (see channel_offsets()).
    Some(match f {
        V::BGRx => PixelFormat::BgrX32,
        V::BGRA => PixelFormat::BgrA32,
        V::RGBx => PixelFormat::RgbX32,
        V::RGBA => PixelFormat::RgbA32,
        V::xRGB => PixelFormat::XRgb32,
        V::ARGB => PixelFormat::ARgb32,
        V::xBGR => PixelFormat::XBgr32,
        V::ABGR => PixelFormat::ABgr32,
        _ => return None,
    })
}

/// `size` is the preferred size: KWin offers a range and scales the output to whatever is
/// negotiated, so it must be the output's own size or the picture gets resampled.
fn format_params((width, height): (u32, u32)) -> anyhow::Result<Vec<u8>> {
    use spa::param::{
        ParamType,
        format::{FormatProperties, MediaSubtype, MediaType},
        video::VideoFormat,
    };
    // No VideoModifier property: KWin then offers SHM (memfd) buffers, which we can map.
    let obj = spa::pod::object!(
        spa::utils::SpaTypes::ObjectParamFormat,
        ParamType::EnumFormat,
        spa::pod::property!(FormatProperties::MediaType, Id, MediaType::Video),
        spa::pod::property!(FormatProperties::MediaSubtype, Id, MediaSubtype::Raw),
        spa::pod::property!(
            FormatProperties::VideoFormat,
            Choice,
            Enum,
            Id,
            VideoFormat::BGRx,
            VideoFormat::BGRx,
            VideoFormat::BGRA,
            VideoFormat::RGBx,
            VideoFormat::RGBA,
            VideoFormat::xRGB,
            VideoFormat::ARGB
        ),
        spa::pod::property!(
            FormatProperties::VideoSize,
            Choice,
            Range,
            Rectangle,
            spa::utils::Rectangle { width, height },
            spa::utils::Rectangle { width: 1, height: 1 },
            spa::utils::Rectangle {
                width: 8192,
                height: 8192
            }
        ),
        spa::pod::property!(
            FormatProperties::VideoFramerate,
            Choice,
            Range,
            Fraction,
            spa::utils::Fraction { num: 30, denom: 1 },
            spa::utils::Fraction { num: 0, denom: 1 },
            spa::utils::Fraction { num: 1000, denom: 1 }
        ),
    );
    Ok(spa::pod::serialize::PodSerializer::serialize(
        std::io::Cursor::new(Vec::new()),
        &spa::pod::Value::Object(obj),
    )
    .map_err(|e| anyhow::anyhow!("serializing format pod: {e:?}"))?
    .0
    .into_inner())
}

struct PwData {
    info: spa::param::video::VideoInfoRaw,
    format: Option<PixelFormat>,
    tx: watch::Sender<Option<Arc<Frame>>>,
}

fn run_pipewire(
    node: u32,
    size: (u32, u32),
    tx: watch::Sender<Option<Arc<Frame>>>,
    hints: pw::channel::Receiver<(u32, u32)>,
    stopping: Arc<AtomicBool>,
) -> anyhow::Result<()> {
    pw::init();
    let mainloop = pw::main_loop::MainLoopRc::new(None)?;
    let context = pw::context::ContextRc::new(&mainloop, None)?;
    let core = context.connect_rc(None).context("connecting to PipeWire")?;
    let stream = pw::stream::StreamRc::new(
        core,
        "plsrdp-agent",
        pw::properties::properties! {
            *pw::keys::MEDIA_TYPE => "Video",
            *pw::keys::MEDIA_CATEGORY => "Capture",
            *pw::keys::MEDIA_ROLE => "Screen",
        },
    )?;
    let data = PwData {
        info: Default::default(),
        format: None,
        tx,
    };
    let _listener = stream
        .add_local_listener_with_user_data(data)
        .state_changed(|_, _, old, new| tracing::info!(?old, ?new, "PipeWire stream state"))
        .param_changed(|_, d, id, param| {
            let Some(param) = param else { return };
            if id != spa::param::ParamType::Format.as_raw() {
                return;
            }
            if d.info.parse(param).is_err() {
                tracing::warn!("could not parse negotiated video format");
                return;
            }
            d.format = spa_to_pixel_format(d.info.format());
            tracing::info!(
                format = ?d.info.format(),
                width = d.info.size().width,
                height = d.info.size().height,
                "negotiated video format"
            );
        })
        .process(|stream, d| {
            let Some(mut buffer) = stream.dequeue_buffer() else {
                return;
            };
            let Some(format) = d.format else { return };
            let (w, h) = (d.info.size().width, d.info.size().height);
            let datas = buffer.datas_mut();
            let Some(plane) = datas.first_mut() else { return };
            let chunk = plane.chunk();
            let (offset, size, stride) = (chunk.offset() as usize, chunk.size() as usize, chunk.stride());
            if size == 0 || stride <= 0 {
                return; // no new content in this buffer
            }
            let stride = stride as usize;
            let Some(bytes) = plane.data() else { return };
            let needed = stride * h as usize;
            if w == 0 || h == 0 || offset + needed > bytes.len() || stride < w as usize * 4 {
                tracing::warn!(
                    w,
                    h,
                    stride,
                    offset,
                    len = bytes.len(),
                    "unexpected buffer layout"
                );
                return;
            }
            let (Ok(width), Ok(height), Some(stride_nz)) =
                (u16::try_from(w), u16::try_from(h), NonZeroUsize::new(stride))
            else {
                return;
            };
            let frame = Frame {
                width,
                height,
                stride: stride_nz,
                format,
                data: Bytes::copy_from_slice(&bytes[offset..offset + needed]),
            };
            d.tx.send_replace(Some(Arc::new(frame)));
        })
        .register()?;

    let params = format_params(size)?;
    let mut pods = [spa::pod::Pod::from_bytes(&params).context("format pod")?];
    stream.connect(
        spa::utils::Direction::Input,
        Some(node),
        pw::stream::StreamFlags::AUTOCONNECT | pw::stream::StreamFlags::MAP_BUFFERS,
        &mut pods,
    )?;
    let weak = stream.downgrade();
    let quit = mainloop.clone();
    let _hints = hints.attach(mainloop.loop_(), move |size| {
        if size == STOP {
            quit.quit();
            return;
        }
        let Some(stream) = weak.upgrade() else { return };
        let r = format_params(size).and_then(|params| {
            let pod = spa::pod::Pod::from_bytes(&params).context("format pod")?;
            stream.update_params(&mut [pod])?;
            Ok(())
        });
        match r {
            Ok(()) => tracing::info!(?size, "asked for frames of the new output size"),
            Err(e) => tracing::warn!("updating the capture size failed: {e:#}"),
        }
    });
    mainloop.run();
    if stopping.load(Ordering::SeqCst) {
        let _ = stream.disconnect();
        return Ok(());
    }
    bail!("PipeWire main loop exited")
}

/// Start capturing. Returns once KWin has created the stream; frames arrive on the receiver.
pub fn start(source: Source) -> anyhow::Result<Capture> {
    let (node, size, conn, mut queue, mut state, stream) = request_stream(source)?;
    tracing::info!(node, ?size, ?source, "KWin screencast stream created");
    let stopping = Arc::new(AtomicBool::new(false));
    let wake = (conn.clone(), queue.handle());

    let stop = stopping.clone();
    thread::Builder::new().name("wayland".into()).spawn(move || {
        loop {
            let r = queue.blocking_dispatch(&mut state);
            if stop.load(Ordering::SeqCst) {
                stream.close();
                let _ = conn.flush();
                tracing::info!("screencast stream closed");
                return;
            }
            if let Err(e) = r {
                crate::fatal(format!("Wayland connection lost: {e}"));
                return;
            }
            if state.closed {
                crate::fatal("KWin closed the screencast stream".into());
                return;
            }
        }
    })?;

    let (tx, rx) = watch::channel(None);
    let (hint_tx, hint_rx) = pw::channel::channel();
    let stop = stopping.clone();
    thread::Builder::new().name("pipewire".into()).spawn(move || {
        if let Err(e) = run_pipewire(node, size, tx, hint_rx, stop) {
            crate::fatal(format!("capture failed: {e:#}"));
        }
    })?;
    Ok(Capture {
        frames: rx,
        hint: hint_tx,
        stopping,
        wake,
    })
}

#[cfg(test)]
mod tests {
    use spa::param::video::VideoFormat as V;

    use super::*;

    #[test]
    fn pixel_formats_keep_memory_byte_order() {
        // SPA BGRx is bytes B,G,R,x; IronRDP's BgrX32 reads R at offset 2.
        assert_eq!(spa_to_pixel_format(V::BGRx), Some(PixelFormat::BgrX32));
        assert_eq!(PixelFormat::BgrX32.channel_offsets(), [2, 1, 0, 3]);
        assert_eq!(spa_to_pixel_format(V::RGBA), Some(PixelFormat::RgbA32));
        assert_eq!(PixelFormat::RgbA32.channel_offsets(), [0, 1, 2, 3]);
        assert_eq!(spa_to_pixel_format(V::xRGB), Some(PixelFormat::XRgb32));
        assert_eq!(PixelFormat::XRgb32.channel_offsets(), [1, 2, 3, 0]);
        assert_eq!(spa_to_pixel_format(V::I420), None);
    }

    #[test]
    fn format_pod_serializes() {
        use spa::pod::{Value, deserialize::PodDeserializer};
        let bytes = format_params((1280, 800)).unwrap();
        assert!(spa::pod::Pod::from_bytes(&bytes).is_some());
        // The preferred size is the output size (regression: a fixed 1920x1080 made KWin scale).
        let (_, Value::Object(obj)) = PodDeserializer::deserialize_any_from(&bytes).unwrap() else {
            panic!("not an object")
        };
        let size = obj
            .properties
            .iter()
            .find(|p| p.key == spa::param::format::FormatProperties::VideoSize.as_raw())
            .unwrap();
        let Value::Choice(spa::pod::ChoiceValue::Rectangle(spa::utils::Choice(_, choice))) = &size.value
        else {
            panic!("size is not a rectangle choice: {:?}", size.value)
        };
        let spa::utils::ChoiceEnum::Range { default, .. } = choice else {
            panic!("size is not a range")
        };
        assert_eq!((default.width, default.height), (1280, 800));
    }
}
