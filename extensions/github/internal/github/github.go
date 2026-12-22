// Package github is the GitHub connector: the user's PRs, issues, reviews and checks, read with the token of a
// machine's gh login (docs/plan-connectors.md「四、GitHub 连接器」).
//
// The token lives only in this process's memory: it is never stored, logged, returned to a client, put in an error
// or handed to the assistant.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/archive"
	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
)

// Config is the connector's configuration (the hub had it from hub.json's "github"; the extension makes it from its
// settings: Settings.Config).
type Config struct {
	Auth AuthConfig `json:"auth"`
	// Inbox: the defaults of what comes into the inbox until the user chooses in the app (rules.go).
	Inbox InboxOptions `json:"inbox,omitempty"`
	// Egress gives the proxy setting: an http:// proxy for everything sent to GitHub (the device flow on its web host,
	// the REST API, CI logs), for networks that cannot reach github.com directly; empty is direct.
	connector.Egress
}

// AuthConfig: whose gh login the hub reads, and for which host. Host is github.com when empty; a GitHub Enterprise
// host goes here and only here (not built yet: only github.com is tried).
type AuthConfig struct {
	FromMachine string `json:"from_machine,omitempty"`
	Host        string `json:"host,omitempty"`
}

// Configured says whether the hub should run the connector at all.
func (c *Config) Configured() bool { return c != nil && c.Auth.FromMachine != "" }

func (c *Config) host() string {
	if c.Auth.Host == "" {
		return "github.com"
	}
	return strings.ToLower(c.Auth.Host)
}

// Why a token could not be had (TokenSource's errors, errors.Is).
var (
	ErrNoMachine   = errors.New("the machine is not one of the hub's")
	ErrOffline     = errors.New("the machine is offline")
	ErrNodeTooOld  = errors.New("the machine's jarvisd is too old")
	ErrNoGh        = errors.New("gh is not installed")
	ErrNotSignedIn = errors.New("gh is not signed in")
	// ErrHubTooOld: the hub cannot hand an extension a computer's gh login (no connector.credentials.gh_token).
	ErrHubTooOld = errors.New("the hub cannot read a computer's gh login for an extension")
	// ErrNotGranted: the hub did not grant the extension gh_login (installed without it).
	ErrNotGranted = errors.New("the extension may not read a computer's gh login")
	// errBadProxy: the extension's proxy setting cannot be used; every request fails with it rather than going direct.
	errBadProxy = errors.New("扩展设置里的代理")
)

// refuse is the transport of a connector whose proxy is malformed.
type refuse struct{ err error }

func (r refuse) RoundTrip(*http.Request) (*http.Response, error) { return nil, r.err }

// httpClient is the connector's client: through the proxy setting when set, else as the environment says.
func httpClient(cfg Config) *http.Client {
	const timeout = 30 * time.Second
	cl, err := cfg.HTTPClient(timeout)
	if err != nil {
		return &http.Client{Timeout: timeout, Transport: refuse{fmt.Errorf("%w: %v", errBadProxy, err)}, CheckRedirect: checkGitHubRedirect}
	}
	cl.CheckRedirect = checkGitHubRedirect
	return cl
}

// TokenSource asks the machine for its gh login's token for host.
type TokenSource func(ctx context.Context, host string) (string, error)

