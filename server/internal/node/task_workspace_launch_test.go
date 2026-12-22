//go:build !node_shard || node_session

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

func TestOrcaBackendWorkspaceLaunchCwd(t *testing.T) {
	for _, tc := range []struct {
		name          string
		mismatch      bool
		confirmClose  bool
		rootContainer bool
	}{
		{name: "foreground directory"},
		{name: "confirmed close allows retry", mismatch: true, confirmClose: true},
		{name: "unconfirmed close blocks retry", mismatch: true, rootContainer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, _, o, procs, home := orcaNode(t)
			home = moveHome(t, n, home)
			n.shellSettled, n.readyPoll = true, time.Millisecond
			n.claudeStart, n.claudeReady = 5*time.Second, 5*time.Second
			h := n.hosts.Get(host.Orca).(*orcaHost)
			req := taskworkspace.Request{WorkspaceID: "ws_orca", OperationID: "op_orca", UseID: "launch_orca",
				Plan: workspacePlan(t, home, repository.LayoutContainer)}
			root := req.Plan.RootPath
			if ready := workspaceCall(t, n, "prepare", req); ready.State != "ready" {
				t.Fatal(ready.Error, ready.State)
			}
			if record := workspaceCall(t, n, "acquire", req); record.Error != nil {
				t.Fatal(record.Error)
			}

			container := mkdir(t, filepath.Join(home, "orca-container"))
			if tc.rootContainer {
				container = root
			}
			other := mkdir(t, filepath.Join(home, "other-directory"))
			const tree, tab, leaf, handle = "wt-orca", "tab-orca", "leaf-orca", "handle-orca"
			const pane = tab + ":" + leaf
			const retryID = "0e000000-0000-4000-8000-000000000021"
			o.SetWorktrees(orcarttest.Worktree(tree, container, "refs/heads/main", orcarttest.Agent(pane, "claude", "done")))
			o.SetScreen(handle, screenFixture(t, "claude-2.1.312-empty-162.txt"))
			writeClaudePID(t, home, 4242, startID)
			writeClaudePID(t, home, 4343, retryID)
			o.Handle("terminal.create", func(map[string]any) any {
				term := orcarttest.Terminal(handle, tab, leaf, tree, container, "refs/heads/main", "Agent", "")
				o.SetTerminals(term)
				cwd, pid := root, 4242
				if o.Count("terminal.create") > 1 {
					pid = 4343
				} else if tc.mismatch {
					cwd = other
				}
				procs.set(pane, orcaProc{pid: pid, agent: "claude", cwd: cwd})
				h.mu.Lock()
				h.procsAt = time.Time{}
				h.mu.Unlock()
				return map[string]any{"terminal": term}
			})
			o.Handle("terminal.close", func(map[string]any) any {
				if tc.confirmClose {
					o.SetTerminals()
					procs.set(pane)
				}
				return map[string]any{"close": map[string]any{"handle": handle, "ptyKilled": tc.confirmClose}}
			})
			start := func(id string) map[string]any {
				t.Helper()
				out, err := request(t, n, devicewire.MethodStartBackendSession, map[string]any{
					"backend_workspace": req, "cwd": root, "session_id": id,
				})
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			assertSession := func(out map[string]any, id string) {
				t.Helper()
				session, _ := out["session"].(map[string]any)
				if session["session_id"] != id || session["cwd"] != root || session["workspace_id"] != tree {
					t.Fatalf("want session %s in checkout %q and Orca worktree %q, got %v", id, root, tree, out)
				}
			}
			assertProblem := func(out map[string]any, code string) {
				t.Helper()
				problem, _ := out["error"].(map[string]any)
				if problem["code"] != code {
					t.Fatalf("want %s, got %v", code, out)
				}
			}
			first := start(startID)
			if !tc.mismatch {
				assertSession(first, startID)
				a, err := h.Agent(t.Context(), host.PaneRef{Kind: host.Orca, ID: pane})
				if err != nil || a.Cwd != container || a.ForegroundCwd != root {
					t.Fatalf("Orca attribution: %+v, %v", a, err)
				}
				if got := n.sessionFor(retryID, *a); got.Cwd != container {
					t.Fatalf("ordinary Orca session reports %q, want %q", got.Cwd, container)
				}
				st, _ := n.state.get(startID)
				st.OrcaBackendWorkspace = false // the hub carries no copy of the marker
				restored := map[string]sessionState{startID: st, retryID: st}
				n.restoreBackendOrcaStarts(restored)
				if !restored[startID].OrcaBackendWorkspace || restored[retryID].OrcaBackendWorkspace {
					t.Fatalf("restored Orca directory scope: %v", restored)
				}
				assertSession(start(retryID), startID)
				if o.Count("terminal.create") != 1 || o.Count("terminal.close") != 0 {
					t.Fatalf("live retry changed terminal: %v", o.Trace("terminal.create", "terminal.close"))
				}
				return
			}
			assertProblem(first, "result_mismatch")
			if o.Count("terminal.close") != 1 {
				t.Fatalf("expected one close attempt, got %v", o.Trace("terminal.close"))
			}
			receipt := workspaceCall(t, n, "inspect", req)
			if tc.confirmClose {
				if receipt.Launch != nil {
					t.Fatalf("closed mismatch kept a launch receipt: %+v", receipt.Launch)
				}
				if _, lock, err := n.localWorkspace().PinBackendSession(t.Context(), startID, root, true); err == nil {
					if lock != nil {
						lock.Close()
					}
					t.Fatal("old session can reopen the released launch")
				}
				assertSession(start(retryID), retryID)
				if o.Count("terminal.create") != 2 {
					t.Fatal("confirmed close did not allow a fresh start")
				}
			} else {
				if receipt.Launch == nil || receipt.Launch.SessionID != startID {
					t.Fatalf("unconfirmed close lost its session receipt: %+v", receipt.Launch)
				}
				assertProblem(start(retryID), "operation_unknown")
				if o.Count("terminal.create") != 1 {
					t.Fatal("unconfirmed close authorized a duplicate start")
				}
			}
		})
	}
}

