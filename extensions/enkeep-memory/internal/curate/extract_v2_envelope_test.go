package curate

// Tests for v2 extraction envelope normalization, COW mutation, and non-real context filtering.
// All fixtures are fully synthetic and offline; no model calls.

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

// TestFillEnvelopeRoutesThroughMutateCOW verifies that fillExtractV2Envelope
// writes through c.mutateEntry (store.MutateEntry) so
// the Copy-on-Write generation clone and the cold-tier dirty mark are honored.
// With a published snapshot generation, the original published pointer must not
// be mutated in place, and the persisted ValidTime must be a private copy.
func TestFillEnvelopeRoutesThroughMutateCOW(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	id := "entry-synth-r1-cow"
	e0 := &entry.Entry{
		ID:     id,
		Facet:  entry.Persona,
		Grain:  entry.Action,
		Text:   "合成 R1 COW 信封条目",
		Domain: entry.Work,
		Impact: entry.Impact{Moment: "every_turn", Action: "合成助手动作"},
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/synth-r1-cow", Day: "2026-12-05", N: 1, Quote: "合成 R1 台词"},
		},
	}
	c.St.PutNewEntry(e0)

	// Publish a read-only projection generation, as the serve/exit path does.
	c.St.ReadProjection(time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC))
	publishedPtr := c.St.S.Entries[id]
	if publishedPtr == nil {
		t.Fatal("published snapshot must still reference the entry")
	}

	nv := extractObsNorm{
		Kind: entry.KindState,
		Vt:   &entry.ValidTime{F: "2026-12-01", P: entry.VTPrecDay, B: entry.VTBasisStated},
		Qual: "合成口径",
	}
	c.fillExtractV2Envelope(id, nv)

	got := c.St.S.Entries[id]
	if got == nil {
		t.Fatal("entry missing after envelope fill")
	}
	if got.Kind != entry.KindState || got.Qual != "合成口径" || got.Vt == nil || got.Vt.F != "2026-12-01" {
		t.Fatalf("envelope not filled on the writable entry: kind=%q qual=%q vt=%+v", got.Kind, got.Qual, got.Vt)
	}
	// COW isolation: the published snapshot pointer is the pre-fill entry and
	// must not have been mutated in place.
	if publishedPtr.Kind != "" || publishedPtr.Qual != "" || publishedPtr.Vt != nil {
		t.Fatalf("published COW snapshot was mutated in place: kind=%q qual=%q vt=%+v",
			publishedPtr.Kind, publishedPtr.Qual, publishedPtr.Vt)
	}
	if got == publishedPtr {
		t.Fatal("expected MutateEntry to install a writable clone for the published generation")
	}
	// The stored ValidTime is a copy, not the per-ingest norm's pointer.
	if got.Vt == nv.Vt {
		t.Fatal("stored Vt aliases the normalized norm pointer; want a shallow copy")
	}
	nv.Vt.F = "mutated-after-fill"
	if got.Vt.F != "2026-12-01" {
		t.Fatalf("stored Vt aliases norm storage: F=%q", got.Vt.F)
	}
}

// TestNonRealQuoteSkipsRewriteCall verifies that an English/self-worded
// observation tagged ctx="quote", which fails the zh-Hans wording rule,
// does not trigger a rewrite model call inside fixWording before the non-real
// context filter runs: the counting rewriter must be invoked zero times,
// obs_filtered_ctx increments, and no Entry is written.
func TestNonRealQuoteSkipsRewriteCall(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	u, d := buildGoldenUnit(gChatUnit("synth-r1-quote", "dm",
		gLine{n: 1, speaker: "我", body: `合成转述块："This is a quoted line from someone else"`}))
	k := goldenV2Known()
	marker := "This quoted English sentence must not trigger a rewrite call"
	raw := gAnswer(gObs(map[string]any{
		"text":     marker,
		"ctx":      "quote",
		"evidence": gEv(1, "This is a quoted line from someone else"),
	}))

	calls := 0
	var fix rewriter = func(in schema.RewriteInput) (schema.RewriteOutput, bool) {
		calls++
		return schema.RewriteOutput{}, false
	}
	run := &store.Run{ID: "r1-quote-run", Counts: map[string]int{}}
	done := &store.Done{Key: "r1-quote-key", Step: "daily", Prompt: schema.DailyPrompt, Day: u.Day}
	c.ingest(c.builder(u.Day, nil), u, d, []string{"合成Owner"}, k, raw, done, run, fix)

	if calls != 0 {
		t.Fatalf("rewrite rewriter called %d times for a NonReal quote observation; want 0", calls)
	}
	if run.Counts["obs_filtered_ctx"] != 1 {
		t.Fatalf("obs_filtered_ctx=%d want 1 (counts=%v)", run.Counts["obs_filtered_ctx"], run.Counts)
	}
	if run.Counts["wording_asked_again"] != 0 {
		t.Fatalf("wording_asked_again=%d want 0 for the skipped NonReal item", run.Counts["wording_asked_again"])
	}
	if entryWith(c, marker) != nil {
		t.Fatal("NonReal quote observation must not write an Entry")
	}
	foundCode := false
	for _, r := range c.St.S.Rejections {
		if r.Code == obsNonRealContext {
			foundCode = true
		}
	}
	if !foundCode {
		t.Fatal("expected a NON_REAL_CONTEXT rejection record")
	}
}

