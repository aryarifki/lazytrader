// Package features ports SMtracker tools/build_ml_features.py +
// src/idx_bandarmology/ml_feature_extractor.py into LazyTrader: builds the
// point-in-time feature store public.ml_features (F1..F7) for historical
// signals and for the liquid universe, idempotently.
package features

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Options mirrors the Python CLI flags.
type Options struct {
	Version    string
	Mode       string // signals | universe | all
	TopTickers int
	Days       int
	DryRun     bool
}

// Report summarizes one feature-store run.
type Report struct {
	SignalsRows  int            `json:"signals_rows"`
	UniverseRows int            `json:"universe_rows"`
	SignalsMeta  map[string]any `json:"signals_meta,omitempty"`
	UniverseMeta map[string]any `json:"universe_meta,omitempty"`
	NullRates    map[string]any `json:"null_rates,omitempty"`
	DurationMS   int64          `json:"duration_ms"`
	DryRun       bool           `json:"dry_run"`
}

// rnd mirrors Python round() (half-to-even) via shortest-formatted decimals.
func rnd(v float64, digits int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	f, err := strconv.ParseFloat(strconv.FormatFloat(v, 'f', digits, 64), 64)
	if err != nil {
		return v
	}
	return f
}

func fptr(v float64, digits int) *float64 {
	f := rnd(v, digits)
	return &f
}

type bar struct {
	Date   time.Time
	Open   float64
	High   float64
	Low    float64
	Close  float64
	Volume float64
	Value  float64
	FBuy   float64
	FSell  float64
}

type baRow struct {
	Date time.Time
	Code string
	Buy  float64
	Sell float64
}

type bfRow struct {
	Date    time.Time
	Foreign float64
	Total   float64
}

type momRow struct {
	Period                                              time.Time
	Published                                           time.Time
	ForeignNamed, ForeignHidden, Retail, LocalNonRetail float64
	SidMom, SidPct                                      float64
	HasSid                                              bool
}

type t5Row struct {
	Date  time.Time
	Buy   bool
	Value float64
}

type idxPoint struct {
	Date  time.Time
	Close float64
}

type mmdRow struct {
	Date      time.Time
	RetailNet float64
	Pearson   float64
	Foreign   float64
}

type shInfo struct {
	FreeFloat float64
	HHI       float64
}

type dataset struct {
	prices   map[string][]bar
	ba       map[string][]baRow
	bf       map[string][]bfRow
	mom      map[string][]momRow
	t5       map[string][]t5Row
	mmd      map[string][]mmdRow
	sh       map[string]shInfo
	taxonomy map[string]string
	ihsg     []idxPoint
}

// row is one ml_features record; nil pointers map to SQL NULL.
type row struct {
	Ticker string
	AsOf   time.Time
	// F1
	Ret1, Ret5, Ret10, Ret20, Ret60 *float64
	RSI14, MFI14, CMF14, ATR14      *float64
	ATRPct, RVOL20                  *float64
	DistMA20, DistMA50, DistMA200   *float64
	Range52w, VwapDist180, VolNode  *float64
	// F2
	NetTop3, NetTop5, BrokerHHI, Persist5d *float64
	ForeignNetPct1d, ForeignNetPct5d       *float64
	RetailNetPct, InstNetPct               *float64
	ActiveBrokers20d                       *int
	BrokerFlowMissing                      bool
	// F3
	ForeignZ, CumForeign5d, CumForeign20d *float64
	FPScore                               *float64
	// F4
	ForeignNamed, ForeignHidden, RetailPct, LocalNonRetail *float64
	SidMom, SidPct, T5Net20d                               *float64
	FreeFloat, HolderHHI                                   *float64
	OwnershipAsOf                                          *time.Time
	OwnershipMissing                                       bool
	// F5
	IHSGRet5d, IHSGRet20d *float64
	IHSGAboveMA50         *bool
	IHSGAboveMA200        *bool
	MarketStateOrd        *int
	// F6
	WyckoffOrd, VCPOrd     *int
	TargetRR, TPPct, SLPct *float64
	// F7
	MMDRetailNet, MMDPearson, MMDForeign *float64
	MMDMissing                           bool
}

// Build runs the requested feature-store modes.
func Build(ctx context.Context, db *pgxpool.Pool, opt Options) (Report, error) {
	started := time.Now()
	if opt.Version == "" {
		opt.Version = "v2.0"
	}
	if opt.Mode == "" {
		opt.Mode = "signals"
	}
	if opt.TopTickers <= 0 {
		opt.TopTickers = 200
	}
	if opt.Days <= 0 {
		opt.Days = 250
	}
	rep := Report{DryRun: opt.DryRun}
	if opt.Mode == "signals" || opt.Mode == "all" {
		n, meta, err := buildSignals(ctx, db, opt)
		if err != nil {
			return rep, err
		}
		rep.SignalsRows, rep.SignalsMeta = n, meta
	}
	if opt.Mode == "universe" || opt.Mode == "all" {
		n, meta, err := buildUniverse(ctx, db, opt)
		if err != nil {
			return rep, err
		}
		rep.UniverseRows, rep.UniverseMeta = n, meta
	}
	if rates, err := nullRates(ctx, db, opt.Version); err == nil {
		rep.NullRates = rates
	}
	rep.DurationMS = time.Since(started).Milliseconds()
	return rep, nil
}

