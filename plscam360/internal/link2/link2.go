// Package link2 controls an Insta360 Link 2 family camera (Link 2, 2C, 2 Pro,
// 2C Pro) through its UVC extension units and standard V4L2 controls.
//
// The protocol is documented in docs/protocol.md, with its sources.
package link2

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/FoxDenHome/core/plscam360/internal/uvc"
)

// Vendor is Insta360's USB vendor ID.
const Vendor = 0x2e1a

// Product IDs of the Link 2 family.
const (
	ProductLink2     = 0x4c04
	ProductLink2C    = 0x4c05
	ProductLink2Pro  = 0x4c06
	ProductLink2CPro = 0x4c07
)

// ProductName names a product ID.
func ProductName(product uint16) string {
	switch product {
	case ProductLink2:
		return "Insta360 Link 2"
	case ProductLink2C:
		return "Insta360 Link 2C"
	case ProductLink2Pro:
		return "Insta360 Link 2 Pro"
	case ProductLink2CPro:
		return "Insta360 Link 2C Pro"
	default:
		return fmt.Sprintf("Insta360 camera (%04x)", product)
	}
}

// Extension unit GUIDs. Unit IDs are assigned by the firmware, so units are
// looked up by GUID.
var (
	guidControl = uvc.MustGUID("FAF1672D-B71B-4793-8C91-7B1C9B7F95F8")
	guidAux     = uvc.MustGUID("E307E649-4618-A3FF-82FC-2D8B5F216773")
	guidAI      = uvc.MustGUID("A8BD5DF2-1A98-474E-8DD0-D92672D194FA")
)

// Control unit selectors.
const (
	selViewState   = 0x02 // 61 bytes: mode request (write) / view state (read)
	selGestures    = 0x05 // u8 bitmask
	selNoiseCancel = 0x07 // u8 0/1
	selExposureEV  = 0x09 // i16, hundredths of a stop
	selDeviceState = 0x0b // 5 bytes, byte 3: streaming
	selSerial      = 0x0c // 32 bytes, NUL-padded
	selTrackSpeed  = 0x12 // u8
	selFraming     = 0x13 // u8
	selISO         = 0x19 // u16
	selFeatures    = 0x1b // u16 bitset
	selShutter     = 0x1d // u16, denominator of a second
	selAEMode      = 0x1e // u8: 1 manual, 2 auto
)

// Aux unit selectors.
const (
	auxPrivacy   = 0x0f // write 1/0; reads back 2
	auxFilter    = 0x16 // u8
	auxAudioMode = 0x1f // u8 (Pro models)
)

// Feature bits of selFeatures. Bits 5 and 13 re-enumerate the camera; they
// are never changed here.
const (
	FeatureAIZoom         uint16 = 1 << 0
	FeatureHDR            uint16 = 1 << 2
	FeatureMirror         uint16 = 1 << 3
	FeatureGestures       uint16 = 1 << 4
	FeaturePrivacyMuteMic uint16 = 1 << 11
	FeatureFlip           uint16 = 1 << 12

	// featuresRestart are the bits that restart the camera.
	featuresRestart uint16 = 1<<5 | 1<<13
)

// Gesture bits of selGestures.
const (
	GesturePalm uint8 = 1 << 1 // start / stop tracking
	GestureL    uint8 = 1 << 2 // zoom
	GestureV    uint8 = 1 << 3 // whiteboard
	gestureMask       = GesturePalm | GestureL | GestureV
)

// Mode is the camera's framing mode.
type Mode uint8

// Framing modes (the Link Controller's VideoModeType).
const (
	ModeNormal      Mode = 0
	ModeTracking    Mode = 1 // "auto composition": follows a person
	ModeOverhead    Mode = 5
	ModeDeskView    Mode = 6
	ModeAutoFraming Mode = 7 // keeps everyone in frame
	// ModeChanging is reported while a mode change is pending.
	ModeChanging Mode = 0xff
)

