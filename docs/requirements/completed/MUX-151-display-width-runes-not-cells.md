# MUX-151: Display Width Is Measured in Runes, Not Terminal Cells

**Tracking:** [mkober/muxcode#118](https://github.com/mkober/muxcode/issues/118)

Every width calculation in the tree counts runes and assumes one rune renders in one terminal
cell. Wide characters — CJK, most emoji — occupy **two** cells, so any string containing them is
measured at half its rendered width and overflows the surface it was fitted to. Review's concrete
case: twenty CJK characters at budget 20 are returned unchanged and occupy 40 columns.

Raised twice by the review agent as a should-fix during the New Session banner restyle on
2026-09-08 (branch `MUX-144-wait-human-gate-openable-by-any-agent`), and **deferred here
deliberately rather than patched** — see *Why it was deferred*. Filed by plan from edit's handoff;
the three sites below were re-verified against the tree at filing.

## Context

### Confirmed sites

| Site | Code | Verified |
|------|------|----------|
| `VisibleWidth` — the shared definition | `tui/styles.go:117` (`:104` at filing) — `return len([]rune(StripAnsi(s)))` | Yes; re-read 2026-11-24 |
| Popup auto-fit measurers | `bus/measure.go:40` — `utf8.RuneCountInString(StripANSI(ln))` in `MeasureLines`, which `MeasureText` and the per-popup measurers build on | Yes |
| `fitPath` — the site review flagged | `cmd/launcher.go:189` — `r := []rune(s)` then a rune-sliced suffix `"…" + string(r[len(r)-(w-1):])` | Yes — uncommitted at filing, since committed; re-read 2026-11-24 |

`VisibleWidth` is the base the other helpers stand on — `Pad` (`tui/styles.go:45`), `TruncateAnsi`
(`:66`), `wrapPlain` (`tui/prompt.go:453`), `padVisible` (`:478`) — so the error is **systemic**, not
local to any one frame. Phase 1 confirms the inheritance per helper rather than taking it on trust.

### Why it was deferred, not fixed in place

1. **A local fix moves the overflow rather than removing it.** Making `fitPath` cell-accurate while
   the frame math around it and the popup measurer that sizes the surface stay rune-based only
   relocates the miscount. The fix is meaningful only when applied at `VisibleWidth` **and** the
   measurers together.
2. **Stdlib-only.** Both Go modules have no external dependencies (a hard rule in `CLAUDE.md`), so
   `runewidth` / `x/text` are unavailable and a hand-rolled East Asian Width table is needed. That
   is a real piece of work with its own correctness surface, not a line change.
3. **Scope.** It surfaced during a banner restyle. Folding a tree-wide width change into that diff
   would have made the diff unreviewable.

### Severity

**Low in practice** for this user base — paths, session names, branches, spec titles and labels are
ASCII today, and no live incident has been observed. It is a **latent correctness gap** that bites
the first time any of those carries a wide character. Ranked accordingly; not urgent.

### Relationship to existing rules and specs

| Reference | Relation |
|-----------|----------|
| [`docs/tui-style.md`](../../tui-style.md) rule 2, *Clamp to the pane; fall back rather than overflow* | This defect is that rule failing silently: a renderer honors `width` and still overflows because its ruler is wrong |
| [`docs/tui-style.md`](../../tui-style.md) rule 4, *Measurers read content, never run the command* | The measurers are correctly content-driven and still mis-size, for the same reason |
| [`MUX-107`](../backlog/MUX-107-tui-component-kit.md) | A shared component kit is the natural home for the one width function; if MUX-107 lands first, this work goes into the kit rather than beside it |
| [`MUX-031`](./MUX-031-graph-run-tui.md) | Established the clamp-to-pane discipline this defect undermines |

## Decisions (user, 2026-11-24)

Relayed by edit; this spec was parked on its two open decisions and is unparked by them.

| Question | Decision |
|----------|----------|
| Ambiguous-width characters (East Asian Width `A` — box drawing, some Greek/Cyrillic, `…`) | **1 cell** |
| Where the table lives | **In `bus`, with `tui` delegating.** If [`MUX-107`](../backlog/MUX-107-tui-component-kit.md) lands later it may move into the kit then |
| Before building | **Check `tui/frame_writer.go` first** |

**`tui/frame_writer.go`, read 2026-11-24.** It already carries width data of its own:
`narrowRanges` (`:170`, "Unicode 15 East Asian Width and category data") and `narrowRune` (`:178`),
a conservative allow-list of code points *surely* one cell wide, used by `tokenLen`/`rowChange` to
decide whether a row can be repainted from a column or must be rewritten whole. It is not a width
function — anything outside the list is "uncertain" and costs a full-row rewrite, never a wrong
column — and it lives in `tui`, where `bus/measure.go` cannot reach it. So it does not remove this
spec's work, but it is a second table about the same question, and the two must not disagree: a
rune `narrowRune` calls surely-one-cell must measure 1 in the new primitive. Phase 2 pins that
with a test, and decides whether `narrowRune` is then derived from the `bus` table or kept as its
own list beside the pin. Its list includes ambiguous-width ranges (box drawing `2500–257F` sits
inside `2460–25FC`), which already assumes the 1-cell answer decided above.

## Requirements

### Acceptance criteria

- [x] A **single** width function measures terminal cells, with wide ranges handled, and
  `VisibleWidth` becomes that function or delegates to it
- [x] `bus/measure.go` popup measurers use the same definition, so a popup sized to content stays
  sized to content with wide characters present
- [x] `fitPath`, `Pad`, `TruncateAnsi`, `padVisible` and `wrapPlain` inherit it rather than each
  counting for themselves
- [x] Ambiguous-width (`A`) characters measure 1 cell, and the frames that use `─` and `…` in
  width math do not shift
- [x] `tui/frame_writer.go`'s `narrowRune` and the new primitive agree: every rune it accepts
  measures 1
- [x] No external dependency is introduced
- [x] **Negative control:** ASCII strings measure exactly as they do today, so no existing frame
  shifts by a column
- [x] A fixture frame containing CJK and emoji renders within its declared width, with an ASCII
  control proving the assertion is not vacuous

### Technical approach

Hand-roll the width table in one place (`tui/styles.go` or a new `tui/width.go`), stdlib only:

- Zero-width: combining marks (`unicode.Mn`, `unicode.Me`), zero-width joiner/non-joiner, variation
  selectors, and C0/C1 controls — measure 0
- Wide (2 cells): the East Asian Width `W` and `F` ranges — Hangul Jamo, CJK Unified Ideographs and
  extensions, Hiragana/Katakana, fullwidth forms, and the emoji presentation blocks. A range table
  in source, with the Unicode version it was generated from recorded in a comment
- Everything else, ambiguous-width (`A`) included: 1 cell (decided 2026-11-24)

`VisibleWidth` becomes `sum over runes of cellWidth(r)` after `StripAnsi`. `bus/measure.go` cannot
import `tui` (dependency direction: `tui` imports `bus`), so the cell-width primitive lives in `bus`
(next to `StripANSI`, which `measure.go` already uses) and `tui` delegates to it — one table, two
callers.

Truncation and suffix-fitting helpers (`TruncateAnsi`, `fitPath`) must cut on **cell** budget, not
rune count, and must not split a wide rune across the boundary — when the budget lands mid-cell,
fit one cell short.

### Key files

| File | Relevance |
|------|-----------|
| `tools/muxcode/tui/styles.go` | `VisibleWidth` (`:117`), `Pad`, `TruncateAnsi` |
| `tools/muxcode/tui/frame_writer.go` | `narrowRanges` (`:170`), `narrowRune` (`:178`) — the existing surely-one-cell list the new table must agree with |
| `tools/muxcode/tui/prompt.go` | `wrapPlain` (`:453`), `padVisible` (`:478`) |
| `tools/muxcode/bus/measure.go` | `MeasureText` (`:30`), `MeasureLines` (`:40`) and the per-popup measurers |
| `tools/muxcode/cmd/launcher.go` | `fitPath` (`:189`) |
| `docs/tui-style.md` | Rules 2 and 4 — add the cell-width rule once this lands |

## Implementation

### Phase 1: Pin the miscount

- [x] Unit test: `VisibleWidth` of twenty CJK characters returns 40 (fails today with 20) — pinned
  as a characterization test asserting today's 20, inverted in Phase 3 (see Findings)
- [x] Unit test: `MeasureLines` of a CJK line returns its cell width (fails today) — pinned the
  same way, today's 8 for 16 cells
- [x] Unit test: `fitPath` of a CJK path at budget 20 returns a string whose cell width is ≤ 20
  (fails today) — pinned the same way, today's 20 runes over 20 cells
- [x] Confirm per helper that `Pad`, `TruncateAnsi`, `padVisible`, `wrapPlain` route through
  `VisibleWidth`, and record any that count on their own — four count on their own (see Findings)

### Phase 2: One cell-width primitive

- [x] Add the range table and `CellWidth(r rune) int` in `bus`, with the Unicode version recorded
- [x] Add `bus.DisplayWidth(s string) int` = strip ANSI, sum cell widths
- [x] Unit tests: zero-width, wide, narrow, ambiguous (1 cell) and mixed strings; ASCII negative
  control measures identically to `len`
- [x] Unit test: every rune in `tui`'s `narrowRanges` measures 1 in `bus.CellWidth`; record whether
  `narrowRune` is then derived from the `bus` table or kept as its own list — kept as its own list
  (see Findings for Phase 2)

### Phase 3: Route every site through it

- [x] `tui.VisibleWidth` delegates to `bus.DisplayWidth`
- [x] `bus/measure.go` measurers use `bus.DisplayWidth`
- [x] `TruncateAnsi` and `fitPath` cut on cell budget and never split a wide rune
- [x] `Pad`, `padVisible`, `wrapPlain` verified to inherit (Phase 1's list)
- [x] `tui/prompt.go`'s five rune counts measure cells — `renderInputLines` (`:212`, `:218`,
  `:248`), `renderInputCursor` (`:490`), `PromptFooterStatus` (`:523`) — or each is recorded as
  indexing by rune, not measuring width (added 2026-11-28, edit's call) — three measure cells;
  `:218` and `:490` are cursor indices
- [x] Correct the `launcher_test.go` characterization comment: the fixture overflows to 34 cells,
  not 39 (added 2026-11-28, edit's call; review's nit) — done with the Phase 2 fix
- [x] Negative control: the existing golden/`--render-once` frames are byte-identical for ASCII
  content — moved to Phase 4's negative control on edit's call (2026-11-28), then shown by a pin:
  eight graph TUI frames byte-identical across builds (see Findings). Phase 4's control stays
  open until the committed script carries the comparison

### Phase 4: Integration test

- [x] Create `scripts/test-display-width.sh` — `--render-once` fixture frames through the real
  binary, no live session needed
- [x] Test: a launcher frame whose project path contains CJK renders every line within the declared
  width (`StripAnsi` + cell count per line ≤ width) — the real `launchBanner` through a scratch
  driver; it has no render-once seam
- [x] Test: a popup measured over CJK content is sized to its cell width, not its rune count
- [x] Test: an emoji-bearing spec title in the graph launch frame stays within width — the real
  `RenderSpecConfirmFrameH` through a scratch driver
- [x] **Negative control:** the same frames with ASCII content are byte-identical to today's
  output — a before-and-after comparison across builds: the frames rendered by a binary built from
  the commit before this change against the tree's, byte for byte. Carries Phase 3's negative
  control (moved here 2026-11-28, edit's call); tests passing is not this comparison
- [x] Test: the exhaustive table audit — every code point `bus.CellWidth` calls 2 equals
  `python3`'s `unicodedata` W/F set at 15.0.0, less the zero-width classes; skipped with a printed
  reason when `python3` is absent or carries another Unicode version, and counted outside the
  floor so a skip is neither a pass nor a failure (added 2026-11-28, edit's call)
- [x] Coverage floor so a skipped section cannot report green — floor 22 over sections A–F
- [x] Run the script and verify all checks pass — 23 passed, 0 failed
- [x] Add the cell-width rule to `docs/tui-style.md` — rule 10 and a checklist line

## Out of scope

- Grapheme clustering (a flag emoji is two runes rendering as one 2-cell glyph; a ZWJ family is
  several). Cell-summing over runes gets these slightly wrong in the *over*-estimating direction,
  which fits rather than overflows. Acceptable for a first pass; record if it proves otherwise.
- Terminal capability detection. The table is static.
- **Fixed-width format slots and rune-length caps on ASCII-only fields** (2026-11-28, edit's call
  under the user's standing autonomy for the run — not a user decision; the user may overrule).
  They pad role names, node ids and fixed vocabularies, ASCII by construction today, and stay
  rune-padded: the `%-Ns` slots in `tui/graph.go` (`:658`, `:1172`, `:1681`, `:1754`, `:1773`,
  `:1883`, `:1965` as of this change), those in `tui/remote.go` and `tui/provider_select.go`, and
  the snippet caps in `tui/agents.go:78` and `tui/messages.go:52`. The same miscount would return
  the day one of those fields carries a wide character; no follow-up spec is filed for it.

## Findings for Phase 1

Recorded 2026-11-28 from the worker's report, checked by plan against the tests, the pin log and
the source.

**How the miscount is pinned.** A test asserting the true width would fail and break the suite
until Phase 3, so each Phase 1 test is a characterization test: it asserts today's wrong value,
passes on the tree, and its failure message says "Phase 3 landed: invert this". Phase 3 must invert
all three, not delete them.

| Test | Asserts today | True value |
|------|---------------|------------|
| `tui/styles_test.go` `TestVisibleWidth_CountsRunesNotCells_Characterization` | `VisibleWidth` of 20 CJK = 20 | 40 cells |
| `bus/measure_test.go` `TestMeasureLines_CountsRunesNotCells_Characterization` | `MeasureLines` of an 8-CJK line = 8 | 16 cells |
| `cmd/launcher_test.go` `TestFitPath_CJKOverflows_Characterization` | `fitPath` of a 22-rune CJK path at budget 20 = 20 runes | 34 cells in the pin's run, budget 20 |

The `fitPath` test measures with `cjkTestCells`, a test-only oracle (CJK Unified Ideographs 2
cells, everything else 1) that is independent of the code under test and valid for these fixtures
only. Each test carries an ASCII control.

**Evidence.** `/tmp/mux151-pin.sh`, run agent task `1795851181-spawn-a5769f4f-278326e6`: 8 passed,
0 failed — vet clean on `tui`, `bus` and `cmd`; the three characterization tests and the existing
`TestFitPathKeepsTail` pass on the tree; the spec's true expectations (40, 16, ≤ 20 cells), added
to a scratch copy, all fail there (`/tmp/mux151-expect.log`).

**Verified 2026-11-28.** `./test.sh` ran after the last test edit (log
`/tmp/muxcode-test-logs/20261128-023453-2950/`): 0 failures, with `bus`, `cmd` and `tui` uncached
and all three characterization tests passing. Review: 0 must-fix, 0 should-fix, 1 nit — the
`launcher_test.go` comment says the fixture overflows to 39 cells where it returns 34. The comment
is the worker's to correct; the table above carries 34.

**Which helpers route through `VisibleWidth`.**

| Helper | Measures with | Cuts with |
|--------|---------------|-----------|
| `Pad` (`tui/styles.go`) | `VisibleWidth` | `TruncateAnsi` |
| `padVisible` (`tui/prompt.go`) | `VisibleWidth` | `TruncateAnsi` |
| `TruncateAnsi` (`tui/styles.go`) | counts on its own, one per rune (`visible++`) | — |
| `wrapPlain` (`tui/prompt.go`) | counts on its own, rune slices | — |
| `fitPath` (`cmd/launcher.go`) | counts on its own, rune slices | — |
| `MeasureLines` (`bus/measure.go`) | counts on its own, `utf8.RuneCountInString` | — |

So delegating `VisibleWidth` alone fixes only the measuring half of `Pad` and `padVisible`. Their
cut, and `TruncateAnsi`, `wrapPlain`, `fitPath` and `MeasureLines`, each need their own change in
Phase 3. This corrects the Context section's claim that `TruncateAnsi` and `wrapPlain` stand on
`VisibleWidth`.

**Sites outside the spec's list** (seen by plan in `tui/prompt.go`, not in the worker's report):
`len([]rune(…))` on the prompt prefix (`:212`, `:248`), the input (`:218`, `:490`) and the footer
status (`:523`).

**Edit's call, 2026-11-28 — not a user decision.** Under the user's standing autonomy for this
run, edit put those five sites in Phase 3's scope (same defect, same shared width helper) and had
the fix correct the comment nit; both are added as Phase 3 steps, taking the spec from 29 to 31
items. No acceptance criterion names `tui/prompt.go`; the user may overrule either addition.
`:490` indexes the cursor by rune and may not be a width at all, which the step allows for.

## Findings for Phase 2

Recorded 2026-11-28 from the worker's report, checked by plan against `bus/width.go`, its tests
and the pin log.

**What was built** (`tools/muxcode/bus/width.go`, new):

| Piece | Behaviour |
|-------|-----------|
| `wideRanges` | 92 sorted ranges, hand-transcribed from Unicode 15.0's East Asian Width `W` and `F`, coalesced where adjacent; the version is in the comment. Ambiguous (`A`) is left out on purpose, so it measures 1 |
| `CellWidth(r)` | 0 for C0/C1 controls, `Mn`/`Me` combining marks, U+200B–200F and the variation selectors (FE00–FE0F, E0100–E01EF); 2 for `wideRanges` by binary search; 1 otherwise |
| `DisplayWidth(s)` | `StripANSI`, then the sum of `CellWidth` |

It measures runes, not graphemes, as *Out of scope* allows. Nothing routes through it yet; the
Phase 1 characterization tests still hold.

**Tests.** `bus/width_test.go`: `TestCellWidth` (24 cases across zero-width, wide, narrow and
ambiguous — box drawing, `…`, Greek and Cyrillic all 1), `TestDisplayWidth` (twenty CJK = 40,
mixed, emoji, ANSI stripped, combining, and the control that all printable ASCII measures exactly
`len`), `TestWideRangesSorted` (the binary search's precondition).
`tui/frame_writer_test.go` `TestNarrowRunesMeasureOneCell`: every rune in `narrowRanges` measures
1, with a guard that at least 1000 runes were checked.

**Decision (step 4, the worker's).** `narrowRune` stays its own list beside the pin, not derived
from the `bus` table: it is a deliberately narrower allow-list of what is certain for the repaint
path, and deriving it from the full table would widen what that path trusts.

**Evidence.** `/tmp/mux151-p2-pin.sh`, run agent task `1795851537-spawn-a5769f4f-8071168c`: 9
passed, 0 failed. Two mutants caught — a `CellWidth` that never returns 2 fails `TestCellWidth`;
`narrowRanges` widened to U+25FE fails the agreement test at U+25FD.

**The table does not match Unicode 15.0 — found by plan.** Compared code point by code point
against Python's `unicodedata` (version 15.0.0), over assigned code points:

| Range | Unicode 15.0 | Table says | Effect |
|-------|--------------|------------|--------|
| U+16FF0–16FF1 | Wide | 1 cell | Under-measures — overflows |
| U+18B00–18CD5 (Khitan Small Script) | Wide | 1 cell | Under-measures — overflows |
| U+18D00–18D08 (Tangut Supplement) | Wide | 1 cell | Under-measures — overflows |
| U+1AFF0–1AFF3, 1AFF5–1AFFB, 1AFFD–1AFFE (Kana Extended-B) | Wide | 1 cell | Under-measures — overflows |
| U+3248–324F (circled numbers on black square) | Ambiguous | 2 cells | Contradicts the 1-cell decision; over-measures |

These are rare scripts and no test names them, so every test above passes with the gaps in. The
first two steps of Phase 2 stay open on this, and on the full suite and review not having run on
the new code yet. A test that walks every code point against a second source would have caught
it; the stdlib has no East Asian Width data, so the fix is a corrected table plus named cases.
Review raised the same as a must-fix.

**Fixed 2026-11-28.** `wideRanges` is now generated, not transcribed: every code point whose
`east_asian_width` is `W` or `F` in Python 3.12's `unicodedata` 15.0.0, adjacent ones coalesced —
121 ranges. Its comment records the version, the regeneration rule and why the hand-copied table
was dropped. The six missing ranges are in, U+3248–324F is back to 1 cell, and unassigned code
points the old coalescing had swept in (U+3097–3098, U+FF00 and others) are out. This supersedes
the "92 ranges, hand-transcribed" row above. `TestCellWidth` gains 15 named boundary and gap cases
over those ranges.

- **Worker's audit** (`/tmp/mux151-p2fix-pin.sh`, run agent task
  `1795851908-spawn-a5769f4f-8162bb85`): 7 passed, 0 failed. Every code point Go's `CellWidth`
  calls 2 equals Python's W/F set less the code's own zero-width classes — 182,509 code points.
  Control: re-widening U+3248–324F makes the audit differ and `TestCellWidth` names it.
- **Plan's re-check**, independent of that script, parsing the table from source: 182,516 code
  points in the table, 182,516 in Python's W/F set, none missing, none extra, sorted. The
  difference of 7 from the worker's figure is the wide code points `CellWidth` returns 0 for
  first (combining marks inside wide blocks).
- **Limit.** The audit is a pin script, not a committed test: the suite cannot re-derive the
  table, since the stdlib has no such data. A later hand edit to the table is caught only by the
  named cases.
- **Edit's call, 2026-11-28 — not a user decision.** On that limit, edit had the audit folded
  into Phase 4's integration script so it is committed rather than a `/tmp` pin, skipping with a
  note where `python3` lacks Unicode 15.0.0. Added as a Phase 4 step (the spec goes from 31 to 32
  items). Plan's wording keeps the skip outside the coverage floor, as `test-harness-startup`
  does for its model section, so a machine with a newer Python reports the skip rather than a
  green it did not earn. The user may overrule.

The comment nit is fixed with it: the `fitPath` characterization comment now says 34 cells.

**Verified 2026-11-28.** `./test.sh` ran 02:46–02:48, after the last code edit at 02:44 (log
`/tmp/muxcode-test-logs/20261128-024654-19693/`): 0 failures, `bus`, `cmd` and `tui` uncached, the
four new tests passing. Review of the corrected code: 0 must-fix, 0 should-fix, 0 nits, static
review only. All four Phase 2 steps are ticked. No acceptance criterion is met by Phase 2 alone —
nothing routes through the primitive until Phase 3.

## Findings for Phase 3

Recorded 2026-11-28 from the worker's report, checked by plan against the diff, the pin log and
the review file (`/tmp/muxcode-review-1795852622.txt`). No Phase 3 step is ticked yet beyond the
comment fix: all are code, and the suite and review have not run on the corrected tree.

**What was routed through `bus.DisplayWidth` / `bus.CellWidth`.**

| Site | Change |
|------|--------|
| `tui.VisibleWidth` | Is `bus.DisplayWidth` |
| `bus/measure.go` `MeasureLines` | Uses `DisplayWidth`; the `unicode/utf8` import is gone |
| `TruncateAnsi` | Cuts on cells, never splits a wide rune; a zero-width mark at the budget is kept, a control character past it ends the cut |
| `Pad` | Pads the cell a dropped wide rune leaves, so the result is exactly `width` |
| `padVisible` | Is `Pad` (review must-fix: it under-padded a wide cut) |
| `wrapPlain` | Wraps on cells through a new `cellFit`, one pass per line (review should-fix) |
| `fitPath` | Keeps the tail that fits in cells beside the `…` |
| `tui/prompt.go` | Input wrap advances by `CellWidth`; prefix and status widths use `VisibleWidth` (`:212`, `:248`, `:523`). `:218` and `:490` index the cursor by rune and are kept — not widths |
| `tui/graph.go` | `clampCol` and `clampLaunchedBy` use `VisibleWidth`/`TruncateAnsi`; the run list's ID, template and launched-by cells are padded with `Pad`, not `%-40s`/`%-28s`/`%-*s` (review must-fix) |

**Tests.** The three Phase 1 characterizations are inverted: `TestVisibleWidth_MeasuresCells`
(40), `TestMeasureLines_MeasuresCells` (16), `TestFitPath_FitsCells` (budgets 20 and 21, tail
kept, ASCII control equal to the old rune fit). New: `TestTruncateAnsi_CutsOnCells`,
`TestTruncateAnsi_KeepsZeroWidthMarksAtBudget`, `TestPadVisible_FillsWideCuts`,
`TestWrapPlain_WrapsOnCells`, `TestRunListColumnsAlignInCells`.

**Review of the first cut** — 3 must-fix, 1 should-fix, all reported fixed: `padVisible` returned
a short cell on a wide cut; `TruncateAnsi` dropped a combining mark at an exact budget; the run
list clamped in cells but padded in runes; `wrapPlain` rescanned the paragraph per line.

**Evidence.** `/tmp/mux151-p3-pin.sh`, run agent task `1795852801-spawn-a5769f4f-fa33b3c3`: 18
passed, 0 failed — vet, the whole `tui`, `bus` and `cmd` packages, the eight tests, and six
mutants each failing its test (`visiblewidth-runes`, `truncate-runes`, `measure-runes`,
`fitpath-runes`, `padvisible-truncate`, `drop-zero-width`). Not mutated: `wrapPlain`, the prompt
input wrap, and the run-list `Pad` slots.

**Behaviour changes beyond CJK** — the first two from the report, the last two found by plan:

- `VisibleWidth` now strips every CSI escape (`bus.StripANSI`), where `tui.StripAnsi` took only
  colour codes: a string carrying a cursor or clear code measures narrower.
- An existing test fixture had to change: `provider_select_wrap_test.go` used a wide check mark,
  now 2 cells, and was moved to the one-cell U+2713.
- **Production output holds wide glyphs, so some real frames now measure differently.** `⚡`
  (U+26A1) in `tui/remote.go:553`; `✅`, `❌` and `🔄` in `bus` health and diagnose text
  (`agent_health.go`, `health.go`, `diagnose.go`, `codex_events.go`). Each measured 1 and now
  measures 2 — the correct value — so any padding or popup sizing over them moves by a cell.
  No test or pin names these frames.
- **Control characters measure 0 where they measured 1.** `VisibleWidth("a\tb")` was 3 and is
  2. A tab renders to neither, so neither is right; nothing shows a frame passes one in.

**Held open, and what closes each.**

- *Negative control: frames byte-identical for ASCII content.* The evidence offered is that the
  existing package tests pass, relabelled "ASCII frames unchanged". That shows no asserted frame
  moved; it is not a before-and-after comparison of `--render-once` output, which is what the
  step says. Closes on such a comparison (a build of `HEAD` against the tree), or on Phase 4's
  own byte-identical control once it runs.
- *Every other step* closes when `./test.sh` has run after the last code edit and review of the
  corrected tree is clean.

**Verified 2026-11-28.** `./test.sh` ran 03:04–03:06, after the last code edit at 02:59 (log
`/tmp/muxcode-test-logs/20261128-030436-94622/`): 0 failures, every package uncached, the eight
tests above passing. Review of the corrected tree: 0 must-fix, 0 should-fix, 0 nits, static only;
it also notes the ASCII before-and-after comparison is still open. Ticked: six of Phase 3's seven
steps, and five criteria — the single width function, the measurers, the helpers, the
`narrowRune` agreement, and no external dependency (`go.mod` unchanged, no `go.sum`). Open: the
ASCII negative control step, and three criteria — ambiguous-width frames not shifting, the ASCII
negative control, and the CJK/emoji fixture frame — all of which rest on Phase 4's frames.

**Left as is by the worker**, for Phase 4 or a follow-up: other `%-Ns` slots in `tui/graph.go`
(`:658`, `:1172`, `:1681`, `:1754`, `:1773`, `:1883`, `:1965`), `tui/remote.go` and
`tui/provider_select.go`, and rune-length snippet caps in `tui/agents.go:78` and
`tui/messages.go:52`. They pad role names, node ids and fixed vocabularies — ASCII by
construction today. This is the same latent shape the spec was filed for, in sites the criteria
do not name.

**Edit's calls, 2026-11-28 — not user decisions.** (1) Those slots stay rune-padded and are out
of scope, listed by name under *Out of scope*. (2) Phase 3's ASCII negative control moves into
Phase 4's integration script, since a frame diff across builds is integration work: the Phase 3
box is ticked as moved, not done, and Phase 4's existing negative control is reworded to require
the cross-build comparison rather than a second step being added beside it. The user may
overrule either.

**The before-and-after comparison, run 2026-11-28.** `/tmp/mux151-frames.sh`, run agent task
`1795853340-spawn-a5769f4f-2a105590`: 11 passed, 0 failed.

| | |
|---|---|
| Before | A binary built from `HEAD` `85fc8ae`, the commit before this work, exported read-only by the commit agent (`git archive`) — checked by plan: it holds no `bus/width.go` |
| After | A binary built from the working tree |
| Fixture | A scratch bus with one ASCII graph run (`30-build-test-review`) |
| Frames | `graph ui --render-once` for the run list, the run's DAG view, the gate queue (`--gates`) and the Prompt surface (`--prompt`), each at width 80 and 160 — eight frames of 5, 10, 6 and 20 lines, all byte-identical |

Limits:

- Durations are replaced by a placeholder before comparing, since they tick between the two
  renders; nothing else is altered.
- `--render-once` exists only for the graph TUI surfaces. The launcher, provider-select, remote
  and restart frames have no such seam and are covered by their package tests alone, not by a
  byte comparison. `tui/remote.go` is also where the wide `⚡` sits.
- The pin has no control showing the comparison can fail — no frame known to differ was fed
  through it. Phase 4's CJK frames, which must differ between the two builds, would supply one.
- It is a `/tmp` pin; the committed form is Phase 4's negative control.

## Findings for Phase 4

Recorded 2026-11-28 from the worker's report, checked by plan against
`scripts/test-display-width.sh` and its run log (`/tmp/test-display-width.log`).

**The script.** Run agent task `1795854260-spawn-a5769f4f-33c88df7`, 03:24: 18 passed, 0 failed,
floor 18. It builds muxcode from the tree and a baseline from a copy whose `bus.CellWidth` never
returns 2, and measures cells with an independent counter (`python3.12` `unicodedata` 15.0.0),
never the code under test.

| Section | Checks | What it shows |
|---------|--------|---------------|
| Setup | 2 | Both builds; one ASCII run and one wide run seeded |
| A | 4 | A user template whose node ids carry CJK and emoji renders its DAG through `graph ui --render-once` with every node row within 60 (widest 54) and 100 (widest 73) |
| B | 2 | The real `launchBanner`, driven by a scratch test in a copy since it has no render-once seam, elides a CJK project path within widths 30 and 45 |
| C | 1 | `popup session-picker --dry-run` sizes a 30-character CJK project name exactly 30 cells wider than a 30-character ASCII one (93 against 63) |
| D | 5 | Negative control: ASCII run-list and DAG frames byte-identical to the baseline at 60 and 100, and the ASCII popup the same width |
| E | 4 | The comparison can fail: the CJK DAG differs between builds, and the baseline's DAG row (73 at width 60), banner (45 at 30) and popup (63, same as ASCII) reproduce the defect |

**A real gap the script found, fixed in this phase.** The DAG canvas wrote one rune per slot, so
a wide label took 2 cells but 1 slot and a node row reached 73 cells at width 60. `tui/graph.go`
now has a cell-aware `canvas.writeText` (a wide rune takes two slots, the second a
`wideContinuation` that `String` skips; zero-width runes skipped), layout widths through
`VisibleWidth`, and `clampLabel` cutting on cells. The Phase 3 pin re-ran after it (task
`1795853847`): 18 passed, 0 failed.

**Where the script departs from the spec's steps** — recorded, not yet accepted or refused:

- *The emoji-bearing spec title in the graph launch frame.* That frame has no render-once seam,
  so the emoji rides in the DAG view's node labels instead. The launch frame itself is untested.
- *The negative control's baseline.* The step, as reworded on edit's call, asks for a binary
  built from the commit before this change. The script's baseline is this tree with `CellWidth`
  never returning 2 — it keeps every other change of Phase 3 (all CSI stripped, controls at 0
  cells, the `Pad` and canvas logic). So section D shows ASCII frames do not depend on the wide
  table; it does not show they are unchanged from before the work. The worker's reason stands —
  a `HEAD` build stops meaning "before" once this ships — and the one-off `/tmp` pin of Phase 3
  did compare against `85fc8ae`, for eight graph frames.
- *The exhaustive table audit* (edit's call) is not in the script. The independent counter
  measures the fixtures' few characters; no section walks the table.
- *The skip.* The script exits 2 unless a binary named `python3.12` with Unicode 15.0.0 is on
  PATH, so the whole script — not only the audit — is skipped on a machine with any other
  Python. A skip is not green, but nothing then covers the frames.
- *The counter and the code disagree on one class.* The script's counter gives every `Cf`
  (format) character 0 cells; `CellWidth` gives 0 only to U+200B–200F and the variation
  selectors, so a soft hyphen or U+2060 measures 1 in the code and 0 in the oracle. No fixture
  carries one.

**Found by the worker, not fixed, pre-existing and true for ASCII too.** The run list's column
header row (138 cells) and the DAG summary row (about 69 cells) are never clamped to `--width`,
which breaks `docs/tui-style.md` rule 2 for any width under about 140. It is not a width
measurement and is outside this spec; the script prints it as a note and does not assert on it.
No defect spec is filed for it yet.

**Docs.** `docs/tui-style.md` gains rule 10 (width is terminal cells) and a checklist line,
written by plan. The worker added the script's entry to `CLAUDE.md`.

**Review of the first cut and the fixes, 2026-11-28** (`/tmp/muxcode-review-1795854553.txt`: 1
must-fix, 3 should-fix — the should-fixes were the departures above). The table of sections
above describes the first cut; this is what changed.

- *Must-fix: the new canvas dropped zero-width runes* — a node id `cafe` + U+0301 rendered as
  `cafe`. `canvas.writeText` now appends a zero-width rune to the preceding cell's `tail`,
  advancing nothing, after a wide rune too. `TestCanvasKeepsZeroWidthRunes` pins it, with a
  glyph written after each label still landing at cell 20 as the alignment control; a mutant
  dropping the tail fails it (run agent task `1795854831`). `fitOneLine`, the spec-confirm value
  cut, now cuts on cells too.
- *The audit* is section G: every code point `CellWidth` calls 2 equals Unicode 15.0.0's W/F
  set less `CellWidth`'s own zero-width classes — 182,509 code points. It runs on the first of
  `python3.12`, `python3.11`, `python3` whose `unicodedata` is 15.0.0; otherwise G alone prints
  a skip, and it sits outside the floor.
- *The skip.* The rest of the script needs any `python3`, not `python3.12`.
- *The counter* now uses `CellWidth`'s own zero-width rule, not all of `Cf`. It is therefore no
  longer independent of the code on which characters are zero-width — only on which are wide.
- *The baseline.* Section D builds the pinned pre-change commit `85fc8ae` by `git archive` and
  compares ASCII run-list and DAG frames byte for byte at 60 and 100, plus the popup width. The
  no-wide copy stays as section E's defect control. The header says to re-pin the baseline if a
  later graph-TUI change moves ASCII frames on purpose.
- *The emoji spec title* is section F: `RenderSpecConfirmFrameH`, the real launch confirm
  renderer, through a scratch driver with an emoji and CJK title at 40×14 and 72×14 — every line
  within width, at most 14 lines, the title marker kept, with an ASCII title as control.

**Result after the fixes.** Run agent task `1795854778-spawn-a5769f4f-d946f794`, 03:33: 23
passed, 0 failed — 22 in sections A–F against a floor of 22, plus G. The Phase 3 pin re-ran
(task `1795854831`): 18 passed, 0 failed.

**Plan's judgement of the departures.** All five are closed by what is now in the script; read
in the script and its log, not taken from the report. Limits that remain:

- Section D needs a git checkout whose history holds `85fc8ae`. In a shallow clone or a source
  tarball — what `muxcode upgrade` builds from — the archive fails and the script **fails**,
  it does not skip.
- The baseline is pinned, so a deliberate later change to an ASCII graph frame fails section D
  until someone re-pins it.
- Section D covers the graph run list, DAG and the popup width. The gate queue and Prompt
  surface, which the one-off `/tmp` pin of Phase 3 also compared, are not in the committed
  script; the launcher, provider-select, remote and restart frames have no byte comparison.
- Sections B and F reach real functions through scratch drivers, not through the binary.

**Verified 2026-11-28.** `./test.sh` ran 03:38–03:40, after the last code edit at 03:31 (log
`/tmp/muxcode-test-logs/20261128-033825-12239/`): 0 failures, `bus`, `cmd` and `tui` uncached,
`TestCanvasKeepsZeroWidthRunes` passing. The script's 23/0 run (03:33) postdates its last edit
(03:32). Review of the fixed tree: 0 must-fix, 0 should-fix, 0 nits, static only. Ticked: eight
of Phase 4's nine steps and the last three criteria, so all eight criteria are met.

**One step held open: Phase 4's negative control.** It says *the same frames* with ASCII
content are byte-identical to the pre-change build. Section D compares the graph run list, the
DAG and the popup width against `85fc8ae`. The other two frames this phase tests — the launcher
banner (B) and the launch confirm frame (F) — are not compared against the baseline: F's ASCII
title is checked for staying within width, and B has no ASCII case. Closes on B's and F's
scratch drivers also running against the baseline copy with ASCII input and comparing bytes, or
on a recorded call that the graph frames and popup are enough.

**Edit's call, 2026-11-28 — not a user decision.** Not enough as is: section D is to be
extended to compare the ASCII launcher banner and the ASCII launch confirm frame byte for byte
against `85fc8ae`, and the step ticks once the script carries that and passes.

**Section D extended; the negative control closed, 2026-11-28.** The banner and confirm scratch
drivers are now built before section B and copied into the baseline tree, so section D runs the
real `launchBanner` and `RenderSpecConfirmFrameH` in both and compares bytes (`cmp`, after a
non-empty and a marker check):

| Frame | Input | Sizes |
|-------|-------|-------|
| Launcher banner | A long ASCII project path | Widths 30 and 45 |
| Launch confirm frame | An ASCII spec title | 40×14 and 72×14 |

Section D is 9 checks (was 5) and the floor is 26 (was 22). Run agent task
`1795922889-spawn-840c948d-7901e48e`, 22:28, log `/tmp/test-display-width-run.log`: 27 passed, 0
failed — 26 in A–F, plus G. `./test.sh` ran 22:29–22:31, after the script's last edit at 22:28
and with no production file changed since 03:31 (log
`/tmp/muxcode-test-logs/20261128-222935-76606/`): 0 failures, nothing cached. Review
(`/tmp/muxcode-review-1795923088.txt`): 0 must-fix, 0 should-fix, 0 nits, static only.

One limit, read in the driver: the banner's session label is the fixed string `会话-session` in
both copies, so that frame is not ASCII throughout. The label is 14 cells and 12 runes, under
the budget at both widths by either count, so neither build cuts it and the comparison still
turns on the ASCII path alone. A width narrow enough to cut the label would make the two builds
differ for a reason that is not an ASCII regression.

## Status

**Complete** — closed out 2026-11-28 by `55-defect-backlog-loop` run 1795811929 at 32/32: 8
acceptance criteria and 24 phase steps, none open, none deferred. Two Phase 3 steps and one
Phase 4 step were added on edit's calls, recorded in the findings above; none is a user
decision. Unparked 2026-11-24 on the user's decisions above.

### What shipped

| Area | Behaviour |
|------|-----------|
| The primitive | `bus.CellWidth` and `bus.DisplayWidth` (`tools/muxcode/bus/width.go`): 2 cells for Unicode 15.0.0 Wide and Fullwidth, 0 for controls, combining marks, U+200B–200F and the variation selectors, 1 otherwise, ambiguous-width included. The table is generated, never hand-edited |
| The callers | `tui.VisibleWidth`, `Pad`, `TruncateAnsi`, `MeasureLines`, the wrap and prompt helpers, the launcher's `fitPath`, the run-list cells and the DAG canvas all count cells, and never split a wide character |
| The existing list | `narrowRune` stays its own list; a test pins that every rune it accepts measures 1 |
| The rule | `docs/tui-style.md` rule 10, *Width is terminal cells, never runes or bytes*, and a checklist line |
| The test | `scripts/test-display-width.sh`: 27 passed, 0 failed, floor 26, against the pinned pre-change commit `85fc8ae` and a rune-counting control build |

### Left as found

- The run list's column header row and the DAG summary row are never clamped to `--width`, for
  ASCII too. Pre-existing, outside this spec, no defect filed.
- The rune-padded `%-Ns` slots and snippet caps named under *Out of scope*.
- Section D of the script fails, not skips, in a checkout whose history lacks `85fc8ae`.

Filed 2026-09-08 from the review finding on the banner restyle, via edit's handoff.
