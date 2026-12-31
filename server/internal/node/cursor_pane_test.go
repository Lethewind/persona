package node

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

const (
	cursorPaneConv  = "d347d7ba-2fc0-455e-b4b4-cc1af2b96f96"
	cursorPaneOther = "6c2b8c00-1111-4111-8111-111111111111"
	cursorPaneCwd   = "/work/stargaze"
	cursorPane      = "w5:p1"
)

func cursorToolLine(name string, input map[string]any) string {
	b, _ := json.Marshal(map[string]any{"role": "assistant", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_use", "name": name, "input": input}}}})
	return string(b)
}

// testPlacement is an observePlacement that reports fixed book values for
// state-only tests without a Node.
func testPlacement(holder, at string, ran time.Time) record.ObservePlacement {
	return func(_, _ string, _ func() time.Time, found func(string, string, time.Time)) {
		found(holder, at, ran)
	}
}

const cursorTurnEnded = `{"type":"turn_ended","status":"success"}`

// writeCursorPaneChat lays out a conversation as cursor-agent does for cwd: chats/<md5(cwd)>/<uuid>/meta.json and
// projects/<slug>/agent-transcripts/<uuid>/<uuid>.jsonl. It returns the transcript.
func writeCursorPaneChat(t *testing.T, root, cwd, native, title string, created time.Time, lines ...string) string {
	t.Helper()
	chat := filepath.Join(cursor.WorkspaceDir(root, cwd), native)
	mustNoErr(t, os.MkdirAll(chat, 0o700))
	mustNoErr(t, os.WriteFile(filepath.Join(chat, "store.db"), nil, 0o600))
	meta, _ := json.Marshal(map[string]any{"schemaVersion": 1, "createdAtMs": created.UnixMilli(), "hasConversation": true,
		"title": title, "cwd": cwd})
	if err := os.WriteFile(filepath.Join(chat, "meta.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "projects", "work-stargaze", "agent-transcripts", native)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, native+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type cursorHookExtra struct {
	TranscriptPath *string `json:"transcript_path"`
	Command        string  `json:"command,omitempty"`
	Status         string  `json:"status,omitempty"`
}

func cursorHook(t *testing.T, n *Node, pane, event, conv string, extra *cursorHookExtra) {
	t.Helper()
	in := struct {
		Conversation string `json:"conversation_id"`
		Session      string `json:"session_id"`
		Event        string `json:"hook_event_name"`
		*cursorHookExtra
	}{conv, conv, event, extra}
	b, _ := json.Marshal(in)
	body, ok := nodeclient.CursorReportJSON(event, b)
	if !ok {
		t.Fatalf("not a report: %s", b)
	}
	if res := n.cursorHookKind(sockRequest{Kind: nodeclient.CursorHookKind, Input: body, Pane: pane}); res["ok"] != true {
		t.Fatalf("report refused: %v", res)
	}
}

func cursorPaneAgent(status, title string) (string, host.Agent) {
	a := host.Agent{Agent: cursorAgent, PaneID: cursorPane, AgentStatus: status, Cwd: cursorPaneCwd, Title: title}
	return otherSession(a), a
}

func paneItems(t *testing.T, n *Node, id string, a host.Agent) map[string]any {
	t.Helper()
	res, err, handled := n.cursorPaneCall(context.Background(), "session.items", id, a, json.RawMessage(`{"limit":50}`))
	if err != nil || !handled {
		t.Fatalf("items: %v %v", err, handled)
	}
	return res.(map[string]any)
}

// The hooks link the pane to its conversation: its items are the transcript's, text and tool steps, whether or not
// Cursor's history is switched on; the conversation's own row is left out of the list and the history.
func TestCursorPaneReadsTheHookedConversation(t *testing.T) {
	n, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root := filepath.Join(home, ".cursor")
	path := writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneConv, "Git Status Report", time.Now(),
		cursorLine("user", "<user_query>\nrun git status\n</user_query>"),
		cursorToolLine("Shell", map[string]any{"command": "git status", "working_directory": cursorPaneCwd}),
		cursorLine("assistant", "clean tree"), cursorTurnEnded)
	id, a := cursorPaneAgent(proto.StatusIdle, "Git Status Report")

	page := paneItems(t, n, id, a)
	if items := page["items"].([]proto.Item); len(items) != 1 || items[0].Kind != "notice" || !strings.HasPrefix(page["history"].(string), "cursor-pane:") {
		t.Fatalf("an unlinked pane (started by the person, no hooks) reads as a notice: %+v", page)
	}

	cursorHook(t, n, cursorPane, "sessionStart", cursorPaneConv, &cursorHookExtra{})
	native, got, ok := n.cursorPaneLink(id, a)
	if !ok || native != cursorPaneConv || got != path {
		t.Fatalf("link = %q %q %v, want the transcript found by its id", native, got, ok)
	}
	items := paneItems(t, n, id, a)["items"].([]proto.Item)
	if len(items) != 3 || items[0].Text != "run git status" || items[1].Kind != "tool_use" || items[1].ToolName != "Shell" ||
		!strings.Contains(string(items[1].ToolInput), "git status") || items[2].Text != "clean tree" {
		t.Fatalf("items: %+v", items)
	}

	// The list: the pane's row is the conversation's, its stored row is not listed again, nor in the history.
	n.setCursorHistory(true)
	seedLiveAgent(n, id, a)
	var s proto.Session
	for _, r := range n.sessionListIn(t.Context(), false, newListRound()) {
		switch r.SessionID {
		case id:
			s = r
		case cursor.IDPrefix + cursorPaneConv:
			t.Fatal("the pane's conversation is listed twice")
		}
	}
	if s.Rev == 0 || s.LastText != "clean tree" || s.UpdatedAt.IsZero() {
		t.Fatalf("row %+v", s)
	}
	q, _ := historywire.Parse(time.Now().Add(-24*time.Hour).Format(time.RFC3339Nano), "", "", 0, time.Now())
	for _, it := range n.cursorHistory(q, false, nil) {
		if it.V.Session.SessionID == cursor.IDPrefix+cursorPaneConv {
			t.Fatal("the pane's conversation is in the history twice")
		}
	}

	// The switch off: the pane still reads its conversation (Persona shows that pane).
	n.setCursorHistory(false)
	if items := paneItems(t, n, id, a)["items"].([]proto.Item); len(items) != 3 {
		t.Fatalf("with the history switch off: %+v", items)
	}

	// /new in the pane: the next sessionStart moves the link.
	writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneOther, "Another", time.Now(), cursorLine("user", "<user_query>\nnext\n</user_query>"))
	cursorHook(t, n, cursorPane, "sessionStart", cursorPaneOther, nil)
	if native, _, _ := n.cursorPaneLink(id, a); native != cursorPaneOther {
		t.Fatalf("after /new: %q", native)
	}
	// A subagent's tool events do not move it.
	cursorHook(t, n, cursorPane, "beforeShellExecution", cursorPaneConv, &cursorHookExtra{Command: "ls"})
	if native, _, _ := n.cursorPaneLink(id, a); native != cursorPaneOther {
		t.Fatalf("a tool event of another conversation moved the link: %q", native)
	}
}

// cursorHookKind rejects hook socket requests that lack a valid conversation id or a pane.
func TestCursorHookKindRequiresValidInputAndPane(t *testing.T) {
	n, _ := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	if res := n.cursorHookKind(sockRequest{Kind: nodeclient.CursorHookKind, Input: json.RawMessage(`{"event":"stop","conversation":"x"}`), Pane: cursorPane}); res["ok"] != false {
		t.Fatal("accepted a report without a conversation id")
	}
	if res := n.cursorHookKind(sockRequest{Kind: nodeclient.CursorHookKind, Input: json.RawMessage(`{"event":"stop","conversation":"` + cursorPaneConv + `"}`)}); res["ok"] != false {
		t.Fatal("accepted a report without a pane")
	}
}

// A live Cursor pane upgrades from its fallback id (cursor-<pane>) to its canonical single id (cursor-cli-<uuid>) once
// linked, aliases the fallback id so in-flight callers keep working, migrates persisted state, and never lists the
// conversation twice alongside cursorOfflineRows.
func TestCursorPaneSingleIDFromHookAndAlias(t *testing.T) {
	n, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root := filepath.Join(home, ".cursor")
	writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneConv, "Git Status Report", time.Now(),
		cursorLine("user", "<user_query>\nrun git status\n</user_query>"),
		cursorLine("assistant", "clean tree"), cursorTurnEnded)
	n.setCursorHistory(true)

	fallback, a := cursorPaneAgent(proto.StatusIdle, "cursor-agent")
	recordtest.Put(n.state, fallback, recordtest.Row{Pane: cursorPane, Launcher: cursorAgent, Cwd: cursorPaneCwd, StartedAt: time.Now().UTC()})
	n.setAgents([]host.Agent{a})
	if _, ok := n.agent(fallback); !ok {
		t.Fatalf("unlinked pane not listed under fallback id %q", fallback)
	}

	// Hook names the conversation: the pane upgrades to cursor-cli-<uuid>, aliases cursor-w5-p1, and migrates state.
	cursorHook(t, n, cursorPane, "sessionStart", cursorPaneConv, nil)
	n.setAgents([]host.Agent{a})
	want := cursor.IDPrefix + cursorPaneConv
	if n.panes.View().Agent(want).PaneID == "" || n.panes.View().Agent(fallback).PaneID != "" {
		t.Fatalf("linked pane listed as %v, want %q alone and not %q", n.panes.View().AgentsSnapshot(), want, fallback)
	}
	if got := n.resolveAlias(fallback); got != want {
		t.Fatalf("resolveAlias(%q) = %q, want %q", fallback, got, want)
	}
	if st, ok := recordtest.Get(n.state, want); !ok || st.Pane != cursorPane {
		t.Fatalf("state not migrated to %q: %+v %v", want, st, ok)
	}
	if n.cursorStored("session.send", want) {
		t.Fatalf("cursorStored must yield to the live pane for %q", want)
	}

	// sessionList contains only the single live row (no duplicate offline row, no fallback row).
	cursorRows := slices.DeleteFunc(n.sessionList(context.Background(), false), func(r proto.Session) bool { return r.Agent != cursorAgent })
	if len(cursorRows) != 1 || cursorRows[0].SessionID != want || cursorRows[0].PaneID != cursorPane ||
		cursorRows[0].Capabilities == nil || !cursorRows[0].Capabilities.Send {
		t.Fatalf("expected single live cursor row %q, got %+v", want, cursorRows)
	}

	// /new switches the pane to another conversation; only the Pane moves, not TaskID/Model/Launcher metadata.
	recordtest.Edit(n.state, want, func(v *recordtest.Row) bool {
		v.TaskID, v.Model = "task-123", "gpt-5"
		return true
	})
	writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneOther, "Next", time.Now(),
		cursorLine("user", "<user_query>\nnext\n</user_query>"), cursorTurnEnded)
	cursorHook(t, n, cursorPane, "sessionStart", cursorPaneOther, nil)
	n.setAgents([]host.Agent{a})
	nextID := cursor.IDPrefix + cursorPaneOther
	if n.panes.View().Agent(nextID).PaneID == "" || n.panes.View().Agent(want).PaneID != "" {
		t.Fatalf("after /new listed as %v, want %q alone and not %q", n.panes.View().AgentsSnapshot(), nextID, want)
	}
	if st, ok := recordtest.Get(n.state, nextID); !ok || st.Pane != cursorPane || st.TaskID != "" || st.Model != "" || st.Launcher != "" {
		t.Fatalf("new conversation %q after /new should only carry Pane, got %+v %v", nextID, st, ok)
	}
	if st, ok := recordtest.Get(n.state, want); !ok || st.Pane != "" || st.TaskID != "task-123" || st.Model != "gpt-5" {
		t.Fatalf("old conversation %q should keep its metadata with Pane cleared, got %+v %v", want, st, ok)
	}
}

