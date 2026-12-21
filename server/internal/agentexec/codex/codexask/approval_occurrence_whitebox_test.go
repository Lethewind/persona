package codexask

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/screen"
)

// TestCodexApprovalOccurrenceTimestampSurvivesScans moved verbatim in intent
// from the node root codexask_mirror_test.go (#33387, W10-1a2). The node
// codexCards shell wrapped ApprovalCard + ApprovalBook.Ensure and used a
// wall-clock wait to make the reopened occurrence strictly later; the core
// test drives the same book with an explicit later scan time (zero sleep),
// preserving every assertion: an unchanged dialog keeps one id and one
// CreatedAt, and after the session is cleared a later scan is a new
// occurrence with the same card id but a strictly later CreatedAt.
func TestCodexApprovalOccurrenceTimestampSurvivesScans(t *testing.T) {
	book := &ApprovalBook{}
	agentKind, cwd := "codex", "/work/example"
	dialog := &screen.CodexApprovalDialog{Rev: "rev-1", Title: "Run command", Command: "printf ok"}
	session := "s1"

	first := ApprovalCard(session, agentKind, cwd, "Conversation", dialog)
	second := ApprovalCard(session, agentKind, cwd, "Conversation", dialog)
	first.CreatedAt = book.Ensure(session, first.ID, first.CreatedAt)
	second.CreatedAt = book.Ensure(session, second.ID, second.CreatedAt)
	if first.ID == "" || second.ID != first.ID || !second.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("unchanged dialog occurrence: first=%+v second=%+v", first, second)
	}

	// The dialog disappeared from the screen (approvalGone -> ClearSession);
	// the next scan sees it again at a later scan time.
	book.ClearSession(session)
	later := first.CreatedAt.Add(time.Second)
	third := ApprovalCard(session, agentKind, cwd, "Conversation", dialog)
	third.CreatedAt = book.Ensure(session, third.ID, later)
	if third.ID != first.ID || !third.CreatedAt.Equal(later) || !third.CreatedAt.After(first.CreatedAt) {
		t.Fatalf("later dialog must be a new occurrence: first=%+v third=%+v", first, third)
	}
}
