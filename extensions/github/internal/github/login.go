package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
)

// Signing in from the app with GitHub's device flow (docs/connectors.md「二 · 7」): the hub asks GitHub for a code
// with the GitHub CLI's OAuth App (ghCLIClientID), the user enters it at github.com/login/device, and the token GitHub
// then grants is kept sealed in the hub (connector.Secrets) and used before a computer's gh login. Nobody registers an
// OAuth App; GitHub's authorization page says "GitHub CLI".

// ghCLIClientID is the GitHub CLI's OAuth App: oauthClientID in cli/cli's internal/authflow/flow.go, which its source
// says is "safe to be embedded in version control". The device flow needs no client secret.
const ghCLIClientID = "178c6fc778ccc68e1d6a"

// deviceScopes are what the connector uses (source.go RequiredScopes): repo covers reading private repositories'
// PRs, issues, comments, checks and CI logs, searching code and issues, commenting and reviewing, and notifications.
const deviceScopes = "repo"

// deviceLogin is what is kept in the hub's secrets for GitHub. InboxMessages is
// used on hosts without a data directory and read during migration.
type deviceLogin struct {
	Token         string                        `json:"token,omitempty"`
	InboxMessages map[string]inboxMessageRecord `json:"inbox_messages,omitempty"`
}

// devicePending is a device code waiting for the user.
type devicePending struct {
	code, userCode, uri string
	interval            int
	expires             time.Time
}

// UseSecrets gives the connector the hub's store for its sign-in (the device flow's token).
func (c *Connector) UseSecrets(s connector.Secrets) {
	c.saving.Lock()
	defer c.saving.Unlock()
	c.mu.Lock()
	c.secrets = s
	c.dev, c.devLoaded = deviceLogin{}, false
	c.mu.Unlock()
	c.savedDev = nil
	c.cursors = messageCursorSnapshot{}
	c.inbox.mu.Lock()
	c.inbox.messages = nil
	c.inbox.mu.Unlock()
}

// deviceState is what the secrets keep, read once.
func (c *Connector) deviceState(ctx context.Context) deviceLogin {
	c.saving.Lock()
	defer c.saving.Unlock()
	return c.loadDevice(ctx)
}

func (c *Connector) loadDevice(ctx context.Context) deviceLogin {
	c.mu.Lock()
	s, loaded, d := c.secrets, c.devLoaded, c.dev
	c.mu.Unlock()
	if loaded || s == nil {
		return d
	}
	raw, err := s.Load(ctx)
	if err != nil {
		return d
	}
	if len(raw) != 0 {
		if err := json.Unmarshal(raw, &d); err != nil {
			return d
		}
	}
	c.savedDev = bytes.Clone(raw)
	c.mu.Lock()
	c.dev, c.devLoaded = d, true
	c.mu.Unlock()
	return d
}

// Serialize changes to the shared sealed record, without caching a write that the store rejected.
func (c *Connector) saveDevice(ctx context.Context, change func(*deviceLogin)) error {
	c.saving.Lock()
	defer c.saving.Unlock()
	d := c.loadDevice(ctx)
	d.InboxMessages = maps.Clone(d.InboxMessages)
	change(&d)
	return c.saveDeviceState(ctx, d)
}

// saveDeviceState runs under saving, with d prepared from the current state.
func (c *Connector) saveDeviceState(ctx context.Context, d deviceLogin) error {
	c.mu.Lock()
	s := c.secrets
	c.mu.Unlock()
	if s == nil {
		return errors.New("no secrets store")
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if bytes.Equal(raw, c.savedDev) {
		return nil
	}
	if err := s.Save(ctx, raw); err != nil {
		return err
	}
	c.savedDev = bytes.Clone(raw)
	c.mu.Lock()
	c.dev, c.devLoaded = d, true
	c.mu.Unlock()
	return nil
}

// viaDevice says whether the token in use is the device flow's.
func (c *Connector) viaDevice() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dev.Token != ""
}

func (p devicePending) prompt(err string) connector.Prompt {
	return connector.Prompt{Step: "device", Kind: connector.PromptDeviceCode, URL: p.uri, UserCode: p.userCode, Interval: p.interval, Error: err,
		Hint: "在 GitHub 的验证页输入这个验证码并授权（授权页上显示的是「GitHub CLI」）；授权后这里会自动继续。"}
}

// LoginStep signs in with the device flow: the code, then waiting for the user.
func (c *Connector) LoginStep(ctx context.Context, step string, _ map[string]string) (connector.Prompt, error) {
	switch step {
	case "":
		return c.startDevice(ctx)
	case "device":
		if c.Source() != SourceDevice {
			return connector.Prompt{Step: "device", Error: "先选「设备码登录」"}, nil
		}
		return c.pollDevice(ctx)
	}
	return connector.Prompt{}, fmt.Errorf("unknown step %q", step)
}

