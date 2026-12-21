package rulebooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCorrectionRestoresBeforeTickAndSelectsActiveFinding(t *testing.T) {
	h, f, now := auditFixture(t)
	c := h.start(f)
	other := exampleRule("format", "style", "layout", 1, "Use a heading.")
	h.store.rules["example-book"] = append(h.store.rules["example-book"], other)
	next := tick(t, c, now)
	f.result = `{"verdict":"violation","findings":[{"rule_id":"length","summary":"Too long."},{"rule_id":"format","summary":"No heading."}]}`
	for _, id := range []string{"two", "three"} {
		h.reply(id, next)
		next = tick(t, c, next)
	}
	f.result = `{"verdict":"uncertain","findings":[]}`
	h.reply("four", next)
	tick(t, c, next)
	h.store.rules["example-book"][0].Status = "superseded"
	restarted := h.start(f)
	h.store.FailSettings(errors.New("starting"))
	if got := restarted.Correction(t.Context(), "desk", "main", next); got != "" || restarted.advisor.snapshot.Load() != nil {
		t.Fatal("failed cold read should remain retryable")
	}
	h.store.FailSettings(nil)
	got := restarted.Correction(t.Context(), "desk", "main", next)
	if !strings.Contains(got, `"rule_id":"format","count":2`) || strings.Contains(got, "length") {
		t.Fatalf("retired rule masked active finding after restart: %q", got)
	}
	if h.start(f).Correction(t.Context(), "desk", "main", next) != "" || len(f.inputs) != 4 {
		t.Fatal("repeated a durable reminder or ran the evaluator from context")
	}
}

func TestAdvisorStartupRetryAndColdCache(t *testing.T) {
	h, f, now := auditFixture(t)
	c := h.start(f)
	h.installed = false
	retry := now.Add(time.Minute)
	if got := tick(t, c, now); !got.Equal(retry) {
		t.Fatal(got)
	}
	h.installed = true
	c.advisor.leaders = func(context.Context) ([]string, bool) { return nil, false }
	if got, err := c.auditTick(t.Context(), now); err == nil || !got.Equal(retry) {
		t.Fatal(got, err)
	}
	if _, ok := h.store.Raw(auditKey); ok || len(h.reads) != 0 {
		t.Fatal("reserved a slot before startup completed")
	}
	c.Correction(t.Context(), "desk", "main", now)
	old := c.advisor.snapshot.Load()
	if old == nil || old.Revision != 0 {
		t.Fatal("empty cold read was not cached")
	}
	c.advisor.leaders = func(context.Context) ([]string, bool) { return nil, true }
	tick(t, c, retry)
	if current := c.advisor.publish(old); current == old || len(current.Samples) != 1 {
		t.Fatal("stale hydration replaced committed state")
	}
}

func TestAdvisorVisibleTextAndTrailingNotices(t *testing.T) {
	h, _, now := auditFixture(t)
	items := h.page.Items
	items[2].Text = "# " + strings.Repeat("x", 12000)
	items = append(items,
		proto.Item{Role: "user", Kind: proto.KindText, Text: "Notice", Source: &proto.MessageSource{Kind: proto.SourceNotice}},
		proto.Item{Role: "user", Kind: proto.KindText, Text: "Reminder", Injected: &proto.Injected{}},
	)
	reply, request := recentReply(items, now)
	if reply.ID != "one" || len(reply.Text) != 12000 || request != items[0].Text {
		t.Fatalf("unexpected sample %q %d %q", reply.ID, len(reply.Text), request)
	}
	items[2].Text += "x"
	if got, _ := recentReply(items, now); got.ID != "" {
		t.Fatal("oversized visible reply")
	}
	items[2].Text = "Previous reply"
	items = append(items, proto.Item{Role: "user", Kind: proto.KindText, Text: "A new question"})
	if got, _ := recentReply(items, now); got.ID != "" {
		t.Fatal("skipped a genuine user turn")
	}
}

func TestCorrectionTimeBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name     string
		age, gap int
		want     bool
	}{
		{"fresh", 86399, 0, true},
		{"expired", 86400, 0, false},
		{"cooling", 0, 7199, false},
		{"cooled", 0, 7200, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, f, now := auditFixture(t)
			c := h.start(f)
			c.advisor.cfg.Threshold = 1
			tick(t, c, now)
			if tc.gap > 0 {
				if c.Correction(t.Context(), "desk", "main", now) == "" {
					t.Fatal("no initial reminder")
				}
				now = now.Add(time.Duration(tc.gap) * time.Second)
				h.reply("two", now)
				tick(t, c, now)
			}
			got := c.Correction(t.Context(), "desk", "main", now.Add(time.Duration(tc.age)*time.Second))
			if (got != "") != tc.want {
				t.Fatalf("unexpected reminder %q", got)
			}
		})
	}
}

func TestAdvisorJudgmentLimits(t *testing.T) {
	h, f, now := auditFixture(t)
	c := h.start(f)
	var findings []finding
	for i := range maxFindings + 1 {
		id := fmt.Sprintf("rule-%d", i)
		h.store.rules["example-book"] = append(h.store.rules["example-book"], exampleRule(id, "style", id, 1, "Use complete sentences."))
		findings = append(findings, finding{RuleID: assistantwire.LedgerEntryID(id), Summary: "Missing punctuation."})
	}
	for i, summary := range []string{strings.Repeat("x", 161), "Null\x00byte", "Escape\x1bcode", "Hidden\tseparator", "Delete\x7fmark", ""} {
		bad := []finding{{RuleID: "length", Summary: summary}}
		if summary == "" {
			bad = findings
		}
		raw, err := json.Marshal(map[string]any{"verdict": "violation", "findings": bad})
		if err != nil {
			t.Fatal(err)
		}
		f.result = string(raw)
		if _, err := c.auditTick(t.Context(), now.Add(time.Duration(i)*time.Hour)); err == nil {
			t.Fatalf("accepted invalid judgment %d", i)
		}
	}
	if len(f.inputs) != 6 || len(c.advisor.snapshot.Load().Samples) != 0 {
		t.Fatal("invalid judgment reached history")
	}
}

func TestAdvisorRuleBudgetUsesReplyTime(t *testing.T) {
	h, f, now := auditFixture(t)
	for i := range 65 {
		entry := exampleRule(fmt.Sprintf("new-%d", i), "style", "new", 90, strings.Repeat("x", 400))
		entry.At = now.Add(time.Minute)
		h.store.rules["example-book"] = append(h.store.rules["example-book"], entry)
	}
	tick(t, h.start(f), now.Add(time.Hour))
	if len(f.inputs) != 1 || len(f.inputs[0].Rules) != 1 || f.inputs[0].Rules["length"] == "" {
		t.Fatal("later entries consumed the historical budget")
	}
}

type retryAuditStore struct{}

func (retryAuditStore) UpdateSetting(_ context.Context, _ string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	if _, err := edit(json.RawMessage(`{"cursor":"discard","revision":9}`)); err != nil {
		return nil, err
	}
	return edit(json.RawMessage(`{}`))
}

func TestAdvisorEditRetriesFromCurrentRow(t *testing.T) {
	var a advisor
	err := a.edit(t.Context(), retryAuditStore{}, time.Now(), func(*auditLedger) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if state := a.snapshot.Load(); state.Cursor != "" || state.Revision != 1 {
		t.Fatal(state)
	}
}
