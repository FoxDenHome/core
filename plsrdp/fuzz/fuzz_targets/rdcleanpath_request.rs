//! The first message plsrdpd reads from an unauthenticated WebSocket: an RDCleanPath
//! request, parsed the way `gateway::read_request` does.
#![no_main]

use ironrdp_rdcleanpath::{DetectionResult, RDCleanPathPdu};
use libfuzzer_sys::fuzz_target;

/// Same bound as plsrdpd's gateway.
const MAX_REQUEST: usize = 16 * 1024;

fuzz_target!(|data: &[u8]| {
    if data.len() > MAX_REQUEST {
        return;
    }
    // Every prefix, as the gateway sees the request arrive in pieces.
    for end in [1, data.len() / 2, data.len()] {
        let _ = RDCleanPathPdu::detect(&data[..end.min(data.len())]);
    }
    if let DetectionResult::Detected { total_length, .. } = RDCleanPathPdu::detect(data)
        && total_length == data.len()
        && let Ok(pdu) = RDCleanPathPdu::from_der(data)
    {
        let _ = pdu.into_message();
    }
});
