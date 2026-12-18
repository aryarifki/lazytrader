package derive

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SourceCTS is the provenance tag for values derived from CTS gross broker
// matrices plus IDX prices (estimated rupiah = lot * 100 * ref price).
const SourceCTS = "cts_derived"

// SourceStockbit marks rows written by the Stockbit enrichment path. Derived
// writes never overwrite these (Stockbit carries real rupiah and avg prices).
const SourceStockbit = "stockbit"

// accMap mirrors the Stockbit/CTS accumulation label contract
// (docs/SIGNAL_DEFINITIONS.md).
var accMap = map[string]struct {
	signal string
	score  int
}{
	"Big Acc":    {"STRONG_ACCUMULATION", 2},
	"Small Acc":  {"ACCUMULATION", 1},
	"Neutral":    {"NEUTRAL", 0},
	"Small Dist": {"DISTRIBUTION", -1},
	"Big Dist":   {"STRONG_DISTRIBUTION", -2},
}

// BandarLabel maps a top-5 net percentage to the accumulation label.
func BandarLabel(pct float64) string {
	switch {
	case pct >= 20:
		return "Big Acc"
	case pct >= 5:
		return "Small Acc"
	case pct <= -20:
		return "Big Dist"
	case pct <= -5:
		return "Small Dist"
	default:
		return "Neutral"
	}
}

// SignalScore returns the canonical signal name and numeric score for a label.
func SignalScore(label string) (string, int) {
	if v, ok := accMap[label]; ok {
		return v.signal, v.score
	}
	return "NEUTRAL", 0
}

// BrokerRow is one broker_activity row as used by the derivation.
type BrokerRow struct {
	Ticker   string
	Broker   string
	BuyLot   float64
	SellLot  float64
	BuyValue float64
	SellValue float64
	Foreign  bool
}

// PriceRef is the per-share reference price for one ticker on the trade date.
type PriceRef struct {
	Close  float64
	Volume float64
	Value  float64
}

// RefPrice returns the same reference price SMtracker uses: value/volume when
// both are positive, otherwise the close.
func (p PriceRef) RefPrice() float64 {
	if p.Volume > 0 && p.Value > 0 {
		return p.Value / p.Volume
	}
	return p.Close
}

// FlowRow is the derived broker_flow row.
type FlowRow struct {
	Ticker      string
	Bandar      string
	BandarScore int
	ForeignNet  float64
	LocalNet    float64
	TotalValue  float64
	Top5Pct     float64
	Conclusion  string
}

