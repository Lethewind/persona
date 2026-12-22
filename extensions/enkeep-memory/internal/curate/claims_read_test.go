package curate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func synthClaimsEntry(t *testing.T, id, text string, evs []entry.Evidence, specs []struct {
	key  entry.ClaimKey
	unit string
	day  string
	rows []entry.ClaimCoord
}) *entry.Entry {
	t.Helper()
	c := entry.NewClaims()
	for _, s := range specs {
		o, err := entry.NewClaimObs(s.key, "", "", s.unit, s.day, false, s.rows)
		if err != nil {
			t.Fatalf("NewClaimObs(%s): %v", id, err)
		}
		if _, err := c.Observe(o); err != nil {
			t.Fatalf("Observe(%s): %v", id, err)
		}
	}
	c.SetSeen(evs)
	return &entry.Entry{
		ID:       id,
		Facet:    entry.Interaction,
		Kind:     entry.KindRule,
		Grain:    entry.Action,
		Status:   entry.Stable,
		Origin:   entry.Behavior,
		Text:     text,
		First:    "2026-12-01",
		Last:     "2026-12-12",
		Count:    len(evs),
		Evidence: evs,
		Claims:   c,
	}
}

func TestClaimsReadConfigNormalizationAndEnv(t *testing.T) {
	if got := Defaults().ClaimsRead; got != ClaimsReadOff {
		t.Fatalf("Defaults().ClaimsRead = %q, want %q", got, ClaimsReadOff)
	}
	cases := map[string]string{
		"":         ClaimsReadOff,
		"off":      ClaimsReadOff,
		"OFF":      ClaimsReadOff,
		"shadow":   ClaimsReadShadow,
		" SHADOW ": ClaimsReadShadow,
		"on":       ClaimsReadOn,
		"ON":       ClaimsReadOn,
		"bogus":    ClaimsReadOff,
	}
	for raw, want := range cases {
		if got := NormalizeClaimsRead(raw); got != want {
			t.Fatalf("NormalizeClaimsRead(%q) = %q, want %q", raw, got, want)
		}
	}

	t.Setenv(ClaimsReadEnv, "")
	if got := (Config{ClaimsRead: ClaimsReadShadow}).ClaimsReadMode(); got != ClaimsReadShadow {
		t.Fatalf("config shadow mode = %q, want shadow", got)
	}
	t.Setenv(ClaimsReadEnv, "on")
	if got := (Config{ClaimsRead: ClaimsReadOff}).ClaimsReadMode(); got != ClaimsReadOn {
		t.Fatalf("env override = %q, want on", got)
	}
	t.Setenv(ClaimsReadEnv, "invalid")
	if got := (Config{ClaimsRead: ClaimsReadOn}).ClaimsReadMode(); got != ClaimsReadOff {
		t.Fatalf("invalid env must normalize to off, got %q", got)
	}
}

func TestSettleWithClaimsPerGroupExpiryAndOffShadowByteIdentical(t *testing.T) {
	st := &store.State{
		Entries:    map[string]*entry.Entry{},
		ActiveDays: []string{"2026-12-01", "2026-12-05", "2026-12-10", "2026-12-15"},
	}

	// Entry with one expired group (project-greenhouse until 2026-12-10) and
	// one open group (project-pantry), while legacy e.Vt carries the expired
	// end date 2026-12-10.
	evMixed := []entry.Evidence{
		{Source: "S1", Ref: "chats/synth-sm1", Day: "2026-12-01", Workspace: "project-greenhouse", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman},
		{Source: "S1", Ref: "chats/synth-sm2", Day: "2026-12-02", Workspace: "project-pantry", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman},
	}
	eMixed := synthClaimsEntry(t, "synth-sm-mixed", "Synthetic watering cadence.", evMixed, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-greenhouse"}}, Ss: entry.ClaimStated, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-sm1", day: "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Ws: "project-greenhouse", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		},
		{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-pantry"}}, Ss: entry.ClaimStated},
			unit: "chats/synth-sm2", day: "2026-12-02",
			rows: []entry.ClaimCoord{{S: "S1", Ws: "project-pantry", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		},
	})
	eMixed.Vt = &entry.ValidTime{T: "2026-12-10", P: entry.VTPrecDay}
	st.Entries[eMixed.ID] = eMixed

	tally := Tally{
		For:  []occurrence{{day: "2026-12-01"}, {day: "2026-12-02"}},
		Days: []string{"2026-12-01", "2026-12-02"},
	}

	srcOff := BuildClaimsSource(st, ClaimsReadOff, nil, nil, true, nil, nil)
	srcShadow := BuildClaimsSource(st, ClaimsReadShadow, nil, nil, true, nil, nil)
	srcOn := BuildClaimsSource(st, ClaimsReadOn, nil, nil, true, nil, nil)
	baseOff, askOff := SettleWithMode(st, eMixed, tally, "2026-12-15", ApplicabilityMergeOn)
	gotOff, gotAskOff := SettleWithClaimsSource(st, eMixed, tally, "2026-12-15", ApplicabilityMergeOn, srcOff)
	gotShadow, gotAskShadow := SettleWithClaimsSource(st, eMixed, tally, "2026-12-15", ApplicabilityMergeOn, srcShadow)
	if gotOff != baseOff || gotAskOff != askOff {
		t.Fatalf("off diverged from legacy SettleWithMode: got (%+v,%v) want (%+v,%v)", gotOff, gotAskOff, baseOff, askOff)
	}
	if gotShadow != baseOff || gotAskShadow != askOff {
		t.Fatalf("shadow diverged from legacy SettleWithMode: got (%+v,%v) want (%+v,%v)", gotShadow, gotAskShadow, baseOff, askOff)
	}
	if baseOff.Status != entry.Retired {
		t.Fatalf("legacy settleScoped on expired e.Vt expected Retired, got %+v", baseOff)
	}

	gotOn, _ := SettleWithClaimsSource(st, eMixed, tally, "2026-12-15", ApplicabilityMergeOn, srcOn)
	if gotOn.Status == entry.Retired {
		t.Fatalf("claims_read=on must not retire entry while pantry group is still open: %+v", gotOn)
	}

	// Entry where every group is expired retires under claims_read=on even when
	// legacy e.Vt is nil.
	evExp := []entry.Evidence{
		{Source: "S1", Ref: "chats/synth-se1", Day: "2026-12-01", Workspace: "project-greenhouse", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman},
	}
	eExp := synthClaimsEntry(t, "synth-sm-exp", "Synthetic frost cover window.", evExp, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-greenhouse"}}, Ss: entry.ClaimStated, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-se1", day: "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Ws: "project-greenhouse", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		},
	})
	st.Entries[eExp.ID] = eExp
	decExp, _ := SettleWithClaimsSource(st, eExp, tally, "2026-12-15", ApplicabilityMergeOff, BuildClaimsSource(st, ClaimsReadOn, nil, nil, true, nil, nil))
	if decExp.Status != entry.Retired {
		t.Fatalf("all claim groups expired must retire under claims_read=on, got %+v", decExp)
	}

	// Future start date stays Candidate under claims_read=on.
	evFut := []entry.Evidence{
		{Source: "S1", Ref: "chats/synth-sf1", Day: "2026-12-01", Workspace: "project-greenhouse", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman},
	}
	eFut := synthClaimsEntry(t, "synth-sm-fut", "Synthetic spring schedule.", evFut, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-greenhouse"}}, Ss: entry.ClaimStated, T: &entry.ClaimTime{F: "2026-12-20"}},
			unit: "chats/synth-sf1", day: "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Ws: "project-greenhouse", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		},
	})
	st.Entries[eFut.ID] = eFut
	decFut, _ := SettleWithClaimsSource(st, eFut, tally, "2026-12-15", ApplicabilityMergeOff, BuildClaimsSource(st, ClaimsReadOn, nil, nil, true, nil, nil))
	if decFut.Status != entry.Candidate {
		t.Fatalf("future start must stay Candidate under claims_read=on, got %+v", decFut)
	}
}

