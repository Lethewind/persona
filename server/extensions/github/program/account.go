package program

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	gh "github.com/nwverse/persona/server/extensions/github"
)

// The existing connector secret is also the checkpoint. Machine credentials
// never enter it. Keep the historical JSON readable in both directions.
type login struct {
	Token         string                      `json:"token,omitempty"`
	Host          string                      `json:"host,omitempty"`
	Account       *gh.AccountRecord           `json:"account,omitempty"`
	InboxMessages map[string]gh.MessageRecord `json:"inbox_messages,omitempty"`
}

type connector struct {
	hub            *ext.Hub
	api, web, host string
	client         *http.Client
	messages       map[string]string
	granted        bool
	filter         inboxFilter
	triageRules    string
	machineName    string
	life           context.Context
	once           sync.Once
	wake           chan struct{}

	// Serialize credential changes and checkpoint writes. GitHub requests
	// run outside this lock and are bound to the credential that started them.
	mu                                                sync.Mutex
	saved                                             login
	loaded                                            bool
	pending                                           *gh.DeviceCode
	acct                                              gh.Account
	status                                            wire.ConnectorStatus
	auth                                              wire.ConnectorAuth
	opts                                              options
	inbox                                             gh.Inbox
	etags                                             etagCache
	rateLow, searchLow                                bool
	rateReset, searchReset, pausedUntil, backoffUntil time.Time
	pauseStep                                         time.Duration
}

func (c *connector) initialize(ctx context.Context, in *ext.Init) error {
	var cfg struct {
		Host, Proxy string
		Inbox       inboxFilter
		TriageRules string `json:"triage_rules"`
	}
	if err := in.Config(&cfg); err != nil {
		return err
	}
	c.life, c.granted = ctx, in.Granted.GhLogin
	c.filter, c.triageRules = cfg.Inbox, cfg.TriageRules
	c.messages = translations[in.Hub.Locale]
	if c.messages == nil {
		c.messages = translations["zh-Hans"]
	}
	c.host = gh.Host(strings.TrimSpace(cfg.Host))
	address, err := url.Parse("https://" + c.host)
	if err != nil || address.Hostname() == "" || address.Host != c.host {
		return errors.New("invalid GitHub host")
	}
	c.api, c.web = gh.Endpoints(c.host, "")
	c.client = &http.Client{Timeout: 30 * time.Second, CheckRedirect: gh.CheckRedirect}
	if cfg.Proxy = strings.TrimSpace(cfg.Proxy); cfg.Proxy != "" {
		proxy, err := url.Parse(cfg.Proxy)
		if err != nil || proxy.Scheme != "http" || proxy.Hostname() == "" || proxy.Path != "" && proxy.Path != "/" || proxy.RawQuery != "" || proxy.Fragment != "" {
			return errors.New("invalid GitHub proxy")
		}
		transport := &http.Transport{}
		transport.Proxy = http.ProxyURL(proxy)
		c.client.Transport = transport
	}
	c.status.State = wire.ConnectorStateStarting
	c.wake = make(chan struct{}, 1)
	return nil
}

func (c *connector) loadLocked(ctx context.Context) error {
	if c.loaded {
		return nil
	}
	raw, err := c.hub.LoadSecret(ctx, id)
	if err != nil {
		return err
	}
	var d login
	if len(raw) > 0 {
		if err = json.Unmarshal(raw, &d); err != nil {
			return err
		}
	}
	c.saved, c.loaded = d, true
	if c.acct.Restore(d.Account) {
		c.inbox.Reset(c.acct.Epoch(), d.Account.Unsettled)
		c.etags.reset(c.acct.Epoch())
	}
	return nil
}

func (c *connector) saveLocked(ctx context.Context, next login) error {
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err = c.hub.SaveSecret(ctx, id, raw); err != nil {
		return err
	}
	c.saved = next
	return nil
}

func (c *connector) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *connector) setAuth(ctx context.Context, p wire.ConnectorAuthSource) (wire.ConnectorAuth, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p.Source != gh.SourceDevice && (p.Source != gh.SourceMachine || !c.granted || p.Machine == "") {
		return wire.ConnectorAuth{}, ext.Unsupported("unavailable GitHub sign-in source")
	}
	if err := c.loadLocked(ctx); err != nil {
		return wire.ConnectorAuth{}, err
	}
	started := c.auth.Source != ""
	c.acct.Choose(gh.AuthSource{Source: p.Source, Machine: p.Machine})
	c.clearRateStateLocked()
	c.auth = wire.ConnectorAuth{Source: p.Source, Machine: p.Machine}
	c.machineName = p.MachineName
	c.pending = nil
	c.status = wire.ConnectorStatus{State: wire.ConnectorStateStarting}
	if p.Source == gh.SourceMachine && c.saved.Token != "" {
		next := c.saved
		next.Token, next.Host = "", ""
		if err := c.saveLocked(ctx, next); err != nil {
			return wire.ConnectorAuth{}, err
		}
	}
	if started {
		c.signal()
	}
	return c.auth, nil
}

