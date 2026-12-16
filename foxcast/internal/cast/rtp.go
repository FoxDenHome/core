package cast

// Cast Streaming wire formats: Cast RTP packets, frame encryption, and the
// RTCP a sender sends (Sender Reports) and receives (Cast feedback, picture
// loss). See docs/13-google-cast.md; layouts follow Open Screen's
// cast/streaming/impl (rtp_packetizer.cc, frame_crypto.cc,
// sender_report_builder.cc, compound_rtcp_parser.cc).

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
)

// RTP and Cast header constants.
const (
	rtpFirstByte  = 0x80 // version 2, no padding, extension or CSRCs
	rtpMarkerBit  = 0x80 // last packet of a frame
	rtpHeaderSize = 12

	castKeyFrameBit     = 0x80
	castHasReferenceBit = 0x40
	castExtensionCount  = 0x3f
	// castBaseHeaderSize is the RTP header plus the Cast header with its
	// reference frame ID, which Open Screen always includes.
	castBaseHeaderSize = rtpHeaderSize + 7
	// castMinHeaderSize lacks the reference frame ID.
	castMinHeaderSize = rtpHeaderSize + 6
	// castAdaptiveLatencyExtension carries a new playout delay (uint16 ms).
	castAdaptiveLatencyExtension = 1
	castExtensionSizeBits        = 10
	castMaxHeaderSize            = castBaseHeaderSize + 4

	// maxRTPPacketSize fits a UDP datagram in an Ethernet frame over IPv6
	// (1500 - 40 - 8); IPv4 would allow 20 more bytes.
	maxRTPPacketSize = 1500 - 40 - 8
	maxRTPPayload    = maxRTPPacketSize - castMaxHeaderSize
	maxPacketID      = 0xfffe
)

// RTCP constants.
const (
	rtcpVersionByte  = 0x80
	rtcpSenderReport = 200
	rtcpReceiverRpt  = 201
	rtcpPSFB         = 206 // payload-specific feedback
	rtcpXR           = 207
	rtcpFormatPLI    = 1
	rtcpFormatCast   = 15
	// castFeedbackName and castAckName ("CAST", "CST2") identify Cast feedback
	// and its ACK extension.
	castFeedbackName = 0x43415354
	castAckName      = 0x43535432
	// allPacketsLost as a NACKed packet ID means the whole frame.
	allPacketsLost = 0xffff

	senderReportSize = 28

	// ntpEpochOffset is seconds from 1900 (NTP) to 1970 (Unix).
	ntpEpochOffset = 2208988800
)

// frameNonce is the AES-CTR initial counter block for a frame: the 32-bit
// big-endian frame ID in bytes 8–11, XORed with the IV mask.
func frameNonce(ivMask [16]byte, frameID uint32) [16]byte {
	var nonce [16]byte
	binary.BigEndian.PutUint32(nonce[8:12], frameID)
	for i := range nonce {
		nonce[i] ^= ivMask[i]
	}
	return nonce
}

// cryptFrame encrypts (or decrypts) a whole frame with AES-128-CTR.
func cryptFrame(block cipher.Block, ivMask [16]byte, frameID uint32, data []byte) []byte {
	nonce := frameNonce(ivMask, frameID)
	out := make([]byte, len(data))
	cipher.NewCTR(block, nonce[:]).XORKeyStream(out, data)
	return out
}

func newFrameCipher(key [16]byte) (cipher.Block, error) {
	return aes.NewCipher(key[:])
}

// rtpFrame is an encoded frame to packetize.
type rtpFrame struct {
	frameID      uint32
	referencedID uint32
	keyFrame     bool
	rtpTimestamp uint32
	// newPlayoutDelay, in ms, is announced on packet 0 when nonzero.
	newPlayoutDelay uint16
	// data is the encrypted payload.
	data []byte
}

// packetCount is the number of packets a payload of n bytes needs.
func packetCount(n int) int {
	if n == 0 {
		return 1
	}
	return (n + maxRTPPayload - 1) / maxRTPPayload
}

// packetize splits f into RTP packets, numbered from sequence.
func packetize(f *rtpFrame, payloadType uint8, ssrc uint32, sequence uint16) ([][]byte, error) {
	count := packetCount(len(f.data))
	if count-1 > maxPacketID {
		return nil, fmt.Errorf("cast: frame of %d bytes is too large", len(f.data))
	}
	packets := make([][]byte, count)
	for id := range count {
		start := id * maxRTPPayload
		end := min(start+maxRTPPayload, len(f.data))
		latency := id == 0 && f.newPlayoutDelay != 0
		p := make([]byte, 0, castMaxHeaderSize+end-start)
		marker := byte(0)
		if id == count-1 {
			marker = rtpMarkerBit
		}
		p = append(p, rtpFirstByte, marker|payloadType&0x7f)
		p = binary.BigEndian.AppendUint16(p, sequence+uint16(id))
		p = binary.BigEndian.AppendUint32(p, f.rtpTimestamp)
		p = binary.BigEndian.AppendUint32(p, ssrc)
		flags := byte(castHasReferenceBit)
		if f.keyFrame {
			flags |= castKeyFrameBit
		}
		if latency {
			flags |= 1
		}
		p = append(p, flags, byte(f.frameID))
		p = binary.BigEndian.AppendUint16(p, uint16(id))
		p = binary.BigEndian.AppendUint16(p, uint16(count-1))
		p = append(p, byte(f.referencedID))
		if latency {
			p = binary.BigEndian.AppendUint16(p, castAdaptiveLatencyExtension<<castExtensionSizeBits|2)
			p = binary.BigEndian.AppendUint16(p, f.newPlayoutDelay)
		}
		packets[id] = append(p, f.data[start:end]...)
	}
	return packets, nil
}

