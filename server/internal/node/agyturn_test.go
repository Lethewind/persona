//go:build !node_shard || node_agy

package node

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyPaneListUsesCurrentNativeTurnEvidence(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	seed := func(status string) {
		a := agyTestAgent(agyTestPane, home, agyTestID)
		a["agent_status"] = status
		seedAgents(t, n, f, a)
	}
	report := func(event string, extra map[string]any) {
		t.Helper()
		extra["conversationId"] = agyTestID
		extra["lastUserInput"] = "Read the example"
		raw, _ := json.Marshal(extra)
		rep, ok := nodeclient.ParseAgyReport(event, raw)
		if !ok {
			t.Fatalf("native %s payload refused", event)
		}
		input, _ := json.Marshal(rep)
		if got := n.agyHookKind(sockRequest{Pane: agyTestPane, Input: input}); got["ok"] != true {
			t.Fatalf("node refused the %s report", event)
		}
	}
	assert := func(status string, verified bool, lastText string) {
		t.Helper()
		for _, row := range listSessions(t, n) {
			if row.SessionID != agyTestRow {
				continue
			}
			data, _ := json.Marshal(row)
			var wire struct {
				Verified bool `json:"native_turn_verified"`
			}
			_ = json.Unmarshal(data, &wire)
			if row.Status != status || wire.Verified != verified || row.LastText != lastText {
				t.Fatalf("got status %q, verified %v, reply %q; want %q, %v, %q",
					row.Status, wire.Verified, row.LastText, status, verified, lastText)
			}
			return
		}
		t.Fatal("missing AGY pane row")
	}
	seed(proto.StatusWorking)
	assert(proto.StatusWorking, false, "")
	const input = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2025-01-01T00:00:00Z","content":"<USER_REQUEST>\nRead the example\n</USER_REQUEST>"}` + "\n"
	const reply = `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2025-01-01T00:00:01Z","content":"Example verified."}` + "\n"
	file := agyTestFile(t, n.agyDataRoot(), agyTestID, input)
	report("PreInvocation", map[string]any{"initialNumSteps": 1})
	assert(proto.StatusWorking, true, "")
	agyTestAppend(t, file, reply)
	seed(proto.StatusDone)
	assert(proto.StatusDone, false, "Example verified.")
	report("Stop", map[string]any{"fullyIdle": false, "terminationReason": "NO_TOOL_CALL"})
	assert(proto.StatusDone, false, "Example verified.")
	report("Stop", map[string]any{"fullyIdle": true, "terminationReason": "error"})
	assert(proto.StatusDone, false, "Example verified.")
	report("Stop", map[string]any{"fullyIdle": true, "terminationReason": "NO_TOOL_CALL"})
	assert(proto.StatusDone, true, "Example verified.")

	// Typing the same prompt again cannot reuse a Stop from the previous turn.
	agyTestAppend(t, file, `{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2025-01-01T00:00:02Z","content":"Read the example"}`+"\n")
	assert(proto.StatusDone, false, "")

	// A cancelled ERROR_MESSAGE clears stale tool activity and drops NativeTurnVerified on Working without a Stop hook.
	agyTestAppend(t, file, `{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2025-01-01T00:00:03Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 60"}}]}`+"\n")
	seed(proto.StatusWorking)
	report("PreInvocation", map[string]any{"initialNumSteps": 3})
	assert(proto.StatusWorking, true, "")
	agyTestAppend(t, file, `{"step_index":4,"type":"ERROR_MESSAGE","source":"MODEL","status":"CANCELLED","created_at":"2025-01-01T00:00:04Z","error":"Cancelled"}`+"\n")
	assert(proto.StatusWorking, false, "")
	for _, row := range listSessions(t, n) {
		if row.SessionID == agyTestRow && row.Activity != "" {
			t.Fatalf("cancelled turn retained stale Activity %q", row.Activity)
		}
	}
}

