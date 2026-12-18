package scan

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// at returns x[n+i] with Python negative-index semantics; NaN when out of range.
func at(x []float64, i int) float64 {
	n := len(x)
	idx := i
	if i < 0 {
		idx = n + i
	}
	if idx < 0 || idx >= n {
		return nan
	}
	return x[idx]
}

// sliceTail returns x[a:b] with Python negative semantics, clamped like pandas.
func sliceTail(x []float64, a, b int) []float64 {
	n := len(x)
	ia, ib := a, b
	if a < 0 {
		ia = n + a
	}
	if b < 0 {
		ib = n + b
	}
	if ia < 0 {
		ia = 0
	}
	if ib > n {
		ib = n
	}
	if ia >= ib {
		return nil
	}
	return x[ia:ib]
}

func maxSlice(x []float64) float64 {
	out := nan
	for _, v := range x {
		if isNaN(v) {
			continue
		}
		if isNaN(out) || v > out {
			out = v
		}
	}
	return out
}

func minSlice(x []float64) float64 {
	out := nan
	for _, v := range x {
		if isNaN(v) {
			continue
		}
		if isNaN(out) || v < out {
			out = v
		}
	}
	return out
}

func meanSlice(x []float64) float64 {
	if len(x) == 0 {
		return nan
	}
	var s float64
	for _, v := range x {
		s += v
	}
	return s / float64(len(x))
}

// WyckoffPhase ports scanner.wyckoff_phase. Python receives c=CMF series and
// o=OBV series from compute_signal_v1, so the only series it actually reads are
// the OHLCV columns plus obv for ob_rising.
func WyckoffPhase(s *Series, obv []float64) (string, string, int) {
	c, v := s.Closes(), s.Volumes()
	n := len(c)
	if n == 0 {
		return "UNKNOWN", "Indeterminate", 25
	}
	seg := n / 4
	if seg < 5 {
		seg = 5
	}
	trNum := meanSlice(sliceTail(c, -seg, n)) - meanSlice(sliceTail(c, 0, seg))
	trDen := meanSlice(sliceTail(c, 0, seg)) + 1e-9
	tr := trNum / trDen

	k40 := 40
	if n-1 < k40 {
		k40 = n - 1
	}
	trRecent := (at(c, -1) - at(c, -k40)) / (at(c, -k40) + 1e-9)
	t20 := sliceTail(c, -20, n)
	r20 := (maxSlice(t20) - minSlice(t20)) / (meanSlice(t20) + 1e-9)
	volMa20 := at(rollingMean(v, 20), -1)
	volRatio := tailMax(v, 5) / (volMa20 + 1)
	volClimax := volRatio >= 2.5
	k10 := 10
	if n-1 < k10 {
		k10 = n - 1
	}
	obRising := at(obv, -1) > at(obv, -k10)
	priceSpan := maxSlice(t20) - minSlice(t20)
	pricePos := (at(c, -1) - minSlice(t20)) / (priceSpan + 1e-9)

	// Phase A: stopping action / selling climax
	if (tr < -0.06 || trRecent < -0.10) && volClimax && pricePos < 0.35 {
		return "A", "Selling Climax", minIntF(90, 60+int(math.Abs(tr)*200))
	}
	// Phase E: markup
	if tr > 0.10 && obRising && pricePos > 0.70 {
		return "E", "Markup", minIntF(88, 55+int(tr*100))
	}
	// Phase D: sign of strength
	if tr > 0.03 && obRising && volRatio >= 1.5 && pricePos > 0.60 {
		return "D", "Sign of Strength", minIntF(85, 50+int(tr*100))
	}
	// Phase C: spring
	pMin20, pMin10 := tailMin(c, 20), tailMin(c, 10)
	broke := pMin10 <= pMin20*1.002
	recov := at(c, -1) > tailMin(c, 5)*1.015
	lookback := 75
	if n < lookback {
		lookback = n
	}
	vLb := sliceTail(v, -lookback, n)
	vMaLb := rollingMean(vLb, 20)
	volHist := make([]float64, len(vLb))
	for i := range vLb {
		if isNaN(vMaLb[i]) || vMaLb[i] == 0 {
			volHist[i] = 0
		} else {
			volHist[i] = vLb[i] / vMaLb[i]
		}
	}
	anyClimax := false
	for _, x := range volHist {
		if x >= 2.5 {
			anyClimax = true
			break
		}
	}
	pLb := sliceTail(c, -lookback, n)
	hadA := anyClimax && len(pLb) > 0 && (pLb[0]-minSlice(pLb))/(pLb[0]+1) > 0.06
	if broke && recov && volClimax && tr < 0.05 && r20 < 0.15 && hadA {
		return "C", "Spring ⭐", minIntF(85, 50+int(volRatio*8))
	}
	// Phase B: building cause
	if r20 < 0.12 && math.Abs(trRecent) < 0.08 {
		return "B", "Building Cause", minIntF(68, 35+int((0.12-r20)*200))
	}
	return "UNKNOWN", "Indeterminate", 25
}

