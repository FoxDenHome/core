package handoff

import (
	"encoding/json"
	"io"
	"net"
	"os"
	"runtime"
	"testing"
	"time"
)

// TestDecodeRejects checks that a state we can't use closes its connections,
// rather than leaving them open with nobody to serve them.
func TestDecodeRejects(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only on Linux")
	}

	for name, tc := range map[string]struct {
		version int
		netns   string
		missing bool
	}{
		"version":   {version: stateVersion + 1, netns: "net:[1]"},
		"namespace": {version: stateVersion, netns: "net:[2]"},
		"missing":   {version: stateVersion, netns: "net:[1]", missing: true},
	} {
		t.Run(name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = ln.Close()
			}()
			peer, err := net.Dial("tcp", ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = peer.Close()
			}()
			accepted, err := ln.Accept()
			if err != nil {
				t.Fatal(err)
			}

			listener, err := NewSocket(ln)
			if err != nil {
				t.Fatal(err)
			}
			client, err := NewSocket(accepted)
			if err != nil {
				t.Fatal(err)
			}
			_ = accepted.Close()

			data, err := json.Marshal(&State{
				Version:   tc.version,
				NetNS:     "net:[1]",
				Listeners: []*Listener{{Socket: listener, Conns: []*TCPConn{{Client: client}}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			files := map[uint64]*os.File{client.inode: client.file}
			if tc.missing {
				listener.Close()
			} else {
				files[listener.inode] = listener.file
			}

			if _, err := decode(data, tc.netns, files); err == nil {
				t.Fatal("the state was accepted")
			}
			_ = peer.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
				t.Errorf("read returned %v, want EOF", err)
			}
		})
	}
}
