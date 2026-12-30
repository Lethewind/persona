package larkauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/larkauth/internal/wire"
)

// The token endpoint (OAuth v2 on the open platform) answers both ways: the platform's {code, msg} with code 0 for
// success, and an OAuth {error, error_description} with a 4xx status. Both are read on every answer.
// https://open.feishu.cn/document/authentication-management/access-token/get-user-access-token

// Codes of the token endpoint that mean the grant itself is gone: the refresh token expired, was revoked or was
// already used (rotated), or the code is not valid. Authorizing again is the only way on.
var invalidGrantCodes = map[int]bool{20037: true, 20064: true, 20073: true, 20074: true}

// Codes that mean the user token was refused on a call made with it.
var tokenRefusedCodes = map[int]bool{99991661: true, 99991663: true, 99991664: true, 99991668: true, 99991677: true}

// codeRateLimited is the gateway's "too many requests" code, which older endpoints answer with HTTP 400.
const codeRateLimited = 99991400

// answerLimit bounds what is read of any answer: token and user-info answers are small.
const answerLimit = 1 << 20

// userInfoAttempts and userInfoBackoff are how a user-info read is tried again after a transient failure. The token
// it needs was just issued and cannot be asked for again, so a short wait is worth more than a failed authorization.
const userInfoAttempts = 3

var userInfoBackoff = []time.Duration{300 * time.Millisecond, time.Second}

// userInfoMostWait is the longest wait a rate limit may ask for before a user-info read gives up.
const userInfoMostWait = 30 * time.Second

type tokenAnswer struct {
	Credentials
	Code  int    `json:"code"`
	Error string `json:"error"`
}

// failed reports whether the answer is not a token.
func (a tokenAnswer) failed(status int) bool {
	return status/100 != 2 || a.Code != 0 || a.Error != "" || a.AccessToken == ""
}

// Exchange trades the code the authorization page redirected with for a token, then reads whose it is. The code works
// once; a failure is not retried here.
func (u *Client) Exchange(ctx context.Context, code, redirectURI, verifier string) (Token, error) {
	return u.requestToken(ctx, Grant{
		GrantType: wire.GrantAuthorizationCode, Code: code, RedirectURI: redirectURI, CodeVerifier: verifier,
	})
}

// Refresh trades refreshToken for a new pair. The platform rotates the refresh token, so the old one stops working
// as soon as this answers: the caller persists the pair before anyone refreshes again. An answer without a new
// refresh token keeps the old one. Who the token belongs to is read again when the platform answers; a failed
// read never fails the refresh (the new pair must not be lost over it).
func (u *Client) Refresh(ctx context.Context, refreshToken string) (Token, error) {
	return u.requestToken(ctx, Grant{GrantType: wire.GrantRefreshToken, RefreshToken: refreshToken})
}

// Issue trades grant and answers what the platform did, without reading whose token it is: a caller that hands the
// pair on must not lose it to a later request. The code or refresh token works once, so a failure is not retried.
func (u *Client) Issue(ctx context.Context, grant Grant) (Credentials, error) {
	ans, err := u.issue(ctx, grant)
	return ans.Credentials, err
}

// Identify reads whose accessToken is.
func (u *Client) Identify(ctx context.Context, accessToken string) (Token, error) {
	tok := Token{AccessToken: accessToken}
	err := u.identify(ctx, &tok)
	return tok, err
}

func (u *Client) issue(ctx context.Context, grant Grant) (tokenAnswer, error) {
	op := "exchange"
	if grant.GrantType == wire.GrantRefreshToken {
		op = "refresh"
	}
	var ans tokenAnswer
	var h http.Header
	var err error
	status := http.StatusOK
	if u.userToken != nil {
		ans.Credentials, err = u.userToken(ctx, grant)
	} else {
		body := map[string]string{
			"grant_type":    string(grant.GrantType),
			"client_id":     string(u.app.AppID),
			"client_secret": u.app.AppSecret,
		}
		if grant.GrantType == wire.GrantRefreshToken {
			body["refresh_token"] = grant.RefreshToken
		} else {
			body["code"] = grant.Code
			body["redirect_uri"] = grant.RedirectURI
			if grant.CodeVerifier != "" {
				body["code_verifier"] = grant.CodeVerifier
			}
		}
		ans, status, h, err = u.postToken(ctx, body)
	}
	if err != nil {
		return tokenAnswer{}, err
	}
	if ans.failed(status) {
		return tokenAnswer{}, u.tokenError(op, status, h, ans)
	}
	return ans, nil
}

