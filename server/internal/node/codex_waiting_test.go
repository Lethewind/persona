//go:build !node_shard || node_codex

package node

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A Codex started with no first message (codex_waiting.go, #4961) against a fake herdr: the start answers with a
// waiting row once Codex's input box is up, the first message from the app goes in as one paste and the row becomes
// the thread it began, and a thread is attached only by what the pane's own Codex says (its process, herdr, the
// message sent, the message on its screen alone), never by directory.

func TestCodexBlankStartWithMachineRules(t *testing.T) {
	withCodexLaunchers(t, map[string][]string{"cx": {"codex"}})
	n, f, _, _ := codexStartHerdr(t, 0)
	f.setScreen("w1:p2", cxReady)
	mustNoErr(t, os.WriteFile(filepath.Join(n.dir, agentRulesFile), []byte("Use concise replies."), 0600))
	res, err := request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "cx", "prompt": "  "})
	mustNoErr(t, err)
	s := decodeSessions(t, []any{res["session"]})[0]
	if !s.AwaitingFirstMessage || !isCodexWaitID(s.SessionID) {
		t.Fatalf("expected a waiting session, got id=%q status=%q", s.SessionID, s.Status)
	}
}

func TestCodexStartWithoutAMessage(t *testing.T) {
	n, f, cwd, cmds := codexWaitHerdr(t)
	s := startWaiting(t, n)
	if !isCodexWaitID(s.SessionID) || !s.AwaitingFirstMessage || s.Agent != "codex" || s.PaneID != "w1:p2" || s.Status != proto.StatusIdle || s.Cwd != cwd {
		t.Fatalf("answered %+v", s)
	}
	if len(*cmds) != 1 || strings.Join(ran, " ") != "codex" { // the launcher alone: no "--", no message
		t.Fatalf("ran %q (commands %q)", ran, *cmds)
	}
	// The update offer was skipped with its own key: never enter, which takes the highlighted "Update now".
	if keys := f.trace("pane.send_keys"); len(keys) != 1 || !strings.Contains(keys[0], `"escape"`) {
		t.Fatalf("keys %q", keys)
	}
	// Listed as the waiting row while herdr says the pane works (Codex starting its MCP servers): idle, not a turn.
	rows := rowsIn(t, n, "w1:p2")
	if len(rows) != 1 || rows[0].SessionID != s.SessionID || !rows[0].AwaitingFirstMessage || rows[0].Status != proto.StatusIdle ||
		rows[0].Capabilities == nil || !rows[0].Capabilities.Send || !rows[0].Capabilities.Terminal {
		t.Fatalf("rows for the pane %+v", rows)
	}
	res, err := request(t, n, "session.items", map[string]any{"session_id": s.SessionID})
	if err != nil || len(res["items"].([]any)) != 0 {
		t.Fatalf("items %v %v", res, err)
	}
	index, err := request(t, n, "session.items", map[string]any{"session_id": s.SessionID, "user_inputs": true})
	inputs, isList := index["inputs"].([]any)
	if err != nil || !isList || len(inputs) != 0 || index["total"] != float64(0) || index["history"] != res["history"] {
		t.Fatalf("input index %v %v", index, err)
	}
	if _, err := request(t, n, "session.modes", map[string]any{"session_id": s.SessionID}); err == nil {
		t.Error("modes of a row with no thread")
	}
}

