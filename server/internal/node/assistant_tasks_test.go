//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestOfflineCodexAssistantRestartDiscoveryAndRecovery(t *testing.T) {
	const id = "019a0000-2000-7000-8000-333333333302"
	for _, first := range []string{"list", "recover"} {
		t.Run(first, func(t *testing.T) {
			n := remoteAssistantTestNode(t)
			cwd := filepath.Join(n.dir, "tracks", "research")
			path := writeOfflineAssistantHeader(t, n.home, id, cwd, nil)
			st := recordtest.Row{Launcher: "codex", Tasks: []string{"watch CI"}, AppMode: "plan",
				SegmentOperation: "segment-receipt", SegmentInputs: []string{"client-input"}, OriginKnown: true}
			saved, err := json.Marshal(map[string]recordtest.Row{id: st})
			if err != nil {
				t.Fatal(err)
			}
			var loaded map[string]recordtest.Row
			if err := json.Unmarshal(saved, &loaded); err != nil {
				t.Fatal(err)
			}
			recordtest.Load(n.state, loaded)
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
				if row, _ := recordtest.Get(n.state, gotID); gotID != id || row.Cwd != cwd || !strings.Contains(text, "watch CI") {
					t.Fatalf("lost task routed to %s with state %+v and text %q", gotID, row, text)
				}
				return errors.New("keep the task receipt for retry")
			})
			got, _ := recordtest.Get(n.state, id)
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
	recordtest.Put(n.state, id, recordtest.Row{Launcher: "codex", Tasks: []string{"watch CI"}})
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
	if st, _ := recordtest.Get(n.state, id); told != 1 || st.Cwd != cwd || len(st.Tasks) != 0 {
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
	recordtest.Put(n.state, deferred, recordtest.Row{Launcher: "codex", Tasks: []string{"watch CI"}})
	recordtest.Put(n.state, early, recordtest.Row{Launcher: "claude", Cwd: identity.AssistantDir(n.home), Tasks: []string{"early task"}})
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
	if st, _ := recordtest.Get(n.state, deferred); st.Cwd != cwd || len(st.Tasks) != 0 {
		t.Fatalf("deferred state = %+v", st)
	}
	if st, _ := recordtest.Get(n.state, early); len(st.Tasks) != 1 {
		t.Fatalf("attempt with unconfirmed delivery was lost: %+v", st)
	}
}

func TestRecoverAssistantTasksAfterConfigCanceled(t *testing.T) {
	n := assistantNode(t)
	n.assistantConfigReady = make(chan struct{})
	recordtest.Put(n.state, testThread, recordtest.Row{Cwd: "/home/u/.persona/assistant", Tasks: []string{"would be sent"}})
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
	recordtest.Put(n.state, id, recordtest.Row{Launcher: "claude", Cwd: "/home/u/.persona/assistant"})
	p := testProc(agentexec.ProcessStart{ID: id})
	n.publishSession(p)
	stream := func(lines ...string) { n.readAssistant(p, strings.NewReader(strings.Join(lines, "\n")+"\n")) }

	stream(`{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"b1","task_type":"local_bash","description":"Sleep 23 minutes"}]}`,
		`{"type":"result","subtype":"success"}`)
	if st, _ := recordtest.Get(n.state, id); len(st.Tasks) != 1 || st.Tasks[0] != "Sleep 23 minutes" {
		t.Fatalf("remembered tasks %v", st.Tasks)
	}
	later := time.Now().Add(nodeassistant.IdleTimeout + time.Minute)
	reap := p.Reapable(later)
	forgotten := p.Reapable(time.Now().Add(nodeassistant.TaskMaxIdle + time.Minute))
	if reap {
		t.Fatal("an idle process with a background task running was reaped")
	}
	if !forgotten {
		t.Fatal("a process idle past nodeassistant.TaskMaxIdle should go even with tasks")
	}

	stream(`{"type":"system","subtype":"background_tasks_changed","tasks":[]}`)
	reap = p.Reapable(time.Now().Add(nodeassistant.IdleTimeout + time.Minute))
	if !reap {
		t.Fatal("with its tasks done the process is reaped after the idle timeout again")
	}
	if st, _ := recordtest.Get(n.state, id); len(st.Tasks) != 0 {
		t.Fatalf("finished tasks still remembered: %v", st.Tasks)
	}
}

func TestAssistantTaskStateKeepsCodexVisibleAfterRestart(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	n := assistantNode(t)
	next := remoteTestNode(t)
	cwd := identity.AssistantDir(next.home)
	start := time.Now().UTC().Truncate(time.Second)
	legacy := recordtest.Row{Cwd: cwd, Launcher: "codex", StartedAt: start}
	hub := map[string]recordtest.Row{id: legacy}
	tasksHub(t, n, hub)

	recordtest.Put(n.state, id, recordtest.Row{Pane: "pane-1"})
	recordtest.Load(n.state, map[string]recordtest.Row{id: legacy})
	recordtest.Put(n.state, id, recordtest.Row{})
	tasks := []string{"watch a build"}
	recordtest.Edit(n.state, id, func(st *recordtest.Row) bool { st.Tasks = tasks; return true })
	saved, err := json.Marshal(hub)
	if err != nil {
		t.Fatal(err)
	}
	var loaded map[string]recordtest.Row
	if err := json.Unmarshal(saved, &loaded); err != nil {
		t.Fatal(err)
	}
	recordtest.Load(next.state, loaded)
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
	rows := next.codexAssistantsAtRestIn(nil, nil)
	if len(rows) != 1 || rows[0].SessionID != id || rows[0].Cwd != cwd || rows[0].Status != proto.StatusOffline ||
		!next.isAssistantSession(id) {
		t.Fatalf("restarted node did not recognize the resting assistant: %+v", rows)
	}
}

func TestUpdateClaudeBackgroundEventWithoutListKeepsActiveWork(t *testing.T) {
	n := assistantNode(t)
	p := testProc(agentexec.ProcessStart{ID: "11111111-2222-3333-4444-555555555555"})
	stream := strings.NewReader("{\"type\":\"system\",\"subtype\":\"background_tasks_changed\",\"tasks\":[{\"description\":\"synthetic work\"}]}\n" +
		"{\"type\":\"system\",\"subtype\":\"background_tasks_changed\"}\n")
	n.readAssistant(p, stream)
	if _, _, err := p.ObservedTasks(); err == nil {
		t.Fatal("omitted event list became complete empty evidence")
	}
	if len(nowOf(p).Tasks) != 1 {
		t.Fatal("omitted event list erased active work")
	}
}

func TestCommitTasksFillsMissingLaunchMetadataFromProcess(t *testing.T) {
	n := assistantNode(t)
	const id = "conv-1"
	cwd := identity.AssistantDir(n.home)
	p := testProcAt(agentexec.ProcessStart{ID: id, Cwd: cwd, Launcher: "codex"}, agentexec.ProcessRun{Tasks: []string{"watch a build"}}, modelExecution{})
	n.processes.Register(id, "", p)
	recordtest.Put(n.state, id, recordtest.Row{Tasks: nowOf(p).Tasks})
	hub := map[string]recordtest.Row{}
	tasksHub(t, n, hub)

	n.commitAssistantTasks(p, nodeassistant.TasksTakenOver(n))
	if row := hub[id]; row.Cwd != cwd || row.Launcher != "codex" || !slices.Equal(row.Tasks, nowOf(p).Tasks) {
		t.Fatalf("task sync did not restore missing launch metadata: %+v", row)
	}
}

// After a restart, a conversation whose tasks died gets told once; herdr sessions and running ones are left alone.
func TestRecoverAssistantTasksAfterRestart(t *testing.T) {
	n := assistantNode(t)
	const lost, alive, herdrOne = "11111111-2222-3333-4444-000000000001", "11111111-2222-3333-4444-000000000002", "11111111-2222-3333-4444-000000000003"
	cwd := identity.AssistantDir(n.home)
	recordtest.Put(n.state, lost, recordtest.Row{Cwd: cwd, Tasks: []string{"tail the deploy log", "Sleep 23 minutes"}})
	recordtest.Put(n.state, alive, recordtest.Row{Cwd: cwd, Tasks: []string{"still mine"}})
	recordtest.Put(n.state, herdrOne, recordtest.Row{Cwd: filepath.Join(n.home, "src"), Tasks: []string{"not an assistant"}})
	n.processes.Register(alive, "", testProc(agentexec.ProcessStart{ID: alive}))
	sent := map[string]string{}
	n.recoverAssistantTasks(func(id, text string) error { sent[id] = text; return nil })
	if len(sent) != 1 || !strings.Contains(sent[lost], "tail the deploy log") || !strings.Contains(sent[lost], "Sleep 23 minutes") {
		t.Fatalf("sent %v", sent)
	}
	if st, _ := recordtest.Get(n.state, lost); len(st.Tasks) != 0 {
		t.Fatal("the lost tasks should be forgotten once told")
	}
	n.recoverAssistantTasks(func(id, text string) error { t.Fatalf("told %s twice", id); return nil })
}

func TestCodexTaskSyncCannotReviveCleanedTasks(t *testing.T) {
	for _, name := range []string{"late list", "late error", "while clean pending"} {
		t.Run(name, func(t *testing.T) {
			n := assistantNode(t)
			p, conn, _, hub := installCodexTaskFixture(t, n)
			requests := captureCodexTaskRequests(p)
			syncDone := requestTaskSync(conn.Process())
			list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			cleaned := make(chan error, 1)
			go func() { cleaned <- conn.CleanBackgroundTerminals(t.Context()) }()
			clean := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/clean")
			if name == "while clean pending" {
				conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[]}`))})
				awaitCodexTaskSync(t, syncDone)
				assertCodexTaskInventory(t, n, p, hub, []string{"watch CI"}, false, 1)

				syncDone = requestTaskSync(conn.Process())
				duringClean := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
				conn.Receive(agentexec.CodexMessage{ID: duringClean.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[]}`))})
				awaitCodexTaskSync(t, syncDone)
				assertCodexTaskInventory(t, n, p, hub, []string{"watch CI"}, false, 1)
			}
			conn.Receive(agentexec.CodexMessage{ID: clean.ID, Result: agentexec.CodexPayload(json.RawMessage(`{}`))})
			if err := <-cleaned; err != nil {
				t.Fatal(err)
			}
			assertCodexTaskInventory(t, n, p, hub, []string{"watch CI"}, false, 2)
			if name != "while clean pending" {
				reply := agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[{"command":"stale inventory"}]}`))}
				if name == "late error" {
					reply.Error = &nodeproto.CodexError{Code: -32000, Message: "old inventory request failed"}
				}
				conn.Receive(reply)
				awaitCodexTaskSync(t, syncDone)
				assertCodexTaskInventory(t, n, p, hub, []string{"watch CI"}, false, 2)
			}

			syncDone = requestTaskSync(conn.Process())
			list = nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[]}`))})
			awaitCodexTaskSync(t, syncDone)
			assertCodexTaskInventory(t, n, p, hub, nil, true, 3)
		})
	}
}

