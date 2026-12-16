package sender

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"strings"
	"time"
)

// Opus capture for Google Cast mirroring, which takes 48 kHz Opus rather than
// AirPlay's ALAC/AAC-ELD.
const (
	OpusSampleRate = 48000
	OpusChannels   = 2
	// OpusFrameDuration is the length of each encoded frame; Chrome's Cast
	// mirroring also sends 10 ms Opus frames.
	OpusFrameDuration = 10 * time.Millisecond

	opusBitrate = 128000
	// opusMaxPacket bounds a framed RTP packet from the pipeline.
	opusMaxPacket = 4096
)

// OpusFrame is one encoded Opus packet and the capture time of its first
// sample.
type OpusFrame struct {
	Data []byte
	PTS  time.Time
}

// OpusCapture records audio and encodes it as Opus in GStreamer.
type OpusCapture struct {
	cmd     *gstCommand
	stdout  io.ReadCloser
	cancel  context.CancelFunc
	waitCh  chan struct{}
	waitErr error
	stopped bool
}

// opusCapturePipelineArgs records srcArgs as 10 ms Opus frames, each an RTP
// packet carrying its source PTS in an ONVIF extension, framed per RFC 4571
// on stdout.
func opusCapturePipelineArgs(srcArgs []string) []string {
	args := append([]string{"--quiet"}, srcArgs...)
	return append(args,
		"!", "audioconvert",
		"!", "audioresample",
		"!", fmt.Sprintf("audio/x-raw,rate=%d,channels=%d", OpusSampleRate, OpusChannels),
		"!", "queue", "max-size-buffers=0", "max-size-bytes=0",
		fmt.Sprintf("max-size-time=%d", audioCaptureStallBuffer), "leaky=no",
		"!", "opusenc", fmt.Sprintf("bitrate=%d", opusBitrate),
		fmt.Sprintf("frame-size=%d", OpusFrameDuration/time.Millisecond), "audio-type=generic",
		"!", "rtpopuspay", fmt.Sprintf("pt=%d", rtpVideoPayloadType), "mtu=60000",
		"!", "rtponviftimestamp", "ntp-offset=-1", "set-e-bit=false", "set-t-bit=false",
		"!", "rtpstreampay",
		"!", "fdsink", "fd=1", "sync=false", "async=false",
	)
}

// StartOpusCapture records source as Opus.
func StartOpusCapture(ctx context.Context, source AudioSource) (*OpusCapture, error) {
	for _, element := range []string{"opusenc", "rtpopuspay", "rtponviftimestamp", "rtpstreampay"} {
		if !hasGstElement(element) {
			return nil, fmt.Errorf("opus capture needs the GStreamer element %s", element)
		}
	}
	var srcArgs []string
	if source.TestTone {
		srcArgs = []string{"audiotestsrc", "wave=sine", "freq=440", "is-live=true",
			fmt.Sprintf("samplesperbuffer=%d", OpusSampleRate*int(OpusFrameDuration/time.Millisecond)/1000)}
	} else {
		var err error
		if srcArgs, err = recordingSourceArgs(source.Device); err != nil {
			return nil, err
		}
	}
	captureCtx, cancel := context.WithCancel(ctx)
	args := opusCapturePipelineArgs(srcArgs)
	dbg("[AUDIO] Opus capture pipeline: gst-launch-1.0 %s", strings.Join(args, " "))
	cmd := newGstCommand(captureCtx, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("gst stdout pipe: %w", err)
	}
	waitResult, err := startGStreamerCommand(cmd)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("start Opus capture pipeline: %w", err)
	}
	oc := &OpusCapture{cmd: cmd, stdout: stdout, cancel: cancel, waitCh: make(chan struct{})}
	go func() {
		oc.waitErr = <-waitResult
		close(oc.waitCh)
	}()
	return oc, nil
}

// ReadOpusFrame returns the next encoded frame.
func (oc *OpusCapture) ReadOpusFrame() (OpusFrame, error) {
	frame, err := readOpusRTPFrame(oc.stdout)
	if err != nil {
		select {
		case <-oc.waitCh:
			if oc.waitErr != nil {
				return OpusFrame{}, fmt.Errorf("audio capture exited: %w", oc.waitErr)
			}
			return OpusFrame{}, io.EOF
		default:
		}
	}
	return frame, err
}

// readOpusRTPFrame reads one RFC 4571-framed RTP packet carrying an Opus
// frame and an ONVIF timestamp.
func readOpusRTPFrame(r io.Reader) (OpusFrame, error) {
	var lengthBytes [2]byte
	if _, err := io.ReadFull(r, lengthBytes[:]); err != nil {
		return OpusFrame{}, err
	}
	length := int(binary.BigEndian.Uint16(lengthBytes[:]))
	if length == 0 || length > opusMaxPacket {
		return OpusFrame{}, fmt.Errorf("opus capture: bad packet length %d", length)
	}
	packet := make([]byte, length)
	if _, err := io.ReadFull(r, packet); err != nil {
		return OpusFrame{}, fmt.Errorf("opus capture: truncated packet: %w", err)
	}
	header, payload, err := parseTimestampedRTPPacket(packet)
	if err != nil {
		return OpusFrame{}, fmt.Errorf("opus capture: %w", err)
	}
	return OpusFrame{Data: payload, PTS: timeFromNTP(header.onvifTimestamp)}, nil
}

// Stop ends the capture.
func (oc *OpusCapture) Stop() {
	if oc.stopped {
		return
	}
	oc.stopped = true
	oc.cancel()
	_ = oc.stdout.Close()
	oc.cmd.Kill()
	<-oc.waitCh
}
