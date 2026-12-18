package scan

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// LoadPrices bulk-loads the trailing window of public.prices for every ticker,
// exactly like preload_all_prices_from_db (days=420 calendar days).
func LoadPrices(ctx context.Context, db *pgxpool.Pool, asOf time.Time, days int) (map[string]*Series, error) {
	rows, err := db.Query(ctx, `
		SELECT ticker, date, open, high, low, close, volume, COALESCE(value, 0)
		FROM public.prices
		WHERE date >= $1::date - ($2::int * INTERVAL '1 day')
		  AND date <= $1::date
		  AND close > 0 AND high > 0 AND low > 0
		ORDER BY ticker, date ASC`, asOf, days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*Series{}
	for rows.Next() {
		var tk string
		var b Candle
		var o, h, l, c *float64
		var vol *int64
		var val int64
		if err := rows.Scan(&tk, &b.Date, &o, &h, &l, &c, &vol, &val); err != nil {
			return nil, err
		}
		b.Open, b.High, b.Low, b.Close = deref(o), deref(h), deref(l), deref(c)
		if vol != nil {
			b.Volume = float64(*vol)
		}
		b.Value = float64(val)
		s := out[tk]
		if s == nil {
			s = &Series{Ticker: tk}
			out[tk] = s
		}
		s.Bars = append(s.Bars, b)
	}
	return out, rows.Err()
}

func deref(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}

// LoadIHSG loads the COMPOSITE index close series (index 0 = oldest).
func LoadIHSG(ctx context.Context, db *pgxpool.Pool, asOf time.Time, days int) (*Series, error) {
	rows, err := db.Query(ctx, `
		SELECT date, COALESCE(close, 0)
		FROM public.idx_index_summary
		WHERE index_code = 'COMPOSITE'
		  AND date >= $1::date - ($2::int * INTERVAL '1 day')
		  AND date <= $1::date
		ORDER BY date ASC`, asOf, days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	s := &Series{Ticker: "IHSG"}
	for rows.Next() {
		var d time.Time
		var c float64
		if err := rows.Scan(&d, &c); err != nil {
			return nil, err
		}
		s.Bars = append(s.Bars, Candle{Date: d, Close: c})
	}
	if len(s.Bars) < 50 {
		return nil, nil
	}
	return s, rows.Err()
}

// LoadSectorIndices loads every IDX* index series with >= 50 bars.
func LoadSectorIndices(ctx context.Context, db *pgxpool.Pool, asOf time.Time, days int) (map[string]*Series, error) {
	rows, err := db.Query(ctx, `
		SELECT index_code, date, COALESCE(close, 0)
		FROM public.idx_index_summary
		WHERE index_code LIKE 'IDX%'
		  AND date >= $1::date - ($2::int * INTERVAL '1 day')
		  AND date <= $1::date
		ORDER BY index_code, date ASC`, asOf, days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*Series{}
	for rows.Next() {
		var code string
		var d time.Time
		var c float64
		if err := rows.Scan(&code, &d, &c); err != nil {
			return nil, err
		}
		s := out[code]
		if s == nil {
			s = &Series{Ticker: code}
			out[code] = s
		}
		s.Bars = append(s.Bars, Candle{Date: d, Close: c})
	}
	for code, s := range out {
		if len(s.Bars) < 50 {
			delete(out, code)
		}
	}
	return out, rows.Err()
}

// LoadTickerSectors loads ticker -> sector for active tickers.
func LoadTickerSectors(ctx context.Context, db *pgxpool.Pool) (TickerSector, error) {
	rows, err := db.Query(ctx, `SELECT ticker, COALESCE(sector, '') FROM public.tickers WHERE is_active = TRUE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := TickerSector{}
	for rows.Next() {
		var tk, sec string
		if err := rows.Scan(&tk, &sec); err != nil {
			return nil, err
		}
		out[tk] = sec
	}
	return out, rows.Err()
}

// LoadUniverse returns active tickers ordered by ticker (universe mode "all").
func LoadUniverse(ctx context.Context, db *pgxpool.Pool) ([]string, error) {
	rows, err := db.Query(ctx, `SELECT ticker FROM public.tickers WHERE is_active = TRUE ORDER BY ticker`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var tk string
		if err := rows.Scan(&tk); err != nil {
			return nil, err
		}
		out = append(out, tk)
	}
	return out, rows.Err()
}

// LoadBrokerMetadata ports preload_scanner_metadata part 1+2 (broker_flow 45d,
// foreign HHI from broker_activity last 20 trade dates).
func LoadBrokerMetadata(ctx context.Context, db *pgxpool.Pool, asOf time.Time) (map[string]*BrokerEntry, map[string]*AnalyticsEntry, error) {
	type row struct {
		date   time.Time
		signal *string
		fnet   *float64
		total  *float64
	}
	rows, err := db.Query(ctx, `
		SELECT ticker, date, bandar_signal, foreign_net_broker, total_value
		FROM public.broker_flow
		WHERE date >= $1::date - INTERVAL '45 days' AND date <= $1::date
		ORDER BY ticker, date ASC`, asOf)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	hist := map[string][]row{}
	var order []string
	for rows.Next() {
		var tk string
		var r row
		if err := rows.Scan(&tk, &r.date, &r.signal, &r.fnet, &r.total); err != nil {
			return nil, nil, err
		}
		if _, seen := hist[tk]; !seen {
			order = append(order, tk)
		}
		hist[tk] = append(hist[tk], r)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	brokerMap := map[string]*BrokerEntry{}
	zByTicker := map[string]float64{}
	for tk, rs := range hist {
		if len(rs) == 0 {
			continue
		}
		lastRow := rs[len(rs)-1]
		recent := rs
		if len(recent) > 5 {
			recent = recent[len(recent)-5:]
		}
		posDays := 0
		var cumFNet, cumVal float64
		for _, r := range recent {
			if fv(r.fnet) > 0 {
				posDays++
			}
			cumFNet += fv(r.fnet)
			cumVal += fv(r.total)
		}
		pers5d := 0.5
		if len(recent) > 0 {
			pers5d = float64(posDays) / float64(len(recent))
		}
		fnVals := make([]float64, len(rs))
		for i, r := range rs {
			fnVals[i] = fv(r.fnet)
		}
		z := 0.0
		if len(fnVals) >= 6 {
			baseline := fnVals
			if len(fnVals) > 21 {
				baseline = fnVals[len(fnVals)-21 : len(fnVals)-1]
			} else {
				baseline = fnVals[:len(fnVals)-1]
			}
			mu := meanSlice(baseline)
			sd := stdSample(baseline)
			if sd > 0 {
				z = clipf((fnVals[len(fnVals)-1]-mu)/sd, -6, 6)
			}
		}
		zByTicker[tk] = roundTo(z, 4)
		sig := "NEUTRAL"
		if lastRow.signal != nil && *lastRow.signal != "" {
			sig = *lastRow.signal
		}
		brokerMap[tk] = &BrokerEntry{
			Signal:        sig,
			FNet:          fv(lastRow.fnet),
			TotalVal:      fv(lastRow.total),
			Persistence5d: pers5d,
			CumFNet5d:     cumFNet,
			CumVal5d:      cumVal,
			NDays:         len(recent),
		}
	}

	hhi := map[string]float64{}
	hRows, err := db.Query(ctx, `
		WITH recent_dates AS (
			SELECT DISTINCT date FROM public.broker_activity ORDER BY date DESC LIMIT 20
		),
		broker_nets AS (
			SELECT ba.ticker, ba.broker_code, SUM(COALESCE(ba.net_value, 0)) AS net_val
			FROM public.broker_activity ba
			JOIN recent_dates rd ON ba.date = rd.date
			WHERE ba.participant_type = 'Asing'
			GROUP BY ba.ticker, ba.broker_code
		),
		hhi_calc AS (
			SELECT ticker, SUM(ABS(net_val)) AS tot_abs, SUM(POWER(ABS(net_val), 2)) AS sum_sq
			FROM broker_nets GROUP BY ticker
		)
		SELECT ticker, CASE WHEN tot_abs > 0 THEN sum_sq / POWER(tot_abs, 2) ELSE 0.15 END
		FROM hhi_calc`)
	if err != nil {
		return nil, nil, err
	}
	defer hRows.Close()
	for hRows.Next() {
		var tk string
		var v float64
		if err := hRows.Scan(&tk, &v); err != nil {
			return nil, nil, err
		}
		hhi[tk] = v
	}
	if err := hRows.Err(); err != nil {
		return nil, nil, err
	}

	analyticsMap := map[string]*AnalyticsEntry{}
	for tk, v := range hhi {
		analyticsMap[tk] = &AnalyticsEntry{
			ForeignHHI: v, ForeignZScore: zByTicker[tk], HMMAccProb: 0.33, HMMDistProb: 0.33,
		}
	}
	for tk, z := range zByTicker {
		if _, ok := analyticsMap[tk]; !ok {
			analyticsMap[tk] = &AnalyticsEntry{
				ForeignHHI: 0.15, ForeignZScore: z, HMMAccProb: 0.33, HMMDistProb: 0.33,
			}
		}
	}
	return brokerMap, analyticsMap, nil
}

func fv(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}

func stdSample(x []float64) float64 {
	n := len(x)
	if n < 2 {
		return 0
	}
	mu := meanSlice(x)
	var s float64
	for _, v := range x {
		d := v - mu
		s += d * d
	}
	return math.Sqrt(s / float64(n-1))
}

// LoadFundamentals loads the latest PER/DER per ticker.
func LoadFundamentals(ctx context.Context, db *pgxpool.Pool) (map[string]*FundEntry, error) {
	rows, err := db.Query(ctx, `
		SELECT DISTINCT ON (code) code, COALESCE(per, 0), COALESCE(der, 0)
		FROM public.financial_ratios
		ORDER BY code, year DESC, quarter DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*FundEntry{}
	for rows.Next() {
		var tk string
		var per, der float64
		if err := rows.Scan(&tk, &per, &der); err != nil {
			return nil, err
		}
		out[tk] = &FundEntry{PER: per, DER: der}
	}
	return out, rows.Err()
}

// BuildExodusTimeline ports the price-derived foreign flow timeline used by
// get_macro_exodus_regime (per-date sum of (foreign_buy-foreign_sell)*ref price).
func BuildExodusTimeline(ctx context.Context, db *pgxpool.Pool) ([]ExodusPoint, error) {
	rows, err := db.Query(ctx, `
		SELECT p.date,
		       ROUND(MAX(s.close)::numeric, 2) AS ihsg_close,
		       SUM((p.foreign_buy - p.foreign_sell) *
		           CASE WHEN p.volume > 0 AND p.value > 0 THEN (p.value::float8 / p.volume)
		                ELSE COALESCE(p.close, 0) END) AS daily_flow
		FROM public.prices p
		LEFT JOIN public.idx_index_summary s ON p.date = s.date AND s.index_code = 'COMPOSITE'
		GROUP BY p.date
		ORDER BY p.date ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExodusPoint
	var cum float64
	for rows.Next() {
		var d time.Time
		var ihsg *float64
		var flow *float64
		if err := rows.Scan(&d, &ihsg, &flow); err != nil {
			return nil, err
		}
		f := fv(flow)
		cum += f
		out = append(out, ExodusPoint{
			Date: d.Format("2006-01-02"), IHSGClose: fv(ihsg), DailyFlow: f, Cumulative: cum,
		})
	}
	return out, rows.Err()
}

// SuppressionMap ports load_suppression_map: OPEN tickers plus LOSS tickers
// inside the cooldown window (N most recent trade dates).
func SuppressionMap(ctx context.Context, db *pgxpool.Pool, cooldownDays int) (map[string]string, error) {
	out := map[string]string{}
	rows, err := db.Query(ctx, `SELECT DISTINCT UPPER(ticker) FROM public.signals WHERE status = 'OPEN'`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var tk string
		if err := rows.Scan(&tk); err != nil {
			rows.Close()
			return out, err
		}
		if tk != "" {
			out[tk] = "ACTIVE_OPEN (Posisi masih berjalan)"
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}

	if cooldownDays < 1 {
		cooldownDays = 1
	}
	var cutoff *time.Time
	if err := db.QueryRow(ctx, `
		SELECT MIN(d) FROM (SELECT date AS d FROM public.prices ORDER BY date DESC LIMIT $1) t`,
		cooldownDays).Scan(&cutoff); err != nil || cutoff == nil {
		return out, nil
	}
	lRows, err := db.Query(ctx, `
		SELECT DISTINCT UPPER(ticker), MAX(exit_date)
		FROM public.signals
		WHERE status = 'LOSS' AND exit_date >= $1
		GROUP BY UPPER(ticker)`, *cutoff)
	if err != nil {
		return out, err
	}
	defer lRows.Close()
	for lRows.Next() {
		var tk string
		var exit *time.Time
		if err := lRows.Scan(&tk, &exit); err != nil {
			return out, err
		}
		if tk == "" {
			continue
		}
		if _, ok := out[tk]; !ok {
			dateStr := ""
			if exit != nil {
				dateStr = exit.Format("2006-01-02")
			}
			out[tk] = fmt.Sprintf("RECENT_LOSS_COOLDOWN (Cut loss %s, karantina %d hari)", dateStr, cooldownDays)
		}
	}
	return out, lRows.Err()
}

// OpenPosition is one row of public.signals with status OPEN.
type OpenPosition struct {
	ID         string
	Ticker     string
	SignalDate time.Time
	EntryPrice float64
	Status     string
}

// LoadOpenPositions ports load_open_positions_from_db.
func LoadOpenPositions(ctx context.Context, db *pgxpool.Pool) ([]OpenPosition, error) {
	rows, err := db.Query(ctx, `
		SELECT id, UPPER(ticker), signal_date, COALESCE(entry_price, 0), status
		FROM public.signals WHERE status = 'OPEN' ORDER BY signal_date DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpenPosition
	for rows.Next() {
		var p OpenPosition
		if err := rows.Scan(&p.ID, &p.Ticker, &p.SignalDate, &p.EntryPrice, &p.Status); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SortedTickers returns map keys sorted for deterministic iteration.
func SortedTickers(m map[string]*Series) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
