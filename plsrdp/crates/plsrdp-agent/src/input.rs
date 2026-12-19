//! Input injection through KWin's `org_kde_kwin_fake_input` (docs/spikes/S2.md).
//!
//! RDP input arrives on the server's thread; it is translated to evdev codes there and
//! sent over a channel to a dedicated thread that owns its own Wayland connection.

use std::{collections::HashSet, sync::mpsc, thread};

use anyhow::Context;
use ironrdp_server::{KeyboardEvent, MouseButton, MouseEvent, RdpServerInputHandler};
use wayland_client::{
    Connection, Dispatch, QueueHandle,
    globals::{GlobalListContents, registry_queue_init},
    protocol::wl_registry::WlRegistry,
};
use wayland_protocols_plasma::fake_input::client::org_kde_kwin_fake_input::OrgKdeKwinFakeInput;

use crate::output::OutputScale;

// linux/input-event-codes.h
const BTN_LEFT: u32 = 0x110;
const BTN_RIGHT: u32 = 0x111;
const BTN_MIDDLE: u32 = 0x112;
const BTN_SIDE: u32 = 0x113;
const BTN_EXTRA: u32 = 0x114;
const KEY_PAUSE: u32 = 119;
// wl_pointer.axis
const AXIS_VERTICAL: u32 = 0;
const AXIS_HORIZONTAL: u32 = 1;
/// One RDP wheel notch is 120 units; one libinput wheel click is 15 axis units.
const WHEEL_UNITS_PER_AXIS_UNIT: f64 = 120.0 / 15.0;

#[derive(Debug, Clone, Copy, PartialEq)]
pub enum Cmd {
    Key { code: u32, pressed: bool },
    Button { code: u32, pressed: bool },
    MoveAbs { x: f64, y: f64 },
    MoveRel { dx: f64, dy: f64 },
    Axis { axis: u32, value: f64 },
}

/// Map an RDP (PC/AT scan code set 1) key to a Linux evdev key code.
pub fn evdev_key(code: u8, extended: bool) -> Option<u32> {
    let k = if !extended {
        match code {
            // ESC (1) .. KPDOT (83) coincide with evdev, as do 102ND, F11 and F12.
            0x01..=0x53 | 0x56..=0x58 => u32::from(code),
            0x54 => 99,                                  // Alt+PrintScreen = SYSRQ
            0x59 => 117,                                 // KPEQUAL
            0x64..=0x6e => 183 + u32::from(code - 0x64), // F13..F23
            0x76 => 194,                                 // F24
            0x70 => 93,                                  // KATAKANAHIRAGANA
            0x73 => 89,                                  // RO
            0x79 => 92,                                  // HENKAN
            0x7b => 94,                                  // MUHENKAN
            0x7d => 124,                                 // YEN
            0x7e => 121,                                 // KPCOMMA
            _ => return None,
        }
    } else {
        match code {
            0x1c => 96,  // KPENTER
            0x1d => 97,  // RIGHTCTRL
            0x35 => 98,  // KPSLASH
            0x37 => 99,  // PRINT (SYSRQ)
            0x38 => 100, // RIGHTALT
            0x46 => 119, // Ctrl+Break = PAUSE
            0x47 => 102, // HOME
            0x48 => 103, // UP
            0x49 => 104, // PAGEUP
            0x4b => 105, // LEFT
            0x4d => 106, // RIGHT
            0x4f => 107, // END
            0x50 => 108, // DOWN
            0x51 => 109, // PAGEDOWN
            0x52 => 110, // INSERT
            0x53 => 111, // DELETE
            0x5b => 125, // LEFTMETA
            0x5c => 126, // RIGHTMETA
            0x5d => 127, // COMPOSE (menu)
            0x5e => 116, // POWER
            0x5f => 142, // SLEEP
            0x63 => 143, // WAKEUP
            0x10 => 165, // PREVIOUSSONG
            0x19 => 163, // NEXTSONG
            0x20 => 113, // MUTE
            0x21 => 140, // CALC
            0x22 => 164, // PLAYPAUSE
            0x24 => 166, // STOPCD
            0x2e => 114, // VOLUMEDOWN
            0x30 => 115, // VOLUMEUP
            0x32 => 172, // HOMEPAGE
            0x65 => 217, // SEARCH
            0x66 => 156, // BOOKMARKS
            0x67 => 173, // REFRESH
            0x68 => 128, // STOP
            0x69 => 159, // FORWARD
            0x6a => 158, // BACK
            0x6c => 155, // MAIL
            _ => return None,
        }
    };
    Some(k)
}

