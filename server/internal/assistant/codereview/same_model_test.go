package codereview_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestWorkerIdentityFromSession(t *testing.T) {
	reqSonnet := "claude-sonnet-4-6"
	reqSynthetic := "<synthetic>"

	got := codereview.WorkerIdentityFromSession(proto.Session{
		Launcher:       "claude-work",
		Agent:          "claude",
		Model:          "passthrough/anthropic/claude-opus-5-5[1m]",
		RequestedModel: &reqSonnet,
	}, "fallback-model")
	if got.Launcher() != "claude-work" || got.Agent() != "claude" || got.Model() != "passthrough/anthropic/claude-opus-5-5[1m]" {
		t.Fatalf("runtime model must win over RequestedModel/fallback: %+v", got)
	}

	got = codereview.WorkerIdentityFromSession(proto.Session{
		Agent:          "claude",
		Model:          "<synthetic>",
		RequestedModel: &reqSonnet,
	}, "fallback-model")
	if got.Launcher() != "claude" || got.Model() != "claude-sonnet-4-6" {
		t.Fatalf("placeholder model should fall back to RequestedModel: %+v", got)
	}

	got = codereview.WorkerIdentityFromSession(proto.Session{
		Launcher:       "codex",
		Model:          "",
		RequestedModel: &reqSynthetic,
	}, "gpt-5")
	if got.Model() != "gpt-5" {
		t.Fatalf("empty/placeholder models should fall back to fallbackModel: %+v", got)
	}
}

func TestSameModelIdentity(t *testing.T) {
	cases := []struct {
		name     string
		worker   codereview.ModelIdentity
		reviewer codereview.ModelIdentity
		want     bool
	}{
		{"exact", codereview.NewModelIdentity("claude", "claude", "claude-opus-5-5"), codereview.NewModelIdentity("claude", "claude", "claude-opus-5-5"), true},
		{"gateway_prefix_and_1m", codereview.NewModelIdentity("claude-a", "claude", "passthrough/anthropic/claude-opus-5-5[1m]"), codereview.NewModelIdentity("claude-b", "claude", "claude-opus-5-5"), true},
		{"effort_suffix_variants", codereview.NewModelIdentity("agy", "agy", "gemini-4-neon-high"), codereview.NewModelIdentity("agy", "agy", "gemini-4-neon-medium"), true},
		{"gateway_plus_effort_plus_1m", codereview.NewModelIdentity("agy", "agy", "passthrough/google/gemini-4-neon-high[1m]"), codereview.NewModelIdentity("agy", "agy", "gemini-4-neon-low"), true},
		{"case_insensitive", codereview.NewModelIdentity("codex", "codex", "GPT-5"), codereview.NewModelIdentity("codex", "codex", "gpt-5"), true},
		{"different_models", codereview.NewModelIdentity("claude", "claude", "claude-opus-5-5"), codereview.NewModelIdentity("codex", "codex", "gpt-5"), false},
		{"empty_models_same_launcher", codereview.NewModelIdentity("Claude", "claude", ""), codereview.NewModelIdentity("claude", "claude", ""), true},
		{"empty_models_diff_launcher", codereview.NewModelIdentity("claude", "claude", ""), codereview.NewModelIdentity("codex", "codex", ""), false},
		{"empty_models_empty_launcher", codereview.NewModelIdentity("", "", ""), codereview.NewModelIdentity("", "", ""), false},
		{"synthetic_placeholder_empty", codereview.NewModelIdentity("claude", "claude", "<synthetic>"), codereview.NewModelIdentity("claude", "claude", ""), true},
		{"default_same_launcher", codereview.NewModelIdentity("claude", "claude", "default"), codereview.NewModelIdentity("claude", "claude", "DEFAULT"), true},
		{"default_diff_launcher_not_same", codereview.NewModelIdentity("claude", "claude", "default"), codereview.NewModelIdentity("codex", "codex", "default"), false},
		{"one_empty_one_known", codereview.NewModelIdentity("claude", "claude", "claude-opus-5-5"), codereview.NewModelIdentity("claude", "claude", ""), false},
		{"one_default_one_known", codereview.NewModelIdentity("claude", "claude", "claude-opus-5-5"), codereview.NewModelIdentity("claude", "claude", "default"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := codereview.SameModelIdentity(tc.worker, tc.reviewer); got != tc.want {
				t.Fatalf("SameModelIdentity(%v, %v) = %v, want %v", tc.worker, tc.reviewer, got, tc.want)
			}
		})
	}
}

