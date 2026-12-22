package models

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/quotaroute"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

func softBackgroundGuardrailPool() string {
	return `{"id":"example-pool","provider":"example","pool_kind":"metered","launchers":["claude"],
		"guardrail":{"mode":"soft_tiered","level":"pause_background","paused_workloads":["background_routine"],"incomplete":true}}`
}

func TestTaskGuardrailBlockIsSourceBoundAndWorkloadAware(t *testing.T) {
	doc := quotaDoc("claude", "claude", softBackgroundGuardrailPool())
	s, _, _ := quotaRoutingService(t, doc)

	background := WithGuardrailWorkload(context.Background(), quotaroute.WorkloadBackgroundRoutine)
	block := s.TaskGuardrailBlock(background, "server", "claude", "")
	if block == nil || !block.GuardrailBlocked() || !block.QuotaBlocked || block.GuardrailRetryAt().IsZero() {
		t.Fatalf("background block = %+v, want a bounded guardrail refusal", block)
	}
	if block.QuotaNote == "" {
		t.Fatal("the guardrail refusal needs readable text")
	}
	if got := s.TaskGuardrailBlock(context.Background(), "server", "claude", ""); got != nil {
		t.Fatalf("interactive main was soft-blocked: %+v", got)
	}
	if got := s.TaskGuardrailBlock(background, "server", "codex", ""); got != nil {
		t.Fatalf("a launcher outside the bound pool was affected: %+v", got)
	}
}

func TestGuardrailSelectionAppliesInEveryModeAndOrderedPolicy(t *testing.T) {
	doc := quotaDoc("claude", "claude", softBackgroundGuardrailPool())
	for _, mode := range []string{quotaroute.ModeOff, quotaroute.ModeShadow, quotaroute.ModeOn} {
		for _, tier := range []string{"pace", "ordered"} {
			t.Run(mode+"/"+tier, func(t *testing.T) {
				s, _, _ := quotaRoutingService(t, doc)
				setQuotaRoutingMode(s, mode)
				ctx := WithGuardrailWorkload(context.Background(), quotaroute.WorkloadBackgroundRoutine)
				pick, err := s.PickTierCandidate(ctx, tier, TierFacts{Machine: "server"})
				if err != nil {
					t.Fatal(err)
				}
				if len(pick.Checks) == 0 || pick.Checks[0].Launcher != "claude" {
					t.Fatalf("checks = %+v, want the restricted first candidate", pick.Checks)
				}
				if pick.Checks[0].Available || pick.Checks[0].guardrailLevel != quotaroute.GuardrailLevelPauseBackground {
					t.Fatalf("restricted candidate was not marked by its guardrail: %+v", pick.Checks[0])
				}
				if pick.Candidate != 1 || pick.GuardrailBlocked() {
					t.Fatalf("wanted the available second candidate, got %+v", pick)
				}
			})
		}
	}
}

func TestGuardrailStaleDocumentFailsOpen(t *testing.T) {
	readAt := time.Now().Add(-24 * time.Hour)
	raw := json.RawMessage(`{"schema":"quota/1","pools":[` + softBackgroundGuardrailPool() + `]}`)
	old := devices.NewUsageQuotaDocument("claude", "claude", raw, readAt, false)
	s, _, _ := quotaRoutingService(t, old)
	background := WithGuardrailWorkload(context.Background(), quotaroute.WorkloadBackgroundRoutine)
	if got := s.TaskGuardrailBlock(background, "server", "claude", ""); got != nil {
		t.Fatalf("stale guardrail blocked work: %+v", got)
	}
}

func batchGuardrailDoc() devices.UsageQuotaDocument {
	pool := strings.ReplaceAll(softBackgroundGuardrailPool(), "background_routine", "subagent_batch")
	return quotaDoc("claude", "claude", strings.ReplaceAll(pool, "pause_background", "pause_subagent_warn"))
}

