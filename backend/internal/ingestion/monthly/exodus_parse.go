package monthly

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

type HolderRow struct {
	InvestorID      int64
	Name            string
	InvestorType    *string
	Classification  *string
	Location        *string
	Nationality     *string
	Domicile        *string
	Pct             *string
	TotalShares     *string
	Scrip           *string
	Scripless       *string
	PrevTotalShares *string
	PrevPct         *string
	ChangeShares    *string
	ChangePct       *string
	ChangeScrip     *string
	ChangeScripless *string
}

type HolderPeriod struct {
	Ticker             string
	CompanyID          int64
	ReportDate         string
	ReportDateLabel    *string
	HolderTotalShares  *string
	HolderTotalPct     *string
	HolderCount        int
	FirstAvailableDate *string
	LastAvailableDate  *string
	Source             string
	SourceEndpoint     string
}

type HolderRecord struct {
	Period    HolderPeriod
	Holders   []HolderRow
	FetchedAt time.Time
}

type CompanyMeta struct {
	Ticker, Name, Exchange, Sector, SubSector, Status, Country, SourceUpdatedAt *string
	CompanyID                                                                   int64
	Source, SourceEndpoint                                                      string
}

type CompositionItem struct {
	Position       int
	Label          string
	ItemKind       string
	Shares         *string
	Pct            *string
	PreviousShares *string
	PreviousPct    *string
	ColorLight     *string
	ColorDark      *string
}

type CompositionPeriod struct {
	Ticker             string
	ReportDate         string
	TotalShares        *string
	TotalScrip         *string
	TotalScripless     *string
	ScripPct           *string
	ScriplessPct       *string
	PreviousReportDate *string
	FirstAvailableDate *string
	LastAvailableDate  *string
	Source             string
	SourceEndpoint     string
}

type CompositionEntry struct {
	Period CompositionPeriod
	Items  []CompositionItem
}

type SkippedPeriod struct {
	ReportDate string
	Reason     string
}

type CompositionPayload struct {
	Ticker         string
	Periods        []CompositionEntry
	SkippedPeriods []SkippedPeriod
	FirstAvailable *string
	LastAvailable  *string
}

type ChartPoint struct {
	PointDate   string
	Label       *string
	Category    string
	Pct         *string
	Shares      *string
	TotalShares *string
	TotalPct    *string
	MapKey      string
}

type ChartPayload struct {
	Ticker         string
	ValueYear      int
	ShareholderTyp string
	LastUpdate     *string
	FirstAvailable *string
	LastAvailable  *string
	Points         []ChartPoint
}

type UBOOwner struct {
	Name        string
	PctTo       *string
	PctFrom     *string
	Subholdings string // JSONB payload
}

type UBOPayload struct {
	Ticker         string
	FromReportDate string
	ToReportDate   string
	Owners         []UBOOwner
	Source         string
	SourceEndpoint string
}

var compositionCategories = map[string]bool{
	"ASSOC/SOCIAL ORG": true, "BANK": true, "BROKERAGE FIRMS": true,
	"CAPITAL MARKET INST.": true, "CENTRAL BANK": true, "COOPERATIVES": true,
	"CORPORATE": true, "CV / LIMITED PARTNERSHIP": true, "EDUCATIONAL INSTITUTION": true,
	"EXCHANGE TRADED FUNDS": true, "FINANCIAL INSTITUTIONAL": true, "FIRM": true,
	"FOUNDATION": true, "GOVERNMENT": true, "HEDGE FUND": true, "INDIVIDUAL": true,
	"INSURANCE": true, "INTERNATIONAL ORGANIZATION": true, "INVESTMENT ADVISORS": true,
	"INVESTMENT MANAGER": true, "MUTUAL FUNDS": true, "PARTNERSHIP": true,
	"PENSION FUNDS": true, "PRIVATE BANK": true, "PRIVATE EQUITY": true,
	"SECURITIES COMPANY": true, "SOVEREIGN WEALTH FUND": true, "STATE OWNED COMPANY": true,
	"STATE OWNED ENTERPRISES": true, "TRUST": true, "TRUSTEE BANK": true, "VENTURE CAPITAL": true,
}

func compositionItemKind(label string) string {
	text := strings.Join(strings.Fields(strings.ToUpper(label)), " ")
	if compositionCategories[text] {
		return "category"
	}
	return "named_holder"
}