fn evdev_button(b: MouseButton) -> Option<u32> {
    Some(match b {
        MouseButton::Left => BTN_LEFT,
        MouseButton::Right => BTN_RIGHT,
        MouseButton::Middle => BTN_MIDDLE,
        MouseButton::X1 => BTN_SIDE,
        MouseButton::X2 => BTN_EXTRA,
        _ => return None,
    })
}

/// Translate one RDP mouse event. A button event carries where it happened, so the
/// pointer moves there first.
pub fn mouse_cmds(e: &MouseEvent) -> Vec<Cmd> {
    match *e {
        MouseEvent::Move { x, y } => vec![Cmd::MoveAbs {
            x: f64::from(x),
            y: f64::from(y),
        }],
        MouseEvent::RelMove { x, y } => vec![Cmd::MoveRel {
            dx: f64::from(x),
            dy: f64::from(y),
        }],
        MouseEvent::Button {
            x,
            y,
            button,
            pressed,
        } => evdev_button(button).map_or_else(Vec::new, |code| {
            vec![
                Cmd::MoveAbs {
                    x: f64::from(x),
                    y: f64::from(y),
                },
                Cmd::Button { code, pressed },
            ]
        }),
        MouseEvent::ButtonRel {
            x,
            y,
            button,
            pressed,
        } => evdev_button(button).map_or_else(Vec::new, |code| {
            let mut v = Vec::with_capacity(2);
            if x != 0 || y != 0 {
                v.push(Cmd::MoveRel {
                    dx: f64::from(x),
                    dy: f64::from(y),
                });
            }
            v.push(Cmd::Button { code, pressed });
            v
        }),
        // RDP: positive is away from the user (up); Wayland: positive scrolls down.
        MouseEvent::VerticalScroll { value } => vec![Cmd::Axis {
            axis: AXIS_VERTICAL,
            value: -f64::from(value) / WHEEL_UNITS_PER_AXIS_UNIT,
        }],
        // RDP and Wayland: positive is to the right.
        MouseEvent::HorizontalScroll { value } => vec![Cmd::Axis {
            axis: AXIS_HORIZONTAL,
            value: f64::from(value) / WHEEL_UNITS_PER_AXIS_UNIT,
        }],
        MouseEvent::Scroll { y, .. } if y != 0 => vec![Cmd::Axis {
            axis: AXIS_VERTICAL,
            value: -f64::from(y) / WHEEL_UNITS_PER_AXIS_UNIT,
        }],
        MouseEvent::Scroll { x, .. } => vec![Cmd::Axis {
            axis: AXIS_HORIZONTAL,
            value: f64::from(x) / WHEEL_UNITS_PER_AXIS_UNIT,
        }],
        _ => Vec::new(),
    }
}

/// The input handler of one RDP connection. Releases whatever it still holds pressed
/// when the connection ends, so a dropped client cannot leave a key stuck.
pub struct Forwarder {
    tx: mpsc::Sender<Cmd>,
    held_keys: HashSet<u32>,
    held_buttons: HashSet<u32>,
    /// Pause arrives as an extended1 0x1D followed by a plain 0x45 (Num Lock's code):
    /// the press or release state whose 0x45 is part of a Pause.
    pause_tail: Option<bool>,
}

impl Forwarder {
    pub fn new(tx: mpsc::Sender<Cmd>) -> Self {
        Forwarder {
            tx,
            held_keys: HashSet::new(),
            held_buttons: HashSet::new(),
            pause_tail: None,
        }
    }

    fn send(&mut self, c: Cmd) {
        match c {
            Cmd::Key { code, pressed } => track(&mut self.held_keys, code, pressed),
            Cmd::Button { code, pressed } => track(&mut self.held_buttons, code, pressed),
            _ => {}
        }
        let _ = self.tx.send(c);
    }
}

