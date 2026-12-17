# Insta360 Link 2 protocol notes

What plscam360 sends to the camera, why, and how sure that is. Everything
goes over the UVC video node: standard V4L2 controls, and raw extension unit
(XU) requests through `UVCIOC_CTRL_QUERY`. Values are little-endian. Every
write is exactly the selector's `GET_LEN` bytes.

"Verified here" means checked on a Link 2 Pro (`2e1a:4c06`), firmware
v0.2.9.8, in December 2026, by reading the state back while a stream was open
and watching the gimbal's angles. Other claims come from the sources at the
end.

## Units

Unit IDs are assigned by the firmware, so they are found by GUID in the USB
configuration descriptor (sysfs `descriptors`, the VideoControl interface's
extension unit descriptors). On the 2 Pro they are 9, 10 and 11.

| Name here | GUID | 2 Pro unit |
|---|---|---|
| control | `FAF1672D-B71B-4793-8C91-7B1C9B7F95F8` | 9 |
| aux | `E307E649-4618-A3FF-82FC-2D8B5F216773` | 10 |
| AI | `A8BD5DF2-1A98-474E-8DD0-D92672D194FA` | 11 |

## Controls used

| Unit | Sel | Size | Meaning | Status |
|---|---|---|---|---|
| control | 0x02 | 61 | View state (read) / mode request (write), below | verified here |
| control | 0x05 | 1 | Gestures: bit 1 palm (tracking), bit 2 L (zoom), bit 3 V (whiteboard) | read back here; Punchline mapped it on a 2 Pro |
| control | 0x07 | 1 | Microphone noise cancellation, 0/1 | read back here |
| control | 0x09 | 2 | Exposure compensation, i16 hundredths of a stop, -300…300 | read back here |
| control | 0x0B | 5 | Device state: byte 3 is nonzero while an app streams | verified here |
| control | 0x0C | 32 | Serial number, NUL-padded | verified here |
| control | 0x12 | 1 | Tracking speed: 0 fast, 1 normal, 2 slow | read back here; meaning from LinkBar, sglre |
| control | 0x13 | 1 | Framing: 1 head, 2 half body, 3 whole body | read back here; meaning from LinkBar, sglre, Punchline |
| control | 0x19 | 2 | ISO (manual exposure), useful 100–6400 | link2ctl |
| control | 0x1B | 2 | Feature bits, below | verified here (mirror, flip, gestures) |
| control | 0x1D | 2 | Shutter, denominator of a second, 25–8000 | link2ctl |
| control | 0x1E | 1 | Exposure mode: 1 manual, 2 auto | link2ctl |
| aux | 0x0F | 2 | Privacy: write 1 / 0. Always reads 2; the state is in the view state | verified here |
| aux | 0x16 | 1 | Filter: 0 none, 3 portrait, 4 daylight, 5 vintage 1, 6 vintage 2, 7 neon, 8 clear | read back here; LinkBar |
| aux | 0x1F | 1 | Pro models' pickup mode: 0 standard, 1 wide, 2 focus, 3 original | read back here; clementpoiret |

The firmware stores most values without checking them, so a readback alone
proves little (link2ctl). The 2 Pro here had tracking speed 3 stored, outside
the documented range.

Writes less than ~50 ms apart are dropped silently, so plscam360 spaces them
120 ms apart.

### Feature bits (control 0x1B)

Always read-modify-write: change one bit, keep the rest.

| Bit | Meaning |
|---|---|
| 0 | AI zoom |
| 2 | HDR |
| 3 | Mirror (left-right) |
| 4 | Gesture master switch: no gesture works without it |
| 5 | Native portrait; **re-enumerates the camera**, never touched |
| 11 | Mute the microphone in privacy mode |
| 12 | Flip (upside down) |
| 13 | Low resolution; **re-enumerates the camera**, never touched |

## View state and modes (control 0x02)

Read layout:

