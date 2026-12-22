package models

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestChatModelCatalog(t *testing.T) {
	c, f := pickFixtureM8(t)
	f.agentModels = map[string][]proto.AgentModel{"gw": {{ID: "m1"}, {ID: "m2"}}}
	q := assistantwire.ChatModelQuery{Target: assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: "server", SessionID: "main"}, Candidate: "m2", Lang: "en"}
	cat, err := c.SessionExecutionView(t.Context(), q, nil, func(_ context.Context, _, _ string, p map[string]any, _ i18n.Lang) error {
		p["launcher"], p["model"], p["effort"] = "gw", "m1", "high"
		return nil
	})
	if err != nil || !cat.CandidateListed || cat.Current.Runtime != "claude" || cat.Current.Channel == "" || cat.Current.Model != "m1" || cat.Current.Effort != "high" {
		t.Fatalf("view %+v, %v", cat.Current, err)
	}
	for _, e := range append([]string{"none", "auto", "ultra", "minimal"}, proto.EffortLevels...) {
		if !slices.Contains(cat.Efforts, e) {
			t.Fatal(e)
		}
	}
	f.setSessions("server", proto.Session{SessionID: "closed", Assistant: true, Archived: true})
	for _, id := range []string{"missing", "closed"} {
		q.Target.SessionID = id
		if _, err := c.SessionExecutionView(t.Context(), q, nil, nil); err == nil {
			t.Fatal(id)
		}
	}
}

func TestChatModelAliases(t *testing.T) {
	var rows []proto.CombinationVerdict
	for _, name := range []string{"claude-opus", "claude-sonnet", "claude-haiku", "claude-fable", "gpt-5", "gemini-3", "other"} {
		rows = append(rows, proto.CombinationVerdict{Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: name}, Level: proto.CombinationAllowed})
	}
	rows = append(rows, proto.CombinationVerdict{Spec: proto.ExecutionSpec{Runtime: "claude", Model: "claude-fable-blocked"}, Level: proto.CombinationBlocked})
	rows = append(rows, proto.CombinationVerdict{Spec: proto.ExecutionSpec{Runtime: "agy", Channel: proto.NativeChannel("agy"), Model: "gemini-4-neon-high"}, Level: proto.CombinationAllowed})
	aliases := (ExecDecl{}).chatAliases("server", rows)
	for _, name := range []string{"opus", "sonnet", "haiku", "fable", "gemini", "gpt", "claude", "agy"} {
		if !slices.ContainsFunc(aliases, func(a assistantwire.ChatModelAlias) bool { return a.Name == name }) {
			t.Fatalf("missing %s: %+v", name, aliases)
		}
	}
	// Blocked choices must never become aliases (the blocked row has no channel).
	for _, a := range aliases {
		if a.Spec.Model == "claude-fable-blocked" {
			t.Fatalf("blocked choice leaked into aliases: %+v", a)
		}
		if a.Name == "agy" && a.Spec.Runtime != "agy" {
			t.Fatalf("agy alias must target the agy runtime: %+v", a)
		}
	}
}