// The first message from the app: typed once the box is up, as one paste of exactly what was sent, and answered with
// the thread it began, which the pane lists from then on; requests naming the row reach the thread.
func TestCodexFirstMessageFromTheApp(t *testing.T) {
	n, f, cwd, _ := codexWaitHerdr(t)
	home := filepath.Dir(cwd)
	s := startWaiting(t, n)
	held := recordtest.Row{DispatchReadonly: true, EnforceReadonlyRuntime: "r1", BoundaryConstraints: &proto.BoundaryConstraints{NoGitPushMerge: true}, RemoteAgent: true}
	recordtest.Put(n.state, startThread, held) // the thread's record is there first: becoming the row's keeps what it restricts
	var mu sync.Mutex
	var pasted string
	var saved recordtest.Row
	var wrote []string // since the promotion
	queued := make(chan struct{})
	recordtest.OnSave(n.state, func(id string, v recordtest.Row) {
		mu.Lock()
		defer mu.Unlock()
		if id == startThread {
			saved = v
		}
		if n.panes.View().Attached(s.SessionID) == "" { // takes n.mu, which no write holds
			return
		}
		if wrote = append(wrote, id); len(wrote) == 1 { // another writer comes while the promotion writes
			go func() {
				n.state.TakeOverCodex("other", "codex", cwd, "")
				close(queued)
			}()
		}
	})
	f.after(func(c herdrCall) {
		if str(c.Params["pane_id"]) != "w1:p2" {
			return
		}
		switch {
		case c.Method == "pane.send_text":
			mu.Lock()
			pasted = str(c.Params["text"])
			mu.Unlock()
			f.setScreen("w1:p2", fmt.Sprintf("› [Pasted Content %d chars]\n\n  gpt-6 xhigh · /tmp/proj\n", len([]rune(specialPrompt))))
		case c.Method == "pane.send_keys" && slices.Equal(keysOf(c), []string{"enter"}):
			f.setScreen("w1:p2", "› fix\n\n• Working (0s • esc to interrupt)\n\n› Ask Codex to do anything\n")
			writeWaitRollout(t, home, cwd, startThread, time.Now(), specialPrompt)
		}
	})
	res, err := request(t, n, "session.send", map[string]any{"session_id": s.SessionID, "text": specialPrompt, "client_msg_id": "m1"})
	mustNoErr(t, err)
	got := decodeSessions(t, []any{res["session"]})[0]
	if got.SessionID != startThread || got.Agent != "codex" || got.PaneID != "w1:p2" {
		t.Fatalf("answered %+v", got)
	}
	mu.Lock()
	if pasted != pasteStart+specialPrompt+pasteEnd {
		t.Errorf("pasted %d bytes, not the message as sent", len(pasted))
	}
	mu.Unlock()
	start := sessionStartParams{SessionID: s.SessionID} // a start still named after the row
	_, _, err = n.prepareSessionStart(t.Context(), "session.start", &start, nil)
	if n.panes.View().WaitByID(s.SessionID) != nil || n.panes.View().Attached(s.SessionID) != startThread || err != nil || start.SessionID != startThread {
		t.Fatal("the row did not become the thread", err, start.SessionID)
	}
	<-queued
	mu.Lock()
	if len(wrote) < 3 || !slices.Equal(wrote[:2], []string{startThread, s.SessionID}) || !slices.Contains(wrote[2:], "other") {
		t.Errorf("wrote %q, want the thread, its row, then the others", wrote)
	}
	mu.Unlock()
	st, ok := recordtest.Get(n.state, startThread)
	if !ok || st.Launcher != "codex" || st.Cwd != cwd || st.Pane != "w1:p2" {
		t.Errorf("thread's record %+v", st)
	}
	mu.Lock()
	for _, v := range []recordtest.Row{st, saved} {
		if !v.DispatchReadonly || v.EnforceReadonlyRuntime != "r1" || !v.BoundaryConstraints.Equal(held.BoundaryConstraints) || !v.RemoteAgent {
			t.Errorf("the thread's record lost a restriction of %+v: stored %+v, sent %+v", held, st, saved)
		}
	}
	mu.Unlock()
	for _, x := range listSessions(t, n) {
		if x.PaneID == "w1:p2" && (x.SessionID != startThread || x.AwaitingFirstMessage) {
			t.Errorf("listed %+v", x)
		}
	}
	// A client that still names the row reaches the thread.
	f.reset()
	_, err = request(t, n, "session.keys", map[string]any{"session_id": s.SessionID, "keys": []string{"escape"}})
	mustNoErr(t, err)
	if keys := f.trace("pane.send_keys"); len(keys) != 1 || !strings.Contains(keys[0], "w1:p2") {
		t.Errorf("keys %q", keys)
	}
}

// What the computer has in the box, or a dialog not ours, refuses with nothing typed; so do photos.
func TestCodexFirstMessageRefusals(t *testing.T) {
	n, f, _, _ := codexWaitHerdr(t)
	s := startWaiting(t, n)
	f.setScreen("w1:p2", "› half a thought\n\n  gpt-6 xhigh · /tmp/proj\n")
	f.reset()
	_, err := request(t, n, "session.send", map[string]any{"session_id": s.SessionID, "text": "hello"})
	if code, data := refusalOf(t, err); code != "input_draft" || data["delivered"] != "none" {
		t.Errorf("draft: %q %v", code, data)
	}
	_, err = request(t, n, "session.send", map[string]any{"session_id": s.SessionID, "text": "hello",
		"images": []any{map[string]any{"media_type": "image/png", "data": "iVBORw0KGgo="}}})
	if code, _ := refusalOf(t, err); code != "codex_first_text" {
		t.Errorf("photo: %v", err)
	}
	if typed := f.trace("pane.send_text", "pane.send_keys"); len(typed) != 0 {
		t.Errorf("typed %q", typed)
	}
	if n.panes.View().WaitByID(s.SessionID) == nil {
		t.Error("the row went")
	}
}

// The first message waits out a model still loading and the update offer, skipping the offer with Escape only.
func TestCodexFirstMessageWaitsForTheBox(t *testing.T) {
	n, f, cwd, _ := codexWaitHerdr(t)
	home := filepath.Dir(cwd)
	s := startWaiting(t, n)
	var mu sync.Mutex
	reads := 0
	f.setScreen("w1:p2", cxTrust0153)
	f.after(func(c herdrCall) {
		if str(c.Params["pane_id"]) != "w1:p2" {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case c.Method == "pane.send_keys" && slices.Equal(keysOf(c), []string{"enter"}) && reads < 100:
			f.setScreen("w1:p2", cxMCP) // the trust dialog answered: MCP servers start
			reads = 100
		case c.Method == "pane.read" && reads >= 100 && reads < 1000:
			if reads++; reads == 103 {
				f.setScreen("w1:p2", cxReady)
				reads = 1000
			}
		case c.Method == "pane.send_text":
			f.setScreen("w1:p2", "› hello\n\n  gpt-6 xhigh · /tmp/proj\n")
		case c.Method == "pane.send_keys" && slices.Equal(keysOf(c), []string{"enter"}) && reads == 1000:
			writeWaitRollout(t, home, cwd, startThread, time.Now(), "hello")
		}
	})
	f.reset()
	res, err := request(t, n, "session.send", map[string]any{"session_id": s.SessionID, "text": "hello"})
	mustNoErr(t, err)
	if got := decodeSessions(t, []any{res["session"]})[0]; got.SessionID != startThread {
		t.Fatalf("answered %+v", got)
	}
	// enter twice: the trust dialog's ("Yes, continue" under the cursor) and the message's, after its paste.
	var trace []string
	for _, c := range f.calls() {
		if c.Method == "pane.send_keys" || c.Method == "pane.send_text" {
			trace = append(trace, c.Method+" "+strings.Join(keysOf(c), ","))
		}
	}
	if want := []string{"pane.send_keys enter", "pane.send_text ", "pane.send_keys enter"}; !slices.Equal(trace, want) {
		t.Errorf("typed %q, want %q", trace, want)
	}
}

