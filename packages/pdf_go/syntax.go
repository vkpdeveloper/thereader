package pdfextractor

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
)

type name string
type literal string
type keyword string
type ref struct{ id, gen int }
type dict map[string]any
type array []any
type stream struct {
	dict dict
	raw  []byte
}

type lexer struct {
	b     []byte
	pos   int
	err   error
	nodes int
}

func white(b byte) bool { return b == 0 || b == 9 || b == 10 || b == 12 || b == 13 || b == 32 }
func delimiter(b byte) bool {
	switch b {
	case '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	}
	return white(b)
}
func (l *lexer) fail(s string) {
	if l.err == nil {
		l.err = fmt.Errorf("%w at byte %d: %s", ErrInvalid, l.pos, s)
	}
}
func (l *lexer) skip() {
	for l.pos < len(l.b) {
		if white(l.b[l.pos]) {
			l.pos++
			continue
		}
		if l.b[l.pos] == '%' {
			for l.pos < len(l.b) && l.b[l.pos] != '\n' && l.b[l.pos] != '\r' {
				l.pos++
			}
			continue
		}
		break
	}
}
func (l *lexer) word() string { return string(l.token()) }

// token is word without the string allocation, for tokens that are only compared.
func (l *lexer) token() []byte {
	l.skip()
	start := l.pos
	for l.pos < len(l.b) && !delimiter(l.b[l.pos]) {
		l.pos++
	}
	return l.b[start:l.pos]
}
func (l *lexer) value(depth int) any {
	if l.err != nil {
		return nil
	}
	l.nodes++
	if depth > 64 || l.nodes > 2000000 {
		l.err = ErrLimit
		return nil
	}
	l.skip()
	if l.pos >= len(l.b) {
		l.fail("unexpected EOF")
		return nil
	}
	switch l.b[l.pos] {
	case '/':
		l.pos++
		start := l.pos
		for l.pos < len(l.b) && !delimiter(l.b[l.pos]) {
			l.pos++
		}
		b := l.b[start:l.pos]
		if !bytes.ContainsRune(b, '#') {
			return name(b)
		}
		out := make([]byte, 0, len(b))
		for i := 0; i < len(b); i++ {
			if b[i] == '#' && i+2 < len(b) {
				var v [1]byte
				if _, e := hex.Decode(v[:], b[i+1:i+3]); e == nil {
					out = append(out, v[0])
					i += 2
					continue
				}
			}
			out = append(out, b[i])
		}
		return name(out)
	case '(':
		l.pos++
		// Most strings have no escapes, nesting or line ends to rewrite.
		if end := bytes.IndexAny(l.b[l.pos:], "()\\\r"); end >= 0 && l.b[l.pos+end] == ')' {
			s := literal(l.b[l.pos : l.pos+end])
			l.pos += end + 1
			return s
		}
		nesting := 1
		out := make([]byte, 0, 64)
		for l.pos < len(l.b) {
			c := l.b[l.pos]
			l.pos++
			if c == '\\' {
				if l.pos == len(l.b) {
					break
				}
				c = l.b[l.pos]
				l.pos++
				switch c {
				case 'n':
					c = '\n'
				case 'r':
					c = '\r'
				case 't':
					c = '\t'
				case 'b':
					c = '\b'
				case 'f':
					c = '\f'
				case '\r':
					if l.pos < len(l.b) && l.b[l.pos] == '\n' {
						l.pos++
					}
					continue
				case '\n':
					continue
				default:
					if c >= '0' && c <= '7' {
						v := int(c - '0')
						for i := 0; i < 2 && l.pos < len(l.b) && l.b[l.pos] >= '0' && l.b[l.pos] <= '7'; i++ {
							v = v*8 + int(l.b[l.pos]-'0')
							l.pos++
						}
						c = byte(v)
					}
				}
			} else if c == '(' {
				nesting++
				if nesting > 64 {
					l.err = ErrLimit
					return nil
				}
			} else if c == ')' {
				nesting--
				if nesting == 0 {
					return literal(out)
				}
			} else if c == '\r' {
				if l.pos < len(l.b) && l.b[l.pos] == '\n' {
					l.pos++
				}
				c = '\n'
			}
			out = append(out, c)
		}
		l.fail("unterminated string")
	case '<':
		l.pos++
		if l.pos < len(l.b) && l.b[l.pos] == '<' {
			l.pos++
			d := dict{}
			for l.err == nil {
				l.skip()
				if l.pos+1 < len(l.b) && l.b[l.pos] == '>' && l.b[l.pos+1] == '>' {
					l.pos += 2
					return d
				}
				k, ok := l.value(depth + 1).(name)
				if !ok {
					l.fail("dictionary key is not a name")
					break
				}
				d[string(k)] = l.value(depth + 1)
				if len(d) > 50000 {
					l.err = ErrLimit
				}
			}
		} else {
			h := make([]byte, 0, 64)
			for l.pos < len(l.b) && l.b[l.pos] != '>' {
				if !white(l.b[l.pos]) {
					h = append(h, l.b[l.pos])
				}
				l.pos++
			}
			if l.pos == len(l.b) {
				l.fail("unterminated hex string")
				return nil
			}
			l.pos++
			if len(h)%2 != 0 {
				h = append(h, '0')
			}
			out := make([]byte, len(h)/2)
			if _, e := hex.Decode(out, h); e != nil {
				l.fail("invalid hex string")
				return nil
			}
			return literal(out)
		}
	case '[':
		l.pos++
		a := array{}
		for l.err == nil {
			l.skip()
			if l.pos < len(l.b) && l.b[l.pos] == ']' {
				l.pos++
				return a
			}
			a = append(a, l.value(depth+1))
			if len(a) > 200000 {
				l.err = ErrLimit
			}
		}
	default:
		w := l.token()
		if len(w) == 0 {
			l.fail("unexpected delimiter")
			return nil
		}
		switch string(w) {
		case "true":
			return true
		case "false":
			return false
		case "null":
			return nil
		}
		numeric := (w[0] >= '0' && w[0] <= '9') || w[0] == '+' || w[0] == '-' || w[0] == '.'
		if !numeric {
			return keyword(w)
		}
		if v, e := strconv.ParseFloat(string(w), 64); e == nil {
			if math.IsInf(v, 0) || math.IsNaN(v) || math.Abs(v) > 1e15 {
				l.fail("invalid number")
				return nil
			}
			// Every whole number might start an "id gen R" reference. Content
			// streams are mostly numbers followed by operators, so the lookahead
			// skips Atoi, whose error allocates, when it cannot succeed.
			if v >= 0 && v == math.Trunc(v) {
				saved := l.pos
				w2 := l.token()
				if len(w2) > 0 && (w2[0] >= '0' && w2[0] <= '9' || w2[0] == '+' || w2[0] == '-') {
					g, e := strconv.Atoi(string(w2))
					if e == nil && g >= 0 && g <= 65535 && string(l.token()) == "R" {
						return ref{int(v), g}
					}
				}
				l.pos = saved
			}
			return v
		}
		return keyword(w)
	}
	return nil
}

var pow10 = [...]float64{1, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7, 1e8, 1e9, 1e10, 1e11, 1e12, 1e13, 1e14, 1e15}

// number reads a plain decimal token ("12.6", "-.035", "0") without
// allocating. With at most 15 digits, the integer mantissa and the power of
// ten are exact float64 values, so the one correctly rounded division gives
// exactly what strconv.ParseFloat gives. Anything else, including a whole
// number starting an "id gen R" reference, is left to value.
func (l *lexer) number() (float64, bool) {
	b := l.b
	i := l.pos
	negative := false
	if i < len(b) && (b[i] == '-' || b[i] == '+') {
		negative = b[i] == '-'
		i++
	}
	var mantissa uint64
	digits, fraction := 0, 0
	dot := false
	for ; i < len(b) && !delimiter(b[i]); i++ {
		c := b[i]
		switch {
		case c >= '0' && c <= '9' && digits < 15:
			mantissa = mantissa*10 + uint64(c-'0')
			digits++
			if dot {
				fraction++
			}
		case c == '.' && !dot:
			dot = true
		default:
			return 0, false
		}
	}
	if digits == 0 {
		return 0, false
	}
	v := float64(mantissa) / pow10[fraction]
	if negative {
		v = -v
	}
	if v >= 0 && v == math.Trunc(v) && l.mayContinue(i) {
		// value's reference lookahead, without strconv.
		after := l.pos
		l.pos = i
		gen := l.token()
		reference := false
		if g, ok := smallUint(gen); ok && g <= 65535 {
			reference = string(l.token()) == "R"
		}
		if reference {
			l.pos = after
			return 0, false
		}
	}
	l.nodes++
	if l.nodes > 2000000 {
		l.err = ErrLimit
	}
	l.pos = i
	return v, true
}

// mayContinue reports whether the token after position i could be the
// generation number of a reference (or is hidden behind a comment).
func (l *lexer) mayContinue(i int) bool {
	for i < len(l.b) && white(l.b[i]) {
		i++
	}
	return i < len(l.b) && (l.b[i] >= '0' && l.b[i] <= '9' || l.b[i] == '+' || l.b[i] == '-' || l.b[i] == '%')
}

// smallUint parses what strconv.Atoi accepts as a non-negative number, with
// any value above 65535 reported as 65536.
func smallUint(b []byte) (int, bool) {
	if len(b) > 0 && (b[0] == '+' || b[0] == '-') {
		b = b[1:]
	}
	if len(b) == 0 {
		return 0, false
	}
	n := 0
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = min(n*10+int(c-'0'), 65536)
	}
	return n, true
}

func number(v any) float64    { n, _ := v.(float64); return n }
func integer(v any) int       { return int(number(v)) }
func named(v any) string      { s, _ := v.(name); return string(s) }
func textString(v any) string { s, _ := v.(literal); return decodeTextString([]byte(s)) }
func asDict(v any) dict {
	if s, ok := v.(*stream); ok {
		return s.dict
	}
	d, _ := v.(dict)
	return d
}
func asArray(v any) array { a, _ := v.(array); return a }
