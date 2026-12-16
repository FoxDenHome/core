package udp

import (
	"fmt"
	"log"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/FoxDenHome/core/foxingress/config"
	"github.com/FoxDenHome/core/foxingress/conn"
	"github.com/FoxDenHome/core/foxingress/util/proxy"
)

type Conn struct {
	remoteAddr *net.UDPAddr

	open     atomic.Bool
	openLock sync.Mutex

	listener *Listener

	readerTimeout *time.Timer

	backend       *config.BackendInfo
	beConn        *net.UDPConn
	beConnCounted atomic.Bool

	inPackets chan []byte

	// done is closed exactly once, when the connection is retired. The
	// packet channel itself is never closed, so that a concurrent
	// handlePacket can never send on a closed channel.
	done chan struct{}
}

var IdleTimeout = 60 * time.Second

const MaxPreBuff = 65536

// initBackend resolves and dials the backend for serverName. It returns false
// if the connection could not be set up, having closed it.
func (c *Conn) initBackend(serverName string) bool {
	var err error
	c.backend, err = config.GetBackend(serverName, c.listener.proto)
	if err != nil {
		log.Printf("Error finding backend for %s: %v", serverName, err)
		_ = c.Close()
		return false
	}

	if c.backend == nil {
		// This means we don't want to handle the connection
		_ = c.Close()
		return false
	}

	useHost := c.backend.Host
	if c.backend.HostPassthrough {
		useHost = serverName
	}

	udpAddr, err := net.ResolveUDPAddr("udp", fmt.Sprintf("[%s]:%d", useHost, c.backend.Port))
	if err != nil {
		log.Printf("Error resolving UDP address for %s: %v", serverName, err)
		_ = c.Close()
		return false
	}
	c.beConn, err = net.DialUDP("udp", nil, udpAddr)
	if err != nil {
		log.Printf("Error dialing UDP for %s: %v", serverName, err)
		_ = c.Close()
		return false
	}

	if c.backend.ProxyProtocol {
		err = proxy.WriteConn(c, c.beConn)
		if err != nil {
			log.Printf("Could not write PROXY protocol payload for %s: %v", serverName, err)
			_ = c.Close()
			return false
		}
	}

	return true
}

func (c *Conn) beReader() {
	buf := make([]byte, 65536)
	for c.open.Load() {
		n, _, err := c.beConn.ReadFromUDP(buf)
		if err != nil {
			if config.Verbose {
				log.Printf("Error reading from backend: %v", err)
			}
			_ = c.Close()
			return
		}

		c.readerTimeout.Reset(IdleTimeout)
		if c.beConnCounted.CompareAndSwap(false, true) {
			conn.OpenConnections.WithLabelValues(c.listener.proto.String(), c.listener.IPProto(), c.listener.addr.String(), c.backend.Match, c.backend.String()).Inc()
			defer conn.OpenConnections.WithLabelValues(c.listener.proto.String(), c.listener.IPProto(), c.listener.addr.String(), c.backend.Match, c.backend.String()).Dec()

			conn.ConnectionsTotal.WithLabelValues(c.listener.proto.String(), c.listener.IPProto(), c.listener.addr.String(), c.backend.Match, c.backend.String()).Inc()
		}

		_, err = c.Write(buf[:n])
		if err != nil {
			if config.Verbose {
				log.Printf("Error writing to client: %v", err)
			}
			_ = c.Close()
			return
		}
	}
}

func (c *Conn) initHandler(pkt []byte) bool {
	sniff, ok := sniffers[c.listener.proto]
	if !ok {
		log.Printf("Invalid UDP protocol %s", c.listener.proto.String())
		_ = c.Close()
		return false
	}

	// A failed sniff is not fatal: the hostname may arrive in a later
	// datagram, so leave the connection open and retry on the next packet.
	serverName, err := sniff(pkt)
	if err != nil {
		if config.Verbose {
			log.Printf("Error sniffing %s hostname: %v", c.listener.proto.String(), err)
		}
		return false
	}

	if !c.initBackend(serverName) {
		return false
	}

	go c.beReader()
	return true
}

func (c *Conn) chReader() {
	for {
		var pkt []byte
		select {
		case <-c.done:
			return
		case pkt = <-c.inPackets:
		}

		if c.beConn == nil && !c.initHandler(pkt) {
			continue
		}

		_, err := c.beConn.Write(pkt)
		if err != nil {
			if config.Verbose {
				log.Printf("Error writing to backend: %v", err)
			}
			return
		}
	}
}

func (c *Conn) init() {
	c.openLock.Lock()
	defer c.openLock.Unlock()

	c.inPackets = make(chan []byte, 16)
	c.done = make(chan struct{})

	c.readerTimeout = time.AfterFunc(IdleTimeout, func() {
		_ = c.Close()
	})

	c.open.Store(true)

	go c.chReader()
}

func (c *Conn) handlePacket(buf []byte) {
	select {
	case <-c.done:
	case c.inPackets <- buf:
	}
}

// Close retires the connection and drops it from its listener.
//
// The listener's connLock is always taken before a connection's openLock;
// taking them the other way round deadlocks against Listener.Close.
func (c *Conn) Close() error {
	c.listener.removeConn(c)
	return c.closeConn()
}

// closeConn tears the connection down without touching the listener's map. The
// caller is responsible for having removed it.
func (c *Conn) closeConn() error {
	c.openLock.Lock()
	defer c.openLock.Unlock()

	wasOpen := c.open.Swap(false)

	if c.beConn != nil && c.beConnCounted.CompareAndSwap(false, true) {
		conn.ConnectionErrorsTotal.WithLabelValues(c.listener.proto.String(), c.listener.IPProto(), c.listener.addr.String(), c.backend.Match, c.backend.String()).Inc()
		log.Printf("Timeout on first packet reception from backend connection to %s", c.backend.String())
	}

	c.readerTimeout.Stop()
	if c.beConn != nil {
		_ = c.beConn.Close()
	}

	if wasOpen {
		close(c.done)
	}
	return nil
}

func (c *Conn) Write(b []byte) (n int, err error) {
	if !c.open.Load() {
		return 0, net.ErrClosed
	}

	return c.listener.udpConn.WriteToUDP(b, c.remoteAddr)
}

func (c *Conn) LocalAddr() net.Addr {
	return c.listener.addr
}

func (c *Conn) RemoteAddr() net.Addr {
	return c.remoteAddr
}