// Both issuers use the same expiry and identity rules. A provider failure is final.
func (u *Client) requestToken(ctx context.Context, grant Grant) (Token, error) {
	ans, err := u.issue(ctx, grant)
	if err != nil {
		return Token{}, err
	}
	tok := u.tokenFrom(ans, grant.RefreshToken)
	// A new binding needs an owner. A rotated pair has to survive a failed identity read.
	if err := u.identify(ctx, &tok); err != nil && grant.GrantType == wire.GrantAuthorizationCode {
		return Token{}, err
	}
	return tok, nil
}

// tokenFrom is the answer as a Token: expiries from now, a refresh expiry of 0 unknown (the zero time), and
// oldRefresh kept when the answer carries no refresh token.
func (u *Client) tokenFrom(a tokenAnswer, oldRefresh string) Token {
	now := u.now()
	tok := Token{
		AccessToken:  a.AccessToken,
		RefreshToken: a.RefreshToken,
		// An answer without expires_in expires at once: the next use refreshes rather than trusting a guess.
		ExpiresAt: now.Add(time.Duration(max(a.ExpiresIn, 0)) * time.Second),
		Scopes:    strings.Fields(a.Scope),
	}
	if tok.RefreshToken == "" {
		tok.RefreshToken = oldRefresh
	}
	if a.RefreshExpiresIn > 0 {
		tok.RefreshExpiresAt = now.Add(time.Duration(a.RefreshExpiresIn) * time.Second)
	}
	return tok
}

// postToken posts body to the token endpoint and reads the answer whatever its status. err is set only when there is
// no answer to read (the network, or a body that is not JSON), already an *Error.
func (u *Client) postToken(ctx context.Context, body map[string]string) (tokenAnswer, int, http.Header, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return tokenAnswer{}, 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.app.Open+tokenPath, bytes.NewReader(payload))
	if err != nil {
		return tokenAnswer{}, 0, nil, &Error{Kind: wire.ErrKindOther, Op: "token", Msg: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	var ans tokenAnswer
	status, h, err := u.do(req, "token", &ans)
	return ans, status, h, err
}

// do sends req and decodes its JSON answer into out, whatever the status. A transport failure, an answer that is not
// JSON with a 429 or 5xx status, or a context that ended are *Error of the matching kind.
func (u *Client) do(req *http.Request, op string, out any) (int, http.Header, error) {
	resp, err := u.http.Do(req)
	if err != nil {
		if ctxErr := req.Context().Err(); ctxErr != nil {
			return 0, nil, ctxErr
		}
		return 0, nil, &Error{Kind: wire.ErrKindTransient, Op: op, Msg: err.Error()}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, answerLimit))
	if err != nil {
		return resp.StatusCode, resp.Header, &Error{Kind: wire.ErrKindTransient, Op: op, Msg: err.Error()}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		e := u.statusError(op, resp.StatusCode, resp.Header, 0)
		e.Msg = fmt.Sprintf("HTTP %d: invalid JSON response", resp.StatusCode)
		return resp.StatusCode, resp.Header, e
	}
	return resp.StatusCode, resp.Header, nil
}

// tokenError is a failed token answer as an *Error.
func (u *Client) tokenError(op string, status int, h http.Header, a tokenAnswer) *Error {
	e := u.statusError(op, status, h, a.Code)
	if msg := oauthDiagnosticWithCode(a.Error, a.Code); msg != "" {
		e.Msg = msg
	}
	if e.Kind == wire.ErrKindRateLimited || e.Kind == wire.ErrKindTransient {
		return e
	}
	switch {
	case a.Error == "invalid_grant" || invalidGrantCodes[a.Code]:
		e.Kind = wire.ErrKindInvalidGrant
	case a.Error == "invalid_scope":
		e.Kind = wire.ErrKindScope
	case a.Code == 0 && a.Error == "" && a.AccessToken == "" && status/100 == 2:
		e.Msg = "no access token in the answer"
	}
	return e
}

