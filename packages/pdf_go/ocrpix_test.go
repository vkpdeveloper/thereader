package pdfextractor

import (
	"math"
	"slices"
	"testing"
)

func TestPixWordRules(t *testing.T) {
	words := map[string]bool{"about": true, "wife": true, "the": true, "court": true, "of": true}
	known := func(core string) bool { return words[core] || ocrDigits(core) }
	for _, c := range []struct {
		text     string
		doubtful bool
	}{
		{"the ", false},
		{"tbe ", true},
		{"theCourt ", true}, // glued at a capital
		{"of.the ", true},   // glued at a full stop
		{"a.bout ", false},  // a stray mark in a known word changes no word
		{"wife's ", false},  // a possessive
	} {
		if got := pixDoubtful(c.text, known); got != c.doubtful {
			t.Errorf("pixDoubtful(%q) = %v", c.text, got)
		}
	}
	for core, want := range map[string]bool{"PW5": true, "S12": true, "80HHC": true, "2nd": true, "1he": false, "8hall": false, "court": false} {
		if got := pixNumbered(core); got != want {
			t.Errorf("pixNumbered(%q) = %v", core, got)
		}
	}
	if got := pixCut("ofthe", 1, 2, known); got != 2 {
		t.Errorf("ofthe cut at %d, want 2", got)
	}
	// Dates and amounts are written as one word.
	for _, w := range []string{"23.12.2011", "Rs.1,500"} {
		for r := 1; r < 4; r++ {
			if got := pixCut(w, r, 4, known); got != 0 {
				t.Errorf("%s cut at %d", w, got)
			}
		}
	}
}

func TestPixCandidates(t *testing.T) {
	vocab := []string{"Court", "count", "cotton", "court", "courts"}
	// Garbage standing in for letters still finds the word.
	if got := pixCandidates("cot.JR.T", vocab); !slices.Contains(got, "court") || !slices.Contains(got, "Court") {
		t.Errorf("cot.JR.T: %v", got)
	}
	many := []string{"cart", "coat", "colt", "cord", "core", "curt", "fort", "port", "sort"}
	if got := pixCandidates("cort", many); got != nil {
		t.Errorf("an ambiguous word should have no candidates, got %v", got)
	}
}

// pixTestBitmap draws boxes of ink, each {x0, y0, x1, y1} inclusive.
func pixTestBitmap(boxes ...[4]int) *jbig2Bitmap {
	bm := &jbig2Bitmap{w: 200, h: 60, pix: make([]byte, 200*60)}
	for _, b := range boxes {
		for y := b[1]; y <= b[3]; y++ {
			for x := b[0]; x <= b[2]; x++ {
				bm.pix[y*bm.w+x] = 1
			}
		}
	}
	return bm
}

func TestPixDistance(t *testing.T) {
	// Three "letters", a stem, a bowl and a stem, on a baseline at row 40.
	word := func(dx, dy int) wordImage {
		bm := pixTestBitmap([4]int{20 + dx, 15 + dy, 23 + dx, 40 + dy}, [4]int{30 + dx, 28 + dy, 40 + dx, 40 + dy}, [4]int{46 + dx, 15 + dy, 49 + dx, 40 + dy})
		return pixWordImage(bm, 18, 52, 40, 30)
	}
	a := word(0, 0)
	if d := pixDistance(&a, &a); d != 0 {
		t.Errorf("same image: %v", d)
	}
	// The same word a pixel or two off, as two prints of it on a scan are.
	if b := word(2, 1); pixDistance(&a, &b) > .02 {
		t.Errorf("shifted copy: %v", pixDistance(&a, &b))
	}
	// Same width, a bowl in place of the first stem.
	other := pixWordImage(pixTestBitmap([4]int{20, 28, 27, 40}, [4]int{30, 28, 40, 40}, [4]int{46, 15, 49, 40}), 18, 52, 40, 30)
	if d := pixDistance(&a, &other); d < .1 {
		t.Errorf("different word: %v", d)
	}
	// A word a letter longer is not compared.
	longer := pixWordImage(pixTestBitmap([4]int{20, 15, 23, 40}, [4]int{30, 28, 40, 40}, [4]int{46, 15, 49, 40}, [4]int{56, 15, 59, 40}), 18, 62, 40, 30)
	if d := pixDistance(&a, &longer); !math.IsInf(d, 1) {
		t.Errorf("longer word: %v", d)
	}
}