func TestAgyPaneListMergesRuntimeRowTurnError(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	seed := func(status string) {
		a := agyTestAgent(agyTestPane, home, agyTestID)
		a["agent_status"] = status
		seedAgents(t, n, f, a)
	}
	n.runtimes = newRuntimeRegistry()
	h := n.runtimes.add(nil)
	h.ready, h.hello.Runtime = true, agyRuntimeID

	resetsAt := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	setCompanion := func(errText, kind, code string, reset *time.Time, afterWork, resumes bool) {
		row := proto.Session{
			SessionID:          agyAgent + "-" + agyTestID,
			Status:             proto.StatusIdle,
			Cwd:                home,
			TurnError:          errText,
			TurnErrorKind:      kind,
			TurnErrorCode:      code,
			TurnErrorResetsAt:  reset,
			TurnErrorAfterWork: afterWork,
			TurnErrorResumes:   resumes,
		}
		n.runtimes.setSessions(h, normalizeRuntimeSessions(h, []proto.Session{row}))
	}
	paneRow := func() proto.Session {
		t.Helper()
		for _, row := range listSessions(t, n) {
			if row.SessionID == agyTestRow {
				return row
			}
		}
		t.Fatal("missing AGY pane row")
		return proto.Session{}
	}

	setCompanion("quota exhausted", proto.TurnErrorUsageLimit, proto.TurnErrorRateLimited, &resetsAt, true, true)
	seed(proto.StatusDone)
	got := paneRow()
	if got.TurnError != "quota exhausted" || got.TurnErrorKind != proto.TurnErrorUsageLimit ||
		got.TurnErrorCode != proto.TurnErrorRateLimited || got.TurnErrorResetsAt == nil ||
		!got.TurnErrorResetsAt.Equal(resetsAt) || !got.TurnErrorAfterWork || !got.TurnErrorResumes {
		t.Fatalf("done pane row missed runtimeRow TurnError fields: %+v", got)
	}

	// While the pane is actively working, stale runtime errors must not bleed into the working row.
	seed(proto.StatusWorking)
	working := paneRow()
	if working.TurnError != "" || working.TurnErrorKind != "" || working.TurnErrorCode != "" ||
		working.TurnErrorResetsAt != nil || working.TurnErrorAfterWork || working.TurnErrorResumes {
		t.Fatalf("working pane row leaked runtimeRow TurnError fields: %+v", working)
	}

	// Once the companion clears the error and the next turn completes, the pane row stays clean.
	setCompanion("", "", "", nil, false, false)
	seed(proto.StatusDone)
	clean := paneRow()
	if clean.TurnError != "" || clean.TurnErrorKind != "" || clean.TurnErrorCode != "" ||
		clean.TurnErrorResetsAt != nil || clean.TurnErrorAfterWork || clean.TurnErrorResumes {
		t.Fatalf("cleared pane row retained TurnError fields: %+v", clean)
	}
}

func TestAgyPaneListReportsTranscriptErrorMessageAndClearsOnNextTurn(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	seed := func(status string) {
		a := agyTestAgent(agyTestPane, home, agyTestID)
		a["agent_status"] = status
		seedAgents(t, n, f, a)
	}
	paneRow := func() proto.Session {
		t.Helper()
		for _, row := range listSessions(t, n) {
			if row.SessionID == agyTestRow {
				return row
			}
		}
		t.Fatal("missing AGY pane row")
		return proto.Session{}
	}

	// Trailing ERROR_MESSAGE after planner work populates TurnError/TurnErrorKind/TurnErrorAfterWork.
	file := agyTestFile(t, n.agyDataRoot(), agyTestID,
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2025-01-01T00:00:00Z","content":"Run checks"}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2025-01-01T00:00:01Z","content":"Checking...","tool_calls":[{"name":"read_file"}]}`+"\n"+
			`{"step_index":2,"type":"ERROR_MESSAGE","source":"MODEL","status":"DONE","created_at":"2025-01-01T00:00:02Z","error":"API Error: 503 Service Unavailable"}`+"\n")
	seed(proto.StatusDone)
	failed := paneRow()
	if failed.TurnError != "API Error: 503 Service Unavailable" || failed.TurnErrorKind != proto.TurnErrorTransient || !failed.TurnErrorAfterWork {
		t.Fatalf("transcript error pane row = (%q, %q, afterWork=%v), want 503 transient afterWork=true",
			failed.TurnError, failed.TurnErrorKind, failed.TurnErrorAfterWork)
	}

	// Working panes suppress the trailing transcript error until the turn settles.
	seed(proto.StatusWorking)
	if w := paneRow(); w.TurnError != "" || w.TurnErrorKind != "" {
		t.Fatalf("working pane row leaked transcript error: (%q, %q)", w.TurnError, w.TurnErrorKind)
	}
	// Interrupted-stream and cancelled ERROR_MESSAGE steps are ignored, matching map.js.
	agyTestAppend(t, file,
		`{"step_index":3,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2025-01-01T00:00:03Z","content":"Retry"}`+"\n"+
			`{"step_index":4,"type":"ERROR_MESSAGE","source":"SYSTEM","status":"DONE","created_at":"2025-01-01T00:00:04Z","error":"The stream was interrupted. Please continue the task you were working on."}`+"\n"+
			`{"step_index":5,"type":"ERROR_MESSAGE","source":"MODEL","status":"CANCELLED","created_at":"2025-01-01T00:00:05Z","error":"Cancelled request"}`+"\n")
	seed(proto.StatusDone)
	if ig := paneRow(); ig.TurnError != "" || ig.TurnErrorKind != "" {
		t.Fatalf("interrupted/cancelled ERROR_MESSAGE set TurnError: (%q, %q)", ig.TurnError, ig.TurnErrorKind)
	}
	// Permanent auth errors classify as TurnErrorUser before any planner work (TurnErrorAfterWork=false).
	agyTestAppend(t, file,
		`{"step_index":6,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2025-01-01T00:00:06Z","content":"Try again"}`+"\n"+
			`{"step_index":7,"type":"ERROR_MESSAGE","source":"MODEL","status":"ERROR","created_at":"2025-01-01T00:00:07Z","content":"401 Unauthorized: invalid api key"}`+"\n")
	authErr := paneRow()
	if authErr.TurnError != "401 Unauthorized: invalid api key" || authErr.TurnErrorKind != proto.TurnErrorUser || authErr.TurnErrorAfterWork {
		t.Fatalf("auth error pane row = (%q, %q, afterWork=%v), want 401 user afterWork=false",
			authErr.TurnError, authErr.TurnErrorKind, authErr.TurnErrorAfterWork)
	}

	// A subsequent PLANNER_RESPONSE clears the error even within the same exchange, and a new USER_INPUT + reply stays clean.
	agyTestAppend(t, file,
		`{"step_index":8,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2025-01-01T00:00:08Z","content":"Recovered cleanly."}`+"\n")
	recovered := paneRow()
	if recovered.TurnError != "" || recovered.TurnErrorKind != "" || recovered.LastText != "Recovered cleanly." {
		t.Fatalf("recovered pane row = (%q, %q, lastText=%q), want cleared error and final text",
			recovered.TurnError, recovered.TurnErrorKind, recovered.LastText)
	}
	if got := classifyAgyTurnErrorKind("⚠ Verification Required"); got != proto.TurnErrorUser {
		t.Fatalf("classifyAgyTurnErrorKind(Verification Required) = %q, want %q", got, proto.TurnErrorUser)
	}
}

