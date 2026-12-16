//! Clipboard sync between the session and the RDP client (CLIPRDR), plain text only.
//!
//! The session side uses `ext-data-control-v1`, which KWin grants to every non-sandboxed
//! client in the session (docs/spikes/S2.md), so the agent sees and sets the clipboard
//! without a focused window. One thread owns that Wayland connection; each RDP
//! connection's CLIPRDR backend talks to it through [`Clipboard`].
//!
//! - Session → client: on a new selection we announce `CF_UNICODETEXT`; when the client
//!   asks for it, the text is read from the selection's owner and sent.
//! - Client → session: when the client announces text, we fetch it at once and offer it as
//!   our own selection, so pastes keep working after the client disconnects.
//!
//! Our own selection carries a private MIME type, so we never echo it back to the client
//! that copied it; a later client is offered it, and served from our copy.
//! Text is capped at [`MAX_TEXT`] in both directions.

use std::{
    collections::HashMap,
    io::{Read, Write},
    os::{
        fd::{AsFd, OwnedFd},
        unix::net::UnixStream,
    },
    sync::mpsc,
    thread,
    time::{Duration, Instant},
};

use anyhow::Context;
use ironrdp_cliprdr::{
    backend::{ClipboardMessage, CliprdrBackend, CliprdrBackendFactory},
    pdu::{
        ClipboardFormat, ClipboardFormatId, ClipboardGeneralCapabilityFlags, FileContentsRequest,
        FileContentsResponse, FormatDataRequest, FormatDataResponse, LockDataId, OwnedFormatDataResponse,
    },
};
use ironrdp_server::{ServerEvent, ServerEventSender};
use nix::poll::{PollFd, PollFlags, PollTimeout, poll};
use tokio::sync::mpsc::UnboundedSender;
use wayland_client::{
    Connection, Dispatch, EventQueue, Proxy, QueueHandle,
    backend::ObjectId,
    event_created_child,
    globals::{GlobalListContents, registry_queue_init},
    protocol::{wl_registry::WlRegistry, wl_seat::WlSeat},
};
use wayland_protocols::ext::data_control::v1::client::{
    ext_data_control_device_v1::{self, ExtDataControlDeviceV1},
    ext_data_control_manager_v1::ExtDataControlManagerV1,
    ext_data_control_offer_v1::{self, ExtDataControlOfferV1},
    ext_data_control_source_v1::{self, ExtDataControlSourceV1},
};

/// Largest text we pass either way (bytes of UTF-8).
pub const MAX_TEXT: usize = 8 << 20;
/// How long a selection owner may take to hand over its text.
const READ_TIMEOUT: Duration = Duration::from_secs(5);
/// Marks selections the agent set itself.
const MARKER: &str = "application/x-plsrdp-origin";
/// What we offer, and what we accept, in order of preference.
const TEXT_MIMES: &[&str] = &[
    "text/plain;charset=utf-8",
    "UTF8_STRING",
    "text/plain",
    "TEXT",
    "STRING",
];

type Events = UnboundedSender<ServerEvent>;

enum Cmd {
    /// A connection's clipboard channel is ready (also: it asks for our format list).
    Attach(Events),
    /// The client copied something; `text` if it includes text.
    RemoteCopy { text: bool, events: Events },
    /// The client wants the session's text.
    DataRequest(Events),
    /// The text the client copied (None: it failed to send it).
    RemoteData(Option<String>),
}

/// Handle to the clipboard thread.
#[derive(Clone)]
pub struct Clipboard {
    tx: mpsc::Sender<Cmd>,
    wake: std::sync::Arc<UnixStream>,
}

impl Clipboard {
    fn send(&self, c: Cmd) {
        if self.tx.send(c).is_ok() {
            let _ = (&*self.wake).write(&[0]);
        }
    }
}

fn announce(events: &Events, text: bool) {
    let formats = if text {
        vec![ClipboardFormat::new(ClipboardFormatId::CF_UNICODETEXT)]
    } else {
        Vec::new()
    };
    let _ = events.send(ServerEvent::Clipboard(ClipboardMessage::SendInitiateCopy(
        formats,
    )));
}

