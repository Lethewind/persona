package transcript

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// This file pins the nine high-confidence boundary defects found by the automated review of PR #35876
// (Refs #35466, Refs #28869). Every case states the fail-closed rule: fold only independently verified,
// losslessly-foldable pure-background rounds; any owner boundary survives as raw items.

func reviewTS(seq int) time.Time { return time.Unix(1700000000+int64(seq), 0) }

func reviewItem(id string, seq int, role, kind, text string) proto.Item {
	return proto.Item{ID: id, Seq: seq, TS: reviewTS(seq), Role: role, Kind: kind, Text: text}
}

func countBackgroundFolds(items []proto.Item) int {
	n := 0
	for _, it := range items {
		if it.Kind == proto.KindFold && it.Fold != nil && it.Fold.Scope == proto.FoldScopeBackground {
			n++
		}
	}
	return n
}

func assertNoBackgroundFold(t *testing.T, label string, items []proto.Item) {
	t.Helper()
	if n := countBackgroundFolds(items); n != 0 {
		t.Fatalf("%s: expected no background fold, got %d: %+v", label, n, items)
	}
}

// reviewToolRound builds a supervision-provenance round whose only deciding boundary is one paired tool outcome.
func reviewToolRound(opening proto.Item, id, name, input, result string) []proto.Item {
	return []proto.Item{
		opening,
		bgCall(11, id, name, input),
		bgResult(12, id, result),
	}
}

func reviewSupervisionOpening() proto.Item {
	return bgUser(10, "supervise the routine", &proto.MessageSource{Kind: proto.SourceSupervision})
}

// #1 (P1): a settled approval/review call must never override owner protection or promote a source-less prompt.
func TestReview1_SettledApprovalNeverOverridesProtection(t *testing.T) {
	reviewResult := `{"background":true,"message":"accepted internally"}`
	reviewCall := `{"verdict":"accepted"}`
	cases := []struct {
		name    string
		opening proto.Item
	}{
		{"source-less ordinary owner prompt", reviewItem("plain", 10, "user", proto.KindText, "please review and approve this")},
		{"owner_quoted supervision", bgUser(10, "quoted", &proto.MessageSource{Kind: proto.SourceSupervision, OwnerQuoted: true})},
		{"owner_subscribed notice", bgUser(10, "subscribed", &proto.MessageSource{Kind: proto.SourceNotice, OwnerSubscribed: true})},
		{"owner_quoted conversation relay", bgUser(10, "quote", &proto.MessageSource{Kind: proto.SourceConversation, OwnerQuoted: true})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			items := reviewToolRound(tc.opening, "rev1", "task_review", reviewCall, reviewResult)
			got := FoldBackground(items, BackgroundFoldOptions{})
			assertNoBackgroundFold(t, tc.name, got)
			if len(got) != len(items) {
				t.Fatalf("%s: protected round must survive whole: %d -> %d", tc.name, len(items), len(got))
			}
		})
	}

	// Positive control: independently verified supervision provenance with a background-marked accepted review folds.
	got := FoldBackground(reviewToolRound(reviewSupervisionOpening(), "rev-ok", "task_review", reviewCall, reviewResult), BackgroundFoldOptions{})
	if len(got) != 1 || got[0].Fold == nil {
		t.Fatalf("verified background review should fold to one placeholder: %+v", got)
	}
	if cat := got[0].Fold.Categories[0].Kind; cat != proto.FoldCategorySettledApproval {
		t.Fatalf("category = %q want settled_approval", cat)
	}
}

