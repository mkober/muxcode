package tui

import (
	"strings"
	"testing"
)

// MUX-151 (the Phase 1 characterization, inverted): VisibleWidth counts
// terminal cells, so twenty CJK characters measure 40 — it counted runes and
// said 20. Control: ASCII measures its byte length, the count no fix may move.
func TestVisibleWidth_MeasuresCells(t *testing.T) {
	if got := VisibleWidth(Green + strings.Repeat("漢", 20) + RST); got != 40 {
		t.Errorf("VisibleWidth(20 CJK) = %d, want 40 cells", got)
	}
	if ascii := "muxcode-session-name"; VisibleWidth(Green+ascii+RST) != len(ascii) {
		t.Errorf("control: ASCII width %d, want %d", VisibleWidth(Green+ascii+RST), len(ascii))
	}
}

// MUX-151: wrapPlain wraps on cells — no line is wider than w and no wide
// character is split. Control: ASCII wraps exactly as the rune wrap did.
func TestWrapPlain_WrapsOnCells(t *testing.T) {
	for _, line := range wrapPlain(strings.Repeat("漢", 15)+" tail", 10) {
		if VisibleWidth(line) > 10 {
			t.Errorf("wrapped line %q is %d cells, over 10", line, VisibleWidth(line))
		}
	}
	if got := strings.Join(wrapPlain(strings.Repeat("漢", 7), 5), "|"); got != "漢漢|漢漢|漢漢|漢" {
		t.Errorf("wrapPlain(7 CJK, 5) = %q, want 2 per line (a third would split at 5)", got)
	}
	if got := strings.Join(wrapPlain("the quick brown fox jumps", 10), "|"); got != "the quick|brown fox|jumps" {
		t.Errorf("control: ASCII wrap = %q", got)
	}
}

// MUX-151: TruncateAnsi and Pad cut on cells and never split a wide
// character — a budget landing mid-character fits one cell short. Control:
// ASCII truncates exactly as it always has.
func TestTruncateAnsi_CutsOnCells(t *testing.T) {
	cjk := strings.Repeat("漢", 10)
	for _, c := range []struct {
		budget int
		want   string
	}{
		{6, "漢漢漢"},
		{7, "漢漢漢"}, // mid-character: one cell short, never half a glyph
		{20, cjk},
	} {
		if got := TruncateAnsi(cjk, c.budget); got != c.want {
			t.Errorf("TruncateAnsi(10 CJK, %d) = %q, want %q", c.budget, got, c.want)
		}
	}
	if got := Pad("漢字ab", 7); got != "漢字ab " || VisibleWidth(got) != 7 {
		t.Errorf("Pad(漢字ab, 7) = %q (%d cells), want one trailing space to 7", got, VisibleWidth(got))
	}
	if got := Pad("漢字漢字", 7); got != "漢字漢 " || VisibleWidth(got) != 7 {
		t.Errorf("Pad(4 CJK, 7) = %q (%d cells), want 3 CJK and a space — exactly 7", got, VisibleWidth(got))
	}
	if got := TruncateAnsi(Green+"hello world"+RST, 5); got != Green+"hello"+RST {
		t.Errorf("control: ASCII truncate = %q", got)
	}
}

// MUX-151 review: a zero-width mark at the budget joins the character before
// it — "é" spelled e + U+0301 fits one cell whole, and Pad keeps it — while
// the next positive-width rune is still cut, and a control character past the
// budget (a newline) still ends the cut as it always did.
func TestTruncateAnsi_KeepsZeroWidthMarksAtBudget(t *testing.T) {
	for _, c := range []struct {
		in    string
		width int
		want  string
	}{
		{"é", 1, "é"},
		{"éx", 1, "é"},
		{"ab\ncd", 2, "ab"},
	} {
		if got := TruncateAnsi(c.in, c.width); got != c.want {
			t.Errorf("TruncateAnsi(%q, %d) = %q, want %q", c.in, c.width, got, c.want)
		}
	}
	if got := Pad("é", 1); got != "é" {
		t.Errorf("Pad(e+U+0301, 1) = %q, want the mark kept", got)
	}
}

// MUX-151 review: padVisible fills to exactly w cells — an odd budget over a
// wide character leaves a cell to pad, not a separator pulled one cell left.
// Control: ASCII pads as before.
func TestPadVisible_FillsWideCuts(t *testing.T) {
	if got := padVisible("漢漢", 3); got != "漢 " || VisibleWidth(got) != 3 {
		t.Errorf("padVisible(2 CJK, 3) = %q (%d cells), want one CJK and a space", got, VisibleWidth(got))
	}
	if got := padVisible("ab", 4); got != "ab  " {
		t.Errorf("control: ASCII padVisible = %q", got)
	}
}