func ratOf(p *string) *big.Rat {
	if p == nil {
		return new(big.Rat)
	}
	r, ok := new(big.Rat).SetString(*p)
	if !ok {
		return new(big.Rat)
	}
	return r
}

func compositionPeriodIssue(period CompositionPeriod, items []CompositionItem) string {
	total := ratOf(period.TotalShares)
	if period.TotalShares == nil || total.Sign() <= 0 {
		return "total_shares tidak valid"
	}
	if len(items) == 0 {
		return "shares item tidak lengkap"
	}
	itemSum := new(big.Rat)
	for _, it := range items {
		if it.Shares == nil {
			return "shares item tidak lengkap"
		}
		itemSum.Add(itemSum, ratOf(it.Shares))
	}
	if itemSum.Sign() <= 0 {
		return "jumlah shares item nol"
	}
	pctSum := new(big.Rat)
	zero := big.NewRat(0, 1)
	maxPct := big.NewRat(1000001, 10000) // 100.0001
	hundred := big.NewRat(100, 1)
	for _, it := range items {
		if it.Pct == nil {
			return "percentage item tidak lengkap"
		}
		p := ratOf(it.Pct)
		if p.Cmp(zero) < 0 || p.Cmp(maxPct) > 0 {
			return "percentage item di luar 0..100"
		}
		pctSum.Add(pctSum, p)
	}
	if pctSum.Cmp(big.NewRat(99, 1)) < 0 || pctSum.Cmp(big.NewRat(101, 1)) > 0 {
		return "total percentage bukan ~100"
	}
	diff := new(big.Rat).Sub(itemSum, total)
	diff.Abs(diff)
	if diff.Cmp(new(big.Rat).Mul(total, big.NewRat(5, 100))) > 0 {
		return "total_shares tidak cocok dengan jumlah item"
	}
	if period.ScripPct != nil && period.ScriplessPct != nil {
		combined := new(big.Rat).Add(ratOf(period.ScripPct), ratOf(period.ScriplessPct))
		if combined.Cmp(big.NewRat(99, 1)) < 0 || combined.Cmp(hundred) > 0 && combined.Cmp(big.NewRat(101, 1)) > 0 {
			return "scrip+scripless bukan ~100"
		}
	}
	return ""
}

