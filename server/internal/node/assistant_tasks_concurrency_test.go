//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

func TestCodexTaskSyncTimeoutReleasesWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := assistantNode(t)
		p, conn, _, hub := installCodexTaskFixture(t, n)
		exitWatched(p)
		defer exits(p)
		requests := captureCodexTaskRequests(p)
		started := time.Now()
		done := requestTaskSync(conn.Process())
		nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
		select {
		case <-done:
		case <-time.After(nodeassistant.TaskSyncTimeout + time.Second):
			t.Fatal("an unanswered list left task sync blocked")
		}
		if elapsed := time.Since(started); elapsed != nodeassistant.TaskSyncTimeout {
			t.Fatalf("task sync finished after %s, want %s", elapsed, nodeassistant.TaskSyncTimeout)
		}
		assertCodexTaskInventory(t, n, p, hub, []string{"watch CI"}, false, 1)
		if taskReader(p) != nil {
			t.Fatal("timed out list left a worker registered")
		}

		done = requestTaskSync(conn.Process())
		list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
		conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[]}`))})
		awaitCodexTaskSync(t, done)
		assertCodexTaskInventory(t, n, p, hub, nil, true, 2)
	})
}

func waitForTaskGoroutine(t *testing.T, status, frame string) {
	t.Helper()
	waitClosely(t, 5*time.Second, frame, func() bool { return goroutineAt(status, frame) })
}

func TestModeWritePreservesConcurrentCodexTasks(t *testing.T) {
	n := assistantNode(t)
	p, _, _, hub := installCodexTaskFixture(t, n)
	want := []string{"terminal observed while changing modes"}
	writing, release, written, done := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(written)
		n.state.CommitProcessTasks(p.ID(), func(bool) (recordwire.AssistantLaunch, []string, bool, bool) {
			close(writing)
			<-release
			return launchOf(p, p.ID()), want, true, true
		})
	}()
	<-writing
	go func() {
		n.writeModes(p.ID(), "", "plan", "high", true, false)
		close(done)
	}()
	waitForTaskGoroutine(t, "sync.Mutex.Lock", "record.(*Store).SaveModes")
	close(release)
	<-written
	<-done
	st, exists := recordtest.Get(n.state, p.ID())
	saved, persisted := hub[p.ID()]
	if !exists || !persisted {
		t.Fatal("mode write lost the session record")
	}
	for _, row := range []recordtest.Row{st, saved} {
		if !slices.Equal(row.Tasks, want) || row.AppMode != "plan" || !row.AppModeExplicit || row.AppEffort != "high" {
			t.Fatalf("concurrent mode and task writes did not merge: tasks=%v mode=%q explicit=%t effort=%q",
				row.Tasks, row.AppMode, row.AppModeExplicit, row.AppEffort)
		}
	}
}

// Lists reach the record in the order the process took them: a list written after a later one would bring its tasks back.
func TestTheRecordKeepsTheListTheProcessTookLast(t *testing.T) {
	n := assistantNode(t)
	p, _, _, hub := installCodexTaskFixture(t, n)
	for round := range 2000 {
		var reports sync.WaitGroup
		for _, raw := range []string{`[]`, `[{"description":"watch CI"}]`, `[{"description":"build"}]`} {
			reports.Go(func() { _, _, _ = n.recordBackgroundTasksChanged(p, json.RawMessage(raw)) })
		}
		reports.Wait()
		if st, _ := recordtest.Get(n.state, p.ID()); !slices.Equal(st.Tasks, nowOf(p).Tasks) || !slices.Equal(hub[p.ID()].Tasks, nowOf(p).Tasks) {
			t.Fatalf("round %d: the process has %q, its record %q, the hub %q", round, nowOf(p).Tasks, st.Tasks, hub[p.ID()].Tasks)
		}
	}
}

func TestCodexInFlightTaskInventorySurvivesAdoption(t *testing.T) {
	old, next := assistantNode(t), assistantNode(t)
	residentOf(old, next)

	p, conn, _, oldHub := installCodexTaskFixture(t, old)
	nextHub := map[string]recordtest.Row{}
	tasksHub(t, next, nextHub)
	recordtest.Load(next.state, oldHub)
	requests := captureCodexTaskRequests(p)
	done := requestTaskSync(conn.Process())
	list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
	old.handOverAssistants()

	release := recordtest.HoldWrites(old.state)
	defer release()
	conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[{"command":"handover terminal"}]}`))})
	waitForTaskGoroutine(t, "sync.Mutex.Lock", "node.commitTaskRead(")

	adopted := next.takeOverAssistants()
	if len(adopted) != 1 || adopted[0] != p {
		t.Fatalf("adopted %v, want the original process", adopted)
	}
	next.resumeAssistants(adopted)
	release()
	refresh := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
	want := []string{"后台命令：handover terminal"}
	assertCodexTaskInventory(t, next, p, nextHub, want, true, 1)
	conn.Receive(agentexec.CodexMessage{ID: refresh.ID, Error: &nodeproto.CodexError{Code: -32000, Message: "refresh unavailable"}})
	awaitCodexTaskSync(t, done)
	assertCodexTaskInventory(t, next, p, nextHub, want, false, 2)
}

