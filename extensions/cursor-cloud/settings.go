package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// checkBudget bounds a settings check's one request; the hub gives up on the whole check after 10 seconds.
var checkBudget = 8 * time.Second

// Where the owner creates a key and reads about the API: the setup guide, the status guide and the not-configured views.
const (
	dashboardURL = "https://cursor.com/dashboard?tab=integrations"
	docsURL      = "https://cursor.com/docs/cloud-agent/api/endpoints"
)

// keyGuide is the connector status's guide while no working key is saved.
var keyGuide = []string{
	"在 Cursor 控制台的 API Keys 里创建一把用户 API Key（Fine-grained Key 要勾选 Cloud Agents API 权限，并覆盖要操作的仓库），或用团队的 Service Account Key；Key 只显示一次，立即复制",
	"在 Cursor 控制台连接 GitHub，并授权云端代理要操作的仓库或组织",
	"到「设置 › 扩展 › Cursor Cloud Agents」的「连接 › Cursor API Key」粘贴并保存；保存前会自动调用 Cloud Agents API v1 的 GET /v1/me 验证",
	"不要把 Key 发在聊天里；Key 失效、被撤销或权限不够时在同一处更换",
}

// settings answers settings.check. The hub sends the configuration and every secret as the change would leave them
// (the saved key included when only the configuration changes) and saves only when the answer is ok. A key or proxy
// that differs from the running one is tried with one read-only GET /v1/me through a client of its own; a change of
// the other settings alone is only checked for shape, so a Cursor outage never blocks it.
func (a *app) settings(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method != "check" {
		return nil, ext.UnknownMethod("settings." + method)
	}
	var in wire.SettingsCheckParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid settings parameters"}
		}
	}
	var cfg config
	if len(in.Config) > 0 && string(in.Config) != "null" {
		if err := json.Unmarshal(in.Config, &cfg); err != nil {
			return checkFail("设置读不懂，请重新填写后再保存"), nil
		}
	}
	if _, err := parseProxy(cfg.Proxy); err != nil {
		// parseProxy's own words may quote the proxy's user name; these never quote the value.
		return checkFail("代理格式不对：请填 http://主机:端口 或 https://主机:端口（可带 用户名:密码@），不带路径、查询或 #"), nil
	}
	if model := strings.TrimSpace(cfg.DefaultModel); model != "" && validModel(model) != nil {
		return checkFail("默认模型不是有效的模型 id（字母或数字开头，只能用字母、数字和 ._:-，最多 128 个字符）；可以填 cursorcloud_models 列出的 id 或 default"), nil
	}
	if ref := strings.TrimSpace(cfg.DefaultRef); ref != "" && validRef(ref, "ref") != nil {
		return checkFail("默认基准分支不是有效的分支名或提交（只能用字母、数字和 ._/@+-，不能含 .. 或以 / 结尾）"), nil
	}
	key := strings.TrimSpace(in.Secrets["api_key"])
	if key == "" {
		return wire.SettingsCheckResult{Ok: true}, nil // nothing to try; the status and page ask for a key
	}
	if strings.IndexFunc(key, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return checkFail("API Key 里不该有空格、换行或控制字符：请从 Cursor 控制台重新完整复制后粘贴"), nil
	}
	running, runningCfg := a.api()
	if key == running.key && strings.TrimSpace(cfg.Proxy) == strings.TrimSpace(runningCfg.Proxy) && running.err == nil {
		return wire.SettingsCheckResult{Ok: true}, nil // the key and the route to Cursor stay as they run now
	}
	c := newClient(running.base.String(), key, cfg.Proxy)
	ctx, cancel := context.WithTimeout(ctx, checkBudget)
	defer cancel()
	_, err := c.me(ctx)
	if err == nil {
		return wire.SettingsCheckResult{Ok: true}, nil
	}
	return checkFail(c.redact(checkWords(ctx, err, strings.TrimSpace(cfg.Proxy) != ""))), nil
}

// forbiddenCode is " <code>" from an errForbidden that carries Cursor's error code, else "".
func forbiddenCode(err error) string {
	text := err.Error()
	if i := strings.LastIndex(text, "("); i >= 0 && strings.HasSuffix(text, ")") {
		code := text[i+1 : len(text)-1]
		if code != "" && len(code) <= 80 && !strings.ContainsAny(code, " :") {
			return " " + code
		}
	}
	return ""
}

func checkFail(msg string) wire.SettingsCheckResult {
	return wire.SettingsCheckResult{Ok: false, Error: clipText(oneLine(msg), 280)}
}

// checkWords says in one sentence why GET /v1/me failed. Network details are clipped and never carry the key, its
// Bearer or Basic form or proxy credentials (the caller redacts them once more).
func checkWords(ctx context.Context, err error, viaProxy bool) string {
	var ae *apiError
	switch {
	case errors.Is(err, errToken):
		return "Cursor 拒绝了这把 API Key（401/403 · 401）：Key 无效或已撤销（服务账号 Key 也可能缺少 agent 权限）。请在 Cursor 控制台重新创建并完整复制后再保存"
	case errors.Is(err, errForbidden):
		return "Cursor 认出了这把 Key 但不允许调用 Cloud Agents API（401/403 · 403" + forbiddenCode(err) + "）：Fine-grained API Key 需要勾选 Cloud Agents API 权限，或账号套餐 / 功能未开通。请在 Cursor 控制台调整权限或换一把 Key"
	case errors.Is(err, errRateLimited):
		return "Cursor 限流了（429），Key 没能验证：过一会儿再保存"
	case ctx.Err() != nil:
		if viaProxy {
			return "8 秒内没经代理连上 api.cursor.com，Key 没能验证：检查代理地址和网络后再保存"
		}
		return "8 秒内没连上 api.cursor.com，Key 没能验证：检查网络，必要时在「高级」里填代理后再保存"
	case errors.Is(err, errUnavailable):
		where := "连不上 api.cursor.com"
		if viaProxy {
			where = "经代理连不上 api.cursor.com（检查代理地址、端口和用户名密码）"
		}
		detail := strings.TrimSpace(strings.TrimPrefix(err.Error(), errUnavailable.Error()+":"))
		return where + "，Key 没能验证：" + clipText(detail, 120)
	case errors.Is(err, errRedirect):
		return "Cursor 返回了重定向，为了让 Key 只发往 api.cursor.com 已拒绝，Key 没能验证"
	case errors.As(err, &ae):
		return "Cursor 没接受验证请求（" + clipText(ae.Error(), 160) + "），Key 没能验证：过一会儿再保存"
	}
	return "Key 没能验证：" + clipText(err.Error(), 160)
}
