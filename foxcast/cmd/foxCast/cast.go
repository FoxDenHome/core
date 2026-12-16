package main

// Playing URLs and files on Google Cast devices (Chromecasts, Google TVs,
// Nest speakers) through their Default Media Receiver.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/FoxDenHome/core/foxcast/internal/cast"
	"github.com/FoxDenHome/core/foxcast/internal/fileserver"
)

// castProbeTimeout bounds looking up a remote URL's content type and
// playlist format.
const castProbeTimeout = 5 * time.Second

// castProbeLimit bounds how much of an HLS playlist is read to find its
// segment format.
const castProbeLimit = 256 << 10

// Content types the Default Media Receiver plays (Google's "Supported Media
// for Google Cast"). mime.TypeByExtension depends on the system's MIME
// database, so the common ones are listed here.
var castContentTypes = map[string]string{
	".m3u8": contentTypeHLS,
	".m3u":  contentTypeHLS,
	".mpd":  "application/dash+xml",
	".ism":  "application/vnd.ms-sstr+xml",
	".mp4":  "video/mp4",
	".m4v":  "video/mp4",
	".mov":  "video/mp4",
	".webm": "video/webm",
	".ts":   "video/mp2t",
	".mp3":  "audio/mpeg",
	".m4a":  "audio/mp4",
	".aac":  "audio/aac",
	".flac": "audio/flac",
	".ogg":  "audio/ogg",
	".oga":  "audio/ogg",
	".opus": "audio/ogg",
	".wav":  "audio/wav",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".png":  "image/png",
	".gif":  "image/gif",
	".webp": "image/webp",
	".bmp":  "image/bmp",
}

const (
	contentTypeHLS = "application/x-mpegurl"
	// contentTypeFallback is assumed for media whose type cannot be told.
	contentTypeFallback = "video/mp4"
)

// castPlay plays m on the Cast device opts selects until playback ends or
// ctx is cancelled; cancellation stops playback and is not an error.
func castPlay(ctx context.Context, opts *connectOptions, location string, m *media, po playOptions) error {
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

	mediaURL := m.url
	if m.handler != nil {
		srv, err := fileserver.Start(ctx, fileserver.CORS(m.handler), po.httpPort)
		if err != nil {
			return fmt.Errorf("file server: %w", err)
		}
		defer func() { _ = srv.Shutdown() }()
		mediaURL, err = srv.URL(device.Addr(), m.urlPath)
		if err != nil {
			return fmt.Errorf("file URL: %w", err)
		}
		log.Printf("serving %s at %s", location, mediaURL)
	}

	info := castMediaInfo(ctx, location, mediaURL, m)
	log.Printf("playing %s (%s)", mediaURL, info.ContentType)
	session, err := client.Play(ctx, info, po.start)
	if err != nil {
		return err
	}
	if po.onStarted != nil {
		po.onStarted()
	}

	err = session.Wait(ctx)
	if errors.Is(err, context.Canceled) {
		if po.onStopping != nil {
			po.onStopping()
		}
		err = nil
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), playStopTimeout)
	defer cancel()
	if closeErr := session.Close(stopCtx); closeErr != nil {
		log.Printf("warning: stopping the receiver app: %v", closeErr)
	}
	return err
}

// castDevice is the device the GUI chose, the -target device on -port (see
// useCastPort), or one picked from those discovered.
func castDevice(ctx context.Context, opts *connectOptions) (cast.Device, error) {
	if opts.castDevice != nil {
		return *opts.castDevice, nil
	}
	if opts.target != "" {
		return cast.Device{Name: opts.target, IP: opts.target, Port: opts.port}, nil
	}
	fmt.Println("searching for Google Cast devices...")
	devices, err := discoverCast(ctx)
	if err != nil {
		return cast.Device{}, fmt.Errorf("discovery: %w", err)
	}
	if len(devices) == 0 {
		return cast.Device{}, errors.New("no Google Cast devices found")
	}
	fmt.Println("\navailable devices:")
	for i, d := range devices {
		fmt.Printf("  [%d] %s (%s) - %s\n", i+1, d.Name, d.Model, d.IP)
	}
	input := strings.TrimSpace(readCredential("\nselect device [1]: "))
	idx := 1
	if input != "" {
		if idx, err = strconv.Atoi(input); err != nil || idx < 1 || idx > len(devices) {
			return cast.Device{}, errors.New("invalid selection")
		}
	}
	d := devices[idx-1]
	fmt.Printf("selected: %s (%s)\n", d.Name, d.Addr())
	return d, nil
}

func discoverCast(ctx context.Context) ([]cast.Device, error) {
	discoverCtx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	devices, err := cast.Discover(discoverCtx)
	if err != nil {
		return nil, err
	}
	sort.Slice(devices, func(i, j int) bool {
		return compareIPs(devices[i].IP, devices[j].IP) < 0
	})
	return devices, nil
}

