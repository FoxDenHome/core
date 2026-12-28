// Package handoff carries listeners and open connections across a restart.
//
// On shutdown the process describes everything it has open in a State and leaves
// that, along with the sockets, in systemd's file descriptor store
// (FileDescriptorStoreMax=). systemd holds on to them while the unit restarts
// and passes them to the next process. As the sockets are never closed, peers
// only see a short pause, and new connections wait in the listeners' backlog.
package handoff

import (
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"

	"github.com/FoxDenHome/core/foxingress/config"
)

// stateVersion has to change whenever an older or newer foxIngress would
// misread the state. A state of another version is discarded, which closes its
// connections, as a restart without a handoff would.
const stateVersion = 1

// State is everything a process hands to its successor.
type State struct {
	Version int
	// NetNS is the network namespace the sockets belong to. Sockets stay in
	// theirs, so once the unit got a new one they are of no use.
	NetNS     string
	Listeners []*Listener
}

// Listener is a listening socket with the connections accepted from it.
type Listener struct {
	Proto config.BackendProtocol
	// Addr is the address from the config, not the one it resolved to
	Addr   string
	Socket Socket
	Conns  []*TCPConn `json:",omitempty"`
	Flows  []*UDPFlow `json:",omitempty"`
}

// TCPConn is a client's TCP connection. Without a backend it was still being
// negotiated, and starts over with the bytes the client already sent.
type TCPConn struct {
	Client  Socket
	Header  []byte `json:",omitempty"`
	Backend *Backend
	// Up is client to backend, Down is backend to client
	Up   Half
	Down Half
}

// Half is one direction of a TCP connection.
type Half struct {
	// Done is set once the sender's FIN was passed on
	Done bool `json:",omitempty"`
	// Pending was read from the sender, but not written to the receiver yet
	Pending []byte `json:",omitempty"`
}

// UDPFlow is what one client address sends to a UDP listener. Without a
// backend its hostname isn't known yet.
type UDPFlow struct {
	Client  netip.AddrPort
	Backend *Backend
	// Answered is set once the backend sent anything
	Answered bool `json:",omitempty"`
	// Packets were received from the client, but not sent to the backend yet
	Packets [][]byte `json:",omitempty"`
}

// Backend is an open connection to a backend. Info is as it was when the
// connection was made: the config may have changed since.
type Backend struct {
	Socket Socket
	Info   config.BackendInfo
}

// Socket is a file descriptor in a State. In JSON it is the socket's inode
// number, which stays the same when the descriptor is passed on.
type Socket struct {
	inode uint64
	file  *os.File
}

type filer interface {
	File() (*os.File, error)
}

// NewSocket duplicates the descriptor of c, which can then be closed without
// closing the connection.
func NewSocket(c any) (Socket, error) {
	f, ok := c.(filer)
	if !ok {
		return Socket{}, fmt.Errorf("%T has no file descriptor", c)
	}
	file, err := f.File()
	if err != nil {
		return Socket{}, err
	}
	inode, _, err := statFile(file)
	if err != nil {
		_ = file.Close()
		return Socket{}, err
	}
	return Socket{inode: inode, file: file}, nil
}

func (s Socket) MarshalJSON() ([]byte, error) {
	return json.Marshal(s.inode)
}

func (s *Socket) UnmarshalJSON(data []byte) error {
	return json.Unmarshal(data, &s.inode)
}

// Conn takes the socket out of the state as a connection.
func (s *Socket) Conn() (net.Conn, error) {
	defer s.Close()
	return net.FileConn(s.file)
}

// Listener takes the socket out of the state as a TCP listener.
func (s *Socket) Listener() (net.Listener, error) {
	defer s.Close()
	return net.FileListener(s.file)
}

// PacketConn takes the socket out of the state as an unconnected UDP socket.
func (s *Socket) PacketConn() (net.PacketConn, error) {
	defer s.Close()
	return net.FilePacketConn(s.file)
}

// Close drops the state's descriptor, which closes the connection unless it was
// taken out before.
func (s *Socket) Close() {
	if s.file != nil {
		_ = s.file.Close()
		s.file = nil
	}
}

func (l *Listener) sockets() []*Socket {
	sockets := []*Socket{&l.Socket}
	for _, c := range l.Conns {
		sockets = append(sockets, &c.Client)
		if c.Backend != nil {
			sockets = append(sockets, &c.Backend.Socket)
		}
	}
	for _, f := range l.Flows {
		if f.Backend != nil {
			sockets = append(sockets, &f.Backend.Socket)
		}
	}
	return sockets
}

// Close closes every socket that wasn't taken out of the state.
func (l *Listener) Close() {
	if l == nil {
		return
	}
	for _, s := range l.sockets() {
		s.Close()
	}
}

// Close closes every socket that wasn't taken out of the state.
func (s *State) Close() {
	if s == nil {
		return
	}
	for _, l := range s.Listeners {
		l.Close()
	}
}

// Take returns the listener for proto, or nil, and removes it from the state.
func (s *State) Take(proto config.BackendProtocol) *Listener {
	if s == nil {
		return nil
	}
	for i, l := range s.Listeners {
		if l.Proto == proto {
			s.Listeners = append(s.Listeners[:i:i], s.Listeners[i+1:]...)
			return l
		}
	}
	return nil
}

// decode reads a state and gives its sockets their descriptors. files that the
// state doesn't mention are closed.
func decode(data []byte, netns string, files map[uint64]*os.File) (*State, error) {
	defer func() {
		for _, f := range files {
			_ = f.Close()
		}
	}()

	var header struct{ Version int }
	if err := json.Unmarshal(data, &header); err != nil {
		return nil, err
	}
	if header.Version != stateVersion {
		return nil, fmt.Errorf("state has version %d, not %d", header.Version, stateVersion)
	}
	s := &State{}
	if err := json.Unmarshal(data, s); err != nil {
		return nil, err
	}
	if s.NetNS != netns {
		return nil, fmt.Errorf("sockets are from network namespace %s, this is %s", s.NetNS, netns)
	}

	for _, l := range s.Listeners {
		for _, socket := range l.sockets() {
			file, ok := files[socket.inode]
			if !ok {
				s.Close()
				return nil, fmt.Errorf("socket %d is missing", socket.inode)
			}
			socket.file = file
			delete(files, socket.inode)
		}
	}
	return s, nil
}
