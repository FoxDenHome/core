package util

import (
	"errors"
	"io"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"
)

var ErrInterrupted = errors.New("interrupted by signal")

var (
	interruptOnce sync.Once
	interruptCh   = make(chan struct{})
)

// HandleInterrupts stops SIGINT, SIGTERM and SIGHUP from killing the process.
// Instead, work stops at the next safe point so the tape can be unmounted
// (letting LTFS write its index) and unloaded before exiting.
func HandleInterrupts() {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		for sig := range sigCh {
			if Interrupted() {
				log.Printf("Received %v, already shutting down; waiting for the tape to be unmounted and unloaded", sig)
				continue
			}
			log.Printf("Received %v, stopping and unmounting tape (this may take a while)", sig)
			interruptOnce.Do(func() { close(interruptCh) })
		}
	}()
}

// InterruptChan is closed once an interrupt has been received.
func InterruptChan() <-chan struct{} {
	return interruptCh
}

func Interrupted() bool {
	select {
	case <-interruptCh:
		return true
	default:
		return false
	}
}

// CheckInterrupted returns ErrInterrupted once an interrupt has been received.
func CheckInterrupted() error {
	if Interrupted() {
		return ErrInterrupted
	}
	return nil
}

// AbortOnInterrupt wraps w so writes fail with ErrInterrupted once an
// interrupt has been received, aborting copies the writer is teed into.
func AbortOnInterrupt(w io.Writer) io.Writer {
	return interruptWriter{w}
}

type interruptWriter struct {
	w io.Writer
}

func (i interruptWriter) Write(p []byte) (int, error) {
	if Interrupted() {
		return 0, ErrInterrupted
	}
	return i.w.Write(p)
}
