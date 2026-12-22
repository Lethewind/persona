package main

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Paths containing these words require an exact host, method and path exception.
var forbiddenPathWords = []string{
	"withdraw", "transfer", "loan", "borrow", "repay", "lending", "margin", "leverage", "marginType", "positionMargin",
	"dual", "batchOrders", "allOpenOrders", "countdownCancelAll", "sub-account", "convert", "dust", "pay/", "giftcard",
	"algo", "oco", "oto", "orderList", "orderAmendment", "multiAssetsMargin", "portfolio", "papi", "eapi", "staking",
	"purchase", "redeem", "subscribe", "capital/contract", "futures/transfer", "asset/transfer", "vip",
}

var allowedExceptions = map[string]access{
	"GET https://api.binance.com /sapi/v1/capital/withdraw/history": accessRead,
	"GET https://fapi.binance.com /fapi/v1/positionSide/dual":       accessRead,
	"GET https://dapi.binance.com /dapi/v1/positionSide/dual":       accessRead,
	"POST https://api.binance.com /sapi/v1/asset/transfer":          accessTransfer,
	"POST https://fapi.binance.com /fapi/v1/leverage":               accessLeverage,
}

func TestEndpointTableAllowsOnlyScopedWrites(t *testing.T) {
	for _, e := range endpoints {
		key := e.Method + " " + e.Host + " " + e.Path
		expected, excepted := allowedExceptions[key]
		lower := strings.ToLower(e.Path)
		for _, w := range forbiddenPathWords {
			if strings.Contains(lower, strings.ToLower(w)) && !excepted {
				t.Errorf("endpoint %s contains %q", key, w)
			}
		}
		if excepted && expected != e.Access {
			t.Errorf("wrong access category for %s", key)
		}
		isOrder := strings.HasSuffix(e.Path, "/order") && (e.Path == "/api/v3/order" || e.Path == "/fapi/v1/order" || e.Path == "/dapi/v1/order")
		switch e.Access {
		case accessOrder:
			if e.Method != "POST" || !isOrder {
				t.Errorf("%s is marked as placing an order", key)
			}
		case accessCancel:
			if e.Method != "DELETE" || !isOrder {
				t.Errorf("%s is marked as cancelling an order", key)
			}
		case accessTransfer, accessLeverage:
			if !excepted || expected != e.Access {
				t.Errorf("unexpected account write %s", key)
			}
		default:
			if e.Method != "GET" && key != "POST https://api.binance.com /sapi/v1/asset/get-funding-asset" {
				t.Errorf("%s: a read endpoint that is not GET", key)
			}
		}
	}
}

// Every Binance path written anywhere in the program's source is in the table: nothing can be called around it.
func TestEveryPathInTheSourceIsInTheTable(t *testing.T) {
	inTable := map[string]bool{}
	for _, e := range endpoints {
		inTable[e.Path] = true
	}
	pathRE := regexp.MustCompile(`"(/(?:api|sapi|fapi|dapi|papi|eapi|wapi)/[^"]*)"`)
	files, _ := filepath.Glob("*.go")
	found := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range pathRE.FindAllStringSubmatch(string(b), -1) {
			p := m[1]
			if p == "/api/v1/notify" { // the hub's own API (push), not Binance
				continue
			}
			found++
			if strings.HasSuffix(p, "/") { // a prefix joined with a fixed word (simple-earn/<kind>/position)
				p += "flexible/position"
			}
			if !inTable[p] {
				t.Errorf("%s: path %s is not in the endpoint table", f, m[1])
			}
			if p != usdmLeveragePath && p != usdtTransferPath {
				for _, w := range []string{"withdraw/apply", "transfer", "loan", "borrow", "repay", "leverage\"", "marginType"} {
					if strings.Contains(strings.ToLower(m[1]), strings.ToLower(w)) {
						t.Errorf("%s: path %s looks like a withdrawal / transfer / loan / leverage write", f, m[1])
					}
				}
			}
		}
	}
	if found < len(endpoints)/2 {
		t.Fatalf("found only %d path literals: the scan is broken", found)
	}
}

