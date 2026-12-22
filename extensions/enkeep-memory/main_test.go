package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/rulebook"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The program speaks the protocol and draws every UI contribution in its slot (with no hub data yet).
// exttest.Check's built-in host stub does not register a default answer for assistant.rulebooks.list,
// so offline conformance keeps a.rb disconnected while TestConformanceWithRulebooksHub verifies live
// rulebook RPCs and UIParams.owner_ui_token through exttest.Start with full schema validation.
func TestConformance(t *testing.T) {
	a := newApp()
	a.rb = rulebook.NewService(nil, nil, time.UTC)
	exttest.Check(t, manifest, exttest.Serve(t, program(a)))
}

func TestConformanceWithRulebooksHub(t *testing.T) {
	a := newApp()
	h := exttest.Start(t, manifest, exttest.Serve(t, program(a)))
	h.Answer("assistant.rulebooks.list", func(json.RawMessage) (any, error) {
		return wire.AssistantRulebooksListResult{
			Rulebooks: []wire.AssistantRulebookConfig{{
				Slug:     "ops-policy",
				Title:    "Operations Policy",
				Groups:   []string{"workflow", "release"},
				MaxLines: 150,
				MaxBytes: 16384,
				Scope:    &wire.AssistantRulebookScope{Executor: "assistant", Personal: true},
				Writers:  &wire.AssistantRulebookWriters{Roles: []string{"main"}, AppUI: true},
			}},
		}, nil
	})
	h.Answer("assistant.entries.list", func(json.RawMessage) (any, error) {
		return wire.AssistantEntriesResult{
			Entries: []wire.AssistantLedgerEntry{},
			After:   "",
			HasMore: false,
		}, nil
	})
	var gotToken string
	h.Answer("assistant.entries.write", func(raw json.RawMessage) (any, error) {
		var p wire.AssistantEntriesWriteParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		gotToken = p.OwnerUIToken
		stored := p.Entry
		stored.ID = "entry-wire-1"
		stored.At = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		stored.By = "user"
		stored.Trust = "user_verbatim"
		stored.Source.UI = "enkeep-memory"
		stored.ExpiresAt = json.RawMessage("null")
		return wire.AssistantEntriesWriteResult{
			Entry:  stored,
			ID:     wire.AssistantLedgerEntryID(stored.ID),
			HeadID: wire.AssistantLedgerEntryID(stored.ID),
		}, nil
	})

	var home wire.View
	if err := h.Call("ui.render", wire.UIParams{
		Contribution: "enkeep-memory",
		State:        "",
		Placement:    wire.PlacementNavPage,
		Size:         wire.SizeFull,
		UIVersion:    6,
		Locale:       "en",
	}, &home); err != nil {
		t.Fatalf("ui.render home with rulebooks: %v", err)
	}

	var act wire.ActionResult
	if err := h.Call("ui.action", wire.UIParams{
		Contribution: "enkeep-memory",
		State:        ext.EncodeState(page{Tab: tabStart, Open: "rb:ops-policy:new"}),
		Action:       "rb:create:ops-policy",
		Values: map[string]string{
			"rulebook": "ops-policy",
			"group":    "workflow",
			"key":      "workflow.wire-check",
			"text":     "Validate rulebook wire payloads against synced SDK schemas.",
			"priority": "95",
		},
		OwnerUIToken: "tok-conformance-1",
		Placement:    wire.PlacementNavPage,
		Size:         wire.SizeFull,
		UIVersion:    6,
		Locale:       "en",
	}, &act); err != nil {
		t.Fatalf("ui.action rb:create with owner_ui_token: %v", err)
	}
	if gotToken != "tok-conformance-1" {
		t.Fatalf("assistant.entries.write owner_ui_token = %q, want %q", gotToken, "tok-conformance-1")
	}
}

type updateErrorSource struct {
	kbsrc.Source
	err     error
	called  chan struct{}
	release chan struct{}
}

func (s *updateErrorSource) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	if s.called != nil {
		close(s.called)
	}
	if s.release != nil {
		<-s.release
	}
	return nil, s.err
}