func TestCodexStopCannotReviveForgottenTasks(t *testing.T) {
	n := assistantNode(t)
	p, conn, _, hub := installCodexTaskFixture(t, n)
	requests := captureCodexTaskRequests(p)
	syncDone := requestTaskSync(conn.Process())
	list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
	stopped := make(chan error, 1)
	go func() { stopped <- interruptAssistantEntry(n, p.ID()) }()
	clean := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/clean")
	conn.Receive(agentexec.CodexMessage{ID: clean.ID, Result: agentexec.CodexPayload(json.RawMessage(`{}`))})
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[{"command":"stale inventory"}]}`))})
	awaitCodexTaskSync(t, syncDone)
	assertCodexTaskInventory(t, n, p, hub, nil, false, 3)
}

func TestCodexSyncTasksReportsObservedNonemptyInventory(t *testing.T) {
	n := assistantNode(t)
	p, conn, _, hub := installCodexTaskFixture(t, n)
	requests := captureCodexTaskRequests(p)
	synced := make(chan bool, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	go func() { synced <- syncTasks(ctx, conn.Process()) }()
	list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
	conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[{"command":"watch another run"}]}`))})
	if !<-synced {
		t.Fatal("syncTasks rejected a fresh nonempty inventory")
	}
	worker := taskReader(p)
	if worker != nil {
		t.Fatal("syncTasks returned with a worker still in flight")
	}
	assertCodexTaskInventory(t, n, p, hub, []string{"后台命令：watch another run"}, true, 1)
}

