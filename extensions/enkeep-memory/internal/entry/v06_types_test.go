package entry

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestV06EntryLegacyJSONCompatibility(t *testing.T) {
	// Legacy 0.5.4 Entry snapshot JSON without any v0.6 fields.
	legacyJSON := `{
		"id": "i-legacy-054",
		"facet": "interaction",
		"grain": "action",
		"text": "Check the rain gauge before watering the beds",
		"impact": {"moment": "report", "action": "check the rain gauge"},
		"evidence": [{"source": "S1", "ref": "chats/demo-1", "day": "2026-11-10", "role": "user", "quote": "check the gauge first"}],
		"first": "2026-11-10",
		"last": "2026-11-12",
		"count": 2,
		"active_days": ["2026-11-10", "2026-11-12"],
		"status": "stable",
		"origin": "behavior",
		"memory_class": "ops_runbook",
		"updated": "2026-11-12T00:00:00Z",
		"clock": "guardrail",
		"ledger_ref": "lr-0123456789"
	}`

	var e Entry
	if err := json.Unmarshal([]byte(legacyJSON), &e); err != nil {
		t.Fatalf("unmarshal legacy 0.5.4 entry failed: %v", err)
	}
	if e.ID != "i-legacy-054" || e.MemoryClass != ClassOpsRunbook || e.MemoryClassV06 != "" {
		t.Fatalf("unexpected decoded legacy entry: id=%q class=%q classV06=%q", e.ID, e.MemoryClass, e.MemoryClassV06)
	}
	if e.EffectiveMemoryClass() != ClassOpsRunbook {
		t.Fatalf("EffectiveMemoryClass = %q, want %q", e.EffectiveMemoryClass(), ClassOpsRunbook)
	}
	if len(e.ObservedSceneTypes) != 0 || len(e.ObservedUserWeeks) != 0 {
		t.Fatalf("legacy entry unexpectedly populated v0.6 slices: scenes=%v weeks=%v", e.ObservedSceneTypes, e.ObservedUserWeeks)
	}

	// Re-marshaling a legacy entry must omit all unset v0.6 omitempty keys.
	out, err := json.Marshal(&e)
	if err != nil {
		t.Fatalf("marshal legacy entry failed: %v", err)
	}
	raw := string(out)
	for _, key := range []string{"memory_class_v06", "observed_scene_types", "observed_user_weeks"} {
		if strings.Contains(raw, `"`+key+`"`) {
			t.Fatalf("re-marshaled legacy entry unexpectedly emitted %q: %s", key, raw)
		}
	}
}

func TestV06EntryForwardCompatibleMemoryClassIsolation(t *testing.T) {
	// Forward compatibility: v0.6 writes refined classification to MemoryClassV06 while keeping MemoryClass=ClassOpsRunbook
	// so a 0.5.4 reader never loses ops_runbook gating on rollback.
	e := &Entry{
		ID:                 "t-env-proc-1",
		Facet:              Workflow,
		Grain:              Action,
		Text:               "Restart demo-worker via /opt/demo-svc/run.sh --port 9091",
		Impact:             Impact{Moment: "use_object", Action: "use service script"},
		Evidence:           []Evidence{{Source: SrcAgent, Ref: "agents/demo/s1", Day: "2026-11-18"}},
		First:              "2026-11-18",
		Last:               "2026-11-18",
		Count:              1,
		Status:             Stable,
		Origin:             Behavior,
		MemoryClass:        ClassOpsRunbook,
		MemoryClassV06:     ClassEnvProcedure,
		ObservedSceneTypes: []string{"agent_workflow", "assistant_chat"},
		ObservedUserWeeks:  []string{"2026-W47"},
		Updated:            "2026-11-18T00:00:00Z",
	}

	if e.EffectiveMemoryClass() != ClassEnvProcedure {
		t.Fatalf("EffectiveMemoryClass = %q, want %q", e.EffectiveMemoryClass(), ClassEnvProcedure)
	}
	if !ClassifyOpsRunbook(e) {
		t.Fatal("legacy ClassifyOpsRunbook must still recognize MemoryClass=ClassOpsRunbook")
	}

	b, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("marshal v0.6 entry failed: %v", err)
	}

	// Simulate a 0.5.4 reader decoding only legacy fields.
	var legacyView struct {
		ID          string      `json:"id"`
		MemoryClass MemoryClass `json:"memory_class"`
	}
	if err := json.Unmarshal(b, &legacyView); err != nil {
		t.Fatalf("0.5.4 reader failed to decode v0.6 entry: %v", err)
	}
	if legacyView.MemoryClass != ClassOpsRunbook {
		t.Fatalf("0.5.4 reader saw memory_class=%q, want %q", legacyView.MemoryClass, ClassOpsRunbook)
	}

	// Full v0.6 round-trip preserves all new fields.
	var decoded Entry
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatalf("v0.6 round-trip decode failed: %v", err)
	}
	if decoded.MemoryClass != ClassOpsRunbook || decoded.MemoryClassV06 != ClassEnvProcedure {
		t.Fatalf("round-trip classes mismatch: legacy=%q v06=%q", decoded.MemoryClass, decoded.MemoryClassV06)
	}
	if !slices.Equal(decoded.ObservedSceneTypes, []string{"agent_workflow", "assistant_chat"}) {
		t.Fatalf("round-trip ObservedSceneTypes = %v", decoded.ObservedSceneTypes)
	}
	if !slices.Equal(decoded.ObservedUserWeeks, []string{"2026-W47"}) {
		t.Fatalf("round-trip ObservedUserWeeks = %v", decoded.ObservedUserWeeks)
	}
	if ClassWorkflowPolicy != "workflow_policy" || ClassEnvProcedure != "env_procedure" {
		t.Fatalf("unexpected v0.6 MemoryClass constants: %q / %q", ClassWorkflowPolicy, ClassEnvProcedure)
	}
}

