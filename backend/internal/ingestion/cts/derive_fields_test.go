package cts

import "testing"

func TestParticipantTypeFromTaxonomy(t *testing.T) {
	cases := []struct {
		found     bool
		isForeign bool
		notes     string
		name      string
		want      string
	}{
		{false, false, "", "", ""},
		{true, true, "", "UBS", "Asing"},
		{true, false, "Auto-classified active IDX broker", "OSO", "Lokal"},
		{true, false, "BUMN Institutional / Sovereign wealth", "Bahana", "Pemerintah"},
		{true, false, "MOST retail & BUMN platform", "Mandiri", "Pemerintah"},
		{true, false, "Retail primary", "Pemerintah Daerah", "Pemerintah"},
	}
	for _, c := range cases {
		if got := ParticipantTypeFromTaxonomy(c.found, c.isForeign, c.notes, c.name); got != c.want {
			t.Fatalf("ParticipantTypeFromTaxonomy(%v,%v,%q,%q) = %q, want %q", c.found, c.isForeign, c.notes, c.name, got, c.want)
		}
	}
}
