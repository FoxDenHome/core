//! Audio output (MS-RDPEA, the RDPSND static channel).
//!
//! The agent adds a sink to the session's PipeWire graph ("Remote audio"), preferred over
//! any other, and records its monitor: 16-bit stereo PCM at 48 kHz, the format every client
//! we know of plays (the IronRDP web client plays nothing else). While a client has agreed
//! on that format, each buffer goes to it as a wave; otherwise it is dropped. The sink lives
//! as long as the agent, so applications keep an output when nobody is connected.

use std::{
    sync::{Arc, Mutex},
    thread,
    time::Instant,
};

use anyhow::Context as _;
use ironrdp_server::{
    RdpsndServerHandler, RdpsndServerMessage, ServerEvent, ServerEventSender, SoundServerFactory,
};
use pipewire as pw;
use pw::spa;
use tokio::sync::mpsc::UnboundedSender;

pub const RATE: u32 = 48_000;
pub const CHANNELS: u16 = 2;
/// The sink's node name, for `target.object` and for tests.
pub const SINK_NAME: &str = "plsrdp-sink";
/// Shown in Plasma's volume applet.
const SINK_DESCRIPTION: &str = "Remote audio";
/// Above the 1000s that WirePlumber gives sound cards, so applications play here by default.
const SINK_PRIORITY: &str = "3000";

type Events = UnboundedSender<ServerEvent>;

/// Where captured audio goes: the connection that negotiated audio last.
struct Tap {
    connection: u64,
    events: Events,
}

/// Shared by the capture thread and the connections.
#[derive(Clone)]
pub struct Audio {
    tap: Arc<Mutex<Option<Tap>>>,
    epoch: Instant,
}

impl Audio {
    /// Hand a buffer to the client, if one is listening. Returns whether one was.
    fn deliver(&self, pcm: &[u8]) -> bool {
        let mut tap = self.tap.lock().unwrap_or_else(|e| e.into_inner());
        let Some(t) = tap.as_ref() else { return false };
        // Milliseconds, wrapping: the client only uses it to order and pace waves.
        let ts = self.epoch.elapsed().as_millis() as u32;
        if t.events
            .send(ServerEvent::Rdpsnd(RdpsndServerMessage::Wave(pcm.to_vec(), ts)))
            .is_err()
        {
            *tap = None; // the connection is gone
            return false;
        }
        true
    }

    fn attach(&self, connection: u64, events: Events) {
        let old = self
            .tap
            .lock()
            .unwrap_or_else(|e| e.into_inner())
            .replace(Tap { connection, events });
        if old.is_some() {
            tracing::debug!("audio moves to the newer connection");
        }
    }

    fn detach(&self, connection: u64) {
        let mut tap = self.tap.lock().unwrap_or_else(|e| e.into_inner());
        if tap.as_ref().is_some_and(|t| t.connection == connection) {
            *tap = None;
        }
    }
}

/// The one format we offer: what PipeWire delivers.
pub fn pcm_format() -> ironrdp_rdpsnd::pdu::AudioFormat {
    use ironrdp_rdpsnd::pdu::{AudioFormat, WaveFormat};
    let block = CHANNELS * 2;
    AudioFormat {
        format: WaveFormat::PCM,
        n_channels: CHANNELS,
        n_samples_per_sec: RATE,
        n_avg_bytes_per_sec: RATE * u32::from(block),
        n_block_align: block,
        bits_per_sample: 16,
        data: None,
    }
}

/// Per-connection factory for the RDPSND channel.
pub struct Factory {
    audio: Audio,
    connection: u64,
    events: Option<Events>,
}

impl Factory {
    pub fn new(audio: Audio, connection: u64) -> Self {
        Factory {
            audio,
            connection,
            events: None,
        }
    }
}

impl ServerEventSender for Factory {
    fn set_sender(&mut self, sender: Events) {
        self.events = Some(sender);
    }
}

impl SoundServerFactory for Factory {
    fn build_backend(&self) -> Box<dyn RdpsndServerHandler> {
        Box::new(Handler {
            audio: self.audio.clone(),
            connection: self.connection,
            events: self.events.clone(),
            formats: [pcm_format()],
        })
    }
}

struct Handler {
    audio: Audio,
    connection: u64,
    events: Option<Events>,
    formats: [ironrdp_rdpsnd::pdu::AudioFormat; 1],
}

impl std::fmt::Debug for Handler {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Handler")
            .field("connection", &self.connection)
            .finish_non_exhaustive()
    }
}

#[derive(Debug, thiserror::Error)]
#[error("no server event channel")]
struct NoEvents;

