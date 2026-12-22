package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

var _ ext.AuthWithParams = (*app)(nil)

const (
	authStepClientJSON = "client_json"
	authStepAuthorize  = "authorize"
	authStepEnableAPI  = "enable_api"
)

func (a *app) credModeMessage(mode string) string {
	switch mode {
	case credModePersonalJSON:
		return "已使用 Personal JSON 凭据"
	default:
		return "未配置 Personal JSON 凭据"
	}
}

func (a *app) notifyAuthAndPage() {
	a.mu.RLock()
	hub := a.hub
	a.mu.RUnlock()
	if hub != nil {
		_ = hub.AuthChanged()
		_ = hub.Invalidate(pageUI)
	}
}

// Status implements ext.Auth (auth.status): local state only, fast (<10s).
func (a *app) Status(_ context.Context) (wire.AuthStatus, error) {
	a.mu.RLock()
	ts := a.client.auth
	lastErr := a.lastErr
	a.mu.RUnlock()

	mode := ts.credentialMode()
	account := ts.accountLabel()

	if ts.configured() {
		if lastErr != nil {
			detail := clipText(lastErr.Error(), 220)
			switch {
			case errors.Is(lastErr, errAuth):
				return wire.AuthStatus{
					State:   "expired",
					Account: account,
					Message: "Google 授权已失效，请重新授权：" + detail,
				}, nil
			case errors.Is(lastErr, errServiceDisabled):
				return wire.AuthStatus{
					State:   "signed_in",
					Account: account,
					Message: "已登录（" + a.credModeMessage(mode) + "），但 Google Tasks API 未启用：" + detail,
				}, nil
			case errors.Is(lastErr, errInsufficientScope):
				return wire.AuthStatus{
					State:   "signed_in",
					Account: account,
					Message: "已登录（" + a.credModeMessage(mode) + "），但缺少 Google Tasks 权限范围：" + detail,
				}, nil
			default:
				return wire.AuthStatus{
					State:   "signed_in",
					Account: account,
					Message: "已登录（" + a.credModeMessage(mode) + "），最近请求报错：" + detail,
				}, nil
			}
		}
		return wire.AuthStatus{
			State:   "signed_in",
			Account: account,
			Message: a.credModeMessage(mode),
		}, nil
	}

	if ts.pendingAuthURL() != "" {
		if ts.pendingIsLoopback() {
			return wire.AuthStatus{
				State:   "pending",
				Message: "等待浏览器完成 Google 本机回环 OAuth 授权回调（" + a.credModeMessage(mode) + "）",
			}, nil
		}
		return wire.AuthStatus{
			State:   "pending",
			Message: "等待完成 Google OAuth 授权并粘贴回调 URL 或授权码（" + a.credModeMessage(mode) + "）",
		}, nil
	}

	if ts.hasClientCredentials() {
		return wire.AuthStatus{
			State:   "signed_out",
			Message: "已保存客户端凭据（" + a.credModeMessage(mode) + "），点击登录完成 Google 授权",
		}, nil
	}

	return wire.AuthStatus{
		State:   "signed_out",
		Message: "未配置客户端凭据：点击登录按指引通过 Google Personal 模式粘贴 client_secret_*.json",
	}, nil
}

func clientJSONPrompt(errMsg string) wire.AuthPrompt {
	return wire.AuthPrompt{
		Step: authStepClientJSON,
		URL:  googlePersonalSetupURL,
		Hint: "第 1 步：点击上方链接打开 Google Personal 一键配置页（Personal 受众 + Desktop AI Agent 客户端），下载 client_secret_*.json。\n" +
			"注意：Google Personal 一键配置页新建项目后默认不会自动启用 Google Tasks API，粘贴 JSON 后下一步会提供一键启用直链。\n\n" +
			"第 2 步：将下载的 client_secret_*.json 整段原文粘贴到下方输入框并提交。",
		Fields: []wire.AuthField{
			{
				Name:        "client_json",
				Label:       "client_secret_*.json 完整内容",
				Secret:      true,
				Placeholder: `{"installed":{"client_id":"...","client_secret":"..."}}`,
			},
		},
		Error: errMsg,
	}
}

func authorizePrompt(authURL, enableURL, prefixNote, errMsg string) wire.AuthPrompt {
	hint := "第 3 步（重要提示）：Google Personal 一键配置页新建项目后默认不会自动启用 Google Tasks API。建议先顺手启用 Tasks API（" + enableURL + "），否则授权后拉取任务会报 403。\n\n" +
		"第 4 步：点击上方 Google 授权链接在浏览器中点击「允许」，跳转后复制地址栏完整 URL（或仅复制 code）粘贴到下方完成连接。\n\n" +
		"如需更换新的 Personal 模式 client_secret_*.json，也可直接在此粘贴完整 JSON。"
	if prefixNote != "" {
		hint = prefixNote + "\n\n" + hint
	}
	return wire.AuthPrompt{
		Step: authStepAuthorize,
		URL:  authURL,
		Hint: hint,
		Fields: []wire.AuthField{
			{
				Name:        "callback_input",
				Label:       "回调 URL / 授权码（或粘贴新 client_secret_*.json）",
				Placeholder: "http://localhost/?state=...&code=...",
			},
		},
		Error: errMsg,
	}
}

