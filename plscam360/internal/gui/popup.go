//go:build !nogui

package gui

import (
	"fmt"
	"os"
	"strings"
	"time"

	qt "github.com/mappu/miqt/qt6"

	"github.com/FoxDenHome/core/plscam360/internal/link2"
)

const (
	popupWidth  = 420
	popupHeight = 640
	// popupReopenGuard: clicking the tray icon while the popup is open
	// first moves focus away, which closes the popup; the click itself,
	// arriving right after, must not reopen it.
	popupReopenGuard = 400 * time.Millisecond
	// touchHold: a control the user just changed is not overwritten by
	// polled values for this long (the camera reads back late).
	touchHold = 2 * time.Second

	// panTiltStep is how far one press of an arrow moves, in arcseconds.
	panTiltStep = 3 * 3600
	// arcsecPerDegree converts V4L2 pan/tilt units.
	arcsecPerDegree = 3600
)

// shutterSpeeds are the manual shutter speeds offered (1/n s).
var shutterSpeeds = []int{25, 30, 50, 60, 100, 120, 125, 250, 500, 1000, 2000, 4000, 8000}

// sliderRow is a labelled slider with its value shown beside it.
type sliderRow struct {
	label  *qt.QLabel
	slider *qt.QSlider
	value  *qt.QLabel
	format func(int) string
}

func (r *sliderRow) setEnabled(on bool) {
	r.label.SetEnabled(on)
	r.slider.SetEnabled(on)
	r.value.SetEnabled(on)
}

// section is a collapsible group of controls.
type section struct {
	header *qt.QToolButton
	body   *qt.QWidget
}

// popup is the control panel. With a tray icon it opens against the panel
// like an applet popup and closes when it loses focus; without one it is an
// ordinary window.
type popup struct {
	app        *app
	w          *qt.QWidget
	anchored   bool
	layerShell bool
	hiddenAt   time.Time
	lastX      int32
	lastY      int32

	// updating is set while widgets are filled from the camera, so their
	// change signals are not taken for user input.
	updating bool
	touched  map[string]time.Time

	icon    *qt.QLabel
	name    *qt.QLabel
	status  *qt.QLabel
	privacy *qt.QToolButton
	scroll  *qt.QScrollArea
	empty   *qt.QLabel

	// Framing
	modeButtons map[link2.Mode]*qt.QPushButton
	modeNote    *qt.QLabel
	speed       *qt.QComboBox
	framing     *qt.QComboBox

	// Position
	positionNote *qt.QLabel
	padButtons   []*qt.QToolButton
	zoom         *sliderRow
	presetGrid   *qt.QGridLayout
	presetBox    *qt.QWidget
	presetName   *qt.QLineEdit
	presetSave   *qt.QPushButton
	presetAdd    *qt.QPushButton
	presetKey    string
	pan, tilt    int32

	// Gestures
	gestures    *qt.QCheckBox
	gesturePalm *qt.QCheckBox
	gestureL    *qt.QCheckBox
	gestureV    *qt.QCheckBox

	// Picture
	hdr, mirror, flip *qt.QCheckBox
	image             map[uint32]*sliderRow
	wbAuto            *qt.QCheckBox
	wbTemp            *sliderRow
	aeAuto            *qt.QCheckBox
	ev                *sliderRow
	iso               *sliderRow
	shutter           *qt.QComboBox
	shutterLabel      *qt.QLabel
	focusAuto         *qt.QCheckBox
	focus             *sliderRow
	filter            *qt.QComboBox
	flicker           *qt.QComboBox

	// Microphone
	noiseCancel *qt.QCheckBox
	audioMode   *qt.QComboBox
	audioLabel  *qt.QLabel

	content *qt.QWidget
}

func newPopup(a *app, anchored bool) *popup {
	p := &popup{
		app: a, anchored: anchored,
		layerShell:  anchored && qt.QGuiApplication_PlatformName() == "wayland",
		touched:     map[string]time.Time{},
		modeButtons: map[link2.Mode]*qt.QPushButton{},
		image:       map[uint32]*sliderRow{},
	}
	p.w = qt.NewQWidget2()
	p.w.SetWindowTitle(appTitle)
	if anchored {
		p.w.SetWindowFlags(qt.Tool | qt.FramelessWindowHint | qt.WindowStaysOnTopHint)
		p.w.SetFixedSize2(popupWidth, popupHeight)
	} else {
		p.w.Resize(popupWidth, popupHeight)
	}

	// As a popup, draw the frame a window manager would otherwise provide.
	body := p.w
	if anchored {
		outer := qt.NewQVBoxLayout(p.w)
		outer.SetContentsMargins(0, 0, 0, 0)
		frame := qt.NewQFrame2()
		frame.SetFrameShape(qt.QFrame__StyledPanel)
		outer.AddWidget(frame.QWidget)
		body = frame.QWidget
	}
	layout := qt.NewQVBoxLayout(body)
	layout.SetContentsMargins(10, 10, 10, 10)
	layout.SetSpacing(8)
	layout.AddLayout(p.buildHeader().QLayout)

	p.empty = qt.NewQLabel2()
	p.empty.SetTextFormat(qt.RichText)
	p.empty.SetWordWrap(true)
	p.empty.SetAlignment(qt.AlignCenter)
	p.empty.SetContentsMargins(16, 48, 16, 48)
	p.empty.SetText("<p><b>No Insta360 Link 2 camera found</b></p><p>Plug the camera in; it shows up here as soon as it is connected.</p>")
	layout.AddWidget2(p.empty.QWidget, 1)

	p.scroll = qt.NewQScrollArea2()
	p.scroll.SetWidgetResizable(true)
	p.scroll.SetFrameShape(qt.QFrame__NoFrame)
	p.scroll.SetHorizontalScrollBarPolicy(qt.ScrollBarAlwaysOff)
	p.content = qt.NewQWidget2()
	list := qt.NewQVBoxLayout(p.content)
	list.SetContentsMargins(0, 0, 4, 0)
	list.SetSpacing(4)
	list.AddWidget(p.buildFraming(true))
	list.AddWidget(p.buildPosition(true))
	list.AddWidget(p.buildGestures(false))
	list.AddWidget(p.buildPicture(false))
	list.AddWidget(p.buildMicrophone(false))
	list.AddStretch()
	p.scroll.SetWidget(p.content)
	layout.AddWidget2(p.scroll.QWidget, 1)

	p.w.OnKeyPressEvent(func(super func(*qt.QKeyEvent), event *qt.QKeyEvent) {
		if p.anchored && event.Key() == int(qt.Key_Escape) {
			p.hide()
			return
		}
		super(event)
	})
	p.w.OnChangeEvent(func(super func(*qt.QEvent), event *qt.QEvent) {
		super(event)
		if p.anchored && event.Type() == qt.QEvent__ActivationChange && p.w.IsVisible() && !p.w.IsActiveWindow() {
			p.hide()
		}
	})
	p.w.OnCloseEvent(func(super func(*qt.QCloseEvent), event *qt.QCloseEvent) {
		if p.anchored {
			event.Ignore()
			p.hide()
			return
		}
		super(event)
		a.quit()
	})
	return p
}

