package codereview

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeModelLookup struct {
	resolutions map[string]launcherResolution // key: machine|launcher
	concrete    map[string]string             // key: machine|launcher
	resolved    map[string]string             // key: machine|launcher|model
	resCalls    map[string]int
}

func (f *fakeModelLookup) ReadStoredLaunchers(context.Context) ([]models.StoredLauncher, error) {
	return nil, nil
}

func (f *fakeModelLookup) ResolveConcreteModelAndEffortOn(_ context.Context, machine string, b assistantwire.ModelBinding, _ bool, _ []models.StoredLauncher) (string, string) {
	launcher := strings.TrimPrefix(b.Provider, "launcher.")
	return f.concrete[machine+"|"+launcher], ""
}

func (f *fakeModelLookup) LauncherModelResolution(_ context.Context, machine, launcher string) (map[string]string, string) {
	if f.resCalls == nil {
		f.resCalls = map[string]int{}
	}
	k := machine + "|" + launcher
	f.resCalls[k]++
	r := f.resolutions[k]
	return r.aliases, r.def
}

func (f *fakeModelLookup) ResolveLauncherModel(_ context.Context, machine, launcher, model string) (string, bool) {
	if v, ok := f.resolved[machine+"|"+launcher+"|"+model]; ok {
		return v, true
	}
	return model, true
}

func TestExpandModelAliasChainAndCycles(t *testing.T) {
	aliases := map[string]string{
		"default": "opus",
		"opus":    "claude-opus-5-5",
		"a":       "b",
		"b":       "a",
		"self":    "self",
		"to_def":  "default",
	}
	if got, ok := expandModelAlias(aliases, "default"); !ok || got != "claude-opus-5-5" {
		t.Fatalf("chained default -> opus -> claude-opus-5-5 = (%q, %v)", got, ok)
	}
	if got, ok := expandModelAlias(aliases, "to_def"); !ok || got != "claude-opus-5-5" {
		t.Fatalf("chained to_def -> default -> opus -> claude-opus-5-5 = (%q, %v)", got, ok)
	}
	if got, ok := expandModelAlias(aliases, "a"); !ok || got != "b" {
		t.Fatalf("cycle a -> b -> a must terminate cleanly, got (%q, %v)", got, ok)
	}
	if got, ok := expandModelAlias(aliases, "self"); ok || got != "" {
		t.Fatalf("self-cycle should return (\"\", false), got (%q, %v)", got, ok)
	}
	if got, ok := expandModelAlias(map[string]string{"default": "default"}, "default"); ok || got != "" {
		t.Fatalf("default self-cycle should return (\"\", false), got (%q, %v)", got, ok)
	}
	if got, ok := expandModelAlias(map[string]string{"x": "default"}, "x"); !ok || got != "" {
		t.Fatalf("alias ending at unresolved default should return (\"\", true), got (%q, %v)", got, ok)
	}
}

