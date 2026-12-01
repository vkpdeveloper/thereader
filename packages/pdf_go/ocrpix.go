package pdfextractor

import (
	"cmp"
	"math"
	"math/bits"
	"slices"
	"strings"
)

// pixWord is one invisible span of a scanned page placed on the page image.
type pixWord struct {
	span     int // index into the page's spans
	x0, end  int // pixel columns: where the word starts and where the next one starts
	top, bot int // the line's band of rows
	size     float64
	runs     []pixRun // ink columns of the word, left to right
}

// pixRun is a run of columns with ink in a line band.
type pixRun struct{ a, b int } // inclusive

// pixLines groups a page's invisible spans into lines on the page image and
// measures each word's ink. The OCR layer places each word where its ink
// starts, but its width comes from an invisible font and is only roughly
// right, so a word reaches to where the next word on its line starts.
func pixLines(pc *pageContent, bm *jbig2Bitmap) [][]pixWord {
	sx, sy := float64(bm.w)/pc.scanBox.W, float64(bm.h)/pc.scanBox.H
	var words []pixWord
	for j, s := range pc.spans {
		if s.graphics.mode != 3 || s.box.H <= 0 || s.text == "" {
			continue
		}
		words = append(words, pixWord{
			span: j,
			x0:   int((s.box.X - pc.scanBox.X) * sx),
			end:  int((s.box.X + s.box.W - pc.scanBox.X) * sx),
			top:  int((s.box.Y - pc.scanBox.Y) * sy),
			bot:  int((s.box.Y + s.box.H - pc.scanBox.Y) * sy),
			size: s.size * sy,
		})
	}
	base := func(w pixWord) float64 { return (pc.spans[w.span].baseline - pc.scanBox.Y) * sy }
	slices.SortStableFunc(words, func(a, b pixWord) int { return cmp.Compare(base(a), base(b)) })
	var lines [][]pixWord
	for start := 0; start < len(words); {
		end := start + 1
		for end < len(words) && base(words[end])-base(words[end-1]) < math.Max(2, words[start].size*.25) {
			end++
		}
		line := words[start:end]
		slices.SortStableFunc(line, func(a, b pixWord) int { return cmp.Compare(a.x0, b.x0) })
		for k := range line {
			w := &line[k]
			if k+1 < len(line) && line[k+1].x0 < w.end+int(w.size) {
				w.end = line[k+1].x0
			} else {
				w.end += int(w.size * .3)
			}
			w.runs = inkRuns(bm, w.top, w.bot, w.x0-2, w.end-2)
		}
		lines = append(lines, line)
		start = end
	}
	return lines
}

// inkRuns lists the runs of columns x0..x1 (exclusive) that have ink in rows top..bot.
func inkRuns(bm *jbig2Bitmap, top, bot, x0, x1 int) []pixRun {
	top, bot = max(top, 0), min(bot, bm.h)
	x0, x1 = max(x0, 0), min(x1, bm.w)
	var runs []pixRun
	in := false
	for x := x0; x < x1; x++ {
		ink := false
		for y, i := top, top*bm.w+x; y < bot; y, i = y+1, i+bm.w {
			if bm.pix[i] != 0 {
				ink = true
				break
			}
		}
		switch {
		case ink && !in:
			runs = append(runs, pixRun{x, x})
			in = true
		case ink:
			runs[len(runs)-1].b = x
		default:
			in = false
		}
	}
	return runs
}

