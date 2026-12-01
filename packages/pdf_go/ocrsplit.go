package pdfextractor

import (
	"math"
	"slices"
	"strings"
)

// The OCR layer of old scans runs words together where the print leaves a
// narrow space: "clearthatthe", "MMDRAct", "involved.in", "JULY13,2016",
// "11S.C.R.509". splitWords puts the spaces back. Letters are split into
// corpus words when that reading is much more likely than one unknown word;
// a speck or dot between two words, and the digits of dates and citations,
// are split where the reports print a space.

const (
	// What a space the OCR dropped costs, in nats, between two words the
	// corpus often has side by side, or at a change of case ("theArmed",
	// "MMDRAct"), and between other words.
	ocrSplitCost         = 4
	ocrSplitUnlistedCost = 24
	// The least corpus count of a word that a merged word is split into, and
	// of a two-letter one: rarer short words are mostly endings ("alcohol ic").
	ocrSplitMinCount   = 5
	ocrSplitShortCount = 2000
	// The count of the words that are not prefixes ("the", "or", "is", but
	// not "non", "sub" or "bye").
	ocrSplitCommonCount = 20000
	// A run of letters the corpus has this often is a word, not a merge.
	ocrSplitKnownCount = 20
	// How many times more often than joined the corpus must have the words of
	// a joined word it knows side by side.
	ocrSplitJoinedRatio = 200
	// A word the document uses more often is not looked up.
	ocrSplitDocCount = 2
	// Longer runs of letters are not split.
	ocrSplitMaxLen = 30
)

// ocrNumberAfter reports whether the reports print w (small letters) before
// a number with a space: months ("JULY13,2016"), law reports ("SCR563") and
// words that cite a provision. These are switches, not maps, so that
// programs pay nothing for them at start.
func ocrNumberAfter(w string) bool {
	switch w {
	case "january", "february", "march", "april", "may", "june", "july", "august", "september", "october", "november", "december",
		"para", "paragraph", "rule", "section", "article", "page", "dated", "of", "on":
		return true
	}
	return ocrReportName(w)
}

// ocrReportName reports whether w (small letters) is a law report cited
// between a volume or year and a page: "1961 SC 1596".
func ocrReportName(w string) bool {
	switch w {
	case "sc", "scc", "scr", "stc", "itr", "air", "scale", "lah", "bom", "cal", "mad", "all", "pat", "ker", "guj":
		return true
	}
	return false
}

// ocrTitle reports whether w (small letters) is a title before a name:
// "Ms.Arti" is "Ms. Arti".
func ocrTitle(w string) bool {
	switch w {
	case "mr", "mrs", "ms", "dr", "sr", "smt", "shri", "sri":
		return true
	}
	return false
}

// splitWords puts together the pieces of words the OCR split, and splits the
// words that are several words run together. It runs last, so that a misread
// word has been respelled before it could be taken for two words.
func (f *ocrFixer) splitWords(fields []string, words []ocrWord, neighbors []ocrNeighbor, fixed []bool) {
	field := func(k int) string {
		if k < 0 {
			return ""
		}
		return fields[words[k].field]
	}
	for _, n := range neighbors {
		i := words[n.i].field
		w := fields[i]
		if fixed[i] {
			continue
		}
		split, piece := ocrMaySplit(w, f.freq)
		if !piece {
			// A piece of a word: with the word before or after it, which may
			// start the next line ("require" "ment").
			for _, p := range [2][2]int{{n.prev, n.i}, {n.i, n.next}} {
				if p[0] < 0 || p[1] < 0 || fixed[words[p[0]].field] || fixed[words[p[1]].field] {
					continue
				}
				if j := ocrJoinWords(field(p[0]), field(p[1])); j != "" {
					a, b := words[p[0]].field, words[p[1]].field
					fields[a], fields[b] = j, ""
					fixed[a], fixed[b] = true, true
					split = false
					break
				}
			}
		}
		if !split {
			continue
		}
		if s := ocrSplitWord(w, field(n.prev), field(n.next)); s != w {
			fields[i], fixed[i] = s, true
		}
	}
}

