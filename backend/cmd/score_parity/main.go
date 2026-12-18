// Command score_parity compares MMD AI Score / Explorer bucket on the same
// tickers using production broker maps (Stockbit-backed) vs CTS-derived maps
// from ingestion_shadow. It writes only a JSON report; no DB writes.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"sort"
	"time"

	"github.com/aryarifki/lazytrader/backend/internal/domains/terminal/mmd"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type report struct {
	Date          string   `json:"date"`
	Tickers       int      `json:"tickers"`
	ScoreShifted  int      `json:"score_shifted_tickers"`
	BucketChanged int      `json:"bucket_changed_tickers"`
	MeanAbsDelta  float64  `json:"mean_abs_score_delta"`
	Details       []detail `json:"details"`
	Note          string   `json:"note"`
}

type detail struct {
	Ticker         string `json:"ticker"`
	StockbitScore  int    `json:"stockbit_score"`
	CTSScore       int    `json:"cts_score"`
	Delta          int    `json:"delta"`
	StockbitBucket string `json:"stockbit_bucket"`
	CTSBucket      string `json:"cts_bucket"`
	StockbitResume string `json:"stockbit_resume"`
	CTSResume      string `json:"cts_resume"`
}

func bucket(label string) string {
	for _, l := range []string{"Normal Acc", "Big Acc", "Massive Acc"} {
		if label == l {
			return "Akumulasi"
		}
	}
	for _, l := range []string{"Normal Dist", "Big Dist", "Massive Dist"} {
		if label == l {
			return "Distribusi"
		}
	}
	return "Undetected"
}

