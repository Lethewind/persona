//go:build !node_shard || node_cursoracp

package node

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func fetchCursorACPSessionInfo(t *testing.T, n *Node, sid string) map[string]any {
	t.Helper()
	raw, err := nodeCall(t, n, "session.info", map[string]any{"session_id": sid})
	if err != nil {
		t.Fatalf("session.info(%s) failed: %v", sid, err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal session.info: %v", err)
	}
	return out
}

func TestCursorACPPromptErrorsSurfaceErrorItemAndStopCause(t *testing.T) {
	n, workDir := setupCursorACPQueueTest(t, "44444444-5555-4666-8777-888888888888")

	// 1. Start with a usage-limit failing prompt -> must surface error item + usage_limit kind/code/stop_cause.
	raw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":             workDir,
		"launcher":        "cursor",
		"prompt":          "FAIL_USAGE_LIMIT",
		"permission_mode": "bypassPermissions",
	})
	if err != nil {
		t.Fatalf("session.start failed: %v", err)
	}
	var startRes struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(raw, &startRes); err != nil {
		t.Fatalf("unmarshal start: %v", err)
	}
	sid := startRes.Session.SessionID

	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusIdle &&
			row.TurnErrorKind == proto.TurnErrorUsageLimit &&
			row.TurnErrorCode == proto.TurnErrorRateLimited &&
			row.Capabilities != nil && row.Capabilities.StopCause == proto.StopUsageLimit
	})
	row := findCursorACPSessionRow(t, n, sid)
	if !strings.Contains(row.TurnError, "usage limit") {
		t.Fatalf("usage-limit TurnError = %q, want substring 'usage limit'", row.TurnError)
	}
	if got := fetchCursorACPSessionInfo(t, n, sid)["stop_cause"]; got != string(proto.StopUsageLimit) {
		t.Fatalf("session.info stop_cause = %v, want %q", got, proto.StopUsageLimit)
	}
	hasErrItem := false
	for _, it := range fetchCursorACPSessionItems(t, n, sid) {
		if it.Role == "assistant" && it.Kind == "text" && it.IsError && strings.Contains(it.Text, "usage limit") {
			hasErrItem = true
		}
	}
	if !hasErrItem {
		t.Fatalf("expected user-visible assistant error item for usage limit failure")
	}

	// 2. Transient API error -> TurnErrorTransient + StopTransientError + visible error item.
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": sid,
		"text":       "FAIL_TRANSIENT",
	}); err != nil {
		t.Fatalf("session.send(FAIL_TRANSIENT): %v", err)
	}
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusIdle &&
			row.TurnErrorKind == proto.TurnErrorTransient &&
			row.Capabilities != nil && row.Capabilities.StopCause == proto.StopTransientError
	})
	if got := fetchCursorACPSessionInfo(t, n, sid)["stop_cause"]; got != string(proto.StopTransientError) {
		t.Fatalf("session.info stop_cause = %v, want %q", got, proto.StopTransientError)
	}
	hasTransientItem := false
	for _, it := range fetchCursorACPSessionItems(t, n, sid) {
		if it.Role == "assistant" && it.Kind == "text" && it.IsError && strings.Contains(it.Text, "503 Service Unavailable") {
			hasTransientItem = true
		}
	}
	if !hasTransientItem {
		t.Fatalf("expected user-visible assistant error item for transient 503 failure")
	}

	// 3. Auth error -> TurnErrorUser + TurnErrorNotLoggedIn.
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": sid,
		"text":       "FAIL_AUTH",
	}); err != nil {
		t.Fatalf("session.send(FAIL_AUTH): %v", err)
	}
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusIdle &&
			row.TurnErrorKind == proto.TurnErrorUser &&
			row.TurnErrorCode == proto.TurnErrorNotLoggedIn
	})

	// 4. Subsequent successful turn clears prior TurnError and StopCause.
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": sid,
		"text":       "recover cleanly",
	}); err != nil {
		t.Fatalf("session.send(recover): %v", err)
	}
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusDone &&
			row.TurnError == "" && row.TurnErrorKind == "" && row.TurnErrorCode == "" &&
			(row.Capabilities == nil || row.Capabilities.StopCause == proto.StopUnknown)
	})
}

func TestCursorACPUserCancelReportsStopUserWithoutErrorItem(t *testing.T) {
	n, workDir := setupCursorACPQueueTest(t, "55555555-6666-4777-8888-999999999999")

	raw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":             workDir,
		"launcher":        "cursor",
		"prompt":          "HOLD_UNTIL_CANCEL solo",
		"permission_mode": "bypassPermissions",
	})
	if err != nil {
		t.Fatalf("session.start failed: %v", err)
	}
	var startRes struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(raw, &startRes); err != nil {
		t.Fatalf("unmarshal start: %v", err)
	}
	sid := startRes.Session.SessionID

	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusWorking
	})

	if _, err := nodeCall(t, n, "session.interrupt", map[string]any{
		"session_id": sid,
	}); err != nil {
		t.Fatalf("session.interrupt failed: %v", err)
	}

	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusIdle &&
			row.TurnError == "" && row.TurnErrorKind == proto.TurnErrorStopped &&
			row.Capabilities != nil && row.Capabilities.StopCause == proto.StopUser
	})
	if got := fetchCursorACPSessionInfo(t, n, sid)["stop_cause"]; got != string(proto.StopUser) {
		t.Fatalf("session.info stop_cause = %v, want %q", got, proto.StopUser)
	}
	for _, it := range fetchCursorACPSessionItems(t, n, sid) {
		if it.IsError {
			t.Fatalf("user cancel must not append an error item, got %+v", it)
		}
	}
}
