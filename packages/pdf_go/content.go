package pdfextractor

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type matrix [6]float64

var identity = matrix{1, 0, 0, 1, 0, 0}

func (a matrix) valid() bool {
	for _, n := range a {
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Abs(n) > 1e12 {
			return false
		}
	}
	return true
}

func (a matrix) mul(b matrix) matrix {
	return matrix{a[0]*b[0] + a[2]*b[1], a[1]*b[0] + a[3]*b[1], a[0]*b[2] + a[2]*b[3], a[1]*b[2] + a[3]*b[3], a[0]*b[4] + a[2]*b[5] + a[4], a[1]*b[4] + a[3]*b[5] + a[5]}
}
func (a matrix) point(x, y float64) (float64, float64) {
	return a[0]*x + a[2]*y + a[4], a[1]*x + a[3]*y + a[5]
}
func translation(x, y float64) matrix { return matrix{1, 0, 0, 1, x, y} }
func (a matrix) rect(x, y, w, h float64) Rect {
	// The built-in min and max treat NaN and signed zeros as math.Min and
	// math.Max do, and are much faster.
	ax, ay := a.point(x, y)
	bx, by := a.point(x+w, y)
	cx, cy := a.point(x, y+h)
	dx, dy := a.point(x+w, y+h)
	x1, y1 := min(ax, bx, cx, dx), min(ay, by, cy, dy)
	return Rect{x1, y1, max(ax, bx, cx, dx) - x1, max(ay, by, cy, dy) - y1}
}
func union(a, b Rect) Rect {
	x := math.Min(a.X, b.X)
	y := math.Min(a.Y, b.Y)
	return Rect{x, y, math.Max(a.X+a.W, b.X+b.W) - x, math.Max(a.Y+a.H, b.Y+b.H) - y}
}
func intersects(a, b Rect) bool {
	return a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H
}

type span struct {
	text               string
	box                Rect
	size               float64
	bold, italic, mono bool
	link, role         string
	baseline           float64
	script             string
	font               *font
	// A pointer keeps span small: layout copies spans by value several times,
	// while only math rendering and the OCR-layer checks read the state.
	graphics *graphics
}
type ruling struct{ x1, y1, x2, y2 float64 }
type vectorPath struct {
	svg string
	box Rect
}
type pageContent struct {
	page    Page
	spans   []span
	images  []Block
	rules   []ruling
	id      ref
	tags    map[int]string
	alt     map[int]string
	paths   []vectorPath
	pathBox Rect
	hasPath bool
	// scanned is set when an image XObject covers most of the page, even one
	// whose encoding cannot be decoded. It gates the OCR text-layer cleanup.
	scanned bool
	// scan is that image and the page area it fills, kept for ReadPixels.
	scan    *stream
	scanBox Rect
	// scanUpright is set when the image is drawn unrotated and unflipped,
	// the only placement ReadPixels maps word boxes into.
	scanUpright bool
}

// graphics is the part of the graphics state a span keeps: what redrawing
// its glyphs needs (see math.go), and the render mode, 3 for invisible OCR text.
type graphics struct {
	ctm, tm                                 matrix
	size, charSpace, wordSpace, scale, rise float64
	mode                                    int
	fill                                    string
	encoded                                 string // the shown character codes
}

// gstate is the interpreter's complete graphics and text state.
type gstate struct {
	graphics
	tl                 matrix
	font               *font
	leading, lineWidth float64
	stroke             string
}
type marked struct {
	role, actual, alt string
	artifact          bool
	start             int
	mcid              int
}
type interpreter struct {
	p                      *pdf
	page                   *pageContent
	g                      gstate
	stack                  []gstate
	marks                  []marked
	path                   strings.Builder
	pathBox                Rect
	hasPath                bool
	currentX, currentY     float64
	pathStartX, pathStartY float64
	resources              dict
	depth                  int
	active                 map[*stream]bool
}

// operand is a content-stream operand. Numbers, most operands by far, stay
// unboxed; any other value is what lexer.value returns.
type operand struct {
	value any
	num   float64
	isNum bool
}

func (o operand) number() float64 {
	if o.isNum {
		return o.num
	}
	return number(o.value)
}

// operandNums returns n numeric operands, like nums for an array.
func operandNums(a []operand, n int) ([6]float64, bool) {
	var v [6]float64
	if len(a) != n {
		return v, false
	}
	for i, x := range a {
		if !x.isNum || math.Abs(x.num) > 1e8 {
			return v, false
		}
		v[i] = x.num
	}
	return v, true
}

