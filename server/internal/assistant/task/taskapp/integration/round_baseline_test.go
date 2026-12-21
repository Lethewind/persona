package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// exitedRow is the row of a session that exited: read-only history of runtime agent, from source.
func exitedRow(machine, sid, title, agent, source string, isSub bool, parentID string, caps proto.SessionCapabilities, at time.Time, rev int64) proto.Session {
	row := proto.Session{
		SessionID: sid, MachineID: machine, Agent: agent, SourceKind: source,
		Title: title, Status: proto.StatusOffline, State: proto.StateOffline, Cwd: "/code/app",
		Capabilities: &caps, ReadOnlyReason: "Agent stopped", UpdatedAt: at, Rev: rev,
	}
	if isSub {
		row.IsSubagent, row.ParentSessionID = true, parentID
	}
	return row
}

// runLoopFor runs s's supervision loop until cond holds or timeout passes, and says whether it held.
func runLoopFor(t *testing.T, s *assistant.Service, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	return pollUntil(timeout, cond)
}

// backdatedTask creates a supervised task on box's parent session whose creation and links are at createdAt (minutes
// ago) and whose turn ledger is backdated, so that a round 1 turn closed two minutes ago is after the task's creation
// and far outside any clock window; it gives the service, the hub, the database and its URL, the todo and the parent.
func backdatedTask(t *testing.T, createdAt time.Time) (*assistant.Service, *rrHub, *db.DB, string, string, string) {
	t.Helper()
	database, dsn := openIsolatedManagerDBWithURL(t)
	ctx := t.Context()
	if err := database.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "main0001",
		"done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	hub := newRRHub(t, `{"verdict":"done","reason":"all criteria verified"}`)
	hub.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	parentID := "01a27900-parent"
	hub.setConnectedAt("box", createdAt.Add(-time.Minute))
	hub.setSessions("box", proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: createdAt, Rev: 10,
	})
	hub.setItems(parentID, closedCodexItems(createdAt.Add(time.Second), "turn-init", "Initial turn.")...)

	s := rr5Restart(t, hub, database, true)
	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": parentID, "text": "Fix the bug",
		"task": map[string]any{"title": "Fix bug", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("agent_send adopt: %v", err)
	}
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var list struct {
		Todos []staleTodoDetail `json:"todos"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("expected 1 todo, got %d (%s)", len(list.Todos), body)
	}
	todoID := list.Todos[0].ID

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE todos SET created_at = $1, updated_at = $1 WHERE id = $2`,
		`UPDATE todo_agents SET linked_at = $1 WHERE todo_id = $2`,
	} {
		if _, err := conn.Exec(ctx, q, createdAt, todoID); err != nil {
			_ = conn.Close(ctx)
			t.Fatalf("backdate %s: %v", q, err)
		}
	}
	_ = conn.Close(ctx)
	rr5BackdateLedger(t, database)
	s.Close()
	s = rr5Restart(t, hub, database, true)
	_ = readStaleTodo(t, s, todoID)
	return s, hub, database, dsn, todoID, parentID
}

func backdatedTaskOnly(t *testing.T, createdAt time.Time) (*assistant.Service, *rrHub, *db.DB, string, string) {
	t.Helper()
	s, hub, database, _, todoID, parentID := backdatedTask(t, createdAt)
	return s, hub, database, todoID, parentID
}

// todoHasCheck says whether todo id has a judgment's check on it.
func todoHasCheck(t *testing.T, s *assistant.Service, id string) bool {
	t.Helper()
	hasCheck, _ := todoCheckAndWait(t, s, id)
	return hasCheck
}

// runHeldThenRestart runs the supervision loop long enough to catch a wrong release or judgment, waits for a wrong
// judgment to land if a receipt went out, then restarts the service on the same database.
func runHeldThenRestart(t *testing.T, s *assistant.Service, hub *rrHub, database *db.DB, todoID string, callsBefore int32, receiptsBefore int) *assistant.Service {
	t.Helper()
	runLoopFor(t, s, 1500*time.Millisecond, func() bool {
		if hub.judgeCalls.Load()-callsBefore >= 1 {
			cur := readStaleTodo(t, s, todoID)
			return cur.Supervision == nil || cur.Supervision.ResumedAt == nil || cur.Supervision.State == "pending_review"
		}
		return false
	})
	if len(readTodoReceipts(t, database, todoID)) > receiptsBefore {
		pollUntil(3*time.Second, func() bool {
			cur := readStaleTodo(t, s, todoID)
			return hub.judgeCalls.Load()-callsBefore >= 1 && (cur.Supervision == nil || cur.Supervision.ResumedAt == nil)
		})
	}
	s.Close()
	s2 := rr5Restart(t, hub, database, true)
	_ = readStaleTodo(t, s2, todoID)
	return s2
}

