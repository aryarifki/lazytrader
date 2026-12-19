package monthly

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/aryarifki/lazytrader/backend/internal/ingestion/idx"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Announcement struct {
	AnnouncementID   string
	AnnouncementDate string
	Title            string
	Ticker           string
	AttachmentURL    string
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != "" && x != "0" && strings.ToLower(x) != "false"
	case json.Number:
		return x.String() != "0" && x.String() != ""
	case float64:
		return x != 0
	}
	return true
}

func fetchIdxAnnouncements(ctx context.Context, cli *idx.Client, ticker, query string, pagesize int) ([]Announcement, error) {
	if pagesize <= 0 {
		pagesize = 15
	}
	params := url.Values{}
	params.Set("start", "0")
	params.Set("pagesize", fmt.Sprintf("%d", pagesize))
	params.Set("language", "id")
	params.Set("KodeEmiten", ticker)
	params.Set("Query", query)
	res, err := cli.FetchJSON(ctx, "/ListedCompany/GetAnnouncement", params)
	if err != nil {
		return nil, err
	}
	var out []Announcement
	for _, raw := range asList(res["Replies"]) {
		r := asMap(raw)
		if r == nil {
			continue
		}
		p := asMap(r["pengumuman"])
		if p == nil {
			p = map[string]any{}
		}
		title := scalarString(p["JudulPengumuman"])
		if !strings.Contains(strings.ToLower(title), "registrasi pemegang efek") {
			continue
		}
		var pdfURL *string
		atts := asList(r["attachments"])
		for _, rawAtt := range atts {
			att := asMap(rawAtt)
			if att == nil {
				continue
			}
			if !truthy(att["IsAttachment"]) {
				if u := scalarString(att["FullSavePath"]); u != "" {
					pdfURL = &u
				}
				break
			}
		}
		if pdfURL == nil && len(atts) > 0 {
			if att := asMap(atts[0]); att != nil {
				if u := scalarString(att["FullSavePath"]); u != "" {
					pdfURL = &u
				}
			}
		}
		annID := scalarString(p["NoPengumuman"])
		if annID == "" {
			annID = scalarString(p["Id2"])
		}
		tk := strings.TrimSpace(scalarString(p["Kode_Emiten"]))
		if tk == "" {
			tk = ticker
		}
		urlVal := ""
		if pdfURL != nil {
			urlVal = *pdfURL
		}
		out = append(out, Announcement{
			AnnouncementID:   annID,
			AnnouncementDate: scalarString(p["TglPengumuman"]),
			Title:            title,
			Ticker:           tk,
			AttachmentURL:    urlVal,
		})
	}
	return out, nil
}

var (
	baeStreamRe    = regexp.MustCompile(`(?s)stream[\r\n]+(.*?)[\r\n]+endstream`)
	baeTjRe        = regexp.MustCompile(`\((.*?)\)Tj`)
	baeMonthRe     = regexp.MustCompile(`(?i)berakhir pada akhir bulan\s+([A-Za-z]+)\s*[-–\s]+\s*(\d{4})`)
	baeMonthFallRe = regexp.MustCompile(`([A-Za-z]+)\s*-\s*(\d{4})`)
	baeFootnoteRe  = regexp.MustCompile(`Jumlah Pemegang Saham Nasabah Pemilik SID bulan \w+ \d{4} sebesar ([\d\.]+)`)
)

var monthsID = map[string]int{
	"januari": 1, "februari": 2, "maret": 3, "april": 4, "mei": 5, "juni": 6,
	"juli": 7, "agustus": 8, "september": 9, "oktober": 10, "november": 11, "desember": 12,
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "jun": 6, "jul": 7, "agu": 8, "aug": 8,
	"sep": 9, "okt": 10, "oct": 10, "nov": 11, "des": 12, "dec": 12,
}

type BaeReport struct {
	Ticker                string
	PeriodDate            string
	BaeName               *string
	TotalShareholders     int64
	PrevShareholders      *int64
	ChangeShareholders    *int64
	PctShareholdersChange *string
}

