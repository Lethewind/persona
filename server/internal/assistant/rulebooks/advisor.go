package rulebooks

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/chatsearch/searchtext"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const advisorEnv = "PERSONA_RULE_ADVISOR"

type auditConfig struct {
	Enabled         bool   `json:"enabled,omitempty"`
	Provider        string `json:"provider,omitempty"`
	Model           string `json:"model,omitempty"`
	IntervalMinutes int    `json:"interval_minutes,omitempty"`
	Threshold       int    `json:"threshold,omitempty"`
	CooldownHours   int    `json:"cooldown_hours,omitempty"`
}

type auditRouter interface {
	ApiConfig(context.Context, assistantwire.ModelBinding) (ai.Config, error)
	CountedClient(string, string, string, ai.Config) *ai.Client
}

type evaluator interface {
	JSON(context.Context, string, string, any) error
}

type advisor struct {
	cfg      auditConfig
	model    evaluator
	leaders  func(context.Context) ([]string, bool)
	machine  func(context.Context, string) string
	outward  func(context.Context, string, string) bool
	snapshot atomic.Pointer[auditLedger]
}

// WithAdvisor binds the optional evaluator before the kernel registers loops.
// Only an explicit API route can receive the sample. Never inherit the chat route.
func (c *Component) WithAdvisor(router auditRouter, leaders func(context.Context) ([]string, bool),
	machine func(context.Context, string) string, outward func(context.Context, string, string) bool) *Component {
	var cfg auditConfig
	raw := os.Getenv(advisorEnv)
	if raw == "" {
		return c
	}
	if !json.Valid([]byte(raw)) || strictParams(advisorEnv, []byte(raw), &cfg) != nil {
		c.host.Logf("rulebooks: invalid advisor configuration")
		return c
	}
	if !cfg.Enabled {
		return c
	}
	cfg.IntervalMinutes = cmp.Or(cfg.IntervalMinutes, 60)
	cfg.Threshold = cmp.Or(cfg.Threshold, 2)
	cfg.CooldownHours = cmp.Or(cfg.CooldownHours, 24)
	cfg.Provider = strings.TrimSpace(cfg.Provider)
	cfg.Model = strings.TrimSpace(cfg.Model)
	if cfg.Provider == "" || cfg.Model == "" ||
		cfg.IntervalMinutes < 15 || cfg.IntervalMinutes > 1440 || cfg.Threshold < 1 || cfg.Threshold > maxSamples ||
		cfg.CooldownHours < 1 || cfg.CooldownHours > 168 {
		c.host.Logf("rulebooks: missing advisor route or invalid limits")
		return c
	}
	model := ai.NewResolved(func(ctx context.Context) (*ai.Client, error) {
		client, err := router.ApiConfig(ctx, assistantwire.ModelBinding{Provider: cfg.Provider, Model: cfg.Model})
		if err != nil || !client.Configured() || client.RunLauncher != "" {
			return nil, errors.New("advisor API route unavailable")
		}
		return router.CountedClient("assistant.rule_advisor", "audit", cfg.Provider, client), nil
	})
	c.advisor = &advisor{cfg: cfg, model: model, leaders: leaders, machine: machine, outward: outward}
	return c
}

func (c *Component) auditLoop(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-timer.C:
			run, cancel := context.WithTimeout(ctx, 90*time.Second)
			next, err := c.auditTick(run, now)
			cancel()
			if err != nil && ctx.Err() == nil {
				// Provider errors may contain excerpts. Never log the payload.
				c.host.Logf("rulebooks: audit unavailable, retrying at the next interval")
			}
			timer.Reset(max(time.Minute, time.Until(next)))
		}
	}
}

