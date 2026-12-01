package pdfextractor

import (
	"encoding/binary"
	"fmt"
)

// A decoder for the JBIG2 streams that scanners embed in PDFs. It reads the
// embedded organisation (no file header, no globals) and supports what page
// scans use: one immediate generic region, arithmetic coded, template 0,
// without typical prediction. Anything else returns an error and the caller
// simply goes without the pixels. The result is only ever read to compare
// ink, so it keeps one byte per pixel, 1 for black.

// jbig2Bitmap is a bilevel image, one byte per pixel (1 is ink).
type jbig2Bitmap struct {
	w, h int
	pix  []byte
}

// jbig2Limit caps decoded pixels in addition to the caller's budget.
const jbig2MaxPixels = 1 << 26

func (b *jbig2Bitmap) at(x, y int) byte {
	if x < 0 || y < 0 || x >= b.w || y >= b.h {
		return 0
	}
	return b.pix[y*b.w+x]
}

// decodeJBIG2 decodes an embedded JBIG2 page. maxPixels bounds the bitmap.
func decodeJBIG2(data []byte, maxPixels int) (*jbig2Bitmap, error) {
	var page *jbig2Bitmap
	for len(data) > 0 {
		// Segment header: number, flags, referred-to segments, page, length.
		if len(data) < 6 {
			return nil, fmt.Errorf("%w: JBIG2 segment header", ErrInvalid)
		}
		num := binary.BigEndian.Uint32(data)
		typ := data[4] & 63
		pos := 5
		count := int(data[pos] >> 5)
		if count == 7 {
			if len(data) < pos+4 {
				return nil, fmt.Errorf("%w: JBIG2 segment header", ErrInvalid)
			}
			n := binary.BigEndian.Uint32(data[pos:]) & 0x1fffffff
			if n > 1<<16 {
				return nil, fmt.Errorf("%w: JBIG2 references", ErrInvalid)
			}
			count = int(n)
			pos += 4 + (count+8)/8
		} else {
			pos++
		}
		refSize := 1
		if num > 65536 {
			refSize = 4
		} else if num > 256 {
			refSize = 2
		}
		pos += count * refSize
		if data[4]&0x40 != 0 {
			pos += 4
		} else {
			pos++
		}
		if len(data) < pos+4 {
			return nil, fmt.Errorf("%w: JBIG2 segment header", ErrInvalid)
		}
		length := binary.BigEndian.Uint32(data[pos:])
		pos += 4
		if length == 0xffffffff || uint64(length) > uint64(len(data)-pos) {
			return nil, fmt.Errorf("%w: JBIG2 segment length", ErrInvalid)
		}
		body := data[pos : pos+int(length)]
		data = data[pos+int(length):]
		switch typ {
		case 48: // page information
			if len(body) < 19 {
				return nil, fmt.Errorf("%w: JBIG2 page information", ErrInvalid)
			}
			w, h := int(binary.BigEndian.Uint32(body)), int(binary.BigEndian.Uint32(body[4:]))
			if w <= 0 || h <= 0 || h > 1<<30 || w > maxPixels/h || w*h > jbig2MaxPixels {
				return nil, fmt.Errorf("%w: JBIG2 page size", ErrLimit)
			}
			page = &jbig2Bitmap{w: w, h: h, pix: make([]byte, w*h)}
		case 36, 38, 39: // generic region
			if page == nil {
				return nil, fmt.Errorf("%w: JBIG2 region before page", ErrInvalid)
			}
			if err := page.genericRegion(body); err != nil {
				return nil, err
			}
		case 49, 50, 51: // end of page, stripe, file
		default:
			return nil, fmt.Errorf("unsupported JBIG2 segment type %d", typ)
		}
	}
	if page == nil {
		return nil, fmt.Errorf("%w: JBIG2 without page", ErrInvalid)
	}
	return page, nil
}

