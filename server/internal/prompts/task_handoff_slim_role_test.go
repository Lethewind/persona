package prompts

import (
	"strings"
	"testing"
)

// TestSlimTaskHandoffDeliveryPRRole pins the role split in all three languages: implementation hints
// name the full URL of the task's own delivery PR only; non-implementation roles omit delivery_pr.
func TestSlimTaskHandoffDeliveryPRRole(t *testing.T) {
	langs := []struct {
		id            string
		language      string
		implementWord string
		fullWord      string
		referenceWord string
	}{
		{"zh-Hans-default", "", "本任务自己交付 PR", "完整链接", "参考"},
		{"en", "English", "this task's own delivery PR", "full URL", "reference"},
		{"ja", "日本語", "本タスク自身の交付 PR", "完全な URL", "他 PR"},
	}
	for _, lang := range langs {
		t.Run(lang.id, func(t *testing.T) {
			impl := RenderSlimTaskHandoff(SlimTaskHandoff{
				TaskHandoff:    TaskHandoff{Language: lang.language},
				HasTodo:        true,
				DeliveryPRHint: true,
			})
			if !strings.Contains(impl, "delivery_pr") {
				t.Fatalf("implementation handoff (%q) lost delivery_pr:\n%s", lang.id, impl)
			}
			if !strings.Contains(impl, lang.implementWord) {
				t.Fatalf("implementation handoff (%q) lacks scoped wording %q:\n%s", lang.id, lang.implementWord, impl)
			}
			if !strings.Contains(impl, lang.fullWord) {
				t.Fatalf("implementation handoff (%q) lost the full-URL meaning %q:\n%s", lang.id, lang.fullWord, impl)
			}
			if lang.referenceWord != "" && !strings.Contains(impl, lang.referenceWord) {
				t.Fatalf("implementation handoff (%q) lacks tested/reference exclusion %q", lang.id, lang.referenceWord)
			}

			nonImpl := RenderSlimTaskHandoff(SlimTaskHandoff{
				TaskHandoff:    TaskHandoff{Language: lang.language},
				HasTodo:        true,
				DeliveryPRHint: false,
			})
			if strings.Contains(nonImpl, "delivery_pr") {
				t.Fatalf("non-implementation handoff (%q) must not mention delivery_pr:\n%s", lang.id, nonImpl)
			}
		})
	}
}

// The boolean is the single switch: callers own the role decision, so a direct renderer with the
// hint off must not emit the sentence even though the embedded Readonly is false.
func TestSlimTaskHandoffDeliveryPRHintIsExplicitSwitch(t *testing.T) {
	off := RenderSlimTaskHandoff(SlimTaskHandoff{HasTodo: true, DeliveryPRHint: false})
	on := RenderSlimTaskHandoff(SlimTaskHandoff{HasTodo: true, DeliveryPRHint: true})
	if strings.Contains(off, "delivery_pr") {
		t.Fatal("hint off must render no delivery_pr")
	}
	if !strings.Contains(on, "delivery_pr") {
		t.Fatal("hint on must render delivery_pr")
	}
}

func TestDeliveryPRHintAllowed(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want bool
	}{
		{"", true}, // legacy undeclared brief keeps the old execute behaviour (F1 ruling)
		{"execute", true},
		{"research", false},
		{"coordinate", false},
		{"review", false},
		{"verify", false},
		{"future-mode", false},
	} {
		if got := DeliveryPRHintAllowed(tc.mode); got != tc.want {
			t.Errorf("DeliveryPRHintAllowed(%q) = %v, want %v", tc.mode, got, tc.want)
		}
	}
}
