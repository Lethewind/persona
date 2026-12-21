//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hooks"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestOfflineCodexAssistantRestartDiscoveryAndRecovery(t *testing.T) {
	const id = "019a0000-2000-7000-8000-333333333302"
	for _, first := range []string{"list", "recover"} {
		t.Run(first, func(t *testing.T) {
			n := remoteAssistantTestNode(t)
			cwd := filepath.Join(n.dir, "tracks", "research")
			path := writeOfflineAssistantHeader(t, n.home, id, cwd, nil)
			st := sessionState{Launcher: "codex", Tasks: []string{"watch CI"}, AppMode: "plan",
				SegmentOperation: "segment-receipt", SegmentInputs: []string{"client-input"}, OriginKnown: true}
			saved, err := json.Marshal(map[string]sessionState{id: st})
			if err != nil {
				t.Fatal(err)
			}
			var loaded map[string]sessionState
			if err := json.Unmarshal(saved, &loaded); err != nil {
				t.Fatal(err)
			}
			n.state.merge(loaded)
			if first == "list" {
				count := 0
				for _, row := range n.sessionList(context.Background(), false) {
					if row.SessionID == id {
						count++
						if row.Cwd != cwd || row.Status != proto.StatusOffline {
							t.Fatalf("offline row = %+v", row)
						}
					}
				}
				if count != 1 {
					t.Fatalf("assistant rows = %d, want 1", count)
				}
			} else {
				old := time.Now().Add(-2 * offlineWindow)
				if err := os.Chtimes(path, old, old); err != nil {
					t.Fatal(err)
				}
			}
			told := 0
			n.recoverAssistantTasks(func(gotID, text string) error {
				told++
				if row, _ := n.state.get(gotID); gotID != id || row.Cwd != cwd || !strings.Contains(text, "watch CI") {
					t.Fatalf("lost task routed to %s with state %+v and text %q", gotID, row, text)
				}
				return errors.New("keep the task receipt for retry")
			})
			got, _ := n.state.get(id)
			if told != 1 || got.Cwd != cwd || !slices.Equal(got.Tasks, st.Tasks) || got.AppMode != st.AppMode ||
				got.SegmentOperation != st.SegmentOperation || !slices.Equal(got.SegmentInputs, st.SegmentInputs) {
				t.Fatalf("lost-task attempts = %d, state = %+v", told, got)
			}
		})
	}
}

func TestRecoverAssistantTasksAfterConfigReady(t *testing.T) {
	const id = "019a0000-2000-7000-8000-333333333313"
	n := remoteTestNode(t)
	n.sessionConfigReady, n.assistantConfigReady = make(chan struct{}), make(chan struct{})
	n.sessionListingPending.Store(true)
	cwd := identity.HealthDir(n.home)
	writeOfflineAssistantHeader(t, n.home, id, cwd, nil)
	n.state.put(id, sessionState{Launcher: "codex", Tasks: []string{"watch CI"}})
	if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box", "manager_id": "assistant"}); err != nil {
		t.Fatal(err)
	}
	told := 0
	ctx, cancel := context.WithTimeout(t.Context(), configWait/2)
	defer cancel()
	n.recoverAssistantTasksAfterConfig(ctx, func(gotID, text string) error {
		told++
		if gotID != id || !strings.Contains(text, "watch CI") {
			t.Errorf("sent to %s with %q", gotID, text)
		}
		return nil
	})
	if st, _ := n.state.get(id); told != 1 || st.Cwd != cwd || len(st.Tasks) != 0 {
		t.Fatalf("told %d times, state = %+v", told, st)
	}
}

func TestRecoverAssistantTasksAfterConfigTimeoutThenLate(t *testing.T) {
	const deferred = "019a0000-2000-7000-8000-333333333314"
	const early = "019a0000-2000-7000-8000-333333333315"
	n := remoteTestNode(t)
	n.sessionConfigReady, n.assistantConfigReady = make(chan struct{}), make(chan struct{})
	n.sessionListingPending.Store(true)
	cwd := identity.HealthDir(n.home)
	writeOfflineAssistantHeader(t, n.home, deferred, cwd, nil)
	n.state.put(deferred, sessionState{Launcher: "codex", Tasks: []string{"watch CI"}})
	n.state.put(early, sessionState{Launcher: "claude", Cwd: identity.AssistantDir(n.home), Tasks: []string{"early task"}})
	attempted := make(chan string, 4)
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		defer close(done)
		n.recoverAssistantTasksAfterConfig(ctx, func(id, _ string) error {
			attempted <- id
			if id == early {
				return errors.New("delivery unconfirmed")
			}
			return nil
		})
	}()
	select {
	case id := <-attempted:
		if id != early {
			t.Fatalf("before full configuration attempted %s, want %s", id, early)
		}
	case <-time.After(configWait + 5*time.Second):
		t.Fatal("the timeout did not trigger a recovery scan")
	}
	n.sessionConfigReceived()
	if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box", "manager_id": "assistant"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("late configuration did not finish recovery")
	}
	close(attempted)
	var ids []string
	for id := range attempted {
		ids = append(ids, id)
	}
	if !slices.Equal(ids, []string{deferred}) {
		t.Fatalf("late attempts = %v, want only %s", ids, deferred)
	}
	if st, _ := n.state.get(deferred); st.Cwd != cwd || len(st.Tasks) != 0 {
		t.Fatalf("deferred state = %+v", st)
	}
	if st, _ := n.state.get(early); len(st.Tasks) != 1 {
		t.Fatalf("attempt with unconfirmed delivery was lost: %+v", st)
	}
}

