package overview

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
)

type stubModel struct {
	fn func(step string, user string) any
}

func (m *stubModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	out := m.fn(r.Step, r.User)
	b, _ := json.Marshal(out)
	return model.Response{Text: string(b)}, nil
}

// Tests that both recount paths (RefreshWithOptions standard weekly.go:recount and
// ApplicabilityMergeOn weekly_scoped.go:recountScopedWithClaims) preserve Hard,
// HardSource, Rooted, Lifecycle, and Gate for hard contracts even with single-scene
// non-confirmed evidence.
func TestHardRatchetBothRecountPaths(t *testing.T) {
	e1 := action("e1", entry.Interaction, "greenhouse", entry.SrcAssistant, "2026-11-10", "water herbs before sunrise")
	st := state(e1)
	ts := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

	makePattern := func() *Pattern {
		return &Pattern{
			ID:          "ov:0000000001",
			Facet:       string(entry.Interaction),
			Kind:        KindContract,
			Lifecycle:   Core,
			Hard:        true,
			HardSource:  HardSourceLegacyGrandfathered,
			Rooted:      true,
			Text:        "Always water the greenhouse herbs before sunrise",
			EvidenceIDs: []string{"e1"},
			Created:     "2026-10-01T00:00:00Z",
		}
	}

	// Path 1: standard RefreshWithOptions (ApplicabilityMergeOff -> weekly.go recount).
	sOff := newState()
	sOff.Patterns["ov:0000000001"] = makePattern()
	RefreshWithOptions(st, sOff, ts, RefreshOptions{ApplicabilityMerge: ApplicabilityMergeOff})
	pOff := sOff.Patterns["ov:0000000001"]
	if !pOff.Hard || pOff.HardSource != HardSourceLegacyGrandfathered || !pOff.Rooted || pOff.Lifecycle != Core || pOff.Gate != "" {
		t.Fatalf("standard refresh broke hard invariant: Hard=%v HardSource=%q Rooted=%v Lifecycle=%q Gate=%q",
			pOff.Hard, pOff.HardSource, pOff.Rooted, pOff.Lifecycle, pOff.Gate)
	}

	// Path 2: ApplicabilityMergeOn RefreshWithOptions + direct recountScopedWithClaims (weekly_scoped.go).
	sOn := newState()
	sOn.Patterns["ov:0000000001"] = makePattern()
	RefreshWithOptions(st, sOn, ts, RefreshOptions{ApplicabilityMerge: ApplicabilityMergeOn})
	pOn := sOn.Patterns["ov:0000000001"]
	if !pOn.Hard || pOn.HardSource != HardSourceLegacyGrandfathered || !pOn.Rooted || pOn.Lifecycle != Core || pOn.Gate != "" {
		t.Fatalf("scoped refresh broke hard invariant: Hard=%v HardSource=%q Rooted=%v Lifecycle=%q Gate=%q",
			pOn.Hard, pOn.HardSource, pOn.Rooted, pOn.Lifecycle, pOn.Gate)
	}

	pScoped := makePattern()
	recountScopedWithClaims(st, pScoped, "", curate.ClaimsReadOff, nil)
	if !pScoped.Hard || pScoped.HardSource != HardSourceLegacyGrandfathered || !pScoped.Rooted || pScoped.Lifecycle != Core || pScoped.Gate != "" {
		t.Fatalf("recountScopedWithClaims broke hard invariant: Hard=%v HardSource=%q Rooted=%v Lifecycle=%q Gate=%q",
			pScoped.Hard, pScoped.HardSource, pScoped.Rooted, pScoped.Lifecycle, pScoped.Gate)
	}
}