impl RdpsndServerHandler for Handler {
    fn get_formats(&self) -> &[ironrdp_rdpsnd::pdu::AudioFormat] {
        &self.formats
    }

    fn choose_format<'a>(
        &mut self,
        common: &'a [ironrdp_rdpsnd::server::NegotiatedFormat],
    ) -> Option<&'a ironrdp_rdpsnd::server::NegotiatedFormat> {
        common.first()
    }

    fn start(
        &mut self,
        format: &ironrdp_rdpsnd::server::NegotiatedFormat,
    ) -> Result<(), Box<dyn ironrdp_rdpsnd::server::RdpsndError>> {
        let Some(events) = self.events.clone() else {
            return Err(Box::new(NoEvents));
        };
        let f = format.format();
        tracing::info!(
            rate = f.n_samples_per_sec,
            channels = f.n_channels,
            bits = f.bits_per_sample,
            "streaming audio to the client"
        );
        self.audio.attach(self.connection, events);
        Ok(())
    }

    fn stop(&mut self) {
        self.audio.detach(self.connection);
    }
}

fn format_params() -> anyhow::Result<Vec<u8>> {
    let mut info = spa::param::audio::AudioInfoRaw::new();
    info.set_format(spa::param::audio::AudioFormat::S16LE);
    info.set_rate(RATE);
    info.set_channels(u32::from(CHANNELS));
    let mut position = [0; spa::sys::SPA_AUDIO_MAX_CHANNELS as usize];
    position[0] = spa::sys::SPA_AUDIO_CHANNEL_FL;
    position[1] = spa::sys::SPA_AUDIO_CHANNEL_FR;
    info.set_position(position);
    let obj = spa::pod::Object {
        type_: spa::utils::SpaTypes::ObjectParamFormat.as_raw(),
        id: spa::param::ParamType::EnumFormat.as_raw(),
        properties: info.into(),
    };
    Ok(spa::pod::serialize::PodSerializer::serialize(
        std::io::Cursor::new(Vec::new()),
        &spa::pod::Value::Object(obj),
    )
    .map_err(|e| anyhow::anyhow!("serializing audio format pod: {e:?}"))?
    .0
    .into_inner())
}

fn run(audio: Audio) -> anyhow::Result<()> {
    pw::init();
    let mainloop = pw::main_loop::MainLoopRc::new(None)?;
    let context = pw::context::ContextRc::new(&mainloop, None)?;
    let core = context.connect_rc(None).context("connecting to PipeWire")?;

    // The sink applications play to. A null sink paces itself, so it plays (into the void)
    // even when no client listens. Not lingering: it goes away with the agent.
    let _sink: pw::node::Node = core
        .create_object(
            "adapter",
            &pw::properties::properties! {
                "factory.name" => "support.null-audio-sink",
                *pw::keys::NODE_NAME => SINK_NAME,
                *pw::keys::NODE_DESCRIPTION => SINK_DESCRIPTION,
                *pw::keys::MEDIA_CLASS => "Audio/Sink",
                "audio.position" => "FL,FR",
                "audio.rate" => RATE.to_string(),
                "priority.session" => SINK_PRIORITY,
                "priority.driver" => SINK_PRIORITY,
                "node.driver" => "true",
                "monitor.channel-volumes" => "true",
                "object.linger" => "false",
            },
        )
        .context("creating the remote audio sink")?;

    let stream = pw::stream::StreamRc::new(
        core,
        "plsrdp-audio",
        pw::properties::properties! {
            *pw::keys::MEDIA_TYPE => "Audio",
            *pw::keys::MEDIA_CATEGORY => "Capture",
            *pw::keys::MEDIA_ROLE => "Music",
            *pw::keys::NODE_NAME => "plsrdp-audio-capture",
            // Record what is played to the sink, not a microphone.
            *pw::keys::STREAM_CAPTURE_SINK => "true",
            "target.object" => SINK_NAME,
            // Recording alone does not keep the graph running; playback does.
            *pw::keys::NODE_PASSIVE => "true",
            // Never let the session manager move us to another device.
            *pw::keys::NODE_DONT_RECONNECT => "true",
        },
    )?;
    let _listener = stream
        .add_local_listener_with_user_data(audio)
        .state_changed(|_, _, old, new| tracing::info!(?old, ?new, "PipeWire audio stream state"))
        .param_changed(|_, _, id, param| {
            let Some(param) = param else { return };
            if id != spa::param::ParamType::Format.as_raw() {
                return;
            }
            let mut info = spa::param::audio::AudioInfoRaw::new();
            if info.parse(param).is_ok() {
                tracing::info!(format = ?info.format(), rate = info.rate(), channels = info.channels(), "negotiated audio format");
            }
        })
        .process(|stream, audio| {
            let Some(mut buffer) = stream.dequeue_buffer() else {
                return;
            };
            let datas = buffer.datas_mut();
            let Some(plane) = datas.first_mut() else { return };
            let chunk = plane.chunk();
            let (offset, size) = (chunk.offset() as usize, chunk.size() as usize);
            let Some(bytes) = plane.data() else { return };
            let Some(pcm) = bytes.get(offset..offset.saturating_add(size)) else {
                return;
            };
            // Whole frames only.
            let frame = usize::from(CHANNELS) * 2;
            let pcm = &pcm[..pcm.len() / frame * frame];
            if !pcm.is_empty() {
                audio.deliver(pcm);
            }
        })
        .register()?;

    let params = format_params()?;
    let mut pods = [spa::pod::Pod::from_bytes(&params).context("audio format pod")?];
    stream.connect(
        spa::utils::Direction::Input,
        None,
        pw::stream::StreamFlags::AUTOCONNECT
            | pw::stream::StreamFlags::MAP_BUFFERS
            | pw::stream::StreamFlags::RT_PROCESS,
        &mut pods,
    )?;
    tracing::info!(sink = SINK_NAME, "audio ready");
    mainloop.run();
    anyhow::bail!("PipeWire audio main loop exited")
}

