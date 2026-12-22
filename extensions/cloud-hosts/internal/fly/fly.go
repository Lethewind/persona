// Package fly is the cloud-hosts adapter for Fly.io Machines (https://api.machines.dev/v1):
// it lists machines across configured apps or organizations, reports region, image, spec and
// private/public addresses, and supports start, stop, restart (reboot) and suspend.
//
// An account is one API token ("default" or "name=token" lines); an instance id is "<app>/<machine_id>".
package fly

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/cloud-hosts/internal/core"
	"github.com/nwverse/persona/sdk/go/wire"
)

// DefaultBaseURL is the Fly.io Machines REST API.
const DefaultBaseURL = "https://api.machines.dev/v1"

const (
	vendor      = "Fly.io"
	parallel    = 8
	listBudget  = 18 * time.Second
	readBudget  = 14 * time.Second
	writeBudget = 28 * time.Second
)

// Config is the Fly.io Machines adapter's setup.
type Config struct {
	// Tokens is the secret: one API token, or "name=token" lines for several accounts.
	Tokens string
	// Apps is an optional list of Fly app names to read directly.
	Apps []string
	// Orgs is an optional list of organization slugs to discover apps in (defaults to ["personal"] when both Apps and
	// Orgs are empty).
	Orgs []string
	// BaseURL overrides DefaultBaseURL for tests only.
	BaseURL string
	// HTTP is the client (core.NewHTTPClient when nil).
	HTTP *http.Client
	// Now is the clock (time.Now when nil).
	Now func() time.Time
}

type adapter struct {
	base     string
	client   *http.Client
	now      func() time.Time
	accounts []core.NamedToken
	byName   map[string]string
	apps     []string
	orgs     []string
}

var (
	appNameRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	orgSlugRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	machineIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	bearerRe    = regexp.MustCompile(`(?i:bearer|flyv1)\s+\S+`)
)

// New is the Fly.io Machines adapter for cfg.
func New(cfg Config) (core.Adapter, error) {
	base := strings.TrimSpace(cfg.BaseURL)
	if base == "" {
		base = DefaultBaseURL
	}
	if _, err := core.JoinURL(base, "/apps", nil); err != nil {
		return nil, err
	}
	accounts := core.ParseNamedTokens(cfg.Tokens)
	if len(accounts) == 0 {
		return nil, core.NotSignedIn("No Fly.io API token is set up.")
	}
	apps := core.CleanList(cfg.Apps)
	for _, app := range apps {
		if !appNameRe.MatchString(app) {
			return nil, core.Failed("%q is not a valid Fly.io app name", core.OneLine(app, 0))
		}
	}
	orgs := core.CleanList(cfg.Orgs)
	for _, org := range orgs {
		if !orgSlugRe.MatchString(org) {
			return nil, core.Failed("%q is not a valid Fly.io organization slug", core.OneLine(org, 0))
		}
	}
	if len(apps) == 0 && len(orgs) == 0 {
		orgs = []string{"personal"}
	}
	a := &adapter{
		base:     base,
		client:   cfg.HTTP,
		now:      cfg.Now,
		accounts: accounts,
		byName:   map[string]string{},
		apps:     apps,
		orgs:     orgs,
	}
	for _, t := range accounts {
		if !validToken(t.Token) {
			return nil, core.NotSignedIn("The Fly.io API token of account %s is not usable.", t.Account)
		}
		a.byName[t.Account] = t.Token
	}
	if a.client == nil {
		a.client = core.NewHTTPClient(core.HTTPOptions{})
	}
	if a.now == nil {
		a.now = time.Now
	}
	return a, nil
}

func validToken(tok string) bool {
	if tok == "" {
		return false
	}
	if strings.ContainsFunc(tok, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return false
	}
	if strings.HasPrefix(tok, "FlyV1 ") {
		return strings.TrimSpace(strings.TrimPrefix(tok, "FlyV1 ")) != ""
	}
	return !strings.ContainsAny(tok, " \t")
}

// SecretValues returns every token (and any FlyV1 inner token) so core.Redactor strips them everywhere.
func (a *adapter) SecretValues() []string {
	out := make([]string, 0, len(a.accounts)*2)
	for _, t := range a.accounts {
		out = append(out, t.Token)
		if rest, ok := strings.CutPrefix(t.Token, "FlyV1 "); ok {
			if rest = strings.TrimSpace(rest); rest != "" {
				out = append(out, rest)
			}
		}
	}
	return out
}

type flyAppList struct {
	Apps []struct {
		Name string `json:"name"`
	} `json:"apps"`
}