func TestChatAgyAliasCanonicalModelAndChannels(t *testing.T) {
	// A blocked row first must not win canonical selection. Multiple channels
	// serving the canonical native model stay (for /agy @channel pinning),
	// while a different model on a profile channel must not create a conflicting
	// same-name alias.
	rows := []proto.CombinationVerdict{
		{Spec: proto.ExecutionSpec{Runtime: "agy", Channel: proto.NativeChannel("agy"), Model: "gemini-4-neon-blocked"}, Level: proto.CombinationBlocked},
		{Spec: proto.ExecutionSpec{Runtime: "agy", Channel: proto.NativeChannel("agy"), Model: "gemini-4-neon-high"}, Level: proto.CombinationAllowed},
		{Spec: proto.ExecutionSpec{Runtime: "agy", Channel: "agy-wrap", Model: "gemini-4-neon-high"}, Level: proto.CombinationAllowed},
		{Spec: proto.ExecutionSpec{Runtime: "agy", Channel: "agy@work", Model: "gemini-4-neon-xhigh"}, Level: proto.CombinationAllowed},
		{Spec: proto.ExecutionSpec{Runtime: "agy", Channel: proto.NativeChannel("agy"), Model: "gemini-4-neon-low"}, Level: proto.CombinationAllowed},
	}
	aliases := (ExecDecl{}).chatAliases("server", rows)
	var agy []assistantwire.ChatModelAlias
	for _, a := range aliases {
		if strings.EqualFold(a.Name, "agy") {
			agy = append(agy, a)
		}
	}
	if len(agy) != 2 {
		t.Fatalf("want one canonical model across two channels, got %d: %+v", len(agy), agy)
	}
	channels := map[string]bool{}
	for _, a := range agy {
		if a.Spec.Runtime != "agy" || a.Spec.Model != "gemini-4-neon-high" {
			t.Fatalf("agy alias must be the canonical high model: %+v", a.Spec)
		}
		channels[a.Spec.Channel] = true
	}
	if !channels[proto.NativeChannel("agy")] || !channels["agy-wrap"] {
		t.Fatalf("native and same-model wrap channel must be retained: %+v", channels)
	}
}

func TestChatAgyAliasEmptyModelYieldsNoAlias(t *testing.T) {
	// A not-yet-hydrated agy choice has an empty model; resolveAlias requires a
	// concrete model, so it must not emit an unusable agy alias.
	rows := []proto.CombinationVerdict{
		{Spec: proto.ExecutionSpec{Runtime: "agy", Channel: proto.NativeChannel("agy"), Model: ""}, Level: proto.CombinationAllowed},
	}
	aliases := (ExecDecl{}).chatAliases("server", rows)
	if slices.ContainsFunc(aliases, func(a assistantwire.ChatModelAlias) bool { return strings.EqualFold(a.Name, "agy") }) {
		t.Fatalf("empty-model agy choice must not produce an alias: %+v", aliases)
	}
}

func TestChatStartPartial(t *testing.T) {
	c, _ := pickFixtureM8(t)
	for _, patch := range []proto.ExecutionSpec{{Model: "m1"}, {Effort: "high"}} {
		p, err := c.ChatStart(t.Context(), "server", assistantwire.StartParams{}, patch, nil)
		if err != nil || !p.RequireLauncher || p.Runtime != "claude" || p.Channel == "" || p.Model != "m1" || p.Effort != patch.Effort {
			t.Fatalf("patch %+v -> %+v, %v", patch, p, err)
		}
	}
}

func TestChatPatchInheritanceAndCooldown(t *testing.T) {
	ctx := t.Context()
	c, f := pickFixtureM8(t)
	f.agentModels = map[string][]proto.AgentModel{"gw": {{ID: "m1"}, {ID: "m2"}}}
	q := assistantwire.ChatModelSwitchReq{Target: assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: "server", SessionID: "main"}}
	before := ConversationExecution{Machine: "server", Launcher: "gw", Model: "m1", Effort: "low"}
	for _, tc := range []struct {
		patch         assistantwire.ChatModelPatch
		model, effort string
	}{
		{assistantwire.ChatModelPatch{Model: "m2"}, "m2", "low"},
		{assistantwire.ChatModelPatch{Effort: "high"}, "m1", "high"},
	} {
		q.Patch = tc.patch
		target, _, err := c.ChatTargetExecution(ctx, q, before)
		if err != nil || target.Runtime != "claude" || target.Channel != "gw" || target.Model != tc.model || target.Effort != tc.effort {
			t.Fatalf("%+v -> %+v, %v", tc.patch, target, err)
		}
	}
	c.RecordModelCapacityCooldown(ctx, "server", "gw", "", "m2", "main", "capacity", time.Now())
	q.Patch = assistantwire.ChatModelPatch{Model: "m2"}
	if _, alts, err := c.ChatTargetExecution(ctx, q, before); err == nil || len(alts) > 3 {
		t.Fatalf("cooldown alternatives %+v err=%v", alts, err)
	}
	for _, patch := range []proto.ExecutionSpec{{}, {Effort: "unknown"}, {Channel: "missing"}} {
		if _, err := c.ChatStart(ctx, "server", assistantwire.StartParams{}, patch, nil); err == nil {
			t.Fatalf("accepted %+v", patch)
		}
	}
}

