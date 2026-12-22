package transcript_test

import (
	"strings"
	"testing"
	"time"

	agytranscript "github.com/nwverse/persona/server/internal/agentexec/agy/transcript"
)

func TestSilentFinishSuppressesTrailingGenerationErrors(t *testing.T) {
	// Mirrors the production ee229c91 incident: a silent supervision_finish receipt
	// followed by repeated empty-content PLANNER_RESPONSE generation errors.
	raw := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","model":"gemini-4-neon-medium","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"All clear.","visibility":"silent"}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"Created At: 2026-12-21T19:20:08+08:00\nCompleted At: 2026-12-21T19:20:09+08:00\n{\"hint\":\"output one short closing sentence\",\"level\":\"triage\",\"summary\":\"All clear.\",\"visibility\":\"silent\"}"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:09Z","model":"gemini-4-neon-medium","thinking":"Confirming completion."}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:45Z","model":"gemini-4-neon-medium","thinking":"Finalizing."}`,
	}, "\n") + "\n"

	steps, _ := agytranscript.ParseSteps([]byte(raw), "conv-silent-gen-err")
	turn := agytranscript.SummarizeTurn(steps)
	if turn.TurnError() != "" || turn.TurnErrorKind() != "" {
		t.Fatalf("expected silent finish tail noise suppressed, got turn_error=%q kind=%q", turn.TurnError(), turn.TurnErrorKind())
	}
	if turn.CancelledSeq() != 0 {
		t.Fatalf("CancelledSeq = %d, want 0", turn.CancelledSeq())
	}

	history := agytranscript.MapHistory(steps, time.Date(2026, 12, 21, 11, 21, 0, 0, time.UTC), nil)
	for _, it := range history.Items() {
		if strings.Contains(it.Text, "API Error") || strings.Contains(it.Text, "generation error") {
			t.Fatalf("unexpected trailing error item projected after silent finish: %+v", it)
		}
	}
}

func TestSilentFinishSuppressesShortCircuitCancelAndInterrupt(t *testing.T) {
	raw := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"All clear.","visibility":"silent"}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"{\"level\":\"triage\",\"summary\":\"All clear.\",\"visibility\":\"silent\"}"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_CANCELLED","created_at":"2026-12-21T11:20:09Z"}`,
		`{"step_index":4,"type":"ERROR_MESSAGE","status":"DONE","error":"the stream was interrupted","created_at":"2026-12-21T11:20:09Z"}`,
	}, "\n") + "\n"

	steps, _ := agytranscript.ParseSteps([]byte(raw), "conv-silent-cancel")
	turn := agytranscript.SummarizeTurn(steps)
	if turn.TurnError() != "" || turn.CancelledSeq() != 0 {
		t.Fatalf("short-circuit cancel after silent finish must stay clean: err=%q cancelledSeq=%d", turn.TurnError(), turn.CancelledSeq())
	}
}

func TestSilentFinishDoesNotSuppressOrdinaryOrPromotedErrors(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "ordinary turn without supervision_finish",
			raw: strings.Join([]string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"hello"}`,
				`{"step_index":1,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:09Z"}`,
			}, "\n") + "\n",
		},
		{
			name: "promoted visibility=user receipt",
			raw: strings.Join([]string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
				`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"Visible.","visibility":"silent"}}]}`,
				`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"{\"ok\":true,\"noop\":true,\"downgraded\":true,\"visibility\":\"user\",\"level\":\"user\"}"}`,
				`{"step_index":3,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:09Z"}`,
			}, "\n") + "\n",
		},
		{
			name: "non-tail-noise quota error after silent finish",
			raw: strings.Join([]string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
				`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"All clear.","visibility":"silent"}}]}`,
				`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"{\"level\":\"triage\",\"summary\":\"All clear.\",\"visibility\":\"silent\"}"}`,
				`{"step_index":3,"type":"PLANNER_RESPONSE","status":"ERROR","error":"quota_exhausted: usage limit reached","created_at":"2026-12-21T11:20:09Z"}`,
			}, "\n") + "\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps, _ := agytranscript.ParseSteps([]byte(tc.raw), "conv-keep-err")
			turn := agytranscript.SummarizeTurn(steps)
			if turn.TurnError() == "" {
				t.Fatalf("expected TurnError to be preserved for %s", tc.name)
			}
			history := agytranscript.MapHistory(steps, time.Date(2026, 12, 21, 11, 21, 0, 0, time.UTC), nil)
			found := false
			for _, it := range history.Items() {
				if strings.HasPrefix(it.Text, "API Error:") {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected API Error item to be preserved for %s", tc.name)
			}
		})
	}
}
