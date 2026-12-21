//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/acceptlanding"
	"github.com/nwverse/persona/server/internal/proto"
)

func acceptanceGapTask(t *testing.T, reply string) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f, todo := guardedReviewTask(t, reply)
	// The inventory preview and transcript are independent fake inputs. The guard
	// reads the authoritative latest answer before falling back to its preview.
	f.setItems(proto.Item{Role: "assistant", Kind: proto.KindText, Text: reply, TS: time.Now()})
	return s, f, todo
}

func gapReport(field, value string) string {
	return "The analysis is ready.\n\n### Persona 工作报告\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- " + field + ": " + value + "\n\n---" // i18n-ignore: real report headings
}

func TestAcceptanceGapsRefuseBareAccepted(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		checks      []ReviewCheck
		wantRefuse  bool
	}{
		{"unmet check", "The analysis is ready.", []ReviewCheck{{Criterion: "Production validation", Met: false, Evidence: "Not run"}}, true},
		{"report Missing advisory on all-met", gapReport("Missing", "Production validation"), metChecks(), false},
		{"report Waiting only advisory on all-met", gapReport("Waiting", "Platform approval for the launch gate"), metChecks(), false},
		{"report legacy missing advisory on all-met", gapReport("还缺", "Production validation"), metChecks(), false},                                                        // i18n-ignore: legacy field label
		{"pending Chinese verification advisory on met", "The analysis is ready.", []ReviewCheck{{Criterion: "Production validation", Met: true, Evidence: "待验证"}}, false}, // i18n-ignore: agent evidence
		{"missing Chinese screenshots advisory on met", "The analysis is ready.", []ReviewCheck{{Criterion: "Production validation", Met: true, Evidence: "仍缺截图"}}, false}, // i18n-ignore: agent evidence
		{"explicit evidence wording advisory on met", "The analysis is ready.", []ReviewCheck{{Criterion: "Production validation", Met: true, Evidence: "Production verification is still missing"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, tc.reply)
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
			before := len(todoNow(s, todo.ID).Supervision.Reviews)
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
				"verdict": reviewAccepted, "note": "All work is finished", "checks": tc.checks,
			}))
			current := todoNow(s, todo.ID)
			if tc.wantRefuse {
				failSupervisionIf(t, err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap"), "bare acceptance must refuse an unmet check: %v", err)
				if current.DoneAt != nil || len(current.Supervision.Reviews) != before {
					t.Fatalf("refusal mutated task: %+v", current.Supervision)
				}
			} else {
				failSupervisionIf(t, err != nil, "all-met acceptance should not be hard-refused by text heuristics: %v", err)
				if current.DoneAt == nil {
					t.Fatalf("all-met acceptance did not close task: %+v", current.Supervision)
				}
			}
		})
	}
}

func TestAcceptanceGapsDispositions(t *testing.T) {
	for _, disposition := range []string{"linked follow-up", "no follow-up", "unrelated decision", "invalid follow-up", "unrelated scope"} {
		t.Run(disposition, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, "The analysis is ready.")
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
			checks := metChecks()
			checks[0] = ReviewCheck{Criterion: "Production validation", Met: false, Evidence: "Not run"}
			fields := map[string]any{"verdict": reviewAccepted, "checks": checks, "note": "The report is complete"}
			switch disposition {
			case "linked follow-up", "invalid follow-up", "unrelated scope":
				parent := todo.ID
				if disposition == "invalid follow-up" {
					parent = ""
				}
				next := createRequestAndPiece(t, s, "conv1", "Production validation", "", parent, nil)
				fields["deferred_scope"], fields["follow_up_todo_id"] = "Production validation", next.ID
				if disposition == "unrelated scope" {
					fields["deferred_scope"] = "Documentation polish"
				}
			case "no follow-up":
				fields["note"] = "No follow-up: Production validation. The experiment was retired by decision."
			case "unrelated decision":
				fields["note"] = "No follow-up: Documentation polish. It has no value."
			}
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, fields))
			refuse := disposition == "unrelated decision" || disposition == "invalid follow-up" || disposition == "unrelated scope"
			failSupervisionIf(t, (err != nil) != refuse, "disposition=%s err=%v", disposition, err)
			current := todoNow(s, todo.ID)
			if (current.DoneAt == nil) != refuse {
				t.Fatalf("wrong completion: %+v", current.Supervision)
			}
			failSupervisionIf(t, !refuse && disposition == "no follow-up" && triageLatestReview(current.Supervision).Note != fields["note"], "decision not persisted")
		})
	}
}