func TestCodexTaskSyncFollowsKeeperOwner(t *testing.T) {
	for _, timing := range []string{"during handover gap", "after adoption"} {
		t.Run(timing, func(t *testing.T) {
			first, next := assistantNode(t), assistantNode(t)
			residentOf(first, next)

			p, conn, _, firstHub := installCodexTaskFixture(t, first)
			nextHub := map[string]recordtest.Row{}
			tasksHub(t, next, nextHub)
			recordtest.Put(next.state, p.ID(), firstHub[p.ID()])
			requests := captureCodexTaskRequests(p)
			done := requestTaskSync(conn.Process())
			list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			reply := agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[{"command":"new CI command"}]}`))}
			want := []string{"后台命令：new CI command"}

			first.handOverAssistants()
			gap := timing == "during handover gap"
			if gap {
				conn.Receive(reply)
				awaitCodexTaskSync(t, done)
				tasks, revision, err := p.ObservedTasks()
				if err != nil || revision != 1 || !slices.Equal(tasks, want) {
					t.Fatalf("keeper did not accept the list: %v at revision %d (%v)", tasks, revision, err)
				}
			}
			adopted := next.takeOverAssistants()
			if len(adopted) != 1 || adopted[0] != p {
				t.Fatalf("keeper adopted %v, want the original process", adopted)
			}
			next.resumeAssistants(adopted)
			if !gap {
				conn.Receive(reply)
			}
			refresh := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			revision := uint64(2)
			if gap {
				assertCodexTaskInventory(t, next, p, nextHub, want, true, 1)
			}
			done = taskReader(p)
			if gap {
				conn.Receive(agentexec.CodexMessage{ID: refresh.ID, Error: &nodeproto.CodexError{Code: -32000, Message: "inventory unavailable after adoption"}})
			} else {
				reply.ID = refresh.ID
				conn.Receive(reply)
			}
			awaitCodexTaskSync(t, done)
			assertCodexTaskInventory(t, next, p, nextHub, want, !gap, revision)
			if !slices.Equal(firstHub[p.ID()].Tasks, []string{"watch CI"}) {
				t.Fatalf("task reply wrote to the old owner: %v", firstHub[p.ID()].Tasks)
			}
			if gap {
				restarted := assistantNode(t)
				restarted.home = first.home
				recordtest.Load(restarted.state, nextHub)
				var recovered []string
				restarted.recoverAssistantTasks(func(id, text string) error {
					if id != p.ID() {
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

// checkTaskOwner has a conversation on real nodes take steps, comparing it with the model after each.
func checkTaskOwner(t *testing.T, tb rapid.TB, w codexapptest.TaskOwner, steps []codexapptest.TaskStep) {
	nodes, hubs, procs := []*Node{}, []map[string]recordtest.Row{}, []*nodeassistant.Process{}
	keeper, answers := map[bool]*residentShare{false: newResidentShare()}[w.Standalone], make(chan string, 1)
	node := func() *Node { return nodes[len(nodes)-1] }
	w.Check(tb, codexapptest.TaskNodes{
		Connect: func() {
			n, hub, record := assistantNode(t), map[string]recordtest.Row{}, recordtest.Row{Launcher: "claude", Cwd: "/home/u/.persona/assistant"}
			if len(nodes) > 0 {
				record, _ = recordtest.Get(node().state, testThread)
			}
			tasksHub(t, n, hub)
			recordtest.Put(n.state, testThread, record)
			if nodes, hubs = append(nodes, n), append(hubs, hub); keeper != nil {
				keeper.joins(n)
				n.resumeAssistants(n.takeOverAssistants())
			}
		},
		Leave: func() { node().handOverAssistants() },
		Start: func() {
			p := testProc(agentexec.ProcessStart{ID: testThread, Agent: map[bool]string{true: "codex", false: "claude"}[w.Codex], Stdin: &frameSink{}})
			if w.Codex {
				node().seat().Connects(p)
				nodeassistant.NewCodexConn(p, agentexec.CodexLink{Key: fmt.Sprint("codex-", len(procs)), Thread: testThread}, nil)
				redirectFrames(p, func(request []byte) error {
					var m agentexec.CodexMessage
					if json.Unmarshal(request, &m) != nil || len(answers) == 0 {
						return errors.New("a list is read once: no later read makes up for one that was lost")
					}
					go p.Codex().Receive(agentexec.CodexMessage{ID: m.ID, Result: agentexec.CodexPayload(json.RawMessage(<-answers))})
					return nil
				})
			}
			node().publishSession(p)
			procs = append(procs, p)
		},
		LetGo: func() { node().takeAssistant(testThread) },
		Clear: func() { node().clearTasks(testThread) },
		Report: func(process int, line string) <-chan struct{} {
			if w.Codex {
				answers <- line
				return requestTaskSync(procs[process])
			}
			done, first, p := make(chan struct{}), nodes[0], procs[process]
			go func() { defer close(done); first.readAssistant(p, strings.NewReader(line+"\n")) }()
			return done
		},
		Hold:  func() func() { return recordtest.HoldWrites(node().state) },
		Held:  func() { waitForTaskGoroutine(t, "sync.Mutex.Lock", "node.(*Node).commitAssistantTasks(") },
		Await: func(done <-chan struct{}) { awaitCodexTaskSync(t, done) },
		Tasks: func(process int) []string {
			p := procs[process]
			reading := taskReader(p)
			if reading != nil { // a takeover reads a Codex list again
				awaitCodexTaskSync(t, reading)
			}
			return nowOf(p).Tasks
		},
		Record: func(connection int) (here, hub []string) {
			st, _ := recordtest.Get(nodes[connection].state, testThread)
			return st.Tasks, hubs[connection][testThread].Tasks
		},
	}, steps)
}

// Whatever order processes, connections and task lists come in, only the current process's list reaches a record, that of the node owning it now, and none of its lists is lost (#33387).
func TestTaskWritesFollowTheProcessOwner(t *testing.T) {
	for _, w := range []codexapptest.TaskOwner{{}, {Standalone: true}, {Codex: true}, {Codex: true, Standalone: true}} {
		t.Run(fmt.Sprintf("codex=%t standalone=%t", w.Codex, w.Standalone), func(t *testing.T) {
			for name, steps := range w.Examples() {
				t.Run(name, func(t *testing.T) { checkTaskOwner(t, t, w, steps) })
			}
			steps := rapid.SliceOfN(rapid.SampledFrom(w.Steps()), 1, 12)
			t.Run("any order", func(t *testing.T) {
				rapid.Check(t, func(rt *rapid.T) { checkTaskOwner(t, rt, w, steps.Draw(rt, "steps")) })
			})
		})
	}
}

func TestCodexFailedStopFollowsExactKeeperProcess(t *testing.T) {
	for _, timing := range []string{"kept", "adopted", "replaced after adoption"} {
		t.Run(timing, func(t *testing.T) {
			old, next := codexTestNode(t), codexTestNode(t)
			residentOf(old, next)
			p, conn, _, oldHub := installCodexTaskFixture(t, old)
			oldState := oldHub[p.ID()]
			nextHub := map[string]recordtest.Row{}
			tasksHub(t, next, nextHub)
			requests := captureCodexTaskRequests(p)
			done := make(chan error, 1)
			go func() { done <- interruptAssistantEntry(old, p.ID()) }()
			clean := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/clean")
			old.handOverAssistants()
			var replacement *nodeassistant.Process
			if timing != "kept" {
				recordtest.Put(next.state, p.ID(), oldState)
				if adopted := next.takeOverAssistants(); len(adopted) != 1 || adopted[0] != p {
					t.Fatalf("adopted %v, want original process", adopted)
				}
				if timing == "replaced after adoption" {
					replacement = testProc(agentexec.ProcessStart{ID: agentexec.SessionID(p.ID())})
					next.processes.Register(p.ID(), "", replacement)
					next.seat().Keep(replacement) // replacement generation owns the authority
					recordtest.Edit(next.state, p.ID(), func(st *recordtest.Row) bool { st.Tasks = []string{"replacement task"}; return true })
				}
			}
			conn.Receive(agentexec.CodexMessage{ID: clean.ID, Error: &nodeproto.CodexError{Code: -32000, Message: "cleanup refused"}})
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if timing == "kept" {
				if adopted := next.takeOverAssistants(); len(adopted) != 0 {
					t.Fatalf("failed Stop left the keeper able to adopt %v", adopted)
				}
				recordtest.Load(next.state, map[string]recordtest.Row{p.ID(): oldState})
				next.state.ClearStoppedTasks(next.takeStoppedTasks)
			}
			if !p.Stopped() || codexTaskProcess(next, p.ID()) != replacement {
				t.Fatal("failed Stop did not stop and detach the exact process")
			}
			var want []string
			if replacement != nil {
				want = []string{"replacement task"}
			}
			st, exists := recordtest.Get(next.state, p.ID())
			saved, persisted := nextHub[p.ID()]
			if !exists || !persisted || !slices.Equal(st.Tasks, want) || !slices.Equal(saved.Tasks, want) {
				t.Fatalf("failed Stop ledger: state=%v hub=%v, want %v", st.Tasks, saved.Tasks, want)
			}
		})
	}
}

func TestAdoptedTasksPersistAfterStateReload(t *testing.T) {
	t.Cleanup(hooks.OverrideReplayRetryAfterForTest(time.Millisecond))
	for _, name := range []string{"observed list replaces hub ledger", "failed list preserves hub ledger", "Claude list replaces hub ledger", "silent Claude preserves hub ledger"} {
		t.Run(name, func(t *testing.T) {
			old, next := codexTestNode(t), codexTestNode(t)
			residentOf(old, next)
			next.backgroundWatch.SetProcessProbe(func() map[int]subagentlife.ProcessRow { return map[int]subagentlife.ProcessRow{} }) // the session list's real ps can outlast the waits below
			p, conn, _, oldHub := installCodexTaskFixture(t, old, func(v *procNow) { v.Tasks, v.TasksObserved = nil, false })
			codex := p
			claude, observe := strings.Contains(name, "Claude"), strings.Contains(name, "replaces")
			if claude {
				p = testProc(agentexec.ProcessStart{ID: agentexec.SessionID(p.ID()), Agent: "claude"})
				old.processes.Register(p.ID(), "", p)
			}
			old.handOverAssistants()
			adopted := next.takeOverAssistants()
			if len(adopted) != 1 || adopted[0] != p {
				t.Fatalf("adopted %v, want original process", adopted)
			}
			requests := captureCodexTaskRequests(codex)
			fh := withFakeHub(t, next)
			fh.state = "temporarily unavailable" // no session map: state.load fails until the test puts one here
			next.startState(t.Context(), adopted)
			want := map[bool][]string{true: {"后台命令：current after adoption"}, false: oldHub[p.ID()].Tasks}[observe]
			awaitCodexTaskSync(t, next.stateMissed)
			if claude && observe {
				next.readAssistant(p, strings.NewReader(`{"type":"system","subtype":"background_tasks_changed","tasks":[{"description":"`+want[0]+`"}]}`+"\n"))
			} else if !claude {
				list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
				done := taskReader(p)
				reply := agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[{"command":"current after adoption"}]}`))}
				if !observe {
					reply = agentexec.CodexMessage{ID: list.ID, Error: &nodeproto.CodexError{Code: -32000, Message: "inventory unavailable"}}
				}
				conn.Receive(reply)
				awaitCodexTaskSync(t, done)
			}
			if _, exists := recordtest.Get(next.state, p.ID()); exists {
				t.Fatal("fixture loaded a session before the retry")
			}
			fh.mu.Lock()
			fh.state = oldHub
			fh.mu.Unlock()
			awaitCodexTaskSync(t, next.stateReady)
			if st, exists := recordtest.Get(next.state, p.ID()); !exists || !slices.Equal(st.Tasks, want) {
				t.Fatalf("reloaded session tasks: %v, want %v", st.Tasks, want)
			}
			if observe {
				waitFor(t, "the adopted inventory to reach the hub", func() bool {
					fh.mu.Lock()
					defer fh.mu.Unlock()
					return slices.ContainsFunc(fh.byEvent["state.put"], func(put string) bool { return strings.Contains(put, want[0]) })
				})
			}
		})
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
			p, conn, _, hub := installCodexTaskFixtureOn(t, n, agentexec.CodexLink{Thread: testThread, Turn: "missed"}, func(v *procNow) { v.Busy, v.Tasks, v.Born = true, nil, time.Now().Add(-5*time.Minute) }) // quiet since
			requests := captureCodexTaskRequests(p)
			n.reconcileQuietCodexTurn(p, agentexec.QuietTurn{ID: "missed", Out: p.LastOut()})
			list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			waiting := &taskInventoryWaitContext{Context: ctx, entered: make(chan struct{})}
			result := make(chan error, 1)
			go func() {
				_, err := nodeassistant.W122SegmentRetire(w122SegmentDeps{n}, n.state, waiting, p.ID(), 4, 0)
				result <- err
			}()
			select {
			case <-waiting.entered:
			case err := <-result:
				t.Fatalf("retire returned before joining Phase 1 inventory: %v", err)
			case <-ctx.Done():
				t.Fatal("retire did not join Phase 1 inventory")
			}
			conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(test.data))})
			if err := <-result; test.retired && err != nil || !test.retired && rpcCode(err) != "busy" {
				t.Fatalf("retire with %s inventory: %v", test.name, err)
			}
			st, ok := recordtest.Get(n.state, p.ID())
			if !ok || st.SegmentRetired != test.retired || hub[p.ID()].SegmentRetired != test.retired || codexTaskProcess(n, p.ID()) != p {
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
		p, _, _, hub := installCodexTaskFixtureOn(t, n, agentexec.CodexLink{Thread: testThread, Turn: "new-turn"}, func(v *procNow) { v.Busy, v.Tasks, v.TasksObserved = false, nil, true })
		if _, err := nodeassistant.W122SegmentRetire(w122SegmentDeps{n}, n.state, t.Context(), p.ID(), 4, 0); rpcCode(err) != "busy" {
			t.Fatalf("retire allowed the new turn: %v", err)
		}
		st, exists := recordtest.Get(n.state, p.ID())
		saved, persisted := hub[p.ID()]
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
			p, conn, _, ledger := installCodexTaskFixture(t, n, func(s *procNow) { s.Launcher = "codex" })
			recordtest.Edit(n.state, p.ID(), func(st *recordtest.Row) bool { st.Launcher = "codex"; return true })
			p.HoldTurn()
			requests := captureCodexTaskRequests(p)
			preflight := make(chan struct{})
			var once sync.Once
			hub.mu.Lock()
			hub.onContext = func(context.Context) { once.Do(func() { close(preflight) }) }
			hub.mu.Unlock()
			recovery := n.retried(p)
			unlock := n.assistantExec().Life().Take(p.ID())
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(unlock) }
			defer release()
			ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				_, err := n.admitAssistant(withAssistantRecovery(ctx, recovery, true), assistantMessage{id: p.ID(), cwd: p.StartedWith().Cwd, launcher: "codex", text: "retry"}, modelExecution{SupervisionInstructions: "recovery policy"})
				result <- err
			}()
			list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[]}`))})
			select {
			case <-preflight:
			case err := <-result:
				t.Fatalf("retry did not reach restart preflight: %v", err)
			case <-ctx.Done():
				t.Fatal("retry did not reach restart preflight")
			}
			want := p
			var lateList agentexec.CodexMessage
			var syncDone <-chan struct{}
			switch change {
			case "new task", "new empty revision", "sync in flight":
				syncDone = requestTaskSync(conn.Process())
				lateList = nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
				if change != "sync in flight" {
					reply := json.RawMessage(`{"data":[]}`)
					if change == "new task" {
						reply = json.RawMessage(`{"data":[{"command":"new work"}]}`)
					}
					conn.Receive(agentexec.CodexMessage{ID: lateList.ID, Result: agentexec.CodexPayload(reply)})
					awaitCodexTaskSync(t, syncDone)
				}
			case "unobserved":
				p.InvalidateUpdateTasks()
			case "replacement":
				want = testProcAt(agentexec.ProcessStart{ID: agentexec.SessionID(p.ID()), Agent: "codex", Launcher: "codex", Cwd: p.StartedWith().Cwd}, agentexec.ProcessRun{TasksObserved: true}, modelExecution{})
				n.mu.Lock()
				n.processes.Register(p.ID(), "", want)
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
			if codexTaskProcess(n, p.ID()) != want || p.Stopped() || want.Stopped() {
				t.Fatal("retry detached a process after its preflight evidence changed")
			}
			if change == "new task" && !slices.Equal(ledger[p.ID()].Tasks, []string{"后台命令：new work"}) {
				t.Fatalf("retry changed the fresh task ledger: %v", ledger[p.ID()].Tasks)
			}
			if change == "sync in flight" {
				conn.Receive(agentexec.CodexMessage{ID: lateList.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[]}`))})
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
	cwd := resolved(t, t.TempDir())
	p, _, _, ledger := installCodexTaskFixture(t, n, func(s *procNow) { s.Cwd, s.Launcher = cwd, "codex" })
	recordtest.Edit(n.state, p.ID(), func(st *recordtest.Row) bool {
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
		commitTaskRead(p, 0, want, nil)
	}}
	unlock := n.assistantExec().Life().Take(p.ID())
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(unlock) }
	defer release()
	sent := make(chan error, 1)
	go func() {
		_, err := n.admitAssistant(selected, assistantMessage{id: p.ID(), cwd: cwd, launcher: "codex", text: text}, modelExecution{OriginKnown: true})
		sent <- err
	}()
	select {
	case <-beforeLife:
	case err := <-sent:
		t.Fatalf("send did not reach metadata persistence: %v", err)
	case <-ctx.Done():
		t.Fatal("send did not reach metadata persistence")
	}
	state, exists := recordtest.Get(n.state, p.ID())
	saved, persisted := ledger[p.ID()]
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
			requests := captureCodexTaskRequests(p)
			done := requestTaskSync(conn.Process())
			list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
			if name == "disconnect after clean ACK" {
				cleaned := make(chan error, 1)
				go func() { cleaned <- conn.CleanBackgroundTerminals(t.Context()) }()
				clean := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/clean")
				conn.Receive(agentexec.CodexMessage{ID: clean.ID, Result: agentexec.CodexPayload(json.RawMessage(`{}`))})
				if err := <-cleaned; err != nil {
					t.Fatal(err)
				}
			}
			explicit := name == "explicit close"
			if explicit {
				if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": p.ID()}); err != nil {
					t.Fatal(err)
				}
			} else {
				exitWatched(p)
				go func() {
					<-server.ended
					exits(p)
				}()
				n.stopAtConnectionEnd([]string{p.ID()}, nil)
			}
			conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[{"command":"late task"}]}`))})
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
			if !p.Stopped() {
				t.Fatal("process was not stopped")
			}
			next := assistantNode(t)
			next.home, next.dir = n.home, n.dir // the same computer: the same home and data directory
			recordtest.Load(next.state, hub)
			var woken []string
			next.recoverAssistantTasks(func(id, text string) error {
				if id != p.ID() || !strings.Contains(text, "watch CI") {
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
	hub := map[string]recordtest.Row{lost: {Cwd: identity.AssistantDir(n.home), Tasks: []string{"watch CI until it finishes"}}}
	tasksHub(t, n, hub)
	recordtest.Load(n.state, hub)
	tries := 0
	n.recoverAssistantTasks(func(id, text string) error {
		tries++
		return errors.New("launcher not ready: context deadline exceeded")
	})
	if tries != 1 {
		t.Fatalf("tried to tell it %d times, want 1", tries)
	}
	if st, _ := recordtest.Get(n.state, lost); !slices.Equal(st.Tasks, []string{"watch CI until it finishes"}) {
		t.Fatalf("after a failed tell the node remembers %v", st.Tasks)
	}
	if got := hub[lost].Tasks; !slices.Equal(got, []string{"watch CI until it finishes"}) {
		t.Fatalf("after a failed tell the hub keeps %v", got)
	}

	next := assistantNode(t)            // the next connection loads what the hub kept
	next.home, next.dir = n.home, n.dir // the same computer: the same home and data directory
	tasksHub(t, next, hub)
	recordtest.Load(next.state, hub)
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
	hub := map[string]recordtest.Row{
		lost:    {Cwd: cwd, Tasks: []string{"tail the deploy log"}},
		rearmed: {Cwd: cwd, Tasks: []string{"watch CI until it finishes"}},
	}
	tasksHub(t, n, hub)
	recordtest.Load(n.state, hub)
	told := map[string]int{}
	n.recoverAssistantTasks(func(id, text string) error {
		told[id]++
		if id == rearmed { // the send started its process, which re-armed the watch before the send returned
			p := testProcAt(agentexec.ProcessStart{ID: agentexec.SessionID(id)}, agentexec.ProcessRun{Tasks: []string{"watch CI again"}}, modelExecution{})
			n.publishSession(p)
			n.commitAssistantTasks(p, nodeassistant.TasksTakenOver(n)) // its background_tasks_changed
		}
		return nil
	})
	if told[lost] != 1 || told[rearmed] != 1 || len(told) != 2 {
		t.Fatalf("told %v, want each conversation once", told)
	}
	if st, _ := recordtest.Get(n.state, lost); len(st.Tasks) != 0 || len(hub[lost].Tasks) != 0 {
		t.Fatalf("told, still remembered: node %v, hub %v", st.Tasks, hub[lost].Tasks)
	}
	if st, _ := recordtest.Get(n.state, rearmed); !slices.Equal(st.Tasks, []string{"watch CI again"}) || !slices.Equal(hub[rearmed].Tasks, st.Tasks) {
		t.Fatalf("the re-armed list was lost: node %v, hub %v", st.Tasks, hub[rearmed].Tasks)
	}
	n.recoverAssistantTasks(func(id, text string) error { t.Fatalf("told %s twice", id); return nil })
}
