// Command watchdog memeriksa pipeline LazyTrader malam sebelumnya:
// baris public.ingestion_runs (source='pipeline') harus 'ok', laporan coverage
// >= 99%, dan durasi < 30 menit. Kirim satu alert Telegram per tanggal target
// (state file mencegah spam), sama seperti tools/pipeline_watchdog.py SMtracker.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/aryarifki/lazytrader/backend/internal/ingestion"
	"github.com/aryarifki/lazytrader/backend/internal/ingestion/notify"
)

type coverageReport struct {
	Date     string `json:"date"`
	Coverage struct {
		CoveragePct  float64 `json:"coverage_pct"`
		MissingCount int     `json:"missing_count"`
	} `json:"coverage"`
}

type state struct {
	LastAlertDate string `json:"last_alert_date,omitempty"`
	LastAlertAt   string `json:"last_alert_at,omitempty"`
}

// lastExpectedTradingDay mirrors SMtracker's weekday logic but skips weekends.
func lastExpectedTradingDay(today time.Time) time.Time {
	d := today.AddDate(0, 0, -1)
	for d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
		d = d.AddDate(0, 0, -1)
	}
	return d
}

func main() {
	log.SetFlags(log.LstdFlags)
	dateFlag := flag.String("date", "", "tanggal target YYYY-MM-DD (default: hari bursa terakhir yang diharapkan)")
	noSend := flag.Bool("no-send", false, "jangan kirim Telegram")
	dryRun := flag.Bool("dry-run", false, "hitung saja, tidak kirim / tidak tulis state")
	force := flag.Bool("force", false, "abaikan state alert harian")
	stateFile := flag.String("state", "/root/lazytrader/debug/watchdog_state.json", "path state file")
	reportDir := flag.String("report-dir", "/root/lazytrader/reports/coverage", "direktori laporan coverage")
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

	target := lastExpectedTradingDay(time.Now())
	if *dateFlag != "" {
		parsed, err := time.Parse("2006-01-02", *dateFlag)
		if err != nil {
			log.Fatalf("-date harus YYYY-MM-DD: %v", err)
		}
		target = parsed
	}
	iso := target.Format("2006-01-02")

	var status string
	var detail []byte
	err = db.QueryRow(ctx, `
		SELECT status, detail FROM public.ingestion_runs
		WHERE source = 'pipeline' AND trade_date = $1::date
		ORDER BY started_at DESC LIMIT 1`, iso).Scan(&status, &detail)
	missing := ""
	switch {
	case err != nil:
		missing = fmt.Sprintf("tidak ada baris ingestion_runs pipeline untuk %s", iso)
	case status != "ok":
		missing = fmt.Sprintf("status pipeline %s = %s", iso, status)
	}

	// Coverage report written by cmd/ops audit.
	covPath := filepath.Join(*reportDir, iso+".json")
	covPct := -1.0
	if raw, rerr := os.ReadFile(covPath); rerr == nil {
		var rep coverageReport
		if json.Unmarshal(raw, &rep) == nil {
			covPct = rep.Coverage.CoveragePct
		}
	} else if missing == "" {
		missing = fmt.Sprintf("laporan coverage %s tidak ditemukan", covPath)
	}
	if covPct >= 0 && covPct < 99.0 {
		missing = fmt.Sprintf("coverage %s = %.2f%% (< 99%%)", iso, covPct)
	}
	elapsed := -1.0
	if len(detail) > 0 {
		var d struct {
			ElapsedS float64 `json:"elapsed_s"`
		}
		if json.Unmarshal(detail, &d) == nil {
			elapsed = d.ElapsedS
		}
	}
	if elapsed > 1800 {
		missing = fmt.Sprintf("durasi pipeline %s = %.0fs (> 30 menit)", iso, elapsed)
	}

	out := map[string]any{
		"date": iso, "pipeline_status": status, "coverage_pct": covPct,
		"elapsed_s": elapsed, "ok": missing == "",
	}
	if missing == "" {
		payload, _ := json.Marshal(out)
		fmt.Println(string(payload))
		return
	}
	out["problem"] = missing
	payload, _ := json.Marshal(out)
	fmt.Println(string(payload))

	st := state{}
	if raw, rerr := os.ReadFile(*stateFile); rerr == nil {
		_ = json.Unmarshal(raw, &st)
	}
	if st.LastAlertDate == iso && !*force {
		fmt.Println("alert untuk tanggal ini sudah pernah dikirim; tidak diulang")
		os.Exit(1)
	}
	if *dryRun || *noSend {
		fmt.Println("dry-run/no-send: Telegram tidak dikirim")
		os.Exit(1)
	}
	res := notify.Send(fmt.Sprintf(
		"<b>Pipeline Watchdog</b>\nTanggal: %s\nMasalah: %s\nCoverage: %.2f%% / durasi: %.0fs",
		iso, missing, covPct, elapsed), "TELEGRAM_THREAD_NEWS_REPORT")
	fmt.Println("telegram:", res)
	if res == "sent" {
		st.LastAlertDate = iso
		st.LastAlertAt = time.Now().Format(time.RFC3339)
		_ = os.MkdirAll(filepath.Dir(*stateFile), 0o755)
		if raw, merr := json.MarshalIndent(st, "", "  "); merr == nil {
			_ = os.WriteFile(*stateFile, raw, 0o644)
		}
	}
	os.Exit(1)
}