// operator reads one of the common operators without allocating. Others
// are left to value, which allocates their name.
func (l *lexer) operator() (string, bool) {
	end := l.pos
	for end < len(l.b) && !delimiter(l.b[end]) {
		end++
	}
	op := commonOperator(l.b[l.pos:end])
	if op == "" {
		return "", false
	}
	l.nodes++
	if l.nodes > 2000000 {
		l.err = ErrLimit
	}
	l.pos = end
	return op, true
}

// commonOperator returns b as a constant string if it is a frequent operator.
// A switch is several times faster than a map here.
func commonOperator(b []byte) string {
	switch string(b) {
	case "Tj":
		return "Tj"
	case "TJ":
		return "TJ"
	case "Tc":
		return "Tc"
	case "Tw":
		return "Tw"
	case "Tm":
		return "Tm"
	case "Td":
		return "Td"
	case "TD":
		return "TD"
	case "T*":
		return "T*"
	case "Tf":
		return "Tf"
	case "Tr":
		return "Tr"
	case "Tz":
		return "Tz"
	case "TL":
		return "TL"
	case "Ts":
		return "Ts"
	case "BT":
		return "BT"
	case "ET":
		return "ET"
	case "BDC":
		return "BDC"
	case "BMC":
		return "BMC"
	case "EMC":
		return "EMC"
	case "q":
		return "q"
	case "Q":
		return "Q"
	case "cm":
		return "cm"
	case "Do":
		return "Do"
	case "g":
		return "g"
	case "rg":
		return "rg"
	case "re":
		return "re"
	case "m":
		return "m"
	case "l":
		return "l"
	case "f":
		return "f"
	case "n":
		return "n"
	case "w":
		return "w"
	case "gs":
		return "gs"
	}
	return ""
}

