package cts

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// DeriveReport summarises one CTS derived-fields run (ADENDUM Tahap 5).
type DeriveReport struct {
	DateFrom          string   `json:"date_from,omitempty"`
	DateTo            string   `json:"date_to,omitempty"`
	ParticipantRows   int64    `json:"participant_rows"`
	ValuesRows        int64    `json:"values_rows"`
	FallbackPriceRows int64    `json:"fallback_price_rows"`
	StockbitProtected int64    `json:"stockbit_protected"`
	UnmappedBrokers   []string `json:"unmapped_brokers,omitempty"`
	UnmappedRows      int64    `json:"unmapped_rows"`
	PendingValueRows  int64    `json:"pending_value_rows"`
	NoPriceRows       int64    `json:"no_price_rows"`
	PendingPartRows   int64    `json:"pending_participant_rows"`
}

// ParticipantTypeFromTaxonomy maps a public.broker_taxonomy row to the
// participant_type vocabulary already used by API consumers:
// Asing / Lokal / Pemerintah. A broker absent from taxonomy returns "".
func ParticipantTypeFromTaxonomy(found, isForeign bool, notes, name string) string {
	if !found {
		return ""
	}
	if isForeign {
		return "Asing"
	}
	upNotes := strings.ToUpper(notes)
	upName := strings.ToUpper(name)
	if strings.Contains(upNotes, "BUMN") || strings.Contains(upNotes, "SOVEREIGN") ||
		strings.Contains(upNotes, "PEMERINTAH") || strings.Contains(upName, "PEMERINTAH") {
		return "Pemerintah"
	}
	return "Lokal"
}