func TestBackendWorkspaceLaunchAndRepositoryRouting(t *testing.T) {
	for _, tc := range []struct {
		name     string
		layout   repository.Layout
		branches []string
		local    bool
	}{
		{name: "root", layout: repository.LayoutRoot, branches: []string{"trunk"}},
		{name: "container", layout: repository.LayoutContainer, branches: []string{"trunk", "develop"}},
		{name: "no repositories", layout: repository.LayoutContainer},
		{name: "local dispatch", layout: repository.LayoutRoot, local: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, home, runtimeHost := piHerdrNode(t)
			// A workspace root may not pass through a symlink (managedworkspace.NoLinks), and macOS keeps t.TempDir() behind
			// /var: take the home resolved, as workspaceTemp does for the other backend workspace tests.
			home = moveHome(t, n, home)
			var urls []string
			for _, branch := range tc.branches {
				urls = append(urls, workspaceRemote(t, branch))
			}
			var plan workspacenaming.Plan
			if tc.local {
				source := localWorkspaceSource(t, n, workspaceRemote(t, "trunk"), "")
				plan = localWorkspacePlan(t, n, source, "")
			} else {
				plan = workspacePlan(t, home, tc.layout, urls...)
			}
			req := taskworkspace.Request{WorkspaceID: "ws_example", OperationID: "op_example", UseID: "launch_example", Plan: plan, TaskDispatch: tc.local}
			root := req.Plan.RootPath
			ready := workspaceCall(t, n, "prepare", req)
			if ready.State != "ready" {
				t.Fatal(ready.Error, ready.State)
			}
			params := map[string]any{"backend_workspace": req, "cwd": root, "session_id": startID}
			if tc.local {
				params["task_id"], params["workspace_label"] = "todo_example", "Example task"
			}
			start := func() map[string]any {
				t.Helper()
				out, err := request(t, n, devicewire.MethodStartBackendSession, params)
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			if got := start(); got["error"] == nil {
				t.Fatalf("unclaimed start: %v", got)
			}
			if r := workspaceCall(t, n, "acquire", req); r.Error != nil {
				t.Fatal(r.Error)
			}
			params["cwd"] = home
			if got := start(); got["error"] == nil {
				t.Fatalf("accepted another cwd: %v", got)
			}
			params["cwd"] = root
			params["host"] = "missing-engine"
			if _, err := request(t, n, devicewire.MethodStartBackendSession, params); err == nil {
				t.Fatal("unknown engine accepted")
			}
			if failed := workspaceCall(t, n, "inspect", req); failed.State != "ready" || failed.Launch != nil {
				t.Fatal("pre-dispatch failure changed ready workspace", failed.State, failed.Launch)
			}
			delete(params, "host")
			f.reply("workspace.create", map[string]any{"workspace": map[string]any{"workspace_id": "w-task", "label": "Example"}, "tab": map[string]any{"tab_id": "w-task:t1"}, "root_pane": map[string]any{"pane_id": "w-task:p1"}})
			startHerdr(f, "w-task:p1", proto.StatusIdle)
			f.reply("agent.get", map[string]any{"agent": map[string]any{"agent": "claude", "agent_status": proto.StatusIdle, "pane_id": "w-task:p1", "tab_id": "w-task:t1", "workspace_id": "w-task", "cwd": root}})
			f.setScreen("w-task:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"))
			got := start()
			session, ok := got["session"].(map[string]any)
			if !ok || session["cwd"] != root || session["session_id"] != startID {
				t.Fatalf("unexpected start: %v", got)
			}
			if tc.local {
				space, ok := got["task_workspace"].(map[string]any)
				if !ok || space["workspace_id"] != "w-task" || space["task_id"] != "todo_example" {
					t.Fatal("local dispatch lost leader terminal placement", got)
				}
			}
			creates := f.trace("workspace.create")
			if len(creates) != 1 || !strings.Contains(creates[0], root) || len(f.trace("worktree.create")) != 0 {
				t.Fatalf("native placement: %v", creates)
			}
			receipt := workspaceCall(t, n, "inspect", req)
			if receipt.Launch == nil || receipt.Launch.SessionID != startID || receipt.Launch.UseID != req.UseID {
				t.Fatalf("wrong receipt: %v", receipt.Launch)
			}
			start()
			if len(f.trace("workspace.create")) != 1 {
				t.Fatal("duplicate engine launch")
			}
			if r := workspaceCall(t, n, "release", req); r.Error == nil {
				t.Fatal("released without evidence of stop")
			}
			if r := workspaceCall(t, n, "cleanup", req); r.State != "ready" || r.Error == nil || r.Error.Code != "worktree_in_use" {
				t.Fatal("cleanup did not preserve the active workspace", r.State, r.Error)
			}
			if err := n.localWorkspace().GuardBackendDeletion(root); err == nil {
				t.Fatal("native cleanup can remove the backend root")
			}
			for _, repo := range ready.Repositories {
				workspaceGit(t, repo.Path, "config", "user.name", "Example")
				workspaceGit(t, repo.Path, "config", "user.email", "me@example.com")
				name := repo.RepoID + ".txt"
				if err := os.WriteFile(filepath.Join(repo.Path, name), []byte("local work"), 0600); err != nil {
					t.Fatal(err)
				}
				target := map[string]any{"backend_workspace_id": req.WorkspaceID, "repo_id": repo.RepoID, "paths": []string{name}, "message": "Update " + repo.RepoID}
				for _, verb := range []string{"stage", "commit"} {
					if got, err := request(t, n, "git.backend."+verb, target); err != nil || got["ok"] == false {
						t.Fatal(verb, got, err)
					}
				}
				if msg := strings.TrimSpace(workspaceGit(t, repo.Path, "log", "-1", "--format=%s")); msg != "Update "+repo.RepoID {
					t.Fatal(msg)
				}
			}
			if _, err := request(t, n, "git.backend.status", map[string]any{"backend_workspace_id": req.WorkspaceID, "repo_id": "absent", "cwd": root}); err == nil {
				t.Fatal("fell back to first repository")
			}
			n.state.stopped(startID, proto.StopTaskCompleted)
			if r := workspaceCall(t, n, "release", req); r.Error != nil || r.Launch != nil {
				t.Fatal("confirmed stop did not release", r.Error, r.Launch)
			}
			if _, err := request(t, n, "session.start", map[string]any{"resume_session_id": startID, "cwd": root}); err == nil {
				t.Fatal("retired session reopened a released checkout")
			}
			if len(ready.Repositories) == 0 {
				if r := workspaceCall(t, n, "cleanup", req); r.State != "removed" || r.Error != nil {
					t.Fatal("stopped workspace was not removed", r.State, r.Error)
				}
				return
			}
			req.UseID = "launch_next"
			if r := workspaceCall(t, n, "acquire", req); r.Error != nil {
				t.Fatal("could not reuse ready checkout", r.Error)
			}
			if err := n.useEngine(t.Context(), proto.EnginePaseo); err != nil {
				t.Fatal(err)
			}
			hello := paseoEngineHello()
			hello["caps"].(map[string]any)["backend_workspace_root"] = !tc.local
			rt := dialRuntimeAt(t, runtimeHost.path, hello)
			rt.mu.Lock()
			rt.answer = func(method string, raw json.RawMessage) (any, error) {
				if method == "session.start" {
					var input struct {
						Cwd  string `json:"cwd"`
						Root bool   `json:"backend_workspace_root"`
					}
					if err := json.Unmarshal(raw, &input); err != nil || input.Root == tc.local || input.Cwd != root {
						return nil, os.ErrInvalid
					}
				}
				return map[string]any{"session": map[string]any{"session_id": "paseo-next", "status": "idle", "cwd": root}}, nil
			}
			rt.mu.Unlock()
			params["backend_workspace"], params["host"], params["launcher"] = req, "paseo", "paseo-claude"
			delete(params, "session_id")
			switched := start()
			actual, ok := switched["session"].(map[string]any)
			if !ok || actual["session_id"] != "paseo-next" || actual["cwd"] != root || len(rt.got("session.start")) != 1 {
				t.Fatal("switch failed", switched)
			}
			for _, repo := range ready.Repositories {
				if msg := strings.TrimSpace(workspaceGit(t, repo.Path, "log", "-1", "--format=%s")); msg != "Update "+repo.RepoID {
					t.Fatal("switch reset repository", msg)
				}
			}
		})
	}
}

