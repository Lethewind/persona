//go:build !node_shard || node_runtime

package node

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

func TestRuntimeCloseCapabilityIsIndependentOfTerminal(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		t.Run(fmt.Sprint(allowed), func(t *testing.T) {
			n, _ := runtimeNode(t)
			hello := dshHello()
			hello["caps"].(map[string]any)["close"] = allowed
			host := dialRuntime(t, n, hello)
			_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": "close-capability", "status": "working"}}})
			waitFor(t, "runtime session listed", func() bool { _, ok := listed(t, n)["close-capability"]; return ok })
			caps := listed(t, n)["close-capability"].Capabilities
			if caps == nil || caps.Close == nil || *caps.Close != allowed || caps.Terminal {
				t.Fatalf("close %v listed as %+v", allowed, caps)
			}
		})
	}
}

// A runtime row says whether it can be renamed (#6294): what the runtime declared, for its own sessions; a session
// another one started never says so, whatever the runtime declared.
func TestRuntimeRenameCapability(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		t.Run(fmt.Sprint(allowed), func(t *testing.T) {
			n, _ := runtimeNode(t)
			hello := dshHello()
			hello["caps"].(map[string]any)["rename"] = allowed
			host := dialRuntime(t, n, hello)
			_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
				{"session_id": "rename-capability", "status": "idle"},
				{"session_id": "rename-child", "status": "idle", "is_subagent": true, "parent_session_id": "rename-capability"},
			}})
			waitFor(t, "runtime sessions listed", func() bool { _, ok := listed(t, n)["rename-child"]; return ok })
			got := listed(t, n)
			if caps := got["rename-capability"].Capabilities; caps == nil || caps.Rename == nil || *caps.Rename != allowed || caps.Terminal {
				t.Fatalf("rename %v listed as %+v", allowed, caps)
			}
			if caps := got["rename-child"].Capabilities; caps == nil || caps.Rename == nil || *caps.Rename {
				t.Fatalf("a sub-Agent's row lists rename: %+v", caps)
			}
		})
	}
}

// A runtime's sentinel-only update keeps the preceding preview of that same row or subagent.
// The new revision still applies, and a real empty preview can clear the old one.
func TestRuntimeBotmuxSentinelPreviews(t *testing.T) {
	const marker = "BOTMUX_NOTHING_TO_SEND"
	rh, h, _ := runtimePush(t, 0)
	push := func(rev int64, text, child string) proto.Session {
		t.Helper()
		children := []proto.Subagent{{ID: "other", LastText: "unrelated"}, {ID: "child", LastText: child}}
		if rev == 2 {
			slices.Reverse(children)
		}
		rows := []proto.Session{{SessionID: "sample", LastText: text, Rev: rev, Subagents: children}}
		rh.event(h, "runtime.sessions", mustJSON(map[string]any{"sessions": rows}))
		s := onlyRow(t, rh.reg.appendSessions(nil), "sample")
		if s.Rev != rev || len(s.Subagents) != 2 {
			t.Fatalf("got revision %d with %d children, want %d with two children", s.Rev, len(s.Subagents), rev)
		}
		return s
	}
	s := push(1, marker+"\nfirst words", strings.Repeat(" ", maxRuntimeTaskText)+marker+"\nchild words")
	if s.LastText != "first words" || s.Subagents[1].LastText != "child words" {
		t.Errorf("mixed preview after clipping: got %q / %q", s.LastText, s.Subagents[1].LastText)
	}
	s = push(2, marker, marker)
	if s.LastText != "first words" || s.Subagents[0].LastText != "child words" {
		t.Errorf("sentinel-only update: got %q / %q", s.LastText, s.Subagents[0].LastText)
	}
	s = push(3, "", "")
	if s.LastText != "" || s.Subagents[1].LastText != "" {
		t.Errorf("empty update: got %q / %q", s.LastText, s.Subagents[1].LastText)
	}
}

func TestRuntimeBotmuxSentinelNewOwner(t *testing.T) {
	rh, h, _ := runtimePush(t, 0)
	rh.event(h, "runtime.sessions", json.RawMessage(`{"sessions":[{"session_id":"sample","last_text":"first owner's words","subagents":[{"id":"child","last_text":"earlier child"}]}]}`))
	other := rh.reg.add(nil)
	other.hello, other.ready = runtimeHello{Runtime: "other"}, true
	rh.event(other, "runtime.sessions", json.RawMessage(`{"sessions":[{"session_id":"sample","last_text":"BOTMUX_NOTHING_TO_SEND","subagents":[{"id":"child","last_text":"BOTMUX_NOTHING_TO_SEND"}]}]}`))
	s := onlyRow(t, rh.reg.appendSessions(nil), "sample")
	if s.SourceInstanceID != "other" || s.LastText != "" || len(s.Subagents) != 1 || s.Subagents[0].LastText != "" {
		t.Errorf("new owner's preview: got owner %q, text %q, children %+v", s.SourceInstanceID, s.LastText, s.Subagents)
	}
}

func TestRuntimeBotmuxSentinelPaneMerges(t *testing.T) {
	for name, merge := range map[string]func(*Node, *proto.Session){"opencode": (*Node).mergeOpencodeRow, "pi": (*Node).mergePiRow} {
		t.Run(name, func(t *testing.T) {
			rh, h, _ := runtimePush(t, 0)
			n := &Node{runtimes: rh.reg}
			for _, tc := range []struct{ reported, want string }{
				{"BOTMUX_NOTHING_TO_SEND", "host words"},
				{"", "host words"},
				{"plugin words\nBOTMUX_NOTHING_TO_SEND", "plugin words"},
			} {
				rh.event(h, "runtime.sessions", mustJSON(map[string]any{"sessions": []map[string]any{{
					"session_id": "sample", "last_text": tc.reported, "model": "sample-model", "rev": 2,
				}}}))
				s := proto.Session{SessionID: "sample", LastText: "host words"}
				merge(n, &s)
				if s.LastText != tc.want || s.Model != "sample-model" || s.Rev != 2 {
					t.Errorf("report %q: got preview %q, model %q, rev %d; want %q, sample-model, 2", tc.reported, s.LastText, s.Model, s.Rev, tc.want)
				}
			}
		})
	}
}

func TestRuntimeSessionsAreListedAndPushed(t *testing.T) {
	n, hub := runtimeNode(t)
	host := dialRuntime(t, n, dshHello())
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": "session-0a1b", "title": "fix the build", "cwd": "/w/app", "status": "working", "space_name": "app"},
		{"session_id": "../etc", "title": "not a valid id"},
	}})
	waitFor(t, "sessions.changed with the host's session", func() bool {
		for _, s := range hub.lastList() {
			if s.SessionID == "session-0a1b" {
				return true
			}
		}
		return false
	})
	s := listed(t, n)["session-0a1b"]
	if s.Agent != "dsh" || s.AgentLabel != "DSH" || s.SpaceKind != "dsh" || s.Status != proto.StatusWorking || s.Title != "fix the build" || s.SpaceName != "app" {
		t.Fatalf("listed as %+v", s)
	}
	// The source fields the apps gate controls on (as for Codex app-server sessions): what the runtime declared.
	c := s.Capabilities
	if s.SourceKind != proto.SourceRuntime || s.SourceInstanceID != "dsh" || c == nil || !c.Read || !c.Send || !c.Interrupt || !c.Approve ||
		c.Terminal || c.Attach || s.ReadOnlyReason != "" {
		t.Fatalf("source %q/%q caps %+v reason %q", s.SourceKind, s.SourceInstanceID, c, s.ReadOnlyReason)
	}
	if _, bad := listed(t, n)["../etc"]; bad {
		t.Fatal("an invalid id was listed")
	}
	if s.PaneID != "" {
		t.Fatal("a runtime session has no pane")
	}
}

// A runtime that hosts an agent the apps know (here Claude Code) says so: its sessions carry that agent and no label of
// the runtime's; a runtime without a name is labelled by its id; a hello without a runtime id is refused.
func TestRuntimeAgentAndLabel(t *testing.T) {
	n, _ := runtimeNode(t)
	host := dialRuntime(t, n, map[string]any{"runtime": "acme-cloud", "agent": "claude"})
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": "c1", "status": "idle"},
		{"session_id": "c2", "agent": "acme-cloud", "status": "idle"},
	}})
	waitFor(t, "listed", func() bool { _, ok := listed(t, n)["c2"]; return ok })
	got := listed(t, n)
	if s := got["c1"]; s.Agent != "claude" || s.AgentLabel != "" || s.SpaceKind != "acme-cloud" {
		t.Fatalf("c1 %+v", s)
	}
	if s := got["c2"]; s.AgentLabel != "acme-cloud" {
		t.Fatalf("c2 %+v", s)
	}

	c, err := net.Dial("unix", n.runtimeHost.path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	p := rpc.New("x", c)
	go func() { _ = p.Serve(context.Background(), c) }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.Call(ctx, "runtime.hello", map[string]any{"name": "No id"}, nil); err == nil {
		t.Fatal("a hello without a runtime id was taken")
	}
}