// Connector is GitHub. Run keeps its status (and token) fresh.
type Connector struct {
	cfg     Config
	machine string // the machine's name, for messages
	fetch   TokenSource
	api     string
	client  *http.Client
	dataDir string

	mu        sync.Mutex
	token     string
	status    connector.Status
	accountID int64
	poke      chan struct{}
	// authGen increments when the sign-in changes so in-flight polls/fetches from a previous account
	// cannot resurrect tokens or repopulate caches.
	authGen uint64
	// rateLow: under a tenth of the hour's requests are left (X-RateLimit-Remaining); only notifications are polled
	// until rateReset. searchLow is the separate Search API quota. pausedUntil is a named secondary/core-limit pause
	// that stops requests altogether; all of it is fenced by authGen and cleared on an account switch.
	rateLow      bool
	rateReset    time.Time
	searchLow    bool
	searchReset  time.Time
	pausedUntil  time.Time
	backoffUntil time.Time
	pauseStep    time.Duration

	inbox inboxState // inbox.go
	now   func() time.Time
	opts  InboxOptions // rules.go
	etags etagCache    // thread.go: answers kept for If-None-Match, failed checks' logs, avatars

	// Where the token comes from (source.go): a computer's gh login (machineID, through fetch) or the device flow.
	source    string
	machineID string
	// scopes: what the token in use may do (X-OAuth-Scopes), known once GitHub answered with them.
	scopes      []string
	scopesKnown bool

	// The device flow's sign-in (login.go): GitHub's web host, the hub's store, what it keeps, a code waiting.
	web       string
	secrets   connector.Secrets
	dev       deviceLogin
	devLoaded bool
	pending   *devicePending
	saving    sync.Mutex
	savedDev  []byte                // bytes last loaded or successfully saved, guarded by saving
	cursors   messageCursorSnapshot // data-directory cursors, guarded by saving

	lists listCache // pagedata.go: the page's lists

	// Running as an extension (extension.go): the user's triage rules, and how a computer's gh login is asked for.
	rules    string
	filter   InboxFilter // filter.go: the repositories and kinds the inbox takes
	hubFetch func(ctx context.Context, machine, host string) (string, error)
}

// noteRate records how many requests GitHub still allows this hour, keeping the core and search quotas apart.
func (c *Connector) noteRate(h http.Header) {
	c.mu.Lock()
	gen := c.authGen
	c.mu.Unlock()
	c.noteRateFor(gen, h)
}

func (c *Connector) noteRateFor(gen uint64, h http.Header) {
	left, err1 := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	limit, err2 := strconv.Atoi(h.Get("X-RateLimit-Limit"))
	if err1 != nil || err2 != nil || limit <= 0 {
		return
	}
	reset, _ := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
	low, until := left*10 < limit, time.Unix(reset, 0)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.authGen != gen {
		return // an answer from the previous account cannot set the new account's rate state
	}
	switch h.Get("X-RateLimit-Resource") {
	case "", "core":
		c.rateLow, c.rateReset = low, until
	case "search":
		c.searchLow, c.searchReset = low, until
	}
}

// ratesLow says whether to save core requests (only notifications are polled).
func (c *Connector) ratesLow() bool {
	return !c.limitedUntil(time.Now()).IsZero()
}

// searchQuotaLow says whether the separate Search API quota is nearly gone.
func (c *Connector) searchQuotaLow() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.searchLow && time.Now().Before(c.searchReset)
}

var (
	pauseFirst   = time.Minute
	pauseLongest = time.Hour
)

// notePause records the pause GitHub asks for with a 429 or a rate-limit 403. A credential generation change fences
// the update: the old account's limit must not pause the newly selected account.
func (c *Connector) notePause(h http.Header, err error) {
	c.mu.Lock()
	gen := c.authGen
	c.mu.Unlock()
	c.notePauseFor(gen, h, err)
}

func (c *Connector) notePauseFor(gen uint64, h http.Header, err error) {
	if !archive.RateLimited(h, err) {
		return
	}
	usedUp := h.Get("X-RateLimit-Remaining") == "0"
	if resource := h.Get("X-RateLimit-Resource"); usedUp && resource != "" && resource != "core" && h.Get("Retry-After") == "" {
		return // another quota (search) is not a connector-wide pause
	}
	now := time.Now()
	var until time.Time
	if seconds, parseErr := strconv.Atoi(h.Get("Retry-After")); parseErr == nil && seconds > 0 {
		until = now.Add(time.Duration(seconds) * time.Second)
	} else if date, parseErr := http.ParseTime(h.Get("Retry-After")); parseErr == nil && date.After(now) {
		until = date
	} else if epoch, parseErr := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); parseErr == nil && usedUp && time.Unix(epoch, 0).After(now) {
		until = time.Unix(epoch, 0)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.authGen != gen {
		return
	}
	if until.IsZero() {
		if now.Before(c.pausedUntil) {
			return
		}
		step := pauseFirst
		if c.pauseStep > 0 && now.Before(c.backoffUntil.Add(c.pauseStep)) {
			step = min(2*c.pauseStep, pauseLongest)
		}
		c.pauseStep, c.backoffUntil, until = step, now.Add(step), now.Add(step)
	}
	if until.After(c.pausedUntil) {
		c.pausedUntil = until
	}
}

