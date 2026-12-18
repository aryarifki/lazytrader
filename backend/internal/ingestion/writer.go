package ingestion

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PriceRow is one IDX daily OHLCV row.
type PriceRow struct {
	Ticker          string
	Open            *float64
	High            *float64
	Low             *float64
	Close           *float64
	Volume          *int64
	ForeignBuy      *int64
	ForeignSell     *int64
	Value           *int64
	Frequency       *int64
	NonRegularVol   *int64
	NonRegularValue *int64
}

// BrokerSummaryRow is one IDX broker aggregate row.
type BrokerSummaryRow struct {
	IDFirm    string
	FirmName  *string
	Volume    *int64
	Value     *int64
	Frequency *int64
}

// IndexSummaryRow is one IDX index summary row.
type IndexSummaryRow struct {
	IndexCode string
	IndexName *string
	Close     *float64
	Volume    *int64
	Value     *int64
	MarketCap *float64
}

// isShadow reports whether a fully-qualified target points at the shadow schema.
func isShadow(target string) bool {
	return strings.HasPrefix(target, "ingestion_shadow.")
}

// WritePrices upserts IDX prices idempotently. target is schema-qualified
// (public.prices or ingestion_shadow.prices). Sidecar provenance is recorded
// only for production tables; shadow tables carry their own source column.
func WritePrices(ctx context.Context, db *pgxpool.Pool, target string, date time.Time, rows []PriceRow, fetchedAt time.Time) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	sql := fmt.Sprintf(`
			INSERT INTO %s (date, ticker, open, high, low, close, volume,
				foreign_buy, foreign_sell, value, frequency, non_regular_volume, non_regular_value)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
			ON CONFLICT (date, ticker) DO UPDATE SET
				open = EXCLUDED.open, high = EXCLUDED.high, low = EXCLUDED.low, close = EXCLUDED.close,
				volume = EXCLUDED.volume,
				foreign_buy = COALESCE(EXCLUDED.foreign_buy, %s.foreign_buy),
				foreign_sell = COALESCE(EXCLUDED.foreign_sell, %s.foreign_sell),
				value = COALESCE(EXCLUDED.value, %s.value),
				frequency = COALESCE(EXCLUDED.frequency, %s.frequency),
				non_regular_volume = COALESCE(EXCLUDED.non_regular_volume, %s.non_regular_volume),
				non_regular_value = COALESCE(EXCLUDED.non_regular_value, %s.non_regular_value);
		`, target, target, target, target, target, target, target)
	batch := &pgx.Batch{}
	for _, r := range rows {
		batch.Queue(sql, date, r.Ticker, r.Open, r.High, r.Low, r.Close, r.Volume,
			r.ForeignBuy, r.ForeignSell, r.Value, r.Frequency, r.NonRegularVol, r.NonRegularValue)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return 0, err
	}
	if !isShadow(target) {
		keys := make([]string, 0, len(rows))
		for _, r := range rows {
			keys = append(keys, r.Ticker)
		}
		if err := RecordProvenance(ctx, tx, "prices", date, keys, "idx", fetchedAt, nil); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(rows), nil
}

// WriteIdxBrokerSummary upserts IDX broker aggregates.
func WriteIdxBrokerSummary(ctx context.Context, db *pgxpool.Pool, target string, date time.Time, rows []BrokerSummaryRow, fetchedAt time.Time) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	sql := fmt.Sprintf(`
			INSERT INTO %s (date, id_firm, firm_name, volume, value, frequency)
			VALUES ($1,$2,$3,$4,$5,$6)
			ON CONFLICT (date, id_firm) DO UPDATE SET
				firm_name = EXCLUDED.firm_name, volume = EXCLUDED.volume,
				value = EXCLUDED.value, frequency = EXCLUDED.frequency;
		`, target)
	batch := &pgx.Batch{}
	for _, r := range rows {
		batch.Queue(sql, date, r.IDFirm, r.FirmName, r.Volume, r.Value, r.Frequency)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return 0, err
	}
	if !isShadow(target) {
		keys := make([]string, 0, len(rows))
		for _, r := range rows {
			keys = append(keys, r.IDFirm)
		}
		if err := RecordProvenance(ctx, tx, "idx_broker_summary", date, keys, "idx", fetchedAt, nil); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(rows), nil
}

// WriteIdxIndexSummary upserts IDX index summary rows.
func WriteIdxIndexSummary(ctx context.Context, db *pgxpool.Pool, target string, date time.Time, rows []IndexSummaryRow, fetchedAt time.Time) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	sql := fmt.Sprintf(`
			INSERT INTO %s (date, index_code, index_name, close, volume, value, market_cap)
			VALUES ($1,$2,$3,$4,$5,$6,$7)
			ON CONFLICT (date, index_code) DO UPDATE SET
				index_name = EXCLUDED.index_name, close = EXCLUDED.close,
				volume = EXCLUDED.volume, value = EXCLUDED.value, market_cap = EXCLUDED.market_cap;
		`, target)
	batch := &pgx.Batch{}
	for _, r := range rows {
		batch.Queue(sql, date, r.IndexCode, r.IndexName, r.Close, r.Volume, r.Value, r.MarketCap)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return 0, err
	}
	if !isShadow(target) {
		keys := make([]string, 0, len(rows))
		for _, r := range rows {
			keys = append(keys, r.IndexCode)
		}
		if err := RecordProvenance(ctx, tx, "idx_index_summary", date, keys, "idx", fetchedAt, nil); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(rows), nil
}