func TestChatCatalogOfflineDiscovery(t *testing.T) {
	ctx := WithLauncherPurpose(t.Context(), "assistant")
	c, f := pickFixtureM8(t)
	f.setSessions("server", proto.Session{SessionID: "main", Assistant: true, Launcher: "gone", Model: "last", Effort: "low"})
	c.CacheLauncherModelRows(ctx, "server", "gw", []proto.AgentModel{{ID: "claude-fable"}})
	q := assistantwire.ChatModelQuery{Target: assistantwire.ChatTarget{Kind: assistantwire.ChatMain, MachineID: "server", SessionID: "main"}}
	send := func(context.Context, string, string, map[string]any, i18n.Lang) error {
		return i18n.Err("assistant-feishu_cards.model_connection")
	}
	f.mu.Lock()
	before := len(f.calls)
	f.mu.Unlock()
	cat, err := c.SessionExecutionView(ctx, q, nil, send)
	if err != nil || cat.Launcher != "gone" || cat.Current.Model != "last" || cat.Current.Effort != "low" || len(cat.Choices) == 0 || len(cat.Aliases) == 0 {
		t.Fatalf("offline discovery: %+v %v", cat, err)
	}
	f.mu.Lock()
	calls := slices.Clone(f.calls[before:])
	f.mu.Unlock()
	for _, call := range calls {
		if call.Device == "server" {
			t.Fatalf("discovery called %s", call.Method)
		}
	}
	q.IncludeListed = true
	if _, err := c.SessionExecutionView(ctx, q, nil, send); err == nil {
		t.Fatal("live lookup ignored unavailable connection")
	}
}

func TestChatChannelOnlyManaged(t *testing.T) {
	caps := MergeRuntimeCaps(BuiltinRuntimeCaps(), nil)
	d := ExecDecl{Runtimes: caps, Channels: RunnableRuntimes(map[string]proto.ChannelSupply{
		"responses": {Name: "responses", Kind: proto.ChannelManaged, Endpoints: []proto.WireProtocol{proto.ProtocolOpenAIResponses}},
		"messages":  {Name: "messages", Kind: proto.ChannelManaged, Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages}, ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyFixed}, Models: []proto.ChannelModel{{Canonical: "m2"}}},
	}, caps), Aliases: []ExecAlias{{Name: "next", Spec: proto.ExecutionSpec{Channel: "responses", Runtime: "codex"}}, {Name: "other", Spec: proto.ExecutionSpec{Channel: "messages", Runtime: "claude"}}}}
	base := proto.ExecutionSpec{Runtime: "claude", Channel: "old", Model: "m1", Effort: "high"}
	for channel, runtime := range map[string]string{"responses": "codex", "messages": "claude"} {
		v := d.chatResolve("", base, proto.ExecutionSpec{Channel: channel})
		if v.Blocked() || v.Spec.Channel != channel || v.Spec.Runtime != runtime || v.Spec.Model != "" || v.Spec.Effort != "high" {
			t.Fatalf("channel %s: %+v", channel, v)
		}
	}
	if v := d.chatResolve("", base, proto.ExecutionSpec{Channel: "messages", Model: "m1"}); !v.Blocked() {
		t.Fatal("explicit unsupported model silently dropped")
	}
}

