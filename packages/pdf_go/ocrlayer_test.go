package pdfextractor

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func ocrTestPage(texts ...string) *pageContent {
	pc := &pageContent{page: Page{Width: 400, Height: 600}, scanned: true}
	for i, t := range texts {
		pc.spans = append(pc.spans, span{text: t, size: 10, baseline: float64(100 + 12*(i/8)), box: Rect{X: float64(60 + 30*(i%8)), Y: float64(90 + 12*(i/8)), W: 25, H: 10}, graphics: &graphics{mode: 3}})
	}
	return pc
}

func ocrTexts(pc *pageContent) string {
	var out []string
	for _, s := range pc.spans {
		out = append(out, strings.TrimSpace(s.text))
	}
	return strings.Join(out, "|")
}

func TestOCRLayerCorrections(t *testing.T) {
	common := strings.Fields(strings.Repeat("the court was for of India ", 4))
	var words []string
	for _, w := range common {
		words = append(words, w+" ")
	}
	words = append(words,
		"tbe ", "Conrt, ", `\Vas `, "ofthe ", "oflndia. ", "th~ ", "(I) ",
		"far ", "trans\u00ad", "cort ", // "cort" here is the rest of "trans-", not "court"
		"c ", "Indi", "a ", // a lone speck "c", and a word split across two spans
	)
	pc := ocrTestPage(words...)
	pc.spans[len(pc.spans)-1].box.X = pc.spans[len(pc.spans)-2].box.X + pc.spans[len(pc.spans)-2].box.W
	pc.spans[len(pc.spans)-1].baseline = pc.spans[len(pc.spans)-2].baseline
	fixOCRLayer([]*pageContent{pc})
	got := ocrTexts(pc)
	want := "the|Court,|Was|of the|of India.|the|(1)|far|trans\u00ad|cort|Indi|a"
	if !strings.HasSuffix(got, want) {
		t.Fatalf("got  %s\nwant ...%s", got, want)
	}
}

func TestOCRLayerRules(t *testing.T) {
	var words []string
	for range 12 {
		words = append(words, "the ")
	}
	for range 5 {
		words = append(words, "jurisdiction ")
	}
	for range 3 {
		words = append(words, "government ")
	}
	// Each case is the words of one row (eight spans), and what they become.
	cases := []struct{ in, want string }{
		{"uls Mis. I SCR 3 sec 10 x", "u/s|M/s.|1|SCR|3|SCC|10|x"},
		{"govern ment jurisdictiun evidcnce tbc the the the", "government||jurisdiction|evidence|the|the|the|the"},
		{"the wide· the the the the the appli·", "the|wide|the|the|the|the|the|appli-"},
		{"cation the the the the the the those·", "cation|the|the|the|the|the|the|those"},
		{"used the the the the the the the", "used|the|the|the|the|the|the|the"},
	}
	for len(words)%8 != 0 {
		words = append(words, "the ")
	}
	first := len(words)
	var want []string
	for _, c := range cases {
		for _, w := range strings.Fields(c.in) {
			words = append(words, w+" ")
		}
		want = append(want, c.want)
	}
	pc := ocrTestPage(words...)
	fixOCRLayer([]*pageContent{pc})
	pc.spans = pc.spans[first:]
	if got := ocrTexts(pc); got != strings.Join(want, "|") {
		t.Fatalf("got  %s\nwant %s", got, strings.Join(want, "|"))
	}
}

// A PDF whose page shows a page-sized image and the text "the" five times
// and the misread "tbe" once, drawn in the given text render mode.
func ocrTestPDF(mode int, image bool) []byte {
	content := ""
	if image {
		content = "q 612 0 0 792 0 0 cm /Im1 Do Q "
	}
	content += fmt.Sprintf("BT %d Tr /F1 12 Tf 1 0 0 1 54 700 Tm (the court said tbe the the the the ) Tj ET", mode)
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 612 792] /Resources << /Font << /F1 4 0 R >> /XObject << /Im1 6 0 R >> >> >>",
		"<< /Type /Page /Parent 2 0 R /Contents 5 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content),
		"<< /Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8 /Length 1 >>\nstream\n\xff\nendstream",
	}
	// Built here rather than with fixture so the parity export stays unchanged.
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	offsets := []int{}
	for j, s := range objects {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", j+1, s)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return b.Bytes()
}

func TestOCRLayerOnlyTouchesInvisibleTextOnScans(t *testing.T) {
	for _, c := range []struct {
		name  string
		mode  int
		image bool
		fixed bool
	}{
		{"invisible text on a scan", 3, true, true},
		{"visible text on a scan", 0, true, false},
		{"invisible text without a scan", 3, false, false},
	} {
		d, err := Extract(ocrTestPDF(c.mode, c.image), Options{})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(d.Markdown, "tbe"); got == c.fixed {
			t.Errorf("%s: contains misread %v, want %v\n%s", c.name, got, !c.fixed, d.Markdown)
		}
	}
}

