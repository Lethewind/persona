package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func seedRecallState(t *testing.T, dir string) (*store.Store, *curate.Curator) {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	state := &store.State{Entries: map[string]*entry.Entry{
		"wf-incident-1": {
			ID: "wf-incident-1", Facet: entry.Workflow, Status: entry.Stable,
			TaskType: "incident_debug", TaskHint: "production incident", WorkflowKind: "action_flow",
			Steps:        []string{"read only facts first", "locate the root cause", "apply a minimal stopgap"},
			AntiPatterns: []string{"change before measuring"},
			ActiveDays:   []string{"2026-12-10", "2026-12-12"}, Sessions: 2, Count: 2,
			Last: "2026-12-20", Updated: "2026-12-20T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		},
		"tp-git-1": {
			ID: "tp-git-1", Facet: entry.Tools, Status: entry.Stable,
			Object: "cli:git", Pitfall: "not a git repository in a nested directory",
			Fix:        "run git with -C pointing at the repository root",
			ActiveDays: []string{"2026-12-11", "2026-12-18"}, Sessions: 2, Count: 2,
			Last: "2026-12-19", Updated: "2026-12-19T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-11"}},
		},
	}}
	st.Replace(state)
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	c := &curate.Curator{St: st, Cfg: curate.Defaults(), Loc: time.UTC, Live: &curate.Live{}, Now: func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) }}
	c.Publish()
	return st, c
}

func TestMemoryRPC_RecallTurnOpenEndToEnd(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)

	raw, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-recall-1", Trigger: "turn_open",
		Domain: "work", TaskType: "incident_debug", Query: "production incident debug",
	})
	out, err := a.memory(context.Background(), "recall", raw)
	if err != nil {
		t.Fatalf("memory.recall error: %v", err)
	}
	resp, ok := out.(*memsrc.RecallResponse)
	if !ok {
		t.Fatalf("unexpected type %T", out)
	}
	if len(resp.Items) == 0 {
		t.Fatal("expected at least one workflow card from seeded synthetic state")
	}
	var foundWF bool
	for _, it := range resp.Items {
		if it.Kind == memsrc.RecallKindWorkflowCard && it.ID == "wf-incident-1" {
			foundWF = true
		}
		if it.Kind == "" {
			t.Fatal("every item needs a canonical kind")
		}
	}
	if !foundWF {
		t.Fatalf("seeded workflow card not selected: %+v", resp.Items)
	}
	if resp.TotalBytes > memsrc.RecallDefaultTotalBytes {
		t.Fatalf("total bytes %d over cap", resp.TotalBytes)
	}

	// Unknown contribution is rejected.
	bad, _ := json.Marshal(memsrc.RecallRequest{Contribution: "other", Trigger: "turn_open"})
	if _, err := a.memory(context.Background(), "recall", bad); err == nil {
		t.Fatal("expected no-contribution error")
	}
	// Bad trigger rejected.
	badTrig, _ := json.Marshal(memsrc.RecallRequest{Contribution: memorySourceID, Trigger: "nope"})
	if _, err := a.memory(context.Background(), "recall", badTrig); err == nil {
		t.Fatal("expected invalid trigger error")
	}
}

func TestMemoryRPC_RecallToolErrorAndAntiRepeat(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)

	call := func() *memsrc.RecallResponse {
		raw, _ := json.Marshal(memsrc.RecallRequest{
			Contribution: memorySourceID, SessionID: "sess-tool-1", Trigger: "tool_error",
			ToolScopes: []string{"cli:git"}, ErrorSig: "not_a_git_repository",
		})
		out, err := a.memory(context.Background(), "recall", raw)
		if err != nil {
			t.Fatalf("recall: %v", err)
		}
		return out.(*memsrc.RecallResponse)
	}
	first := call()
	if len(first.Items) != 1 || first.Items[0].ID != "tp-git-1" {
		t.Fatalf("first tool_error should return the precise pitfall, got %+v", first.Items)
	}
	// Second identical call in the same session is suppressed by anti-repeat.
	second := call()
	if len(second.Items) != 0 {
		t.Fatalf("repeat tool_error must be suppressed, got %+v", second.Items)
	}
}

func TestMemoryRPC_RecallMissRetryWritesContentFreeFeedback(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)

	raw, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-miss-1", Trigger: "miss_retry",
		CatalogHandle: "incident-debug",
	})
	out, err := a.memory(context.Background(), "recall", raw)
	if err != nil {
		t.Fatalf("miss_retry: %v", err)
	}
	resp := out.(*memsrc.RecallResponse)
	// The catalog handle must expand to the real seeded incident_debug card,
	// not just produce a feedback event.
	if len(resp.Items) == 0 {
		t.Fatalf("catalog handle incident-debug must expand to the seeded card, got none (warnings=%v)", resp.Warnings)
	}
	var found bool
	for _, it := range resp.Items {
		if it.ID == "wf-incident-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected wf-incident-1 from handle expansion, got %+v", resp.Items)
	}
	if resp.Feedback == nil || resp.Feedback.SessionHash == "" {
		t.Fatal("expected content-free feedback record")
	}
	if resp.Feedback.MissedItemID != "incident-debug" {
		t.Fatalf("unexpected feedback hint %q", resp.Feedback.MissedItemID)
	}
	data, err := os.ReadFile(filepath.Join(dir, "recall-feedback.jsonl"))
	if err != nil {
		t.Fatalf("feedback log not written: %v", err)
	}
	if len(data) == 0 || containsChineseOrSecret(string(data)) {
		t.Fatalf("feedback log empty or leaked content: %q", data)
	}
}

func containsChineseOrSecret(s string) bool {
	for _, r := range s {
		if r >= 0x4e00 && r <= 0x9fff {
			return true
		}
	}
	lower := strings.ToLower(s)
	for _, marker := range []string{"password=", "api_key=", "token="} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func TestBuildRecallIndexFromInputs_MultiSourceAndPrivacyWalls(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"p-fact": {
				ID: "p-fact", Facet: entry.People, Part: entry.PartFact, Status: entry.Stable,
				Person: "person:jordan", Domain: "life",
				Text:       "leads the overseas craft studio partnership with Riley",
				ActiveDays: []string{"2026-12-10", "2026-12-12"}, Count: 2,
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			},
			"p-inferred-drop": {
				ID: "p-inferred-drop", Facet: entry.People, Part: entry.PartInferred, Inferred: true, Status: entry.Stable,
				Person: "person:jordan", Domain: "life",
				Text:       "inferred personality reading must not enter recall",
				ActiveDays: []string{"2026-12-10", "2026-12-12"}, Count: 2,
			},
			"w-scoped": {
				ID: "w-scoped", Facet: entry.Interaction, Status: entry.Stable, Domain: "work",
				Text:       "Keep host routing rules managed in declarative config rather than one-off manual edits.",
				Scopes:     []entry.Scope{{Kind: entry.ScopeProject, Name: "router-ops"}},
				ActiveDays: []string{"2026-12-10", "2026-12-14"}, Count: 2,
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			},
		},
		Contacts: map[string]*entry.Contact{
			"person:jordan": {
				Person: "person:jordan", Name: "Jordan Lin", Aliases: []string{"JLin"}, Score: 10,
			},
		},
		Graph: &store.Graph{
			Nodes: map[string]*store.Node{
				"n-person-1": {ID: "n-person-1", Type: "person", Name: "Jordan Lin", Status: "active", Refs: []string{"person:jordan"}},
				"n-person-2": {ID: "n-person-2", Type: "person", Name: "Riley Chen", Status: "active"},
			},
			Assertions: map[string]*store.Assertion{
				"a-family": {
					ID: "a-family", S: "n-person-1", P: "alumni_mentor_of", O: "n-person-2",
					Status: "active", Confidence: "high", Source: "user", Observed: "2026-12-18",
				},
				"a-health-drop": {
					ID: "a-health-drop", S: "n-person-1", P: "medical_clinic", O: "n-person-2",
					Status: "active", Confidence: "high", Source: "user", Observed: "2026-12-18",
				},
			},
		},
	}

	ov := &overview.State{
		Patterns: map[string]*overview.Pattern{
			"ov-pragmatic": {
				ID: "ov-pragmatic", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
				Lifecycle: overview.Core, Dimension: "decision",
				Text:         "Evaluate engineering and product proposals by concrete ROI; avoid over-engineered multi-platform builds.",
				Subjects:     []string{"roi", "architecture"},
				SourcesCount: 4, ScenesCount: 3, LastEvidence: "2026-12-20",
			},
			"ov-health-drop": {
				ID: "ov-health-drop", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
				Lifecycle: overview.Core, Categories: []string{entry.CatHealth},
				Text: "Synthetic health pattern must never enter recall.",
			},
		},
	}

	pt := portrait.New("en")
	for i := range pt.Sections {
		switch pt.Sections[i].Dimension {
		case entry.PortraitDimThinkingDecision:
			pt.Sections[i].Claims = []portrait.PortraitClaim{
				{
					ID: "cl-think-1", Dimension: entry.PortraitDimThinkingDecision,
					Status: entry.PortraitStatusConfirmed,
					Text:   "Dislikes abstract preaching and grand narratives; prefers direct problem-focused reasoning.",
				},
				{
					ID: "cl-think-proposed", Dimension: entry.PortraitDimThinkingDecision,
					Status: entry.PortraitStatusProposed,
					Text:   "Unconfirmed proposed claim must not enter recall.",
				},
			}
		case entry.PortraitDimFinanceLegal:
			pt.Sections[i].Claims = []portrait.PortraitClaim{
				{
					ID: "cl-visa-1", Dimension: entry.PortraitDimFinanceLegal,
					Status:   entry.PortraitStatusConfirmed,
					Text:     "Keeps H-1B consular paperwork copies inside the local legal archive.",
					Subjects: []string{"h-1b", "visa"},
				},
			}
		case entry.PortraitDimHealthLifestyle:
			pt.Sections[i].Claims = []portrait.PortraitClaim{
				{
					ID: "cl-health-drop", Dimension: entry.PortraitDimHealthLifestyle,
					Status: entry.PortraitStatusConfirmed,
					Text:   "Synthetic health lifestyle claim must never enter recall.",
				},
			}
		}
	}

	led := &ledger.State{
		Rules: map[string]*ledger.LedgerRule{
			"lr-cfg": {
				ID: "lr-cfg", Kind: ledger.KindRule, Scope: "global",
				Status: ledger.StatusHard, ConfirmedBy: "user",
				Text:          "Keep runtime limits configurable instead of hardcoding magic caps.",
				Subjects:      []string{"config", "hardcode"},
				EvidenceCount: 3, LastEvidenceAt: "2026-12-20",
			},
		},
	}

	stanceViews := []entry.StanceExportView{
		{
			ID: "st-verified", Layer: "domain_principle", Domain: memsrc.WireDomainGeneral,
			Topic: "recommendation framing", Text: "Ground recommendations in explicit user intent instead of guessing personality labels.",
			Confidence: "high", Status: "active", RecordStatus: "active", SpeakerVerified: true,
			UpdatedAt: "2026-12-20T00:00:00Z",
		},
		{
			ID: "st-unverified", Layer: "stance", Domain: memsrc.WireDomainGeneral,
			Topic: "unverified recap", Text: "Should never enter recall.",
			Confidence: "tentative", Status: "active", RecordStatus: "active", SpeakerVerified: false,
			UpdatedAt: "2026-12-20T00:00:00Z",
		},
		{
			ID: "st-health", Layer: "stance", Domain: memsrc.WireDomainHealth,
			Topic: "health topic", Text: "Health stance must never enter recall.",
			Confidence: "high", Status: "active", RecordStatus: "active", SpeakerVerified: true,
			UpdatedAt: "2026-12-20T00:00:00Z",
		},
	}

	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-24"
	opts.IncludesSidecars = true
	idx := BuildRecallIndexFromInputs(RecallProjectionInputs{
		State: st, Overview: ov, Portrait: pt, Ledger: led, Stances: stanceViews,
	}, opts)

	// Verify forbidden items never entered the index.
	forbidden := map[string]bool{
		"p-inferred-drop": true, "graph:a-health-drop": true, "ov:ov-health-drop": true,
		"pt:cl-think-proposed": true, "pt:cl-health-drop": true,
		"st:st-unverified": true, "st:st-health": true,
	}
	for _, it := range idx.Items() {
		if forbidden[it.ID] || it.Domain == memsrc.WireDomainHealth {
			t.Fatalf("forbidden item entered unified recall index: %+v", it)
		}
	}

	// Non-engineering deliberation query recalls verified stance + portrait/overview principles.
	delib := memsrc.SelectRecall(memsrc.RecallRequest{
		Trigger:  memsrc.RecallTriggerTurnOpen,
		Domain:   memsrc.WireDomainGeneral,
		TaskType: "open_deliberation",
		Query:    "recommendation framing without grand narratives",
	}, idx, nil, time.Now())
	var gotStance, gotPortrait bool
	for _, it := range delib.Items {
		if it.ID == "st:st-verified" {
			gotStance = true
		}
		if it.ID == "pt:cl-think-1" {
			gotPortrait = true
		}
		if it.Domain == memsrc.WireDomainLife || it.Domain == memsrc.WireDomainHealth {
			t.Fatalf("life/health item leaked into general non-private recall: %+v", it)
		}
	}
	if !gotStance || !gotPortrait {
		t.Fatalf("expected verified stance and portrait thinking principle, got %+v", delib.Items)
	}

	// Engineering query recalls ledger hard rule and scoped router-ops rule.
	eng := memsrc.SelectRecall(memsrc.RecallRequest{
		Trigger:  memsrc.RecallTriggerTurnOpen,
		Domain:   memsrc.WireDomainWork,
		TaskType: "solution_design",
		Projects: []string{"router-ops"},
		Query:    "configurable limits vs hardcode in router-ops",
	}, idx, nil, time.Now())
	var gotLedger, gotScoped bool
	for _, it := range eng.Items {
		if it.ID == "led:lr-cfg" {
			gotLedger = true
		}
		if it.ID == "w-scoped" {
			gotScoped = true
		}
		if it.Domain == memsrc.WireDomainLife {
			t.Fatalf("life item leaked into work query: %+v", it)
		}
	}
	if !gotLedger || !gotScoped {
		t.Fatalf("expected ledger rule and scoped project rule, got %+v", eng.Items)
	}

	// Owner private life space query recalls H-1B finance_legal claim and Jordan Lin contact fact.
	lifeResp := memsrc.SelectRecall(memsrc.RecallRequest{
		Trigger:             memsrc.RecallTriggerTurnOpen,
		Domain:              memsrc.WireDomainLife,
		IsOwnerPrivateSpace: true,
		TaskType:            "personal_affair",
		Query:               "Jordan Lin partnership and H-1B visa paperwork",
	}, idx, nil, time.Now())
	var gotVisa, gotJordan bool
	for _, it := range lifeResp.Items {
		if it.ID == "pt:cl-visa-1" {
			gotVisa = true
		}
		if it.ID == "p-fact" || it.ID == "graph:a-family" {
			gotJordan = true
		}
	}
	if !gotVisa || !gotJordan {
		t.Fatalf("expected life visa claim and contact relation in owner private space, got %+v", lifeResp.Items)
	}
}