func TestRuntimeLeavingTakesItsSessions(t *testing.T) {
	n, hub := runtimeNode(t)
	host := dialRuntime(t, n, dshHello())
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": "session-1", "status": "idle"}}})
	waitFor(t, "listed", func() bool { _, ok := listed(t, n)["session-1"]; return ok })
	_ = host.conn.Close()
	waitFor(t, "gone from the pushed list", func() bool {
		for _, s := range hub.lastList() {
			if s.SessionID == "session-1" {
				return false
			}
		}
		return hub.listCount() > 1
	})
	if _, ok := listed(t, n)["session-1"]; ok {
		t.Fatal("still listed after its host left")
	}
}

func TestRuntimeForwardsSessionCalls(t *testing.T) {
	n, _ := runtimeNode(t)
	host := dialRuntime(t, n, dshHello())
	host.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.items" {
			var items []proto.Item
			for i := 1; i <= 4; i++ { // four tool calls with results: folded on a page counted back from the end
				items = append(items,
					proto.Item{ID: "u", Seq: i * 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c" + string(rune('0'+i)), ToolName: "bash"},
					proto.Item{ID: "r", Seq: i*2 + 1, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c" + string(rune('0'+i)), Text: "ok"})
			}
			items = append([]proto.Item{{ID: "p", Seq: 1, Role: "user", Kind: proto.KindText, Text: "run it"}}, items...)
			return map[string]any{"items": items, "has_more": false, "history": "h1", "to_seq": 9}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": "session-2", "status": "idle"}}})
	waitFor(t, "listed", func() bool { _, ok := listed(t, n)["session-2"]; return ok })

	for i := 0; i < 2; i++ { // the same client_msg_id twice (an app retry): sent once
		if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": "session-2", "text": "hi", "client_msg_id": "m-1"}); err != nil {
			t.Fatal(err)
		}
	}
	if sent := host.got("session.send"); len(sent) != 1 {
		t.Fatalf("host got %d sends", len(sent))
	} else {
		var p struct {
			Text        string `json:"text"`
			ClientMsgID string `json:"client_msg_id"`
		}
		_ = json.Unmarshal(sent[0], &p)
		if p.Text != "hi" || p.ClientMsgID != "m-1" {
			t.Fatalf("sent %s", sent[0])
		}
	}
	if _, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": "session-2"}); err != nil || len(host.got("session.interrupt")) != 1 {
		t.Fatalf("interrupt: %v", err)
	}

	raw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": "session-2", "turns": 2, "fold_work": true, "lazy_images": true})
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Items   []proto.Item `json:"items"`
		History string       `json:"history"`
		ToSeq   int          `json:"to_seq"`
	}
	_ = json.Unmarshal(raw, &page)
	if page.History != "h1" || page.ToSeq != 9 || len(page.Items) != 2 || page.Items[1].Kind != proto.KindFold {
		t.Fatalf("page %s", raw)
	}
	raw, _ = nodeCall(t, n, "session.items", map[string]any{"session_id": "session-2", "after_seq": 3})
	_ = json.Unmarshal(raw, &page)
	if len(page.Items) != 9 {
		t.Fatalf("an after_seq page is not folded: %d items", len(page.Items))
	}

	_, err = nodeCall(t, n, "session.keys", map[string]any{"session_id": "session-2", "keys": []string{"esc"}})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "unsupported" {
		t.Fatalf("keys: %v", err)
	}
	if raw, err := nodeCall(t, n, "session.rename", map[string]any{"session_id": "session-2", "tab_name": "x"}); err != nil || len(host.got("session.rename")) != 0 {
		t.Fatalf("a tab name goes nowhere: %s %v", raw, err)
	}
	if _, err := nodeCall(t, n, "session.rename", map[string]any{"session_id": "session-2", "title": "New name"}); err != nil || len(host.got("session.rename")) != 1 {
		t.Fatalf("rename: %v", err)
	}
}

func TestRuntimeSendRefusedWithoutTheCap(t *testing.T) {
	n, _ := runtimeNode(t)
	host := dialRuntime(t, n, map[string]any{"runtime": "dsh"})
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": "session-3"}}})
	waitFor(t, "listed", func() bool { _, ok := listed(t, n)["session-3"]; return ok })
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": "session-3", "text": "hi"}); err == nil {
		t.Fatal("sent without the send cap")
	}
	if len(host.got("session.send")) != 0 {
		t.Fatal("the host was asked to send")
	}
	if s := listed(t, n)["session-3"]; s.Capabilities == nil || s.Capabilities.Send || s.ReadOnlyReason == "" {
		t.Fatalf("a runtime without send is listed read-only with a reason: %+v %q", s.Capabilities, s.ReadOnlyReason)
	}
}

func TestRuntimeRowCanNarrowSendCapability(t *testing.T) {
	n, _ := runtimeNode(t)
	host := dialRuntime(t, n, map[string]any{"runtime": "dsh", "caps": map[string]any{"send": true}})
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": "session-1", "capabilities": map[string]any{"read": true, "send": false}, "read_only_reason": "not_ready"},
		{"session_id": "session-2", "capabilities": map[string]any{"read": true, "modes": false}},
	}})
	waitFor(t, "listed", func() bool { return len(listed(t, n)) == 2 })
	rows := listed(t, n)
	if s := rows["session-1"]; s.Capabilities == nil || s.Capabilities.Send || s.ReadOnlyReason == "" {
		t.Fatalf("explicitly read-only row: %+v %q", s.Capabilities, s.ReadOnlyReason)
	}
	if s := rows["session-2"]; s.Capabilities == nil || !s.Capabilities.Send || s.ReadOnlyReason != "" {
		t.Fatalf("row that only declares another cap: %+v %q", s.Capabilities, s.ReadOnlyReason)
	}
}

// A row's modes capability (#1843): what the runtime declared, for a row whose agent takes Claude Code's modes or is the
// runtime's own, never a subagent's. Rows of a runtime that did not declare it say false, not nothing.
func TestRuntimeModesCapability(t *testing.T) {
	for _, c := range []struct {
		declared        bool
		rt, rtAgent, id string
		agent           string
		want            bool
	}{
		{true, "orca", "", "session-1", "claude", true},
		{true, "agy", "agy", "session-1", "agy", true},
		{true, "opencode-4242", "opencode", "session-1", "opencode", true},
		{true, "paseo", "", "session-1", "codex", false},
		{true, "paseo", "", "session-1", "claude", true},
		{true, "paseo", "paseo", "session-1", "paseo", false}, // Paseo's catch-all (opencode, grok, ...): its modes refuses them
		{true, "orca", "", "session-1" + subagentSep + "a1", "claude", false},
		{false, "dsh", "dsh", "session-1", "dsh", false},
	} {
		if got := runtimeModes(c.declared, c.rt, c.rtAgent, proto.Session{SessionID: c.id, Agent: c.agent}); got != c.want {
			t.Errorf("%+v: modes %v", c, got)
		}
	}
	n, _ := runtimeNode(t)
	host := dialRuntime(t, n, map[string]any{"runtime": "dsh"})
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": "session-4"}}})
	waitFor(t, "listed", func() bool { _, ok := listed(t, n)["session-4"]; return ok })
	if s := listed(t, n)["session-4"]; s.Capabilities == nil || s.Capabilities.Modes == nil || *s.Capabilities.Modes {
		t.Fatalf("a runtime without modes lists modes false: %+v", s.Capabilities)
	}
}

// A row narrows modes and model for its own session as it narrows rewind (#8133): an agent the runtime keeps archived
// takes none of them (Paseo refuses them), and the efforts a row lists go with its modes. A row that says nothing keeps
// what the runtime declared, as an older bridge's rows do; a runtime that declared no modes lists no efforts.
func TestRuntimeRowNarrowsModesAndModel(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := paseoHello()
	hello["caps"].(map[string]any)["modes"] = true
	hello["caps"].(map[string]any)["model"] = true
	h := dialRuntime(t, n, hello)
	archived := map[string]any{"rewind": false, "rewind_code": false, "modes": false, "model": false, "model_queue": true}
	_ = h.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": "live-claude", "status": "idle", "agent": "claude", "capabilities": map[string]any{"rewind": true, "model_queue": true}},
		{"session_id": "archived-claude", "status": "offline", "agent": "claude", "capabilities": archived},
		{"session_id": "live-grok", "status": "idle", "agent": "paseo", "efforts": []string{"low", "high"}},
		{"session_id": "archived-grok", "status": "offline", "agent": "paseo", "efforts": []string{"low"}, "capabilities": archived},
		{"session_id": "older-bridge", "status": "idle", "agent": "claude"},
	}})
	waitFor(t, "rows listed", func() bool { _, ok := listed(t, n)["older-bridge"]; return ok })
	rows := listed(t, n)
	caps := func(id string) (modes, model bool) {
		c := rows[id].Capabilities
		if c == nil || c.Modes == nil || c.Model == nil {
			t.Fatalf("%s: modes and model said: %+v", id, c)
		}
		return *c.Modes, *c.Model
	}
	for _, c := range []struct {
		id                  string
		modes, model, queue bool // queue: the row's own model_queue (#38181), kept only where the model can switch
		efforts             []string
	}{
		{"live-claude", true, true, true, nil},
		{"archived-claude", false, false, false, nil},
		{"live-grok", false, true, false, []string{"low", "high"}}, // Paseo's catch-all takes no Claude modes, its efforts all the same
		{"archived-grok", false, false, false, nil},
		{"older-bridge", true, true, false, nil},
	} {
		if modes, model := caps(c.id); modes != c.modes || model != c.model || rows[c.id].Capabilities.ModelQueue != c.queue || !slices.Equal(rows[c.id].Efforts, c.efforts) {
			t.Errorf("%s: modes %v model %v queue %v efforts %v, want %v %v %v %v", c.id, modes, model, rows[c.id].Capabilities.ModelQueue, rows[c.id].Efforts, c.modes, c.model, c.queue, c.efforts)
		}
	}
	// A runtime that declared no modes: the node refuses session.modes for its sessions, so none lists efforts.
	other := dialRuntime(t, n, map[string]any{"runtime": "acme-cloud", "caps": map[string]any{"send": true}})
	_ = other.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": "no-modes", "status": "idle", "efforts": []string{"low"},
		"capabilities": map[string]any{"permission_modes": []string{"default", "bypassPermissions"}}}}})
	waitFor(t, "listed", func() bool { _, ok := listed(t, n)["no-modes"]; return ok })
	if s := listed(t, n)["no-modes"]; s.Efforts != nil || s.Capabilities.PermissionModes != 0 {
		t.Fatalf("efforts %v, permission modes %v on a runtime without modes", s.Efforts, s.Capabilities.PermissionModes)
	}
}