func isAlphaString(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z')) {
			return false
		}
	}
	return true
}

func isIntString(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 && r == '-' {
			if len(s) == 1 {
				return false
			}
			continue
		}
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func parseBaePDFBytes(pdf []byte, fallbackTicker string) *BaeReport {
	if len(pdf) < 50 {
		return nil
	}
	var fullText []string
	for _, m := range baeStreamRe.FindAllSubmatch(pdf, -1) {
		zr, err := zlib.NewReader(bytes.NewReader(m[1]))
		if err != nil {
			continue
		}
		dec, rerr := io.ReadAll(io.LimitReader(zr, 32<<20))
		zr.Close()
		if rerr != nil {
			continue
		}
		text := latin1ToUTF8(dec)
		for _, tm := range baeTjRe.FindAllStringSubmatch(text, -1) {
			clean := tm[1]
			clean = strings.ReplaceAll(clean, `\(`, "(")
			clean = strings.ReplaceAll(clean, `\)`, ")")
			clean = strings.TrimSpace(clean)
			if clean != "" {
				fullText = append(fullText, clean)
			}
		}
	}
	if len(fullText) == 0 {
		return nil
	}
	textBlob := strings.Join(fullText, "\n")
	ticker := fallbackTicker
	var baeName *string
	periodDate := ""
	var sidCurrent, sidPrev, sidChange *int64

	limit := 40
	if len(fullText) < limit {
		limit = len(fullText)
	}
	for i := 0; i < limit; i++ {
		line := fullText[i]
		if strings.Contains(line, "Kode Emiten") {
			maxOff := 10
			if len(fullText)-i < maxOff {
				maxOff = len(fullText) - i
			}
			for off := 1; off < maxOff; off++ {
				cand := strings.ToUpper(strings.TrimSpace(fullText[i+off]))
				if isAlphaString(cand) && len(cand) >= 4 && len(cand) <= 5 {
					ticker = cand
					break
				}
			}
		}
		if strings.Contains(line, "Biro Administrasi Efek:") {
			parts := strings.Split(line, "Biro Administrasi Efek:")
			v := strings.TrimSpace(parts[len(parts)-1])
			baeName = &v
		}
	}

	var mm []string
	if m := baeMonthRe.FindStringSubmatch(textBlob); m != nil {
		mm = m
	} else if m := baeMonthFallRe.FindStringSubmatch(textBlob); m != nil {
		mm = m
	}
	if mm != nil {
		mName := strings.ToLower(mm[1])
		if mNum, ok := monthsID[mName]; ok {
			year := 0
			fmt.Sscanf(mm[2], "%d", &year)
			if year > 0 {
				last := time.Date(year, time.Month(mNum+1), 0, 0, 0, 0, 0, time.UTC)
				periodDate = last.Format("2006-01-02")
			}
		}
	}

	for i, line := range fullText {
		if strings.Contains(line, "Jumlah Pemegang Saham Nasabah Pemilik SID") {
			var nums []int64
			end := i + 20
			if end > len(fullText) {
				end = len(fullText)
			}
			for j := i + 1; j < end; j++ {
				val := strings.ReplaceAll(fullText[j], ".", "")
				val = strings.ReplaceAll(val, ",", "")
				if isIntString(val) {
					var n int64
					if _, err := fmt.Sscanf(val, "%d", &n); err == nil {
						nums = append(nums, n)
					}
				}
				if len(nums) == 3 {
					break
				}
			}
			if len(nums) >= 2 {
				prev := nums[0]
				cur := nums[1]
				sidPrev, sidCurrent = &prev, &cur
				if len(nums) >= 3 {
					ch := nums[2]
					sidChange = &ch
				}
			}
			break
		}
	}

	if m := baeFootnoteRe.FindStringSubmatch(textBlob); m != nil {
		if sidPrev == nil || *sidPrev == 0 {
			clean := strings.ReplaceAll(m[1], ".", "")
			var n int64
			if _, err := fmt.Sscanf(clean, "%d", &n); err == nil {
				sidPrev = &n
				if sidCurrent != nil {
					ch := *sidCurrent - n
					sidChange = &ch
				}
			}
		}
	}

	var pct *string
	if sidCurrent != nil && sidPrev != nil && *sidPrev > 0 {
		v := roundFloat(float64(*sidCurrent-*sidPrev)/float64(*sidPrev)*100.0, 4)
		s := formatFloat(v, 4)
		pct = &s
	}
	if ticker == "" || periodDate == "" || sidCurrent == nil {
		return nil
	}
	return &BaeReport{
		Ticker: ticker, PeriodDate: periodDate, BaeName: baeName,
		TotalShareholders: *sidCurrent, PrevShareholders: sidPrev,
		ChangeShareholders: sidChange, PctShareholdersChange: pct,
	}
}

func ingestIdxShareholderReport(ctx context.Context, db *pgxpool.Pool, item BaeReport, announcementID, attachmentURL string) (string, error) {
	bid := newUUID()
	now := time.Now().UTC()
	if err := ensureRunRow(ctx, db, bid, "idx_bae", "idx_shareholder", 1, 1, 1, 1,
		fmt.Sprintf("IDX BAE report for %s %s", item.Ticker, item.PeriodDate)); err != nil {
		return "", err
	}
	var prev, chg, pct any
	if item.PrevShareholders != nil {
		prev = *item.PrevShareholders
	}
	if item.ChangeShareholders != nil {
		chg = *item.ChangeShareholders
	}
	if item.PctShareholdersChange != nil {
		pct = *item.PctShareholdersChange
	}
	_, err := db.Exec(ctx, `INSERT INTO ownership_staging.idx_shareholder_reports (
			period_date, ticker, total_shareholders, prev_shareholders,
			change_shareholders, pct_shareholders_change, bae_name,
			announcement_id, attachment_url, source, batch_id, fetched_at, ingested_at)
		VALUES ($1::date,$2,$3,$4,$5,$6,$7,$8,$9,'idx_bae',$10::uuid,$11,now())
		ON CONFLICT (period_date, ticker) DO UPDATE SET
			total_shareholders=EXCLUDED.total_shareholders, prev_shareholders=EXCLUDED.prev_shareholders,
			change_shareholders=EXCLUDED.change_shareholders,
			pct_shareholders_change=EXCLUDED.pct_shareholders_change,
			bae_name=EXCLUDED.bae_name, announcement_id=EXCLUDED.announcement_id,
			attachment_url=EXCLUDED.attachment_url, batch_id=EXCLUDED.batch_id,
			fetched_at=EXCLUDED.fetched_at, ingested_at=now()`,
		item.PeriodDate, item.Ticker, item.TotalShareholders, prev, chg, pct,
		nz(item.BaeName), announcementID, attachmentURL, bid, now)
	if err != nil {
		return bid, err
	}
	if err = finishRunSimple(ctx, db, bid); err != nil {
		return bid, err
	}
	return bid, nil
}

// indexProfile is a row of IDX I02 GetCompanyProfiles.
type indexProfile struct {
	Ticker, Name                                   string
	Sector, SubSector, Industry, SubIndustry       *string
	Board, BaeName, Website, Email, Phone, Address *string
	BusinessActivity, ListingDate, LogoURL, Status *string
}

func strOrNilTrim(v any) *string {
	s := strings.TrimSpace(scalarString(v))
	if s == "" {
		return nil
	}
	return &s
}

func parseISOProfileDate(v any) *string {
	s := strings.TrimSpace(scalarString(v))
	if s == "" || s == "-" {
		return nil
	}
	if len(s) >= 10 {
		if t, err := time.Parse("2006-01-02", s[:10]); err == nil {
			r := t.Format("2006-01-02")
			return &r
		}
	}
	if d := parseKSEIDateStr(s); d != "" {
		return &d
	}
	return nil
}

func fetchIdxCompanyProfiles(ctx context.Context, cli *idx.Client) ([]indexProfile, error) {
	params := url.Values{}
	params.Set("start", "0")
	params.Set("length", "9999")
	params.Set("language", "id")
	res, err := cli.FetchJSON(ctx, "/ListedCompany/GetCompanyProfiles", params)
	if err != nil {
		return nil, err
	}
	var out []indexProfile
	for _, raw := range asList(res["data"]) {
		r := asMap(raw)
		if r == nil {
			continue
		}
		ticker := strings.ToUpper(strings.TrimSpace(scalarString(r["KodeEmiten"])))
		if ticker == "" {
			continue
		}
		status := strings.TrimSpace(scalarString(r["Status"]))
		if status == "" {
			status = "ACTV"
		}
		out = append(out, indexProfile{
			Ticker: ticker, Name: strings.TrimSpace(scalarString(r["NamaEmiten"])),
			Sector: strOrNilTrim(r["Sektor"]), SubSector: strOrNilTrim(r["SubSektor"]),
			Industry: strOrNilTrim(r["Industri"]), SubIndustry: strOrNilTrim(r["SubIndustri"]),
			Board: strOrNilTrim(r["PapanPencatatan"]), BaeName: strOrNilTrim(r["BAE"]),
			Website: strOrNilTrim(r["Website"]), Email: strOrNilTrim(r["Email"]),
			Phone: strOrNilTrim(r["Telepon"]), Address: strOrNilTrim(r["Alamat"]),
			BusinessActivity: strOrNilTrim(r["KegiatanUsahaUtama"]),
			ListingDate:      parseISOProfileDate(r["TanggalPencatatan"]),
			LogoURL:          strOrNilTrim(r["Logo"]), Status: &status,
		})
	}
	return out, nil
}

func ingestIdxCompanyProfiles(ctx context.Context, db *pgxpool.Pool, profiles []indexProfile) (int, error) {
	if len(profiles) == 0 {
		return 0, nil
	}
	bid := newUUID()
	now := time.Now().UTC()
	if err := ensureRunRow(ctx, db, bid, "idx_profiles_i02", "idx_profile", len(profiles), 1, 0, len(profiles),
		fmt.Sprintf("IDX official company profiles (I02) for %d tickers", len(profiles))); err != nil {
		return 0, err
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	const sql = `INSERT INTO ownership_staging.idx_company_profiles (
			ticker, name, sector, sub_sector, industry, sub_industry,
			board, bae_name, website, email, phone, address,
			business_activity, listing_date, logo_url, status, fetched_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14::date,$15,$16,$17)
		ON CONFLICT (ticker) DO UPDATE SET
			name=EXCLUDED.name, sector=EXCLUDED.sector, sub_sector=EXCLUDED.sub_sector,
			industry=EXCLUDED.industry, sub_industry=EXCLUDED.sub_industry, board=EXCLUDED.board,
			bae_name=EXCLUDED.bae_name, website=EXCLUDED.website, email=EXCLUDED.email,
			phone=EXCLUDED.phone, address=EXCLUDED.address,
			business_activity=EXCLUDED.business_activity, listing_date=EXCLUDED.listing_date,
			logo_url=EXCLUDED.logo_url, status=EXCLUDED.status,
			fetched_at=EXCLUDED.fetched_at, ingested_at=now()`
	batch := &pgx.Batch{}
	for _, p := range profiles {
		batch.Queue(sql, p.Ticker, p.Name, nz(p.Sector), nz(p.SubSector), nz(p.Industry), nz(p.SubIndustry),
			nz(p.Board), nz(p.BaeName), nz(p.Website), nz(p.Email), nz(p.Phone), nz(p.Address),
			nz(p.BusinessActivity), nz(p.ListingDate), nz(p.LogoURL), nz(p.Status), now)
	}
	br := tx.SendBatch(ctx, batch)
	for i := 0; i < batch.Len(); i++ {
		if _, err = br.Exec(); err != nil {
			_ = br.Close()
			return 0, err
		}
	}
	if err = br.Close(); err != nil {
		return 0, err
	}
	if err = tx.Commit(ctx); err != nil {
		return 0, err
	}
	if err = finishRunSimple(ctx, db, bid); err != nil {
		return 0, err
	}
	return len(profiles), nil
}

var errProfileEmpty = errors.New("profil kosong")
