package entry

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestEntryCloneDeepIsolation(t *testing.T) {
	orig := &Entry{
		ID:         "j-clone-1",
		Facet:      Judgement,
		Grain:      Class,
		Text:       "prefer explicit checklists before release",
		Situation:  "preparing a service rollout",
		Situations: []string{"service rollout", "schema migration"},
		Default:    "ship without a checklist",
		Choice:     "write a staged checklist",
		Rejected:   "ad-hoc rollout",
		Why:        "catches missing migrations early",
		Exception:  "single-line doc typo",
		Object:     "deployment pipeline",
		Pitfall:    "skipping rollback verification",
		Fix:        "verify rollback script first",
		Person:     "person:synthpol",
		Part:       PartCommitment,
		Commitment: &Commitment{
			From: WhoSelf,
			To:   "person:rho",
			What: "share migration notes",
			Due:  "2026-11-20",
			Done: "",
		},
		Subject:         "person:synthpol",
		Predicate:       "owns",
		Target:          "service:alpha",
		Inferred:        true,
		Type:            "workflow",
		Domain:          Work,
		Categories:      []Category{{Name: "work", By: ByModel}, {Name: "release", By: ByUser}},
		CatsRemoved:     []string{"personal"},
		Scopes:          []Scope{{Kind: ScopeProject, Name: "project-alpha"}},
		Sensitive:       SensFinance,
		OriginSpace:     "work",
		Evidence:        []Evidence{{Source: SrcChat, Ref: "chats/team-1", Day: "2026-11-01", N: 12, Seq: 1, Speaker: "user", Who: WhoSelf, Quote: "always checklist first"}},
		Members:         []string{"j-act-1", "j-act-2"},
		Counters:        []string{"j-cnt-1"},
		Parent:          "j-abs-1",
		First:           "2026-11-01",
		Last:            "2026-11-10",
		Count:           3,
		Chances:         4,
		Sessions:        2,
		ActiveDays:      []string{"2026-11-01", "2026-11-10"},
		Kinds:           []string{SrcChat},
		SingleSource:    false,
		Status:          Stable,
		StatusAt:        "2026-11-10T00:00:00Z",
		ValidFrom:       "2026-11-01",
		ValidTo:         "",
		Effective:       "2026-11-01",
		Vt:              &ValidTime{F: "2026-11", T: "2026-12", P: VTPrecMonth, B: VTBasisStated},
		Origin:          Behavior,
		OriginVersion:   "0.5.1",
		MemoryClass:     ClassPrinciple,
		Seed:            &SeedInfo{Source: "seed-a.md", ID: "s1", Kind: "rule", Imported: "2026-11-01T00:00:00Z", Confirmed: "2026-11-02", Text: "seed text"},
		User:            &UserEdit{Text: "tightened wording", At: "2026-11-05T00:00:00Z"},
		Verdicts:        []Verdict{{Mark: "right", At: "2026-11-06T00:00:00Z", By: "user", Note: "accurate"}},
		Export:          &ExportText{Text: "Checklist before release.", Basis: "h1", At: "2026-11-07T00:00:00Z"},
		Flags:           []string{"fast_hot", "pinned_note"},
		Impact:          Impact{Moment: "task_start", Action: "write checklist first", Object: "release"},
		Leverage:        &Leverage{Reach: ReachProject, Horizon: HorizonMonths, Principle: "prevent avoidable outages"},
		Clock:           ClockGuardrail,
		LedgerRef:       "rule:L-001",
		Pinned:          true,
		Deleted:         false,
		MergedInto:      "",
		ReportedOnly:    false,
		Tagged:          true,
		GuardrailExempt: false,
		TrustLevel:      "verified",
		Updated:         "2026-11-10T00:00:00Z",

		// v0.6 forward-compatible fields.
		MemoryClassV06:     ClassWorkflowPolicy,
		ObservedSceneTypes: []string{"assistant_chat", "human_session"},
		ObservedUserWeeks:  []string{"2026-W44", "2026-W45"},
		MemberSummary: &MemberSummary{
			Resolved:          2,
			AllTagged:         true,
			BackfillCats:      []string{"work"},
			BackfillSpace:     "work",
			ColdSensitiveLive: true,
			DeadMembers:       []string{"j-act-old"},
			GrandLineageIDs:   []string{"j-grand-1"},
			LiveCounters:      1,
			DeadCounters:      []string{"j-cnt-old"},
			PortraitQuotes:    []MemberPortraitQuote{{Tier: 0, Depth: 1, Ref: "chats/team-1", Day: "2026-11-01", Source: SrcChat, Quote: "check first"}},
			People: &MemberPeopleSummary{
				Lines:            2,
				Reported:         1,
				ReportedBy:       []string{"Kappa"},
				FallbackSpeakers: []string{"Kappa"},
				TailQuotes:       []Evidence{{Source: SrcChat, Ref: "chats/team-1", Day: "2026-11-01", Quote: "tail quote"}},
			},
			Overview: &MemberOverviewSummary{
				Sources:  []MemberOverviewSource{{Day: "2026-11-01", Ref: "chats/team-1", Group: "messages", QuoteHash: "0123456789abcdef"}},
				Projects: []MemberDayTag{{Name: "project-alpha", MinDay: "2026-11-01"}},
				People:   []MemberDayTag{{Name: "person:synthpol", MinDay: "2026-11-01"}},
				CorrDays: []string{"2026-11-01"},
				CueDays:  []string{"2026-11-01"},
				CorrRefs: []string{"chats/team-1@2026-11-01"},
			},
			Ledger: &MemberLedgerSummary{
				Leaves:     []MemberLeafEvent{{Day: "2026-11-01", LeafID: "j-act-1", QuoteHash: "0123456789abcdef"}},
				ClassCands: []MemberClassCand{{ID: "j-cls-1", Text: "class wording"}},
				Hydrate: &MemberLedgerHydrate{
					Days:         []string{"2026-11-01"},
					Weeks:        []string{"2026-W44"},
					Scenes:       []string{"human_session"},
					Workspaces:   []string{"ws-a"},
					QuoteIDs:     []string{"j-act-1"},
					NonS6Quotes:  1,
					DayPairs:     []string{"j-act-1|2026-11-01"},
					DomainEvents: []MemberDomainEvent{{Key: "e|j-act-1|2026-11-01|chats/team-1", Domain: Work}},
				},
			},
		},
		Claims: &Claims{
			V:    ClaimsVersion,
			Seen: "e1-0123456789abcdef",
			G: []ClaimGroup{
				{
					ID: "g1-0123456789abcdef",
					K: ClaimKey{
						Sc: []ClaimScope{{K: ScopeProject, N: "greenhouse"}},
						Ss: ClaimStated,
						D:  true,
						To: []string{"main"},
						T:  &ClaimTime{U: "2026-12-31", H: "months"},
					},
					SN:  []string{"Greenhouse"},
					Sit: "morning watering",
					P:   []ClaimCoord{{S: SrcChat, RK: "chats", Sp: "greenhouse", Ws: "garden-ws"}},
					U:   []ClaimUnit{{R: "chats/garden-club", X: []ClaimUnitCoord{{I: 0, D: "2026-11-01:0"}}, C: "2026-11-01:0"}},
				},
			},
		},
	}
	orig.SetGen(7)

	beforeJSON, err := json.Marshal(orig)
	if err != nil {
		t.Fatal(err)
	}

	cp := orig.Clone()
	if cp == orig {
		t.Fatal("Clone returned the same pointer")
	}
	if cp.Gen() != 0 {
		t.Fatalf("Clone preserved gen=%d, want 0", cp.Gen())
	}

	// Reflection check: every slice/pointer/map exported field on Entry must be populated and must NOT share backing storage.
	ov := reflect.ValueOf(orig).Elem()
	cv := reflect.ValueOf(cp).Elem()
	et := ov.Type()
	for i := 0; i < et.NumField(); i++ {
		sf := et.Field(i)
		if !sf.IsExported() {
			continue
		}
		fOrig := ov.Field(i)
		fCopy := cv.Field(i)
		switch sf.Type.Kind() {
		case reflect.Pointer:
			if fOrig.IsNil() {
				t.Fatalf("test fixture missed pointer field %s; populate it to guard Clone()", sf.Name)
			}
			if fCopy.IsNil() || fOrig.Pointer() == fCopy.Pointer() {
				t.Errorf("pointer field %s aliases original after Clone()", sf.Name)
			}
		case reflect.Slice:
			if fOrig.Len() == 0 {
				t.Fatalf("test fixture missed slice field %s; populate it to guard Clone()", sf.Name)
			}
			if fCopy.Len() != fOrig.Len() || fOrig.Pointer() == fCopy.Pointer() {
				t.Errorf("slice field %s aliases original after Clone()", sf.Name)
			}
		case reflect.Map:
			if fOrig.Len() == 0 {
				t.Fatalf("test fixture missed map field %s; populate it to guard Clone()", sf.Name)
			}
			if fCopy.IsNil() || fOrig.Pointer() == fCopy.Pointer() {
				t.Errorf("map field %s aliases original after Clone()", sf.Name)
			}
		}
	}

	// Mutate every copied slice/pointer on cp and verify orig is byte-identical.
	cp.Situations[0] = "mutated"
	cp.Commitment.What = "mutated"
	cp.Categories[0].Name = "mutated"
	cp.CatsRemoved[0] = "mutated"
	cp.Scopes[0].Name = "mutated"
	cp.Evidence[0].Quote = "mutated"
	cp.Members[0] = "mutated"
	cp.Counters[0] = "mutated"
	cp.ActiveDays[0] = "2099-01-01"
	cp.Kinds[0] = "mutated"
	cp.Seed.Source = "mutated"
	cp.User.Text = "mutated"
	cp.Verdicts[0].Note = "mutated"
	cp.Export.Text = "mutated"
	cp.Flags[0] = "mutated"
	cp.Leverage.Reach = "mutated"
	cp.Vt.F = "2099-01"
	cp.ObservedSceneTypes[0] = "mutated"
	cp.ObservedUserWeeks[0] = "2099-W01"
	cp.MemberSummary.BackfillCats[0] = "mutated"
	cp.MemberSummary.DeadMembers[0] = "mutated"
	cp.MemberSummary.GrandLineageIDs[0] = "mutated"
	cp.MemberSummary.DeadCounters[0] = "mutated"
	cp.MemberSummary.PortraitQuotes[0].Quote = "mutated"
	cp.MemberSummary.People.ReportedBy[0] = "mutated"
	cp.MemberSummary.People.TailQuotes[0].Quote = "mutated"
	cp.MemberSummary.Overview.Sources[0].Day = "2099-01-01"
	cp.MemberSummary.Overview.Projects[0].Name = "mutated"
	cp.MemberSummary.Overview.CorrDays[0] = "2099-01-01"
	cp.MemberSummary.Ledger.Leaves[0].LeafID = "mutated"
	cp.MemberSummary.Ledger.ClassCands[0].Text = "mutated"
	cp.MemberSummary.Ledger.Hydrate.Days[0] = "2099-01-01"
	cp.MemberSummary.Ledger.Hydrate.DomainEvents[0].Domain = Life
	cp.Claims.Seen = "mutated"
	cp.Claims.G[0].K.Sc[0].N = "mutated"
	cp.Claims.G[0].K.To[0] = "mutated"
	cp.Claims.G[0].K.T.U = "2099-01-01"
	cp.Claims.G[0].SN[0] = "mutated"
	cp.Claims.G[0].P[0].Sp = "mutated"
	cp.Claims.G[0].U[0].X[0].D = "2099-01-01:0"
	cp.Status = Dormant
	cp.Text = "mutated"

	afterJSON, err := json.Marshal(orig)
	if err != nil {
		t.Fatal(err)
	}
	if string(beforeJSON) != string(afterJSON) {
		t.Fatalf("mutating Clone corrupted original Entry:\nbefore=%s\nafter=%s", beforeJSON, afterJSON)
	}
	if orig.Gen() != 7 {
		t.Fatalf("orig gen changed to %d", orig.Gen())
	}
	if (*Entry)(nil).Clone() != nil {
		t.Fatal("nil Clone should return nil")
	}
}

