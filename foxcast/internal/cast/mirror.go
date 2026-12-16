package cast

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"
)

// Cast Streaming (screen mirroring). See docs/13-google-cast.md; values follow
// Open Screen's SenderSession as Chrome configures it.
const (
	// MirroringAppID and AudioMirroringAppID are the Cast Streaming receiver
	// apps for screen and audio, and for audio only.
	MirroringAppID      = "0F5096E8"
	AudioMirroringAppID = "85CDB22F"

	namespaceWebRTC = "urn:x-cast:com.google.cast.webrtc"
	typeOffer       = "OFFER"
	typeAnswer      = "ANSWER"

	// Chrome's payload types (Open Screen's default use_android_rtp_hack):
	// 127 for audio and 96 for video, whatever the codec.
	audioPayloadType = 127
	videoPayloadType = 96

	// MirrorAudioSampleRate is the Opus clock and sample rate.
	MirrorAudioSampleRate = 48000
	mirrorAudioChannels   = 2
	mirrorAudioBitrate    = 128000
	videoClockRate        = 90000

	// DefaultMirrorDelay is Open Screen's default target playout delay.
	DefaultMirrorDelay = 400 * time.Millisecond

	rtcpReportInterval  = 500 * time.Millisecond
	mirrorInactivity    = 15 * time.Second
	maxUnackedFrames    = 120
	answerTimeout       = 15 * time.Second
	retransmitMinPeriod = 20 * time.Millisecond
)

// MirrorConfig describes the streams to offer.
type MirrorConfig struct {
	// Video offers an H.264 stream of at most Width×Height at FPS.
	Video         bool
	Width, Height int
	FPS           int
	// VideoBitrate is the maximum video bitrate in bit/s.
	VideoBitrate int
	// Audio offers a stereo 48 kHz Opus stream.
	Audio bool
	// TargetDelay is the playout delay; 0 uses DefaultMirrorDelay.
	TargetDelay time.Duration
	// Logf, when set, receives RTCP events (NACKs, picture loss).
	Logf func(format string, args ...any)
}

// MirrorSession is a running Cast Streaming session.
type MirrorSession struct {
	client *Client
	app    Application
	conn   *net.UDPConn
	epoch  time.Time
	logf   func(string, ...any)

	audio, video *mirrorStream
	// MaxWidth and MaxHeight are the receiver's video limits (0 if it gave
	// none).
	MaxWidth, MaxHeight int

	unsubscribe func()
	mu          sync.Mutex
	lastRTCP    time.Time
	ended       chan struct{}
	endErr      error
	closeOnce   sync.Once
}

type mirrorStream struct {
	session      *MirrorSession
	video        bool
	payloadType  uint8
	clockRate    int
	ssrc         uint32
	receiverSSRC uint32
	block        cipher.Block
	ivMask       [16]byte

	mu          sync.Mutex
	nextFrameID uint32
	// checkpoint is the receiver's last fully received frame, -1 before any.
	checkpoint  int64
	sequence    uint16
	frames      map[uint32]*sentFrame
	needKey     bool
	started     bool
	lastRTP     uint32
	packetCount uint32
	octetCount  uint32
}

type sentFrame struct {
	packets  [][]byte
	lastSent []time.Time
	// resent is when each packet was last retransmitted (zero: never).
	resent []time.Time
}

// ErrMirrorEnded is returned when sending on a session that has ended.
var ErrMirrorEnded = errors.New("cast: mirroring session ended")