func loadCandles(ctx context.Context, db *pgxpool.Pool, ticker string) ([]mmd.DailyCandle, error) {
	rows, err := db.Query(ctx, `
		SELECT date_iso, date_str, file_name, open, high, low, close, volume, prev, tavg,
		       net_volume, buy_brokers, sell_brokers
		FROM terminal_engine.mmd_daily_candles WHERE ticker=$1 ORDER BY date_iso ASC`, ticker)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []mmd.DailyCandle{}
	for rows.Next() {
		var c mmd.DailyCandle
		var dt time.Time
		var buyJSON, sellJSON []byte
		if err := rows.Scan(&dt, &c.DateStr, &c.FileName, &c.Open, &c.High, &c.Low,
			&c.Close, &c.Volume, &c.Prev, &c.Tavg, &c.NetVolume, &buyJSON, &sellJSON); err != nil {
			return nil, err
		}
		c.DateISO = dt.Format("2006-01-02")
		if len(buyJSON) > 0 {
			_ = json.Unmarshal(buyJSON, &c.BuyBrokers)
		}
		if len(sellJSON) > 0 {
			_ = json.Unmarshal(sellJSON, &c.SellBrokers)
		}
		if c.BuyBrokers == nil {
			c.BuyBrokers = map[string]float64{}
		}
		if c.SellBrokers == nil {
			c.SellBrokers = map[string]float64{}
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// brokerMaps builds buy/sell broker lot maps from a source table.
// Stockbit public.broker_activity stores NET lot per broker: a buy or a sell
// side is positive, matching populate_real_mmd_v2.py's GREATEST(lot,0) rule.
// CTS shadow stores GROSS lot: net = buy - sell before applying the same rule.
func brokerMaps(ctx context.Context, db *pgxpool.Pool, table, dateISO, ticker string) (map[string]float64, map[string]float64, error) {
	netExpr := "GREATEST(COALESCE(buy_lot,0),0), GREATEST(COALESCE(sell_lot,0),0)"
	if table == "ingestion_shadow.broker_activity" {
		netExpr = "GREATEST(COALESCE(buy_lot,0) - COALESCE(sell_lot,0), 0), GREATEST(COALESCE(sell_lot,0) - COALESCE(buy_lot,0), 0)"
	}
	q := fmt.Sprintf(`
		SELECT broker_code, %s
		FROM %s
		WHERE date=$1 AND ticker=$2`, netExpr, table)
	rows, err := db.Query(ctx, q, dateISO, ticker)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	buy := map[string]float64{}
	sell := map[string]float64{}
	for rows.Next() {
		var code string
		var b, s float64
		if err := rows.Scan(&code, &b, &s); err != nil {
			return nil, nil, err
		}
		if b > 0 {
			buy[code] = b
		}
		if s > 0 {
			sell[code] = s
		}
	}
	return buy, sell, rows.Err()
}

func withBrokerMaps(candles []mmd.DailyCandle, iso string, buy, sell map[string]float64) []mmd.DailyCandle {
	out := make([]mmd.DailyCandle, len(candles))
	copy(out, candles)
	found := false
	for i := range out {
		if out[i].DateISO == iso {
			out[i].BuyBrokers = buy
			out[i].SellBrokers = sell
			found = true
		}
	}
	if !found {
		return nil
	}
	return out
}

func analyze(candles []mmd.DailyCandle, day time.Time) (*mmd.AnalysisResult, bool) {
	if len(candles) == 0 {
		return nil, false
	}
	return mmd.ComputeMMDAnalysis(mmd.AnalysisInput{
		Ticker:            candles[len(candles)-1].DateISO,
		Candles:           candles,
		AllHistoryCandles: candles,
		Today:             day,
	})
}

func main() {
	dateFlag := flag.String("date", "2026-12-17", "trade date YYYY-MM-DD")
	tickersFlag := flag.String("tickers", "", "comma-separated tickers (default: top by volume that day)")
	limit := flag.Int("limit", 40, "max tickers when auto-selecting")
	out := flag.String("json-out", "", "report path")
	flag.Parse()

	ctx := context.Background()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		log.Fatal("DATABASE_URL required")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()

	tradeDate, err := time.Parse("2006-01-02", *dateFlag)
	if err != nil {
		log.Fatal(err)
	}
	iso := tradeDate.Format("2006-01-02")

	tickers := []string{}
	if *tickersFlag != "" {
		for _, t := range splitComma(*tickersFlag) {
			tickers = append(tickers, t)
		}
	} else {
		rows, err := pool.Query(ctx, `
			SELECT p.ticker FROM public.prices p
			JOIN (SELECT DISTINCT ticker FROM public.broker_activity WHERE date=$1) s
			  ON s.ticker=p.ticker
			JOIN (SELECT DISTINCT ticker FROM ingestion_shadow.broker_activity WHERE date=$1) c
			  ON c.ticker=p.ticker
			WHERE p.date=$1 AND p.volume>0 AND p.value>0
			ORDER BY p.value DESC LIMIT $2`, iso, *limit)
		if err != nil {
			log.Fatal(err)
		}
		for rows.Next() {
			var t string
			_ = rows.Scan(&t)
			tickers = append(tickers, t)
		}
		rows.Close()
	}

	r := report{Date: iso, Tickers: len(tickers), Note: "Both sides use identical OHLCV candles from mmd_daily_candles; only that day's broker maps differ (Stockbit public.broker_activity net lot vs CTS ingestion_shadow gross->net). GroupPerf/T5 nil (C4=0)."}
	var sumAbs float64
	for _, tk := range tickers {
		candles, err := loadCandles(ctx, pool, tk)
		if err != nil || len(candles) == 0 {
			continue
		}
		sbBuy, sbSell, err := brokerMaps(ctx, pool, "public.broker_activity", iso, tk)
		if err != nil || (len(sbBuy) == 0 && len(sbSell) == 0) {
			continue
		}
		ctsBuy, ctsSell, err := brokerMaps(ctx, pool, "ingestion_shadow.broker_activity", iso, tk)
		if err != nil || (len(ctsBuy) == 0 && len(ctsSell) == 0) {
			continue
		}
		sbCandles := withBrokerMaps(candles, iso, sbBuy, sbSell)
		ctsCandles := withBrokerMaps(candles, iso, ctsBuy, ctsSell)
		if sbCandles == nil || ctsCandles == nil {
			continue
		}
		base, ok := analyze(sbCandles, tradeDate)
		if !ok {
			continue
		}
		alt, ok := analyze(ctsCandles, tradeDate)
		if !ok {
			continue
		}
		delta := alt.AIScore - base.AIScore
		d := absInt(delta)
		sumAbs += float64(d)
		if delta != 0 {
			r.ScoreShifted++
		}
		sb, cb := bucket(base.Resume.Label), bucket(alt.Resume.Label)
		if sb != cb {
			r.BucketChanged++
		}
		r.Details = append(r.Details, detail{
			Ticker: tk, StockbitScore: base.AIScore, CTSScore: alt.AIScore, Delta: delta,
			StockbitBucket: sb, CTSBucket: cb,
			StockbitResume: base.Resume.Label, CTSResume: alt.Resume.Label,
		})
	}
	if r.Tickers > 0 {
		r.MeanAbsDelta = sumAbs / float64(r.Tickers)
	}
	sort.Slice(r.Details, func(i, j int) bool {
		if r.Details[i].Delta != r.Details[j].Delta {
			return absInt(r.Details[i].Delta) > absInt(r.Details[j].Delta)
		}
		return r.Details[i].Ticker < r.Details[j].Ticker
	})

	payload, _ := json.MarshalIndent(r, "", "  ")
	fmt.Println(string(payload))
	if *out != "" {
		if err := os.WriteFile(*out, payload, 0644); err != nil {
			log.Fatal(err)
		}
	}
	_ = pgx.ErrNoRows // keep import stable if query changes
}

func splitComma(s string) []string {
	out := []string{}
	cur := ""
	for _, c := range s {
		if c == ',' {
			if cur != "" {
				out = append(out, cur)
			}
			cur = ""
			continue
		}
		cur += string(c)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
