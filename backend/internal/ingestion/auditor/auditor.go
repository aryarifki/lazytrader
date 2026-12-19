// Package auditor ports SMtracker auditor.py + backfill_outcomes.py:
// closes OPEN signals on TP/SL/EXPIRED and refreshes public.signal_outcomes.
package auditor

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/aryarifki/lazytrader/backend/internal/ingestion/notify"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Options configures the audit run.
type Options struct {
	DaysBack   int // outcome window in days (Python: days_back*2 cutoff)
	AllHistory bool
	OnlyActive bool
	NoSend     bool
	DryRun     bool
}

// ClosedSignal is one signal closed by the auditor.
type ClosedSignal struct {
	ID         string  `json:"id"`
	Ticker     string  `json:"ticker"`
	Status     string  `json:"status"`
	EntryPrice float64 `json:"entry_price"`
	ExitPrice  float64 `json:"exit_price"`
	DaysHeld   int     `json:"days_held"`
	ExitDate   string  `json:"exit_date"`
}

// Report summarizes the audit + outcomes refresh.
type Report struct {
	OpenSignals int            `json:"open_signals"`
	Wins        int            `json:"wins"`
	Losses      int            `json:"losses"`
	Expired     int            `json:"expired"`
	Closed      []ClosedSignal `json:"closed,omitempty"`
	Outcomes    int            `json:"outcomes"`
	Telegram    string         `json:"telegram,omitempty"`
	DurationMS  int64          `json:"duration_ms"`
	DryRun      bool           `json:"dry_run"`
}

type signal struct {
	ID         string
	Ticker     string
	SignalDate time.Time
	Entry      float64
	TP         *float64
	SL         *float64
	Features   map[string]any
	Status     string
}

type candle struct {
	Date  time.Time
	Open  *float64
	High  *float64
	Low   *float64
	Close float64
}

func roundTo(v float64, digits int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	f, err := strconv.ParseFloat(strconv.FormatFloat(v, 'f', digits, 64), 64)
	if err != nil {
		return v
	}
	return f
}

func parseFeatures(raw []byte) map[string]any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return map[string]any{}
	}
	return m
}

