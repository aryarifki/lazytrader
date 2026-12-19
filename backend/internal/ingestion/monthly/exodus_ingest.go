package monthly

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func nz(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func newRun(ctx context.Context, db *pgxpool.Pool, source, family string, tickers, periods, rows int, notes *string) (string, error) {
	bid := newUUID()
	_, err := db.Exec(ctx, `INSERT INTO ownership_staging.ingest_runs
		(batch_id, source, family, tickers, periods, holders, rows_written, status, args, notes)
		VALUES ($1::uuid,$2,$3,$4,$5,0,$6,'running',NULL,$7)`,
		bid, source, family, tickers, periods, rows, nz(notes))
	if err != nil {
		return "", err
	}
	return bid, nil
}

func finishRun(ctx context.Context, db *pgxpool.Pool, bid, status string, tickers, periods, rows int, notes *string) {
	_, _ = db.Exec(ctx, `UPDATE ownership_staging.ingest_runs
		SET finished_at=now(), status=$1, tickers=$2, periods=$3, rows_written=$4,
		    notes=COALESCE($5, notes)
		WHERE batch_id=$6::uuid`, status, tickers, periods, rows, nz(notes), bid)
}

func failRun(ctx context.Context, db *pgxpool.Pool, bid, errMsg string) {
	if len(errMsg) > 1000 {
		errMsg = errMsg[:1000]
	}
	_, _ = db.Exec(ctx, `UPDATE ownership_staging.ingest_runs
		SET finished_at=now(), status='failed', notes=$1 WHERE batch_id=$2::uuid`, errMsg, bid)
}

func ingestHolders(ctx context.Context, db *pgxpool.Pool, rec *HolderRecord) (string, error) {
	bid := newRun2(ctx, db, Source, "holders", 1, 1, len(rec.Holders), len(rec.Holders), nil)
	tx, err := db.Begin(ctx)
	if err != nil {
		return bid, err
	}
	defer tx.Rollback(ctx)
	p := rec.Period
	_, err = tx.Exec(ctx, `INSERT INTO ownership_staging.periods (
		ticker, company_id, report_date, report_date_label,
		holder_total_shares, holder_total_pct, holder_count,
		first_available_date, last_available_date,
		source, source_endpoint, batch_id, fetched_at
	) VALUES ($1,$2,$3::date,$4,$5::numeric,$6::numeric,$7,$8::date,$9::date,$10,$11,$12::uuid,$13::timestamptz)
	ON CONFLICT (ticker, report_date) DO UPDATE SET
		company_id=EXCLUDED.company_id, report_date_label=EXCLUDED.report_date_label,
		holder_total_shares=EXCLUDED.holder_total_shares, holder_total_pct=EXCLUDED.holder_total_pct,
		holder_count=EXCLUDED.holder_count, first_available_date=EXCLUDED.first_available_date,
		last_available_date=EXCLUDED.last_available_date, source=EXCLUDED.source,
		source_endpoint=EXCLUDED.source_endpoint, batch_id=EXCLUDED.batch_id,
		fetched_at=EXCLUDED.fetched_at, ingested_at=now()`,
		p.Ticker, p.CompanyID, p.ReportDate, nz(p.ReportDateLabel),
		nz(p.HolderTotalShares), nz(p.HolderTotalPct), p.HolderCount,
		nz(p.FirstAvailableDate), nz(p.LastAvailableDate),
		p.Source, p.SourceEndpoint, bid, rec.FetchedAt)
	if err != nil {
		failRun(ctx, db, bid, err.Error())
		return bid, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM ownership_staging.holders WHERE ticker=$1 AND report_date=$2::date`, p.Ticker, p.ReportDate); err != nil {
		failRun(ctx, db, bid, err.Error())
		return bid, err
	}
	const holderSQL = `INSERT INTO ownership_staging.holders (
		ticker, report_date, investor_id, name, investor_type, classification,
		location, nationality, domicile, pct, total_shares, scrip, scripless,
		previous_total_shares, previous_pct, change_shares, change_pct,
		change_scrip, change_scripless, source, batch_id, fetched_at
	) VALUES ($1,$2::date,$3,$4,$5,$6,$7,$8,$9,$10::numeric,$11::numeric,$12::numeric,$13::numeric,
		$14::numeric,$15::numeric,$16::numeric,$17::numeric,$18::numeric,$19::numeric,
		$20,$21::uuid,$22::timestamptz)`
	batch := &pgx.Batch{}
	for _, h := range rec.Holders {
		batch.Queue(holderSQL, p.Ticker, p.ReportDate, h.InvestorID, h.Name,
			nz(h.InvestorType), nz(h.Classification), nz(h.Location), nz(h.Nationality), nz(h.Domicile),
			nz(h.Pct), nz(h.TotalShares), nz(h.Scrip), nz(h.Scripless),
			nz(h.PrevTotalShares), nz(h.PrevPct), nz(h.ChangeShares), nz(h.ChangePct),
			nz(h.ChangeScrip), nz(h.ChangeScripless), Source, bid, rec.FetchedAt)
	}
	if batch.Len() > 0 {
		br := tx.SendBatch(ctx, batch)
		for i := 0; i < batch.Len(); i++ {
			if _, err = br.Exec(); err != nil {
				_ = br.Close()
				failRun(ctx, db, bid, err.Error())
				return bid, err
			}
		}
		if err = br.Close(); err != nil {
			failRun(ctx, db, bid, err.Error())
			return bid, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		failRun(ctx, db, bid, err.Error())
		return bid, err
	}
	finishRun(ctx, db, bid, "completed", 1, 1, len(rec.Holders), nil)
	return bid, nil
}

// newRun2 matches ingest_records: source is parameterized but rows/holders differ.
func newRun2(ctx context.Context, db *pgxpool.Pool, source, family string, tickers, periods, holders, rows int, notes *string) string {
	bid := newUUID()
	var notesVal any
	if notes != nil {
		notesVal = *notes
	}
	_, _ = db.Exec(ctx, `INSERT INTO ownership_staging.ingest_runs
		(batch_id, source, family, tickers, periods, holders, rows_written, status, notes)
		VALUES ($1::uuid,$2,$3,$4,$5,$6,$7,'running',$8)`,
		bid, source, family, tickers, periods, holders, rows, notesVal)
	return bid
}

func ingestCompanyMeta(ctx context.Context, db *pgxpool.Pool, meta *CompanyMeta) (string, error) {
	bid, err := newRun(ctx, db, Source, "company_meta", 1, 0, 1, nil)
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	_, err = db.Exec(ctx, `INSERT INTO ownership_staging.company_meta (
		ticker, company_id, name, exchange, sector, sub_sector, status, country,
		source_updated_at, source, source_endpoint, batch_id, fetched_at
	) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::uuid,$13::timestamptz)
	ON CONFLICT (ticker) DO UPDATE SET
		company_id=EXCLUDED.company_id, name=EXCLUDED.name, exchange=EXCLUDED.exchange,
		sector=EXCLUDED.sector, sub_sector=EXCLUDED.sub_sector, status=EXCLUDED.status,
		country=EXCLUDED.country, source_updated_at=EXCLUDED.source_updated_at,
		source=EXCLUDED.source, source_endpoint=EXCLUDED.source_endpoint,
		batch_id=EXCLUDED.batch_id, fetched_at=EXCLUDED.fetched_at, ingested_at=now()`,
		nz(meta.Ticker), meta.CompanyID, nz(meta.Name), nz(meta.Exchange), nz(meta.Sector),
		nz(meta.SubSector), nz(meta.Status), nz(meta.Country), nz(meta.SourceUpdatedAt),
		meta.Source, meta.SourceEndpoint, bid, now)
	if err != nil {
		failRun(ctx, db, bid, err.Error())
		return bid, err
	}
	finishRun(ctx, db, bid, "completed", 1, 0, 1, nil)
	return bid, nil
}

func ingestComposition(ctx context.Context, db *pgxpool.Pool, cp *CompositionPayload, notes *string) (string, error) {
	rows := 0
	for _, e := range cp.Periods {
		rows += len(e.Items)
	}
	bid, err := newRun(ctx, db, Source, "composition", 1, len(cp.Periods), rows, notes)
	if err != nil {
		return "", err
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return bid, err
	}
	defer tx.Rollback(ctx)
	now := time.Now().UTC()
	for _, entry := range cp.Periods {
		p := entry.Period
		_, err = tx.Exec(ctx, `INSERT INTO ownership_staging.composition_periods (
			ticker, report_date, total_shares, total_scrip, total_scripless,
			scrip_pct, scripless_pct, previous_report_date, first_available_date,
			last_available_date, source, source_endpoint, batch_id, fetched_at
		) VALUES ($1,$2::date,$3::numeric,$4::numeric,$5::numeric,$6::numeric,$7::numeric,
			$8::date,$9::date,$10::date,$11,$12,$13::uuid,$14::timestamptz)
		ON CONFLICT (ticker, report_date) DO UPDATE SET
			total_shares=EXCLUDED.total_shares, total_scrip=EXCLUDED.total_scrip,
			total_scripless=EXCLUDED.total_scripless, scrip_pct=EXCLUDED.scrip_pct,
			scripless_pct=EXCLUDED.scripless_pct, previous_report_date=EXCLUDED.previous_report_date,
			first_available_date=EXCLUDED.first_available_date, last_available_date=EXCLUDED.last_available_date,
			source=EXCLUDED.source, source_endpoint=EXCLUDED.source_endpoint,
			batch_id=EXCLUDED.batch_id, fetched_at=EXCLUDED.fetched_at, ingested_at=now()`,
			p.Ticker, p.ReportDate, nz(p.TotalShares), nz(p.TotalScrip), nz(p.TotalScripless),
			nz(p.ScripPct), nz(p.ScriplessPct), nz(p.PreviousReportDate),
			nz(p.FirstAvailableDate), nz(p.LastAvailableDate), p.Source, p.SourceEndpoint, bid, now)
		if err != nil {
			failRun(ctx, db, bid, err.Error())
			return bid, err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM ownership_staging.composition_items WHERE ticker=$1 AND report_date=$2::date`, p.Ticker, p.ReportDate); err != nil {
			failRun(ctx, db, bid, err.Error())
			return bid, err
		}
		batch := &pgx.Batch{}
		for _, it := range entry.Items {
			batch.Queue(`INSERT INTO ownership_staging.composition_items (
				ticker, report_date, position, label, item_kind, shares, pct,
				previous_shares, previous_pct, color_light, color_dark,
				source, batch_id, fetched_at)
				VALUES ($1,$2::date,$3,$4,$5,$6::numeric,$7::numeric,$8::numeric,$9::numeric,$10,$11,$12,$13::uuid,$14::timestamptz)`,
				p.Ticker, p.ReportDate, it.Position, it.Label, it.ItemKind,
				nz(it.Shares), nz(it.Pct), nz(it.PreviousShares), nz(it.PreviousPct),
				nz(it.ColorLight), nz(it.ColorDark), Source, bid, now)
		}
		if batch.Len() > 0 {
			br := tx.SendBatch(ctx, batch)
			for i := 0; i < batch.Len(); i++ {
				if _, err = br.Exec(); err != nil {
					_ = br.Close()
					failRun(ctx, db, bid, err.Error())
					return bid, err
				}
			}
			if err = br.Close(); err != nil {
				failRun(ctx, db, bid, err.Error())
				return bid, err
			}
		}
	}
	if err = tx.Commit(ctx); err != nil {
		failRun(ctx, db, bid, err.Error())
		return bid, err
	}
	finishRun(ctx, db, bid, "completed", 1, len(cp.Periods), rows, notes)
	return bid, nil
}

