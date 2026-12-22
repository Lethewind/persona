package node

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/focusbox"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSendCodexDesktopRunsTurnInOwningWindow(t *testing.T) {
	home, bus := startFakeCodexBus(t, "thread-a")
	if !codexDesktopAvailable(home) {
		t.Fatal("the bus socket is not seen")
	}
	n := &Node{dir: t.TempDir()}
	if err := n.sendCodexDesktop(context.Background(), codexSource{home: home, thread: "thread-a"}, "hello", nil); err != nil {
		t.Fatal(err)
	}
	p := <-bus.turns
	req := p["turnStart"].(map[string]any)["request"].(map[string]any)
	in := req["input"].([]any)[0].(map[string]any)
	if req["threadId"] != "thread-a" || in["type"] != "text" || in["text"] != "hello" || req["clientUserMessageId"] == "" {
		t.Fatalf("turn request = %v", req)
	}
	select {
	case <-bus.asked:
	default:
		t.Fatal("the bus's discovery question was not answered")
	}
}

func TestSendCodexDesktopOpensAThreadTheAppHasNotLoaded(t *testing.T) {
	home, bus := startFakeCodexBus(t, "thread-a")
	bus.later = "thread-new"
	defer func(f func(string) error) { openCodexThread = f }(openCodexThread)
	var asked string
	openCodexThread = func(thread string) error { asked = thread; bus.opened.Store(true); return nil }
	n := &Node{dir: t.TempDir()}
	if err := n.sendCodexDesktop(context.Background(), codexSource{home: home, thread: "thread-new"}, "hi", nil); err != nil {
		t.Fatal(err)
	}
	if asked != "thread-new" {
		t.Fatalf("opened %q", asked)
	}
	if p := <-bus.turns; p["conversationId"] != "thread-new" {
		t.Fatalf("turn went to %v", p["conversationId"])
	}
}

func TestSendCodexDesktopRefusesThreadTheAppHasNotLoaded(t *testing.T) {
	home, bus := startFakeCodexBus(t, "thread-a")
	defer func(f func(string) error, w time.Duration) { openCodexThread, codexDesktopLoadWait = f, w }(openCodexThread, codexDesktopLoadWait)
	openCodexThread = func(string) error { return nil } // the App never loads it
	codexDesktopLoadWait = 2 * time.Second
	n := &Node{dir: t.TempDir()}
	err := n.sendCodexDesktop(context.Background(), codexSource{home: home, thread: "thread-b"}, "hello", nil)
	if code, data := refusalOf(t, err); code != "codex_desktop_not_loaded" || data["delivered"] != deliveredNone {
		t.Fatalf("refusal = %s %v", code, data)
	}
	select {
	case p := <-bus.turns:
		t.Fatalf("a turn was started: %v", p)
	default:
	}
}

func TestCodexDesktopAvailableNeedsTheSocket(t *testing.T) {
	noFakeCodexBus(t)
	if codexDesktopAvailable(t.TempDir()) || codexDesktopAvailable("") {
		t.Fatal("no App bus here")
	}
}

func TestCodexDesktopTurnFromRolloutTail(t *testing.T) {
	n := &Node{}
	p := filepath.Join(t.TempDir(), "rollout.jsonl")
	write := func(lines ...string) {
		f, _ := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		for _, l := range lines {
			f.WriteString(l + "\n")
		}
		f.Close()
	}
	write(`{"type":"session_meta","payload":{}}`, `{"type":"event_msg","payload":{"type":"task_started"}}`)
	if got, intr := n.codexDesktopTurnInfo(p); got != proto.StatusWorking || intr {
		t.Fatalf("running turn = (%s, %v)", got, intr)
	}
	write(`{"type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}`)
	if got, intr := n.codexDesktopTurnInfo(p); got != proto.StatusDone || !intr {
		t.Fatalf("interrupted turn = (%s, %v)", got, intr)
	}
	write(`{"type":"event_msg","payload":{"type":"task_started"}}`, `{"type":"event_msg","payload":{"type":"task_complete"}}`)
	if got, intr := n.codexDesktopTurnInfo(p); got != proto.StatusDone || intr {
		t.Fatalf("finished turn = (%s, %v)", got, intr)
	}
}

