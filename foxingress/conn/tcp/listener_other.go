//go:build !linux

package tcp

import "syscall"

var listenControl func(network string, address string, c syscall.RawConn) error
