// Package freshness derives a per-ticker data-freshness label for API responses.
package freshness

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Info is attached to per-ticker API payloads (additive field).
type Info struct {
	Ticker           string  `json:"ticker,omitempty"`
	LatestPriceDate  *string `json:"latest_price_date"`
	LatestBrokerDate *string `json:"latest_broker_date"`
	BrokerSource     *string `json:"broker_source"`
	Label            string  `json:"label"` // fresh | stale | missing_broker
	AsOf             string  `json:"as_of"`
}

// LatestTradeDate returns MAX(date) from prices.
func LatestTradeDate(ctx context.Context, db *pgxpool.Pool) (*time.Time, error) {
	var d *time.Time
	if err := db.QueryRow(ctx, `SELECT MAX(date) FROM public.prices`).Scan(&d); err != nil {
		return nil, err
	}
	return d, nil
}

// ForTicker computes freshness for one ticker.
func ForTicker(ctx context.Context, db *pgxpool.Pool, ticker string) (*Info, error) {
	latestPrice, err := LatestTradeDate(ctx, db)
	if err != nil {
		return nil, err
	}
	info := &Info{Ticker: ticker, AsOf: time.Now().UTC().Format(time.RFC3339), Label: "missing_broker"}
	info.LatestPriceDate = dateStr(latestPrice)

	var brokerDate *time.Time
	var source *string
	err = db.QueryRow(ctx, `
		SELECT date, source FROM public.broker_activity
		WHERE ticker = $1 ORDER BY date DESC LIMIT 1;
	`, ticker).Scan(&brokerDate, &source)
	if err == nil && brokerDate != nil {
		info.LatestBrokerDate = dateStr(brokerDate)
		info.BrokerSource = source
		info.Label = label(latestPrice, brokerDate)
	}
	return info, nil
}

// Map computes freshness for many tickers with two bounded queries.
func Map(ctx context.Context, db *pgxpool.Pool, tickers []string) (map[string]*Info, error) {
	out := make(map[string]*Info, len(tickers))
	if len(tickers) == 0 {
		return out, nil
	}
	latestPrice, err := LatestTradeDate(ctx, db)
	if err != nil {
		return nil, err
	}
	for _, tk := range tickers {
		out[tk] = &Info{Ticker: tk, LatestPriceDate: dateStr(latestPrice),
			AsOf: time.Now().UTC().Format(time.RFC3339), Label: "missing_broker"}
	}

	rows, err := db.Query(ctx, `
		SELECT DISTINCT ON (ticker) ticker, date, source
		FROM public.broker_activity
		WHERE ticker = ANY($1) AND date >= COALESCE($2::date, CURRENT_DATE) - INTERVAL '15 days'
		ORDER BY ticker, date DESC;
	`, tickers, latestPrice)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var tk string
		var d time.Time
		var src *string
		if err := rows.Scan(&tk, &d, &src); err != nil {
			return nil, err
		}
		info := out[tk]
		if info == nil {
			continue
		}
		info.LatestBrokerDate = dateStr(&d)
		info.BrokerSource = src
		info.Label = label(latestPrice, &d)
	}
	return out, rows.Err()
}

func label(latestPrice, latestBroker *time.Time) string {
	if latestBroker == nil {
		return "missing_broker"
	}
	if latestPrice == nil {
		return "stale"
	}
	if sameDay(*latestPrice, *latestBroker) {
		return "fresh"
	}
	if latestPrice.Sub(*latestBroker) <= 7*24*time.Hour {
		return "stale"
	}
	return "missing_broker"
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

func dateStr(d *time.Time) *string {
	if d == nil {
		return nil
	}
	s := d.Format("2006-01-02")
	return &s
}
