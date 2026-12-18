package scan

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SourceScan is the provenance tag for scanner-derived rows.
const SourceScan = "cts_derived"

// WriteAnalytics upserts every calculated candidate into
// public.analytics_daily_signals (PK date,ticker), mirroring
// storage.upsert_daily_signals column-for-column.
func WriteAnalytics(ctx context.Context, db *pgxpool.Pool, date time.Time, rows []*Candidate, fetchedAt time.Time) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const sql = `
		INSERT INTO public.analytics_daily_signals (
			date, ticker, ml_win_prob, composite_score, technical_score,
			smart_money_score, sector_score, fundamental_score, ml_label,
			features_snapshot, gate_notes, source, source_fetched_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,'` + SourceScan + `',$12)
		ON CONFLICT (date, ticker) DO UPDATE SET
			ml_win_prob = EXCLUDED.ml_win_prob,
			composite_score = EXCLUDED.composite_score,
			technical_score = EXCLUDED.technical_score,
			smart_money_score = EXCLUDED.smart_money_score,
			sector_score = EXCLUDED.sector_score,
			fundamental_score = EXCLUDED.fundamental_score,
			ml_label = EXCLUDED.ml_label,
			features_snapshot = EXCLUDED.features_snapshot,
			gate_notes = EXCLUDED.gate_notes,
			source = EXCLUDED.source,
			source_fetched_at = EXCLUDED.source_fetched_at,
			updated_at = CURRENT_TIMESTAMP`

	batch := &pgx.Batch{}
	for _, c := range rows {
		prob := c.ResolveMLProb()
		label := c.ResolveMLLabel(prob)
		snap, err := json.Marshal(c.FeatureSnapshot())
		if err != nil {
			return 0, err
		}
		batch.Queue(sql, date, c.Ticker, prob, c.Score, c.TS, c.SMScore, c.SecScore,
			100-c.FundPenalty, label, snap, c.GateNotes, fetchedAt)
	}
	br := tx.SendBatch(ctx, batch)
	if err := br.Close(); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(rows), nil
}

// WriteSignals inserts approved candidates into public.signals exactly like
// storage.log_signal (id SIG-<ticker>-<yyyymmdd>, OPEN status, episode reuse).
func WriteSignals(ctx context.Context, db *pgxpool.Pool, date time.Time, rows []*Candidate, fetchedAt time.Time) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	written := 0
	for _, c := range rows {
		sigID := fmt.Sprintf("SIG-%s-%s", c.Ticker, date.Format("20060102"))

		var episodeID *string
		var episodeSeq *int
		var isConfirmation *bool
		err := tx.QueryRow(ctx, `
			SELECT episode_id, COALESCE(MAX(episode_seq), 1)
			FROM public.signals
			WHERE ticker = $1 AND status = 'OPEN' AND episode_id IS NOT NULL
			GROUP BY episode_id
			LIMIT 1`, c.Ticker).Scan(&episodeID, &episodeSeq)
		switch {
		case err == nil && episodeID != nil:
			seq := 1
			if episodeSeq != nil {
				seq = *episodeSeq + 1
			}
			episodeSeq = &seq
			conf := true
			isConfirmation = &conf
		case err == nil || err == pgx.ErrNoRows:
			id := fmt.Sprintf("EP-%s-%s", c.Ticker, date.Format("20060102"))
			episodeID = &id
			seq := 1
			episodeSeq = &seq
			conf := false
			isConfirmation = &conf
		default:
			return written, err
		}

		feat := c.SignalFeaturesJSON()
		_, err = tx.Exec(ctx, `
			INSERT INTO public.signals (
				id, ticker, signal_date, entry_price, tp_price, sl_price,
				features_snapshot, status, episode_id, episode_seq, is_confirmation, source
			) VALUES ($1,$2,$3,$4,$5,$6,$7,'OPEN',$8,$9,$10,'`+SourceScan+`')
			ON CONFLICT (id) DO UPDATE SET
				entry_price = EXCLUDED.entry_price,
				tp_price = EXCLUDED.tp_price,
				sl_price = EXCLUDED.sl_price,
				features_snapshot = EXCLUDED.features_snapshot,
				episode_id = COALESCE(signals.episode_id, EXCLUDED.episode_id),
				episode_seq = COALESCE(signals.episode_seq, EXCLUDED.episode_seq),
				is_confirmation = EXCLUDED.is_confirmation,
				source = EXCLUDED.source,
				updated_at = CURRENT_TIMESTAMP
			WHERE signals.status = 'OPEN'`,
			sigID, c.Ticker, date, c.LP, c.TP, c.SL, feat, episodeID, episodeSeq, isConfirmation)
		if err != nil {
			return written, err
		}
		written++
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return written, nil
}

// LatestTradeDate returns the newest date present in public.prices.
func LatestTradeDate(ctx context.Context, db *pgxpool.Pool) (time.Time, error) {
	var d time.Time
	err := db.QueryRow(ctx, `SELECT MAX(date) FROM public.prices`).Scan(&d)
	return d, err
}

// FreshnessCheck ports verify_trading_data_freshness.
func FreshnessCheck(ctx context.Context, db *pgxpool.Pool, now time.Time) (bool, string, error) {
	var latestPrice, latestIHSG *time.Time
	if err := db.QueryRow(ctx, `SELECT MAX(date) FROM public.prices`).Scan(&latestPrice); err != nil {
		return false, "", err
	}
	if err := db.QueryRow(ctx, `SELECT MAX(date) FROM public.idx_index_summary WHERE index_code = 'COMPOSITE'`).Scan(&latestIHSG); err != nil {
		return false, "", err
	}
	if latestPrice == nil {
		return false, "Tabel prices di database kosong.", nil
	}
	lp := *latestPrice
	today := now.In(wib).Truncate(24 * time.Hour)
	weekday := today.Weekday()
	var expected time.Time
	switch {
	case weekday == time.Saturday:
		expected = today.AddDate(0, 0, -1)
	case weekday == time.Sunday:
		expected = today.AddDate(0, 0, -2)
	case now.Hour() < 17:
		if weekday == time.Monday {
			expected = today.AddDate(0, 0, -3)
		} else {
			expected = today.AddDate(0, 0, -1)
		}
	default:
		expected = today
	}
	if latestIHSG != nil && lp.Before(*latestIHSG) {
		return false, fmt.Sprintf("Data harga (%s) tertinggal dari IHSG (%s). Perlu backfill!",
			lp.Format("2006-01-02"), latestIHSG.Format("2006-01-02")), nil
	}
	if lp.Before(expected) {
		if latestIHSG != nil && lp.Equal(*latestIHSG) {
			return true, fmt.Sprintf("Pasar Libur / Data Aktif Terakhir: %s", lp.Format("2006-01-02")), nil
		}
		gap := int(expected.Sub(lp).Hours() / 24)
		if gap > 5 {
			return false, fmt.Sprintf("Data di DB terlalu usang (%s, tertinggal %d hari).", lp.Format("2006-01-02"), gap), nil
		}
	}
	return true, fmt.Sprintf("Data bursa mutakhir (%s)", lp.Format("2006-01-02")), nil
}

var wib = time.FixedZone("WIB", 7*3600)
