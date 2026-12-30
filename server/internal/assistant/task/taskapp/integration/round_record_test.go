package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// The round-start record is written in one place, after the state it follows is written: a refused review, a relink
// after a restart, a judgment that returns early, an automatic link and a failed write of the record each leave a
// parent's clean end standing for its round, and a computer that connects again in the middle of a settlement never
// makes an aborted child the round's representative.

// todoCheckShown says whether the to-do list shows todo id with a judgment's check.
func todoCheckShown(t *testing.T, s *assistant.Service, id string) bool {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var resp struct {
		Todos []struct {
			ID    string          `json:"id"`
			Check json.RawMessage `json:"check"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode todos: %v", err)
	}
	for _, td := range resp.Todos {
		if td.ID == id {
			c := strings.TrimSpace(string(td.Check))
			return c != "" && c != "null"
		}
	}
	return false
}

// TestRefusedReviewLeavesTheRoundStart: a review the ledger refuses (a park with no progress since the last one) writes
// nothing, so it records no new start either: the parent's round 2 end, closed before the refusal, is still judged
// once the child aborts.
func TestRefusedReviewLeavesTheRoundStart(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	t.Run("refused_no_progress_park_review_while_child_works", func(t *testing.T) {
		s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
		ctx := t.Context()
		childID := "01a27901-r5adv1-child"

		t1 := time.Now().UTC().Add(-time.Minute)
		hub.setItems(parentID, closedCodexItems(t1, "r5adv1-p1", "Round 1 done.")...)
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		parkArgs := map[string]any{
			"todo_id":    todoID,
			"verdict":    "parked",
			"until":      "2h",
			"waiting_on": "external_event",
			"reason":     "waiting for upstream deploy",
			"evidence": map[string]any{
				"kind":       "external_event",
				"target":     "upstream deploy pipeline",
				"wake":       "deploy pipeline reaches green state",
				"next_actor": "external",
				"url":        "https://status.example.com/deploy/1",
			},
		}
		if res, err := runToolOn(t, s, "server", "main0001", "task_review", parkArgs); err != nil {
			t.Fatalf("first task_review(parked) failed: %v (%s)", err, res)
		}
		linkSpawnedChild(t, s, todoID, "box", childID, "Spawned child", "box/"+parentID)

		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
		})
		callsBefore := hub.judgeCalls.Load()

		t2 := time.Now().UTC()
		t3 := t2.Add(time.Second)
		hub.setItems(parentID, closedCodexItems(t2, "r5adv1-p2", "Round 2 parent fix complete.")...)
		hub.setItems(childID, abortedCodexItems(t3, "r5adv1-c2-abort", "Child aborted in round 2")...)
		pHist := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t2, 31)
		cHist := exitedRow("box", childID, "Spawned child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t3, 8)
		hub.setSessions("box", cHist, pHist)

		_, err := runToolOn(t, s, "server", "main0001", "task_review", parkArgs)
		if err == nil || !strings.Contains(err.Error(), "no progress") {
			t.Fatalf("expected second task_review(parked) to be refused by waitProgressErr (no progress), got: %v", err)
		}

		rr5NodeSessions(s, "box", cHist, pHist)

		ok := runLoopFor(t, s, 4*time.Second, func() bool {
			cur := readStaleTodo(t, s, todoID)
			return hub.judgeCalls.Load()-callsBefore >= 1 && cur.Supervision.ResumedAt == nil && cur.Supervision.State == "pending_review"
		})
		cur := readStaleTodo(t, s, todoID)
		judged := hub.judgeCalls.Load() - callsBefore
		if !ok || judged != 1 || cur.Supervision.ResumedAt != nil || cur.Supervision.State != "pending_review" {
			t.Fatalf("refused task_review(parked, waitProgressErr) poisoned Round 2 start and left round unjudged forever: judged=%d state=%q resumed=%v receipts=%+v acceptErr=%v",
				judged, cur.Supervision.State, cur.Supervision.ResumedAt != nil, readTodoReceipts(t, database, todoID), acceptTask(t, s, todoID))
		}
		if !strings.Contains(lastJudgeBody(hub), "Round 2 parent fix complete") {
			t.Fatalf("judge did not see parent round 2 reply: %s", lastJudgeBody(hub))
		}
		if err := acceptTask(t, s, todoID); err != nil {
			t.Fatalf("task_review(accepted) refused after round 2 judgment: %v", err)
		}
	})
}

// TestRelinkAfterRestartKeepsTheRoundStart: a parent linked again after a restart, before anything read the record,
// stays linked: it keeps the start the record has for its round, and its round 2 end, closed before the restart, is
// judged once the child aborts. A real unlink followed by a relink is a new link: work before it is never judged.
func TestRelinkAfterRestartKeepsTheRoundStart(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	t.Run("relink_keeps_the_round_start", func(t *testing.T) {
		relinkAfterRestartRoundStart(t, false)
	})
	t.Run("unlink_then_relink", func(t *testing.T) {
		relinkAfterRestartRoundStart(t, true)
	})
}

// persistedRoundLink reads the round-bases document straight from the database, without asking the live service to
// load it: that read is the persisted start recovery must use after a restart.
func persistedRoundLink(t *testing.T, database *db.DB, todoID, machineID, sessionID string) (end string, at time.Time, ok bool) {
	t.Helper()
	var rounds map[string]struct {
		Links []struct {
			Machine string    `json:"machine"`
			Session string    `json:"session"`
			End     string    `json:"end"`
			At      time.Time `json:"at"`
		} `json:"links"`
	}
	exists, err := database.Setting(t.Context(), roundbind.RoundBasesKey, &rounds)
	if err != nil {
		t.Fatalf("read %s: %v", roundbind.RoundBasesKey, err)
	}
	if !exists {
		return "", time.Time{}, false
	}
	for _, link := range rounds[todoID].Links {
		if link.Machine == machineID && link.Session == sessionID {
			return link.End, link.At, true
		}
	}
	return "", time.Time{}, false
}

// activeTodoAgentLinkedAt returns the linked_at of the todo's active link to the session.
func activeTodoAgentLinkedAt(t *testing.T, database *db.DB, todoID, machineID, sessionID string) time.Time {
	t.Helper()
	rows, err := database.ListAllTodoAgents(t.Context())
	if err != nil {
		t.Fatalf("ListAllTodoAgents: %v", err)
	}
	for _, row := range rows {
		if row.TodoID == todoID && row.MachineID == machineID && row.SessionID == sessionID &&
			row.ReleasedAt == nil && row.DismissedAt == nil {
			return row.LinkedAt
		}
	}
	t.Fatalf("no active link %s/%s on %s", machineID, sessionID, todoID)
	return time.Time{}
}

func relinkAfterRestartRoundStart(t *testing.T, unlinkFirst bool) {
	t.Helper()

	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
	ctx := t.Context()
	childID := "01a27901-r5adv2-child"

	t1 := time.Now().UTC().Add(-time.Minute)
	hub.setItems(parentID, closedCodexItems(t1, "r5adv2-p1", "Round 1 reply.")...)
	runDoneCheck(t, s, todoID)
	waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
	})
	reworkTask(t, s, todoID, "Implement round 2")
	linkSpawnedChild(t, s, todoID, "box", childID, "Spawned child", "box/"+parentID)
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
		return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
	})
	resumed := *readStaleTodo(t, s, todoID).Supervision.ResumedAt
	callsBefore := hub.judgeCalls.Load()
	receiptsBefore := len(readTodoReceipts(t, database, todoID))

	t2 := resumed.Add(10 * time.Millisecond)
	hub.setItems(parentID, closedCodexItems(t2, "r5adv2-p2", "Round 2 parent done before restart and relink.")...)
	pHist := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t2, 31)
	cWork := proto.Session{
		SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Spawned child", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
		IsSubagent: true, ParentSessionID: parentID,
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t2, Rev: 7,
	}
	hub.setSessions("box", cWork, pHist)
	rr5NodeSessions(s, "box", cWork, pHist)

	baseEndBefore, baseAtBefore, baseOK := persistedRoundLink(t, database, todoID, "box", parentID)
	linkedBefore := activeTodoAgentLinkedAt(t, database, todoID, "box", parentID)
	t.Logf("before restart: round link end=%q at=%v ok=%v todo_agents.linked_at=%v",
		baseEndBefore, baseAtBefore, baseOK, linkedBefore)
	if !baseOK || baseEndBefore != "r5adv2-p1" {
		t.Fatalf("persisted round start before restart = %q (%v), want r5adv2-p1", baseEndBefore, baseAtBefore)
	}

	s.Close()
	s = rr5Restart(t, hub, database, true)
	waitSettleUntil(t, "clock past parent end", 3*time.Second, func() bool {
		return time.Now().UTC().After(t2.Add(5 * time.Millisecond))
	})

	if unlinkFirst {
		if code, body := resumeHTTPJSON(t, s, http.MethodDelete, "/api/v1/todos/"+todoID+"/agents/box/"+parentID, nil); code != http.StatusOK {
			t.Fatalf("unlink parent after restart: %d %s", code, body)
		}
	}
	if code, body := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box/"+parentID, nil); code != http.StatusOK {
		t.Fatalf("relink parent after restart: %d %s", code, body)
	}

	baseEndAfter, baseAtAfter, baseOKAfter := persistedRoundLink(t, database, todoID, "box", parentID)
	linkedAfter := activeTodoAgentLinkedAt(t, database, todoID, "box", parentID)
	t.Logf("after relink: round link end=%q at=%v ok=%v todo_agents.linked_at=%v",
		baseEndAfter, baseAtAfter, baseOKAfter, linkedAfter)
	if !unlinkFirst {
		if !baseOKAfter || baseEndAfter != "r5adv2-p1" {
			t.Fatalf("relink rewrote the round start end to %q (%v), want the persisted r5adv2-p1", baseEndAfter, baseAtAfter)
		}
		if !baseAtAfter.After(baseAtBefore) {
			t.Fatalf("round link at did not advance: before=%v after=%v", baseAtBefore, baseAtAfter)
		}
		if !linkedAfter.After(linkedBefore) {
			t.Fatalf("agent linked_at did not advance: before=%v after=%v", linkedBefore, linkedAfter)
		}
	}

	t3 := time.Now().UTC().Add(time.Second)
	hub.setItems(childID, abortedCodexItems(t3, "r5adv2-c2-abort", "Child aborted after restart+relink")...)
	cHist := exitedRow("box", childID, "Spawned child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t3, 8)
	hub.setSessions("box", cHist, pHist)
	rr5NodeSessions(s, "box", cHist, pHist)

	ok := runLoopFor(t, s, 4*time.Second, func() bool {
		cur := readStaleTodo(t, s, todoID)
		return hub.judgeCalls.Load()-callsBefore >= 1 && cur.Supervision.ResumedAt == nil && cur.Supervision.State == "pending_review"
	})
	cur := readStaleTodo(t, s, todoID)
	judged := hub.judgeCalls.Load() - callsBefore
	receipts := len(readTodoReceipts(t, database, todoID)) - receiptsBefore
	if unlinkFirst {
		if judged != 0 || receipts != 0 || cur.Supervision.State == "pending_review" || cur.DoneAt != nil {
			t.Fatalf("real unlink then relink judged or released pre-link work: judged=%d newReceipts=%d state=%q resumed=%v done=%v",
				judged, receipts, cur.Supervision.State, cur.Supervision.ResumedAt != nil, cur.DoneAt != nil)
		}
		return
	}
	if !ok || judged != 1 || cur.Supervision.ResumedAt != nil || cur.Supervision.State != "pending_review" {
		t.Fatalf("relink after hub restart dropped persisted RoundBases start and left round unjudged forever: judged=%d state=%q resumed=%v receipts=%+v acceptErr=%v",
			judged, cur.Supervision.State, cur.Supervision.ResumedAt != nil, readTodoReceipts(t, database, todoID), acceptTask(t, s, todoID))
	}
	if receipts != 1 {
		t.Fatalf("expected exactly one new receipt, got %d", receipts)
	}
	if !strings.Contains(lastJudgeBody(hub), "Round 2 parent done before restart and relink") {
		t.Fatalf("judge did not see parent round 2 reply: %s", lastJudgeBody(hub))
	}
	if err := acceptTask(t, s, todoID); err != nil {
		t.Fatalf("task_review(accepted) refused after restart+relink: %v", err)
	}
}

// TestUnjudgedEarlyReturnLeavesTheRoundOpen: a judgment that returns before it is written (no main conversation to
// review the delivery yet) closes no round, so once settings recover and the hub restarts, recovery still judges the
// same completed work.
func TestUnjudgedEarlyReturnLeavesTheRoundOpen(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	database := openIsolatedManagerDB(t)
	ctx := t.Context()
	if err := database.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "",
		"done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	hub := newRRHub(t, `{"verdict":"done","reason":"unsupervised work verified"}`)
	hub.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	conn1 := time.Now().UTC().Add(-2 * time.Minute)
	hub.setConnectedAt("box", conn1)
	parentID := "01a27901-r5adv3-parent"
	childID := "01a27901-r5adv3-child"
	pWork := proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: conn1, Rev: 10,
	}
	cWork := proto.Session{
		SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Aborted child", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
		IsSubagent: true, ParentSessionID: parentID,
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: conn1, Rev: 5,
	}
	hub.setSessions("box", pWork, cWork)

	s := rr5Restart(t, hub, database, true)
	const todoID = "todo_r5adv3_missing_main"
	now := time.Now().UTC()
	if err := database.CreateTodo(ctx, db.TodoRow{
		ID: todoID, Title: "Missing main early return", ItemType: db.ItemTypeTask,
		Origin: "main0001", CreatedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if code, body := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box/"+parentID, nil); code != http.StatusOK {
		t.Fatalf("link parent: %d %s", code, body)
	}
	linkSpawnedChild(t, s, todoID, "box", childID, "Aborted child", "box/"+parentID)
	rr5NodeSessions(s, "box", pWork, cWork)
	waitSettleUntil(t, "both linked", 3*time.Second, func() bool {
		return len(readStaleTodo(t, s, todoID).Agents) == 2
	})

	t1 := time.Now().UTC()
	hub.setItems(parentID, closedCodexItems(t1, "r5adv3-p1", "Parent completed work before main configured.")...)
	hub.setItems(childID, abortedCodexItems(t1.Add(time.Second), "r5adv3-c1-abort", "Child aborted")...)
	pHist := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 20)
	cHist := exitedRow("box", childID, "Aborted child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t1.Add(time.Second), 8)
	hub.setSessions("box", cHist, pHist)
	rr5NodeSessions(s, "box", cHist, pHist)
	waitSettleUntil(t, "first applyTaskDone ran with main empty", 5*time.Second, func() bool {
		return hub.judgeCalls.Load() >= 1
	})
	pollUntil(500*time.Millisecond, func() bool {
		var raw json.RawMessage
		ok, err := database.Setting(ctx, "assistant.task_rounds", &raw)
		return err == nil && ok && strings.Contains(string(raw), "r5adv3-p1")
	})

	if err := database.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "main0001",
		"done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = rr5Restart(t, hub, database, true)
	rr5NodeSessions(s, "box", cHist, pHist)

	ok := runLoopFor(t, s, 5*time.Second, func() bool {
		cur := readStaleTodo(t, s, todoID)
		return cur.Supervision != nil && cur.Supervision.State == "pending_review"
	})
	cur := readStaleTodo(t, s, todoID)
	if !ok || cur.Supervision == nil || cur.Supervision.State != "pending_review" {
		t.Fatalf("applyTaskDone early return (main==\"\") poisoned base=k1 via defer markRound and stranded recovery after settings recovered: calls=%d supervision=%+v receipts=%+v",
			hub.judgeCalls.Load(), cur.Supervision, readTodoReceipts(t, database, todoID))
	}
}

// TestAutoLinkedParentEndStandsForItsRound: a parent linked through a workspace or through its start's creation id has
// its round's start recorded as it is linked, with every computer online and no restart, so its clean end is judged
// once its child aborts; a task closed, pruned from the record and reopened holds the closed round's end across a
// restart and judges the new round's.
func TestAutoLinkedParentEndStandsForItsRound(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	t.Run("space_linked_parent_clean_end_then_aborted_child_stuck_forever", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		ctx := t.Context()
		if err := database.PutSetting(ctx, "assistant", map[string]any{
			"machine_id":    "server",
			"main":          "main0001",
			"done_delay_ms": 1,
		}); err != nil {
			t.Fatal(err)
		}
		hub := newRRHub(t, `{"verdict":"done","reason":"space task verified"}`)
		hub.setSessions("server", proto.Session{
			SessionID: "main0001", MachineID: "server", Assistant: true,
			Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
		})
		conn1 := time.Now().UTC().Add(-time.Minute)
		hub.setConnectedAt("box", conn1)

		parentID := "01a27901-r5adv4-space-parent"
		childID := "01a27901-r5adv4-space-child"
		pWork := proto.Session{
			SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Space parent", Status: proto.StatusWorking, State: proto.StateWorking,
			Cwd: "/code/app", SpaceName: "demo-space",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: conn1, Rev: 10,
		}
		hub.setSessions("box", pWork)

		s := rr5Restart(t, hub, database, true)
		const todoID = "todo_r5adv4_space_link"
		now := time.Now().UTC()
		if err := database.CreateTodo(ctx, db.TodoRow{
			ID: todoID, Title: "Space linked task", ItemType: db.ItemTypeTask,
			Origin: "main0001", CreatedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		supervisedByMain(t, database, todoID, now.Add(-time.Minute))
		s.Close()
		s = rr5Restart(t, hub, database, true)
		_ = readStaleTodo(t, s, todoID)

		if code, body := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/spaces/box/demo-space", nil); code != http.StatusOK {
			t.Fatalf("PUT space link: %d %s", code, body)
		}
		waitSettleUntil(t, "space parent linked", 3*time.Second, func() bool {
			for _, a := range readStaleTodo(t, s, todoID).Agents {
				if a.MachineID == "box" && a.SessionID == parentID && a.ReleasedAt == nil {
					return true
				}
			}
			return false
		})
		linkSpawnedChild(t, s, todoID, "box", childID, "Spawned child", "box/"+parentID)
		cWork := proto.Session{
			SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Spawned child", Status: proto.StatusWorking, State: proto.StateWorking,
			Cwd: "/code/app", IsSubagent: true, ParentSessionID: parentID,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: now, Rev: 5,
		}
		hub.setSessions("box", pWork, cWork)
		rr5NodeSessions(s, "box", pWork, cWork)

		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		settleLinks(t, s, hub, database, todoID, parentID, childID)
		callsBefore := hub.judgeCalls.Load()
		t1 := time.Now().UTC()
		hub.setItems(parentID, closedCodexItems(t1, "r5adv4-space-p1", "Space-linked parent finished cleanly.")...)
		pHist := exitedRow("box", parentID, "Space parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 15)
		hub.setSessions("box", pHist, cWork)
		rr5NodeSessions(s, "box", pHist, cWork)

		t2 := t1.Add(time.Second)
		hub.setItems(childID, abortedCodexItems(t2, "r5adv4-space-c1-abort", "Child aborted")...)
		cHist := exitedRow("box", childID, "Spawned child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t2, 8)
		hub.setSessions("box", cHist, pHist)
		rr5NodeSessions(s, "box", cHist, pHist)

		ok := runLoopFor(t, s, 4*time.Second, func() bool { return judgedForReview(t, s, hub, database, todoID, callsBefore) })
		judged := hub.judgeCalls.Load() - callsBefore
		receipts := readTodoReceipts(t, database, todoID)
		if !ok || judged != 1 || len(receipts) == 0 {
			t.Fatalf("space-linked parent (linkTodoSpaceAgent skipped markRound) left Round 1 unjudged forever: judged=%d receipts=%+v",
				judged, receipts)
		}
		if !strings.Contains(lastJudgeBody(hub), "Space-linked parent finished cleanly") {
			t.Fatalf("judge did not see space-linked parent reply: %s", lastJudgeBody(hub))
		}
	})

	t.Run("creation_id_autolinked_parent_clean_end_then_aborted_child_stuck_forever", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		ctx := t.Context()
		if err := database.PutSetting(ctx, "assistant", map[string]any{
			"machine_id":    "server",
			"main":          "main0001",
			"done_delay_ms": 1,
		}); err != nil {
			t.Fatal(err)
		}
		hub := newRRHub(t, `{"verdict":"done","reason":"autolinked task verified"}`)
		hub.setSessions("server", proto.Session{
			SessionID: "main0001", MachineID: "server", Assistant: true,
			Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
		})
		conn1 := time.Now().UTC().Add(-time.Minute)
		hub.setConnectedAt("box", conn1)

		const todoID = "todo_r5adv4_creation_autolink"
		s := rr5Restart(t, hub, database, true) // a service has set the database up for to-dos
		now := time.Now().UTC()
		if err := database.CreateTodo(ctx, db.TodoRow{
			ID: todoID, Title: "Creation-ID autolinked task", ItemType: db.ItemTypeTask,
			Origin: "main0001", CreatedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		supervisedByMain(t, database, todoID, now.Add(-time.Minute))
		s.Close()
		s = rr5Restart(t, hub, database, true)
		_ = readStaleTodo(t, s, todoID)

		parentID := "01a27901-r5adv4-auto-parent"
		childID := "01a27901-r5adv4-auto-child"
		pWork := proto.Session{
			SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Auto-linked parent", Status: proto.StatusWorking, State: proto.StateWorking,
			Cwd:          "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: now, Rev: 10,
		}
		pWork.SetCreationID(todoID)
		hub.setSessions("box", pWork)
		s.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "box", Connected: conn1, Sessions: []proto.Session{pWork}})
		waitSettleUntil(t, "creation_id parent auto-linked", 3*time.Second, func() bool {
			for _, a := range readStaleTodo(t, s, todoID).Agents {
				if a.MachineID == "box" && a.SessionID == parentID && a.ReleasedAt == nil {
					return true
				}
			}
			return false
		})
		linkSpawnedChild(t, s, todoID, "box", childID, "Spawned child", "box/"+parentID)
		cWork := proto.Session{
			SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Spawned child", Status: proto.StatusWorking, State: proto.StateWorking,
			Cwd: "/code/app", IsSubagent: true, ParentSessionID: parentID,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: now, Rev: 5,
		}
		hub.setSessions("box", pWork, cWork)
		rr5NodeSessions(s, "box", pWork, cWork)

		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		settleLinks(t, s, hub, database, todoID, parentID, childID)
		callsBefore := hub.judgeCalls.Load()
		t1 := time.Now().UTC()
		hub.setItems(parentID, closedCodexItems(t1, "r5adv4-auto-p1", "Auto-linked parent finished cleanly.")...)
		pHist := exitedRow("box", parentID, "Auto-linked parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 15)
		hub.setSessions("box", pHist, cWork)
		rr5NodeSessions(s, "box", pHist, cWork)

		t2 := t1.Add(time.Second)
		hub.setItems(childID, abortedCodexItems(t2, "r5adv4-auto-c1-abort", "Child aborted")...)
		cHist := exitedRow("box", childID, "Spawned child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t2, 8)
		hub.setSessions("box", cHist, pHist)
		rr5NodeSessions(s, "box", cHist, pHist)

		ok := runLoopFor(t, s, 4*time.Second, func() bool { return judgedForReview(t, s, hub, database, todoID, callsBefore) })
		judged := hub.judgeCalls.Load() - callsBefore
		receipts := readTodoReceipts(t, database, todoID)
		if !ok || judged != 1 || len(receipts) == 0 {
			t.Fatalf("creation_id auto-linked parent (autoLinkTodos skipped markRound) left Round 1 unjudged forever: judged=%d receipts=%+v",
				judged, receipts)
		}
		if !strings.Contains(lastJudgeBody(hub), "Auto-linked parent finished cleanly") {
			t.Fatalf("judge did not see auto-linked parent reply: %s", lastJudgeBody(hub))
		}
	})

	t.Run("closed_pruned_reopened_stale_r1_held_and_fresh_r2_judged", func(t *testing.T) {
		s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
		childID := "01a27901-r5adv4-reopen-child"

		t1 := time.Now().UTC().Add(-time.Minute)
		hub.setItems(parentID, closedCodexItems(t1, "r5adv4-reopen-p1", "Round 1 reply before close.")...)
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})
		if err := acceptTask(t, s, todoID); err != nil {
			t.Fatalf("accept round 1: %v", err)
		}
		waitSettleUntil(t, "todo closed", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).DoneAt != nil
		})
		runSupervisionSweeps(t, s, hub.settleIntegrationHub, 4)

		reopened := time.Now().UTC()
		if code, body := resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/"+todoID, map[string]any{"done": false}); code != http.StatusOK {
			t.Fatalf("reopen todo: %d %s", code, body)
		}
		linkSpawnedChild(t, s, todoID, "box", childID, "Reopened child", "box/"+parentID)
		roundStored(t, database, todoID, reopened, parentID, childID) // the reopened round's starts outlive the restart
		callsBefore := hub.judgeCalls.Load()
		receiptsBefore := len(readTodoReceipts(t, database, todoID))

		t2 := time.Now().UTC()
		hub.setItems(childID, abortedCodexItems(t2, "r5adv4-reopen-c2-abort", "Reopened child aborted")...)
		p1Hist := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 20)
		c2Hist := exitedRow("box", childID, "Reopened child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t2, 8)
		hub.setSessions("box", c2Hist, p1Hist)
		rr5NodeSessions(s, "box", c2Hist, p1Hist)
		runLoopFor(t, s, 1200*time.Millisecond, func() bool {
			return hub.judgeCalls.Load()-callsBefore >= 1
		})
		s.Close()
		s = rr5Restart(t, hub, database, true)
		// One loop runs across the hold and the fresh end: a recovery the hold check started is not cut off (its retry
		// would wait past the test's patience) when the fresh end comes.
		stop := startLoop(t, s)
		sweeps := hub.listCalls.Load()
		waitSettleUntil(t, "four sweeps after the restart", 5*time.Second, func() bool { return hub.listCalls.Load()-sweeps >= 4 })
		if judged := hub.judgeCalls.Load() - callsBefore; judged != 0 || len(readTodoReceipts(t, database, todoID)) > receiptsBefore {
			stop()
			t.Fatalf("stale Round 1 end released reopened round after close+prune: judged=%d receipts=%+v",
				judged, readTodoReceipts(t, database, todoID))
		}

		t3 := time.Now().UTC() // the fresh end closes now, after the hold above
		hub.setItems(parentID, closedCodexItems(t3, "r5adv4-reopen-p2", "Fresh reopened round 2 reply.")...)
		p2Hist := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t3, 31)
		hub.setSessions("box", c2Hist, p2Hist)
		rr5NodeSessions(s, "box", c2Hist, p2Hist)

		ok := pollUntil(5*time.Second, func() bool {
			cur := readStaleTodo(t, s, todoID)
			return hub.judgeCalls.Load()-callsBefore >= 1 && cur.Supervision.ResumedAt == nil && cur.Supervision.State == "pending_review"
		})
		stop()
		cur := readStaleTodo(t, s, todoID)
		if !ok || hub.judgeCalls.Load()-callsBefore != 1 || cur.Supervision.State != "pending_review" {
			t.Fatalf("fresh reopened round 2 end after close+prune not judged once: judged=%d state=%q resumed=%v",
				hub.judgeCalls.Load()-callsBefore, cur.Supervision.State, cur.Supervision.ResumedAt != nil)
		}
		if !strings.Contains(lastJudgeBody(hub), "Fresh reopened round 2 reply") {
			t.Fatalf("judge did not see reopened round 2 reply: %s", lastJudgeBody(hub))
		}
	})
}

// settleLinks waits until the task's links to the parent and its child are in the database (an automatic link is
// written there after it is in memory), and lets two sweeps pass while both work, so that no edge of their work lands
// after the turn end the test judges next.
func settleLinks(t *testing.T, s *assistant.Service, hub *rrHub, database *db.DB, todoID string, sids ...string) {
	t.Helper()
	waitSettleUntil(t, "links stored", 5*time.Second, func() bool {
		rows, err := database.ListAllTodoAgents(t.Context())
		if err != nil {
			return false
		}
		for _, sid := range sids {
			if !slices.ContainsFunc(rows, func(r db.TodoAgentRow) bool { return r.TodoID == todoID && r.SessionID == sid }) {
				return false
			}
		}
		return true
	})
	runSupervisionSweeps(t, s, hub.settleIntegrationHub, 2)
}

// supervisedByMain has the main conversation supervise task todoID from at, as a task handed out by it is: a task made
// without a supervisor would join main only as the sweep finds its first turn ended, which a judgment of that turn
// already under way then drops as stale (and judges again).
func supervisedByMain(t *testing.T, database *db.DB, todoID string, at time.Time) {
	t.Helper()
	if err := database.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{TodoID: todoID, Supervisor: "main0001", UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
}

// judgedForReview reports whether task todoID was judged since callsBefore judge calls, its receipt is in the feed and
// the judgment is stored: the task waits for review (so the test does not end with the judgment still being written).
func judgedForReview(t *testing.T, s *assistant.Service, hub *rrHub, database *db.DB, todoID string, callsBefore int32) bool {
	t.Helper()
	cur := readStaleTodo(t, s, todoID)
	return hub.judgeCalls.Load()-callsBefore >= 1 && len(readTodoReceipts(t, database, todoID)) > 0 &&
		cur.Supervision != nil && cur.Supervision.State == "pending_review"
}

// roundStored waits until the database's record of task todoID's round starts has one for each of sids read since since.
func roundStored(t *testing.T, database *db.DB, todoID string, since time.Time, sids ...string) {
	t.Helper()
	type start struct {
		Session string    `json:"session"`
		At      time.Time `json:"at"`
	}
	waitSettleUntil(t, "round starts stored", 5*time.Second, func() bool {
		var rounds map[string]struct {
			Links []start `json:"links"`
		}
		if _, err := database.Setting(t.Context(), "assistant.task_rounds", &rounds); err != nil {
			return false
		}
		for _, sid := range sids {
			if !slices.ContainsFunc(rounds[todoID].Links, func(l start) bool { return l.Session == sid && !l.At.Before(since) }) {
				return false
			}
		}
		return true
	})
}

// startLoop runs s's supervision loop until the stop it gives is called; stop waits for the loop to end.
func startLoop(t *testing.T, s *assistant.Service) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	var once sync.Once
	return func() { once.Do(func() { cancel(); <-done }) }
}

// failingRoundStore is the database with writes of the round-start record failing while fail is set.
type failingRoundStore struct {
	*db.DB
	fail atomic.Bool
}

func (w *failingRoundStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == "assistant.task_rounds" && w.fail.Load() {
		return errors.New("simulated transient database error writing assistant.task_rounds")
	}
	return w.DB.PutSetting(ctx, key, v)
}

func restartOnStore(t *testing.T, hub *rrHub, st assistant.Store) *assistant.Service {
	t.Helper()
	base := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}
	s := newService(assistant.Options{
		Hub:     hub,
		Devices: &rrDevices{settleIntegrationDevices: base, rr: hub},
		Store:   func() assistant.Store { return st },
		Logf:    safeTestLogf(t),
	})
	t.Cleanup(s.Close)
	return s
}

// TestRoundStartWriteFailureAcrossRestart: a write of the round-start record that fails once is written again before a
// restart needs it: a not_done judgment's closed round still holds a later round's aborted child, and a rework's round
// 2 start still lets the parent's round 2 end be judged.
func TestRoundStartWriteFailureAcrossRestart(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	t.Run("not_done_put_setting_failure_then_restart_releases_stale_round1", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		ctx := t.Context()
		if err := database.PutSetting(ctx, "assistant", map[string]any{
			"machine_id":    "server",
			"main":          "main0001",
			"done_delay_ms": 1,
		}); err != nil {
			t.Fatal(err)
		}
		hub := newRRHub(t, `{"verdict":"not_done","reason":"only half done in round 1"}`)
		hub.setSessions("server", proto.Session{
			SessionID: "main0001", MachineID: "server", Assistant: true,
			Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
		})
		conn1 := time.Now().UTC().Add(-2 * time.Minute)
		hub.setConnectedAt("box", conn1)
		parentID := "01a27901-r5adv5a-parent"
		childID := "01a27901-r5adv5a-child"
		hub.setSessions("box", proto.Session{
			SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Codex parent", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: conn1, Rev: 10,
		})
		hub.setItems(parentID)
		rr5BackdateLedger(t, database) // before the service reads it: a ledger written behind a live service is another service's

		st := &failingRoundStore{DB: database}
		s := restartOnStore(t, hub, st)
		if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
			"machine": "box", "session_id": parentID, "text": "Do the work",
			"task": map[string]any{"title": "Write failure test", "done_when": []string{"tests pass"}},
		}); err != nil {
			t.Fatalf("agent_send adopt: %v", err)
		}
		code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
		if code != http.StatusOK {
			t.Fatalf("GET todos: %d %s", code, body)
		}
		var list struct {
			Todos []staleTodoDetail `json:"todos"`
		}
		if err := json.Unmarshal(body, &list); err != nil || len(list.Todos) != 1 {
			t.Fatalf("expected 1 todo, got %d", len(list.Todos))
		}
		todoID := list.Todos[0].ID

		t1 := time.Now().UTC()
		hub.setItems(parentID, closedCodexItems(t1, "r5adv5a-p1", "Round 1 partial work, not done.")...)
		st.fail.Store(true)
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "not_done check recorded", 3*time.Second, func() bool {
			return hub.judgeCalls.Load() >= 1 && todoCheckShown(t, s, todoID)
		})
		st.fail.Store(false)

		hub.mu.Lock()
		hub.judgeReply = `{"verdict":"done","reason":"false done on stale round 1 not_done"}`
		hub.mu.Unlock()

		linkSpawnedChild(t, s, todoID, "box", childID, "Round 2 child", "box/"+parentID)
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		waitSettleUntil(t, "t.Check cleared by Round 2 TurnStarted", 3*time.Second, func() bool {
			return !todoCheckShown(t, s, todoID)
		})
		s.Close()
		s = restartOnStore(t, hub, st)
		_ = readStaleTodo(t, s, todoID)
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})

		callsBefore := hub.judgeCalls.Load()
		receiptsBefore := len(readTodoReceipts(t, database, todoID))
		t2 := time.Now().UTC().Add(time.Second)
		hub.setItems(childID, abortedCodexItems(t2, "r5adv5a-c2-abort", "Round 2 child aborted")...)
		pHist := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 20)
		cHist := exitedRow("box", childID, "Round 2 child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t2, 8)
		hub.setSessions("box", cHist, pHist)
		rr5NodeSessions(s, "box", cHist, pHist)

		runLoopFor(t, s, 1500*time.Millisecond, func() bool {
			return hub.judgeCalls.Load()-callsBefore >= 1
		})
		cur := readStaleTodo(t, s, todoID)
		judged := hub.judgeCalls.Load() - callsBefore
		receipts := readTodoReceipts(t, database, todoID)
		if judged != 0 || len(receipts) > receiptsBefore || (cur.Supervision != nil && cur.Supervision.State == "pending_review") {
			t.Fatalf("after PutSetting failure on not_done + restart, stale Round-1 not_done end released Round 2 and flipped to done: judged=%d state=%q receipts=%+v judgeBody=%q",
				judged, cur.Supervision.State, receipts, lastJudgeBody(hub))
		}
	})

	t.Run("rework_put_setting_failure_then_restart_loses_round2_start", func(t *testing.T) {
		s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
		ctx := t.Context()
		childID := "01a27901-r5adv5b-child"
		st := &failingRoundStore{DB: database}
		s.Close()
		s = restartOnStore(t, hub, st)
		_ = readStaleTodo(t, s, todoID)

		t1 := time.Now().UTC().Add(-time.Minute)
		hub.setItems(parentID, closedCodexItems(t1, "r5adv5b-p1", "Round 1 reply.")...)
		runDoneCheck(t, s, todoID)
		waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
		})

		st.fail.Store(true)
		reworkTask(t, s, todoID, "Do round 2")
		st.fail.Store(false)

		linkSpawnedChild(t, s, todoID, "box", childID, "Spawned child", "box/"+parentID)
		s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
		waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
			return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
		})
		callsBefore := hub.judgeCalls.Load()

		t2 := time.Now().UTC()
		hub.setItems(parentID, closedCodexItems(t2, "r5adv5b-p2", "Round 2 parent clean exit.")...)
		pHist := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t2, 31)
		cWork := proto.Session{
			SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Spawned child", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
			IsSubagent: true, ParentSessionID: parentID,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t2, Rev: 7,
		}
		hub.setSessions("box", cWork, pHist)
		rr5NodeSessions(s, "box", cWork, pHist)

		runSupervisionSweeps(t, s, hub.settleIntegrationHub, 2)
		s.Close()
		s = restartOnStore(t, hub, st)
		_ = readStaleTodo(t, s, todoID)

		t3 := t2.Add(time.Second)
		hub.setItems(childID, abortedCodexItems(t3, "r5adv5b-c2-abort", "Child aborted")...)
		cHist := exitedRow("box", childID, "Spawned child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t3, 8)
		hub.setSessions("box", cHist, pHist)
		rr5NodeSessions(s, "box", cHist, pHist)

		ok := runLoopFor(t, s, 4*time.Second, func() bool {
			cur := readStaleTodo(t, s, todoID)
			return hub.judgeCalls.Load()-callsBefore >= 1 && cur.Supervision.ResumedAt == nil && cur.Supervision.State == "pending_review"
		})
		cur := readStaleTodo(t, s, todoID)
		if !ok || hub.judgeCalls.Load()-callsBefore != 1 || cur.Supervision.State != "pending_review" {
			t.Fatalf("transient PutSetting failure during rework was never retried and lost Round-2 start across restart: judged=%d state=%q resumed=%v",
				hub.judgeCalls.Load()-callsBefore, cur.Supervision.State, cur.Supervision.ResumedAt != nil)
		}
	})
}

// TestReconnectDuringSettleNeverPicksTheAbortedChild: the child's computer connects again just as a settlement has
// taken its proofs, which drops the child's proof on record before the settlement picks the round's representative.
// The representative comes from the proofs the settlement released the child by, where an aborted child never ties
// with its parent's proven clean end: no interrupted receipt is written for the child, and the round's one receipt is
// the parent's.
func TestReconnectDuringSettleNeverPicksTheAbortedChild(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	database := openIsolatedManagerDB(t)
	ctx := t.Context()
	if err := database.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server", "main": "main0001", "done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	parentID, childID := "01a27901-reconnect-parent", "01a27901-reconnect-child"
	hub := newRRHub(t, `{"verdict":"done","reason":"parent completed the task"}`)
	hub.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	conn1 := time.Now().UTC().Add(-2 * time.Minute)
	hub.setConnectedAt("box", conn1)
	hub.setConnectedAt("box2", conn1)
	pWork := proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Codex parent", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: conn1, Rev: 10,
	}
	cWork := proto.Session{
		SessionID: childID, MachineID: "box2", Agent: "codex", SourceKind: "codex_app_server",
		Title: "Aborted child", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
		IsSubagent: true, ParentSessionID: parentID,
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: conn1, Rev: 5,
	}
	hub.setSessions("box", pWork)
	hub.setSessions("box2", cWork)
	s := rr5Restart(t, hub, database, true)

	const todoID = "todo_reconnect_mid_settle"
	now := time.Now().UTC()
	if err := database.CreateTodo(ctx, db.TodoRow{
		ID: todoID, Title: "Reconnect in the middle of a settlement", ItemType: db.ItemTypeTask,
		Origin: "main0001", CreatedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if code, body := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box/"+parentID, nil); code != http.StatusOK {
		t.Fatalf("link parent: %d %s", code, body)
	}
	linkSpawnedChild(t, s, todoID, "box2", childID, "Aborted child", "box/"+parentID)
	rr5NodeSessions(s, "box", pWork)
	rr5NodeSessions(s, "box2", cWork)
	waitSettleUntil(t, "both agents linked", 3*time.Second, func() bool {
		return len(readStaleTodo(t, s, todoID).Agents) == 2
	})
	callsBefore := hub.judgeCalls.Load()

	t1 := time.Now().UTC()
	cHist := exitedRow("box2", childID, "Aborted child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t1.Add(time.Second), 6)
	var taken atomic.Int32
	var armed atomic.Bool
	t.Cleanup(roundbind.SetProofsTaken(func(todo string) {
		if todo != todoID {
			return
		}
		taken.Add(1)
		if armed.CompareAndSwap(true, false) { // box2 connects again before the representative is picked
			hub.setConnectedAt("box2", time.Now().UTC())
			rr5NodeSessions(s, "box2", cHist)
		}
	}))

	// The parent ends its turn cleanly and exits while the child still works: its clean end is proven on box.
	hub.setItems(parentID, closedCodexItems(t1, "reconnect-p1", "Parent finished cleanly on box.")...)
	pHist := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 11)
	hub.setSessions("box", pHist)
	rr5NodeSessions(s, "box", pHist)
	waitSettleUntil(t, "the parent's end settled as far as it can", 3*time.Second, func() bool { return taken.Load() > 0 })

	// The child aborts and exits on box2; box2 connects again in the middle of the settlement that releases the child.
	hub.setItems(childID, abortedCodexItems(t1.Add(time.Second), "reconnect-c1-abort", "Child aborted on box2")...)
	hub.setSessions("box2", cHist)
	armed.Store(true)
	rr5NodeSessions(s, "box2", cHist)
	interrupted := func() bool {
		for _, r := range readTodoReceipts(t, database, todoID) {
			if r.State != "done" || strings.Contains(strings.ToLower(r.Cause+" "+r.Error), "interrupt") { // the child's abort as the round's receipt
				return true
			}
		}
		return false
	}
	ok := runLoopFor(t, s, 5*time.Second, func() bool {
		return interrupted() || hub.judgeCalls.Load()-callsBefore >= 1 && len(readTodoReceipts(t, database, todoID)) > 0
	})
	if armed.Load() {
		t.Fatal("no settlement took its proofs once the child exited")
	}
	runLoopFor(t, s, 500*time.Millisecond, func() bool { return len(readTodoReceipts(t, database, todoID)) > 1 })
	// A judgment the reconnect overtook is asked again (work changed while judged): the round's receipt is one.
	judged, receipts := hub.judgeCalls.Load()-callsBefore, readTodoReceipts(t, database, todoID)
	if !ok || judged < 1 || len(receipts) != 1 || interrupted() {
		t.Fatalf("a reconnect between the settlement's proofs and its representative made the aborted child stand for the round: judged=%d receipts=%+v", judged, receipts)
	}
	if !strings.Contains(lastJudgeBody(hub), "Parent finished cleanly on box") {
		t.Fatalf("judge did not see the parent's reply: %s", lastJudgeBody(hub))
	}
}