// ocrCount returns the corpus count of letters, a word of at most
// ocrSplitMaxLen letters in any case.
func ocrCount(letters string) int {
	var buf [ocrSplitMaxLen]byte
	lower := buf[:len(letters)]
	for i := range len(letters) {
		lower[i] = letters[i] | 0x20
	}
	_, n := ocrLex().find(string(lower))
	return n
}

// ocrJoinWords returns x and y as one word if they are the pieces of a word
// the OCR split ("Govern ment", "appel lant", "deci. sion"), or "". One of
// them is known not to be a word; the corpus must know the whole word.
func ocrJoinWords(x, y string) string {
	xpre, a, xsuf := splitOCRWord(x)
	ypre, b, ysuf := splitOCRWord(y)
	if len(a) < 2 || len(b) < 2 || len(a)+len(b) > ocrSplitMaxLen || ypre != "" || xsuf != "" && xsuf != "." ||
		strings.Trim(xpre, "([\"'") != "" || strings.Trim(ysuf, ".,;:)]'\"") != "" {
		return ""
	}
	// Small letters after any word ("Govern ment"), or capitals after
	// capitals ("ST ATE"); not "the ACT" or "Supreme Court".
	aLetters, _, aUpper := ocrCase(a)
	_, bLower, bUpper := ocrCase(b)
	if !aLetters || !(aUpper && bUpper || !aUpper && bLower) || ocrCount(a+b) < ocrSplitKnownCount {
		return ""
	}
	return xpre + a + b + ysuf
}

// ocrCase reports whether s is all letters, all small letters or all capitals.
func ocrCase(s string) (letters, lower, upper bool) {
	letters, lower, upper = true, true, true
	for i := range len(s) {
		c := s[i]
		lower = lower && c >= 'a' && c <= 'z'
		upper = upper && c >= 'A' && c <= 'Z'
		letters = letters && ocrLetter(c)
	}
	return letters, lower, upper
}

// ocrMaySplit is a quick test that most words fail: whether w has letters
// next to digits, punctuation between letters or digits, a capital after a
// small letter, or is a run of letters the lexicon does not know. A run of
// letters that is not even a word piece (see ocrWordPiece) may also be a
// piece of a word.
func ocrMaySplit(w string, freq map[string]int) (split, piece bool) {
	if len(w) < 3 {
		return false, true
	}
	core, suf, small := w, "", true
	for i := range len(w) {
		if c := w[i]; c < 'a' || c > 'z' {
			small = false
			break
		}
	}
	// Most words are small letters only, which only the lexicon can split.
	if !small {
		_, core, suf = splitOCRWord(w)
		if len(core) < 3 || ocrBroken(suf) {
			return false, true
		}
		letters := true
		for i := 1; i < len(core); i++ {
			a, b := core[i-1], core[i]
			switch {
			case !ocrLetter(b):
				letters = false
				if ocrAlnum(a) != ocrAlnum(b) || ocrLetter(a) {
					return true, true
				}
			case !ocrLetter(a) || a >= 'a' && b <= 'Z':
				return true, true
			case i >= 2 && b >= 'a' && a <= 'Z' && core[i-2] <= 'Z':
				return true, true // "MMDRAct"
			}
		}
		if !letters {
			return false, true
		}
	}
	if len(core) < 4 || len(core) > ocrSplitMaxLen {
		return false, true
	}
	if core[len(core)-1] == 'v' && core[len(core)-2] <= 'Z' && strings.HasPrefix(suf, ".") {
		return true, true // "REDDYv."
	}
	// Words the document uses often are words, as the speller takes them,
	// and looking them up would cost more than it finds.
	var buf [ocrSplitMaxLen]byte
	lower := buf[:len(core)]
	for i := range len(core) {
		lower[i] = core[i] | 0x20
	}
	if freq[string(lower)] > ocrSplitDocCount {
		return false, true
	}
	_, n := ocrLex().find(string(lower))
	return n < ocrSplitKnownCount, n >= ocrSplitMinCount
}