func TestCodexOrdinaryRestartWaitsAndRechecksTaskInventory(t *testing.T) {
	t.Run("waits for Phase 1 list", func(t *testing.T) {
		n := codexTestNode(t)
		withFakeHub(t, n)
		p, conn, _, hub := installCodexTaskFixtureOn(t, n, agentexec.CodexLink{Thread: testThread, Turn: "missed"}, func(v *procNow) {
			v.Cwd, v.Launcher, v.CategoriesKnown = resolved(t, t.TempDir()), "codex", true
			v.Busy, v.Tasks = true, nil
			v.Born = time.Now().Add(-5 * time.Minute) // quiet since
		})
		recordtest.Edit(n.state, p.ID(), func(st *recordtest.Row) bool {
			st.Cwd, st.Launcher = p.StartedWith().Cwd, p.StartedWith().Launcher
			return true
		})
		n.setSessionCategories(p.ID(), &[]string{"finance"}, false)
		requests := captureCodexTaskRequests(p)
		n.reconcileQuietCodexTurn(p, agentexec.QuietTurn{ID: "missed", Out: p.LastOut()})
		list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
		ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
		defer cancel()
		result := make(chan error, 1)
		go func() {
			_, err := n.admitAssistant(ctx, assistantMessage{id: p.ID(), cwd: p.StartedWith().Cwd, launcher: "codex", text: "continue"})
			result <- err
		}()
		waitForTaskGoroutine(t, "[select]", "assistant.(*Process).AwaitTaskSync(")
		conn.Receive(agentexec.CodexMessage{ID: list.ID, Result: agentexec.CodexPayload(json.RawMessage(`{"data":[{"command":"still running"}]}`))})
		select {
		case err := <-result:
			if rpcCode(err) != assistantwire.CodeConversationBusy {
				t.Fatalf("send with a running terminal: %v, want conversation busy", err)
			}
		case <-ctx.Done():
			t.Fatal("send did not resume after the list arrived")
		}
		if codexTaskProcess(n, p.ID()) != p || p.Stopped() {
			t.Fatal("ordinary send replaced Codex while its terminal was still running")
		}
		assertCodexTaskInventory(t, n, p, hub, []string{"后台命令：still running"}, true, 1)
		select {
		case extra := <-requests:
			t.Fatalf("send issued an extra Codex request: %s", extra.Method)
		default:
		}
	})
	t.Run("a new turn entered", func(t *testing.T) {
		n := codexTestNode(t)
		p, _, _, _ := installCodexTaskFixtureOn(t, n, agentexec.CodexLink{Thread: testThread, Turn: "new turn"})
		commitTaskRead(p, 0, []string{}, nil)
		_, revision, err := p.ObservedTasks()
		if err != nil {
			t.Fatal(err)
		}
		if n.detachAssistantForRestart(p, &revision, false) || codexTaskProcess(n, p.ID()) != p {
			t.Fatal("ordinary restart detached Codex after a new turn entered")
		}
	})
	t.Run("checks evidence again at detach", func(t *testing.T) {
		n := codexTestNode(t)
		p, _, _, _ := installCodexTaskFixture(t, n)
		commitTaskRead(p, 0, []string{}, nil)
		_, revision, err := p.ObservedTasks()
		if err != nil {
			t.Fatal(err)
		}
		commitTaskRead(p, revision, []string{}, nil)
		if n.detachAssistantForRestart(p, &revision, false) || codexTaskProcess(n, p.ID()) != p {
			t.Fatal("ordinary restart accepted an obsolete empty revision")
		}
		revision++
		if !n.detachAssistantForRestart(p, &revision, false) || codexTaskProcess(n, p.ID()) != nil {
			t.Fatal("ordinary restart rejected a matching, explicitly empty, idle process")
		}
	})
}