func loadDataset(ctx context.Context, db *pgxpool.Pool, tickers []string, minDate time.Time) (*dataset, error) {
	ds := &dataset{
		prices:   map[string][]bar{},
		ba:       map[string][]baRow{},
		bf:       map[string][]bfRow{},
		mom:      map[string][]momRow{},
		t5:       map[string][]t5Row{},
		mmd:      map[string][]mmdRow{},
		sh:       map[string]shInfo{},
		taxonomy: map[string]string{},
	}
	rows, err := db.Query(ctx, `SELECT code, category FROM public.broker_taxonomy`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var code, cat string
		if err := rows.Scan(&code, &cat); err != nil {
			rows.Close()
			return nil, err
		}
		ds.taxonomy[code] = cat
	}
	rows.Close()

	rows, err = db.Query(ctx, `
		SELECT ticker, COALESCE(SUM(CASE WHEN is_controlling THEN pct ELSE 0 END),0)::double precision,
		       COALESCE(SUM(POWER(pct/100.0,2)),0)::double precision
		FROM public.company_shareholders WHERE ticker = ANY($1) GROUP BY ticker`, tickers)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var tk string
		var ctrl, hhi float64
		if err := rows.Scan(&tk, &ctrl, &hhi); err != nil {
			rows.Close()
			return nil, err
		}
		ds.sh[tk] = shInfo{FreeFloat: rnd(math.Max(100.0-ctrl, 0), 2), HHI: rnd(hhi, 4)}
	}
	rows.Close()

	priceStart := minDate.AddDate(0, 0, -450)
	rows, err = db.Query(ctx, `
		SELECT ticker, date, open::double precision, high::double precision, low::double precision,
		       close::double precision, volume::double precision, value::double precision,
		       foreign_buy::double precision, foreign_sell::double precision
		FROM public.prices
		WHERE ticker = ANY($1) AND date >= $2 AND close > 0 AND high > 0 AND low > 0
		ORDER BY ticker, date ASC`, tickers, priceStart)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var tk string
		var b bar
		var o, h, l, c, v, val, fb, fs *float64
		if err := rows.Scan(&tk, &b.Date, &o, &h, &l, &c, &v, &val, &fb, &fs); err != nil {
			rows.Close()
			return nil, err
		}
		b.Open, b.High, b.Low, b.Close = dval(o), dval(h), dval(l), dval(c)
		b.Volume, b.Value, b.FBuy, b.FSell = dval(v), dval(val), dval(fb), dval(fs)
		ds.prices[tk] = append(ds.prices[tk], b)
	}
	rows.Close()

	rows, err = db.Query(ctx, `
		SELECT ticker, date, broker_code, COALESCE(buy_value,0)::double precision,
		       COALESCE(sell_value,0)::double precision
		FROM public.broker_activity
		WHERE ticker = ANY($1) AND date >= $2
		ORDER BY ticker, date ASC`, tickers, minDate.AddDate(0, 0, -45))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var tk string
		var r baRow
		if err := rows.Scan(&tk, &r.Date, &r.Code, &r.Buy, &r.Sell); err != nil {
			rows.Close()
			return nil, err
		}
		ds.ba[tk] = append(ds.ba[tk], r)
	}
	rows.Close()

	rows, err = db.Query(ctx, `
		SELECT ticker, date, COALESCE(foreign_net_broker,0)::double precision,
		       COALESCE(total_value,0)::double precision
		FROM public.broker_flow
		WHERE ticker = ANY($1) AND date >= $2
		ORDER BY ticker, date ASC`, tickers, minDate.AddDate(0, 0, -60))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var tk string
		var r bfRow
		if err := rows.Scan(&tk, &r.Date, &r.Foreign, &r.Total); err != nil {
			rows.Close()
			return nil, err
		}
		ds.bf[tk] = append(ds.bf[tk], r)
	}
	rows.Close()

	rows, err = db.Query(ctx, `
		SELECT ticker, period_date, published_at, foreign_named_pct::double precision,
		       foreign_hidden_pct::double precision, retail_pct::double precision,
		       local_non_retail_pct::double precision, sid_change_mom::double precision,
		       sid_change_pct::double precision
		FROM public.monthly_ownership_metrics
		WHERE ticker = ANY($1) AND COALESCE(is_valid, TRUE)
		ORDER BY ticker, period_date ASC`, tickers)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var tk string
		var r momRow
		var pub *time.Time
		var fn, fh, rp, ln, sm, sp *float64
		if err := rows.Scan(&tk, &r.Period, &pub, &fn, &fh, &rp, &ln, &sm, &sp); err != nil {
			rows.Close()
			return nil, err
		}
		if pub != nil {
			r.Published = *pub
		} else {
			r.Published = r.Period
		}
		r.ForeignNamed, r.ForeignHidden, r.Retail, r.LocalNonRetail = dval(fn), dval(fh), dval(rp), dval(ln)
		if sm != nil {
			r.SidMom = *sm
		}
		if sp != nil {
			r.SidPct = *sp
			r.HasSid = true
		}
		ds.mom[tk] = append(ds.mom[tk], r)
	}
	rows.Close()

	rows, err = db.Query(ctx, `
		SELECT ticker, movement_date, action, COALESCE(value_m,0)::double precision
		FROM ownership_staging.v_t5_transactions
		WHERE ticker = ANY($1) AND movement_date >= $2
		ORDER BY ticker, movement_date ASC`, tickers, minDate.AddDate(0, 0, -60))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var tk string
		var r t5Row
		var action *string
		if err := rows.Scan(&tk, &r.Date, &action, &r.Value); err != nil {
			rows.Close()
			return nil, err
		}
		r.Buy = action != nil && strings.EqualFold(*action, "BUY")
		ds.t5[tk] = append(ds.t5[tk], r)
	}
	rows.Close()

	rows, err = db.Query(ctx, `
		SELECT date, close::double precision FROM public.idx_index_summary
		WHERE index_code = 'COMPOSITE' AND date >= $1 ORDER BY date ASC`, priceStart)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p idxPoint
		if err := rows.Scan(&p.Date, &p.Close); err != nil {
			rows.Close()
			return nil, err
		}
		if p.Close > 0 {
			ds.ihsg = append(ds.ihsg, p)
		}
	}
	rows.Close()

	rows, err = db.Query(ctx, `
		SELECT ticker, date_iso, COALESCE(mmd_retail_net_ratio,0)::double precision,
		       COALESCE(mmd_pearson_20d,0)::double precision,
		       COALESCE(ff_partisipasi_asing,0)::double precision
		FROM terminal_engine.mmd_daily_features
		WHERE ticker = ANY($1) AND date_iso >= $2
		ORDER BY ticker, date_iso ASC`, tickers, minDate.AddDate(0, 0, -30))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var tk string
		var r mmdRow
		if err := rows.Scan(&tk, &r.Date, &r.RetailNet, &r.Pearson, &r.Foreign); err != nil {
			rows.Close()
			return nil, err
		}
		ds.mmd[tk] = append(ds.mmd[tk], r)
	}
	rows.Close()
	return ds, rows.Err()
}