// rtpPacket is a parsed Cast RTP packet.
type rtpPacket struct {
	payloadType     uint8
	marker          bool
	sequence        uint16
	rtpTimestamp    uint32
	ssrc            uint32
	keyFrame        bool
	frameID         uint8
	packetID        uint16
	maxPacketID     uint16
	referencedID    uint8 // equals frameID when absent
	newPlayoutDelay uint16
	payload         []byte
}

func parseRTPPacket(p []byte) (*rtpPacket, error) {
	if len(p) < castMinHeaderSize {
		return nil, errors.New("cast: RTP packet too short")
	}
	if p[0] != rtpFirstByte {
		return nil, fmt.Errorf("cast: unsupported RTP first byte 0x%02x", p[0])
	}
	pkt := &rtpPacket{
		payloadType:  p[1] & 0x7f,
		marker:       p[1]&rtpMarkerBit != 0,
		sequence:     binary.BigEndian.Uint16(p[2:4]),
		rtpTimestamp: binary.BigEndian.Uint32(p[4:8]),
		ssrc:         binary.BigEndian.Uint32(p[8:12]),
		keyFrame:     p[12]&castKeyFrameBit != 0,
		frameID:      p[13],
		packetID:     binary.BigEndian.Uint16(p[14:16]),
		maxPacketID:  binary.BigEndian.Uint16(p[16:18]),
	}
	pkt.referencedID = pkt.frameID
	offset := castMinHeaderSize
	if p[12]&castHasReferenceBit != 0 {
		if len(p) < offset+1 {
			return nil, errors.New("cast: truncated reference frame ID")
		}
		pkt.referencedID = p[offset]
		offset++
	}
	for range int(p[12] & castExtensionCount) {
		if len(p) < offset+2 {
			return nil, errors.New("cast: truncated RTP extension")
		}
		word := binary.BigEndian.Uint16(p[offset : offset+2])
		typ, size := int(word>>castExtensionSizeBits), int(word&(1<<castExtensionSizeBits-1))
		offset += 2
		if len(p) < offset+size {
			return nil, errors.New("cast: truncated RTP extension")
		}
		if typ == castAdaptiveLatencyExtension && size >= 2 {
			pkt.newPlayoutDelay = binary.BigEndian.Uint16(p[offset : offset+2])
		}
		offset += size
	}
	if pkt.packetID > pkt.maxPacketID {
		return nil, errors.New("cast: packet ID beyond max packet ID")
	}
	pkt.payload = p[offset:]
	return pkt, nil
}

// toNTP converts a Unix time in nanoseconds to a 64-bit NTP timestamp.
func toNTP(unixNano int64) uint64 {
	sec := uint64(unixNano/1e9) + ntpEpochOffset
	frac := (uint64(unixNano%1e9) << 32) / 1e9
	return sec<<32 | frac
}

// senderReport is the RTCP Sender Report a sender sends per stream.
type senderReport struct {
	ssrc         uint32
	ntp          uint64
	rtpTimestamp uint32
	packetCount  uint32
	octetCount   uint32
}

func (r senderReport) marshal() []byte {
	b := make([]byte, 0, senderReportSize)
	b = append(b, rtcpVersionByte, rtcpSenderReport)
	b = binary.BigEndian.AppendUint16(b, senderReportSize/4-1)
	b = binary.BigEndian.AppendUint32(b, r.ssrc)
	b = binary.BigEndian.AppendUint64(b, r.ntp)
	b = binary.BigEndian.AppendUint32(b, r.rtpTimestamp)
	b = binary.BigEndian.AppendUint32(b, r.packetCount)
	return binary.BigEndian.AppendUint32(b, r.octetCount)
}

// packetNack is a packet (or a whole frame, packetID allPacketsLost) the
// receiver is missing. frameID is truncated to 8 bits.
type packetNack struct {
	frameID  uint8
	packetID uint16
}

// castFeedback is the receiver's Cast feedback message. Frame IDs are
// truncated to 8 bits; the sender expands them.
type castFeedback struct {
	receiverSSRC uint32
	senderSSRC   uint32
	checkpoint   uint8
	playoutDelay uint16
	nacks        []packetNack
	// acks lists frames after checkpoint+1 received out of order (CST2).
	acks []uint8
}

// rtcpMessages is what a sender acts on in a compound RTCP packet.
type rtcpMessages struct {
	feedback []castFeedback
	// pictureLoss holds the sender SSRCs whose receiver reported picture loss.
	pictureLoss []uint32
	// senderReports are parsed for the test receiver.
	senderReports []senderReport
}

