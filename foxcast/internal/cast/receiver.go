package cast

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// receiverOrigin is the Origin a Web Receiver's requests carry: receiver apps
// are served from gstatic.com.
const receiverOrigin = "https://www.gstatic.com"

// receiverFetchLimit bounds how much of the loaded media the test receiver
// reads.
const receiverFetchLimit = 64 << 10

// receiverBroadcast is the destination of messages to every sender.
const receiverBroadcast = "*"

// ReceiverConfig configures a test Receiver.
type ReceiverConfig struct {
	// ListenAddress is the TCP address of the Cast channel, e.g.
	// "127.0.0.1:8009" or "127.0.0.1:0".
	ListenAddress string
	Logger        *log.Logger
	Debug         bool
	// HTTPClient fetches loaded media; nil uses a client with a 10 s timeout.
	HTTPClient *http.Client
	// MirrorDropOnce lists video (frame ID, packet ID) pairs whose first
	// transmission the receiver drops and NACKs, to test retransmission.
	MirrorDropOnce [][2]int
	// MirrorVideoDump, when set, receives each decrypted video frame in
	// order (an H.264 Annex-B stream).
	MirrorVideoDump io.Writer
}

// LoadRecord is a LOAD the test receiver handled.
type LoadRecord struct {
	ContentID             string
	ContentType           string
	HLSSegmentFormat      string
	HLSVideoSegmentFormat string
	StartSeconds          float64
	// FetchStatus is the HTTP status of fetching ContentID (0 if not
	// fetched); CORS is its Access-Control-Allow-Origin header.
	FetchStatus int
	CORS        string
	// Failed is the LOAD_FAILED reason, if the load failed.
	Failed string
}

// Receiver is a hardware-free Cast device for tests: the receiver platform
// and a Default Media Receiver that "plays" what it is given after fetching
// its start, as the real one would, with the Web Receiver's CORS rules.
type Receiver struct {
	cfg      ReceiverConfig
	listener net.Listener
	logger   *log.Logger

	mu       sync.Mutex
	conns    map[*receiverConn]struct{}
	app      *Application
	sessions int
	media    *receiverMedia
	mirror   *receiverMirror
	loads    []LoadRecord
	commands []string
	pongs    int
	closed   bool
	wg       sync.WaitGroup
}

type receiverMedia struct {
	id          int64
	info        map[string]any
	state       string
	idleReason  string
	position    float64
	playingFrom time.Time
}

type receiverConn struct {
	conn    net.Conn
	writeMu sync.Mutex
	// connected holds the (receiver endpoint, sender) virtual connections.
	connected map[[2]string]bool
}

// NewReceiver listens for Cast channels.
func NewReceiver(cfg ReceiverConfig) (*Receiver, error) {
	cert, err := selfSignedCertificate()
	if err != nil {
		return nil, err
	}
	ln, err := tls.Listen("tcp", cfg.ListenAddress, &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		return nil, fmt.Errorf("cast receiver: listen: %w", err)
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	return &Receiver{cfg: cfg, listener: ln, logger: logger, conns: make(map[*receiverConn]struct{})}, nil
}

func selfSignedCertificate() (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "foxCast test Cast receiver"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(48 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}

// Addr is the Cast channel's address.
func (r *Receiver) Addr() net.Addr { return r.listener.Addr() }

// Serve accepts senders until ctx is done or Close is called.
func (r *Receiver) Serve(ctx context.Context) error {
	go func() {
		<-ctx.Done()
		_ = r.Close()
	}()
	for {
		conn, err := r.listener.Accept()
		if err != nil {
			r.mu.Lock()
			closed := r.closed
			r.mu.Unlock()
			if closed {
				r.wg.Wait()
				return nil
			}
			return fmt.Errorf("cast receiver: accept: %w", err)
		}
		rc := &receiverConn{conn: conn, connected: make(map[[2]string]bool)}
		r.mu.Lock()
		r.conns[rc] = struct{}{}
		r.mu.Unlock()
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			if err := r.serveConn(rc); !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				r.logf("sender %s: %v", conn.RemoteAddr(), err)
			}
			r.mu.Lock()
			delete(r.conns, rc)
			r.mu.Unlock()
			_ = conn.Close()
		}()
	}
}

