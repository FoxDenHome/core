package ui

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/FoxDenHome/core/tapemgr/util"
)

const (
	styleBold   = "1"
	styleDim    = "2"
	styleRed    = "31"
	styleGreen  = "32"
	styleYellow = "33"
	styleCyan   = "36"

	labelIndent  = "        "
	maxBarWidth  = 60
	minLineWidth = 20

	phaseTimerAfter = 2 * time.Second
)

var (
	spinnerFrames = []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
	barPartials   = []rune(" ▏▎▍▌▋▊▉")
)

// line builds a single status line, tracking its visible width and cutting
// off anything past the limit so that the terminal never wraps it.
type line struct {
	b     strings.Builder
	width int
	limit int
	color bool
}

func (s *status) newLine(limit int) *line {
	return &line{limit: limit, color: s.color}
}

func (l *line) add(style, text string) {
	text = truncateEnd(text, l.limit-l.width)
	if text == "" {
		return
	}
	l.width += utf8.RuneCountInString(text)
	if l.color && style != "" {
		l.b.WriteString("\x1b[" + style + "m" + text + "\x1b[0m")
	} else {
		l.b.WriteString(text)
	}
}

func (l *line) remaining() int {
	return l.limit - l.width
}

func (l *line) label(text string) {
	l.add(styleDim, fmt.Sprintf("  %-4s  ", text))
}

func (l *line) bar(style string, frac float64, width int) {
	filled, empty := renderBar(frac, width)
	l.add(style, filled)
	l.add(styleDim, empty)
}

func (s *status) render(width int) []string {
	width = max(width, minLineWidth)
	lines := make([]string, 0, 6)

	// Spinner, phase and target
	l := s.newLine(width)
	l.add(styleCyan, string(spinnerFrames[s.frame%len(spinnerFrames)])+" ")
	phase := s.phase
	if phase == "" {
		phase = "Starting"
	}
	l.add(styleBold, phase)
	if inPhase := time.Since(s.phaseStart); inPhase >= phaseTimerAfter {
		l.add(styleDim, " "+formatDuration(inPhase))
	}
	if s.target != "" {
		l.add(styleDim, fmt.Sprintf("  ·  %s %d/%d ", s.targetKind, s.targetIdx, s.targetCount))
		l.add("", truncateMiddle(s.target, l.remaining()))
	}
	lines = append(lines, l.b.String())

	// Current file or directory
	label, path := "scan", s.path
	if s.file != "" {
		label, path = "file", s.file
	}
	if path != "" {
		l = s.newLine(width)
		l.label(label)
		l.add("", truncateMiddle(path, l.remaining()))
		lines = append(lines, l.b.String())
	}

	// Current file progress
	if s.file != "" {
		done := min(s.fileDone.Load(), s.fileSize)
		frac := 1.0
		if s.fileSize > 0 {
			frac = float64(done) / float64(s.fileSize)
		}

		info := fmt.Sprintf(" %5.1f%%  %s / %s", frac*100, util.FormatSize(done), util.FormatSize(s.fileSize))
		if r := rate(s.samples); r > 0 {
			info += "  " + util.FormatSize(int64(r)) + "/s" + formatETA(s.fileSize-done, r)
		} else {
			info += "  " + formatDuration(time.Since(s.fileStart))
		}

		l = s.newLine(width)
		l.add("", labelIndent)
		l.bar(styleCyan, frac, min(l.remaining()-utf8.RuneCountInString(info), maxBarWidth))
		l.add("", info)
		lines = append(lines, l.b.String())
	}

	// Tape in the drive
	if s.tapeBarcode != "" {
		l = s.newLine(width)
		l.label("tape")
		l.add(styleBold, s.tapeBarcode+" ")

		if s.tapeSize > 0 {
			used := s.tapeSize - s.tapeFree
			if s.mode == ModeBackup {
				// Count the file being written so the bar moves along with it
				used += s.fileDone.Load()
			}
			used = min(max(used, 0), s.tapeSize)
			frac := float64(used) / float64(s.tapeSize)

			style := styleGreen
			switch {
			case frac >= 0.9:
				style = styleRed
			case frac >= 0.75:
				style = styleYellow
			}

			info := fmt.Sprintf(" %s / %s  (%s free)", util.FormatSize(used), util.FormatSize(s.tapeSize), util.FormatSize(s.tapeSize-used))
			l.bar(style, frac, min(l.remaining()-utf8.RuneCountInString(info), maxBarWidth))
			l.add("", info)
		} else {
			l.add(styleDim, "size unknown")
		}
		lines = append(lines, l.b.String())
	}

	// Overall progress, when we know how much there is to do
	if s.totalBytes > 0 {
		done := min(s.bytesDone+s.fileDone.Load(), s.totalBytes)
		frac := float64(done) / float64(s.totalBytes)

		info := fmt.Sprintf(
			" %5.1f%%  %s / %s files  %s / %s",
			frac*100,
			formatCount(s.filesDone),
			formatCount(s.totalFiles),
			util.FormatSize(done),
			util.FormatSize(s.totalBytes),
		)
		if r := rate(s.totalSamples); r > 0 {
			info += formatETA(s.totalBytes-done, r)
		}

		l = s.newLine(width)
		l.label("all")
		l.bar(styleGreen, frac, min(l.remaining()-utf8.RuneCountInString(info), maxBarWidth))
		l.add("", info)
		lines = append(lines, l.b.String())
	}

	// Totals
	l = s.newLine(width)
	l.label("done")
	l.add(styleGreen, formatCount(s.filesDone))
	if s.mode == ModeRestore {
		l.add("", " restored ("+util.FormatSize(s.bytesDone)+")")
	} else {
		l.add("", " stored ("+util.FormatSize(s.bytesDone)+")")
		l.add(styleDim, "  ·  ")
		l.add("", formatCount(s.unchanged)+" unchanged")
		l.add(styleDim, "  ·  ")
		l.add("", formatCount(s.tombstoned)+" tombstoned")
	}
	l.add(styleDim, "  ·  elapsed "+formatDuration(time.Since(s.start)))
	lines = append(lines, l.b.String())

	return lines
}