func TestV06DerivedAliasAndLineageTombstone(t *testing.T) {
	// PersonPortraitExport backward compatibility: legacy JSON without derived_aliases omits the key on re-marshal.
	legacyPerson := `{"person":"person:p1","name":"SynthPol Proxley","portrait_tier":"focus"}`
	var p PersonPortraitExport
	if err := json.Unmarshal([]byte(legacyPerson), &p); err != nil {
		t.Fatalf("unmarshal legacy PersonPortraitExport failed: %v", err)
	}
	if len(p.DerivedAliases) != 0 {
		t.Fatalf("expected no derived aliases on legacy person, got %+v", p.DerivedAliases)
	}
	pb, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(pb), `"derived_aliases"`) {
		t.Fatalf("legacy PersonPortraitExport unexpectedly emitted derived_aliases: %s", pb)
	}

	// Populated DerivedAliases round-trips cleanly without touching Aliases.
	p.DerivedAliases = []DerivedAlias{{Token: "SProxley", From: "graph_extract", Evidence: "node:p1"}}
	pb2, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var p2 PersonPortraitExport
	if err := json.Unmarshal(pb2, &p2); err != nil {
		t.Fatal(err)
	}
	if len(p2.Aliases) != 0 || len(p2.DerivedAliases) != 1 || p2.DerivedAliases[0].Token != "SProxley" || p2.DerivedAliases[0].From != "graph_extract" {
		t.Fatalf("unexpected DerivedAliases round-trip: %+v", p2)
	}

	// LineageTombstone sorts & deduplicates EvidenceIDs and matches by LedgerRef or EvidenceID overlap.
	ts := NewLineageTombstone(" lg-0123456789 ", []string{"i-b", " i-a ", "i-b", ""}, "2026-12-01", "user_rejected")
	if ts.Empty() {
		t.Fatal("non-empty tombstone reported Empty")
	}
	if ts.LedgerRef != "lg-0123456789" || !slices.Equal(ts.EvidenceIDs, []string{"i-a", "i-b"}) {
		t.Fatalf("unexpected canonical tombstone: %+v", ts)
	}
	if !ts.MatchesLineage("lg-0123456789", nil) {
		t.Fatal("tombstone should match by LedgerRef")
	}
	if !ts.MatchesLineage("", []string{"i-x", "i-b"}) {
		t.Fatal("tombstone should match by EvidenceID overlap")
	}
	if ts.MatchesLineage("lg-other", []string{"i-x"}) {
		t.Fatal("tombstone matched unrelated lineage")
	}
	if !(LineageTombstone{}).Empty() {
		t.Fatal("zero LineageTombstone should report Empty")
	}

	tb, err := json.Marshal(ts)
	if err != nil {
		t.Fatal(err)
	}
	var decodedTS LineageTombstone
	if err := json.Unmarshal(tb, &decodedTS); err != nil {
		t.Fatal(err)
	}
	if decodedTS.LedgerRef != ts.LedgerRef || !slices.Equal(decodedTS.EvidenceIDs, ts.EvidenceIDs) || decodedTS.MarkedAt != "2026-12-01" || decodedTS.Reason != "user_rejected" {
		t.Fatalf("tombstone round-trip mismatch: %+v", decodedTS)
	}
}
