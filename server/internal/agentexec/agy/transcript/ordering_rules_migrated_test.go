package transcript_test

// Migrated from server/internal/node/agytranscript_test.go (#33387, W10-1c2):
// the step ordering, parallel-call pairing, interrupted-note and tool-output
// stripping rules are pure projections already owned by
// agentexec/agy/transcript. Assertions are preserved verbatim; only root
// aliases resolve to the domain package and the shared conversation id is
// copied with the migTran prefix.

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	transcript "github.com/nwverse/persona/server/internal/agentexec/agy/transcript"
)

const migTranTestID = "11111111-2222-4333-8444-555555555555"

func TestAgyParallelResultsOutOfOrderPairWithTheirOwnCalls(t *testing.T) {
	const early = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-01-01T00:00:00Z","content":"go"}
{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-01-01T00:00:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"tail log"}},{"name":"manage_task","args":{"Action":"status"}}]}
{"step_index":3,"type":"GENERIC","status":"INVALID","created_at":"2026-01-01T00:00:02Z","content":"Error invalid tool call","error":"invalid arguments"}
`
	const late = `{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:02Z","content":"tail output"}
{"step_index":4,"type":"PLANNER_RESPONSE","created_at":"2026-01-01T00:00:03Z","tool_calls":[{"name":"view_file","args":{"AbsolutePath":"/tmp/a"}}]}
{"step_index":5,"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:04Z","content":"file body"}
`
	steps, before := transcript.ParseSteps([]byte(early), migTranTestID)
	if len(steps) != 3 {
		t.Fatalf("early steps = %d", len(steps))
	}
	steps, after := transcript.ParseSteps([]byte(early+late), migTranTestID)
	var order []int
	for _, s := range steps {
		order = append(order, s.Seq())
	}
	if want := []int{1, 2, 3, 4, 5, 6}; !slices.Equal(order, want) {
		t.Fatalf("step order = %v, want %v: a late step keeps its place and nothing is dropped", order, want)
	}
	if after.Branch() != before.Branch() {
		t.Errorf("a late arrival is not a rewind, but the branch went from %q to %q", before.Branch(), after.Branch())
	}
	if after.Native() == before.Native() {
		t.Errorf("watchers must learn that earlier items changed: native stayed %q", after.Native())
	}
	history := transcript.MapHistory(steps, time.Time{}, nil)
	results := map[string]string{}
	failed := map[string]bool{}
	for _, it := range history.Items() {
		if it.Kind == "tool_result" {
			results[it.ToolUseID], failed[it.ToolUseID] = it.Text, it.IsError
		}
	}
	var got []string
	var uses []string
	for _, it := range history.Items() {
		if it.Kind == "tool_use" {
			uses = append(uses, it.ToolUseID)
			got = append(got, results[it.ToolUseID])
		}
	}
	if want := []string{"tail output", "invalid arguments", "file body"}; !slices.Equal(got, want) {
		t.Fatalf("results by call = %q, want %q", got, want)
	}
	if !failed[uses[1]] {
		t.Error("the invalid call's result is an error")
	}
}

func TestAgyCallWithoutResultDoesNotShiftLaterResults(t *testing.T) {
	step := func(i int, typ, extra string) string {
		return `{"step_index":` + strconv.Itoa(i) + `,"type":"` + typ + `","status":"DONE","created_at":"2026-01-01T00:00:00Z"` + extra + "}\n"
	}
	calls := func(names ...string) string {
		var parts []string
		for _, n := range names {
			parts = append(parts, `{"name":"`+n+`","args":{}}`)
		}
		return `,"tool_calls":[` + strings.Join(parts, ",") + `]`
	}
	fixture := step(0, "USER_INPUT", `,"source":"USER_EXPLICIT","content":"go"`) +
		step(1, "PLANNER_RESPONSE", calls("view_file", "run_command")) +
		step(2, "GENERIC", `,"content":"first"`) + // the second call was interrupted: no result
		step(3, "USER_INPUT", `,"source":"USER_EXPLICIT","content":"again"`) +
		step(4, "PLANNER_RESPONSE", calls("view_file")) +
		step(5, "GENERIC", `,"content":"second"`) +
		step(6, "PLANNER_RESPONSE", calls("view_file", "grep_search")) +
		step(7, "SYSTEM_MESSAGE", `,"content":"a background task finished"`) +
		step(8, "GENERIC", `,"content":"third"`) +
		step(9, "GENERIC", `,"content":"fourth"`)
	steps, _ := transcript.ParseSteps([]byte(fixture), migTranTestID)
	history := transcript.MapHistory(steps, time.Time{}, nil)
	results := map[string]string{}
	for _, it := range history.Items() {
		if it.Kind == "tool_result" {
			results[it.ToolUseID] = it.Text
		}
	}
	var got []string
	for _, it := range history.Items() {
		if it.Kind == "tool_use" {
			got = append(got, results[it.ToolUseID])
		}
	}
	if want := []string{"first", "", "second", "third", "fourth"}; !slices.Equal(got, want) {
		t.Fatalf("results by call = %q, want %q", got, want)
	}
}

func TestAgyParallelEarlyResultPairsByStepIndex(t *testing.T) {
	resultsByCall := func(fixture string) (uses []string, got []string, failed map[string]bool, mediaCallIDs map[string]string) {
		steps, _ := transcript.ParseSteps([]byte(fixture), migTranTestID)
		history := transcript.MapHistory(steps, time.Time{}, nil)
		results := map[string]string{}
		failed = map[string]bool{}
		mediaCallIDs = map[string]string{}
		for _, it := range history.Items() {
			switch it.Kind {
			case "tool_result":
				results[it.ToolUseID], failed[it.ToolUseID] = it.Text, it.IsError
			case "image":
				mediaCallIDs[it.ID] = it.ToolUseID
			}
		}
		for _, it := range history.Items() {
			if it.Kind == "tool_use" {
				uses = append(uses, it.ToolUseID)
				got = append(got, results[it.ToolUseID])
			}
		}
		return uses, got, failed, mediaCallIDs
	}

	t.Run("fast_failing_second_call_before_first_finishes", func(t *testing.T) {
		const fixture = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-01-01T00:00:00Z","content":"go"}
{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-01-01T00:00:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"tail log"}},{"name":"manage_task","args":{"Action":"status"}}]}
{"step_index":3,"type":"GENERIC","status":"INVALID","created_at":"2026-01-01T00:00:02Z","content":"Error invalid tool call","error":"invalid arguments","media":[{"mime_type":"image/png","uri":"steps/3/err.png"}]}
`
		uses, got, failed, mediaCallIDs := resultsByCall(fixture)
		if want := []string{"", "invalid arguments"}; !slices.Equal(got, want) {
			t.Fatalf("results by call = %q, want %q", got, want)
		}
		if failed[uses[0]] || !failed[uses[1]] {
			t.Fatalf("failed flags = [%v, %v], want [false, true]", failed[uses[0]], failed[uses[1]])
		}
		for id, callID := range mediaCallIDs {
			if callID != uses[1] {
				t.Fatalf("media %s ToolUseID = %q, want %q", id, callID, uses[1])
			}
		}
	})

	t.Run("first_of_three_missing_later_two_keep_own_slots", func(t *testing.T) {
		const fixture = `{"step_index":10,"type":"PLANNER_RESPONSE","created_at":"2026-01-01T00:00:01Z","tool_calls":[{"name":"run_command","args":{}},{"name":"view_file","args":{}},{"name":"grep_search","args":{}}]}
{"step_index":13,"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:02Z","content":"third"}
{"step_index":12,"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:03Z","content":"second"}
`
		_, got, _, _ := resultsByCall(fixture)
		if want := []string{"", "second", "third"}; !slices.Equal(got, want) {
			t.Fatalf("results by call = %q, want %q", got, want)
		}
	})

	t.Run("nil_tool_call_slot_does_not_shift_sibling", func(t *testing.T) {
		const fixture = `{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-01-01T00:00:01Z","tool_calls":[null,{"name":"view_file","args":{}}]}
{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:02Z","content":"orphan"}
{"step_index":3,"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:03Z","content":"real"}
`
		_, got, _, _ := resultsByCall(fixture)
		if want := []string{"real"}; !slices.Equal(got, want) {
			t.Fatalf("results by call = %q, want %q", got, want)
		}
	})

	t.Run("intervening_system_message_falls_back_to_unclaimed_slot", func(t *testing.T) {
		const fixture = `{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-01-01T00:00:01Z","tool_calls":[{"name":"run_command","args":{}},{"name":"view_file","args":{}}]}
{"step_index":3,"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:02Z","content":"second"}
{"step_index":4,"type":"SYSTEM_MESSAGE","created_at":"2026-01-01T00:00:03Z","content":"background done"}
{"step_index":5,"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:04Z","content":"first"}
`
		_, got, _, _ := resultsByCall(fixture)
		if want := []string{"first", "second"}; !slices.Equal(got, want) {
			t.Fatalf("results by call = %q, want %q", got, want)
		}
	})

	t.Run("missing_step_index_preserves_fifo_pairing", func(t *testing.T) {
		const fixture = `{"type":"PLANNER_RESPONSE","created_at":"2026-01-01T00:00:01Z","tool_calls":[{"name":"run_command","args":{}},{"name":"view_file","args":{}}]}
{"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:02Z","content":"first"}
{"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:03Z","content":"second"}
`
		_, got, _, _ := resultsByCall(fixture)
		if want := []string{"first", "second"}; !slices.Equal(got, want) {
			t.Fatalf("results by call = %q, want %q", got, want)
		}
	})
}