func TestResolveLaunchGuardrailAdmission(t *testing.T) {
	batch := batchGuardrailDoc()
	background := quotaDoc("claude", "claude", softBackgroundGuardrailPool())
	for _, tc := range []struct {
		name            string
		req             LaunchResolveReq
		doc             devices.UsageQuotaDocument
		person, allowed bool
	}{
		{name: "task plan", req: LaunchResolveReq{DraftFn: launchadapt.DraftFromTaskPlan}, doc: batch},
		{name: "auto review", req: LaunchResolveReq{DraftFn: launchadapt.DraftFromAutoReview}, doc: background},
		{name: "review is not a batch", req: LaunchResolveReq{DraftFn: launchadapt.DraftFromAutoReview}, doc: batch, allowed: true},
		{name: "dispatch", req: LaunchResolveReq{DraftFn: launchadapt.DraftFromDispatchStart, EntryPoint: "dispatch_start"}, doc: batch},
		{name: "send", req: LaunchResolveReq{DraftFn: launchadapt.DraftFromA2ASend, EntryPoint: "a2a_send"}, doc: batch},
		{name: "start with roles", req: LaunchResolveReq{DraftFn: launchadapt.DraftFromAgentStart, EntryPoint: "agent_start", TaskDispatch: true, DescribePreset: true}, doc: batch},
		{name: "repair", req: LaunchResolveReq{DraftFn: launchadapt.DraftFromLauncherRepair, KeepLegacyDefaults: true}, doc: background},
		{name: "session review", req: LaunchResolveReq{DraftFn: launchadapt.DraftFromSessionReview}, doc: batch},
		{name: "timeout", req: LaunchResolveReq{DraftFn: launchadapt.DraftFromTimeoutContinue}, doc: batch},
		{name: "lark draft", req: LaunchResolveReq{DraftFn: launchadapt.DraftFromLarkStart}, doc: batch, allowed: true},
		{name: "lark card", req: LaunchResolveReq{DraftFn: launchadapt.DraftFromLarkStart, EntryPoint: "agent_start", KeepLegacyDefaults: true}, doc: batch, person: true, allowed: true},
		{name: "explicit entry wins", req: LaunchResolveReq{DraftFn: launchadapt.DraftFromTaskPlan, EntryPoint: " lark_start "}, doc: batch, allowed: true},
		{name: "hard pool", req: LaunchResolveReq{DraftFn: launchadapt.DraftFromDispatchStart}, doc: quotaDoc("claude", "claude", strings.NewReplacer("soft_tiered", "hard_pool", "pause_background", "blocked").Replace(softBackgroundGuardrailPool()))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, _ := quotaRoutingService(t, tc.doc)
			ctx := t.Context()
			if tc.person {
				ctx = WithPersonStart(ctx)
			}
			req := tc.req
			req.Draft = assistantwire.LaunchDraftInput{Machine: "server", Launcher: "claude", Workdir: "/code/app"}
			req.Caller = assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"}
			before := c.HealthRecords(ctx, "", "server")
			wire, pick, err := c.ResolveLaunch(ctx, req)
			if tc.allowed {
				if err != nil || pick.GuardrailBlocked() || wire.LegacyLauncher != "claude" {
					t.Fatalf("expected admission, got %+v, %+v, %v", wire, pick, err)
				}
			} else if err == nil || !pick.GuardrailBlocked() || err.Error() != pick.QuotaNote || pick.QuotaNote == "" || wire.Runtime != "" || HealthBlockedLauncher(err) != "" {
				t.Fatalf("expected a quota refusal, got %+v, %+v, %v", wire, pick, err)
			}
			if after := c.HealthRecords(ctx, "", "server"); !reflect.DeepEqual(before, after) {
				t.Fatalf("launcher health changed: %+v -> %+v", before, after)
			}
			req.Draft.Launcher = "codex"
			if wire, _, err := c.ResolveLaunch(ctx, req); err != nil || wire.LegacyLauncher != "codex" {
				t.Fatalf("unrelated launcher: %+v, %v", wire, err)
			}
		})
	}
}