func TestBackendWorkspaceSameUseRetryRecoversConfirmedStop(t *testing.T) {
	n, f, home, _ := piHerdrNode(t)
	home = moveHome(t, n, home)
	source := localWorkspaceSource(t, n, workspaceRemote(t, "trunk"), "")
	plan := localWorkspacePlan(t, n, source, "")
	req := taskworkspace.Request{WorkspaceID: "ws_retry", OperationID: "op_retry", UseID: "launch_slot", Plan: plan, TaskDispatch: true}
	root := req.Plan.RootPath
	if ready := workspaceCall(t, n, "prepare", req); ready.State != "ready" {
		t.Fatal(ready.Error, ready.State)
	}
	if r := workspaceCall(t, n, "acquire", req); r.Error != nil {
		t.Fatal(r.Error)
	}
	f.reply("workspace.create", map[string]any{"workspace": map[string]any{"workspace_id": "w-task", "label": "Example"}, "tab": map[string]any{"tab_id": "w-task:t1"}, "root_pane": map[string]any{"pane_id": "w-task:p1"}})
	startHerdr(f, "w-task:p1", proto.StatusIdle)
	f.reply("agent.get", map[string]any{"agent": map[string]any{"agent": "claude", "agent_status": proto.StatusIdle, "pane_id": "w-task:p1", "tab_id": "w-task:t1", "workspace_id": "w-task", "cwd": root}})
	f.setScreen("w-task:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"))

	startWith := func(sessionID string) map[string]any {
		t.Helper()
		params := map[string]any{
			"backend_workspace": req, "cwd": root, "session_id": sessionID,
			"task_id": "todo_retry", "workspace_label": "Example retry",
		}
		out, err := request(t, n, devicewire.MethodStartBackendSession, params)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	first := startWith(startID)
	session, ok := first["session"].(map[string]any)
	if !ok || session["session_id"] != startID {
		t.Fatalf("first launch failed: %v", first)
	}

	// While live, retrying the same use reconciles the existing session without launching a second one.
	f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(startID, proto.StatusIdle, "w-task:p1", "w-task:t1", "w-task", root, "Example")}, nil))
	same := startWith("retry-second-session")
	if got, _ := same["session"].(map[string]any); got["session_id"] != startID {
		t.Fatalf("live same-use retry did not return existing session: %v", same)
	}
	if len(f.trace("workspace.create")) != 1 {
		t.Fatalf("live same-use retry launched duplicate workspace: %v", f.trace("workspace.create"))
	}

	// Once the prior launch is positively confirmed stopped, retrying the same use clears the stale Launch
	// receipt and launches a fresh session instead of looping on task_workspace_operation_unknown.
	n.state.stopped(startID, proto.StopTaskCompleted)
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	f.reply("workspace.create", map[string]any{"workspace": map[string]any{"workspace_id": "w-task-2", "label": "Example 2"}, "tab": map[string]any{"tab_id": "w-task-2:t1"}, "root_pane": map[string]any{"pane_id": "w-task-2:p1"}})
	startHerdr(f, "w-task-2:p1", proto.StatusIdle)
	f.reply("agent.get", map[string]any{"agent": map[string]any{"agent": "claude", "agent_status": proto.StatusIdle, "pane_id": "w-task-2:p1", "tab_id": "w-task-2:t1", "workspace_id": "w-task-2", "cwd": root}})
	f.setScreen("w-task-2:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"))

	const retryID = "22222222-2222-4222-8222-222222222222"
	second := startWith(retryID)
	if got, ok := second["session"].(map[string]any); !ok || got["session_id"] != retryID {
		t.Fatalf("same-use retry after confirmed stop failed: %v", second)
	}

	// Simulate an unconfirmed Launch receipt with only ExpectedSessionID (e.g. failure after BeforeDispatch).
	n.state.stopped(retryID, proto.StopTaskCompleted)
	if r := workspaceCall(t, n, "release", req); r.Error != nil || r.Launch != nil {
		t.Fatalf("release after stop: %+v", r)
	}
	if r := workspaceCall(t, n, "acquire", req); r.Error != nil {
		t.Fatal(r.Error)
	}
	receiptPath := filepath.Join(n.dir, "task-workspaces", taskworkspace.Hash(req.WorkspaceID), "receipt.json")
	raw, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatal(err)
	}
	var journal workspaceJournal
	if err := json.Unmarshal(raw, &journal); err != nil {
		t.Fatal(err)
	}
	const expectedOnly = "33333333-3333-4333-8333-333333333333"
	journal.Launch = &taskworkspace.Launch{UseID: req.UseID, ExpectedSessionID: expectedOnly, TaskDispatch: true}
	if err := localws.WriteReceipt(receiptPath, &journal); err != nil {
		t.Fatal(err)
	}

	// Uncertain ExpectedSessionID must stay fail-closed on both start and release.
	uncertain := startWith("44444444-4444-4444-8444-444444444444")
	if errObj, _ := uncertain["error"].(map[string]any); errObj["code"] != "operation_unknown" {
		t.Fatalf("uncertain ExpectedSessionID did not fail closed: %v", uncertain)
	}
	if r := workspaceCall(t, n, "release", req); r.Error == nil || r.Error.Code != "worktree_in_use" {
		t.Fatalf("uncertain ExpectedSessionID released early: %+v", r)
	}

	// Once ExpectedSessionID is positively confirmed stopped, release succeeds cleanly.
	n.state.put(expectedOnly, sessionState{StopCause: proto.StopTaskCompleted})
	if r := workspaceCall(t, n, "release", req); r.Error != nil || r.Launch != nil {
		t.Fatalf("confirmed stopped ExpectedSessionID did not release: %+v", r)
	}
}

