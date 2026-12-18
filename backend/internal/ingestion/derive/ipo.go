package derive

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ipoHTTP is the shared client for Creative Trader IPO Hunter downloads.
var ipoHTTP = &http.Client{Timeout: 45 * time.Second}

const ipoUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/128.0.0.0 Safari/537.36"

// ipoFallbackHolidays mirrors FALLBACK_HOLIDAYS in populate_real_ipo_hunter.py.
var ipoFallbackHolidays = map[string]string{
	"2020": "01-01 03-25 04-10 05-01 05-07 05-21 05-22 05-25 06-01 07-31 08-17 08-20 08-21 10-28 10-29 10-30 12-09 12-24 12-25 12-31",
	"2021": "01-01 02-12 03-11 04-02 05-12 05-13 05-14 05-26 06-01 07-20 08-11 08-17 10-20 12-31",
	"2022": "02-01 02-28 03-03 04-15 05-02 05-03 05-16 05-26 06-01 08-17",
	"2023": "01-23 03-22 03-23 04-07 04-19 04-20 04-21 04-24 04-25 05-01 05-18 06-01 06-02 06-28 06-29 06-30 07-19 08-17 09-28 12-25 12-26",
	"2024": "01-01 02-08 02-09 02-14 03-11 03-12 03-29 04-08 04-09 04-10 04-11 04-12 04-15 05-01 05-09 05-10 05-23 05-24 06-17 06-18 09-16 11-27 12-25 12-26 12-31",
	"2025": "01-01 01-27 01-28 01-29 03-28 03-31 04-01 04-02 04-03 04-04 04-07 04-18 05-01 05-12 05-13 05-29 05-30 06-06 06-09 06-27 08-18 09-05 12-25 12-26 12-31",
	"2026": "01-01 01-16 02-16 02-17 03-18 03-19 03-20 03-23 03-24 04-03 05-01 05-14 05-15 05-27 05-28 06-01 06-16 08-17 08-25 12-24 12-25 12-31",
	"2027": "01-01 01-05 02-05 03-08 03-09 03-10 03-11 03-12 03-15 03-25 03-26 05-06 05-17 05-18 05-19 05-20 06-01 08-17 12-24 12-31",
}

var monthAbbr = map[string]time.Month{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "mei": 5, "may": 5,
	"jun": 6, "jul": 7, "agu": 8, "aug": 8, "sep": 9, "okt": 10,
	"oct": 10, "nov": 11, "des": 12, "dec": 12,
}

// excelEpoch is the 1900 date system origin used by the S.csv listing dates.
var excelEpoch = time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)

var (
	reDMY   = regexp.MustCompile(`^(\d{1,2})/(\d{1,2})/(\d{4})$`)
	reYMD   = regexp.MustCompile(`^(\d{4})-(\d{1,2})-(\d{1,2})$`)
	reDMony = regexp.MustCompile(`^(\d{1,2})-([A-Za-z]{3,})-(\d{4})$`)
	reNum   = regexp.MustCompile(`^\d+(\.\d+)?$`)
)

// jsRound matches JavaScript Math.round (half towards +infinity).
func jsRound(x float64) int64 { return int64(math.Floor(x + 0.5)) }

// parseIPODate accepts the date formats Creative Trader emits.
func parseIPODate(raw string) *time.Time {
	s := strings.TrimSpace(strings.TrimPrefix(raw, "\ufeff"))
	if s == "" {
		return nil
	}
	if m := reDMY.FindStringSubmatch(s); m != nil {
		mo, _ := strconv.Atoi(m[1])
		d, _ := strconv.Atoi(m[2])
		y, _ := strconv.Atoi(m[3])
		if mo >= 1 && mo <= 12 && d >= 1 && d <= 31 {
			t := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.UTC)
			return &t
		}
	}
	if m := reYMD.FindStringSubmatch(s); m != nil {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		if mo >= 1 && mo <= 12 && d >= 1 && d <= 31 {
			t := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.UTC)
			return &t
		}
	}
	if m := reDMony.FindStringSubmatch(s); m != nil {
		if mo, ok := monthAbbr[strings.ToLower(m[2])[:3]]; ok {
			d, _ := strconv.Atoi(m[1])
			y, _ := strconv.Atoi(m[3])
			t := time.Date(y, mo, d, 0, 0, 0, 0, time.UTC)
			return &t
		}
	}
	if reNum.MatchString(s) {
		if n, err := strconv.ParseFloat(s, 64); err == nil && n > 0 {
			t := excelEpoch.AddDate(0, 0, int(jsRound(n)))
			return &t
		}
	}
	return nil
}