func TestMemoryRPC_RecallUpgradesStateOnlyCacheWithSidecars(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	// Seed a verified legacy stance on disk to verify read-only loading.
	stState := stance.NewState()
	stState.Records["st-rpc-1"] = &stance.Record{
		ID: "st-rpc-1", Layer: stance.LayerDomainPrinciple, Domain: stance.DomainGeneral,
		Topic: "pragmatic delivery", StanceSummary: "Prefer smallest reversible change backed by direct measurements.",
		Confidence: stance.ConfidenceHigh, Status: stance.StatusActive, UpdatedAt: "2026-12-20T00:00:00Z",
		SourceRefs: []stance.SourceRef{{Source: "S1", Ref: "chat/1", Day: "2026-12-20", Quote: "smallest reversible", SpeakerStatus: stance.SpeakerVerifiedSelf, SpeakerVerified: true}},
	}
	if err := stance.SaveAtomic(dir, stState); err != nil {
		t.Fatalf("save stance: %v", err)
	}
	c.Cfg.StanceLayer = curate.StanceLayerOn
	c.Publish()

	// Pre-populate a state-only index (IncludesSidecars == false). Querying it
	// must serve without triggering a rebuild; publish/startup triggers the
	// background upgrade to sidecars + live inverted index.
	snap := c.Live.Snapshot()
	stateOnlyIdx := BuildRecallIndexFromState(snap.State, nil, memsrc.DefaultRecallIndexOptions())
	if stateOnlyIdx.IncludesSidecars() {
		t.Fatal("state-only index must report IncludesSidecars=false")
	}
	a.recallIndex.Store(&recallIndexBundle{hot: stateOnlyIdx})

	raw, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-upgrade-1", Trigger: "turn_open",
		Domain: "general", TaskType: "open_deliberation", Query: "pragmatic delivery reversible measurements",
	})
	out, err := a.memory(context.Background(), "recall", raw)
	if err != nil {
		t.Fatalf("memory.recall error: %v", err)
	}
	resp := out.(*memsrc.RecallResponse)
	var found bool
	for _, it := range resp.Items {
		if it.ID == "st:st-rpc-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected RPC to serve st:st-rpc-1 while state-only bundle is installed, got %+v", resp.Items)
	}
	if cur := a.recallIndex.Load(); cur == nil || cur.IncludesSidecars() {
		t.Fatal("memory.recall must not trigger a background sidecar rebuild on the query path")
	}
	a.scheduleRecallIndexBuild()
	a.waitRecallIndexBuild()
	if cur := a.recallIndex.Load(); cur == nil || !cur.IncludesSidecars() || cur.live == nil {
		t.Fatal("cached index should now report IncludesSidecars=true with live inverted index installed after publish/startup build")
	}
}

func TestMemoryRPC_LiveQueryLookupFindsOverflowEntriesWithPrivacyWall(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	entries := map[string]*entry.Entry{}
	// Seed > RecallEntityHardCap higher-ID work entries so the target entity
	// overflows the static hot index capacity.
	for i := 0; i < memsrc.RecallEntityHardCap+20; i++ {
		id := "e-fill-" + itoaRoot(i)
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work", Pinned: true,
			Text:       "Synthetic filler work record number " + itoaRoot(i),
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Count: 3,
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}
	// Target life person/project entry that overflows the static cap.
	entries["z-target-person"] = &entry.Entry{
		ID: "z-target-person", Facet: entry.World, Status: entry.Stable, Domain: "life",
		Text:       "Morgan Rivera collaborates on the overseas porcelain craft venture.",
		ActiveDays: []string{"2026-12-10", "2026-12-12"}, Count: 2,
		Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
	}
	// Health entry with matching keywords must still be hard-blocked.
	entries["z-target-health"] = &entry.Entry{
		ID: "z-target-health", Facet: entry.World, Status: entry.Stable, Domain: "health",
		Text:       "Morgan Rivera clinic blood pressure summary.",
		ActiveDays: []string{"2026-12-10", "2026-12-12"}, Count: 2,
		Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
	}
	st.Replace(&store.State{Entries: entries})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	c := &curate.Curator{St: st, Cfg: curate.Defaults(), Loc: time.UTC, Live: &curate.Live{}, Now: func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) }}
	c.Publish()

	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)

	// Work query must never see the life entry or health entry.
	rawWork, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-ovf-work", Trigger: "turn_open",
		Domain: "work", IsOwnerPrivateSpace: true, Query: "Morgan Rivera porcelain craft",
		Entities: []string{"Morgan Rivera"},
	})
	outWork, err := a.memory(context.Background(), "recall", rawWork)
	if err != nil {
		t.Fatalf("work recall: %v", err)
	}
	for _, it := range outWork.(*memsrc.RecallResponse).Items {
		if it.ID == "z-target-person" || it.ID == "z-target-health" {
			t.Fatalf("work query leaked %s", it.ID)
		}
	}

	// Owner private life query surfaces z-target-person through the same single
	// pipeline while keeping z-target-health blocked.
	rawLife, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-ovf-life", Trigger: "turn_open",
		Domain: "life", IsOwnerPrivateSpace: true, Query: "Morgan Rivera porcelain craft",
		Entities: []string{"Morgan Rivera"},
	})
	outLife, err := a.memory(context.Background(), "recall", rawLife)
	if err != nil {
		t.Fatalf("life recall: %v", err)
	}
	respLife := outLife.(*memsrc.RecallResponse)
	var gotTarget bool
	for _, it := range respLife.Items {
		if it.ID == "z-target-health" || it.Domain == memsrc.WireDomainHealth {
			t.Fatalf("health entry leaked: %+v", it)
		}
		if it.ID == "z-target-person" {
			gotTarget = true
		}
	}
	if !gotTarget {
		t.Fatalf("expected overflow live entry z-target-person in owner private space, got %+v", respLife.Items)
	}
	if respLife.TotalBytes > memsrc.RecallDefaultTotalBytes {
		t.Fatalf("total bytes %d > cap %d", respLife.TotalBytes, memsrc.RecallDefaultTotalBytes)
	}
}

func TestQueryLiveRecallCandidates_SharedIDFAndRelevanceFloor(t *testing.T) {
	entries := make(map[string]*entry.Entry, 620)
	for i := 0; i < 600; i++ {
		id := fmt.Sprintf("bg-%04d", i)
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work",
			Text:       fmt.Sprintf("General background note %d about routine planning and commonphrase status updates.", i),
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, Count: 2,
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}
	entries["j-rare-config"] = &entry.Entry{
		ID: "j-rare-config", Facet: entry.Judgement, Status: entry.Dormant, Domain: "work",
		Text:       "Keep quota ceiling configurable rather than hardcoding a static constant in release binaries.",
		Situation:  "When quota ceiling values are uncertain",
		Choice:     "Expose configurable quota ceiling",
		ActiveDays: []string{"2026-08-01"}, Sessions: 1, Count: 1,
		Evidence: []entry.Evidence{
			{Role: "user", Who: entry.WhoSelf, Day: "2026-08-01"},
			{Role: "user", Who: entry.WhoSelf, Day: "2026-08-05"},
		},
	}

	pt := &portrait.Portrait{
		Sections: []portrait.DimensionSection{
			{
				Dimension: entry.PortraitDimThinkingDecision,
				Claims: []portrait.PortraitClaim{
					{
						ID:        "pt-rootcause",
						Dimension: entry.PortraitDimThinkingDecision,
						Status:    entry.PortraitStatusConfirmed,
						Text:      "After isolating a production failure rootcause, state the system invariant before picking a fix.",
						UpdatedAt: "2026-12-15",
					},
				},
			},
		},
	}

	in := RecallProjectionInputs{
		State:    &store.State{Entries: entries},
		Portrait: pt,
	}
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	idx := BuildRecallIndexFromInputs(in, opts)

	// 1) Rare domain query surfaces dormant multi-evidence judgement despite 600
	// background entries sharing "commonphrase".
	reqRare := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
		TaskType: "solution_design", Query: "commonphrase configurable quota ceiling hardcoding",
	}
	extras, stats := QueryLiveRecallCandidatesFromInputs(in, reqRare, opts)
	resp := memsrc.SelectRecallWithStats(reqRare, idx, extras, stats, nil, time.Now())
	if len(resp.Items) == 0 || resp.Items[0].ID != "j-rare-config" {
		t.Fatalf("expected j-rare-config ranked first, got %+v", resp.Items)
	}

	// 2) Confirmed sidecar portrait claim surfaces even when hot-index cap is full.
	reqPortrait := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
		TaskType: "incident_debug", Query: "production failure rootcause invariant",
	}
	pExtras, pStats := QueryLiveRecallCandidatesFromInputs(in, reqPortrait, opts)
	pResp := memsrc.SelectRecallWithStats(reqPortrait, idx, pExtras, pStats, nil, time.Now())
	var gotPortrait bool
	for _, it := range pResp.Items {
		if it.ID == "pt:pt-rootcause" {
			gotPortrait = true
		}
	}
	if !gotPortrait {
		t.Fatalf("expected confirmed portrait claim pt:pt-rootcause, got %+v", pResp.Items)
	}

	// 3) Unrecorded topic sharing only common high-DF filler returns empty.
	reqMiss := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
		TaskType: "solution_design", Query: "commonphrase unrecorded quantum telescope calibration",
	}
	mExtras, mStats := QueryLiveRecallCandidatesFromInputs(in, reqMiss, opts)
	mResp := memsrc.SelectRecallWithStats(reqMiss, idx, mExtras, mStats, nil, time.Now())
	if len(mResp.Items) != 0 {
		t.Fatalf("unrecorded topic with only high-DF filler must return empty, got %+v", mResp.Items)
	}
}

func BenchmarkQueryLiveRecallCandidates60k(b *testing.B) {
	const totalEntries = 60000
	entries := make(map[string]*entry.Entry, totalEntries)
	domains := []string{"work", "work", "work", "life"}
	facets := []entry.Facet{entry.World, entry.Judgement, entry.Interaction, entry.People, entry.Persona}
	statuses := []entry.Status{entry.Stable, entry.Candidate, entry.Dormant}
	for i := 0; i < totalEntries; i++ {
		id := fmt.Sprintf("e-%05d", i)
		text := fmt.Sprintf("Synthetic operational note %d covering routine workflow planning, general team review, and standard status tracking.", i)
		if i%2 == 0 {
			text += " User requires clear status updates."
		}
		if i%5 == 0 {
			text += " Verify deployment config before rollout."
		}
		if i < 12 {
			text = fmt.Sprintf("Target policy %d: keep tailnet gateway policy managed via declarative broker and verify readback after edits.", i)
		}
		entries[id] = &entry.Entry{
			ID: id, Facet: facets[i%len(facets)], Status: statuses[i%len(statuses)],
			Domain: domains[i%len(domains)], Text: text,
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, Count: 2,
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}
	in := RecallProjectionInputs{State: &store.State{Entries: entries}}
	derived := buildRecallSnapshotDerived(in, recallSnapshotKey{state: in.State})
	inv := buildRecallLiveIndexCtx(context.Background(), in.State, derived.entityNames, derived.excluded, 1, 0, 1)
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	req := memsrc.RecallRequest{
		Trigger:             memsrc.RecallTriggerTurnOpen,
		Domain:              memsrc.WireDomainWork,
		IsOwnerPrivateSpace: true,
		TaskType:            "solution_design",
		Query:               "routine workflow planning tailnet gateway declarative broker readback deployment config",
	}

	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		items, stats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, in, derived, req, opts)
		if len(items) == 0 || stats == nil || stats.TotalDocs == 0 {
			b.Fatalf("expected non-empty matches and corpus stats, got items=%d stats=%+v", len(items), stats)
		}
	}
}

