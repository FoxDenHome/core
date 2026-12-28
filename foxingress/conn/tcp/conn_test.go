package tcp

import (
	"io"
	"testing"
	"time"

	"github.com/FoxDenHome/core/foxingress/internal/handoff"
)

// TestJoinConnectionsHalfClose has the client half-close after its request,
// which must still let the backend's response through.
func TestJoinConnectionsHalfClose(t *testing.T) {
	client, proxyClient := tcpPair(t)
	proxyBackend, backend := tcpPair(t)

	joined := make(chan struct{})
	go func() {
		joinConnections(proxyClient, proxyBackend, &handoff.Half{}, &handoff.Half{})
		close(joined)
	}()

	go func() {
		request, err := io.ReadAll(backend)
		if err != nil {
			t.Errorf("backend read: %v", err)
		}
		// Give a broken join time to tear the connection down
		time.Sleep(50 * time.Millisecond)
		_, _ = backend.Write(append([]byte("response to "), request...))
		_ = backend.Close()
	}()

	if _, err := client.Write([]byte("request")); err != nil {
		t.Fatalf("client write: %v", err)
	}
	if err := client.CloseWrite(); err != nil {
		t.Fatalf("client half-close: %v", err)
	}

	response, err := io.ReadAll(client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(response) != "response to request" {
		t.Errorf("client received %q, want %q", response, "response to request")
	}

	select {
	case <-joined:
	case <-time.After(5 * time.Second):
		t.Error("joinConnections did not return after both sides closed")
	}
}
