package pdfextractor

import (
	"fmt"
	"slices"
	"strconv"
	"testing"
)

// near must find exactly the lexicon words a plain scan finds: the letter
// sets, the record orders and the group offsets of the index all prune.
func TestOCRLexiconNear(t *testing.T) {
	lex := ocrLex()
	levenshtein := func(a, b string) int {
		prev := make([]int, len(b)+1)
		for j := range prev {
			prev[j] = j
		}
		for i := 1; i <= len(a); i++ {
			cur := []int{i}
			for j := 1; j <= len(b); j++ {
				sub := prev[j-1]
				if a[i-1] != b[j-1] {
					sub++
				}
				cur = append(cur, min(sub, prev[j]+1, cur[j-1]+1))
			}
			prev = cur
		}
		return prev[len(b)]
	}
	for _, w := range []string{"govlrnment", "c1vit", "irnprisonment", "tlxj", "uthonty", "ab", "jud9ment", "appellant", "xq", "rnay"} {
		maxD := 3
		switch {
		case len(w) <= 3:
			maxD = 1
		case len(w) <= 6:
			maxD = 2
		}
		var got, want []string
		lex.near(w, maxD, func(word string, rec, count, d int) {
			got = append(got, fmt.Sprintf("%s %d %d %d", word, rec, count, d))
		})
		for n := max(1, len(w)-min(maxD, 2)); n <= min(len(lex.byLen)-1, len(w)+min(maxD, 2)); n++ {
			s := lex.byLen[n]
			for i := range s.n {
				r := lex.record(n, i)
				word := r[:n]
				if word[0] != w[0] && word[n-1] != w[len(w)-1] {
					continue
				}
				if d := levenshtein(w, word); d <= maxD {
					count, _ := strconv.Atoi(r[n+1:])
					want = append(want, fmt.Sprintf("%s %d %d %d", word, s.first+i, count, d))
				}
			}
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("near(%q):\ngot  %v\nwant %v", w, got, want)
		}
		if len(want) > 0 {
			var word string
			var rec, count int
			fmt.Sscan(want[0], &word, &rec, &count)
			if r, c := lex.find(word); r != rec || c != count {
				t.Errorf("find(%q) = %d, %d, want %d, %d", word, r, c, rec, count)
			}
		}
	}
}
