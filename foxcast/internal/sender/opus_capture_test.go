package sender

import (
	"context"
	"testing"
	"time"
)

func TestOpusCaptureTestTone(t *testing.T) {
	for _, element := range []string{"audiotestsrc", "opusenc", "rtpopuspay", "rtponviftimestamp", "rtpstreampay"} {
		if !hasGstElement(element) {
			t.Skipf("GStreamer element %s unavailable", element)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	capture, err := StartOpusCapture(ctx, AudioSource{TestTone: true})
	if err != nil {
		t.Fatal(err)
	}
	defer capture.Stop()

	var previous time.Time
	for i := range 50 {
		frame, err := capture.ReadOpusFrame()
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if len(frame.Data) == 0 {
			t.Fatalf("frame %d is empty", i)
		}
		if age := time.Since(frame.PTS); age < -time.Second || age > 5*time.Second {
			t.Fatalf("frame %d PTS %v is %v from now", i, frame.PTS, age)
		}
		// The first frame's PTS is earlier by the encoder's lookahead.
		if i > 1 {
			if step := frame.PTS.Sub(previous); step < 9*time.Millisecond || step > 11*time.Millisecond {
				t.Fatalf("frame %d is %v after the previous one, want 10ms", i, step)
			}
		}
		previous = frame.PTS
	}
}