// castMediaInfo describes what the receiver is to load from mediaURL.
func castMediaInfo(ctx context.Context, location, mediaURL string, m *media) cast.MediaInfo {
	info := cast.MediaInfo{ContentID: mediaURL, Title: mediaTitle(location)}
	if m.session != nil {
		// Transmuxed Matroska: HLS with fMP4 segments.
		info.ContentType = contentTypeHLS
		info.HLSSegmentFormat = cast.HLSSegmentFormatFMP4
		info.HLSVideoSegmentFormat = cast.HLSSegmentFormatFMP4
		return info
	}
	probeCtx, cancel := context.WithTimeout(ctx, castProbeTimeout)
	defer cancel()
	info.ContentType = contentTypeOf(probeCtx, location, mediaURL)
	if info.ContentType == contentTypeHLS && hlsUsesFMP4(probeCtx, mediaURL) {
		info.HLSSegmentFormat = cast.HLSSegmentFormatFMP4
		info.HLSVideoSegmentFormat = cast.HLSSegmentFormatFMP4
	}
	return info
}

// mediaTitle is the file name of a path or URL, for the receiver to show.
func mediaTitle(location string) string {
	p := location
	if u, err := url.Parse(location); err == nil && u.Scheme != "" {
		p = u.Path
	}
	name := path.Base(strings.ReplaceAll(p, "\\", "/"))
	if name == "." || name == "/" {
		return location
	}
	if unescaped, err := url.PathUnescape(name); err == nil {
		return unescaped
	}
	return name
}

// contentTypeOf guesses the MIME type of the media at location from its
// extension, else from the server's Content-Type.
func contentTypeOf(ctx context.Context, location, mediaURL string) string {
	ext := strings.ToLower(path.Ext(mediaTitle(location)))
	if t, ok := castContentTypes[ext]; ok {
		return t
	}
	if t := mime.TypeByExtension(ext); t != "" {
		t, _, _ = strings.Cut(t, ";")
		return t
	}
	if strings.HasPrefix(mediaURL, "http://") || strings.HasPrefix(mediaURL, "https://") {
		if t := remoteContentType(ctx, mediaURL); t != "" {
			return t
		}
	}
	return contentTypeFallback
}

// remoteContentType asks the server for the Content-Type of mediaURL.
func remoteContentType(ctx context.Context, mediaURL string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, mediaURL, nil)
	if err != nil {
		return ""
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	resp.Body.Close()
	if resp.StatusCode >= 400 {
		return ""
	}
	t, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
	t = strings.ToLower(strings.TrimSpace(t))
	switch t {
	case "", "application/octet-stream", "binary/octet-stream":
		return ""
	case "application/vnd.apple.mpegurl", "audio/mpegurl", "audio/x-mpegurl":
		return contentTypeHLS
	}
	return t
}

// hlsUsesFMP4 reports whether the HLS presentation at playlistURL has fMP4
// segments (an EXT-X-MAP), looking into the first variant of a master
// playlist.
func hlsUsesFMP4(ctx context.Context, playlistURL string) bool {
	for range 2 {
		lines, err := fetchPlaylist(ctx, playlistURL)
		if err != nil {
			log.Printf("not probing HLS segment format: %v", err)
			return false
		}
		variant := ""
		master := false
		for _, line := range lines {
			switch {
			case strings.HasPrefix(line, "#EXT-X-MAP"):
				return true
			case strings.HasPrefix(line, "#EXT-X-STREAM-INF"):
				master = true
			case master && variant == "" && line != "" && !strings.HasPrefix(line, "#"):
				variant = line
			}
		}
		if variant == "" {
			return false
		}
		base, err := url.Parse(playlistURL)
		if err != nil {
			return false
		}
		ref, err := url.Parse(variant)
		if err != nil {
			return false
		}
		playlistURL = base.ResolveReference(ref).String()
	}
	return false
}

func fetchPlaylist(ctx context.Context, playlistURL string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, playlistURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("%s: %s", playlistURL, resp.Status)
	}
	var lines []string
	scanner := bufio.NewScanner(io.LimitReader(resp.Body, castProbeLimit))
	for scanner.Scan() {
		lines = append(lines, strings.TrimSpace(scanner.Text()))
	}
	return lines, scanner.Err()
}

// printCastDevices lists discovered Cast devices for discover.
func printCastDevices(devices []cast.Device) {
	for _, d := range devices {
		kind := "video"
		switch {
		case d.IsGroup():
			kind = "group"
		case !d.HasVideo():
			kind = "audio"
		}
		status := ""
		if d.StatusText != "" {
			status = "  now=" + d.StatusText
		}
		fmt.Printf("%-30s  %s  model=%-18s  %s%s\n", d.Name, d.Addr(), d.Model, kind, status)
	}
}
