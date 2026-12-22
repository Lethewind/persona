package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

const (
	setUSDMLeverage = "binance_usdm_set_leverage"
	transferUSDT    = "binance_usdt_transfer"
	spotToUSDM      = "MAIN_UMFUTURE"
	usdmToSpot      = "UMFUTURE_MAIN"
)

type accountAction struct {
	params  url.Values
	summary string
	amount  dec // set for a transfer, so its auto-confirm cap is checked exactly
}

func validUSDTTransferParams(q url.Values) bool {
	if len(q) != 3 || len(q["type"]) != 1 || len(q["asset"]) != 1 || len(q["amount"]) != 1 || q.Get("asset") != "USDT" {
		return false
	}
	if typ := q.Get("type"); typ != spotToUSDM && typ != usdmToSpot {
		return false
	}
	_, err := decFromString(q.Get("amount"))
	return err == nil
}

func withinAmountLimit(amount dec, limit float64) bool {
	return amount.r.Cmp(ratOf(strconv.FormatFloat(limit, 'f', -1, 64))) <= 0
}

func planAccountAction(env *guardEnv, name string, raw json.RawMessage) (accountAction, error) {
	if env.cfg.PaperTrading {
		return accountAction{}, errors.New("纸面模式不允许更改实盘账户")
	}
	if name == setUSDMLeverage {
		if !env.cfg.AllowLeverageChange {
			return accountAction{}, errors.New("调整杠杆已关闭：在 设置 › 扩展 › 币安 打开「允许调整 U 本位合约杠杆」")
		}
		if err := checkWritable(env, marketUSDM); err != nil {
			return accountAction{}, err
		}
		var in struct {
			Symbol   string `json:"symbol"`
			Leverage int    `json:"leverage"`
		}
		if err := decodeStrict(raw, &in); err != nil {
			return accountAction{}, err
		}
		in.Symbol = strings.ToUpper(strings.TrimSpace(in.Symbol))
		if !env.cfg.allows(marketUSDM, in.Symbol) {
			return accountAction{}, errors.New("合约币对不在白名单内")
		}
		if in.Leverage < 1 || in.Leverage > 125 || in.Leverage > env.cfg.MaxLeverage {
			return accountAction{}, fmt.Errorf("目标杠杆须在 1x 到 %dx 之间", min(125, env.cfg.MaxLeverage))
		}
		return accountAction{
			params:  url.Values{"symbol": {in.Symbol}, "leverage": {strconv.Itoa(in.Leverage)}},
			summary: fmt.Sprintf("币安 · U 本位合约 · 调整杠杆\n币对　%s\n目标杠杆　%dx", in.Symbol, in.Leverage),
		}, nil
	}
	if !env.cfg.AllowUSDTTransfer {
		return accountAction{}, errors.New("同账户划转已关闭：在 设置 › 扩展 › 币安 打开「允许现货与 U 本位间划转 USDT」")
	}
	if err := checkWriteEnabled(env, marketUSDM); err != nil {
		return accountAction{}, err
	}
	var in struct {
		Direction string          `json:"direction"`
		Asset     string          `json:"asset"`
		Amount    json.RawMessage `json:"amount"`
	}
	if err := decodeStrict(raw, &in); err != nil {
		return accountAction{}, err
	}
	if in.Asset != "USDT" {
		return accountAction{}, errors.New("划转仅支持 USDT")
	}
	var direction string
	switch in.Direction {
	case spotToUSDM:
		direction = "现货 → U 本位合约"
	case usdmToSpot:
		direction = "U 本位合约 → 现货"
	default:
		return accountAction{}, errors.New("划转只能在现货与 U 本位合约账户之间进行")
	}
	amount, err := parseDec(in.Amount)
	if err != nil {
		return accountAction{}, fmt.Errorf("amount: %w", err)
	}
	if !withinAmountLimit(amount, env.cfg.MaxOrderUSDT) {
		return accountAction{}, fmt.Errorf("划转金额超过单笔上限 %g USDT", env.cfg.MaxOrderUSDT)
	}
	if !env.perms.UniversalTransfer {
		return accountAction{}, errors.New("这把 API Key 没有万向划转权限")
	}
	return accountAction{
		params:  url.Values{"type": {in.Direction}, "asset": {"USDT"}, "amount": {amount.String()}},
		summary: fmt.Sprintf("币安 · 同账户 USDT 划转\n方向　%s\n金额　%s USDT", direction, amount),
		amount:  amount,
	}, nil
}

