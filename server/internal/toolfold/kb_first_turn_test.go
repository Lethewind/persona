package toolfold

import (
	"slices"
	"testing"
)

// TestFirstTurnKnowledgeToolsStayEager pins the first-turn loading contract for Space and for
// the main owner scene used by Lark topics: even when the catalog is far over budget, kb_search
// and kb_get stay directly available rather than being folded behind tool search.
func TestFirstTurnKnowledgeToolsStayEager(t *testing.T) {
	extras := []string{
		"inbox_move", "view_show", "task_plan_withdraw", "lark_agent_reply", "conn_read",
		"mail_send", "calendar_create", "extension_foo", "secret_run", "computer_run",
		"a2a_send", "conversation_rename", "repositories_list", "kb_update",
	}
	for _, scene := range []Scene{SceneSpace, SceneMain} {
		t.Run(scene.Name(), func(t *testing.T) {
			names := namesWithExtras(Core(scene), extras...)
			plan := Decide(NewInput(scene, names,
				WithFolding(true), WithDeferring(true), WithSizes(sizesMap(names, 2_000))))
			if !plan.Fold() {
				t.Fatal("over-budget first-turn catalog did not engage folding")
			}
			eager := plan.EagerNames()
			for _, want := range []string{"kb_search", "kb_get"} {
				if !slices.Contains(eager, want) {
					t.Errorf("%s first turn: %s is not eager; eager=%v folded=%v", scene.Name(), want, eager, plan.FoldedNames())
				}
			}
		})
	}
}
