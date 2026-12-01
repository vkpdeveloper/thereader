package pdfextractor

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"testing"
)

// testdata/jbig2_crop.jb2 is the top 300 rows of a scanned page's JBIG2 stream.
// The expected hash is that of the packed rows jbig2dec writes for it.
func TestJBIG2MatchesReference(t *testing.T) {
	data, err := os.ReadFile("testdata/jbig2_crop.jb2")
	if err != nil {
		t.Fatal(err)
	}
	bm, err := decodeJBIG2(data, 1<<24)
	if err != nil {
		t.Fatal(err)
	}
	if bm.w != 1245 || bm.h != 300 {
		t.Fatalf("size %dx%d", bm.w, bm.h)
	}
	stride := (bm.w + 7) / 8
	packed := make([]byte, stride*bm.h)
	for y := 0; y < bm.h; y++ {
		for x := 0; x < bm.w; x++ {
			if bm.pix[y*bm.w+x] != 0 {
				packed[y*stride+x/8] |= 0x80 >> (x % 8)
			}
		}
	}
	sum := sha256.Sum256(packed)
	const want = "a323235b62df4842b76838dda4435dbb66c462cab44f9afb9fbba22bdc3523a8"
	if got := hex.EncodeToString(sum[:]); got != want {
		t.Fatalf("pixels differ from jbig2dec: %s", got)
	}
}

// Damaged or hostile streams must fail cleanly, never panic or allocate
// beyond the budget.
func TestJBIG2Hostile(t *testing.T) {
	data, err := os.ReadFile("testdata/jbig2_crop.jb2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeJBIG2(data, 100); !errors.Is(err, ErrLimit) {
		t.Fatalf("pixel budget: %v", err)
	}
	for n := 0; n < 60; n++ {
		decodeJBIG2(data[:n], 1<<24)
	}
	// Flip bytes through the headers and the start of the coded data.
	for i := 0; i < 80; i++ {
		bad := append([]byte(nil), data...)
		bad[i] ^= 0xff
		decodeJBIG2(bad, 1<<24)
	}
}

func FuzzJBIG2(f *testing.F) {
	data, err := os.ReadFile("testdata/jbig2_crop.jb2")
	if err == nil {
		f.Add(data)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		decodeJBIG2(b, 1<<20)
	})
}
