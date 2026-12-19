// Package labels ports SMtracker tools/build_ml_labels.py (triple-barrier
// labeling v2.0) into LazyTrader. Reads public.signals + public.prices +
// public.idx_index_summary and upserts public.ml_labels idempotently.
package labels

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Options controls the labeling run.
type Options struct {
	BarrierK   float64
	MaxHorizon int
	Version    string
	DryRun     bool
}

// DefaultOptions mirrors the Python defaults.
func DefaultOptions() Options {
	return Options{BarrierK: 1.5, MaxHorizon: 10, Version: "v2.0"}
}

// Report summarizes one labeling run.
type Report struct {
	Total        int            `json:"total"`
	Evaluated    int            `json:"evaluated"`
	Tickers      int            `json:"tickers"`
	MinDate      string         `json:"min_date,omitempty"`
	MaxDate      string         `json:"max_date,omitempty"`
	NullATR      int            `json:"null_atr"`
	NullUniq     int            `json:"null_uniqueness"`
	AvgUniq      float64        `json:"avg_uniqueness"`
	TouchTypes   map[string]int `json:"touch_types,omitempty"`
	LabelCounts  map[string]int `json:"label_counts,omitempty"`
	DurationMS   int64          `json:"duration_ms"`
	DryRun       bool           `json:"dry_run"`
	SampleErrors []string       `json:"sample_errors,omitempty"`
}

type signalRow struct {
	ID         string
	Ticker     string
	SignalDate time.Time
	Entry      float64
	Status     string
	Realized   *float64
}

type candle struct {
	Date  time.Time
	Open  float64
	High  float64
	Low   float64
	Close float64
	ATR   float64
	ATRok bool
}

type labelRow struct {
	SignalID     string
	Ticker       string
	SignalDate   time.Time
	Entry        float64
	ATR14        float64
	ATR14Pct     float64
	BarrierK     float64
	Upper        float64
	Lower        float64
	T1Date       time.Time
	DaysToT1     int
	LabelBarrier *int
	TouchType    string
	LabelMeta    *int
	Ret1D        *float64
	Ret3D        *float64
	Ret5D        *float64
	Ret10D       *float64
	Ret20D       *float64
	Excess5D     *float64
	Excess10D    *float64
	Excess20D    *float64
	TargetMFE    float64
	TargetMAE    float64
	Uniqueness   float64
	Version      string
}

func roundTo(v float64, digits int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	s := strconv.FormatFloat(v, 'f', digits, 64)
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return v
	}
	return f
}

func roundPtr(v float64, digits int) *float64 {
	r := roundTo(v, digits)
	return &r
}