func TestStripAnsi(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"with codes", Green + "hello" + RST, "hello"},
		{"plain", "hello", "hello"},
		{"empty", "", ""},
		{"multiple codes", Bold + Purple + "hi" + RST, "hi"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := StripAnsi(tt.input)
			if got != tt.want {
				t.Errorf("StripAnsi(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestPad_Shorter(t *testing.T) {
	got := Pad("abc", 10)
	if len(got) != 10 {
		t.Errorf("Pad(\"abc\", 10) len = %d, want 10", len(got))
	}
	if got != "abc       " {
		t.Errorf("Pad(\"abc\", 10) = %q", got)
	}
}

func TestPad_Longer(t *testing.T) {
	got := Pad("abcdefghij", 5)
	if got != "abcde" {
		t.Errorf("Pad(\"abcdefghij\", 5) = %q, want \"abcde\"", got)
	}
}

func TestPad_WithAnsi(t *testing.T) {
	input := Green + "hi" + RST
	got := Pad(input, 5)
	// Should pad based on visible "hi" (2 chars) → 3 spaces appended
	visible := StripAnsi(got)
	visRunes := []rune(visible)
	if len(visRunes) != 5 {
		t.Errorf("visible length = %d, want 5 (got %q)", len(visRunes), visible)
	}
}

func TestPad_Exact(t *testing.T) {
	got := Pad("abcde", 5)
	if got != "abcde" {
		t.Errorf("Pad(\"abcde\", 5) = %q, want \"abcde\"", got)
	}
}

func TestTruncateAnsi_PlainText(t *testing.T) {
	got := TruncateAnsi("abcdefghij", 5)
	if got != "abcde" {
		t.Errorf("TruncateAnsi plain = %q, want %q", got, "abcde")
	}
}

func TestTruncateAnsi_WithAnsi(t *testing.T) {
	input := Green + "abcdefghij" + RST
	got := TruncateAnsi(input, 5)
	visible := StripAnsi(got)
	if visible != "abcde" {
		t.Errorf("TruncateAnsi visible = %q, want %q", visible, "abcde")
	}
	// Should preserve the leading ANSI code and append RST
	if got == "abcde" {
		t.Error("TruncateAnsi should preserve ANSI codes, got plain text")
	}
}

func TestTruncateAnsi_MixedAnsi(t *testing.T) {
	// "ab" in green, then "cd" in red, then "ef" plain — truncate to 4
	input := Green + "ab" + RST + Red + "cd" + RST + "ef"
	got := TruncateAnsi(input, 4)
	visible := StripAnsi(got)
	if visible != "abcd" {
		t.Errorf("TruncateAnsi mixed visible = %q, want %q", visible, "abcd")
	}
}

func TestTruncateAnsi_ZeroWidth(t *testing.T) {
	got := TruncateAnsi("hello", 0)
	if got != "" {
		t.Errorf("TruncateAnsi zero = %q, want empty", got)
	}
}

func TestTruncateAnsi_AnsiOnly(t *testing.T) {
	input := Green + RST
	got := TruncateAnsi(input, 5)
	// No visible chars to truncate — returns the ANSI codes as-is
	visible := StripAnsi(got)
	if visible != "" {
		t.Errorf("TruncateAnsi ansi-only visible = %q, want empty", visible)
	}
}

func TestTruncateAnsi_NoTruncation(t *testing.T) {
	input := Green + "hi" + RST
	got := TruncateAnsi(input, 10)
	// No truncation needed — should return original unchanged
	if got != input {
		t.Errorf("TruncateAnsi no-trunc = %q, want %q", got, input)
	}
}

func TestTruncateAnsi_PlainNoRST(t *testing.T) {
	// Plain text truncation should NOT append RST
	got := TruncateAnsi("hello world", 5)
	if got != "hello" {
		t.Errorf("TruncateAnsi plain no-RST = %q, want %q", got, "hello")
	}
}

func TestVisibleWidth_Plain(t *testing.T) {
	if got := VisibleWidth("hello"); got != 5 {
		t.Errorf("VisibleWidth plain = %d, want 5", got)
	}
}

func TestVisibleWidth_WithAnsi(t *testing.T) {
	input := Green + Bold + "hi" + RST
	if got := VisibleWidth(input); got != 2 {
		t.Errorf("VisibleWidth ansi = %d, want 2", got)
	}
}

func TestVisibleWidth_Empty(t *testing.T) {
	if got := VisibleWidth(""); got != 0 {
		t.Errorf("VisibleWidth empty = %d, want 0", got)
	}
}

func TestVisibleWidth_AnsiOnly(t *testing.T) {
	if got := VisibleWidth(Green + RST); got != 0 {
		t.Errorf("VisibleWidth ansi-only = %d, want 0", got)
	}
}

func TestHLine(t *testing.T) {
	got := HLine('─', 5)
	want := "─────"
	if got != want {
		t.Errorf("HLine('─', 5) = %q, want %q", got, want)
	}
}

func TestHLine_Zero(t *testing.T) {
	got := HLine('═', 0)
	if got != "" {
		t.Errorf("HLine('═', 0) = %q, want empty", got)
	}
}

func TestClearFrame(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"single line", "hello\n", "hello\033[K\n"},
		{"multi line", "a\nb\nc\n", "a\033[K\nb\033[K\nc\033[K\n"},
		{"no newline", "hello", "hello"},
		{"empty", "", ""},
		{"with ansi", Green + "hi" + RST + "\n", Green + "hi" + RST + "\033[K\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ClearFrame(tt.input)
			if got != tt.want {
				t.Errorf("ClearFrame(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}
