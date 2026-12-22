package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launch"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type readonlyPreflightHost struct{ *applyBindingHost }

func (h readonlyPreflightHost) MachineByName(ctx context.Context, name string) (assistantwire.Device, bool) {
	return h.Device(ctx, name)
}

func TestReadonlyCodexUnplacedPreflight(t *testing.T) {
	h := readonlyPreflightHost{newApplyBindingHost(t)}
	h.SetDevices(assistantwire.Device{ID: "box", Online: true})
	if err := h.MemStore().PutSetting(t.Context(), discoveredOptInKey, defaultDiscoveredOptInStore()); err != nil {
		t.Fatal(err)
	}
	c := New(h)
	c.models.Zshrc = map[string][]proto.Launcher{"box": {{Name: "codex", Agent: "codex", ReadonlyUnsupported: true}}}
	in := assistantwire.LaunchDraftInput{Launcher: "codex", ReadonlyWork: true}
	var refusal *rpc.Error
	if err := c.PreflightTaskDraft(t.Context(), LaunchResolveReq{Draft: in, Lang: i18n.En}); !errors.As(err, &refusal) || refusal.Code != "readonly_unsupported" {
		t.Fatalf("unplaced preflight should refuse the known conflict, got %v", err)
	}
}

func TestTaskLaunchModelEffortPreflight(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	c.models.Rows = map[string][]proto.AgentModel{
		"box\x00codex":  {{ID: "example-model", Efforts: []string{"low", "medium"}}},
		"box\x00claude": {{ID: "example-model", Efforts: []string{"low", "medium", "high"}}},
	}
	now := time.Now()
	c.models.RowsAt = map[string]time.Time{"box\x00codex": now, "box\x00claude": now}
	tiers := map[string]ModelTier{
		"review": {Launcher: "codex", Model: "example-model", Effort: "max"},
		"dev":    {Launcher: "claude", Model: "example-model", Effort: "high"},
	}
	profiles := ModelProfiles{Profiles: []ModelProfile{{ID: "economy", Name: "Economy", Tiers: tiers}}}
	if err := h.MemStore().PutSetting(t.Context(), ModelProfilesKey, profiles); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, launcher, preset, effort, inherited string
		refused, wantChannel, wantEffort          string
	}{
		{name: "explicit high", launcher: "codex", effort: "high", refused: "high"},
		{name: "inherits space default max", launcher: "codex", inherited: "max", refused: "max"},
		{name: "inherits profile preset max", preset: "review", refused: "max"},
		{name: "explicit effort overrides profile", preset: "review", effort: "medium", wantChannel: "native:codex", wantEffort: "medium"},
		{name: "Claude Code profile supports high", preset: "dev", wantChannel: "native:claude", wantEffort: "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draft := assistantwire.LaunchDraftInput{Machine: "box", Launcher: tc.launcher, Preset: tc.preset, Effort: tc.effort, ReadonlyWork: true}
			if tc.launcher != "" {
				draft.Model = "example-model"
			}
			resolved, _, err := c.ResolveLaunch(t.Context(), LaunchResolveReq{
				Draft: draft, DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true, FailClosedReadonly: true,
				SpaceDefaults: &assistantwire.LaunchDefaultsInput{Effort: tc.inherited},
			})
			if tc.refused != "" {
				var refusal *assistantwire.LaunchRefusalError
				if !errors.As(err, &refusal) || refusal.Code != assistantwire.LaunchFailEffortUnsupported {
					t.Fatalf("resolved %s/%s with effort %q, error = %v, want refusal", resolved.Channel, resolved.EffectiveModel(), resolved.Effort, err)
				}
				for _, part := range []string{tc.refused, "native:codex", "example-model", "low, medium"} {
					if !strings.Contains(refusal.Message, part) {
						t.Errorf("refusal %q doesn't include %q", refusal.Message, part)
					}
				}
				return
			}
			if err != nil || resolved.Machine != "box" || resolved.Channel != tc.wantChannel ||
				resolved.EffectiveModel() != "example-model" || resolved.WireEffort != tc.wantEffort || resolved.Capability != "readonly" {
				t.Fatalf("read-only launch = %+v, error = %v", resolved, err)
			}
		})
	}
}

func TestTaskTierEffortFallback(t *testing.T) {
	const gateway = "example-gateway"
	const noThinking = "example-no-thinking"
	const codexModel = "example-codex"
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: gateway, Agent: "claude", Source: "persona"})
	if err := h.MemStore().PutSetting(t.Context(), LaunchersManagedKey, []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{
		Name: gateway, Kind: "launcher", Agent: "claude", BaseURL: "https://api.example.com",
		Model: noThinking, Effort: "medium",
		Models: []proto.ProviderModel{{ID: noThinking, NoEffort: true}, {ID: "example-thinking", Efforts: []string{"low"}}},
	}}}); err != nil {
		t.Fatal(err)
	}
	c.models.Rows = map[string][]proto.AgentModel{"box\x00codex": {{ID: codexModel, Efforts: []string{"medium"}}}}
	c.models.RowsAt = map[string]time.Time{"box\x00codex": time.Now()}
	for _, tc := range []struct {
		name, tier, model, effort, secondEffort, explicitEffort string
		wantCandidate                                           int
		wantEffort, wantNote                                    string
	}{
		{name: "dev with launcher default", tier: "dev", model: noThinking, secondEffort: "medium", wantEffort: "none", wantNote: "only runs without thinking"},
		{name: "core with tier default", tier: "core", model: noThinking, effort: "high", secondEffort: "medium", wantEffort: "none", wantNote: "only runs without thinking"},
		{name: "core with saved none", tier: "core", model: noThinking, effort: "none", secondEffort: "medium", wantEffort: "none"},
		{name: "next compatible candidate", tier: "core", model: "example-thinking", effort: "high", secondEffort: "medium", wantCandidate: 1, wantEffort: "medium", wantNote: "after an incompatible thinking level"},
		{name: "all incompatible", tier: "core", model: "example-thinking", effort: "high", secondEffort: "high", wantCandidate: -1},
		{name: "explicit effort keeps its refusal", tier: "core", model: noThinking, secondEffort: "medium", explicitEffort: "high", wantCandidate: -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tier := ModelTier{CandidatePolicy: CandidatePolicyOrdered, Candidates: []TierCandidate{
				{Launcher: gateway, Model: tc.model, Effort: tc.effort},
				{Launcher: "codex", Model: codexModel, Effort: tc.secondEffort},
			}}
			tier.Normalize()
			putRoleLaunchProfile(t, h, map[string]ModelTier{tc.tier: tier})
			req := LaunchResolveReq{Lang: i18n.En, DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true, FailClosedReadonly: true,
				Draft: assistantwire.LaunchDraftInput{Machine: "box", Preset: tc.tier, Effort: tc.explicitEffort, ReadonlyWork: true}}
			wire, pick, err := c.ResolveLaunch(t.Context(), req)
			if tc.wantCandidate < 0 {
				if !IsEffortRefusal(err) {
					t.Fatalf("expected incompatible effort refusal, got %+v, %v", wire, err)
				}
				if tc.name == "all incompatible" && (!strings.Contains(err.Error(), tc.model) || !strings.Contains(err.Error(), codexModel)) {
					t.Fatalf("refusal omitted a candidate: %v", err)
				}
				return
			}
			wantModel := tier.Candidates[tc.wantCandidate].Model
			if err != nil || pick == nil || pick.Candidate != tc.wantCandidate || wire.Effort != tc.wantEffort ||
				wire.EffectiveModel() != wantModel || wire.Capability != "readonly" {
				t.Fatalf("launch = %+v, pick = %+v, error = %v", wire, pick, err)
			}
			if tc.wantEffort == "none" && wire.WireEffort != "" {
				t.Fatalf("no-thinking model received wire effort %q", wire.WireEffort)
			}
			if tc.wantNote != "" {
				var receipt strings.Builder
				pick.Dispatch().WriteReceiptNotes(&receipt, tc.tier)
				if !strings.Contains(receipt.String(), tc.wantNote) || !strings.Contains(receipt.String(), wantModel) {
					t.Fatalf("receipt = %q", receipt.String())
				}
			}
			if tc.model == noThinking {
				view, _, err := c.ActiveModelProfileResolved(t.Context())
				if err != nil || view == nil || view.Tiers[tc.tier].Effort != "none" {
					t.Fatalf("snapshot = %+v, error = %v", view, err)
				}
			}
		})
	}
}

func TestDispatchEffortPreflightReadsTargetCatalog(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	putRoleLaunchProfile(t, h, map[string]ModelTier{"dev": {Launcher: "claude", Model: "preset-model"}})
	h.HandleCalls(func(_ context.Context, machine, method string, params any) (any, error) {
		switch method {
		case assistantwire.DeviceLaunchersList:
			return map[string]any{"launchers": c.models.Zshrc[machine]}, nil
		case assistantwire.DeviceLaunchersModels:
			if machine != "box" || params.(map[string]any)["name"] != "codex" {
				t.Errorf("model catalog requested on %s with %v", machine, params)
			}
			return proto.LauncherModels{Agent: "codex", Models: []proto.AgentModel{
				{ID: "example-model", Efforts: []string{"low", "medium"}},
			}}, nil
		default:
			return nil, assistantwire.ErrNoDevice
		}
	})
	req := LaunchResolveReq{
		Draft:   assistantwire.LaunchDraftInput{Machine: "box", Runtime: "codex", Channel: "native:codex", Model: "example-model"},
		DraftFn: launchadapt.DraftFromDispatchStart, RequireCompatibleEffort: true,
		SpaceDefaults: &assistantwire.LaunchDefaultsInput{Effort: "max"},
	}
	if _, _, err := c.ResolveLaunch(t.Context(), req); !IsEffortRefusal(err) {
		t.Fatalf("dispatch preflight = %v, want refusal with the target launcher catalog", err)
	}
	req.SpaceDefaults.Effort = "medium"
	resolved, pick, err := c.ResolveLaunch(t.Context(), req)
	if err != nil || pick == nil || !pick.Bypass || resolved.Preset != "dev" ||
		resolved.Channel != "native:codex" || resolved.EffectiveModel() != "example-model" || resolved.WireEffort != "medium" {
		t.Fatalf("dispatch lost the role or explicit channel after loading the catalog: %+v, pick %+v, error %v", resolved, pick, err)
	}
}

