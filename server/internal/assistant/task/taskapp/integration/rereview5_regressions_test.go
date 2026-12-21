package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func rr5Restart(t *testing.T, hub *rrHub, database *db.DB, fleet bool) *assistant.Service {
	t.Helper()
	opts := assistant.Options{Hub: hub, Store: func() assistant.Store { return database }, Logf: safeTestLogf(t)}
	if fleet {
		base := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}
		opts.Devices = &rrDevices{settleIntegrationDevices: base, rr: hub}
	}
	s := assistant.New(opts)
	t.Cleanup(s.Close)
	return s
}

func rr5BackdateLedger(t *testing.T, database *db.DB) {
	t.Helper()
	doc := map[string]any{}
	var raw json.RawMessage
	if ok, err := database.Setting(t.Context(), "assistant.task_turns", &raw); err == nil && ok {
		_ = json.Unmarshal(raw, &doc)
	}
	doc["since"] = time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
	if err := database.PutSetting(t.Context(), "assistant.task_turns", doc); err != nil {
		t.Fatalf("back-date assistant.task_turns: %v", err)
	}
}

func rr5LinkPeer(t *testing.T, s *assistant.Service, todoID, machine, childID, title, parentRef, agent, source string) {
	t.Helper()
	s.SessionsChanged(t.Context(), assistant.DeviceSessions{
		MachineID: machine,
		Connected: time.Now().UTC(),
		Sessions: []proto.Session{{
			SessionID: childID, MachineID: machine, Agent: agent, SourceKind: source, Title: title,
			Cwd: "/code/app", Status: proto.StatusWorking, State: proto.StateWorking,
			SpawnFrom: todoID + "@" + parentRef, UpdatedAt: time.Now().UTC(),
		}},
	})
	waitSettleUntil(t, "peer linked on todo", 3*time.Second, func() bool {
		for _, a := range readStaleTodo(t, s, todoID).Agents {
			if a.MachineID == machine && a.SessionID == childID && a.ReleasedAt == nil {
				return true
			}
		}
		return false
	})
}

func rr5Codex(sid, machine, title, status, state string, at time.Time, rev int64) proto.Session {
	return proto.Session{
		SessionID: sid, MachineID: machine, Agent: "codex", SourceKind: "codex_app_server", Title: title,
		Status: status, State: state, Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: at, Rev: rev,
	}
}

func rr5NodeSessions(s *assistant.Service, machine string, rows ...proto.Session) {
	raw, _ := json.Marshal(map[string]any{"sessions": rows})
	s.NodeEvent(machine, "sessions.changed", raw)
}

func rr5SetJudge(hub *rrHub, reply string) {
	hub.mu.Lock()
	hub.judgeReply = reply
	hub.mu.Unlock()
}