func ingestChart(ctx context.Context, db *pgxpool.Pool, cp *ChartPayload) (string, error) {
	n := len(cp.Points)
	bid, err := newRun(ctx, db, Source, "chart", 1, 1, n, nil)
	if err != nil {
		return "", err
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return bid, err
	}
	defer tx.Rollback(ctx)
	now := time.Now().UTC()
	sourceEndpoint := fmt.Sprintf("/emitten-metadata/shareholders/%s/chart", cp.Ticker)
	_, err = tx.Exec(ctx, `INSERT INTO ownership_staging.ownership_chart_snapshots (
		ticker, value_year, shareholder_type, last_update, first_available_date,
		last_available_date, source, source_endpoint, batch_id, fetched_at
	) VALUES ($1,$2,$3,$4,$5::date,$6::date,$7,$8,$9::uuid,$10::timestamptz)
	ON CONFLICT (ticker, value_year) DO UPDATE SET
		shareholder_type=EXCLUDED.shareholder_type, last_update=EXCLUDED.last_update,
		first_available_date=EXCLUDED.first_available_date, last_available_date=EXCLUDED.last_available_date,
		source=EXCLUDED.source, source_endpoint=EXCLUDED.source_endpoint,
		batch_id=EXCLUDED.batch_id, fetched_at=EXCLUDED.fetched_at, ingested_at=now()`,
		cp.Ticker, cp.ValueYear, cp.ShareholderTyp, nz(cp.LastUpdate),
		nz(cp.FirstAvailable), nz(cp.LastAvailable), Source, sourceEndpoint, bid, now)
	if err != nil {
		failRun(ctx, db, bid, err.Error())
		return bid, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM ownership_staging.ownership_chart_points WHERE ticker=$1 AND value_year=$2`, cp.Ticker, cp.ValueYear); err != nil {
		failRun(ctx, db, bid, err.Error())
		return bid, err
	}
	batch := &pgx.Batch{}
	for _, pt := range cp.Points {
		batch.Queue(`INSERT INTO ownership_staging.ownership_chart_points (
			ticker, value_year, point_date, label, category, pct, shares,
			total_shares, total_pct, source, batch_id, fetched_at)
			VALUES ($1,$2,$3::date,$4,$5,$6::numeric,$7::numeric,$8::numeric,$9::numeric,$10,$11::uuid,$12::timestamptz)`,
			cp.Ticker, cp.ValueYear, pt.PointDate, nz(pt.Label), pt.Category,
			nz(pt.Pct), nz(pt.Shares), nz(pt.TotalShares), nz(pt.TotalPct), Source, bid, now)
	}
	if batch.Len() > 0 {
		br := tx.SendBatch(ctx, batch)
		for i := 0; i < batch.Len(); i++ {
			if _, err = br.Exec(); err != nil {
				_ = br.Close()
				failRun(ctx, db, bid, err.Error())
				return bid, err
			}
		}
		if err = br.Close(); err != nil {
			failRun(ctx, db, bid, err.Error())
			return bid, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		failRun(ctx, db, bid, err.Error())
		return bid, err
	}
	finishRun(ctx, db, bid, "completed", 1, 1, n, nil)
	return bid, nil
}

func ingestUBO(ctx context.Context, db *pgxpool.Pool, up *UBOPayload) (string, error) {
	n := len(up.Owners)
	bid, err := newRun(ctx, db, Source, "ubo", 1, 1, n, nil)
	if err != nil {
		return "", err
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return bid, err
	}
	defer tx.Rollback(ctx)
	now := time.Now().UTC()
	_, err = tx.Exec(ctx, `INSERT INTO ownership_staging.ubo_snapshots (
		ticker, from_report_date, to_report_date, source, source_endpoint, batch_id, fetched_at
	) VALUES ($1,$2::date,$3::date,$4,$5,$6::uuid,$7::timestamptz)
	ON CONFLICT (ticker, from_report_date, to_report_date) DO UPDATE SET
		source=EXCLUDED.source, source_endpoint=EXCLUDED.source_endpoint,
		batch_id=EXCLUDED.batch_id, fetched_at=EXCLUDED.fetched_at, ingested_at=now()`,
		up.Ticker, up.FromReportDate, up.ToReportDate, up.Source, up.SourceEndpoint, bid, now)
	if err != nil {
		failRun(ctx, db, bid, err.Error())
		return bid, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM ownership_staging.ubo_owners
		WHERE ticker=$1 AND from_report_date=$2::date AND to_report_date=$3::date`,
		up.Ticker, up.FromReportDate, up.ToReportDate); err != nil {
		failRun(ctx, db, bid, err.Error())
		return bid, err
	}
	batch := &pgx.Batch{}
	for _, o := range up.Owners {
		batch.Queue(`INSERT INTO ownership_staging.ubo_owners (
			ticker, from_report_date, to_report_date, name, pct_to, pct_from,
			subholdings, source, batch_id, fetched_at)
			VALUES ($1,$2::date,$3::date,$4,$5::numeric,$6::numeric,$7::jsonb,$8,$9::uuid,$10::timestamptz)`,
			up.Ticker, up.FromReportDate, up.ToReportDate, o.Name,
			nz(o.PctTo), nz(o.PctFrom), o.Subholdings, Source, bid, now)
	}
	if batch.Len() > 0 {
		br := tx.SendBatch(ctx, batch)
		for i := 0; i < batch.Len(); i++ {
			if _, err = br.Exec(); err != nil {
				_ = br.Close()
				failRun(ctx, db, bid, err.Error())
				return bid, err
			}
		}
		if err = br.Close(); err != nil {
			failRun(ctx, db, bid, err.Error())
			return bid, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		failRun(ctx, db, bid, err.Error())
		return bid, err
	}
	finishRun(ctx, db, bid, "completed", 1, 1, n, nil)
	return bid, nil
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return strings.TrimSpace(err.Error())
}
