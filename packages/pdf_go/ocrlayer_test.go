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
