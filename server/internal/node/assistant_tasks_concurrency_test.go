//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCodexTaskSyncTimeoutReleasesWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := assistantNode(t)
		p, conn, _, hub := installCodexTaskFixture(t, n)
		defer close(p.exited)
		requests := captureCodexTaskRequests(conn)
		started := time.Now()
		done := conn.requestTaskSync()
		nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
		select {
		case <-done:
		case <-time.After(codexTaskSyncTimeout + time.Second):
			t.Fatal("an unanswered list left task sync blocked")
		}
		if elapsed := time.Since(started); elapsed != codexTaskSyncTimeout {
			t.Fatalf("task sync finished after %s, want %s", elapsed, codexTaskSyncTimeout)
		}
		assertCodexTaskInventory(t, n, p, hub, []string{"watch CI"}, false, 1)
		if p.tasksSyncDone != nil {
			t.Fatal("timed out list left a worker registered")
		}

		done = conn.requestTaskSync()
		list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
		conn.receive(codexMessage{ID: list.ID, Result: json.RawMessage(`{"data":[]}`)})
		awaitCodexTaskSync(t, done)
		assertCodexTaskInventory(t, n, p, hub, nil, true, 2)
	})
}

func waitForTaskGoroutine(t *testing.T, status, frame string) {
	t.Helper()
	waitFor(t, frame, func() bool {
		stack := make([]byte, 64<<10)
		for {
			size := runtime.Stack(stack, true)
			if size < len(stack) {
				stack = stack[:size]
				break
			}
			stack = make([]byte, len(stack)*2)
		}
		for goroutine := range strings.SplitSeq(string(stack), "\n\n") {
			header, _, _ := strings.Cut(goroutine, "\n")
			if strings.Contains(header, status) && strings.Contains(goroutine, frame) {
				return true
			}
		}
		return false
	})
}

func TestPersistModesPreservesConcurrentCodexTasks(t *testing.T) {
	n := assistantNode(t)
	p, _, _, hub := installCodexTaskFixture(t, n)
	want := []string{"terminal observed while changing modes"}
	n.state.persistMu.Lock()
	release := sync.OnceFunc(n.state.persistMu.Unlock)
	defer release()
	done := make(chan struct{})
	go func() {
		n.persistModes(p.id, "plan", "high", true)
		close(done)
	}()
	waitForTaskGoroutine(t, "sync.Mutex.Lock", "node.(*Node).persistModes(")
	n.state.updatePersistLocked(p.id, backgroundTaskState(p, want))
	release()
	awaitCodexTaskSync(t, done)
	st, exists := n.state.get(p.id)
	saved, persisted := hub[p.id]
	if !exists || !persisted {
		t.Fatal("mode write lost the session record")
	}
	for _, row := range []sessionState{st, saved} {
		if !slices.Equal(row.Tasks, want) || row.AppMode != "plan" || !row.AppModeExplicit || row.AppEffort != "high" {
			t.Fatalf("concurrent mode and task writes did not merge: tasks=%v mode=%q explicit=%t effort=%q",
				row.Tasks, row.AppMode, row.AppModeExplicit, row.AppEffort)
		}
	}
}

func TestCodexInFlightTaskInventorySurvivesAdoption(t *testing.T) {
	old, next := assistantNode(t), assistantNode(t)
	old.keeperState = newAssistantKeeper()
	next.keeperState = old.keeper()

	p, conn, _, oldHub := installCodexTaskFixture(t, old)
	nextHub := map[string]sessionState{}
	tasksHub(t, next, nextHub)
	next.state.merge(oldHub)
	requests := captureCodexTaskRequests(conn)
	done := conn.requestTaskSync()
	list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
	old.handOverAssistants()

	old.state.persistMu.Lock()
	release := sync.OnceFunc(old.state.persistMu.Unlock)
	defer release()
	conn.receive(codexMessage{ID: list.ID, Result: json.RawMessage(`{"data":[{"command":"handover terminal"}]}`)})
	waitForTaskGoroutine(t, "sync.Mutex.Lock", "node.(*codexConn).commitTaskSync(")

	adopted := next.keeper().adopt(next)
	if len(adopted) != 1 || adopted[0] != p {
		t.Fatalf("adopted %v, want the original process", adopted)
	}
	next.resumeAssistants(adopted)
	release()
	refresh := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
	want := []string{"后台命令：handover terminal"}
	assertCodexTaskInventory(t, next, p, nextHub, want, true, 1)
	conn.receive(codexMessage{ID: refresh.ID, Error: &codexError{Code: -32000, Message: "refresh unavailable"}})
	awaitCodexTaskSync(t, done)
	assertCodexTaskInventory(t, next, p, nextHub, want, false, 2)
}

