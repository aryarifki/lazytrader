package ipohunter

// explorer.go — Explorer IPO Hunter Pro: kategori Normal (4 kriteria grup +
// bucket transaksi + bucket pergerakan harga), kategori Advanced (11 kriteria
// fixed-window), dan kategori Big Player (T5).
//
// Spesifikasi diambil dari bundel sumber v101e dan disalin apa adanya:
// registry EXPLORER_ADVANCED_CRITERIA (L8122–L8149), EXPLORER_HASIL_FIXED_DAYS
// (L8160–L8169), predikat explorerCheck* (L8396–L9292), bucket (L8172–L8204),
// orkestrator explorerRunFixedWindowScan (L8474–L8540).
//
// Catatan anchor: untuk 9 kriteria fixed-window, window SELALU "N hari terakhir
// dari seluruh data emiten" (bukan dari rentang Dari/Sampai Explorer).
// Hari1 = tertua, HariN = terbaru.

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	mmd "github.com/aryarifki/lazytrader/backend/internal/domains/terminal/mmd"
)

// ─────────────────────────── tipe respons ───────────────────────────

// ExplorerBadge adalah label + kelas CSS badge bandar.
type ExplorerBadge struct {
	Label string `json:"label"`
	Cls   string `json:"cls"`
}

// ExplorerRow satu baris hasil scan.
type ExplorerRow struct {
	Ticker        string        `json:"ticker"`
	CompanyName   string        `json:"company_name"`
	ListingDate   *string       `json:"listing_date"`
	LastClose     float64       `json:"last_close"`
	PriceChange   float64       `json:"price_change"`
	AvgDailyValue float64       `json:"avg_daily_value"`
	Result        ExplorerBadge `json:"result"`
	Detail        string        `json:"detail"`
	Hasil         string        `json:"hasil,omitempty"`
	Days          int           `json:"days"`
}

// ExplorerResponse envelope hasil scan.
type ExplorerResponse struct {
	Category string        `json:"category"`
	Criteria string        `json:"criteria"`
	Total    int           `json:"total"`
	Rows     []ExplorerRow `json:"rows"`
	Note     string        `json:"note,omitempty"`
	Lo       *string       `json:"lo,omitempty"`
	Hi       *string       `json:"hi,omitempty"`
}

// ExplorerRequest parameter scan.
type ExplorerRequest struct {
	Category  string // normal | advanced
	Criteria  string // key kriteria (lihat registry di bawah)
	Group     string // normal: grup action yang dipilih
	Bucket    string // key bucket rata-rata transaksi harian
	PriceMove []string
	Lo        *time.Time
	Hi        *time.Time
}

// ─────────────────────────── konstanta label ───────────────────────────

var advBigMassiveAcc = []string{"Big Acc", "Massive Acc"}
var advAccGroup = []string{"Normal Acc", "Big Acc", "Massive Acc"}
var advLowBucket = []string{"Small Acc", "Undetected", "Small Dist", "Normal Dist"}

var bandarAkumulasiResumeOK10 = []string{"Normal Acc", "Big Acc", "Massive Acc"}
var bandarAkumulasiResumeOK7 = []string{"Big Acc", "Massive Acc"}

var turunDistResumeOK7 = []string{"Normal Dist", "Big Dist", "Massive Dist"}
var turunDistRetailOK3 = []string{"Normal Sell", "Big Sell", "Massive Sell"}

var sidewaysAccResumeOK5 = []string{"Normal Acc", "Big Acc", "Massive Acc"}

var hargaTurunDistExcludeAcc = []string{"Small Acc", "Normal Acc", "Big Acc", "Massive Acc"}
var hargaTurunAccNormalUp = []string{"Normal Acc", "Big Acc", "Massive Acc"}

var htabAccBigMassive = []string{"Big Acc", "Massive Acc"}
var htabExcludeHeavyDist = []string{"Normal Dist", "Big Dist", "Massive Dist"}

var hargaSidewaysLamaExcludeDist = []string{"Big Dist", "Massive Dist"}

var akumulasiPertamaAccLabels = []string{"Normal Acc", "Big Acc", "Massive Acc"}

var hargaReversalDistTiers = []string{"Normal Dist", "Big Dist", "Massive Dist"}
var hargaReversalAccTiers = []string{"Normal Acc", "Big Acc", "Massive Acc"}

// ACC_DIST_GROUPS / BUY_SELL_GROUPS (L8081–L8097).
var accDistGroups = map[string][]string{
	"Akumulasi":  {"Normal Acc", "Big Acc", "Massive Acc"},
	"Undetected": {"Small Acc", "Undetected", "Small Dist"},
	"Distribusi": {"Normal Dist", "Big Dist", "Massive Dist"},
}