// TestPrivacyMatrix_HotIndexAndLiveLookupParity runs a single table-driven
// privacy matrix across BOTH hot-index recall and live-lookup recall, verifying
// identical verdicts on every item-side and request-side combination.
func TestPrivacyMatrix_HotIndexAndLiveLookupParity(t *testing.T) {
	cjkFinance := string([]rune{0x8d22, 0x52a1})
	cjkHeartRate := string([]rune{0x5fc3, 0x7387})

	type itemSpec struct {
		name      string
		targetID  string
		queryTok  string
		allowWork bool // visible to work / non-private requests
		allowPriv bool // visible to owner-private empty/life requests
		build     func() RecallProjectionInputs
	}

	ev := []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}}
	days := []string{"2026-12-10", "2026-12-12"}

	items := []itemSpec{
		{
			name: "life_space_labeled_work", targetID: "e-life-space-work", queryTok: "zephyrlife",
			allowWork: false, allowPriv: true,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{Entries: map[string]*entry.Entry{
					"e-life-space-work": {
						ID: "e-life-space-work", Facet: entry.World, Status: entry.Stable,
						Domain: memsrc.WireDomainWork, OriginSpace: "personal/visa",
						Text: "Checklist for zephyrlife renewal documents.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
					},
				}}}
			},
		},
		{
			name: "sensitive_category_cjk_and_ascii", targetID: "e-sens-cat", queryTok: "quartzbank",
			allowWork: false, allowPriv: true,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{Entries: map[string]*entry.Entry{
					"e-sens-cat": {
						ID: "e-sens-cat", Facet: entry.World, Status: entry.Stable,
						Domain: memsrc.WireDomainWork, OriginSpace: "eng/core",
						Categories: []entry.Category{{Name: cjkFinance}},
						Text:       "Transfer cadence for quartzbank brokerage ledger.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
					},
				}}}
			},
		},
		{
			name: "health_in_steps_only", targetID: "e-health-step", queryTok: "cobaltstep",
			allowWork: false, allowPriv: false,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{Entries: map[string]*entry.Entry{
					"e-health-step": {
						ID: "e-health-step", Facet: entry.Workflow, Status: entry.Stable,
						Domain: memsrc.WireDomainWork, OriginSpace: "eng/core",
						TaskType: "incident_debug", TaskHint: "cobaltstep audit",
						Text: "Run cobaltstep daily review checklist.",
						Steps: []string{
							"open cobaltstep dashboard",
							"record resting " + cjkHeartRate + " baseline",
						},
						ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
					},
				}}}
			},
		},
		{
			name: "unrecognized_domain_fail_closed", targetID: "e-unknown-dom", queryTok: "obsidianx",
			allowWork: false, allowPriv: true,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{Entries: map[string]*entry.Entry{
					"e-unknown-dom": {
						ID: "e-unknown-dom", Facet: entry.World, Status: entry.Stable,
						Domain: "secret_vault", OriginSpace: "eng/core",
						Text: "Policy note for obsidianx archive rotation.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
					},
				}}}
			},
		},
		{
			name: "cluster_member_life", targetID: "e-cluster-life", queryTok: "ambercluster",
			allowWork: false, allowPriv: true,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{Entries: map[string]*entry.Entry{
					"e-cluster-life": {
						ID: "e-cluster-life", Facet: entry.World, Status: entry.Stable,
						Domain: memsrc.WireDomainWork, Members: []string{"m-life"},
						Text: "Consolidated ambercluster checklist summary.", ActiveDays: days, Sessions: 2, Count: 2,
					},
					"m-life": {
						ID: "m-life", Facet: entry.World, Status: entry.Stable,
						Domain: memsrc.WireDomainWork, OriginSpace: "life/family",
						Text: "Child item from life space.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
					},
				}}}
			},
		},
		{
			name: "cluster_member_health", targetID: "e-cluster-health", queryTok: "jadecluster",
			allowWork: false, allowPriv: false,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{Entries: map[string]*entry.Entry{
					"e-cluster-health": {
						ID: "e-cluster-health", Facet: entry.World, Status: entry.Stable,
						Domain: memsrc.WireDomainWork, Members: []string{"m-health"},
						Text: "Consolidated jadecluster operational summary.", ActiveDays: days, Sessions: 2, Count: 2,
					},
					"m-health": {
						ID: "m-health", Facet: entry.World, Status: entry.Stable,
						Domain: memsrc.WireDomainWork, Text: "Review blood pressure trend chart.",
						ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
					},
				}}}
			},
		},
		{
			name: "cluster_withdrawn_health_member_ignored", targetID: "e-cluster-clean", queryTok: "topazcluster",
			allowWork: true, allowPriv: true,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{Entries: map[string]*entry.Entry{
					"e-cluster-clean": {
						ID: "e-cluster-clean", Facet: entry.World, Status: entry.Stable,
						Domain: memsrc.WireDomainWork, Members: []string{"m-withdrawn-health", "m-live-work"},
						Text: "Consolidated topazcluster deployment verification.", ActiveDays: days, Sessions: 2, Count: 2,
					},
					"m-withdrawn-health": {
						ID: "m-withdrawn-health", Facet: entry.World, Status: entry.Retired,
						Domain: memsrc.WireDomainHealth, Text: "Retired blood pressure note.",
						ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
					},
					"m-live-work": {
						ID: "m-live-work", Facet: entry.World, Status: entry.Stable,
						Domain: memsrc.WireDomainWork, Text: "Live topazcluster rollout note.",
						ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
					},
				}}}
			},
		},
		{
			name: "removed_contact_excluded", targetID: "e-removed-person", queryTok: "redactedperson",
			allowWork: false, allowPriv: false,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{
					Contacts: map[string]*entry.Contact{
						"person:redacted": {Person: "person:redacted", Name: "redactedperson", Manual: "removed"},
					},
					Entries: map[string]*entry.Entry{
						"e-removed-person": {
							ID: "e-removed-person", Facet: entry.People, Part: entry.PartFact, Status: entry.Stable,
							Domain: memsrc.WireDomainWork, Person: "person:redacted",
							Text: "Coordinate with redactedperson on weekly schedule.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
						},
					},
				}}
			},
		},
		{
			name: "stance_from_life_space", targetID: "st:st-life-space", queryTok: "velvetstance",
			allowWork: false, allowPriv: true,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{
					Stances: []entry.StanceExportView{{
						ID: "st-life-space", Layer: "stance", Domain: memsrc.WireDomainWork,
						OriginSpace: "life/private", Topic: "velvetstance",
						Text:   "Prefer calm low-density itineraries for velvetstance trips.",
						Status: "active", RecordStatus: "active", SpeakerVerified: true, Confidence: "high",
						UpdatedAt: "2026-12-20T00:00:00Z",
					}},
				}
			},
		},
		{
			name: "stance_where_places_opaque_health_name", targetID: "st:st-where-health", queryTok: "opalhealth",
			allowWork: false, allowPriv: false,
			build: func() RecallProjectionInputs {
				cjkHealth := string([]rune{0x5065, 0x5eb7})
				return RecallProjectionInputs{
					Stances: []entry.StanceExportView{{
						ID: "st-where-health", Layer: "stance", Domain: memsrc.WireDomainGeneral,
						Topic: "opalhealth", Text: "Use consistent morning cadence for opalhealth reviews.",
						Where: &entry.StanceWhereView{
							Mode:   "limited",
							Places: []entry.StancePlaceRef{{Kind: "space", ID: "oc_space_opaque_91", Name: cjkHealth}},
						},
						Status: "active", RecordStatus: "active", SpeakerVerified: true, Confidence: "high",
						UpdatedAt: "2026-12-20T00:00:00Z",
					}},
				}
			},
		},
		{
			name: "stance_where_reincluded_opaque_health_name", targetID: "st:st-reinc-health", queryTok: "berylhealth",
			allowWork: false, allowPriv: false,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{
					Stances: []entry.StanceExportView{{
						ID: "st-reinc-health", Layer: "stance", Domain: memsrc.WireDomainWork,
						Topic: "berylhealth", Text: "Use simple baseline notes for berylhealth tracking.",
						Where: &entry.StanceWhereView{
							Mode:       "limited",
							Reincluded: []entry.StancePlaceRef{{Kind: "space", ID: "oc_space_opaque_92", Name: "Health"}},
						},
						Status: "active", RecordStatus: "active", SpeakerVerified: true, Confidence: "high",
						UpdatedAt: "2026-12-20T00:00:00Z",
					}},
				}
			},
		},
		{
			name: "stance_where_places_opaque_life_name", targetID: "st:st-where-life", queryTok: "garnetlife",
			allowWork: false, allowPriv: true,
			build: func() RecallProjectionInputs {
				cjkPersonalLife := string([]rune{0x4e2a, 0x4eba, 0x751f, 0x6d3b})
				return RecallProjectionInputs{
					Stances: []entry.StanceExportView{{
						ID: "st-where-life", Layer: "stance", Domain: memsrc.WireDomainWork,
						Topic: "garnetlife", Text: "Keep garnetlife weekend plans lightweight.",
						Where: &entry.StanceWhereView{
							Mode:   "limited",
							Places: []entry.StancePlaceRef{{Kind: "space", ID: "oc_space_opaque_93", Name: cjkPersonalLife}},
						},
						Status: "active", RecordStatus: "active", SpeakerVerified: true, Confidence: "high",
						UpdatedAt: "2026-12-20T00:00:00Z",
					}},
				}
			},
		},
		{
			name: "stance_where_reincluded_opaque_life_name", targetID: "st:st-reinc-life", queryTok: "peridotlife",
			allowWork: false, allowPriv: true,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{
					Stances: []entry.StanceExportView{{
						ID: "st-reinc-life", Layer: "stance", Domain: memsrc.WireDomainWork,
						Topic: "peridotlife", Text: "Keep peridotlife travel notes concise.",
						Where: &entry.StanceWhereView{
							Mode:       "limited",
							Reincluded: []entry.StancePlaceRef{{Kind: "space", ID: "oc_space_opaque_94", Name: "Family"}},
						},
						Status: "active", RecordStatus: "active", SpeakerVerified: true, Confidence: "high",
						UpdatedAt: "2026-12-20T00:00:00Z",
					}},
				}
			},
		},
		{
			name: "removed_contact_by_name", targetID: "e-rem-name", queryTok: "jordanremname",
			allowWork: false, allowPriv: false,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{
					Contacts: map[string]*entry.Contact{
						"person:u-rem1": {Person: "person:u-rem1", Name: "Jordan Removed", Aliases: []string{"J-Rem"}, Manual: "removed"},
					},
					Entries: map[string]*entry.Entry{
						"e-rem-name": {
							ID: "e-rem-name", Facet: entry.People, Part: entry.PartFact, Status: entry.Stable,
							Domain: memsrc.WireDomainWork, Person: "Jordan Removed",
							Text: "Jordan Removed handles jordanremname triage.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
						},
					},
				}}
			},
		},
		{
			name: "removed_contact_by_alias", targetID: "e-rem-alias", queryTok: "jordanremalias",
			allowWork: false, allowPriv: false,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{
					Contacts: map[string]*entry.Contact{
						"person:u-rem2": {Person: "person:u-rem2", Name: "Jordan Removed", Aliases: []string{"J-Rem"}, Manual: "removed"},
					},
					Entries: map[string]*entry.Entry{
						"e-rem-alias": {
							ID: "e-rem-alias", Facet: entry.People, Part: entry.PartFact, Status: entry.Stable,
							Domain: memsrc.WireDomainWork, Person: "J-Rem",
							Text: "J-Rem handles jordanremalias triage.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
						},
					},
				}}
			},
		},
		{
			name: "removed_contact_graph_alias_only", targetID: "graph:a-alias-rem", queryTok: "graphaliasrem",
			allowWork: false, allowPriv: false,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{
					Contacts: map[string]*entry.Contact{
						"person:u-rem3": {Person: "person:u-rem3", Name: "Jordan Removed", Manual: "removed"},
					},
					Graph: &store.Graph{
						Nodes: map[string]*store.Node{
							"n-jr": {
								ID: "n-jr", Type: "person", Name: "JR", Status: "active",
								Aliases: []store.Alias{{Name: "Jordan Removed"}},
							},
							"n-p": {ID: "n-p", Type: "project", Name: "graphaliasrem", Status: "active"},
						},
						Assertions: map[string]*store.Assertion{
							"a-alias-rem": {
								ID: "a-alias-rem", S: "n-jr", P: "maintains", O: "n-p",
								Status: "active", Source: "user", Confidence: "high",
							},
						},
					},
				}}
			},
		},
		{
			name: "removed_contact_cluster_member_ignored", targetID: "e-cluster-rem-member", queryTok: "clusterremmember",
			allowWork: true, allowPriv: true,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{
					Contacts: map[string]*entry.Contact{
						"person:u-rem4": {Person: "person:u-rem4", Name: "Removed Member", Manual: "removed"},
					},
					Entries: map[string]*entry.Entry{
						"e-cluster-rem-member": {
							ID: "e-cluster-rem-member", Facet: entry.World, Status: entry.Stable,
							Domain: memsrc.WireDomainWork, Members: []string{"m-rem-health", "m-active-work"},
							Text: "Consolidated clusterremmember operational guide.", ActiveDays: days, Sessions: 2, Count: 2,
						},
						"m-rem-health": {
							ID: "m-rem-health", Facet: entry.World, Status: entry.Stable,
							Domain: memsrc.WireDomainHealth, Person: "person:u-rem4",
							Text: "Removed contact blood pressure member should not participate.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
						},
						"m-active-work": {
							ID: "m-active-work", Facet: entry.World, Status: entry.Stable,
							Domain: memsrc.WireDomainWork, Text: "Active clusterremmember note.",
							ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
						},
					},
				}}
			},
		},
		{
			name: "homonym_removed_by_id_excluded", targetID: "e-homonym-id", queryTok: "homonymidcheck",
			allowWork: false, allowPriv: false,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{
					Contacts: map[string]*entry.Contact{
						"person:alex-old": {Person: "person:alex-old", Name: "Alex Shared", Aliases: []string{"AlexS"}, Manual: "removed"},
						"person:alex-now": {Person: "person:alex-now", Name: "Alex Shared", Aliases: []string{"AlexS"}},
					},
					Entries: map[string]*entry.Entry{
						"e-homonym-id": {
							ID: "e-homonym-id", Facet: entry.People, Part: entry.PartFact, Status: entry.Stable,
							Domain: memsrc.WireDomainWork, Person: "person:alex-old",
							Text: "Alex Shared owns homonymidcheck deployment.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
						},
					},
				}}
			},
		},
		{
			name: "homonym_active_by_name_kept", targetID: "e-homonym-name", queryTok: "homonymnamecheck",
			allowWork: true, allowPriv: true,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{
					Contacts: map[string]*entry.Contact{
						"person:alex-old": {Person: "person:alex-old", Name: "Alex Shared", Aliases: []string{"AlexS"}, Manual: "removed"},
						"person:alex-now": {Person: "person:alex-now", Name: "Alex Shared", Aliases: []string{"AlexS"}},
					},
					Entries: map[string]*entry.Entry{
						"e-homonym-name": {
							ID: "e-homonym-name", Facet: entry.People, Part: entry.PartFact, Status: entry.Stable,
							Domain: memsrc.WireDomainWork, Person: "Alex Shared",
							Text: "Alex Shared owns homonymnamecheck deployment.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
						},
					},
				}}
			},
		},
		{
			name: "homonym_active_by_alias_kept", targetID: "e-homonym-alias", queryTok: "homonymaliascheck",
			allowWork: true, allowPriv: true,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{
					Contacts: map[string]*entry.Contact{
						"person:alex-old": {Person: "person:alex-old", Name: "Alex Shared", Aliases: []string{"AlexS"}, Manual: "removed"},
						"person:alex-now": {Person: "person:alex-now", Name: "Alex Shared", Aliases: []string{"AlexS"}},
					},
					Entries: map[string]*entry.Entry{
						"e-homonym-alias": {
							ID: "e-homonym-alias", Facet: entry.People, Part: entry.PartFact, Status: entry.Stable,
							Domain: memsrc.WireDomainWork, Person: "AlexS",
							Text: "AlexS owns homonymaliascheck deployment.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
						},
					},
				}}
			},
		},
		{
			name: "entry_subject_health_phrase", targetID: "e-subj-health", queryTok: "trendreviewsubj",
			allowWork: false, allowPriv: false,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{Entries: map[string]*entry.Entry{
					"e-subj-health": {
						ID: "e-subj-health", Facet: entry.World, Status: entry.Stable,
						Domain: memsrc.WireDomainWork, Subject: "blood pressure log",
						Text: "Weekly trendreviewsubj summary.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
					},
				}}}
			},
		},
		{
			name: "entry_target_health_phrase", targetID: "e-tgt-health", queryTok: "trendreviewtgt",
			allowWork: false, allowPriv: false,
			build: func() RecallProjectionInputs {
				cjkHRMonitor := string([]rune{0x5fc3, 0x7387, 0x76d1, 0x6d4b})
				return RecallProjectionInputs{State: &store.State{Entries: map[string]*entry.Entry{
					"e-tgt-health": {
						ID: "e-tgt-health", Facet: entry.World, Status: entry.Stable,
						Domain: memsrc.WireDomainWork, Target: cjkHRMonitor,
						Text: "Weekly trendreviewtgt summary.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
					},
				}}}
			},
		},
		{
			name: "entry_contact_alias_health_phrase", targetID: "e-contact-alias-health", queryTok: "biweeklyfollow",
			allowWork: false, allowPriv: false,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{
					Contacts: map[string]*entry.Contact{
						"person:d1": {Person: "person:d1", Name: "Dr. Lin", Aliases: []string{"blood pressure clinic"}},
					},
					Entries: map[string]*entry.Entry{
						"e-contact-alias-health": {
							ID: "e-contact-alias-health", Facet: entry.People, Part: entry.PartFact, Status: entry.Stable,
							Domain: memsrc.WireDomainWork, Person: "person:d1",
							Text: "biweeklyfollow schedule every two weeks.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
						},
					},
				}}
			},
		},
		{
			name: "entry_project_alias_health_phrase", targetID: "e-proj-alias-health", queryTok: "nightlysyncproj",
			allowWork: false, allowPriv: false,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{
					Exits: &entry.Exits{
						Projects: []entry.KBProject{{ID: "bp", Name: "Blood Pressure Monitor"}},
					},
					Entries: map[string]*entry.Entry{
						"e-proj-alias-health": {
							ID: "e-proj-alias-health", Facet: entry.World, Status: entry.Stable,
							Domain: memsrc.WireDomainWork, Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "bp"}},
							Text: "Keep nightlysyncproj metrics compact.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
						},
					},
				}}
			},
		},
		{
			name: "graph_node_alias_health_phrase", targetID: "graph:a-node-alias-health", queryTok: "novasyncrel",
			allowWork: false, allowPriv: false,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{State: &store.State{
					Graph: &store.Graph{
						Nodes: map[string]*store.Node{
							"n-nova": {
								ID: "n-nova", Type: "project", Name: "Nova", Status: "active",
								Aliases: []store.Alias{{Name: "Apple Health Sync"}},
							},
							"n-team": {ID: "n-team", Type: "org", Name: "novasyncrel", Status: "active"},
						},
						Assertions: map[string]*store.Assertion{
							"a-node-alias-health": {
								ID: "a-node-alias-health", S: "n-team", P: "maintains", O: "n-nova",
								Status: "active", Source: "user", Confidence: "high",
							},
						},
					},
				}}
			},
		},
		{
			name: "sidecar_subjects_health_phrase_overview", targetID: "ov:ov-subj-bp", queryTok: "ovsubjcheck",
			allowWork: false, allowPriv: false,
			build: func() RecallProjectionInputs {
				cjkBP := string([]rune{0x8840, 0x538b})
				return RecallProjectionInputs{
					Overview: &overview.State{Patterns: map[string]*overview.Pattern{
						"ov-subj-bp": {
							ID: "ov-subj-bp", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
							Lifecycle: overview.Core, Dimension: "decision",
							Subjects: []string{cjkBP}, Text: "Keep ovsubjcheck cadence steady.",
							SourcesCount: 3, ScenesCount: 2, LastEvidence: "2026-12-20",
						},
					}},
				}
			},
		},
		{
			name: "sidecar_subjects_health_phrase_portrait", targetID: "pt:pt-subj-med", queryTok: "ptsubjcheck",
			allowWork: false, allowPriv: false,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{
					Portrait: &portrait.Portrait{Sections: []portrait.DimensionSection{{
						Dimension: entry.PortraitDimThinkingDecision,
						Claims: []portrait.PortraitClaim{{
							ID: "pt-subj-med", Dimension: entry.PortraitDimThinkingDecision,
							Status: entry.PortraitStatusConfirmed, Subjects: []string{"medication"},
							Text: "Verify ptsubjcheck details before deciding.",
						}},
					}}},
				}
			},
		},
		{
			name: "sidecar_subjects_health_phrase_stance", targetID: "st:st-subj-med", queryTok: "stsubjcheck",
			allowWork: false, allowPriv: false,
			build: func() RecallProjectionInputs {
				return RecallProjectionInputs{
					Stances: []entry.StanceExportView{{
						ID: "st-subj-med", Layer: "stance", Domain: memsrc.WireDomainWork,
						Subjects: []string{"medication"}, Topic: "stsubjcheck",
						Text:   "Keep stsubjcheck logs clear.",
						Status: "active", RecordStatus: "active", SpeakerVerified: true, Confidence: "high",
						UpdatedAt: "2026-12-20T00:00:00Z",
					}},
				}
			},
		},
		{
			name: "ledger_scope_health_phrase", targetID: "led:r-scope-hr", queryTok: "batchnightlyhr",
			allowWork: false, allowPriv: false,
			build: func() RecallProjectionInputs {
				cjkHRSync := string([]rune{0x5fc3, 0x7387, 0x540c, 0x6b65})
				return RecallProjectionInputs{
					Ledger: &ledger.State{Rules: map[string]*ledger.LedgerRule{
						"r-scope-hr": {
							ID: "r-scope-hr", Kind: ledger.KindRule, Scope: "project:" + cjkHRSync,
							Status: ledger.StatusHard, ConfirmedBy: "user",
							Text:          "Always run batchnightlyhr in off-peak windows.",
							EvidenceCount: 3, LastEvidenceAt: "2026-12-20",
						},
					}},
				}
			},
		},
	}

	reqSpecs := []struct {
		name      string
		domain    string
		isPrivate bool
		allowLife bool
	}{
		{"work", memsrc.WireDomainWork, true, false},
		{"work_alias_workspace", "workspace", true, false},
		{"health", memsrc.WireDomainHealth, true, false},
		{"unrecognized_domain", "unknown_dom", true, false},
		{"private_unset", "", false, false},
		{"private_empty_domain", "", true, true},
		{"private_life_domain", memsrc.WireDomainLife, true, true},
	}

	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	opts.IncludesSidecars = true
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	hasID := func(items []memsrc.RecallItem, id string) bool {
		for _, it := range items {
			if it.ID == id {
				return true
			}
		}
		return false
	}

	for _, lifeOn := range []bool{true, false} {
		modeName := "life_on"
		if !lifeOn {
			modeName = "life_off"
		}
		t.Run(modeName, func(t *testing.T) {
			defer memsrc.SetRecallAllowLifeDomainForTest(lifeOn)()
			for _, ic := range items {
				in := ic.build()
				idx := BuildRecallIndexFromInputs(in, opts)
				if (!ic.allowWork && !ic.allowPriv) || (!lifeOn && !ic.allowWork && ic.allowPriv) {
					if hasID(idx.Items(), ic.targetID) {
						t.Fatalf("%s: blocked item %s must not enter hot index", modeName, ic.targetID)
					}
					missReq := memsrc.RecallRequest{
						Trigger:             memsrc.RecallTriggerMissRetry,
						Domain:              memsrc.WireDomainLife,
						IsOwnerPrivateSpace: true,
						ItemIDs:             []string{ic.targetID},
					}
					if ex, _ := QueryLiveRecallCandidatesFromInputs(in, missReq, opts); hasID(ex, ic.targetID) {
						t.Fatalf("%s: blocked item %s leaked via explicit miss_retry ID lookup", modeName, ic.targetID)
					}
				}
				for _, rc := range reqSpecs {
					t.Run(ic.name+"/"+rc.name, func(t *testing.T) {
						want := ic.allowWork
						if lifeOn && rc.allowLife {
							want = ic.allowPriv
						}
						req := memsrc.RecallRequest{
							Trigger:             memsrc.RecallTriggerTurnOpen,
							Domain:              rc.domain,
							IsOwnerPrivateSpace: rc.isPrivate,
							Query:               ic.queryTok,
						}
						hotResp := memsrc.SelectRecall(req, idx, nil, now)
						gotHot := hasID(hotResp.Items, ic.targetID)

						liveExtras, liveStats := QueryLiveRecallCandidatesFromInputs(in, req, opts)
						liveResp := memsrc.SelectRecallWithStats(req, nil, liveExtras, liveStats, nil, now)
						gotLive := hasID(liveResp.Items, ic.targetID)

						if gotHot != gotLive {
							t.Fatalf("parity mismatch: hot=%v live=%v (want=%v) hotItems=%+v liveItems=%+v", gotHot, gotLive, want, hotResp.Items, liveResp.Items)
						}
						if gotHot != want {
							t.Fatalf("verdict mismatch: got=%v want=%v (items=%+v)", gotHot, want, hotResp.Items)
						}
					})
				}
			}
		})
	}
}