// Modes are the modes offered, in menu order.
//
// Left out: whiteboard needs a corner geometry nobody has decoded; on a
// Link 2 Pro (firmware v0.2.9.8) DeskView fails to start (status 0x11) and
// overhead switches privacy mode on instead (docs/protocol.md).
var Modes = []Mode{ModeNormal, ModeTracking, ModeAutoFraming}

func (m Mode) String() string {
	switch m {
	case ModeNormal:
		return "Normal"
	case ModeTracking:
		return "AI Tracking"
	case ModeOverhead:
		return "Overhead"
	case ModeDeskView:
		return "DeskView"
	case ModeAutoFraming:
		return "Auto Framing"
	case ModeChanging:
		return "Changing…"
	default:
		return fmt.Sprintf("Mode %d", uint8(m))
	}
}

// TrackSpeed is how fast tracking follows.
type TrackSpeed uint8

// Tracking speeds.
const (
	TrackFast   TrackSpeed = 0
	TrackNormal TrackSpeed = 1
	TrackSlow   TrackSpeed = 2
)

// Framing is how much of a tracked person is kept in frame.
type Framing uint8

// Framings.
const (
	FramingHead      Framing = 1
	FramingHalfBody  Framing = 2
	FramingWholeBody Framing = 3
)

// Filter is a colour filter applied by the camera.
type Filter uint8

// Filters (the SDK's FilterMode).
var Filters = []struct {
	Value Filter
	Name  string
}{
	{0, "None"}, {3, "Portrait"}, {4, "Daylight"}, {5, "Vintage 1"},
	{6, "Vintage 2"}, {7, "Neon"}, {8, "Clear"},
}

// AudioMode is the microphone pickup pattern on Pro models.
type AudioMode uint8

// Audio modes.
var AudioModes = []struct {
	Value AudioMode
	Name  string
}{
	{0, "Standard"}, {1, "Wide"}, {2, "Focus"}, {3, "Original"},
}

// Timing rules of the firmware.
const (
	// writeSpacing: writes closer together than ~50 ms are dropped.
	writeSpacing = 120 * time.Millisecond
	// ModeSettle is how long a mode change takes before it reads back.
	ModeSettle = 2 * time.Second
)

// V4L2 control IDs (linux/v4l2-controls.h).
const (
	CtrlBrightness uint32 = 0x00980900
	CtrlContrast   uint32 = 0x00980901
	CtrlSaturation uint32 = 0x00980902
	CtrlHue        uint32 = 0x00980903
	CtrlWBAuto     uint32 = 0x0098090c
	CtrlPowerLine  uint32 = 0x00980918
	CtrlWBTemp     uint32 = 0x0098091a
	CtrlSharpness  uint32 = 0x0098091b
	CtrlPan        uint32 = 0x009a0908
	CtrlTilt       uint32 = 0x009a0909
	CtrlFocus      uint32 = 0x009a090a
	CtrlFocusAuto  uint32 = 0x009a090c
	CtrlZoom       uint32 = 0x009a090d
)

// ImageControls are the V4L2 picture controls offered, in display order.
var ImageControls = []uint32{CtrlBrightness, CtrlContrast, CtrlSaturation, CtrlSharpness, CtrlHue}

// ErrNotFound means no Link 2 camera is connected.
var ErrNotFound = errors.New("no Insta360 Link 2 camera found")

// Camera is an open Link 2 camera.
type Camera struct {
	Product uint16
	Path    string
	USBPath string

	dev              *uvc.Device
	control, aux, ai uint8
	hasAux, hasAI    bool
	writeMu          sync.Mutex
	lastWrite        time.Time
	controls         map[uint32]uvc.Control
}

// Find returns the capture nodes of connected Link 2 cameras.
func Find() ([]uvc.Node, error) {
	nodes, err := uvc.FindNodes(Vendor)
	if err != nil {
		return nil, err
	}
	var out []uvc.Node
	for _, n := range nodes {
		if _, ok := n.Units[guidControl]; ok {
			out = append(out, n)
		}
	}
	return out, nil
}