func TestAcceptanceGapsDeferredScopeAliases(t *testing.T) {
	const criterion = "PR 合并到 master"
	longEvidence := strings.Repeat("The local observations and detailed evidence remain available. ", 6) + "production sign-off pending"
	failSupervisionIf(t, len(longEvidence) <= 300, "test evidence must exceed the error's clipped preview")
	for _, policy := range []string{orchestrationGuided, orchestrationAutonomous} {
		for _, scenario := range []string{"long evidence by criterion", "unmet by criterion", "closeout by title", "closeout by notes"} {
			t.Run(policy+"/"+scenario, func(t *testing.T) {
				reply := "The available work is complete."
				checks := metChecks()
				scope := criterion
				title, notes := "Follow up the remaining check", ""
				switch scenario {
				case "long evidence by criterion":
					checks[0] = ReviewCheck{Criterion: criterion, Met: true, Evidence: longEvidence}
				case "unmet by criterion":
					checks[0] = ReviewCheck{Criterion: criterion, Met: false, Evidence: "Not run"}
				case "closeout by title":
					reply = gapReport("Missing", "Production sign-off and validation")
					title, scope = "Production validation", "Track production validation separately"
				case "closeout by notes":
					reply = gapReport("Waiting", "Production sign-off and validation")
					title, notes = "Follow-up actions", "Production validation on a real release"
					scope = "Track production validation separately"
				}
				s, _, todo := acceptanceGapTask(t, reply)
				setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
				next := createRequestAndPiece(t, s, "conv1", title, notes, todo.ID, nil)
				_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
					"verdict": reviewAccepted, "checks": checks, "note": "Remaining work transferred to the linked follow-up.",
					"deferred_scope": scope, "follow_up_todo_id": next.ID,
				}))
				failSupervisionIf(t, err != nil, "explicit criterion/follow-up disposition refused: %v", err)
				if cur := todoNow(s, todo.ID); cur.DoneAt == nil || cur.Supervision.State != reviewAccepted {
					t.Fatalf("valid disposition did not accept: %+v", cur.Supervision)
				}
			})
		}
	}
}

func TestAcceptanceGapsDeferredScopeAliasRejectsWrongHandoff(t *testing.T) {
	for _, policy := range []string{orchestrationGuided, orchestrationAutonomous} {
		for _, route := range []string{"unlinked", "closed", "semantically unrelated"} {
			t.Run(policy+"/"+route, func(t *testing.T) {
				s, _, todo := acceptanceGapTask(t, "The analysis is ready.")
				setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
				checks := metChecks()
				checks[0].Met, checks[0].Evidence = false, "Not run"
				parent, title, scope := todo.ID, checks[0].Criterion, checks[0].Criterion
				switch route {
				case "unlinked":
					parent = ""
				case "semantically unrelated":
					title, scope = "Documentation polish", "Documentation polish"
				}
				next := createRequestAndPiece(t, s, "conv1", title, "", parent, nil)
				if route == "closed" {
					if closed, err := s.reviewDoneTodo(t.Context(), next.ID, "No longer needed", false); err != nil || !closed {
						t.Fatalf("close follow-up: closed=%v err=%v", closed, err)
					}
				}
				before := len(todoNow(s, todo.ID).Supervision.Reviews)
				_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
					"verdict": reviewAccepted, "checks": checks, "note": "Transferred elsewhere.",
					"deferred_scope": scope, "follow_up_todo_id": next.ID,
				}))
				if err == nil || todoNow(s, todo.ID).DoneAt != nil || len(todoNow(s, todo.ID).Supervision.Reviews) != before {
					t.Fatalf("%s follow-up incorrectly covered the gap: err=%v", route, err)
				}
				failSupervisionIf(t, route == "semantically unrelated" && !strings.Contains(err.Error(), "outstanding acceptance gap"), "unrelated hand-off failed for the wrong reason: %v", err)
				failSupervisionIf(t, route != "semantically unrelated" && !strings.Contains(err.Error(), "must be open and linked"), "%s follow-up failed for the wrong reason: %v", route, err)
			})
		}
	}
}

