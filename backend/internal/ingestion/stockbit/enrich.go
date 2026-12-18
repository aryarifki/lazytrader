package stockbit

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// accdist mapping from broker_api._ACC_MAP.
var accMap = map[string]struct {
	signal   string
	score    int
	readable string
}{
	"Big Acc":    {"STRONG_ACCUMULATION", 2, "strong accumulation"},
	"Small Acc":  {"ACCUMULATION", 1, "accumulation"},
	"Neutral":    {"NEUTRAL", 0, "neutral"},
	"Small Dist": {"DISTRIBUTION", -1, "distribution"},
	"Big Dist":   {"STRONG_DISTRIBUTION", -2, "strong distribution"},
}

func accdist(label string) (string, int, string) {
	if v, ok := accMap[label]; ok {
		return v.signal, v.score, v.readable
	}
	return "NEUTRAL", 0, "neutral"
}

func lbl(p float64) string {
	switch {
	case p >= 20:
		return "Big Acc"
	case p >= 5:
		return "Small Acc"
	case p <= -20:
		return "Big Dist"
	case p <= -5:
		return "Small Dist"
	default:
		return "Neutral"
	}
}

// RP mirrors broker_api._rp (rupiah shorthand) — used only in conclusion text.
func RP(v *float64) string {
	if v == nil {
		return "-"
	}
	a := math.Abs(*v)
	sign := ""
	if *v < 0 {
		sign = "-"
	}
	switch {
	case a >= 1e12:
		return fmt.Sprintf("%sRp %.2f T", sign, a/1e12)
	case a >= 1e9:
		return fmt.Sprintf("%sRp %.2f M", sign, a/1e9)
	case a >= 1e6:
		return fmt.Sprintf("%sRp %.2f Jt", sign, a/1e6)
	default:
		return fmt.Sprintf("%sRp %.0f", sign, a)
	}
}

// SynthesizeMD converts an order-trade/broker/distribution response into the
// internal marketdetector shape (port of _synthesize_md_from_distribution).
// avg5 == top5 here, exactly like the SMtracker fallback.
func SynthesizeMD(sym string, dist map[string]any, frm, to string) map[string]any {
	if dist == nil {
		return nil
	}
	if to == "" {
		to = frm
	}
	bv := asObj(dist["by_value"])
	topBuys := asArr(bv["top_broker_buy"])
	topSells := asArr(bv["top_broker_sell"])
	if len(topBuys) == 0 && len(topSells) == 0 {
		return nil
	}

	type party struct {
		code   string
		typ    string
		amount float64
	}
	toParty := func(items []any) []party {
		out := make([]party, 0, len(items))
		for _, it := range items {
			d := asObj(asObj(it)["detail"])
			code := str(d["code"])
			if code == "" {
				continue
			}
			typ := str(d["type"])
			if typ == "" {
				typ = "Lokal"
			}
			amt := num(d["amount"])
			if amt == nil {
				continue
			}
			out = append(out, party{code: code, typ: typ, amount: *amt})
		}
		return out
	}
	buyers := toParty(topBuys)
	sellers := toParty(topSells)
	if len(buyers) == 0 && len(sellers) == 0 {
		return nil
	}
	sort.Slice(buyers, func(i, j int) bool { return buyers[i].amount > buyers[j].amount })
	sort.Slice(sellers, func(i, j int) bool { return sellers[i].amount > sellers[j].amount })

	totalVal := 0.0
	for _, b := range buyers {
		totalVal += b.amount
	}
	sumTop := func(ps []party, n int) float64 {
		if n > len(ps) {
			n = len(ps)
		}
		s := 0.0
		for i := 0; i < n; i++ {
			s += ps[i].amount
		}
		return s
	}
	t1 := sumTop(buyers, 1) - sumTop(sellers, 1)
	t3 := sumTop(buyers, 3) - sumTop(sellers, 3)
	t5 := sumTop(buyers, 5) - sumTop(sellers, 5)
	pct := func(d float64) float64 {
		if totalVal > 0 {
			return d / totalVal * 100.0
		}
		return 0.0
	}
	p1, p3, p5 := pct(t1), pct(t3), pct(t5)
	acd := lbl(p5)

	buysJSON := make([]any, 0, len(buyers))
	for _, b := range buyers {
		buysJSON = append(buysJSON, map[string]any{
			"netbs_broker_code": b.code, "type": b.typ,
			"bval": fmt.Sprintf("%.6f", b.amount), "blot": "0", "freq": "1",
			"netbs_buy_avg_price": nil,
		})
	}
	sellsJSON := make([]any, 0, len(sellers))
	for _, s := range sellers {
		sellsJSON = append(sellsJSON, map[string]any{
			"netbs_broker_code": s.code, "type": s.typ,
			"sval": fmt.Sprintf("%.6f", -math.Abs(s.amount)), "slot": "0", "freq": "1",
			"netbs_sell_avg_price": nil,
		})
	}
	bandarAccdist := "Neutral"
	if t5 > 0 {
		bandarAccdist = "Acc"
	} else if t5 < 0 {
		bandarAccdist = "Dist"
	}
	return map[string]any{
		"from": frm, "to": to,
		"bandar_detector": map[string]any{
			"broker_accdist": bandarAccdist,
			"top1":           map[string]any{"accdist": lbl(p1), "amount": t1, "percent": p1, "vol": 0},
			"top3":           map[string]any{"accdist": lbl(p3), "amount": t3, "percent": p3, "vol": 0},
			"top5":           map[string]any{"accdist": acd, "amount": t5, "percent": p5, "vol": 0},
			"avg":            map[string]any{"accdist": acd, "amount": t5, "percent": p5, "vol": 0},
			"avg5":           map[string]any{"accdist": acd, "amount": t5, "percent": p5, "vol": 0},
			"total_buyer":    len(buyers), "total_seller": len(sellers),
			"value": totalVal, "volume": 0,
			"number_broker_buysell": len(buyers) - len(sellers),
		},
		"broker_summary": map[string]any{
			"brokers_buy": buysJSON, "brokers_sell": sellsJSON, "symbol": sym,
		},
	}
}