// Close stops listening and drops every sender.
func (r *Receiver) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	r.mirror.close()
	for rc := range r.conns {
		_ = rc.conn.Close()
	}
	r.mu.Unlock()
	return r.listener.Close()
}

// Loads lists the LOAD requests handled so far.
func (r *Receiver) Loads() []LoadRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]LoadRecord(nil), r.loads...)
}

// Commands lists the media and app commands handled so far (LOAD, PAUSE,
// PLAY, SEEK, STOP, LAUNCH, STOP_APP).
func (r *Receiver) Commands() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.commands...)
}

// RunningApp is the running app's ID, empty when idle.
func (r *Receiver) RunningApp() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.app == nil {
		return ""
	}
	return r.app.AppID
}

// FinishMedia plays the loaded media to its end.
func (r *Receiver) FinishMedia() {
	r.mu.Lock()
	if r.media == nil {
		r.mu.Unlock()
		return
	}
	r.media.state, r.media.idleReason = PlayerStateIdle, IdleReasonFinished
	status, transport := r.mediaStatusLocked(0), r.app.TransportID
	r.mu.Unlock()
	r.broadcast(transport, namespaceMedia, status)
}

// QuitApp closes the running app as the device's remote would.
func (r *Receiver) QuitApp() {
	r.mu.Lock()
	if r.app == nil {
		r.mu.Unlock()
		return
	}
	transport := r.stopAppLocked()
	status := r.receiverStatusLocked(0)
	r.mu.Unlock()
	r.broadcast(transport, namespaceConnection, map[string]any{"type": typeClose})
	r.broadcast(platformReceiverID, namespaceReceiver, status)
}

func (r *Receiver) logf(format string, args ...any) {
	r.logger.Printf("cast receiver: "+format, args...)
}

func (r *Receiver) serveConn(rc *receiverConn) error {
	for {
		frame, err := readFrame(rc.conn)
		if err != nil {
			return err
		}
		if frame.binary {
			continue
		}
		if r.cfg.Debug && frame.namespace != namespaceHeartbeat {
			r.logf("← %s→%s %s %s", frame.sourceID, frame.destinationID, frame.namespace, frame.payloadUTF8)
		}
		var head header
		if err := json.Unmarshal([]byte(frame.payloadUTF8), &head); err != nil {
			r.logf("malformed payload: %v", err)
			continue
		}
		var payload map[string]any
		_ = json.Unmarshal([]byte(frame.payloadUTF8), &payload)
		if err := r.handle(rc, frame, head, payload); err != nil {
			return err
		}
	}
}