fn track(set: &mut HashSet<u32>, code: u32, pressed: bool) {
    if pressed {
        set.insert(code);
    } else {
        set.remove(&code);
    }
}

impl Drop for Forwarder {
    fn drop(&mut self) {
        for code in self.held_keys.drain() {
            let _ = self.tx.send(Cmd::Key { code, pressed: false });
        }
        for code in self.held_buttons.drain() {
            let _ = self.tx.send(Cmd::Button { code, pressed: false });
        }
    }
}

impl RdpServerInputHandler for Forwarder {
    fn keyboard(&mut self, event: KeyboardEvent) {
        let (code, extended, extended1, pressed) = match event {
            KeyboardEvent::Pressed {
                code,
                extended,
                extended1,
            } => (code, extended, extended1, true),
            KeyboardEvent::Released {
                code,
                extended,
                extended1,
            } => (code, extended, extended1, false),
            // The web client sends scan codes; Unicode input would need a keymap of our own.
            KeyboardEvent::UnicodePressed(_) | KeyboardEvent::UnicodeReleased(_) => {
                tracing::debug!(?event, "ignoring Unicode key event");
                return;
            }
            // Lock-key state sync: we cannot read KWin's lock state through fake_input.
            KeyboardEvent::Synchronize(_) => return,
        };
        if extended1 {
            match code {
                0x1d => {
                    self.pause_tail = Some(pressed);
                    self.send(Cmd::Key {
                        code: KEY_PAUSE,
                        pressed,
                    });
                }
                _ => tracing::debug!(code, "unmapped extended1 scan code"),
            }
            return;
        }
        if code == 0x45 && !extended && self.pause_tail.take() == Some(pressed) {
            return;
        }
        match evdev_key(code, extended) {
            Some(code) => self.send(Cmd::Key { code, pressed }),
            None => tracing::debug!(code, extended, "unmapped scan code"),
        }
    }

    fn mouse(&mut self, event: MouseEvent) {
        for c in mouse_cmds(&event) {
            self.send(c);
        }
    }
}

struct State;

impl Dispatch<WlRegistry, GlobalListContents> for State {
    fn event(
        _: &mut Self,
        _: &WlRegistry,
        _: <WlRegistry as wayland_client::Proxy>::Event,
        _: &GlobalListContents,
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
    }
}

impl Dispatch<OrgKdeKwinFakeInput, ()> for State {
    fn event(
        _: &mut Self,
        _: &OrgKdeKwinFakeInput,
        _: <OrgKdeKwinFakeInput as wayland_client::Proxy>::Event,
        _: &(),
        _: &Connection,
        _: &QueueHandle<Self>,
    ) {
    }
}

/// Inject one command. RDP positions are in device pixels on the output, fake input's in
/// the compositor's logical coordinates: divide by the output's scale, add its position.
fn apply(fi: &OrgKdeKwinFakeInput, c: Cmd, scale: f64, origin: (f64, f64)) {
    match logical(c, scale, origin) {
        Cmd::Key { code, pressed } => fi.keyboard_key(code, u32::from(pressed)),
        Cmd::Button { code, pressed } => fi.button(code, u32::from(pressed)),
        Cmd::MoveAbs { x, y } => fi.pointer_motion_absolute(x, y),
        Cmd::MoveRel { dx, dy } => fi.pointer_motion(dx, dy),
        Cmd::Axis { axis, value } => fi.axis(axis, value),
    }
}

fn logical(c: Cmd, scale: f64, (ox, oy): (f64, f64)) -> Cmd {
    let scale = if scale > 0.0 { scale } else { 1.0 };
    match c {
        Cmd::MoveAbs { x, y } => Cmd::MoveAbs {
            x: ox + x / scale,
            y: oy + y / scale,
        },
        Cmd::MoveRel { dx, dy } => Cmd::MoveRel {
            dx: dx / scale,
            dy: dy / scale,
        },
        c => c,
    }
}

