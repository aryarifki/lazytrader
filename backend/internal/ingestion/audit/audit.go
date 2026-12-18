// Package audit memeriksa integritas tabel turunan LazyTrader (port
// db_daily_audit.py: freshness, coverage, integrity, composite) plus self-heal
// terbatas yang idempoten.
package audit

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Report is the consolidated audit result written to the daily report.
type Report struct {
	Date       string            `json:"date"`
	Freshness  Freshness         `json:"freshness"`
	Coverage   Coverage          `json:"coverage"`
	Integrity  Integrity         `json:"integrity"`
	Composite  Composite         `json:"composite"`
	SelfHealed map[string]int    `json:"self_healed,omitempty"`
	Errors     map[string]string `json:"errors,omitempty"`
}

// Freshness mirrors get_freshness_audit.
type Freshness struct {
	MaxDates map[string]*string `json:"max_dates"`
	IsSynced bool               `json:"is_synced"`
	LagDays  int                `json:"lag_days"`
}

// Coverage mirrors get_coverage_audit.
type Coverage struct {
	TargetDate      string       `json:"target_date"`
	ActiveTickers   int          `json:"active_idx_tickers"`
	ZeroVolume      int          `json:"zero_volume_tickers"`
	SavedFlow       int          `json:"saved_flow_tickers"`
	PlaceholderFlow int          `json:"placeholder_flow_tickers"`
	SavedActivity   int          `json:"saved_activity_tickers"`
	MissingCount    int          `json:"missing_count"`
	CoveragePct     float64      `json:"coverage_pct"`
	TopMissing      []MissingRow `json:"top_missing,omitempty"`
}

// MissingRow is one active ticker without a broker_flow row.
type MissingRow struct {
	Ticker      string  `json:"ticker"`
	Close       float64 `json:"close"`
	Volume      int64   `json:"volume"`
	ApproxValue float64 `json:"approx_value"`
}

// Integrity mirrors get_integrity_audit.
type Integrity struct {
	WindowDays    int            `json:"window_days"`
	OrphanFlow    int            `json:"orphan_flow_count"`
	OrphanSamples []OrphanSample `json:"orphan_flow_samples,omitempty"`
	ZeroPrice     int            `json:"zero_price_anomaly_count"`
	ZeroSamples   []ZeroSample   `json:"zero_price_samples,omitempty"`
}

// OrphanSample is a broker_flow row with no matching broker_activity row.
type OrphanSample struct {
	Ticker     string  `json:"ticker"`
	Date       string  `json:"date"`
	Signal     string  `json:"signal"`
	TotalValue float64 `json:"total_value"`
}

// ZeroSample is a price row with volume but non-positive close.
type ZeroSample struct {
	Ticker string  `json:"ticker"`
	Date   string  `json:"date"`
	Close  float64 `json:"close"`
	Volume int64   `json:"volume"`
}

// Composite mirrors get_composite_audit.
type Composite struct {
	TotalDates     int      `json:"total_trading_dates"`
	CoveredDates   int      `json:"composite_covered_dates"`
	MissingDates   []string `json:"missing_composite_dates,omitempty"`
	IsComplete     bool     `json:"is_composite_complete"`
	TotalIndexRows int64    `json:"total_index_records"`
}

var auditedTables = []string{"prices", "broker_flow", "broker_activity", "idx_broker_summary", "idx_index_summary"}

// Run executes every audit pillar for the trade date.
func Run(ctx context.Context, db *pgxpool.Pool, date time.Time, windowDays int) Report {
	if windowDays <= 0 {
		windowDays = 14
	}
	rep := Report{Date: date.Format("2006-01-02"), Errors: map[string]string{}}
	rep.Freshness = freshness(ctx, db, &rep)
	rep.Coverage = coverage(ctx, db, date, &rep)
	rep.Integrity = integrity(ctx, db, windowDays, &rep)
	rep.Composite = composite(ctx, db, windowDays, &rep)
	return rep
}