func parsePayload(payload map[string]any, ticker, reportDate string) (*HolderRecord, error) {
	data := asMap(payload["data"])
	if data == nil {
		return nil, errors.New("Payload tidak memiliki objek data")
	}
	symbol := strings.ToUpper(strings.TrimSpace(scalarString(data["symbol"])))
	if symbol != strings.ToUpper(ticker) {
		return nil, fmt.Errorf("Symbol payload %q tidak cocok dengan %q", symbol, ticker)
	}
	label := data["report_date"]
	if parsed := labelDate(label); parsed != "" && parsed != reportDate {
		return nil, fmt.Errorf("report_date payload tidak cocok dengan %s", reportDate)
	}
	holders := asList(data["holders"])
	if len(holders) == 0 {
		return nil, errors.New("Payload tidak memiliki holders")
	}
	companyID, ok := int64Of(data["id"])
	if data["id"] == nil || !ok {
		return nil, fmt.Errorf("company id tidak valid: %v", data["id"])
	}
	seen := map[int64]bool{}
	rows := make([]HolderRow, 0, len(holders))
	for _, hraw := range holders {
		holder := asMap(hraw)
		if holder == nil {
			return nil, errors.New("holder bukan objek")
		}
		investor := asMap(holder["investor"])
		if investor == nil {
			investor = map[string]any{}
		}
		investorID, ok := int64Of(investor["id"])
		if investor["id"] == nil || !ok {
			return nil, fmt.Errorf("investor.id tidak valid: %v", investor["id"])
		}
		if seen[investorID] {
			return nil, fmt.Errorf("investor.id duplikat dalam satu periode: %d", investorID)
		}
		seen[investorID] = true
		holding := asMap(holder["shareholding"])
		if holding == nil {
			holding = map[string]any{}
		}
		previous := asMap(holder["previous_shareholding"])
		if previous == nil {
			previous = map[string]any{}
		}
		change := asMap(holder["change"])
		if change == nil {
			change = map[string]any{}
		}
		changeScrip := any(nil)
		if cm := asMap(change["scrip"]); cm != nil {
			changeScrip = cm["absolute"]
		}
		changeScripless := any(nil)
		if cm := asMap(change["scripless"]); cm != nil {
			changeScripless = cm["absolute"]
		}
		rows = append(rows, HolderRow{
			InvestorID:      investorID,
			Name:            strings.TrimSpace(scalarString(investor["name"])),
			InvestorType:    strOrNil(raw(investor["investor_type"])),
			Classification:  strOrNil(raw(investor["investor_classification"])),
			Location:        strOrNil(raw(investor["location"])),
			Nationality:     strOrNil(raw(investor["nationality"])),
			Domicile:        strOrNil(raw(investor["domicile"])),
			Pct:             decStr(raw(holding["percentage"])),
			TotalShares:     decStr(raw(holding["total_shares"])),
			Scrip:           decStr(raw(holding["scrip"])),
			Scripless:       decStr(raw(holding["scripless"])),
			PrevTotalShares: decStr(raw(previous["total_shares"])),
			PrevPct:         decStr(raw(previous["percentage"])),
			ChangeShares:    decStr(raw(change["total_shares"])),
			ChangePct:       decStr(raw(change["percentage"])),
			ChangeScrip:     decStr(raw(changeScrip)),
			ChangeScripless: decStr(raw(changeScripless)),
		})
	}
	grand := asMap(data["grand_total"])
	if grand == nil {
		grand = map[string]any{}
	}
	period := HolderPeriod{
		Ticker:             strings.ToUpper(ticker),
		CompanyID:          companyID,
		ReportDate:         reportDate,
		ReportDateLabel:    strOrNil(label),
		HolderTotalShares:  decStr(raw(grand["total_shares"])),
		HolderTotalPct:     decStr(raw(grand["percentage"])),
		HolderCount:        len(rows),
		FirstAvailableDate: strOrNil(dateOnly(data["first_available_date"])),
		LastAvailableDate:  strOrNil(dateOnly(data["last_available_date"])),
		Source:             Source,
		SourceEndpoint:     fmt.Sprintf("/insider/shareholding/companies/%d?report_date=%s", companyID, reportDate),
	}
	return &HolderRecord{Period: period, Holders: rows, FetchedAt: time.Now().UTC()}, nil
}

func parseCompanyInfo(payload map[string]any, ticker string) (*CompanyMeta, error) {
	data := asMap(payload["data"])
	if data == nil {
		return nil, errors.New("Payload company info tidak memiliki objek data")
	}
	symbol := strings.ToUpper(strings.TrimSpace(scalarString(data["symbol"])))
	if symbol != strings.ToUpper(ticker) {
		return nil, fmt.Errorf("Symbol company info %q tidak cocok dengan %q", symbol, ticker)
	}
	companyID, ok := int64Of(data["id"])
	if data["id"] == nil || scalarString(data["id"]) == "" || !ok {
		return nil, fmt.Errorf("Company info id tidak valid: %v", data["id"])
	}
	return &CompanyMeta{
		Ticker:          strOrNil(strings.ToUpper(ticker)),
		CompanyID:       companyID,
		Name:            strOrNil(data["name"]),
		Exchange:        strOrNil(data["exchange"]),
		Sector:          strOrNil(data["sector"]),
		SubSector:       strOrNil(data["sub_sector"]),
		Status:          strOrNil(data["status"]),
		Country:         strOrNil(data["country"]),
		SourceUpdatedAt: strOrNil(data["updated"]),
		Source:          Source,
		SourceEndpoint:  fmt.Sprintf("/emitten/%s/info", strings.ToUpper(ticker)),
	}, nil
}