// DeriveFlow computes broker_flow rows from CTS lots and IDX prices.
//
// Honest deviations from the Stockbit path (documented in docs/STAGE4_REPORT.md):
//   - rupiah is an estimate: lot * 100 * ref price, not the real traded value.
//   - gov_net_broker is NULL: public.broker_taxonomy has no "government" flag.
//   - local_net_broker = non-foreign broker net (local + gov combined).
//   - foreign_signal / conclusion_flow are left NULL: dead columns in production
//     (docs/SIGNAL_AUDIT.md), never populated upstream.
func DeriveFlow(tickers []string, rows []BrokerRow, prices map[string]PriceRef) []FlowRow {
	type agg struct {
		buy  map[string]float64
		sell map[string]float64
		net  map[string]float64
		fnet float64
	}
	byTicker := make(map[string]*agg, len(tickers))
	for _, tk := range tickers {
		byTicker[tk] = &agg{buy: map[string]float64{}, sell: map[string]float64{}, net: map[string]float64{}}
	}
	for _, r := range rows {
		a, ok := byTicker[r.Ticker]
		if !ok {
			continue
		}
		px := prices[r.Ticker].RefPrice()
		buyLot, sellLot := r.BuyLot, r.SellLot
		// Fallback: Stockbit rows may carry value without lots.
		if buyLot <= 0 && r.BuyValue > 0 && px > 0 {
			buyLot = math.Round(r.BuyValue/(px*100)*100) / 100
		}
		if sellLot <= 0 && r.SellValue > 0 && px > 0 {
			sellLot = math.Round(r.SellValue/(px*100)*100) / 100
		}
		if px <= 0 {
			px = 0
		}
		buyAmt := buyLot * 100 * px
		sellAmt := sellLot * 100 * px
		if buyAmt > 0 {
			a.buy[r.Broker] += buyAmt
		}
		if sellAmt > 0 {
			a.sell[r.Broker] += sellAmt
		}
		a.net[r.Broker] += buyAmt - sellAmt
		if r.Foreign {
			a.fnet += buyAmt - sellAmt
		}
	}
	out := make([]FlowRow, 0, len(byTicker))
	for _, tk := range tickers {
		a := byTicker[tk]
		total := 0.0
		for _, v := range a.buy {
			total += v
		}
		if total <= 0 && len(a.sell) == 0 {
			continue
		}
		top5Buy := topN(a.buy, 5)
		top5Sell := topN(a.sell, 5)
		diff := top5Buy - top5Sell
		pct := 0.0
		if total > 0 {
			pct = diff / total * 100
		}
		label := BandarLabel(pct)
		signal, score := SignalScore(label)
		localNet := 0.0
		for _, v := range a.net {
			localNet += v
		}
		localNet -= a.fnet
		// Conclusion text keeps the exact token shape parity compares on.
		readable := map[string]string{
			"Big Acc": "strong accumulation", "Small Acc": "accumulation",
			"Neutral": "neutral", "Small Dist": "distribution", "Big Dist": "strong distribution",
		}[label]
		nb, ns := len(a.buy), len(a.sell)
		conclusion := fmt.Sprintf(
			"Large players (top 5 brokers) are flagged as %s (%s, %.1f%% of traded value). "+
				"Foreign flow is %s %s today; local flow is %s. %d buying brokers versus %d selling brokers.",
			readable, RP(diff), pct, fnetWord(a.fnet), RP(math.Abs(a.fnet)),
			RP(total-a.fnet), nb, ns)
		totalValue := prices[tk].Value
		if totalValue <= 0 {
			totalValue = total
		}
		out = append(out, FlowRow{
			Ticker: tk, Bandar: signal, BandarScore: score,
			ForeignNet: a.fnet, LocalNet: localNet,
			TotalValue: totalValue, Top5Pct: math.Round(pct*10000) / 10000,
			Conclusion: conclusion,
		})
	}
	return out
}

func fnetWord(v float64) string {
	switch {
	case v < 0:
		return "net selling"
	case v > 0:
		return "net buying"
	default:
		return "balanced"
	}
}

func topN(m map[string]float64, n int) float64 {
	if len(m) == 0 {
		return 0
	}
	vals := make([]float64, 0, len(m))
	for _, v := range m {
		vals = append(vals, v)
	}
	sort.Sort(sort.Reverse(sort.Float64Slice(vals)))
	sum := 0.0
	for i := 0; i < len(vals) && i < n; i++ {
		sum += vals[i]
	}
	return sum
}