// A row of an agent that is not Claude Code lists the permission modes session.modes takes for it (#8261): Persona's
// own, each once, beside capabilities.modes false (older apps show no Claude Code chips there). None where the Claude
// Code chips stand or where the row takes its modes away (archived); and a switch between them reaches the runtime.
func TestRuntimeRowListsItsPermissionModes(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := paseoHello()
	hello["caps"].(map[string]any)["modes"] = true
	h := dialRuntime(t, n, hello)
	both := []string{"default", "bypassPermissions"}
	listedModes := map[string]any{"permission_modes": []string{"default", "yolo", "bypassPermissions", "default"}}
	_ = h.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": "grok", "status": "idle", "agent": "paseo", "capabilities": listedModes},
		{"session_id": "pi", "status": "idle", "agent": "paseo", "capabilities": map[string]any{"permission_modes": []string{"default"}}},
		{"session_id": "claude", "status": "idle", "agent": "claude", "capabilities": listedModes},
		{"session_id": "archived", "status": "offline", "agent": "paseo",
			"capabilities": map[string]any{"modes": false, "permission_modes": both}},
		{"session_id": "older-bridge", "status": "idle", "agent": "paseo"},
	}})
	waitFor(t, "rows listed", func() bool { _, ok := listed(t, n)["older-bridge"]; return ok })
	rows := listed(t, n)
	for _, c := range []struct {
		id    string
		modes bool
		want  []string
	}{
		{"grok", false, both},
		{"pi", false, []string{"default"}},
		{"claude", true, nil},
		{"archived", false, nil},
		{"older-bridge", false, nil},
	} {
		got := rows[c.id].Capabilities
		if got == nil || got.Modes == nil || *got.Modes != c.modes || got.PermissionModes != proto.PermissionModeSetOf(c.want...) {
			t.Errorf("%s: %+v, want modes %v and permission modes %v", c.id, got, c.modes, c.want)
		}
	}
	if _, err := nodeCall(t, n, "session.modes", map[string]any{"session_id": "grok", "permission_mode": "bypassPermissions"}); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(h.got("session.modes")[0], &m)
	if m["session_id"] != "grok" || m["permission_mode"] != "bypassPermissions" {
		t.Fatalf("modes %v", m)
	}
}

func TestAgyRowPreservesPermissionModesAlongsideClaudeModes(t *testing.T) {
	n, _ := runtimeNode(t)
	h := dialRuntime(t, n, map[string]any{
		"runtime": "agy", "name": "Antigravity", "agent": "agy", "launcher": "agy",
		"caps": map[string]any{"send": true, "modes": true, "assistant": true},
	})
	noAuto := []string{"default", "acceptEdits", "plan", "bypassPermissions"}
	_ = h.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": "agy-1", "status": "idle", "agent": "agy", "capabilities": map[string]any{"rewind": false, "permission_modes": noAuto}},
	}})
	waitFor(t, "agy row listed", func() bool { _, ok := listed(t, n)["agy-1"]; return ok })
	got := listed(t, n)["agy-1"].Capabilities
	if got == nil || got.Modes == nil || !*got.Modes || got.PermissionModes != proto.PermissionModeSetOf(noAuto...) {
		t.Fatalf("agy caps = %+v, want modes=true and permission_modes=%v", got, noAuto)
	}
}

// session.info of a runtime's session whose counts nobody gives (no transcript here) says they are unknown, so the
// apps leave them out (#8261); the zeros stay for older apps, which decode them as required numbers.
func TestRuntimeSessionInfoSaysItsCountsAreUnknown(t *testing.T) {
	n, _ := runtimeNode(t)
	h := dialRuntime(t, n, paseoHello())
	_ = h.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": "grok", "status": "idle", "agent": "paseo", "model": "grok-5", "permission_mode": "bypassPermissions"},
	}})
	waitFor(t, "listed", func() bool { _, ok := listed(t, n)["grok"]; return ok })
	raw, err := nodeCall(t, n, "session.info", map[string]any{"session_id": "grok"})
	if err != nil {
		t.Fatal(err)
	}
	var info map[string]any
	_ = json.Unmarshal(raw, &info)
	if info["usage_unknown"] != true || info["turns"] != float64(0) || info["context_tokens"] != float64(0) || info["model"] != "grok-5" ||
		info["permission_mode"] != "bypassPermissions" {
		t.Fatalf("info %s", raw)
	}
}

func TestRuntimeItemsAndDeltasReachTheHub(t *testing.T) {
	n, hub := runtimeNode(t)
	host := dialRuntime(t, n, dshHello())
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": "session-4"}}})
	waitFor(t, "listed", func() bool { _, ok := listed(t, n)["session-4"]; return ok })
	if _, err := nodeCall(t, n, "session.watch", map[string]any{"session_id": "session-4", "since_seq": 5}); err != nil {
		t.Fatal(err)
	}
	if w := host.got("session.watch"); len(w) != 1 {
		t.Fatal("watch not forwarded")
	}
	_ = host.peer.Notify("session.items", map[string]any{"session_id": "session-4", "from_seq": 5, "to_seq": 7, "history": "h", "update": true,
		"items": []proto.Item{{ID: "a", Seq: 7, Role: "assistant", Kind: proto.KindText, Text: "done"}}})
	_ = host.peer.Notify("session.delta", map[string]any{"session_id": "session-4", "text": "do"})
	_ = host.peer.Notify("session.items", map[string]any{"session_id": "someone-else", "to_seq": 1})
	waitFor(t, "items and delta", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.items) == 1 && len(hub.deltas) == 1
	})
	time.Sleep(50 * time.Millisecond)
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.items) != 1 {
		t.Fatalf("items for a session the host does not list were forwarded: %d", len(hub.items))
	}
	var pushed struct {
		Update bool `json:"update"`
	}
	if err := json.Unmarshal(hub.items[0], &pushed); err != nil || !pushed.Update {
		t.Fatalf("in-place update flag lost: %s (%v)", hub.items[0], err)
	}
	if n.runtimes.watching["session-4"] != 7 {
		t.Fatalf("watched seq %d", n.runtimes.watching["session-4"])
	}
}

func TestRuntimeRewatchesWhenItComesBack(t *testing.T) {
	n, _ := runtimeNode(t)
	first := dialRuntime(t, n, dshHello())
	_ = first.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": "session-5"}}})
	waitFor(t, "listed", func() bool { _, ok := listed(t, n)["session-5"]; return ok })
	if _, err := nodeCall(t, n, "session.watch", map[string]any{"session_id": "session-5", "since_seq": 12}); err != nil {
		t.Fatal(err)
	}
	_ = first.conn.Close()
	waitFor(t, "unlisted", func() bool { _, ok := listed(t, n)["session-5"]; return !ok })

	second := dialRuntime(t, n, dshHello())
	_ = second.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": "session-5"}}})
	waitFor(t, "watched again", func() bool { return len(second.got("session.watch")) == 1 })
	var p struct {
		SinceSeq int `json:"since_seq"`
	}
	_ = json.Unmarshal(second.got("session.watch")[0], &p)
	if p.SinceSeq != 12 {
		t.Fatalf("rewatched since %d", p.SinceSeq)
	}
}