func TestAcceptanceGapsCriterionAliasDoesNotCoverAnotherCheck(t *testing.T) {
	for _, policy := range []string{orchestrationGuided, orchestrationAutonomous} {
		t.Run(policy, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, "The available work is complete.")
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
			checks := metChecks()
			checks[0].Met = false
			checks[0].Evidence = "Local checks passed; production validation pending"
			otherCriterion := checks[1].Criterion
			next := createRequestAndPiece(t, s, "conv1", otherCriterion, "", todo.ID, nil)
			before := len(todoNow(s, todo.ID).Supervision.Reviews)
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
				"verdict": reviewAccepted, "checks": checks, "note": "Transferred elsewhere.",
				"deferred_scope": otherCriterion, "follow_up_todo_id": next.ID,
			}))
			if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") || todoNow(s, todo.ID).DoneAt != nil {
				t.Fatalf("another criterion covered this unmet check: err=%v", err)
			}
			failSupervisionIf(t, len(todoNow(s, todo.ID).Supervision.Reviews) != before, "refusal wrote a review")
		})
	}
}

func TestAcceptanceGapsReadFullClippedReport(t *testing.T) {
	// Raw agent closeout Missing/Waiting lines do not hard-refuse an all-met acceptance.
	s, f, todo := acceptanceGapTask(t, "The available work is complete.")
	setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
	gap := "Long report production sign-off"
	full := gapReport("Missing", gap)
	preview := "The analysis is ready.\n\n### Persona 工作报告\n\n- Status: done\n- Miss"
	const itemID = "clipped-final"
	f.setItems(
		proto.Item{Role: "user", Kind: proto.KindText, Text: todo.Notes, TS: time.Now()},
		proto.Item{ID: itemID, Role: "assistant", Kind: proto.KindText, Text: preview, FullSize: len(full), TS: time.Now()},
	)
	f.answerNode("session.item", func(_ string, params json.RawMessage) (any, error) {
		var q struct {
			ItemID string `json:"item_id"`
		}
		_ = json.Unmarshal(params, &q)
		if q.ItemID != itemID {
			return nil, nil
		}
		return proto.Item{ID: itemID, Role: "assistant", Kind: proto.KindText, Text: full}, nil
	})
	_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted, "note": "Verified result", "checks": metChecks(),
	}))
	failSupervisionIf(t, err != nil, "raw closeout Missing line should not hard-refuse all-met acceptance: %v", err)
	if cur := todoNow(s, todo.ID); cur.DoneAt == nil {
		t.Fatal("all-met acceptance did not close task")
	}
}

func TestAcceptanceGapsIgnoreTurnsFromOtherRequests(t *testing.T) {
	// Raw closeout Missing lines never hard-refuse an all-met task_review(accepted), regardless of turn attribution.
	cases := []struct {
		name string
		ask  func(notes string) string
	}{
		{"unrelated request", func(string) string { return "Help me refactor the billing parser in another repo" }},
		{"this task request", func(notes string) string { return notes }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := acceptanceGapTask(t, "The available work is complete.")
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
			gap := "Platform release sign-off"
			f.setItems(
				proto.Item{Role: "user", Kind: proto.KindText, Text: tc.ask(todo.Notes), TS: time.Now()},
				proto.Item{Role: "assistant", Kind: proto.KindText, Text: gapReport("Missing", gap), TS: time.Now()},
			)
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
				"verdict": reviewAccepted, "note": "Verified result", "checks": metChecks(),
			}))
			current := todoNow(s, todo.ID)
			failSupervisionIf(t, err != nil, "raw closeout Missing report hard-blocked all-met acceptance: %v", err)
			failSupervisionIf(t, current.DoneAt == nil, "all-met acceptance did not close task")
		})
	}
}

