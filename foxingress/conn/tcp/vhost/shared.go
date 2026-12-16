// Taken and modified from https://github.com/inconshreveable/go-vhost
package vhost

import (
	"bytes"
	"io"
	"net"
)

const (
	initHeaderBufSize = 1024 // allocate 1 KB up front to try to avoid resizing
)

type sharedInfo struct { // the raw connection
	headerBuf  *bytes.Buffer // all of the initial data that has to be read in order to vhost a connection is saved here
	headerData []byte
}

func (c *sharedInfo) HeaderData() []byte {
	return c.headerData
}

func (c *sharedInfo) openHeader(conn net.Conn) io.Reader {
	c.headerBuf = bytes.NewBuffer(make([]byte, 0, initHeaderBufSize))
	return io.TeeReader(conn, c.headerBuf)
}

func (c *sharedInfo) finishHeader() {
	c.headerData = c.headerBuf.Bytes()
	c.headerBuf = nil
}