// Without hooks or Persona launch state (manual start or node restart), the foreground process's open Cursor files
// identify the pane directly as cursor-cli-<uuid>.
func TestCursorPaneSingleIDFromOpenFiles(t *testing.T) {
	n, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root := filepath.Join(home, ".cursor")
	writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneConv, "Manual Chat", time.Now(),
		cursorLine("user", "<user_query>\nhi\n</user_query>"), cursorTurnEnded)

	storeDB := filepath.Join(cursor.WorkspaceDir(root, cursorPaneCwd), cursorPaneConv, "store.db")
	t.Cleanup(cursor.SetOpenFilesForTest(func(_ context.Context, pid int) ([]string, bool) {
		switch pid {
		case 4242:
			return []string{"/dev/pts/1", storeDB + " (deleted)"}, true
		case 4243:
			otherDB := filepath.Join(cursor.WorkspaceDir(root, cursorPaneCwd), cursorPaneOther, "store.db")
			return []string{storeDB, otherDB}, true // ambiguous: two conversations
		default:
			return nil, false
		}
	}))

	_, a := cursorPaneAgent(proto.StatusIdle, "cursor-agent")
	a.ForegroundPID = 4242
	n.setAgents([]host.Agent{a})
	want := cursor.IDPrefix + cursorPaneConv
	if _, ok := n.agent(want); !ok {
		t.Fatalf("process open-file probe did not list pane as %q", want)
	}

	// Ambiguous open files (two distinct UUIDs) fall back to cursor-<pane>.
	b := host.Agent{Agent: cursorAgent, PaneID: "w9:p1", AgentStatus: proto.StatusIdle, Cwd: cursorPaneCwd, ForegroundPID: 4243}
	n.setAgents([]host.Agent{b})
	if _, ok := n.agent(otherSession(b)); !ok {
		t.Fatalf("ambiguous open-file probe did not fall back to %q", otherSession(b))
	}
}

// After a node restart, a persisted pane binding in n.panes restores cursor-cli-<uuid> before any new hook fires,
// while a fresh Persona launch on that pane ignores any stale binding.
func TestCursorPaneSingleIDRestoresFromPersistedBinding(t *testing.T) {
	n, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	writeCursorPaneChat(t, filepath.Join(home, ".cursor"), cursorPaneCwd, cursorPaneConv, "Restored", time.Now().Add(-time.Minute),
		cursorLine("user", "<user_query>\nhi\n</user_query>"), cursorTurnEnded)

	want := cursor.IDPrefix + cursorPaneConv
	n.bindPaneSeen(cursorPane, want, time.Now)

	fallback, a := cursorPaneAgent(proto.StatusIdle, "Restored")
	n.setAgents([]host.Agent{a})
	if _, ok := n.agent(want); !ok {
		t.Fatalf("persisted binding did not restore pane as %q", want)
	}

	// A fresh Persona launch in the same pane must not reuse the stale binding.
	n.noteCursorLaunch(cursorPane, cursorPaneCwd, time.Now())
	n.setAgents([]host.Agent{a})
	if _, ok := n.agent(fallback); !ok {
		t.Fatalf("fresh launch reused stale persisted binding instead of fallback %q", fallback)
	}
}

