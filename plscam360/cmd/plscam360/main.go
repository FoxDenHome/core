// Command plscam360 controls an Insta360 Link 2 camera: a Plasma tray app
// (the default), and status / set commands for scripts.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/FoxDenHome/core/plscam360/internal/gui"
	"github.com/FoxDenHome/core/plscam360/internal/link2"
	"github.com/FoxDenHome/core/plscam360/internal/uvc"
)

func hold(args []string) error {
	secs := 30
	if len(args) > 0 {
		n, err := strconv.Atoi(args[0])
		if err != nil {
			return err
		}
		secs = n
	}
	c, err := link2.OpenFirst()
	if err != nil {
		return err
	}
	path := c.Path
	_ = c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(secs)*time.Second)
	defer cancel()
	if os.Getenv("PLSCAM360_DEBUG") != "" {
		uvc.Debug = func(seq, size, flags uint32, revents int16) {
			if seq%30 == 0 || flags&0x40 != 0 || revents != 1 {
				fmt.Fprintf(os.Stderr, "%s frame %d size %d flags 0x%x poll 0x%x\n", time.Now().Format("15:04:05.000"), seq, size, flags, revents)
			}
		}
	}
	return uvc.Hold(ctx, path, func() { fmt.Fprintln(os.Stderr, "streaming") })
}

func usage() {
	fmt.Fprintf(os.Stderr, `Usage: plscam360 [command]

Commands:
  gui                  tray app (the default)
  status               print the camera's settings
  set NAME=VALUE ...   change settings (see "plscam360 set -h")
`)
}