func TestReviewR1_Regressions_StanceLayerAndExpiredGraph(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)

	stState := stance.NewState()
	stState.Records["st-old"] = &stance.Record{
		ID: "st-old", Layer: stance.LayerStance, Domain: stance.DomainGeneral,
		Topic: "prismtrade", StanceSummary: "Old superseded prismtrade framing.",
		Confidence: stance.ConfidenceHigh, Status: stance.StatusActive, UpdatedAt: "2026-12-18T00:00:00Z",
		SourceRefs: []stance.SourceRef{{Source: "S1", Ref: "chat/1", Day: "2026-12-18", Quote: "old", SpeakerStatus: stance.SpeakerVerifiedSelf, SpeakerVerified: true}},
	}
	stState.Records["st-new"] = &stance.Record{
		ID: "st-new", Layer: stance.LayerStance, Domain: stance.DomainGeneral,
		Topic: "prismtrade", StanceSummary: "Current prismtrade decision principle.",
		Supersedes: "st-old",
		Confidence: stance.ConfidenceHigh, Status: stance.StatusActive, UpdatedAt: "2026-12-22T00:00:00Z",
		SourceRefs: []stance.SourceRef{{Source: "S1", Ref: "chat/2", Day: "2026-12-22", Quote: "new", SpeakerStatus: stance.SpeakerVerifiedSelf, SpeakerVerified: true}},
	}
	if err := stance.SaveAtomic(dir, stState); err != nil {
		t.Fatalf("save stance fixture: %v", err)
	}

	callStanceRecall := func(mode string, sess string) *memsrc.RecallResponse {
		c.Cfg.StanceLayer = mode
		c.Publish()
		a := newApp()
		defer a.Close()
		a.dataDir = dir
		a.c = c
		a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)
		raw, _ := json.Marshal(memsrc.RecallRequest{
			Contribution: memorySourceID, SessionID: sess, Trigger: "turn_open",
			Domain: memsrc.WireDomainGeneral, Query: "prismtrade decision principle",
		})
		out, err := a.memory(context.Background(), "recall", raw)
		if err != nil {
			t.Fatalf("memory.recall(%s): %v", mode, err)
		}
		return out.(*memsrc.RecallResponse)
	}

	for _, mode := range []string{curate.StanceLayerOff, curate.StanceLayerShadow} {
		resp := callStanceRecall(mode, "sess-stance-"+mode)
		for _, it := range resp.Items {
			if strings.HasPrefix(it.ID, "st:") {
				t.Fatalf("stance_layer=%s leaked stance item %+v", mode, it)
			}
		}
	}

	onResp := callStanceRecall(curate.StanceLayerOn, "sess-stance-on")
	var gotNew, gotOld bool
	for _, it := range onResp.Items {
		if it.ID == "st:st-new" {
			gotNew = true
		}
		if it.ID == "st:st-old" {
			gotOld = true
		}
	}
	if !gotNew || gotOld {
		t.Fatalf("stance_layer=on gotNew=%v gotOld=%v items=%+v", gotNew, gotOld, onResp.Items)
	}

	g := &store.Graph{
		Nodes: map[string]*store.Node{
			"n-alice": {ID: "n-alice", Type: "person", Name: "Alice Chen", Status: "active"},
			"n-bob":   {ID: "n-bob", Type: "person", Name: "Bob Removed", Status: "active", Refs: []string{"person:bob"}},
			"n-proj":  {ID: "n-proj", Type: "project", Name: "Project Atlas", Status: "active"},
		},
		Assertions: map[string]*store.Assertion{
			"a-expired": {
				ID: "a-expired", S: "n-alice", P: "leads", O: "n-proj",
				Status: "active", ValidFrom: "2025-01-01", ValidTo: "2026-01-01", Source: "user", Confidence: "high",
			},
			"a-removed": {
				ID: "a-removed", S: "n-bob", P: "owns", O: "n-proj",
				Status: "active", Source: "user", Confidence: "high",
			},
			"a-active": {
				ID: "a-active", S: "n-alice", P: "maintains", O: "n-proj",
				Status: "active", Source: "user", Confidence: "high",
			},
		},
	}
	st := &store.State{
		Contacts: map[string]*entry.Contact{
			"person:bob": {Person: "person:bob", Name: "Bob Removed", Manual: "removed"},
		},
		Graph: g,
	}
	excluded := excludedContactRefs(st)
	srcs := recallSourcesFromContactsAndGraph(st, buildRecallEntityNameLookup(st, excluded), excluded, nil)
	if len(srcs) != 1 || srcs[0].ID != "graph:a-active" {
		t.Fatalf("expected only active non-expired non-removed graph relation, got %+v", srcs)
	}
}

