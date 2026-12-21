package models

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskStartCompatibilityEmptyFieldsKeepSelection(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	h.settings.collaborationRoles = false
	req := LaunchResolveReq{Draft: assistantwire.LaunchDraftInput{Machine: "box", Workdir: "/code/app"}}
	want, wantErr := c.TaskStartLauncher(t.Context(), req, "box")
	got, err := c.TaskStartCompatibility(t.Context(), req, "box")
	if err != nil || wantErr != nil || got != want {
		t.Fatalf("compatibility = %q, %v; selection = %q, %v", got, err, want, wantErr)
	}
}

func TestPinnedUnhealthyLaunchDoesNotChangeProductionHealthProbe(t *testing.T) {
	for _, tc := range []struct {
		name  string
		draft assistantwire.LaunchDraftInput
	}{
		{"explicit runtime", assistantwire.LaunchDraftInput{Runtime: "codex"}},
		{"explicit channel", assistantwire.LaunchDraftInput{Channel: "native:codex"}},
		{"explicit preset", assistantwire.LaunchDraftInput{Preset: "dev"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, h := newRoleLaunchComponent(t)
			ctx := t.Context()
			h.settings.collaborationRoles = false
			if err := h.MemStore().PutSetting(ctx, ModelProfilesKey, ModelProfiles{Profiles: []ModelProfile{{
				ID: "economy", Name: "Economy",
				Tiers: map[string]ModelTier{"dev": {Launcher: "codex", Model: "m1"}},
			}}}); err != nil {
				t.Fatal(err)
			}
			c.health.Loaded = true
			c.health.Recs = map[string]*LauncherHealth{
				HealthKey("box", "codex"): {
					Machine: "box", Launcher: "codex", Agent: "codex", Channel: "native:codex",
					ChannelKind: proto.ChannelNative, State: HealthFailing, Kind: ErrKindUsageLimit,
					Error: "usage limit reached", CheckedAt: time.Now(),
				},
			}
			tc.draft.Machine, tc.draft.Workdir = "box", "/code/app"
			req := LaunchResolveReq{EntryPoint: "task_plan", TaskDispatch: true, Draft: tc.draft}

			if _, _, err := c.ResolveLaunch(ctx, req); err == nil {
				t.Fatal("production resolution unexpectedly succeeded")
			} else if blocked := HealthBlockedLauncher(err); blocked != "" {
				t.Fatalf("production resolution marked %q for the existing health detour; pinned choices must keep their previous semantics", blocked)
			}

			got, err := c.TaskStartCompatibility(ctx, req, "box")
			if err != nil || got != "codex" {
				t.Fatalf("compatibility = %q, %v; want codex with no resolution error", got, err)
			}
		})
	}
}

