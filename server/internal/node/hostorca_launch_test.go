//go:build !node_shard || node_host

package node

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestOrcaCreateTerminalInRegisteredWorktree(t *testing.T) {
	n, _, o, _, home := orcaNode(t)
	repoDir := filepath.Join(home, "my-project")
	mkdir(t, repoDir)

	o.SetWorktrees(orcarttest.Worktree("wt-proj", repoDir, "refs/heads/main"))

	res, err := request(t, n, "session.start", map[string]any{
		"session_id": "0e000000-0000-4000-8000-000000000001",
		"cwd":        repoDir,
		"async":      true,
	})
	if err != nil {
		t.Fatalf("session.start failed: %v", err)
	}
	session, ok := res["session"].(map[string]any)
	if !ok {
		t.Fatalf("expected session map in result, got %v", res)
	}
	if sid, _ := session["session_id"].(string); sid != "0e000000-0000-4000-8000-000000000001" {
		t.Errorf("expected session ID 0e000000-0000-4000-8000-000000000001, got %v", session["session_id"])
	}

	deadline := time.Now().Add(5 * time.Second)
	for len(o.Trace("terminal.create")) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for terminal.create; calls: %v", o.Trace())
		}
		time.Sleep(20 * time.Millisecond)
	}

	createCalls := o.Trace("terminal.create")
	if len(createCalls) == 0 {
		t.Fatalf("expected terminal.create call, got none")
	}
	if !strings.Contains(createCalls[0], `"worktree":"id:wt-proj"`) {
		t.Errorf("expected terminal.create for wt-proj, got %s", createCalls[0])
	}
}

func TestOrcaCreateTerminalInSubdirectory(t *testing.T) {
	n, _, o, _, home := orcaNode(t)
	repoDir := filepath.Join(home, "monorepo")
	subDir := filepath.Join(repoDir, "services", "api")
	mkdir(t, subDir)

	o.SetWorktrees(orcarttest.Worktree("wt-mono", repoDir, "refs/heads/main"))

	res, err := request(t, n, "session.start", map[string]any{
		"session_id": "0e000000-0000-4000-8000-000000000002",
		"cwd":        subDir,
		"async":      true,
	})
	if err != nil {
		t.Fatalf("session.start in subDir failed: %v", err)
	}
	session, ok := res["session"].(map[string]any)
	if !ok {
		t.Fatalf("expected session map in result, got %v", res)
	}
	if cwd, _ := session["cwd"].(string); cwd != subDir {
		t.Errorf("expected Cwd %s, got %v", subDir, session["cwd"])
	}

	deadline := time.Now().Add(5 * time.Second)
	for len(o.Trace("terminal.create")) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for terminal.create; calls: %v", o.Trace())
		}
		time.Sleep(20 * time.Millisecond)
	}

	createCalls := o.Trace("terminal.create")
	if !strings.Contains(createCalls[0], `"worktree":"id:wt-mono"`) {
		t.Errorf("expected terminal.create for wt-mono, got %s", createCalls[0])
	}

	for len(o.Writes()) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for terminal write; writes: %v", o.Writes())
		}
		time.Sleep(20 * time.Millisecond)
	}
	w := o.Writes()[0]
	if !strings.Contains(w.Text, "cd -- "+shellQuote(subDir)) {
		t.Errorf("expected cd to %s, got %s", subDir, w.Text)
	}
}

