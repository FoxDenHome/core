// Taken and modified from https://github.com/inconshreveable/go-vhost
package vhost

import (
	"bufio"
	"net"
	"net/http"
)

type HTTPInfo struct {
	sharedInfo
	Request *http.Request
}

var _ Info = (*HTTPInfo)(nil)

// HTTP parses the head of the first HTTP request on conn and returns
// a new, unread connection with metadata for virtual host muxing
func HTTP(conn net.Conn) (httpConn *HTTPInfo, err error) {
	httpConn = &HTTPInfo{}
	rd := httpConn.openHeader(conn)
	httpConn.Request, err = http.ReadRequest(bufio.NewReader(rd))
	httpConn.finishHeader()
	if err == nil {
		// You probably don't need access to the request body and this makes the API simpler
		_ = httpConn.Request.Body.Close()
	}
	return
}

func (c *HTTPInfo) Host() string {
	if c.Request == nil {
		return ""
	}

	return c.Request.Host
}
