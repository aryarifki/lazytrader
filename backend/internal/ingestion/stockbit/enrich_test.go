package stockbit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLblThresholds(t *testing.T) {
	cases := map[float64]string{
		25: "Big Acc", 20: "Big Acc", 19: "Small Acc", 5: "Small Acc",
		4.9: "Neutral", 0: "Neutral", -4.9: "Neutral", -5: "Small Dist",
		-20: "Big Dist", -25: "Big Dist",
	}
	for p, want := range cases {
		if got := lbl(p); got != want {
			t.Errorf("lbl(%v) = %q, want %q", p, got, want)
		}
	}
}

func TestAccdistUnknownFallsBackNeutral(t *testing.T) {
	s, score, readable := accdist("unknown-label")
	if s != "NEUTRAL" || score != 0 || readable != "neutral" {
		t.Fatalf("got (%q,%d,%q)", s, score, readable)
	}
}

func TestSynthesizeMDSetsAvg5EqualsTop5AndZeroLot(t *testing.T) {
	dist := map[string]any{
		"by_value": map[string]any{
			"top_broker_buy": []any{
				map[string]any{"detail": map[string]any{"code": "BK", "type": "Asing", "amount": json.Number("100")}},
				map[string]any{"detail": map[string]any{"code": "YP", "type": "Lokal", "amount": json.Number("20")}},
			},
			"top_broker_sell": []any{
				map[string]any{"detail": map[string]any{"code": "AK", "type": "Asing", "amount": json.Number("30")}},
			},
		},
	}
	md := SynthesizeMD("BBCA", dist, "2026-10-05", "2026-10-05")
	if md == nil {
		t.Fatal("nil md")
	}
	b := asObj(md["bandar_detector"])
	a5 := asObj(b["avg5"])
	t5 := asObj(b["top5"])
	if str(a5["accdist"]) != str(t5["accdist"]) {
		t.Fatalf("avg5 != top5: %v vs %v", a5, t5)
	}
	if got := num(b["value"]); got == nil || *got != 120 {
		t.Fatalf("total value = %v", got)
	}
	buys := asArr(asObj(md["broker_summary"])["brokers_buy"])
	if len(buys) != 2 {
		t.Fatalf("buyers = %d", len(buys))
	}
	bk := asObj(buys[0])
	if str(bk["netbs_broker_code"]) != "BK" || str(bk["blot"]) != "0" {
		t.Fatalf("buy row = %v", bk)
	}
	if RP(num(bk["bval"])) == "-" {
		t.Fatal("rupiah value must be present")
	}
	if SynthesizeMD("BBCA", map[string]any{}, "x", "x") != nil {
		t.Fatal("empty distribution must yield nil")
	}
}

func TestBuildActivitiesAggregatesValueAndLot(t *testing.T) {
	md := map[string]any{
		"from": "2026-10-05", "to": "2026-10-05",
		"broker_summary": map[string]any{
			"brokers_buy": []any{
				map[string]any{"netbs_broker_code": "BK", "type": "Asing", "bval": "100", "blot": "10", "freq": "2", "netbs_buy_avg_price": "5000"},
				map[string]any{"netbs_broker_code": "BK", "type": "Asing", "bval": "50", "blot": "5", "freq": "1", "netbs_buy_avg_price": "5100"},
			},
			"brokers_sell": []any{
				map[string]any{"netbs_broker_code": "BK", "type": "Asing", "sval": "-30", "slot": "3", "freq": "1", "netbs_sell_avg_price": "5200"},
			},
		},
	}
	rows := BuildActivities("BBCA", md, time.Now())
	if len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	r := rows[0]
	if r.BuyValue != 150 || r.SellValue != 30 || r.NetValue != 120 {
		t.Fatalf("values = %+v", r)
	}
	if r.BuyLot != 15 || r.SellLot != 3 || r.Frequency != 4 {
		t.Fatalf("lots = %+v", r)
	}
	if r.ParticipantType == nil || *r.ParticipantType != "Asing" {
		t.Fatal("participant_type lost")
	}
	if r.BuyAvgPrice == nil || *r.BuyAvgPrice != 5100 || r.SellAvgPrice == nil || *r.SellAvgPrice != 5200 {
		t.Fatal("avg price lost")
	}
}

func TestBuildFlowTieGoesToTop5(t *testing.T) {
	md := map[string]any{
		"to": "2026-10-05",
		"bandar_detector": map[string]any{
			"avg5":  map[string]any{"accdist": "Small Acc"},
			"top5":  map[string]any{"accdist": "Big Dist", "amount": "-100", "percent": "-12.5"},
			"value": "800", "totalBuyer": 4, "totalSeller": 6,
		},
		"broker_summary": map[string]any{
			"brokers_buy": []any{
				map[string]any{"netbs_broker_code": "BK", "type": "Asing", "bval": "200"},
			},
			"brokers_sell": []any{
				map[string]any{"netbs_broker_code": "AK", "type": "Asing", "sval": "-50"},
			},
		},
	}
	f := BuildFlow("BBCA", md, time.Now())
	if f.BandarSignal != "STRONG_DISTRIBUTION" || f.BandarScore != -2 {
		t.Fatalf("tie result = %q %d", f.BandarSignal, f.BandarScore)
	}
	if f.ForeignNet != 150 {
		t.Fatalf("foreign net = %v", f.ForeignNet)
	}
	if f.TotalValue == nil || *f.TotalValue != 800 {
		t.Fatalf("total value = %v", f.TotalValue)
	}
}

func TestLoadPriorityYAML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "p.yaml")
	body := "# comment\nwatchlist:\n  - bbca\n  - BBRI\nidx80:\n  - ANTM\n  - bbca\n"
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := LoadPriority(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Watchlist) != 2 || len(p.IDX80) != 2 {
		t.Fatalf("parsed = %+v", p)
	}
	got := p.Tickers()
	if len(got) != 3 || got[0] != "ANTM" || got[1] != "BBCA" || got[2] != "BBRI" {
		t.Fatalf("tickers = %v", got)
	}
	if !p.Set()["BBCA"] {
		t.Fatal("union set missing BBCA")
	}
}

func TestRepoPriorityFile(t *testing.T) {
	p, err := LoadPriority("../../../config/priority_tickers.yaml")
	if err != nil {
		t.Skipf("repo config not available in this context: %v", err)
	}
	if !p.Set()["BBCA"] || !p.Set()["WIFI"] {
		t.Fatalf("priority file missing expected tickers: %d", len(p.Set()))
	}
	if len(p.Set()) < 80 {
		t.Fatalf("priority union too small: %d", len(p.Set()))
	}
}