// codexWaitNode is a node with a fake herdr, one Codex home and no Codex process to scan, and a project directory.
func codexWaitNode(t *testing.T) (n *Node, f *fakeHerdr, home, cwd string) {
	t.Helper()
	n, f, home = herdrNode(t)
	withCodexWaits(t)
	n.codices = newCodexRegistry()
	n.configureCodex(proto.CodexConfig{Homes: []string{filepath.Join(home, ".codex")}})
	n.codices.checked, n.codices.scan = nil, func() []codexProcess { return nil }
	f.reply("workspace.list", map[string]any{"workspaces": []any{map[string]any{"workspace_id": "w1", "label": "proj"}}})
	return n, f, home, mkdir(t, filepath.Join(home, "proj"))
}

// twoCodexWaits is codexWaitNode with two Codex panes that began to wait a minute ago in its directory.
func twoCodexWaits(t *testing.T) (n *Node, f *fakeHerdr, home, cwd string, w2, w3 *panes.Wait) {
	t.Helper()
	n, f, home, cwd = codexWaitNode(t)
	f.reply("session.snapshot", snapshot(nil, nil, []any{
		agentOf("codex", "", proto.StatusIdle, "w1:p2", "w1:t2", "w1", cwd, ""),
		agentOf("codex", "", proto.StatusIdle, "w1:p3", "w1:t3", "w1", cwd, ""),
	}, nil))
	began := time.Now().Add(-time.Minute)
	n.openCodexWait(context.Background(), "w1:p2", cwd, "codex", "", modelExecution{}, began, "")
	n.openCodexWait(context.Background(), "w1:p3", cwd, "codex", "", modelExecution{}, began, "")
	return n, f, home, cwd, n.codexWaitOf("w1:p2"), n.codexWaitOf("w1:p3")
}

// Two Codex panes waiting in one directory each get their own thread: the one whose own codex process holds a
// rollout gets that; the other gets the one new thread left when its first message shows on its screen alone. An
// app-server a pane started (it carries that pane's HERDR_PANE_ID) holding a thread says nothing about the pane.
func TestCodexWaitingRowsInOneDirectory(t *testing.T) {
	n, f, home, cwd, w2, w3 := twoCodexWaits(t)
	if w2 == nil || w3 == nil || w2.ID() == w3.ID() {
		t.Fatal("no rows")
	}
	const threadA, threadB = "01a19a00-0000-7000-8000-00000000000a", "01a19a00-0000-7000-8000-00000000000b"
	pathA := writeWaitRollout(t, home, cwd, threadA, time.Now().Add(-5*time.Second), "make the tests pass")
	pathB := writeWaitRollout(t, home, cwd, threadB, time.Now().Add(-4*time.Second), "write the docs")
	tui, daemon := holdOpenPID(t, pathB), holdOpenPID(t, pathA)
	n.codices.scan = func() []codexProcess {
		return []codexProcess{
			{pid: tui, home: filepath.Join(home, ".codex"), pane: "w1:p3"},
			{pid: daemon, home: filepath.Join(home, ".codex"), pane: "w1:p2", endpoint: "unix://"},
		}
	}
	// Nothing on p2's screen yet: B goes to p3 (its process), A to nobody.
	f.setScreen("w1:p2", cxReady)
	f.setScreen("w1:p3", cxReady)
	n.lookForCodexThreadsOnce(context.Background(), []*panes.Wait{w2, w3}, true)
	if got := n.panes.View().Attached(w3.ID()); got != threadB {
		t.Fatalf("p3 has %q", got)
	}
	if again := n.codexWaitOf("w1:p3"); again != nil { // the pane is the thread's now: no row made again from its record
		t.Fatalf("p3 waits again as %s", again.ID())
	}
	if n.panes.View().WaitByID(w2.ID()) == nil {
		t.Fatal("p2 took a thread its screen does not show")
	}
	// A's first message on p2's screen, and on no other waiting pane's: p2 takes it.
	f.setScreen("w1:p2", "› make the tests pass\n\n• Working (3s • esc to interrupt)\n\n› Ask Codex to do anything\n")
	n.lookForCodexThreadsOnce(context.Background(), []*panes.Wait{w2}, true)
	if got := n.panes.View().Attached(w2.ID()); got != threadA {
		t.Fatalf("p2 has %q", got)
	}
	byPane := map[string]string{}
	for _, x := range listSessions(t, n) {
		if x.PaneID != "" {
			byPane[x.PaneID] = x.SessionID
		}
	}
	if byPane["w1:p2"] != threadA || byPane["w1:p3"] != threadB {
		t.Errorf("listed %v", byPane)
	}
}

