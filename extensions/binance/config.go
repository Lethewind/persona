package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata" // the sandbox may have no zoneinfo

	"github.com/nwverse/persona-extensions/pluginkit"
)

// config is the extension's settings (persona-extension.json "configuration"); the hub fills in the defaults.
type config struct {
	ProxyURL            string   `json:"proxy_url"`
	AllowExtraKeyPerms  bool     `json:"allow_extra_key_perms"`
	AllowLeverageChange bool     `json:"allow_leverage_change"`
	AllowUSDTTransfer   bool     `json:"allow_usdt_transfer"`
	TradingEnabled      bool     `json:"trading_enabled"`
	PaperTrading        bool     `json:"paper_trading"`
	Markets             []string `json:"markets"`
	SymbolWhitelist     []string `json:"symbol_whitelist"`
	AutoConfirmMaxUSDT  float64  `json:"auto_confirm_max_usdt"`
	MaxOrderUSDT        float64  `json:"max_order_usdt"`
	MaxDailyUSDT        float64  `json:"max_daily_usdt"`
	MaxOrdersPerDay     int      `json:"max_orders_per_day"`
	MaxLeverage         int      `json:"max_leverage"`
	LimitDeviationPct   float64  `json:"limit_deviation_pct"`
	MarketOrders        bool     `json:"market_orders"`
	MarketSlippagePct   float64  `json:"market_slippage_pct"`
	Timezone            string   `json:"timezone"`
	PriceMovePct        float64  `json:"price_move_pct"`
	AlertMinUSDT        float64  `json:"alert_min_usdt"`
	LiqWarnPct          float64  `json:"liq_warn_pct"`
	WatchSymbols        []string `json:"watch_symbols"`

	proxy    *url.URL
	loc      *time.Location
	rules    string
	allowed  map[string]bool // exact, market-independent symbols (kept for direct callers/tests)
	wl       []wlEntry       // parsed symbol_whitelist entries, exact or "*" glob with optional market prefix
	marketOK map[string]bool
}

// wlEntry is one parsed symbol_whitelist entry. market is "" for any market;
// pattern is an uppercase symbol with at most one "*" wildcard.
type wlEntry struct {
	market  string
	pattern string
}

// wlEntryRE accepts an optional "spot|usdm|coinm:" prefix and one symbol-like
// body; the stricter one-star rule is enforced in parseConfig.
var wlEntryRE = regexp.MustCompile(`^(?:(SPOT|USDM|COINM):)?([A-Z0-9_*]{1,24})$`)

// allows reports whether symbol may be traded on mkt under the whitelist.
// Exact entries without a market prefix match every market, as before;
// wildcard and prefixed entries use wlEntry.
func (c *config) allows(mkt, symbol string) bool {
	if c.allowed[symbol] {
		return true
	}
	for _, e := range c.wl {
		if e.market != "" && e.market != mkt {
			continue
		}
		if wlMatch(e.pattern, symbol) {
			return true
		}
	}
	return false
}

// wlMatch matches one uppercase symbol against a pattern containing at most
// one "*" (which matches any run, including empty).
func wlMatch(pattern, symbol string) bool {
	if star := strings.IndexByte(pattern, '*'); star >= 0 {
		return len(symbol) >= len(pattern)-1 &&
			strings.HasPrefix(symbol, pattern[:star]) &&
			strings.HasSuffix(symbol, pattern[star+1:])
	}
	return pattern == symbol
}

// defaultConfig mirrors the manifest's defaults, for a hub that hands over an empty configuration (tests, dev).
func defaultConfig() config {
	return config{Markets: []string{"spot"}, MaxOrderUSDT: 200, MaxDailyUSDT: 1000, MaxOrdersPerDay: 20, MaxLeverage: 5,
		LimitDeviationPct: 5, MarketOrders: true, MarketSlippagePct: 1, Timezone: "Asia/Shanghai", PriceMovePct: 5,
		AlertMinUSDT: 100, LiqWarnPct: 15}
}

var symbolRE = regexp.MustCompile(`^[A-Z0-9_]{4,24}$`)

// parseConfig reads raw over the defaults and checks it.
func parseConfig(raw json.RawMessage) (config, error) {
	c := defaultConfig()
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &c); err != nil {
			return c, errors.New("settings are not valid JSON")
		}
	}
	var err error
	if c.proxy, err = parseProxyURL(c.ProxyURL); err != nil {
		return c, err
	}
	if c.Timezone == "" {
		c.Timezone = "UTC"
	}
	if c.loc, err = time.LoadLocation(c.Timezone); err != nil {
		return c, fmt.Errorf("timezone %q is not an IANA time zone", c.Timezone)
	}
	c.allowed = map[string]bool{}
	c.wl = nil
	for _, raw := range c.SymbolWhitelist {
		s := strings.ToUpper(strings.TrimSpace(raw))
		m := wlEntryRE.FindStringSubmatch(s)
		if m == nil {
			return c, fmt.Errorf("symbol_whitelist: %q is not a symbol or pattern (e.g. BTCUSDT, usdm:*USDT)", raw)
		}
		market, pattern := strings.ToLower(m[1]), m[2]
		if strings.Count(pattern, "*") > 1 {
			return c, fmt.Errorf("symbol_whitelist: %q may contain at most one *", raw)
		}
		if pattern == "*" {
			// "*" alone is allowed only with an explicit market prefix, so a
			// typo cannot silently open every market including coin-m.
			if market == "" {
				return c, fmt.Errorf("symbol_whitelist: %q needs a market prefix (spot:*, usdm:* or coinm:*)", raw)
			}
		} else if !symbolRE.MatchString(strings.ReplaceAll(pattern, "*", "X")) {
			return c, fmt.Errorf("symbol_whitelist: %q is not a symbol or pattern", raw)
		}
		if market == "" && !strings.Contains(pattern, "*") {
			// Exact unprefixed symbols keep the historical map and semantics.
			c.allowed[pattern] = true
		} else {
			// Prefixed entries (including exact ones) and wildcard patterns go
			// through the market-aware matcher.
			c.wl = append(c.wl, wlEntry{market: market, pattern: pattern})
		}
	}
	c.marketOK = map[string]bool{}
	for _, m := range c.Markets {
		switch m {
		case marketSpot, marketUSDM, marketCoinM:
			c.marketOK[m] = true
		default:
			return c, fmt.Errorf("markets: %q is not spot, usdm or coinm", m)
		}
	}
	switch {
	case c.AutoConfirmMaxUSDT < 0 || c.AutoConfirmMaxUSDT > 1000000:
		return c, errors.New("auto_confirm_max_usdt must be between 0 and 1000000")
	case c.MaxOrderUSDT < 0, c.MaxDailyUSDT < 0, c.MaxOrdersPerDay < 0:
		return c, errors.New("limits must not be negative")
	case c.MaxLeverage < 1:
		return c, errors.New("max_leverage must be at least 1")
	case c.LimitDeviationPct <= 0, c.MarketSlippagePct <= 0:
		return c, errors.New("limit_deviation_pct and market_slippage_pct must be positive")
	}
	if c.PriceMovePct <= 0 {
		c.PriceMovePct = 5
	}
	if c.LiqWarnPct <= 0 {
		c.LiqWarnPct = 15
	}
	c.rules = pluginkit.TriageRules(raw)
	return c, nil
}

// dayKey is the guard day of t in the configured time zone.
func (c *config) dayKey(t time.Time) string { return t.In(c.loc).Format("2006-01-02") }