// #2 (P1): a genuine queued owner text/image is a protected boundary; a queued automated injection is absorbed.
func TestReview2_QueuedOwnerMessageIsBoundary(t *testing.T) {
	patrol := func(base int, id string) []proto.Item {
		return []proto.Item{
			bgUser(base, "routine patrol", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "daily"}),
			bgCall(base+1, id, "Bash", `{"command":"date"}`),
			bgResult(base+2, id, "ok"),
		}
	}

	t.Run("queued owner text splits patrol runs", func(t *testing.T) {
		q := reviewItem("q-text", 20, "user", proto.KindText, "Also check the calendar")
		q.Queued = true
		items := append(append(patrol(10, "a"), q), patrol(30, "b")...)
		got := FoldBackground(items, BackgroundFoldOptions{})
		if n := countBackgroundFolds(got); n != 2 {
			t.Fatalf("want two patrol folds separated by the queued message, got %d: %+v", n, got)
		}
		found := false
		for _, it := range got {
			if it.Seq == 20 && it.Queued && it.Text == "Also check the calendar" {
				found = true
			}
		}
		if !found {
			t.Fatalf("queued owner text must survive as a raw item: %+v", got)
		}
	})

	t.Run("queued owner image is a boundary", func(t *testing.T) {
		q := proto.Item{ID: "q-img", Seq: 20, TS: reviewTS(20), Role: "user", Kind: proto.KindImage, Queued: true}
		items := append(append(patrol(10, "a"), q), patrol(30, "b")...)
		got := FoldBackground(items, BackgroundFoldOptions{})
		if n := countBackgroundFolds(got); n != 2 {
			t.Fatalf("queued owner image must split runs, got folds=%d: %+v", n, got)
		}
		found := false
		for _, it := range got {
			if it.Seq == 20 && it.Kind == proto.KindImage {
				found = true
			}
		}
		if !found {
			t.Fatalf("queued owner image must survive raw: %+v", got)
		}
	})

	t.Run("queued automated system injection stays absorbed", func(t *testing.T) {
		qAuto := reviewItem("q-auto", 20, "user", proto.KindText, "")
		qAuto.Queued = true
		qAuto.Injected = &proto.Injected{Kind: proto.InjectedSystem, State: "supervise", Level: "triage", Line: "check tasks"}
		items := append(patrol(10, "a"), qAuto)
		got := FoldBackground(items, BackgroundFoldOptions{})
		if n := countBackgroundFolds(got); n != 1 || len(got) != 1 {
			t.Fatalf("automated queued injection must be absorbed into one fold: %+v", got)
		}
	})

	// Direct port of web turns.background.test.ts: the scheduled round with a narration closes folds, while the queued
	// owner message plus its substantive answer remain a visible segment.
	t.Run("client fixture scheduled narration + queued owner answer", func(t *testing.T) {
		scheduled := bgUser(1, "scheduled run", &proto.MessageSource{Kind: proto.SourceScheduledTask})
		narration := bgAssistantText(2, "checking things")
		narration.Narration = true
		mine := reviewItem("mine", 3, "user", proto.KindText, "Also check the calendar")
		mine.Queued = true
		answer := bgAssistantText(4, "I checked the calendar and ...")
		got := FoldBackground([]proto.Item{scheduled, narration, mine, answer}, BackgroundFoldOptions{})
		if n := countBackgroundFolds(got); n != 1 {
			t.Fatalf("want one scheduled fold + one visible owner segment, got %d folds: %+v", n, got)
		}
		seqs := map[int]bool{}
		for _, it := range got {
			if it.Kind != proto.KindFold {
				seqs[it.Seq] = true
			}
		}
		if !seqs[3] || !seqs[4] {
			t.Fatalf("queued message and its answer must survive raw, got %+v", got)
		}
	})
}

