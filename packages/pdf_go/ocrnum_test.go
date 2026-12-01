package pdfextractor

import (
	"strings"
	"testing"
)

func TestOCRNumberWord(t *testing.T) {
	for in, want := range map[string]string{
		"[1950J":     "[1950]",
		"(1950]":     "[1950]",
		"[19501":     "[1950]",
		"(19641,":    "(1964),",
		"(2016)":     "(2016)",
		"uls.302":    "u/s.302",
		"673of1959)": "673 of 1959)",
		"of2011)":    "of 2011)",
		"15(I)":      "15(1)",
		"30(l)(b)":   "30(1)(b)",
		"(I)(e)":     "(1)(e)",
		"201I)":      "2011)",
		"15(i)":      "15(i)",
		"207A":       "207A",
		"w1ll":       "w1ll",
	} {
		if got := ocrNumberWord(in); got != want {
			t.Errorf("ocrNumberWord(%q) = %q, want %q", in, got, want)
		}
	}
}

// Invisible words in Times at 10pt on one line, each placed at x.
func ocrInkPage(words ...any) *pageContent {
	pc := &pageContent{page: Page{Width: 400, Height: 600}, scanned: true}
	f := &font{base: "Times-Roman"}
	for i := 0; i < len(words); i += 2 {
		text, x := words[i].(string), words[i+1].(float64)
		pc.spans = append(pc.spans, span{text: text, size: 10, baseline: 100, font: f, box: Rect{X: x, Y: 90, W: 20, H: 10},
			graphics: &graphics{ctm: identity, tm: identity, size: 10, scale: 1, mode: 3}})
	}
	return pc
}

// Only the ink gap separates "15(1)" from "15 (1)": a digit is half an em
// wide in Times, so "15" ends 10pt after its start.
func TestJoinOCRNumbers(t *testing.T) {
	pc := ocrInkPage(
		"15 ", 100.0, "(1) ", 111.0, // a tenth of an em after the ink: one token
		"within ", 130.0,
		"s. ", 160.0, "302 ", 167.5, // "s." ends at 166.39
		"18. ", 200.0, "7.2009 ", 213.5,
		"1950 ", 250.0, "(Act ", 271.0, // a remark in brackets
		"5 ", 300.0, "6 ", 309.0, // a word space apart
	)
	joinOCRNumbers(pc)
	if got, want := ocrTexts(pc), "15(1)|within|s.302|18.7.2009|1950|(Act|5|6"; got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestNumberOCRFootnotes(t *testing.T) {
	pc := ocrInkPage("Bhuj(2), ", 200.0, "Khan('), ", 100.0, "Ram(') ", 300.0)
	pc.spans = append(pc.spans, ocrInkPage("Shah(') ", 100.0).spans...)
	pc.spans[3].baseline = 112
	numberOCRFootnotes(pc)
	if got, want := ocrTexts(pc), "Bhuj(2),|Khan(1),|Ram(3)|Shah(4)"; got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestOCRNumerals(t *testing.T) {
	var words []string
	for range 8 {
		words = append(words, "the ")
	}
	first := len(words)
	words = append(words, strings.Fields("section SB and SC u/s. lOA KUMAR, J. I. The appellants, I S. I.")...)
	for i := first; i < len(words); i++ {
		words[i] += " "
	}
	pc := ocrTestPage(words...)
	fixOCRLayer([]*pageContent{pc})
	pc.spans = pc.spans[first:]
	if got, want := ocrTexts(pc), "section|5B|and|SC|u/s.|10A|KUMAR,|J.|1.|The|appellants,|I|S.|I."; got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}