// ocrRun is a run of one kind of byte in a word: letters, digits or other.
type ocrRun struct {
	s    string
	kind byte // 'a', '0' or '.'
}

func ocrRuns(core string, runs []ocrRun) []ocrRun {
	kind := func(c byte) byte {
		switch {
		case ocrLetter(c):
			return 'a'
		case ocrDigit(c):
			return '0'
		}
		return '.'
	}
	for i := 0; i < len(core); {
		k, j := kind(core[i]), i+1
		for j < len(core) && kind(core[j]) == k {
			j++
		}
		runs = append(runs, ocrRun{core[i:j], k})
		i = j
	}
	return runs
}

// ocrSplitWord returns w with spaces where the OCR dropped them, or w.
func ocrSplitWord(w, prev, next string) string {
	pre, core, suf := splitOCRWord(w)
	// The S.C.R. reports, cited with a volume before and a page after
	// ("11S.C.R.509"), and read without their last dot ("S.C.R1976").
	if i := strings.Index(core, "S.C.R"); i >= 0 {
		head, tail := core[:i], core[i+len("S.C.R"):]
		tail = strings.TrimPrefix(tail, ".")
		var b strings.Builder
		if head != "" {
			b.WriteString(ocrSplitWord(head, prev, "S.C.R."))
			if ocrDigit(head[len(head)-1]) {
				b.WriteByte(' ')
			}
		}
		b.WriteString("S.C.R")
		if tail != "" && ocrAlnum(tail[0]) {
			b.WriteString(". ")
			tail = ocrSplitWord(tail, "", next)
		} else if strings.HasPrefix(core[i+len("S.C.R"):], ".") {
			b.WriteByte('.')
		}
		return pre + b.String() + tail + suf
	}
	// The runs and their words stay on the stack; no word has more runs.
	var runBuf [16]ocrRun
	runs := ocrRuns(core, runBuf[:0])
	if len(runs) > len(runBuf) {
		return w // "1.2.3.4.5.6.7.8.9"
	}
	// Each run of letters read as words.
	var pieces [16][]string
	var wordBuf [16]string
	for k, r := range runs {
		if r.kind != 'a' {
			continue
		}
		s, versus := r.s, false
		// "REDDYv." in the title of a case: the "v." of versus.
		if n := len(s); n >= 3 && s[n-1] == 'v' && s[n-2] <= 'Z' && (k+1 < len(runs) && runs[k+1].s[0] == '.' || k+1 == len(runs) && strings.HasPrefix(suf, ".")) {
			s, versus = s[:n-1], true
		}
		wordBuf[k] = s
		pieces[k] = wordBuf[k : k+1 : k+1]
		if len(s) >= 4 && len(s) <= ocrSplitMaxLen {
			var before, after string
			if k == 0 && pre == "" {
				if _, c, s := splitOCRWord(prev); s == "" {
					before = c
				}
			}
			if k == len(runs)-1 && suf == "" {
				_, after, _ = splitOCRWord(next)
			}
			if seg := ocrSegment(s, before, after); seg != nil {
				pieces[k] = seg
			}
		}
		if versus {
			pieces[k] = append(pieces[k], "v")
		}
	}
	// Letters between numbers that are a word of their own: "1961SC1596",
	// "1SCC520", "671dated10.6.1987", "1to5", but not "207A", "2nd", the
	// printer's code "7-768SCJ/77" or a misread "i11te11tio11".
	between := func(k int) bool {
		if k < 1 || runs[k-1].kind != '0' || k+1 >= len(runs) || !(runs[k+1].kind == '0' || runs[k+1].s == "." && k+2 < len(runs) && runs[k+2].kind == '0') {
			return false
		}
		b := pieces[k][0]
		if ocrReportName(strings.ToLower(b)) {
			return true
		}
		_, n := ocrLex().find(b)
		return len(pieces[k]) == 1 && len(b) >= 2 && n >= ocrSplitShortCount && strings.ToLower(b) == b && !ocrOrdinal(b)
	}
	out := make([]byte, 0, len(w)+4)
	out = append(out, pre...)
	for k, r := range runs {
		var left, right ocrRun
		if k > 0 {
			left = runs[k-1]
		}
		if k+1 < len(runs) {
			right = runs[k+1]
		}
		switch {
		case r.kind == 'a':
			out = append(out, strings.Join(pieces[k], " ")...)
		case r.kind == '0':
			// "SCR563", "JULY13", but not "PW1" or "Haryana7" (a footnote).
			if left.kind == 'a' {
				if b := strings.ToLower(ocrLast(pieces[k-1])); ocrNumberAfter(b) || between(k-1) {
					out = append(out, ' ')
				}
			}
			out = append(out, r.s...)
			if right.kind == 'a' && between(k+1) {
				out = append(out, ' ')
			}
		case left.kind == 'a' && right.kind == 'a':
			// Whether the word before the gap starts the word, after nothing
			// but an opening bracket or quote.
			first := k == 1 && strings.Trim(pre, "([\"'") == ""
			out = append(out, ocrLetterGap(r.s, ocrLast(pieces[k-1]), pieces[k+1][0], first)...)
		case left.kind == '0' && right.kind == '0' && r.s == "," && len(left.s) <= 2 && ocrYear(right.s) && (k < 2 || runs[k-2].s != ","):
			// "JULY13,2016": no number is grouped so.
			out = append(out, ", "...)
		case left.kind == '0' && right.kind == 'a' && r.s == "," && ocrWordPiece(pieces[k+1][0]):
			// "154,Raja", "1911,the".
			out = append(out, ", "...)
		case left.kind == '0' && right.kind == '0' && r.s == ")" && ocrYear(left.s) && (k >= 2 && (runs[k-2].s == "(" || runs[k-2].s == "[") || k == 1 && (strings.HasSuffix(pre, "(") || strings.HasSuffix(pre, "["))):
			// "(2001)6 SCC 574": the volume after the year.
			out = append(out, ") "...)
		case left.kind == '0' && right.kind == 'a' && (r.s == "/" || r.s == "/-") && ocrAmount(runs[:k]) && strings.ToLower(right.s) == right.s && len(right.s) >= 2 && ocrWordPiece(pieces[k+1][0]):
			// "250/per" is "250/- per": amounts of rupees end in "/-".
			out = append(out, "/- "...)
		default:
			out = append(out, r.s...)
		}
	}
	out = append(out, suf...)
	return string(out)
}

