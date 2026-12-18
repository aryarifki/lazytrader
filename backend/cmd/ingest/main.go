// Command ingest is the LazyTrader stand-alone ingestion CLI (Tahap 1: IDX + CTS).
package main

import (
	"context"
	"flag"
	"log"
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
	if cfg.Mode == ingestion.ModeShadow {
		log.Fatalf("mode shadow belum tersedia (Tahap 2)")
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
	switch strings.ToLower(*source) {
	case "idx":
		runIDX(ctx, db, cfg, selectedDate, *days)
	case "cts":
		runCTS(ctx, db, cfg, selectedDate, *days)
	case "all":
		runIDX(ctx, db, cfg, selectedDate, *days)
		runCTS(ctx, db, cfg, selectedDate, *days)
	default:
		log.Fatalf("unknown -source %q", *source)
	}
	log.Printf("[DONE] mode=%s total_duration=%s", cfg.Mode, time.Since(started).Round(time.Millisecond))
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

func runIDX(ctx context.Context, db *pgxpool.Pool, cfg ingestion.Config, selected time.Time, days int) {
	client, err := idx.NewClient(ctx)
	if err != nil {
		log.Printf("[IDX] ERROR warm-up: %v", err)
		return
	}
	for _, date := range targetDates(selected, days) {
		fetchStart := time.Now()
		daily, err := client.FetchDate(ctx, date)
		if err != nil {
			log.Printf("[IDX] %s fetch error: %v", date.Format("2006-01-02"), err)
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
			continue
		}
		fetchedAt := time.Now().UTC()
		rows, err := ingestion.WritePrices(ctx, db, date, daily.Prices, fetchedAt)
		if err != nil {
			run.Finish(ctx, db, 0, "failed", map[string]any{"error": err.Error()})
			log.Printf("[IDX] prices write error: %v", err)
			continue
		}
		if n, err := ingestion.WriteIdxBrokerSummary(ctx, db, date, daily.Brokers, fetchedAt); err != nil {
			log.Printf("[IDX] broker summary write error: %v", err)
		} else {
			rows += n
		}
		if n, err := ingestion.WriteIdxIndexSummary(ctx, db, date, daily.Indexes, fetchedAt); err != nil {
			log.Printf("[IDX] index summary write error: %v", err)
		} else {
			rows += n
		}
		run.Finish(ctx, db, rows, "ok", map[string]any{
			"prices": len(daily.Prices), "brokers": len(daily.Brokers), "indexes": len(daily.Indexes),
		})
		log.Printf("[IDX] %s wrote %d rows", date.Format("2006-01-02"), rows)
	}
}

func runCTS(ctx context.Context, db *pgxpool.Pool, cfg ingestion.Config, selected time.Time, days int) {
	client := cts.NewClient(cfg.CTSBaseURL)
	manifest, err := client.FetchManifest(ctx)
	if err != nil {
		log.Printf("[CTS] manifest error: %v", err)
		return
	}
	files := manifest.DailyFiles()
	if len(files) == 0 {
		log.Printf("[CTS] manifest has no daily files")
		return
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
		log.Printf("[CTS] no matching daily file for requested date/days")
		return
	}

	for _, f := range candidates {
		fetchStart := time.Now()
		data, err := client.FetchCSV(ctx, f.Name)
		if err != nil {
			log.Printf("[CTS] %s download error: %v", f.Name, err)
			continue
		}
		day, err := cts.ParseFile(f.Name, data)
		if err != nil {
			log.Printf("[CTS] %s parse error: %v", f.Name, err)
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
			continue
		}
		written, err := cts.WriteDay(ctx, db, day, time.Now().UTC())
		if err != nil {
			run.Finish(ctx, db, 0, "failed", map[string]any{"error": err.Error()})
			log.Printf("[CTS] write error: %v", err)
			continue
		}
		run.Finish(ctx, db, written, "ok", map[string]any{"file": f.Name, "tickers": len(day.Tickers())})
		log.Printf("[CTS] %s wrote %d rows", day.Date.Format("2006-01-02"), written)
	}
}
