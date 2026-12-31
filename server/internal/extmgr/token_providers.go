package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Lark token providers (docs/extensions/lark-token-providers.md): extension-supplied tenant tokens, user tokens and
// long-connection endpoints without keeping or sending an app secret. Sensitive request/response values are never logged.

var (
	// larkTokenCallTimeout bounds one lark_tokens call.
	larkTokenCallTimeout = 15 * time.Second
	// larkTokenCallsMost calls per provider per larkTokenWindow; more are refused before reaching it.
	larkTokenCallsMost = 120
	larkTokenWindow    = time.Minute
)

// The most of a provider's answer the manager takes, the same as protocol.schema.json's.
const (
	larkTokenMost    = 16384
	larkScopeMost    = 8192
	larkEndpointMost = 4096
	larkTokenWhyMost = 200
)

// The audit's words for the calls.
const (
	larkCallTenant      = "tenant"
	larkCallUserCode    = "user_code"
	larkCallUserRefresh = "user_refresh"
	larkCallEndpoint    = "endpoint"
)

// larkTokenError is why a provider gave no token. Words are localized and never hold sensitive values.
type larkTokenError struct {
	Code         string
	RetryAfter   float64 // wait for rate_limited, in seconds (0: unknown)
	PlatformCode int     // Feishu/Lark numeric platform error code (0: unknown)
	err          error
}

// Error is the error's words; one made with only a Code (a test's) is its code.
func (e *larkTokenError) Error() string {
	if e.err == nil {
		return e.Code
	}
	return e.err.Error()
}

func (e *larkTokenError) Unwrap() error { return e.err }

func (e *larkTokenError) PlatformErrorCode() int { return e.PlatformCode }

func (e *larkTokenError) RetryAfterDuration() time.Duration {
	if e.RetryAfter <= 0 || math.IsNaN(e.RetryAfter) {
		return 0
	}
	if e.RetryAfter >= float64(math.MaxInt64/int64(time.Second)) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(e.RetryAfter * float64(time.Second))
}

// FinalToken reports failures that retrying immediately cannot fix.
func (e *larkTokenError) FinalToken() bool {
	switch e.Code {
	case "no_provider", "wrong_kind", "refused", "invalid_grant", "too_long", "bad_answer", "rate_limited":
		return true
	}
	return false
}

// Text is the error in l.
func (e *larkTokenError) Text(l i18n.Lang) string {
	if e.err == nil {
		return e.Code
	}
	return i18n.Localize(e.err, l)
}

func larkTokenErr(code string, args i18n.Args) *larkTokenError {
	return &larkTokenError{Code: code, err: i18n.Err("hub-extension_lark_tokens."+code, args)}
}

// larkTokenKind maps an app domain to its provider kind ("lark" or "feishu").
func larkTokenKind(domain string) string {
	if botcard.ResolveDomain(domain) == botcard.DomainLark {
		return string(wire.LarkTokenKindLark)
	}
	return string(wire.LarkTokenKindFeishu)
}

// larkTokenProviders are the contributions that are on and supply kind's apps ("" every kind), for the settings.
func (h *Manager) larkTokenProviders(kind string) []extension.LarkTokenProvider {
	if !h.startedNow() || h.extensions == nil {
		return nil
	}
	return h.extensions.reg.LarkTokenProviders(kind)
}

// larkTokenUnready is why no provider can be asked now: none is named, or the manager is not running extensions.
func (h *Manager) larkTokenUnready(provider string) *larkTokenError {
	if provider == "" {
		return larkTokenNoneNamed()
	}
	if !h.startedNow() || h.extensions == nil {
		return larkTokenErr("provider_off", i18n.Args{"provider": provider})
	}
	return nil
}

// larkTokenNoneNamed is no_provider when manager.json names no provider or an invalid token_source.
func larkTokenNoneNamed() *larkTokenError {
	return &larkTokenError{Code: "no_provider", err: i18n.Err("hub-extension_lark_tokens.no_provider_named")}
}

// larkTenantToken fetches a tenant access token from provider. Errors are *larkTokenError.
func (h *Manager) larkTenantToken(ctx context.Context, provider, appID, domain string) (wire.LarkTenantTokenResult, error) {
	if err := h.larkTokenUnready(provider); err != nil {
		return wire.LarkTenantTokenResult{}, err
	}
	ps := h.extensions
	return larkTokenCall(ctx, ps, extwire.LarkTokensTenantMethod, provider, appID, domain, larkCallTenant, nil,
		func(contribution string) wire.LarkTenantTokenParams {
			return wire.LarkTenantTokenParams{Contribution: contribution, AppID: wire.LarkAppID(appID), Domain: botcard.ResolveDomain(domain)}
		},
		func(name string, r wire.LarkTenantTokenResult) *larkTokenError {
			return checkLarkAccessToken(name, r.AccessToken, r.ExpiresIn)
		})
}

