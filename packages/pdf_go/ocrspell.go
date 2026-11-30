package pdfextractor

import (
	_ "embed"
	"math/bits"
	"strings"
	"sync"
)

// Misreads that are not words at all ("govlrnment", "c1vit", "irnprisonn1ent")
// are repaired against the embedded word list. A rare word is only treated as
// garbled when it is also oddly spelled: it holds a letter trigram the law
// reports never use, or a digit inside letters. Real words missing from the
// list (names, inflections) spell normally, so they are left alone.

const (
	ocrSpellMaxUses   = 1  // a word used more often in the document is trusted
	ocrSpellMinLen    = 4  // shorter words are too ambiguous
	ocrSpellTwoMin    = 5  // from this length two edits are allowed, below it one
	ocrSpellMaxLen    = 16 // longer words are not looked up
	ocrSpellAmbiguity = 4  // the runner-up must be this many times rarer, see ocrSpellRatio
	ocrOddDigits      = 3
)

// ocrSpellRatio reports whether a runner-up of rank r1 is far enough behind a
// best candidate of rank r0 (ranks grow fast in the long tail, hence the offset).
func ocrSpellRatio(r0, r1 int) bool { return r1 >= ocrSpellAmbiguity*(r0+50) }

// Letter trigrams the law reports use, over a-z and "_" for a word edge. See
// data/README.md.
//
//go:embed data/ocr-trigrams.txt
var ocrTrigramData string
var ocrTrigrams = sync.OnceValue(func() *[28 * 28 * 28]bool {
	var seen [28 * 28 * 28]bool
	for t := range strings.FieldsSeq(ocrTrigramData) {
		seen[ocrTrigramIndex(t[0], t[1], t[2])] = true
	}
	return &seen
})

func ocrTrigramIndex(a, b, c byte) int {
	code := func(x byte) int {
		if x == '_' {
			return 27
		}
		return int(x-'a') + 1
	}
	return code(a)*28*28 + code(b)*28 + code(c)
}

// ocrOddness reports how garbled a lower-case word looks: the number of its
// trigrams the reports never use, or ocrOddDigits for a digit inside letters.
func ocrOddness(w string) int {
	if !ocrAllLetters(w) {
		for i := 1; i < len(w)-1; i++ {
			if ocrDigit(w[i]) && (ocrLetter(w[i-1]) || ocrLetter(w[i+1])) {
				return ocrOddDigits
			}
		}
		return 0
	}
	seen, odd := ocrTrigrams(), 0
	edge := func(i int) byte {
		if i < 0 || i >= len(w) {
			return '_'
		}
		return w[i]
	}
	for i := -1; i+1 < len(w); i++ {
		if !seen[ocrTrigramIndex(edge(i), edge(i+1), edge(i+2))] {
			odd++
		}
	}
	return odd
}

// ocrListed is a listed word's rank and the set of characters it uses.
type ocrListed struct {
	rank int32
	mask uint32
}

// ocrByLength holds the listed words grouped by word length. Garbled words are
// few, so scanning the words of nearby lengths is cheaper than building an
// index, which would cost every process that extracts a single document.
var ocrByLength = sync.OnceValue(func() [][]ocrListed {
	by := make([][]ocrListed, ocrSpellMaxLen+1)
	for rank, w := range ocrWordList() {
		if len(w) >= 3 && len(w) <= ocrSpellMaxLen {
			by[len(w)] = append(by[len(w)], ocrListed{int32(rank), ocrMask(w)})
		}
	}
	return by
})

// ocrMask returns the set of letters in w, with every non-letter as bit 26.
func ocrMask(w string) uint32 {
	var m uint32
	for i := 0; i < len(w); i++ {
		if c := w[i]; c >= 'a' && c <= 'z' {
			m |= 1 << (c - 'a')
		} else {
			m |= 1 << 26
		}
	}
	return m
}