func (r *Receiver) handle(rc *receiverConn, frame *castMessage, head header, payload map[string]any) error {
	endpoint, sender := frame.destinationID, frame.sourceID
	reply := func(namespace string, body map[string]any) error {
		if head.RequestID != 0 {
			body["requestId"] = head.RequestID
		}
		return rc.send(endpoint, sender, namespace, body)
	}
	switch frame.namespace {
	case namespaceConnection:
		rc.writeMu.Lock()
		switch head.Type {
		case typeConnect:
			rc.connected[[2]string{endpoint, sender}] = true
		case typeClose:
			delete(rc.connected, [2]string{endpoint, sender})
		}
		rc.writeMu.Unlock()
		return nil
	case namespaceHeartbeat:
		switch head.Type {
		case typePing:
			return rc.send(endpoint, sender, namespaceHeartbeat, map[string]any{"type": typePong})
		case typePong:
			r.mu.Lock()
			r.pongs++
			r.mu.Unlock()
		}
		return nil
	}
	rc.writeMu.Lock()
	connected := rc.connected[[2]string{endpoint, sender}]
	rc.writeMu.Unlock()
	if !connected {
		r.logf("dropping %s to %s: no virtual connection", head.Type, endpoint)
		return nil
	}

	switch frame.namespace {
	case namespaceReceiver:
		if endpoint != platformReceiverID {
			return nil
		}
		return r.handleReceiver(rc, head, payload, reply)
	case namespaceMedia, namespaceWebRTC:
		r.mu.Lock()
		appID := ""
		if r.app != nil && r.app.TransportID == endpoint {
			appID = r.app.AppID
		}
		r.mu.Unlock()
		switch {
		case frame.namespace == namespaceMedia && appID == DefaultMediaReceiverAppID:
			return r.handleMedia(head, payload, reply)
		case frame.namespace == namespaceWebRTC && head.Type == typeOffer && (appID == MirroringAppID || appID == AudioMirroringAppID):
			host, _, _ := net.SplitHostPort(r.listener.Addr().String())
			return r.handleOffer([]byte(frame.payloadUTF8), host, reply)
		}
	}
	return nil
}

// receiverApp is the display name and namespace of an app the test receiver
// runs.
func receiverApp(appID string) (name, namespace string, ok bool) {
	switch appID {
	case DefaultMediaReceiverAppID:
		return "Default Media Receiver", namespaceMedia, true
	case MirroringAppID:
		return "Chrome Mirroring", namespaceWebRTC, true
	case AudioMirroringAppID:
		return "Chrome Audio Mirroring", namespaceWebRTC, true
	}
	return "", "", false
}

// stopAppLocked ends the running app; it returns its transport ID.
func (r *Receiver) stopAppLocked() string {
	if r.app == nil {
		return ""
	}
	transport := r.app.TransportID
	r.app, r.media = nil, nil
	r.mirror.close()
	return transport
}

func (r *Receiver) handleReceiver(rc *receiverConn, head header, payload map[string]any, reply func(string, map[string]any) error) error {
	switch head.Type {
	case typeGetStatus:
		r.mu.Lock()
		status := r.receiverStatusLocked(0)
		r.mu.Unlock()
		return reply(namespaceReceiver, status)
	case typeLaunch:
		appID, _ := payload["appId"].(string)
		r.mu.Lock()
		r.commands = append(r.commands, typeLaunch+" "+appID)
		name, namespace, known := receiverApp(appID)
		if !known {
			r.mu.Unlock()
			return reply(namespaceReceiver, map[string]any{"type": typeLaunchError, "reason": "NOT_FOUND"})
		}
		replaced := ""
		if r.app != nil && r.app.AppID != appID {
			replaced = r.stopAppLocked()
		}
		if r.app == nil {
			r.sessions++
			id := make([]byte, 16)
			_, _ = rand.Read(id)
			r.app = &Application{
				AppID:       appID,
				DisplayName: name,
				SessionID:   hex.EncodeToString(id),
				TransportID: fmt.Sprintf("web-%d", r.sessions),
				StatusText:  "Ready To Cast",
			}
			r.app.Namespaces = append(r.app.Namespaces, struct {
				Name string `json:"name"`
			}{namespace})
		}
		status := r.receiverStatusLocked(0)
		r.mu.Unlock()
		if replaced != "" {
			r.broadcast(replaced, namespaceConnection, map[string]any{"type": typeClose})
		}
		return reply(namespaceReceiver, status)
	case typeStop:
		sessionID, _ := payload["sessionId"].(string)
		r.mu.Lock()
		r.commands = append(r.commands, "STOP_APP")
		if r.app == nil || r.app.SessionID != sessionID {
			r.mu.Unlock()
			return reply(namespaceReceiver, map[string]any{"type": typeInvalidRequest, "reason": "INVALID_SESSION_ID"})
		}
		transport := r.stopAppLocked()
		status := r.receiverStatusLocked(0)
		r.mu.Unlock()
		r.broadcast(transport, namespaceConnection, map[string]any{"type": typeClose})
		return reply(namespaceReceiver, status)
	}
	return reply(namespaceReceiver, map[string]any{"type": typeInvalidRequest, "reason": "INVALID_COMMAND"})
}