func rr5RawTodo(t *testing.T, s *assistant.Service, id string) map[string]any {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET todos: status %d", code)
	}
	var resp struct {
		Todos []map[string]any `json:"todos"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode todos: %v", err)
	}
	for _, td := range resp.Todos {
		if td["id"] == id {
			return td
		}
	}
	return nil
}

// N5-1 (R5-F): sweep recovery (unheard settle) must not block forever on an idle peer whose runtime does
// not write native turn_duration ends (e.g. pi) or a linked native peer that has never run a turn yet.
func TestRR5IdlePeerWithoutNativeEndSweep(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	for _, tc := range []struct {
		name  string
		agent string
		src   string
		items bool
		told  bool
	}{
		{"control no peer sweep", "", "", false, false},
		{"pi idle peer sweep", "pi", "", true, false},
		{"pi idle peer told", "pi", "", true, true},
		{"codex idle peer no turn yet sweep", "codex", "codex_app_server", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
			ctx := t.Context()
			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			peer := "01a27901-rr5-peer"
			conn1 := time.Now().UTC().Add(-2 * time.Minute)
			pW := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, conn1, 70)
			rows := []proto.Session{pW}
			var qW proto.Session
			if tc.agent != "" {
				rr5LinkPeer(t, s, todoID, "box", peer, "Helper", "box/"+parentID, tc.agent, tc.src)
				qW = proto.Session{
					SessionID: peer, MachineID: "box", Agent: tc.agent, SourceKind: tc.src, Title: "Helper",
					Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
					Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: conn1, Rev: 5,
				}
				rows = append(rows, qW)
			}
			hub.setSessions("box", rows...)
			rr5NodeSessions(s, "box", rows...)
			waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
			})
			before := hub.judgeCalls.Load()

			// Hub restarts while the peer became idle and the parent finished round 2.
			s.Close()
			rr5BackdateLedger(t, database)
			now := time.Now().UTC()
			pAt := now.Add(2 * time.Second)
			hub.setItems(parentID, closedCodexItems(pAt, "rr5f-end", "Parent finished all criteria.")...)
			pD := rr5Codex(parentID, "box", "Codex parent", proto.StatusDone, proto.StateUnread, pAt, 71)
			rows = []proto.Session{pD}
			if tc.agent != "" {
				qD := qW
				qD.Status, qD.State, qD.UpdatedAt, qD.Rev = proto.StatusIdle, proto.StateIdle, now.Add(-30*time.Second), 6
				if tc.items {
					hub.setItems(peer,
						proto.Item{ID: "u-q", Role: "user", Kind: proto.KindText, Text: "Help with the tests", TS: now.Add(-40 * time.Second)},
						proto.Item{ID: "a-q", Role: "assistant", Kind: proto.KindText, Text: "Tests helped.", TS: now.Add(-35 * time.Second)},
					)
				} else {
					hub.setItems(peer)
				}
				rows = append(rows, qD)
			}
			hub.setSessions("box", rows...)
			hub.setConnectedAt("box", time.Now().UTC())
			s2 := rr5Restart(t, hub, database, true)
			rr5NodeSessions(s2, "box", rows...)
			if tc.told {
				s2.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
			}

			runCtx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() {
				defer close(done)
				s2.Run(runCtx)
			}()
			waitSettleUntil(t, "finished round judged once on sweep", 6*time.Second, func() bool {
				cur := readStaleTodo(t, s2, todoID)
				return hub.judgeCalls.Load()-before >= 1 && cur.Supervision.ResumedAt == nil && cur.Supervision.State == "pending_review"
			})
			cancel()
			<-done
			runSupervisionSweeps(t, s2, hub.settleIntegrationHub, 2)

			if delta := hub.judgeCalls.Load() - before; delta != 1 {
				t.Fatalf("%s: judged %d times, want exactly 1", tc.name, delta)
			}
			if res, err := runToolOn(t, s2, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "accepted", "note": "verified", "checks": acceptChecks(),
			}); err != nil {
				t.Fatalf("%s: accept failed: %v (%s)", tc.name, err, res)
			}
		})
	}
}

// N4-1 (R5-G): a rework round judged not_done (state "rework", resumed_at nil) followed by a late native abort
// notice after that closed turn_duration must never reopen resumed_at, emit an interrupted receipt, or block #10839 override accept.
func TestRR5ReworkJudgedNotDoneLateAbort(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	for _, restart := range []bool{false, true} {
		name := "same service"
		if restart {
			name = "after restart"
		}
		t.Run(name, func(t *testing.T) {
			s, hub, database, todoID, parentID := setupRRTaskWithDB(t, false)
			ctx := t.Context()
			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			if res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "rework", "note": "Please add edge-case coverage",
			}); err != nil {
				t.Fatalf("rework: %v (%s)", err, res)
			}
			s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
			waitSettleUntil(t, "rework round resumed", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
			})
			rr5SetJudge(hub, `{"verdict":"not_done","reason":"one note left"}`)
			before := hub.judgeCalls.Load()
			t2 := time.Now().UTC()
			closed := closedCodexItems(t2, "rw", "Added some coverage; one note left.")
			hub.setItems(parentID, closed...)
			row := rr5Codex(parentID, "box", "Codex parent", proto.StatusDone, proto.StateUnread, t2, 31)
			hub.setSessions("box", row)
			s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
			waitSettleUntil(t, "rework round judged not_done", 5*time.Second, func() bool {
				cur := readStaleTodo(t, s, todoID)
				return hub.judgeCalls.Load()-before >= 1 && cur.Supervision.ResumedAt == nil
			})
			_, i0 := rr4CountReceipts(t, database, todoID)
			svc := s
			if restart {
				s.Close()
				svc = rr5Restart(t, hub, database, false)
			}

			t3 := t2.Add(2 * time.Second)
			hub.setItems(parentID, append(append([]proto.Item(nil), closed...),
				proto.Item{ID: "n-late-rw", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: t3})...)
			row.UpdatedAt, row.Rev = t3, 32
			hub.setSessions("box", row)
			svc.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
			runSupervisionSweeps(t, svc, hub.settleIntegrationHub, 8)

			cur := readStaleTodo(t, svc, todoID)
			_, i1 := rr4CountReceipts(t, database, todoID)
			if cur.Supervision.ResumedAt != nil {
				t.Fatalf("late abort reopened judged (not_done) rework round: resumed_at=%v", *cur.Supervision.ResumedAt)
			}
			if i1 != i0 {
				t.Fatalf("late abort emitted %d new interrupted receipts on a judged rework round", i1-i0)
			}
			if delta := hub.judgeCalls.Load() - before; delta != 1 {
				t.Fatalf("judged %d times, want 1", delta)
			}
			if res, err := runToolOn(t, svc, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "accepted", "note": "Reviewed reply directly", "checks": acceptChecks(),
			}); err != nil {
				t.Fatalf("#10839 override accept after not_done refused: %v (%s)", err, res)
			}
			if after := readStaleTodo(t, svc, todoID); after.DoneAt == nil {
				t.Fatal("override accept did not close task")
			}
		})
	}
}

// N4-1 (R5-G1): round 1 judged not_done (state "", resumed_at nil) followed by a late native abort after
// that closed turn_duration must preserve the todo's check and emit no interrupted receipt.
func TestRR5Round1NotDoneLateAbort(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, false)
	ctx := t.Context()
	rr5SetJudge(hub, `{"verdict":"not_done","reason":"one criterion left"}`)
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	before := hub.judgeCalls.Load()
	t2 := time.Now().UTC()
	closed := closedCodexItems(t2, "r1", "Did most of it.")
	hub.setItems(parentID, closed...)
	row := rr5Codex(parentID, "box", "Codex parent", proto.StatusDone, proto.StateUnread, t2, 31)
	hub.setSessions("box", row)
	s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	waitSettleUntil(t, "round 1 judged and check recorded", 5*time.Second, func() bool {
		if hub.judgeCalls.Load()-before < 1 || rr5RawTodo(t, s, todoID)["check"] == nil {
			return false
		}
		var raw json.RawMessage
		if ok, err := database.Setting(ctx, "assistant.task_turns", &raw); err != nil || !ok {
			return false
		}
		var doc struct {
			Turns map[string]struct {
				Key    string          `json:"key"`
				Judged json.RawMessage `json:"judged"`
				Signal *struct {
					Told *time.Time `json:"told"`
				} `json:"signal"`
			} `json:"turns"`
		}
		if json.Unmarshal(raw, &doc) != nil {
			return false
		}
		entry, ok := doc.Turns[todoID]
		return ok && entry.Key == "r1" && len(entry.Judged) > 0 && string(entry.Judged) != "null" &&
			entry.Signal != nil && entry.Signal.Told != nil
	})
	mid := rr5RawTodo(t, s, todoID)
	_, i0 := rr4CountReceipts(t, database, todoID)

	t3 := t2.Add(2 * time.Second)
	hub.setItems(parentID, append(append([]proto.Item(nil), closed...),
		proto.Item{ID: "n-late-r1", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: t3})...)
	row.UpdatedAt, row.Rev = t3, 32
	hub.setSessions("box", row)
	// Run the sweep before calling TurnEnded so its 1ms settle timer cannot hold judging across
	// the single immediate startup superviseWatch pass (superviseTick is 30s).
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(runCtx)
	}()
	// Wait until recoverTurn's goroutine has finished processing "n-late-r1" in Postgres:
	// either recorded as "before" via turnSeen (fixed) or receipted as "interrupted" (buggy).
	waitSettleUntil(t, "sweep finished processing late abort notice", 5*time.Second, func() bool {
		var raw json.RawMessage
		if ok, err := database.Setting(ctx, "assistant.task_turns", &raw); err != nil || !ok {
			return false
		}
		var doc struct {
			Turns map[string]struct {
				Key     string `json:"key"`
				State   string `json:"state"`
				Receipt bool   `json:"receipt"`
			} `json:"turns"`
		}
		if json.Unmarshal(raw, &doc) != nil {
			return false
		}
		entry, ok := doc.Turns[todoID]
		return ok && entry.Key == "n-late-r1" && (entry.State == "before" || entry.Receipt)
	})
	cancel()
	<-done

	readsBefore := hub.itemReads.Load()
	s2 := rr5Restart(t, hub, database, false)
	s2.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	waitSettleUntil(t, "told late abort notice read after restart", 3*time.Second, func() bool {
		return hub.itemReads.Load() > readsBefore
	})
	s2.Close()

	after := rr5RawTodo(t, s2, todoID)
	_, i1 := rr4CountReceipts(t, database, todoID)
	if i1 != i0 {
		t.Fatalf("late abort after judged round 1 emitted %d new interrupted receipts", i1-i0)
	}
	if mid["check"] == nil || after["check"] == nil {
		t.Fatalf("late abort removed round 1 check: before=%v after=%v", mid["check"], after["check"])
	}
	if delta := hub.judgeCalls.Load() - before; delta != 1 {
		t.Fatalf("judged %d times, want 1", delta)
	}
}

// R5-A: a late native abort arrives during pending_review, then the owner sends rework (before the rework turn starts);
// the stale abort must never be taken as the rework round's end, and the real rework round is judged once.
func TestRR5AbortDuringReviewThenRework(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	for _, restart := range []bool{false, true} {
		name := "same service"
		if restart {
			name = "restart after rework"
		}
		t.Run(name, func(t *testing.T) {
			s, hub, database, todoID, parentID := setupRRTaskWithDB(t, false)
			ctx := t.Context()
			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
			waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
			})
			before := hub.judgeCalls.Load()
			t2 := time.Now().UTC()
			closed := closedCodexItems(t2, "r2", "Round 2 all criteria done.")
			hub.setItems(parentID, closed...)
			row := rr5Codex(parentID, "box", "Codex parent", proto.StatusDone, proto.StateUnread, t2, 31)
			hub.setSessions("box", row)
			s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
			waitSettleUntil(t, "round 2 judged", 5*time.Second, func() bool {
				cur := readStaleTodo(t, s, todoID)
				return cur.Supervision.State == "pending_review" && cur.Supervision.ResumedAt == nil && hub.judgeCalls.Load()-before >= 1
			})
			_, i0 := rr4CountReceipts(t, database, todoID)

			// Late abort during review.
			t3 := t2.Add(2 * time.Second)
			hub.setItems(parentID, append(append([]proto.Item(nil), closed...),
				proto.Item{ID: "n-late-rv", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: t3})...)
			row.UpdatedAt, row.Rev = t3, 32
			hub.setSessions("box", row)
			s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
			runSupervisionSweeps(t, s, hub.settleIntegrationHub, 6)
			duringReview := readStaleTodo(t, s, todoID)
			_, iReview := rr4CountReceipts(t, database, todoID)
			if duringReview.Supervision.State != "pending_review" || duringReview.Supervision.ResumedAt != nil || iReview != i0 {
				t.Fatalf("late abort during review mutated task: state=%q resumed=%v interrupted %d->%d",
					duringReview.Supervision.State, duringReview.Supervision.ResumedAt != nil, i0, iReview)
			}

			// Owner sends rework; stale abort must not close rework before the rework turn runs.
			if res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "rework", "note": "Please add edge-case coverage",
			}); err != nil {
				t.Fatalf("rework: %v (%s)", err, res)
			}
			svc := s
			if restart {
				s.Close()
				svc = rr5Restart(t, hub, database, false)
			}
			runSupervisionSweeps(t, svc, hub.settleIntegrationHub, 2)
			if _, iRework := rr4CountReceipts(t, database, todoID); iRework != i0 {
				t.Fatalf("stale abort taken as rework round end before it ran: interrupted %d->%d", i0, iRework)
			}

			// Real rework turn runs and closes cleanly. Its start is heard before its items reach the transcript, so a
			// look then still finds the review-time abort last: that abort is not the heard turn's end.
			svc.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
			runSupervisionSweeps(t, svc, hub.settleIntegrationHub, 2)
			if _, iStarted := rr4CountReceipts(t, database, todoID); iStarted != i0 {
				t.Fatalf("stale abort taken as the heard rework turn's end: interrupted %d->%d", i0, iStarted)
			}
			t4 := time.Now().UTC().Add(3 * time.Second)
			hub.setItems(parentID, closedCodexItems(t4, "r3", "Rework done; edge cases covered.")...)
			row.UpdatedAt, row.Rev, row.Status = t4, 40, proto.StatusDone
			hub.setSessions("box", row)
			svc.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
			waitSettleUntil(t, "rework round judged", 6*time.Second, func() bool {
				cur := readStaleTodo(t, svc, todoID)
				return cur.Supervision.State == "pending_review" && cur.Supervision.ResumedAt == nil && hub.judgeCalls.Load()-before >= 2
			})
			runSupervisionSweeps(t, svc, hub.settleIntegrationHub, 2)

			if delta := hub.judgeCalls.Load() - before; delta != 2 {
				t.Fatalf("judged %d times across round 2 + rework, want 2", delta)
			}
		})
	}
}

// R5-C: three live Codex agents (parent + two spawned children); reconnect with middle or oldest child open
// must not settle until every open peer closes, then judges once.
func TestRR5ThreeAgentsMiddlePeerOpen(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	for _, openWho := range []string{"middle child", "oldest child newest parent"} {
		t.Run(openWho, func(t *testing.T) {
			s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
			ctx := t.Context()
			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			rr5BackdateLedger(t, database)
			c1, c2 := "01a27901-rr5-c1", "01a27901-rr5-c2"
			linkSpawnedChild(t, s, todoID, "box", c1, "Child one", "box/"+parentID)
			linkSpawnedChild(t, s, todoID, "box", c2, "Child two", "box/"+parentID)
			conn1 := time.Now().UTC().Add(-2 * time.Minute)
			hub.setConnectedAt("box", conn1)
			pW := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, conn1, 70)
			c1W := rr5Codex(c1, "box", "Child one", proto.StatusWorking, proto.StateWorking, conn1, 20)
			c2W := rr5Codex(c2, "box", "Child two", proto.StatusWorking, proto.StateWorking, conn1, 30)
			hub.setSessions("box", pW, c1W, c2W)
			rr5NodeSessions(s, "box", pW, c1W, c2W)
			waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
			})
			before := hub.judgeCalls.Load()

			conn2 := time.Now().UTC()
			hub.setConnectedAt("box", conn2)
			pAt, c1At, c2At := conn2.Add(500*time.Millisecond), conn2.Add(time.Second), conn2.Add(2*time.Second)
			if openWho == "oldest child newest parent" {
				pAt, c1At, c2At = conn2.Add(2*time.Second), conn2.Add(500*time.Millisecond), conn2.Add(time.Second)
			}
			hub.setItems(parentID, closedCodexItems(pAt, "rr5-p", "Parent finished.")...)
			hub.setItems(c1, openCodexItems(c1At, "Child one still working")...)
			hub.setItems(c2, closedCodexItems(c2At, "rr5-c2", "Child two finished.")...)
			pD := rr5Codex(parentID, "box", "Codex parent", proto.StatusDone, proto.StateUnread, pAt, 71)
			c1D := rr5Codex(c1, "box", "Child one", proto.StatusDone, proto.StateIdle, c1At, 21)
			c2D := rr5Codex(c2, "box", "Child two", proto.StatusDone, proto.StateIdle, c2At, 31)
			hub.setSessions("box", pD, c1D, c2D)
			rr5NodeSessions(s, "box", pD, c1D, c2D)

			runSupervisionSweeps(t, s, hub.settleIntegrationHub, 2)
			if delta := hub.judgeCalls.Load() - before; delta != 0 {
				t.Fatalf("%s: judged %d times while a peer turn was open", openWho, delta)
			}

			// Close the open peer; task must settle and judge once.
			t3 := time.Now().UTC().Add(3 * time.Second)
			hub.setItems(c1, closedCodexItems(t3, "rr5-open-end", "Child one finished.")...)
			c1D.UpdatedAt, c1D.Rev = t3, 22
			hub.setSessions("box", pD, c1D, c2D)
			s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: c1})
			waitSettleUntil(t, "settled once after open peer closed", 6*time.Second, func() bool {
				cur := readStaleTodo(t, s, todoID)
				return hub.judgeCalls.Load()-before >= 1 && cur.Supervision.ResumedAt == nil && cur.Supervision.State == "pending_review"
			})
			runSupervisionSweeps(t, s, hub.settleIntegrationHub, 2)

			if delta := hub.judgeCalls.Load() - before; delta != 1 {
				t.Fatalf("%s: judged %d times after every peer closed, want 1", openWho, delta)
			}
		})
	}
}

// R5-D: peer on unreachable machine box2 blocks settle until box2 returns and peer's transcript closes.
func TestRR5PeerOnUnreachableMachine(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	for _, childOpen := range []bool{false, true} {
		name := "child closed"
		if childOpen {
			name = "child open then closes"
		}
		t.Run(name, func(t *testing.T) {
			s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
			ctx := t.Context()
			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			child := "01a27901-rr5-box2"
			linkSpawnedChild(t, s, todoID, "box2", child, "Remote child", "box/"+parentID)
			conn1 := time.Now().UTC().Add(-2 * time.Minute)
			pW := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, conn1, 70)
			cW := rr5Codex(child, "box2", "Remote child", proto.StatusWorking, proto.StateWorking, conn1, 20)
			hub.setSessions("box", pW)
			hub.setSessions("box2", cW)
			rr5NodeSessions(s, "box", pW)
			rr5NodeSessions(s, "box2", cW)
			waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
			})
			before := hub.judgeCalls.Load()
			s.Close()
			rr5BackdateLedger(t, database)

			now := time.Now().UTC()
			cAt, pAt := now.Add(time.Second), now.Add(2*time.Second)
			if childOpen {
				hub.setItems(child, openCodexItems(cAt, "Remote child still working")...)
			} else {
				hub.setItems(child, closedCodexItems(cAt, "rr5-box2-end", "Remote child finished.")...)
			}
			hub.setItems(parentID, closedCodexItems(pAt, "rr5-p-end", "Parent finished all criteria.")...)
			pD := rr5Codex(parentID, "box", "Codex parent", proto.StatusDone, proto.StateUnread, pAt, 71)
			cD := rr5Codex(child, "box2", "Remote child", proto.StatusDone, proto.StateIdle, cAt, 21)
			hub.setSessions("box", pD)
			hub.setSessions("box2", cD)
			hub.setRetainedOffline("box2", true)
			hub.setConnectedAt("box", time.Now().UTC())
			s2 := rr5Restart(t, hub, database, true)
			rr5NodeSessions(s2, "box", pD)

			// Phase 1: box2 unreachable; run startup sweep and confirm 0 judgments and clear accept refusal.
			runSupervisionSweeps(t, s2, hub.settleIntegrationHub, 2)
			if delta := hub.judgeCalls.Load() - before; delta != 0 {
				t.Fatalf("%s: judged %d times while box2 unreachable", name, delta)
			}
			if _, err := runToolOn(t, s2, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "accepted", "note": "check", "checks": acceptChecks(),
			}); err == nil || !strings.Contains(err.Error(), "box2") || !strings.Contains(err.Error(), "machine unreachable") {
				t.Fatalf("%s: accept refusal should name unreachable box2, got %v", name, err)
			}

			// Phase 2: stop s2 before box2 returns on a new connection so it cannot race s3.
			s2.Close()
			hub.setRetainedOffline("box2", false)
			hub.setConnectedAt("box2", time.Now().UTC())
			s3 := rr5Restart(t, hub, database, true)
			rr5NodeSessions(s3, "box", pD)
			rr5NodeSessions(s3, "box2", cD)
			if childOpen {
				runSupervisionSweeps(t, s3, hub.settleIntegrationHub, 2)
				if delta := hub.judgeCalls.Load() - before; delta != 0 {
					t.Fatalf("%s: judged %d times while returned child was still open", name, delta)
				}
				t5 := time.Now().UTC().Add(3 * time.Second)
				hub.setItems(child, closedCodexItems(t5, "rr5-box2-late", "Remote child finished.")...)
				cD.UpdatedAt, cD.Rev = t5, 22
				hub.setSessions("box2", cD)
				s3.TurnEnded(ctx, assistant.SessionRef{MachineID: "box2", SessionID: child})
			}
			runCtx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() {
				defer close(done)
				s3.Run(runCtx)
			}()
			waitSettleUntil(t, "judged once after remote peer closed", 6*time.Second, func() bool {
				cur := readStaleTodo(t, s3, todoID)
				return hub.judgeCalls.Load()-before >= 1 && cur.Supervision.ResumedAt == nil && cur.Supervision.State == "pending_review"
			})
			cancel()
			<-done

			if delta := hub.judgeCalls.Load() - before; delta != 1 {
				t.Fatalf("%s: judged %d times after everything closed, want 1", name, delta)
			}
		})
	}
}

// R5-E: after round 2 is judged, two restarts with duplicate TurnEnded replays plus a sweep-only restart
// seeing a late native abort must keep exactly 1 judgment, 0 new receipts, pending_review, and allow accept.
func TestRR5DuplicateTurnEndedAfterRestart(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	for _, fleet := range []bool{false, true} {
		name := "no fleet"
		if fleet {
			name = "fleet"
		}
		t.Run(name, func(t *testing.T) {
			s, hub, database, todoID, parentID := setupRRTaskWithDB(t, fleet)
			ctx := t.Context()
			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
			waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
			})
			before := hub.judgeCalls.Load()
			t2 := time.Now().UTC()
			closed := closedCodexItems(t2, "r2", "Round 2 all criteria done.")
			hub.setItems(parentID, closed...)
			row := rr5Codex(parentID, "box", "Codex parent", proto.StatusDone, proto.StateUnread, t2, 31)
			hub.setSessions("box", row)
			s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
			waitSettleUntil(t, "round 2 judged", 5*time.Second, func() bool {
				cur := readStaleTodo(t, s, todoID)
				return cur.Supervision.State == "pending_review" && cur.Supervision.ResumedAt == nil && hub.judgeCalls.Load()-before >= 1
			})
			d0, i0 := rr4CountReceipts(t, database, todoID)
			s.Close()

			for range 2 {
				svc := rr5Restart(t, hub, database, fleet)
				hub.setConnectedAt("box", time.Now().UTC())
				rr5NodeSessions(svc, "box", row)
				svc.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
				svc.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
				runSupervisionSweeps(t, svc, hub.settleIntegrationHub, 6)
				svc.Close()
			}

			t3 := t2.Add(2 * time.Second)
			hub.setItems(parentID, append(append([]proto.Item(nil), closed...),
				proto.Item{ID: "n-late-dup", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: t3})...)
			row.UpdatedAt, row.Rev = t3, 32
			hub.setSessions("box", row)
			svc := rr5Restart(t, hub, database, fleet)
			runSupervisionSweeps(t, svc, hub.settleIntegrationHub, 6)

			cur := readStaleTodo(t, svc, todoID)
			d1, i1 := rr4CountReceipts(t, database, todoID)
			if delta := hub.judgeCalls.Load() - before; delta != 1 {
				t.Fatalf("%s: judged %d times, want 1", name, delta)
			}
			if d1 != d0 || i1 != i0 {
				t.Fatalf("%s: new receipts after restart replays: done %d->%d interrupted %d->%d", name, d0, d1, i0, i1)
			}
			if cur.Supervision.State != "pending_review" || cur.Supervision.ResumedAt != nil {
				t.Fatalf("%s: state=%q resumed_set=%v after replays", name, cur.Supervision.State, cur.Supervision.ResumedAt != nil)
			}
			if res, err := runToolOn(t, svc, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "accepted", "note": "verified", "checks": acceptChecks(),
			}); err != nil {
				t.Fatalf("%s: accept refused after replays: %v (%s)", name, err, res)
			}
		})
	}
}

// nit 1 (R5-H): a user's own native Esc in Claude Code must not blame the model service in either
// the interrupted receipt or the supervision message delivered to the supervising conversation.
func TestRR5NativeAbortNoticeWording(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	s, hub, database, todoID, parentID := setupRRTaskWithDB(t, false)
	ctx := t.Context()
	now := time.Now().UTC()
	hub.setItems(parentID,
		proto.Item{ID: "u1", Kind: proto.KindText, Role: "user", Text: "Fix login crash", TS: now.Add(-3 * time.Second)},
		proto.Item{ID: "a1", Kind: proto.KindText, Role: "assistant", Text: "Halfway through fix", TS: now.Add(-2 * time.Second)},
		proto.Item{ID: "n1", Kind: proto.KindNotice, Role: "system", Text: transcript.InterruptedNotice, TS: now.Add(-time.Second)},
	)
	hub.resumeFakeHub.mu.Lock()
	hub.resumeFakeHub.sends = nil
	hub.resumeFakeHub.mu.Unlock()
	hub.setSessions("box", proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "claude", Title: "Worker",
		Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app", UpdatedAt: time.Now().UTC(), Rev: 20,
	})
	s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
	hub.setSessions("box", proto.Session{
		SessionID: parentID, MachineID: "box", Agent: "claude", Title: "Worker",
		Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app", UpdatedAt: time.Now().UTC(), Rev: 21,
	})
	s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})

	waitSettleUntil(t, "interrupted receipt written", 3*time.Second, func() bool {
		for _, rb := range readTodoReceipts(t, database, todoID) {
			if rb.State == "interrupted" && rb.Cause == "user_stopped" {
				return true
			}
		}
		return false
	})
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(runCtx)
	}()
	waitSettleUntil(t, "supervision notice delivered", 5*time.Second, func() bool {
		return mainSendsCount(hub) > 0
	})
	cancel()
	<-done

	var texts []string
	hub.resumeFakeHub.mu.Lock()
	for _, m := range hub.resumeFakeHub.sends {
		b, _ := json.Marshal(m)
		texts = append(texts, string(b))
	}
	hub.resumeFakeHub.mu.Unlock()
	if len(texts) == 0 {
		t.Fatal("expected supervision notice to be sent for native abort")
	}
	sawUserStopped := false
	for _, x := range texts {
		if strings.Contains(x, "stopped in the agent") {
			sawUserStopped = true
		}
		for _, phrase := range []string{"被模型服务出错打断了", "模型服务回的错", "model service cut its turn off", "model service error"} {
			if strings.Contains(x, phrase) {
				t.Fatalf("supervisor message blamed model service (%q) for user's own Esc:\n%s", phrase, x)
			}
		}
	}
	if !sawUserStopped {
		t.Fatalf("expected supervisor message to say stopped in the agent, got:\n%v", texts)
	}
}