func TestResolveLaunchGuardrailTierAndContinuation(t *testing.T) {
	c, _, _ := quotaRoutingService(t, batchGuardrailDoc())
	putTierProfilesL3(t, c, "economy", map[string]ModelTier{
		"single":  {Launcher: "claude"},
		"ordered": policyTier(CandidatePolicyOrdered),
		"mixed":   {Candidates: []TierCandidate{{Launcher: "missing"}, {Launcher: "claude"}}},
	}, nil)
	req := LaunchResolveReq{DraftFn: launchadapt.DraftFromTaskPlan, Draft: assistantwire.LaunchDraftInput{Machine: "server", Workdir: "/code/app", Preset: "single"}, Caller: assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"}}
	if _, pick, err := c.ResolveLaunch(t.Context(), req); err == nil || !pick.GuardrailBlocked() || pick.Candidate != 0 || pick.Bypass {
		t.Fatalf("single candidate: %+v, %v", pick, err)
	}
	req.Draft.Preset = "mixed"
	if _, pick, err := c.ResolveLaunch(t.Context(), req); err == nil || !pick.GuardrailBlocked() || pick.Candidate != 1 || pick.Checks[0].Available {
		t.Fatalf("mixed fallback: %+v, %v", pick, err)
	}
	req.Draft.Preset = "ordered"
	req.Keep = &TierKeep{Prev: TaskDispatch{Tier: "ordered", Launcher: "claude", Model: "m0"}}
	wire, pick, err := c.ResolveLaunch(t.Context(), req)
	if err != nil || pick == nil || pick.Candidate != 1 || pick.GuardrailBlocked() || pick.Reason == DispatchKept || wire.LegacyLauncher != "codex" {
		t.Fatalf("continued restricted candidate: %+v, %+v, %v", wire, pick, err)
	}
	wire, pick, err = c.ResolveLaunch(WithPersonStart(t.Context()), req)
	if err != nil || pick == nil || pick.Candidate != 0 || pick.Reason != DispatchKept || wire.LegacyLauncher != "claude" {
		t.Fatalf("interactive continuation: %+v, %+v, %v", wire, pick, err)
	}
}

func TestCheckResolvedTaskQuotaGuardrail(t *testing.T) {
	ctx := t.Context()
	c, _, _ := quotaRoutingService(t, batchGuardrailDoc())
	req := LaunchResolveReq{DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true, Draft: assistantwire.LaunchDraftInput{Machine: "server", Launcher: "claude", Workdir: "/code/app"}, Caller: assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"}}
	wire, blocked, err := c.ResolveTaskPlacement(ctx, req)
	if err != nil || wire.LegacyLauncher != "claude" || !blocked.GuardrailBlocked() {
		t.Fatalf("placement must defer refusal: %+v, %+v, %v", wire, blocked, err)
	}
	for _, original := range []*TierPick{nil, {Bypass: true, Candidate: -1, Name: "review", Args: map[string]any{"preset": true}}} {
		pick := c.CheckResolvedTaskQuota(ctx, wire, original)
		if !pick.GuardrailBlocked() || !pick.QuotaBlocked || pick.guardrailLevel != quotaroute.GuardrailLevelPauseSubagentWarn || pick.guardrailRetry.IsZero() || pick.Args["recovers_at"] != pick.guardrailRetry.UTC().Format(time.RFC3339) || len(pick.Checks) != 1 || !pick.Checks[0].QuotaReset.Equal(pick.guardrailRetry) {
			t.Fatalf("incomplete block: %+v", pick)
		}
		if original != nil && (pick != original || pick.Name != "review" || pick.Args["preset"] != true) {
			t.Fatalf("lost role: %+v", pick)
		}
		if block := c.TaskQuotaBlock(pick.TaskQuotaContext(ctx), "alternate", "claude", ""); !block.GuardrailBlocked() {
			t.Fatalf("lost workload after relocating: %+v", block)
		}
	}
	if got := c.CheckResolvedTaskQuota(WithPersonStart(ctx), wire, nil); got != nil {
		t.Fatalf("person start blocked: %+v", got)
	}
	if got := c.CheckResolvedTaskQuota(WithGuardrailWorkload(ctx, quotaroute.WorkloadBackgroundRoutine), wire, nil); got != nil {
		t.Fatalf("misclassified background start: %+v", got)
	}
}

func TestGuardrailTimeoutResumeAndQueuedLaunch(t *testing.T) {
	c, d, _ := quotaRoutingService(t)
	ctx := t.Context()
	last := proto.Session{Launcher: "claude"}
	wire, err := c.ResolveTimeoutContinue(ctx, "server", "todo", last, nil)
	if err != nil || wire.LegacyLauncher != "claude" {
		t.Fatalf("initial resolution: %+v, %v", wire, err)
	}
	d.docs = []devices.UsageQuotaDocument{batchGuardrailDoc()}
	if block := c.ResolvedGuardrailBlock(WithGuardrailWorkload(ctx, quotaroute.WorkloadSubagentBatch), wire); !block.GuardrailBlocked() {
		t.Fatal("queued resolution bypassed updated guardrail")
	}
	if wire, err := c.ResolveTimeoutContinue(ctx, "server", "todo", last, nil); err == nil || wire.Machine != "" {
		t.Fatalf("resume ignored refusal: %+v, %v", wire, err)
	}
	if wire, err := c.ResolveTimeoutContinue(ctx, "server", "todo", proto.Session{Launcher: "codex"}, nil); err != nil || wire.LegacyLauncher != "codex" {
		t.Fatalf("unrelated resume: %+v, %v", wire, err)
	}
}

func TestGuardrailProfileWarningsWithoutAccounts(t *testing.T) {
	pool := strings.Replace(softBackgroundGuardrailPool(), `"incomplete":true`, `"warning":true,"observed_percent":70.1`, 1)
	c, _, _ := quotaRoutingService(t, quotaDoc("example", "claude", pool))
	ctx := t.Context()
	profiles := []ModelProfileView{{ModelProfile: ModelProfile{Tiers: map[string]ModelTier{"ordered": policyTier(CandidatePolicyOrdered)}}}}
	for _, mode := range []string{quotaroute.ModeOff, quotaroute.ModeShadow, quotaroute.ModeOn} {
		setQuotaRoutingMode(c, mode)
		warnings := c.ProfileWarnings(ctx, "server", nil, time.Now(), profiles)
		raw, err := json.Marshal(warnings)
		if err != nil || string(raw) != `[{"ordered":[{"launcher":"claude","model":"m0","guardrail_level":"pause_background","guardrail_warning":true}]}]` {
			t.Fatalf("%s warnings: %s, %v", mode, raw, err)
		}
		view, err := c.ModelProfileCandidates(ctx, "economy", "server")
		rows := view.Tiers["ordered"]
		if err != nil || len(rows) != 2 || rows[0].GuardrailLevel != quotaroute.GuardrailLevelPauseBackground || !rows[0].GuardrailWarning || rows[1].GuardrailLevel != "" {
			t.Fatalf("%s candidates: %+v, %v", mode, rows, err)
		}
	}
	if warnings := c.ProfileWarnings(ctx, "server", nil, time.Now().Add(24*time.Hour), profiles); warnings != nil {
		t.Fatalf("stale warnings: %+v", warnings)
	}
	if len(c.quotaRouting.guardrailLevels) != 0 {
		t.Fatal("preview recorded a transition")
	}
}
