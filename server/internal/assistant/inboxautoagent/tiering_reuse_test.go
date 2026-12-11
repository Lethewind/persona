package inboxautoagent

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestNormalizeAndResolveTriageResponseTier(t *testing.T) {
	cases := []struct {
		raw  string
		want assistantwire.InboxResponseTier
	}{
		{"notify_only", assistantwire.ResponseTierNotifyOnly},
		{" L0 ", assistantwire.ResponseTierNotifyOnly},
		{"direct_reply", assistantwire.ResponseTierDirectReply},
		{"l1", assistantwire.ResponseTierDirectReply},
		{"agent_eligible", assistantwire.ResponseTierAgentEligible},
		{"L2", assistantwire.ResponseTierAgentEligible},
		{"", ""},
		{"unknown", ""},
	}
	for _, tc := range cases {
		if got := NormalizeResponseTier(tc.raw); got != tc.want {
			t.Errorf("NormalizeResponseTier(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	// Non-action tiers always clear response_tier.
	if got := ResolveTriageResponseTier("fyi", "notify_only", "Chat", "", "20x or 5x?", "", false, false, false); got != "" {
		t.Fatalf("non-action response_tier = %q, want empty", got)
	}

	// Personal quick-status questions remain L0 notify_only.
	for _, msg := range []string{
		"你开的 20x 还是 5x 呀",
		"中午一起吃午饭吗",
		"Are you on the 20x or 5x plan?",
		"Free for a quick call right now?",
	} {
		got := ResolveTriageResponseTier("action", "notify_only", "Alice", "Personal quick question", msg, "Alice: "+msg, false, false, false)
		if got != assistantwire.ResponseTierNotifyOnly {
			t.Errorf("ResolveTriageResponseTier(personal %q) = %q, want notify_only", msg, got)
		}
	}

	// Work/research signals guard against false L0 by upgrading to direct_reply (L1).
	for _, msg := range []string{
		"帮我查一下昨天那个报销规则文档",
		"Can you check why PR #1234 failed CI?",
		"Look at https://example.com/runbook/42",
		"[Image: error_screenshot.png]",
		"Please inspect server/internal/assistant/inbox.go",
		"昨日のデプロイのエラーログを確認してください",
	} {
		got := ResolveTriageResponseTier("action", "notify_only", "Work chat", "", msg, "Colleague: "+msg, false, false, false)
		if got != assistantwire.ResponseTierDirectReply {
			t.Errorf("ResolveTriageResponseTier(work %q) = %q, want direct_reply", msg, got)
		}
	}

	// Doc and moment mentions never stay notify_only.
	if got := ResolveTriageResponseTier("action", "notify_only", "Doc", "", "FYI?", "", true, false, false); got != assistantwire.ResponseTierDirectReply {
		t.Fatalf("doc mention response_tier = %q, want direct_reply", got)
	}
	if got := ResolveTriageResponseTier("action", "notify_only", "Feed", "", "Thoughts?", "", false, false, true); got != assistantwire.ResponseTierDirectReply {
		t.Fatalf("moment mention response_tier = %q, want direct_reply", got)
	}

	// Uncalibrated model omitting response_tier stays "" (backward compatible).
	if got := ResolveTriageResponseTier("action", "", "Title", "Summary", "Hi", "Hi", false, false, false); got != "" {
		t.Fatalf("empty raw response_tier = %q, want empty", got)
	}
}

func TestShouldAutoEscalateAndAutoStartTierBoundaries(t *testing.T) {
	if ShouldAutoEscalate(assistantwire.ResponseTierNotifyOnly, "", false, false) {
		t.Fatal("L0 notify_only should not auto-escalate by default")
	}
	if !ShouldAutoEscalate(assistantwire.ResponseTierNotifyOnly, "first", false, false) {
		t.Fatal("TwinFirst policy must override L0 notify_only")
	}
	if !ShouldAutoEscalate(assistantwire.ResponseTierNotifyOnly, "", true, false) {
		t.Fatal("active handling conversation must keep receiving messages")
	}
	if !ShouldAutoEscalate(assistantwire.ResponseTierNotifyOnly, "", false, true) {
		t.Fatal("scoped manual/recovery move must remain eligible")
	}
	for _, rt := range []assistantwire.InboxResponseTier{"", assistantwire.ResponseTierDirectReply, assistantwire.ResponseTierAgentEligible} {
		if !ShouldAutoEscalate(rt, "", false, false) {
			t.Errorf("response_tier %q should auto-escalate", rt)
		}
	}

	cfg := assistantwire.InboxAgentConfig{Enabled: true, AutoStartAgent: true}
	now := time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC)

	// L0 and L1 never allow auto-start, even with PolicyAutoAgentAuto.
	for _, rt := range []assistantwire.InboxResponseTier{assistantwire.ResponseTierNotifyOnly, assistantwire.ResponseTierDirectReply} {
		if allowed, pause := AllowsAutoStartForTierAt(cfg, PolicyAutoAgentAuto, rt, now, time.UTC); allowed || pause != "" {
			t.Errorf("AllowsAutoStartForTierAt(%q) = (%v, %q), want (false, \"\")", rt, allowed, pause)
		}
		if at, pause := PlanScheduleForTier(cfg, PolicyAutoAgentAuto, rt, "agent", false, false, true, "m1", "", now, time.UTC); at != nil || pause != "" {
			t.Errorf("PlanScheduleForTier(%q) = (%v, %q), want (nil, \"\")", rt, at, pause)
		}
		if allowed, _, _ := PromptAutoStartDelayForTier(cfg, PolicyAutoAgentAuto, rt, now, time.UTC); allowed {
			t.Errorf("PromptAutoStartDelayForTier(%q) advertised auto-start=true, want false", rt)
		}
	}

	// L2 and legacy empty "" allow auto-start under normal policy.
	for _, rt := range []assistantwire.InboxResponseTier{"", assistantwire.ResponseTierAgentEligible} {
		if allowed, _ := AllowsAutoStartForTierAt(cfg, "", rt, now, time.UTC); !allowed {
			t.Errorf("AllowsAutoStartForTierAt(%q) = false, want true", rt)
		}
		if at, _ := PlanScheduleForTier(cfg, "", rt, "agent", false, false, true, "m1", "", now, time.UTC); at == nil {
			t.Errorf("PlanScheduleForTier(%q) = nil, want scheduled time", rt)
		}
		if allowed, _, _ := PromptAutoStartDelayForTier(cfg, "", rt, now, time.UTC); !allowed {
			t.Errorf("PromptAutoStartDelayForTier(%q) = false, want true", rt)
		}
	}

	// TriagedChainKey distinguishes L0 while preserving urgent precedence.
	if got := TriagedChainKey("action", false, assistantwire.ResponseTierNotifyOnly); got != "assistant-inbox_chain.triaged_notify_only" {
		t.Fatalf("TriagedChainKey(L0) = %q", got)
	}
	if got := TriagedChainKey("action", true, assistantwire.ResponseTierNotifyOnly); got != "assistant-inbox_chain.triaged_urgent" {
		t.Fatalf("TriagedChainKey(urgent L0) = %q", got)
	}
	if got := TriagedChainKey("action", false, assistantwire.ResponseTierDirectReply); got != "assistant-inbox_chain.triaged" {
		t.Fatalf("TriagedChainKey(L1) = %q", got)
	}
}

func TestCheckAgentTierAdmissionAndShallowLookupGuard(t *testing.T) {
	// L1 blocks automatic kind="agent" proposals unless an escape hatch applies.
	if err := CheckAgentTierAdmission(assistantwire.ResponseTierDirectReply, "agent", "Inspect code and logs", "", "/repo", false, false, false); err == nil {
		t.Fatal("expected L1 kind=agent to be rejected")
	}
	if err := CheckAgentTierAdmission(assistantwire.ResponseTierNotifyOnly, "agent", "Inspect code and logs", "", "/repo", false, false, false); err == nil {
		t.Fatal("expected L0 kind=agent to be rejected")
	}
	// Escape hatches: reply kind, handback, handoff, existing session continuation, owner instruction.
	if err := CheckAgentTierAdmission(assistantwire.ResponseTierDirectReply, "reply", "Here is the answer", "", "", false, false, false); err != nil {
		t.Fatalf("L1 reply unexpectedly rejected: %v", err)
	}
	if err := CheckAgentTierAdmission(assistantwire.ResponseTierDirectReply, "agent", "Run task", "", "", true, false, false); err != nil {
		t.Fatalf("handback unexpectedly rejected: %v", err)
	}
	if err := CheckAgentTierAdmission(assistantwire.ResponseTierDirectReply, "agent", "Run task", "", "", false, true, false); err != nil {
		t.Fatalf("handoff unexpectedly rejected: %v", err)
	}
	if err := CheckAgentTierAdmission(assistantwire.ResponseTierDirectReply, "agent", "Continue task", "sess-1", "", false, false, false); err != nil {
		t.Fatalf("existing session continuation unexpectedly rejected: %v", err)
	}
	if err := CheckAgentTierAdmission(assistantwire.ResponseTierDirectReply, "agent", "Run task", "", "", false, false, true); err != nil {
		t.Fatalf("owner-instructed L1 agent unexpectedly rejected: %v", err)
	}

	// Shallow lookup-only agent instructions are rejected even under L2 or legacy empty response_tier.
	for _, shallow := range []string{
		"Search the knowledge base and draft a reply about the expense policy",
		"帮我查一下知识库和聊天记录，然后起草回复告诉他结果",
		"ナレッジベースを検索して返信を作成してください",
	} {
		if err := CheckAgentTierAdmission(assistantwire.ResponseTierAgentEligible, "agent", shallow, "", "", false, false, false); err == nil {
			t.Errorf("expected shallow lookup instruction %q to be rejected", shallow)
		}
		if err := CheckAgentTierAdmission("", "agent", shallow, "", "", false, false, false); err == nil {
			t.Errorf("expected legacy shallow lookup instruction %q to be rejected", shallow)
		}
	}

	// Real multi-step / code / log / script / artifact / legacy neutral instructions are accepted.
	for _, deep := range []string{
		"Inspect the request and report the result",
		"查一下报价单",
		"Search the knowledge base for the release checklist, then inspect server logs and generate a CSV report",
		"帮我查一下知识库里的发布规范，再去代码仓库排查报错日志并导出表格",
		"Check codebase for regression and write a patch with unit tests",
	} {
		if err := CheckAgentTierAdmission(assistantwire.ResponseTierAgentEligible, "agent", deep, "", "", false, false, false); err != nil {
			t.Errorf("unexpectedly rejected valid agent instruction %q: %v", deep, err)
		}
	}
}

func TestChatSessionReuseTrackerSelectionAndHealth(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	type mockItem struct {
		id, chatKey, title, summary, recap, doneBy, machine, sid string
		doneAt, updatedAt                                        time.Time
		open, eligible                                           bool
	}
	items := map[string]mockItem{
		"a": {
			id: "a", chatKey: "lark\x00lark:c1", title: "Billing question (item_abc12345)",
			summary: "Asked about quota", recap: "Confirmed 20x limit (todo_deadbeef)",
			doneBy: "replied", machine: "m1", sid: "twin-a",
			doneAt: now.Add(-5 * time.Minute), updatedAt: now.Add(-5 * time.Minute), open: false, eligible: true,
		},
		"old": {
			id: "old", chatKey: "lark\x00lark:c1", title: "Old matter",
			summary: "Too old", recap: "Old recap",
			doneBy: "user", machine: "m1", sid: "twin-old",
			doneAt: now.Add(-35 * time.Minute), updatedAt: now.Add(-35 * time.Minute), open: false, eligible: true,
		},
		"other": {
			id: "other", chatKey: "lark\x00lark:c2", title: "Other chat",
			summary: "Different chat", recap: "Secret from other chat",
			doneBy: "replied", machine: "m1", sid: "twin-other",
			doneAt: now.Add(-2 * time.Minute), updatedAt: now.Add(-2 * time.Minute), open: false, eligible: true,
		},
		"hidden": {
			id: "hidden", chatKey: "lark\x00lark:c1", title: "Hidden",
			summary: "Visibility excluded", recap: "Must not leak",
			doneBy: "replied", machine: "m1", sid: "twin-hidden",
			doneAt: now.Add(-1 * time.Minute), updatedAt: now.Add(-1 * time.Minute), open: false, eligible: false,
		},
	}

	matters := SelectRecentChatMatters(items, "b", "lark\x00lark:c1", now, 20*time.Minute, MaxRecentChatMatters, time.UTC,
		func(m mockItem) (string, string, string, string, string, string, time.Time, bool) {
			return m.id, m.chatKey, m.title, m.summary, m.recap, m.doneBy, m.doneAt, m.eligible
		})
	if len(matters) != 1 || matters[0].Closed != "11:55" || matters[0].Outcome != "replied" {
		t.Fatalf("SelectRecentChatMatters = %+v, want 1 recent eligible same-chat matter", matters)
	}
	if strings.Contains(matters[0].Recap, "todo_deadbeef") {
		t.Fatalf("internal ID leaked into RecentChatMatters recap: %q", matters[0].Recap)
	}

	var tracker ChatSessionReuseTracker
	var brakes HardBrakeQueue
	inspect := func(m mockItem) (string, string, string, string, string, time.Time, bool, bool) {
		return m.id, m.chatKey, m.title, m.machine, m.sid, m.doneAt, m.open, m.eligible
	}

	cand, ok := SelectReusableChatSession(items, "b", "lark\x00lark:c1", "m1", now, 20*time.Minute, MaxSameChatSessionReuses, nil, nil, &tracker, &brakes, inspect)
	if !ok || cand.SourceItemID() != "a" || cand.SessionID() != "twin-a" {
		t.Fatalf("SelectReusableChatSession = (%+v, %v), want item a / twin-a", cand, ok)
	}

	// Reservation prevents a second concurrent adopter from selecting the same session.
	if !tracker.TryReserve("m1", "twin-a", "b") {
		t.Fatal("TryReserve(b) failed")
	}
	if tracker.TryReserve("m1", "twin-a", "c") {
		t.Fatal("TryReserve(c) must fail while b holds reservation")
	}
	if _, ok := SelectReusableChatSession(items, "c", "lark\x00lark:c1", "m1", now, 20*time.Minute, MaxSameChatSessionReuses, nil, nil, &tracker, &brakes, inspect); ok {
		t.Fatal("reserved session must not be selected by another item")
	}
	tracker.ReleaseReserve("m1", "twin-a", "b")

	// Active hard-brake blocks selection.
	brakes.beginBrake("m1", "twin-a")
	if _, ok := SelectReusableChatSession(items, "b", "lark\x00lark:c1", "m1", now, 20*time.Minute, MaxSameChatSessionReuses, nil, nil, &tracker, &brakes, inspect); ok {
		t.Fatal("braking session must not be selected")
	}
	brakes.endBrake("m1", "twin-a")

	// Reuse cap enforces rotation after MaxSameChatSessionReuses.
	for range MaxSameChatSessionReuses {
		tracker.Record("m1", "twin-a", now)
	}
	if _, ok := SelectReusableChatSession(items, "b", "lark\x00lark:c1", "m1", now, 20*time.Minute, MaxSameChatSessionReuses, nil, nil, &tracker, &brakes, inspect); ok {
		t.Fatal("session at reuse cap must rotate to fresh session")
	}

	// Health check: inbox twin sessions have Assistant=true and must be accepted when idle/done!
	healthy := proto.Session{SessionID: "twin-a", Assistant: true, Status: proto.StatusIdle, Origin: "inbox"}
	if !IsHealthyReusableTwinSession(healthy, true, true, false, "inbox", "main-1", "bg-1", 0, true, true) {
		t.Fatal("healthy idle inbox twin session (Assistant=true) must be accepted")
	}
	healthyDone := proto.Session{SessionID: "twin-a", Assistant: true, Status: proto.StatusDone, Origin: "inbox"}
	if !IsHealthyReusableTwinSession(healthyDone, true, true, false, "inbox", "main-1", "bg-1", 0, true, true) {
		t.Fatal("healthy done inbox twin session must be accepted")
	}
	// Reject busy, queued, pending interaction, main/bg, non-inbox origin, hub-queued.
	busy := healthy
	busy.Status = proto.StatusWorking
	if IsHealthyReusableTwinSession(busy, true, true, false, "inbox", "main-1", "bg-1", 0, true, true) {
		t.Fatal("working session must be rejected")
	}
	if IsHealthyReusableTwinSession(healthy, true, true, false, "inbox", "twin-a", "bg-1", 0, true, true) {
		t.Fatal("main session must be rejected")
	}
	if IsHealthyReusableTwinSession(healthy, true, true, false, "inbox", "main-1", "bg-1", 1, true, true) {
		t.Fatal("session with hubQueued > 0 must be rejected")
	}
	if IsHealthyReusableTwinSession(healthy, true, true, false, "inbox", "main-1", "bg-1", 0, true, false) {
		t.Fatal("non-inbox origin must be rejected")
	}

	// Deterministic open-first session lookup.
	openItems := map[string]mockItem{
		"closed": {id: "closed", sid: "twin-a", open: false, updatedAt: now},
		"open":   {id: "open", sid: "twin-a", open: true, updatedAt: now.Add(-time.Minute)},
	}
	gotItem, ok := SelectItemByAgentSession(openItems, "twin-a", func(m mockItem) (string, string, bool, time.Time) {
		return m.id, m.sid, m.open, m.updatedAt
	})
	if !ok || gotItem.id != "open" {
		t.Fatalf("SelectItemByAgentSession = (%+v, %v), want open item", gotItem, ok)
	}
}

func TestRunHardBrakesSkipsTwinOwnedByOpenItem(t *testing.T) {
	var q HardBrakeQueue
	stopped := 0
	rejected := 0
	plan := NewHardBrakeTarget("item-a", "replied", "m1", "twin-a", "", "")
	RunHardBrakes([]HardBrakeTarget{plan}, &q, func() string { return "m1" }, true,
		func(string, string) bool { rejected++; return true },
		func(string, string) (proto.Session, bool, bool) {
			return proto.Session{SessionID: "twin-a", Status: proto.StatusWorking}, true, true
		},
		func(string, string, proto.Session) bool { stopped++; return true },
		func(string, string, string) (bool, bool) { return false, false },
		func(string, string, string, string) bool { return false },
		func(string, string, string, string) {},
		func(string, string) {},
		func(itemID, _, sid string) bool { return itemID == "item-a" && sid == "twin-a" },
	)
	if stopped != 0 || rejected != 0 {
		t.Fatalf("late hard brake touched adopted twin session: stopped=%d rejected=%d", stopped, rejected)
	}
	if q.IsSuppressed("m1", "twin-a", time.Now()) {
		t.Fatal("late hard brake must not suppress adopted twin session")
	}
}