func ocrLast(s []string) string { return s[len(s)-1] }

// ocrAmount reports whether runs are a number of digits, commas and dots.
func ocrAmount(runs []ocrRun) bool {
	for _, r := range runs {
		if r.kind == 'a' || r.kind == '.' && strings.Trim(r.s, ",.") != "" {
			return false
		}
	}
	return true
}

// ocrLetterGap returns what replaces punctuation p between the letters of
// words a and b: p itself when the two are one word ("sub-section",
// "S.C.R.", "evid,ence"), or the space that the OCR read as a speck or a dot.
// first says that a starts the word.
func ocrLetterGap(p, a, b string, first bool) string {
	la, lb := strings.ToLower(a), strings.ToLower(b)
	capB := b[0] <= 'Z'
	gap, pair := ocrSpeckGap(p, a, b, la, lb, first, capB)
	if gap == p {
		return p
	}
	if pair < 0 {
		pair = ocrPair(la, lb)
	}
	if _, n := ocrLex().find(la + lb); n > 0 && pair < ocrSplitJoinedRatio*n {
		return p // "be.fore", "pro.fits", "Income.tax": one word, not two
	}
	return gap
}

// ocrSpeckGap is ocrLetterGap but for words the corpus has joined, and with
// the count of the pair ab if it looked it up, or -1.
func ocrSpeckGap(p, a, b, la, lb string, first, capB bool) (string, int) {
	switch {
	case strings.Trim(p, "-") == "":
		// "the-petitioner"; other words join with a hyphen, as do the words
		// of "out-of-the-way".
		if first && (la == "the" || la == "and") && !capB && ocrWordPiece(b) {
			return " ", -1
		}
		return p, -1
	case p == "." && b == "v" && a[len(a)-1] <= 'Z':
		return ". ", -1 // "C.I.T.v."
	case p == "." && first && ocrTitle(la) && capB && len(b) >= 2:
		// "Ms.Arti", but not "G.O.Ms.No.119".
		return ". ", -1
	case strings.Contains(p, ","):
		// "Thus,the", "Singh,Abhishek", "AGRAWAL,J."; not a comma read
		// for a letter ("Bhai,Ja").
		if strings.Trim(p, ",.") == "" && ocrNameOrWord(a) && (ocrNameOrWord(b) || len(b) == 1 && capB) {
			return p + " ", -1
		}
		return p, -1
	case strings.Trim(p, ".·~•_'\":;") != "" || len(a) < 2 || len(b) < 2:
		return p, -1
	}
	// A speck or dot between two corpus words: they must be common
	// neighbours, or a sentence ending before a capital ("Act.The"), or a
	// dot or quote before a small letter ("deceased.cannot"). A middle dot
	// or a tilde is often a hyphen ("self~defence"), as is a dot after a
	// short prefix ("non.economic").
	pair := ocrPair(la, lb)
	words := ocrWordPiece(a) && len(b) >= 3 && ocrWordPiece(b)
	sentence := pair == 0 && capB && p == "." && words
	loose := !capB && strings.Trim(p, ".'\"_:") == "" && words && (len(a) >= 4 || ocrCommon(la))
	switch {
	case pair == 0 && !sentence && !loose:
		return p, pair
	case strings.ContainsAny(p, ":;"):
		return strings.Trim(p, ".·~•_'\"") + " ", pair
	case strings.Contains(p, "\""):
		return " \"", pair
	case sentence:
		return ". ", pair
	}
	return " ", pair
}