func TestInitDoesNotWaitForProposalRecovery(t *testing.T) {
	fx, err := kbsrc.LoadFixture("testdata/sample")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	updateErr := errors.New("knowledge base is not ready")
	next := 5
	change, _ := json.Marshal(curate.Change{Update: &wire.KBUpdateParams{Kind: "projects", ID: "atlas", Relevance: &next}})
	p := &store.Proposal{ID: "K-0001", Kind: "mail_downgrade", Risk: "low", Status: "pending", Change: change}
	st.S.Proposals = append(st.S.Proposals, p)
	st.S.NextProp = 1
	cfg := curate.Defaults()
	cfg.Mode = "review"
	c := &curate.Curator{Src: &updateErrorSource{Source: fx, err: updateErr}, St: st, Cfg: cfg, Loc: time.UTC}
	if _, err := c.Decide(t.Context(), p.ID, "accept", ""); !errors.Is(err, updateErr) {
		t.Fatalf("WAL setup: %v", err)
	}

	called := make(chan struct{})
	release := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	a := newApp()
	t.Cleanup(a.Close)
	a.source = &updateErrorSource{Source: fx, err: updateErr, called: called, release: release}
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Extension: &wire.ExtensionInfo{ID: "enkeep-memory", DataDir: dir},
		Hub:       wire.HubInfo{Role: wire.HubRoleMember, Timezone: "UTC"},
	}}
	initDone := make(chan error, 1)
	go func() {
		_, err := a.init(t.Context(), in, nil)
		initDone <- err
	}()
	select {
	case err := <-initDone:
		if err != nil {
			t.Fatalf("init with unavailable recovery source: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("init waited for proposal recovery")
	}
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("background recovery did not run")
	}
	close(release)
	released = true

	// Recovery held the store lock across Update. Taking it here waits for the failed attempt to finish.
	a.c.St.Lock()
	wal, err := a.c.St.ReadProposalWAL(p.ID)
	a.c.Src = fx
	a.c.St.Unlock()
	if err != nil || wal == nil {
		t.Fatalf("failed startup WAL was not retained: %+v, %v", wal, err)
	}
	a.recover(t.Context())
	wal, err = a.c.St.ReadProposalWAL(p.ID)
	if err != nil || wal != nil {
		t.Fatalf("successful later recovery did not clear WAL: %+v, %v", wal, err)
	}
	if got := a.c.St.S.Proposal(p.ID); got == nil || got.Status != "accepted" || len(a.c.St.S.Applied) != 1 {
		t.Fatalf("later recovery: %+v, applied %+v", got, a.c.St.S.Applied)
	}
}