// TestEarlierOrForeignEndNeverStandsForARound: an end that closed before the round opened never stands for it, whatever
// the hub forgot or never read, and however long ago it closed. Round 2 hears the parent start, but the parent exits
// without writing a new end; its sub-agent ends interrupted. Round 2 stays held: no receipt, no judgment, no acceptance.
//   - done_check_then_restart: round 1 was judged through a done check and reworked, and the hub restarted then. The
//     round's start on the parent, read at the review, is kept with the task.
//   - sibling_then_restart: the same, round 1 having settled on a sibling's end (the ledger names the sibling).
//   - end_before_the_task: no restart; the parent's last end closed for other work before this task existed, and the
//     hub never read it before the link. The link reads it: the round starts there.
func TestEarlierOrForeignEndNeverStandsForARound(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	t.Run("done_check_then_restart", func(t *testing.T) {
		createdAt := time.Now().UTC().Add(-5 * time.Minute)
		s, hub, database, todoID, parentID := backdatedTaskOnly(t, createdAt)
		ctx := t.Context()
		childID := "01a27901-rb-dc-child"

		t1 := time.Now().UTC().Add(-2 * time.Minute)
		hub.setItems(parentID, closedCodexItems(t1, "rb-dc-p1-stale", "Round 1 stale reply from two minutes ago.")...)
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		reworkTask(t, s, todoID, "Please fix edge case in round 2")

		// The hub restarts while the task is in rework.
		s.Close()
		s = rr5Restart(t, hub, database, true)
		_ = readStaleTodo(t, s, todoID)

		linkSpawnedChild(t, s, todoID, "box", childID, "Round 2 aborted child", "box/"+parentID)
		// Round 2 hears parent start, but parent exits without writing a new turn end (transcript still ends at t1).
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
		})
		callsBefore, receiptsBefore := hub.judgeCalls.Load(), len(readTodoReceipts(t, database, todoID))

		t2 := time.Now().UTC().Add(time.Second)
		hub.setItems(childID, abortedCodexItems(t2, "rb-dc-c2-abort", "Round 2 child aborted")...)
		pHist := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 10)
		cHist := exitedRow("box", childID, "Round 2 aborted child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t2, 8)
		hub.setSessions("box", cHist, pHist)
		rr5NodeSessions(s, "box", cHist, pHist)

		s2 := runHeldThenRestart(t, s, hub, database, todoID, callsBefore, receiptsBefore)
		cur, receipts := readStaleTodo(t, s2, todoID), readTodoReceipts(t, database, todoID)
		if judged := hub.judgeCalls.Load() - callsBefore; judged != 0 || len(receipts) > receiptsBefore ||
			cur.Supervision.ResumedAt == nil || cur.Supervision.State == "pending_review" {
			t.Fatalf("after hub restart in rework, 2-minute-old Round 1 end stood for Round 2: judged=%d state=%q resumed=%v receipts=%+v",
				judged, cur.Supervision.State, cur.Supervision.ResumedAt != nil, receipts)
		}
		if err := acceptTask(t, s2, todoID); err == nil {
			t.Fatal("task_review(accepted) closed aborted Round 2 on Round 1's stale end after hub restart")
		}
	})

	t.Run("sibling_then_restart", func(t *testing.T) {
		createdAt := time.Now().UTC().Add(-5 * time.Minute)
		s, hub, database, todoID, parentID := backdatedTaskOnly(t, createdAt)
		ctx := t.Context()
		helperID, childID := "01a27901-rb-sib-helper", "01a27901-rb-sib-child"

		linkSpawnedChild(t, s, todoID, "box", helperID, "Round 1 helper", "box/"+parentID)
		t1 := time.Now().UTC().Add(-2 * time.Minute)
		hub.setItems(parentID, closedCodexItems(t1, "rb-sib-p1-stale", "Round 1 parent stale reply.")...)
		hub.setItems(helperID, closedCodexItems(t1.Add(time.Second), "rb-sib-h1-done", "Round 1 helper reply.")...)
		hub.setSessions("box",
			proto.Session{SessionID: helperID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
				Title: "Round 1 helper", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app",
				IsSubagent: true, ParentSessionID: parentID,
				Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t1.Add(time.Second), Rev: 5},
			proto.Session{SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
				Title: "Codex parent", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app",
				Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t1, Rev: 11})
		s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: helperID})
		runLoopUntil(t, s, "round 1 settled via helper", func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		reworkTask(t, s, todoID, "Please fix edge case after sibling round 1")

		// The hub restarts while the task is in rework (the ledger names the helper, not the parent).
		s.Close()
		s = rr5Restart(t, hub, database, true)
		_ = readStaleTodo(t, s, todoID)

		linkSpawnedChild(t, s, todoID, "box", childID, "Round 2 aborted child", "box/"+parentID)
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
		})
		callsBefore, receiptsBefore := hub.judgeCalls.Load(), len(readTodoReceipts(t, database, todoID))

		t2 := time.Now().UTC().Add(time.Second)
		hub.setItems(childID, abortedCodexItems(t2, "rb-sib-c2-abort", "Round 2 child aborted")...)
		pHist := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1.Add(2*time.Second), 12)
		hHist := exitedRow("box", helperID, "Round 1 helper", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t1.Add(time.Second), 6)
		cHist := exitedRow("box", childID, "Round 2 aborted child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t2, 8)
		hub.setSessions("box", cHist, pHist, hHist)
		rr5NodeSessions(s, "box", cHist, pHist, hHist)

		s2 := runHeldThenRestart(t, s, hub, database, todoID, callsBefore, receiptsBefore)
		cur, receipts := readStaleTodo(t, s2, todoID), readTodoReceipts(t, database, todoID)
		if judged := hub.judgeCalls.Load() - callsBefore; judged != 0 || len(receipts) > receiptsBefore ||
			cur.Supervision.ResumedAt == nil || cur.Supervision.State == "pending_review" {
			t.Fatalf("after hub restart in rework (sibling ledger), stale Round 1 parent released Round 2: judged=%d state=%q resumed=%v receipts=%+v",
				judged, cur.Supervision.State, cur.Supervision.ResumedAt != nil, receipts)
		}
		if err := acceptTask(t, s2, todoID); err == nil {
			t.Fatal("task_review(accepted) closed aborted Round 2 on sibling-round-1 parent end after hub restart")
		}
	})

	t.Run("end_before_the_task", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		ctx := t.Context()
		if err := database.PutSetting(ctx, "assistant", map[string]any{
			"machine_id":    "server",
			"main":          "main0001",
			"done_delay_ms": 1,
		}); err != nil {
			t.Fatal(err)
		}
		hub := newRRHub(t, `{"verdict":"done","reason":"pre-task foreign turn judged done"}`)
		hub.setSessions("server", proto.Session{
			SessionID: "main0001", MachineID: "server", Assistant: true,
			Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
		})
		now := time.Now().UTC()
		hub.setConnectedAt("box", now.Add(-5*time.Minute))
		parentID, childID := "01a27901-rb-foreign-parent", "01a27901-rb-foreign-child"

		// Unrelated turn finished 2 minutes BEFORE Task 2 existed; hub has never read parent's transcript.
		tPre := now.Add(-2 * time.Minute)
		hub.setItems(parentID, closedCodexItems(tPre, "rb-foreign-foreign", "Unrelated foreign reply from 2 minutes before Task 2 existed.")...)
		pIdle := proto.Session{
			SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Existing session", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: tPre, Rev: 10,
		}
		hub.setSessions("box", pIdle)

		devs := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}
		s := assistant.New(assistant.Options{
			Hub:     hub,
			Devices: &rrDevices{settleIntegrationDevices: devs, rr: hub},
			Store:   func() assistant.Store { return database },
			Logf:    safeTestLogf(t),
		})
		t.Cleanup(s.Close)

		const todoID = "todo_foreign_end_new_task"
		if err := database.CreateTodo(ctx, db.TodoRow{
			ID: todoID, Title: "Brand new task", ItemType: db.ItemTypeTask,
			Origin: "main0001", CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if code, body := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box/"+parentID, nil); code != http.StatusOK {
			t.Fatalf("link parent: %d %s", code, body)
		}
		linkSpawnedChild(t, s, todoID, "box", childID, "New task child", "box/"+parentID)

		// Parent starts on new task (accepted by Task 2), then exits without writing a new turn end.
		pWork := proto.Session{
			SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Existing session", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: now.Add(time.Second), Rev: 10,
		}
		cWork := proto.Session{
			SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "New task child", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
			IsSubagent: true, ParentSessionID: parentID,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: now.Add(time.Second), Rev: 5,
		}
		hub.setSessions("box", pWork, cWork)
		rr5NodeSessions(s, "box", pWork, cWork)
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		waitSettleUntil(t, "both linked", 3*time.Second, func() bool {
			return len(readStaleTodo(t, s, todoID).Agents) == 2
		})

		callsBefore, readsBefore := hub.judgeCalls.Load(), hub.itemReads.Load()
		tAbort := now.Add(2 * time.Second)
		hub.setItems(childID, abortedCodexItems(tAbort, "rb-foreign-c-abort", "New task child aborted")...)
		pHist := exitedRow("box", parentID, "Existing session", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, tPre, 10)
		cHist := exitedRow("box", childID, "New task child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, tAbort, 6)
		hub.setSessions("box", cHist, pHist)
		rr5NodeSessions(s, "box", cHist, pHist)
		waitSettleUntil(t, "transcripts read", 3*time.Second, func() bool {
			return hub.itemReads.Load() > readsBefore
		})
		s2 := runHeldThenRestart(t, s, hub, database, todoID, callsBefore, 0)

		cur, receipts := readStaleTodo(t, s2, todoID), readTodoReceipts(t, database, todoID)
		if judged := hub.judgeCalls.Load() - callsBefore; judged != 0 || len(receipts) != 0 ||
			cur.Supervision != nil && cur.Supervision.State == "pending_review" {
			t.Fatalf("2-minute-old pre-creation foreign end (zero restart) released new task's aborted child: judged=%d receipts=%+v judged on %q",
				judged, receipts, lastJudgeBody(hub))
		}
	})
}