func TestOrcaResumesAnOfflineSession(t *testing.T) {
	n, _, o, _, home := orcaNode(t)
	n.claudeStart, n.claudeReady = 200*time.Millisecond, 200*time.Millisecond
	projDir := filepath.Join(home, "my-project")
	mkdir(t, projDir)
	o.SetWorktrees(orcarttest.Worktree("repo1::"+projDir, projDir, "refs/heads/main"))
	const id = "0e000000-0000-4000-8000-000000000003"
	writeTranscript(t, home, projDir, id, time.Now().Add(-time.Hour), `{"type":"custom-title","customTitle":"x"}`)
	starts := orcaTypedStarts(o)

	_, err := request(t, n, "session.start", map[string]any{"session_id": id, "resume_session_id": id, "cwd": projDir})
	if isRefusal(err, "orca_resume") || isRefusal(err, openElsewhere) {
		t.Fatalf("resume refused: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(strings.Join(starts(), "\n"), "--resume "+id) {
		if time.Now().After(deadline) {
			t.Fatalf("no resume typed; calls: %v", o.Trace())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if c := o.Trace("terminal.create"); len(c) != 1 || !strings.Contains(c[0], `"worktree":"id:repo1::`+projDir+`"`) {
		t.Errorf("terminal.create %v", c)
	}
	if s := strings.Join(o.Trace("terminal.send"), "\n"); !strings.Contains(s, "cd -- ") || !strings.Contains(s, projDir) {
		t.Errorf("not started in the session's directory: %s", s)
	}

	const open = "0e000000-0000-4000-8000-000000000004"
	writeClaudeSession(t, home, os.Getpid(), open, "cli")
	o.Reset()
	_, err = request(t, n, "session.start", map[string]any{"session_id": open, "resume_session_id": open, "cwd": projDir})
	if !isRefusal(err, openElsewhere) {
		t.Fatalf("resume of a session open elsewhere: %v", err)
	}
	if c := o.Trace("terminal.create", "terminal.send"); len(c) != 0 {
		t.Errorf("Orca was asked %v", c)
	}

	if n.runtimes == nil {
		n.runtimes = newRuntimeRegistry()
	}
	n.runtimes.mu.Lock()
	n.runtimes.known[id] = knownSession{runtime: "orca", label: "Orca", at: time.Now()}
	n.runtimes.mu.Unlock()
	_, err = request(t, n, "session.start", map[string]any{"session_id": id, "resume_session_id": id, "cwd": projDir})
	if !isRefusal(err, "runtime_session") {
		t.Errorf("resume of a native chat's session: %v", err)
	}
	if c := o.Trace("terminal.create", "terminal.send"); len(c) != 0 {
		t.Errorf("Orca was asked %v", c)
	}
}

func TestOrcaStartWaitsForTheScreenAndTypesAShortLine(t *testing.T) {
	withPaneShell(t, "/bin/bash")
	n, _, o, _, home := orcaNode(t)
	watchShell(n)
	n.shellSettle, n.shellQuiet = 10*time.Second, 100*time.Millisecond
	repoDir := mkdir(t, filepath.Join(home, "proj"))
	o.SetWorktrees(orcarttest.Worktree("wt-proj", repoDir, "refs/heads/main"))
	var drawn atomic.Bool
	var reads atomic.Int32
	read := make(chan struct{}, 1)
	o.Handle("terminal.read", func(p map[string]any) any {
		reads.Add(1)
		select {
		case read <- struct{}{}:
		default:
		}
		if !drawn.Load() {
			return map[string]any{"terminal": map[string]any{"handle": p["terminal"], "tail": []string{}, "source": "screen-unavailable"}}
		}
		return map[string]any{"terminal": map[string]any{"handle": p["terminal"], "tail": []string{"bash-5.2$ "}, "source": "screen"}}
	})
	if _, err := request(t, n, "session.start", map[string]any{"session_id": startID, "cwd": repoDir, "async": true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the new tab", func() bool { return len(o.Trace("terminal.create")) > 0 })
	for reads.Load() < 3 {
		if w := o.Writes(); len(w) != 0 {
			t.Fatalf("typed before the tab had a screen: %q", w[0].Text)
		}
		select {
		case <-read:
		case <-time.After(5 * time.Second):
			t.Fatalf("the tab was not read again: %v", o.Trace())
		}
	}
	drawn.Store(true)
	waitFor(t, "the start line", func() bool { return len(o.Writes()) > 0 })
	typed := o.Writes()[0].Text
	want := "cd -- " + shellQuote(repoDir) + " && . "
	if !strings.HasPrefix(typed, want) || !strings.HasSuffix(typed, " && true "+shellQuote(startID)+"\r") || len(typed) >= 1024 {
		t.Errorf("typed %d bytes, not the start file's line: %q", len(typed), typed)
	}
}

func TestOrcaStartOpensGitBashOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows shell selection")
	}
	for _, supported := range []bool{false, true} {
		t.Run(fmt.Sprint(supported), func(t *testing.T) {
			n, _, o, _, home := orcaNode(t)
			caps := []string{"terminal.prompt-delivery.v1"}
			if supported {
				caps = append(caps, orcart.CapShellSelection)
			}
			o.SetStatus(map[string]any{"capabilities": caps})
			repo := mkdir(t, filepath.Join(home, "proj"))
			o.SetWorktrees(orcarttest.Worktree("wt-proj", repo, "refs/heads/main"))
			created, err := n.hosts.Get(host.Orca).(*orcaHost).CreateSpace(t.Context(), repo, "test")
			if !supported {
				if err == nil || created != nil || len(o.Params("terminal.create")) != 0 {
					t.Fatalf("unsupported Orca created a terminal: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := o.Params("terminal.create")[0]["shell"]; got != orcart.PowerShell7 {
				t.Fatalf("shell=%v, want %q", got, orcart.PowerShell7)
			}
			if created.Shell != "pwsh" {
				t.Fatal(created.Shell)
			}
		})
	}
}

func TestOrcaFindsANewTerminalOrcaReKeyed(t *testing.T) {
	n, _, o, procs, home := orcaNode(t)
	n.claudeStart, n.claudeReady = 5*time.Second, 5*time.Second
	outside := mkdir(t, filepath.Join(home, "outside"))
	o.SetWorktrees(orcarttest.Worktree("wt-1", mkdir(t, filepath.Join(home, "proj")), "refs/heads/main"))
	launch, err := hostCap[host.Launcher](n)
	if err != nil {
		t.Fatal(err)
	}
	h := launch.(*orcaHost)
	created, err := launch.CreateSpace(context.Background(), outside, "tab1")
	if err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}
	const handle = "term_fake_1"
	newKey := o.Orphan(handle)
	if newKey == "" || newKey == created.Pane.ID {
		t.Fatalf("not re-keyed: %q", newKey)
	}
	if err := launch.Run(context.Background(), created.Pane, "claude"); err != nil {
		t.Fatalf("Run in the re-keyed terminal: %v", err)
	}
	if w := o.Writes(); len(w) != 1 || w[0].Handle != handle || !strings.HasSuffix(w[0].Text, " && claude\r") {
		t.Fatalf("typed %+v", w)
	}

	procs.set(created.Pane.ID, orcaProc{pid: 4242, agent: "claude", cwd: outside})
	o.SetScreen(handle, "? for shortcuts\n")
	a, err := n.waitReady(context.Background(), created.Pane.String(), nil)
	if err != nil || a.Agent != "claude" {
		t.Fatalf("waitReady = %+v, %v", a, err)
	}

	procs.set(created.Pane.ID)
	procs.set(newKey, orcaProc{pid: 4242, agent: "claude", cwd: outside})
	h.mu.Lock()
	h.procsAt = time.Time{}
	h.mu.Unlock()
	if a, err := h.Agent(context.Background(), created.Pane); err != nil || a.Agent != "claude" {
		t.Fatalf("Agent under the new key = %+v, %v", a, err)
	}

	if err := h.RenameSlot(context.Background(), created.SlotID, "renamed"); err != nil {
		t.Errorf("RenameSlot of the re-keyed terminal: %v", err)
	}

	n.closeNewTab(context.Background(), launch, created, "")
	if w := o.Writes(); len(w) != 2 || !w[1].Close || w[1].Handle != handle {
		t.Errorf("the re-keyed terminal was not closed: %+v", w)
	}
}

func TestOrcaStartSaysWhenItsPaneIsGone(t *testing.T) {
	n, _, o, _, home := orcaNode(t)
	n.claudeStart, n.claudeReady = time.Minute, time.Second
	o.SetWorktrees(orcarttest.Worktree("wt-1", mkdir(t, filepath.Join(home, "proj")), "refs/heads/main"))
	launch, err := hostCap[host.Launcher](n)
	if err != nil {
		t.Fatal(err)
	}
	created, err := launch.CreateSpace(context.Background(), filepath.Join(home, "proj"), "tab1")
	if err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}
	o.SetTerminals()
	began := time.Now()
	_, err = n.waitReady(context.Background(), created.Pane.String(), nil)
	if err == nil || strings.Contains(err.Error(), "busy") || !strings.Contains(err.Error(), "could not be found") {
		t.Errorf("waitReady = %v", err)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("waited %s for a pane that is gone, not a few looks", took)
	}
}

const keptOrcaHandle = "term_fake_1"

func closedBeforeCreate(t *testing.T, o *orcarttest.Fake) {
	t.Helper()
	closeAt, createAt, closes := -1, -1, 0
	for i, call := range o.Trace() {
		if strings.HasPrefix(call, "terminal.close ") && strings.Contains(call, `"`+keptOrcaHandle+`"`) {
			closeAt, closes = i, closes+1
		}
		if strings.HasPrefix(call, "terminal.create ") {
			createAt = i
		}
	}
	if closes != 1 || o.Count("terminal.create") != 2 || closeAt >= createAt {
		t.Errorf("want the kept tab closed once, then one new tab: closes %d, creates %d, trace %v", closes, o.Count("terminal.create"), o.Trace())
	}
}

func TestOrcaRetryAfterAStalledStartOpensANewTab(t *testing.T) {
	for _, async := range []bool{false, true} {
		t.Run(fmt.Sprintf("async=%v", async), func(t *testing.T) {
			n, _, o, c, root := keptOrcaStart(t, true)
			_, err := request(t, n, "session.start", map[string]any{"session_id": startID, "cwd": root, "in_pane": c.Pane.String(), "async": async})
			if async && err == nil {
				err = waitAsyncStart(t, n)
			}
			if err != nil && strings.Contains(err.Error(), "only allowed once") {
				t.Fatalf("the retry failed in the stalled tab: %v", err)
			}
			closedBeforeCreate(t, o)
			if got := startLineIn(o); got == "" || got == keptOrcaHandle {
				t.Errorf("the start line went to %q, want a new tab", got)
			}
			if _, kept := isKept(n, c.Pane.String()); kept {
				t.Error("the stalled tab is still kept")
			}
		})
	}
}

func TestOrcaRetryInAnAnsweredTab(t *testing.T) {
	n, h, o, c, root := keptOrcaStart(t, false)
	if err := h.SendKeys(context.Background(), c.Pane, "enter"); err != nil {
		t.Fatal(err)
	}
	o.SetScreen(keptOrcaHandle, "Would you like to update? [Y/n] n\nbash-5.2$ ")
	_, _ = request(t, n, "session.start", map[string]any{"session_id": startID, "cwd": root, "in_pane": c.Pane.String()})
	if got := o.Count("terminal.create"); got != 1 {
		t.Errorf("terminals created: %d, want the kept one only", got)
	}
	if got := startLineIn(o); got != keptOrcaHandle {
		t.Errorf("the start line went to %q, want the kept tab", got)
	}
}

func TestOrcaShellWaitingStartRetriesInItsTab(t *testing.T) {
	withPaneShell(t, "/bin/bash")
	n, _, o, _, home := orcaNode(t)
	watchShell(n)
	n.shellAsk = 100 * time.Millisecond
	root := mkdir(t, filepath.Join(home, "proj"))
	o.SetWorktrees(orcarttest.Worktree("wt-proj", root, "refs/heads/main"))
	screen := func(lines ...string) {
		o.Handle("terminal.read", func(p map[string]any) any {
			return map[string]any{"terminal": map[string]any{"handle": p["terminal"], "tail": lines, "source": "screen"}}
		})
	}
	screen("Would you like to update? [Y/n] ")
	if _, err := request(t, n, "session.start", map[string]any{"session_id": startID, "cwd": root}); rpcCode(err) != proto.CodeShellWaiting {
		t.Fatalf("first start: %v", err)
	}
	n.mu.Lock()
	var pane string
	for p := range n.keptStarts {
		pane = p
	}
	n.mu.Unlock()
	if pane == "" {
		t.Fatal("the question kept no tab")
	}
	screen("Would you like to update? [Y/n] n", "bash-5.2$ ")
	n.shellQuiet = 100 * time.Millisecond
	withStartWaits(n, 100*time.Millisecond, 100*time.Millisecond)
	_, err := request(t, n, "session.start", map[string]any{"session_id": startID, "cwd": root, "in_pane": pane})
	if o.Count("terminal.create") != 1 || err != nil && strings.Contains(err.Error(), "only allowed once") {
		t.Fatalf("the answered tab was not started in: creates %d, %v", o.Count("terminal.create"), err)
	}
}

func TestOrcaRekeyedKeptTab(t *testing.T) {
	for _, used := range []bool{false, true} {
		t.Run(fmt.Sprintf("used=%v", used), func(t *testing.T) {
			n, h, o, c, root := keptOrcaStart(t, used)
			if key := o.Orphan(keptOrcaHandle); key == "" || key == c.Pane.ID {
				t.Fatal("not re-keyed")
			}
			claim, err := n.claimKeptTab(c.Pane.String())
			if err != nil || claim == nil {
				t.Fatalf("claim: %v", err)
			}
			got, err := n.newTab(context.WithValue(context.Background(), keptClaimKey{}, claim), h, root, "wt-proj", "retry", startID)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.Run(context.Background(), got.Pane, "claude"); err != nil {
				t.Fatal(err)
			}
			if reused := got == c; reused == used || o.Count("terminal.close") != map[bool]int{false: 0, true: 1}[used] {
				t.Errorf("reused %v, closes %d", reused, o.Count("terminal.close"))
			}
		})
	}
}

func TestOrcaRefusedRetryKeepsTheStalledTab(t *testing.T) {
	for name, params := range map[string]map[string]any{
		"bad effort":         {"effort": "not-an-effort"},
		"missing dir":        {"cwd": "removed-workspace"},
		"bad effort, async":  {"effort": "not-an-effort", "async": true},
		"missing dir, async": {"cwd": "removed-workspace", "async": true},
	} {
		t.Run(name, func(t *testing.T) {
			n, _, o, c, root := keptOrcaStart(t, true)
			req := map[string]any{"session_id": startID, "cwd": root, "in_pane": c.Pane.String()}
			for k, v := range params {
				req[k] = v
			}
			if dir, ok := params["cwd"].(string); ok {
				req["cwd"] = filepath.Join(root, dir)
			}
			if _, err := request(t, n, "session.start", req); err == nil {
				t.Fatal("the retry was accepted")
			}
			if got := o.Count("terminal.close"); got != 0 {
				t.Errorf("a refused retry closed the kept tab (%d closes)", got)
			}
			if _, kept := isKept(n, c.Pane.String()); !kept {
				t.Error("a refused retry took the kept tab")
			}
		})
	}
}

func TestOrcaRetryStopsWhenTheStalledTabWillNotClose(t *testing.T) {
	for _, async := range []bool{false, true} {
		t.Run(fmt.Sprintf("async=%v", async), func(t *testing.T) {
			n, _, o, c, root := keptOrcaStart(t, true)
			until, _ := isKept(n, c.Pane.String())
			o.Handle("terminal.close", func(map[string]any) any { return orcarttest.Fail{Code: "permission_denied"} })
			_, err := request(t, n, "session.start", map[string]any{"session_id": startID, "cwd": root, "in_pane": c.Pane.String(), "async": async})
			if async && err == nil {
				err = waitAsyncStart(t, n)
			}
			if err == nil || !strings.Contains(err.Error(), "permission_denied") {
				t.Errorf("retry error: %v", err)
			}
			if got := o.Count("terminal.create"); got != 1 {
				t.Errorf("terminals created: %d, want only the kept one", got)
			}
			if after, kept := isKept(n, c.Pane.String()); !kept || !after.Equal(until) {
				t.Fatalf("not kept as before: kept %v, expiry %v, was %v", kept, after, until)
			}
			o.Handle("terminal.close", nil)
			_, _ = request(t, n, "session.start", map[string]any{"session_id": sidA, "cwd": root, "in_pane": c.Pane.String()})
			if got := o.Count("terminal.create"); got != 2 {
				t.Errorf("the next retry did not replace the tab: creates %d", got)
			}
		})
	}
}

func TestOrcaConcurrentRetriesOfTheStalledTab(t *testing.T) {
	t.Run("all at once", func(t *testing.T) {
		n, _, o, c, root := keptOrcaStart(t, true)
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				_, err := request(t, n, "session.start", map[string]any{"session_id": newUUID(), "cwd": root, "in_pane": c.Pane.String()})
				if err != nil && strings.Contains(err.Error(), "only allowed once") {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		closes := 0
		for _, call := range o.Trace("terminal.close") {
			if strings.Contains(call, `"`+keptOrcaHandle+`"`) {
				closes++
			}
		}
		if closes != 1 {
			t.Errorf("the stalled tab was closed %d times", closes)
		}
	})
	t.Run("while the close is pending", func(t *testing.T) {
		n, _, o, c, root := keptOrcaStart(t, true)
		entered, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		o.Handle("terminal.close", func(map[string]any) any {
			once.Do(func() { close(entered) })
			<-release
			return orcarttest.Fail{Code: "permission_denied"}
		})
		first := make(chan error, 1)
		go func() {
			_, err := request(t, n, "session.start", map[string]any{"session_id": startID, "cwd": root, "in_pane": c.Pane.String()})
			first <- err
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("the close did not begin")
		}
		_, second := request(t, n, "session.start", map[string]any{"session_id": sidA, "cwd": root, "in_pane": c.Pane.String()})
		created := o.Count("terminal.create")
		close(release)
		if err := <-first; err == nil || !strings.Contains(err.Error(), "permission_denied") {
			t.Errorf("first retry: %v", err)
		}
		if created != 1 || rpcCode(second) != "start_tab_taken" {
			t.Errorf("a second retry opened a tab while the first held the kept one: creates %d, %v", created, second)
		}
		if _, kept := isKept(n, c.Pane.String()); !kept {
			t.Error("the tab that did not close is no longer kept")
		}
	})
}

func TestOrcaRetryLeavesATabWhoseAgentCameUp(t *testing.T) {
	n, _, o, c, root := keptOrcaStart(t, true)
	var bound atomic.Bool
	o.Handle("worktree.ps", func(map[string]any) any {
		n.bindPane(c.Pane.String(), sidA)
		bound.Store(true)
		return map[string]any{"worktrees": []any{orcarttest.Worktree("wt-proj", root, "refs/heads/main")}, "totalCount": 1, "truncated": false}
	})
	_, _ = request(t, n, "session.start", map[string]any{"session_id": startID, "cwd": root, "in_pane": c.Pane.String()})
	if !bound.Load() {
		t.Fatal("the pane was not bound during the start's checks")
	}
	for _, w := range o.Writes() {
		if w.Close && w.Handle == keptOrcaHandle {
			t.Fatal("the retry closed the tab whose agent came up")
		}
	}
	if got := startLineIn(o); got == "" || got == keptOrcaHandle {
		t.Errorf("the start line went to %q, want a new tab", got)
	}
	n.mu.Lock()
	k, ok := n.keptStarts[c.Pane.String()]
	n.mu.Unlock()
	if !ok || k.taken {
		t.Errorf("the tab is not left kept (its expiry leaves a bound tab open): %v %+v", ok, k)
	}
}