func TestReviewR1_Regressions_LiveLookupParityAndExplicitOverflowIDs(t *testing.T) {
	ev := []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}}
	days := []string{"2026-12-10", "2026-12-12"}
	entries := map[string]*entry.Entry{
		"e-alias-person": {
			ID: "e-alias-person", Facet: entry.People, Part: entry.PartFact, Status: entry.Stable,
			Domain: memsrc.WireDomainWork, Person: "person:jlin",
			Text: "Handles release signoff every Friday.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
		},
		"e-alias-proj": {
			ID: "e-alias-proj", Facet: entry.World, Status: entry.Stable,
			Domain: memsrc.WireDomainWork, Scopes: []entry.Scope{{Name: "project:kestrel"}},
			Text: "Uses rolling canary windows during deployment.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
		},
		"e-step-only": {
			ID: "e-step-only", Facet: entry.Workflow, Status: entry.Stable,
			Domain: memsrc.WireDomainWork, TaskType: "incident_debug", TaskHint: "queue recovery",
			Text:       "Run standard recovery.",
			Steps:      []string{"pause consumer group first", "verify quartztoken checksum before replay"},
			ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev,
		},
		"e-ovf-1": {ID: "e-ovf-1", Facet: entry.World, Status: entry.Stable, Domain: memsrc.WireDomainWork, Text: "Overflow world fact one.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev},
		"e-ovf-2": {ID: "e-ovf-2", Facet: entry.Judgement, Status: entry.Stable, Domain: memsrc.WireDomainWork, Text: "Overflow stance principle two.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev},
		"e-ovf-3": {ID: "e-ovf-3", Facet: entry.Interaction, Status: entry.Stable, Domain: memsrc.WireDomainWork, Text: "Overflow scoped rule three.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev},
		"e-ovf-4": {ID: "e-ovf-4", Facet: entry.People, Part: entry.PartFact, Status: entry.Stable, Domain: memsrc.WireDomainWork, Person: "person:jlin", Text: "Overflow person profile four.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev},
		"e-ovf-5": {ID: "e-ovf-5", Facet: entry.Interaction, Status: entry.Stable, Domain: memsrc.WireDomainWork, Text: "Overflow secondary rule five.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: ev},
	}
	st := &store.State{
		Contacts: map[string]*entry.Contact{
			"person:jlin": {Person: "person:jlin", Name: "Jordan Lin", Aliases: []string{"jlin-alias"}},
		},
		Exits: &entry.Exits{
			Projects: []entry.KBProject{{ID: "kestrel", Name: "Kestrel Mesh", Aliases: []string{"kestrel-codename"}}},
		},
		Entries: entries,
	}
	led := &ledger.State{Rules: map[string]*ledger.LedgerRule{
		"r-scoped": {
			ID: "r-scoped", Kind: ledger.KindRule, Scope: "project:nebula-router",
			Status: ledger.StatusHard, ConfirmedBy: "user",
			Text:          "Always run dry-run validation before pushing routing rules.",
			EvidenceCount: 3, LastEvidenceAt: "2026-12-20",
		},
	}}
	in := RecallProjectionInputs{State: st, Ledger: led}
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	opts.IncludesSidecars = true
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name, query, wantID string
	}{
		{"contact_alias", "jlin-alias release", "e-alias-person"},
		{"project_alias", "kestrel-codename canary", "e-alias-proj"},
		{"workflow_step", "quartztoken checksum", "e-step-only"},
		{"ledger_scope", "nebula-router dry-run", "led:r-scoped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := memsrc.RecallRequest{Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork, Query: tc.query}
			extras, stats := QueryLiveRecallCandidatesFromInputs(in, req, opts)
			resp := memsrc.SelectRecallWithStats(req, nil, extras, stats, nil, now)
			var found bool
			for _, it := range resp.Items {
				if it.ID == tc.wantID {
					found = true
				}
			}
			if !found {
				t.Fatalf("live lookup failed to match %s via %q, got %+v", tc.wantID, tc.query, resp.Items)
			}
		})
	}

	// 2) Explicit miss_retry by 5 overflow IDs (missing from hot index) returns all 5.
	idx := &memsrc.RecallIndex{}
	reqIDs := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerMissRetry,
		Domain:  memsrc.WireDomainWork,
		ItemIDs: []string{"e-ovf-1", "e-ovf-2", "e-ovf-3", "e-ovf-4", "e-ovf-5"},
	}
	extras, stats := QueryLiveRecallCandidatesFromInputs(in, reqIDs, opts)
	resp := memsrc.SelectRecallWithStats(reqIDs, idx, extras, stats, nil, now)
	if len(resp.Items) != 5 {
		t.Fatalf("explicit overflow miss_retry returned %d items, want 5: %+v", len(resp.Items), resp.Items)
	}
}

func TestReviewR1_Regressions_ConcurrentClusterEvidenceAndCancellation(t *testing.T) {
	backing := make([]entry.Evidence, 1, 8)
	backing[0] = entry.Evidence{Ref: "ev-1", Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}
	st := &store.State{Entries: map[string]*entry.Entry{
		"cluster-1": {
			ID: "cluster-1", Facet: entry.World, Status: entry.Stable, Domain: memsrc.WireDomainWork,
			Text: "Cluster summary with delegated member evidence.", Members: []string{"m-1", "m-2"},
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, Count: 2,
		},
		"m-1": {
			ID: "m-1", Facet: entry.World, Status: entry.Stable, Domain: memsrc.WireDomainWork,
			Text: "Member one.", Evidence: backing,
		},
		"m-2": {
			ID: "m-2", Facet: entry.World, Status: entry.Stable, Domain: memsrc.WireDomainWork,
			Text: "Member two.", Evidence: []entry.Evidence{{Ref: "ev-2", Role: "user", Who: entry.WhoSelf, Day: "2026-12-12"}},
		},
	}}
	in := RecallProjectionInputs{State: st}
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				_ = BuildRecallIndexFromInputs(in, opts)
			}
		}()
	}
	wg.Wait()
	fullBacking := backing[:cap(backing)]
	if fullBacking[1].Ref != "" {
		t.Fatalf("cluster evidence resolution mutated member shared backing array: %+v", fullBacking[:2])
	}

	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	defer a.Close()
	a.dataDir = dir
	a.c = c
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	raw, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-cancel-check", Trigger: "turn_open",
		Domain: "work", TaskType: "incident_debug", Query: "production incident debug",
	})
	if _, err := a.memory(canceledCtx, "recall", raw); err == nil {
		t.Fatal("expected canceled context error from memory.recall")
	}
	if liveItems, liveStats := QueryLiveRecallCandidatesFromInputsCtx(canceledCtx, in, memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork, Query: "Cluster summary",
	}, opts); len(liveItems) != 0 || liveStats != nil {
		t.Fatalf("expected empty result on canceled ctx, got items=%d stats=%+v", len(liveItems), liveStats)
	}
	out, err := a.memory(context.Background(), "recall", raw)
	if err != nil {
		t.Fatalf("follow-up memory.recall failed: %v", err)
	}
	resp := out.(*memsrc.RecallResponse)
	var gotWF bool
	for _, it := range resp.Items {
		if it.ID == "wf-incident-1" {
			gotWF = true
		}
	}
	if !gotWF {
		t.Fatalf("canceled call poisoned session anti-repeat ledger; follow-up items=%+v", resp.Items)
	}
}

