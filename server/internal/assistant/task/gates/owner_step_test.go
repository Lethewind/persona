package gates_test

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestPickOwnerStepRiskPriorityAndUnknownFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		steps []string
		want  string
	}{
		{"empty", []string{"", ""}, ""},
		{"outward_only", []string{"outward"}, "outward"},
		{"outward_then_money", []string{"outward", "money"}, "money"},
		{"money_then_outward", []string{"money", "outward"}, "money"},
		{"outward_then_irreversible", []string{"outward", "irreversible"}, "irreversible"},
		{"money_then_irreversible", []string{"money", "irreversible"}, "irreversible"},
		{"outward_then_unknown", []string{"outward", "bribe"}, "bribe"},
		{"normalized_case_and_space", []string{" Outward ", " MONEY "}, "money"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := gates.PickOwnerStep(len(tc.steps), func(i int) string { return tc.steps[i] })
			if got != tc.want {
				t.Fatalf("PickOwnerStep(%v) = %q, want %q", tc.steps, got, tc.want)
			}
		})
	}
}

func TestOwnerStartRequiredAndRefusal(t *testing.T) {
	for _, tc := range []struct {
		step string
		want bool
	}{
		{"", false},
		{"outward", false},
		{"  OUTWARD  ", false},
		{"money", true},
		{" Money ", true},
		{"irreversible", true},
		{"unknown", true},
		{"bribe", true},
	} {
		t.Run("need_"+tc.step, func(t *testing.T) {
			if got := gates.OwnerStartRequired(tc.step); got != tc.want {
				t.Fatalf("OwnerStartRequired(%q) = %v, want %v", tc.step, got, tc.want)
			}
		})
	}
	for _, step := range []string{"", "outward", "money", "irreversible", "unknown"} {
		t.Run("error_"+step, func(t *testing.T) {
			err := gates.OwnerStartError(step, false)
			if !gates.OwnerStartRequired(step) {
				if err != nil {
					t.Fatalf("OwnerStartError(%q, false) = %v, want nil", step, err)
				}
				if got := gates.OwnerStartError(step, true); got != nil {
					t.Fatalf("OwnerStartError(%q, true) = %v, want nil", step, got)
				}
				return
			}
			var msg *i18n.Message
			if !errors.As(err, &msg) || msg.Key != "assistant-tasks.irreversible_plan_owner_start" {
				t.Fatalf("OwnerStartError(%q, false) = %#v, want assistant-tasks.irreversible_plan_owner_start", step, err)
			}
			if err := gates.OwnerStartError(step, true); err != nil {
				t.Fatalf("OwnerStartError(%q, true) = %v, want nil after owner start", step, err)
			}
		})
	}
}
