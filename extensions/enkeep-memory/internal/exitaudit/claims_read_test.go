package exitaudit

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

func mustClaimsForEntry(t *testing.T, e *entry.Entry, key entry.ClaimKey, rows []entry.ClaimCoord) *entry.Claims {
	t.Helper()
	c := entry.NewClaims()
	day := "2026-12-01"
	unit := "chats/synth-cl-" + e.ID
	if len(e.Evidence) > 0 {
		if e.Evidence[0].Day != "" {
			day = e.Evidence[0].Day
		}
		if e.Evidence[0].Ref != "" {
			unit = e.Evidence[0].Ref
		}
	}
	obs, err := entry.NewClaimObs(key, "", "", unit, day, false, rows)
	if err != nil {
		t.Fatalf("NewClaimObs(%s): %v", e.ID, err)
	}
	if err := c.Apply(obs); err != nil {
		t.Fatalf("Apply(%s): %v", e.ID, err)
	}
	c.Seen = entry.ClaimsSeenDigest(e.Evidence)
	return c
}

// TestExitAuditClaimsReadOnZeroContractMismatch verifies that with
// claims_read="on" both the contract path and the wired exit path share
// settle.BuildContractMembers through exitline.ReadingFromEntriesResolved,
// driving MembersContractMismatch to zero across nested containers and
// per-member corrections, while "off" and "shadow" remain byte-identical.
func TestExitAuditClaimsReadOnZeroContractMismatch(t *testing.T) {
	leafA := synthEntry("synth-leaf-a", "Label seed packets before storage.")
	leafA.Claims = mustClaimsForEntry(t, leafA,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		[]entry.ClaimCoord{{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
	)
	leafB := synthEntry("synth-leaf-b", "Water garden trays every morning.")
	leafB.Claims = mustClaimsForEntry(t, leafB,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		[]entry.ClaimCoord{{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
	)

	// Two-level container: inner class holds leafA; outer abstract holds inner + leafB.
	inner := synthEntry("synth-inner-class", "Garden storage habits.")
	inner.Grain = entry.Class
	inner.Members = []string{leafA.ID}

	outer := synthEntry("synth-outer-abs", "Garden daily routine.")
	outer.Grain = entry.Abstract
	outer.Members = []string{inner.ID, leafB.ID}

	// User-grade exclusion on leafB only (for ActorMain): under the old
	// pre-wiring exit model, reading outer from its own entry fields ignores
	// member corrections and causes a contract mismatch when inner is also
	// excluded; with claims_read="on" both sides evaluate the same member tree
	// so MembersContractMismatch is 0.
	log := []settle.ApplicabilityLogEvent{
		actorMainNarrowing("ev-leaf-a", leafA.ID, settle.ApplicabilityByUser),
		actorMainNarrowing("ev-leaf-b", leafB.ID, settle.ApplicabilityByUser),
	}
	groupOf := func(id string) string { return id }

	baseInput := Input{
		Today: auditToday,
		Exits: []Exit{
			perTurn(
				line(outer.ID, outer.Text, outer.ID),
				line("lr-synth-nested", "Ledger rule over container.", outer.ID),
				line("lr-synth-multi", "Ledger rule over two leaves.", leafA.ID, leafB.ID),
			),
		},
		Entries: entriesOf(leafA, leafB, inner, outer),
		Log:     log,
		GroupOf: groupOf,
		PerTurn: PerTurn{List: "legacy", Room: 1400},
	}

	offIn := baseInput
	offIn.ClaimsRead = exitline.ClaimsReadOff
	offRep := Run(offIn)
	if offRep.ClaimsRead != exitline.ClaimsReadOff {
		t.Fatalf("offRep.ClaimsRead = %q, want off", offRep.ClaimsRead)
	}

	shadowIn := baseInput
	shadowIn.ClaimsRead = exitline.ClaimsReadShadow
	shadowRep := Run(shadowIn)
	if shadowRep.ClaimsRead != exitline.ClaimsReadShadow {
		t.Fatalf("shadowRep.ClaimsRead = %q, want shadow", shadowRep.ClaimsRead)
	}

	offCmp := offRep
	offCmp.ClaimsRead = ""
	shadowCmp := shadowRep
	shadowCmp.ClaimsRead = ""
	offJSON, err := json.Marshal(offCmp)
	if err != nil {
		t.Fatalf("marshal off: %v", err)
	}
	shadowJSON, err := json.Marshal(shadowCmp)
	if err != nil {
		t.Fatalf("marshal shadow: %v", err)
	}
	if string(offJSON) != string(shadowJSON) {
		t.Fatalf("claims_read=shadow must be byte-identical to off:\noff:    %s\nshadow: %s", offJSON, shadowJSON)
	}
	// Precondition: legacy off mode exhibits contract mismatch because outer
	// is read from its own fields while the contract reads its members.
	if offRep.MembersContractMismatch == 0 {
		t.Fatalf("precondition failed: expected legacy off mode to detect members_contract_mismatch > 0, got 0")
	}

	onIn := baseInput
	onIn.ClaimsRead = exitline.ClaimsReadOn
	onRep := Run(onIn)
	if onRep.MembersContractMismatch != 0 {
		t.Fatalf("claims_read=on must yield members_contract_mismatch == 0, got %d (exits=%+v)", onRep.MembersContractMismatch, onRep.Exits)
	}
}

// TestExitAuditIndependentContractCatchesMemberBypass verifies that exitaudit
// derives the contract side independently from Line.Entries while evaluating
// the exit side from Line.ExitEntries: if an exit flattens or bypasses a class
// container (passing only the member without the class's user exclusion),
// MembersContractMismatch MUST be non-zero rather than silently passing.
func TestExitAuditIndependentContractCatchesMemberBypass(t *testing.T) {
	leaf := synthEntry("synth-ind-leaf", "Keep kiln vents clear during firing.")
	leaf.Claims = mustClaimsForEntry(t, leaf,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		[]entry.ClaimCoord{{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
	)
	cls := synthEntry("synth-ind-cls", "Kiln venting discipline.")
	cls.Grain = entry.Class
	cls.Members = []string{leaf.ID}

	clsNotHere := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-02T00:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     cls.ID,
		Dimension: settle.CorrectionDimensionActor,
		Actor:     settle.ActorMain,
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-ind-u", Day: "2026-12-02", N: 1},
	})
	brokenLine := Line{
		ID:          "ov-synth-broken",
		Text:        cls.Text,
		Entries:     []string{cls.ID},  // independent contract side owns the class
		ExitEntries: []string{leaf.ID}, // broken exit dropped class and read member alone
	}
	rep := Run(Input{
		Today:      auditToday,
		ClaimsRead: exitline.ClaimsReadOn,
		Exits:      []Exit{perTurn(brokenLine)},
		Entries:    entriesOf(leaf, cls),
		Log:        []settle.ApplicabilityLogEvent{clsNotHere},
		GroupOf:    settle.DefaultCorrectionGroupID,
		PerTurn:    PerTurn{List: "legacy", Room: 1400},
	})
	if rep.MembersContractMismatch != 1 {
		t.Fatalf("independent contract side must catch broken exit member bypass: MembersContractMismatch=%d, want 1 (exits=%+v)",
			rep.MembersContractMismatch, rep.Exits)
	}
}

// TestExitAuditIndependentContractThreeLevelConsistencyAndNoGroupCounts
// verifies that with depth-6 member expansion:
//  1. A 3-level chain A (abstract) -> C (class) -> L (leaf) produces zero
//     MembersContractMismatch whether the exit passes [A] or [A, C, L].
//  2. NoGroupReason audit counters record no_group_unstated,
//     no_group_user_rejected, and no_group_expired accurately while
//     non-live member cycles terminate cleanly.
func TestExitAuditIndependentContractThreeLevelConsistencyAndNoGroupCounts(t *testing.T) {
	leaf := synthEntry("synth-3lvl-audit-leaf", "Sweep potting bench before closing greenhouse.")
	leaf.Claims = mustClaimsForEntry(t, leaf,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		[]entry.ClaimCoord{{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
	)
	cls := synthEntry("synth-3lvl-audit-cls", "Evening greenhouse closing routine.")
	cls.Grain = entry.Class
	cls.Members = []string{leaf.ID}

	abs := synthEntry("synth-3lvl-audit-abs", "Greenhouse daily closing discipline.")
	abs.Grain = entry.Abstract
	abs.Members = []string{cls.ID}

	// 1. Both [abs] alone and [abs, cls, leaf] expand to leaf with 0 mismatch.
	singleRootLine := Line{
		ID:          "ov-synth-3lvl-root",
		Text:        abs.Text,
		Entries:     []string{abs.ID, cls.ID, leaf.ID},
		ExitEntries: []string{abs.ID},
	}
	healthyLine := Line{
		ID:      "ov-synth-3lvl-healthy",
		Text:    abs.Text,
		Entries: []string{abs.ID, cls.ID, leaf.ID},
	}
	repOK := Run(Input{
		Today:      auditToday,
		ClaimsRead: exitline.ClaimsReadOn,
		Exits:      []Exit{perTurn(singleRootLine, healthyLine)},
		Entries:    entriesOf(leaf, cls, abs),
		GroupOf:    settle.DefaultCorrectionGroupID,
		PerTurn:    PerTurn{List: "legacy", Room: 1400},
	})
	if repOK.MembersContractMismatch != 0 || !repOK.Pass {
		t.Fatalf("3-level lines must pass with 0 mismatch: pass=%v mismatch=%d exits=%+v",
			repOK.Pass, repOK.MembersContractMismatch, repOK.Exits)
	}

	// 2. Audit counters for NoGroupUnstated, NoGroupUserRejected, NoGroupExpired,
	// plus cyclic container termination.
	emptyStore := entry.NewClaims()
	emptyStore.SetSeen(nil)
	unstatedLeaf := synthEntry("synth-ng-unstated", "Label seed trays clearly.")
	unstatedLeaf.Evidence = nil
	unstatedLeaf.Claims = emptyStore

	wrongMember := synthEntry("synth-ng-wrong", "Wrong member.")
	wrongMember.Verdicts = []entry.Verdict{{Mark: "wrong", At: "2026-12-05T00:00:00Z", By: "user"}}
	rejCls := synthEntry("synth-ng-rej-cls", "Rejected class rule.")
	rejCls.Grain = entry.Class
	rejCls.Members = []string{wrongMember.ID}

	expMember := synthEntry("synth-ng-exp", "Expired member.")
	expMember.Status = entry.Retired
	expMember.ValidTo = "2026-11-01"
	expCls := synthEntry("synth-ng-exp-cls", "Expired class rule.")
	expCls.Grain = entry.Class
	expCls.Members = []string{expMember.ID}

	cycA := synthEntry("synth-ng-cyc-a", "Cyclic container A.")
	cycA.Grain = entry.Abstract
	cycA.Members = []string{"synth-ng-cyc-b"}
	cycB := synthEntry("synth-ng-cyc-b", "Cyclic container B.")
	cycB.Grain = entry.Class
	cycB.Members = []string{"synth-ng-cyc-a"}

	repNG := Run(Input{
		Today:      auditToday,
		ClaimsRead: exitline.ClaimsReadOn,
		Exits: []Exit{perTurn(
			line(unstatedLeaf.ID, unstatedLeaf.Text, unstatedLeaf.ID),
			line(rejCls.ID, rejCls.Text, rejCls.ID),
			line(expCls.ID, expCls.Text, expCls.ID),
			line(cycA.ID, cycA.Text, cycA.ID),
		)},
		Entries: entriesOf(unstatedLeaf, wrongMember, rejCls, expMember, expCls, cycA, cycB),
		GroupOf: settle.DefaultCorrectionGroupID,
		PerTurn: PerTurn{List: "legacy", Room: 1400},
	})
	if repNG.MembersContractMismatch != 0 {
		t.Fatalf("NoGroup audit lines MembersContractMismatch=%d, want 0 (exits=%+v)", repNG.MembersContractMismatch, repNG.Exits)
	}
	x := repNG.Exits[0]
	if x.NoGroupByReason[settle.NoGroupUnstated] != 2 || x.NoGroupByReason[settle.NoGroupUserRejected] != 1 || x.NoGroupByReason[settle.NoGroupExpired] != 1 {
		t.Fatalf("NoGroupByReason = %+v, want unstated=2 user_rejected=1 expired=1", x.NoGroupByReason)
	}
	if len(x.NoGroupUnstatedIDs) != 2 || x.NoGroupUnstatedIDs[0] != unstatedLeaf.ID || x.NoGroupUnstatedIDs[1] != cycA.ID {
		t.Fatalf("NoGroupUnstatedIDs = %+v, want [%s %s]", x.NoGroupUnstatedIDs, unstatedLeaf.ID, cycA.ID)
	}
	if len(x.Mismatch) != 1 || x.Mismatch[0].Line != rejCls.ID || x.Mismatch[0].Reason != string(settle.HideUserRejected) {
		t.Fatalf("Mismatch = %+v, want [%s:%s]", x.Mismatch, rejCls.ID, settle.HideUserRejected)
	}
	if len(x.Expired) != 1 || x.Expired[0].Line != expCls.ID || x.Expired[0].Reason != string(settle.HideExpired) {
		t.Fatalf("Expired = %+v, want [%s:%s]", x.Expired, expCls.ID, settle.HideExpired)
	}
}

// TestExitAuditOffShadowDoesNotPruneTopLeavesLiteral pins the pre-wiring
// contract behavior under claims_read=off (and shadow): when tops lists both a
// class C and its leaf L ([C, L]) and C carries a user exclusion, off/shadow do
// NOT prune L from tops, matching the baseline report JSON byte-for-byte.
func TestExitAuditOffShadowDoesNotPruneTopLeavesLiteral(t *testing.T) {
	leaf := synthEntry("synth-tl-leaf", "Keep watering cans upright after use.")
	cls := synthEntry("synth-tl-cls", "Watering can storage rule.")
	cls.Grain = entry.Class
	cls.Members = []string{leaf.ID}

	ev := actorMainNarrowing("ev-tl-cls-main", cls.ID, settle.ApplicabilityByUser)
	baseIn := Input{
		Today:   auditToday,
		Exits:   []Exit{perTurn(line("ov-tl-both", cls.Text, cls.ID, leaf.ID))},
		Entries: entriesOf(leaf, cls),
		Log:     []settle.ApplicabilityLogEvent{ev},
		GroupOf: settle.DefaultCorrectionGroupID,
		PerTurn: PerTurn{List: "legacy", Room: 1400},
	}

	const wantBaselineJSON = `{"today":"2026-12-07","pass":true,"lines_checked":1,"lines_unchecked":0,"readings_fit":true,"lines_without_entry":0,"members_contract_mismatch":0,"failures":[],"per_turn":{"list":"legacy","room":1400},"skipped":[],"not_seen":[],"exits":[{"name":"per_turn","lines":1,"bytes":27,"room":1400,"checked":1,"unchecked":[],"mismatch":[],"member_detail":[{"line":"ov-tl-both","entries":["synth-tl-cls","synth-tl-leaf"],"detail":"synth-tl-cls:actor_corrected"}],"expired":[],"dangling":[],"dangling_marked":[],"condition_dropped":[],"members_contract_mismatch":[],"no_entry":[]}],"corrections_log":{"events":1,"unreadable":[],"stopped":false,"user":1,"reading":0,"periodic":0,"reading_revokes_of_user":0,"missing_groups":[],"user_not_main":[],"supervisor_relayed":[]},"regression":{"answers":1,"probes":1,"violations":[],"unverifiable":[],"expired":[],"undetermined":[],"superseded":0},"line_stats_provided":false,"line_stats":null}`

	for _, mode := range []string{"", exitline.ClaimsReadOff, exitline.ClaimsReadShadow} {
		in := baseIn
		in.ClaimsRead = mode
		rep := Run(in)
		cmp := rep
		cmp.ClaimsRead = ""
		gotJSON, err := json.Marshal(cmp)
		if err != nil {
			t.Fatalf("marshal mode=%q: %v", mode, err)
		}
		if string(gotJSON) != wantBaselineJSON {
			t.Fatalf("exitaudit mode=%q diverged from baseline literal:\ngot:  %s\nwant: %s", mode, gotJSON, wantBaselineJSON)
		}
	}

	// Under claims_read=on, leaf L is pruned under its parent class C so C's
	// user exclusion applies to the line.
	onIn := baseIn
	onIn.ClaimsRead = exitline.ClaimsReadOn
	onRep := Run(onIn)
	if onRep.Pass || !hasFailure(onRep, CheckMismatch, 1) {
		t.Fatalf("claims_read=on must prune leaf under excluded class C: pass=%v failures=%+v", onRep.Pass, onRep.Failures)
	}
}