func TestEntryToSettleRecordWithClaimsDivergenceCases(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}

	// Divergence Case A: entry-level e.Vt.T ended 2026-12-10, while a later
	// direct sighting on 2026-12-12 reopened the fact without a time bound.
	// Under claims_read=on, slot settlement derives an open window matching
	// exits; under off/shadow, EntryToSettleRecord stays byte-identical and
	// shadow reports vtMismatch=true.
	evReopened := []entry.Evidence{
		{Source: "S1", Ref: "chats/synth-sv1a", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement},
		{Source: "S1", Ref: "chats/synth-sv1b", Day: "2026-12-12", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement},
	}
	eReopened := synthClaimsEntry(t, "synth-sv-reopened", "Synthetic role greenhouse lead.", evReopened, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		{
			key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-sv1a", day: "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		},
		{
			key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true},
			unit: "chats/synth-sv1b", day: "2026-12-12",
			rows: []entry.ClaimCoord{{S: "S1", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		},
	})
	eReopened.Kind = entry.KindState
	eReopened.Predicate = "self|career.level"
	eReopened.Choice = "synth-level-reopened"
	eReopened.Vt = &entry.ValidTime{T: "2026-12-10", P: entry.VTPrecDay}
	st.Entries[eReopened.ID] = eReopened

	resA, ok := ResolveEntrySlot(eReopened)
	if !ok {
		t.Fatal("ResolveEntrySlot failed on synthetic slot entry")
	}
	legacyA := EntryToSettleRecord(eReopened, resA)
	srcA := BuildClaimsSource(st, ClaimsReadOn, nil, nil, true, nil, nil)
	offA, misOffA := EntryToSettleRecordWithClaimsSource(eReopened, resA, "2026-12-15", ClaimsReadOff, srcA)
	if misOffA || !reflect.DeepEqual(offA, legacyA) {
		t.Fatalf("off must be byte-identical to EntryToSettleRecord: mis=%v rec=%+v want=%+v", misOffA, offA, legacyA)
	}
	shA, misShA := EntryToSettleRecordWithClaimsSource(eReopened, resA, "2026-12-15", ClaimsReadShadow, srcA)
	if !misShA || !reflect.DeepEqual(shA, legacyA) {
		t.Fatalf("shadow must keep legacy record and flag vtMismatch: mis=%v rec=%+v", misShA, shA)
	}
	onA, misOnA := EntryToSettleRecordWithClaimsSource(eReopened, resA, "2026-12-15", ClaimsReadOn, srcA)
	if !misOnA || onA.Vt != nil {
		t.Fatalf("claims_read=on reopened slot must derive open Vt (nil), got mis=%v vt=%+v", misOnA, onA.Vt)
	}
	if !settle.Valid(onA.Vt, settle.TimePoint("2026-12-15")) {
		t.Fatal("reopened slot record must remain valid at 2026-12-15")
	}

	// Divergence Case B: entry-level e.Vt is nil (first sighting open), while
	// a later sighting added explicit end 2026-12-10. Under claims_read=on,
	// settlement derives Vt.T=2026-12-10 so this expired value is NOT treated
	// as current on 2026-12-15 and never closes a fresh current value in the
	// same single-value slot.
	evLaterEnd := []entry.Evidence{
		{Source: "S1", Ref: "chats/synth-sv2a", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement},
		{Source: "S1", Ref: "chats/synth-sv2b", Day: "2026-12-05", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement},
	}
	eLaterEnd := synthClaimsEntry(t, "synth-sv-later-end", "Synthetic temporary planter.", evLaterEnd, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		{
			key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true},
			unit: "chats/synth-sv2a", day: "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		},
		{
			key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-sv2b", day: "2026-12-05",
			rows: []entry.ClaimCoord{{S: "S1", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		},
	})
	eLaterEnd.Kind = entry.KindState
	eLaterEnd.Predicate = "self|career.level"
	eLaterEnd.Choice = "synth-level-old"
	st.Entries[eLaterEnd.ID] = eLaterEnd

	resB, ok := ResolveEntrySlot(eLaterEnd)
	if !ok {
		t.Fatal("ResolveEntrySlot failed on case B")
	}
	legacyB := EntryToSettleRecord(eLaterEnd, resB)
	srcB := BuildClaimsSource(st, ClaimsReadOn, nil, nil, true, nil, nil)
	offB, misOffB := EntryToSettleRecordWithClaimsSource(eLaterEnd, resB, "2026-12-15", ClaimsReadOff, srcB)
	if misOffB || !reflect.DeepEqual(offB, legacyB) {
		t.Fatalf("case B off must match legacy: mis=%v rec=%+v", misOffB, offB)
	}
	shB, misShB := EntryToSettleRecordWithClaimsSource(eLaterEnd, resB, "2026-12-15", ClaimsReadShadow, srcB)
	if !misShB || !reflect.DeepEqual(shB, legacyB) {
		t.Fatalf("case B shadow must keep legacy and flag vtMismatch: mis=%v rec=%+v", misShB, shB)
	}
	onB, misOnB := EntryToSettleRecordWithClaimsSource(eLaterEnd, resB, "2026-12-15", ClaimsReadOn, srcB)
	if !misOnB || onB.Vt == nil || onB.Vt.T != "2026-12-10" {
		t.Fatalf("case B claims_read=on must derive Vt.T=2026-12-10, got mis=%v vt=%+v", misOnB, onB.Vt)
	}

	// Verify settle.Settle on a single-value slot picks the fresh value on
	// 2026-12-15 and does not let the expired winter-planter close it.
	freshRec := settle.Record{
		ID:    "synth-sv-fresh",
		Slot:  resB.Slot,
		Value: "synth-level-current",
		Kind:  entry.KindState,
		Evs: []entry.Evidence{{
			Source: "S1", Ref: "chats/synth-sv2c", Day: "2026-12-03",
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
		}},
	}
	dec := settle.Settle(settle.Input{
		Slot:    resB.Slot,
		Spec:    resB.Spec,
		Records: []settle.Record{onB, freshRec},
		AsOf:    "2026-12-15",
	})
	if len(dec.Current) != 1 || dec.Current[0].Value != "synth-level-current" {
		t.Fatalf("single-value slot on 2026-12-15 must settle to synth-level-current, got current=%+v closed=%+v", dec.Current, dec.Closed)
	}

	// Slot-level e.ValidTo closure must always remain enforced under claims_read=on.
	eClosed := *eReopened
	eClosed.ID = "synth-sv-closed"
	eClosed.ValidTo = "2026-12-08"
	onClosed, _ := EntryToSettleRecordWithClaimsSource(&eClosed, resA, "2026-12-15", ClaimsReadOn, BuildClaimsSource(st, ClaimsReadOn, nil, nil, true, nil, nil))
	if onClosed.Vt == nil || onClosed.Vt.T != "2026-12-08" {
		t.Fatalf("slot closure e.ValidTo must override open claims under claims_read=on, got vt=%+v", onClosed.Vt)
	}
}

func TestMergeWriteUnionsClaimsGroupsWithoutLoss(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := &Curator{St: st}

	evA := []entry.Evidence{
		{Source: "S1", Ref: "chats/synth-mg1", Day: "2026-12-01", Workspace: "project-greenhouse", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman},
	}
	evB := []entry.Evidence{
		{Source: "S1", Ref: "chats/synth-mg2", Day: "2026-12-02", Workspace: "project-pantry", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman},
	}
	eA := synthClaimsEntry(t, "synth-mg-a", "Synthetic label every jar.", evA, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-greenhouse"}}, Ss: entry.ClaimStated},
			unit: "chats/synth-mg1", day: "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Ws: "project-greenhouse", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		},
	})
	eB := synthClaimsEntry(t, "synth-mg-b", "Synthetic label every jar.", evB, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-pantry"}}, Ss: entry.ClaimStated, T: &entry.ClaimTime{U: "2026-12-20"}},
			unit: "chats/synth-mg2", day: "2026-12-02",
			rows: []entry.ClaimCoord{{S: "S1", Ws: "project-pantry", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		},
	})
	st.S.Entries[eA.ID] = eA
	st.S.Entries[eB.ID] = eB
	groupA := eA.Claims.G[0].ID
	groupB := eB.Claims.G[0].ID

	if err := c.Merge(eB.ID, eA.ID, "synthetic dedup merge", "run-mg"); err != nil {
		t.Fatalf("Curator.Merge: %v", err)
	}
	merged := st.S.Entries[eA.ID]
	if merged.Claims == nil {
		t.Fatal("merged entry lost Claims")
	}
	if ok, why := merged.Claims.ReadableFor(merged.Evidence); !ok {
		t.Fatalf("merged Claims not readable: %s", why)
	}
	if merged.Claims.Group(groupA) == nil || merged.Claims.Group(groupB) == nil {
		t.Fatalf("merged Claims must union both groups without loss: got %d groups", len(merged.Claims.G))
	}
	// Hand-written expectations on reading the merged entry through per-group
	// claims reading: group A stays open at project-greenhouse, group B holds at
	// project-pantry before 2026-12-20 and expires after, and unrelated projects
	// are hidden.
	r, _ := ReadStateEntryClaimsWithSource(BuildClaimsSource(st.S, ClaimsReadOn, nil, nil, true, nil, nil), merged)
	if len(r.Groups) != 2 {
		t.Fatalf("merged reading groups = %d, want 2", len(r.Groups))
	}
	ghLate := settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona, Project: "project-greenhouse"}, Actor: settle.ActorWorker, Now: "2026-12-25"}
	if m := settle.MatchClaims(r, ghLate); !m.Shown || m.Cite {
		t.Fatalf("greenhouse on 2026-12-25: got shown=%v cite=%v, want true/false", m.Shown, m.Cite)
	}
	pantryEarly := settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona, Project: "project-pantry"}, Actor: settle.ActorWorker, Now: "2026-12-15"}
	if m := settle.MatchClaims(r, pantryEarly); !m.Shown || m.Cite {
		t.Fatalf("pantry on 2026-12-15: got shown=%v cite=%v, want true/false", m.Shown, m.Cite)
	}
	pantryLate := settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona, Project: "project-pantry"}, Actor: settle.ActorWorker, Now: "2026-12-25"}
	if m := settle.MatchClaims(r, pantryLate); m.Shown || m.Reason != settle.HideExpired {
		t.Fatalf("pantry on 2026-12-25: got shown=%v reason=%q, want false/%q", m.Shown, m.Reason, settle.HideExpired)
	}
	orchard := settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona, Project: "project-orchard"}, Actor: settle.ActorWorker, Now: "2026-12-15"}
	if m := settle.MatchClaims(r, orchard); m.Shown || m.Reason != settle.HidePlaceMismatch {
		t.Fatalf("unrelated orchard: got shown=%v reason=%q, want false/%q", m.Shown, m.Reason, settle.HidePlaceMismatch)
	}
}

