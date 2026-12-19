// Command fundamentals menjalankan port backfill_fundamentals.py: rasio
// keuangan IDX (PER/PBV/DER/ROE/ROA/EPS), aksi korporasi, dan detail emiten.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aryarifki/lazytrader/backend/internal/ingestion"
	"github.com/aryarifki/lazytrader/backend/internal/ingestion/fundamentals"
	"github.com/aryarifki/lazytrader/backend/internal/ingestion/idx"
)

func splitInts(raw string) []int {
	var out []int
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if n, err := strconv.Atoi(p); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func main() {
	log.SetFlags(log.LstdFlags)
	details := flag.Bool("details", false, "ambil company details (direksi, komisaris, pemegang saham)")
	ratios := flag.Bool("ratios", false, "ambil financial ratios")
	actions := flag.Bool("actions", false, "ambil corporate actions")
	onlyMissing := flag.Bool("only-missing", false, "hanya emiten yang belum ada di company_shareholders")
	years := flag.String("year", "", "daftar tahun dipisah koma (default: tahun berjalan)")
	quarters := flag.String("quarter", "", "daftar kuartal dipisah koma (default: 4)")
	allQuarters := flag.Bool("all-quarters", false, "ambil Q1..Q4")
	skipOwnership := flag.Bool("skip-ownership", false, "diabaikan (ownership ditangani monthly LazyTrader)")
	dryRun := flag.Bool("dry-run", false, "hitung tanpa menulis DB")
	limit := flag.Int("limit", 0, "batasi jumlah ticker details (0 = semua)")
	outPath := flag.String("out", "", "write JSON report to this path")
	flag.Parse()
	_ = skipOwnership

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
	client, err := idx.NewClient(ctx)
	if err != nil {
		log.Fatalf("idx client: %v", err)
	}
	started := time.Now()
	rep, err := fundamentals.Run(ctx, db, client, fundamentals.Options{
		Details: *details, Ratios: *ratios, Actions: *actions,
		OnlyMissing: *onlyMissing, Years: splitInts(*years), Quarters: splitInts(*quarters),
		AllQuarters: *allQuarters, DryRun: *dryRun, LimitTickers: *limit,
	})
	if err != nil {
		log.Fatalf("fundamentals: %v", err)
	}
	rep.DurationMS = time.Since(started).Milliseconds()
	payload, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(payload))
	if *outPath != "" {
		_ = os.WriteFile(*outPath, append(payload, '\n'), 0o644)
	}
}
