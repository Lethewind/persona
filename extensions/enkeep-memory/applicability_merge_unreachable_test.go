package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// applicability_merge "on" is not open from outside the code: written in the
// configuration or the environment, the app runs it as shadow, and the exits
// it configures classify as off does.
func TestApplicabilityMergeAppRunsOnAsShadow(t *testing.T) {
	t.Setenv(curate.ApplicabilityMergeEnv, "")
	t.Cleanup(func() { overview.SetExitApplicabilityMerge("") })
	cfg := curate.Defaults()
	cfg.ApplicabilityMerge = curate.ApplicabilityMergeOn
	a := &app{c: &curate.Curator{Cfg: cfg, Loc: time.UTC}}
	folded := applicabilityMergeOnFolded.Load()
	if got := a.applicabilityMergeMode(); got != curate.ApplicabilityMergeShadow {
		t.Fatalf("configuration on: mode %q, want shadow", got)
	}
	if applicabilityMergeOnFolded.Load() <= folded {
		t.Fatal("a configuration on run as shadow was not counted")
	}

	e := &entry.Entry{ID: "ae1", Facet: entry.Persona, Grain: entry.Action, Text: "keeps a tidy shed",
		Status: entry.Stable, Origin: entry.Behavior, Tagged: true, First: "2026-11-10", Last: "2026-11-10", Count: 1,
		Evidence: []entry.Evidence{{Source: entry.SrcAsk, Ref: "unit/ae1", Day: "2026-11-10", Quote: "quote keeps a tidy shed"}}}
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	p := &overview.Pattern{ID: "ov:ae", Facet: string(entry.Persona), Kind: overview.KindProfileCore,
		Lifecycle: overview.Core, RuleType: "boundary", Text: "Keeps a tidy shed",
		Categories: []string{entry.CatHealth}, EvidenceIDs: []string{"ae1"}}
	overview.SetExitApplicabilityMerge(curate.ApplicabilityMergeOff)
	off := overview.ExitClass(st, p)
	overview.SetExitApplicabilityMerge(a.applicabilityMergeMode())
	if got := overview.ExitClass(st, p); got != off {
		t.Fatalf("exits configured from configuration on: class %q, off %q", got, off)
	}

	// Folded where the configuration is parsed, so the curator reads shadow
	// too: at real app.init start and on every UpdateConfig hot-reload.
	folded = applicabilityMergeOnFolded.Load()
	initApp := newApp()
	in := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Protocol:  ext.Protocol,
			Hub:       wire.HubInfo{Role: wire.HubRoleMember, Locale: "en", Timezone: "UTC"},
			Extension: &wire.ExtensionInfo{ID: "enkeep-memory", DataDir: t.TempDir()},
			Config:    json.RawMessage(`{"pause_background":true,"applicability_merge":"on"}`),
		},
	}
	if _, err := initApp.init(context.Background(), in, nil); err != nil {
		t.Fatalf("app.init with applicability_merge=on: %v", err)
	}
	t.Cleanup(initApp.Close)
	if got := initApp.c.Cfg.ApplicabilityMergeMode(); got != curate.ApplicabilityMergeShadow {
		t.Fatalf("app.init configuration on: Cfg.ApplicabilityMergeMode() = %q, want shadow", got)
	}
	if !initApp.c.Cfg.ApplicabilityMergeCoercedFromConfig {
		t.Fatal("app.init configuration on: expected ApplicabilityMergeCoercedFromConfig=true")
	}
	if applicabilityMergeOnFolded.Load() <= folded {
		t.Fatal("a folded configuration on in app.init was not counted")
	}
	for _, raw := range []string{curate.ApplicabilityMergeOff, curate.ApplicabilityMergeShadow, ""} {
		if got := foldConfiguredApplicabilityMerge(raw); got != raw {
			t.Fatalf("fold changed configured %q to %q", raw, got)
		}
	}
	u := &app{c: &curate.Curator{}}
	if err := u.UpdateConfig(json.RawMessage(`{"applicability_merge":"on"}`)); err != nil {
		t.Fatal(err)
	}
	if got := u.c.Cfg.ApplicabilityMergeMode(); got != curate.ApplicabilityMergeShadow {
		t.Fatalf("configuration update to on: curator mode %q, want shadow", got)
	}
	if !u.c.Cfg.ApplicabilityMergeCoercedFromConfig {
		t.Fatal("configuration update to on: expected ApplicabilityMergeCoercedFromConfig=true")
	}

	t.Setenv(curate.ApplicabilityMergeEnv, curate.ApplicabilityMergeOn)
	a = &app{c: &curate.Curator{Cfg: curate.Defaults(), Loc: time.UTC}}
	if got := a.applicabilityMergeMode(); got != curate.ApplicabilityMergeShadow {
		t.Fatalf("environment on: mode %q, want shadow", got)
	}
}

