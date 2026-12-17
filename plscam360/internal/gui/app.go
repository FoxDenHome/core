//go:build !nogui

// Package gui is plscam360's Plasma tray app.
package gui

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/godbus/dbus/v5"
	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/FoxDenHome/core/plscam360/internal/link2"
)

const (
	iconIdle      = "camera-web"
	iconStreaming = "camera-on"
	iconPrivacy   = "camera-off"
	iconQuit      = "application-exit"

	// instanceName is held on the session bus so only one copy runs.
	instanceName = "network.foxden.plscam360"

	// zoomPerScroll is the zoom change, in hundredths, per wheel notch
	// over the tray icon.
	zoomPerScroll = 10
)

// app is the tray application. Its fields are only touched on the Qt main
// thread; the controller hands snapshots over with mainthread.Start.
type app struct {
	ctl      *controller
	bus      *sessionBus
	tray     *trayItem
	popup    *popup
	quitting bool

	// snap is the latest snapshot; state is the latest full read (kept
	// across quick polls).
	snap      snapshot
	state     link2.State
	haveState bool

	trayIcon, trayTip string
	trayActive        bool
	trayMenuKey       string
}

// Run shows the tray icon and blocks until the user quits or ctx is
// cancelled. Without a system tray, the controls are shown as a window.
func Run(ctx context.Context) error {
	qt.NewQApplication([]string{os.Args[0]})
	qt.QCoreApplication_SetApplicationName("plscam360")
	qt.QGuiApplication_SetApplicationDisplayName(appTitle)
	qt.QGuiApplication_SetDesktopFileName(desktopEntry)
	// Closing a dialog or menu must never end a tray app.
	qt.QGuiApplication_SetQuitOnLastWindowClosed(false)
	qt.QCoreApplication_SetQuitLockEnabled(false)
	qt.QGuiApplication_SetWindowIcon(qt.QIcon_FromTheme(iconIdle))

	a := &app{trayActive: true}
	path, err := configPath()
	if err != nil {
		log.Printf("config: %v", err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		log.Printf("config %s: %v", path, err)
	}

	if a.bus, err = connectSessionBus(); err != nil {
		log.Printf("session bus: %v", err)
	} else {
		defer a.bus.close()
		reply, err := a.bus.conn.RequestName(instanceName, dbus.NameFlagDoNotQueue)
		if err == nil && reply != dbus.RequestNameReplyPrimaryOwner {
			return errors.New("plscam360 is already running")
		}
		a.tray, err = a.bus.newTrayItem(iconIdle, "Looking for the camera…", trayCallbacks{
			click: func(x, y int32, token string) {
				mainthread.Start(func() { a.popup.toggleAt(x, y, token) })
			},
			middleClick: func() { mainthread.Start(a.togglePrivacy) },
			scroll: func(delta int32, vertical bool) {
				if vertical {
					mainthread.Start(func() { a.scrollZoom(delta) })
				}
			},
		})
		if err != nil {
			log.Printf("tray icon: %v", err)
			a.tray = nil
		}
	}

	a.ctl = newController(cfg, path, func(s snapshot) {
		mainthread.Start(func() { a.apply(s) })
	})
	a.popup = newPopup(a, a.tray != nil)
	a.popup.update()
	a.updateTray()
	if a.tray == nil {
		log.Println("no system tray available; showing a window")
		a.popup.present()
	}
	go a.ctl.run()
	go func() {
		<-ctx.Done()
		mainthread.Start(a.quit)
	}()
	for {
		qt.QApplication_Exec()
		if a.quitting {
			break
		}
		log.Println("warning: Qt stopped the event loop on its own; resuming")
	}
	a.ctl.close()
	return nil
}

// quit ends the application. The event loop only stops for good through
// here; see Run.
func (a *app) quit() {
	a.quitting = true
	qt.QCoreApplication_Quit()
}

// apply takes a snapshot from the controller.
func (a *app) apply(s snapshot) {
	if s.cam == nil {
		a.haveState = false
	} else if s.full {
		a.state, a.haveState = s.state, true
	}
	if a.snap.cam != s.cam {
		a.popup.cameraChanged(s.cam)
	}
	a.snap = s
	a.popup.update()
	a.updateTray()
	a.maybeScreenshot()
}

// maybeScreenshot is a debugging aid: with PLSCAM360_SCREENSHOT=file.png,
// the popup is rendered to that file (offscreen, nothing is shown) once a
// full camera state arrived, and the app quits.
func (a *app) maybeScreenshot() {
	path := os.Getenv("PLSCAM360_SCREENSHOT")
	if path == "" || !a.haveState || a.quitting {
		return
	}
	a.popup.w.Show()
	a.popup.update()
	if !a.popup.w.Grab().Save(path) {
		log.Printf("could not save %s", path)
	}
	a.quit()
}

// connected reports whether a camera is open.
func (a *app) connected() bool { return a.snap.cam != nil }

// streaming reports whether an app is using the camera.
func (a *app) streaming() bool { return a.snap.cam != nil && a.snap.quick.Streaming }

// statusText is the one-line state shown in the popup and the tooltip.
func (a *app) statusText() string {
	switch {
	case !a.connected():
		return "Not connected"
	case a.snap.privacy:
		return "Privacy mode"
	case a.streaming() && a.snap.quick.Mode == link2.ModeChanging:
		return "In use · switching mode…"
	case a.streaming():
		return "In use · " + a.snap.quick.Mode.String()
	default:
		return "Idle"
	}
}

// updateTray refreshes the tray icon, tooltip and menu.
func (a *app) updateTray() {
	if a.tray == nil {
		return
	}
	icon := iconIdle
	switch {
	case a.connected() && a.snap.privacy:
		icon = iconPrivacy
	case a.streaming():
		icon = iconStreaming
	}
	tip := a.statusText()
	if a.connected() {
		tip = a.snap.cam.Name() + "\n" + tip
		if !a.streaming() && a.snap.desired != link2.ModeNormal {
			tip += " · " + a.snap.desired.String() + " when in use"
		}
		tip += "\nMiddle-click: privacy · Scroll: zoom"
	}
	if icon != a.trayIcon || tip != a.trayTip {
		a.trayIcon, a.trayTip = icon, tip
		a.tray.setIcon(icon, "", tip)
	}
	if active := a.connected(); active != a.trayActive {
		a.trayActive = active
		a.tray.setActive(active)
	}
	a.updateTrayMenu()
}

// updateTrayMenu rebuilds the context menu when what it shows changed.
func (a *app) updateTrayMenu() {
	presets := a.ctl.config().Presets
	key := fmt.Sprint(a.connected(), a.streaming(), a.snap.desired, a.snap.privacy, len(presets))
	for _, p := range presets {
		key += "\x00" + p.Name
	}
	if key == a.trayMenuKey {
		return
	}
	a.trayMenuKey = key

	var items []trayMenuItem
	if !a.connected() {
		items = append(items, trayMenuItem{label: "No camera connected", disabled: true})
	} else {
		for _, m := range link2.Modes {
			items = append(items, trayMenuItem{
				label: m.String(), toggle: toggleRadio, checked: a.snap.desired == m,
				action: func() { mainthread.Start(func() { a.setMode(m) }) },
			})
		}
		items = append(items, trayMenuItem{separator: true}, trayMenuItem{
			label: "Privacy Mode", icon: iconPrivacy, toggle: toggleCheck, checked: a.snap.privacy,
			action: func() { mainthread.Start(a.togglePrivacy) },
		})
		if len(presets) > 0 {
			items = append(items, trayMenuItem{separator: true})
			for i, p := range presets {
				items = append(items, trayMenuItem{
					label: p.Name, icon: "bookmarks", disabled: !a.streaming(),
					action: func() { mainthread.Start(func() { a.gotoPreset(i) }) },
				})
			}
		}
	}
	items = append(items, trayMenuItem{separator: true}, trayMenuItem{
		label: "Quit", icon: iconQuit, action: func() { mainthread.Start(a.quit) },
	})
	a.tray.setMenu(items)
}

// setMode chooses the framing mode.
func (a *app) setMode(m link2.Mode) {
	a.ctl.setMode(m)
	a.snap.desired = m
	a.popup.update()
	a.updateTray()
}

// togglePrivacy switches privacy mode.
func (a *app) togglePrivacy() {
	if !a.connected() {
		return
	}
	on := !a.snap.privacy
	a.ctl.setPrivacy(on)
	a.snap.privacy = on
	a.popup.update()
	a.updateTray()
}

// scrollZoom zooms for a wheel turn over the tray icon.
func (a *app) scrollZoom(delta int32) {
	if !a.streaming() || !a.haveState {
		return
	}
	// Plasma sends 120 per wheel notch; touchpads send less at a time.
	notches := delta / 120
	if notches == 0 {
		notches = 1
		if delta < 0 {
			notches = -1
		}
	}
	step := notches * zoomPerScroll
	a.popup.nudgeZoom(step)
}

// gotoPreset moves the gimbal to preset i.
func (a *app) gotoPreset(i int) {
	presets := a.ctl.config().Presets
	if i < 0 || i >= len(presets) || !a.streaming() {
		return
	}
	p := presets[i]
	a.ctl.do("preset", func(c *link2.Camera) error {
		return errors.Join(
			c.SetControl(link2.CtrlZoom, p.Zoom),
			c.SetControl(link2.CtrlPan, p.Pan),
			c.SetControl(link2.CtrlTilt, p.Tilt))
	})
	a.popup.presetApplied(p)
}