// readPixels rereads doubtful words of scans' invisible OCR layers from the
// page images. A scanned book prints the same words many times in the same
// type, so the images of words the layer reads reliably are templates for
// the doubtful ones: a doubtful word becomes the document word, spelled a
// few letters differently, whose images clearly match its own. It also puts back word
// spaces the layer lost where the image shows a gap.
func (p *pdf) readPixels(pages []*pageContent) {
	freq := map[string]int{}  // lower-case cores
	forms := map[string]int{} // cores as written
	for _, pc := range pages {
		if pc.scan == nil {
			continue
		}
		for _, s := range pc.spans {
			if s.graphics.mode != 3 {
				continue
			}
			for _, f := range strings.Fields(s.text) {
				if _, core, _ := splitOCRWord(f); core != "" {
					freq[strings.ToLower(core)]++
					forms[core]++
				}
			}
		}
	}
	rank := ocrWordRank()
	known := func(core string) bool {
		lower := strings.ToLower(core)
		_, ok := rank.find(lower)
		return ok || freq[lower] >= 3 || ocrDigits(core)
	}
	// Words the document writes the same way at least twice, and knows, are
	// templates: their images show how the scan renders them.
	var vocab []string
	for f, n := range forms {
		if n >= 2 && len(f) >= 3 && ocrAllLetters(f) && known(f) {
			vocab = append(vocab, f)
		}
	}
	slices.Sort(vocab)
	r := pixReader{templates: map[pixKey][]wordImage{}}
	pageDoubts := make([][]int, len(pages))
	for i, pc := range pages {
		if pc.scan == nil || !pc.scanUpright {
			continue
		}
		for j, s := range pc.spans {
			if s.graphics.mode != 3 {
				continue
			}
			t := strings.TrimRight(s.text, " ")
			// The head of a word broken at a line end is not a word. Its
			// tail is dropped once the lines are known, below.
			if pixBroken(t) || !pixDoubtful(s.text, known) {
				continue
			}
			_, core, _ := splitOCRWord(t)
			if pixNumbered(core) {
				continue
			}
			cands := pixCandidates(core, vocab)
			if len(cands) == 0 {
				continue
			}
			bucket := pixBucket(s.size)
			for _, c := range cands {
				for b := bucket - 1; b <= bucket+1; b++ {
					if k := (pixKey{c, b}); r.templates[k] == nil {
						r.templates[k] = []wordImage{}
					}
				}
			}
			pageDoubts[i] = append(pageDoubts[i], len(r.doubts))
			r.doubts = append(r.doubts, pixDoubt{page: i, span: j, text: s.text, cands: cands, bucket: bucket})
		}
	}
	for i, pc := range pages {
		if p.check() != nil {
			return // decoding is the slow part; Extract reports the error
		}
		if pc.scan == nil || !pc.scanUpright {
			continue
		}
		// Page scans are JBIG2 in all but a few percent of the reports.
		b, kind, err := p.decodeFilters(pc.scan, false)
		if err != nil || kind != "JBIG2Decode" {
			continue
		}
		bm, err := decodeJBIG2(b, p.opts.Limits.ImagePixels)
		if err != nil {
			continue
		}
		byspan := map[int]int{}
		for _, d := range pageDoubts[i] {
			byspan[r.doubts[d].span] = d
		}
		tail := false
		for _, line := range pixLines(pc, bm) {
			// Words of one letter are margin markers, not text.
			var text []int
			for _, w := range line {
				if len(strings.TrimSpace(pc.spans[w.span].text)) > 1 {
					text = append(text, w.span)
				}
			}
			if len(text) > 0 {
				if tail {
					delete(byspan, text[0]) // left without an image, so never reread
				}
				tail = pixBroken(strings.TrimRight(pc.spans[text[len(text)-1]].text, " "))
			}
			for _, w := range line {
				if len(w.runs) == 0 {
					continue
				}
				s := pc.spans[w.span]
				t := strings.TrimRight(s.text, " ")
				pre, core, suf := splitOCRWord(t)
				d, doubt := byspan[w.span]
				k := pixKey{core, pixBucket(s.size)}
				tl, template := r.templates[k]
				if !doubt && !(template && len(tl) < pixTemplates) {
					continue
				}
				runs := pixTrimPunct(w.runs, len(pre), len(suf), w.size)
				if len(runs) == 0 {
					continue
				}
				base := (s.baseline - pc.scanBox.Y) * float64(bm.h) / pc.scanBox.H
				img := pixWordImage(bm, runs[0].a, runs[len(runs)-1].b, base, w.size)
				if img.ink == 0 {
					continue
				}
				if doubt {
					r.doubts[d].img = img
				} else {
					r.templates[k] = append(tl, img)
				}
			}
			splitGlued(pc, line, known)
		}
	}
	for _, d := range r.doubts {
		s := &pages[d.page].spans[d.span]
		if s.text != d.text || d.img.ink == 0 {
			continue // cut by splitGlued, or no ink
		}
		if c := r.read(d); c != "" {
			t := strings.TrimRight(s.text, " ")
			pre, _, suf := splitOCRWord(t)
			s.text = pre + c + suf + s.text[len(t):]
		}
	}
}

