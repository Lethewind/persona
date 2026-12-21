package views

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestExtractTurnPayloadSkipsTaskPlanAndNonOwnerDecisionCards(t *testing.T) {
	turn := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Start work"},
		{ID: "tp#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1", ToolName: "mcp__persona__task_plan"},
		{ID: "tpr#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1",
			Text: "Queued 1 task(s) for dispatch without asking.\nTo-do links:\n- [Review the export](https://hub.example.com/todos/todo_example)"},
		{ID: "au#0", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c2", ToolName: "mcp__persona__ask_user"},
		{ID: "aur#0", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c2", Text: "The designated supervisor answered as the assistant:\n- Branch → main\n"},
		{ID: "a1#0", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Dispatched."},
	}
	_, _, card := extractTurnPayload(turn)
	if card != "" {
		t.Fatalf("expected empty card summary for task_plan and supervisor-answered ask_user, got %q", card)
	}

	ownerTurn := []proto.Item{
		{ID: "u2#0", Seq: 7, Role: "user", Kind: proto.KindText, Text: "Confirm target"},
		{ID: "au2#0", Seq: 8, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c3", ToolName: "mcp__persona__persona_call",
			ToolInput: []byte(`{"name":"ask_user","arguments":{}}`)},
		{ID: "aur2#0", Seq: 9, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c3", Text: "The user answered:\n- Target → Production\n"},
		{ID: "a2#0", Seq: 10, Role: "assistant", Kind: proto.KindText, Text: "Proceeding with Production."},
	}
	_, _, ownerCard := extractTurnPayload(ownerTurn)
	if !strings.Contains(ownerCard, "ask_user: The user answered:") {
		t.Fatalf("expected owner-answered ask_user card summary, got %q", ownerCard)
	}
}

func TestTimelineImportanceOmittedMarksTreatedAsEmpty(t *testing.T) {
	ctx := t.Context()

	// Direct parsers: omitted "marks" must parse cleanly as empty marks, not invalid JSON.
	marks, reason, err := parseTimelineSingleResponse(`{}`)
	if err != nil {
		t.Fatalf("parseTimelineSingleResponse({}): %v", err)
	}
	if len(marks) != 0 || reason != "" {
		t.Fatalf("parseTimelineSingleResponse({}) = (%v, %q), want empty", marks, reason)
	}

	known := map[proto.UserInputItemID]bool{"t1": true, "t2": true}
	parsed, err := parseTimelineBatchResponse(`{"results":[{"id":"t1"},{"id":"t2","marks":["decision"],"reason":"Locked scope"}]}`, known)
	if err != nil {
		t.Fatalf("parseTimelineBatchResponse omitted marks: %v", err)
	}
	if len(parsed) != 2 {
		t.Fatalf("parsed batch entries = %d, want 2", len(parsed))
	}
	if len(filterModelImportanceMarks(parsed["t1"].Marks)) != 0 {
		t.Fatalf("t1 marks = %v, want empty", parsed["t1"].Marks)
	}
	if !slices.Equal(filterModelImportanceMarks(parsed["t2"].Marks), []string{proto.MarkDecision}) {
		t.Fatalf("t2 marks = %v, want [decision]", parsed["t2"].Marks)
	}

	// Production single & batch judges: omitted "marks" returns empty marks and caches both batch rows.
	f := newFakeHub().withMachine()
	s := newComponent(t, f, nil)
	s.timelineImportanceChat = &stubTimelineChatModel{
		fn: func(_ int, req ai.Request) (ai.Reply, error) {
			if strings.Contains(req.Messages[0].Content, `"turns":[`) {
				return ai.Reply{Text: `{"results":[{"id":"t1"},{"id":"t2","marks":["decision"],"reason":"Locked scope"}]}`}, nil
			}
			return ai.Reply{Text: `{}`}, nil
		},
	}

	turns := []timelineTurnMaterial{
		{item: "t1", seq: 1, ask: "ok", answer: "continuing", hash: "h1"},
		{item: "t2", seq: 3, ask: "Lock Postgres only.", answer: "Locked.", hash: "h2"},
	}
	sMarks, sReason, err := s.judgeTimelineTurnSingle(ctx, turns[0], nil)
	if err != nil {
		t.Fatalf("judgeTimelineTurnSingle omitted marks: %v", err)
	}
	if len(sMarks) != 0 || sReason != "" {
		t.Fatalf("judgeTimelineTurnSingle omitted marks = (%v, %q), want empty", sMarks, sReason)
	}

	rows, err := s.judgeTimelineTurnsBatch(ctx, wireids.MachineID("m"), wireids.SessionID("s"), "hist", "fp", turns, []int{0, 1}, nil)
	if err != nil {
		t.Fatalf("judgeTimelineTurnsBatch omitted marks: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("judgeTimelineTurnsBatch rows = %d, want 2", len(rows))
	}
	if rows[0].ItemID != "t1" || len(rows[0].Marks) != 0 || rows[0].Reason != "" {
		t.Fatalf("rows[0] = %+v, want t1 with empty marks/reason", rows[0])
	}
	if rows[1].ItemID != "t2" || !slices.Equal(rows[1].Marks, []string{proto.MarkDecision}) {
		t.Fatalf("rows[1] = %+v, want t2 with [decision]", rows[1])
	}
}

// deadlineTimelineChatModel records how long each call had before its context's deadline.
type deadlineTimelineChatModel struct {
	mu   sync.Mutex
	left []time.Duration // time.Until(deadline) per call; -1 when the call had no deadline
	fn   func(call int) (ai.Reply, error)
}

func (m *deadlineTimelineChatModel) Chat(ctx context.Context, _ ai.Request) (ai.Reply, error) {
	left := time.Duration(-1)
	if dl, ok := ctx.Deadline(); ok {
		left = time.Until(dl)
	}
	m.mu.Lock()
	m.left = append(m.left, left)
	call := len(m.left)
	m.mu.Unlock()
	return m.fn(call)
}

// unpausedHost holds no model connection paused, so the judge retries a timed-out call.
type unpausedHost struct{ onStore }

func (unpausedHost) ModelPaused(error) (bool, bool) { return false, false }

// A CLI-launched background model needs seconds just to start, so each importance call (the first try and every
// retry) gets at least 45 seconds before its deadline, not the 20 seconds that timed out a quarter of the calls, and
// a job's own deadline does not cut the last retry short (#36161).
func TestTimelineImportanceCallDeadlineLeavesRoomForCLIModels(t *testing.T) {
	if all := (timelineImportanceMaxRetries + 1) * timelineImportanceCallTimeout; timelineImportanceJobTimeout <= all {
		t.Fatalf("job timeout %v leaves no room past %d attempts of %v", timelineImportanceJobTimeout, timelineImportanceMaxRetries+1, timelineImportanceCallTimeout)
	}
	s := New(unpausedHost{onStore{fakeHub: newFakeHub().withMachine(), store: &platformtest.MemStore{}}})
	// The first two attempts time out (as a slow CLI model does); the third answers.
	stub := &deadlineTimelineChatModel{fn: func(call int) (ai.Reply, error) {
		if call < 3 {
			return ai.Reply{}, context.DeadlineExceeded
		}
		return ai.Reply{Text: `{"marks":["decision"],"reason":"User picked the earlier train."}`}, nil
	}}
	s.timelineImportanceChat = stub
	// The job's context, as runTimelineImportanceJob makes it.
	ctx, cancel := context.WithTimeout(t.Context(), timelineImportanceJobTimeout)
	defer cancel()
	turn := timelineTurnMaterial{item: "u1#0", seq: 1, ask: "Book the earlier train", answer: "Booked the 08:10 train.", hash: "h1"}
	marks, _, err := s.judgeTimelineTurnSingle(ctx, turn, nil)
	if err != nil {
		t.Fatalf("judgeTimelineTurnSingle: %v", err)
	}
	if !slices.Equal(marks, []string{proto.MarkDecision}) {
		t.Fatalf("marks = %v, want [decision] from the retried call", marks)
	}
	stub.mu.Lock()
	left := slices.Clone(stub.left)
	stub.mu.Unlock()
	if len(left) != 3 {
		t.Fatalf("calls = %d, want 3 (two timed-out attempts retried, then the answer)", len(left))
	}
	const floor = 45 * time.Second
	for i, d := range left {
		if d < floor {
			t.Errorf("attempt %d had %v before its deadline, want at least %v", i+1, d, floor)
		}
	}
}
