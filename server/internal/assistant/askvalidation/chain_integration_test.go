package askvalidation

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/decisionbrief"
)

// TestRealParseAndBriefCombineInOneCall exercises the exact production join the root tool uses: askvalidation.Parse
// plus the real decisionbrief.Policy findings, combined once. A single owner-decision call that also carries
// independent argument defects must return the parser items and every brief item together, so the model retries once.
func TestRealParseAndBriefCombineInOneCall(t *testing.T) {
	big := strings.Repeat("é", 9000) // 18000 UTF-8 bytes > 16384
	raw := json.RawMessage(`{"decision_scope":"owner","why_owner":"priority","questions":[` +
		`{"question":"Same?","body":"` + big + `","options":[{"label":"Yes"},{"label":"No"}]},` +
		`{"question":" Same? ","options":[{"label":"Yes"},{"label":"No"}]}]}`)

	a, _, _, report := Parse(raw, time.Now())
	if report.Len() == 0 {
		t.Fatal("expected argument findings")
	}
	brief := decisionbrief.Policy{}.CheckAskUserFindings(raw, a.DecisionScope, a.OwnerAction)
	if len(brief) == 0 {
		t.Fatal("expected decision-brief findings for an owner decision")
	}
	err := Combine(report, brief)
	if err == nil {
		t.Fatal("expected a combined error")
	}
	text := err.Error()
	for _, want := range []string{
		"at most 16384 UTF-8 bytes", // parser: body
		"题干完全一样",                    // parser: duplicate question (i18n leaf)
		"prior_decision",            // brief
		"new_context",               // brief
		"questions[0].recommend",    // brief
		"fix every item below in this single retry",
		"Required combo for an owner decision", // mode hint
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("combined error missing %q:\n%s", want, text)
		}
	}
}

// TestRealInternalConflictBriefExempt pins the mode rule: an internal-scoped call with a redline owner reason is a
// parser conflict, and the brief gate is exempt for internal calls, so the combined error carries the conflict only
// (plus any other parser items), not spurious brief fields.
func TestRealInternalConflictBriefExempt(t *testing.T) {
	raw := json.RawMessage(`{"decision_scope":"internal","why_owner":"irreversible","questions":[{"question":"Q?"}]}`)
	a, _, _, report := Parse(raw, time.Now())
	brief := decisionbrief.Policy{}.CheckAskUserFindings(raw, a.DecisionScope, a.OwnerAction)
	if len(brief) != 0 {
		t.Fatalf("internal call must be brief-exempt, got %v", brief)
	}
	err := Combine(report, brief)
	if !strings.Contains(err.Error(), "cannot be labelled internal") {
		t.Fatalf("want internal/owner conflict, got %v", err)
	}
	if strings.Contains(err.Error(), "prior_decision") {
		t.Fatalf("internal conflict must not demand owner brief fields: %v", err)
	}
}
