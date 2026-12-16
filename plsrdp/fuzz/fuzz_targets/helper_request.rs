//! What plsrdp-helper (root) reads from plsrdpd: one length-prefixed postcard frame,
//! then validation. Must never panic or allocate beyond the frame limit.
#![no_main]

use libfuzzer_sys::fuzz_target;
use plsrdp_ipc::{
    frame::read_frame_sync,
    helper::{HelperRequest, HelperResponse, MAX_FRAME},
};

fuzz_target!(|data: &[u8]| {
    let mut r = data;
    if let Ok(Some(req)) = read_frame_sync::<_, HelperRequest>(&mut r, MAX_FRAME) {
        let _ = req.validate();
    }
    // plsrdpd reads the reply the same way.
    let mut r = data;
    let _ = read_frame_sync::<_, HelperResponse>(&mut r, MAX_FRAME);
});