// A scan writes what it found once it has let go of the bindings. A conversation bound to the pane since then keeps it,
// in the records too: the scan's own goes neither there nor over the pane of the one bound now.
func TestCursorScanYieldsToALaterBind(t *testing.T) {
	n, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	n.setCursorHistory(true)
	_, a := cursorPaneAgent(proto.StatusIdle, "cursor-agent")
	found, bound := cursor.IDPrefix+cursorPaneConv, cursor.IDPrefix+sidB
	recordtest.Put(n.state, bound, recordtest.Row{Cwd: home, StartedAt: time.Now().Add(-time.Hour)})
	n.bindPaneSeen(cursorPane, bound, time.Now)
	for _, tc := range [][2]string{{cursorPane, bound}, {cursorPane, sidC}, {"w9:p9", bound}} { // bound again, another's, or gone
		relabelPane(n, cursorPane, found) // the scan's
		n.bindPaneSeen(tc[0], tc[1], time.Now)
		n.state.RecordPaneMove(found, cursorPane, time.Now, n.observePlacement, bound)
		if _, wrote := recordtest.Get(n.state, found); recordtest.Of(n.state, bound).Pane != tc[0] || wrote != (tc[0] != cursorPane) {
			t.Fatalf("%s bound: %s recorded in %q, and what the scan found written: %v", tc, bound, recordtest.Of(n.state, bound).Pane, wrote)
		}
	}
	recordtest.OnSave(n.state, func(string, recordtest.Row) { runtime.Gosched() })
	for range 1000 {
		n.bindPaneSeen(cursorPane, bound, time.Now)
		cursorHook(t, n, cursorPane, "sessionStart", cursorPaneConv, nil)
		var both sync.WaitGroup
		both.Go(func() { n.setAgents([]host.Agent{a}) })
		both.Go(func() { n.bindPaneSeen(cursorPane, bound, time.Now) })
		both.Wait()
		now := n.panes.View().Session(cursorPane)
		if st, _ := recordtest.Get(n.state, now); st.Pane != cursorPane || n.state.Panes()[cursorPane] != now {
			t.Fatalf("the pane is %s's, whose record names %q; a restart restores %s (the scan found %s)", now, st.Pane, n.state.Panes()[cursorPane], found)
		}
	}
}

// A start record goes over to the conversation a scan found, with all it restricts, wherever that one is by the time the
// scan writes. Only the pane follows the bindings: the record of the session in it stays, and a restart restores it.
func TestCursorScanHandsTheStartRecordOver(t *testing.T) {
	fallback, a := cursorPaneAgent(proto.StatusIdle, "cursor-agent")
	found, other, now := cursor.IDPrefix+cursorPaneConv, "w9:p9", time.Now() // sidB was in other before, later than the start
	for name, tc := range map[string]struct{ old, pane, session, want string }{
		"still in the pane":         {fallback, cursorPane, found, cursorPane},
		"moved to another":          {fallback, other, found, other},
		"taken over by another":     {fallback, cursorPane, sidB, ""},
		"back with the placeholder": {fallback, cursorPane, fallback, ""},
		"back with a real session":  {sidA, cursorPane, sidA, ""},
	} {
		t.Run(name, func(t *testing.T) {
			n, home := testNode(t)
			t.Setenv("PERSONA_CURSOR_HOME", "")
			start := recordtest.Row{Launcher: cursorAgent, Cwd: home, Pane: cursorPane, StartedAt: now.Add(-time.Hour), DispatchReadonly: true, BoundaryConstraints: &proto.BoundaryConstraints{NoOutwardSend: true}}
			recordtest.Load(n.state, map[string]recordtest.Row{tc.old: start, sidB: {Pane: other, StartedAt: now.Add(-2 * time.Hour), RanAt: now.Add(-time.Minute).Unix()}})
			n.panes.RestoreMissing(map[string]string{cursorPane: tc.old})
			seedLiveAgents(n, map[string]host.Agent{tc.old: {Agent: cursorAgent, PaneID: cursorPane}})
			cursorHook(t, n, cursorPane, "sessionStart", cursorPaneConv, nil)
			release := recordtest.HoldWrites(n.state) // the scan's write waits for it
			scanned := make(chan struct{})
			go func() { n.setAgents([]host.Agent{a}); close(scanned) }()
			waitFor(t, "the scan's binding", func() bool { n.mu.Lock(); defer n.mu.Unlock(); return n.panes.View().Session(cursorPane) == found })
			n.mu.Lock()
			n.panes.Bind(n.paneGrants(), tc.pane, tc.session)
			n.mu.Unlock()
			release()
			<-scanned
			st, old, restored := recordtest.Of(n.state, found), recordtest.Of(n.state, tc.old), n.state.Panes()[tc.pane]
			if st.Pane != tc.want || (old.Pane == cursorPane) != (tc.session == tc.old) || st.Launcher != start.Launcher ||
				tc.session != sidB && restored != tc.session { // sidB's own bind would have recorded it
				t.Errorf("recorded in %q, want %q, started by %q; the start's record names %q; a restart restores %q", st.Pane, tc.want, st.Launcher, old.Pane, restored)
			}
			n.setAgents([]host.Agent{a})
			if st = recordtest.Of(n.state, found); !st.DispatchReadonly || !st.BoundaryConstraints.Equal(start.BoundaryConstraints) {
				t.Errorf("after the next scan: read-only %v, limits %+v", st.DispatchReadonly, st.BoundaryConstraints)
			}
		})
	}
}