func TestAcceptanceGapsARKGenericPendingAndJoins(t *testing.T) {
	// EvidenceHasGap heuristic stays accurate as a library predicate while Met: true checks are advisory-only at task_review.
	for _, tc := range []struct {
		name, evidence string
		gap            bool
	}{
		{"generic noun pending", "deployment pending", true},
		{"still pending with be verb", "checks are still pending", true},
		{"negation and-join", "Nothing failed and verification is pending", true},
		{"negation while-join", "No blockers while CI pending", true},
		{"directly negated pending", "It is not pending", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := acceptlanding.EvidenceHasGap(tc.evidence); got != tc.gap {
				t.Fatalf("EvidenceHasGap(%q) = %v, want %v", tc.evidence, got, tc.gap)
			}
			s, _, todo := acceptanceGapTask(t, "The available work is complete.")
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
			checks := metChecks()
			checks[0].Evidence = tc.evidence
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
				"verdict": reviewAccepted, "note": "All work is finished", "checks": checks,
			}))
			current := todoNow(s, todo.ID)
			if err != nil || current.DoneAt == nil {
				t.Fatalf("all-met acceptance should accept and close: err=%v done=%v", err, current.DoneAt != nil)
			}
		})
	}
}

func TestAcceptanceGapsARKNegationClauseAndCopulaLessCompletion(t *testing.T) {
	for _, tc := range []struct {
		name, evidence string
		gap            bool
	}{
		{"negation then but-gap", "Nothing failed but verification is pending", true},
		{"negation then however-gap", "No tests failed however CI pending", true},
		{"copula-less complete", "Pending checks complete", false},
		{"copula-less resolved", "Pending items resolved", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := acceptlanding.EvidenceHasGap(tc.evidence); got != tc.gap {
				t.Fatalf("EvidenceHasGap(%q) = %v, want %v", tc.evidence, got, tc.gap)
			}
			s, _, todo := acceptanceGapTask(t, "The available work is complete.")
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
			checks := metChecks()
			checks[0].Evidence = tc.evidence
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
				"verdict": reviewAccepted, "note": "All work is finished", "checks": checks,
			}))
			current := todoNow(s, todo.ID)
			failSupervisionIf(t, err != nil, "all-met acceptance refused: %v", err)
			failSupervisionIf(t, current.DoneAt == nil, "all-met acceptance did not close the task")
		})
	}
}

func TestAcceptanceGapsWaitingLineDispositions(t *testing.T) {
	const waiting = "Platform approval for the launch gate"
	for _, disposition := range []string{"linked follow-up", "no follow-up"} {
		t.Run(disposition, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, gapReport("Waiting", waiting))
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
			fields := map[string]any{"verdict": reviewAccepted, "checks": metChecks(), "note": "The report is complete"}
			if disposition == "linked follow-up" {
				next := createRequestAndPiece(t, s, "conv1", waiting, "", todo.ID, nil)
				fields["deferred_scope"], fields["follow_up_todo_id"] = waiting, next.ID
			} else {
				fields["note"] = "No follow-up: " + waiting + ". Reason: The launch gate was cancelled."
			}
			if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, fields)); err != nil {
				t.Fatalf("valid %s disposition for a Waiting line refused: %v", disposition, err)
			}
			failSupervisionIf(t, todoNow(s, todo.ID).DoneAt == nil, "%s disposition did not close the task", disposition)
		})
	}
}

func TestAcceptanceGapsOnlyCurrentReport(t *testing.T) {
	for _, reply := range []string{
		gapReport("Missing", "none"),
		"```markdown\n" + gapReport("Missing", "Production validation") + "\n```",
		gapReport("Missing", "Production validation") + "\n\nThe later verification resolved it.",
		gapReport("Missing", "Production validation") + "\n\n" + gapReport("Verified", "Production validation passed"),
	} {
		t.Run(reply, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, reply)
			_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": metChecks()}))
			failSupervisionIf(t, err != nil, "historical or settled report blocked: %v", err)
		})
	}
}

