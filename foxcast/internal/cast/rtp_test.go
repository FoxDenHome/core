package cast

import (
	"bytes"
	"encoding/hex"
	"reflect"
	"testing"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestCryptFrameNISTVector encrypts NIST SP 800-38A F.5.1 (CTR-AES128) with
// an IV mask chosen so that frame 0x01020304's nonce is the vector's initial
// counter block f0f1…ff: frame_crypto.cc puts the big-endian frame ID in
// nonce bytes 8–11 before XORing in the mask.
func TestCryptFrameNISTVector(t *testing.T) {
	var key, mask [16]byte
	copy(key[:], mustHex(t, "2b7e151628aed2a6abf7158809cf4f3c"))
	copy(mask[:], mustHex(t, "f0f1f2f3f4f5f6f7f9fbf9fffcfdfeff"))
	if got := frameNonce(mask, 0x01020304); hex.EncodeToString(got[:]) != "f0f1f2f3f4f5f6f7f8f9fafbfcfdfeff" {
		t.Fatalf("nonce = %x", got)
	}
	block, err := newFrameCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	plain := mustHex(t, "6bc1bee22e409f96e93d7e117393172aae2d8a571e03ac9c9eb76fac45af8e51")
	want := mustHex(t, "874d6191b620e3261bef6864990db6ce9806f66b7970fdff8617187bb9fffdff")
	got := cryptFrame(block, mask, 0x01020304, plain)
	if !bytes.Equal(got, want) {
		t.Fatalf("ciphertext = %x\nwant         %x", got, want)
	}
	if back := cryptFrame(block, mask, 0x01020304, got); !bytes.Equal(back, plain) {
		t.Fatalf("decrypt = %x", back)
	}
}

func TestPacketizeHeader(t *testing.T) {
	f := &rtpFrame{frameID: 0x105, referencedID: 0x104, rtpTimestamp: 0x11223344, newPlayoutDelay: 400, data: []byte{0xaa, 0xbb}}
	packets, err := packetize(f, 96, 0x01020304, 0xfffe)
	if err != nil {
		t.Fatal(err)
	}
	// rtp_packetizer.cc GeneratePacket: RTP header, then flags (reference
	// ID present, one extension), FID, PID, max PID, reference FID, the
	// adaptive latency extension (type 1, 2 bytes), payload.
	want := mustHex(t, "80e0fffe112233440102030441050000000004040201"+"90"+"aabb")
	if len(packets) != 1 || !bytes.Equal(packets[0], want) {
		t.Fatalf("packet = %x\nwant     %x", packets, want)
	}
	pkt, err := parseRTPPacket(packets[0])
	if err != nil {
		t.Fatal(err)
	}
	if pkt.frameID != 0x05 || pkt.referencedID != 0x04 || pkt.newPlayoutDelay != 400 || !pkt.marker || pkt.keyFrame || !bytes.Equal(pkt.payload, f.data) {
		t.Fatalf("parsed = %+v", pkt)
	}
}

func TestPacketizeSplitsFrames(t *testing.T) {
	data := make([]byte, 2*maxRTPPayload+5)
	for i := range data {
		data[i] = byte(i)
	}
	f := &rtpFrame{frameID: 7, referencedID: 7, keyFrame: true, data: data}
	packets, err := packetize(f, 96, 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(packets) != 3 {
		t.Fatalf("%d packets", len(packets))
	}
	var joined []byte
	for i, p := range packets {
		if len(p) > maxRTPPacketSize {
			t.Fatalf("packet %d is %d bytes", i, len(p))
		}
		pkt, err := parseRTPPacket(p)
		if err != nil {
			t.Fatal(err)
		}
		if int(pkt.packetID) != i || pkt.maxPacketID != 2 || pkt.sequence != uint16(100+i) || !pkt.keyFrame || pkt.marker != (i == 2) {
			t.Fatalf("packet %d = %+v", i, pkt)
		}
		joined = append(joined, pkt.payload...)
	}
	if !bytes.Equal(joined, data) {
		t.Fatal("payloads do not reassemble the frame")
	}
	if empty, _ := packetize(&rtpFrame{}, 96, 1, 0); len(empty) != 1 {
		t.Fatalf("empty frame: %d packets", len(empty))
	}
}

// TestSenderReportVector matches sender_report_unittest.cc's report (without
// its report block).
func TestSenderReportVector(t *testing.T) {
	r := senderReport{ssrc: 1, ntp: 0xe0732e5480000000, rtpTimestamp: 0x00149970, packetCount: 0x1ff, octetCount: 0x7110d}
	want := mustHex(t, "80c80006"+"00000001"+"e0732e5480000000"+"00149970"+"000001ff"+"0007110d")
	if got := r.marshal(); !bytes.Equal(got, want) {
		t.Fatalf("report = %x\nwant     %x", got, want)
	}
	msgs, err := parseRTCP(want)
	if err != nil || len(msgs.senderReports) != 1 || msgs.senderReports[0] != r {
		t.Fatalf("parse = %+v, %v", msgs, err)
	}
}

func TestToNTP(t *testing.T) {
	// 2019-04-30T22:20:04.5Z per the Open Screen vector's comment's NTP value.
	if got := toNTP((0xe0732e54-ntpEpochOffset)*1e9 + 5e8); got != 0xe0732e5480000000 {
		t.Fatalf("toNTP = %x", got)
	}
}

// Feedback vectors from compound_rtcp_parser_unittest.cc.
func TestParseCastFeedbackVectors(t *testing.T) {
	nacks := mustHex(t, "8fce000b"+"00000002"+"00000001"+"43415354"+"0a070228"+
		"0b000300"+"0b00078d"+"0dffff00"+"0b000b00"+"0cffff00"+"0d000100"+"0e000042")
	msgs, err := parseRTCP(nacks)
	if err != nil || len(msgs.feedback) != 1 {
		t.Fatalf("parse = %+v, %v", msgs, err)
	}
	fb := msgs.feedback[0]
	if fb.receiverSSRC != 2 || fb.senderSSRC != 1 || fb.checkpoint != 10 || fb.playoutDelay != 552 {
		t.Fatalf("feedback = %+v", fb)
	}
	want := []packetNack{
		{11, 3},
		{11, 7}, {11, 8}, {11, 10}, {11, 11}, {11, 15},
		{13, allPacketsLost},
		{11, 11},
		{12, allPacketsLost},
		{13, 1},
		{14, 0}, {14, 2}, {14, 7},
	}
	if !reflect.DeepEqual(fb.nacks, want) {
		t.Fatalf("nacks = %v\nwant    %v", fb.nacks, want)
	}

	acks := mustHex(t, "8fce0008"+"00000002"+"00000001"+"43415354"+"0a000126"+
		"43535432"+"990a"+"ffff"+"00010000"+"00000080")
	msgs, err = parseRTCP(acks)
	if err != nil || len(msgs.feedback) != 1 {
		t.Fatalf("parse = %+v, %v", msgs, err)
	}
	var wantAcks []uint8
	for id := uint8(12); id <= 27; id++ {
		wantAcks = append(wantAcks, id)
	}
	wantAcks = append(wantAcks, 36, 91)
	if got := msgs.feedback[0].acks; !reflect.DeepEqual(got, wantAcks) {
		t.Fatalf("acks = %v\nwant   %v", got, wantAcks)
	}

	pli := mustHex(t, "81ce0002"+"00000002"+"00000001")
	msgs, err = parseRTCP(pli)
	if err != nil || !reflect.DeepEqual(msgs.pictureLoss, []uint32{1}) {
		t.Fatalf("PLI = %+v, %v", msgs, err)
	}
}

func TestCastFeedbackRoundTrip(t *testing.T) {
	fb := castFeedback{receiverSSRC: 9, senderSSRC: 8, checkpoint: 200, playoutDelay: 400, nacks: []packetNack{{201, 3}, {202, allPacketsLost}}}
	msgs, err := parseRTCP(fb.marshal())
	if err != nil || len(msgs.feedback) != 1 || !reflect.DeepEqual(msgs.feedback[0], fb) {
		t.Fatalf("round trip = %+v, %v", msgs, err)
	}
}

func TestExpandFrameID(t *testing.T) {
	tests := []struct {
		id     uint8
		newest uint32
		want   int64
	}{
		{0xff, 5, -1},
		{10, 42, 10},
		{0x0a, 0x22a, 0x20a},
		{0xff, 0x101, 0xff},
		{0x01, 0x101, 0x101},
	}
	for _, tt := range tests {
		if got := expandFrameID(tt.id, tt.newest); got != tt.want {
			t.Errorf("expandFrameID(%#x, %#x) = %#x, want %#x", tt.id, tt.newest, got, tt.want)
		}
	}
}
