package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWhitelistParsing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		raw     string
		wantErr string
		wantWL  int
		wantEx  []string
	}{
		{"exact symbols unchanged", `["BTCUSDT","BTCUSD_PERP"]`, "", 0, []string{"BTCUSDT", "BTCUSD_PERP"}},
		{"wildcard suffix", `["usdm:*USDT"]`, "", 1, nil},
		{"prefix wildcard body", `["spot:BTC*"]`, "", 1, nil},
		{"unprefixed wildcard", `["*USDT"]`, "", 1, nil},
		{"prefixed exact", `["coinm:BTCUSD_PERP"]`, "", 1, nil},
		{"lowercase normalized", `["btcusdt","usdm:*usdt"]`, "", 1, []string{"BTCUSDT"}},
		{"empty stays empty", `[]`, "", 0, nil},
		{"bare star needs prefix", `["*"]`, "market prefix", 0, nil},
		{"two stars refused", `["*USDT*"]`, "at most one", 0, nil},
		{"bad characters", `["BTC USDT"]`, "not a symbol", 0, nil},
		{"bad prefix", `["futures:BTCUSDT"]`, "not a symbol", 0, nil},
		{"too short body", `["A*"]`, "not a symbol", 0, nil},
		{"star only prefix ok", `["usdm:*"]`, "", 1, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := parseConfig(json.RawMessage(`{"symbol_whitelist":` + tc.raw + `}`))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err=%v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(cfg.wl) != tc.wantWL {
				t.Fatalf("wl entries = %d (%+v), want %d", len(cfg.wl), cfg.wl, tc.wantWL)
			}
			for _, s := range tc.wantEx {
				if !cfg.allowed[s] {
					t.Fatalf("exact map missing %s: %v", s, cfg.allowed)
				}
			}
		})
	}
}

func TestWhitelistAllows(t *testing.T) {
	cfg, err := parseConfig(json.RawMessage(`{"symbol_whitelist":["BTCUSDT","usdm:*USDT","spot:ETH*","coinm:BTCUSD_PERP","*XYZ"]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mkt, sym string
		want     bool
	}{
		// unprefixed exact keeps matching every market (historical behavior).
		{marketSpot, "BTCUSDT", true},
		{marketUSDM, "BTCUSDT", true},
		{marketCoinM, "BTCUSDT", true},
		// usdm:*USDT only on USD-M.
		{marketUSDM, "SOLUSDT", true},
		{marketUSDM, "AAPLUSDT", true},
		{marketSpot, "SOLUSDT", false},
		{marketCoinM, "SOLUSDT", false},
		// spot:ETH* only spot (ETHBTC does not end in USDT, so usdm:*USDT misses it).
		{marketSpot, "ETHUSDT", true},
		{marketSpot, "ETHBTC", true},
		{marketUSDM, "ETHBTC", false},
		// prefixed exact is market-scoped.
		{marketCoinM, "BTCUSD_PERP", true},
		{marketUSDM, "BTCUSD_PERP", false},
		{marketSpot, "BTCUSD_PERP", false},
		// unprefixed "*XYZ" is a suffix match on any market.
		{marketUSDM, "ABCXYZ", true},
		{marketSpot, "ZZXYZ", true},
		{marketUSDM, "XYZABC", false},
		// unrelated symbol denied.
		{marketSpot, "DOGEUSDT", false},
	} {
		if got := cfg.allows(tc.mkt, tc.sym); got != tc.want {
			t.Errorf("allows(%s,%s)=%v want %v", tc.mkt, tc.sym, got, tc.want)
		}
	}
}

func TestWhitelistGuardWildcard(t *testing.T) {
	env := testEnv(t, `{"symbol_whitelist":["usdm:*USDT"]}`)
	// A USD-M symbol present in the synthetic rule/price cache but not listed explicitly.
	env.market.prices["SOLUSDT"] = 100
	env.market.marks[marketUSDM]["SOLUSDT"] = 100
	env.market.rules[marketUSDM]["SOLUSDT"] = &symbolRules{
		Market: marketUSDM, Symbol: "SOLUSDT", Status: "TRADING", Base: "SOL", Quote: "USDT",
		TickSize: ratOf("0.1"), StepSize: ratOf("0.01"), MinQty: ratOf("0.01"), MaxQty: ratOf("5000"),
		MinNotional: ratOf("5"), OrderTypes: map[string]bool{"LIMIT": true, "MARKET": true}}
	// SOLUSDT is not the default BTCUSDT leverage entry; supply it.
	env.leverage = func(mkt, s string) (int, bool) { return 3, true }

	if _, err := planOrder(env, marketUSDM, json.RawMessage(`{"symbol":"SOLUSDT","side":"BUY","type":"LIMIT","quantity":"1","price":"100"}`)); err != nil {
		t.Fatalf("usdm:*USDT should allow SOLUSDT: %v", err)
	}
	// The same wildcard must not admit the symbol on spot.
	if _, err := planOrder(env, marketSpot, json.RawMessage(`{"symbol":"SOLUSDT","side":"BUY","type":"LIMIT","quantity":"1","price":"100"}`)); err == nil ||
		!strings.Contains(err.Error(), "不在允许") {
		t.Fatalf("spot SOLUSDT under usdm-only wildcard: got %v, want whitelist refusal", err)
	}
	// A symbol not ending in USDT stays denied by the whitelist.
	if _, err := planOrder(env, marketUSDM, json.RawMessage(`{"symbol":"BTCUSD","side":"BUY","type":"LIMIT","quantity":"1","price":"100"}`)); err == nil ||
		!strings.Contains(err.Error(), "不在允许") {
		t.Fatalf("BTCUSD should be refused by the whitelist: %v", err)
	}
}

func TestSpotRuleTargetsWildcard(t *testing.T) {
	// A USD-M-only wildcard must not force a full spot exchangeInfo load.
	cfg, err := parseConfig(json.RawMessage(`{"symbol_whitelist":["BTCUSDT","usdm:*USDT"],"watch_symbols":["WATCHUSDT"]}`))
	if err != nil {
		t.Fatal(err)
	}
	all, syms := spotRuleTargets(cfg)
	if all {
		t.Fatal("usdm-only wildcard must not force full spot exchangeInfo")
	}
	joined := strings.Join(syms, ",")
	for _, want := range []string{"BTCUSDT", "WATCHUSDT"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("spot targets %v missing %s", syms, want)
		}
	}

	// A spot wildcard cannot be expanded from an explicit-symbol batch call.
	cfg2, err := parseConfig(json.RawMessage(`{"symbol_whitelist":["spot:ETH*"]}`))
	if err != nil {
		t.Fatal(err)
	}
	all2, syms2 := spotRuleTargets(cfg2)
	if !all2 {
		t.Fatal("spot wildcard must force full spot rule load")
	}
	if len(syms2) != 0 {
		t.Fatalf("wildcard pattern must not be sent as a literal symbol: %v", syms2)
	}

	// An unprefixed wildcard may match spot too.
	cfg3, err := parseConfig(json.RawMessage(`{"symbol_whitelist":["*USDT"]}`))
	if err != nil {
		t.Fatal(err)
	}
	all3, _ := spotRuleTargets(cfg3)
	if !all3 {
		t.Fatal("unprefixed wildcard must force full spot rule load")
	}
}