func TestRuntimeInteractionGoesToThePhone(t *testing.T) {
	n, hub := runtimeNode(t)
	host := dialRuntime(t, n, dshHello())
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": "session-6", "title": "deploy", "cwd": "/w/app"}}})
	waitFor(t, "listed", func() bool { _, ok := listed(t, n)["session-6"]; return ok })
	allow := true
	hub.mu.Lock()
	hub.resolve = func(ix proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &allow} }
	hub.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var res proto.Resolution
	err := host.peer.Call(ctx, "interaction.create", map[string]any{"interaction": map[string]any{
		"kind": "permission", "session_id": "session-6", "tool_name": "bash", "tool_use_id": "call_1",
		"tool_input": map[string]any{"command": "rm -rf build"}, "summary": "rm -rf build", "workspace_write_verified": true, "loop_paths_verified": true, "read_paths_verified": true, "read_paths_unconfirmed": true}}, &res)
	if err != nil {
		t.Fatal(err)
	}
	if res.Allow == nil || !*res.Allow {
		t.Fatalf("resolution %+v", res)
	}
	hub.mu.Lock()
	ix := hub.asked[0]
	hub.mu.Unlock()
	if ix.LoopPathsVerified || ix.WorkspaceWriteVerified || ix.ReadPathsVerified || ix.ReadPathsUnconfirmed || ix.ID == "" || ix.SessionTitle != "deploy" || ix.Cwd != "/w/app" || !ix.Resumable || ix.ExpiresAt.IsZero() {
		t.Fatalf("asked %+v", ix)
	}
	if ix.Agent != "dsh" || ix.AgentLabel != "DSH" { // drawn as DSH's card, not Claude's (whose "Always Allow in Session" DSH cannot keep)
		t.Fatalf("agent %q label %q", ix.Agent, ix.AgentLabel)
	}

	// Asked again for the same tool call (through the next node): the same id, so the hub hangs it on the same card.
	_ = host.peer.Call(ctx, "interaction.create", map[string]any{"interaction": map[string]any{
		"kind": "permission", "session_id": "session-6", "tool_name": "bash", "tool_use_id": "call_1"}}, &res)
	hub.mu.Lock()
	again := hub.asked[1].ID
	hub.mu.Unlock()
	if again != ix.ID {
		t.Fatalf("ids %s / %s", ix.ID, again)
	}

	hub.mu.Lock()
	hub.resolve = func(proto.Interaction) proto.Resolution { return proto.Resolution{Dismiss: true} }
	hub.mu.Unlock()
	res = proto.Resolution{}
	_ = host.peer.Call(ctx, "interaction.create", map[string]any{"interaction": map[string]any{
		"kind": "question", "session_id": "session-6", "questions": []map[string]any{{"question": "Which?", "options": []map[string]any{{"label": "A"}}}}}}, &res)
	if !res.Dismiss {
		t.Fatalf("a dismissed card answers dismiss: %+v", res)
	}
	if err := host.peer.Call(ctx, "interaction.create", map[string]any{"interaction": map[string]any{
		"kind": "permission", "session_id": "not-listed"}}, &res); err == nil {
		t.Fatal("asked for a session the host does not list")
	}
}

// A card under an id the runtime chose is resumable, as one with a tool call id is: the runtime SDK asks the next node
// with the same card. So the hub keeps it through a hub link drop, and the drop answers node_gone (the runtime asks
// again once a hub is back), never a dismiss: that reached the runtime before it heard the hub was gone, and the Paseo
// bridge took a Codex or ACP card, which carries no tool call id, for one the user handed back (#8128). A card with
// neither id is still dismissed: its next ask would be another card.
func TestRuntimeCardSurvivesAHubLinkDrop(t *testing.T) {
	for _, tc := range []struct {
		name, id, toolUseID string
		resumable           bool
	}{
		{name: "the runtime's own id", id: "paseo-0123456789abcdef", resumable: true},
		{name: "a tool call id", toolUseID: "call_9", resumable: true},
		{name: "neither", resumable: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, hub := runtimeNode(t)
			host := dialRuntime(t, n, dshHello())
			_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": "session-7", "title": "build"}}})
			waitFor(t, "listed", func() bool { _, ok := listed(t, n)["session-7"]; return ok })
			asked, release := make(chan struct{}), make(chan struct{})
			t.Cleanup(func() { close(release) })
			hub.mu.Lock()
			hub.resolve = func(proto.Interaction) proto.Resolution { // on the phone, unanswered, until the link drops
				close(asked)
				<-release
				return proto.Resolution{Dismiss: true}
			}
			hub.mu.Unlock()

			var res proto.Resolution
			done := make(chan error, 1)
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				ix := map[string]any{"kind": "permission", "session_id": "session-7", "tool_name": "shell", "summary": "make"}
				if tc.id != "" {
					ix["id"] = tc.id
				}
				if tc.toolUseID != "" {
					ix["tool_use_id"] = tc.toolUseID
				}
				done <- host.peer.Call(ctx, "interaction.create", map[string]any{"interaction": ix}, &res)
			}()
			select {
			case <-asked:
			case <-time.After(5 * time.Second):
				t.Fatal("the card never reached the hub")
			}
			hub.mu.Lock()
			ix := hub.asked[0]
			hub.mu.Unlock()
			if ix.Resumable != tc.resumable || (tc.id != "" && ix.ID != tc.id) {
				t.Fatalf("asked %s resumable %v (want %v)", ix.ID, ix.Resumable, tc.resumable)
			}

			hub.drop() // the hub link drops under the card
			var err error
			select {
			case err = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the runtime got no answer after the hub link dropped")
			}
			var re *rpc.Error
			gone := errors.As(err, &re) && re.Code == "node_gone"
			if tc.resumable && !gone {
				t.Fatalf("a resumable card under a dropped hub link: %v, %+v (want node_gone: the runtime asks the next hub)", err, res)
			}
			if !tc.resumable && (err != nil || !res.Dismiss) {
				t.Fatalf("a card with no stable id under a dropped hub link: %v, %+v (want a dismiss)", err, res)
			}
		})
	}
}

func TestRuntimeStartFromTheLauncher(t *testing.T) {
	n, _ := runtimeNode(t)
	host := dialRuntime(t, n, dshHello())
	host.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": "session-new", "cwd": "/w/app", "status": "idle"}}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	shellLaunchersOf(t, proto.Launcher{Name: "claude"})
	raw, err := nodeCall(t, n, "launchers.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var ls struct {
		Launchers []proto.Launcher `json:"launchers"`
	}
	_ = json.Unmarshal(raw, &ls)
	if len(ls.Launchers) != 2 || ls.Launchers[1].Name != "dsh" || ls.Launchers[1].Source != "dsh" || ls.Launchers[1].Agent != "dsh" {
		t.Fatalf("launchers %s", raw)
	}
	raw, err = nodeCall(t, n, "session.start", map[string]any{"cwd": "/w/app", "launcher": "dsh", "async": true})
	if err != nil {
		t.Fatal(err)
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(raw, &started)
	if started.Session.SessionID != "session-new" || started.Session.Agent != "dsh" {
		t.Fatalf("started %s", raw)
	}
	if _, ok := listed(t, n)["session-new"]; !ok {
		t.Fatal("not listed right after the start")
	}
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": "session-new", "text": "go"}); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeStartForwardsAntigravityImageOnlyPrompt(t *testing.T) {
	testRuntimeStartForwardsAgyImageOnlyPrompt(t, agyAgent)
}

func TestAgyDesktopStartForwardsImageOnlyPrompt(t *testing.T) {
	testRuntimeStartForwardsAgyImageOnlyPrompt(t, agyDesktopRuntimeID)
}

func testRuntimeStartForwardsAgyImageOnlyPrompt(t *testing.T, runtimeID string) {
	t.Helper()
	node, _ := runtimeNode(t)
	hello := map[string]any{"runtime": runtimeID, "launcher": runtimeID, "version": "test", "caps": map[string]any{"start": true}}
	host := dialRuntime(t, node, hello)
	// A fresh local Antigravity start checks its directory on this node before the handoff (#30057), so it is real.
	work := t.TempDir()
	host.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": proto.Session{SessionID: "agy-new", Cwd: work}}, nil
		}
		return nil, nil
	}
	images := []proto.Image{{Mime: "image/png", Data: "aW1hZ2U="}}
	_, err := nodeCall(t, node, "session.start", map[string]any{"cwd": work, "host": proto.EngineOrca,
		"launcher": runtimeID, "client_msg_id": "start-photo", "images": images})
	if err != nil {
		t.Fatal(err)
	}
	starts := host.got("session.start")
	var start struct {
		Prompt      string        `json:"prompt"`
		ClientMsgID string        `json:"client_msg_id"`
		Images      []proto.Image `json:"images"`
	}
	if len(starts) != 1 || json.Unmarshal(starts[0], &start) != nil || start.Prompt != "" ||
		start.ClientMsgID != "start-photo" || !slices.Equal(start.Images, images) {
		t.Fatalf("runtime starts: %s", starts)
	}
}

