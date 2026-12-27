//! IPC between `plsrdpd`, `plsrdp-helper` and `plsrdp-agent`.
//!
//! Daemon↔helper messages are frames on a stream socket: a little-endian `u32` length
//! followed by that many bytes of postcard-encoded payload. Daemon↔agent messages are
//! single `SOCK_SEQPACKET` packets that can carry file descriptors. Lengths are checked
//! against a per-channel limit before any allocation, so a peer cannot make us allocate
//! unbounded memory.

#[cfg(feature = "tokio")]
pub mod agent;
pub mod frame;
pub mod helper;
pub mod oauth;
#[cfg(feature = "tokio")]
pub mod seqpacket;

pub use frame::{FrameError, read_frame_sync, write_frame_sync};
#[cfg(feature = "tokio")]
pub use frame::{read_frame, write_frame};