// offerStream is the OFFER's view of a stream, kept to match the ANSWER.
type offerStream struct {
	index  int
	stream *mirrorStream
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func newMirrorStream(video bool) (*mirrorStream, map[string]any, error) {
	var key [16]byte
	s := &mirrorStream{video: video, checkpoint: -1, frames: make(map[uint32]*sentFrame), needKey: video}
	copy(key[:], randomBytes(16))
	copy(s.ivMask[:], randomBytes(16))
	block, err := newFrameCipher(key)
	if err != nil {
		return nil, nil, err
	}
	s.block = block
	s.sequence = binary.BigEndian.Uint16(randomBytes(2))
	// Open Screen's ranges: audio 1–50000, video 50001–100000.
	r := binary.BigEndian.Uint32(randomBytes(4)) % 50000
	desc := map[string]any{
		"rtpProfile":           "cast",
		"aesKey":               hex.EncodeToString(key[:]),
		"aesIvMask":            hex.EncodeToString(s.ivMask[:]),
		"receiverRtcpEventLog": false,
	}
	if video {
		s.payloadType, s.clockRate, s.ssrc = videoPayloadType, videoClockRate, 50001+r
		desc["type"] = "video_source"
		desc["codecName"] = "h264"
		desc["channels"] = 1
	} else {
		s.payloadType, s.clockRate, s.ssrc = audioPayloadType, MirrorAudioSampleRate, 1+r
		desc["type"] = "audio_source"
		desc["codecName"] = "opus"
		desc["channels"] = mirrorAudioChannels
		desc["bitRate"] = mirrorAudioBitrate
	}
	desc["rtpPayloadType"] = s.payloadType
	desc["ssrc"] = s.ssrc
	desc["timeBase"] = "1/" + strconv.Itoa(s.clockRate)
	return s, desc, nil
}

// answer is the receiver's ANSWER.
type answer struct {
	Type   string `json:"type"`
	SeqNum int64  `json:"seqNum"`
	Result string `json:"result"`
	Error  *struct {
		Code        int    `json:"code"`
		Description string `json:"description"`
	} `json:"error"`
	Answer struct {
		UDPPort     int      `json:"udpPort"`
		SendIndexes []int    `json:"sendIndexes"`
		SSRCs       []uint32 `json:"ssrcs"`
		Constraints *struct {
			Video *struct {
				MaxDimensions *struct {
					Width  int `json:"width"`
					Height int `json:"height"`
				} `json:"maxDimensions"`
			} `json:"video"`
		} `json:"constraints"`
	} `json:"answer"`
}

// StartMirroring launches the Cast Streaming receiver app, negotiates the
// streams in cfg and opens their UDP path. Send frames with SendVideo and
// SendAudio, starting with a video key frame.
func (c *Client) StartMirroring(ctx context.Context, cfg MirrorConfig) (*MirrorSession, error) {
	if !cfg.Video && !cfg.Audio {
		return nil, errors.New("cast: nothing to mirror")
	}
	if cfg.TargetDelay == 0 {
		cfg.TargetDelay = DefaultMirrorDelay
	}
	if cfg.FPS == 0 {
		cfg.FPS = 30
	}
	if cfg.VideoBitrate == 0 {
		cfg.VideoBitrate = 5_000_000
	}
	appID := MirroringAppID
	if !cfg.Video {
		appID = AudioMirroringAppID
	}
	app, err := c.Launch(ctx, appID)
	if err != nil {
		return nil, err
	}
	if err := c.connect(app.TransportID); err != nil {
		return nil, err
	}

	var offered []offerStream
	var streams []map[string]any
	add := func(video bool) error {
		s, desc, err := newMirrorStream(video)
		if err != nil {
			return err
		}
		desc["index"] = len(offered)
		desc["targetDelay"] = cfg.TargetDelay.Milliseconds()
		if video {
			desc["maxFrameRate"] = strconv.Itoa(cfg.FPS)
			desc["maxBitRate"] = cfg.VideoBitrate
			desc["resolutions"] = []map[string]int{{"width": cfg.Width, "height": cfg.Height}}
		}
		offered = append(offered, offerStream{index: len(offered), stream: s})
		streams = append(streams, desc)
		return nil
	}
	if cfg.Audio {
		if err := add(false); err != nil {
			return nil, err
		}
	}
	if cfg.Video {
		if err := add(true); err != nil {
			return nil, err
		}
	}

	seqNum := c.nextID.Add(1)
	answers := make(chan *answer, 1)
	unsubscribe := c.subscribe(func(m *message) {
		if m.namespace != namespaceWebRTC || m.source != app.TransportID || m.Type != typeAnswer {
			return
		}
		var a answer
		if json.Unmarshal(m.payload, &a) == nil && a.SeqNum == seqNum {
			select {
			case answers <- &a:
			default:
			}
		}
	})
	defer unsubscribe()
	err = c.send(namespaceWebRTC, app.TransportID, map[string]any{
		"type":   typeOffer,
		"seqNum": seqNum,
		"offer":  map[string]any{"castMode": "mirroring", "supportedStreams": streams},
	})
	if err != nil {
		return nil, err
	}
	var a *answer
	select {
	case a = <-answers:
	case <-time.After(answerTimeout):
		return nil, errors.New("cast: the receiver did not answer the mirroring OFFER")
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		return nil, fmt.Errorf("cast: channel closed: %w", c.err)
	}
	if a.Result != "ok" {
		if a.Error != nil {
			return nil, fmt.Errorf("cast: mirroring OFFER rejected: %s (%d)", a.Error.Description, a.Error.Code)
		}
		return nil, fmt.Errorf("cast: mirroring OFFER rejected (%s)", a.Result)
	}
	if len(a.Answer.SendIndexes) != len(a.Answer.SSRCs) || a.Answer.UDPPort <= 0 {
		return nil, errors.New("cast: malformed ANSWER")
	}

	s := &MirrorSession{client: c, app: *app, logf: cfg.Logf, ended: make(chan struct{})}
	if s.logf == nil {
		s.logf = func(string, ...any) {}
	}
	for i, index := range a.Answer.SendIndexes {
		if index < 0 || index >= len(offered) {
			return nil, fmt.Errorf("cast: ANSWER selects unknown stream %d", index)
		}
		st := offered[index].stream
		st.session, st.receiverSSRC = s, a.Answer.SSRCs[i]
		if st.video {
			s.video = st
		} else {
			s.audio = st
		}
	}
	if cfg.Video && s.video == nil {
		return nil, errors.New("cast: the receiver declined H.264 video")
	}
	if cfg.Audio && s.audio == nil {
		return nil, errors.New("cast: the receiver declined Opus audio")
	}
	if con := a.Answer.Constraints; con != nil && con.Video != nil && con.Video.MaxDimensions != nil {
		s.MaxWidth, s.MaxHeight = con.Video.MaxDimensions.Width, con.Video.MaxDimensions.Height
	}

	host, _, err := net.SplitHostPort(c.RemoteAddr().String())
	if err != nil {
		return nil, err
	}
	raddr, err := net.ResolveUDPAddr("udp", net.JoinHostPort(host, strconv.Itoa(a.Answer.UDPPort)))
	if err != nil {
		return nil, err
	}
	s.conn, err = net.DialUDP("udp", nil, raddr)
	if err != nil {
		return nil, fmt.Errorf("cast: mirroring UDP: %w", err)
	}
	s.epoch = time.Now()
	s.lastRTCP = s.epoch
	s.unsubscribe = c.subscribe(s.handle)
	go s.readRTCP()
	go s.reportLoop()
	return s, nil
}

// HasVideo and HasAudio report the negotiated streams.
func (s *MirrorSession) HasVideo() bool { return s.video != nil }
func (s *MirrorSession) HasAudio() bool { return s.audio != nil }

// App is the receiver app running the session.
func (s *MirrorSession) App() Application { return s.app }

// SendVideo sends an encoded H.264 access unit (Annex B, with in-band SPS/PPS
// on key frames) captured at pts. Delta frames are dropped until the next key
// frame when the receiver lost the picture or fell behind.
func (s *MirrorSession) SendVideo(data []byte, keyFrame bool, pts time.Time) error {
	if s.video == nil {
		return errors.New("cast: no video stream")
	}
	return s.video.send(data, keyFrame, pts)
}

// SendAudio sends an Opus frame whose first sample was captured at pts.
func (s *MirrorSession) SendAudio(data []byte, pts time.Time) error {
	if s.audio == nil {
		return errors.New("cast: no audio stream")
	}
	return s.audio.send(data, true, pts)
}

func (st *mirrorStream) rtpAt(t time.Time) uint32 {
	return uint32(t.Sub(st.session.epoch).Nanoseconds() * int64(st.clockRate) / int64(time.Second))
}

func (st *mirrorStream) send(data []byte, keyFrame bool, pts time.Time) error {
	select {
	case <-st.session.ended:
		if err := st.session.Err(); err != nil {
			return err
		}
		return ErrMirrorEnded
	default:
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.video && !keyFrame && st.needKey {
		return nil
	}
	if int64(st.nextFrameID)-st.checkpoint-1 >= maxUnackedFrames {
		// The receiver is not keeping up; deltas after a gap are useless.
		st.needKey = st.video
		return nil
	}
	if keyFrame {
		st.needKey = false
	}
	id := st.nextFrameID
	f := &rtpFrame{frameID: id, referencedID: id, keyFrame: keyFrame, rtpTimestamp: st.rtpAt(pts)}
	if st.video && !keyFrame {
		f.referencedID = id - 1
	}
	if st.started && int32(f.rtpTimestamp-st.lastRTP) <= 0 {
		f.rtpTimestamp = st.lastRTP + 1
	}
	f.data = cryptFrame(st.block, st.ivMask, id, data)
	packets, err := packetize(f, st.payloadType, st.ssrc, st.sequence)
	if err != nil {
		return err
	}
	if !st.started {
		// Receivers drop packet 0 of each frame until they have a Sender
		// Report (Open Screen receiver_impl.cc).
		st.started = true
		st.lastRTP = f.rtpTimestamp
		if err := st.sendReportLocked(time.Now()); err != nil {
			return err
		}
	}
	st.sequence += uint16(len(packets))
	st.nextFrameID++
	st.lastRTP = f.rtpTimestamp
	sent := &sentFrame{packets: packets, lastSent: make([]time.Time, len(packets)), resent: make([]time.Time, len(packets))}
	st.frames[id] = sent
	now := time.Now()
	for i, p := range packets {
		if _, err := st.session.conn.Write(p); err != nil {
			return fmt.Errorf("cast: send RTP: %w", err)
		}
		sent.lastSent[i] = now
		st.packetCount++
		st.octetCount += uint32(len(p) - castBaseHeaderSize)
	}
	return nil
}

// sendReportLocked sends a Sender Report mapping now to the stream's RTP
// clock.
func (st *mirrorStream) sendReportLocked(now time.Time) error {
	report := senderReport{
		ssrc:         st.ssrc,
		ntp:          toNTP(now.UnixNano()),
		rtpTimestamp: st.rtpAt(now),
		packetCount:  st.packetCount,
		octetCount:   st.octetCount,
	}
	_, err := st.session.conn.Write(report.marshal())
	return err
}

// onFeedback applies Cast feedback: frees acknowledged frames and resends
// what the receiver is missing.
func (st *mirrorStream) onFeedback(fb castFeedback) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.nextFrameID == 0 {
		return
	}
	newest := st.nextFrameID - 1
	if checkpoint := expandFrameID(fb.checkpoint, newest); checkpoint > st.checkpoint {
		for id := range st.frames {
			if int64(id) <= checkpoint {
				delete(st.frames, id)
			}
		}
		st.checkpoint = checkpoint
	}
	for _, ack := range fb.acks {
		if id := expandFrameID(ack, newest); id >= 0 {
			delete(st.frames, uint32(id))
		}
	}
	now := time.Now()
	for _, n := range fb.nacks {
		id := expandFrameID(n.frameID, newest)
		frame, ok := st.frames[uint32(id)]
		if id < 0 || !ok {
			continue
		}
		for i, p := range frame.packets {
			if n.packetID != allPacketsLost && uint16(i) != n.packetID {
				continue
			}
			// The first NACK is answered at once; repeats of it (sent before
			// the retransmission arrived) are throttled.
			if !frame.resent[i].IsZero() && now.Sub(frame.resent[i]) < retransmitMinPeriod {
				continue
			}
			if _, err := st.session.conn.Write(p); err == nil {
				frame.lastSent[i], frame.resent[i] = now, now
			}
		}
	}
}

// kickstartLocked resends the last packet of the newest frame when the
// receiver has not acknowledged it, as Open Screen's sender does.
func (st *mirrorStream) kickstartLocked(now time.Time) {
	if st.nextFrameID == 0 || int64(st.nextFrameID)-1 <= st.checkpoint {
		return
	}
	frame, ok := st.frames[st.nextFrameID-1]
	if !ok {
		return
	}
	last := len(frame.packets) - 1
	if now.Sub(frame.lastSent[last]) < rtcpReportInterval {
		return
	}
	if _, err := st.session.conn.Write(frame.packets[last]); err == nil {
		frame.lastSent[last] = now
	}
}

func (s *MirrorSession) streams() []*mirrorStream {
	var out []*mirrorStream
	for _, st := range []*mirrorStream{s.audio, s.video} {
		if st != nil {
			out = append(out, st)
		}
	}
	return out
}

func (s *MirrorSession) readRTCP() {
	buf := make([]byte, 2048)
	for {
		n, err := s.conn.Read(buf)
		if err != nil {
			select {
			case <-s.ended:
			default:
				s.end(fmt.Errorf("cast: mirroring UDP: %w", err))
			}
			return
		}
		msgs, err := parseRTCP(buf[:n])
		if err != nil {
			continue // RTCP we cannot parse, or stray RTP
		}
		s.mu.Lock()
		s.lastRTCP = time.Now()
		s.mu.Unlock()
		for _, fb := range msgs.feedback {
			for _, st := range s.streams() {
				if st.ssrc == fb.senderSSRC {
					if len(fb.nacks) > 0 {
						s.logf("cast: receiver is missing %d packet(s) of the %s stream", len(fb.nacks), streamKind(st))
					}
					st.onFeedback(fb)
				}
			}
		}
		for _, ssrc := range msgs.pictureLoss {
			if s.video != nil && s.video.ssrc == ssrc {
				s.logf("cast: receiver lost the picture; waiting for the next key frame")
				s.video.mu.Lock()
				s.video.needKey = true
				s.video.mu.Unlock()
			}
		}
	}
}

func streamKind(st *mirrorStream) string {
	if st.video {
		return "video"
	}
	return "audio"
}

func (s *MirrorSession) reportLoop() {
	ticker := time.NewTicker(rtcpReportInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ended:
			return
		case now := <-ticker.C:
			for _, st := range s.streams() {
				st.mu.Lock()
				if st.started {
					_ = st.sendReportLocked(now)
					st.kickstartLocked(now)
				}
				st.mu.Unlock()
			}
			s.mu.Lock()
			silent := now.Sub(s.lastRTCP)
			s.mu.Unlock()
			if silent > mirrorInactivity {
				s.end(errors.New("cast: the receiver stopped responding"))
				return
			}
		}
	}
}

