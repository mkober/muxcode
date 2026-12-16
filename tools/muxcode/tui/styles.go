package tui

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/mkober/muxcode/tools/muxcode/bus"
)

// Dracula palette — ANSI 256-color escape codes.
const (
	RST     = "\033[0m"
	Bold    = "\033[1m"
	Dim     = "\033[2m"
	FG      = "\033[38;5;253m"
	Purple  = "\033[38;5;141m"
	Green   = "\033[38;5;84m"
	Cyan    = "\033[38;5;117m"
	Pink    = "\033[38;5;212m"
	Yellow  = "\033[38;5;228m"
	Orange  = "\033[38;5;215m"
	Red     = "\033[38;5;203m"
	Comment = "\033[38;5;103m"
	BG      = "\033[48;5;236m"
	SelBG   = "\033[48;5;239m" // Dracula selection — the row under the cursor

	// Reverse / NoReverse bracket a single glyph in reverse-video — the
	// in-text cursor for line editors. Both are m-terminated, so
	// StripAnsi and VisibleWidth already account for them.
	Reverse   = "\033[7m"
	NoReverse = "\033[27m"

	// ClearEOL erases from cursor to end of line.
	ClearEOL = "\033[K"

	// Screen control for a redraw loop: home the cursor, clear the screen or
	// everything below the cursor, hide the cursor.
	CursorHome  = "\033[H"
	ClearScreen = "\033[2J"
	ClearBelow  = "\033[J"
	HideCursor  = "\033[?25l"
)

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// CursorTo returns the escape moving the cursor to row and col, both 1-based.
func CursorTo(row, col int) string {
	return fmt.Sprintf("\033[%d;%dH", row, col)
}

// ClearFrame inserts an erase-to-end-of-line sequence before every newline
// so that overwriting a shorter frame doesn't leave artifacts from the
// previous render. Use this in any TUI render loop that redraws via cursor-home.
func ClearFrame(frame string) string {
	return strings.ReplaceAll(frame, "\n", ClearEOL+"\n")
}

// Pad pads or truncates s to exactly width terminal cells. ANSI codes are
// preserved when truncating; a wide character the cut drops (TruncateAnsi
// never splits one) leaves a cell that is padded, so the result is still
// exactly width.
func Pad(s string, width int) string {
	vlen := VisibleWidth(s)
	if vlen >= width {
		t := TruncateAnsi(s, width)
		return t + strings.Repeat(" ", max(width-VisibleWidth(t), 0))
	}
	return s + strings.Repeat(" ", width-vlen)
}

// Highlight paints s on the selection background, padded to width cells
// when width > 0. Each reset inside s re-applies the background, so the
// colors s carries keep the highlight instead of ending it mid-row.
func Highlight(s string, width int) string {
	s = strings.ReplaceAll(s, RST, RST+SelBG)
	if width > 0 {
		s = Pad(s, width)
	}
	return SelBG + s + RST
}

// HLine repeats ch width times.
func HLine(ch rune, width int) string {
	return strings.Repeat(string(ch), width)
}

// StripAnsi removes ANSI escape sequences for length calculation.
func StripAnsi(s string) string {
	return ansiRe.ReplaceAllString(s, "")
}

// TruncateAnsi truncates s to maxWidth terminal cells, preserving ANSI
// escape codes encountered before the cut point. RST is appended when
// truncation occurs to ensure no open color codes leak. It cuts on cells
// (bus.CellWidth), and a wide character that would straddle the budget is
// dropped whole, leaving the result one cell short (MUX-151). A zero-width
// mark at the budget still joins the character before it — "é" spelled e plus
// U+0301 survives a one-cell budget — while a control character (a newline,
// a tab) past the budget ends the cut, as every character did before.
func TruncateAnsi(s string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	var b strings.Builder
	visible := 0
	hasAnsi := false
	runes := []rune(s)
	i := 0
	for i < len(runes) {
		// Pass through ANSI escape sequences without counting them.
		if runes[i] == '\x1b' && i+1 < len(runes) && runes[i+1] == '[' {
			j := i + 2
			for j < len(runes) && runes[j] != 'm' {
				j++
			}
			if j < len(runes) {
				b.WriteString(string(runes[i : j+1]))
				i = j + 1
				hasAnsi = true
				continue
			}
		}
		w := bus.CellWidth(runes[i])
		if visible+w > maxWidth || (visible >= maxWidth && runes[i] < 0x20) {
			break
		}
		b.WriteRune(runes[i])
		visible += w
		i++
	}
	// Reset open ANSI codes only if the string contained them and we truncated.
	if hasAnsi && i < len(runes) {
		b.WriteString(RST)
	}
	return b.String()
}

// VisibleWidth returns the number of terminal cells s occupies once its ANSI
// escapes are stripped — bus.DisplayWidth, the one width definition the TUIs
// and the popup measurers share (MUX-151): a wide character counts two.
func VisibleWidth(s string) int {
	return bus.DisplayWidth(s)
}
