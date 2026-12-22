package main

import (
	"context"
	"time"
)

// doctor reports native official-API login health. The native backend has no
// runtime dependency on the aliyunpan CLI or any third-party relay.
func (a *app) doctor(_ context.Context) map[string]any {
	out := map[string]any{
		"extension":    about.ID,
		"version":      about.Version,
		"backend":      "official_web_api",
		"cli_required": false,
		"third_party":  "none",
	}
	// Open Platform status (formal route for permanent private shares).
	openConfigured := a.open != nil && a.open.configured()
	out["open_platform_configured"] = openConfigured
	if a.open != nil {
		if ot, err := a.open.loadToken(); err == nil && ot.AccessToken != "" {
			out["open_platform_logged_in"] = true
			out["open_platform_account"] = firstNonEmpty(ot.Nickname, ot.UserID)
			if !ot.ExpireAt.IsZero() {
				out["open_platform_token_expires_at"] = ot.ExpireAt.Format(time.RFC3339)
			}
		} else {
			out["open_platform_logged_in"] = false
		}
	}

	if rec, err := (&tokenStore{path: a.dataPath("official-token.json")}).loadWeb(); err == nil && rec.AccessToken != "" {
		out["logged_in"] = true
		out["account"] = firstNonEmpty(rec.Nickname, rec.UserName)
		out["state"] = "ready"
		out["ok"] = true
		if !rec.ExpireAt.IsZero() {
			out["token_expires_at"] = rec.ExpireAt.Format(time.RFC3339)
		}
		if openConfigured {
			out["share_backend"] = "open_platform_if_authorized_else_web"
		}
		return out
	}
	out["logged_in"] = false
	out["state"] = "logged_out"
	out["ok"] = true
	if openConfigured {
		out["message"] = "网页协议未登录；已配置开放平台 AppId，可调用 personaalipan_open_login_start 授权后使用正式分享接口。"
	} else {
		out["message"] = "未登录，请调用 personaalipan_login_start 用阿里云盘 App 扫码（官方直连，仅一步）；如需创建私密永久分享，请配置开放平台 AppId/AppSecret。"
	}
	return out
}