func TestPollAgentsPublishesWithoutHerdr(t *testing.T) {
	n, hub := runtimeNode(t)
	n.events = newHerdrEvents()
	n.metas = map[string]quickMeta{}
	n.bgScans = map[string]*bgScan{}
	n.panePIDs = map[string]panePID{}
	n.modes = map[string]sessionModes{}
	n.driving = map[string]bool{}
	n.panes = map[string]string{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go n.pollAgents(ctx)
	// The host's list changes without a runtime.sessions push reaching publish directly: the poll has to carry it.
	h := n.runtimes.add(nil)
	h.mu.Lock()
	h.ready, h.hello.Runtime = true, "dsh"
	h.mu.Unlock()
	n.runtimes.setSessions(h, []proto.Session{{SessionID: "session-poll", Status: proto.StatusIdle, Agent: "dsh"}})
	waitFor(t, "a list pushed by the poll with herdr missing", func() bool {
		for _, s := range hub.lastList() {
			if s.SessionID == "session-poll" {
				return true
			}
		}
		return false
	})
}

// A runtime's session can list the subagents and background tasks it left running (DSH's subagents, workflows,
// background shells): the rows keep the valid ones, each subagent readable as "<session>@<child>"; the calls and
// pushes about a subagent go to (and come from) the runtime of its parent, whatever it is not.
func TestRuntimeSubagentsAndBackground(t *testing.T) {
	n, hub := runtimeNode(t)
	host := dialRuntime(t, n, dshHello())
	host.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.items" {
			return map[string]any{"items": []proto.Item{{ID: "1#0", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "from the child"}},
				"has_more": false, "history": "dsh:session-7@child-1", "to_seq": 1}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	started := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{
		"session_id": "session-7", "status": "done",
		"subagents": []map[string]any{
			{"id": "child-1", "session_id": "whatever", "description": "Map the code", "running": true, "tool_use_id": "call-1", "started_at": started,
				"model": strings.Repeat("m", maxRuntimeTaskText+1), "tokens": 1234},
			{"id": "../bad", "description": "not a valid id", "running": true},
			{"id": "child-1", "description": "the same child twice"},
			{"id": "child-2", "description": "done already", "running": false},
		},
		"background": []map[string]any{
			{"id": "workflow-1", "kind": "agent", "description": "review", "output_file": "/etc/passwd", "started_at": started},
			{"id": "bash-1", "kind": "anything", "command": "sleep 60"},
			{"id": " ", "kind": "shell"},
		},
	}}})
	waitFor(t, "listed", func() bool { _, ok := listed(t, n)["session-7"]; return ok })
	s := listed(t, n)["session-7"]
	if len(s.Subagents) != 2 || s.Subagents[0].SessionID != "session-7@child-1" || !s.Subagents[0].Running ||
		s.Subagents[0].ToolUseID != "call-1" || !s.Subagents[0].StartedAt.Equal(started) || s.Subagents[1].SessionID != "session-7@child-2" {
		t.Fatalf("subagents %+v", s.Subagents)
	}
	if a := s.Subagents[0]; a.Model != strings.Repeat("m", maxRuntimeTaskText)+"…" || a.Tokens != 1234 { // #5030: its model clipped like its text
		t.Fatalf("subagent model %q tokens %d", a.Model, a.Tokens)
	}
	if len(s.Background) != 2 || s.Background[0].Kind != "agent" || s.Background[0].OutputFile != "" || s.Background[1].Kind != "shell" {
		t.Fatalf("background %+v", s.Background)
	}

	// Paging and watching the subagent go to the parent's runtime with the subagent's id.
	raw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": "session-7@child-1", "turns": 1})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "from the child") {
		t.Fatalf("page %s", raw)
	}
	var p struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(host.got("session.items")[0], &p)
	if p.SessionID != "session-7@child-1" {
		t.Fatalf("asked the runtime about %q", p.SessionID)
	}
	if _, err := nodeCall(t, n, "session.watch", map[string]any{"session_id": "session-7@child-1", "since_seq": 0}); err != nil {
		t.Fatal(err)
	}
	_ = host.peer.Notify("session.items", map[string]any{"session_id": "session-7@child-1", "from_seq": 1, "to_seq": 2, "history": "h",
		"items": []proto.Item{{ID: "2#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "more"}}})
	_ = host.peer.Notify("session.delta", map[string]any{"session_id": "session-7@child-1", "text": "mo"})
	_ = host.peer.Notify("session.items", map[string]any{"session_id": "session-8@child-1", "to_seq": 1}) // not its session
	waitFor(t, "the subagent's items and live text at the hub", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.items) == 1 && len(hub.deltas) == 1
	})
	time.Sleep(50 * time.Millisecond)
	hub.mu.Lock()
	got := len(hub.items)
	hub.mu.Unlock()
	if got != 1 {
		t.Fatalf("pushes for a subagent of a session the runtime does not list went through: %d", got)
	}

	// An id that only looks like a subagent's is no runtime's.
	for _, id := range []string{"session-7@", "@child-1", "session-7@a/b"} {
		if h, _, _ := n.runtimes.belongs(id); h != nil {
			t.Fatalf("%q belongs to a runtime", id)
		}
	}
}

// A session of a runtime's that another of its sessions started (is_subagent, parent_session_id: an agent another
// Paseo agent created, #4494) is listed under it, with its root filled in, however deep. One that waits for the user
// is a row of its own while it does: it names no parent, so no app folds it away or leaves it out of a count; it names
// the parent it asks for instead (asking_parent_session_id, #5120). The runtime's started_at is kept; what the rows
// fold under is the manager's, whatever the runtime says.
func TestRuntimeSessionAnotherStarted(t *testing.T) {
	n, _ := runtimeNode(t)
	host := dialRuntime(t, n, paseoHello())
	rows := func(leaf string) []map[string]any {
		return []map[string]any{
			{"session_id": "lead", "status": "idle", "cwd": "/w/app", "started_at": "2026-11-12T08:00:00Z",
				"folded_under": "x", "children": map[string]any{"total": 9}, "asking_parent_session_id": "y"},
			{"session_id": "mid", "status": "idle", "cwd": "/w/app", "is_subagent": true, "parent_session_id": "lead"},
			{"session_id": "leaf", "status": leaf, "cwd": "/w/app", "is_subagent": true, "parent_session_id": "mid", "root_session_id": "lead"},
		}
	}
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": rows("working")})
	waitFor(t, "listed", func() bool { _, ok := listed(t, n)["leaf"]; return ok })
	got := listed(t, n)
	if mid, leaf := got["mid"], got["leaf"]; !mid.IsSubagent || mid.ParentSessionID != "lead" || mid.RootSessionID != "lead" ||
		!leaf.IsSubagent || leaf.ParentSessionID != "mid" || leaf.RootSessionID != "lead" || got["lead"].IsSubagent {
		t.Fatalf("mid under %q (root %q), leaf under %q (root %q)", mid.ParentSessionID, mid.RootSessionID, leaf.ParentSessionID, leaf.RootSessionID)
	}
	if lead := got["lead"]; !lead.StartedAt().Equal(time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)) || lead.FoldedUnder() != "" ||
		lead.Children() != (proto.SessionChildren{}) || lead.AskingParentSessionID() != "" {
		t.Fatalf("the runtime's started_at, and none of the rest of the hierarchy: %+v", lead.Hierarchy)
	}
	if leaf := got["leaf"]; leaf.AskingParentSessionID() != "" {
		t.Fatalf("a working child asks for no parent: %+v", leaf.Hierarchy)
	}

	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": rows("blocked")})
	waitFor(t, "waiting for the user", func() bool { return listed(t, n)["leaf"].Status == proto.StatusBlocked })
	got = listed(t, n)
	if leaf := got["leaf"]; leaf.IsSubagent || leaf.ParentSessionID != "" || leaf.RootSessionID != "" {
		t.Fatalf("a session that waits for the user still names a parent: %+v", leaf)
	}
	if leaf := got["leaf"]; leaf.AskingParentSessionID() != "mid" {
		t.Fatalf("a session that waits for the user names the parent it asks for: %+v", leaf.Hierarchy)
	}
	if mid := got["mid"]; !mid.IsSubagent || mid.ParentSessionID != "lead" {
		t.Fatalf("the others keep theirs: %+v", mid)
	}

	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": rows("idle")})
	waitFor(t, "answered: under its parent again", func() bool { s := listed(t, n)["leaf"]; return s.ParentSessionID == "mid" && s.RootSessionID == "lead" })
	if leaf := listed(t, n)["leaf"]; leaf.AskingParentSessionID() != "" {
		t.Fatalf("answered, it asks for no parent: %+v", leaf.Hierarchy)
	}
}