// Activity is one broker row for public/ingestion_shadow.broker_activity.
type Activity struct {
	Date            string
	Ticker          string
	BrokerCode      string
	ParticipantType *string
	BuyValue        float64
	SellValue       float64
	NetValue        float64
	BuyLot          float64
	SellLot         float64
	Frequency       int
	BuyAvgPrice     *float64
	SellAvgPrice    *float64
	FetchedAt       time.Time
}

// BuildActivities flattens broker_summary into per-broker rows.
// Fallback rows keep lot=0 but carry rupiah value (as in SMtracker).
func BuildActivities(sym string, md map[string]any, fetchedAt time.Time) []Activity {
	bs := asObj(md["broker_summary"])
	rowDate := str(md["to"])
	if rowDate == "" {
		rowDate = str(md["from"])
	}
	rows := map[string]*Activity{}
	get := func(code, typ string) *Activity {
		r, ok := rows[code]
		if !ok {
			t := typ
			r = &Activity{
				Date: rowDate, Ticker: sym, BrokerCode: code,
				ParticipantType: &t, FetchedAt: fetchedAt,
			}
			rows[code] = r
		} else if r.ParticipantType == nil || *r.ParticipantType == "" {
			t := typ
			r.ParticipantType = &t
		}
		return r
	}
	for _, item := range asArr(bs["brokers_buy"]) {
		b := asObj(item)
		code := str(b["netbs_broker_code"])
		if code == "" {
			continue
		}
		r := get(code, str(b["type"]))
		if v := num(b["bval"]); v != nil {
			r.BuyValue += *v
		}
		if v := num(b["blot"]); v != nil {
			r.BuyLot += *v
		}
		if v := num(b["freq"]); v != nil {
			r.Frequency += int(*v)
		}
		r.BuyAvgPrice = num(b["netbs_buy_avg_price"])
	}
	for _, item := range asArr(bs["brokers_sell"]) {
		b := asObj(item)
		code := str(b["netbs_broker_code"])
		if code == "" {
			continue
		}
		r := get(code, str(b["type"]))
		if v := num(b["sval"]); v != nil {
			r.SellValue += math.Abs(*v)
		}
		if v := num(b["slot"]); v != nil {
			r.SellLot += math.Abs(*v)
		}
		if v := num(b["freq"]); v != nil {
			r.Frequency += int(*v)
		}
		r.SellAvgPrice = num(b["netbs_sell_avg_price"])
	}
	out := make([]Activity, 0, len(rows))
	for _, r := range rows {
		r.NetValue = r.BuyValue - r.SellValue
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BrokerCode < out[j].BrokerCode })
	return out
}