// TestApplicabilityMergeFourPackagesConfigOnAndEnvOnMatchShadow verifies at the
// app layer that both configured applicability_merge="on" and
// ENKEEP_APPLICABILITY_MERGE=on resolve to shadow across curate, overview,
// ledger, and portrait, produce byte-identical persisted curate state/events
// and ledger state compared to shadow, write all four shadow JSONL files, and
// write zero periodic sidecars.
func TestApplicabilityMergeFourPackagesConfigOnAndEnvOnMatchShadow(t *testing.T) {
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	fixedNowFn := func() time.Time { return fixedNow }

	type fourPkgResult struct {
		stateBytes  []byte
		eventsBytes []byte
		ledgerBytes []byte
		dir         string
		exitClass   string
		guardOrigin string
		preserveOrg bool
		runCounts   map[string]int
	}

	// store.Save writes state.json via internal/store/stream_encode.go
	// (writeMapStreaming), which iterates Go maps (State.Entries, etc.) directly
	// without sorting keys to avoid extra memory allocation during streaming
	// encoding — so map key order on disk varies across runs even under off.
	// UseNumber preserves exact integer precision (>2^53) while json.Marshal
	// deterministically sorts map keys; events.jsonl and ledger-state.json stay
	// raw-byte compared below.
	canonicalJSON := func(t *testing.T, raw []byte) []byte {
		t.Helper()
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			t.Fatalf("canonicalJSON decode: %v", err)
		}
		out, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("canonicalJSON marshal: %v", err)
		}
		return out
	}

	runAppScenario := func(t *testing.T, cfgJSON, envVal string) fourPkgResult {
		t.Helper()
		t.Setenv(curate.ApplicabilityMergeEnv, envVal)
		t.Cleanup(func() { overview.SetExitApplicabilityMerge("") })

		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		st.Now = fixedNowFn
		st.S.Installed = fixedNow.UTC().Format(time.RFC3339)
		t.Cleanup(func() { _ = st.Close() })

		cfg, err := parseAppConfig(json.RawMessage(cfgJSON))
		if err != nil {
			t.Fatalf("parseAppConfig: %v", err)
		}

		a := &app{
			c: &curate.Curator{
				St:  st,
				Cfg: cfg,
				Loc: time.UTC,
				Now: fixedNowFn,
			},
		}
		// Also verify hot-reload UpdateConfig keeps the folded mode.
		if err := a.UpdateConfig(json.RawMessage(cfgJSON)); err != nil {
			t.Fatalf("UpdateConfig: %v", err)
		}
		if got := a.applicabilityMergeMode(); got != curate.ApplicabilityMergeShadow {
			t.Fatalf("a.applicabilityMergeMode() = %q, want shadow", got)
		}
		if got := a.c.Cfg.ApplicabilityMergeMode(); got != curate.ApplicabilityMergeShadow {
			t.Fatalf("a.c.Cfg.ApplicabilityMergeMode() = %q, want shadow", got)
		}
		mode := a.applicabilityMergeMode()

		// 1. curate: Observe + Merge + FlushShadowRun + Save.
		a.c.St.Lock()
		id1 := a.c.Observe(&entry.Entry{
			Facet: entry.Interaction, Grain: entry.Action, Text: "Tie the bean poles before planting rows",
			Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			Leverage: &entry.Leverage{Reach: entry.ReachProject, Horizon: entry.HorizonWeeks},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/app-1", Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user", Quote: "Tie the bean poles"}},
		}, "app-run-1")
		a.c.Observe(&entry.Entry{
			Facet: entry.Interaction, Grain: entry.Action, Text: "Tie the bean poles before planting rows",
			Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
			Leverage: &entry.Leverage{Reach: entry.ReachEveryTurn, Horizon: entry.HorizonLasting},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/app-2", Day: "2026-11-12", Workspace: "ProjectBeta", Who: entry.WhoSelf, Role: "user", Quote: "Tie the bean poles"}},
		}, "app-run-1")
		id2 := a.c.Observe(&entry.Entry{
			Facet: entry.Interaction, Grain: entry.Action, Text: "Add twine to the bean poles for new rows",
			Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectGamma"}},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/app-3", Day: "2026-11-14", Workspace: "ProjectGamma", Who: entry.WhoSelf, Role: "user"}},
		}, "app-run-1")
		if err := a.c.Merge(id2, id1, "app merge", "app-run-1"); err != nil {
			a.c.St.Unlock()
			t.Fatalf("curate Merge: %v", err)
		}
		// Seed a guardrail entry for portrait and a contract entry for overview.
		a.c.St.S.Entries["pe-guard-app"] = &entry.Entry{
			ID: "pe-guard-app", Facet: entry.Persona, Grain: entry.Class, Type: "boundary",
			Text:   "Do not bring the compost schedule into seed swap meetings.",
			Status: entry.Stable, Origin: entry.SelfReport, GuardrailExempt: true,
			OriginSpace: "synth-life", Count: 2, First: "2026-11-10", Last: "2026-12-01",
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/app-g1", Day: "2026-12-01",
				Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
				Space: "synth-life", Quote: "Keep the compost schedule out of seed swap reviews.",
			}},
		}
		a.c.St.S.Entries["ov-act-app"] = &entry.Entry{
			ID: "ov-act-app", Facet: entry.Interaction, Grain: entry.Action,
			Text: "Rinse the trowels before storing them", Status: entry.Stable, Origin: entry.SelfReport,
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			First:  "2026-11-10", Last: "2026-11-10", Count: 1,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/app-o1", Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user", Quote: "rinse the trowels before storing"}},
		}
		run := &store.Run{ID: "app-run-1", Counts: map[string]int{}}
		a.c.FlushShadowRun(run)
		if err := a.c.St.Save(); err != nil {
			a.c.St.Unlock()
			t.Fatalf("store.Save: %v", err)
		}
		a.c.St.Unlock()

		stateBytes, err := os.ReadFile(filepath.Join(dir, "state.json"))
		if err != nil {
			t.Fatalf("read state.json: %v", err)
		}
		eventsBytes, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
		if err != nil {
			t.Fatalf("read events.jsonl: %v", err)
		}

		// 2. ledger: Map + SaveState.
		ls := ledger.NewState()
		ls.Rules["lr-app-1"] = &ledger.LedgerRule{
			ID: "lr-app-1", Kind: ledger.KindRule, Scope: "project:ProjectAlpha", Status: ledger.StatusActive,
			Text:           "When moving shared seed trays in ProjectAlpha, check the full watering rota before making any changes.",
			Exception:      "Frost warnings may move trays first and report after.",
			Origin:         ledger.OriginUserAuthored,
			FirstSeen:      "2026-11-10",
			LastEvidenceAt: "2026-12-01",
		}
		if _, err := ledger.Map(context.Background(), a.c.St.S, ls, ledger.MapOptions{
			Lang: "en", Now: fixedNowFn, AsOfDay: "2026-12-06",
			ApplicabilityMerge: mode, StateDir: dir,
		}); err != nil {
			t.Fatalf("ledger.Map: %v", err)
		}
		if err := ledger.SaveState(dir, ls); err != nil {
			t.Fatalf("ledger.SaveState: %v", err)
		}
		ledgerBytes, err := os.ReadFile(filepath.Join(dir, "ledger-state.json"))
		if err != nil {
			t.Fatalf("read ledger-state.json: %v", err)
		}

		// 3. overview: RefreshWithOptions + SetExitApplicabilityMerge/ExitClass.
		ovState := &overview.State{
			Version: 1,
			Patterns: map[string]*overview.Pattern{
				"ov:app-contract": {
					ID: "ov:app-contract", Facet: string(entry.Interaction), Kind: overview.KindContract,
					Lifecycle: overview.Core, Text: "Rinse the trowels before storing them",
					EvidenceIDs: []string{"ov-act-app"}, Created: "2026-11-11T00:00:00Z",
				},
			},
		}
		overview.RefreshWithOptions(a.c.St.S, ovState, fixedNow, overview.RefreshOptions{
			ApplicabilityMerge: mode, StateDir: dir,
		})
		overview.SetExitApplicabilityMerge(mode)
		ovExitPat := &overview.Pattern{
			ID: "ov:app-exit", Facet: string(entry.Persona), Kind: overview.KindProfileCore,
			Lifecycle: overview.Core, RuleType: "boundary", Text: "Keeps a tidy shed",
			Categories: []string{entry.CatHealth}, EvidenceIDs: []string{"pe-guard-app"},
		}
		exitClass := overview.ExitClass(a.c.St.S, ovExitPat)

		// 4. portrait: Refresh (writes portrait shadow snapshot).
		ledgerItems := []entry.ResidentLedgerItem{{
			ID: "lg-app-guard", Kind: entry.LedgerKindGuardrail, Status: entry.LedgerStatusActive,
			Text: "Keep pruning reminders out of harvest reviews.", GuardrailExempt: true,
			OriginSpace: "synth-life", EvidenceCount: 2, LastEvidenceAt: "2026-12-04",
			CoveredIDs: []string{"pe-guard-app"},
		}}
		pt, err := portrait.Refresh(context.Background(), a.c.St.S, dir, portrait.RefreshOptions{
			Now: fixedNowFn, Lang: "en", DataThrough: "2026-12-06",
			LedgerItems: ledgerItems, SkipModel: true,
			ApplicabilityMerge: mode,
		})
		if err != nil {
			t.Fatalf("portrait.Refresh: %v", err)
		}
		sec, ok := pt.Section(entry.PortraitDimGuardrails)
		if !ok || len(sec.Claims) != 1 {
			t.Fatalf("expected 1 portrait guardrail claim, got %+v", sec)
		}

		// All four shadow JSONL files must exist, and ZERO periodic sidecars may be written.
		for _, sf := range []string{
			curate.ApplicabilityMergeShadowFile,
			ledger.ApplicabilityMergeShadowFile,
			overview.OverviewShadowFile,
			portrait.ShadowFile,
		} {
			if fi, err := os.Stat(filepath.Join(dir, sf)); err != nil || fi.Size() == 0 {
				t.Fatalf("expected non-empty shadow file %s: err=%v", sf, err)
			}
		}
		for _, pf := range []string{curate.PeriodicEvidenceFile, curate.PeriodicSuggestionsFile} {
			if _, err := os.Stat(filepath.Join(dir, pf)); !os.IsNotExist(err) {
				t.Fatalf("periodic sidecar %s must not be written under shadow/coerced-on (err=%v)", pf, err)
			}
		}
		return fourPkgResult{
			stateBytes:  stateBytes,
			eventsBytes: eventsBytes,
			ledgerBytes: ledgerBytes,
			dir:         dir,
			exitClass:   exitClass,
			guardOrigin: sec.Claims[0].OriginSpace,
			preserveOrg: pt.PreserveGuardrailOrigin,
			runCounts:   run.Counts,
		}
	}

	shadowRes := runAppScenario(t, `{"language":"en","applicability_merge":"shadow"}`, "")

	t.Run("config_on_matches_shadow_across_four_packages", func(t *testing.T) {
		beforeFold := applicabilityMergeOnFolded.Load()
		got := runAppScenario(t, `{"language":"en","applicability_merge":"on"}`, "")
		if applicabilityMergeOnFolded.Load() <= beforeFold {
			t.Fatal("expected config=on folding counter to increment")
		}
		if !bytes.Equal(canonicalJSON(t, shadowRes.stateBytes), canonicalJSON(t, got.stateBytes)) {
			t.Fatalf("config=on curate state.json diverged from shadow")
		}
		if !bytes.Equal(shadowRes.eventsBytes, got.eventsBytes) {
			t.Fatalf("config=on curate events.jsonl diverged from shadow")
		}
		if !bytes.Equal(shadowRes.ledgerBytes, got.ledgerBytes) {
			t.Fatalf("config=on ledger-state.json diverged from shadow")
		}
		if got.exitClass != shadowRes.exitClass || got.guardOrigin != "" || got.preserveOrg {
			t.Fatalf("config=on overview/portrait diverged from shadow: exit=%q/%q guardOrigin=%q preserve=%v",
				got.exitClass, shadowRes.exitClass, got.guardOrigin, got.preserveOrg)
		}
		if got.runCounts["shadow_decision_panic"] != 0 {
			t.Fatalf("expected shadow_decision_panic=0, got %+v", got.runCounts)
		}
	})

	t.Run("env_on_matches_shadow_across_four_packages", func(t *testing.T) {
		beforeCurateEnv := curate.ApplicabilityMergeOnCoercedEnvCount()
		beforeLedgerEnv := ledger.ApplicabilityMergeOnCoercedCount()
		beforeOvEnv := overview.EnvOnFoldedToShadow()
		beforePtEnv := portrait.EnvOnFoldedToShadow()

		got := runAppScenario(t, `{"language":"en","applicability_merge":"off"}`, curate.ApplicabilityMergeOn)
		if !bytes.Equal(canonicalJSON(t, shadowRes.stateBytes), canonicalJSON(t, got.stateBytes)) {
			t.Fatalf("env=on curate state.json diverged from shadow")
		}
		if !bytes.Equal(shadowRes.eventsBytes, got.eventsBytes) {
			t.Fatalf("env=on curate events.jsonl diverged from shadow")
		}
		if !bytes.Equal(shadowRes.ledgerBytes, got.ledgerBytes) {
			t.Fatalf("env=on ledger-state.json diverged from shadow")
		}
		if got.exitClass != shadowRes.exitClass || got.guardOrigin != "" || got.preserveOrg {
			t.Fatalf("env=on overview/portrait diverged from shadow: exit=%q/%q guardOrigin=%q preserve=%v",
				got.exitClass, shadowRes.exitClass, got.guardOrigin, got.preserveOrg)
		}
		if got.runCounts["shadow_decision_panic"] != 0 {
			t.Fatalf("expected shadow_decision_panic=0, got %+v", got.runCounts)
		}
		if curate.ApplicabilityMergeOnCoercedEnvCount() <= beforeCurateEnv ||
			ledger.ApplicabilityMergeOnCoercedCount() <= beforeLedgerEnv ||
			overview.EnvOnFoldedToShadow() <= beforeOvEnv ||
			portrait.EnvOnFoldedToShadow() <= beforePtEnv {
			t.Fatalf("expected all four packages to record env=on coercion: curate=%d->%d ledger=%d->%d ov=%d->%d pt=%d->%d",
				beforeCurateEnv, curate.ApplicabilityMergeOnCoercedEnvCount(),
				beforeLedgerEnv, ledger.ApplicabilityMergeOnCoercedCount(),
				beforeOvEnv, overview.EnvOnFoldedToShadow(),
				beforePtEnv, portrait.EnvOnFoldedToShadow())
		}
	})
}