func loopbackAuthorizePrompt(flow pendingOAuth, enableURL, prefixNote string) wire.AuthPrompt {
	hint := "浏览器将自动打开 Google 授权页并在您点击「允许」后通过本机回环回调自动完成连接，无需手动复制粘贴回调 URL。\n\n" +
		"重要提示：Google Personal 一键配置页新建项目后默认不会自动启用 Google Tasks API。如尚未启用，可顺手打开 " + enableURL + " 开启（授权后若检测到未启用也会提供一键启用并重试）。"
	if prefixNote != "" {
		hint = prefixNote + "\n\n" + hint
	}
	return wire.AuthPrompt{
		Step:      authStepAuthorize,
		Kind:      wire.AuthPromptKindLoopbackOauth,
		URL:       flow.AuthURL,
		State:     wire.AuthPromptState(flow.State),
		ExpiresAt: flow.CreatedAt.Add(oauthFlowTTL),
		Hint:      hint,
	}
}

func enableAPIPrompt(enableURL, errMsg string) wire.AuthPrompt {
	return wire.AuthPrompt{
		Step: authStepEnableAPI,
		URL:  enableURL,
		Hint: "Google 授权已成功，令牌已加密保存！但即时探测发现当前 Google Cloud 项目尚未启用 Google Tasks API（HTTP 403）。\n\n" +
			"请点击上方链接开启 Google Tasks API（无需重新授权，开启后等待约 10–60 秒），然后直接点击下方确认按钮立即重试。",
		Error: errMsg,
	}
}

// Step implements ext.Auth (auth.step) and reads any loopback callback_url from ctx.
func (a *app) Step(ctx context.Context, step string, values map[string]string) (wire.AuthPrompt, error) {
	return a.stepWithCallback(ctx, step, values, ext.AuthCallbackURL(ctx))
}

// StepParams implements ext.AuthWithParams (auth.step with full wire.AuthStepParams).
func (a *app) StepParams(ctx context.Context, params wire.AuthStepParams) (wire.AuthPrompt, error) {
	cb := params.CallbackURL
	if cb == "" {
		cb = ext.AuthCallbackURL(ctx)
	}
	return a.stepWithCallback(ctx, params.Step, params.Values, cb)
}

