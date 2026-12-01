package pdfextractor

import (
	"math"
	"math/rand"
	"strconv"
	"strings"
	"testing"
)

// The content-stream number fast path must give exactly what value gives.
func TestNumberMatchesValue(t *testing.T) {
	tokens := []string{"0", "-0", "+0", "12.6", "-.035", ".5", "5.", "670.62", "0.0461", "-12.9877",
		"999999999999999", "9999999999999999", "1234567.12345678", "0.000000000000001", "1e5", ".", "-", "1.2.3", "--5", "007", "1 0 R", "1 0 obj", "3 -1 R", "2 +0 R"}
	r := rand.New(rand.NewSource(1))
	for n := 0; n < 20000; n++ {
		v := (r.Float64() - .5) * math.Pow(10, float64(r.Intn(12)))
		tokens = append(tokens, strconv.FormatFloat(v, 'f', r.Intn(9), 64))
	}
	for _, token := range tokens {
		data := []byte(token + " Tj")
		fast := lexer{b: data}
		got, ok := fast.number()
		if !ok {
			continue
		}
		slow := lexer{b: data}
		want, isNumber := slow.value(0).(float64)
		if !isNumber || math.Float64bits(got) != math.Float64bits(want) || fast.pos != slow.pos {
			t.Fatalf("%q: fast %v at %d, value %v at %d", token, got, fast.pos, want, slow.pos)
		}
	}
	if _, ok := (&lexer{b: []byte("12 0 R")}).number(); ok {
		t.Fatal("a reference was read as a number")
	}
}

// Scanned court reports split a page's content between streams in the middle
// of an operation: a marked-content dictionary or a TJ array in one stream and
// its operator in the next. The page must read as one stream.
func TestContentStreamsSplitMidOperation(t *testing.T) {
	b := fixture([]string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 612 792] /Resources << /Font << /F1 4 0 R >> >> >>",
		"<< /Type /Page /Parent 2 0 R /Contents [5 0 R 6 0 R 7 0 R] >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
		streamObject("BT /F1 12 Tf 1 0 0 1 54 700 Tm /Span <</Conf"),
		streamObject("0 >>BDC (Hello) Tj EMC 0 -18 Td [(split) -250 (array)]"),
		streamObject("TJ ET"),
	}, "")
	d, e := Extract(b, Options{})
	if e != nil {
		t.Fatal(e)
	}
	for _, s := range []string{"Hello", "split array"} {
		if !strings.Contains(d.Markdown, s) {
			t.Fatalf("missing %q: %s", s, d.Markdown)
		}
	}
	if !d.Complete {
		t.Fatalf("warnings: %v", d.Warnings)
	}
}