// A scan can name the real conversation while its start still writes under the pane's placeholder: before the start's record,
// or between that and the visitor mark, the taint and the limits, which come after the first message. All of it is the
// conversation's. omp has the same placeholder, and its extension names the session.
func TestStartFollowsTheSessionAScanFinds(t *testing.T) {
	withPiFamilyGrace(t, 200*time.Millisecond)
	limits := &proto.BoundaryConstraints{NoOutwardSend: true}
	for _, kind := range []string{cursorAgent, ompAgent} {
		for _, when := range []string{"before the record", "after the record"} {
			t.Run(kind+" "+when, func(t *testing.T) {
				n, f, home, rh := piHerdrNode(t)
				t.Setenv("PERSONA_CURSOR_HOME", "")
				cwd, a := mkdir(t, filepath.Join(home, "proj")), host.Agent{Agent: kind, PaneID: "w1:p2"}
				fallback, real := otherSession(a), cursor.IDPrefix+cursorPaneConv
				name := func() { cursorHook(t, n, a.PaneID, "sessionStart", cursorPaneConv, nil) }
				if kind == ompAgent {
					real = ompSID
					rt := ompExtensionIdle(t, rh, "omp-late")
					name = func() {
						_ = rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{map[string]any{"session_id": real, "status": "idle", "pane_id": a.PaneID, "cwd": cwd}}})
						waitFor(t, "the extension's list", func() bool { return rh.reg.ownerOf(real) != nil })
					}
				}
				f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
				made := map[string]any{"workspace": map[string]any{"workspace_id": "w1"}, "tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": a.PaneID}}
				f.reply("workspace.create", made)
				f.reply("tab.create", made)
				listed := func(id string) bool { _, ok := n.agent(id); return ok }
				var once sync.Once
				f.after(func(c herdrCall) {
					if c.Method != "pane.send_input" || !strings.Contains(c.String(), kind) {
						return
					}
					f.handle("session.snapshot", func(map[string]any) any {
						if _, recorded := recordtest.Get(n.state, fallback); recorded && when == "after the record" {
							once.Do(name) // the start's own look at the pane, for its answer, is the scan
						}
						return snapshot(nil, nil, []any{agentOf(kind, "", proto.StatusIdle, a.PaneID, "w1:t2", "w1", cwd, kind)}, nil)
					})
				})
				ctx := lookedUp{t.Context(), func(key any) { // the start asks for this one with the id read and its record not written
					if key == (sessionClearKey{}) && when == "before the record" && listed(fallback) {
						once.Do(func() { name(); mustNoErr(t, n.refreshHosts(context.Background())) })
					}
				}}
				params, _ := json.Marshal(map[string]any{"cwd": cwd, "launcher": kind, "agent_type": kind, "visitor": true, "boundary_constraints": limits,
					"content_taint": &proto.ContentTaint{SourceClass: proto.TaintSourceWeb}, "op_id": "op", "creation_id": "creation", "incarnation": "incarnation", "todo_creation_id": "todo_1", "is_subagent": true, "parent_session_id": sidB})
				res, err := n.handle(ctx, "session.start", params)
				mustNoErr(t, err)
				launch, _ := n.launches.Of(a.PaneID)
				if s := nodekit.StartResultSession(res, nil); s == nil || s.SessionID != real || launch.ID != real {
					t.Errorf("answered %+v, resumes %q, want %s", s, launch.ID, real)
				}
				once.Do(func() { t.Error("no scan came between the start's writes") })
				mustNoErr(t, n.refreshHosts(context.Background()))
				st, _ := recordtest.Get(n.state, real)
				if old, _ := recordtest.Get(n.state, fallback); old.Pane != "" || old.StartOpID+old.CreationID+old.TodoCreationID+old.ParentSessionID != "" {
					t.Errorf("%s still has %+v", fallback, old)
				}
				if st.Launcher != kind || st.Pane != a.PaneID || !n.sessionFlags().Visitor(real) || !n.sessionBoundaryConstraints(real).Equal(limits) || !n.hasSessionContentTaint(real) ||
					st.StartOpID != "op" || st.CreationID != "creation" || st.TodoCreationID != "todo_1" || st.ParentSessionID != sidB {
					t.Errorf("%s: limits %+v, taint %+v, record %+v", real, st.BoundaryConstraints, st.ContentTaint, st)
				}
			})
		}
	}
}

// lookedUp is a context that tells of each key it is asked for.
type lookedUp struct {
	context.Context
	asked func(key any)
}

func (c lookedUp) Value(key any) any { c.asked(key); return c.Context.Value(key) }

// A visitor's start whose pane turns out to run a conversation known before it is refused, and that one is not marked. Nor
// does a start's request to clear the taint reach it.
func TestStartLeavesAKnownSessionAlone(t *testing.T) {
	n, _ := testNode(t)
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: ompAgent, ContentTaint: &proto.ContentTaint{SourceClass: proto.TaintSourceWeb}})
	seedAlias(n, "omp-w1-p2", sidA, "w1:p2")
	err := n.noteUnisolatedVisitorStart(map[string]bool{sidA: true}, true, &proto.Session{SessionID: "omp-w1-p2"}, nil, ompAgent)
	n.applySessionContentTaint("omp-w1-p2", nil, true)
	if err == nil || n.sessionFlags().Visitor(sidA) || !n.hasSessionContentTaint(sidA) {
		t.Errorf("err %v, marked %v, tainted %v", err, n.sessionFlags().Visitor(sidA), n.hasSessionContentTaint(sidA))
	}
}

// A manually started Cursor pane (no prior Persona start record) persists its pane binding when linked by a hook,
// so a fresh Node instance after restart still lists the idle conversation as a single row without marking it
// StartedByPersona.
func TestCursorPaneManualHookPersistsAcrossRestart(t *testing.T) {
	n1, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root := filepath.Join(home, ".cursor")
	writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneConv, "Manual Restart", time.Now().Add(-time.Minute),
		cursorLine("user", "<user_query>\nhello\n</user_query>"),
		cursorLine("assistant", "world"), cursorTurnEnded)
	n1.setCursorHistory(true)

	// Capture every persisted session state write as the hub would store it.
	saved := map[string]recordtest.Row{}
	recordtest.OnSave(n1.state, func(id string, v recordtest.Row) { saved[id] = v })

	_, a := cursorPaneAgent(proto.StatusIdle, "cursor-agent")
	n1.setAgents([]host.Agent{a})
	cursorHook(t, n1, cursorPane, "sessionStart", cursorPaneConv, nil)
	n1.setAgents([]host.Agent{a})

	want := cursor.IDPrefix + cursorPaneConv
	if st, ok := saved[want]; !ok || st.Pane != cursorPane || st.Launcher != "" || n1.startedByPersona(&proto.Session{SessionID: want}) {
		t.Fatalf("manual hook link did not persist pane-only state for %q, not started by Persona: %+v %v", want, st, ok)
	}

	// Simulate a node restart: brand-new Node with empty cursorPanes.reports and no open-file probe (ForegroundPID 0),
	// restoring n.state and n.panes the same way fetchState does.
	n2, _ := testNode(t)
	n2.home = home
	recordtest.Load(n2.state, saved)
	n2.panes.RestoreMissing(n2.state.Panes())
	n2.setCursorHistory(true)
	n2.setAgents([]host.Agent{a})

	cursorRows := slices.DeleteFunc(n2.sessionList(context.Background(), false), func(r proto.Session) bool { return r.Agent != cursorAgent })
	if len(cursorRows) != 1 || cursorRows[0].SessionID != want || cursorRows[0].PaneID != cursorPane {
		t.Fatalf("after restart, want single live row %q, got %+v", want, cursorRows)
	}
	if n2.startedByPersona(&cursorRows[0]) {
		t.Fatalf("after restart, manual cursor session %q was wrongly marked StartedByPersona", want)
	}
}

// A client or task still addressing the pre-upgrade fallback id (cursor-<pane>) after the pane upgrades to
// cursor-cli-<uuid> continues to reach the live pane for session.items, session.info, and session.send.
func TestCursorPaneFallbackAliasRoutesRPCs(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root := filepath.Join(home, ".cursor")
	writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneConv, "Continue Chat", time.Now(),
		cursorLine("user", "<user_query>\nfirst\n</user_query>"),
		cursorLine("assistant", "done"), cursorTurnEnded)
	n.setCursorHistory(true)

	f.reply("agent.prompt", map[string]any{"ok": true})

	fallback, a := cursorPaneAgent(proto.StatusIdle, "cursor-agent")
	n.setAgents([]host.Agent{a})
	cursorHook(t, n, cursorPane, "sessionStart", cursorPaneConv, nil)
	n.setAgents([]host.Agent{a})

	// session.items using the old fallback id returns the linked transcript.
	itemsRaw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": fallback, "limit": 50})
	mustNoErr(t, err)
	var itemsRes struct{ Items []proto.Item }
	if err := json.Unmarshal(itemsRaw, &itemsRes); err != nil || len(itemsRes.Items) != 2 || itemsRes.Items[1].Text != "done" {
		t.Fatalf("session.items via fallback = %s (%v)", itemsRaw, err)
	}

	// session.info using the old fallback id resolves to the canonical native conversation.
	infoRaw, err := nodeCall(t, n, "session.info", map[string]any{"session_id": fallback})
	mustNoErr(t, err)
	var infoRes struct {
		SessionID       string `json:"session_id"`
		NativeSessionID string `json:"native_session_id"`
	}
	if err := json.Unmarshal(infoRaw, &infoRes); err != nil || infoRes.SessionID != cursor.IDPrefix+cursorPaneConv || infoRes.NativeSessionID != cursorPaneConv {
		t.Fatalf("session.info via fallback = %s (%v)", infoRaw, err)
	}

	// session.send using the old fallback id drives the live herdr pane (not refused as read-only).
	_, err = nodeCall(t, n, "session.send", map[string]any{"session_id": fallback, "text": "follow up"})
	mustNoErr(t, err)
	if prompts := f.trace("agent.prompt"); len(prompts) != 1 || !strings.Contains(prompts[0], cursorPane) {
		t.Fatalf("agent.prompt calls = %v", prompts)
	}
}