// ocrNear calls found(rank, distance) once for every listed word within
// maxD edits of w. Each edit removes at most one distinct character from a
// word and adds at most one, so two words with more than maxD characters
// missing from each other cannot be close; that check skips most of the list.
func ocrNear(w string, maxD int, found func(rank, d int)) {
	by, words, mask := ocrByLength(), ocrWordList(), ocrMask(w)
	for n := max(3, len(w)-maxD); n <= min(ocrSpellMaxLen, len(w)+maxD); n++ {
		for _, l := range by[n] {
			if bits.OnesCount32(mask&^l.mask) > maxD || bits.OnesCount32(l.mask&^mask) > maxD {
				continue
			}
			if d := ocrEditWithin(w, words[l.rank], maxD); d <= maxD {
				found(int(l.rank), d)
			}
		}
	}
}

// ocrEditWithin returns the Levenshtein distance of a and b, or limit+1 when
// it is larger than limit.
func ocrEditWithin(a, b string, limit int) int {
	var row [ocrSpellMaxLen + 3]int
	if d := len(a) - len(b); d > limit || -d > limit || len(b) >= len(row) {
		return limit + 1
	}
	for j := range len(b) + 1 {
		row[j] = j
	}
	for i := 1; i <= len(a); i++ {
		diag, lowest := row[0], i
		row[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur := min(row[j]+1, row[j-1]+1, diag+cost)
			diag, row[j] = row[j], cur
			lowest = min(lowest, cur)
		}
		if lowest > limit {
			return limit + 1
		}
	}
	return row[len(b)]
}

// garbled reports whether w, a lower-case word, is a candidate for the
// spelling repairs: rare, unlisted and oddly spelled.
func (f *ocrFixer) garbled(w string) bool {
	if f.freq[w] > ocrSpellMaxUses || len(w) < ocrSpellMinLen || len(w) > ocrSpellMaxLen || !ocrPlain(w) || ocrConfusable[w] || f.tails[w] {
		return false
	}
	_, listed := ocrWordRank()[w]
	return !listed && ocrOddness(w) > 0
}

// spelling returns the most common listed word within a couple of edits of a
// garbled word, unless another is nearly as common.
func (f *ocrFixer) spelling(w string) string {
	if !f.garbled(w) {
		return ""
	}
	maxD := 2
	if len(w) < ocrSpellTwoMin {
		maxD = 1
	}
	best, bestD, r0, r1 := -1, maxD+1, 0, 1<<30
	ocrNear(w, maxD, func(r, d int) {
		switch {
		case d < bestD:
			best, bestD, r0, r1 = r, d, r, 1<<30
		case d > bestD:
		case r < r0:
			best, r0, r1 = r, r, r0
		case r < r1:
			r1 = r
		}
	})
	if best >= 0 && ocrSpellRatio(r0, r1) {
		return ocrWordList()[best]
	}
	return ""
}

// twoListed returns the listed word that two OCR confusions turn a garbled
// word into ("irnprisonn1ent"), unless another is nearly as common.
func (f *ocrFixer) twoListed(w string) string {
	if len(w) < ocrSpellTwoMin || !f.garbled(w) {
		return ""
	}
	rank := ocrWordRank()
	best, r0, r1 := "", len(rank), len(rank)
	for i := 0; i < len(w); i++ {
		for _, c := range ocrConfusionsAt[w[i]] {
			if !strings.HasPrefix(w[i:], c[0]) {
				continue
			}
			f.one = append(append(append(f.one[:0], w[:i]...), c[1]...), w[i+len(c[0]):]...)
			for j := 0; j < len(f.one); j++ {
				for _, d := range ocrConfusionsAt[f.one[j]] {
					if !strings.HasPrefix(string(f.one[j:]), d[0]) {
						continue
					}
					f.buf = append(append(append(f.buf[:0], f.one[:j]...), d[1]...), f.one[j+len(d[0]):]...)
					r, ok := rank[string(f.buf)]
					switch {
					case !ok || string(f.buf) == best:
					case r < r0:
						best, r0, r1 = string(f.buf), r, r0
					case r < r1:
						r1 = r
					}
				}
			}
		}
	}
	if best != "" && ocrSpellRatio(r0, r1) {
		return best
	}
	return ""
}