// touch marks a control as just changed by the user.
func (p *popup) touch(key string) { p.touched[key] = time.Now() }

// held reports whether a control was changed by the user too recently to
// show a polled value.
func (p *popup) held(key string) bool { return time.Since(p.touched[key]) < touchHold }

func bold(l *qt.QLabel) {
	f := qt.NewQFont5(l.Font())
	f.SetBold(true)
	l.SetFont(f)
}

func dim(l *qt.QLabel) *qt.QLabel {
	l.SetEnabled(false)
	return l
}

func note(text string) *qt.QLabel {
	l := qt.NewQLabel3(text)
	l.SetWordWrap(true)
	f := qt.NewQFont5(l.Font())
	f.SetPointSizeF(f.PointSizeF() * 0.9)
	l.SetFont(f)
	return dim(l)
}

func (p *popup) buildHeader() *qt.QHBoxLayout {
	header := qt.NewQHBoxLayout2()
	header.SetSpacing(10)
	p.icon = qt.NewQLabel2()
	p.icon.SetPixmap(qt.QIcon_FromTheme(iconIdle).Pixmap2(32, 32))
	header.AddWidget(p.icon.QWidget)
	texts := qt.NewQVBoxLayout2()
	texts.SetSpacing(0)
	p.name = qt.NewQLabel3(appTitle)
	bold(p.name)
	texts.AddWidget(p.name.QWidget)
	p.status = dim(qt.NewQLabel2())
	texts.AddWidget(p.status.QWidget)
	header.AddLayout2(texts.QLayout, 1)

	p.privacy = qt.NewQToolButton2()
	p.privacy.SetIcon(qt.QIcon_FromTheme(iconPrivacy))
	p.privacy.SetText("Privacy")
	p.privacy.SetToolButtonStyle(qt.ToolButtonTextBesideIcon)
	p.privacy.SetCheckable(true)
	p.privacy.SetAutoRaise(true)
	p.privacy.SetToolTip("Turn the camera away and blank the picture")
	p.privacy.OnClicked(func() { p.app.togglePrivacy() })
	header.AddWidget(p.privacy.QWidget)

	more := qt.NewQToolButton2()
	more.SetIcon(qt.QIcon_FromTheme("application-menu"))
	more.SetToolTip("More")
	more.SetAutoRaise(true)
	more.SetPopupMode(qt.QToolButton__InstantPopup)
	menu := qt.NewQMenu(more.QWidget)
	menu.AddAction2(qt.QIcon_FromTheme("edit-reset"), "Reset Picture Settings").OnTriggered(p.resetPicture)
	menu.AddSeparator()
	menu.AddAction2(qt.QIcon_FromTheme(iconQuit), "Quit").OnTriggered(p.app.quit)
	more.SetMenu(menu)
	header.AddWidget(more.QWidget)
	return header
}

// newSection builds a collapsible section. Whether it is open is kept in
// the config, under title; open is the default.
func (p *popup) newSection(title string, open bool) (*qt.QWidget, *qt.QVBoxLayout) {
	if v, ok := p.app.ctl.config().Sections[title]; ok {
		open = v
	}
	box := qt.NewQWidget2()
	outer := qt.NewQVBoxLayout(box)
	outer.SetContentsMargins(0, 0, 0, 0)
	outer.SetSpacing(2)
	s := &section{header: qt.NewQToolButton2(), body: qt.NewQWidget2()}
	s.header.SetText(title)
	s.header.SetToolButtonStyle(qt.ToolButtonTextBesideIcon)
	s.header.SetAutoRaise(true)
	f := qt.NewQFont5(s.header.Font())
	f.SetBold(true)
	s.header.SetFont(f)
	s.header.SetSizePolicy2(qt.QSizePolicy__Expanding, qt.QSizePolicy__Fixed)
	show := func(open bool) {
		if open {
			s.header.SetArrowType(qt.DownArrow)
		} else {
			s.header.SetArrowType(qt.RightArrow)
		}
		s.body.SetVisible(open)
	}
	s.header.OnClicked(func() {
		open = !open
		show(open)
		p.app.ctl.setSection(title, open)
	})
	outer.AddWidget(s.header.QWidget)
	body := qt.NewQVBoxLayout(s.body)
	body.SetContentsMargins(14, 2, 2, 8)
	body.SetSpacing(6)
	outer.AddWidget(s.body)
	show(open)
	return box, body
}

