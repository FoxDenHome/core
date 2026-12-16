//! Client side of the daemon↔helper protocol.

use std::{path::Path, time::Duration};

use plsrdp_ipc::helper::{HelperRequest, HelperResponse, MAX_FRAME};
use tokio::net::UnixStream;

/// PAM can be slow (failure delays, network auth); keep this generous.
const TIMEOUT: Duration = Duration::from_secs(60);

pub async fn call(socket: &Path, req: &HelperRequest) -> anyhow::Result<HelperResponse> {
    tokio::time::timeout(TIMEOUT, async {
        let mut s = UnixStream::connect(socket).await?;
        plsrdp_ipc::write_frame(&mut s, req, MAX_FRAME).await?;
        plsrdp_ipc::read_frame(&mut s, MAX_FRAME)
            .await?
            .ok_or_else(|| anyhow::anyhow!("helper closed the connection without replying"))
    })
    .await
    .map_err(|_| anyhow::anyhow!("helper did not reply within {TIMEOUT:?}"))?
}