func TestUnplacedTaskEffortPreflightChecksOtherComputers(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	putRoleLaunchProfile(t, h, map[string]ModelTier{"dev": {Launcher: "codex", Model: "example-model"}})
	h.SetDevices(assistantwire.Device{ID: "box", Online: true}, assistantwire.Device{ID: "other", Online: true})
	c.models.Zshrc["other"] = c.models.Zshrc["box"]
	c.models.Rows = map[string][]proto.AgentModel{
		"box\x00codex":   {{ID: "example-model", Efforts: []string{"low", "medium"}}},
		"other\x00codex": {{ID: "example-model", Efforts: []string{"medium", "max"}}},
	}
	now := time.Now()
	c.models.RowsAt = map[string]time.Time{"box\x00codex": now, "other\x00codex": now}
	req := LaunchResolveReq{
		Draft:         assistantwire.LaunchDraftInput{Launcher: "codex", Model: "example-model"},
		SpaceDefaults: &assistantwire.LaunchDefaultsInput{Effort: "max"},
	}
	if err := c.PreflightTaskDraft(t.Context(), req); err != nil {
		t.Fatalf("preflight refused with another compatible computer: %v", err)
	}
	c.models.Rows["other\x00codex"] = c.models.Rows["box\x00codex"]
	if err := c.PreflightTaskDraft(t.Context(), req); !IsEffortRefusal(err) {
		t.Fatalf("preflight = %v, want refusal when every computer rules out the inherited effort", err)
	}
}

func TestReadonlyCodexLauncherPreflight(t *testing.T) {
	d := testDecl()
	native := proto.NativeChannel("codex")
	d.Channels[native] = proto.ChannelSupply{Name: native, Kind: proto.ChannelNative, Runtime: "codex"}
	d.Aliases = append(d.Aliases, ExecAlias{Name: "codex", Spec: proto.ExecutionSpec{Runtime: "codex", Channel: native}})
	machine := d.Machines["m1"]
	machine.Channels = append(machine.Channels, native)
	d.Machines["m1"] = machine
	d.readonlyUnsupported = map[string][]string{"m1": {"gw-codex"}}
	facts := d.factsSnapshot("")
	facts.ModelDefaults = assistantwire.LaunchDefaultsInput{Launcher: "gw-codex"}
	facts.Caller = assistantwire.LaunchCallerInput{Ceiling: "full"}
	in := assistantwire.LaunchResolveInput{Draft: assistantwire.LaunchDraftInput{Machine: "m1", Launcher: "gw-codex", ReadonlyWork: true}, Facts: facts}
	_, fail := kitoutcome.Unpack(launchadapt.ResolveDraft(launchadapt.DraftFromTaskPlan, in))
	err := formatLaunchFailure(fail, i18n.En, in.Draft.Launcher, "", &d, assistantwire.LaunchFailureContext{})
	var refusal *rpc.Error
	if !errors.As(err, &refusal) || refusal.Code != "readonly_unsupported" || !strings.HasSuffix(refusal.Message, "launchers: codex") || !strings.Contains(refusal.Message, "options for gw-codex") {
		t.Fatalf("unexpected preflight refusal: %v", err)
	}
	in.Draft.Launcher = ""
	wire, fail := kitoutcome.Unpack(launchadapt.ResolveDraft(launchadapt.DraftFromTaskPlan, in))
	if fail != nil || wire.LegacyLauncher != "codex" {
		t.Fatalf("read-only default selected %+v, %v", wire, fail)
	}
	in.Draft.Launcher, in.Draft.ReadonlyWork = "gw-codex", false
	wire, fail = kitoutcome.Unpack(launchadapt.ResolveDraft(launchadapt.DraftFromTaskPlan, in))
	if fail != nil || wire.LegacyLauncher != "gw-codex" {
		t.Fatalf("writable request selected %+v, %v", wire, fail)
	}
}

