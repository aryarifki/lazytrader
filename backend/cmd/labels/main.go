// Command labels menjalankan pelabelan triple-barrier ML (port
// tools/build_ml_labels.py) dan meng-upsert public.ml_labels.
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
	"github.com/aryarifki/lazytrader/backend/internal/ingestion/labels"
)

func main() {
	log.SetFlags(log.LstdFlags)
	barrierK := flag.Float64("barrier-k", 1.5, "barrier multiplier k")
	horizon := flag.Int("horizon", 10, "max horizon days")
	version := flag.String("version", "v2.0", "label_version")
	dryRun := flag.Bool("dry-run", false, "compute only, do not write")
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
	rep, err := labels.Build(ctx, db, labels.Options{
		BarrierK: *barrierK, MaxHorizon: *horizon, Version: *version, DryRun: *dryRun,
	})
	if err != nil {
		log.Fatalf("labels: %v", err)
	}
	rep.DurationMS = time.Since(started).Milliseconds()
	payload, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(payload))
	if *outPath != "" {
		_ = os.WriteFile(*outPath, append(payload, '\n'), 0o644)
	}
	if rep.NullATR > 0 || rep.NullUniq > 0 {
		log.Printf("WARN: null atr=%d null uniqueness=%d", rep.NullATR, rep.NullUniq)
	}
}