func TestBackendWorkspaceCodexStartupFailureRecoveryAndFailClosed(t *testing.T) {
	t.Run("unprepared codex confirmed close clears launch and allows launcher switch retry", func(t *testing.T) {
		n, f, home, runtimeHost := piHerdrNode(t)
		home = moveHome(t, n, home)
		n.shellSettled, n.readyPoll = true, time.Millisecond
		withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})

		source := localWorkspaceSource(t, n, workspaceRemote(t, "trunk"), "")
		plan := localWorkspacePlan(t, n, source, "")
		req := taskworkspace.Request{
			WorkspaceID:  "ws_codex_unprep",
			OperationID:  "op_codex_unprep",
			UseID:        "launch_codex_unprep",
			Plan:         plan,
			TaskDispatch: true,
		}
		root := req.Plan.RootPath
		if ready := workspaceCall(t, n, "prepare", req); ready.State != "ready" {
			t.Fatalf("prepare: %s %v", ready.State, ready.Error)
		}
		if acq := workspaceCall(t, n, "acquire", req); acq.Error != nil {
			t.Fatalf("acquire: %v", acq.Error)
		}

		f.reply("workspace.create", map[string]any{
			"workspace": map[string]any{"workspace_id": "w-codex", "label": "Codex"},
			"tab":       map[string]any{"tab_id": "w-codex:t1"},
			"root_pane": map[string]any{"pane_id": "w-codex:p1"},
		})
		f.after(func(c herdrCall) {
			if c.Method == "pane.send_input" && str(c.Params["pane_id"]) == "w-codex:p1" {
				f.setScreen("w-codex:p1", codexStartError+" codex not found in PATH\n$ ")
			}
		})

		_, err := request(t, n, devicewire.MethodStartBackendSession, map[string]any{
			"backend_workspace": req,
			"cwd":               root,
			"launcher":          "codex",
			"prompt":            "investigate",
			"task_id":           "todo_codex_unprep",
			"workspace_label":   "Codex unprepared",
		})
		if err == nil || !strings.Contains(err.Error(), "codex not found in PATH") {
			t.Fatalf("want codex startup error, got %v", err)
		}
		if len(f.trace("tab.close")) != 1 {
			t.Fatalf("expected failed codex tab to close once, got %v", f.trace("tab.close"))
		}
		if insp := workspaceCall(t, n, "inspect", req); insp.Launch != nil {
			t.Fatalf("confirmed closed codex failure kept Launch receipt: %+v", insp.Launch)
		}
		emptyIndex := filepath.Join(n.dir, "task-workspaces", "sessions", taskworkspace.Hash("")+".json")
		if _, statErr := os.Stat(emptyIndex); !os.IsNotExist(statErr) {
			t.Fatalf("empty session ID was written to session index: %v", statErr)
		}

		// Immediate same-use retry switching launchers (e.g. codex -> agy) succeeds cleanly.
		hello := map[string]any{
			"runtime":   "agy",
			"label":     "Antigravity",
			"agent":     "agy",
			"launchers": []map[string]any{{"name": "agy", "agent": "agy"}},
			"caps":      map[string]any{"start": true, "backend_workspace_root": true},
		}
		rt := dialRuntimeAt(t, runtimeHost.path, hello)
		t.Cleanup(func() { _ = rt.conn.Close() })
		rt.mu.Lock()
		rt.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.start" {
				return map[string]any{"session": map[string]any{"session_id": "agy-retry-1", "status": "working", "cwd": root}}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		rt.mu.Unlock()

		retried, err := request(t, n, devicewire.MethodStartBackendSession, map[string]any{
			"backend_workspace": req,
			"cwd":               root,
			"launcher":          "agy",
			"host":              "agy",
			"prompt":            "investigate",
			"task_id":           "todo_codex_unprep",
			"workspace_label":   "Codex unprepared",
		})
		if err != nil {
			t.Fatalf("immediate retry after confirmed close failed: %v", err)
		}
		sess, ok := retried["session"].(map[string]any)
		if !ok || sess["session_id"] != "agy-retry-1" {
			t.Fatalf("unexpected retry result: %v", retried)
		}
	})

	t.Run("unprepared codex failed close stays fail-closed with operation_unknown", func(t *testing.T) {
		n, f, home, _ := piHerdrNode(t)
		home = moveHome(t, n, home)
		n.shellSettled, n.readyPoll = true, time.Millisecond
		withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})

		source := localWorkspaceSource(t, n, workspaceRemote(t, "trunk"), "")
		plan := localWorkspacePlan(t, n, source, "")
		req := taskworkspace.Request{
			WorkspaceID:  "ws_codex_failclosed",
			OperationID:  "op_codex_failclosed",
			UseID:        "launch_codex_failclosed",
			Plan:         plan,
			TaskDispatch: true,
		}
		root := req.Plan.RootPath
		if ready := workspaceCall(t, n, "prepare", req); ready.State != "ready" {
			t.Fatalf("prepare: %s %v", ready.State, ready.Error)
		}
		if acq := workspaceCall(t, n, "acquire", req); acq.Error != nil {
			t.Fatalf("acquire: %v", acq.Error)
		}

		f.reply("workspace.create", map[string]any{
			"workspace": map[string]any{"workspace_id": "w-codex-fc", "label": "Codex"},
			"tab":       map[string]any{"tab_id": "w-codex-fc:t1"},
			"root_pane": map[string]any{"pane_id": "w-codex-fc:p1"},
		})
		f.reply("tab.close", herdrFail{Code: "unavailable", Message: "terminal unavailable"})
		f.after(func(c herdrCall) {
			if c.Method == "pane.send_input" && str(c.Params["pane_id"]) == "w-codex-fc:p1" {
				f.setScreen("w-codex-fc:p1", codexStartError+" codex not found in PATH\n$ ")
			}
		})

		first, err := request(t, n, devicewire.MethodStartBackendSession, map[string]any{
			"backend_workspace": req,
			"cwd":               root,
			"launcher":          "codex",
			"prompt":            "investigate",
			"task_id":           "todo_codex_fc",
			"workspace_label":   "Codex failclosed",
		})
		if err != nil {
			t.Fatalf("unexpected rpc err: %v", err)
		}
		errObj, _ := first["error"].(map[string]any)
		reason, _ := errObj["reason"].(string)
		if errObj["code"] != "operation_unknown" || !strings.HasPrefix(reason, proto.CodeAgentStartStalled+":") || !strings.Contains(reason, "terminal unavailable") {
			t.Fatalf("expected fail-closed operation_unknown with stalled reason, got %v", first)
		}
		if insp := workspaceCall(t, n, "inspect", req); insp.Launch == nil {
			t.Fatal("failed close cleared Launch receipt")
		}
		second, err := request(t, n, devicewire.MethodStartBackendSession, map[string]any{
			"backend_workspace": req,
			"cwd":               root,
			"launcher":          "codex",
			"prompt":            "investigate",
			"task_id":           "todo_codex_fc",
			"workspace_label":   "Codex failclosed",
		})
		if err != nil {
			t.Fatalf("unexpected rpc err on retry: %v", err)
		}
		if errObj2, _ := second["error"].(map[string]any); errObj2["code"] != "operation_unknown" {
			t.Fatalf("retry after failed close must fail closed with operation_unknown, got %v", second)
		}
		if len(f.trace("workspace.create")) != 1 {
			t.Fatalf("failed close authorized duplicate workspace creation: %v", f.trace("workspace.create"))
		}
	})

	t.Run("RejectLaunch empty ID skips session index and pinned resume stays intact", func(t *testing.T) {
		n, _, home, _ := piHerdrNode(t)
		home = moveHome(t, n, home)
		source := localWorkspaceSource(t, n, workspaceRemote(t, "trunk"), "")
		plan := localWorkspacePlan(t, n, source, "")
		req := taskworkspace.Request{
			WorkspaceID:  "ws_reject_empty",
			OperationID:  "op_reject_empty",
			UseID:        "launch_reject_empty",
			Plan:         plan,
			TaskDispatch: true,
		}
		if ready := workspaceCall(t, n, "prepare", req); ready.State != "ready" {
			t.Fatalf("prepare: %s %v", ready.State, ready.Error)
		}
		if acq := workspaceCall(t, n, "acquire", req); acq.Error != nil {
			t.Fatalf("acquire: %v", acq.Error)
		}
		e, lock, err := n.localWorkspace().LockBackendReceipt(req.WorkspaceID, "start", "")
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()

		b := e.Launch(req.UseID, true, false)
		if err := b.BeforeDispatch(""); err != nil {
			t.Fatal(err)
		}
		// Unclosed rejection with empty ID leaves Launch intact and writes no empty index.
		if err := e.RejectLaunch("", false); err != nil {
			t.Fatal(err)
		}
		if e.RecordedLaunch() == nil {
			t.Fatal("unclosed RejectLaunch cleared Launch")
		}
		// Confirmed close with empty ID clears Launch and writes no empty index.
		if err := b.ClearConfirmedClosedLaunch(""); err != nil {
			t.Fatal(err)
		}
		if e.RecordedLaunch() != nil {
			t.Fatalf("confirmed close kept Launch: %+v", e.RecordedLaunch())
		}
		emptyIndex := filepath.Join(n.dir, "task-workspaces", "sessions", taskworkspace.Hash("")+".json")
		if _, statErr := os.Stat(emptyIndex); !os.IsNotExist(statErr) {
			t.Fatalf("empty session ID was indexed: %v", statErr)
		}

		// Pinned resume must never clear an existing committed Launch receipt.
		if err := b.BeforeDispatch(startID); err != nil {
			t.Fatal(err)
		}
		if err := e.RecordLaunchSession(startID); err != nil {
			t.Fatal(err)
		}
		pinned := e.Launch(req.UseID, true, true)
		if err := pinned.ClearConfirmedClosedLaunch(startID); err != nil {
			t.Fatal(err)
		}
		if e.RecordedLaunch() == nil || e.RecordedLaunch().SessionID != startID {
			t.Fatalf("pinned resume cleared committed launch: %+v", e.RecordedLaunch())
		}
	})
}

