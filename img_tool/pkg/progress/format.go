package progress

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// The look of the live region: cyan bar cells on dim track cells, dim
// secondary text, and bright status icons.
const (
	ansiReset   = "\x1b[0m"
	ansiBold    = "\x1b[1m"
	ansiDim     = "\x1b[2m"
	ansiMagenta = "\x1b[35m"
	ansiCyan    = "\x1b[36m"
	ansiRed     = "\x1b[91m"
	ansiGreen   = "\x1b[92m"
)

func dim(s string) string {
	if s == "" {
		return ""
	}
	return ansiDim + s + ansiReset
}

func cyan(s string) string {
	if s == "" {
		return ""
	}
	return ansiCyan + s + ansiReset
}

func red(s string) string {
	if s == "" {
		return ""
	}
	return ansiRed + s + ansiReset
}

// Status icons of finished work.
var (
	iconSuccess = ansiGreen + "✓" + ansiReset
	iconError   = ansiRed + "✗" + ansiReset
)

// spinnerFrames is the "arc" spinner animated at the end of every row.
var spinnerFrames = []string{"◜", "◠", "◝", "◞", "◡", "◟"}

// spinnerFrameDuration is how long each spinner frame is shown.
const spinnerFrameDuration = 200 * time.Millisecond

func spinnerFrame(elapsed time.Duration) string {
	return spinnerFrames[int(elapsed/spinnerFrameDuration)%len(spinnerFrames)]
}

// formatBytes formats a byte count with decimal units: whole
// kilobytes, and megabytes and gigabytes with one decimal.
func formatBytes(n int64) string {
	const (
		kB = 1_000.0
		MB = 1_000_000.0
		GB = 1_000_000_000.0
	)
	b := float64(n)
	switch {
	case b >= GB:
		return fmt.Sprintf("%.1f GB", b/GB)
	case b >= MB:
		return fmt.Sprintf("%.1f MB", b/MB)
	case b >= kB:
		return fmt.Sprintf("%.0f kB", b/kB)
	}
	return fmt.Sprintf("%d B", n)
}

// formatTransfer formats bytes moved, out of total when it is known, as one
// measurement: "42.1/78.3 MB". Both halves are in the unit of total and with
// the same precision, so a finished transfer reads as two equal numbers.
func formatTransfer(complete, total int64) string {
	if total <= 0 {
		return formatBytes(complete)
	}
	const (
		kB = 1_000.0
		MB = 1_000_000.0
		GB = 1_000_000_000.0
	)
	t := float64(total)
	unit, decimals, suffix := 1.0, 0, "B"
	switch {
	case t >= GB:
		unit, decimals, suffix = GB, 1, "GB"
	case t >= MB:
		unit, decimals, suffix = MB, 1, "MB"
	case t >= 10*kB:
		unit, decimals, suffix = kB, 0, "kB"
	case t >= kB:
		// Whole kilobytes would round a half-done small transfer to zero.
		unit, decimals, suffix = kB, 1, "kB"
	}
	return fmt.Sprintf("%.*f/%.*f %s", decimals, float64(complete)/unit, decimals, t/unit, suffix)
}

// formatElapsed formats a duration: milliseconds below a second,
// then seconds with one decimal.
func formatElapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

// filledCells is the number of cells of a width-cell bar to fill for
// fraction. While anything is unfinished the last cell stays empty: a full bar
// over unfinished work is a lie the eye reads first.
func filledCells(fraction float64, width int, done bool) int {
	if fraction < 0 {
		fraction = 0
	}
	cells := int(fraction * float64(width))
	if done {
		return min(cells, width)
	}
	return min(cells, max(width-1, 0))
}

// bar draws a bar of width cells with filled cells in cyan, the last failed of
// them in red, and the rest as a dim track.
func bar(width, filled, failed int) string {
	filled = min(max(filled, 0), width)
	failed = min(max(failed, 0), filled)
	return cyan(strings.Repeat("█", filled-failed)) +
		red(strings.Repeat("█", failed)) +
		dim(strings.Repeat("░", width-filled))
}

// visibleWidth is the number of terminal cells s occupies: its runes, minus
// ANSI escape sequences. Every character this package prints is one cell
// wide; labels are assumed to be as well.
func visibleWidth(s string) int {
	width := 0
	for i := 0; i < len(s); {
		if s[i] == '\x1b' {
			i = skipEscape(s, i)
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
		width++
	}
	return width
}

// skipEscape returns the index just past the escape sequence starting at i:
// a CSI sequence (ESC [ ... final byte), an OSC sequence (ESC ] ... ST or
// BEL), or a lone two-byte escape.
func skipEscape(s string, i int) int {
	if i+1 >= len(s) {
		return len(s)
	}
	switch s[i+1] {
	case '[':
		for j := i + 2; j < len(s); j++ {
			if s[j] >= 0x40 && s[j] <= 0x7e {
				return j + 1
			}
		}
		return len(s)
	case ']':
		for j := i + 2; j < len(s); j++ {
			if s[j] == '\a' {
				return j + 1
			}
			if s[j] == '\x1b' && j+1 < len(s) && s[j+1] == '\\' {
				return j + 2
			}
		}
		return len(s)
	}
	return i + 2
}

// truncate shortens s to at most width visible cells, ending it with "…" when
// anything was cut. Escape sequences are kept (a cut colored span is reset).
func truncate(s string, width int) string {
	if visibleWidth(s) <= width {
		return s
	}
	if width <= 0 {
		return ""
	}
	var b strings.Builder
	cells := 0
	escaped := false
	for i := 0; i < len(s); {
		if s[i] == '\x1b' {
			j := skipEscape(s, i)
			b.WriteString(s[i:j])
			escaped = true
			i = j
			continue
		}
		if cells == width-1 {
			break
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		b.WriteString(s[i : i+size])
		i += size
		cells++
	}
	b.WriteString("…")
	if escaped {
		b.WriteString(ansiReset)
	}
	return b.String()
}

// truncateLeft shortens a plain (escape-free) string to at most width cells by
// cutting its start, so that the most specific part of a reference - the
// repository's last path component and the tag - stays visible.
func truncateLeft(s string, width int) string {
	n := utf8.RuneCountInString(s)
	if n <= width {
		return s
	}
	if width <= 0 {
		return ""
	}
	runes := []rune(s)
	return "…" + string(runes[n-(width-1):])
}

// padRight pads s with spaces to width visible cells.
func padRight(s string, width int) string {
	if pad := width - visibleWidth(s); pad > 0 {
		return s + strings.Repeat(" ", pad)
	}
	return s
}

// firstLine returns the first line of an error message.
func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}

// plural returns noun, pluralized for count.
func plural(count int, noun string) string {
	if count == 1 || noun == "" {
		return noun
	}
	return noun + "s"
}