// A runtime's own agy launcher starts on that runtime, which holds plan, so a read-only A2A or dispatch start may use it
// (#24499). A pane or PATH launcher, a Persona entry without a managed provider, and a shell definition that shadows the
// runtime's launcher do not count.
func TestRuntimeRunsAgyLauncher(t *testing.T) {
	acp := proto.LauncherEnvelope{Name: "agy", Agent: "agy", Source: "antigravity"}
	for _, tc := range []struct {
		name string
		list []proto.LauncherEnvelope
		want bool
	}{
		{"the runtime's own", []proto.LauncherEnvelope{acp}, true},
		{"PATH wrapper", []proto.LauncherEnvelope{{Name: "agy", Agent: "agy", Source: "path"}}, false},
		{"login shell", []proto.LauncherEnvelope{{Name: "agy", Agent: "agy", Source: "zshrc"}}, false},
		{"Persona entry without a managed provider", []proto.LauncherEnvelope{{Name: "agy", Agent: "agy", Source: "persona"}}, false},
		{"a runtime launcher of another kind", []proto.LauncherEnvelope{{Name: "agy", Agent: "codex", Source: "dsh"}}, false},
		{"shadowed by a shell definition", []proto.LauncherEnvelope{acp, {Name: "agy", Agent: "agy", Source: "shell"}}, false},
		{"another name", []proto.LauncherEnvelope{{Name: "agy-2", Agent: "agy", Source: "antigravity"}}, false},
	} {
		if got := runtimeRuns(tc.list, "agy") && !shellLauncherShadows(tc.list, "agy"); got != tc.want {
			t.Errorf("%s: runtime runs it = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestFormatLaunchFailureRefusalHelper(t *testing.T) {
	var offers []launch.ModelOffer
	for i := 1; i <= 11; i++ {
		id := domaintest.Ok(t, launch.ParseModelID("synth-model-"+strconv.Itoa(i)))
		b := launch.NewModelOfferBuilder(id).WithEfforts(
			launch.NewEffortList([]launch.Effort{launch.EffortLow(), launch.EffortHigh()}),
			opt.None[launch.Effort](),
		)
		if i == 2 {
			b = b.WithWire(launch.EdgeTierBridgedExperimental(), opt.None[launch.ModelID](), launch.EffortWireCLIFlag())
		}
		offers = append(offers, domaintest.Ok(t, b.Build()))
	}
	alt := launch.NewExecAlternative(
		domaintest.Ok(t, launch.ParseRuntimeName("codex")),
		domaintest.Ok(t, launch.ParseChannelName("gw-alt")),
		launch.EdgeTierBridgedExperimental(),
	)
	cands := domaintest.Ok(t, launch.NewModelCandidatesBuilder(launch.CatalogStateKnown(), launch.ModelPolicyFixed()).
		WithOffers(launch.NewModelOfferList(offers)).
		WithAlternatives(launch.NewExecAlternativeList([]launch.ExecAlternative{alt})).
		Build())

	_, notFound := kitoutcome.Unpack(launch.MatchModel(domaintest.Ok(t, launch.ParseModelQuery("nonexistent-model")), opt.None[launch.Effort](), cands))
	if notFound == nil {
		t.Fatal("expected model_not_found failure")
	}
	zhErr := FormatLaunchFailure(notFound, i18n.ZhHans).Error()
	for _, want := range []string{"nonexistent-model", "synth-model-1 (low/high)", "synth-model-2 (low/high; 兼容桥（实验）)", "还有 3 个，用 a2a_sessions 查", "codex / gw-alt (兼容桥（实验）)"} {
		if !strings.Contains(zhErr, want) {
			t.Errorf("zh refusal missing %q:\n%s", want, zhErr)
		}
	}
	if strings.Contains(zhErr, "synth-model-9") {
		t.Errorf("zh refusal exceeded 8-model cap:\n%s", zhErr)
	}

	enErr := FormatLaunchFailure(notFound, i18n.En).Error()
	if !strings.Contains(enErr, "3 more (check with a2a_sessions)") || !strings.Contains(enErr, "compatibility bridge (experimental)") {
		t.Errorf("en refusal = %q", enErr)
	}

	_, ambigPrefix := kitoutcome.Unpack(launch.MatchModel(domaintest.Ok(t, launch.ParseModelQuery("synth-model")), opt.None[launch.Effort](), cands))
	if ambigPrefix == nil {
		t.Fatal("expected model_ambiguous for prefix synth-model")
	}
	ambigErr := FormatLaunchFailure(ambigPrefix, i18n.ZhHans).Error()
	if !strings.Contains(ambigErr, "对应多个模型") || !strings.Contains(ambigErr, "还有 3 个，用 a2a_sessions 查") {
		t.Errorf("ambiguous refusal = %q", ambigErr)
	}
}

type roleLaunchTestHost struct {
	tierAliasHost
	settings SettingsView
}

func (h *roleLaunchTestHost) Settings(context.Context) SettingsView { return h.settings }

func (*roleLaunchTestHost) GatewayPool(context.Context, string) (GatewayQuotaPool, bool) {
	return GatewayQuotaPool{}, false
}

func newRoleLaunchComponent(t *testing.T, extra ...proto.Launcher) (*Component, *roleLaunchTestHost) {
	t.Helper()
	h := &roleLaunchTestHost{
		tierAliasHost: tierAliasHost{newApplyBindingHost(t)},
		settings:      NewSettingsView("box", "main", "box", "claude", "", nil, true),
	}
	launchers := append([]proto.Launcher{
		{Name: "claude", Agent: "claude", Source: "zshrc"},
		{Name: "codex", Agent: "codex", Source: "zshrc"},
	}, extra...)
	h.SetHello(assistantwire.Hello{Locale: string(i18n.En)})
	h.SetDevices(assistantwire.Device{ID: "box", Name: "box", Online: true, Reachable: true})
	h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method == assistantwire.DeviceLaunchersList {
			return map[string]any{"launchers": launchers}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})
	if err := h.MemStore().PutSetting(t.Context(), ModelProfileStateKey, ModelProfileState{Active: "economy"}); err != nil {
		t.Fatal(err)
	}
	c := New(h)
	c.discoveredAllowAll = true
	c.models.Zshrc = map[string][]proto.Launcher{"box": launchers}
	return c, h
}

func TestResolveLaunchCollaborationRoleFallback(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	ctx := t.Context()
	if err := c.SaveModelRecord(ctx, "agent.new", 0, assistantwire.ModelBinding{
		Provider: "launcher.claude", Model: "legacy-model", PermissionMode: "plan",
	}); err != nil {
		t.Fatal(err)
	}
	tiers := map[string]ModelTier{
		"dev":    {Launcher: "claude", Model: "development-model", DisplayName: "Development", Prompt: "Verify the result."},
		"review": {Launcher: "codex", Model: "review-model", DisplayName: "Review"},
	}
	if err := h.MemStore().PutSetting(ctx, ModelProfilesKey, ModelProfiles{Profiles: []ModelProfile{{ID: "economy", Name: "Economy", Tiers: tiers}}}); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name            string
		draft           assistantwire.LaunchDraftInput
		space           *assistantwire.LaunchDefaultsInput
		preset, display string
		launcher, model string
	}{
		{name: "implicit dev", preset: "dev", display: "Development", launcher: "claude", model: "development-model"},
		{name: "explicit model on implicit role", draft: assistantwire.LaunchDraftInput{Model: "chosen-model"}, preset: "dev", display: "Development", launcher: "claude", model: "chosen-model"},
		{name: "explicit preset", draft: assistantwire.LaunchDraftInput{Preset: "review"}, preset: "review", display: "Review", launcher: "codex", model: "review-model"},
		{name: "explicit launcher", draft: assistantwire.LaunchDraftInput{Launcher: "codex"}, preset: "dev", display: "Development", launcher: "codex"},
		{name: "launcher bypasses named preset", draft: assistantwire.LaunchDraftInput{Preset: "dev", Launcher: "codex"}, preset: "dev", display: "Development", launcher: "codex"},
		{name: "explicit runtime", draft: assistantwire.LaunchDraftInput{Runtime: "codex"}, preset: "dev", display: "Development", launcher: "codex"},
		{name: "runtime bypasses a different preset", draft: assistantwire.LaunchDraftInput{Preset: "dev", Runtime: "codex"}, preset: "dev", display: "Development", launcher: "codex"},
		{name: "explicit channel", draft: assistantwire.LaunchDraftInput{Channel: proto.NativeChannel("codex")}, preset: "dev", display: "Development", launcher: "codex"},
		{name: "channel bypasses a different preset", draft: assistantwire.LaunchDraftInput{Preset: "dev", Channel: proto.NativeChannel("codex")}, preset: "dev", display: "Development", launcher: "codex"},
		{name: "space launcher", space: &assistantwire.LaunchDefaultsInput{Launcher: "codex"}, preset: "dev", display: "Development", launcher: "codex"},
		{name: "space runtime", space: &assistantwire.LaunchDefaultsInput{Runtime: "codex"}, preset: "dev", display: "Development", launcher: "codex"},
		{name: "space channel", space: &assistantwire.LaunchDefaultsInput{Channel: proto.NativeChannel("codex")}, preset: "dev", display: "Development", launcher: "codex"},
		{name: "explicit preset before space launcher", draft: assistantwire.LaunchDraftInput{Preset: "dev"}, space: &assistantwire.LaunchDefaultsInput{Launcher: "codex"}, preset: "dev", display: "Development", launcher: "claude", model: "development-model"},
	} {
		t.Run(test.name, func(t *testing.T) {
			draft := test.draft
			draft.Machine, draft.Workdir = "box", "/code/app"
			got, pick, err := c.ResolveLaunch(ctx, LaunchResolveReq{
				Draft: draft, DraftFn: launchadapt.DraftFromTaskPlan, SpaceDefaults: test.space,
			})
			requested := cmp.Or(draft.Preset, test.preset)
			if err != nil || got.Preset != test.preset || got.RequestedPreset != requested || got.PresetDisplayName != test.display ||
				got.LegacyLauncher != test.launcher || got.EffectiveModel() != test.model || got.ConfiguredLegacyMode() == "plan" || (pick != nil) != (test.preset != "") {
				t.Fatalf("resolved %s: %+v, pick %+v, error %v", test.name, got, pick, err)
			}
			if test.preset == "dev" && test.launcher == "codex" && (!pick.Bypass || pick.Tier.Prompt != "Verify the result." || pick.TaskDispatch(nil, false).Tier != "dev") {
				t.Fatalf("execution override lost the role: %+v", pick)
			}
		})
	}
	manual := LaunchResolveReq{Draft: assistantwire.LaunchDraftInput{Machine: "box", Workdir: "/code/app"}}
	r, pick, err := c.ResolveLaunch(WithPersonStart(ctx), manual)
	if err != nil || pick != nil || r.Preset != "" || r.LegacyLauncher != "claude" || r.EffectiveModel() != "legacy-model" || r.ConfiguredLegacyMode() != "plan" {
		t.Fatalf("manual New Agent did not use its own binding: %+v, %+v, %v", r, pick, err)
	}
	h.settings.collaborationRoles = false
	r, pick, err = c.ResolveLaunch(ctx, manual)
	if err != nil || pick != nil || r.Preset != "" || r.LegacyLauncher != "claude" || r.EffectiveModel() != "legacy-model" || r.ConfiguredLegacyMode() != "plan" {
		t.Fatalf("Labs off did not use the legacy binding: %+v, %+v, %v", r, pick, err)
	}
}

func TestResolveLaunchDefaultRolePicksAvailableCandidate(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	ctx := t.Context()
	profile := ModelProfile{ID: "economy", Name: "Economy", DefaultRole: "review", Tiers: map[string]ModelTier{
		"dev": {Launcher: "claude", Model: "development-model"},
		"review": {Launcher: "missing", DisplayName: "Review", CandidatePolicy: CandidatePolicyOrdered,
			Candidates: []TierCandidate{{Launcher: "missing"}, {Launcher: "codex", Model: "review-model"}}},
	}}
	if err := h.MemStore().PutSetting(ctx, ModelProfilesKey, ModelProfiles{Profiles: []ModelProfile{profile}}); err != nil {
		t.Fatal(err)
	}

	draft := assistantwire.LaunchDraftInput{Machine: "box", Workdir: "/code/app"}
	resolved, pick, err := c.ResolveLaunch(ctx, LaunchResolveReq{Draft: draft, DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true})
	if err != nil || pick == nil || pick.Candidate != 1 || pick.Reason != TierReasonUnavailable || resolved.Preset != "review" || resolved.LegacyLauncher != "codex" {
		t.Fatalf("default role did not advance to the available candidate: %+v, %+v, %v", resolved, pick, err)
	}
	role := profile.Tiers["review"]
	role.Candidates = nil
	profile.Tiers["review"] = role
	if err := h.MemStore().PutSetting(ctx, ModelProfilesKey, ModelProfiles{Profiles: []ModelProfile{profile}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.ResolveLaunch(ctx, LaunchResolveReq{Draft: draft, DraftFn: launchadapt.DraftFromTaskPlan}); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("an unavailable sole candidate must not escape to the legacy binding: %v", err)
	}
}
func putRoleLaunchProfile(t *testing.T, h *roleLaunchTestHost, tiers map[string]ModelTier) {
	t.Helper()
	if err := h.MemStore().PutSetting(t.Context(), ModelProfilesKey, ModelProfiles{
		Profiles: []ModelProfile{{ID: "economy", Name: "Economy", Tiers: tiers}},
	}); err != nil {
		t.Fatal(err)
	}
}

// One candidate starts exactly as a tier did before candidates: the same launcher, model, effort, speed and permission
// mode, nothing read of the computer, and the reason "only".
func TestSingleCandidateTierStartsAsBefore(t *testing.T) {
	tier := ModelTier{Launcher: "absent", Model: "m-one", Effort: "high", Speed: "fast", PermissionMode: "plan", Description: "Dev"}
	c, h := newRoleLaunchComponent(t)
	h.settings.collaborationRoles = false
	putRoleLaunchProfile(t, h, map[string]ModelTier{"dev": tier})
	req := LaunchResolveReq{
		Draft: assistantwire.LaunchDraftInput{Machine: "box", Preset: "dev"}, DraftFn: launchadapt.DraftFromAgentStart,
		SkipModelDefaults: true, AllowUnlistedMachine: true, SkipPresenceCheck: true,
		Caller: assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}
	r, pick, err := c.ResolveLaunch(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	params := map[string]any{}
	c.ApplyResolvedToParams(t.Context(), r, params)
	for key, want := range map[string]string{"launcher": "absent", "model": "m-one", "effort": "high", "speed": "fast", "permission_mode": "plan"} {
		if got, _ := params[key].(string); got != want {
			t.Fatalf("%s = %q, want %q", key, got, want)
		}
	}
	if _, ok := params["tier"]; ok {
		t.Fatal("tier leaked to the node")
	}
	if pick == nil || pick.Reason != TierReasonOnly || pick.Of != 1 || pick.Candidate != 0 {
		t.Fatalf("pick: %+v", pick)
	}
	d := pick.Dispatch()
	if d.Tier != "dev" || d.Launcher != "absent" || d.Model != "m-one" || d.Reason != "only" || d.Of != 1 || d.Args != nil {
		t.Fatalf("dispatch: %+v", d)
	}
	req.Draft.Launcher, req.SkipModelDefaults = "claude", false
	if _, pick, err := c.ResolveLaunch(t.Context(), req); err != nil || pick != nil {
		t.Fatalf("own launcher: %v %+v", err, pick)
	}
}

// Several candidates: one this computer lacks or whose health check failed is passed over, the first usable one in
// order is taken, and with none usable the first; nothing outside the list is ever chosen.
func TestTierCandidatesFilterInOrder(t *testing.T) {
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "fast", Agent: "claude", Source: "zshrc", Model: "m-fast"})
	h.settings.collaborationRoles = false
	putRoleLaunchProfile(t, h, map[string]ModelTier{
		"dev":  {Launcher: "missing", Candidates: []TierCandidate{{Launcher: "missing", Model: "m0"}, {Launcher: "fast", Model: "m1"}, {Launcher: "claude", Model: "m2"}}},
		"none": {Launcher: "gone", Candidates: []TierCandidate{{Launcher: "gone", Model: "g0"}, {Launcher: "away", Model: "g1"}}},
	})
	ctx := context.Background()
	pick, err := c.PickTierCandidate(ctx, "dev", TierFacts{Machine: "box"})
	if err != nil {
		t.Fatal(err)
	}
	if pick.Candidate != 1 || pick.Tier.Launcher != "fast" || pick.Tier.Model != "m1" || pick.Of != 3 || pick.Reason != TierReasonUnavailable ||
		len(pick.Checks) != 3 || pick.Checks[0].Available || !pick.Checks[1].Available || !pick.Checks[2].Available {
		t.Fatalf("pick: %+v", pick)
	}
	if d := pick.Dispatch(); d.Candidate != 1 || d.Of != 3 || d.Reason != "unavailable" || !slices.Equal(d.Args["passed_over"].([]string), []string{"missing"}) {
		t.Fatalf("dispatch: %+v", d)
	}
	// A failed health check passes fast over too.
	c.RecordStartFailure(ctx, "box", "fast", &rpc.Error{Code: proto.CodeLauncherMissing, Message: "command not found: fast"})
	if pick, _ = c.PickTierCandidate(ctx, "dev", TierFacts{Machine: "box"}); pick.Candidate != 2 || pick.Tier.Launcher != "claude" {
		t.Fatalf("an unhealthy candidate was taken: %+v", pick)
	}
	// None usable: the first, for the start's own refusal to say why.
	if pick, _ = c.PickTierCandidate(ctx, "none", TierFacts{Machine: "box"}); pick.Candidate != 0 || pick.Tier.Launcher != "gone" || pick.Reason != TierReasonFirst {
		t.Fatalf("none usable: %+v", pick)
	}
	// The ranker (#14701) may take another usable one, never an unusable or unlisted one.
	c.tierRank = func(_ context.Context, in TierRankInput) (int, string, bool) { return 0, "score", true }
	if pick, _ = c.PickTierCandidate(ctx, "dev", TierFacts{Machine: "box"}); pick.Candidate != 2 {
		t.Fatalf("the ranker took an unusable candidate: %+v", pick)
	}
	c.tierRank = func(_ context.Context, in TierRankInput) (int, string, bool) { return 2, "score", true }
	c.RecordStartSuccess(ctx, "box", "fast")
	if pick, _ = c.PickTierCandidate(ctx, "dev", TierFacts{Machine: "box"}); pick.Candidate != 2 || pick.Reason != "score" {
		t.Fatalf("the ranker's pick: %+v", pick)
	}
	c.tierRank = nil
	_, tiers := c.PickerTiers(ctx, "box", []assistantwire.ConfiguredLauncher{{Launcher: proto.Launcher{Name: "claude"}}, {Launcher: proto.Launcher{Name: "fast"}}})
	if len(tiers) != 1 || tiers[0].Name != "dev" || tiers[0].Launcher != "fast" || tiers[0].Candidate != 1 || tiers[0].Candidates != nil {
		t.Fatalf("picker tiers: %+v", tiers)
	}
}

func TestResolveLaunchRoleMatchesAnExplicitFallback(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	putRoleLaunchProfile(t, h, map[string]ModelTier{"dev": {
		DisplayName: "Development", Prompt: "Verify the result.", CandidatePolicy: CandidatePolicyOrdered,
		Candidates: []TierCandidate{{Launcher: "claude"}, {Launcher: "codex", Model: "review-model"}},
	}})
	for _, draft := range []assistantwire.LaunchDraftInput{
		{Preset: "@dev", Launcher: "codex"}, {Runtime: "codex"}, {Channel: proto.NativeChannel("codex")},
	} {
		draft.Machine, draft.Workdir = "box", "/code/app"
		resolved, pick, err := c.ResolveLaunch(t.Context(), LaunchResolveReq{Draft: draft, DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true})
		if err != nil || pick == nil || pick.Bypass || pick.Candidate != 1 || resolved.Preset != "dev" || resolved.LegacyLauncher != "codex" || resolved.EffectiveModel() != "review-model" {
			t.Fatalf("explicit execution did not select the compatible fallback: %+v, %+v, %v", resolved, pick, err)
		}
	}
}

func TestSystemRoleRefusesWorkerDispatchOnly(t *testing.T) {
	c, _ := newRoleLaunchComponent(t)
	p := &ModelProfile{Tiers: map[string]ModelTier{
		SuperviseRole: {Launcher: "claude"},
		"dev":         {Launcher: "codex"},
		"review":      {Launcher: "claude"},
	}}
	for _, role := range []string{SuperviseRole, "@" + SuperviseRole} {
		_, err := c.PickTierCandidate(t.Context(), role, TierFacts{Profile: p, TaskDispatch: true})
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			text := i18n.Localize(err, lang)
			if err == nil || !strings.Contains(text, "@supervise") || !strings.Contains(text, "@dev, @review") {
				t.Fatalf("system role dispatch returned %v (%s)", err, lang)
			}
		}
	}
	pick, err := c.PickTierCandidate(t.Context(), SuperviseRole, TierFacts{Profile: p})
	if err != nil || pick.Name != SuperviseRole {
		t.Fatalf("system execution should still resolve: %+v, %v", pick, err)
	}
}

