package pdfextractor

import (
	"cmp"
	_ "embed"
	"math"
	"math/bits"
	"slices"
	"sort"
	"strings"
	"sync"
)

// Scanned books often carry an invisible OCR text layer (render mode 3) from
// old scanner software. It has systematic misreads ("tbe", "Conrt", "a11d")
// and words read from dirt on the scan. fixOCRLayer repairs that layer. Its
// main evidence is the document itself: a rare word becomes a much more
// frequent word of the document when the two differ by one typical OCR
// confusion or by one letter. An embedded word list covers words the
// document uses too rarely to vouch for. Only invisible text on pages painted
// with a page-sized image is touched, so visible text and digitally made PDFs
// are never changed.

// ocrConfusions are (read, meant) shapes that scanner OCR mixes up. Each
// candidate applies one of them at one position. The last row is punctuation
// read in place of a letter ("Kera/a", "an<l") or stray dots inside a word.
var ocrConfusions = [][2]string{
	{"rn", "m"}, {"m", "rn"}, {"rn", "in"}, {"in", "m"}, {"m", "in"}, {"ni", "m"},
	{"n1", "m"}, {"1n", "m"}, {"111", "m"}, {"nn", "rm"}, {"nn", "un"},
	{"n", "u"}, {"u", "n"}, {"tt", "u"}, {"ii", "u"}, {"u", "ii"}, {"ll", "u"}, {"11", "u"},
	{"11", "n"}, {"ri", "n"}, {"n", "h"}, {"h", "n"}, {"li", "h"}, {"il", "h"}, {"l1", "h"}, {"11", "h"}, {"h", "b"}, {"b", "h"},
	{"cl", "d"}, {"rl", "d"}, {"vv", "w"}, {"v", "w"}, {"v", "y"}, {"y", "v"},
	{"1", "l"}, {"l", "1"}, {"1", "i"}, {"i", "1"}, {"1", "t"}, {"1", "r"},
	{"l", "i"}, {"i", "l"}, {"j", "i"}, {"i", "j"}, {"j", "l"}, {"l", "t"}, {"t", "l"},
	{"0", "o"}, {"o", "0"}, {"c", "e"}, {"e", "c"}, {"c", "o"}, {"o", "c"},
	{"e", "o"}, {"o", "e"}, {"a", "o"}, {"o", "a"}, {"a", "s"}, {"t", "e"},
	{"t", "f"}, {"f", "t"}, {"r", "t"}, {"t", "r"},
	{"/", "l"}, {"!", "l"}, {"!", "i"}, {"<l", "d"}, {";", "i"}, {":", "i"}, {"]", "l"}, {"·", ""}, {"•", ""},
}

// ocrConfusionsAt lists ocrConfusions by the first byte they replace, so a
// candidate position only tries the shapes that can start there.
var ocrConfusionsAt = func() (at [256][][2]string) {
	for _, c := range ocrConfusions {
		at[c[0][0]] = append(at[c[0][0]], c)
	}
	return at
}()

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
var ocrConfusable = sync.OnceValue(func() *ocrWordIndex { return newOCRWordIndex(ocrConfusableData) })

// Common words of the scanned law reports, most frequent first. Only unlisted
// words get the looser corrections (one letter, two confusions, or a listed
// word with no document support). Loaded on first use so programs that never
// see a scan do not pay for it.
//
//go:embed data/ocr-words.txt
var ocrWordsData string
var ocrWordRank = sync.OnceValue(func() *ocrWordIndex { return newOCRWordIndex(ocrWordsData) })

// ocrWordIndex looks up the words of an embedded list, one word per line, by
// their line number. It is a hash table of line numbers over the list's own
// text, so building it allocates two small slices instead of a string and a
// map entry per word: the command line tool starts a process per PDF and
// builds it every time.
type ocrWordIndex struct {
	data   string
	starts []uint32 // where each line starts, then one past the last newline
	slots  []uint16 // a line number plus one, 0 for none; open addressing
}

func newOCRWordIndex(data string) *ocrWordIndex {
	n := strings.Count(data, "\n") + 1
	x := &ocrWordIndex{data: data, starts: make([]uint32, 0, n+1)}
	// At most half full, so a lookup rarely probes more than two slots.
	x.slots = make([]uint16, max(16, 2<<bits.Len(uint(n))))
	add := func(start, end int) {
		i := x.slot(data[start:end])
		for x.slots[i] != 0 {
			i = (i + 1) & (len(x.slots) - 1)
		}
		x.slots[i] = uint16(len(x.starts) + 1)
		x.starts = append(x.starts, uint32(start))
	}
	at := 0
	for i := range len(data) {
		if data[i] == '\n' {
			add(at, i)
			at = i + 1
		}
	}
	if at < len(data) { // the last word has no newline
		add(at, len(data))
		at = len(data) + 1
	}
	x.starts = append(x.starts, uint32(at))
	return x
}

// len returns the number of words.
func (x *ocrWordIndex) len() int { return len(x.starts) - 1 }

func (x *ocrWordIndex) word(r int) string { return x.data[x.starts[r] : x.starts[r+1]-1] }

// slot hashes w (FNV-1a) to where its search starts.
func (x *ocrWordIndex) slot(w string) int {
	h := uint32(2166136261)
	for i := 0; i < len(w); i++ {
		h = (h ^ uint32(w[i])) * 16777619
	}
	return int(h) & (len(x.slots) - 1)
}

