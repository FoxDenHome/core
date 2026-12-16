package cast

import (
	"bytes"
	"encoding/hex"
	"reflect"
	"testing"
)

// Vectors encoded by protoc 34.1 (protoc --encode=cast_channel.CastMessage)
// from Chromium's cast_channel.proto.
var castMessageVectors = []struct {
	name string
	msg  castMessage
	hex  string
}{
	{
		name: "connect",
		msg: castMessage{
			sourceID:      "sender-0",
			destinationID: "receiver-0",
			namespace:     namespaceConnection,
			payloadUTF8:   `{"type":"CONNECT"}`,
		},
		hex: "0800120873656e6465722d301a0a72656365697665722d30222875726e3a782d636173743a636f6d2e676f6f676c652e636173742e74702e636f6e6e656374696f6e280032127b2274797065223a22434f4e4e454354227d",
	},
	{
		name: "binary",
		msg: castMessage{
			sourceID:      "a",
			destinationID: "b",
			namespace:     "c",
			binary:        true,
			payloadBinary: []byte{1, 2, 0xff},
		},
		hex: "08001201611a016222016328013a030102ff",
	},
}

func TestCastMessageVectors(t *testing.T) {
	for _, tt := range castMessageVectors {
		t.Run(tt.name, func(t *testing.T) {
			want, err := hex.DecodeString(tt.hex)
			if err != nil {
				t.Fatal(err)
			}
			if got := tt.msg.marshal(); !bytes.Equal(got, want) {
				t.Fatalf("marshal = %x\nwant      %x", got, want)
			}
			got, err := unmarshalCastMessage(want)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(*got, tt.msg) {
				t.Fatalf("unmarshal = %+v, want %+v", *got, tt.msg)
			}
		})
	}
}

func TestUnmarshalSkipsUnknownFields(t *testing.T) {
	b := castMessageVectors[0].msg.marshal()
	b = appendVarintField(b, 8, 1)               // continued
	b = appendVarintField(b, 9, 300)             // remaining_length
	b = append(b, 10<<3|wireFixed32, 1, 2, 3, 4) // a fixed32
	b = append(b, 11<<3|wireFixed64, 1, 2, 3, 4, 5, 6, 7, 8)
	got, err := unmarshalCastMessage(b)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*got, castMessageVectors[0].msg) {
		t.Fatalf("unmarshal = %+v", *got)
	}
}

func TestUnmarshalRejectsTruncated(t *testing.T) {
	b, _ := hex.DecodeString(castMessageVectors[0].hex)
	for _, n := range []int{1, 3, 12, len(b) - 1} {
		if _, err := unmarshalCastMessage(b[:n]); err == nil {
			t.Fatalf("truncated to %d bytes: no error", n)
		}
	}
}

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	msg := castMessageVectors[0].msg
	if err := writeFrame(&buf, &msg); err != nil {
		t.Fatal(err)
	}
	if got := buf.Bytes()[:4]; !bytes.Equal(got, []byte{0, 0, 0, byte(len(msg.marshal()))}) {
		t.Fatalf("length prefix = %x", got)
	}
	got, err := readFrame(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*got, msg) {
		t.Fatalf("readFrame = %+v", *got)
	}
}

func TestFrameRejectsOversize(t *testing.T) {
	big := castMessage{payloadUTF8: string(make([]byte, maxMessageSize))}
	if err := writeFrame(&bytes.Buffer{}, &big); err == nil {
		t.Fatal("writeFrame accepted an oversize message")
	}
	if _, err := readFrame(bytes.NewReader([]byte{0, 1, 0, 1})); err == nil {
		t.Fatal("readFrame accepted an oversize length")
	}
}
