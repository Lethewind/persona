package transcript

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A result with the same ToolUseID in a later round must not pair an earlier round's call (#37329).
func TestFoldBackgroundPairingStaysInsideTheRound(t *testing.T) {
	opening := func(seq int) proto.Item {
		return bgUser(seq, "patrol", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "routine"})
	}
	items := []proto.Item{
		opening(10),
		bgCall(11, "shared-id", "Bash", `{}`),
		opening(20),
		bgResult(21, "shared-id", "ok"),
	}
	got := FoldBackground(items, BackgroundFoldOptions{})
	for _, it := range got {
		if it.Kind == proto.KindToolUse && it.ToolUseID == "shared-id" {
			return // the unpaired first-round call stayed raw and visible
		}
	}
	t.Fatalf("first-round call was folded using another round's result: %+v", got)
}

// Incomplete, clipped or missing action receipts fail closed before the ordinary IsError skip. The error flag is set
// in every case to prove the completeness check runs first (#37329).
func TestFoldBackgroundIncompleteActionReceiptsStayVisible(t *testing.T) {
	type mutation struct {
		input      string
		useStored  bool
		useClip    bool
		resultFull bool
		resultClip bool
	}
	cases := []struct {
		name string
		tool string
		in   mutation
	}{
		{name: "review stored truncation", tool: "task_review", in: mutation{input: `{"verdict":"accepted"}`, useStored: true}},
		{name: "review clipped arguments", tool: "task_review", in: mutation{input: `{"verdict":"accepted"}`, useClip: true}},
		{name: "ask user clipped result", tool: "ask_user", in: mutation{input: `{}`, resultClip: true}},
		{name: "escalate partial result", tool: "ask_escalate", in: mutation{input: `{}`, resultFull: true}},
		{name: "approval clipped arguments", tool: "request_plan", in: mutation{input: `{"plan_id":"p1"}`, useClip: true}},
		{name: "plan partial result", tool: "task_plan", in: mutation{input: `{}`, resultFull: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			use := bgCall(11, "action-1", tc.tool, tc.in.input)
			if tc.in.useStored {
				use.Stored = &proto.StoredItem{Complete: false, SourceBytes: 900000}
			}
			if tc.in.useClip {
				use.ToolInput = json.RawMessage(`{"zz_persona_clipped":true}`)
			}
			result := bgResult(12, "action-1", `{"background":true}`)
			result.IsError = true
			if tc.in.resultFull {
				result.FullSize = 4096
			}
			if tc.in.resultClip {
				result.Text = `{"zz_persona_clipped":true}`
			}
			items := []proto.Item{reviewSupervisionOpening(), use, result}
			assertNoBackgroundFold(t, tc.name, FoldBackground(items, BackgroundFoldOptions{}))
		})
	}

	t.Run("missing result", func(t *testing.T) {
		items := []proto.Item{
			reviewSupervisionOpening(),
			bgCall(11, "action-missing", "ask_user", `{}`),
		}
		assertNoBackgroundFold(t, "missing result", FoldBackground(items, BackgroundFoldOptions{}))
	})
}

func TestTaskReviewUnknownVerdictFailsClosed(t *testing.T) {
	result := bgResult(12, "rv", `{"background":true}`)
	for _, input := range []string{
		`{"verdict":"a_future_verdict"}`,
		`{"verdict":""}`,
		`{}`,
		`null`,
	} {
		if !taskReviewIsOwnerFacing(json.RawMessage(input), &result) {
			t.Fatalf("unknown verdict input %s must stay visible", input)
		}
	}
	if taskReviewIsOwnerFacing(json.RawMessage(`{"verdict":"accepted"}`), &result) {
		t.Fatal("a complete autonomous accepted review must remain foldable")
	}
	if taskReviewIsOwnerFacing(json.RawMessage(`{"verdict":"parked"}`), &result) {
		t.Fatal("an internally parked review must remain foldable")
	}

	items := reviewToolRound(reviewSupervisionOpening(), "rv-future", "task_review",
		`{"verdict":"a_future_verdict"}`, `{"background":true}`)
	assertNoBackgroundFold(t, "unknown verdict round", FoldBackground(items, BackgroundFoldOptions{}))
}

func TestSettledApprovalCategoryRequiresCompleteKnownOutcome(t *testing.T) {
	use := bgCall(11, "rv", "task_review", `{"verdict":"accepted"}`)
	result := bgResult(12, "rv", `{"background":true}`)
	if _, ok := settledApprovalCategory([]proto.Item{use, result}); !ok {
		t.Fatal("a complete accepted review must classify as settled_approval")
	}

	unknown := use
	unknown.ToolInput = json.RawMessage(`{"verdict":"future"}`)
	if _, ok := settledApprovalCategory([]proto.Item{unknown, result}); ok {
		t.Fatal("an unknown verdict must not classify as settled_approval")
	}

	incomplete := result
	incomplete.Stored = &proto.StoredItem{Complete: false, SourceBytes: 100}
	if _, ok := settledApprovalCategory([]proto.Item{use, incomplete}); ok {
		t.Fatal("an incomplete result must not classify as settled_approval")
	}

	if _, ok := settledApprovalCategory([]proto.Item{use}); ok {
		t.Fatal("a missing result must not classify as settled_approval")
	}
}
