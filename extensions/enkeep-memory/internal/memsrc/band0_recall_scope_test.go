package memsrc

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures in this file are synthetic English placeholders.

func band0ScopeCorrection(id, day string) *entry.Entry {
	return &entry.Entry{
		ID:       id,
		Facet:    entry.Interaction,
		Type:     "correction",
		Text:     "Verify the amber relay before starting the next synthetic batch",
		Status:   entry.Candidate,
		Origin:   entry.Behavior,
		Last:     day,
		First:    day,
		Tagged:   true,
		Evidence: []entry.Evidence{band0ScopeOwnerEvidence(day)},
	}
}

func band0ScopeOwnerEvidence(day string) entry.Evidence {
	return entry.Evidence{
		Source:    entry.SrcChat,
		Ref:       "chats/synthetic-amber",
		Day:       day,
		Who:       entry.WhoSelf,
		Role:      "user",
		Authority: entry.AuthDirectSelfCorrection,
		Quote:     "synthetic owner correction quote",
	}
}

func band0HubEntriesByID(t *testing.T, st *store.State, day string, room int) map[string]Entry {
	t.Helper()
	res, _, err := HubPageWith(st, nil, nil, Params{
		Contribution:  "memory",
		Limit:         MaxLimit,
		ResidentBytes: room,
		AsOfDay:       day,
	})
	if err != nil {
		t.Fatalf("HubPageWith: %v", err)
	}
	out := make(map[string]Entry, len(res.Entries))
	for _, e := range res.Entries {
		out[e.ID] = e
	}
	return out
}

func TestBand0FastHotCandidateLeavesWithActiveWireStatus(t *testing.T) {
	day := "2026-12-13"
	prevNow := nowFn
	nowFn = func() time.Time { return time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC) }
	defer func() { nowFn = prevNow }()

	e := band0ScopeCorrection("fast-candidate", day)
	e.Flags = []string{entry.FlagFastHot + day}
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}

	got := band0HubEntriesByID(t, st, day, 4096)
	wire, ok := got[e.ID]
	if !ok {
		t.Fatalf("Band 0 candidate is missing from the Hub page: %+v", got)
	}
	if !wire.Standing {
		t.Fatalf("fast_hot fixture did not reach standing: %+v", wire)
	}
	if wire.Status != "active" {
		t.Fatalf("standing fast_hot wire status = %q, want active", wire.Status)
	}

	full, _, err := PageWith(st, nil, nil, Params{
		Contribution: "memory", Limit: MaxLimit, ResidentBytes: 4096, AsOfDay: day,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range full.Entries {
		if other.ID != e.ID {
			continue
		}
		if other.Status != "active" || !other.Standing {
			t.Fatalf("PageWith standing entry = %+v, want standing/active", other)
		}
		if other.Text != wire.Text || other.Facet != wire.Facet || !slices.Equal(other.Subjects, wire.Subjects) {
			t.Fatalf("standing projection changed between PageWith and HubPageWith:\nfull=%+v\nhub =%+v", other, wire)
		}
		return
	}
	t.Fatal("PageWith did not return the fast_hot entry")
}

func TestEightHotWireRanksStayAboveGuardrail(t *testing.T) {
	day := "2026-12-13"
	texts := []string{
		"Return archive keys before closing the library desk",
		"Shut the pilot valve after roasting kitchen grain",
		"Latch glass skylights during greenhouse wind gusts",
		"Unplug the band saw before changing workshop blades",
		"Label flour sacks with the exact milling date",
		"Verify checksums before moving backup tapes",
		"Drain irrigation lines before the earliest frost",
		"Lock lens cabinets after evening studio shoots",
	}
	entries := make(map[string]*entry.Entry, len(texts))
	hotIDs := make([]string, 0, len(texts))
	for i, text := range texts {
		id := fmt.Sprintf("wire-pin-%02d", i)
		hotIDs = append(hotIDs, id)
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.Interaction, Type: "rule", Text: text,
			Status: entry.Stable, Pinned: true, Origin: entry.SelfReport,
			Last: day, Tagged: true,
		}
	}
	st := &store.State{Entries: entries}
	extras := []Extra{{LedgerItems: []entry.ResidentLedgerItem{{
		ID: "lr-wire-guard", Kind: entry.LedgerKindGuardrail, Scope: "global",
		Text:   "Confirm the synthetic gauge reading before recording a batch",
		Status: entry.LedgerStatusActive, Origin: "seed_confirmed", ConfirmedBy: "seed",
		GuardrailExempt: true, PermissionPolarity: entry.PermissionRestrictOrVerify,
		LastEvidenceAt: day,
	}}}}
	res, _, err := HubPageWith(st, nil, extras, Params{
		Contribution: "memory", Limit: MaxLimit, ResidentBytes: BudgetTierMax, AsOfDay: day,
	})
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]Entry, len(res.Entries))
	for _, e := range res.Entries {
		byID[e.ID] = e
	}
	for i, id := range hotIDs {
		e, ok := byID[id]
		if !ok || !e.Standing {
			t.Fatalf("hot entry %s missing from standing wire page: %+v", id, e)
		}
		if want := rankHot - i; e.Rank != want {
			t.Errorf("hot %s rank = %d, want %d", id, e.Rank, want)
		}
	}
	guard, ok := byID["lr-wire-guard"]
	if !ok || !guard.Standing {
		t.Fatalf("guardrail missing from standing wire page: %+v", guard)
	}
	if guard.Rank != rankStand {
		t.Errorf("guardrail rank = %d, want first main rank %d", guard.Rank, rankStand)
	}
	for _, id := range hotIDs {
		if byID[id].Rank <= guard.Rank {
			t.Fatalf("hot %s rank %d must stay above guardrail rank %d", id, byID[id].Rank, guard.Rank)
		}
	}
}