// #3 (P1): successful owner-facing tool outcomes are hard boundaries; only explicit P1 background news and internal
// escalations fold.
func TestReview3_OwnerFacingToolOutcomes(t *testing.T) {
	cases := []struct {
		name     string
		id       string
		name_    string
		input    string
		result   string
		wantFold bool
		category proto.FoldBackgroundCategory
	}{
		{"plain notify_user rings owner", "n1", "notify_user", `{"message":"done"}`, `{"sent":true}`, false, ""},
		{"P0 notify_user rings owner", "n2", "notify_user", `{"push_level":"P0","message":"x"}`, `{"sent":true}`, false, ""},
		{"P1 news with owner quote rings owner", "n3", "notify_user", `{"push_level":"P1","owner_quote":"what I said"}`, `{"sent":true}`, false, ""},
		{"explicit P1 background news folds", "n4", "notify_user", `{"push_level":"P1"}`, `{"sent":true}`, true, proto.FoldCategorySupervision},
		{"task_review needs_user protected", "r1", "task_review", `{"verdict":"needs_user"}`, `{"needs":true}`, false, ""},
		{"task_review accepted user_check protected", "r2", "task_review", `{"verdict":"accepted","user_check":true}`, `{"background":true}`, false, ""},
		// Plan A (#36137): an autonomous accepted closeout folds even without an explicit background marker or a
		// parseable receipt — the receipt marker and a prose conclusion no longer split a background run.
		{"task_review accepted unmarked receipt folds", "r3", "task_review", `{"verdict":"accepted"}`, `{"message":"accepted"}`, true, proto.FoldCategorySettledApproval},
		{"task_review accepted legacy unparseable receipt folds", "r4", "task_review", `{"verdict":"accepted"}`, `the review is accepted`, true, proto.FoldCategorySettledApproval},
		{"task_review accepted background receipt folds", "r5", "task_review", `{"verdict":"accepted"}`, `{"background":true}`, true, proto.FoldCategorySettledApproval},
		{"ask_escalate owner-bound false protected", "e1", "ask_escalate", `{}`, `{"background":false}`, false, ""},
		{"ask_escalate unrecognized owner text protected", "e2", "ask_escalate", `{}`, `Escalated to the owner for a decision.`, false, ""},
		{"ask_escalate internal JSON folds", "e3", "ask_escalate", `{}`, `{"background":true,"message":"climbed"}`, true, proto.FoldCategorySettledApproval},
		{"ask_escalate legacy custody-chain text folds", "e4", "ask_escalate", `{}`, `The card went one level up its custody chain, to conv-9.`, true, proto.FoldCategorySettledApproval},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			items := reviewToolRound(reviewSupervisionOpening(), tc.id, tc.name_, tc.input, tc.result)
			got := FoldBackground(items, BackgroundFoldOptions{})
			folds := countBackgroundFolds(got)
			if tc.wantFold {
				if folds != 1 {
					t.Fatalf("expected fold, got folds=%d items=%+v", folds, got)
				}
				if tc.category != "" && got[0].Fold.Categories[0].Kind != tc.category {
					t.Fatalf("category=%q want %q (all=%+v)", got[0].Fold.Categories[0].Kind, tc.category, got[0].Fold.Categories)
				}
			} else {
				if folds != 0 || len(got) != len(items) {
					t.Fatalf("owner-facing outcome must survive whole, folds=%d items=%+v", folds, got)
				}
			}
		})
	}
}