func featureStr(m map[string]any, keys ...string) string {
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

func maxHoldDays(feat map[string]any, fallback int) int {
	vcp := featureStr(feat, "vcp_grade")
	if vcp == "" {
		vcp = "NONE"
	}
	wp := featureStr(feat, "wp", "wyckoff_phase")
	switch {
	case vcp == "A" || wp == "E":
		return 30
	case vcp == "B" || wp == "D" || wp == "C":
		return 20
	case vcp == "C" || vcp == "NONE":
		return 15
	}
	if fallback > 0 {
		return fallback
	}
	return 20
}

func loadPrices(ctx context.Context, db *pgxpool.Pool, tickers []string, minDate time.Time) (map[string][]candle, error) {
	rows, err := db.Query(ctx, `
		SELECT ticker, date, open::double precision, high::double precision,
		       low::double precision, close::double precision
		FROM public.prices
		WHERE ticker = ANY($1) AND date >= $2
		ORDER BY ticker, date ASC`, tickers, minDate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]candle{}
	for rows.Next() {
		var tk string
		var d time.Time
		var o, h, l, c *float64
		if err := rows.Scan(&tk, &d, &o, &h, &l, &c); err != nil {
			return nil, err
		}
		if c == nil {
			continue
		}
		out[tk] = append(out[tk], candle{Date: d, Open: o, High: h, Low: l, Close: *c})
	}
	return out, rows.Err()
}

func ptrVal(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

// AuditSignals evaluates OPEN signals and updates their closed status.
func AuditSignals(ctx context.Context, db *pgxpool.Pool, opt Options) (Report, error) {
	started := time.Now()
	rep := Report{DryRun: opt.DryRun}
	rows, err := db.Query(ctx, `
		SELECT id, ticker, signal_date, entry_price::double precision,
		       tp_price::double precision, sl_price::double precision, features_snapshot
		FROM public.signals WHERE status = 'OPEN'`)
	if err != nil {
		return rep, err
	}
	var sigs []signal
	tickerSet := map[string]struct{}{}
	var minDate time.Time
	for rows.Next() {
		var s signal
		var feat []byte
		if err := rows.Scan(&s.ID, &s.Ticker, &s.SignalDate, &s.Entry, &s.TP, &s.SL, &feat); err != nil {
			rows.Close()
			return rep, err
		}
		s.Features = parseFeatures(feat)
		s.Status = "OPEN"
		if minDate.IsZero() || s.SignalDate.Before(minDate) {
			minDate = s.SignalDate
		}
		tickerSet[s.Ticker] = struct{}{}
		sigs = append(sigs, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rep, err
	}
	rep.OpenSignals = len(sigs)
	if len(sigs) == 0 {
		rep.DurationMS = time.Since(started).Milliseconds()
		rep.Telegram = sendDigest(nil, opt.NoSend || opt.DryRun)
		return rep, nil
	}
	tickers := make([]string, 0, len(tickerSet))
	for t := range tickerSet {
		tickers = append(tickers, t)
	}
	prices, err := loadPrices(ctx, db, tickers, minDate)
	if err != nil {
		return rep, err
	}
	var closed []ClosedSignal
	type upd struct {
		sig       signal
		status    string
		exitPrice float64
		exitDate  time.Time
		daysHeld  int
	}
	var updates []upd
	for _, s := range sigs {
		all := prices[s.Ticker]
		var fwd []candle
		for _, p := range all {
			if p.Date.After(s.SignalDate) && p.Close > 0 {
				fwd = append(fwd, p)
			}
		}
		if len(fwd) == 0 {
			continue
		}
		maxHold := maxHoldDays(s.Features, 20)
		window := fwd
		if len(window) > maxHold {
			window = window[:maxHold]
		}
		daysHeld := len(window)
		hitTP, hitSL := false, false
		exitPrice := window[len(window)-1].Close
		exitDate := window[len(window)-1].Date
		tpVal := ptrVal(s.TP)
		slVal := ptrVal(s.SL)
		if slVal <= 0 {
			slVal = s.Entry * 0.95
		}
		if tpVal <= 0 {
			tpVal = s.Entry * 1.10
		}
		for idx, p := range window {
			pClose := p.Close
			pHigh := ptrVal(p.High)
			if pHigh <= 0 {
				pHigh = pClose
			}
			pLow := ptrVal(p.Low)
			if pLow <= 0 {
				pLow = pClose
			}
			pOpen := ptrVal(p.Open)
			if pOpen <= 0 {
				pOpen = pClose
			}
			if pOpen <= slVal {
				hitSL = true
				exitPrice = pOpen
				exitDate = p.Date
				daysHeld = idx + 1
				break
			}
			if pOpen >= tpVal {
				hitTP = true
				exitPrice = pOpen
				exitDate = p.Date
				daysHeld = idx + 1
				break
			}
			if pLow <= slVal && pHigh >= tpVal {
				hitSL = true
				exitPrice = slVal
				exitDate = p.Date
				daysHeld = idx + 1
				break
			}
			if pHigh >= tpVal {
				hitTP = true
				exitPrice = tpVal
				exitDate = p.Date
				daysHeld = idx + 1
				break
			}
			if pLow <= slVal {
				hitSL = true
				exitPrice = slVal
				exitDate = p.Date
				daysHeld = idx + 1
				break
			}
		}
		status := ""
		switch {
		case hitTP:
			status = "WIN"
		case hitSL:
			status = "LOSS"
		case daysHeld >= maxHold:
			status = "EXPIRED"
		}
		if status == "" {
			continue
		}
		updates = append(updates, upd{sig: s, status: status, exitPrice: exitPrice, exitDate: exitDate, daysHeld: daysHeld})
		closed = append(closed, ClosedSignal{
			ID: s.ID, Ticker: s.Ticker, Status: status, EntryPrice: s.Entry,
			ExitPrice: exitPrice, DaysHeld: daysHeld, ExitDate: exitDate.Format("2006-01-02"),
		})
		switch status {
		case "WIN":
			rep.Wins++
		case "LOSS":
			rep.Losses++
		case "EXPIRED":
			rep.Expired++
		}
	}
	rep.Closed = closed
	if !opt.DryRun && len(updates) > 0 {
		tx, err := db.Begin(ctx)
		if err != nil {
			return rep, err
		}
		defer tx.Rollback(ctx)
		for _, u := range updates {
			if _, err := tx.Exec(ctx, `
				UPDATE public.signals
				SET status=$1, exit_price=$2, exit_date=$3, days_held=$4,
				    updated_at=CURRENT_TIMESTAMP
				WHERE id=$5 AND status='OPEN'`,
				u.status, u.exitPrice, u.exitDate, u.daysHeld, u.sig.ID); err != nil {
				return rep, err
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return rep, err
		}
	}
	rep.Telegram = sendDigest(closed, opt.NoSend || opt.DryRun)
	rep.DurationMS = time.Since(started).Milliseconds()
	return rep, nil
}

// RefreshOutcomes ports backfill_outcomes.run_outcome_evaluation.
func RefreshOutcomes(ctx context.Context, db *pgxpool.Pool, opt Options) (int, error) {
	daysBack := opt.DaysBack
	if daysBack <= 0 {
		daysBack = 30
	}
	var minDate *time.Time
	if !opt.AllHistory {
		t := time.Now().AddDate(0, 0, -(daysBack * 2))
		d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		minDate = &d
	}
	query := `SELECT id, ticker, signal_date, entry_price::double precision,
	                 tp_price::double precision, sl_price::double precision,
	                 features_snapshot, status
	          FROM public.signals`
	var where []string
	args := []any{}
	if opt.OnlyActive {
		where = append(where, "status = 'OPEN'")
	}
	if minDate != nil {
		args = append(args, *minDate)
		where = append(where, fmt.Sprintf("signal_date >= $%d", len(args)))
	}
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY signal_date ASC, id ASC"
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	var sigs []signal
	tickerSet := map[string]struct{}{}
	var oldest time.Time
	for rows.Next() {
		var s signal
		var feat []byte
		if err := rows.Scan(&s.ID, &s.Ticker, &s.SignalDate, &s.Entry, &s.TP, &s.SL, &feat, &s.Status); err != nil {
			rows.Close()
			return 0, err
		}
		s.Features = parseFeatures(feat)
		oldest = s.SignalDate
		if oldest.IsZero() || s.SignalDate.Before(oldest) {
			oldest = s.SignalDate
		}
		tickerSet[s.Ticker] = struct{}{}
		sigs = append(sigs, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(sigs) == 0 {
		return 0, nil
	}
	tickers := make([]string, 0, len(tickerSet))
	for t := range tickerSet {
		tickers = append(tickers, t)
	}
	prices, err := loadPrices(ctx, db, tickers, oldest)
	if err != nil {
		return 0, err
	}
	type outcomeRecord struct {
		ID, Ticker, Status, Label                       string
		SignalDate                                      time.Time
		Entry, TP, SL, TargetRR                         float64
		Ret1, Ret3, Ret5, Ret10, Ret20, Runup, Drawdown *float64
		HitTP, HitSL                                    bool
		DaysToTP, DaysToSL                              *int
		RealizedPnl                                     float64
		DaysHeld                                        int
		Features                                        []byte
	}
	records := make([]outcomeRecord, 0, len(sigs))
	for _, s := range sigs {
		entry := s.Entry
		tp := ptrVal(s.TP)
		if s.TP == nil {
			tp = entry * 1.12
		}
		sl := ptrVal(s.SL)
		if s.SL == nil {
			sl = entry * 0.94
		}
		maxHorizon := maxHoldDays(s.Features, 20)
		risk := math.Max(entry-sl, 1.0)
		gain := math.Max(tp-entry, 0.0)
		targetRR := 2.0
		if risk > 0 {
			targetRR = roundTo(gain/risk, 2)
		}
		var fwd []candle
		for _, p := range prices[s.Ticker] {
			if p.Date.After(s.SignalDate) && p.Close > 0 {
				fwd = append(fwd, p)
			}
		}
		featBytes, _ := json.Marshal(s.Features)
		rec := outcomeRecord{
			ID: s.ID, Ticker: s.Ticker, SignalDate: s.SignalDate, Entry: entry,
			TP: tp, SL: sl, TargetRR: targetRR, Features: featBytes,
		}
		if len(fwd) == 0 {
			rec.Status = "ACTIVE"
			rec.Label = "NEUTRAL"
			rec.Runup = ptrF(0)
			rec.Drawdown = ptrF(0)
			rec.Features = featBytes
			records = append(records, rec)
			continue
		}
		n := len(fwd)
		retAt := func(idx int) *float64 {
			if n >= idx+1 {
				return ptrF(roundTo(((fwd[idx].Close-entry)/entry)*100.0, 2))
			}
			return nil
		}
		rec.Ret1, rec.Ret3, rec.Ret5, rec.Ret10, rec.Ret20 = retAt(0), retAt(2), retAt(4), retAt(9), retAt(19)
		exWin := fwd
		if len(exWin) > 20 {
			exWin = exWin[:20]
		}
		maxHigh, minLow := entry, entry
		for i, p := range exWin {
			h := ptrVal(p.High)
			if h <= 0 {
				h = p.Close
			}
			l := ptrVal(p.Low)
			if l <= 0 {
				l = p.Close
			}
			if i == 0 || h > maxHigh {
				maxHigh = h
			}
			if i == 0 || l < minLow {
				minLow = l
			}
		}
		rec.Runup = ptrF(roundTo(((maxHigh-entry)/entry)*100.0, 2))
		rec.Drawdown = ptrF(roundTo(((minLow-entry)/entry)*100.0, 2))
		eval := fwd
		if len(eval) > maxHorizon {
			eval = eval[:maxHorizon]
		}
		hitTP, hitSL := false, false
		var daysToTP, daysToSL *int
		simStatus := "ACTIVE"
		exitPrice := eval[len(eval)-1].Close
		daysHeld := len(eval)
		for i, p := range eval {
			dayIdx := i + 1
			pClose := p.Close
			pHigh := ptrVal(p.High)
			if pHigh <= 0 {
				pHigh = pClose
			}
			pLow := ptrVal(p.Low)
			if pLow <= 0 {
				pLow = pClose
			}
			pOpen := ptrVal(p.Open)
			if pOpen <= 0 {
				pOpen = pClose
			}
			if pOpen <= sl {
				hitSL = true
				daysToSL = &dayIdx
				exitPrice = pOpen
				daysHeld = dayIdx
				simStatus = "LOSS"
				break
			}
			if pOpen >= tp {
				hitTP = true
				daysToTP = &dayIdx
				exitPrice = pOpen
				daysHeld = dayIdx
				simStatus = "WIN"
				break
			}
			if pLow <= sl && pHigh >= tp {
				hitSL = true
				daysToSL = &dayIdx
				exitPrice = sl
				daysHeld = dayIdx
				simStatus = "LOSS"
				break
			}
			if pHigh >= tp {
				hitTP = true
				daysToTP = &dayIdx
				exitPrice = tp
				daysHeld = dayIdx
				simStatus = "WIN"
				break
			}
			if pLow <= sl {
				hitSL = true
				daysToSL = &dayIdx
				exitPrice = sl
				daysHeld = dayIdx
				simStatus = "LOSS"
				break
			}
		}
		if !hitTP && !hitSL {
			if len(fwd) >= maxHorizon {
				simStatus = "EXPIRED"
				exitPrice = eval[len(eval)-1].Close
				daysHeld = maxHorizon
			} else {
				simStatus = "ACTIVE"
				exitPrice = fwd[len(fwd)-1].Close
				daysHeld = len(fwd)
			}
		}
		realized := roundTo(((exitPrice-entry)/entry)*100.0, 2)
		label := "NEUTRAL"
		switch simStatus {
		case "WIN":
			label = "WIN"
		case "LOSS":
			label = "LOSS"
		case "EXPIRED":
			if realized >= 1.5 {
				label = "WIN"
			} else if realized <= -1.5 {
				label = "LOSS"
			}
		case "ACTIVE":
			if rec.Ret5 != nil && *rec.Ret5 >= 3.5 && rec.Drawdown != nil && *rec.Drawdown >= -4.5 {
				label = "WIN"
			}
		}
		rec.Status = simStatus
		rec.Label = label
		rec.HitTP, rec.HitSL = hitTP, hitSL
		rec.DaysToTP, rec.DaysToSL = daysToTP, daysToSL
		rec.RealizedPnl = realized
		rec.DaysHeld = daysHeld
		records = append(records, rec)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	const q = `
		INSERT INTO public.signal_outcomes (
			id, ticker, signal_date, entry_price, tp_price, sl_price, target_rr,
			return_1d, return_3d, return_5d, return_10d, return_20d,
			max_runup_20d, max_drawdown_20d, hit_tp, hit_sl,
			days_to_tp, days_to_sl, status, outcome_label,
			realized_pnl_pct, days_held, features_snapshot
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23)
		ON CONFLICT (id) DO UPDATE SET
			tp_price = EXCLUDED.tp_price, sl_price = EXCLUDED.sl_price,
			target_rr = EXCLUDED.target_rr,
			return_1d = EXCLUDED.return_1d, return_3d = EXCLUDED.return_3d,
			return_5d = EXCLUDED.return_5d, return_10d = EXCLUDED.return_10d,
			return_20d = EXCLUDED.return_20d,
			max_runup_20d = EXCLUDED.max_runup_20d, max_drawdown_20d = EXCLUDED.max_drawdown_20d,
			hit_tp = EXCLUDED.hit_tp, hit_sl = EXCLUDED.hit_sl,
			days_to_tp = EXCLUDED.days_to_tp, days_to_sl = EXCLUDED.days_to_sl,
			status = EXCLUDED.status, outcome_label = EXCLUDED.outcome_label,
			realized_pnl_pct = EXCLUDED.realized_pnl_pct, days_held = EXCLUDED.days_held,
			features_snapshot = EXCLUDED.features_snapshot, updated_at = CURRENT_TIMESTAMP`
	for _, r := range records {
		if _, err := tx.Exec(ctx, q,
			r.ID, r.Ticker, r.SignalDate, r.Entry, r.TP, r.SL, r.TargetRR,
			r.Ret1, r.Ret3, r.Ret5, r.Ret10, r.Ret20, r.Runup, r.Drawdown,
			r.HitTP, r.HitSL, r.DaysToTP, r.DaysToSL, r.Status, r.Label,
			r.RealizedPnl, r.DaysHeld, r.Features); err != nil {
			return 0, fmt.Errorf("upsert signal_outcomes %s: %w", r.ID, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(records), nil
}

func ptrF(v float64) *float64 { return &v }

func sendDigest(closed []ClosedSignal, skip bool) string {
	if skip {
		return "skipped:dry_run_or_no_send"
	}
	wins, losses, expired := 0, 0, 0
	for _, c := range closed {
		switch c.Status {
		case "WIN":
			wins++
		case "LOSS":
			losses++
		case "EXPIRED":
			expired++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<b>Audit Sinyal - %s</b>\n", time.Now().Format("02 Jan 2006"))
	if len(closed) == 0 {
		b.WriteString("Tidak ada penutupan sinyal hari ini (belum ada TP/SL/EXPIRED).")
	} else {
		fmt.Fprintf(&b, "<b>%d Sinyal Ditutup</b> (%d Win / %d Loss / %d Expired)\n", len(closed), wins, losses, expired)
		for _, c := range closed {
			pnl := 0.0
			if c.EntryPrice > 0 {
				pnl = (c.ExitPrice - c.EntryPrice) / c.EntryPrice * 100
			}
			switch c.Status {
			case "WIN":
				fmt.Fprintf(&b, "\nWIN  <code>%s</code> (+%.1f%% / %dd)", c.Ticker, pnl, c.DaysHeld)
			case "LOSS":
				fmt.Fprintf(&b, "\nLOSS <code>%s</code> (%.1f%% / %dd)", c.Ticker, pnl, c.DaysHeld)
			case "EXPIRED":
				fmt.Fprintf(&b, "\nEXP  <code>%s</code> (%+.1f%% / %dd)", c.Ticker, pnl, c.DaysHeld)
			}
		}
	}
	return notify.Send(b.String(), "TELEGRAM_THREAD_STATS_AUDIT")
}
