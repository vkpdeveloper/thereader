package pdfextractor

import (
	"cmp"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

type line struct {
	spans      []span
	baseline   float64
	math       bool
	box        Rect
	size       float64
	bold, mono bool
	role       string
	cells      []string
	starts     []float64
	text       string
	runs       []Run
	used       bool
}

var pageNumber = regexp.MustCompile(`(?i)^(?:page\s+)?(?:\d+|[ivxlcdm]+)(?:\s*(?:of|/)\s*\d+)?$`)
var marginDigits = regexp.MustCompile(`\d+`)
var sectionNumber = regexp.MustCompile(`^(?:[A-Z]|\d+)(?:\.\d+){1,3}\s+\p{L}`)
var bulletLine = regexp.MustCompile(`^(?:[•●▪◦‣]|[-*]\s|\d+[.)]\s)`)

// ligatures holds every character deLigature replaces.
const ligatures = "ﬁﬂﬀﬃﬄ\u00ad\u00a0"

var deLigature = strings.NewReplacer("ﬁ", "fi", "ﬂ", "fl", "ﬀ", "ff", "ﬃ", "ffi", "ﬄ", "ffl", "\u00ad", "", "\u00a0", " ")

// sizeTally counts characters per type size. A line or a few rows carry
// only a handful of sizes, so a slice beats a map here.
type sizeTally []sizeCount

type sizeCount struct {
	size  float64
	chars int
}

func (t *sizeTally) add(size float64, chars int) {
	for k := range *t {
		if (*t)[k].size == size {
			(*t)[k].chars += chars
			return
		}
	}
	*t = append(*t, sizeCount{size, chars})
}

// dominant returns the size carrying the most characters, the largest such
// size on a tie, starting from best characters at size current.
func (t sizeTally) dominant(current float64, best int) float64 {
	for _, e := range t {
		if e.chars > best || e.chars == best && e.size > current {
			current, best = e.size, e.chars
		}
	}
	return current
}

func spanBaseline(s span) float64 {
	if s.baseline != 0 {
		return s.baseline
	}
	return s.box.Y + s.box.H*.78
}

// Remove whole running lines, never character/kerning fragments. A number in
// an equation or a short word near a margin must not disappear in isolation.
func cleanMargins(pages []*pageContent) {
	if len(pages) < 2 {
		return
	}
	body := bodyFontSize(pages)
	grouped := make([][]*line, len(pages))
	counts := map[string]int{}
	key := func(pc *pageContent, l *line) string {
		if l.size > body*1.1 || (l.bold && l.size >= body*.98) || len(l.text) > 180 {
			return ""
		}
		side := "top:"
		if l.box.Y+l.box.H < pc.page.Height*.08 {
		} else if l.box.Y > pc.page.Height*.94 {
			side = "bottom:"
		} else {
			return ""
		}
		return side + marginDigits.ReplaceAllString(strings.ToLower(strings.TrimSpace(l.text)), "#")
	}
	for n, pc := range pages {
		// Only lines wholly inside the top or bottom band can be running
		// lines. They are grouped with a few lines of the body beside them,
		// since a neighbouring line can take a span as its script, and the
		// rest of the page is grouped once, later, by layout.
		var edges []span
		for _, s := range pc.spans {
			if b := spanBaseline(s); b < pc.page.Height*.08+body*4 || b > pc.page.Height*.94-body*4 {
				edges = append(edges, s)
			}
		}
		grouped[n] = makeLines(edges)
		seen := map[string]bool{}
		for _, l := range grouped[n] {
			if k := key(pc, l); k != "" && !seen[k] {
				counts[k]++
				seen[k] = true
			}
		}
	}
	type position struct {
		text string
		x, y float64
	}
	for n, pc := range pages {
		drop := map[position]bool{}
		for _, l := range grouped[n] {
			k := key(pc, l)
			if k != "" && (counts[k] >= max(2, min(6, (len(pages)+1)/2)) || pageNumber.MatchString(l.text)) {
				for _, s := range l.spans {
					drop[position{s.text, s.box.X, s.box.Y}] = true
				}
			}
		}
		kept := pc.spans[:0]
		for _, s := range pc.spans {
			if !drop[position{s.text, s.box.X, s.box.Y}] {
				kept = append(kept, s)
			}
		}
		pc.spans = kept
	}
}

func makeLines(spans []span) []*line {
	// Spans are large, so they are sorted by index and copied once, into
	// their line.
	order := make([]int, 0, len(spans))
	for i, s := range spans {
		if strings.TrimSpace(s.text) != "" {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(i, j int) int { return cmp.Compare(spanBaseline(spans[i]), spanBaseline(spans[j])) })
	lines := []*line{}
	for _, i := range order {
		s := spans[i]
		baseline := spanBaseline(s)
		var target *line
		if len(lines) > 0 {
			l := lines[len(lines)-1]
			if math.Abs(baseline-l.baseline) < math.Max(.6, math.Min(s.size, l.size)*.25) {
				target = l
			}
		}
		if target == nil {
			target = &line{box: s.box, baseline: baseline}
			lines = append(lines, target)
		} else {
			target.box = union(target.box, s.box)
		}
		target.size = math.Max(target.size, s.size)
		target.spans = append(target.spans, s)
	}
	weight := make([]float64, len(lines))
	for i, l := range lines {
		weight[i] = settleLine(l)
	}
	// Attach smaller raised/lowered glyphs to the nearby baseline. Coordinates
	// remain intact so visual math can retain both scripts at the same x position.
	// A host's box grows as it adopts, so a line is revisited until nothing more
	// attaches: a multi-digit marker then attaches whatever its glyph order.
	for i, l := range lines {
		for attached := true; attached; {
			attached = false
			kept := l.spans[:0]
			for _, s := range l.spans {
				var host *line
				best := math.Inf(1)
				accent := s.script == "" && strings.IndexFunc(s.text, func(r rune) bool { return !unicode.IsMark(r) && !unicode.IsSpace(r) }) < 0
				for j := max(0, i-4); j < min(len(lines), i+5); j++ {
					h := lines[j]
					dy := spanBaseline(s) - h.baseline
					if i == j || (!accent && h.size < s.size*1.18) || math.Abs(dy) > h.size*.72 || math.Abs(dy) < h.size*.12 {
						continue
					}
					// A script carries far less text than the line it decorates.
					// A lone oversized glyph (an OCR speck, a drop cap) must not
					// adopt a neighbouring line of ordinary text as its scripts.
					if !accent && weight[j] <= weight[i] {
						continue
					}
					dx := math.Max(h.box.X-s.box.X-s.box.W, s.box.X-h.box.X-h.box.W)
					if dx > h.size*.6 {
						continue
					}
					score := math.Abs(dy) + math.Max(0, dx)
					if score < best {
						host = h
						best = score
					}
				}
				if host != nil {
					s.script = "sup"
					if spanBaseline(s) > host.baseline {
						s.script = "sub"
					}
					host.spans = append(host.spans, s)
					host.box = union(host.box, s.box)
					attached = true
				} else {
					kept = append(kept, s)
				}
			}
			l.spans = kept
		}
	}
	out := make([]*line, 0, len(lines))
	for _, l := range lines {
		if len(l.spans) > 0 {
			finishLine(l)
			out = append(out, l)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if math.Abs(out[i].baseline-out[j].baseline) > .5 {
			return out[i].baseline < out[j].baseline
		}
		return out[i].box.X < out[j].box.X
	})
	return out
}

// settleLine gives a freshly grouped line the size and baseline of its
// dominant text (the size carrying the most characters) rather than its largest
// span, so one stray oversized glyph cannot redefine a line of body text. It
// returns the line's weight: its characters, each counted by its size.
func settleLine(l *line) float64 {
	var weights sizeTally
	total := 0.0
	for _, s := range l.spans {
		n := utf8.RuneCountInString(strings.TrimSpace(s.text))
		weights.add(math.Round(s.size*10)/10, n)
		total += float64(n) * s.size
	}
	class := weights.dominant(l.size, -1)
	l.size = 0
	sum, n := 0.0, 0
	for _, s := range l.spans {
		if math.Round(s.size*10)/10 == class {
			l.size = math.Max(l.size, s.size)
			sum += spanBaseline(s)
			n++
		}
	}
	l.baseline = sum / float64(n)
	return total
}

func finishLine(l *line) {
	slices.SortStableFunc(l.spans, func(a, b span) int { return cmp.Compare(a.box.X, b.box.X) })
	// Cells and runs are stretches of the line's text, so they are cut
	// from it at the end rather than built up piece by piece.
	var text strings.Builder
	cellStart := 0
	var runStarts []int
	l.cells = nil
	l.starts = nil
	l.runs = nil
	l.text = ""
	var weights sizeTally
	l.mono = true
	l.math = false
	l.bold = true
	for j, s := range l.spans {
		t := s.text
		// The replacer is slow and most text has nothing to replace.
		if strings.ContainsAny(t, ligatures) {
			t = deLigature.Replace(t)
		}
		gap := 0.0
		if j > 0 {
			prev := l.spans[j-1]
			gap = s.box.X - prev.box.X - prev.box.W
		}
		newCell := j == 0 || gap > math.Max(8, s.size*1.5)
		if newCell {
			if j > 0 {
				l.cells = append(l.cells, strings.TrimSpace(text.String()[cellStart:]))
			}
			cellStart = text.Len()
			l.starts = append(l.starts, s.box.X)
		}
		start := text.Len()
		if j > 0 && (gap > math.Max(1, s.size*.15) || ocrWordBreak(l.spans[j-1], s)) && !strings.HasSuffix(text.String(), " ") && !strings.HasPrefix(t, " ") {
			text.WriteByte(' ')
		}
		text.WriteString(t)
		if n := len(l.runs); n == 0 || l.runs[n-1].Bold != s.bold || l.runs[n-1].Italic != s.italic || l.runs[n-1].Link != s.link || l.runs[n-1].Script != s.script {
			l.runs = append(l.runs, Run{Bold: s.bold, Italic: s.italic, Link: s.link, Script: s.script})
			runStarts = append(runStarts, start)
		}
		if s.script == "" {
			weights.add(math.Round(s.size*10)/10, utf8.RuneCountInString(t))
		}
		l.math = l.math || (s.font != nil && s.font.math)
		l.bold = l.bold && s.bold
		l.mono = l.mono && s.mono
		if s.role != "" && s.role != "Span" {
			l.role = s.role
		}
	}
	if len(weights) == 0 {
		for _, s := range l.spans {
			l.size = math.Max(l.size, s.size)
		}
	}
	l.size = weights.dominant(l.size, 0)
	all := text.String()
	for k := range l.runs {
		end := len(all)
		if k+1 < len(runStarts) {
			end = runStarts[k+1]
		}
		l.runs[k].Text = all[runStarts[k]:end]
	}
	l.cells = append(l.cells, strings.TrimSpace(all[cellStart:]))
	l.text = strings.TrimSpace(all)
	if l.mono {
		l.text = strings.TrimRight(all, " \t\r\n")
	}
}

func (p *pdf) layout(pc *pageContent, bodySize float64) []Block {
	bodySpans, marginSpans := splitMargins(pc.spans, pc.page.Width)
	marginSpans = dropMarginSpecks(marginSpans, pc.page.Width)
	lines := makeLines(bodySpans)
	// A frame drawn on or near the page edge (common around scanned pages)
	// encloses everything, so it cannot delimit a table or algorithm. Near
	// the edge means in the outer 5% of the page and beyond all of its text.
	left, top := math.Inf(1), math.Inf(1)
	right, bottom := math.Inf(-1), math.Inf(-1)
	for _, s := range pc.spans {
		if strings.TrimSpace(s.text) != "" {
			left, top = math.Min(left, s.box.X), math.Min(top, s.box.Y)
			right, bottom = math.Max(right, s.box.X+s.box.W), math.Max(bottom, s.box.Y+s.box.H)
		}
	}
	outside := func(v, limit, first, last float64) bool {
		return v <= 1 || v >= limit-1 || v < math.Min(first, limit*.05) || v > math.Max(last, limit*.95)
	}
	var rules []ruling
	for _, r := range pc.rules {
		vertical := math.Abs(r.x1-r.x2) < 1
		horizontal := math.Abs(r.y1-r.y2) < 1
		if !(horizontal && outside(r.y1, pc.page.Height, top, bottom)) && !(vertical && outside(r.x1, pc.page.Width, left, right)) {
			rules = append(rules, r)
		}
	}
	algorithms := algorithmBlocks(lines, rules, bodySize)
	mathBlocks := p.mathBlocks(pc, lines)
	p.vectorAsset(pc, mathBlocks, lines)
	tables := detectTables(lines, rules, bodySize)
	// Rulings used by tables are represented by semantic rows; decorative paths
	// and chart geometry on other pages remain SVG assets.

	remaining := []*line{}
	for _, l := range lines {
		if !l.used {

			remaining = append(remaining, l)
		}
	}
	// Margin text follows the body so it cannot interrupt a sentence.
	ordered := append(columnOrder(remaining, pc.page.Width), makeLines(marginSpans)...)
	words := pageWords(ordered)
	for _, l := range ordered {
		if l.math || strings.Contains(l.text, "�") {
			p.inlineMath(pc, l)
		}
	}
	blocks := []Block{}
	var current *Block
	var previous *line
	flush := func() {
		if current != nil {
			if current.Kind == "code" {
				current.Text = strings.TrimRight(current.Text, " \t\r\n")
			} else {
				current.Text = strings.TrimSpace(current.Text)
			}
			if current.Kind == "code" {
				current.Language = codeLanguage(current.Text)
			}
			blocks = append(blocks, *current)
			current = nil
		}
	}
	for _, l := range ordered {
		if l.text == "" {
			continue
		}
		kind, level, role := classifyLine(l, bodySize)
		gap := 0.0
		if previous != nil {
			gap = l.box.Y - previous.box.Y - previous.box.H
		}
		join := current != nil && current.Kind == kind && kind != "heading" && kind != "list" && current.Role == role && previous != nil && gap >= -2 && gap < math.Max(l.size*.8, 4) && math.Abs(l.box.X-previous.box.X) < math.Max(l.size*2, 24)
		if kind == "heading" && current != nil && previous != nil {
			join = current.Kind == "heading" && current.Level == level && gap >= -2 && gap < l.size*.8 && (math.Abs(l.box.X-previous.box.X) < l.size || math.Abs((l.box.X+l.box.W/2)-(previous.box.X+previous.box.W/2)) < l.size*2)
		}
		if kind == "code" {
			join = current != nil && current.Kind == "code" && gap >= -2 && gap < l.size*3
		}
		if join {
			separator := " "
			if kind == "code" {
				separator = "\n"
				if gap > l.size*.9 {
					separator = "\n\n"
				}
				indent := int(math.Round(math.Max(0, l.box.X-current.Box.X) / math.Max(1, l.size*.6)))
				separator += strings.Repeat(" ", min(indent, 80))
			} else if kind == "paragraph" && !previous.math && !l.math && witnessedHyphen(current.Text, l.text, words) {
				current.Text = strings.TrimSuffix(current.Text, "-")
				trimRunHyphen(current.Runs)
				separator = ""
			} else if canDehyphenate(current.Text, l.text) || endsSoftHyphen(previous) {
				// A soft hyphen explicitly marks a discretionary break and was
				// removed during normalization. A visible hyphen could belong to
				// a compound word: keep it instead of guessing the author's word.
				separator = ""
			}
			current.Text += separator + l.text
			if len(l.runs) > 0 {
				runs := append([]Run(nil), l.runs...)
				runs[0].Text = separator + strings.TrimLeft(runs[0].Text, " ")
				current.Runs = append(current.Runs, runs...)
			}
			current.Box = union(current.Box, l.box)
		} else {
			flush()
			current = &Block{Kind: kind, Text: l.text, Runs: l.runs, Level: level, Role: role, Box: l.box}
		}
		previous = l
	}
	flush()
	// Tables and images are inserted near their original vertical position. Text
	// blocks keep column order; sorting the entire page by Y would interleave them.
	for _, b := range append(append(append(algorithms, mathBlocks...), tables...), pc.images...) {
		at := len(blocks)
		for j, t := range blocks {
			if t.Box.Y > b.Box.Y+b.Box.H*.25 {
				at = j
				break
			}
		}
		blocks = append(blocks, Block{})
		copy(blocks[at+1:], blocks[at:])
		blocks[at] = b
	}
	return blocks
}

func classifyLine(l *line, body float64) (string, int, string) {
	role := ""
	switch l.role {
	case "Formula":
		return "math", 0, "formula"
	case "Code":
		return "code", 0, ""
	case "H", "H1":
		return "heading", 1, ""
	case "H2", "H3", "H4", "H5", "H6":
		return "heading", int(l.role[1] - '0'), ""
	case "LI", "LBody":
		return "list", 0, ""
	case "Caption":
		role = "caption"
	case "Note":
		role = "footnote"
	case "Reference", "BibEntry":
		role = "reference"
	case "Index":
		role = "index"
	}
	if l.mono && utf8.RuneCountInString(l.text) > 0 {
		return "code", 0, role
	}
	if l.bold && l.size >= body*.8 && len(l.text) < 150 && sectionNumber.MatchString(l.text) {
		return "heading", 3, role
	}
	if len(l.text) < 200 && ((l.size >= body*1.18 && l.size-body >= 1) || (l.bold && len(l.text) < 80 && len(strings.Fields(l.text)) <= 10 && l.size >= body*.98 && !strings.HasSuffix(l.text, ".") && !strings.HasSuffix(l.text, ","))) {
		level := 2
		if l.size >= body*1.65 {
			level = 1
		} else if l.size < body*1.25 {
			level = 3
		}
		return "heading", level, role
	}
	if bulletLine.MatchString(l.text) {
		return "list", 0, role
	}
	if strings.HasPrefix(strings.ToLower(l.text), "figure ") || strings.HasPrefix(strings.ToLower(l.text), "table ") {
		if l.size < body*1.05 {
			role = "caption"
		}
	}
	if l.size < body*.82 && role == "" {
		role = "footnote"
	}
	return "paragraph", 0, role
}
func canDehyphenate(a, b string) bool {
	if !strings.HasSuffix(a, "-") || strings.HasSuffix(a, "--") || b == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(b)
	before, _ := utf8.DecodeLastRuneInString(strings.TrimSuffix(a, "-"))
	return unicode.IsLower(r) && unicode.IsLetter(before)
}
func endsSoftHyphen(l *line) bool {
	return l != nil && len(l.spans) > 0 && strings.HasSuffix(strings.TrimSpace(l.spans[len(l.spans)-1].text), "\u00ad")
}

func detectTables(lines []*line, rules []ruling, body float64) []Block {
	out := ruledTables(lines, rules, body)
	for i := 0; i < len(lines); {
		l := lines[i]
		columns := len(l.cells)
		if l.used || columns < 2 || columns > 20 || l.mono || l.math {
			i++
			continue
		}
		end := i + 1
		for end < len(lines) {
			next := lines[end]
			prev := lines[end-1]
			if next.used || next.math || len(next.cells) != columns || next.box.Y-prev.box.Y > body*3 || next.box.Y-prev.box.Y < 0 {
				break
			}
			aligned := true
			for c := 0; c < columns; c++ {
				if math.Abs(next.starts[c]-l.starts[c]) > body*2 {
					aligned = false
				}
			}
			if !aligned {
				break
			}
			end++
		}
		box := l.box
		rows := [][]string{}
		long := false
		for j := i; j < end; j++ {
			box = union(box, lines[j].box)
			rows = append(rows, lines[j].cells)
			for _, c := range lines[j].cells {
				if len(c) > 100 {
					long = true
				}
			}
		}
		ruled := false
		for _, r := range rules {
			if math.Abs(r.y1-r.y2) < 1 && r.y1 >= box.Y-body*2 && r.y1 <= box.Y+box.H+body && math.Abs(r.x2-r.x1) >= box.W*.65 {
				ruled = true
				break
			}
		}
		tagged := l.role == "TH" || l.role == "TD"
		if end-i >= 2 && !long && (ruled || tagged || (end-i >= 3 && (columns >= 3 || l.bold))) {
			for j := i; j < end; j++ {
				lines[j].used = true
			}
			out = append(out, Block{Kind: "table", Rows: rows, Box: box})
			i = end
		} else {
			i++
		}
	}
	return out
}

// splitMargins separates text printed outside the body column, such as the
// line letters (A, B, C ...) and side notes of law reports, from the body.
// Left in place, a margin item joins whichever body baseline it happens to
// share and lands in the middle of a sentence, or even a hyphenated word.
//
// Around each text row, the body is the run of x positions covered by the
// neighbouring rows; it ends at an (almost) empty vertical channel. The
// channel is found locally because side notes often stop part way down the
// page, below which the text uses the full width. Only narrow, light strips
// beyond the channel count as margins, so a second text column is never
// mistaken for one.
//
// This applies only to invisible OCR text over a scan. Digital pages put
// hanging paragraph and footnote numbers in exactly the same place, and
// there the strip is part of the text.
func splitMargins(spans []span, width float64) (body, margin []span) {
	if width <= 0 || width > 5000 || !ocrLayer(spans) {
		return spans, nil
	}
	type run struct {
		spans            []int
		x0, x1, cx       float64
		chars, bodyChars int
	}
	// Group words into rough baselines, then into runs without a visible gap.
	visible := make([]int, 0, len(spans))
	centers := make([]float64, 0, len(spans))
	for i, s := range spans {
		if strings.TrimSpace(s.text) != "" {
			visible = append(visible, i)
			centers = append(centers, s.box.X+s.box.W/2)
		}
	}
	if len(visible) == 0 {
		return spans, nil
	}
	sort.Float64s(centers)
	middle := centers[len(centers)/2]
	sort.SliceStable(visible, func(a, b int) bool { return spanBaseline(spans[visible[a]]) < spanBaseline(spans[visible[b]]) })
	var rows [][]int
	for k, i := range visible {
		if k > 0 {
			first := spans[rows[len(rows)-1][0]]
			if math.Abs(spanBaseline(spans[i])-spanBaseline(first)) < math.Max(.6, math.Min(spans[i].size, first.size)*.25) {
				rows[len(rows)-1] = append(rows[len(rows)-1], i)
				continue
			}
		}
		rows = append(rows, []int{i})
	}
	// Side notes are set in smaller type than the body text beside them.
	// The body size is taken around each row, since a page can change
	// type part way down (a headnote set as small as the side notes).
	const reach = 6
	rowSizes := make([]sizeTally, len(rows))
	for r, row := range rows {
		for _, i := range row {
			rowSizes[r].add(math.Round(spans[i].size*2)/2, utf8.RuneCountInString(spans[i].text))
		}
	}
	bodySize := make([]float64, len(rows))
	var sizes sizeTally
	for r := range rows {
		sizes = sizes[:0]
		for _, t := range rowSizes[max(0, r-reach):min(len(rows), r+reach+1)] {
			for _, e := range t {
				sizes.add(e.size, e.chars)
			}
		}
		bodySize[r] = sizes.dominant(0, 0)
	}
	// Runs also break where small type meets body type: OCR boxes of a side
	// note can reach into the body column.
	small := func(r, i int) bool { return spans[i].size < bodySize[r]*.9 }
	runs := make([][]run, len(rows))
	for r, row := range rows {
		sort.SliceStable(row, func(a, b int) bool { return spans[row[a]].box.X < spans[row[b]].box.X })
		for k, i := range row {
			s := spans[i]
			chars := utf8.RuneCountInString(strings.TrimSpace(s.text))
			bodyChars := chars
			if small(r, i) {
				bodyChars = 0
			}
			if k > 0 {
				last := &runs[r][len(runs[r])-1]
				prev := spans[row[k-1]]
				if s.box.X-prev.box.X-prev.box.W <= math.Max(1, math.Min(prev.size, s.size)*.25) && small(r, i) == small(r, row[k-1]) {
					last.spans = append(last.spans, i)
					last.x1 = math.Max(last.x1, s.box.X+s.box.W)
					last.chars += chars
					last.bodyChars += bodyChars
					continue
				}
			}
			runs[r] = append(runs[r], run{spans: []int{i}, x0: s.box.X, x1: s.box.X + s.box.W, chars: chars, bodyChars: bodyChars})
		}
		for k := range runs[r] {
			runs[r][k].cx = (runs[r][k].x0 + runs[r][k].x1) / 2
		}
	}
	// Long lines of prose show where the printed text block starts and
	// ends. A margin lies outside it, which a table column never does.
	// Ordinary word spaces do not interrupt a line here.
	var starts, ends []float64
	for _, rs := range runs {
		for k := 0; k < len(rs); {
			end := k + 1
			for end < len(rs) && rs[end].x0-rs[end-1].x1 < spans[rs[end].spans[0]].size {
				end++
			}
			if rs[end-1].x1-rs[k].x0 > width*.4 {
				starts = append(starts, rs[k].x0)
				ends = append(ends, rs[end-1].x1)
			}
			k = end
		}
	}
	if len(starts) == 0 {
		return spans, nil
	}
	// Indented quotations and lists can make up half the long lines, so the
	// block edges are taken at the outer quartiles rather than the medians.
	sort.Float64s(starts)
	sort.Float64s(ends)
	blockLeft, blockRight := starts[len(starts)/4], ends[len(ends)*3/4]
	// Coverage in 2pt bins, counted once per row and accumulated over rows
	// so the coverage of any window of rows is a subtraction. It is kept
	// for all text and for text in body type.
	const binWidth = 2.0
	n := int(math.Ceil(width / binWidth))
	bin := func(x float64) int { return min(n-1, max(0, int(x/binWidth))) }
	// prefix[t][r*n : r*n+n] holds the counts over the rows before r.
	// stamp keeps a row that covers a bin twice from counting it twice.
	var prefix [2][]int
	stamp := make([]int, n)
	for t := range prefix {
		prefix[t] = make([]int, (len(rows)+1)*n)
		clear(stamp)
		for r := range rows {
			total := prefix[t][(r+1)*n : (r+2)*n]
			copy(total, prefix[t][r*n:(r+1)*n])
			for _, u := range runs[r] {
				for _, i := range u.spans {
					if t == 1 && small(r, i) {
						continue
					}
					for x := bin(spans[i].box.X); x <= bin(spans[i].box.X+spans[i].box.W); x++ {
						if stamp[x] != r+1 {
							stamp[x] = r + 1
							total[x]++
						}
					}
				}
			}
		}
	}
	marginal := make([]bool, len(spans))
	head := true
	found := false
	for r := range rows {
		a, b := max(0, r-reach), min(len(rows), r+reach+1)
		coverage := func(x int) int { return prefix[0][b*n+x] - prefix[0][a*n+x] }
		bodyCoverage := func(x int) int { return prefix[1][b*n+x] - prefix[1][a*n+x] }
		// Grow the body outward from the page's median word until coverage
		// nearly vanishes. A stray speck in the channel is tolerated. Past
		// the text block, side notes may run right up against the line
		// ends, so there only text in body type continues the body.
		left := bin(middle)
		empty := (b - a) / 8
		body := func(x int) bool {
			if x >= bin(blockLeft) && x <= bin(blockRight) {
				return coverage(x) > empty
			}
			return bodyCoverage(x) > empty
		}
		right := left
		if coverage(left) > empty {
			for left > 0 && body(left-1) {
				left--
			}
			for right < n-1 && body(right+1) {
				right++
			}
		}
		lo, hi := float64(left)*binWidth, float64(right+1)*binWidth
		// The gutters of a table (or a gap at the median word) stop the
		// growth early. The printed text block still bounds the body there.
		// Then a table's own rows may have set those bounds, so beyond them
		// only line letters are margin: short marks in a strip touching few
		// rows. A table column there has longer cells or fills most rows.
		tabular := hi-lo < width*.45
		if tabular {
			lo, hi = blockLeft, blockRight
		}
		// A run is marginal when it lies beyond both the channel and the
		// text block: a heading that starts left of the body stays whole.
		// A run in small type that starts well out in the margin may reach
		// into the body: OCR boxes of side notes often do.
		side := func(u run) int {
			switch {
			case u.cx < lo && (u.x1 < math.Min(lo, blockLeft)+binWidth*2 || u.bodyChars == 0 && u.cx < blockLeft && u.x0 < lo-width*.1):
				return -1
			case u.cx > hi && (u.x0 > math.Max(hi, blockRight)-binWidth*2 || u.bodyChars == 0 && u.cx > blockRight && u.x1 > hi+width*.1):
				return 1
			}
			return 0
		}
		// A margin is a narrow strip carrying far less text than the body.
		// A strip in smaller type than the body is a margin however much
		// it carries or however wide it is; only a strip in body type might
		// be a second column.
		chars, bodyChars, touched := [3]int{}, [3]int{}, [3]int{}
		edge := [3]float64{lo, 0, hi}
		for _, rs := range runs[a:b] {
			var in [3]bool
			for _, u := range rs {
				k := side(u)
				chars[k+1] += u.chars
				bodyChars[k+1] += u.bodyChars
				in[k+1] = true
				edge[0] = math.Min(edge[0], u.x0)
				edge[2] = math.Max(edge[2], u.x1)
			}
			for k, ok := range in {
				if ok {
					touched[k]++
				}
			}
		}
		keep := [3]bool{
			chars[0] == 0 || lo-edge[0] > width*.22 && bodyChars[0]*4 > chars[0] || bodyChars[0]*3 > chars[1] || tabular && touched[0]*2 > b-a,
			true,
			chars[2] == 0 || edge[2]-hi > width*.22 && bodyChars[2]*4 > chars[2] || bodyChars[2]*3 > chars[1] || tabular && touched[2]*2 > b-a,
		}
		hasBody := false
		for _, u := range runs[r] {
			k := side(u)
			hasBody = hasBody || k == 0
			if !keep[k+1] && (!tabular || u.chars <= 2) {
				for _, i := range u.spans {
					marginal[i] = true
					found = true
				}
			}
		}
		// The running head spans the page and carries the page number at
		// the outer edge; that number is not margin text.
		if head && hasBody {
			head = false
			for _, i := range rows[r] {
				marginal[i] = false
			}
		}
	}
	if !found {
		return spans, nil
	}
	body = make([]span, 0, len(spans))
	for i, s := range spans {
		if marginal[i] {
			margin = append(margin, s)
		} else {
			body = append(body, s)
		}
	}
	return body, margin
}

// ocrLayer reports whether most of the text is invisible (render mode 3 or
// 7), the way OCR software places recognized words over a page image.
func ocrLayer(spans []span) bool {
	hidden, total := 0, 0
	for _, s := range spans {
		n := utf8.RuneCountInString(s.text)
		total += n
		if s.graphics != nil && s.graphics.mode%4 == 3 {
			hidden += n
		}
	}
	return total > 0 && hidden*2 > total
}

func columnOrder(lines []*line, width float64) []*line {
	// A repeated wide gap inside many baselines is evidence of a column gutter.
	// Full-width titles split the page into bands before left-to-right ordering.
	var candidates []float64
	for _, l := range lines {
		for j := 1; j < len(l.spans); j++ {
			a, b := l.spans[j-1], l.spans[j]
			gap := b.box.X - a.box.X - a.box.W
			mid := (b.box.X + a.box.X + a.box.W) / 2
			if gap > width*.035 && mid > width*.3 && mid < width*.7 {
				candidates = append(candidates, mid)
			}
		}
	}
	// Sidebars can have a slightly offset baseline and occupy only a short
	// band on the page. They still need column order within that band.
	for i, l := range lines {
		if l.mono || l.box.W < width*.15 {
			continue
		}
		for j := i + 1; j < len(lines) && lines[j].baseline-l.baseline < l.size*.9; j++ {
			r := lines[j]
			if r.mono || r.box.W < width*.15 {
				continue
			}
			a, b := l, r
			if a.box.X > b.box.X {
				a, b = b, a
			}
			gap := b.box.X - a.box.X - a.box.W
			mid := (b.box.X + a.box.X + a.box.W) / 2
			if gap > width*.015 && mid > width*.3 && mid < width*.7 {
				candidates = append(candidates, mid)
			}
		}
	}
	if len(candidates) < 3 {
		return lines
	}
	sort.Float64s(candidates)
	cut := candidates[len(candidates)/2]
	part := func(spans []span) *line {
		n := &line{spans: spans, box: spans[0].box, baseline: spanBaseline(spans[0])}
		for _, s := range spans[1:] {
			n.box = union(n.box, s.box)
		}
		finishLine(n)
		return n
	}
	type row struct {
		whole       *line
		left, right []span
	}
	var out []*line
	var band []row
	readColumns := func(rows []row) {
		for _, r := range rows {
			if len(r.left) > 0 {
				out = append(out, part(r.left))
			}
		}
		for _, r := range rows {
			if len(r.right) > 0 {
				out = append(out, part(r.right))
			}
		}
	}
	flush := func() {
		// Cells of a table share baselines and are set with more space
		// between rows than prose leading. Such a band reads row by row;
		// anything else reads as left column, then right column.
		paired := 0
		var gaps, sizes []float64
		for k, r := range band {
			if len(r.left) > 0 && len(r.right) > 0 {
				paired++
			}
			if k > 0 {
				gaps = append(gaps, r.whole.baseline-band[k-1].whole.baseline)
			}
			sizes = append(sizes, r.whole.size)
		}
		if len(band) >= 2 && paired*3 >= len(band)*2 && median(gaps) >= median(sizes)*1.6 {
			for _, r := range band {
				out = append(out, r.whole)
			}
			band = nil
			return
		}
		// A blank space that both columns share, wider than their line
		// spacing, separates the rows of a table whose cells wrap. Each
		// such row reads left cell, then right cell. Prose columns leave
		// no shared space and read as one left column, then one right.
		// A column of a few marks (margin line letters) is no table.
		var chars [2]int
		for _, r := range band {
			for _, s := range r.left {
				chars[0] += len(s.text)
			}
			for _, s := range r.right {
				chars[1] += len(s.text)
			}
		}
		if min(chars[0], chars[1])*5 < max(chars[0], chars[1]) {
			readColumns(band)
			band = nil
			return
		}
		start := 0
		lastLeft, lastRight := math.Inf(-1), math.Inf(-1)
		for k, r := range band {
			if k > 0 && r.whole.baseline-band[k-1].whole.baseline > r.whole.size*.5 {
				nextLeft, nextRight := math.Inf(1), math.Inf(1)
				for _, n := range band[k:] {
					if len(n.left) > 0 {
						nextLeft = math.Min(nextLeft, n.whole.baseline)
					}
					if len(n.right) > 0 {
						nextRight = math.Min(nextRight, n.whole.baseline)
					}
				}
				// Both columns must have text above and below the space.
				space := r.whole.size * 1.6
				if nextLeft-lastLeft > space && nextRight-lastRight > space && !math.IsInf(nextLeft-lastLeft+nextRight-lastRight, 0) {
					readColumns(band[start:k])
					start = k
				}
			}
			if len(r.left) > 0 {
				lastLeft = r.whole.baseline
			}
			if len(r.right) > 0 {
				lastRight = r.whole.baseline
			}
		}
		readColumns(band[start:])
		band = nil
	}
	for _, l := range lines {
		r := row{whole: l}
		cross := false
		leftEnd := math.Inf(-1)
		rightStart := math.Inf(1)
		for _, s := range l.spans {
			if s.box.X < cut && s.box.X+s.box.W > cut {
				cross = true
			}
			if s.box.X < cut {
				r.left = append(r.left, s)
				leftEnd = math.Max(leftEnd, s.box.X+s.box.W)
			} else {
				r.right = append(r.right, s)
				rightStart = math.Min(rightStart, s.box.X)
			}
		}
		// A word space that happens to fall on the cut is not a gutter.
		if rightStart-leftEnd < width*.015 {
			cross = true
		}
		if cross {
			flush()
			out = append(out, l)
			continue
		}
		band = append(band, r)
	}
	flush()
	return out
}

func codeLanguage(text string) string {
	t := strings.TrimSpace(text)
	switch {
	case strings.Contains(t, "package ") && (strings.Contains(t, "func ") || strings.Contains(t, "import ")):
		return "go"
	case strings.Contains(t, "def ") && strings.Contains(t, ":"):
		return "python"
	case strings.Contains(t, "#include") || strings.Contains(t, "std::"):
		return "cpp"
	case strings.Contains(t, "fn ") && (strings.Contains(t, "let ") || strings.Contains(t, "->")):
		return "rust"
	case strings.Contains(t, "interface ") || strings.Contains(t, ": string") || strings.Contains(t, ": number"):
		return "typescript"
	case strings.Contains(t, "const ") || strings.Contains(t, "function ") || strings.Contains(t, "console.log("):
		return "javascript"
	case strings.Contains(strings.ToUpper(t), "SELECT ") && strings.Contains(strings.ToUpper(t), " FROM "):
		return "sql"
	case strings.HasPrefix(t, "#!/bin/") || strings.HasPrefix(t, "$ "):
		return "bash"
	case strings.HasPrefix(t, "{\n") && strings.Contains(t, `":`):
		return "json"
	case strings.Contains(t, "<html") || strings.Contains(t, "<!DOCTYPE"):
		return "html"
	}
	return ""
}
