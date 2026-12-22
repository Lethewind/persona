package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func closeoutReport(field, value string) string {
	return "The analysis is ready.\n\n### Persona 工作报告\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- " + field + ": " + value + "\n\n---" // i18n-ignore: real report headings
}

func toolResultText(res proto.ToolResult) string {
	parts := make([]string, 0, len(res.Content))
	for _, c := range res.Content {
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func (f *dispositionFixture) setPolicy(policy string) {
	f.t.Helper()
	if err := f.store.PutSetting(f.t.Context(), "assistant", map[string]any{
		"machine_id":           "server",
		"main":                 "conv1",
		"tasks_kernel":         true,
		"orchestration_policy": policy,
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *dispositionFixture) seedParentWithReport(todoID, sessionID, notes string, doneWhen []string, report string) {
	f.t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	f.seedTodo(db.TodoRow{
		ID:        todoID,
		Title:     "Parent delivery task",
		Notes:     notes,
		Origin:    "conv1",
		ItemType:  db.ItemTypeTask,
		CreatedAt: now,
		UpdatedAt: now,
	}, &db.TodoSupervisionRow{
		TodoID:     todoID,
		Supervisor: "conv1",
		State:      "pending_review",
		DoneWhen:   doneWhen,
		Reviews:    json.RawMessage(`[]`),
		UpdatedAt:  now,
	})
	if _, err := f.store.LinkTodoAgentWithSource(
		f.t.Context(), todoID, "box", sessionID, "Parent worker", "/code/app", "codex", "", "", "", now.Add(-time.Minute),
	); err != nil {
		f.t.Fatal(err)
	}
	f.hub.setSessions("box", proto.Session{
		SessionID: sessionID,
		MachineID: "box",
		Status:    proto.StatusDone,
		Cwd:       "/code/app",
	})
	f.hub.setConvItems(sessionID,
		proto.Item{Role: "user", Kind: proto.KindText, Text: notes, TS: now.Add(-30 * time.Second)},
		proto.Item{Role: "assistant", Kind: proto.KindText, Text: report, TS: now},
	)
}

func (f *dispositionFixture) savedReviews(todoID string) []struct {
	Verdict        string `json:"verdict"`
	DeferredScope  string `json:"deferred_scope"`
	FollowUpTodoID string `json:"follow_up_todo_id"`
	Checks         []struct {
		Criterion string `json:"criterion"`
		Met       bool   `json:"met"`
		Evidence  string `json:"evidence"`
	} `json:"checks"`
} {
	f.t.Helper()
	f.store.mu.Lock()
	sup, ok := f.store.sups[todoID]
	f.store.mu.Unlock()
	if !ok {
		f.t.Fatalf("missing supervision for %s", todoID)
	}
	var reviews []struct {
		Verdict        string `json:"verdict"`
		DeferredScope  string `json:"deferred_scope"`
		FollowUpTodoID string `json:"follow_up_todo_id"`
		Checks         []struct {
			Criterion string `json:"criterion"`
			Met       bool   `json:"met"`
			Evidence  string `json:"evidence"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(sup.Reviews, &reviews); err != nil {
		f.t.Fatalf("unmarshal reviews: %v", err)
	}
	return reviews
}

func TestAcceptanceGapFollowUpConvergence(t *testing.T) {
	policies := []string{"guided", "autonomous"}

	t.Run("follow_up_title_scope_covers_gap_in_notes_across_missing_and_waiting", func(t *testing.T) {
		for _, policy := range policies {
			for _, linkKind := range []string{"part_of", "after"} {
				for _, closeoutCase := range []struct {
					name  string
					field string
					value string
				}{
					{"missing_cluster_validation", "Missing", "Production validation on a real release cluster"},
					{"waiting_telemetry_pipeline", "Waiting", "Staging telemetry alert pipeline verification"},
				} {
					t.Run(policy+"/"+linkKind+"/"+closeoutCase.name, func(t *testing.T) {
						fx := newDispositionFixture(t)
						fx.setPolicy(policy)
						const c1 = "Ship code fix"
						fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix and complete post-merge validation", []string{c1}, closeoutReport(closeoutCase.field, closeoutCase.value))
						followRow := db.TodoRow{
							ID:     "todo_follow",
							Title:  "Post-merge release follow-up",
							Notes:  "Complete production validation on a real release cluster.\nVerify staging telemetry alert pipeline.",
							Origin: "conv1",
						}
						if linkKind == "part_of" {
							followRow.PartOf = "todo_parent"
						} else {
							followRow.After = []string{"todo_parent"}
						}
						fx.seedTodo(followRow, nil)

						res := fx.tool("conv1", "task_review", map[string]any{
							"todo_id":           "todo_parent",
							"verdict":           "accepted",
							"note":              "Code fix verified; remaining post-merge items split to linked follow-up.",
							"deferred_scope":    "Post-merge release follow-up",
							"follow_up_todo_id": "todo_follow",
							"checks": []map[string]any{{
								"criterion": c1,
								"met":       true,
								"evidence":  "Unit tests passed and PR merged.",
							}},
						})
						if res.IsError {
							t.Fatalf("expected acceptance when deferred_scope names follow-up title whose notes cover the gap, got error: %s", toolResultText(res))
						}
						row, err := fx.store.GetTodo(t.Context(), "todo_parent")
						if err != nil || row == nil || row.DoneAt == nil {
							t.Fatalf("parent task was not closed: row=%+v err=%v", row, err)
						}
					})
				}
			}
		}
	})

	t.Run("criterion_scope_covers_source_switch_between_check_and_reworded_closeout", func(t *testing.T) {
		longEvidence := strings.Repeat("Local unit tests and staging smoke observations are recorded in detail. ", 6) + "production canary validation pending"
		if len(longEvidence) <= 300 {
			t.Fatal("test evidence must exceed 300 runes")
		}
		for _, policy := range policies {
			for _, tc := range []struct {
				name     string
				met      bool
				evidence string
				field    string
				gapLine  string
			}{
				{
					name:     "unmet_check_plus_closeout_missing",
					met:      false,
					evidence: "Deferred until release window",
					field:    "Missing",
					gapLine:  "Production canary validation was not yet run on live cluster",
				},
				{
					name:     "long_evidence_check_plus_closeout_waiting",
					met:      true,
					evidence: longEvidence,
					field:    "Waiting",
					gapLine:  "Production canary validation pending live release window",
				},
			} {
				t.Run(policy+"/"+tc.name, func(t *testing.T) {
					fx := newDispositionFixture(t)
					fx.setPolicy(policy)
					const c1 = "Ship code fix"
					const c2 = "Run production canary validation"
					fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix and run production canary validation", []string{c1, c2}, closeoutReport(tc.field, tc.gapLine))
					fx.seedTodo(db.TodoRow{
						ID:     "todo_follow",
						Title:  "Follow up remaining acceptance check",
						PartOf: "todo_parent",
						Origin: "conv1",
					}, nil)

					res := fx.tool("conv1", "task_review", map[string]any{
						"todo_id":           "todo_parent",
						"verdict":           "accepted",
						"note":              "Code fix verified; canary validation split to linked follow-up.",
						"deferred_scope":    c2,
						"follow_up_todo_id": "todo_follow",
						"checks": []map[string]any{
							{"criterion": c1, "met": true, "evidence": "Unit tests passed."},
							{"criterion": c2, "met": tc.met, "evidence": tc.evidence},
						},
					})
					if res.IsError {
						t.Fatalf("expected acceptance when criterion covers check and reworded closeout, got error: %s", toolResultText(res))
					}
					reviews := fx.savedReviews("todo_parent")
					if len(reviews) == 0 || len(reviews[0].Checks) != 2 {
						t.Fatalf("expected saved review with 2 checks, got %+v", reviews)
					}
					if reviews[0].Checks[1].Met != tc.met || reviews[0].Checks[1].Evidence != tc.evidence {
						t.Fatalf("review audit did not preserve original check state: %+v", reviews[0].Checks[1])
					}
				})
			}
		}
	})

	t.Run("cross_language_covered_check_bridges_matching_closeout_only", func(t *testing.T) {
		for _, policy := range policies {
			t.Run(policy+"/matching_closeout_accepted", func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "代码合入主干"
				const c2 = "完成线上灰度验收"
				fx.seedParentWithReport("todo_parent", "sess_parent", "完成代码合入和线上灰度验收", []string{c1, c2}, closeoutReport("Missing", "Production canary validation on live release"))
				fx.seedTodo(db.TodoRow{
					ID:     "todo_follow",
					Title:  "跟进剩余验收项",
					PartOf: "todo_parent",
					Origin: "conv1",
				}, nil)

				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id":           "todo_parent",
					"verdict":           "accepted",
					"note":              "主干代码已合入，线上灰度验收拆分至跟进任务。",
					"deferred_scope":    c2,
					"follow_up_todo_id": "todo_follow",
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "PR merged."},
						{"criterion": c2, "met": false, "evidence": "Production canary validation is pending live release"},
					},
				})
				if res.IsError {
					t.Fatalf("expected covered check to settle matching cross-language closeout, got error: %s", toolResultText(res))
				}
			})

			t.Run(policy+"/unrelated_closeout_is_advisory", func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "代码合入主干"
				const c2 = "完成线上灰度验收"
				fx.seedParentWithReport("todo_parent", "sess_parent", "完成代码合入和线上灰度验收", []string{c1, c2}, closeoutReport("Waiting", "Database migration rollback drill"))
				fx.seedTodo(db.TodoRow{
					ID:     "todo_follow",
					Title:  "跟进剩余验收项",
					PartOf: "todo_parent",
					Origin: "conv1",
				}, nil)

				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id":           "todo_parent",
					"verdict":           "accepted",
					"note":              "主干代码已合入，线上灰度验收拆分至跟进任务。",
					"deferred_scope":    c2,
					"follow_up_todo_id": "todo_follow",
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "PR merged."},
						{"criterion": c2, "met": false, "evidence": "Production canary validation is pending live release"},
					},
				})
				if res.IsError {
					t.Fatalf("unrelated closeout wording must be advisory once the unmet check is disposed, got error: %s", toolResultText(res))
				}
				row, err := fx.store.GetTodo(t.Context(), "todo_parent")
				if err != nil || row == nil || row.DoneAt == nil {
					t.Fatalf("parent task was not closed: row=%+v err=%v", row, err)
				}
			})
		}
	})

	t.Run("multi_clause_deferred_scope_covers_multiple_gaps", func(t *testing.T) {
		for _, policy := range policies {
			t.Run(policy, func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "Ship code fix"
				report := "Done locally.\n\n### Persona 工作报告\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- Missing: Production canary validation was not run on live release cluster\n- Waiting: Telemetry alert pipeline verification pending real traffic\n\n---" // i18n-ignore: real report headings
				fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix and verify rollout", []string{c1}, report)
				fx.seedTodo(db.TodoRow{
					ID:     "todo_follow",
					Title:  "Post-merge rollout verification",
					PartOf: "todo_parent",
					Origin: "conv1",
				}, nil)

				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id":           "todo_parent",
					"verdict":           "accepted",
					"note":              "Code fix verified; remaining checks moved to follow-up.",
					"deferred_scope":    "Production canary validation; Telemetry alert pipeline verification; Rollback rehearsal",
					"follow_up_todo_id": "todo_follow",
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "Tests passed."},
					},
				})
				if res.IsError {
					t.Fatalf("expected multi-clause deferred_scope to cover both gaps, got error: %s", toolResultText(res))
				}
			})
		}
	})

	t.Run("no_follow_up_by_criterion_for_long_evidence_and_rejects_invalid", func(t *testing.T) {
		longEvidence := strings.Repeat("Detailed investigation notes and test logs are captured in the transcript. ", 6) + "production sign-off pending"
		if len(longEvidence) <= 300 {
			t.Fatal("test evidence must exceed 300 runes")
		}
		for _, policy := range policies {
			t.Run(policy+"/valid_criterion_decline", func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "PR merged to main"
				const c2 = "Production validation"
				fx.seedParentWithReport("todo_parent", "sess_parent", "Merge PR and validate production", []string{c1, c2}, "The available work is complete.")

				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id": "todo_parent",
					"verdict": "accepted",
					"note":    "No follow-up: Production validation. Reason: owner retired this verification check.",
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "PR merged."},
						{"criterion": c2, "met": false, "evidence": longEvidence},
					},
				})
				if res.IsError {
					t.Fatalf("expected No follow-up naming criterion to settle unmet check with >300-rune evidence, got error: %s", toolResultText(res))
				}
				reviews := fx.savedReviews("todo_parent")
				if len(reviews) == 0 || reviews[0].Checks[1].Evidence != longEvidence {
					t.Fatalf("review audit lost original evidence: %+v", reviews)
				}
			})

			t.Run(policy+"/wrong_criterion_decline_refused", func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "PR merged to main"
				const c2 = "Production validation"
				fx.seedParentWithReport("todo_parent", "sess_parent", "Merge PR and validate production", []string{c1, c2}, "The available work is complete.")

				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id": "todo_parent",
					"verdict": "accepted",
					"note":    "No follow-up: PR merged to main. Reason: retired.",
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "PR merged."},
						{"criterion": c2, "met": false, "evidence": longEvidence},
					},
				})
				if !res.IsError || !strings.Contains(toolResultText(res), "outstanding acceptance gap") {
					t.Fatalf("wrong criterion decline must be refused, got result=%+v", res)
				}
			})

			t.Run(policy+"/missing_rationale_decline_refused", func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "PR merged to main"
				const c2 = "Production validation"
				fx.seedParentWithReport("todo_parent", "sess_parent", "Merge PR and validate production", []string{c1, c2}, "The available work is complete.")

				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id": "todo_parent",
					"verdict": "accepted",
					"note":    "No follow-up: Production validation.",
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "PR merged."},
						{"criterion": c2, "met": false, "evidence": longEvidence},
					},
				})
				if !res.IsError || !strings.Contains(toolResultText(res), "outstanding acceptance gap") {
					t.Fatalf("rationale-free criterion decline must be refused, got result=%+v", res)
				}
			})
		}
	})

	t.Run("follow_up_done_when_covers_gap_when_title_named_with_follow_up_mode", func(t *testing.T) {
		for _, policy := range policies {
			t.Run(policy, func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "Ship code fix"
				fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix and verify cluster", []string{c1}, closeoutReport("Missing", "Production validation on real release cluster"))
				fx.seedTodo(db.TodoRow{
					ID:     "todo_follow",
					Title:  "Post-merge follow-up",
					PartOf: "todo_parent",
					Origin: "conv1",
					PlanID: "plan_follow",
				}, &db.TodoSupervisionRow{
					TodoID:     "todo_follow",
					Supervisor: "conv1",
					State:      "working",
					DoneWhen:   []string{"Complete production validation on real release cluster"},
				})

				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id":           "todo_parent",
					"verdict":           "accepted",
					"note":              "Code fix verified; cluster validation handed to active follow-up.",
					"deferred_scope":    "Post-merge follow-up",
					"follow_up_todo_id": "todo_follow",
					"follow_up_mode":    taskapp.FollowUpModeFixNow,
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "Unit tests passed."},
					},
				})
				if res.IsError {
					t.Fatalf("expected follow-up done_when to cover gap when title is named, got error: %s", toolResultText(res))
				}
			})
		}
	})

	t.Run("fail_closed_for_sibling_note_scope_and_unrelated_follow_up", func(t *testing.T) {
		for _, policy := range policies {
			t.Run(policy+"/sibling_note_scope_cannot_cover_other_gap", func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "Ship code fix"
				const c2 = "Production validation on real release cluster"
				fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix and validate production", []string{c1, c2}, closeoutReport("Missing", "Production validation on real release cluster"))
				fx.seedTodo(db.TodoRow{
					ID:     "todo_follow",
					Title:  "Post-merge release follow-up",
					Notes:  "Complete production validation on real release cluster.\nDocumentation polish for README examples.",
					PartOf: "todo_parent",
					Origin: "conv1",
				}, nil)

				// Scope names only the unrelated README bullet in Notes, NOT the follow-up title and NOT the production validation gap.
				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id":           "todo_parent",
					"verdict":           "accepted",
					"note":              "Trying to defer with unrelated note bullet.",
					"deferred_scope":    "Documentation polish for README examples",
					"follow_up_todo_id": "todo_follow",
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "Unit tests passed."},
						{"criterion": c2, "met": false, "evidence": "Not run on the release cluster."},
					},
				})
				if !res.IsError || !strings.Contains(toolResultText(res), "outstanding acceptance gap") {
					t.Fatalf("sibling note scope must fail closed for unrelated gap, got result=%+v", res)
				}
			})

			t.Run(policy+"/follow_up_title_scope_still_refuses_uncovered_gap", func(t *testing.T) {
				fx := newDispositionFixture(t)
				fx.setPolicy(policy)
				const c1 = "Ship code fix"
				const c2 = "Database migration rollback drill"
				fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix and validate production", []string{c1, c2}, closeoutReport("Missing", "Database migration rollback drill"))
				fx.seedTodo(db.TodoRow{
					ID:     "todo_follow",
					Title:  "Post-merge release follow-up",
					Notes:  "Complete production validation on real release cluster.",
					PartOf: "todo_parent",
					Origin: "conv1",
				}, nil)

				res := fx.tool("conv1", "task_review", map[string]any{
					"todo_id":           "todo_parent",
					"verdict":           "accepted",
					"note":              "Trying to cover unrelated gap via follow-up title.",
					"deferred_scope":    "Post-merge release follow-up",
					"follow_up_todo_id": "todo_follow",
					"checks": []map[string]any{
						{"criterion": c1, "met": true, "evidence": "Unit tests passed."},
						{"criterion": c2, "met": false, "evidence": "Not run."},
					},
				})
				if !res.IsError || !strings.Contains(toolResultText(res), "outstanding acceptance gap") {
					t.Fatalf("follow-up title scope must fail closed when neither title nor notes cover the gap, got result=%+v", res)
				}
			})

			t.Run(policy+"/unlinked_closed_and_missing_scope_still_refused", func(t *testing.T) {
				const c1 = "Ship code fix"
				for _, bad := range []string{"unlinked", "closed", "missing_scope"} {
					t.Run(bad, func(t *testing.T) {
						fx := newDispositionFixture(t)
						fx.setPolicy(policy)
						fx.seedParentWithReport("todo_parent", "sess_parent", "Ship code fix and validate production", []string{c1}, closeoutReport("Missing", "Production validation on real release cluster"))
						now := time.Now().UTC().Truncate(time.Second)
						follow := db.TodoRow{
							ID:     "todo_follow",
							Title:  "Post-merge release follow-up",
							Notes:  "Complete production validation on real release cluster.",
							Origin: "conv1",
						}
						if bad != "unlinked" {
							follow.PartOf = "todo_parent"
						}
						if bad == "closed" {
							follow.DoneAt = &now
							follow.DoneBy = db.DoneByReview
							follow.DoneReason = "Closed early"
						}
						fx.seedTodo(follow, nil)

						args := map[string]any{
							"todo_id":           "todo_parent",
							"verdict":           "accepted",
							"note":              "Trying invalid follow-up disposition.",
							"follow_up_todo_id": "todo_follow",
							"checks": []map[string]any{
								{"criterion": c1, "met": true, "evidence": "Unit tests passed."},
							},
						}
						if bad != "missing_scope" {
							args["deferred_scope"] = "Post-merge release follow-up"
						}
						res := fx.tool("conv1", "task_review", args)
						if !res.IsError {
							t.Fatalf("%s follow-up must fail closed, got result=%+v", bad, res)
						}
						row, err := fx.store.GetTodo(t.Context(), "todo_parent")
						if err != nil || row == nil || row.DoneAt != nil {
							t.Fatalf("refused %s acceptance mutated parent task: %+v, %v", bad, row, err)
						}
					})
				}
			})
		}
	})
}
