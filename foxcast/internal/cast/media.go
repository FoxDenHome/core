package cast

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
)

// Stream types of MediaInformation.streamType.
const (
	StreamTypeBuffered = "BUFFERED"
	StreamTypeLive     = "LIVE"
)

// HLS segment formats of MediaInformation.hlsSegmentFormat and
// hlsVideoSegmentFormat. The Web Receiver assumes MPEG-TS without them.
const (
	HLSSegmentFormatFMP4 = "fmp4"
)

// Player states and idle reasons of MEDIA_STATUS.
const (
	PlayerStateIdle      = "IDLE"
	PlayerStatePlaying   = "PLAYING"
	PlayerStatePaused    = "PAUSED"
	PlayerStateBuffering = "BUFFERING"

	IdleReasonFinished    = "FINISHED"
	IdleReasonCancelled   = "CANCELLED"
	IdleReasonInterrupted = "INTERRUPTED"
	IdleReasonError       = "ERROR"
)

// ErrInterrupted means another sender loaded something else.
var ErrInterrupted = errors.New("cast: playback was replaced by other media")

// MediaInfo describes what to load (the Web Receiver's MediaInformation).
type MediaInfo struct {
	// ContentID is the media URL.
	ContentID string
	// ContentType is its MIME type, e.g. video/mp4 or application/x-mpegurl.
	ContentType string
	// StreamType is StreamTypeBuffered (default) or StreamTypeLive.
	StreamType string
	// Title is shown by the Default Media Receiver.
	Title string
	// HLSSegmentFormat and HLSVideoSegmentFormat tell the receiver an HLS
	// presentation's segments are not MPEG-TS (HLSSegmentFormatFMP4).
	HLSSegmentFormat      string
	HLSVideoSegmentFormat string
}

func (i MediaInfo) json() map[string]any {
	streamType := i.StreamType
	if streamType == "" {
		streamType = StreamTypeBuffered
	}
	media := map[string]any{
		"contentId":   i.ContentID,
		"contentUrl":  i.ContentID,
		"contentType": i.ContentType,
		"streamType":  streamType,
	}
	if i.Title != "" {
		media["metadata"] = map[string]any{"metadataType": 0, "title": i.Title}
	}
	if i.HLSSegmentFormat != "" {
		media["hlsSegmentFormat"] = i.HLSSegmentFormat
	}
	if i.HLSVideoSegmentFormat != "" {
		media["hlsVideoSegmentFormat"] = i.HLSVideoSegmentFormat
	}
	return media
}

// MediaStatus is one entry of MEDIA_STATUS.
type MediaStatus struct {
	MediaSessionID int64   `json:"mediaSessionId"`
	PlayerState    string  `json:"playerState"`
	IdleReason     string  `json:"idleReason"`
	CurrentTime    float64 `json:"currentTime"`
	PlaybackRate   float64 `json:"playbackRate"`
	Media          *struct {
		Duration float64 `json:"duration"`
	} `json:"media"`
}

// Duration is the media's duration in seconds, 0 if unknown or live.
func (s MediaStatus) Duration() float64 {
	if s.Media == nil {
		return 0
	}
	return s.Media.Duration
}

func parseMediaStatus(m *message) ([]MediaStatus, error) {
	var body struct {
		Status []MediaStatus `json:"status"`
	}
	if err := json.Unmarshal(m.payload, &body); err != nil {
		return nil, fmt.Errorf("cast: MEDIA_STATUS: %w", err)
	}
	return body.Status, nil
}

// MediaSession is media loaded in a receiver app.
type MediaSession struct {
	client *Client
	app    Application

	unsubscribe func()

	mu             sync.Mutex
	mediaSessionID int64
	status         MediaStatus
	// lastError is the latest ERROR message, which a Web Receiver sends
	// before reporting IDLE/ERROR.
	lastError *Error
	ended     chan struct{}
	endErr    error
}

// Play launches the Default Media Receiver (or reuses it) and loads info,
// starting at startSeconds. It returns once the receiver has accepted the
// media.
func (c *Client) Play(ctx context.Context, info MediaInfo, startSeconds float64) (*MediaSession, error) {
	app, err := c.Launch(ctx, DefaultMediaReceiverAppID)
	if err != nil {
		return nil, err
	}
	if err := c.connect(app.TransportID); err != nil {
		return nil, err
	}
	s := &MediaSession{client: c, app: *app, ended: make(chan struct{})}
	s.unsubscribe = c.subscribe(s.handle)

	reply, err := c.request(ctx, namespaceMedia, app.TransportID, map[string]any{
		"type":        typeLoad,
		"sessionId":   app.SessionID,
		"media":       info.json(),
		"autoplay":    true,
		"currentTime": startSeconds,
	})
	if err != nil {
		s.unsubscribe()
		return nil, fmt.Errorf("load %s: %w", info.ContentID, err)
	}
	statuses, err := parseMediaStatus(reply)
	if err != nil {
		s.unsubscribe()
		return nil, err
	}
	if len(statuses) == 0 {
		s.unsubscribe()
		return nil, fmt.Errorf("load %s: receiver reported no media session", info.ContentID)
	}
	s.mu.Lock()
	s.mediaSessionID = statuses[0].MediaSessionID
	s.mu.Unlock()
	s.update(statuses)
	return s, nil
}

