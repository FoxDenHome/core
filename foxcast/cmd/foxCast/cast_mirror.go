package main

// Screen and audio mirroring to Google Cast devices (Cast Streaming), using
// the same capture, source picker, audio output device and RTMP ingest as
// AirPlay mirroring.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/FoxDenHome/core/foxcast/internal/cast"
	"github.com/FoxDenHome/core/foxcast/internal/codec"
	"github.com/FoxDenHome/core/foxcast/internal/sender"
)

// Cast Streaming receivers decode up to 1080p (Chrome mirrors at most that);
// the ANSWER can lower it.
const (
	castMirrorMaxWidth    = 1920
	castMirrorMaxHeight   = 1080
	castMirrorBitrateKbps = 5000
)

// useCastPort makes -port default to the Cast port when -cast is set and
// -port was not given.
func useCastPort(flags *flag.FlagSet, opts *connectOptions) {
	set := false
	flags.Visit(func(f *flag.Flag) { set = set || f.Name == "port" })
	if !set {
		opts.port = cast.DefaultPort
	}
}

func castClientOptions() cast.Options {
	if sender.DebugMode() {
		return cast.Options{Logf: log.Printf}
	}
	return cast.Options{}
}

// castDeviceKey names a Cast device in the credential store (restore
// tokens) and its virtual audio output: its UUID, else its address.
func castDeviceKey(d cast.Device) string {
	if d.ID != "" {
		return "cast-" + d.ID
	}
	return "cast-" + d.IP
}

// runCastMirror mirrors the screen (or only audio) to a Cast device until
// ctx is cancelled or the device ends the session.
func runCastMirror(ctx context.Context, opts *connectOptions, mo *mirrorOptions, hooks mirrorHooks) error {
	if codec := sender.VideoCodec(mo.videoCodec); codec != sender.VideoCodecAuto && codec != sender.VideoCodecH264 && codec != "" {
		return fmt.Errorf("-video-codec %s: Cast mirroring sends H.264", mo.videoCodec)
	}
	device, err := castDevice(ctx, opts)
	if err != nil {
		return err
	}
	client, err := cast.Dial(ctx, device.Addr(), castClientOptions())
	if err != nil {
		return err
	}
	defer client.Close()
	log.Printf("connected to: %s", device.Name)

	audioOnly := mo.audioOnly
	if !audioOnly && device.Capabilities != 0 && !device.HasVideo() {
		if mo.noAudio {
			return fmt.Errorf("%s has no screen, and -no-audio leaves nothing to stream", device.Name)
		}
		log.Printf("%s has no screen; streaming audio only", device.Name)
		audioOnly = true
	}
	if audioOnly && mo.ingest != nil {
		return fmt.Errorf("%s has no screen, which RTMP ingest needs", device.Name)
	}
	delay := cast.DefaultMirrorDelay
	if mo.targetLatencyMs > 0 {
		delay = time.Duration(mo.targetLatencyMs) * time.Millisecond
	}
	bitrate := mo.bitrate
	if bitrate == 0 {
		bitrate = castMirrorBitrateKbps
	}
	if hooks.status != nil {
		hooks.status("Starting…")
	}
	cfg := cast.MirrorConfig{
		Video:        !audioOnly,
		Audio:        !mo.noAudio,
		Width:        castMirrorMaxWidth,
		Height:       castMirrorMaxHeight,
		FPS:          mo.fps,
		VideoBitrate: bitrate * 1000,
		TargetDelay:  delay,
	}
	if sender.DebugMode() {
		cfg.Logf = log.Printf
	}
	session, err := client.StartMirroring(ctx, cfg)
	if err != nil {
		return fmt.Errorf("mirror setup: %w", err)
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), playStopTimeout)
		defer cancel()
		if err := session.Close(stopCtx); err != nil {
			log.Printf("warning: stopping the receiver app: %v", err)
		}
	}()
	log.Printf("mirroring session ready (video %v, audio %v)", session.HasVideo(), session.HasAudio())

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() {
		select {
		case <-session.Done():
			if err := session.Err(); err != nil {
				cancel(err)
			} else {
				cancel(errCastSessionEnded)
			}
		case <-ctx.Done():
		}
	}()

	ingestAudioSink := ""
	if session.HasAudio() {
		info := &sender.ReceiverInfo{Name: device.Name, DeviceID: castDeviceKey(device)}
		source, closeSource, err := openAudioSource(mo.audioSource, mo.testMode, !mo.keepDefaultSink, info)
		var capture *sender.OpusCapture
		if err == nil {
			defer closeSource()
			capture, err = sender.StartOpusCapture(ctx, source)
		}
		switch {
		case err != nil && audioOnly:
			return fmt.Errorf("audio capture: %w", err)
		case err != nil:
			log.Printf("warning: audio capture failed: %v (continuing without audio)", err)
		default:
			defer capture.Stop()
			go streamCastAudio(ctx, capture, session)
			log.Println("audio capture started")
			if mo.ingest != nil {
				ingestAudioSink = strings.TrimSuffix(source.Device, ".monitor")
			}
		}
	}

	if session.HasVideo() {
		if err := streamCastVideo(ctx, cancel, opts, mo, device, session, ingestAudioSink, hooks); err != nil {
			return err
		}
	} else {
		if hooks.started != nil {
			hooks.started()
		}
		<-ctx.Done()
	}
	return castMirrorResult(ctx)
}

// errCastSessionEnded is the cancel cause when the device ends the session
// (its app was closed), which is a normal end.
var errCastSessionEnded = errors.New("the receiver ended mirroring")