var buySellGroups = map[string][]string{
	"Buy":        {"Normal Buy", "Big Buy", "Massive Buy"},
	"Undetected": {"Small Buy", "Do Nothing", "Small Sell"},
	"Sell":       {"Normal Sell", "Big Sell", "Massive Sell"},
}

// AdvancedCriterion satu entri registry EXPLORER_ADVANCED_CRITERIA.
type AdvancedCriterion struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Description string `json:"description"`
	FixedWindow bool   `json:"fixed_window"`
	N           int    `json:"n,omitempty"`
	NeedsDaily  bool   `json:"needs_daily_resume,omitempty"`
	HasilDays   int    `json:"hasil_days,omitempty"`
}

// AdvancedCriteria registry 11 kriteria (L8122–L8149 + L8160–L8169).
var AdvancedCriteria = []AdvancedCriterion{
	{Key: "konsistenAkumulasi", Label: "Konsisten Akumulasi", Description: "Saham yang mayoritas harinya menunjukkan akumulasi stabil.", NeedsDaily: true},
	{Key: "lonjakanTransaksiAkumulasi", Label: "Lonjakan Transaksi disertai Akumulasi", Description: "Transaksi melonjak dibanding periode sebelumnya, dan bandar sedang akumulasi."},
	{Key: "bandarAkumulasi", Label: "Mark Down Setelah Periode Akumulasi", Description: "Naik >=5% dengan Resume kuat dalam 7 hari, lalu koreksi ringan 2 hari sebelum candle terakhir.", FixedWindow: true, N: 10, HasilDays: 10},
	{Key: "turunDistribusiRitelBawah", Label: "Turun & Distribusi - Ritel CL di Harga Bawah", Description: "Turun tajam disertai distribusi, ritel cut loss di harga bawah.", FixedWindow: true, N: 10, HasilDays: 10},
	{Key: "sidewaysAkumulasi", Label: "Sideways 5 Hari disertai Akumulasi", Description: "Harga sideways 5 hari dengan akumulasi bandar.", FixedWindow: true, N: 5, HasilDays: 5},
	{Key: "sidewaysAkumulasi10", Label: "Sideways 10 Hari disertai Akumulasi", Description: "Harga sideways 10 hari dengan akumulasi bandar.", FixedWindow: true, N: 10, HasilDays: 10},
	{Key: "hargaTurunDistribusiReboundAcc", Label: "Harga Turun & Distribusi, 2 Hari Terakhir Rebound + Acc", Description: "Distribusi panjang lalu dua hari terakhir rebound disertai akumulasi.", FixedWindow: true, N: 10, HasilDays: 8},
	{Key: "hargaTerbangAkumulasiBesar", Label: "Harga Terbang disertai Akumulasi Besar", Description: "Lonjakan harga 1-3 hari dengan akumulasi Big/Massive setelah fase tenang.", FixedWindow: true, N: 10},
	{Key: "hargaSidewaysLamaNaikMassiveAcc", Label: "Harga Sideways Lama, Hari Ini Naik Disertai Massive Accumulation", Description: "Range high-low <= 3% selama 10 hari, hari ke-11 naik >2.5% dengan Massive Acc.", FixedWindow: true, N: 11, HasilDays: 1},
	{Key: "akumulasiPertamaDalam10Hari", Label: "Akumulasi Pertama dalam 10 Hari Terakhir", Description: "Hari 1-9 tanpa akumulasi, hari ke-10 akumulasi dengan transaksi > 5 M.", FixedWindow: true, N: 10, HasilDays: 10},
	{Key: "hargaReversalAkumulasi", Label: "Harga Reversal disertai Akumulasi", Description: "Turun tajam 7 hari, lalu reversal 3 hari terakhir dengan akumulasi.", FixedWindow: true, N: 10, HasilDays: 10},
}

// AdvancedCriterionByKey lookup registry.
func AdvancedCriterionByKey(key string) (AdvancedCriterion, bool) {
	for _, c := range AdvancedCriteria {
		if c.Key == key {
			return c, true
		}
	}
	return AdvancedCriterion{}, false
}

// NormalCriteria 4 opsi dropdown kategori Normal (L8103–L8108).
var NormalCriteria = []string{"resume", "bandarAction", "pengendaliAction", "retailAction"}

// ─────────────────────────── bucket filter ───────────────────────────

func volumeBucketNormal(key string, v *float64) bool {
	if v == nil {
		return false
	}
	if key == "" {
		return true
	}
	x := *v
	switch key {
	case "lt5":
		return x < 5e9
	case "b5_20":
		return x >= 5e9 && x < 20e9
	case "b20_50":
		return x >= 20e9 && x < 50e9
	case "b50_100":
		return x >= 50e9 && x < 100e9
	case "b100_200":
		return x >= 100e9 && x < 200e9
	case "gt200":
		return x >= 200e9
	}
	return false // key tidak dikenal -> tolak (jangan diam-diam lolos)
}