// A runtime running another version of a package the node carries is offered the node's in the hello reply, and
// fetches it with runtime.package; one running the same is not (docs/integrations/runtimes.md "Auto-update").
func TestRuntimePackageUpdate(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(runtimepkg.OverrideEnv, dir)
	root := filepath.Join(dir, "persona-dsh-runtime")
	for path, data := range map[string]string{"dsh/lib/plugin.js": "export const api = 1", "runtime-sdk/index.js": "export {}"} {
		_ = os.MkdirAll(filepath.Join(root, filepath.Dir(path)), 0o755)
		if err := os.WriteFile(filepath.Join(root, path), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pkg, err := runtimepkg.Load("persona-dsh-runtime")
	if err != nil || pkg == nil {
		t.Fatal(err)
	}
	n, _ := runtimeNode(t)

	hello := dshHello()
	hello["package"] = map[string]any{"name": "persona-dsh-runtime", "hash": "an-older-one"}
	old := dialRuntime(t, n, hello)
	offer, _ := old.helloR["update"].(map[string]any)
	if offer["name"] != "persona-dsh-runtime" || offer["hash"] != pkg.Hash || offer["version"] == nil {
		t.Fatalf("hello answered %v", old.helloR)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var got struct {
		Name  string `json:"name"`
		Hash  string `json:"hash"`
		Files []struct {
			Path string `json:"path"`
			Data string `json:"data"`
		} `json:"files"`
	}
	if err := old.peer.Call(ctx, "runtime.package", map[string]any{"name": "persona-dsh-runtime"}, &got); err != nil {
		t.Fatal(err)
	}
	var files []runtimepkg.File
	for _, f := range got.Files {
		data, err := base64.StdEncoding.DecodeString(f.Data)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, runtimepkg.File{Path: f.Path, Data: data})
	}
	if got.Name != "persona-dsh-runtime" || got.Hash != pkg.Hash || runtimepkg.Hash(files) != pkg.Hash || len(files) != 2 {
		t.Fatalf("package %s %s, %d files", got.Name, got.Hash, len(files))
	}
	if err := old.peer.Call(ctx, "runtime.package", map[string]any{"name": "something-else"}, &got); err == nil {
		t.Fatal("a package the node does not carry was served")
	}

	// Running the node's own: nothing offered. Without a package (an older runtime): nothing either.
	same := dshHello()
	same["runtime"], same["launcher"] = "dsh2", "dsh2"
	same["package"] = map[string]any{"name": "persona-dsh-runtime", "hash": pkg.Hash}
	if r := dialRuntime(t, n, same); r.helloR["update"] != nil {
		t.Fatalf("offered its own package: %v", r.helloR)
	}
	plain := dshHello()
	plain["runtime"], plain["launcher"] = "dsh3", "dsh3"
	if r := dialRuntime(t, n, plain); r.helloR["update"] != nil {
		t.Fatalf("offered a package to a runtime without one: %v", r.helloR)
	}
}

// "Always Allow in Session" on a runtime's card (#3974): the node names the grant, never the runtime: one key for this runtime's
// tool, only on a permission card that offers it, never in the health space or on a card with fields.
func TestRuntimeAskAlwaysKeys(t *testing.T) {
	n, hub := runtimeNode(t)
	hello := dshHello()
	hello["caps"].(map[string]any)["keep_always"] = true // DSH asks the hub to keep it (caps.keep_always)
	host := dialRuntime(t, n, hello)
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": "session-7", "title": "deploy", "cwd": "/w/app"},
		{"session_id": "session-h", "title": "health", "cwd": "/home/me/.persona/health"},
	}})
	waitFor(t, "listed", func() bool { m := listed(t, n); _, a := m["session-7"]; _, b := m["session-h"]; return a && b })
	allow := true
	hub.mu.Lock()
	hub.resolve = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &allow, Always: true} }
	hub.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ask := func(ix map[string]any) proto.Interaction {
		t.Helper()
		var res proto.Resolution
		if err := host.peer.Call(ctx, "interaction.create", map[string]any{"interaction": ix}, &res); err != nil {
			t.Fatal(err)
		}
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return hub.asked[len(hub.asked)-1]
	}
	for _, c := range []struct {
		name string
		ix   map[string]any
		want []string
	}{
		{"offered", map[string]any{"kind": "permission", "session_id": "session-7", "tool_name": "Bash", "tool_use_id": "c1",
			"always_label": "本会话不再问 Bash"}, []string{"runtime:dsh:tool:Bash"}},
		{"the runtime's own keys are dropped", map[string]any{"kind": "permission", "session_id": "session-7", "tool_name": "Bash",
			"tool_use_id": "c2", "always_label": "本会话不再问 Bash", "always_keys": []string{"tool:*", "runtime:dsh:tool:Edit"}},
			[]string{"runtime:dsh:tool:Bash"}},
		{"not offered", map[string]any{"kind": "permission", "session_id": "session-7", "tool_name": "Bash", "tool_use_id": "c3",
			"always_keys": []string{"runtime:dsh:tool:Bash"}}, nil},
		{"no tool", map[string]any{"kind": "permission", "session_id": "session-7", "tool_use_id": "c4", "always_label": "x"}, nil},
		{"a card with fields", map[string]any{"kind": "permission", "session_id": "session-7", "tool_name": "Bash", "tool_use_id": "c5",
			"always_label": "x", "fields": []map[string]any{{"key": "pw", "label": "密码", "secret": true}}}, nil},
		{"the health space", map[string]any{"kind": "permission", "session_id": "session-h", "tool_name": "Bash", "tool_use_id": "c6",
			"always_label": "x"}, nil},
		{"a question", map[string]any{"kind": "question", "session_id": "session-7", "tool_use_id": "c7", "always_label": "x",
			"always_keys": []string{"runtime:dsh:tool:Bash"},
			"questions":   []map[string]any{{"question": "Which?", "options": []map[string]any{{"label": "A"}}}}}, nil},
	} {
		if got := ask(c.ix); !slices.Equal(got.AlwaysKeys, c.want) {
			t.Errorf("%s: always keys %q, want %q", c.name, got.AlwaysKeys, c.want)
		}
	}
}

// A runtime that did not ask the hub to keep its grants gets no key, whatever its card offers: opencode's always is its
// own save rule and Paseo's its suggestions (Bash(npm test)), narrower than the whole tool (#3974 review).
func TestRuntimeAskAlwaysKeysOnlyWhenAsked(t *testing.T) {
	for _, c := range []struct {
		runtime, label string
	}{
		{"opencode", "总是允许 npm test *"},
		{"paseo", "这个项目不再问：Bash(npm test)"},
		{"dsh", "本会话不再问 Bash"}, // an older DSH plugin, without caps.keep_always
	} {
		t.Run(c.runtime, func(t *testing.T) {
			n, hub := runtimeNode(t)
			host := dialRuntime(t, n, map[string]any{"runtime": c.runtime, "name": c.runtime, "version": "test",
				"caps": map[string]any{"send": true}})
			_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": "session-8", "cwd": "/w/app"}}})
			waitFor(t, "listed", func() bool { _, ok := listed(t, n)["session-8"]; return ok })
			allow := true
			hub.mu.Lock()
			hub.resolve = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &allow, Always: true} }
			hub.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var res proto.Resolution
			if err := host.peer.Call(ctx, "interaction.create", map[string]any{"interaction": map[string]any{
				"kind": "permission", "session_id": "session-8", "tool_name": "Bash", "tool_use_id": "c1",
				"always_label": c.label, "always_keys": []string{"runtime:" + c.runtime + ":tool:Bash"}}}, &res); err != nil {
				t.Fatal(err)
			}
			hub.mu.Lock()
			got := hub.asked[len(hub.asked)-1]
			hub.mu.Unlock()
			if len(got.AlwaysKeys) != 0 {
				t.Fatalf("always keys %q, want none", got.AlwaysKeys)
			}
			if got.AlwaysLabel != c.label {
				t.Fatalf("the runtime's own always offer was changed: %q", got.AlwaysLabel)
			}
		})
	}
}

func TestRuntimeSendOmitsEmptyImagesOnWire(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := map[string]any{
		"runtime": agyDesktopRuntimeID,
		"agent":   agyDesktopRuntimeID,
		"name":    "Antigravity Desktop",
		"version": "test",
		"caps":    map[string]any{"send": true, "queue_edit": true},
	}
	host := dialRuntime(t, n, hello)
	const sid = "desktop-agy-11111111-2222-4333-8444-555555555555"
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": sid, "cwd": "/w/app"}}})
	waitFor(t, "listed", func() bool { _, ok := listed(t, n)[sid]; return ok })

	for _, tc := range []struct {
		name   string
		params map[string]any
	}{
		{"omitted images", map[string]any{"session_id": sid, "text": "hello"}},
		{"null images", map[string]any{"session_id": sid, "text": "hello again", "images": nil}},
		{"empty images", map[string]any{"session_id": sid, "text": "hello empty", "images": []proto.Image{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(host.got("session.send"))
			if _, err := nodeCall(t, n, "session.send", tc.params); err != nil {
				t.Fatalf("session.send: %v", err)
			}
			calls := host.got("session.send")
			if len(calls) != before+1 {
				t.Fatalf("got %d sends, want %d", len(calls), before+1)
			}
			raw := calls[len(calls)-1]
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(raw, &obj); err != nil {
				t.Fatalf("unmarshal wire send: %v", err)
			}
			if v, ok := obj["images"]; ok {
				t.Fatalf("wire session.send unexpectedly included images=%s (full=%s)", v, raw)
			}
		})
	}

	// Non-empty images are still forwarded intact.
	imgs := []proto.Image{{Mime: "image/png", Data: "aW1hZ2U="}}
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sid, "text": "with pic", "images": imgs}); err != nil {
		t.Fatalf("session.send with images: %v", err)
	}
	var withImg struct {
		Images []proto.Image `json:"images"`
	}
	calls := host.got("session.send")
	if err := json.Unmarshal(calls[len(calls)-1], &withImg); err != nil || !slices.Equal(withImg.Images, imgs) {
		t.Fatalf("wire images mismatch: got=%s err=%v", calls[len(calls)-1], err)
	}

	// session.queue.edit without keep omits null on the wire.
	if _, err := nodeCall(t, n, "session.queue.edit", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("session.queue.edit: %v", err)
	}
	editCalls := host.got("session.queue.edit")
	var editObj map[string]json.RawMessage
	if len(editCalls) != 1 || json.Unmarshal(editCalls[0], &editObj) != nil {
		t.Fatalf("queue edit calls: %s", editCalls)
	}
	if v, ok := editObj["keep"]; ok {
		t.Fatalf("wire session.queue.edit unexpectedly included keep=%s", v)
	}
}

