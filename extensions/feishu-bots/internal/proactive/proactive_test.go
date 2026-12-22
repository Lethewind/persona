package proactive

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

func TestMatchRulePrecedenceAndWildcard(t *testing.T) {
	bot := store.BotConfig{
		ID:            "oncall",
		DefaultShadow: true,
		Rules: []store.TriggerRule{
			{
				ID:                 "wild-oncall",
				ChatID:             "*",
				ChatNamePattern:    `(?i)oncall`,
				ChatExcludePattern: `(?i)\[solved\]`,
				Mode:               store.ModeTriage,
				Enabled:            true,
				TriggerOnJoin:      true,
			},
			{
				ID:      "exact-confirm",
				ChatID:  "oc_vip",
				Pattern: `(?i)error|500`,
				Mode:    store.ModeConfirm,
				Enabled: true,
			},
		},
	}

	// Exact rule beats wildcard rule.
	m := MatchRule(bot, feishu.ChatInfo{ChatID: "oc_vip", Name: "VIP Oncall"}, "API returned 500 error", false, false)
	if !m.Matched || m.Rule.ID != "exact-confirm" || m.Mode != store.ModeConfirm {
		t.Fatalf("want exact-confirm, got %+v", m)
	}

	// Wildcard matches new dynamic oncall group on join.
	m = MatchRule(bot, feishu.ChatInfo{ChatID: "oc_new", Name: "P1 Oncall #88"}, "", false, true)
	if !m.Matched || m.Rule.ID != "wild-oncall" || m.Mode != store.ModeTriage {
		t.Fatalf("want wild-oncall on join, got %+v", m)
	}

	// Solved group is excluded by ChatExcludePattern.
	m = MatchRule(bot, feishu.ChatInfo{ChatID: "oc_old", Name: "[solved] P1 Oncall #88"}, "", false, true)
	if m.Matched {
		t.Fatalf("expected excluded group not to match, got %+v", m)
	}

	// Default L1 shadow triggers on technical signal, skips small talk.
	m = MatchRule(bot, feishu.ChatInfo{ChatID: "oc_random", Name: "General"}, "收到谢谢", false, false)
	if m.Matched {
		t.Fatalf("chatter should not trigger default shadow: %+v", m)
	}
	m = MatchRule(bot, feishu.ChatInfo{ChatID: "oc_random", Name: "General"}, "线上 prod 接口报 502 timeout 了，request_id=abc", false, false)
	if !m.Matched || m.Mode != store.ModeShadow {
		t.Fatalf("technical signal should trigger L1 shadow, got %+v", m)
	}
}

func TestTriageTrackerAndNoReply(t *testing.T) {
	if !IsNoReply("NO_REPLY") || !IsNoReply("  `NO_REPLY`  ") || IsNoReply("Root cause found") {
		t.Fatal("IsNoReply check failed")
	}

	now := time.Now()
	tr := NewTracker()
	tr.now = func() time.Time { return now }

	// First round relaxed: non-chatter message passes.
	rel, ok := tr.TryStart("b1", "oc_1", "r1", store.ModeTriage, "客户反馈页面打不开了", 180, false)
	if !ok {
		t.Fatal("first round triage should pass")
	}
	// Concurrent second message deduped while in-flight.
	if _, dup := tr.TryStart("b1", "oc_1", "r1", store.ModeTriage, "报错 500", 180, false); dup {
		t.Fatal("in-flight message should be deduplicated")
	}
	rel(true)

	// Within cooldown, follow-up is blocked.
	now = now.Add(60 * time.Second)
	if _, ok := tr.TryStart("b1", "oc_1", "r1", store.ModeTriage, "还是报错 500", 180, false); ok {
		t.Fatal("message within cooldown should be blocked")
	}

	// After cooldown, non-technical follow-up is still blocked; technical signal passes.
	now = now.Add(200 * time.Second)
	if _, ok := tr.TryStart("b1", "oc_1", "r1", store.ModeTriage, "我先去吃饭了", 180, false); ok {
		t.Fatal("non-technical follow-up should be blocked")
	}
	if rel2, ok := tr.TryStart("b1", "oc_1", "r1", store.ModeTriage, "刚又复现了 503 timeout", 180, false); !ok {
		t.Fatal("technical follow-up after cooldown should pass")
	} else {
		rel2(false)
	}
}

func TestSanitizeOutbound(t *testing.T) {
	in := "Found issue in /home/alice/secret.env with api_key=supersecretvalue123 and sk-1234567890abcdefghij"
	out := SanitizeOutbound(in)
	if strings.Contains(out, "/home/alice") || strings.Contains(out, "supersecretvalue123") || strings.Contains(out, "sk-1234567890") {
		t.Fatalf("SanitizeOutbound leaked sensitive content: %q", out)
	}
}