func (r *Receiver) handleMedia(head header, payload map[string]any, reply func(string, map[string]any) error) error {
	if head.Type == typeLoad {
		return r.load(payload, reply)
	}
	r.mu.Lock()
	if head.Type == typeGetStatus {
		status := r.mediaStatusLocked(0)
		r.mu.Unlock()
		return reply(namespaceMedia, status)
	}
	id, _ := payload["mediaSessionId"].(float64)
	if r.media == nil || int64(id) != r.media.id {
		r.mu.Unlock()
		return reply(namespaceMedia, map[string]any{"type": typeInvalidRequest, "reason": "INVALID_MEDIA_SESSION_ID"})
	}
	m := r.media
	now := time.Now()
	if m.state == PlayerStatePlaying {
		m.position += now.Sub(m.playingFrom).Seconds()
	}
	switch head.Type {
	case typePause:
		m.state = PlayerStatePaused
	case typePlay:
		m.state = PlayerStatePlaying
	case typeSeek:
		pos, _ := payload["currentTime"].(float64)
		m.position = pos
		r.commands = append(r.commands, fmt.Sprintf("SEEK %g", pos))
	case typeStop:
		m.state, m.idleReason = PlayerStateIdle, IdleReasonCancelled
	default:
		r.mu.Unlock()
		return reply(namespaceMedia, map[string]any{"type": typeInvalidRequest, "reason": "INVALID_COMMAND"})
	}
	m.playingFrom = now
	if head.Type != typeSeek {
		r.commands = append(r.commands, head.Type)
	}
	status := r.mediaStatusLocked(0)
	r.mu.Unlock()
	return reply(namespaceMedia, status)
}

// load fetches the media the way the Web Receiver would and starts "playing"
// it.
func (r *Receiver) load(payload map[string]any, reply func(string, map[string]any) error) error {
	media, _ := payload["media"].(map[string]any)
	str := func(key string) string { s, _ := media[key].(string); return s }
	rec := LoadRecord{
		ContentID:             str("contentId"),
		ContentType:           str("contentType"),
		HLSSegmentFormat:      str("hlsSegmentFormat"),
		HLSVideoSegmentFormat: str("hlsVideoSegmentFormat"),
	}
	rec.StartSeconds, _ = payload["currentTime"].(float64)
	if url := str("contentUrl"); url != "" {
		rec.ContentID = url
	}
	detailed := r.fetch(&rec)
	r.mu.Lock()
	r.commands = append(r.commands, typeLoad)
	r.loads = append(r.loads, rec)
	if rec.Failed != "" {
		r.mu.Unlock()
		return reply(namespaceMedia, map[string]any{"type": typeLoadFailed, "reason": rec.Failed, "detailedErrorCode": detailed})
	}
	var id int64 = 1
	if r.media != nil {
		id = r.media.id + 1
	}
	r.media = &receiverMedia{id: id, info: media, state: PlayerStatePlaying, position: rec.StartSeconds, playingFrom: time.Now()}
	status := r.mediaStatusLocked(0)
	r.mu.Unlock()
	return reply(namespaceMedia, status)
}

