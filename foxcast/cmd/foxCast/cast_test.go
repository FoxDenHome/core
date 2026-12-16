package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/FoxDenHome/core/foxcast/internal/cast"
)

func TestMediaTitle(t *testing.T) {
	tests := map[string]string{
		"/mnt/nas/Some Movie.mp4":                  "Some Movie.mp4",
		"./clip.webm":                              "clip.webm",
		"https://example.com/a/My%20Song.mp3?x=1":  "My Song.mp3",
		"https://example.com/":                     "https://example.com/",
		"https://example.com/live/index.m3u8#frag": "index.m3u8",
	}
	for in, want := range tests {
		if got := mediaTitle(in); got != want {
			t.Errorf("mediaTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestContentTypeOf(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stream":
			w.Header().Set("Content-Type", "audio/mpeg; charset=binary")
		case "/playlist":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		case "/blob":
			w.Header().Set("Content-Type", "application/octet-stream")
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	tests := []struct{ location, want string }{
		{"/x/movie.MP4", "video/mp4"},
		{"/x/song.flac", "audio/flac"},
		{"https://cdn.example/x/master.m3u8?token=1", contentTypeHLS},
		{"https://cdn.example/x/manifest.mpd", "application/dash+xml"},
		{srv.URL + "/stream", "audio/mpeg"},
		{srv.URL + "/playlist", contentTypeHLS},
		{srv.URL + "/blob", contentTypeFallback},
	}
	for _, tt := range tests {
		if got := contentTypeOf(ctx, tt.location, tt.location); got != tt.want {
			t.Errorf("contentTypeOf(%q) = %q, want %q", tt.location, got, tt.want)
		}
	}
}

func TestHLSUsesFMP4(t *testing.T) {
	playlists := map[string]string{
		"/master.m3u8":    "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\nv/fmp4.m3u8\n",
		"/v/fmp4.m3u8":    "#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:4,\nseg0.m4s\n",
		"/ts-master.m3u8": "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\nts.m3u8\n",
		"/ts.m3u8":        "#EXTM3U\n#EXTINF:4,\nseg0.ts\n",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := playlists[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	ctx := context.Background()
	for path, want := range map[string]bool{
		"/master.m3u8":    true,
		"/v/fmp4.m3u8":    true,
		"/ts-master.m3u8": false,
		"/ts.m3u8":        false,
		"/missing.m3u8":   false,
	} {
		if got := hlsUsesFMP4(ctx, srv.URL+path); got != want {
			t.Errorf("hlsUsesFMP4(%s) = %v, want %v", path, got, want)
		}
	}
}

// TestCastPlayLocalFile plays a local file on the test Cast receiver, which
// fetches it from foxCast's file server.
func TestCastPlayLocalFile(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	receiver, err := cast.NewReceiver(cast.ReceiverConfig{ListenAddress: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- receiver.Serve(ctx) }()
	defer func() {
		_ = receiver.Close()
		if err := <-served; err != nil {
			t.Errorf("Serve: %v", err)
		}
	}()

	file := filepath.Join(t.TempDir(), "clip one.mp4")
	if err := os.WriteFile(file, []byte("not really an mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := prepareMedia(ctx, file, &transmuxFlags{enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	defer m.close()

	_, port, _ := strings.Cut(receiver.Addr().String(), ":")
	opts := &connectOptions{target: "127.0.0.1"}
	opts.port, _ = strconv.Atoi(port)
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- castPlay(ctx, opts, file, m, playOptions{start: 3, onStarted: func() { close(started) }})
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("castPlay = %v before starting", err)
	}
	loads := receiver.Loads()
	if len(loads) != 1 {
		t.Fatalf("loads = %+v", loads)
	}
	l := loads[0]
	if l.FetchStatus != http.StatusOK || l.ContentType != "video/mp4" || l.StartSeconds != 3 || l.CORS != "*" || !strings.HasSuffix(l.ContentID, "/clip%20one.mp4") {
		t.Fatalf("load = %+v", l)
	}
	receiver.FinishMedia()
	if err := <-done; err != nil {
		t.Fatalf("castPlay = %v", err)
	}
	if app := receiver.RunningApp(); app != "" {
		t.Fatalf("app %s still running after playback", app)
	}
}
