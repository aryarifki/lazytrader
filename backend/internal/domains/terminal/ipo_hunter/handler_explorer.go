package ipohunter

// handler_explorer.go — endpoint Explorer (normal/advanced/bigPlayer) dan
// candle realtime untuk modul IPO Hunter.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aryarifki/lazytrader/backend/internal/core/httpx"
	"github.com/aryarifki/lazytrader/backend/internal/domains/terminal/shared"
	"github.com/go-chi/chi/v5"
)

// ─────────────────────────── criteria metadata ───────────────────────────

// ExplorerCriteriaResponse memuat registry kriteria untuk UI.
type ExplorerCriteriaResponse struct {
	Advanced []AdvancedCriterion `json:"advanced"`
	Normal   []NormalCriterion   `json:"normal"`
	Buckets  ExplorerBuckets     `json:"buckets"`
	PriceMoves []ExplorerOption  `json:"price_moves"`
}

// NormalCriterion satu opsi dropdown Normal.
type NormalCriterion struct {
	Key   string          `json:"key"`
	Label string          `json:"label"`
	Groups []ExplorerOption `json:"groups"`
}

// ExplorerOption opsi generik (value + label).
type ExplorerOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// ExplorerBuckets daftar bucket volume untuk tiap kategori.
type ExplorerBuckets struct {
	Normal   []ExplorerOption `json:"normal"`
	Advanced []ExplorerOption `json:"advanced"`
}

// GetExplorerCriteria mengembalikan registry kriteria Explorer.
func (h *Handler) GetExplorerCriteria(w http.ResponseWriter, r *http.Request) {
	body, status, detail, err := shared.GetOrComputeCached(r.Context(), h.Cache, "ipo_hunter_explorer_criteria", 3600*time.Second, func(ctx context.Context) (any, int, string, error) {
		result := ExplorerCriteriaResponse{
			Advanced: AdvancedCriteria,
			Normal: []NormalCriterion{
				{Key: "resume", Label: "Result", Groups: groupOptions(accDistGroups)},
				{Key: "bandarAction", Label: "Buyer x Seller", Groups: groupOptions(accDistGroups)},
				{Key: "pengendaliAction", Label: "Broker Pengendali / Konglomerasi", Groups: groupOptions(accDistGroups)},
				{Key: "retailAction", Label: "Retail Action", Groups: groupOptions(buySellGroups)},
			},
			Buckets: ExplorerBuckets{
				Normal: []ExplorerOption{
					{Value: "lt5", Label: "< 5 M"},
					{Value: "b5_20", Label: "5 M – 20 M"},
					{Value: "b20_50", Label: "20 M – 50 M"},
					{Value: "b50_100", Label: "50 M – 100 M"},
					{Value: "b100_200", Label: "100 M – 200 M"},
					{Value: "gt200", Label: "> 200 M"},
				},
				Advanced: []ExplorerOption{
					{Value: "lt5", Label: "< 5 M"},
					{Value: "b5_100", Label: "5 M – 100 M"},
					{Value: "gt100", Label: "> 100 M"},
				},
			},
			PriceMoves: []ExplorerOption{
				{Value: "naik", Label: "Naik (>1%)"},
				{Value: "sideways", Label: "Sideways (-1%..1%)"},
				{Value: "turun", Label: "Turun (<-1%)"},
			},
		}
		return map[string]any{"success": true, "data": result}, http.StatusOK, "", nil
	})
	if err != nil || (status != 0 && status != http.StatusOK) {
		httpx.WriteError(w, status, detail)
		return
	}
	shared.WriteCachedTerminalJSON(w, body)
}

func groupOptions(groups map[string][]string) []ExplorerOption {
	order := []string{"Akumulasi", "Undetected", "Distribusi"}
	if _, ok := groups["Buy"]; ok {
		order = []string{"Buy", "Undetected", "Sell"}
	}
	out := make([]ExplorerOption, 0, len(order))
	for _, name := range order {
		if members, ok := groups[name]; ok {
			out = append(out, ExplorerOption{Value: name, Label: name + " (" + strings.Join(members, ", ") + ")"})
		}
	}
	return out
}

// ─────────────────────────── scan ───────────────────────────

