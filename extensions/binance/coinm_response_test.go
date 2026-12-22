package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestCoinMQueryOrderResponse(t *testing.T) {
	f := newFakeBinance(t)
	a := testApp(t, f, tradeCfg, t.TempDir())
	const order = `{"symbol":"BTCUSD_PERP","orderId":42,"clientOrderId":"wanted","status":"FILLED","executedQty":"2"}`
	const other = `{"symbol":"ETHUSD_PERP","orderId":42,"clientOrderId":"wanted","status":"NEW"}`
	for _, tc := range []struct {
		name, body, wantError string
		orderID               int64
	}{
		{"object", order, "", 42},
		{"single item", "[" + order + "]", "", 42},
		{"match order ID and symbol", "[" + other + "," + order + "]", "", 42},
		{"match client ID", `[{"orderId":43,"clientOrderId":"other","status":"NEW"},` + order + "]", "", 0},
		{"empty", "[]", "empty response array", 42},
		{"wrong symbol", "[" + other + "]", "no matching order", 42},
		{"ambiguous", "[" + order + "," + order + "]", "multiple matching orders", 42},
		{"missing status", `[{"orderId":42}]`, "no matching order", 42},
		{"bad field", `[{"orderId":"42"}]`, "cannot be read", 42},
		{"bad item", "[null]", "null item", 42},
		{"bad envelope", "null", "null response object", 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.on("GET dapi.binance.com /dapi/v1/order", fixed(json.RawMessage(tc.body)))
			got, err := a.queryOrder(context.Background(), marketCoinM, "BTCUSD_PERP", tc.orderID, "wanted")
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || got != (orderStatus{}) {
					t.Fatalf("queryOrder = %+v, %v, want zero order and error containing %q", got, err, tc.wantError)
				}
				return
			}
			if err != nil || got.OrderID != 42 || got.ClientOrderID != "wanted" || got.Status != "FILLED" || got.ExecutedQty != "2" {
				t.Fatalf("queryOrder = %+v, %v, want filled order 42", got, err)
			}
		})
	}
}

func TestCoinMFuturesHoldingsResponse(t *testing.T) {
	f := newFakeBinance(t)
	a := testApp(t, f, tradeCfg, t.TempDir())
	const btc = `{"assets":[{"asset":"BTC","marginBalance":"0.5"}]}`
	const eth = `{"assets":[{"asset":"ETH","walletBalance":"2","unrealizedProfit":"0.25"}]}`
	for _, tc := range []struct {
		name, body, wantError string
		want                  int
	}{
		{"object", btc, "", 1},
		{"single item", "[" + btc + "]", "", 1},
		{"merge assets", "[" + btc + "," + eth + "]", "", 2},
		{"empty wallet", `[{"assets":[]}]`, "", 0},
		{"empty array", "[]", "empty response array", 0},
		{"bad field", `{"assets":"BTC"}`, "cannot be read", 0},
		{"bad item", "[null]", "null item", 0},
		{"missing assets", "[{}]", "missing its assets list", 0},
		{"bad asset", `[{"assets":[null]}]`, "invalid asset", 0},
		{"duplicate asset", "[" + btc + "," + btc + "]", "repeats asset", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.on("GET dapi.binance.com /dapi/v1/account", fixed(json.RawMessage(tc.body)))
			got, err := a.futuresHoldings(context.Background(), marketCoinM)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || len(got) != 0 {
					t.Fatalf("futuresHoldings = %+v, %v, want no holdings and error containing %q", got, err, tc.wantError)
				}
				return
			}
			if err != nil || len(got) != tc.want {
				t.Fatalf("futuresHoldings = %+v, %v, want %d holdings", got, err, tc.want)
			}
			if tc.want > 0 && (got[0].Account != marketCoinM || got[0].Asset != "BTC" || got[0].Free != 0.5) {
				t.Fatalf("first holding = %+v, want 0.5 BTC", got[0])
			}
			if tc.want == 2 && (got[1].Account != marketCoinM || got[1].Asset != "ETH" || got[1].Free != 2.25) {
				t.Fatalf("second holding = %+v, want 2.25 ETH", got[1])
			}
		})
	}
}