func TestClassifyAgyTurnErrorKindQuotaAndTransient(t *testing.T) {
	cases := []struct{ name, text, want string }{
		{"individual quota with RESOURCE_EXHAUSTED 429", "⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 2h30m.", proto.TurnErrorUsageLimit},
		{"account budget exhausted with RESOURCE_EXHAUSTED 429", "⚠ RESOURCE_EXHAUSTED (code 429): Account budget exhausted. Resets in 30m.", proto.TurnErrorUsageLimit},
		{"third-party quota without warning icon", "RESOURCE_EXHAUSTED (code 429): Third-party quota reached. Resets in 48h.", proto.TurnErrorUsageLimit},
		{"signed-out UNAUTHENTICATED status", "⚠ UNAUTHENTICATED (code 401): Please sign in again.", proto.TurnErrorUser},
		{"503 UNAVAILABLE remains transient", "⚠ UNAVAILABLE (code 503): Slow down.", proto.TurnErrorTransient},
		{"generic 429 rate limit remains transient", "API Error: 429 Too Many Requests", proto.TurnErrorTransient},
		{"inline media budget is user", "resolving message[261] media: mediaresolve: request inline media budget exceeded: request media exceeds limit 25165824", proto.TurnErrorUser},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyAgyTurnErrorKind(tc.text); got != tc.want {
				t.Fatalf("classifyAgyTurnErrorKind(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}
	// End-to-end pane list checks:
	// - quota 429 -> usage_limit; mediaresolve after tool work -> user + media_budget_exceeded + afterWork.
	checkPane := func(lines, wantKind, wantCode string, wantAfterWork bool) {
		t.Helper()
		n, f, home := herdrNode(t)
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
		a := agyTestAgent(agyTestPane, home, agyTestID)
		a["agent_status"] = proto.StatusDone
		seedAgents(t, n, f, a)
		agyTestFile(t, n.agyDataRoot(), agyTestID, lines)
		for _, row := range listSessions(t, n) {
			if row.SessionID == agyTestRow {
				if row.TurnErrorKind != wantKind || row.TurnErrorCode != wantCode || row.TurnErrorAfterWork != wantAfterWork {
					t.Fatalf("pane row = (%q, %q, afterWork=%v, err=%q), want (%q, %q, %v)", row.TurnErrorKind, row.TurnErrorCode, row.TurnErrorAfterWork, row.TurnError, wantKind, wantCode, wantAfterWork)
				}
				return
			}
		}
		t.Fatal("missing AGY pane row")
	}
	checkPane(`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2025-01-01T00:00:00Z","content":"Run tests"}`+"\n"+
		`{"step_index":1,"type":"ERROR_MESSAGE","source":"MODEL","status":"DONE","created_at":"2025-01-01T00:00:01Z","error":"⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 2h30m."}`+"\n", proto.TurnErrorUsageLimit, "", false)
	checkPane(`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2025-01-01T00:00:00Z","content":"Inspect clips"}`+"\n"+
		`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2025-01-01T00:00:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"ffprobe clip.mov"}}]}`+"\n"+
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2025-01-01T00:00:02Z","content":"duration=8.2s"}`+"\n"+
		`{"step_index":3,"type":"ERROR_MESSAGE","source":"SYSTEM","status":"DONE","created_at":"2025-01-01T00:00:03Z","error":"resolving message[261] media: mediaresolve: request inline media budget exceeded: request media exceeds limit 25165824"}`+"\n",
		proto.TurnErrorUser, proto.TurnErrorMediaBudgetExceeded, true)
}