func dval(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

type signalRow struct {
	ID     string
	Ticker string
	Date   time.Time
	Entry  float64
	TP, SL *float64
	Snap   map[string]any
}

func buildSignals(ctx context.Context, db *pgxpool.Pool, opt Options) (int, map[string]any, error) {
	rows, err := db.Query(ctx, `
		SELECT id, ticker, signal_date, entry_price::double precision,
		       tp_price::double precision, sl_price::double precision, features_snapshot
		FROM public.signals ORDER BY signal_date ASC, id ASC`)
	if err != nil {
		return 0, nil, err
	}
	var sigs []signalRow
	tickerSet := map[string]struct{}{}
	var minDate time.Time
	for rows.Next() {
		var s signalRow
		var snap []byte
		if err := rows.Scan(&s.ID, &s.Ticker, &s.Date, &s.Entry, &s.TP, &s.SL, &snap); err != nil {
			rows.Close()
			return 0, nil, err
		}
		s.Snap = parseSnap(snap)
		if minDate.IsZero() || s.Date.Before(minDate) {
			minDate = s.Date
		}
		tickerSet[s.Ticker] = struct{}{}
		sigs = append(sigs, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, nil, err
	}
	if len(sigs) == 0 {
		return 0, map[string]any{"signals": 0}, nil
	}
	tickers := sortedKeys(tickerSet)
	ds, err := loadDataset(ctx, db, tickers, minDate)
	if err != nil {
		return 0, nil, err
	}
	out := make([]row, 0, len(sigs))
	for _, s := range sigs {
		if len(ds.prices[s.Ticker]) == 0 {
			continue
		}
		r := buildRow(ds, s.Ticker, s.Date)
		applySetup(&r, s)
		out = append(out, r)
	}
	if !opt.DryRun {
		if err := upsert(ctx, db, out, opt.Version); err != nil {
			return 0, nil, err
		}
	}
	meta := map[string]any{"signals": len(sigs), "rows": len(out), "tickers": len(tickers),
		"min_date": minDate.Format("2006-01-02")}
	return len(out), meta, nil
}

func buildUniverse(ctx context.Context, db *pgxpool.Pool, opt Options) (int, map[string]any, error) {
	rows, err := db.Query(ctx, `
		SELECT ticker FROM public.prices
		WHERE date >= CURRENT_DATE - INTERVAL '365 days'
		GROUP BY ticker
		HAVING COUNT(*) >= 120 AND AVG(value) >= 500000000
		ORDER BY AVG(value) DESC LIMIT $1`, opt.TopTickers)
	if err != nil {
		return 0, nil, err
	}
	var tickers []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			rows.Close()
			return 0, nil, err
		}
		tickers = append(tickers, t)
	}
	rows.Close()
	if len(tickers) == 0 {
		return 0, map[string]any{"tickers": 0}, nil
	}
	rows, err = db.Query(ctx, `
		SELECT date FROM public.idx_index_summary WHERE index_code = 'COMPOSITE'
		ORDER BY date DESC LIMIT $1`, opt.Days)
	if err != nil {
		return 0, nil, err
	}
	var dates []time.Time
	for rows.Next() {
		var d time.Time
		if err := rows.Scan(&d); err != nil {
			rows.Close()
			return 0, nil, err
		}
		dates = append(dates, d)
	}
	rows.Close()
	if len(dates) == 0 {
		return 0, map[string]any{"tickers": len(tickers), "dates": 0}, nil
	}
	sort.Slice(dates, func(i, j int) bool { return dates[i].Before(dates[j]) })
	ds, err := loadDataset(ctx, db, tickers, dates[0])
	if err != nil {
		return 0, nil, err
	}
	macro := map[string]row{}
	for _, d := range dates {
		r := row{}
		applyMacro(&r, ds, d)
		macro[d.Format("2006-01-02")] = r
	}
	out := make([]row, 0, len(tickers)*len(dates))
	for _, tk := range tickers {
		traded := map[string]struct{}{}
		for _, b := range ds.prices[tk] {
			traded[b.Date.Format("2006-01-02")] = struct{}{}
		}
		for _, d := range dates {
			if _, ok := traded[d.Format("2006-01-02")]; !ok {
				continue
			}
			r := buildRow(ds, tk, d)
			if m, ok := macro[d.Format("2006-01-02")]; ok {
				r.IHSGRet5d, r.IHSGRet20d = m.IHSGRet5d, m.IHSGRet20d
				r.IHSGAboveMA50, r.IHSGAboveMA200 = m.IHSGAboveMA50, m.IHSGAboveMA200
				r.MarketStateOrd = m.MarketStateOrd
			}
			zero := 0
			rr, tp, sl := 2.0, 10.0, 5.0
			r.WyckoffOrd, r.VCPOrd = &zero, &zero
			r.TargetRR, r.TPPct, r.SLPct = &rr, &tp, &sl
			out = append(out, r)
		}
	}
	if !opt.DryRun {
		if err := upsert(ctx, db, out, opt.Version); err != nil {
			return 0, nil, err
		}
	}
	meta := map[string]any{"tickers": len(tickers), "dates": len(dates),
		"from": dates[0].Format("2006-01-02"), "to": dates[len(dates)-1].Format("2006-01-02"), "rows": len(out)}
	return len(out), meta, nil
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func parseSnap(raw []byte) map[string]any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return map[string]any{}
	}
	return m
}