// parseIPONum parses numeric cells with the same NA/dash handling as upstream.
func parseIPONum(s string) *float64 {
	v := strings.TrimSpace(strings.ReplaceAll(s, ",", ""))
	if v == "" {
		return nil
	}
	switch strings.ToUpper(v) {
	case "NA", "#N/A", "NAN", "-", "–":
		return nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return &f
}

func fetchIPO(ctx context.Context, base, name string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+name, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", ipoUserAgent)
	resp, err := ipoHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("IPO %s: HTTP %d", name, resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

// IPORow is one decrypted IPO broker CSV row (D0 or daily).
type IPORow struct {
	Ticker      string
	Open        *float64
	High        *float64
	Low         *float64
	Close       *float64
	Prev        *float64
	TAvg        *float64
	Volume      *int64
	NetVolume   *int64
	BuyBrokers  map[string]float64
	SellBrokers map[string]float64
}

// ParseIPOBrokerCSV decrypts the gross buy/sell blocks plus the summary rows
// (open/high/low/close/prev/tavg/volume/net volume) for allowed tickers.
func ParseIPOBrokerCSV(fileName string, data []byte, allowed map[string]bool) (time.Time, []IPORow, error) {
	text := strings.TrimPrefix(string(data), "\ufeff")
	reader := csv.NewReader(strings.NewReader(text))
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true
	records, err := reader.ReadAll()
	if err != nil {
		return time.Time{}, nil, fmt.Errorf("%s: %w", fileName, err)
	}
	if len(records) < 2 || len(records[0]) < 2 {
		return time.Time{}, nil, fmt.Errorf("%s: unrecognised CSV format", fileName)
	}
	dtPtr := parseIPODate(records[0][0])
	if dtPtr == nil {
		return time.Time{}, nil, fmt.Errorf("%s: unparsable date %q", fileName, records[0][0])
	}
	dt := *dtPtr
	divisor := dt.Day() - int(dt.Month()) + dt.Year() - 2000
	if divisor <= 0 {
		return time.Time{}, nil, fmt.Errorf("%s: invalid divisor %d", fileName, divisor)
	}
	divSq := divisor * divisor
	type col struct {
		idx    int
		ticker string
	}
	cols := make([]col, 0, len(records[0]))
	seen := map[string]bool{}
	for i := 1; i < len(records[0]); i++ {
		tk := strings.ToUpper(strings.TrimSpace(records[0][i]))
		if tk == "" || seen[tk] || !allowed[tk] {
			continue
		}
		seen[tk] = true
		cols = append(cols, col{idx: i, ticker: tk})
	}
	if len(cols) == 0 {
		return dt, nil, nil
	}
	buy := map[string]map[string]float64{}
	sell := map[string]map[string]float64{}
	readBlock := func(start, end int, target map[string]map[string]float64) {
		limit := end
		if limit >= len(records) {
			limit = len(records) - 1
		}
		for r := start; r <= limit; r++ {
			row := records[r]
			if len(row) == 0 {
				continue
			}
			broker := strings.ToUpper(strings.TrimSpace(row[0]))
			if broker == "" {
				continue
			}
			for _, c := range cols {
				if c.idx >= len(row) {
					continue
				}
				raw := strings.TrimSpace(row[c.idx])
				if raw == "" || strings.EqualFold(raw, "NA") {
					continue
				}
				v, err := strconv.ParseFloat(raw, 64)
				if err != nil || math.IsNaN(v) || v == 0 {
					continue
				}
				lot := jsRound(v / float64(divisor))
				if lot == 0 {
					continue
				}
				if target[c.ticker] == nil {
					target[c.ticker] = map[string]float64{}
				}
				target[c.ticker][broker] = float64(lot)
			}
		}
	}
	readBlock(1, 105, buy)
	readBlock(107, 211, sell)

	// Summary block (rows 213..230): open/high/low/close/volume/prev/tavg/net volume.
	summaries := map[string]map[string]float64{}
	for r := 212; r < len(records) && r < 230; r++ {
		row := records[r]
		if len(row) == 0 {
			continue
		}
		label := strings.ToLower(strings.TrimSpace(row[0]))
		switch label {
		case "net volume", "open", "high", "low", "close", "volume", "prev", "tavg":
		default:
			continue
		}
		m := map[string]float64{}
		for _, c := range cols {
			if c.idx >= len(row) {
				continue
			}
			raw := strings.TrimSpace(row[c.idx])
			if raw == "" {
				continue
			}
			v, err := strconv.ParseFloat(raw, 64)
			if err != nil || math.IsNaN(v) {
				continue
			}
			m[c.ticker] = v
		}
		summaries[label] = m
	}
	pick := func(label, tk string) *float64 {
		m := summaries[label]
		if m == nil {
			return nil
		}
		if v, ok := m[tk]; ok {
			return &v
		}
		return nil
	}
	toI64 := func(v *float64, div float64) *int64 {
		if v == nil {
			return nil
		}
		n := jsRound(*v / div)
		return &n
	}
	out := make([]IPORow, 0, len(cols))
	for _, c := range cols {
		tk := c.ticker
		b := buy[tk]
		s := sell[tk]
		if b == nil {
			b = map[string]float64{}
		}
		if s == nil {
			s = map[string]float64{}
		}
		out = append(out, IPORow{
			Ticker: tk,
			Open:   pick("open", tk), High: pick("high", tk), Low: pick("low", tk),
			Close: pick("close", tk), Prev: pick("prev", tk), TAvg: pick("tavg", tk),
			Volume:    toI64(pick("volume", tk), float64(divSq)),
			NetVolume: toI64(pick("net volume", tk), float64(divisor)),
			BuyBrokers: b, SellBrokers: s,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ticker < out[j].Ticker })
	return dt, out, nil
}

// IPOMaster is one S.csv record.
type IPOMaster struct {
	Ticker            string
	ListingDate       *time.Time
	IPOPrice          float64
	TotalListedShares *int64
	OfferingShares    *int64
	PctIPO            *string
	NilaiIPO          *float64
	Papan             *string
	LeadUnderwriter   *string
	Underwriters      []map[string]string
	Penjatahan        *float64
	JumlahSID         *int64
	DayReturns        []*float64
	Perf2W            *float64
	Perf1M            *float64
	Perf3M            *float64
	Perf6M            *float64
	D1High            *float64
	D1Open            *float64
}

// ParseSCSV ports IPO_loadInfoFromRows including the side-by-side table join.
func ParseSCSV(text string) ([]IPOMaster, error) {
	reader := csv.NewReader(strings.NewReader(strings.TrimPrefix(text, "\ufeff")))
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true
	rows, err := reader.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("S.csv kosong")
	}
	head := make([]string, len(rows[0]))
	for i, h := range rows[0] {
		head[i] = strings.TrimSpace(h)
	}
	col := func(name string) int {
		for i, h := range head {
			if h == name {
				return i
			}
		}
		return -1
	}
	cKode := col("KODE")
	cTgl := col("Tanggal Pencatatan")
	cPrice := col("IPO Price")
	cTotal := col("Total Listed Shares")
	cOffer := col("Offering Shares")
	cPct := col("% IPO")
	cNilai := col("Nilai IPO")
	cPapan := col("Papan")
	cSaham := col("Saham")
	cPJ := col("Penjatahan")
	if cPJ < 0 && len(head) > 40 {
		cPJ = 40
	}
	cSID := col("Jumlah SID")
	cW2, cM1, cM3, cM6 := col("2W"), col("1M"), col("3M"), col("6M")
	cD1H, cD1O := col("D1 High"), col("D1 Open")
	dayCols := make([]int, 10)
	for n := 1; n <= 10; n++ {
		dayCols[n-1] = col("D" + strconv.Itoa(n))
	}
	type uwCol struct {
		idx  int
		role string
	}
	uwCols := []uwCol{
		{col("Lead Uw"), "LEAD"}, {col("Uw 2"), "UW2"},
		{col("Uw 3"), "UW3"}, {col("Uw 4"), "UW4"},
	}
	if cKode < 0 || cPrice < 0 || cTgl < 0 {
		return nil, fmt.Errorf("kolom wajib S.csv tidak lengkap (KODE / Tanggal Pencatatan / IPO Price)")
	}
	rightRow := map[string][]string{}
	if cSaham >= 0 {
		for _, r := range rows[1:] {
			if cSaham < len(r) {
				k := strings.ToUpper(strings.TrimSpace(r[cSaham]))
				if k != "" && k != "0" {
					if _, ok := rightRow[k]; !ok {
						rightRow[k] = r
					}
				}
			}
		}
	}
	cell := func(row []string, idx int) string {
		if idx < 0 || idx >= len(row) {
			return ""
		}
		return strings.TrimSpace(row[idx])
	}
	out := []IPOMaster{}
	seen := map[string]bool{}
	for _, r := range rows[1:] {
		if cKode >= len(r) || cPrice >= len(r) {
			continue
		}
		kode := strings.ToUpper(strings.TrimSpace(r[cKode]))
		price := parseIPONum(r[cPrice])
		if kode == "" || price == nil || seen[kode] {
			continue
		}
		seen[kode] = true
		var listing *time.Time
		if serial := parseIPONum(cell(r, cTgl)); serial != nil {
			t := excelEpoch.AddDate(0, 0, int(jsRound(*serial)))
			listing = &t
		}
		rr := r
		if alt, ok := rightRow[kode]; ok {
			rr = alt
		}
		var uw []map[string]string
		seenUW := map[string]bool{}
		for _, u := range uwCols {
			if u.idx < 0 {
				continue
			}
			code := strings.ToUpper(cell(r, u.idx))
			if len(code) == 2 && !seenUW[code] {
				seenUW[code] = true
				uw = append(uw, map[string]string{"broker": code, "role": u.role})
			}
		}
		m := IPOMaster{
			Ticker: kode, ListingDate: listing, IPOPrice: *price,
			Underwriters: uw,
		}
		if v := parseIPONum(cell(r, cTotal)); v != nil {
			n := int64(math.Round(*v))
			m.TotalListedShares = &n
		}
		if v := parseIPONum(cell(r, cOffer)); v != nil {
			n := int64(math.Round(*v))
			m.OfferingShares = &n
		}
		if s := cell(r, cPct); s != "" {
			m.PctIPO = &s
		}
		m.NilaiIPO = parseIPONum(cell(r, cNilai))
		if s := cell(r, cPapan); s != "" {
			m.Papan = &s
		}
		if len(uw) > 0 {
			lead := uw[0]["broker"]
			m.LeadUnderwriter = &lead
		}
		m.Penjatahan = parseIPONum(cell(rr, cPJ))
		if v := parseIPONum(cell(rr, cSID)); v != nil {
			n := int64(math.Round(*v))
			m.JumlahSID = &n
		}
		m.DayReturns = make([]*float64, 0, 10)
		for _, ci := range dayCols {
			m.DayReturns = append(m.DayReturns, parseIPONum(cell(rr, ci)))
		}
		m.Perf2W = parseIPONum(cell(rr, cW2))
		m.Perf1M = parseIPONum(cell(rr, cM1))
		m.Perf3M = parseIPONum(cell(rr, cM3))
		m.Perf6M = parseIPONum(cell(rr, cM6))
		m.D1High = parseIPONum(cell(rr, cD1H))
		m.D1Open = parseIPONum(cell(rr, cD1O))
		out = append(out, m)
	}
	return out, nil
}

// SyncIPO runs the IPO Hunter ETL (manifest -> holidays -> S.csv -> D0 ->
// daily -> MMD tail -> suspended forward fill). baseURL is the CTS data root.
func SyncIPO(ctx context.Context, db *pgxpool.Pool, baseURL string, force, includeMMDTail bool) (map[string]int, error) {
	stats := map[string]int{}
	raw, err := fetchIPO(ctx, baseURL, "manifest.json?t="+strconv.FormatInt(time.Now().Unix(), 10))
	if err != nil {
		return stats, err
	}
	var manifest struct {
		Generated string `json:"generated"`
		Files     []struct {
			Name  string `json:"name"`
			Kind  string `json:"kind"`
			Date  string `json:"date"`
			Size  int64  `json:"size"`
			Mtime int64  `json:"mtime"`
		} `json:"files"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return stats, err
	}
	gen := manifest.Generated
	sig := func(f struct {
		Name  string `json:"name"`
		Kind  string `json:"kind"`
		Date  string `json:"date"`
		Size  int64  `json:"size"`
		Mtime int64  `json:"mtime"`
	}) string {
		return fmt.Sprintf("%d|%d", f.Mtime, f.Size)
	}
	state, err := loadSyncState(ctx, db)
	if err != nil {
		return stats, err
	}
	fetchedAt := time.Now().UTC()

	// 1. Holidays (libur_bursa.json + static fallback).
	holidays := map[string]bool{}
	for year, md := range ipoFallbackHolidays {
		for _, part := range strings.Fields(md) {
			if t := parseIPODate(year + "-" + part); t != nil {
				holidays[t.Format("2006-01-02")] = true
			}
		}
	}
	for _, f := range manifest.Files {
		if f.Kind != "libur" {
			continue
		}
		body, err := fetchIPO(ctx, baseURL, url.PathEscape(f.Name))
		if err != nil {
			continue
		}
		var libur struct {
			Libur []string `json:"libur"`
		}
		if err := json.Unmarshal(body, &libur); err != nil {
			continue
		}
		for _, ds := range libur.Libur {
			if t := parseIPODate(ds); t != nil {
				holidays[t.Format("2006-01-02")] = true
			}
		}
		_ = upsertSyncState(ctx, db, f.Name, "libur", sig(f), gen)
	}
	stats["holidays"] = len(holidays)
	if len(holidays) > 0 {
		tx, err := db.Begin(ctx)
		if err != nil {
			return stats, err
		}
		batch := &pgx.Batch{}
		for d := range holidays {
			batch.Queue(`INSERT INTO terminal_engine.ipo_hunter_holidays (holiday_date, source)
				VALUES ($1::date,'libur_bursa.json') ON CONFLICT (holiday_date) DO NOTHING`, d)
		}
		br := tx.SendBatch(ctx, batch)
		if err := br.Close(); err != nil {
			_ = tx.Rollback(ctx)
			return stats, err
		}
		if err := tx.Commit(ctx); err != nil {
			return stats, err
		}
	}

	// 2. S.csv master list.
	var sFile *struct {
		Name  string `json:"name"`
		Kind  string `json:"kind"`
		Date  string `json:"date"`
		Size  int64  `json:"size"`
		Mtime int64  `json:"mtime"`
	}
	for i := range manifest.Files {
		if manifest.Files[i].Kind == "s" {
			sFile = &manifest.Files[i]
			break
		}
	}
	ipoTickers := map[string]bool{}
	if sFile == nil {
		return stats, fmt.Errorf("S.csv tidak ditemukan di manifest")
	}
	if force || state[sFile.Name] != sig(*sFile) || len(ipoTickers) == 0 {
		body, err := fetchIPO(ctx, baseURL, url.PathEscape(sFile.Name)+"?v="+url.QueryEscape(sig(*sFile)))
		if err != nil {
			return stats, err
		}
		masters, err := ParseSCSV(string(decodeCP1252(body)))
		if err != nil {
			return stats, err
		}
		names, _ := loadCompanyNames(ctx, db)
		n, err := writeIPOMaster(ctx, db, masters, names, fetchedAt)
		if err != nil {
			return stats, err
		}
		stats["master"] = n
		_ = upsertSyncState(ctx, db, sFile.Name, "s", sig(*sFile), gen)
		for _, m := range masters {
			ipoTickers[m.Ticker] = true
		}
	} else {
		rows, err := db.Query(ctx, `SELECT ticker FROM terminal_engine.ipo_hunter_master`)
		if err != nil {
			return stats, err
		}
		for rows.Next() {
			var tk string
			if err := rows.Scan(&tk); err == nil {
				ipoTickers[tk] = true
			}
		}
		rows.Close()
	}

	// 3. D0.csv (cumulative through listing day).
	for _, f := range manifest.Files {
		if f.Kind != "d0" {
			continue
		}
		if !force && state[f.Name] == sig(f) {
			break
		}
		body, err := fetchIPO(ctx, baseURL, url.PathEscape(f.Name)+"?v="+url.QueryEscape(sig(f)))
		if err != nil {
			return stats, err
		}
		dt, rows, err := ParseIPOBrokerCSV(f.Name, decodeCP1252(body), ipoTickers)
		if err != nil {
			return stats, err
		}
		n, err := writeIPOD0(ctx, db, dt, rows, fetchedAt)
		if err != nil {
			return stats, err
		}
		stats["d0"] = n
		_ = upsertSyncState(ctx, db, f.Name, "d0", sig(f), gen)
		break
	}

	// 4. Daily files (D1..D100), skipping unchanged signatures.
	totalDaily := 0
	for _, f := range manifest.Files {
		if f.Kind != "daily" {
			continue
		}
		if !force && state[f.Name] == sig(f) {
			continue
		}
		body, err := fetchIPO(ctx, baseURL, url.PathEscape(f.Name)+"?v="+url.QueryEscape(sig(f)))
		if err != nil {
			continue
		}
		dt, rows, err := ParseIPOBrokerCSV(f.Name, decodeCP1252(body), ipoTickers)
		if err != nil {
			continue
		}
		n, err := writeIPODaily(ctx, db, dt, f.Name, rows, fetchedAt)
		if err != nil {
			return stats, err
		}
		totalDaily += n
		_ = upsertSyncState(ctx, db, f.Name, "daily", sig(f), gen)
	}
	stats["daily"] = totalDaily

	// 5. Post-CT tail from mmd_daily_candles (shares -> lots).
	if includeMMDTail {
		n, err := appendMMDTail(ctx, db, ipoTickers, fetchedAt)
		if err != nil {
			return stats, err
		}
		stats["mmd_tail"] = n
	}

	// 6. Suspended ticker forward fill (close=0 AND volume=0 after first valid close).
	n, err := forwardFillSuspended(ctx, db)
	if err != nil {
		return stats, err
	}
	stats["forward_fill"] = n
	return stats, nil
}

// decodeCP1252 converts Creative Trader CSVs (Windows-1252) to UTF-8 bytes.
// Only the ASCII range matters for tickers/numbers, so a byte copy is enough
// and keeps the parser dependency-free.
func decodeCP1252(b []byte) []byte {
	out := make([]byte, len(b))
	copy(out, b)
	return out
}

func loadSyncState(ctx context.Context, db *pgxpool.Pool) (map[string]string, error) {
	rows, err := db.Query(ctx, `SELECT file_name, COALESCE(file_sig,'') FROM terminal_engine.ipo_hunter_sync_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var name, sig string
		if err := rows.Scan(&name, &sig); err != nil {
			return nil, err
		}
		out[name] = sig
	}
	return out, rows.Err()
}

func upsertSyncState(ctx context.Context, db *pgxpool.Pool, name, kind, fileSig, gen string) error {
	_, err := db.Exec(ctx, `
		INSERT INTO terminal_engine.ipo_hunter_sync_state
		  (file_name, kind, file_sig, manifest_generated, synced_at)
		VALUES ($1,$2,$3,$4,NOW())
		ON CONFLICT (file_name) DO UPDATE SET
			file_sig=EXCLUDED.file_sig, manifest_generated=EXCLUDED.manifest_generated,
			synced_at=NOW()`, name, kind, fileSig, gen)
	return err
}

func writeIPOMaster(ctx context.Context, db *pgxpool.Pool, rows []IPOMaster, names map[string]string, fetchedAt time.Time) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const sql = `
		INSERT INTO terminal_engine.ipo_hunter_master (
			ticker, company_name, listing_date, ipo_price, total_listed_shares,
			offering_shares, pct_ipo, nilai_ipo, papan, lead_underwriter,
			underwriters, penjatahan, jumlah_sid, day_returns,
			perf_2w, perf_1m, perf_3m, perf_6m, d1_high, d1_open,
			updated_at, source, source_fetched_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,
		          NOW(),'ct_s_csv',$21)
		ON CONFLICT (ticker) DO UPDATE SET
			company_name=COALESCE(EXCLUDED.company_name, terminal_engine.ipo_hunter_master.company_name),
			listing_date=EXCLUDED.listing_date, ipo_price=EXCLUDED.ipo_price,
			total_listed_shares=EXCLUDED.total_listed_shares,
			offering_shares=EXCLUDED.offering_shares, pct_ipo=EXCLUDED.pct_ipo,
			nilai_ipo=EXCLUDED.nilai_ipo, papan=EXCLUDED.papan,
			lead_underwriter=EXCLUDED.lead_underwriter, underwriters=EXCLUDED.underwriters,
			penjatahan=EXCLUDED.penjatahan, jumlah_sid=EXCLUDED.jumlah_sid,
			day_returns=EXCLUDED.day_returns, perf_2w=EXCLUDED.perf_2w,
			perf_1m=EXCLUDED.perf_1m, perf_3m=EXCLUDED.perf_3m,
			perf_6m=EXCLUDED.perf_6m, d1_high=EXCLUDED.d1_high,
			d1_open=EXCLUDED.d1_open, updated_at=NOW(),
			source=EXCLUDED.source, source_fetched_at=EXCLUDED.source_fetched_at`
	batch := &pgx.Batch{}
	for _, m := range rows {
		uw, _ := json.Marshal(m.Underwriters)
		dr, _ := json.Marshal(m.DayReturns)
		var name *string
		if n, ok := names[m.Ticker]; ok && n != "" {
			name = &n
		}
		batch.Queue(sql, m.Ticker, name, m.ListingDate, m.IPOPrice,
			m.TotalListedShares, m.OfferingShares, m.PctIPO, m.NilaiIPO, m.Papan,
			m.LeadUnderwriter, string(uw), m.Penjatahan, m.JumlahSID, string(dr),
			m.Perf2W, m.Perf1M, m.Perf3M, m.Perf6M, m.D1High, m.D1Open, fetchedAt)
	}
	br := tx.SendBatch(ctx, batch)
	if err := br.Close(); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(rows), nil
}

func writeIPOD0(ctx context.Context, db *pgxpool.Pool, dt time.Time, rows []IPORow, fetchedAt time.Time) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const sql = `
		INSERT INTO terminal_engine.ipo_hunter_d0 (
			ticker, d0_date, open, high, low, close, prev, tavg,
			volume, net_volume, buy_brokers, sell_brokers, updated_at,
			source, source_fetched_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,NOW(),'ct_csv',$13)
		ON CONFLICT (ticker) DO UPDATE SET
			d0_date=EXCLUDED.d0_date, open=EXCLUDED.open, high=EXCLUDED.high,
			low=EXCLUDED.low, close=EXCLUDED.close, prev=EXCLUDED.prev,
			tavg=EXCLUDED.tavg, volume=EXCLUDED.volume, net_volume=EXCLUDED.net_volume,
			buy_brokers=EXCLUDED.buy_brokers, sell_brokers=EXCLUDED.sell_brokers,
			updated_at=NOW(), source=EXCLUDED.source,
			source_fetched_at=EXCLUDED.source_fetched_at`
	batch := &pgx.Batch{}
	for _, r := range rows {
		b, _ := json.Marshal(r.BuyBrokers)
		s, _ := json.Marshal(r.SellBrokers)
		batch.Queue(sql, r.Ticker, dt, r.Open, r.High, r.Low, r.Close, r.Prev,
			r.TAvg, r.Volume, r.NetVolume, string(b), string(s), fetchedAt)
	}
	br := tx.SendBatch(ctx, batch)
	if err := br.Close(); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(rows), nil
}

func writeIPODaily(ctx context.Context, db *pgxpool.Pool, dt time.Time, fileName string, rows []IPORow, fetchedAt time.Time) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const sql = `
		INSERT INTO terminal_engine.ipo_hunter_daily (
			date_iso, ticker, file_name, source, open, high, low, close,
			prev, tavg, volume, net_volume, buy_brokers, sell_brokers
		) VALUES ($1,$2,$3,'ct_csv',$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		ON CONFLICT (ticker, date_iso) DO UPDATE SET
			file_name=EXCLUDED.file_name, source='ct_csv',
			open=EXCLUDED.open, high=EXCLUDED.high, low=EXCLUDED.low,
			close=EXCLUDED.close, prev=EXCLUDED.prev, tavg=EXCLUDED.tavg,
			volume=EXCLUDED.volume, net_volume=EXCLUDED.net_volume,
			buy_brokers=EXCLUDED.buy_brokers, sell_brokers=EXCLUDED.sell_brokers`
	batch := &pgx.Batch{}
	for _, r := range rows {
		b, _ := json.Marshal(r.BuyBrokers)
		s, _ := json.Marshal(r.SellBrokers)
		batch.Queue(sql, dt, r.Ticker, fileName, r.Open, r.High, r.Low, r.Close,
			r.Prev, r.TAvg, r.Volume, r.NetVolume, string(b), string(s))
	}
	br := tx.SendBatch(ctx, batch)
	if err := br.Close(); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(rows), nil
}