func TestAgyInterruptedErrorNoteIsDropped(t *testing.T) {
	const afterSystem = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":"run task"}
{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-01-01T00:00:01Z","content":"Working on it."}
{"step_index":2,"type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-01-01T00:00:02Z","content":"background notice"}
{"step_index":3,"type":"ERROR_MESSAGE","source":"SYSTEM","status":"DONE","created_at":"2026-01-01T00:00:03Z","error":"The stream was interrupted. Please continue the task you were working on."}
`
	steps, _ := transcript.ParseSteps([]byte(afterSystem), migTranTestID)
	stopped := transcript.MapHistory(steps, time.Time{}, nil)
	if stopped.Seq() != 4 {
		t.Fatalf("stopped seq = %d, want 4", stopped.Seq())
	}
	var stoppedTexts []string
	for _, it := range stopped.Items() {
		if it.Wake {
			t.Fatalf("interrupted stop note must not trigger a wake notice: %+v", it)
		}
		stoppedTexts = append(stoppedTexts, it.Text)
	}
	if want := []string{"run task", "Working on it."}; !slices.Equal(stoppedTexts, want) {
		t.Fatalf("stopped items = %q, want %q", stoppedTexts, want)
	}

	const fixture = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":"run task"}
{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-01-01T00:00:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 10"}}]}
{"step_index":2,"type":"ERROR_MESSAGE","source":"SYSTEM","status":"DONE","created_at":"2026-01-01T00:00:02Z","content":"The stream was interrupted."}
{"step_index":3,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-01-01T00:00:03Z","content":"try again"}
{"step_index":4,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-01-01T00:00:04Z","tool_calls":[{"name":"view_file","args":{"AbsolutePath":"/tmp/a"}}]}
{"step_index":5,"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:05Z","content":"file body"}
{"step_index":6,"type":"ERROR_MESSAGE","source":"SYSTEM","status":"DONE","created_at":"2026-01-01T00:00:06Z","error":"The stream was interrupted: 503 unavailable"}
`
	steps, _ = transcript.ParseSteps([]byte(fixture), migTranTestID)
	history := transcript.MapHistory(steps, time.Time{}, nil)
	if history.Seq() != 7 {
		t.Fatalf("seq = %d, want 7", history.Seq())
	}
	var texts []string
	var uses []string
	results := map[string]string{}
	for _, it := range history.Items() {
		if it.Kind == "tool_use" {
			uses = append(uses, it.ToolUseID)
		}
		if it.Kind == "tool_result" {
			results[it.ToolUseID] = it.Text
		}
		if it.Kind == "text" {
			texts = append(texts, it.Text)
		}
	}
	wantTexts := []string{"run task", "try again", "API Error: The stream was interrupted: 503 unavailable"}
	if !slices.Equal(texts, wantTexts) {
		t.Fatalf("text items = %q, want %q", texts, wantTexts)
	}
	if len(uses) != 2 || results[uses[0]] != "" || results[uses[1]] != "file body" {
		t.Fatalf("tool call pairing after interrupt = uses:%v results:%v", uses, results)
	}
}

func TestAgyToolOutputStripFeedsTranscript(t *testing.T) {
	const receipt = `{"level":"triage","summary":"All checks quiet.","visibility":"silent"}`
	const fixture = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-11-23T08:10:39Z","content":"Supervision check"}
{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-11-23T08:10:40Z","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"visibility":"silent","summary":"All checks quiet."}}]}
{"step_index":2,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"2026-11-23T08:10:44Z","content":"Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\nCreated At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n{\"level\":\"triage\",\"summary\":\"All checks quiet.\",\"visibility\":\"silent\"}"}
{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-11-23T08:10:45Z","content":"OK"}
`
	steps, _ := transcript.ParseSteps([]byte(fixture), migTranTestID)
	history := transcript.MapHistory(steps, time.Time{}, nil)
	if len(history.Items()) != 4 || history.Items()[2].Kind != "tool_result" || history.Items()[2].Text != receipt {
		t.Fatalf("mapped items = %+v, want stripped receipt %q", history.Items(), receipt)
	}
}