func TestOCRLayerNoise(t *testing.T) {
	// Line letters A-H down the margin; the scanner read "C" as "8".
	pc := &pageContent{page: Page{Width: 400, Height: 600}, scanned: true}
	add := func(text string, x, y, w float64) {
		pc.spans = append(pc.spans, span{text: text, size: 10, baseline: y, box: Rect{X: x, Y: y - 8, W: w, H: 10}, graphics: &graphics{mode: 3}})
	}
	for i, letter := range []string{"A ", "B ", "8 ", "D ", "E "} {
		add(letter, 40, float64(100+20*i), 8)
	}
	add("hello ", 100, 100, 30)
	// "I" is a cut-off first digit of "951"; "20" and "16" are one year.
	add("of ", 100, 200, 14)
	add("I ", 115, 200, 5)
	add("951 ", 119.5, 200, 15)
	add("in ", 100, 220, 10)
	add("20 ", 112, 220, 13)
	add("16 ", 128, 220, 13)
	// Alone in the column but next to text: a word, kept.
	add("8 ", 100, 240, 6)
	add("apples ", 108, 240, 30)
	joinOCRStrokes(pc)
	dropMarginMisreads(pc)
	if got, want := ocrTexts(pc), "A|B|D|E|hello|of|1951|in|2016|8|apples"; got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestOCRWordBreak(t *testing.T) {
	mk := func(text string, x float64) span {
		return span{text: text, size: 10, box: Rect{X: x, W: 20}, graphics: &graphics{mode: 3}}
	}
	if !ocrWordBreak(mk("125/-", 0), mk("per ", 19)) {
		t.Error("punctuation then an overlapping word should break")
	}
	if ocrWordBreak(mk("Indi", 0), mk("a ", 20)) {
		t.Error("pieces of one word must not break")
	}
}

// A misread is replaced by the lexicon word that best explains it ("rn" read
// for "m" is cheap). "kamptee" spells like a word (a name) and stays, as does
// a misread the document keeps repeating.
func TestOCRLayerSpelling(t *testing.T) {
	var words []string
	for range 8 {
		words = append(words, "the ")
	}
	words = append(words,
		"govlrnment ", "c1vit ", "irnprisonment ", "kamptee ", "reiterates ", "uthonty ", "uthonty ",
	)
	for len(words)%8 != 0 {
		words = append(words, "the ")
	}
	pc := ocrTestPage(words...)
	fixOCRLayer([]*pageContent{pc})
	got := ocrTexts(pc)
	want := "government|civil|imprisonment|kamptee|reiterates|uthonty|uthonty"
	if !strings.Contains(got, want) {
		t.Fatalf("got  %s\nwant ...%s...", got, want)
	}
}

// The words next to a word are the ones beside it on the line, not the ones
// before it in the content stream: here the "1" is listed after "702".
func TestOCRLayerUsesPositionForNeighbors(t *testing.T) {
	var words []string
	for range 8 {
		words = append(words, "the ")
	}
	first := len(words)
	words = append(words, "Ltd., ", "sec ", "702 ", "1 ", "(1961) ", "I ", "S.C.R. ", "631 ")
	pc := ocrTestPage(words...)
	// Content order is Ltd., sec, 702, 1 but on the line "1" sits before "sec".
	pc.spans[first+3].box.X = pc.spans[first+1].box.X - 5
	fixOCRLayer([]*pageContent{pc})
	if got, want := ocrTexts(pc), "Ltd.,|SCC|702|1|(1961)|1|S.C.R.|631"; !strings.HasSuffix(got, want) {
		t.Fatalf("got  %s\nwant ...%s", got, want)
	}
}

// "[1978] l" is volume 1: a bracketed year stands before it.
func TestOCRLayerVolumeAfterYear(t *testing.T) {
	var words []string
	for range 8 {
		words = append(words, "the ")
	}
	words = append(words, "[1978] ", "l ", "foo ", "bar ", "held ", "l ", "bar ", "baz ")
	pc := ocrTestPage(words...)
	fixOCRLayer([]*pageContent{pc})
	if got, want := ocrTexts(pc), "[1978]|1|foo|bar|held|l|bar|baz"; !strings.HasSuffix(got, want) {
		t.Fatalf("got  %s\nwant ...%s", got, want)
	}
}

// Citations lose the "I" of "A.I.R." and "IPC" to look-alike marks.
func TestOCRLayerCitations(t *testing.T) {
	words := strings.Fields(strings.Repeat("the court was for of India ", 2))
	for i := range words {
		words[i] += " "
	}
	words = append(words, "A.LR. ", "(A.l.R. ", "!PC, ", "/PC ", "lPC. ", "PC ")
	pc := ocrTestPage(words...)
	fixOCRLayer([]*pageContent{pc})
	if got, want := ocrTexts(pc), "A.I.R.|(A.I.R.|IPC,|IPC|IPC.|PC"; !strings.HasSuffix(got, want) {
		t.Fatalf("got  %s\nwant ...%s", got, want)
	}
}

func TestOCRPunctuationAloneOnItsLineIsASpeck(t *testing.T) {
	pc := ocrTestPage(strings.Fields("the court was & for of India the")...)
	for i := range pc.spans {
		pc.spans[i].text += " "
	}
	alone := func(text string, baseline float64) span {
		return span{text: text, size: 8, baseline: baseline, box: Rect{150, baseline - 7, 6, 8}, graphics: &graphics{mode: 3}}
	}
	pc.spans = append(pc.spans, alone(", ", 112), alone("* * * ", 130))
	fixOCRLayer([]*pageContent{pc})
	if got, want := ocrTexts(pc), "the|court|was|&|for|of|India|the|* * *"; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestOCRWordIndex(t *testing.T) {
	for _, data := range []string{ocrWordsData, ocrConfusableData, "a\nbc", ""} {
		x := newOCRWordIndex(data)
		words := strings.Fields(data)
		if x.len() != len(words) {
			t.Fatalf("%d words, want %d", x.len(), len(words))
		}
		for i, w := range words {
			if r, ok := x.find(w); !ok || r != i {
				t.Fatalf("find(%q) = %d, %v, want %d", w, r, ok, i)
			}
			for _, v := range []string{w + "s", w[1:], strings.ToUpper(w), w + "\n"} {
				if r, ok := x.find(v); ok && words[r] != v {
					t.Fatalf("find(%q) = %d (%q)", v, r, words[r])
				}
			}
		}
	}
}
