package pdfextractor

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
)

// The OCR layer writes every word as its own text object, placed at the
// left edge of the word in the scan and set in a standard font (Times or
// Helvetica) stretched to the word's width. "15(1)" or "1947" read as two
// words ("15" "(1)", "194" "7") are therefore two spans, and only the gap
// between the ink of the first and the start of the second tells that the
// print has no space there. The parser measures standard fonts without
// /Widths with rough widths, too rough for a gap of a fraction of a space,
// so these are the real advance widths of the two fonts for ASCII 32-126.
var ocrTimesWidths = [95]uint16{
	250, 333, 408, 500, 500, 833, 778, 180, 333, 333, 500, 564, 250, 333, 250, 278, 500, 500, 500, 500, 500, 500, 500, 500,
	500, 500, 278, 278, 564, 564, 564, 444, 921, 722, 667, 667, 722, 611, 556, 722, 722, 333, 389, 722, 611, 889, 722, 722,
	556, 722, 667, 556, 611, 722, 722, 944, 722, 722, 611, 333, 278, 333, 469, 500, 333, 444, 500, 444, 500, 444, 333, 500,
	500, 278, 278, 500, 278, 778, 500, 500, 500, 500, 333, 389, 278, 500, 500, 722, 500, 500, 444, 480, 200, 480, 541,
}
var ocrHelveticaWidths = [95]uint16{
	278, 278, 355, 556, 556, 889, 667, 191, 333, 333, 389, 584, 278, 333, 278, 278, 556, 556, 556, 556, 556, 556, 556, 556,
	556, 556, 278, 278, 584, 584, 584, 556, 1015, 667, 667, 722, 722, 667, 611, 778, 722, 278, 500, 667, 556, 833, 722, 778,
	667, 778, 722, 667, 611, 722, 667, 944, 667, 667, 611, 278, 278, 278, 469, 556, 333, 556, 556, 500, 556, 556, 278, 556,
	556, 222, 222, 500, 222, 833, 556, 556, 556, 556, 333, 500, 278, 556, 500, 722, 500, 500, 500, 334, 260, 334, 584,
}

// ocrInkEnd returns where the glyphs of an invisible span end, leaving out its
// trailing spaces, or false when its font is not a standard one.
func ocrInkEnd(s *span) (float64, bool) {
	f, g := s.font, s.graphics
	if f == nil || g == nil || len(f.widths) > 0 {
		return 0, false
	}
	var widths *[95]uint16
	switch {
	case strings.HasPrefix(f.base, "Times-"):
		widths = &ocrTimesWidths
	case strings.HasPrefix(f.base, "Helvetica"):
		widths = &ocrHelveticaWidths
	default:
		return 0, false
	}
	t := g.ctm.mul(g.tm)
	if t[0] <= 0 || math.Abs(t[1]) > 1e-6 {
		return 0, false
	}
	text := strings.TrimRight(s.text, " ")
	w := 0.0
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c < 32 || c > 126 {
			return 0, false
		}
		w += (float64(widths[c-32])*g.size/1000 + g.charSpace) * g.scale
	}
	return s.box.X + w*t[0], true
}

// Abbreviations that cite a provision by number. Recent reports print them
// against the number ("s.302", "u/s.6"), older ones with a space; only the
// ink gap tells. "uls" is how the OCR reads "u/s".
var ocrProvisions = map[string]bool{"s": true, "ss": true, "u/s": true, "uls": true, "u/ss": true, "ulss": true, "r": true, "no": true}

// Capitalised labels that a number may follow without a space ("No.1",
// "PW2", "Exh.P1"). Older reports set them with a thin space that is
// barely narrower than a word space, so they join only across a smaller
// gap (ocrLabelGap). Witness labels need no dot.
var ocrLabels = map[string]bool{
	"No.": true, "NO.": true, "Nos.": true, "NOS.": true, "nos.": true, "S.": true, "SS.": true, "R.": true, "U/s.": true,
	"Ex.": true, "Exh.": true, "PW": true, "PW.": true, "P.W.": true, "DW": true, "DW.": true, "D.W.": true, "CW": true, "CW.": true, "C.W.": true,
}