func TestCodexDesktopFollowsTheAppsSidebar(t *testing.T) {
	home := t.TempDir()
	state := `{
		"electron-thread-read-state-v1": {"version": 1, "unreadByIdentity": {"acct": {"local:h": ["t-unread"]}}},
		"projectless-thread-ids": ["t-chat"],
		"thread-project-assignments": {"t-assigned": {"projectKind": "local", "projectId": "p1"}},
		"local-projects": {"p1": {"name": "Alpha", "rootPaths": ["/work/alpha"]}, "p2": {"name": "Beta", "rootPaths": ["/work/beta"]}}
	}`
	os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(state), 0o600)
	done := filepath.Join(home, "done.jsonl")
	os.WriteFile(done, []byte(`{"type":"event_msg","payload":{"type":"task_started"}}`+"\n"+`{"type":"event_msg","payload":{"type":"task_complete"}}`+"\n"), 0o600)
	n := &Node{home: home}
	now := time.Now()
	list := []proto.Session{
		{SessionID: "t-assigned", Cwd: "/elsewhere", UpdatedAt: now},
		{SessionID: "t-chat", Cwd: "/work/beta/x", UpdatedAt: now},
		{SessionID: "t-old", Cwd: "/work/beta/y", UpdatedAt: now.Add(-100 * time.Hour), Status: proto.StatusOffline},
		{SessionID: "t-unread", Cwd: "/work/beta", UpdatedAt: now},
	}
	for i := range list {
		n.placeCodexDesktop(&list[i], codexSource{home: home, thread: list[i].SessionID, path: done}, list[i].SessionID, false)
	}
	slotCodexDesktop(list)
	names := []string{list[0].SpaceName, list[1].SpaceName, list[2].SpaceName, list[3].SpaceName}
	if names[0] != "Alpha" || names[1] != "Codex 对话" || names[2] != "Beta" || names[3] != "Beta" {
		t.Fatalf("spaces = %v", names)
	}
	if list[3].Status != proto.StatusDone || list[0].Status != proto.StatusIdle || list[2].Status != proto.StatusOffline {
		t.Fatalf("status: unread %s, read %s, old %s", list[3].Status, list[0].Status, list[2].Status)
	}
	if list[3].SlotIndex != 0 || list[2].SlotIndex != 1 {
		t.Fatalf("slots: %d %d", list[3].SlotIndex, list[2].SlotIndex)
	}
}

func TestCodexOriginTellsAppChatsFromCLIAndSubagents(t *testing.T) {
	home, _ := startFakeCodexBus(t, "x")
	write := func(name, meta string) codexSource {
		p := filepath.Join(home, name+".jsonl")
		os.WriteFile(p, []byte(`{"type":"session_meta","payload":`+meta+"}\n"), 0o600)
		return codexSource{home: home, thread: name, path: p}
	}
	os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(`{"projectless-thread-ids":["app","work"]}`), 0o600)
	app := write("app", `{"originator":"Codex Desktop","source":"vscode"}`)
	work := write("work", `{"originator":"codex_work_desktop","source":"vscode"}`)
	tool := write("tool", `{"originator":"Codex Desktop","source":"vscode"}`)
	workTool := write("work-tool", `{"originator":"codex_work_desktop","source":"vscode"}`)
	cli := write("cli", `{"originator":"codex-tui","source":"cli"}`)
	sub := write("sub", `{"originator":"Codex Desktop","source":{"subagent":{"thread_spawn":{"parent_thread_id":"app","depth":1}}}}`)
	workSub := write("work-sub", `{"originator":"codex_work_desktop","source":{"subagent":{"thread_spawn":{"parent_thread_id":"work","depth":1}}}}`)
	if !codexDesktopChat(app) || !codexDesktopChat(work) || codexDesktopChat(cli) || codexDesktopChat(sub) || codexDesktopChat(workSub) || codexDesktopChat(tool) || codexDesktopChat(workTool) {
		t.Fatal("only a chat the App lists goes through its bus")
	}
	if o := readCodexOrigin(cli.path); !o.cli || o.desktop {
		t.Fatalf("cli origin = %+v", o)
	}
	if o := readCodexOrigin(sub.path); o.parent != "app" || !o.desktop {
		t.Fatalf("subagent origin = %+v", o)
	}
	if o := readCodexOrigin(workSub.path); o.parent != "work" || !o.desktop {
		t.Fatalf("work subagent origin = %+v", o)
	}
}