// A pane Persona started before a node restart (its start record still under the pane's placeholder id) keeps
// being Persona's once the fresh node links it to cursor-cli-<uuid>: the record moves with the pane instead of
// being replaced by a pane-only one, as the first link before a restart does (the upgrade from cursor-<pane> rows).
func TestCursorPanePersonaStartSurvivesRestartLink(t *testing.T) {
	n1, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	writeCursorPaneChat(t, filepath.Join(home, ".cursor"), cursorPaneCwd, cursorPaneConv, "Started", time.Now().Add(-time.Minute),
		cursorLine("user", "<user_query>\nhi\n</user_query>"), cursorLine("assistant", "ok"), cursorTurnEnded)
	fallback, a := cursorPaneAgent(proto.StatusIdle, "Started")
	saved := map[string]recordtest.Row{}
	recordtest.OnSave(n1.state, func(id string, v recordtest.Row) { saved[id] = v })
	recordtest.Put(n1.state, fallback, recordtest.Row{Launcher: "cursor", Pane: cursorPane, Cwd: cursorPaneCwd})
	if !n1.startedByPersona(&proto.Session{SessionID: fallback}) {
		t.Fatalf("setup: %q should be Persona's", fallback)
	}

	n2, _ := testNode(t)
	n2.home = home
	recordtest.Load(n2.state, saved)
	recordtest.OnSave(n2.state, func(id string, v recordtest.Row) { saved[id] = v })
	n2.panes.RestoreMissing(n2.state.Panes())
	n2.setCursorHistory(true)
	// The fresh node links the pane on its first listing (as the open-file probe does live), so it was never listed
	// under the placeholder in this process.
	cursorHook(t, n2, cursorPane, "sessionStart", cursorPaneConv, nil)
	n2.setAgents([]host.Agent{a})

	want := cursor.IDPrefix + cursorPaneConv
	if _, ok := n2.agent(want); !ok {
		t.Fatalf("pane not listed as %q after restart", want)
	}
	if st := saved[want]; st.Launcher != "cursor" || st.Pane != cursorPane || !n2.startedByPersona(&proto.Session{SessionID: want}) {
		t.Fatalf("start record did not move to %q, still started by Persona: %+v", want, st)
	}
}

// Turning Cursor CLI history off stops watches of read-only stored conversations, but keeps watches of live
// linked Cursor panes running even though linked panes also use cursor-cli-<uuid> session ids.
func TestCursorHistoryOffKeepsLinkedPaneWatch(t *testing.T) {
	n, hub := runtimeNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root := filepath.Join(n.home, ".cursor")
	panePath := writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneConv, "Live Pane", time.Now(),
		cursorLine("user", "<user_query>\nhi\n</user_query>"), cursorLine("assistant", "pane initial"))
	storedPath := writeCursorPaneChat(t, root, cursorPaneCwd, cursorPaneOther, "Stored Chat", time.Now(),
		cursorLine("user", "<user_query>\nold\n</user_query>"), cursorLine("assistant", "stored initial"))

	n.setCursorHistory(true)
	_, a := cursorPaneAgent(proto.StatusIdle, "Live Pane")
	cursorHook(t, n, cursorPane, "sessionStart", cursorPaneConv, nil)
	n.setAgents([]host.Agent{a})

	paneID := cursor.IDPrefix + cursorPaneConv
	storedID := cursor.IDPrefix + cursorPaneOther
	if _, ok := n.agent(paneID); !ok {
		t.Fatalf("linked pane not registered under %q", paneID)
	}

	t.Cleanup(cursor.SetWatchEveryForTest(20 * time.Millisecond))

	if err := hub.nodePeer.Call(t.Context(), "session.watch", map[string]any{"session_id": paneID}, nil); err != nil {
		t.Fatalf("watch pane: %v", err)
	}
	if err := hub.nodePeer.Call(t.Context(), "session.watch", map[string]any{"session_id": storedID}, nil); err != nil {
		t.Fatalf("watch stored: %v", err)
	}

	n.cursor.wmu.Lock()
	pw, pok := n.cursor.watches[paneID]
	sw, sok := n.cursor.watches[storedID]
	paneStored := pok && pw.stored
	storedFlag := sok && sw.stored
	n.cursor.wmu.Unlock()
	if !pok || paneStored {
		t.Fatalf("pane watch = (%v, stored=%v), want (true, stored=false)", pok, paneStored)
	}
	if !sok || !storedFlag {
		t.Fatalf("stored watch = (%v, stored=%v), want (true, stored=true)", sok, storedFlag)
	}

	n.setCursorHistory(false)

	n.cursor.wmu.Lock()
	_, paneStillWatched := n.cursor.watches[paneID]
	_, storedStillWatched := n.cursor.watches[storedID]
	n.cursor.wmu.Unlock()
	if !paneStillWatched {
		t.Fatalf("setCursorHistory(false) cancelled linked pane watch %q", paneID)
	}
	if storedStillWatched {
		t.Fatalf("setCursorHistory(false) kept stored history watch %q", storedID)
	}

	appendLine := func(path, text string) {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(cursorLine("assistant", text) + "\n")
		_ = f.Close()
	}
	appendLine(storedPath, "stored after history off")
	appendLine(panePath, "pane after history off")

	waitFor(t, "pane watch still pushes", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		for _, p := range hub.items {
			if strings.Contains(string(p), "pane after history off") {
				return true
			}
		}
		return false
	})

	hub.mu.Lock()
	defer hub.mu.Unlock()
	for _, p := range hub.items {
		if strings.Contains(string(p), "stored after history off") {
			t.Fatalf("stopped stored watch still pushed: %s", p)
		}
	}
}

func TestCursorWorkAgentResume(t *testing.T) {
	base := "cursor-agent --model gpt-5.3-codex --trust --force"
	if got := workAgentResume(cursorAgent, base, ""); got != base {
		t.Fatalf("empty id: got %q, want %q", got, base)
	}
	if got := workAgentResume(cursorAgent, base, "cursor-w5-p1"); got != base {
		t.Fatalf("placeholder id: got %q, want %q", got, base)
	}
	if got := workAgentResume(cursorAgent, base, cursor.IDPrefix+cursorPaneConv); got != base+" --resume "+cursorPaneConv {
		t.Fatalf("canonical id: got %q, want %q", got, base+" --resume "+cursorPaneConv)
	}
	if got := workAgentResume(cursorAgent, base, strings.ToUpper(cursorPaneConv)); got != base+" --resume "+cursorPaneConv {
		t.Fatalf("raw uppercase uuid: got %q, want %q", got, base+" --resume "+cursorPaneConv)
	}
}