// find returns the line number of w, its rank in a list ordered by frequency.
func (x *ocrWordIndex) find(w string) (rank int, ok bool) {
	for i := x.slot(w); x.slots[i] != 0; i = (i + 1) & (len(x.slots) - 1) {
		if r := int(x.slots[i]) - 1; x.word(r) == w {
			return r, true
		}
	}
	return 0, false
}

// has reports whether w is listed.
func (x *ocrWordIndex) has(w string) bool {
	_, ok := x.find(w)
	return ok
}

// Legal abbreviations whose slash or bracket old OCR reads as a letter:
// "u/s" (under section) as "uls", "M/s" (Messrs) as "Mis", "JJ.]" closing a
// bench line as "JJ.J". None of the misread forms is a word.
var ocrAbbreviations = map[string]string{
	"uls": "u/s", "Uls": "U/s", "rlw": "r/w", "Mis": "M/s", "MIS": "M/S",
	"Addi": "Addl", "JJ.J": "JJ.]", "JJ.j": "JJ.]", "J.J": "J.]",
}

// The "I" of "A.I.R." and "I.P.C." is read as l, T, J, 1 or L, and "IPC" often
// as "!PC" or "/PC". None of these forms is a word.
var ocrCitations = map[string]string{
	"A.LR": "A.I.R", "A.l.R": "A.I.R", "A.T.R": "A.I.R", "A.J.R": "A.I.R", "AlR": "AIR",
	"l.P.C": "I.P.C", "J.P.C": "I.P.C", "1.P.C": "I.P.C", "T.P.C": "I.P.C", "LP.C": "I.P.C",
	"lPC": "IPC", "TPC": "IPC",
}

// Joined words such as "forthe" are split before "the" after these words.
var ocrJoinedBeforeThe = map[string]bool{"of": true, "in": true, "to": true, "for": true, "and": true, "that": true, "on": true, "by": true, "with": true, "from": true, "is": true, "at": true, "if": true}

// A lone "1" is read as "I" or "l". These words come right before a number,
// and so does a month when a year follows ("April I, 1958").
var ocrBeforeNumber = map[string]bool{"no": true, "nos": true, "pw": true, "pws": true}
var ocrMonths = map[string]bool{"january": true, "february": true, "march": true, "april": true, "may": true, "june": true, "july": true, "august": true, "september": true, "october": true, "november": true, "december": true}

const (
	ocrRareMax    = 8 // a word seen more often than this is trusted as read
	ocrSupportMin = 3 // the replacement must occur at least this often
	ocrSupportX   = 3 // and this many times more often than the original
	// A one-letter difference that is not a known confusion needs more
	// support, and two confusions need more still.
	ocrEditMin = 5
	ocrEditX   = 5
	ocrTwoMin  = 10
	ocrTwoX    = 10
)

// ocrWord is one whole word of the invisible layer, in content order.
type ocrWord struct {
	field int // index of the word in the fields of all spans
	page  int
	// Where the word sits, to find its neighbors on the page. The content
	// order of a layer is not always the reading order ("1 SCC 205" with the
	// "1" listed elsewhere).
	x, baseline, size float64
}