func volumeBucketAdvanced(key string, v *float64) bool {
	if v == nil {
		return false
	}
	if key == "" {
		return true
	}
	x := *v
	switch key {
	case "lt5":
		return x < 5e9
	case "b5_100":
		return x >= 5e9 && x < 100e9
	case "gt100":
		return x >= 100e9
	}
	return false // key tidak dikenal -> tolak
}

func priceMoveOK(kind string, pc float64) bool {
	switch kind {
	case "naik":
		return pc > 1
	case "sideways":
		return pc >= -1 && pc <= 1
	case "turun":
		return pc < -1
	}
	return true
}

func groupOf(label string, groups map[string][]string) string {
	for name, members := range groups {
		for _, m := range members {
			if m == label {
				return name
			}
		}
	}
	return ""
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// ─────────────────────────── helper window ───────────────────────────

type winResult struct {
	sig *mmd.WindowSignals
	ok  bool
}

// windowSignals menghitung klasifikasi satu window candle.
func windowSignals(days []DayRow) winResult {
	if len(days) == 0 {
		return winResult{}
	}
	candles := ToMMDCandles(days)
	rb := mmd.DetectRetailBandarForWindow(candles)
	sig, ok := mmd.ComputeWindowSignals(candles, rb, nil, 0)
	return winResult{sig: sig, ok: ok}
}

func closesOf(days []DayRow) ([]float64, bool) {
	out := make([]float64, 0, len(days))
	for i := range days {
		if days[i].Close == nil {
			return nil, false
		}
		out = append(out, *days[i].Close)
	}
	return out, true
}

func roc(from, to float64) float64 {
	if from == 0 {
		return math.NaN()
	}
	return ((to - from) / from) * 100.0
}

func badgeOf(sig *mmd.WindowSignals) ExplorerBadge {
	if sig == nil {
		return ExplorerBadge{Label: "—", Cls: "undetected"}
	}
	return ExplorerBadge{Label: sig.Resume.Label, Cls: sig.Resume.Cls}
}

func retailBadgeOf(sig *mmd.WindowSignals) string {
	if sig == nil {
		return ""
	}
	return sig.RetailAction.Label
}

func labelOf(sig *mmd.WindowSignals) string {
	if sig == nil {
		return ""
	}
	return sig.Resume.Label
}

// ─────────────────────────── orkestrator ───────────────────────────

// RunExplorerScan menjalankan scan untuk satu request (single goroutine).
// all = seluruh baris harian, masterByTicker = metadata emiten.
func RunExplorerScan(all []DayRow, masterByTicker map[string]*MasterRecord, req ExplorerRequest) ExplorerResponse {
	byTicker := make(map[string][]DayRow, 320)
	order := make([]string, 0, 320)
	for i := range all {
		tk := all[i].Ticker
		if _, seen := byTicker[tk]; !seen {
			order = append(order, tk)
		}
		byTicker[tk] = append(byTicker[tk], all[i])
	}
	for tk := range byTicker {
		days := byTicker[tk]
		sort.SliceStable(days, func(i, j int) bool { return days[i].Date.Before(days[j].Date) })
		byTicker[tk] = days
	}

	rows := make([]ExplorerRow, 0, 64)
	note := ""

	if req.Category == "advanced" {
		c, ok := AdvancedCriterionByKey(req.Criteria)
		if !ok {
			return ExplorerResponse{Category: req.Category, Criteria: req.Criteria, Rows: []ExplorerRow{}, Note: "Kriteria Advanced tidak dikenal."}
		}
		if c.NeedsDaily || c.Key == "lonjakanTransaksiAkumulasi" {
			// Dua kriteria ini memakai rentang tanggal Explorer sebagai window.
			window := filterRange(byTicker, req.Lo, req.Hi)
			if c.Key == "konsistenAkumulasi" && len(distinctDates(window)) > 10 {
				return ExplorerResponse{Category: req.Category, Criteria: c.Key, Rows: []ExplorerRow{},
					Note: "Periode yang dipilih maksimal 10 hari untuk kriteria Konsisten Akumulasi."}
			}
			for _, tk := range orderOf(order, window) {
				days := window[tk]
				if len(days) == 0 {
					continue
				}
				var pass bool
				var mainSig *mmd.WindowSignals
				var hasil string
				if c.Key == "konsistenAkumulasi" {
					pass, mainSig, hasil = checkKonsistenAkumulasi(days)
				} else {
					pass, mainSig, hasil = checkLonjakanTransaksiAkumulasi(tk, days, byTicker[tk])
				}
				if !pass || mainSig == nil {
					continue
				}
				if !volumeBucketAdvanced(req.Bucket, &mainSig.AvgDailyValue) {
					continue
				}
				rows = append(rows, makeRow(tk, masterByTicker, mainSig, len(days), hasil))
			}
		} else {
			for _, tk := range order {
				days := byTicker[tk]
				if len(days) < c.N {
					continue
				}
				window := days[len(days)-c.N:]
				pass, mainSig, hasil := runFixedWindowPredicate(c.Key, tk, window)
				if !pass || mainSig == nil {
					continue
				}
				if !volumeBucketAdvanced(req.Bucket, &mainSig.AvgDailyValue) {
					continue
				}
				rows = append(rows, makeRow(tk, masterByTicker, mainSig, len(window), hasil))
				if len(rows) >= 400 {
					break
				}
			}
		}
	} else {
		// ── kategori Normal ──
		window := filterRange(byTicker, req.Lo, req.Hi)
		groups := accDistGroups
		if req.Criteria == "retailAction" {
			groups = buySellGroups
		}
		if req.Group == "" {
			note = "Pilih grup ACTION, bucket RATA-RATA TRANSAKSI HARIAN, dan PERGERAKAN HARGA."
			return ExplorerResponse{Category: "normal", Criteria: req.Criteria, Rows: []ExplorerRow{}, Note: note}
		}
		for _, tk := range orderOf(order, window) {
			days := window[tk]
			if len(days) == 0 {
				continue
			}
			w := windowSignals(days)
			if !w.ok || w.sig == nil {
				continue
			}
			var label string
			switch req.Criteria {
			case "resume", "bandarAction":
				label = w.sig.Resume.Label
			case "pengendaliAction":
				label = w.sig.PengendaliAction.Label
			case "retailAction":
				label = w.sig.RetailAction.Label
			default:
				label = w.sig.Resume.Label
			}
			if groupOf(label, groups) != req.Group {
				continue
			}
			if !volumeBucketNormal(req.Bucket, &w.sig.AvgDailyValue) {
				continue
			}
			if len(req.PriceMove) > 0 {
				okMove := false
				for _, pm := range req.PriceMove {
					if priceMoveOK(pm, w.sig.PriceChange) {
						okMove = true
						break
					}
				}
				if !okMove {
					continue
				}
			}
			sig := *w.sig
			sig.Resume = mmd.Badge{Label: label, Cls: labelCls(label, w.sig)}
			rows = append(rows, makeRow(tk, masterByTicker, &sig, len(days), ""))
		}
	}

	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].AvgDailyValue != rows[j].AvgDailyValue {
			return rows[i].AvgDailyValue > rows[j].AvgDailyValue
		}
		return rows[i].Ticker < rows[j].Ticker
	})

	return ExplorerResponse{
		Category: req.Category,
		Criteria: req.Criteria,
		Total:    len(rows),
		Rows:     rows,
		Note:     note,
		Lo:       isoPtr(req.Lo),
		Hi:       isoPtr(req.Hi),
	}
}