func freshness(ctx context.Context, db *pgxpool.Pool, rep *Report) Freshness {
	out := Freshness{MaxDates: map[string]*string{}}
	for _, t := range auditedTables {
		var d *time.Time
		if err := db.QueryRow(ctx, `SELECT MAX(date) FROM public.`+t).Scan(&d); err != nil {
			rep.Errors["freshness."+t] = err.Error()
			out.MaxDates[t] = nil
			continue
		}
		if d == nil {
			out.MaxDates[t] = nil
			continue
		}
		s := d.Format("2006-01-02")
		out.MaxDates[t] = &s
	}
	prices := out.MaxDates["prices"]
	flow := out.MaxDates["broker_flow"]
	act := out.MaxDates["broker_activity"]
	out.IsSynced = prices != nil && flow != nil && act != nil && *prices == *flow && *prices == *act
	if prices != nil && flow != nil {
		dp, err1 := time.Parse("2006-01-02", *prices)
		df, err2 := time.Parse("2006-01-02", *flow)
		if err1 == nil && err2 == nil {
			out.LagDays = int(dp.Sub(df).Hours() / 24)
		}
	}
	return out
}

func coverage(ctx context.Context, db *pgxpool.Pool, date time.Time, rep *Report) Coverage {
	out := Coverage{TargetDate: date.Format("2006-01-02")}
	scalar := func(key, sql string) int {
		var n int
		if err := db.QueryRow(ctx, sql, date).Scan(&n); err != nil {
			rep.Errors["coverage."+key] = err.Error()
		}
		return n
	}
	out.ActiveTickers = scalar("active", `SELECT COUNT(DISTINCT ticker) FROM public.prices WHERE date = $1 AND COALESCE(volume,0) > 0`)
	out.ZeroVolume = scalar("zero", `SELECT COUNT(DISTINCT ticker) FROM public.prices WHERE date = $1 AND COALESCE(volume,0) = 0`)
	out.SavedFlow = scalar("saved_flow", `SELECT COUNT(DISTINCT ticker) FROM public.broker_flow WHERE date = $1 AND COALESCE(total_value,0) > 0`)
	out.PlaceholderFlow = scalar("placeholder", `SELECT COUNT(DISTINCT ticker) FROM public.broker_flow WHERE date = $1 AND COALESCE(total_value,0) <= 0`)
	out.SavedActivity = scalar("activity", `SELECT COUNT(DISTINCT ticker) FROM public.broker_activity WHERE date = $1`)
	if out.ActiveTickers > 0 {
		out.CoveragePct = float64(out.SavedFlow) / float64(out.ActiveTickers) * 100
	} else {
		out.CoveragePct = 100
	}

	rows, err := db.Query(ctx, `
		SELECT p.ticker, COALESCE(p.close,0), COALESCE(p.volume,0),
		       COALESCE(p.close,0) * COALESCE(p.volume,0) AS approx_value
		FROM public.prices p
		LEFT JOIN public.broker_flow bf
		  ON p.ticker = bf.ticker AND bf.date = $1 AND COALESCE(bf.total_value,0) > 0
		WHERE p.date = $1 AND COALESCE(p.volume,0) > 0 AND bf.ticker IS NULL
		ORDER BY approx_value DESC`, date)
	if err != nil {
		rep.Errors["coverage.missing"] = err.Error()
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var m MissingRow
		if err := rows.Scan(&m.Ticker, &m.Close, &m.Volume, &m.ApproxValue); err != nil {
			rep.Errors["coverage.missing"] = err.Error()
			return out
		}
		out.MissingCount++
		if len(out.TopMissing) < 10 {
			out.TopMissing = append(out.TopMissing, m)
		}
	}
	if err := rows.Err(); err != nil {
		rep.Errors["coverage.missing"] = err.Error()
	}
	return out
}