func castMirrorResult(ctx context.Context) error {
	cause := context.Cause(ctx)
	switch {
	case cause == nil, errors.Is(cause, context.Canceled):
		log.Println("stream ended")
		return nil
	case errors.Is(cause, errCastSessionEnded):
		log.Println("the receiver ended mirroring")
		return nil
	}
	return cause
}

func streamCastAudio(ctx context.Context, capture *sender.OpusCapture, session *cast.MirrorSession) {
	for {
		frame, err := capture.ReadOpusFrame()
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("audio capture: %v", err)
			}
			return
		}
		if err := session.SendAudio(frame.Data, frame.PTS); err != nil {
			if ctx.Err() == nil && !errors.Is(err, cast.ErrMirrorEnded) {
				log.Printf("audio streaming: %v", err)
			}
			return
		}
	}
}

// streamCastVideo captures the screen (or the RTMP ingest compositor) at the
// size the session allows and sends it until ctx ends.
func streamCastVideo(ctx context.Context, cancel context.CancelCauseFunc, opts *connectOptions, mo *mirrorOptions, device cast.Device, session *cast.MirrorSession, ingestAudioSink string, hooks mirrorHooks) error {
	width, height := castMirrorMaxWidth, castMirrorMaxHeight
	if session.MaxWidth > 0 && session.MaxHeight > 0 && (session.MaxWidth < width || session.MaxHeight < height) {
		width, height = session.MaxWidth, session.MaxHeight
	}
	captureCfg := sender.CaptureConfig{
		FPS:           mo.fps,
		Bitrate:       mo.bitrate,
		HWAccel:       mo.hwaccel,
		VideoCodec:    sender.VideoCodecH264,
		MaxWidth:      width,
		MaxHeight:     height,
		X11WindowID:   mo.xid,
		X11WindowName: mo.x11WindowName,
		ShowCursor:    !mo.noCursor,
		DeferSource:   !mo.testMode,
	}
	if captureCfg.Bitrate == 0 {
		captureCfg.Bitrate = castMirrorBitrateKbps
	}
	var preparation *sender.CapturePreparation
	var err error
	switch {
	case mo.ingest != nil:
		captureCfg.Placeholder = sender.PlaceholderWaitingForStream
		preparation, err = sender.PrepareIngestCapture(ctx, captureCfg)
	case mo.testMode:
		log.Println("using synthetic test source")
		preparation, err = sender.PrepareTestCapture(ctx, captureCfg)
	default:
		if mo.rememberSource {
			store := opts.store // shared by the GUI's sessions
			if store == nil {
				var storeErr error
				if store, storeErr = newCredentialStore(opts.credBackend, opts.credFile); storeErr != nil {
					return fmt.Errorf("load credentials: %w", storeErr)
				}
			}
			key := castDeviceKey(device)
			if creds := store.Lookup(key); creds != nil {
				captureCfg.RestoreToken = creds.RestoreToken
			}
			captureCfg.SaveRestoreToken = func(token string) error { return store.SaveRestoreToken(key, token) }
		}
		preparation, err = sender.PrepareCapture(ctx, captureCfg)
	}
	if err != nil {
		return fmt.Errorf("prepare screen capture: %w", err)
	}
	defer preparation.Close()
	capture, err := preparation.StartWithCodec(width, height, sender.VideoCodecH264)
	if err != nil {
		return fmt.Errorf("start screen capture: %w", err)
	}
	broadcast := sender.NewBroadcastCaptureWithFrameRate(capture, mo.fps)
	broadcastDone := make(chan struct{})
	go func() {
		defer close(broadcastDone)
		_ = broadcast.Run()
	}()
	defer func() {
		broadcast.StopSource()
		<-broadcastDone
	}()
	go func() {
		<-ctx.Done()
		broadcast.StopSource()
	}()
	log.Printf("screen capture started at %dx%d using h264", width, height)

	sink, err := broadcast.AddBackpressuredSink()
	if err != nil {
		return fmt.Errorf("attach video capture: %w", err)
	}
	defer sink.Close()

	var switcher *sender.CaptureSwitcher
	if preparation.CanSwitchSource() {
		if switcher, err = sender.NewCaptureSwitcher(ctx, preparation, capture); err != nil {
			return fmt.Errorf("prepare screen capture: %w", err)
		}
		defer switcher.Close()
	}
	ready := func() {
		if hooks.started != nil {
			hooks.started()
		}
		if hooks.switchable != nil && switcher != nil {
			hooks.switchable(func(pickCtx context.Context) error { return switcher.Switch(pickCtx, false) })
		}
	}
	switch {
	case mo.ingest != nil:
		display, err := sender.NewIngestDisplay(capture, ingestAudioSink)
		if err != nil {
			return err
		}
		go serveIngest(ctx, mo.ingest, display)
		ready()
	case switcher != nil:
		go func() {
			if hooks.status != nil {
				hooks.status("Choosing what to share…")
			}
			if err := switcher.Switch(ctx, true); err != nil {
				cancel(err)
				return
			}
			ready()
		}()
	default:
		ready()
	}

	for {
		au, err := sink.ReadVideoAccessUnit()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("streaming: %w", err)
		}
		if err := session.SendVideo(au.AnnexB, codec.H264AnnexBIsKeyFrame(au.AnnexB), au.PTS); err != nil {
			if ctx.Err() != nil || errors.Is(err, cast.ErrMirrorEnded) {
				return nil
			}
			return fmt.Errorf("streaming: %w", err)
		}
	}
}
