//! Adapts captured frames to `ironrdp_server`'s display traits.

use std::{
    sync::{Arc, atomic::Ordering},
    time::Duration,
};

use ironrdp_displaycontrol::pdu::DisplayControlMonitorLayout;
use ironrdp_server::{
    BitmapUpdate, DesktopSize, DisplayContext, DisplayUpdate, RdpServerDisplay, RdpServerDisplayUpdates,
    ServerResult,
};
use tokio::time::Instant;

use crate::{
    capture::{Frame, FrameRx},
    gfx::Active,
    output::{Resizer, sanitize, scale_from_percent},
    scale::ClientScale,
};

/// Upper bound on frames per second sent to one client.
pub const MIN_FRAME_INTERVAL: Duration = Duration::from_millis(33);

/// How long KWin may take to apply a new mode.
const RESIZE_TIMEOUT: Duration = Duration::from_secs(10);
/// How long to wait for the first frame of the new size after a resize.
const FIRST_FRAME_TIMEOUT: Duration = Duration::from_secs(5);

pub struct Display {
    frames: FrameRx,
    resizer: Option<Resizer>,
    h264: Active,
    scale: ClientScale,
}

impl Display {
    /// `h264` is set while frames go out over the graphics pipeline instead. `scale` is the
    /// connecting client's desktop scale factor.
    pub fn new(frames: FrameRx, resizer: Option<Resizer>, h264: Active, scale: ClientScale) -> Self {
        Display {
            frames,
            resizer,
            h264,
            scale,
        }
    }
}

/// Wait until frames of `size` arrive (or give up after `timeout`).
async fn wait_for_size(rx: &mut FrameRx, size: (u16, u16), timeout: Duration) {
    let _ = tokio::time::timeout(timeout, async {
        loop {
            if rx
                .borrow_and_update()
                .as_ref()
                .is_some_and(|f| (f.width, f.height) == size)
            {
                return;
            }
            if rx.changed().await.is_err() {
                return;
            }
        }
    })
    .await;
}

async fn current(rx: &mut FrameRx) -> anyhow::Result<Arc<Frame>> {
    loop {
        if let Some(f) = rx.borrow_and_update().clone() {
            return Ok(f);
        }
        rx.changed().await?;
    }
}

fn size_of(f: &Frame) -> DesktopSize {
    DesktopSize {
        width: f.width,
        height: f.height,
    }
}

#[async_trait::async_trait]
impl RdpServerDisplay for Display {
    async fn size(&mut self) -> DesktopSize {
        let mut rx = self.frames.clone();
        match current(&mut rx).await {
            Ok(f) => size_of(&f),
            Err(_) => DesktopSize {
                width: 1024,
                height: 768,
            },
        }
    }

    /// A (re)connecting client asks for its window size: resize the session to it, and
    /// scale it as the client's desktop is (100% if the client does not say).
    async fn request_initial_size(&mut self, client: DesktopSize) -> DesktopSize {
        let (w, h) = sanitize(u32::from(client.width), u32::from(client.height));
        let scale = scale_from_percent(self.scale.percent()).unwrap_or(1.0);
        if let Some(r) = self.resizer.clone() {
            tracing::info!(w, h, scale, "fitting the session to the client");
            match tokio::task::spawn_blocking(move || r.resize(w, h, Some(scale), RESIZE_TIMEOUT)).await {
                Ok(Ok(())) => {
                    let mut rx = self.frames.clone();
                    wait_for_size(&mut rx, (w as u16, h as u16), FIRST_FRAME_TIMEOUT).await;
                }
                Ok(Err(e)) => tracing::warn!("keeping the current size: {e:#}"),
                Err(e) => tracing::warn!("resize task failed: {e}"),
            }
        }
        self.size().await
    }

    /// Display-control layout from the client (window resized). Runs on the connection's
    /// task, so it only queues the resize.
    fn request_layout(&mut self, layout: DisplayControlMonitorLayout) {
        let monitors = layout.monitors();
        let Some(m) = monitors.iter().find(|m| m.is_primary()).or(monitors.first()) else {
            return;
        };
        let (w, h) = m.dimensions();
        let (w, h) = sanitize(w, h);
        // A layout without a scale keeps the current one. One with a scale is what the
        // client wants from now on, also for its next connection to this session.
        let scale = scale_from_percent(m.desktop_scale_factor());
        if scale.is_some()
            && let Some(p) = m.desktop_scale_factor()
        {
            self.scale.set(p);
        }
        match &self.resizer {
            Some(r) => {
                tracing::info!(w, h, ?scale, "client asked for a new size");
                if let Err(e) = r.request(w, h, scale) {
                    tracing::warn!("{e:#}");
                }
            }
            None => tracing::info!(w, h, "ignoring resize request: output resizing unavailable"),
        }
    }

    async fn updates(&mut self, _ctx: DisplayContext) -> ServerResult<Box<dyn RdpServerDisplayUpdates>> {
        Ok(self.stream().await)
    }
}

impl Display {
    async fn stream(&self) -> Box<dyn RdpServerDisplayUpdates> {
        let mut rx = self.frames.clone();
        // Make the newest frame count as unseen so a new client gets a full picture at once.
        rx.mark_changed();
        let size = current(&mut rx.clone()).await.map(|f| size_of(&f)).ok();
        Box::new(Updates {
            rx,
            h264: self.h264.clone(),
            size,
            pending: None,
            next_send: Instant::now(),
        })
    }
}

struct Updates {
    rx: FrameRx,
    h264: Active,
    size: Option<DesktopSize>,
    /// A frame held back while a resize is announced first.
    pending: Option<Arc<Frame>>,
    next_send: Instant,
}