func TestAcceptanceGapsPreserveUnmetCheckAudit(t *testing.T) {
	for _, policy := range []string{orchestrationGuided, orchestrationAutonomous} {
		for _, disposition := range []string{"linked follow-up", "no follow-up"} {
			t.Run(policy+"/"+disposition, func(t *testing.T) {
				s, _, todo := acceptanceGapTask(t, "The available work is complete.")
				setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
				checks := metChecks()
				checks[0].Met, checks[0].Evidence = false, "Not run"
				fields := map[string]any{"verdict": reviewAccepted, "checks": checks, "note": "No follow-up: " + checks[0].Criterion + ". The experiment was retired."}
				if disposition == "linked follow-up" {
					next := createRequestAndPiece(t, s, "conv1", "Finish the remaining criterion", "", todo.ID, nil)
					fields["deferred_scope"], fields["follow_up_todo_id"] = checks[0].Criterion, next.ID
					fields["note"] = "Remaining criterion transferred to the linked task."
				}
				_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, fields))
				requireSupervisionOK(t, err)
				saved := triageLatestReview(todoNow(s, todo.ID).Supervision)
				failSupervisionIf(t, len(saved.Checks) != 2 || saved.Checks[0].Met, "unmet audit lost: %+v", saved)
			})
		}
	}
}

func TestAcceptanceGapsAllowOwnerDecision(t *testing.T) {
	s, _, todo := acceptanceGapTask(t, gapReport("Missing", "Production validation"))
	fields := map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict": reviewNeedsUser, "why_owner": "only_owner_knows",
		"reason": "Should production validation continue?", "recommend": "Retire the experiment",
		"options": []DecisionOption{
			{Label: "Retire the experiment", LeadsTo: "Record that production validation will not be pursued"},
			{Label: "Continue validation", LeadsTo: "Keep the task open for validation"},
		},
		"cost_of_waiting": "The experiment remains unvalidated.",
	}
	if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, fields)); err != nil {
		t.Fatal(err)
	}
	if current := todoNow(s, todo.ID); current.DoneAt != nil || current.Supervision.State != reviewNeedsUser {
		t.Fatalf("decision lost: %+v", current.Supervision)
	}
}

func TestAcceptanceGapsLatestAnswerSupersedesPreview(t *testing.T) {
	s, f, todo := acceptanceGapTask(t, gapReport("Missing", "Production validation"))
	f.setItems(proto.Item{Role: "assistant", Kind: proto.KindText, Text: gapReport("Verified", "Production validation passed"), TS: time.Now()})
	if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": metChecks()})); err != nil {
		t.Fatalf("stale preview overrode current report: %v", err)
	}
}

func TestAcceptanceGapsCompletionWordingIsNotGap(t *testing.T) {
	for _, evidence := range []string{"待办已全部完成", "No pending work remains", "No CI pending", "No tests pending", "There is no verification pending", "All checks passed; no pending work remains"} { // i18n-ignore: agent evidence
		t.Run(evidence, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, "The available work is complete.")
			checks := metChecks()
			checks[0].Evidence = evidence
			if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": checks})); err != nil {
				t.Fatal(err)
			}
			failSupervisionIf(t, todoNow(s, todo.ID).DoneAt == nil, "completed work was not accepted")
		})
	}
}

func TestAcceptanceGapsPendingStatesRejectMetCheck(t *testing.T) {
	// EvidenceHasGap still flags pending wording, while Met: true checks are advisory-only at task_review.
	for _, evidence := range []string{"pending", "not yet", "not yet done", "CI pending", "Local checks passed; CI pending", "Local checks passed. CI pending", "No pending work remains; CI pending"} {
		if !acceptlanding.EvidenceHasGap(evidence) {
			t.Fatalf("EvidenceHasGap(%q) = false, want true", evidence)
		}
		for _, policy := range []string{orchestrationGuided, orchestrationAutonomous} {
			t.Run(policy+"/"+evidence, func(t *testing.T) {
				s, _, todo := acceptanceGapTask(t, "The available work is complete.")
				setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
				checks := metChecks()
				checks[0].Evidence = evidence
				_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": checks, "note": "All work is finished"}))
				failSupervisionIf(t, err != nil, "all-met acceptance should not be hard-refused on evidence wording %q: %v", evidence, err)
				cur := todoNow(s, todo.ID)
				failSupervisionIf(t, cur.DoneAt == nil, "all-met acceptance did not close task")
			})
		}
	}
}