func TestResolveLaunchSharedChannelVariantScope(t *testing.T) {
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "agy", Agent: "agy", Source: "agy", Assistant: true, BuiltinCompanion: true})
	ctx := t.Context()
	if err := h.MemStore().PutSetting(ctx, ExecChannelsKey, []StoredChannel{sharedVariantChannel()}); err != nil {
		t.Fatal(err)
	}
	c.CacheLauncherModelRows(ctx, "box", "example-agy", []proto.AgentModel{{ID: "sample-low"}, {ID: "sample-high"}})
	d := c.ExecDecl(ctx)
	for _, rt := range []string{"agy", "claude"} {
		spec := proto.ExecutionSpec{Runtime: rt, Channel: "example", Model: "sample", Effort: "high"}
		want, effort := "sample", "high"
		if rt == "agy" {
			want, effort = "sample-high", ""
		}
		out, ok := d.ExecTurnOn(spec, "box")
		if !ok || out.Turn.Spec != spec || out.Turn.WireModel != want || out.Turn.WireEffort != effort || out.Folded != (rt == "agy") {
			t.Fatalf("%s turn = %+v, ok=%v", rt, out, ok)
		}
		wire, _, err := c.ResolveLaunch(ctx, LaunchResolveReq{DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true,
			Draft: assistantwire.LaunchDraftInput{Machine: "box", Launcher: "example-" + rt, Model: "sample", Effort: "high"}})
		if err != nil || wire.WireModel != want || wire.WireEffort != effort || wire.Folded != (rt == "agy") {
			t.Fatalf("%s launch = %+v, %v", rt, wire, err)
		}
	}
}

func TestResolveLaunchRejectsUnknownRuntimeModel(t *testing.T) {
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "agy", Agent: "agy", Source: "agy", Assistant: true, BuiltinCompanion: true})
	ctx := t.Context()
	if err := h.MemStore().PutSetting(ctx, ExecChannelsKey, []StoredChannel{sharedVariantChannel()}); err != nil {
		t.Fatal(err)
	}
	c.CacheLauncherModelRows(ctx, "box", "example-agy", []proto.AgentModel{{ID: "sample-low"}, {ID: "sample-high"}})
	req := LaunchResolveReq{DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true,
		Draft: assistantwire.LaunchDraftInput{Machine: "box", Launcher: "example-agy", Model: "missing", Effort: "high"}}
	_, _, err := c.ResolveLaunch(ctx, req)
	var refusal *rpc.Error
	if !errors.As(err, &refusal) || refusal.Code != proto.CodeModelNotOffered || !strings.Contains(string(refusal.Data), "sample-high") {
		t.Fatalf("task refusal = %v", err)
	}
	_, err = c.ResolveAgentLaunch(ctx, req, StartPick{Launcher: "example-agy", Model: "missing"})
	if !errors.As(err, &refusal) || refusal.Code != proto.CodeModelNotOffered {
		t.Fatalf("agent refusal = %v", err)
	}
}

func TestResolveLaunchInitializesRuntimeCatalog(t *testing.T) {
	c, h, _ := modelService(t)
	h.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: "sample-high"}}}, nil
	})
	d := ExecDecl{Aliases: []ExecAlias{{Name: "agy", Spec: proto.ExecutionSpec{Runtime: "agy", Channel: "example"}}}}
	if !c.loadChannelModels(t.Context(), &d, "server", "agy", "example", "") || len(d.agyCatalogs[execModelScope{machine: "server", launcher: "agy"}]) != 1 {
		t.Fatal("missing runtime catalog")
	}
}

