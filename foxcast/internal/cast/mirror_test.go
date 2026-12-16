package cast

import (
	"bytes"
	"context"
	"testing"
	"time"
)

func newMirrorTestPair(t *testing.T, cfg ReceiverConfig) (*Receiver, *Client) {
	t.Helper()
	cfg.ListenAddress = "127.0.0.1:0"
	receiver, err := NewReceiver(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- receiver.Serve(ctx) }()
	client, err := Dial(ctx, receiver.Addr().String(), Options{Logf: t.Logf})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = client.Close()
		cancel()
		if err := <-served; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	return receiver, client
}

func waitMirrorFrames(t *testing.T, r *Receiver, n int) []MirrorFrame {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		frames := r.MirrorFrames()
		if len(frames) >= n {
			return frames
		}
		if time.Now().After(deadline) {
			t.Fatalf("received %d of %d frames", len(frames), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func testPayload(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = seed + byte(i)
	}
	return b
}

func TestMirrorVideoAndAudio(t *testing.T) {
	receiver, client := newMirrorTestPair(t, ReceiverConfig{})
	ctx := testContext(t)
	session, err := client.StartMirroring(ctx, MirrorConfig{Video: true, Audio: true, Width: 1920, Height: 1080, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	if !session.HasVideo() || !session.HasAudio() || session.MaxWidth != 1920 || session.MaxHeight != 1080 {
		t.Fatalf("session: video %v audio %v max %dx%d", session.HasVideo(), session.HasAudio(), session.MaxWidth, session.MaxHeight)
	}
	if app := receiver.RunningApp(); app != MirroringAppID {
		t.Fatalf("running app %q", app)
	}

	start := time.Now()
	// A delta before the first key frame cannot be decoded and is not sent.
	if err := session.SendVideo(testPayload(100, 9), false, start); err != nil {
		t.Fatal(err)
	}
	video := [][]byte{testPayload(3*maxRTPPayload+17, 1), testPayload(500, 2), testPayload(0, 3)}
	for i, data := range video {
		if err := session.SendVideo(data, i == 0, start.Add(time.Duration(i)*33*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	audio := [][]byte{testPayload(160, 4), testPayload(150, 5)}
	for i, data := range audio {
		if err := session.SendAudio(data, start.Add(time.Duration(i)*10*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	frames := waitMirrorFrames(t, receiver, len(video)+len(audio))
	var gotVideo, gotAudio []MirrorFrame
	for _, f := range frames {
		if f.Video {
			gotVideo = append(gotVideo, f)
		} else {
			gotAudio = append(gotAudio, f)
		}
	}
	for i, f := range gotVideo {
		if int(f.FrameID) != i || !bytes.Equal(f.Data, video[i]) || f.KeyFrame != (i == 0) {
			t.Fatalf("video frame %d = id %d key %v %d bytes", i, f.FrameID, f.KeyFrame, len(f.Data))
		}
		wantRef := uint8(i)
		if i > 0 {
			wantRef = uint8(i - 1)
		}
		if f.ReferencedID != wantRef {
			t.Fatalf("video frame %d references %d", i, f.ReferencedID)
		}
		if i > 0 && f.RTPTimestamp-gotVideo[i-1].RTPTimestamp != 33*90 {
			t.Fatalf("video frame %d RTP step %d, want 2970", i, f.RTPTimestamp-gotVideo[i-1].RTPTimestamp)
		}
	}
	for i, f := range gotAudio {
		if int(f.FrameID) != i || !bytes.Equal(f.Data, audio[i]) || !f.KeyFrame || f.ReferencedID != uint8(f.FrameID) {
			t.Fatalf("audio frame %d = %+v", i, f)
		}
	}
	if step := gotAudio[1].RTPTimestamp - gotAudio[0].RTPTimestamp; step != 480 {
		t.Fatalf("audio RTP step %d, want 480", step)
	}

	if err := session.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if app := receiver.RunningApp(); app != "" {
		t.Fatalf("app %s still running", app)
	}
}

func TestMirrorRetransmitsNackedPackets(t *testing.T) {
	receiver, client := newMirrorTestPair(t, ReceiverConfig{MirrorDropOnce: [][2]int{{0, 1}}})
	ctx := testContext(t)
	session, err := client.StartMirroring(ctx, MirrorConfig{Video: true, Width: 1280, Height: 720})
	if err != nil {
		t.Fatal(err)
	}
	key := testPayload(3*maxRTPPayload, 7)
	if err := session.SendVideo(key, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	frames := waitMirrorFrames(t, receiver, 1)
	if !bytes.Equal(frames[0].Data, key) {
		t.Fatal("retransmitted frame does not match")
	}
	if n := receiver.MirrorStats().Retransmitted; n != 1 {
		t.Fatalf("%d retransmissions, want 1", n)
	}
}

func TestMirrorAudioOnly(t *testing.T) {
	receiver, client := newMirrorTestPair(t, ReceiverConfig{})
	ctx := testContext(t)
	session, err := client.StartMirroring(ctx, MirrorConfig{Audio: true})
	if err != nil {
		t.Fatal(err)
	}
	if app := receiver.RunningApp(); app != AudioMirroringAppID || session.HasVideo() {
		t.Fatalf("app %q, video %v", app, session.HasVideo())
	}
	if err := session.SendVideo(nil, true, time.Now()); err == nil {
		t.Fatal("SendVideo succeeded without a video stream")
	}
	if err := session.SendAudio([]byte{1, 2, 3}, time.Now()); err != nil {
		t.Fatal(err)
	}
	waitMirrorFrames(t, receiver, 1)
}

func TestMirrorEndsWhenAppQuits(t *testing.T) {
	receiver, client := newMirrorTestPair(t, ReceiverConfig{})
	ctx := testContext(t)
	session, err := client.StartMirroring(ctx, MirrorConfig{Audio: true})
	if err != nil {
		t.Fatal(err)
	}
	receiver.QuitApp()
	if err := session.Wait(ctx); err != nil {
		t.Fatalf("Wait = %v", err)
	}
	if err := session.SendAudio([]byte{1}, time.Now()); err == nil {
		t.Fatal("SendAudio succeeded after the session ended")
	}
	if err := session.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestMirrorRejectsNothing(t *testing.T) {
	_, client := newMirrorTestPair(t, ReceiverConfig{})
	if _, err := client.StartMirroring(testContext(t), MirrorConfig{}); err == nil {
		t.Fatal("StartMirroring with no streams succeeded")
	}
}

// TestMirrorManyFrames sends past the 8-bit frame ID wrap.
func TestMirrorManyFrames(t *testing.T) {
	receiver, client := newMirrorTestPair(t, ReceiverConfig{})
	ctx := testContext(t)
	session, err := client.StartMirroring(ctx, MirrorConfig{Audio: true})
	if err != nil {
		t.Fatal(err)
	}
	const n = 600
	start := time.Now()
	for i := range n {
		if err := session.SendAudio(testPayload(40, byte(i)), start.Add(time.Duration(i)*10*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		if i%100 == 99 {
			waitMirrorFrames(t, receiver, i+1) // stay within the unacked-frame window
		}
	}
	frames := waitMirrorFrames(t, receiver, n)
	for i, f := range frames {
		if int(f.FrameID) != i || !bytes.Equal(f.Data, testPayload(40, byte(i))) {
			t.Fatalf("frame %d: id %d, data %x", i, f.FrameID, f.Data[:4])
		}
	}
	if st := receiver.MirrorStats(); st.AudioFrames != n {
		t.Fatalf("stats = %+v", st)
	}
}
