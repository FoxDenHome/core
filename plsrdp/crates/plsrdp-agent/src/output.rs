//! Resizing the session's virtual output (docs/spikes/S3.md) through KWin's
//! `kde_output_management_v2`: add a custom mode of the wanted size, then make it current.
//!
//! The Rust crate's copy of this protocol predates custom modes (v18), so the bindings
//! are generated from KWin's XML, vendored in `protocols/` from plasma-wayland-protocols
//! 1.23.0 (nixpkgs, KWin 6.8). Runs on its own thread with its own Wayland connection.

use std::{
    collections::HashMap,
    sync::{
        Arc,
        atomic::{AtomicI32, AtomicU64, Ordering},
        mpsc,
    },
    thread,
    time::Duration,
};

use anyhow::{Context, bail};
use wayland_client::{
    Connection, Dispatch, EventQueue, Proxy, QueueHandle,
    backend::ObjectId,
    event_created_child,
    globals::{GlobalListContents, registry_queue_init},
    protocol::wl_registry::WlRegistry,
};

/// Generated bindings; the layout follows wayland-protocols-plasma's protocol macro.
#[allow(dead_code, non_camel_case_types, unused_unsafe, unused_variables)]
#[allow(non_upper_case_globals, non_snake_case, unused_imports)]
#[allow(missing_docs, clippy::all)]
pub mod device {
    use wayland_client;
    use wayland_client::protocol::*;

    pub mod __interfaces {
        use wayland_client::protocol::__interfaces::*;
        wayland_scanner::generate_interfaces!("protocols/kde-output-device-v2.xml");
    }
    use self::__interfaces::*;

    wayland_scanner::generate_client_code!("protocols/kde-output-device-v2.xml");
}

#[allow(dead_code, non_camel_case_types, unused_unsafe, unused_variables)]
#[allow(non_upper_case_globals, non_snake_case, unused_imports)]
#[allow(missing_docs, clippy::all)]
pub mod management {
    use super::device::*;
    use wayland_client;
    use wayland_client::protocol::*;

    pub mod __interfaces {
        use super::super::device::__interfaces::*;
        use wayland_client::protocol::__interfaces::*;
        wayland_scanner::generate_interfaces!("protocols/kde-output-management-v2.xml");
    }
    use self::__interfaces::*;

    wayland_scanner::generate_client_code!("protocols/kde-output-management-v2.xml");
}

use device::{
    kde_output_device_mode_v2::{self, KdeOutputDeviceModeV2},
    kde_output_device_registry_v2::{self, KdeOutputDeviceRegistryV2},
    kde_output_device_v2::{self, KdeOutputDeviceV2},
};
use management::{
    kde_mode_list_v2::KdeModeListV2,
    kde_output_configuration_v2::{self, KdeOutputConfigurationV2},
    kde_output_management_v2::KdeOutputManagementV2,
};

/// `set_custom_modes` and `create_mode_list` need version 18.
const MIN_MANAGEMENT_VERSION: u32 = 18;
const REFRESH_MHZ: u32 = 60_000;
pub const MIN_SIZE: u32 = 200;
pub const MAX_SIZE: u32 = 8192;

/// The output size for a requested one: clamped to 200..=8192 (the range ironrdp's
/// acceptor honours at connect), width rounded down to the 8-pixel character cell CVT
/// timings are made of (KWin would otherwise round it itself). Rounding down matters: a
/// client whose window is a little larger than the desktop shows a strip; one whose window
/// is smaller cannot draw the frames at all.
pub fn sanitize(w: u32, h: u32) -> (u32, u32) {
    (w.clamp(MIN_SIZE, MAX_SIZE) & !7, h.clamp(MIN_SIZE, MAX_SIZE))
}

#[derive(Default)]
struct ModeInfo {
    size: (i32, i32),
    removed: bool,
}

#[derive(Default)]
struct DeviceInfo {
    modes: Vec<KdeOutputDeviceModeV2>,
    current: Option<ObjectId>,
    scale: f64,
    name: String,
    position: (i32, i32),
}

