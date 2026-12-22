package main

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Every value in these fixtures is synthetic: synth-* ids, a made-up
// contact and garden, library and kitchen sentences.

const offlineExitToday = "2026-12-07"

// setApplicabilityMerge sets the overview exits' merge switch for one test
// and restores the default afterwards.
func setApplicabilityMerge(t *testing.T, mode string) {
	t.Helper()
	t.Setenv(curate.OverviewStandingEnv, "")
	t.Setenv(overview.ApplicabilityMergeEnv, "")
	overview.SetExitApplicabilityMerge(mode)
	t.Cleanup(func() { overview.SetExitApplicabilityMerge(overview.ApplicabilityMergeOff) })
	memsrc.ClearPagePoolCache()
}

// writeOfflineExitFixture writes a state directory with every sidecar an
// offline compile reads: a guardrail pattern from a restricted space backed by
// an exempt entry, a profile pattern backed only by a coding-agent session, a
// plain kitchen principle, a hard ledger guardrail, a portrait with an
// overview and one confirmed claim, and one focus contact with the people
// switch on. The first two patterns read differently with and without the
// state: they tell the two settings of applicability_merge apart.
func writeOfflineExitFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.Entries["synth-gh-guard"] = &entry.Entry{
		ID: "synth-gh-guard", Facet: entry.Persona, Type: entry.LedgerKindGuardrail, Status: entry.Stable,
		Origin: entry.SelfReport, Choice: "Do not mistake dormant greenhouse cuttings for dead twigs.",
		GuardrailExempt: true, Count: 2, First: "2026-11-01", Last: "2026-11-15",
		Evidence: []entry.Evidence{{Source: entry.SrcAbout, Ref: "about/synth-greenhouse", Day: "2026-11-15",
			Space: "synth-greenhouse-restricted", N: 1}},
	}
	st.S.Entries["synth-lib-agent"] = &entry.Entry{
		ID: "synth-lib-agent", Facet: entry.Persona, Status: entry.Stable, Origin: entry.Behavior,
		Choice: "Library shelves on the north wall are sorted by spine colour.", Count: 2,
		First: "2026-11-02", Last: "2026-11-16",
		Evidence: []entry.Evidence{{Source: entry.SrcAgent, Ref: "agents/synth-shelf", Day: "2026-11-16",
			SessionClass: entry.SessionCodingAgent, N: 1}},
	}
	st.S.Entries["synth-kitchen-core"] = &entry.Entry{
		ID: "synth-kitchen-core", Facet: entry.Workflow, Status: entry.Stable, Origin: entry.SelfReport,
		Choice: "Check the kitchen thermometer before proofing the dough.", Count: 2,
		First: "2026-11-03", Last: "2026-11-17",
		Evidence: []entry.Evidence{{Source: entry.SrcAbout, Ref: "about/synth-bakery", Day: "2026-11-17", N: 1}},
	}
	st.S.Entries["synth-shed-fact"] = &entry.Entry{
		ID: "synth-shed-fact", Facet: entry.People, Person: "person:synth-gardener", Part: entry.PartFact,
		Text: "Synthetic placeholder fact about the tool shed key.", Status: entry.Stable, Count: 3, Last: "2026-12-01",
	}
	st.S.Contacts = map[string]*entry.Contact{
		"person:synth-gardener": {Person: "person:synth-gardener", Name: "Synth Gardener",
			PortraitTier: entry.PortraitTierFocus, Score: 90, Last: "2026-12-01"},
	}
	st.S.Switches = map[string]entry.SwitchSetting{entry.K14People: {Value: "on"}}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns["ov:synthgh"] = &overview.Pattern{
			ID: "ov:synthgh", Facet: string(entry.Persona), Kind: overview.KindProfileCore, RuleType: "guardrail",
			Lifecycle: overview.Core, Text: "Do not mistake dormant greenhouse cuttings for dead twigs.",
			OriginSpace: "synth-greenhouse-restricted", EvidenceIDs: []string{"synth-gh-guard"},
			ScenesCount: 2, SourcesCount: 2, LastEvidence: "2026-11-15",
		}
		s.Patterns["ov:synthlib"] = &overview.Pattern{
			ID: "ov:synthlib", Facet: string(entry.Persona), Kind: overview.KindProfileCore,
			Lifecycle: overview.Core, Text: "Library shelves on the north wall are sorted by spine colour.",
			EvidenceIDs: []string{"synth-lib-agent"}, ScenesCount: 2, SourcesCount: 2, LastEvidence: "2026-11-16",
		}
		s.Patterns["ov:synthkitchen"] = &overview.Pattern{
			ID: "ov:synthkitchen", Facet: string(entry.Workflow), Kind: overview.KindPrinciple,
			Lifecycle: overview.Core, Text: "Check the kitchen thermometer before proofing the dough.",
			EvidenceIDs: []string{"synth-kitchen-core"}, ScenesCount: 2, SourcesCount: 2, LastEvidence: "2026-11-17",
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	ls := ledger.NewState()
	ls.Rules["lg-synth-frost"] = &ledger.LedgerRule{
		ID: "lg-synth-frost", Kind: ledger.KindGuardrail, Scope: "global",
		Text: "Frost on the garden leaves is weather, not pests.", Status: ledger.StatusHard,
		Origin: ledger.OriginUserAuthored, GuardrailExempt: true, EvidenceCount: 4,
		DistinctDays: []string{"2026-11-20", "2026-11-25"}, FirstSeen: "2026-11-20", LastEvidenceAt: "2026-11-29",
	}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}

	pt := portrait.New("en")
	pt.GeneratedAt = "2026-11-30T08:00:00Z"
	pt.DataThrough = "2026-11-30"
	pt.Mode = portrait.ModeModel
	pt.BioOverview = "Synthetic placeholder overview of a community garden plot."
	if sec, ok := pt.Section(entry.PortraitDimThinkingDecision); ok {
		sec.Claims = append(sec.Claims, portrait.PortraitClaim{
			ID: "pt-synth-map", Dimension: entry.PortraitDimThinkingDecision,
			Text: "Plans the garden beds on a hand-drawn map.", Status: entry.PortraitStatusConfirmed,
			SourceKind: portrait.SourceMultiScene, Confidence: portrait.ConfidenceHigh,
			Quotes: []portrait.PortraitQuote{{Text: "map the beds first", Source: "S1", Day: "2026-11-28"}},
		})
	}
	pt.Normalize()
	if err := portrait.Save(dir, pt); err != nil {
		t.Fatal(err)
	}
	return dir
}

