package cts

import (
	"fmt"
	"strings"
	"testing"
)

func buildCSV(divisor int) string {
	var b strings.Builder
	b.WriteString("12/15/2026,AADI,BBRI\n")
	for i := 1; i <= 105; i++ {
		broker := fmt.Sprintf("B%02d", i)
		if i == 1 {
			b.WriteString(fmt.Sprintf("%s,%d,%d\n", broker, 10*divisor, 0))
		} else {
			b.WriteString(fmt.Sprintf("%s,0,0\n", broker))
		}
	}
	b.WriteString("SELL HEADER ROW\n")
	for i := 1; i <= 105; i++ {
		broker := fmt.Sprintf("B%02d", i)
		if i == 1 {
			b.WriteString(fmt.Sprintf("%s,0,%d\n", broker, 20*divisor))
		} else {
			b.WriteString(fmt.Sprintf("%s,0,0\n", broker))
		}
	}
	return b.String()
}

func TestDivider(t *testing.T) {
	d, err := ParseDate("12/15/2026")
	if err != nil {
		t.Fatal(err)
	}
	// day - month + year - 2000 = 15 - 12 + 2026 - 2000 = 29
	if got := Divider(d); got != 29 {
		t.Fatalf("divider = %d, want 29", got)
	}
}

func TestParseDateLayouts(t *testing.T) {
	for _, raw := range []string{"12/15/2026", "2026-12-15", "15-Dec-2026"} {
		d, err := ParseDate(raw)
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if d.Day() != 15 || d.Month() != 12 || d.Year() != 2026 {
			t.Fatalf("%s parsed as %v", raw, d)
		}
	}
}

func TestParseFileSynthetic(t *testing.T) {
	day, err := ParseFile("261215.csv", []byte(buildCSV(29)))
	if err != nil {
		t.Fatal(err)
	}
	if day.Buy["AADI"]["B01"] != 10 {
		t.Fatalf("AADI buy B01 = %v, want 10", day.Buy["AADI"]["B01"])
	}
	if day.Sell["BBRI"]["B01"] != 20 {
		t.Fatalf("BBRI sell B01 = %v, want 20", day.Sell["BBRI"]["B01"])
	}
	if got := len(day.BuildRows()); got != 2 {
		t.Fatalf("rows = %d, want 2", got)
	}
}

func TestParseFileRejectsGarbage(t *testing.T) {
	if _, err := ParseFile("bad.csv", []byte("not,a,cts,file")); err == nil {
		t.Fatal("expected error for garbage CSV")
	}
}