func TestAuditClaimsStateCountersAndZeroRawText(t *testing.T) {
	const sentinel = "SYNTH_PRIVATE_GARDEN_SENTINEL_9421"
	st := &store.State{Entries: map[string]*entry.Entry{}}

	// 1. Entry with main-space exclusion missed by legacy Match.
	evMain := []entry.Evidence{
		{Source: "S1", Ref: "chats/synth-au1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman},
	}
	eMain := synthClaimsEntry(t, "synth-au-main", sentinel+" main rule", evMain, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
			unit: "chats/synth-au1", day: "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		},
	})
	eMain.Scopes = []entry.Scope{{Kind: entry.ScopeGlobal}}
	st.Entries[eMain.ID] = eMain

	// 2. Entry with rejected claims.
	eRej := &entry.Entry{
		ID: "synth-au-rej", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.Behavior,
		Text: sentinel + " rejected", Evidence: evMain,
		Claims: &entry.Claims{V: entry.ClaimsVersion, Seen: entry.ClaimsSeenRejected},
	}
	st.Entries[eRej.ID] = eRej

	// 3. Entry with stale seen digest.
	eSeen := synthClaimsEntry(t, "synth-au-seen", sentinel+" stale seen", evMain, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		{
			key:  entry.ClaimKey{Ss: entry.ClaimStated},
			unit: "chats/synth-au1", day: "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		},
	})
	eSeen.Claims.Seen = "e1-0000000000000000"
	st.Entries[eSeen.ID] = eSeen

	// 4. Entry with >16 groups.
	c17 := entry.NewClaims()
	var ev17 []entry.Evidence
	for i := 0; i < 17; i++ {
		ws := "project-g" + string(rune('a'+i))
		ref := "chats/synth-g17-" + string(rune('a'+i))
		ev17 = append(ev17, entry.Evidence{Source: "S1", Ref: ref, Day: "2026-12-01", Workspace: ws, Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman})
		o, err := entry.NewClaimObs(
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: ws}}, Ss: entry.ClaimStated},
			"", "", ref, "2026-12-01", false,
			[]entry.ClaimCoord{{S: "S1", Ws: ws, Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c17.Observe(o); err != nil {
			t.Fatal(err)
		}
	}
	c17.SetSeen(ev17)
	st.Entries["synth-au-g17"] = &entry.Entry{
		ID: "synth-au-g17", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.Behavior,
		Text: sentinel + " seventeen groups", Evidence: ev17, Claims: c17,
	}

	// 5. Class container with a member whose member-level widening is dropped.
	mLeaf := synthClaimsEntry(t, "synth-au-leaf", sentinel+" leaf", evMain, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-greenhouse"}}, Ss: entry.ClaimStated},
			unit: "chats/synth-au1", day: "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Ws: "project-greenhouse", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		},
	})
	st.Entries[mLeaf.ID] = mLeaf
	st.Entries["synth-au-cls"] = &entry.Entry{
		ID: "synth-au-cls", Facet: entry.Interaction, Kind: entry.KindRule, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
		Text: sentinel + " class container", Members: []string{mLeaf.ID},
	}

	corrLog := []settle.ApplicabilityLogEvent{
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-02T00:00:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     SameTextGroupID(eMain.ID),
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Space: "main"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/synth-u1", Day: "2026-12-02", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-02T00:00:00Z",
			Type:      settle.ApplicabilityHereToo,
			Group:     SameTextGroupID(mLeaf.ID),
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-pantry"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/synth-u2", Day: "2026-12-02", N: 1},
		}),
	}

	sum := AuditClaimsState(st, corrLog, ClaimsAuditOptions{Now: "2026-12-15"})
	if sum.TotalLiveEntries != 6 {
		t.Fatalf("TotalLiveEntries = %d, want 6", sum.TotalLiveEntries)
	}
	if sum.RejectedClaimsCount != 1 || !reflect.DeepEqual(sum.RejectedClaimsIDs, []string{"synth-au-rej"}) {
		t.Fatalf("RejectedClaims = %d %v", sum.RejectedClaimsCount, sum.RejectedClaimsIDs)
	}
	if sum.VersionOrSeenMismatchCount != 1 || !reflect.DeepEqual(sum.VersionOrSeenMismatchIDs, []string{"synth-au-seen"}) {
		t.Fatalf("VersionOrSeenMismatch = %d %v", sum.VersionOrSeenMismatchCount, sum.VersionOrSeenMismatchIDs)
	}
	if sum.GroupsOver16Count != 1 || !reflect.DeepEqual(sum.GroupsOver16IDs, []string{"synth-au-g17"}) {
		t.Fatalf("GroupsOver16 = %d %v", sum.GroupsOver16Count, sum.GroupsOver16IDs)
	}
	if sum.LegacyMainSpaceExclusionMissedCount != 1 || !reflect.DeepEqual(sum.LegacyMainSpaceExclusionMissedIDs, []string{"synth-au-main"}) {
		t.Fatalf("LegacyMainSpaceExclusionMissed = %d %v", sum.LegacyMainSpaceExclusionMissedCount, sum.LegacyMainSpaceExclusionMissedIDs)
	}
	if len(sum.MemberWidensDropped["synth-au-cls"]) != 1 {
		t.Fatalf("MemberWidensDropped = %+v, want 1 event on synth-au-cls", sum.MemberWidensDropped)
	}

	raw, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), sentinel) {
		t.Fatalf("ClaimsAuditSummary JSON exposed raw entry text: %s", raw)
	}
}

// TestCurateSplitSiblingAndColdMemberUnifiedJudgment verifies that a split
// sibling (<id>-ap2) with a user correction AND a class referencing a cold-tier
// member produce the exact same judgment across exitline.ReadingFromEntriesResolved,
// ReadStateEntryClaimsWithSource, SettleWithClaimsSource, and EntryToSettleRecordWithClaimsSource.
func TestCurateSplitSiblingAndColdMemberUnifiedJudgment(t *testing.T) {
	evCold := []entry.Evidence{{
		Source: "S1", Ref: "chats/synth-cold-m", Day: "2026-12-01",
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
		Authority: entry.AuthDirectSelfStatement,
	}}
	coldMember := synthClaimsEntry(t, "synth-uni-cold-ap2", "Cold member rule.", evCold, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-cold-m", day: "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		},
	})
	coldMember.Scopes = []entry.Scope{{Kind: entry.ScopeGlobal}}
	coldMember.Status = entry.Dormant
	coldMember.First = "2026-09-01"
	coldMember.Last = "2026-09-01"

	cls := &entry.Entry{
		ID: "synth-uni-cls", Facet: entry.Interaction, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Class over cold split sibling.",
		Members: []string{coldMember.ID}, Count: 2, First: "2026-12-01", Last: "2026-12-05",
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.Lock()
	st.S.ActiveDays = []string{"2026-10-01", "2026-12-15"}
	st.S.Entries[coldMember.ID] = coldMember
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("st.Save: %v", err)
	}
	if err := st.Retier("2026-12-15"); err != nil {
		st.Unlock()
		t.Fatalf("st.Retier: %v", err)
	}
	st.S.Entries[cls.ID] = cls
	st.Unlock()

	if st.S.Entries[coldMember.ID] != nil || st.S.ColdEntryByID(coldMember.ID) == nil {
		t.Fatalf("precondition failed: expected %s in cold tier (hot=%v cold=%v)",
			coldMember.ID, st.S.Entries[coldMember.ID] != nil, st.S.ColdEntryByID(coldMember.ID) != nil)
	}

	// Part A: User project exclusion targets the exact sibling ID
	// "synth-uni-cold-ap2" (DefaultCorrectionGroupID preserves -ap<N> without
	// stripping), while the cold member's claim ended on 2026-12-10. All four
	// readers resolve the cold member + exact sibling correction identically,
	// and a base entry "synth-uni-cold" MUST NOT claim "synth-uni-cold-ap2"'s
	// correction.
	corrPartial := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-02T00:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     "synth-uni-cold-ap2",
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/u-cold", Day: "2026-12-02", N: 1},
	})
	corrLog := []settle.ApplicabilityLogEvent{corrPartial}
	corrIdx := settle.NewApplicabilityCorrectionIndex(corrLog)
	src := BuildClaimsSource(st.S, ClaimsReadOn, corrLog, corrIdx, true, nil, nil)

	// Negative control: base ID "synth-uni-cold" must not inherit -ap2 event.
	baseEntry := synthClaimsEntry(t, "synth-uni-cold", "Base sibling rule.", evCold, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
			unit: "chats/synth-cold-m", day: "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		},
	})
	rrBase := exitline.ReadingFromEntriesResolved(src, baseEntry.ID, []*entry.Entry{baseEntry}, settle.ClaimsContext{})
	if len(rrBase.Corrections) != 0 {
		t.Fatalf("base entry synth-uni-cold must not claim synth-uni-cold-ap2 event, got %+v", rrBase.Corrections)
	}

	// 1. Direct exitline reading resolves the cold member + split-sibling exclusion.
	rrExit := exitline.ReadingFromEntriesResolved(src, cls.ID, []*entry.Entry{cls}, settle.ClaimsContext{})
	compostSess := settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona, Project: "project-compost"}, Actor: settle.ActorWorker, Now: "2026-12-05"}
	if mr := settle.MatchClaims(rrExit.Reading, compostSess); mr.Shown || mr.Reason != settle.HidePlaceCorrected {
		t.Fatalf("exitline MatchClaims(cls) at project-compost = %+v, want Shown=false place_corrected", mr)
	}

	// 2. ReadStateEntryClaimsWithSource delegates to the exact same path.
	rCurate, corrCurate := ReadStateEntryClaimsWithSource(src, cls)
	if !reflect.DeepEqual(rCurate, rrExit.Reading) || !reflect.DeepEqual(corrCurate, rrExit.Corrections) {
		t.Fatalf("ReadStateEntryClaimsWithSource diverged from exitline.ReadingFromEntriesResolved")
	}

	// 3. Retirement (SettleWithClaimsSource) sees the cold member's expired valid time (2026-12-10).
	vt, exp, _ := settle.ClaimsEffectiveValidTime(rrExit.Reading, rrExit.Corrections, "2026-12-15")
	if !exp || vt == nil || vt.T != "2026-12-10" {
		t.Fatalf("precondition: expected cold member reading expired at 2026-12-10 on 2026-12-15, got vt=%+v exp=%v", vt, exp)
	}
	decRetire, _ := SettleWithClaimsSource(st.S, cls, Tally{}, "2026-12-15", "", src)
	if decRetire.Status != entry.Retired {
		t.Fatalf("SettleWithClaimsSource(cls) = %+v, want Status=Retired via cold member expiry", decRetire)
	}

	// 4. Slot settlement (EntryToSettleRecordWithClaimsSource) inherits the cold member's Vt.T.
	rec, _ := EntryToSettleRecordWithClaimsSource(cls, SlotResolution{Core: true, Slot: "self|loc.city"}, "2026-12-15", ClaimsReadOn, src)
	if rec.Vt == nil || rec.Vt.T != "2026-12-10" {
		t.Fatalf("EntryToSettleRecordWithClaimsSource(cls) Vt = %+v, want T=2026-12-10", rec.Vt)
	}

	// Part B: Excluding the sibling group everywhere (All=true) yields NoSend=true
	// (excluded_everywhere) in exitline and closes the slot at today in settle_v2.
	corrAll := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-03T00:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     "synth-uni-cold-ap2",
		Dimension: settle.CorrectionDimensionPlace,
		All:       true,
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/u-cold-all", Day: "2026-12-03", N: 1},
	})
	corrAllLog := []settle.ApplicabilityLogEvent{corrAll}
	srcAll := BuildClaimsSource(st.S, ClaimsReadOn, corrAllLog, settle.NewApplicabilityCorrectionIndex(corrAllLog), true, nil, nil)
	rrAll := exitline.ReadingFromEntriesResolved(srcAll, cls.ID, []*entry.Entry{cls}, settle.ClaimsContext{})
	wfAll := settle.FoldForWire(rrAll.Reading, rrAll.Corrections, "2026-12-05", false)
	if !wfAll.NoSend || wfAll.NoSendReason != settle.FoldNoSendExcludedEverywhere {
		t.Fatalf("exitline FoldForWire(cls, All=true) = (NoSend=%v Reason=%q), want NoSend excluded_everywhere", wfAll.NoSend, wfAll.NoSendReason)
	}
	recAll, _ := EntryToSettleRecordWithClaimsSource(cls, SlotResolution{Core: true, Slot: "self|loc.city"}, "2026-12-05", ClaimsReadOn, srcAll)
	if recAll.Vt == nil || recAll.Vt.T != "2026-12-05" {
		t.Fatalf("EntryToSettleRecordWithClaimsSource(cls, All=true) Vt = %+v, want T=2026-12-05", recAll.Vt)
	}
}