| Bytes | Meaning |
|---|---|
| 0 | Mode: 0 normal, 1 AI tracking, 7 auto framing, … `0xff` while a change is pending |
| 1 | Status (whiteboard, DeskView) |
| 38–41 | Pan, i32 tenths of a degree |
| 42–45 | Tilt, i32 tenths of a degree |
| 46–49 | Roll |
| 50–51 | Zoom, hundredths |
| 54 | Bit 0: privacy mode |

Unlike the V4L2 pan/tilt controls, these angles are live while the camera is
idle: parked, the 2 Pro reads tilt -85°.

**Modes only change while an app streams.** Written while idle, the request
reads back as `0xff`, and the next stream starts in normal mode anyway. A
switch takes up to two seconds. So plscam360 remembers the chosen mode and
writes it 1.5 s after it sees a stream start (control 0x0B), and adopts any
mode the camera switches to by itself (palm gesture, the touch circle).

Mode request, as verified here: the view state as read, with byte 0 set to
the mode and byte 1 cleared (Punchline did the same on a 2 Pro). Two other
layouts failed here:

- The Windows app's layout (link2ctl traced it): pan, tilt and roll of 3610
  ("keep"), zoom 0, host pitch -450, flags 0. The camera stopped answering
  control requests, dropped off USB and rebooted (it came back by itself
  about four seconds later, settings intact).
- The read-back state with host pitch -450 and flags cleared: DeskView
  reported status 0x11 (startup failure), and AI tracking stayed at `0xff`.

With the read-modify-write, normal (0), AI tracking (1) and auto framing (7)
work here. DeskView (6) reports status 0x11 and does nothing; overhead (5)
parks the gimbal and switches privacy mode on. plscam360 offers only 0, 1
and 7. Whiteboard (4) needs a corner geometry nobody has decoded.

## Privacy

Aux 0x0F, verified here: on, the gimbal parks facing down and the stream
carries a constant placeholder picture; off, the gimbal returns. It works
while idle too, but then only shows on the next stream (the view state's
bit reflects the last stream until then), so plscam360 shows the last value
it set while the camera is idle.

## Never written

Selectors known to be dangerous; plscam360 has no code path to them.

| Unit | Sel | Effect |
|---|---|---|
| control | 0x01, 0x04, 0x08, 0x0D, 0x10, 0x17 | Scripts, firmware, licence, curves, keys |
| control | 0x0A | Storage mode |
| control | 0x0E | Factory defaults / gimbal reset |
| control | 0x11 | USB mode switch: the camera leaves `/dev/video*` |
| aux | 0x0C | Factory restore |
| aux | 0x11 | Reboots the camera |

## Not camera features

Background blur, replacement and beauty filters run on the host in the
Windows/macOS Link Controller's virtual camera, not on the camera
(link2ctl, LinkBar). There is no known LED control and no separate sleep
command: the camera parks itself about ten seconds after the last stream
closes.

## Sources

- FoxDen/link2ctrl (C, this project's starting point): GUID-based unit
  lookup, the selector names.
- sglre6355/insta360-link, `docs/protocol.md` (tested on a Link 2).
- sammcj/LinkBar, `docs/protocol-reference.md` (decoded from the macOS Link
  Controller 2.2.5, tested on a 2C Pro).
- janszafranski/link2ctl, `PROTOCOL.md` (Windows app binary, tested on a
  Link 2): the mode request layout, write timing, manual exposure.
- clementpoiret/linkctl, `docs/camera-native.md` (USB captures of the
  official app, 2C Pro): HDR, mirror, flip, pickup modes.
- TheScottBot/Punchline, `docs/CONTROLS.md` (the only probes of a 2 Pro):
  tracking by read-modify-write, the gesture bits.
- creatorsgarten/insta360-link-controller, `insta360linkcontroller.proto`:
  the ControlSelector enum.
- Insta360's Link SDK headers (`uvc_common.h`): enum meanings.