// TestApplicabilityMergeUpdateConfigShadowToOnIsNoOp verifies that switching
// configured applicability_merge from "shadow" to "on" is folded before change
// detection and does not trigger portrait/memory cache invalidation or rebuilds.
func TestApplicabilityMergeUpdateConfigShadowToOnIsNoOp(t *testing.T) {
	t.Setenv(curate.ApplicabilityMergeEnv, "")
	t.Cleanup(func() { overview.SetExitApplicabilityMerge("") })

	a := &app{c: &curate.Curator{Cfg: curate.Defaults(), Loc: time.UTC}}

	// 1. Transition off -> shadow MUST be treated as a real change (clears portraitSnap and bumps memCache.gen).
	sentinel1 := &portrait.Portrait{Mode: "sentinel-off"}
	a.portraitSnap = sentinel1
	genOff := a.memCache.gen
	if err := a.UpdateConfig(json.RawMessage(`{"applicability_merge":"shadow"}`)); err != nil {
		t.Fatalf("UpdateConfig off->shadow: %v", err)
	}
	if a.portraitSnap != nil || a.memCache.gen <= genOff {
		t.Fatalf("off->shadow must invalidate caches: portraitSnap=%v gen=%d->%d", a.portraitSnap, genOff, a.memCache.gen)
	}

	// 2. Transition shadow -> on MUST fold to shadow before diffing and trigger ZERO cache invalidation.
	sentinel2 := &portrait.Portrait{Mode: "sentinel-shadow"}
	a.portraitSnap = sentinel2
	genShadow := a.memCache.gen
	if err := a.UpdateConfig(json.RawMessage(`{"applicability_merge":"on"}`)); err != nil {
		t.Fatalf("UpdateConfig shadow->on: %v", err)
	}
	if a.c.Cfg.ApplicabilityMerge != curate.ApplicabilityMergeShadow {
		t.Fatalf("shadow->on stored mode = %q, want shadow", a.c.Cfg.ApplicabilityMerge)
	}
	if !a.c.Cfg.ApplicabilityMergeCoercedFromConfig {
		t.Fatal("shadow->on must mark ApplicabilityMergeCoercedFromConfig=true")
	}
	if a.portraitSnap != sentinel2 {
		t.Fatalf("shadow->on unexpectedly cleared cached portraitSnap: %+v", a.portraitSnap)
	}
	if a.memCache.gen != genShadow {
		t.Fatalf("shadow->on unexpectedly invalidated memory cache: gen %d -> %d", genShadow, a.memCache.gen)
	}
}