func TestRecoverAssistantTasksAfterConfigCanceled(t *testing.T) {
	n := assistantNode(t)
	n.assistantConfigReady = make(chan struct{})
	n.state.put(testThread, sessionState{Cwd: "/home/u/.persona/assistant", Tasks: []string{"would be sent"}})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.recoverAssistantTasksAfterConfig(ctx, func(id, _ string) error {
			t.Errorf("canceled recovery attempted %s", id)
			return nil
		})
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(configWait / 2):
		t.Fatal("recovery kept waiting for configuration after cancellation")
	}
}

// claude -p reports its running background tasks and monitors (background_tasks_changed); the process waiting on
// them must outlive the idle timeout, and the list goes into the session state for after a restart.
func TestAssistantWithBackgroundTasksIsNotReaped(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	n.state.put(id, sessionState{Launcher: "claude", Cwd: "/home/u/.persona/assistant"})
	p := &assistantProc{id: id}
	stream := func(lines ...string) { n.readAssistant(p, strings.NewReader(strings.Join(lines, "\n")+"\n")) }

	stream(`{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"b1","task_type":"local_bash","description":"Sleep 23 minutes"}]}`,
		`{"type":"result","subtype":"success"}`)
	if st, _ := n.state.get(id); len(st.Tasks) != 1 || st.Tasks[0] != "Sleep 23 minutes" {
		t.Fatalf("remembered tasks %v", st.Tasks)
	}
	later := time.Now().Add(assistantIdleTimeout + time.Minute)
	p.mu.Lock()
	reap := p.reapable(later)
	forgotten := p.reapable(time.Now().Add(assistantTaskMaxIdle + time.Minute))
	p.mu.Unlock()
	if reap {
		t.Fatal("an idle process with a background task running was reaped")
	}
	if !forgotten {
		t.Fatal("a process idle past assistantTaskMaxIdle should go even with tasks")
	}

	stream(`{"type":"system","subtype":"background_tasks_changed","tasks":[]}`)
	p.mu.Lock()
	reap = p.reapable(time.Now().Add(assistantIdleTimeout + time.Minute))
	p.mu.Unlock()
	if !reap {
		t.Fatal("with its tasks done the process is reaped after the idle timeout again")
	}
	if st, _ := n.state.get(id); len(st.Tasks) != 0 {
		t.Fatalf("finished tasks still remembered: %v", st.Tasks)
	}
}