func TestOrderedRoleReadonlyFallback(t *testing.T) {
	c, h := newRoleLaunchComponent(t,
		proto.Launcher{Name: "agy-first", Agent: "agy", Source: "zshrc"},
		proto.Launcher{Name: "codex-open", Agent: "codex", Source: "zshrc", ReadonlyUnsupported: true},
		proto.Launcher{Name: "claude-open", Agent: "claude", Source: "zshrc", ReadonlyUnsupported: true},
	)
	candidates := []TierCandidate{{Launcher: "agy-first"}, {Launcher: "codex-open"}, {Launcher: "codex"}, {Launcher: "claude"}}
	for _, tc := range []struct {
		name  string
		draft assistantwire.LaunchDraftInput
		count int
		want  int
	}{
		{"named role", assistantwire.LaunchDraftInput{Preset: "dev", ReadonlyWork: true}, 4, 2},
		{"default role", assistantwire.LaunchDraftInput{Capability: "readonly"}, 4, 2},
		{"explicit model", assistantwire.LaunchDraftInput{Preset: "dev", Model: "chosen", Capability: "readonly"}, 4, 2},
		{"all incompatible", assistantwire.LaunchDraftInput{Preset: "dev", ReadonlyWork: true}, 2, -1},
		{"single candidate", assistantwire.LaunchDraftInput{Preset: "dev", Capability: "readonly"}, 1, -1},
		{"pinned alias", assistantwire.LaunchDraftInput{Preset: "dev", Launcher: "codex-open", ReadonlyWork: true}, 4, -1},
		{"pinned Claude alias", assistantwire.LaunchDraftInput{Launcher: "claude-open", Capability: "readonly"}, 4, -1},
		{"write allowed", assistantwire.LaunchDraftInput{Preset: "dev", Capability: "workspace"}, 4, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tier := ModelTier{CandidatePolicy: CandidatePolicyOrdered, Candidates: slices.Clone(candidates[:tc.count])}
			tier.Normalize()
			putRoleLaunchProfile(t, h, map[string]ModelTier{"dev": tier})
			tc.draft.Machine = "box"
			req := LaunchResolveReq{Lang: i18n.En, Draft: tc.draft, TaskDispatch: true, FailClosedReadonly: true, EntryPoint: "task_plan", DraftFn: launchadapt.DraftFromTaskPlan}
			if tc.draft.Preset == "" {
				req.EntryPoint, req.DraftFn = "agent_start", launchadapt.DraftFromAgentStart
			} else if tc.draft.ReadonlyWork {
				req.FailClosedReadonly = false // Task preflight runs before the dispatch gate.
			}
			wire, pick, err := c.ResolveLaunch(t.Context(), req)
			if tc.want < 0 {
				var refusal *rpc.Error
				if !errors.As(err, &refusal) || refusal.Code != "readonly_unsupported" || !strings.Contains(refusal.Message, "role") || strings.Contains(err.Error(), "launchers:") {
					t.Fatalf("expected role-specific read-only refusal, got %v, %+v", err, wire)
				}
				if alias := tc.draft.Launcher; alias != "" && !strings.Contains(refusal.Message, "options for "+alias) {
					t.Fatalf("alias refusal blamed the runtime: %s", refusal.Message)
				}
				return
			}
			if err != nil || pick == nil || pick.Candidate != tc.want || wire.LegacyLauncher != candidates[tc.want].Launcher || wire.Preset != "dev" {
				t.Fatalf("launch = %+v, pick = %+v, err = %v", wire, pick, err)
			}
			if tc.want > 0 && !strings.Contains(FormatLaunchNotices(wire, i18n.En), "agy-first, codex-open") {
				t.Fatalf("missing read-only switch notice: %+v", wire.Notices)
			}
			if tc.want > 0 && (wire.Capability != "readonly" || !wire.SwappedLauncher() || pick.Args["effort_routing_note"] != nil || tc.draft.Model != "" && wire.EffectiveModel() != tc.draft.Model) {
				t.Fatalf("fallback lost the request or reported the wrong reason: %+v, %+v", wire, pick)
			}
		})
	}
}

func TestResolveLaunchTierReadonlyFallback(t *testing.T) {
	extra := []proto.Launcher{
		{Name: "agy", Agent: "agy", Source: "zshrc"},
		{Name: "pi", Agent: "pi", Source: "zshrc"},
	}

	t.Run("multi-candidate tier skips readonly-incompatible agy and selects claude without effort note", func(t *testing.T) {
		for _, taskDispatch := range []bool{false, true} {
			name := "legacy_profile"
			if taskDispatch {
				name = "collaboration_roles"
			}
			t.Run(name, func(t *testing.T) {
				c, h := newRoleLaunchComponent(t, extra...)
				h.settings.collaborationRoles = taskDispatch
				tier := ModelTier{
					CandidatePolicy: CandidatePolicyOrdered,
					Candidates: []TierCandidate{
						{Launcher: "agy", Model: "gemini-2.5-flash"},
						{Launcher: "claude", Model: "claude-sonnet-4-6"},
					},
				}
				tier.Normalize()
				putRoleLaunchProfile(t, h, map[string]ModelTier{"light": tier})

				wire, pick, err := c.ResolveLaunch(t.Context(), LaunchResolveReq{
					Draft:              assistantwire.LaunchDraftInput{Machine: "box", Preset: "light", Capability: "readonly"},
					DraftFn:            launchadapt.DraftFromAgentStart,
					EntryPoint:         "agent_start",
					DescribePreset:     true,
					TaskDispatch:       taskDispatch,
					FailClosedReadonly: true,
					Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
				})
				if err != nil {
					t.Fatalf("expected fallback to claude, got err: %v", err)
				}
				if pick == nil || pick.Candidate != 1 || wire.LegacyLauncher != "claude" || wire.Capability != "readonly" {
					t.Fatalf("unexpected resolution: wire=%+v pick=%+v", wire, pick)
				}
				if note, ok := pick.Args["effort_routing_note"]; ok {
					t.Fatalf("readonly fallback must not stamp effort_routing_note, got %v", note)
				}
			})
		}
	})

	t.Run("multi-candidate tier returns readonly_unsupported when all candidates fail readonly", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t, extra...)
		h.settings.collaborationRoles = false
		tier := ModelTier{
			CandidatePolicy: CandidatePolicyOrdered,
			Candidates: []TierCandidate{
				{Launcher: "agy"},
				{Launcher: "pi"},
			},
		}
		tier.Normalize()
		putRoleLaunchProfile(t, h, map[string]ModelTier{"light": tier})

		_, _, err := c.ResolveLaunch(t.Context(), LaunchResolveReq{
			Draft:              assistantwire.LaunchDraftInput{Machine: "box", Preset: "light", Capability: "readonly"},
			DraftFn:            launchadapt.DraftFromAgentStart,
			EntryPoint:         "agent_start",
			DescribePreset:     true,
			FailClosedReadonly: true,
			Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
		})
		if !IsReadonlyRefusal(err) {
			t.Fatalf("expected readonly_unsupported (not err_tier_models), got: %v", err)
		}
		var re *rpc.Error
		if !errors.As(err, &re) || !strings.Contains(string(re.Data), "claude") {
			t.Fatalf("expected structured readonly rpc.Error with claude alternative, got: %v (data=%s)", err, string(re.Data))
		}
	})

	t.Run("multi-candidate tier preserves readonly_unsupported when remaining candidate is absent", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t, extra...)
		h.settings.collaborationRoles = false
		tier := ModelTier{
			CandidatePolicy: CandidatePolicyOrdered,
			Candidates: []TierCandidate{
				{Launcher: "agy"},
				{Launcher: "absent-claude"},
			},
		}
		tier.Normalize()
		putRoleLaunchProfile(t, h, map[string]ModelTier{"light": tier})

		_, _, err := c.ResolveLaunch(t.Context(), LaunchResolveReq{
			Draft:              assistantwire.LaunchDraftInput{Machine: "box", Preset: "light", Capability: "readonly"},
			DraftFn:            launchadapt.DraftFromAgentStart,
			EntryPoint:         "agent_start",
			DescribePreset:     true,
			FailClosedReadonly: true,
			Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
		})
		if !IsReadonlyRefusal(err) {
			t.Fatalf("expected readonly_unsupported when only installed candidate fails readonly, got: %v", err)
		}
	})

	t.Run("single-candidate agy tier fails closed with readonly_unsupported", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t, extra...)
		h.settings.collaborationRoles = false
		putRoleLaunchProfile(t, h, map[string]ModelTier{"light": {Launcher: "agy"}})

		_, _, err := c.ResolveLaunch(t.Context(), LaunchResolveReq{
			Draft:              assistantwire.LaunchDraftInput{Machine: "box", Preset: "light", Capability: "readonly"},
			DraftFn:            launchadapt.DraftFromAgentStart,
			EntryPoint:         "agent_start",
			DescribePreset:     true,
			FailClosedReadonly: true,
			Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
		})
		if !IsReadonlyRefusal(err) {
			t.Fatalf("single-candidate agy tier must fail closed with readonly_unsupported, got: %v", err)
		}
	})

	t.Run("explicit launcher agy bypasses multi-candidate readonly fallback and fails closed", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t, extra...)
		h.settings.collaborationRoles = false
		tier := ModelTier{
			CandidatePolicy: CandidatePolicyOrdered,
			Candidates: []TierCandidate{
				{Launcher: "agy"},
				{Launcher: "claude"},
			},
		}
		tier.Normalize()
		putRoleLaunchProfile(t, h, map[string]ModelTier{"light": tier})

		_, _, err := c.ResolveLaunch(t.Context(), LaunchResolveReq{
			Draft:              assistantwire.LaunchDraftInput{Machine: "box", Preset: "light", Launcher: "agy", Capability: "readonly"},
			DraftFn:            launchadapt.DraftFromAgentStart,
			EntryPoint:         "agent_start",
			DescribePreset:     true,
			FailClosedReadonly: true,
			Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
		})
		if !IsReadonlyRefusal(err) {
			t.Fatalf("explicit launcher agy must fail closed with readonly_unsupported, got: %v", err)
		}
	})

	t.Run("mixed readonly, effort, and absent candidates preserve prior refusals instead of launcher_not_on_machine", func(t *testing.T) {
		const gw = "gw-thinking"
		c, h := newRoleLaunchComponent(t,
			proto.Launcher{Name: "agy", Agent: "agy", Source: "zshrc"},
			proto.Launcher{Name: gw, Agent: "claude", Source: "persona"},
		)
		if err := h.MemStore().PutSetting(t.Context(), LaunchersManagedKey, []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{
			Name: gw, Kind: "launcher", Agent: "claude", BaseURL: "https://api.example.com",
			Model: "example-thinking", Effort: "low",
			Models: []proto.ProviderModel{{ID: "example-thinking", Efforts: []string{"low"}}},
		}}}); err != nil {
			t.Fatal(err)
		}
		tier := ModelTier{
			CandidatePolicy: CandidatePolicyOrdered,
			Candidates: []TierCandidate{
				{Launcher: "agy"},
				{Launcher: gw, Model: "example-thinking", Effort: "high"},
				{Launcher: "absent-codex"},
			},
		}
		tier.Normalize()
		putRoleLaunchProfile(t, h, map[string]ModelTier{"mixed": tier})

		_, _, err := c.ResolveLaunch(t.Context(), LaunchResolveReq{
			Draft:              assistantwire.LaunchDraftInput{Machine: "box", Preset: "mixed", Capability: "readonly"},
			DraftFn:            launchadapt.DraftFromAgentStart,
			EntryPoint:         "agent_start",
			DescribePreset:     true,
			TaskDispatch:       true,
			FailClosedReadonly: true,
			Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
		})
		if !IsReadonlyRefusal(err) || !IsEffortRefusal(err) {
			t.Fatalf("expected joined readonly + effort refusals instead of absent-launcher error, got: %v", err)
		}
		if strings.Contains(err.Error(), "absent-codex") {
			t.Fatalf("prior installed-candidate refusals were overwritten by absent-codex: %v", err)
		}
	})
}