func (i *interpreter) run(data []byte) error {
	if !i.g.ctm.valid() {
		return ErrLimit
	}
	l := lexer{b: data}
	args := make([]operand, 0, 12)
	for l.pos < len(data) && l.err == nil {
		l.skip()
		if l.pos == len(data) {
			break
		}
		// Numbers and operators take the fast paths; anything else, and any
		// token they do not fully understand, is read by lexer.value.
		var arg operand
		if n, ok := l.number(); ok {
			arg = operand{num: n, isNum: true}
		} else if op, ok := l.operator(); ok {
			i.p.operations++
			if i.p.operations > i.p.opts.Limits.Operations {
				return ErrLimit
			}
			if i.p.operations%1024 == 0 {
				if e := i.p.check(); e != nil {
					return e
				}
			}
			if e := i.op(op, args, &l); e != nil {
				return e
			}
			args = args[:0]
			continue
		} else {
			v := l.value(0)
			if op, ok := v.(keyword); ok {
				i.p.operations++
				if i.p.operations > i.p.opts.Limits.Operations {
					return ErrLimit
				}
				if i.p.operations%1024 == 0 {
					if e := i.p.check(); e != nil {
						return e
					}
				}
				if e := i.op(string(op), args, &l); e != nil {
					return e
				}
				args = args[:0]
				continue
			}
			if n, ok := v.(float64); ok {
				arg = operand{num: n, isNum: true}
			} else {
				arg = operand{value: v}
			}
		}
		args = append(args, arg)
		if len(args) > 10000 {
			return ErrLimit
		}
	}
	return l.err
}
func (i *interpreter) op(op string, a []operand, l *lexer) error {
	g := &i.g
	switch op {
	case "q":
		if len(i.stack) > 64 {
			return ErrLimit
		}
		i.stack = append(i.stack, *g)
	case "Q":
		if len(i.stack) > 0 {
			*g = i.stack[len(i.stack)-1]
			i.stack = i.stack[:len(i.stack)-1]
		}
	case "cm":
		if n, ok := operandNums(a, 6); ok {
			g.ctm = g.ctm.mul(matrix(n))
			if !g.ctm.valid() {
				return ErrLimit
			}
		}
	case "BT":
		g.tm = identity
		g.tl = identity
	case "ET":
	case "Tf":
		if len(a) == 2 {
			g.font = i.p.font(i.p.dict(i.resources["Font"])[named(a[0].value)], i.page.page.Number)
			g.size = a[1].number()
		}
	case "Tm":
		if n, ok := operandNums(a, 6); ok {
			g.tm = matrix(n)
			g.tl = g.tm
		}
	case "Td", "TD":
		if n, ok := operandNums(a, 2); ok {
			if op == "TD" {
				g.leading = -n[1]
			}
			g.tl = g.tl.mul(translation(n[0], n[1]))
			g.tm = g.tl
		}
	case "T*":
		g.tl = g.tl.mul(translation(0, -g.leading))
		g.tm = g.tl
	case "Tc", "Tw", "Tz", "TL", "Ts", "Tr":
		if len(a) == 1 {
			n := a[0].number()
			switch op {
			case "Tc":
				g.charSpace = n
			case "Tw":
				g.wordSpace = n
			case "Tz":
				g.scale = n / 100
			case "TL":
				g.leading = n
			case "Ts":
				g.rise = n
			case "Tr":
				g.mode = int(n)
			}
		}
	case "Tj":
		if len(a) == 1 {
			if s, ok := a[0].value.(literal); ok {
				return i.show(string(s))
			}
		}
	case "'", "\"":
		if op == "\"" && len(a) == 3 {
			g.wordSpace = a[0].number()
			g.charSpace = a[1].number()
		}
		g.tl = g.tl.mul(translation(0, -g.leading))
		g.tm = g.tl
		if len(a) > 0 {
			if s, ok := a[len(a)-1].value.(literal); ok {
				return i.show(string(s))
			}
		}
	case "TJ":
		if len(a) == 1 {
			for _, v := range asArray(a[0].value) {
				if s, ok := v.(literal); ok {
					if e := i.show(string(s)); e != nil {
						return e
					}
				} else {
					g.tm = g.tm.mul(translation(-number(v)*g.size*g.scale/1000, 0))
				}
			}
		}
	case "Do":
		if len(a) == 1 {
			return i.xobject(named(a[0].value))
		}
	case "BMC", "BDC":
		if len(i.marks) > 64 {
			return ErrLimit
		}
		m := marked{start: len(i.page.spans), mcid: -1}
		if len(a) > 0 {
			m.role = named(a[0].value)
			m.artifact = m.role == "Artifact"
		}
		if len(i.marks) > 0 {
			m.artifact = m.artifact || i.marks[len(i.marks)-1].artifact
		}
		if op == "BDC" && len(a) == 2 {
			v := a[1].value
			if n, ok := v.(name); ok {
				v = i.p.dict(i.resources["Properties"])[string(n)]
			}
			d := i.p.dict(v)
			if c, ok := d["MCID"]; ok {
				m.mcid = integer(c)
				if role := i.page.tags[m.mcid]; role != "" {
					m.role = role
				}
				m.alt = i.page.alt[m.mcid]
			}
			m.actual = textString(d["ActualText"])
		}
		i.marks = append(i.marks, m)
	case "EMC":
		if len(i.marks) > 0 {
			m := i.marks[len(i.marks)-1]
			i.marks = i.marks[:len(i.marks)-1]
			if m.actual != "" && m.start < len(i.page.spans) {
				s := i.page.spans[m.start]
				for _, v := range i.page.spans[m.start+1:] {
					s.box = union(s.box, v.box)
				}
				s.text = m.actual
				i.page.spans = append(i.page.spans[:m.start], s)
			}
		}
	case "BI":
		return i.inlineImage(l)
	case "gs":
		if len(a) == 1 {
			d := i.p.dict(i.p.dict(i.resources["ExtGState"])[named(a[0].value)])
			if a := i.p.array(d["Font"]); len(a) == 2 {
				g.font = i.p.font(a[0], i.page.page.Number)
				g.size = number(a[1])
			}
			if d["SMask"] != nil && named(d["SMask"]) != "None" {
				i.p.warn("transparency", i.page.page.Number, "Graphics soft masks need visual review.")
			}
		}
	case "w":
		if len(a) == 1 {
			g.lineWidth = a[0].number()
		}
	case "g", "G":
		if len(a) == 1 {
			c := rgb(a[0].number(), a[0].number(), a[0].number())
			if op == "g" {
				g.fill = c
			} else {
				g.stroke = c
			}
		}
	case "rg", "RG":
		if n, ok := operandNums(a, 3); ok {
			c := rgb(n[0], n[1], n[2])
			if op == "rg" {
				g.fill = c
			} else {
				g.stroke = c
			}
		}
	case "k", "K":
		if n, ok := operandNums(a, 4); ok {
			c := rgb((1-n[0])*(1-n[3]), (1-n[1])*(1-n[3]), (1-n[2])*(1-n[3]))
			if op == "k" {
				g.fill = c
			} else {
				g.stroke = c
			}
		}
	case "m", "l":
		if n, ok := operandNums(a, 2); ok {
			x, y := g.ctm.point(n[0], n[1])
			if op == "l" {
				i.page.rules = append(i.page.rules, ruling{i.currentX, i.currentY, x, y})
			} else {
				i.pathStartX, i.pathStartY = x, y
			}
			i.pointPath(x, y)
			i.path.WriteString(strings.ToUpper(op) + fnum(x) + " " + fnum(y) + " ")
			i.currentX, i.currentY = x, y
		}
	case "c":
		if n, ok := operandNums(a, 6); ok {
			i.path.WriteString("C")
			for j := 0; j < 6; j += 2 {
				x, y := g.ctm.point(n[j], n[j+1])
				i.pointPath(x, y)
				i.path.WriteString(fnum(x) + " " + fnum(y) + " ")
				i.currentX, i.currentY = x, y
			}
		}
	case "v", "y":
		if n, ok := operandNums(a, 4); ok {
			x1, y1 := g.ctm.point(n[0], n[1])
			x2, y2 := g.ctm.point(n[2], n[3])
			c1x, c1y, c2x, c2y := i.currentX, i.currentY, x1, y1
			if op == "y" {
				c1x, c1y, c2x, c2y = x1, y1, x2, y2
			}
			i.path.WriteString("C" + fnum(c1x) + " " + fnum(c1y) + " " + fnum(c2x) + " " + fnum(c2y) + " " + fnum(x2) + " " + fnum(y2) + " ")
			i.pointPath(x1, y1)
			i.pointPath(x2, y2)
			i.currentX, i.currentY = x2, y2
		}
	case "re":
		if n, ok := operandNums(a, 4); ok {
			pts := [][2]float64{{n[0], n[1]}, {n[0] + n[2], n[1]}, {n[0] + n[2], n[1] + n[3]}, {n[0], n[1] + n[3]}}
			var prev [2]float64
			for j, pt := range pts {
				x, y := g.ctm.point(pt[0], pt[1])
				i.pointPath(x, y)
				letter := "L"
				if j == 0 {
					letter = "M"
				} else {
					i.page.rules = append(i.page.rules, ruling{prev[0], prev[1], x, y})
				}
				i.path.WriteString(letter + fnum(x) + " " + fnum(y) + " ")
				prev = [2]float64{x, y}
			}
			x, y := g.ctm.point(n[0], n[1])
			i.page.rules = append(i.page.rules, ruling{prev[0], prev[1], x, y})
			i.path.WriteString("Z ")
		}
	case "h":
		i.path.WriteString("Z ")
		i.currentX, i.currentY = i.pathStartX, i.pathStartY
	case "S", "s", "f", "F", "f*", "B", "B*", "b", "b*":
		i.paint(op)
	case "n":
		i.path.Reset()
		i.hasPath = false
	case "W", "W*": // clipping is not applied to exported vector paths
		r := i.pathBox
		wholePage := i.hasPath && math.Abs(r.X) < 1 && math.Abs(r.Y) < 1 && math.Abs(r.W-i.page.page.Width) < 2 && math.Abs(r.H-i.page.page.Height) < 2
		if !wholePage {
			i.p.warn("clipping", i.page.page.Number, "A clipping path is present; exported graphics may extend outside it.")
		}
	case "sh":
		i.p.warn("shading", i.page.page.Number, "Gradient shading is not reconstructed.")
	case "CS", "cs", "SC", "SCN", "sc", "scn":
		i.p.warn("color-space", i.page.page.Number, "Custom graphics colors are approximated.")
	case "d", "J", "j", "M", "ri", "i", "BX", "EX", "MP", "DP": // styling/compatibility operators do not alter text
	default:
		i.p.warn("operator", i.page.page.Number, "Unrecognized content operator: "+op)
	}
	return nil
}
func (i *interpreter) show(s string) error {
	g := &i.g
	encoded := s
	if g.font == nil {
		g.font = i.p.font(nil, i.page.page.Number)
		i.p.warn("missing-font", i.page.page.Number, "Text without a font uses fallback positioning.")
	}
	if g.size == 0 {
		return nil
	}
	text := i.p.text[:0]
	width := 0.0
	for len(s) > 0 {
		u, code, n := g.font.glyph(s)
		width += (g.font.width(code, u)*g.size/1000 + g.charSpace) * g.scale
		if n == 1 && s[0] == ' ' {
			width += g.wordSpace * g.scale
		}
		text = append(text, u...)
		s = s[n:]
	}
	i.p.text = text
	transform := g.ctm.mul(g.tm)
	tm := g.tm // the span keeps the state before this advance
	box := transform.rect(0, g.rise-g.size*0.22, width, g.size)
	g.tm = g.tm.mul(translation(width, 0))
	if len(text) == 0 {
		return nil
	}
	role := ""
	artifact := false
	if len(i.marks) > 0 {
		m := i.marks[len(i.marks)-1]
		role, artifact = m.role, m.artifact
	}
	if artifact && !i.p.opts.KeepArtifacts {
		return nil
	}
	if bytes.ContainsRune(text, '�') {
		i.p.warn("unmapped-glyph", i.page.page.Number, "Some glyphs could not be mapped to Unicode.")
	}
	if !finiteRect(box) {
		return ErrLimit
	}
	i.p.spanCount++
	if i.p.spanCount > i.p.opts.Limits.Spans {
		return ErrLimit
	}
	size := math.Abs(g.size) * math.Hypot(transform[2], transform[3])
	if size == 0 {
		return nil
	} // A singular transform has no visible text height.
	_, baseline := transform.point(0, g.rise)
	// A rotated side-margin stamp is publishing furniture, not a giant heading.
	if !i.p.opts.KeepArtifacts && math.Abs(transform[1]) > math.Abs(transform[0])*2 && (box.X+box.W < i.page.page.Width*.08 || box.X > i.page.page.Width*.92) {
		return nil
	}
	// Only emitted spans keep a state. The states are allocated in blocks:
	// one allocation per span was a large share of extraction time.
	if len(i.p.states) == cap(i.p.states) {
		i.p.states = make([]graphics, 0, 64)
	}
	i.p.states = append(i.p.states, g.graphics)
	state := &i.p.states[len(i.p.states)-1]
	state.tm = tm
	state.encoded = encoded
	i.page.spans = append(i.page.spans, span{text: string(text), box: box, size: size, bold: g.font.bold, italic: g.font.italic, mono: g.font.mono, role: role, baseline: baseline, font: g.font, graphics: state})
	return nil
}
func finiteRect(r Rect) bool {
	for _, n := range []float64{r.X, r.Y, r.W, r.H} {
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Abs(n) > 1e9 {
			return false
		}
	}
	return true
}
func (i *interpreter) xobject(key string) error {
	s, ok := i.p.resolve(i.p.dict(i.resources["XObject"])[key]).(*stream)
	if !ok {
		return nil
	}
	if named(s.dict["Subtype"]) == "Image" {
		if r := i.g.ctm.rect(0, 0, 1, 1); r.W*r.H > i.page.page.Width*i.page.page.Height/2 {
			i.page.scanned = true
			m := i.g.ctm
			i.page.scan, i.page.scanBox, i.page.scanUpright = s, r, m[1] == 0 && m[2] == 0 && m[0] > 0 && m[3] < 0
		}
		id, e := i.p.image(s, i.page.page.Number)
		if e != nil {
			if errors.Is(e, ErrLimit) {
				return e
			}
			i.p.warn("image", i.page.page.Number, e.Error())
			return nil
		}
		alt := "Image"
		if len(i.marks) > 0 && i.marks[len(i.marks)-1].alt != "" {
			alt = i.marks[len(i.marks)-1].alt
		}
		box := i.g.ctm.rect(0, 0, 1, 1)
		if !finiteRect(box) {
			return ErrLimit
		}
		i.page.images = append(i.page.images, Block{Kind: "image", Asset: id, Alt: alt, Box: box})
		return nil
	}
	if named(s.dict["Subtype"]) != "Form" {
		i.p.warn("xobject", i.page.page.Number, "Unsupported XObject subtype")
		return nil
	}
	if i.depth >= 32 || i.active[s] {
		return fmt.Errorf("%w: recursive form XObject", ErrInvalid)
	}
	b, e := i.p.decode(s)
	if e != nil {
		return e
	}
	child := *i
	child.depth++
	child.stack = nil
	child.marks = append([]marked(nil), i.marks...)
	child.path = strings.Builder{}
	child.hasPath = false
	if a := i.p.array(s.dict["Matrix"]); len(a) == 6 {
		var m matrix
		for j := range m {
			m[j] = number(a[j])
		}
		child.g.ctm = child.g.ctm.mul(m)
	}
	if d := i.p.dict(s.dict["Resources"]); d != nil {
		child.resources = d
	}
	i.active[s] = true
	defer delete(i.active, s)
	return child.run(b)
}