// GetExplorer menjalankan scan Explorer untuk universe IPO.
func (h *Handler) GetExplorer(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	category := NormalizeExplorerCategory(q.Get("category"))
	criteria := strings.TrimSpace(q.Get("criteria"))
	group := strings.TrimSpace(q.Get("group"))
	bucket := strings.TrimSpace(q.Get("bucket"))
	priceMoveRaw := strings.TrimSpace(q.Get("price_move"))
	loRaw := strings.TrimSpace(q.Get("lo"))
	hiRaw := strings.TrimSpace(q.Get("hi"))

	var lo, hi *time.Time
	if loRaw != "" {
		dt, ok := ParseISODate(loRaw)
		if !ok {
			httpx.WriteError(w, http.StatusUnprocessableEntity, "Invalid lo format, expected YYYY-MM-DD")
			return
		}
		lo = &dt
	}
	if hiRaw != "" {
		dt, ok := ParseISODate(hiRaw)
		if !ok {
			httpx.WriteError(w, http.StatusUnprocessableEntity, "Invalid hi format, expected YYYY-MM-DD")
			return
		}
		hi = &dt
	}

	priceMoves := make([]string, 0, 3)
	for _, p := range strings.Split(priceMoveRaw, ",") {
		p = strings.ToLower(strings.TrimSpace(p))
		if p != "" {
			priceMoves = append(priceMoves, p)
		}
	}

	cacheKey := fmt.Sprintf("ipo_hunter_explorer:%s:%s:%s:%s:%s:%s:%s",
		category, criteria, group, bucket, priceMoveRaw, loRaw, hiRaw)

	body, status, detail, err := shared.GetOrComputeCached(r.Context(), h.Cache, cacheKey, 120*time.Second, func(ctx context.Context) (any, int, string, error) {
		if category == "bigPlayer" {
			data, err := h.bigPlayerExplorer(ctx)
			if err != nil {
				return nil, http.StatusInternalServerError, err.Error(), err
			}
			return map[string]any{"success": true, "data": data}, http.StatusOK, "", nil
		}

		all, err := h.Repo.ListAllDailyRows(ctx)
		if err != nil {
			return nil, http.StatusInternalServerError, err.Error(), err
		}
		masters, err := h.Repo.ListMasters(ctx)
		if err != nil {
			return nil, http.StatusInternalServerError, err.Error(), err
		}
		masterByTicker := make(map[string]*MasterRecord, len(masters))
		for i := range masters {
			masterByTicker[masters[i].Ticker] = &masters[i]
		}

		data := RunExplorerScan(all, masterByTicker, ExplorerRequest{
			Category:  category,
			Criteria:  criteria,
			Group:     group,
			Bucket:    bucket,
			PriceMove: priceMoves,
			Lo:        lo,
			Hi:        hi,
		})
		return map[string]any{"success": true, "data": data}, http.StatusOK, "", nil
	})
	if err != nil || (status != 0 && status != http.StatusOK) {
		httpx.WriteError(w, status, detail)
		return
	}
	shared.WriteCachedTerminalJSON(w, body)
}

// bigPlayerExplorer memakai ringkasan T5 dari modul MMD, dibatasi universe IPO.
func (h *Handler) bigPlayerExplorer(ctx context.Context) (ExplorerResponse, error) {
	masters, err := h.Repo.ListMasters(ctx)
	if err != nil {
		return ExplorerResponse{}, err
	}
	ipoSet := make(map[string]struct{}, len(masters))
	for i := range masters {
		ipoSet[masters[i].Ticker] = struct{}{}
	}
	rows, err := h.Repo.MMD().ListBigPlayerT5Summary(ctx, 500)
	if err != nil {
		return ExplorerResponse{}, err
	}

	out := make([]ExplorerRow, 0, len(rows))
	for _, row := range rows {
		if _, ok := ipoSet[row.Ticker]; !ok {
			continue
		}
		var lastClose float64
		if row.LastClose != nil {
			lastClose = *row.LastClose
		}
		var lastVol int64
		if row.LastVolume != nil {
			lastVol = *row.LastVolume
		}
		out = append(out, ExplorerRow{
			Ticker:    row.Ticker,
			LastClose: lastClose,
			Result:    ExplorerBadge{Label: "Big Player Active", Cls: "big-acc"},
			Detail:    fmt.Sprintf("%d transaksi T5 · terakhir %s · vol %d lot", row.T5Count, row.LastT5Date, lastVol),
		})
	}
	return ExplorerResponse{
		Category: "bigPlayer",
		Total:    len(out),
		Rows:     out,
		Note:     "Kategori Big Player: emiten IPO yang punya transaksi T5 (KSEI major holder).",
	}, nil
}

// ─────────────────────────── candle realtime ───────────────────────────

// RealtimeCandleResponse candle intraday terakhir untuk satu emiten.
type RealtimeCandleResponse struct {
	Ticker    string  `json:"ticker"`
	Price     float64 `json:"price"`
	PrevClose float64 `json:"prev_close"`
	Open      float64 `json:"open"`
	High      float64 `json:"high"`
	Low       float64 `json:"low"`
	Volume    int64   `json:"volume"`
	ChangePct float64 `json:"change_pct"`
	UpdatedAt string  `json:"updated_at"`
	IsLive    bool    `json:"is_live"`
	Source    string  `json:"source"`
}

const (
	rtMarketOpenMin  = 9 * 60       // 09:00 WIB
	rtMarketCloseMin = 16*60 + 30   // 16:30 WIB (mengikuti konstanta sumber)
	rtMinIntervalSec = 60           // cache minimum
)

func isMarketHoursWIB(t time.Time) bool {
	m := t.In(jakartaTZ).Hour()*60 + t.In(jakartaTZ).Minute()
	return m >= rtMarketOpenMin && m <= rtMarketCloseMin
}