func TestSelectAutoReviewWithDefaultCrossMachineAndNegativeCache(t *testing.T) {
	ctx := context.Background()
	resolveCand := func(_ context.Context, target assistantwire.AutoReviewTarget) (assistantwire.ResolvedLaunchWire, models.StartAgent, error) {
		agent := "claude"
		if strings.HasPrefix(target.Launcher, "codex") {
			agent = "codex"
		}
		return assistantwire.ResolvedLaunchWire{LegacyLauncher: target.Launcher, Runtime: agent, Model: target.Model},
			models.StartAgent{Agent: agent}, nil
	}

	t.Run("default alias chain resolves and triggers heterogeneous fallback", func(t *testing.T) {
		lk := &fakeModelLookup{
			resolutions: map[string]launcherResolution{
				"box|claude": {
					aliases: map[string]string{"default": "opus", "opus": "claude-opus-5-5"},
					def:     "default",
				},
				"box|codex": {def: "gpt-5"},
			},
		}
		worker := proto.Session{MachineID: "box", Launcher: "claude", Agent: "claude", Model: "claude-opus-5-5"}
		cands := []assistantwire.AutoReviewTarget{
			{Launcher: "claude", Model: "default", Permission: proto.ModePlan, Configured: true},
			{Launcher: "codex", Model: "default", Permission: proto.ModePlan, Configured: true},
		}
		wID, sel, err := selectAutoReviewWith(ctx, lk, "box", worker, "", cands, resolveCand)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if wID.Model() != "claude-opus-5-5" || sel.Target().Launcher != "codex" || sel.Reviewer().Model() != "gpt-5" || sel.SameModelWarning() {
			t.Fatalf("unexpected selection: worker=%v target=%+v reviewer=%v warn=%v", wID, sel.Target(), sel.Reviewer(), sel.SameModelWarning())
		}
	})

	t.Run("unresolved default falls through to concrete and never persists literal default", func(t *testing.T) {
		lk := &fakeModelLookup{
			resolutions: map[string]launcherResolution{
				"box|claude": {aliases: map[string]string{}, def: "default"},
				"box|codex":  {aliases: map[string]string{}, def: "default"},
			},
			concrete: map[string]string{
				"box|claude": "claude-opus-5-5",
				"box|codex":  "default",
			},
		}
		worker := proto.Session{MachineID: "box", Launcher: "claude", Agent: "claude", Model: "default"}
		cands := []assistantwire.AutoReviewTarget{
			{Launcher: "codex", Model: "default", Permission: proto.ModePlan, Configured: true},
		}
		wID, sel, err := selectAutoReviewWith(ctx, lk, "box", worker, "", cands, resolveCand)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if wID.Model() != "claude-opus-5-5" {
			t.Fatalf("worker model = %q, want claude-opus-5-5 from concrete fallback", wID.Model())
		}
		if sel.Reviewer().Model() != "" || sel.SameModelWarning() {
			t.Fatalf("expected empty codex reviewer model (not default) and warn=false, got reviewer=%v warn=%v", sel.Reviewer(), sel.SameModelWarning())
		}
	})

	t.Run("resolves worker on worker.MachineID with separate cache key from run machine", func(t *testing.T) {
		lk := &fakeModelLookup{
			resolutions: map[string]launcherResolution{
				"worker-box|claude": {aliases: map[string]string{"opus": "claude-opus-5-5"}},
				"review-box|claude": {aliases: map[string]string{"opus": "claude-opus-5-6"}},
			},
		}
		worker := proto.Session{MachineID: "worker-box", Launcher: "claude", Agent: "claude", Model: "opus"}
		cands := []assistantwire.AutoReviewTarget{
			{Launcher: "claude", Model: "opus", Permission: proto.ModePlan, Configured: true},
		}
		wID, sel, err := selectAutoReviewWith(ctx, lk, "review-box", worker, "", cands, resolveCand)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if wID.Model() != "claude-opus-5-5" || sel.Reviewer().Model() != "claude-opus-5-6" || sel.SameModelWarning() {
			t.Fatalf("cross-machine alias isolation failed: worker=%v reviewer=%v warn=%v", wID, sel.Reviewer(), sel.SameModelWarning())
		}
		if lk.resCalls["worker-box|claude"] != 1 || lk.resCalls["review-box|claude"] != 1 {
			t.Fatalf("unexpected resolution call counts: %+v", lk.resCalls)
		}
	})

	t.Run("memoizes unreachable launcher resolution once per SelectAutoReview call", func(t *testing.T) {
		lk := &fakeModelLookup{}
		worker := proto.Session{MachineID: "box", Launcher: "claude", Agent: "claude", Model: "claude-opus-5-5"}
		cands := []assistantwire.AutoReviewTarget{
			{Launcher: "claude", Model: "claude-opus-5-5", Permission: proto.ModePlan, Configured: true},
			{Launcher: "claude", Model: "claude-opus-5-5", Effort: "low", Permission: proto.ModePlan, Configured: true},
			{Launcher: "claude", Model: "", Permission: proto.ModePlan, Configured: true},
		}
		_, sel, err := selectAutoReviewWith(ctx, lk, "box", worker, "", cands, resolveCand)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !sel.SameModelWarning() {
			t.Fatal("expected SameModelWarning=true when all reachable candidates match or are uncertain same-launcher")
		}
		if lk.resCalls["box|claude"] != 1 {
			t.Fatalf("expected unreachable launcher probed once per call, got %d", lk.resCalls["box|claude"])
		}
	})

	t.Run("reconcileActualModelWith sets warning on fallback match and never clears true on empty", func(t *testing.T) {
		lk := &fakeModelLookup{
			resolutions: map[string]launcherResolution{
				"box|claude": {aliases: map[string]string{"opus": "claude-opus-5-5"}},
			},
		}
		m, warn := reconcileActualModelWith(ctx, lk, "box", "claude", "claude-opus-5-5", "claude", "claude-sonnet-4-6", "opus", false)
		if m != "opus" || !warn {
			t.Fatalf("expected warning flipped true on alias match, got (%q, %v)", m, warn)
		}
		m, warn = reconcileActualModelWith(ctx, lk, "box", "claude", "claude-opus-5-5", "claude", "claude-opus-5-5", "", true)
		if m != "claude-opus-5-5" || !warn {
			t.Fatalf("empty actual model must preserve warning=true, got (%q, %v)", m, warn)
		}
		m, warn = reconcileActualModelWith(ctx, lk, "box", "codex", "gpt-5", "claude", "claude-sonnet-4-6", "claude-opus-5-5", false)
		if m != "claude-opus-5-5" || warn {
			t.Fatalf("heterogeneous runtime fallback must stay warn=false, got (%q, %v)", m, warn)
		}
	})
}