// buildRow assembles F1..F5 + F7 for one (ticker, as_of).
func buildRow(ds *dataset, tk string, asOf time.Time) row {
	r := row{Ticker: tk, AsOf: asOf}
	applyF1(&r, ds.prices[tk], asOf)
	applyF2(&r, ds.ba[tk], ds.bf[tk], ds.taxonomy, asOf)
	applyF3(&r, ds.prices[tk], ds.bf[tk], asOf)
	applyF4(&r, ds.mom[tk], ds.t5[tk], ds.sh[tk], asOf)
	applyMacro(&r, ds, asOf)
	applyF7(&r, ds.mmd[tk], asOf)
	return r
}

func applyF1(r *row, bars []bar, asOf time.Time) {
	sub := make([]bar, 0, len(bars))
	for _, b := range bars {
		if !b.Date.After(asOf) {
			sub = append(sub, b)
		}
	}
	n := len(sub)
	if n == 0 {
		return
	}
	cur := sub[n-1]
	pClose, pVol := cur.Close, cur.Volume
	safeRet := func(offset int) *float64 {
		if n <= offset {
			return nil
		}
		base := sub[n-offset-1].Close
		if base <= 0 {
			return nil
		}
		return fptr(pClose/base-1.0, 4)
	}
	r.Ret1 = safeRet(1)
	if r.Ret1 == nil {
		z := 0.0
		r.Ret1 = &z
	}
	r.Ret5, r.Ret10, r.Ret20, r.Ret60 = safeRet(5), safeRet(10), safeRet(20), safeRet(60)

	// True range + Wilder ATR14 with 14-bar high-low mean fallback.
	tr := make([]float64, n)
	hl := make([]float64, n)
	for i := range sub {
		hl[i] = sub[i].High - sub[i].Low
		tr[i] = hl[i]
		if i > 0 {
			prev := sub[i-1].Close
			tr[i] = math.Max(tr[i], math.Max(math.Abs(sub[i].High-prev), math.Abs(sub[i].Low-prev)))
		}
	}
	const period = 14
	alpha := 1.0 / float64(period)
	ew := make([]float64, n)
	for i := range tr {
		if i == 0 {
			ew[i] = tr[i]
		} else {
			ew[i] = (1-alpha)*ew[i-1] + alpha*tr[i]
		}
	}
	atr := pClose * 0.03
	if n >= period {
		atr = ew[n-1]
	} else {
		sum := 0.0
		for _, v := range hl {
			sum += v
		}
		atr = sum / float64(n)
	}
	r.ATR14 = fptr(atr, 2)
	r.ATRPct = fptr((atr/math.Max(pClose, 1.0))*100.0, 4)

	// RSI14 (Wilder) with monotonic guards.
	rsi := 50.0
	if n >= 15 {
		ag, al := 0.0, 0.0
		for i := 1; i < n; i++ {
			d := sub[i].Close - sub[i-1].Close
			g, l := math.Max(d, 0), math.Max(-d, 0)
			if i == 1 {
				ag, al = g, l
			} else {
				ag = (1-alpha)*ag + alpha*g
				al = (1-alpha)*al + alpha*l
			}
		}
		switch {
		case al == 0 && ag > 0:
			rsi = 100.0
		case ag == 0 && al > 0:
			rsi = 0.0
		case al == 0 && ag == 0:
			rsi = 50.0
		default:
			rsi = rnd(100.0-(100.0/(1.0+ag/al)), 2)
		}
	}
	r.RSI14 = fptr(rsi, 2)

	// MFI14.
	mfi := 50.0
	if n >= 15 {
		pmf, nmf := 0.0, 0.0
		start := n - 14
		for i := start; i < n; i++ {
			tp := (sub[i].High + sub[i].Low + sub[i].Close) / 3.0
			prevTp := (sub[i-1].High + sub[i-1].Low + sub[i-1].Close) / 3.0
			mf := tp * sub[i].Volume
			if tp > prevTp {
				pmf += mf
			} else if tp < prevTp {
				nmf += mf
			}
		}
		switch {
		case nmf == 0 && pmf > 0:
			mfi = 100.0
		case pmf == 0 && nmf > 0:
			mfi = 0.0
		case nmf == 0 && pmf == 0:
			mfi = 50.0
		default:
			mfi = rnd(100.0-(100.0/(1.0+pmf/nmf)), 2)
		}
	}
	r.MFI14 = fptr(mfi, 2)

	// CMF14.
	cmf := 0.0
	if n >= period {
		mfSum, volSum := 0.0, 0.0
		for i := n - period; i < n; i++ {
			b := sub[i]
			hlr := b.High - b.Low
			mult := 0.0
			if hlr != 0 {
				mult = ((b.Close - b.Low) - (b.High - b.Close)) / hlr
			}
			mfSum += mult * b.Volume
			volSum += b.Volume
		}
		if volSum > 0 {
			cmf = rnd(mfSum/volSum, 4)
		}
	}
	r.CMF14 = fptr(cmf, 4)

	volMean := 0.0
	if n >= 20 {
		for _, b := range sub[n-20:] {
			volMean += b.Volume
		}
		volMean /= 20
	} else {
		for _, b := range sub {
			volMean += b.Volume
		}
		volMean /= float64(n)
	}
	r.RVOL20 = fptr(pVol/math.Max(volMean, 1.0), 2)

	meanTail := func(k int) float64 {
		if n >= k {
			s := 0.0
			for _, b := range sub[n-k:] {
				s += b.Close
			}
			return s / float64(k)
		}
		return pClose
	}
	r.DistMA20 = fptr(pClose/math.Max(meanTail(20), 1e-9)-1.0, 4)
	r.DistMA50 = fptr(pClose/math.Max(meanTail(50), 1e-9)-1.0, 4)
	r.DistMA200 = fptr(pClose/math.Max(meanTail(200), 1e-9)-1.0, 4)

	tail := sub
	if n > 252 {
		tail = sub[n-252:]
	}
	hi, lo := tail[0].High, tail[0].Low
	for _, b := range tail {
		hi = math.Max(hi, b.High)
		lo = math.Min(lo, b.Low)
	}
	r.Range52w = fptr(((pClose-lo)/math.Max(hi-lo, 1e-9))*100.0, 2)

	sub180 := sub
	if n > 180 {
		sub180 = sub[n-180:]
	}
	totVal, totVol := 0.0, 0.0
	for _, b := range sub180 {
		totVal += b.Value
		totVol += b.Volume
	}
	if totVal <= 0 {
		totVal = 0
		for _, b := range sub180 {
			totVal += b.Close * b.Volume
		}
	}
	vwap := pClose
	if totVol > 0 {
		vwap = totVal / totVol
	}
	r.VwapDist180 = fptr(pClose/math.Max(vwap, 1e-9)-1.0, 4)

	hhi := 0.20
	if len(sub180) >= 10 {
		pMin, pMax := sub180[0].Low, sub180[0].High
		for _, b := range sub180 {
			pMin = math.Min(pMin, b.Low)
			pMax = math.Max(pMax, b.High)
		}
		if pMax > pMin {
			counts := make([]float64, 5)
			width := (pMax - pMin) / 5.0
			for _, b := range sub180 {
				idx := int((b.Close - pMin) / width)
				if idx > 4 {
					idx = 4
				}
				if idx < 0 {
					idx = 0
				}
				counts[idx] += b.Volume
			}
			tot := 0.0
			for _, c := range counts {
				tot += c
			}
			if tot > 0 {
				sum := 0.0
				for _, c := range counts {
					sh := c / tot
					sum += sh * sh
				}
				hhi = rnd(sum, 4)
			}
		}
	}
	r.VolNode = fptr(hhi, 4)
}