// OpenFirst opens the first connected camera.
func OpenFirst() (*Camera, error) {
	nodes, err := Find()
	if err != nil {
		return nil, err
	}
	lastErr := ErrNotFound
	for _, n := range nodes {
		c, err := Open(n)
		if err == nil {
			return c, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// Open opens node, if it is a camera's capture node.
func Open(n uvc.Node) (*Camera, error) {
	dev, err := uvc.Open(n.Path)
	if err != nil {
		return nil, err
	}
	capture, _, err := dev.IsCapture()
	if err != nil || !capture {
		_ = dev.Close()
		if err == nil {
			err = fmt.Errorf("%s is not a capture node", n.Path)
		}
		return nil, err
	}
	c := &Camera{Product: n.Product, Path: n.Path, USBPath: n.USBPath, dev: dev, controls: map[uint32]uvc.Control{}}
	c.control = n.Units[guidControl]
	c.aux, c.hasAux = n.Units[guidAux]
	c.ai, c.hasAI = n.Units[guidAI]
	for _, id := range []uint32{CtrlBrightness, CtrlContrast, CtrlSaturation, CtrlHue, CtrlWBAuto, CtrlPowerLine,
		CtrlWBTemp, CtrlSharpness, CtrlPan, CtrlTilt, CtrlFocus, CtrlFocusAuto, CtrlZoom} {
		if ctl, err := dev.QueryControl(id); err == nil {
			c.controls[id] = ctl
		}
	}
	return c, nil
}

// Close closes the camera.
func (c *Camera) Close() error {
	return c.dev.Close()
}

// Name is the camera's product name.
func (c *Camera) Name() string {
	return ProductName(c.Product)
}

// IsPro reports whether the camera is a Pro model (audio pickup modes).
func (c *Camera) IsPro() bool {
	return c.Product == ProductLink2Pro || c.Product == ProductLink2CPro
}

// HasGimbal reports whether the camera pans and tilts physically (the 2C
// models crop instead).
func (c *Camera) HasGimbal() bool {
	return c.Product == ProductLink2 || c.Product == ProductLink2Pro
}

// Control describes a V4L2 control, with ok false if the camera lacks it.
func (c *Camera) Control(id uint32) (uvc.Control, bool) {
	ctl, ok := c.controls[id]
	return ctl, ok
}

// write sends an extension unit write, spaced from the previous one.
func (c *Camera) write(unit, sel uint8, data []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if wait := writeSpacing - time.Since(c.lastWrite); wait > 0 {
		time.Sleep(wait)
	}
	err := c.dev.XUSet(unit, sel, data)
	c.lastWrite = time.Now()
	return err
}

func (c *Camera) getU8(unit, sel uint8) (uint8, error) {
	b, err := c.dev.XUGet(unit, sel)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}

func (c *Camera) getU16(unit, sel uint8) (uint16, error) {
	b, err := c.dev.XUGet(unit, sel)
	if err != nil {
		return 0, err
	}
	if len(b) < 2 {
		return 0, fmt.Errorf("unit %d selector 0x%02x: short payload", unit, sel)
	}
	return binary.LittleEndian.Uint16(b), nil
}

// setValue writes a 1- or 2-byte value at the selector's full length.
func (c *Camera) setValue(unit, sel uint8, v uint16) error {
	n, err := c.dev.XULen(unit, sel)
	if err != nil {
		return err
	}
	b := make([]byte, n)
	b[0] = byte(v)
	if n > 1 {
		b[1] = byte(v >> 8)
	}
	return c.write(unit, sel, b)
}

func (c *Camera) auxUnit() (uint8, error) {
	if !c.hasAux {
		return 0, errors.New("camera has no auxiliary extension unit")
	}
	return c.aux, nil
}

// State is a snapshot of the camera's settings.
type State struct {
	Serial    string
	Streaming bool

	Mode       Mode
	ModeStatus uint8
	Privacy    bool
	// ViewPan, ViewTilt are the gimbal's real angles in tenths of a degree,
	// ViewZoom the zoom in hundredths (from the view state). Unlike the V4L2
	// controls they are live while the camera is idle and parked.
	ViewPan, ViewTilt int32
	ViewZoom          uint16

	Features   uint16
	Gestures   uint8
	TrackSpeed TrackSpeed
	Framing    Framing

	NoiseCancel bool
	AudioMode   AudioMode
	HasAudio    bool
	Filter      Filter

	AEManual bool
	EV       int16 // hundredths of a stop
	ISO      uint16
	Shutter  uint16

	// Controls are the V4L2 control values by ID.
	Controls map[uint32]int32
	// Inactive marks V4L2 controls the camera currently ignores (manual
	// white balance with auto on, manual focus with autofocus on).
	Inactive map[uint32]bool
}

// Feature reports a feature bit.
func (s *State) Feature(bit uint16) bool { return s.Features&bit != 0 }

// Read reads every setting. Settings that fail to read are left zero; the
// first error is returned along with the rest.
func (c *Camera) Read() (State, error) {
	var first error
	keep := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	s := State{Controls: map[uint32]int32{}, Inactive: map[uint32]bool{}}

	if b, err := c.dev.XUGet(c.control, selSerial); err == nil {
		s.Serial = strings.TrimRight(string(b), "\x00 ")
	} else {
		keep(err)
	}
	if b, err := c.dev.XUGet(c.control, selDeviceState); err == nil && len(b) >= 4 {
		s.Streaming = b[3] != 0
	} else {
		keep(err)
	}
	if b, err := c.dev.XUGet(c.control, selViewState); err == nil {
		v := parseViewState(b)
		s.Mode, s.ModeStatus, s.Privacy = v.mode, v.status, v.privacy
		s.ViewPan, s.ViewTilt, s.ViewZoom = v.pan, v.tilt, v.zoom
	} else {
		keep(err)
	}
	var err error
	s.Features, err = c.getU16(c.control, selFeatures)
	keep(err)
	var g, ts, fr, nc, ae uint8
	g, err = c.getU8(c.control, selGestures)
	keep(err)
	s.Gestures = g & gestureMask
	ts, err = c.getU8(c.control, selTrackSpeed)
	keep(err)
	s.TrackSpeed = TrackSpeed(ts)
	fr, err = c.getU8(c.control, selFraming)
	keep(err)
	s.Framing = Framing(fr)
	nc, err = c.getU8(c.control, selNoiseCancel)
	keep(err)
	s.NoiseCancel = nc != 0
	ae, err = c.getU8(c.control, selAEMode)
	keep(err)
	s.AEManual = ae == 1
	var ev uint16
	ev, err = c.getU16(c.control, selExposureEV)
	keep(err)
	s.EV = int16(ev)
	s.ISO, err = c.getU16(c.control, selISO)
	keep(err)
	s.Shutter, err = c.getU16(c.control, selShutter)
	keep(err)

	if c.hasAux {
		f, err := c.getU8(c.aux, auxFilter)
		keep(err)
		s.Filter = Filter(f)
		if c.IsPro() {
			if a, err := c.getU8(c.aux, auxAudioMode); err == nil {
				s.AudioMode, s.HasAudio = AudioMode(a), true
			}
		}
	}

	for id, ctl := range c.controls {
		v, err := c.dev.GetControl(id)
		if err != nil {
			keep(err)
			continue
		}
		s.Controls[id] = v
		// Re-query flags: "inactive" follows the auto switches.
		if q, err := c.dev.QueryControl(id); err == nil {
			s.Inactive[id] = q.Inactive
		} else {
			s.Inactive[id] = ctl.Inactive
		}
	}
	return s, first
}

// viewState is the decoded read layout of selViewState.
type viewState struct {
	mode      Mode
	status    uint8
	pan, tilt int32
	zoom      uint16
	privacy   bool
}

func parseViewState(b []byte) viewState {
	var v viewState
	if len(b) < 2 {
		return v
	}
	v.mode, v.status = Mode(b[0]), b[1]
	// Tracking written as 2 by older tools reads back as auto composition.
	if v.mode == 2 {
		v.mode = ModeTracking
	}
	if len(b) >= 52 {
		v.pan = int32(binary.LittleEndian.Uint32(b[38:]))
		v.tilt = int32(binary.LittleEndian.Uint32(b[42:]))
		v.zoom = binary.LittleEndian.Uint16(b[50:])
	}
	if len(b) >= 55 {
		v.privacy = b[54]&1 != 0
	}
	return v
}

// modeRequest turns a view state read into a request for mode m: byte 0
// is the mode, byte 1 (status) is cleared, and everything else is sent back
// as read, so the gimbal targets where it is. This read-modify-write is
// what was verified on a Link 2 Pro (firmware v0.2.9.8).
//
// Two other layouts failed on that camera (docs/protocol.md): the Windows
// app's (pan, tilt and roll of 3610 for "keep", host pitch -450) crashed it
// into a USB reset, and clearing the flags at bytes 54–55 left a tracking
// request stuck at 0xff.
func modeRequest(cur []byte, m Mode) []byte {
	b := append([]byte(nil), cur...)
	b[0] = byte(m)
	b[1] = 0
	return b
}

// SetMode requests a framing mode. The camera only acts on it while a
// stream is open; otherwise it is ignored (and reads back as changing).
// A switch takes about a second and a half: read the state back after
// ModeSettle, not sooner.
func (c *Camera) SetMode(m Mode) error {
	cur, err := c.dev.XUGet(c.control, selViewState)
	if err != nil {
		return err
	}
	if len(cur) < 2 {
		return fmt.Errorf("view state is %d bytes", len(cur))
	}
	return c.write(c.control, selViewState, modeRequest(cur, m))
}

// SetFeature turns a feature bit on or off, leaving the others as the
// camera has them.
func (c *Camera) SetFeature(bit uint16, on bool) error {
	if bit&featuresRestart != 0 {
		return errors.New("refusing to change a feature bit that restarts the camera")
	}
	cur, err := c.getU16(c.control, selFeatures)
	if err != nil {
		return err
	}
	next := cur &^ bit
	if on {
		next |= bit
	}
	if next == cur {
		return nil
	}
	return c.setValue(c.control, selFeatures, next)
}

// SetGesture turns one gesture on or off.
func (c *Camera) SetGesture(bit uint8, on bool) error {
	cur, err := c.getU8(c.control, selGestures)
	if err != nil {
		return err
	}
	next := cur & gestureMask &^ bit
	if on {
		next |= bit
	}
	return c.setValue(c.control, selGestures, uint16(next))
}

// SetTrackSpeed sets how fast tracking follows.
func (c *Camera) SetTrackSpeed(s TrackSpeed) error {
	if s > TrackSlow {
		return fmt.Errorf("bad tracking speed %d", s)
	}
	return c.setValue(c.control, selTrackSpeed, uint16(s))
}

// SetFraming sets how much of a tracked person stays in frame.
func (c *Camera) SetFraming(f Framing) error {
	if f < FramingHead || f > FramingWholeBody {
		return fmt.Errorf("bad framing %d", f)
	}
	return c.setValue(c.control, selFraming, uint16(f))
}

// SetNoiseCancel turns the microphone's noise cancellation on or off.
func (c *Camera) SetNoiseCancel(on bool) error {
	return c.setValue(c.control, selNoiseCancel, boolValue(on))
}

// SetAudioMode sets the microphone pickup mode (Pro models).
func (c *Camera) SetAudioMode(m AudioMode) error {
	aux, err := c.auxUnit()
	if err != nil {
		return err
	}
	if m > 3 {
		return fmt.Errorf("bad audio mode %d", m)
	}
	return c.setValue(aux, auxAudioMode, uint16(m))
}

// SetFilter sets the colour filter.
func (c *Camera) SetFilter(f Filter) error {
	aux, err := c.auxUnit()
	if err != nil {
		return err
	}
	for _, known := range Filters {
		if known.Value == f {
			return c.setValue(aux, auxFilter, uint16(f))
		}
	}
	return fmt.Errorf("bad filter %d", f)
}

// SetPrivacy parks the gimbal facing down and blanks the picture (on), or
// brings the camera back (off).
func (c *Camera) SetPrivacy(on bool) error {
	aux, err := c.auxUnit()
	if err != nil {
		return err
	}
	return c.setValue(aux, auxPrivacy, boolValue(on))
}

// Exposure limits that make a visible difference.
const (
	EVMin      = -300
	EVMax      = 300
	ISOMin     = 100
	ISOMax     = 6400
	ShutterMin = 25
	ShutterMax = 8000
)

// SetAutoExposure switches automatic exposure on, or off keeping the
// current ISO and shutter (written back first so the picture holds still).
func (c *Camera) SetAutoExposure(on bool) error {
	if on {
		return c.setValue(c.control, selAEMode, 2)
	}
	iso, err1 := c.getU16(c.control, selISO)
	shutter, err2 := c.getU16(c.control, selShutter)
	if err1 == nil && err2 == nil {
		_ = c.setValue(c.control, selISO, uint16(clamp(int(iso), ISOMin, ISOMax)))
		_ = c.setValue(c.control, selShutter, uint16(clamp(int(shutter), ShutterMin, ShutterMax)))
	}
	return c.setValue(c.control, selAEMode, 1)
}

// SetEV sets exposure compensation in hundredths of a stop.
func (c *Camera) SetEV(ev int) error {
	return c.setValue(c.control, selExposureEV, uint16(int16(clamp(ev, EVMin, EVMax))))
}

// SetISO sets the manual-exposure ISO.
func (c *Camera) SetISO(iso int) error {
	return c.setValue(c.control, selISO, uint16(clamp(iso, ISOMin, ISOMax)))
}

// SetShutter sets the manual-exposure shutter speed as 1/denominator s.
func (c *Camera) SetShutter(denominator int) error {
	return c.setValue(c.control, selShutter, uint16(clamp(denominator, ShutterMin, ShutterMax)))
}

// SetControl writes a V4L2 control, clamped and snapped to its range.
func (c *Camera) SetControl(id uint32, v int32) error {
	ctl, ok := c.controls[id]
	if !ok {
		return fmt.Errorf("camera has no control 0x%08x", id)
	}
	return c.dev.SetControl(id, ctl.Snap(v))
}

// GetControl reads a V4L2 control.
func (c *Camera) GetControl(id uint32) (int32, error) {
	return c.dev.GetControl(id)
}

// ResetImage puts the picture controls, white balance and focus back to
// their defaults, and turns automatic exposure, compensation and the filter
// back to neutral.
func (c *Camera) ResetImage() error {
	var errs []error
	for _, id := range append(append([]uint32{}, ImageControls...), CtrlWBAuto, CtrlFocusAuto) {
		if ctl, ok := c.controls[id]; ok {
			errs = append(errs, c.dev.SetControl(id, ctl.Default))
		}
	}
	errs = append(errs, c.SetAutoExposure(true), c.SetEV(0))
	if c.hasAux {
		errs = append(errs, c.SetFilter(0))
	}
	return errors.Join(errs...)
}

func boolValue(on bool) uint16 {
	if on {
		return 1
	}
	return 0
}

func clamp(v, lo, hi int) int {
	return min(max(v, lo), hi)
}

// Quick is the part of the state polled often: whether an app streams, the
// framing mode and privacy.
type Quick struct {
	Streaming  bool
	Mode       Mode
	ModeStatus uint8
	Privacy    bool
}

// ReadQuick reads Quick (two requests).
func (c *Camera) ReadQuick() (Quick, error) {
	var q Quick
	b, err := c.dev.XUGet(c.control, selDeviceState)
	if err != nil {
		return q, err
	}
	if len(b) >= 4 {
		q.Streaming = b[3] != 0
	}
	b, err = c.dev.XUGet(c.control, selViewState)
	if err != nil {
		return q, err
	}
	v := parseViewState(b)
	q.Mode, q.ModeStatus, q.Privacy = v.mode, v.status, v.privacy
	return q, nil
}

// Quick returns the quick part of a full state.
func (s *State) Quick() Quick {
	return Quick{Streaming: s.Streaming, Mode: s.Mode, ModeStatus: s.ModeStatus, Privacy: s.Privacy}
}
