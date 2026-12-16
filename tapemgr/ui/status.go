// Package ui renders a live status area for long running operations.
//
// When stderr is a terminal, a multi-line status block (current phase, file
// progress, tape usage, totals) is pinned to the bottom of the screen and log
// lines scroll above it. Otherwise, a plain progress line is logged
// periodically while a file is being written.
package ui

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/FoxDenHome/core/tapemgr/util"
	"golang.org/x/sys/unix"
)

const (
	renderInterval   = 100 * time.Millisecond
	plainLogInterval = 30 * time.Second
	rateWindow       = 5 * time.Second
	totalRateWindow  = 30 * time.Second
)

type Mode int

const (
	ModeBackup Mode = iota
	ModeRestore
)

type sample struct {
	at    time.Time
	bytes int64
}

type status struct {
	mu sync.Mutex

	out        *os.File
	fancy      bool
	color      bool
	started    bool
	drawnLines int
	frame      int
	stopCh     chan struct{}
	doneCh     chan struct{}

	mode        Mode
	start       time.Time
	phase       string
	phaseStart  time.Time
	targetKind  string
	target      string
	targetIdx   int
	targetCount int
	path        string

	file      string
	fileSize  int64
	fileStart time.Time
	fileDone  atomic.Int64
	samples   []sample

	tapeBarcode string
	tapeSize    int64
	tapeFree    int64

	totalFiles   int
	totalBytes   int64
	totalSamples []sample

	filesDone  int
	bytesDone  int64
	unchanged  int
	tombstoned int
}

var s = &status{out: os.Stderr}

// Start takes over log output and begins rendering the status area.
func Start(mode Mode) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.started {
		return
	}

	s.started = true
	s.mode = mode
	s.start = time.Now()
	s.fancy = isTerminal(s.out) && os.Getenv("TERM") != "dumb"
	s.color = s.fancy && os.Getenv("NO_COLOR") == ""
	s.stopCh = make(chan struct{})
	s.doneCh = make(chan struct{})

	log.SetOutput(logWriter{})

	if s.fancy {
		_, _ = s.out.WriteString("\x1b[?25l")
	}

	go s.loop()
}

// Stop removes the status area and restores plain log output. It is safe to
// call more than once.
func Stop() {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return
	}
	s.started = false
	close(s.stopCh)
	s.mu.Unlock()

	<-s.doneCh

	s.mu.Lock()
	defer s.mu.Unlock()
	s.restoreTerminal()
	log.SetOutput(s.out)
}

// Summary describes the work done since Start.
func Summary() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.mode == ModeRestore {
		return fmt.Sprintf(
			"%s restored (%s) in %s",
			formatCount(s.filesDone),
			util.FormatSize(s.bytesDone),
			formatDuration(time.Since(s.start)),
		)
	}

	return fmt.Sprintf(
		"%s stored (%s), %s unchanged, %s tombstoned in %s",
		formatCount(s.filesDone),
		util.FormatSize(s.bytesDone),
		formatCount(s.unchanged),
		formatCount(s.tombstoned),
		formatDuration(time.Since(s.start)),
	)
}

// SetPhase describes what is currently happening (e.g. "Loading tape X").
func SetPhase(format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	phase := fmt.Sprintf(format, args...)
	if phase != s.phase {
		s.phase = phase
		s.phaseStart = time.Now()
	}
}

// SetTarget sets the unit of work currently being processed, e.g. the backup
// target or the tape being restored from.
func SetTarget(kind, target string, idx, count int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.targetKind = kind
	s.target = target
	s.targetIdx = idx
	s.targetCount = count
}

// SetPath sets the directory currently being scanned.
func SetPath(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.path = path
}

// SetTotal sets the amount of work expected, enabling overall progress.
func SetTotal(files int, bytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.totalFiles = files
	s.totalBytes = bytes
	s.totalSamples = nil
}

// SetTape sets the tape currently in the drive. An empty barcode means none.
func SetTape(barcode string, size, free int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tapeBarcode = barcode
	s.tapeSize = size
	s.tapeFree = free
}