// loadOfflineExitFixture reads the fixture's state and sidecars back.
func loadOfflineExitFixture(t *testing.T, dir string) (*store.State, offlineExitSources) {
	t.Helper()
	st, err := readState(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	src, err := loadOfflineExitSources(dir)
	if err != nil {
		t.Fatal(err)
	}
	return st, src
}

// overviewIDs are the overview exits among the extras, sorted.
func overviewIDs(extras []memsrc.Extra) []string {
	var ids []string
	for _, x := range extras {
		if strings.HasPrefix(x.Entry.ID, "ov:") {
			ids = append(ids, x.Entry.ID)
		}
	}
	sort.Strings(ids)
	return ids
}

// The overview exits read the state by the applicability_merge rule: off,
// they read as without it; on, the restricted-space guardrail keeps its
// exemption from its backing entry and the agent-only profile is left out.
func TestOfflineExitExtrasApplicabilityMergeOffAndOn(t *testing.T) {
	dir := writeOfflineExitFixture(t)
	st, src := loadOfflineExitFixture(t, dir)

	setApplicabilityMerge(t, overview.ApplicabilityMergeOff)
	off := overviewIDs(offlineExitExtras(st, src, nil, offlineExitToday, ledger.DefaultPolicy()))
	if want := []string{"ov:guardrail:synthgh", "ov:pattern:synthkitchen", "ov:profile:synthlib"}; !reflect.DeepEqual(off, want) {
		t.Fatalf("merge off: got %q want %q", off, want)
	}

	setApplicabilityMerge(t, overview.ApplicabilityMergeOn)
	on := overviewIDs(offlineExitExtras(st, src, nil, offlineExitToday, ledger.DefaultPolicy()))
	if want := []string{"ov:guardrail:synthgh", "ov:pattern:synthkitchen"}; !reflect.DeepEqual(on, want) {
		t.Fatalf("merge on: got %q want %q", on, want)
	}
}

// With every sidecar present the shared extras end with one carrier holding
// the hard ledger guardrail, the portrait and the focus contact's export.
func TestOfflineExitExtrasCarriesEverySidecar(t *testing.T) {
	setApplicabilityMerge(t, overview.ApplicabilityMergeOff)
	dir := writeOfflineExitFixture(t)
	st, src := loadOfflineExitFixture(t, dir)
	persons := offlinePersonPortraitsWithClaims(st, nil, offlineExitToday, "en", sharedClaimsInput{}, nil)
	extras := offlineExitExtras(st, src, persons, offlineExitToday, ledger.DefaultPolicy())
	if len(extras) != 4 {
		t.Fatalf("extras: %d, want 3 overview exits and one carrier: %+v", len(extras), extras)
	}
	carrier := extras[len(extras)-1]
	var ledgerIDs []string
	for _, it := range carrier.LedgerItems {
		ledgerIDs = append(ledgerIDs, it.ID)
	}
	if want := []string{"lg-synth-frost"}; !reflect.DeepEqual(ledgerIDs, want) {
		t.Fatalf("ledger items: got %q want %q", ledgerIDs, want)
	}
	if carrier.Portrait == nil || carrier.Portrait.BioOverview != "Synthetic placeholder overview of a community garden plot." {
		t.Fatalf("portrait: %+v", carrier.Portrait)
	}
	if len(carrier.PersonPortraits) != 1 || carrier.PersonPortraits[0].Person != "person:synth-gardener" ||
		carrier.PersonPortraits[0].Name != "Synth Gardener" {
		t.Fatalf("person portraits: %+v", carrier.PersonPortraits)
	}
}

// The shared extras add a carrier only when it carries something.
func TestOfflineExitExtrasCarrier(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	src := offlineExitSources{Ledger: ledger.NewState()}
	if got := offlineExitExtras(st, src, nil, offlineExitToday, ledger.DefaultPolicy()); len(got) != 0 {
		t.Fatalf("empty sources: %+v", got)
	}
	empty := portrait.New("en")
	src.Portrait = empty
	if got := offlineExitExtras(st, src, nil, offlineExitToday, ledger.DefaultPolicy()); len(got) != 0 {
		t.Fatalf("a portrait with nothing to show adds no carrier: %+v", got)
	}
	persons := []entry.PersonPortraitExport{{Person: "person:synth-gardener", Name: "Synth Gardener"}}
	got := offlineExitExtras(st, src, persons, offlineExitToday, ledger.DefaultPolicy())
	if len(got) != 1 || len(got[0].PersonPortraits) != 1 || got[0].Portrait != nil || len(got[0].LedgerItems) != 0 {
		t.Fatalf("person carrier: %+v", got)
	}
}

// Person exports need contacts and the people switch on; a prebuilt card
// index and one built on demand give the same exports.
func TestOfflinePersonPortraits(t *testing.T) {
	dir := writeOfflineExitFixture(t)
	st, _ := loadOfflineExitFixture(t, dir)
	built := offlinePersonPortraitsWithClaims(st, nil, offlineExitToday, "en", sharedClaimsInput{}, nil)
	if len(built) != 1 || built[0].Person != "person:synth-gardener" {
		t.Fatalf("on demand: %+v", built)
	}
	reused := offlinePersonPortraitsWithClaims(st, people.NewCardIndex(offlinePeopleInputWithClaims(st, offlineExitToday, sharedClaimsInput{}, nil)), offlineExitToday, "en", sharedClaimsInput{}, nil)
	if !reflect.DeepEqual(built, reused) {
		t.Fatalf("prebuilt index differs:\n%+v\n%+v", built, reused)
	}
	st.Switches = map[string]entry.SwitchSetting{entry.K14People: {Value: "off"}}
	if got := offlinePersonPortraitsWithClaims(st, nil, offlineExitToday, "en", sharedClaimsInput{}, nil); got != nil {
		t.Fatalf("people switch off: %+v", got)
	}
	st.Contacts = nil
	st.Switches = map[string]entry.SwitchSetting{entry.K14People: {Value: "on"}}
	if got := offlinePersonPortraitsWithClaims(st, nil, offlineExitToday, "en", sharedClaimsInput{}, nil); got != nil {
		t.Fatalf("no contacts: %+v", got)
	}
}

// Missing sidecars read as empty; a broken one names which.
func TestLoadOfflineExitSources(t *testing.T) {
	src, err := loadOfflineExitSources(t.TempDir())
	if err != nil || src.Overview == nil || src.Ledger == nil || src.Portrait != nil {
		t.Fatalf("empty dir: %+v %v", src, err)
	}
	for file, prefix := range map[string]string{
		overview.File:     "open overview: ",
		ledger.File:       "load ledger: ",
		portrait.FileName: "load portrait: ",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, file), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadOfflineExitSources(dir); err == nil || !strings.HasPrefix(err.Error(), prefix) {
			t.Fatalf("broken %s: %v", file, err)
		}
	}
}

// exit-gate's core15 candidates carry the shared extras: with the core15
// budget they are the two guardrails, one from the ledger sidecar and one
// from the overview sidecar.
func TestExitGateCandidatesCarryEverySidecar(t *testing.T) {
	setApplicabilityMerge(t, overview.ApplicabilityMergeOff)
	dir := writeOfflineExitFixture(t)
	st, src := loadOfflineExitFixture(t, dir)
	var got []string
	for _, c := range exitGateCandidatesWithClaims(st, src, offlineExitToday, "en", sharedClaimsInput{}) {
		got = append(got, c.ID+" | "+c.Text)
	}
	want := []string{
		"lg-synth-frost | [界]Frost on the garden leaves is weather, not pests.",
		"ov:guardrail:synthgh | [界]Do not mistake dormant greenhouse cuttings for dead twigs.",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("gate candidates:\ngot  %q\nwant %q", got, want)
	}
	rep, err := runExitGateWithClaims(dir, "", "en", offlineExitToday)
	if err != nil {
		t.Fatal(err)
	}
	if rep.ResidentRuleCount != 2 || rep.ResidentBytes != 643 {
		t.Fatalf("gate report: rules %d bytes %d", rep.ResidentRuleCount, rep.ResidentBytes)
	}
}