func fixOCRLayer(pages []*pageContent) {
	// Usually each OCR word is its own span ending in a space, but some layers
	// split words into pieces ("b", "e", "twern "). Only whole words are
	// counted and corrected; a piece is never mistaken for a word.
	// The space-separated fields of every invisible span share one slice,
	// and spans and words refer to them by index. Sized up front: whole
	// scanned books have tens of thousands of spans.
	type spanFields struct {
		s      *span
		lo, hi int // the span's fields are fields[lo:hi]
	}
	n := 0
	for _, pc := range pages {
		if pc.scanned {
			n += len(pc.spans)
		}
	}
	fields := make([]string, 0, 2*n)
	spans := make([]spanFields, 0, n)
	words := make([]ocrWord, 0, n)
	f := ocrFixer{freq: map[string]int{}, caps: map[string]int{}, upper: map[string]int{}, tails: map[string]bool{}}
	heads := map[string]bool{}
	for p, pc := range pages {
		if !pc.scanned {
			continue
		}
		dropMarginMisreads(pc)
		joinOCRStrokes(pc)
		fixOCRNumbers(pc)
		dropOCRSpecks(pc, ocrGlued(pc.spans))
		glued := ocrGlued(pc.spans)
		for j := range pc.spans {
			s := &pc.spans[j]
			if s.graphics.mode != 3 {
				continue
			}
			lo := len(fields)
			for t := s.text; ; {
				i := strings.IndexByte(t, ' ')
				if i < 0 {
					fields = append(fields, t)
					break
				}
				fields = append(fields, t[:i])
				t = t[i+1:]
			}
			sf := spanFields{s, lo, len(fields)}
			last := sf.hi - sf.lo - 1
			if fields[sf.hi-1] == "" && last > 0 {
				last--
			}
			for k, w := range fields[sf.lo:sf.hi] {
				pre, core, suf := splitOCRWord(w)
				if core == "" {
					continue
				}
				// Old OCR reads a line-end hyphen as a middle dot ("appli·").
				// Elsewhere the dot is a speck. fixWord decides at a line end.
				if dot, ok := strings.CutPrefix(suf, "·"); ok && !(k == last && ocrLineEnd(pc.spans, j)) {
					suf = dot
					fields[lo+k] = pre + core + suf
				}
				if ocrBroken(suf) {
					heads[strings.ToLower(core)] = true
					words = append(words, ocrWord{lo + k, p, s.box.X + float64(k)*1e-3, spanBaseline(*s), s.size})
					continue
				}
				if k == 0 && glued[j] || lo+k == sf.hi-1 && w != "" {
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
				words = append(words, ocrWord{lo + k, p, s.box.X + float64(k)*1e-3, spanBaseline(*s), s.size})
			}
			spans = append(spans, sf)
		}
	}
	f.best = make(map[string]string, len(f.freq))
	// The rest of a word broken at a line end ("fer" after "trans-") is not a
	// word of its own. Remember every such tail so it is not "corrected".
	for w := range f.freq {
		for k := 2; k < len(w)-1; k++ {
			if heads[w[:k]] {
				f.tails[w[k:]] = true
			}
		}
	}
	// Pieces of one word ("govern ment", "sec tion") come together when the
	// document knows the whole word much better than either piece.
	for i := 0; i+1 < len(words); i++ {
		a, b := words[i], words[i+1]
		if a.page == b.page && f.pieces(fields[a.field], fields[b.field]) {
			fields[a.field], fields[b.field] = fields[a.field]+fields[b.field], ""
			i++
		}
	}
	live := words[:0]
	for _, w := range words {
		if fields[w.field] != "" {
			live = append(live, w)
		}
	}
	neighbors := ocrNeighbors(live)
	// Words a rule above rewrote (a number, a citation) are not respelled.
	fixedField := make([]bool, len(fields))
	for _, n := range neighbors {
		w := live[n.i]
		var prev, next string
		if n.prev >= 0 {
			prev = fields[live[n.prev].field]
		}
		if n.next >= 0 {
			next = fields[live[n.next].field]
		}
		if fixed := f.fixWord(fields[w.field], prev, next); fixed != fields[w.field] {
			fields[w.field], fixedField[w.field] = fixed, true
		}
	}
	f.respellWords(fields, live, neighbors, fixedField)
	f.splitWords(fields, live, neighbors, fixedField)
	for _, sf := range spans {
		if !ocrSameText(fields[sf.lo:sf.hi], sf.s.text) {
			sf.s.text = strings.Join(fields[sf.lo:sf.hi], " ")
		}
	}
	// Last, so spelling still reads "Sonajee(')" as the word "Sonajee".
	for _, pc := range pages {
		if pc.scanned {
			numberOCRFootnotes(pc)
		}
	}
}

// ocrNeighbor is word i (an index into the words) with the words before and
// after it in reading order on its page, or -1.
type ocrNeighbor struct{ i, prev, next int }

// ocrNeighbors finds each word's neighbors by position: words are grouped into
// lines by baseline, as layout does, and ordered left to right in a line.
func ocrNeighbors(words []ocrWord) []ocrNeighbor {
	out := make([]ocrNeighbor, len(words))
	for lo := 0; lo < len(words); {
		hi := lo
		for hi < len(words) && words[hi].page == words[lo].page {
			hi++
		}
		order := make([]int, hi-lo)
		for k := range order {
			order[k] = lo + k
		}
		slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(words[a].baseline, words[b].baseline) })
		// Group into lines, then sort each line by x.
		for start := 0; start < len(order); {
			end, first := start+1, words[order[start]]
			for end < len(order) && math.Abs(words[order[end]].baseline-words[order[end-1]].baseline) < math.Max(.6, math.Min(first.size, words[order[end]].size)*.25) {
				end++
			}
			slices.SortStableFunc(order[start:end], func(a, b int) int { return cmp.Compare(words[a].x, words[b].x) })
			start = end
		}
		for k, i := range order {
			n := ocrNeighbor{i: i, prev: -1, next: -1}
			if k > 0 {
				n.prev = order[k-1]
			}
			if k+1 < len(order) {
				n.next = order[k+1]
			}
			out[i] = n
		}
		lo = hi
	}
	return out
}

// ocrSameText reports whether fields joined by spaces spell text, without
// building the joined string.
func ocrSameText(fields []string, text string) bool {
	for k, field := range fields {
		if k > 0 {
			if text == "" || text[0] != ' ' {
				return false
			}
			text = text[1:]
		}
		if !strings.HasPrefix(text, field) {
			return false
		}
		text = text[len(field):]
	}
	return text == ""
}

// ocrGlued reports, per span, whether an invisible span continues a word
// from a span on its left that ended in a letter or digit without a space.
func ocrGlued(spans []span) []bool {
	glued := make([]bool, len(spans))
	for i := range spans {
		a := &spans[i]
		if a.graphics.mode != 3 || a.text == "" || !ocrAlnum(a.text[len(a.text)-1]) {
			continue
		}
		end := a.box.X + a.box.W
		for j := range spans {
			b := &spans[j]
			// A word space is about a quarter em; pieces of one word touch or overlap.
			if gap := b.box.X - end; b.graphics.mode == 3 && math.Abs(b.baseline-a.baseline) < a.size*.3 && gap > -a.size*.5 && gap < a.size*.12 {
				glued[j] = true
			}
		}
	}
	return glued
}

