package cast

import (
	"crypto/cipher"
	"encoding/hex"
	"encoding/json"
	"net"
	"sync"
)

// mirrorFramesKept bounds the frames the test receiver keeps for
// MirrorFrames; MirrorStats counts them all.
const mirrorFramesKept = 4096

// MirrorFrame is a frame the test receiver reassembled and decrypted.
type MirrorFrame struct {
	Video        bool
	FrameID      uint32
	ReferencedID uint8
	KeyFrame     bool
	RTPTimestamp uint32
	Data         []byte
}

// receiverMirror is the test receiver's Cast Streaming session.
type receiverMirror struct {
	r       *Receiver
	conn    *net.UDPConn
	mu      sync.Mutex
	streams map[uint32]*receiverStream // by sender SSRC
	frames  []MirrorFrame
	stats   MirrorStats
	// dropOnce drops the first transmission of these (frame, packet) pairs.
	dropOnce map[[2]int]bool
}

type receiverStream struct {
	video        bool
	senderSSRC   uint32
	receiverSSRC uint32
	block        cipher.Block
	ivMask       [16]byte
	haveReport   bool
	// checkpoint is the last frame received with all before it; -1 first.
	checkpoint int64
	assembling map[int64]*receiverFrame
	complete   map[int64]bool
}

// MirrorStats counts what the test receiver's mirroring sessions received.
type MirrorStats struct {
	VideoFrames, KeyFrames, AudioFrames int
	// Retransmitted counts packets received again after being NACKed.
	Retransmitted int
}

type receiverFrame struct {
	packets      [][]byte
	keyFrame     bool
	referencedID uint8
	rtpTimestamp uint32
	received     int
}

// offerStreamJSON is a supportedStreams entry of an OFFER.
type offerStreamJSON struct {
	Index          int    `json:"index"`
	Type           string `json:"type"`
	CodecName      string `json:"codecName"`
	RTPPayloadType int    `json:"rtpPayloadType"`
	SSRC           uint32 `json:"ssrc"`
	AESKey         string `json:"aesKey"`
	AESIVMask      string `json:"aesIvMask"`
	TimeBase       string `json:"timeBase"`
}

// MirrorFrames lists the frames received in mirroring sessions.
func (r *Receiver) MirrorFrames() []MirrorFrame {
	r.mu.Lock()
	m := r.mirror
	r.mu.Unlock()
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]MirrorFrame(nil), m.frames...)
}

// MirrorStats counts the frames of the latest mirroring session.
func (r *Receiver) MirrorStats() MirrorStats {
	r.mu.Lock()
	m := r.mirror
	r.mu.Unlock()
	if m == nil {
		return MirrorStats{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stats
}

// handleOffer answers a mirroring OFFER and starts receiving.
func (r *Receiver) handleOffer(payload []byte, host string, reply func(string, map[string]any) error) error {
	var offer struct {
		SeqNum int64 `json:"seqNum"`
		Offer  struct {
			SupportedStreams []offerStreamJSON `json:"supportedStreams"`
		} `json:"offer"`
	}
	if err := json.Unmarshal(payload, &offer); err != nil {
		return reply(namespaceWebRTC, map[string]any{"type": typeAnswer, "result": "error", "error": map[string]any{"code": 1, "description": err.Error()}})
	}
	answerError := func(description string) error {
		return reply(namespaceWebRTC, map[string]any{"type": typeAnswer, "seqNum": offer.SeqNum, "result": "error",
			"error": map[string]any{"code": 2, "description": description}})
	}
	m := &receiverMirror{r: r, streams: make(map[uint32]*receiverStream), dropOnce: make(map[[2]int]bool)}
	var indexes []int
	var ssrcs []uint32
	haveAudio, haveVideo := false, false
	for _, s := range offer.Offer.SupportedStreams {
		video := s.Type == "video_source"
		switch {
		case video && (haveVideo || s.CodecName != "h264" || s.RTPPayloadType != videoPayloadType || s.TimeBase != "1/90000"):
			continue
		case !video && (haveAudio || s.CodecName != "opus" || s.RTPPayloadType != audioPayloadType || s.TimeBase != "1/48000"):
			continue
		}
		key, err1 := hex.DecodeString(s.AESKey)
		mask, err2 := hex.DecodeString(s.AESIVMask)
		if err1 != nil || err2 != nil || len(key) != 16 || len(mask) != 16 {
			return answerError("offer stream must have both a valid aesKey and aesIvMask")
		}
		var k [16]byte
		copy(k[:], key)
		block, err := newFrameCipher(k)
		if err != nil {
			return answerError(err.Error())
		}
		st := &receiverStream{video: video, senderSSRC: s.SSRC, receiverSSRC: s.SSRC + 1, block: block,
			checkpoint: -1, assembling: make(map[int64]*receiverFrame), complete: make(map[int64]bool)}
		copy(st.ivMask[:], mask)
		m.streams[s.SSRC] = st
		indexes = append(indexes, s.Index)
		ssrcs = append(ssrcs, st.receiverSSRC)
		haveVideo = haveVideo || video
		haveAudio = haveAudio || !video
	}
	if len(indexes) == 0 {
		return answerError("no supported streams")
	}
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP(host)})
	if err != nil {
		return answerError(err.Error())
	}
	m.conn = conn
	r.mu.Lock()
	if r.mirror != nil {
		_ = r.mirror.conn.Close()
	}
	for _, d := range r.cfg.MirrorDropOnce {
		m.dropOnce[d] = true
	}
	r.mirror = m
	r.commands = append(r.commands, typeOffer)
	r.mu.Unlock()
	go m.serve()
	answer := map[string]any{
		"udpPort":     conn.LocalAddr().(*net.UDPAddr).Port,
		"sendIndexes": indexes,
		"ssrcs":       ssrcs,
		"constraints": map[string]any{"video": map[string]any{"maxDimensions": map[string]any{"width": 1920, "height": 1080, "frameRate": "30"}}},
	}
	return reply(namespaceWebRTC, map[string]any{"type": typeAnswer, "seqNum": offer.SeqNum, "result": "ok", "answer": answer})
}