// Build runs the full labeling pipeline. All dates are treated as calendar
// dates (timezone UTC midnight) exactly like the Python reference.
func Build(ctx context.Context, db *pgxpool.Pool, opt Options) (Report, error) {
	started := time.Now()
	if opt.BarrierK <= 0 {
		opt.BarrierK = 1.5
	}
	if opt.MaxHorizon <= 0 {
		opt.MaxHorizon = 10
	}
	if opt.Version == "" {
		opt.Version = "v2.0"
	}
	rep := Report{DryRun: opt.DryRun}

	sigRows, err := db.Query(ctx, `
		SELECT s.id, s.ticker, s.signal_date, s.entry_price::double precision,
		       s.status, o.realized_pnl_pct::double precision
		FROM public.signals s
		LEFT JOIN public.signal_outcomes o ON o.id = s.id
		ORDER BY s.signal_date ASC, s.id ASC`)
	if err != nil {
		return rep, err
	}
	var signals []signalRow
	var tickerSet = map[string]struct{}{}
	var minDate time.Time
	for sigRows.Next() {
		var s signalRow
		var entry *float64
		var status *string
		if err := sigRows.Scan(&s.ID, &s.Ticker, &s.SignalDate, &entry, &status, &s.Realized); err != nil {
			sigRows.Close()
			return rep, err
		}
		if entry != nil {
			s.Entry = *entry
		}
		if status != nil {
			s.Status = *status
		}
		if minDate.IsZero() || s.SignalDate.Before(minDate) {
			minDate = s.SignalDate
		}
		tickerSet[s.Ticker] = struct{}{}
		signals = append(signals, s)
	}
	sigRows.Close()
	if err := sigRows.Err(); err != nil {
		return rep, err
	}
	if len(signals) == 0 {
		rep.DurationMS = time.Since(started).Milliseconds()
		return rep, nil
	}
	tickers := make([]string, 0, len(tickerSet))
	for t := range tickerSet {
		tickers = append(tickers, t)
	}
	sort.Strings(tickers)

	windowStart := minDate.AddDate(0, 0, -450)
	priceRows, err := db.Query(ctx, `
		SELECT ticker, date, open::double precision, high::double precision,
		       low::double precision, close::double precision
		FROM public.prices
		WHERE ticker = ANY($1) AND date >= $2
		ORDER BY ticker, date ASC`, tickers, windowStart)
	if err != nil {
		return rep, err
	}
	byTicker := map[string][]candle{}
	for priceRows.Next() {
		var tk string
		var d time.Time
		var o, h, l, c *float64
		if err := priceRows.Scan(&tk, &d, &o, &h, &l, &c); err != nil {
			priceRows.Close()
			return rep, err
		}
		if o == nil || h == nil || l == nil || c == nil {
			continue
		}
		if *h <= 0 || *l <= 0 || *c <= 0 {
			continue
		}
		byTicker[tk] = append(byTicker[tk], candle{Date: d, Open: *o, High: *h, Low: *l, Close: *c})
	}
	priceRows.Close()
	if err := priceRows.Err(); err != nil {
		return rep, err
	}
	for tk := range byTicker {
		computeATR(byTicker[tk])
	}

	ihsgRows, err := db.Query(ctx, `
		SELECT date, close::double precision
		FROM public.idx_index_summary
		WHERE index_code = 'COMPOSITE' AND date >= $1
		ORDER BY date ASC`, windowStart)
	if err != nil {
		return rep, err
	}
	type idxPoint struct {
		Date  time.Time
		Close float64
	}
	var ihsg []idxPoint
	for ihsgRows.Next() {
		var d time.Time
		var c *float64
		if err := ihsgRows.Scan(&d, &c); err != nil {
			ihsgRows.Close()
			return rep, err
		}
		if c != nil {
			ihsg = append(ihsg, idxPoint{Date: d, Close: *c})
		}
	}
	ihsgRows.Close()
	if err := ihsgRows.Err(); err != nil {
		return rep, err
	}
	ihsgCloseAt := func(limit time.Time) (float64, bool) {
		i := sort.Search(len(ihsg), func(i int) bool { return ihsg[i].Date.After(limit) })
		if i == 0 {
			return 0, false
		}
		return ihsg[i-1].Close, true
	}

	var rows []labelRow
	for _, s := range signals {
		if s.Entry <= 0 {
			continue
		}
		candles, ok := byTicker[s.Ticker]
		if !ok || len(candles) == 0 {
			rep.SampleErrors = appendLimited(rep.SampleErrors, fmt.Sprintf("%s: ticker %s no prices", s.ID, s.Ticker))
			continue
		}
		// prior candles up to signal_date
		priorIdx := sort.Search(len(candles), func(i int) bool { return candles[i].Date.After(s.SignalDate) }) - 1
		if priorIdx < 0 {
			continue
		}
		atr14 := candles[priorIdx].ATR
		if !candles[priorIdx].ATRok || atr14 <= 0 || math.IsNaN(atr14) {
			atr14 = s.Entry * 0.03
		}
		atrPct := roundTo((atr14/s.Entry)*100.0, 4)
		upper := roundTo(s.Entry+opt.BarrierK*atr14, 2)
		lower := roundTo(s.Entry-opt.BarrierK*atr14, 2)

		futureStart := priorIdx + 1
		var future []candle
		if futureStart < len(candles) {
			future = candles[futureStart:]
		}
		horizon := future
		if len(horizon) > opt.MaxHorizon {
			horizon = horizon[:opt.MaxHorizon]
		}
		labelBarrier, touchType, t1Date, daysToT1 := scanBarriers(horizon, upper, lower)
		switch {
		case labelBarrier != nil:
			// touched
		case len(horizon) >= opt.MaxHorizon:
			lb := 0
			labelBarrier = &lb
			touchType = "TIMEOUT"
			t1Date = horizon[len(horizon)-1].Date
			daysToT1 = opt.MaxHorizon
		case len(horizon) > 0:
			labelBarrier = nil
			touchType = "IN_FLIGHT"
			t1Date = horizon[len(horizon)-1].Date
			daysToT1 = len(horizon)
		default:
			labelBarrier = nil
			touchType = "IN_FLIGHT"
			t1Date = s.SignalDate
			daysToT1 = 0
		}
		retAt := func(n int) *float64 {
			if len(future) >= n && n > 0 {
				return roundPtr(((future[n-1].Close-s.Entry)/s.Entry)*100.0, 4)
			}
			return nil
		}
		ret1, ret3, ret5, ret10, ret20 := retAt(1), retAt(3), retAt(5), retAt(10), retAt(20)
		mfe, mae := computeMFEMAE(horizon, s.Entry)

		ihsgEntry, hasIHSG := ihsgCloseAt(s.SignalDate)
		excess := func(ret *float64, n int) *float64 {
			if ret == nil || !hasIHSG || len(future) < n {
				return nil
			}
			targetDate := future[n-1].Date
			ihsgFut, ok := ihsgCloseAt(targetDate)
			if !ok {
				return nil
			}
			ihsgRet := ((ihsgFut - ihsgEntry) / ihsgEntry) * 100.0
			return roundPtr(*ret-ihsgRet, 4)
		}
		var labelMeta *int
		if s.Realized != nil {
			v := 0
			if *s.Realized > 0 {
				v = 1
			} else if *s.Realized < 0 {
				v = -1
			}
			labelMeta = &v
		} else if s.Status == "WIN" {
			v := 1
			labelMeta = &v
		} else if s.Status == "LOSS" {
			v := -1
			labelMeta = &v
		}

		rows = append(rows, labelRow{
			SignalID: s.ID, Ticker: s.Ticker, SignalDate: s.SignalDate, Entry: s.Entry,
			ATR14: roundTo(atr14, 2), ATR14Pct: atrPct, BarrierK: opt.BarrierK,
			Upper: upper, Lower: lower, T1Date: t1Date, DaysToT1: daysToT1,
			LabelBarrier: labelBarrier, TouchType: touchType, LabelMeta: labelMeta,
			Ret1D: ret1, Ret3D: ret3, Ret5D: ret5, Ret10D: ret10, Ret20D: ret20,
			Excess5D: excess(ret5, 5), Excess10D: excess(ret10, 10), Excess20D: excess(ret20, 20),
			TargetMFE: mfe, TargetMAE: mae, Version: opt.Version,
		})
	}

	// Sample uniqueness (AFML Ch.4): calendar-day concurrency per ticker.
	concurrency := map[string]int{} // "ticker|YYYY-MM-DD"
	type span struct {
		ticker string
		t0, t1 time.Time
	}
	spans := make([]span, len(rows))
	for i, r := range rows {
		spans[i] = span{ticker: r.Ticker, t0: r.SignalDate, t1: r.T1Date}
		if r.T1Date.Before(r.SignalDate) {
			spans[i].t1 = r.SignalDate
		}
		for d := spans[i].t0; !d.After(spans[i].t1); d = d.AddDate(0, 0, 1) {
			concurrency[spans[i].ticker+"|"+d.Format("2006-01-02")]++
		}
	}
	for i := range rows {
		days := 0
		sum := 0.0
		sp := spans[i]
		for d := sp.t0; !d.After(sp.t1); d = d.AddDate(0, 0, 1) {
			c := concurrency[sp.ticker+"|"+d.Format("2006-01-02")]
			if c <= 0 {
				c = 1
			}
			sum += 1.0 / float64(c)
			days++
		}
		if days > 0 {
			rows[i].Uniqueness = roundTo(sum/float64(days), 4)
		} else {
			rows[i].Uniqueness = 1.0
		}
	}

	rep.Evaluated = len(rows)
	touchCounts := map[string]int{}
	labelCounts := map[string]int{}
	tickersSeen := map[string]struct{}{}
	uniqSum := 0.0
	for _, r := range rows {
		tickersSeen[r.Ticker] = struct{}{}
		touchCounts[r.TouchType]++
		if r.TouchType != "IN_FLIGHT" {
			if r.LabelBarrier == nil {
				labelCounts["null"]++
			} else {
				labelCounts[strconv.Itoa(*r.LabelBarrier)]++
			}
		}
		if r.ATR14 == 0 {
			rep.NullATR++
		}
		if r.Uniqueness == 0 {
			rep.NullUniq++
			rep.SampleErrors = appendLimited(rep.SampleErrors, r.SignalID+": zero uniqueness")
		}
		if r.SignalDate.Before(minDate) || minDate.IsZero() {
			minDate = r.SignalDate
		}
		if rep.MaxDate == "" || r.SignalDate.Format("2006-01-02") > rep.MaxDate {
			rep.MaxDate = r.SignalDate.Format("2006-01-02")
		}
		if rep.MinDate == "" || r.SignalDate.Format("2006-01-02") < rep.MinDate {
			rep.MinDate = r.SignalDate.Format("2006-01-02")
		}
		uniqSum += r.Uniqueness
	}
	rep.Tickers = len(tickersSeen)
	rep.TouchTypes = touchCounts
	rep.LabelCounts = labelCounts
	if len(rows) > 0 {
		rep.AvgUniq = roundTo(uniqSum/float64(len(rows)), 4)
	}
	rep.Total = len(rows)

	if !opt.DryRun && len(rows) > 0 {
		tx, err := db.Begin(ctx)
		if err != nil {
			return rep, err
		}
		defer tx.Rollback(ctx)
		const q = `
			INSERT INTO public.ml_labels (
				signal_id, ticker, signal_date, entry_price, atr14, atr14_pct,
				barrier_k, upper_barrier, lower_barrier, t1_date, days_to_t1,
				label_barrier, touch_type, label_meta,
				return_1d, return_3d, return_5d, return_10d, return_20d,
				label_excess_5d, label_excess_10d, label_excess_20d,
				target_mfe, target_mae, uniqueness, label_version
			) VALUES (
				$1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,
				$20,$21,$22,$23,$24,$25,$26
			)
			ON CONFLICT (signal_id) DO UPDATE SET
				ticker = EXCLUDED.ticker, signal_date = EXCLUDED.signal_date,
				entry_price = EXCLUDED.entry_price, atr14 = EXCLUDED.atr14,
				atr14_pct = EXCLUDED.atr14_pct, barrier_k = EXCLUDED.barrier_k,
				upper_barrier = EXCLUDED.upper_barrier, lower_barrier = EXCLUDED.lower_barrier,
				t1_date = EXCLUDED.t1_date, days_to_t1 = EXCLUDED.days_to_t1,
				label_barrier = EXCLUDED.label_barrier, touch_type = EXCLUDED.touch_type,
				label_meta = EXCLUDED.label_meta,
				return_1d = EXCLUDED.return_1d, return_3d = EXCLUDED.return_3d,
				return_5d = EXCLUDED.return_5d, return_10d = EXCLUDED.return_10d,
				return_20d = EXCLUDED.return_20d,
				label_excess_5d = EXCLUDED.label_excess_5d,
				label_excess_10d = EXCLUDED.label_excess_10d,
				label_excess_20d = EXCLUDED.label_excess_20d,
				target_mfe = EXCLUDED.target_mfe, target_mae = EXCLUDED.target_mae,
				uniqueness = EXCLUDED.uniqueness, label_version = EXCLUDED.label_version,
				updated_at = CURRENT_TIMESTAMP`
		for _, r := range rows {
			if _, err := tx.Exec(ctx, q,
				r.SignalID, r.Ticker, r.SignalDate, r.Entry, r.ATR14, r.ATR14Pct,
				r.BarrierK, r.Upper, r.Lower, r.T1Date, r.DaysToT1,
				r.LabelBarrier, r.TouchType, r.LabelMeta,
				r.Ret1D, r.Ret3D, r.Ret5D, r.Ret10D, r.Ret20D,
				r.Excess5D, r.Excess10D, r.Excess20D,
				r.TargetMFE, r.TargetMAE, r.Uniqueness, r.Version); err != nil {
				return rep, fmt.Errorf("upsert ml_labels %s: %w", r.SignalID, err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return rep, err
		}
	}
	rep.DurationMS = time.Since(started).Milliseconds()
	return rep, nil
}

func appendLimited(list []string, s string) []string {
	if len(list) >= 10 {
		return list
	}
	return append(list, s)
}

// computeATR fills Wilder EMA(alpha=1/14, min_periods=14) of true range,
// falling back to the 14-bar mean of high-low exactly like the Python port.
func computeATR(rows []candle) {
	const period = 14
	alpha := 1.0 / float64(period)
	tr := make([]float64, len(rows))
	hl := make([]float64, len(rows))
	for i := range rows {
		hl[i] = rows[i].High - rows[i].Low
		tr[i] = hl[i]
		if i > 0 {
			prev := rows[i-1].Close
			a := math.Abs(rows[i].High - prev)
			b := math.Abs(rows[i].Low - prev)
			if a > tr[i] {
				tr[i] = a
			}
			if b > tr[i] {
				tr[i] = b
			}
		}
	}
	ew := make([]float64, len(rows))
	for i := range rows {
		if i == 0 {
			ew[i] = tr[i]
		} else {
			ew[i] = (1-alpha)*ew[i-1] + alpha*tr[i]
		}
	}
	// rolling mean of hl over 14 bars
	roll := make([]float64, len(rows))
	sum := 0.0
	for i := range rows {
		sum += hl[i]
		if i >= period {
			sum -= hl[i-period]
		}
		if i >= period-1 {
			roll[i] = sum / float64(period)
		} else {
			roll[i] = math.NaN()
		}
	}
	for i := range rows {
		if i >= period-1 {
			rows[i].ATR = ew[i]
			rows[i].ATRok = true
		} else if !math.IsNaN(roll[i]) {
			rows[i].ATR = roll[i]
			rows[i].ATRok = true
		}
	}
}

func scanBarriers(horizon []candle, upper, lower float64) (*int, string, time.Time, int) {
	for i, row := range horizon {
		hitUpper := row.High >= upper
		hitLower := row.Low <= lower
		idx := i + 1
		if hitUpper && hitLower {
			if math.Abs(row.Open-upper) < math.Abs(row.Open-lower) {
				v := 1
				return &v, "BOTH_UPPER", row.Date, idx
			}
			v := -1
			return &v, "BOTH_LOWER", row.Date, idx
		}
		if hitUpper {
			v := 1
			return &v, "UPPER", row.Date, idx
		}
		if hitLower {
			v := -1
			return &v, "LOWER", row.Date, idx
		}
	}
	return nil, "TIMEOUT", time.Time{}, 0
}

func computeMFEMAE(horizon []candle, entry float64) (float64, float64) {
	if len(horizon) == 0 {
		return 0, 0
	}
	maxHi := horizon[0].High
	minLo := horizon[0].Low
	for _, c := range horizon[1:] {
		if c.High > maxHi {
			maxHi = c.High
		}
		if c.Low < minLo {
			minLo = c.Low
		}
	}
	return roundTo(((maxHi-entry)/entry)*100.0, 4), roundTo(((minLo-entry)/entry)*100.0, 4)
}

// String helps tests render touch distribution deterministically.
func (r Report) String() string {
	var parts []string
	keys := make([]string, 0, len(r.TouchTypes))
	for k := range r.TouchTypes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, r.TouchTypes[k]))
	}
	return strings.Join(parts, ",")
}
