// Package cast is a Google Cast (Chromecast) sender: discovery, the Cast v2
// control channel (CastMessage protobufs over TLS) and the receiver and media
// controllers needed to play a URL in the Default Media Receiver. It also
// holds an in-process test receiver. See docs/13-google-cast.md.
package cast

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Namespaces of the Cast v2 channel.
const (
	namespaceConnection = "urn:x-cast:com.google.cast.tp.connection"
	namespaceHeartbeat  = "urn:x-cast:com.google.cast.tp.heartbeat"
	namespaceReceiver   = "urn:x-cast:com.google.cast.receiver"
	namespaceMedia      = "urn:x-cast:com.google.cast.media"
)

// Platform endpoints: the sender's own ID and the receiver platform's.
const (
	defaultSenderID    = "sender-0"
	platformReceiverID = "receiver-0"
)

// DefaultMediaReceiverAppID is Google's styled media player, present on
// every Cast device.
const DefaultMediaReceiverAppID = "CC1AD845"

// maxMessageSize is the largest serialized CastMessage a receiver accepts
// (Chromium's cast_channel kMaxMessageSize).
const maxMessageSize = 65536

// CastMessage field numbers and protobuf wire types (cast_channel.proto).
const (
	fieldProtocolVersion = 1
	fieldSourceID        = 2
	fieldDestinationID   = 3
	fieldNamespace       = 4
	fieldPayloadType     = 5
	fieldPayloadUTF8     = 6
	fieldPayloadBinary   = 7

	wireVarint  = 0
	wireFixed64 = 1
	wireBytes   = 2
	wireFixed32 = 5

	protocolVersionCastV2 = 0
	payloadTypeString     = 0
	payloadTypeBinary     = 1
)

// castMessage is cast_channel.CastMessage.
type castMessage struct {
	sourceID      string
	destinationID string
	namespace     string
	// binary selects payloadBinary over payloadUTF8.
	binary        bool
	payloadUTF8   string
	payloadBinary []byte
}

// marshal encodes m as a protobuf. Every required field is written, even at
// its default value, as protoc does.
func (m *castMessage) marshal() []byte {
	b := make([]byte, 0, 32+len(m.sourceID)+len(m.destinationID)+len(m.namespace)+len(m.payloadUTF8)+len(m.payloadBinary))
	b = appendVarintField(b, fieldProtocolVersion, protocolVersionCastV2)
	b = appendBytesField(b, fieldSourceID, []byte(m.sourceID))
	b = appendBytesField(b, fieldDestinationID, []byte(m.destinationID))
	b = appendBytesField(b, fieldNamespace, []byte(m.namespace))
	if m.binary {
		b = appendVarintField(b, fieldPayloadType, payloadTypeBinary)
		b = appendBytesField(b, fieldPayloadBinary, m.payloadBinary)
	} else {
		b = appendVarintField(b, fieldPayloadType, payloadTypeString)
		b = appendBytesField(b, fieldPayloadUTF8, []byte(m.payloadUTF8))
	}
	return b
}

func appendVarintField(b []byte, field int, v uint64) []byte {
	b = binary.AppendUvarint(b, uint64(field)<<3|wireVarint)
	return binary.AppendUvarint(b, v)
}

func appendBytesField(b []byte, field int, v []byte) []byte {
	b = binary.AppendUvarint(b, uint64(field)<<3|wireBytes)
	b = binary.AppendUvarint(b, uint64(len(v)))
	return append(b, v...)
}

// unmarshalCastMessage decodes a CastMessage, skipping unknown fields (newer
// receivers add continued/remaining_length). The required fields must be
// present.
func unmarshalCastMessage(b []byte) (*castMessage, error) {
	m := &castMessage{}
	var seen uint
	for len(b) > 0 {
		key, n := binary.Uvarint(b)
		if n <= 0 {
			return nil, errors.New("cast: bad field key")
		}
		b = b[n:]
		field, wire := int(key>>3), int(key&7)
		if field < 64 {
			seen |= 1 << field
		}
		switch wire {
		case wireVarint:
			v, n := binary.Uvarint(b)
			if n <= 0 {
				return nil, fmt.Errorf("cast: bad varint in field %d", field)
			}
			b = b[n:]
			switch field {
			case fieldProtocolVersion:
				if v != protocolVersionCastV2 {
					return nil, fmt.Errorf("cast: unsupported protocol version %d", v)
				}
			case fieldPayloadType:
				m.binary = v == payloadTypeBinary
			}
		case wireBytes:
			l, n := binary.Uvarint(b)
			if n <= 0 || l > uint64(len(b)-n) {
				return nil, fmt.Errorf("cast: truncated field %d", field)
			}
			v := b[n : n+int(l)]
			b = b[n+int(l):]
			switch field {
			case fieldSourceID:
				m.sourceID = string(v)
			case fieldDestinationID:
				m.destinationID = string(v)
			case fieldNamespace:
				m.namespace = string(v)
			case fieldPayloadUTF8:
				m.payloadUTF8 = string(v)
			case fieldPayloadBinary:
				m.payloadBinary = append([]byte(nil), v...)
			}
		case wireFixed64:
			if len(b) < 8 {
				return nil, fmt.Errorf("cast: truncated field %d", field)
			}
			b = b[8:]
		case wireFixed32:
			if len(b) < 4 {
				return nil, fmt.Errorf("cast: truncated field %d", field)
			}
			b = b[4:]
		default:
			return nil, fmt.Errorf("cast: unsupported wire type %d in field %d", wire, field)
		}
	}
	const required = 1<<fieldProtocolVersion | 1<<fieldSourceID | 1<<fieldDestinationID | 1<<fieldNamespace | 1<<fieldPayloadType
	if seen&required != required {
		return nil, errors.New("cast: message lacks required fields")
	}
	return m, nil
}

// writeFrame writes m with its 4-byte big-endian length prefix.
func writeFrame(w io.Writer, m *castMessage) error {
	body := m.marshal()
	if len(body) > maxMessageSize {
		return fmt.Errorf("cast: message of %d bytes exceeds %d", len(body), maxMessageSize)
	}
	frame := make([]byte, 4, 4+len(body))
	binary.BigEndian.PutUint32(frame, uint32(len(body)))
	_, err := w.Write(append(frame, body...))
	return err
}

// readFrame reads one length-prefixed CastMessage.
func readFrame(r io.Reader) (*castMessage, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size > maxMessageSize {
		return nil, fmt.Errorf("cast: message of %d bytes exceeds %d", size, maxMessageSize)
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	return unmarshalCastMessage(body)
}
