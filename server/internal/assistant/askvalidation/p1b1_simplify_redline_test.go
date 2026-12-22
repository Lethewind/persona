package askvalidation

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestP1B1BareQuestionDefaultsToInternalScope(t *testing.T) {
	raw := json.RawMessage(`{"questions":[{"question":"Use table-driven tests?","options":[{"label":"Yes"},{"label":"No"}]}]}`)
	a, _, _, r := Parse(raw, time.Now())
	if err := r.Err(); err != nil {
		t.Fatalf("bare execution question should default to internal scope without error, got: %v", err)
	}
	if a.DecisionScope != "internal" {
		t.Fatalf("DecisionScope = %q, want %q", a.DecisionScope, "internal")
	}
}

func TestP1B1NonRedlineWhyOwnerWithInternalScopeNormalizesToOwner(t *testing.T) {
	raw := json.RawMessage(`{"decision_scope":"internal","why_owner":"priority","questions":[{"question":"Which task first?","options":[{"label":"A"},{"label":"B"}]}]}`)
	a, _, _, r := Parse(raw, time.Now())
	if err := r.Err(); err != nil {
		t.Fatalf("non-redline why_owner with internal scope should normalize to owner, got: %v", err)
	}
	if a.DecisionScope != "owner" {
		t.Fatalf("DecisionScope = %q, want %q", a.DecisionScope, "owner")
	}
	stored, _, err := StoredInput(raw, a, Deadline{}, time.Now(), time.Minute)
	if err != nil {
		t.Fatalf("StoredInput: %v", err)
	}
	var persisted struct {
		DecisionScope string `json:"decision_scope"`
		WhyOwner      string `json:"why_owner"`
	}
	if err := json.Unmarshal(stored, &persisted); err != nil || persisted.DecisionScope != "owner" {
		t.Fatalf("StoredInput did not sync normalized decision_scope: %s (%v)", stored, err)
	}
	// Explicit decision_scope=owner without why_owner gets a default owner classification without rejecting.
	ownerBare := json.RawMessage(`{"decision_scope":"owner","questions":[{"question":"Which option?","options":[{"label":"A"},{"label":"B"}]}]}`)
	a2, _, _, r2 := Parse(ownerBare, time.Now())
	if err := r2.Err(); err != nil || a2.WhyOwner != "only_owner_knows" {
		t.Fatalf("bare owner scope err=%v why_owner=%q, want nil and only_owner_knows", err, a2.WhyOwner)
	}
	stored2, _, err := StoredInput(ownerBare, a2, Deadline{}, time.Now(), time.Minute)
	if err != nil || json.Unmarshal(stored2, &persisted) != nil || persisted.WhyOwner != "only_owner_knows" {
		t.Fatalf("StoredInput did not sync defaulted why_owner: %s (%v)", stored2, err)
	}
}

func TestP1B1ReversibleVisibleToOthersAllowsDeadlineDefault(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	raw := json.RawMessage(`{"why_owner":"visible_to_others","deadline":"5m","reversible":true,"questions":[{"question":"Post reversible draft comment?","recommend":"Post draft","options":[{"label":"Post draft"},{"label":"Skip"}]}]}`)
	_, _, dl, r := Parse(raw, now)
	if err := r.Err(); err != nil {
		t.Fatalf("reversible visible_to_others deadline should be allowed, got: %v", err)
	}
	if dl.At.IsZero() || !dl.Reversible || len(dl.Recommends) != 1 || dl.Recommends[0] != "Post draft" {
		t.Fatalf("unexpected deadline: %+v", dl)
	}
}

func TestP1B1RoutineOwnerAskDoesNotRequireBureaucraticBriefFields(t *testing.T) {
	raw := json.RawMessage(`{"why_owner":"priority","questions":[{"question":"Proceed with plan A?","recommend":"Plan A","options":[{"label":"Plan A"},{"label":"Plan B"}]}]}`)
	a, _, _, r := Parse(raw, time.Now())
	if err := Check(context.Background(), raw, a, r, func() error { return nil }); err != nil {
		t.Fatalf("routine owner ask without prior_decision/new_context should pass Check, got: %v", err)
	}
}

