package models

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func seedAgyVariantCatalog(t *testing.T, c *Component, machine, launcher string) {
	t.Helper()
	ctx := WithLauncherPurpose(t.Context(), "assistant")
	c.CacheLauncherModelRows(ctx, machine, launcher, []proto.AgentModel{
		{ID: "gemini-test-neon-low", Name: "Gemini Test Neon (Low)", Efforts: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "low"},
		{ID: "gemini-test-neon-medium", Name: "Gemini Test Neon (Medium)", Efforts: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "medium"},
		{ID: "gemini-test-neon-high", Name: "Gemini Test Neon (High)", Efforts: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "high"},
		{ID: "gemini-test-neon-xhigh", Name: "Gemini Test Neon (Extra High)", Efforts: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "xhigh"},
		{ID: "solo-max", Name: "Solo Max"},
		{ID: "gemini-pro-orchestrator-neon", Name: "Orchestrator Neon"},
	})
}

func TestAgySwitchSpecResolvesFoldedVariantAndSanitizesEffort(t *testing.T) {
	h := newLogicalUnlockHost()
	h.launcherList = []proto.Launcher{
		{Name: "agy", Source: "agy", Agent: "agy", BuiltinCompanion: true, Assistant: true},
	}
	c := New(h)
	ctx := t.Context()
	seedAgyVariantCatalog(t, c, "server", "agy")

	// Cross-engine switch with folded representative model (medium) + explicit effort (xhigh)
	// resolves to the concrete sibling variant and clears the separate effort.
	launcher, spec, err := c.ProjectSwitchSpec(ctx, "server", "agy", proto.ExecutionSpec{
		Model:  "gemini-test-neon-medium",
		Effort: "xhigh",
	})
	if err != nil {
		t.Fatalf("ProjectSwitchSpec(agy, medium+xhigh): %v", err)
	}
	if launcher != "agy" || spec.Model != "gemini-test-neon-xhigh" || spec.Effort != "" {
		t.Fatalf("ProjectSwitchSpec(agy, medium+xhigh) = (%q, %+v), want model=gemini-test-neon-xhigh effort=''", launcher, spec)
	}

	// Carrying Codex-only effort (ultra) onto an agy variant clamps into the catalog's strongest variant (xhigh).
	_, specUltra, err := c.ProjectSwitchSpec(ctx, "server", "agy", proto.ExecutionSpec{
		Model:  "gemini-test-neon-medium",
		Effort: "ultra",
	})
	if err != nil {
		t.Fatalf("ProjectSwitchSpec(agy, medium+ultra): %v", err)
	}
	if specUltra.Model != "gemini-test-neon-xhigh" || specUltra.Effort != "" {
		t.Fatalf("ProjectSwitchSpec(agy, medium+ultra) = %+v, want model=gemini-test-neon-xhigh effort=''", specUltra)
	}

	// Carrying Codex minimal onto agy clamps to low and selects the low variant.
	_, specMin, err := c.ProjectSwitchSpec(ctx, "server", "agy", proto.ExecutionSpec{
		Model:  "gemini-test-neon-medium",
		Effort: "minimal",
	})
	if err != nil {
		t.Fatalf("ProjectSwitchSpec(agy, medium+minimal): %v", err)
	}
	if specMin.Model != "gemini-test-neon-low" || specMin.Effort != "" {
		t.Fatalf("ProjectSwitchSpec(agy, medium+minimal) = %+v, want model=gemini-test-neon-low effort=''", specMin)
	}

	// Carrying none clears effort without altering the selected model.
	_, specNone, err := c.ProjectSwitchSpec(ctx, "server", "agy", proto.ExecutionSpec{
		Model:  "gemini-test-neon-medium",
		Effort: "none",
	})
	if err != nil {
		t.Fatalf("ProjectSwitchSpec(agy, medium+none): %v", err)
	}
	if specNone.Model != "gemini-test-neon-medium" || specNone.Effort != "" {
		t.Fatalf("ProjectSwitchSpec(agy, medium+none) = %+v, want model=gemini-test-neon-medium effort=''", specNone)
	}

	// A lone model whose ID happens to end with -max is NOT rewritten to a nonexistent sibling.
	_, specSolo, err := c.ProjectSwitchSpec(ctx, "server", "agy", proto.ExecutionSpec{
		Model:  "solo-max",
		Effort: "xhigh",
	})
	if err != nil {
		t.Fatalf("ProjectSwitchSpec(agy, solo-max+xhigh): %v", err)
	}
	if specSolo.Model != "solo-max" || specSolo.Effort != "xhigh" {
		t.Fatalf("ProjectSwitchSpec(agy, solo-max+xhigh) = %+v, want unchanged solo-max + xhigh", specSolo)
	}

	// Unknown effort values are preserved for downstream validation refusal.
	if got := SanitizeSwitchEffort("agy", "not-a-level"); got != "not-a-level" {
		t.Fatalf("SanitizeSwitchEffort(agy, not-a-level) = %q, want unchanged", got)
	}
}

