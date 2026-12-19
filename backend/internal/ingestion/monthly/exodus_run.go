package monthly

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aryarifki/lazytrader/backend/internal/ingestion/stockbit"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Exodus is a thin monthly-ownership wrapper around the shared Stockbit client.
type Exodus struct {
	ctx       context.Context
	sb        *stockbit.Client
	rawToken  string
	special   string
	specialAt time.Time
}

func NewExodus(ctx context.Context, ratePerMin float64) (*Exodus, error) {
	if ratePerMin <= 0 || ratePerMin > 90 {
		ratePerMin = 60
		if v := strings.TrimSpace(os.Getenv("BROKER_RATE_LIMIT")); v != "" {
			if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
				ratePerMin = f
				if ratePerMin > 90 {
					ratePerMin = 90
				}
			}
		}
	}
	raw := strings.TrimSpace(os.Getenv("BROKER_API_TOKEN"))
	if strings.HasPrefix(strings.ToLower(raw), "bearer ") {
		raw = strings.TrimSpace(raw[7:])
	}
	sb, err := stockbit.NewClient(raw, stockbit.NewQuota(), stockbit.NewLimiter(ratePerMin))
	if err != nil {
		return nil, err
	}
	return &Exodus{ctx: ctx, sb: sb, rawToken: raw}, nil
}

func (e *Exodus) Close() {
	if e.sb != nil && e.sb.Quota() != nil {
		_ = e.sb.Quota().Close()
	}
}

func (e *Exodus) get(path string) (map[string]any, error) {
	return e.sb.Get(e.ctx, path)
}

func (e *Exodus) refreshSpecial() (string, error) {
	out, err := e.sb.DoJSON(e.ctx, "POST", "/emitten-metadata/shareholders/token", "Bearer "+e.rawToken, nil, nil)
	if err != nil {
		return "", fmt.Errorf("refresh chart token: %w", err)
	}
	data := asMap(out["data"])
	if data == nil || scalarString(data["value"]) == "" {
		return "", errors.New("Respons token chart tidak memiliki data.value")
	}
	e.special = scalarString(data["value"])
	e.specialAt = time.Now()
	return e.special, nil
}

func (e *Exodus) chart(ticker string, valueYear int) (map[string]any, error) {
	if e.special == "" || time.Since(e.specialAt) > 10*time.Minute {
		if _, err := e.refreshSpecial(); err != nil {
			return nil, err
		}
	}
	path := fmt.Sprintf("/emitten-metadata/shareholders/%s/chart?value_year=%d&shareholder_type=all", ticker, valueYear)
	for attempt := 0; attempt < 2; attempt++ {
		out, err := e.sb.DoJSON(e.ctx, "GET", path, e.special, nil, map[string]string{"Referer": "https://stockbit.com/"})
		if err != nil {
			if attempt == 0 && (strings.Contains(err.Error(), "HTTP 401") || strings.Contains(err.Error(), "HTTP 403")) {
				if _, rerr := e.refreshSpecial(); rerr != nil {
					return nil, rerr
				}
				continue
			}
			return nil, err
		}
		return out, nil
	}
	return nil, errors.New("Chart ditolak setelah refresh token khusus")
}

// SnapshotOptions controls the Exodus snapshot (and BAE) runners.
type SnapshotOptions struct {
	Families    []string
	Universe    string
	Periods     []string
	ValueYear   int
	Force       bool
	MaxAgeHours float64
	RateLimit   float64
	Limit       int
	DryRun      bool
	Heal        bool
	Tickers     []string
}

type stats struct {
	ok, skipped, noData, failed, rows int
}

type runStats struct {
	byFamily map[string]*stats
	started  time.Time
}

func newRunStats() *runStats {
	return &runStats{byFamily: map[string]*stats{}, started: time.Now()}
}

func (rs *runStats) get(family string) *stats {
	s := rs.byFamily[family]
	if s == nil {
		s = &stats{}
		rs.byFamily[family] = s
	}
	return s
}

func (rs *runStats) print() {
	for fam, s := range rs.byFamily {
		log.Printf("[SUMMARY] %-18s ok=%d skipped=%d no_data=%d failed=%d rows=%d", fam, s.ok, s.skipped, s.noData, s.failed, s.rows)
	}
	log.Printf("[SUMMARY] elapsed=%s", time.Since(rs.started).Round(time.Second))
}

