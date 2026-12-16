//! The client's desktop scale factor from its GCC Client Core Data.
//!
//! ironrdp-server reads the MCS Connect Initial but hands the display handler only the
//! desktop size, so this watches the connection's first (plaintext: plsrdpd terminated
//! TLS) TPKT frames go by and picks the scale out of the Connect Initial.

use std::{
    pin::Pin,
    sync::{
        Arc,
        atomic::{AtomicU32, Ordering},
    },
    task::{Context, Poll},
};

use ironrdp_pdu::{mcs, x224::X224};
use tokio::io::{AsyncRead, AsyncWrite, ReadBuf};

/// The desktop scale factor (percent) the client wants: from its Core Data, then from its
/// latest display-control layout. 0 until (unless) it sent one.
#[derive(Clone, Default)]
pub struct ClientScale(Arc<AtomicU32>);

impl ClientScale {
    pub fn percent(&self) -> Option<u32> {
        Some(self.0.load(Ordering::Relaxed)).filter(|&p| p != 0)
    }

    pub fn set(&self, percent: u32) {
        self.0.store(percent, Ordering::Relaxed);
    }
}

/// Give up after this many frames or bytes: the Connect Initial is the second frame.
const MAX_FRAMES: usize = 4;
const MAX_BYTES: usize = 64 * 1024;

/// A stream that passes everything through and notes the client's scale on the way.
pub struct Sniff<S> {
    inner: S,
    buf: Vec<u8>,
    frames: usize,
    done: bool,
    scale: ClientScale,
}

impl<S> Sniff<S> {
    pub fn new(inner: S, scale: ClientScale) -> Self {
        Sniff {
            inner,
            buf: Vec::new(),
            frames: 0,
            done: false,
            scale,
        }
    }

    fn feed(&mut self, data: &[u8]) {
        if self.done {
            return;
        }
        self.buf.extend_from_slice(data);
        while self.buf.len() >= 4 {
            if self.buf[0] != 3 || self.frames >= MAX_FRAMES {
                self.finish();
                return;
            }
            let len = usize::from(u16::from_be_bytes([self.buf[2], self.buf[3]]));
            if self.buf.len() < len {
                break;
            }
            self.frames += 1;
            if let Some(percent) = connect_initial_scale(&self.buf[..len]) {
                if let Some(p) = percent {
                    self.scale.set(p);
                }
                self.finish();
                return;
            }
            self.buf.drain(..len.max(4));
        }
        if self.buf.len() > MAX_BYTES {
            self.finish();
        }
    }

    fn finish(&mut self) {
        self.done = true;
        self.buf = Vec::new();
    }
}

/// `Some(scale)` if `frame` is the MCS Connect Initial, where `scale` is the desktop scale
/// factor if the client sent one.
fn connect_initial_scale(frame: &[u8]) -> Option<Option<u32>> {
    let data: X224<ironrdp_pdu::x224::X224Data<'_>> = ironrdp_core::decode(frame).ok()?;
    let ci: mcs::ConnectInitial = ironrdp_core::decode(data.0.data.as_ref()).ok()?;
    Some(
        ci.conference_create_request
            .gcc_blocks()
            .core
            .optional_data
            .desktop_scale_factor,
    )
}

impl<S: AsyncRead + Unpin> AsyncRead for Sniff<S> {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<std::io::Result<()>> {
        let before = buf.filled().len();
        let r = Pin::new(&mut self.inner).poll_read(cx, buf);
        if let Poll::Ready(Ok(())) = r {
            self.feed(&buf.filled()[before..]);
        }
        r
    }
}