func TestChatModelSelectionCanUseAnotherConnection(t *testing.T) {
	caps := MergeRuntimeCaps(BuiltinRuntimeCaps(), nil)
	channels := RunnableRuntimes(map[string]proto.ChannelSupply{
		"first":  {Name: "first", Kind: proto.ChannelManaged, Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages}, Models: []proto.ChannelModel{{Canonical: "m1"}}},
		"second": {Name: "second", Kind: proto.ChannelManaged, Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages}, Models: []proto.ChannelModel{{Canonical: "m2"}}},
		"third":  {Name: "third", Kind: proto.ChannelManaged, Endpoints: []proto.WireProtocol{proto.ProtocolOpenAIResponses}, Models: []proto.ChannelModel{{Canonical: "codex-only"}}},
	}, caps)
	d := ExecDecl{Runtimes: caps, Channels: channels}
	base := proto.ExecutionSpec{Runtime: "claude", Channel: "first", Model: "m1", Effort: "high"}
	for name, tc := range map[string]struct {
		patch      proto.ExecutionSpec
		wantEffort string
	}{
		"model-only":          {patch: proto.ExecutionSpec{Model: "m2"}, wantEffort: "high"},
		"shortcut":            {patch: proto.ExecutionSpec{Runtime: "claude", Model: "m2"}, wantEffort: "high"},
		"shortcut-new-effort": {patch: proto.ExecutionSpec{Runtime: "claude", Model: "m2", Effort: "low"}, wantEffort: "low"},
	} {
		v := d.chatResolve("", base, tc.patch)
		if v.Blocked() || v.Spec.Runtime != "claude" || v.Spec.Channel != "second" || v.Spec.Model != "m2" || v.Spec.Effort != tc.wantEffort {
			t.Fatalf("%s: %+v", name, v)
		}
	}
	if v := d.chatResolve("", base, proto.ExecutionSpec{Runtime: "claude", Channel: "first", Model: "m2"}); !v.Blocked() {
		t.Fatalf("explicit channel must stay blocked: %+v", v)
	}
	if v := d.chatResolve("", base, proto.ExecutionSpec{Runtime: "claude", Model: "codex-only"}); !v.Blocked() {
		t.Fatalf("explicit runtime must not switch to another runtime: %+v", v)
	}
}

func TestChatListedCustomStaysOnLauncher(t *testing.T) {
	ctx := WithLauncherPurpose(t.Context(), "assistant")
	c, f := pickFixtureM8(t)
	f.agentModels = map[string][]proto.AgentModel{"gw": {{ID: "m1"}}}
	const custom = "gpt-custom"
	c.RememberCustomModel(ctx, "server", "gw", custom)
	q := assistantwire.ChatModelQuery{Target: assistantwire.ChatTarget{Kind: assistantwire.ChatMain, MachineID: "server", SessionID: "main"}, Candidate: custom, IncludeListed: true}
	cat, err := c.SessionExecutionView(ctx, q, nil, func(_ context.Context, _, _ string, p map[string]any, _ i18n.Lang) error {
		p["launcher"], p["model"], p["effort"] = "gw", "m1", "high"
		return nil
	})
	if err != nil || !cat.CandidateListed {
		t.Fatalf("custom missing: %+v %v", cat.Listed, err)
	}
	before := ConversationExecution{Machine: "server", Launcher: cat.Launcher, Runtime: cat.Current.Runtime, Channel: cat.Current.Channel, Model: "m1", Effort: "high"}
	req := assistantwire.ChatModelSwitchReq{Target: q.Target, ListedLauncher: cat.Launcher, Patch: assistantwire.ChatModelPatch{Model: custom}}
	got, _, err := c.ChatTargetExecution(ctx, req, before)
	want := before
	want.Model = custom
	if err != nil || got != want {
		t.Fatalf("listed replacement %+v want %+v err=%v", got, want, err)
	}
	req.Patch.Model = "unknown"
	if _, _, err := c.ChatTargetExecution(ctx, req, before); err == nil {
		t.Fatal("unlisted model accepted")
	}
}

func TestChatCapacityScope(t *testing.T) {
	ctx := t.Context()
	c, _ := pickFixtureM8(t)
	c.models.ZshrcMu.Lock()
	c.models.Zshrc = map[string][]proto.Launcher{"server": {{Name: "second", QuotaScope: "shared"}, {Name: "third", QuotaScope: "separate"}}}
	c.models.ZshrcMu.Unlock()
	c.RecordModelCapacityCooldown(ctx, "server", "first", "shared", "m1", "main", "capacity", time.Now())
	if c.chatBlockKey(ctx, "server", "second", "m1") != "assistant-feishu_cards.model_cooling" || c.chatBlockKey(ctx, "server", "third", "m1") != "" {
		t.Fatal("cooldown did not follow the account")
	}
}