// larkUserToken trades p's code or refresh token via provider without retries. Errors are *larkTokenError.
func (h *Manager) larkUserToken(ctx context.Context, provider string, p wire.LarkUserTokenParams) (wire.LarkUserTokenResult, error) {
	if err := h.larkTokenUnready(provider); err != nil {
		return wire.LarkUserTokenResult{}, err
	}
	call := larkCallUserCode
	switch p.GrantType {
	case wire.LarkUserGrantTypeAuthorizationCode:
		if p.Code == "" {
			return wire.LarkUserTokenResult{}, larkTokenErr("failed", i18n.Args{"provider": provider, "why": "no authorization code"})
		}
	case wire.LarkUserGrantTypeRefreshToken:
		call = larkCallUserRefresh
		if p.RefreshToken == "" {
			return wire.LarkUserTokenResult{}, larkTokenErr("failed", i18n.Args{"provider": provider, "why": "no refresh token"})
		}
	default:
		return wire.LarkUserTokenResult{}, larkTokenErr("failed", i18n.Args{"provider": provider, "why": "unknown grant type"})
	}
	sent := []string{p.Code, p.CodeVerifier, p.RefreshToken, p.RedirectUri}
	return larkTokenCall(ctx, h.extensions, extwire.LarkTokensUserMethod, provider, string(p.AppID), p.Domain, call, sent,
		func(contribution string) wire.LarkUserTokenParams {
			q := p
			q.Contribution, q.Domain = contribution, botcard.ResolveDomain(p.Domain)
			return q
		},
		func(name string, r wire.LarkUserTokenResult) *larkTokenError {
			if e := checkLarkAccessToken(name, r.AccessToken, r.ExpiresIn); e != nil {
				return e
			}
			switch {
			case len(r.RefreshToken) > larkTokenMost || len(r.Scope) > larkScopeMost || len(r.TokenType) > 32:
				return larkTokenErr("too_long", i18n.Args{"provider": name})
			case r.RefreshToken != "" && !tokenText(r.RefreshToken):
				return larkTokenErr("bad_answer", i18n.Args{"provider": name, "why": "the refresh token has spaces or control characters"})
			case r.RefreshTokenExpiresIn < 0:
				return larkTokenErr("bad_answer", i18n.Args{"provider": name, "why": "a negative refresh_token_expires_in"})
			case strings.ContainsFunc(r.Scope+string(r.TokenType), unicode.IsControl):
				return larkTokenErr("bad_answer", i18n.Args{"provider": name, "why": "control characters in scope or token_type"})
			}
			return nil
		})
}

// larkEndpoint fetches the event long-connection endpoint and client config from provider. Errors are *larkTokenError.
func (h *Manager) larkEndpoint(ctx context.Context, provider, appID, domain string) (wire.LarkEndpointResult, error) {
	if err := h.larkTokenUnready(provider); err != nil {
		return wire.LarkEndpointResult{}, err
	}
	base := botcard.ResolveDomain(domain)
	return larkTokenCall(ctx, h.extensions, extwire.LarkTokensEndpointMethod, provider, appID, domain, larkCallEndpoint, nil,
		func(contribution string) wire.LarkEndpointParams {
			return wire.LarkEndpointParams{Contribution: contribution, AppID: wire.LarkAppID(appID), Domain: base}
		},
		func(name string, r wire.LarkEndpointResult) *larkTokenError {
			if len(r.URL) > larkEndpointMost {
				return larkTokenErr("too_long", i18n.Args{"provider": name})
			}
			u, err := url.Parse(r.URL)
			// ws:// only for an app whose platform itself is plain http (a test's or a private deployment's).
			ok := err == nil && u.Host != "" && !strings.ContainsFunc(r.URL, unicode.IsSpace) &&
				(u.Scheme == "wss" || (u.Scheme == "ws" && strings.HasPrefix(base, "http://")))
			if !ok {
				return larkTokenErr("bad_answer", i18n.Args{"provider": name, "why": "the address is not a wss:// URL"})
			}
			return nil
		})
}

// checkLarkAccessToken holds an answer's access token and lifetime to the protocol.
func checkLarkAccessToken(name, token string, expiresIn int) *larkTokenError {
	switch {
	case token == "":
		return larkTokenErr("bad_answer", i18n.Args{"provider": name, "why": "no access token"})
	case len(token) > larkTokenMost:
		return larkTokenErr("too_long", i18n.Args{"provider": name})
	case !tokenText(token):
		return larkTokenErr("bad_answer", i18n.Args{"provider": name, "why": "the access token has spaces or control characters"})
	case expiresIn < 1:
		return larkTokenErr("bad_answer", i18n.Args{"provider": name, "why": "expires_in is not a positive number of seconds"})
	}
	return nil
}