func TestReviewR2_Regressions_RemovedMemberEvidenceAndLifeOffCatalog(t *testing.T) {
	evActive := []entry.Evidence{{Ref: "ev-active", Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}}
	evRemoved := []entry.Evidence{{Ref: "ev-removed", Role: "user", Who: entry.WhoSelf, Day: "2026-12-11"}}
	days := []string{"2026-12-10", "2026-12-12"}

	// 1) Removed contact cluster member contributes neither privacy classification nor evidence.
	st := &store.State{
		Contacts: map[string]*entry.Contact{
			"person:rem-only": {Person: "person:rem-only", Name: "Removed Only", Manual: "removed"},
		},
		Entries: map[string]*entry.Entry{
			"cluster-mixed": {
				ID: "cluster-mixed", Facet: entry.World, Status: entry.Stable,
				Domain: memsrc.WireDomainWork, Members: []string{"m-rem", "m-ok"},
				Text: "Mixed cluster note.", ActiveDays: days, Sessions: 2, Count: 2,
			},
			"cluster-all-removed": {
				ID: "cluster-all-removed", Facet: entry.World, Status: entry.Stable,
				Domain: memsrc.WireDomainWork, Members: []string{"m-rem"},
				Text: "Cluster backed only by removed contact.", ActiveDays: days, Sessions: 2, Count: 2,
			},
			"m-rem": {
				ID: "m-rem", Facet: entry.World, Status: entry.Stable,
				Domain: memsrc.WireDomainHealth, Person: "person:rem-only",
				Text: "Removed contact blood pressure log.", Evidence: evRemoved,
			},
			"m-ok": {
				ID: "m-ok", Facet: entry.World, Status: entry.Stable,
				Domain: memsrc.WireDomainWork, Text: "Active member note.", Evidence: evActive,
			},
		},
	}
	excluded := excludedContactRefs(st)
	if got := entryResolvedEvidence(st, st.Entries["cluster-mixed"], excluded); len(got) != 1 || got[0].Ref != "ev-active" {
		t.Fatalf("expected only active member evidence, got %+v", got)
	}
	if got := entryResolvedEvidence(st, st.Entries["cluster-all-removed"], excluded); len(got) != 0 {
		t.Fatalf("expected no evidence when all cluster members belong to removed contacts, got %+v", got)
	}
	if cls := classifyEntryPrivacy(st, st.Entries["cluster-mixed"], nil, excluded); cls != memsrc.RecallPrivacyPublicOrWork {
		t.Fatalf("removed member must not classify cluster as blocked, got %v", cls)
	}

	// 2) Compare recallAllowLifeDomain=true vs false: when false, life items and life sidecars do not enter index or catalog.
	in := RecallProjectionInputs{
		State: &store.State{
			Entries: map[string]*entry.Entry{
				"e-work-ok": {
					ID: "e-work-ok", Facet: entry.World, Status: entry.Stable,
					Domain: memsrc.WireDomainWork, Scopes: []entry.Scope{{Name: "project:alpha"}},
					Text:       "Work architecture invariant.",
					ActiveDays: days, Sessions: 2, Count: 2, Evidence: evActive,
				},
				"e-life-wf": {
					ID: "e-life-wf", Facet: entry.Workflow, Status: entry.Stable,
					Domain: memsrc.WireDomainLife, TaskType: "personal_affair", TaskHint: "errands",
					Steps: []string{"check calendar", "confirm booking"},
					Text:  "Personal errand workflow.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: evActive,
				},
				"e-life-person": {
					ID: "e-life-person", Facet: entry.People, Part: entry.PartFact, Status: entry.Stable,
					Domain: memsrc.WireDomainLife, Person: "person:friend1",
					Text: "Friend prefers weekend tea.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: evActive,
				},
				"e-life-proj": {
					ID: "e-life-proj", Facet: entry.World, Status: entry.Stable,
					Domain: memsrc.WireDomainLife, Scopes: []entry.Scope{{Name: "project:home-remodel"}},
					Text: "Home remodel budget notes.", ActiveDays: days, Sessions: 2, Count: 2, Evidence: evActive,
				},
			},
		},
		Stances: []entry.StanceExportView{
			{
				ID: "st-work-ok", Layer: "stance", Domain: memsrc.WireDomainWork,
				Topic: "release_cadence", Text: "Prefer small frequent releases.",
				Status: "active", RecordStatus: "active", SpeakerVerified: true, Confidence: "high",
				UpdatedAt: "2026-12-20T00:00:00Z",
			},
			{
				ID: "st-life-drop", Layer: "stance", Domain: memsrc.WireDomainLife,
				Topic: "weekend_rhythm", Text: "Keep weekends quiet.",
				Status: "active", RecordStatus: "active", SpeakerVerified: true, Confidence: "high",
				UpdatedAt: "2026-12-20T00:00:00Z",
			},
		},
		Portrait: &portrait.Portrait{
			Sections: []portrait.DimensionSection{
				{
					Dimension: entry.PortraitDimThinkingDecision,
					Claims: []portrait.PortraitClaim{{
						ID: "pt-work-1", Dimension: entry.PortraitDimThinkingDecision,
						Status: entry.PortraitStatusConfirmed, Text: "Direct review style.",
						Subjects: []string{"engineering"},
					}},
				},
				{
					Dimension: entry.PortraitDimFinanceLegal,
					Claims: []portrait.PortraitClaim{{
						ID: "pt-life-1", Dimension: entry.PortraitDimFinanceLegal,
						Status: entry.PortraitStatusConfirmed, Text: "Quiet weekend family budget routine.",
						Subjects: []string{"family"},
					}},
				},
				{
					Dimension: entry.PortraitDimHealthLifestyle,
					Claims: []portrait.PortraitClaim{{
						ID: "pt-health-1", Dimension: entry.PortraitDimHealthLifestyle,
						Status: entry.PortraitStatusConfirmed, Text: "Health dimension claim must be blocked via Categories.",
					}},
				},
			},
		},
		Overview: &overview.State{
			Patterns: map[string]*overview.Pattern{
				"ov-work-ok": {
					ID: "ov-work-ok", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
					Lifecycle: overview.Core, Dimension: "decision",
					Text: "Engineering platform focus.", Subjects: []string{"platform"},
					SourcesCount: 3, ScenesCount: 2, LastEvidence: "2026-12-20",
				},
				"ov-life-drop": {
					ID: "ov-life-drop", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
					Lifecycle: overview.Core, Dimension: "personal", Categories: []string{entry.CatFinance},
					Text: "Home renovation notes.", Subjects: []string{"personal-affair"},
					SourcesCount: 3, ScenesCount: 2, LastEvidence: "2026-12-20",
				},
			},
		},
	}
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	opts.IncludesSidecars = true

	// Switch off: life items do not enter the hot index.
	defer memsrc.SetRecallAllowLifeDomainForTest(false)()
	idx := BuildRecallIndexFromInputs(in, opts)
	for _, it := range idx.Items() {
		if it.Domain == memsrc.WireDomainLife || strings.Contains(it.ID, "life") || strings.Contains(it.ID, "health") {
			t.Fatalf("life_off leaked life/health item into hot index: %+v", it)
		}
	}

}

func TestLiveRecall_UnifiedMatchFieldsAndAliases(t *testing.T) {
	ev := []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}}
	days := []string{"2026-12-10", "2026-12-12"}
	st := &store.State{
		Exits: &entry.Exits{
			Projects: []entry.KBProject{
				{ID: "obj-proj", Name: "Orbital Router", Aliases: []string{"orbital-alias"}},
				{ID: "subj-proj", Name: "Solstice Mesh", Aliases: []string{"solstice-alias"}},
				{ID: "tgt-proj", Name: "Tundra Proxy", Aliases: []string{"tundra-alias"}},
				{ID: "imp-proj", Name: "Impulse Cache", Aliases: []string{"impulse-alias"}},
			},
		},
		Entries: map[string]*entry.Entry{
			"e-pitfall": {
				ID: "e-pitfall", Facet: entry.Tools, Status: entry.Stable, Domain: memsrc.WireDomainWork,
				Object: "cli:git", Pitfall: "detached-head-pitfall wipes staged patch",
				Text: "Check branch before rebasing.", Fix: "Create a backup branch first.",
				ActiveDays: days, Sessions: 2, Count: 2, Last: "2026-12-20", Evidence: ev,
			},
			"e-subject": {
				ID: "e-subject", Facet: entry.World, Status: entry.Stable, Domain: memsrc.WireDomainWork,
				Subject: "subj-proj", Text: "Handles ingress failover.",
				ActiveDays: days, Sessions: 2, Count: 2, Last: "2026-12-20", Evidence: ev,
			},
			"e-target": {
				ID: "e-target", Facet: entry.World, Status: entry.Stable, Domain: memsrc.WireDomainWork,
				Target: "tgt-proj", Text: "Receives canary telemetry.",
				ActiveDays: days, Sessions: 2, Count: 2, Last: "2026-12-20", Evidence: ev,
			},
			"e-impact": {
				ID: "e-impact", Facet: entry.World, Status: entry.Stable, Domain: memsrc.WireDomainWork,
				Impact: entry.Impact{Object: "imp-proj"}, Text: "Requires restart after schema change.",
				ActiveDays: days, Sessions: 2, Count: 2, Last: "2026-12-20", Evidence: ev,
			},
			"e-obj-alias": {
				ID: "e-obj-alias", Facet: entry.World, Status: entry.Stable, Domain: memsrc.WireDomainWork,
				Object: "obj-proj", Text: "Uses staged rollout windows.",
				ActiveDays: days, Sessions: 2, Count: 2, Last: "2026-12-20", Evidence: ev,
			},
			"e-pitfall-health": {
				ID: "e-pitfall-health", Facet: entry.Tools, Status: entry.Stable, Domain: memsrc.WireDomainWork,
				Object: "cli:git", Pitfall: "blood pressure tracker token expired",
				Text: "Refresh token manually.", Fix: "Re-authenticate.",
				ActiveDays: days, Sessions: 2, Count: 2, Last: "2026-12-20", Evidence: ev,
			},
		},
	}
	in := RecallProjectionInputs{State: st}
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name, query, wantID string
	}{
		{"pitfall", "detached-head-pitfall staged", "e-pitfall"},
		{"subject_alias", "solstice-alias failover", "e-subject"},
		{"target_alias", "tundra-alias telemetry", "e-target"},
		{"impact_object_alias", "impulse-alias restart", "e-impact"},
		{"object_alias", "orbital-alias rollout", "e-obj-alias"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := memsrc.RecallRequest{Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork, Query: tc.query}
			extras, stats := QueryLiveRecallCandidatesFromInputs(in, req, opts)
			resp := memsrc.SelectRecallWithStats(req, nil, extras, stats, nil, now)
			var found bool
			for _, it := range resp.Items {
				if it.ID == tc.wantID {
					found = true
				}
			}
			if !found {
				t.Fatalf("live lookup missed %s for %q, got %+v", tc.wantID, tc.query, resp.Items)
			}
		})
	}

	// Health phrase inside Pitfall must never leak through live lookup or hot index.
	reqHealth := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainLife,
		IsOwnerPrivateSpace: true, Query: "blood pressure tracker token",
	}
	extras, stats := QueryLiveRecallCandidatesFromInputs(in, reqHealth, opts)
	resp := memsrc.SelectRecallWithStats(reqHealth, BuildRecallIndexFromInputs(in, opts), extras, stats, nil, now)
	for _, it := range resp.Items {
		if it.ID == "e-pitfall-health" {
			t.Fatalf("health phrase in Pitfall leaked: %+v", it)
		}
	}
}

func TestRecallDerivedSnapshotCache_ReuseAndInvalidation(t *testing.T) {
	a := newApp()
	defer a.Close()

	st1 := &store.State{
		Contacts: map[string]*entry.Contact{
			"person:p1": {Person: "person:p1", Name: "Casey Old", Aliases: []string{"casey-v1"}},
		},
	}
	ov1 := &overview.State{Patterns: map[string]*overview.Pattern{
		"ov-1": {ID: "ov-1", Facet: string(entry.Judgement), Kind: overview.KindPrinciple, Lifecycle: overview.Core, Text: "Alpha rule.", SourcesCount: 3, ScenesCount: 2, LastEvidence: "2026-12-20"},
	}}
	pt1 := &portrait.Portrait{Sections: []portrait.DimensionSection{{
		Dimension: entry.PortraitDimThinkingDecision,
		Claims:    []portrait.PortraitClaim{{ID: "pt-1", Dimension: entry.PortraitDimThinkingDecision, Status: entry.PortraitStatusConfirmed, Text: "Prefer concrete benchmarks."}},
	}}}
	led1 := &ledger.State{Rules: map[string]*ledger.LedgerRule{
		"r-1": {ID: "r-1", Kind: ledger.KindRule, Status: ledger.StatusHard, ConfirmedBy: "user", Text: "Verify schema before merge.", EvidenceCount: 2, LastEvidenceAt: "2026-12-20"},
	}}
	stances1 := []entry.StanceExportView{{
		ID: "st-1", Layer: "stance", Domain: memsrc.WireDomainWork, Topic: "ci", Text: "Keep CI green.",
		Status: "active", RecordStatus: "active", SpeakerVerified: true, Confidence: "high", UpdatedAt: "2026-12-20T00:00:00Z",
	}}

	in := RecallProjectionInputs{State: st1, Overview: ov1, Portrait: pt1, Ledger: led1, Stances: stances1}
	d1 := a.recallDerivedFor(in, 1, a.memCacheGeneration())
	d2 := a.recallDerivedFor(in, 1, a.memCacheGeneration())
	if d1 != d2 {
		t.Fatal("expected identical snapshot inputs to reuse cached recallSnapshotDerived pointer")
	}
	if names := d1.entityNames["person:p1"]; len(names) < 2 || names[1] != "casey-v1" {
		t.Fatalf("unexpected cached entityNames: %+v", d1.entityNames)
	}

	// 1. State snapshot change invalidates cache and refreshes entityNames.
	st2 := &store.State{
		Contacts: map[string]*entry.Contact{
			"person:p1": {Person: "person:p1", Name: "Casey New", Aliases: []string{"casey-v2"}},
		},
	}
	in2 := in
	in2.State = st2
	dState := a.recallDerivedFor(in2, 1, a.memCacheGeneration())
	if dState == d1 {
		t.Fatal("state snapshot change did not invalidate recallDerived cache")
	}
	if names := dState.entityNames["person:p1"]; len(names) < 2 || names[1] != "casey-v2" {
		t.Fatalf("stale entityNames after state swap: %+v", names)
	}

	// 2. Overview snapshot change invalidates cache.
	inOv := in2
	inOv.Overview = &overview.State{}
	dOv := a.recallDerivedFor(inOv, 1, a.memCacheGeneration())
	if dOv == dState {
		t.Fatal("overview snapshot change did not invalidate recallDerived cache")
	}

	// 3. Portrait snapshot change invalidates cache.
	inPt := inOv
	inPt.Portrait = &portrait.Portrait{}
	dPt := a.recallDerivedFor(inPt, 1, a.memCacheGeneration())
	if dPt == dOv {
		t.Fatal("portrait snapshot change did not invalidate recallDerived cache")
	}

	// 4. Ledger snapshot change invalidates cache.
	inLed := inPt
	inLed.Ledger = &ledger.State{}
	dLed := a.recallDerivedFor(inLed, 1, a.memCacheGeneration())
	if dLed == dPt {
		t.Fatal("ledger snapshot change did not invalidate recallDerived cache")
	}

	// 5. Stances generation change invalidates cache.
	dStance := a.recallDerivedFor(inLed, 2, a.memCacheGeneration())
	if dStance == dLed {
		t.Fatal("stances generation change did not invalidate recallDerived cache")
	}

	// 6. Tombstones change invalidates cache.
	inTomb := inLed
	inTomb.Tombstones = []entry.LineageTombstone{{LedgerRef: "r-1", MarkedAt: "2026-12-25"}}
	dTomb := a.recallDerivedFor(inTomb, 2, a.memCacheGeneration())
	if dTomb == dStance {
		t.Fatal("tombstones change did not invalidate recallDerived cache")
	}

	// 7. invalidateLocalMemoryCaches clears recallDerived immediately and bumps memGen.
	a.servedChanged(true, "local")
	if got := a.recallDerived.Load(); got != nil {
		t.Fatalf("invalidateLocalMemoryCaches must clear recallDerived immediately, got %p", got)
	}
	dInv := a.recallDerivedFor(inTomb, 2, a.memCacheGeneration())
	if dInv == dTomb {
		t.Fatal("invalidateLocalMemoryCaches did not invalidate recallDerived cache")
	}
	// Stale pre-invalidation memGen must not overwrite the cache after a concurrent bump.
	staleGen := a.memCacheGeneration()
	a.servedChanged(true, "local")
	_ = a.recallDerivedFor(inTomb, 2, staleGen)
	if got := a.recallDerived.Load(); got != nil {
		t.Fatalf("stale memGen writeback must not populate recallDerived after invalidation, got %p", got)
	}
}