func (i *interpreter) pointPath(x, y float64) {
	r := Rect{x, y, 0, 0}
	if !i.hasPath {
		i.pathBox = r
		i.hasPath = true
	} else {
		i.pathBox = union(i.pathBox, r)
	}
}
func (i *interpreter) paint(op string) {
	if len(i.marks) > 0 && i.marks[len(i.marks)-1].artifact && !i.p.opts.KeepArtifacts {
		i.path.Reset()
		i.hasPath = false
		return
	}
	if i.hasPath {
		fill, stroke := "none", "none"
		if op != "S" && op != "s" {
			fill = i.g.fill
		}
		if strings.ContainsAny(op, "SsBb") {
			stroke = i.g.stroke
		}
		close := ""
		if op == "s" || strings.HasPrefix(op, "b") {
			close = " Z"
		}
		rule := "nonzero"
		if strings.Contains(op, "*") {
			rule = "evenodd"
		}
		// Page backgrounds and thin separators do not belong in a reflowable book.
		background := fill == "#ffffff" && i.pathBox.W >= i.page.page.Width*.95 && i.pathBox.H >= i.page.page.Height*.95
		if !background && (i.pathBox.W > .05 || i.pathBox.H > .05) {
			i.page.paths = append(i.page.paths, vectorPath{`<path d="` + i.path.String() + close + `" fill="` + fill + `" stroke="` + stroke + `" stroke-width="` + fnum(math.Abs(i.g.lineWidth)) + `" fill-rule="` + rule + `"/>`, i.pathBox})
		}
		if !i.page.hasPath {
			i.page.pathBox = i.pathBox
			i.page.hasPath = true
		} else {
			i.page.pathBox = union(i.page.pathBox, i.pathBox)
		}
	}
	i.path.Reset()
	i.hasPath = false
}
func fnum(n float64) string { return strconv.FormatFloat(n, 'f', 3, 64) }
func rgb(r, g, b float64) string {
	c := func(v float64) int { return int(math.Max(0, math.Min(1, v))*255 + 0.5) }
	return fmt.Sprintf("#%02x%02x%02x", c(r), c(g), c(b))
}