func main() {
	flag.Usage = usage
	flag.Parse()
	cmd := "gui"
	if flag.NArg() > 0 {
		cmd = flag.Arg(0)
	}
	args := flag.Args()
	if len(args) > 0 {
		args = args[1:]
	}
	var err error
	switch cmd {
	case "gui":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		err = gui.Run(ctx)
		stop()
	case "status":
		err = status()
	case "set":
		err = set(args)
	case "hold":
		// Debugging: keep a stream open (frames discarded) for N seconds.
		err = hold(args)
	case "help", "-h", "--help":
		usage()
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "plscam360:", err)
		os.Exit(1)
	}
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func status() error {
	c, err := link2.OpenFirst()
	if err != nil {
		return err
	}
	defer c.Close()
	s, err := c.Read()
	if err != nil {
		fmt.Fprintln(os.Stderr, "warning:", err)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	row := func(k string, v any) { fmt.Fprintf(w, "%s\t%v\n", k, v) }
	row("camera", fmt.Sprintf("%s (%s, serial %s)", c.Name(), c.Path, s.Serial))
	row("streaming", s.Streaming)
	row("mode", fmt.Sprintf("%s (status %d)", s.Mode, s.ModeStatus))
	row("privacy", onOff(s.Privacy))
	row("gimbal", fmt.Sprintf("pan %.1f° tilt %.1f° zoom %.2f×", float64(s.ViewPan)/10, float64(s.ViewTilt)/10, float64(s.ViewZoom)/100))
	row("track_speed", fmt.Sprintf("%d (0 fast, 1 normal, 2 slow)", s.TrackSpeed))
	row("framing", fmt.Sprintf("%d (1 head, 2 half body, 3 whole body)", s.Framing))
	row("gestures", fmt.Sprintf("%s (palm %s, L %s, V %s)", onOff(s.Feature(link2.FeatureGestures)),
		onOff(s.Gestures&link2.GesturePalm != 0), onOff(s.Gestures&link2.GestureL != 0), onOff(s.Gestures&link2.GestureV != 0)))
	row("hdr", onOff(s.Feature(link2.FeatureHDR)))
	row("mirror", onOff(s.Feature(link2.FeatureMirror)))
	row("flip", onOff(s.Feature(link2.FeatureFlip)))
	row("features", fmt.Sprintf("0x%04x", s.Features))
	row("exposure", fmt.Sprintf("auto %s, ev %+.2f, iso %d, shutter 1/%d", onOff(!s.AEManual), float64(s.EV)/100, s.ISO, s.Shutter))
	row("filter", s.Filter)
	row("noise_cancel", onOff(s.NoiseCancel))
	if s.HasAudio {
		row("audio_mode", fmt.Sprintf("%d (0 standard, 1 wide, 2 focus, 3 original)", s.AudioMode))
	}
	ids := make([]uint32, 0, len(s.Controls))
	for id := range s.Controls {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		ctl, _ := c.Control(id)
		extra := ""
		if s.Inactive[id] {
			extra = " (inactive)"
		}
		row("v4l2 "+controlName(ctl.Name), fmt.Sprintf("%d%s", s.Controls[id], extra))
	}
	return w.Flush()
}

func controlName(n string) string {
	n = strings.ToLower(n)
	n = strings.NewReplacer(", ", "_", " ", "_").Replace(n)
	return n
}

const setHelp = `Settings:
  mode=normal|tracking|autoframing|deskview|overhead  (needs a stream open)
  privacy=0|1  track_speed=fast|normal|slow  framing=head|half|whole
  gestures=0|1  gesture_palm=0|1  gesture_l=0|1  gesture_v=0|1
  hdr=0|1  mirror=0|1  flip=0|1  noise_cancel=0|1  audio_mode=0-3  filter=N
  auto_exposure=0|1  ev=-300..300  iso=100..6400  shutter=25..8000
  pan=DEG  tilt=DEG  zoom=1.0..4.0  (V4L2; only while streaming)
  <v4l2 control name>=N  (brightness, contrast, …, as "status" lists them)
`

func set(args []string) error {
	if len(args) == 0 || args[0] == "-h" {
		fmt.Fprint(os.Stderr, setHelp)
		return nil
	}
	c, err := link2.OpenFirst()
	if err != nil {
		return err
	}
	defer c.Close()
	for _, a := range args {
		name, value, ok := strings.Cut(a, "=")
		if !ok {
			return fmt.Errorf("expected NAME=VALUE, got %q", a)
		}
		if err := setOne(c, name, value); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

var modeNames = map[string]link2.Mode{
	"normal": link2.ModeNormal, "off": link2.ModeNormal, "tracking": link2.ModeTracking,
	"autoframing": link2.ModeAutoFraming, "deskview": link2.ModeDeskView, "overhead": link2.ModeOverhead,
}

func setOne(c *link2.Camera, name, value string) error {
	num := func() (int, error) { return strconv.Atoi(value) }
	boolean := func() (bool, error) {
		switch value {
		case "1", "on", "true", "yes":
			return true, nil
		case "0", "off", "false", "no":
			return false, nil
		}
		return false, fmt.Errorf("not a boolean: %q", value)
	}
	degrees := func() (int32, error) {
		f, err := strconv.ParseFloat(value, 64)
		return int32(f * 3600), err
	}
	switch name {
	case "mode":
		m, ok := modeNames[value]
		if !ok {
			return fmt.Errorf("unknown mode %q", value)
		}
		return c.SetMode(m)
	case "track_speed":
		s, ok := map[string]link2.TrackSpeed{"fast": link2.TrackFast, "normal": link2.TrackNormal, "slow": link2.TrackSlow}[value]
		if !ok {
			return fmt.Errorf("unknown speed %q", value)
		}
		return c.SetTrackSpeed(s)
	case "framing":
		f, ok := map[string]link2.Framing{"head": link2.FramingHead, "half": link2.FramingHalfBody, "whole": link2.FramingWholeBody}[value]
		if !ok {
			return fmt.Errorf("unknown framing %q", value)
		}
		return c.SetFraming(f)
	case "privacy", "gestures", "gesture_palm", "gesture_l", "gesture_v", "hdr", "mirror", "flip", "noise_cancel", "auto_exposure":
		on, err := boolean()
		if err != nil {
			return err
		}
		switch name {
		case "privacy":
			return c.SetPrivacy(on)
		case "gestures":
			return c.SetFeature(link2.FeatureGestures, on)
		case "gesture_palm":
			return c.SetGesture(link2.GesturePalm, on)
		case "gesture_l":
			return c.SetGesture(link2.GestureL, on)
		case "gesture_v":
			return c.SetGesture(link2.GestureV, on)
		case "hdr":
			return c.SetFeature(link2.FeatureHDR, on)
		case "mirror":
			return c.SetFeature(link2.FeatureMirror, on)
		case "flip":
			return c.SetFeature(link2.FeatureFlip, on)
		case "noise_cancel":
			return c.SetNoiseCancel(on)
		default:
			return c.SetAutoExposure(on)
		}
	case "audio_mode", "filter", "ev", "iso", "shutter":
		n, err := num()
		if err != nil {
			return err
		}
		switch name {
		case "audio_mode":
			return c.SetAudioMode(link2.AudioMode(n))
		case "filter":
			return c.SetFilter(link2.Filter(n))
		case "ev":
			return c.SetEV(n)
		case "iso":
			return c.SetISO(n)
		default:
			return c.SetShutter(n)
		}
	case "pan", "tilt":
		d, err := degrees()
		if err != nil {
			return err
		}
		id := link2.CtrlPan
		if name == "tilt" {
			id = link2.CtrlTilt
		}
		return c.SetControl(id, d)
	case "zoom":
		f, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return err
		}
		return c.SetControl(link2.CtrlZoom, int32(f*100+0.5))
	}
	for id := range map[uint32]bool{link2.CtrlBrightness: true, link2.CtrlContrast: true, link2.CtrlSaturation: true,
		link2.CtrlHue: true, link2.CtrlSharpness: true, link2.CtrlWBAuto: true, link2.CtrlWBTemp: true,
		link2.CtrlPowerLine: true, link2.CtrlFocus: true, link2.CtrlFocusAuto: true} {
		if ctl, ok := c.Control(id); ok && controlName(ctl.Name) == name {
			n, err := num()
			if err != nil {
				return err
			}
			return c.SetControl(id, int32(n))
		}
	}
	return errors.New("unknown setting (see plscam360 set -h)")
}