func applyF2(r *row, ba []baRow, bf []bfRow, taxonomy map[string]string, asOf time.Time) {
	var baSub []baRow
	var latest time.Time
	for _, x := range ba {
		if !x.Date.After(asOf) {
			baSub = append(baSub, x)
			if x.Date.After(latest) {
				latest = x.Date
			}
		}
	}
	var bfSub []bfRow
	for _, x := range bf {
		if !x.Date.After(asOf) {
			bfSub = append(bfSub, x)
		}
	}
	if len(baSub) == 0 && len(bfSub) == 0 {
		r.BrokerFlowMissing = true
		return
	}
	var today []baRow
	if len(baSub) > 0 && int(asOf.Sub(latest).Hours()/24) <= 4 {
		for _, x := range baSub {
			if x.Date.Equal(latest) {
				today = append(today, x)
			}
		}
	}
	if len(today) > 0 {
		type agg struct{ buy, sell float64 }
		byBroker := map[string]*agg{}
		for _, x := range today {
			a := byBroker[x.Code]
			if a == nil {
				a = &agg{}
				byBroker[x.Code] = a
			}
			a.buy += x.Buy
			a.sell += x.Sell
		}
		type netRow struct {
			code      string
			net, turn float64
		}
		nets := make([]netRow, 0, len(byBroker))
		totalTurnover := 0.0
		for code, a := range byBroker {
			nets = append(nets, netRow{code: code, net: a.buy - a.sell, turn: a.buy + a.sell})
			totalTurnover += a.buy + a.sell
		}
		totalTurnover /= 2.0
		topBuy := func(k int) float64 {
			sorted := append([]netRow(nil), nets...)
			sort.Slice(sorted, func(i, j int) bool { return sorted[i].net > sorted[j].net })
			s, count := 0.0, 0
			for _, nr := range sorted {
				if count >= k || nr.net <= 0 {
					break
				}
				s += nr.net
				count++
			}
			return s
		}
		topSell := func(k int) float64 {
			sorted := append([]netRow(nil), nets...)
			sort.Slice(sorted, func(i, j int) bool { return sorted[i].net < sorted[j].net })
			s, count := 0.0, 0
			for _, nr := range sorted {
				if count >= k || nr.net >= 0 {
					break
				}
				s += -nr.net
				count++
			}
			return s
		}
		topSum := func(k int, positive bool) float64 {
			if positive {
				return topBuy(k)
			}
			return topSell(k)
		}
		den := math.Max(totalTurnover, 1.0)
		r.NetTop3 = fptr((topSum(3, true)-topSum(3, false))/den*100.0, 2)
		r.NetTop5 = fptr((topSum(5, true)-topSum(5, false))/den*100.0, 2)
		absSum := 0.0
		for _, nr := range nets {
			absSum += math.Abs(nr.net)
		}
		hhi := 0.0
		if absSum > 0 {
			for _, nr := range nets {
				sh := math.Abs(nr.net) / absSum
				hhi += sh * sh
			}
		}
		r.BrokerHHI = fptr(hhi, 4)
		retNet, instNet := 0.0, 0.0
		for _, nr := range nets {
			cat, ok := taxonomy[nr.code]
			if !ok {
				cat = "institusi"
			}
			switch cat {
			case "retail":
				retNet += nr.net
			case "institusi", "semi_institusi":
				instNet += nr.net
			}
		}
		r.RetailNetPct = fptr(retNet/den*100.0, 2)
		r.InstNetPct = fptr(instNet/den*100.0, 2)
	}
	if len(bfSub) > 0 {
		last := bfSub[len(bfSub)-1]
		r.ForeignNetPct1d = fptr(last.Foreign/math.Max(last.Total, 1.0)*100.0, 2)
		sub5 := bfSub
		if len(sub5) > 5 {
			sub5 = sub5[len(sub5)-5:]
		}
		fNet, tVal, pos := 0.0, 0.0, 0
		for _, x := range sub5 {
			fNet += x.Foreign
			tVal += x.Total
			if x.Foreign > 0 {
				pos++
			}
		}
		r.ForeignNetPct5d = fptr(fNet/math.Max(tVal, 1.0)*100.0, 2)
		r.Persist5d = fptr(float64(pos)/float64(len(sub5)), 2)
	}
	if len(baSub) > 0 {
		seen := map[string]struct{}{}
		var dates []time.Time
		for _, x := range baSub {
			if _, ok := seen[x.Date.Format("2006-01-02")]; !ok {
				seen[x.Date.Format("2006-01-02")] = struct{}{}
				dates = append(dates, x.Date)
			}
		}
		sort.Slice(dates, func(i, j int) bool { return dates[i].Before(dates[j]) })
		if len(dates) > 20 {
			dates = dates[len(dates)-20:]
		}
		keep := map[string]struct{}{}
		for _, d := range dates {
			keep[d.Format("2006-01-02")] = struct{}{}
		}
		days := map[string]map[string]struct{}{}
		for _, x := range baSub {
			k := x.Date.Format("2006-01-02")
			if _, ok := keep[k]; !ok {
				continue
			}
			if days[x.Code] == nil {
				days[x.Code] = map[string]struct{}{}
			}
			days[x.Code][k] = struct{}{}
		}
		active := 0
		for _, ds := range days {
			if len(ds) >= 5 {
				active++
			}
		}
		r.ActiveBrokers20d = &active
	}
}