// A no-daemon Codex's rollout belongs to its engine's pane, even without a host-reported thread or screen match.
func TestCodexWaitingRowHerdrCoreAndOtherEngines(t *testing.T) {
	for _, tt := range []struct {
		name string
		proc codexProcess
		pane string
	}{
		{"herdr without hosts", codexProcess{pane: "w1:p2"}, "w1:p2"},
		{"herdr-core", codexProcess{herdrCore: "hc-7"}, host.PaneRef{Kind: host.HerdrCore, ID: "hc-7"}.String()},
		{"tern", codexProcess{ternPane: "42"}, host.PaneRef{Kind: host.Tern, ID: "42"}.String()},
		{"orca", codexProcess{orcaPane: "orca-7"}, host.PaneRef{Kind: host.Orca, ID: "orca-7"}.String()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			n, home := testNode(t)
			n.codices = newCodexRegistry()
			codexHome := filepath.Join(home, ".codex")
			n.configureCodex(proto.CodexConfig{Homes: []string{codexHome}})
			cwd := mkdir(t, filepath.Join(home, "proj"))
			const thread = "01a19a00-0000-7000-8000-00000000000a"
			began := time.Now().Add(-time.Minute)
			path := writeWaitRollout(t, home, cwd, thread, began.Add(time.Second), "make the tests pass")
			path, err := filepath.EvalSymlinks(path)
			mustNoErr(t, err)
			codexHome = canonicalCodexHome(codexHome, home)
			proc := tt.proc
			proc.pid, proc.home = holdOpenPID(t, path), codexHome
			n.codices.checked = nil
			n.codices.scan = func() []codexProcess { return []codexProcess{proc} }

			held := n.codexHeldThreads()
			id := n.codexPublicID(codexHome, thread)
			if !held.ok {
				t.Fatal("could not read the rollout holder")
			}
			if owner, ok := held.owner[id]; !ok || owner != tt.pane {
				t.Errorf("rollout owner = %q (present %v), want %q", owner, ok, tt.pane)
			}
			if got := held.byPane[tt.pane]; len(got) != 1 || got[0].id != id || got[0].home != codexHome || got[0].path != path {
				t.Errorf("pane rollouts = %+v, want %s at %s", got, id, path)
			}
			w := panes.NewWait("", tt.pane, cwd, began, false, "")
			if got, why := n.codexWaitThread(w, held); got != id {
				t.Errorf("waiting thread = %q (%s), want %q", got, why, id)
			}
			if got := n.newCodexThreads(w, held); len(got) != 1 || got[0].id != id {
				t.Errorf("new threads = %+v, want %q", got, id)
			}

			// With no direct rollout entry, a host-named thread still belongs to its own pane.
			named := codexHeld{owner: held.owner, ok: held.ok}
			w.NoteThreads(id, "")
			if got, why := n.codexWaitThread(w, named); got != id {
				t.Errorf("named thread = %q (%s), want %q", got, why, id)
			}
			w = panes.NewWait("", "another-pane", cwd, began, false, "")
			if got, _ := n.codexWaitThread(w, held); got != "" {
				t.Errorf("another pane took thread %q", got)
			}
			if got := n.newCodexThreads(w, held); len(got) != 0 {
				t.Errorf("another pane's new threads = %+v, want none", got)
			}
		})
	}
}

// Rule 4 is strict: two new threads in the directory, or a first message shown on two waiting panes, attach none.
func TestCodexWaitingRowsAmbiguousScreens(t *testing.T) {
	n, f, home, cwd, w2, w3 := twoCodexWaits(t)
	writeWaitRollout(t, home, cwd, "01a19a00-0000-7000-8000-00000000000a", time.Now().Add(-5*time.Second), "same words")
	shown := "› same words\n\n› Ask Codex to do anything\n"
	f.setScreen("w1:p2", shown)
	f.setScreen("w1:p3", shown)
	n.lookForCodexThreadsOnce(context.Background(), []*panes.Wait{w2, w3}, true)
	if n.panes.View().WaitByID(w2.ID()) == nil || n.panes.View().WaitByID(w3.ID()) == nil {
		t.Fatal("attached a message two panes show")
	}
	f.setScreen("w1:p3", cxReady)
	writeWaitRollout(t, home, cwd, "01a19a00-0000-7000-8000-00000000000b", time.Now().Add(-5*time.Second), "other words")
	clearRolloutCache(home)
	n.lookForCodexThreadsOnce(context.Background(), []*panes.Wait{w2, w3}, true)
	if n.panes.View().WaitByID(w2.ID()) == nil {
		t.Fatal("attached one of two new threads")
	}
}

// After a restart the row is known again from the pane's binding (the hub gives it back) and its record.
func TestCodexWaitingRowAfterARestart(t *testing.T) {
	n, f, _, cwd := codexWaitNode(t)
	f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", "", proto.StatusDone, "w1:p2", "w1:t2", "w1", cwd, "")}, nil))
	n.openCodexWait(context.Background(), "w1:p2", cwd, "codex", "", modelExecution{}, time.Now(), "")
	old := n.codexWaitOf("w1:p2")
	n.mu.Lock()
	n.panes = boundPanes(n.state.Panes()) // what a new process has: the binding and the record only
	n.mu.Unlock()
	rows := rowsIn(t, n, "w1:p2")
	again := n.panes.View().WaitByID(old.ID())
	if len(rows) != 1 || rows[0].SessionID != old.ID() || !rows[0].AwaitingFirstMessage || rows[0].Status != proto.StatusIdle || again == nil || again == old {
		t.Fatalf("not known again: %+v", rows)
	}
	if n.attachCodexWait(t.Context(), old, startThread, "a look begun before") || n.panes.View().WaitByID(old.ID()) != again || boundTo(n, "w1:p2") != old.ID() {
		t.Fatal("a row that is gone took a thread for the one that has its id now")
	}
}