func TestCodexSharedOriginNeedsSidebarMembership(t *testing.T) {
	home := t.TempDir()
	state := `{
		"projectless-thread-ids": ["listed", "cli", "subagent", "parented"],
		"thread-project-assignments": {"assigned": {"projectKind": "local", "projectId": "p1"}},
		"local-projects": {"p1": {"name": "Alpha"}}
	}`
	if err := os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	pass := newCodexListPass()
	for _, tt := range []struct {
		name, metadata string
		spaceID        string
	}{
		{"listed", `"source":"vscode"`, "codex-chats:" + home},
		{"assigned", `"source":"vscode"`, codexDesktopProjectID(home, "p1")},
		{"unlisted", `"source":"vscode"`, ""},
		{"cli", `"source":"cli"`, ""},
		{"subagent", `"source":"vscode","thread_source":"subagent"`, ""},
		{"parented", `"source":"vscode","parent_thread_id":"listed"`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := filepath.Join(home, tt.name+".jsonl")
			line := `{"type":"session_meta","payload":{"originator":"persona",` + tt.metadata + "}}\n"
			if err := os.WriteFile(p, []byte(line), 0o600); err != nil {
				t.Fatal(err)
			}
			src := codexSource{home: home, thread: tt.name, path: p}
			wantDesktop := tt.spaceID != ""
			if got := codexDesktopChatIn(src, pass); got != wantDesktop {
				t.Fatalf("desktop chat = %t, want %t", got, wantDesktop)
			}
			n := &Node{}
			s := proto.Session{SessionID: tt.name, Capabilities: &proto.SessionCapabilities{}}
			n.decorateCodexSessionIn(&s, src, home, map[string]string{}, pass)
			if s.SpaceID != tt.spaceID {
				t.Fatalf("space ID = %q, want %q", s.SpaceID, tt.spaceID)
			}
		})
	}
}

// A Codex thread's row says when the thread began: its rollout's first line, read once with its origin and shared by
// every row of it (#5120). A first line with no time says nothing.
func TestCodexRowStartedAt(t *testing.T) {
	n, home := testNode(t)
	write := func(name, line string) codexSource {
		p := filepath.Join(home, name+".jsonl")
		os.WriteFile(p, []byte(line+"\n"), 0o600)
		return codexSource{home: home, thread: name, path: p}
	}
	timed := write("timed", `{"timestamp":"2026-11-12T08:30:00.123Z","type":"session_meta","payload":{"originator":"codex-tui","source":"cli"}}`)
	untimed := write("untimed", `{"type":"session_meta","payload":{"originator":"codex-tui","source":"cli"}}`)
	row := func(src codexSource) proto.Session {
		s := proto.Session{SessionID: src.thread, Capabilities: &proto.SessionCapabilities{}}
		n.decorateCodexSession(&s, src, "", map[string]string{})
		return s
	}
	a, b := row(timed), row(timed)
	if want := time.Date(2026, 11, 12, 8, 30, 0, 123e6, time.UTC); !a.StartedAt().Equal(want) || a.Hierarchy != b.Hierarchy {
		t.Fatalf("started %v (shared %v), want %v", a.StartedAt(), a.Hierarchy == b.Hierarchy, want)
	}
	if s := row(untimed); s.Hierarchy != nil {
		t.Fatalf("no time, no hierarchy: %+v", s.Hierarchy)
	}
}

