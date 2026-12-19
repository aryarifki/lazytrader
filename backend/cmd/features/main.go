// Command features ports SMtracker tools/build_ml_features.py: membangun
// feature store point-in-time public.ml_features (F1..F7).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/aryarifki/lazytrader/backend/internal/ingestion"
	"github.com/aryarifki/lazytrader/backend/internal/ingestion/features"
)

func main() {
	log.SetFlags(log.LstdFlags)
	mode := flag.String("mode", "signals", "signals|universe|all")
	version := flag.String("version", "v2.0", "feature_version")
	top := flag.Int("top-tickers", 200, "jumlah ticker likuid untuk universe")
	days := flag.Int("days", 250, "jumlah hari bursa untuk universe")
	dryRun := flag.Bool("dry-run", false, "hitung tanpa menulis DB")
	outPath := flag.String("out", "", "write JSON report to this path")
	flag.Parse()

	cfg := ingestion.LoadConfig()
	if cfg.DatabaseURL == "" {
		log.Fatal("DATABASE_URL wajib di-set")
	}
	ctx := context.Background()
	db, err := ingestion.OpenPool(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	defer db.Close()
	started := time.Now()
	rep, err := features.Build(ctx, db, features.Options{
		Version: *version, Mode: *mode, TopTickers: *top, Days: *days, DryRun: *dryRun,
	})
	if err != nil {
		log.Fatalf("features: %v", err)
	}
	rep.DurationMS = time.Since(started).Milliseconds()
	payload, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(payload))
	if *outPath != "" {
		_ = os.WriteFile(*outPath, append(payload, '\n'), 0o644)
	}
}