// startDevice asks GitHub for a code for the user to enter.
func (c *Connector) startDevice(ctx context.Context) (connector.Prompt, error) {
	var r struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
		Error           string `json:"error"`
	}
	if err := c.postForm(ctx, "/login/device/code", url.Values{"client_id": {ghCLIClientID}, "scope": {deviceScopes}}, &r); err != nil {
		return connector.Prompt{}, err
	}
	if r.DeviceCode == "" {
		why := r.Error
		if why == "" {
			why = "no device code"
		}
		return connector.Prompt{}, fmt.Errorf("GitHub 没给验证码（%s）", why)
	}
	p := devicePending{code: r.DeviceCode, userCode: r.UserCode, uri: r.VerificationURI, interval: max(r.Interval, 5),
		expires: time.Now().Add(time.Duration(r.ExpiresIn) * time.Second)}
	c.mu.Lock()
	c.pending = &p
	c.mu.Unlock()
	return p.prompt(""), nil
}

// pollDevice asks GitHub once whether the user has entered the code; the same step while not yet.
func (c *Connector) pollDevice(ctx context.Context) (connector.Prompt, error) {
	c.mu.Lock()
	p := c.pending
	gen := c.authGen
	var snap devicePending
	if p != nil {
		snap = *p
	}
	c.mu.Unlock()
	if p == nil {
		return c.startDevice(ctx)
	}
	if time.Now().After(snap.expires) {
		return c.restartDevice(ctx, "验证码过期了，换了一个新的")
	}
	var r struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Interval    int    `json:"interval"`
	}
	err := c.postForm(ctx, "/login/oauth/access_token", url.Values{"client_id": {ghCLIClientID}, "device_code": {snap.code},
		"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}}, &r)
	if err != nil {
		return connector.Prompt{}, err
	}
	switch {
	case r.AccessToken != "":
	case r.Error == "authorization_pending":
		return snap.prompt(""), nil
	case r.Error == "slow_down":
		c.mu.Lock()
		if c.pending == p && c.authGen == gen {
			p.interval = max(r.Interval, p.interval+5)
			snap = *p
		} else {
			snap.interval = max(r.Interval, snap.interval+5)
		}
		c.mu.Unlock()
		return snap.prompt(""), nil
	case r.Error == "expired_token":
		return c.restartDevice(ctx, "验证码过期了，换了一个新的")
	case r.Error == "access_denied":
		return c.restartDevice(ctx, "在 GitHub 上取消了授权")
	default:
		return c.restartDevice(ctx, "GitHub 没有授权（"+r.Error+"）")
	}
	c.mu.Lock()
	stillValid := c.pending == p && c.authGen == gen && c.source == SourceDevice
	c.mu.Unlock()
	if !stillValid {
		return connector.Prompt{Step: "device", Error: "登录已取消"}, nil
	}
	if err := c.saveDevice(ctx, func(d *deviceLogin) { d.Token = r.AccessToken }); err != nil {
		return connector.Prompt{}, err
	}
	c.mu.Lock()
	if c.pending != p || c.authGen != gen || c.source != SourceDevice {
		c.mu.Unlock()
		_ = c.saveDevice(ctx, func(d *deviceLogin) { d.Token = "" })
		return connector.Prompt{Step: "device", Error: "登录已取消"}, nil
	}
	c.token, c.pending = r.AccessToken, nil
	c.mu.Unlock()
	c.check(ctx)
	st := c.Status(ctx)
	if st.State != connector.StateOK {
		return connector.Prompt{Step: "device", Error: st.Error}, nil
	}
	return connector.Prompt{Done: true, Account: st.Account}, nil
}

func (c *Connector) restartDevice(ctx context.Context, why string) (connector.Prompt, error) {
	p, err := c.startDevice(ctx)
	if err == nil && p.Error == "" {
		p.Error = why
	}
	return p, err
}

// Logout forgets the device flow's token. A computer's gh login is not
// the hub's to end: choosing another source leaves it (source.go).
func (c *Connector) Logout(ctx context.Context) error {
	if err := c.forgetDevice(ctx, c.dataDir != ""); err != nil {
		return err
	}
	c.saving.Lock()
	c.resetAuthState()
	err := c.removeDataMessageCursors()
	c.saving.Unlock()
	c.check(ctx)
	return err
}

func (c *Connector) forgetDevice(ctx context.Context, forgetMessages bool) error {
	c.mu.Lock()
	if c.source == SourceDevice {
		c.token = ""
	}
	c.pending = nil
	c.mu.Unlock()
	d := c.deviceState(ctx)
	if d.Token == "" && (!forgetMessages || len(d.InboxMessages) == 0) {
		return nil
	}
	return c.saveDevice(ctx, func(d *deviceLogin) {
		d.Token = ""
		if forgetMessages {
			d.InboxMessages = nil
		}
	})
}

// postForm posts to GitHub's web host (the device flow is not the API's), answers as JSON.
func (c *Connector) postForm(ctx context.Context, path string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.web+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return errors.New(Scrub(err.Error()))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return errors.New(Scrub(err.Error()))
	}
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusUnauthorized {
		return fmt.Errorf("GitHub %s: %d", path, resp.StatusCode)
	}
	return json.Unmarshal(raw, out)
}