func (p *popup) buildFraming(open bool) *qt.QWidget {
	box, body := p.newSection("Framing", open)
	row := qt.NewQHBoxLayout2()
	row.SetSpacing(4)
	group := qt.NewQButtonGroup2(box.QObject)
	group.SetExclusive(true)
	for _, m := range link2.Modes {
		b := qt.NewQPushButton3(m.String())
		b.SetCheckable(true)
		b.SetToolTip(modeTip(m))
		b.OnClicked(func() { p.app.setMode(m) })
		group.AddButton(b.QAbstractButton)
		p.modeButtons[m] = b
		row.AddWidget(b.QWidget)
	}
	body.AddLayout(row.QLayout)
	p.modeNote = note("")
	body.AddWidget(p.modeNote.QWidget)

	grid := qt.NewQGridLayout2()
	grid.SetHorizontalSpacing(8)
	grid.AddWidget2(qt.NewQLabel3("Tracking speed").QWidget, 0, 0)
	p.speed = qt.NewQComboBox2()
	for _, s := range []struct {
		name string
		v    link2.TrackSpeed
	}{{"Slow", link2.TrackSlow}, {"Normal", link2.TrackNormal}, {"Fast", link2.TrackFast}} {
		p.speed.AddItem3(s.name, qt.NewQVariant4(int(s.v)))
	}
	p.speed.OnActivated(func(i int) {
		v := link2.TrackSpeed(p.speed.ItemData(i).ToInt())
		p.touch("speed")
		p.app.ctl.do("speed", func(c *link2.Camera) error { return c.SetTrackSpeed(v) })
	})
	grid.AddWidget2(p.speed.QWidget, 0, 1)
	grid.AddWidget2(qt.NewQLabel3("Keep in frame").QWidget, 1, 0)
	p.framing = qt.NewQComboBox2()
	for _, f := range []struct {
		name string
		v    link2.Framing
	}{{"Head", link2.FramingHead}, {"Half body", link2.FramingHalfBody}, {"Whole body", link2.FramingWholeBody}} {
		p.framing.AddItem3(f.name, qt.NewQVariant4(int(f.v)))
	}
	p.framing.OnActivated(func(i int) {
		v := link2.Framing(p.framing.ItemData(i).ToInt())
		p.touch("framing")
		p.app.ctl.do("framing", func(c *link2.Camera) error { return c.SetFraming(v) })
	})
	grid.AddWidget2(p.framing.QWidget, 1, 1)
	grid.SetColumnStretch(1, 1)
	body.AddLayout(grid.QLayout)
	return box
}

func modeTip(m link2.Mode) string {
	switch m {
	case link2.ModeNormal:
		return "A plain webcam: no AI framing"
	case link2.ModeTracking:
		return "The gimbal follows one person"
	case link2.ModeAutoFraming:
		return "Keeps everyone in the picture"
	}
	return ""
}

func (p *popup) buildPosition(open bool) *qt.QWidget {
	box, body := p.newSection("Position", open)
	p.positionNote = note("The camera parks itself when no app is using it; it can be moved while one is.")
	body.AddWidget(p.positionNote.QWidget)

	row := qt.NewQHBoxLayout2()
	row.SetSpacing(12)
	pad := qt.NewQGridLayout2()
	pad.SetSpacing(2)
	addPad := func(row, col int, arrow qt.ArrowType, icon, tip string, dPan, dTilt int32) {
		b := qt.NewQToolButton2()
		if icon != "" {
			b.SetIcon(qt.QIcon_FromTheme(icon))
		} else {
			b.SetArrowType(arrow)
		}
		b.SetToolTip(tip)
		b.SetFixedSize2(34, 34)
		if icon == "" {
			b.SetAutoRepeat(true)
			b.SetAutoRepeatDelay(350)
			b.SetAutoRepeatInterval(150)
			b.OnClicked(func() { p.movePanTilt(dPan, dTilt) })
		} else {
			b.OnClicked(p.home)
		}
		pad.AddWidget2(b.QWidget, row, col)
		p.padButtons = append(p.padButtons, b)
	}
	// Pan is mirrored on V4L2: positive pan turns the camera to its left,
	// which is the viewer's right.
	addPad(0, 1, qt.UpArrow, "", "Tilt up", 0, panTiltStep)
	addPad(1, 0, qt.LeftArrow, "", "Pan left", -panTiltStep, 0)
	addPad(1, 1, qt.NoArrow, "go-home", "Centre", 0, 0)
	addPad(1, 2, qt.RightArrow, "", "Pan right", panTiltStep, 0)
	addPad(2, 1, qt.DownArrow, "", "Tilt down", 0, -panTiltStep)
	row.AddLayout(pad.QLayout)

	zoomBox := qt.NewQVBoxLayout2()
	zoomGrid := qt.NewQGridLayout2()
	p.zoom = p.addSlider(zoomGrid, 0, "Zoom", 100, 400, func(v int) string { return fmt.Sprintf("%.1f×", float64(v)/100) },
		func(v int) {
			p.app.ctl.do("zoom", func(c *link2.Camera) error { return c.SetControl(link2.CtrlZoom, int32(v)) })
		})
	zoomBox.AddLayout(zoomGrid.QLayout)
	zoomBox.AddStretch()
	row.AddLayout2(zoomBox.QLayout, 1)
	body.AddLayout(row.QLayout)

	presets := qt.NewQLabel3("Presets")
	presets.SetContentsMargins(0, 4, 0, 0)
	body.AddWidget(presets.QWidget)
	p.presetBox = qt.NewQWidget2()
	p.presetGrid = qt.NewQGridLayout(p.presetBox)
	p.presetGrid.SetContentsMargins(0, 0, 0, 0)
	p.presetGrid.SetSpacing(4)
	body.AddWidget(p.presetBox)

	add := qt.NewQHBoxLayout2()
	p.presetAdd = qt.NewQPushButton4(qt.QIcon_FromTheme("bookmark-new"), "Save Position…")
	p.presetAdd.SetToolTip("Remember where the camera points and its zoom")
	p.presetAdd.OnClicked(func() {
		p.presetName.SetText(fmt.Sprintf("Preset %d", len(p.app.ctl.config().Presets)+1))
		p.presetName.SetVisible(true)
		p.presetSave.SetVisible(true)
		p.presetAdd.SetVisible(false)
		p.presetName.SetFocus()
		p.presetName.SelectAll()
	})
	add.AddWidget(p.presetAdd.QWidget)
	p.presetName = qt.NewQLineEdit2()
	p.presetName.SetVisible(false)
	p.presetName.OnReturnPressed(p.savePreset)
	add.AddWidget2(p.presetName.QWidget, 1)
	p.presetSave = qt.NewQPushButton3("Save")
	p.presetSave.SetVisible(false)
	p.presetSave.OnClicked(p.savePreset)
	add.AddWidget(p.presetSave.QWidget)
	add.AddStretch()
	body.AddLayout(add.QLayout)
	return box
}

