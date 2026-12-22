package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
)

// Pure synthetic English fixtures testing cold format v2, person_index,
// MemberSummary copy-on-write safety, closure break, v1 compatibility, and minimum reader version.

func TestColdTierV2ClosureBreaksMembersAndCountersKeepsParent(t *testing.T) {
	st := &State{
		Entries: map[string]*entry.Entry{
			"e-parent":  coldTestEntry("e-parent", entry.Dormant, "2026-08-01"),
			"e-child":   coldTestEntry("e-child", entry.Stable, "2026-11-28"),
			"e-member":  coldTestEntry("e-member", entry.Dormant, "2026-08-02"),
			"e-counter": coldTestEntry("e-counter", entry.Dormant, "2026-08-03"),
			"e-merged":  coldTestEntry("e-merged", entry.Dormant, "2026-08-04"),
		},
	}
	st.Entries["e-child"].Grain = entry.Class
	st.Entries["e-child"].Parent = "e-parent"
	st.Entries["e-child"].Members = []string{"e-member"}
	st.Entries["e-child"].Counters = []string{"e-counter"}
	st.Entries["e-parent"].MergedInto = "e-merged"

	sel := SelectCold(st, coldAsOf, nil)
	wantCold := []string{"e-counter", "e-member"}
	if !slices.Equal(sel.Cold, wantCold) {
		t.Fatalf("SelectCold = %v, want %v (Parent and MergedInto stay hot; Members and Counters go cold)", sel.Cold, wantCold)
	}
}

func TestColdTierV2PersonIndexAndOnDemandCardParity(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.ActiveDays = []string{"2026-09-01", coldAsOf}
	st.S.Contacts["person:p-longtail"] = &entry.Contact{
		Person:  "person:p-longtail",
		Name:    "Kappa Lumen",
		Aliases: []string{"kappal"},
		Ties:    map[string]int{"dm": 2},
		First:   "2026-09-01",
		Last:    "2026-09-10",
	}
	// Long-tail dormant class + cold member + retired entry + dormant commitment.
	m1 := &entry.Entry{
		ID: "p-act-1", Facet: entry.People, Grain: entry.Action, Person: "person:p-longtail",
		Part: entry.PartFact, Text: "Coordinates weekly release checklists", Status: entry.Dormant,
		Origin: entry.Behavior, Parent: "p-cls-1", First: "2026-09-01", Last: "2026-09-05", Count: 2,
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/team-ops", Day: "2026-09-05", N: 4, Who: "person:p-longtail", Quote: "I own the weekly release checklist"}},
	}
	c1 := &entry.Entry{
		ID: "p-cls-1", Facet: entry.People, Grain: entry.Class, Person: "person:p-longtail",
		Part: entry.PartFact, Text: "Owns the weekly release checklist", Status: entry.Dormant,
		Origin: entry.Behavior, Members: []string{"p-act-1"}, First: "2026-09-01", Last: "2026-09-05", Count: 2,
	}
	ret := &entry.Entry{
		ID: "p-ret-1", Facet: entry.People, Grain: entry.Action, Person: "person:p-longtail",
		Part: entry.PartFact, Text: "Deprecated project role", Status: entry.Retired,
		Origin: entry.Behavior, First: "2026-08-01", Last: "2026-08-01", Count: 1,
	}
	comm := &entry.Entry{
		ID: "p-comm-1", Facet: entry.People, Grain: entry.Action, Person: "person:p-longtail",
		Part: entry.PartCommitment, Text: "Send release notes draft", Status: entry.Dormant,
		Origin: entry.Behavior, First: "2026-09-08", Last: "2026-09-08", Count: 1,
		Commitment: &entry.Commitment{From: "person:p-longtail", To: entry.WhoSelf, What: "Send release notes draft", Due: "2026-09-15"},
		Evidence:   []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/team-ops", Day: "2026-09-08", N: 9, Who: "person:p-longtail", Quote: "Will send the release notes draft"}},
	}
	st.S.Entries[m1.ID] = m1
	st.S.Entries[c1.ID] = c1
	st.S.Entries[ret.ID] = ret
	st.S.Entries[comm.ID] = comm
	st.S.Entries["e-hot"] = coldTestEntry("e-hot", entry.Stable, "2026-11-28")

	wantCard := people.BuildCard(people.Input{
		Entries:  st.S.Entries,
		Contacts: st.S.Contacts,
		Switches: st.S.Switches,
		Today:    coldAsOf,
	}, "person:p-longtail")
	wantPage := people.RenderPage(wantCard, people.Options{Inferred: true, Today: coldAsOf, Lang: "en"})

	if err := st.Retier(coldAsOf); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	man := st.ColdManifest()
	st.Unlock()

	if man == nil || man.Version != ColdFormatVersion {
		t.Fatalf("manifest version = %+v, want v%d", man, ColdFormatVersion)
	}
	// Verify v2 has the 4 v1 segments plus person_index and entries_index.
	var kinds []string
	for _, seg := range man.Segments {
		kinds = append(kinds, seg.Kind)
	}
	wantKinds := []string{coldKindEntries, coldKindEvidence, coldKindDigests, coldKindTemplate, coldKindPersonIndex, coldKindEntriesIndex}
	if !slices.Equal(kinds, wantKinds) {
		t.Fatalf("v2 segments = %v, want %v", kinds, wantKinds)
	}
	// All four long-tail people entries moved to cold.
	for _, id := range []string{"p-act-1", "p-cls-1", "p-ret-1", "p-comm-1"} {
		if st.S.Entries[id] != nil {
			t.Fatalf("expected long-tail people entry %s to move to cold", id)
		}
	}

	re, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	re.Lock()
	proj := re.ReadProjection(time.Now())
	re.Unlock()

	// Single-card cold lookup parity.
	gotCard := people.BuildCard(people.Input{
		Entries:       proj.Entries,
		Contacts:      proj.Contacts,
		Switches:      proj.Switches,
		Today:         coldAsOf,
		ColdForPerson: proj.ColdEntriesForPerson,
		ColdEntryByID: proj.ColdEntryByID,
	}, "person:p-longtail")
	gotPage := people.RenderPage(gotCard, people.Options{Inferred: true, Today: coldAsOf, Lang: "en"})

	wb, _ := json.Marshal(wantCard)
	gb, _ := json.Marshal(gotCard)
	if string(wb) != string(gb) {
		t.Fatalf("on-demand cold card mismatch:\n got %s\nwant %s", gb, wb)
	}
	wpb, _ := json.Marshal(wantPage)
	gpb, _ := json.Marshal(gotPage)
	if string(wpb) != string(gpb) {
		t.Fatalf("on-demand cold rendered page mismatch:\n got %s\nwant %s", gpb, wpb)
	}

	// Batch ColdPersonLoader parity (and alias lookup).
	loader := proj.NewColdPersonLoader()
	if loader == nil {
		t.Fatal("expected non-nil ColdPersonLoader")
	}
	defer loader.Close()
	gotBatch := people.BuildCard(people.Input{
		Entries:       proj.Entries,
		Contacts:      proj.Contacts,
		Switches:      proj.Switches,
		Today:         coldAsOf,
		ColdForPerson: loader.ForPerson,
		ColdEntryByID: proj.ColdEntryByID,
	}, "kappal")
	gbb, _ := json.Marshal(gotBatch)
	if string(wb) != string(gbb) {
		t.Fatalf("batch loader alias cold card mismatch:\n got %s\nwant %s", gbb, wb)
	}
}