/// Create the sink and start recording it. Audio is not essential: if PipeWire goes away,
/// the session goes on without it.
pub fn start() -> anyhow::Result<Audio> {
    let audio = Audio {
        tap: Arc::new(Mutex::new(None)),
        epoch: Instant::now(),
    };
    let a = audio.clone();
    thread::Builder::new()
        .name("pipewire-audio".into())
        .spawn(move || {
            if let Err(e) = run(a) {
                tracing::warn!("audio stopped: {e:#}");
            }
        })?;
    Ok(audio)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn audio() -> Audio {
        Audio {
            tap: Arc::new(Mutex::new(None)),
            epoch: Instant::now(),
        }
    }

    fn wave(ev: ServerEvent) -> Vec<u8> {
        match ev {
            ServerEvent::Rdpsnd(RdpsndServerMessage::Wave(data, _)) => data,
            other => panic!("expected a wave, got {other:?}"),
        }
    }

    #[test]
    fn pcm_48k_stereo_16_bit() {
        let f = pcm_format();
        assert_eq!(
            (f.n_samples_per_sec, f.n_channels, f.bits_per_sample),
            (48_000, 2, 16)
        );
        assert_eq!((f.n_block_align, f.n_avg_bytes_per_sec), (4, 192_000));
    }

    #[test]
    fn audio_goes_to_the_newest_listener_only() {
        let a = audio();
        assert!(!a.deliver(&[1, 2, 3, 4]), "nobody listens");

        let (tx1, mut rx1) = tokio::sync::mpsc::unbounded_channel();
        let (tx2, mut rx2) = tokio::sync::mpsc::unbounded_channel();
        a.attach(1, tx1);
        assert!(a.deliver(&[1, 2, 3, 4]));
        assert_eq!(wave(rx1.try_recv().unwrap()), [1, 2, 3, 4]);

        a.attach(2, tx2);
        a.deliver(&[5, 6, 7, 8]);
        assert!(rx1.try_recv().is_err());
        assert_eq!(wave(rx2.try_recv().unwrap()), [5, 6, 7, 8]);

        // The replaced connection ending does not cut off the newer one.
        a.detach(1);
        assert!(a.deliver(&[9, 9, 9, 9]));
        a.detach(2);
        assert!(!a.deliver(&[9, 9, 9, 9]));
    }

    #[test]
    fn a_closed_connection_stops_delivery() {
        let a = audio();
        let (tx, rx) = tokio::sync::mpsc::unbounded_channel();
        a.attach(1, tx);
        drop(rx);
        assert!(!a.deliver(&[0; 4]));
        assert!(a.tap.lock().unwrap().is_none());
    }

    #[test]
    fn format_pod_serializes() {
        let bytes = format_params().unwrap();
        let pod = spa::pod::Pod::from_bytes(&bytes).unwrap();
        let mut info = spa::param::audio::AudioInfoRaw::new();
        info.parse(pod).unwrap();
        assert_eq!(info.rate(), RATE);
        assert_eq!(info.channels(), 2);
        assert_eq!(info.format(), spa::param::audio::AudioFormat::S16LE);
    }
}
