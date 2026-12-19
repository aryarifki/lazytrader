// Command audit ports SMtracker auditor.py + backfill_outcomes.py:
// menutup sinyal OPEN (WIN/LOSS/EXPIRED), refresh signal_outcomes,
// dan mengirim digest Telegram bila kredensial tersedia.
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
	"github.com/aryarifki/lazytrader/backend/internal/ingestion/auditor"
)

func main() {
	log.SetFlags(log.LstdFlags)
	daysBack := flag.Int("days-back", 30, "jendela evaluasi outcome (hari)")
	allHistory := flag.Bool("all-history", false, "evaluasi seluruh riwayat sinyal")
	onlyActive := flag.Bool("only-active", false, "hanya sinyal OPEN")
	noSend := flag.Bool("no-send", false, "jangan kirim digest Telegram")
	dryRun := flag.Bool("dry-run", false, "hitung tanpa menulis DB / kirim")
	skipOutcomes := flag.Bool("skip-outcomes", false, "lewati refresh signal_outcomes")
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

	opt := auditor.Options{DaysBack: *daysBack, AllHistory: *allHistory, OnlyActive: *onlyActive, NoSend: *noSend, DryRun: *dryRun}
	started := time.Now()
	rep, err := auditor.AuditSignals(ctx, db, opt)
	if err != nil {
		log.Fatalf("audit signals: %v", err)
	}
	if !*skipOutcomes {
		n, err := auditor.RefreshOutcomes(ctx, db, opt)
		if err != nil {
			log.Fatalf("refresh outcomes: %v", err)
		}
		rep.Outcomes = n
	}
	rep.DurationMS = time.Since(started).Milliseconds()
	payload, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(payload))
	if *outPath != "" {
		_ = os.WriteFile(*outPath, append(payload, '\n'), 0o644)
	}
}