func TestBackendWorkspaceLaunchStoppedRecoveryAndFailClosed(t *testing.T) {
	setupWorkspace := func(t *testing.T, wsID, opID, useID string) (*Node, *fakeHerdr, *RuntimeHost, taskworkspace.Request) {
		t.Helper()
		n, f, home, rh := piHerdrNode(t)
		home = moveHome(t, n, home)
		plan := workspacePlan(t, home, repository.LayoutContainer)
		req := taskworkspace.Request{
			WorkspaceID:  wsID,
			OperationID:  opID,
			UseID:        useID,
			Plan:         plan,
			TaskDispatch: true,
		}
		if ready := workspaceCall(t, n, "prepare", req); ready.State != "ready" {
			t.Fatalf("prepare: %s %v", ready.State, ready.Error)
		}
		if acq := workspaceCall(t, n, "acquire", req); acq.Error != nil {
			t.Fatalf("acquire: %v", acq.Error)
		}
		return n, f, rh, req
	}

	writeLaunch := func(t *testing.T, n *Node, req taskworkspace.Request, launch *taskworkspace.Launch) {
		t.Helper()
		path := filepath.Join(n.dir, "task-workspaces", taskworkspace.Hash(req.WorkspaceID), "receipt.json")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var journal workspaceJournal
		if err := json.Unmarshal(raw, &journal); err != nil {
			t.Fatal(err)
		}
		journal.Launch = launch
		if err := localws.WriteReceipt(path, &journal); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("runtime session vanished after restart releases and allows cleanup", func(t *testing.T) {
		n, f, rh, req := setupWorkspace(t, "ws_rt_gone", "op_rt_gone", "launch_rt_gone")
		f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
		const sid = "agy-11111111-2222-4333-8444-555555555555"
		writeLaunch(t, n, req, &taskworkspace.Launch{UseID: req.UseID, SessionID: sid, TaskDispatch: true})

		prevProbe := agyPresenceLockProbe
		probeState := agyLockMissing
		agyPresenceLockProbe = func(string) agyLockState { return probeState }
		t.Cleanup(func() { agyPresenceLockProbe = prevProbe })

		// Owning runtime not connected yet: must stay fail-closed.
		if r := workspaceCall(t, n, "release", req); r.Error == nil || r.Error.Code != "worktree_in_use" {
			t.Fatalf("disconnected runtime released checkout: %+v", r)
		}

		// Runtime connects without pushing its initial session list yet: must stay fail-closed.
		hello := map[string]any{
			"runtime": "agy",
			"name":    "Antigravity",
			"agent":   "agy",
			"version": "test",
			"caps":    map[string]any{"start": true, "send": true, "interrupt": true, "close": true},
		}
		rt := dialRuntimeAt(t, rh.path, hello)
		probeResult := error(&rpc.Error{Code: codeNotFound, Message: "session not found"})
		setRuntimeAnswer(rt, func(method string, _ json.RawMessage) (any, error) {
			if method == "session.items" {
				if probeResult != nil {
					return nil, probeResult
				}
				return map[string]any{"items": []any{}}, nil
			}
			return map[string]any{"ok": true}, nil
		})
		if r := workspaceCall(t, n, "release", req); r.Error == nil || r.Error.Code != "worktree_in_use" {
			t.Fatalf("unlisted runtime released checkout: %+v", r)
		}

		// Runtime pushes initial empty list (sessionsListed=true).
		if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "runtime listed sessions", func() bool { return n.runtimes.hasListedRuntimePrefix(sid) })

		// Aged-out session still answered by runtime must stay fail-closed.
		probeResult = nil
		if r := workspaceCall(t, n, "release", req); r.Error == nil || r.Error.Code != "worktree_in_use" {
			t.Fatalf("aged-out runtime session released checkout: %+v", r)
		}

		// Presence lock held locally must veto release even when runtime says not_found.
		probeResult = &rpc.Error{Code: codeNotFound, Message: "session not found"}
		probeState = agyLockHeld
		if r := workspaceCall(t, n, "release", req); r.Error == nil || r.Error.Code != "worktree_in_use" {
			t.Fatalf("locally held presence lock released checkout: %+v", r)
		}
		probeState = agyLockMissing

		// Runtime confirms not_found and no local hold exists: release and cleanup succeed.
		if r := workspaceCall(t, n, "release", req); r.Error != nil || r.Launch != nil || len(r.Uses) != 0 {
			t.Fatalf("confirmed missing runtime session did not release: %+v", r)
		}
		if r := workspaceCall(t, n, "cleanup", req); r.Error != nil || r.State != "removed" {
			t.Fatalf("cleanup after stale runtime release failed: %+v", r)
		}
	})

	for _, reply := range []string{"evicted", "missing", "open", "closed"} {
		t.Run("known runtime session "+reply, func(t *testing.T) {
			n, f, rh, req := setupWorkspace(t, "ws_rt_known", "op_rt_known", "launch_rt_known")
			f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
			const sid = "paseo-session-01"
			writeLaunch(t, n, req, &taskworkspace.Launch{UseID: req.UseID, SessionID: sid, TaskDispatch: true})
			rt := dialRuntimeAt(t, rh.path, paseoEngineHello())
			setRuntimeAnswer(rt, func(method string, _ json.RawMessage) (any, error) {
				if method == "session.items" && (reply == "missing" || reply == "evicted") {
					return nil, &rpc.Error{Code: codeNotFound, Message: "not found"}
				}
				return map[string]any{"closed": reply == "closed"}, nil
			})
			publish := func(rows ...proto.Session) {
				if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": rows}); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "runtime session list", func() bool {
					h, _, known := n.runtimes.belongs(sid)
					if !known || h == nil {
						return false
					}
					row, listed := h.row(sid)
					return !listed && len(rows) == 0 || listed && len(rows) == 1 && row.Status == rows[0].Status
				})
			}
			publish(proto.Session{SessionID: sid, Cwd: req.Plan.RootPath, Status: proto.StatusWorking})
			if r := workspaceCall(t, n, "release", req); r.Error == nil || r.Error.Code != "worktree_in_use" {
				t.Fatal("live runtime session released checkout")
			}
			if reply == "evicted" {
				publish([]proto.Session{}...)
			} else {
				publish(proto.Session{SessionID: sid, Cwd: req.Plan.RootPath, Status: proto.StatusDone})
			}
			r := workspaceCall(t, n, "release", req)
			if reply == "evicted" || reply == "closed" {
				if r.Error != nil || r.Launch != nil || len(r.Uses) != 0 {
					t.Fatalf("stopped runtime retained: %+v", r)
				}
			} else if r.Error == nil || r.Error.Code != "worktree_in_use" {
				t.Fatalf("unconfirmed session released: %+v", r)
			}
		})
	}

	t.Run("terminal session vanished after restart vs host failure and loading state", func(t *testing.T) {
		n, f, _, req := setupWorkspace(t, "ws_term_gone", "op_term_gone", "launch_term_gone")
		const vanishedID = "55555555-5555-4555-8555-555555555555"
		writeLaunch(t, n, req, &taskworkspace.Launch{UseID: req.UseID, SessionID: vanishedID, TaskDispatch: true})

		// Host inventory failure must fail closed.
		f.reply("session.snapshot", herdrFail{Code: "internal_error", Message: "host disconnected"})
		if r := workspaceCall(t, n, "release", req); r.Error == nil || r.Error.Code != "worktree_in_use" {
			t.Fatalf("host inventory failure released checkout: %+v", r)
		}

		// Live agent in host snapshot must fail closed.
		f.reply("session.snapshot", snapshot(nil, nil, []any{
			claudeAgent(vanishedID, proto.StatusWorking, "w1:p1", "w1:t1", "w1", req.Plan.RootPath, "Work"),
		}, nil))
		if r := workspaceCall(t, n, "release", req); r.Error == nil || r.Error.Code != "worktree_in_use" {
			t.Fatalf("live terminal agent released checkout: %+v", r)
		}

		// Host snapshot clean, but records still loading from hub: must fail closed.
		f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
		n.state.beginLoad()
		if r := workspaceCall(t, n, "release", req); r.Error == nil || r.Error.Code != "worktree_in_use" {
			n.state.endLoad()
			t.Fatalf("loading state released checkout: %+v", r)
		}
		n.state.endLoad()

		// Recent StartedAt (still within startWait): must fail closed.
		n.state.put(vanishedID, sessionState{Launcher: "claude", Cwd: req.Plan.RootPath, StartedAt: time.Now().UTC()})
		if r := workspaceCall(t, n, "release", req); r.Error == nil || r.Error.Code != "worktree_in_use" {
			t.Fatalf("fresh starting session released checkout: %+v", r)
		}

		// Expired state record with no transcript and no live agent: releases cleanly.
		n.state.put(vanishedID, sessionState{Launcher: "claude", Cwd: req.Plan.RootPath, StartedAt: time.Now().Add(-2 * time.Hour).UTC()})
		if r := workspaceCall(t, n, "release", req); r.Error != nil || r.Launch != nil || len(r.Uses) != 0 {
			t.Fatalf("expired vanished session did not release: %+v", r)
		}

		// Re-acquire and verify unknown_session (no state record, no transcript, no live agent) also releases cleanly.
		if acq := workspaceCall(t, n, "acquire", req); acq.Error != nil {
			t.Fatal(acq.Error)
		}
		const unknownID = "66666666-6666-4666-8666-666666666666"
		writeLaunch(t, n, req, &taskworkspace.Launch{UseID: req.UseID, SessionID: unknownID, TaskDispatch: true})
		if r := workspaceCall(t, n, "release", req); r.Error != nil || r.Launch != nil || len(r.Uses) != 0 {
			t.Fatalf("unknown vanished terminal session did not release: %+v", r)
		}
		if r := workspaceCall(t, n, "cleanup", req); r.Error != nil || r.State != "removed" {
			t.Fatalf("cleanup after vanished terminal session failed: %+v", r)
		}
	})

	t.Run("same-use retry recovers vanished session and mixed uses release keeps active launch", func(t *testing.T) {
		n, f, _, req := setupWorkspace(t, "ws_retry_vanished", "op_retry_vanished", "launch_active")
		const vanishedID = "77777777-7777-4777-8777-777777777777"
		writeLaunch(t, n, req, &taskworkspace.Launch{UseID: req.UseID, SessionID: vanishedID, TaskDispatch: true})

		// Same-use startSession retry recovers cleanly when the prior session vanished after restart.
		f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
		f.reply("workspace.create", map[string]any{
			"workspace": map[string]any{"workspace_id": "w-re", "label": "Retry"},
			"tab":       map[string]any{"tab_id": "w-re:t1"},
			"root_pane": map[string]any{"pane_id": "w-re:p1"},
		})
		startHerdr(f, "w-re:p1", proto.StatusIdle)
		f.reply("agent.get", map[string]any{"agent": map[string]any{
			"agent": "claude", "agent_status": proto.StatusIdle,
			"pane_id": "w-re:p1", "tab_id": "w-re:t1", "workspace_id": "w-re", "cwd": req.Plan.RootPath,
		}})
		f.setScreen("w-re:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"))
		const freshID = "88888888-8888-4888-8888-888888888888"
		out, err := request(t, n, devicewire.MethodStartBackendSession, map[string]any{
			"backend_workspace": req, "cwd": req.Plan.RootPath, "session_id": freshID,
			"task_id": "todo_retry_vanished", "workspace_label": "Retry",
		})
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := out["session"].(map[string]any); !ok || got["session_id"] != freshID {
			t.Fatalf("same-use retry after vanished session failed: %v", out)
		}

		// Inject a stale second use alongside the live active launch; releasing the stale use must
		// drop only the stale use while keeping the live launch and active use intact.
		path := filepath.Join(n.dir, "task-workspaces", taskworkspace.Hash(req.WorkspaceID), "receipt.json")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var journal workspaceJournal
		if err := json.Unmarshal(raw, &journal); err != nil {
			t.Fatal(err)
		}
		journal.Uses = []string{"launch_active", "launch_stale"}
		if err := localws.WriteReceipt(path, &journal); err != nil {
			t.Fatal(err)
		}
		f.reply("session.snapshot", snapshot(nil, nil, []any{
			claudeAgent(freshID, proto.StatusWorking, "w-re:p1", "w-re:t1", "w-re", req.Plan.RootPath, "Retry"),
		}, nil))
		staleReq := req
		staleReq.UseID = "launch_stale"
		if r := workspaceCall(t, n, "release", staleReq); r.Error != nil {
			t.Fatalf("release of superseded stale use failed: %+v", r)
		}
		if r := workspaceCall(t, n, "release", req); r.Error == nil || r.Error.Code != "worktree_in_use" {
			t.Fatalf("release of active use succeeded while live: %+v", r)
		}
		insp := workspaceCall(t, n, "inspect", req)
		if insp.Launch == nil || insp.Launch.SessionID != freshID || len(insp.Uses) != 1 || insp.Uses[0] != "launch_active" {
			t.Fatalf("mixed uses release damaged active launch: uses=%v launch=%+v", insp.Uses, insp.Launch)
		}
	})

	t.Run("direct session.close on runtime releases launch lease immediately and across pre-close snapshot race", func(t *testing.T) {
		n, f, rh, req := setupWorkspace(t, "ws_rt_close", "op_rt_close", "launch_rt_close")
		f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
		const sid = "agy-c-c5265163-568d-43dc-8f57-820e6674f5fb"
		writeLaunch(t, n, req, &taskworkspace.Launch{UseID: req.UseID, SessionID: sid, TaskDispatch: true})
		n.state.put(sid, sessionState{Launcher: "agy-c", Cwd: req.Plan.RootPath, StartedAt: time.Now().Add(-10 * time.Minute).UTC()})

		rt := dialRuntimeAt(t, rh.path, map[string]any{
			"runtime": "agy-c",
			"name":    "Antigravity C",
			"agent":   "agy",
			"version": "test",
			"caps":    map[string]any{"start": true, "send": true, "interrupt": true, "close": true},
		})
		rt.mu.Lock()
		rt.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.items" {
				// Simulate an older companion or preserved brain directory returning items without closed:true.
				return map[string]any{"items": []any{}}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		rt.mu.Unlock()
		if err := rt.peer.Notify("runtime.sessions", map[string]any{
			"sessions": []map[string]any{{
				"session_id": sid,
				"cwd":        req.Plan.RootPath,
				"status":     proto.StatusDone,
			}},
		}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "runtime lists done session", func() bool {
			h, _, known := n.runtimes.belongs(sid)
			if !known || h == nil {
				return false
			}
			_, ok := h.row(sid)
			return ok
		})

		// While the accepted task's runtime session is still open (Terminal cleanup: skipped), release must fail closed.
		if r := workspaceCall(t, n, "release", req); r.Error == nil || r.Error.Code != "worktree_in_use" {
			t.Fatalf("open done runtime session released checkout: %+v", r)
		}

		// Continuation handoff invokes direct session.close; runtime does not push an updated runtime.sessions yet.
		if _, err := request(t, n, "session.close", map[string]any{"session_id": sid}); err != nil {
			t.Fatalf("session.close failed: %v", err)
		}
		if got := n.stopCause(sid); got != proto.StopUser {
			t.Fatalf("stopCause after direct session.close = %q, want %q", got, proto.StopUser)
		}
		h, _, known := n.runtimes.belongs(sid)
		if !known || h == nil {
			t.Fatal("runtime ownership lost after session.close")
		}
		if _, stillListed := h.row(sid); stillListed {
			t.Fatal("stale row remained listed immediately after session.close")
		}

		// Even if an in-flight pre-close runtime.sessions snapshot arrives reporting StatusDone, release must still succeed.
		if err := rt.peer.Notify("runtime.sessions", map[string]any{
			"sessions": []map[string]any{{
				"session_id": sid,
				"cwd":        req.Plan.RootPath,
				"status":     proto.StatusDone,
			}},
		}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "pre-close snapshot re-inserted done row", func() bool {
			_, ok := h.row(sid)
			return ok
		})
		if r := workspaceCall(t, n, "release", req); r.Error != nil || r.Launch != nil || len(r.Uses) != 0 {
			t.Fatalf("release after direct session.close with pre-close snapshot failed: %+v", r)
		}

		// Re-acquire and verify a later StatusWorking push clears closed/stop state and restores fail-closed protection.
		if acq := workspaceCall(t, n, "acquire", req); acq.Error != nil {
			t.Fatal(acq.Error)
		}
		writeLaunch(t, n, req, &taskworkspace.Launch{UseID: req.UseID, SessionID: sid, TaskDispatch: true})
		if err := rt.peer.Notify("runtime.sessions", map[string]any{
			"sessions": []map[string]any{{
				"session_id": sid,
				"cwd":        req.Plan.RootPath,
				"status":     proto.StatusWorking,
			}},
		}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "working row cleared closed state", func() bool {
			row, ok := h.row(sid)
			return ok && row.Status == proto.StatusWorking && !h.isClosed(sid)
		})
		if r := workspaceCall(t, n, "release", req); r.Error == nil || r.Error.Code != "worktree_in_use" {
			t.Fatalf("resumed working runtime session released checkout: %+v", r)
		}

		// Close again and verify immediate release without waiting for runtime.sessions.
		if _, err := request(t, n, "session.close", map[string]any{"session_id": sid}); err != nil {
			t.Fatalf("second session.close failed: %v", err)
		}
		if r := workspaceCall(t, n, "release", req); r.Error != nil || r.Launch != nil || len(r.Uses) != 0 {
			t.Fatalf("immediate release after direct session.close failed: %+v", r)
		}
		if r := workspaceCall(t, n, "cleanup", req); r.Error != nil || r.State != "removed" {
			t.Fatalf("cleanup after direct session.close failed: %+v", r)
		}
	})

	t.Run("post-restart closed runtime session with preserved transcript releases via closed items flag", func(t *testing.T) {
		n, f, rh, req := setupWorkspace(t, "ws_rt_closed_restart", "op_rt_closed_restart", "launch_rt_closed_restart")
		f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
		const sid = "agy-c-11111111-2222-4333-8444-555555555555"
		writeLaunch(t, n, req, &taskworkspace.Launch{UseID: req.UseID, SessionID: sid, TaskDispatch: true})

		// Both agy (prefix of agy-c-) and agy-c connect after restart with empty listed sessions.
		rtBase := dialRuntimeAt(t, rh.path, map[string]any{
			"runtime": "agy",
			"name":    "Antigravity",
			"agent":   "agy",
			"version": "test",
			"caps":    map[string]any{"start": true, "send": true, "interrupt": true, "close": true},
		})
		rtBase.mu.Lock()
		rtBase.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.items" {
				return nil, &rpc.Error{Code: codeNotFound, Message: "session not found"}
			}
			return map[string]any{"ok": true}, nil
		}
		rtBase.mu.Unlock()
		if err := rtBase.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{}}); err != nil {
			t.Fatal(err)
		}

		rtC := dialRuntimeAt(t, rh.path, map[string]any{
			"runtime": "agy-c",
			"name":    "Antigravity C",
			"agent":   "agy",
			"version": "test",
			"caps":    map[string]any{"start": true, "send": true, "interrupt": true, "close": true},
		})
		var itemsClosed atomic.Bool
		rtC.mu.Lock()
		rtC.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.items" {
				if itemsClosed.Load() {
					return map[string]any{"items": []any{}, "closed": true}, nil
				}
				return map[string]any{"items": []any{}}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		rtC.mu.Unlock()
		if err := rtC.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "both prefix runtimes listed", func() bool { return len(n.runtimes.listedByPrefix(sid)) == 2 })

		// Aged-out open session (items returned without closed:true) must stay fail-closed.
		if r := workspaceCall(t, n, "release", req); r.Error == nil || r.Error.Code != "worktree_in_use" {
			t.Fatalf("aged-out open agy-c session released checkout: %+v", r)
		}

		// Closed session with preserved transcript (items returned with closed:true) releases cleanly.
		itemsClosed.Store(true)
		if r := workspaceCall(t, n, "release", req); r.Error != nil || r.Launch != nil || len(r.Uses) != 0 {
			t.Fatalf("post-restart closed agy-c session did not release: %+v", r)
		}
		if r := workspaceCall(t, n, "cleanup", req); r.Error != nil || r.State != "removed" {
			t.Fatalf("cleanup after post-restart closed agy-c release failed: %+v", r)
		}

		// Local presence lock must still veto release even when session.items reports closed:true.
		n2, f2, rh2, req2 := setupWorkspace(t, "ws_rt_closed_lock", "op_rt_closed_lock", "launch_rt_closed_lock")
		f2.reply("session.snapshot", snapshot(nil, nil, nil, nil))
		const agySID = "agy-22222222-3333-4444-8555-666666666666"
		writeLaunch(t, n2, req2, &taskworkspace.Launch{UseID: req2.UseID, SessionID: agySID, TaskDispatch: true})
		prevProbe := agyPresenceLockProbe
		agyPresenceLockProbe = func(string) agyLockState { return agyLockHeld }
		t.Cleanup(func() { agyPresenceLockProbe = prevProbe })
		rtLock := dialRuntimeAt(t, rh2.path, map[string]any{
			"runtime": "agy",
			"name":    "Antigravity",
			"agent":   "agy",
			"version": "test",
			"caps":    map[string]any{"start": true, "send": true, "interrupt": true, "close": true},
		})
		rtLock.mu.Lock()
		rtLock.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.items" {
				return map[string]any{"items": []any{}, "closed": true}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		rtLock.mu.Unlock()
		if err := rtLock.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "agy listed sessions", func() bool { return n2.runtimes.hasListedRuntimePrefix(agySID) })
		if r := workspaceCall(t, n2, "release", req2); r.Error == nil || r.Error.Code != "worktree_in_use" {
			t.Fatalf("locally held presence lock released checkout on closed:true items: %+v", r)
		}
	})

	t.Run("ObservedLaunch ignores other todo creation_id", func(t *testing.T) {
		n, f, rh, req := setupWorkspace(t, "ws_obs_cid", "op_obs_cid", "launch_obs_cid")
		f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
		writeLaunch(t, n, req, &taskworkspace.Launch{UseID: req.UseID, TaskDispatch: true})

		rt := dialRuntimeAt(t, rh.path, map[string]any{
			"runtime": "agy",
			"name":    "Antigravity",
			"agent":   "agy",
			"version": "test",
			"caps":    map[string]any{"start": true, "send": true, "interrupt": true, "close": true},
		})
		other := map[string]any{
			"session_id":         "agy-other-todo",
			"cwd":                req.Plan.RootPath,
			"status":             "done",
			"agent":              "agy",
			"launcher":           "agy",
			"started_by_persona": true,
			"source_kind":        "runtime",
			"creation_id":        "todo_other_task",
		}
		if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{other}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "other todo runtime session listed", func() bool {
			for _, s := range n.sessionList(t.Context(), false) {
				if s.SessionID == "agy-other-todo" {
					return true
				}
			}
			return false
		})

		exec, lock, err := n.localWorkspace().LockBackendReceipt(req.WorkspaceID, "inspect", "")
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		if got := exec.ObservedLaunch(t.Context()); got != nil {
			t.Fatalf("ObservedLaunch adopted another to-do's session: %+v", got)
		}
	})

	t.Run("InspectWorkspaceOccupancy includes detail reason", func(t *testing.T) {
		n, f, rh, req := setupWorkspace(t, "ws_occ_reason", "op_occ_reason", "launch_occ_reason")
		f.reply("session.snapshot", snapshot(nil, nil, nil, nil))

		rt := dialRuntimeAt(t, rh.path, map[string]any{
			"runtime": "agy",
			"name":    "Antigravity",
			"agent":   "agy",
			"version": "test",
			"caps":    map[string]any{"start": true, "send": true, "interrupt": true, "close": true},
		})
		active := map[string]any{
			"session_id": "agy-holder-1",
			"cwd":        req.Plan.RootPath,
			"status":     "working",
			"agent":      "agy",
			"launcher":   "agy",
		}
		if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{active}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "holder runtime session listed", func() bool {
			for _, s := range n.sessionList(t.Context(), false) {
				if s.SessionID == "agy-holder-1" {
					return true
				}
			}
			return false
		})

		exec, lock, err := n.localWorkspace().LockBackendReceipt(req.WorkspaceID, "inspect", "")
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		prob := exec.InspectWorkspaceOccupancy(t.Context())
		if prob == nil || prob.Code != "worktree_in_use" {
			t.Fatalf("InspectWorkspaceOccupancy = %+v, want worktree_in_use", prob)
		}
		if !strings.Contains(prob.Reason, "agy-holder-1") || !strings.Contains(prob.Reason, req.Plan.RootPath) {
			t.Fatalf("worktree_in_use reason = %q, want session id and path", prob.Reason)
		}
	})
}

// moveHome moves n to home, resolved (a workspace root may not pass through a symlink), with the generated settings a
// start reads.
func moveHome(t *testing.T, n *Node, home string) string {
	home = resolved(t, home)
	n.home, n.dir = home, filepath.Join(home, ".persona")
	writeNodeClaudeSettings(t, n.dir, n.bin)
	return home
}