func TestPreflightInboxAgentEdgeCases(t *testing.T) {
	t.Run("empty machine and empty settings machineID never call MachineByName with empty string", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "agy", Agent: "agy", Source: "zshrc"})
		h.settings.machineID = ""
		h.settings.collaborationRoles = false
		h.SetDevices(assistantwire.Device{ID: "box", Name: "Box", Online: true, Reachable: true, SSHHost: ""})
		putRoleLaunchProfile(t, h, map[string]ModelTier{"light": {Launcher: "agy"}})

		resolved, err := c.PreflightInboxAgent(t.Context(), "", "light", "", true, "", "")
		if err != nil || resolved != "light" {
			t.Fatalf("empty targetName must fail open without matching SSHHost==\"\", got (%q, %v)", resolved, err)
		}
	})

	t.Run("compatibleReadonlyTiers excludes stale uninstalled shell launchers, readonly-unsupported codex, and companion/invalid tiers", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t,
			proto.Launcher{Name: "agy", Agent: "agy", Source: "zshrc"},
			proto.Launcher{Name: "gw-codex", Agent: "codex", Source: "zshrc", ReadonlyUnsupported: true},
		)
		h.settings.collaborationRoles = false
		// Live listing on box only has agy, claude, and readonly-unsupported gw-codex (no stale-claude).
		live := []proto.Launcher{
			{Name: "agy", Agent: "agy", Source: "zshrc"},
			{Name: "claude", Agent: "claude", Source: "zshrc"},
			{Name: "gw-codex", Agent: "codex", Source: "zshrc", ReadonlyUnsupported: true},
		}
		h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
			if method == assistantwire.DeviceLaunchersList {
				return map[string]any{"launchers": live}, nil
			}
			return nil, assistantwire.ErrNoDevice
		})
		// Seed stale-claude in last-seen zshrc cache so ExecDeclOf still has its channel.
		c.models.Zshrc = map[string][]proto.Launcher{
			"box": append(slices.Clone(live), proto.Launcher{Name: "stale-claude", Agent: "claude", Source: "zshrc"}),
		}
		compHost := proto.HostAgy
		putRoleLaunchProfile(t, h, map[string]ModelTier{
			"light":       {Launcher: "agy"},
			"deep":        {Launcher: "claude"},
			"stale":       {Launcher: "stale-claude"},
			"bad-codex":   {Launcher: "gw-codex"},
			"companion":   {Launcher: "claude", Host: &compHost},
			"bad-ro-role": {Launcher: "claude", Readonly: true, PermissionMode: "acceptEdits"},
		})

		_, err := c.PreflightInboxAgent(t.Context(), "box", "light", "", true, "", "")
		if err == nil {
			t.Fatal("expected readonly refusal for light tier")
		}
		msg := err.Error()
		if !strings.Contains(msg, "deep (claude)") {
			t.Fatalf("expected compatible deep (claude) tier in refusal, got: %s", msg)
		}
		for _, bad := range []string{"stale (stale-claude)", "bad-codex (gw-codex)", "companion (claude)", "bad-ro-role (claude)"} {
			if strings.Contains(msg, bad) {
				t.Fatalf("incompatible/uninstalled tier %q must not be recommended: %s", bad, msg)
			}
		}
	})
}

func TestAutoRetrySwapsDefaultPairOffUnhealthyWithNotice(t *testing.T) {
	t.Run("swaps to healthy pair on same machine with pair_switched_unhealthy", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t,
			proto.Launcher{Name: "claude", Agent: "claude", Source: "path"},
			proto.Launcher{Name: "gw-claude", Agent: "claude", Source: "zshrc"},
		)
		h.settings.collaborationRoles = false
		h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
			if method == assistantwire.DeviceLaunchersList {
				return map[string]any{"launchers": []proto.Launcher{
					{Name: "claude", Agent: "claude", Source: "path"},
					{Name: "gw-claude", Agent: "claude", Source: "zshrc"},
				}}, nil
			}
			return nil, assistantwire.ErrNoDevice
		})
		// Default agent.new points to native claude; simulate a start failure making claude unhealthy.
		c.RecordStartFailure(t.Context(), "box", "claude", errors.New("session.start: context deadline exceeded"))

		resolved, _, err := c.ResolveLaunch(WithDeferUnhealthyWhen(t.Context(), true), LaunchResolveReq{
			Draft:        assistantwire.LaunchDraftInput{Machine: "box"},
			DraftFn:      launchadapt.DraftFromTaskPlan,
			EntryPoint:   "task_plan",
			TaskDispatch: true,
			Caller:       assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
		})
		if err != nil {
			t.Fatalf("auto-retry ResolveLaunch failed: %v", err)
		}
		if resolved.Channel != "shell:gw-claude" {
			t.Fatalf("expected auto-retry to swap to healthy shell:gw-claude, got %+v", resolved)
		}
		if !slices.ContainsFunc(resolved.Notices, func(n assistantwire.LaunchNoticeWire) bool {
			return n.Kind == assistantwire.LaunchNoticePairSwitchedUnhealthy
		}) {
			t.Fatalf("expected pair_switched_unhealthy notice, got %+v", resolved.Notices)
		}
	})

	t.Run("falls back to sole unhealthy default when no healthy pair exists", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t,
			proto.Launcher{Name: "claude", Agent: "claude", Source: "path"},
		)
		h.settings.collaborationRoles = false
		h.SetDevices(assistantwire.Device{ID: "box", Name: "Box", Online: true, Reachable: true, ClaudeVersion: "2.1.300"})
		h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
			if method == assistantwire.DeviceLaunchersList {
				return map[string]any{"launchers": []proto.Launcher{
					{Name: "claude", Agent: "claude", Source: "path"},
				}}, nil
			}
			return nil, assistantwire.ErrNoDevice
		})
		c.RecordStartFailure(t.Context(), "box", "claude", errors.New("session.start: context deadline exceeded"))
		c.RecordStartFailure(t.Context(), "box", "codex", errors.New("session.start: context deadline exceeded"))

		resolved, _, err := c.ResolveLaunch(WithDeferUnhealthyWhen(t.Context(), true), LaunchResolveReq{
			Draft:        assistantwire.LaunchDraftInput{Machine: "box"},
			DraftFn:      launchadapt.DraftFromTaskPlan,
			EntryPoint:   "task_plan",
			TaskDispatch: true,
			Caller:       assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
		})
		if err != nil {
			t.Fatalf("sole unhealthy auto-retry ResolveLaunch failed: %v", err)
		}
		if resolved.Channel != "native:claude" {
			t.Fatalf("expected fallback to native:claude, got %+v", resolved)
		}
		if !slices.ContainsFunc(resolved.Notices, func(n assistantwire.LaunchNoticeWire) bool {
			return n.Kind == assistantwire.LaunchNoticePairUsedUnhealthy
		}) {
			t.Fatalf("expected pair_used_unhealthy notice on unhealthy fallback, got %+v", resolved.Notices)
		}
	})
}

func preferPolicySoleClaudeComponent(t *testing.T) *Component {
	t.Helper()
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "gw-claude", Agent: "claude", Source: "zshrc"})
	h.settings.collaborationRoles = false
	launchers := []proto.Launcher{{Name: "claude", Agent: "claude", Source: "path"}, {Name: "gw-claude", Agent: "claude", Source: "zshrc"}}
	h.SetDevices(assistantwire.Device{ID: "box", Name: "Box", Online: true, Reachable: true, ClaudeVersion: "2.1.300"})
	h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method == assistantwire.DeviceLaunchersList {
			return map[string]any{"launchers": launchers}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})
	return c
}

func preferPolicyTaskReq(launcher string) LaunchResolveReq {
	return LaunchResolveReq{
		Draft:        assistantwire.LaunchDraftInput{Machine: "box", Launcher: launcher},
		DraftFn:      launchadapt.DraftFromTaskPlan,
		EntryPoint:   "task_plan",
		TaskDispatch: true,
		Caller:       assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}
}

func TestPreferPolicyNativeSignOutStillRefuses(t *testing.T) {
	c := preferPolicySoleClaudeComponent(t)
	ctx := t.Context()
	c.RecordHealth(ctx, "box", "claude", HealthResult{NotLoggedIn: true, Err: "Not logged in · Please run /login", Source: HealthSourceCheck})
	c.RecordHealth(ctx, "box", "gw-claude", HealthResult{Err: "API Error: 500 upstream", Source: HealthSourceCheck, Kind: ErrKindOther})
	for _, launcher := range []string{"claude", ""} {
		w, _, err := c.ResolveLaunch(WithDeferUnhealthyWhen(ctx, true), preferPolicyTaskReq(launcher))
		if err == nil && w.Channel == proto.NativeChannel("claude") {
			t.Errorf("launcher %q: Prefer started signed-out native channel: %+v", launcher, w)
		}
	}
}

func TestPreferPolicyAllowsOnlyDeferrableSoleUnhealthyKinds(t *testing.T) {
	reset := time.Now().Add(3 * time.Hour)
	for _, tc := range []struct {
		name  string
		rec   HealthResult
		allow bool
	}{
		{"timeout from failed start", HealthResult{Err: "session.start: context deadline exceeded", Source: HealthSourceStart, Kind: ErrKindTimeout}, true},
		{"usage limit until known reset", HealthResult{Err: "You've hit your usage limit", Source: HealthSourceCheck, Kind: ErrKindUsageLimit, ResetsAt: &reset}, false},
		{"crashing CLI", HealthResult{Err: "segmentation fault (core dumped)", Source: HealthSourceCheck, Kind: ErrKindOther}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := preferPolicySoleClaudeComponent(t)
			ctx := t.Context()
			c.RecordHealth(ctx, "box", "claude", tc.rec)
			c.RecordHealth(ctx, "box", "gw-claude", tc.rec)
			c.RecordHealth(ctx, "box", "codex", tc.rec)
			if w, _, err := c.ResolveLaunch(ctx, preferPolicyTaskReq("")); err == nil {
				t.Fatalf("Refuse policy started %q although every launcher is unhealthy", w.Channel)
			}
			w, _, err := c.ResolveLaunch(WithDeferUnhealthyWhen(ctx, true), preferPolicyTaskReq(""))
			if tc.allow {
				if err != nil {
					t.Fatalf("Prefer refused deferrable %s record: %v", tc.rec.Kind, err)
				}
				if !slices.ContainsFunc(w.Notices, func(n assistantwire.LaunchNoticeWire) bool {
					return n.Kind == assistantwire.LaunchNoticePairUsedUnhealthy
				}) {
					t.Fatalf("expected pair_used_unhealthy notice on unhealthy fallback, got %+v", w.Notices)
				}
				return
			}
			if err == nil {
				t.Errorf("Prefer started %q despite non-deferrable %s record", w.Channel, tc.rec.Kind)
			}
		})
	}
}

