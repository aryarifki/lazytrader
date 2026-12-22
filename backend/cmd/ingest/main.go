// Command ingest is the LazyTrader stand-alone ingestion CLI (Tahap 1: IDX + CTS).
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/aryarifki/lazytrader/backend/internal/ingestion"
	"github.com/aryarifki/lazytrader/backend/internal/ingestion/cts"
	"github.com/aryarifki/lazytrader/backend/internal/ingestion/idx"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	log.SetFlags(log.LstdFlags)
	source := flag.String("source", "all", "idx|cts|all")
	dateFlag := flag.String("date", "", "trade date YYYY-MM-DD (default: today)")
	days := flag.Int("days", 1, "number of days/files to ingest (newest first)")
	dryRun := flag.Bool("dry-run", false, "parse and report without writing")
	modeFlag := flag.String("mode", "", "active|shadow|dry-run (overrides INGESTION_MODE)")
	flag.Parse()

	cfg := ingestion.LoadConfig()
	if *modeFlag != "" {
		cfg.Mode = ingestion.Mode(strings.ToLower(*modeFlag))
	}
	if *dryRun {
		cfg.Mode = ingestion.ModeDryRun
	}

	var selectedDate time.Time
	if *dateFlag != "" {
		t, err := time.Parse("2006-01-02", *dateFlag)
		if err != nil {
			log.Fatalf("invalid -date: %v", err)
		}
		selectedDate = t
	}

	ctx := context.Background()
	db, err := ingestion.OpenPool(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	defer db.Close()

	started := time.Now()
	var runErr error
	switch strings.ToLower(*source) {
	case "idx":
		runErr = runIDX(ctx, db, cfg, selectedDate, *days)
	case "cts":
		runErr = runCTS(ctx, db, cfg, selectedDate, *days)
	case "all":
		if err := runIDX(ctx, db, cfg, selectedDate, *days); err != nil {
			runErr = err
		} else {
			runErr = runCTS(ctx, db, cfg, selectedDate, *days)
		}
	default:
		log.Fatalf("unknown -source %q", *source)
	}
	log.Printf("[DONE] mode=%s total_duration=%s", cfg.Mode, time.Since(started).Round(time.Millisecond))
	if runErr != nil {
		log.Printf("[ERROR] %v", runErr)
		os.Exit(1)
	}
}

func targetDates(selected time.Time, days int) []time.Time {
	if !selected.IsZero() {
		return []time.Time{selected}
	}
	if days < 1 {
		days = 1
	}
	out := make([]time.Time, 0, days)
	d := time.Now().UTC()
	for len(out) < days {
		if d.Weekday() != time.Saturday && d.Weekday() != time.Sunday {
			out = append(out, d)
		}
		d = d.AddDate(0, 0, -1)
	}
	return out
}

