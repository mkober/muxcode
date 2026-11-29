package bus

import (
	"sort"
	"strings"
	"testing"
)

// MUX-151 Phase 2: CellWidth's classes — zero-width, wide, narrow and
// ambiguous (one cell, the user's decision of 2026-11-24).
func TestCellWidth(t *testing.T) {
	for _, c := range []struct {
		name string
		r    rune
		want int
	}{
		{"ASCII letter", 'a', 1},
		{"Latin-1 é", 'é', 1},
		{"tab (C0 control)", '\t', 0},
		{"C1 control", 0x85, 0},
		{"combining acute (Mn)", 0x0301, 0},
		{"enclosing circle (Me)", 0x20DD, 0},
		{"zero-width joiner", 0x200D, 0},
		{"zero-width non-joiner", 0x200C, 0},
		{"variation selector 16", 0xFE0F, 0},
		{"CJK ideograph", '漢', 2},
		{"Hiragana", 'あ', 2},
		{"Katakana", 'ア', 2},
		{"Hangul syllable", '한', 2},
		{"Hangul Jamo", 0x1100, 2},
		{"fullwidth A", 'Ａ', 2},
		{"emoji grinning face", '😀', 2},
		{"emoji rocket", '🚀', 2},
		{"CJK extension B", 0x20000, 2},
		{"box drawing ─ (ambiguous)", '─', 1},
		{"ellipsis … (ambiguous)", '…', 1},
		{"Greek alpha (ambiguous)", 'α', 1},
		{"Cyrillic ж (ambiguous)", 'ж', 1},
		{"check mark ✓", '✓', 1},
		{"after the last wide range", 0x40000, 1},
		// MUX-151 review: the hand-copied table missed these, or made them wide.
		{"Ideographic symbols 16FF0", 0x16FF0, 2},
		{"Khitan small script 18B00", 0x18B00, 2},
		{"Khitan last 18CD5", 0x18CD5, 2},
		{"gap after Khitan 18CD6", 0x18CD6, 1},
		{"Tangut supplement 18D00", 0x18D00, 2},
		{"Tangut supplement last 18D08", 0x18D08, 2},
		{"Kana Extended-B 1AFF0", 0x1AFF0, 2},
		{"Kana Extended-B gap 1AFF4", 0x1AFF4, 1},
		{"Kana Extended-B 1AFFD", 0x1AFFD, 2},
		{"circled number 3248 (ambiguous)", 0x3248, 1},
		{"circled number 324F (ambiguous)", 0x324F, 1},
		{"before the ambiguous run 3247", 0x3247, 2},
		{"after the ambiguous run 3250", 0x3250, 2},
		{"unassigned kana 3097", 0x3097, 1},
		{"fullwidth block start FF00 (unassigned)", 0xFF00, 1},
	} {
		if got := CellWidth(c.r); got != c.want {
			t.Errorf("%s (U+%04X): CellWidth = %d, want %d", c.name, c.r, got, c.want)
		}
	}
}

// DisplayWidth strips ANSI and sums cells over mixed content. Negative
// control: every printable ASCII string measures exactly its length, so no
// ASCII frame shifts by a column.
func TestDisplayWidth(t *testing.T) {
	for _, c := range []struct {
		name, s string
		want    int
	}{
		{"twenty CJK", strings.Repeat("漢", 20), 40},
		{"mixed ASCII and CJK", "proj-项目", 9},
		{"emoji in a title", "Ship it 🚀 now", 14},
		{"ANSI around CJK", "\x1b[32m漢字\x1b[0m", 4},
		{"combining sequence", "é", 1},
		{"box rule", strings.Repeat("─", 10), 10},
		{"empty", "", 0},
	} {
		if got := DisplayWidth(c.s); got != c.want {
			t.Errorf("%s: DisplayWidth(%q) = %d, want %d", c.name, c.s, got, c.want)
		}
	}
	var ascii strings.Builder
	for r := rune(0x20); r <= 0x7E; r++ {
		ascii.WriteRune(r)
	}
	if got := DisplayWidth(ascii.String()); got != ascii.Len() {
		t.Errorf("control: printable ASCII measures %d, want len %d", got, ascii.Len())
	}
}

// The binary search needs wideRanges sorted, non-overlapping and well-formed.
func TestWideRangesSorted(t *testing.T) {
	if !sort.SliceIsSorted(wideRanges, func(i, j int) bool { return wideRanges[i][0] < wideRanges[j][0] }) {
		t.Fatal("wideRanges is not sorted")
	}
	for i, rg := range wideRanges {
		if rg[0] > rg[1] {
			t.Errorf("range %d %X–%X is inverted", i, rg[0], rg[1])
		}
		if i > 0 && rg[0] <= wideRanges[i-1][1] {
			t.Errorf("range %d %X overlaps the one before it", i, rg[0])
		}
	}
}