// fetch requests the start of rec's media, recording the outcome. Adaptive
// streams (HLS, DASH) are fetched by script (MPL/Shaka), which needs a CORS
// header; progressive media is a <video> source, which does not. The returned
// code is the Web Receiver's DetailedErrorCode for a failure.
func (r *Receiver) fetch(rec *LoadRecord) int {
	if !strings.HasPrefix(rec.ContentID, "http://") && !strings.HasPrefix(rec.ContentID, "https://") {
		rec.Failed = "unsupported URL"
		return detailedErrorLoadFailed
	}
	req, err := http.NewRequest(http.MethodGet, rec.ContentID, nil)
	if err != nil {
		rec.Failed = err.Error()
		return detailedErrorLoadFailed
	}
	req.Header.Set("Origin", receiverOrigin)
	resp, err := r.cfg.HTTPClient.Do(req)
	if err != nil {
		rec.Failed = err.Error()
		return detailedErrorLoadFailed
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, receiverFetchLimit))
	rec.FetchStatus = resp.StatusCode
	rec.CORS = resp.Header.Get("Access-Control-Allow-Origin")
	adaptive := isHLSType(rec.ContentType) || rec.ContentType == "application/dash+xml"
	switch {
	case resp.StatusCode >= 400:
		rec.Failed = resp.Status
	case adaptive && rec.CORS != "*" && rec.CORS != receiverOrigin:
		rec.Failed = "blocked by CORS policy"
	default:
		return 0
	}
	if isHLSType(rec.ContentType) {
		return detailedErrorHLSNetworkMasterPlaylist
	}
	return detailedErrorLoadFailed
}

// Web Receiver DetailedErrorCodes the test receiver reports.
const (
	detailedErrorHLSNetworkMasterPlaylist = 311
	detailedErrorLoadFailed               = 905
)

func isHLSType(contentType string) bool {
	switch strings.ToLower(contentType) {
	case "application/x-mpegurl", "application/vnd.apple.mpegurl", "audio/mpegurl":
		return true
	}
	return false
}

func (r *Receiver) receiverStatusLocked(requestID int64) map[string]any {
	status := map[string]any{"volume": Volume{Level: 1}}
	if r.app != nil {
		status["applications"] = []Application{*r.app}
	}
	body := map[string]any{"type": typeReceiverStatus, "status": status}
	if requestID != 0 {
		body["requestId"] = requestID
	}
	return body
}

func (r *Receiver) mediaStatusLocked(requestID int64) map[string]any {
	statuses := []map[string]any{}
	if m := r.media; m != nil {
		position := m.position
		if m.state == PlayerStatePlaying {
			position += time.Since(m.playingFrom).Seconds()
		}
		st := map[string]any{
			"mediaSessionId": m.id,
			"playerState":    m.state,
			"currentTime":    position,
			"playbackRate":   1,
			"media":          m.info,
		}
		if m.idleReason != "" {
			st["idleReason"] = m.idleReason
		}
		statuses = append(statuses, st)
	}
	body := map[string]any{"type": typeMediaStatus, "status": statuses}
	if requestID != 0 {
		body["requestId"] = requestID
	}
	return body
}

// broadcast sends body from endpoint to every sender connected to it.
func (r *Receiver) broadcast(endpoint, namespace string, body map[string]any) {
	r.mu.Lock()
	conns := make([]*receiverConn, 0, len(r.conns))
	for rc := range r.conns {
		conns = append(conns, rc)
	}
	r.mu.Unlock()
	for _, rc := range conns {
		rc.writeMu.Lock()
		var senders []string
		for key := range rc.connected {
			if key[0] == endpoint {
				senders = append(senders, key[1])
			}
		}
		rc.writeMu.Unlock()
		if len(senders) == 0 {
			continue
		}
		if err := rc.send(endpoint, receiverBroadcast, namespace, body); err != nil {
			r.logf("broadcast: %v", err)
		}
	}
}

func (rc *receiverConn) send(source, destination, namespace string, body map[string]any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	rc.writeMu.Lock()
	defer rc.writeMu.Unlock()
	return writeFrame(rc.conn, &castMessage{
		sourceID:      source,
		destinationID: destination,
		namespace:     namespace,
		payloadUTF8:   string(payload),
	})
}