// TestEndWrittenBeforeAReworkNeverStandsForTheNextRound: round 1 was judged on the parent's end k1; before the rework,
// the parent wrote a second end k2 and exited, and its computer was offline while the review went out, so the hub read
// nothing of it then. Round 2 runs only on a spawned sub-agent, which ends interrupted, on the same computer or another;
// the parent never runs in it. k2 is read only in round 2, yet it never stands for round 2: with no read of the parent
// after the review, the round has no start on it, and the first read after (k2) is that start. Round 2 stays held.
func TestEndWrittenBeforeAReworkNeverStandsForTheNextRound(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	t.Run("same_computer", func(t *testing.T) {
		createdAt := time.Now().UTC().Add(-5 * time.Minute)
		s, hub, database, todoID, parentID := backdatedTaskOnly(t, createdAt)
		ctx := t.Context()
		childID := "01a27901-rb-pre-child"

		// Round 1: parent closes k1 -> judged done -> pending_review (hub records k1 at T1 >= r.opened).
		t1 := time.Now().UTC().Add(-2 * time.Minute)
		hub.setItems(parentID, closedCodexItems(t1, "rb-pre-p1-k1", "Round 1 initial reply.")...)
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})

		// Before rework: parent wrote a second pre-rework turn k2 at t1b and exited to codex_history;
		// box momentarily disconnected during review so task_review(rework) did not read k2.
		t1b := time.Now().UTC().Add(-time.Minute)
		hub.setItems(parentID, closedCodexItems(t1b, "rb-pre-p1-k2", "Round 1 pre-rework follow-up note.")...)
		pHist := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1b, 12)
		hub.setSessions("box", pHist)
		hub.setRetainedOffline("box", true)
		reworkTask(t, s, todoID, "Rework: fix the missing validation")
		hub.setRetainedOffline("box", false)
		hub.setConnectedAt("box", time.Now().UTC())

		linkSpawnedChild(t, s, todoID, "box", childID, "Round 2 aborted child", "box/"+parentID)
		// Round 2 runs ONLY on child (parent never runs in Round 2).
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: childID})
		waitSettleUntil(t, "round 2 resumed on child", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
		})
		callsBefore, receiptsBefore := hub.judgeCalls.Load(), len(readTodoReceipts(t, database, todoID))

		t2 := time.Now().UTC().Add(time.Second)
		hub.setItems(childID, abortedCodexItems(t2, "rb-pre-c2-abort", "Round 2 child aborted")...)
		cHist := exitedRow("box", childID, "Round 2 aborted child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t2, 8)
		hub.setSessions("box", cHist, pHist)
		rr5NodeSessions(s, "box", cHist, pHist)

		s2 := runHeldThenRestart(t, s, hub, database, todoID, callsBefore, receiptsBefore)
		cur, receipts := readStaleTodo(t, s2, todoID), readTodoReceipts(t, database, todoID)
		if judged := hub.judgeCalls.Load() - callsBefore; judged != 0 || len(receipts) > receiptsBefore ||
			cur.Supervision.ResumedAt == nil || cur.Supervision.State == "pending_review" {
			t.Fatalf("pre-rework Round 1 turn k2 (zero restart, parent never ran in R2) released Round 2: judged=%d state=%q resumed=%v receipts=%+v",
				judged, cur.Supervision.State, cur.Supervision.ResumedAt != nil, receipts)
		}
		if err := acceptTask(t, s2, todoID); err == nil {
			t.Fatal("task_review(accepted) closed aborted Round 2 using pre-rework Round 1 turn k2")
		}
	})

	t.Run("other_computer", func(t *testing.T) {
		createdAt := time.Now().UTC().Add(-5 * time.Minute)
		s, hub, database, todoID, parentID := backdatedTaskOnly(t, createdAt)
		ctx := t.Context()
		childID := "01a27901-rb-pre2-child"
		hub.setConnectedAt("box2", createdAt.Add(-time.Minute))

		// Round 1 settles on k1 (hub records k1 at T1 >= r.opened).
		t1 := time.Now().UTC().Add(-2 * time.Minute)
		hub.setItems(parentID, closedCodexItems(t1, "rb-pre2-p1-k1", "Round 1 initial reply on box.")...)
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})

		// Pre-rework turn k2 on box (closed 1 minute before rework; box briefly offline during rework).
		t1b := time.Now().UTC().Add(-time.Minute)
		hub.setItems(parentID, closedCodexItems(t1b, "rb-pre2-p1-k2", "Round 1 pre-rework follow-up on box.")...)
		pHist := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1b, 12)
		hub.setSessions("box", pHist)
		hub.setRetainedOffline("box", true)
		reworkTask(t, s, todoID, "Rework needed on box2")
		hub.setRetainedOffline("box", false)
		hub.setConnectedAt("box", time.Now().UTC())
		rr5NodeSessions(s, "box", pHist)

		linkSpawnedChild(t, s, todoID, "box2", childID, "Box2 round 2 child", "box/"+parentID)
		cWork := proto.Session{
			SessionID: childID, MachineID: "box2", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Box2 round 2 child", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
			IsSubagent: true, ParentSessionID: parentID,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: time.Now().UTC(), Rev: 5,
		}
		hub.setSessions("box2", cWork)
		rr5NodeSessions(s, "box2", cWork)
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box2", SessionID: childID})
		waitSettleUntil(t, "round 2 resumed on box2 child", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
		})
		callsBefore, receiptsBefore := hub.judgeCalls.Load(), len(readTodoReceipts(t, database, todoID))

		// Box2 child aborts -> verifyReconnectRows cross-machine all-links check reads box parent's pre-rework k2.
		t2 := time.Now().UTC().Add(time.Second)
		hub.setItems(childID, abortedCodexItems(t2, "rb-pre2-c2-abort", "Box2 child aborted")...)
		cHist := exitedRow("box2", childID, "Box2 round 2 child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t2, 6)
		hub.setSessions("box2", cHist)
		rr5NodeSessions(s, "box2", cHist)

		s2 := runHeldThenRestart(t, s, hub, database, todoID, callsBefore, receiptsBefore)
		cur, receipts := readStaleTodo(t, s2, todoID), readTodoReceipts(t, database, todoID)
		if judged := hub.judgeCalls.Load() - callsBefore; judged != 0 || len(receipts) > receiptsBefore ||
			cur.Supervision.ResumedAt == nil || cur.Supervision.State == "pending_review" {
			t.Fatalf("cross-computer pre-rework Round 1 turn k2 released Round 2's box2 child: judged=%d state=%q resumed=%v receipts=%+v",
				judged, cur.Supervision.State, cur.Supervision.ResumedAt != nil, receipts)
		}
		if err := acceptTask(t, s2, todoID); err == nil {
			t.Fatal("task_review(accepted) closed aborted Round 2 via cross-computer pre-rework turn k2")
		}
	})
}