// limitedUntil is when the core quota's low state or the connector-wide pause stops holding requests back, zero
// when neither is active.
func (c *Connector) limitedUntil(now time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	var until time.Time
	if c.rateLow && now.Before(c.rateReset) {
		until = c.rateReset
	}
	if c.pausedUntil.After(now) && c.pausedUntil.After(until) {
		until = c.pausedUntil
	}
	return until
}

// pauseLeft is how long the explicit GitHub-requested pause still holds, independent of the core quota's low state.
func (c *Connector) pauseLeft() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return max(time.Until(c.pausedUntil), 0)
}

func (c *Connector) clearRateStateLocked() {
	c.rateLow, c.searchLow = false, false
	c.rateReset, c.searchReset = time.Time{}, time.Time{}
	c.pausedUntil, c.backoffUntil = time.Time{}, time.Time{}
	c.pauseStep = 0
}

// New is the connector for cfg, reading the token of machine (its display name) through fetch.
func New(cfg Config, machine string, fetch TokenSource) *Connector {
	api := "https://api.github.com"
	if h := cfg.host(); h != "github.com" {
		api = "https://" + h + "/api/v3"
	}
	waiting, source := "正在读取 "+machine+" 上的 gh 登录…", SourceMachine
	if fetch == nil {
		waiting, source = notSignedIn, SourceDevice
	}
	return &Connector{cfg: cfg, machine: machine, machineID: cfg.Auth.FromMachine, fetch: fetch, source: source, api: api,
		authGen: 1, web: "https://" + cfg.host(), client: httpClient(cfg), opts: cfg.Inbox, now: time.Now,
		status: connector.Status{State: connector.StateNotSignedIn, Error: waiting}, poke: make(chan struct{}, 1)}
}

func (c *Connector) ID() string   { return "github" }
func (c *Connector) Name() string { return "GitHub" }

// Manifest: everything; a PR's or issue's thread opens as GitHub's own page (threads).
func (c *Connector) Manifest() connector.Manifest {
	return connector.Manifest{
		Capabilities: []connector.Capability{connector.CapStatus, connector.CapTools, connector.CapActions, connector.CapEvents,
			connector.CapInbox, connector.CapSettle, connector.CapArchive, connector.CapLogin, connector.CapOptions, connector.CapThreads,
			connector.CapMachines, connector.CapCatalog, connector.CapRecall, connector.CapFallback},
		Hosts:            []string{c.cfg.host()},
		Kinds:            []string{"review_requested", "mention", "team_mention", "assign", "author", "ci_failed"},
		KindDescriptions: KindDescriptions,
		Unlisted:         []string{SnapshotTool},
		Autolinks:        []string{"#"},
		VisibleWrites: []connector.VisibleWrite{
			{Action: "github_comment", Audience: "human_external", Format: "markdown", VisibleTextFields: []string{"body"}},
			{Action: "github_review", Audience: "human_external", Format: "markdown", VisibleTextFields: []string{"body"}},
		},
	}
}

func (c *Connector) Status(context.Context) connector.Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.status
	switch {
	case c.source == SourceDevice && c.dev.Token != "":
		st.Via = "设备码登录"
	case c.source == SourceMachine && c.fetch != nil:
		st.Via = "来自 " + c.machine + " 的 gh 登录"
	}
	if st.State == connector.StateOK && c.pausedUntil.After(time.Now()) {
		st.State = connector.StateRateLimited
		st.Error = fmt.Sprintf("GitHub 请求暂时受限，约 %d 分钟后自动重试", int(time.Until(c.pausedUntil).Minutes())+1)
	} else if st.State == connector.StateOK && c.rateLow && time.Now().Before(c.rateReset) {
		st.State = connector.StateRateLimited
		// minutes, not a clock time: the hub's clock is not in the user's time zone
		st.Error = fmt.Sprintf("这个小时的 GitHub 请求额度快用完了，约 %d 分钟内只看通知", int(time.Until(c.rateReset).Minutes())+1)
	}
	return st
}