#[derive(Default)]
struct State {
    devices: HashMap<ObjectId, (KdeOutputDeviceV2, DeviceInfo)>,
    modes: HashMap<ObjectId, ModeInfo>,
    applied: Option<Result<(), String>>,
}

impl Dispatch<WlRegistry, GlobalListContents> for State {
    fn event(
        _: &mut Self,
        registry: &WlRegistry,
        event: <WlRegistry as Proxy>::Event,
        _: &GlobalListContents,
        _: &Connection,
        qh: &QueueHandle<Self>,
    ) {
        // An output added later (a seat session's virtual output), on KWin versions that
        // announce devices as globals.
        if let wayland_client::protocol::wl_registry::Event::Global {
            name,
            interface,
            version,
        } = event
            && interface == KdeOutputDeviceV2::interface().name
        {
            let _: KdeOutputDeviceV2 = registry.bind(name, version.min(26), qh, ());
        }
    }
}

impl Dispatch<KdeOutputDeviceRegistryV2, ()> for State {
    fn event(
        state: &mut Self,
        _: &KdeOutputDeviceRegistryV2,
        event: kde_output_device_registry_v2::Event,
        _: &(),
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
        if let kde_output_device_registry_v2::Event::Output { output } = event {
            state.devices.insert(output.id(), (output, DeviceInfo::default()));
        }
    }

    event_created_child!(State, KdeOutputDeviceRegistryV2, [
        kde_output_device_registry_v2::EVT_OUTPUT_OPCODE => (KdeOutputDeviceV2, ()),
    ]);
}

impl Dispatch<KdeOutputDeviceV2, ()> for State {
    fn event(
        state: &mut Self,
        dev: &KdeOutputDeviceV2,
        event: kde_output_device_v2::Event,
        _: &(),
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
        let entry = state
            .devices
            .entry(dev.id())
            .or_insert_with(|| (dev.clone(), DeviceInfo::default()));
        match event {
            kde_output_device_v2::Event::Mode { mode } => {
                state.modes.insert(mode.id(), ModeInfo::default());
                entry.1.modes.push(mode);
            }
            kde_output_device_v2::Event::CurrentMode { mode } => entry.1.current = Some(mode.id()),
            kde_output_device_v2::Event::Scale { factor } => entry.1.scale = factor,
            kde_output_device_v2::Event::Name { name } => entry.1.name = name,
            kde_output_device_v2::Event::Geometry { x, y, .. } => entry.1.position = (x, y),
            kde_output_device_v2::Event::Removed => {
                state.devices.remove(&dev.id());
            }
            _ => {}
        }
    }

    event_created_child!(State, KdeOutputDeviceV2, [
        kde_output_device_v2::EVT_MODE_OPCODE => (KdeOutputDeviceModeV2, ()),
    ]);
}

impl Dispatch<KdeOutputDeviceModeV2, ()> for State {
    fn event(
        state: &mut Self,
        mode: &KdeOutputDeviceModeV2,
        event: kde_output_device_mode_v2::Event,
        _: &(),
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
        let info = state.modes.entry(mode.id()).or_default();
        match event {
            kde_output_device_mode_v2::Event::Size { width, height } => info.size = (width, height),
            kde_output_device_mode_v2::Event::Removed => info.removed = true,
            _ => {}
        }
    }
}

impl Dispatch<KdeOutputManagementV2, ()> for State {
    fn event(
        _: &mut Self,
        _: &KdeOutputManagementV2,
        _: <KdeOutputManagementV2 as Proxy>::Event,
        _: &(),
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
    }
}

impl Dispatch<KdeModeListV2, ()> for State {
    fn event(
        _: &mut Self,
        _: &KdeModeListV2,
        _: <KdeModeListV2 as Proxy>::Event,
        _: &(),
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
    }
}