// TestRunSettleV2FailClosedOnCorruptCorrectionLog verifies fail-closed settlement:
// when applicability-corrections.jsonl contains a corrupt middle line, RunSettleV2
// falls back fail-closed to claims_read=off without applying the valid first half.
func TestRunSettleV2FailClosedOnCorruptCorrectionLog(t *testing.T) {
	t.Setenv(ClaimsReadEnv, "")
	ev := []entry.Evidence{{
		Source: "S1", Ref: "chats/synth-sv2-fc", Day: "2026-12-01",
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
		Authority: entry.AuthDirectSelfStatement,
	}}
	// Entry has legacy e.Vt == nil (open), while its Claims expired on 2026-12-10
	// AND the first line of the correction log excludes it everywhere.
	makeEntry := func() *entry.Entry {
		e := synthClaimsEntry(t, "synth-sv2-fc", "Lives in synth-city-a", ev, []struct {
			key  entry.ClaimKey
			unit string
			day  string
			rows []entry.ClaimCoord
		}{
			{
				key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
				unit: "chats/synth-sv2-fc", day: "2026-12-01",
				rows: []entry.ClaimCoord{{S: "S1", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
			},
		})
		e.Facet = entry.Persona
		e.Kind = entry.KindState
		e.Predicate = "self|residence"
		e.Origin = entry.SelfReport
		e.Status = entry.Stable
		e.Scopes = []entry.Scope{{Kind: entry.ScopeGlobal}}
		return e
	}

	eCheck := makeEntry()
	if res, ok := ResolveEntrySlot(eCheck); !ok || !settleV2EntryEligible(eCheck) {
		t.Fatalf("precondition failed: entry must be settle_v2 eligible with resolved slot (ok=%v res=%+v)", ok, res)
	}

	validFirst := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
		Group: eCheck.ID, Dimension: settle.CorrectionDimensionPlace, All: true,
		By:    settle.ApplicabilityByUser,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/u-fc", Day: "2026-12-02", N: 1},
	})
	line1, err := json.Marshal(validFirst)
	if err != nil {
		t.Fatal(err)
	}

	// Positive control: with a valid correction log, RunSettleV2 under claims_read=on
	// detects the valid-time/NoSend divergence (Totals.ClaimsVtMismatch == 1).
	cleanDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(cleanDir, store.ApplicabilityCorrectionsFile), append(line1, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	eClean := makeEntry()
	cClean := &Curator{
		St:  &store.Store{Dir: cleanDir, S: &store.State{Entries: map[string]*entry.Entry{eClean.ID: eClean}}},
		Cfg: Config{SettleV2: SettleV2Shadow, ClaimsRead: ClaimsReadOn},
	}
	repClean, err := cClean.RunSettleV2("2026-12-15", nil)
	if err != nil || repClean == nil || repClean.Totals.ClaimsVtMismatch != 1 || !reflect.DeepEqual(repClean.ClaimsVtMismatchIDs, []string{eClean.ID}) {
		t.Fatalf("positive control failed: clean log must detect 1 claims VT mismatch, got rep=%+v err=%v", repClean, err)
	}

	// Corrupt log: valid first line followed by broken JSON line -> fail-closed to off.
	corruptDir := t.TempDir()
	corruptBody := string(line1) + "\n{broken-json-line\n"
	if err := os.WriteFile(filepath.Join(corruptDir, store.ApplicabilityCorrectionsFile), []byte(corruptBody), 0o600); err != nil {
		t.Fatal(err)
	}
	eCorrupt := makeEntry()
	var logs []string
	cCorrupt := &Curator{
		St:   &store.Store{Dir: corruptDir, S: &store.State{Entries: map[string]*entry.Entry{eCorrupt.ID: eCorrupt}}},
		Cfg:  Config{SettleV2: SettleV2Shadow, ClaimsRead: ClaimsReadOn},
		Logf: func(format string, args ...any) { logs = append(logs, format) },
	}
	rep, err := cCorrupt.RunSettleV2("2026-12-15", nil)
	if err != nil {
		t.Fatalf("RunSettleV2 fail-closed returned error: %v", err)
	}
	if rep == nil {
		t.Fatal("RunSettleV2 returned nil report")
	}
	if rep.Totals.ClaimsVtMismatch != 0 || len(rep.ClaimsVtMismatchIDs) != 0 {
		t.Fatalf("fail-closed RunSettleV2 must fall back to off (0 claims diffs), got total=%d ids=%+v",
			rep.Totals.ClaimsVtMismatch, rep.ClaimsVtMismatchIDs)
	}
	if len(logs) == 0 {
		t.Fatal("expected sanitized warning log on unreadable correction log")
	}
}

// TestAuditClaimsStateHandWrittenDiffIDs pins AuditClaimsState's shadow
// comparison outputs (ShownDiffIDs, CiteDiffIDs, MemberExclusionFoldDiffIDs,
// and LegacyMainSpaceExclusionMissedIDs) with hand-written expected ID lists.
func TestAuditClaimsStateHandWrittenDiffIDs(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	mainCoord := entry.ClaimCoord{
		S: "S1", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user",
	}
	evMain := []entry.Evidence{{
		Source: "S1", Ref: "chats/synth-hd-main", Day: "2026-12-01",
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
	}}

	// 1. Entry with user NotHere on main space: legacy Match misses main-space
	// exclusion (Shown=true), while claims MatchClaims hides it (Shown=false).
	// Expected in both LegacyMainSpaceExclusionMissedIDs and ShownDiffIDs.
	eMain := synthClaimsEntry(t, "synth-hd-main", "Synthetic main space rule.", evMain, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{{
		key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-hd-main", day: "2026-12-01", rows: []entry.ClaimCoord{mainCoord},
	}})
	eMain.Scopes = []entry.Scope{{Kind: entry.ScopeGlobal}}
	st.Entries[eMain.ID] = eMain

	// 2. Entry where legacy Scopes is global with LegacyDefaultGlobal=true
	// (Origin=Behavior -> TriUnstated -> Cite=true at other projects) while
	// persisted Claims holds a direct-stated global group (TriUnlimited -> Cite=false).
	// Expected in CiteDiffIDs (and NOT in ShownDiffIDs).
	evCite := []entry.Evidence{{
		Source: "S1", Ref: "chats/synth-hd-cite", Day: "2026-12-01", Workspace: "project-greenhouse",
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
	}}
	eCite := synthClaimsEntry(t, "synth-hd-cite", "Synthetic cite diff rule.", evCite, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{{
		key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-hd-cite", day: "2026-12-01",
		rows: []entry.ClaimCoord{{S: "S1", Ws: "project-greenhouse", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
	}})
	eCite.Scopes = []entry.Scope{{Kind: entry.ScopeGlobal}}
	st.Entries[eCite.ID] = eCite

	// 3. Class container with two members:
	//    m1 (direct global + user NotHere project-compost) and
	//    m2 (direct project-greenhouse, no exclusion).
	// At project-compost: legacy Match(cls) shows via cls.Scopes=Global,
	// MatchClaims(cls) hides (m1 excluded, m2 limited to project-greenhouse),
	// and FoldForWire(cls, ownCorr=nil) folds m1's TriUnlimited to Where=Any
	// without project-compost in Where.Excluded (WireMatch=true).
	// Expected in both MemberExclusionFoldDiffIDs and ShownDiffIDs.
	evM1 := []entry.Evidence{{
		Source: "S1", Ref: "chats/synth-hd-m1", Day: "2026-12-01",
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
	}}
	m1 := synthClaimsEntry(t, "synth-hd-m1", "Synthetic member one.", evM1, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{{
		key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-hd-m1", day: "2026-12-01", rows: []entry.ClaimCoord{mainCoord},
	}})
	m1.Origin = entry.SelfReport
	m1.Scopes = []entry.Scope{{Kind: entry.ScopeGlobal}}
	evM2 := []entry.Evidence{{
		Source: "S1", Ref: "chats/synth-hd-m2", Day: "2026-12-02", Workspace: "project-greenhouse",
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
	}}
	m2 := synthClaimsEntry(t, "synth-hd-m2", "Synthetic member two.", evM2, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{{
		key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-greenhouse"}}, Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-hd-m2", day: "2026-12-02",
		rows: []entry.ClaimCoord{{S: "S1", Ws: "project-greenhouse", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
	}})
	m2.Scopes = []entry.Scope{{Kind: entry.ScopeProject, Name: "project-greenhouse"}}
	cls := &entry.Entry{
		ID: "synth-hd-cls", Facet: entry.Interaction, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Stable, Origin: entry.SelfReport, Text: "Synthetic member fold diff class.",
		Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
		Members: []string{m1.ID, m2.ID},
		Count:   2, First: "2026-12-01", Last: "2026-12-02",
	}
	st.Entries[m1.ID] = m1
	st.Entries[m2.ID] = m2
	st.Entries[cls.ID] = cls
	st.Exits = &entry.Exits{Projects: []entry.KBProject{
		{ID: "kb-gh", Name: "project-greenhouse"},
		{ID: "kb-cp", Name: "project-compost"},
	}}

	corrLog := []settle.ApplicabilityLogEvent{
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-03T00:00:00Z", Type: settle.ApplicabilityNotHere,
			Group: eMain.ID, Dimension: settle.CorrectionDimensionPlace,
			Place: &settle.Place{System: settle.SystemPersona, Space: "main"},
			By:    settle.ApplicabilityByUser,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/u-hd1", Day: "2026-12-03", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-03T00:01:00Z", Type: settle.ApplicabilityNotHere,
			Group: m1.ID, Dimension: settle.CorrectionDimensionPlace,
			Place: &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
			By:    settle.ApplicabilityByUser,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/u-hd2", Day: "2026-12-03", N: 1},
		}),
	}

	sum := AuditClaimsState(st, corrLog, ClaimsAuditOptions{Now: "2026-12-15"})
	if sum.LegacyMainSpaceExclusionMissedCount != 1 || !reflect.DeepEqual(sum.LegacyMainSpaceExclusionMissedIDs, []string{"synth-hd-main"}) {
		t.Fatalf("LegacyMainSpaceExclusionMissed = (%d, %v), want (1, [synth-hd-main])", sum.LegacyMainSpaceExclusionMissedCount, sum.LegacyMainSpaceExclusionMissedIDs)
	}
	if sum.ShownDiffCount != 2 || !reflect.DeepEqual(sum.ShownDiffIDs, []string{"synth-hd-cls", "synth-hd-main"}) {
		t.Fatalf("ShownDiff = (%d, %v), want (2, [synth-hd-cls synth-hd-main])", sum.ShownDiffCount, sum.ShownDiffIDs)
	}
	if sum.CiteDiffCount != 1 || !reflect.DeepEqual(sum.CiteDiffIDs, []string{"synth-hd-cite"}) {
		t.Fatalf("CiteDiff = (%d, %v), want (1, [synth-hd-cite])", sum.CiteDiffCount, sum.CiteDiffIDs)
	}
	if sum.MemberExclusionFoldDiffCount != 1 || !reflect.DeepEqual(sum.MemberExclusionFoldDiffIDs, []string{"synth-hd-cls"}) {
		t.Fatalf("MemberExclusionFoldDiff = (%d, %v), want (1, [synth-hd-cls])", sum.MemberExclusionFoldDiffCount, sum.MemberExclusionFoldDiffIDs)
	}
}

// TestSettleSubsetShadowCountsClaimsReadSettleDiffAndOffOmitsKey verifies that
// under claims_read=shadow, settleSubset increments run.Counts["claims_read_settle_diff"]
// when on-mode retirement differs from legacy without changing entry.Status;
// under claims_read=off, the key is absent from run.Counts; under on, the entry retires.
func TestSettleSubsetShadowCountsClaimsReadSettleDiffAndOffOmitsKey(t *testing.T) {
	t.Setenv(ClaimsReadEnv, "")
	makeCurator := func(mode string) (*Curator, *store.Run, string) {
		t.Helper()
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		ev := []entry.Evidence{{
			Source: "S1", Ref: "chats/synth-sd-1", Day: "2026-12-01",
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
		}}
		eExp := synthClaimsEntry(t, "synth-sd-exp", "Synthetic frost fleece rule.", ev, []struct {
			key  entry.ClaimKey
			unit string
			day  string
			rows []entry.ClaimCoord
		}{{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-sd-1", day: "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		}})
		eExp.Origin = entry.SelfReport
		eExp.Status = entry.Stable
		eExp.Vt = nil // legacy thinks still open; persisted Claims expired 2026-12-10
		st.S.Entries[eExp.ID] = eExp
		st.S.ActiveDays = []string{"2026-12-01", "2026-12-15"}
		cfg := Defaults()
		cfg.ClaimsRead = mode
		c := &Curator{St: st, Cfg: cfg}
		run := &store.Run{ID: "run-sd-" + mode, Counts: map[string]int{}}
		return c, run, eExp.ID
	}

	// 1. Shadow: increments claims_read_settle_diff == 1 while preserving legacy Stable status.
	cShadow, runShadow, idShadow := makeCurator(ClaimsReadShadow)
	cShadow.settleSubset("2026-12-15", runShadow, map[string]bool{idShadow: true})
	if runShadow.Counts["claims_read_settle_diff"] != 1 {
		t.Fatalf("shadow run.Counts[claims_read_settle_diff] = %d, want 1 (counts=%+v)", runShadow.Counts["claims_read_settle_diff"], runShadow.Counts)
	}
	if got := cShadow.St.S.Entries[idShadow].Status; got != entry.Stable {
		t.Fatalf("shadow must not mutate status, got %q want Stable", got)
	}

	// 2. Off: key claims_read_settle_diff MUST be absent from run.Counts and status stays Stable.
	cOff, runOff, idOff := makeCurator(ClaimsReadOff)
	cOff.settleSubset("2026-12-15", runOff, map[string]bool{idOff: true})
	if _, exists := runOff.Counts["claims_read_settle_diff"]; exists {
		t.Fatalf("off run.Counts must omit claims_read_settle_diff, got %+v", runOff.Counts)
	}
	if got := cOff.St.S.Entries[idOff].Status; got != entry.Stable {
		t.Fatalf("off status = %q, want Stable", got)
	}

	// 3. On: entry retires under persisted Claims expiry.
	cOn, runOn, idOn := makeCurator(ClaimsReadOn)
	cOn.settleSubset("2026-12-15", runOn, map[string]bool{idOn: true})
	if got := cOn.St.S.Entries[idOn].Status; got != entry.Retired {
		t.Fatalf("on status = %q, want Retired", got)
	}
}

// TestCuratePeopleWritebackAndAccessorsClaimsReadFilteringAndOffShadowLiteral
// verifies that KB person-page writeback (proposePeopleWithKnown) and curator
// card/tip accessors (PersonCards, PersonCard, PersonTip):
//   - stay byte-identical to hand-written literals under claims_read=off and shadow;
//   - under claims_read=on, share the unified claims/synthesis filter so
//     user-partially-excluded facts and untraced summary/advice lines are omitted
//     and counted, while kept facts and user-authored summaries continue to emit.
func TestCuratePeopleWritebackAndAccessorsClaimsReadFilteringAndOffShadowLiteral(t *testing.T) {
	t.Setenv(ClaimsReadEnv, "")
	const (
		today = "2026-12-15"
		pWB   = "person:p-wb-filter"
		pUser = "person:p-wb-user"
	)

	makeFixture := func(mode string) (*Curator, *store.Run) {
		t.Helper()
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		st.S.Switches = map[string]entry.SwitchSetting{
			entry.K14People:   {Value: "on"},
			entry.K15Inferred: {Value: "on"},
		}
		st.S.Contacts[pWB] = &entry.Contact{
			Person: pWB, Name: "Synth Contact Delta", PortraitTier: entry.PortraitTierFocus,
			Ties: map[string]int{people.TieDM: 5}, Score: 12, First: "2026-12-01", Last: "2026-12-10",
		}
		st.S.Contacts[pUser] = &entry.Contact{
			Person: pUser, Name: "Synth Contact Epsilon", PortraitTier: entry.PortraitTierFocus,
			Ties: map[string]int{people.TieDM: 4}, Score: 10, First: "2026-12-01", Last: "2026-12-10",
		}

		makeDirectPersonAct := func(id, person, text, ref, day, parent string) *entry.Entry {
			ev := []entry.Evidence{{
				Source: entry.SrcChat, Ref: ref, Day: day, N: 1,
				Who: person, Speaker: st.S.Contacts[person].Name, Quote: text,
			}}
			e := synthClaimsEntry(t, id, text, ev, []struct {
				key  entry.ClaimKey
				unit string
				day  string
				rows []entry.ClaimCoord
			}{{
				key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
				unit: ref, day: day,
				rows: []entry.ClaimCoord{{S: entry.SrcChat, RK: "chats", Ro: "user"}},
			}})
			e.Facet = entry.People
			e.Grain = entry.Action
			e.Person = person
			e.Part = entry.PartFact
			e.Type = "role"
			e.Parent = parent
			e.First, e.Last = day, day
			return e
		}

		eKeep := makeDirectPersonAct("act-wb-keep", pWB, "Synthetic greenhouse catalog lead", "chats/synth-wb-1", "2026-12-01", "cls-wb-a-keep")
		eExcl := makeDirectPersonAct("act-wb-excl", pWB, "Synthetic cellar key holder", "chats/synth-wb-2", "2026-12-02", "cls-wb-b-excl")
		cKeep := &entry.Entry{
			ID: "cls-wb-a-keep", Facet: entry.People, Grain: entry.Class, Status: entry.Stable,
			Person: pWB, Part: entry.PartFact, Type: "role", Text: eKeep.Text,
			Members: []string{eKeep.ID}, Count: 1, First: "2026-12-01", Last: "2026-12-01",
		}
		cExcl := &entry.Entry{
			ID: "cls-wb-b-excl", Facet: entry.People, Grain: entry.Class, Status: entry.Stable,
			Person: pWB, Part: entry.PartFact, Type: "role", Text: eExcl.Text,
			Members: []string{eExcl.ID}, Count: 1, First: "2026-12-02", Last: "2026-12-02",
		}
		eSumUntraced := &entry.Entry{
			ID: "sum-wb-a", Facet: entry.People, Grain: entry.Class, Status: entry.Stable,
			Person: pWB, Part: people.PartPortraitSummary, Text: "Synthetic untraced portrait summary",
			Count: 1, First: "2026-12-03", Last: "2026-12-03",
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/synth-wb-sum", Day: "2026-12-03", Who: pWB}},
		}
		eAdvUntraced := &entry.Entry{
			ID: "adv-wb-a", Facet: entry.People, Grain: entry.Class, Status: entry.Stable,
			Person: pWB, Part: people.PartAdvice, Text: "Synthetic untraced advice tip",
			Count: 1, First: "2026-12-03", Last: "2026-12-03",
		}

		eKeepB := makeDirectPersonAct("act-wb-b-keep", pUser, "Synthetic nursery tool steward", "chats/synth-wb-b1", "2026-12-01", "cls-wb-c-keep")
		cKeepB := &entry.Entry{
			ID: "cls-wb-c-keep", Facet: entry.People, Grain: entry.Class, Status: entry.Stable,
			Person: pUser, Part: entry.PartFact, Type: "role", Text: eKeepB.Text,
			Members: []string{eKeepB.ID}, Count: 1, First: "2026-12-01", Last: "2026-12-01",
		}
		eSumUser := makeDirectPersonAct("sum-wb-user", pUser, "Synthetic user authored summary", "chats/synth-wb-user", "2026-12-03", "")
		eSumUser.Grain = entry.Class
		eSumUser.Part = people.PartPortraitSummary
		eSumUser.User = &entry.UserEdit{Text: "Synthetic user authored summary", At: "2026-12-03"}

		for _, e := range []*entry.Entry{eKeep, eExcl, cKeep, cExcl, eSumUntraced, eAdvUntraced, eKeepB, cKeepB, eSumUser} {
			st.S.Entries[e.ID] = e
		}

		evExcl := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-04T00:00:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     eExcl.ID,
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-wb-excl", Day: "2026-12-04", N: 1},
		})
		if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{evExcl}); err != nil {
			t.Fatal(err)
		}

		cfg := Defaults()
		cfg.ClaimsRead = mode
		c := &Curator{
			St:  st,
			Cfg: cfg,
			Loc: time.UTC,
			Now: func() time.Time { return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) },
		}
		run := &store.Run{ID: "run-wb-" + mode, Counts: map[string]int{}}
		return c, run
	}

	knownMap := &known{people: map[string]string{
		"p-wb-filter": "Synth Contact Delta",
		"p-wb-user":   "Synth Contact Epsilon",
	}}

	profileByTarget := func(t *testing.T, c *Curator) map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, pr := range c.St.S.Proposals {
			if pr.Kind != "person_card" {
				continue
			}
			var ch Change
			if err := json.Unmarshal(pr.Change, &ch); err != nil {
				t.Fatalf("unmarshal proposal change %s: %v", pr.Target, err)
			}
			b, err := json.Marshal(ch.Profile)
			if err != nil {
				t.Fatalf("marshal profile %s: %v", pr.Target, err)
			}
			out[pr.Target] = string(b)
		}
		return out
	}

	const wantOffWBProfileJSON = `{"facts":[{"text":"Synthetic greenhouse catalog lead","sources":["chats/synth-wb-1/messages/2026-12-01.md"]},{"text":"Synthetic cellar key holder","sources":["chats/synth-wb-2/messages/2026-12-02.md"]}],"inferences":[{"text":"Synthetic untraced portrait summary（仅供参考）。","basis":"综合画像摘要（仅供参考）","sources":["chats/synth-wb-sum/messages/2026-12-03.md"]}]}`
	const wantUserProfileJSON = `{"facts":[{"text":"Synthetic nursery tool steward","sources":["chats/synth-wb-b1/messages/2026-12-01.md"]}],"inferences":[{"text":"Synthetic user authored summary（仅供参考）。","basis":"综合画像摘要（仅供参考）","sources":["chats/synth-wb-user/messages/2026-12-03.md"]}]}`
	const wantOnWBProfileJSON = `{"facts":[{"text":"Synthetic greenhouse catalog lead","sources":["chats/synth-wb-1/messages/2026-12-01.md"]}]}`

	var offPropsRaw []byte
	for _, mode := range []string{ClaimsReadOff, ClaimsReadShadow} {
		c, run := makeFixture(mode)
		c.proposePeopleWithKnown(today, knownMap, nil, run)
		profs := profileByTarget(t, c)
		if profs["people/p-wb-filter"] != wantOffWBProfileJSON {
			t.Fatalf("mode=%s people/p-wb-filter profile mismatch:\ngot:  %s\nwant: %s", mode, profs["people/p-wb-filter"], wantOffWBProfileJSON)
		}
		if profs["people/p-wb-user"] != wantUserProfileJSON {
			t.Fatalf("mode=%s people/p-wb-user profile mismatch:\ngot:  %s\nwant: %s", mode, profs["people/p-wb-user"], wantUserProfileJSON)
		}
		if _, exists := run.Counts["people_claims_filtered"]; exists {
			t.Fatalf("mode=%s must not set people_claims_filtered, got %+v", mode, run.Counts)
		}
		card := c.PersonCard(pWB, today)
		if len(card.Parts[people.SecFacts]) != 2 || card.PortraitSummary != "Synthetic untraced portrait summary（仅供参考）。" || card.Advice != "Synthetic untraced advice tip" {
			t.Fatalf("mode=%s PersonCard(pWB) unexpected: facts=%d summary=%q advice=%q", mode, len(card.Parts[people.SecFacts]), card.PortraitSummary, card.Advice)
		}
		if tip := c.PersonTip(pWB); tip != "Synthetic untraced advice tip" {
			t.Fatalf("mode=%s PersonTip(pWB) = %q, want %q", mode, tip, "Synthetic untraced advice tip")
		}
		propsRaw, _ := json.Marshal(c.St.S.Proposals)
		if mode == ClaimsReadOff {
			offPropsRaw = propsRaw
		} else if string(propsRaw) != string(offPropsRaw) {
			t.Fatalf("shadow persisted proposals diverged from off:\nshadow: %s\noff:    %s", propsRaw, offPropsRaw)
		}
	}

	// Under claims_read=on: KB writeback, PersonCard, PersonCards, and PersonTip
	// all apply the unified claims/synthesis filter.
	cOn, runOn := makeFixture(ClaimsReadOn)
	cOn.proposePeopleWithKnown(today, knownMap, nil, runOn)
	profsOn := profileByTarget(t, cOn)
	if profsOn["people/p-wb-filter"] != wantOnWBProfileJSON {
		t.Fatalf("claims_read=on people/p-wb-filter profile mismatch:\ngot:  %s\nwant: %s", profsOn["people/p-wb-filter"], wantOnWBProfileJSON)
	}
	if profsOn["people/p-wb-user"] != wantUserProfileJSON {
		t.Fatalf("claims_read=on people/p-wb-user must keep user-authored summary:\ngot:  %s\nwant: %s", profsOn["people/p-wb-user"], wantUserProfileJSON)
	}
	if runOn.Counts["people_claims_filtered"] == 0 {
		t.Fatalf("claims_read=on must record people_claims_filtered > 0, counts=%+v", runOn.Counts)
	}
	// Verify KB profile JSON carries zero reference to the excluded fact or untraced summary.
	if strings.Contains(profsOn["people/p-wb-filter"], "Synthetic cellar key holder") || strings.Contains(profsOn["people/p-wb-filter"], "Synthetic untraced") {
		t.Fatalf("claims_read=on KB profile surfaced filtered text: %s", profsOn["people/p-wb-filter"])
	}
	var kbProp kbsrc.PersonProfile
	if err := json.Unmarshal([]byte(profsOn["people/p-wb-filter"]), &kbProp); err != nil {
		t.Fatal(err)
	}
	if len(kbProp.Facts) != 1 || len(kbProp.Inferences) != 0 {
		t.Fatalf("claims_read=on decoded KB profile = %+v, want 1 fact 0 inferences", kbProp)
	}

	cardOn := cOn.PersonCard(pWB, today)
	var factTexts []string
	for _, l := range cardOn.Parts[people.SecFacts] {
		factTexts = append(factTexts, l.Text)
	}
	if !slices.Equal(factTexts, []string{"Synthetic greenhouse catalog lead"}) {
		t.Fatalf("claims_read=on PersonCard(pWB) facts = %v, want [Synthetic greenhouse catalog lead]", factTexts)
	}
	if cardOn.PortraitSummary != "" || cardOn.Advice != "" {
		t.Fatalf("claims_read=on PersonCard(pWB) must omit filtered summary/advice, got summary=%q advice=%q", cardOn.PortraitSummary, cardOn.Advice)
	}
	if tipOn := cOn.PersonTip(pWB); tipOn != "" {
		t.Fatalf("claims_read=on PersonTip(pWB) = %q, want empty", tipOn)
	}
	cardsOn := cOn.PersonCards(today)
	for _, sm := range cardsOn {
		if sm.Person == pWB {
			if sm.PortraitSummary != "" || sm.Advice || sm.Counts[people.SecFacts] != 1 {
				t.Fatalf("claims_read=on PersonCards summary for pWB = %+v, want 1 fact, empty summary, advice=false", sm)
			}
		}
		if sm.Person == pUser {
			if sm.PortraitSummary != "Synthetic user authored summary（仅供参考）。" {
				t.Fatalf("claims_read=on PersonCards summary for pUser = %q, want user-authored summary", sm.PortraitSummary)
			}
		}
	}
}