func TestEventPatchMarshalAndEmpty(t *testing.T) {
	if raw := MarshalPatch(nil); raw != nil {
		t.Fatalf("MarshalPatch(nil) = %s, want nil", raw)
	}
	if raw := MarshalPatch(&EventPatch{}); raw != nil {
		t.Fatalf("MarshalPatch(empty) = %s, want nil", raw)
	}
	p := &EventPatch{
		Parent:     StrPtr("j-parent"),
		MembersAdd: []string{"j-a"},
		Text:       StrPtr("a < b & c > d"),
		Recount:    true,
	}
	if p.IsEmpty() {
		t.Fatal("non-empty EventPatch reported empty")
	}
	raw := MarshalPatch(p)
	if strings.Contains(string(raw), `\u003c`) || strings.Contains(string(raw), `\u0026`) {
		t.Fatalf("MarshalPatch escaped HTML unexpectedly: %s", raw)
	}
	var decoded EventPatch
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Parent == nil || *decoded.Parent != "j-parent" || !decoded.Recount || *decoded.Text != "a < b & c > d" {
		t.Fatalf("unexpected decoded patch: %+v", decoded)
	}
}

// TestEntryResidualTriggersJSONRoundtrip verifies legacy JSON compatibility:
// an older state JSON entry carrying a residual "triggers" key unmarshals cleanly via encoding/json
// without losing any other field and omits "triggers" on re-serialization.
func TestEntryResidualTriggersJSONRoundtrip(t *testing.T) {
	orig := &Entry{
		ID:                 "j-legacy-trig",
		Facet:              Workflow,
		Grain:              Class,
		Status:             Stable,
		Text:               "Always inspect harbor tide chart before casting off.",
		Object:             "harbor-chart",
		Count:              5,
		First:              "2026-10-01",
		Last:               "2026-11-20",
		Tagged:             true,
		LedgerRef:          "lr-harbor-1",
		Scopes:             []Scope{{Kind: ScopeProject, Name: "amber-kiln"}},
		Evidence:           []Evidence{{Source: SrcChat, Ref: "chats/demo-1", Day: "2026-11-20", Quote: "check chart first"}},
		ObservedSceneTypes: []string{"assistant_chat"},
		ObservedUserWeeks:  []string{"2026-W47"},
	}
	cleanRaw, err := json.Marshal(orig)
	if err != nil {
		t.Fatalf("marshal clean entry: %v", err)
	}
	var legacyMap map[string]any
	if err := json.Unmarshal(cleanRaw, &legacyMap); err != nil {
		t.Fatalf("unmarshal to map: %v", err)
	}
	legacyMap["triggers"] = map[string]any{
		"v":        1,
		"priority": 820,
		"basis":    "legacy-basis-hash",
		"source":   "model",
		"est_rate": 0.002,
		"clauses": []map[string]any{
			{"all": []string{"harbor", "chart"}, "any": []string{"tide"}, "anti": []string{"archive"}},
		},
	}
	legacyRaw, err := json.Marshal(legacyMap)
	if err != nil {
		t.Fatalf("marshal legacy entry with triggers: %v", err)
	}

	var decoded Entry
	if err := json.Unmarshal(legacyRaw, &decoded); err != nil {
		t.Fatalf("unmarshal legacy entry with residual triggers failed: %v", err)
	}
	roundtripRaw, err := json.Marshal(&decoded)
	if err != nil {
		t.Fatalf("re-marshal decoded entry: %v", err)
	}
	if strings.Contains(string(roundtripRaw), `"triggers"`) {
		t.Fatalf("re-marshaled entry must drop residual triggers key: %s", roundtripRaw)
	}
	if string(roundtripRaw) != string(cleanRaw) {
		t.Fatalf("roundtrip entry mismatch (loss detected):\ngot:  %s\nwant: %s", roundtripRaw, cleanRaw)
	}
}