func TestNormalizeProjectSlugRejectsGenericWorkspaceWords(t *testing.T) {
	for _, raw := range []string{
		"project", "runtime", "workspace", "repo", "system", "default",
		"general", "tools", "work", "object", "global", "main", "projects",
		"scope:project:runtime", "project:workspace", "project:main", " PROJECT ",
	} {
		if got := NormalizeProjectSlug(raw); got != "" {
			t.Errorf("NormalizeProjectSlug(%q) = %q, want empty", raw, got)
		}
		if ps := ProjectScopeSubject(raw); ps != "" {
			t.Errorf("ProjectScopeSubject(%q) = %q, want empty", raw, ps)
		}
	}
	for raw, want := range map[string]string{
		"amber-kiln":                "amber-kiln",
		"Project:North-Star":        "north-star",
		" scope:project:Quiet-Shed": "quiet-shed",
	} {
		if got := NormalizeProjectSlug(raw); got != want {
			t.Errorf("NormalizeProjectSlug(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestSubjectsAddProjectScopeOnlyForRegisteredNamedProjects(t *testing.T) {
	registry := &entry.Entry{
		ID:     "project-registry",
		Facet:  entry.Workflow,
		Type:   "decision",
		Text:   "Coordinate the amber-kiln synthetic release",
		Status: entry.Stable,
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "amber-kiln"}},
	}
	st := &store.State{Entries: map[string]*entry.Entry{"project-registry": registry}}

	cases := []struct {
		name  string
		entry *entry.Entry
		want  bool
	}{
		{name: "object field", entry: &entry.Entry{Object: "amber-kiln"}, want: true},
		{name: "impact object", entry: &entry.Entry{Impact: entry.Impact{Object: "project:amber-kiln"}}, want: true},
		{name: "scope object", entry: &entry.Entry{Scopes: []entry.Scope{{Kind: entry.ScopeObject, Name: "object:amber-kiln"}}}, want: true},
		{name: "unknown object", entry: &entry.Entry{Object: "copper-kettle"}, want: false},
		{name: "free text", entry: &entry.Entry{Impact: entry.Impact{Object: "work inside amber-kiln today"}}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Subjects(st, tc.entry)
			has := slices.Contains(got, "scope:project:amber-kiln")
			if has != tc.want {
				t.Fatalf("subjects = %v, project marker present=%v, want %v", got, has, tc.want)
			}
		})
	}

	// A generic ScopeProject word does not register a project or produce a marker.
	generic := &entry.Entry{
		ID: "generic-project", Facet: entry.Workflow, Status: entry.Stable,
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "runtime"}},
	}
	st.Entries[generic.ID] = generic
	plain := &entry.Entry{Object: "runtime"}
	if got := Subjects(st, plain); slices.Contains(got, "scope:project:runtime") || slices.Contains(got, "scope:project:project") {
		t.Fatalf("generic runtime object inherited a project marker: %v", got)
	}

	// KB project rows and aliases are another deterministic registry source.
	kbState := &store.State{
		Entries: map[string]*entry.Entry{},
		Exits: &entry.Exits{Projects: []entry.KBProject{{
			ID: "north-star", Name: "North Star", Aliases: []string{"polaris-synthetic"},
		}}},
	}
	for _, raw := range []string{"north-star", "North Star", "polaris-synthetic"} {
		got := Subjects(kbState, &entry.Entry{Object: raw})
		if !slices.Contains(got, "scope:project:north-star") {
			t.Errorf("KB object %q missing canonical ID marker: %v", raw, got)
		}
	}

	// Conflicting same-priority graph aliases are marked ambiguous ("") deterministically rather than
	// silently picking one competing project.
	graphState := &store.State{
		Entries: map[string]*entry.Entry{},
		Graph: &store.Graph{Nodes: map[string]*store.Node{
			"node-zulu":  {Type: entry.ScopeProject, Name: "zulu-project", Aliases: []store.Alias{{Name: "shared-alias"}}},
			"node-alpha": {Type: entry.ScopeProject, Name: "alpha-project", Aliases: []store.Alias{{Name: "shared-alias"}}},
		}},
	}
	for i := 0; i < 10; i++ {
		slugs := buildRegisteredProjectSlugs(graphState)
		if canonical, exists := slugs["shared-alias"]; !exists || canonical != "" {
			t.Fatalf("conflicting graph alias = (%q, exists=%v), want empty ambiguity sentinel", canonical, exists)
		}
	}

	// The existing one-slot reservation still protects the marker when many entities compete.
	crowded := &entry.Entry{Object: "amber-kiln"}
	for i := 0; i < MaxSubjects+4; i++ {
		crowded.Scopes = append(crowded.Scopes, entry.Scope{Kind: entry.ScopeObject, Name: fmt.Sprintf("entity-%02d", i)})
	}
	got := Subjects(st, crowded)
	if len(got) != MaxSubjects || !slices.Contains(got, "scope:project:amber-kiln") {
		t.Fatalf("crowded subjects len=%d marker missing: %v", len(got), got)
	}
}