func TestBuildReviewCandidatesAndSelectHeterogeneousReviewer(t *testing.T) {
	// Strict opt-in: nil when neither review.code nor agents.review is set, even if review tier has candidates.
	if got := codereview.BuildReviewCandidates(assistantwire.ModelBinding{}, false, assistantwire.ReviewConfig{}, []models.TierCandidate{{Launcher: "codex", Model: "gpt-5"}}); len(got) != 0 {
		t.Fatalf("expected strict opt-in nil candidates, got %+v", got)
	}

	// Ordering, deduplication, and strict plan enforcement on fallback candidates.
	cands := codereview.BuildReviewCandidates(
		assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-opus-5-5", Effort: "high"},
		true,
		assistantwire.ReviewConfig{Launcher: "claude-alt", Model: "claude-sonnet-4-6", Permission: "bypassPermissions"},
		[]models.TierCandidate{
			{Launcher: "claude", Model: "claude-opus-5-5", Effort: "high", PermissionMode: "bypassPermissions"},
			{Launcher: "codex", Model: "gpt-5", Effort: "medium", PermissionMode: "bypassPermissions"},
		},
	)
	if len(cands) != 3 {
		t.Fatalf("len(cands) = %d, want 3: %+v", len(cands), cands)
	}
	if cands[0].Launcher != "claude" || !cands[0].FromReviewCode || cands[0].Permission != proto.ModePlan {
		t.Fatalf("unexpected primary candidate: %+v", cands[0])
	}
	if cands[1].Launcher != "claude-alt" || cands[1].Permission != proto.ModePlan || cands[1].LegacyPermission {
		t.Fatalf("legacy fallback must enforce strict plan: %+v", cands[1])
	}
	if cands[2].Launcher != "codex" || cands[2].Model != "gpt-5" || cands[2].Permission != proto.ModePlan || cands[2].LegacyPermission {
		t.Fatalf("tier fallback must enforce strict plan: %+v", cands[2])
	}

	ctx := context.Background()
	resolveOK := func(_ context.Context, target assistantwire.AutoReviewTarget) (assistantwire.ResolvedLaunchWire, models.StartAgent, error) {
		agent := "claude"
		if strings.HasPrefix(target.Launcher, "codex") {
			agent = "codex"
		}
		if target.Launcher == "desktop-bad" {
			return assistantwire.ResolvedLaunchWire{LegacyLauncher: models.ClaudeDesktopLauncher, Runtime: "claude"},
				models.StartAgent{Agent: "claude", Source: proto.SourceClaudeDesktop}, nil
		}
		if target.Launcher == "broken" {
			return assistantwire.ResolvedLaunchWire{}, models.StartAgent{}, errors.New("offline")
		}
		return assistantwire.ResolvedLaunchWire{LegacyLauncher: target.Launcher, Runtime: agent, Model: target.Model, Effort: target.Effort},
			models.StartAgent{Agent: agent}, nil
	}
	aliasResolver := func(_ context.Context, _, model string) string {
		if model == "opus" {
			return "claude-opus-5-5"
		}
		return model
	}

	t.Run("switches to first valid read-only heterogeneous fallback skipping invalid and desktop", func(t *testing.T) {
		worker := codereview.NewModelIdentity("claude", "claude", "passthrough/anthropic/claude-opus-5-5[1m]")
		list := []assistantwire.AutoReviewTarget{
			{Launcher: "claude", Model: "opus", Permission: proto.ModePlan, Configured: true},
			{Launcher: "broken", Model: "gpt-5", Permission: proto.ModePlan, Configured: true},
			{Launcher: "desktop-bad", Model: "gpt-5", Permission: proto.ModePlan, Configured: true},
			{Launcher: "claude-2", Model: "claude-opus-5-5", Permission: proto.ModePlan, Configured: true},
			{Launcher: "codex", Model: "gpt-5", Permission: proto.ModePlan, Configured: true},
		}
		sel, err := codereview.SelectHeterogeneousReviewer(ctx, worker, list, resolveOK, aliasResolver)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if sel.Target().Launcher != "codex" || sel.Target().Model != "gpt-5" || sel.SameModelWarning() {
			t.Fatalf("expected heterogeneous switch to codex/gpt-5 without warning, got target=%+v warn=%v", sel.Target(), sel.SameModelWarning())
		}
	})

	t.Run("falls back to primary with sameModelWarning when no heterogeneous candidate exists", func(t *testing.T) {
		worker := codereview.NewModelIdentity("claude", "claude", "claude-opus-5-5")
		list := []assistantwire.AutoReviewTarget{
			{Launcher: "claude", Model: "opus", Permission: proto.ModePlan, Configured: true},
			{Launcher: "desktop-bad", Model: "gpt-5", Permission: proto.ModePlan, Configured: true},
		}
		sel, err := codereview.SelectHeterogeneousReviewer(ctx, worker, list, resolveOK, aliasResolver)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if sel.Target().Launcher != "claude" || !sel.SameModelWarning() || sel.Worker().Model() != "claude-opus-5-5" {
			t.Fatalf("expected primary with SameModelWarning=true, got target=%+v warn=%v worker=%v", sel.Target(), sel.SameModelWarning(), sel.Worker())
		}
	})

	t.Run("prefers different-launcher candidate when same-launcher primary has unresolved model", func(t *testing.T) {
		worker := codereview.NewModelIdentity("claude", "claude", "claude-opus-5-5")
		list := []assistantwire.AutoReviewTarget{
			{Launcher: "claude", Model: "", Permission: proto.ModePlan, Configured: true},
			{Launcher: "codex", Model: "", Permission: proto.ModePlan, Configured: true},
		}
		sel, err := codereview.SelectHeterogeneousReviewer(ctx, worker, list, resolveOK, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if sel.Target().Launcher != "codex" || sel.SameModelWarning() {
			t.Fatalf("expected switch to different-launcher codex without warning, got target=%+v warn=%v", sel.Target(), sel.SameModelWarning())
		}
	})

	t.Run("keeps same-launcher unresolved primary without false warning when no alternative exists", func(t *testing.T) {
		worker := codereview.NewModelIdentity("claude", "claude", "claude-opus-5-5")
		list := []assistantwire.AutoReviewTarget{
			{Launcher: "claude", Model: "", Permission: proto.ModePlan, Configured: true},
		}
		sel, err := codereview.SelectHeterogeneousReviewer(ctx, worker, list, resolveOK, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if sel.Target().Launcher != "claude" || sel.SameModelWarning() {
			t.Fatalf("expected primary claude with SameModelWarning=false, got target=%+v warn=%v", sel.Target(), sel.SameModelWarning())
		}
	})

	t.Run("launcher swap with launcher_default does not borrow stale cand.Model", func(t *testing.T) {
		worker := codereview.NewModelIdentity("claude", "claude", "claude-opus-5-5")
		swapResolve := func(_ context.Context, target assistantwire.AutoReviewTarget) (assistantwire.ResolvedLaunchWire, models.StartAgent, error) {
			return assistantwire.ResolvedLaunchWire{
				LegacyLauncher: "codex",
				Runtime:        "codex",
				Model:          "default",
				Sources:        assistantwire.LaunchSourcesWire{Model: "launcher_default"},
				Notices:        []assistantwire.LaunchNoticeWire{{Kind: assistantwire.LaunchNoticeLauncherSwapped}},
			}, models.StartAgent{Agent: "codex"}, nil
		}
		var gotLauncher, gotModel string
		spyID := func(_ context.Context, launcher, model string) string {
			gotLauncher, gotModel = launcher, model
			if launcher == "codex" && model == "" {
				return "gpt-5"
			}
			return model
		}
		list := []assistantwire.AutoReviewTarget{
			{Launcher: "claude", Model: "claude-opus-5-5", Permission: proto.ModePlan, Configured: true},
		}
		sel, err := codereview.SelectHeterogeneousReviewer(ctx, worker, list, swapResolve, spyID)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if gotLauncher != "codex" || gotModel != "" {
			t.Fatalf("expected identity lookup (codex, \"\"), got (%q, %q)", gotLauncher, gotModel)
		}
		if sel.Reviewer().Launcher() != "codex" || sel.Reviewer().Model() != "gpt-5" || sel.SameModelWarning() {
			t.Fatalf("unexpected swapped selection: reviewer=%v warn=%v", sel.Reviewer(), sel.SameModelWarning())
		}
		effL, effM, _ := codereview.EffectiveLaunchModel(list[0], sel.Resolved())
		if effL != "codex" || effM != "" {
			t.Fatalf("EffectiveLaunchModel = (%q, %q), want (codex, \"\")", effL, effM)
		}
	})

	t.Run("unresolved literal default is never persisted as reviewer model", func(t *testing.T) {
		worker := codereview.NewModelIdentity("claude", "claude", "claude-opus-5-5")
		list := []assistantwire.AutoReviewTarget{
			{Launcher: "codex", Model: "default", Permission: proto.ModePlan, Configured: true},
		}
		sel, err := codereview.SelectHeterogeneousReviewer(ctx, worker, list, resolveOK, aliasResolver)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if sel.Reviewer().Model() != "" {
			t.Fatalf("expected empty reviewer model for unresolved default, got %q", sel.Reviewer().Model())
		}
	})

	t.Run("returns primary error instead of masking with fallback", func(t *testing.T) {
		worker := codereview.NewModelIdentity("codex", "codex", "gpt-5")
		list := []assistantwire.AutoReviewTarget{
			{Launcher: "desktop-bad", Model: "claude-opus-5-5", Permission: proto.ModePlan, Configured: true},
			{Launcher: "codex", Model: "gpt-5", Permission: proto.ModePlan, Configured: true},
		}
		_, err := codereview.SelectHeterogeneousReviewer(ctx, worker, list, resolveOK, aliasResolver)
		if err == nil || codereview.ResolveStartOutcome(err) != assistantwire.AutoReviewOutcomeUnavailable {
			t.Fatalf("expected readonly_unsupported primary error, got %v", err)
		}
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != "readonly_unsupported" {
			t.Fatalf("expected rpc readonly_unsupported, got %v", err)
		}
	})
}

func TestPlanFallbackModelCleanModelIDAndFlightHelper(t *testing.T) {
	if codereview.CleanModelID("default") != "" || codereview.CleanModelID(" DEFAULT ") != "" ||
		codereview.CleanModelID("<synthetic>") != "" || codereview.CleanModelID("gpt-5") != "gpt-5" {
		t.Fatal("unexpected CleanModelID result")
	}
	if got := codereview.PlanFallbackModel(
		&models.TaskDispatch{ActualModel: "claude-opus-5-5", Model: "claude-sonnet-4-6"},
		"gpt-5",
		&assistantwire.ResolvedLaunchWire{Model: "gemini-4"},
	); got != "claude-opus-5-5" {
		t.Fatalf("dispatch ActualModel must win, got %q", got)
	}
	if got := codereview.PlanFallbackModel(
		&models.TaskDispatch{ActualModel: "default", Model: "<synthetic>"},
		"DEFAULT",
		&assistantwire.ResolvedLaunchWire{Model: "default", ActualModel: "gpt-5", Sources: assistantwire.LaunchSourcesWire{Model: "launcher_default"}},
	); got != "gpt-5" {
		t.Fatalf("should skip default/synthetic and pick resolved ActualModel, got %q", got)
	}
	if got := codereview.PlanFallbackModel(nil, "default", &assistantwire.ResolvedLaunchWire{Model: "default"}); got != "" {
		t.Fatalf("all default should return empty, got %q", got)
	}
	ctx := context.Background()
	w := codereview.NewModelIdentity("claude", "claude", "claude-opus-5-5")
	if !codereview.IsSameModelForFlight(ctx, nil, "box", w, "claude", "passthrough/anthropic/claude-opus-5-5[1m]") {
		t.Fatal("expected IsSameModelForFlight true for matching concrete model")
	}
	if codereview.IsSameModelForFlight(ctx, nil, "box", codereview.NewModelIdentity("claude", "claude", "default"), "codex", "default") {
		t.Fatal("expected IsSameModelForFlight false for cross-launcher default")
	}
}

func TestClassifyAutoReviewEndAndPermissionBlock(t *testing.T) {
	if !codereview.IsAutoReviewPermissionBlockError(codereview.WhyBlocked) ||
		!codereview.IsAutoReviewPermissionBlockError(codereview.WhyAutoDegradedStalled) ||
		codereview.IsAutoReviewPermissionBlockError(codereview.WhyTimeout) {
		t.Fatal("unexpected IsAutoReviewPermissionBlockError result")
	}
	st, out, errText, _, _, _ := codereview.ClassifyAutoReviewEnd("", codereview.WhyTimeout, false, "", "", 0, 0, false, nil)
	if st != assistantwire.AutoReviewRunStateFailed || out != assistantwire.AutoReviewOutcomeTimedOut || errText != codereview.WhyTimeout {
		t.Fatalf("timeout classify = (%q, %q, %q)", st, out, errText)
	}
	st, out, errText, _, _, _ = codereview.ClassifyAutoReviewEnd("", "", false, "", "no marker reply", 0, 0, false, nil)
	if st != assistantwire.AutoReviewRunStateFailed || out != assistantwire.AutoReviewOutcomeFailed || errText != codereview.WhyNoMarker {
		t.Fatalf("unmarked classify = (%q, %q, %q)", st, out, errText)
	}
	st, out, errText, findings, cnt, blk := codereview.ClassifyAutoReviewEnd("", "", false, "", "1. P1 bug", 1, 1, true, []string{"/other/repo"})
	if st != assistantwire.AutoReviewRunStateBlocking || out != assistantwire.AutoReviewOutcomeBlocking || errText != "" || cnt != 1 || blk != 1 || !strings.Contains(findings, "other/repo") {
		t.Fatalf("blocking classify = (%q, %q, %q, %q, %d, %d)", st, out, errText, findings, cnt, blk)
	}
}