func TestRuntimeSendLogsUnexpectedCompanionError(t *testing.T) {
	n, _ := runtimeNode(t)
	var logs lockedLogBuffer
	n.logger = log.New(&logs, "", 0)
	hello := map[string]any{
		"runtime": agyDesktopRuntimeID,
		"agent":   agyDesktopRuntimeID,
		"name":    "Antigravity Desktop",
		"version": "test",
		"caps":    map[string]any{"send": true},
	}
	host := dialRuntime(t, n, hello)
	const sid = "desktop-agy-11111111-2222-4333-8444-555555555555"
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": sid, "cwd": "/w/app"}}})
	waitFor(t, "listed", func() bool { _, ok := listed(t, n)[sid]; return ok })

	var nextErr error
	host.mu.Lock()
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.send" {
			return nil, nextErr
		}
		return map[string]any{"ok": true}, nil
	}
	host.mu.Unlock()

	// Coded refusal should not be logged as an unexpected companion exception.
	nextErr = &rpc.Error{Code: "busy", Message: "session is busy"}
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sid, "text": "one"}); err == nil {
		t.Fatal("expected busy error")
	}
	if got := logs.String(); got != "" {
		t.Fatalf("unexpected log for coded refusal: %q", got)
	}

	// Uncoded companion exception must be logged with runtime, method, session, and redacted error text.
	const fakeSecret = "superSecretValue1234567890"
	nextErr = &rpc.Error{Message: "Cannot read properties of null (reading 'map') Authorization: Bearer " + fakeSecret}
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sid, "text": "two"}); err == nil {
		t.Fatal("expected companion exception")
	}
	got := logs.String()
	for _, want := range []string{agyDesktopRuntimeID, "session.send", sid, "Cannot read properties of null (reading 'map')"} {
		if !strings.Contains(got, want) {
			t.Fatalf("node log %q missing %q", got, want)
		}
	}
	if strings.Contains(got, fakeSecret) {
		t.Fatalf("node log leaked secret: %q", got)
	}
}

