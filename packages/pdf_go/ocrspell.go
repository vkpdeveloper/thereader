package pdfextractor

import (
	"cmp"
	_ "embed"
	"encoding/binary"
	"math"
	"math/bits"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Misreads that are not words at all ("ho11se", "accordtngly", "intrcxluced")
// are corrected with a noisy-channel model. A word the document uses at most
// once and the corpus lexicon does not know is compared with the lexicon
// words a few edits away. Each candidate scores how common it is next to the
// neighbouring words, minus what its edits cost: the cost of a misread
// learned from scanned reports ("rn" read for "m" is cheap, "q" for "w" is
// not). It replaces the word only if it beats the word itself, scored by how
// word-like its letters are. Names and other real words missing from the
// lexicon spell like words and stay; "ho11se" does not.
//
// The data comes from the text of 832 born-digital Supreme Court reports and
// the misreads of scanned ones, see data/README.md. It is read in place from
// the embedded bytes; only the confusion tables and the letter sets of the
// lexicon index are built, once per process and on the first misread.

const (
	ocrLMMaxLen = 24 // longer words are not corrected
	// Unknown edits cost this much (in nats); a read byte that is not a letter
	// or digit is a cheaper speck or misread shape.
	ocrEditCost      = 13
	ocrJunkSubCost   = 4
	ocrJunkExtraCost = 6
	// Prior odds that a word missing from the lexicon is real, higher for
	// capitalized words since most of them are names.
	ocrUnlistedLower   = 0.02
	ocrUnlistedCapital = 0.1
	// Bigram smoothing: weight of the unigram estimate, and the count below
	// which bigrams are not listed.
	ocrBigramMu  = 500
	ocrBigramMin = 20
)

// ocrInflections end a candidate that differs from the read word only by
// them ("rule" and "rules"); the read word is probably right, so it is no
// candidate.
var ocrInflections = []string{"s", "es", "d", "ed", "e", "r", "er", "ers", "ing", "ly", "n"}

// The lexicon: every lower-case word seen at least twice in the corpus, with
// its count. Lines are sorted by word length, then alphabetically, and counts
// have six digits, so the words of one length are fixed-width records that
// can be binary searched in place. The header line holds the corpus size and
// the number of words of each length.
//
//go:embed data/ocr-lexicon.txt
var ocrLexiconData string

// The index of the lexicon records, four arrays in little-endian order: the
// letters of each record (ocrLetters), a uint64; for each word length, the
// numbers of its records ordered by last letter, then word, a uint16; where the
// pairs of each record start in ocrBigramData, and where the last end, a
// uint32; and for each word length, where its records with each first letter
// start (27 offsets, the last the number of records), then the same in the
// order of last letters, a uint16. A search scans the words with the same
// first or last letter without reading them.
//
//go:embed data/ocr-lexicon.bin
var ocrLexiconIndex []byte

type ocrLexicon struct {
	data  string
	total float64
	// Per word length, the byte offset of its first record, the number of
	// records before it, and its number of records.
	byLen         []struct{ start, first, n int }
	pairs, starts []byte // arrays of ocrLexiconIndex
	// The letters of every record, and per word length again in the order of
	// last letters next to their record numbers (ends). near scans them for
	// every misread, so they are decoded from the index once.
	letters, endLetters []uint64
	ends                []uint16
}

var ocrLex = sync.OnceValue(func() *ocrLexicon {
	header, data, _ := strings.Cut(ocrLexiconData, "\n")
	fields := strings.Fields(header) // "#", "words", total, "lengths", counts...
	total, _ := strconv.Atoi(fields[2])
	l := &ocrLexicon{data: data, total: float64(total)}
	off, first := 0, 0
	for n, field := range fields[4:] {
		count, _ := strconv.Atoi(field)
		l.byLen = append(l.byLen, struct{ start, first, n int }{off, first, count})
		off += count * (n + 8)
		first += count
	}
	l.letters = make([]uint64, first)
	for i := range l.letters {
		l.letters[i] = binary.LittleEndian.Uint64(ocrLexiconIndex[8*i:])
	}
	l.ends = make([]uint16, first)
	l.endLetters = make([]uint64, first)
	for _, s := range l.byLen {
		for k := s.first; k < s.first+s.n; k++ {
			l.ends[k] = binary.LittleEndian.Uint16(ocrLexiconIndex[8*first+2*k:])
			l.endLetters[k] = l.letters[s.first+int(l.ends[k])]
		}
	}
	l.pairs = ocrLexiconIndex[10*first : 14*first+4]
	l.starts = ocrLexiconIndex[14*first+4:]
	return l
})

func (l *ocrLexicon) record(n, i int) string {
	off := l.byLen[n].start + i*(n+8)
	return l.data[off : off+n+7]
}

// group returns the records lo to hi of length n whose first letter
// (order 0, in record order) or last letter (order 1, in the order of last
// letters) is c.
func (l *ocrLexicon) group(n, order int, c byte) (lo, hi int) {
	if c < 'a' || c > 'z' {
		return 0, 0
	}
	at := 2 * (54*n + 27*order + int(c-'a'))
	return int(binary.LittleEndian.Uint16(l.starts[at:])), int(binary.LittleEndian.Uint16(l.starts[at+2:]))
}

// find returns the number of the record of w among all records and how often
// the corpus uses w, or -1 and 0 for an unlisted word.
func (l *ocrLexicon) find(w string) (rec, count int) {
	n := len(w)
	if n == 0 || n >= len(l.byLen) {
		return -1, 0
	}
	lo, hi := l.group(n, 0, w[0])
	i := lo + sort.Search(hi-lo, func(i int) bool { return l.record(n, lo+i)[:n] >= w })
	if i == hi || l.record(n, i)[:n] != w {
		return -1, 0
	}
	count, _ = strconv.Atoi(l.record(n, i)[n+1:])
	return l.byLen[n].first + i, count
}

// after returns the pair lines of ocrBigramData for the words seen after the
// word of record rec.
func (l *ocrLexicon) after(rec int) string {
	if rec < 0 {
		return ""
	}
	return ocrBigramData[binary.LittleEndian.Uint32(l.pairs[4*rec:]):binary.LittleEndian.Uint32(l.pairs[4*rec+4:])]
}

// near calls found for every lexicon word within maxD edits of w that shares
// its first or its last letter and is at most two letters longer or shorter,
// with its record number, corpus count and edit distance. Real misreads
// rarely change both ends or the length by more, and so only a small part of
// the lexicon is looked at.
func (l *ocrLexicon) near(w string, maxD int, found func(word string, rec, count, d int)) {
	letters := ocrLetters(w)
	var peq [26]uint64 // the positions of each letter in w
	for i := 0; i < len(w); i++ {
		if c := w[i] - 'a'; c < 26 {
			peq[c] |= 1 << i
		}
	}
	for n := max(1, len(w)-min(maxD, 2)); n <= min(len(l.byLen)-1, len(w)+min(maxD, 2)); n++ {
		s := l.byLen[n]
		// Each edit takes at most one letter from a word and adds at most
		// one, and a change of length takes an edit that does only one of
		// them. This check is much cheaper than the edit distance.
		limit := 2*maxD - max(n-len(w), len(w)-n)
		similar := func(m uint64) bool {
			return bits.OnesCount64(m^letters) <= limit && bits.OnesCount64(letters&^m) <= maxD && bits.OnesCount64(m&^letters) <= maxD
		}
		try := func(i int) {
			r := l.record(n, i)
			if d := ocrEditDistance(&peq, len(w), r[:n]); d <= maxD {
				c, _ := strconv.Atoi(r[n+1:])
				found(r[:n], s.first+i, c, d)
			}
		}
		lo, hi := l.group(n, 0, w[0])
		for i, m := range l.letters[s.first+lo : s.first+hi] {
			if similar(m) {
				try(lo + i)
			}
		}
		a, b := l.group(n, 1, w[len(w)-1])
		ends := l.ends[s.first+a : s.first+b]
		for k, m := range l.endLetters[s.first+a : s.first+b] {
			// Records from lo to hi have been tried already.
			if i := int(ends[k]); similar(m) && (i < lo || i >= hi) {
				try(i)
			}
		}
	}
}

// ocrLetters returns the letters of w as bits: c for each letter c it has,
// 32+c for each it has twice or more, and 26 for any non-letter.
func ocrLetters(w string) uint64 {
	var m uint64
	for i := 0; i < len(w); i++ {
		if c := w[i]; c >= 'a' && c <= 'z' {
			m |= (m & (1 << (c - 'a'))) << 32 // seen before
			m |= 1 << (c - 'a')
		} else {
			m |= 1 << 26
		}
	}
	return m
}

// ocrEditDistance returns the Levenshtein distance of the word whose letter
// positions are peq, of length m, and b, with Myers' bit-parallel algorithm:
// each bit of pv and mv says whether a cell of the current column of the
// distance table is one more or one less than the cell above.
func ocrEditDistance(peq *[26]uint64, m int, b string) int {
	pv, mv, d := ^uint64(0), uint64(0), m
	for j := 0; j < len(b); j++ {
		eq := peq[b[j]-'a']
		xv := eq | mv
		xh := ((eq & pv) + pv) ^ pv | eq
		ph := mv | ^(xh | pv)
		mh := pv & xh
		// The last cell of the column changes by +1, -1 or 0.
		d += int(ph>>(m-1)&1) - int(mh>>(m-1)&1)
		ph = ph<<1 | 1
		mh <<= 1
		pv = mh | ^(xv | ph)
		mv = ph & xv
	}
	return d
}

// Word pairs seen at least ocrBigramMin times in the corpus: for each lexicon
// record in turn, the words seen right after its word, as "word count" lines
// in order; the lexicon index holds where they start. Punctuation between two
// words ends a pair.
//
//go:embed data/ocr-bigrams.txt
var ocrBigramData string

// ocrPairCount returns how often the corpus has word b right after the word
// whose pair lines are lines (see ocrLexicon.after), or 0 when the pair is not
// listed.
func ocrPairCount(lines, b string) int {
	word := func(line string) string { return line[:strings.IndexByte(line, ' ')] }
	i := ocrSeek(lines, func(line string) bool { return word(line) < b })
	if i == len(lines) {
		return 0
	}
	w, count, _ := strings.Cut(lines[i:i+strings.IndexByte(lines[i:], '\n')], " ")
	if w != b {
		return 0
	}
	n, _ := strconv.Atoi(count)
	return n
}

// ocrSeek returns the offset of the first of the sorted lines for which
// before is false, or len(lines).
func ocrSeek(lines string, before func(line string) bool) int {
	// lo and hi are line starts; the line holding mid is compared.
	lo, hi := 0, len(lines)
	for lo < hi {
		mid := (lo + hi) / 2
		start := strings.LastIndexByte(lines[:mid], '\n') + 1
		end := start + strings.IndexByte(lines[start:], '\n')
		if before(lines[start:end]) {
			lo = end + 1
		} else {
			hi = start
		}
	}
	return lo
}

// Letter trigram costs of the corpus words: line 27*a+b, for the letters a
// and b before a position ("^" before the start is 0, then a-z), holds one
// byte per following letter a-z, the word end, and anything else. A byte is
// 33 plus four times the cost in nats.
//
//go:embed data/ocr-letters.txt
var ocrLetterData string

// ocrWordCost is how unlike a word w (lower case) looks, in nats: the cost of
// spelling it letter by letter under the corpus trigram model. A position
// after a non-letter costs a flat ln 30, as in the model's smoothing.
func ocrWordCost(w string) float64 {
	sym := func(c byte) int {
		if c >= 'a' && c <= 'z' {
			return int(c-'a') + 1
		}
		return -1
	}
	var cost float64
	a, b := 0, 0
	for i := 0; i <= len(w); i++ {
		next := 26 // word end
		if i < len(w) {
			next = 27
			if s := sym(w[i]); s > 0 {
				next = s - 1
			}
		}
		if a < 0 || b < 0 {
			cost += math.Log(30)
		} else {
			cost += float64(ocrLetterData[(27*a+b)*29+next]-33) / 4
		}
		a = b
		if i < len(w) {
			b = sym(w[i])
		}
	}
	return cost
}

// How the scanner misreads letters, learned from the development half of the
// scanned-page benchmark: "true<TAB>read<TAB>cost" lines, the cost being
// -ln P(read | true) in nats, either side up to two characters and possibly
// empty. See data/README.md.
//
//go:embed data/ocr-confusions.txt
var ocrConfusionData string

type ocrShape struct {
	meant, read string
	cost        float32
}

type ocrChannel struct {
	sub   [26][256]float32 // a letter read as one byte
	lost  [26]float32      // a letter not read at all
	extra [256]float32     // a byte read where there was no letter
	// Longer shapes ("rn" read for "m"), by the first byte read, and shapes
	// lost entirely by their first letter.
	longer [256][]ocrShape
	gone   [26][]ocrShape
	// The least any edit costs per letter it changes, so a word d edits
	// away costs at least d times as much.
	perEdit float32
}

var ocrChannelCosts = sync.OnceValue(func() *ocrChannel {
	c := &ocrChannel{}
	for b := range 256 {
		cost := float32(ocrEditCost)
		if b >= 0x80 || !ocrAlnum(byte(b)) {
			cost = ocrJunkExtraCost
		}
		c.extra[b] = cost
	}
	for a := range 26 {
		c.lost[a] = ocrEditCost
		for b := range 256 {
			c.sub[a][b] = ocrEditCost
			if b >= 0x80 || !ocrAlnum(byte(b)) {
				c.sub[a][b] = ocrJunkSubCost
			}
		}
	}
	c.perEdit = ocrJunkSubCost
	for line := range strings.Lines(ocrConfusionData) {
		meant, rest, _ := strings.Cut(line, "\t")
		read, v, _ := strings.Cut(rest, "\t")
		whole, tenths, _ := strings.Cut(strings.TrimSuffix(v, "\n"), ".") // "3.8"
		w, _ := strconv.Atoi(whole)
		t, _ := strconv.Atoi(tenths)
		cost := float32(w) + float32(t)/10
		c.perEdit = min(c.perEdit, cost/float32(max(len(meant), len(read))))
		switch {
		case len(meant) == 1 && len(read) == 1:
			c.sub[meant[0]-'a'][read[0]] = cost
		case len(meant) == 1 && read == "":
			c.lost[meant[0]-'a'] = cost
		case meant == "" && len(read) == 1:
			c.extra[read[0]] = cost
		case read == "":
			c.gone[meant[0]-'a'] = append(c.gone[meant[0]-'a'], ocrShape{meant, read, cost})
		case len(c.longer[read[0]]) < 64: // see shapesAt; the cheapest come first
			c.longer[read[0]] = append(c.longer[read[0]], ocrShape{meant, read, cost})
		}
	}
	return c
})

// ocrCostTable is the table ocrChannel.cost works in: entry [i][j] is the
// cheapest way to read the first i letters of the word as the first j of
// the misread.
type ocrCostTable [ocrLMMaxLen + 4][ocrLMMaxLen + 1]float32

// cost returns the cheapest way, in nats, that the scanner reads word w (lower
// case letters) as read, or math.MaxFloat32 if that costs limit or more.
// shapes are the longer shapes read at each position of read (see shapesAt).
// d is scratch space: only the part the two words span is set and read, so
// one table serves every call and need not be cleared.
func (c *ocrChannel) cost(w, read string, shapes *[ocrLMMaxLen + 1]uint64, limit float32, d *ocrCostTable) float32 {
	if len(w) >= len(d) || len(read) >= len(d[0]) {
		return math.MaxFloat32
	}
	for i := range len(w) + 1 {
		for j := range len(read) + 1 {
			d[i][j] = math.MaxFloat32
		}
	}
	d[0][0] = 0
	for i := 0; i <= len(w); i++ {
		// Every way on passes through row i or, by a two-letter shape,
		// row i+1; once all of them cost too much, so does the word.
		if slices.Min(d[i][:len(read)+1]) >= limit && (i == len(w) || slices.Min(d[i+1][:len(read)+1]) >= limit) {
			return math.MaxFloat32
		}
		for j := 0; j <= len(read); j++ {
			x := d[i][j]
			if x >= limit { // no way on through here costs less
				continue
			}
			if i < len(w) {
				a := w[i] - 'a'
				d[i+1][j] = min(d[i+1][j], x+c.lost[a])
				for _, s := range c.gone[a] {
					if ocrAt(w, i, s.meant) {
						d[i+len(s.meant)][j] = min(d[i+len(s.meant)][j], x+s.cost)
					}
				}
				if j < len(read) {
					step := c.sub[a][read[j]]
					if w[i] == read[j] {
						step = 0
					}
					d[i+1][j+1] = min(d[i+1][j+1], x+step)
				}
			}
			if j < len(read) {
				d[i][j+1] = min(d[i][j+1], x+c.extra[read[j]])
				for at := shapes[j]; at != 0; at &= at - 1 {
					s := &c.longer[read[j]][bits.TrailingZeros64(at)]
					if ocrAt(w, i, s.meant) {
						d[i+len(s.meant)][j+len(s.read)] = min(d[i+len(s.meant)][j+len(s.read)], x+s.cost)
					}
				}
			}
		}
	}
	if x := d[len(w)][len(read)]; x < limit {
		return x
	}
	return math.MaxFloat32
}

// shapesAt returns, per position of read, the set of longer shapes read
// there, as bits over the shapes listed for the byte there.
func (c *ocrChannel) shapesAt(read string) (at [ocrLMMaxLen + 1]uint64) {
	for j := range min(len(read), len(at)) {
		for k, s := range c.longer[read[j]] {
			if ocrAt(read, j, s.read) {
				at[j] |= 1 << k
			}
		}
	}
	return at
}

// ocrAt reports whether w has s at offset i.
func ocrAt(w string, i int, s string) bool {
	if len(w)-i < len(s) {
		return false
	}
	for k := range len(s) {
		if w[i+k] != s[k] {
			return false
		}
	}
	return true
}

// ocrJunk are the bytes besides letters and digits that a misread word may
// hold: specks and shapes read in place of letters. Non-ASCII bytes count too.
const ocrJunk = "\\\"'`,(){}[]?&$<>%*+=#@^|;:!/~_."

// respellable reports whether a word core may be a misread word: letters with
// digits, specks or misread shapes, but not initials or numbers ("S.C.R.",
// "12.3.1990"), two known words run together over a dot ("Court.was",
// another fix's business) or a contraction.
func respellable(core string) bool {
	letter := false
	for i := 0; i < len(core); i++ {
		c := core[i]
		switch {
		case ocrLetter(c):
			letter = true
		case ocrDigit(c), c >= 0x80, strings.IndexByte(ocrJunk, c) >= 0:
		default:
			return false
		}
	}
	if !letter || len(core) < 2 || len(core) > ocrLMMaxLen {
		return false
	}
	lower := strings.ToLower(core)
	for _, end := range []string{"'s", "'t", "'re", "'ve", "'ll", "'d", "'m"} {
		if strings.HasSuffix(lower, end) {
			return false
		}
	}
	if ocrDigit(lower[0]) && ocrDigit(lower[1]) || len(lower) <= 4 && strings.ContainsAny(lower, "/!") {
		return false
	}
	// Ordinals: "19th", "1st", "22nd".
	if n := strings.TrimLeft(lower, "0123456789"); n != lower && (n == "st" || n == "nd" || n == "rd" || n == "th" || n == "d") {
		return false
	}
	if !strings.Contains(core, ".") {
		return true
	}
	initials, words := true, true
	for p := range strings.SplitSeq(lower, ".") {
		if p == "" {
			continue
		}
		if ocrDigits(p) {
			return false
		}
		letters := 0
		for i := 0; i < len(p); i++ {
			if ocrLetter(p[i]) {
				letters++
			}
		}
		initials = initials && letters <= 2
		_, n := ocrLex().find(p)
		words = words && len(p) >= 2 && n > 0
	}
	return !initials && !words
}

// respellWords corrects the misread words of the layer once the other fixes
// are done, so that each word sees its corrected neighbours. A word broken at
// a line end is corrected together with its rest, the word layout will make
// of them.
func (f *ocrFixer) respellWords(fields []string, words []ocrWord, neighbors []ocrNeighbor, fixed []bool) {
	field := func(i int) string {
		if i < 0 {
			return ""
		}
		return fields[words[i].field]
	}
	// rest returns the start of the next line that layout will join to the
	// broken word n, or -1. A hyphen inside a line, or before a word that is
	// not further down and to the left (another column), is not a break. The
	// letters printed in the margin of report pages ("B") are passed over.
	rest := func(n ocrNeighbor) int {
		r := n.next
		if r < 0 {
			return -1
		}
		if _, c, _ := splitOCRWord(field(r)); len(c) == 1 && c[0] >= 'A' && c[0] <= 'Z' {
			r = neighbors[r].next
		}
		if r < 0 {
			return -1
		}
		pre, tail, _ := splitOCRWord(field(r))
		w, t := words[n.i], words[r]
		if pre != "" || tail == "" || tail[0] < 'a' || tail[0] > 'z' || t.baseline < w.baseline+w.size/2 || t.x >= w.x {
			return -1
		}
		return r
	}
	// Few words may be misreads; they are corrected in order once all the
	// halves of broken words are known.
	type todo struct {
		n    ocrNeighbor
		rest int // of a broken word, or -1
	}
	var todos []todo
	var reals []ocrNeighbor // listed words that may be other words, see respellReal
	tails := map[int]bool{}
	for _, n := range neighbors {
		_, core, suf := splitOCRWord(field(n.i))
		switch {
		case core == "" || fixed[words[n.i].field]:
		case ocrBroken(suf):
			if r := rest(n); r >= 0 {
				tails[r] = true
				todos = append(todos, todo{n, r})
			}
		case strings.Contains(core, "-") || f.misread(core):
			todos = append(todos, todo{n, -1})
		case ocrRealWord(core):
			reals = append(reals, n)
		}
	}
	for _, t := range todos {
		n, r := t.n, t.rest
		prev := field(n.prev)
		// Layout may join a broken word with the word after it even where
		// rest finds no line break, so either half is only corrected as part
		// of the whole word.
		if _, _, s := splitOCRWord(prev); ocrBroken(s) || tails[n.i] {
			continue
		}
		pre, core, suf := splitOCRWord(field(n.i))
		if r < 0 {
			fields[words[n.i].field] = f.respell(pre, core, suf, prev, field(n.next))
			continue
		}
		_, tail, tailSuf := splitOCRWord(field(r))
		var before, after string
		if _, c, s := splitOCRWord(prev); s == "" {
			before = strings.ToLower(c)
		}
		if tailSuf == "" {
			_, after, _ = splitOCRWord(field(neighbors[r].next))
			after = strings.ToLower(after)
		}
		// A correction that drops the head joined a stray mark ("1-", "F-")
		// to a word rather than mended a broken one.
		if b := f.respellCore(core+tail, before, after); b != "" && !strings.EqualFold(b, tail) {
			k := min(len(core), len(b)-1)
			fields[words[n.i].field] = pre + b[:k] + suf
			fields[words[r].field] = b[k:] + tailSuf
		}
	}
	// Real words last, between corrected neighbours.
	alts := map[string][]ocrAlt{}
	for _, n := range reals {
		prev := field(n.prev)
		_, prevCore, prevSuf := splitOCRWord(prev)
		if ocrBroken(prevSuf) || tails[n.i] {
			continue
		}
		pre, core, suf := splitOCRWord(field(n.i))
		// A leading "!" is a misread letter or a speck ("!he" for "the"), not
		// punctuation; it goes with any correction.
		speck := pre == "!"
		var before, after string
		if (pre == "" || speck) && prevSuf == "" {
			before = strings.ToLower(prevCore)
		}
		if suf == "" {
			_, after, _ = splitOCRWord(field(n.next))
			after = strings.ToLower(after)
		}
		if b := respellReal(alts, core, before, after); b != "" {
			if speck {
				pre = ""
			}
			fields[words[n.i].field] = pre + b + suf
		}
	}
}

// respell corrects one misread word, given as its core and the punctuation
// around it. prev and next are the words around it, or "". Each piece of a
// hyphenated word is corrected on its own.
func (f *ocrFixer) respell(pre, core, suf, prev, next string) string {
	if strings.Contains(core, "-") {
		pieces := strings.Split(core, "-")
		for i, p := range pieces {
			if len(p) >= 3 {
				if b := f.respellCore(p, "", ""); b != "" {
					pieces[i] = b
				}
			}
		}
		return pre + strings.Join(pieces, "-") + suf
	}
	// Punctuation between two words breaks their context.
	var before, after string
	if _, c, s := splitOCRWord(prev); s == "" {
		before = strings.ToLower(c)
	}
	if suf == "" {
		_, after, _ = splitOCRWord(next)
		after = strings.ToLower(after)
	}
	if b := f.respellCore(core, before, after); b != "" {
		core = b
	}
	return pre + core + suf
}

// mendShapes mends letters misread as shapes in words that respell does not
// take: "w" read as "v" and a speck ("v.as", "v.·hich", "v.rere" for "were"),
// "l" read as "/" in words too short to tell from "u/s" and "s/o" ("a/so",
// "He/d") and "l" or "i" read as "!" at the end of a word ("Monda!",
// "Cr!."). The mended word must be in the lexicon, and more common than the
// word read. It returns the mended core and suffix, and whether it mended.
func mendShapes(core, suf string) (string, string, bool) {
	if core == "" {
		return core, suf, false
	}
	lex := ocrLex()
	count := func(w string) int {
		_, n := lex.find(strings.ToLower(w))
		return n
	}
	switch {
	case core[0] == 'v' || core[0] == 'V':
		rest := strings.TrimLeft(core[1:], ".,'`·•‘’")
		if rest == core[1:] || len(rest) < 2 || !ocrAllLetters(rest) || strings.ToLower(rest) != rest {
			break
		}
		w := "w"
		if core[0] == 'V' {
			w = "W"
		}
		best, n := "", 0
		// "rr" is a misread "w" too: "v.rere" is "were".
		for _, c := range []string{w + rest, w + strings.TrimPrefix(rest, "r"), core[:1] + rest} {
			if m := count(c); m > n {
				best, n = c, m
			}
		}
		if best != "" {
			return best, suf, true
		}
	case len(core) <= 4 && strings.Count(core, "/") == 1:
		// Short words joined by a slash are mostly abbreviations, so only a
		// common word counts.
		if c := strings.Replace(core, "/", "l", 1); ocrAllLetters(c) && count(c) >= 1000 {
			return matchCase(core, strings.ToLower(c)), suf, true
		}
	case len(core) >= 2 && strings.HasPrefix(suf, "!") && ocrAllLetters(core):
		n := count(core)
		// respell weighs the neighbours of a short unknown word ("ant!" may
		// be "and" as well as "anti").
		if n == 0 && len(core) <= 3 {
			break
		}
		// "l" is read as "!" half again as often as "i" (ocr-confusions.txt).
		c, m := core+"l", count(core+"l")
		if i := count(core + "i"); 2*i > 3*m {
			c, m = core+"i", i
		}
		if m > n {
			return matchCase(core, strings.ToLower(c)), suf[1:], true
		}
	}
	return core, suf, false
}

// misread reports whether a word core may be a misread: the lexicon does not
// know it, it may be a word at all and the document uses it at most once. A
// repeated word of letters may be a name, but one with specks or misread
// shapes in it ("Kera/a", "co11rt") is a misread the scanner made the same
// way more than once.
func (f *ocrFixer) misread(core string) bool {
	if len(core) < 2 || len(core) > ocrLMMaxLen {
		return false
	}
	// This runs for every word, and most are used more than once. Lower-cased
	// on the stack, they are looked up without an allocation; strings.ToLower,
	// which keys freq, lower-cases more than ASCII letters though.
	var buf [ocrLMMaxLen]byte
	lower := buf[:len(core)]
	for i := range len(core) {
		c := core[i]
		if c >= 0x80 {
			lower = []byte(strings.ToLower(core))
			break
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		lower[i] = c
	}
	// A repeated word starting or ending with a digit is no misread either:
	// "4a" and "PW1" number things; "co11rt" is a misread.
	if f.freq[string(lower)] > 1 && (ocrAllLetters(core) || ocrDigit(core[0]) || ocrDigit(core[len(core)-1]) || ocrSlashWords(core)) {
		return false
	}
	_, n := ocrLex().find(string(lower))
	return n == 0 && respellable(core)
}

// ocrSlashWords reports whether a core is words joined by slashes ("and/or",
// "Government/UT"), each a common lexicon word or an acronym, which documents
// repeat on purpose.
func ocrSlashWords(core string) bool {
	if !strings.Contains(core, "/") {
		return false
	}
	for p := range strings.SplitSeq(core, "/") {
		if len(p) >= 2 && ocrAllLetters(p) && strings.ToUpper(p) == p {
			continue
		}
		// Short pieces are often misread letters ("Sa/em").
		if _, n := ocrLex().find(strings.ToLower(p)); n < 50 || len(p) < 3 && n < 1000 {
			return false
		}
	}
	return true
}

// respellCore returns the word that a misread core is a misread of, in the
// core's capitalization, or "".
func (f *ocrFixer) respellCore(core, before, after string) string {
	if !f.misread(core) {
		return ""
	}
	lower := strings.ToLower(core)
	lex := ocrLex()
	maxD := 3
	switch {
	case len(lower) <= 3:
		maxD = 1
	case len(lower) <= 6:
		maxD = 2
	}
	prior := ocrUnlistedLower
	if core[0] >= 'A' && core[0] <= 'Z' {
		prior = ocrUnlistedCapital
	}
	// A candidate has to beat the read word itself, as an unlisted word.
	best, bestScore := "", math.Log(prior)-ocrWordCost(lower)
	channel := ocrChannelCosts()
	shapes := channel.shapesAt(lower)
	context := newOCRContext(lex, before, after)
	// Candidates are scored from the most promising on: the best so far
	// rules out the others early, before their costlier parts are worked out.
	// Long misreads have hundreds, so their slice is reused.
	candidates := f.respellings[:0]
	lex.near(lower, maxD, func(cand string, rec, n, d int) {
		if len(lower) == 2 && len(cand) != 2 || ocrInflected(cand, lower) {
			return
		}
		candidates = append(candidates, ocrRespelling{cand, rec, n, d, context.bound(n) - float64(channel.perEdit)*float64(d)})
	})
	f.respellings = candidates
	slices.SortFunc(candidates, func(a, b ocrRespelling) int { return cmp.Compare(b.bound, a.bound) })
	for _, c := range candidates {
		if c.bound <= bestScore {
			break
		}
		// The most the edits may cost for c to win; each costs perEdit or more.
		p := context.logProb(c.word, c.rec, c.count)
		limit := p - bestScore
		if limit <= float64(channel.perEdit)*float64(c.d) {
			continue
		}
		if cost := float64(channel.cost(c.word, lower, &shapes, float32(limit), &f.costs)); cost < limit {
			best, bestScore = c.word, p-cost
		}
	}
	if best == "" {
		return ""
	}
	return f.spell(core, best)
}

// ocrRespelling is a lexicon word that a misread may stand for, see
// respellCore.
type ocrRespelling struct {
	word          string
	rec, count, d int
	bound         float64 // the highest score it can have
}

// ocrInflected reports whether words a and b differ only by an ending of
// ocrInflections.
func ocrInflected(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	return strings.HasPrefix(b, a) && slices.Contains(ocrInflections, b[len(a):])
}

// ocrContext scores words by how well they fit between the same two
// neighbouring words, either of which may be "".
type ocrContext struct {
	lex           *ocrLexicon
	before, after string
	pairs         string  // the pair lines of before
	nBefore       float64 // corpus counts
	nAfter        float64
	pAfter        float64 // the unigram probability of after
	logPAfter     float64 // and its logarithm, which every score subtracts
}

func newOCRContext(lex *ocrLexicon, before, after string) *ocrContext {
	c := &ocrContext{lex: lex, before: before, after: after}
	if before != "" {
		rec, n := lex.find(before)
		c.pairs, c.nBefore = lex.after(rec), float64(n)
	}
	if after != "" {
		_, n := lex.find(after)
		c.nAfter = float64(n)
		c.pAfter = (c.nAfter + .5) / lex.total
		c.logPAfter = math.Log(c.pAfter)
	}
	return c
}

// logProb returns ln P(w | before) * P(after | w) / P(after) for word w of
// lexicon record rec with corpus count n. A pair is seen no more often than
// either of its words, so one with a word rarer than ocrBigramMin is not
// listed.
func (c *ocrContext) logProb(w string, rec, n int) float64 {
	pw := (float64(n) + .5) / c.lex.total
	p := math.Log(pw)
	if c.before != "" {
		pair := 0
		if min(int(c.nBefore), n) >= ocrBigramMin {
			pair = ocrPairCount(c.pairs, w)
		}
		p = ocrBigramProb(pair, c.nBefore, pw)
	}
	if c.after != "" {
		pair := 0
		if min(n, int(c.nAfter)) >= ocrBigramMin {
			pair = ocrPairCount(c.lex.after(rec), c.after)
		}
		p += ocrBigramProb(pair, float64(n), c.pAfter) - c.logPAfter
	}
	return p
}

// bound returns the highest logProb that a word with corpus count n can have
// here, whichever pairs it forms: as often as the rarer word of the pair, if
// that is enough to be listed, or not listed.
func (c *ocrContext) bound(n int) float64 {
	pw := (float64(n) + .5) / c.lex.total
	var p float64
	if c.before != "" {
		p = ocrBigramProb(0, c.nBefore, pw)
		if pair := min(int(c.nBefore), n); pair >= ocrBigramMin {
			p = max(p, ocrBigramProb(pair, c.nBefore, pw))
		}
	} else {
		p = math.Log(pw)
	}
	if c.after != "" {
		q := ocrBigramProb(0, float64(n), c.pAfter)
		if pair := min(n, int(c.nAfter)); pair >= ocrBigramMin {
			q = max(q, ocrBigramProb(pair, float64(n), c.pAfter))
		}
		p += q - c.logPAfter
	}
	return p
}

// ocrBigramProb returns ln P(b | a) from the count of the pair, a's corpus
// count na and b's unigram probability pb. A listed pair is smoothed with pb.
// A pair too rare to be listed is not more likely than chance, and less
// likely when a and b are so common that it would have been listed by chance.
func ocrBigramProb(pair int, na, pb float64) float64 {
	if pair > 0 {
		return math.Log((float64(pair) + ocrBigramMu*pb) / (na + ocrBigramMu))
	}
	return math.Log(min(pb, ocrBigramMin/2/(na+1)))
}

// Short words are misread as other words too ("he" for "the", "f" for "of"),
// which misread does not see. ocr-realwords.txt lists, for each lexicon word
// of up to ocrRealMaxLen letters, the common words the scanner may have read
// as it and what that misread costs, as ocrChannel.cost has it; worked out
// offline, so a word costs one map lookup. respellReal picks one when the
// neighbouring words make it more likely, cost and all, than the word read.
//
//go:embed data/ocr-realwords.txt
var ocrRealData string

const ocrRealMaxLen = 3

// ocrReal maps each listed word to its "candidate cost candidate cost ..." line.
var ocrReal = sync.OnceValue(func() map[string]string {
	m := map[string]string{}
	for line := range strings.Lines(ocrRealData) {
		w, alts, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		m[w] = alts
	}
	return m
})

// ocrRealWord reports whether a word core, in lower case or capitalized, is
// listed in ocr-realwords.txt.
func ocrRealWord(core string) bool {
	if len(core) > ocrRealMaxLen {
		return false
	}
	var buf [ocrRealMaxLen]byte
	for i := range len(core) {
		c := core[i]
		switch {
		case c >= 'a' && c <= 'z':
		case i == 0 && c >= 'A' && c <= 'Z':
			c += 'a' - 'A'
		default:
			return false
		}
		buf[i] = c
	}
	_, ok := ocrReal()[string(buf[:len(core)])]
	return ok
}

// ocrAlt is a word that the scanner may have misread as another, with what
// that misread costs.
type ocrAlt struct {
	word       string
	rec, count int
	cost       float64
}

// respellReal returns the word that a listed word core between the words
// before and after (either may be "") is a misread of, in the core's
// capitalization, or "" ("of he court" is "of the court"). alts holds the
// candidates of the words looked up so far.
func respellReal(alts map[string][]ocrAlt, core, before, after string) string {
	if before == "" && after == "" {
		return ""
	}
	lower := strings.ToLower(core)
	lex := ocrLex()
	cands, ok := alts[lower]
	if !ok {
		fields := strings.Fields(ocrReal()[lower])
		for k := 0; k+1 < len(fields); k += 2 {
			rec, n := lex.find(fields[k])
			cost, _ := strconv.ParseFloat(fields[k+1], 64)
			cands = append(cands, ocrAlt{fields[k], rec, n, cost})
		}
		alts[lower] = cands
	}
	rec, n := lex.find(lower)
	context := newOCRContext(lex, before, after)
	best, bestScore := "", context.logProb(lower, rec, n)
	for _, c := range cands {
		if context.bound(c.count)-c.cost <= bestScore {
			continue
		}
		if s := context.logProb(c.word, c.rec, c.count) - c.cost; s > bestScore {
			best, bestScore = c.word, s
		}
	}
	if best == "" {
		return ""
	}
	return matchCase(core, best)
}
