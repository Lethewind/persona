package main

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

func ticker24JSON(symbol, last string) map[string]any {
	return map[string]any{
		"symbol": symbol, "lastPrice": last, "priceChangePercent": "-1.23",
		"highPrice": last, "lowPrice": last, "quoteVolume": "1000000",
	}
}

func invalidSymbolBody() (int, any) {
	return 400, map[string]any{"code": -1121, "msg": "Invalid symbol."}
}

// installPriceFake wires spot / fapi / dapi 24h tickers for the symbol sets used below.
func installPriceFake(t *testing.T, f *fakeBinance, spot, usdm, coinm map[string]string) {
	t.Helper()
	spot24 := func(q url.Values) (int, any) {
		if raw := q.Get("symbols"); raw != "" {
			var syms []string
			if err := json.Unmarshal([]byte(raw), &syms); err != nil {
				return 400, map[string]any{"code": -1100, "msg": "bad symbols"}
			}
			var rows []any
			for _, s := range syms {
				p, ok := spot[s]
				if !ok {
					return invalidSymbolBody()
				}
				rows = append(rows, ticker24JSON(s, p))
			}
			return 200, rows
		}
		s := q.Get("symbol")
		if p, ok := spot[s]; ok {
			return 200, ticker24JSON(s, p)
		}
		return invalidSymbolBody()
	}
	f.on("GET data-api.binance.vision /api/v3/ticker/24hr", spot24)
	f.on("GET fapi.binance.com /fapi/v1/ticker/24hr", func(q url.Values) (int, any) {
		s := q.Get("symbol")
		if p, ok := usdm[s]; ok {
			return 200, ticker24JSON(s, p) // USDⓈ-M: one object
		}
		return invalidSymbolBody()
	})
	f.on("GET dapi.binance.com /dapi/v1/ticker/24hr", func(q url.Values) (int, any) {
		s := q.Get("symbol")
		if p, ok := coinm[s]; ok {
			return 200, []any{ticker24JSON(s, p)} // COIN-M: array even for one symbol
		}
		return invalidSymbolBody()
	})
}

func TestToolPriceRoutesFuturesOnlySymbolsToFutures(t *testing.T) {
	f := newFakeBinance(t)
	installPriceFake(t, f,
		map[string]string{"BTCUSDT": "50000.5"},
		map[string]string{"PERPAUSDT": "101.25", "PERPBUSDT": "202.5"},
		map[string]string{"BTCUSD_PERP": "49950.0"})
	a := testApp(t, f, tradeCfg, t.TempDir())
	ctx := context.Background()

	out, err := a.callTool(ctx, "binance_price", json.RawMessage(`{"symbols":["PERPAUSDT","BTCUSDT","PERPBUSDT"]}`))
	if err != nil {
		t.Fatalf("mixed spot/futures price failed: %v", err)
	}
	for _, want := range []string{"PERPAUSDT | 101.25", "BTCUSDT | 50000.5", "PERPBUSDT | 202.5"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\noutput:\n%s", want, out)
		}
	}
	// Request order is PERPA, BTC, PERPB; rows must follow it.
	if iA, iBTC := strings.Index(out, "PERPAUSDT"), strings.Index(out, "BTCUSDT"); iA > iBTC {
		t.Errorf("rows not kept in request order: PERPA at %d after BTC at %d", iA, iBTC)
	}
	if iBTC, iB := strings.Index(out, "BTCUSDT"), strings.Index(out, "PERPBUSDT"); iBTC > iB {
		t.Errorf("rows not kept in request order: BTC at %d after PERPB at %d", iBTC, iB)
	}

	// The batch call failed once with -1121, then every missing symbol was resolved singly.
	if got := f.seen("GET data-api.binance.vision /api/v3/ticker/24hr?symbols="); got != 1 {
		t.Errorf("expected 1 spot batch call, got %d", got)
	}
	if got := f.seen("GET fapi.binance.com /fapi/v1/ticker/24hr?symbol=PERPAUSDT"); got != 1 {
		t.Errorf("PERPAUSDT fapi calls = %d, want 1", got)
	}
	if got := f.seen("GET fapi.binance.com /fapi/v1/ticker/24hr?symbol=PERPBUSDT"); got != 1 {
		t.Errorf("PERPBUSDT fapi calls = %d, want 1", got)
	}
	if got := f.seen("GET data-api.binance.vision /api/v3/ticker/24hr?symbol=BTCUSDT"); got != 1 {
		t.Errorf("BTCUSDT spot single calls = %d, want 1", got)
	}
}