func applyF3(r *row, bars []bar, bf []bfRow, asOf time.Time) {
	var bfSub []bfRow
	for _, x := range bf {
		if !x.Date.After(asOf) {
			bfSub = append(bfSub, x)
		}
	}
	if len(bfSub) >= 5 {
		cur := bfSub[len(bfSub)-1].Foreign
		var baseline []float64
		if len(bfSub) >= 6 {
			end := len(bfSub) - 1
			start := end - 20
			if start < 0 {
				start = 0
			}
			for _, x := range bfSub[start:end] {
				baseline = append(baseline, x.Foreign)
			}
		} else {
			for _, x := range bfSub[:len(bfSub)-1] {
				baseline = append(baseline, x.Foreign)
			}
		}
		mu, sd := 0.0, 0.0
		if len(baseline) > 0 {
			for _, v := range baseline {
				mu += v
			}
			mu /= float64(len(baseline))
		}
		if len(baseline) >= 2 {
			for _, v := range baseline {
				sd += (v - mu) * (v - mu)
			}
			sd = math.Sqrt(sd / float64(len(baseline)-1))
		}
		z := 0.0
		if sd > 0 {
			z = rnd(math.Max(-6.0, math.Min(6.0, (cur-mu)/sd)), 2)
		}
		r.ForeignZ = &z
		sum5, sum20 := 0.0, 0.0
		for i := len(bfSub) - 1; i >= 0 && i >= len(bfSub)-20; i-- {
			if i >= len(bfSub)-5 {
				sum5 += bfSub[i].Foreign
			}
			sum20 += bfSub[i].Foreign
		}
		r.CumForeign5d = fptr(sum5/1e9, 2)
		r.CumForeign20d = fptr(sum20/1e9, 2)
	}
	var sub []bar
	for _, b := range bars {
		if !b.Date.After(asOf) {
			sub = append(sub, b)
		}
	}
	if len(sub) > 20 {
		sub = sub[len(sub)-20:]
	}
	if len(sub) >= 5 {
		totVol, totFB, totFS := 0.0, 0.0, 0.0
		for _, b := range sub {
			totVol += b.Volume
			totFB += b.FBuy
			totFS += b.FSell
		}
		if totVol > 0 {
			v := (totFB + totFS) / (2.0 * totVol) * 100.0
			r.FPScore = fptr(math.Max(0, math.Min(100, v)), 2)
		}
	}
}

func applyF4(r *row, mom []momRow, t5 []t5Row, sh shInfo, asOf time.Time) {
	var pit []momRow
	for _, m := range mom {
		if !m.Published.After(asOf) {
			pit = append(pit, m)
		}
	}
	if len(pit) > 0 {
		sort.Slice(pit, func(i, j int) bool { return pit[i].Period.Before(pit[j].Period) })
		last := pit[len(pit)-1]
		r.ForeignNamed = fptr(last.ForeignNamed, 2)
		r.ForeignHidden = fptr(last.ForeignHidden, 2)
		r.RetailPct = fptr(last.Retail, 2)
		r.LocalNonRetail = fptr(last.LocalNonRetail, 2)
		sm := rnd(last.SidMom, 0)
		r.SidMom = &sm
		if last.HasSid {
			r.SidPct = fptr(last.SidPct, 2)
		} else {
			z := 0.0
			r.SidPct = &z
		}
		period := last.Period
		r.OwnershipAsOf = &period
	} else {
		r.OwnershipMissing = true
	}
	net := 0.0
	from := asOf.AddDate(0, 0, -30)
	for _, x := range t5 {
		if !x.Date.After(asOf) && !x.Date.Before(from) {
			if x.Buy {
				net += x.Value
			} else {
				net -= x.Value
			}
		}
	}
	r.T5Net20d = fptr(net, 2)
	ff, hhi := 30.0, 0.35
	if sh.FreeFloat > 0 || sh.HHI > 0 {
		ff, hhi = sh.FreeFloat, sh.HHI
	}
	r.FreeFloat = &ff
	r.HolderHHI = &hhi
}