// pixBroken reports whether t is the head of a word hyphenated at a line end.
func pixBroken(t string) bool {
	return strings.HasSuffix(t, "-") || strings.HasSuffix(t, "\u00ad") || strings.HasSuffix(t, "·")
}

// pixKey names the images of one word at one size.
type pixKey struct {
	word   string
	bucket int
}

// pixBucket groups font sizes (in points of the OCR layer) in steps of 5%,
// so a word is only compared with images of words of about its size.
func pixBucket(size float64) int { return int(math.Round(math.Log(max(size, 1)) / math.Log(1.05))) }

// pixNumbered reports whether a core is a short label and a number, such as
// "PW5" (a prosecution witness), "S12" or "80HHC", whose digits and letters
// read like each other, or an ordinal.
func pixNumbered(core string) bool {
	i := 0
	for i < len(core) && ocrLetter(core[i]) {
		i++
	}
	if i >= 1 && i <= 4 && i < len(core) && ocrDigits(core[i:]) {
		return true
	}
	// Ordinals: "2nd" is not a misread "and".
	i = 0
	for i < len(core) && core[i] >= '0' && core[i] <= '9' {
		i++
	}
	rest := core[i:]
	switch strings.ToLower(rest) {
	case "st", "nd", "rd", "th":
		return i > 0
	}
	return i > 0 && len(rest) >= 1 && len(rest) <= 4 && strings.ToUpper(rest) == rest && ocrAllLetters(rest)
}

// pixTemplates is how many images of a word are kept to compare with.
const pixTemplates = 6

type pixReader struct {
	templates map[pixKey][]wordImage
	doubts    []pixDoubt
}

// pixDoubt is a doubtful word with the document words it may have been.
type pixDoubt struct {
	page, span int
	text       string // the span text when the word was found doubtful
	cands      []string
	bucket     int
	img        wordImage
}

// read returns the candidate whose images match the doubtful word's image
// best, if it matches well and clearly better than any other, or "".
func (r *pixReader) read(d pixDoubt) string {
	dist := make([]float64, len(d.cands))
	best := -1
	for i, c := range d.cands {
		dist[i] = math.Inf(1)
		for b := d.bucket - 1; b <= d.bucket+1; b++ {
			t := r.templates[pixKey{c, b}]
			for k := range t {
				dist[i] = min(dist[i], pixDistance(&d.img, &t[k]))
			}
		}
		if best < 0 || dist[i] < dist[best] {
			best = i
		}
	}
	// The runner-up must be a different word: "Court" and "court" agree.
	bestD, second := dist[best], math.Inf(1)
	for i, c := range d.cands {
		if !strings.EqualFold(c, d.cands[best]) {
			second = min(second, dist[i])
		}
	}
	if bestD > pixMatchRatio*second {
		return ""
	}
	// A reading that is not a word at all may be replaced on weaker
	// evidence than one that spells like a word.
	_, core, _ := splitOCRWord(strings.TrimRight(d.text, " "))
	lower := strings.ToLower(core)
	limit := pixMatchWord
	if _, n := ocrLex().find(lower); !ocrAllLetters(core) || n == 0 {
		limit = pixMatchGarbled
	}
	if bestD <= limit {
		return d.cands[best]
	}
	return ""
}

const (
	pixMatchGarbled = .2
	pixMatchWord    = .04
	pixMatchRatio   = .6
)