func labelCls(label string, sig *mmd.WindowSignals) string {
	switch label {
	case sig.Resume.Label:
		return sig.Resume.Cls
	case sig.RetailAction.Label:
		return sig.RetailAction.Cls
	case sig.PengendaliAction.Label:
		return sig.PengendaliAction.Cls
	}
	return "undetected"
}

func makeRow(tk string, masters map[string]*MasterRecord, sig *mmd.WindowSignals, days int, hasil string) ExplorerRow {
	row := ExplorerRow{
		Ticker:        tk,
		PriceChange:   sig.PriceChange,
		AvgDailyValue: sig.AvgDailyValue,
		LastClose:     sig.LastClose,
		Result:        badgeOf(sig),
		Days:          days,
		Hasil:         hasil,
	}
	if m := masters[tk]; m != nil {
		if m.CompanyName != nil {
			row.CompanyName = *m.CompanyName
		}
		if m.ListingDate != nil {
			s := FormatDateISO(*m.ListingDate)
			row.ListingDate = &s
		}
	}
	row.Detail = fmt.Sprintf("Chg %+.2f%% | Avg %.1f M | %d hari", sig.PriceChange, sig.AvgDailyValue/1e9, days)
	return row
}

func isoPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := FormatDateISO(*t)
	return &s
}

func filterRange(byTicker map[string][]DayRow, lo, hi *time.Time) map[string][]DayRow {
	out := make(map[string][]DayRow, len(byTicker))
	for tk, days := range byTicker {
		keep := make([]DayRow, 0, len(days))
		for i := range days {
			d := days[i].Date
			if lo != nil && d.Before(*lo) {
				continue
			}
			if hi != nil && d.After(*hi) {
				continue
			}
			keep = append(keep, days[i])
		}
		if len(keep) > 0 {
			out[tk] = keep
		}
	}
	return out
}