func (p *popup) buildGestures(open bool) *qt.QWidget {
	box, body := p.newSection("Gestures", open)
	p.gestures = qt.NewQCheckBox3("Hand gestures")
	p.gestures.SetToolTip("Let the camera react to hand gestures at all")
	p.gestures.OnClicked(func() {
		on := p.gestures.IsChecked()
		p.touch("gestures")
		p.updateGestureEnabled(on)
		p.app.ctl.do("gestures", func(c *link2.Camera) error { return c.SetFeature(link2.FeatureGestures, on) })
	})
	body.AddWidget(p.gestures.QWidget)
	add := func(text string, bit uint8) *qt.QCheckBox {
		cb := qt.NewQCheckBox3(text)
		key := fmt.Sprintf("gesture%d", bit)
		cb.OnClicked(func() {
			on := cb.IsChecked()
			p.touch(key)
			p.app.ctl.do(key, func(c *link2.Camera) error { return c.SetGesture(bit, on) })
		})
		cb.SetContentsMargins(20, 0, 0, 0)
		body.AddWidget(cb.QWidget)
		return cb
	}
	p.gesturePalm = add("Open palm: start or stop tracking", link2.GesturePalm)
	p.gestureL = add("L shape: zoom in or out", link2.GestureL)
	p.gestureV = add("V sign: whiteboard", link2.GestureV)
	return box
}

func (p *popup) updateGestureEnabled(master bool) {
	for _, cb := range []*qt.QCheckBox{p.gesturePalm, p.gestureL, p.gestureV} {
		cb.SetEnabled(master)
	}
}