func TestPreferPolicyRefusesNonNativeNotLoggedIn(t *testing.T) {
	c := preferPolicySoleClaudeComponent(t)
	ctx := t.Context()
	c.RecordHealth(ctx, "box", "gw-claude", HealthResult{NotLoggedIn: true, Err: "Not logged in · Please run /login", Source: HealthSourceCheck})
	if r, ok := c.LauncherHealth(ctx, "box", "gw-claude"); !ok || r.Kind != ErrKindAuth || !r.Failing() {
		t.Fatalf("record: %+v %v", r, ok)
	}
	if _, _, err := c.ResolveLaunch(ctx, preferPolicyTaskReq("gw-claude")); err == nil {
		t.Fatal("Refuse policy started signed-out gateway launcher")
	}
	if w, _, err := c.ResolveLaunch(WithDeferUnhealthyWhen(ctx, true), preferPolicyTaskReq("gw-claude")); err == nil {
		t.Errorf("Prefer started signed-out gateway launcher %q", w.Channel)
	}
}

func TestPreferPolicyRefusesUsageLimitedPreset(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	ctx := t.Context()
	tiers := map[string]ModelTier{"dev": {Launcher: "claude", Model: "development-model", DisplayName: "Development"}}
	if err := h.MemStore().PutSetting(ctx, ModelProfilesKey, ModelProfiles{Profiles: []ModelProfile{{ID: "economy", Name: "Economy", Tiers: tiers}}}); err != nil {
		t.Fatal(err)
	}
	reset := time.Now().Add(3 * time.Hour)
	for _, l := range []string{"claude", "codex"} {
		c.RecordHealth(ctx, "box", l, HealthResult{Err: "You've hit your usage limit", Source: HealthSourceCheck, Kind: ErrKindUsageLimit, ResetsAt: &reset})
	}
	req := LaunchResolveReq{
		Draft:        assistantwire.LaunchDraftInput{Machine: "box", Workdir: "/code/app", Preset: "dev"},
		DraftFn:      launchadapt.DraftFromTaskPlan,
		EntryPoint:   "task_plan",
		TaskDispatch: true,
		Caller:       assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}
	if w, _, err := c.ResolveLaunch(ctx, req); err == nil {
		t.Fatalf("Refuse policy started usage-limited preset pair %q", w.Channel)
	}
	if w, _, err := c.ResolveLaunch(WithDeferUnhealthyWhen(ctx, true), req); err == nil {
		t.Errorf("Prefer started preset %q on usage-limited pair %q", w.Preset, w.Channel)
	}
}

func TestPlacementHealthIsScopedToTheNamedLauncher(t *testing.T) {
	ctx := t.Context()
	c, _ := newRoleLaunchComponent(t, proto.Launcher{Name: "work", Agent: "claude", Source: "zshrc"})
	c.RecordHealth(ctx, "box", "work", HealthResult{Err: "start timed out", Kind: ErrKindTimeout, Source: HealthSourceCheck})
	req := LaunchResolveReq{
		Draft:   assistantwire.LaunchDraftInput{Machine: "box", Launcher: "work"},
		DraftFn: launchadapt.DraftFromTaskPlan,
		Caller:  assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}
	refused := func(r LaunchResolveReq) {
		t.Helper()
		_, _, err := c.ResolveLaunch(ctx, r)
		if refusal, ok := errors.AsType[*assistantwire.LaunchRefusalError](err); !ok || refusal.Code != assistantwire.LaunchFailChannelUnavailable {
			t.Fatalf("expected unavailable channel, got %v", err)
		}
	}
	refused(req)
	recheck := req.WithPlacementHealth()
	wire, _, err := c.ResolveLaunch(ctx, recheck)
	if err != nil || wire.Runtime != "claude" || wire.Channel != "shell:work" {
		t.Fatalf("the original launcher must reach its dispatch health gate: %+v, %v", wire, err)
	}
	if _, bad := c.LauncherUnusable(ctx, "box", "work"); !bad {
		t.Fatal("a preview changed the health record")
	}
	refused(req) // the second pass did not change the shared declaration
	recheck.Draft = assistantwire.LaunchDraftInput{Machine: "box", Runtime: "claude", Channel: "shell:work"}
	refused(recheck) // an explicit pair remains pinned
}

func TestEnforcedReadonlyAgyResolutionAndRefusal(t *testing.T) {
	t.Run("companion agy with EnforceReadonly=true resolves FailClosedReadonly onto companion", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t,
			proto.Launcher{Name: "agy", Agent: "agy", Source: "agy", EnforceReadonly: true},
			proto.Launcher{Name: "agy-wrapper", Agent: "agy", Source: "zshrc", EnforceReadonly: false},
		)
		h.settings.collaborationRoles = false
		putRoleLaunchProfile(t, h, map[string]ModelTier{"light": {Launcher: "agy"}})

		wire, _, err := c.ResolveLaunch(t.Context(), LaunchResolveReq{
			Draft:              assistantwire.LaunchDraftInput{Machine: "box", Preset: "light", Capability: "readonly"},
			DraftFn:            launchadapt.DraftFromAgentStart,
			EntryPoint:         "agent_start",
			DescribePreset:     true,
			FailClosedReadonly: true,
			Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
		})
		if err != nil {
			t.Fatalf("expected enforced agy companion to resolve readonly, got %v", err)
		}
		if wire.Runtime != "agy" || wire.Host != "companion" || wire.Capability != "readonly" {
			t.Fatalf("unexpected resolved wire: %+v", wire)
		}
		params := map[string]any{}
		c.ApplyResolvedToParams(t.Context(), wire, params)
		if params["enforce_readonly"] != true || params["host"] != proto.HostAgy {
			t.Fatalf("unexpected ApplyResolvedToParams output: %v", params)
		}

		// Shell wrapper agy-wrapper on the same machine lacks EnforceReadonly and must still refuse readonly_unsupported.
		_, _, errWrapper := c.ResolveLaunch(t.Context(), LaunchResolveReq{
			Draft:              assistantwire.LaunchDraftInput{Machine: "box", Launcher: "agy-wrapper", Capability: "readonly"},
			DraftFn:            launchadapt.DraftFromAgentStart,
			EntryPoint:         "agent_start",
			FailClosedReadonly: true,
			Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
		})
		if !IsReadonlyRefusal(errWrapper) {
			t.Fatalf("agy-wrapper without EnforceReadonly must fail closed with readonly_unsupported, got %v", errWrapper)
		}

		// Explicit terminal host herdr on the same machine must still refuse readonly_unsupported.
		_, _, errHerdr := c.ResolveLaunch(t.Context(), LaunchResolveReq{
			Draft:              assistantwire.LaunchDraftInput{Machine: "box", Launcher: "agy", Host: proto.EngineHerdr, Capability: "readonly"},
			DraftFn:            launchadapt.DraftFromAgentStart,
			EntryPoint:         "agent_start",
			FailClosedReadonly: true,
			Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
		})
		if !IsReadonlyRefusal(errHerdr) {
			t.Fatalf("agy on terminal host herdr must fail closed with readonly_unsupported, got %v", errHerdr)
		}
	})

	t.Run("companion agy without EnforceReadonly refuses FailClosedReadonly", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t,
			proto.Launcher{Name: "agy", Agent: "agy", Source: "agy", EnforceReadonly: false},
		)
		h.settings.collaborationRoles = false
		putRoleLaunchProfile(t, h, map[string]ModelTier{"light": {Launcher: "agy"}})

		_, _, err := c.ResolveLaunch(t.Context(), LaunchResolveReq{
			Draft:              assistantwire.LaunchDraftInput{Machine: "box", Preset: "light", Capability: "readonly"},
			DraftFn:            launchadapt.DraftFromAgentStart,
			EntryPoint:         "agent_start",
			DescribePreset:     true,
			FailClosedReadonly: true,
			Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
		})
		if !IsReadonlyRefusal(err) {
			t.Fatalf("agy companion with EnforceReadonly=false must fail closed with readonly_unsupported, got %v", err)
		}
	})

	t.Run("compatibleReadonlyTiers includes agy tier only when EnforceReadonly=true", func(t *testing.T) {
		c, h := newRoleLaunchComponent(t,
			proto.Launcher{Name: "agy", Agent: "agy", Source: "agy", EnforceReadonly: true},
		)
		putRoleLaunchProfile(t, h, map[string]ModelTier{
			"heavy": {Launcher: "claude"},
			"fast":  {Launcher: "agy"},
		})
		tiers := c.compatibleReadonlyTiers(t.Context(), assistantwire.Device{ID: "box", Name: "box", Online: true}, true, "heavy",
			[]proto.Launcher{{Name: "agy", Agent: "agy", Source: "agy", EnforceReadonly: true}}, false, true)
		if !slices.Contains(tiers, "fast (agy)") {
			t.Fatalf("compatibleReadonlyTiers = %v, want fast (agy) when EnforceReadonly=true", tiers)
		}

		tiersNoCap := c.compatibleReadonlyTiers(t.Context(), assistantwire.Device{ID: "box", Name: "box", Online: true}, true, "heavy",
			[]proto.Launcher{{Name: "agy", Agent: "agy", Source: "agy", EnforceReadonly: false}}, false, true)
		if slices.Contains(tiersNoCap, "fast (agy)") {
			t.Fatalf("compatibleReadonlyTiers = %v, must omit fast (agy) when EnforceReadonly=false", tiersNoCap)
		}
	})
}