func distinctDates(window map[string][]DayRow) []string {
	set := make(map[string]struct{}, 16)
	for _, days := range window {
		for i := range days {
			set[FormatDateISO(days[i].Date)] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func orderOf(order []string, window map[string][]DayRow) []string {
	out := make([]string, 0, len(window))
	for _, tk := range order {
		if _, ok := window[tk]; ok {
			out = append(out, tk)
		}
	}
	// ticker di window yang tidak ada di order (tidak mungkin, tapi aman).
	if len(out) != len(window) {
		for tk := range window {
			found := false
			for _, o := range out {
				if o == tk {
					found = true
					break
				}
			}
			if !found {
				out = append(out, tk)
			}
		}
	}
	return out
}

// ─────────────────────────── predikat 1 & 2 ───────────────────────────

func checkKonsistenAkumulasi(days []DayRow) (bool, *mmd.WindowSignals, string) {
	combined := windowSignals(days)
	if !combined.ok || combined.sig == nil {
		return false, nil, ""
	}
	if !contains(advAccGroup, combined.sig.Resume.Label) {
		return false, nil, ""
	}
	bigMassive, accCount, lowBucket, total := 0, 0, 0, 0
	for i := range days {
		d := windowSignals(days[i : i+1])
		if !d.ok || d.sig == nil || d.sig.Resume.Label == "" {
			continue
		}
		total++
		if contains(advBigMassiveAcc, d.sig.Resume.Label) {
			bigMassive++
		}
		if contains(advAccGroup, d.sig.Resume.Label) {
			accCount++
		}
		if contains(advLowBucket, d.sig.Resume.Label) {
			lowBucket++
		}
	}
	if total == 0 {
		return false, nil, ""
	}
	pctBM := float64(bigMassive) / float64(total) * 100
	pctAcc := float64(accCount) / float64(total) * 100
	pctLow := float64(lowBucket) / float64(total) * 100
	pass := pctBM >= 50 && pctAcc >= 80 && pctLow <= 20
	hasil := fmt.Sprintf("BM %.0f%% · Acc %.0f%% · Low %.0f%%", pctBM, pctAcc, pctLow)
	return pass, combined.sig, hasil
}

func checkLonjakanTransaksiAkumulasi(tk string, window []DayRow, allTicker []DayRow) (bool, *mmd.WindowSignals, string) {
	w := windowSignals(window)
	if !w.ok || w.sig == nil {
		return false, nil, ""
	}
	if !contains(advBigMassiveAcc, w.sig.Resume.Label) {
		return false, nil, ""
	}
	if w.sig.AvgDailyValue < 2e9 {
		return false, nil, ""
	}
	if len(window) == 0 {
		return false, nil, ""
	}
	earliest := window[0].Date
	prior := make([]DayRow, 0, len(allTicker))
	for i := range allTicker {
		if allTicker[i].Date.Before(earliest) {
			prior = append(prior, allTicker[i])
		}
	}
	n := len(window)
	if len(prior) < n {
		return false, nil, ""
	}
	compare := prior[len(prior)-n:]
	cw := windowSignals(compare)
	if !cw.ok || cw.sig == nil || cw.sig.AvgDailyValue <= 0 {
		return false, nil, ""
	}
	pass := w.sig.AvgDailyValue >= cw.sig.AvgDailyValue*2
	hasil := fmt.Sprintf("Avg %.1f M vs %.1f M", w.sig.AvgDailyValue/1e9, cw.sig.AvgDailyValue/1e9)
	return pass, w.sig, hasil
}

// ─────────────────────────── predikat fixed-window ───────────────────────────

func runFixedWindowPredicate(key, tk string, days []DayRow) (bool, *mmd.WindowSignals, string) {
	switch key {
	case "bandarAkumulasi":
		return checkBandarAkumulasi(tk, days)
	case "turunDistribusiRitelBawah":
		return checkTurunDistribusiRitelBawah(tk, days)
	case "sidewaysAkumulasi":
		return checkSidewaysAkumulasi(tk, days, 5)
	case "sidewaysAkumulasi10":
		return checkSidewaysAkumulasi(tk, days, 10)
	case "hargaTurunDistribusiReboundAcc":
		return checkHargaTurunDistribusiReboundAcc(tk, days)
	case "hargaTerbangAkumulasiBesar":
		return checkHargaTerbangAkumulasiBesar(tk, days)
	case "hargaSidewaysLamaNaikMassiveAcc":
		return checkHargaSidewaysLamaNaikMassiveAcc(tk, days)
	case "akumulasiPertamaDalam10Hari":
		return checkAkumulasiPertamaDalam10Hari(tk, days)
	case "hargaReversalAkumulasi":
		return checkHargaReversalAkumulasi(tk, days)
	}
	return false, nil, ""
}

// (3) Mark Down Setelah Periode Akumulasi — window 10/7/3.
func checkBandarAkumulasi(tk string, days10 []DayRow) (bool, *mmd.WindowSignals, string) {
	if len(days10) < 10 {
		return false, nil, ""
	}
	a10 := windowSignals(days10)
	a7 := windowSignals(days10[0:7])
	a3 := windowSignals(days10[7:10])
	if !a10.ok || !a7.ok || !a3.ok || a10.sig == nil || a7.sig == nil || a3.sig == nil {
		return false, nil, ""
	}
	if !contains(bandarAkumulasiResumeOK10, a10.sig.Resume.Label) {
		return false, nil, ""
	}
	if !(a10.sig.PriceChange > 1) {
		return false, nil, ""
	}
	close, ok := closesOf(days10)
	if !ok {
		return false, nil, ""
	}
	hari8Turun := close[7] < close[6]
	hari9Turun := close[8] < close[7]
	hari10Turun := close[9] < close[8]
	if !((hari8Turun || hari9Turun) && hari10Turun) {
		return false, nil, ""
	}
	roc3 := roc(close[7], close[9])
	if !(roc3 < -2.5) {
		return false, nil, ""
	}
	if a3.sig.Resume.Label == "Massive Dist" {
		return false, nil, ""
	}
	if !(a7.sig.PriceChange >= 5) {
		return false, nil, ""
	}
	if !contains(bandarAkumulasiResumeOK7, a7.sig.Resume.Label) {
		return false, nil, ""
	}
	hasil := fmt.Sprintf("R10 %s · R7 %s · ROC3 %.1f%%", a10.sig.Resume.Label, a7.sig.Resume.Label, roc3)
	return true, a10.sig, hasil
}

// (4) Turun & Distribusi - Ritel CL di Harga Bawah — window 10/7/3.
func checkTurunDistribusiRitelBawah(tk string, days10 []DayRow) (bool, *mmd.WindowSignals, string) {
	if len(days10) < 10 {
		return false, nil, ""
	}
	a10 := windowSignals(days10)
	a7 := windowSignals(days10[0:7])
	a3 := windowSignals(days10[7:10])
	if !a10.ok || !a7.ok || !a3.ok || a10.sig == nil || a7.sig == nil || a3.sig == nil {
		return false, nil, ""
	}
	if !(a10.sig.PriceChange <= -5) {
		return false, nil, ""
	}
	if !(a7.sig.PriceChange <= -7) {
		return false, nil, ""
	}
	if !contains(turunDistResumeOK7, a7.sig.Resume.Label) {
		return false, nil, ""
	}
	if !(a3.sig.PriceChange < 2) {
		return false, nil, ""
	}
	if !contains(turunDistRetailOK3, a3.sig.RetailAction.Label) {
		return false, nil, ""
	}
	hasil := fmt.Sprintf("R7 %s · Retail3 %s", a7.sig.Resume.Label, a3.sig.RetailAction.Label)
	return true, a10.sig, hasil
}

// (5)/(6) Sideways N hari disertai Akumulasi.
func checkSidewaysAkumulasi(tk string, days []DayRow, n int) (bool, *mmd.WindowSignals, string) {
	if len(days) < n {
		return false, nil, ""
	}
	close, ok := closesOf(days)
	if !ok {
		return false, nil, ""
	}
	rocN := roc(close[0], close[n-1])
	roc2 := roc(close[n-2], close[n-1])
	b1, b2, b3 := 2.0, 3.0, 3.0
	if n == 10 {
		b1, b2, b3 = 2.5, 3.75, 3.75
	}
	if !(rocN >= -b1 && rocN <= b1) {
		return false, nil, ""
	}
	if !(roc2 > -b2 && roc2 < b2) {
		return false, nil, ""
	}
	for i := 1; i < len(close); i++ {
		move := roc(close[i-1], close[i])
		if move > b3 || move < -b3 {
			return false, nil, ""
		}
	}
	aN := windowSignals(days)
	if !aN.ok || aN.sig == nil {
		return false, nil, ""
	}
	if !contains(sidewaysAccResumeOK5, aN.sig.Resume.Label) {
		return false, nil, ""
	}
	a1 := windowSignals(days[len(days)-1:])
	if !a1.ok || a1.sig == nil || a1.sig.Resume.Label == "Massive Dist" {
		return false, nil, ""
	}
	hasil := fmt.Sprintf("ROC%d %.2f%% · %s", n, rocN, aN.sig.Resume.Label)
	return true, aN.sig, hasil
}

// (7) Harga Turun & Distribusi, 2 Hari Terakhir Rebound + Acc — window 8/1/1.
func checkHargaTurunDistribusiReboundAcc(tk string, days10 []DayRow) (bool, *mmd.WindowSignals, string) {
	if len(days10) < 10 {
		return false, nil, ""
	}
	close, ok := closesOf(days10)
	if !ok {
		return false, nil, ""
	}
	a8 := windowSignals(days10[0:8])
	a9 := windowSignals(days10[8:9])
	a10 := windowSignals(days10[9:10])
	if !a8.ok || !a9.ok || !a10.ok || a8.sig == nil || a9.sig == nil || a10.sig == nil {
		return false, nil, ""
	}
	roc10 := roc(close[0], close[9])
	if !(roc10 < -7) {
		return false, nil, ""
	}
	roc5 := roc(close[5], close[9])
	if !(roc5 < -3) {
		return false, nil, ""
	}
	turunCount := 0
	for i := 1; i < 8; i++ {
		if close[i] < close[i-1] {
			turunCount++
		}
	}
	if !(turunCount > 4) {
		return false, nil, ""
	}
	if contains(hargaTurunDistExcludeAcc, a8.sig.Resume.Label) {
		return false, nil, ""
	}
	cond1 := contains(hargaTurunAccNormalUp, a9.sig.Resume.Label) && contains(hargaTurunAccNormalUp, a10.sig.Resume.Label)
	cond2 := a10.sig.Resume.Label == "Massive Acc"
	if !(cond1 || cond2) {
		return false, nil, ""
	}
	roc3 := roc(close[7], close[9])
	if !(roc3 > 0 && roc3 <= 5) {
		return false, nil, ""
	}
	roc1 := roc(close[8], close[9])
	if !(roc1 <= 5) {
		return false, nil, ""
	}
	hasil := fmt.Sprintf("D9 %s · D10 %s · Rebound %.2f%%", a9.sig.Resume.Label, a10.sig.Resume.Label, roc3)
	return true, a8.sig, hasil
}

// (8) Harga Terbang disertai Akumulasi Besar — uji N=1,2,3.
func checkHargaTerbangAkumulasiBesar(tk string, days10 []DayRow) (bool, *mmd.WindowSignals, string) {
	if len(days10) < 10 {
		return false, nil, ""
	}
	type cfg struct {
		n     int
		daysN []DayRow
		days7 []DayRow
	}
	configs := []cfg{
		{n: 1, daysN: days10[9:10], days7: days10[2:9]},
		{n: 2, daysN: days10[8:10], days7: days10[1:8]},
		{n: 3, daysN: days10[7:10], days7: days10[0:7]},
	}
	for _, c := range configs {
		aN := windowSignals(c.daysN)
		a7 := windowSignals(c.days7)
		if !aN.ok || !a7.ok || aN.sig == nil || a7.sig == nil {
			continue
		}
		if !contains(htabAccBigMassive, aN.sig.Resume.Label) {
			continue
		}
		if contains(htabExcludeHeavyDist, a7.sig.Resume.Label) {
			continue
		}
		if !(aN.sig.PriceChange >= 5*float64(c.n)) {
			continue
		}
		if !(a7.sig.PriceChange >= -5 && a7.sig.PriceChange <= 5) {
			continue
		}
		c7, ok := closesOf(c.days7)
		if !ok {
			continue
		}
		okDaily := true
		for i := 1; i < len(c7); i++ {
			move := roc(c7[i-1], c7[i])
			if move > 2 || move < -2 {
				okDaily = false
				break
			}
		}
		if !okDaily {
			continue
		}
		hasil := fmt.Sprintf("N=%d · ROC %.1f%% · %s", c.n, aN.sig.PriceChange, aN.sig.Resume.Label)
		return true, aN.sig, hasil
	}
	return false, nil, ""
}

// (9) Harga Sideways Lama, Hari Ini Naik Disertai Massive Accumulation — window 10+1.
func checkHargaSidewaysLamaNaikMassiveAcc(tk string, days11 []DayRow) (bool, *mmd.WindowSignals, string) {
	if len(days11) < 11 {
		return false, nil, ""
	}
	days10 := days11[0:10]
	maxHigh, minLow := math.Inf(-1), math.Inf(1)
	for i := range days10 {
		if days10[i].High == nil || days10[i].Low == nil {
			return false, nil, ""
		}
		if *days10[i].High > maxHigh {
			maxHigh = *days10[i].High
		}
		if *days10[i].Low < minLow {
			minLow = *days10[i].Low
		}
	}
	if minLow <= 0 {
		return false, nil, ""
	}
	volatility := ((maxHigh - minLow) / minLow) * 100
	if !(volatility <= 3) {
		return false, nil, ""
	}
	a10 := windowSignals(days10)
	a1 := windowSignals(days11[10:11])
	if !a10.ok || !a1.ok || a10.sig == nil || a1.sig == nil {
		return false, nil, ""
	}
	if contains(hargaSidewaysLamaExcludeDist, a10.sig.Resume.Label) {
		return false, nil, ""
	}
	if a1.sig.Resume.Label != "Massive Acc" {
		return false, nil, ""
	}
	if days11[9].Close == nil || days11[10].Close == nil {
		return false, nil, ""
	}
	dailyChange := roc(*days11[9].Close, *days11[10].Close)
	if !(dailyChange > 2.5) {
		return false, nil, ""
	}
	hasil := fmt.Sprintf("Range %.2f%% · D11 Massive Acc · +%.2f%%", volatility, dailyChange)
	return true, a1.sig, hasil
}

// (10) Akumulasi Pertama dalam 10 Hari Terakhir.
func checkAkumulasiPertamaDalam10Hari(tk string, days10 []DayRow) (bool, *mmd.WindowSignals, string) {
	if len(days10) < 10 {
		return false, nil, ""
	}
	for i := 0; i < 9; i++ {
		d := windowSignals(days10[i : i+1])
		if !d.ok || d.sig == nil {
			return false, nil, ""
		}
		if contains(akumulasiPertamaAccLabels, d.sig.Resume.Label) {
			return false, nil, ""
		}
	}
	a9 := windowSignals(days10[0:9])
	a10 := windowSignals(days10[9:10])
	if !a9.ok || !a10.ok || a9.sig == nil || a10.sig == nil {
		return false, nil, ""
	}
	if contains(akumulasiPertamaAccLabels, a9.sig.Resume.Label) {
		return false, nil, ""
	}
	if !contains(akumulasiPertamaAccLabels, a10.sig.Resume.Label) {
		return false, nil, ""
	}
	if a10.sig.AvgDailyValue/1e9 <= 5 {
		return false, nil, ""
	}
	hasil := fmt.Sprintf("D10 %s · Avg %.1f M", a10.sig.Resume.Label, a10.sig.AvgDailyValue/1e9)
	return true, a10.sig, hasil
}

// (11) Harga Reversal disertai Akumulasi — window 7/1/1/1.
func checkHargaReversalAkumulasi(tk string, days10 []DayRow) (bool, *mmd.WindowSignals, string) {
	if len(days10) < 10 {
		return false, nil, ""
	}
	close, ok := closesOf(days10)
	if !ok {
		return false, nil, ""
	}
	a7 := windowSignals(days10[0:7])
	a8 := windowSignals(days10[7:8])
	a9 := windowSignals(days10[8:9])
	a10 := windowSignals(days10[9:10])
	if !a7.ok || !a8.ok || !a9.ok || !a10.ok || a7.sig == nil || a8.sig == nil || a9.sig == nil || a10.sig == nil {
		return false, nil, ""
	}
	if !(a7.sig.PriceChange <= -7) {
		return false, nil, ""
	}
	if !(close[5] < close[4]) || !(close[6] < close[5]) {
		return false, nil, ""
	}
	if !contains(hargaReversalDistTiers, a7.sig.Resume.Label) {
		return false, nil, ""
	}
	roc3 := roc(close[7], close[9])
	if !(roc3 >= 1.5) {
		return false, nil, ""
	}
	day8Roc := roc(close[6], close[7])
	day9Roc := roc(close[7], close[8])
	day8Ok := day8Roc > 1 && contains(hargaReversalAccTiers, a8.sig.Resume.Label)
	day9Ok := day9Roc > 1 && contains(hargaReversalAccTiers, a9.sig.Resume.Label)
	if !(day8Ok || day9Ok) {
		return false, nil, ""
	}
	day10Roc := roc(close[8], close[9])
	if !(day10Roc > 1) {
		return false, nil, ""
	}
	if !contains(hargaReversalAccTiers, a10.sig.Resume.Label) {
		return false, nil, ""
	}
	hasil := fmt.Sprintf("D8 %s · D9 %s · D10 %s · +%.1f%%", a8.sig.Resume.Label, a9.sig.Resume.Label, a10.sig.Resume.Label, roc3)
	return true, a10.sig, hasil
}

// NormalizeExplorerCategory memetakan alias kategori ke nilai kanonik.
func NormalizeExplorerCategory(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "normal", "advanced", "bigplayer":
		if s == "bigplayer" {
			return "bigPlayer"
		}
		return s
	}
	return "normal"
}