func parseCompositionPayload(payload map[string]any, ticker string) (*CompositionPayload, error) {
	data := asMap(payload["data"])
	if data == nil {
		return nil, errors.New("Payload composition tidak memiliki objek data")
	}
	periods := asList(data["periods"])
	if len(periods) == 0 {
		return nil, errors.New("Payload composition tidak memiliki periods")
	}
	out := &CompositionPayload{
		Ticker:         strings.ToUpper(ticker),
		FirstAvailable: strOrNil(dateOnly(data["first_available_date"])),
		LastAvailable:  strOrNil(dateOnly(data["last_available_date"])),
	}
	seen := map[string]bool{}
	for _, praw := range periods {
		period := asMap(praw)
		if period == nil {
			return nil, errors.New("Item periods composition bukan objek")
		}
		reportDate := dateOnly(period["report_date"])
		if reportDate == "" {
			return nil, errors.New("Composition period tanpa report_date")
		}
		if seen[reportDate] {
			return nil, fmt.Errorf("Composition period duplikat: %s", reportDate)
		}
		seen[reportDate] = true
		compositions := asList(period["compositions"])
		if compositions == nil {
			return nil, fmt.Errorf("Composition %s tidak memiliki compositions", reportDate)
		}
		items := make([]CompositionItem, 0, len(compositions))
		for pos, iraw := range compositions {
			item := asMap(iraw)
			if item == nil {
				return nil, fmt.Errorf("Composition item %s/%d bukan objek", reportDate, pos)
			}
			label := strings.TrimSpace(scalarString(item["label"]))
			if label == "" {
				return nil, fmt.Errorf("Composition item %s/%d tanpa label", reportDate, pos)
			}
			colors := asMap(item["colors"])
			var cl, cd *string
			if colors != nil {
				cl = strOrNil(colors["light"])
				cd = strOrNil(colors["dark"])
			}
			itemShares := decStr(raw(item["shares"]))
			itemPct := decStr(raw(item["percentage"]))
			items = append(items, CompositionItem{
				Position:       pos,
				Label:          label,
				ItemKind:       compositionItemKind(label),
				Shares:         itemShares,
				Pct:            itemPct,
				PreviousShares: decStr(raw(item["previous_shares"])),
				PreviousPct:    decStr(raw(item["previous_percentage"])),
				ColorLight:     cl,
				ColorDark:      cd,
			})
		}
		cp := CompositionPeriod{
			Ticker:             strings.ToUpper(ticker),
			ReportDate:         reportDate,
			TotalShares:        decStr(raw(period["total_shares"])),
			TotalScrip:         decStr(raw(period["total_scrip"])),
			TotalScripless:     decStr(raw(period["total_scripless"])),
			ScripPct:           decStr(raw(period["scrip_percentage"])),
			ScriplessPct:       decStr(raw(period["scripless_percentage"])),
			PreviousReportDate: strOrNil(dateOnly(period["previous_report_date"])),
			FirstAvailableDate: out.FirstAvailable,
			LastAvailableDate:  out.LastAvailable,
			Source:             Source,
			SourceEndpoint:     fmt.Sprintf("/insider/shareholding/composition/companies/%s", strings.ToUpper(ticker)),
		}
		if issue := compositionPeriodIssue(cp, items); issue != "" {
			out.SkippedPeriods = append(out.SkippedPeriods, SkippedPeriod{ReportDate: reportDate, Reason: issue})
			continue
		}
		out.Periods = append(out.Periods, CompositionEntry{Period: cp, Items: items})
	}
	if len(out.Periods) == 0 {
		var reasons []string
		for _, s := range out.SkippedPeriods {
			reasons = append(reasons, fmt.Sprintf("%s: %s", s.ReportDate, s.Reason))
		}
		return nil, fmt.Errorf("Payload composition tidak memiliki periods valid (%s)", strings.Join(reasons, "; "))
	}
	return out, nil
}

