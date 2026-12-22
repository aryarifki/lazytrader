// Command stockbit menjalankan Stockbit pelengkap (Tahap 3) dengan quota guard
// bersama dan menghasilkan laporan cakupan terukur. Tidak pernah mencetak token.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aryarifki/lazytrader/backend/internal/ingestion/stockbit"
	"github.com/jackc/pgx/v5/pgxpool"
)

type flowWithTicker struct {
	ticker string
	flow   *stockbit.Flow
}

type report struct {
	Date              string  `json:"date"`
	Scope             string  `json:"scope"`
	Mode              string  `json:"mode"`
	Role              string  `json:"role"`
	RatePerMin        float64 `json:"rate_per_min"`
	TickersTotal      int     `json:"tickers_total"`
	TickersProcessed  int     `json:"tickers_processed"`
	TickersLabeled    int     `json:"tickers_labeled"`
	LabelCoveragePct  float64 `json:"label_coverage_pct"`
	ActivityRows      int     `json:"activity_rows"`
	ActiveUpserted    int     `json:"active_upserted,omitempty"`
	ActiveCtsKeptLots int     `json:"active_cts_kept_lots,omitempty"`
	Requests          int64   `json:"requests"`
	SilentThrottles   int64   `json:"silent_throttles"`
	Rotations         int64   `json:"rotations"`
	QuotaUsed         int     `json:"quota_used"`
	QuotaRemaining    int     `json:"quota_remaining"`
	StopReason        string  `json:"stop_reason"`
	ErrorCount        int     `json:"error_count,omitempty"`
	FirstError        string  `json:"first_error,omitempty"`
	DurationMS        int64   `json:"duration_ms"`
	Note              string  `json:"note"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "[stockbit] ERROR:", err)
		os.Exit(1)
	}
}

func run() error {
	dateFlag := flag.String("date", time.Now().UTC().Format("2006-01-02"), "tanggal perdagangan YYYY-MM-DD")
	scope := flag.String("scope", "priority", "priority|all")
	mode := flag.String("mode", "dry-run", "dry-run|shadow|active")
	role := flag.String("role", "daily", "daily|backfill (peran kuota)")
	cfgPath := flag.String("config", "/root/lazytrader/config/priority_tickers.yaml", "path priority_tickers.yaml")
	limit := flag.Int("limit", 0, "maksimal emiten (0 = semua)")
	rate := flag.Float64("rate", 90, "maksimal request/menit")
	outPath := flag.String("out", "", "path laporan JSON (opsional)")
	verbose := flag.Bool("verbose", false, "log error per emiten ke stderr")
	flag.Parse()

	if *scope != "priority" && *scope != "all" {
		return errors.New("-scope harus priority atau all")
	}
	if *mode != "dry-run" && *mode != "shadow" && *mode != "active" {
		return errors.New("-mode harus dry-run, shadow, atau active")
	}
	if *mode == "active" && *scope != "priority" {
		return errors.New("-mode active hanya untuk -scope priority (enrichment emiten prioritas)")
	}
	if *role != "daily" && *role != "backfill" {
		return errors.New("-role harus daily atau backfill")
	}
	tradeDate, err := time.Parse("2006-01-02", *dateFlag)
	if err != nil {
		return fmt.Errorf("-date tidak valid: %w", err)
	}
	iso := tradeDate.Format("2006-01-02")

	token := strings.TrimSpace(os.Getenv("BROKER_API_TOKEN"))
	if token == "" {
		return errors.New("BROKER_API_TOKEN belum dikonfigurasi di environment")
	}
	quota := stockbit.NewQuota()
	defer quota.Close()
	limiter := stockbit.NewLimiter(*rate)
	client, err := stockbit.NewClient(token, quota, limiter)
	if err != nil {
		return err
	}

	var pool *pgxpool.Pool
	if *scope == "all" || *mode == "shadow" || *mode == "active" {
		dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
		if dsn == "" {
			return errors.New("DATABASE_URL wajib untuk scope=all atau mode=shadow")
		}
		pool, err = pgxpool.New(context.Background(), dsn)
		if err != nil {
			return err
		}
		defer pool.Close()
	}

	tickers, err := resolveTickers(context.Background(), pool, *scope, *cfgPath, iso)
	if err != nil {
		return err
	}
	if *limit > 0 && len(tickers) > *limit {
		tickers = tickers[:*limit]
	}

	start := time.Now()
	r := &report{
		Date: iso, Scope: *scope, Mode: *mode, Role: *role,
		RatePerMin: *rate, TickersTotal: len(tickers),
		Note: "Label bandar untuk emiten prioritas; foreign_signal/conclusion_flow sengaja NULL (kolom mati, docs/SIGNAL_AUDIT.md).",
	}
	ctx := context.Background()
	flows := []flowWithTicker{}
	activities := []stockbit.Activity{}

	batchSize := 20
	batchTickers, batchLabeled := 0, 0
	for i, tk := range tickers {
		if client.EarlyStopped() {
			r.StopReason = "circuit_breaker_early_stop"
			break
		}
		ok, reason := quota.CanConsume(ctx, *role, 1)
		if !ok {
			r.StopReason = reason
			break
		}
		md, err := client.FetchMD(ctx, tk, iso, iso)
		r.TickersProcessed++
		batchTickers++
		if err != nil {
			var qs *stockbit.QuotaStopped
			if errors.As(err, &qs) {
				r.StopReason = qs.Reason
				break
			}
			r.ErrorCount++
			if r.FirstError == "" {
				msg := err.Error()
				if len(msg) > 160 {
					msg = msg[:160]
				}
				r.FirstError = msg
			}
			if *verbose {
				fmt.Fprintf(os.Stderr, "[stockbit] %s: %v\n", tk, err)
			}
			batchLabeled++
			continue // genuine empty / HTTP error: not a silent-throttle failure
		}
		flow := stockbit.BuildFlow(tk, md, time.Now().UTC())
		if flow == nil {
			continue
		}
		flows = append(flows, flowWithTicker{ticker: tk, flow: flow})
		activities = append(activities, stockbit.BuildActivities(tk, md, time.Now().UTC())...)
		r.TickersLabeled++
		batchLabeled++

		if (i+1)%batchSize == 0 {
			throttlePct := float64(batchTickers-batchLabeled) / float64(batchTickers) * 100
			yieldPct := float64(batchLabeled) / float64(batchTickers) * 100
			switch client.ReportBatch(throttlePct, yieldPct) {
			case "cooldown":
				time.Sleep(75 * time.Second)
			case "early_stop":
				quota.MarkExhausted(ctx, "repeated_severe_throttle")
				r.StopReason = "repeated_severe_throttle"
			}
			batchTickers, batchLabeled = 0, 0
		}
	}
	if r.TickersProcessed > 0 {
		r.LabelCoveragePct = float64(r.TickersLabeled) / float64(r.TickersProcessed) * 100
	}
	stats := client.Snapshot()
	r.Requests = stats.Requests
	r.SilentThrottles = stats.SilentThrottles
	r.Rotations = stats.Rotations
	r.QuotaUsed = quota.Used(ctx)
	r.QuotaRemaining = quota.Remaining(ctx)
	r.DurationMS = time.Since(start).Milliseconds()
	r.ActivityRows = len(activities)

	if *mode == "shadow" && pool != nil {
		if err := writeShadow(ctx, pool, iso, flows, activities); err != nil {
			return err
		}
		r.Note += " Mode shadow: ditulis ke ingestion_shadow.* dengan source='stockbit'."
	} else if *mode == "active" && pool != nil {
		res, err := writeActive(ctx, pool, iso, activities)
		if err != nil {
			return err
		}
		r.ActiveUpserted = res.upserted
		r.ActiveCtsKeptLots = res.ctsKept
		r.Note += " Mode active: nilai rupiah/participant_type asli Stockbit ditulis ke public.broker_activity emiten prioritas; baris CTS mempertahankan lot gross dan provenance value_source='stockbit'."
	} else {
		r.Note += " Dry-run: tidak ada tulisan DB."
	}

	payload, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(payload))
	if *outPath != "" {
		if err := os.MkdirAll(filepath.Dir(*outPath), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(*outPath, append(payload, '\n'), 0644); err != nil {
			return err
		}
	}
	if *mode == "active" && r.TickersTotal > 0 && r.TickersLabeled == 0 && r.StopReason == "" {
		return fmt.Errorf("0/%d ticker labeled (errors=%d, first=%q)", r.TickersTotal, r.ErrorCount, r.FirstError)
	}
	return nil
}

func resolveTickers(ctx context.Context, pool *pgxpool.Pool, scope, cfgPath, iso string) ([]string, error) {
	if scope == "priority" {
		p, err := stockbit.LoadPriority(cfgPath)
		if err != nil {
			return nil, err
		}
		return p.Tickers(), nil
	}
	if pool == nil {
		return nil, errors.New("pool DB tidak tersedia")
	}
	rows, err := pool.Query(ctx,
		`SELECT DISTINCT ticker FROM public.prices WHERE date=$1 AND volume>0 ORDER BY ticker`, iso)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, strings.ToUpper(t))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func writeShadow(ctx context.Context, pool *pgxpool.Pool, iso string,
	flows []flowWithTicker, activities []stockbit.Activity) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	const flowSQL = `
		INSERT INTO ingestion_shadow.broker_flow
		  (date, ticker, bandar_signal, bandar_signal_score, foreign_net_broker,
		   local_net_broker, gov_net_broker, total_value, conclusion_broker,
		   fetched_at, source, source_fetched_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'stockbit',$10)
		ON CONFLICT (date, ticker) DO UPDATE SET
		  bandar_signal=EXCLUDED.bandar_signal,
		  bandar_signal_score=EXCLUDED.bandar_signal_score,
		  foreign_net_broker=EXCLUDED.foreign_net_broker,
		  local_net_broker=EXCLUDED.local_net_broker,
		  gov_net_broker=EXCLUDED.gov_net_broker,
		  total_value=EXCLUDED.total_value,
		  conclusion_broker=EXCLUDED.conclusion_broker,
		  source='stockbit', shadow_written_at=NOW()`
	for _, fw := range flows {
		f := fw.flow
		if _, err := tx.Exec(ctx, flowSQL, iso, strings.ToUpper(fw.ticker),
			f.BandarSignal, f.BandarScore, f.ForeignNet, f.LocalNet, f.GovNet,
			f.TotalValue, f.Conclusion, f.FetchedAt); err != nil {
			return err
		}
	}
	const actSQL = `
		INSERT INTO ingestion_shadow.broker_activity
		  (date, ticker, broker_code, participant_type, buy_value, sell_value,
		   net_value, buy_lot, sell_lot, frequency, buy_avg_price, sell_avg_price,
		   fetched_at, source, source_fetched_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,'stockbit',$13)
		ON CONFLICT (date, ticker, broker_code) DO UPDATE SET
		  participant_type=EXCLUDED.participant_type,
		  buy_value=EXCLUDED.buy_value, sell_value=EXCLUDED.sell_value,
		  net_value=EXCLUDED.net_value, buy_lot=EXCLUDED.buy_lot,
		  sell_lot=EXCLUDED.sell_lot, frequency=EXCLUDED.frequency,
		  buy_avg_price=EXCLUDED.buy_avg_price, sell_avg_price=EXCLUDED.sell_avg_price,
		  source='stockbit', shadow_written_at=NOW()`
	for _, a := range activities {
		if _, err := tx.Exec(ctx, actSQL, iso, strings.ToUpper(a.Ticker), a.BrokerCode,
			a.ParticipantType, a.BuyValue, a.SellValue, a.NetValue, a.BuyLot, a.SellLot,
			a.Frequency, a.BuyAvgPrice, a.SellAvgPrice, a.FetchedAt); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

type activeResult struct {
	upserted int
	ctsKept  int
}

// writeActive applies Stockbit enrichment to public.broker_activity for the
// priority tickers of one date. Existing CTS rows keep source='cts' and their
// gross lots; their estimated values are replaced by real Stockbit values and
// provenance flips honestly to value_source='stockbit'/participant_source='stockbit'.
// Rows absent from the table are inserted with source='stockbit'.
func writeActive(ctx context.Context, pool *pgxpool.Pool, iso string, activities []stockbit.Activity) (activeResult, error) {
	var res activeResult
	tx, err := pool.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer tx.Rollback(ctx)
	const sql = `
		INSERT INTO public.broker_activity
		  (date, ticker, broker_code, participant_type, buy_value, sell_value,
		   net_value, buy_lot, sell_lot, frequency, buy_avg_price, sell_avg_price,
		   fetched_at, source, source_fetched_at, value_source, participant_source)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,'stockbit',$13,'stockbit','stockbit')
		ON CONFLICT (date, ticker, broker_code) DO UPDATE SET
		  participant_type = EXCLUDED.participant_type,
		  buy_value = EXCLUDED.buy_value,
		  sell_value = EXCLUDED.sell_value,
		  net_value = EXCLUDED.net_value,
		  buy_lot = CASE WHEN public.broker_activity.source = 'cts' THEN public.broker_activity.buy_lot ELSE EXCLUDED.buy_lot END,
		  sell_lot = CASE WHEN public.broker_activity.source = 'cts' THEN public.broker_activity.sell_lot ELSE EXCLUDED.sell_lot END,
		  frequency = COALESCE(EXCLUDED.frequency, public.broker_activity.frequency),
		  buy_avg_price = EXCLUDED.buy_avg_price,
		  sell_avg_price = EXCLUDED.sell_avg_price,
		  source_fetched_at = EXCLUDED.source_fetched_at,
		  value_source = 'stockbit',
		  participant_source = 'stockbit'
		RETURNING source`
	for _, a := range activities {
		var src *string
		if err := tx.QueryRow(ctx, sql, iso, strings.ToUpper(a.Ticker), a.BrokerCode,
			a.ParticipantType, a.BuyValue, a.SellValue, a.NetValue, a.BuyLot, a.SellLot,
			a.Frequency, a.BuyAvgPrice, a.SellAvgPrice, a.FetchedAt).Scan(&src); err != nil {
			return res, err
		}
		res.upserted++
		if src != nil && *src == "cts" {
			res.ctsKept++
		}
	}
	return res, tx.Commit(ctx)
}