// Reserve one conversation per interval, including on provider failure. A restart
// restores both the rotation and the next eligible time before any transcript read.
func (c *Component) auditTick(ctx context.Context, now time.Time) (time.Time, error) {
	a := c.advisor
	if a == nil {
		return now.Add(time.Hour), nil
	}
	retry := now.Add(time.Minute)
	if !c.host.StoreInstalled() {
		return retry, nil
	}
	interval := time.Duration(a.cfg.IntervalMinutes) * time.Minute
	next := now.Add(interval)
	st, ok := c.host.Store().(auditStore)
	if !ok {
		return retry, errors.New("audit store unavailable")
	}
	ids, ok := a.leaders(ctx)
	if !ok {
		return retry, errors.New("direction inventory unavailable")
	}
	ids = append(slices.Clone(ids), c.host.MainConversation(ctx))
	slices.Sort(ids)
	ids = slices.DeleteFunc(slices.Compact(ids), func(id string) bool { return id == "" || len(id) > 256 })
	var session string
	err := a.edit(ctx, st, now, func(l *auditLedger) bool {
		session = ""
		next = now.Add(interval)
		due := time.Unix(l.Last, 0).Add(interval)
		if l.Last != 0 && now.Before(due) {
			next = due
			return false
		}
		l.Last = now.Unix()
		if len(ids) > 0 {
			i, found := slices.BinarySearch(ids, l.Cursor)
			if found {
				i++
			}
			session = ids[i%len(ids)]
			l.Cursor = session
		}
		return true
	})
	if err != nil {
		return retry, err
	}
	if session == "" {
		return next, nil
	}
	target, ok := c.target(ctx, session)
	if !ok {
		return next, nil
	}
	return next, c.auditReply(ctx, st, target, now)
}

func (c *Component) target(ctx context.Context, session string) (auditTarget, bool) {
	a := c.advisor
	t := auditTarget{Machine: a.machine(ctx, session), Session: session}
	if t.Machine == "" || len(t.Machine) > 256 || !c.host.OwnerReader(ctx, t.Machine, session) || a.outward(ctx, t.Machine, session) {
		return t, false
	}
	if session != c.host.MainConversation(ctx) {
		if _, open := c.host.DirectionProject(ctx, session); !open || !c.host.IsLeader(ctx, session) {
			return t, false
		}
		t.Direction = session
	}
	s, ok := c.host.Session(ctx, t.Machine, session)
	return t, ok && s.Assistant && !s.Archived
}

// Apply the audience and reply timestamp before spending the evaluator's budget.
// A reminder only checks the sampled IDs against current visibility.
func (c *Component) auditRules(ctx context.Context, t auditTarget, now, asOf time.Time, findings []finding) (map[assistantwire.LedgerEntryID]string, error) {
	personal := t.Machine == c.host.OwnMachine(ctx)
	project := ""
	if t.Direction != "" {
		var open bool
		project, open = c.host.DirectionProject(ctx, t.Direction)
		if !open {
			return nil, nil
		}
	}
	rules := map[assistantwire.LedgerEntryID]string{}
	budget := 24000
	for _, b := range c.LoadRulebooks(ctx) {
		if t.Direction == "" {
			if b.Audience.Project != "" || !slices.Contains(b.Audience.Roles, "main") {
				continue
			}
		} else if !rulebookForLeader(b.Audience, t.Session, project) {
			continue
		}
		entries, err := c.Entries(ctx, b.Slug, personal)
		if err != nil {
			return nil, err
		}
		slices.SortStableFunc(entries, func(a, b proto.AssistantEntry) int {
			return cmp.Compare(b.Rule.Priority, a.Rule.Priority)
		})
		for _, e := range entries {
			id := assistantwire.LedgerEntryID(e.ID)
			text := strings.TrimSpace(cmp.Or(e.Rule.CompactText, e.Text))
			if !Active(e, now) || e.At.After(asOf) || id == "" || len(id) > 256 || text == "" {
				continue
			}
			if findings != nil {
				if slices.ContainsFunc(findings, func(f finding) bool { return f.RuleID == id }) {
					rules[id] = text
				}
				continue
			}
			if len(text) > budget {
				continue
			}
			rules[id] = text
			budget -= len(text)
			if len(rules) == 64 {
				return rules, nil
			}
		}
	}
	return rules, nil
}