func applyMacro(r *row, ds *dataset, asOf time.Time) {
	var sub []idxPoint
	for _, p := range ds.ihsg {
		if !p.Date.After(asOf) {
			sub = append(sub, p)
		}
	}
	ret5, ret20 := 0.0, 0.0
	above50, above200 := true, true
	if len(sub) >= 5 {
		close := sub[len(sub)-1].Close
		if len(sub) >= 6 {
			ret5 = rnd((close/sub[len(sub)-6].Close-1.0)*100.0, 2)
		}
		if len(sub) >= 21 {
			ret20 = rnd((close/sub[len(sub)-21].Close-1.0)*100.0, 2)
		}
		meanTail := func(k int) float64 {
			if len(sub) >= k {
				s := 0.0
				for _, p := range sub[len(sub)-k:] {
					s += p.Close
				}
				return s / float64(k)
			}
			return close
		}
		above50 = close > meanTail(50)
		above200 = close > meanTail(200)
	}
	r.IHSGRet5d = &ret5
	r.IHSGRet20d = &ret20
	r.IHSGAboveMA50 = &above50
	r.IHSGAboveMA200 = &above200
	zero := 0
	r.MarketStateOrd = &zero
}

func applyF7(r *row, mmd []mmdRow, asOf time.Time) {
	var last *mmdRow
	for i := range mmd {
		if !mmd[i].Date.After(asOf) {
			last = &mmd[i]
		}
	}
	if last != nil && int(asOf.Sub(last.Date).Hours()/24) <= 4 {
		r.MMDRetailNet = &last.RetailNet
		r.MMDPearson = &last.Pearson
		r.MMDForeign = &last.Foreign
		return
	}
	z := 0.0
	r.MMDRetailNet, r.MMDPearson, r.MMDForeign = &z, &z, &z
	r.MMDMissing = true
}

func applySetup(r *row, s signalRow) {
	wyckoff := map[string]int{"UNKNOWN": 0, "A": 1, "B": 2, "C": 3, "D": 4, "E": 5}
	vcp := map[string]int{"NONE": 0, "C": 1, "B": 2, "A": 3}
	wp := strings.ToUpper(snapStr(s.Snap, "wp", "wyckoff_phase", "UNKNOWN"))
	vg := strings.ToUpper(snapStr(s.Snap, "vcp_grade", "NONE"))
	wo, vo := wyckoff[wp], vcp[vg]
	r.WyckoffOrd, r.VCPOrd = &wo, &vo
	entry := s.Entry
	if entry <= 0 {
		entry = 1.0
	}
	tp := dval(s.TP)
	if tp <= 0 {
		tp = entry * 1.10
	}
	sl := dval(s.SL)
	if sl <= 0 {
		sl = entry * 0.95
	}
	risk := math.Max(entry-sl, 1.0)
	gain := math.Max(tp-entry, 0)
	if ms, ok := s.Snap["market_state_ord"]; ok && ms != nil {
		if v, err := strconv.Atoi(strings.TrimSpace(fmt.Sprint(ms))); err == nil {
			r.MarketStateOrd = &v
		}
	}
	r.TargetRR = fptr(gain/risk, 2)
	r.TPPct = fptr(gain/math.Max(entry, 1e-9)*100.0, 2)
	r.SLPct = fptr(risk/math.Max(entry, 1e-9)*100.0, 2)
}

func snapStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			s := strings.TrimSpace(fmt.Sprint(v))
			if s != "" && s != "<nil>" {
				return s
			}
		}
	}
	return ""
}

const upsertSQL = `
INSERT INTO public.ml_features (
	ticker, as_of_date, feature_version,
	ret_1d, ret_5d, ret_10d, ret_20d, ret_60d,
	rsi14, mfi14, cmf14, atr14, atr_pct,
	rvol20, dist_ma20, dist_ma50, dist_ma200,
	range_52w_pct, vwap_dist_180, vol_node_hhi,
	net_ratio_top3, net_ratio_top5, broker_hhi, persistence_5d,
	foreign_net_pct_1d, foreign_net_pct_5d, retail_net_pct, institutional_net_pct, active_brokers_20d,
	foreign_zscore, cum_foreign_5d, cum_foreign_20d, fp_score,
	foreign_named_pct, foreign_hidden_pct, retail_pct, local_non_retail_pct,
	sid_change_mom, sid_change_pct, t5_net_value_20d, free_float_pct, holder_hhi, ownership_as_of,
	ihsg_ret_5d, ihsg_ret_20d, ihsg_above_ma50, ihsg_above_ma200, market_state_ord,
	wyckoff_phase_ord, vcp_grade_ord, target_rr, tp_pct, sl_pct,
	ownership_is_missing, broker_flow_is_missing,
	mmd_retail_net_ratio, mmd_pearson_20d, mmd_partisipasi_asing, mmd_is_missing
) VALUES (
	$1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,
	$21,$22,$23,$24,$25,$26,$27,$28,$29,$30,$31,$32,$33,$34,$35,$36,$37,$38,$39,$40,
	$41,$42,$43,$44,$45,$46,$47,$48,$49,$50,$51,$52,$53,$54,$55,$56,$57,$58,$59
)
ON CONFLICT (ticker, as_of_date, feature_version) DO UPDATE SET
	ret_1d = EXCLUDED.ret_1d, ret_5d = EXCLUDED.ret_5d, ret_10d = EXCLUDED.ret_10d,
	ret_20d = EXCLUDED.ret_20d, ret_60d = EXCLUDED.ret_60d,
	rsi14 = EXCLUDED.rsi14, mfi14 = EXCLUDED.mfi14, cmf14 = EXCLUDED.cmf14,
	atr14 = EXCLUDED.atr14, atr_pct = EXCLUDED.atr_pct,
	rvol20 = EXCLUDED.rvol20, dist_ma20 = EXCLUDED.dist_ma20, dist_ma50 = EXCLUDED.dist_ma50,
	dist_ma200 = EXCLUDED.dist_ma200, range_52w_pct = EXCLUDED.range_52w_pct,
	vwap_dist_180 = EXCLUDED.vwap_dist_180, vol_node_hhi = EXCLUDED.vol_node_hhi,
	net_ratio_top3 = EXCLUDED.net_ratio_top3, net_ratio_top5 = EXCLUDED.net_ratio_top5,
	broker_hhi = EXCLUDED.broker_hhi, persistence_5d = EXCLUDED.persistence_5d,
	foreign_net_pct_1d = EXCLUDED.foreign_net_pct_1d, foreign_net_pct_5d = EXCLUDED.foreign_net_pct_5d,
	retail_net_pct = EXCLUDED.retail_net_pct, institutional_net_pct = EXCLUDED.institutional_net_pct,
	active_brokers_20d = EXCLUDED.active_brokers_20d,
	foreign_zscore = EXCLUDED.foreign_zscore, cum_foreign_5d = EXCLUDED.cum_foreign_5d,
	cum_foreign_20d = EXCLUDED.cum_foreign_20d, fp_score = EXCLUDED.fp_score,
	foreign_named_pct = EXCLUDED.foreign_named_pct, foreign_hidden_pct = EXCLUDED.foreign_hidden_pct,
	retail_pct = EXCLUDED.retail_pct, local_non_retail_pct = EXCLUDED.local_non_retail_pct,
	sid_change_mom = EXCLUDED.sid_change_mom, sid_change_pct = EXCLUDED.sid_change_pct,
	t5_net_value_20d = EXCLUDED.t5_net_value_20d, free_float_pct = EXCLUDED.free_float_pct,
	holder_hhi = EXCLUDED.holder_hhi, ownership_as_of = EXCLUDED.ownership_as_of,
	ihsg_ret_5d = EXCLUDED.ihsg_ret_5d, ihsg_ret_20d = EXCLUDED.ihsg_ret_20d,
	ihsg_above_ma50 = EXCLUDED.ihsg_above_ma50, ihsg_above_ma200 = EXCLUDED.ihsg_above_ma200,
	market_state_ord = EXCLUDED.market_state_ord,
	wyckoff_phase_ord = COALESCE(ml_features.wyckoff_phase_ord, EXCLUDED.wyckoff_phase_ord),
	vcp_grade_ord = COALESCE(ml_features.vcp_grade_ord, EXCLUDED.vcp_grade_ord),
	target_rr = COALESCE(ml_features.target_rr, EXCLUDED.target_rr),
	tp_pct = COALESCE(ml_features.tp_pct, EXCLUDED.tp_pct),
	sl_pct = COALESCE(ml_features.sl_pct, EXCLUDED.sl_pct),
	ownership_is_missing = EXCLUDED.ownership_is_missing,
	broker_flow_is_missing = EXCLUDED.broker_flow_is_missing,
	mmd_retail_net_ratio = EXCLUDED.mmd_retail_net_ratio,
	mmd_pearson_20d = EXCLUDED.mmd_pearson_20d,
	mmd_partisipasi_asing = EXCLUDED.mmd_partisipasi_asing,
	mmd_is_missing = EXCLUDED.mmd_is_missing,
	updated_at = CURRENT_TIMESTAMP`

