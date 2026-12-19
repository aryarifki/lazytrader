package monthly

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const kseiUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"

var httpClient = &http.Client{Timeout: 45 * time.Second}

func latin1ToUTF8(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b))
	for _, c := range b {
		sb.WriteRune(rune(c))
	}
	return sb.String()
}

func splitPythonLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	// Python splitlines does not add a trailing empty element for trailing newline.
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func kseiGet(ctx context.Context, url, accept string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", kseiUA)
	if accept == "" {
		accept = "*/*"
	}
	req.Header.Set("Accept", accept)
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		resp, err := httpClient.Do(req)
		if err != nil {
			lastErr = err
			time.Sleep(time.Duration(attempt+1) * 2 * time.Second)
			continue
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 128<<20))
		resp.Body.Close()
		if rerr != nil {
			lastErr = rerr
			continue
		}
		if resp.StatusCode == http.StatusOK {
			return body, nil
		}
		lastErr = fmt.Errorf("HTTP %d on %s", resp.StatusCode, url)
		time.Sleep(time.Duration(attempt+1) * 2 * time.Second)
	}
	return nil, lastErr
}

type catalogItem struct {
	Date     string
	HasDate  bool
	Name     string
	URL      string
	Filename string
}

func parseCatalog(body []byte) ([]catalogItem, error) {
	var root map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil {
		return nil, err
	}
	var out []catalogItem
	for _, rawItem := range asList(root["data"]) {
		item := asMap(rawItem)
		if item == nil {
			continue
		}
		dt := parseKSEIDateStr(item["date"])
		dateLabels := asList(item["pdf_id"])
		for _, rawPdf := range dateLabels {
			pdf := asMap(rawPdf)
			if pdf == nil {
				continue
			}
			fileURL := scalarString(pdf["url"])
			if fileURL == "" {
				continue
			}
			filename := scalarString(pdf["filename"])
			if filename == "" {
				parts := strings.Split(fileURL, "/")
				filename = parts[len(parts)-1]
			}
			ci := catalogItem{
				Date:     dt,
				HasDate:  dt != "",
				Name:     scalarString(item["name"]),
				URL:      fileURL,
				Filename: filename,
			}
			if !ci.HasDate {
				if d := parseKSEIDateStr(filename); d != "" {
					ci.Date, ci.HasDate = d, true
				} else if d := parseKSEIDateStr(fileURL); d != "" {
					ci.Date, ci.HasDate = d, true
				}
			}
			out = append(out, ci)
		}
	}
	return out, nil
}

func fallbackCatalog(periods []string, kind string) []catalogItem {
	var dates []string
	if len(periods) == 0 {
		dates = []string{"2026-09-30", "2026-08-31", "2026-07-31"}
	} else {
		dates = periods
	}
	out := make([]catalogItem, 0, len(dates))
	for _, ds := range dates {
		t, err := time.Parse("2006-01-02", ds)
		if err != nil {
			continue
		}
		fmtDate := t.Format("20060102")
		var url, filename, name string
		if kind == "balancepos" {
			url = "https://www.ksei.co.id/storage/Download/BalanceposEfek" + fmtDate + ".zip"
			filename = "BalanceposEfek" + fmtDate + ".zip"
			name = "Kepemilikan Efek " + t.Format("02 January 2006")
		} else {
			url = "https://www.ksei.co.id/storage/Download/StatisEfek" + fmtDate + ".txt.zip"
			filename = "StatisEfek" + fmtDate + ".txt.zip"
			name = "Master File Efek " + t.Format("02 January 2006")
		}
		out = append(out, catalogItem{Date: ds, HasDate: true, Name: name, URL: url, Filename: filename})
	}
	return out
}

func fetchKseiCatalog(ctx context.Context, kind string, periods []string) ([]catalogItem, error) {
	endpoint := "https://www.ksei.co.id/api/securities_ownerships?locale=id"
	if kind == "statis" {
		endpoint = "https://www.ksei.co.id/api/static_stocks?locale=id"
	}
	body, err := kseiGet(ctx, endpoint, "application/json")
	if err == nil {
		items, perr := parseCatalog(body)
		if perr == nil {
			return items, nil
		}
		err = perr
	}
	_ = err
	return fallbackCatalog(periods, kind), nil
}