func TestP1B1RedlinesRemainStrictlyBlocked(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "bare_private_key_cue_never_defaults_to_internal",
			raw:  `{"questions":[{"question":"Please paste your 1Password private key to unlock","options":[{"label":"Done"}]}]}`,
			want: "owner_action=personal_unlock",
		},
		{
			name: "bare_cn_private_key_cue_never_defaults_to_internal",
			raw:  `{"questions":[{"question":"请提供私钥以完成解锁","options":[{"label":"好"}]}]}`,
			want: "owner_action=personal_unlock",
		},
		{
			name: "personal_unlock_labelled_internal_refused",
			raw:  `{"decision_scope":"internal","owner_action":"personal_unlock","questions":[{"question":"Unlock vault?","options":[{"label":"Done"}]}]}`,
			want: "cannot be labelled internal",
		},
		{
			name: "second_factor_labelled_internal_refused",
			raw:  `{"decision_scope":"internal","owner_action":"second_factor","questions":[{"question":"Approve 2FA?","options":[{"label":"Done"}]}]}`,
			want: "cannot be labelled internal",
		},
		{
			name: "spending_labelled_internal_refused",
			raw:  `{"decision_scope":"internal","owner_action":"spending","questions":[{"question":"Pay $50?","options":[{"label":"Pay"}]}]}`,
			want: "cannot be labelled internal",
		},
		{
			name: "irreversible_labelled_internal_refused",
			raw:  `{"decision_scope":"internal","why_owner":"irreversible","questions":[{"question":"Drop prod DB?","options":[{"label":"Drop"}]}]}`,
			want: "cannot be labelled internal",
		},
		{
			name: "visible_to_others_labelled_internal_refused",
			raw:  `{"decision_scope":"internal","why_owner":"visible_to_others","questions":[{"question":"Post publicly?","options":[{"label":"Post"}]}]}`,
			want: "cannot be labelled internal",
		},
		{
			name: "personal_unlock_cannot_take_deadline_default",
			raw:  `{"owner_action":"personal_unlock","deadline":"5m","reversible":true,"questions":[{"question":"Unlock?","recommend":"Yes","options":[{"label":"Yes"}]}]}`,
			want: "cannot take a default",
		},
		{
			name: "second_factor_cannot_take_deadline_default",
			raw:  `{"owner_action":"second_factor","deadline":"5m","reversible":true,"questions":[{"question":"2FA?","recommend":"Yes","options":[{"label":"Yes"}]}]}`,
			want: "cannot take a default",
		},
		{
			name: "spending_cannot_take_deadline_default",
			raw:  `{"owner_action":"spending","deadline":"5m","reversible":true,"questions":[{"question":"Buy?","recommend":"Yes","options":[{"label":"Yes"}]}]}`,
			want: "cannot take a default",
		},
		{
			name: "login_cannot_take_deadline_default",
			raw:  `{"owner_action":"login","deadline":"5m","reversible":true,"questions":[{"question":"Sign in?","recommend":"Yes","options":[{"label":"Yes"}]}]}`,
			want: "cannot take a default",
		},
		{
			name: "irreversible_cannot_take_deadline_default",
			raw:  `{"why_owner":"irreversible","deadline":"5m","reversible":true,"questions":[{"question":"Delete prod?","recommend":"Delete","options":[{"label":"Delete"},{"label":"Keep"}]}]}`,
			want: "cannot take a default",
		},
		{
			name: "grants_execute_cannot_launder_spending",
			raw:  `{"owner_action":"spending","questions":[{"question":"Pay?","options":[{"label":"Pay","grants_execute":true}]}]}`,
			want: "grants_execute cannot be combined",
		},
		{
			name: "grants_execute_cannot_launder_personal_unlock",
			raw:  `{"owner_action":"personal_unlock","questions":[{"question":"Unlock?","options":[{"label":"Unlock","grants_execute":true}]}]}`,
			want: "grants_execute cannot be combined",
		},
		{
			name: "grants_execute_cannot_launder_irreversible",
			raw:  `{"why_owner":"irreversible","questions":[{"question":"Drop DB?","options":[{"label":"Drop","grants_execute":true}]}]}`,
			want: "grants_execute cannot be combined",
		},
		{
			name: "grants_execute_cannot_launder_bare_default_internal",
			raw:  `{"questions":[{"question":"Run write?","options":[{"label":"Run","grants_execute":true}]}]}`,
			want: "grants_execute on an option requires an owner-facing question",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, r := Parse(json.RawMessage(tc.raw), now)
			err := r.Err()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse(%s) err = %v, want substring %q", tc.name, err, tc.want)
			}
		})
	}
}

func TestP1B1CheckStillRejectsMismatchedRecommendAndIrreversibleMissingBrief(t *testing.T) {
	// Mismatched recommend label on a routine owner ask must still be caught so the card does not mis-mark.
	badRec := json.RawMessage(`{"why_owner":"priority","questions":[{"question":"Pick one","recommend":"NonExistent","options":[{"label":"A"},{"label":"B"}]}]}`)
	a, _, _, r := Parse(badRec, time.Now())
	if err := Check(context.Background(), badRec, a, r, func() error { return nil }); err == nil || !strings.Contains(err.Error(), "exact label") {
		t.Fatalf("mismatched recommend err = %v, want exact label refusal", err)
	}

	// Irreversible redline owner decisions still require full decision brief context.
	irrev := json.RawMessage(`{"why_owner":"irreversible","questions":[{"question":"Drop production cluster?","options":[{"label":"Drop"},{"label":"Abort"}]}]}`)
	a2, _, _, r2 := Parse(irrev, time.Now())
	err := Check(context.Background(), irrev, a2, r2, func() error { return nil })
	if err == nil || !strings.Contains(err.Error(), "prior_decision") || !strings.Contains(err.Error(), "new_context") {
		t.Fatalf("irreversible ask without decision brief err = %v, want brief fields required", err)
	}
}

func TestRoutineOwnerBriefValidatesOnlySuppliedContext(t *testing.T) {
	for _, tc := range []struct {
		name, fields, want string
	}{
		{"omitted", "", ""},
		{"prior only", `"prior_decision":"none",`, ""},
		{"change only", `"new_context":"Tests passed",`, ""},
		{"no recommendation", `"prior_decision":"none","new_context":"Tests passed",`, ""},
		{"placeholder prior", `"prior_decision":"TBD",`, "prior_decision"},
		{"empty change", `"new_context":"",`, "new_context"},
		{"null prior", `"prior_decision":null,`, "prior_decision"},
		{"non-text change", `"new_context":42,`, "new_context"},
		{"placeholder change", `"new_context":"no change",`, "new_context"},
		{"repeats prior", `"prior_decision":"Ship later","new_context":"Ship LATER!",`, "new_context"},
		{"repeats question", `"new_context":"Ship NOW!",`, "new_context"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := json.RawMessage(`{"why_owner":"priority",` + tc.fields + `"questions":[{"question":"Ship now?","options":[{"label":"Ship"},{"label":"Wait"}]}]}`)
			a, _, _, report := Parse(raw, time.Now())
			if err := report.Err(); err != nil {
				t.Fatal(err)
			}
			err := Check(t.Context(), raw, a, report, func() error { return nil })
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Check = %v, want finding %q", err, tc.want)
			}
		})
	}
}
