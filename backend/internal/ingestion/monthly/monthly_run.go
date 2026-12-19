package monthly

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/aryarifki/lazytrader/backend/internal/ingestion/idx"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Options controls the official monthly staging runners (KSEI/BAE/snapshots).
type Options struct {
	Mode        string
	Families    []string
	Universe    string
	Periods     []string // resolved periods YYYY-MM-DD
	ValueYear   int
	Force       bool
	MaxAgeHours float64
	// RateLimit untuk BAE dibatasi <= 20/menit dan diturunkan secara default
	// (ADENDUM 3); BudgetShareholders adalah cap emiten idx_shareholder per hari.
	RateLimit          float64
	BudgetShareholders int
	Limit              int
	DryRun             bool
	Heal               bool
	Auto               bool
	Tickers            []string
	familiesRaw        string
}

// ResolvePeriods resolves the --periods spec against public.prices, matching
// backfill_ownership._resolve_periods (latest/current, all, lastN, list).
func ResolvePeriods(ctx context.Context, db *pgxpool.Pool, spec string, start, end string) ([]string, error) {
	var latest *time.Time
	if err := db.QueryRow(ctx, `SELECT max(date) FROM public.prices WHERE date < date_trunc('month', CURRENT_DATE)::date`).Scan(&latest); err != nil || latest == nil {
		return nil, errors.New("Tidak ada tanggal laporan yang bisa diturunkan dari tabel prices. Jalankan backfill harga terlebih dahulu.")
	}
	if end == "" {
		end = latest.Format("2006-01-02")
	}
	if start == "" {
		start = DefaultPeriodStart
	}
	text := strings.ToLower(strings.TrimSpace(spec))
	if text == "" || text == "latest" || text == "current" {
		return []string{latest.Format("2006-01-02")}, nil
	}
	if text == "all" || (strings.HasPrefix(text, "last") && len(text) > 4) {
		rows, err := db.Query(ctx, `SELECT max(date)::date::text FROM public.prices
			WHERE date >= $1::date AND date <= $2::date GROUP BY date_trunc('month', date) ORDER BY 1`, start, end)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var dates []string
		for rows.Next() {
			var d string
			if rows.Scan(&d) == nil && d != "" {
				dates = append(dates, d)
			}
		}
		if strings.HasPrefix(text, "last") {
			n := 1
			fmt.Sscanf(text[4:], "%d", &n)
			if n < 1 {
				n = 1
			}
			if n < len(dates) {
				dates = dates[len(dates)-n:]
			}
		}
		if len(dates) == 0 {
			return nil, errors.New("Tidak ada periode yang dipilih.")
		}
		return dates, nil
	}
	var out []string
	seen := map[string]bool{}
	for _, item := range strings.Split(text, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if len(item) == 7 && item[4] == '-' {
			var d *time.Time
			err := db.QueryRow(ctx, `SELECT max(date) FROM public.prices WHERE date >= ($1||'-01')::date AND date < (($1||'-01')::date + interval '1 month')`, item).Scan(&d)
			if err != nil || d == nil {
				return nil, fmt.Errorf("Tidak ada hari bursa untuk bulan %s", item)
			}
			if s := d.Format("2006-01-02"); !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		} else if d := dateOnly(item); d != "" {
			if !seen[d] {
				seen[d] = true
				out = append(out, d)
			}
		} else {
			return nil, fmt.Errorf("Format periode tidak valid: %q (pakai YYYY-MM atau YYYY-MM-DD)", item)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("Tidak ada periode yang dipilih.")
	}
	return out, nil
}

func resolveUniverseMonthly(ctx context.Context, db *pgxpool.Pool, mode string, limit int, explicit []string) ([]string, error) {
	if len(explicit) > 0 {
		out := make([]string, 0, len(explicit))
		for _, t := range explicit {
			if v := strings.ToUpper(strings.TrimSpace(t)); v != "" {
				out = append(out, v)
			}
		}
		if limit > 0 && limit < len(out) {
			out = out[:limit]
		}
		return out, nil
	}
	q := func(sql string) []string {
		rows, err := db.Query(ctx, sql)
		if err != nil {
			return nil
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var t *string
			if rows.Scan(&t) == nil && t != nil {
				v := strings.ToUpper(strings.TrimSpace(*t))
				if v != "" {
					out = append(out, v)
				}
			}
		}
		return out
	}
	var tickers []string
	switch mode {
	case "prices":
		tickers = q(`SELECT DISTINCT ticker FROM public.prices WHERE ticker IS NOT NULL ORDER BY ticker`)
	case "failed", "retry":
		tickers = q(`SELECT DISTINCT ticker FROM ownership_staging.backfill_state WHERE status='failed' ORDER BY ticker`)
	case "", "ct", "all":
		tickers = q(`SELECT ticker FROM ct_baseline.ticker_meta ORDER BY ticker`)
		if len(tickers) == 0 {
			tickers = q(`SELECT DISTINCT ticker FROM public.prices WHERE ticker IS NOT NULL ORDER BY ticker`)
		}
	default:
		return nil, fmt.Errorf("Universe tidak dikenal: %s", mode)
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(tickers))
	for _, t := range tickers {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	if limit > 0 && limit < len(out) {
		out = out[:limit]
	}
	return out, nil
}

// RunKSEI runs the KSEI family (balancepos, statis, overbooking) according to opts.Families.
func RunKSEI(ctx context.Context, db *pgxpool.Pool, opts Options) error {
	fams := opts.Families
	want := func(name string) bool {
		if len(fams) == 0 {
			return true
		}
		for _, f := range fams {
			if f == name || f == "all" || f == "*" {
				return true
			}
		}
		return false
	}
	if want("ksei_balancepos") {
		if err := runKseiBalancepos(ctx, db, opts); err != nil {
			log.Printf("FAILED ksei_balancepos: %v", err)
		}
	}
	if want("ksei_statis") {
		if err := runKseiStatis(ctx, db, opts); err != nil {
			log.Printf("FAILED ksei_statis: %v", err)
		}
	}
	if want("ksei_overbooking") {
		if err := runKseiOverbooking(ctx, db, opts); err != nil {
			log.Printf("FAILED ksei_overbooking: %v", err)
		}
	}
	return nil
}

func targetCatalogEntries(catalog []catalogItem, periods []string) []catalogItem {
	var out []catalogItem
	if len(periods) > 0 {
		months := map[string]bool{}
		for _, p := range periods {
			if len(p) >= 7 {
				months[p[:7]] = true
			}
		}
		for _, item := range catalog {
			if item.HasDate && months[item.Date[:7]] {
				out = append(out, item)
			}
		}
	}
	if len(out) == 0 && len(catalog) > 0 {
		out = []catalogItem{catalog[0]}
	}
	return out
}

func runKseiBalancepos(ctx context.Context, db *pgxpool.Pool, opts Options) error {
	log.Printf("Memeriksa katalog KSEI Balancepos (K15)...")
	catalog, err := fetchKseiCatalog(ctx, "balancepos", opts.Periods)
	if err != nil {
		setBackfillState(ctx, db, "ksei_balancepos", "MARKET", "", "failed", err.Error())
		return err
	}
	if len(catalog) == 0 {
		setBackfillState(ctx, db, "ksei_balancepos", "MARKET", "", "no_data", "")
		return nil
	}
	for _, entry := range targetCatalogEntries(catalog, opts.Periods) {
		periodKey := "latest"
		if entry.HasDate {
			periodKey = entry.Date
		}
		if shouldSkip(ctx, db, "ksei_balancepos", "MARKET", periodKey, opts.Force, opts.MaxAgeHours) {
			log.Printf("  skip ksei_balancepos %s", periodKey)
			continue
		}
		log.Printf("  unduh Balancepos %s dari %s", periodKey, entry.URL)
		zipBytes, err := kseiGet(ctx, entry.URL, "*/*")
		if err != nil {
			setBackfillState(ctx, db, "ksei_balancepos", "MARKET", periodKey, "failed", err.Error())
			log.Printf("  FAILED ksei_balancepos %s: %v", periodKey, err)
			continue
		}
		fallback := ""
		if entry.HasDate {
			fallback = entry.Date
		}
		resolved, records, err := parseBalanceposZip(zipBytes, fallback)
		if err != nil {
			setBackfillState(ctx, db, "ksei_balancepos", "MARKET", periodKey, "failed", err.Error())
			log.Printf("  FAILED ksei_balancepos %s: %v", periodKey, err)
			continue
		}
		if opts.DryRun {
			log.Printf("  dry-run ksei_balancepos %s records=%d", resolved, len(records))
			continue
		}
		bid, err := ingestKseiBalancepos(ctx, db, resolved, records, entry.URL)
		if err != nil {
			setBackfillState(ctx, db, "ksei_balancepos", "MARKET", periodKey, "failed", err.Error())
			log.Printf("  FAILED ksei_balancepos %s: %v", periodKey, err)
			continue
		}
		setBackfillState(ctx, db, "ksei_balancepos", "MARKET", resolved, "ok", "")
		log.Printf("  OK ksei_balancepos %s rows=%d batch=%s", resolved, len(records), bid)
	}
	return nil
}

func runKseiStatis(ctx context.Context, db *pgxpool.Pool, opts Options) error {
	log.Printf("Memeriksa katalog KSEI StatisEfek (K16)...")
	catalog, err := fetchKseiCatalog(ctx, "statis", opts.Periods)
	if err != nil {
		setBackfillState(ctx, db, "ksei_statis", "MARKET", "", "failed", err.Error())
		return err
	}
	if len(catalog) == 0 {
		setBackfillState(ctx, db, "ksei_statis", "MARKET", "", "no_data", "")
		return nil
	}
	for _, entry := range targetCatalogEntries(catalog, opts.Periods) {
		periodKey := "latest"
		if entry.HasDate {
			periodKey = entry.Date
		}
		if shouldSkip(ctx, db, "ksei_statis", "MARKET", periodKey, opts.Force, opts.MaxAgeHours) {
			log.Printf("  skip ksei_statis %s", periodKey)
			continue
		}
		log.Printf("  unduh Statis %s dari %s", periodKey, entry.URL)
		zipBytes, err := kseiGet(ctx, entry.URL, "*/*")
		if err != nil {
			setBackfillState(ctx, db, "ksei_statis", "MARKET", periodKey, "failed", err.Error())
			log.Printf("  FAILED ksei_statis %s: %v", periodKey, err)
			continue
		}
		fallback := ""
		if entry.HasDate {
			fallback = entry.Date
		}
		resolved, records, err := parseStatisZip(zipBytes, fallback)
		if err != nil {
			setBackfillState(ctx, db, "ksei_statis", "MARKET", periodKey, "failed", err.Error())
			log.Printf("  FAILED ksei_statis %s: %v", periodKey, err)
			continue
		}
		if opts.DryRun {
			log.Printf("  dry-run ksei_statis %s records=%d", resolved, len(records))
			continue
		}
		bid, err := ingestKseiStatis(ctx, db, resolved, records, entry.URL)
		if err != nil {
			setBackfillState(ctx, db, "ksei_statis", "MARKET", periodKey, "failed", err.Error())
			log.Printf("  FAILED ksei_statis %s: %v", periodKey, err)
			continue
		}
		setBackfillState(ctx, db, "ksei_statis", "MARKET", resolved, "ok", "")
		log.Printf("  OK ksei_statis %s rows=%d batch=%s", resolved, len(records), bid)
	}
	return nil
}

func runKseiOverbooking(ctx context.Context, db *pgxpool.Pool, opts Options) error {
	key := time.Now().Format("2006-01")
	if shouldSkip(ctx, db, "ksei_overbooking", "MARKET", key, opts.Force, opts.MaxAgeHours) {
		log.Printf("  skip ksei_overbooking %s", key)
		return nil
	}
	total := 0
	for _, metric := range kseiOverbookingMetrics {
		data, err := fetchKseiOverbookingGraph(ctx, metric)
		if err != nil {
			setBackfillState(ctx, db, "ksei_overbooking", "MARKET", key, "failed", err.Error())
			return err
		}
		records := parseOverbookingRecords(data, metric)
		if len(records) > 0 && !opts.DryRun {
			if err := ingestOverbooking(ctx, db, records, metric); err != nil {
				setBackfillState(ctx, db, "ksei_overbooking", "MARKET", key, "failed", err.Error())
				return err
			}
		}
		total += len(records)
	}
	setBackfillState(ctx, db, "ksei_overbooking", "MARKET", key, "ok", "")
	log.Printf("  OK ksei_overbooking %s rows=%d", key, total)
	return nil
}

func noDataErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	if strings.Contains(msg, "HTTP 400") || strings.Contains(msg, "HTTP 404") {
		return true
	}
	return isNoDataErr(err)
}

// RunBAE runs the official IDX BAE family (idx_shareholder, idx_profile).
// ADENDUM 3: pacing jujur — rate request diturunkan dari 20/menit, cap emiten
// per hari, checkpoint resume, dan berhenti aman saat 429 beruntun. Tidak ada
// rotasi IP/proxy.
func RunBAE(ctx context.Context, db *pgxpool.Pool, opts Options) error {
	rate := opts.RateLimit
	if rate <= 0 || rate > 20 {
		rate = defaultBaeRate
	}
	budget := opts.BudgetShareholders
	if budget <= 0 {
		budget = defaultBaeBudget
	}
	cli, err := idx.NewClient(ctx)
	if err != nil {
		return err
	}
	cli.SetRate(rate)
	log.Printf("[BAE] pacing rate=%.1f/min (gap=%.0fs) budget_shareholders=%d/hari", rate, 60/rate, budget)
	want := func(name string) bool {
		if len(opts.Families) == 0 {
			return true
		}
		for _, f := range opts.Families {
			if f == name || f == "all" || f == "*" {
				return true
			}
		}
		return false
	}
	if want("idx_profile") {
		key := time.Now().Format("2006-01-02")
		if shouldSkip(ctx, db, "idx_profile", "MARKET", key, opts.Force, opts.MaxAgeHours) {
			log.Printf("  skip idx_profile %s", key)
		} else {
			profiles, err := fetchIdxCompanyProfiles(ctx, cli)
			if err != nil {
				setBackfillState(ctx, db, "idx_profile", "MARKET", key, "failed", err.Error())
				log.Printf("  FAILED idx_profile: %v", err)
			} else if opts.DryRun {
				log.Printf("  dry-run idx_profile count=%d", len(profiles))
			} else {
				n, err := ingestIdxCompanyProfiles(ctx, db, profiles)
				if err != nil {
					setBackfillState(ctx, db, "idx_profile", "MARKET", key, "failed", err.Error())
					log.Printf("  FAILED idx_profile: %v", err)
				} else {
					setBackfillState(ctx, db, "idx_profile", "MARKET", key, "ok", "")
					log.Printf("  OK idx_profile count=%d", n)
				}
			}
		}
	}
	if want("idx_shareholder") {
		tickers, err := resolveUniverseMonthly(ctx, db, opts.Universe, opts.Limit, opts.Tickers)
		if err != nil {
			return err
		}
		if err := runBaeShareholders(ctx, db, cli, tickers, opts); err != nil {
			return err
		}
	}
	return nil
}

// runIdxShareholder memproses satu emiten. Mengembalikan true bila kegagalan
// disebabkan pembatasan volume di sumber (429 / Cloudflare challenge) — sinyal
// bagi loop anggaran untuk berhenti aman (ADENDUM 3).
func runIdxShareholder(ctx context.Context, db *pgxpool.Pool, cli *idx.Client, ticker string, opts Options) bool {
	const key = "announcements"
	if shouldSkip(ctx, db, "idx_shareholder", ticker, key, opts.Force, opts.MaxAgeHours) {
		return false
	}
	throttled := func(err error) bool {
		if err == nil {
			return false
		}
		if isThrottleErr(err) {
			setBackfillState(ctx, db, "idx_shareholder", ticker, key, "failed", err.Error())
			log.Printf("  THROTTLED idx_shareholder %s: %v", ticker, err)
			return true
		}
		setBackfillState(ctx, db, "idx_shareholder", ticker, key, "failed", err.Error())
		log.Printf("  FAILED idx_shareholder %s: %v", ticker, err)
		return false
	}
	anns, err := fetchIdxAnnouncements(ctx, cli, ticker, "Registrasi Pemegang Efek", 15)
	if err != nil {
		return throttled(err)
	}
	if len(anns) == 0 {
		setBackfillState(ctx, db, "idx_shareholder", ticker, key, "no_data",
			fmt.Sprintf("Tidak ada pengumuman registrasi pemegang efek untuk %s", ticker))
		return false
	}
	rowsWritten := 0
	for _, ann := range anns {
		if ann.AttachmentURL == "" {
			continue
		}
		pdf, err := cli.Download(ctx, ann.AttachmentURL)
		if err != nil || len(pdf) == 0 {
			if err != nil && isThrottleErr(err) {
				log.Printf("  THROTTLED idx_shareholder %s (download): %v", ticker, err)
			}
			continue
		}
		parsed := parseBaePDFBytes(pdf, ticker)
		if parsed == nil || parsed.PeriodDate == "" {
			continue
		}
		if parsed.TotalShareholders > 0 {
			if opts.DryRun {
				rowsWritten++
			} else if _, err := ingestIdxShareholderReport(ctx, db, *parsed, ann.AnnouncementID, ann.AttachmentURL); err == nil {
				rowsWritten++
			}
		}
		if parsed.PrevShareholders != nil && *parsed.PrevShareholders > 0 {
			t, err1 := time.Parse("2006-01-02", parsed.PeriodDate)
			if err1 == nil {
				prevPeriod := t.AddDate(0, 0, -t.Day()).Format("2006-01-02")
				var existing *int
				err2 := db.QueryRow(ctx, `SELECT total_shareholders FROM ownership_staging.idx_shareholder_reports WHERE ticker=$1 AND period_date=$2::date`, ticker, prevPeriod).Scan(&existing)
				if err2 != nil || existing == nil || *existing == 0 {
					prevItem := BaeReport{
						Ticker: ticker, PeriodDate: prevPeriod,
						TotalShareholders: *parsed.PrevShareholders, BaeName: parsed.BaeName,
					}
					if opts.DryRun {
						rowsWritten++
					} else if _, err := ingestIdxShareholderReport(ctx, db, prevItem, ann.AnnouncementID+"_prev", ann.AttachmentURL); err == nil {
						rowsWritten++
					}
				}
			}
		}
	}
	if opts.DryRun {
		log.Printf("  dry-run idx_shareholder %s rows=%d", ticker, rowsWritten)
		return false
	}
	if rowsWritten > 0 {
		setBackfillState(ctx, db, "idx_shareholder", ticker, key, "ok", "")
	} else {
		setBackfillState(ctx, db, "idx_shareholder", ticker, key, "no_data",
			fmt.Sprintf("Gagal mem-parse PDF registrasi pemegang efek %s", ticker))
	}
	return false
}

// SnapshotHeldCount returns distinct tickers with holders in last month's window.
func SnapshotHeldCount(ctx context.Context, db *pgxpool.Pool) (int, error) {
	var cnt int
	err := db.QueryRow(ctx, `SELECT COUNT(DISTINCT ticker) FROM ownership_staging.holders
		WHERE report_date >= date_trunc('month', CURRENT_DATE - interval '1 month')::date
		  AND report_date < date_trunc('month', CURRENT_DATE)::date`).Scan(&cnt)
	return cnt, err
}

// RebuildMonthlyMetrics ports tools/backfill_monthly_ownership_from_ksei.py.
func printCoverageReport(ctx context.Context, db *pgxpool.Pool) error {
	tables := []string{
		"company_meta", "periods", "holders", "composition_periods", "composition_items",
		"ownership_chart_snapshots", "ownership_chart_points", "ubo_snapshots", "ubo_owners",
		"ksei_balancepos_periods", "ksei_balancepos_items", "ksei_statis_items",
		"idx_shareholder_reports", "ksei_overbooking_metrics", "idx_company_profiles",
	}
	for _, t := range tables {
		var n int64
		if err := db.QueryRow(ctx, "SELECT COUNT(*) FROM ownership_staging."+t).Scan(&n); err != nil {
			log.Printf("%-28s error: %v", t, err)
			continue
		}
		fmt.Printf("%-28s %12d\n", t, n)
	}
	// ADENDUM 3: progres anggaran BAE idx_shareholder hari ini.
	day := time.Now().In(jakarta).Format("2006-01-02")
	var todo, spent, okN, noData, failedN int
	_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM ct_baseline.ticker_meta`).Scan(&todo)
	_ = db.QueryRow(ctx, `SELECT COALESCE(attempts,0) FROM ownership_staging.backfill_state
		WHERE family=$1 AND ticker=$2 AND period_key=$3`, baeBudgetFamily, baeBudgetTicker, day).Scan(&spent)
	_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM ownership_staging.backfill_state
		WHERE family='idx_shareholder' AND period_key='announcements' AND status='ok'`).Scan(&okN)
	_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM ownership_staging.backfill_state
		WHERE family='idx_shareholder' AND period_key='announcements' AND status='no_data'`).Scan(&noData)
	_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM ownership_staging.backfill_state
		WHERE family='idx_shareholder' AND period_key='announcements' AND status='failed'`).Scan(&failedN)
	fmt.Printf("\nidx_shareholder (ADENDUM 3) date=%s\n", day)
	fmt.Printf("  universe=%d  ok=%d  no_data=%d  failed=%d\n", todo, okN, noData, failedN)
	fmt.Printf("  budget_hari_ini=%d  spent=%d  sisa_budget=%d\n", defaultBaeBudget, spent, defaultBaeBudget-spent)
	if todo > 0 {
		fmt.Printf("  proyeksi_selesai=%d hari (ceil universe/budget) dalam jendela tgl 2-12 (11 hari)\n", (todo+defaultBaeBudget-1)/defaultBaeBudget)
	}
	return nil
}

// SetFamiliesRaw stores the raw comma-separated families flag.
func (o *Options) SetFamiliesRaw(s string) { o.familiesRaw = s }
