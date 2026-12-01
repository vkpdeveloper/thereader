package pdfextractor

import (
	"fmt"
	"strings"
	"testing"
)

// wordRow lays out words of one baseline the way an OCR layer does: one
// span per word, each with a trailing space.
func wordRow(prefix string, x0, x1, baseline, size float64, mode int) []span {
	const words = 8
	step := (x1 - x0) / words
	var out []span
	for k := range words {
		out = append(out, span{
			text:     fmt.Sprintf("%s%d ", prefix, k),
			size:     size,
			baseline: baseline,
			box:      Rect{x0 + float64(k)*step, baseline - size*.78, step - size*.3, size},
			graphics: &graphics{mode: mode},
		})
	}
	return out
}

func lineTexts(lines []*line) []string {
	var out []string
	for _, l := range lines {
		var b strings.Builder
		for _, s := range l.spans {
			b.WriteString(s.text)
		}
		out = append(out, strings.TrimSpace(b.String()))
	}
	return out
}

func TestOversizedSpeckDoesNotAdoptNeighbouringLines(t *testing.T) {
	var spans []span
	for r, prefix := range []string{"a", "b", "c"} {
		spans = append(spans, wordRow(prefix, 60, 340, 100+float64(r)*11.5, 9.9, 3)...)
	}
	// A blot recognized as a large glyph at the end of the middle line.
	spans = append(spans, span{text: "~ ", size: 17.5, baseline: 111.5, box: Rect{342, 98, 8, 17.5}, graphics: &graphics{mode: 3}})
	got := lineTexts(makeLines(spans))
	want := []string{"a0 a1 a2 a3 a4 a5 a6 a7", "b0 b1 b2 b3 b4 b5 b6 b7 ~", "c0 c1 c2 c3 c4 c5 c6 c7"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got %q", got)
	}
}

func TestSideNotesLeaveTheBodyOfAScannedPage(t *testing.T) {
	page := func(mode int) []span {
		var spans []span
		for r := range 20 {
			// Justified lines space their words differently.
			spans = append(spans, wordRow(fmt.Sprintf("r%d.", r), 64+float64(r%3)*6, 345, 80+float64(r)*12.6, 12.3, mode)...)
		}
		// A side note in small type that starts right where the longest
		// body lines end, on baselines close to the body's.
		for k, text := range []string{"K. ", "M. ", "Shanmugam "} {
			spans = append(spans, span{text: text, size: 9, baseline: 93.3, box: Rect{347 + float64(k)*20, 86, 18, 9}, graphics: &graphics{mode: mode}})
		}
		spans = append(spans, span{text: "v. ", size: 9, baseline: 101, box: Rect{370, 94, 8, 9}, graphics: &graphics{mode: mode}})
		return spans
	}
	body, margin := splitMargins(page(3), 430)
	if got := strings.TrimSpace(strings.Join(lineTexts(makeLines(margin)), " ")); got != "K. M. Shanmugam v." {
		t.Fatalf("margin %q", got)
	}
	for _, text := range lineTexts(makeLines(body)) {
		if strings.Contains(text, "K.") || strings.Contains(text, "v.") {
			t.Fatalf("side note left in body: %q", text)
		}
	}
	// Digital pages keep their hanging numbers and notes in place.
	if _, margin := splitMargins(page(0), 430); margin != nil {
		t.Fatalf("digital page split: %v", lineTexts(makeLines(margin)))
	}
}

func TestWrappedTableCellsReadCellByCell(t *testing.T) {
	read := func(baselines []float64) []string {
		var spans []span
		for k, b := range baselines {
			spans = append(spans, wordRow(fmt.Sprintf("l%d.", k), 60, 200, b, 9.9, 0)...)
			spans = append(spans, wordRow(fmt.Sprintf("r%d.", k), 260, 400, b, 9.9, 0)...)
		}
		var firsts []string
		for _, text := range lineTexts(columnOrder(makeLines(spans), 460)) {
			firsts = append(firsts, strings.Fields(text)[0])
		}
		return firsts
	}
	// Two rows of a table, each cell wrapped over two lines, with blank
	// space between the rows in both columns.
	table := read([]float64{100, 112, 140, 152})
	if got, want := strings.Join(table, " "), "l0.0 l1.0 r0.0 r1.0 l2.0 l3.0 r2.0 r3.0"; got != want {
		t.Fatalf("table order %q, want %q", got, want)
	}
	// Prose columns at an even leading read as one column, then the other.
	prose := read([]float64{100, 112, 124, 136})
	if got, want := strings.Join(prose, " "), "l0.0 l1.0 l2.0 l3.0 r0.0 r1.0 r2.0 r3.0"; got != want {
		t.Fatalf("prose order %q, want %q", got, want)
	}
}

func TestMarginSpecksLeaveLineLettersAndSideNotes(t *testing.T) {
	at := func(text string, x, baseline float64) span {
		return span{text: text, size: 10, baseline: baseline, box: Rect{x, baseline - 8, 8, 10}, graphics: &graphics{mode: 3}}
	}
	margin := []span{
		// Left: line letters, one with a speck stuck to it, and the page
		// edge read as strokes.
		at("B ", 20, 100), at("I ", 8, 120), at("·F ", 20, 140), at("1 ", 8, 160), at("E. ", 20, 180),
		// Right: a side note, garbled words and all.
		at("Shanmugam ", 360, 100), at("v. ", 360, 112), at("J. ", 360, 124),
	}
	var got []string
	for _, s := range dropMarginSpecks(margin, 430) {
		got = append(got, strings.TrimSpace(s.text))
	}
	if want := "B F E Shanmugam v. J."; strings.Join(got, " ") != want {
		t.Fatalf("got %q, want %q", strings.Join(got, " "), want)
	}
}
