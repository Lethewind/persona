package sessionops_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	openAside   = "assistant.aside"
	linkAside   = "assistant.aside_link"
	promoteSide = "session.side_promote"
	asChat      = "assistant.aside_promote"
)

// aside is what the manager reads of a side chat: a copy, or what to start one with.
type aside struct {
	SessionID      string `json:"session_id"`
	MidTurn        bool   `json:"mid_turn"`
	Record         string `json:"record"`
	Agent          string `json:"agent"`
	Launcher       string `json:"launcher"`
	Model          string `json:"model"`
	Parent         string `json:"parent"`
	Cwd            string `json:"cwd"`
	PermissionMode string `json:"permission_mode"`
	Effort         string `json:"effort"`
}

func (n *testNode) opensAside(parent, id string) aside {
	n.t.Helper()
	have := n.ask(openAside, parent, map[string]any{"new_session_id": id, "title": "Who is blocked?"})
	var got aside
	if have.result == "" || json.Unmarshal([]byte(have.result), &got) != nil {
		n.t.Fatalf("%s: %+v", openAside, have)
	}
	return got
}

const asideParent, asideID = "11111111-2222-4333-8444-555555555555", "22222222-3333-4444-8555-666666666666"

// twoTurns is a Claude transcript with a finished turn, whose answers are a1 to a3, and a second one, u2 and a4.
const twoTurns = `{"type":"user","uuid":"u1","sessionId":"S","cwd":"DIR","timestamp":"2026-12-30T10:00:01Z","message":{"role":"user","content":"first question"}}
{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"S","cwd":"DIR","timestamp":"2026-12-30T10:00:02Z","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"first part"},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]}}
{"type":"user","uuid":"r1","parentUuid":"a1","sessionId":"S","cwd":"DIR","timestamp":"2026-12-30T10:00:03Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}
{"type":"assistant","uuid":"a3","parentUuid":"r1","sessionId":"S","cwd":"DIR","timestamp":"2026-12-30T10:00:04Z","message":{"id":"m2","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"first answer"}]}}
{"type":"user","uuid":"u2","parentUuid":"a3","sessionId":"S","cwd":"DIR","timestamp":"2026-12-30T10:00:05Z","message":{"role":"user","content":"second question"}}
{"type":"assistant","uuid":"a4","parentUuid":"u2","sessionId":"S","cwd":"DIR","timestamp":"2026-12-30T10:00:06Z","message":{"id":"m3","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"second answer"}]}}
`

func turnsOf(id, dir string) string {
	return strings.NewReplacer(`"S"`, `"`+id+`"`, `"DIR"`, `"`+dir+`"`).Replace(twoTurns)
}

// asideNode is a node with an assistant conversation on a fake Claude, at rest after its last turn or in one, and the
// path of its transcript.
func asideNode(t *testing.T, saved map[string]any, running bool) (*testNode, string, *claudeCLI) {
	t.Helper()
	states := map[string]any{}
	var path string
	n := startNodeWithPrep(t, nil, states, func(data string) {
		dir := filepath.Join(data, "assistant")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		state := map[string]any{"cwd": dir, "launcher": "claude", "origin_known": true}
		for k, v := range saved {
			state[k] = v
		}
		states[asideParent] = state
		path = filepath.Join(claudeProjectDir(filepath.Dir(data), dir), asideParent+".jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(turnsOf(asideParent, dir)), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	hourAgo := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, hourAgo, hourAgo); err != nil {
		t.Fatal(err)
	}
	n.configure()
	claude := n.runsTurn(asideParent, nil)
	if !running {
		claude.last().answers("ok")
		n.until("the turn's end", func() bool { return n.row(asideParent).Status == proto.StatusDone })
	}
	return n, path, claude
}

// uuids is the entries of the transcript of session id at path.
func uuids(t *testing.T, path, id string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for line := range strings.Lines(string(raw)) {
		var entry struct{ UUID, SessionID string }
		if err := json.Unmarshal([]byte(line), &entry); err != nil || entry.SessionID != id {
			t.Fatalf("line %q of %s: %v", line, id, err)
		}
		if entry.UUID != "" {
			out = append(out, entry.UUID)
		}
	}
	return out
}

func unchanged(t *testing.T, path string) (check func()) {
	t.Helper()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
			t.Fatalf("%s changed: %v", path, err)
		}
	}
}