fn send_data(events: &Events, text: Option<&str>) {
    let resp: OwnedFormatDataResponse = match text {
        Some(t) => FormatDataResponse::new_unicode_string(t),
        None => FormatDataResponse::new_error(),
    };
    let _ = events.send(ServerEvent::Clipboard(ClipboardMessage::SendFormatData(resp)));
}

/// CF_UNICODETEXT is UTF-16LE, NUL-terminated.
pub fn decode_unicode_text(data: &[u8]) -> String {
    let (units, _) = data.as_chunks::<2>();
    let units: Vec<u16> = units
        .iter()
        .map(|c| u16::from_le_bytes(*c))
        .take_while(|&u| u != 0)
        .collect();
    String::from_utf16_lossy(&units)
}

/// Read at most `limit` bytes from `fd` within `timeout`. None if too big or too slow.
fn read_limited(fd: OwnedFd, limit: usize, timeout: Duration) -> Option<Vec<u8>> {
    let deadline = Instant::now() + timeout;
    let mut f = std::fs::File::from(fd);
    let mut out = Vec::new();
    let mut buf = [0u8; 64 * 1024];
    loop {
        let left = deadline.saturating_duration_since(Instant::now());
        if left.is_zero() {
            tracing::warn!("clipboard owner did not hand over its data in time");
            return None;
        }
        let ms = u16::try_from(left.as_millis()).unwrap_or(u16::MAX);
        let mut fds = [PollFd::new(f.as_fd(), PollFlags::POLLIN)];
        match poll(&mut fds, PollTimeout::from(ms)) {
            Ok(0) => continue,
            Ok(_) => {}
            Err(nix::errno::Errno::EINTR) => continue,
            Err(e) => {
                tracing::warn!("poll on clipboard pipe: {e}");
                return None;
            }
        }
        match f.read(&mut buf) {
            Ok(0) => return Some(out),
            Ok(n) if out.len() + n > limit => {
                tracing::warn!(limit, "clipboard text too large; not transferred");
                return None;
            }
            Ok(n) => out.extend_from_slice(&buf[..n]),
            Err(e) if e.kind() == std::io::ErrorKind::Interrupted => {}
            Err(e) => {
                tracing::warn!("reading clipboard data: {e}");
                return None;
            }
        }
    }
}

#[derive(Default)]
struct State {
    /// MIME types of offers announced but not yet made the selection.
    offers: HashMap<ObjectId, Vec<String>>,
    /// The session's current selection, if it is someone else's and has text.
    local: Option<(ExtDataControlOfferV1, &'static str)>,
    /// Our selection (text the client copied) and its data.
    ours: Option<(ExtDataControlSourceV1, std::sync::Arc<str>)>,
    /// Clipboard channel of the current connection.
    events: Option<Events>,
    finished: bool,
}

impl Dispatch<WlRegistry, GlobalListContents> for State {
    fn event(
        _: &mut Self,
        _: &WlRegistry,
        _: <WlRegistry as Proxy>::Event,
        _: &GlobalListContents,
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
    }
}
impl Dispatch<WlSeat, ()> for State {
    fn event(
        _: &mut Self,
        _: &WlSeat,
        _: <WlSeat as Proxy>::Event,
        _: &(),
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
    }
}
impl Dispatch<ExtDataControlManagerV1, ()> for State {
    fn event(
        _: &mut Self,
        _: &ExtDataControlManagerV1,
        _: <ExtDataControlManagerV1 as Proxy>::Event,
        _: &(),
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
    }
}

impl Dispatch<ExtDataControlDeviceV1, ()> for State {
    fn event(
        state: &mut Self,
        _: &ExtDataControlDeviceV1,
        event: ext_data_control_device_v1::Event,
        _: &(),
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
        use ext_data_control_device_v1::Event;
        match event {
            Event::DataOffer { id } => {
                state.offers.insert(id.id(), Vec::new());
            }
            Event::Selection { id } => {
                if let Some((old, _)) = state.local.take() {
                    old.destroy();
                }
                let Some(offer) = id else {
                    tracing::debug!("selection cleared");
                    return;
                };
                let mimes = state.offers.remove(&offer.id()).unwrap_or_default();
                if mimes.iter().any(|m| m == MARKER) {
                    offer.destroy(); // our own; the client already has it
                    return;
                }
                let text = TEXT_MIMES.iter().copied().find(|t| mimes.iter().any(|m| m == t));
                tracing::debug!(?mimes, has_text = text.is_some(), "new selection");
                if let Some(events) = &state.events {
                    announce(events, text.is_some());
                }
                match text {
                    Some(t) => state.local = Some((offer, t)),
                    None => offer.destroy(),
                }
            }
            Event::PrimarySelection { id: Some(o) } => {
                state.offers.remove(&o.id());
                o.destroy();
            }
            Event::Finished => {
                tracing::warn!("KWin ended the clipboard data device");
                state.finished = true;
            }
            _ => {}
        }
    }