// #4 (Plan A, #36137): a substantive final prose reply inside a non-user background round is background activity too
// and folds by default; a prose conclusion no longer splits a contiguous background run. The genuine hard boundaries
// (an explicitly user-visible supervision finish) still protect the round, and narration / heartbeat / blank closes
// continue to fold.
func TestReview4_SubstantiveFinalReply(t *testing.T) {
	t.Run("scheduled substantive answer folds as background", func(t *testing.T) {
		items := []proto.Item{
			bgUser(10, "scheduled run", &proto.MessageSource{Kind: proto.SourceScheduledTask}),
			bgAssistantText(11, "The scheduled report is ready with three findings."),
		}
		if got := FoldBackground(items, BackgroundFoldOptions{}); countBackgroundFolds(got) != 1 {
			t.Fatalf("scheduled answer is background activity and must fold: %+v", got)
		}
	})

	t.Run("ordinary relay substantive answer folds as background", func(t *testing.T) {
		items := []proto.Item{
			bgUser(10, "relay result", &proto.MessageSource{Kind: proto.SourceConversation}),
			bgAssistantText(11, "Here is the answer the other conversation produced."),
		}
		if got := FoldBackground(items, BackgroundFoldOptions{}); countBackgroundFolds(got) != 1 {
			t.Fatalf("relay answer is background activity and must fold: %+v", got)
		}
	})

	t.Run("scheduled intermediate narration still folds", func(t *testing.T) {
		narration := bgAssistantText(11, "compiling the report")
		narration.Narration = true
		items := []proto.Item{
			bgUser(10, "scheduled run", &proto.MessageSource{Kind: proto.SourceScheduledTask}),
			narration,
			bgCall(12, "s1", "Bash", `{"command":"echo"}`), bgResult(13, "s1", "ok"),
		}
		if got := FoldBackground(items, BackgroundFoldOptions{}); countBackgroundFolds(got) != 1 {
			t.Fatalf("narration + tool terminal should fold: %+v", got)
		}
	})

	t.Run("silent supervision finish plus trailing prose folds", func(t *testing.T) {
		items := []proto.Item{
			reviewSupervisionOpening(),
			bgCall(11, "fin", "supervision_finish", `{}`),
			bgResult(12, "fin", `{"visibility":"silent"}`),
			bgAssistantText(13, "finished quietly"),
		}
		if got := FoldBackground(items, BackgroundFoldOptions{}); countBackgroundFolds(got) != 1 {
			t.Fatalf("silent finish round must fold despite trailing prose: %+v", got)
		}
	})

	t.Run("user-visible supervision finish still protected", func(t *testing.T) {
		items := []proto.Item{
			reviewSupervisionOpening(),
			bgCall(11, "fin", "supervision_finish", `{"visibility":"user"}`),
			bgResult(12, "fin", `{"visibility":"user"}`),
			bgAssistantText(13, "done for the owner"),
		}
		assertNoBackgroundFold(t, "user finish", FoldBackground(items, BackgroundFoldOptions{}))
	})

	t.Run("narration and heartbeat closing remarks fold", func(t *testing.T) {
		for _, mark := range []struct {
			name string
			set  func(*proto.Item)
		}{
			{"narration", func(it *proto.Item) { it.Narration = true }},
			{"heartbeat quiet", func(it *proto.Item) { it.CodexHeartbeatQuiet = true }},
			{"blank", func(it *proto.Item) { it.Text = "   " }},
		} {
			t.Run(mark.name, func(t *testing.T) {
				last := bgAssistantText(11, "closing remark")
				mark.set(&last)
				items := []proto.Item{
					bgUser(10, "patrol", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "p"}),
					last,
				}
				if got := FoldBackground(items, BackgroundFoldOptions{}); countBackgroundFolds(got) != 1 {
					t.Fatalf("%s closing must fold: %+v", mark.name, got)
				}
			})
		}
	})
}