type flyMachine struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	State      string `json:"state"`
	Region     string `json:"region"`
	InstanceID string `json:"instance_id"`
	PrivateIP  string `json:"private_ip"`
	Config     *struct {
		Image string `json:"image"`
		Guest *struct {
			CPUKind  string  `json:"cpu_kind"`
			CPUs     float64 `json:"cpus"`
			MemoryMB int64   `json:"memory_mb"`
		} `json:"guest"`
	} `json:"config"`
}

func authHeader(token string) string {
	if strings.HasPrefix(token, "FlyV1 ") {
		return token
	}
	return "Bearer " + token
}

func (a *adapter) call(ctx context.Context, token, method, path string, q url.Values, body any, out any) error {
	u, err := core.JoinURL(a.base, path, q)
	if err != nil {
		return err
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return core.Failed("the request to %s could not be made", vendor)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return core.Failed("the request to %s could not be made", vendor)
	}
	req.Header.Set("Authorization", authHeader(token))
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := core.Do(ctx, a.client, req)
	if err != nil {
		return err
	}
	if !resp.OK() {
		return a.vendorError(resp, token)
	}
	if out != nil {
		return resp.JSON(out)
	}
	return nil
}

func scrub(s, token string) string {
	if token != "" {
		s = strings.ReplaceAll(s, token, "[redacted]")
		if rest, ok := strings.CutPrefix(token, "FlyV1 "); ok {
			if rest = strings.TrimSpace(rest); len(rest) >= 6 {
				s = strings.ReplaceAll(s, rest, "[redacted]")
			}
		}
	}
	s = bearerRe.ReplaceAllString(s, "[redacted]")
	return core.OneLine(s, 0)
}

func (a *adapter) vendorError(resp *core.Response, token string) *core.Error {
	var body struct {
		Error   string `json:"error"`
		Message string `json:"message"`
		Status  string `json:"status"`
	}
	_ = json.Unmarshal(resp.Body, &body)
	detail := body.Error
	if detail == "" {
		detail = body.Message
	}
	detail = scrub(detail, token)
	lower := strings.ToLower(detail)
	switch {
	case resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden:
		return core.StatusError(vendor, resp.Status, detail)
	case resp.Status == http.StatusNotFound:
		return core.StatusError(vendor, resp.Status, detail)
	case resp.Status == http.StatusTooManyRequests:
		return core.StatusError(vendor, resp.Status, detail)
	case resp.Status == http.StatusConflict || resp.Status == http.StatusPreconditionFailed ||
		(resp.Status == http.StatusUnprocessableEntity && (strings.Contains(lower, "state") ||
			strings.Contains(lower, "started") || strings.Contains(lower, "stopped") ||
			strings.Contains(lower, "suspended") || strings.Contains(lower, "lease"))):
		msg := vendor + ": " + detail
		if detail == "" {
			msg = vendor + " answered " + http.StatusText(resp.Status)
		}
		return core.InvalidState("%s", msg)
	case strings.Contains(lower, "capacity") || strings.Contains(lower, "quota") || strings.Contains(lower, "insufficient"):
		msg := vendor + ": " + detail
		return core.Capacity("%s", msg)
	}
	return core.StatusError(vendor, resp.Status, detail)
}

func (a *adapter) resolve(loc string, ref wire.CloudInstanceRef) (token, app, id string, err error) {
	token, ok := a.byName[string(ref.Account)]
	if !ok {
		return "", "", "", core.NotFound("%s", core.T(loc, "Fly.io: no such account.", "Fly.io：没有这个账户。"))
	}
	app, id, sep := strings.Cut(string(ref.ID), "/")
	if !sep || !appNameRe.MatchString(app) || !machineIDRe.MatchString(id) {
		return "", "", "", core.NotFound("%s", core.T(loc, "Fly.io: no such machine.", "Fly.io：没有这台机器。"))
	}
	return token, app, id, nil
}

// Instances lists machines across every account's configured apps and discovered org apps.
func (a *adapter) Instances(ctx context.Context) ([]wire.CloudInstance, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, listBudget)
	defer cancel()
	loc := core.Locale(ctx)

	type result struct {
		list    []wire.CloudInstance
		partial bool
		err     error
	}
	results := make([]result, len(a.accounts))
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i, acct := range a.accounts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				results[i].err = core.AsError(ctx.Err())
				return
			}
			defer func() { <-sem }()
			results[i].list, results[i].partial, results[i].err = a.listAccount(ctx, acct, loc)
		}()
	}
	wg.Wait()

	var out []wire.CloudInstance
	var problems []string
	var firstErr error
	failed := 0
	for i, acct := range a.accounts {
		if results[i].err != nil {
			failed++
			if firstErr == nil {
				firstErr = results[i].err
			}
			problems = append(problems, acct.Account)
			continue
		}
		if results[i].partial {
			problems = append(problems, acct.Account)
		}
		out = append(out, results[i].list...)
	}
	if failed == len(a.accounts) && firstErr != nil {
		return nil, nil, firstErr
	}
	if len(out) > core.MaxInstances {
		out = out[:core.MaxInstances]
	}
	return out, problems, nil
}

