package monthly

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/aryarifki/lazytrader/backend/internal/ingestion/idx"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ADENDUM 3 — pacing BAE berbasis anggaran harian.
//
// IDX membatasi volume request per IP (bukan sidik jari TLS): rotasi sesi
// tidak mengganti IP, jadi solusinya adalah pacing jujur + cap harian +
// resume dari checkpoint. Angka:
const (
	baeBudgetFamily  = "idx_budget"   // family backfill_state untuk anggaran
	baeBudgetTicker  = "SHAREHOLDERS" // ticker synthetic anggaran idx_shareholder
	bae429Threshold  = 3              // 429 beruntun -> berhenti aman, jangan menghajar sumber
	defaultBaeRate   = 12.0           // request per menit, diturunkan dari 20
	defaultBaeBudget = 180            // emiten idx_shareholder diproses per hari
)

// isThrottleErr mendeteksi pembatasan volume di sumber (429 atau challenge
// Cloudflare "Just a moment") yang tidak akan hilang dengan rotasi sesi.
func isThrottleErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return containsFold(msg, "429") || containsFold(msg, "cloudflare challenge")
}

func containsFold(s, sub string) bool {
	// case-insensitive substring, cukup untuk pesan error yang kita hasilkan
	ls := len(s)
	lt := len(sub)
	if lt == 0 || lt > ls {
		return false
	}
	for i := 0; i+lt <= ls; i++ {
		match := true
		for j := 0; j < lt; j++ {
			a := s[i+j]
			b := sub[j]
			if a >= 'A' && a <= 'Z' {
				a += 32
			}
			if b >= 'A' && b <= 'Z' {
				b += 32
			}
			if a != b {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// baeBudgetSpent menghitung berapa emiten sudah dihabiskan dari anggaran hari
// ini. Anggaran disimpan di backfill_state dengan period_key=tanggal hari ini,
// sehingga pergantian hari secara otomatis mereset anggaran (checkpoint harian).
func baeBudgetSpent(ctx context.Context, db *pgxpool.Pool, day string) int {
	var n int
	_ = db.QueryRow(ctx,
		`SELECT COALESCE(attempts, 0) FROM ownership_staging.backfill_state
		  WHERE family=$1 AND ticker=$2 AND period_key=$3`,
		baeBudgetFamily, baeBudgetTicker, day).Scan(&n)
	return n
}

// baeBudgetSpend mencatat satu emiten terproses pada anggaran hari ini.
// Hanya dipanggil pada run nyata (bukan dry-run).
func baeBudgetSpend(ctx context.Context, db *pgxpool.Pool, day string) {
	setBackfillState(ctx, db, baeBudgetFamily, baeBudgetTicker, day, "ok", "")
}

// baeTodoList mengembalikan emiten yang belum selesai (state bukan ok/no_data
// segar), diurutkan berdasarkan data paling lama belum diperbarui duluan
// (COALESCE(updated_at, epoch) ASC) supaya tidak ada emiten yang selalu
// tertinggal di ekor antrean. Urutan kedua nama ticker agar deterministik.
func baeTodoList(ctx context.Context, db *pgxpool.Pool, tickers []string, force bool, maxAgeHours float64) ([]string, error) {
	if force {
		return tickers, nil
	}
	rows, err := db.Query(ctx, `
		SELECT u.t
		FROM unnest($1::text[]) AS u(t)
		LEFT JOIN ownership_staging.backfill_state s
		  ON s.family='idx_shareholder' AND s.ticker=u.t AND s.period_key='announcements'
		WHERE s.status IS NULL
		   OR s.status NOT IN ('ok','no_data')
		   OR ($2::float8 < 0)
		   OR s.updated_at < NOW() - ($2::float8 * interval '1 hour')
		ORDER BY COALESCE(s.updated_at, 'epoch'::timestamptz) ASC, u.t ASC`, tickers, maxAgeHours)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0, len(tickers))
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// baeLedger mencatat posisi terakhir run idx_shareholder di
// public.ingestion_runs sesuai adendum: berhenti aman saat 429 beruntun
// mencatat posisi terakhir, susulan otomatis hari berikutnya mengambil sisanya.
func baeLedger(ctx context.Context, db *pgxpool.Pool, day string, processed, todoCount, budget int, stop, nextTicker string, started time.Time, elapsed time.Duration) {
	status := "ok"
	if stop != "" {
		status = "interrupted"
	}
	detail := map[string]any{
		"job":         "idx_shareholder",
		"date":        day,
		"processed":   processed,
		"todo":        todoCount,
		"budget":      budget,
		"stop":        stop,
		"elapsed_s":   int(elapsed.Seconds()),
		"next_ticker": nextTicker,
	}
	raw, _ := json.Marshal(detail)
	_, _ = db.Exec(ctx, `
		INSERT INTO public.ingestion_runs
		  (source, target_table, trade_date, mode, started_at, finished_at, rows_written, status, detail)
		VALUES ('monthly', 'ownership_staging_idx_shareholder', $1::date, 'active', $2, NOW(), $3, $4, $5::jsonb)`,
		day, started, processed, status, string(raw))
}

// runBaeShareholders menjalankan loop idx_shareholder dengan anggaran harian,
// pacing rate, dan berhenti aman saat 429 beruntun (checkpoint resume otomatis
// pada run berikutnya via baeTodoList + baeBudgetSpent).
func runBaeShareholders(ctx context.Context, db *pgxpool.Pool, cli *idx.Client, tickers []string, opts Options) error {
	started := time.Now()
	day := started.In(jakarta).Format("2006-01-02")
	budget := opts.BudgetShareholders
	if budget <= 0 {
		budget = defaultBaeBudget
	}
	todo, err := baeTodoList(ctx, db, tickers, opts.Force, opts.MaxAgeHours)
	if err != nil {
		return err
	}
	spent := baeBudgetSpent(ctx, db, day)
	remaining := budget - spent
	log.Printf("idx_shareholder universe=%d todo=%d budget=%d spent_today=%d remaining=%d",
		len(tickers), len(todo), budget, spent, max(remaining, 0))
	if len(todo) == 0 {
		log.Printf("  idx_shareholder: seluruh universe sudah terproses (state ok/no_data segar)")
		return nil
	}
	if remaining <= 0 {
		log.Printf("  skip idx_shareholder: anggaran harian %d tercapai (spent=%d); sisanya diambil run berikutnya", budget, spent)
		return nil
	}
	if remaining > len(todo) {
		remaining = len(todo)
	}
	processed := 0
	consec429 := 0
	lastThrottled := ""
	stop := ""
	for i := 0; i < remaining; i++ {
		t := todo[i]
		throttled := runIdxShareholder(ctx, db, cli, t, opts)
		if !opts.DryRun {
			baeBudgetSpend(ctx, db, day)
		}
		processed++
		if throttled {
			consec429++
			lastThrottled = t
			if consec429 >= bae429Threshold {
				stop = "429_series"
				log.Printf("  STOP idx_shareholder: %d emiten gagal 429/challenge beruntun (terakhir %s) -> berhenti aman, checkpoint di ledger", consec429, t)
				break
			}
		} else {
			consec429 = 0
		}
		if (i+1)%25 == 0 || i+1 == remaining {
			log.Printf("idx_shareholder progress %d/%d (todo=%d)", i+1, remaining, len(todo))
		}
	}
	elapsed := time.Since(started)
	nextTicker := ""
	if processed < len(todo) {
		nextTicker = todo[processed]
	}
	log.Printf("idx_shareholder done processed=%d remaining_queue=%d elapsed=%s stop=%q last_throttled=%s",
		processed, len(todo)-processed, elapsed.Round(time.Second), stop, lastThrottled)
	if !opts.DryRun {
		baeLedger(ctx, db, day, processed, len(todo), budget, stop, nextTicker, started, elapsed)
	}
	return nil
}