// handle ends the session when the receiver app goes away.
func (s *MirrorSession) handle(m *message) {
	switch {
	case m.namespace == namespaceReceiver && m.Type == typeReceiverStatus:
		if status, err := parseReceiverStatus(m); err == nil && status.session(s.app.SessionID) == nil {
			s.end(nil)
		}
	case m.namespace == namespaceConnection && m.Type == typeClose && m.source == s.app.TransportID:
		s.end(nil)
	}
}

func (s *MirrorSession) end(err error) {
	s.closeOnce.Do(func() {
		s.endErr = err
		close(s.ended)
		if s.conn != nil {
			_ = s.conn.Close()
		}
	})
}

// Done is closed when the session ends; Err then says why (nil when the app
// was closed on the device or by Close).
func (s *MirrorSession) Done() <-chan struct{} { return s.ended }

// Err is why the session ended.
func (s *MirrorSession) Err() error {
	<-s.ended
	return s.endErr
}

// Wait blocks until the session ends or ctx is done.
func (s *MirrorSession) Wait(ctx context.Context) error {
	select {
	case <-s.ended:
		return s.endErr
	case <-ctx.Done():
		return ctx.Err()
	case <-s.client.Done():
		return fmt.Errorf("cast: connection lost: %w", s.client.err)
	}
}

// Close stops the receiver app and the streams.
func (s *MirrorSession) Close(ctx context.Context) error {
	if s.unsubscribe != nil {
		defer s.unsubscribe()
	}
	var err error
	select {
	case <-s.ended:
	case <-s.client.Done():
	default:
		err = s.client.StopApp(ctx, s.app.SessionID)
	}
	s.end(nil)
	return err
}