func (c *connector) tokenNow(ctx context.Context) (gh.Account, error) {
	c.mu.Lock()
	a := c.acct
	c.mu.Unlock()
	if a.Token() != "" {
		return a, nil
	}
	var tok string
	var err error
	if a.Source() == gh.SourceMachine {
		tok, err = c.hub.GhToken(ctx, wire.ConnectorGhTokenParams{Contribution: id, Machine: a.Machine(), Host: c.host})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if a.Generation() != c.acct.Generation() {
		return gh.Account{}, gh.ErrAccountChanged
	}
	if err != nil {
		return a, err
	}
	if a.Source() == gh.SourceDevice && gh.MatchesHost(c.saved.Host, c.host) {
		tok = c.saved.Token
		if tok != "" && c.saved.Host == "" {
			next := c.saved
			next.Host = c.host
			if err := c.saveLocked(ctx, next); err != nil {
				return a, err
			}
		}
	}
	if tok == "" {
		return a, gh.ErrUnauthorized
	}
	c.acct.Replace(tok)
	return c.acct, nil
}

func (c *connector) reject(ctx context.Context, a gh.Account) (gh.Account, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if a.Generation() != c.acct.Generation() {
		return gh.Account{}, gh.ErrAccountChanged
	}
	c.acct.Replace("")
	c.clearRateStateLocked()
	c.auth.Scopes, c.auth.ScopesKnown = nil, false
	c.status = wire.ConnectorStatus{State: wire.ConnectorStateNotSignedIn}
	if a.Source() == gh.SourceDevice {
		next := c.saved
		next.Token, next.Host = "", ""
		if err := c.saveLocked(ctx, next); err != nil {
			return c.acct, err
		}
	}
	return c.acct, gh.ErrUnauthorized
}

func (c *connector) identify(ctx context.Context, a gh.Account) (gh.Account, error) {
	var who struct{ Login string }
	_, h, err := c.roundTripFor(ctx, http.MethodGet, "/user", nil, nil, &who, a.Generation(), a.Token())
	if errors.Is(err, gh.ErrUnauthorized) {
		return c.reject(ctx, a)
	}
	if err != nil {
		return a, err
	}
	if who.Login == "" {
		return a, errors.New("GitHub returned no login")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !a.Adopt(c.acct.Generation(), who.Login, c.host) {
		return gh.Account{}, gh.ErrAccountChanged
	}
	switched := a.Epoch() != c.acct.Epoch()
	record := a.Record(switched || c.inbox.Unsettled())
	if c.saved.Account == nil || *c.saved.Account != record {
		next := c.saved
		next.Account = &record
		if err := c.saveLocked(ctx, next); err != nil {
			return a, err
		}
	}
	if switched {
		c.clearRateStateLocked()
		c.inbox.Reset(a.Epoch(), true)
		c.etags.reset(a.Epoch())
	}
	c.acct = a
	c.auth.Scopes, c.auth.ScopesKnown = gh.ScopesOf(h)
	c.status = wire.ConnectorStatus{State: wire.ConnectorStateOk, Account: who.Login, LastSync: time.Now().UTC()}
	return a, nil
}

func (c *connector) current() gh.Account {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.acct
}

func (c *connector) login(ctx context.Context, p wire.ConnectorLoginParams) (wire.ConnectorPrompt, error) {
	c.mu.Lock()
	code, gen, source := c.pending, c.acct.Generation(), c.acct.Source()
	c.mu.Unlock()
	if source != gh.SourceDevice {
		return wire.ConnectorPrompt{Error: c.messages["choose_device"]}, nil
	}
	flow := gh.DeviceFlow(c.postForm)
	var result gh.DeviceResult
	var err error
	if p.Step != "" && p.Step != "device" {
		return wire.ConnectorPrompt{}, ext.Unsupported("invalid sign-in step")
	}
	if p.Step == "device" && code != nil {
		result, err = flow.Poll(ctx, code)
		if err != nil {
			return c.loginError(err, "not_authorized")
		}
	}
	next := code
	if p.Step == "" || next == nil || result.Restart() != "" {
		next, err = flow.Start(ctx)
		if err != nil {
			return c.loginError(err, "no_device_code")
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.acct.Generation() != gen || c.pending != code {
		return wire.ConnectorPrompt{}, gh.ErrAccountChanged
	}
	if result.Token() != "" {
		saved := c.saved
		saved.Token, saved.Host = result.Token(), c.host
		if err := c.saveLocked(ctx, saved); err != nil {
			return wire.ConnectorPrompt{}, err
		}
		c.pending = nil
		c.acct.Replace(saved.Token)
		c.clearRateStateLocked()
		c.signal()
		return wire.ConnectorPrompt{Done: true}, nil
	}
	c.pending = next
	next.Wait(result)
	value, uri, interval := next.Prompt()
	return wire.ConnectorPrompt{Step: "device", Kind: "device_code", URL: uri, UserCode: value, Interval: interval, Hint: c.messages["device_hint"], Error: c.messages[result.Restart()]}, nil
}

func (c *connector) loginError(err error, key string) (wire.ConnectorPrompt, error) {
	var denied gh.CodeDenied
	if errors.As(err, &denied) {
		return wire.ConnectorPrompt{Error: strings.ReplaceAll(c.messages[key], "{reason}", denied.Error())}, nil
	}
	return wire.ConnectorPrompt{}, err
}

func (c *connector) logout(ctx context.Context, _ wire.ConnectorParams) (wire.Empty, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.acct.Source() == gh.SourceMachine {
		return wire.Empty{}, nil
	}
	// A sign-out while the connector is off starts a process for just this call.
	if err := c.loadLocked(ctx); err != nil {
		return wire.Empty{}, err
	}
	c.pending = nil
	c.acct.Replace("")
	c.clearRateStateLocked()
	c.status = wire.ConnectorStatus{State: wire.ConnectorStateNotSignedIn}
	c.auth.Scopes, c.auth.ScopesKnown = nil, false
	next := c.saved
	next.Token, next.Host = "", ""
	return wire.Empty{}, c.saveLocked(ctx, next)
}