impl Dispatch<KdeOutputConfigurationV2, ()> for State {
    fn event(
        state: &mut Self,
        _: &KdeOutputConfigurationV2,
        event: kde_output_configuration_v2::Event,
        _: &(),
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
        match event {
            kde_output_configuration_v2::Event::Applied => state.applied = Some(Ok(())),
            kde_output_configuration_v2::Event::Failed => {
                if state.applied.is_none() {
                    state.applied = Some(Err("KWin refused the output configuration".into()));
                }
            }
            kde_output_configuration_v2::Event::FailureReason { reason } => {
                state.applied = Some(Err(format!("KWin refused the output configuration: {reason}")))
            }
        }
    }
}

/// The output, the live mode of the wanted size if any, the current size and scale.
type Found = (KdeOutputDeviceV2, Option<KdeOutputDeviceModeV2>, (i32, i32), f64);

struct Output {
    queue: EventQueue<State>,
    state: State,
    management: KdeOutputManagementV2,
    /// The output to manage by name, when the session has others (a seat session's
    /// virtual output next to the monitors); `None`: the only one.
    only: Option<&'static str>,
}

impl Output {
    fn connect(only: Option<&'static str>) -> anyhow::Result<Self> {
        let conn = Connection::connect_to_env().context("connecting to the Wayland compositor")?;
        let (globals, queue) = registry_queue_init::<State>(&conn).context("reading Wayland globals")?;
        let qh = queue.handle();
        let management: KdeOutputManagementV2 = globals
            .bind(&qh, MIN_MANAGEMENT_VERSION..=22, ())
            .context("KWin does not offer kde_output_management_v2 version 18+")?;
        // Output devices are globals on older KWin and come from a registry on newer.
        let mut found = false;
        for g in globals.contents().clone_list() {
            if g.interface == KdeOutputDeviceV2::interface().name {
                let _: KdeOutputDeviceV2 = globals.registry().bind(g.name, g.version.min(26), &qh, ());
                found = true;
            }
        }
        if !found {
            let _: KdeOutputDeviceRegistryV2 = globals
                .bind(&qh, 21..=26, ())
                .context("KWin offers neither kde_output_device_v2 nor its registry")?;
        }
        let mut out = Output {
            queue,
            state: State::default(),
            management,
            only,
        };
        out.roundtrip()?;
        out.roundtrip()?; // devices announced by the registry send their modes on the next one
        Ok(out)
    }

    /// The managed output, if there is exactly one that qualifies.
    fn device(&self) -> anyhow::Result<&(KdeOutputDeviceV2, DeviceInfo)> {
        let mut devices = self
            .state
            .devices
            .values()
            .filter(|(_, i)| self.only.is_none_or(|n| i.name == n));
        let Some(found) = devices.next() else {
            match self.only {
                Some(n) => bail!("KWin has no output {n}"),
                None => bail!("KWin announced no output device"),
            }
        };
        if devices.next().is_some() {
            bail!("more than one output; plsrdp sessions have exactly one");
        }
        Ok(found)
    }

    /// The output's scale as last announced, 1 if unknown.
    fn scale(&self) -> f64 {
        match self.device() {
            Ok((_, info)) if info.scale > 0.0 => info.scale,
            _ => 1.0,
        }
    }

    fn position(&self) -> (i32, i32) {
        self.device().map_or((0, 0), |(_, i)| i.position)
    }

    fn roundtrip(&mut self) -> anyhow::Result<()> {
        self.queue
            .roundtrip(&mut self.state)
            .context("Wayland roundtrip")?;
        Ok(())
    }

    /// The managed output and the live mode of the given size, if any.
    fn find(&self, size: (i32, i32)) -> anyhow::Result<Found> {
        let (dev, info) = self.device()?;
        let live = |m: &&KdeOutputDeviceModeV2| self.state.modes.get(&m.id()).is_some_and(|i| !i.removed);
        let mode = info
            .modes
            .iter()
            .filter(live)
            .find(|m| self.state.modes[&m.id()].size == size)
            .cloned();
        let current = info
            .current
            .as_ref()
            .and_then(|c| self.state.modes.get(c))
            .map_or((0, 0), |i| i.size);
        // A device that never sent its scale has scale 1.
        let scale = if info.scale > 0.0 { info.scale } else { 1.0 };
        Ok((dev.clone(), mode, current, scale))
    }