// pixCandidates lists the template words a doubtful core may have been read
// from: a few letters away, more for longer words.
func pixCandidates(core string, vocab []string) []string {
	lower := strings.ToLower(core)
	// OCR garbage often stands in for letters ("cot.JR.T" for "court"), so a
	// word near the core's letters alone is a candidate too.
	var b strings.Builder
	for i := range len(lower) {
		if ocrLetter(lower[i]) {
			b.WriteByte(lower[i])
		}
	}
	letters := b.String()
	var out []string
	for _, v := range vocab {
		limit := 1
		switch {
		case len(v) > 8:
			limit = 3
		case len(v) > 4:
			limit = 2
		}
		lv := strings.ToLower(v)
		near := func(s string) bool { return abs(len(s)-len(v)) <= limit && levenshteinWithin(s, lv, limit) }
		if near(lower) || letters != lower && near(letters) {
			out = append(out, v)
		}
	}
	if len(out) > 8 {
		return nil
	}
	return out
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// levenshteinWithin reports whether a and b are at most limit edits apart.
func levenshteinWithin(a, b string, limit int) bool {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		low := cur[0]
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			low = min(low, cur[j])
		}
		if low > limit {
			return false
		}
		prev, cur = cur, prev
	}
	return prev[len(b)] <= limit
}

// pixTrimPunct drops the runs of leading and trailing punctuation: narrow
// runs, as many as the text has punctuation marks there.
func pixTrimPunct(runs []pixRun, pre, suf int, size float64) []pixRun {
	narrow := func(r pixRun) bool { return float64(r.b-r.a+1) <= size*.3 }
	for ; pre > 0 && len(runs) > 1 && narrow(runs[0]); pre-- {
		runs = runs[1:]
	}
	for ; suf > 0 && len(runs) > 1 && narrow(runs[len(runs)-1]); suf-- {
		runs = runs[:len(runs)-1]
	}
	return runs
}

// wordImage is a word's ink at the scan's resolution, one bit per pixel in
// rows of 64-bit words, with its 3x3 dilation for comparing shapes that
// differ by a pixel of stroke or position. Bit x of a row is pixel x.
type wordImage struct {
	w, h, stride int
	bits, fat    []uint64
	ink          int
	cx, cy       float64 // ink centroid
}

func pixWordImage(bm *jbig2Bitmap, x0, x1 int, base, size float64) wordImage {
	top := int(base - .8*size)
	bot := int(base + .3*size)
	img := wordImage{w: x1 - x0 + 1, h: bot - top}
	if img.w <= 0 || img.h <= 0 {
		return wordImage{}
	}
	img.stride = img.w/64 + 1
	img.bits = make([]uint64, img.stride*img.h)
	var sx, sy int
	for y := 0; y < img.h; y++ {
		by := top + y
		if by < 0 || by >= bm.h {
			continue
		}
		row := bm.pix[by*bm.w:]
		for x := 0; x < img.w; x++ {
			if bx := x0 + x; bx >= 0 && bx < bm.w && row[bx] != 0 {
				img.bits[y*img.stride+x/64] |= 1 << (x % 64)
				img.ink++
				sx += x
				sy += y
			}
		}
	}
	if img.ink == 0 {
		return wordImage{}
	}
	img.cx, img.cy = float64(sx)/float64(img.ink), float64(sy)/float64(img.ink)
	img.fat = make([]uint64, len(img.bits))
	for y := 0; y < img.h; y++ {
		for dy := -1; dy <= 1; dy++ {
			if y+dy < 0 || y+dy >= img.h {
				continue
			}
			src := img.bits[(y+dy)*img.stride:][:img.stride]
			dst := img.fat[y*img.stride:][:img.stride]
			for i, v := range src {
				dst[i] |= v | v<<1 | v>>1
				if i > 0 {
					dst[i] |= src[i-1] >> 63
				}
				if i+1 < len(src) {
					dst[i] |= src[i+1] << 63
				}
			}
		}
	}
	return img
}

// bitsAt returns the 64 pixels of row y starting at column x, zero outside.
func (m *wordImage) bitsAt(fat bool, y, x int) uint64 {
	if y < 0 || y >= m.h || x >= m.w || x <= -64 {
		return 0
	}
	src := m.bits
	if fat {
		src = m.fat
	}
	row := src[y*m.stride:][:m.stride]
	if x < 0 {
		return row[0] << -x
	}
	i, o := x/64, x%64
	v := row[i] >> o
	if o > 0 && i+1 < len(row) {
		v |= row[i+1] << (64 - o)
	}
	return v
}