// ocrPair returns how often the corpus has b after a, if it lists the pair.
func ocrPair(a, b string) int {
	lex := ocrLex()
	rec, n := lex.find(a)
	_, m := lex.find(b)
	if min(n, m) < ocrBigramMin {
		return 0
	}
	return ocrPairCount(lex.after(rec), b)
}

// ocrCommon reports whether w is one of the most common words ("the", "is").
func ocrCommon(w string) bool {
	_, n := ocrLex().find(w)
	return n >= ocrSplitCommonCount
}

// ocrWordPiece reports whether w (one case) is a corpus word common enough
// to be one of the words of a merged word.
func ocrWordPiece(w string) bool {
	if w == "a" {
		return true
	}
	_, n := ocrLex().find(strings.ToLower(w))
	return len(w) >= 3 && n >= ocrSplitMinCount || len(w) == 2 && n >= ocrSplitShortCount
}

// ocrNameOrWord reports whether w is a corpus word or looks like a name.
func ocrNameOrWord(w string) bool {
	return ocrWordPiece(w) || len(w) >= 3 && w[0] <= 'Z' && (len(w) == 3 || w[1] >= 'a' || w[2] <= 'Z')
}

// ocrOrdinal reports whether letters after a number make it an ordinal.
func ocrOrdinal(s string) bool {
	switch strings.ToLower(s) {
	case "st", "nd", "rd", "th":
		return true
	}
	return false
}