// GetRealtimeCandle mengambil candle intraday terakhir (Yahoo Finance, delay
// ~15 menit, tanpa API key). Volume dinormalkan ke LOT agar sebanding dengan
// terminal_engine.ipo_hunter_daily (Yahoo memakai lembar saham).
func (h *Handler) GetRealtimeCandle(w http.ResponseWriter, r *http.Request) {
	ticker := strings.ToUpper(strings.TrimSpace(chi.URLParam(r, "ticker")))
	if ticker == "" || len(ticker) > 6 {
		httpx.WriteError(w, http.StatusUnprocessableEntity, "Kode emiten tidak valid")
		return
	}

	body, status, detail, err := shared.GetOrComputeCached(r.Context(), h.Cache, "ipo_hunter_rt:"+ticker, rtMinIntervalSec*time.Second, func(ctx context.Context) (any, int, string, error) {
		res, err := fetchYahooCandle(ctx, ticker)
		if err != nil {
			return nil, http.StatusBadGateway, "Gagal mengambil data realtime: " + err.Error(), err
		}
		return map[string]any{"success": true, "data": res}, http.StatusOK, "", nil
	})
	if err != nil || (status != 0 && status != http.StatusOK) {
		httpx.WriteError(w, status, detail)
		return
	}
	shared.WriteCachedTerminalJSON(w, body)
}

type yahooChart struct {
	Chart struct {
		Result []struct {
			Meta struct {
				RegularMarketPrice float64 `json:"regularMarketPrice"`
				ChartPreviousClose float64 `json:"chartPreviousClose"`
				PreviousClose      float64 `json:"previousClose"`
				RegularMarketTime  int64   `json:"regularMarketTime"`
				RegularMarketHigh  float64 `json:"regularMarketDayHigh"`
				RegularMarketLow   float64 `json:"regularMarketDayLow"`
				RegularMarketVol   int64   `json:"regularMarketVolume"`
			} `json:"meta"`
			Indicators struct {
				Quote []struct {
					Open   []*float64 `json:"open"`
					High   []*float64 `json:"high"`
					Low    []*float64 `json:"low"`
					Close  []*float64 `json:"close"`
					Volume []*int64   `json:"volume"`
				} `json:"quote"`
			} `json:"indicators"`
		} `json:"result"`
	} `json:"chart"`
}

var yahooClient = &http.Client{Timeout: 12 * time.Second}

func fetchYahooCandle(ctx context.Context, ticker string) (*RealtimeCandleResponse, error) {
	symbol := url.PathEscape(ticker + ".JK")
	u := fmt.Sprintf("https://query1.finance.yahoo.com/v8/finance/chart/%s?interval=1m&range=1d", symbol)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "application/json")

	resp, err := yahooClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var chart yahooChart
	if err := json.Unmarshal(raw, &chart); err != nil {
		return nil, err
	}
	if len(chart.Chart.Result) == 0 {
		return nil, fmt.Errorf("symbol %s tidak ditemukan", ticker)
	}
	r0 := chart.Chart.Result[0]
	m := r0.Meta

	price := m.RegularMarketPrice
	prev := m.ChartPreviousClose
	if prev == 0 {
		prev = m.PreviousClose
	}

	out := &RealtimeCandleResponse{
		Ticker:    ticker,
		Price:     price,
		PrevClose: prev,
		Open:      price,
		High:      m.RegularMarketHigh,
		Low:       m.RegularMarketLow,
		Volume:    m.RegularMarketVol / 100, // lembar -> lot
		Source:    "yahoo",
	}

	// Ambil OHLC bar pertama & terakhir untuk menyusun candle harian.
	if len(r0.Indicators.Quote) > 0 {
		q := r0.Indicators.Quote[0]
		if len(q.Open) > 0 && q.Open[0] != nil {
			out.Open = *q.Open[0]
		}
		if len(q.Close) > 0 && q.Close[len(q.Close)-1] != nil {
			out.Price = *q.Close[len(q.Close)-1]
		}
		hi, lo := m.RegularMarketHigh, m.RegularMarketLow
		for i := range q.High {
			if q.High[i] != nil && *q.High[i] > hi {
				hi = *q.High[i]
			}
		}
		for i := range q.Low {
			if q.Low[i] != nil && (lo == 0 || *q.Low[i] < lo) {
				lo = *q.Low[i]
			}
		}
		out.High = hi
		out.Low = lo
	}

	if prev > 0 {
		out.ChangePct = shared.PyRound(((out.Price-prev)/prev)*100.0, 2)
	}
	now := time.Now().In(jakartaTZ)
	if m.RegularMarketTime > 0 {
		out.UpdatedAt = time.Unix(m.RegularMarketTime, 0).In(jakartaTZ).Format("15:04")
	} else {
		out.UpdatedAt = now.Format("15:04")
	}
	out.IsLive = isMarketHoursWIB(now) && out.Price > 0
	return out, nil
}