// The manifest's configuration defaults are the ones the curator falls back to.
func TestManifestDefaults(t *testing.T) {
	var m struct {
		Version       string `json:"version"`
		Configuration struct {
			Properties map[string]struct {
				Default any    `json:"default"`
				Pattern string `json:"pattern"`
			} `json:"properties"`
		} `json:"configuration"`
		Contributes struct {
			Connectors []struct {
				AgentTools []string `json:"agent_tools"`
			} `json:"connectors"`
		} `json:"contributes"`
		Permissions struct {
			Hub []string `json:"hub"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != "0.7.62" {
		t.Errorf("manifest version = %q, want 0.7.62", m.Version)
	}
	for _, wantScope := range []string{"assistant.entries.read", "assistant.entries.write"} {
		if !slices.Contains(m.Permissions.Hub, wantScope) {
			t.Errorf("manifest permissions.hub missing %q: %v", wantScope, m.Permissions.Hub)
		}
	}
	for _, k := range []string{"daily_at", "weekly_at"} {
		if got := m.Configuration.Properties[k].Pattern; got != "^$|^[0-2][0-9]:[0-5][0-9]$" {
			t.Errorf("%s pattern = %q, want ^$|^[0-2][0-9]:[0-5][0-9]$", k, got)
		}
	}
	for _, k := range []string{"daily_budget_usd", "weekly_budget_usd", "graph_sources"} {
		if _, ok := m.Configuration.Properties[k]; ok {
			t.Errorf("%s is gone: no budget caps, no per-source pipelines", k)
		}
	}
	if d := m.Configuration.Properties["mode"].Default; d != "auto" {
		t.Errorf("mode default %v", d)
	}
	// The manifest's model-route and curator setting defaults match curate.Defaults().
	d := curate.Defaults()
	want := map[string]any{
		"pause_background":             d.PauseBackground,
		"model_route":                  d.ModelRoute,
		"model_primary":                []any{},
		"model_long":                   d.ModelLong,
		"model_short":                  d.ModelShort,
		"model_long_above":             float64(d.ModelLongAbove),
		"model_timeout":                float64(d.ModelTimeout),
		"model_effort":                 d.ModelEffort,
		"auto_apply_kinds":             []any{"person_card"},
		"focus_people_limit":           float64(d.FocusPeopleLimit),
		"people_portrait_dual_channel": d.PeoplePortraitDualChannel,
		"standing_auto_promote":        d.StandingAutoPromote,
		"wire_applicability":           d.WireApplicability,
	}
	if d.StandingAutoPromote != "shadow" {
		t.Errorf("standing_auto_promote default %q, want shadow", d.StandingAutoPromote)
	}
	t.Setenv(curate.OverviewStandingEnv, "")
	if got := d.OverviewStandingMode(); got != curate.OverviewStandingShadow {
		t.Errorf("overview_standing default %q, want %q", got, curate.OverviewStandingShadow)
	}
	if len(d.ModelPrimary) != 0 {
		t.Errorf("model_primary default %v", d.ModelPrimary)
	}
	for k, v := range want {
		if got := m.Configuration.Properties[k].Default; !reflect.DeepEqual(got, v) {
			t.Errorf("%s default %#v, the curator's %#v", k, got, v)
		}
	}
	if len(m.Contributes.Connectors) == 0 {
		t.Fatal("missing connector declaration")
	}
	agentTools := m.Contributes.Connectors[0].AgentTools
	for _, required := range []string{"enkeep_people_manage", "enkeep_rule_list", "enkeep_rulebook_render"} {
		if !slices.Contains(agentTools, required) {
			t.Errorf("manifest agent_tools missing %s: %v", required, agentTools)
		}
	}
	for _, forbidden := range []string{"enkeep_rule_upsert", "enkeep_rule_retire", "enkeep_rule_import"} {
		if slices.Contains(agentTools, forbidden) {
			t.Errorf("manifest agent_tools must not expose write action %s: %v", forbidden, agentTools)
		}
	}
}

// The migrate command moves the old judgement layer into entries, backs the state up once, and does nothing the second
// time.
func TestMigrateCommand(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.Rules["r-1"] = &store.Rule{ID: "r-1", Text: "rule-x for project-x", Scope: "global", Status: "active", FirstSeen: "2026-11-01", LastSeen: "2026-11-01",
		Evidence: []store.Evidence{{Chat: "chats/persona-a", Day: "2026-11-01", N: 1, Speaker: "我", Role: "user", Quote: "quote-x"}}}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := migrate([]string{"-state", dir}); err != nil {
			t.Fatal(err)
		}
	}
	st, err = store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.S.Entries) != 1 {
		t.Fatalf("entries %d", len(st.S.Entries))
	}
	backups, _ := filepath.Glob(filepath.Join(dir, "state.json.bak-migrate-*"))
	if len(backups) != 1 {
		t.Errorf("backups %v", backups)
	}
	if err := migrate(nil); err == nil {
		t.Fatal("missing -state accepted")
	}
}

func TestMemguardConfigForArgs(t *testing.T) {
	// Isolate from ambient CI runner env vars (e.g. a GOMEMLIMIT set by the runner).
	t.Setenv("GOMEMLIMIT", "")
	t.Setenv("GOGC", "")
	t.Setenv(memguard.EnvGOGC, "")
	t.Setenv(memguard.EnvMemoryLimitMiB, "")

	// Daemon/serve and manifest invocations must keep default 320 MiB / GOGC=50 policy.
	for _, args := range [][]string{nil, {}, {"serve"}, {"serve", "-extra"}, {"manifest"}} {
		cfg := memguardConfigForArgs(args, nil)
		if cfg.LimitMiB != 0 || cfg.GOGC != 0 {
			t.Errorf("args=%v got LimitMiB=%d GOGC=%d, want 0/0 (serve default)", args, cfg.LimitMiB, cfg.GOGC)
		}
		limBytes, src := memguard.ComputeLimit(0, cfg.LimitMiB, 0)
		if limBytes/memguard.MiB != memguard.DefaultLimitMiB || src != "default" {
			t.Errorf("args=%v ComputeLimit = %dMiB (%s), want %dMiB (default)", args, limBytes/memguard.MiB, src, memguard.DefaultLimitMiB)
		}
	}

	// Offline batch CLI subcommands receive the offline tier (min(1536, 50% hostRAM), GOGC=100)
	// while still honoring ENKEEP_MEMORY_LIMIT_MIB as highest priority.
	for _, sub := range []string{"hardeval", "migrate-v05", "migrate-v06", "replay", "review-bundle", "compact-state", "accept"} {
		cfg := memguardConfigForArgs([]string{sub}, nil)
		if cfg.LimitMiB < memguard.MinLimitMiB || cfg.LimitMiB > memguard.OfflineMaxLimitMiB {
			t.Errorf("sub=%q LimitMiB=%d out of [%d, %d]", sub, cfg.LimitMiB, memguard.MinLimitMiB, memguard.OfflineMaxLimitMiB)
		}
		if cfg.GOGC != memguard.OfflineGOGC {
			t.Errorf("sub=%q GOGC=%d, want %d", sub, cfg.GOGC, memguard.OfflineGOGC)
		}
		// Without env override, offline config takes effect.
		limBytes, src := memguard.ComputeLimit(0, cfg.LimitMiB, 512*memguard.MiB)
		if limBytes/memguard.MiB != int64(cfg.LimitMiB) || src != "config" {
			t.Errorf("sub=%q without env ComputeLimit = %dMiB (%s), want %dMiB (config)", sub, limBytes/memguard.MiB, src, cfg.LimitMiB)
		}
		// With ENKEEP_MEMORY_LIMIT_MIB set, env still overrides offline config.
		envBytes, envSrc := memguard.ComputeLimit(512, cfg.LimitMiB, 0)
		if envBytes/memguard.MiB != 512 || envSrc != "env" {
			t.Errorf("sub=%q with env=512 ComputeLimit = %dMiB (%s), want 512MiB (env)", sub, envBytes/memguard.MiB, envSrc)
		}
	}

	// Read-only state digest subcommands use the minimum 128 MiB / GOGC=50 guardrail.
	for _, sub := range []string{"state-digest", "state-digest-diff"} {
		cfg := memguardConfigForArgs([]string{sub}, nil)
		if cfg.LimitMiB != memguard.MinLimitMiB {
			t.Errorf("sub=%q LimitMiB=%d, want %d", sub, cfg.LimitMiB, memguard.MinLimitMiB)
		}
		if cfg.GOGC != memguard.DefaultGOGC {
			t.Errorf("sub=%q GOGC=%d, want %d", sub, cfg.GOGC, memguard.DefaultGOGC)
		}
		limBytes, src := memguard.ComputeLimit(0, cfg.LimitMiB, 0)
		if limBytes/memguard.MiB != memguard.MinLimitMiB || src != "config" {
			t.Errorf("sub=%q ComputeLimit = %dMiB (%s), want %dMiB (config)", sub, limBytes/memguard.MiB, src, memguard.MinLimitMiB)
		}
		envBytes, envSrc := memguard.ComputeLimit(256, cfg.LimitMiB, 0)
		if envBytes/memguard.MiB != 256 || envSrc != "env" {
			t.Errorf("sub=%q with env=256 ComputeLimit = %dMiB (%s), want 256MiB (env)", sub, envBytes/memguard.MiB, envSrc)
		}
	}
}

func TestManifestMemorySourceMethods(t *testing.T) {
	var parsed struct {
		ID          string `json:"id"`
		Version     string `json:"version"`
		Contributes struct {
			MemorySources []struct {
				ID      string   `json:"id"`
				Name    string   `json:"name"`
				Methods []string `json:"methods"`
			} `json:"memory_sources"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(manifest, &parsed); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if parsed.ID != "enkeep-memory" {
		t.Fatalf("manifest id = %q, want enkeep-memory", parsed.ID)
	}
	if parsed.Version != "0.7.62" {
		t.Fatalf("manifest version = %q, want 0.7.62", parsed.Version)
	}
	if len(parsed.Contributes.MemorySources) != 1 {
		t.Fatalf("memory_sources count = %d, want 1", len(parsed.Contributes.MemorySources))
	}
	ms := parsed.Contributes.MemorySources[0]
	if ms.ID != memorySourceID {
		t.Fatalf("memory_sources[0].id = %q, want %q", ms.ID, memorySourceID)
	}
	wantMethods := []string{"tension_brief", "ledger_feedback"}
	if !reflect.DeepEqual(ms.Methods, wantMethods) {
		t.Fatalf("memory_sources[0].methods = %v, want %v", ms.Methods, wantMethods)
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(manifest, &rawMap); err != nil {
		t.Fatalf("unmarshal raw manifest: %v", err)
	}
	delete(rawMap, "icon")
	delete(rawMap, "replaces")
	cleaned, err := json.Marshal(rawMap)
	if err != nil {
		t.Fatalf("marshal cleaned manifest: %v", err)
	}
	if err := wire.ValidateJSON("Manifest", cleaned); err != nil {
		t.Fatalf("wire.ValidateJSON(Manifest): %v", err)
	}
}