func (p *popup) buildPicture(open bool) *qt.QWidget {
	box, body := p.newSection("Picture", open)
	toggles := qt.NewQHBoxLayout2()
	feature := func(text, tip string, bit uint16) *qt.QCheckBox {
		cb := qt.NewQCheckBox3(text)
		cb.SetToolTip(tip)
		key := fmt.Sprintf("feature%d", bit)
		cb.OnClicked(func() {
			on := cb.IsChecked()
			p.touch(key)
			p.app.ctl.do(key, func(c *link2.Camera) error { return c.SetFeature(bit, on) })
		})
		toggles.AddWidget(cb.QWidget)
		return cb
	}
	p.hdr = feature("HDR", "High dynamic range", link2.FeatureHDR)
	p.mirror = feature("Mirror", "Flip the picture left to right", link2.FeatureMirror)
	p.flip = feature("Upside down", "Flip the picture top to bottom, for a ceiling mount", link2.FeatureFlip)
	toggles.AddStretch()
	body.AddLayout(toggles.QLayout)

	grid := qt.NewQGridLayout2()
	grid.SetHorizontalSpacing(8)
	grid.SetVerticalSpacing(4)
	row := 0
	for _, id := range link2.ImageControls {
		name := map[uint32]string{link2.CtrlBrightness: "Brightness", link2.CtrlContrast: "Contrast",
			link2.CtrlSaturation: "Saturation", link2.CtrlSharpness: "Sharpness", link2.CtrlHue: "Hue"}[id]
		p.image[id] = p.addSlider(grid, row, name, 0, 100, func(v int) string { return fmt.Sprint(v) }, func(v int) {
			p.app.ctl.do(fmt.Sprint(id), func(c *link2.Camera) error { return c.SetControl(id, int32(v)) })
		})
		row++
	}
	body.AddLayout(grid.QLayout)

	p.wbAuto = qt.NewQCheckBox3("Automatic white balance")
	p.wbAuto.OnClicked(func() {
		on := p.wbAuto.IsChecked()
		p.touch("wbauto")
		p.wbTemp.setEnabled(!on)
		p.app.ctl.do("wbauto", func(c *link2.Camera) error { return c.SetControl(link2.CtrlWBAuto, boolInt(on)) })
	})
	body.AddWidget(p.wbAuto.QWidget)
	wbGrid := qt.NewQGridLayout2()
	p.wbTemp = p.addSlider(wbGrid, 0, "Temperature", 2000, 10000, func(v int) string { return fmt.Sprintf("%d K", v) }, func(v int) {
		p.app.ctl.do("wbtemp", func(c *link2.Camera) error { return c.SetControl(link2.CtrlWBTemp, int32(v)) })
	})
	body.AddLayout(wbGrid.QLayout)

	p.aeAuto = qt.NewQCheckBox3("Automatic exposure")
	p.aeAuto.OnClicked(func() {
		on := p.aeAuto.IsChecked()
		p.touch("aeauto")
		p.updateExposureEnabled(on)
		p.app.ctl.do("aeauto", func(c *link2.Camera) error { return c.SetAutoExposure(on) })
	})
	body.AddWidget(p.aeAuto.QWidget)
	aeGrid := qt.NewQGridLayout2()
	aeGrid.SetHorizontalSpacing(8)
	p.ev = p.addSlider(aeGrid, 0, "Compensation", link2.EVMin/10, link2.EVMax/10, func(v int) string { return fmt.Sprintf("%+.1f EV", float64(v)/10) }, func(v int) {
		p.app.ctl.do("ev", func(c *link2.Camera) error { return c.SetEV(v * 10) })
	})
	p.iso = p.addSlider(aeGrid, 1, "ISO", link2.ISOMin, link2.ISOMax, func(v int) string { return fmt.Sprint(v) }, func(v int) {
		p.app.ctl.do("iso", func(c *link2.Camera) error { return c.SetISO(v) })
	})
	p.iso.slider.SetSingleStep(100)
	p.iso.slider.SetPageStep(400)
	p.shutterLabel = qt.NewQLabel3("Shutter")
	aeGrid.AddWidget2(p.shutterLabel.QWidget, 2, 0)
	p.shutter = qt.NewQComboBox2()
	for _, s := range shutterSpeeds {
		p.shutter.AddItem3(fmt.Sprintf("1/%d s", s), qt.NewQVariant4(s))
	}
	p.shutter.OnActivated(func(i int) {
		v := p.shutter.ItemData(i).ToInt()
		p.touch("shutter")
		p.app.ctl.do("shutter", func(c *link2.Camera) error { return c.SetShutter(v) })
	})
	aeGrid.AddWidget3(p.shutter.QWidget, 2, 1, 1, 2)
	body.AddLayout(aeGrid.QLayout)

	p.focusAuto = qt.NewQCheckBox3("Autofocus")
	p.focusAuto.OnClicked(func() {
		on := p.focusAuto.IsChecked()
		p.touch("focusauto")
		p.focus.setEnabled(!on)
		p.app.ctl.do("focusauto", func(c *link2.Camera) error { return c.SetControl(link2.CtrlFocusAuto, boolInt(on)) })
	})
	body.AddWidget(p.focusAuto.QWidget)
	focusGrid := qt.NewQGridLayout2()
	p.focus = p.addSlider(focusGrid, 0, "Focus", 0, 100, func(v int) string { return fmt.Sprint(v) }, func(v int) {
		p.app.ctl.do("focus", func(c *link2.Camera) error { return c.SetControl(link2.CtrlFocus, int32(v)) })
	})
	body.AddLayout(focusGrid.QLayout)

	more := qt.NewQGridLayout2()
	more.SetHorizontalSpacing(8)
	more.AddWidget2(qt.NewQLabel3("Filter").QWidget, 0, 0)
	p.filter = qt.NewQComboBox2()
	for _, f := range link2.Filters {
		p.filter.AddItem3(f.Name, qt.NewQVariant4(int(f.Value)))
	}
	p.filter.OnActivated(func(i int) {
		v := link2.Filter(p.filter.ItemData(i).ToInt())
		p.touch("filter")
		p.app.ctl.do("filter", func(c *link2.Camera) error { return c.SetFilter(v) })
	})
	more.AddWidget2(p.filter.QWidget, 0, 1)
	more.AddWidget2(qt.NewQLabel3("Anti-flicker").QWidget, 1, 0)
	p.flicker = qt.NewQComboBox2()
	p.flicker.OnActivated(func(i int) {
		v := int32(p.flicker.ItemData(i).ToInt())
		p.touch("flicker")
		p.app.ctl.do("flicker", func(c *link2.Camera) error { return c.SetControl(link2.CtrlPowerLine, v) })
	})
	more.AddWidget2(p.flicker.QWidget, 1, 1)
	more.SetColumnStretch(1, 1)
	body.AddLayout(more.QLayout)
	return box
}

func (p *popup) updateExposureEnabled(auto bool) {
	p.ev.setEnabled(auto)
	p.iso.setEnabled(!auto)
	p.shutter.SetEnabled(!auto)
	p.shutterLabel.SetEnabled(!auto)
}

func (p *popup) buildMicrophone(open bool) *qt.QWidget {
	box, body := p.newSection("Microphone", open)
	p.noiseCancel = qt.NewQCheckBox3("Noise cancellation")
	p.noiseCancel.OnClicked(func() {
		on := p.noiseCancel.IsChecked()
		p.touch("noise")
		p.app.ctl.do("noise", func(c *link2.Camera) error { return c.SetNoiseCancel(on) })
	})
	body.AddWidget(p.noiseCancel.QWidget)
	row := qt.NewQHBoxLayout2()
	p.audioLabel = qt.NewQLabel3("Pickup")
	row.AddWidget(p.audioLabel.QWidget)
	p.audioMode = qt.NewQComboBox2()
	for _, m := range link2.AudioModes {
		p.audioMode.AddItem3(m.Name, qt.NewQVariant4(int(m.Value)))
	}
	p.audioMode.OnActivated(func(i int) {
		v := link2.AudioMode(p.audioMode.ItemData(i).ToInt())
		p.touch("audio")
		p.app.ctl.do("audio", func(c *link2.Camera) error { return c.SetAudioMode(v) })
	})
	row.AddWidget2(p.audioMode.QWidget, 1)
	body.AddLayout(row.QLayout)
	return box
}