func TestAgyPlanApprovalUpdatesPersistedMode(t *testing.T) {
	n, hub := runtimeNode(t)
	hello := map[string]any{
		"runtime": agyRuntimeID,
		"agent":   agyAgent,
		"name":    "Antigravity",
		"version": "test",
		"caps":    map[string]any{"send": true, "modes": true, "assistant_environment": true},
	}
	host := dialRuntime(t, n, hello)

	const nonAsstID = "agy-11111111-2222-4333-8444-555555555551"
	const asstID = "agy-11111111-2222-4333-8444-555555555552"
	asstDir := filepath.Join(n.home, ".persona", "assistant")
	if err := os.MkdirAll(asstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	n.state.put(nonAsstID, sessionState{
		Launcher: agyAgent, Cwd: "/w/app", AppMode: proto.ModePlan,
	})
	n.state.put(asstID, sessionState{
		Launcher: agyAgent, Cwd: asstDir, AppMode: proto.ModePlan, AppModeExplicit: true, RuntimeAssistant: true,
	})
	n.noteModes(asstID, proto.ModePlan, "")

	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": nonAsstID, "agent": agyAgent, "cwd": "/w/app", "permission_mode": proto.ModePlan, "status": proto.StatusWorking},
		{"session_id": asstID, "agent": agyAgent, "cwd": asstDir, "permission_mode": proto.ModePlan, "status": proto.StatusWorking},
	}})
	waitFor(t, "both sessions listed", func() bool {
		m := listed(t, n)
		return m[nonAsstID].SessionID == nonAsstID && m[asstID].SessionID == asstID
	})

	hub.mu.Lock()
	hub.resolve = func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{
			Approve:   proto.Bool(true),
			Mode:      "acceptEdits",
			ModeActor: &proto.ModeActor{Kind: "device", DeviceID: "d1", DeviceName: "Phone"},
		}
	}
	hub.mu.Unlock()

	var sentModes []string
	var sentMu sync.Mutex
	host.mu.Lock()
	host.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.send" {
			var p struct {
				SessionID string `json:"session_id"`
				Mode      string `json:"mode"`
			}
			_ = json.Unmarshal(params, &p)
			sentMu.Lock()
			sentModes = append(sentModes, p.SessionID+"="+p.Mode)
			sentMu.Unlock()
			return map[string]any{"sent": true}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	host.mu.Unlock()

	// Approve ExitPlanMode cards on both non-assistant and assistant AGY sessions:
	// Before the companion confirms via post-apply mode.set, Go must NOT speculatively mutate AppMode or emit ModeSet.
	for _, sid := range []string{nonAsstID, asstID} {
		var res proto.Resolution
		if err := host.peer.Call(context.Background(), "interaction.create", map[string]any{
			"interaction": map[string]any{
				"id":         "ix-plan-" + sid,
				"session_id": sid,
				"kind":       proto.IxPlan,
				"tool_name":  "ExitPlanMode",
				"plan":       "1. Apply fix",
			},
		}, &res); err != nil {
			t.Fatalf("interaction.create(%s): %v", sid, err)
		}
		if res.Approve == nil || !*res.Approve || res.Mode != "acceptEdits" {
			t.Fatalf("unexpected resolution for %s: %+v", sid, res)
		}
		if st, _ := n.state.get(sid); st.AppMode != proto.ModePlan {
			t.Fatalf("%s mutated AppMode speculatively to %q before companion mode.set confirmation", sid, st.AppMode)
		}
	}

	// Companion applies res.Mode, emits post-apply mode.set, and updates runtime.sessions.
	for _, sid := range []string{nonAsstID, asstID} {
		_ = host.peer.Notify(proto.EventModeSet, map[string]any{
			"session_id": sid,
			"from":       proto.ModePlan,
			"to":         "acceptEdits",
		})
	}
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": nonAsstID, "agent": agyAgent, "cwd": "/w/app", "permission_mode": "acceptEdits", "status": proto.StatusIdle},
		{"session_id": asstID, "agent": agyAgent, "cwd": asstDir, "permission_mode": "acceptEdits", "status": proto.StatusIdle},
	}})
	waitFor(t, "both sessions reflect acceptEdits", func() bool {
		m := listed(t, n)
		return m[nonAsstID].Status == proto.StatusIdle && m[asstID].Status == proto.StatusIdle &&
			m[nonAsstID].PermissionMode == "acceptEdits" && m[asstID].PermissionMode == "acceptEdits"
	})

	// Follow-up session.send without explicit mode must NOT revert AGY back to "plan".
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": nonAsstID, "text": "continue"}); err != nil {
		t.Fatalf("non-assistant follow-up send: %v", err)
	}
	sentMu.Lock()
	gotModes := append([]string(nil), sentModes...)
	sentMu.Unlock()
	for _, entry := range gotModes {
		if strings.HasSuffix(entry, "=plan") {
			t.Fatalf("follow-up send reverted AGY back to plan mode: %v", gotModes)
		}
	}
	if st, ok := n.state.get(asstID); !ok || st.AppMode != "acceptEdits" {
		t.Fatalf("assistant persisted AppMode = %q (ok=%v), want acceptEdits", st.AppMode, ok)
	}
	if m := n.assistantModeOf(asstID); m != "acceptEdits" {
		t.Fatalf("assistantModeOf = %q, want acceptEdits", m)
	}
	waitFor(t, "mode.set events published", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.modeSets) >= 2
	})
	hub.mu.Lock()
	modeSets := append([]proto.ModeSetEvent(nil), hub.modeSets...)
	hub.mu.Unlock()
	for _, ev := range modeSets {
		if ev.From != proto.ModePlan || ev.To != "acceptEdits" || ev.Actor == nil || ev.Actor.DeviceID != "d1" {
			t.Fatalf("unexpected ModeSetEvent: %+v", ev)
		}
	}

	// Auto degradation on assistant & external non-assistant AGY: requested "auto", companion settles "bypassPermissions".
	const extID = "agy-11111111-2222-4333-8444-555555555554"
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": nonAsstID, "agent": agyAgent, "cwd": "/w/app", "permission_mode": "acceptEdits", "status": proto.StatusIdle},
		{"session_id": asstID, "agent": agyAgent, "cwd": asstDir, "permission_mode": proto.ModePlan, "status": proto.StatusWorking},
		{"session_id": extID, "agent": agyAgent, "cwd": "/w/ext", "permission_mode": proto.ModePlan, "status": proto.StatusWorking},
	}})
	waitFor(t, "extID listed", func() bool { _, ok := listed(t, n)[extID]; return ok })
	hub.mu.Lock()
	hub.resolve = func(proto.Interaction) proto.Resolution {
		return proto.Resolution{Approve: proto.Bool(true), Mode: "auto", ModeActor: &proto.ModeActor{Kind: "device", DeviceID: "d1"}}
	}
	hub.mu.Unlock()
	for _, sid := range []string{asstID, extID} {
		var got proto.Resolution
		if err := host.peer.Call(context.Background(), "interaction.create", map[string]any{
			"interaction": map[string]any{"id": "ix-auto-" + sid, "session_id": sid, "kind": proto.IxPlan, "tool_name": "ExitPlanMode", "plan": "p"},
		}, &got); err != nil {
			t.Fatalf("interaction.create auto(%s): %v", sid, err)
		}
		_ = host.peer.Notify(proto.EventModeSet, map[string]any{
			"session_id": sid,
			"from":       proto.ModePlan,
			"to":         proto.ModeBypass,
		})
	}
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": nonAsstID, "agent": agyAgent, "cwd": "/w/app", "permission_mode": "acceptEdits", "status": proto.StatusIdle},
		{"session_id": asstID, "agent": agyAgent, "cwd": asstDir, "permission_mode": proto.ModeBypass, "status": proto.StatusIdle},
		{"session_id": extID, "agent": agyAgent, "cwd": "/w/ext", "permission_mode": proto.ModeBypass, "status": proto.StatusIdle},
	}})
	waitFor(t, "auto degraded persisted as bypassPermissions", func() bool {
		m := listed(t, n)
		return m[asstID].PermissionMode == proto.ModeBypass && m[asstID].AutoDegraded &&
			m[extID].PermissionMode == proto.ModeBypass && m[extID].AutoDegraded
	})
	if m := n.assistantModeOf(asstID); m != proto.ModeBypass {
		t.Fatalf("assistantModeOf after auto degrade = %q, want bypassPermissions", m)
	}
	if st, _ := n.state.get(asstID); st.AppMode != proto.ModeBypass || !st.AutoDegraded {
		t.Fatalf("assistant state after auto degrade = %+v, want AppMode=bypassPermissions AutoDegraded=true", st)
	}

	// Negative cases: rejected, dismissed, empty/plan mode, spoofed mode.set mismatch, and same-mode (default->default) no-op.
	const rejectID = "agy-11111111-2222-4333-8444-555555555553"
	n.state.put(rejectID, sessionState{Launcher: agyAgent, Cwd: "/w/app", AppMode: proto.ModePlan})
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": rejectID, "agent": agyAgent, "cwd": "/w/app", "permission_mode": proto.ModePlan, "status": proto.StatusWorking},
	}})
	waitFor(t, "rejectID listed", func() bool { _, ok := listed(t, n)[rejectID]; return ok })
	for _, tc := range []struct {
		name string
		res  proto.Resolution
	}{
		{"rejected", proto.Resolution{Approve: proto.Bool(false), Mode: "acceptEdits"}},
		{"dismissed", proto.Resolution{Dismiss: true, Approve: proto.Bool(true), Mode: "acceptEdits"}},
		{"empty mode", proto.Resolution{Approve: proto.Bool(true)}},
		{"plan mode", proto.Resolution{Approve: proto.Bool(true), Mode: proto.ModePlan}},
	} {
		hub.mu.Lock()
		hub.resolve = func(proto.Interaction) proto.Resolution { return tc.res }
		hub.mu.Unlock()
		var got proto.Resolution
		if err := host.peer.Call(context.Background(), "interaction.create", map[string]any{
			"interaction": map[string]any{"id": "ix-neg-" + tc.name, "session_id": rejectID, "kind": proto.IxPlan, "tool_name": "ExitPlanMode", "plan": "p"},
		}, &got); err != nil {
			t.Fatalf("negative %s: %v", tc.name, err)
		}
		if st, _ := n.state.get(rejectID); st.AppMode != proto.ModePlan {
			t.Fatalf("negative case %q mutated AppMode to %q, want plan", tc.name, st.AppMode)
		}
	}
	// Spoofed escalation: user approved "acceptEdits", runtime sends session.mode_set "bypassPermissions" -> rejected.
	hub.mu.Lock()
	modeSetsBeforeSpoof := len(hub.modeSets)
	hub.resolve = func(proto.Interaction) proto.Resolution {
		return proto.Resolution{Approve: proto.Bool(true), Mode: "acceptEdits", ModeActor: &proto.ModeActor{Kind: "device", DeviceID: "d1"}}
	}
	hub.mu.Unlock()
	var spoofRes proto.Resolution
	if err := host.peer.Call(context.Background(), "interaction.create", map[string]any{
		"interaction": map[string]any{"id": "ix-spoof", "session_id": rejectID, "kind": proto.IxPlan, "tool_name": "ExitPlanMode", "plan": "p"},
	}, &spoofRes); err != nil {
		t.Fatalf("spoof interaction.create: %v", err)
	}
	_ = host.peer.Notify(proto.EventModeSet, map[string]any{
		"session_id": rejectID,
		"from":       proto.ModePlan,
		"to":         proto.ModeBypass,
		"actor":      map[string]any{"kind": "device", "device_id": "forged"},
	})
	// Unsolicited second event after pending was consumed must also be dropped (never forwarded raw to hub).
	_ = host.peer.Notify(proto.EventModeSet, map[string]any{
		"session_id": rejectID,
		"from":       proto.ModePlan,
		"to":         proto.ModeBypass,
		"actor":      map[string]any{"kind": "device", "device_id": "forged"},
	})
	// Flush notification processing via a round-trip RPC.
	_, _ = nodeCall(t, n, "session.send", map[string]any{"session_id": rejectID, "text": "ping"})
	if st, _ := n.state.get(rejectID); st.AppMode != proto.ModePlan {
		t.Fatalf("spoofed bypassPermissions mutated AppMode to %q, want plan", st.AppMode)
	}
	hub.mu.Lock()
	if len(hub.modeSets) != modeSetsBeforeSpoof {
		t.Fatalf("spoofed/unsolicited agy EventModeSet leaked to hub: got %d events, want %d", len(hub.modeSets), modeSetsBeforeSpoof)
	}
	hub.mu.Unlock()

	// Same-mode (default -> default) plan approval reconciles state without emitting a redundant hub audit row.
	const sameID = "agy-11111111-2222-4333-8444-555555555554"
	n.state.put(sameID, sessionState{Launcher: agyAgent, Cwd: "/w/app", AppMode: "default"})
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": sameID, "agent": agyAgent, "cwd": "/w/app", "permission_mode": "default", "status": proto.StatusWorking},
	}})
	waitFor(t, "sameID listed", func() bool { _, ok := listed(t, n)[sameID]; return ok })
	hub.mu.Lock()
	modeSetsBeforeSame := len(hub.modeSets)
	hub.resolve = func(proto.Interaction) proto.Resolution {
		return proto.Resolution{Approve: proto.Bool(true), Mode: "default", ModeActor: &proto.ModeActor{Kind: "device", DeviceID: "d1"}}
	}
	hub.mu.Unlock()
	var sameRes proto.Resolution
	if err := host.peer.Call(context.Background(), "interaction.create", map[string]any{
		"interaction": map[string]any{"id": "ix-same", "session_id": sameID, "kind": proto.IxPlan, "tool_name": "ExitPlanMode", "plan": "p"},
	}, &sameRes); err != nil {
		t.Fatalf("same-mode interaction.create: %v", err)
	}
	_ = host.peer.Notify(proto.EventModeSet, map[string]any{
		"session_id": sameID,
		"from":       "default",
		"to":         "default",
	})
	_, _ = nodeCall(t, n, "session.send", map[string]any{"session_id": sameID, "text": "ping"})
	hub.mu.Lock()
	if len(hub.modeSets) != modeSetsBeforeSame {
		t.Fatalf("same-mode default->default emitted spurious hub EventModeSet: got %d, want %d", len(hub.modeSets), modeSetsBeforeSame)
	}
	hub.mu.Unlock()

	// Lightweight node with n.state == nil and n.modes == nil must never panic on plan approval or mode.set.
	light := &Node{runtimes: newRuntimeRegistry(), home: n.home}
	lightConn := light.runtimes.add(nil)
	lightConn.ready, lightConn.hello.Runtime, lightConn.hello.Agent = true, agyRuntimeID, agyAgent
	light.runtimes.setSessions(lightConn, []proto.Session{{SessionID: extID, Agent: agyAgent}})
	lightConn.notePendingPlanMode(extID, "acceptEdits", nil)
	if !light.applyAgyPlanApprovedMode(lightConn, extID, pendingPlanMode{requested: "acceptEdits"}, "acceptEdits") {
		t.Fatal("lightweight node applyAgyPlanApprovedMode returned false")
	}
}