// A side chat copies the whole conversation under its own id, runs as the conversation does, and has none of its roles.
func TestAsideCopiesTheConversation(t *testing.T) {
	n, path, _ := asideNode(t, map[string]any{"model": "opus", "app_mode": proto.ModeDefault, "app_mode_explicit": true, "app_effort": "high",
		"is_main": true, "follows_setting": true, "supervision_instructions": "supervise everything"}, false)
	same := unchanged(t, path)
	if got := n.opensAside(asideParent, asideID); got.SessionID != asideID || got.MidTurn {
		t.Fatalf("side %+v", got)
	}
	same()
	if got := uuids(t, filepath.Join(filepath.Dir(path), asideID+".jsonl"), asideID); !slices.Contains(got, "a4") {
		t.Fatalf("the side's copy %v: want the whole conversation", got)
	}
	state := n.stored(asideID)
	for field, want := range map[string]any{"origin": "aside", "origin_known": true, "side_of": asideParent, "cwd": startAssistantDir(),
		"model": "opus", "app_mode": proto.ModeDefault, "app_mode_explicit": true, "app_effort": "high"} {
		if state[field] != want {
			t.Errorf("the side's %s is %v, want %v", field, state[field], want)
		}
	}
	for _, role := range []string{"is_main", "follows_setting", "supervision_instructions"} {
		if v := state[role]; v != nil && v != false && v != "" {
			t.Errorf("the side took the conversation's %s: %v", role, v)
		}
	}
}

// runsTurn continues the conversation on a fake Claude, whose turn runs until the test ends it.
func (n *testNode) runsTurn(id string, more map[string]any) *claudeCLI {
	n.t.Helper()
	claude := n.installClaude(func(*cliRun, string) {})
	n.says(id, more)
	n.until("the turn", func() bool { return len(claude.all()) == 1 && len(claude.last().users()) == 1 })
	return claude
}

func (n *testNode) says(id string, more map[string]any) {
	n.t.Helper()
	params := map[string]any{"text": "go on", "origin_known": true}
	maps.Copy(params, more)
	if have := n.ask("assistant.send", id, params); have.code != "" {
		n.t.Fatalf("%+v", have)
	}
}

