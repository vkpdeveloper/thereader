package pdfextractor

import (
	_ "embed"
	"math"
	"sort"
	"strings"
)

// Scanned books often carry an invisible OCR text layer (render mode 3) from
// old scanner software. It has systematic misreads ("tbe", "Conrt", "a11d")
// and words read from dirt on the scan. fixOCRLayer repairs that layer using
// evidence from the same document: a rare word becomes a much more frequent
// word of the document when the two differ by one typical OCR confusion.
// Only invisible text on pages painted with a page-sized image is touched, so
// visible text and digitally made PDFs are never changed.

// ocrConfusions are (read, meant) shapes that scanner OCR mixes up. Each
// candidate applies one of them at one position. The last row is punctuation
// read in place of a letter ("Kera/a", "an<l") or stray dots inside a word.
var ocrConfusions = [][2]string{
	{"rn", "m"}, {"m", "rn"}, {"rn", "in"}, {"in", "m"}, {"m", "in"}, {"ni", "m"},
	{"n1", "m"}, {"1n", "m"}, {"111", "m"}, {"nn", "rm"}, {"nn", "un"},
	{"n", "u"}, {"u", "n"}, {"tt", "u"}, {"ii", "u"}, {"u", "ii"}, {"ll", "u"}, {"11", "u"},
	{"11", "n"}, {"ri", "n"}, {"n", "h"}, {"h", "n"}, {"li", "h"}, {"h", "b"}, {"b", "h"},
	{"cl", "d"}, {"rl", "d"}, {"vv", "w"}, {"v", "w"}, {"v", "y"}, {"y", "v"},
	{"1", "l"}, {"l", "1"}, {"1", "i"}, {"i", "1"}, {"1", "t"}, {"1", "r"},
	{"l", "i"}, {"i", "l"}, {"j", "i"}, {"i", "j"}, {"j", "l"}, {"l", "t"}, {"t", "l"},
	{"0", "o"}, {"o", "0"}, {"c", "e"}, {"e", "c"}, {"c", "o"}, {"o", "c"},
	{"e", "o"}, {"o", "e"}, {"a", "o"}, {"o", "a"}, {"a", "s"}, {"t", "e"},
	{"t", "f"}, {"f", "t"}, {"r", "t"}, {"t", "r"},
	{"/", "l"}, {"!", "l"}, {"!", "i"}, {"<l", "d"}, {";", "i"}, {":", "i"}, {"]", "l"}, {"·", ""}, {"•", ""},
}

// ocrWilds mark a letter the OCR could not read ("th~", "wa•").
var ocrWilds = []string{"~", "•"}

// ocrLetterShapes may appear inside a word that is still worth correcting.
const ocrLetterShapes = "/!<;:]·•~"

// Real words that are one confusion away from another real word ("far" and
// "for", "hold" and "held"). Frequency alone would "correct" them, so they
// are never rewritten. See data/README.md for how the list was made.
//
//go:embed data/ocr-confusable-words.txt
var ocrConfusableData string
var ocrConfusable = func() map[string]bool {
	words := map[string]bool{}
	for _, w := range strings.Fields(ocrConfusableData) {
		words[w] = true
	}
	return words
}()

// Joined words such as "forthe" are split before "the" after these words.
var ocrJoinedBeforeThe = map[string]bool{"of": true, "in": true, "to": true, "for": true, "and": true, "that": true, "on": true, "by": true, "with": true, "from": true, "is": true, "at": true, "if": true}

const (
	ocrRareMax    = 8 // a word seen more often than this is trusted as read
	ocrSupportMin = 3 // the replacement must occur at least this often
	ocrSupportX   = 3 // and this many times more often than the original
)