func TestFinishModelNormalizesPersistedMisalignedAgyVariantAndExecTurn(t *testing.T) {
	c, _ := newPickTestComponent(t)
	ctx := t.Context()

	params := map[string]any{
		"launcher": "agy",
		"model":    "gemini-test-neon-medium",
		"effort":   "xhigh",
		"exec": proto.ExecTurn{
			Spec:       proto.ExecutionSpec{Runtime: "agy", Channel: proto.NativeChannel("agy"), Model: "gemini-test-neon-medium", Effort: "xhigh"},
			WireModel:  "gemini-test-neon-medium",
			WireEffort: "xhigh",
		},
	}
	b := assistantwire.ModelBinding{
		Provider: LauncherProvider("agy"),
		Model:    "gemini-test-neon-medium",
		Effort:   "xhigh",
	}
	if err := c.FinishModel(ctx, "assistant", params, b); err != nil {
		t.Fatalf("FinishModel: %v", err)
	}
	if got, _ := params["model"].(string); got != "gemini-test-neon-xhigh" {
		t.Fatalf("params[model] = %q, want gemini-test-neon-xhigh", got)
	}
	if got, exists := params["effort"]; exists {
		t.Fatalf("params[effort] = %v, want omitted once folded into variant ID", got)
	}
	turn, ok := params["exec"].(proto.ExecTurn)
	if !ok {
		t.Fatalf("params[exec] missing ExecTurn")
	}
	if turn.WireModel != "gemini-test-neon-xhigh" || turn.WireEffort != "" || turn.Spec.Model != "gemini-test-neon-xhigh" || turn.Spec.Effort != "" {
		t.Fatalf("params[exec] = %+v, want normalized xhigh variant with empty effort", turn)
	}
}

func TestFillRequestedModelAndReconcileFoldedEffortForLegacyAgyMisalignment(t *testing.T) {
	t.Run("resolves legacy misaligned agy model_pick without swallowing real downgrades", func(t *testing.T) {
		// Case 1: Backend actually answered with xhigh -> requested resolves to xhigh (no false mismatch).
		aligned := proto.Session{
			Agent:     "agy",
			Launcher:  "agy",
			Model:     "gemini-test-neon-xhigh",
			Effort:    "medium",
			ModelPick: &proto.ModelPick{Launcher: "agy", Model: "gemini-test-neon-medium", Effort: "xhigh"},
		}
		FillRequestedModel(&aligned)
		ReconcileFoldedEffort(&aligned)
		if aligned.RequestedModel == nil || *aligned.RequestedModel != "gemini-test-neon-xhigh" {
			t.Fatalf("aligned.RequestedModel = %v, want gemini-test-neon-xhigh", aligned.RequestedModel)
		}
		if aligned.Effort != "xhigh" {
			t.Fatalf("aligned.Effort = %q, want xhigh", aligned.Effort)
		}

		// Case 2: Real downgrade to medium -> requested MUST still resolve to xhigh so mismatch warning triggers!
		downgraded := proto.Session{
			Agent:     "agy",
			Launcher:  "agy",
			Model:     "gemini-test-neon-medium",
			Effort:    "medium",
			ModelPick: &proto.ModelPick{Launcher: "agy", Model: "gemini-test-neon-medium", Effort: "xhigh"},
		}
		FillRequestedModel(&downgraded)
		ReconcileFoldedEffort(&downgraded)
		if downgraded.RequestedModel == nil || *downgraded.RequestedModel != "gemini-test-neon-xhigh" {
			t.Fatalf("downgraded.RequestedModel = %v, want gemini-test-neon-xhigh", downgraded.RequestedModel)
		}
		if downgraded.Effort != "medium" {
			t.Fatalf("downgraded.Effort = %q, want medium (must not mask actual downgraded effort)", downgraded.Effort)
		}

		// Case 3: Clean xhigh pick that downgraded to medium -> requested stays xhigh!
		cleanDowngrade := proto.Session{
			Agent:     "agy",
			Launcher:  "agy",
			Model:     "gemini-test-neon-medium",
			Effort:    "medium",
			ModelPick: &proto.ModelPick{Launcher: "agy", Model: "gemini-test-neon-xhigh"},
		}
		FillRequestedModel(&cleanDowngrade)
		if cleanDowngrade.RequestedModel == nil || *cleanDowngrade.RequestedModel != "gemini-test-neon-xhigh" {
			t.Fatalf("cleanDowngrade.RequestedModel = %v, want gemini-test-neon-xhigh", cleanDowngrade.RequestedModel)
		}

		// Case 4: Pre-populated RequestedModel matching legacy misaligned pick is also normalized to xhigh.
		staleReq := "gemini-test-neon-medium"
		fromOldNode := proto.Session{
			Agent:          "agy",
			Launcher:       "agy",
			Model:          "gemini-test-neon-xhigh",
			RequestedModel: &staleReq,
			ModelPick:      &proto.ModelPick{Launcher: "agy", Model: "gemini-test-neon-medium", Effort: "xhigh"},
		}
		FillRequestedModel(&fromOldNode)
		if fromOldNode.RequestedModel == nil || *fromOldNode.RequestedModel != "gemini-test-neon-xhigh" {
			t.Fatalf("fromOldNode.RequestedModel = %v, want gemini-test-neon-xhigh", fromOldNode.RequestedModel)
		}
	})

	t.Run("canonical unsuffixed base pick resolves with pick effort for both match and downgrade", func(t *testing.T) {
		matched := proto.Session{
			Agent:     "claude",
			Model:     "gemini-test-neon-xhigh",
			ModelPick: &proto.ModelPick{Runtime: "claude", Channel: "gw", Model: "gemini-test-neon", Effort: "xhigh"},
		}
		FillRequestedModel(&matched)
		if matched.RequestedModel == nil || *matched.RequestedModel != "gemini-test-neon-xhigh" {
			t.Fatalf("matched.RequestedModel = %v, want gemini-test-neon-xhigh", matched.RequestedModel)
		}

		downgraded := proto.Session{
			Agent:     "claude",
			Model:     "gemini-test-neon-medium",
			ModelPick: &proto.ModelPick{Runtime: "claude", Channel: "gw", Model: "gemini-test-neon", Effort: "xhigh"},
		}
		FillRequestedModel(&downgraded)
		if downgraded.RequestedModel == nil || *downgraded.RequestedModel != "gemini-test-neon-xhigh" {
			t.Fatalf("downgraded.RequestedModel = %v, want gemini-test-neon-xhigh", downgraded.RequestedModel)
		}
	})
}