/// Connect to KWin and start the input thread. `scale` is the output's current scale.
pub fn start(scale: OutputScale) -> anyhow::Result<mpsc::Sender<Cmd>> {
    let conn = Connection::connect_to_env().context("connecting to the Wayland compositor")?;
    let (globals, mut queue) = registry_queue_init::<State>(&conn).context("reading Wayland globals")?;
    let qh = queue.handle();
    // keyboard_key needs version 4.
    let fi: OrgKdeKwinFakeInput = globals
        .bind(&qh, 4..=5, ())
        .context("KWin does not offer org_kde_kwin_fake_input (version 4+) to us")?;
    fi.authenticate("plsrdp".into(), "Remote desktop input".into());
    queue.roundtrip(&mut State).context("Wayland roundtrip")?;
    tracing::info!(version = wayland_client::Proxy::version(&fi), "fake input ready");

    let (tx, rx) = mpsc::channel::<Cmd>();
    thread::Builder::new().name("input".into()).spawn(move || {
        while let Ok(c) = rx.recv() {
            let (s, o) = (scale.get(), scale.origin());
            apply(&fi, c, s, o);
            for c in rx.try_iter() {
                apply(&fi, c, s, o);
            }
            // KWin sends us (almost) nothing; read whatever is there so its buffer never fills.
            let read = queue
                .prepare_read()
                .map(|guard| match guard.read() {
                    Err(wayland_client::backend::WaylandError::Io(e))
                        if e.kind() == std::io::ErrorKind::WouldBlock =>
                    {
                        Ok(0)
                    }
                    r => r,
                })
                .unwrap_or(Ok(0));
            if let Err(e) = read
                .map_err(anyhow::Error::from)
                .and_then(|_| queue.dispatch_pending(&mut State).map_err(Into::into))
                .and_then(|_| conn.flush().map_err(Into::into))
            {
                crate::fatal(format!("Wayland connection for input lost: {e}"));
                return;
            }
        }
    })?;
    Ok(tx)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn scan_codes_map_to_evdev() {
        // Letters, digits, modifiers: identical in set 1 and evdev.
        assert_eq!(evdev_key(0x1e, false), Some(30)); // A
        assert_eq!(evdev_key(0x02, false), Some(2)); // 1
        assert_eq!(evdev_key(0x38, false), Some(56)); // LEFTALT
        assert_eq!(evdev_key(0x39, false), Some(57)); // SPACE
        assert_eq!(evdev_key(0x1c, false), Some(28)); // ENTER
        assert_eq!(evdev_key(0x58, false), Some(88)); // F12
        // Extended keys differ.
        assert_eq!(evdev_key(0x1c, true), Some(96)); // KPENTER
        assert_eq!(evdev_key(0x38, true), Some(100)); // RIGHTALT
        assert_eq!(evdev_key(0x48, true), Some(103)); // UP
        assert_eq!(evdev_key(0x5b, true), Some(125)); // META
        assert_eq!(evdev_key(0x53, true), Some(111)); // DELETE
        assert_eq!(evdev_key(0x00, false), None);
        assert_eq!(evdev_key(0x02, true), None);
    }

    #[test]
    fn wheel_direction_and_scale() {
        // One notch up in RDP is one click of upward (negative) Wayland scroll.
        assert_eq!(
            mouse_cmds(&MouseEvent::VerticalScroll { value: 120 }),
            [Cmd::Axis {
                axis: AXIS_VERTICAL,
                value: -15.0
            }]
        );
        assert_eq!(
            mouse_cmds(&MouseEvent::HorizontalScroll { value: -120 }),
            [Cmd::Axis {
                axis: AXIS_HORIZONTAL,
                value: -15.0
            }]
        );
        assert_eq!(
            mouse_cmds(&MouseEvent::Move { x: 10, y: 20 }),
            [Cmd::MoveAbs { x: 10.0, y: 20.0 }]
        );
    }

    #[test]
    fn clicks_land_where_the_client_sent_them() {
        assert_eq!(
            mouse_cmds(&MouseEvent::Button {
                x: 5,
                y: 6,
                button: MouseButton::Right,
                pressed: true
            }),
            [
                Cmd::MoveAbs { x: 5.0, y: 6.0 },
                Cmd::Button {
                    code: BTN_RIGHT,
                    pressed: true
                }
            ]
        );
        assert_eq!(
            mouse_cmds(&MouseEvent::ButtonRel {
                x: 0,
                y: 0,
                button: MouseButton::X1,
                pressed: false
            }),
            [Cmd::Button {
                code: BTN_SIDE,
                pressed: false
            }]
        );
    }

    #[test]
    fn pause_is_one_key() {
        let (tx, rx) = mpsc::channel();
        let mut f = Forwarder::new(tx);
        for pressed in [true, false] {
            let (a, b) = if pressed {
                (
                    KeyboardEvent::Pressed {
                        code: 0x1d,
                        extended: false,
                        extended1: true,
                    },
                    KeyboardEvent::Pressed {
                        code: 0x45,
                        extended: false,
                        extended1: false,
                    },
                )
            } else {
                (
                    KeyboardEvent::Released {
                        code: 0x1d,
                        extended: false,
                        extended1: true,
                    },
                    KeyboardEvent::Released {
                        code: 0x45,
                        extended: false,
                        extended1: false,
                    },
                )
            };
            f.keyboard(a);
            f.keyboard(b);
        }
        // A Num Lock on its own still gets through.
        f.keyboard(KeyboardEvent::Pressed {
            code: 0x45,
            extended: false,
            extended1: false,
        });
        let cmds: Vec<_> = rx.try_iter().collect();
        assert_eq!(
            cmds,
            [
                Cmd::Key {
                    code: KEY_PAUSE,
                    pressed: true
                },
                Cmd::Key {
                    code: KEY_PAUSE,
                    pressed: false
                },
                Cmd::Key {
                    code: 69,
                    pressed: true
                },
            ]
        );
    }

    #[test]
    fn positions_become_logical() {
        const O: (f64, f64) = (0.0, 0.0);
        assert_eq!(
            logical(Cmd::MoveAbs { x: 2000.0, y: 1000.0 }, 2.0, O),
            Cmd::MoveAbs { x: 1000.0, y: 500.0 }
        );
        assert_eq!(
            logical(Cmd::MoveRel { dx: 15.0, dy: -3.0 }, 1.5, O),
            Cmd::MoveRel { dx: 10.0, dy: -2.0 }
        );
        let key = Cmd::Key {
            code: 30,
            pressed: true,
        };
        assert_eq!(logical(key, 2.0, O), key);
        assert_eq!(
            logical(Cmd::MoveAbs { x: 7.0, y: 9.0 }, 0.0, O),
            Cmd::MoveAbs { x: 7.0, y: 9.0 }
        );
    }

    #[test]
    fn positions_are_on_the_output() {
        // A seat session's virtual output to the right of a 1920-wide monitor.
        assert_eq!(
            logical(Cmd::MoveAbs { x: 100.0, y: 50.0 }, 1.0, (1920.0, 0.0)),
            Cmd::MoveAbs { x: 2020.0, y: 50.0 }
        );
        assert_eq!(
            logical(Cmd::MoveRel { dx: 4.0, dy: 2.0 }, 2.0, (1920.0, 0.0)),
            Cmd::MoveRel { dx: 2.0, dy: 1.0 }
        );
    }

    #[test]
    fn held_keys_are_released_on_disconnect() {
        let (tx, rx) = mpsc::channel();
        let mut f = Forwarder::new(tx);
        f.keyboard(KeyboardEvent::Pressed {
            code: 0x38,
            extended: false,
            extended1: false,
        });
        f.keyboard(KeyboardEvent::Pressed {
            code: 0x1e,
            extended: false,
            extended1: false,
        });
        f.keyboard(KeyboardEvent::Released {
            code: 0x1e,
            extended: false,
            extended1: false,
        });
        f.mouse(MouseEvent::Button {
            x: 1,
            y: 2,
            button: MouseButton::Left,
            pressed: true,
        });
        drop(f);
        let cmds: Vec<_> = rx.try_iter().collect();
        assert_eq!(cmds.len(), 7, "{cmds:?}");
        assert_eq!(
            cmds[5],
            Cmd::Key {
                code: 56,
                pressed: false
            }
        );
        assert_eq!(
            cmds[6],
            Cmd::Button {
                code: BTN_LEFT,
                pressed: false
            }
        );
    }
}