// ocrLineEnd reports whether no other invisible span follows span j on its line.
func ocrLineEnd(spans []span, j int) bool {
	a := &spans[j]
	for k := range spans {
		b := &spans[k]
		if k != j && b.graphics.mode == 3 && math.Abs(b.baseline-a.baseline) < a.size*.3 && b.box.X > a.box.X {
			return false
		}
	}
	return true
}

// ocrOwnLine reports whether no other invisible span shares span j's line.
func ocrOwnLine(spans []span, j int) bool {
	a := &spans[j]
	for k := range spans {
		b := &spans[k]
		if k != j && b.graphics.mode == 3 && math.Abs(b.baseline-a.baseline) < max(a.size, b.size)*.5 {
			return false
		}
	}
	return true
}

// dropOCRSpecks removes invisible spans that are dirt on the scan rather than
// words: a lone "c" (almost always a misread margin letter or speck), a lone
// letter in the side margins, and an "I"-like stroke far larger than the text.
// Margin line letters A-H, "a" and "I" are kept, and so is any one-letter
// piece of a word split across spans. Punctuation without letters or digits
// is dirt when far off the text size, in a side margin or alone on its line
// (a dot read as ","; asterisks there are a printed section break). Left on
// a line between a table's rows, such a dot makes the table read column by
// column.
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
		if s.graphics.mode == 3 && t != "" && !strings.ContainsFunc(t, func(r rune) bool { return r < 128 && ocrAlnum(byte(r)) }) && (s.size > body*1.5 || s.size < body*.6 || strings.Trim(t, "·•~@") == "" || margin && strings.Trim(t, "-\u00ad") != "" || ocrOwnLine(pc.spans, j) && !strings.Contains(t, "*")) {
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

// dropMarginSpecks cleans the text splitMargins found outside the body of a
// scanned page. Law reports print line letters (A-H) there, and older
// volumes side notes. On a side of the page without side notes, anything but
// a line letter is dirt or the page edge read as text: a stroke read as "I",
// "1" or "J", a dot read as "o". Such a speck is dropped if it has at most two
// letters or digits, and a line letter with a speck stuck to it ("·F", "E.")
// becomes the bare letter. A side has side notes when a margin word there has
// three or more letters or digits; their words, and the specks among them,
// are all kept, since a garbled side note can look like specks.
func dropMarginSpecks(margin []span, width float64) []span {
	alnum := func(s span) int {
		n := 0
		for i := range len(s.text) {
			if ocrAlnum(s.text[i]) {
				n++
			}
		}
		return n
	}
	side := func(s span) int {
		if s.box.X+s.box.W/2 < width/2 {
			return 0
		}
		return 1
	}
	var noted [2]bool // left and right
	for _, s := range margin {
		if alnum(s) > 2 {
			noted[side(s)] = true
		}
	}
	kept := margin[:0]
	for _, s := range margin {
		if noted[side(s)] {
			kept = append(kept, s)
			continue
		}
		t := strings.TrimFunc(s.text, func(r rune) bool { return r >= 128 || !ocrAlnum(byte(r)) })
		switch {
		case len(t) == 1 && t[0] >= 'A' && t[0] <= 'H':
			s.text = t + " "
		case alnum(s) <= 2:
			continue
		}
		kept = append(kept, s)
	}
	return kept
}

type ocrFixer struct {
	freq   map[string]int    // lower-case word cores of the whole document
	caps   map[string]int    // how many of those start with a capital
	upper  map[string]int    // and how many are all capitals ("IPC")
	best   map[string]string // memoized replacement per lower-case core, "" for none
	fixed  map[string]string // memoized fixWord per word, see ocrContextFree
	tails  map[string]bool
	prefix map[string]int // see prefixes
	// Candidate spellings are built here to avoid allocations; one holds
	// the first step of a two-step candidate.
	buf, one []byte
	// common lists, by length, the words frequent enough to back a
	// one-letter correction.
	common map[int][]string
	// Scratch space of respellCore, kept between words.
	respellings []ocrRespelling
	costs       ocrCostTable
}

// fixWord rewrites one space-separated word, keeping its punctuation. prev
// and next are the words around it on the page, or "".
func (f *ocrFixer) fixWord(w, prev, next string) string {
	// Most words recur, and most fix the same way wherever they stand.
	if fixed, ok := f.fixed[w]; ok {
		return fixed
	}
	fixed := f.fixWordAt(w, prev, next)
	if _, core, suf := splitOCRWord(w); ocrContextFree(core, suf) {
		if f.fixed == nil {
			f.fixed = map[string]string{}
		}
		f.fixed[w] = fixed
	}
	return fixed
}

// ocrContextFree reports whether fixWord treats a word the same between any
// neighbours. They only matter to a middle dot ending the word, to numbers
// and to the letters of numbering ("I", "II", "sec", "DJ" closing a margin
// reference), so a core of letters is free of them once one of its letters
// is one ocrNumeral never reads as a digit. Keep this in step with fixWordAt
// and ocrNumeral.
func ocrContextFree(core, suf string) bool {
	if strings.HasPrefix(suf, "·") || len(core) < 2 || !ocrAllLetters(core) ||
		strings.EqualFold(core, "sec") || strings.Trim(core, "Iil") == "" ||
		len(core) == 2 && core[0] >= 'A' && core[0] <= 'H' && strings.IndexByte("Jjl1I", core[1]) >= 0 {
		return false
	}
	n := len(core)
	if core[n-1] >= 'A' && core[n-1] <= 'H' {
		n-- // a section letter, as in "5B"
	}
	for i := range n {
		if strings.IndexByte(ocrDigitShapes, core[i]) < 0 {
			return true
		}
	}
	return false
}

// fixWordAt is fixWord without the memo.
func (f *ocrFixer) fixWordAt(w, prev, next string) string {
	pre, core, suf := splitOCRWord(w)
	// A middle dot ending a line is a hyphen, unless the word is complete
	// and the document does not know the word it makes with the next one
	// ("those· used", but "govern· ment").
	if dot, ok := strings.CutPrefix(suf, "·"); ok {
		_, after, _ := splitOCRWord(next)
		rank, whole := ocrWordRank(), strings.ToLower(core+after)
		_, listed := rank.find(strings.ToLower(core))
		_, listedWhole := rank.find(whole)
		if !listed || listedWhole || f.freq[whole] > 0 {
			return pre + core + "-" + dot
		}
		suf = dot
	}
	// A word broken at the line end is only a fragment; leave it to dehyphenation.
	if ocrBroken(suf) {
		return pre + core + suf
	}
	if a, ok := ocrCitations[core]; ok {
		return pre + a + suf
	}
	if core == "PC" && (strings.HasSuffix(pre, "!") || strings.HasSuffix(pre, "/")) {
		return pre[:len(pre)-1] + "IPC" + suf
	}
	// "J.J." is a person's initials, not a misread bench line.
	if a, ok := ocrAbbreviations[core]; ok && !(strings.Contains(core, ".") && strings.HasPrefix(suf, ".")) {
		return pre + a + suf
	}
	// Old OCR renders "W" as a backslash and "V": "\Vas", "\vhich".
	if strings.HasSuffix(pre, `\`) && (strings.HasPrefix(core, "V") || strings.HasPrefix(core, "v")) {
		pre = pre[:len(pre)-1]
		core = map[byte]string{'V': "W", 'v': "w"}[core[0]] + core[1:]
	}
	if d := ocrNumeral(pre, core, suf, prev, next); d != "" {
		return pre + d + suf
	}
	// "[2016] II S.C.R." is volume 11: reports number their volumes in digits.
	if len(core) == 2 && strings.Trim(core, "Iil") == "" && pre == "" && suf == "" && ocrReporters[ocrNorm(next)] {
		return "11"
	}
	if core == "I" || core == "l" || core == "i" {
		_, before, _ := splitOCRWord(prev)
		_, after, _ := splitOCRWord(next)
		switch {
		// The first page of a volume: "(2016) 3 S.C.R. 1". A sentence goes on
		// after the page, never right after the reporter.
		case pre == "" && ocrReporters[ocrNorm(prev)]:
			return "1" + suf
		// Sub-section numbers: "(I)" and "(l)" are "(1)".
		case core != "i" && strings.HasSuffix(pre, "(") && strings.HasPrefix(suf, ")"):
			return pre + "1" + suf
		// "(1961) I SCR 1", "No. I", "PW l", "April I, 1958".
		case pre == "" && ocrReporters[ocrNorm(next)]:
			return "1" + suf
		// "[1978] I S.C.C. 622": the volume after a bracketed year.
		case pre == "" && ocrYear(before) && (strings.HasSuffix(prev, ")") || strings.HasSuffix(prev, "]")):
			return "1" + suf
		case pre == "" && ocrBeforeNumber[strings.ToLower(before)]:
			return "1" + suf
		case pre == "" && ocrMonths[strings.ToLower(before)] && after != "" && ocrDigits(after):
			return "1" + suf
		}
	}
	// "(1988) 3 sec 410" cites the SCC reports; "Sec." with its dot is a
	// section, and its number follows it. A volume before it is enough.
	if strings.EqualFold(core, "sec") && pre == "" && suf == "" {
		_, before, bSuf := splitOCRWord(prev)
		if before != "" && len(before) <= 2 && ocrDigits(before) && bSuf == "" {
			return "SCC"
		}
		_, after, _ := splitOCRWord(next)
		if before != "" && ocrDigits(before) && after != "" && ocrDigits(after) {
			return "SCC"
		}
	}
	if c, s, ok := mendShapes(core, suf); ok {
		return pre + c + s
	}
	if !ocrCandidate(core) {
		return pre + core + suf
	}
	lower := strings.ToLower(core)
	if head, rest, ok := f.joined(lower, suf); ok {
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
// followed by any word or a number ("ofthe", "oflndia", "of2016"), a short
// function word followed by "the" ("forthe", "thatthe"), or by the "s." that
// abbreviates "section" ("ands. 302").
func (f *ocrFixer) joined(w, suf string) (string, string, bool) {
	if f.freq[w] > ocrRareMax || ocrConfusable().has(w) || !ocrPlain(w) {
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
	if head, ok := strings.CutSuffix(w, "s"); ok && ocrJoinedBeforeThe[head] && strings.HasPrefix(suf, ".") {
		return head, "s", true
	}
	return "", "", false
}

// pieces reports whether a and b are two pieces of one word.
func (f *ocrFixer) pieces(a, b string) bool {
	_, coreA, sufA := splitOCRWord(a)
	preB, coreB, _ := splitOCRWord(b)
	if sufA != "" || preB != "" || !ocrAllLetters(coreA) || !ocrAllLetters(coreB) {
		return false
	}
	// The words are looked up in lower case without building new strings.
	f.buf = f.buf[:0]
	for _, w := range [2]string{coreA, coreB} {
		for i := 0; i < len(w); i++ {
			f.buf = append(f.buf, w[i]|0x20) // ASCII letters only
		}
	}
	whole := f.buf
	n := f.freq[string(whole)]
	if n < ocrSupportMin || n < ocrSupportX*f.freq[string(whole[:len(coreA)])] || n < ocrSupportX*f.freq[string(whole[len(coreA):])] {
		return false
	}
	// Two real words stay apart unless the whole is a real word too.
	rank := ocrWordRank()
	_, listedA := rank.find(string(whole[:len(coreA)]))
	_, listedB := rank.find(string(whole[len(coreA):]))
	_, listed := rank.find(string(whole))
	return listed || !listedA || !listedB
}

// prefixes maps every start of a document word used at least ocrSupportMin
// times to the highest count among the words that start with it. A candidate
// spelling whose unchanged start is not there cannot be supported, so the
// confusion searches stop early.
func (f *ocrFixer) prefixes() map[string]int {
	if f.prefix == nil {
		size := 0
		for v, m := range f.freq {
			if m >= ocrSupportMin {
				size += len(v) + 1
			}
		}
		f.prefix = make(map[string]int, size)
		for v, m := range f.freq {
			if m < ocrSupportMin {
				continue
			}
			for k := 0; k <= len(v); k++ {
				f.prefix[v[:k]] = max(f.prefix[v[:k]], m)
			}
		}
	}
	return f.prefix
}

// replacement returns the lower-case word a rare word should become, or "".
func (f *ocrFixer) replacement(w string) string {
	// No rule rewrites a word this common; most words end here.
	if f.freq[w] > ocrRareMax {
		return ""
	}
	if b, ok := f.best[w]; ok {
		return b
	}
	b := f.confusion(w)
	if b == "" {
		b = f.nearest(w)
	}
	if b == "" {
		b = f.twoConfusions(w)
	}
	if b == "" {
		b = f.listed(w)
	}
	f.best[w] = b
	return b
}

// confusion finds a much more frequent document word that one OCR confusion
// turns w into.
func (f *ocrFixer) confusion(w string) string {
	// A wildcard at either end may be junk after a complete word ("State~"),
	// so the word without it must be rare too.
	n, bare := f.freq[w], strings.Trim(w, "~•")
	if bare != w {
		n = max(n, f.freq[bare])
	}
	// Short words with a slash are abbreviations such as "u/s" or "M/s".
	if n > ocrRareMax || len(w) < 2 || ocrConfusable().has(bare) || f.tails[w] || strings.Contains(w, "/") && len(w) <= 4 {
		return ""
	}
	need := max(ocrSupportMin, ocrSupportX*n)
	best, bestN := "", 0
	consider := func(v []byte) {
		m := f.freq[string(v)]
		if m >= ocrSupportMin && m >= ocrSupportX*n && (m > bestN || m == bestN && string(v) < best) && ocrPlain(string(v)) {
			best, bestN = string(v), m
		}
	}
	for i := 0; i < len(w) && f.prefixes()[w[:i]] >= need; i++ {
		for _, c := range ocrConfusionsAt[w[i]] {
			if strings.HasPrefix(w[i:], c[0]) {
				f.buf = append(append(append(f.buf[:0], w[:i]...), c[1]...), w[i+len(c[0]):]...)
				consider(f.buf)
			}
		}
		for _, wild := range ocrWilds {
			if strings.HasPrefix(w[i:], wild) {
				for c := byte('a'); c <= 'z'; c++ {
					f.buf = append(append(append(f.buf[:0], w[:i]...), c), w[i+len(wild):]...)
					consider(f.buf)
				}
			}
		}
	}
	return best
}

// twoConfusions finds a document word that two OCR confusions turn a rare
// unlisted word into ("tl1e", "cou11"). Two changes need more support than one.
func (f *ocrFixer) twoConfusions(w string) string {
	n := f.freq[w]
	if n > ocrRareMax || len(w) < 3 || !ocrPlain(w) || ocrConfusable().has(w) || f.tails[w] {
		return ""
	}
	if ocrWordRank().has(w) {
		return ""
	}
	need := max(ocrTwoMin, ocrTwoX*n)
	// The first change leaves the start of w before it, and starts of w are
	// supported up to a length: support only shrinks as a start grows.
	prefixes := f.prefixes()
	supported := 0 // the first start of w without the support
	for supported <= len(w) && prefixes[w[:supported]] >= need {
		supported++
	}
	best, bestN, second := "", 0, 0
	for i := 0; i < len(w); i++ {
		for _, c := range ocrConfusionsAt[w[i]] {
			if !strings.HasPrefix(w[i:], c[0]) {
				continue
			}
			f.one = append(append(append(f.one[:0], w[:i]...), c[1]...), w[i+len(c[0]):]...)
			for j := 0; j < len(f.one) && (j <= i && j < supported || j > i && prefixes[string(f.one[:j])] >= need); j++ {
				for _, d := range ocrConfusionsAt[f.one[j]] {
					if len(f.one)-j < len(d[0]) || string(f.one[j:j+len(d[0])]) != d[0] {
						continue
					}
					f.buf = append(append(append(f.buf[:0], f.one[:j]...), d[1]...), f.one[j+len(d[0]):]...)
					m := f.freq[string(f.buf)]
					switch {
					case m <= second || string(f.buf) == best || !ocrAllLetters(string(f.buf)):
					case m > bestN:
						best, bestN, second = string(f.buf), m, bestN
					default:
						second = m
					}
				}
			}
		}
	}
	if bestN >= ocrTwoMin && bestN >= ocrTwoX*max(n, 1) && 2*second <= bestN {
		return best
	}
	return ""
}

// nearest finds a much more frequent document word one letter away from a
// rare unlisted word: a letter misread in an unusual way ("ihe", "coult") or
// lost ("cour"). Dropping a letter is not tried; it mostly turns real words
// into other words ("bin", "aboard"), and neither is adding an inflection
// ("cook", "commute") or reading "s" as "d" ("snd"). A digit only stands for
// a letter when it looks like one and does not end the word ("t1e", but not
// "no2").
func (f *ocrFixer) nearest(w string) string {
	n := f.freq[w]
	if n > ocrRareMax || len(w) < 2 || !ocrPlain(w) || ocrConfusable().has(w) || f.tails[w] || ocrDigits(w) {
		return ""
	}
	if ocrWordRank().has(w) {
		return ""
	}
	if f.common == nil {
		f.common = map[int][]string{}
		for v, m := range f.freq {
			if m >= ocrEditMin && ocrPlain(v) {
				f.common[len(v)] = append(f.common[len(v)], v)
			}
		}
	}
	digits := strings.ContainsAny(w, "0123456789")
	best, bestN, second := "", 0, 0
	try := func(v string) {
		m := f.freq[v]
		if m > bestN {
			best, bestN, second = v, m, bestN
		} else if m > second {
			second = m
		}
	}
	if len(w) >= 3 {
		for _, v := range f.common[len(w)] {
			if v == w {
				continue // a rare word may itself be common enough to back others
			}
			i := 0
			for w[i] == v[i] {
				i++
			}
			if w[i+1:] != v[i+1:] || !ocrLetter(v[i]) {
				continue
			}
			if digits && (w[i] == '0' || w[i] == '1') && i < len(w)-1 || !digits && ocrLetter(w[i]) && !(w[i] == 's' && v[i] == 'd') {
				try(v)
			}
		}
	}
	if !digits {
		for _, v := range f.common[len(w)+1] {
			i := 0
			for i < len(w) && w[i] == v[i] {
				i++
			}
			if w[i:] == v[i+1:] && ocrLetter(v[i]) && !(i == len(w) && (v[i] == 's' || v[i] == 'd')) {
				try(v)
			}
		}
	}
	if bestN >= ocrEditX*max(n, 1) && 2*second <= bestN {
		return best
	}
	return ""
}

// listed corrects a word the document gives no evidence for: it becomes the
// most common listed word one OCR confusion away, unless another listed word
// nearly as common is also one confusion away.
func (f *ocrFixer) listed(w string) string {
	if f.freq[w] > 2 || len(w) < 4 || ocrConfusable().has(w) || f.tails[w] || !ocrPlain(w) {
		return ""
	}
	// Digits only count as letters inside a word ("se1vice"), not in "123a".
	for i := 0; i < len(w); i++ {
		if !ocrLetter(w[i]) && (w[i] != '0' && w[i] != '1' || i == 0 || i == len(w)-1) {
			return ""
		}
	}
	rank := ocrWordRank()
	if rank.has(w) {
		return ""
	}
	best, r0, r1 := "", rank.len(), rank.len()
	for i := 0; i < len(w); i++ {
		for _, c := range ocrConfusionsAt[w[i]] {
			if !strings.HasPrefix(w[i:], c[0]) {
				continue
			}
			f.buf = append(append(append(f.buf[:0], w[:i]...), c[1]...), w[i+len(c[0]):]...)
			r, ok := rank.find(string(f.buf))
			switch {
			case !ok || string(f.buf) == best:
			case r < r0:
				best, r0, r1 = string(f.buf), r, r0
			case r < r1:
				r1 = r
			}
		}
	}
	// Ranks grow fast in the long tail, hence the offset.
	if best != "" && r1 >= 4*(r0+50) {
		return best
	}
	return ""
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

// ocrAllLetters reports whether a word is only ASCII letters.
func ocrAllLetters(w string) bool {
	for i := 0; i < len(w); i++ {
		if !ocrLetter(w[i]) {
			return false
		}
	}
	return w != ""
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
func ocrDigit(c byte) bool  { return c >= '0' && c <= '9' }
func ocrAlnum(c byte) bool  { return ocrLetter(c) || ocrDigit(c) }
func ocrDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ocrReporters are law reports whose volume number follows a year: "(1961) 1 SCR 631".
var ocrReporters = map[string]bool{"scr": true, "scc": true, "scj": true, "elt": true, "kb": true, "qb": true, "wlr": true, "scale": true}

// ocrYear reports whether a core is a four-digit year.
func ocrYear(s string) bool {
	return len(s) == 4 && (s[0] == '1' || s[0] == '2') && ocrDigits(s)
}

// ocrNorm lower-cases a word and drops everything but letters and digits.
func ocrNorm(w string) string {
	var b []byte
	for i := 0; i < len(w); i++ {
		if c := w[i]; ocrAlnum(c) {
			b = append(b, c|0x20)
		}
	}
	return string(b)
}

// ocrWordBreak reports whether two neighbouring invisible spans are separate
// words although they touch or overlap. The OCR boxes of "125/-" and "per"
// overlap by a pixel, so the gap test alone glues them. A span that ends in
// punctuation other than an opening bracket or quote cannot be the first
// piece of a word (glued pieces are cut at letters, see ocrGlued).
func ocrWordBreak(a, b span) bool {
	if a.graphics == nil || b.graphics == nil || a.graphics.mode != 3 || b.graphics.mode != 3 || a.text == "" || b.text == "" {
		return false
	}
	last := a.text[len(a.text)-1]
	if last == ' ' || ocrAlnum(last) || strings.IndexByte("([{\"'`“‘", last) >= 0 || last >= 0x80 {
		return false
	}
	return b.box.X-a.box.X-a.box.W > -a.size*.5
}

// dropMarginMisreads removes the misread ones among the line letters of law
// reports. The margin letters A-H sit in one column; the scanner often reads
// one as "I", "8", "0", "o" or a dot. A short invisible span in that column,
// with a visible gap before the text of its line, is such a misread, not a
// word. The letters themselves stay: cleanMargins and splitMargins know them.
func dropMarginMisreads(pc *pageContent) {
	var xs []float64
	for _, s := range pc.spans {
		if ocrMarginLetter(s) {
			xs = append(xs, s.box.X)
		}
	}
	if len(xs) < 3 {
		return
	}
	sort.Float64s(xs)
	column := xs[len(xs)/2]
	kept := pc.spans[:0]
	for j, s := range pc.spans {
		t := strings.TrimSpace(s.text)
		if s.graphics.mode == 3 && len(t) == 1 && !ocrMarginLetter(s) && math.Abs(s.box.X-column) < s.size*.8 && ocrAlone(pc.spans, j) {
			continue
		}
		kept = append(kept, s)
	}
	pc.spans = kept
}

// ocrMarginLetter reports whether s is one capital A-H, a line letter.
func ocrMarginLetter(s span) bool {
	t := strings.TrimSpace(s.text)
	return s.graphics.mode == 3 && len(t) == 1 && t[0] >= 'A' && t[0] <= 'H' && strings.HasSuffix(s.text, " ")
}

// ocrAlone reports whether the next invisible span on span j's line starts
// at least a text size after it ends, or there is none.
func ocrAlone(spans []span, j int) bool {
	a := &spans[j]
	end := a.box.X + a.box.W
	for k := range spans {
		b := &spans[k]
		if k != j && b.graphics.mode == 3 && math.Abs(b.baseline-a.baseline) < a.size*.3 && b.box.X > a.box.X && b.box.X-end < a.size {
			return false
		}
	}
	return true
}

// joinOCRStrokes repairs numbers that the OCR cut into two words. A first
// digit read as a stroke ("I 951" for "1951") touches the next span, which a
// real word never does. A year is split after its century ("20 16"); the gap
// there is as wide as a word space, so only the digits tell. Before letters a
// stray stroke ("I he" for "the") is left alone: gluing or dropping it both
// measured worse.
func joinOCRStrokes(pc *pageContent) {
	drop := map[int]bool{}
	// Backwards, so a stroke is joined to its digits before the century in
	// front of them looks at them ("20", "I", "0." is 2010).
	for j := len(pc.spans) - 1; j >= 0; j-- {
		a := &pc.spans[j]
		t := strings.TrimSpace(a.text)
		if a.graphics.mode != 3 || !strings.HasSuffix(a.text, " ") {
			continue
		}
		stroke := len(t) == 1 && strings.IndexByte("Iil1|", t[0]) >= 0
		century := t == "19" || t == "20"
		if !stroke && !century {
			continue
		}
		end := a.box.X + a.box.W
		for k := range pc.spans {
			b := &pc.spans[k]
			gap := b.box.X - end
			if k == j || b.graphics.mode != 3 || math.Abs(b.baseline-a.baseline) > a.size*.3 || b.box.X <= a.box.X || gap > a.size*.4 || gap < -a.size*.5 {
				continue
			}
			switch {
			case stroke && gap <= a.size*.12 && ocrDigit(b.text[0]):
				b.text = "1" + b.text
				drop[j] = true
				k = len(pc.spans)
			case century && len(b.text) >= 2 && ocrDigit(b.text[0]) && ocrDigit(b.text[1]) && (len(b.text) == 2 || !ocrDigit(b.text[2])):
				b.text = t + b.text
				drop[j] = true
				k = len(pc.spans)
			}
		}
	}
	if len(drop) == 0 {
		return
	}
	kept := pc.spans[:0]
	for j, s := range pc.spans {
		if !drop[j] {
			kept = append(kept, s)
		}
	}
	pc.spans = kept
}