func parseChartPayload(payload map[string]any, ticker string, valueYear int) (*ChartPayload, error) {
	data := asMap(payload["data"])
	if data == nil {
		return nil, errors.New("Payload chart tidak memiliki objek data")
	}
	legend := asList(data["legend"])
	if len(legend) == 0 {
		return nil, errors.New("Payload chart tidak memiliki legend")
	}
	summaryByDate := map[string]map[string]any{}
	if summary := asList(data["summary"]); summary != nil {
		for _, sraw := range summary {
			row := asMap(sraw)
			if row == nil {
				continue
			}
			if pd := chartDate(row["unix_date"], row["date"]); pd != "" {
				summaryByDate[pd] = row
			}
		}
	}
	var points []ChartPoint
	seen := map[string]bool{}
	for _, sraw := range legend {
		series := asMap(sraw)
		if series == nil {
			return nil, errors.New("Chart legend item bukan objek")
		}
		category := strings.TrimSpace(scalarString(series["item_name"]))
		if category == "" {
			return nil, errors.New("Chart legend item tanpa item_name")
		}
		chartData := asList(series["chart_data"])
		if chartData == nil {
			return nil, fmt.Errorf("Chart legend %q tidak memiliki chart_data", category)
		}
		for _, praw := range chartData {
			point := asMap(praw)
			if point == nil {
				return nil, fmt.Errorf("Chart point %q bukan objek", category)
			}
			pd := chartDate(point["unix_date"], point["date"])
			if pd == "" {
				return nil, fmt.Errorf("Chart point %q tanpa tanggal valid", category)
			}
			key := pd + "|" + strings.ToUpper(category)
			if seen[key] {
				continue
			}
			seen[key] = true
			total := summaryByDate[pd]
			if total == nil {
				total = map[string]any{}
			}
			points = append(points, ChartPoint{
				PointDate:   pd,
				Label:       strOrNil(point["date"]),
				Category:    category,
				Pct:         decStr(point["value"]),
				Shares:      decStr(raw(point["shares"])),
				TotalShares: decStr(raw(total["shares"])),
				TotalPct:    decStr(raw(total["percentage"])),
				MapKey:      key,
			})
		}
	}
	if len(points) == 0 {
		return nil, errors.New("Payload chart tidak memiliki titik data")
	}
	return &ChartPayload{
		Ticker:         strings.ToUpper(ticker),
		ValueYear:      valueYear,
		ShareholderTyp: "all",
		LastUpdate:     strOrNil(data["last_update"]),
		FirstAvailable: strOrNil(monthDate(data["first_available_date"])),
		LastAvailable:  strOrNil(monthDate(data["last_available_date"])),
		Points:         points,
	}, nil
}

func parseUBOPayload(payload map[string]any, ticker string) (*UBOPayload, error) {
	data := asMap(payload["data"])
	if data == nil {
		return nil, errors.New("Payload UBO tidak memiliki objek data")
	}
	symbol := strings.ToUpper(strings.TrimSpace(scalarString(data["company_symbol"])))
	if symbol != "" && symbol != strings.ToUpper(ticker) {
		return nil, fmt.Errorf("UBO company_symbol %q tidak cocok dengan %q", symbol, ticker)
	}
	toDate := dateOnly(data["to_report_date"])
	fromDate := dateOnly(data["from_report_date"])
	if fromDate == "" || toDate == "" {
		return nil, errors.New("UBO tidak memiliki from_report_date/to_report_date")
	}
	ownersRaw := asList(data["owners"])
	owners := make([]UBOOwner, 0, len(ownersRaw))
	seen := map[string]bool{}
	for _, oraw := range ownersRaw {
		owner := asMap(oraw)
		if owner == nil {
			return nil, errors.New("UBO owner bukan objek")
		}
		name := strings.TrimSpace(scalarString(owner["name"]))
		if name == "" {
			return nil, errors.New("UBO owner tanpa name")
		}
		if seen[name] {
			return nil, fmt.Errorf("UBO owner duplikat: %s", name)
		}
		seen[name] = true
		pct := asMap(owner["ownership_percentage"])
		var pctTo, pctFrom map[string]any
		if pct != nil {
			pctTo = asMap(pct["to"])
			pctFrom = asMap(pct["from"])
		}
		subs := make([]map[string]any, 0)
		for _, sraw := range asList(owner["subholdings"]) {
			sub := asMap(sraw)
			if sub == nil {
				continue
			}
			subPct := asMap(sub["ownership_percentage"])
			var subTo map[string]any
			if subPct != nil {
				subTo = asMap(subPct["to"])
			}
			subVal := decStr(raw(subTo))
			var pctF any
			if subVal != nil {
				var f float64
				fmt.Sscanf(*subVal, "%f", &f)
				pctF = f
			}
			subs = append(subs, map[string]any{
				"name":   strings.TrimSpace(scalarString(sub["name"])),
				"pct_to": pctF,
			})
		}
		subJSON, _ := json.Marshal(subs)
		owners = append(owners, UBOOwner{
			Name:        name,
			PctTo:       decStr(raw(pctTo)),
			PctFrom:     decStr(raw(pctFrom)),
			Subholdings: string(subJSON),
		})
	}
	return &UBOPayload{
		Ticker:         strings.ToUpper(ticker),
		FromReportDate: fromDate,
		ToReportDate:   toDate,
		Owners:         owners,
		Source:         Source,
		SourceEndpoint: fmt.Sprintf("/insider/shareholding/ubo/companies/%s", strings.ToUpper(ticker)),
	}, nil
}