// ocrSegment reads the letters s, at most ocrSplitMaxLen of them, as the most
// likely run of corpus words, given the words before and after it ("" for
// none), and returns the words in s's spelling, or nil when s is a known
// word or more likely one unknown word.
func ocrSegment(s, before, after string) []string {
	lex := ocrLex()
	var buf [ocrSplitMaxLen]byte
	for i := range len(s) {
		buf[i] = s[i] | 0x20
	}
	lower := string(buf[:len(s)])
	n := len(lower)
	wholeRec, whole := lex.find(lower)
	if whole >= ocrSplitKnownCount {
		return nil
	}
	// A state is a word of a reading, lower[start:end], with the best score
	// of a reading up to its end. They are found in the order of their
	// starts, so the words a state follows come before it.
	type state struct {
		start, end, rec, count int
		score                  float64
		back                   int // the state of the word before, or -1
		pair                   int // the corpus count of the word before and this one
	}
	var stateBuf [64]state
	states := stateBuf[:0]
	var reached [ocrSplitMaxLen + 1]bool // whether a word ends there
	split := false                       // whether a word other than s ends at n
	for j := 0; j < n; j++ {
		if j > 0 && !reached[j] {
			continue
		}
		for i := j + 1; i <= n; i++ {
			// The only word of one letter is "a", whether it is this word
			// or the letter this word leaves at the end.
			if i == j+1 && s[j] != 'a' || i == n-1 && s[n-1] != 'a' {
				continue
			}
			w := lower[j:i]
			rec, count := wholeRec, whole
			if j > 0 || i < n {
				rec, count = lex.find(w)
			}
			// Every word but the whole must be a word piece (see ocrWordPiece).
			if count == 0 || !(j == 0 && i == n) && !(w == "a" && s[j] == 'a' || len(w) >= 3 && count >= ocrSplitMinCount || len(w) == 2 && count >= ocrSplitShortCount) {
				continue
			}
			reached[i] = true
			split = split || i == n && j > 0
			states = append(states, state{j, i, rec, count, math.Inf(-1), -1, 0})
		}
	}
	// Most words cannot be read as several, and need no scores.
	if !split {
		return nil
	}
	// cond returns ln P(w | the word of record rec with count c), and the
	// count of the pair if it is listed.
	cond := func(rec, c int, w string, count int) (float64, int) {
		pw := (float64(count) + .5) / lex.total
		if rec < 0 {
			return math.Log(pw), 0
		}
		pair := 0
		if min(c, count) >= ocrBigramMin {
			pair = ocrPairCount(lex.after(rec), w)
		}
		return ocrBigramProb(pair, float64(c), pw), pair
	}
	beforeRec, beforeCount := -1, 0
	if before != "" {
		beforeRec, beforeCount = lex.find(strings.ToLower(before))
	}
	for k := range states {
		st := &states[k]
		j, w := st.start, lower[st.start:st.end]
		if j == 0 {
			st.score, _ = cond(beforeRec, beforeCount, w, st.count)
			continue
		}
		// A capital after a small letter, or starting a word after capitals.
		caseChange := s[j] <= 'Z' && (s[j-1] >= 'a' || j+1 < n && s[j+1] >= 'a')
		for p := range k {
			q := &states[p]
			if q.end != j {
				continue
			}
			sc, pair := cond(q.rec, q.count, w, st.count)
			if pair > 0 || caseChange {
				sc -= ocrSplitCost
			} else {
				sc -= ocrSplitUnlistedCost
			}
			if sc += q.score; sc > st.score {
				st.score, st.back, st.pair = sc, p, pair
			}
		}
	}
	// Reading s as one word missing from the corpus, as respell scores it.
	prior := ocrUnlistedLower
	if s[0] <= 'Z' {
		prior = ocrUnlistedCapital
	}
	keep, best := math.Log(prior)-ocrWordCost(lower), -1
	afterRec, afterCount := -1, 0
	if after != "" {
		after = strings.ToLower(after)
		afterRec, afterCount = lex.find(after)
	}
	for p := range states {
		q := &states[p]
		if q.end != n {
			continue
		}
		sc := q.score
		if afterRec >= 0 {
			c, _ := cond(q.rec, q.count, after, afterCount)
			sc += c - math.Log((float64(afterCount)+.5)/lex.total)
		}
		if sc > keep {
			keep, best = sc, p
		}
	}
	if best < 0 || states[best].start == 0 {
		return nil
	}
	// The corpus has some compounds joined, from their hyphenated spelling
	// ("income-tax", "show-cause"): such a word stays whole unless the corpus
	// has its words side by side far more often.
	var out []string
	for p := best; p >= 0; p = states[p].back {
		if states[p].back >= 0 && states[p].pair < ocrSplitJoinedRatio*whole {
			return nil
		}
		out = append(out, s[states[p].start:states[p].end])
	}
	slices.Reverse(out)
	return out
}