func (m *receiverMirror) serve() {
	buf := make([]byte, 2048)
	for {
		n, from, err := m.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		packet := append([]byte(nil), buf[:n]...)
		if n >= 2 && packet[1] >= rtcpSenderReport && packet[1] <= rtcpXR {
			m.handleRTCP(packet)
			continue
		}
		if feedback := m.handleRTP(packet); feedback != nil {
			_, _ = m.conn.WriteToUDP(feedback, from)
		}
	}
}

func (m *receiverMirror) handleRTCP(packet []byte) {
	msgs, err := parseRTCP(packet)
	if err != nil {
		m.r.logf("mirror: bad RTCP: %v", err)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, sr := range msgs.senderReports {
		if st, ok := m.streams[sr.ssrc]; ok {
			st.haveReport = true
		}
	}
}

// handleRTP collects a packet and returns Cast feedback to send, if any.
func (m *receiverMirror) handleRTP(packet []byte) []byte {
	pkt, err := parseRTPPacket(packet)
	if err != nil {
		m.r.logf("mirror: bad RTP: %v", err)
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.streams[pkt.ssrc]
	if !ok {
		return nil
	}
	if pkt.packetID == 0 && !st.haveReport {
		return nil // receiver_impl.cc: no packet 0 before a Sender Report
	}
	// Frames in flight are at most 127 ahead of the checkpoint; anything
	// else is a late copy of a frame already received.
	ahead := uint8(pkt.frameID - uint8(st.checkpoint+1))
	if ahead >= 128 {
		return m.feedbackLocked(st, -1)
	}
	id := st.checkpoint + 1 + int64(ahead)
	if st.complete[id] {
		return m.feedbackLocked(st, id)
	}
	drop := [2]int{int(id), int(pkt.packetID)}
	if st.video && m.dropOnce[drop] {
		delete(m.dropOnce, drop)
		m.dropOnce[[2]int{-1 - drop[0], drop[1]}] = true // remember it was NACKed
		return nil
	}
	f := st.assembling[id]
	if f == nil {
		f = &receiverFrame{packets: make([][]byte, int(pkt.maxPacketID)+1)}
		st.assembling[id] = f
	}
	if int(pkt.packetID) >= len(f.packets) {
		return nil
	}
	if f.packets[pkt.packetID] != nil {
		return m.feedbackLocked(st, id)
	}
	if st.video && m.dropOnce[[2]int{-1 - int(id), int(pkt.packetID)}] {
		m.stats.Retransmitted++
	}
	f.packets[pkt.packetID] = append([]byte(nil), pkt.payload...)
	f.received++
	f.keyFrame, f.referencedID, f.rtpTimestamp = pkt.keyFrame, pkt.referencedID, pkt.rtpTimestamp
	if f.received == len(f.packets) {
		var data []byte
		for _, p := range f.packets {
			data = append(data, p...)
		}
		if len(m.frames) < mirrorFramesKept {
			m.frames = append(m.frames, MirrorFrame{
				Video: st.video, FrameID: uint32(id), ReferencedID: f.referencedID, KeyFrame: f.keyFrame,
				RTPTimestamp: f.rtpTimestamp, Data: cryptFrame(st.block, st.ivMask, uint32(id), data),
			})
		}
		if st.video && m.r.cfg.MirrorVideoDump != nil {
			if _, err := m.r.cfg.MirrorVideoDump.Write(cryptFrame(st.block, st.ivMask, uint32(id), data)); err != nil {
				m.r.logf("mirror: video dump: %v", err)
			}
		}
		switch {
		case !st.video:
			m.stats.AudioFrames++
		case f.keyFrame:
			m.stats.KeyFrames++
			fallthrough
		default:
			m.stats.VideoFrames++
		}
		delete(st.assembling, id)
		st.complete[id] = true
		for st.complete[st.checkpoint+1] {
			delete(st.complete, st.checkpoint)
			st.checkpoint++
		}
	}
	return m.feedbackLocked(st, id)
}

// feedbackLocked is Cast feedback for st after a packet of frame current:
// the checkpoint, and NACKs for the gaps of every frame still assembling once
// a later packet (or frame) has arrived. Like a real receiver, it is sent
// again for duplicates, so a sender's kickstart draws NACKs.
func (m *receiverMirror) feedbackLocked(st *receiverStream, current int64) []byte {
	var nacks []packetNack
	for id, af := range st.assembling {
		last := -1
		for i, p := range af.packets {
			if p != nil {
				last = i
			}
		}
		newer := id != current
		for i, p := range af.packets {
			if p == nil && (i < last || newer) {
				nacks = append(nacks, packetNack{frameID: uint8(id), packetID: uint16(i)})
			}
		}
	}
	fb := castFeedback{receiverSSRC: st.receiverSSRC, senderSSRC: st.senderSSRC, checkpoint: uint8(st.checkpoint), playoutDelay: uint16(DefaultMirrorDelay.Milliseconds()), nacks: nacks}
	return fb.marshal()
}

func (m *receiverMirror) close() {
	if m != nil {
		_ = m.conn.Close()
	}
}