type cursorResumeReport struct {
	PaneID         string   `json:"pane_id"`
	Source         string   `json:"source"`
	Agent          string   `json:"agent"`
	AgentSessionID string   `json:"agent_session_id"`
	ResumeArgv     []string `json:"resume_argv"`
}

func parseCursorResumeReport(t *testing.T, raw string) cursorResumeReport {
	t.Helper()
	var rep cursorResumeReport
	body := strings.TrimPrefix(raw, "pane.report_agent_session ")
	if err := json.Unmarshal([]byte(body), &rep); err != nil {
		t.Fatalf("unmarshal report %q: %v", raw, err)
	}
	return rep
}

// A Persona-started Cursor pane initially reports a placeholder resume command without --resume. Once the pane links
// to a native conversation (cursor-cli-<uuid>), the node updates n.launches and re-reports pane.report_agent_session
// with --resume <uuid> (keeping launcher, model, --trust and mode). Moving to another conversation (/new) updates it
// again to the new UUID.
func TestCursorHoldResumeUpdatesOnLinkAndSwitch(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root := filepath.Join(home, ".cursor")
	cwd := mkdir(t, filepath.Join(home, "proj"))
	writeCursorPaneChat(t, root, cwd, cursorPaneConv, "Initial Chat", time.Now(),
		cursorLine("user", "<user_query>\nhello\n</user_query>"), cursorTurnEnded)
	writeCursorPaneChat(t, root, cwd, cursorPaneOther, "Switched Chat", time.Now(),
		cursorLine("user", "<user_query>\nnext\n</user_query>"), cursorTurnEnded)

	const pane = "w1:p11"
	fallback := otherSession(host.Agent{Agent: cursorAgent, PaneID: pane})
	recordtest.Put(n.state, fallback, recordtest.Row{Pane: pane, Launcher: cursorAgent, Cwd: cwd, Model: "gpt-5.3-codex", AppMode: proto.ModeBypass, StartedAt: time.Now().UTC()})

	// Initial holdResume registers the placeholder ID and reports without --resume.
	n.holdResume(t.Context(), n.hosts.Get(host.Herdr).(host.Launcher), pane, fallback, agentLaunch{Agent: cursorAgent, Launcher: cursorAgent, Model: "gpt-5.3-codex", Mode: proto.ModeBypass})
	waitFor(t, "initial placeholder cursor resume report", func() bool { return len(f.trace("pane.report_agent_session")) >= 1 })
	first := parseCursorResumeReport(t, f.trace("pane.report_agent_session")[0])
	if first.PaneID != pane || first.Agent != cursorAgent || first.AgentSessionID != fallback {
		t.Fatalf("initial report metadata = %+v, want pane %s agent cursor id %s", first, pane, fallback)
	}
	if len(first.ResumeArgv) != 2 || strings.Contains(first.ResumeArgv[1], "--resume") {
		t.Fatalf("unlinked cursor resume must not include --resume: %+v", first.ResumeArgv)
	}

	a := host.Agent{Agent: cursorAgent, PaneID: pane, Cwd: cwd, AgentStatus: proto.StatusIdle, Title: "cursor-agent"}
	n.setAgents([]host.Agent{a})

	// Hook links the pane to cursor-cli-<cursorPaneConv>: n.launches updates and herdr gets --resume <uuid>.
	cursorHook(t, n, pane, "sessionStart", cursorPaneConv, nil)
	n.setAgents([]host.Agent{a})
	linkedID := cursor.IDPrefix + cursorPaneConv
	waitFor(t, "linked cursor resume report", func() bool { return len(f.trace("pane.report_agent_session")) >= 2 })
	launchAfterLink, _ := n.launches.Of(pane)
	if launchAfterLink.ID != linkedID {
		t.Fatalf("n.launches[%q].ID = %q, want %q", pane, launchAfterLink.ID, linkedID)
	}
	second := parseCursorResumeReport(t, f.trace("pane.report_agent_session")[1])
	wantCmd1 := withHerdrAgent(resumeHerdrAgent(cursorAgent), "cursor-agent --model gpt-5.3-codex --trust --force --resume "+cursorPaneConv)
	wantArgv1 := inAgentEnv(n.dir, wantCmd1, dquote)
	if second.PaneID != pane || second.Agent != cursorAgent || second.AgentSessionID != linkedID ||
		len(second.ResumeArgv) != 2 || second.ResumeArgv[0] != "eval" || second.ResumeArgv[1] != wantArgv1 {
		t.Fatalf("linked resume report:\ngot:  %+v\nwant: %s", second, wantArgv1)
	}

	// Switching conversation (/new) updates n.launches and reports --resume <cursorPaneOther>.
	cursorHook(t, n, pane, "sessionStart", cursorPaneOther, nil)
	n.setAgents([]host.Agent{a})
	switchedID := cursor.IDPrefix + cursorPaneOther
	waitFor(t, "switched cursor resume report", func() bool { return len(f.trace("pane.report_agent_session")) >= 3 })
	launchAfterSwitch, _ := n.launches.Of(pane)
	if launchAfterSwitch.ID != switchedID {
		t.Fatalf("n.launches[%q].ID after switch = %q, want %q", pane, launchAfterSwitch.ID, switchedID)
	}
	third := parseCursorResumeReport(t, f.trace("pane.report_agent_session")[2])
	wantCmd2 := withHerdrAgent(resumeHerdrAgent(cursorAgent), "cursor-agent --model gpt-5.3-codex --trust --force --resume "+cursorPaneOther)
	wantArgv2 := inAgentEnv(n.dir, wantCmd2, dquote)
	if third.AgentSessionID != switchedID || len(third.ResumeArgv) != 2 || third.ResumeArgv[1] != wantArgv2 {
		t.Fatalf("switched resume report:\ngot:  %+v\nwant: %s", third, wantArgv2)
	}
}

