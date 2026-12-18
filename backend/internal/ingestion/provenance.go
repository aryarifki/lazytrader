package ingestion

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Run is one ingestion ledger row in public.ingestion_runs.
type Run struct {
	ID int64
}

// StartRun inserts a running ledger row. tradeDate may be nil for multi-day runs.
func StartRun(ctx context.Context, db *pgxpool.Pool, source, target string, tradeDate *time.Time, mode Mode) (*Run, error) {
	var id int64
	err := db.QueryRow(ctx, `
		INSERT INTO public.ingestion_runs (source, target_table, trade_date, mode)
		VALUES ($1, $2, $3, $4)
		RETURNING id;
	`, source, target, tradeDate, string(mode)).Scan(&id)
	if err != nil {
		return nil, err
	}
	return &Run{ID: id}, nil
}

// Finish closes the ledger row with row counts and status.
func (r *Run) Finish(ctx context.Context, db *pgxpool.Pool, rows int, status string, detail map[string]any) {
	var payload []byte
	if detail != nil {
		payload, _ = json.Marshal(detail)
	}
	_, _ = db.Exec(ctx, `
		UPDATE public.ingestion_runs
		SET finished_at = NOW(), rows_written = $2, status = $3, detail = $4
		WHERE id = $1;
	`, r.ID, rows, status, payload)
}

// RecordProvenance upserts sidecar provenance rows for non-broker_activity targets.
func RecordProvenance(ctx context.Context, tx pgx.Tx, table string, rowDate time.Time, keys []string, source string, fetchedAt time.Time, detail map[string]any) error {
	if len(keys) == 0 {
		return nil
	}
	var payload []byte
	if detail != nil {
		payload, _ = json.Marshal(detail)
	}
	batch := &pgx.Batch{}
	for _, key := range keys {
		batch.Queue(`
			INSERT INTO public.ingestion_provenance (table_name, row_date, row_key, source, fetched_at, detail)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (table_name, row_date, row_key) DO UPDATE
			SET source = EXCLUDED.source, fetched_at = EXCLUDED.fetched_at, detail = EXCLUDED.detail;
		`, table, rowDate, key, source, fetchedAt, payload)
	}
	return tx.SendBatch(ctx, batch).Close()
}
