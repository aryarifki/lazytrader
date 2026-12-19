package monthly

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func splitFamilies(s string) []string {
	if s == "" || s == "all" || s == "*" {
		return nil
	}
	var out []string
	cur := ""
	for _, r := range s {
		if r == ',' {
			if cur != "" {
				out = append(out, cur)
			}
			cur = ""
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

// RunMode executes one of ksei|bae|snapshots|all|metrics|report with optional
// automatic catch-up gating (Auto=true).
func RunMode(ctx context.Context, db *pgxpool.Pool, opts Options) error {
	mode := opts.Mode
	if opts.Auto {
		switch mode {
		case "ksei":
			if !kseiDue(ctx, db) {
				log.Printf("[AUTO] ksei tidak jatuh tempo, skip")
				return nil
			}
		case "bae":
			if !baeDue(ctx, db) {
				log.Printf("[AUTO] bae tidak jatuh tempo, skip")
				return nil
			}
		case "snapshots":
			if len(opts.Tickers) == 0 {
				cnt, _ := SnapshotHeldCount(ctx, db)
				if cnt >= 900 {
					log.Printf("[AUTO] snapshots lengkap (%d emiten >= 900), skip", cnt)
					return nil
				}
				log.Printf("[AUTO] snapshots belum lengkap (%d emiten), run", cnt)
			}
		}
	}
	switch mode {
	case "ksei":
		o := opts
		o.Families = splitFamilies(opts.familiesRaw)
		if err := RunKSEI(ctx, db, o); err != nil {
			return err
		}
		if !opts.DryRun {
			if err := RebuildMonthlyMetrics(ctx, db); err != nil {
				log.Printf("[KSEI_METRICS] gagal: %v", err)
			}
		}
		return nil
	case "bae":
		o := opts
		o.Families = splitFamilies(opts.familiesRaw)
		if o.RateLimit == 0 {
			o.RateLimit = 20
		}
		return RunBAE(ctx, db, o)
	case "snapshots":
		if len(opts.Tickers) == 0 {
			cnt, _ := SnapshotHeldCount(ctx, db)
			if cnt >= 900 {
				log.Printf("Snapshot holders bulan lalu sudah lengkap (%d emiten >= 900). Skip refetch.", cnt)
				return nil
			}
			log.Printf("Menarik snapshot pemegang saham bulanan (Exodus, saat ini %d emiten)...", cnt)
		}
		snapFams := splitFamilies(opts.familiesRaw)
		if len(snapFams) == 0 {
			snapFams = []string{"company_meta", "holders", "composition", "chart", "ubo"}
		}
		o := SnapshotOptions{
			Families:    snapFams,
			Universe:    "all",
			Periods:     opts.Periods,
			ValueYear:   opts.ValueYear,
			Force:       opts.Force,
			MaxAgeHours: opts.MaxAgeHours,
			RateLimit:   opts.RateLimit,
			Limit:       opts.Limit,
			DryRun:      opts.DryRun,
			Heal:        opts.Heal,
			Tickers:     opts.Tickers,
		}
		if o.MaxAgeHours == 0 {
			o.MaxAgeHours = 48
		}
		if o.RateLimit == 0 {
			o.RateLimit = 180
		}
		return RunExodus(ctx, db, o)
	case "all":
		for _, sub := range []string{"ksei", "bae", "snapshots"} {
			so := opts
			so.Mode = sub
			if err := RunMode(ctx, db, so); err != nil {
				log.Printf("[ALL] mode %s gagal: %v", sub, err)
			}
		}
		if !opts.DryRun {
			if err := RebuildMonthlyMetrics(ctx, db); err != nil {
				log.Printf("[KSEI_METRICS] gagal: %v", err)
			}
		}
		return nil
	case "metrics":
		return RebuildMonthlyMetrics(ctx, db)
	case "report":
		return printCoverageReport(ctx, db)
	default:
		return fmt.Errorf("mode tidak dikenal: %s", mode)
	}
}

func kseiDue(ctx context.Context, db *pgxpool.Pool) bool {
	day := time.Now().In(jakarta).Day()
	if day >= 2 && day <= 10 {
		return true
	}
	var latest *time.Time
	if err := db.QueryRow(ctx, `SELECT max(date) FROM public.prices WHERE date < date_trunc('month', CURRENT_DATE)::date`).Scan(&latest); err != nil || latest == nil {
		return true
	}
	key := latest.Format("2006-01-02")
	if !backfillDone(ctx, db, "ksei_balancepos", "MARKET", key, -1) {
		return true
	}
	if !backfillDone(ctx, db, "ksei_statis", "MARKET", key, -1) {
		return true
	}
	return false
}

func baeDue(ctx context.Context, db *pgxpool.Pool) bool {
	day := time.Now().In(jakarta).Day()
	if day >= 2 && day <= 12 {
		return true
	}
	key := time.Now().In(jakarta).Format("2006-01-02")
	if !backfillDone(ctx, db, "idx_profile", "MARKET", key, -1) {
		return true
	}
	var latest *time.Time
	if err := db.QueryRow(ctx, `SELECT max(date) FROM public.prices WHERE date < date_trunc('month', CURRENT_DATE)::date`).Scan(&latest); err != nil || latest == nil {
		return true
	}
	var cnt int
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM ownership_staging.idx_shareholder_reports WHERE period_date=$1::date`, latest.Format("2006-01-02")).Scan(&cnt); err != nil {
		return true
	}
	return cnt == 0
}