// TestProposePeopleSkipsKBWritebackOnCorruptCorrectionLogUnderOn verifies that
// under claims_read=on, an unreadable or corrupt applicability-corrections.jsonl
// causes KB person-page writeback (proposePeopleWithKnown) to skip proposals for
// that pass (recording a content-free count while leaving prior KB writes intact),
// rather than falling back to unfiltered off writeback. Under off and shadow,
// writeback is unaffected; once the log is readable again under on, writeback
// resumes with filtering active.
func TestProposePeopleSkipsKBWritebackOnCorruptCorrectionLogUnderOn(t *testing.T) {
	t.Setenv(ClaimsReadEnv, "")
	const (
		today = "2026-12-15"
		pID   = "p-wb-corrupt"
		pKey  = "person:" + pID
		tgt   = "people/" + pID
	)
	const (
		priorAppliedJSON = `{"facts":[{"text":"Synthetic prior KB greenhouse note","sources":["chats/synth-prior/messages/2026-11-20.md"]}]}`
		wantOffJSON      = `{"facts":[{"text":"Synthetic greenhouse catalog lead","sources":["chats/synth-wbc-1/messages/2026-12-01.md"]},{"text":"Synthetic cellar key holder","sources":["chats/synth-wbc-2/messages/2026-12-02.md"]}]}`
		wantOnJSON       = `{"facts":[{"text":"Synthetic greenhouse catalog lead","sources":["chats/synth-wbc-1/messages/2026-12-01.md"]}]}`
	)

	validEv := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-04T00:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     "act-wbc-excl",
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-wbc-excl", Day: "2026-12-04", N: 1},
	})
	validLine, err := json.Marshal(validEv)
	if err != nil {
		t.Fatal(err)
	}
	corruptLogBody := string(validLine) + "\n{broken-json-line\n"
	validLogBody := string(validLine) + "\n"

	makeFixture := func(mode, logBody string) (*Curator, *store.Run, *[]string) {
		t.Helper()
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		st.S.Switches = map[string]entry.SwitchSetting{
			entry.K14People:   {Value: "on"},
			entry.K15Inferred: {Value: "on"},
		}
		st.S.Contacts[pKey] = &entry.Contact{
			Person: pKey, Name: "Synth Contact Zeta", PortraitTier: entry.PortraitTierFocus,
			Ties: map[string]int{people.TieDM: 5}, Score: 12, First: "2026-12-01", Last: "2026-12-10",
		}
		st.S.Applied = []*store.Applied{{
			ID: "A-0001", Proposal: "P-0001", Run: "run-prior", At: "2026-11-20T00:00:00Z",
			Kind: "person_card", Entity: tgt, After: json.RawMessage(priorAppliedJSON),
		}}

		makeFact := func(id, text, ref, day, parent string) *entry.Entry {
			ev := []entry.Evidence{{
				Source: entry.SrcChat, Ref: ref, Day: day, N: 1,
				Who: pKey, Speaker: "Synth Contact Zeta", Quote: text,
			}}
			e := synthClaimsEntry(t, id, text, ev, []struct {
				key  entry.ClaimKey
				unit string
				day  string
				rows []entry.ClaimCoord
			}{{
				key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
				unit: ref, day: day,
				rows: []entry.ClaimCoord{{S: entry.SrcChat, RK: "chats", Ro: "user"}},
			}})
			e.Facet = entry.People
			e.Grain = entry.Action
			e.Person = pKey
			e.Part = entry.PartFact
			e.Type = "role"
			e.Parent = parent
			e.First, e.Last = day, day
			return e
		}

		eKeep := makeFact("act-wbc-keep", "Synthetic greenhouse catalog lead", "chats/synth-wbc-1", "2026-12-01", "cls-wbc-a-keep")
		eExcl := makeFact("act-wbc-excl", "Synthetic cellar key holder", "chats/synth-wbc-2", "2026-12-02", "cls-wbc-b-excl")
		cKeep := &entry.Entry{
			ID: "cls-wbc-a-keep", Facet: entry.People, Grain: entry.Class, Status: entry.Stable,
			Person: pKey, Part: entry.PartFact, Type: "role", Text: eKeep.Text,
			Members: []string{eKeep.ID}, Count: 1, First: "2026-12-01", Last: "2026-12-01",
		}
		cExcl := &entry.Entry{
			ID: "cls-wbc-b-excl", Facet: entry.People, Grain: entry.Class, Status: entry.Stable,
			Person: pKey, Part: entry.PartFact, Type: "role", Text: eExcl.Text,
			Members: []string{eExcl.ID}, Count: 1, First: "2026-12-02", Last: "2026-12-02",
		}
		for _, e := range []*entry.Entry{eKeep, eExcl, cKeep, cExcl} {
			st.S.Entries[e.ID] = e
		}
		if err := os.WriteFile(filepath.Join(dir, store.ApplicabilityCorrectionsFile), []byte(logBody), 0o600); err != nil {
			t.Fatal(err)
		}

		var logs []string
		cfg := Defaults()
		cfg.ClaimsRead = mode
		c := &Curator{
			St:   st,
			Cfg:  cfg,
			Loc:  time.UTC,
			Now:  func() time.Time { return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) },
			Logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
		}
		run := &store.Run{ID: "run-wbc-" + mode, Counts: map[string]int{}}
		return c, run, &logs
	}

	knownMap := &known{people: map[string]string{pID: "Synth Contact Zeta"}}

	// 1. claims_read=on + corrupt correction log -> skip KB person-page writeback
	//    entirely: 0 proposals, reason count == 1, prior KB page content untouched.
	cOnCorrupt, runOnCorrupt, logsOnCorrupt := makeFixture(ClaimsReadOn, corruptLogBody)
	cOnCorrupt.proposePeopleWithKnown(today, knownMap, nil, runOnCorrupt)
	if len(cOnCorrupt.St.S.Proposals) != 0 {
		t.Fatalf("claims_read=on with corrupt log must emit 0 person_card proposals, got %d (%+v)", len(cOnCorrupt.St.S.Proposals), cOnCorrupt.St.S.Proposals)
	}
	if runOnCorrupt.Counts["proposal_person_card"] != 0 {
		t.Fatalf("claims_read=on with corrupt log proposal_person_card = %d, want 0", runOnCorrupt.Counts["proposal_person_card"])
	}
	if runOnCorrupt.Counts["people_writeback_skipped_log_unreadable"] != 1 {
		t.Fatalf("claims_read=on with corrupt log people_writeback_skipped_log_unreadable = %d, want 1 (counts=%+v)", runOnCorrupt.Counts["people_writeback_skipped_log_unreadable"], runOnCorrupt.Counts)
	}
	if len(cOnCorrupt.St.S.Applied) != 1 || string(cOnCorrupt.St.S.Applied[0].After) != priorAppliedJSON {
		t.Fatalf("claims_read=on with corrupt log mutated prior KB Applied record: %+v", cOnCorrupt.St.S.Applied)
	}
	for _, msg := range *logsOnCorrupt {
		if strings.Contains(msg, "Synthetic cellar key holder") || strings.Contains(msg, "Synthetic greenhouse catalog lead") {
			t.Fatalf("writeback skip log exposed raw entry text: %q", msg)
		}
	}
	// Read accessors keep existing conservative fallback under the same corrupt log.
	if cardFallback := cOnCorrupt.PersonCard(pKey, today); cardFallback == nil || len(cardFallback.Parts[people.SecFacts]) != 2 {
		t.Fatalf("PersonCard fallback on corrupt log unexpected: %+v", cardFallback)
	}

	// 2. claims_read=off and claims_read=shadow with the same corrupt log are
	//    unaffected and emit identical unfiltered proposals matching wantOffJSON.
	var offPropsRaw []byte
	for _, mode := range []string{ClaimsReadOff, ClaimsReadShadow} {
		c, run, _ := makeFixture(mode, corruptLogBody)
		c.proposePeopleWithKnown(today, knownMap, nil, run)
		if len(c.St.S.Proposals) != 1 || run.Counts["proposal_person_card"] != 1 {
			t.Fatalf("mode=%s with corrupt log must emit 1 proposal, got len=%d counts=%+v", mode, len(c.St.S.Proposals), run.Counts)
		}
		if run.Counts["people_writeback_skipped_log_unreadable"] != 0 {
			t.Fatalf("mode=%s must not set people_writeback_skipped_log_unreadable, counts=%+v", mode, run.Counts)
		}
		var ch Change
		if err := json.Unmarshal(c.St.S.Proposals[0].Change, &ch); err != nil {
			t.Fatal(err)
		}
		gotJSON, err := json.Marshal(ch.Profile)
		if err != nil {
			t.Fatal(err)
		}
		if string(gotJSON) != wantOffJSON {
			t.Fatalf("mode=%s profile mismatch:\ngot:  %s\nwant: %s", mode, gotJSON, wantOffJSON)
		}
		propsRaw, _ := json.Marshal(c.St.S.Proposals)
		if mode == ClaimsReadOff {
			offPropsRaw = propsRaw
		} else if string(propsRaw) != string(offPropsRaw) {
			t.Fatalf("shadow proposals diverged from off:\nshadow: %s\noff:    %s", propsRaw, offPropsRaw)
		}
	}

	// 3. Recovery: once the log is valid again under claims_read=on, writeback
	//    resumes and emits only the non-excluded fact.
	cOnValid, runOnValid, _ := makeFixture(ClaimsReadOn, validLogBody)
	cOnValid.proposePeopleWithKnown(today, knownMap, nil, runOnValid)
	if len(cOnValid.St.S.Proposals) != 1 || runOnValid.Counts["proposal_person_card"] != 1 {
		t.Fatalf("claims_read=on with valid log must emit 1 proposal, got len=%d counts=%+v", len(cOnValid.St.S.Proposals), runOnValid.Counts)
	}
	if runOnValid.Counts["people_writeback_skipped_log_unreadable"] != 0 {
		t.Fatalf("claims_read=on with valid log must not skip writeback, counts=%+v", runOnValid.Counts)
	}
	var chOn Change
	if err := json.Unmarshal(cOnValid.St.S.Proposals[0].Change, &chOn); err != nil {
		t.Fatal(err)
	}
	gotOnJSON, err := json.Marshal(chOn.Profile)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotOnJSON) != wantOnJSON {
		t.Fatalf("claims_read=on valid log profile mismatch:\ngot:  %s\nwant: %s", gotOnJSON, wantOnJSON)
	}
}

