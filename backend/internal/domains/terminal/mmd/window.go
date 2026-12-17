package mmd

// window.go — jalur ringan untuk menghitung HANYA hasil klasifikasi satu window
// candle (Resume, Retail Action, Broker Pengendali, Price Change, Avg Daily
// Value) tanpa AI Score dan AI Commentary.
//
// Dipakai oleh Explorer IPO yang memanggil ratusan/rbuan window per scan:
// ComputeMMDAnalysis membangun commentary + AI Score setiap panggilan sehingga
// terlalu mahal untuk keperluan itu. Nilai yang dikembalikan dijamin sama
// dengan ComputeMMDAnalysis (dikunci oleh TestWindowSignalsMatchFullAnalysis).

import (
	"sort"

	"github.com/aryarifki/lazytrader/backend/internal/domains/terminal/shared"
)

// WindowSignals adalah subset klasifikasi dari AnalysisResult.
type WindowSignals struct {
	Resume           Badge
	RetailAction     Badge
	PengendaliAction Badge
	PriceChange      float64
	AvgDailyValue    float64
	LastClose        float64
	TotNetVolume     int64
	RetailRatio      float64
}

// ComputeWindowSignals menghitung klasifikasi satu window tanpa AI Score/commentary.
// Urutan operasi mengikuti ComputeMMDAnalysis baris demi baris.
func ComputeWindowSignals(
	candles []DailyCandle,
	activeRetailBandar *string,
	t5 []T5Record,
	macroRepo float64,
) (*WindowSignals, bool) {
	if len(candles) == 0 {
		return nil, false
	}

	netMap, brokerTotals, _, _, totNetVol, totalVol, sumDailyVal := aggregateBrokerSlice(candles, true)
	avgDailyVal := sumDailyVal / float64(len(candles))

	firstC := candles[0]
	lastC := candles[len(candles)-1]
	prevClose := candlePrevOpenClose(firstC)
	lastClose := 0.0
	if lastC.Close != nil {
		lastClose = *lastC.Close
	}
	priceChange := 0.0
	if prevClose > 0 {
		priceChange = shared.PyRound(((lastClose-prevClose)/prevClose)*100.0, 2)
	}

	buyers, sellers := sortBuyersSellers(netMap)
	maxRows := len(buyers)
	if len(sellers) > maxRows {
		maxRows = len(sellers)
	}
	if maxRows > 10 {
		maxRows = 10
	}
	accDistRows := make([]int64, 0, maxRows)
	for i := 1; i <= maxRows; i++ {
		accDistRows = append(accDistRows, cumulativeDiffAtN(buyers, sellers, i))
	}
	var nilaiTop3, nilaiTop5, nilaiAvg10 int64
	if maxRows >= 3 {
		nilaiTop3 = cumulativeDiffAtN(buyers, sellers, 3)
	}
	if maxRows >= 5 {
		nilaiTop5 = cumulativeDiffAtN(buyers, sellers, 5)
	}
	if len(accDistRows) > 0 {
		var s int64
		for _, d := range accDistRows {
			s += d
		}
		nilaiAvg10 = pyFloorDiv(s, int64(len(accDistRows)))
	}
	avgNilai := pyFloorDiv(nilaiTop3+nilaiTop5+nilaiAvg10, 3)
	avgRatio := 0.0
	if totNetVol > 0 {
		avgRatio = shared.PyRound(float64(avgNilai)/float64(totNetVol)*100.0, 1)
	}
	vr := 1.0
	if totNetVol > 0 {
		vr = float64(totalVol) / float64(totNetVol)
	}
	actionCls := ClassifyBandarVal(float64(avgRatio * VolumeRatioWeight(vr)))

	_, retailRatio, retailBadge := buildRetailSection(brokerTotals, totNetVol, totalVol, activeRetailBandar)
	pengendaliStats := buildPengendaliSection(netMap, brokerTotals, totNetVol, totalVol, activeRetailBandar, t5, macroRepo)

	return &WindowSignals{
		Resume:           actionCls,
		RetailAction:     retailBadge,
		PengendaliAction: pengendaliStats.Action,
		PriceChange:      priceChange,
		AvgDailyValue:    avgDailyVal,
		LastClose:        lastClose,
		TotNetVolume:     totNetVol,
		RetailRatio:      retailRatio,
	}, true
}

// DetectRetailBandarForWindow mengekspos auto-deteksi broker retail bandar
// untuk window yang sama (dipakai explorer bila mode auto aktif).
func DetectRetailBandarForWindow(candles []DailyCandle) *string {
	if len(candles) == 0 {
		return nil
	}
	netMap, brokerTotals, _, _, _, _, _ := aggregateBrokerSlice(candles, true)
	buyers, _ := sortBuyersSellers(netMap)
	return detectRetailBandar(buyers, brokerTotals)
}

// SortCandlesAsc mengurutkan candle naik berdasarkan DateISO (in-place, stabil).
func SortCandlesAsc(candles []DailyCandle) {
	sort.SliceStable(candles, func(i, j int) bool { return candles[i].DateISO < candles[j].DateISO })
}