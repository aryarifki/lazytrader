package derive

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CandleRow is one terminal_engine.mmd_daily_candles row.
type CandleRow struct {
	Ticker     string
	DateISO    time.Time
	DateStr    string
	FileName   string
	Open       *float64
	High       *float64
	Low        *float64
	Close      *float64
	Volume     int64
	Prev       float64
	TAvg       *float64
	NetVolume  int64
	BuyBrokers map[string]float64
	SellBrokers map[string]float64
}

// BuildCandles ports populate_real_mmd_v2.py for a single trade date.
// Aggregation happens in SQL (jsonb_object_agg) exactly like v2 so the memory
// profile stays flat regardless of universe size.
func BuildCandles(ctx context.Context, db *pgxpool.Pool, date time.Time, lookbackDays int) ([]CandleRow, error) {
	// 1. OHLCV + previous close, only for tickers with enough broker activity.
	const priceSQL = `
		WITH active AS (
			SELECT ticker FROM public.broker_activity
			WHERE date >= $1::date - ($2::int * INTERVAL '1 day')
			GROUP BY ticker HAVING COUNT(*) >= 50
		)
		SELECT p.ticker, p.open, p.high, p.low, p.close, p.volume,
		       COALESCE(p.value, 0)::float8,
		       LAG(p.close) OVER (PARTITION BY p.ticker ORDER BY p.date ASC)
		FROM public.prices p
		JOIN active a ON a.ticker = p.ticker
		WHERE p.date = $1 AND p.volume > 0
		ORDER BY p.ticker`
	rows, err := db.Query(ctx, priceSQL, date, lookbackDays)
	if err != nil {
		return nil, err
	}
	type raw struct {
		tk      string
		op, hi, lo, cl *float64
		vol     int64
		val     float64
		prev    *float64
	}
	raws := []raw{}
	for rows.Next() {
		var r raw
		if err := rows.Scan(&r.tk, &r.op, &r.hi, &r.lo, &r.cl, &r.vol, &r.val, &r.prev); err != nil {
			rows.Close()
			return nil, err
		}
		raws = append(raws, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(raws) == 0 {
		return nil, nil
	}
	tickers := make([]string, 0, len(raws))
	for _, r := range raws {
		tickers = append(tickers, strings.ToUpper(r.tk))
	}

	// 2. Server-side broker aggregation for the single date (v2 formula).
	const brokerSQL = `
		WITH px AS (
			SELECT ticker,
			       CASE WHEN volume > 0 AND value > 0
			            THEN value::float8 / volume::float8
			            ELSE close::float8 END AS ref_px
			FROM public.prices WHERE date = $1
		),
		ba AS (
			SELECT a.ticker, a.broker_code,
			       CASE WHEN a.buy_lot > 0 THEN a.buy_lot::numeric
			            WHEN a.buy_value > 0 AND COALESCE(px.ref_px,0) > 0
			              THEN round((a.buy_value::float8 / (px.ref_px * 100.0))::numeric, 2)
			            ELSE 0 END AS b_lot,
			       CASE WHEN a.sell_lot > 0 THEN a.sell_lot::numeric
			            WHEN a.sell_value > 0 AND COALESCE(px.ref_px,0) > 0
			              THEN round((a.sell_value::float8 / (px.ref_px * 100.0))::numeric, 2)
			            ELSE 0 END AS s_lot
			FROM public.broker_activity a
			LEFT JOIN px ON px.ticker = a.ticker
			WHERE a.date = $1 AND a.ticker = ANY($2::varchar[])
		)
		SELECT ticker,
		       COALESCE(jsonb_object_agg(broker_code, b_lot) FILTER (WHERE b_lot > 0), '{}'::jsonb),
		       COALESCE(jsonb_object_agg(broker_code, s_lot) FILTER (WHERE s_lot > 0), '{}'::jsonb)
		FROM ba GROUP BY ticker`
	brows, err := db.Query(ctx, brokerSQL, date, tickers)
	if err != nil {
		return nil, err
	}
	type bk struct {
		buy  map[string]float64
		sell map[string]float64
	}
	brokerMap := map[string]bk{}
	for brows.Next() {
		var tk string
		var buy, sell map[string]float64
		if err := brows.Scan(&tk, &buy, &sell); err != nil {
			brows.Close()
			return nil, err
		}
		brokerMap[strings.ToUpper(tk)] = bk{buy: buy, sell: sell}
	}
	brows.Close()
	if err := brows.Err(); err != nil {
		return nil, err
	}

	out := make([]CandleRow, 0, len(raws))
	for _, r := range raws {
		tk := strings.ToUpper(r.tk)
		cl := 0.0
		if r.cl != nil {
			cl = *r.cl
		}
		prev := cl
		if r.prev != nil {
			prev = *r.prev
		}
		// tavg: value/volume when available, else mean of O/H/L/C (v1 formula).
		var tavg float64
		if r.vol > 0 && r.val > 0 {
			tavg = math.Round(r.val / float64(r.vol))
		} else if r.cl != nil {
			o := cl
			h := cl
			l := cl
			if r.op != nil {
				o = *r.op
			}
			if r.hi != nil {
				h = *r.hi
			}
			if r.lo != nil {
				l = *r.lo
			}
			tavg = math.Round((o + h + l + cl) / 4)
		}
		b := brokerMap[tk]
		if b.buy == nil {
			b.buy = map[string]float64{}
		}
		if b.sell == nil {
			b.sell = map[string]float64{}
		}
		netVol := int64(0)
		if len(b.buy) > 0 || len(b.sell) > 0 {
			netVol = int64(topN(b.buy, 5) - topN(b.sell, 5))
		}
		out = append(out, CandleRow{
			Ticker: tk, DateISO: date, DateStr: date.Format("02/01/2006"),
			FileName: fmt.Sprintf("REAL_%s.csv", date.Format("20060102")),
			Open: r.op, High: r.hi, Low: r.lo, Close: r.cl,
			Volume: r.vol, Prev: prev, TAvg: &tavg, NetVolume: netVol,
			BuyBrokers: b.buy, SellBrokers: b.sell,
		})
	}
	return out, nil
}

// WriteCandles upserts candles with provenance. It never touches rows whose
// source is the CTS backfill (source='cts_backfill'): that pass owns the
// broker summary for thin days.
func WriteCandles(ctx context.Context, db *pgxpool.Pool, rows []CandleRow, source string, fetchedAt time.Time) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const sql = `
		INSERT INTO terminal_engine.mmd_daily_candles
		  (date_iso, ticker, date_str, file_name, open, high, low, close,
		   volume, prev, tavg, net_volume, buy_brokers, sell_brokers,
		   source, source_fetched_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
		ON CONFLICT (ticker, date_iso) DO UPDATE SET
			open = EXCLUDED.open, high = EXCLUDED.high, low = EXCLUDED.low,
			close = EXCLUDED.close, volume = EXCLUDED.volume, prev = EXCLUDED.prev,
			tavg = EXCLUDED.tavg, net_volume = EXCLUDED.net_volume,
			buy_brokers = EXCLUDED.buy_brokers, sell_brokers = EXCLUDED.sell_brokers,
			source = EXCLUDED.source, source_fetched_at = EXCLUDED.source_fetched_at
		WHERE terminal_engine.mmd_daily_candles.source IS DISTINCT FROM 'cts_backfill'`

	const chunk = 500
	for start := 0; start < len(rows); start += chunk {
		end := start + chunk
		if end > len(rows) {
			end = len(rows)
		}
		batch := &pgx.Batch{}
		for _, r := range rows[start:end] {
			batch.Queue(sql, r.DateISO, r.Ticker, r.DateStr, r.FileName,
				r.Open, r.High, r.Low, r.Close, r.Volume, r.Prev, r.TAvg,
				r.NetVolume, r.BuyBrokers, r.SellBrokers, source, fetchedAt)
		}
		br := tx.SendBatch(ctx, batch)
		if err := br.Close(); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(rows), nil
}

// RebuildTickersMeta ports the mmd_tickers_meta rebuild of populate_real_mmd_v2.py.
func RebuildTickersMeta(ctx context.Context, db *pgxpool.Pool, source string, fetchedAt time.Time) error {
	_, err := db.Exec(ctx, `
		DELETE FROM terminal_engine.mmd_tickers_meta;
		INSERT INTO terminal_engine.mmd_tickers_meta (
			ticker, company_name, last_date, earliest_date, latest_date,
			last_close, last_volume, last_tavg, last_net_volume, total_days, is_active
		)
		SELECT
			c.ticker,
			COALESCE(p.name, s.company_name, m.company_name, c.ticker || ' Tbk.'),
			MAX(c.date_iso), MIN(c.date_iso), MAX(c.date_iso),
			(SELECT close FROM terminal_engine.mmd_daily_candles WHERE ticker=c.ticker ORDER BY date_iso DESC LIMIT 1),
			(SELECT volume FROM terminal_engine.mmd_daily_candles WHERE ticker=c.ticker ORDER BY date_iso DESC LIMIT 1),
			(SELECT tavg FROM terminal_engine.mmd_daily_candles WHERE ticker=c.ticker ORDER BY date_iso DESC LIMIT 1),
			(SELECT net_volume FROM terminal_engine.mmd_daily_candles WHERE ticker=c.ticker ORDER BY date_iso DESC LIMIT 1),
			COUNT(*), TRUE
		FROM terminal_engine.mmd_daily_candles c
		LEFT JOIN ownership_staging.idx_company_profiles p ON p.ticker = c.ticker
		LEFT JOIN public.stocks s ON s.ticker = c.ticker
		LEFT JOIN public.master_emiten m ON m.ticker = c.ticker
		GROUP BY c.ticker, p.name, s.company_name, m.company_name`)
	return err
}

