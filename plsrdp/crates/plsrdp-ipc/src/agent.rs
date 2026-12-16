//! Messages between `plsrdpd` and the per-session `plsrdp-agent`.
//!
//! The agent connects to plsrdpd's registry socket (`SOCK_SEQPACKET`); plsrdpd identifies
//! it by the kernel-reported peer uid. One message per packet, postcard-encoded.

use serde::{Deserialize, Serialize};

pub use crate::helper::Secret;

/// Upper bound for one daemon↔agent packet.
pub const MAX_PACKET: usize = 4096;
/// Bumped on incompatible changes; plsrdpd refuses agents speaking another version.
pub const PROTOCOL_VERSION: u32 = 1;
/// Default path of plsrdpd's agent registry socket.
pub const DEFAULT_REGISTRY_SOCKET: &str = "/run/plsrdp/agent.sock";

#[derive(Debug, Clone, Serialize, Deserialize)]
pub enum AgentToDaemon {
    /// First packet after connecting.
    Hello { version: u32 },
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub enum DaemonToAgent {
    /// Sent with exactly one fd: the agent's end of a new RDP connection. plsrdpd writes
    /// the client's X.224 Connection Request on it next. The client must log in with the
    /// session user's name and `password`: the one-time token it connected with (web
    /// clients), or the separate password its redirection carried (native clients).
    Connection { password: Secret, client: String },
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn largest_connection_message_fits() {
        let m = DaemonToAgent::Connection {
            password: Secret("t".repeat(128)),
            client: "c".repeat(256),
        };
        assert!(postcard::to_stdvec(&m).unwrap().len() <= MAX_PACKET);
    }
}
