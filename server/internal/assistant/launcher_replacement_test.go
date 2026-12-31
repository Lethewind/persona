//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"testing"
	"time"
)

func TestRetryLaunchersPriorityAndTaskTypeGuard(t *testing.T) {
	setup := func(t *testing.T) (*Service, Device) {
		t.Helper()
		f := newFakeHub().withMachine()
		f.sessions["box"] = nil
		f.devices = []Device{
			{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
			{ID: "box", Name: "box", Home: "/Users/me", Online: true, Reachable: true, ClaudeVersion: "2.1.300"},
		}
		f.launcherList = []proto.Launcher{
			{Name: "cx", Agent: "codex", Source: "zshrc"},
			{Name: "work", Agent: "claude", Source: "zshrc"},
			{Name: "work2", Agent: "claude", Source: "zshrc"},
			{Name: "agy", Agent: "agy", Source: proto.HostAgy, EnforceReadonly: true},
		}
		f.hello.Agents.LauncherHealth.Enabled = new(true)
		// What agy runs when a start names no model, as a retry's alternative does: its quota failures name it (#19402).
		f.agentModels = map[string][]proto.AgentModel{"agy": {{ID: "agy-default", Default: true}, {ID: "agy-pro"}}}
		s := newTestService(t, f)
		putTierProfiles(t, s, "default", map[string]models.ModelTier{
			"dev":    {Launcher: "agy", Description: "Development, debugging and research"},
			"deploy": {Launcher: "agy", Description: "Follow a runbook"},
		}, nil)
		return s, f.devices[1]
	}

	ctx := context.Background()

	t.Run("all available for dev task prefers agy then claude and omits codex", func(t *testing.T) {
		s, m := setup(t)
		task := PlanTask{Machine: "box", Launcher: "work", Tier: "dev", Title: "Fix bug"}
		got := s.retryLaunchers(ctx, m, task, terminalRefusal(proto.CodeLauncherMissing, "work"))
		want := []string{"agy", "claude", "work2"}
		if !slices.Equal(got, want) {
			t.Fatalf("retryLaunchers = %v, want %v", got, want)
		}
	})

	t.Run("agy usage limit falls back to claude without jumping to codex", func(t *testing.T) {
		s, m := setup(t)
		s.models().RecordHealth(ctx, "box", "agy", models.HealthResult{Agent: "agy", Model: "agy-default", Err: "API Error: Individual quota reached. Resets in 12h.", Source: models.HealthSourceCheck})
		task := PlanTask{Machine: "box", Launcher: "work", Tier: "dev", Title: "Debug memory leak"}
		got := s.retryLaunchers(ctx, m, task, terminalRefusal(proto.CodeLauncherMissing, "work"))
		want := []string{"claude", "work2"}
		if !slices.Equal(got, want) {
			t.Fatalf("retryLaunchers = %v, want %v", got, want)
		}
	})

	t.Run("agy quota on a model it does not run by default keeps agy", func(t *testing.T) {
		s, m := setup(t)
		s.models().RecordHealth(ctx, "box", "agy", models.HealthResult{Agent: "agy", Model: "agy-pro", Err: "API Error: Individual quota reached. Resets in 12h.", Source: models.HealthSourceCheck})
		task := PlanTask{Machine: "box", Launcher: "work", Tier: "dev", Title: "Fix bug"}
		got := s.retryLaunchers(ctx, m, task, terminalRefusal(proto.CodeLauncherMissing, "work"))
		want := []string{"agy", "claude", "work2"}
		if !slices.Equal(got, want) {
			t.Fatalf("retryLaunchers = %v, want %v", got, want)
		}
	})

	t.Run("agy and claude all unavailable falls back to codex", func(t *testing.T) {
		s, m := setup(t)
		s.models().RecordHealth(ctx, "box", "agy", models.HealthResult{Agent: "agy", Model: "agy-default", Err: "API Error: Individual quota reached. Resets in 12h.", Source: models.HealthSourceCheck})
		s.models().RecordHealth(ctx, "box", "claude", models.HealthResult{Err: "You've hit your session limit", Source: models.HealthSourceCheck})
		s.models().RecordHealth(ctx, "box", "work2", models.HealthResult{Err: "401 invalid api key", Source: models.HealthSourceCheck})
		task := PlanTask{Machine: "box", Launcher: "work", Tier: "dev", Title: "Fix bug"}
		got := s.retryLaunchers(ctx, m, task, terminalRefusal(proto.CodeLauncherMissing, "work"))
		want := []string{"cx"}
		if !slices.Equal(got, want) {
			t.Fatalf("retryLaunchers = %v, want %v", got, want)
		}
	})

	t.Run("runbook ops task keeps codex last behind agy and claude", func(t *testing.T) {
		s, m := setup(t)
		s.models().RecordHealth(ctx, "box", "work2", models.HealthResult{Err: "401 invalid api key", Source: models.HealthSourceCheck})
		task := PlanTask{Machine: "box", Launcher: "work", Tier: "deploy", Title: "Run release checklist"}
		got := s.retryLaunchers(ctx, m, task, terminalRefusal(proto.CodeLauncherMissing, "work"))
		want := []string{"agy", "claude", "cx"}
		if !slices.Equal(got, want) {
			t.Fatalf("retryLaunchers = %v, want %v", got, want)
		}
	})

	t.Run("readonly task excludes terminal agy without companion", func(t *testing.T) {
		f := newFakeHub().withMachine()
		f.sessions["box"] = nil
		f.devices = []Device{
			{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
			{ID: "box", Name: "box", Home: "/Users/me", Online: true, Reachable: true, ClaudeVersion: "2.1.300"},
		}
		f.launcherList = []proto.Launcher{
			{Name: "agy", Agent: "agy", Source: "zshrc"}, // terminal agy cannot enforce readonly
			{Name: "work", Agent: "claude", Source: "zshrc"},
			{Name: "cx", Agent: "codex", Source: "zshrc"},
		}
		s := newStorelessService(t, f)
		task := PlanTask{Machine: "box", Launcher: "work", Readonly: true, Title: "Inspect logs"}
		got := s.retryLaunchers(ctx, f.devices[1], task, terminalRefusal(proto.CodeLauncherMissing, "work"))
		want := []string{"claude"}
		if !slices.Equal(got, want) {
			t.Fatalf("readonly retryLaunchers = %v, want %v", got, want)
		}
	})
}

func TestTierPickAutoSwitchAndMetadataAlignment(t *testing.T) {
	newRig := func(t *testing.T, tiers map[string]models.ModelTier) (*Service, *fleetDevs) {
		t.Helper()
		f := newFakeHub().withMachine()
		f.launcherList = []proto.Launcher{
			{Name: "codex", Agent: "codex", Source: "zshrc"},
			{Name: "claude", Agent: "claude", Source: "zshrc"},
			{Name: "agy", Agent: "agy", Source: proto.HostAgy, EnforceReadonly: true},
		}
		s := newTestService(t, f)
		d := newFleetDevs()
		s.devs = d
		ctx := context.Background()
		s.models().RecordHealth(ctx, "server", "codex", models.HealthResult{Ok: true, Agent: "codex", Source: models.HealthSourceCheck})
		s.models().RecordHealth(ctx, "server", "claude", models.HealthResult{Ok: true, Agent: "claude", Source: models.HealthSourceCheck})
		s.models().RecordHealth(ctx, "server", "agy", models.HealthResult{Ok: true, Agent: "agy", Source: models.HealthSourceCheck})
		putTierProfiles(t, s, "economy", tiers, nil)
		return s, d
	}

	devTier := models.ModelTier{
		Launcher:    "codex",
		Model:       "gpt-default",
		Description: "Development, debugging and research",
		Candidates: []models.TierCandidate{
			{Launcher: "codex", Model: "gpt-default"},
			{Launcher: "claude", Model: "claude-default"},
			{Launcher: "agy", Model: "agy-default"},
		},
	}
	deployTier := models.ModelTier{
		Launcher:    "codex",
		Model:       "gpt-ops",
		Description: "Follow a runbook",
		Candidates: []models.TierCandidate{
			{Launcher: "codex", Model: "gpt-ops"},
			{Launcher: "claude", Model: "claude-ops"},
			{Launcher: "agy", Model: "agy-ops"},
		},
	}

	ctx := context.Background()
	now := time.Now().UTC()

	t.Run("all three available picks agy and aligns metadata presets", func(t *testing.T) {
		s, d := newRig(t, map[string]models.ModelTier{"dev": devTier, "deploy": deployTier})
		// Even with higher codex headroom (17pp) than claude (10pp) and agy (7pp), agy still wins.
		d.accounts = []proto.UsageAccount{
			{ID: "codex-1", Provider: "codex", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 0, "")}},
			{ID: "claude-1", Provider: "claude", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 7, "")}},
			{ID: "agy-1", Provider: "antigravity", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 10, "")}},
		}
		pick, err := s.models().PickTierCandidate(ctx, "dev", models.TierFacts{Machine: "server"})
		if err != nil {
			t.Fatal(err)
		}
		if pick.Tier.Launcher != "agy" || pick.Candidate != 2 {
			t.Fatalf("pick = %+v, want agy (candidate 2)", pick)
		}

		// Metadata views (start-defaults candidateSource and New Agent pickerTiers) agree on agy.
		cands, err := s.candidateSource().StartCandidates(ctx, "server", []string{"dev"})
		if err != nil || !cands["dev"].Available || cands["dev"].Launcher != "agy" {
			t.Fatalf("candidateSource = %+v (%v), want agy", cands, err)
		}
		_, picker := s.models().PickerTiers(ctx, "server", []ConfiguredLauncher{
			{Launcher: proto.Launcher{Name: "codex", Agent: "codex"}, AgentType: "codex"},
			{Launcher: proto.Launcher{Name: "claude", Agent: "claude"}, AgentType: "claude"},
			{Launcher: proto.Launcher{Name: "agy", Agent: "agy", Source: proto.HostAgy}, AgentType: "agy"},
		})
		var devPicker *models.PickerTier
		for i := range picker {
			if picker[i].Name == "dev" {
				devPicker = &picker[i]
			}
		}
		if devPicker == nil || devPicker.Launcher != "agy" || devPicker.Candidate != 2 {
			t.Fatalf("pickerTiers dev = %+v, want agy at candidate 2", devPicker)
		}
	})

	t.Run("agy exhausted or unhealthy falls back to claude and never jumps to codex", func(t *testing.T) {
		s, d := newRig(t, map[string]models.ModelTier{"dev": devTier})
		d.accounts = []proto.UsageAccount{
			{ID: "codex-1", Provider: "codex", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 0, "")}},
			{ID: "claude-1", Provider: "claude", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 10, "")}},
			{ID: "agy-1", Provider: "antigravity", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 95, "")}},
		}
		pick, err := s.models().PickTierCandidate(ctx, "dev", models.TierFacts{Machine: "server"})
		if err != nil {
			t.Fatal(err)
		}
		if pick.Tier.Launcher != "claude" || pick.Candidate != 1 {
			t.Fatalf("agy quota exhausted picked %+v, want claude (candidate 1)", pick)
		}

		// Health failure on agy also aligns pickTierCandidate and metadata to claude.
		s.models().RecordHealth(ctx, "server", "agy", models.HealthResult{Agent: "agy", Model: "agy-default", Err: "API Error: Individual quota reached. Resets in 24h.", Source: models.HealthSourceCheck})
		cands, err := s.candidateSource().StartCandidates(ctx, "server", []string{"dev"})
		if err != nil || !cands["dev"].Available || cands["dev"].Launcher != "claude" {
			t.Fatalf("candidateSource with agy down = %+v (%v), want claude", cands, err)
		}
	})

	t.Run("agy and claude both exhausted falls back to codex as last resort", func(t *testing.T) {
		s, d := newRig(t, map[string]models.ModelTier{"dev": devTier})
		d.accounts = []proto.UsageAccount{
			{ID: "codex-1", Provider: "codex", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 5, "")}},
			{ID: "claude-1", Provider: "claude", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 95, "")}},
			{ID: "agy-1", Provider: "antigravity", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 95, "")}},
		}
		pick, err := s.models().PickTierCandidate(ctx, "dev", models.TierFacts{Machine: "server"})
		if err != nil {
			t.Fatal(err)
		}
		if pick.Tier.Launcher != "codex" || pick.Candidate != 0 {
			t.Fatalf("all non-codex exhausted picked %+v, want codex fallback", pick)
		}
	})

	t.Run("all over pace still prefers agy over codex on dev tier", func(t *testing.T) {
		s, d := newRig(t, map[string]models.ModelTier{"dev": devTier})
		d.accounts = []proto.UsageAccount{
			{ID: "codex-1", Provider: "codex", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 95, "")}},
			{ID: "claude-1", Provider: "claude", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 95, "")}},
			{ID: "agy-1", Provider: "antigravity", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 95, "")}},
		}
		pick, err := s.models().PickTierCandidate(ctx, "dev", models.TierFacts{Machine: "server"})
		if err != nil {
			t.Fatal(err)
		}
		if pick.Reason != models.DispatchOverPace || pick.Tier.Launcher != "agy" {
			t.Fatalf("over_pace pick = %+v, want agy (over_pace)", pick)
		}
	})

	t.Run("continuation auto-switch follows agy > claude > codex", func(t *testing.T) {
		s, d := newRig(t, map[string]models.ModelTier{"dev": devTier})
		d.accounts = []proto.UsageAccount{
			{ID: "codex-1", Provider: "codex", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 0, "")}},
			{ID: "claude-1", Provider: "claude", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 10, "")}},
			{ID: "agy-1", Provider: "antigravity", SampledAt: now, Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 10, "")}},
		}
		// Previous claude hit rework limit -> switches to agy (not codex).
		keepClaude := &models.TierKeep{
			Prev:   models.TaskDispatch{Tier: "dev", Candidate: 1, Of: 3, Launcher: "claude", Model: "claude-default"},
			Rework: models.KeepReworkRounds,
		}
		pick, err := s.models().PickTierCandidate(ctx, "dev", models.TierFacts{Machine: "server", Keep: keepClaude})
		if err != nil || pick.Reason != models.DispatchSwitched || pick.Tier.Launcher != "agy" {
			t.Fatalf("rework switch from claude = %+v (%v), want switched to agy", pick, err)
		}

		// agy is the top candidate: rework keeps it instead of moving backwards to claude/codex.
		keepAgy := &models.TierKeep{
			Prev:   models.TaskDispatch{Tier: "dev", Candidate: 2, Of: 3, Launcher: "agy", Model: "agy-default"},
			Rework: models.KeepReworkRounds,
		}
		pick, err = s.models().PickTierCandidate(ctx, "dev", models.TierFacts{Machine: "server", Keep: keepAgy})
		if err != nil || pick.Reason != models.DispatchKept || pick.Tier.Launcher != "agy" || pick.Args["no_higher_candidate"] != true {
			t.Fatalf("rework at top = %+v (%v), want kept agy with no_higher_candidate", pick, err)
		}

		// Previous claude hit failed starts while agy is unhealthy -> falls back to codex.
		s.models().RecordHealth(ctx, "server", "agy", models.HealthResult{Agent: "agy", Model: "agy-default", Err: "API Error: Individual quota reached. Resets in 24h.", Source: models.HealthSourceCheck})
		keepFailed := &models.TierKeep{
			Prev: models.TaskDispatch{Tier: "dev", Candidate: 1, Of: 3, Launcher: "claude", Model: "claude-default", Failed: models.KeepFailStreak},
		}
		pick, err = s.models().PickTierCandidate(ctx, "dev", models.TierFacts{Machine: "server", Keep: keepFailed})
		if err != nil || pick.Reason != models.DispatchSwitched || pick.Tier.Launcher != "codex" {
			t.Fatalf("last-resort switch = %+v (%v), want switched to codex", pick, err)
		}
	})

	t.Run("runbook ops tier still prefers agy then claude and allows codex fallback", func(t *testing.T) {
		s, _ := newRig(t, map[string]models.ModelTier{"deploy": deployTier})
		pick, err := s.models().PickTierCandidate(ctx, "deploy", models.TierFacts{Machine: "server"})
		if err != nil || pick.Tier.Launcher != "agy" {
			t.Fatalf("deploy pick = %+v (%v), want agy", pick, err)
		}
		s.models().RecordHealth(ctx, "server", "agy", models.HealthResult{Agent: "agy", Model: "agy-ops", Err: "API Error: Individual quota reached. Resets in 24h.", Source: models.HealthSourceCheck})
		pick, err = s.models().PickTierCandidate(ctx, "deploy", models.TierFacts{Machine: "server"})
		if err != nil || pick.Tier.Launcher != "claude" {
			t.Fatalf("deploy with agy down = %+v (%v), want claude", pick, err)
		}
		s.models().RecordHealth(ctx, "server", "claude", models.HealthResult{Err: "You've hit your session limit", Source: models.HealthSourceCheck})
		pick, err = s.models().PickTierCandidate(ctx, "deploy", models.TierFacts{Machine: "server"})
		if err != nil || pick.Tier.Launcher != "codex" {
			t.Fatalf("deploy with agy+claude down = %+v (%v), want codex", pick, err)
		}
	})
}