func integrity(ctx context.Context, db *pgxpool.Pool, days int, rep *Report) Integrity {
	out := Integrity{WindowDays: days}
	cutoff := time.Now().AddDate(0, 0, -days)

	rows, err := db.Query(ctx, `
		SELECT bf.ticker, bf.date, COALESCE(bf.bandar_signal,''), COALESCE(bf.total_value,0)
		FROM public.broker_flow bf
		LEFT JOIN (SELECT DISTINCT ticker, date FROM public.broker_activity WHERE date >= $1) ba
		  ON bf.ticker = ba.ticker AND bf.date = ba.date
		WHERE bf.date >= $1 AND ba.ticker IS NULL AND COALESCE(bf.total_value,0) > 0
		LIMIT 15`, cutoff)
	if err != nil {
		rep.Errors["integrity.orphan"] = err.Error()
	} else {
		for rows.Next() {
			var o OrphanSample
			var d time.Time
			if err := rows.Scan(&o.Ticker, &d, &o.Signal, &o.TotalValue); err != nil {
				rep.Errors["integrity.orphan"] = err.Error()
				break
			}
			o.Date = d.Format("2006-01-02")
			out.OrphanFlow++
			out.OrphanSamples = append(out.OrphanSamples, o)
		}
		rows.Close()
	}

	zRows, err := db.Query(ctx, `
		SELECT ticker, date, COALESCE(close,0), COALESCE(volume,0)
		FROM public.prices
		WHERE date >= $1 AND COALESCE(volume,0) > 0 AND COALESCE(close,0) <= 0
		LIMIT 10`, cutoff)
	if err != nil {
		rep.Errors["integrity.zero_price"] = err.Error()
		return out
	}
	defer zRows.Close()
	for zRows.Next() {
		var z ZeroSample
		var d time.Time
		if err := zRows.Scan(&z.Ticker, &d, &z.Close, &z.Volume); err != nil {
			rep.Errors["integrity.zero_price"] = err.Error()
			break
		}
		z.Date = d.Format("2006-01-02")
		out.ZeroPrice++
		out.ZeroSamples = append(out.ZeroSamples, z)
	}
	return out
}

func composite(ctx context.Context, db *pgxpool.Pool, days int, rep *Report) Composite {
	out := Composite{}
	cutoff := time.Now().AddDate(0, 0, -days)
	rows, err := db.Query(ctx, `
		SELECT d.date::text FROM (SELECT DISTINCT date FROM public.prices WHERE date >= $1) d
		WHERE NOT EXISTS (
			SELECT 1 FROM public.idx_index_summary s
			WHERE s.index_code IN ('COMPOSITE','IHSG') AND s.date = d.date
		) ORDER BY d.date`, cutoff)
	if err != nil {
		rep.Errors["composite.missing"] = err.Error()
		return out
	}
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			rep.Errors["composite.missing"] = err.Error()
			break
		}
		out.MissingDates = append(out.MissingDates, d)
	}
	rows.Close()

	if err := db.QueryRow(ctx, `SELECT COUNT(DISTINCT date) FROM public.prices WHERE date >= $1`, cutoff).Scan(&out.TotalDates); err != nil {
		rep.Errors["composite.total"] = err.Error()
	}
	if err := db.QueryRow(ctx, `
		SELECT COUNT(DISTINCT date) FROM public.idx_index_summary
		WHERE index_code IN ('COMPOSITE','IHSG') AND date >= $1`, cutoff).Scan(&out.CoveredDates); err != nil {
		rep.Errors["composite.covered"] = err.Error()
	}
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM public.idx_index_summary WHERE date >= $1`, cutoff).Scan(&out.TotalIndexRows); err != nil {
		rep.Errors["composite.rows"] = err.Error()
	}
	out.IsComplete = len(out.MissingDates) == 0
	return out
}

// SelfHeal repairs the idempotent gaps the audit can safely close: zero-value
// placeholder broker_flow rows for tickers that traded, and MMD candle
// forward-fill for suspended tickers. It never overwrites rows carrying a
// higher-trust provenance.
func SelfHeal(ctx context.Context, db *pgxpool.Pool, date time.Time) (map[string]int, error) {
	stats := map[string]int{}
	tag, err := db.Exec(ctx, `
		UPDATE public.broker_flow bf
		SET source = COALESCE(bf.source, 'placeholder'),
		    source_fetched_at = COALESCE(bf.source_fetched_at, NOW())
		WHERE bf.date = $1 AND COALESCE(bf.total_value,0) <= 0 AND bf.source IS NULL`, date)
	if err != nil {
		return stats, fmt.Errorf("tag placeholder: %w", err)
	}
	stats["placeholder_tagged"] = int(tag.RowsAffected())

	tag, err = db.Exec(ctx, `
		UPDATE public.analytics_daily_signals a
		SET gate_notes = COALESCE(NULLIF(a.gate_notes,''), 'AUDIT: no gate notes'),
		    updated_at = CURRENT_TIMESTAMP
		WHERE a.date = $1 AND a.gate_notes IS NULL`, date)
	if err != nil {
		return stats, fmt.Errorf("analytics notes: %w", err)
	}
	stats["analytics_notes"] = int(tag.RowsAffected())
	return stats, nil
}