    fn apply(&mut self, configure: impl FnOnce(&KdeOutputConfigurationV2)) -> anyhow::Result<()> {
        let qh = self.queue.handle();
        let config = self.management.create_configuration(&qh, ());
        configure(&config);
        config.apply();
        self.state.applied = None;
        while self.state.applied.is_none() {
            self.queue
                .blocking_dispatch(&mut self.state)
                .context("Wayland dispatch")?;
        }
        config.destroy();
        let r = self.state.applied.take().unwrap_or(Ok(()));
        self.roundtrip()?; // collect the device's updated modes
        r.map_err(anyhow::Error::msg)
    }

    /// Switch to a `w`x`h` mode and, if given, the scale factor.
    fn resize(&mut self, w: u32, h: u32, scale: Option<f64>) -> anyhow::Result<()> {
        self.roundtrip()?;
        let want = (w as i32, h as i32);
        let (dev, mode, current, current_scale) = self.find(want)?;
        let scale = scale.filter(|s| (s - current_scale).abs() > 0.001);
        if current == want {
            return match scale {
                Some(s) => self.apply(|c| c.scale(&dev, s)).context("setting the scale"),
                None => Ok(()),
            };
        }
        let mode = match mode {
            Some(m) => m,
            None => {
                // Replace the custom mode list with the new size, keeping the current one
                // so the output is never left without its active mode.
                let list = self.management.create_mode_list(&self.queue.handle(), ());
                let mut sizes = vec![want];
                if current.0 > 0 && current != want {
                    sizes.push(current);
                }
                for (sw, sh) in sizes {
                    list.set_resolution(sw as u32, sh as u32);
                    list.set_refresh_rate(REFRESH_MHZ);
                    list.add_mode();
                }
                let r = self.apply(|c| c.set_custom_modes(&dev, &list));
                list.destroy();
                r.context("adding the custom mode")?;
                match self.find(want)?.1 {
                    Some(m) => m,
                    None => {
                        let have: Vec<_> = self
                            .state
                            .modes
                            .values()
                            .filter(|i| !i.removed)
                            .map(|i| i.size)
                            .collect();
                        bail!("KWin did not create a {w}x{h} mode; it has {have:?}");
                    }
                }
            }
        };
        // Mode and scale in one configuration: Plasma lays out the desktop only once.
        self.apply(|c| {
            c.mode(&dev, &mode);
            if let Some(s) = scale {
                c.scale(&dev, s);
            }
        })
        .context("switching mode")
    }
}

type Request = ((u32, u32, Option<f64>), mpsc::Sender<anyhow::Result<()>>);

/// The output's current scale, for turning RDP's device pixels into the compositor's
/// logical coordinates. 1 until the output thread reads it from KWin.
#[derive(Clone)]
pub struct OutputScale(Arc<(AtomicU64, AtomicI32, AtomicI32)>);

impl Default for OutputScale {
    fn default() -> Self {
        OutputScale(Arc::new((
            AtomicU64::new(1.0f64.to_bits()),
            AtomicI32::new(0),
            AtomicI32::new(0),
        )))
    }
}

impl OutputScale {
    pub fn get(&self) -> f64 {
        f64::from_bits(self.0.0.load(Ordering::Relaxed))
    }

    fn set(&self, scale: f64) {
        self.0.0.store(scale.to_bits(), Ordering::Relaxed);
    }

    /// Where the output is in the compositor's (logical) coordinates: a seat session's
    /// virtual output sits next to the monitors.
    pub fn origin(&self) -> (f64, f64) {
        (
            f64::from(self.0.1.load(Ordering::Relaxed)),
            f64::from(self.0.2.load(Ordering::Relaxed)),
        )
    }

    fn set_origin(&self, (x, y): (i32, i32)) {
        self.0.1.store(x, Ordering::Relaxed);
        self.0.2.store(y, Ordering::Relaxed);
    }
}

/// How often the output thread looks for changes made outside plsrdp (the user setting a
/// scale in System Settings).
const POLL_INTERVAL: Duration = Duration::from_secs(1);

