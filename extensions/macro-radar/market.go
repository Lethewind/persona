package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
)

const defaultYahooBaseURL = "https://query1.finance.yahoo.com/v8/finance/chart"

type benchmarkSpec struct {
	Key    string
	Symbol string
	Name   string
	Unit   string
}

var defaultBenchmarks = []benchmarkSpec{
	{Key: marketUSEquity, Symbol: "^GSPC", Name: "标普500", Unit: ""},
	{Key: marketUSBond, Symbol: "TLT", Name: "美债TLT", Unit: ""},
	{Key: marketUS10Y, Symbol: "^TNX", Name: "10Y美债收益率", Unit: "%"},
	{Key: marketGold, Symbol: "GC=F", Name: "COMEX黄金", Unit: ""},
	{Key: marketHKEquity, Symbol: "^HSI", Name: "恒生指数", Unit: ""},
	{Key: marketAShare, Symbol: "000001.SS", Name: "上证指数", Unit: ""},
}

type yahooChartResponse struct {
	Chart struct {
		Result []struct {
			Timestamp  []int64 `json:"timestamp"`
			Indicators struct {
				Quote []struct {
					Close []*float64 `json:"close"`
				} `json:"quote"`
			} `json:"indicators"`
		} `json:"result"`
	} `json:"chart"`
}

// fetchMarkets pulls ~3 months of daily closing quotes for US Equities, US Treasuries (TLT & 10Y Yield), HK Equities, and A-Shares.
func (f *Fetcher) fetchMarkets(ctx context.Context, now time.Time, loc *time.Location) (map[string]MarketSeries, error) {
	if loc == nil {
		loc = time.Local
	}
	base := strings.TrimRight(f.YahooBaseURL, "/")
	if base == "" {
		base = defaultYahooBaseURL
	}
	stamp := now.In(loc).Format(time.RFC3339)
	out := make(map[string]MarketSeries, len(defaultBenchmarks))
	var firstErr error

	for _, spec := range defaultBenchmarks {
		endpoint := fmt.Sprintf("%s/%s?range=6mo&interval=1d", base, url.PathEscape(spec.Symbol))
		body, err := f.doGet(ctx, endpoint)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", spec.Symbol, err)
			}
			continue
		}
		ms, err := parseYahooSeries(spec, body, stamp, loc)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", spec.Symbol, err)
			}
			continue
		}
		out[spec.Key] = ms
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

func parseYahooSeries(spec benchmarkSpec, body []byte, stamp string, loc *time.Location) (MarketSeries, error) {
	var resp yahooChartResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return MarketSeries{}, err
	}
	if len(resp.Chart.Result) == 0 || len(resp.Chart.Result[0].Indicators.Quote) == 0 {
		return MarketSeries{}, fmt.Errorf("无行情数据")
	}
	res := resp.Chart.Result[0]
	ts := res.Timestamp
	closes := res.Indicators.Quote[0].Close

	byDate := map[string]float64{}
	for i := 0; i < len(ts) && i < len(closes); i++ {
		if closes[i] == nil || *closes[i] <= 0 {
			continue
		}
		// Convert Yahoo market timestamp cleanly to calendar date.
		// US equities/bonds close at 16:00 EST (next day 05:00 CST); use UTC date so US Dec 1 close stays "2026-12-01"!
		var dateStr string
		if spec.Key == marketUSEquity || spec.Key == marketUSBond || spec.Key == marketUS10Y || spec.Key == marketGold {
			dateStr = time.Unix(ts[i], 0).UTC().Format("2006-01-02")
		} else {
			dateStr = time.Unix(ts[i], 0).In(loc).Format("2006-01-02")
		}
		byDate[dateStr] = round2(*closes[i])
	}
	if len(byDate) == 0 {
		return MarketSeries{}, fmt.Errorf("有效收盘点为空")
	}
	dates := make([]string, 0, len(byDate))
	for d := range byDate {
		dates = append(dates, d)
	}
	sort.Strings(dates)

	pts := make([]MarketPoint, 0, len(dates))
	for _, d := range dates {
		pts = append(pts, MarketPoint{Date: d, Close: byDate[d]})
	}
	latest := pts[len(pts)-1].Close
	chgPct := 0.0
	if len(pts) >= 2 && pts[len(pts)-2].Close > 0 {
		prev := pts[len(pts)-2].Close
		chgPct = round2((latest - prev) / prev * 100)
	}
	return MarketSeries{
		Key:       spec.Key,
		Symbol:    spec.Symbol,
		Name:      spec.Name,
		Unit:      spec.Unit,
		Latest:    latest,
		ChangePct: chgPct,
		UpdatedAt: stamp,
		Points:    pts,
	}, nil
}

func round2(v float64) float64 {
	if v >= 0 {
		return float64(int64(v*100+0.5)) / 100
	}
	return float64(int64(v*100-0.5)) / 100
}