type balanceposRecord struct {
	Ticker, SecType                                       string
	SecNum                                                int64
	Price                                                 *string
	LocalIs, LocalCp, LocalPf, LocalIb                    int64
	LocalId, LocalMf, LocalSc, LocalFd, LocalOt           int64
	LocalTotal                                            int64
	ForeignIs, ForeignCp, ForeignPf, ForeignIb            int64
	ForeignId, ForeignMf, ForeignSc, ForeignFd, ForeignOt int64
	ForeignTotal                                          int64
	TotalScriptless                                       int64
	PctScriptless, PctAsing, PctRitel                     string
}

func atoiKsei(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("angka KSEI tidak valid %q: %w", s, err)
	}
	return n, nil
}

func readZipFirst(data []byte) (string, []byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", nil, err
	}
	if len(zr.File) == 0 {
		return "", nil, errors.New("ZIP file is empty")
	}
	f := zr.File[0]
	rc, err := f.Open()
	if err != nil {
		return "", nil, err
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, 256<<20))
	if err != nil {
		return "", nil, err
	}
	return f.Name, raw, nil
}

func parseBalanceposZip(data []byte, fallbackDate string) (string, []balanceposRecord, error) {
	filename, raw, err := readZipFirst(data)
	if err != nil {
		return "", nil, err
	}
	lines := splitPythonLines(latin1ToUTF8(raw))
	if len(lines) <= 1 {
		return "", nil, errors.New("Balancepos text content has no data rows")
	}
	periodDate := ""
	var records []balanceposRecord
	for _, line := range lines[1:] {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 25 {
			continue
		}
		if periodDate == "" {
			periodDate = parseKSEIDateStr(strings.TrimSpace(parts[0]))
		}
		ticker := strings.ToUpper(strings.TrimSpace(parts[1]))
		secType := strings.ToUpper(strings.TrimSpace(parts[2]))
		if secType != "EQUITY" {
			continue
		}
		vals := make([]int64, 0, 21)
		for _, idx := range []int{3, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24} {
			n, err := atoiKsei(parts[idx])
			if err != nil {
				return "", nil, err
			}
			vals = append(vals, n)
		}
		rawPrice := strings.TrimSpace(parts[4])
		var price *string
		if rawPrice != "" && rawPrice != "-" {
			p := strings.TrimSpace(strings.ReplaceAll(rawPrice, ",", ""))
			price = &p
		}
		r := balanceposRecord{
			Ticker: ticker, SecType: secType, SecNum: vals[0], Price: price,
			LocalIs: vals[1], LocalCp: vals[2], LocalPf: vals[3], LocalIb: vals[4],
			LocalId: vals[5], LocalMf: vals[6], LocalSc: vals[7], LocalFd: vals[8],
			LocalOt: vals[9], LocalTotal: vals[10],
			ForeignIs: vals[11], ForeignCp: vals[12], ForeignPf: vals[13], ForeignIb: vals[14],
			ForeignId: vals[15], ForeignMf: vals[16], ForeignSc: vals[17], ForeignFd: vals[18],
			ForeignOt: vals[19], ForeignTotal: vals[20],
		}
		r.TotalScriptless = r.LocalTotal + r.ForeignTotal
		if r.SecNum > 0 {
			r.PctScriptless = ratio4(r.TotalScriptless*100, r.SecNum)
		} else {
			r.PctScriptless = "0.0000"
		}
		if r.TotalScriptless > 0 {
			r.PctAsing = ratio4(r.ForeignTotal*100, r.TotalScriptless)
			r.PctRitel = ratio4(r.LocalId*100, r.TotalScriptless)
		} else {
			r.PctAsing = "0.0000"
			r.PctRitel = "0.0000"
		}
		records = append(records, r)
	}
	resolved := periodDate
	if resolved == "" {
		resolved = fallbackDate
	}
	if resolved == "" {
		resolved = parseKSEIDateStr(filename)
	}
	if resolved == "" {
		return "", nil, errors.New("Could not resolve period date from Balancepos archive")
	}
	return resolved, records, nil
}

type statisRecord struct {
	Ticker, SecType        string
	Description, IsinCode  *string
	IssuerName, Status     *string
	ListingDate            *string
	NominalValue, NumOfSec *string
	TotalScripless         *string
	LocalPct, ForeignPct   *string
	Sector                 *string
	ClosingPrice           *string
}

