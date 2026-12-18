package idx

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/aryarifki/lazytrader/backend/internal/ingestion"
)

// Daily is one trading day of IDX data (prices, broker aggregate, index summary).
type Daily struct {
	Date    time.Time
	Prices  []ingestion.PriceRow
	Brokers []ingestion.BrokerSummaryRow
	Indexes []ingestion.IndexSummaryRow
}

// FetchDate pulls the three IDX pillars for one date. Empty prices means holiday/no trading.
func (c *Client) FetchDate(ctx context.Context, date time.Time) (*Daily, error) {
	apiDate := date.Format("20060102")

	stockObj, err := c.FetchJSON(ctx, "/TradingSummary/GetStockSummary", url.Values{
		"date": {apiDate}, "start": {"0"}, "length": {"9999"},
	})
	if err != nil {
		return nil, fmt.Errorf("stock summary: %w", err)
	}
	stockRows := dataRows(stockObj)
	if len(stockRows) == 0 {
		return &Daily{Date: date}, nil
	}

	out := &Daily{Date: date, Prices: make([]ingestion.PriceRow, 0, len(stockRows))}
	for _, m := range stockRows {
		ticker := str(m["StockCode"])
		if ticker == "" {
			continue
		}
		out.Prices = append(out.Prices, ingestion.PriceRow{
			Ticker:          ticker,
			Open:            num(m["OpenPrice"]),
			High:            num(m["High"]),
			Low:             num(m["Low"]),
			Close:           num(m["Close"]),
			Volume:          numInt(m["Volume"]),
			ForeignBuy:      numInt(m["ForeignBuy"]),
			ForeignSell:     numInt(m["ForeignSell"]),
			Value:           numInt(m["Value"]),
			Frequency:       numInt(m["Frequency"]),
			NonRegularVol:   numInt(m["NonRegularVolume"]),
			NonRegularValue: numInt(m["NonRegularValue"]),
		})
	}

	if brokerObj, err := c.FetchJSON(ctx, "/TradingSummary/GetBrokerSummary", url.Values{
		"date": {apiDate}, "start": {"0"}, "length": {"9999"},
	}); err == nil {
		for _, m := range dataRows(brokerObj) {
			firm := str(m["IDFirm"])
			if firm == "" {
				continue
			}
			name := str(m["FirmName"])
			var namePtr *string
			if name != "" {
				namePtr = &name
			}
			out.Brokers = append(out.Brokers, ingestion.BrokerSummaryRow{
				IDFirm:    firm,
				FirmName:  namePtr,
				Volume:    numInt(m["Volume"]),
				Value:     numInt(m["Value"]),
				Frequency: numInt(m["Frequency"]),
			})
		}
	}

	if indexObj, err := c.FetchJSON(ctx, "/TradingSummary/GetIndexSummary", url.Values{
		"date": {apiDate}, "start": {"0"}, "length": {"9999"},
	}); err == nil {
		for _, m := range dataRows(indexObj) {
			code := str(m["IndexCode"])
			if code == "" {
				continue
			}
			name := str(m["IndexName"])
			var namePtr *string
			if name != "" {
				namePtr = &name
			}
			out.Indexes = append(out.Indexes, ingestion.IndexSummaryRow{
				IndexCode: code,
				IndexName: namePtr,
				Close:     num(m["Close"]),
				Volume:    numInt(m["Volume"]),
				Value:     numInt(m["Value"]),
				MarketCap: num(m["MarketCapital"]),
			})
		}
	}

	return out, nil
}
