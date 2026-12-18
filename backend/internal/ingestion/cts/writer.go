package cts

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Row is one (ticker, broker) gross lot row derived from CTS.
type Row struct {
	Ticker  string
	Broker  string
	BuyLot  float64
	SellLot float64
}

// BuildRows flattens a parsed day into deterministic ticker/broker rows.
func (d *Day) BuildRows() []Row {
	out := make([]Row, 0, len(d.Buy)*8)
	for _, tk := range d.Tickers() {
		brokers := make(map[string]struct{}, len(d.Buy[tk])+len(d.Sell[tk]))
		for b := range d.Buy[tk] {
			brokers[b] = struct{}{}
		}
		for b := range d.Sell[tk] {
			brokers[b] = struct{}{}
		}
		names := make([]string, 0, len(brokers))
		for b := range brokers {
			names = append(names, b)
		}
		sort.Strings(names)
		for _, b := range names {
			out = append(out, Row{
				Ticker:  tk,
				Broker:  b,
				BuyLot:  d.Buy[tk][b],
				SellLot: d.Sell[tk][b],
			})
		}
	}
	return out
}

// WriteDay inserts CTS gross lots into the target broker_activity table with
// honest provenance. target must be schema-qualified.
//
// Production (public.broker_activity): the ON CONFLICT update is guarded to
// rows already marked source='cts', so Stockbit/legacy rows are never overwritten.
// Shadow (ingestion_shadow.broker_activity): every row is written with
// source='cts' unconditionally (isolated from production).
func WriteDay(ctx context.Context, db *pgxpool.Pool, target string, day *Day, fetchedAt time.Time) (int, error) {
	rows := day.BuildRows()
	if len(rows) == 0 {
		return 0, nil
	}
	shadow := len(target) >= len("ingestion_shadow.") && target[:len("ingestion_shadow.")] == "ingestion_shadow."
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	guard := "WHERE " + target + ".source = 'cts';"
	if shadow {
		guard = ";"
	}
	sql := fmt.Sprintf(`
				INSERT INTO %s
					(date, ticker, broker_code, buy_lot, sell_lot, source, source_fetched_at)
				VALUES ($1,$2,$3,$4,$5,'cts',$6)
				ON CONFLICT (date, ticker, broker_code) DO UPDATE SET
					buy_lot = EXCLUDED.buy_lot,
					sell_lot = EXCLUDED.sell_lot,
					source = 'cts',
					source_fetched_at = EXCLUDED.source_fetched_at
				%s
			`, target, guard)

	const chunk = 1000
	for start := 0; start < len(rows); start += chunk {
		end := start + chunk
		if end > len(rows) {
			end = len(rows)
		}
		batch := &pgx.Batch{}
		for _, r := range rows[start:end] {
			batch.Queue(sql, day.Date, r.Ticker, r.Broker, r.BuyLot, r.SellLot, fetchedAt)
		}
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(rows), nil
}
