package cts

import (
	"encoding/csv"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Day is one decrypted CTS daily broker matrix.
type Day struct {
	Date     time.Time
	FileName string
	Buy      map[string]map[string]float64 // ticker -> broker -> lot
	Sell     map[string]map[string]float64
}

// ParseDate parses the CTS header date (A1 cell).
func ParseDate(raw string) (time.Time, error) {
	s := strings.TrimSpace(strings.TrimPrefix(raw, "\ufeff"))
	if s == "" {
		return time.Time{}, fmt.Errorf("empty date")
	}
	for _, layout := range []string{"1/2/2006", "2006-1-2", "2-Jan-2006", "2 Jan 2006"} {
		if t, err := time.Parse(layout, s); err == nil {
			return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC), nil
		}
	}
	return time.Time{}, fmt.Errorf("unparsable date %q", raw)
}

// Divider is the CTS decryption divisor: day - month + year - 2000.
func Divider(d time.Time) int {
	return d.Day() - int(d.Month()) + d.Year() - 2000
}

// ParseFile decrypts the gross buy/sell blocks for the full universe.
// Mirrors SMtracker's parse_and_decrypt_broker_csv (rows 1..105 buy, 107..211 sell).
func ParseFile(fileName string, data []byte) (*Day, error) {
	text := strings.TrimPrefix(string(data), "\ufeff")
	reader := csv.NewReader(strings.NewReader(text))
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true
	records, err := reader.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", fileName, err)
	}
	if len(records) < 2 || len(records[0]) < 2 {
		return nil, fmt.Errorf("%s: unrecognised CSV format", fileName)
	}

	dt, err := ParseDate(records[0][0])
	if err != nil {
		return nil, fmt.Errorf("%s: %w", fileName, err)
	}
	divisor := Divider(dt)
	if divisor <= 0 {
		return nil, fmt.Errorf("%s: invalid divisor %d", fileName, divisor)
	}

	// Column -> ticker, first occurrence only.
	cols := make([]struct {
		idx    int
		ticker string
	}, 0, len(records[0]))
	seen := make(map[string]struct{}, len(records[0]))
	for idx := 1; idx < len(records[0]); idx++ {
		tk := strings.ToUpper(strings.TrimSpace(records[0][idx]))
		if tk == "" {
			continue
		}
		if _, dup := seen[tk]; dup {
			continue
		}
		seen[tk] = struct{}{}
		cols = append(cols, struct {
			idx    int
			ticker string
		}{idx, tk})
	}

	day := &Day{
		Date:     dt,
		FileName: fileName,
		Buy:      make(map[string]map[string]float64, len(cols)),
		Sell:     make(map[string]map[string]float64, len(cols)),
	}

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
			for _, col := range cols {
				if col.idx >= len(row) {
					continue
				}
				raw := strings.TrimSpace(row[col.idx])
				if raw == "" || strings.EqualFold(raw, "NA") {
					continue
				}
				v, err := strconv.ParseFloat(raw, 64)
				if err != nil || math.IsNaN(v) || v == 0 {
					continue
				}
				lot := math.Floor(v/float64(divisor) + 0.5)
				if lot == 0 {
					continue
				}
				if target[col.ticker] == nil {
					target[col.ticker] = make(map[string]float64, 16)
				}
				target[col.ticker][broker] = lot
			}
		}
	}

	readBlock(1, 105, day.Buy)
	readBlock(107, 211, day.Sell)
	if len(day.Buy) == 0 && len(day.Sell) == 0 {
		return nil, fmt.Errorf("%s: no broker blocks parsed", fileName)
	}
	return day, nil
}

// Tickers returns the union of tickers present in buy or sell blocks.
func (d *Day) Tickers() []string {
	seen := make(map[string]struct{}, len(d.Buy)+len(d.Sell))
	out := make([]string, 0, len(d.Buy)+len(d.Sell))
	for tk := range d.Buy {
		seen[tk] = struct{}{}
		out = append(out, tk)
	}
	for tk := range d.Sell {
		if _, ok := seen[tk]; ok {
			continue
		}
		seen[tk] = struct{}{}
		out = append(out, tk)
	}
	return out
}
