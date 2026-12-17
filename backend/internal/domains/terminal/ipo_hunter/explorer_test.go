package ipohunter

import (
	"testing"
	"time"
)

func TestBuildT5Meta(t *testing.T) {
	cases := []struct {
		name      string
		now       time.Time
		wantLabel string
		wantShort string
	}{
		{"oktober 2026", time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC), "September - Oktober 2026", "Okt"},
		{"desember 2026", time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC), "November - Desember 2026", "Des"},
		{"januari 2027 (lintas tahun)", time.Date(2027, 1, 5, 0, 0, 0, 0, time.UTC), "Desember 2026 - Januari 2027", "Jan"},
		{"agustus", time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), "Juli - Agustus 2026", "Agu"},
	}
	for _, tc := range cases {
		got := BuildT5Meta(tc.now)
		if got.MonthLabel != tc.wantLabel {
			t.Fatalf("%s: month_label = %q, want %q", tc.name, got.MonthLabel, tc.wantLabel)
		}
		if got.MonthShort != tc.wantShort {
			t.Fatalf("%s: month_short = %q, want %q", tc.name, got.MonthShort, tc.wantShort)
		}
	}
}

// TestCategoryLabelForTBSParity mengunci label kolom Kategori Top Buyer/Seller
// agar tetap sama dengan badan categoryLabelForTbs yang dikirim bundel sumber
// (versi IPO Hunter v101e: Underwriter > Retail > Semi-Ritel > Institusi >
// Non Ritel > Dipakai Bandar > Others; TANPA label "Pengendali").
func TestCategoryLabelForTBSParity(t *testing.T) {
	finalRetail := map[string]struct{}{"YP": {}, "PD": {}}
	brokerCat := map[string]string{
		"DR": "uw",
		"YP": "retail",
		"NI": "semi",
		"BK": "institusi",
		"SQ": "nonRitel",
		"XL": "bandar",
		"ZZ": "zombie",
	}
	cases := []struct {
		broker string
		want   string
	}{
		{"DR", "Underwriter"},
		{"YP", "Retail"},
		{"NI", "Semi-Ritel"},
		{"BK", "Institusi"},
		{"SQ", "Non Ritel"},
		{"XL", "Dipakai Bandar"},
		{"ZZ", "Others"},
	}
	for _, tc := range cases {
		if got := categoryLabelForTBS(tc.broker, finalRetail, brokerCat); got != tc.want {
			t.Fatalf("categoryLabelForTBS(%s) = %q, want %q", tc.broker, got, tc.want)
		}
	}
}

func TestExplorerGroupAndBuckets(t *testing.T) {
	if g := groupOf("Massive Acc", accDistGroups); g != "Akumulasi" {
		t.Fatalf("groupOf(Massive Acc) = %q", g)
	}
	if g := groupOf("Undetected", accDistGroups); g != "Undetected" {
		t.Fatalf("groupOf(Undetected) = %q", g)
	}
	if g := groupOf("Small Dist", accDistGroups); g != "Undetected" {
		t.Fatalf("groupOf(Small Dist) = %q", g)
	}
	if g := groupOf("Big Dist", accDistGroups); g != "Distribusi" {
		t.Fatalf("groupOf(Big Dist) = %q", g)
	}
	if g := groupOf("Do Nothing", buySellGroups); g != "Undetected" {
		t.Fatalf("groupOf(Do Nothing) = %q", g)
	}
	if g := groupOf("", buySellGroups); g != "" {
		t.Fatalf("groupOf(kosong) = %q", g)
	}

	f := func(v float64) *float64 { return &v }
	if !volumeBucketNormal("lt5", f(4.9e9)) || volumeBucketNormal("lt5", f(5e9)) {
		t.Fatalf("bucket lt5 salah batas")
	}
	if !volumeBucketNormal("b5_20", f(5e9)) || volumeBucketNormal("b5_20", f(20e9)) {
		t.Fatalf("bucket b5_20 salah batas")
	}
	if !volumeBucketNormal("gt200", f(200e9)) || volumeBucketNormal("gt200", f(199.9e9)) {
		t.Fatalf("bucket gt200 salah batas")
	}
	if volumeBucketAdvanced("lt5", nil) {
		t.Fatalf("nil harus gagal semua bucket")
	}

	if !priceMoveOK("naik", 1.01) || priceMoveOK("naik", 1.0) {
		t.Fatalf("price_move naik salah batas")
	}
	if !priceMoveOK("sideways", 1.0) || !priceMoveOK("sideways", -1.0) || priceMoveOK("sideways", 1.01) {
		t.Fatalf("price_move sideways salah batas")
	}
	if !priceMoveOK("turun", -1.01) || priceMoveOK("turun", -1.0) {
		t.Fatalf("price_move turun salah batas")
	}
}

func TestRocHelper(t *testing.T) {
	if got := roc(100, 110); got < 9.999 || got > 10.001 {
		t.Fatalf("roc(100,110) = %v", got)
	}
	if got := roc(0, 110); got == got { // NaN tidak sama dengan dirinya sendiri
		t.Fatalf("roc(0,110) harus NaN, dapat %v", got)
	}
}

func TestSidewaysRejectsTrendingSeries(t *testing.T) {
	// Deret naik kuat: syarat harga sideways harus menolak walau resume apa pun.
	base := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	days := make([]DayRow, 0, 5)
	px := 100.0
	for i := 0; i < 5; i++ {
		prev := px
		px = px * 1.10
		o, h, l, c := prev, px, prev, px
		vol := int64(1000)
		days = append(days, DayRow{
			Date:        base.AddDate(0, 0, i),
			Ticker:      "TEST",
			Open:        &o,
			High:        &h,
			Low:         &l,
			Close:       &c,
			Prev:        &prev,
			Tavg:        &c,
			Volume:      &vol,
			BuyBrokers:  map[string]float64{"YP": 100},
			SellBrokers: map[string]float64{"PD": 50},
			DayCount:    1,
		})
	}
	if pass, _, _ := checkSidewaysAkumulasi("TEST", days, 5); pass {
		t.Fatalf("deret naik 10%%/hari tidak boleh lolos Sideways 5 Hari")
	}
}