func resolvePeriods(ctx context.Context, db *pgxpool.Pool, spec string) ([]string, error) {
	var latest *time.Time
	if err := db.QueryRow(ctx, `SELECT max(date) FROM public.prices WHERE date < date_trunc('month', CURRENT_DATE)::date`).Scan(&latest); err != nil || latest == nil {
		return nil, errors.New("Tidak ada tanggal laporan yang bisa diturunkan dari tabel prices")
	}
	text := strings.ToLower(strings.TrimSpace(spec))
	if text == "" {
		text = "latest"
	}
	if text == "latest" || text == "current" {
		return []string{latest.Format("2006-01-02")}, nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(d string) {
		if d != "" && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	if text == "all" || (strings.HasPrefix(text, "last") && len(text) > 4) {
		start := DefaultPeriodStart
		rows, err := db.Query(ctx, `SELECT max(date)::date::text FROM public.prices
			WHERE date >= $1::date AND date <= $2::date GROUP BY date_trunc('month', date) ORDER BY 1`, start, latest.Format("2006-01-02"))
		if err == nil {
			var dates []string
			for rows.Next() {
				var d string
				if rows.Scan(&d) == nil {
					dates = append(dates, d)
				}
			}
			rows.Close()
			if strings.HasPrefix(text, "last") {
				n, _ := strconv.Atoi(text[4:])
				if n < 1 {
					n = 1
				}
				if n < len(dates) {
					dates = dates[len(dates)-n:]
				}
			}
			for _, d := range dates {
				add(d)
			}
		}
		return out, nil
	}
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
			add(d.Format("2006-01-02"))
		} else if d := dateOnly(item); d != "" {
			add(d)
		} else {
			return nil, fmt.Errorf("Format periode tidak valid: %q", item)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("Tidak ada periode yang dipilih")
	}
	return out, nil
}

func resolveUniverse(ctx context.Context, db *pgxpool.Pool, mode string, limit int) []string {
	var tickers []string
	var rows_ interface{ Next() bool }
	_ = rows_
	query := func(q string) []string {
		rows, err := db.Query(ctx, q)
		if err != nil {
			return nil
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var t *string
			if rows.Scan(&t) == nil && t != nil && strings.TrimSpace(*t) != "" {
				out = append(out, strings.ToUpper(strings.TrimSpace(*t)))
			}
		}
		return out
	}
	switch mode {
	case "prices":
		tickers = query(`SELECT DISTINCT ticker FROM public.prices WHERE ticker IS NOT NULL ORDER BY ticker`)
	case "failed", "retry":
		tickers = query(`SELECT DISTINCT ticker FROM ownership_staging.backfill_state WHERE status='failed' ORDER BY ticker`)
	default: // ct, all
		tickers = query(`SELECT ticker FROM ct_baseline.ticker_meta ORDER BY ticker`)
		if len(tickers) == 0 {
			tickers = query(`SELECT DISTINCT ticker FROM public.prices WHERE ticker IS NOT NULL ORDER BY ticker`)
		}
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(tickers))
	for _, t := range tickers {
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	if limit > 0 && limit < len(out) {
		out = out[:limit]
	}
	return out
}

func classify(ctx context.Context, db *pgxpool.Pool, st *stats, err error, family, ticker, key string) {
	if err == nil {
		return
	}
	if isNoDataErr(err) || strings.Contains(err.Error(), "HTTP 400") || strings.Contains(err.Error(), "HTTP 404") {
		setBackfillState(ctx, db, family, ticker, key, "no_data", err.Error())
		st.noData++
		log.Printf("   no_data %s %s %s: %v", family, ticker, key, err)
		return
	}
	setBackfillState(ctx, db, family, ticker, key, "failed", err.Error())
	st.failed++
	log.Printf("   FAILED %s %s %s: %v", family, ticker, key, err)
}

func readCompanyID(ctx context.Context, db *pgxpool.Pool, ticker string) (int64, bool) {
	var id *int64
	if err := db.QueryRow(ctx, `SELECT company_id FROM ownership_staging.company_meta WHERE ticker=$1`, strings.ToUpper(ticker)).Scan(&id); err != nil || id == nil {
		return 0, false
	}
	return *id, true
}

func ensureCompanyMeta(ctx context.Context, db *pgxpool.Pool, ex *Exodus, rs *runStats, ticker string, opts SnapshotOptions, countFamily bool) (int64, bool) {
	st := rs.get("company_meta")
	cachedID, hasCached := readCompanyID(ctx, db, ticker)
	if hasCached && shouldSkip(ctx, db, "company_meta", ticker, "", opts.Force, opts.MaxAgeHours) {
		if countFamily {
			st.skipped++
		}
		return cachedID, true
	}
	payload, err := ex.get("/emitten/" + strings.ToUpper(ticker) + "/info")
	if err == nil {
		var meta *CompanyMeta
		meta, err = parseCompanyInfo(payload, ticker)
		if err == nil {
			if opts.DryRun {
				if countFamily {
					st.ok++
				}
				return meta.CompanyID, true
			}
			_, err = ingestCompanyMeta(ctx, db, meta)
		}
		if err == nil {
			setBackfillState(ctx, db, "company_meta", ticker, "", "ok", "")
			if countFamily {
				st.ok++
				st.rows++
			}
			return meta.CompanyID, true
		}
	}
	// error path: record state on the family that was requested
	if countFamily {
		classify(ctx, db, st, err, "company_meta", ticker, "")
	} else if err != nil {
		tmp := rs.get("company_meta")
		classify(ctx, db, tmp, err, "company_meta", ticker, "")
	}
	return cachedID, hasCached
}

func runHolders(ctx context.Context, db *pgxpool.Pool, ex *Exodus, rs *runStats, ticker string, companyID int64, periods []string, opts SnapshotOptions) {
	st := rs.get("holders")
	for _, period := range periods {
		if shouldSkip(ctx, db, "holders", ticker, period, opts.Force, opts.MaxAgeHours) {
			st.skipped++
			continue
		}
		payload, err := ex.get(fmt.Sprintf("/insider/shareholding/companies/%d?report_date=%s", companyID, period))
		if err == nil {
			var rec *HolderRecord
			rec, err = parsePayload(payload, ticker, period)
			if err == nil {
				if opts.DryRun {
					st.ok++
					st.rows += len(rec.Holders)
					continue
				}
				_, err = ingestHolders(ctx, db, rec)
			}
			if err == nil {
				setBackfillState(ctx, db, "holders", ticker, period, "ok", "")
				st.ok++
				st.rows += len(rec.Holders)
				continue
			}
		}
		classify(ctx, db, st, err, "holders", ticker, period)
	}
}

func runComposition(ctx context.Context, db *pgxpool.Pool, ex *Exodus, rs *runStats, ticker string, opts SnapshotOptions) {
	st := rs.get("composition")
	const key = "all"
	if shouldSkip(ctx, db, "composition", ticker, key, opts.Force, opts.MaxAgeHours) {
		st.skipped++
		return
	}
	path := fmt.Sprintf("/insider/shareholding/composition/companies/%s?period_start=%s&period_end=%s&view=SHAREHOLDERS_COMPOSITION_VIEW_ALL",
		strings.ToUpper(ticker), DefaultPeriodStart, time.Now().Format("2006-01-02"))
	payload, err := ex.get(path)
	if err != nil {
		classify(ctx, db, st, err, "composition", ticker, key)
		return
	}
	parsed, err := parseCompositionPayload(payload, ticker)
	if err != nil {
		classify(ctx, db, st, err, "composition", ticker, key)
		return
	}
	var notes *string
	if len(parsed.SkippedPeriods) > 0 {
		var parts []string
		for _, s := range parsed.SkippedPeriods {
			parts = append(parts, fmt.Sprintf("%s: %s", s.ReportDate, s.Reason))
		}
		n := strings.Join(parts, "; ")
		notes = &n
	}
	rows := 0
	for _, e := range parsed.Periods {
		rows += len(e.Items)
	}
	if opts.DryRun {
		st.ok++
		st.rows += rows
		return
	}
	if _, err = ingestComposition(ctx, db, parsed, notes); err != nil {
		classify(ctx, db, st, err, "composition", ticker, key)
		return
	}
	status := "ok"
	if len(parsed.SkippedPeriods) > 0 {
		status = "partial"
	}
	setBackfillState(ctx, db, "composition", ticker, key, status, "")
	st.ok++
	st.rows += rows
}

func runChart(ctx context.Context, db *pgxpool.Pool, ex *Exodus, rs *runStats, ticker string, opts SnapshotOptions) {
	st := rs.get("chart")
	year := opts.ValueYear
	if year == 0 {
		year = 12
	}
	key := strconv.Itoa(year)
	if shouldSkip(ctx, db, "chart", ticker, key, opts.Force, opts.MaxAgeHours) {
		st.skipped++
		return
	}
	payload, err := ex.chart(strings.ToUpper(ticker), year)
	if err != nil {
		classify(ctx, db, st, err, "chart", ticker, key)
		return
	}
	parsed, err := parseChartPayload(payload, ticker, year)
	if err != nil {
		classify(ctx, db, st, err, "chart", ticker, key)
		return
	}
	if opts.DryRun {
		st.ok++
		st.rows += len(parsed.Points)
		return
	}
	if _, err = ingestChart(ctx, db, parsed); err != nil {
		classify(ctx, db, st, err, "chart", ticker, key)
		return
	}
	setBackfillState(ctx, db, "chart", ticker, key, "ok", "")
	st.ok++
	st.rows += len(parsed.Points)
}

func runUBO(ctx context.Context, db *pgxpool.Pool, ex *Exodus, rs *runStats, ticker string, opts SnapshotOptions, hasCompany bool) {
	st := rs.get("ubo")
	const key = "latest"
	if shouldSkip(ctx, db, "ubo", ticker, key, opts.Force, opts.MaxAgeHours) {
		st.skipped++
		return
	}
	if !hasCompany {
		classify(ctx, db, st, errors.New("emiten tidak terdaftar / delisted"), "ubo", ticker, key)
		return
	}
	payload, err := ex.get("/insider/shareholding/ubo/companies/" + strings.ToUpper(ticker))
	if err != nil {
		classify(ctx, db, st, err, "ubo", ticker, key)
		return
	}
	parsed, err := parseUBOPayload(payload, ticker)
	if err != nil {
		classify(ctx, db, st, err, "ubo", ticker, key)
		return
	}
	if opts.DryRun {
		st.ok++
		st.rows += len(parsed.Owners)
		return
	}
	if _, err = ingestUBO(ctx, db, parsed); err != nil {
		classify(ctx, db, st, err, "ubo", ticker, key)
		return
	}
	setBackfillState(ctx, db, "ubo", ticker, key, "ok", "")
	st.ok++
	st.rows += len(parsed.Owners)
}

func hasFamily(fams []string, name string) bool {
	for _, f := range fams {
		if f == name || f == "all" || f == "*" {
			return true
		}
	}
	return false
}

// RunExodus runs the snapshots family (company_meta, holders, composition,
// chart, ubo) over the resolved universe and periods.
func RunExodus(ctx context.Context, db *pgxpool.Pool, opts SnapshotOptions) error {
	if opts.ValueYear == 0 {
		opts.ValueYear = 12
	}
	ex, err := NewExodus(ctx, opts.RateLimit)
	if err != nil {
		return err
	}
	defer ex.Close()
	universe := opts.Tickers
	if len(universe) == 0 {
		universe = resolveUniverse(ctx, db, opts.Universe, opts.Limit)
	}
	if len(universe) == 0 {
		return errors.New("Tidak ada ticker yang dipilih")
	}
	log.Printf("[EXODUS] universe=%d periods=%v families=%v force=%v max_age=%.1f dry_run=%v",
		len(universe), opts.Periods, opts.Families, opts.Force, opts.MaxAgeHours, opts.DryRun)
	rs := newRunStats()
	process := func(ticker string) {
		hasCompany := false
		if hasFamily(opts.Families, "company_meta") || hasFamily(opts.Families, "holders") {
			id, ok := ensureCompanyMeta(ctx, db, ex, rs, ticker, opts, hasFamily(opts.Families, "company_meta"))
			hasCompany = ok
			if hasFamily(opts.Families, "holders") {
				if ok {
					runHolders(ctx, db, ex, rs, ticker, id, opts.Periods, opts)
				} else {
					st := rs.get("holders")
					for _, period := range opts.Periods {
						classify(ctx, db, st, errors.New("company_id tidak tersedia (emiten tidak terdaftar / delisted)"), "holders", ticker, period)
					}
				}
			}
		}
		if hasFamily(opts.Families, "composition") {
			runComposition(ctx, db, ex, rs, ticker, opts)
		}
		if hasFamily(opts.Families, "chart") {
			runChart(ctx, db, ex, rs, ticker, opts)
		}
		if hasFamily(opts.Families, "ubo") {
			if !hasCompany {
				// Python's _process_ticker only populates `company` when
				// company_meta or holders is requested; ubo otherwise no_data.
				if hasFamily(opts.Families, "company_meta") || hasFamily(opts.Families, "holders") {
					hasCompany = false
				}
			}
			runUBO(ctx, db, ex, rs, ticker, opts, hasCompany)
		}
	}
	for i, t := range universe {
		process(t)
		if (i+1)%10 == 0 || i+1 == len(universe) {
			log.Printf("[EXODUS] progress %d/%d", i+1, len(universe))
		}
	}
	if opts.Heal && !opts.DryRun && opts.Universe != "failed" && opts.Universe != "retry" {
		// one retry for tickers that ended in failed state during this universe
		inUniverse := map[string]bool{}
		for _, t := range universe {
			inUniverse[t] = true
		}
		rows, err := db.Query(ctx, `SELECT DISTINCT ticker FROM ownership_staging.backfill_state WHERE status='failed'`)
		if err == nil {
			var targets []string
			for rows.Next() {
				var t string
				if rows.Scan(&t) == nil && inUniverse[strings.ToUpper(t)] {
					targets = append(targets, t)
				}
			}
			rows.Close()
			if len(targets) > 0 {
				log.Printf("[EXODUS] auto-heal %d tickers", len(targets))
				for _, t := range targets {
					process(t)
				}
			}
		}
	}
	rs.print()
	failedTotal := 0
	for _, s := range rs.byFamily {
		failedTotal += s.failed
	}
	if failedTotal > 0 {
		return fmt.Errorf("exodus finished with %d failed entries", failedTotal)
	}
	return nil
}