func TestExplicitUserConfigurationsPreserved(t *testing.T) {
	f := newFakeHub().withMachine()
	f.launcherList = []proto.Launcher{
		{Name: "codex", Agent: "codex", Source: "zshrc"},
		{Name: "claude", Agent: "claude", Source: "zshrc"},
		{Name: "agy", Agent: "agy", Source: proto.HostAgy, EnforceReadonly: true},
	}
	s := newTestService(t, f)
	ctx := context.Background()
	s.models().RecordHealth(ctx, "server", "codex", models.HealthResult{Ok: true, Agent: "codex", Source: models.HealthSourceCheck})
	s.models().RecordHealth(ctx, "server", "claude", models.HealthResult{Ok: true, Agent: "claude", Source: models.HealthSourceCheck})
	s.models().RecordHealth(ctx, "server", "agy", models.HealthResult{Ok: true, Agent: "agy", Source: models.HealthSourceCheck})
	putTierProfiles(t, s, "economy", map[string]models.ModelTier{
		"dev": {
			Launcher:    "claude",
			Description: "Development",
			Candidates:  []models.TierCandidate{{Launcher: "claude"}, {Launcher: "agy"}, {Launcher: "codex"}},
		},
		"codex-only": {
			Launcher:    "codex",
			Model:       "gpt-explicit",
			Description: "Explicit single-candidate codex tier",
		},
		"strict-ordered": {
			Launcher:        "codex",
			Model:           "gpt-ordered",
			Description:     "Development with explicit ordered policy",
			CandidatePolicy: models.CandidatePolicyOrdered,
			Candidates: []models.TierCandidate{
				{Launcher: "codex", Model: "gpt-ordered"},
				{Launcher: "claude", Model: "claude-ordered"},
				{Launcher: "agy", Model: "agy-ordered"},
			},
		},
	}, nil)

	// 1. Explicit launcher bypasses the tier instead of rewriting to agy/claude.
	pick, err := s.models().PickTierCandidate(ctx, "dev", models.TierFacts{Machine: "server", Launcher: "codex"})
	if err != nil || !pick.Bypass {
		t.Fatalf("explicit launcher should bypass tier: %+v (%v)", pick, err)
	}

	// 2. Single-candidate Codex tier stays Codex untouched.
	pick, err = s.models().PickTierCandidate(ctx, "codex-only", models.TierFacts{Machine: "server"})
	if err != nil || pick.Reason != models.TierReasonOnly || pick.Tier.Launcher != "codex" || pick.Tier.Model != "gpt-explicit" {
		t.Fatalf("single-candidate codex tier = %+v (%v)", pick, err)
	}

	// 3. Explicit candidate_policy: "ordered" preserves declared order across pick, start-defaults, and picker metadata.
	pick, err = s.models().PickTierCandidate(ctx, "strict-ordered", models.TierFacts{Machine: "server"})
	if err != nil || pick.Candidate != 0 || pick.Tier.Launcher != "codex" || pick.Policy != models.CandidatePolicyOrdered {
		t.Fatalf("ordered tier pick = %+v (%v), want codex at 0", pick, err)
	}
	cands, err := s.candidateSource().StartCandidates(ctx, "server", []string{"strict-ordered"})
	if err != nil || !cands["strict-ordered"].Available || cands["strict-ordered"].Launcher != "codex" {
		t.Fatalf("ordered candidateSource = %+v (%v), want codex", cands, err)
	}
	_, picker := s.models().PickerTiers(ctx, "server", []ConfiguredLauncher{
		{Launcher: proto.Launcher{Name: "codex", Agent: "codex"}, AgentType: "codex"},
		{Launcher: proto.Launcher{Name: "claude", Agent: "claude"}, AgentType: "claude"},
		{Launcher: proto.Launcher{Name: "agy", Agent: "agy", Source: proto.HostAgy}, AgentType: "agy"},
	})
	var orderedPicker *models.PickerTier
	for i := range picker {
		if picker[i].Name == "strict-ordered" {
			orderedPicker = &picker[i]
		}
	}
	if orderedPicker == nil || orderedPicker.Launcher != "codex" || orderedPicker.Candidate != 0 {
		t.Fatalf("ordered pickerTier = %+v, want codex at 0", orderedPicker)
	}
}