// signedIn: the last check found the token good (rate limits aside).
func (c *Connector) signedIn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status.State == connector.StateOK
}

// MachineOnline: the selected computer just connected. Its gh login may have changed while it was offline, so drop
// the cached token and account-scoped state before asking again; another machine does not poke this connector.
func (c *Connector) MachineOnline(id string) {
	c.mu.Lock()
	mine := c.source == SourceMachine && id == c.machineID
	if mine {
		c.token = ""
		c.scopes, c.scopesKnown = nil, false
		c.status = statusWaiting("正在读取 " + c.machine + " 上的 gh 登录…")
		c.invalidateAccountLocked()
	}
	c.mu.Unlock()
	if !mine {
		return
	}
	c.clearAccountCaches()
	select {
	case c.poke <- struct{}{}:
	default:
	}
}

// How often Run checks again: when all is well, and when it is not.
var (
	checkOK    = 30 * time.Minute
	checkRetry = time.Minute
)

// AuthEpoch identifies the credential/account generation. A page preview is bound to it so switching accounts
// cannot send words confirmed against one account through another.
func (c *Connector) AuthEpoch() uint64 { return c.authGeneration() }

type authEpochContextKey struct{}

// WithAuthEpoch binds one external write to the generation its preview was made under.
func WithAuthEpoch(ctx context.Context, epoch uint64) context.Context {
	return context.WithValue(ctx, authEpochContextKey{}, epoch)
}

func (c *Connector) authGeneration() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.authGen
}

// resetAuthState bumps authGen and clears account-scoped caches (lists, etags/logs/avatars, inbox) and rate state
// so logging out or switching auth sources cannot leak a previous account's private data.
func (c *Connector) resetAuthState() {
	c.mu.Lock()
	c.invalidateAccountLocked()
	c.mu.Unlock()
	c.clearAccountCaches()
}

func (c *Connector) invalidateAccountLocked() {
	c.authGen++
	c.clearRateStateLocked()
	c.status.Account = ""
	c.accountID = 0
}

func (c *Connector) clearAccountCaches() {
	c.etags.mu.Lock()
	c.etags.m = nil
	c.etags.logs = nil
	c.etags.avatars = nil
	c.etags.mu.Unlock()

	c.lists.mu.Lock()
	c.lists.tabs = nil
	c.lists.mu.Unlock()

	c.inbox.mu.Lock()
	c.inbox.clear()
	c.inbox.mu.Unlock()
}