// TestUnheardParentEndStandsForAReopenedOrFirstRound: a parent's clean end written in the round, its start unheard,
// stands for the round next to an interrupted sub-agent, and the round is judged exactly once on the parent's words.
//   - reopened_round: round 1 closed on the parent's end and was accepted; the task was reopened, and in the reopened
//     round the parent wrote a new end. The reopening read where the round starts on the parent (round 1's end).
//   - first_round: the parent and its sub-agent both stopped between two polls of round 1, with a restart of the hub
//     before. The link read where the round starts on the parent, and the task keeps it across the restart.
func TestUnheardParentEndStandsForAReopenedOrFirstRound(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	t.Run("reopened_round", func(t *testing.T) {
		s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
		ctx := t.Context()
		childID := "01a27901-rb-reopen-child"

		// Round 1 closes cleanly on parent (k1 read at T1) -> pending_review -> accepted (DoneAt != nil).
		t1 := time.Now().UTC()
		hub.setItems(parentID, closedCodexItems(t1, "rb-reopen-p1", "Round 1 completed cleanly.")...)
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		readsBeforeAccept := hub.itemReads.Load()
		if err := acceptTask(t, s, todoID); err != nil {
			t.Fatalf("accept round 1: %v", err)
		}
		waitSettleUntil(t, "round 1 closed and outcome read finished", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).DoneAt != nil && hub.itemReads.Load() > readsBeforeAccept
		})
		// Ensure clock moves strictly past closeout's lastTurnItems read before reopening.
		afterClose := time.Now().UTC()
		waitSettleUntil(t, "clock past closeout read", 2*time.Second, func() bool {
			return time.Now().UTC().After(afterClose.Add(20 * time.Millisecond))
		})

		// User reopens the task (ReopenedAt = T2 > T1).
		if code, body := resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/"+todoID, map[string]any{"done": false}); code != http.StatusOK {
			t.Fatalf("reopen todo: %d %s", code, body)
		}
		waitSettleUntil(t, "todo reopened", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).DoneAt == nil
		})

		// Reopened Round 2: child starts (heard), parent does a legit Round 2 turn k2 (start unheard,
		// closed 15s after reopen) and exits cleanly; child aborts. Zero hub restart!
		linkSpawnedChild(t, s, todoID, "box", childID, "Reopened child", "box/"+parentID)
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: childID})
		waitSettleUntil(t, "reopened round 2 resumed on child", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
		})
		reopened := *readStaleTodo(t, s, todoID).Supervision.ResumedAt
		callsBefore := hub.judgeCalls.Load()

		parentEnd, childEnd := reopened.Add(15*time.Second), reopened.Add(17*time.Second)
		hub.setItems(parentID, closedCodexItems(parentEnd, "rb-reopen-p2", "Round 2 reopened parent fix complete.")...)
		hub.setItems(childID, abortedCodexItems(childEnd, "rb-reopen-c2-abort", "Reopened child aborted")...)
		pHist := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, parentEnd, 31)
		cHist := exitedRow("box", childID, "Reopened child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, childEnd, 8)
		hub.setSessions("box", cHist, pHist)
		rr5NodeSessions(s, "box", cHist, pHist)

		runLoopFor(t, s, 4*time.Second, func() bool {
			cur := readStaleTodo(t, s, todoID)
			return hub.judgeCalls.Load()-callsBefore >= 1 && cur.Supervision.ResumedAt == nil && cur.Supervision.State == "pending_review"
		})
		cur := readStaleTodo(t, s, todoID)
		if judged := hub.judgeCalls.Load() - callsBefore; judged != 1 || cur.Supervision.ResumedAt != nil || cur.Supervision.State != "pending_review" {
			t.Fatalf("reopened round with unheard clean parent left unjudged forever: judged=%d state=%q resumed=%v acceptErr=%v receipts=%+v",
				judged, cur.Supervision.State, cur.Supervision.ResumedAt != nil, acceptTask(t, s, todoID), readTodoReceipts(t, database, todoID))
		}
		if body := lastJudgeBody(hub); !strings.Contains(body, "Round 2 reopened parent fix complete") {
			t.Fatalf("judged wrong turn: %s", body)
		}
		if err := acceptTask(t, s, todoID); err != nil {
			t.Fatalf("task_review(accepted) refused after reopened round judged: %v", err)
		}
	})

	t.Run("first_round", func(t *testing.T) {
		// Supervised task in Round 1 (setupRRTaskWithDB adopts via agent_send without reading parent's
		// transcript or firing TurnStarted(parent)). Backdate ledger before Round 1 work starts, zero mid-round restart.
		s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
		childID := "01a27901-rb-first-child"
		rr5BackdateLedger(t, database)
		s.Close()
		s = rr5Restart(t, hub, database, true)
		_ = readStaleTodo(t, s, todoID)

		linkSpawnedChild(t, s, todoID, "box", childID, "First round child", "box/"+parentID)
		callsBefore := hub.judgeCalls.Load()

		// Round 1 executes during a poll gap (zero hub restart!): parent finishes cleanly at now+15s
		// (start unheard), child aborts at now+17s, and box reports both as codex_history.
		now := time.Now().UTC()
		parentEnd, childEnd := now.Add(15*time.Second), now.Add(17*time.Second)
		hub.setItems(parentID, closedCodexItems(parentEnd, "rb-first-p1", "First round parent fix complete.")...)
		hub.setItems(childID, abortedCodexItems(childEnd, "rb-first-c1-abort", "First round child aborted")...)
		pHist := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, parentEnd, 11)
		cHist := exitedRow("box", childID, "First round child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, childEnd, 6)
		hub.setSessions("box", cHist, pHist)
		rr5NodeSessions(s, "box", cHist, pHist)

		// Two supervision sweeps let Tick 1 cache the newer aborted child and Tick 2 pick the clean parent.
		runSupervisionSweeps(t, s, hub.settleIntegrationHub, 6)
		runSupervisionSweeps(t, s, hub.settleIntegrationHub, 6)
		runLoopFor(t, s, 4*time.Second, func() bool {
			cur := readStaleTodo(t, s, todoID)
			return hub.judgeCalls.Load()-callsBefore >= 1 && cur.Supervision != nil && cur.Supervision.State == "pending_review"
		})
		cur := readStaleTodo(t, s, todoID)
		if judged := hub.judgeCalls.Load() - callsBefore; judged != 1 || cur.Supervision == nil || cur.Supervision.State != "pending_review" {
			t.Fatalf("first round with unheard clean parent left unjudged forever: judged=%d sup=%+v receipts=%+v",
				judged, cur.Supervision, readTodoReceipts(t, database, todoID))
		}
		if body := lastJudgeBody(hub); !strings.Contains(body, "First round parent fix complete") {
			t.Fatalf("judged wrong turn: %s", body)
		}
		if err := acceptTask(t, s, todoID); err != nil {
			t.Fatalf("task_review(accepted) refused after first round judged: %v", err)
		}
	})
}

