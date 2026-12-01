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

// ocrJoinHead reports whether an invisible word may run on into the next one
// without a space: it ends in a number, a bracket or slash, or a dot after a
// number or a provision.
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
		return head != "" && ocrDigit(head[len(head)-1]) || ocrProvisions[head]
	}
	return false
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
	case ocrDigit(x) && (ocrDigit(y) || y == ')'):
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
// where a bracket or dot leaves a little white.
const ocrJoinGap = .25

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
		for ok && strings.HasSuffix(a.text, " ") {
			// The next invisible word to the right on the line.
			k := -1
			for i := max(0, j-ocrJoinWindow); i < min(len(pc.spans), j+ocrJoinWindow+1); i++ {
				b := &pc.spans[i]
				if i == j || b.graphics.mode != 3 || drop != nil && drop[i] || b.box.X <= a.box.X || math.Abs(b.baseline-a.baseline) > a.size*.3 {
					continue
				}
				if k < 0 || b.box.X < pc.spans[k].box.X {
					k = i
				}
			}
			if k < 0 {
				break
			}
			b := &pc.spans[k]
			if gap := b.box.X - end; gap >= a.size*ocrJoinGap || gap < -a.size*.5 || !ocrJoinable(a.text, b.text) {
				break
			}
			a.text = strings.TrimRight(a.text, " ") + b.text
			a.box.W = b.box.X + b.box.W - a.box.X
			end, ok = ocrInkEnd(b)
			if drop == nil {
				drop = make([]bool, len(pc.spans))
			}
			drop[k] = true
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

// fixOCRNumbers repairs the numbers of a scanned page's invisible layer:
// pieces of one token are joined, then misreads that only show next to
// digits are undone.
func fixOCRNumbers(pc *pageContent) {
	joinOCRNumbers(pc)
	for j := range pc.spans {
		s := &pc.spans[j]
		if s.graphics.mode != 3 || !strings.ContainsAny(s.text, "0123456789(") {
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
const ocrDigitShapes, ocrShapeDigits = "IlJOS", "11105"

// ocrNumeral returns the number that a word read as letters stands for
// ("SB" is 5B, "lOA" is 10A, "JO" is 10), or "". Only a word made wholly of
// such letters is read as a number, and only where a number belongs: after
// a word like "section", or "1." opening a judgment after the judge's name.
func ocrNumeral(pre, core, suf, prev string) string {
	n := len(core)
	if n >= 2 && core[n-1] >= 'A' && core[n-1] <= 'H' {
		n-- // a section letter: 5B
	}
	for i := range n {
		if strings.IndexByte(ocrDigitShapes, core[i]) < 0 {
			return ""
		}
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
		b[i] = ocrShapeDigits[strings.IndexByte(ocrDigitShapes, core[i])]
	}
	return string(b)
}