func TestToolPriceCoinMOnlySymbolFallsThroughToDapi(t *testing.T) {
	f := newFakeBinance(t)
	installPriceFake(t, f,
		map[string]string{"BTCUSDT": "50000.5"},
		map[string]string{"BTCUSDT": "49990.0"},
		map[string]string{"BTCUSD_PERP": "49950.0"})
	// COIN-M 24h rows carry base volume but no quoteVolume field; it must render as "-", not 0.
	f.on("GET dapi.binance.com /dapi/v1/ticker/24hr", func(q url.Values) (int, any) {
		return 200, []any{map[string]any{"symbol": "BTCUSD_PERP", "lastPrice": "49950.0",
			"priceChangePercent": "-2.5", "highPrice": "51000.0", "lowPrice": "49500.0"}}
	})
	a := testApp(t, f, tradeCfg, t.TempDir())

	out, err := a.callTool(context.Background(), "binance_price", json.RawMessage(`{"symbols":["BTCUSD_PERP"]}`))
	if err != nil {
		t.Fatalf("COIN-M-only symbol failed: %v", err)
	}
	if !strings.Contains(out, "BTCUSD_PERP | 49950 | -2.5% | 51000 | 49500 | -") {
		t.Fatalf("expected COIN-M row with missing quote volume as '-', got:\n%s", out)
	}
	if got := f.seen("GET dapi.binance.com /dapi/v1/ticker/24hr?symbol=BTCUSD_PERP"); got != 1 {
		t.Errorf("dapi calls = %d, want 1", got)
	}
}

func TestToolPriceAllSpotUsesOneBatchAndKeepsOrder(t *testing.T) {
	f := newFakeBinance(t)
	installPriceFake(t, f,
		map[string]string{"BTCUSDT": "50000.5", "ETHUSDT": "3100.5"},
		map[string]string{}, map[string]string{})
	a := testApp(t, f, tradeCfg, t.TempDir())

	out, err := a.callTool(context.Background(), "binance_price", json.RawMessage(`{"symbols":["ETHUSDT","BTCUSDT"]}`))
	if err != nil {
		t.Fatalf("all-spot price failed: %v", err)
	}
	if iETH, iBTC := strings.Index(out, "ETHUSDT"), strings.Index(out, "BTCUSDT"); iETH > iBTC {
		t.Errorf("request order not preserved: ETH at %d after BTC at %d", iETH, iBTC)
	}
	if got := f.seen("GET data-api.binance.vision /api/v3/ticker/24hr?symbols="); got != 1 {
		t.Errorf("batch calls = %d, want exactly 1", got)
	}
	if got := f.seen("GET data-api.binance.vision /api/v3/ticker/24hr?symbol="); got != 0 {
		t.Errorf("single spot fallback calls = %d, want 0", got)
	}
}

func TestToolPriceNonInvalidSymbolErrorIsNotRetried(t *testing.T) {
	f := newFakeBinance(t)
	f.on("GET data-api.binance.vision /api/v3/ticker/24hr", func(url.Values) (int, any) {
		return 400, map[string]any{"code": -1100, "msg": "bad request"}
	})
	a := testApp(t, f, tradeCfg, t.TempDir())

	_, err := a.callTool(context.Background(), "binance_price", json.RawMessage(`{"symbols":["BTCUSDT"]}`))
	if err == nil || !strings.Contains(err.Error(), "-1100") {
		t.Fatalf("want -1100 error surfaced, got %v", err)
	}
	if got := f.seen("GET fapi.binance.com /fapi/v1/ticker/24hr"); got != 0 {
		t.Errorf("fapi fallback calls = %d, want 0 on non-1121 error", got)
	}
}

func TestToolPriceUnknownSymbolErrorsAfterAllVenues(t *testing.T) {
	f := newFakeBinance(t)
	installPriceFake(t, f, map[string]string{}, map[string]string{}, map[string]string{})
	a := testApp(t, f, tradeCfg, t.TempDir())

	_, err := a.callTool(context.Background(), "binance_price", json.RawMessage(`{"symbols":["NOPEUSDT"]}`))
	if err == nil || !strings.Contains(err.Error(), "-1121") {
		t.Fatalf("want -1121 after all venues reject, got %v", err)
	}
	if f.seen("GET data-api.binance.vision /api/v3/ticker/24hr?symbol=NOPEUSDT") != 1 ||
		f.seen("GET fapi.binance.com /fapi/v1/ticker/24hr?symbol=NOPEUSDT") != 1 ||
		f.seen("GET dapi.binance.com /dapi/v1/ticker/24hr?symbol=NOPEUSDT") != 1 {
		t.Errorf("expected one attempt per venue, requests: %v", f.requests)
	}
}

func TestOrderTicker24RowsPreservesWantedOrderAndDropsMissing(t *testing.T) {
	rows := []ticker24Row{
		{Symbol: "BTCUSDT", LastPrice: "1"},
		{Symbol: "ETHUSDT", LastPrice: "2"},
	}
	got := orderTicker24Rows([]string{"ETHUSDT", "MISSINGUSDT", "BTCUSDT"}, rows)
	if len(got) != 2 || got[0].Symbol != "ETHUSDT" || got[1].Symbol != "BTCUSDT" {
		t.Fatalf("unexpected ordered rows: %+v", got)
	}
}