// handle follows the session's unsolicited messages (from the read loop).
func (s *MediaSession) handle(m *message) {
	switch {
	case m.namespace == namespaceMedia && m.source == s.app.TransportID:
		switch m.Type {
		case typeMediaStatus:
			if statuses, err := parseMediaStatus(m); err == nil {
				s.update(statuses)
			}
		case typeError:
			s.mu.Lock()
			s.lastError = m.err().(*Error)
			s.mu.Unlock()
		}
	case m.namespace == namespaceReceiver && m.Type == typeReceiverStatus:
		if status, err := parseReceiverStatus(m); err == nil && status.session(s.app.SessionID) == nil {
			s.end(nil) // the app was closed on the device or replaced
		}
	case m.namespace == namespaceConnection && m.Type == typeClose && m.source == s.app.TransportID:
		s.end(nil)
	}
}

func (s *MediaSession) update(statuses []MediaStatus) {
	s.mu.Lock()
	id := s.mediaSessionID
	s.mu.Unlock()
	if id == 0 {
		return // the LOAD reply has not arrived yet
	}
	for _, st := range statuses {
		if st.MediaSessionID != id {
			continue
		}
		s.mu.Lock()
		s.status = st
		lastError := s.lastError
		s.mu.Unlock()
		if st.PlayerState != PlayerStateIdle {
			return
		}
		switch st.IdleReason {
		case IdleReasonFinished, IdleReasonCancelled:
			s.end(nil)
		case IdleReasonInterrupted:
			s.end(ErrInterrupted)
		case IdleReasonError:
			if lastError == nil {
				lastError = &Error{Type: "MEDIA_ERROR"}
			}
			s.end(lastError)
		}
		return
	}
	// The media session is gone without a final status.
	if len(statuses) == 0 {
		s.end(nil)
	}
}

func (s *MediaSession) end(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.ended:
	default:
		s.endErr = err
		close(s.ended)
	}
}

// App is the receiver app playing the media.
func (s *MediaSession) App() Application { return s.app }

// Status is the latest media status.
func (s *MediaSession) Status() MediaStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// Wait blocks until playback ends: nil when the media finished or was
// stopped on the device, ErrInterrupted when replaced, an *Error when the
// receiver failed to play it, or ctx's error.
func (s *MediaSession) Wait(ctx context.Context) error {
	select {
	case <-s.ended:
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.endErr
	case <-ctx.Done():
		return ctx.Err()
	case <-s.client.Done():
		return fmt.Errorf("cast: connection lost: %w", s.client.err)
	}
}

func (s *MediaSession) command(ctx context.Context, payload map[string]any) error {
	s.mu.Lock()
	payload["mediaSessionId"] = s.mediaSessionID
	s.mu.Unlock()
	reply, err := s.client.request(ctx, namespaceMedia, s.app.TransportID, payload)
	if err != nil {
		return err
	}
	if reply.Type == typeMediaStatus {
		if statuses, err := parseMediaStatus(reply); err == nil {
			s.update(statuses)
		}
	}
	return nil
}

// Pause pauses playback.
func (s *MediaSession) Pause(ctx context.Context) error {
	return s.command(ctx, map[string]any{"type": typePause})
}

// Resume resumes paused playback.
func (s *MediaSession) Resume(ctx context.Context) error {
	return s.command(ctx, map[string]any{"type": typePlay})
}

// Seek moves playback to position seconds.
func (s *MediaSession) Seek(ctx context.Context, position float64) error {
	return s.command(ctx, map[string]any{"type": typeSeek, "currentTime": position})
}

// Close stops the receiver app, returning the device to its idle screen, and
// stops following the session. The Client stays open. When another sender
// replaced the media, the app is theirs now and is left running.
func (s *MediaSession) Close(ctx context.Context) error {
	defer s.unsubscribe()
	select {
	case <-s.client.Done():
		return nil
	default:
	}
	ended := false
	select {
	case <-s.ended:
		ended = true
		s.mu.Lock()
		interrupted := errors.Is(s.endErr, ErrInterrupted)
		s.mu.Unlock()
		if interrupted {
			return nil
		}
	default:
	}
	err := s.client.StopApp(ctx, s.app.SessionID)
	if ended {
		return nil // the app may be gone already
	}
	s.end(nil)
	return err
}