func (a *adapter) listAccount(ctx context.Context, acct core.NamedToken, loc string) ([]wire.CloudInstance, bool, error) {
	seen := map[string]bool{}
	var appNames []string
	for _, app := range a.apps {
		if !seen[app] {
			seen[app] = true
			appNames = append(appNames, app)
		}
	}
	partial := false
	var firstOrgErr error
	orgFailures := 0
	for _, org := range a.orgs {
		var al flyAppList
		q := url.Values{"org_slug": {org}}
		if err := a.call(ctx, acct.Token, http.MethodGet, "/apps", q, nil, &al); err != nil {
			orgFailures++
			if firstOrgErr == nil {
				firstOrgErr = err
			}
			continue
		}
		for _, app := range al.Apps {
			if appNameRe.MatchString(app.Name) && !seen[app.Name] {
				seen[app.Name] = true
				appNames = append(appNames, app.Name)
			}
		}
	}
	if len(appNames) == 0 && orgFailures > 0 && firstOrgErr != nil {
		return nil, false, firstOrgErr
	}
	if orgFailures > 0 {
		partial = true
	}

	var out []wire.CloudInstance
	appFailures := 0
	var firstAppErr error
	for _, app := range appNames {
		if len(out) >= core.MaxInstances {
			break
		}
		var machines []flyMachine
		if err := a.call(ctx, acct.Token, http.MethodGet, "/apps/"+url.PathEscape(app)+"/machines", nil, nil, &machines); err != nil {
			appFailures++
			if firstAppErr == nil {
				firstAppErr = err
			}
			continue
		}
		for _, m := range machines {
			if m.ID == "" || len(out) >= core.MaxInstances {
				continue
			}
			out = append(out, a.toInstance(acct.Account, app, m, loc))
		}
	}
	if len(appNames) > 0 && appFailures == len(appNames) && firstAppErr != nil {
		return nil, false, firstAppErr
	}
	if appFailures > 0 {
		partial = true
	}
	return out, partial, nil
}

// Instance reads one Fly.io machine now.
func (a *adapter) Instance(ctx context.Context, ref wire.CloudInstanceRef) (wire.CloudInstance, error) {
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	loc := core.Locale(ctx)
	token, app, id, err := a.resolve(loc, ref)
	if err != nil {
		return wire.CloudInstance{}, err
	}
	var m flyMachine
	if err := a.call(ctx, token, http.MethodGet, "/apps/"+url.PathEscape(app)+"/machines/"+url.PathEscape(id), nil, nil, &m); err != nil {
		return wire.CloudInstance{}, err
	}
	if m.ID == "" {
		return wire.CloudInstance{}, core.NotFound("%s", core.T(loc, "Fly.io: no such machine.", "Fly.io：没有这台机器。"))
	}
	return a.toInstance(string(ref.Account), app, m, loc), nil
}