// ocrJoinHead reports whether an invisible word may run on into the next one
// without a space: it ends in a number, a bracket or slash, or a dot after a
// number or a provision, or it is a label.
func ocrJoinHead(a string) bool {
	a = strings.TrimRight(a, " ")
	if a == "" {
		return false
	}
	switch x := a[len(a)-1]; {
	case ocrDigit(x) || x == '(' || x == ')' || x == '/':
		return true
	case x == '.':
		head := a[:len(a)-1]
		return head != "" && ocrDigit(head[len(head)-1]) || ocrProvisions[head] || ocrLabels[a]
	case x == 'W': // PW, DW, CW
		return ocrLabels[a]
	}
	return false
}

// ocrLabelHead reports whether an invisible word is a label or a provision
// with its dot, which only a number may follow without a space.
func ocrLabelHead(a string) bool {
	a = strings.TrimRight(a, " ")
	head, dot := strings.CutSuffix(a, ".")
	return ocrLabels[a] || dot && ocrProvisions[head]
}

// ocrStrokeOne reports whether an invisible word is a lone one, possibly
// read as I or l, with only closing punctuation after it ("I", "l,", "1)").
func ocrStrokeOne(b string) bool {
	b = strings.TrimRight(b, " ")
	return b != "" && strings.IndexByte("1Il", b[0]) >= 0 && strings.Trim(b[1:], ".,;:)") == ""
}

// ocrNought reports whether an invisible word is a capital O, possibly
// with a section letter after it: "O", "OA,".
func ocrNought(b string) bool {
	core := strings.TrimRight(b, " .,;:)")
	return core != "" && core[0] == 'O' && (len(core) == 1 || len(core) == 2 && core[1] >= 'A' && core[1] <= 'H')
}

// ocrJoinable reports whether invisible words a and b, with no space between
// them in print, are one token although the layer separates them: numbers
// and the parentheses, slashes, dots and letters that belong to them
// ("15(1)(a)", "302/149", "207A", "1947", "18.7.2009", "s.302").
func ocrJoinable(a, b string) bool {
	a = strings.TrimRight(a, " ")
	if !ocrJoinHead(a) || b == "" {
		return false
	}
	x, y := a[len(a)-1], b[0]
	switch {
	case ocrLabelHead(a):
		return ocrDigit(y) || ocrStrokeOne(b)
	case ocrDigit(x) && (ocrDigit(y) || y == ')'):
		return true
	// A nought read as O, alone or before a section letter ("1" "OA" is 10A).
	case ocrDigit(x) && ocrNought(b):
		return true
	// A sub-section or clause ("(1)", "(3A)", "(iii)"), or the start of one
	// read in pieces ("(" "1)"), not a remark in brackets ("(Act IX").
	case (ocrDigit(x) || x == ')') && y == '(':
		inner, _, closed := strings.Cut(strings.TrimRight(b[1:], " "), ")")
		return len(inner) <= 4 && (closed || ocrDigits(inner))
	// "/" and "." join a number only to more digits ("302/149", "8.1967"):
	// "/-" ends an amount of rupees, and "53." numbers a paragraph.
	case ocrDigit(x) && (y == '/' || y == '.'):
		return len(b) == 1 || ocrDigit(b[1])
	case (x == '(' || x == '/' || x == '.') && ocrDigit(y):
		return true
	// The rest of a clause ("7(" "c)"), but not of "defray(" "a)".
	case x == '(' && (len(a) == 1 || !ocrLetter(a[len(a)-2])):
		inner, _, closed := strings.Cut(b, ")")
		return closed && len(inner) <= 4 && ocrPlain(inner)
	}
	// A single capital after a number is its letter ("207 A" is s. 207A).
	core := strings.TrimRight(b, " .,;:)")
	return ocrDigit(x) && len(core) == 1 && core[0] >= 'A' && core[0] <= 'Z'
}

// ocrJoinGap is the widest white, in ems, between the ink of two invisible
// words that are one token in print. Word spaces in the reports measure a
// third of an em or more; inside "15(1)" or "18.7.2009" the OCR still splits
// where a bracket or dot leaves a little white. After a label (ocrLabels)
// the limit is ocrLabelGap.
const ocrJoinGap, ocrLabelGap = .25, .2