func TestFileFollowsAMovedTranscript(t *testing.T) {
	n, home := testNode(t)
	id := "0e000000-0000-4000-8000-000000000001"
	a, b := filepath.Join(home, "a.jsonl"), filepath.Join(home, "b.jsonl")
	os.WriteFile(a, []byte(`{"type":"session_meta","payload":{}}`+"\n"), 0o600)
	n.paths[id] = a
	f, err := n.file(id)
	if err != nil {
		t.Fatal(err)
	}
	os.Rename(a, b)
	n.paths[id] = b
	if g, _ := n.file(id); g != f || g.Where() != b {
		t.Fatalf("still reading %s", f.Where())
	}
}

// A turn running in a thread the App owns stops from the phone in the owning window, as with the App's stop button.
func TestInterruptCodexDesktopStopsTheTurnInTheOwningWindow(t *testing.T) {
	home, bus := startFakeCodexBus(t, "thread-a")
	n := &Node{dir: t.TempDir()}
	if err := n.interruptCodexDesktop(context.Background(), codexSource{home: home, thread: "thread-a"}); err != nil {
		t.Fatal(err)
	}
	select {
	case p := <-bus.stops:
		if p["conversationId"] != "thread-a" || p["mode"] != "user-stop" {
			t.Fatalf("interrupt request = %v", p)
		}
	default:
		t.Fatal("no interrupt reached the owning window")
	}
}

// A thread no App window has loaded runs no turn there: refused, and not opened in the App to be stopped.
func TestInterruptCodexDesktopRefusesAThreadTheAppHasNotLoaded(t *testing.T) {
	home, bus := startFakeCodexBus(t, "thread-a")
	defer func(f func(string) error) { openCodexThread = f }(openCodexThread)
	openCodexThread = func(thread string) error { t.Errorf("opened %s in the App", thread); return nil }
	n := &Node{dir: t.TempDir()}
	err := n.interruptCodexDesktop(context.Background(), codexSource{home: home, thread: "thread-b"})
	if code, _ := refusalOf(t, err); code != "codex_read_only" {
		t.Fatalf("refusal = %s (%v)", code, err)
	}
	select {
	case p := <-bus.stops:
		t.Fatalf("interrupted %v", p)
	default:
	}
}

// Only a chat of the App whose turn runs can be interrupted from the phone; its subagents stop with it.
func TestCodexDesktopChatInterruptsWhileItsTurnRuns(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(`{"projectless-thread-ids":["t-run","t-sub","t-done"]}`), 0o600)
	running := filepath.Join(home, "running.jsonl")
	os.WriteFile(running, []byte(`{"type":"event_msg","payload":{"type":"task_started"}}`+"\n"), 0o600)
	done := filepath.Join(home, "done.jsonl")
	os.WriteFile(done, []byte(`{"type":"event_msg","payload":{"type":"task_started"}}`+"\n"+`{"type":"event_msg","payload":{"type":"task_complete"}}`+"\n"), 0o600)
	n := &Node{home: home}
	place := func(thread, path string, subagent bool) proto.Session {
		s := proto.Session{SessionID: thread, UpdatedAt: time.Now(), Capabilities: &proto.SessionCapabilities{Send: !subagent}}
		n.placeCodexDesktop(&s, codexSource{home: home, thread: thread, path: path}, thread, subagent)
		return s
	}
	if s := place("t-run", running, false); s.Status != proto.StatusWorking || !s.Capabilities.Interrupt {
		t.Fatalf("running chat: %s, interrupt %v", s.Status, s.Capabilities.Interrupt)
	}
	if s := place("t-sub", running, true); s.Capabilities.Interrupt {
		t.Fatal("a running subagent is interruptible on its own")
	}
	if s := place("t-done", done, false); s.Capabilities.Interrupt {
		t.Fatalf("a finished chat (%s) is interruptible", s.Status)
	}
}

