package pdfextractor

import "testing"

func TestOCRSplitWord(t *testing.T) {
	cases := []struct{ in, prev, next, want string }{
		{"clearthatthe", "", "", "clear that the"},
		{"primafacie", "", "", "prima facie"},
		{"MMDRAct", "", "", "MMDR Act"},
		{"theArmed", "", "", "the Armed"},
		{"involved.in", "", "", "involved in"},
		{"Thus,the", "", "", "Thus, the"},
		{"JULY13,2016", "", "", "JULY 13, 2016"},
		{"11S.C.R.509", "", "", "11 S.C.R. 509"},
		{"S.C.R1976,", "", "", "S.C.R. 1976,"},
		{"1961SC1596", "", "", "1961 SC 1596"},
		{"(2001)6", "", "", "(2001) 6"},
		{"250/per", "", "", "250/- per"},
		{"25,000/received.by", "", "", "25,000/- received by"},
		{"ofRs.12,20,00,000/-", "", "", "of Rs.12,20,00,000/-"},
		{"REDDYv.", "", "", "REDDY v."},
		{"Ms.Arti", "", "", "Ms. Arti"},
		{"MUKHERJEE,J.]", "", "", "MUKHERJEE, J.]"},
		{"Nos.1to5,", "", "", "Nos.1 to 5,"},
		// Left alone: real words, names, numbers and misreads.
		{"sub-section", "", "", "sub-section"},
		{"S.C.R.", "", "", "S.C.R."},
		{"1,25,157.50", "", "", "1,25,157.50"},
		{"PW1", "", "", "PW1"},
		{"Haryana7", "", "", "Haryana7"},
		{"207A", "", "", "207A"},
		{"be.fore", "", "", "be.fore"},
		{"Bhai,Ja", "", "", "Bhai,Ja"},
		{"alcoholic", "", "", "alcoholic"},
		{"Court's", "", "", "Court's"},
		{"incometax", "", "", "incometax"},
		{"out-of-the-way", "", "", "out-of-the-way"},
		{"G.O.Ms.No.119", "", "", "G.O.Ms.No.119"},
		{"i11te11tio11", "", "", "i11te11tio11"},
	}
	for _, c := range cases {
		got := c.in
		if split, _ := ocrMaySplit(c.in, nil); split {
			got = ocrSplitWord(c.in, c.prev, c.next)
		}
		if got != c.want {
			t.Errorf("split(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestOCRJoinWords(t *testing.T) {
	cases := []struct{ x, y, want string }{
		{"Govern", "ment", "Government"},
		{"deci.", "sion,", "decision,"},
		{"ST", "ATE", "STATE"},
		{"Supreme", "Court", ""},
		{"Govern", "Ment", ""},
		{"appel", "lant's", ""},
	}
	for _, c := range cases {
		if got := ocrJoinWords(c.x, c.y); got != c.want {
			t.Errorf("join(%q, %q) = %q, want %q", c.x, c.y, got, c.want)
		}
	}
}