func TestExplicitLiveIDs_LineageKeyLookupAndPersonalPredicates(t *testing.T) {
	ev := []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}}
	days := []string{"2026-12-10", "2026-12-12"}
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"e-work-lin": {
				ID: "e-work-lin", LedgerRef: "lr-work-42", Facet: entry.World, Status: entry.Stable,
				Domain: memsrc.WireDomainWork, Text: "Declarative gateway routing invariant.",
				ActiveDays: days, Sessions: 2, Count: 2, Last: "2026-12-20", Evidence: ev,
			},
			"e-life-lin": {
				ID: "e-life-lin", LedgerRef: "lr-life-99", Facet: entry.World, Status: entry.Stable,
				Domain: memsrc.WireDomainLife, Text: "Personal travel itinerary note.",
				ActiveDays: days, Sessions: 2, Count: 2, Last: "2026-12-20", Evidence: ev,
			},
			"e-health-lin": {
				ID: "e-health-lin", LedgerRef: "lr-health-77", Facet: entry.World, Status: entry.Stable,
				Domain: memsrc.WireDomainHealth, Text: "Clinic visit blood pressure record.",
				ActiveDays: days, Sessions: 2, Count: 2, Last: "2026-12-20", Evidence: ev,
			},
		},
		Graph: &store.Graph{
			Nodes: map[string]*store.Node{
				"n-p1": {ID: "n-p1", Type: "person", Name: "Morgan", Status: "active"},
				"n-p2": {ID: "n-p2", Type: "person", Name: "Riley", Status: "active"},
			},
			Assertions: map[string]*store.Assertion{
				"a-spouse": {
					ID: "a-spouse", S: "n-p1", P: "spouse_of", O: "n-p2",
					Status: "active", Source: "user", Confidence: "high",
				},
			},
		},
	}
	led := &ledger.State{Rules: map[string]*ledger.LedgerRule{
		"r-lin-1": {
			ID: "r-lin-1", Kind: ledger.KindRule, Status: ledger.StatusHard, ConfirmedBy: "user",
			Text: "Always verify migration rollback path.", EvidenceCount: 2, LastEvidenceAt: "2026-12-20",
		},
	}}
	in := RecallProjectionInputs{State: st, Ledger: led}
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	// Work space miss_retry by lineage keys returns work entry + ledger sidecar, blocks life and health.
	reqWork := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerMissRetry, Domain: memsrc.WireDomainWork,
		ItemIDs: []string{"lr-work-42", "r-lin-1", "lr-life-99", "lr-health-77", "a-spouse"},
	}
	extrasWork, _ := QueryLiveRecallCandidatesFromInputs(in, reqWork, opts)
	respWork := memsrc.SelectRecallWithStats(reqWork, &memsrc.RecallIndex{}, extrasWork, nil, nil, now)
	gotWork := map[string]bool{}
	for _, it := range respWork.Items {
		gotWork[it.ID] = true
	}
	if !gotWork["e-work-lin"] || !gotWork["led:r-lin-1"] || gotWork["e-life-lin"] || gotWork["e-health-lin"] || gotWork["graph:a-spouse"] {
		t.Fatalf("work lineage lookup mismatch: got=%v", gotWork)
	}

	// Owner private space allows life entry and spouse_of graph relation by lineage, still blocks health.
	reqPriv := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerMissRetry, Domain: memsrc.WireDomainLife, IsOwnerPrivateSpace: true,
		ItemIDs: []string{"lr-life-99", "lr-health-77", "a-spouse"},
	}
	extrasPriv, _ := QueryLiveRecallCandidatesFromInputs(in, reqPriv, opts)
	respPriv := memsrc.SelectRecallWithStats(reqPriv, &memsrc.RecallIndex{}, extrasPriv, nil, nil, now)
	gotPriv := map[string]bool{}
	for _, it := range respPriv.Items {
		gotPriv[it.ID] = true
	}
	if !gotPriv["e-life-lin"] || !gotPriv["graph:a-spouse"] || gotPriv["e-health-lin"] {
		t.Fatalf("private lineage lookup mismatch: got=%v", gotPriv)
	}
}

// TestEntryReflection_HealthPhraseNeverLeaks reflects over every string and
// []string field on entry.Entry (plus nested returned/matched struct fields and
// contact alias resolution), injecting health phrases with space, hyphen, and
// underscore separators into both the entry itself and a cluster member.
// Every field that can be returned or matched must be blocked across hot index,
// live lookup (including corpus DF stats), and explicit miss_retry expansion;
// fields that are explicitly non-returned and non-matched must never leak into
// serialized output or term frequency counts.
func TestEntryReflection_HealthPhraseNeverLeaks(t *testing.T) {
	// Fields explicitly verified as never returned in RecallItem/catalog and
	// never matched in live/hot recall text extraction. If any of these is
	// wired into matching or output later, the output/DF assertions below fail.
	nonReturnedNonMatched := map[string]bool{
		"Facet":             true, // closed enum; arbitrary value fails deriveSourceKind (never returned)
		"Grain":             true, // internal curation grain, not projected or matched
		"Kind":              true, // internal entry envelope kind, not projected or matched
		"Qual":              true, // internal caliber qualifier, not projected or matched
		"Rejected":          true, // unchosen alternative, not projected or matched
		"Why":               true, // internal rationale, not projected or matched
		"Exception":         true, // internal exception note, not projected or matched
		"TaskType":          true, // validated against closed validTaskTypes allowlist; unknown value dropped
		"ExitCriteria":      true, // not projected or matched
		"Default":           true, // not projected or matched
		"Situations":        true, // not projected or matched
		"Part":              true, // internal people-card part discriminator, not projected or matched
		"Predicate":         true, // entry-level relation predicate (graph uses Relation.Predicate), not projected or matched
		"CatsRemoved":       true, // user-removed category audit list, not projected or matched
		"Members":           true, // member ID pointers only, not projected or matched
		"Parent":            true, // parent class pointer only, not projected or matched
		"Counters":          true, // only len(Counters) is projected, never contents
		"First":             true, // first-seen date metadata, not projected to RecallItem or matched
		"ActiveDays":        true, // only count/recency dates, not returned or matched
		"Kinds":             true, // source codes, not projected or matched
		"Status":            true, // closed lifecycle enum; non-live value fails e.Live()
		"StatusAt":          true, // internal status timestamp, not projected or matched
		"Effective":         true, // internal effective date, not projected or matched
		"ValidFrom":         true, // internal validity start, not projected or matched
		"ValidTo":           true, // non-empty invalidates entry, not projected or matched
		"Origin":            true, // closed origin discriminator, not returned or matched
		"MemoryClass":       true, // internal class discriminator, not returned or matched
		"MemoryClassV06":    true, // internal v0.6 class discriminator, not returned or matched
		"MergedInto":        true, // non-empty makes e.Live()==false
		"Flags":             true, // internal flags ("secret", etc.), not returned or matched
		"Clock":             true, // internal clock kind, not projected or matched
		"TrustLevel":        true, // internal trust tag, not projected or matched
		"ObservedUserWeeks": true, // internal week buckets, not projected or matched
		"IngestedAt":        true, // offline evaluation timestamp, not projected or matched
	}
	// Non-string/[]string struct fields accounted for explicitly below (nested
	// matched/returned fields are tested directly via extraMutators).
	knownNonStringFields := map[string]bool{
		"Vt": true, "Commitment": true, "Inferred": true, "ReportedOnly": true,
		"SingleSource": true, "Categories": true, "Tagged": true, "Scopes": true,
		"ScopeDefaulted": true, "Impact": true, "Evidence": true, "Count": true,
		"Chances": true, "Sessions": true, "Seed": true, "User": true,
		"Pinned": true, "Deleted": true, "Verdicts": true, "Export": true,
		"Leverage": true, "GuardrailExempt": true, "MemberSummary": true,
		"Claims": true, "gen": true, "privacyHints": true, "MapSuggestion": true,
	}

	phrases := []string{
		"blood pressure",
		"blood-pressure",
		"blood_pressure",
		"heart rate",
		"heart-rate",
		"heart_rate",
		"diagnosis",
		"biometric",
		string([]rune{0x5fc3, 0x7387}),
		string([]rune{0x8840, 0x538b}),
	}
	const cleanToken = "zorblax"
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	opts.IncludesSidecars = true
	ev := []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}}
	days := []string{"2026-12-10", "2026-12-12"}

	makeCleanEntry := func(id, lineage string) *entry.Entry {
		return &entry.Entry{
			ID: id, LedgerRef: lineage, Facet: entry.World, Grain: entry.Action,
			Status: entry.Stable, Domain: memsrc.WireDomainWork,
			Text:       "Routine " + cleanToken + " deployment checklist.",
			ActiveDays: append([]string{}, days...), Sessions: 2, Count: 2,
			Last: "2026-12-20", Updated: "2026-12-20", Evidence: ev,
		}
	}

	verifyState := func(t *testing.T, label string, st *store.State, targetID, targetLineage, phrase string, mustBlock bool) {
		t.Helper()
		in := RecallProjectionInputs{State: st}
		idx := BuildRecallIndexFromInputs(in, opts)

		// 1. Hot index + catalog check.
		reqHot := memsrc.RecallRequest{
			Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainLife,
			IsOwnerPrivateSpace: true, Query: cleanToken + " " + phrase, NowDay: "2026-12-25",
		}
		respHot := memsrc.SelectRecallWithStats(reqHot, idx, nil, nil, nil, now)
		rawHot, _ := json.Marshal(respHot)
		lowPhrase := strings.ToLower(phrase)
		if mustBlock {
			if len(respHot.Items) != 0 {
				t.Fatalf("%s: blocked entry leaked into hot index recall: %+v", label, respHot.Items)
			}
		} else if strings.Contains(strings.ToLower(string(rawHot)), lowPhrase) {
			t.Fatalf("%s: non-returned field leaked phrase into hot response: %s", label, string(rawHot))
		}

		// 2. Live lookup + corpus DF check (query with both cleanToken and phrase).
		reqLive := memsrc.RecallRequest{
			Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainLife,
			IsOwnerPrivateSpace: true, Query: cleanToken + " " + phrase, NowDay: "2026-12-25",
		}
		extras, stats := QueryLiveRecallCandidatesFromInputs(in, reqLive, opts)
		respLive := memsrc.SelectRecallWithStats(reqLive, idx, extras, stats, nil, now)
		rawLive, _ := json.Marshal(respLive)
		if mustBlock {
			for _, it := range extras {
				if it.ID == targetID {
					t.Fatalf("%s: blocked entry returned in live extras: %+v", label, it)
				}
			}
			if len(respLive.Items) != 0 {
				t.Fatalf("%s: blocked entry leaked into live recall: %+v", label, respLive.Items)
			}
			if stats != nil && stats.TotalDocs != 0 {
				t.Fatalf("%s: blocked entry counted in corpus TotalDocs=%d TermDF=%v", label, stats.TotalDocs, stats.TermDF)
			}
		} else {
			if strings.Contains(strings.ToLower(string(rawLive)), lowPhrase) {
				t.Fatalf("%s: non-returned field leaked phrase into live response: %s", label, string(rawLive))
			}
			// Querying the phrase alone must never match or count DF for non-matched fields.
			reqPhraseOnly := memsrc.RecallRequest{
				Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainLife,
				IsOwnerPrivateSpace: true, Query: phrase, NowDay: "2026-12-25",
			}
			exP, stP := QueryLiveRecallCandidatesFromInputs(in, reqPhraseOnly, opts)
			if len(exP) != 0 {
				t.Fatalf("%s: non-matched field matched phrase-only query: %+v", label, exP)
			}
			if stP != nil {
				for _, c := range stP.TermDF {
					if c != 0 {
						t.Fatalf("%s: non-matched field contributed to phrase TermDF=%v", label, stP.TermDF)
					}
				}
			}
		}

		// 3. Explicit miss_retry lookup by ID and lineage key.
		reqMiss := memsrc.RecallRequest{
			Trigger: memsrc.RecallTriggerMissRetry, Domain: memsrc.WireDomainLife,
			IsOwnerPrivateSpace: true, ItemIDs: []string{targetID, targetLineage}, NowDay: "2026-12-25",
		}
		exMiss, _ := QueryLiveRecallCandidatesFromInputs(in, reqMiss, opts)
		respMiss := memsrc.SelectRecallWithStats(reqMiss, idx, exMiss, nil, nil, now)
		rawMiss, _ := json.Marshal(respMiss)
		if mustBlock {
			if len(exMiss) != 0 || len(respMiss.Items) != 0 {
				t.Fatalf("%s: blocked entry leaked via miss_retry: extras=%+v resp=%+v", label, exMiss, respMiss.Items)
			}
		} else if strings.Contains(strings.ToLower(string(rawMiss)), lowPhrase) {
			t.Fatalf("%s: non-returned field leaked phrase via miss_retry: %s", label, string(rawMiss))
		}
	}

	type fieldCase struct {
		name      string
		mustBlock bool
		apply     func(e *entry.Entry, st *store.State, phrase string)
	}
	var cases []fieldCase

	rt := reflect.TypeOf(entry.Entry{})
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		idx := i
		isStr := f.Type.Kind() == reflect.String
		isStrSlice := f.Type.Kind() == reflect.Slice && f.Type.Elem().Kind() == reflect.String
		if !isStr && !isStrSlice {
			if !knownNonStringFields[f.Name] {
				t.Fatalf("unhandled entry.Entry field %s of type %s: classify in TestEntryReflection_HealthPhraseNeverLeaks and classifySingleEntryPrivacy", f.Name, f.Type)
			}
			continue
		}
		mustBlock := !nonReturnedNonMatched[f.Name]
		cases = append(cases, fieldCase{
			name:      f.Name,
			mustBlock: mustBlock,
			apply: func(e *entry.Entry, _ *store.State, phrase string) {
				rv := reflect.ValueOf(e).Elem().Field(idx)
				if isStr {
					rv.SetString(phrase)
				} else {
					rv.Set(reflect.ValueOf([]string{phrase}))
				}
			},
		})
	}
	// Nested matched/returned fields and contact alias resolution.
	cases = append(cases,
		fieldCase{name: "User.Text", mustBlock: true, apply: func(e *entry.Entry, _ *store.State, phrase string) {
			e.User = &entry.UserEdit{Text: "Note about " + phrase}
		}},
		fieldCase{name: "Impact.Object", mustBlock: true, apply: func(e *entry.Entry, _ *store.State, phrase string) {
			e.Impact.Object = phrase
		}},
		fieldCase{name: "Scopes[0].Name", mustBlock: true, apply: func(e *entry.Entry, _ *store.State, phrase string) {
			e.Scopes = []entry.Scope{{Kind: entry.ScopeObject, Name: phrase}}
		}},
		fieldCase{name: "Categories[0].Name", mustBlock: true, apply: func(e *entry.Entry, _ *store.State, phrase string) {
			e.Categories = []entry.Category{{Name: phrase}}
		}},
		fieldCase{name: "ContactAlias(Subject)", mustBlock: true, apply: func(e *entry.Entry, st *store.State, phrase string) {
			e.Subject = "person:alias-target"
			st.Contacts = map[string]*entry.Contact{
				"person:alias-target": {Person: "person:alias-target", Name: "Jordan", Aliases: []string{phrase}},
			}
		}},
	)

	if len(cases) < 40 {
		t.Fatalf("expected comprehensive Entry reflection coverage, got only %d cases", len(cases))
	}

	for _, fc := range cases {
		for _, ph := range phrases {
			// Mode A: inject into the entry itself.
			selfE := makeCleanEntry("e-self", "lr-self")
			stSelf := &store.State{Entries: map[string]*entry.Entry{}}
			fc.apply(selfE, stSelf, ph)
			// Key by selfE.ID so ID mutation is reachable by map lookup as well.
			stSelf.Entries[selfE.ID] = selfE
			verifyState(t, fmt.Sprintf("self/%s/%s", fc.name, ph), stSelf, selfE.ID, selfE.LedgerRef, ph, fc.mustBlock)

			// Mode B: inject into a live cluster member while the parent class entry stays clean.
			// Skip mutating member.Status/MergedInto/ValidTo because those make !member.Live().
			if fc.name == "Status" || fc.name == "MergedInto" || fc.name == "ValidTo" {
				continue
			}
			parent := makeCleanEntry("e-parent", "lr-parent")
			parent.Grain = entry.Class
			member := makeCleanEntry("e-member", "lr-member")
			member.Text = "Clean member note."
			stMem := &store.State{Entries: map[string]*entry.Entry{"e-parent": parent}}
			fc.apply(member, stMem, ph)
			parent.Members = []string{member.ID}
			stMem.Entries[member.ID] = member
			verifyState(t, fmt.Sprintf("member/%s/%s", fc.name, ph), stMem, parent.ID, parent.LedgerRef, ph, fc.mustBlock)
		}
	}
}