// A side chat opened while the conversation answers copies the turns already finished, bounded by the transcript's
// size when the copy began: a turn still being written (its prompt, a half-written line) is left out, the conversation's
// transcript is not touched, and the copy says it ends mid-turn. A Branch of the same conversation is still refused.
func TestAsideWhileTheConversationAnswers(t *testing.T) {
	n, path, _ := asideNode(t, nil, true)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"user","uuid":"u3","parentUuid":"a4","sessionId":"` + asideParent + `","message":{"role":"user","content":"go on"}}` + "\n" +
		`{"type":"assistant","uuid":"a5","sessionId":"` + asideParent + `","message":{"role":"assistant","content":[{"type":"tool_use","id":"t9","na`)
	_ = f.Close()
	same := unchanged(t, path)
	if have := n.ask("session.fork", asideParent, nil); have.result != "" {
		t.Fatalf("a Branch of a running turn was made: %+v", have)
	}
	if got := n.opensAside(asideParent, asideID); got.SessionID != asideID || !got.MidTurn {
		t.Fatalf("side %+v, want one that ends mid-turn", got)
	}
	if got := uuids(t, filepath.Join(filepath.Dir(path), asideID+".jsonl"), asideID); slices.Contains(got, "u3") || slices.Contains(got, "a5") || !slices.Contains(got, "a4") {
		t.Fatalf("the side's copy %v: want the finished turns only", got)
	}
	same()
}

// agySideRow is an Antigravity conversation of the assistant's as its plugin lists it.
func agySideRow(id string, more map[string]any) map[string]any {
	row := map[string]any{"session_id": id, "assistant": true, "source_kind": "runtime", "agent": "agy", "status": "idle"}
	for k, v := range more {
		row[k] = v
	}
	return row
}

func (c *pluginConn) listsRows(rows ...map[string]any) {
	c.n.t.Helper()
	c.tell("runtime.sessions", map[string]any{"sessions": rows})
	for _, row := range rows {
		id, _ := row["session_id"].(string)
		c.n.until("the plugin's row of "+id, func() bool { return c.n.row(id).SessionID == id })
	}
}

func sides(id string) plugin {
	return plugin{id: id, agent: "agy", caps: map[string]bool{"driver_spi": false, "assistant": true, "start": true, "send": true}}
}

// Who can have a side chat: a conversation of the assistant's on this computer, or on Antigravity's plugin when that
// runs the assistant's. Not an Inbox conversation, not a side chat, not another agent's session or engine.
func TestAsideRefusals(t *testing.T) {
	const inbox, side, away = "0a0b0c0d-0000-4000-8000-000000000001", "0a0b0c0d-0000-4000-8000-000000000002", "0a0b0c0d-0000-4000-8000-000000000003"
	states := map[string]any{}
	n := startNodeWithPrep(t, nil, states, func(data string) {
		dir := filepath.Join(data, "assistant")
		states[inbox] = map[string]any{"cwd": dir, "launcher": "claude", "origin": "inbox", "origin_known": true}
		states[side] = map[string]any{"cwd": dir, "launcher": "claude", "origin": "aside", "origin_known": true}
	})
	n.configure()
	for _, id := range []string{inbox, side} {
		writeClaudeTranscript(t, os.Getenv("HOME"), startAssistantDir(), id, claudeUserLine(startAssistantDir(), "hello"))
	}
	claude := n.installClaude(nil)
	n.says(inbox, map[string]any{"origin": "inbox"})
	n.says(side, map[string]any{"origin": "aside"})
	n.until("both conversations to be listed", func() bool {
		return len(claude.all()) == 2 && n.row(inbox).SessionID != "" && n.row(side).SessionID != ""
	})
	n.connect(sides("agy")).listsRows(agySideRow("agy-11111111-2222-4333-8444-555555555551", nil))
	plain := sides("agy2")
	plain.caps["assistant"] = false
	n.connect(plain).listsRows(agySideRow("agy-11111111-2222-4333-8444-777777777777", map[string]any{"launcher": "agy2"}))
	pi := sides("pi")
	pi.agent = "pi"
	n.connect(pi).listsRows(agySideRow("pi-11111111-2222-4333-8444-888888888888", map[string]any{"agent": "pi", "launcher": "pi"}))
	other := n.connect(plugin{id: "acme", caps: map[string]bool{"send": true}})
	other.lists("agent-1", proto.StatusIdle, 1)
	for _, id := range []string{inbox, side, away, "agy-11111111-2222-4333-8444-777777777777", "pi-11111111-2222-4333-8444-888888888888", "agent-1"} {
		refusedWith(t, n.ask(openAside, id, map[string]any{"new_session_id": asideID, "title": "q"}), "aside_unsupported")
	}
	refusedWith(t, n.ask(linkAside, inbox, map[string]any{"side_of": "c1"}), "aside_unsupported")
	read(t, n.ask(linkAside, side, map[string]any{"side_of": "c1"}), done)
	n.untilStored("the link", side, func(state map[string]any) bool { return state["side_of"] == "c1" })
}

// A conversation that cannot be copied is told as a record, with what the side is to run on: the mode and effort the
// conversation has now, and its own launcher and directory. A mode, effort or model that is stale or not the engine's
// is left out.
func TestAsideRecordRunsAsTheConversation(t *testing.T) {
	const id = "agy-11111111-2222-4333-8444-555555555501"
	for _, c := range []struct {
		name  string
		saved map[string]any
		modes map[string]any // what the user set since
		row   map[string]any
		want  aside
	}{
		{"the row alone", map[string]any{"cwd": "/work", "launcher": "agy"}, nil, map[string]any{"launcher": "agy", "cwd": "/work"},
			aside{Launcher: "agy", Cwd: "/work"}},
		{"listed mode, saved effort and launcher", map[string]any{"cwd": "/work/agy", "launcher": "agy_custom", "model": "claude-opus-4-6", "model_effort": "high"}, nil,
			map[string]any{"permission_mode": proto.ModePlan},
			aside{Launcher: "agy_custom", Cwd: "/work/agy", Model: "claude-opus-4-6", PermissionMode: proto.ModePlan, Effort: "high"}},
		{"mode and effort just set", map[string]any{"cwd": "/work/agy2", "launcher": "agy"}, map[string]any{"permission_mode": "acceptEdits", "effort": "medium"},
			map[string]any{"cwd": "/work/agy2", "permission_mode": proto.ModeDefault},
			aside{Launcher: "agy", Cwd: "/work/agy2", PermissionMode: "acceptEdits", Effort: "medium"}},
		{"another model, and values that are not the engine's", map[string]any{"cwd": "/work/agy3", "launcher": "agy", "model": "claude-opus-4-6", "model_effort": "high"}, nil,
			map[string]any{"model": "gemini-4-neon-low", "effort": "auto", "permission_mode": "unknownRuntimeMode"},
			aside{Launcher: "agy", Cwd: "/work/agy3", Model: "gemini-4-neon-low"}},
		{"an orchestrator model", map[string]any{"cwd": "/work/agy4", "launcher": "agy", "model": "claude-opus-4-6", "model_effort": "high"}, nil,
			map[string]any{"model": "gemini-pro-orchestrator-neon", "effort": "high"},
			aside{Launcher: "agy", Cwd: "/work/agy4", Model: "gemini-pro-orchestrator-neon"}},
		{"the conversation's effort, another model", map[string]any{"cwd": "/work/agy5", "launcher": "agy", "model": "claude-opus-4-6", "app_effort": "medium", "model_effort": "high"}, nil,
			map[string]any{"model": "gemini-4-neon-low"},
			aside{Launcher: "agy", Cwd: "/work/agy5", Model: "gemini-4-neon-low", Effort: "medium"}},
		{"a conversation's effort that is not the engine's", map[string]any{"cwd": "/work/agy6", "launcher": "agy", "model": "gemini-4-neon-low", "app_effort": "ultra", "model_effort": "high"}, nil,
			map[string]any{"model": "gemini-4-neon-low"},
			aside{Launcher: "agy", Cwd: "/work/agy6", Model: "gemini-4-neon-low", Effort: "high"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.saved["runtime_assistant"] = true
			n := startNodeWith(t, nil, map[string]any{id: c.saved})
			n.configure()
			p := sides("agy")
			p.caps["modes"], p.caps["efforts"] = true, true
			agy := n.connect(p)
			agy.listsRows(agySideRow(id, c.row))
			if c.modes != nil {
				if have := n.ask("session.modes", id, c.modes); have.code != "" || have.message != "" {
					t.Fatalf("session.modes: %+v", have)
				}
			}
			got := n.opensAside(id, "unused")
			if got.SessionID != "" || got.Agent != "agy" || got.Parent != id {
				t.Fatalf("want a record of %s for agy, got %+v", id, got)
			}
			got.Agent, got.Parent = "", ""
			if got != c.want {
				t.Fatalf("the side is to run as %+v, want %+v", got, c.want)
			}
		})
	}
	t.Run("Codex", func(t *testing.T) {
		states := map[string]any{}
		var dir string
		n := startNodeWithPrep(t, nil, states, func(data string) {
			dir = filepath.Join(data, "assistant")
			states[codexThread] = map[string]any{"cwd": dir, "launcher": "codex_custom", "model": "gpt-5.4", "model_effort": "xhigh", "origin_known": true}
		})
		path := writeRollout(t, n.codexHome, codexThread, dir)
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(`{"timestamp":"2026-12-09T00:00:01Z","type":"turn_context","payload":{"cwd":"` + dir + `","model":"gpt-5.4","approval_policy":"untrusted","sandbox_policy":{"type":"read-only"}}}` + "\n")
		_ = f.Close()
		n.configure()
		n.until("the Codex conversation", func() bool { return n.row(codexThread).SessionID != "" })
		got := n.opensAside(codexThread, "unused")
		if got.Agent != "codex" || got.PermissionMode != proto.ModePlan || got.Effort != "xhigh" || got.Launcher != "codex_custom" || got.Cwd != dir {
			t.Fatalf("the side is to run as %+v", got)
		}
	})
	t.Run("Claude, without a transcript to copy", func(t *testing.T) {
		n, path, _ := asideNode(t, map[string]any{"launcher": "claude", "model": "opus", "app_mode": proto.ModeDefault, "app_mode_explicit": true, "model_effort": "high"}, true)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		got := n.opensAside(asideParent, asideID)
		if got.SessionID != "" || got.PermissionMode != proto.ModeDefault || got.Effort != "high" || got.Launcher != "claude" || got.Cwd != startAssistantDir() {
			t.Fatalf("the side is to run as %+v", got)
		}
	})
}

// A side of an agent's session that is kept becomes a session of its own, with its transcript as it was. Doing it again
// is no error; a session that is no side has nothing to keep.
func TestSidePromotedToASession(t *testing.T) {
	n, _, dir := claudeTerminalWithState(t, proto.StatusIdle, map[string]any{claudeID: map[string]any{"side_of": asideParent, "launcher": "claude", "pane": pane}})
	home := os.Getenv("HOME")
	writeClaudeTranscriptAt(t, home, dir, claudeID, time.Now().Add(-time.Hour), strings.Split(strings.TrimSpace(turnsOf(claudeID, dir)), "\n")...)
	same := unchanged(t, filepath.Join(claudeProjectDir(home, dir), claudeID+".jsonl"))
	for range 2 {
		if have := n.ask(promoteSide, claudeID, nil); have.code != "" || have.message != "" {
			t.Fatalf("%+v", have)
		}
	}
	state := n.stored(claudeID)
	if of := state["side_of"]; of != nil && of != "" || state["side_promoted"] != true {
		t.Fatalf("not promoted: %v", state)
	}
	same()

	ordinary, _, _ := claudeTerminal(t, proto.StatusIdle)
	refusedWith(t, ordinary.ask(promoteSide, claudeID, nil), "side_unsupported")
}

// A side chat of the assistant's that is kept becomes an ordinary conversation: not over a session's own request, not
// while it answers, and once its process has ended.
func TestAsidePromotedToAConversation(t *testing.T) {
	n, path, claude := asideNode(t, nil, false)
	if got := n.opensAside(asideParent, asideID); got.SessionID != asideID {
		t.Fatalf("side %+v", got)
	}
	refusedWith(t, n.ask(promoteSide, asideID, nil), "side_unsupported")
	n.says(asideID, map[string]any{"origin": "aside"})
	n.until("the side's turn", func() bool { return len(claude.all()) == 2 && len(claude.last().users()) == 1 })
	ordinary, side := claude.all()[0], claude.last()
	if tools := side.flag("--tools"); tools != ordinary.flag("--tools") || slices.Contains(side.Args, "--strict-mcp-config") {
		t.Fatalf("the side runs as %q, the conversation as %q", side.Args, ordinary.Args)
	}
	for _, tool := range []string{"Write", "Edit", "Agent", "SendMessage"} {
		if !slices.Contains(strings.Split(side.flag("--tools"), ","), tool) {
			t.Errorf("the side lacks the tool %s", tool)
		}
	}
	if strings.Contains(side.flag("--mcp-config"), "PERSONA_TOOL_SET") {
		t.Error("the side's servers still narrow its tools")
	}
	refusedWith(t, n.ask(asChat, asideID, nil), "conversation_busy")
	if state := n.stored(asideID); state["origin"] != "aside" || state["side_of"] != asideParent {
		t.Fatalf("the refusal changed the side: %v", state)
	}
	run := claude.last()
	run.answers("ok")
	n.until("the turn's end", func() bool { return n.row(asideID).Status != proto.StatusWorking })

	ended := false
	n.mu.Lock()
	n.heard = func(name, params string) {
		if name == "state.put" && strings.Contains(params, `"side_promoted":true`) {
			select {
			case <-run.ended:
				ended = true
			default:
			}
		}
	}
	n.mu.Unlock()
	if have := n.ask(asChat, asideID, nil); have.code != "" || have.message != "" {
		t.Fatalf("%+v", have)
	}
	n.untilStored("the promotion", asideID, func(state map[string]any) bool {
		of := state["side_of"]
		return state["origin"] == "user" && (of == nil || of == "") && state["side_promoted"] == true && state["is_main"] != true
	})
	n.mu.Lock()
	before := ended
	n.mu.Unlock()
	if !before {
		t.Fatal("the promotion was saved before the process had ended")
	}
	saves := len(n.events("state.put"))
	if have := n.ask(asChat, asideID, nil); have.code != "" || have.message != "" {
		t.Fatalf("doing it again: %+v", have)
	}
	for _, put := range n.events("state.put")[saves:] {
		if strings.Contains(put, asideID) {
			t.Fatalf("doing it again saved %s", put)
		}
	}
	if got := uuids(t, filepath.Join(filepath.Dir(path), asideID+".jsonl"), asideID); !slices.Contains(got, "a4") {
		t.Fatalf("the conversation lost its words: %v", got)
	}
}

// The plugin still answers a message while its last list said idle: the side is not kept yet.
func TestAsideNotPromotedWhileAPluginAnswers(t *testing.T) {
	const id = "agy-11111111-2222-4333-8444-555555555509"
	n := startNodeWith(t, nil, map[string]any{id: map[string]any{"cwd": "/work", "launcher": "agy", "origin": "aside", "origin_known": true, "runtime_assistant": true, "side_of": "main"}})
	n.configure()
	arrived, release := make(chan struct{}), make(chan struct{})
	p := sides("agy")
	p.answer = func(_ *pluginConn, method string, _ json.RawMessage) (any, error) {
		if method == send {
			close(arrived)
			<-release
		}
		return map[string]any{"ok": true}, nil
	}
	agy := n.connect(p)
	agy.listsRows(agySideRow(id, map[string]any{"launcher": "agy", "cwd": "/work"}))
	said := make(chan reply, 1)
	go func() {
		said <- n.ask("assistant.send", id, map[string]any{"text": "hi", "origin": "aside", "origin_known": true})
	}()
	select {
	case <-arrived:
	case have := <-said:
		t.Fatalf("the message did not reach the plugin: %+v", have)
	}
	refusedWith(t, n.ask(asChat, id, nil), "conversation_busy")
	close(release)
	if have := awaited(t, "the message", said); have.code != "" {
		t.Fatalf("%+v", have)
	}
	agy.listsRows(agySideRow(id, map[string]any{"launcher": "agy", "cwd": "/work", "rev": 9}))
	n.until("the side to be kept", func() bool { return n.ask(asChat, id, nil).code == "" })
}