    event_created_child!(State, ExtDataControlDeviceV1, [
        ext_data_control_device_v1::EVT_DATA_OFFER_OPCODE => (ExtDataControlOfferV1, ()),
    ]);
}

impl Dispatch<ExtDataControlOfferV1, ()> for State {
    fn event(
        state: &mut Self,
        offer: &ExtDataControlOfferV1,
        event: ext_data_control_offer_v1::Event,
        _: &(),
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
        if let ext_data_control_offer_v1::Event::Offer { mime_type } = event
            && let Some(m) = state.offers.get_mut(&offer.id())
            && m.len() < 64
        {
            m.push(mime_type);
        }
    }
}

impl Dispatch<ExtDataControlSourceV1, ()> for State {
    fn event(
        state: &mut Self,
        source: &ExtDataControlSourceV1,
        event: ext_data_control_source_v1::Event,
        _: &(),
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
        match event {
            ext_data_control_source_v1::Event::Send { fd, .. } => {
                let Some((_, text)) = state.ours.as_ref().filter(|(s, _)| s == source) else {
                    return; // a replaced source; dropping fd gives the reader EOF
                };
                let text = text.clone();
                // A slow reader must not block the clipboard thread.
                let _ = thread::Builder::new().name("clip-send".into()).spawn(move || {
                    let mut f = std::fs::File::from(fd);
                    if let Err(e) = f.write_all(text.as_bytes()) {
                        tracing::debug!("writing clipboard data: {e}");
                    }
                });
            }
            ext_data_control_source_v1::Event::Cancelled => {
                if state.ours.as_ref().is_some_and(|(s, _)| s == source) {
                    state.ours = None;
                }
                source.destroy();
            }
            _ => {}
        }
    }
}

struct Worker {
    conn: Connection,
    queue: EventQueue<State>,
    state: State,
    manager: ExtDataControlManagerV1,
    device: ExtDataControlDeviceV1,
}

impl Worker {
    fn handle(&mut self, c: Cmd) {
        match c {
            Cmd::Attach(events) => {
                // A new client also gets what an earlier client copied.
                announce(&events, self.state.local.is_some() || self.state.ours.is_some());
                self.state.events = Some(events);
            }
            Cmd::RemoteCopy { text, events } => {
                if text {
                    // Fetch now; on_format_data_response brings it back as RemoteData.
                    let _ = events.send(ServerEvent::Clipboard(ClipboardMessage::SendInitiatePaste(
                        ClipboardFormatId::CF_UNICODETEXT,
                    )));
                }
            }
            Cmd::RemoteData(None) => tracing::debug!("the client did not send its clipboard text"),
            Cmd::RemoteData(Some(text)) => {
                if text.len() > MAX_TEXT {
                    tracing::warn!(len = text.len(), "client clipboard text too large; ignored");
                    return;
                }
                let qh = self.queue.handle();
                let source = self.manager.create_data_source(&qh, ());
                for m in TEXT_MIMES.iter().chain([&MARKER]) {
                    source.offer((*m).to_string());
                }
                self.device.set_selection(Some(&source));
                if let Some((old, _)) = self.state.ours.replace((source, text.into())) {
                    old.destroy();
                }
                tracing::debug!("the client's clipboard is now the session's");
            }
            Cmd::DataRequest(events) => {
                let Some((offer, mime)) = &self.state.local else {
                    // Ours is the selection until KWin cancels it (someone else copied).
                    let ours = self.state.ours.as_ref().map(|(_, t)| t.clone());
                    send_data(&events, ours.as_deref());
                    return;
                };
                let (rd, wr) = match nix::unistd::pipe2(nix::fcntl::OFlag::O_CLOEXEC) {
                    Ok(p) => p,
                    Err(e) => {
                        tracing::warn!("pipe: {e}");
                        send_data(&events, None);
                        return;
                    }
                };
                offer.receive((*mime).to_string(), wr.as_fd());
                let _ = self.conn.flush(); // the request carries a dup of wr
                drop(wr);
                let _ = thread::Builder::new().name("clip-recv".into()).spawn(move || {
                    let text = read_limited(rd, MAX_TEXT, READ_TIMEOUT)
                        .map(|b| String::from_utf8_lossy(&b).into_owned());
                    send_data(&events, text.as_deref());
                });
            }
        }
    }

