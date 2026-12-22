package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	usdmAutoCfg    = `{"trading_enabled":true,"markets":["spot","usdm"],"symbol_whitelist":["BTCUSDT"],"max_order_usdt":10,"max_daily_usdt":20,"auto_confirm_max_usdt":7,"max_leverage":3}`
	usdmSmallOrder = `{"symbol":"BTCUSDT","side":"BUY","type":"LIMIT","quantity":"0.07","price":"100"}`
)

func describeAuto(a *app, action, args string) (string, error) {
	response, err := a.connector(context.Background(), "actions.describe", json.RawMessage(`{"name":"`+action+`","args":`+args+`,"approval_protocol":"`+guardedAutoConfirmProtocol+`"}`))
	if err != nil {
		return "", err
	}
	if grant, ok := response.(map[string]any)["auto_confirm"].(*wire.ConnectorAutoConfirm); ok {
		return grant.Token, nil
	}
	return "", nil
}

func executeAuto(a *app, action, args, requestID, token string) (map[string]any, error) {
	return a.doWithApproval(context.Background(), wire.ConnectorDoParams{RequestID: requestID, Name: action, Args: json.RawMessage(args),
		ApprovalMode: wire.ConnectorApprovalModeAutoConfirm, ApprovalToken: token})
}

func TestGuardedAutoConfirm(t *testing.T) {
	const order, cancel, futures = "binance_spot_order", "binance_spot_cancel", "binance_usdm_order"
	const small = `{"symbol":"BTCUSDT","side":"BUY","type":"LIMIT","quantity":"0.06","price":"100"}`
	const big = `{"symbol":"BTCUSDT","side":"BUY","type":"LIMIT","quantity":"0.10","price":"100"}`
	const boundary = `{"symbol":"BTCUSDT","side":"BUY","type":"LIMIT","quantity":"0.07","price":"100"}`
	const cancelArgs = `{"symbol":"BTCUSDT","order_id":4242}`
	const cfg = `{"trading_enabled":true,"markets":["spot","usdm"],"symbol_whitelist":["BTCUSDT"],"max_order_usdt":20,"auto_confirm_max_usdt":7}`
	ctx := context.Background()
	f := newFakeBinance(t)
	a := testApp(t, f, cfg, t.TempDir())
	now := time.Now()
	a.now = func() time.Time { return now }

	describe := func(t *testing.T, name, args, protocol string) *wire.ConnectorAutoConfirm {
		t.Helper()
		response, err := a.connector(ctx, "actions.describe", json.RawMessage(`{"name":"`+name+`","args":`+args+`,"approval_protocol":"`+protocol+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		d := response.(map[string]any)
		if d["summary"] == "" || d["action"] == nil {
			t.Fatal("missing card details")
		}
		grant, _ := d["auto_confirm"].(*wire.ConnectorAutoConfirm)
		return grant
	}
	issue := func(t *testing.T, name, args string) string {
		t.Helper()
		grant := describe(t, name, args, guardedAutoConfirmProtocol)
		if grant == nil {
			t.Fatal("missing auto-confirm grant")
		}
		token, err := hex.DecodeString(grant.Token)
		if err != nil || len(token) != 32 || !grant.ExpiresAt.Equal(now.Add(time.Minute)) {
			t.Fatal("invalid grant encoding or TTL")
		}
		return grant.Token
	}
	do := func(id, name, args, mode, token string) (any, error) {
		body := json.RawMessage(`{"name":"` + name + `","args":` + args + `,"request_id":"` + id + `","approval_mode":"` + mode + `","approval_token":"` + token + `"}`)
		return a.connector(ctx, "actions.do", body)
	}
	reqCount := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.requests)
	}
	reject := func(t *testing.T, id, name, args, mode, token string) {
		t.Helper()
		before := reqCount()
		if _, err := do(id, name, args, mode, token); err == nil || (token != "" && strings.Contains(err.Error(), token)) {
			t.Fatal("expected a rejection without credential disclosure")
		}
		if reqCount() != before {
			t.Fatal("rejected credential caused a Binance request")
		}
	}

	t.Run("signed consumed and replay rejected", func(t *testing.T) {
		token := issue(t, order, small)
		if out, err := do("small", order, small, wire.ConnectorApprovalModeAutoConfirm, token); err != nil || out.(map[string]any)["message_ref"] != "4242" {
			t.Fatalf("small order result: %v, %v", out, err)
		}
		reject(t, "small", order, small, wire.ConnectorApprovalModeAutoConfirm, token)
		reject(t, "fresh-request", order, small, wire.ConnectorApprovalModeAutoConfirm, token)
	})
	t.Run("byte bound and action bound", func(t *testing.T) {
		token := issue(t, order, small)
		reject(t, "changed", order, big, wire.ConnectorApprovalModeAutoConfirm, token)
		reject(t, "reformatted", order, strings.Replace(small, ":", ": ", 1), wire.ConnectorApprovalModeAutoConfirm, token)
		reject(t, "different-action", futures, small, wire.ConnectorApprovalModeAutoConfirm, token)
	})
	t.Run("expired and removed", func(t *testing.T) {
		token := issue(t, order, small)
		now = now.Add(autoConfirmTTL)
		t.Cleanup(func() { now = now.Add(-autoConfirmTTL) })
		issue(t, order, small)
		if _, ok := a.autoTokens[token]; ok {
			t.Fatal("expired grant retained after issuance")
		}
		reject(t, "expired", order, small, wire.ConnectorApprovalModeAutoConfirm, token)
	})
	t.Run("no grant for over threshold or missing negotiation", func(t *testing.T) {
		issue(t, order, boundary)
		issue(t, futures, boundary)
		for _, c := range []struct{ name, args, protocol string }{
			{order, big, guardedAutoConfirmProtocol}, {futures, big, guardedAutoConfirmProtocol},
			{order, small, ""}, {order, small, "unknown"},
			{cancel, `{"symbol":"ETHUSDT","order_id":4242}`, guardedAutoConfirmProtocol},
		} {
			if describe(t, c.name, c.args, c.protocol) != nil {
				t.Fatalf("ineligible action received a grant: %s %s", c.name, c.args)
			}
		}
		reject(t, "missing", order, small, wire.ConnectorApprovalModeAutoConfirm, "")
		reject(t, "unknown", order, small, wire.ConnectorApprovalModeAutoConfirm, "fabricated")
		reject(t, "mode-missing", order, small, "", issue(t, order, small))
		reject(t, "mode-unknown", order, small, "unknown", issue(t, order, small))
		if out, err := do("manual", order, big, "", ""); err != nil || out.(map[string]any)["message_ref"] != "4242" {
			t.Fatalf("manual fallback result: %v, %v", out, err)
		}
	})
	t.Run("concurrent consumption is atomic", func(t *testing.T) {
		token := issue(t, cancel, cancelArgs)
		var wg sync.WaitGroup
		results := make(chan error, 2)
		for _, id := range []string{"cancel-a", "cancel-b"} {
			wg.Go(func() {
				_, err := do(id, cancel, cancelArgs, wire.ConnectorApprovalModeAutoConfirm, token)
				results <- err
			})
		}
		wg.Wait()
		if first, second := <-results, <-results; (first == nil) == (second == nil) {
			t.Fatal("expected exactly one cancellation")
		}
	})
	t.Run("fresh price crosses current tier", func(t *testing.T) {
		args := `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quantity":"0.069"}`
		token := issue(t, order, args)
		key := "GET data-api.binance.vision /api/v3/ticker/price"
		f.mu.Lock()
		prev := f.answers[key]
		f.mu.Unlock()
		t.Cleanup(func() { f.on(key, prev) })
		f.on(key, func(q url.Values) (int, any) {
			return 200, map[string]string{"symbol": q.Get("symbol"), "price": "100.6"}
		})
		f.mu.Lock()
		before := strings.Count(strings.Join(f.requests, "\n"), "POST api.binance.com /api/v3/order")
		f.mu.Unlock()
		if _, err := do("drift", order, args, wire.ConnectorApprovalModeAutoConfirm, token); err == nil || !strings.Contains(err.Error(), "免确认额度") {
			t.Fatalf("changed execution notional: %v", err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if strings.Count(strings.Join(f.requests, "\n"), "POST api.binance.com /api/v3/order") != before {
			t.Fatal("execution above tier reached Binance order endpoint")
		}
	})
	t.Run("off by default and validated", func(t *testing.T) {
		for _, raw := range []string{`{"auto_confirm_max_usdt":-1}`, `{"auto_confirm_max_usdt":1000001}`} {
			if _, err := parseConfig(json.RawMessage(raw)); err == nil {
				t.Fatal("accepted threshold outside range")
			}
		}
		a.cfg.AutoConfirmMaxUSDT = defaultConfig().AutoConfirmMaxUSDT
		if describe(t, order, small, guardedAutoConfirmProtocol) != nil ||
			describe(t, cancel, cancelArgs, guardedAutoConfirmProtocol) != nil ||
			describe(t, futures, `{"symbol":"BTCUSDT","side":"SELL","type":"LIMIT","quantity":"0.06","price":"100","reduce_only":true}`, guardedAutoConfirmProtocol) != nil {
			t.Fatal("default config signed a grant")
		}
	})
}

func TestUSDMAutoOrderGuards(t *testing.T) {
	const action = "binance_usdm_order"
	const endpoint = "POST fapi.binance.com /fapi/v1/order"
	f := newFakeBinance(t)
	f.on(endpoint, fixed(orderStatus{Symbol: "BTCUSDT", OrderID: 57, Status: "NEW"}))
	a := testApp(t, f, usdmAutoCfg, t.TempDir())
	token, err := describeAuto(a, action, usdmSmallOrder)
	if token == "" || err != nil {
		t.Fatalf("no grant at the notional cap: %v", err)
	}
	if out, err := executeAuto(a, action, usdmSmallOrder, "open", token); err != nil || out["message_ref"] != "57" {
		t.Fatalf("auto order: %v, %v", out, err)
	}
	for _, tc := range []struct {
		name string
		args string
	}{
		{"per order", strings.Replace(usdmSmallOrder, "0.07", "0.11", 1)},
		{"price deviation", strings.Replace(usdmSmallOrder, `"100"`, `"110"`, 1)},
		{"not whitelisted", strings.Replace(usdmSmallOrder, "BTCUSDT", "ETHUSDT", 1)},
		{"reduce-only not whitelisted", `{"symbol":"ETHUSDT","side":"SELL","type":"LIMIT","quantity":"0.07","price":"100","reduce_only":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if token, err := describeAuto(a, action, tc.args); token != "" || err == nil {
				t.Fatalf("expected refusal, got error %v", err)
			}
		})
	}
	// Reducing order within auto_confirm_max_usdt still auto-confirms when daily allowance is exhausted.
	const reduce = `{"symbol":"BTCUSDT","side":"SELL","type":"LIMIT","quantity":"0.07","price":"100","reduce_only":true}`
	a.cfg.MaxDailyUSDT = 7 // 7 already used, 0 remains
	token, err = describeAuto(a, action, reduce)
	if token == "" || err != nil {
		t.Fatalf("whitelisted reduce-only within cap did not get a grant: %v", err)
	}
	if out, err := executeAuto(a, action, reduce, "close-within-cap", token); err != nil || out["message_ref"] != "57" {
		t.Fatalf("auto reduce-only failed when daily allowance exhausted: %v, %v", out, err)
	}
	if token, err := describeAuto(a, action, usdmSmallOrder); token != "" || err == nil {
		t.Fatalf("opening above the daily limit was not refused: %v", err)
	}
	a.cfg.MaxDailyUSDT = 20
	// Reducing order above auto_confirm_max_usdt falls back to phone confirmation (no error, no token).
	const reduceOverAuto = `{"symbol":"BTCUSDT","side":"SELL","type":"LIMIT","quantity":"0.08","price":"100","reduce_only":true}`
	if token, err := describeAuto(a, action, reduceOverAuto); token != "" || err != nil {
		t.Fatalf("reduce-only above auto_confirm_max_usdt should require phone confirmation: token=%v err=%v", token != "", err)
	}
	// When auto_confirm_max_usdt is 0 (default off), reducing orders never get a grant.
	a.cfg.AutoConfirmMaxUSDT = 0
	if token, err := describeAuto(a, action, reduce); token != "" || err != nil {
		t.Fatalf("reduce-only when auto_confirm_max_usdt=0 should require phone confirmation: token=%v err=%v", token != "", err)
	}
	a.cfg.AutoConfirmMaxUSDT = 7
	token, err = describeAuto(a, action, usdmSmallOrder)
	if token == "" || err != nil {
		t.Fatalf("no grant before leverage changed: %v", err)
	}
	f.on("GET fapi.binance.com /fapi/v1/symbolConfig", fixed([]usdmSymbolConfig{{Symbol: "BTCUSDT", Leverage: 4}}))
	if _, err := executeAuto(a, action, usdmSmallOrder, "leverage-changed", token); err == nil || !strings.Contains(err.Error(), "杠杆") {
		t.Fatalf("execution failed to re-read current leverage: %v", err)
	}
	if got := f.seen(endpoint); got != 2 {
		t.Fatalf("sent %d orders, want 2", got)
	}
}

func TestUSDMAutoCancelChecksOriginalOrderAndRevalidates(t *testing.T) {
	const action = "binance_usdm_cancel"
	const args = `{"symbol":"BTCUSDT","client_id":"existing"}`
	const read = "GET fapi.binance.com /fapi/v1/order"
	const write = "DELETE fapi.binance.com /fapi/v1/order"
	f := newFakeBinance(t)
	a := testApp(t, f, usdmAutoCfg, t.TempDir())
	f.on(write, func(q url.Values) (int, any) {
		if q.Get("orderId") != "61" || q.Has("origClientOrderId") || !q.Has("signature") {
			t.Error("cancel was not signed and pinned to the queried order ID")
		}
		return 200, orderStatus{OrderID: 61, Status: "CANCELED"}
	})
	order := orderStatus{Symbol: "BTCUSDT", OrderID: 61, ClientOrderID: "existing", Status: "PARTIALLY_FILLED", Type: "LIMIT", Price: "100", OrigQty: "0.07", ExecutedQty: "0.04"}
	f.on(read, fixed(order))
	token, err := describeAuto(a, action, args)
	if token == "" || err != nil {
		t.Fatalf("no cancel grant at the notional cap: %v", err)
	}
	if out, err := executeAuto(a, action, args, "cancel", token); err != nil || out["message_ref"] != "61" {
		t.Fatalf("auto cancel: %v, %v", out, err)
	}
	changed := order
	changed.OrigQty = "0.08"
	f.on(read, fixed(changed))
	if token, err := describeAuto(a, action, args); token != "" || err != nil {
		t.Fatalf("partially filled order above the cap should require phone approval: %v", err)
	}
	for _, mod := range []func(){
		func() { f.on(read, fixed(changed)) },
		func() {
			f.on(read, fixed(orderStatus{Symbol: "BTCUSDT", OrderID: 62, ClientOrderID: "existing", Status: "NEW", Type: "LIMIT", Price: "100", OrigQty: "0.06"}))
		},
		func() {
			f.on("GET fapi.binance.com /fapi/v1/premiumIndex", fixed(map[string]string{"markPrice": "110"}))
		},
		func() { a.cfg.MaxDailyUSDT = 6 },
		func() { a.cfg.allowed = map[string]bool{} },
		func() { a.cfg.TradingEnabled = false },
	} {
		f.on(read, fixed(order))
		f.on("GET fapi.binance.com /fapi/v1/premiumIndex", fixed(map[string]string{"markPrice": "100"}))
		a.cfg.MaxDailyUSDT, a.cfg.TradingEnabled, a.cfg.allowed = 20, true, map[string]bool{"BTCUSDT": true}
		token, err := describeAuto(a, action, args)
		if token == "" || err != nil {
			t.Fatalf("no grant before guards changed: %v", err)
		}
		mod()
		if _, err := executeAuto(a, action, args, "changed", token); err == nil {
			t.Fatal("cancel guard change was not enforced")
		}
	}
	if got := f.seen(write); got != 1 {
		t.Fatalf("sent %d cancels, want 1", got)
	}
}
