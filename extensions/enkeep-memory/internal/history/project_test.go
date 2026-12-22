package history

import (
	"context"
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

// Projection tests: era stamping, non-real filtering, slot inference guards and
// population-aware settlement wiring.

const synthMixedContextAnswer = `{
  "observations": [
    {
      "facet": "persona", "type": "education",
      "text": "The synthetic owner has a degree in Synthetic Studies from a synthetic college.",
      "kind": "state", "vt": {"f": "1904", "p": "year", "b": "event"}, "ctx": "real",
      "evidence": [{"n": 1, "quote": "I have a degree in Synthetic Studies.", "speaker": "Me"}]
    },
    {
      "facet": "persona", "type": "education",
      "text": "Hypothetical: if the owner had studied medicine.",
      "ctx": "hypothetical",
      "evidence": [{"n": 2, "quote": "if I had studied medicine", "speaker": "Me"}]
    },
    {
      "facet": "interaction", "type": "guardrail",
      "text": "A test probe instruction for the synthetic evaluation.",
      "ctx": "test",
      "evidence": [{"n": 3, "quote": "test probe", "speaker": "Test Harness"}]
    }
  ]
}`

func TestProjectUnitStampsEraAndFiltersNonReal(t *testing.T) {
	item := QueueItem{Chat: "synth-chat", Day: "2010-09-01", Fingerprint: "fp"}
	p, err := ProjectUnit(item, synthMixedContextAnswer, "2026-12-05T02:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if p.Observations != 3 {
		t.Errorf("observations parsed = %d want 3", p.Observations)
	}
	if p.NonRealFiltered != 2 {
		t.Errorf("non-real filtered = %d want 2", p.NonRealFiltered)
	}
	if len(p.Entries) != 1 {
		t.Fatalf("entries = %d want 1 (real observation only)", len(p.Entries))
	}
	e := p.Entries[0]
	if p.AsOf != "2026-12-05" {
		t.Errorf("projection AsOf = %q want 2026-12-05", p.AsOf)
	}
	if len(e.Evidence) != 1 || e.Evidence[0].Era != entry.EraHistory {
		t.Fatalf("every projected evidence row must be era=history: %+v", e.Evidence)
	}
	if e.Kind != entry.KindState || e.Vt == nil || e.Vt.F != "1904" {
		t.Fatalf("v2 envelope not projected: kind=%q vt=%+v", e.Kind, e.Vt)
	}
	// Deterministic id across replays.
	p2, err := ProjectUnit(item, synthMixedContextAnswer, "2027-01-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if p2.Entries[0].ID != e.ID {
		t.Fatalf("entry id not deterministic across timestamps: %s vs %s", p2.Entries[0].ID, e.ID)
	}
}

func TestResolveHistorySlotGuardsAndMapping(t *testing.T) {
	// Rule/trait envelope entries stay on the promotion channel, not slots.
	rule := &entry.Entry{Facet: entry.Interaction, Kind: entry.KindRule, Text: "always rinse jars before filling"}
	if _, _, ok := resolveHistorySlot(rule); ok {
		t.Error("rule entries must not resolve to core slots")
	}
	trait := &entry.Entry{Facet: entry.Persona, Kind: entry.KindTrait, Text: "roses climb the trellis"}
	if _, _, ok := resolveHistorySlot(trait); ok {
		t.Error("trait entries must not resolve to core slots")
	}
	// Non-self facets are excluded.
	tools := &entry.Entry{Facet: entry.Tools, Text: "the gate command uses a key"}
	if _, _, ok := resolveHistorySlot(tools); ok {
		t.Error("tools facet must not bind self core slots")
	}
	// Inferred readings are excluded.
	inferred := &entry.Entry{Facet: entry.Persona, Inferred: true, Text: "has a degree in Synthetic Studies"}
	if _, _, ok := resolveHistorySlot(inferred); ok {
		t.Error("inferred entries must not bind core slots via weak cues")
	}
	// Stable education slot (explicit canonical type or narrowed self profile phrase).
	edu := &entry.Entry{Facet: entry.Persona, Type: "edu.highest", Text: "My highest education is Synthetic Studies"}
	slot, spec, ok := resolveHistorySlot(edu)
	if !ok || slot != "self|edu.highest" || spec.Stability != "stable" {
		t.Fatalf("edu resolution = %q %+v ok=%v", slot, spec, ok)
	}
	// Volatile career level slot.
	level := &entry.Entry{Facet: entry.World, Type: "career.level", Text: "My job level is synth-level-h"}
	slot, spec, ok = resolveHistorySlot(level)
	if !ok || slot != "self|career.level" || spec.Stability != "volatile" {
		t.Fatalf("level resolution = %q %+v ok=%v", slot, spec, ok)
	}
	// Weak alias narrowing & Subject/Person ownership guards match curate.ResolveEntrySlot.
	foreignPerson := &entry.Entry{Facet: entry.Persona, Person: "person:synth-other", Type: "career.level", Text: "My job level is synth-level-x"}
	if _, _, ok := resolveHistorySlot(foreignPerson); ok {
		t.Error("entry owned by another Person must not resolve to a self core slot")
	}
	foreignSubject := &entry.Entry{Facet: entry.World, Subject: "person:synth-other", Text: "My employer is Synth Corp"}
	if _, _, ok := resolveHistorySlot(foreignSubject); ok {
		t.Error("entry with foreign Subject must not weakly bind a self core slot")
	}
	wideNarrative := &entry.Entry{Facet: entry.World, Text: "The employer is discussed in the synthetic industry report"}
	if _, _, ok := resolveHistorySlot(wideNarrative); ok {
		t.Error("wide narrative mention without self-owned value boundary must not bind a core slot")
	}
	colleagueClause := &entry.Entry{Facet: entry.Persona, Text: "Colleague synth-a moved. Based in SynthCity"}
	if _, _, ok := resolveHistorySlot(colleagueClause); ok {
		t.Error("later clause after colleague mention must not bind a self core slot")
	}
}

// fakePopulation is a SlotPopulationProvider returning fixed entries.
type fakePopulation struct{ entries []*entry.Entry }

func (f *fakePopulation) SlotPopulation(_ context.Context) ([]*entry.Entry, error) {
	return f.entries, nil
}

func TestSettleProjectionInvariantAgainstPopulation(t *testing.T) {
	// New history claim about a VOLATILE slot while a live current exists.
	answer := `{
      "observations": [
        {"facet":"world","type":"career.level",
         "text":"My job level is synth-level-h.",
         "kind":"state","vt":{"f":"1906","p":"year","b":"event"},"ctx":"real",
         "evidence":[{"n":1,"quote":"I was synth-level-h in 1906.","speaker":"Me"}]}
      ]
    }`
	item := QueueItem{Chat: "synth-chat", Day: "1906-06-01", Fingerprint: "fp"}
	p, err := ProjectUnit(item, answer, "2026-12-05T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	live := &entry.Entry{
		ID: "live-level", Facet: entry.World, Grain: entry.Action, Kind: entry.KindState,
		Type: "career.level", Subject: "self", Predicate: "career.level",
		Text: "synth-level-i", Target: "synth-level-i",
		Status: entry.Stable, Origin: entry.Behavior,
		Vt:       &entry.ValidTime{F: "2024-03", P: "month", B: "stated"},
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/synth-live", Day: "2024-03-01", N: 1, Who: entry.WhoSelf, Role: "user"}},
	}
	SettleUnitProjection(p, []*entry.Entry{live}, nil, "2026-12-05", nil)
	if len(p.SlotResults) != 1 {
		t.Fatalf("slot results = %+v", p.SlotResults)
	}
	d := p.SlotResults[0].Decision
	if len(d.Current) != 1 || d.Current[0].Value != "synth-level-i" || d.Current[0].Era != "" {
		t.Fatalf("live volatile current must remain: %+v", d.Current)
	}
	if len(d.Historical) != 1 || d.Historical[0].Value == "" || d.Historical[0].Era != entry.EraHistory {
		t.Fatalf("history claim must be retained as Historical: %+v", d.Historical)
	}

	// Empty STABLE slot with no population: history fills with the era mark.
	stableAnswer := `{
      "observations": [
        {"facet":"persona","type":"bio.hometown",
         "text":"My hometown is Synth Hometown.",
         "kind":"state","vt":{"f":"2008","p":"year","b":"event"},"ctx":"real",
         "evidence":[{"n":1,"quote":"My hometown is Synth Hometown.","speaker":"Me"}]}
      ]
    }`
	p2, err := ProjectUnit(QueueItem{Chat: "synth-chat2", Day: "2008-07-01", Fingerprint: "fp2"}, stableAnswer, "2026-12-05T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	SettleUnitProjection(p2, nil, nil, "2026-12-05", nil)
	d2 := p2.SlotResults[0].Decision
	if len(d2.Current) != 1 || d2.Current[0].Era != entry.EraHistory || !d2.Current[0].Confirmed {
		t.Fatalf("stable empty slot should be filled by qualified history: %+v", d2.Current)
	}
	if p2.Entries[0].Count != 0 {
		t.Fatalf("projected all-history entry must keep live Count=0, got %d", p2.Entries[0].Count)
	}
}

// TestSettleUnitProjectionScopesToTouchedSlots verifies that SettleUnitProjection
// only settles slots referenced by the unit's own entries and skips unrelated
// slots present in the existing store population.
func TestSettleUnitProjectionScopesToTouchedSlots(t *testing.T) {
	population := []*entry.Entry{
		{
			ID: "live-name", Facet: entry.Persona, Kind: entry.KindState,
			Subject: "self", Predicate: "identity.name", Target: "Theta Fixturely",
			Status:   entry.Stable,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/live", Day: "2026-11-01", N: 1, Who: entry.WhoSelf, Role: "user"}},
		},
		{
			ID: "live-city", Facet: entry.Persona, Kind: entry.KindState,
			Subject: "self", Predicate: "loc.city", Target: "Synthville",
			Status:   entry.Stable,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/live", Day: "2026-11-01", N: 2, Who: entry.WhoSelf, Role: "user"}},
		},
		{
			ID: "live-level", Facet: entry.World, Kind: entry.KindState,
			Subject: "self", Predicate: "career.level", Target: "synth-level-live",
			Status:   entry.Stable,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/live", Day: "2026-11-01", N: 3, Who: entry.WhoSelf, Role: "user"}},
		},
	}

	// Unit touching only career.level settles strictly self|career.level (1 slot, not 3).
	unitWithOneSlot := &UnitProjection{
		AsOf: "2026-12-15",
		Entries: []*entry.Entry{{
			ID: "h3-lvl", Facet: entry.World, Kind: entry.KindState,
			Subject: "self", Predicate: "career.level", Target: "synth-level-old",
			Status:   entry.Candidate,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/hist", Day: "2019-06-01", N: 1, Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory}},
		}},
	}
	SettleUnitProjection(unitWithOneSlot, population, nil, "2026-12-15", nil)
	if len(unitWithOneSlot.SlotResults) != 1 || unitWithOneSlot.SlotResults[0].Slot != "self|career.level" {
		t.Fatalf("expected strictly 1 touched slot (self|career.level), got %+v", unitWithOneSlot.SlotResults)
	}
	if len(unitWithOneSlot.SlotResults[0].Decision.Current) != 1 || unitWithOneSlot.SlotResults[0].Decision.Current[0].Value != "synth-level-live" {
		t.Fatalf("live incumbent on touched slot must still be settled: %+v", unitWithOneSlot.SlotResults[0].Decision)
	}

	// Unit touching zero slots produces zero SlotResults even when population has many slots.
	unitWithNoSlots := &UnitProjection{
		AsOf: "2026-12-15",
		Entries: []*entry.Entry{{
			ID: "h3-tools", Facet: entry.Tools, Kind: entry.KindState,
			Text:     "Prefer automated checks before release.",
			Status:   entry.Candidate,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/hist", Day: "2019-06-02", N: 1, Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory}},
		}},
	}
	SettleUnitProjection(unitWithNoSlots, population, nil, "2026-12-15", nil)
	if len(unitWithNoSlots.SlotResults) != 0 {
		t.Fatalf("unit touching no slots must produce 0 SlotResults, got %d", len(unitWithNoSlots.SlotResults))
	}
}

// TestSettleUnitProjectionMatchesFullPopulationOnTouchedSlots verifies that
// narrowing SettleUnitProjection to touched slots produces Decisions that are
// field-for-field equal to settling the full population + unit on every touched
// slot (both direct and pre-indexed paths).
func TestSettleUnitProjectionMatchesFullPopulationOnTouchedSlots(t *testing.T) {
	population := []*entry.Entry{
		{
			ID: "live-name", Facet: entry.Persona, Kind: entry.KindState,
			Subject: "self", Predicate: "identity.name", Target: "Theta Fixturely",
			Status:   entry.Stable,
			Vt:       &entry.ValidTime{F: "2025-01", P: entry.VTPrecMonth, B: entry.VTBasisStated},
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/live", Day: "2025-01-10", N: 1, Who: entry.WhoSelf, Role: "user"}},
		},
		{
			ID: "live-level-old", Facet: entry.World, Kind: entry.KindState,
			Subject: "self", Predicate: "career.level", Target: "synth-level-1",
			Status:   entry.Stable,
			Vt:       &entry.ValidTime{F: "2024-03", P: entry.VTPrecMonth, B: entry.VTBasisStated},
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/live", Day: "2024-03-01", N: 1, Who: entry.WhoSelf, Role: "user"}},
		},
		{
			ID: "live-level-new", Facet: entry.World, Kind: entry.KindState,
			Subject: "self", Predicate: "career.level", Target: "synth-level-2",
			Status:   entry.Stable,
			Vt:       &entry.ValidTime{F: "2025-09", P: entry.VTPrecMonth, B: entry.VTBasisStated},
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/live", Day: "2025-09-01", N: 2, Who: entry.WhoSelf, Role: "user", Chg: true}},
		},
		{
			ID: "live-city", Facet: entry.Persona, Kind: entry.KindState,
			Subject: "self", Predicate: "loc.city", Target: "Synthville",
			Status:   entry.Stable,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/live", Day: "2025-02-01", N: 3, Who: entry.WhoSelf, Role: "user"}},
		},
	}
	unitEntries := []*entry.Entry{
		{
			ID: "h3-lvl", Facet: entry.World, Kind: entry.KindState,
			Subject: "self", Predicate: "career.level", Target: "synth-level-0",
			Status:   entry.Candidate,
			Vt:       &entry.ValidTime{F: "2018-06", P: entry.VTPrecMonth, B: entry.VTBasisEvent},
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/hist", Day: "2018-06-01", N: 1, Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory}},
		},
		{
			ID: "h3-hometown", Facet: entry.Persona, Kind: entry.KindState,
			Subject: "self", Predicate: "bio.hometown", Target: "Synth Old Town",
			Status:   entry.Candidate,
			Vt:       &entry.ValidTime{F: "2015-01", P: entry.VTPrecMonth, B: entry.VTBasisEvent},
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/hist", Day: "2015-01-10", N: 2, Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory}},
		},
	}

	const asOf = "2026-12-15"
	// Reference: settle every slot present across full population + unit entries.
	fullRecs := map[string][]settle.Record{}
	fullSpecs := map[string]settle.SlotSpec{}
	for _, e := range append(append([]*entry.Entry(nil), population...), unitEntries...) {
		res, ok := settle.ResolveEntrySlot(e)
		if !ok {
			continue
		}
		fullSpecs[res.Slot] = res.Spec
		fullRecs[res.Slot] = append(fullRecs[res.Slot], historyEntryToRecord(e, res))
	}
	fullDecisions := map[string]settle.Decision{}
	for slot, recs := range fullRecs {
		fullDecisions[slot] = settle.Settle(settle.Input{
			Slot: slot, Spec: fullSpecs[slot], Records: recs, AsOf: asOf,
		})
	}

	direct := &UnitProjection{AsOf: asOf, Entries: unitEntries}
	SettleUnitProjection(direct, population, nil, asOf, nil)
	indexed := &UnitProjection{AsOf: asOf, Entries: unitEntries}
	settleUnitProjectionWithIndex(indexed, indexPopulationBySlot(population), nil, asOf, nil)

	if len(direct.SlotResults) != 2 || len(indexed.SlotResults) != 2 {
		t.Fatalf("expected 2 touched slots, got direct=%d indexed=%d", len(direct.SlotResults), len(indexed.SlotResults))
	}
	for i := range direct.SlotResults {
		sr := direct.SlotResults[i]
		want, ok := fullDecisions[sr.Slot]
		if !ok {
			t.Fatalf("unexpected touched slot %q", sr.Slot)
		}
		if !reflect.DeepEqual(sr.Decision, want) {
			t.Fatalf("direct narrowed Decision on %s diverged from full settle:\ngot =%+v\nwant=%+v", sr.Slot, sr.Decision, want)
		}
		if !reflect.DeepEqual(indexed.SlotResults[i].Decision, want) {
			t.Fatalf("indexed narrowed Decision on %s diverged from full settle:\ngot =%+v\nwant=%+v", sr.Slot, indexed.SlotResults[i].Decision, want)
		}
	}
}
