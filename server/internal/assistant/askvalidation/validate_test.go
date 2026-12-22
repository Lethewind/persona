package askvalidation

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

func parseForTest(t *testing.T, raw string) (Call, *Report) {
	t.Helper()
	a, _, _, r := Parse(json.RawMessage(raw), time.Now())
	return a, r
}

func wantAll(t *testing.T, err error, wants ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error containing %v, got nil", wants)
	}
	text := err.Error()
	for _, w := range wants {
		if !strings.Contains(text, w) {
			t.Fatalf("error %q missing %q", text, w)
		}
	}
}

// The live 7ec20f16 chain: the first call omitted decision_scope, then collided internal with why_owner, then an
// owner call lacked why_owner, and only later did the decision-brief fields surface. One Parse must report the whole
// independent set at once so a single retry passes.
func TestParseAggregatesTheFourCollisionChain(t *testing.T) {
	// 1. Bare execution question defaults cleanly to internal scope without failing.
	a, r := parseForTest(t, `{"questions":[{"question":"Proceed?","options":[{"label":"Yes"},{"label":"No"}]}]}`)
	if r.Len() != 0 || a.DecisionScope != "internal" {
		t.Fatalf("bare call findings = %d (%v), scope=%q; want 0 and internal", r.Len(), r.Err(), a.DecisionScope)
	}

	// 2. internal + non-redline why_owner normalizes cleanly to owner; internal + redline is still refused.
	a, r = parseForTest(t, `{"decision_scope":"internal","why_owner":"priority","questions":[{"question":"Q?","options":[{"label":"A"}]}]}`)
	if r.Len() != 0 || a.DecisionScope != "owner" {
		t.Fatalf("non-redline internal+priority findings = %d (%v), scope=%q; want 0 and owner", r.Len(), r.Err(), a.DecisionScope)
	}
	_, r = parseForTest(t, `{"decision_scope":"internal","why_owner":"irreversible","questions":[{"question":"Q?","options":[{"label":"A"}]}]}`)
	wantAll(t, r.Err(), "an owner reason or personal action cannot be labelled internal")

	// 3. owner-style call with an unknown why_owner and a bad owner_action: both enumerated.
	_, r = parseForTest(t, `{"decision_scope":"owner","why_owner":"nope","owner_action":"voodoo","questions":[{"question":"Q?"}]}`)
	wantAll(t, r.Err(), "why_owner is one of", "owner_action must name")

	// 4. The full collision combination: internal scope with a redline reason AND a grants_execute option, an oversized
	// body and a duplicate question text — every independent item in one error.
	big := strings.Repeat("é", 9000) // 18000 UTF-8 bytes > 16384
	raw := `{"decision_scope":"internal","why_owner":"irreversible","questions":[` +
		`{"question":"Same?","body":"` + big + `","options":[{"label":"Run","grants_execute":true}]},` +
		`{"question":" Same? ","options":[{"label":"Run"}]}]}`
	_, r = parseForTest(t, raw)
	wantAll(t, r.Err(),
		"cannot be labelled internal",
		"grants_execute cannot be combined with spending, a personal/unlock action",
		"at most 16384 UTF-8 bytes",
		"题干完全一样")
	if r.Len() != 4 {
		t.Fatalf("expected 4 aggregated findings, got %d: %v", r.Len(), r.Err())
	}

	// 5. An invalid scope value is reported precisely without a redundant mode-combination demand.
	_, r = parseForTest(t, `{"decision_scope":"sideways","questions":[{"question":"Q?"}]}`)
	wantAll(t, r.Err(), "decision_scope must be internal or owner")
	if r.Len() != 1 {
		t.Fatalf("invalid scope alone should be 1 finding, got %d: %v", r.Len(), r.Err())
	}
}

func TestParseInternalOwnerConflictAndGrants(t *testing.T) {
	// A grants_execute option on an internal question is refused with the ownerwait safety reason.
	_, r := parseForTest(t, `{"decision_scope":"internal","questions":[{"question":"Q?","options":[{"label":"Run","grants_execute":true}]}]}`)
	wantAll(t, r.Err(), "grants_execute on an option requires an owner-facing question")

	// grants_execute with a personal action is the spending/personal laundering refusal.
	_, r = parseForTest(t, `{"owner_action":"login","questions":[{"question":"Q?","options":[{"label":"Run","grants_execute":true}]}]}`)
	wantAll(t, r.Err(), "grants_execute cannot be combined with spending, a personal/unlock action")

	// A valid internal grants-less question has no argument findings.
	_, r = parseForTest(t, `{"decision_scope":"internal","questions":[{"question":"Q?","options":[{"label":"A"}]}]}`)
	if err := r.Err(); err != nil {
		t.Fatalf("valid internal call rejected: %v", err)
	}
}