// addSlider adds a labelled slider to grid row. onChange runs for user
// changes only, while dragging too (the controller coalesces them).
func (p *popup) addSlider(grid *qt.QGridLayout, row int, label string, lo, hi int, format func(int) string, onChange func(int)) *sliderRow {
	r := &sliderRow{label: qt.NewQLabel3(label), slider: qt.NewQSlider3(qt.Horizontal), value: qt.NewQLabel2(), format: format}
	r.slider.SetRange(lo, hi)
	r.label.SetMinimumWidth(96)
	r.value.SetMinimumWidth(56)
	r.value.SetAlignment(qt.AlignRight | qt.AlignVCenter)
	key := "slider:" + label
	r.slider.OnValueChanged(func(v int) {
		r.value.SetText(format(v))
		if p.updating {
			return
		}
		p.touch(key)
		onChange(v)
	})
	grid.AddWidget2(r.label.QWidget, row, 0)
	grid.AddWidget2(r.slider.QWidget, row, 1)
	grid.AddWidget2(r.value.QWidget, row, 2)
	grid.SetColumnStretch(1, 1)
	r.value.SetText(format(lo))
	return r
}

// setSlider shows a polled value, unless the user is dragging the slider or
// just changed it.
func (p *popup) setSlider(r *sliderRow, v int) {
	if r.slider.IsSliderDown() || p.held("slider:"+r.label.Text()) {
		return
	}
	r.slider.SetValue(v)
	r.value.SetText(r.format(r.slider.Value()))
}

func (p *popup) setCheck(cb *qt.QCheckBox, key string, on bool) {
	if !p.held(key) {
		cb.SetChecked(on)
	}
}

func (p *popup) setCombo(cb *qt.QComboBox, key string, v int) {
	if p.held(key) {
		return
	}
	if i := cb.FindData(qt.NewQVariant4(v)); i >= 0 {
		cb.SetCurrentIndex(i)
	} else {
		cb.SetCurrentIndex(-1)
	}
}

func boolInt(on bool) int32 {
	if on {
		return 1
	}
	return 0
}

// cameraChanged sets ranges from a newly opened camera.
func (p *popup) cameraChanged(cam *link2.Camera) {
	p.touched = map[string]time.Time{}
	if cam == nil {
		return
	}
	p.updating = true
	defer func() { p.updating = false }()
	rangeOf := func(r *sliderRow, id uint32) {
		if ctl, ok := cam.Control(id); ok {
			r.slider.SetRange(int(ctl.Min), int(ctl.Max))
			if ctl.Step > 0 {
				r.slider.SetSingleStep(int(ctl.Step))
			}
		}
	}
	for id, r := range p.image {
		rangeOf(r, id)
	}
	rangeOf(p.wbTemp, link2.CtrlWBTemp)
	rangeOf(p.focus, link2.CtrlFocus)
	rangeOf(p.zoom, link2.CtrlZoom)
	p.flicker.Clear()
	if ctl, ok := cam.Control(link2.CtrlPowerLine); ok {
		for i := ctl.Min; i <= ctl.Max; i++ {
			if name, ok := ctl.Menu[i]; ok {
				p.flicker.AddItem3(name, qt.NewQVariant4(int(i)))
			}
		}
	}
	p.audioMode.SetVisible(cam.IsPro())
	p.audioLabel.SetVisible(cam.IsPro())
}

// update shows the latest snapshot.
func (p *popup) update() {
	a := p.app
	s := a.snap
	connected := a.connected()
	p.empty.SetVisible(!connected)
	p.scroll.SetVisible(connected)
	p.privacy.SetVisible(connected)

	icon := iconIdle
	switch {
	case connected && s.privacy:
		icon = iconPrivacy
	case a.streaming():
		icon = iconStreaming
	}
	p.icon.SetPixmap(qt.QIcon_FromTheme(icon).Pixmap2(32, 32))
	status := a.statusText()
	if connected {
		p.name.SetText(s.cam.Name())
		if a.haveState && a.state.Serial != "" {
			p.name.SetToolTip("Serial number " + a.state.Serial + "\n" + s.cam.Path)
		}
	} else {
		p.name.SetText(appTitle)
	}
	if s.err != nil && connected {
		status += " · " + errorText(s.err)
	}
	p.status.SetText(status)
	if !connected {
		return
	}

	p.updating = true
	defer func() { p.updating = false }()
	p.privacy.SetChecked(s.privacy)

	// Framing: the remembered mode is what the buttons show.
	for m, b := range p.modeButtons {
		b.SetChecked(m == s.desired)
	}
	switch {
	case !a.streaming() && s.desired != link2.ModeNormal:
		p.modeNote.SetText(s.desired.String() + " starts when an app uses the camera.")
		p.modeNote.SetVisible(true)
	case a.streaming() && s.quick.Mode == link2.ModeChanging:
		p.modeNote.SetText("Switching…")
		p.modeNote.SetVisible(true)
	default:
		p.modeNote.SetVisible(false)
	}
	tracking := s.desired != link2.ModeNormal

	streaming := a.streaming()
	p.positionNote.SetVisible(!streaming)
	for _, b := range p.padButtons {
		b.SetEnabled(streaming && !s.privacy)
	}
	p.zoom.setEnabled(streaming && !s.privacy)
	p.presetAdd.SetEnabled(streaming)
	p.updatePresets(streaming && !s.privacy)

	if !a.haveState {
		return
	}
	st := a.state
	p.setCombo(p.speed, "speed", int(st.TrackSpeed))
	p.setCombo(p.framing, "framing", int(st.Framing))
	p.speed.SetEnabled(tracking)
	p.framing.SetEnabled(tracking)

	if streaming {
		if !p.held("pantilt") {
			p.pan, p.tilt = st.Controls[link2.CtrlPan], st.Controls[link2.CtrlTilt]
		}
		p.setSlider(p.zoom, int(st.Controls[link2.CtrlZoom]))
	}

	master := st.Feature(link2.FeatureGestures)
	if !p.held("gestures") {
		p.gestures.SetChecked(master)
		p.updateGestureEnabled(master)
	}
	p.setCheck(p.gesturePalm, fmt.Sprintf("gesture%d", link2.GesturePalm), st.Gestures&link2.GesturePalm != 0)
	p.setCheck(p.gestureL, fmt.Sprintf("gesture%d", link2.GestureL), st.Gestures&link2.GestureL != 0)
	p.setCheck(p.gestureV, fmt.Sprintf("gesture%d", link2.GestureV), st.Gestures&link2.GestureV != 0)

	p.setCheck(p.hdr, fmt.Sprintf("feature%d", link2.FeatureHDR), st.Feature(link2.FeatureHDR))
	p.setCheck(p.mirror, fmt.Sprintf("feature%d", link2.FeatureMirror), st.Feature(link2.FeatureMirror))
	p.setCheck(p.flip, fmt.Sprintf("feature%d", link2.FeatureFlip), st.Feature(link2.FeatureFlip))
	for id, r := range p.image {
		p.setSlider(r, int(st.Controls[id]))
	}
	wbAuto := st.Controls[link2.CtrlWBAuto] != 0
	if !p.held("wbauto") {
		p.wbAuto.SetChecked(wbAuto)
		p.wbTemp.setEnabled(!wbAuto)
	}
	p.setSlider(p.wbTemp, int(st.Controls[link2.CtrlWBTemp]))
	if !p.held("aeauto") {
		p.aeAuto.SetChecked(!st.AEManual)
		p.updateExposureEnabled(!st.AEManual)
	}
	p.setSlider(p.ev, int(st.EV)/10)
	p.setSlider(p.iso, int(st.ISO))
	p.setCombo(p.shutter, "shutter", nearestShutter(int(st.Shutter)))
	focusAuto := st.Controls[link2.CtrlFocusAuto] != 0
	if !p.held("focusauto") {
		p.focusAuto.SetChecked(focusAuto)
		p.focus.setEnabled(!focusAuto)
	}
	p.setSlider(p.focus, int(st.Controls[link2.CtrlFocus]))
	p.setCombo(p.filter, "filter", int(st.Filter))
	p.setCombo(p.flicker, "flicker", int(st.Controls[link2.CtrlPowerLine]))

	p.setCheck(p.noiseCancel, "noise", st.NoiseCancel)
	if st.HasAudio {
		p.setCombo(p.audioMode, "audio", int(st.AudioMode))
	}
}