func fixOCRLayer(pages []*pageContent) {
	// Usually each OCR word is its own span ending in a space, but some layers
	// split words into pieces ("b", "e", "twern "). Only whole words are
	// counted and corrected; a piece is never mistaken for a word.
	type spanWords struct {
		s      *span
		fields []string
		words  []int // indexes of the whole words in fields
	}
	var todo []spanWords
	f := ocrFixer{freq: map[string]int{}, caps: map[string]int{}, upper: map[string]int{}, best: map[string]string{}, tails: map[string]bool{}}
	heads := map[string]bool{}
	for _, pc := range pages {
		if !pc.scanned {
			continue
		}
		dropOCRSpecks(pc, ocrGlued(pc.spans))
		glued := ocrGlued(pc.spans)
		for j := range pc.spans {
			s := &pc.spans[j]
			if s.graphics.mode != 3 {
				continue
			}
			sw := spanWords{s: s, fields: strings.Split(s.text, " ")}
			for k, w := range sw.fields {
				_, core, suf := splitOCRWord(w)
				if core == "" {
					continue
				}
				if ocrBroken(suf) {
					heads[strings.ToLower(core)] = true
					continue
				}
				if k == 0 && glued[j] || k == len(sw.fields)-1 && w != "" {
					continue
				}
				lower := strings.ToLower(core)
				f.freq[lower]++
				if core[0] >= 'A' && core[0] <= 'Z' {
					f.caps[lower]++
				}
				if len(core) > 1 && !strings.ContainsAny(core, "abcdefghijklmnopqrstuvwxyz") {
					f.upper[lower]++
				}
				sw.words = append(sw.words, k)
			}
			if sw.words != nil {
				todo = append(todo, sw)
			}
		}
	}
	// The rest of a word broken at a line end ("fer" after "trans-") is not a
	// word of its own. Remember every such tail so it is not "corrected".
	for w := range f.freq {
		for k := 2; k < len(w)-1; k++ {
			if heads[w[:k]] {
				f.tails[w[k:]] = true
			}
		}
	}
	for _, sw := range todo {
		for _, k := range sw.words {
			sw.fields[k] = f.fixWord(sw.fields[k])
		}
		sw.s.text = strings.Join(sw.fields, " ")
	}
}

// ocrGlued reports, per span, whether an invisible span continues a word
// from a span on its left that ended in a letter or digit without a space.
func ocrGlued(spans []span) []bool {
	glued := make([]bool, len(spans))
	for _, a := range spans {
		if a.graphics.mode != 3 || a.text == "" || !ocrAlnum(a.text[len(a.text)-1]) {
			continue
		}
		end := a.box.X + a.box.W
		for j, b := range spans {
			// A word space is about a quarter em; pieces of one word touch or overlap.
			if gap := b.box.X - end; b.graphics.mode == 3 && math.Abs(b.baseline-a.baseline) < a.size*.3 && gap > -a.size*.5 && gap < a.size*.12 {
				glued[j] = true
			}
		}
	}
	return glued
}

// dropOCRSpecks removes invisible spans that are dirt on the scan rather than
// words: a lone "c" (almost always a misread margin letter or speck), a lone
// letter in the side margins, and an "I"-like stroke far larger than the text.
// Margin line letters A-H, "a" and "I" are kept, and so is any one-letter
// piece of a word split across spans.
func dropOCRSpecks(pc *pageContent, glued []bool) {
	var sizes []float64
	for _, s := range pc.spans {
		if s.graphics.mode == 3 {
			sizes = append(sizes, s.size)
		}
	}
	if len(sizes) == 0 {
		return
	}
	sort.Float64s(sizes)
	body := sizes[len(sizes)/2]
	kept := pc.spans[:0]
	for j, s := range pc.spans {
		t := strings.TrimSpace(s.text)
		speck := false
		margin := s.box.X < pc.page.Width*.08 || s.box.X > pc.page.Width*.9
		if s.graphics.mode == 3 && t != "" && !strings.ContainsFunc(t, func(r rune) bool { return r < 128 && ocrAlnum(byte(r)) }) && (s.size > body*1.5 || s.size < body*.6 || strings.Trim(t, "·•~@") == "" || margin && strings.Trim(t, "-\u00ad") != "") {
			speck = true
		}
		if s.graphics.mode == 3 && len(t) == 1 && strings.HasSuffix(s.text, " ") && !glued[j] {
			c := t[0]
			switch {
			case c == 'c':
				speck = true
			case strings.IndexByte("lI1i", c) >= 0 && s.size > body*1.5:
				speck = true
			case ocrLetter(c) && margin && strings.IndexByte("aIJj", c) < 0 && !(c >= 'A' && c <= 'H'):
				speck = true
			}
		}
		if !speck {
			kept = append(kept, s)
		}
	}
	pc.spans = kept
}