func TestAcceptanceGapsDeclineRequiresRationale(t *testing.T) {
	for _, policy := range []string{orchestrationGuided, orchestrationAutonomous} {
		t.Run(policy, func(t *testing.T) {
			s, _, todo := acceptanceGapTask(t, "The available work is complete.")
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
			checks := metChecks()
			checks[0].Met, checks[0].Evidence = false, "Not run"
			before := len(todoNow(s, todo.ID).Supervision.Reviews)
			for _, ending := range []string{"", ".", ".   ", ";   ", "; Reason:   "} {
				note := "No follow-up: " + checks[0].Criterion + ending
				_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": checks, "note": note}))
				failSupervisionIf(t, err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap"), "reason-free decline accepted: %q: %v", note, err)
				cur := todoNow(s, todo.ID)
				failSupervisionIf(t, cur.DoneAt != nil || len(cur.Supervision.Reviews) != before, "refused decline changed the task or audit")
			}
			note := "No follow-up: " + checks[0].Criterion + ". Reason: The experiment was retired."
			if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": checks, "note": note})); err != nil {
				t.Fatal(err)
			}
			saved := triageLatestReview(todoNow(s, todo.ID).Supervision)
			failSupervisionIf(t, len(saved.Checks) != 2 || saved.Checks[0].Met || saved.Checks[0].Evidence != "Not run", "unmet audit changed: %+v", saved)
		})
	}
}

// === Accept-landing wiring smoke; full rule matrix is in acceptlanding ===
func setBriefGoal(t *testing.T, s *Service, id, goal string) {
	t.Helper()
	s.tbriefs.mu.Lock()
	defer s.tbriefs.mu.Unlock()
	if tb := s.tbriefs.briefs[s.tbriefs.links[id].Brief]; tb != nil {
		tb.rec.Goal = goal
	}
}

func TestAcceptLandingGuardsWired(t *testing.T) {
	ptr := func(v bool) *bool { return &v }
	review := func(s *Service, id string, f map[string]any) error {
		_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, id, f))
		return err
	}
	s0, _, t0 := acceptanceGapTask(t, "done.") // default off: goal-only task closes as before
	setBriefGoal(t, s0, t0.ID, "merge upstream")
	requireSupervisionOK(t, review(s0, t0.ID, map[string]any{"verdict": reviewAccepted, "checks": metChecks()}))
	s, _, todo := acceptanceGapTask(t, "local commit.") // G1 on, goal demands merge, no PR -> advisory only when checks are met
	setSettings(t, s, func(v *Settings) { v.AcceptGoalLandingCheck = ptr(true) })
	setBriefGoal(t, s, todo.ID, "可合入上游")
	if err := review(s, todo.ID, map[string]any{"verdict": reviewAccepted, "note": "local", "checks": metChecks()}); err != nil {
		t.Fatalf("G1 advisory guard hard-blocked all-met acceptance: %v", err)
	}
	failSupervisionIf(t, todoNow(s, todo.ID).DoneAt == nil, "advisory G1 did not close task")
}

// multiScopeReviewTask creates a supervised task and drives its agent to pending review.
func multiScopeReviewTask(t *testing.T, title, prompt string, doneWhen []string, lastText string) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f := newQuietServiceOn(t, nil)
	f.judge = `{"verdict":"done","reason":"done"}`
	taskSpec := map[string]any{
		"title":          title,
		"prompt":         prompt,
		"machine":        "box",
		"cwd":            "/code/app",
		"readonly":       true,
		"why":            "codebase is on box",
		"done_when":      doneWhen,
		"expect_minutes": 30,
	}
	raw, err := json.Marshal(map[string]any{"tasks": []map[string]any{taskSpec}})
	requireSupervisionOK(t, err)
	if _, err := s.toolTaskPlan(context.Background(), "conv1", raw); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "agent linked", func() bool { return len(onlyTodo(s).Agents) == 1 })
	todo := onlyTodo(s)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, lastText, 0)
	waitFor(t, "pending review", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
	return s, f, todoNow(s, todo.ID)
}