// parseRTCP parses a compound RTCP packet, keeping the parts a Cast sender
// (or the test receiver) uses.
func parseRTCP(b []byte) (*rtcpMessages, error) {
	msgs := &rtcpMessages{}
	for len(b) > 0 {
		if len(b) < 4 || b[0]>>6 != 2 {
			return nil, errors.New("cast: malformed RTCP packet")
		}
		size := (int(binary.BigEndian.Uint16(b[2:4])) + 1) * 4
		if size > len(b) {
			return nil, errors.New("cast: truncated RTCP packet")
		}
		packet := b[:size]
		b = b[size:]
		format := packet[0] & 0x1f
		switch packet[1] {
		case rtcpSenderReport:
			if len(packet) < senderReportSize {
				return nil, errors.New("cast: short Sender Report")
			}
			msgs.senderReports = append(msgs.senderReports, senderReport{
				ssrc:         binary.BigEndian.Uint32(packet[4:8]),
				ntp:          binary.BigEndian.Uint64(packet[8:16]),
				rtpTimestamp: binary.BigEndian.Uint32(packet[16:20]),
				packetCount:  binary.BigEndian.Uint32(packet[20:24]),
				octetCount:   binary.BigEndian.Uint32(packet[24:28]),
			})
		case rtcpPSFB:
			if len(packet) < 12 {
				return nil, errors.New("cast: short feedback packet")
			}
			switch format {
			case rtcpFormatPLI:
				msgs.pictureLoss = append(msgs.pictureLoss, binary.BigEndian.Uint32(packet[8:12]))
			case rtcpFormatCast:
				fb, err := parseCastFeedback(packet)
				if err != nil {
					return nil, err
				}
				if fb != nil {
					msgs.feedback = append(msgs.feedback, *fb)
				}
			}
		}
	}
	return msgs, nil
}

func parseCastFeedback(packet []byte) (*castFeedback, error) {
	if len(packet) < 20 {
		return nil, errors.New("cast: short Cast feedback")
	}
	if binary.BigEndian.Uint32(packet[12:16]) != castFeedbackName {
		return nil, nil // another application's feedback
	}
	fb := &castFeedback{
		receiverSSRC: binary.BigEndian.Uint32(packet[4:8]),
		senderSSRC:   binary.BigEndian.Uint32(packet[8:12]),
		checkpoint:   packet[16],
		playoutDelay: binary.BigEndian.Uint16(packet[18:20]),
	}
	nacks := int(packet[17])
	rest := packet[20:]
	if len(rest) < nacks*4 {
		return nil, errors.New("cast: truncated Cast feedback NACKs")
	}
	for i := range nacks {
		f := rest[i*4 : i*4+4]
		frameID, packetID, bitmap := f[0], binary.BigEndian.Uint16(f[1:3]), f[3]
		fb.nacks = append(fb.nacks, packetNack{frameID, packetID})
		if packetID == allPacketsLost {
			continue
		}
		for bit := range 8 {
			if bitmap&(1<<bit) != 0 {
				fb.nacks = append(fb.nacks, packetNack{frameID, packetID + 1 + uint16(bit)})
			}
		}
	}
	rest = rest[nacks*4:]
	if len(rest) >= 6 && binary.BigEndian.Uint32(rest[0:4]) == castAckName {
		octets := int(rest[5])
		vector := rest[6:]
		if len(vector) < octets {
			return nil, errors.New("cast: truncated CST2 ACK vector")
		}
		for i, octet := range vector[:octets] {
			for bit := range 8 {
				if octet&(1<<bit) != 0 {
					fb.acks = append(fb.acks, fb.checkpoint+2+uint8(i*8+bit))
				}
			}
		}
	}
	return fb, nil
}

// marshal builds the feedback packet (for the test receiver), without CST2.
func (fb castFeedback) marshal() []byte {
	b := make([]byte, 0, 20+4*len(fb.nacks))
	b = append(b, rtcpVersionByte|rtcpFormatCast, rtcpPSFB, 0, 0)
	b = binary.BigEndian.AppendUint32(b, fb.receiverSSRC)
	b = binary.BigEndian.AppendUint32(b, fb.senderSSRC)
	b = binary.BigEndian.AppendUint32(b, castFeedbackName)
	b = append(b, fb.checkpoint, byte(len(fb.nacks)))
	b = binary.BigEndian.AppendUint16(b, fb.playoutDelay)
	for _, n := range fb.nacks {
		b = append(b, n.frameID)
		b = binary.BigEndian.AppendUint16(b, n.packetID)
		b = append(b, 0)
	}
	binary.BigEndian.PutUint16(b[2:4], uint16(len(b)/4-1))
	return b
}

// expandFrameID returns the full frame ID whose low 8 bits are id, at or
// before newest (the latest frame sent). It is -1 for a receiver's initial
// checkpoint (0xff) before frame 255.
func expandFrameID(id uint8, newest uint32) int64 {
	return int64(newest) - int64(uint8(newest)-id)
}
