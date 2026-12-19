// Command monthly is the LazyTrader stand-alone monthly ownership staging CLI
// (Tahap 5: KSEI K15/K16/K26-K31, IDX BAE, IDX I02 profiles, Exodus snapshots).
package main

import (
	"context"
	"flag"
	"log"
	"strings"
	"time"

	"github.com/aryarifki/lazytrader/backend/internal/ingestion"
	"github.com/aryarifki/lazytrader/backend/internal/ingestion/monthly"
)

func main() {
	log.SetFlags(log.LstdFlags)
	mode := flag.String("mode", "all", "ksei|bae|snapshots|all|metrics|report")
	families := flag.String("families", "", "comma list family (override mode default)")
	periodsFlag := flag.String("periods", "latest", "latest|all|lastN|comma list YYYY-MM / YYYY-MM-DD")
	startFlag := flag.String("start", "", "awal periode YYYY-MM-DD (default 2026-02-01)")
	endFlag := flag.String("end", "", "akhir periode YYYY-MM-DD")
	universe := flag.String("universe", "ct", "ct|all|prices|failed")
	valueYear := flag.Int("value-year", 12, "chart lookback 6/12/24/36")
	rateLimit := flag.Float64("rate-limit", 60, "request per menit (maks 90; mode BAE dibatasi <=20 dan default diturunkan ADENDUM 3)")
	budgetFlag := flag.Int("budget", 180, "cap emiten BAE idx_shareholder diproses per hari (ADENDUM 3, 0 = default 180)")
	maxAge := flag.Float64("max-age-hours", -1, "-1 = skip state ok; 0 = selalu; N = refetch > N jam")
	force := flag.Bool("force", false, "abaikan backfill_state")
	dryRun := flag.Bool("dry-run", false, "parse/lapor tanpa menulis")
	limit := flag.Int("limit", 0, "batasi jumlah ticker (uji coba)")
	heal := flag.Bool("heal", false, "auto-heal ticker failed dalam universe")
	auto := flag.Bool("auto", false, "gate jadwal + susulan otomatis (untuk cron)")
	tickersFlag := flag.String("tickers", "", "comma list ticker override")
	flag.Parse()

	cfg := ingestion.LoadConfig()
	ctx := context.Background()
	db, err := ingestion.OpenPool(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("db: %v", err)
	}
	defer db.Close()

	opts := monthly.Options{
		Mode:               strings.ToLower(strings.TrimSpace(*mode)),
		Universe:           *universe,
		ValueYear:          *valueYear,
		Force:              *force,
		MaxAgeHours:        *maxAge,
		RateLimit:          *rateLimit,
		BudgetShareholders: *budgetFlag,
		Limit:              *limit,
		DryRun:             *dryRun,
		Heal:               *heal,
		Auto:               *auto,
	}
	if *tickersFlag != "" {
		opts.Tickers = strings.Split(*tickersFlag, ",")
	}
	opts.SetFamiliesRaw(*families)

	needPeriods := opts.Mode == "ksei" || opts.Mode == "bae" || opts.Mode == "snapshots" || opts.Mode == "all"
	if needPeriods {
		resolved, err := monthly.ResolvePeriods(ctx, db, *periodsFlag, *startFlag, *endFlag)
		if err != nil {
			log.Fatalf("resolve periods: %v", err)
		}
		opts.Periods = resolved
		log.Printf("[MONTHLY] mode=%s families=%q periods=%v auto=%v force=%v max_age=%.1f",
			opts.Mode, *families, resolved, opts.Auto, opts.Force, opts.MaxAgeHours)
	}
	started := time.Now()
	if err := monthly.RunMode(ctx, db, opts); err != nil {
		log.Fatalf("[MONTHLY] gagal: %v", err)
	}
	log.Printf("[MONTHLY] selesai mode=%s elapsed=%s", opts.Mode, time.Since(started).Round(time.Second))
}
