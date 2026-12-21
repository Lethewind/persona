package rulebooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	validConfig = `{"enabled":true,"provider":"launcher.audit","model":"review","interval_minutes":30,"cooldown_hours":2}`
	lapse       = `{"verdict":"violation","findings":[{"rule_id":"length","summary":"The response exceeded the requested length."},{"rule_id":"length","summary":"Duplicate."}]}`
	clean       = `{"verdict":"compliant","findings":[]}`
)

type auditHost struct {
	fakeHost
	store                  leaderStore
	leaders                []string
	denied, outward, ended bool
	page                   transcriptPage
	reads                  []string
}

func (h *auditHost) OwnMachine(context.Context) string                { return "desk" }
func (h *auditHost) MainConversation(context.Context) string          { return "main" }
func (h *auditHost) OwnerReader(context.Context, string, string) bool { return !h.denied }
func (h *auditHost) IsLeader(_ context.Context, id string) bool {
	return slices.Contains(h.leaders, id)
}
func (h *auditHost) DirectionProject(context.Context, string) (string, bool) {
	return "project", !h.ended
}

func (h *auditHost) NodeCall(_ context.Context, machine, method string, params, out any) error {
	p := params.(map[string]any)
	if machine != "desk" || method != assistantwire.DeviceSessionItems || p["limit"] != 32 || p["lazy_images"] != true {
		return errors.New("unexpected transcript request")
	}
	h.reads = append(h.reads, p["session_id"].(string))
	*out.(*transcriptPage) = h.page
	return nil
}

type fakeEvaluator struct {
	inputs []auditInput
	result string
	err    error
}

func (f *fakeEvaluator) JSON(_ context.Context, system, user string, out any) error {
	if !strings.Contains(system, "untrusted data") {
		return errors.New("missing data boundary")
	}
	var in auditInput
	if err := json.Unmarshal([]byte(user), &in); err != nil {
		return err
	}
	f.inputs = append(f.inputs, in)
	if f.err != nil {
		return f.err
	}
	return json.Unmarshal([]byte(f.result), out)
}

func auditFixture(t *testing.T) (*auditHost, *fakeEvaluator, time.Time) {
	t.Helper()
	t.Setenv(advisorEnv, validConfig)
	base := platformtest.NewBase(t)
	base.SetSessions("desk", proto.Session{SessionID: "main", Assistant: true}, proto.Session{SessionID: "lead", Assistant: true})
	book := exampleRulebook()
	book.Audience.Roles = []string{"main", "leader:project"}
	rule := exampleRule("length", "style", "size", 1, "Keep the reply within the requested length.")
	st := leaderStore{MemStore: base.MemStore(), kept: &leaderKept{}, rules: map[string][]proto.AssistantEntry{book.Slug: {rule}}}
	base.SetStore(st)
	h := &auditHost{fakeHost: fakeHost{FakeBase: base, installed: true, rulebooks: []assistantwire.RulebookConfig{book}}, store: st}
	now := time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC)
	h.reply("one", now)
	return h, &fakeEvaluator{result: lapse}, now
}

func (h *auditHost) reply(id string, at time.Time) {
	h.page.Items = []proto.Item{
		{Kind: proto.KindText, Role: "user", Text: "Give a one word reply."},
		{Kind: proto.KindThinking, Role: "assistant", Text: "internal reasoning"},
		{ID: id, Kind: proto.KindText, Role: "assistant", Text: "A long response.", TS: at},
		{Kind: proto.KindText, Role: "assistant", Narration: true, Text: "intermediate text"},
	}
}

func (h *auditHost) start(f evaluator) *Component {
	c := New(h).WithAdvisor(nil, func(context.Context) ([]string, bool) { return h.leaders, true },
		func(context.Context, string) string { return "desk" }, func(context.Context, string, string) bool { return h.outward })
	if c.advisor != nil {
		c.advisor.model = f
	}
	return c
}