// plainProgress describes the current file write as a single log line, for
// when we can't draw a status area.
func (s *status) plainProgress() string {
	if s.file == "" {
		return ""
	}

	done := min(s.fileDone.Load(), s.fileSize)
	pct := 100.0
	if s.fileSize > 0 {
		pct = 100 * float64(done) / float64(s.fileSize)
	}

	msg := fmt.Sprintf("[PROG] %s %.1f%% (%s / %s)", s.file, pct, util.FormatSize(done), util.FormatSize(s.fileSize))
	if r := rate(s.samples); r > 0 {
		msg += " at " + util.FormatSize(int64(r)) + "/s" + formatETA(s.fileSize-done, r)
	}

	if s.totalBytes > 0 {
		totalDone := min(s.bytesDone+s.fileDone.Load(), s.totalBytes)
		msg += fmt.Sprintf(
			"; overall %.1f%% (%s / %s files, %s / %s)",
			100*float64(totalDone)/float64(s.totalBytes),
			formatCount(s.filesDone),
			formatCount(s.totalFiles),
			util.FormatSize(totalDone),
			util.FormatSize(s.totalBytes),
		)
		if r := rate(s.totalSamples); r > 0 {
			msg += formatETA(s.totalBytes-totalDone, r)
		}
	}
	return msg
}

func renderBar(frac float64, width int) (string, string) {
	if width <= 0 {
		return "", ""
	}
	frac = min(max(frac, 0), 1)

	eighths := int(frac * float64(width*8))
	full := eighths / 8
	partial := eighths % 8

	filled := strings.Repeat("█", full)
	emptyWidth := width - full
	if partial > 0 {
		filled += string(barPartials[partial])
		emptyWidth--
	}
	return filled, strings.Repeat("░", emptyWidth)
}

func truncateEnd(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit])
}

func truncateMiddle(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	if limit <= 1 {
		return truncateEnd("…", limit)
	}
	head := (limit - 1) / 2
	tail := limit - 1 - head
	return string(runes[:head]) + "…" + string(runes[len(runes)-tail:])
}

func formatETA(left int64, rate float64) string {
	if left <= 0 {
		return ""
	}
	return "  ETA " + formatDuration(time.Duration(float64(left)/rate*float64(time.Second)))
}

func formatDuration(d time.Duration) string {
	secs := int64(d.Round(time.Second) / time.Second)
	h, m, sec := secs/3600, (secs/60)%60, secs%60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, sec)
	}
	return fmt.Sprintf("%d:%02d", m, sec)
}

func formatCount(n int) string {
	str := strconv.Itoa(n)
	var b strings.Builder
	for i, c := range str {
		if i > 0 && (len(str)-i)%3 == 0 {
			b.WriteRune(',')
		}
		b.WriteRune(c)
	}
	return b.String()
}