// #5 (P2): only a completed task notice folds; needs/failed/interrupted stay visible even with notice provenance.
func TestReview5_TaskNoticeStateGate(t *testing.T) {
	for _, state := range []string{"needs", "failed", "interrupted"} {
		t.Run("structured notice "+state+" protected", func(t *testing.T) {
			opening := bgUser(10, "task update", &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona"})
			opening.Injected = &proto.Injected{Kind: proto.InjectedTaskNotice, State: state, Line: "task " + state}
			items := []proto.Item{opening, bgCall(11, "n", "Bash", `{}`), bgResult(12, "n", "ok")}
			assertNoBackgroundFold(t, state, FoldBackground(items, BackgroundFoldOptions{}))
		})
	}

	t.Run("done notice folds", func(t *testing.T) {
		opening := bgUser(10, "task update", &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona"})
		opening.Injected = &proto.Injected{Kind: proto.InjectedTaskNotice, State: "done", Line: "task done"}
		items := []proto.Item{opening, bgCall(11, "n", "Bash", `{}`), bgResult(12, "n", "ok")}
		if got := FoldBackground(items, BackgroundFoldOptions{}); countBackgroundFolds(got) != 1 {
			t.Fatalf("done notice must fold: %+v", got)
		}
	})

	t.Run("plain notice without task_notice state folds", func(t *testing.T) {
		opening := bgUser(10, "informational notice", &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona"})
		items := []proto.Item{opening, bgCall(11, "n", "Bash", `{}`), bgResult(12, "n", "ok")}
		if got := FoldBackground(items, BackgroundFoldOptions{}); countBackgroundFolds(got) != 1 {
			t.Fatalf("generic notice should keep its prior fold category: %+v", got)
		}
	})
}

// #6 (P2): owner_quote nested in a persona_call/persona_tool_call arguments envelope is still a boundary.
func TestReview6_EnvelopeOwnerQuoteUnwrapped(t *testing.T) {
	for _, toolName := range []string{compat.FoldCallTool, compat.FoldCallAlias} {
		t.Run(toolName+" owner_quote protected", func(t *testing.T) {
			env, err := json.Marshal(map[string]any{
				"name":      "notify_user",
				"arguments": map[string]any{"owner_quote": "the owner's exact words"},
			})
			if err != nil {
				t.Fatal(err)
			}
			use := proto.Item{ID: "c11", Seq: 11, TS: reviewTS(11), Role: "assistant", Kind: proto.KindToolUse,
				ToolUseID: "env1", ToolName: toolName, ToolInput: env}
			res := bgResult(12, "env1", `{"sent":true}`)
			items := []proto.Item{reviewSupervisionOpening(), use, res}
			assertNoBackgroundFold(t, toolName, FoldBackground(items, BackgroundFoldOptions{}))
		})

		t.Run(toolName+" P1 background news folds", func(t *testing.T) {
			env, err := json.Marshal(map[string]any{
				"name":      "notify_user",
				"arguments": map[string]any{"push_level": "P1"},
			})
			if err != nil {
				t.Fatal(err)
			}
			use := proto.Item{ID: "c11", Seq: 11, TS: reviewTS(11), Role: "assistant", Kind: proto.KindToolUse,
				ToolUseID: "env2", ToolName: toolName, ToolInput: env}
			res := bgResult(12, "env2", `{"sent":true}`)
			items := []proto.Item{reviewSupervisionOpening(), use, res}
			if got := FoldBackground(items, BackgroundFoldOptions{}); countBackgroundFolds(got) != 1 {
				t.Fatalf("unwrapped P1 news should fold: %+v", got)
			}
		})
	}
}

// #7 (P2): historical message-source metadata and canonical owner-request relay blocks recover owner protection even
// when the structured Source flags are absent.
func TestReview7_LegacyProvenanceRecovered(t *testing.T) {
	t.Run("embedded owner_subscribed metadata", func(t *testing.T) {
		text := prompts.MessageSourceText("watch this subscribed task",
			&proto.MessageSource{Kind: proto.SourceNotice, OwnerSubscribed: true})
		opening := reviewItem("leg-sub", 10, "user", proto.KindText, text)
		items := reviewToolRound(opening, "r1", "task_review", `{"verdict":"accepted"}`, `{"background":true}`)
		assertNoBackgroundFold(t, "owner_subscribed metadata", FoldBackground(items, BackgroundFoldOptions{}))
	})

	t.Run("embedded owner_quoted metadata", func(t *testing.T) {
		text := prompts.MessageSourceText("relay that quotes the owner",
			&proto.MessageSource{Kind: proto.SourceConversation, OwnerQuoted: true})
		opening := reviewItem("leg-q", 10, "user", proto.KindText, text)
		items := reviewToolRound(opening, "r2", "notify_user", `{"owner_quote":"x"}`, `{"sent":true}`)
		assertNoBackgroundFold(t, "owner_quoted metadata", FoldBackground(items, BackgroundFoldOptions{}))
	})

	t.Run("canonical relay with owner-request block protected", func(t *testing.T) {
		relay := prompts.RenderRelay(prompts.Relay{
			FromID: "conv-1", FromTitle: "Research", Tool: "conversation_send", Hop: 1, MaxHops: 3,
			Text:  "Read the result and continue.",
			Quote: &prompts.RelayQuote{ID: "owner-msg-9", At: time.Unix(1700000000, 0), Main: true, Text: "ship it"},
		})
		opening := reviewItem("leg-relay", 10, "user", proto.KindText, relay)
		items := reviewToolRound(opening, "r3", "task_review", `{"verdict":"accepted"}`, `{"background":true}`)
		assertNoBackgroundFold(t, "owner-request relay", FoldBackground(items, BackgroundFoldOptions{}))
	})

	t.Run("plain canonical relay without quote still folds as conversation", func(t *testing.T) {
		relay := prompts.RenderRelay(prompts.Relay{
			FromID: "conv-1", FromTitle: "Research", Tool: "conversation_send", Hop: 1, MaxHops: 3,
			Text: "Read the result.",
		})
		opening := reviewItem("leg-plain", 10, "user", proto.KindText, relay)
		items := []proto.Item{opening, bgCall(11, "r4", "Bash", `{"command":"ok"}`), bgResult(12, "r4", "ok")}
		got := FoldBackground(items, BackgroundFoldOptions{})
		if n := countBackgroundFolds(got); n != 1 {
			t.Fatalf("unquoted legacy relay is background conversation: %+v", got)
		}
		if got[0].Fold.Categories[0].Kind != proto.FoldCategoryConversation {
			t.Fatalf("category=%q want conversation", got[0].Fold.Categories[0].Kind)
		}
	})
}

// #8 (P2): a task_plan receipt naming an open (awaiting Start) plan id is a hard boundary; a different/closed id folds.
func TestReview8_OpenTaskPlanIDBoundary(t *testing.T) {
	planRound := func(receipt string, envelope bool) []proto.Item {
		var use proto.Item
		if envelope {
			env, _ := json.Marshal(map[string]any{
				"name":      "task_plan",
				"arguments": map[string]any{"plan_id": "plan-open-1"},
			})
			use = proto.Item{ID: "c11", Seq: 11, TS: reviewTS(11), Role: "assistant", Kind: proto.KindToolUse,
				ToolUseID: "plan1", ToolName: compat.FoldCallTool, ToolInput: env}
		} else {
			use = bgCall(11, "plan1", "task_plan", `{"plan_id":"plan-open-1"}`)
		}
		return []proto.Item{reviewSupervisionOpening(), use, bgResult(12, "plan1", receipt)}
	}

	t.Run("open plan id protects", func(t *testing.T) {
		got := FoldBackground(planRound(`{"plan_id":"plan-open-1","state":"open"}`, false),
			BackgroundFoldOptions{}.WithActivePlanIDs([]string{"plan-open-1"}))
		assertNoBackgroundFold(t, "open plan", got)
	})

	t.Run("open plan id via id fallback and envelope", func(t *testing.T) {
		got := FoldBackground(planRound(`{"id":"plan-open-2"}`, true),
			BackgroundFoldOptions{}.WithActivePlanIDs([]string{"plan-open-2"}))
		assertNoBackgroundFold(t, "envelope plan id", got)
	})

	t.Run("different plan id folds", func(t *testing.T) {
		got := FoldBackground(planRound(`{"plan_id":"plan-closed-9"}`, false),
			BackgroundFoldOptions{}.WithActivePlanIDs([]string{"plan-open-1"}))
		if countBackgroundFolds(got) != 1 {
			t.Fatalf("receipt plan not in active set should fold: %+v", got)
		}
	})

	t.Run("no active plan set keeps intrinsic folding", func(t *testing.T) {
		got := FoldBackground(planRound(`{"plan_id":"plan-open-1"}`, false), BackgroundFoldOptions{})
		if countBackgroundFolds(got) != 1 {
			t.Fatalf("without plan injection the round folds: %+v", got)
		}
	})
}