func (p accountAction) canAutoConfirm(cfg *config) bool {
	return cfg.AutoConfirmMaxUSDT > 0 && (!p.amount.ok() || withinAmountLimit(p.amount, cfg.AutoConfirmMaxUSDT))
}

func (a *app) doAccountAction(ctx context.Context, requestID, reqKey, name string, raw json.RawMessage, auto bool) (map[string]any, error) {
	env := a.env()
	p, err := planAccountAction(env, name, raw)
	if err != nil {
		return nil, err
	}
	if auto && !p.canAutoConfirm(env.cfg) {
		return nil, errors.New("当前免确认额度不足或已关闭")
	}
	// Universal transfer has no client id. Record the attempt before sending so a timeout or restart cannot resend it.
	pending := writeResult{ArgsKey: reqKey, At: env.now, Error: "上次写操作结果待核对，请在币安确认状态。该请求不会自动重发。"}
	if err := env.ledger.update(func(s *ledgerState) error {
		s.Results[requestID] = pending
		return nil
	}); err != nil {
		return nil, fmt.Errorf("无法写入台账，操作未发送：%w", err)
	}
	r := writeResult{ArgsKey: reqKey, At: env.now}
	if name == setUSDMLeverage {
		var result struct {
			Symbol   string `json:"symbol"`
			Leverage int    `json:"leverage"`
		}
		symbol := p.params.Get("symbol")
		err = a.client().signed(ctx, hostUSDM, "POST", usdmLeveragePath, p.params, &result)
		if err == nil && (result.Symbol != symbol || strconv.Itoa(result.Leverage) != p.params.Get("leverage")) {
			err = errors.New("币安返回的杠杆与请求不符")
		}
		a.mu.Lock()
		if err == nil {
			if a.leverage[marketUSDM] == nil {
				a.leverage[marketUSDM] = map[string]int{}
			}
			a.leverage[marketUSDM][symbol] = result.Leverage
		} else if orderOutcomeUnknown(err) {
			delete(a.leverage[marketUSDM], symbol)
		}
		a.mu.Unlock()
		r.Text = fmt.Sprintf("已将 %s U 本位合约杠杆设为 %dx", result.Symbol, result.Leverage)
	} else {
		var result struct {
			TranID int64 `json:"tranId"`
		}
		err = a.client().signed(ctx, hostSpot, "POST", usdtTransferPath, p.params, &result)
		if err == nil && result.TranID <= 0 {
			err = errors.New("币安没有返回有效的划转编号")
		}
		r.MessageRef = strconv.FormatInt(result.TranID, 10)
		r.Text = fmt.Sprintf("已划转 %s USDT（%s），编号 %s", p.amount, p.params.Get("type"), r.MessageRef)
	}
	if err != nil {
		r.Error = fmt.Sprintf("币安写操作失败：%v", err)
		if orderOutcomeUnknown(err) {
			r.Error = fmt.Sprintf("写操作结果不明（%v），请在币安核对。该请求不会自动重发。", err)
		}
	}
	if err := env.ledger.update(func(s *ledgerState) error {
		s.Results[requestID] = r
		return nil
	}); err != nil {
		return nil, fmt.Errorf("操作已尝试，结果写入台账失败，请在币安核对：%w", err)
	}
	return replayResult(r, reqKey, requestID, nil)
}