// ocrJoinMax returns the widest white, in ems, that may separate the ink of
// joinable words a and b.
func ocrJoinMax(a, b string) float64 {
	limit := ocrJoinGap
	if ocrLabels[strings.TrimRight(a, " ")] {
		limit = ocrLabelGap
	}
	// A one is a narrow glyph in a digit-wide advance: the white before its
	// ink holds a tenth of an em of its own side bearing. A stroke read as I
	// gets that slack only after a label: after a number it may be the word I
	// ("in 1950 I was").
	if ocrStrokeOne(b) && (b[0] == '1' || ocrLabelHead(a)) {
		limit += .1
	}
	return limit
}

// ocrJoinWindow is how many spans either side of a word are searched for
// the word after it on the line: about one line of the reports. The layer
// keeps a line's words together, though not always in order.
const ocrJoinWindow = 16

// joinOCRNumbers merges invisible words that are pieces of one token
// (ocrJoinable): the first ends in a space, yet the second starts less than
// ocrJoinGap after the first one's ink.
func joinOCRNumbers(pc *pageContent) {
	var drop []bool
	for j := range pc.spans {
		a := &pc.spans[j]
		if a.graphics.mode != 3 || !strings.HasSuffix(a.text, " ") || drop != nil && drop[j] || !ocrJoinHead(a.text) {
			continue
		}
		end, ok := ocrInkEnd(a)
		// join appends span k to a, spelt text (strokes read as ones). Its
		// ink still ends where the glyphs of its own text end.
		join := func(k int, text string) {
			b := &pc.spans[k]
			end, ok = ocrInkEnd(b)
			a.text = strings.TrimRight(a.text, " ") + text
			a.box.W = b.box.X + b.box.W - a.box.X
			if drop == nil {
				drop = make([]bool, len(pc.spans))
			}
			drop[k] = true
		}
		for ok && strings.HasSuffix(a.text, " ") {
			if rest := ocrYearRest(pc, j, end, drop); rest != nil {
				for _, k := range rest {
					join(k, strings.Map(func(r rune) rune {
						if strings.ContainsRune("Iil|", r) {
							return '1'
						}
						return r
					}, pc.spans[k].text))
				}
				continue
			}
			k := ocrNextOnLine(pc, j, a.box.X, drop)
			if k < 0 {
				break
			}
			b := &pc.spans[k]
			if gap := b.box.X - end; gap < -a.size*.5 || !ocrJoinable(a.text, b.text) || gap >= a.size*ocrJoinMax(a.text, b.text) {
				break
			}
			text := b.text
			switch {
			case !ocrDigit(text[0]) && ocrLabelHead(a.text):
				text = "1" + text[1:] // "No." "I" is No.1
			case ocrNought(text):
				text = "0" + text[1:]
			}
			join(k, text)
		}
	}
	if drop == nil {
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

// ocrNextOnLine returns the invisible word nearest to the right of x on the
// line of span j, or -1.
func ocrNextOnLine(pc *pageContent, j int, x float64, drop []bool) int {
	a := &pc.spans[j]
	k := -1
	for i := max(0, j-ocrJoinWindow); i < min(len(pc.spans), j+ocrJoinWindow+1); i++ {
		b := &pc.spans[i]
		if i == j || b.graphics.mode != 3 || drop != nil && drop[i] || b.box.X <= x || math.Abs(b.baseline-a.baseline) > a.size*.3 {
			continue
		}
		if k < 0 || b.box.X < pc.spans[k].box.X {
			k = i
		}
	}
	return k
}

// ocrYearRest returns the words that complete a year cut into pieces after
// span j, which ends in its century or first three digits: "20" "l" "l" or
// "[201" "6]". The rest may be read as strokes for ones, and only a year's
// four digits tell that the pieces belong together, so the gaps may be as
// wide as a narrow word space. end is where the ink of span j ends.
func ocrYearRest(pc *pageContent, j int, end float64, drop []bool) []int {
	a := &pc.spans[j]
	t := strings.TrimRight(a.text, " ")
	n := 0
	for n < len(t) && ocrDigit(t[len(t)-1-n]) {
		n++
	}
	if n < 2 || n > 3 || !strings.HasPrefix(t[len(t)-n:], "19") && !strings.HasPrefix(t[len(t)-n:], "20") {
		return nil
	}
	// A bracket around the pieces ("[20" "16]") proves them one year across
	// any gap up to a word space.
	open := len(t) > n && (t[len(t)-n-1] == '[' || t[len(t)-n-1] == '(')
	var rest []int
	x := a.box.X
	for n < 4 {
		k := ocrNextOnLine(pc, j, x, drop)
		if k < 0 {
			return nil
		}
		b := &pc.spans[k]
		bt := strings.TrimRight(b.text, " ")
		m := 0
		for m < len(bt) && (ocrDigit(bt[m]) || strings.IndexByte("Iil|", bt[m]) >= 0) {
			m++
		}
		// Only the last piece may carry punctuation: "6].", "l,".
		if m == 0 || n+m > 4 || n+m < 4 && m < len(bt) || strings.Trim(bt[m:], ".,;:])") != "" {
			return nil
		}
		limit := .4
		if open && n+m == 4 && m < len(bt) && (bt[m] == ']' || bt[m] == ')') {
			limit = 1
		}
		if gap := b.box.X - end; gap < -a.size*.5 || gap >= a.size*limit {
			return nil
		}
		rest = append(rest, k)
		n += m
		x = b.box.X
		var ok bool
		if end, ok = ocrInkEnd(b); !ok {
			return nil
		}
	}
	// Pieces that are all digits are the joins' business ("19" "95" is
	// already one when close); this is for strokes and wider gaps.
	return rest
}

// fixOCRNumbers repairs the numbers of a scanned page's invisible layer:
// pieces of one token are joined, then misreads that only show next to
// digits are undone.
func fixOCRNumbers(pc *pageContent) {
	joinOCRNumbers(pc)
	for j := range pc.spans {
		s := &pc.spans[j]
		if s.graphics.mode != 3 || !strings.ContainsAny(s.text, "0123456789(") && ocrLabelLen(s.text) == 0 {
			continue
		}
		// Split only the rare span that changes.
		changed := false
		for rest := s.text; rest != "" && !changed; {
			var w string
			w, rest, _ = strings.Cut(rest, " ")
			changed = ocrNumberWord(w) != w
		}
		if changed {
			fields := strings.Split(s.text, " ")
			for i, w := range fields {
				fields[i] = ocrNumberWord(w)
			}
			s.text = strings.Join(fields, " ")
		}
	}
}

// ocrNumberWord repairs one word that holds a number.
func ocrNumberWord(w string) string {
	w = ocrBracketYear(w)
	w = ocrLabelNumber(w)
	// "on" read as "011": no number is written with a nought and two ones.
	if num, rest := w[:min(len(w), 3)], w[min(len(w), 3):]; num == "011" && strings.Trim(rest, ".,;:") == "" {
		return "on" + rest
	}
	// A lone nought with a dot is the initial O ("O. Chinnappa Reddy") or
	// Order ("O. 47 r. 1"); a number never ends a sentence as "0.".
	if strings.TrimPrefix(w, "(") == "0." {
		return w[:len(w)-2] + "O."
	}
	// "u/s.302" read as "uls.302": nothing else is spelt "uls".
	for _, uls := range []string{"uls.", "Uls.", "ulss.", "Ulss."} {
		if i := strings.Index(w, uls); i >= 0 && (i == 0 || !ocrAlnum(w[i-1])) && i+len(uls) < len(w) && ocrDigit(w[i+len(uls)]) {
			w = w[:i+1] + "/" + w[i+2:]
		}
	}
	// "673of1959": the words between two numbers read without spaces.
	for _, word := range []string{"of", "and"} {
		if i := strings.Index(w, word); i > 0 && ocrDigit(w[i-1]) && i+len(word) < len(w) && ocrDigit(w[i+len(word)]) {
			w = w[:i] + " " + word + " " + w[i+len(word):]
		}
	}
	// "of2011)": split here too, so the number below is a number of its own.
	if len(w) > 2 && strings.HasPrefix(w, "of") && ocrDigit(w[2]) {
		w = "of " + w[2:]
	}
	// "15(I)", "30(l)(b)", "201I": I and l right after a number, or alone
	// in brackets after one, are ones. A letter after a number is a
	// capital from the start of the alphabet ("207A"); I is rare and l never.
	var b []byte
	for i := 1; i < len(w); i++ {
		if w[i] != 'I' && w[i] != 'l' || i+1 < len(w) && ocrLetter(w[i+1]) {
			continue
		}
		var one bool
		if w[i-1] == '(' {
			// "15(I)", "(I)(e)"
			one = i+1 < len(w) && w[i+1] == ')' && (i >= 2 && (ocrDigit(w[i-2]) || w[i-2] == ')') || i+2 < len(w) && w[i+2] == '(')
		} else {
			// The digits before it are a number, not part of a word ("w1ll").
			k := i
			for k > 0 && ocrDigit(w[k-1]) {
				k--
			}
			one = k < i && (k == 0 || !ocrLetter(w[k-1]))
		}
		if !one {
			continue
		}
		if b == nil {
			b = []byte(w)
		}
		b[i] = '1'
	}
	if b != nil {
		return string(b)
	}
	return w
}

// ocrLabelLen returns the length of the label that word w starts with, or 0:
// a witness ("PW", "P.W.", "DW-"), "No." or "Nos.", or an exhibit ("Ex.P",
// "Exh.D-"). A number follows such a label. Exhibits without the party's
// letter may be lettered ("Ex. I"), so they only count before a digit.
func ocrLabelLen(w string) int {
	if w == "" || strings.IndexByte("PDCNnE", w[0]) < 0 {
		return 0 // most words: no label starts so
	}
	i := 0
	switch {
	case len(w) > 2 && strings.IndexByte("PDC", w[0]) >= 0 && w[1] == 'W':
		i = 2
	case len(w) > 3 && strings.IndexByte("PDC", w[0]) >= 0 && w[1] == '.' && w[2] == 'W':
		i = 3
	case strings.HasPrefix(w, "No.") || strings.HasPrefix(w, "NO.") || strings.HasPrefix(w, "no."):
		i = 3
	case strings.HasPrefix(w, "Nos.") || strings.HasPrefix(w, "NOS.") || strings.HasPrefix(w, "nos."):
		i = 4
	default:
		for _, ex := range [...]string{"Ex.", "Exh.", "Exs.", "Ext.", "EX.", "EXH."} {
			if strings.HasPrefix(w, ex) {
				i = len(ex)
				if i < len(w) && strings.IndexByte("PDC", w[i]) >= 0 {
					i++
				} else if i == len(w) || !ocrDigit(w[i]) {
					return 0
				}
				break
			}
		}
		if i == 0 {
			return 0
		}
	}
	if i < len(w) && (w[i] == '.' || w[i] == '-') {
		i++
	}
	return i
}

// ocrLabelNumber repairs the number after a label (ocrLabelLen) read with
// letters for digits: "PWl" and "P.W.l" are PW1, "Ex.Pl" is Ex.P1, "No.l"
// is No.1 and "PWIO" is PW10. Without a digit the number must be a one,
// maybe followed by noughts, so that "No.II" stays a Roman two.
func ocrLabelNumber(w string) string {
	n := ocrLabelLen(w)
	if n == 0 {
		return w
	}
	end := len(w)
	for end > n && strings.IndexByte(".,;:)", w[end-1]) >= 0 {
		end--
	}
	num := w[n:end]
	if num == "" || num[0] == 'O' || ocrDigits(num) || strings.Trim(num, "0123456789IlO|") != "" {
		return w
	}
	if !strings.ContainsAny(num, "0123456789") && strings.TrimRight(num[1:], "O") != "" {
		return w
	}
	b := []byte(w)
	for i := n; i < end; i++ {
		switch b[i] {
		case 'I', 'l', '|':
			b[i] = '1'
		case 'O':
			b[i] = '0'
		}
	}
	return string(b)
}

// ocrBracketYear repairs the brackets around a year ("[1950J", "(1950]",
// "[19501"). Volumes of the reports are cited by year in square brackets,
// other reports by year in round ones; the two are never mixed, so a square
// one on either side, or a closing one read as J, means square.
func ocrBracketYear(w string) string {
	if len(w) < 6 || w[0] != '[' && w[0] != '(' || !ocrYear(w[1:5]) || strings.Trim(w[6:], ".,;:") != "" {
		return w
	}
	open, close := w[0], w[5]
	switch {
	case open == '[' && close == ']' || open == '(' && close == ')':
	case open == '[' && strings.IndexByte(")1lIJj", close) >= 0, open == '(' && strings.IndexByte("]Jj", close) >= 0:
		return "[" + w[1:5] + "]" + w[6:]
	case open == '(' && strings.IndexByte("1lI", close) >= 0:
		return "(" + w[1:5] + ")" + w[6:]
	}
	return w
}

// numberOCRFootnotes restores the numbers of footnote references. Old
// reports set them small and raised after the word ("Sonajee(4)"), and the
// OCR often reads the digit as a quote: "Sonajee(')". A page numbers its
// footnotes from 1 in reading order, so an unread reference is one more
// than the reference before it.
func numberOCRFootnotes(pc *pageContent) {
	type mark struct {
		j, at int // span and the offset of its "("
		n     int // the number read, or 0
	}
	var marks []mark
	for j := range pc.spans {
		s := &pc.spans[j]
		at := strings.LastIndexByte(s.text, '(')
		if s.graphics.mode != 3 || at < 1 || !ocrLetter(s.text[at-1]) && strings.IndexByte(",.;", s.text[at-1]) < 0 {
			continue
		}
		inner, _, ok := strings.Cut(s.text[at+1:], ")")
		n, _ := strconv.Atoi(inner)
		if ok && (inner == "'" || n > 0 && len(inner) <= 2 && ocrDigits(inner)) {
			marks = append(marks, mark{j, at, n})
		}
	}
	if !slices.ContainsFunc(marks, func(m mark) bool { return m.n == 0 }) {
		return
	}
	// Reading order: by line, then left to right. The layer's own order
	// sometimes lists a line's words out of order.
	slices.SortStableFunc(marks, func(a, b mark) int {
		sa, sb := &pc.spans[a.j], &pc.spans[b.j]
		if math.Abs(sa.baseline-sb.baseline) < sa.size*.3 {
			return cmp.Compare(sa.box.X, sb.box.X)
		}
		return cmp.Compare(sa.baseline, sb.baseline)
	})
	last := 0
	for _, m := range marks {
		if m.n > 0 {
			last = m.n
			continue
		}
		last++
		s := &pc.spans[m.j]
		s.text = s.text[:m.at+1] + strconv.Itoa(last) + s.text[m.at+2:]
	}
}

// Words that a number follows: "section 5B", "u/s. 10A", "respondent 1".
var ocrNumbered = map[string]bool{
	"s": true, "ss": true, "us": true, "uss": true, "section": true, "sections": true, "sec": true,
	"art": true, "arts": true, "article": true, "articles": true, "r": true, "rr": true, "rule": true, "rules": true,
	"regulation": true, "regulations": true, "cl": true, "clause": true, "clauses": true, "item": true, "items": true,
	"no": true, "nos": true, "para": true, "paragraph": true, "paragraphs": true, "pw": true, "pws": true, "dw": true,
	"respondent": true, "respondents": true, "petitioner": true, "petitioners": true,
	"appellant": true, "appellants": true, "defendant": true, "defendants": true, "rs": true,
}

// Letters the OCR reads in place of digits, and the digits they stand for.
// The lower-case ones only count next to a real digit ("s8" is 58).
const ocrDigitShapes, ocrShapeDigits = "IlJOSos", "1110505"

// ocrNumeral returns the number that a word read with letters for digits
// stands for ("SB" is 5B, "lOA" is 10A, "JO" is 10, "13IA" is 131A), or "".
// Only a word made wholly of digits and such letters is read as a number,
// and only where a number belongs: after a word like "section", or "1."
// opening a judgment after the judge's name. next is the word after it.
// Two misreads that only the neighbours give away are repaired here too
// ("110" for "no", J for a margin reference's closing bracket), and a
// label's number is returned as it is, so that no spelling rule turns PW1
// into a word.
func ocrNumeral(pre, core, suf, prev, next string) string {
	if n := ocrLabelLen(core); n > 0 && n < len(core) && ocrDigits(core[n:]) {
		return core
	}
	// "no" read as "110" between two words: a number there would follow a
	// word like "section" ("Rule 110 of").
	if core == "110" && pre == "" {
		_, pCore, pSuf := splitOCRWord(prev)
		nPre, nCore, _ := splitOCRWord(next)
		if pSuf == "" && ocrLower(pCore) && !ocrNumbered[pCore] && nPre == "" && ocrLower(nCore) {
			return "no"
		}
	}
	// The closing bracket of a reference to the margin letters of a page
	// read as J, l or 1: "[349 DJ" is [349 D], "[421 A-DJ" is [421 A-D],
	// "[518 E-F, 519 A-B, DJ" is [... D].
	if n := len(core); n >= 2 && strings.IndexByte("Jjl1I", core[n-1]) >= 0 && ocrMarginLetters(core[:n-1]) {
		pPre, pCore, pSuf := splitOCRWord(prev)
		if pPre == "" && (pSuf == "" && len(pCore) >= 2 && len(pCore) <= 4 && ocrDigits(pCore) || pSuf == "," && ocrMarginLetters(pCore)) {
			return core[:n-1] + "]"
		}
	}
	n := len(core)
	if n >= 2 && core[n-1] >= 'A' && core[n-1] <= 'H' {
		n-- // a section letter: 5B
	}
	digit := false
	for i := range n {
		switch {
		case ocrDigit(core[i]):
			digit = true
		case strings.IndexByte(ocrDigitShapes, core[i]) < 0:
			return ""
		}
	}
	if !digit && strings.ContainsAny(core, "os") || digit && !strings.ContainsAny(core[:n], ocrDigitShapes) {
		return ""
	}
	// A capital I or J closing a number is a section letter too: section 80J
	// of the Income Tax Act.
	if digit && n == len(core) && strings.IndexByte("IJ", core[n-1]) >= 0 {
		return ""
	}
	pPre, pCore, pSuf := splitOCRWord(prev)
	if core == "I" && strings.HasPrefix(suf, ".") && (pCore == "J" || strings.EqualFold(pCore, "judgment") || strings.EqualFold(pCore, "order")) {
		return "1"
	}
	switch core {
	// Alone, S and J are initials, and II and III numerals of a list.
	case "S", "J", "II", "III", "IS", "SO":
		return ""
	}
	// "appellants, I hereby": a comma ends the phrase. A capital initial
	// ("S. I. Ahmed") is not an abbreviation of "section".
	if pre != "" || pPre != "" || pSuf != "" && pSuf != "." || len(pCore) == 1 && pCore[0] < 'a' || !ocrNumbered[ocrNorm(pCore)] {
		return ""
	}
	b := []byte(core)
	for i := range n {
		if k := strings.IndexByte(ocrDigitShapes, core[i]); k >= 0 {
			b[i] = ocrShapeDigits[k]
		}
	}
	return string(b)
}

// ocrLower reports whether w is a word of lower-case letters.
func ocrLower(w string) bool {
	for i := 0; i < len(w); i++ {
		if w[i] < 'a' || w[i] > 'z' {
			return false
		}
	}
	return w != ""
}

// ocrMarginLetters reports whether w names margin letters of a page: "D"
// or "A-D". Two capitals without a hyphen are more often an abbreviation
// (ACJ, the Accident Claims Journal; CBI).
func ocrMarginLetters(w string) bool {
	margin := func(c byte) bool { return c >= 'A' && c <= 'H' }
	switch len(w) {
	case 1:
		return margin(w[0])
	case 3:
		return margin(w[0]) && w[1] == '-' && margin(w[2])
	}
	return false
}