func (p *pdf) pageLinks(pc *pageContent, d dict, base matrix) {
	for _, v := range p.array(d["Annots"]) {
		a := p.dict(v)
		if named(a["Subtype"]) != "Link" {
			if named(a["Subtype"]) != "" {
				p.warn("annotation", pc.page.Number, "Non-link annotation: "+named(a["Subtype"]))
			}
			continue
		}
		action := p.dict(a["A"])
		url := textString(action["URI"])
		if !safeLink(url) {
			continue
		}
		r := p.array(a["Rect"])
		if len(r) != 4 {
			continue
		}
		box := base.rect(number(r[0]), number(r[1]), number(r[2])-number(r[0]), number(r[3])-number(r[1]))
		for j := range pc.spans {
			if intersects(pc.spans[j].box, box) {
				pc.spans[j].link = url
			}
		}
	}
}
func safeLink(s string) bool {
	lower := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "mailto:")
}

func deduplicateSpans(spans []span) []span {
	// Overprinted text is a common bold/shadow technique. It must not duplicate
	// the words in reading output. Compare adjacent position-sorted spans.
	// Sorting indices moves far less memory than sorting the spans.
	order := make([]int32, len(spans))
	for j := range order {
		order[j] = int32(j)
	}
	slices.SortStableFunc(order, func(a, b int32) int {
		if spans[a].box.Y != spans[b].box.Y {
			return cmp.Compare(spans[a].box.Y, spans[b].box.Y)
		}
		return cmp.Compare(spans[a].box.X, spans[b].box.X)
	})
	out := make([]span, 0, len(spans))
	for _, k := range order {
		s := &spans[k]
		duplicate := false
		for j := len(out) - 1; j >= 0 && j >= len(out)-12; j-- {
			t := &out[j]
			if math.Abs(t.box.Y-s.box.Y) < 1 && math.Abs(t.box.X-s.box.X) < 1 && s.text == t.text {
				duplicate = true
				break
			}
		}
		if !duplicate && utf8.ValidString(s.text) {
			out = append(out, *s)
		}
	}
	return out
}