/// The output scale for an RDP desktop scale factor (percent), if it is one: the protocol
/// says to ignore values outside 100..=500 (MS-RDPBCGR 2.2.1.3.2).
pub fn scale_from_percent(percent: Option<u32>) -> Option<f64> {
    percent
        .filter(|p| (100..=500).contains(p))
        .map(|p| f64::from(p) / 100.0)
}

/// Handle to the output thread.
#[derive(Clone)]
pub struct Resizer {
    tx: mpsc::Sender<Request>,
}

impl Resizer {
    /// Resize (and, given a scale, rescale) the output, blocking until KWin applied it (or
    /// `timeout`).
    pub fn resize(&self, w: u32, h: u32, scale: Option<f64>, timeout: Duration) -> anyhow::Result<()> {
        let (tx, rx) = mpsc::channel();
        self.tx
            .send(((w, h, scale), tx))
            .map_err(|_| anyhow::anyhow!("output thread is gone"))?;
        rx.recv_timeout(timeout)
            .map_err(|_| anyhow::anyhow!("resizing to {w}x{h} timed out"))?
    }

    /// Queue a resize without waiting for it. Requests apply in order; the output thread
    /// logs how each went.
    pub fn request(&self, w: u32, h: u32, scale: Option<f64>) -> anyhow::Result<()> {
        let (tx, _) = mpsc::channel();
        self.tx
            .send(((w, h, scale), tx))
            .map_err(|_| anyhow::anyhow!("output thread is gone"))
    }
}

/// Connect to KWin and start the output thread. `on_resized` runs after each successful
/// resize (the capture uses it to ask for frames of the new size); `current` follows the
/// output's scale, whoever changes it.
pub fn start(
    on_resized: impl Fn(u32, u32) + Send + 'static,
    current: OutputScale,
    only: Option<&'static str>,
) -> anyhow::Result<Resizer> {
    let mut out = Output::connect(only)?;
    current.set(out.scale());
    current.set_origin(out.position());
    let (tx, rx) = mpsc::channel::<Request>();
    thread::Builder::new().name("output".into()).spawn(move || {
        loop {
            match rx.recv_timeout(POLL_INTERVAL) {
                Ok(((w, h, scale), reply)) => {
                    // Twice: an output added since (a seat session's virtual output) sends
                    // its name and modes on the roundtrip after its announcement.
                    let r = out
                        .roundtrip()
                        .and_then(|()| out.roundtrip())
                        .and_then(|()| out.resize(w, h, scale));
                    match &r {
                        Ok(()) => {
                            tracing::info!(w, h, ?scale, "output resized");
                            on_resized(w, h);
                        }
                        Err(e) => tracing::warn!(w, h, ?scale, "resizing the output failed: {e:#}"),
                    }
                    let _ = reply.send(r);
                }
                Err(mpsc::RecvTimeoutError::Timeout) => {
                    if let Err(e) = out.roundtrip() {
                        tracing::warn!("output thread stops: {e:#}");
                        return;
                    }
                }
                Err(mpsc::RecvTimeoutError::Disconnected) => return,
            }
            let scale = out.scale();
            if scale != current.get() {
                tracing::info!(scale, "output scale changed");
                current.set(scale);
            }
            let origin = out.position();
            if (f64::from(origin.0), f64::from(origin.1)) != current.origin() {
                tracing::info!(?origin, "output moved");
                current.set_origin(origin);
            }
        }
    })?;
    Ok(Resizer { tx })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn sizes_are_sanitized() {
        assert_eq!(sanitize(1600, 901), (1600, 901));
        assert_eq!(sanitize(1023, 701), (1016, 701));
        assert_eq!(sanitize(10, 100_000), (200, 8192));
    }

    #[test]
    fn scale_factors() {
        assert_eq!(scale_from_percent(Some(200)), Some(2.0));
        assert_eq!(scale_from_percent(Some(125)), Some(1.25));
        assert_eq!(scale_from_percent(Some(99)), None);
        assert_eq!(scale_from_percent(Some(501)), None);
        assert_eq!(scale_from_percent(None), None);
    }
}