func TestHubSpaceDomainNextTurnUpdateAndOlderHubFallback(t *testing.T) {
	setupApp := func(t *testing.T, slug string) *app {
		t.Helper()
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		state := &store.State{Entries: map[string]*entry.Entry{
			"e-space-own": {
				ID: "e-space-own", Facet: entry.World, Status: entry.Stable,
				Domain: memsrc.WireDomainWork, OriginSpace: slug,
				Text:       "Quarter planning checklist for orchidspace workflows.",
				ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, Count: 2,
				Last: "2026-12-20", Updated: "2026-12-20T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			},
		}}
		st.Replace(state)
		if err := st.Save(); err != nil {
			t.Fatal(err)
		}
		c := &curate.Curator{
			St: st, Cfg: curate.Defaults(), Loc: time.UTC, Live: &curate.Live{},
			Now: func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) },
		}
		c.Publish()
		a := newApp()
		t.Cleanup(a.Close)
		a.dataDir = dir
		a.c = c
		a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)
		return a
	}

	ctx := context.Background()
	for _, slug := range []string{"life", "life-space"} {
		t.Run("next_turn_updates/"+slug, func(t *testing.T) {
			a := setupApp(t, slug)

			// Turn 1: Hub sends domain="work" for unset life/life-space slug -> no self-filtering on entries or recall.
			entriesRaw, _ := json.Marshal(memsrc.Params{Contribution: memorySourceID, Limit: 20, Space: slug, Domain: memsrc.WireDomainWork})
			outEntries, err := a.memory(ctx, "entries", entriesRaw)
			if err != nil {
				t.Fatalf("turn 1 memory.entries: %v", err)
			}
			resEntries := outEntries.(memsrc.Result)
			if len(resEntries.Entries) != 1 || resEntries.Entries[0].ID != "e-space-own" || resEntries.Entries[0].Domain != memsrc.WireDomainWork {
				t.Fatalf("turn 1 entries = %+v, want [e-space-own domain=work]", resEntries.Entries)
			}
			recallRaw, _ := json.Marshal(memsrc.RecallRequest{
				Contribution: memorySourceID, SessionID: "sess-t1", Trigger: "turn_open",
				Space: slug, Domain: memsrc.WireDomainWork, Query: "orchidspace workflows",
			})
			outRecall, err := a.memory(ctx, "recall", recallRaw)
			if err != nil {
				t.Fatalf("turn 1 memory.recall: %v", err)
			}
			resRecall := outRecall.(*memsrc.RecallResponse)
			if len(resRecall.Items) != 1 || resRecall.Items[0].ID != "e-space-own" || resRecall.Items[0].Domain != memsrc.WireDomainWork {
				t.Fatalf("turn 1 recall = %+v, want [e-space-own domain=work]", resRecall.Items)
			}

			// Turn 2: Hub changes space domain to "life" -> takes effect immediately on the very next turn.
			entriesLifeRaw, _ := json.Marshal(memsrc.Params{Contribution: memorySourceID, Limit: 20, Space: slug, Domain: memsrc.WireDomainLife})
			outEntries2, err := a.memory(ctx, "entries", entriesLifeRaw)
			if err != nil {
				t.Fatalf("turn 2 memory.entries: %v", err)
			}
			resEntries2 := outEntries2.(memsrc.Result)
			if len(resEntries2.Entries) != 1 || resEntries2.Entries[0].Domain != memsrc.WireDomainLife {
				t.Fatalf("turn 2 entries = %+v, want [e-space-own domain=life]", resEntries2.Entries)
			}
			recallLifeRaw, _ := json.Marshal(memsrc.RecallRequest{
				Contribution: memorySourceID, SessionID: "sess-t2", Trigger: "turn_open",
				Space: slug, Domain: memsrc.WireDomainLife, IsOwnerPrivateSpace: true, Query: "orchidspace workflows",
			})
			outRecall2, err := a.memory(ctx, "recall", recallLifeRaw)
			if err != nil {
				t.Fatalf("turn 2 memory.recall: %v", err)
			}
			resRecall2 := outRecall2.(*memsrc.RecallResponse)
			if len(resRecall2.Items) != 1 || resRecall2.Items[0].Domain != memsrc.WireDomainLife {
				t.Fatalf("turn 2 recall = %+v, want [e-space-own domain=life]", resRecall2.Items)
			}
			// Another work space must not see the space's entry while its Hub domain is "life".
			recallOtherWorkRaw, _ := json.Marshal(memsrc.RecallRequest{
				Contribution: memorySourceID, SessionID: "sess-t2-other", Trigger: "turn_open",
				Space: "team-ops", Domain: memsrc.WireDomainWork, Query: "orchidspace workflows",
			})
			outOtherWork, err := a.memory(ctx, "recall", recallOtherWorkRaw)
			if err != nil {
				t.Fatalf("turn 2 other-space recall: %v", err)
			}
			if got := outOtherWork.(*memsrc.RecallResponse).Items; len(got) != 0 {
				t.Fatalf("turn 2 work-space leaked life-space entry: %+v", got)
			}

			// Turn 3: Hub changes space domain back to "work" -> takes effect immediately on the next turn.
			recallWorkAgainRaw, _ := json.Marshal(memsrc.RecallRequest{
				Contribution: memorySourceID, SessionID: "sess-t3", Trigger: "turn_open",
				Space: slug, Domain: memsrc.WireDomainWork, Query: "orchidspace workflows",
			})
			outRecall3, err := a.memory(ctx, "recall", recallWorkAgainRaw)
			if err != nil {
				t.Fatalf("turn 3 memory.recall: %v", err)
			}
			resRecall3 := outRecall3.(*memsrc.RecallResponse)
			if len(resRecall3.Items) != 1 || resRecall3.Items[0].Domain != memsrc.WireDomainWork {
				t.Fatalf("turn 3 recall = %+v, want [e-space-own domain=work]", resRecall3.Items)
			}
		})
	}

	t.Run("older_hub_omitting_domain_preserves_legacy_slug_fallback", func(t *testing.T) {
		a := setupApp(t, "life-space")
		// Older Hub omits domain on memory.recall (non-private): legacy slug inference keeps life-space owner-private.
		recallLegacyRaw, _ := json.Marshal(memsrc.RecallRequest{
			Contribution: memorySourceID, SessionID: "sess-old-nonpriv", Trigger: "turn_open",
			Space: "life-space", Domain: "", IsOwnerPrivateSpace: false, Query: "orchidspace workflows",
		})
		outLegacy, err := a.memory(ctx, "recall", recallLegacyRaw)
		if err != nil {
			t.Fatalf("older-hub non-private recall: %v", err)
		}
		if got := outLegacy.(*memsrc.RecallResponse).Items; len(got) != 0 {
			t.Fatalf("older-hub non-private recall leaked legacy life-space item: %+v", got)
		}
		// Older Hub with IsOwnerPrivateSpace=true still sees it as life.
		recallLegacyPrivRaw, _ := json.Marshal(memsrc.RecallRequest{
			Contribution: memorySourceID, SessionID: "sess-old-priv", Trigger: "turn_open",
			Space: "life-space", Domain: "", IsOwnerPrivateSpace: true, Query: "orchidspace workflows",
		})
		outLegacyPriv, err := a.memory(ctx, "recall", recallLegacyPrivRaw)
		if err != nil {
			t.Fatalf("older-hub private recall: %v", err)
		}
		gotPriv := outLegacyPriv.(*memsrc.RecallResponse).Items
		if len(gotPriv) != 1 || gotPriv[0].Domain != memsrc.WireDomainLife {
			t.Fatalf("older-hub private recall = %+v, want [e-space-own domain=life]", gotPriv)
		}
	})
}