// tokenText is a token that goes into an Authorization header as it is: no spaces, no control characters.
func tokenText(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

// larkTokenProvider is the provider a setting names when it supplies domain's apps, and its running program.
func (ps *extensions) larkTokenProvider(id, domain string) (extension.LarkTokenProvider, *hubExtension, *larkTokenError) {
	if id == "" {
		return extension.LarkTokenProvider{}, nil, larkTokenNoneNamed()
	}
	prov, ok := ps.reg.LarkTokenProviderFor(id)
	if !ok {
		return extension.LarkTokenProvider{}, nil, larkTokenErr("no_provider", i18n.Args{"provider": id})
	}
	if kind := larkTokenKind(domain); !prov.Supplies(kind) {
		return prov, nil, larkTokenErr("wrong_kind", i18n.Args{"provider": prov.Name(), "kind": kind})
	}
	hp := ps.get(prov.Extension())
	if hp == nil || hp.proc == nil {
		return prov, nil, larkTokenErr("provider_off", i18n.Args{"provider": prov.Name()})
	}
	return prov, hp, nil
}

// larkTokenCall runs one lark_tokens call with rate limit, timeout, validation, audit and redaction.
func larkTokenCall[P, R any](ctx context.Context, ps *extensions, m buswire.Method[P, R], id, appID, domain, call string,
	sent []string, params func(contribution string) P, check func(name string, r R) *larkTokenError) (R, error) {
	var zero R
	prov, hp, perr := ps.larkTokenProvider(id, domain)
	audited := prov.Extension()
	if audited == "" {
		audited, _, _ = strings.Cut(id, "/")
	}
	fail := func(e *larkTokenError) (R, error) {
		if audited != "" && ps.h != nil {
			ps.h.audit(ctx, audited, "lark_token_failed", "settings", map[string]any{"app_id": appID, "call": call, "result": e.Code})
		}
		ps.logf("plugin %s: %s for app %s: %s", audited, m.Name, appID, e.Code)
		return zero, e
	}
	if perr != nil {
		return fail(perr)
	}
	if !ps.larkTokens.allow(prov.Extension()) {
		return fail(larkTokenErr("rate_limited", i18n.Args{"provider": prov.Name()}))
	}
	cctx, cancel := context.WithTimeout(ctx, larkTokenCallTimeout)
	defer cancel()
	res, err := buswire.Call(cctx, hp.proc, m, params(prov.Contribution()))
	if err != nil {
		return fail(larkProviderError(prov, err, cctx.Err() != nil && ctx.Err() == nil, sent))
	}
	if e := check(prov.Name(), res); e != nil {
		return fail(e)
	}
	if ps.h != nil {
		ps.h.audit(ctx, prov.Extension(), "lark_token_issued", "settings", map[string]any{"app_id": appID, "call": call, "result": "ok"})
	}
	ps.logf("plugin %s: %s for app %s: ok", prov.Extension(), m.Name, appID)
	return res, nil
}

// larkProviderError converts a provider error to a *larkTokenError with optional retry_after and platform_code.
func larkProviderError(prov extension.LarkTokenProvider, err error, timedOut bool, sent []string) *larkTokenError {
	args := i18n.Args{"provider": prov.Name()}
	if timedOut {
		args["why"] = "no answer in " + larkTokenCallTimeout.String()
		return larkTokenErr("failed", args)
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		args["why"] = larkProviderWords(err.Error(), sent)
		return larkTokenErr("failed", args)
	}
	var out *larkTokenError
	switch re.Code {
	case "invalid_grant", "rate_limited":
		out = larkTokenErr(re.Code, args)
	case "refused", "unavailable":
		args["why"] = larkProviderWords(re.Message, sent)
		out = larkTokenErr(re.Code, args)
	case extension.CodeUnknownMethod, extension.CodeNoContribution:
		args["why"] = "it does not supply tokens (an older version?)"
		out = larkTokenErr("failed", args)
	default:
		args["why"] = larkProviderWords(re.Message, sent)
		out = larkTokenErr("failed", args)
	}
	applyLarkProviderData(out, re.Data)
	return out
}

func applyLarkProviderData(out *larkTokenError, data json.RawMessage) {
	if len(data) == 0 {
		return
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	var raw map[string]any
	if dec.Decode(&raw) != nil {
		return
	}
	if out.Code == "rate_limited" {
		if n, ok := raw["retry_after"].(json.Number); ok {
			if secs, err := n.Float64(); err == nil && secs > 0 && !math.IsNaN(secs) {
				out.RetryAfter = secs
			}
		}
	}
	out.PlatformCode = decodeLarkPlatformCode(raw["platform_code"])
}

func decodeLarkPlatformCode(v any) int {
	switch n := v.(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil && i >= math.MinInt && i <= math.MaxInt {
			return int(i)
		}
		if f, err := n.Float64(); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && math.Trunc(f) == f && f >= -(1<<53) && f <= (1<<53) {
			return int(f)
		}
	case float64:
		if !math.IsNaN(n) && !math.IsInf(n, 0) && math.Trunc(n) == n && n >= -(1<<53) && n <= (1<<53) {
			return int(n)
		}
	case int:
		return n
	}
	return 0
}

// larkProviderWords normalizes, clips and redacts request secrets from a provider error message.
func larkProviderWords(s string, sent []string) string {
	for _, v := range sent {
		if v != "" {
			s = strings.ReplaceAll(s, v, "…")
		}
	}
	return providerWords(s, larkTokenWhyMost)
}
