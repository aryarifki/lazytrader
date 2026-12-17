package ipohunter

// engine_bridge.go — menyambungkan engine MM Detector Pro (paket `mmd`) ke
// modul IPO Hunter. Engine-nya sudah lengkap di repo (AI Score, komponen
// C1..C10 + Korelasi, AI Commentary 13 bagian, badge periode sebelumnya,
// Big Player/T5, kinerja konglomerasi & sektor). Modul IPO tinggal memberi
// input candle + metadata IPO, tanpa menduplikasi rumus apa pun.

import (
	"context"
	"time"
	_ "time/tzdata" // zona waktu WIB tetap tersedia walau tzdata host minim

	mmd "github.com/aryarifki/lazytrader/backend/internal/domains/terminal/mmd"
)

var jakartaTZ = func() *time.Location {
	if loc, err := time.LoadLocation("Asia/Jakarta"); err == nil {
		return loc
	}
	return time.FixedZone("WIB", 7*60*60)
}()

// nowJakarta mengembalikan waktu sekarang di zona WIB (acuan jam bursa).
func nowJakarta() time.Time {
	return time.Now().In(jakartaTZ)
}

// MMD mengembalikan repository MM Detector Pro yang memakai pool DB yang sama.
func (r *Repository) MMD() *mmd.Repository {
	return &mmd.Repository{DB: r.DB}
}

// ToMMDCandles mengubah baris harian IPO menjadi candle engine MMD.
func ToMMDCandles(rows []DayRow) []mmd.DailyCandle {
	out := make([]mmd.DailyCandle, 0, len(rows))
	for i := range rows {
		out = append(out, mmd.DailyCandle{
			DateISO:     FormatDateISO(rows[i].Date),
			Open:        rows[i].Open,
			High:        rows[i].High,
			Low:         rows[i].Low,
			Close:       rows[i].Close,
			Volume:      rows[i].Volume,
			Prev:        rows[i].Prev,
			Tavg:        rows[i].Tavg,
			NetVolume:   rows[i].NetVolume,
			BuyBrokers:  rows[i].BuyBrokers,
			SellBrokers: rows[i].SellBrokers,
		})
	}
	return out
}

// BuildBandarmology menghitung envelope MM Detector untuk satu emiten IPO.
// window = hari-hari dalam periode analisis, all = seluruh histori emiten
// (dipakai untuk AI Commentary 30 hari, rentang periode, dan badge sebelumnya).
// Mengembalikan nil bila tidak ada candle atau engine menolak input.
func BuildBandarmology(
	ctx context.Context,
	repo *Repository,
	ticker string,
	window []DayRow,
	all []DayRow,
	master *MasterRecord,
	autoRetail bool,
	retailOverride string,
) *mmd.AnalysisResult {
	if len(window) == 0 || len(all) == 0 {
		return nil
	}

	mr := repo.MMD()

	meta := &mmd.TickerMetaFull{Ticker: ticker}
	if master != nil {
		meta.CompanyName = master.CompanyName
		totalDays := len(all)
		meta.TotalDays = &totalDays
		if master.ListingDate != nil {
			ipo := FormatDateISO(*master.ListingDate)
			meta.IPODate = &ipo
			meta.EarliestDate = &ipo
		}
		if last := all[len(all)-1]; last.Close != nil {
			meta.LastClose = last.Close
		}
	}

	// Data pendukung bersifat opsional: kegagalan query tidak boleh membuat
	// analisis utama ikut gagal (Big Player / kinerja grup bisa kosong).
	t5, err := mr.ListT5Transactions(ctx, ticker, 50)
	if err != nil {
		t5 = nil
	}
	groupPerf, err := mr.GetGroupPerformance(ctx, ticker)
	if err != nil {
		groupPerf = nil
	}
	macroRepo := mr.GetLatestMacroRepoRatio(ctx)

	res, ok := mmd.ComputeMMDAnalysis(mmd.AnalysisInput{
		Ticker:             ticker,
		Candles:            ToMMDCandles(window),
		AllHistoryCandles:  ToMMDCandles(all),
		T5Records:          t5,
		Meta:               meta,
		GroupPerf:          groupPerf,
		KSEIMacroRepoRatio: macroRepo,
		AutoRetail:         autoRetail,
		RetailOverride:     retailOverride,
		Today:              nowJakarta(),
	})
	if !ok {
		return nil
	}
	return res
}

// BuildScreenerBandarmology menghasilkan badge AI (AI Score + action bandar)
// untuk dipakai sebagai kolom tambahan di Explorer/Screener IPO.
func BuildScreenerBandarmology(
	ctx context.Context,
	repo *Repository,
	ticker string,
	window []DayRow,
	all []DayRow,
) *mmd.AnalysisResult {
	return BuildBandarmology(ctx, repo, ticker, window, all, nil, true, "")
}