func TestCodexStopLedgerSurvivesKeeperExitBeforeCleanReturns(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		name := "next load"
		if replacement {
			name = "same ID replacement"
		}
		t.Run(name, func(t *testing.T) {
			old, next := codexTestNode(t), codexTestNode(t)
			residentOf(old, next)
			next.home = old.home
			p, conn, _, oldHub := installCodexTaskFixture(t, old)
			exitWatched(p)
			requests := captureCodexTaskRequests(p)
			stopped := make(chan error, 1)
			go func() { stopped <- interruptAssistantEntry(old, p.ID()) }()
			clean := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/clean")
			old.handOverAssistants()
			p.WaitedFor()
			old.detachReaped(p)
			defer exits(p)

			if adopted := next.takeOverAssistants(); len(adopted) != 0 {
				t.Fatalf("adopted already reaped process: %v", adopted)
			}
			want := []string(nil)
			fh := withFakeHub(t, next)
			if replacement {
				want = []string{"replacement terminal"}
				next.processes.Register(p.ID(), "", testProcAt(agentexec.ProcessStart{ID: agentexec.SessionID(p.ID())}, agentexec.ProcessRun{Tasks: want}, modelExecution{}))
			}
			loaded := oldHub[p.ID()]
			if replacement {
				loaded.Tasks = want
			}
			fh.mu.Lock()
			fh.state = map[string]recordtest.Row{p.ID(): loaded}
			fh.mu.Unlock()
			nextHub := map[string]recordtest.Row{p.ID(): loaded}
			tasksHub(t, next, nextHub)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if !next.fetchState(ctx) {
				t.Fatal("next owner failed to load state")
			}
			state, exists := recordtest.Get(next.state, p.ID())
			if !exists || !slices.Equal(state.Tasks, want) || !slices.Equal(nextHub[p.ID()].Tasks, want) {
				t.Errorf("next load kept the wrong tasks: state=%v hub=%v want=%v", state.Tasks, nextHub[p.ID()].Tasks, want)
			}
			next.recoverAssistantTasks(func(id, text string) error {
				t.Errorf("recovered tasks after explicit Stop for %s: %s", id, text)
				return nil
			})
			conn.Receive(agentexec.CodexMessage{ID: clean.ID, Error: &nodeproto.CodexError{Code: -32000, Message: "process exited"}})
			if err := <-stopped; err != nil || !p.Stopped() {
				t.Fatalf("Stop did not finish for the reaped process: %v", err)
			}
			if current := codexTaskProcess(next, p.ID()); replacement && (current == nil || current.Stopped()) {
				t.Fatal("old Stop affected the replacement process")
			}
		})
	}
}