// Flow is the bandar label for broker_flow. foreign_signal/conclusion_flow
// stay nil — both columns are dead in production (docs/SIGNAL_AUDIT.md).
type Flow struct {
	Date         string
	Ticker       string
	BandarSignal string
	BandarScore  int
	ForeignNet   float64
	LocalNet     float64
	GovNet       float64
	TotalValue   *float64
	Conclusion   string
	FetchedAt    time.Time
}

// BuildFlow derives the bandar signal from the stronger of avg5/top5 and
// computes foreign/local/gov net from broker "type" (port of _broker_section).
func BuildFlow(sym string, md map[string]any, fetchedAt time.Time) *Flow {
	bandar := asObj(md["bandar_detector"])
	bs := asObj(md["broker_summary"])
	sig5, score5, read5 := accdist(str(asObj(bandar["avg5"])["accdist"]))
	sigt, scoret, readt := accdist(str(asObj(bandar["top5"])["accdist"]))
	signal, score, readable := sig5, score5, read5
	if absInt(scoret) >= absInt(score5) {
		signal, score, readable = sigt, scoret, readt
	}
	foreignNet, localNet, govNet := 0.0, 0.0, 0.0
	// net_by_type in SMtracker sums broker "value" as-is: buyer bval is positive,
	// seller sval is already negative (fallback sets sval = -abs(amount)).
	addNet := func(items []any) {
		for _, item := range items {
			b := asObj(item)
			typ := str(b["type"])
			val := num(b["bval"])
			if val == nil {
				val = num(b["sval"])
			}
			if val == nil {
				continue
			}
			switch typ {
			case "Asing":
				foreignNet += *val
			case "Lokal":
				localNet += *val
			case "Pemerintah":
				govNet += *val
			}
		}
	}
	addNet(asArr(bs["brokers_buy"]))
	addNet(asArr(bs["brokers_sell"]))

	top5 := asObj(bandar["top5"])
	amount := num(top5["amount"])
	pct := num(top5["percent"])
	pctVal := 0.0
	if pct != nil {
		pctVal = *pct
	}
	amtStr := "-"
	if amount != nil {
		a := *amount
		amtStr = RP(&a)
	}
	fnetWord := "net buying"
	if foreignNet < 0 {
		fnetWord = "net selling"
	} else if foreignNet == 0 {
		fnetWord = "balanced"
	}
	absF := math.Abs(foreignNet)
	localForRP := localNet
	conclusion := fmt.Sprintf(
		"Large players (top 5 brokers) are flagged as %s (%s, %.1f%% of traded value). "+
			"Foreign flow is %s %s today; local flow is %s. "+
			"%v buying brokers versus %v selling brokers.",
		readable, amtStr, pctVal, fnetWord, RP(&absF), RP(&localForRP),
		bandar["totalBuyer"], bandar["totalSeller"])

	dateISO := str(md["to"])
	if dateISO == "" {
		dateISO = str(md["from"])
	}
	return &Flow{
		Date: dateISO, Ticker: sym, BandarSignal: signal, BandarScore: score,
		ForeignNet: foreignNet, LocalNet: localNet, GovNet: govNet,
		TotalValue: num(bandar["value"]), Conclusion: conclusion, FetchedAt: fetchedAt,
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// BandarLabel is a concise readable label for coverage reports.
func BandarLabel(md map[string]any) string {
	_, _, readable := accdist(str(asObj(asObj(md["bandar_detector"])["avg5"])["accdist"]))
	return strings.ToUpper(readable)
}
