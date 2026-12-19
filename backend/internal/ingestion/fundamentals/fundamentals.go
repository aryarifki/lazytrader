// Package fundamentals ports SMtracker backfill_fundamentals.py: IDX financial
// ratios (PER/PBV/DER/ROE/ROA/EPS), corporate actions, and company details
// (shareholders + board) into LazyTrader tables, idempotently.
package fundamentals

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aryarifki/lazytrader/backend/internal/ingestion/idx"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Options mirrors the Python CLI flags.
type Options struct {
	Details      bool
	Ratios       bool
	Actions      bool
	OnlyMissing  bool
	Years        []int
	Quarters     []int
	AllQuarters  bool
	DryRun       bool
	LimitTickers int
}

// Report summarizes one fundamentals run.
type Report struct {
	RatiosRows       int            `json:"ratios_rows"`
	RatioYears       []string       `json:"ratio_years"`
	ActionsRows      int            `json:"actions_rows"`
	DetailsOK        int            `json:"details_ok"`
	DetailsFailed    int            `json:"details_failed"`
	ShareholdersRows int            `json:"shareholders_rows"`
	BoardRows        int            `json:"board_rows"`
	Errors           map[string]int `json:"errors,omitempty"`
	DurationMS       int64          `json:"duration_ms"`
	DryRun           bool           `json:"dry_run"`
}

func mapToValues(m map[string]string) url.Values {
	v := url.Values{}
	for k, val := range m {
		v.Set(k, val)
	}
	return v
}

var caTypes = []string{
	"tanpaHmetd", "hmetd", "stockSplit", "reverseStock", "sahamBonus",
	"dividenSaham", "BuybackSaham", "PrivatePlacement", "ipo", "waran",
	"gabungUsaha", "kurangModal", "konversiSaham",
}

func num(v any) *float64 {
	switch x := v.(type) {
	case nil:
		return nil
	case json.Number:
		f, err := x.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil
		}
		return &f
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil
		}
		return &x
	case string:
		s := strings.TrimSpace(strings.ReplaceAll(x, ",", ""))
		if s == "" || s == "-" {
			return nil
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil
		}
		return &f
	}
	return nil
}

func str(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func boolean(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(strings.TrimSpace(x), "true") || strings.TrimSpace(x) == "1"
	case json.Number:
		f, _ := x.Float64()
		return f != 0
	case float64:
		return x != 0
	}
	return false
}

