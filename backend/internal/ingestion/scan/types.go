package scan

import "time"

// Candle is one daily OHLCV row from public.prices (volume in shares, value in IDR).
type Candle struct {
	Date   time.Time
	Open   float64
	High   float64
	Low    float64
	Close  float64
	Volume float64
	Value  float64
}

// Series is the ascending price history of one ticker.
type Series struct {
	Ticker string
	Bars   []Candle
}

// Closes returns the close column.
func (s *Series) Closes() []float64 { return col(s.Bars, func(c Candle) float64 { return c.Close }) }

// Highs returns the high column.
func (s *Series) Highs() []float64 { return col(s.Bars, func(c Candle) float64 { return c.High }) }

// Lows returns the low column.
func (s *Series) Lows() []float64 { return col(s.Bars, func(c Candle) float64 { return c.Low }) }

// Opens returns the open column.
func (s *Series) Opens() []float64 { return col(s.Bars, func(c Candle) float64 { return c.Open }) }

// Volumes returns the volume column.
func (s *Series) Volumes() []float64 { return col(s.Bars, func(c Candle) float64 { return c.Volume }) }

// Values returns the traded value column.
func (s *Series) Values() []float64 { return col(s.Bars, func(c Candle) float64 { return c.Value }) }

func col(bars []Candle, f func(Candle) float64) []float64 {
	out := make([]float64, len(bars))
	for i, b := range bars {
		out[i] = f(b)
	}
	return out
}

// BrokerEntry mirrors the Smart Money preload in scanner.py.
type BrokerEntry struct {
	Signal        string
	FNet          float64
	TotalVal      float64
	Persistence5d float64
	CumFNet5d     float64
	CumVal5d      float64
	NDays         int
}

// AnalyticsEntry mirrors the foreign analytics preload in scanner.py.
type AnalyticsEntry struct {
	ForeignHHI    float64
	ForeignZScore float64
	HMMAccProb    float64
	HMMDistProb   float64
}

// FundEntry is the latest PER/DER snapshot per ticker.
type FundEntry struct {
	PER float64
	DER float64
}

// Regime is the IHSG market regime block plus the macro exodus radar block.
type Regime struct {
	Name        string
	Multiplier  float64
	Desc        string
	ExodusMacro ExodusMacro
}

// ExodusMacro is the Foreign Exodus Radar v3.2 output for the trade date.
type ExodusMacro struct {
	MarketState            string
	MarketStateOrd         int
	DailyForeignFlowT      float64
	CumulativeForeignFlowT float64
	DailyForeignFlow       float64
	CumulativeForeignFlow  float64
}

// TickerSector maps ticker -> sector name from public.tickers.
type TickerSector map[string]string