// The row goes once its pane runs no codex (the user quit Codex before a first message); the pane's binding goes too.
func TestCodexWaitingRowGoesWithCodex(t *testing.T) {
	n, f, _, cwd := codexWaitNode(t)
	f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", "", proto.StatusIdle, "w1:p2", "w1:t2", "w1", cwd, "")}, nil))
	token, err := n.issueReadonlyReports()
	mustNoErr(t, err)
	n.openCodexWait(context.Background(), "w1:p2", cwd, "codex", "", modelExecution{}, time.Now(), token)
	w := n.codexWaitOf("w1:p2")
	if g, ok := n.readonlyReports.Make().Grant(token); !ok || g.Pane() != w.Pane() || g.Session() != w.ID() || g.Ready() == nil {
		t.Fatalf("the row did not take its start's grant: %+v", g)
	}
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	f.reply("pane.get", map[string]any{"pane": map[string]any{"pane_id": "w1:p2", "agent": nil}})
	_ = n.refreshHosts(context.Background())
	for range codexWaitGone {
		n.lookForCodexThreadsOnce(context.Background(), []*panes.Wait{w}, false)
	}
	n.lookForCodexThreads(time.Millisecond, nil) // no row waits: the look ends
	if n.panes.View().WaitByID(w.ID()) != nil || len(n.codexLooks) != 0 {
		t.Fatalf("the row, or what the looks for it came to, stayed: %v", n.codexLooks)
	}
	if bound := boundTo(n, "w1:p2"); bound != "" || n.readonlyReports.Make().Has(token) {
		t.Errorf("pane still bound to %q, or its grant stayed", bound)
	}
}

// A rename that finds the row's pane gone ends the row with the pane's binding and grant. A Codex opened in a pane of
// that id later is then another one, listed under a row of its own.
func TestCodexWaitingRowGoesWithItsLostPane(t *testing.T) {
	n, f, _, cwd := codexWaitNode(t)
	f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", "", proto.StatusIdle, "w1:p2", "w1:t2", "w1", cwd, "")}, nil))
	n.openCodexWait(context.Background(), "w1:p2", cwd, "codex", "", modelExecution{}, time.Now(), "")
	w := n.codexWaitOf("w1:p2")
	token := bindReadonlyReport(t, n, "w1:p2", w.ID())
	f.reply("pane.read", herdrFail{Code: "pane_not_found", Message: "gone"})
	if _, err := request(t, n, "session.rename", map[string]any{"session_id": w.ID(), "title": "x"}); err == nil {
		t.Fatal("renamed a row whose pane is gone")
	}
	st, _ := recordtest.Get(n.state, w.ID())
	if n.panes.View().WaitByID(w.ID()) != nil || boundTo(n, "w1:p2") != "" || n.readonlyReports.Make().Has(token) || st.Pane != "" {
		t.Errorf("row waits %v, pane bound to %q, granted %v, saved as %q", n.panes.View().WaitByID(w.ID()) != nil, boundTo(n, "w1:p2"), n.readonlyReports.Make().Has(token), st.Pane)
	}
	// The host lists a Codex there again.
	if rows := rowsIn(t, n, "w1:p2"); len(rows) != 1 || !isCodexWaitID(rows[0].SessionID) || rows[0].SessionID == w.ID() {
		t.Fatalf("the Codex opened there later is listed as %+v, want one new row", rows)
	}
}

// A waiting pane whose Codex resumed a thread (/resume on the shared app-server: no process of the pane holds it, no
// new thread begins) is attached by its title, only when exactly one thread has that whole name.
func TestCodexWaitingRowTakesTheThreadItsTitleNames(t *testing.T) {
	n, f, home, cwd := codexWaitNode(t)
	const old, twin = "01a19a00-0000-7000-8000-0000000000c1", "01a19a00-0000-7000-8000-0000000000c2"
	writeWaitRollout(t, home, cwd, old, time.Now().Add(-48*time.Hour), "yesterday's work")
	writeWaitRollout(t, home, cwd, twin, time.Now().Add(-72*time.Hour), "older work")
	index := `{"id":"` + old + `","thread_name":"Fix the scheduler"}` + "\n" + `{"id":"` + twin + `","thread_name":"Same name"}` + "\n" +
		`{"id":"01a19a00-0000-7000-8000-0000000000c3","thread_name":"Same name"}` + "\n"
	mustNoErr(t, os.WriteFile(filepath.Join(home, ".codex", "session_index.jsonl"), []byte(index), 0o644))
	list := func(title string) {
		f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", "", proto.StatusWorking, "w1:p2", "w1:t2", "w1", cwd, title)}, nil))
		_ = n.refreshHosts(context.Background())
	}
	n.openCodexWait(context.Background(), "w1:p2", cwd, "codex", "", modelExecution{}, time.Now(), "")
	w := n.codexWaitOf("w1:p2")
	// A name two threads share, one cut short, and the bare prefix, which names no thread: none is taken.
	for _, title := range []string{"Same name | proj", "Fix the sched... | proj", "[ ! ] Action Required | proj"} {
		list(title)
		n.lookForCodexThreadsOnce(context.Background(), []*panes.Wait{w}, false)
		if n.panes.View().WaitByID(w.ID()) == nil {
			t.Fatalf("attached the title %q", title)
		}
	}
	list("[ ! ] Action Required |   Fix the scheduler | proj")
	n.lookForCodexThreadsOnce(context.Background(), []*panes.Wait{w}, false)
	if got := n.panes.View().Attached(w.ID()); got != old {
		t.Fatalf("attached %q", got)
	}
}