    fn run(mut self, rx: mpsc::Receiver<Cmd>, wake: UnixStream) {
        wake.set_nonblocking(true).ok();
        loop {
            if self.state.finished {
                return;
            }
            if let Err(e) = self
                .queue
                .dispatch_pending(&mut self.state)
                .map_err(anyhow::Error::from)
                .and_then(|_| {
                    self.conn.flush()?;
                    Ok(())
                })
            {
                crate::fatal(format!("Wayland connection for the clipboard lost: {e}"));
                return;
            }
            let Some(guard) = self.queue.prepare_read() else {
                continue; // events already queued
            };
            let (wl_ready, wake_ready) = {
                let mut fds = [
                    PollFd::new(guard.connection_fd(), PollFlags::POLLIN),
                    PollFd::new(wake.as_fd(), PollFlags::POLLIN),
                ];
                match poll(&mut fds, PollTimeout::NONE) {
                    Ok(_) => {}
                    Err(nix::errno::Errno::EINTR) => continue,
                    Err(e) => {
                        crate::fatal(format!("poll: {e}"));
                        return;
                    }
                }
                let ready = |f: &PollFd| f.revents().is_some_and(|r| !r.is_empty());
                (ready(&fds[0]), ready(&fds[1]))
            };
            if wl_ready {
                if let Err(e) = guard.read()
                    && !matches!(&e, wayland_client::backend::WaylandError::Io(io) if io.kind() == std::io::ErrorKind::WouldBlock)
                {
                    crate::fatal(format!("Wayland connection for the clipboard lost: {e}"));
                    return;
                }
            } else {
                drop(guard);
            }
            if wake_ready {
                let mut sink = [0u8; 256];
                while matches!((&wake).read(&mut sink), Ok(n) if n > 0) {}
                for c in rx.try_iter() {
                    self.handle(c);
                }
            }
        }
    }
}

/// Connect to KWin's data-control and start the clipboard thread.
pub fn start() -> anyhow::Result<Clipboard> {
    let conn = Connection::connect_to_env().context("connecting to the Wayland compositor")?;
    let (globals, mut queue) = registry_queue_init::<State>(&conn).context("reading Wayland globals")?;
    let qh = queue.handle();
    let manager: ExtDataControlManagerV1 = globals
        .bind(&qh, 1..=1, ())
        .context("KWin does not offer ext_data_control_manager_v1")?;
    let seat: WlSeat = globals.bind(&qh, 1..=9, ()).context("no wl_seat")?;
    let device = manager.get_data_device(&seat, &qh, ());
    let mut state = State::default();
    queue.roundtrip(&mut state).context("Wayland roundtrip")?;
    tracing::info!("clipboard ready");

    let (tx, rx) = mpsc::channel();
    let (wake_rd, wake_wr) = UnixStream::pair()?;
    wake_wr.set_nonblocking(true)?;
    let worker = Worker {
        conn,
        queue,
        state,
        manager,
        device,
    };
    thread::Builder::new()
        .name("clipboard".into())
        .spawn(move || worker.run(rx, wake_rd))?;
    Ok(Clipboard {
        tx,
        wake: std::sync::Arc::new(wake_wr),
    })
}

/// Builds each connection's CLIPRDR backend.
pub struct Factory {
    clipboard: Clipboard,
    events: Option<Events>,
}

impl Factory {
    pub fn new(clipboard: Clipboard) -> Self {
        Factory {
            clipboard,
            events: None,
        }
    }
}

impl ServerEventSender for Factory {
    fn set_sender(&mut self, sender: Events) {
        self.events = Some(sender);
    }
}

impl CliprdrBackendFactory for Factory {
    fn build_cliprdr_backend(&self) -> Box<dyn CliprdrBackend> {
        Box::new(Backend {
            clipboard: self.clipboard.clone(),
            events: self.events.clone(),
        })
    }
}

impl ironrdp_server::CliprdrServerFactory for Factory {}

pub struct Backend {
    clipboard: Clipboard,
    events: Option<Events>,
}

impl std::fmt::Debug for Backend {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("plsrdp clipboard backend")
    }
}