func TestProjectRegistrySkipsInactiveAndGenericCanonicalNames(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{},
		Exits: &entry.Exits{Projects: []entry.KBProject{{
			ID: "project", Name: "runtime", Aliases: []string{"orphan-kb-alias"},
		}}},
		Graph: &store.Graph{Nodes: map[string]*store.Node{
			"node-archived": {
				Type: entry.ScopeProject, Status: "archived", Name: "archived-project",
				Aliases: []store.Alias{{Name: "archived-alias"}},
			},
			"node-not-entity": {
				Type: entry.ScopeProject, Status: "not_entity", Name: "rejected-project",
				Aliases: []store.Alias{{Name: "rejected-alias"}},
			},
			"node-generic": {
				Type: entry.ScopeProject, Status: "active", Name: "workspace",
				Aliases: []store.Alias{{Name: "orphan-graph-alias"}},
			},
			"node-valid": {
				Type: entry.ScopeProject, Status: "active", Name: "quiet-shed",
				Aliases: []store.Alias{{Name: "quiet-alias"}},
			},
		}},
	}
	slugs := buildRegisteredProjectSlugs(st)
	for _, alias := range []string{"orphan-kb-alias", "archived-alias", "rejected-alias", "orphan-graph-alias"} {
		if _, ok := slugs[alias]; ok {
			t.Errorf("ineligible canonical project registered alias %q: %v", alias, slugs[alias])
		}
	}
	if got := slugs["quiet-alias"]; got != "quiet-shed" {
		t.Fatalf("valid graph alias canonical = %q, want quiet-shed", got)
	}
}

func TestCollectBoundedSubjectsDropsGenericProjectMarker(t *testing.T) {
	got := collectBoundedSubjects([]string{
		"scope:project:runtime", "scope:project:", "scope:project:amber-kiln", "amber-kiln",
	})
	if slices.Contains(got, "scope:project:runtime") || slices.Contains(got, "scope:project:") {
		t.Fatalf("generic/malformed project marker leaked into subjects: %v", got)
	}
	if !slices.Contains(got, "scope:project:amber-kiln") {
		t.Fatalf("valid project marker was dropped: %v", got)
	}
}