func minIntF(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// DetectVCPGrade ports scanner.detect_vcp_grade.
func DetectVCPGrade(s *Series) string {
	c, h, l, v := s.Closes(), s.Highs(), s.Lows(), s.Volumes()
	n := len(c)
	if n < 60 {
		return "NONE"
	}
	lp := at(c, -1)
	ma50 := lp
	if m := at(rollingMean(c, 50), -1); !isNaN(m) {
		ma50 = m
	}
	ma150 := lp
	if n >= 150 {
		if m := at(rollingMean(c, 150), -1); !isNaN(m) {
			ma150 = m
		}
	}
	var ma200 float64
	var trendAligned, stage2 bool
	switch {
	case n >= 200:
		ma200Series := rollingMean(c, 200)
		ma200 = at(ma200Series, -1)
		ma200_20ago := at(ma200Series, -20)
		if isNaN(ma200_20ago) {
			ma200_20ago = ma200
		}
		ma200Rising := ma200 >= ma200_20ago*0.995
		trendAligned = lp > ma50 && ma50 > ma150 && ma150 > ma200 && ma200Rising
		stage2 = lp > ma200 && ma200Rising
	case n >= 150:
		ma200 = ma150
		trendAligned = lp > ma50 && ma50 > ma150
		stage2 = lp > ma150
	default:
		ma200 = ma50
		trendAligned = lp > ma50
		stage2 = lp > ma50
	}
	tscore := 0
	if lp > ma50 {
		tscore++
	}
	if lp > ma150 {
		tscore++
	}
	if lp > ma200 {
		tscore++
	}
	r15 := (tailMax(h, 15) - tailMin(l, 15)) / lp * 100
	r30 := r15 * 2
	if n >= 45 {
		r30 = (maxSlice(sliceTail(h, -45, -15)) - minSlice(sliceTail(l, -45, -15))) / lp * 100
	}
	r60 := r30 * 1.5
	if n >= 90 {
		r60 = (maxSlice(sliceTail(h, -90, -45)) - minSlice(sliceTail(l, -90, -45))) / lp * 100
	}
	contracting := r15 < r30*0.75 && r30 < r60*0.85
	volDry := tailMean(v, 10) < tailMean(v, 30)*0.75
	tight := r15 < 8.0

	if trendAligned && contracting && volDry && tight && tscore == 3 {
		return "A"
	}
	if stage2 && contracting && volDry && tscore >= 2 {
		return "B"
	}
	if stage2 && (contracting || volDry) && tight && tscore >= 2 {
		return "C"
	}
	if lp > ma50 && contracting && tscore >= 2 {
		return "C"
	}
	return "NONE"
}

// IsGorengPump ports scanner.is_goreng_pump.
func IsGorengPump(s *Series) (bool, string) {
	c, v := s.Closes(), s.Volumes()
	n := len(c)
	if n < 5 {
		return false, ""
	}
	lp := at(c, -1)
	k := 4
	if n-1 < k {
		k = n - 1
	}
	p3ago := at(c, -k)
	ret3 := (lp - p3ago) / (p3ago + 1e-9) * 100
	var volMa float64
	if n >= 20 {
		volMa = at(rollingMean(v, 20), -1)
	} else {
		volMa = meanSlice(v)
	}
	vr := at(v, -1) / (volMa + 1)
	if ret3 > 15.0 && vr > 2.5 {
		return true, fmt.Sprintf("Pump: +%.1f%% dalam 3 hari, volume %.1fx", ret3, vr)
	}
	if vr > 5.0 && ret3 > 10.0 {
		return true, fmt.Sprintf("Volume spike ekstrem %.1fx tanpa akumulasi bertahap", vr)
	}
	return false, ""
}

// idxTickSize is scanner._idx_tick_size.
func idxTickSize(price float64) float64 {
	switch {
	case price < 200:
		return 1
	case price < 500:
		return 2
	case price < 2000:
		return 5
	case price < 5000:
		return 10
	default:
		return 25
	}
}

// sectorIndexMap mirrors SECTOR_INDEX_MAP in scanner.py.
var sectorIndexMap = []struct{ key, code string }{
	{"NON-PRIMER", "IDXCYCLIC"},
	{"CYCLICAL", "IDXCYCLIC"},
	{"PRIMER", "IDXNONCYC"},
	{"NON-CYCLICAL", "IDXNONCYC"},
	{"CONSUMER", "IDXNONCYC"},
	{"BARANG BAKU", "IDXBASIC"},
	{"BASIC MATERIALS", "IDXBASIC"},
	{"KEUANGAN", "IDXFINANCE"},
	{"FINANCIALS", "IDXFINANCE"},
	{"KESEHATAN", "IDXHEALTH"},
	{"HEALTH CARE", "IDXHEALTH"},
	{"PERINDUSTRIAN", "IDXINDUST"},
	{"INDUSTRI", "IDXINDUST"},
	{"INDUSTRIALS", "IDXINDUST"},
	{"PROPERTI", "IDXPROPERT"},
	{"REAL ESTATE", "IDXPROPERT"},
	{"INFRASTRUKTUR", "IDXINFRA"},
	{"INFRASTRUCTURE", "IDXINFRA"},
	{"TRANSPORTASI", "IDXTRANS"},
	{"TRANSPORTATION", "IDXTRANS"},
	{"TEKNOLOGI", "IDXTECHNO"},
	{"TECHNOLOGY", "IDXTECHNO"},
	{"ENERGI", "IDXENERGY"},
	{"ENERGY", "IDXENERGY"},
}

// SectorScore ports scanner.get_sector_score.
func SectorScore(tickerSector string, sectorIndices map[string]*Series, ihsg *Series) (int, string) {
	if tickerSector == "" || len(sectorIndices) == 0 {
		return 50, "No Sector Data"
	}
	upper := strings.ToUpper(tickerSector)
	code := ""
	for _, m := range sectorIndexMap {
		if strings.Contains(upper, m.key) {
			code = m.code
			break
		}
	}
	if code == "" {
		return 50, "Index Not Found"
	}
	sec, ok := sectorIndices[code]
	if !ok {
		return 50, "Index Not Found"
	}
	cSec := sec.Closes()
	nSec := len(cSec)
	if nSec < 50 {
		return 50, fmt.Sprintf("%s Data < 50 bar", code)
	}
	lpSec := at(cSec, -1)
	ma50Sec := at(rollingMean(cSec, 50), -1)
	ma20Sec := at(rollingMean(cSec, 20), -1)
	ma20Prev := ma20Sec
	if nSec >= 25 {
		ma20Prev = at(rollingMean(cSec, 20), -5)
	}
	trendScore := 50.0
	if lpSec > ma50Sec {
		trendScore += 25
	} else {
		trendScore -= 25
	}
	if ma20Sec > ma20Prev {
		trendScore += 25
	} else {
		trendScore -= 25
	}
	trendScore = clipf(trendScore, 0, 100)

	rsSecScore := 50.0
	if ihsg != nil && len(ihsg.Bars) >= 25 {
		cIhsg := ihsg.Closes()
		k := 20
		if nSec-1 < k {
			k = nSec - 1
		}
		secP20 := at(cSec, -k)
		secRet20 := (lpSec/(secP20+1e-9) - 1) * 100
		ihsgNow := at(cIhsg, -1)
		ki := 20
		if len(cIhsg)-1 < ki {
			ki = len(cIhsg) - 1
		}
		ihsgP20 := at(cIhsg, -ki)
		ihsgRet20 := (ihsgNow/(ihsgP20+1e-9) - 1) * 100
		diffRet := secRet20 - ihsgRet20
		rsSecScore = clipf(50+(diffRet*5), 10, 90)
	}
	k5 := 5
	if nSec-1 < k5 {
		k5 = nSec - 1
	}
	k20 := 20
	if nSec-1 < k20 {
		k20 = nSec - 1
	}
	ret5 := (lpSec/at(cSec, -k5) - 1) * 100
	ret20 := (lpSec/at(cSec, -k20) - 1) * 100
	accelDiff := ret5 - (ret20 / 4.0)
	accelScore := clipf(50+(accelDiff*6), 10, 90)
	composite := int(clipf(math.RoundToEven(trendScore*0.40+rsSecScore*0.30+accelScore*0.30), 0, 100))
	var note string
	switch {
	case composite >= 65:
		note = fmt.Sprintf("Sektor Bullish (%s %d)", code, composite)
	case composite <= 35:
		note = fmt.Sprintf("Sektor Bearish (%s %d)", code, composite)
	default:
		note = fmt.Sprintf("Sektor Netral (%s %d)", code, composite)
	}
	return composite, note
}

// FundCheck ports scanner.quick_fundamental_check.
func FundCheck(f *FundEntry) (bool, int, string) {
	if f == nil {
		return true, 0, "No Fund Data"
	}
	per, der := f.PER, f.DER
	fails := 0
	var notes []string
	if per > 60 {
		fails++
		notes = append(notes, fmt.Sprintf("PE tinggi (%.0fx)", per))
	}
	if per < 0 {
		fails += 2
		notes = append(notes, "Rugi (PE negatif)")
	}
	if der > 5.0 {
		fails++
		notes = append(notes, fmt.Sprintf("DER %.1fx", der))
	}
	penalty := fails * 7
	if penalty > 15 {
		penalty = 15
	}
	note := "OK"
	if len(notes) > 0 {
		note = strings.Join(notes, " · ")
	}
	return fails <= 1, penalty, note
}

// SmartMoneyScore ports scanner.get_smart_money_score.
func SmartMoneyScore(b *BrokerEntry, a *AnalyticsEntry) (int, string) {
	sm := 50.0
	var notes []string
	if b != nil {
		sig := b.Signal
		if sig == "" {
			sig = "NEUTRAL"
		}
		fnet, totalVal := b.FNet, b.TotalVal
		pers5d := b.Persistence5d
		switch sig {
		case "STRONG_ACCUMULATION":
			sm += 25
			notes = append(notes, "Bandar Akumulasi Kuat 🔥")
		case "ACCUMULATION", "NET_BUY":
			sm += 15
			notes = append(notes, "Bandar Akumulasi")
		case "STRONG_DISTRIBUTION":
			sm -= 25
			notes = append(notes, "Bandar Distribusi 💀")
		case "DISTRIBUTION", "NET_SELL":
			sm -= 15
			notes = append(notes, "Bandar Distribusi")
		}
		if totalVal > 0 {
			fnetPct := fnet / totalVal * 100
			if fnetPct > 1.5 {
				sm += 10
				notes = append(notes, fmt.Sprintf("Asing Buy %.1f%%", fnetPct))
			} else if fnetPct < -1.5 {
				sm -= 10
				notes = append(notes, fmt.Sprintf("Asing Sell %.1f%%", fnetPct))
			}
		}
		if pers5d >= 0.8 {
			sm += 15
			notes = append(notes, "Asing Konsisten 5H")
		} else if pers5d <= 0.2 && b.CumVal5d > 0 && (b.CumFNet5d/b.CumVal5d) < -0.05 {
			sm -= 15
			notes = append(notes, "Asing Keluar 5H Berturut")
		}
	}
	if a != nil {
		if a.ForeignZScore > 2.0 {
			sm += 15
			notes = append(notes, fmt.Sprintf("Foreign Anomaly Buy Z:%.1f", a.ForeignZScore))
		} else if a.ForeignZScore < -2.0 {
			sm -= 15
			notes = append(notes, fmt.Sprintf("Foreign Anomaly Dump Z:%.1f", a.ForeignZScore))
		}
	}
	final := int(clipf(math.RoundToEven(sm), 0, 100))
	note := "Netral"
	if len(notes) > 0 {
		note = strings.Join(notes, " · ")
	}
	return final, note
}

// CalcRS ports scanner.calc_rs (date-aligned 20 trading-day relative strength).
func CalcRS(s *Series, ihsg *Series) (int, string, float64) {
	if ihsg == nil || s == nil {
		return 50, "—", 100
	}
	// Inner-join on date, keep last per date, ascending.
	im := map[string]float64{}
	var ihsgDates []string
	for _, b := range ihsg.Bars {
		d := b.Date.Format("2006-01-02")
		if _, ok := im[d]; !ok {
			ihsgDates = append(ihsgDates, d)
		}
		im[d] = b.Close
	}
	type pair struct{ stock, ihsg float64 }
	var merged []pair
	seen := map[string]bool{}
	for _, b := range s.Bars {
		d := b.Date.Format("2006-01-02")
		if seen[d] {
			continue
		}
		if v, ok := im[d]; ok {
			seen[d] = true
			merged = append(merged, pair{b.Close, v})
		}
	}
	if len(merged) < 25 {
		return 50, "—", 100
	}
	baseIdx := 0
	if len(merged) >= 21 {
		baseIdx = len(merged) - 21
	}
	stockBase := merged[baseIdx].stock
	ihsgBase := merged[baseIdx].ihsg
	if stockBase <= 0 || ihsgBase <= 0 {
		return 50, "—", 100
	}
	lastP := merged[len(merged)-1]
	sr := (lastP.stock/stockBase - 1) * 100
	ir := (lastP.ihsg/ihsgBase - 1) * 100
	rs20 := (1 + sr/100) / (1 + ir/100 + 1e-9) * 100
	score := 50.0 + clipf((rs20-100)*1.5, -20, 20)
	scoreI := int(clipf(math.RoundToEven(score), 0, 100))
	interp := "IN LINE →"
	if rs20 > 108 {
		interp = "OUTPERFORM ▲"
	} else if rs20 < 93 {
		interp = "UNDERPERFORM ▼"
	}
	return scoreI, interp, roundTo(rs20, 1)
}

func roundTo(v float64, digits int) float64 {
	if isNaN(v) || math.IsInf(v, 0) {
		return v
	}
	// CPython round(): decimal-exact round-half-even (matches shared.PyRound).
	rounded, err := strconv.ParseFloat(strconv.FormatFloat(v, 'f', digits, 64), 64)
	if err != nil {
		return v
	}
	if rounded == 0 {
		return 0
	}
	return rounded
}