func TestAssistantTaskStateKeepsCodexVisibleAfterRestart(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	n := assistantNode(t)
	next := remoteTestNode(t)
	cwd := identity.AssistantDir(next.home)
	start := time.Now().UTC().Truncate(time.Second)
	legacy := sessionState{Cwd: cwd, Launcher: "codex", StartedAt: start}
	hub := map[string]sessionState{id: legacy}
	tasksHub(t, n, hub)

	n.state.put(id, sessionState{Pane: "pane-1"})
	n.state.merge(map[string]sessionState{id: legacy})
	n.state.put(id, sessionState{})
	tasks := []string{"watch a build"}
	n.rememberTasks(id, tasks)
	saved, err := json.Marshal(hub)
	if err != nil {
		t.Fatal(err)
	}
	var loaded map[string]sessionState
	if err := json.Unmarshal(saved, &loaded); err != nil {
		t.Fatal(err)
	}
	next.state.merge(loaded)
	row := loaded[id]
	if row.Cwd != cwd || row.Launcher != "codex" || !row.StartedAt.Equal(start) ||
		row.Pane != "" || !slices.Equal(row.Tasks, tasks) {
		t.Fatalf("reloaded assistant state: %+v", row)
	}

	dir := filepath.Join(next.codexHome(), "sessions", "2026", "11", "09")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(dir, "rollout-2026-11-09T01-00-00-"+id+".jsonl")
	if err := os.WriteFile(rollout, []byte(`{"type":"session_meta","payload":{"originator":"codex_sdk_ts"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows := next.codexAssistantsAtRest(nil)
	if len(rows) != 1 || rows[0].SessionID != id || rows[0].Cwd != cwd || rows[0].Status != proto.StatusOffline ||
		!next.isAssistantSession(id) {
		t.Fatalf("restarted node did not recognize the resting assistant: %+v", rows)
	}
}

func TestRememberTasksFillsMissingLaunchMetadataFromProcess(t *testing.T) {
	n := assistantNode(t)
	const id = "conv-1"
	cwd := identity.AssistantDir(n.home)
	n.processes.Register(id, "", &assistantProc{cwd: cwd, launcher: "codex"})
	tasks := []string{"watch a build"}
	n.state.put(id, sessionState{Tasks: tasks})
	hub := map[string]sessionState{}
	tasksHub(t, n, hub)

	n.rememberTasks(id, tasks)
	if row := hub[id]; row.Cwd != cwd || row.Launcher != "codex" || !slices.Equal(row.Tasks, tasks) {
		t.Fatalf("task sync did not restore missing launch metadata: %+v", row)
	}
}

// After a restart, a conversation whose tasks died gets told once; herdr sessions and running ones are left alone.
func TestRecoverAssistantTasksAfterRestart(t *testing.T) {
	n := assistantNode(t)
	const lost, alive, herdrOne = "11111111-2222-3333-4444-000000000001", "11111111-2222-3333-4444-000000000002", "11111111-2222-3333-4444-000000000003"
	cwd := identity.AssistantDir(n.home)
	n.state.put(lost, sessionState{Cwd: cwd, Tasks: []string{"tail the deploy log", "Sleep 23 minutes"}})
	n.state.put(alive, sessionState{Cwd: cwd, Tasks: []string{"still mine"}})
	n.state.put(herdrOne, sessionState{Cwd: filepath.Join(n.home, "src"), Tasks: []string{"not an assistant"}})
	n.processes.Register(alive, "", &assistantProc{id: alive})
	sent := map[string]string{}
	n.recoverAssistantTasks(func(id, text string) error { sent[id] = text; return nil })
	if len(sent) != 1 || !strings.Contains(sent[lost], "tail the deploy log") || !strings.Contains(sent[lost], "Sleep 23 minutes") {
		t.Fatalf("sent %v", sent)
	}
	if st, _ := n.state.get(lost); len(st.Tasks) != 0 {
		t.Fatal("the lost tasks should be forgotten once told")
	}
	n.recoverAssistantTasks(func(id, text string) error { t.Fatalf("told %s twice", id); return nil })
}

func TestCodexTaskSyncCannotReviveCleanedTasks(t *testing.T) {
	for _, name := range []string{"late list", "late error", "while clean pending"} {
		t.Run(name, func(t *testing.T) {
			n := assistantNode(t)
			p, conn, _, hub := installCodexTaskFixture(t, n)
			requests := captureCodexTaskRequests(conn)
			syncDone := conn.requestTaskSync()
			list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			cleaned := make(chan error, 1)
			go func() { cleaned <- conn.cleanBackgroundTerminals(t.Context()) }()
			clean := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/clean")
			if name == "while clean pending" {
				conn.receive(codexMessage{ID: list.ID, Result: json.RawMessage(`{"data":[]}`)})
				awaitCodexTaskSync(t, syncDone)
				assertCodexTaskInventory(t, n, p, hub, []string{"watch CI"}, false, 1)

				syncDone = conn.requestTaskSync()
				duringClean := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
				conn.receive(codexMessage{ID: duringClean.ID, Result: json.RawMessage(`{"data":[]}`)})
				awaitCodexTaskSync(t, syncDone)
				assertCodexTaskInventory(t, n, p, hub, []string{"watch CI"}, false, 1)
			}
			conn.receive(codexMessage{ID: clean.ID, Result: json.RawMessage(`{}`)})
			if err := <-cleaned; err != nil {
				t.Fatal(err)
			}
			assertCodexTaskInventory(t, n, p, hub, []string{"watch CI"}, false, 2)
			if name != "while clean pending" {
				reply := codexMessage{ID: list.ID, Result: json.RawMessage(`{"data":[{"command":"stale inventory"}]}`)}
				if name == "late error" {
					reply.Error = &codexError{Code: -32000, Message: "old inventory request failed"}
				}
				conn.receive(reply)
				awaitCodexTaskSync(t, syncDone)
				assertCodexTaskInventory(t, n, p, hub, []string{"watch CI"}, false, 2)
			}

			syncDone = conn.requestTaskSync()
			list = nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			conn.receive(codexMessage{ID: list.ID, Result: json.RawMessage(`{"data":[]}`)})
			awaitCodexTaskSync(t, syncDone)
			assertCodexTaskInventory(t, n, p, hub, nil, true, 3)
		})
	}
}

func TestCodexStopCannotReviveForgottenTasks(t *testing.T) {
	n := assistantNode(t)
	p, conn, _, hub := installCodexTaskFixture(t, n)
	requests := captureCodexTaskRequests(conn)
	syncDone := conn.requestTaskSync()
	list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
	stopped := make(chan error, 1)
	go func() { stopped <- n.assistantInterrupt(p.id) }()
	clean := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/clean")
	conn.receive(codexMessage{ID: clean.ID, Result: json.RawMessage(`{}`)})
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	conn.receive(codexMessage{ID: list.ID, Result: json.RawMessage(`{"data":[{"command":"stale inventory"}]}`)})
	awaitCodexTaskSync(t, syncDone)
	assertCodexTaskInventory(t, n, p, hub, nil, false, 3)
}

func TestCodexSyncTasksReportsObservedNonemptyInventory(t *testing.T) {
	n := assistantNode(t)
	p, conn, _, hub := installCodexTaskFixture(t, n)
	requests := captureCodexTaskRequests(conn)
	synced := make(chan bool, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	go func() { synced <- conn.syncTasks(ctx) }()
	list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
	conn.receive(codexMessage{ID: list.ID, Result: json.RawMessage(`{"data":[{"command":"watch another run"}]}`)})
	if !<-synced {
		t.Fatal("syncTasks rejected a fresh nonempty inventory")
	}
	p.mu.Lock()
	worker := p.tasksSyncDone
	p.mu.Unlock()
	if worker != nil {
		t.Fatal("syncTasks returned with a worker still in flight")
	}
	assertCodexTaskInventory(t, n, p, hub, []string{"后台命令：watch another run"}, true, 1)
}

func TestCodexTaskSyncFollowsKeeperOwner(t *testing.T) {
	for _, timing := range []string{"during handover gap", "after adoption"} {
		t.Run(timing, func(t *testing.T) {
			first, next := assistantNode(t), assistantNode(t)
			first.keeperState = newAssistantKeeper()
			next.keeperState = first.keeper()

			p, conn, _, firstHub := installCodexTaskFixture(t, first)
			nextHub := map[string]sessionState{}
			tasksHub(t, next, nextHub)
			next.state.put(p.id, firstHub[p.id])
			requests := captureCodexTaskRequests(conn)
			done := conn.requestTaskSync()
			list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			reply := codexMessage{ID: list.ID, Result: json.RawMessage(`{"data":[{"command":"new CI command"}]}`)}
			want := []string{"后台命令：new CI command"}

			first.handOverAssistants()
			gap := timing == "during handover gap"
			if gap {
				conn.receive(reply)
				awaitCodexTaskSync(t, done)
				tasks, revision, err := p.observedUpdateTasks()
				if err != nil || revision != 1 || !slices.Equal(tasks, want) {
					t.Fatalf("keeper did not accept the list: %v at revision %d (%v)", tasks, revision, err)
				}
			}
			adopted := next.keeper().adopt(next)
			if len(adopted) != 1 || adopted[0] != p {
				t.Fatalf("keeper adopted %v, want the original process", adopted)
			}
			next.resumeAssistants(adopted)
			if !gap {
				conn.receive(reply)
			}
			refresh := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			revision := uint64(2)
			if gap {
				assertCodexTaskInventory(t, next, p, nextHub, want, true, 1)
			}
			p.mu.Lock()
			done = p.tasksSyncDone
			p.mu.Unlock()
			if gap {
				conn.receive(codexMessage{ID: refresh.ID, Error: &codexError{Code: -32000, Message: "inventory unavailable after adoption"}})
			} else {
				reply.ID = refresh.ID
				conn.receive(reply)
			}
			awaitCodexTaskSync(t, done)
			assertCodexTaskInventory(t, next, p, nextHub, want, !gap, revision)
			if !slices.Equal(firstHub[p.id].Tasks, []string{"watch CI"}) {
				t.Fatalf("task reply wrote to the old owner: %v", firstHub[p.id].Tasks)
			}
			if gap {
				restarted := assistantNode(t)
				restarted.home = first.home
				restarted.state.merge(nextHub)
				var recovered []string
				restarted.recoverAssistantTasks(func(id, text string) error {
					if id != p.id {
						t.Fatalf("unexpected recovered session %s", id)
					}
					recovered = append(recovered, text)
					return nil
				})
				if len(recovered) != 1 || !strings.Contains(recovered[0], want[0]) {
					t.Fatalf("restart did not report the last observed task: %v", recovered)
				}
			}
		})
	}
}

func TestCodexFailedStopFollowsExactKeeperProcess(t *testing.T) {
	for _, timing := range []string{"kept", "adopted", "replaced after adoption"} {
		t.Run(timing, func(t *testing.T) {
			old, next := codexTestNode(t), codexTestNode(t)
			old.keeperState = newAssistantKeeper()
			next.keeperState = old.keeper()
			p, conn, _, oldHub := installCodexTaskFixture(t, old)
			oldState := oldHub[p.id]
			nextHub := map[string]sessionState{}
			tasksHub(t, next, nextHub)
			requests := captureCodexTaskRequests(conn)
			done := make(chan error, 1)
			go func() { done <- old.assistantInterrupt(p.id) }()
			clean := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/clean")
			old.handOverAssistants()
			var replacement *assistantProc
			if timing != "kept" {
				next.state.put(p.id, oldState)
				if adopted := next.keeper().adopt(next); len(adopted) != 1 || adopted[0] != p {
					t.Fatalf("adopted %v, want original process", adopted)
				}
				if timing == "replaced after adoption" {
					replacement = &assistantProc{id: p.id}
					next.processes.Register(p.id, "", replacement)
					next.keeper().registerSession(replacement) // replacement generation owns the authority
					next.state.update(p.id, backgroundTaskState(nil, []string{"replacement task"}))
				}
			}
			conn.receive(codexMessage{ID: clean.ID, Error: &codexError{Code: -32000, Message: "cleanup refused"}})
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if timing == "kept" {
				if adopted := next.keeper().adopt(next); len(adopted) != 0 {
					t.Fatalf("failed Stop left the keeper able to adopt %v", adopted)
				}
				next.state.merge(map[string]sessionState{p.id: oldState})
				next.clearKeptStopTaskInventories()
			}
			if !p.stopped.Load() || codexTaskProcess(next, p.id) != replacement {
				t.Fatal("failed Stop did not stop and detach the exact process")
			}
			var want []string
			if replacement != nil {
				want = []string{"replacement task"}
			}
			st, exists := next.state.get(p.id)
			saved, persisted := nextHub[p.id]
			if !exists || !persisted || !slices.Equal(st.Tasks, want) || !slices.Equal(saved.Tasks, want) {
				t.Fatalf("failed Stop ledger: state=%v hub=%v, want %v", st.Tasks, saved.Tasks, want)
			}
		})
	}
}

func TestCodexAdoptedTasksPersistAfterStateReload(t *testing.T) {
	t.Run("observed list replaces hub ledger", func(t *testing.T) {
		testCodexAdoptedTasksReload(t, true)
	})
	t.Run("failed list preserves hub ledger", func(t *testing.T) {
		testCodexAdoptedTasksReload(t, false)
	})
}

func testCodexAdoptedTasksReload(t *testing.T, observe bool) {
	t.Helper()
	previousWait := hooks.ReplayRetryAfter
	hooks.ReplayRetryAfter = []time.Duration{time.Millisecond}
	t.Cleanup(func() { hooks.ReplayRetryAfter = previousWait })
	old, next := codexTestNode(t), codexTestNode(t)
	old.keeperState = newAssistantKeeper()
	next.keeperState = old.keeper()
	p, conn, _, oldHub := installCodexTaskFixture(t, old)
	p.mu.Lock()
	p.tasks, p.tasksObserved = nil, false
	p.mu.Unlock()
	old.handOverAssistants()
	adopted := next.keeper().adopt(next)
	if len(adopted) != 1 || adopted[0] != p {
		t.Fatalf("adopted %v, want original process", adopted)
	}
	requests := captureCodexTaskRequests(conn)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	toHub, fromNode := io.Pipe()
	toNode, fromHub := io.Pipe()
	defer fromNode.Close()
	defer fromHub.Close()
	next.peer = rpc.New("node", fromNode)
	hub := rpc.New("hub", fromHub)
	retry := make(chan struct{})
	writes := make(chan sessionState, 8)
	first := true
	hub.OnRequest = func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		if method != "state.load" {
			return map[string]any{}, nil
		}
		if first {
			first = false
			return nil, errors.New("state temporarily unavailable")
		}
		select {
		case <-retry:
			return map[string]any{"sessions": oldHub}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	hub.OnEvent = func(event string, payload json.RawMessage) {
		if event == "state.put" {
			var update struct {
				ID    string       `json:"session_id"`
				State sessionState `json:"state"`
			}
			if json.Unmarshal(payload, &update) == nil && update.ID == p.id {
				writes <- update.State
			}
		}
	}
	go hub.Serve(ctx, toHub)
	go next.peer.Serve(ctx, toNode)
	next.startState(ctx, adopted)
	list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
	p.mu.Lock()
	done := p.tasksSyncDone
	p.mu.Unlock()
	if observe {
		conn.receive(codexMessage{ID: list.ID, Result: json.RawMessage(`{"data":[{"command":"current after adoption"}]}`)})
	} else {
		conn.receive(codexMessage{ID: list.ID, Error: &codexError{Code: -32000, Message: "inventory unavailable"}})
	}
	awaitCodexTaskSync(t, done)
	if _, exists := next.state.get(p.id); exists {
		t.Fatal("fixture loaded a session before the retry")
	}
	close(retry)
	select {
	case <-next.stateReady:
	case <-ctx.Done():
		t.Fatal("session state did not reload")
	}
	want := []string{"后台命令：current after adoption"}
	if !observe {
		want = oldHub[p.id].Tasks
	}
	st, exists := next.state.get(p.id)
	if !exists || !slices.Equal(st.Tasks, want) {
		t.Fatalf("reloaded session tasks: %v, want %v", st.Tasks, want)
	}
	if !observe {
		return
	}
	select {
	case saved := <-writes:
		if !slices.Equal(saved.Tasks, want) {
			t.Fatalf("reloaded hub tasks: %v, want %v", saved.Tasks, want)
		}
	case <-ctx.Done():
		t.Fatal("reload did not persist the adopted inventory")
	}
}

func TestCodexSegmentRetireWaitsForPhaseOneInventory(t *testing.T) {
	for _, test := range []struct {
		name, data string
		retired    bool
	}{
		{name: "nonempty", data: `{"data":[{"command":"still running"}]}`},
		{name: "unknown", data: `{"data":null}`},
		{name: "explicitly empty", data: `{"data":[]}`, retired: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			n := codexTestNode(t)
			p, conn, _, hub := installCodexTaskFixture(t, n)
			p.mu.Lock()
			p.busy = true
			p.tasks = nil
			p.lastOut.Store(int64(-5 * time.Minute))
			p.mu.Unlock()
			conn.mu.Lock()
			conn.turnID = "missed"
			conn.mu.Unlock()
			requests := captureCodexTaskRequests(conn)
			n.reconcileQuietCodexTurn(p, staleCodexTurn{id: "missed", out: p.lastOut.Load()})
			list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			waiting := &taskInventoryWaitContext{Context: ctx, entered: make(chan struct{})}
			result := make(chan error, 1)
			go func() {
				_, err := n.assistantSegmentRetire(waiting, p.id, 4, 0)
				result <- err
			}()
			select {
			case <-waiting.entered:
			case err := <-result:
				t.Fatalf("retire returned before joining Phase 1 inventory: %v", err)
			case <-ctx.Done():
				t.Fatal("retire did not join Phase 1 inventory")
			}
			conn.receive(codexMessage{ID: list.ID, Result: json.RawMessage(test.data)})
			if err := <-result; test.retired && err != nil || !test.retired && rpcCode(err) != "busy" {
				t.Fatalf("retire with %s inventory: %v", test.name, err)
			}
			st, ok := n.state.get(p.id)
			if !ok || st.SegmentRetired != test.retired || hub[p.id].SegmentRetired != test.retired || codexTaskProcess(n, p.id) != p {
				t.Fatalf("retire with %s inventory: state=%+v", test.name, st)
			}
			select {
			case extra := <-requests:
				t.Fatalf("retire sent an extra inventory request: %s", extra.Method)
			default:
			}
		})
	}
	t.Run("new turn arrived before busy was set", func(t *testing.T) {
		n := codexTestNode(t)
		p, conn, _, hub := installCodexTaskFixture(t, n)
		p.mu.Lock()
		p.busy, p.tasks, p.tasksObserved = false, nil, true
		p.mu.Unlock()
		conn.mu.Lock()
		conn.turnID = "new-turn"
		conn.mu.Unlock()
		if err := n.markAssistantSegmentRetired(t.Context(), p.id, 4, p); rpcCode(err) != "busy" {
			t.Fatalf("retire allowed the new turn: %v", err)
		}
		st, exists := n.state.get(p.id)
		saved, persisted := hub[p.id]
		if !exists || !persisted || st.SegmentRetired || saved.SegmentRetired {
			t.Fatal("retire changed the node or hub ledger during the new turn")
		}
	})
}

func TestCodexRecoveryRechecksInventoryAtDetach(t *testing.T) {
	for _, change := range []string{"new task", "new empty revision", "unobserved", "sync in flight", "replacement"} {
		t.Run(change, func(t *testing.T) {
			n := codexTestNode(t)
			hub := withFakeHub(t, n)
			p, conn, _, ledger := installCodexTaskFixture(t, n)
			n.state.update(p.id, func(st *sessionState) bool { st.Launcher = "codex"; return true })
			p.launcher = "codex"
			p.busy = true
			requests := captureCodexTaskRequests(conn)
			preflight := make(chan struct{})
			var once sync.Once
			hub.mu.Lock()
			hub.onContext = func(context.Context) { once.Do(func() { close(preflight) }) }
			hub.mu.Unlock()
			recovery := &assistantTurnRecovery{}
			n.recoveryReg().Replace(map[string]*assistantTurnRecovery{p.id: recovery})
			unlock := n.assistantExec().Life().Take(p.id)
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(unlock) }
			defer release()
			ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				_, err := n.assistantSend(withAssistantRecovery(ctx, recovery, true), p.id, p.cwd, "codex", "retry", nil, "", "",
					modelExecution{SupervisionInstructions: "recovery policy"})
				result <- err
			}()
			list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			conn.receive(codexMessage{ID: list.ID, Result: json.RawMessage(`{"data":[]}`)})
			select {
			case <-preflight:
			case err := <-result:
				t.Fatalf("retry did not reach restart preflight: %v", err)
			case <-ctx.Done():
				t.Fatal("retry did not reach restart preflight")
			}
			want := p
			var lateList codexMessage
			var syncDone <-chan struct{}
			switch change {
			case "new task", "new empty revision", "sync in flight":
				syncDone = conn.requestTaskSync()
				lateList = nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
				if change != "sync in flight" {
					reply := json.RawMessage(`{"data":[]}`)
					if change == "new task" {
						reply = json.RawMessage(`{"data":[{"command":"new work"}]}`)
					}
					conn.receive(codexMessage{ID: lateList.ID, Result: reply})
					awaitCodexTaskSync(t, syncDone)
				}
			case "unobserved":
				p.invalidateUpdateTasks()
			case "replacement":
				want = &assistantProc{id: p.id, agent: "codex", launcher: "codex", cwd: p.cwd, tasksObserved: true}
				n.mu.Lock()
				n.processes.Register(p.id, "", want)
				n.mu.Unlock()
			}
			release()
			select {
			case err := <-result:
				if !errors.Is(err, errAssistantRecoveryTasks) {
					t.Fatalf("retry with changed %s: %v, want recovery task refusal", change, err)
				}
			case <-ctx.Done():
				t.Fatal("retry failed to finish after the inventory changed")
			}
			if codexTaskProcess(n, p.id) != want || p.stopped.Load() || want.stopped.Load() {
				t.Fatal("retry detached a process after its preflight evidence changed")
			}
			if change == "new task" && !slices.Equal(ledger[p.id].Tasks, []string{"后台命令：new work"}) {
				t.Fatalf("retry changed the fresh task ledger: %v", ledger[p.id].Tasks)
			}
			if change == "sync in flight" {
				conn.receive(codexMessage{ID: lateList.ID, Result: json.RawMessage(`{"data":[]}`)})
				awaitCodexTaskSync(t, syncDone)
			}
		})
	}
}

type taskSelectionHookContext struct {
	context.Context
	onSelection func()
	once        sync.Once
}

func (c *taskSelectionHookContext) Value(key any) any {
	if key == (taskInputKey{}) {
		c.once.Do(c.onSelection)
		return true
	}
	return c.Context.Value(key)
}

func TestCodexOrdinarySendPreservesConcurrentTaskInventory(t *testing.T) {
	n := codexTestNode(t)
	n.machineID = "fixture"
	hub := withFakeHub(t, n)
	p, conn, _, ledger := installCodexTaskFixture(t, n)
	cwd := resolved(t, t.TempDir())
	p.cwd, p.launcher = cwd, "codex"
	n.state.update(p.id, func(st *sessionState) bool {
		st.Cwd, st.Launcher = cwd, "codex"
		return true
	})
	writeFile(t, filepath.Join(cwd, "notes.txt"), "data")
	text := fmt.Sprintf(`<persona-context kind="file" path="notes.txt" machine="%s" cwd="%s" launcher="codex">Notes</persona-context>`, n.machineID, cwd)
	beforeLife := make(chan struct{})
	var observed sync.Once
	hub.mu.Lock()
	hub.onContext = func(context.Context) { observed.Do(func() { close(beforeLife) }) }
	hub.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	want := []string{"newly observed terminal"}
	selected := &taskSelectionHookContext{Context: ctx, onSelection: func() {
		conn.commitTaskSync(0, want, nil)
	}}
	unlock := n.assistantExec().Life().Take(p.id)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(unlock) }
	defer release()
	sent := make(chan error, 1)
	go func() {
		_, err := n.assistantSend(selected, p.id, cwd, "codex", text, nil, "", "", modelExecution{OriginKnown: true})
		sent <- err
	}()
	select {
	case <-beforeLife:
	case err := <-sent:
		t.Fatalf("send did not reach metadata persistence: %v", err)
	case <-ctx.Done():
		t.Fatal("send did not reach metadata persistence")
	}
	state, exists := n.state.get(p.id)
	saved, persisted := ledger[p.id]
	cancel()
	release()
	<-sent
	if !exists || !persisted || !state.OriginKnown || !saved.OriginKnown ||
		!slices.Equal(state.Tasks, want) || !slices.Equal(saved.Tasks, want) {
		t.Fatalf("send metadata overwrote the task inventory: state=%v hub=%v, want %v", state.Tasks, saved.Tasks, want)
	}
}

func TestCodexCloseAndDisconnectHaveDifferentTaskRecovery(t *testing.T) {
	for _, name := range []string{"explicit close", "disconnect", "disconnect after clean ACK"} {
		t.Run(name, func(t *testing.T) {
			n := codexTestNode(t)
			p, conn, server, hub := installCodexTaskFixture(t, n)
			requests := captureCodexTaskRequests(conn)
			done := conn.requestTaskSync()
			list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			if name == "disconnect after clean ACK" {
				cleaned := make(chan error, 1)
				go func() { cleaned <- conn.cleanBackgroundTerminals(t.Context()) }()
				clean := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/clean")
				conn.receive(codexMessage{ID: clean.ID, Result: json.RawMessage(`{}`)})
				if err := <-cleaned; err != nil {
					t.Fatal(err)
				}
			}
			explicit := name == "explicit close"
			if explicit {
				if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": p.id}); err != nil {
					t.Fatal(err)
				}
			} else {
				go func() {
					<-server.ended
					close(p.exited)
				}()
				n.stopAtConnectionEnd([]string{p.id}, nil)
			}
			conn.receive(codexMessage{ID: list.ID, Result: json.RawMessage(`{"data":[{"command":"late task"}]}`)})
			awaitCodexTaskSync(t, done)
			want := []string{"watch CI"}
			if explicit {
				want = nil
			}
			revision := uint64(1)
			if name == "disconnect after clean ACK" {
				revision += 2
			}
			assertCodexTaskInventory(t, n, p, hub, want, false, revision)
			if !p.stopped.Load() {
				t.Fatal("process was not stopped")
			}
			next := assistantNode(t)
			next.home, next.dir = n.home, n.dir // the same computer: the same home and data directory
			next.state.merge(hub)
			var woken []string
			next.recoverAssistantTasks(func(id, text string) error {
				if id != p.id || !strings.Contains(text, "watch CI") {
					t.Errorf("unexpected recovery wakeup for %s: %q", id, text)
				}
				woken = append(woken, id)
				return nil
			})
			if len(woken) != len(want) {
				t.Fatalf("reconnect woke %v, want %d wakeups", woken, len(want))
			}
		})
	}
}

// A tell that fails (its launcher not up yet after the restart, the deadline) keeps the record of the lost tasks on
// the hub, so the next connection tells the conversation; dropping it first left the conversation waiting forever
// for a notification that cannot come (#6306).
func TestRecoverAssistantTasksKeptWhenTheTellFails(t *testing.T) {
	const lost = "11111111-2222-3333-4444-000000000001"
	n := assistantNode(t)
	hub := map[string]sessionState{lost: {Cwd: identity.AssistantDir(n.home), Tasks: []string{"watch CI until it finishes"}}}
	tasksHub(t, n, hub)
	n.state.merge(hub)
	tries := 0
	n.recoverAssistantTasks(func(id, text string) error {
		tries++
		return errors.New("launcher not ready: context deadline exceeded")
	})
	if tries != 1 {
		t.Fatalf("tried to tell it %d times, want 1", tries)
	}
	if st, _ := n.state.get(lost); !slices.Equal(st.Tasks, []string{"watch CI until it finishes"}) {
		t.Fatalf("after a failed tell the node remembers %v", st.Tasks)
	}
	if got := hub[lost].Tasks; !slices.Equal(got, []string{"watch CI until it finishes"}) {
		t.Fatalf("after a failed tell the hub keeps %v", got)
	}

	next := assistantNode(t)            // the next connection loads what the hub kept
	next.home, next.dir = n.home, n.dir // the same computer: the same home and data directory
	tasksHub(t, next, hub)
	next.state.merge(hub)
	told := map[string]int{}
	next.recoverAssistantTasks(func(id, text string) error {
		told[id]++
		if !strings.Contains(text, "watch CI until it finishes") {
			t.Errorf("told %q", text)
		}
		return nil
	})
	if told[lost] != 1 || len(told) != 1 {
		t.Fatalf("the next connection told %v, want the conversation once", told)
	}
	if len(hub[lost].Tasks) != 0 {
		t.Fatalf("told, the hub still keeps %v", hub[lost].Tasks)
	}
}

// A tell that goes clears the record once, on the hub too, and only the tasks it named: what the woken conversation
// re-armed while being told is its new list and stays.
func TestRecoverAssistantTasksClearedOnceTold(t *testing.T) {
	const lost, rearmed = "11111111-2222-3333-4444-000000000001", "11111111-2222-3333-4444-000000000002"
	n := assistantNode(t)
	cwd := identity.AssistantDir(n.home)
	hub := map[string]sessionState{
		lost:    {Cwd: cwd, Tasks: []string{"tail the deploy log"}},
		rearmed: {Cwd: cwd, Tasks: []string{"watch CI until it finishes"}},
	}
	tasksHub(t, n, hub)
	n.state.merge(hub)
	told := map[string]int{}
	n.recoverAssistantTasks(func(id, text string) error {
		told[id]++
		if id == rearmed { // the send started its process, which re-armed the watch before the send returned
			n.mu.Lock()
			n.processes.Register(id, "", &assistantProc{id: id})
			n.mu.Unlock()
			n.rememberTasks(id, []string{"watch CI again"}) // its background_tasks_changed
		}
		return nil
	})
	if told[lost] != 1 || told[rearmed] != 1 || len(told) != 2 {
		t.Fatalf("told %v, want each conversation once", told)
	}
	if st, _ := n.state.get(lost); len(st.Tasks) != 0 || len(hub[lost].Tasks) != 0 {
		t.Fatalf("told, still remembered: node %v, hub %v", st.Tasks, hub[lost].Tasks)
	}
	if st, _ := n.state.get(rearmed); !slices.Equal(st.Tasks, []string{"watch CI again"}) || !slices.Equal(hub[rearmed].Tasks, st.Tasks) {
		t.Fatalf("the re-armed list was lost: node %v, hub %v", st.Tasks, hub[rearmed].Tasks)
	}
	n.recoverAssistantTasks(func(id, text string) error { t.Fatalf("told %s twice", id); return nil })
}