func TestSubjectsRespectGlobalScopeAndMultipleObjectProjects(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		"named-amber": {
			ID: "named-amber", Status: entry.Stable,
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "amber-kiln"}},
		},
		"named-north": {
			ID: "named-north", Status: entry.Stable,
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "north-star"}},
		},
	}}
	global := &entry.Entry{
		Object: "amber-kiln",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal, Name: "global"}},
	}
	if got := Subjects(st, global); slices.Contains(got, "scope:project:amber-kiln") {
		t.Fatalf("global-scoped entry received an inferred project marker: %v", got)
	}
	multi := &entry.Entry{Scopes: []entry.Scope{
		{Kind: entry.ScopeObject, Name: "amber-kiln"},
		{Kind: entry.ScopeObject, Name: "north-star"},
	}}
	got := Subjects(st, multi)
	if markers := projectMarkersIn(got); len(markers) != 0 {
		t.Errorf("multi-object subjects unexpectedly emitted project markers %v, want fail-closed empty", markers)
	}
	for _, wantBare := range []string{"amber-kiln", "north-star"} {
		if !slices.Contains(got, wantBare) {
			t.Errorf("multi-object subjects %v missing bare entity %q", got, wantBare)
		}
	}
}

func TestClearPagePoolCacheReleasesProjectRegistry(t *testing.T) {
	ClearPagePoolCache()
	st := &store.State{Entries: map[string]*entry.Entry{
		"named-project": {
			ID: "named-project", Status: entry.Stable,
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "amber-kiln"}},
		},
	}}
	for i := 0; i <= smallStateFingerprintMax; i++ {
		id := fmt.Sprintf("filler-%02d", i)
		st.Entries[id] = &entry.Entry{ID: id}
	}
	_ = Subjects(st, &entry.Entry{Object: "amber-kiln"})

	projectSlugRegistry.Lock()
	cached := projectSlugRegistry.st == st && !projectSlugRegistry.idx.empty()
	projectSlugRegistry.Unlock()
	if !cached {
		t.Fatal("large-state project registry was not cached")
	}
	if poolState, _, _ := CacheRetained(); !poolState {
		t.Fatal("CacheRetained did not report the project registry state")
	}

	ClearPagePoolCache()
	projectSlugRegistry.Lock()
	retained := projectSlugRegistry.st != nil || projectSlugRegistry.entries != 0 || projectSlugRegistry.idx != nil
	projectSlugRegistry.Unlock()
	if retained {
		t.Fatal("ClearPagePoolCache retained project registry state")
	}
	if poolState, _, _ := CacheRetained(); poolState {
		t.Fatal("CacheRetained still reports pool state after ClearPagePoolCache")
	}
}

