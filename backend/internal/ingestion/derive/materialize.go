package derive

import (
	"context"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RetailBrokers mirrors materialize_mmd_features.RETAIL_BROKERS.
var RetailBrokers = []string{"CC", "EP", "GR", "KK", "NI", "PD", "XC", "XL", "YP"}

// warmupCalendarDays is the rolling-window warmup used by the upstream script.
const warmupCalendarDays = 45

// FeatureRow is one terminal_engine.mmd_daily_features row.
type FeatureRow struct {
	Ticker        string
	DateISO       time.Time
	RetailNet     float64
	Pearson20d    float64
	PartisipasiFF float64
	Volume        int64
	Close         float64
}

// MaterializeFeatures ports materialize_mmd_features.py. It computes the
// retail net ratio, a 20-day rolling Pearson correlation of close vs
// cumulative net volume, and the foreign participation fraction.
//
// targetDate restricts the UPSERT to one date while still loading the warmup
// window needed for the rolling correlation (same contract as upstream --date).
func MaterializeFeatures(ctx context.Context, db *pgxpool.Pool, targetDate time.Time) (int, error) {
	loadStart := targetDate.AddDate(0, 0, -warmupCalendarDays)
	type candle struct {
		ticker    string
		date      time.Time
		close     float64
		volume    int64
		netVolume int64
		buy       map[string]float64
		sell      map[string]float64
		part      float64
	}
	rows, err := db.Query(ctx, `
		SELECT m.ticker, m.date_iso, COALESCE(m.close,0)::float8,
		       COALESCE(m.volume,0)::bigint, COALESCE(m.net_volume,0)::bigint,
		       m.buy_brokers, m.sell_brokers,
		       COALESCE(f.partisipasi_asing,0)::float8
		FROM terminal_engine.mmd_daily_candles m
		LEFT JOIN terminal_engine.foreign_flow_daily f
		  ON f.ticker = m.ticker AND f.date_iso = m.date_iso
		WHERE m.date_iso >= $1 AND m.date_iso <= $2
		ORDER BY m.ticker ASC, m.date_iso ASC`, loadStart, targetDate)
	if err != nil {
		return 0, err
	}
	byTicker := map[string][]candle{}
	for rows.Next() {
		var c candle
		if err := rows.Scan(&c.ticker, &c.date, &c.close, &c.volume, &c.netVolume,
			&c.buy, &c.sell, &c.part); err != nil {
			rows.Close()
			return 0, err
		}
		byTicker[c.ticker] = append(byTicker[c.ticker], c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	out := []FeatureRow{}
	for tk, series := range byTicker {
		cumNet := 0.0
		cumSeries := make([]float64, len(series))
		for i, c := range series {
			cumNet += float64(c.netVolume)
			cumSeries[i] = cumNet
		}
		closes := make([]float64, len(series))
		for i, c := range series {
			closes[i] = c.close
		}
		for i, c := range series {
			if !c.date.Equal(targetDate) {
				continue
			}
			ratio := 0.0
			if c.volume > 0 {
				buyLots, sellLots := 0.0, 0.0
				for _, b := range RetailBrokers {
					buyLots += c.buy[b]
					sellLots += c.sell[b]
				}
				ratio = clamp((buyLots-sellLots)*100/float64(c.volume), -1, 1)
			}
			// Rolling 20-period correlation with min_periods=5 (pandas default).
			start := maxInt(0, i-19)
			corr := rollingCorr(closes[start:i+1], cumSeries[start:i+1], 5)
			out = append(out, FeatureRow{
				Ticker: tk, DateISO: c.date,
				RetailNet:     round6(ratio),
				Pearson20d:    round6(clamp(corr, -1, 1)),
				PartisipasiFF: round6(clamp(c.part/100, 0, 1)),
				Volume:        c.volume,
				Close:         math.Round(c.close*100) / 100,
			})
		}
	}
	return writeFeatures(ctx, db, out, time.Now().UTC())
}

// rollingCorr mirrors pandas rolling(window).corr with min_periods.
func rollingCorr(x, y []float64, minPeriods int) float64 {
	if len(x) < minPeriods || len(x) != len(y) {
		return 0
	}
	n := float64(len(x))
	mx, my := 0.0, 0.0
	for i := range x {
		mx += x[i]
		my += y[i]
	}
	mx /= n
	my /= n
	num, dx, dy := 0.0, 0.0, 0.0
	for i := range x {
		a := x[i] - mx
		b := y[i] - my
		num += a * b
		dx += a * a
		dy += b * b
	}
	if dx == 0 || dy == 0 {
		return 0
	}
	return num / math.Sqrt(dx*dy)
}

func round6(v float64) float64 { return math.Round(v*1e6) / 1e6 }

func writeFeatures(ctx context.Context, db *pgxpool.Pool, rows []FeatureRow, fetchedAt time.Time) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const sql = `
		INSERT INTO terminal_engine.mmd_daily_features
		  (ticker, date_iso, mmd_retail_net_ratio, mmd_pearson_20d,
		   ff_partisipasi_asing, volume, close, source, source_fetched_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,'cts_derived',$8)
		ON CONFLICT (ticker, date_iso) DO UPDATE SET
			mmd_retail_net_ratio=EXCLUDED.mmd_retail_net_ratio,
			mmd_pearson_20d=EXCLUDED.mmd_pearson_20d,
			ff_partisipasi_asing=EXCLUDED.ff_partisipasi_asing,
			volume=EXCLUDED.volume, close=EXCLUDED.close,
			created_at=CURRENT_TIMESTAMP,
			source=EXCLUDED.source, source_fetched_at=EXCLUDED.source_fetched_at`
	const chunk = 500
	for start := 0; start < len(rows); start += chunk {
		end := minInt(start+chunk, len(rows))
		batch := &pgx.Batch{}
		for _, r := range rows[start:end] {
			batch.Queue(sql, r.Ticker, r.DateISO, r.RetailNet, r.Pearson20d,
				r.PartisipasiFF, r.Volume, r.Close, fetchedAt)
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