// A new thread no rule attaches (a Codex outside herdr in the same repository) makes the look scan the processes a
// few times, then only with the periodic full scan.
func TestCodexWaitingRowStopsScanningForAThreadNotItsOwn(t *testing.T) {
	n, f, home, cwd := codexWaitNode(t)
	scans := 0
	n.codices.scan = func() []codexProcess { scans++; return nil }
	f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", "", proto.StatusIdle, "w1:p2", "w1:t2", "w1", cwd, "")}, nil))
	f.setScreen("w1:p2", cxReady)
	n.openCodexWait(context.Background(), "w1:p2", cwd, "codex", "", modelExecution{}, time.Now().Add(-time.Minute), "")
	w := n.codexWaitOf("w1:p2")
	writeWaitRollout(t, home, cwd, "01a19a00-0000-7000-8000-0000000000d1", time.Now().Add(-10*time.Second), "someone else's")
	for range codexJudgeLooks + 3 {
		n.lookForCodexThreadsOnce(context.Background(), []*panes.Wait{w}, false)
	}
	if scans != codexJudgeLooks || n.panes.View().WaitByID(w.ID()) == nil {
		t.Fatalf("%d scans (want %d), row waits %v", scans, codexJudgeLooks, n.panes.View().WaitByID(w.ID()) != nil)
	}
	n.lookForCodexThreadsOnce(context.Background(), []*panes.Wait{w}, true) // the periodic one still looks
	if scans != codexJudgeLooks+1 {
		t.Fatalf("%d scans after a full look", scans)
	}
}

// "/exit" as the first message quits Codex as for any agent: nothing is pasted into its box.
func TestCodexFirstMessageExit(t *testing.T) {
	n, f, _, _ := codexWaitHerdr(t)
	s := startWaiting(t, n)
	f.reset()
	f.after(func(c herdrCall) {
		if c.Method == "pane.send_keys" && slices.Equal(keysOf(c), []string{"ctrl+c"}) {
			f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
		}
	})
	_, err := request(t, n, "session.send", map[string]any{"session_id": s.SessionID, "text": "/exit"})
	mustNoErr(t, err)
	if pasted := f.trace("pane.send_text"); len(pasted) != 0 {
		t.Errorf("pasted %q", pasted)
	}
	if keys := f.trace("pane.send_keys"); len(keys) == 0 || !strings.Contains(keys[0], "ctrl+c") {
		t.Errorf("keys %q", keys)
	}
}

func TestWaitCodexBox0174(t *testing.T) {
	withCodexWaits(t)
	n, f, _, _ := codexStartHerdr(t, time.Hour)
	for _, tc := range []struct {
		name, screen string
	}{
		{
			name: "unindented_status",
			screen: "──────────────────────────────────────────────────────\n" +
				"› Ask Codex to do anything\n" +
				"──────────────────────────────────────────────────────\n" +
				"GPT-6.2-Sol max · /path/to/repo\n",
		},
		{
			name: "indented_status_and_shortcuts",
			screen: "──────────────────────────────────────────────────────\n" +
				"› Ask Codex to do anything\n" +
				"──────────────────────────────────────────────────────\n" +
				"  GPT-6.2-Sol max · /path/to/repo\n" +
				"  ← for agents · ? for shortcuts\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.setScreen("w1:p2", tc.screen)
			mustNoErr(t, n.waitCodexBox(context.Background(), "w1:p2", time.Second))
		})
	}
}