impl<S: AsyncWrite + Unpin> AsyncWrite for Sniff<S> {
    fn poll_write(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<std::io::Result<usize>> {
        Pin::new(&mut self.inner).poll_write(cx, buf)
    }
    fn poll_flush(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<std::io::Result<()>> {
        Pin::new(&mut self.inner).poll_flush(cx)
    }
    fn poll_shutdown(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<std::io::Result<()>> {
        Pin::new(&mut self.inner).poll_shutdown(cx)
    }
}

#[cfg(test)]
mod tests {
    use std::borrow::Cow;

    use ironrdp_pdu::{
        gcc::{
            ClientCoreData, ClientCoreOptionalData, ClientEarlyCapabilityFlags, ClientGccBlocks,
            ClientSecurityData, ColorDepth, ConnectionType, HighColorDepth, KeyboardType, RdpVersion,
            SecureAccessSequence, SupportedColorDepths,
        },
        nego::SecurityProtocol,
        x224::X224Data,
    };
    use tokio::io::AsyncReadExt as _;

    use super::*;

    fn connect_initial(scale: Option<u32>) -> Vec<u8> {
        let core = ClientCoreData {
            version: RdpVersion::V5_PLUS,
            desktop_width: 1280,
            desktop_height: 800,
            color_depth: ColorDepth::Bpp8,
            sec_access_sequence: SecureAccessSequence::Del,
            keyboard_layout: 0,
            client_build: 0,
            client_name: "test".into(),
            keyboard_type: KeyboardType::IbmEnhanced,
            keyboard_subtype: 0,
            keyboard_functional_keys_count: 12,
            ime_file_name: String::new(),
            // Every optional field before the scale must be there for it to be.
            optional_data: ClientCoreOptionalData {
                post_beta2_color_depth: Some(ColorDepth::Bpp8),
                client_product_id: Some(1),
                serial_number: Some(0),
                high_color_depth: Some(HighColorDepth::Bpp24),
                supported_color_depths: Some(SupportedColorDepths::BPP32),
                early_capability_flags: Some(ClientEarlyCapabilityFlags::empty()),
                dig_product_id: Some(String::new()),
                connection_type: Some(ConnectionType::NotUsed),
                server_selected_protocol: Some(SecurityProtocol::SSL),
                desktop_physical_width: scale.map(|_| 300),
                desktop_physical_height: scale.map(|_| 200),
                desktop_orientation: scale.map(|_| 0),
                desktop_scale_factor: scale,
                device_scale_factor: scale.map(|_| 100),
            },
        };
        let ci = mcs::ConnectInitial::with_gcc_blocks(ClientGccBlocks {
            core,
            security: ClientSecurityData::no_security(),
            network: None,
            cluster: None,
            monitor: None,
            message_channel: None,
            multi_transport_channel: None,
            monitor_extended: None,
        })
        .unwrap();
        let data = ironrdp_core::encode_vec(&ci).unwrap();
        ironrdp_core::encode_vec(&X224(X224Data {
            data: Cow::Owned(data),
        }))
        .unwrap()
    }

    /// Passes `wire` through a sniffer in small reads; returns what came out and the scale.
    async fn sniff(wire: Vec<u8>) -> (Vec<u8>, Option<u32>) {
        let scale = ClientScale::default();
        let (mut tx, rx) = tokio::io::duplex(7); // small chunks: frames arrive in pieces
        let writer = tokio::spawn(async move {
            tokio::io::AsyncWriteExt::write_all(&mut tx, &wire).await.unwrap();
        });
        let mut out = Vec::new();
        Sniff::new(rx, scale.clone()).read_to_end(&mut out).await.unwrap();
        writer.await.unwrap();
        (out, scale.percent())
    }

    // An X.224 Connection Request: TPKT, length 11, then a CR TPDU without cookie.
    const CR: [u8; 11] = [3, 0, 0, 11, 6, 0xe0, 0, 0, 0, 0, 0];

    #[tokio::test]
    async fn finds_the_scale_after_the_connection_request() {
        let mut wire = CR.to_vec();
        wire.extend(connect_initial(Some(200)));
        wire.extend([0x04, 0x80, 0x05, 1, 2, 3]); // then fast-path input, passed along
        let (out, scale) = sniff(wire.clone()).await;
        assert_eq!(out, wire);
        assert_eq!(scale, Some(200));
    }

    #[tokio::test]
    async fn no_scale_when_the_client_sends_none() {
        let mut wire = CR.to_vec();
        wire.extend(connect_initial(None));
        assert_eq!(sniff(wire).await.1, None);
    }
}
