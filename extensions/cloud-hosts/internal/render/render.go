// Package render is the cloud-hosts adapter for Render (https://api.render.com/v1):
// it lists Web Services, Private Services, Background Workers and other Render services,
// reports their status, region, plan, runtime and public URL, and supports suspend (stop),
// resume (start), restart (reboot) and trigger_deploy.
//
// An account is one API key ("default" or "name=key" lines); an instance id is the Render service id (srv-...).
package render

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

// DefaultBaseURL is the Render REST API v1.
const DefaultBaseURL = "https://api.render.com/v1"

const (
	vendor      = "Render"
	pageLimit   = 100
	maxPages    = 20
	parallel    = 8
	listBudget  = 18 * time.Second
	readBudget  = 14 * time.Second
	writeBudget = 28 * time.Second
)

// Config is the Render adapter's setup.
type Config struct {
	// Tokens is the secret: one Render API key, or "name=key" lines for several accounts.
	Tokens string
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
}

var (
	serviceIDRe = regexp.MustCompile(`^[a-z]{2,8}-[a-z0-9]{4,64}$`)
	bearerRe    = regexp.MustCompile(`(?i:bearer)\s+\S+|rnd_[A-Za-z0-9_-]+`)
)

// New is the Render adapter for cfg.
func New(cfg Config) (core.Adapter, error) {
	base := strings.TrimSpace(cfg.BaseURL)
	if base == "" {
		base = DefaultBaseURL
	}
	if _, err := core.JoinURL(base, "/services", nil); err != nil {
		return nil, err
	}
	accounts := core.ParseNamedTokens(cfg.Tokens)
	if len(accounts) == 0 {
		return nil, core.NotSignedIn("No Render API key is set up.")
	}
	a := &adapter{
		base:     base,
		client:   cfg.HTTP,
		now:      cfg.Now,
		accounts: accounts,
		byName:   map[string]string{},
	}
	for _, t := range accounts {
		if strings.ContainsFunc(t.Token, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
			return nil, core.NotSignedIn("The Render API key of account %s is not usable.", t.Account)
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

// SecretValues returns the Render API keys for redaction.
func (a *adapter) SecretValues() []string {
	out := make([]string, 0, len(a.accounts))
	for _, t := range a.accounts {
		out = append(out, t.Token)
	}
	return out
}

type renderServiceEnvelope struct {
	Cursor  string        `json:"cursor"`
	Service renderService `json:"service"`
}

type renderService struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Type           string   `json:"type"`
	Slug           string   `json:"slug"`
	Suspended      string   `json:"suspended"`
	Suspenders     []string `json:"suspenders"`
	DashboardURL   string   `json:"dashboardUrl"`
	ServiceDetails *struct {
		URL          string `json:"url"`
		Region       string `json:"region"`
		Plan         string `json:"plan"`
		Runtime      string `json:"runtime"`
		Env          string `json:"env"`
		NumInstances int    `json:"numInstances"`
	} `json:"serviceDetails"`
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
	req.Header.Set("Authorization", "Bearer "+token)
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
	}
	s = bearerRe.ReplaceAllString(s, "[redacted]")
	return core.OneLine(s, 0)
}

func (a *adapter) vendorError(resp *core.Response, token string) *core.Error {
	var body struct {
		ID      string `json:"id"`
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(resp.Body, &body)
	detail := body.Message
	if detail == "" {
		detail = body.Error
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
	case resp.Status == http.StatusPaymentRequired || strings.Contains(lower, "quota") || strings.Contains(lower, "limit exceeded"):
		msg := vendor + ": " + detail
		if detail == "" {
			msg = vendor + " answered " + http.StatusText(resp.Status)
		}
		return core.Capacity("%s", msg)
	case resp.Status == http.StatusConflict ||
		((resp.Status == http.StatusBadRequest || resp.Status == http.StatusUnprocessableEntity) &&
			(strings.Contains(lower, "suspended") || strings.Contains(lower, "cannot restart") || strings.Contains(lower, "state"))):
		msg := vendor + ": " + detail
		if detail == "" {
			msg = vendor + " answered " + http.StatusText(resp.Status)
		}
		return core.InvalidState("%s", msg)
	}
	return core.StatusError(vendor, resp.Status, detail)
}

func (a *adapter) resolve(loc string, ref wire.CloudInstanceRef) (string, string, error) {
	token, ok := a.byName[string(ref.Account)]
	if !ok {
		return "", "", core.NotFound("%s", core.T(loc, "Render: no such account.", "Render：没有这个账户。"))
	}
	id := string(ref.ID)
	if !serviceIDRe.MatchString(id) {
		return "", "", core.NotFound("%s", core.T(loc, "Render: no such service.", "Render：没有这个服务。"))
	}
	return token, id, nil
}

// Instances lists all Render services across every configured account.
func (a *adapter) Instances(ctx context.Context) ([]wire.CloudInstance, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, listBudget)
	defer cancel()
	loc := core.Locale(ctx)

	lists := make([][]wire.CloudInstance, len(a.accounts))
	errs := make([]error, len(a.accounts))
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i, acct := range a.accounts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				errs[i] = core.AsError(ctx.Err())
				return
			}
			defer func() { <-sem }()
			lists[i], errs[i] = a.listAccount(ctx, acct, loc)
		}()
	}
	wg.Wait()

	var out []wire.CloudInstance
	var problems []string
	var firstErr error
	failed := 0
	for i, acct := range a.accounts {
		if errs[i] != nil {
			failed++
			if firstErr == nil {
				firstErr = errs[i]
			}
			problems = append(problems, acct.Account)
			continue
		}
		out = append(out, lists[i]...)
	}
	if failed == len(a.accounts) && firstErr != nil {
		return nil, nil, firstErr
	}
	if len(out) > core.MaxInstances {
		out = out[:core.MaxInstances]
	}
	return out, problems, nil
}

