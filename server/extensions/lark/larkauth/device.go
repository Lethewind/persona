package larkauth

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/extensions/lark/larkauth/internal/wire"
)

// The device flow (RFC 8628) authorizes an app whose redirect URL could not be set (no application:application:patch):
// the owner opens a page, or scans its QR code, and confirms; the hub polls the token endpoint meanwhile. It needs no
// page to return to. The platform documents it only for its own CLI, so both the device endpoint (devicePath) and the
// grant on the token endpoint are unverified: any failure here sends the caller to its next fallback, the owner
// adding the redirect URL by hand.

const deviceGrant = "urn:ietf:params:oauth:grant-type:device_code"

// errDeviceNeedsSecret refuses the device flow of an app whose tokens an extension supplies:
// the flow authenticates with the app secret, which the hub does not have then. The caller's next fallback, adding
// the redirect URL by hand, still works.
var errDeviceNeedsSecret = &Error{Kind: wire.ErrKindOther, Op: "device",
	Msg: "device authorization needs the app secret; this app's tokens come from an extension"}

// DeviceBegin starts device authorization for the requested scopes.
func (u *Client) DeviceBegin(ctx context.Context, scopes []string) (DeviceChallenge, error) {
	if u.userToken != nil {
		return DeviceChallenge{}, errDeviceNeedsSecret
	}
	form := url.Values{"client_id": {string(u.app.AppID)}, "scope": {joinScopes(scopes)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.app.Accounts+devicePath, strings.NewReader(form.Encode()))
	if err != nil {
		return DeviceChallenge{}, &Error{Kind: wire.ErrKindOther, Op: "device", Msg: err.Error()}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(string(u.app.AppID), u.app.AppSecret)
	var out struct {
		DeviceCode              string `json:"device_code"`
		UserCode                string `json:"user_code"`
		VerificationURI         string `json:"verification_uri"`
		VerificationURIComplete string `json:"verification_uri_complete"`
		ExpiresIn               int    `json:"expires_in"`
		Interval                int    `json:"interval"`
		Code                    int    `json:"code"`
		Error                   string `json:"error"`
	}
	status, h, err := u.do(req, "device", &out)
	if err != nil {
		return DeviceChallenge{}, err
	}
	userCode := strings.TrimSpace(out.UserCode)
	page := verificationPage(out.VerificationURIComplete, out.VerificationURI, userCode)
	if status/100 != 2 || out.Code != 0 || out.Error != "" || strings.TrimSpace(out.DeviceCode) == "" || page == "" {
		e := u.statusError("device", status, h, out.Code)
		if msg := oauthDiagnosticWithCode(out.Error, out.Code); msg != "" {
			e.Msg = msg
		} else if status/100 == 2 && out.Code == 0 && out.Error == "" {
			e.Msg = "no device code or page in the answer"
		}
		if e.Kind == wire.ErrKindOther && out.Error == "invalid_scope" {
			e.Kind = wire.ErrKindScope
		}
		return DeviceChallenge{}, e
	}
	return DeviceChallenge{
		DeviceCode: strings.TrimSpace(out.DeviceCode),
		URL:        page,
		UserCode:   userCode,
		ExpiresIn:  out.ExpiresIn,
		Interval:   out.Interval,
	}, nil
}

func verificationPage(complete, base, userCode string) string {
	if p := strings.TrimSpace(complete); p != "" {
		if validHTTPURL(p) {
			return p
		}
		return ""
	}
	base = strings.TrimSpace(base)
	if base == "" || userCode == "" || !validHTTPURL(base) {
		return ""
	}
	parsed, err := url.Parse(base)
	if err != nil {
		return ""
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	q := parsed.Query()
	q.Set("user_code", userCode)
	parsed.RawQuery = q.Encode()
	return parsed.String()
}

func validHTTPURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return false
	}
	return strings.EqualFold(parsed.Scheme, "https") || strings.EqualFold(parsed.Scheme, "http")
}

// DevicePoll asks once whether the device authorization deviceCode was confirmed. Waiting, slowing down, a code that
// ran out and a refusal are statuses, not errors; err is only a call that got no answer or a token whose owner could
// not be read.
func (u *Client) DevicePoll(ctx context.Context, deviceCode string) (DevicePoll, error) {
	if u.userToken != nil {
		return DevicePoll{}, errDeviceNeedsSecret
	}
	ans, status, h, err := u.postToken(ctx, map[string]string{
		"grant_type":    deviceGrant,
		"device_code":   deviceCode,
		"client_id":     string(u.app.AppID),
		"client_secret": u.app.AppSecret,
	})
	if err != nil {
		return DevicePoll{}, err
	}
	switch ans.Error {
	case "authorization_pending":
		return DevicePoll{Status: wire.DevicePending}, nil
	case "slow_down":
		return DevicePoll{Status: wire.DeviceSlowDown}, nil
	case "expired_token":
		return DevicePoll{Status: wire.DeviceExpired}, nil
	case "access_denied":
		return DevicePoll{Status: wire.DeviceDenied}, nil
	}
	if ans.failed(status) {
		e := u.tokenError("device poll", status, h, ans)
		if e.Kind == wire.ErrKindRateLimited || e.Kind == wire.ErrKindTransient {
			return DevicePoll{}, e // asked again on the next poll
		}
		return DevicePoll{Status: wire.DeviceFailed, ErrorText: cmp.Or(e.Msg, string(e.Kind))}, nil
	}
	tok := u.tokenFrom(ans, "")
	if err := u.identify(ctx, &tok); err != nil {
		return DevicePoll{}, err
	}
	return DevicePoll{Status: wire.DeviceDone, Token: tok}, nil
}
