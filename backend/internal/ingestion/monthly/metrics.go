package monthly

import (
	"context"
	"fmt"
	"log"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const publishedAtLagDays = 10

type metricInputRow struct {
	Ticker, PeriodDate string
	TotalSID           int64
	SIDChangeMom       int64
	SIDChangePct       float64
	ForeignNamedPct    float64
	ForeignHiddenPct   float64
	RetailPct          float64
	LocalNonRetailPct  float64
	PublishedAt        *string
	PublishedAtEst     bool
	IsEstimated        bool
	Source             string
	IsValid            bool
	PrevRetail         *float64
}

type priceSeries struct {
	Dates  []string
	Closes []float64
	Vols   []int64
	Vals   []float64
}

func bisectRight(dates []string, target string, hi int) int {
	return sort.Search(hi, func(i int) bool { return dates[i] > target })
}

// RebuildMonthlyMetrics ports tools/backfill_monthly_ownership_from_ksei.py.
func RebuildMonthlyMetrics(ctx context.Context, db *pgxpool.Pool) error {
	started := time.Now()
	alter := `ALTER TABLE public.monthly_ownership_metrics
		ADD COLUMN IF NOT EXISTS published_at DATE,
		ADD COLUMN IF NOT EXISTS published_at_is_estimated BOOLEAN NOT NULL DEFAULT TRUE,
		ADD COLUMN IF NOT EXISTS is_estimated BOOLEAN DEFAULT FALSE,
		ADD COLUMN IF NOT EXISTS source VARCHAR(50) DEFAULT 'KSEI',
		ADD COLUMN IF NOT EXISTS is_valid BOOLEAN DEFAULT TRUE,
		ALTER COLUMN current_price DROP NOT NULL,
		ALTER COLUMN avg_accumulation_price DROP NOT NULL,
		ALTER COLUMN current_price SET DEFAULT 0.0,
		ALTER COLUMN avg_accumulation_price SET DEFAULT 0.0;
		CREATE INDEX IF NOT EXISTS idx_mom_published_at ON public.monthly_ownership_metrics (published_at);
		CREATE INDEX IF NOT EXISTS idx_mom_source ON public.monthly_ownership_metrics (source);
		CREATE INDEX IF NOT EXISTS idx_mom_is_valid ON public.monthly_ownership_metrics (is_valid);`
	if _, err := db.Exec(ctx, alter); err != nil {
		return fmt.Errorf("alter monthly_ownership_metrics: %w", err)
	}

	query := fmt.Sprintf(`
		WITH sid_monthly AS (
			SELECT DISTINCT ON (ticker, date_trunc('month', period_date))
				ticker,
				date_trunc('month', period_date)::date AS month_start,
				period_date,
				total_shareholders,
				change_shareholders,
				pct_shareholders_change,
				ksei_pct_ritel
			FROM ownership_staging.v_sid_history
			ORDER BY ticker, date_trunc('month', period_date), period_date DESC
		),
		base AS (
			SELECT
				k.ticker,
				k.period_date,
				COALESCE(s_cur.total_shareholders, s_prev.total_shareholders, 0) AS total_sid,
				COALESCE(s_cur.change_shareholders, 0) AS sid_change_mom,
				COALESCE(s_cur.pct_shareholders_change, 0.0) AS sid_change_pct,
				COALESCE(k.pct_asing_gt1, 0.0) AS foreign_named_pct,
				COALESCE(k.pct_asing_lt1, 0.0) AS foreign_hidden_pct,
				CASE
					WHEN COALESCE(k.pct_ritel_pure, 0.0) > 0 THEN k.pct_ritel_pure
					WHEN COALESCE(s_cur.ksei_pct_ritel, 0.0) > 0 THEN s_cur.ksei_pct_ritel
					ELSE COALESCE(k.pct_ritel_ksei_id, 0.0)
				END AS retail_pct,
				COALESCE(k.pct_local_institution, 0.0) AS local_non_retail_pct,
				(k.period_date + INTERVAL '%d days')::date AS published_at,
				TRUE AS published_at_is_estimated,
				FALSE AS is_estimated,
				'KSEI_STAGING' AS source,
				COALESCE(k.is_valid, TRUE) AS is_valid
			FROM ownership_staging.v_composition_ksei_normalized k
			LEFT JOIN sid_monthly s_cur
				ON k.ticker = s_cur.ticker
			   AND date_trunc('month', k.period_date)::date = s_cur.month_start
			LEFT JOIN LATERAL (
				SELECT total_shareholders
				FROM ownership_staging.v_sid_history sp
				WHERE sp.ticker = k.ticker
				  AND sp.period_date <= (date_trunc('month', k.period_date) + INTERVAL '1 month - 1 day')::date
				  AND sp.period_date >= (k.period_date - INTERVAL '65 days')::date
				ORDER BY sp.period_date DESC
				LIMIT 1
			) s_prev ON TRUE
		)
		SELECT b.ticker, b.period_date::text, b.total_sid::bigint, b.sid_change_mom::bigint,
		       b.sid_change_pct::float8, b.foreign_named_pct::float8, b.foreign_hidden_pct::float8,
		       b.retail_pct::float8, b.local_non_retail_pct::float8, b.published_at::text,
		       b.published_at_is_estimated, b.is_estimated, b.source::text, b.is_valid,
		       LAG(b.retail_pct) OVER (PARTITION BY b.ticker ORDER BY b.period_date)::float8
		FROM base b
		ORDER BY b.ticker, b.period_date`, publishedAtLagDays)
	rows, err := db.Query(ctx, query)
	if err != nil {
		return fmt.Errorf("query staging views: %w", err)
	}
	var data []metricInputRow
	for rows.Next() {
		var r metricInputRow
		if err := rows.Scan(&r.Ticker, &r.PeriodDate, &r.TotalSID, &r.SIDChangeMom,
			&r.SIDChangePct, &r.ForeignNamedPct, &r.ForeignHiddenPct, &r.RetailPct,
			&r.LocalNonRetailPct, &r.PublishedAt, &r.PublishedAtEst, &r.IsEstimated,
			&r.Source, &r.IsValid, &r.PrevRetail); err != nil {
			rows.Close()
			return fmt.Errorf("scan staging row: %w", err)
		}
		data = append(data, r)
	}
	rows.Close()
	log.Printf("[KSEI_METRICS] rows=%d", len(data))
	if len(data) == 0 {
		return nil
	}
	var latestPriceDate *string
	_ = db.QueryRow(ctx, `SELECT MAX(date)::text FROM public.prices WHERE close > 0 AND volume > 0`).Scan(&latestPriceDate)
	minPeriod, maxPeriod := data[0].PeriodDate, data[0].PeriodDate
	for _, r := range data {
		if r.PeriodDate < minPeriod {
			minPeriod = r.PeriodDate
		}
		if r.PeriodDate > maxPeriod {
			maxPeriod = r.PeriodDate
		}
	}
	minT, _ := time.Parse("2006-01-02", minPeriod)
	priceStart := minT.AddDate(0, 0, -200).Format("2006-01-02")
	pxRows, err := db.Query(ctx, `SELECT ticker, date::text, close::float8, volume::bigint,
		COALESCE(NULLIF(value, 0), close * volume)::float8
		FROM public.prices
		WHERE date >= $1::date AND close > 0 AND volume > 0
		ORDER BY ticker ASC, date ASC`, priceStart)
	if err != nil {
		return fmt.Errorf("load prices: %w", err)
	}
	pxByTicker := map[string]*priceSeries{}
	for pxRows.Next() {
		var tk, dt string
		var cl, val float64
		var vol int64
		if err := pxRows.Scan(&tk, &dt, &cl, &vol, &val); err != nil {
			pxRows.Close()
			return fmt.Errorf("scan price: %w", err)
		}
		s := pxByTicker[tk]
		if s == nil {
			s = &priceSeries{}
			pxByTicker[tk] = s
		}
		s.Dates = append(s.Dates, dt)
		s.Closes = append(s.Closes, cl)
		s.Vols = append(s.Vols, vol)
		s.Vals = append(s.Vals, val)
	}
	pxRows.Close()

	batch := &pgx.Batch{}
	queued := 0
	flush := func() error {
		if batch.Len() == 0 {
			return nil
		}
		br := db.SendBatch(ctx, batch)
		for i := 0; i < batch.Len(); i++ {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return err
			}
		}
		if err := br.Close(); err != nil {
			return err
		}
		batch = &pgx.Batch{}
		queued = 0
		return nil
	}
	const upsert = `INSERT INTO public.monthly_ownership_metrics (
			ticker, period_date, total_sid, sid_change_mom, sid_change_pct,
			foreign_named_pct, foreign_hidden_pct, retail_pct, local_non_retail_pct,
			published_at, published_at_is_estimated, is_estimated, source, is_valid,
			current_price, avg_accumulation_price, underwater_pct, estimated_nyangkut_pct,
			is_nyangkut_zone, rar_score, pbi_score, is_hero_badge)
		VALUES ($1,$2::date,$3,$4,$5,$6,$7,$8,$9,$10::date,$11,$12,$13,$14,
			$15,$16,$17,$18,$19,$20,$21,$22)
		ON CONFLICT (ticker, period_date) DO UPDATE SET
			total_sid=EXCLUDED.total_sid, sid_change_mom=EXCLUDED.sid_change_mom,
			sid_change_pct=EXCLUDED.sid_change_pct, foreign_named_pct=EXCLUDED.foreign_named_pct,
			foreign_hidden_pct=EXCLUDED.foreign_hidden_pct, retail_pct=EXCLUDED.retail_pct,
			local_non_retail_pct=EXCLUDED.local_non_retail_pct, published_at=EXCLUDED.published_at,
			published_at_is_estimated=EXCLUDED.published_at_is_estimated,
			is_estimated=EXCLUDED.is_estimated, source=EXCLUDED.source, is_valid=EXCLUDED.is_valid,
			current_price=EXCLUDED.current_price, avg_accumulation_price=EXCLUDED.avg_accumulation_price,
			underwater_pct=EXCLUDED.underwater_pct,
			estimated_nyangkut_pct=EXCLUDED.estimated_nyangkut_pct,
			is_nyangkut_zone=EXCLUDED.is_nyangkut_zone, rar_score=EXCLUDED.rar_score,
			pbi_score=EXCLUDED.pbi_score, is_hero_badge=EXCLUDED.is_hero_badge,
			updated_at=CURRENT_TIMESTAMP`
	for _, r := range data {
		prev := 0.0
		var retailDelta float64
		if r.PrevRetail != nil {
			prev = *r.PrevRetail
			retailDelta = r.RetailPct - prev
		} else {
			retailDelta = 0
		}
		_ = prev
		rar := roundFloat(math.Min(200.0, r.RetailPct*1.5+math.Max(0, retailDelta)*12.0+math.Max(0, r.SIDChangePct)*4.0), 1)
		var curPrice, vwap, underwater, nyangkutPct, pbi float64
		nyZone := false
		px := pxByTicker[r.Ticker]
		if px != nil && len(px.Dates) > 0 {
			refDate := r.PeriodDate
			if r.PeriodDate == maxPeriod && latestPriceDate != nil && *latestPriceDate != "" {
				refDate = *latestPriceDate
			}
			endIdx := bisectRight(px.Dates, refDate, len(px.Dates))
			if endIdx > 0 {
				refT, _ := time.Parse("2006-01-02", refDate)
				cutoff := refT.AddDate(0, 0, -180).Format("2006-01-02")
				startIdx := bisectRight(px.Dates, cutoff, endIdx)
				for startIdx > 0 && px.Dates[startIdx-1] >= cutoff {
					startIdx--
				}
				if endIdx-startIdx == 0 {
					startIdx = endIdx - 100
					if startIdx < 0 {
						startIdx = 0
					}
				}
				winCloses := px.Closes[startIdx:endIdx]
				winVols := px.Vols[startIdx:endIdx]
				winVals := px.Vals[startIdx:endIdx]
				var totalVol int64
				valSum := 0.0
				for i := range winVols {
					totalVol += winVols[i]
					valSum += winVals[i]
				}
				if totalVol > 0 && len(winCloses) > 0 {
					curPrice = roundFloat(winCloses[len(winCloses)-1], 2)
					vwap = roundFloat(valSum/float64(totalVol), 2)
					if vwap > 0 {
						underwater = roundFloat((curPrice-vwap)/vwap*100.0, 2)
					}
					var nyVol int64
					for i, c := range winCloses {
						if c > curPrice {
							nyVol += winVols[i]
						}
					}
					nyangkutPct = roundFloat(float64(nyVol)/float64(totalVol)*100.0, 1)
					nyZone = underwater < 0.0
					if underwater < 0.0 {
						pbi = roundFloat(math.Min(100.0,
							math.Min(rar, 100.0)*0.45+math.Min(-underwater, 60.0)*0.90+nyangkutPct*0.15), 1)
					}
				}
			}
		}
		hero := underwater < -5.0 && (retailDelta > 0.0 || r.SIDChangeMom > 0)
		batch.Queue(upsert, r.Ticker, r.PeriodDate, r.TotalSID, r.SIDChangeMom, r.SIDChangePct,
			r.ForeignNamedPct, r.ForeignHiddenPct, r.RetailPct, r.LocalNonRetailPct,
			nz(r.PublishedAt), r.PublishedAtEst, r.IsEstimated, r.Source, r.IsValid,
			curPrice, vwap, underwater, nyangkutPct, nyZone, rar, pbi, hero)
		queued++
		if queued >= 1000 {
			if err := flush(); err != nil {
				return fmt.Errorf("upsert metrics: %w", err)
			}
		}
	}
	if err := flush(); err != nil {
		return fmt.Errorf("upsert metrics: %w", err)
	}
	log.Printf("[KSEI_METRICS] upserted=%d elapsed=%s", len(data), time.Since(started).Round(time.Second))
	return nil
}