// TestIngestObservationsNilV2Safe verifies that a nil or short v2 slice
// does not panic at any indexed access, while regular observations still ingest.
func TestIngestObservationsNilV2Safe(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	u, d := buildGoldenUnit(gChatUnit("synth-r1-nil", "dm", gL(1, "合成 R1 安全条目台词")))
	w := c.window(u, d.Shown, nil)
	run := &store.Run{ID: "r1-nil-run", Counts: map[string]int{}}
	done := &store.Done{Key: "r1-nil-key", Step: "daily", Prompt: schema.DailyPrompt, Day: u.Day}
	obs := []schema.Observation{{
		Facet:      "persona",
		Text:       "合成 R1 安全条目",
		Domain:     "work",
		Confidence: "high",
		Impact:     schema.ObsImpact{Moment: "every_turn", Action: "合成助手动作"},
		Evidence:   []schema.Evidence{{N: 1, Quote: "合成 R1 安全条目台词"}},
	}}
	// Must not panic with nil rewritten and nil v2.
	c.ingestObservations(w, u, goldenV2Known(), triage.TierOwn, obs, []string{"合成Owner"}, nil, done, run, nil)
	if entryWith(c, "合成 R1 安全条目") == nil {
		t.Fatal("nil-v2 path should still keep the real observation")
	}

	// A shorter v2 slice than observations is likewise safe.
	run2 := &store.Run{ID: "r1-short-run", Counts: map[string]int{}}
	done2 := &store.Done{Key: "r1-short-key", Step: "daily", Prompt: schema.DailyPrompt, Day: u.Day}
	c.ingestObservations(w, u, goldenV2Known(), triage.TierOwn, obs, []string{"合成Owner"}, nil, done2, run2, []extractObsNorm{})
}

// TestLexiconWholeTermsOnly verifies that under every budget the packed
// lexicon is within the byte cap, valid UTF-8, and every separator item is a
// complete input term — never a truncated half word.
func TestLexiconWholeTermsOnly(t *testing.T) {
	st := &store.State{Contacts: map[string]*entry.Contact{}}
	st.Contacts["person:synth-r1-lx-1"] = &entry.Contact{Person: "person:synth-r1-lx-1", Name: "合成阿尔法", Score: 3}
	st.Contacts["person:synth-r1-lx-2"] = &entry.Contact{Person: "person:synth-r1-lx-2", Name: "合成贝塔", Score: 3}
	st.Contacts["person:synth-r1-lx-3"] = &entry.Contact{Person: "person:synth-r1-lx-3", Name: "合成伽马", Score: 3}
	whole := map[string]bool{"合成阿尔法": true, "合成贝塔": true, "合成伽马": true}

	for _, budget := range []int{15, 18, 33, 40, 51, 60, 1024} {
		lex := buildRecordingLexicon(st, budget)
		if n := len([]byte(lex)); n > budget {
			t.Fatalf("budget %d: lexicon %q is %d bytes, exceeds cap", budget, lex, n)
		}
		if !utf8.ValidString(lex) {
			t.Fatalf("budget %d: lexicon is not valid UTF-8: %q", budget, lex)
		}
		for _, item := range strings.Split(lex, recordingLexSeparator) {
			if item == "" {
				continue
			}
			if !whole[item] {
				t.Fatalf("budget %d: separator item %q is not a whole input term (lex=%q)", budget, item, lex)
			}
		}
	}

	// Exact boundary packing for the equal-weight text-sorted order
	// (合成伽马 < 合成贝塔 < 合成阿尔法 by UTF-8 byte order): budget 33 fits the
	// first two whole terms plus one separator exactly (15 + 3 + 15).
	if got := buildRecordingLexicon(st, 33); got != "合成伽马、合成贝塔" {
		t.Fatalf("boundary packing = %q, want %q", got, "合成伽马、合成贝塔")
	}

	// Degenerate first-term-oversize fallback: rune-safe prefix, capped and
	// valid UTF-8 (the default 1024-byte budget never hits this for normal contact names).
	big := &store.State{Contacts: map[string]*entry.Contact{}}
	big.Contacts["person:synth-r1-big"] = &entry.Contact{
		Person: "person:synth-r1-big", Name: "合成联系人名称甲乙丙丁", Score: 1,
	}
	prefix := buildRecordingLexicon(big, 10)
	if prefix == "" || len([]byte(prefix)) > 10 || !utf8.ValidString(prefix) {
		t.Fatalf("degenerate fallback bad: %q bytes=%d valid=%v", prefix, len([]byte(prefix)), utf8.ValidString(prefix))
	}
}
