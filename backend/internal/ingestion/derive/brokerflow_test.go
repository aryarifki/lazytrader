package derive

import (
	"math"
	"testing"
)

func TestBandarLabelThresholds(t *testing.T) {
	cases := []struct {
		pct  float64
		want string
	}{
		{20, "Big Acc"}, {19.99, "Small Acc"}, {5, "Small Acc"}, {4.99, "Neutral"},
		{0, "Neutral"}, {-4.99, "Neutral"}, {-5, "Small Dist"}, {-19.99, "Small Dist"},
		{-20, "Big Dist"},
	}
	for _, c := range cases {
		if got := BandarLabel(c.pct); got != c.want {
			t.Fatalf("BandarLabel(%v) = %q, want %q", c.pct, got, c.want)
		}
	}
}

func TestSignalScoreMatchesContract(t *testing.T) {
	want := map[string]struct {
		sig   string
		score int
	}{
		"Big Acc":    {"STRONG_ACCUMULATION", 2},
		"Small Acc":  {"ACCUMULATION", 1},
		"Neutral":    {"NEUTRAL", 0},
		"Small Dist": {"DISTRIBUTION", -1},
		"Big Dist":   {"STRONG_DISTRIBUTION", -2},
		"unknown":    {"NEUTRAL", 0},
	}
	for label, exp := range want {
		sig, score := SignalScore(label)
		if sig != exp.sig || score != exp.score {
			t.Fatalf("SignalScore(%q) = (%q,%d), want (%q,%d)", label, sig, score, exp.sig, exp.score)
		}
	}
}

func TestDeriveFlowTop5Dominance(t *testing.T) {
	prices := map[string]PriceRef{
		// value/volume = 2000 per share -> 200_000 per lot
		"AAAA": {Close: 2000, Volume: 1000, Value: 2_000_000},
	}
	rows := []BrokerRow{
		// Big foreign buyer dominates -> strong accumulation.
		{Ticker: "AAAA", Broker: "AK", BuyLot: 10, Foreign: true},
		{Ticker: "AAAA", Broker: "YP", SellLot: 1},
	}
	out := DeriveFlow([]string{"AAAA"}, rows, prices)
	if len(out) != 1 {
		t.Fatalf("expected 1 row, got %d", len(out))
	}
	f := out[0]
	if f.Bandar != "STRONG_ACCUMULATION" || f.BandarScore != 2 {
		t.Fatalf("bandar = %s/%d, want STRONG_ACCUMULATION/2", f.Bandar, f.BandarScore)
	}
	// AK buys 10 lots * 100 * 2000 = 2,000,000 ; YP sells 1 lot = 200,000
	if math.Abs(f.ForeignNet-2_000_000) > 1 {
		t.Fatalf("foreignNet = %v, want 2000000", f.ForeignNet)
	}
	if math.Abs(f.LocalNet-(-200_000)) > 1 {
		t.Fatalf("localNet = %v, want -200000", f.LocalNet)
	}
	if f.TotalValue != 2_000_000 {
		t.Fatalf("totalValue = %v, want 2000000 (from prices)", f.TotalValue)
	}
}

func TestDeriveFlowValueFallback(t *testing.T) {
	prices := map[string]PriceRef{"BBBB": {Close: 1000, Volume: 500, Value: 500_000}}
	rows := []BrokerRow{
		// No lots, only value (Stockbit-style row): fallback converts to lots.
		{Ticker: "BBBB", Broker: "CC", BuyValue: 500_000},
	}
	out := DeriveFlow([]string{"BBBB"}, rows, prices)
	if len(out) != 1 {
		t.Fatalf("expected 1 row, got %d", len(out))
	}
	// 500_000 / (1000*100) = 5 lots -> amount 5*100*1000 = 500_000
	if math.Abs(out[0].ForeignNet) > 1 {
		t.Fatalf("expected non-foreign net 0, got %v", out[0].ForeignNet)
	}
	if out[0].LocalNet < 499_000 || out[0].LocalNet > 501_000 {
		t.Fatalf("localNet = %v, want ~500000", out[0].LocalNet)
	}
}

func TestDeriveFlowSkipsEmptyTicker(t *testing.T) {
	out := DeriveFlow([]string{"CCCC"}, nil, map[string]PriceRef{"CCCC": {Close: 100}})
	if len(out) != 0 {
		t.Fatalf("expected no rows for ticker without activity, got %d", len(out))
	}
}

func TestRupiahFormatting(t *testing.T) {
	cases := map[float64]string{
		1_500_000_000_000: "Rp 1.50 T",
		-2_000_000_000:    "-Rp 2.00 M",
		3_000_000:         "Rp 3.00 Jt",
		500:               "Rp 500",
	}
	for in, want := range cases {
		if got := RP(in); got != want {
			t.Fatalf("RP(%v) = %q, want %q", in, got, want)
		}
	}
}