// session.interrupt for a chat of the App goes to the App, as a message does.
func TestInterruptCodexSendsAnAppChatsStopToTheApp(t *testing.T) {
	home, bus := startFakeCodexBus(t, appChat)
	if err := os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(`{"projectless-thread-ids":["`+appChat+`"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "rollout.jsonl")
	meta := `{"type":"session_meta","payload":{"id":"` + appChat + `","originator":"Codex Desktop","source":"vscode"}}` + "\n"
	if err := os.WriteFile(path, []byte(meta+`{"type":"event_msg","payload":{"type":"task_started"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n := remoteTestNode(t)
	id := n.registerCodex(home, appChat, path)
	if err := n.interruptCodex(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	select {
	case p := <-bus.stops:
		if p["conversationId"] != appChat {
			t.Fatalf("stopped %v", p["conversationId"])
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no interrupt reached the App")
	}
}
func TestPrivateOutboxDisabled(t *testing.T) {
	if focusbox.Available {
		t.Skip("requires a build without private outbox support")
	}
	n := &Node{}
	t.Setenv("PERSONA_FOCUS_LAB_DIR", "")
	if _, handled, err := n.focusHold("session.send", "s", "x", sendOpts{}, false, nil); handled || err != nil {
		t.Fatal("ordinary send intercepted without a binding")
	}
	t.Setenv("PERSONA_FOCUS_LAB_DIR", t.TempDir())
	if _, handled, err := n.focusHold("session.send", "s", "x", sendOpts{}, false, nil); !handled || err == nil {
		t.Fatal("configured privacy fell through to ordinary send")
	}
	if _, err := request(t, n, "session.focus", map[string]any{"session_id": "s", "action": "status"}); err == nil {
		t.Fatal("unsupported control reported success")
	}
}

// fakeCodexBus plays the Codex App's IPC bus: it answers initialize, asks the new client a discovery question (as the
// App does for other clients' requests), and has one window owning `owned`.
type fakeCodexBus struct {
	owned  string
	opened atomic.Bool // the App was asked to open `later`: from then on it owns it too
	later  string
	turns  chan map[string]any
	stops  chan map[string]any // interrupt requests the owning window took
	asked  chan bool           // the client answered the bus's discovery question

	// The owning window's thread settings (codex_desktop_effort.go): the updates it took, the effort it reads back,
	// and how it answers an update (an error, not applied, applied but read back unchanged).
	settings   chan map[string]any
	mu         sync.Mutex
	model      string
	effort     *string
	refuse     string
	notApplied bool
	unchanged  bool
}

// holds: the window owns the request's thread.
func (b *fakeCodexBus) holds(params map[string]any) bool {
	return params["conversationId"] == b.owned || b.opened.Load() && params["conversationId"] == b.later
}

func startFakeCodexBus(t *testing.T, owned string) (home string, bus *fakeCodexBus) {
	t.Helper()
	home, l := listenFakeCodexBus(t)
	bus = &fakeCodexBus{owned: owned, turns: make(chan map[string]any, 1), stops: make(chan map[string]any, 1), asked: make(chan bool, 1), settings: make(chan map[string]any, 4)}
	codexapptest.ServeBus(t, home, l, codexapptest.Bus{Owned: owned, Holds: bus.holds, Turns: bus.turns, Stops: bus.stops, Asked: bus.asked, Settings: bus.settings, Update: bus.update, Read: bus.read})
	return home, bus
}

func (b *fakeCodexBus) update(params map[string]any) (string, bool) {
	b.mu.Lock()
	refuse, applied := b.refuse, !b.notApplied
	ts, _ := params["threadSettings"].(map[string]any)
	if refuse == "" && applied && !b.unchanged {
		if mod, _ := ts["model"].(string); mod != "" {
			b.model = mod
		}
		if e, _ := ts["effort"].(string); e != "" {
			b.effort = &e
		}
	}
	b.mu.Unlock()
	return refuse, applied
}

func (b *fakeCodexBus) read() (string, *string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.model, b.effort
}