func TestResolveSegmentModeUpdateAndPickEffortSetRewriteAgyVariant(t *testing.T) {
	c, _ := newPickTestComponent(t)
	ctx := t.Context()
	seedAgyVariantCatalog(t, c, "box-a", "agy")

	// Effort-only session.modes update on an agy segment upgrades model and clears effort.
	effortXHigh := "xhigh"
	gotModel, gotEffort := c.ResolveSegmentModeUpdate(ctx, "box-a", "agy", "agy|runtime:agy", "gemini-test-neon-medium", nil, &effortXHigh)
	if gotModel == nil || *gotModel != "gemini-test-neon-xhigh" {
		t.Fatalf("ResolveSegmentModeUpdate model = %v, want gemini-test-neon-xhigh", gotModel)
	}
	if gotEffort == nil || *gotEffort != "" {
		t.Fatalf("ResolveSegmentModeUpdate effort = %v, want empty string", gotEffort)
	}

	// Non-agy engine keeps effort-only updates untouched.
	claudeModel, claudeEffort := c.ResolveSegmentModeUpdate(ctx, "box-a", "claude", "claude", "claude-opus-5-5", nil, &effortXHigh)
	if claudeModel != nil || claudeEffort == nil || *claudeEffort != "xhigh" {
		t.Fatalf("ResolveSegmentModeUpdate(claude) = (%v, %v), want (nil, xhigh)", claudeModel, claudeEffort)
	}

	// pickEffortSet on an existing agy pick rewrites the variant model instead of leaving medium + xhigh.
	pick := ModelPick{MachineID: "box-a", Launcher: "agy", Model: "gemini-test-neon-medium"}
	if err := c.SetModelPick(ctx, "conv-agy-modes", &pick); err != nil {
		t.Fatalf("SetModelPick: %v", err)
	}
	c.pickEffortSet(ctx, "box-a", "conv-agy-modes", "xhigh")
	updated, ok := c.ModelPickOf(ctx, "box-a", "conv-agy-modes")
	if !ok || updated.Model != "gemini-test-neon-xhigh" || updated.Effort != "" {
		t.Fatalf("after pickEffortSet: %+v ok=%v, want model=gemini-test-neon-xhigh effort=''", updated, ok)
	}
}

func TestStartModelMatchesResolvedAgyVariant(t *testing.T) {
	if !startModelMatches("gemini-test-neon-medium", "xhigh", "gemini-test-neon-xhigh") {
		t.Fatal("startModelMatches should accept resolved sibling variant")
	}
	if startModelMatches("gemini-test-neon-xhigh", "", "gemini-test-neon-medium") {
		t.Fatal("startModelMatches must reject real downgrade from xhigh to medium")
	}
	if startModelMatches("gemini-test-neon-medium", "xhigh", "gemini-test-neon-low") {
		t.Fatal("startModelMatches must reject mismatched effort level")
	}
	if startModelMatches("gemini-test-neon-medium", "xhigh", "gemini-test-carbon-xhigh") {
		t.Fatal("startModelMatches must reject different model family")
	}
}