func TestAcceptLeavesBriefScopeToSupervisor(t *testing.T) {
	const brief = "Scope:\n1. Ship the webhook fix\n2. Review alarm rules"
	const criterion = "Webhook fix shipped"
	s, _, todo := multiScopeReviewTask(t, "Webhook fix", brief, []string{criterion}, "Webhook fix shipped")
	worker := todo.Agents[0]
	_, reportErr := s.recordInvestigationFindings(t.Context(), todo, SessionRef{MachineID: worker.MachineID, SessionID: worker.SessionID}, []investigationFinding{}, time.Now())
	requireSupervisionOK(t, reportErr)
	raw := reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted,
		"note":    "The webhook fix shipped. Alarm rules were left untouched.",
		"checks":  []ReviewCheck{{Criterion: criterion, Met: true, Evidence: "Verified the webhook"}},
	})
	if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", raw); err != nil {
		t.Fatalf("review with explicit criteria refused based on scope prose: %v", err)
	}
	if cur := todoNow(s, todo.ID); cur.DoneAt == nil || cur.Supervision.State != reviewAccepted {
		t.Fatalf("acceptance did not close the task: %+v", cur.Supervision)
	}
}

// Verify acceptlanding.EvidenceHasGap keeps its predicate matrix while task_review(accepted) treats
// Met: true evidence wording as advisory rather than hard-refusing.
func TestGoalAcceptanceMatrix(t *testing.T) {
	for _, tc := range []struct {
		text string
		gap  bool
	}{
		{"待验证", true}, {"仍缺截图", true}, {"Checks passed\nmissing screenshots", true}, // i18n-ignore: literal agent evidence
		{"pending", true}, {"not yet", true}, {"not yet done", true}, {"CI pending", true},
		{"待执行", true}, {"未完成", true}, {"测试尚未完成", true}, {"线上未验证", true}, // i18n-ignore: literal agent evidence
		{"待办已全部完成", false}, {"未发现错误", false}, {"No pending work remains", false}, // i18n-ignore: literal completed/negative agent evidence
		{"Pending checks are complete", false}, {"Verified the missing-field regression", false},
		{"No pending work remains; 待执行", true}, // i18n-ignore: negation does not settle a later gap
		{"Pending checks are complete; CI pending", true},
		{"CI pending; Pending checks are complete", true},
		{"Pending checks are complete; No pending work remains", false},
		{"Pending checks are incomplete", true},
		{"Pending checks are complete but CI is pending", true},
	} {
		t.Run(tc.text, func(t *testing.T) {
			if got := acceptlanding.EvidenceHasGap(tc.text); got != tc.gap {
				t.Errorf("gap=%v, want %v", got, tc.gap)
			}
			for _, policy := range []string{orchestrationGuided, orchestrationAutonomous} {
				t.Run(policy, func(t *testing.T) {
					s, _, todo := acceptanceGapTask(t, "The analysis is ready.")
					setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
					checks := metChecks()
					checks[0].Evidence = tc.text
					_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
						"verdict": reviewAccepted, "note": "Verified result", "checks": checks,
					}))
					current := todoNow(s, todo.ID)
					if err != nil {
						t.Errorf("all-met evidence refused: %v", err)
					}
					if current.DoneAt == nil {
						t.Error("all-met evidence did not close the task")
					}
				})
			}
		})
	}
}

func TestAcceptLandingGuardsForWritableInvestigation(t *testing.T) {
	s, _, todo := acceptanceGapTask(t, "local commit.")
	on := true
	setSettings(t, s, func(v *Settings) { v.AcceptGoalLandingCheck = &on })
	setBriefGoal(t, s, todo.ID, "merge upstream")
	optIntoFindingReports(t, s, todo.ID)
	// G1/G2 are advisory-only; structural investigation findings review still gates closure.
	_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "checks": metChecks()}))
	if err == nil || strings.Contains(err.Error(), "goal landing not evidenced") || todoNow(s, todo.ID).DoneAt != nil {
		t.Fatalf("expected structural investigation findings gate (not G1 text refusal): %v", err)
	}
	setSettings(t, s, func(v *Settings) { v.AcceptGoalLandingCheck = nil; v.AcceptUnlandedFollowupRequired = &on })
	_, err = s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "note": "I committed locally on a feature branch", "checks": metChecks()}))
	if err == nil || strings.Contains(err.Error(), "unlanded delivery needs a follow-up") || todoNow(s, todo.ID).DoneAt != nil {
		t.Fatalf("expected structural investigation findings gate (not G2 text refusal): %v", err)
	}
}
