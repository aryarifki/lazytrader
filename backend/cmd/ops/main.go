// Command ops menjalankan operasi pasca-ingestion LazyTrader: audit integritas,
// self-healing terbatas, invalidasi cache Redis (SCAN+UNLINK), dan backup pg_dump.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aryarifki/lazytrader/backend/internal/core/config"
	"github.com/aryarifki/lazytrader/backend/internal/ingestion"
	"github.com/aryarifki/lazytrader/backend/internal/ingestion/audit"
	"github.com/aryarifki/lazytrader/backend/internal/ingestion/backup"
	ingcache "github.com/aryarifki/lazytrader/backend/internal/ingestion/cache"
	"github.com/jackc/pgx/v5/pgxpool"
)

type report struct {
	Date       string            `json:"date"`
	DurationMS int64             `json:"duration_ms"`
	Audit      *audit.Report     `json:"audit,omitempty"`
	SelfHeal   map[string]int    `json:"self_heal,omitempty"`
	Cache      *ingcache.Result  `json:"cache,omitempty"`
	Backup     *backup.Result    `json:"backup,omitempty"`
	Errors     map[string]string `json:"errors,omitempty"`
}

func main() {
	log.SetFlags(log.LstdFlags)
	dateFlag := flag.String("date", "", "trade date YYYY-MM-DD (default: latest in public.prices)")
	steps := flag.String("steps", "audit,cache,backup", "comma list: audit,heal,cache,backup")
	window := flag.Int("window", 14, "audit window in days")
	backupDir := flag.String("backup-dir", "/root/lazytrader/backups", "backup destination directory")
	backupKeep := flag.Int("backup-keep", 3, "number of dumps to retain")
	cachePattern := flag.String("cache-pattern", "*", "Redis SCAN pattern to purge")
	cacheDry := flag.Bool("cache-dry-run", false, "count matches without deleting")
	reportDir := flag.String("report-dir", "/root/lazytrader/reports/coverage", "audit report directory")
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

	date, err := resolveDate(ctx, db, *dateFlag)
	if err != nil {
		log.Fatalf("date: %v", err)
	}
	started := time.Now()
	rep := report{Date: date.Format("2006-01-02"), Errors: map[string]string{}}

	for _, step := range splitCSV(*steps) {
		switch step {
		case "audit":
			r := audit.Run(ctx, db, date, *window)
			rep.Audit = &r
			if err := writeCoverage(*reportDir, r); err != nil {
				rep.Errors["audit.report"] = err.Error()
			}
			log.Printf("[audit] coverage=%.2f%% saved=%d active=%d missing=%d orphan=%d synced=%v",
				r.Coverage.CoveragePct, r.Coverage.SavedFlow, r.Coverage.ActiveTickers,
				r.Coverage.MissingCount, r.Integrity.OrphanFlow, r.Freshness.IsSynced)
		case "heal":
			run, err := ingestion.StartRun(ctx, db, "ops", "audit_selfheal", &date, ingestion.ModeActive)
			if err != nil {
				rep.Errors["heal"] = err.Error()
				continue
			}
			stats, err := audit.SelfHeal(ctx, db, date)
			if err != nil {
				run.Finish(ctx, db, 0, "failed", map[string]any{"error": err.Error()})
				rep.Errors["heal"] = err.Error()
				continue
			}
			total := 0
			for _, v := range stats {
				total += v
			}
			run.Finish(ctx, db, total, "ok", map[string]any{"stats": stats})
			rep.SelfHeal = stats
			log.Printf("[heal] %v", stats)
		case "cache":
			appCfg, err := config.Load()
			if err != nil {
				rep.Errors["cache"] = err.Error()
				continue
			}
			// Purge layer L2 Redis di db terminal dan db investowl (invCache db0).
			res := ingcache.Result{OK: true, DryRun: *cacheDry}
			seenDB := map[int]bool{}
			for _, dbNum := range []int{appCfg.RedisDBTerminal, appCfg.RedisDBInvestowl} {
				if seenDB[dbNum] {
					continue
				}
				seenDB[dbNum] = true
				client := ingcache.Open(appCfg.RedisHost, appCfg.RedisPort, dbNum)
				part := ingcache.Invalidate(ctx, client, appCfg.RedisKeyPrefix, *cachePattern, *cacheDry)
				if client != nil {
					_ = client.Close()
				}
				res.Scanned += part.Scanned
				res.Deleted += part.Deleted
				res.Protected += part.Protected
				if !part.OK {
					res.OK = false
					if res.Error == "" {
						res.Error = part.Error
					}
				}
			}
			// Paksa server yang sedang jalan membuang L1 (in-process) sesudah ingest,
			// supaya data baru langsung tampil tanpa menunggu TTL habis.
			l1Host := appCfg.Host
			if l1Host == "" || l1Host == "0.0.0.0" || l1Host == "::" {
				l1Host = "127.0.0.1"
			}
			if _, err := ingcache.RefreshL1(ctx, fmt.Sprintf("http://%s:%d", l1Host, appCfg.Port)); err != nil {
				res.OK = false
				if res.Error == "" {
					res.Error = "l1 refresh: " + err.Error()
				}
			}
			rep.Cache = &res
			if !res.OK {
				rep.Errors["cache"] = res.Error
			}
			log.Printf("[cache] scanned=%d deleted=%d protected=%d dry_run=%v ok=%v",
				res.Scanned, res.Deleted, res.Protected, res.DryRun, res.OK)
		case "backup":
			res, err := backup.Run(ctx, cfg.DatabaseURL, backup.Options{Dir: *backupDir, Keep: *backupKeep})
			if err != nil {
				rep.Errors["backup"] = err.Error()
				log.Printf("[backup] ERROR: %v", err)
				continue
			}
			rep.Backup = &res
			log.Printf("[backup] %s bytes=%d pruned=%d", res.Path, res.Bytes, len(res.Pruned))
		default:
			rep.Errors["step."+step] = "unknown step"
		}
	}

	rep.DurationMS = time.Since(started).Milliseconds()
	payload, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(payload))
	if *outPath != "" {
		if err := os.WriteFile(*outPath, append(payload, '\n'), 0o644); err != nil {
			log.Printf("write report: %v", err)
		}
	}
	if len(rep.Errors) > 0 {
		os.Exit(1)
	}
}

func writeCoverage(dir string, r audit.Report) error {
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, r.Date+".json")
	return os.WriteFile(path, append(payload, '\n'), 0o644)
}

func resolveDate(ctx context.Context, db *pgxpool.Pool, raw string) (time.Time, error) {
	if raw != "" {
		return time.Parse("2006-01-02", raw)
	}
	var d *time.Time
	if err := db.QueryRow(ctx, `SELECT MAX(date) FROM public.prices`).Scan(&d); err != nil {
		return time.Time{}, err
	}
	if d == nil {
		return time.Time{}, fmt.Errorf("no trade date in public.prices")
	}
	return *d, nil
}

func splitCSV(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}