// The client refuses anything outside the table before reaching the network.
func TestClientRefusesUnlistedEndpoints(t *testing.T) {
	f := newFakeBinance(t)
	s, err := newSigner(f.apiKey, f.privPEM)
	if err != nil {
		t.Fatal(err)
	}
	c := newClient(f.srv.Client(), s)
	c.hostURL = f.hostURL
	ctx := context.Background()
	for _, call := range []struct{ host, method, path string }{
		{hostSpot, "POST", "/sapi/v1/capital/withdraw/apply"},
		{hostSpot, "POST", "/sapi/v1/asset/transfer"},
		{hostSpot, "POST", "/sapi/v1/futures/transfer"},
		{hostSpot, "POST", "/sapi/v1/margin/loan"},
		{hostUSDM, "GET", "/fapi/v1/leverage"},
		{hostUSDM, "POST", "/fapi/v1/marginType"},
		{hostUSDM, "POST", "/fapi/v1/positionSide/dual"},
		{hostUSDM, "POST", "/fapi/v1/batchOrders"},
		{hostUSDM, "DELETE", "/fapi/v1/allOpenOrders"},
		{hostSpot, "GET", "/sapi/v1/capital/withdraw/history/../apply"},
		{hostSpot, "POST", "/api/v3/order/oco"},
		{hostCoinM, "POST", "/dapi/v1/leverage"},
	} {
		err := c.signed(ctx, call.host, call.method, call.path, nil, nil)
		if !errors.Is(err, errNotListed) {
			t.Errorf("%s %s%s: got %v, want refused", call.method, call.host, call.path, err)
		}
	}
	for _, q := range []url.Values{
		{"type": {"MAIN_FUNDING"}, "asset": {"USDT"}, "amount": {"7"}},
		{"type": {spotToUSDM}, "asset": {"BTC"}, "amount": {"7"}},
		{"type": {spotToUSDM}, "asset": {"USDT", "BTC"}, "amount": {"7"}},
		{"type": {usdmToSpot}, "asset": {"USDT"}, "amount": {"-7"}},
		{"type": {usdmToSpot}, "asset": {"USDT"}, "amount": {"7"}, "toSymbol": {"OTHER"}},
	} {
		if err := c.signed(ctx, hostSpot, "POST", usdtTransferPath, q, nil); !errors.Is(err, errNotListed) {
			t.Errorf("transfer %+v: got %v, want refused", q, err)
		}
	}
	// A public call cannot reach a signed endpoint and the other way round.
	if err := c.public(ctx, hostSpot, "/api/v3/order", nil, nil); !errors.Is(err, errNotListed) {
		t.Errorf("public order call: %v", err)
	}
	// Coin-M premiumIndex is only allowed on hostCoinM (dapi.binance.com), never hostPublic.
	if ep, ok := endpointFor(hostCoinM, "GET", "/dapi/v1/premiumIndex"); !ok || ep.Access != accessPublic {
		t.Errorf("endpointFor(hostCoinM, GET, /dapi/v1/premiumIndex) = (%+v, %v), want public", ep, ok)
	}
	if _, ok := endpointFor(hostPublic, "GET", "/dapi/v1/premiumIndex"); ok {
		t.Errorf("hostPublic unexpectedly lists /dapi/v1/premiumIndex")
	}
	if err := c.public(ctx, hostPublic, "/dapi/v1/premiumIndex", nil, nil); !errors.Is(err, errNotListed) {
		t.Errorf("hostPublic /dapi/v1/premiumIndex: got %v, want errNotListed", err)
	}
	if n := len(f.requests); n != 0 {
		t.Fatalf("refused calls reached the server %d times", n)
	}
}