// pixDistance compares two word images: the share of their ink that has no
// ink of the other image within a pixel, at the best shift around the one
// that lines up their centroids. Words of clearly different widths are not
// compared.
func pixDistance(a, b *wordImage) float64 {
	if a.ink == 0 || b.ink == 0 || abs(a.w-b.w) > max(3, max(a.w, b.w)/25) {
		return math.Inf(1)
	}
	// b's pixel (x, y) is compared with a's pixel (x+dx, y+dy).
	cx, cy := int(math.Round(a.cx-b.cx)), int(math.Round(a.cy-b.cy))
	best := math.MaxInt
	for dy := cy - 1; dy <= cy+1; dy++ {
		for dx := cx - 1; dx <= cx+1; dx++ {
			miss := 0
			for y := 0; y < a.h; y++ {
				for x := 0; x < a.w; x += 64 {
					av, bf := a.bitsAt(false, y, x), b.bitsAt(true, y-dy, x-dx)
					af, bv := a.bitsAt(true, y, x), b.bitsAt(false, y-dy, x-dx)
					if rest := a.w - x; rest < 64 {
						keep := uint64(1)<<rest - 1
						av, bv = av&keep, bv&keep
					}
					miss += bits.OnesCount64(av&^bf) + bits.OnesCount64(bv&^af)
				}
			}
			// b's ink that falls outside a's frame is missed as well.
			miss += b.ink - pixInside(b, a, dx, dy)
			best = min(best, miss)
		}
	}
	return float64(best) / float64(a.ink+b.ink)
}

// pixInside counts b's ink that lands inside a's frame at the shift.
func pixInside(b, a *wordImage, dx, dy int) int {
	n := 0
	for y := 0; y < a.h; y++ {
		for x := 0; x < a.w; x += 64 {
			v := b.bitsAt(false, y-dy, x-dx)
			if rest := a.w - x; rest < 64 {
				v &= uint64(1)<<rest - 1
			}
			n += bits.OnesCount64(v)
		}
	}
	return n
}

// pixDoubtful reports whether a span is one word the document does not know,
// or whose letters change to digits, to a capital or to punctuation inside it.
func pixDoubtful(text string, known func(string) bool) bool {
	t := strings.TrimRight(text, " ")
	if len(t) < 3 || strings.Contains(t, " ") {
		return false
	}
	_, core, _ := splitOCRWord(t)
	if core == "" {
		return false
	}
	// Stray marks in a word that otherwise spells a known one ("a.bout",
	// "wife's") change nothing in its words; rereading it can only pick a
	// different word.
	stem := strings.TrimSuffix(strings.TrimSuffix(core, "'s"), "’s")
	letters := strings.Map(func(r rune) rune {
		if strings.ContainsRune(".,'’", r) {
			return -1
		}
		return r
	}, stem)
	if letters != "" && ocrAllLetters(letters) && known(letters) {
		return false
	}
	for i := 1; i < len(core); i++ {
		if pixBoundary(core[i-1], core[i]) {
			return true
		}
	}
	return !known(core)
}

// pixBoundary reports whether a word space is plausible between a and b
// from the characters alone: digits to letters or back, a capital after a
// small letter, or punctuation that ends or opens a word.
func pixBoundary(a, b byte) bool {
	switch {
	case ocrDigit(a) && ocrLetter(b), ocrLetter(a) && ocrDigit(b):
		return true
	case a >= 'a' && a <= 'z' && b >= 'A' && b <= 'Z':
		return true
	}
	// Not before a digit: "23.12.2011" and "Rs.1,500" are written as one
	// word, and so are sections such as "13(1)(a)".
	return strings.IndexByte(".,;:)]", a) >= 0 && ocrLetter(b)
}