// After a node restart (n.launches empty), backfillResume reports --resume <uuid> (preserving model and mode) for a
// Persona-started Cursor pane, while leaving a manually started Cursor pane (no persisted Launcher) untouched.
func TestCursorBackfillResumeAfterRestart(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root := filepath.Join(home, ".cursor")
	cwd := filepath.Join(home, "proj")
	mustNoErr(t, os.MkdirAll(cwd, 0o755))
	writeCursorPaneChat(t, root, cwd, cursorPaneConv, "Persona Started", time.Now(),
		cursorLine("user", "<user_query>\nhi\n</user_query>"), cursorTurnEnded)
	writeCursorPaneChat(t, root, cwd, cursorPaneOther, "Manual Started", time.Now(),
		cursorLine("user", "<user_query>\nmanual\n</user_query>"), cursorTurnEnded)

	const (
		personaPane = "w1:p21"
		manualPane  = "w1:p22"
	)
	personaID := cursor.IDPrefix + cursorPaneConv
	manualID := cursor.IDPrefix + cursorPaneOther

	recordtest.Put(n.state, personaID, recordtest.Row{
		Pane:      personaPane,
		Launcher:  cursorAgent,
		Cwd:       cwd,
		Model:     "gpt-5.3-codex",
		AppMode:   proto.ModeBypass,
		StartedAt: time.Now().UTC(),
	})
	// Manual pane has no Launcher in state (only Pane binding).
	recordtest.Put(n.state, manualID, recordtest.Row{
		Pane:      manualPane,
		Cwd:       cwd,
		StartedAt: time.Now().UTC(),
	})

	cursorHook(t, n, personaPane, "sessionStart", cursorPaneConv, nil)
	cursorHook(t, n, manualPane, "sessionStart", cursorPaneOther, nil)

	f.reply("session.snapshot", snapshot(nil, nil, []any{
		agentOf(cursorAgent, "", proto.StatusIdle, personaPane, "w1:t1", "w1", cwd, "cursor-agent"),
		agentOf(cursorAgent, "", proto.StatusIdle, manualPane, "w1:t1", "w1", cwd, "cursor-agent"),
	}, nil))
	listSessions(t, n)

	waitFor(t, "cursor backfill resume report", func() bool {
		return len(f.trace("pane.report_agent_session")) > 0
	})
	n.resumeWait.Wait()

	got := f.trace("pane.report_agent_session")
	if len(got) != 1 {
		t.Fatalf("backfill reports = %v, want 1 (Persona-started only)", got)
	}
	rep := parseCursorResumeReport(t, got[0])
	wantCmd := withHerdrAgent(resumeHerdrAgent(cursorAgent), "cursor-agent --model gpt-5.3-codex --trust --force --resume "+cursorPaneConv)
	wantArgv := inAgentEnv(n.dir, wantCmd, dquote)
	if rep.PaneID != personaPane || rep.Source != termherdr.ResumeSource || rep.Agent != cursorAgent || rep.AgentSessionID != personaID ||
		len(rep.ResumeArgv) != 2 || rep.ResumeArgv[0] != "eval" || rep.ResumeArgv[1] != wantArgv {
		t.Fatalf("backfill report:\ngot:  %+v\nwant: %s", rep, wantArgv)
	}
}

// cursorStartScanNode seeds a node with a Cursor placeholder start record, the pane binding and its live agent.
func cursorStartScanNode(t *testing.T, start recordtest.Row) (n *Node, fallback, found string, a host.Agent) {
	t.Helper()
	fallback, a = cursorPaneAgent(proto.StatusIdle, "cursor-agent")
	found = cursor.IDPrefix + cursorPaneConv
	n, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	if start.Cwd == "" {
		start.Cwd = home
	}
	recordtest.Load(n.state, map[string]recordtest.Row{fallback: start})
	n.panes.RestoreMissing(map[string]string{cursorPane: fallback})
	seedLiveAgents(n, map[string]host.Agent{fallback: a})
	return n, fallback, found, a
}

// cursorJudgeCommit runs one scan round against the current book and commits it, returning the deferred write closures
// the caller runs after the node lock is released.
func cursorJudgeCommit(t *testing.T, n *Node, agents map[string]host.Agent) []func() {
	t.Helper()
	n.mu.Lock()
	defer n.mu.Unlock()
	v := n.panes.View()
	plan, moves, after := n.judgeScanLocked(v, v.Epoch(), 0, agents, nil, nil, nil)
	if got := n.panes.CommitScan(seedGrants{n.paneGrants()}, plan); got != panes.ScanCommitted {
		t.Fatalf("scan outcome = %v, want committed", got)
	}
	n.followScanLocked(slices.Collect(maps.Values(agents)), moves)
	return after
}

// A Cursor scan that upgrades a placeholder to the real conversation must keep the placeholder record's restrictions
// even when the pane is forgotten before the handover write runs: the scan-time match decides the transfer, and the
// latest source row supplies the restrictions at write time.
func TestCursorScanKeepsRestrictionsAfterForget(t *testing.T) {
	now := time.Now()
	start := recordtest.Row{Launcher: cursorAgent, Pane: cursorPane, StartedAt: now.Add(-time.Hour),
		DispatchReadonly: true, BoundaryConstraints: &proto.BoundaryConstraints{NoOutwardSend: true}}
	n, fallback, found, a := cursorStartScanNode(t, start)
	after := cursorJudgeCommit(t, n, map[string]host.Agent{found: a})
	if got := n.panes.View().Session(cursorPane); got != found {
		t.Fatalf("book bound to %q, want %q", got, found)
	}

	n.forgetPane(cursorPane)
	if st, ok := recordtest.Get(n.state, fallback); !ok || st.Pane != "" {
		t.Fatalf("forget did not clear the placeholder pane: %+v ok=%v", st, ok)
	}
	for _, fn := range after {
		fn()
	}

	x, ok := recordtest.Get(n.state, found)
	if !ok {
		t.Fatal("the real conversation got no record")
	}
	if x.Launcher != cursorAgent || !x.DispatchReadonly || !x.BoundaryConstraints.Equal(start.BoundaryConstraints) {
		t.Fatalf("restrictions lost in handover: %+v", x)
	}
	if st, _ := recordtest.Get(n.state, fallback); st.Pane != "" {
		t.Fatalf("the placeholder got its pane back: %q", st.Pane)
	}
	if got := n.panes.View().Session(cursorPane); got != "" {
		t.Fatalf("the handover rebound the pane in the book: %q", got)
	}
}

// A scan judged before the placeholder's start record is written still hands that record over when it appears in the
// same pane before the handover write: the write-time pane check catches the late start.
func TestCursorScanFindsLateStart(t *testing.T) {
	start := recordtest.Row{Launcher: cursorAgent, Pane: cursorPane, StartedAt: time.Now(),
		DispatchReadonly: true, BoundaryConstraints: &proto.BoundaryConstraints{NoOutwardSend: true}}
	n, fallback, found, a := cursorStartScanNode(t, start)

	var order []string
	var orderMu sync.Mutex
	recordtest.OnSave(n.state, func(id string, _ recordtest.Row) {
		orderMu.Lock()
		order = append(order, id)
		orderMu.Unlock()
	})
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	go func() {
		n.state.StartClaude(fallback, func(id string) string {
			resolved := n.resolveAlias(id)
			once.Do(func() { close(entered) })
			<-release
			return resolved
		}, record.NewStartPlace(recordwire.StartHost{Pane: cursorPane, Adopted: true}, nil, nil), start.Launcher, start.Cwd,
			recordwire.TerminalExecution{}, modelhttp.Source{}, recordwire.ClaudeStart{Readonly: start.DispatchReadonly}, nil)
	}()
	<-entered

	after := cursorJudgeCommit(t, n, map[string]host.Agent{found: a})
	close(release)
	waitFor(t, "the late start record", func() bool { _, ok := recordtest.Get(n.state, fallback); return ok })
	for _, fn := range after {
		fn()
	}

	x, ok := recordtest.Get(n.state, found)
	if !ok {
		t.Fatal("the late start did not hand over to the real conversation")
	}
	if !x.DispatchReadonly || !x.BoundaryConstraints.Equal(start.BoundaryConstraints) {
		t.Fatalf("restrictions lost from the late start: %+v", x)
	}
	if st, _ := recordtest.Get(n.state, fallback); st.Pane != "" {
		t.Fatalf("placeholder still names the pane: %q", st.Pane)
	}
	orderMu.Lock()
	defer orderMu.Unlock()
	if len(order) < 3 || order[len(order)-2] != found || order[len(order)-1] != fallback {
		t.Fatalf("writes = %v, want the handover target then the cleared placeholder", order)
	}
}