// appendMMDTail copies mmd candles newer than the newest CT CSV date into
// ipo_hunter_daily (volume shares -> lots), never overwriting CT rows.
func appendMMDTail(ctx context.Context, db *pgxpool.Pool, ipoTickers map[string]bool, fetchedAt time.Time) (int, error) {
	var maxCT *time.Time
	if err := db.QueryRow(ctx, `SELECT MAX(date_iso) FROM terminal_engine.ipo_hunter_daily WHERE source='ct_csv'`).Scan(&maxCT); err != nil {
		return 0, err
	}
	if maxCT == nil {
		return 0, nil
	}
	tickers := make([]string, 0, len(ipoTickers))
	for tk := range ipoTickers {
		tickers = append(tickers, tk)
	}
	sort.Strings(tickers)
	rows, err := db.Query(ctx, `
		SELECT date_iso, ticker, file_name, open, high, low, close, prev, tavg,
		       volume, net_volume, buy_brokers, sell_brokers
		FROM terminal_engine.mmd_daily_candles
		WHERE date_iso > $1 AND ticker = ANY($2::varchar[])
		ORDER BY date_iso, ticker`, *maxCT, tickers)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const sql = `
		INSERT INTO terminal_engine.ipo_hunter_daily (
			date_iso, ticker, file_name, source, open, high, low, close,
			prev, tavg, volume, net_volume, buy_brokers, sell_brokers
		) VALUES ($1,$2,$3,'mmd_fallback',$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		ON CONFLICT (ticker, date_iso) DO UPDATE SET
			file_name=EXCLUDED.file_name, source=EXCLUDED.source,
			open=EXCLUDED.open, high=EXCLUDED.high, low=EXCLUDED.low,
			close=EXCLUDED.close, prev=EXCLUDED.prev, tavg=EXCLUDED.tavg,
			volume=EXCLUDED.volume, net_volume=EXCLUDED.net_volume,
			buy_brokers=EXCLUDED.buy_brokers, sell_brokers=EXCLUDED.sell_brokers
		WHERE terminal_engine.ipo_hunter_daily.source <> 'ct_csv'`
	n := 0
	batch := &pgx.Batch{}
	flush := func() error {
		if batch.Len() == 0 {
			return nil
		}
		br := tx.SendBatch(ctx, batch)
		if err := br.Close(); err != nil {
			return err
		}
		batch = &pgx.Batch{}
		return nil
	}
	for rows.Next() {
		var dt time.Time
		var tk, fname string
		var op, hi, lo, cl, prev, tavg *float64
		var vol *int64
		var netVol *int64
		var buy, sell []byte
		if err := rows.Scan(&dt, &tk, &fname, &op, &hi, &lo, &cl, &prev, &tavg,
			&vol, &netVol, &buy, &sell); err != nil {
			return n, err
		}
		lots := int64(0)
		if vol != nil {
			lots = jsRound(float64(*vol) / 100.0)
		}
		batch.Queue(sql, dt, tk, fname, op, hi, lo, cl, prev, tavg, lots, netVol,
			string(buy), string(sell))
		n++
		if batch.Len() >= 500 {
			if err := flush(); err != nil {
				return n, err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return n, err
	}
	if err := flush(); err != nil {
		return n, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return n, nil
}

// forwardFillSuspended repeats the last valid close for suspended rows
// (close = 0 AND volume = 0 after the first valid close).
func forwardFillSuspended(ctx context.Context, db *pgxpool.Pool) (int, error) {
	rows, err := db.Query(ctx, `
		SELECT ticker, date_iso, close, volume
		FROM terminal_engine.ipo_hunter_daily
		ORDER BY ticker ASC, date_iso ASC`)
	if err != nil {
		return 0, err
	}
	type fix struct {
		price float64
		tk    string
		dt    time.Time
	}
	fixes := []fix{}
	var curTicker string
	var lastClose *float64
	for rows.Next() {
		var tk string
		var dt time.Time
		var cl *float64
		var vol *int64
		if err := rows.Scan(&tk, &dt, &cl, &vol); err != nil {
			rows.Close()
			return 0, err
		}
		if tk != curTicker {
			curTicker = tk
			lastClose = nil
		}
		isZero := cl == nil || (*cl == 0 && (vol == nil || *vol == 0))
		if isZero {
			if lastClose != nil {
				fixes = append(fixes, fix{price: *lastClose, tk: tk, dt: dt})
			}
		} else if *cl > 0 {
			v := *cl
			lastClose = &v
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(fixes) == 0 {
		return 0, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	batch := &pgx.Batch{}
	for _, f := range fixes {
		batch.Queue(`UPDATE terminal_engine.ipo_hunter_daily
			SET open=$1, high=$1, low=$1, close=$1 WHERE ticker=$2 AND date_iso=$3`,
			f.price, f.tk, f.dt)
	}
	br := tx.SendBatch(ctx, batch)
	if err := br.Close(); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(fixes), nil
}