// BackfillDerived fills participant_type/value columns for source='cts' rows.
// Rows whose values are already Stockbit-original (value_source='stockbit' /
// participant_source='stockbit') and rows with source <> 'cts' are never
// overwritten. Idempotent: running twice produces the same values.
//
// fromDate/toDate are optional YYYY-MM-DD bounds ("" = unbounded).
func BackfillDerived(ctx context.Context, db *pgxpool.Pool, fromDate, toDate string, dryRun bool) (DeriveReport, error) {
	rep := DeriveReport{DateFrom: fromDate, DateTo: toDate}
	tx, err := db.Begin(ctx)
	if err != nil {
		return rep, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// 1. participant_type from broker_taxonomy.
	const partSQL = `
		WITH target AS (
			SELECT ba2.ctid AS rid,
			       COALESCE(ba2.participant_type,
			           CASE
			               WHEN t.code IS NULL THEN NULL
			               WHEN t.is_foreign THEN 'Asing'
			               WHEN upper(COALESCE(t.notes,'')) LIKE '%BUMN%'
			                 OR upper(COALESCE(t.notes,'')) LIKE '%SOVEREIGN%'
			                 OR upper(COALESCE(t.notes,'')) LIKE '%PEMERINTAH%'
			                 OR upper(COALESCE(t.name,'')) LIKE '%PEMERINTAH%'
			               THEN 'Pemerintah'
			               ELSE 'Lokal'
			           END) AS pt,
			       CASE WHEN t.code IS NULL THEN COALESCE(NULLIF(ba2.participant_source,''),'unmapped')
			            ELSE 'taxonomy' END AS psrc,
			       COALESCE(ba2.broker_category, t.category) AS cat
			FROM public.broker_activity ba2
			LEFT JOIN public.broker_taxonomy t ON t.code = ba2.broker_code
			WHERE ba2.source = 'cts'
			  AND (ba2.participant_source IS NULL OR ba2.participant_source <> 'stockbit')
			  AND ($1 = '' OR ba2.date >= $1::date)
			  AND ($2 = '' OR ba2.date <= $2::date)
		)
		UPDATE public.broker_activity ba
		SET participant_type = t.pt,
			participant_source = t.psrc,
			broker_category = t.cat
		FROM target t
		WHERE ba.ctid = t.rid
		  AND ba.source = 'cts'
		  AND (ba.participant_source IS NULL OR ba.participant_source <> 'stockbit')
		  AND (ba.participant_type IS DISTINCT FROM t.pt
		       OR ba.participant_source IS DISTINCT FROM t.psrc
		       OR ba.broker_category IS DISTINCT FROM t.cat)`
	tag, err := tx.Exec(ctx, partSQL, fromDate, toDate)
	if err != nil {
		return rep, fmt.Errorf("derive participant_type: %w", err)
	}
	rep.ParticipantRows = tag.RowsAffected()

	// 2. Rupiah estimates: lot * 100 * close. Same-day public.prices first;
	// warrants (X*) absent from prices fall back to ct_baseline.ohlc_latest
	// and are marked with a distinct value_source.
	const estSQL = `
		WITH target AS (
			SELECT ba.ctid AS rid,
			       ba.buy_lot, ba.sell_lot,
			       COALESCE(NULLIF(p.close, 0), NULLIF(o.close, 0))::numeric AS close_px,
			       CASE WHEN COALESCE(p.close, 0) > 0 THEN 'cts_estimate' ELSE 'cts_estimate_fallback' END AS vsrc
			FROM public.broker_activity ba
			LEFT JOIN public.prices p ON p.date = ba.date AND p.ticker = ba.ticker
			LEFT JOIN ct_baseline.ohlc_latest o ON o.ticker = ba.ticker
			WHERE ba.source = 'cts'
			  AND ba.value_source IS NULL
			  AND ($1 = '' OR ba.date >= $1::date)
			  AND ($2 = '' OR ba.date <= $2::date)
		)
		UPDATE public.broker_activity ba
		SET buy_value = COALESCE(ba.buy_value, ROUND(t.buy_lot * 100 * t.close_px, 2)),
			sell_value = COALESCE(ba.sell_value, ROUND(t.sell_lot * 100 * t.close_px, 2)),
			net_value = COALESCE(ba.net_value, ROUND((t.buy_lot - t.sell_lot) * 100 * t.close_px, 2)),
			buy_avg_price = CASE WHEN ba.buy_avg_price IS NULL AND t.buy_lot > 0
			                     THEN ROUND(t.close_px, 4) ELSE ba.buy_avg_price END,
			sell_avg_price = CASE WHEN ba.sell_avg_price IS NULL AND t.sell_lot > 0
			                      THEN ROUND(t.close_px, 4) ELSE ba.sell_avg_price END,
			value_source = t.vsrc
		FROM target t
		WHERE ba.ctid = t.rid
		  AND ba.source = 'cts'
		  AND ba.value_source IS NULL
		  AND t.close_px > 0`
	tag, err = tx.Exec(ctx, estSQL, fromDate, toDate)
	if err != nil {
		return rep, fmt.Errorf("derive CTS values: %w", err)
	}
	rep.ValuesRows = tag.RowsAffected()

	// Remaining CTS rows with lots but no close anywhere (X* warrants absent
	// from public.prices and ct_baseline.ohlc_latest). Mark honestly as
	// unpriced with zero value; never fabricate a price.
	const noPriceSQL = `
		UPDATE public.broker_activity
		SET buy_value = COALESCE(buy_value, 0),
			sell_value = COALESCE(sell_value, 0),
			net_value = COALESCE(net_value, 0),
			value_source = 'cts_no_price'
		WHERE source = 'cts'
		  AND value_source IS NULL
		  AND ($1 = '' OR date >= $1::date)
		  AND ($2 = '' OR date <= $2::date)`
	tag, err = tx.Exec(ctx, noPriceSQL, fromDate, toDate)
	if err != nil {
		return rep, fmt.Errorf("mark unpriced CTS rows: %w", err)
	}
	rep.NoPriceRows = tag.RowsAffected()

	// Report fallback rows and protected Stockbit rows in range.
	_ = tx.QueryRow(ctx, `
		SELECT COUNT(*) FILTER (WHERE value_source = 'cts_estimate_fallback'),
		       COUNT(*) FILTER (WHERE value_source = 'stockbit' OR participant_source = 'stockbit')
		FROM public.broker_activity
		WHERE source = 'cts'
		  AND ($1 = '' OR date >= $1::date)
		  AND ($2 = '' OR date <= $2::date)`, fromDate, toDate).Scan(&rep.FallbackPriceRows, &rep.StockbitProtected)

	_ = tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM public.broker_activity
		WHERE source = 'cts'
		  AND ($1 = '' OR date >= $1::date)
		  AND ($2 = '' OR date <= $2::date)
		  AND participant_source = 'unmapped'`, fromDate, toDate).Scan(&rep.UnmappedRows)

	if rep.UnmappedRows > 0 {
		rows, qerr := tx.Query(ctx, `
			SELECT DISTINCT broker_code FROM public.broker_activity
			WHERE source = 'cts'
			  AND ($1 = '' OR date >= $1::date)
			  AND ($2 = '' OR date <= $2::date)
			  AND participant_source = 'unmapped'
			ORDER BY broker_code`, fromDate, toDate)
		if qerr == nil {
			for rows.Next() {
				var code string
				if rows.Scan(&code) == nil {
					rep.UnmappedBrokers = append(rep.UnmappedBrokers, code)
				}
			}
			rows.Close()
			sort.Strings(rep.UnmappedBrokers)
		}
	}

	_ = tx.QueryRow(ctx, `
		SELECT COUNT(*) FILTER (WHERE value_source IS NULL OR buy_value IS NULL OR sell_value IS NULL),
		       COUNT(*) FILTER (WHERE participant_source IS NULL)
		FROM public.broker_activity
		WHERE source = 'cts'
		  AND ($1 = '' OR date >= $1::date)
		  AND ($2 = '' OR date <= $2::date)`, fromDate, toDate).Scan(&rep.PendingValueRows, &rep.PendingPartRows)

	if dryRun {
		return rep, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return rep, err
	}
	return rep, nil
}
