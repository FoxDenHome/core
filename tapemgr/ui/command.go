package ui

import (
	"bytes"
	"io"
)

// CommandOutput returns a writer for subprocess output. Complete lines are
// printed above the status area instead of being drawn over by it. Close
// flushes a trailing partial line.
func CommandOutput() io.WriteCloser {
	return &lineWriter{}
}

type lineWriter struct {
	buf []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	idx := bytes.LastIndexByte(w.buf, '\n')
	if idx < 0 {
		return len(p), nil
	}

	_, err := logWriter{}.Write(w.buf[:idx+1])
	w.buf = w.buf[idx+1:]
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *lineWriter) Close() error {
	if len(w.buf) == 0 {
		return nil
	}
	w.buf = append(w.buf, '\n')
	_, err := logWriter{}.Write(w.buf)
	w.buf = nil
	return err
}