func TestMinReaderVersionRejectsFutureStateAndClearsOnRehydrate(t *testing.T) {
	st, dir := coldFixture(t)
	st.Lock()
	if err := st.Retier(coldAsOf); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	// Verify state.json on disk carries min_reader_version == CurrentReaderVersion.
	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	if v, ok := top["min_reader_version"].(float64); !ok || int(v) != CurrentReaderVersion {
		t.Fatalf("state.json min_reader_version = %v, want %d", top["min_reader_version"], CurrentReaderVersion)
	}

	// Rehydrate must clear min_reader_version and MemberSummary for lossless downgrade.
	re, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	re.Lock()
	if err := re.Rehydrate(); err != nil {
		re.Unlock()
		t.Fatal(err)
	}
	re.Unlock()
	rawReh, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var topReh map[string]any
	if err := json.Unmarshal(rawReh, &topReh); err != nil {
		t.Fatal(err)
	}
	if _, exists := topReh["min_reader_version"]; exists {
		t.Fatalf("min_reader_version must be omitted after rehydrate, got %v", topReh["min_reader_version"])
	}
	if strings.Contains(string(rawReh), "member_summary") {
		t.Fatal("member_summary must be cleared after rehydrate")
	}

	// Future min_reader_version must be explicitly rejected by both Open and Load.
	futureDir := t.TempDir()
	futureState := &State{Version: Version, MinReaderVersion: CurrentReaderVersion + 1, Installed: "2026-11-30T00:00:00Z"}
	fb, _ := json.Marshal(futureState)
	futurePath := filepath.Join(futureDir, "state.json")
	if err := os.WriteFile(futurePath, fb, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(futureDir); err == nil || !strings.Contains(err.Error(), "min_reader_version") {
		t.Fatalf("Open accepted unsupported min_reader_version: err=%v", err)
	}
	if _, err := Load(futurePath); err == nil || !strings.Contains(err.Error(), "min_reader_version") {
		t.Fatalf("Load accepted unsupported min_reader_version: err=%v", err)
	}
}

func TestMemberSummaryCoWPreservesPublishedProjection(t *testing.T) {
	st, _ := coldFixture(t)
	st.Lock()
	projBefore := st.ReadProjection(time.Now())
	if projBefore.Entries["e-class"].MemberSummary != nil {
		st.Unlock()
		t.Fatal("expected nil MemberSummary before Retier")
	}
	if err := st.Retier(coldAsOf); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if st.S.Entries["e-class"].MemberSummary == nil {
		st.Unlock()
		t.Fatal("expected MemberSummary on hot e-class after Retier")
	}
	if projBefore.Entries["e-class"].MemberSummary != nil {
		st.Unlock()
		t.Fatal("Retier mutated published CoW projection in place")
	}
	projTiered := st.ReadProjection(time.Now())
	if projTiered.Entries["e-class"].MemberSummary == nil {
		st.Unlock()
		t.Fatal("expected MemberSummary on tiered projection")
	}
	rel, err := st.AcquireCold()
	if err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if st.S.Entries["e-class"].MemberSummary != nil {
		st.Unlock()
		t.Fatal("expected MemberSummary cleared on live state during AcquireCold")
	}
	if projTiered.Entries["e-class"].MemberSummary == nil {
		st.Unlock()
		t.Fatal("AcquireCold mutated published tiered projection in place")
	}
	rel()
	st.Unlock()
}

func TestColdTierOpensV1ManifestCleanly(t *testing.T) {
	st, dir := coldFixture(t)
	st.Lock()
	if err := st.Retier(coldAsOf); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	// Simulate an existing v1 cold manifest (version=1, no person_index segment).
	manPath := filepath.Join(dir, ColdDirName, ColdManifestName)
	b, err := os.ReadFile(manPath)
	if err != nil {
		t.Fatal(err)
	}
	var man ColdManifest
	if err := json.Unmarshal(b, &man); err != nil {
		t.Fatal(err)
	}
	man.Version = 1
	var v1Segs []ColdSegment
	for _, seg := range man.Segments {
		if seg.Kind != coldKindPersonIndex {
			v1Segs = append(v1Segs, seg)
		}
	}
	man.Segments = v1Segs
	nb, _ := json.MarshalIndent(&man, "", "  ")
	if err := os.WriteFile(manPath, nb, 0o600); err != nil {
		t.Fatal(err)
	}

	re, err := Open(dir)
	if err != nil {
		t.Fatalf("v2 reader failed to open v1 manifest: %v", err)
	}
	if !re.HasColdTier() || re.ColdManifest().Version != 1 {
		t.Fatalf("unexpected v1 open state: has=%v man=%+v", re.HasColdTier(), re.ColdManifest())
	}
	// Unsupported future cold manifest version (v3) must be explicitly rejected.
	man.Version = ColdFormatVersion + 1
	nb3, _ := json.MarshalIndent(&man, "", "  ")
	if err := os.WriteFile(manPath, nb3, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("expected Open to reject cold manifest version 3")
	}
}

func TestMemberSummary_IgnoresRejectedFieldWithoutCorrectionType(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	defer st.Unlock()

	st.S.ActiveDays = []string{"2026-09-01", coldAsOf}
	coldRej := &entry.Entry{
		ID:       "e-cold-rej-only",
		Facet:    entry.Interaction,
		Grain:    entry.Action,
		Type:     "rule",
		Status:   entry.Dormant,
		Origin:   entry.Behavior,
		Text:     "Always pre-warm ceramic bowls before pouring glaze",
		Rejected: "pour glaze into cold ceramic bowls",
		First:    "2026-09-05",
		Last:     "2026-09-05",
		Updated:  "2026-09-05T00:00:00Z",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant,
			Ref:    "chats/pottery-1",
			Day:    "2026-09-05",
			N:      1,
			Role:   "user",
			Who:    entry.WhoSelf,
			Quote:  "pre-warm ceramic bowls before glazing",
		}},
	}
	coldCorr := &entry.Entry{
		ID:      "e-cold-corr",
		Facet:   entry.Interaction,
		Grain:   entry.Action,
		Type:    "correction",
		Status:  entry.Dormant,
		Origin:  entry.Behavior,
		Text:    "Never leave clay trimmings dry on the wheel head",
		First:   "2026-09-06",
		Last:    "2026-09-06",
		Updated: "2026-09-06T00:00:00Z",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant,
			Ref:    "chats/pottery-2",
			Day:    "2026-09-06",
			N:      1,
			Role:   "user",
			Who:    entry.WhoSelf,
			Quote:  "you left dry clay trimmings on the wheel again",
		}},
	}
	cls := &entry.Entry{
		ID:      "e-cls-pottery",
		Facet:   entry.Interaction,
		Grain:   entry.Class,
		Type:    "rule",
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Text:    "Pottery wheel preparation habits",
		Members: []string{coldRej.ID, coldCorr.ID},
		First:   "2026-09-05",
		Last:    coldAsOf,
		Updated: coldAsOf + "T00:00:00Z",
	}
	st.S.Entries[coldRej.ID] = coldRej
	st.S.Entries[coldCorr.ID] = coldCorr
	st.S.Entries[cls.ID] = cls
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(coldAsOf); err != nil {
		t.Fatal(err)
	}

	hotCls := st.S.Entries[cls.ID]
	if hotCls == nil || hotCls.MemberSummary == nil || hotCls.MemberSummary.Overview == nil || hotCls.MemberSummary.Ledger == nil {
		t.Fatalf("expected materialized MemberSummary on hot class, got %+v", hotCls)
	}
	if want := []string{"2026-09-06"}; !slices.Equal(hotCls.MemberSummary.Overview.CorrDays, want) {
		t.Fatalf("Overview.CorrDays = %v, want %v", hotCls.MemberSummary.Overview.CorrDays, want)
	}
	if want := []string{"chats/pottery-2@2026-09-06"}; !slices.Equal(hotCls.MemberSummary.Overview.CorrRefs, want) {
		t.Fatalf("Overview.CorrRefs = %v, want %v", hotCls.MemberSummary.Overview.CorrRefs, want)
	}
	leafCorr := map[string]bool{}
	for _, lf := range hotCls.MemberSummary.Ledger.Leaves {
		leafCorr[lf.LeafID] = lf.IsCorr
	}
	if leafCorr[coldRej.ID] {
		t.Fatal("cold leaf with non-correction Type and Rejected field marked IsCorr=true")
	}
	if !leafCorr[coldCorr.ID] {
		t.Fatal("cold leaf with Type=correction must remain IsCorr=true")
	}
}

