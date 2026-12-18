package derive

import (
	"context"
	"encoding/json"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ffRow is one foreign_flow_daily row (mirrors the SMtracker insert).
type ffRow struct {
	DateISO      time.Time
	Ticker       string
	Open         float64
	High         float64
	Low          float64
	Close        float64
	ForeignNetVal float64
	Volume       int64
	ForeignBuy   int64
	ForeignSell  int64
	Partisipasi  float64
	KSEITotal    *float64
	KSEIHidden   *float64
	RawArray     []any
}

// seriesPoint is one element of the per-ticker accumulation series.
type seriesPoint struct {
	Date        time.Time
	Close       float64
	ValM        float64
	FFVal       float64
	FCOVal      float64
	KFVal       float64
	XLVal       float64
	SRVal       float64
	Partisipasi float64
	KAT         float64
	KFH         float64
}

type kseiRec struct {
	publishedAt  time.Time
	periodDate   time.Time
	foreignTotal float64
	foreignHidden float64
	retail       float64
	localNonRetail float64
}

// DeriveForeignFlow ports populate_real_foreign_flow.py for one trade date.
// It writes foreign_flow_daily, then rebuilds the screener summary and the
// IHSG aggregate from the persisted daily table (same ordering as upstream).
func DeriveForeignFlow(ctx context.Context, db *pgxpool.Pool, date time.Time, lookbackDays int) (daily, screener int, err error) {
	tax, err := loadTaxonomy(ctx, db)
	if err != nil {
		return 0, 0, err
	}
	prices, err := loadFFPrices(ctx, db, date, lookbackDays)
	if err != nil {
		return 0, 0, err
	}
	if len(prices) == 0 {
		return 0, 0, nil
	}
	brokerAgg, err := loadFFBrokerAgg(ctx, db, date, lookbackDays, tax)
	if err != nil {
		return 0, 0, err
	}
	ksei, err := loadKSEI(ctx, db)
	if err != nil {
		return 0, 0, err
	}
	meta, err := loadScreenerMeta(ctx, db)
	if err != nil {
		return 0, 0, err
	}

	rows := make([]ffRow, 0, len(prices))
	series := map[string][]seriesPoint{}
	for _, p := range prices {
		fnetVol := p.ForeignBuy - p.ForeignSell
		fnetVal := math.Round(float64(fnetVol)*p.Close/1e9*10000) / 10000
		totalValM := math.Round(p.Value/1e9*10000) / 10000
		part := 0.0
		if p.Volume > 0 {
			part = (float64(maxInt64(0, p.ForeignBuy)) + float64(maxInt64(0, p.ForeignSell))) / (float64(p.Volume) * 2.0) * 100.0
		}
		part = math.Round(clamp(part, 0, 100)*100) / 100
		b := brokerAgg[p.Ticker]
		fcoShares := b.foreignLot * 100
		fcoVal := math.Round(b.foreignVal/1e9*10000) / 10000
		kfShares := b.retailLot * 100
		kfVal := math.Round(b.retailVal/1e9*10000) / 10000
		xlShares := b.xlLot * 100
		xlVal := math.Round(b.xlVal/1e9*10000) / 10000
		srShares := b.semiLot * 100
		srVal := math.Round(b.semiVal/1e9*10000) / 10000

		var kt, kh, kr *float64
		if pit := pickPIT(ksei[p.Ticker], date); pit != nil {
			kt = &pit.foreignTotal
			kh = &pit.foreignHidden
			kr = &pit.retail
		}
		kat := 0.0
		kfh := 0.0
		if kt != nil {
			kat = *kt
		}
		if kh != nil {
			kfh = *kh
		}
		raw := []any{
			date.Format("2006-01-02"), p.Open, p.High, p.Low, p.Close,
			totalValM, fnetVol, fcoShares, kfShares, part,
			kat, valueOr(kr, 0), kfh, 0.0,
			fcoVal, kfVal, "EOD", "actual",
			xlShares, srShares, xlVal, srVal,
		}
		rows = append(rows, ffRow{
			DateISO: date, Ticker: p.Ticker, Open: p.Open, High: p.High,
			Low: p.Low, Close: p.Close, ForeignNetVal: fnetVal, Volume: p.Volume,
			ForeignBuy: p.ForeignBuy, ForeignSell: p.ForeignSell,
			Partisipasi: part, KSEITotal: kt, KSEIHidden: kh, RawArray: raw,
		})
		series[p.Ticker] = append(series[p.Ticker], seriesPoint{
			Date: date, Close: p.Close, ValM: totalValM, FFVal: fnetVal,
			FCOVal: fcoVal, KFVal: kfVal, XLVal: xlVal, SRVal: srVal,
			Partisipasi: part, KAT: kat, KFH: kfh,
		})
	}
	daily, err = writeFFDaily(ctx, db, rows, time.Now().UTC())
	if err != nil {
		return 0, 0, err
	}
	// Screener series needs history, so reload it from the persisted table.
	hist, err := loadFFSeries(ctx, db, lookbackDays)
	if err != nil {
		return daily, 0, err
	}
	screener, err = writeFFScreener(ctx, db, hist, meta, time.Now().UTC())
	if err != nil {
		return daily, screener, err
	}
	if err := writeFFIHSG(ctx, db, time.Now().UTC()); err != nil {
		return daily, screener, err
	}
	return daily, screener, nil
}

type taxonomy struct {
	retail, semi, foreign []string
	foreignSet            map[string]bool
}

func loadTaxonomy(ctx context.Context, db *pgxpool.Pool) (taxonomy, error) {
	t := taxonomy{foreignSet: map[string]bool{}}
	rows, err := db.Query(ctx, `SELECT code, category, COALESCE(is_foreign,false) FROM public.broker_taxonomy`)
	if err != nil {
		return t, err
	}
	defer rows.Close()
	for rows.Next() {
		var code, cat string
		var isForeign bool
		if err := rows.Scan(&code, &cat, &isForeign); err != nil {
			return t, err
		}
		switch cat {
		case "retail":
			t.retail = append(t.retail, code)
		case "semi_ritel", "semi_institusi":
			t.semi = append(t.semi, code)
		}
		if isForeign {
			t.foreign = append(t.foreign, code)
			t.foreignSet[code] = true
		}
	}
	return t, rows.Err()
}

type ffPrice struct {
	Ticker                         string
	Open, High, Low, Close         float64
	Volume                         int64
	ForeignBuy, ForeignSell        int64
	Value                          float64
}

func loadFFPrices(ctx context.Context, db *pgxpool.Pool, date time.Time, lookback int) ([]ffPrice, error) {
	rows, err := db.Query(ctx, `
		SELECT ticker, COALESCE(open,close,0)::float8, COALESCE(high,close,0)::float8,
		       COALESCE(low,close,0)::float8, COALESCE(close,0)::float8,
		       COALESCE(volume,0)::bigint, COALESCE(foreign_buy,0)::bigint,
		       COALESCE(foreign_sell,0)::bigint,
		       COALESCE(value, volume*close, 0)::float8
		FROM public.prices
		WHERE date = $1 AND ticker ~ '^[A-Z]{4}$'
		ORDER BY ticker`, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ffPrice{}
	for rows.Next() {
		var p ffPrice
		if err := rows.Scan(&p.Ticker, &p.Open, &p.High, &p.Low, &p.Close,
			&p.Volume, &p.ForeignBuy, &p.ForeignSell, &p.Value); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

type ffAgg struct {
	foreignVal, foreignLot float64
	retailVal, retailLot   float64
	xlVal, xlLot           float64
	semiVal, semiLot       float64
}

func loadFFBrokerAgg(ctx context.Context, db *pgxpool.Pool, date time.Time, lookback int, tax taxonomy) (map[string]ffAgg, error) {
	rows, err := db.Query(ctx, `
		SELECT a.ticker,
		       COALESCE(SUM(CASE WHEN t.is_foreign THEN a.buy_value-a.sell_value END),0)::float8,
		       COALESCE(SUM(CASE WHEN t.is_foreign THEN a.buy_lot-a.sell_lot END),0)::float8,
		       COALESCE(SUM(CASE WHEN t.category='retail' THEN a.buy_value-a.sell_value END),0)::float8,
		       COALESCE(SUM(CASE WHEN t.category='retail' THEN a.buy_lot-a.sell_lot END),0)::float8,
		       COALESCE(SUM(CASE WHEN a.broker_code='XL' THEN a.buy_value-a.sell_value END),0)::float8,
		       COALESCE(SUM(CASE WHEN a.broker_code='XL' THEN a.buy_lot-a.sell_lot END),0)::float8,
		       COALESCE(SUM(CASE WHEN t.category IN ('semi_ritel','semi_institusi') THEN a.buy_value-a.sell_value END),0)::float8,
		       COALESCE(SUM(CASE WHEN t.category IN ('semi_ritel','semi_institusi') THEN a.buy_lot-a.sell_lot END),0)::float8
		FROM public.broker_activity a
		LEFT JOIN public.broker_taxonomy t ON t.code = a.broker_code
		WHERE a.date = $1
		GROUP BY a.ticker`, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ffAgg{}
	for rows.Next() {
		var tk string
		var a ffAgg
		if err := rows.Scan(&tk, &a.foreignVal, &a.foreignLot, &a.retailVal, &a.retailLot,
			&a.xlVal, &a.xlLot, &a.semiVal, &a.semiLot); err != nil {
			return nil, err
		}
		out[tk] = a
	}
	return out, rows.Err()
}

func loadKSEI(ctx context.Context, db *pgxpool.Pool) (map[string][]kseiRec, error) {
	rows, err := db.Query(ctx, `
		SELECT ticker, period_date, published_at, foreign_named_pct,
		       foreign_hidden_pct, retail_pct, local_non_retail_pct
		FROM public.monthly_ownership_metrics
		ORDER BY ticker, published_at ASC NULLS LAST, period_date ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]kseiRec{}
	for rows.Next() {
		var tk string
		var period time.Time
		var pub *time.Time
		var fn, fh, ret, lnr *float64
		if err := rows.Scan(&tk, &period, &pub, &fn, &fh, &ret, &lnr); err != nil {
			return nil, err
		}
		pubAt := period.AddDate(0, 0, 10)
		if pub != nil {
			pubAt = *pub
		}
		out[tk] = append(out[tk], kseiRec{
			publishedAt: pubAt, periodDate: period,
			foreignTotal: valueOr(fn, 0) + valueOr(fh, 0),
			foreignHidden: valueOr(fh, 0), retail: valueOr(ret, 0),
			localNonRetail: valueOr(lnr, 0),
		})
	}
	for tk := range out {
		sort.Slice(out[tk], func(i, j int) bool {
			if out[tk][i].publishedAt.Equal(out[tk][j].publishedAt) {
				return out[tk][i].periodDate.Before(out[tk][j].periodDate)
			}
			return out[tk][i].publishedAt.Before(out[tk][j].publishedAt)
		})
	}
	return out, rows.Err()
}

// pickPIT returns the newest KSEI record published on or before the trade date
// (strict point-in-time: no future leakage).
func pickPIT(recs []kseiRec, date time.Time) *kseiRec {
	var chosen *kseiRec
	for i := range recs {
		if !recs[i].publishedAt.After(date) {
			chosen = &recs[i]
		} else {
			break
		}
	}
	return chosen
}

type screenerMeta struct {
	Name   string
	Badges []string
}

func loadScreenerMeta(ctx context.Context, db *pgxpool.Pool) (map[string]screenerMeta, error) {
	rows, err := db.Query(ctx, `SELECT ticker, name, badges FROM terminal_engine.foreign_flow_screener`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]screenerMeta{}
	for rows.Next() {
		var tk string
		var name *string
		var badges []string
		if err := rows.Scan(&tk, &name, &badges); err != nil {
			return nil, err
		}
		n := tk + " Tbk."
		if name != nil && *name != "" {
			n = *name
		}
		out[tk] = screenerMeta{Name: n, Badges: badges}
	}
	return out, rows.Err()
}

func writeFFDaily(ctx context.Context, db *pgxpool.Pool, rows []ffRow, fetchedAt time.Time) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const sql = `
		INSERT INTO terminal_engine.foreign_flow_daily
		  (date_iso, ticker, open, high, low, close, foreign_net_val, volume,
		   foreign_buy_vol, foreign_sell_vol, partisipasi_asing,
		   kepemilikan_foreign_total, kepemilikan_foreign_hidden, raw_array,
		   source, source_fetched_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
		ON CONFLICT (ticker, date_iso) DO UPDATE SET
			open=EXCLUDED.open, high=EXCLUDED.high, low=EXCLUDED.low, close=EXCLUDED.close,
			foreign_net_val=EXCLUDED.foreign_net_val, volume=EXCLUDED.volume,
			foreign_buy_vol=EXCLUDED.foreign_buy_vol, foreign_sell_vol=EXCLUDED.foreign_sell_vol,
			partisipasi_asing=EXCLUDED.partisipasi_asing,
			kepemilikan_foreign_total=EXCLUDED.kepemilikan_foreign_total,
			kepemilikan_foreign_hidden=EXCLUDED.kepemilikan_foreign_hidden,
			raw_array=EXCLUDED.raw_array,
			source=EXCLUDED.source, source_fetched_at=EXCLUDED.source_fetched_at`
	const chunk = 500
	for start := 0; start < len(rows); start += chunk {
		end := minInt(start+chunk, len(rows))
		batch := &pgx.Batch{}
		for _, r := range rows[start:end] {
			raw, err := json.Marshal(r.RawArray)
			if err != nil {
				return 0, err
			}
			batch.Queue(sql, r.DateISO, r.Ticker, r.Open, r.High, r.Low, r.Close,
				r.ForeignNetVal, r.Volume, r.ForeignBuy, r.ForeignSell, r.Partisipasi,
				r.KSEITotal, r.KSEIHidden, string(raw), "cts_derived", fetchedAt)
		}
		br := tx.SendBatch(ctx, batch)
		if err := br.Close(); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(rows), nil
}

// loadFFSeries rebuilds per-ticker series from the persisted daily table so the
// screener windows (40/60/120d) survive across runs.
func loadFFSeries(ctx context.Context, db *pgxpool.Pool, lookback int) (map[string][]seriesPoint, error) {
	rows, err := db.Query(ctx, `
		SELECT ticker, date_iso, close, foreign_net_val, partisipasi_asing,
		       kepemilikan_foreign_total, kepemilikan_foreign_hidden, raw_array
		FROM terminal_engine.foreign_flow_daily
		WHERE date_iso >= CURRENT_DATE - ($1::int * INTERVAL '1 day')
		  AND ticker ~ '^[A-Z]{4}$'
		ORDER BY ticker, date_iso ASC`, lookback)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]seriesPoint{}
	for rows.Next() {
		var tk string
		var dt time.Time
		var cl, ff, part float64
		var kt, kh *float64
		var raw []byte
		if err := rows.Scan(&tk, &dt, &cl, &ff, &part, &kt, &kh, &raw); err != nil {
			return nil, err
		}
		var arr []any
		_ = json.Unmarshal(raw, &arr)
		idx := func(i int) float64 {
			if len(arr) > i {
				if f, ok := arr[i].(float64); ok {
					return f
				}
			}
			return 0
		}
		out[tk] = append(out[tk], seriesPoint{
			Date: dt, Close: cl, FFVal: ff, Partisipasi: part,
			ValM: idx(5), FCOVal: idx(14), KFVal: idx(15),
			XLVal: idx(20), SRVal: idx(21),
			KAT: valueOr(kt, 0), KFH: valueOr(kh, 0),
		})
	}
	return out, rows.Err()
}

func writeFFScreener(ctx context.Context, db *pgxpool.Pool, hist map[string][]seriesPoint, meta map[string]screenerMeta, fetchedAt time.Time) (int, error) {
	if len(hist) == 0 {
		return 0, nil
	}
	type row struct {
		ticker string
		name   string
		badges []string
		sum    map[string]any
	}
	rowsOut := make([]row, 0, len(hist))
	for tk, s := range hist {
		if len(s) == 0 {
			continue
		}
		last := s[len(s)-1]
		prevClose := last.Close
		if len(s) >= 2 {
			prevClose = s[len(s)-2].Close
		}
		chgPct := 0.0
		if prevClose > 0 {
			chgPct = math.Round((last.Close-prevClose)/prevClose*10000) / 100
		}
		acc := func(get func(seriesPoint) float64, n int) float64 {
			start := maxInt(0, len(s)-n)
			sum := 0.0
			for _, p := range s[start:] {
				sum += get(p)
			}
			return math.Round(sum*100) / 100
		}
		winAvg := func(get func(seriesPoint) float64, n int) float64 {
			start := maxInt(0, len(s)-n)
			if start >= len(s) {
				return 0
			}
			sum := 0.0
			for _, p := range s[start:] {
				sum += get(p)
			}
			return sum / float64(len(s)-start)
		}
		part5 := winAvg(func(p seriesPoint) float64 { return p.Partisipasi }, 5)
		// 20-day correlation between close and cumulative FF.
		w20 := s[maxInt(0, len(s)-20):]
		closes := make([]float64, 0, len(w20))
		cum := make([]float64, 0, len(w20))
		run := 0.0
		for _, p := range w20 {
			closes = append(closes, p.Close)
			run += p.FFVal
			cum = append(cum, run)
		}
		corr := pearson(closes, cum)
		weight := 3.0
		if corr < 0 {
			weight = 6.0
		}
		fp := (2*part5 + (0.4*last.KAT+0.6*last.KFH)/2 + corr*weight*5) / 3
		fp = clamp(fp, 0, 100)
		badge := "LFP"
		if fp >= 35 {
			badge = "HFP"
		} else if fp >= 18 {
			badge = "MFP"
		}
		tail := s[maxInt(0, len(s)-21):]
		pick := func(get func(seriesPoint) float64, round bool) []float64 {
			out := make([]float64, 0, len(tail))
			for _, p := range tail {
				v := get(p)
				if round {
					v = math.Round(v*100) / 100
				}
				out = append(out, v)
			}
			return out
		}
		priceChg := func(n int) float64 {
			base := s[maxInt(0, len(s)-n)].Close
			if base <= 0 {
				return 0
			}
			return math.Round((last.Close-base)/base*10000) / 100
		}
		m := meta[tk]
		name := m.Name
		if name == "" {
			name = tk + " Tbk."
		}
		sum := map[string]any{
			"ticker": tk, "name": name, "lastDate": last.Date.Format("2006-01-02"),
			"close": last.Close, "changePct": chgPct, "fpBadge": badge,
			"fpScoreLatest": math.Round(fp*10) / 10,
			"avgTransValue10d": math.Round(winAvg(func(p seriesPoint) float64 { return p.ValM }, 10)*100) / 100,
			"dailyClose": pick(func(p seriesPoint) float64 { return p.Close }, true),
			"dailyValue": pick(func(p seriesPoint) float64 { return p.ValM }, true),
			"dailyFFValue": pick(func(p seriesPoint) float64 { return p.FFVal }, true),
			"dailyFCoValue": pick(func(p seriesPoint) float64 { return p.FCOVal }, true),
			"dailyKFValue": pick(func(p seriesPoint) float64 { return p.KFVal }, true),
			"dailyXLValue": pick(func(p seriesPoint) float64 { return p.XLVal }, true),
			"dailySemiRitelValue": pick(func(p seriesPoint) float64 { return p.SRVal }, true),
		}
		for _, w := range []struct {
			n    int
			suf  string
		}{{40, "40d"}, {60, "60d"}, {120, "120d"}} {
			sum["ffAccum"+w.suf] = acc(func(p seriesPoint) float64 { return p.FFVal }, w.n)
			sum["fcoAccum"+w.suf] = acc(func(p seriesPoint) float64 { return p.FCOVal }, w.n)
			sum["kfAccum"+w.suf] = acc(func(p seriesPoint) float64 { return p.KFVal }, w.n)
			sum["xlAccum"+w.suf] = acc(func(p seriesPoint) float64 { return p.XLVal }, w.n)
			sum["semiritelAccum"+w.suf] = acc(func(p seriesPoint) float64 { return p.SRVal }, w.n)
			sum["priceChange"+w.suf] = priceChg(w.n)
			sum["valueSum"+w.suf] = acc(func(p seriesPoint) float64 { return p.ValM }, w.n)
			mx, mn := 0.0, 0.0
			start := maxInt(0, len(s)-w.n)
			for i, p := range s[start:] {
				if i == 0 || p.FFVal > mx {
					mx = p.FFVal
				}
				if i == 0 || p.FFVal < mn {
					mn = p.FFVal
				}
			}
			sum["maxDailyFF"+w.suf] = mx
			sum["minDailyFF"+w.suf] = mn
		}
		rowsOut = append(rowsOut, row{ticker: tk, name: name, badges: m.Badges, sum: sum})
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const sql = `
		INSERT INTO terminal_engine.foreign_flow_screener
		  (ticker, name, badges, screener_summary, updated_at, source, source_fetched_at)
		VALUES ($1,$2,$3,$4,NOW(),'cts_derived',$5)
		ON CONFLICT (ticker) DO UPDATE SET
			name=EXCLUDED.name, badges=EXCLUDED.badges,
			screener_summary=EXCLUDED.screener_summary, updated_at=NOW(),
			source=EXCLUDED.source, source_fetched_at=EXCLUDED.source_fetched_at`
	batch := &pgx.Batch{}
	for _, r := range rowsOut {
		badges, _ := json.Marshal(r.badges)
		sum, err := json.Marshal(r.sum)
		if err != nil {
			return 0, err
		}
		if r.badges == nil {
			badges = []byte("[]")
		}
		batch.Queue(sql, r.ticker, r.name, string(badges), string(sum), fetchedAt)
	}
	br := tx.SendBatch(ctx, batch)
	if err := br.Close(); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(rowsOut), nil
}

// writeFFIHSG rebuilds the IHSG aggregate payload from foreign_flow_daily.
func writeFFIHSG(ctx context.Context, db *pgxpool.Pool, fetchedAt time.Time) error {
	rows, err := db.Query(ctx, `
		SELECT f.date_iso, f.ticker, f.foreign_net_val, f.raw_array,
		       (k.ticker IS NOT NULL) AS is_konglo
		FROM terminal_engine.foreign_flow_daily f
		LEFT JOIN (
			SELECT DISTINCT ticker FROM terminal_engine.konglo_stock_summary
			WHERE group_name IS NOT NULL AND TRIM(group_name) <> ''
		) k ON k.ticker = f.ticker
		WHERE f.ticker ~ '^[A-Z]{4}$' AND f.raw_array->>16 = 'EOD'
		ORDER BY f.date_iso ASC`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type cat struct{ ff, fco, kf, xl, sr float64 }
	type dayAgg struct{ ihsg, konglo, fundamental cat }
	agg := map[string]*dayAgg{}
	badges := map[string]bool{}
	for rows.Next() {
		var dt time.Time
		var tk string
		var ff float64
		var raw []byte
		var isKonglo bool
		if err := rows.Scan(&dt, &tk, &ff, &raw, &isKonglo); err != nil {
			return err
		}
		var arr []any
		_ = json.Unmarshal(raw, &arr)
		idx := func(i int) float64 {
			if len(arr) > i {
				if f, ok := arr[i].(float64); ok {
					return f
				}
			}
			return 0
		}
		key := dt.Format("2006-01-02")
		a, ok := agg[key]
		if !ok {
			a = &dayAgg{}
			agg[key] = a
		}
		add := func(c *cat) {
			c.ff += ff
			c.fco += idx(14)
			c.kf += idx(15)
			c.xl += idx(20)
			c.sr += idx(21)
		}
		add(&a.ihsg)
		if isKonglo {
			add(&a.konglo)
		}
		if badges[tk] {
			add(&a.fundamental)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	composite, err := loadComposite(ctx, db)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(agg))
	for k := range agg {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	points := make([]map[string]any, 0, len(keys))
	cum := 0.0
	lastClose := 5057.05
	for _, k := range keys {
		a := agg[k]
		cum += a.ihsg.ff
		closeV := lastClose
		if c, ok := composite[k]; ok && c > 0 {
			closeV = c
			lastClose = c
		}
		points = append(points, map[string]any{
			"date": k, "close": closeV,
			"daily_foreign_m": math.Round(a.ihsg.ff*100) / 100,
			"cum_foreign_m":   math.Round(cum*100) / 100,
			"ihsg":        catMap(a.ihsg),
			"konglo":      catMap(a.konglo),
			"fundamental": catMap(a.fundamental),
		})
	}
	latest, prev := 5057.05, 5057.05
	if n := len(points); n > 0 {
		latest = points[n-1]["close"].(float64)
		if n >= 2 {
			prev = points[n-2]["close"].(float64)
		}
	}
	chg := 0.0
	if prev > 0 {
		chg = math.Round((latest-prev)/prev*10000) / 100
	}
	summary := map[string]any{
		"date": points[len(points)-1]["date"], "status": "EOD",
		"close": latest, "prevClose": prev, "changePct": chg,
		"ffValue": points[len(points)-1]["daily_foreign_m"], "unit": "Rp miliar",
	}
	payload := map[string]any{
		"success": true, "summary": summary, "total_points": len(points),
		"last_update": points[len(points)-1]["date"], "points": points,
	}
	buf, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `
		INSERT INTO terminal_engine.foreign_flow_ihsg_summary
		  (summary_key, key, data, updated_at, source, source_fetched_at)
		VALUES ('ihsg_summary','ihsg_summary',$1,NOW(),'cts_derived',$2)
		ON CONFLICT (summary_key) DO UPDATE SET
			key='ihsg_summary', data=EXCLUDED.data, updated_at=NOW(),
			source=EXCLUDED.source, source_fetched_at=EXCLUDED.source_fetched_at`,
		string(buf), fetchedAt)
	return err
}

func catMap(c struct{ ff, fco, kf, xl, sr float64 }) map[string]float64 {
	return map[string]float64{
		"ff": math.Round(c.ff*100) / 100, "fco": math.Round(c.fco*100) / 100,
		"kf": math.Round(c.kf*100) / 100, "xl": math.Round(c.xl*100) / 100,
		"sr": math.Round(c.sr*100) / 100,
	}
}

func loadComposite(ctx context.Context, db *pgxpool.Pool) (map[string]float64, error) {
	rows, err := db.Query(ctx, `SELECT date, COALESCE(close,0)::float8
		FROM public.idx_index_summary WHERE index_code='COMPOSITE'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]float64{}
	for rows.Next() {
		var dt time.Time
		var cl float64
		if err := rows.Scan(&dt, &cl); err != nil {
			return nil, err
		}
		out[dt.Format("2006-01-02")] = cl
	}
	return out, rows.Err()
}

func pearson(x, y []float64) float64 {
	n := len(x)
	if n < 5 || n != len(y) {
		return 0.5
	}
	mx, my := 0.0, 0.0
	for i := 0; i < n; i++ {
		mx += x[i]
		my += y[i]
	}
	mx /= float64(n)
	my /= float64(n)
	num, dx, dy := 0.0, 0.0, 0.0
	for i := 0; i < n; i++ {
		a := x[i] - mx
		b := y[i] - my
		num += a * b
		dx += a * a
		dy += b * b
	}
	den := math.Sqrt(dx * dy)
	if den == 0 {
		return 0
	}
	return num / den
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func valueOr(p *float64, def float64) float64 {
	if p == nil {
		return def
	}
	return *p
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