func parseStatisZip(data []byte, fallbackDate string) (string, []statisRecord, error) {
	filename, raw, err := readZipFirst(data)
	if err != nil {
		return "", nil, err
	}
	lines := splitPythonLines(latin1ToUTF8(raw))
	if len(lines) <= 1 {
		return "", nil, errors.New("StatisEfek text content has no data rows")
	}
	periodDate := ""
	var records []statisRecord
	for _, line := range lines[1:] {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 28 {
			continue
		}
		if periodDate == "" {
			periodDate = parseKSEIDateStr(strings.TrimSpace(parts[0]))
		}
		ticker := strings.ToUpper(strings.TrimSpace(parts[1]))
		secType := strings.ToUpper(strings.TrimSpace(parts[3]))
		if secType != "EQUITY" {
			continue
		}
		orNilTrim := func(i int) *string {
			s := strings.TrimSpace(parts[i])
			if s == "" {
				return nil
			}
			return &s
		}
		var listing *string
		if d := parseKSEIDateStr(strings.TrimSpace(parts[8])); d != "" {
			listing = &d
		}
		decAt := func(i int) *string {
			return decStr(strings.TrimSpace(parts[i]))
		}
		records = append(records, statisRecord{
			Ticker: ticker, Description: orNilTrim(2), SecType: secType,
			IsinCode: orNilTrim(4), IssuerName: orNilTrim(5), Status: orNilTrim(6),
			ListingDate: listing, NominalValue: decAt(18), NumOfSec: decAt(19),
			TotalScripless: decAt(22), LocalPct: decAt(23), ForeignPct: decAt(24),
			Sector: orNilTrim(26), ClosingPrice: decAt(27),
		})
	}
	resolved := periodDate
	if resolved == "" {
		resolved = fallbackDate
	}
	if resolved == "" {
		resolved = parseKSEIDateStr(filename)
	}
	if resolved == "" {
		return "", nil, errors.New("Could not resolve period date from StatisEfek archive")
	}
	return resolved, records, nil
}

func ensureRunRow(ctx context.Context, db *pgxpool.Pool, bid, source, family string, tickers, periods, holders, rows int, notes string) error {
	_, err := db.Exec(ctx, `INSERT INTO ownership_staging.ingest_runs
		(batch_id, source, started_at, tickers, periods, holders, status, notes, family, rows_written)
		VALUES ($1::uuid,$2,now(),$3,$4,$5,'running',$6,$7,$8)
		ON CONFLICT (batch_id) DO NOTHING`,
		bid, source, tickers, periods, holders, notes, family, rows)
	return err
}

func finishRunSimple(ctx context.Context, db *pgxpool.Pool, bid string) error {
	_, err := db.Exec(ctx, `UPDATE ownership_staging.ingest_runs SET status='finished', finished_at=now() WHERE batch_id=$1::uuid`, bid)
	return err
}