impl ironrdp_core::AsAny for Backend {
    fn as_any(&self) -> &dyn std::any::Any {
        self
    }
    fn as_any_mut(&mut self) -> &mut dyn std::any::Any {
        self
    }
}

impl CliprdrBackend for Backend {
    fn temporary_directory(&self) -> &str {
        "/nonexistent" // file transfer is not supported
    }

    fn client_capabilities(&self) -> ClipboardGeneralCapabilityFlags {
        ClipboardGeneralCapabilityFlags::USE_LONG_FORMAT_NAMES
    }

    fn on_ready(&mut self) {
        if let Some(e) = &self.events {
            self.clipboard.send(Cmd::Attach(e.clone()));
        }
    }

    fn on_request_format_list(&mut self) {
        self.on_ready();
    }

    fn on_process_negotiated_capabilities(&mut self, _: ClipboardGeneralCapabilityFlags) {}

    fn on_remote_copy(&mut self, formats: &[ClipboardFormat]) {
        let text = formats
            .iter()
            .any(|f| f.id() == ClipboardFormatId::CF_UNICODETEXT);
        if let Some(e) = &self.events {
            self.clipboard.send(Cmd::RemoteCopy {
                text,
                events: e.clone(),
            });
        }
    }

    fn on_format_data_request(&mut self, request: FormatDataRequest) {
        let Some(e) = &self.events else { return };
        if request.format == ClipboardFormatId::CF_UNICODETEXT {
            self.clipboard.send(Cmd::DataRequest(e.clone()));
        } else {
            send_data(e, None);
        }
    }

    fn on_format_data_response(&mut self, response: FormatDataResponse<'_>) {
        let text = (!response.is_error()).then(|| decode_unicode_text(response.data()));
        self.clipboard.send(Cmd::RemoteData(text));
    }

    fn on_file_contents_request(&mut self, _: FileContentsRequest) {}
    fn on_file_contents_response(&mut self, _: FileContentsResponse<'_>) {}
    fn on_lock(&mut self, _: LockDataId) {}
    fn on_unlock(&mut self, _: LockDataId) {}
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn unicode_text_round_trips() {
        let s = "héllo ✓ 𝄞";
        let r = FormatDataResponse::new_unicode_string(s);
        assert_eq!(decode_unicode_text(r.data()), s);
        assert_eq!(decode_unicode_text(&[]), "");
    }

    #[test]
    fn reads_are_capped() {
        let (rd, wr) = nix::unistd::pipe().unwrap();
        let mut w = std::fs::File::from(wr);
        w.write_all(&[b'x'; 100]).unwrap();
        drop(w);
        assert_eq!(read_limited(rd, 99, Duration::from_secs(1)), None);
        let (rd, wr) = nix::unistd::pipe().unwrap();
        let mut w = std::fs::File::from(wr);
        w.write_all(b"ok").unwrap();
        drop(w);
        assert_eq!(read_limited(rd, 99, Duration::from_secs(1)), Some(b"ok".to_vec()));
    }

    #[test]
    fn slow_owners_time_out() {
        let (rd, _wr) = nix::unistd::pipe().unwrap(); // never written, never closed
        assert_eq!(read_limited(rd, 99, Duration::from_millis(100)), None);
    }
}