// statusError classifies an answer by its status and the platform's code alone: a rate limit (with the wait it asked
// for), a server failure, or another failure the caller may narrow down.
func (u *Client) statusError(op string, status int, h http.Header, code int) *Error {
	e := &Error{Kind: wire.ErrKindOther, Op: op, Code: code, Msg: fmt.Sprintf("HTTP %d, code %d", status, code)}
	switch {
	case status == http.StatusTooManyRequests || code == codeRateLimited:
		e.Kind = wire.ErrKindRateLimited
		e.RetryAfter = retryAfter(h, u.now())
	case status >= 500:
		e.Kind = wire.ErrKindTransient
	}
	return e
}

const maxDurationSeconds = math.MaxInt64 / int64(time.Second)

// retryAfter is the wait a throttled answer asks for: the gateway's x-ogw-ratelimit-reset (seconds until its window
// resets) or a standard Retry-After (seconds or HTTP-date), whichever is longer; 0 when neither says.
func retryAfter(h http.Header, now time.Time) time.Duration {
	var after time.Duration
	for _, k := range []string{"Retry-After", "X-Ogw-Ratelimit-Reset"} {
		v := strings.TrimSpace(h.Get(k))
		if v == "" {
			continue
		}
		if d, ok := parseDeltaSeconds(v); ok {
			after = max(after, d)
			continue
		}
		if k == "Retry-After" {
			if t, err := http.ParseTime(v); err == nil && t.After(now) {
				after = max(after, t.Sub(now))
			}
		}
	}
	return after
}

func parseDeltaSeconds(v string) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	secs, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) && !strings.HasPrefix(v, "-") {
			return time.Duration(math.MaxInt64), true
		}
		return 0, false
	}
	if secs <= 0 {
		return 0, true
	}
	if secs >= maxDurationSeconds {
		return time.Duration(math.MaxInt64), true
	}
	return time.Duration(secs) * time.Second, true
}

// identify reads whose token tok is (user_info) into it. A transient failure or a rate limit is tried again after a
// short wait; a refused token returns wire.ErrKindAuth.
func (u *Client) identify(ctx context.Context, tok *Token) error {
	var last error
	for attempt := range userInfoAttempts {
		if attempt > 0 {
			wait := userInfoBackoff[min(attempt-1, len(userInfoBackoff)-1)]
			var le *Error
			if errors.As(last, &le) && le.RetryAfter > 0 {
				if le.RetryAfter > userInfoMostWait {
					return last
				}
				wait = max(wait, le.RetryAfter)
			}
			if err := sleepCtx(ctx, wait); err != nil {
				return err
			}
		}
		err := u.userInfo(ctx, tok)
		if err == nil {
			return nil
		}
		last = err
		var le *Error
		if !errors.As(err, &le) || (le.Kind != wire.ErrKindTransient && le.Kind != wire.ErrKindRateLimited) {
			return err
		}
	}
	return last
}

// userInfo is one read of GET /open-apis/authen/v1/user_info with tok's access token.
func (u *Client) userInfo(ctx context.Context, tok *Token) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.app.Open+userInfoPath, nil)
	if err != nil {
		return &Error{Kind: wire.ErrKindOther, Op: "user info", Msg: err.Error()}
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	var out struct {
		Code int `json:"code"`

		Data struct {
			OpenID    string `json:"open_id"`
			UnionID   string `json:"union_id"`
			TenantKey string `json:"tenant_key"`
			Name      string `json:"name"`
		} `json:"data"`
	}
	status, h, err := u.do(req, "user info", &out)
	if err != nil {
		return err
	}
	if status/100 != 2 || out.Code != 0 || out.Data.OpenID == "" {
		e := u.statusError("user info", status, h, out.Code)
		switch {
		case e.Kind != wire.ErrKindOther:
		case status == http.StatusUnauthorized || tokenRefusedCodes[out.Code]:
			e.Kind = wire.ErrKindAuth
		case status/100 == 2 && out.Code == 0:
			e.Msg = "no open id in the answer"
		}
		return e
	}
	tok.OpenID = wire.OpenID(out.Data.OpenID)
	tok.UnionID = wire.UnionID(out.Data.UnionID)
	tok.TenantKey = out.Data.TenantKey
	tok.Name = out.Data.Name
	return nil
}

// sleepCtx waits d or until ctx ends.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
