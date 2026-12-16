package cast

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func newReceiverTestPair(t *testing.T) (*Receiver, *Client) {
	t.Helper()
	receiver, err := NewReceiver(ReceiverConfig{ListenAddress: "127.0.0.1:0"})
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

// mediaServer serves a few bytes at /media, with a CORS header when cors is
// set.
func mediaServer(t *testing.T, cors bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/media" {
			http.NotFound(w, r)
			return
		}
		if cors {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		}
		_, _ = w.Write([]byte("#EXTM3U\n"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestPlayToEnd(t *testing.T) {
	receiver, client := newReceiverTestPair(t)
	ctx := testContext(t)
	srv := mediaServer(t, true)

	session, err := client.Play(ctx, MediaInfo{
		ContentID:             srv.URL + "/media",
		ContentType:           "application/x-mpegurl",
		Title:                 "Test",
		HLSSegmentFormat:      HLSSegmentFormatFMP4,
		HLSVideoSegmentFormat: HLSSegmentFormatFMP4,
	}, 12.5)
	if err != nil {
		t.Fatal(err)
	}
	if got := session.Status().PlayerState; got != PlayerStatePlaying {
		t.Fatalf("player state = %s", got)
	}
	loads := receiver.Loads()
	if len(loads) != 1 {
		t.Fatalf("loads = %+v", loads)
	}
	l := loads[0]
	if l.ContentID != srv.URL+"/media" || l.StartSeconds != 12.5 || l.HLSSegmentFormat != "fmp4" || l.HLSVideoSegmentFormat != "fmp4" || l.FetchStatus != 200 {
		t.Fatalf("load = %+v", l)
	}

	if err := session.Pause(ctx); err != nil {
		t.Fatal(err)
	}
	if got := session.Status().PlayerState; got != PlayerStatePaused {
		t.Fatalf("after Pause: %s", got)
	}
	if err := session.Seek(ctx, 60); err != nil {
		t.Fatal(err)
	}
	if err := session.Resume(ctx); err != nil {
		t.Fatal(err)
	}

	receiver.FinishMedia()
	if err := session.Wait(ctx); err != nil {
		t.Fatalf("Wait = %v", err)
	}
	if err := session.Close(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"LAUNCH " + DefaultMediaReceiverAppID, "LOAD", "PAUSE", "SEEK 60", "PLAY", "STOP_APP"}
	if got := receiver.Commands(); !slices.Equal(got, want) {
		t.Fatalf("commands = %q, want %q", got, want)
	}
	if app := receiver.RunningApp(); app != "" {
		t.Fatalf("app %s still running", app)
	}
}

func TestPlayStoppedBySender(t *testing.T) {
	receiver, client := newReceiverTestPair(t)
	ctx := testContext(t)
	srv := mediaServer(t, false)

	session, err := client.Play(ctx, MediaInfo{ContentID: srv.URL + "/media", ContentType: "video/mp4"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := session.Wait(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait = %v", err)
	}
	if err := session.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if app := receiver.RunningApp(); app != "" {
		t.Fatalf("app %s still running", app)
	}
}

func TestPlayEndsWhenAppQuits(t *testing.T) {
	receiver, client := newReceiverTestPair(t)
	ctx := testContext(t)
	srv := mediaServer(t, false)

	session, err := client.Play(ctx, MediaInfo{ContentID: srv.URL + "/media", ContentType: "video/mp4"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	receiver.QuitApp()
	if err := session.Wait(ctx); err != nil {
		t.Fatalf("Wait = %v", err)
	}
	if err := session.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPlayReusesRunningApp(t *testing.T) {
	receiver, client := newReceiverTestPair(t)
	ctx := testContext(t)
	srv := mediaServer(t, false)

	for range 2 {
		if _, err := client.Play(ctx, MediaInfo{ContentID: srv.URL + "/media", ContentType: "video/mp4"}, 0); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"LAUNCH " + DefaultMediaReceiverAppID, "LOAD", "LOAD"}
	if got := receiver.Commands(); !slices.Equal(got, want) {
		t.Fatalf("commands = %q, want %q", got, want)
	}
}

func TestPlayLoadFailures(t *testing.T) {
	tests := []struct {
		name        string
		path        string
		contentType string
		cors        bool
		wantCode    int
	}{
		{name: "not found", path: "/missing", contentType: "video/mp4", cors: true, wantCode: detailedErrorLoadFailed},
		{name: "HLS without CORS", path: "/media", contentType: "application/x-mpegurl", wantCode: detailedErrorHLSNetworkMasterPlaylist},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, client := newReceiverTestPair(t)
			ctx := testContext(t)
			srv := mediaServer(t, tt.cors)
			_, err := client.Play(ctx, MediaInfo{ContentID: srv.URL + tt.path, ContentType: tt.contentType}, 0)
			var castErr *Error
			if !errors.As(err, &castErr) || castErr.Type != typeLoadFailed || castErr.DetailedErrorCode != tt.wantCode {
				t.Fatalf("Play = %v", err)
			}
		})
	}
}

func TestLaunchUnknownApp(t *testing.T) {
	_, client := newReceiverTestPair(t)
	_, err := client.Launch(testContext(t), "00000000")
	var castErr *Error
	if !errors.As(err, &castErr) || castErr.Type != typeLaunchError {
		t.Fatalf("Launch = %v", err)
	}
}

func TestReceiverDropsMessagesWithoutConnect(t *testing.T) {
	receiver, client := newReceiverTestPair(t)
	ctx := testContext(t)
	app, err := client.Launch(ctx, DefaultMediaReceiverAppID)
	if err != nil {
		t.Fatal(err)
	}
	// No CONNECT to the app's transport: the LOAD must go unanswered.
	shortCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	_, err = client.request(shortCtx, namespaceMedia, app.TransportID, map[string]any{"type": typeLoad, "media": map[string]any{}})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("request = %v", err)
	}
	if slices.Contains(receiver.Commands(), typeLoad) {
		t.Fatal("receiver handled a LOAD without a virtual connection")
	}
}

func TestClientAnswersReceiverPing(t *testing.T) {
	receiver, _ := newReceiverTestPair(t)
	deadline := time.Now().Add(5 * time.Second)
	sent := false
	for time.Now().Before(deadline) {
		receiver.mu.Lock()
		pongs := receiver.pongs
		var rc *receiverConn
		for c := range receiver.conns {
			rc = c
		}
		receiver.mu.Unlock()
		if pongs > 0 {
			return
		}
		if rc != nil && !sent {
			if err := rc.send(platformReceiverID, defaultSenderID, namespaceHeartbeat, map[string]any{"type": typePing}); err != nil {
				t.Fatal(err)
			}
			sent = true
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no PONG")
}
