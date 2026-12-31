package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

func TestCategoriesHelpers(t *testing.T) {
	if val, ok := CategoriesValue(nil); !ok || val != "" {
		t.Fatalf("empty = (%q, %v), want (\"\", true)", val, ok)
	}
	if val, ok := CategoriesValue([]string{"finance", "health", "finance"}); !ok || val != "finance,health" {
		t.Fatalf("normalized = (%q, %v), want (\"finance,health\", true)", val, ok)
	}
	if _, ok := CategoriesValue([]string{"BAD"}); ok {
		t.Fatal("invalid token accepted")
	}
	if val, ok := CategoriesFromEnv([]string{"A=1", "PERSONA_CATEGORIES=health"}); !ok || val != "health" {
		t.Fatalf("from env = (%q, %v), want (\"health\", true)", val, ok)
	}
	if _, ok := CategoriesFromEnv([]string{"A=1"}); ok {
		t.Fatal("absent PERSONA_CATEGORIES reported known")
	}
	if CategoriesStricter("", false, "health", true) {
		t.Fatal("unknown -> health must not be stricter (fail-closed)")
	}
	if !CategoriesStricter("", true, "health", true) {
		t.Fatal("general -> health must be stricter")
	}
	if CategoriesStricter("health", true, "health", true) {
		t.Fatal("health -> health must not be stricter")
	}
}

func TestCategoriesStricter(t *testing.T) {
	unknown := agentexec.CategoriesState{}
	general := agentexec.CategoriesState{Value: "", Known: true}
	emotion := agentexec.CategoriesState{Value: "emotion", Known: true}
	both := agentexec.CategoriesState{Value: "emotion,finance", Known: true}
	health := agentexec.CategoriesState{Value: "health", Known: true}

	for _, tc := range []struct {
		name       string
		have, want agentexec.CategoriesState
		wantStrict bool
	}{
		{"unknown to unknown", unknown, unknown, false},
		{"unknown to general", unknown, general, false},
		{"unknown to sensitive", unknown, both, false},
		{"general to general", general, general, false},
		{"general to unknown", general, unknown, true},
		{"general to sensitive", general, both, true},
		{"emotion to unknown", emotion, unknown, true},
		{"emotion to emotion,finance", emotion, both, true},
		{"emotion to health", emotion, health, true},
		{"emotion,finance to emotion,finance", both, both, false},
		{"emotion,finance to emotion", both, emotion, false},
		{"emotion,finance to general", both, general, false},
	} {
		if got := CategoriesStricter(tc.have.Value, tc.have.Known, tc.want.Value, tc.want.Known); got != tc.wantStrict {
			t.Errorf("%s: CategoriesStricter(%+v, %+v) = %v, want %v", tc.name, tc.have, tc.want, got, tc.wantStrict)
		}
	}
}