fn bitmap(f: &Frame) -> Option<DisplayUpdate> {
    Some(DisplayUpdate::Bitmap(BitmapUpdate {
        x: 0,
        y: 0,
        width: f.width.try_into().ok()?,
        height: f.height.try_into().ok()?,
        format: f.format,
        data: f.data.clone(),
        stride: f.stride,
    }))
}

#[async_trait::async_trait]
impl RdpServerDisplayUpdates for Updates {
    // Cancel safety: the only awaits are the sleep and `changed()`, both cancel-safe; the
    // frame is taken with `borrow_and_update` only after them, in the same poll.
    async fn next_update(&mut self) -> ServerResult<Option<DisplayUpdate>> {
        if let Some(f) = self.pending.take() {
            return Ok(bitmap(&f));
        }
        loop {
            tokio::time::sleep_until(self.next_send).await;
            if self.rx.changed().await.is_err() {
                return Ok(None); // capture ended
            }
            let Some(frame) = self.rx.borrow_and_update().clone() else {
                continue;
            };
            if self.h264.load(Ordering::Acquire) {
                // Sent as H.264. The size stays as last announced, so falling back to
                // bitmaps announces the current one.
                continue;
            }
            self.next_send = Instant::now() + MIN_FRAME_INTERVAL;
            let size = size_of(&frame);
            if self.size != Some(size) {
                self.size = Some(size);
                self.pending = Some(frame);
                return Ok(Some(DisplayUpdate::Resize(size)));
            }
            return Ok(bitmap(&frame));
        }
    }
}

#[cfg(test)]
mod tests {
    use std::num::NonZeroUsize;

    use bytes::Bytes;
    use ironrdp_server::PixelFormat;
    use tokio::sync::watch;

    use super::*;

    fn frame(w: u16, h: u16, fill: u8) -> Option<Arc<Frame>> {
        let stride = usize::from(w) * 4;
        Some(Arc::new(Frame {
            width: w,
            height: h,
            stride: NonZeroUsize::new(stride).unwrap(),
            format: PixelFormat::BgrX32,
            data: Bytes::from(vec![fill; stride * usize::from(h)]),
        }))
    }

    async fn next(u: &mut Box<dyn RdpServerDisplayUpdates>) -> DisplayUpdate {
        tokio::time::timeout(Duration::from_secs(5), u.next_update())
            .await
            .unwrap()
            .unwrap()
            .unwrap()
    }

    #[tokio::test]
    async fn size_waits_for_first_frame() {
        let (tx, rx) = watch::channel(None);
        let mut d = Display::new(rx, None, Active::default(), ClientScale::default());
        let size = tokio::spawn(async move { d.size().await });
        tokio::task::yield_now().await;
        tx.send_replace(frame(640, 480, 1));
        let s = size.await.unwrap();
        assert_eq!((s.width, s.height), (640, 480));
    }

    #[tokio::test]
    async fn new_client_gets_current_frame_immediately() {
        let (_tx, rx) = watch::channel(frame(64, 32, 7));
        let mut u = Display::new(rx, None, Active::default(), ClientScale::default())
            .stream()
            .await;
        match next(&mut u).await {
            DisplayUpdate::Bitmap(b) => {
                assert_eq!((b.x, b.y, b.width.get(), b.height.get()), (0, 0, 64, 32));
                assert_eq!(b.stride.get(), 64 * 4);
                assert!(b.data.iter().all(|&v| v == 7));
            }
            other => panic!("expected a bitmap, got {other:?}"),
        }
    }

    #[tokio::test]
    async fn resize_is_announced_before_the_bitmap() {
        let (tx, rx) = watch::channel(frame(64, 32, 1));
        let mut u = Display::new(rx, None, Active::default(), ClientScale::default())
            .stream()
            .await;
        assert!(matches!(next(&mut u).await, DisplayUpdate::Bitmap(_)));
        tx.send_replace(frame(128, 64, 2));
        match next(&mut u).await {
            DisplayUpdate::Resize(s) => assert_eq!((s.width, s.height), (128, 64)),
            other => panic!("expected a resize, got {other:?}"),
        }
        match next(&mut u).await {
            DisplayUpdate::Bitmap(b) => assert_eq!((b.width.get(), b.height.get()), (128, 64)),
            other => panic!("expected a bitmap, got {other:?}"),
        }
    }

    #[tokio::test]
    async fn no_bitmaps_while_h264_is_active() {
        let (tx, rx) = watch::channel(frame(64, 32, 1));
        let h264 = Active::default();
        let mut u = Display::new(rx, None, h264.clone(), ClientScale::default())
            .stream()
            .await;
        assert!(matches!(next(&mut u).await, DisplayUpdate::Bitmap(_)));
        h264.store(true, Ordering::Release);
        tx.send_replace(frame(128, 64, 2));
        let quiet = tokio::time::timeout(Duration::from_millis(300), u.next_update()).await;
        assert!(quiet.is_err(), "sent an update while H.264 was active");
        // Back to bitmaps: the size that changed meanwhile is announced first.
        h264.store(false, Ordering::Release);
        tx.send_replace(frame(128, 64, 3));
        assert!(matches!(next(&mut u).await, DisplayUpdate::Resize(_)));
        assert!(matches!(next(&mut u).await, DisplayUpdate::Bitmap(_)));
    }

    #[tokio::test]
    async fn ends_when_capture_ends() {
        let (tx, rx) = watch::channel(frame(8, 8, 0));
        let mut u = Display::new(rx, None, Active::default(), ClientScale::default())
            .stream()
            .await;
        next(&mut u).await;
        drop(tx);
        let r = tokio::time::timeout(Duration::from_secs(5), u.next_update())
            .await
            .unwrap()
            .unwrap();
        assert!(r.is_none());
    }
}