func ingestKseiBalancepos(ctx context.Context, db *pgxpool.Pool, periodDate string, items []balanceposRecord, sourceURL string) (string, error) {
	bid := newUUID()
	now := time.Now().UTC()
	if err := ensureRunRow(ctx, db, bid, "ksei_balancepos", "ksei_balancepos", len(items), 1, len(items), len(items),
		"KSEI Balancepos for "+periodDate); err != nil {
		return "", err
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return bid, err
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `INSERT INTO ownership_staging.ksei_balancepos_periods
		(period_date, total_emitens, source_url, batch_id, fetched_at, ingested_at)
		VALUES ($1::date,$2,$3,$4::uuid,$5,now())
		ON CONFLICT (period_date) DO UPDATE SET
			total_emitens=EXCLUDED.total_emitens, source_url=EXCLUDED.source_url,
			batch_id=EXCLUDED.batch_id, fetched_at=EXCLUDED.fetched_at, ingested_at=now()`,
		periodDate, len(items), sourceURL, bid, now)
	if err != nil {
		return bid, err
	}
	const sql = `INSERT INTO ownership_staging.ksei_balancepos_items (
		period_date, ticker, sec_type, sec_num, price,
		local_is, local_cp, local_pf, local_ib, local_id,
		local_mf, local_sc, local_fd, local_ot, local_total,
		foreign_is, foreign_cp, foreign_pf, foreign_ib, foreign_id,
		foreign_mf, foreign_sc, foreign_fd, foreign_ot, foreign_total,
		total_scriptless, pct_scriptless, pct_asing, pct_ritel,
		source, batch_id, fetched_at, ingested_at)
		VALUES ($1::date,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,
			$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29,$30,$31::uuid,$32,now())
		ON CONFLICT (period_date, ticker) DO UPDATE SET
			sec_type=EXCLUDED.sec_type, sec_num=EXCLUDED.sec_num, price=EXCLUDED.price,
			local_is=EXCLUDED.local_is, local_cp=EXCLUDED.local_cp, local_pf=EXCLUDED.local_pf,
			local_ib=EXCLUDED.local_ib, local_id=EXCLUDED.local_id, local_mf=EXCLUDED.local_mf,
			local_sc=EXCLUDED.local_sc, local_fd=EXCLUDED.local_fd, local_ot=EXCLUDED.local_ot,
			local_total=EXCLUDED.local_total, foreign_is=EXCLUDED.foreign_is, foreign_cp=EXCLUDED.foreign_cp,
			foreign_pf=EXCLUDED.foreign_pf, foreign_ib=EXCLUDED.foreign_ib, foreign_id=EXCLUDED.foreign_id,
			foreign_mf=EXCLUDED.foreign_mf, foreign_sc=EXCLUDED.foreign_sc, foreign_fd=EXCLUDED.foreign_fd,
			foreign_ot=EXCLUDED.foreign_ot, foreign_total=EXCLUDED.foreign_total,
			total_scriptless=EXCLUDED.total_scriptless, pct_scriptless=EXCLUDED.pct_scriptless,
			pct_asing=EXCLUDED.pct_asing, pct_ritel=EXCLUDED.pct_ritel,
			batch_id=EXCLUDED.batch_id, fetched_at=EXCLUDED.fetched_at, ingested_at=now()`
	batch := &pgx.Batch{}
	for _, it := range items {
		batch.Queue(sql, periodDate, it.Ticker, it.SecType, it.SecNum, nz(it.Price),
			it.LocalIs, it.LocalCp, it.LocalPf, it.LocalIb, it.LocalId,
			it.LocalMf, it.LocalSc, it.LocalFd, it.LocalOt, it.LocalTotal,
			it.ForeignIs, it.ForeignCp, it.ForeignPf, it.ForeignIb, it.ForeignId,
			it.ForeignMf, it.ForeignSc, it.ForeignFd, it.ForeignOt, it.ForeignTotal,
			it.TotalScriptless, it.PctScriptless, it.PctAsing, it.PctRitel,
			"ksei_balancepos", bid, now)
	}
	br := tx.SendBatch(ctx, batch)
	for i := 0; i < batch.Len(); i++ {
		if _, err = br.Exec(); err != nil {
			_ = br.Close()
			return bid, err
		}
	}
	if err = br.Close(); err != nil {
		return bid, err
	}
	if err = tx.Commit(ctx); err != nil {
		return bid, err
	}
	if err = finishRunSimple(ctx, db, bid); err != nil {
		return bid, err
	}
	return bid, nil
}

func ingestKseiStatis(ctx context.Context, db *pgxpool.Pool, periodDate string, items []statisRecord, sourceURL string) (string, error) {
	bid := newUUID()
	now := time.Now().UTC()
	if err := ensureRunRow(ctx, db, bid, "ksei_statis", "ksei_statis", len(items), 1, len(items), len(items),
		"KSEI Statis for "+periodDate); err != nil {
		return "", err
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return bid, err
	}
	defer tx.Rollback(ctx)
	const sql = `INSERT INTO ownership_staging.ksei_statis_items (
		period_date, ticker, description, sec_type, isin_code,
		issuer_name, status, listing_date, nominal_value, num_of_sec,
		total_scripless, local_pct, foreign_pct, sector, closing_price,
		source, batch_id, fetched_at, ingested_at)
		VALUES ($1::date,$2,$3,$4,$5,$6,$7,$8::date,$9,$10,$11,$12,$13,$14,$15,$16,$17::uuid,$18,now())
		ON CONFLICT (period_date, ticker) DO UPDATE SET
			description=EXCLUDED.description, sec_type=EXCLUDED.sec_type, isin_code=EXCLUDED.isin_code,
			issuer_name=EXCLUDED.issuer_name, status=EXCLUDED.status, listing_date=EXCLUDED.listing_date,
			nominal_value=EXCLUDED.nominal_value, num_of_sec=EXCLUDED.num_of_sec,
			total_scripless=EXCLUDED.total_scripless, local_pct=EXCLUDED.local_pct,
			foreign_pct=EXCLUDED.foreign_pct, sector=EXCLUDED.sector,
			closing_price=EXCLUDED.closing_price, batch_id=EXCLUDED.batch_id,
			fetched_at=EXCLUDED.fetched_at, ingested_at=now()`
	batch := &pgx.Batch{}
	for _, it := range items {
		batch.Queue(sql, periodDate, it.Ticker, nz(it.Description), it.SecType, nz(it.IsinCode),
			nz(it.IssuerName), nz(it.Status), nz(it.ListingDate), nz(it.NominalValue), nz(it.NumOfSec),
			nz(it.TotalScripless), nz(it.LocalPct), nz(it.ForeignPct), nz(it.Sector), nz(it.ClosingPrice),
			"ksei_statis", bid, now)
	}
	br := tx.SendBatch(ctx, batch)
	for i := 0; i < batch.Len(); i++ {
		if _, err = br.Exec(); err != nil {
			_ = br.Close()
			return bid, err
		}
	}
	if err = br.Close(); err != nil {
		return bid, err
	}
	if err = tx.Commit(ctx); err != nil {
		return bid, err
	}
	if err = finishRunSimple(ctx, db, bid); err != nil {
		return bid, err
	}
	return bid, nil
}