// Tests that merge protection in Reconcile rejects hard patterns as merged-away
// targets, preserves stronger HardSource on keep, and prevents model text from overwriting
// a hard keep pattern's text.
func TestHardMergeProtectionAndInheritance(t *testing.T) {
	e1 := action("e1", entry.Interaction, "library", entry.SrcAssistant, "2026-11-01", "keep shelves sorted")
	e2 := action("e2", entry.Interaction, "kitchen", entry.SrcAsk, "2026-11-10", "label spice jars")
	e3 := action("e3", entry.Interaction, "garden", entry.SrcAgent, "2026-11-18", "lock shed at dusk")
	st := state(e1, e2, e3)

	// Subtest A: Reconcile rejects hard x as merge source, and preserves keep.Text + keep.HardSource when merging non-hard y.
	s := newState()
	s.Patterns["ov:0000000001"] = &Pattern{
		ID: "ov:0000000001", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Text: "Keep library shelves sorted by author", EvidenceIDs: []string{"e1"},
	}
	s.Patterns["ov:0000000002"] = &Pattern{
		ID: "ov:0000000002", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Hard: true, HardSource: HardSourceLegacyGrandfathered, Rooted: true,
		Text: "Never leave the greenhouse gate unlatched", EvidenceIDs: []string{"e2"},
	}
	s.Patterns["ov:0000000003"] = &Pattern{
		ID: "ov:0000000003", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Hard: true, HardSource: HardSourceUserConfirmed, Rooted: true,
		Text: "Always label kitchen spice jars clearly", EvidenceIDs: []string{"e3"},
	}
	s.Patterns["ov:0000000004"] = &Pattern{
		ID: "ov:0000000004", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Text: "Put dates on kitchen jars", EvidenceIDs: []string{"e1"},
	}

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	r := &Runner{
		Long:  "stub",
		Short: "stub",
		M: &stubModel{fn: func(step, user string) any {
			var in reconcileInput
			_ = json.Unmarshal([]byte(user), &in)
			byText := map[string]string{}
			for _, p := range in.Patterns {
				byText[p.Text] = p.ID
			}
			return reconcileOutput{
				Merges: []reconcileMerge{
					{
						Keep:  byText["Keep library shelves sorted by author"],
						Merge: []string{byText["Never leave the greenhouse gate unlatched"]},
						Text:  "Merged model text that should not apply",
					},
					{
						Keep:  byText["Always label kitchen spice jars clearly"],
						Merge: []string{byText["Put dates on kitchen jars"]},
						Text:  "Model rewrite that must not overwrite hard keep text",
					},
				},
			}
		}},
	}
	if _, err := r.Reconcile(context.Background(), st, s, &Run{Counts: map[string]int{}}, "", "2026-12-12T00:00:00Z"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	hardX := s.Patterns["ov:0000000002"]
	if !hardX.Used() || hardX.HardSource != HardSourceLegacyGrandfathered || !hardX.Hard {
		t.Fatalf("hard pattern was merged away: Lifecycle=%q Hard=%v HardSource=%q", hardX.Lifecycle, hardX.Hard, hardX.HardSource)
	}
	hardKeep := s.Patterns["ov:0000000003"]
	if hardKeep.HardSource != HardSourceUserConfirmed || hardKeep.Text != "Always label kitchen spice jars clearly" {
		t.Fatalf("hard keep mutated: HardSource=%q Text=%q", hardKeep.HardSource, hardKeep.Text)
	}
	if s.Patterns["ov:0000000004"].Lifecycle != Retired {
		t.Fatalf("expected non-hard y to be retired after merge, got %q", s.Patterns["ov:0000000004"].Lifecycle)
	}
	if !strings.Contains(logBuf.String(), `"op":"merge_blocked"`) || !strings.Contains(logBuf.String(), `"id":"ov:0000000002"`) {
		t.Fatalf("expected merge_blocked audit log for ov:0000000002, got: %s", logBuf.String())
	}

	// Subtest B: mergeHardSource precedence.
	k := &Pattern{HardSource: HardSourceLegacyGrandfathered}
	mergeHardSource(k, &Pattern{HardSource: HardSourceSeedHard})
	if k.HardSource != HardSourceSeedHard || !k.Hard || !k.Rooted {
		t.Fatalf("expected seed_hard to beat legacy_grandfathered, got %+v", k)
	}
	mergeHardSource(k, &Pattern{HardSource: HardSourceUserConfirmed})
	if k.HardSource != HardSourceUserConfirmed {
		t.Fatalf("expected user_confirmed to beat seed_hard, got %q", k.HardSource)
	}
	mergeHardSource(k, &Pattern{HardSource: HardSourceLegacyGrandfathered})
	if k.HardSource != HardSourceUserConfirmed {
		t.Fatalf("mergeHardSource must not downgrade user_confirmed, got %q", k.HardSource)
	}
}

// Tests that ops-runbook heuristics do not change Kind or strip Hard on hard patterns
// across recount, recountScopedWithClaims, and Reconcile, and verifies samePattern includes HardSource.
func TestHardOpsRunbookHeuristicExemptAndSamePattern(t *testing.T) {
	e1 := action("e1", entry.Interaction, "workshop", entry.SrcAssistant, "2026-11-10", "never run docker prune without asking")
	st := state(e1)

	p := &Pattern{
		ID:          "ov:0000000005",
		Facet:       string(entry.Interaction),
		Kind:        KindContract,
		Lifecycle:   Core,
		Hard:        true,
		HardSource:  HardSourceLegacyGrandfathered,
		Rooted:      true,
		Text:        "Never run docker system prune or systemctl restart without confirmation",
		EvidenceIDs: []string{"e1"},
	}

	recount(st, p, "")
	if p.Kind != KindContract || !p.Hard {
		t.Fatalf("recount diverted hard contract to ops_runbook: Kind=%q Hard=%v", p.Kind, p.Hard)
	}

	recountScopedWithClaims(st, p, "", curate.ClaimsReadOff, nil)
	if p.Kind != KindContract || !p.Hard {
		t.Fatalf("recountScopedWithClaims diverted hard contract: Kind=%q Hard=%v", p.Kind, p.Hard)
	}

	s := newState()
	s.Patterns[p.ID] = p
	r := &Runner{Long: "stub", Short: "stub", M: &stubModel{fn: func(string, string) any { return reconcileOutput{} }}}
	if _, err := r.Reconcile(context.Background(), st, s, &Run{Counts: map[string]int{}}, "", "2026-12-12T00:00:00Z"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if p.Kind != KindContract || !p.Hard {
		t.Fatalf("Reconcile stage 0 diverted hard contract: Kind=%q Hard=%v", p.Kind, p.Hard)
	}

	// samePattern must detect HardSource changes.
	cp := clonePattern(p)
	if !samePattern(p, cp) {
		t.Fatalf("expected identical patterns to match in samePattern")
	}
	cp.HardSource = HardSourceUserConfirmed
	if samePattern(p, cp) {
		t.Fatalf("expected samePattern to return false when HardSource differs")
	}
}

// Tests that Holder.Update blocks automatic mutations on all hard patterns
// and logs text-free hard_guard_blocked, while Holder.UpdateExplicitUser exempts ONLY
// allowedIDs (logging explicit_user_update) and still guards all other hard patterns.
func TestHolderUpdateGuardAndExplicitUserAllowlist(t *testing.T) {
	dir := t.TempDir()
	h, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	// Seed two hard patterns (prev has none yet, so initial insert is allowed).
	err = h.Update(func(s *State) (bool, error) {
		s.Patterns["ov:0000000001"] = &Pattern{
			ID: "ov:0000000001", Facet: string(entry.Interaction), Kind: KindContract,
			Lifecycle: Core, Hard: true, HardSource: HardSourceLegacyGrandfathered, Rooted: true,
			Text: "Keep garden tools dry in the shed",
		}
		s.Patterns["ov:0000000002"] = &Pattern{
			ID: "ov:0000000002", Facet: string(entry.Interaction), Kind: KindContract,
			Lifecycle: Core, Hard: true, HardSource: HardSourceLegacyGrandfathered, Rooted: true,
			Text: "Lock the library reading room at sunset",
		}
		return true, nil
	})
	if err != nil {
		t.Fatalf("seed Update: %v", err)
	}

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	// 1) Automatic Holder.Update tries to strip Hard and rewrite Text on both.
	err = h.Update(func(s *State) (bool, error) {
		for _, id := range []string{"ov:0000000001", "ov:0000000002"} {
			p := s.Patterns[id]
			p.Hard = false
			p.HardSource = ""
			p.Rooted = false
			p.Lifecycle = Candidate
			p.Text = "rewritten"
		}
		return true, nil
	})
	if err != nil {
		t.Fatalf("auto Update: %v", err)
	}
	snap := h.Snapshot()
	for id, wantText := range map[string]string{
		"ov:0000000001": "Keep garden tools dry in the shed",
		"ov:0000000002": "Lock the library reading room at sunset",
	} {
		p := snap.Patterns[id]
		if !p.Hard || p.HardSource != HardSourceLegacyGrandfathered || !p.Rooted || p.Lifecycle != Core || p.Text != wantText {
			t.Fatalf("auto Update was not guarded for %s: %+v", id, p)
		}
	}
	logs := logBuf.String()
	if strings.Count(logs, `"op":"hard_guard_blocked"`) != 2 {
		t.Fatalf("expected 2 hard_guard_blocked log lines, got:\n%s", logs)
	}
	if strings.Contains(logs, "garden tools") || strings.Contains(logs, "reading room") || strings.Contains(logs, "rewritten") {
		t.Fatalf("audit log must be text-free, got:\n%s", logs)
	}

	// 2) UpdateExplicitUser allows ONLY ov:0000000001; ov:0000000002 must still be guarded!
	logBuf.Reset()
	err = h.UpdateExplicitUser("user_unhard", []string{"ov:0000000001"}, func(s *State) (bool, error) {
		p1 := s.Patterns["ov:0000000001"]
		p1.Hard = false
		p1.HardSource = ""
		p1.Text = "Updated by user"

		p2 := s.Patterns["ov:0000000002"]
		p2.Hard = false
		p2.HardSource = ""
		p2.Text = "Unauthorized side-effect rewrite"
		return true, nil
	})
	if err != nil {
		t.Fatalf("UpdateExplicitUser: %v", err)
	}
	snap = h.Snapshot()
	if p1 := snap.Patterns["ov:0000000001"]; p1.Hard || p1.HardSource != "" || p1.Text != "Updated by user" {
		t.Fatalf("allowed ID ov:0000000001 should have been updated, got %+v", p1)
	}
	if p2 := snap.Patterns["ov:0000000002"]; !p2.Hard || p2.HardSource != HardSourceLegacyGrandfathered || p2.Text != "Lock the library reading room at sunset" {
		t.Fatalf("non-allowed ID ov:0000000002 must remain guarded, got %+v", p2)
	}
	logs = logBuf.String()
	if !strings.Contains(logs, `"op":"explicit_user_update"`) || !strings.Contains(logs, `"id":"ov:0000000001"`) || !strings.Contains(logs, `"reason":"user_unhard"`) {
		t.Fatalf("expected explicit_user_update log for ov:0000000001, got:\n%s", logs)
	}
	if !strings.Contains(logs, `"op":"hard_guard_blocked"`) || !strings.Contains(logs, `"id":"ov:0000000002"`) {
		t.Fatalf("expected hard_guard_blocked log for ov:0000000002, got:\n%s", logs)
	}
}

// Tests that settle does not demote or retire hard-source patterns on unchecked,
// overturned, or drifting verdicts and emits text-free settle_blocked audit logs.
func TestSettleHardSourceExemption(t *testing.T) {
	e1 := action("e1", entry.Interaction, "garden", entry.SrcAssistant, "2026-11-10", "keep garden gate closed")
	c1 := action("c1", entry.Interaction, "garden", entry.SrcAssistant, "2026-11-20", "left gate ajar once")
	c2 := action("c2", entry.Interaction, "garden", entry.SrcAssistant, "2026-11-22", "left gate ajar twice")
	st := state(e1, c1, c2)

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	p := &Pattern{
		ID: "ov:0000000010", Facet: string(entry.Interaction), Kind: KindContract,
		Lifecycle: Core, Hard: true, HardSource: HardSourceLegacyGrandfathered, Rooted: true,
		Text: "Always latch the garden gate", EvidenceIDs: []string{"e1"},
	}
	settle(st, p, nil, "", false, "", "2026-11-30", "", false)
	if p.Lifecycle != Core {
		t.Fatalf("unchecked settle demoted hard pattern: %q", p.Lifecycle)
	}
	settle(st, p, nil, "", true, "overturned", "2026-11-30", "", true)
	if p.Lifecycle != Core {
		t.Fatalf("overturned settle retired hard pattern: %q", p.Lifecycle)
	}
	settle(st, p, []string{"c1", "c2"}, "", false, "drifting", "2026-11-30", "", true)
	if p.Lifecycle != Core {
		t.Fatalf("drifting settle demoted hard pattern: %q", p.Lifecycle)
	}
	if strings.Count(logBuf.String(), `"op":"settle_blocked"`) != 3 {
		t.Fatalf("expected 3 settle_blocked audit logs, got:\n%s", logBuf.String())
	}
	if strings.Contains(logBuf.String(), "garden gate") {
		t.Fatalf("settle_blocked audit log must be text-free, got:\n%s", logBuf.String())
	}
}

// Tests that RefreshWithOptions emits hard_guard_blocked (reason=evidence_gone_needs_review,
// to=retired) and keeps hard-source patterns alive when all their evidence entries are deleted.
func TestRefreshGoneHardAuditLog(t *testing.T) {
	e1 := action("e1", entry.Interaction, "kitchen", entry.SrcAssistant, "2026-11-10", "turn off stove")
	e1.Deleted = true
	st := state(e1)
	s := newState()
	s.Patterns["ov:0000000011"] = &Pattern{
		ID: "ov:0000000011", Facet: string(entry.Interaction), Kind: KindContract,
		Lifecycle: Core, Hard: true, HardSource: HardSourceLegacyGrandfathered, Rooted: true,
		Text: "Always turn off the kitchen stove", EvidenceIDs: []string{"e1"},
	}

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	RefreshWithOptions(st, s, time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC), RefreshOptions{ApplicabilityMerge: ApplicabilityMergeOff})
	if p := s.Patterns["ov:0000000011"]; !p.Used() || !p.Hard {
		t.Fatalf("hard pattern with gone evidence should remain used: %+v", p)
	}
	logs := logBuf.String()
	if !strings.Contains(logs, `"op":"hard_guard_blocked"`) || !strings.Contains(logs, `"to":"retired"`) ||
		!strings.Contains(logs, `"reason":"evidence_gone_needs_review"`) || !strings.Contains(logs, `"id":"ov:0000000011"`) {
		t.Fatalf("expected hard_guard_blocked/evidence_gone_needs_review audit log, got:\n%s", logs)
	}
	if strings.Contains(logs, "kitchen stove") {
		t.Fatalf("gone audit log must be text-free, got:\n%s", logs)
	}
}

// Tests applyHardGuard strict HardSource ranking, inferred Kind/Facet restoration,
// and Exception/Poles preservation.
func TestApplyHardGuardStrictRankFacetAndExceptionPoles(t *testing.T) {
	prev := newState()
	prev.Patterns["ov:0000000012"] = &Pattern{
		ID: "ov:0000000012", Facet: string(entry.Interaction), Kind: "",
		Lifecycle: Scoped, Hard: true, HardSource: HardSourceLegacyGrandfathered, Rooted: true,
		Text: "Keep library quiet", Exception: "except during workshops",
		Poles: []Pole{{When: "morning", Choice: "silent"}, {When: "evening", Choice: "whisper"}},
	}
	next := prev.clone()
	np := next.Patterns["ov:0000000012"]
	np.HardSource = "unknown_source"
	np.Facet = string(entry.Tools) // would change inferred KindOf() to ops_runbook
	np.Exception = ""
	np.Poles = nil

	var logs []string
	guarded := applyHardGuard(prev, next, nil, func(format string, args ...any) {
		logs = append(logs, format)
	})
	if guarded != 1 {
		t.Fatalf("expected guarded=1, got %d", guarded)
	}
	if np.HardSource != HardSourceLegacyGrandfathered {
		t.Fatalf("unknown HardSource should be rejected, got %q", np.HardSource)
	}
	if np.KindOf() != KindContract || np.Facet != string(entry.Interaction) {
		t.Fatalf("expected KindOf=contract and Facet=interaction, got Kind=%q Facet=%q", np.Kind, np.Facet)
	}
	if np.Exception != "except during workshops" || len(np.Poles) != 2 {
		t.Fatalf("expected Exception and Poles restored, got Exception=%q Poles=%+v", np.Exception, np.Poles)
	}
}

// Tests Monthly era_close text-free audit log and syncOpsRunbookEntries
// skipping existing hard patterns.
func TestMonthlyAndContractsHardProtection(t *testing.T) {
	st := fixture()
	s := newState()
	if _, err := runner(&fakeModel{}).Weekly(context.Background(), st, s, "2026-W47", ""); err != nil {
		t.Fatalf("Weekly: %v", err)
	}
	p := byText(s, "tries a small pilot before any rollout")
	if p == nil || p.Lifecycle != Core {
		t.Fatalf("expected core pattern from Weekly, got %+v", p)
	}

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	if _, err := runner(&fakeModel{}).Monthly(context.Background(), st, s, "2027-02", "2027-03-01"); err != nil {
		t.Fatalf("Monthly: %v", err)
	}
	if p.Lifecycle != EraClosed {
		t.Fatalf("expected non-hard quiet project-bound pattern to be EraClosed, got %q", p.Lifecycle)
	}
	if !strings.Contains(logBuf.String(), `"op":"era_close"`) || !strings.Contains(logBuf.String(), `"id":"`+p.ID+`"`) {
		t.Fatalf("expected era_close audit log for %s, got:\n%s", p.ID, logBuf.String())
	}
	if strings.Contains(logBuf.String(), "pilot before any rollout") {
		t.Fatalf("era_close audit log must be text-free, got:\n%s", logBuf.String())
	}

	// syncOpsRunbookEntries must not overwrite an existing hard pattern with matching ID.
	opsEv := action("ops1", entry.Tools, "workshop", entry.SrcAssistant, "2026-11-10", "restart docker daemon")
	stOps := state(opsEv)
	id := patternID(KindOpsRunbook+":"+string(opsEv.Facet), opsEv.Object, opsEv.Situation, opsEv.Shown())
	sOps := newState()
	sOps.Patterns[id] = &Pattern{
		ID: id, Facet: string(entry.Tools), Kind: KindContract, Lifecycle: Core,
		Hard: true, HardSource: HardSourceLegacyGrandfathered, Rooted: true,
		Text: "Protected hard contract text", EvidenceIDs: []string{"ops1"},
	}
	syncOpsRunbookEntries(stOps, sOps, []*entry.Entry{opsEv}, "", "2026-12-12T00:00:00Z", &Run{Counts: map[string]int{}})
	if p := sOps.Patterns[id]; p.Kind != KindContract || !p.Hard || p.Text != "Protected hard contract text" {
		t.Fatalf("syncOpsRunbookEntries mutated hard pattern: %+v", p)
	}
}

// Tests Monthly blocking hard merge sources (zero-text merge_blocked log) and
// exempting hard patterns from 90d EraClosed and driftRetire.
func TestMonthlyHardMergeBlockedAndExemptFromEraCloseAndDriftRetire(t *testing.T) {
	e1 := action("e1", entry.Interaction, "library-a", entry.SrcAssistant, "2026-06-01", "quiet reading room")
	e2 := action("e2", entry.Interaction, "library-b", entry.SrcAsk, "2026-06-10", "keep books dry")
	st := state(e1, e2)
	s := newState()
	s.Patterns["ov:0000000020"] = &Pattern{
		ID: "ov:0000000020", Facet: string(entry.Interaction), Kind: KindContract,
		Lifecycle: Core, Text: "Keep reading room tidy", EvidenceIDs: []string{"e1"},
	}
	s.Patterns["ov:0000000021"] = &Pattern{
		ID: "ov:0000000021", Facet: string(entry.Interaction), Kind: KindContract,
		Lifecycle: Core, Hard: true, HardSource: HardSourceLegacyGrandfathered, Rooted: true,
		LastEvidence: "2026-06-01", Text: "Never bring open drinks into the library archive",
		EvidenceIDs: []string{"e2"},
	}
	s.Patterns["ov:0000000022"] = &Pattern{
		ID: "ov:0000000022", Facet: string(entry.Interaction), Kind: KindContract,
		Lifecycle: Drifting, DriftMonths: driftRetire, Hard: true, HardSource: HardSourceLegacyGrandfathered, Rooted: true,
		Text: "Always log greenhouse humidity at dusk", EvidenceIDs: []string{"e1"},
	}

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	r := &Runner{
		Long: "stub", Short: "stub",
		M: &stubModel{fn: func(step, user string) any {
			switch step {
			case "overview_merge":
				var in mergeInput
				_ = json.Unmarshal([]byte(user), &in)
				byText := map[string]string{}
				for _, p := range in.Patterns {
					byText[p.Text] = p.ID
				}
				if k, m := byText["Keep reading room tidy"], byText["Never bring open drinks into the library archive"]; k != "" && m != "" {
					return mergeOutput{Groups: []mergeGroup{{Keep: k, Merge: []string{m}, Text: "Merged text"}}}
				}
				return mergeOutput{}
			case "overview_counter":
				return counterOutput{}
			default:
				return reconcileOutput{}
			}
		}},
	}
	if _, err := r.Monthly(context.Background(), st, s, "2026-11", "2026-12-01"); err != nil {
		t.Fatalf("Monthly: %v", err)
	}
	if p := s.Patterns["ov:0000000021"]; !p.Used() || p.Lifecycle == EraClosed || p.Lifecycle == Retired || p.Text != "Never bring open drinks into the library archive" {
		t.Fatalf("hard pattern must survive Monthly merge and 90d era_close: %+v", p)
	}
	if p := s.Patterns["ov:0000000022"]; p.Lifecycle == Retired {
		t.Fatalf("hard drifting pattern must not be retired by driftRetire: %+v", p)
	}
	logs := logBuf.String()
	if !strings.Contains(logs, `"op":"merge_blocked"`) || !strings.Contains(logs, `"id":"ov:0000000021"`) {
		t.Fatalf("expected merge_blocked audit log in Monthly, got:\n%s", logs)
	}
	if strings.Contains(logs, "open drinks") {
		t.Fatalf("Monthly merge_blocked audit log must be text-free, got:\n%s", logs)
	}
}

// Tests applyContractProposals and applyContractProposalsScoped preserving non-empty
// Text, Situation, Choice, Exception, and Used lifecycle on hard-source contracts.
func TestApplyContractProposalsAndScopedHardProtection(t *testing.T) {
	e1 := action("e1", entry.Interaction, "kitchen", entry.SrcAssistant, "2026-11-10", "label jars")
	st := state(e1)
	prop := contractProposal{
		Extends:   "p1",
		Rules:     []string{"e1"},
		Text:      "Model rewritten contract text",
		Situation: "new model situation",
		Choice:    "new model choice",
		Exception: "new model exception",
	}

	makeHard := func() *Pattern {
		return &Pattern{
			ID: "ov:0000000030", Facet: string(entry.Interaction), Kind: KindContract,
			Lifecycle: Scoped, Hard: true, HardSource: HardSourceLegacyGrandfathered, Rooted: true,
			Text: "Original hard contract text", Situation: "original situation",
			Choice: "original choice", Exception: "original exception",
			EvidenceIDs: []string{"e1"},
		}
	}

	// Standard applyContractProposals.
	s1 := newState()
	p1 := makeHard()
	s1.Patterns[p1.ID] = p1
	applyContractProposals(st, s1, map[string]*entry.Entry{"e1": e1}, map[string]*Pattern{"p1": p1},
		[]contractProposal{prop}, "", "2026-12-12T00:00:00Z", "en", &Run{Counts: map[string]int{}})
	if p1.Text != "Original hard contract text" || p1.Situation != "original situation" ||
		p1.Choice != "original choice" || p1.Exception != "original exception" || !p1.Used() {
		t.Fatalf("applyContractProposals mutated hard contract: %+v", p1)
	}

	// Scoped applyContractProposalsScoped (non-stock candidate-like or era-closed test: use Candidate? No, test non-stock hard).
	s2 := newState()
	p2 := makeHard()
	p2.Lifecycle = EraClosed // reaches mutation path in applyContractProposalsScoped
	s2.Patterns[p2.ID] = p2
	r := &Runner{ApplicabilityMerge: ApplicabilityMergeOn}
	r.applyContractProposalsScoped(st, s2, map[string]*entry.Entry{"e1": e1}, map[string]*Pattern{"p1": p2},
		[]contractProposal{prop}, "", "2026-12-12T00:00:00Z", "en", &Run{Counts: map[string]int{}})
	if p2.Text != "Original hard contract text" || p2.Situation != "original situation" ||
		p2.Choice != "original choice" || p2.Exception != "original exception" {
		t.Fatalf("applyContractProposalsScoped mutated hard contract: %+v", p2)
	}
}

// Tests Reconcile out.Tensions (skipping when all merge sources are hard; preserving
// Poles/Exception/Text on hard keep) and out.Reclassify (preserving KindContract on hard).
func TestReconcileTensionsAndReclassifyHardProtection(t *testing.T) {
	e1 := action("e1", entry.Interaction, "garden", entry.SrcAssistant, "2026-11-10", "water herbs")
	st := state(e1)
	s := newState()
	s.Patterns["ov:0000000040"] = &Pattern{
		ID: "ov:0000000040", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Text: "Non-hard keep pattern", EvidenceIDs: []string{"e1"},
	}
	s.Patterns["ov:0000000041"] = &Pattern{
		ID: "ov:0000000041", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Scoped,
		Hard: true, HardSource: HardSourceLegacyGrandfathered, Rooted: true,
		Text: "Hard tension target", Exception: "only during winter",
		EvidenceIDs: []string{"e1"},
	}

	r := &Runner{
		Long: "stub", Short: "stub",
		M: &stubModel{fn: func(step, user string) any {
			var in reconcileInput
			_ = json.Unmarshal([]byte(user), &in)
			byText := map[string]string{}
			for _, p := range in.Patterns {
				byText[p.Text] = p.ID
			}
			return reconcileOutput{
				Tensions: []reconcileTension{
					{
						Keep:  byText["Non-hard keep pattern"],
						Merge: []string{byText["Hard tension target"]},
						Text:  "Should be skipped because all merge sources are hard",
						Poles: []Pole{{When: "a", Choice: "b"}, {When: "c", Choice: "d"}},
					},
					{
						Keep:  byText["Hard tension target"],
						Text:  "Should not overwrite hard keep",
						Poles: []Pole{{When: "x", Choice: "y"}, {When: "z", Choice: "w"}},
					},
				},
				Reclassify: []reconcileReclassify{
					{ID: byText["Hard tension target"], TargetKind: KindOpsRunbook, Reason: "test"},
				},
			}
		}},
	}
	if _, err := r.Reconcile(context.Background(), st, s, &Run{Counts: map[string]int{}}, "", "2026-12-12T00:00:00Z"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if p := s.Patterns["ov:0000000040"]; p.Text != "Non-hard keep pattern" || len(p.Poles) != 0 {
		t.Fatalf("tension with all-hard merge sources should have been skipped: %+v", p)
	}
	if p := s.Patterns["ov:0000000041"]; p.Kind != KindContract || !p.Hard || p.Text != "Hard tension target" ||
		p.Exception != "only during winter" || len(p.Poles) != 0 {
		t.Fatalf("hard pattern mutated by Reconcile Tensions/Reclassify: %+v", p)
	}
}