func TestMachineFallbackLauncherOrder(t *testing.T) {
	f := newFakeHub().withMachine()
	f.sessions["backup"] = nil
	f.devices = []Device{
		{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
		{ID: "backup", Name: "backup", Home: "/home/me", Online: true, Reachable: true, ClaudeVersion: "2.1.300"},
	}
	f.hello.Assistant.Launcher = "primary"
	f.launcherList = []proto.Launcher{
		{Name: "codex", Agent: "codex", Source: "zshrc", SupervisionPolicy: true},
		{Name: "claude", Agent: "claude", Source: "zshrc", SupervisionPolicy: true},
		{Name: "agy", Agent: "agy", Source: proto.HostAgy, SupervisionPolicy: true},
	}
	f.agentModels = map[string][]proto.AgentModel{"agy": {{ID: "agy-default", Default: true}, {ID: "agy-pro"}}}
	f.answerNode("assistant.segment.check", func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		name, _ := p["launcher"].(string)
		if name == "primary" {
			return devicewire.SegmentTarget{Registered: false}, nil
		}
		return devicewire.SegmentTarget{Registered: true, Engine: models.ReplacementAgentKind(name, ""), SupervisionPolicy: true, Prepare: true}, nil
	})
	s, ctx := newTestService(t, f), context.Background()
	check := func(label, want string, cfg Settings) {
		t.Helper()
		if got, _ := s.machineFallbackLauncher(ctx, "backup", "primary", cfg, nil); got != want {
			t.Fatalf("%s machineFallbackLauncher = %q, want %s", label, got, want)
		}
	}
	// Auto-discovered candidates pick agy when healthy, fall back to claude on model-less AGY quota, and recover.
	check("auto-discovered", "agy", Settings{})
	s.models().RecordHealth(ctx, "backup", "agy", models.HealthResult{Err: "API Error: Individual quota reached. Resets in 12h.", Source: models.HealthSourceCheck})
	check("agy-unhealthy", "claude", Settings{})
	s.models().RecordHealth(ctx, "backup", "agy", models.HealthResult{Ok: true, Agent: "agy", Source: models.HealthSourceCheck})
	check("agy-recovered", "agy", Settings{})
	// Non-default AGY model quota keeps agy; default AGY model quota falls back to claude (not codex).
	s.models().RecordHealth(ctx, "backup", "agy", models.HealthResult{Agent: "agy", Model: "agy-pro", Err: "API Error: Individual quota reached. Resets in 12h.", Source: models.HealthSourceCheck})
	check("agy-non-default-quota", "agy", Settings{})
	s.models().RecordHealth(ctx, "backup", "agy", models.HealthResult{Agent: "agy", Model: "agy-default", Err: "API Error: Individual quota reached. Resets in 12h.", Source: models.HealthSourceCheck})
	check("agy-default-quota", "claude", Settings{})
	// Explicit user limit_fallbacks remain respected ahead of auto-discovered launchers.
	check("explicit limit_fallbacks", "codex", fallbackTo("codex"))
}

