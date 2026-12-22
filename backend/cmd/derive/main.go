// Command derive menjalankan derivasi turunan LazyTrader (Tahap 4) satu perintah:
// broker_flow, MMD candles, materialize features, foreign flow, konglo, IPO Hunter,
// lalu audit coverage harian.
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
	"github.com/aryarifki/lazytrader/backend/internal/ingestion/cts"
	"github.com/aryarifki/lazytrader/backend/internal/ingestion/derive"
	"github.com/jackc/pgx/v5/pgxpool"
)

type report struct {
	Date        string                `json:"date"`
	DurationMS  int64                 `json:"duration_ms"`
	BrokerFlow  *flowReport           `json:"broker_flow,omitempty"`
	MMD         map[string]int        `json:"mmd,omitempty"`
	ForeignFlow map[string]int        `json:"foreign_flow,omitempty"`
	Konglo      map[string]int        `json:"konglo,omitempty"`
	IPO         map[string]int        `json:"ipo,omitempty"`
	CTSFields   *cts.DeriveReport     `json:"cts_fields,omitempty"`
	Errors      map[string]string     `json:"errors,omitempty"`
}

type flowReport struct {
	Written         int     `json:"written"`
	ActiveTickers   int     `json:"active_tickers"`
	CoveredTickers  int     `json:"covered_tickers"`
	CoveragePct     float64 `json:"coverage_pct"`
	WithStockbit    int     `json:"with_stockbit_protected"`
}

func main() {
	log.SetFlags(log.LstdFlags)
	dateFlag := flag.String("date", "", "trade date YYYY-MM-DD (default: latest date in public.prices)")
	steps := flag.String("steps", "broker_flow,cts_fields,mmd,materialize,foreign_flow,konglo,ipo",
		"comma-separated steps to run")
	lookback := flag.Int("lookback", 75, "MMD lookback days")
	ffLookback := flag.Int("ff-lookback", 200, "foreign flow lookback days")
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
		if err := runStep(ctx, db, date, step, *lookback, *ffLookback, &rep); err != nil {
			log.Printf("[%s] ERROR: %v", step, err)
			rep.Errors[step] = err.Error()
		}
	}
	rep.DurationMS = time.Since(started).Milliseconds()
	payload, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(payload))
	if *outPath != "" {
		if err := os.WriteFile(*outPath, append(payload, '\n'), 0644); err != nil {
			log.Printf("write report: %v", err)
		}
	}
	if len(rep.Errors) > 0 {
		os.Exit(1)
	}
}

func runStep(ctx context.Context, db *pgxpool.Pool, date time.Time, step string,
	lookback, ffLookback int, rep *report) error {
	switch step {
	case "broker_flow":
		run, err := ingestion.StartRun(ctx, db, "derive", "broker_flow", &date, ingestion.ModeActive)
		if err != nil {
			return err
		}
		written, active, err := derive.DeriveBrokerFlow(ctx, db, date)
		if err != nil {
			run.Finish(ctx, db, 0, "failed", map[string]any{"error": err.Error()})
			return err
		}
		covered, stockbitCount, err := flowCoverage(ctx, db, date)
		if err != nil {
			return err
		}
		pct := 0.0
		if active > 0 {
			pct = float64(covered) / float64(active) * 100
		}
		rep.BrokerFlow = &flowReport{
			Written: written, ActiveTickers: active, CoveredTickers: covered,
			CoveragePct: pct, WithStockbit: stockbitCount,
		}
		if active > 0 && pct < 99.0 {
			err := fmt.Errorf("broker_flow coverage %.2f%% < 99%% (covered=%d active=%d)", pct, covered, active)
			run.Finish(ctx, db, written, "failed", map[string]any{
				"active_tickers": active, "covered": covered, "coverage_pct": pct, "error": err.Error(),
			})
			return err
		}
		run.Finish(ctx, db, written, "ok", map[string]any{
			"active_tickers": active, "covered": covered, "coverage_pct": pct,
		})
		return nil
	case "cts_fields":
		rep2, err := cts.BackfillDerived(ctx, db, "", date.Format("2006-01-02"), false)
		if err != nil {
			return err
		}
		rep.CTSFields = &rep2
		log.Printf("[cts_fields] participant=%d values=%d fallback_price=%d stockbit_protected=%d unmapped_rows=%d pending_value=%d pending_part=%d",
			rep2.ParticipantRows, rep2.ValuesRows, rep2.FallbackPriceRows, rep2.StockbitProtected,
			rep2.UnmappedRows, rep2.PendingValueRows, rep2.PendingPartRows)
		return nil
	case "mmd":
		rows, err := derive.BuildCandles(ctx, db, date, lookback)
		if err != nil {
			return err
		}
		n, err := derive.WriteCandles(ctx, db, rows, derive.SourceCTS, time.Now().UTC())
		if err != nil {
			return err
		}
		if err := derive.RebuildTickersMeta(ctx, db, derive.SourceCTS, time.Now().UTC()); err != nil {
			return err
		}
		rep.MMD = map[string]int{"candles": n}
		return nil
	case "materialize":
		n, err := derive.MaterializeFeatures(ctx, db, date)
		if err != nil {
			return err
		}
		rep.MMD = map[string]int{"features": n}
		return nil
	case "foreign_flow":
		daily, screener, err := derive.DeriveForeignFlow(ctx, db, date, ffLookback)
		if err != nil {
			return err
		}
		rep.ForeignFlow = map[string]int{"daily": daily, "screener": screener}
		return nil
	case "konglo":
		groups, err := derive.BuildKongloGroups(ctx, db)
		if err != nil {
			return err
		}
		gn, err := derive.WriteKongloGroups(ctx, db, groups, date, time.Now().UTC())
		if err != nil {
			return err
		}
		stock, err := derive.DeriveKongloStock(ctx, db, date)
		if err != nil {
			return err
		}
		sn, err := derive.WriteKongloStock(ctx, db, stock, date, time.Now().UTC())
		if err != nil {
			return err
		}
		rep.Konglo = map[string]int{"groups": gn, "stock": sn}
		return nil
	case "ipo":
		stats, err := derive.SyncIPO(ctx, db, cfgCTSBase(), false, true)
		if err != nil {
			return err
		}
		rep.IPO = stats
		return nil
	default:
		return fmt.Errorf("unknown step %q", step)
	}
}

func cfgCTSBase() string {
	base := ingestion.LoadConfig().CTSBaseURL
	if base == "" {
		return "https://www.creative-trader.id/IPO_Hunter/data/"
	}
	return base
}

func flowCoverage(ctx context.Context, db *pgxpool.Pool, date time.Time) (covered, stockbit int, err error) {
	rows, err := db.Query(ctx, `
		SELECT COUNT(*) FILTER (WHERE bf.ticker IS NOT NULL),
		       COUNT(*) FILTER (WHERE bf.source='stockbit')
		FROM public.prices p
		LEFT JOIN public.broker_flow bf ON bf.ticker = p.ticker AND bf.date = p.date
		WHERE p.date = $1 AND p.volume > 0 AND p.ticker ~ '^[A-Z]{4}$'`, date)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	if rows.Next() {
		if err := rows.Scan(&covered, &stockbit); err != nil {
			return 0, 0, err
		}
	}
	return covered, stockbit, rows.Err()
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
	out := []string{}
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