func TestMemberLedgerHydrate_AuthorityAloneDoesNotSetHighStartWithoutCorrectionType(t *testing.T) {
	cases := []struct {
		name string
		typ  string
		want bool
	}{
		{name: "non_correction_with_self_correction_authority", typ: "rule", want: false},
		{name: "correction_with_self_correction_authority", typ: "correction", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &entry.Entry{
				ID:     "e-hydrate-authority",
				Facet:  entry.Interaction,
				Grain:  entry.Action,
				Type:   tc.typ,
				Status: entry.Stable,
				Origin: entry.Behavior,
				First:  "2026-09-05",
				Last:   "2026-09-05",
				Evidence: []entry.Evidence{{
					Source:    entry.SrcAssistant,
					Ref:       "chats/pottery-authority",
					Day:       "2026-09-05",
					N:         1,
					Role:      "user",
					Who:       entry.WhoSelf,
					Authority: entry.AuthDirectSelfCorrection,
					Quote:     "check the glaze bowl before pouring",
				}},
			}
			root := &entry.Entry{
				ID:      "e-abstract-authority",
				Facet:   entry.Interaction,
				Grain:   entry.Abstract,
				Type:    "rule",
				Status:  entry.Stable,
				Origin:  entry.Behavior,
				Members: []string{m.ID},
			}
			entries := map[string]*entry.Entry{m.ID: m, root.ID: root}
			st := &State{Entries: entries}
			lg := buildLedgerMemberSummary(st, map[string]bool{}, root, func(id string) *entry.Entry {
				return entries[id]
			})
			if lg == nil || lg.Hydrate == nil {
				t.Fatalf("expected abstract hydrate summary, got %+v", lg)
			}
			if lg.Hydrate.HighStart != tc.want {
				t.Fatalf("HighStart = %v, want %v for entry type %q", lg.Hydrate.HighStart, tc.want, tc.typ)
			}
		})
	}
}