// StartFile marks the beginning of a file write. Bytes written to the
// returned writer are counted as progress for that file.
func StartFile(path string, size int64) io.Writer {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	s.file = path
	s.fileSize = size
	s.fileStart = now
	s.fileDone.Store(0)
	s.samples = []sample{{at: now}}

	return progressWriter{}
}

// EndFile marks the end of the current file write.
func EndFile(stored bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if stored {
		s.filesDone++
		s.bytesDone += s.fileSize
	}
	s.file = ""
	s.fileSize = 0
	s.fileDone.Store(0)
	s.samples = nil
}

// FileUnchanged counts a file skipped because the tapes already have it.
func FileUnchanged() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unchanged++
}

// FileTombstoned counts a deleted file recorded as a tombstone.
func FileTombstoned() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tombstoned++
}

type progressWriter struct{}

func (progressWriter) Write(p []byte) (int, error) {
	s.fileDone.Add(int64(len(p)))
	return len(p), nil
}

type logWriter struct{}

func (logWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.fancy || !s.started {
		return s.out.Write(p)
	}

	var b bytes.Buffer
	s.clear(&b)
	b.Write(p)
	s.draw(&b)
	if _, err := s.out.Write(b.Bytes()); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (s *status) loop() {
	defer close(s.doneCh)

	interval := plainLogInterval
	if s.fancy {
		interval = renderInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.tick()
		}
	}
}

func (s *status) tick() {
	s.mu.Lock()

	now := time.Now()
	if s.file != "" {
		s.samples = addSample(s.samples, now, s.fileDone.Load(), rateWindow)
	}
	if s.totalBytes > 0 {
		s.totalSamples = addSample(s.totalSamples, now, s.bytesDone+s.fileDone.Load(), totalRateWindow)
	}

	if s.fancy {
		s.frame++
		var b bytes.Buffer
		s.clear(&b)
		s.draw(&b)
		_, _ = s.out.Write(b.Bytes())
		s.mu.Unlock()
		return
	}

	line := s.plainProgress()
	// log output goes through logWriter, which needs the lock
	s.mu.Unlock()
	if line != "" {
		log.Print(line)
	}
}

func addSample(samples []sample, now time.Time, bytes int64, window time.Duration) []sample {
	samples = append(samples, sample{at: now, bytes: bytes})
	for len(samples) > 2 && now.Sub(samples[1].at) > window {
		samples = samples[1:]
	}
	return samples
}

// rate returns the speed in bytes/second over the given samples.
func rate(samples []sample) float64 {
	if len(samples) < 2 {
		return 0
	}
	first := samples[0]
	last := samples[len(samples)-1]
	dt := last.at.Sub(first.at).Seconds()
	if dt <= 0 {
		return 0
	}
	return float64(last.bytes-first.bytes) / dt
}

func (s *status) restoreTerminal() {
	if !s.fancy {
		return
	}
	var b bytes.Buffer
	s.clear(&b)
	b.WriteString("\x1b[?25h")
	_, _ = s.out.Write(b.Bytes())
}

// clear erases the status area, leaving the cursor where it started.
func (s *status) clear(b *bytes.Buffer) {
	if s.drawnLines == 0 {
		return
	}
	b.WriteString("\r")
	if s.drawnLines > 1 {
		fmt.Fprintf(b, "\x1b[%dA", s.drawnLines-1)
	}
	b.WriteString("\x1b[J")
	s.drawnLines = 0
}

// draw renders the status area. The cursor stays at the end of the last
// line so that clear can find its way back up.
func (s *status) draw(b *bytes.Buffer) {
	lines := s.render(terminalWidth(s.out) - 1)
	for i, l := range lines {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(l)
	}
	s.drawnLines = len(lines)
}

func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS)
	return err == nil
}

func terminalWidth(f *os.File) int {
	ws, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ)
	if err != nil || ws.Col == 0 {
		return 80
	}
	return int(ws.Col)
}