func (a *adapter) listAccount(ctx context.Context, acct core.NamedToken, loc string) ([]wire.CloudInstance, error) {
	var out []wire.CloudInstance
	cursor := ""
	for page := 0; page < maxPages && len(out) < core.MaxInstances; page++ {
		q := url.Values{"limit": {fmt.Sprintf("%d", pageLimit)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var rows []renderServiceEnvelope
		if err := a.call(ctx, acct.Token, http.MethodGet, "/services", q, nil, &rows); err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			if row.Service.ID == "" || len(out) >= core.MaxInstances {
				continue
			}
			out = append(out, a.toInstance(acct.Account, row.Service, loc))
		}
		next := rows[len(rows)-1].Cursor
		if next == "" || next == cursor || len(rows) < pageLimit {
			break
		}
		cursor = next
	}
	return out, nil
}

// Instance reads one Render service now.
func (a *adapter) Instance(ctx context.Context, ref wire.CloudInstanceRef) (wire.CloudInstance, error) {
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	loc := core.Locale(ctx)
	token, id, err := a.resolve(loc, ref)
	if err != nil {
		return wire.CloudInstance{}, err
	}
	var s renderService
	if err := a.call(ctx, token, http.MethodGet, "/services/"+url.PathEscape(id), nil, nil, &s); err != nil {
		return wire.CloudInstance{}, err
	}
	if s.ID == "" {
		return wire.CloudInstance{}, core.NotFound("%s", core.T(loc, "Render: no such service.", "Render：没有这个服务。"))
	}
	return a.toInstance(string(ref.Account), s, loc), nil
}

func serviceTypeLabel(typ, loc string) string {
	switch typ {
	case "web_service":
		return core.T(loc, "Web Service", "Web 服务")
	case "private_service":
		return core.T(loc, "Private Service", "私有服务")
	case "background_worker":
		return core.T(loc, "Background Worker", "后台 Worker")
	case "cron_job":
		return core.T(loc, "Cron Job", "定时任务")
	case "static_site":
		return core.T(loc, "Static Site", "静态站点")
	}
	return typ
}

func supportsRestart(typ string) bool {
	return typ == "web_service" || typ == "private_service" || typ == "background_worker" || typ == ""
}

func consoleURL(s renderService) string {
	if u := core.HTTPSURL(s.DashboardURL, 2048); u != "" {
		if parsed, err := url.Parse(u); err == nil && strings.EqualFold(parsed.Hostname(), "dashboard.render.com") {
			return u
		}
	}
	return "https://dashboard.render.com/services/" + url.PathEscape(s.ID)
}

func (a *adapter) toInstance(account string, s renderService, loc string) wire.CloudInstance {
	in := wire.CloudInstance{
		Account:     wire.CloudAccountID(account),
		ID:          wire.CloudInstanceID(s.ID),
		DisplayName: s.Name,
		ConsoleURL:  consoleURL(s),
		ObservedAt:  a.now(),
	}
	if in.DisplayName == "" {
		in.DisplayName = s.ID
	}

	var details []string
	if label := serviceTypeLabel(s.Type, loc); label != "" {
		details = append(details, label)
	}
	switch s.Suspended {
	case "not_suspended":
		in.State = wire.CloudInstanceStateRunning
		in.Actions = []wire.CloudActionKind{wire.CloudActionKindStop}
		if supportsRestart(s.Type) {
			in.Actions = append(in.Actions, wire.CloudActionKindReboot)
		}
		in.Actions = append(in.Actions, wire.CloudActionKindSyncIp, wire.CloudActionKindConsole)
		in.CustomActions = []wire.CloudCustomActionID{"trigger_deploy"}
	case "suspended":
		in.State = wire.CloudInstanceStateStopped
		details = append(details, core.T(loc, "Suspended", "已暂停"))
		in.Actions = []wire.CloudActionKind{wire.CloudActionKindStart, wire.CloudActionKindSyncIp, wire.CloudActionKindConsole}
		in.CustomActions = []wire.CloudCustomActionID{"trigger_deploy"}
	default:
		in.State = wire.CloudInstanceStateUnknown
		if s.Suspended != "" {
			details = append(details, core.T(loc, "Render reports "+s.Suspended, "Render 报告状态："+s.Suspended))
		}
		in.Actions = []wire.CloudActionKind{wire.CloudActionKindSyncIp, wire.CloudActionKindConsole}
	}

	spec := wire.CloudSpec{}
	if d := s.ServiceDetails; d != nil {
		in.Region = d.Region
		if u := core.HTTPSURL(d.URL, 512); u != "" {
			details = append(details, u)
		}
		if d.Plan != "" {
			spec.Size = d.Plan
		}
		if d.Runtime != "" {
			spec.OS = d.Runtime
		} else if d.Env != "" {
			spec.OS = d.Env
		}
		if d.NumInstances > 0 {
			details = append(details, fmt.Sprintf("instances=%d", d.NumInstances))
		}
	}
	if spec != (wire.CloudSpec{}) {
		in.Spec = &spec
	}
	in.StateDetail = strings.Join(details, " · ")
	return in
}

// Action suspends, resumes, restarts or triggers a deploy on a Render service.
func (a *adapter) Action(ctx context.Context, act core.Action) (wire.CloudActionResult, error) {
	ctx, cancel := context.WithTimeout(ctx, writeBudget)
	defer cancel()
	var suffix, msg string
	var body any
	switch {
	case act.Kind == wire.CloudActionKindStop:
		suffix = "suspend"
		msg = core.T(act.Locale, "Suspended the Render service.", "已暂停 Render 服务。")
	case act.Kind == wire.CloudActionKindStart:
		suffix = "resume"
		msg = core.T(act.Locale, "Resumed the Render service.", "已恢复 Render 服务。")
	case act.Kind == wire.CloudActionKindReboot:
		suffix = "restart"
		msg = core.T(act.Locale, "Restarted the Render service.", "已重启 Render 服务。")
	case act.Kind == wire.CloudActionKindCustom && act.Custom == "trigger_deploy":
		suffix = "deploys"
		body = map[string]string{"clearCache": "do_not_clear"}
		msg = core.T(act.Locale, "Triggered a new Render deployment.", "已触发新的 Render 部署。")
	default:
		return wire.CloudActionResult{}, core.Unsupported("%s", core.T(act.Locale,
			"Render does not offer this action.", "Render 不支持这个操作。"))
	}
	token, id, err := a.resolve(act.Locale, act.Ref)
	if err != nil {
		return wire.CloudActionResult{}, err
	}
	if act.Kind == wire.CloudActionKindReboot {
		var s renderService
		if err := a.call(ctx, token, http.MethodGet, "/services/"+url.PathEscape(id), nil, nil, &s); err != nil {
			return wire.CloudActionResult{}, err
		}
		if !supportsRestart(s.Type) {
			return wire.CloudActionResult{}, core.Unsupported("%s", core.T(act.Locale,
				"This Render service type cannot be restarted.", "这种类型的 Render 服务不支持重启。"))
		}
	}
	if err := a.call(ctx, token, http.MethodPost, "/services/"+url.PathEscape(id)+"/"+suffix, nil, body, nil); err != nil {
		return wire.CloudActionResult{}, err
	}
	return wire.CloudActionResult{Status: wire.CloudActionStatusAccepted, Message: msg}, nil
}

// Snapshots is unsupported on Render.
func (a *adapter) Snapshots(ctx context.Context, _ wire.CloudInstanceRef) ([]wire.CloudSnapshot, error) {
	return nil, core.Unsupported("%s", core.T(core.Locale(ctx),
		"Render does not have instance snapshots.", "Render 不支持实例快照。"))
}