// Run checks the sign-in now and then until ctx ends: again soon while it fails, and when the machine connects.
func (c *Connector) Run(ctx context.Context) {
	for {
		c.check(ctx)
		wait := checkOK
		if !c.signedIn() {
			wait = checkRetry
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-c.poke:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// check asks GitHub who the token is (fetching one first if there is none) and records the answer.
func (c *Connector) check(ctx context.Context) {
	gen := c.authGeneration()
	var user struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	}
	h, err := c.Get(ctx, "/user", &user)
	if err == nil && c.dataDir != "" {
		c.saving.Lock()
		defer c.saving.Unlock()
		c.migrateMessageCursors(ctx, user.Login, user.ID, gen)
	}
	c.mu.Lock()
	if c.authGen != gen {
		c.mu.Unlock()
		return
	}
	accountChanged := false
	if err == nil {
		if c.dataDir != "" && c.status.Account != "" &&
			(!strings.EqualFold(c.status.Account, user.Login) ||
				c.accountScope(c.status.Account, c.accountID) != c.accountScope(user.Login, user.ID)) {
			c.authGen++
			accountChanged = true
		}
		c.scopes, c.scopesKnown = scopesOf(h)
		c.status = connector.Status{State: connector.StateOK, Account: user.Login, LastSync: time.Now().UTC(), LastEvent: c.status.LastEvent}
		c.accountID = user.ID
		c.mu.Unlock()
		if accountChanged {
			c.clearAccountCaches()
		}
		return
	}
	if errors.Is(err, errNoDeviceLogin) || errors.Is(err, errUnauthorized) || errors.Is(err, ErrNotSignedIn) || errors.Is(err, ErrNoMachine) {
		c.status.Account = ""
		c.accountID = 0
	}
	c.status.State, c.status.Error = c.explain(err)
	c.mu.Unlock()
}

// notSignedIn is the status of a GitHub with neither a device sign-in nor a computer's gh login.
const notSignedIn = "还没登录 GitHub：在下面选一台电脑上的 gh 登录，或者用设备码登录"

// explain turns an error into a state and one sentence for people.
func (c *Connector) explain(err error) (string, string) {
	m := c.machine
	switch {
	case errors.Is(err, errBadProxy):
		return connector.StateNotConfigured, "扩展设置里的「代理」不对（要 http://[用户名:密码@]主机:端口）"
	case errors.Is(err, errUnauthorized) && c.source == SourceDevice:
		return connector.StateNotSignedIn, "设备码登录失效了（在 GitHub 上撤销了授权？）：重新登录"
	case errors.Is(err, errNoDeviceLogin):
		return connector.StateNotSignedIn, notSignedIn
	case errors.Is(err, ErrNoMachine):
		return connector.StateNotConfigured, "选的电脑不在这台 hub 上了：在 设置 › 连接器 › GitHub 重新选一台，或者用设备码登录"
	case errors.Is(err, ErrNotGranted):
		return connector.StateNotSignedIn, "扩展没有获准读电脑上的 gh 登录：在 设置 › 扩展 › GitHub 重新同意它的权限，或者改用设备码登录"
	case errors.Is(err, ErrHubTooOld):
		return connector.StateNotSignedIn, "这台 hub 太旧，扩展读不了电脑上的 gh 登录：更新 hub，或者改用设备码登录"
	case errors.Is(err, ErrOffline):
		return connector.StateNotSignedIn, "GitHub 未授权（" + m + " 离线）：它连上后会自动再读"
	case errors.Is(err, ErrNodeTooOld):
		return connector.StateError, m + " 上的 personad 太旧，读不了 gh 登录：更新它"
	case errors.Is(err, ErrNoGh):
		return connector.StateNotSignedIn, m + " 上没有 gh：在那台机器上装好 gh 并运行 gh auth login"
	case errors.Is(err, ErrNotSignedIn):
		return connector.StateNotSignedIn, m + " 上的 gh 没有登录 " + c.cfg.host() + "，或者登录存在钥匙串里、经 ssh 读不到：" +
			"在那台机器上运行 gh auth login --insecure-storage"
	case errors.Is(err, errUnauthorized):
		return connector.StateNotSignedIn, m + " 上的 gh 登录失效了：在那台机器上运行 gh auth login"
	}
	return connector.StateError, "连不上 GitHub：" + Scrub(err.Error())
}

var errUnauthorized = errors.New("GitHub says the token is not valid (401)")
var ErrAccountChanged = errors.New("the GitHub account changed while the request was in flight")
var errWritePermission = errors.New("the GitHub token's known scopes do not allow writes")

// currentToken is the token in memory, fetching one only when there is none or (refresh) GitHub refused it: a machine
// that went offline leaves the one in memory in use.
func (c *Connector) currentToken(ctx context.Context, refresh bool) (string, error) {
	c.mu.Lock()
	tok := c.token
	c.mu.Unlock()
	if tok != "" && !refresh {
		return tok, nil
	}
	c.mu.Lock()
	source, fetch, gen := c.source, c.fetch, c.authGen
	c.mu.Unlock()
	if source == SourceDevice {
		d := c.deviceState(ctx)
		if d.Token == "" {
			return "", errNoDeviceLogin
		}
		c.mu.Lock()
		c.token = d.Token
		c.mu.Unlock()
		return d.Token, nil
	}
	if fetch == nil {
		return "", ErrNoMachine
	}
	fresh, err := fetch(ctx, c.cfg.host())
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	if c.authGen != gen {
		c.mu.Unlock()
		return "", ErrNotSignedIn
	}
	changed := refresh && c.token != fresh && c.status.Account != ""
	c.token = fresh
	if changed {
		c.invalidateAccountLocked()
		c.status = statusWaiting("Rechecking GitHub sign-in.")
	}
	c.mu.Unlock()
	if changed {
		c.clearAccountCaches()
		c.kickCheck()
	}
	return fresh, nil
}

// Get reads path of the REST API into out (JSON; a *[]byte takes the body as it is; nil drops it), refetching the
// token once if GitHub refuses it.
func (c *Connector) Get(ctx context.Context, path string, out any) (http.Header, error) {
	_, h, err := c.request(ctx, http.MethodGet, path, nil, nil, out)
	return h, err
}

// raw reads path as text (a job's log).
func (c *Connector) raw(ctx context.Context, path string) (string, error) {
	var b []byte
	_, _, err := c.request(ctx, http.MethodGet, path, nil, nil, &b)
	return string(b), err
}

// request sends one API request with the extra headers hdr and body (JSON), decoding the answer into out (as Get);
// it returns the status (304 is not an error: out is left as it is).
func (c *Connector) request(ctx context.Context, method, path string, hdr http.Header, body []byte, out any) (int, http.Header, error) {
	tok, err := c.currentToken(ctx, false)
	if err != nil {
		return 0, nil, err
	}
	gen := c.authGeneration()
	read := method == http.MethodGet || method == http.MethodHead ||
		(method == http.MethodPost && path == "/graphql" && readOnlyGraphQL(body))
	if expected, ok := ctx.Value(authEpochContextKey{}).(uint64); ok && expected != gen {
		return 0, nil, ErrAccountChanged
	}
	for attempt := 0; ; attempt++ {
		if !read {
			c.mu.Lock()
			allowed := CanWrite(c.scopes, c.scopesKnown)
			c.mu.Unlock()
			if !allowed {
				return 0, nil, errWritePermission
			}
		}
		resp, err := c.send(ctx, method, path, hdr, body, tok)
		if err != nil && c.authGeneration() != gen {
			return 0, nil, ErrAccountChanged
		}
		if errors.Is(err, errBadProxy) {
			return 0, nil, err // names the setting, not the token: nothing to scrub, and explain must see it
		}
		if err != nil {
			return 0, nil, errors.New(Scrub(err.Error()))
		}
		if c.authGeneration() != gen {
			resp.Body.Close()
			return resp.StatusCode, resp.Header, ErrAccountChanged
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 && read {
			resp.Body.Close()
			// The machine may have signed in again since: ask it once more.
			if tok, err = c.currentToken(ctx, true); err != nil {
				return 0, nil, err
			}
			gen = c.authGeneration()
			continue
		}
		defer resp.Body.Close()
		c.noteRateFor(gen, resp.Header)
		limit := int64(8 << 20)
		if _, text := out.(*[]byte); text {
			limit = 32 << 20 // a job's log, of which the end is kept
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, limit))
		if err != nil {
			return 0, resp.Header, errors.New(Scrub(err.Error()))
		}
		code := resp.StatusCode
		switch {
		case code == http.StatusUnauthorized:
			return code, resp.Header, errUnauthorized
		case code == http.StatusNotModified:
			return code, resp.Header, nil
		case code >= 300:
			var e struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal(raw, &e)
			reqErr := fmt.Errorf("GitHub %s %s: %d %s", method, path, code, Scrub(e.Message))
			if code == http.StatusTooManyRequests || code == http.StatusForbidden {
				c.notePauseFor(gen, resp.Header, reqErr)
			}
			return code, resp.Header, reqErr
		}
		if text, ok := out.(*[]byte); ok {
			*text = raw
		} else if out != nil {
			if err := json.Unmarshal(raw, out); err != nil {
				return code, resp.Header, fmt.Errorf("GitHub %s %s: %v", method, path, err)
			}
		}
		return code, resp.Header, nil
	}
}

func (c *Connector) send(ctx context.Context, method, path string, hdr http.Header, body []byte, tok string) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.api+path, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	return c.client.Do(req)
}

var tokenLike = regexp.MustCompile(`\b(gh[opsur]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,}|[0-9a-f]{40})\b`)

// Scrub blanks anything that looks like a GitHub token in s (an error, a message): tokens never leave the hub.
func Scrub(s string) string { return tokenLike.ReplaceAllString(s, "[token]") }
