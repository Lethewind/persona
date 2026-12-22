package main

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

const accountActionsCfg = `{"trading_enabled":true,"allow_leverage_change":true,"allow_usdt_transfer":true,"markets":["spot","usdm"],"symbol_whitelist":["BTCUSDT"],"max_order_usdt":10,"max_daily_usdt":20,"auto_confirm_max_usdt":7,"max_leverage":3}`

func TestAccountActionsOffByDefault(t *testing.T) {
	const leverageArgs = `{"symbol":"BTCUSDT","leverage":2}`
	const transferArgs = `{"asset":"USDT","direction":"MAIN_UMFUTURE","amount":"5"}`
	ctx := context.Background()
	f := newFakeBinance(t)
	a := testApp(t, f, usdmAutoCfg, t.TempDir())

	// Default config hides both opt-in actions from actions.list.
	listed, err := a.connector(ctx, "actions.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	tools := listed.(map[string]any)["tools"].([]tool)
	for _, tl := range tools {
		if tl.Name == setUSDMLeverage || tl.Name == transferUSDT {
			t.Fatalf("opt-in action %s advertised by default", tl.Name)
		}
	}
	if len(tools) != len(writeTools) {
		t.Fatalf("default actions count = %d, want %d", len(tools), len(writeTools))
	}

	// Direct describe and do calls are refused when disabled.
	for _, tc := range []struct {
		action, args, want string
	}{
		{setUSDMLeverage, leverageArgs, "调整杠杆已关闭"},
		{transferUSDT, transferArgs, "同账户划转已关闭"},
	} {
		if _, err := a.describe(tc.action, json.RawMessage(tc.args)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("describe %s: got %v, want %q", tc.action, err, tc.want)
		}
		if _, err := a.do(ctx, "disabled-"+tc.action, tc.action, json.RawMessage(tc.args)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("do %s: got %v, want %q", tc.action, err, tc.want)
		}
	}
}

func TestAccountWriteGuardsAndReplay(t *testing.T) {
	const leverageArgs = `{"symbol":"BTCUSDT","leverage":1}`
	const transferArgs = `{"asset":"USDT","direction":"MAIN_UMFUTURE","amount":"7"}`
	const leverageEndpoint = "POST fapi.binance.com /fapi/v1/leverage"
	const transferEndpoint = "POST api.binance.com /sapi/v1/asset/transfer"
	ctx := context.Background()
	f := newFakeBinance(t)
	f.on("GET api.binance.com /sapi/v1/account/apiRestrictions", fixed(perms(map[string]any{"enableFutures": true, "permitsUniversalTransfer": true})))
	f.on(leverageEndpoint, func(q url.Values) (int, any) {
		if q.Get("symbol") != "BTCUSDT" || q.Get("leverage") != "1" || !q.Has("signature") {
			t.Error("unexpected leverage request")
		}
		return 200, map[string]any{"symbol": "BTCUSDT", "leverage": 1}
	})
	f.on(transferEndpoint, func(q url.Values) (int, any) {
		if q.Get("asset") != "USDT" || q.Get("amount") != "7" || !q.Has("signature") {
			t.Error("unexpected transfer request")
		}
		return 200, map[string]int64{"tranId": 99}
	})
	dir := t.TempDir()
	a := testApp(t, f, accountActionsCfg, dir)

	// Opted-in actions are advertised in actions.list.
	listed, err := a.connector(ctx, "actions.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, tl := range listed.(map[string]any)["tools"].([]tool) {
		seen[tl.Name] = true
	}
	if !seen[setUSDMLeverage] || !seen[transferUSDT] {
		t.Fatalf("opted-in actions missing from actions.list: %v", seen)
	}

	for _, tc := range []struct{ name, action, args string }{
		{"leverage non-whitelist", setUSDMLeverage, `{"symbol":"ETHUSDT","leverage":1}`},
		{"leverage over cap", setUSDMLeverage, `{"symbol":"BTCUSDT","leverage":4}`},
		{"transfer non-USDT", transferUSDT, strings.Replace(transferArgs, "USDT", "USDC", 1)},
		{"transfer over cap by fractional amount", transferUSDT, strings.Replace(transferArgs, `"7"`, `"10.000000000000000001"`, 1)},
		{"transfer wrong direction", transferUSDT, strings.Replace(transferArgs, spotToUSDM, "MAIN_FUNDING", 1)},
		{"transfer use external destination", transferUSDT, strings.Replace(transferArgs, `"asset"`, `"address":"external","asset"`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if token, err := describeAuto(a, tc.action, tc.args); token != "" || err == nil {
				t.Fatalf("describe did not refuse: %v", err)
			}
			if _, err := a.do(ctx, tc.name, tc.action, json.RawMessage(tc.args)); err == nil {
				t.Fatal("execution did not refuse invalid input")
			}
		})
	}
	if f.seen(leverageEndpoint)+f.seen(transferEndpoint) != 0 {
		t.Fatal("refused account actions reached Binance")
	}
	for _, tc := range []struct{ action, args, requestID string }{
		{setUSDMLeverage, leverageArgs, "set-leverage"},
		{transferUSDT, transferArgs, "deposit"},
		{transferUSDT, strings.Replace(transferArgs, spotToUSDM, usdmToSpot, 1), "return"},
	} {
		token, err := describeAuto(a, tc.action, tc.args)
		if token == "" || err != nil {
			t.Fatalf("no auto-confirm grant for %s: %v", tc.action, err)
		}
		if _, err := executeAuto(a, tc.action, tc.args, tc.requestID, token); err != nil {
			t.Fatalf("execute %s: %v", tc.action, err)
		}
	}
	if got := a.leverageOf("BTCUSDT"); got != 1 {
		t.Fatalf("cached leverage is %d, want 1", got)
	}
	if token, err := describeAuto(a, transferUSDT, strings.Replace(transferArgs, `"7"`, `"7.000000000000000001"`, 1)); token != "" || err != nil {
		t.Fatalf("just above auto cap should use phone confirmation: %v", err)
	}
	token, err := describeAuto(a, transferUSDT, transferArgs)
	if token == "" || err != nil {
		t.Fatalf("grant for transfer recheck: %v", err)
	}
	a.cfg.AutoConfirmMaxUSDT = 6
	if _, err := executeAuto(a, transferUSDT, transferArgs, "lowered-cap", token); err == nil {
		t.Fatal("transfer executed above the lowered cap")
	}
	paper := testApp(t, f, strings.Replace(accountActionsCfg, "{", `{"paper_trading":true,`, 1), t.TempDir())
	if _, err := paper.do(ctx, "paper", setUSDMLeverage, json.RawMessage(leverageArgs)); err == nil {
		t.Fatal("paper mode accepted a live account change")
	}
	a = testApp(t, f, accountActionsCfg, dir)
	if out, err := a.do(ctx, "deposit", transferUSDT, json.RawMessage(transferArgs)); err != nil || out["message_ref"] != "99" {
		t.Fatalf("persisted transfer result: %v, %v", out, err)
	}
	if n, m := f.seen(leverageEndpoint), f.seen(transferEndpoint); n != 1 || m != 2 {
		t.Fatalf("sent %d leverage writes and %d transfers, want 1 and 2", n, m)
	}
}

func TestUnknownTransferOutcomeDoesNotResend(t *testing.T) {
	const args = `{"asset":"USDT","direction":"MAIN_UMFUTURE","amount":7}`
	const endpoint = "POST api.binance.com /sapi/v1/asset/transfer"
	f := newFakeBinance(t)
	f.on("GET api.binance.com /sapi/v1/account/apiRestrictions", fixed(perms(map[string]any{"permitsUniversalTransfer": true})))
	f.on(endpoint, func(url.Values) (int, any) { return 502, map[string]string{"msg": "gateway failed"} })
	dir := t.TempDir()
	for range 2 {
		a := testApp(t, f, accountActionsCfg, dir)
		if _, err := a.do(context.Background(), "same-request", transferUSDT, json.RawMessage(args)); err == nil || !strings.Contains(err.Error(), "结果不明") {
			t.Fatalf("expected an inconclusive transfer result: %v", err)
		}
	}
	if got := f.seen(endpoint); got != 1 {
		t.Fatalf("sent %d transfers after an uncertain result, want 1", got)
	}
}