type ocrFixer struct {
	freq  map[string]int    // lower-case word cores of the whole document
	caps  map[string]int    // how many of those start with a capital
	upper map[string]int    // and how many are all capitals ("IPC")
	best  map[string]string // memoized replacement per lower-case core, "" for none
	tails map[string]bool
}

// fixWord rewrites one space-separated word, keeping its punctuation.
func (f *ocrFixer) fixWord(w string) string {
	pre, core, suf := splitOCRWord(w)
	// Old OCR renders "W" as a backslash and "V": "\Vas", "\vhich".
	if strings.HasSuffix(pre, `\`) && (strings.HasPrefix(core, "V") || strings.HasPrefix(core, "v")) {
		pre = pre[:len(pre)-1]
		core = map[byte]string{'V': "W", 'v': "w"}[core[0]] + core[1:]
	}
	// Sub-section numbers: "(I)" and "(l)" are "(1)".
	if (core == "I" || core == "l") && strings.HasSuffix(pre, "(") && strings.HasPrefix(suf, ")") {
		return pre + "1" + suf
	}
	// A word broken at the line end is only a fragment; leave it to dehyphenation.
	if ocrBroken(suf) || !ocrCandidate(core) {
		return pre + core + suf
	}
	lower := strings.ToLower(core)
	if head, rest, ok := f.joined(lower); ok {
		tail := core[len(head):]
		if b := f.replacement(rest); b != "" {
			tail = f.spell(tail, b)
		}
		return pre + core[:len(head)] + " " + tail + suf
	}
	if b := f.replacement(lower); b != "" {
		core = f.spell(core, b)
	}
	return pre + core + suf
}

// spell writes the replacement b for orig in orig's capitalization. When the
// first letter itself was misread ("lndia"), its case means nothing, so the
// word takes the case the document usually gives it ("India", "IPC").
func (f *ocrFixer) spell(orig, b string) string {
	w := matchCase(orig, b)
	if strings.ToLower(orig[:1]) == b[:1] {
		return w
	}
	switch {
	// An acronym is never written with only a leading capital. Ordinary words
	// in all-caps headings ("UNION OF INDIA") also appear as "India".
	case 2*f.upper[b] > f.freq[b] && f.upper[b] == f.caps[b]:
		return strings.ToUpper(b)
	case 2*f.caps[b] > f.freq[b]:
		return strings.ToUpper(w[:1]) + w[1:]
	}
	return w
}

// joined splits a rare word that the OCR glued together: "of" or "if"
// followed by any word or a number ("ofthe", "oflndia", "of2016"), or a short
// function word followed by "the" ("forthe", "thatthe").
func (f *ocrFixer) joined(w string) (string, string, bool) {
	if f.freq[w] > ocrRareMax || ocrConfusable[w] || !ocrPlain(w) {
		return "", "", false
	}
	for _, head := range []string{"of", "if"} {
		rest, ok := strings.CutPrefix(w, head)
		if !ok || rest == "" {
			continue
		}
		// English words that really start with "of" or "if": off..., often, iffy, ifs.
		if rest[0] == 'f' || head == "of" && strings.HasPrefix(rest, "ten") || head == "if" && rest == "s" {
			continue
		}
		if ocrLetter(rest[0]) || len(rest) >= 2 && ocrDigits(rest) {
			return head, rest, true
		}
	}
	if head, ok := strings.CutSuffix(w, "the"); ok && ocrJoinedBeforeThe[head] {
		return head, "the", true
	}
	return "", "", false
}

// replacement returns the lower-case word a rare word should become, or "".
func (f *ocrFixer) replacement(w string) string {
	if b, ok := f.best[w]; ok {
		return b
	}
	// A wildcard at either end may be junk after a complete word ("State~"),
	// so the word without it must be rare too.
	n, bare := f.freq[w], strings.Trim(w, "~•")
	if bare != w {
		n = max(n, f.freq[bare])
	}
	best, bestN := "", 0
	consider := func(v string) {
		m := f.freq[v]
		if m >= ocrSupportMin && m >= ocrSupportX*n && (m > bestN || m == bestN && v < best) && ocrPlain(v) {
			best, bestN = v, m
		}
	}
	// Short words with a slash are abbreviations such as "u/s" or "M/s".
	if n <= ocrRareMax && len(w) >= 2 && !ocrConfusable[bare] && !f.tails[w] && !(strings.Contains(w, "/") && len(w) <= 4) {
		for i := range len(w) {
			for _, c := range ocrConfusions {
				if strings.HasPrefix(w[i:], c[0]) {
					consider(w[:i] + c[1] + w[i+len(c[0]):])
				}
			}
			for _, wild := range ocrWilds {
				if strings.HasPrefix(w[i:], wild) {
					for c := 'a'; c <= 'z'; c++ {
						consider(w[:i] + string(c) + w[i+len(wild):])
					}
				}
			}
		}
	}
	f.best[w] = best
	return best
}

// ocrBroken reports whether a word ends in a line-end hyphen. Old OCR also
// reads that hyphen as a middle dot.
func ocrBroken(suf string) bool {
	return strings.HasPrefix(suf, "-") || strings.HasPrefix(suf, "\u00ad") || strings.HasPrefix(suf, "·")
}

// splitOCRWord separates leading and trailing punctuation from the word core.
// A wildcard touching the word ("th~") belongs to the core.
func splitOCRWord(w string) (pre, core, suf string) {
	start := 0
	for start < len(w) && !ocrAlnum(w[start]) {
		start++
	}
	end := len(w)
	for end > start && !ocrAlnum(w[end-1]) {
		end--
	}
	if start == end {
		return w, "", ""
	}
	for _, wild := range ocrWilds {
		if strings.HasSuffix(w[:start], wild) {
			start -= len(wild)
		}
		if strings.HasPrefix(w[end:], wild) {
			end += len(wild)
		}
	}
	return w[:start], w[start:end], w[end:]
}

// ocrCandidate reports whether a core may be corrected: at least one letter,
// otherwise letters, digits and shapes the OCR reads in place of letters.
// Words with other inner punctuation ("S.C.R.", "498-A", "appellant's") are
// left alone.
func ocrCandidate(core string) bool {
	letter := false
	for _, r := range core {
		switch {
		case r < 128 && ocrLetter(byte(r)):
			letter = true
		case r < 128 && ocrAlnum(byte(r)):
		case !strings.ContainsRune(ocrLetterShapes, r):
			return false
		}
	}
	return letter
}

// ocrPlain reports whether a word is only ASCII letters and digits.
func ocrPlain(w string) bool {
	for i := 0; i < len(w); i++ {
		if !ocrAlnum(w[i]) {
			return false
		}
	}
	return w != ""
}

// matchCase spells word (lower case) in the capitalization of orig.
func matchCase(orig, word string) string {
	upper, letters := 0, 0
	for i := 0; i < len(orig); i++ {
		if ocrLetter(orig[i]) {
			letters++
			if orig[i] <= 'Z' {
				upper++
			}
		}
	}
	switch {
	case letters > 1 && upper == letters:
		return strings.ToUpper(word)
	case orig[0] >= 'A' && orig[0] <= 'Z':
		return strings.ToUpper(word[:1]) + word[1:]
	}
	return word
}

func ocrLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func ocrAlnum(c byte) bool  { return ocrLetter(c) || c >= '0' && c <= '9' }
func ocrDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
