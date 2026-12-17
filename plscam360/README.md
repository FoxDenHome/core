# plscam360

A Plasma tray app for the Insta360 Link 2 webcams (Link 2, 2C, 2 Pro, 2C
Pro): what the vendor's Link Controller does on Windows and macOS, without
its virtual camera. It talks to the camera directly over its UVC node, so
the camera stays a plain webcam for every app.

- **Framing**: Normal, AI Tracking or Auto Framing, with tracking speed and
  how much of you stays in frame. The camera only switches while an app
  uses it, so plscam360 remembers the mode and applies it whenever an app
  opens the camera, and follows along when the camera changes it itself
  (palm gesture, the touch circle).
- **Privacy**: parks the gimbal facing down and blanks the picture. Also on
  a middle click on the tray icon.
- **Position**: pan and tilt pad, zoom (also by scrolling over the tray
  icon) and saved positions, while an app uses the camera.
- **Gestures**: the master switch and each gesture.
- **Picture**: HDR, mirror, upside down, brightness and the rest, white
  balance, exposure (compensation, or manual ISO and shutter), focus,
  filters, anti-flicker.
- **Microphone**: noise cancellation and, on Pro models, the pickup mode.

The tray icon shows whether an app is using the camera (`camera-on`) or
privacy is on (`camera-off`). It hides among the tray's hidden items while
no camera is plugged in. The popup, the tray menu and `plscam360 status`
show the same state.

## Use

```sh
plscam360                 # the tray app (gui)
plscam360 status          # print every setting
plscam360 set mode=tracking privacy=0 track_speed=normal hdr=1
plscam360 set -h          # every setting
```

On the workstations it is installed and autostarted by
`nix/profiles/workstation/camera.nix`. The settings it keeps (the mode,
saved positions, which popup sections are open) are in
`~/.config/plscam360/config.json`; everything else lives on the camera.

The camera's video node must be writable: it is for the logged-in user
through `uaccess` on NixOS. Elsewhere, the `video` group or a udev rule
(see FoxDen/link2ctrl) does it.

## Develop

```sh
nix develop ../nix#plscam360 -c sh -c 'golangci-lint run ./... && go test ./...'
nix develop ../nix#plscam360 -c go run ./cmd/plscam360
go test -tags nogui ./...   # without Qt: everything but the tray app
```

- `internal/uvc`: V4L2 controls, extension unit queries, finding the camera
  in sysfs, and a stream holder (`plscam360 hold N` keeps a stream open for
  N seconds, discarding frames, for testing what needs a stream).
- `internal/link2`: the camera's protocol. See [docs/protocol.md](docs/protocol.md)
  for what is sent, what was verified on which camera, and the sources.
- `internal/gui`: the tray app. The StatusNotifierItem, dbusmenu and
  layer-shell popup placement come from foxCast (`foxcast/internal/gui`);
  `controller.go` owns the camera on its own goroutine and is Qt-free.
  `PLSCAM360_SCREENSHOT=out.png QT_QPA_PLATFORM=offscreen plscam360` renders
  the popup to a file and quits.

License: LGPL-3.0-or-later (`LICENSE`, `COPYING.GPL`), like foxCast, whose
tray code it shares.