func TestRecentDirectCorrectionRecallVisibilityAndExclusions(t *testing.T) {
	day := "2026-12-13"
	entries := map[string]*entry.Entry{}
	add := func(e *entry.Entry) { entries[e.ID] = e }

	fresh := band0ScopeCorrection("fresh-type", day)
	add(fresh)
	seven := band0ScopeCorrection("seven-day-edge", "2026-12-06")
	add(seven)
	eight := band0ScopeCorrection("eight-day-old", "2026-12-05")
	add(eight)
	noQuote := band0ScopeCorrection("without-quote", day)
	noQuote.Evidence = nil
	add(noQuote)
	reported := band0ScopeCorrection("reported-speech", day)
	reported.Evidence[0].Reported = true
	reported.Evidence[0].Authority = entry.AuthReportedByOther
	add(reported)
	inferred := band0ScopeCorrection("inferred-speech", day)
	inferred.Evidence[0].Authority = entry.AuthAIInferred
	add(inferred)
	grant := band0ScopeCorrection("unconfirmed-grant", day)
	grant.Flags = []string{entry.PermissionGrantOrRelax}
	add(grant)
	wrong := band0ScopeCorrection("wrong-verdict", day)
	wrong.Verdicts = []entry.Verdict{{Mark: "wrong", At: day, By: "user"}}
	add(wrong)
	ordinary := band0ScopeCorrection("ordinary-candidate", day)
	ordinary.Type = "preference"
	add(ordinary)

	emptySpeaker := band0ScopeCorrection("empty-speaker", day)
	emptySpeaker.Evidence[0].Who = ""
	emptySpeaker.Evidence[0].Role = ""
	emptySpeaker.Evidence[0].Authority = ""
	add(emptySpeaker)
	dispatched := band0ScopeCorrection("dispatched-session", day)
	dispatched.Evidence[0].SessionClass = entry.SessionDispatchedTask
	add(dispatched)
	scheduledHint := band0ScopeCorrection("scheduled-session-hint", day)
	scheduledHint.Evidence[0].Ref = "agents/synth-host/scheduled-session"
	add(scheduledHint)
	assistantNote := band0ScopeCorrection("assistant-note", day)
	assistantNote.Origin = entry.OriginAssistantNote
	add(assistantNote)
	inferredEntry := band0ScopeCorrection("inferred-entry", day)
	inferredEntry.Inferred = true
	add(inferredEntry)
	staleWithRecentRelay := band0ScopeCorrection("stale-owner-recent-relay", "2026-12-01")
	staleWithRecentRelay.Last = day
	recentRelay := band0ScopeOwnerEvidence(day)
	recentRelay.Reported = true
	recentRelay.Authority = entry.AuthReportedByOther
	staleWithRecentRelay.Evidence = append(staleWithRecentRelay.Evidence, recentRelay)
	add(staleWithRecentRelay)
	future := band0ScopeCorrection("future-owner-day", "2026-12-20")
	future.Last = "2026-12-20"
	add(future)
	dormant := band0ScopeCorrection("dormant-correction", day)
	dormant.Status = entry.Dormant
	add(dormant)
	historical := band0ScopeCorrection("historical-quote", day)
	historical.Evidence[0].Era = entry.EraHistory
	add(historical)
	blankQuote := band0ScopeCorrection("blank-quote", day)
	blankQuote.Evidence[0].Quote = "   "
	blankQuote.Evidence[0].QuoteRef = ""
	add(blankQuote)

	st := &store.State{
		Entries: entries,
		SeenSessions: map[string]*store.SeenSession{
			"synth-host/scheduled-session": {SessionClass: entry.SessionScheduled},
		},
	}
	got := band0HubEntriesByID(t, st, day, 4096)

	for _, id := range []string{"fresh-type", "seven-day-edge"} {
		e, ok := got[id]
		if !ok {
			t.Fatalf("eligible recent correction %q is missing: %+v", id, got)
		}
		if e.Standing {
			t.Errorf("recent recall correction %q must not become standing", id)
		}
		if e.Status != "active" {
			t.Errorf("recent recall correction %q status = %q, want active", id, e.Status)
		}
	}
	if got["fresh-type"].Rank <= got["seven-day-edge"].Rank {
		t.Fatalf("fresh correction rank %d should exceed seven-day edge rank %d", got["fresh-type"].Rank, got["seven-day-edge"].Rank)
	}
	for _, id := range []string{
		"eight-day-old", "without-quote", "reported-speech", "inferred-speech", "unconfirmed-grant",
		"wrong-verdict", "ordinary-candidate", "empty-speaker", "dispatched-session",
		"scheduled-session-hint", "inferred-entry", "stale-owner-recent-relay",
		"future-owner-day", "dormant-correction", "historical-quote", "blank-quote",
	} {
		if e, ok := got[id]; ok {
			t.Errorf("excluded correction %q leaked into Hub page: %+v", id, e)
		}
	}
	for _, id := range []string{"assistant-note", "inferred-entry"} {
		if _, visible := recentExplicitCorrectionRecall(st, entries[id], day); visible {
			t.Errorf("%q qualified for the new recent-correction channel despite its entry guard", id)
		}
	}
	if e := got["assistant-note"]; e.Status == "active" && e.Rank > RankAsOf(assistantNote, day) {
		t.Errorf("assistant note received a recent-correction rank bonus: %+v", e)
	}
}

func TestPoolBaseKeyTracksCorrectionRecallInputs(t *testing.T) {
	day := "2026-12-13"
	st := &store.State{Entries: map[string]*entry.Entry{"e-key": band0ScopeCorrection("e-key", day)}}
	before := makePoolBaseKey(st, nil, nil, day)
	st.Entries["e-key"].Evidence[0].Reported = true
	afterReport := makePoolBaseKey(st, nil, nil, day)
	if before == afterReport {
		t.Fatal("pool base key did not change when quote provenance changed")
	}
	st.Entries["e-key"].Evidence[0].Reported = false
	st.Entries["e-key"].Flags = []string{entry.FlagFastHot + day}
	afterFlag := makePoolBaseKey(st, nil, nil, day)
	if before == afterFlag {
		t.Fatal("pool base key did not change when fast_hot flags changed")
	}
	otherDay := makePoolBaseKey(st, nil, nil, "2026-12-14")
	if afterFlag == otherDay {
		t.Fatal("pool base key did not change with asOfDay")
	}

	st.Entries["e-key"].Origin = entry.OriginAssistantNote
	if afterFlag == makePoolBaseKey(st, nil, nil, day) {
		t.Fatal("pool base key did not change when entry origin changed")
	}
	st.Entries["e-key"].Origin = entry.Behavior
	st.SeenSessions = map[string]*store.SeenSession{
		"synth-host/session-key": {SessionClass: entry.SessionScheduled},
	}
	if afterFlag == makePoolBaseKey(st, nil, nil, day) {
		t.Fatal("pool base key did not change when SeenSessions quote hints changed")
	}
}