func TestEntryHasMemberUserExclusionsAndShadowProbesColdClaimsParity(t *testing.T) {
	dir := t.TempDir()
	stFile, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	const asOf = "2026-12-14"
	const oldDay = "2026-08-05"

	stFile.Lock()
	stFile.S.ActiveDays = []string{oldDay, asOf}

	// Case A: container with a dead merged cold direct member (MergedInto -> coldTarget with user exclusion).
	// Legacy lookup skips !m.Live() without following MergedInto; ColdClaims must match 100%.
	coldTarget := &entry.Entry{
		ID: "synth-cr-cold-target", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Dormant, Origin: entry.Behavior, Text: "Synthetic cold target leaf",
		First: oldDay, Last: oldDay, Count: 1,
	}
	coldMerged := &entry.Entry{
		ID: "synth-cr-cold-merged", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Retired, MergedInto: coldTarget.ID, Origin: entry.Behavior, Text: "Synthetic merged cold member",
		First: oldDay, Last: oldDay, Count: 1,
	}
	parentMerged := &entry.Entry{
		ID: "synth-cr-parent-merged", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Synthetic container with cold merged child",
		Members: []string{coldMerged.ID}, First: oldDay, Last: asOf, Count: 2,
	}

	// Case B: container -> coldContainer -> liveHotChild (depth 2 HotRefID) with user exclusion.
	liveHotGrand := &entry.Entry{
		ID: "synth-cr-hot-grand", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Synthetic live hot grandchild",
		First: asOf, Last: asOf, Count: 1,
	}
	coldContainer := &entry.Entry{
		ID: "synth-cr-cold-container", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Dormant, Origin: entry.Behavior, Text: "Synthetic cold container",
		Members: []string{liveHotGrand.ID}, First: oldDay, Last: oldDay, Count: 1,
	}
	parentHotRef := &entry.Entry{
		ID: "synth-cr-parent-hotref", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Synthetic container reaching hot child through cold",
		Members: []string{coldContainer.ID}, First: oldDay, Last: asOf, Count: 2,
	}

	for _, e := range []*entry.Entry{coldTarget, coldMerged, parentMerged, liveHotGrand, coldContainer, parentHotRef} {
		stFile.S.Entries[e.ID] = e
	}
	if err := stFile.Save(); err != nil {
		t.Fatal(err)
	}
	if err := stFile.Retier(asOf); err != nil {
		t.Fatal(err)
	}
	stFile.Unlock()
	_ = stFile.Close()

	readySt, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = readySt.Close() }()
	legacySt, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = legacySt.Close() }()
	for _, e := range legacySt.S.Entries {
		if e != nil {
			e.InvalidateColdClaimsSummary()
		}
	}

	var readyScans, readyLookups atomic.Int64
	readySt.S.ColdScanHook = func() { readyScans.Add(1) }
	readySt.S.ColdLookupHook = func(string) { readyLookups.Add(1) }

	corrLog := []settle.ApplicabilityLogEvent{
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-10T00:00:00Z", Type: settle.ApplicabilityNotHere, Group: coldTarget.ID,
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-maple"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/cr-1", Day: "2026-12-10", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-11T00:00:00Z", Type: settle.ApplicabilityNotHere, Group: liveHotGrand.ID,
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-cedar"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/cr-2", Day: "2026-12-11", N: 1},
		}),
	}
	corrIdx := settle.NewApplicabilityCorrectionIndex(corrLog)

	for _, cid := range []string{parentMerged.ID, parentHotRef.ID} {
		re := readySt.S.Entries[cid]
		le := legacySt.S.Entries[cid]
		gotExclReady := entryHasMemberUserExclusions(readySt.S, nil, re, corrIdx, nil, settle.DefaultCorrectionGroupID)
		gotExclLegacy := entryHasMemberUserExclusions(legacySt.S, nil, le, corrIdx, nil, settle.DefaultCorrectionGroupID)
		if gotExclReady != gotExclLegacy {
			t.Fatalf("%s entryHasMemberUserExclusions mismatch: ready=%v legacy=%v", cid, gotExclReady, gotExclLegacy)
		}
		if cid == parentMerged.ID && gotExclReady {
			t.Fatal("cold merged non-live member must not trigger user exclusion (must match legacy !Live skip)")
		}
		if cid == parentHotRef.ID && !gotExclReady {
			t.Fatal("depth-2 HotRefID live hot grandchild exclusion must be detected")
		}

		probesReady := shadowProbeSessions(readySt.S, nil, re, corrIdx, nil, settle.DefaultCorrectionGroupID, asOf)
		probesLegacy := shadowProbeSessions(legacySt.S, nil, le, corrIdx, nil, settle.DefaultCorrectionGroupID, asOf)
		if !reflect.DeepEqual(probesReady, probesLegacy) {
			t.Fatalf("%s shadowProbeSessions mismatch:\nready:  %+v\nlegacy: %+v", cid, probesReady, probesLegacy)
		}
	}
	if readyScans.Load() != 0 || readyLookups.Load() != 0 {
		t.Fatalf("expected 0 cold I/O on ColdClaimsReady curate helpers, got scans=%d lookups=%d", readyScans.Load(), readyLookups.Load())
	}
}