func TestCodexOrdinaryRestartWaitsAndRechecksTaskInventory(t *testing.T) {
	t.Run("waits for Phase 1 list", func(t *testing.T) {
		n := codexTestNode(t)
		withFakeHub(t, n)
		p, conn, _, hub := installCodexTaskFixture(t, n)
		p.cwd, p.launcher = resolved(t, t.TempDir()), "codex"
		p.categories = sessionCategoriesState{known: true}
		n.state.update(p.id, func(st *sessionState) bool {
			st.Cwd, st.Launcher = p.cwd, p.launcher
			return true
		})
		n.setSessionCategories(p.id, &[]string{"finance"}, false)
		p.mu.Lock()
		p.busy, p.tasks = true, nil
		p.lastOut.Store(int64(-5 * time.Minute))
		p.mu.Unlock()
		conn.mu.Lock()
		conn.turnID = "missed"
		conn.mu.Unlock()
		requests := captureCodexTaskRequests(conn)
		n.reconcileQuietCodexTurn(p, staleCodexTurn{id: "missed", out: p.lastOut.Load()})
		list := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/list")
		ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
		defer cancel()
		result := make(chan error, 1)
		go func() {
			_, err := n.assistantSend(ctx, p.id, p.cwd, "codex", "continue", nil, "", "")
			result <- err
		}()
		waitForTaskGoroutine(t, "[select]", "node.(*codexConn).waitTaskSync(")
		conn.receive(codexMessage{ID: list.ID, Result: json.RawMessage(`{"data":[{"command":"still running"}]}`)})
		select {
		case err := <-result:
			if rpcCode(err) != assistantwire.CodeConversationBusy {
				t.Fatalf("send with a running terminal: %v, want conversation busy", err)
			}
		case <-ctx.Done():
			t.Fatal("send did not resume after the list arrived")
		}
		if codexTaskProcess(n, p.id) != p || p.stopped.Load() {
			t.Fatal("ordinary send replaced Codex while its terminal was still running")
		}
		assertCodexTaskInventory(t, n, p, hub, []string{"后台命令：still running"}, true, 1)
		select {
		case extra := <-requests:
			t.Fatalf("send issued an extra Codex request: %s", extra.Method)
		default:
		}
	})
	t.Run("checks evidence again at detach", func(t *testing.T) {
		n := codexTestNode(t)
		p, conn, _, _ := installCodexTaskFixture(t, n)
		conn.commitTaskSync(0, []string{}, nil)
		_, revision, err := p.observedUpdateTasks()
		if err != nil {
			t.Fatal(err)
		}
		conn.commitTaskSync(revision, []string{}, nil)
		if n.detachAssistantForRestart(p, &revision, false) || codexTaskProcess(n, p.id) != p {
			t.Fatal("ordinary restart accepted an obsolete empty revision")
		}
		revision++
		conn.mu.Lock()
		conn.turnID = "new turn"
		conn.mu.Unlock()
		if n.detachAssistantForRestart(p, &revision, false) || codexTaskProcess(n, p.id) != p {
			t.Fatal("ordinary restart detached Codex after a new turn entered")
		}
		conn.mu.Lock()
		conn.turnID = ""
		conn.mu.Unlock()
		if !n.detachAssistantForRestart(p, &revision, false) || codexTaskProcess(n, p.id) != nil {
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
			old.keeperState = newAssistantKeeper()
			next.keeperState = old.keeper()
			next.home = old.home
			p, conn, _, oldHub := installCodexTaskFixture(t, old)
			requests := captureCodexTaskRequests(conn)
			stopped := make(chan error, 1)
			go func() { stopped <- old.assistantInterrupt(p.id) }()
			clean := nextCodexTaskRequest(t, requests, "thread/backgroundTerminals/clean")
			old.handOverAssistants()
			old.detachReaped(p, p.id, conn.key, nil)
			defer close(p.exited)

			if adopted := next.keeper().adopt(next); len(adopted) != 0 {
				t.Fatalf("adopted already reaped process: %v", adopted)
			}
			want := []string(nil)
			fh := withFakeHub(t, next)
			if replacement {
				want = []string{"replacement terminal"}
				next.processes.Register(p.id, "", &assistantProc{id: p.id, tasks: want})
			}
			loaded := oldHub[p.id]
			if replacement {
				loaded.Tasks = want
			}
			fh.mu.Lock()
			fh.state = map[string]sessionState{p.id: loaded}
			fh.mu.Unlock()
			nextHub := map[string]sessionState{p.id: loaded}
			tasksHub(t, next, nextHub)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if !next.fetchState(ctx) {
				t.Fatal("next owner failed to load state")
			}
			state, exists := next.state.get(p.id)
			if !exists || !slices.Equal(state.Tasks, want) || !slices.Equal(nextHub[p.id].Tasks, want) {
				t.Errorf("next load kept the wrong tasks: state=%v hub=%v want=%v", state.Tasks, nextHub[p.id].Tasks, want)
			}
			next.recoverAssistantTasks(func(id, text string) error {
				t.Errorf("recovered tasks after explicit Stop for %s: %s", id, text)
				return nil
			})
			conn.receive(codexMessage{ID: clean.ID, Error: &codexError{Code: -32000, Message: "process exited"}})
			if err := <-stopped; err != nil || !p.stopped.Load() {
				t.Fatalf("Stop did not finish for the reaped process: %v", err)
			}
			if current := codexTaskProcess(next, p.id); replacement && (current == nil || current.stopped.Load()) {
				t.Fatal("old Stop affected the replacement process")
			}
		})
	}
}