func TestReadonlyLaunchersOnIncludesAgyCompanionAndOrdersPriority(t *testing.T) {
	f := newFakeHub().withMachine()
	f.sessions["box"] = nil
	f.devices = []Device{
		{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
		{ID: "box", Name: "box", Home: "/Users/me", Online: true, Reachable: true, ClaudeVersion: "2.1.300"},
	}
	f.launcherList = []proto.Launcher{
		{Name: "codex", Agent: "codex", Source: "zshrc"},
		{Name: "pi", Agent: "pi", Source: "zshrc"},
		{Name: "agy-term", Agent: "agy", Source: "zshrc"},
		{Name: "work", Agent: "claude", Source: "zshrc"},
		{Name: "agy", Agent: "agy", Source: proto.HostAgy, EnforceReadonly: true},
	}
	s := newStorelessService(t, f)
	got := s.models().ReadonlyLaunchersOn(context.Background(), f.devices[1].ID, f.devices[1].ClaudeVersion)
	want := []string{"agy", "work", "claude", "codex"}
	if !slices.Equal(got, want) {
		t.Fatalf("readonlyLaunchersOn = %v, want %v", got, want)
	}
}

func fallbackTo(launchers ...string) (v Settings) {
	v.Fallbacks.SetLaunchers(launchers)
	return v
}