func Test16KHotSlotExpansionAndLineageDedup(t *testing.T) {
	capBytes, maxCount := hotSlotLimits(BudgetTierMax)
	if capBytes != 1600 || maxCount != 8 {
		t.Fatalf("16K hot limits = %d B / %d entries, want 1600 / 8", capBytes, maxCount)
	}
	alloc := AllocateStandingBudget(BudgetTierMax)
	if alloc.MaxHotLines != 8 || alloc.Cap0 != 1600 {
		t.Fatalf("16K allocator hot allowance = %d lines / %d B, want 8 / 1600", alloc.MaxHotLines, alloc.Cap0)
	}

	hot := func(id string) Candidate {
		return Candidate{
			ID: id, Kind: entry.KindRules, Bucket: BucketHot, L1: true,
			FromLedger: true, Score: 50, Last: "2026-12-13",
			PermissionPolarity: entry.PermissionRestrictOrVerify,
			Text:               "Synthetic hot correction " + id + ": verify the amber relay before rollout",
		}
	}
	var cands []Candidate
	objects := []string{
		"amber relay", "cobalt valve", "brass meter", "ceramic filter", "copper coil",
		"canvas gasket", "silver gauge", "iron bracket", "glass conduit", "rubber seal",
	}
	actions := []string{
		"verify before startup", "close after drainage", "record after sampling", "replace before mixing", "inspect under load",
		"align before tightening", "calibrate at noon", "secure before transport", "clean after cooling", "test before pressurizing",
	}
	for i := 0; i < 10; i++ {
		c := hot(fmt.Sprintf("hot-%02d", i))
		c.Text = fmt.Sprintf("Synthetic reminder %02d: %s %s", i, objects[i], actions[i])
		cands = append(cands, c)
	}
	chosen := ResidentWithin(cands, BudgetTierMax, 0)
	hotChosen := 0
	for _, c := range chosen {
		if c.Bucket == BucketHot {
			hotChosen++
		}
	}
	if hotChosen != 8 {
		t.Fatalf("16K selected %d hot entries, want 8", hotChosen)
	}

	sharedA := hot("lineage-a")
	sharedA.Text = "Check the amber relay before the first synthetic batch"
	sharedA.EvidenceIDs = []string{"shared-correction-lineage"}
	sharedB := hot("lineage-b")
	sharedB.Text = "Keep the cobalt valve closed during the second synthetic batch"
	sharedB.EvidenceIDs = []string{"shared-correction-lineage"}
	distinct := hot("lineage-c")
	distinct.Text = "Record the brass meter reading after the third synthetic batch"
	got, traces := ResidentWithinWithTrace([]Candidate{sharedA, sharedB, distinct}, BudgetTierMax, 0)
	var ids []string
	for _, c := range got {
		if c.Bucket == BucketHot {
			ids = append(ids, c.ID)
		}
	}
	if slices.Contains(ids, "lineage-b") || !slices.Contains(ids, "lineage-a") || !slices.Contains(ids, "lineage-c") {
		t.Fatalf("lineage-duplicate hot selection = %v, want lineage-a and lineage-c only", ids)
	}
	for _, tr := range traces {
		if tr.ID != "lineage-b" {
			continue
		}
		if tr.Disposition != entry.ExitDispCoveredByStanding || tr.CoveredBy != "lineage-a" {
			t.Fatalf("duplicate hot trace = %+v, want covered by lineage-a", tr)
		}
		break
	}

	pinnedDuplicate := sharedB
	pinnedDuplicate.Pinned = true
	if prior, duplicate := hotSlotDuplicate(pinnedDuplicate, []Candidate{sharedA}); duplicate {
		t.Fatalf("pinned candidate was absorbed through lineage by %q", prior)
	}
	pinnedDuplicate.Text = sharedA.Text
	if _, duplicate := hotSlotDuplicate(pinnedDuplicate, []Candidate{sharedA}); !duplicate {
		t.Fatal("pinned candidate must still deduplicate identical canonical text")
	}
}