func parseIDXDate(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if i := strings.Index(s, "T"); i > 0 {
		s = s[:i]
	}
	for _, layout := range []string{"2006-01-02", "02/01/2006", "2/1/2006", "02-Jan-2006", "2006/01/02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// Run executes the requested fundamentals steps.
func Run(ctx context.Context, db *pgxpool.Pool, client *idx.Client, opt Options) (Report, error) {
	started := time.Now()
	rep := Report{DryRun: opt.DryRun, Errors: map[string]int{}}
	if !opt.Details && !opt.Ratios && !opt.Actions {
		opt.Details, opt.Ratios, opt.Actions = true, true, true
	}
	if opt.Ratios {
		years := opt.Years
		if len(years) == 0 {
			years = []int{time.Now().Year()}
		}
		quarters := opt.Quarters
		if opt.AllQuarters {
			quarters = []int{1, 2, 3, 4}
		} else if len(quarters) == 0 {
			quarters = []int{4}
		}
		for _, y := range years {
			for _, q := range quarters {
				n, err := ingestRatios(ctx, db, client, y, q, opt.DryRun)
				if err != nil {
					return rep, fmt.Errorf("ratios %d Q%d: %w", y, q, err)
				}
				rep.RatiosRows += n
				rep.RatioYears = append(rep.RatioYears, fmt.Sprintf("%dQ%d", y, q))
			}
		}
	}
	if opt.Actions {
		n, err := ingestActions(ctx, db, client, opt.DryRun)
		if err != nil {
			return rep, fmt.Errorf("corporate actions: %w", err)
		}
		rep.ActionsRows = n
	}
	if opt.Details {
		ok, fail, sh, br, err := ingestDetails(ctx, db, client, opt.OnlyMissing, opt.LimitTickers, opt.DryRun)
		if err != nil {
			return rep, fmt.Errorf("company details: %w", err)
		}
		rep.DetailsOK, rep.DetailsFailed = ok, fail
		rep.ShareholdersRows, rep.BoardRows = sh, br
	}
	rep.DurationMS = time.Since(started).Milliseconds()
	return rep, nil
}

func ingestRatios(ctx context.Context, db *pgxpool.Pool, client *idx.Client, year, quarter int, dryRun bool) (int, error) {
	type ratioRow struct {
		Code string
		Per  *float64
		Pbv  *float64
		Roe  *float64
		Roa  *float64
		Der  *float64
		Eps  *float64
	}
	var rows []ratioRow
	for page := 1; page <= 200; page++ {
		out, err := client.FetchJSON(ctx, "/DigitalStatistic/GetApiDataPaginated", mapToValues(map[string]string{
			"urlName": "LINK_FINANCIAL_DATA_RATIO", "periodQuarter": strconv.Itoa(quarter),
			"periodYear": strconv.Itoa(year), "type": "yearly", "isPrint": "False",
			"cumulative": "false", "pageSize": "100", "pageNumber": strconv.Itoa(page),
		}))
		if err != nil {
			return 0, err
		}
		data, _ := out["data"].([]any)
		if len(data) == 0 {
			break
		}
		for _, item := range data {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			code := strings.ToUpper(str(m["code"]))
			if code == "" {
				continue
			}
			rows = append(rows, ratioRow{
				Code: code,
				Per:  num(m["per"]),
				// IDX returns priceBV / deRatio; the legacy Python script left
				// pbv/der NULL because it looked for lowercase pbv/der keys.
				Pbv: num(m["priceBV"]),
				Roe: num(m["roe"]),
				Roa: num(m["roa"]),
				Der: num(m["deRatio"]),
				Eps: num(m["eps"]),
			})
		}
		time.Sleep(time.Second)
	}
	if len(rows) == 0 || dryRun {
		return len(rows), nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	for _, r := range rows {
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.financial_ratios (code, year, quarter, per, pbv, roe, roa, der, eps)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
			ON CONFLICT (code, year, quarter) DO UPDATE SET
				per = EXCLUDED.per, pbv = EXCLUDED.pbv, roe = EXCLUDED.roe,
				roa = EXCLUDED.roa, der = EXCLUDED.der, eps = EXCLUDED.eps`,
			r.Code, year, quarter, r.Per, r.Pbv, r.Roe, r.Roa, r.Der, r.Eps); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(rows), nil
}

func ingestActions(ctx context.Context, db *pgxpool.Pool, client *idx.Client, dryRun bool) (int, error) {
	type caRow struct {
		Date time.Time
		Code string
		Type string
		Desc string
	}
	seen := map[string]caRow{}
	for _, caType := range caTypes {
		out, err := client.FetchJSON(ctx, "/ListingActivity/GetIssuedHistory", mapToValues(map[string]string{
			"caType": caType, "dateFrom": "", "dateTo": "", "start": "0", "length": "9999",
		}))
		if err != nil {
			return 0, fmt.Errorf("%s: %w", caType, err)
		}
		if data, ok := out["data"].([]any); ok {
			for _, item := range data {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				code := strings.ToUpper(str(m["KodeEmiten"]))
				dt, ok := parseIDXDate(str(m["TanggalPencatatan"]))
				if code == "" || !ok {
					continue
				}
				key := dt.Format("2006-01-02") + "|" + code + "|" + caType
				seen[key] = caRow{Date: dt, Code: code, Type: caType, Desc: str(m["JenisTindakan"])}
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	rows := make([]caRow, 0, len(seen))
	for _, r := range seen {
		rows = append(rows, r)
	}
	sort.Slice(rows, func(i, j int) bool {
		if !rows[i].Date.Equal(rows[j].Date) {
			return rows[i].Date.Before(rows[j].Date)
		}
		if rows[i].Code != rows[j].Code {
			return rows[i].Code < rows[j].Code
		}
		return rows[i].Type < rows[j].Type
	})
	if dryRun || len(rows) == 0 {
		return len(rows), nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	for _, r := range rows {
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.corporate_actions (date, ticker, ca_type, description)
			VALUES ($1,$2,$3,$4)
			ON CONFLICT (date, ticker, ca_type) DO UPDATE SET description = EXCLUDED.description`,
			r.Date, r.Code, r.Type, r.Desc); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(rows), nil
}

func ingestDetails(ctx context.Context, db *pgxpool.Pool, client *idx.Client, onlyMissing bool, limit int, dryRun bool) (okCount, failCount, shRows, boardRows int, err error) {
	rows, qerr := db.Query(ctx, `SELECT ticker FROM public.tickers WHERE is_active IS TRUE OR is_active IS NULL ORDER BY ticker`)
	if qerr != nil {
		return 0, 0, 0, 0, qerr
	}
	var tickers []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			rows.Close()
			return 0, 0, 0, 0, err
		}
		tickers = append(tickers, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, 0, 0, err
	}
	if onlyMissing {
		have := map[string]struct{}{}
		hr, err := db.Query(ctx, `SELECT DISTINCT ticker FROM public.company_shareholders`)
		if err != nil {
			return 0, 0, 0, 0, err
		}
		for hr.Next() {
			var t string
			if hr.Scan(&t) == nil {
				have[t] = struct{}{}
			}
		}
		hr.Close()
		var filtered []string
		for _, t := range tickers {
			if _, ok := have[t]; !ok {
				filtered = append(filtered, t)
			}
		}
		tickers = filtered
	}
	if limit > 0 && len(tickers) > limit {
		tickers = tickers[:limit]
	}
	for _, tk := range tickers {
		out, ferr := client.FetchJSON(ctx, "/ListedCompany/GetCompanyProfilesDetail", mapToValues(map[string]string{
			"KodeEmiten": tk, "language": "id-id",
		}))
		if ferr != nil {
			failCount++
			continue
		}
		profile := map[string]any{}
		if arr, ok := out["Profiles"].([]any); ok && len(arr) > 0 {
			if m, ok := arr[0].(map[string]any); ok {
				profile = m
			}
		}
		pick := func(keys ...string) []any {
			for _, anchor := range []map[string]any{out, profile} {
				for _, k := range keys {
					if arr, ok := anchor[k].([]any); ok && len(arr) > 0 {
						return arr
					}
				}
			}
			return nil
		}
		shMap := map[string]struct {
			pct  float64
			ctrl bool
		}{}
		for _, item := range pick("PemegangSaham") {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			name := str(m["Nama"])
			if name == "" {
				continue
			}
			pct := 0.0
			if v := num(m["Persentase"]); v != nil {
				pct = *v
			}
			cur := shMap[name]
			cur.pct += pct
			cur.ctrl = cur.ctrl || boolean(m["Pengendali"])
			shMap[name] = cur
		}
		type boardRow struct{ name, role, title string }
		var boards []boardRow
		seenBoard := map[string]struct{}{}
		addBoard := func(items []any, role string) {
			for _, item := range items {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				name := str(m["Nama"])
				if name == "" {
					continue
				}
				title := str(m["Jabatan"])
				key := name + "|" + role + "|" + title
				if _, dup := seenBoard[key]; dup {
					continue
				}
				seenBoard[key] = struct{}{}
				boards = append(boards, boardRow{name, role, title})
			}
		}
		addBoard(pick("Direktur", "Direksi"), "Director")
		addBoard(pick("Komisaris", "DewanKomisaris"), "Commissioner")

		linked := len(shMap) > 0 || len(boards) > 0 || len(profile) > 0
		if !linked {
			failCount++
			continue
		}
		okCount++
		shRows += len(shMap)
		boardRows += len(boards)
		if dryRun {
			continue
		}
		tx, err := db.Begin(ctx)
		if err != nil {
			return okCount, failCount, shRows, boardRows, err
		}
		for name, v := range shMap {
			_, err = tx.Exec(ctx, `
				INSERT INTO public.company_shareholders (ticker, name, pct, is_controlling)
				VALUES ($1,$2,$3,$4)
				ON CONFLICT (ticker, name) DO UPDATE SET pct = EXCLUDED.pct, is_controlling = EXCLUDED.is_controlling`,
				tk, name, v.pct, v.ctrl)
			if err != nil {
				tx.Rollback(ctx)
				return okCount, failCount, shRows, boardRows, err
			}
		}
		for _, b := range boards {
			_, err = tx.Exec(ctx, `
				INSERT INTO public.company_board (ticker, name, role, title)
				VALUES ($1,$2,$3,$4)
				ON CONFLICT (ticker, name, role, title) DO UPDATE SET title = EXCLUDED.title`,
				tk, b.name, b.role, b.title)
			if err != nil {
				tx.Rollback(ctx)
				return okCount, failCount, shRows, boardRows, err
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return okCount, failCount, shRows, boardRows, err
		}
	}
	return okCount, failCount, shRows, boardRows, nil
}