// genericRegion decodes an arithmetic coded, template 0 region onto the page.
func (page *jbig2Bitmap) genericRegion(body []byte) error {
	if len(body) < 18+8 {
		return fmt.Errorf("%w: JBIG2 region", ErrInvalid)
	}
	w, h := int(binary.BigEndian.Uint32(body)), int(binary.BigEndian.Uint32(body[4:]))
	x0, y0 := int(binary.BigEndian.Uint32(body[8:])), int(binary.BigEndian.Uint32(body[12:]))
	flags := body[17]
	if flags&1 != 0 || flags&6 != 0 || flags&8 != 0 || flags&0x10 != 0 {
		return fmt.Errorf("unsupported JBIG2 generic region (MMR, template, prediction or extended)")
	}
	if w <= 0 || h <= 0 || x0 < 0 || y0 < 0 || w > page.w || h > page.h || x0 > page.w-w || y0 > page.h-h {
		return fmt.Errorf("%w: JBIG2 region bounds", ErrInvalid)
	}
	var at [4][2]int
	for i := range at {
		at[i] = [2]int{int(int8(body[18+2*i])), int(int8(body[19+2*i]))}
		if at[i][1] > 0 || at[i][1] == 0 && at[i][0] >= 0 {
			return fmt.Errorf("%w: JBIG2 adaptive pixel", ErrInvalid)
		}
	}
	mq := newMQDecoder(body[26:])
	cx := make([]byte, 1<<16)
	// The region is decoded into a padded plane so the 12 fixed context
	// pixels need no bounds checks. Adaptive pixels reach up to 128 away.
	const pad = 4
	stride := w + 2*pad
	plane := make([]byte, (h+2)*stride)
	// The scanners' encoders keep the default adaptive pixels, which lets
	// the context slide along the row instead of being gathered pixel by
	// pixel. Any other placement takes the slow path.
	fast := at == [4][2]int{{3, -1}, {-3, -1}, {2, -2}, {-2, -2}}
	for y := 0; y < h; y++ {
		row := plane[(y+2)*stride:]
		r1 := plane[(y+1)*stride:]
		r2 := plane[y*stride:]
		if fast {
			// c2 holds r2[x-2..x+2], c1 r1[x-3..x+3], c0 row[x-4..x-1].
			c2 := int(r2[pad])<<2 | int(r2[pad+1])<<1 | int(r2[pad+2])
			c1 := int(r1[pad])<<3 | int(r1[pad+1])<<2 | int(r1[pad+2])<<1 | int(r1[pad+3])
			c0 := 0
			for x := 0; x < w; x++ {
				// The likely decision without renormalisation, inlined:
				// it is most of the pixels.
				ctx := &cx[c2<<11|c1<<4|c0]
				var bit byte
				qe := mqTable[*ctx>>1].qe
				if a := mq.a - qe; mq.chigh >= qe && a&0x8000 != 0 {
					mq.chigh -= qe
					mq.a = a
					bit = *ctx & 1
				} else {
					bit = mq.bit(ctx)
				}
				row[pad+x] = bit
				c2 = (c2<<1 | int(r2[pad+x+3])) & 0x1f
				c1 = (c1<<1 | int(r1[pad+x+4])) & 0x7f
				c0 = (c0<<1 | int(bit)) & 0xf
			}
		} else {
			for x := 0; x < w; x++ {
				c := int(r2[x+pad-1])<<11 | int(r2[x+pad])<<10 | int(r2[x+pad+1])<<9 |
					int(r1[x+pad-2])<<8 | int(r1[x+pad-1])<<7 | int(r1[x+pad])<<6 | int(r1[x+pad+1])<<5 | int(r1[x+pad+2])<<4 |
					int(row[x+pad-4])<<3 | int(row[x+pad-3])<<2 | int(row[x+pad-2])<<1 | int(row[x+pad-1])
				for k, a := range at {
					ax, ay := x+a[0], y+a[1]
					if ax >= 0 && ax < w && ay >= 0 {
						c |= int(plane[(ay+2)*stride+ax+pad]) << (12 + k)
					}
				}
				row[pad+x] = mq.bit(&cx[c])
			}
		}
		copy(page.pix[(y0+y)*page.w+x0:], row[pad:pad+w])
	}
	return nil
}

// The MQ arithmetic decoder, in the form shared by JBIG2 and JPEG 2000.
type mqDecoder struct {
	data        []byte
	pos         int
	chigh, clow uint32
	a           uint32
	ct          int
}

type mqEntry struct {
	qe         uint32
	nmps, nlps uint8
	swap       bool
}