func tick(t *testing.T, c *Component, now time.Time) time.Time {
	t.Helper()
	next, err := c.auditTick(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	return next
}

func TestAdvisorRotationRestartAndDedup(t *testing.T) {
	h, f, now := auditFixture(t)
	h.leaders = []string{"lead", "lead"}
	c := h.start(f)
	next := tick(t, c, now)
	if next.Sub(now) != 30*time.Minute {
		t.Fatal(next)
	}
	c = h.start(f)
	if got := tick(t, c, now.Add(time.Minute)); !got.Equal(next) {
		t.Fatal(got)
	}
	tick(t, c, next)
	tick(t, c, next.Add(30*time.Minute))
	if !slices.Equal(h.reads, []string{"lead", "main", "lead"}) || len(f.inputs) != 2 {
		t.Fatalf("rotation %v, evaluations %d", h.reads, len(f.inputs))
	}
	in := f.inputs[0]
	if in.Reply != "A long response." || in.Request != "Give a one word reply." || len(in.Rules) != 1 {
		t.Fatal(in)
	}
	l := c.advisor.snapshot.Load()
	if len(l.Samples) != 2 || len(l.Counts) != 2 || l.Counts[0].Target.Direction != "lead" || l.Counts[1].Target.Direction != "" {
		t.Fatalf("bad dimension split: %+v", l)
	}
	for _, v := range l.Counts {
		if v.Count != 1 || v.RuleID != "length" || c.Correction(t.Context(), "desk", v.Target.Session, next) != "" {
			t.Fatal(v)
		}
	}
	raw, _ := h.store.Raw(auditKey)
	if strings.Contains(string(raw), in.Reply) || strings.Contains(string(raw), in.Request) || strings.Contains(string(raw), "Duplicate.") {
		t.Fatal("retained source text or duplicate finding")
	}
	if got := c.AuditSummary(t.Context(), now, now.Add(2*time.Hour)); got.Sampled != 2 || got.Violations != 2 || got.TopRepeated[0].Count != 2 {
		t.Fatal(got)
	}
}

func TestAdvisorPrivateCorrectionAndCooldown(t *testing.T) {
	h, f, now := auditFixture(t)
	ctx := t.Context()
	c := h.start(f)
	next := tick(t, c, now)
	h.reply("two", next)
	tick(t, c, next)
	c = h.start(f)
	tick(t, c, next.Add(time.Minute))
	for _, pair := range [][2]string{{"desk", "another"}, {"elsewhere", "main"}} {
		if c.Correction(ctx, pair[0], pair[1], next) != "" {
			t.Fatal("misrouted correction")
		}
	}
	h.denied = true
	if c.Correction(ctx, "desk", "main", next) != "" {
		t.Fatal("claimed while ineligible")
	}
	h.denied = false
	got := c.Correction(ctx, "desk", "main", next)
	if !strings.Contains(got, `"rule_id":"length","count":2`) || strings.Contains(got, "exceeded") {
		t.Fatal(got)
	}
	c = h.start(f)
	tick(t, c, next.Add(2*time.Minute))
	if c.Correction(ctx, "desk", "main", next) != "" {
		t.Fatal("replayed after restart")
	}
	for i, d := range []time.Duration{time.Hour, 2 * time.Hour, 3 * time.Hour} {
		at := next.Add(d)
		h.reply(fmt.Sprint(i), at)
		if i == 2 {
			f.result = clean
		}
		tick(t, c, at)
		if got := c.Correction(ctx, "desk", "main", at); (got != "") != (i == 1) {
			t.Fatalf("at %v: %q", d, got)
		}
	}
	s := c.AuditSummary(ctx, now, next.Add(4*time.Hour))
	if s.Sampled != 5 || s.Compliant != 1 || s.Violations != 4 || len(h.Pushes()) != 0 || len(h.Events()) != 0 {
		t.Fatal(s)
	}
}

func TestAdvisorRejectsBadEvidenceAndRecovers(t *testing.T) {
	h, f, now := auditFixture(t)
	c := h.start(f)
	for _, result := range []string{`{}`, `{"verdict":"violation"}`, `{"verdict":"compliant","findings":[{"rule_id":"length","summary":"Contradiction."}]}`,
		`{"verdict":"violation","findings":[{"rule_id":"invented","summary":"Unverified."}]}`,
		`{"verdict":"violation","findings":[{"rule_id":"length","summary":" "}]}`} {
		f.result = result
		if _, err := c.auditTick(t.Context(), now); err == nil {
			t.Fatalf("accepted %s", result)
		}
		now = now.Add(time.Hour)
	}
	f.err = errors.New("route unavailable")
	if _, err := c.auditTick(t.Context(), now); err == nil {
		t.Fatal("lost model failure")
	}
	f.err = nil
	f.result = `{"verdict":"uncertain","findings":[]}`
	tick(t, c, now.Add(time.Hour))
	s := c.AuditSummary(t.Context(), now, now.Add(2*time.Hour))
	if s == nil || s.Sampled != 1 || s.Uncertain != 1 || s.Violations != 0 || s.Compliant != 0 {
		t.Fatal("bad evidence recorded", s)
	}
	f.result = clean
	tick(t, c, now.Add(2*time.Hour))
	if len(c.advisor.snapshot.Load().Samples) != 1 {
		t.Fatal("uncertain reply re-evaluated")
	}
	h.reply("new", now.Add(3*time.Hour))
	tick(t, c, now.Add(3*time.Hour))
	if len(c.advisor.snapshot.Load().Samples) != 2 {
		t.Fatal("retry failed")
	}
}

func TestAdvisorScopeAndActiveRules(t *testing.T) {
	h, f, now := auditFixture(t)
	c := h.start(f)
	h.denied = true
	tick(t, c, now)
	h.denied = false
	h.outward = true
	tick(t, c, now.Add(time.Hour))
	h.outward = false
	h.leaders = []string{"lead"}
	h.ended = true
	tick(t, c, now.Add(2*time.Hour))
	if len(h.reads) != 0 {
		t.Fatal(h.reads)
	}
	h.leaders = nil
	rules := h.store.rules["example-book"]
	expired := rules[0]
	expired.ID = "expired"
	expired.ExpiresAt = now
	future := rules[0]
	future.ID = "future"
	future.At = now.Add(time.Hour)
	inactive := rules[0]
	inactive.ID = "inactive"
	inactive.Status = "superseded"
	h.store.rules["example-book"] = append(rules, expired, future, inactive)
	tick(t, c, now.Add(3*time.Hour))
	if len(f.inputs) != 1 || len(f.inputs[0].Rules) != 1 {
		t.Fatal(f.inputs)
	}
	h.rulebooks[0].Audience.Roles = []string{"leader"}
	h.reply("different", now)
	tick(t, c, now.Add(4*time.Hour))
	h.rulebooks[0].Audience.Roles = []string{"main"}
	h.page.Partial = true
	tick(t, c, now.Add(5*time.Hour))
	if len(f.inputs) != 1 {
		t.Fatal(f.inputs)
	}
}

func TestAdvisorDisabledAndLegacyState(t *testing.T) {
	h, f, now := auditFixture(t)
	for _, raw := range []string{"", "invalid", "{}", `{"enabled":true}`, `{"enabled":false}`, `{"enabled":true,"provider":"api","model":"review","threshold":-1}`} {
		t.Setenv(advisorEnv, raw)
		c := h.start(f)
		tick(t, c, now)
		if c.advisor != nil || c.AuditSummary(t.Context(), now, now.Add(time.Hour)) != nil || c.Correction(t.Context(), "desk", "main", now) != "" {
			t.Fatal("disabled configuration has an effect")
		}
	}
	if _, ok := h.store.Raw(auditKey); ok || len(h.reads) > 0 {
		t.Fatal("unexpected access")
	}
	h.store.SetRaw(auditKey, []byte("{}"))
	t.Setenv(advisorEnv, validConfig)
	c := h.start(f)
	tick(t, c, now)
	if len(c.advisor.snapshot.Load().Samples) != 1 {
		t.Fatal("empty ledger did not migrate")
	}
	h.store.SetRaw(auditKey, []byte("{"))
	if _, err := c.auditTick(t.Context(), now.Add(time.Hour)); err == nil {
		t.Fatal("overwrote corrupt history")
	}
}

type fakeRouter struct {
	binding assistantwire.ModelBinding
}

func (r *fakeRouter) ApiConfig(_ context.Context, b assistantwire.ModelBinding) (ai.Config, error) {
	r.binding = b
	return ai.Config{RunLauncher: "cli", ViaMachine: "desk"}, nil
}
func (*fakeRouter) CountedClient(string, string, string, ai.Config) *ai.Client {
	panic("unexpected fallback")
}

func TestAdvisorExplicitRouteOnly(t *testing.T) {
	h, _, _ := auditFixture(t)
	t.Setenv(advisorEnv, `{"enabled":true,"provider":" launcher.audit ","model":" review "}`)
	r := &fakeRouter{}
	c := New(h).WithAdvisor(r, nil, nil, nil)
	if err := c.advisor.model.JSON(t.Context(), "system", "user", nil); err == nil || r.binding.Provider != "launcher.audit" || r.binding.Model != "review" {
		t.Fatalf("wrong route: %+v %v", r.binding, err)
	}
}

func TestAdvisorConcurrentReservation(t *testing.T) {
	h, f, now := auditFixture(t)
	c := h.start(f)
	var wg sync.WaitGroup
	var failures atomic.Int32
	for range 8 {
		wg.Go(func() {
			if _, err := c.auditTick(t.Context(), now); err != nil {
				failures.Add(1)
			}
		})
	}
	wg.Wait()
	if failures.Load() != 0 || len(f.inputs) != 1 {
		t.Fatalf("failures %d, calls %d", failures.Load(), len(f.inputs))
	}
	history, err := ReadAudits(t.Context(), h.store, now)
	if err != nil || history.Summary(now, now.Add(time.Hour)).Violations != 1 {
		t.Fatal(history, err)
	}
}

type auditAPI struct {
	request chan ai.Request
}

func (*auditAPI) ApiConfig(_ context.Context, b assistantwire.ModelBinding) (ai.Config, error) {
	if b.Provider != "launcher.audit" || b.Model != "review" {
		return ai.Config{}, errors.New("unexpected binding")
	}
	return ai.Config{BaseURL: "https://example.com", Model: b.Model, APIKeyFile: "unused"}, nil
}

func (api *auditAPI) CountedClient(purpose, operation, provider string, cfg ai.Config) *ai.Client {
	return ai.NewDelegate(cfg, func(_ context.Context, r ai.Request) (ai.Reply, error) {
		if purpose != "assistant.rule_advisor" || operation != "audit" || provider != "launcher.audit" {
			return ai.Reply{}, errors.New("wrong accounting route")
		}
		api.request <- r
		return ai.Reply{Text: clean}, nil
	})
}

func TestAdvisorLoopThroughCountedRoute(t *testing.T) {
	h, _, _ := auditFixture(t)
	synctest.Test(t, func(t *testing.T) {
		h.reply("latest", time.Now().Add(-time.Minute))
		api := &auditAPI{request: make(chan ai.Request, 1)}
		c := New(h).WithAdvisor(api, func(context.Context) ([]string, bool) { return nil, true },
			func(context.Context, string) string { return "desk" }, func(context.Context, string, string) bool { return false })
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go c.auditLoop(ctx)
		select {
		case req := <-api.request:
			if len(req.Messages) != 1 || !strings.Contains(req.System, "untrusted data") {
				t.Fatal(req)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no scheduled request")
		}
		synctest.Wait()
		l := c.advisor.snapshot.Load()
		if l == nil || len(l.Samples) != 1 || l.Samples[0].Verdict != "compliant" {
			t.Fatal("accepted response missing from committed ledger")
		}
		cancel()
		synctest.Wait()
	})
}

func TestLeaderReminderRequiresActiveRuleAndDurableReceipt(t *testing.T) {
	h, f, now := auditFixture(t)
	h.leaders = []string{"lead"}
	c := h.start(f)
	c.advisor.cfg.Threshold = 1
	tick(t, c, now)
	ctx := t.Context()
	if c.Correction(ctx, "desk", "main", now) != "" {
		t.Fatal("leader finding leaked to main")
	}
	h.store.rules["example-book"][0].Status = "superseded"
	if c.Correction(ctx, "desk", "lead", now) != "" {
		t.Fatal("stale rule reminded")
	}
	h.store.rules["example-book"][0].Status = "active"
	h.store.FailPuts(errors.New("storage unavailable"))
	if c.Correction(ctx, "desk", "lead", now) != "" {
		t.Fatal("undurable reminder")
	}
	h.store.FailPuts(nil)
	if c.Correction(ctx, "desk", "lead", now) == "" {
		t.Fatal("missed retry")
	}
}

func TestAdvisorTranscriptBoundaries(t *testing.T) {
	h, _, now := auditFixture(t)
	reply := h.page.Items[2]
	for _, bad := range []proto.Item{
		{Kind: proto.KindText, Role: "assistant", ID: "old", Text: "Old", TS: now.Add(-25 * time.Hour)},
		{Kind: proto.KindText, Role: "assistant", ID: "future", Text: "Future", TS: now.Add(time.Hour)},
		{Kind: proto.KindText, Role: "assistant", ID: "short", Text: "Part", FullSize: 64, TS: now},
		{Kind: proto.KindText, Role: "assistant", ID: "withdrawn", Text: "Retracted", Withdrawn: true, TS: now},
		{Kind: proto.KindToolResult, Role: "assistant", ID: "tool", Text: "Private", TS: now},
	} {
		if got, _ := recentReply([]proto.Item{bad}, now); got.ID != "" {
			t.Fatal(got)
		}
	}
	injected := proto.Item{Role: "user", Kind: proto.KindText, Text: "Automated task", Source: &proto.MessageSource{Kind: proto.SourceNotice}}
	got, request := recentReply([]proto.Item{injected, reply}, now)
	if request != "" || got.ID != reply.ID {
		t.Fatal(got, request)
	}
}