// cursorTaskStart is the placeholder start record carrying the task and restrictions a handover must keep.
func cursorTaskStart(now time.Time) recordtest.Row {
	return recordtest.Row{Launcher: cursorAgent, Pane: cursorPane, StartedAt: now.Add(-time.Hour),
		TaskInstructions: "carry the task", Model: "cursor-model", DispatchReadonly: true,
		BoundaryConstraints: &proto.BoundaryConstraints{NoOutwardSend: true}}
}

// Two committed scans can name different conversations on one placeholder before either deferred write runs. The
// first conversation claimed the alias, so the second must not take the placeholder's start record; Cursor only records
// the pane move.
func TestCursorScanAliasClaimedByEarlierSession(t *testing.T) {
	const task = "carry the task"
	for _, tc := range []struct {
		name        string
		lateRecord  bool
		writeYFirst bool
	}{
		{name: "record present, X then Y writes"},
		{name: "record loaded after first judgment, Y then X writes", lateRecord: true, writeYFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			n, fallback, x, a := cursorStartScanNode(t, cursorTaskStart(now))
			y := cursor.IDPrefix + cursorPaneOther
			if tc.lateRecord {
				n.state.AbandonStart(fallback)
			}
			afterX := cursorJudgeCommit(t, n, map[string]host.Agent{x: a})
			if tc.lateRecord {
				recordtest.Put(n.state, fallback, cursorTaskStart(now))
			}
			// The host reports the placeholder again before the second conversation is judged.
			seedLiveAgents(n, map[string]host.Agent{fallback: a})
			afterY := cursorJudgeCommit(t, n, map[string]host.Agent{y: a})

			if tc.writeYFirst {
				afterX, afterY = afterY, afterX
			}
			for _, fn := range slices.Concat(afterX, afterY) {
				fn()
			}

			got, ok := recordtest.Get(n.state, x)
			if !ok || got.Launcher != cursorAgent || got.TaskInstructions != task || got.Model != "cursor-model" ||
				!got.DispatchReadonly || !got.BoundaryConstraints.Equal(cursorTaskStart(now).BoundaryConstraints) {
				t.Fatalf("the earlier conversation lost its start record: %+v ok=%v", got, ok)
			}
			moved, ok := recordtest.Get(n.state, y)
			if !ok || moved.Launcher != "" || moved.TaskInstructions != "" || moved.Model != "" ||
				moved.DispatchReadonly || moved.BoundaryConstraints != nil {
				t.Fatalf("the second conversation inherited the start record: %+v ok=%v", moved, ok)
			}
			if _, owned := n.state.PersonaStart(y); owned {
				t.Fatal("a manually observed conversation was marked Persona-started")
			}
			source, ok := recordtest.Get(n.state, fallback)
			if !ok || source.Pane != "" {
				t.Fatalf("placeholder still names the pane: %+v ok=%v", source, ok)
			}
		})
	}
}

// A Pi pane whose start record is not the found session's to take still becomes that session's, and the session bound there
// before lets go of it, so a restart cannot restore the old one. Without a start record nothing is written.
func TestPiScanRejectedStartReleasesPane(t *testing.T) {
	const pane, fallback = "w1:p2", "pi-w1-p2"
	for name, tc := range map[string]struct {
		claimed bool
		source  *recordtest.Row
		want    string
	}{
		"claimed by another": {claimed: true, source: &recordtest.Row{Launcher: "pi", Pane: pane, DispatchReadonly: true}, want: sidB},
		"source left":        {source: &recordtest.Row{Launcher: "pi", DispatchReadonly: true}, want: sidB},
		"no start record":    {want: sidA},
	} {
		t.Run(name, func(t *testing.T) {
			a := host.Agent{Agent: "pi", PaneID: pane}
			n := &Node{state: newRecords()}
			recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "pi", Pane: pane, StartedAt: time.Now()})
			if tc.source != nil {
				recordtest.Put(n.state, fallback, *tc.source)
			}
			seedLiveAgents(n, map[string]host.Agent{fallback: a})
			if tc.claimed {
				n.panes.CommitScan(seedGrants{n.paneGrants()}, seedPlan(n, map[string]host.Agent{fallback: a}, map[string]bool{}).
					WithAlias(fallback, panes.NewAlias(sidC, pane)))
			}
			relabelPane(n, pane, sidA)
			for _, do := range cursorJudgeCommit(t, n, map[string]host.Agent{sidB: a}) {
				do()
			}
			if got, _ := recordtest.Get(n.state, sidB); got.Launcher != "" || got.DispatchReadonly {
				t.Fatalf("took over a start record that is not its own: %+v", got)
			}
			if got := n.state.Panes()[pane]; got != tc.want {
				t.Fatalf("a restart restores %q, want %q", got, tc.want)
			}
		})
	}
}

// A placeholder start hands its task to the real conversation once. The live window then disappears and the same
// pane comes back as the placeholder before a manually started conversation is scanned there: the second scan sees a
// source row that no longer names the pane, so it records only the new pane and run time.
func TestScanMoveCannotInheritTask(t *testing.T) {
	now := time.Now()
	fallback, a := cursorPaneAgent(proto.StatusIdle, "cursor-agent")
	x := cursor.IDPrefix + cursorPaneConv
	y := cursor.IDPrefix + cursorPaneOther
	start := cursorTaskStart(now)
	n, home := testNode(t)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	start.Cwd = home
	recordtest.Load(n.state, map[string]recordtest.Row{fallback: start})
	n.panes.RestoreMissing(map[string]string{cursorPane: fallback})

	afterX := cursorJudgeCommit(t, n, map[string]host.Agent{x: a})
	for _, fn := range afterX {
		fn()
	}

	// The live window is gone: the book drops the binding and its placeholder alias, and the records release the pane.
	n.panes.EvictPane(n.paneGrants(), cursorPane)
	n.state.ForgetTab(cursorPane)
	// The same pane comes back reported as the placeholder.
	seedLiveAgents(n, map[string]host.Agent{fallback: a})
	afterY := cursorJudgeCommit(t, n, map[string]host.Agent{y: a})
	for _, fn := range afterY {
		fn()
	}

	got, ok := recordtest.Get(n.state, x)
	if !ok || got.TaskInstructions != "carry the task" || got.Model != "cursor-model" ||
		!got.DispatchReadonly || !got.BoundaryConstraints.Equal(start.BoundaryConstraints) {
		t.Fatalf("the first handover lost the task: %+v ok=%v", got, ok)
	}
	source, ok := recordtest.Get(n.state, fallback)
	if !ok || source.Pane != "" {
		t.Fatalf("placeholder should remain without a pane: %+v ok=%v", source, ok)
	}
	moved, ok := recordtest.Get(n.state, y)
	if !ok || moved.Pane != cursorPane || moved.RanAt == 0 || moved.Launcher != "" ||
		moved.TaskInstructions != "" || moved.Model != "" || moved.DispatchReadonly || moved.BoundaryConstraints != nil {
		t.Fatalf("manual conversation should get only its pane and run time: %+v ok=%v", moved, ok)
	}
	if _, owned := n.state.PersonaStart(y); owned {
		t.Fatal("the manual conversation was treated as Persona-started")
	}
	var restored panes.PaneBook
	restored.RestoreMissing(n.state.Panes())
	if got := restored.View().Session(cursorPane); got != y {
		t.Fatalf("restart restores %q on the pane, want %q", got, y)
	}
}
