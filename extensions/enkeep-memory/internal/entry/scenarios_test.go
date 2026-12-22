package entry

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestScenarioClosedSetAndNormalization(t *testing.T) {
	if len(Scenarios) != 14 {
		t.Fatalf("Scenarios has %d codes, want 14", len(Scenarios))
	}
	seen := make(map[string]bool)
	for _, code := range Scenarios {
		if !IsValidScenarioCode(code) {
			t.Errorf("listed scenario %q is not canonical", code)
		}
		if seen[code] {
			t.Errorf("duplicate scenario code %q", code)
		}
		seen[code] = true
	}

	if !ValidScenarioTag("review") || !ValidScenarioTag("验收") {
		t.Fatal("generic scenario retrieval words must map to canonical codes")
	}
	if ValidScenarioTag("not_a_closed_scenario") {
		t.Fatal("unknown scenario tag passed validation")
	}
	if err := ValidateScenarioTags([]string{ScenarioDispatch, ScenarioReport, ScenarioSchedule}); err == nil {
		t.Fatal("three scenario tags must fail validation")
	}

	got := NormalizeScenarioTags([]string{" review ", "评审", "review", "unknown", ScenarioSchedule, ScenarioConfigOps})
	want := []string{ScenarioCodeReview, ScenarioSchedule}
	if !slices.Equal(got, want) {
		t.Fatalf("NormalizeScenarioTags = %v, want %v", got, want)
	}

	words := ScenarioSubjects([]string{ScenarioVerifyGate})
	for _, wantWord := range []string{"验收", "检查", "verify"} {
		if !slices.Contains(words, wantWord) {
			t.Errorf("ScenarioSubjects(verify_gate) = %v, missing %q", words, wantWord)
		}
	}
}

func TestEntryScenarioTagsFromFlags(t *testing.T) {
	flags := []string{
		"unrelated",
		"scenario-report",
		"scenario:",
		"scenario:   ",
		" scenario:report ",
		"scenario:report",
		"scenario:评审",
		"scenario:unknown",
		"scenario:schedule",
		"scenario:config_ops",
	}
	got := EntryScenarioTags(flags)
	want := []string{ScenarioReport, ScenarioCodeReview}
	if !slices.Equal(got, want) {
		t.Fatalf("EntryScenarioTags = %v, want %v", got, want)
	}

	if got := EntryScenarioTags([]string{"scenario:dispatch"}); !slices.Equal(got, []string{ScenarioDispatch}) {
		t.Fatalf("single canonical flag = %v, want [%s]", got, ScenarioDispatch)
	}
	if got := EntryScenarioTags(nil); len(got) != 0 {
		t.Fatalf("EntryScenarioTags(nil) = %v, want no tags", got)
	}
}

func TestSetMergeAndDeriveEntryScenarioTags(t *testing.T) {
	base := []string{"keep_garden_flag", "scenario:report", "other_library_flag"}
	replaced := SetEntryScenarioTags(base, []string{"verify_gate", "评审", "schedule"})
	wantReplaced := []string{"keep_garden_flag", "other_library_flag", "scenario:verify_gate", "scenario:code_review"}
	if !slices.Equal(replaced, wantReplaced) {
		t.Fatalf("SetEntryScenarioTags = %v, want %v", replaced, wantReplaced)
	}

	merged, added := MergeEntryScenarioTags(
		[]string{"keep_bakery_flag", "scenario:verify_gate"},
		[]string{"scenario:verify_gate", "scenario:config_ops", "scenario:report"},
	)
	if !slices.Equal(added, []string{"scenario:config_ops"}) {
		t.Fatalf("MergeEntryScenarioTags added = %v, want [scenario:config_ops]", added)
	}
	if !slices.Equal(merged, []string{"keep_bakery_flag", "scenario:verify_gate", "scenario:config_ops"}) {
		t.Fatalf("MergeEntryScenarioTags merged = %v", merged)
	}

	// Already at MaxScenarioTags -> strict no-op.
	full := []string{"scenario:verify_gate", "scenario:config_ops"}
	unchanged, noneAdded := MergeEntryScenarioTags(full, []string{"scenario:report"})
	if len(noneAdded) != 0 || !slices.Equal(unchanged, full) {
		t.Fatalf("full merge mutated flags: merged=%v added=%v", unchanged, noneAdded)
	}

	if got := ScenarioCodeFromMoment("reply_person"); got != ScenarioExternalComm {
		t.Fatalf("ScenarioCodeFromMoment(reply_person) = %q, want %q", got, ScenarioExternalComm)
	}
	if got := MomentFromScenarioTags([]string{ScenarioVerifyGate, ScenarioReport}); got != "report" {
		t.Fatalf("MomentFromScenarioTags = %q, want report", got)
	}

	// DeriveEntryScenarioTags prefers explicit flags and falls back to Impact.Moment.
	flagged := &Entry{Flags: []string{"scenario:doc_format"}, Impact: Impact{Moment: "report"}}
	if got := DeriveEntryScenarioTags(flagged); !slices.Equal(got, []string{ScenarioDocFormat}) {
		t.Fatalf("DeriveEntryScenarioTags(flagged) = %v, want [doc_format]", got)
	}
	momentOnly := &Entry{Impact: Impact{Moment: "task_start"}}
	if got := DeriveEntryScenarioTags(momentOnly); !slices.Equal(got, []string{ScenarioTaskStart}) {
		t.Fatalf("DeriveEntryScenarioTags(momentOnly) = %v, want [task_start]", got)
	}
	if got := DeriveEntryScenarioTags(nil); got != nil {
		t.Fatalf("DeriveEntryScenarioTags(nil) = %v, want nil", got)
	}
}

func TestResidentLedgerItemRecallFieldsStayOmitempty(t *testing.T) {
	// The compatibility contract is covered by the struct tags themselves: a
	// zero item must serialize without any of the additive recall fields.
	item := ResidentLedgerItem{ID: "lr-synthetic", Status: LedgerStatusProposed, Text: "Verify the synthetic fixture."}
	b, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"recall_qualified", "visibility_tier", "backing_facet", "situation", "action", "scenario_tags"} {
		if strings.Contains(string(b), key) {
			t.Errorf("zero resident item JSON contains %q: %s", key, b)
		}
	}
}
