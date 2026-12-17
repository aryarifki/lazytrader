package mmd

import (
	"testing"
	"time"
)

// TestWindowSignalsMatchFullAnalysis mengunci parity: jalur ringan
// ComputeWindowSignals harus menghasilkan Resume / Retail Action /
// Broker Pengendali / Price Change / Avg Daily Value yang SAMA PERSIS
// dengan ComputeMMDAnalysis untuk input yang sama.
func TestWindowSignalsMatchFullAnalysis(t *testing.T) {
	base := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	build := func(n int) []DailyCandle {
		out := make([]DailyCandle, 0, n)
		px := 100.0
		for i := 0; i < n; i++ {
			prev := px
			px = px * 1.01
			vol := int64(1_000_000 + i*50_000)
			out = append(out, makeTestCandle(
				base.AddDate(0, 0, i), prev, px,
				map[string]float64{"YP": float64(400_000 + i*10_000), "CC": 150_000, "NI": 90_000},
				map[string]float64{"PD": float64(300_000 + i*5_000), "XC": 120_000},
				vol,
			))
		}
		return out
	}

	cases := []struct {
		name    string
		candles []DailyCandle
		rb      *string
	}{
		{"window-1", build(1), nil},
		{"window-5", build(5), nil},
		{"window-10", build(10), nil},
		{"window-10-manual-bandar", build(10), strPtr("XL")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			full, ok := ComputeMMDAnalysis(AnalysisInput{
				Ticker:     "TEST",
				Candles:    tc.candles,
				AutoRetail: false,
				RetailOverride: func() string {
					if tc.rb == nil {
						return ""
					}
					return *tc.rb
				}(),
				Today: base,
			})
			if !ok {
				t.Fatalf("ComputeMMDAnalysis returned !ok")
			}
			light, ok := ComputeWindowSignals(tc.candles, tc.rb, nil, 0)
			if !ok {
				t.Fatalf("ComputeWindowSignals returned !ok")
			}

			if light.Resume.Label != full.Resume.Label || light.Resume.Cls != full.Resume.Cls {
				t.Fatalf("resume mismatch: light=%+v full=%+v", light.Resume, full.Resume)
			}
			if light.RetailAction.Label != full.RetailAction.Label || light.RetailAction.Cls != full.RetailAction.Cls {
				t.Fatalf("retail mismatch: light=%+v full=%+v", light.RetailAction, full.RetailAction)
			}
			if light.PengendaliAction.Label != full.PengendaliStats.Action.Label ||
				light.PengendaliAction.Cls != full.PengendaliStats.Action.Cls {
				t.Fatalf("pengendali mismatch: light=%+v full=%+v", light.PengendaliAction, full.PengendaliStats.Action)
			}
			if light.PriceChange != full.PriceChange {
				t.Fatalf("priceChange mismatch: light=%v full=%v", light.PriceChange, full.PriceChange)
			}
			if light.AvgDailyValue != full.AvgDailyValue {
				t.Fatalf("avgDailyValue mismatch: light=%v full=%v", light.AvgDailyValue, full.AvgDailyValue)
			}
			if light.TotNetVolume != full.TotNetVolume {
				t.Fatalf("totNetVolume mismatch: light=%v full=%v", light.TotNetVolume, full.TotNetVolume)
			}
		})
	}
}

func strPtr(s string) *string { return &s }