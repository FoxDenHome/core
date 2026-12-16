//! Registry packets between plsrdpd and session agents: one postcard message per
//! SOCK_SEQPACKET packet of at most MAX_PACKET bytes, in either direction.
#![no_main]

use libfuzzer_sys::fuzz_target;
use plsrdp_ipc::agent::{AgentToDaemon, DaemonToAgent, MAX_PACKET};

fuzz_target!(|data: &[u8]| {
    let packet = &data[..data.len().min(MAX_PACKET)];
    let _ = postcard::from_bytes::<AgentToDaemon>(packet);
    let _ = postcard::from_bytes::<DaemonToAgent>(packet);
});