func (a *adapter) toInstance(account, app string, m flyMachine, loc string) wire.CloudInstance {
	name := m.Name
	if name == "" {
		name = app + "/" + m.ID
	}
	in := wire.CloudInstance{
		Account:     wire.CloudAccountID(account),
		ID:          wire.CloudInstanceID(app + "/" + m.ID),
		DisplayName: name,
		Region:      m.Region,
		PrivateIps:  core.PlainIPs(m.PrivateIP),
		ConsoleURL:  "https://fly.io/apps/" + url.PathEscape(app) + "/machines",
		ObservedAt:  a.now(),
	}

	var details []string
	var actions []wire.CloudActionKind
	var custom []wire.CloudCustomActionID
	switch strings.ToLower(m.State) {
	case "started":
		in.State = wire.CloudInstanceStateRunning
		actions = []wire.CloudActionKind{wire.CloudActionKindStop, wire.CloudActionKindReboot, wire.CloudActionKindSyncIp, wire.CloudActionKindConsole}
		custom = []wire.CloudCustomActionID{"suspend"}
	case "stopped", "created":
		in.State = wire.CloudInstanceStateStopped
		actions = []wire.CloudActionKind{wire.CloudActionKindStart, wire.CloudActionKindSyncIp, wire.CloudActionKindConsole}
	case "suspended":
		in.State = wire.CloudInstanceStateStopped
		details = append(details, core.T(loc, "Suspended", "已挂起"))
		actions = []wire.CloudActionKind{wire.CloudActionKindStart, wire.CloudActionKindSyncIp, wire.CloudActionKindConsole}
	case "starting":
		in.State = wire.CloudInstanceStateStarting
		actions = []wire.CloudActionKind{wire.CloudActionKindSyncIp, wire.CloudActionKindConsole}
	case "stopping", "suspending":
		in.State = wire.CloudInstanceStateStopping
		actions = []wire.CloudActionKind{wire.CloudActionKindSyncIp, wire.CloudActionKindConsole}
	case "replacing":
		in.State = wire.CloudInstanceStateRebooting
		details = append(details, core.T(loc, "Replacing machine", "正在替换机器"))
		actions = []wire.CloudActionKind{wire.CloudActionKindSyncIp, wire.CloudActionKindConsole}
	case "destroying", "destroyed":
		in.State = wire.CloudInstanceStateTerminated
		actions = []wire.CloudActionKind{wire.CloudActionKindSyncIp}
	default:
		in.State = wire.CloudInstanceStateUnknown
		if m.State != "" {
			details = append(details, core.T(loc, "Fly.io reports "+m.State, "Fly.io 报告状态："+m.State))
		}
		actions = []wire.CloudActionKind{wire.CloudActionKindSyncIp, wire.CloudActionKindConsole}
	}

	details = append(details, "app="+app, "https://"+app+".fly.dev")
	spec := wire.CloudSpec{}
	if m.Config != nil {
		if m.Config.Image != "" {
			spec.OS = m.Config.Image
			details = append(details, m.Config.Image)
		}
		if g := m.Config.Guest; g != nil {
			spec.Cpu = g.CPUs
			spec.MemoryMb = g.MemoryMB
			if g.CPUKind != "" && g.CPUs > 0 {
				spec.Size = fmt.Sprintf("%s-%gx", g.CPUKind, g.CPUs)
			} else if g.CPUKind != "" {
				spec.Size = g.CPUKind
			}
		}
	}
	if spec != (wire.CloudSpec{}) {
		in.Spec = &spec
	}
	in.StateDetail = strings.Join(details, " · ")
	in.Actions = actions
	in.CustomActions = custom
	return in
}

// Action starts, stops, restarts or suspends a Fly.io machine.
func (a *adapter) Action(ctx context.Context, act core.Action) (wire.CloudActionResult, error) {
	ctx, cancel := context.WithTimeout(ctx, writeBudget)
	defer cancel()
	var suffix, msg string
	var body any
	switch {
	case act.Kind == wire.CloudActionKindStart:
		suffix = "start"
		msg = core.T(act.Locale, "Started the Fly.io machine.", "已启动 Fly.io 机器。")
	case act.Kind == wire.CloudActionKindStop:
		suffix = "stop"
		body = map[string]any{}
		msg = core.T(act.Locale, "Stopped the Fly.io machine.", "已停止 Fly.io 机器。")
	case act.Kind == wire.CloudActionKindReboot:
		suffix = "restart"
		msg = core.T(act.Locale, "Restarted the Fly.io machine.", "已重启 Fly.io 机器。")
	case act.Kind == wire.CloudActionKindCustom && act.Custom == "suspend":
		suffix = "suspend"
		msg = core.T(act.Locale, "Suspended the Fly.io machine.", "已挂起 Fly.io 机器。")
	default:
		return wire.CloudActionResult{}, core.Unsupported("%s", core.T(act.Locale,
			"Fly.io Machines does not offer this action.", "Fly.io Machines 不支持这个操作。"))
	}
	token, app, id, err := a.resolve(act.Locale, act.Ref)
	if err != nil {
		return wire.CloudActionResult{}, err
	}
	path := "/apps/" + url.PathEscape(app) + "/machines/" + url.PathEscape(id) + "/" + suffix
	if err := a.call(ctx, token, http.MethodPost, path, nil, body, nil); err != nil {
		return wire.CloudActionResult{}, err
	}
	return wire.CloudActionResult{Status: wire.CloudActionStatusAccepted, Message: msg}, nil
}

// Snapshots is unsupported on Fly.io Machines.
func (a *adapter) Snapshots(ctx context.Context, _ wire.CloudInstanceRef) ([]wire.CloudSnapshot, error) {
	return nil, core.Unsupported("%s", core.T(core.Locale(ctx),
		"Fly.io Machines does not have instance snapshots.", "Fly.io Machines 不支持实例快照。"))
}