// readTodoDetail is todo id as GET /api/v1/todos/{id} has it.
func readTodoDetail(t *testing.T, s *assistant.Service, id string) staleTodoDetail {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos/"+id, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos/%s = %d: %s", id, code, body)
	}
	var resp struct {
		Todo staleTodoDetail `json:"todo"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode todo %s: %v", id, err)
	}
	if resp.Todo.ID == "" {
		var flat staleTodoDetail
		if err := json.Unmarshal(body, &flat); err == nil && flat.ID != "" {
			return flat
		}
		t.Fatalf("empty todo in GET /api/v1/todos/%s: %s", id, body)
	}
	return resp.Todo
}

// TestReadsOfManySessionsNeverReviveAnEarlierRoundsEnd: round 1 closed on the parent's end, the task was reworked,
// and round 2 heard the parent start with no new end written; its sub-agent ended interrupted, and round 2 is held. The
// hub then reads the transcripts of thousands of other sessions (other tasks' deliverables), and the parent's computer
// connects again, which drops the proofs read on its old connection. Reading round 1's end again never makes it new:
// where the round starts is kept with the task, not with what the hub read lately. Round 2 stays held.
func TestReadsOfManySessionsNeverReviveAnEarlierRoundsEnd(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	createdAt := time.Now().UTC().Add(-5 * time.Minute)
	s, hub, database, dsn, todoID, parentID := backdatedTask(t, createdAt)
	ctx := t.Context()
	childID := "01a27901-rb-many-child"

	// Pre-populate 80 churn todos (80 x 300 = 24,000 distinct unrelated box sessions) BEFORE Round 1 starts.
	// Waves of 8 concurrent read-only GET /api/v1/todos/{churnTodo}/deliverables calls invoke lastTurnItems ->
	// transcript reads across 2,400 distinct sessions per wave, with no restart of the hub.
	const churnWaves = 10
	const waveWidth = 8
	const churnBatches = churnWaves * waveWidth
	const perBatch = 300
	churnConn := createdAt.Add(-time.Minute)
	churnItems := []proto.Item{{ID: "end-churn", Kind: "turn_duration", TS: churnConn, TurnDuration: &proto.TurnDuration{TurnID: "churn-end"}}}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	for b := 0; b < churnBatches; b++ {
		churnTodo := fmt.Sprintf("todo_many_reads_%d", b)
		if err := database.CreateTodo(ctx, db.TodoRow{
			ID: churnTodo, Title: "Churn task", ItemType: db.ItemTypeTask,
			Origin: "", CreatedAt: createdAt, UpdatedAt: createdAt,
		}); err != nil {
			_ = conn.Close(ctx)
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx,
			`INSERT INTO todo_agents (todo_id, machine_id, session_id, linked_at)
			 SELECT $1, 'box', $2 || lpad(g::text, 5, '0'), $3 FROM generate_series(1, $4) AS g`,
			churnTodo, fmt.Sprintf("01a27901-ch%d-", b), createdAt, perBatch,
		); err != nil {
			_ = conn.Close(ctx)
			t.Fatalf("insert churn agents batch %d: %v", b, err)
		}
		for i := 1; i <= perBatch; i++ {
			hub.setItems(fmt.Sprintf("01a27901-ch%d-%05d", b, i), churnItems...)
		}
	}
	_ = conn.Close(ctx)
	s.Close()
	s = rr5Restart(t, hub, database, true)
	_ = readTodoDetail(t, s, todoID)

	// Round 1 ends cleanly on parent at t1 = now - 2m -> done-check -> pending_review -> rework.
	t1 := time.Now().UTC().Add(-2 * time.Minute)
	hub.setItems(parentID, closedCodexItems(t1, "rb-many-p1-stale", "Round 1 stale reply before the reads.")...)
	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readTodoDetail(t, s, todoID).Supervision.State == "pending_review"
	})
	reworkTask(t, s, todoID, "Please fix edge case in round 2")
	s.SessionsChanged(ctx, assistant.DeviceSessions{
		MachineID: "box",
		Connected: time.Now().UTC(),
		Sessions: []proto.Session{{
			SessionID: childID, MachineID: "box", Agent: "codex", Title: "Round 2 aborted child",
			Cwd: "/code/app", Status: proto.StatusWorking, State: proto.StateWorking,
			SpawnFrom: todoID + "@box/" + parentID, UpdatedAt: time.Now().UTC(),
		}},
	})
	waitSettleUntil(t, "spawned child linked", 3*time.Second, func() bool {
		for _, a := range readTodoDetail(t, s, todoID).Agents {
			if a.MachineID == "box" && a.SessionID == childID && a.ReleasedAt == nil {
				return true
			}
		}
		return false
	})

	// Round 2 hears the parent start; no new end is written.
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
		return readTodoDetail(t, s, todoID).Supervision.ResumedAt != nil
	})
	callsBefore, receiptsBefore := hub.judgeCalls.Load(), len(readTodoReceipts(t, database, todoID))

	t2 := time.Now().UTC().Add(time.Second)
	hub.setItems(childID, abortedCodexItems(t2, "rb-many-c2-abort", "Round 2 child aborted")...)
	pHist := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 10)
	cHist := exitedRow("box", childID, "Round 2 aborted child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t2, 8)
	hub.setSessions("box", cHist, pHist)
	rr5NodeSessions(s, "box", cHist, pHist)

	// Before the reads, round 2 is held.
	runLoopFor(t, s, 500*time.Millisecond, func() bool { return hub.judgeCalls.Load() > callsBefore })
	if judged := hub.judgeCalls.Load() - callsBefore; judged != 0 {
		t.Fatalf("round 2 judged before the reads: judged=%d", judged)
	}

	// Require cumulative distinct-session reads across waves rather than a per-wave wall-clock throughput floor:
	// each /deliverables call carries a 5s context deadline, so a loaded host may finish fewer sessions per wave
	// while still making forward progress and overflowing the transcript-read cache over enough waves.
	const minTotalChurnReads int32 = 4800
	var totalReads int32
	reconnectChecks := 0
	falselyJudged := false
	for w := 0; w < churnWaves; w++ {
		readsBefore := hub.itemReads.Load()
		var wg sync.WaitGroup
		errCh := make(chan string, waveWidth)
		for k := 0; k < waveWidth; k++ {
			b := w*waveWidth + k
			wg.Add(1)
			go func(batch int) {
				defer wg.Done()
				churnTodo := fmt.Sprintf("todo_many_reads_%d", batch)
				if code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos/"+churnTodo+"/deliverables", nil); code != http.StatusOK {
					errCh <- fmt.Sprintf("churn deliverables batch %d: %d %s", batch, code, body)
				}
			}(b)
		}
		wg.Wait()
		close(errCh)
		for msg := range errCh {
			t.Fatal(msg)
		}
		got := hub.itemReads.Load() - readsBefore
		if got == 0 {
			t.Fatalf("churn wave %d read 0 sessions, want > 0", w)
		}
		totalReads += got
		if totalReads < minTotalChurnReads {
			continue
		}
		reconnectChecks++
		callsAfterChurn := hub.judgeCalls.Load()
		hub.setConnectedAt("box", time.Now().UTC().Add(time.Duration(w+1)*time.Second))
		hub.setSessions("box", cHist, pHist)
		rr5NodeSessions(s, "box", cHist, pHist)
		if runLoopFor(t, s, 1200*time.Millisecond, func() bool {
			cur := readTodoDetail(t, s, todoID)
			return hub.judgeCalls.Load()-callsAfterChurn >= 1 && cur.Supervision.ResumedAt == nil
		}) {
			falselyJudged = true
			break
		}
	}
	if totalReads < minTotalChurnReads || reconnectChecks == 0 {
		t.Fatalf("churn waves read %d total sessions across %d waves (%d reconnect checks), want >= %d reads",
			totalReads, churnWaves, reconnectChecks, minTotalChurnReads)
	}

	cur, receipts := readTodoDetail(t, s, todoID), readTodoReceipts(t, database, todoID)
	if falselyJudged || len(receipts) > receiptsBefore ||
		cur.Supervision.ResumedAt == nil || cur.Supervision.State == "pending_review" {
		t.Fatalf("after reads of many sessions, round 1's end stood for round 2: state=%q resumed=%v receipts=%+v",
			cur.Supervision.State, cur.Supervision.ResumedAt != nil, receipts)
	}
	if err := acceptTask(t, s, todoID); err == nil {
		t.Fatal("task_review(accepted) closed the held round 2 after reads of many sessions")
	}
}

// TestNotDoneJudgmentClosesTheRoundAcrossARestart: round 1 was judged not done, and the hub restarted.
//   - done_check_then_parent_starts: the judgment came from a done check (the ledger has none of it); round 2 hears the
//     parent start with no new end written, which clears the check, and its sub-agent ends interrupted. The judgment
//     read where round 2 starts, and the task keeps it: round 1's end is not judged again as round 2's.
//   - ledger_then_child_only: the judgment is on the ledger and round 2 runs only on the sub-agent. Held.
//   - runtime_without_native_end: a parent whose runtime writes no native turn end never stands for a round. Held.
func TestNotDoneJudgmentClosesTheRoundAcrossARestart(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	t.Run("done_check_then_parent_starts", func(t *testing.T) {
		createdAt := time.Now().UTC().Add(-5 * time.Minute)
		s, hub, database, todoID, parentID := backdatedTaskOnly(t, createdAt)
		ctx := t.Context()
		childID := "01a27901-rb-nd-child"

		setJudgeReply(hub, `{"verdict":"not_done","reason":"round 1 work incomplete"}`)
		t1 := time.Now().UTC().Add(-2 * time.Minute)
		hub.setItems(parentID, closedCodexItems(t1, "rb-nd-p1-notdone", "Round 1 partial work, not finished.")...)
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "not_done check stored", 3*time.Second, func() bool {
			return hub.judgeCalls.Load() >= 1 && todoHasCheck(t, s, todoID)
		})

		// The hub restarts.
		s.Close()
		s = rr5Restart(t, hub, database, true)
		_ = readStaleTodo(t, s, todoID)
		setJudgeReply(hub, `{"verdict":"done","reason":"wrongly rejudged round 1 not_done as done"}`)

		// Link spawned child directly (no concurrent StatusWorking inOrder race), then parent starts in Round 2.
		if _, err := database.LinkTodoAgentWithSource(ctx, todoID, "box", childID, "Round 2 aborted child", "/code/app", "codex", "", "spawned", "box/"+parentID, time.Now().UTC()); err != nil {
			t.Fatalf("link child: %v", err)
		}
		s.Close()
		s = rr5Restart(t, hub, database, true)
		_ = readStaleTodo(t, s, todoID)
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		callsBefore, receiptsBefore := hub.judgeCalls.Load(), len(readTodoReceipts(t, database, todoID))

		t2 := time.Now().UTC().Add(time.Second)
		hub.setItems(childID, abortedCodexItems(t2, "rb-nd-c2-abort", "Round 2 child aborted")...)
		pHist := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 10)
		cHist := exitedRow("box", childID, "Round 2 aborted child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t2, 8)
		hub.setSessions("box", cHist, pHist)
		rr5NodeSessions(s, "box", cHist, pHist)
		s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})

		s2 := runHeldThenRestart(t, s, hub, database, todoID, callsBefore, receiptsBefore)
		cur, receipts := readStaleTodo(t, s2, todoID), readTodoReceipts(t, database, todoID)
		if judged := hub.judgeCalls.Load() - callsBefore; judged != 0 || len(receipts) > receiptsBefore || cur.Supervision.State == "pending_review" {
			t.Fatalf("after hub restart, Round 1 not_done end stood for Round 2's aborted child: judged=%d state=%q receipts=%+v",
				judged, cur.Supervision.State, receipts)
		}
	})

	t.Run("ledger_then_child_only", func(t *testing.T) {
		createdAt := time.Now().UTC().Add(-5 * time.Minute)
		s, hub, database, todoID, parentID := backdatedTaskOnly(t, createdAt)
		ctx := t.Context()
		childID := "01a27901-rb-nd2-child"

		setJudgeReply(hub, `{"verdict":"not_done","reason":"round 1 not finished"}`)
		t1 := time.Now().UTC().Add(-2 * time.Minute)
		hub.setItems(parentID, closedCodexItems(t1, "rb-nd2-p1-notdone", "Round 1 partial work.")...)
		pDone := proto.Session{
			SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t1, Rev: 11,
		}
		hub.setSessions("box", pDone)
		rr5NodeSessions(s, "box", pDone)
		s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		runLoopUntil(t, s, "round 1 judged not_done on ledger", func() bool {
			return hub.judgeCalls.Load() >= 1 && todoHasCheck(t, s, todoID)
		})

		s.Close()
		s = rr5Restart(t, hub, database, true)
		_ = readStaleTodo(t, s, todoID)
		setJudgeReply(hub, `{"verdict":"done","reason":"should never run"}`)

		linkSpawnedChild(t, s, todoID, "box", childID, "Round 2 child", "box/"+parentID)
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: childID})
		callsBefore, receiptsBefore := hub.judgeCalls.Load(), len(readTodoReceipts(t, database, todoID))

		t2 := time.Now().UTC().Add(time.Second)
		hub.setItems(childID, abortedCodexItems(t2, "rb-nd2-c2-abort", "Round 2 child aborted")...)
		pHist := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 11)
		cHist := exitedRow("box", childID, "Round 2 child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t2, 8)
		hub.setSessions("box", cHist, pHist)
		rr5NodeSessions(s, "box", cHist, pHist)

		s2 := runHeldThenRestart(t, s, hub, database, todoID, callsBefore, receiptsBefore)
		cur, receipts := readStaleTodo(t, s2, todoID), readTodoReceipts(t, database, todoID)
		if judged := hub.judgeCalls.Load() - callsBefore; judged != 0 || len(receipts) > receiptsBefore || cur.Supervision.State == "pending_review" {
			t.Fatalf("after hub restart, ledger-judged not_done end released Round 2: judged=%d state=%q receipts=%+v",
				judged, cur.Supervision.State, receipts)
		}
	})

	t.Run("runtime_without_native_end", func(t *testing.T) {
		s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
		ctx := t.Context()
		childID := "01a27901-rb-nn-child"

		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		reworkTask(t, s, todoID, "Try round 2")
		linkSpawnedChild(t, s, todoID, "box", childID, "Aborted child", "box/"+parentID)
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
		})
		callsBefore, receiptsBefore := hub.judgeCalls.Load(), len(readTodoReceipts(t, database, todoID))

		// Parent transcript has a plain assistant text item with NO native turn_duration end key.
		t2 := time.Now().UTC().Add(time.Second)
		hub.setItems(parentID,
			proto.Item{ID: "u-non-native", Role: "user", Kind: proto.KindText, Text: "Fix it", TS: t2.Add(-time.Second)},
			proto.Item{ID: "a-non-native", Role: "assistant", Kind: proto.KindText, Text: "Done without native turn end.", TS: t2, FullSize: 28},
		)
		hub.setItems(childID, abortedCodexItems(t2.Add(time.Second), "rb-nn-c2-abort", "Child aborted")...)
		pHist := exitedRow("box", parentID, "Non-native parent", "opencode", "", false, "", proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopExit}, t2, 31)
		cHist := exitedRow("box", childID, "Aborted child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t2.Add(time.Second), 8)
		hub.setSessions("box", cHist, pHist)
		rr5NodeSessions(s, "box", cHist, pHist)

		s2 := runHeldThenRestart(t, s, hub, database, todoID, callsBefore, receiptsBefore)
		cur, receipts := readStaleTodo(t, s2, todoID), readTodoReceipts(t, database, todoID)
		if judged := hub.judgeCalls.Load() - callsBefore; judged != 0 || len(receipts) > receiptsBefore ||
			cur.Supervision.ResumedAt == nil || cur.Supervision.State == "pending_review" {
			t.Fatalf("non-native runtime without turn-end key released aborted child: judged=%d state=%q resumed=%v receipts=%+v",
				judged, cur.Supervision.State, cur.Supervision.ResumedAt != nil, receipts)
		}
	})
}

// TestParentEndStandsAcrossARestartMidRound: a reworked task's parent closes its round 2 turn cleanly and exits while
// its sub-agent still works; the hub restarts; the sub-agent starts a later turn and ends interrupted. The parent's
// end is still round 2's: where the round starts on it was read at the review and is kept with the task. Round 2 is
// receipted on the parent's words with the sub-agent named and judged exactly once, also across a later restart.
func TestParentEndStandsAcrossARestartMidRound(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
	ctx := t.Context()
	childID := "01a27901-rb-restart-child"

	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	reworkTask(t, s, todoID, "Add verification in round 2")
	linkSpawnedChild(t, s, todoID, "box", childID, "Spawned child", "box/"+parentID)
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	waitSettleUntil(t, "round 2 resumed on the parent", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
	})
	t1 := *readStaleTodo(t, s, todoID).Supervision.ResumedAt
	callsBefore := hub.judgeCalls.Load()

	t2 := t1.Add(20 * time.Millisecond)
	hub.setItems(parentID, closedCodexItems(t2, "rb-restart-p2", "Round 2 parent clean exit.")...)
	parent := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t2, 31)
	working := proto.Session{
		SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Spawned child", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
		IsSubagent: true, ParentSessionID: parentID,
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t2, Rev: 7,
	}
	hub.setSessions("box", working, parent)
	rr5NodeSessions(s, "box", working, parent)
	s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})

	s.Close()
	s = rr5Restart(t, hub, database, true)
	waitSettleUntil(t, "the hub's clock past the parent's end", 3*time.Second, func() bool {
		return time.Now().UTC().After(t2.Add(10 * time.Millisecond))
	})
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: childID})
	waitSettleUntil(t, "resumed_at past the parent's end", 3*time.Second, func() bool {
		r := readStaleTodo(t, s, todoID).Supervision.ResumedAt
		return r != nil && r.After(t2)
	})
	t4 := time.Now().UTC().Add(time.Second)
	hub.setItems(childID, abortedCodexItems(t4, "rb-restart-c2-abort", "Child aborted after the restart")...)
	child := exitedRow("box", childID, "Spawned child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t4, 8)
	hub.setSessions("box", child, parent)
	rr5NodeSessions(s, "box", child, parent)

	judgedOnce(t, s, hub, database, todoID, callsBefore, "Round 2 parent clean exit")
	if !receiptNames(t, database, todoID, "Round 2 parent clean exit", "Spawned child") {
		t.Fatalf("done receipt does not carry the parent's reply and name the aborted sub-agent: %+v", readTodoReceipts(t, database, todoID))
	}
}