// RP mirrors the rupiah shorthand used in conclusion text (SMtracker broker_api._rp).
func RP(v float64) string {
	a := math.Abs(v)
	sign := ""
	if v < 0 {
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

// ActiveTickers returns the tickers that actually traded on the date
// (volume > 0), matching the coverage gate definition.
func ActiveTickers(ctx context.Context, db *pgxpool.Pool, date time.Time) ([]string, error) {
	rows, err := db.Query(ctx, `
		SELECT ticker FROM public.prices
		WHERE date = $1 AND volume > 0 AND ticker ~ '^[A-Z]{4}$'
		ORDER BY ticker`, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var tk string
		if err := rows.Scan(&tk); err != nil {
			return nil, err
		}
		out = append(out, strings.ToUpper(tk))
	}
	return out, rows.Err()
}

// LoadPrices loads reference prices for a trade date.
func LoadPrices(ctx context.Context, db *pgxpool.Pool, date time.Time) (map[string]PriceRef, error) {
	rows, err := db.Query(ctx, `
		SELECT ticker, COALESCE(close,0)::float8, COALESCE(volume,0)::float8, COALESCE(value,0)::float8
		FROM public.prices WHERE date = $1`, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]PriceRef{}
	for rows.Next() {
		var tk string
		var p PriceRef
		if err := rows.Scan(&tk, &p.Close, &p.Volume, &p.Value); err != nil {
			return nil, err
		}
		out[strings.ToUpper(tk)] = p
	}
	return out, rows.Err()
}

// LoadBrokerActivity loads broker rows for a date, resolving the foreign flag
// from public.broker_taxonomy.
func LoadBrokerActivity(ctx context.Context, db *pgxpool.Pool, date time.Time) ([]BrokerRow, error) {
	rows, err := db.Query(ctx, `
		SELECT a.ticker,
		       a.broker_code,
		       COALESCE(a.buy_lot,0)::float8,
		       COALESCE(a.sell_lot,0)::float8,
		       COALESCE(a.buy_value,0)::float8,
		       COALESCE(a.sell_value,0)::float8,
		       COALESCE(t.is_foreign,false)
		FROM public.broker_activity a
		LEFT JOIN public.broker_taxonomy t ON t.code = a.broker_code
		WHERE a.date = $1`, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BrokerRow{}
	for rows.Next() {
		var r BrokerRow
		if err := rows.Scan(&r.Ticker, &r.Broker, &r.BuyLot, &r.SellLot,
			&r.BuyValue, &r.SellValue, &r.Foreign); err != nil {
			return nil, err
		}
		r.Ticker = strings.ToUpper(r.Ticker)
		out = append(out, r)
	}
	return out, rows.Err()
}

// WriteFlows upserts derived broker_flow rows. Rows already owned by Stockbit
// are never overwritten (real rupiah values win over estimates).
func WriteFlows(ctx context.Context, db *pgxpool.Pool, date time.Time, flows []FlowRow, fetchedAt time.Time) (int, error) {
	if len(flows) == 0 {
		return 0, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const sql = `
		INSERT INTO public.broker_flow
		  (date, ticker, bandar_signal, bandar_signal_score, foreign_net_broker,
		   local_net_broker, gov_net_broker, foreign_net_flow, domestic_net_flow,
		   total_value, foreign_signal, conclusion_broker, conclusion_flow,
		   fetched_at, source, source_fetched_at)
		VALUES ($1,$2,$3,$4,$5,$6,NULL,NULL,NULL,$7,NULL,$8,NULL,$9,'` + SourceCTS + `',$9)
		ON CONFLICT (date, ticker) DO UPDATE SET
			bandar_signal = EXCLUDED.bandar_signal,
			bandar_signal_score = EXCLUDED.bandar_signal_score,
			foreign_net_broker = EXCLUDED.foreign_net_broker,
			local_net_broker = EXCLUDED.local_net_broker,
			total_value = EXCLUDED.total_value,
			conclusion_broker = EXCLUDED.conclusion_broker,
			fetched_at = EXCLUDED.fetched_at,
			source = EXCLUDED.source,
			source_fetched_at = EXCLUDED.source_fetched_at
		WHERE public.broker_flow.source IS DISTINCT FROM '` + SourceStockbit + `'
		  AND public.broker_flow.source IS DISTINCT FROM 'stockbit_legacy'
		  AND COALESCE(public.broker_flow.total_value, 0) = 0`

	batch := &pgx.Batch{}
	for _, f := range flows {
		batch.Queue(sql, date, f.Ticker, f.Bandar, f.BandarScore, f.ForeignNet,
			f.LocalNet, f.TotalValue, f.Conclusion, fetchedAt)
	}
	br := tx.SendBatch(ctx, batch)
	if err := br.Close(); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(flows), nil
}

// DeriveBrokerFlow runs the full derivation for one trade date and reports
// coverage against the active-ticker denominator.
func DeriveBrokerFlow(ctx context.Context, db *pgxpool.Pool, date time.Time) (written, active int, err error) {
	activeTickers, err := ActiveTickers(ctx, db, date)
	if err != nil {
		return 0, 0, err
	}
	prices, err := LoadPrices(ctx, db, date)
	if err != nil {
		return 0, 0, err
	}
	rows, err := LoadBrokerActivity(ctx, db, date)
	if err != nil {
		return 0, 0, err
	}
	// Derive only for tickers that have activity on that date.
	have := make(map[string]struct{}, len(rows))
	for _, r := range rows {
		have[r.Ticker] = struct{}{}
	}
	targets := make([]string, 0, len(activeTickers))
	for _, tk := range activeTickers {
		if _, ok := have[tk]; ok {
			targets = append(targets, tk)
		}
	}
	flows := DeriveFlow(targets, rows, prices)
	n, err := WriteFlows(ctx, db, date, flows, time.Now().UTC())
	return n, len(activeTickers), err
}