// holdOpenPID runs a process that holds path open, as a Codex holds its rollout, and returns its pid. On Windows, where
// a child gets no extra files, it is holdOpen of codex_desktop_windows_test.go (windowsHoldOpen).
func holdOpenPID(t *testing.T, path string) int {
	t.Helper()
	if windowsHoldOpen != nil {
		return windowsHoldOpen(t, path)
	}
	f, err := os.Open(path)
	mustNoErr(t, err)
	defer f.Close()
	cmd := exec.Command("sleep", "60")
	cmd.ExtraFiles = []*os.File{f}
	mustNoErr(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

// A revoked guest's record is not written, yet its thread takes the pane, with the grant.
func TestCodexWaitPromotionToARevokedGuest(t *testing.T) {
	n, _, _, _ := codexWaitHerdr(t)
	id := startWaiting(t, n).SessionID
	w := n.panes.View().WaitByID(id)
	n.state.RevokeGuest(startThread, sessionassistant.GuestMeeting, "")
	saved := map[string]recordtest.Row{}
	recordtest.OnSave(n.state, func(id string, v recordtest.Row) { saved[id] = v })
	tok := bindReadonlyReport(t, n, "w1:p2", w.ID())
	attached := n.attachCodexWait(t.Context(), w, startThread, "revoked target")
	g, _ := n.readonlyReports.Make().Grant(tok)
	if row, wrote := saved[w.ID()]; !attached || boundTo(n, "w1:p2") != startThread || g.Session() != startThread || len(saved) != 1 || !wrote || row.Pane != "" {
		t.Errorf("attached %v, pane bound to %q, grant for %q, wrote %+v", attached, boundTo(n, "w1:p2"), g.Session(), saved)
	}
	if st, kept := recordtest.Get(n.state, startThread); kept {
		t.Errorf("the revoked guest has a record again: %+v", st)
	}
}

func TestCodexWaitPromotionPreservesExistingTargetAndGrant(t *testing.T) {
	n, _, _, _ := codexWaitHerdr(t)
	id := startWaiting(t, n).SessionID
	w := n.panes.View().WaitByID(id)
	target := recordtest.Row{Pane: "old", Launcher: "old", Cwd: "/old", SegmentRetired: true, RetiredAtEpoch: 7, MinSegmentEpoch: 5, SegmentOperation: "op", SegmentInputs: []string{"in"}, Compaction: &proto.Compaction{State: proto.CompactionDone}, IdleCompaction: &recordwire.IdleCompactionState{Tokens: 7}, AutomaticCompacts: []recordwire.AutomaticCompact{{AfterSeq: 2}}, DiscussionLedger: "ledger", CodexGoalPause: &recordwire.GoalPause{Turn: "turn"}, AgyIdleUncompactable: &recordwire.AgyIdleMarker{}, AgyIdleCompacted: &recordwire.AgyIdleMarker{}, CreationID: "creation", Incarnation: "inc", TodoCreationID: "todo", StopCause: proto.StopUser, StopCauseAt: 11, RemoteAgent: true, Guest: []string{"kb_search"}, GuestKind: "meeting", GuestWebRead: new(bool), GuestRoomID: "room", RevokedGuestRoomID: "revoked", ExternalResume: true, LaunchTranscript: "transcript", StartOpID: "start", IsSubagent: true, ParentSessionID: "parent", ParentMachineID: "machine", SubagentOrigin: "origin"}
	recordtest.Put(n.state, startThread, target)
	saved := map[string]recordtest.Row{}
	recordtest.OnSave(n.state, func(id string, v recordtest.Row) { saved[id] = v })
	tok := bindReadonlyReport(t, n, "w1:p2", w.ID())
	listed := map[string]bool{w.ID(): true} // as a list being built holds it
	seedLiveAgent(n, w.ID(), host.Agent{Agent: "codex", PaneID: w.Pane()})
	seedOnAgentsList(n, listed)
	if !n.attachCodexWait(t.Context(), w, startThread, "existing target") || !listed[w.ID()] || listed[startThread] {
		t.Fatalf("waiting row did not promote, or the map a build holds was edited: %v", listed)
	}
	got, _ := recordtest.Get(n.state, startThread)
	if got.SegmentRetired != target.SegmentRetired || got.RetiredAtEpoch != 7 || got.MinSegmentEpoch != 5 || got.SegmentOperation != "op" || !slices.Equal(got.SegmentInputs, target.SegmentInputs) || !reflect.DeepEqual(got.Compaction, target.Compaction) || !reflect.DeepEqual(got.IdleCompaction, target.IdleCompaction) || len(got.AutomaticCompacts) != 1 || got.DiscussionLedger != "ledger" || !reflect.DeepEqual(got.CodexGoalPause, target.CodexGoalPause) || !reflect.DeepEqual(got.AgyIdleUncompactable, target.AgyIdleUncompactable) || !reflect.DeepEqual(got.AgyIdleCompacted, target.AgyIdleCompacted) || got.CreationID != "creation" || got.Incarnation != "inc" || got.TodoCreationID != "todo" || got.StopCause != proto.StopUser || got.StopCauseAt != 11 || !got.RemoteAgent || !slices.Equal(got.Guest, target.Guest) || got.GuestKind != "meeting" || got.GuestWebRead == nil || got.GuestRoomID != "room" || got.RevokedGuestRoomID != "revoked" || !got.ExternalResume || got.LaunchTranscript != "transcript" || got.StartOpID != "start" || !got.IsSubagent || got.ParentSessionID != "parent" || got.ParentMachineID != "machine" || got.SubagentOrigin != "origin" || got.Pane != "w1:p2" {
		t.Fatalf("promotion lost target state: %+v", got)
	}
	g, gok := n.readonlyReports.Make().Grant(tok)
	pt, pok := saved[startThread]
	pw, wok := saved[w.ID()]
	if !gok || g.Session() != startThread || g.Pane() != "w1:p2" || !pok || !wok || pw.Pane != "" || pt.CreationID != "creation" || pt.TodoCreationID != "todo" || pt.StopCauseAt != 11 || pt.GuestKind != "meeting" || !pt.SegmentRetired || !pt.RemoteAgent || !reflect.DeepEqual(pt.Compaction, target.Compaction) || !slices.Equal(pt.Guest, target.Guest) {
		t.Fatalf("promotion grant=%+v ok=%v persistence target=%+v row=%+v", g, gok, pt, pw)
	}
}

// waitingRow is a node with a Codex that waits in w1:p2 for its first message.
func waitingRow(t *testing.T) (*Node, *fakeHerdr, *panes.Wait) {
	t.Helper()
	n, f, home, cwd := codexWaitNode(t)
	writeWaitRollout(t, home, cwd, startThread, time.Now(), "First words") // the thread its Codex is found to run
	f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", "", proto.StatusIdle, "w1:p2", "w1:t2", "w1", cwd, "")}, nil))
	n.openCodexWait(t.Context(), "w1:p2", cwd, "codex", "", modelExecution{}, time.Now(), "")
	return n, f, n.codexWaitOf("w1:p2")
}

// A scan whose merge is refused leaves no word of a thread behind for the row to be attached by.
func TestARefusedScanTellsAWaitingRowNothing(t *testing.T) {
	n, _, w := waitingRow(t)
	row := host.Agent{Agent: "codex", PaneID: w.Pane()}
	named := row
	named.AgentSession = &host.AgentSession{Source: "herdr:codex", Agent: "codex", Kind: "id", Value: startThread}
	epoch, _ := n.panes.BeginRefresh(host.Herdr)
	older, _, err := n.panes.AcceptAnswers(epoch, nil, false)
	mustNoErr(t, err)
	newer, _, err := n.panes.AcceptAnswers(epoch, nil, false)
	mustNoErr(t, err)
	if committed, _ := n.setAgentsAtGen([]host.Agent{row}, epoch, newer, nil); !committed {
		t.Fatal("the newer scan was refused")
	}
	if committed, _ := n.setAgentsAtGen([]host.Agent{named}, epoch, older, nil); committed {
		t.Fatal("the older scan was taken")
	}
	if thread, titled := w.Threads(); thread != "" || titled != "" {
		t.Fatalf("the refused scan named %q %q", thread, titled)
	}
	last, _, err := n.panes.AcceptAnswers(epoch, nil, false)
	mustNoErr(t, err)
	if committed, _ := n.setAgentsAtGen([]host.Agent{named}, epoch, last, nil); !committed {
		t.Fatal("the last scan was refused")
	}
	if thread, _ := w.Threads(); thread != startThread {
		t.Fatalf("the scan that was taken named %q", thread)
	}
}

// The look for a thread outlasts its connection by a round. What it finds then ends or moves no grant that the next
// connection gave in the pane.
func TestALookOfAnEndedConnectionEndsNoGrant(t *testing.T) {
	for name, tc := range map[string]struct {
		next string // whom the next connection has in the pane: the same row, or another session
		look func(n *Node, w *panes.Wait)
	}{
		"its Codex is gone": {sidB, func(n *Node, w *panes.Wait) {
			for range codexWaitGone {
				n.codexWaitGone(t.Context(), w)
			}
		}},
		"its thread came": {"", func(n *Node, w *panes.Wait) { n.attachCodexWait(t.Context(), w, startThread, "the last round") }},
	} {
		t.Run(name, func(t *testing.T) {
			old, f, w := waitingRow(t)
			life, end := context.WithCancel(t.Context())
			old.serveCtx = life
			next := &Node{state: newRecords(), bin: old.bin}
			next.readonlyReports.Set(old.readonlyReports.Make())
			end()
			session := cmp.Or(tc.next, w.ID())
			token := bindReadonlyReport(t, next, w.Pane(), session)
			f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
			f.reply("pane.get", map[string]any{"pane": map[string]any{"pane_id": w.Pane(), "agent": nil}})
			_ = old.refreshHosts(t.Context())
			tc.look(old, w)
			if old.panes.View().WaitByID(w.ID()) == w {
				t.Fatal("the row still waits: the look did nothing")
			}
			if g, ok := next.readonlyReports.Get().Grant(token); !ok || g.Session() != session {
				t.Fatalf("the next connection's grant is there %v, for %q, want %q", ok, g.Session(), session)
			}
		})
	}
}

func TestWaitPromotionWriteOrder(t *testing.T) {
	const pane = "w1:p2"
	waitID, thread := "wait-row", startThread
	setup := func(t *testing.T, manual bool, seedRow bool, replaceWith *panes.Wait) (*record.Store, *panes.PaneBook, panes.GrantStore, *panes.Wait, *[]string) {
		t.Helper()
		s := newRecords()
		var book panes.PaneBook
		grants := new(Node).paneGrants()
		w := panes.NewWait(waitID, pane, "", time.Time{}, manual, "")
		book.AddWait(grants, w, "")
		if replaceWith != nil {
			book.AddWait(grants, replaceWith, "")
		}
		if seedRow {
			recordtest.Set(s, waitID, recordtest.Row{Launcher: "codex", Pane: pane, Cwd: "/w"})
		}
		var order []string
		recordtest.OnSave(s, func(id string, _ recordtest.Row) { order = append(order, id) })
		return s, &book, grants, w, &order
	}
	run := func(s *record.Store, book *panes.PaneBook, grants panes.GrantStore, w *panes.Wait) bool {
		return s.PromoteWait(w, thread, func(promote func(*panes.PaneBook, panes.GrantStore, time.Time)) {
			promote(book, grants, time.Now())
		})
	}

	t.Run("thread then wait row: two writes", func(t *testing.T) {
		s, book, grants, w, order := setup(t, false, true, nil)
		if !run(s, book, grants, w) {
			t.Fatal("promotion failed")
		}
		if got := *order; !slices.Equal(got, []string{thread, waitID}) {
			t.Fatalf("writes = %v, want [%s %s]", got, thread, waitID)
		}
		if st, _ := recordtest.Get(s, waitID); st.Pane != "" {
			t.Fatalf("wait row pane = %q, want cleared", st.Pane)
		}
	})

	t.Run("manual wait clears only its row: one write", func(t *testing.T) {
		s, book, grants, w, order := setup(t, true, true, nil)
		if !run(s, book, grants, w) {
			t.Fatal("promotion failed")
		}
		if got := *order; !slices.Equal(got, []string{waitID}) {
			t.Fatalf("writes = %v, want [%s]", got, waitID)
		}
	})

	t.Run("unknown wait writes nothing", func(t *testing.T) {
		s, book, grants, _, order := setup(t, false, true, nil)
		w := panes.NewWait("other", pane, "", time.Time{}, false, "")
		if run(s, book, grants, w) {
			t.Fatal("an unregistered wait promoted")
		}
		if len(*order) != 0 {
			t.Fatalf("writes = %v, want none", *order)
		}
	})

	t.Run("same-id replacement invalidates the old wait", func(t *testing.T) {
		s, book, grants, w, order := setup(t, false, true, panes.NewWait(waitID, pane, "", time.Time{}, false, ""))
		if run(s, book, grants, w) {
			t.Fatal("the old wait object promoted after a same-id replacement")
		}
		if len(*order) != 0 {
			t.Fatalf("writes = %v, want none", *order)
		}
	})
}