func (a *app) stepWithCallback(ctx context.Context, step string, values map[string]string, callbackURL string) (wire.AuthPrompt, error) {
	if callbackURL != "" {
		if err := validateLoopbackCallbackURL(callbackURL); err != nil {
			return wire.AuthPrompt{}, &ext.Error{
				Code:    "invalid",
				Message: "invalid loopback callback_url: " + err.Error(),
			}
		}
	}

	a.mu.RLock()
	ts := a.client.auth
	a.mu.RUnlock()

	switch step {
	case "":
		if !ts.hasClientCredentials() {
			return clientJSONPrompt(""), nil
		}
		if callbackURL != "" {
			flow, err := ts.startOAuthWithRedirect(callbackURL, true)
			if err != nil {
				return clientJSONPrompt(err.Error()), nil
			}
			a.notifyAuthAndPage()
			return loopbackAuthorizePrompt(flow, ts.tasksEnableURL(nil), "当前凭据状态："+a.credModeMessage(ts.credentialMode())), nil
		}
		authURL, err := ts.startOAuth()
		if err != nil {
			return clientJSONPrompt(err.Error()), nil
		}
		a.notifyAuthAndPage()
		return authorizePrompt(authURL, ts.tasksEnableURL(nil), "当前凭据状态："+a.credModeMessage(ts.credentialMode()), ""), nil

	case authStepClientJSON:
		raw := strings.TrimSpace(values["client_json"])
		creds, err := parseGoogleClientJSON(raw)
		if err != nil {
			return clientJSONPrompt(err.Error()), nil
		}
		if err := ts.savePersonalClientJSON(creds); err != nil {
			return clientJSONPrompt(err.Error()), nil
		}
		a.mu.Lock()
		a.lists, a.listsAt = nil, time.Time{}
		a.lastErr = nil
		a.mu.Unlock()
		if callbackURL != "" {
			flow, err := ts.startOAuthWithRedirect(callbackURL, true)
			if err != nil {
				return clientJSONPrompt(err.Error()), nil
			}
			a.notifyAuthAndPage()
			return loopbackAuthorizePrompt(flow, ts.tasksEnableURL(nil), "已加密保存 Personal JSON 凭据（oauth-client.enc，0600）。"), nil
		}
		authURL, err := ts.startOAuth()
		if err != nil {
			return clientJSONPrompt(err.Error()), nil
		}
		a.notifyAuthAndPage()
		return authorizePrompt(authURL, ts.tasksEnableURL(nil), "已加密保存 Personal JSON 凭据（oauth-client.enc，0600）。", ""), nil

	case authStepAuthorize:
		input := strings.TrimSpace(values["callback_input"])
		_, hasCode := values["code"]
		_, hasState := values["state"]
		_, hasOAuthErr := values["error"]

		if input == "" && (hasCode || hasState || hasOAuthErr) {
			if strings.TrimSpace(values["error"]) != "" {
				return wire.AuthPrompt{
					Step:  authStepAuthorize,
					Error: errAuthDenied.Error(),
				}, nil
			}
			callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			if err := ts.exchangeLoopbackCode(callCtx, values["code"], values["state"]); err != nil {
				return wire.AuthPrompt{
					Step:  authStepAuthorize,
					Error: err.Error(),
				}, nil
			}
			return a.finishAuthorizedAndProbe(callCtx, ts), nil
		}

		if strings.HasPrefix(input, "{") {
			creds, err := parseGoogleClientJSON(input)
			if err != nil {
				authURL := ts.pendingAuthURL()
				if authURL == "" {
					authURL, _ = ts.startOAuth()
				}
				return authorizePrompt(authURL, ts.tasksEnableURL(nil), "", err.Error()), nil
			}
			if err := ts.savePersonalClientJSON(creds); err != nil {
				authURL := ts.pendingAuthURL()
				if authURL == "" {
					authURL, _ = ts.startOAuth()
				}
				return authorizePrompt(authURL, ts.tasksEnableURL(nil), "", err.Error()), nil
			}
			a.mu.Lock()
			a.lists, a.listsAt = nil, time.Time{}
			a.lastErr = nil
			a.mu.Unlock()
			if callbackURL != "" {
				flow, err := ts.startOAuthWithRedirect(callbackURL, true)
				if err != nil {
					return clientJSONPrompt(err.Error()), nil
				}
				a.notifyAuthAndPage()
				return loopbackAuthorizePrompt(flow, ts.tasksEnableURL(nil), "已切换并加密保存 Personal JSON 凭据，请完成新授权。"), nil
			}
			authURL, err := ts.startOAuth()
			if err != nil {
				return clientJSONPrompt(err.Error()), nil
			}
			a.notifyAuthAndPage()
			return authorizePrompt(authURL, ts.tasksEnableURL(nil), "已切换并加密保存 Personal JSON 凭据，请使用下方新链接完成授权。", ""), nil
		}

		callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if err := ts.exchangeCode(callCtx, input); err != nil {
			authURL := ts.pendingAuthURL()
			if authURL == "" {
				authURL, _ = ts.startOAuth()
			}
			return authorizePrompt(authURL, ts.tasksEnableURL(nil), "", err.Error()), nil
		}
		return a.finishAuthorizedAndProbe(callCtx, ts), nil

	case authStepEnableAPI:
		callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		probeErr := a.client.probeTasksAPI(callCtx)
		a.record(probeErr)
		if probeErr == nil {
			a.mu.Lock()
			a.lists, a.listsAt = nil, time.Time{}
			a.mu.Unlock()
			a.notifyAuthAndPage()
			return wire.AuthPrompt{
				Done:    true,
				Account: ts.accountLabel(),
			}, nil
		}
		a.notifyAuthAndPage()
		if errors.Is(probeErr, errServiceDisabled) {
			return enableAPIPrompt(ts.tasksEnableURL(probeErr), "Google Tasks API 仍未生效（启用后通常需等待 10–60 秒），请稍候再点重试："+clipText(probeErr.Error(), 200)), nil
		}
		return enableAPIPrompt(ts.tasksEnableURL(probeErr), clipText(probeErr.Error(), 200)), nil

	default:
		// Unknown step: restart cleanly.
		return a.stepWithCallback(ctx, "", nil, callbackURL)
	}
}

func (a *app) finishAuthorizedAndProbe(callCtx context.Context, ts *tokenSource) wire.AuthPrompt {
	a.mu.Lock()
	a.lists, a.listsAt = nil, time.Time{}
	a.lastErr = nil
	a.mu.Unlock()

	probeErr := a.client.probeTasksAPI(callCtx)
	a.record(probeErr)
	a.notifyAuthAndPage()
	if errors.Is(probeErr, errServiceDisabled) {
		return enableAPIPrompt(ts.tasksEnableURL(probeErr), "")
	}
	return wire.AuthPrompt{
		Done:    true,
		Account: ts.accountLabel(),
	}
}

// Logout implements ext.Auth (auth.logout).
func (a *app) Logout(ctx context.Context) (wire.AuthStatus, error) {
	a.mu.RLock()
	ts := a.client.auth
	a.mu.RUnlock()

	if err := ts.disconnect(); err != nil {
		return wire.AuthStatus{}, err
	}
	a.mu.Lock()
	a.lists, a.listsAt = nil, time.Time{}
	a.lastErr = nil
	a.mu.Unlock()
	a.notifyAuthAndPage()
	return a.Status(ctx)
}
