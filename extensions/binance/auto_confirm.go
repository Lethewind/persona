package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	guardedAutoConfirmProtocol = "guarded-auto-confirm-v1"
	autoConfirmTTL             = 60 * time.Second
)

type autoConfirmGrant struct {
	action    string
	argsHash  [sha256.Size]byte
	expiresAt time.Time
	price     quote
	orderID   int64 // Binance's numeric ID for a U-margined cancel
}

func canAutoOrder(env *guardEnv, p *orderPlan) bool {
	if (p.Market != marketSpot && p.Market != marketUSDM) || env.cfg.PaperTrading ||
		env.cfg.AutoConfirmMaxUSDT <= 0 || p.Notional <= 0 || p.Notional > env.cfg.AutoConfirmMaxUSDT {
		return false
	}
	if p.Market == marketUSDM && p.Reducing {
		lev, _ := env.leverage(p.Market, p.Args.Symbol)
		// planOrder already verified the closing direction and position quantity;
		// closing exposure still respects auto_confirm_max_usdt and current leverage.
		return checkCurrentLeverage(env.cfg, p.Args.Symbol, lev) == nil
	}
	return true
}

func canAutoCancel(env *guardEnv, mkt string, c cancelArgs) bool {
	return !env.cfg.PaperTrading && env.cfg.AutoConfirmMaxUSDT > 0 && env.cfg.allows(mkt, c.Symbol)
}

func (a *app) addAutoConfirm(out map[string]any, action string, raw json.RawMessage, grant autoConfirmGrant) {
	var entropy [32]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return // leave the normal confirmation path available
	}
	token := hex.EncodeToString(entropy[:])
	now := a.now()
	grant.action, grant.argsHash, grant.expiresAt = action, sha256.Sum256(raw), now.Add(autoConfirmTTL)
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, g := range a.autoTokens {
		if !now.Before(g.expiresAt) {
			delete(a.autoTokens, key)
		}
	}
	if a.autoTokens == nil {
		a.autoTokens = make(map[string]autoConfirmGrant)
	}
	a.autoTokens[token] = grant
	out["auto_confirm"] = &wire.ConnectorAutoConfirm{Token: token, ExpiresAt: grant.expiresAt}
}

// Auto-cancels evaluate the original order size even after a partial fill. The manual cancel path remains available.
func (a *app) autoUSDMCancelOrder(ctx context.Context, c cancelArgs, approvedID int64) (int64, error) {
	env := a.env()
	if !canAutoCancel(env, marketUSDM, c) || checkWritable(env, marketUSDM) != nil {
		return 0, errors.New("当前币对不允许免确认撤单")
	}
	st, err := a.queryOrder(ctx, marketUSDM, c.Symbol, c.OrderID, c.ClientID)
	if err != nil {
		return 0, err
	}
	if st.Symbol != c.Symbol || st.OrderID <= 0 || (c.OrderID != 0 && st.OrderID != c.OrderID) ||
		(c.ClientID != "" && st.ClientOrderID != c.ClientID) || (approvedID != 0 && st.OrderID != approvedID) ||
		(st.Status != "NEW" && st.Status != "PARTIALLY_FILLED") {
		return 0, errors.New("无法核实要撤销的挂单")
	}
	qty, err := decFromString(st.OrigQty)
	if err != nil {
		return 0, errors.New("无法核实挂单的原始数量")
	}
	mark, fresh := env.market.price(marketUSDM, c.Symbol, env.now)
	lev, _ := env.leverage(marketUSDM, c.Symbol)
	if approvedID != 0 {
		mark, err = a.readOrderPrice(ctx, marketUSDM, c.Symbol)
		if err != nil {
			return 0, err
		}
		lev, err = a.readUSDMLeverage(ctx, c.Symbol)
		if err != nil {
			return 0, err
		}
		fresh = true
	}
	env = a.env()
	if !canAutoCancel(env, marketUSDM, c) || checkWritable(env, marketUSDM) != nil {
		return 0, errors.New("当前币对不允许免确认撤单")
	}
	if err := checkCurrentLeverage(env.cfg, c.Symbol, lev); err != nil {
		return 0, err
	}
	rules := env.market.rule(marketUSDM, c.Symbol)
	if rules == nil || env.market.rulesAge(marketUSDM, env.now) > 3*time.Hour || !fresh || mark <= 0 || math.IsNaN(mark) || math.IsInf(mark, 0) {
		return 0, errors.New("缺少可核验的合约交易规则或标记价")
	}
	var notional float64
	switch st.Type {
	case "LIMIT":
		price, err := decFromString(st.Price)
		if err != nil || math.Abs(price.Float()-mark)/mark*100 > env.cfg.LimitDeviationPct {
			return 0, errors.New("挂单限价无效或偏离标记价超过上限")
		}
		notional = ratFloat(new(big.Rat).Mul(qty.r, price.r))
	case "MARKET":
		if !env.cfg.MarketOrders {
			return 0, errors.New("设置里没有允许市价单")
		}
		notional = qty.Float() * mark * (1 + env.cfg.MarketSlippagePct/100)
	default:
		return 0, errors.New("挂单类型不支持免确认撤单")
	}
	notional, err = quoteToUSDT(env, rules.Quote, notional)
	if err != nil {
		return 0, err
	}
	if err := checkAllowance(env, &orderPlan{Notional: notional}); err != nil {
		return 0, err
	}
	if notional > env.cfg.AutoConfirmMaxUSDT {
		return 0, errors.New("挂单名义金额超过免确认上限")
	}
	return st.OrderID, nil
}

func (a *app) consumeAutoConfirm(token, action string, raw json.RawMessage) (*autoConfirmGrant, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	g, ok := a.autoTokens[token]
	if ok && !a.now().Before(g.expiresAt) {
		delete(a.autoTokens, token)
		ok = false
	}
	if !ok || g.action != action || g.argsHash != sha256.Sum256(raw) {
		return nil, errors.New("actions.do: invalid, expired or already used auto-confirm credential")
	}
	delete(a.autoTokens, token)
	return &g, nil
}