// nearestShutter maps a measured shutter speed (the camera reports values
// between the listed ones in auto exposure) to the closest listed one.
func nearestShutter(v int) int {
	best := shutterSpeeds[0]
	for _, s := range shutterSpeeds {
		if abs(s-v) < abs(best-v) {
			best = s
		}
	}
	return best
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// movePanTilt nudges the gimbal.
func (p *popup) movePanTilt(dPan, dTilt int32) {
	cam := p.app.snap.cam
	if cam == nil {
		return
	}
	panCtl, ok1 := cam.Control(link2.CtrlPan)
	tiltCtl, ok2 := cam.Control(link2.CtrlTilt)
	if !ok1 || !ok2 {
		return
	}
	p.touch("pantilt")
	p.pan = panCtl.Snap(p.pan + dPan)
	p.tilt = tiltCtl.Snap(p.tilt + dTilt)
	pan, tilt := p.pan, p.tilt
	p.app.ctl.do("pantilt", func(c *link2.Camera) error {
		if err := c.SetControl(link2.CtrlPan, pan); err != nil {
			return err
		}
		return c.SetControl(link2.CtrlTilt, tilt)
	})
}

// home centres the gimbal and zooms out.
func (p *popup) home() {
	p.touch("pantilt")
	p.pan, p.tilt = 0, 0
	p.updating = true
	p.zoom.slider.SetValue(100)
	p.updating = false
	p.touch("slider:Zoom")
	p.app.ctl.do("pantilt", func(c *link2.Camera) error {
		return joinErrs(c.SetControl(link2.CtrlZoom, 100), c.SetControl(link2.CtrlPan, 0), c.SetControl(link2.CtrlTilt, 0))
	})
}

// nudgeZoom changes the zoom by step hundredths (tray icon scrolling).
func (p *popup) nudgeZoom(step int32) {
	v := p.zoom.slider.Value() + int(step)
	if !p.held("slider:Zoom") && p.app.haveState {
		v = int(p.app.state.Controls[link2.CtrlZoom]) + int(step)
	}
	// The slider's own change handler sends the value.
	p.zoom.slider.SetValue(v)
}

// presetApplied shows a recalled preset's position at once.
func (p *popup) presetApplied(pr Preset) {
	p.touch("pantilt")
	p.pan, p.tilt = pr.Pan, pr.Tilt
	p.updating = true
	p.zoom.slider.SetValue(int(pr.Zoom))
	p.updating = false
	p.touch("slider:Zoom")
}

func (p *popup) savePreset() {
	name := strings.TrimSpace(p.presetName.Text())
	p.presetName.SetVisible(false)
	p.presetSave.SetVisible(false)
	p.presetAdd.SetVisible(true)
	if name == "" || !p.app.streaming() {
		return
	}
	presets := p.app.ctl.config().Presets
	pr := Preset{Name: name, Pan: p.pan, Tilt: p.tilt, Zoom: int32(p.zoom.slider.Value())}
	replaced := false
	for i := range presets {
		if presets[i].Name == name {
			presets[i], replaced = pr, true
		}
	}
	if !replaced {
		presets = append(presets, pr)
	}
	p.app.ctl.setPresets(presets)
	p.presetKey = ""
	p.update()
	p.app.updateTray()
}

// updatePresets rebuilds the preset buttons when the list changed.
func (p *popup) updatePresets(usable bool) {
	presets := p.app.ctl.config().Presets
	key := fmt.Sprint(usable, len(presets))
	for _, pr := range presets {
		key += "\x00" + pr.Name
	}
	if key == p.presetKey {
		return
	}
	p.presetKey = key
	for p.presetGrid.Count() > 0 {
		item := p.presetGrid.TakeAt(0)
		if w := item.Widget(); w != nil {
			w.Hide()
			w.DeleteLater()
		}
	}
	if len(presets) == 0 {
		l := note("No saved positions yet.")
		p.presetGrid.AddWidget2(l.QWidget, 0, 0)
		l.Show()
		return
	}
	for i, pr := range presets {
		b := qt.NewQPushButton3(pr.Name)
		b.SetEnabled(usable)
		b.SetToolTip(fmt.Sprintf("Pan %.0f°, tilt %.0f°, zoom %.1f× · right-click to update or delete",
			float64(pr.Pan)/arcsecPerDegree, float64(pr.Tilt)/arcsecPerDegree, float64(pr.Zoom)/100))
		b.OnClicked(func() { p.app.gotoPreset(i) })
		b.SetContextMenuPolicy(qt.CustomContextMenu)
		b.OnCustomContextMenuRequested(func(pos *qt.QPoint) {
			menu := qt.NewQMenu(b.QWidget)
			update := menu.AddAction2(qt.QIcon_FromTheme("document-save"), "Update to Current Position")
			update.SetEnabled(p.app.streaming())
			update.OnTriggered(func() {
				list := p.app.ctl.config().Presets
				if i < len(list) {
					list[i].Pan, list[i].Tilt, list[i].Zoom = p.pan, p.tilt, int32(p.zoom.slider.Value())
					p.app.ctl.setPresets(list)
				}
			})
			menu.AddAction2(qt.QIcon_FromTheme("edit-delete"), "Delete").OnTriggered(func() {
				list := p.app.ctl.config().Presets
				if i < len(list) {
					p.app.ctl.setPresets(append(list[:i], list[i+1:]...))
					p.presetKey = ""
					p.update()
					p.app.updateTray()
				}
			})
			menu.Popup(b.MapToGlobalWithQPoint(pos))
		})
		p.presetGrid.AddWidget2(b.QWidget, i/3, i%3)
		b.Show()
	}
}

// resetPicture puts the picture settings back to the camera's defaults.
func (p *popup) resetPicture() {
	p.touched = map[string]time.Time{}
	p.app.ctl.do("reset", func(c *link2.Camera) error { return c.ResetImage() })
}

func joinErrs(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func errorText(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i >= 0 && len(s)-i < 60 {
		s = s[i+2:]
	}
	return s
}

func (p *popup) hide() {
	if p.w.IsVisible() {
		p.w.Hide()
		p.hiddenAt = time.Now()
		p.app.ctl.setVisible(false)
	}
}

// toggleAt opens the popup for a tray click at global (x, y), or closes it.
func (p *popup) toggleAt(x, y int32, activationToken string) {
	if !p.anchored {
		p.present()
		return
	}
	if p.w.IsVisible() {
		p.hide()
		return
	}
	if time.Since(p.hiddenAt) < popupReopenGuard {
		return
	}
	if activationToken != "" {
		// Qt's Wayland backend activates the next window it maps with it.
		_ = os.Setenv("XDG_ACTIVATION_TOKEN", activationToken)
	}
	p.lastX, p.lastY = x, y
	p.present()
}

// present shows the popup next to the last tray click, or for an ordinary
// window wherever the window manager puts it.
func (p *popup) present() {
	if p.anchored {
		p.place(p.lastX, p.lastY)
	}
	p.app.ctl.setVisible(true)
	p.w.Show()
	p.w.Raise()
	p.w.ActivateWindow()
}

// place positions the hidden popup for a click at (x, y). Without a click
// position (0, 0) it goes to the primary screen's bottom right corner, where
// the tray usually is.
func (p *popup) place(x, y int32) {
	screen := qt.QGuiApplication_PrimaryScreen()
	if x != 0 || y != 0 {
		if s := qt.QGuiApplication_ScreenAt(qt.NewQPoint2(int(x), int(y))); s != nil {
			screen = s
		}
	}
	if screen == nil {
		return
	}
	// Layer-shell margins are relative to the area other surfaces (panels)
	// leave free, so the popup is placed within the full screen and the
	// compositor keeps it clear of the panel.
	g := screen.AvailableGeometry()
	if p.layerShell {
		g = screen.Geometry()
	}
	area := rect{x: g.X(), y: g.Y(), w: g.Width(), h: g.Height()}
	if x == 0 && y == 0 {
		x, y = int32(area.x+area.w), int32(area.y+area.h)
	}
	pl := popupPlacement(int(x), int(y), area, popupWidth, popupHeight)
	if p.layerShell {
		p.w.WinId() // create the QWindow before its first show
		layerShellPlace(p.w.WindowHandle(), screen, pl)
		// Qt never learns where the compositor put a layer-shell surface and
		// takes it to be at the global origin. Menus opened from the popup
		// are placed in global coordinates and kept on the screen Qt thinks
		// they are on, so on any screen but the first they landed off to the
		// side. Tell Qt where the popup is: the same placement within the
		// area the panels leave free, which is where the compositor puts it.
		a := screen.AvailableGeometry()
		free := popupPlacement(int(x), int(y), rect{x: a.X(), y: a.Y(), w: a.Width(), h: a.Height()}, popupWidth, popupHeight)
		p.w.WindowHandle().SetPosition2(free.x, free.y)
		return
	}
	p.w.Move(pl.x, pl.y)
}