// ---- Overbooking ----

var kseiOverbookingMetrics = []string{"value", "volume", "frequency", "cnf", "sectrs", "bts"}

var indonesianMonthMap = map[string]int{
	"januari": 1, "january": 1, "jan": 1,
	"februari": 2, "february": 2, "feb": 2,
	"maret": 3, "march": 3, "mar": 3,
	"april": 4, "apr": 4,
	"mei": 5, "may": 5,
	"juni": 6, "june": 6, "jun": 6,
	"juli": 7, "july": 7, "jul": 7,
	"agustus": 8, "august": 8, "aug": 8, "agt": 8,
	"september": 9, "sep": 9, "sept": 9,
	"oktober": 10, "october": 10, "okt": 10, "oct": 10,
	"november": 11, "nov": 11,
	"desember": 12, "december": 12, "des": 12, "dec": 12,
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

var labelSplitRe = regexp.MustCompile(`[\s\-_/]+`)

func parseKSEIDateLabel(val string) string {
	val = strings.TrimSpace(val)
	if val == "" || val == "-" {
		return ""
	}
	if d := parseKSEIDateStr(val); d != "" {
		return d
	}
	var tokens []string
	for _, t := range labelSplitRe.Split(val, -1) {
		if t != "" {
			tokens = append(tokens, t)
		}
	}
	mk := func(y, m, d int) string {
		if y < 1 || m < 1 || m > 12 || d < 1 || d > 31 {
			return ""
		}
		t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
		if t.Year() != y || int(t.Month()) != m || t.Day() != d {
			return ""
		}
		return t.Format("2006-01-02")
	}
	if len(tokens) == 2 {
		t0, t1 := strings.ToLower(tokens[0]), strings.ToLower(tokens[1])
		if m, ok := indonesianMonthMap[t0]; ok && isAllDigits(t1) {
			y, _ := strconv.Atoi(t1)
			return mk(y, m, 1)
		} else if m, ok := indonesianMonthMap[t1]; ok && isAllDigits(t0) {
			y, _ := strconv.Atoi(t0)
			return mk(y, m, 1)
		}
	} else if len(tokens) == 3 {
		t0, t1, t2 := strings.ToLower(tokens[0]), strings.ToLower(tokens[1]), strings.ToLower(tokens[2])
		if isAllDigits(t0) && isAllDigits(t2) {
			if m, ok := indonesianMonthMap[t1]; ok {
				d, _ := strconv.Atoi(t0)
				y, _ := strconv.Atoi(t2)
				return mk(y, m, d)
			}
		}
		if isAllDigits(t0) && isAllDigits(t1) && isAllDigits(t2) {
			if len(tokens[0]) == 4 {
				y, _ := strconv.Atoi(t0)
				m, _ := strconv.Atoi(t1)
				d, _ := strconv.Atoi(t2)
				return mk(y, m, d)
			} else if len(tokens[2]) == 4 {
				d, _ := strconv.Atoi(t0)
				m, _ := strconv.Atoi(t1)
				y, _ := strconv.Atoi(t2)
				return mk(y, m, d)
			}
		}
	}
	return ""
}

type overbookingRecord struct {
	PeriodMonth, PeriodLabel, MetricType string
	FopVal, VpVal, TotalVal, FopRatio    string
	SourceEndpoint                       string
}

func toDecZero(v any) string {
	if d := decStr(v); d != nil {
		return *d
	}
	return "0"
}

func fetchKseiOverbookingGraph(ctx context.Context, metric string) ([]any, error) {
	metric = strings.ToLower(strings.TrimSpace(metric))
	valid := false
	for _, m := range kseiOverbookingMetrics {
		if m == metric {
			valid = true
			break
		}
	}
	if !valid {
		return nil, fmt.Errorf("Metrik KSEI overbooking '%s' tidak valid", metric)
	}
	url := "https://www.ksei.co.id/api/graph/overbooking_graphs/" + metric + "?locale=id&sort=month"
	body, err := kseiGet(ctx, url, "application/json, text/plain, */*")
	if err != nil {
		return nil, err
	}
	var root any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil {
		return nil, err
	}
	if m, ok := root.(map[string]any); ok {
		return asList(m["data"]), nil
	}
	if arr, ok := root.([]any); ok {
		return arr, nil
	}
	return nil, nil
}

func parseOverbookingRecords(data []any, metric string) []overbookingRecord {
	var records []overbookingRecord
	for _, raw := range data {
		r := asMap(raw)
		if r == nil {
			continue
		}
		lbl := strings.TrimSpace(scalarString(r["month"]))
		if lbl == "" {
			lbl = strings.TrimSpace(scalarString(r["date"]))
		}
		if lbl == "" {
			lbl = strings.TrimSpace(scalarString(r["label"]))
		}
		pDate := parseKSEIDateLabel(lbl)
		if pDate == "" {
			continue
		}
		var fopRaw, vpRaw any = r["fop"], r["vp"]
		if fopRaw == nil {
			fopRaw = r["dfop"]
		}
		if vpRaw == nil {
			vpRaw = r["dvp"]
		}
		fop := toDecZero(fopRaw)
		vp := toDecZero(vpRaw)
		tot := toDecZero(r["total"])
		ratio := "0"
		if fr, ok1 := new(big.Rat).SetString(fop); ok1 {
			if tr, ok2 := new(big.Rat).SetString(tot); ok2 && tr.Sign() > 0 {
				f, _ := fr.Float64()
				t, _ := tr.Float64()
				if t > 0 {
					ratio = formatFloat(roundFloat(f/t, 4), 4)
				}
			}
		}
		records = append(records, overbookingRecord{
			PeriodMonth: pDate, PeriodLabel: lbl, MetricType: metric,
			FopVal: fop, VpVal: vp, TotalVal: tot, FopRatio: ratio,
			SourceEndpoint: "/api/graph/overbooking_graphs/" + metric,
		})
	}
	return records
}

func ingestOverbooking(ctx context.Context, db *pgxpool.Pool, records []overbookingRecord, metric string) error {
	if len(records) == 0 {
		return nil
	}
	bid := newUUID()
	if err := ensureRunRow(ctx, db, bid, "ksei_overbooking", "ksei_overbooking", 1, len(records), 0, len(records),
		fmt.Sprintf("KSEI overbooking metric %s (%d records)", metric, len(records))); err != nil {
		return err
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	const sql = `INSERT INTO ownership_staging.ksei_overbooking_metrics
		(period_month, period_label, metric_type, fop_val, vp_val, total_val, fop_ratio, source, source_endpoint)
		VALUES ($1::date,$2,$3,$4,$5,$6,$7,'ksei_api',$8)
		ON CONFLICT (period_month, metric_type) DO UPDATE SET
			period_label=EXCLUDED.period_label, fop_val=EXCLUDED.fop_val, vp_val=EXCLUDED.vp_val,
			total_val=EXCLUDED.total_val, fop_ratio=EXCLUDED.fop_ratio, source=EXCLUDED.source,
			source_endpoint=EXCLUDED.source_endpoint, ingested_at=now()`
	batch := &pgx.Batch{}
	for _, r := range records {
		batch.Queue(sql, r.PeriodMonth, r.PeriodLabel, r.MetricType, r.FopVal, r.VpVal, r.TotalVal, r.FopRatio, r.SourceEndpoint)
	}
	br := tx.SendBatch(ctx, batch)
	for i := 0; i < batch.Len(); i++ {
		if _, err = br.Exec(); err != nil {
			_ = br.Close()
			return err
		}
	}
	if err = br.Close(); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	return finishRunSimple(ctx, db, bid)
}