func upsert(ctx context.Context, db *pgxpool.Pool, rows []row, version string) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, r := range rows {
		var asOf *time.Time
		if !r.AsOf.IsZero() {
			t := r.AsOf
			asOf = &t
		}
		if _, err := tx.Exec(ctx, upsertSQL,
			r.Ticker, asOf, version,
			r.Ret1, r.Ret5, r.Ret10, r.Ret20, r.Ret60,
			r.RSI14, r.MFI14, r.CMF14, r.ATR14, r.ATRPct,
			r.RVOL20, r.DistMA20, r.DistMA50, r.DistMA200,
			r.Range52w, r.VwapDist180, r.VolNode,
			r.NetTop3, r.NetTop5, r.BrokerHHI, r.Persist5d,
			r.ForeignNetPct1d, r.ForeignNetPct5d, r.RetailNetPct, r.InstNetPct, r.ActiveBrokers20d,
			r.ForeignZ, r.CumForeign5d, r.CumForeign20d, r.FPScore,
			r.ForeignNamed, r.ForeignHidden, r.RetailPct, r.LocalNonRetail,
			r.SidMom, r.SidPct, r.T5Net20d, r.FreeFloat, r.HolderHHI, r.OwnershipAsOf,
			r.IHSGRet5d, r.IHSGRet20d, r.IHSGAboveMA50, r.IHSGAboveMA200, r.MarketStateOrd,
			r.WyckoffOrd, r.VCPOrd, r.TargetRR, r.TPPct, r.SLPct,
			r.OwnershipMissing, r.BrokerFlowMissing,
			r.MMDRetailNet, r.MMDPearson, r.MMDForeign, r.MMDMissing); err != nil {
			return fmt.Errorf("upsert ml_features %s %s: %w", r.Ticker, r.AsOf.Format("2006-01-02"), err)
		}
	}
	return tx.Commit(ctx)
}

func nullRates(ctx context.Context, db *pgxpool.Pool, version string) (map[string]any, error) {
	var total, nullRSI, nullATR, nullTop3, nullKSEI, nullMacro int
	err := db.QueryRow(ctx, `
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE rsi14 IS NULL),
		       COUNT(*) FILTER (WHERE atr_pct IS NULL),
		       COUNT(*) FILTER (WHERE net_ratio_top3 IS NULL),
		       COUNT(*) FILTER (WHERE retail_pct IS NULL),
		       COUNT(*) FILTER (WHERE ihsg_ret_5d IS NULL)
		FROM public.ml_features WHERE feature_version = $1`, version).
		Scan(&total, &nullRSI, &nullATR, &nullTop3, &nullKSEI, &nullMacro)
	if err != nil {
		return nil, err
	}
	rate := func(n int) float64 {
		if total == 0 {
			return 0
		}
		return rnd(float64(n)/float64(total), 4)
	}
	return map[string]any{
		"total": total, "null_rsi14": rate(nullRSI), "null_atr_pct": rate(nullATR),
		"null_net_ratio_top3": rate(nullTop3), "null_retail_pct": rate(nullKSEI),
		"null_ihsg_ret_5d": rate(nullMacro),
	}, nil
}