type transcriptPage struct {
	Items   []proto.Item `json:"items,omitempty"`
	Partial bool         `json:"partial,omitempty"`
}

type auditInput struct {
	Rules   map[assistantwire.LedgerEntryID]string `json:"rules,omitempty"`
	Request string                                 `json:"request,omitempty"`
	Reply   string                                 `json:"reply,omitempty"`
}

// Sample only a complete recent text answer. Context is limited to the nearest
// preceding user text. Thinking, tool arguments, notices and media stay local.
func recentReply(items []proto.Item, now time.Time) (proto.Item, string) {
	var reply proto.Item
	for _, it := range slices.Backward(items) {
		if it.Kind != proto.KindText || it.Withdrawn || it.Narration || it.BeforeCompact || it.Stored != nil ||
			it.FullSize > 0 || it.IsError || strings.TrimSpace(it.Text) == "" {
			continue
		}
		if it.Role == "user" {
			text, ok := searchtext.IndexText(it)
			if reply.ID == "" && !ok {
				continue
			}
			if reply.ID != "" && ok && len(text) <= 4096 {
				return reply, text
			}
			break
		}
		if it.Role == "assistant" && reply.ID == "" {
			if it.ID == "" || it.TS.After(now) || now.Sub(it.TS) > 24*time.Hour {
				break
			}
			text, ok := searchtext.IndexText(it)
			if !ok || len(text) > 12000 {
				break
			}
			reply = it
			reply.Text = text
		}
	}
	return reply, ""
}

func (c *Component) auditReply(ctx context.Context, st auditStore, t auditTarget, now time.Time) error {
	a := c.advisor
	var page transcriptPage
	params := map[string]any{"session_id": t.Session, "limit": 32, "lazy_images": true}
	if err := c.host.NodeCall(ctx, t.Machine, assistantwire.DeviceSessionItems, params, &page); err != nil || page.Partial {
		return err
	}
	reply, request := recentReply(page.Items, now)
	if reply.ID == "" {
		return nil
	}
	message := entrySourceID(t.Machine, t.Session, cmp.Or(reply.SourceFingerprint, reply.ID))
	if a.snapshot.Load().seen(message) {
		return nil
	}
	rules, err := c.auditRules(ctx, t, now, reply.TS, nil)
	if err != nil || len(rules) == 0 {
		return err
	}
	input, err := json.Marshal(auditInput{Rules: rules, Request: request, Reply: reply.Text})
	if err != nil {
		return err
	}
	var answer struct {
		Verdict  string    `json:"verdict,omitempty"`
		Findings []finding `json:"findings,omitempty"`
	}
	if err := a.model.JSON(ctx, prompts.RenderRuleAudit(), string(input), &answer); err != nil {
		return err
	}
	s := sample{Target: t, Message: message, At: now.Unix(), Verdict: answer.Verdict}
	seen := map[assistantwire.LedgerEntryID]bool{}
	for _, f := range answer.Findings {
		if strings.IndexFunc(f.Summary, unicode.IsControl) >= 0 {
			return errors.New("control character in audit summary")
		}
		f.Summary = strings.Join(strings.Fields(f.Summary), " ")
		if rules[f.RuleID] == "" || f.Summary == "" || utf8.RuneCountInString(f.Summary) > 160 {
			return errors.New("unrecognized rule or invalid summary")
		}
		if !seen[f.RuleID] {
			seen[f.RuleID] = true
			s.Findings = append(s.Findings, f)
		}
	}
	switch s.Verdict {
	case "compliant", "uncertain":
		if len(s.Findings) != 0 {
			return errors.New("unexpected audit findings")
		}
	case "violation":
		if len(s.Findings) == 0 || len(s.Findings) > maxFindings {
			return errors.New("invalid finding count")
		}
	default:
		return errors.New("unknown audit verdict")
	}
	return a.edit(ctx, st, now, func(l *auditLedger) bool {
		if l.seen(message) {
			return false
		}
		l.Samples = append(l.Samples, s)
		return true
	})
}