var mqTable = [47]mqEntry{
	{0x5601, 1, 1, true}, {0x3401, 2, 6, false}, {0x1801, 3, 9, false}, {0x0AC1, 4, 12, false},
	{0x0521, 5, 29, false}, {0x0221, 38, 33, false}, {0x5601, 7, 6, true}, {0x5401, 8, 14, false},
	{0x4801, 9, 14, false}, {0x3801, 10, 14, false}, {0x3001, 11, 17, false}, {0x2401, 12, 18, false},
	{0x1C01, 13, 20, false}, {0x1601, 29, 21, false}, {0x5601, 15, 14, true}, {0x5401, 16, 14, false},
	{0x5101, 17, 15, false}, {0x4801, 18, 16, false}, {0x3801, 19, 17, false}, {0x3401, 20, 18, false},
	{0x3001, 21, 19, false}, {0x2801, 22, 19, false}, {0x2401, 23, 20, false}, {0x2201, 24, 21, false},
	{0x1C01, 25, 22, false}, {0x1801, 26, 23, false}, {0x1601, 27, 24, false}, {0x1401, 28, 25, false},
	{0x1201, 29, 26, false}, {0x1101, 30, 27, false}, {0x0AC1, 31, 28, false}, {0x09C1, 32, 29, false},
	{0x08A1, 33, 30, false}, {0x0521, 34, 31, false}, {0x0441, 35, 32, false}, {0x02A1, 36, 33, false},
	{0x0221, 37, 34, false}, {0x0141, 38, 35, false}, {0x0111, 39, 36, false}, {0x0085, 40, 37, false},
	{0x0049, 41, 38, false}, {0x0025, 42, 39, false}, {0x0015, 43, 40, false}, {0x0009, 44, 41, false},
	{0x0005, 45, 42, false}, {0x0001, 45, 43, false}, {0x5601, 46, 46, false},
}

func newMQDecoder(data []byte) *mqDecoder {
	d := &mqDecoder{data: data}
	d.chigh = uint32(d.byteAt(0))
	d.byteIn()
	d.chigh = (d.chigh<<7)&0xffff | (d.clow>>9)&0x7f
	d.clow = (d.clow << 7) & 0xffff
	d.ct -= 7
	d.a = 0x8000
	return d
}

// byteAt reads past the end as 0xFF, which the decoder treats as a marker and
// so feeds 1 bits forever instead of failing.
func (d *mqDecoder) byteAt(i int) byte {
	if i >= len(d.data) {
		return 0xff
	}
	return d.data[i]
}

func (d *mqDecoder) byteIn() {
	if d.byteAt(d.pos) == 0xff {
		if d.byteAt(d.pos+1) > 0x8f {
			d.clow += 0xff00
			d.ct = 8
		} else {
			d.pos++
			d.clow += uint32(d.byteAt(d.pos)) << 9
			d.ct = 7
		}
	} else {
		d.pos++
		d.clow += uint32(d.byteAt(d.pos)) << 8
		d.ct = 8
	}
	if d.clow > 0xffff {
		d.chigh += d.clow >> 16
		d.clow &= 0xffff
	}
}

// bit decodes one decision with the adaptive state in *cx.
func (d *mqDecoder) bit(cx *byte) byte {
	idx, mps := *cx>>1, *cx&1
	e := &mqTable[idx]
	a := d.a - e.qe
	var bit byte
	if d.chigh < e.qe {
		a = e.qe
		if d.a-e.qe < e.qe {
			bit, idx = mps, e.nmps
		} else {
			bit, idx = 1^mps, e.nlps
			if e.swap {
				mps = bit
			}
		}
	} else {
		d.chigh -= e.qe
		if a&0x8000 != 0 {
			d.a = a
			return mps
		}
		if a < e.qe {
			bit, idx = 1^mps, e.nlps
			if e.swap {
				mps = bit
			}
		} else {
			bit, idx = mps, e.nmps
		}
	}
	for {
		if d.ct == 0 {
			d.byteIn()
		}
		a <<= 1
		d.chigh = (d.chigh<<1)&0xffff | (d.clow>>15)&1
		d.clow = (d.clow << 1) & 0xffff
		d.ct--
		if a&0x8000 != 0 {
			break
		}
	}
	d.a = a
	*cx = idx<<1 | mps
	return bit
}