func TestParseDeadlineAndDefaultConflictsAggregate(t *testing.T) {
	// A reversible default on a personal action is refused alongside the deadline's missing reversibility is not
	// reachable here because reversibility is explicit; the default-combination gate fires.
	_, r := parseForTest(t, `{"decision_scope":"owner","owner_action":"login","deadline":"2h","reversible":true,`+
		`"questions":[{"question":"Q?","recommend":"a","options":[{"label":"a"},{"label":"b"}]}]}`)
	wantAll(t, r.Err(), "cannot take a default")

	// A legal deadline without reversibility is refused (ReadDeadline stops at the missing flag).
	_, r = parseForTest(t, `{"decision_scope":"internal","deadline":"2h","questions":[{"question":"Q?"}]}`)
	wantAll(t, r.Err(), "say whether the decision can be undone")

	// An unknown deadline shape reports the format error precisely.
	_, r = parseForTest(t, `{"decision_scope":"internal","deadline":"tomorrow","questions":[{"question":"Q?"}]}`)
	wantAll(t, r.Err(), "give a duration such as 2h")

	// A bad recommend with a valid deadline/reversibility is the per-question label check.
	_, r = parseForTest(t, `{"decision_scope":"internal","deadline":"2h","reversible":false,"questions":[{"question":"Q?","recommend":"nope","options":[{"label":"a"}]}]}`)
	wantAll(t, r.Err(), `deadline: question "Q?" needs recommend`)
}

func TestParseBodyDuplicateContextViewAndEncoding(t *testing.T) {
	_, r := parseForTest(t, `{"questions":[{"question":"A","body":"`+strings.Repeat("x", 17000)+`"}]}`)
	wantAll(t, r.Err(), "at most 16384 UTF-8 bytes")

	_, r = parseForTest(t, `{"why_owner":"priority","context_view":{"fallback":"Missing layout"},"questions":[{"question":"Q?"}]}`)
	wantAll(t, r.Err(), "context_view")

	// Duplicate text keeps the i18n key's rendered message and remains a leaf error (single finding verbatim).
	_, r = parseForTest(t, `{"why_owner":"priority","questions":[{"question":"Same"},{"question":" Same "}]}`)
	err := r.Err()
	if err == nil || !strings.Contains(err.Error(), i18n.Err("hub-hub.duplicate_question").Error()) {
		t.Fatalf("duplicate error = %v, want %q", err, i18n.Err("hub-hub.duplicate_question").Error())
	}
}

func TestParseMalformedJSONIsSingleWrappedFinding(t *testing.T) {
	_, _, _, r := Parse(json.RawMessage(`{not json`), time.Now())
	wantAll(t, r.Err(), "ask_user arguments")
	if r.Len() != 1 {
		t.Fatalf("malformed JSON should be one finding, got %d", r.Len())
	}
}

func TestSingleFindingStaysVerbatim(t *testing.T) {
	// Backward compatibility: a lone specific refusal is the original error, not the aggregate wrapper.
	_, r := parseForTest(t, `{"decision_scope":"owner","why_owner":"bogus","questions":[{"question":"Q?"}]}`)
	err := r.Err()
	if _, ok := err.(*AggregateError); ok {
		t.Fatalf("single finding must not be wrapped: %T %v", err, err)
	}
	wantAll(t, err, "why_owner is one of")
}

func TestInvalidScopeReportsExactError(t *testing.T) {
	// An invalid scope is reported cleanly as a single finding.
	_, r := parseForTest(t, `{"decision_scope":"bogus","questions":[{"question":"Q?"}]}`)
	err := r.Err()
	wantAll(t, err, "decision_scope must be internal or owner")
	if r.Len() != 1 {
		t.Fatalf("findings = %d, want 1: %v", r.Len(), err)
	}
}

func TestCombineMergesParserAndBrief(t *testing.T) {
	// Simulate the live chain: parser sees the internal/redline conflict; the brief gate also has findings.
	// Combine must return both stages in one error with the mode hint.
	_, _, _, report := Parse(json.RawMessage(`{"decision_scope":"internal","why_owner":"irreversible","questions":[{"question":"Q?","options":[{"label":"A"}]}]}`), time.Now())
	briefLeaf := errors.New("owner decision is missing required context: prior_decision; new_context; questions[0].recommend")
	err := Combine(report, []error{briefLeaf})
	wantAll(t, err,
		"cannot be labelled internal",
		"prior_decision",
		"new_context",
		"fix every item below in this single retry",
		"Required combo for execution")
	if !errors.Is(err, briefLeaf) {
		t.Fatal("brief leaf must remain reachable via errors.Is")
	}
}

func TestCombineBriefAlwaysHintsButKeepsLeaves(t *testing.T) {
	briefLeaf := errors.New("questions[0].recommend must be the exact label of one of its options, so the card can mark it")
	err := CombineBrief("owner hint", []error{briefLeaf})
	wantAll(t, err, "exact label", "owner hint")
	if !errors.Is(err, briefLeaf) {
		t.Fatal("the brief leaf must survive aggregation for stale-schema classification")
	}
}

func TestAggregateUnwrapPreservesLeaves(t *testing.T) {
	// Two independent defects (internal/redline conflict + an unsafe grants_execute) make an aggregate.
	_, r := parseForTest(t, `{"decision_scope":"internal","why_owner":"irreversible","questions":[{"question":"Q?","options":[{"label":"Run","grants_execute":true}]}]}`)
	if r.Len() != 2 {
		t.Fatalf("findings = %d, want 2: %v", r.Len(), r.Err())
	}
	err := r.Err()
	agg, ok := err.(*AggregateError)
	if !ok {
		t.Fatalf("want aggregate, got %T", err)
	}
	if len(agg.Unwrap()) != r.Len() {
		t.Fatalf("unwrap leaves %d != findings %d", len(agg.Unwrap()), r.Len())
	}
}
