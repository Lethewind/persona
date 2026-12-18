//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestTaskLeaderReviewValidatesArtifacts(t *testing.T) {
	for _, stored := range []bool{false, true} {
		name := "memory"
		if stored {
			name = "postgres"
		}
		t.Run(name, func(t *testing.T) {
			var st Store
			if stored {
				st = todoTestDB(t)
			}
			s, f := newQuietServiceOn(t, st)
			startTaskLeader(t, s, f)
			w := planWorker(t, s, f, nil)
			before := todoNow(s, w.ID)
			call := func(artifacts []assistantwire.CriterionArtifact) bool {
				checks := completeReviewChecks(before)
				checks[0].Artifacts = artifacts
				res := s.mcpCall(context.Background(), "box", "s1", "task_review", mustJSON(map[string]any{"todo_id": w.ID, "verdict": "rework", "note": "Recheck this evidence", "checks": checks}), false)
				if res.IsError && !strings.Contains(res.Content[0].Text, "artifacts[") && !strings.Contains(res.Content[0].Text, "artifacts:") {
					t.Fatalf("unexpected refusal: %+v", res)
				}
				return res.IsError
			}
			for _, bad := range [][]assistantwire.CriterionArtifact{
				{{Kind: assistantwire.CriterionArtifactKindURL, URL: "javascript:alert(1)"}},
				{{Kind: assistantwire.CriterionArtifactKindFile, MachineID: "unrelated", Path: "/tmp/export.html"}},
				{{Kind: assistantwire.CriterionArtifactKindPr, URL: "https://github.com/example/demo/pull/12"}},
				{{Kind: assistantwire.CriterionArtifactKindDeploy}},
				{{Kind: assistantwire.CriterionArtifactKind("unknown")}},
				make([]assistantwire.CriterionArtifact, 9),
			} {
				if !call(bad) {
					t.Fatalf("leader accepted unsafe artifacts: %+v", bad)
				}
				if after := todoNow(s, w.ID); !reflect.DeepEqual(before.Supervision, after.Supervision) || after.DoneAt != nil {
					t.Fatal("rejected evidence changed the ledger")
				}
			}
			proof := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "checked-build", CurrentBuild: "forged-build", Stale: true}
			if call([]assistantwire.CriterionArtifact{proof}) {
				t.Fatal("valid checked artifact refused")
			}
			after := todoNow(s, w.ID)
			a := after.Supervision.Reviews[len(after.Supervision.Reviews)-1].Checks[0].Artifacts
			if len(a) != 1 || a[0].Build != "checked-build" || a[0].CurrentBuild != "" || a[0].Stale {
				t.Fatalf("leader persisted forged observations: %+v", a)
			}
			if stored {
				restarted := newServiceOn(t, f, st)
				if err := restarted.ensureTodosLoaded(context.Background()); err != nil {
					t.Fatal(err)
				}
				got := todoNow(restarted, w.ID).Supervision.Reviews
				if !reflect.DeepEqual(got[len(got)-1].Checks[0].Artifacts, a) {
					t.Fatal("sanitized leader proof lost across restart")
				}
			}
		})
	}
}