func runIDX(ctx context.Context, db *pgxpool.Pool, cfg ingestion.Config, selected time.Time, days int) error {
	client, err := idx.NewClient(ctx)
	if err != nil {
		log.Printf("[IDX] ERROR warm-up: %v", err)
		return err
	}
	var firstErr error
	for _, date := range targetDates(selected, days) {
		fetchStart := time.Now()
		daily, err := client.FetchDate(ctx, date)
		if err != nil {
			log.Printf("[IDX] %s fetch error: %v", date.Format("2006-01-02"), err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if len(daily.Prices) == 0 {
			log.Printf("[IDX] %s no trading data (holiday/weekend?)", date.Format("2006-01-02"))
			continue
		}
		log.Printf("[IDX] %s parsed prices=%d brokers=%d indexes=%d fetch=%s",
			date.Format("2006-01-02"), len(daily.Prices), len(daily.Brokers), len(daily.Indexes),
			time.Since(fetchStart).Round(time.Millisecond))
		if cfg.Mode == ingestion.ModeDryRun {
			continue
		}

		run, err := ingestion.StartRun(ctx, db, "idx", "prices", &date, cfg.Mode)
		if err != nil {
			log.Printf("[IDX] ledger error: %v", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		fetchedAt := time.Now().UTC()
		pricesTarget := ingestion.Target(cfg.Mode, "prices")
		brokerTarget := ingestion.Target(cfg.Mode, "idx_broker_summary")
		indexTarget := ingestion.Target(cfg.Mode, "idx_index_summary")
		rows, err := ingestion.WritePrices(ctx, db, pricesTarget, date, daily.Prices, fetchedAt)
		if err != nil {
			run.Finish(ctx, db, 0, "failed", map[string]any{"error": err.Error()})
			log.Printf("[IDX] prices write error: %v", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if n, err := ingestion.WriteIdxBrokerSummary(ctx, db, brokerTarget, date, daily.Brokers, fetchedAt); err != nil {
			log.Printf("[IDX] broker summary write error: %v", err)
		} else {
			rows += n
		}
		if n, err := ingestion.WriteIdxIndexSummary(ctx, db, indexTarget, date, daily.Indexes, fetchedAt); err != nil {
			log.Printf("[IDX] index summary write error: %v", err)
		} else {
			rows += n
		}
		run.Finish(ctx, db, rows, "ok", map[string]any{
			"prices": len(daily.Prices), "brokers": len(daily.Brokers), "indexes": len(daily.Indexes),
		})
		log.Printf("[IDX] %s wrote %d rows", date.Format("2006-01-02"), rows)
	}
	return firstErr
}

func runCTS(ctx context.Context, db *pgxpool.Pool, cfg ingestion.Config, selected time.Time, days int) error {
	client := cts.NewClient(cfg.CTSBaseURL)
	manifest, err := client.FetchManifest(ctx)
	if err != nil {
		log.Printf("[CTS] manifest error: %v", err)
		recordCTSFailure(ctx, db, cfg, selected, "manifest", err)
		return fmt.Errorf("CTS manifest: %w", err)
	}
	files := manifest.DailyFiles()
	if len(files) == 0 {
		err := fmt.Errorf("manifest has no daily files")
		log.Printf("[CTS] %v", err)
		recordCTSFailure(ctx, db, cfg, selected, "manifest", err)
		return err
	}
	// Newest first, optionally filtered to a trade date.
	candidates := make([]cts.File, 0, len(files))
	for i := len(files) - 1; i >= 0; i-- {
		f := files[i]
		if !selected.IsZero() {
			dt, err := cts.ParseDate(f.Date)
			if err != nil || !dt.Equal(selected) {
				continue
			}
		}
		candidates = append(candidates, f)
		if len(candidates) >= days {
			break
		}
	}
	if len(candidates) == 0 {
		err := fmt.Errorf("no matching daily file for requested date/days")
		log.Printf("[CTS] %v", err)
		recordCTSFailure(ctx, db, cfg, selected, "manifest", err)
		return err
	}

	var firstErr error
	for _, f := range candidates {
		fetchStart := time.Now()
		data, err := client.FetchCSV(ctx, f.Name)
		if err != nil {
			log.Printf("[CTS] %s download error: %v", f.Name, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		day, err := cts.ParseFile(f.Name, data)
		if err != nil {
			log.Printf("[CTS] %s parse error: %v", f.Name, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		rows := day.BuildRows()
		log.Printf("[CTS] %s date=%s tickers=%d rows=%d fetch_parse=%s",
			f.Name, day.Date.Format("2006-01-02"), len(day.Tickers()), len(rows),
			time.Since(fetchStart).Round(time.Millisecond))
		if cfg.Mode == ingestion.ModeDryRun {
			continue
		}
		tradeDate := day.Date
		run, err := ingestion.StartRun(ctx, db, "cts", "broker_activity", &tradeDate, cfg.Mode)
		if err != nil {
			log.Printf("[CTS] ledger error: %v", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		written, err := cts.WriteDay(ctx, db, ingestion.Target(cfg.Mode, "broker_activity"), day, time.Now().UTC())
		if err != nil {
			run.Finish(ctx, db, 0, "failed", map[string]any{"error": err.Error()})
			log.Printf("[CTS] write error: %v", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if cfg.Mode == ingestion.ModeActive {
			if rep, derr := cts.BackfillDerived(ctx, db, day.Date.Format("2006-01-02"), day.Date.Format("2006-01-02"), false); derr != nil {
				log.Printf("[CTS] derive fields error: %v", derr)
			} else {
				log.Printf("[CTS] derived fields participant=%d values=%d fallback_price=%d unmapped=%d",
					rep.ParticipantRows, rep.ValuesRows, rep.FallbackPriceRows, rep.UnmappedRows)
			}
		}
		// Catat durasi + coverage emiten aktif yang bertransaksi hari itu.
		coverage := float64(0)
		var traded, coveredTmp int
		_ = db.QueryRow(ctx, `
			SELECT count(*) FILTER (WHERE p.volume>0 AND p.value>0),
			       count(*) FILTER (WHERE p.volume>0 AND p.value>0 AND c.ticker IS NOT NULL)
			FROM public.prices p
			LEFT JOIN (SELECT DISTINCT unnest($2::varchar[]) AS ticker) c ON c.ticker=p.ticker
			WHERE p.date=$1`, tradeDate, day.Tickers()).Scan(&traded, &coveredTmp)
		if traded > 0 {
			coverage = float64(coveredTmp) / float64(traded) * 100
		}
		run.Finish(ctx, db, written, "ok", map[string]any{
			"file": f.Name, "tickers": len(day.Tickers()),
			"duration_ms":    time.Since(fetchStart).Milliseconds(),
			"traded_tickers": traded, "coverage_pct": coverage,
		})
		log.Printf("[CTS] %s wrote %d rows coverage=%.2f%%", day.Date.Format("2006-01-02"), written, coverage)
	}
	return firstErr
}

// recordCTSFailure leaves an explicit failed ledger row so a silent CTS outage
// is visible in public.ingestion_runs even before any CSV is parsed.
func recordCTSFailure(ctx context.Context, db *pgxpool.Pool, cfg ingestion.Config, selected time.Time, stage string, cause error) {
	if cfg.Mode == ingestion.ModeDryRun {
		return
	}
	td := selected
	if td.IsZero() {
		n := time.Now()
		td = time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, n.Location())
	}
	run, err := ingestion.StartRun(ctx, db, "cts", "broker_activity", &td, cfg.Mode)
	if err != nil {
		return
	}
	run.Finish(ctx, db, 0, "failed", map[string]any{"stage": stage, "error": cause.Error()})
}
