// Copyright (C) 2026 Doridian
// SPDX-License-Identifier: AGPL-3.0-or-later
//! KVM session client for Tripp Lite NetCommander / Minicom Smart IP switches:
//! live video, keyboard and mouse.
//!
//! Transcribed from the firmware's Java client (2.2.1258.1.0, from a
//! B070-008-19-IP). Protocol notes: `research/notes/FINDINGS.md` §5.4.
//!
//! ```no_run
//! use std::time::Duration;
//! use netcmdr_session::{Session, SessionConfig, Event, Input};
//!
//! // Log in over HTTPS first (netcmdr-mgmt) to get a SESSIONID, then:
//! let cfg = SessionConfig::new("kvm.example.net", 900, "SESSIONID", "admin", 1);
//! let session = Session::connect(cfg)?;
//!
//! session.send_input(Input::MouseMove { x: 100, y: 100 })?;
//! while let Ok(event) = session.events.recv() {
//!     match event {
//!         Event::Frame(rect) => {
//!             let frame = session.frame().lock().unwrap();
//!             // frame.pixels is width * height u32s, each 0x00RRGGBB
//!             let _ = (rect, frame.width);
//!         }
//!         Event::Disconnected(reason) => { eprintln!("{reason}"); break }
//!         _ => {}
//!     }
//! }
//! # Ok::<(), netcmdr_session::Error>(())
//! ```
//!
//! Virtual media (the fourth channel) is not implemented.

pub mod align;
pub mod channel;
pub mod core;
pub mod input;
pub mod lzw;
#[cfg(not(target_arch = "wasm32"))]
pub mod session;
#[cfg(not(target_arch = "wasm32"))]
pub mod tcp;
pub mod time;
pub mod video;
pub mod ycbcr;

pub use align::{Aligner, Axis, Report as AlignReport, Step as AlignStep};
pub use channel::{Channel, Transport};
pub use core::{
    parse_mouse_mode, parse_servers, parse_video_settings, Event, Knob, Server, SessionConfig,
    SessionCore, VideoSettings,
};
pub use input::{Input, Modifiers, MouseButton};
#[cfg(not(target_arch = "wasm32"))]
pub use session::Session;
#[cfg(not(target_arch = "wasm32"))]
pub use tcp::{connect_stream, ShutdownHandle, Stream, TcpChannel};
pub use video::{Framebuffer, Noise, Rect, SharedFrame, VideoDecoder};

#[derive(Debug, thiserror::Error)]
pub enum Error {
    #[error("io error: {0}")]
    Io(#[from] std::io::Error),

    #[error("TLS error: {0}")]
    Tls(String),

    #[cfg(not(target_arch = "wasm32"))]
    #[error("OpenSSL error: {0}")]
    OpenSsl(#[from] openssl::error::ErrorStack),

    #[error("handshake failed: sent socket type {expected}, device echoed {got}")]
    Handshake { expected: i32, got: i32 },

    #[error("connection closed")]
    Closed,

    #[error("message claims a {0} byte payload")]
    OversizedMessage(usize),

    #[error("protocol error: {0}")]
    Proto(#[from] netcmdr_proto::Error),

    #[error("LZW stream error: {0}")]
    Lzw(&'static str),

    #[error("zlib error: {0}")]
    Inflate(String),

    #[error("video payload ended early")]
    ShortVideoPayload,

    #[error("bad video field: {0}")]
    BadVideoField(&'static str),

    #[error("unsupported pixel format {0}")]
    UnsupportedFormat(i16),

    #[error("unsupported compression method {0}")]
    UnsupportedCompression(i16),

    #[error("login refused: {0}")]
    LoginRefused(&'static str),

    #[error("device did not answer the login")]
    LoginTimeout,
}