func TestTaskSuccessorResolvesCurrentRole(t *testing.T) {
	for _, tc := range []struct {
		name, preset, source, want string
		off, readonly              bool
	}{
		{"reselect role", "builder", "preset", "current", false, false},
		{"previous plan supplied a model", "builder", "explicit", "current", false, false},
		{"disabled", "builder", "preset", "previous", true, false},
		{"unassigned", "", "preset", "previous", false, false},
		{"removed", "removed", "preset", "", false, false},
		{"role tightened", "reader", "preset", "current", false, false},
		{"read only", "builder", "preset", "current", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			c, h := newRoleLaunchComponent(t)
			h.settings.collaborationRoles = !tc.off
			putRoleLaunchProfile(t, h, map[string]ModelTier{"builder": {Launcher: "claude", Model: "current", DisplayName: "Builder"}, "reader": {Launcher: "claude", Model: "current", DisplayName: "Reader", Readonly: true}})
			last := proto.Session{MachineID: "box", SessionID: "stopped", Cwd: "/code/app", Agent: "claude", Launcher: "claude"}
			prev := assistantwire.ResolvedLaunchWire{Machine: "box", Todo: "todo", Preset: tc.preset, Runtime: "claude", LegacyLauncher: "claude", Model: "previous", Sources: assistantwire.LaunchSourcesWire{Model: tc.source}}
			last.PermissionMode = "bypassPermissions"
			if tc.readonly {
				prev.Capability = "readonly"

			}
			got, _, err := c.ResolveTaskSuccessor(ctx, assistantwire.Device{ID: "box", Online: true, Reachable: true}, last, "todo", "", &prev, "", "", nil)
			if tc.want == "" {
				if err == nil {
					t.Fatal("missing role accepted")
				}
				return
			}
			if err != nil || got.Model != tc.want || !tc.off && got.Preset != tc.preset {
				t.Fatalf("successor launch = %+v, %v", got, err)
			}
			params := map[string]any{}
			c.ApplyResolvedToParams(ctx, got, params)
			if params["model"] != tc.want || params["cwd"] != last.Cwd {
				t.Fatalf("start = %v", params)
			}
			if (tc.readonly || tc.preset == "reader") && (params["enforce_readonly"] != true || got.Capability != "readonly") {
				t.Fatalf("lost read-only ceiling: %+v", got)
			}
		})
	}
}

func TestTaskSuccessorPermissionIntent(t *testing.T) {
	for _, tc := range []struct{ name, ceiling, mode, preset, wantCap, wantMode string }{
		{"workspace plan", "workspace", "plan", "", "workspace", "plan"},
		{"full plan", "full", "plan", "", "full", "plan"},
		{"bare plan", "", "plan", "", "readonly", "plan"},
		{"writable", "full", "bypassPermissions", "", "full", "bypassPermissions"},
		{"tighter role", "full", "bypassPermissions", "plan", "readonly", "plan"},
		{"read-only runtime bypass", "readonly", "bypassPermissions", "", "readonly", "plan"},
		{"workspace ceiling", "workspace", "bypassPermissions", "", "workspace", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, h := newRoleLaunchComponent(t)
			h.settings.collaborationRoles = true
			putRoleLaunchProfile(t, h, map[string]ModelTier{"builder": {Launcher: "claude", DisplayName: "Builder", PermissionMode: tc.preset}})
			last := proto.Session{MachineID: "box", SessionID: "old", Agent: "claude", Launcher: "claude", Cwd: "/code/app", PermissionMode: tc.mode}
			prev := assistantwire.ResolvedLaunchWire{Machine: "box", Todo: "todo", Preset: "builder", Runtime: "claude", Capability: tc.ceiling}
			r, _, err := c.ResolveTaskSuccessor(t.Context(), assistantwire.Device{ID: "box", Online: true, Reachable: true}, last, "todo", "", &prev, "", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			params := map[string]any{}
			c.ApplyResolvedToParams(t.Context(), r, params)
			mode, _ := params["permission_mode"].(string)
			if r.Capability != tc.wantCap || mode != tc.wantMode || (params["enforce_readonly"] == true) != (tc.wantCap == "readonly") {
				t.Fatalf("resolved %+v, sent %v", r, params)
			}
		})
	}
}

func TestTaskSuccessorPreservesReadonlyWithoutRole(t *testing.T) {
	c, _ := newRoleLaunchComponent(t)
	last := proto.Session{MachineID: "box", SessionID: "old", Agent: "claude", Launcher: "claude", Cwd: "/code/app", PermissionMode: proto.ModeBypass}
	prev := assistantwire.ResolvedLaunchWire{Machine: "box", Todo: "todo", Runtime: "claude", Capability: "readonly", LegacyMode: proto.ModeBypass}
	r, _, err := c.ResolveTaskSuccessor(t.Context(), assistantwire.Device{ID: "box", Online: true, Reachable: true}, last, "todo", "", &prev, "", "", nil)
	params := map[string]any{"permission_mode": last.PermissionMode}
	c.ApplyResolvedToParams(t.Context(), r, params)
	if err != nil || r.Capability != "readonly" || params["enforce_readonly"] != true {
		t.Fatalf("read-only successor: %+v, %v, %v", r, params, err)
	}
}

func TestTaskSuccessorConfirmedPlan(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	h.settings.collaborationRoles = true
	putRoleLaunchProfile(t, h, map[string]ModelTier{"builder": {Launcher: "claude", DisplayName: "Builder", PermissionMode: "acceptEdits"}})
	last := proto.Session{MachineID: "box", SessionID: "old", Cwd: "/code/app", PermissionMode: "plan", Agent: "claude", Launcher: "claude"}
	target := assistantwire.Device{ID: "box", Online: true, Reachable: true}
	for _, cap := range []string{"workspace", "full"} {
		for _, role := range []string{"", "builder"} {
			prev := assistantwire.ResolvedLaunchWire{Machine: "box", Todo: "todo", Preset: role, Runtime: "claude", Capability: cap, LegacyMode: "plan"}
			var fit StartAgent
			r, _, err := c.ResolveTaskSuccessor(t.Context(), target, last, "todo", "", &prev, "plan", cap, &fit)
			if err != nil || r.LegacyMode != "plan" || r.Capability != cap || !fit.SupportsPermissionMode("plan") {
				t.Errorf("role %q, approved %s, got %+v, %v", role, cap, r, err)
			}
		}
	}
}

func TestTaskSuccessorPreservesPlanAcrossCandidates(t *testing.T) {
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "agy", Agent: "agy", Source: "zshrc"})
	h.settings.collaborationRoles = true
	putRoleLaunchProfile(t, h, map[string]ModelTier{"builder": {Launcher: "agy", DisplayName: "Builder", CandidatePolicy: CandidatePolicyOrdered, Candidates: []TierCandidate{{Launcher: "agy"}, {Launcher: "claude"}}}})
	last := proto.Session{MachineID: "box", SessionID: "old", Cwd: "/code/app", PermissionMode: "plan", Agent: "claude", Launcher: "claude"}
	prev := assistantwire.ResolvedLaunchWire{Machine: "box", Todo: "todo", Preset: "builder", Runtime: "claude", Capability: "workspace"}
	target := assistantwire.Device{ID: "box", Online: true, Reachable: true}
	got, pick, err := c.ResolveTaskSuccessor(t.Context(), target, last, "todo", "", &prev, "", "", nil)
	if err != nil || got.Runtime != "claude" || got.Capability != "workspace" || got.LegacyMode != "plan" || pick == nil || pick.Candidate != 1 {
		t.Fatalf("fallback: %+v, %+v, %v", got, pick, err)
	}
	if _, _, err := c.ResolveTaskSuccessor(t.Context(), target, last, "todo", "agy", &prev, "", "", nil); err == nil {
		t.Fatal("substituted a different runtime or dropped the plan requirement")
	}
}

func TestResolveLaunchProbesFailingAgyCatalogOncePerRequest(t *testing.T) {
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "agy", Agent: "agy", Source: "zshrc"}, proto.Launcher{Name: "cursor", Agent: "cursor", Source: "zshrc"})
	probes := 0
	h.HandleCalls(func(_ context.Context, machine, method string, params any) (any, error) {
		switch method {
		case assistantwire.DeviceLaunchersList:
			return map[string]any{"launchers": c.models.Zshrc[machine]}, nil
		case assistantwire.DeviceLaunchersModels:
			if params.(map[string]any)["name"] == "agy" {
				probes++
			}
			return nil, context.DeadlineExceeded
		}
		return nil, assistantwire.ErrNoDevice
	})
	for i := 1; i <= 2; i++ {
		req := LaunchResolveReq{Draft: assistantwire.LaunchDraftInput{Machine: "box", Launcher: "agy", Model: "gemini-test"}, DraftFn: launchadapt.DraftFromHTTPSession}
		wire, _, err := c.ResolveLaunch(t.Context(), req)
		if err != nil || wire.LegacyLauncher != "agy" {
			t.Fatalf("unexpected resolution %v, %v", wire, err)
		}
		if probes != i {
			t.Fatalf("after %d starts, got %d catalog probes, want one per start", i, probes)
		}
	}
}

func TestAgentStartParamsSkipsUnrelatedModelDiscovery(t *testing.T) {
	for _, selected := range []string{"codex", ""} {
		t.Run("launcher="+selected, func(t *testing.T) {
			c, h := newRoleLaunchComponent(t,
				proto.Launcher{Name: "codex", Agent: "codex", Source: "zshrc"},
				proto.Launcher{Name: "agy", Agent: "agy", Source: "zshrc"},
				proto.Launcher{Name: "cursor", Agent: "cursor", Source: "zshrc"})
			asked := map[string]bool{}
			h.HandleCalls(func(_ context.Context, machine, method string, params any) (any, error) {
				switch method {
				case assistantwire.DeviceLaunchersList:
					return map[string]any{"launchers": c.models.Zshrc[machine]}, nil
				case assistantwire.DeviceLaunchersModels:
					asked[params.(map[string]any)["name"].(string)] = true
					return nil, context.DeadlineExceeded
				}
				return nil, assistantwire.ErrNoDevice
			})
			p := assistantwire.AgentStartParams{MachineID: "box", Params: map[string]any{"cwd": "/work", "launcher": selected, "model": "gpt-5.4"}}
			got, _, _, err := c.ResolveHTTPStart(t.Context(), p, i18n.En)
			if selected != "" && (err != nil || got.LegacyLauncher != "codex" || asked["cursor"] || asked["agy"]) {
				t.Fatalf("explicit launch: %v %v probes=%v", got, err, asked)
			}
			if selected == "" && (!asked["cursor"] || !asked["agy"]) {
				t.Fatalf("implicit route lost discovery: %v, %v", asked, err)
			}
		})
	}
}