// splitGlued puts back the spaces the OCR layer lost between words: a word
// the document does not know, with a gap in its ink as wide as a word space,
// is cut there. The gap's place among the word's ink runs tells roughly
// which letter it follows; a cut is only made where the text changes from
// digits to letters or to a capital, at punctuation, or where both pieces
// are known words.
func splitGlued(pc *pageContent, line []pixWord, known func(string) bool) {
	var spaces []int
	for k := 0; k+1 < len(line); k++ {
		a, b := line[k].runs, line[k+1].runs
		if len(a) > 0 && len(b) > 0 {
			spaces = append(spaces, b[0].a-a[len(a)-1].b-1)
		}
	}
	for _, w := range line {
		s := &pc.spans[w.span]
		if !pixDoubtful(s.text, known) || len(w.runs) < 2 {
			continue
		}
		t := strings.TrimRight(s.text, " ")
		threshold := w.size * pixWordGap
		if len(spaces) >= 3 {
			sorted := slices.Clone(spaces)
			slices.Sort(sorted)
			threshold = max(threshold, float64(sorted[len(sorted)/2])*pixLineGap)
		}
		var cuts []int
		for r := 1; r < len(w.runs); r++ {
			if float64(w.runs[r].a-w.runs[r-1].b-1) < threshold {
				continue
			}
			if k := pixCut(t, r, len(w.runs), known); k > 0 && (len(cuts) == 0 || k > cuts[len(cuts)-1]) {
				cuts = append(cuts, k)
			}
		}
		cuts = pixValidCuts(t, cuts, known)
		if len(cuts) == 0 {
			continue
		}
		var out strings.Builder
		last := 0
		for _, k := range cuts {
			out.WriteString(t[last:k])
			out.WriteByte(' ')
			last = k
		}
		out.WriteString(t[last:])
		s.text = out.String() + s.text[len(t):]
	}
}

const (
	pixWordGap = .2  // a word space is at least this many font sizes wide
	pixLineGap = .55 // and at least this share of the line's typical space
)

// pixCut finds where in t to cut for a gap after r of n ink runs: near
// r*len(t)/n, at a boundary a word space is plausible at. It returns 0 for none.
func pixCut(t string, r, n int, known func(string) bool) int {
	est := float64(r) * float64(len(t)) / float64(n)
	best, bestScore := 0, 0
	for k := int(est) - 1; k <= int(est)+2; k++ {
		if k < 1 || k >= len(t) {
			continue
		}
		score := 0
		a, b := t[k-1], t[k]
		_, left, _ := splitOCRWord(t[:k])
		_, right, _ := splitOCRWord(t[k:])
		switch {
		case ocrDigit(a) && ocrDigit(b):
			// The narrow 1 of tabular figures leaves gaps inside numbers.
			continue
		case pixBoundary(a, b):
			score += 2
		case !ocrAlnum(a) || !ocrAlnum(b):
			continue
		case pixPiece(left, known) && pixPiece(right, known):
			score += 2
		}
		if n == len(t) && k == r {
			score++
		}
		if math.Abs(float64(k)-est) < 1 {
			score++
		}
		if score > bestScore {
			best, bestScore = k, score
		}
	}
	if bestScore >= 3 {
		return best
	}
	return 0
}

// pixValidCuts keeps the largest set of cuts that leaves only words: every
// piece must be a number or a known word.
func pixValidCuts(t string, cuts []int, known func(string) bool) []int {
	if len(cuts) > 4 {
		return nil
	}
	var best []int
	for mask := 1; mask < 1<<len(cuts); mask++ {
		var set []int
		for i, k := range cuts {
			if mask&(1<<i) != 0 {
				set = append(set, k)
			}
		}
		if len(set) <= len(best) {
			continue
		}
		ok, last := true, 0
		for _, k := range append(set, len(t)) {
			_, core, _ := splitOCRWord(t[last:k])
			ok = ok && pixPiece(core, known)
			last = k
		}
		if ok {
			best = set
		}
	}
	return best
}

// pixPiece reports whether a piece of a cut word is a word of its own: a
// number or a known word of two letters or more.
func pixPiece(core string, known func(string) bool) bool {
	return core != "" && (ocrDigits(core) || len(core) >= 2 && known(core))
}