func TestTargetCompatibilityLauncherScopesMachineAndRuntime(t *testing.T) {
	d := ExecDecl{Aliases: []ExecAlias{
		{Name: "claude-relay", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw"}},
		{Name: "codex-relay", Spec: proto.ExecutionSpec{Runtime: "codex", Channel: "gw"}},
		{Name: "codex", Spec: proto.ExecutionSpec{Runtime: "codex", Channel: "native:codex"}},
		{Name: "cx", Spec: proto.ExecutionSpec{Runtime: "codex", Channel: "native:codex"}},
	}}

	t.Run("explicit runtime wins over the default name on a shared channel", func(t *testing.T) {
		target := []proto.Launcher{
			{Name: "claude-relay", Agent: "claude", Source: "persona"},
			{Name: "codex-relay", Agent: "codex", Source: "persona"},
		}
		got := targetCompatibilityLauncher(d, target, "gw", []string{"claude"}, []string{"codex"}, nil)
		if got != "codex-relay" {
			t.Fatalf("launcher = %q, want codex-relay", got)
		}
	})

	t.Run("selected preset name wins without an explicit runtime", func(t *testing.T) {
		target := []proto.Launcher{
			{Name: "claude-relay", Agent: "claude", Source: "persona"},
			{Name: "codex-relay", Agent: "codex", Source: "persona"},
		}
		got := targetCompatibilityLauncher(d, target, "gw", []string{"codex-relay"}, nil, nil)
		if got != "codex-relay" {
			t.Fatalf("launcher = %q, want codex-relay", got)
		}
	})

	t.Run("a differently named target alias is used instead of a fleet-wide name", func(t *testing.T) {
		target := []proto.Launcher{{Name: "cx", Agent: "codex", Source: "persona"}}
		got := targetCompatibilityLauncher(d, target, "native:codex", nil, []string{"codex"}, nil)
		if got != "cx" {
			t.Fatalf("launcher = %q, want cx", got)
		}
	})

	t.Run("a missing target runtime never falls back to another runtime", func(t *testing.T) {
		target := []proto.Launcher{{Name: "claude-relay", Agent: "claude", Source: "persona"}}
		got := targetCompatibilityLauncher(d, target, "gw", []string{"claude"}, []string{"codex"}, nil)
		if got != "" {
			t.Fatalf("launcher = %q, want no unverified target alias", got)
		}
	})
}

// The model placement judges a task by is the model ResolveLaunch starts it with: each layer merged on its own, so a
// space's model counts without the space's launcher, and an own launcher without a model takes the layers' (#35947 review).
func TestTaskStartCompatibilityModelIsTheModelResolveLaunchStarts(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	h.settings.collaborationRoles = false
	ctx := t.Context()
	if err := c.SaveModelRecord(ctx, "agent.new", 0, assistantwire.ModelBinding{Provider: "launcher.claude", Model: "agent-model"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		draft assistantwire.LaunchDraftInput
		space *assistantwire.LaunchDefaultsInput
		want  string
	}{
		{"space model without a space launcher", assistantwire.LaunchDraftInput{}, &assistantwire.LaunchDefaultsInput{Model: "space-model"}, "space-model"},
		{"own launcher takes agent.new's model for that launcher", assistantwire.LaunchDraftInput{Launcher: "claude"}, nil, "agent-model"},
		{"own launcher takes the space's model", assistantwire.LaunchDraftInput{Launcher: "codex"}, &assistantwire.LaunchDefaultsInput{Model: "space-model"}, "space-model"},
		{"own launcher and model", assistantwire.LaunchDraftInput{Launcher: "codex", Model: "own-model"}, &assistantwire.LaunchDefaultsInput{Model: "space-model"}, "own-model"},
		{"nothing: agent.new", assistantwire.LaunchDraftInput{}, nil, "agent-model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draft := tc.draft
			draft.Workdir = "/code/app"
			req := LaunchResolveReq{Draft: draft, DraftFn: launchadapt.DraftFromTaskPlan, SpaceDefaults: tc.space, TaskDispatch: true}
			_, got, err := c.TaskStartCompatibilityModel(ctx, req, "box")
			if err != nil || got != tc.want {
				t.Fatalf("TaskStartCompatibilityModel model = %q, %v; want %q", got, err, tc.want)
			}
			req.Draft.Machine = "box"
			resolved, _, err := c.ResolveLaunch(ctx, req)
			if err != nil || resolved.EffectiveModel() != got {
				t.Fatalf("ResolveLaunch started %q (%v); placement judged %q", resolved.EffectiveModel(), err, got)
			}
		})
	}
}

// A model_route failure on a model the start does not run leaves the computer to placement: the gate judges the
// merged model, not the agent.new layer's or an own launcher's empty one.
func TestTaskStartCompatibilityModelSparesAnotherModelsRouteFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		draft  assistantwire.LaunchDraftInput
		space  *assistantwire.LaunchDefaultsInput
		failed string
	}{
		{"space model, agent.new's model fails", assistantwire.LaunchDraftInput{}, &assistantwire.LaunchDefaultsInput{Model: "space-model"}, "agent-model"},
		{"own launcher on agent.new's model, another fails", assistantwire.LaunchDraftInput{Launcher: "claude"}, nil, "other-model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, h := newRoleLaunchComponent(t)
			h.settings.collaborationRoles = false
			ctx := t.Context()
			if err := c.SaveModelRecord(ctx, "agent.new", 0, assistantwire.ModelBinding{Provider: "launcher.claude", Model: "agent-model"}); err != nil {
				t.Fatal(err)
			}
			c.health.Loaded = true
			c.health.Recs = map[string]*LauncherHealth{HealthKey("box", "claude"): {
				Machine: "box", Launcher: "claude", Agent: "claude", Channel: "native:claude", ChannelKind: proto.ChannelNative,
				State: HealthFailing, Kind: ErrKindModelRoute, RouteModel: tc.failed, Fails: 3,
				Error: "Unknown model ID: " + tc.failed, CheckedAt: time.Now(),
			}}
			// just probed: the gate judges the record as it stands
			c.health.Recheck, c.health.RecheckAt = map[string]*HealthRecheck{}, map[string]time.Time{HealthKey("box", "claude"): time.Now()}
			draft := tc.draft
			draft.Workdir = "/code/app"
			req := LaunchResolveReq{Draft: draft, DraftFn: launchadapt.DraftFromTaskPlan, SpaceDefaults: tc.space, TaskDispatch: true}
			launcher, model, err := c.TaskStartCompatibilityModel(ctx, req, "box")
			if err != nil || launcher != "claude" {
				t.Fatalf("TaskStartCompatibilityModel = %q, %q, %v; want claude", launcher, model, err)
			}
			if r, bad := c.LauncherUnusableNowFor(ctx, "box", launcher, model); bad {
				t.Fatalf("placement refused box for model %q over a model_route failure on %q: %+v", model, tc.failed, r)
			}
			req.Draft.Machine = "box"
			if resolved, _, err := c.ResolveLaunch(ctx, req); err != nil || resolved.EffectiveModel() != model {
				t.Fatalf("ResolveLaunch started %q (%v); placement judged %q", resolved.EffectiveModel(), err, model)
			}
		})
	}
}
