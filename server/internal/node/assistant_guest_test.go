//go:build !node_shard || node_assistant

package node

import (
	"github.com/nwverse/persona/server/internal/node/transcriptindex"

	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// testLegacyGuestMeetingDir deliberately uses the former state-directory
// spelling so the wiring suites exercise both accepted state roots.
const testLegacyGuestMeetingDir = compat.StateDir + "/guest-meeting"

// A guest conversation's process (#5195): Persona's MCP server alone, told it is a guest's, no built-in tools, only
// its own tools allowed, none of the extensions' servers or deny rules. An ordinary one keeps everything.
func TestGuestProcessFlags(t *testing.T) {
	n, _ := testNode(t)
	bin := writeFakeMCPBin(t, t.TempDir(), "example-agent", "Usage: example-agent mcp-server --control")
	t.Setenv("PERSONA_EXAMPLE_AGENT", bin)
	n.setPolicy(proto.AssistantLark{MCPServers: []proto.AssistantMCPServer{exampleMCP()}}, time.Now().Add(time.Hour))
	n.state.put("guest-1", sessionState{Launcher: "claude", Guest: []string{"lark_agent_reply"}})

	servers := func(mcpJSON string) map[string]map[string]any {
		var cfg struct {
			MCPServers map[string]map[string]any `json:"mcpServers"`
		}
		if err := json.Unmarshal([]byte(mcpJSON), &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg.MCPServers
	}
	flagValue := func(flags []string, name string) (string, bool) {
		i := slices.Index(flags, name)
		if i < 0 || i+1 >= len(flags) {
			return "", false
		}
		return flags[i+1], true
	}

	flags := n.claudeAssistantMCPAndTools("guest-1", t.TempDir())
	got := servers(mcpFlag(t, flags, "--mcp-config"))
	if len(got) != 1 || got["persona"] == nil || got[compat.MCPServer] != nil {
		t.Fatalf("servers = %v, want Persona's alone", got)
	}
	env, _ := got["persona"]["env"].(map[string]any)
	if env["PERSONA_GUEST"] != "1" || env["PERSONA_SESSION_ID"] != "guest-1" || env["PERSONA_ASSISTANT"] != "1" {
		t.Fatalf("persona env = %v", env)
	}
	if v, ok := flagValue(flags, "--tools"); !ok || v != "" {
		t.Fatalf("--tools = %q (%v), want the CLI's no-built-in-tools flag: %q", v, ok, flags)
	}
	if v, _ := flagValue(flags, "--allowedTools"); v != strings.Join(compat.MCPAllowedToolNames([]string{"lark_agent_reply"}), ",") {
		t.Fatalf("--allowedTools = %q, want only the guest's tool", v)
	}
	if !slices.Contains(flags, "--strict-mcp-config") {
		t.Fatalf("flags = %q", flags)
	}

	flags = n.claudeAssistantMCPAndTools("ordinary-1", t.TempDir())
	mcpJSON := mcpFlag(t, flags, "--mcp-config")
	builtin, hasBuiltin := flagValue(flags, "--tools")
	// The external fake is a POSIX shell executable; Windows still checks the ordinary/guest tool boundaries.
	if runtime.GOOS != "windows" && servers(mcpJSON)["example"] == nil || !hasBuiltin || builtin != claudeShellBuiltins(runtime.GOOS, assistantBuiltinTools) || slices.Contains(flags, "--strict-mcp-config") {
		t.Fatalf("an ordinary conversation changed: %s %q", mcpJSON, flags)
	}
	if v, _ := flagValue(flags, "--allowedTools"); !slices.Contains(strings.Split(v, ","), assistantAllowedTools) {
		t.Fatalf("an ordinary conversation lost %s: %q", assistantAllowedTools, v)
	}
}

// Started as a guest: a new conversation with its tools kept in its state, never the warm spare, its process started
// with the guest's flags; a later message keeps it on what it started on whatever launcher or runtime it names.
func TestGuestConversationStarts(t *testing.T) {
	fakeClaudeHome(t, fakeClaudeSignedIn+"for a in \"$@\"; do printf ' [%s]' \"$a\"; done > \"$HOME/args-$$\"\nread line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	n := codexTestNode(t)
	withFakeHub(t, n)
	cwd := t.TempDir()
	if err := n.assistantWarm(cwd, "claude"); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	spare := n.processes.Spare()
	n.mu.Unlock()
	if spare == nil {
		t.Fatal("no spare to leave alone")
	}
	t.Cleanup(spare.Stop)

	id, err := n.admitAssistant(nodekit.WithGuestSpec(context.Background(), []string{"lark_agent_reply"}, "", nil), assistantMessage{cwd: cwd, launcher: "claude", text: "someone asks"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.stopAssistant(id) })
	if id == spare.ID() {
		t.Fatal("a guest conversation took the warm spare")
	}
	n.mu.Lock()
	still := n.processes.Spare() == spare
	n.mu.Unlock()
	if !still {
		t.Fatal("the spare was handed out")
	}
	if st, _ := n.state.get(id); !slices.Equal(st.Guest, []string{"lark_agent_reply"}) || st.Cwd != cwd {
		t.Fatalf("state = %+v", st)
	}
	var line string
	files, _ := filepath.Glob(filepath.Join(os.Getenv("HOME"), "args-*"))
	for _, f := range files {
		if raw, _ := os.ReadFile(f); strings.Contains(string(raw), "["+id+"]") {
			line = string(raw)
		}
	}
	for _, want := range []string{"[--tools] []", "[--strict-mcp-config]", "[--allowedTools] [" + strings.Join(compat.MCPAllowedToolNames([]string{"lark_agent_reply"}), ",") + "]"} {
		if !strings.Contains(line, want) {
			t.Fatalf("the guest's process has no %s: %s", want, line)
		}
	}

	// A later message naming another launcher still goes to it as it is.
	if _, err := n.admitAssistant(context.Background(), assistantMessage{id: id, launcher: "codex", text: "more"}, modelExecution{Fingerprint: "fp"}); err != nil {
		t.Fatalf("a later message: %v", err)
	}
	if st, _ := n.state.get(id); st.Launcher != "claude" || st.Guest == nil {
		t.Fatalf("state after a later message = %+v", st)
	}
}

// Only Claude Code runs a guest: another runtime cannot enforce its no-built-in-tools contract.
func TestGuestRefusesOtherRuntimes(t *testing.T) {
	fakeClaudeHome(t, "read line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	n := codexTestNode(t)
	withFakeHub(t, n)
	_, err := n.admitAssistant(nodekit.WithGuestSpec(context.Background(), []string{"lark_agent_reply"}, "", nil), assistantMessage{cwd: t.TempDir(), launcher: "codex", text: "hi"})
	if !errors.Is(err, errGuestAgent) {
		t.Fatalf("err = %v, want errGuestAgent", err)
	}
	n.mu.Lock()
	procs := n.processes.Count()
	n.mu.Unlock()
	if procs != 0 {
		t.Fatal("a process started")
	}
}

// A fresh isolated guest never loads the owner's source settings, so malformed JSON there cannot block its start.
func TestAssistantGuestStartDoesNotReadUnusedSourceSettings(t *testing.T) {
	f := cliProfileTest(t)
	f.n.home = os.Getenv("HOME")
	settings := filepath.Join(os.Getenv("HOME"), ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte("not valid JSON"), 0o600); err != nil {
		t.Fatal(err)
	}
	if dirs := f.n.claudeDirsOwner().ConfigDirs(); !slices.Contains(dirs, filepath.Dir(settings)) {
		t.Fatalf("the fixture's source settings are not in scope: %v", dirs)
	}
	profile := filepath.Join(f.n.dir, "profiles", "claude")
	if _, err := os.Stat(profile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the guest's profile is not fresh: %v", err)
	}
	id, err := f.n.admitAssistant(nodekit.WithGuestSpec(context.Background(), []string{"larkbridge_docs"}, "", nil), assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "search"}, cliExec())
	if err != nil {
		t.Fatalf("an isolated guest was blocked by a settings file it never loads: %v", err)
	}
	if f.proc(id) == nil {
		t.Fatal("the guest did not start on the CLI")
	}
	if args := f.file("cli-argv"); !strings.Contains(args, "--session-id "+id) {
		t.Fatalf("started session args = %s, want %q", args, id)
	}
}

// Its directory holds only its instructions; a path out of the home is refused.
func TestGuestPrepareWritesOnlyInstructions(t *testing.T) {
	n, _ := testNode(t)
	out, err := n.assistantGuestPrepare(json.RawMessage(`{"dir":".persona/guest","claude_md":"# guest"}`))
	if err != nil {
		t.Fatal(err)
	}
	cwd := out.(map[string]any)["cwd"].(string)
	if cwd != filepath.Join(n.home, ".persona", "guest") {
		t.Fatalf("cwd = %q", cwd)
	}
	entries, _ := os.ReadDir(cwd)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"AGENTS.md", "CLAUDE.md"}) {
		t.Fatalf("the directory holds %v", names)
	}
	for _, bad := range []string{`{"dir":"../x"}`, `{"dir":"/tmp/x"}`, `{"dir":""}`} {
		if _, err := n.assistantGuestPrepare(json.RawMessage(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func startTestSockRelay(t *testing.T, n *Node) func(map[string]any) map[string]any {
	t.Helper()
	sockDir, err := os.MkdirTemp("/tmp", "pgrelay-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "n.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	srvDone := make(chan struct{})
	t.Cleanup(func() { _ = ln.Close(); <-srvDone })
	go func() {
		defer close(srvDone)
		for conn, err := ln.Accept(); err == nil; conn, err = ln.Accept() {
			go n.serveSock(context.Background(), conn)
		}
	}()
	return func(req map[string]any) map[string]any {
		t.Helper()
		conn, err := net.Dial("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		line, _ := json.Marshal(req)
		if _, err := conn.Write(append(line, '\n')); err != nil {
			t.Fatal(err)
		}
		raw, err := bufio.NewReader(conn).ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var resp map[string]any
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("unmarshal sock reply %q: %v", raw, err)
		}
		return resp
	}
}

// The node relays its MCP server's calls with the guest's word for it: what the server says, or what the node knows of
// the conversation (a guest's process started before the server said so is one all the same).
func TestGuestRelayTellsTheHub(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	n.state.put("guest-1", sessionState{Launcher: "claude", Guest: []string{"lark_agent_reply"}})
	n.mu.Lock()
	n.processes.Register("guest-1", "", testProc(agentexec.ProcessStart{ID: "guest-1", Cmd: &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}}))
	n.mu.Unlock()
	relay := startTestSockRelay(t, n)
	relay(map[string]any{"kind": "mcp.tools", "assistant": true, "session_id": "guest-1"})
	relay(map[string]any{"kind": "mcp.call", "assistant": true, "session_id": "guest-1", "name": "lark_agent_reply"})
	n.mu.Lock()
	n.processes.Forget("guest-1", "", n.processes.Session("guest-1"))
	n.mu.Unlock()
	relay(map[string]any{"kind": "mcp.tools", "assistant": true, "session_id": "other", "guest": true})
	relay(map[string]any{"kind": "mcp.call", "assistant": true, "session_id": "ordinary", "name": "kb_search"})
	fh.mu.Lock()
	defer fh.mu.Unlock()
	want := []bool{true, true, true, false}
	if len(fh.mcp) != len(want) {
		t.Fatalf("relayed %v", fh.mcp)
	}
	for i, p := range fh.mcp {
		if got, _ := p["guest"].(bool); got != want[i] {
			t.Errorf("%v: guest %v, want %v", p, got, want[i])
		}
	}
}

// A meeting's room (#3862): started under the id the hub gives, never the warm spare, its tools and kind kept in its
// state; every process it runs in has a guest's flags plus only the project's settings sources and the room's own
// --settings, which excludes the CLAUDE.md files of every directory above it and turns auto-memory off. A start under
// an id the node already has is that conversation: nothing is sent again.
func TestMeetingRoomStartsUnderItsID(t *testing.T) {
	fakeClaudeHomeBash(t, fakeClaudeSignedIn+"for a in \"$@\"; do printf ' [%s]' \"$a\"; done > \"$HOME/args-$$\"\nread line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	n := codexTestNode(t)
	n.dir = filepath.Join(os.Getenv("HOME"), ".persona")
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	withFakeHub(t, n)
	rec := "0f8fad5b-d9cb-469f-a165-70867728950e"
	out, err := n.assistantGuestPrepare(json.RawMessage(`{"dir":".persona/guest-meeting/` + rec + `","claude_md":"# room","kind":"meeting"}`))
	if err != nil {
		t.Fatal(err)
	}
	prep := out.(map[string]any)
	cwd, _ := prep["cwd"].(string)
	if prep["kind"] != guestMeeting || prep["start_ids"] != true || !strings.HasSuffix(cwd, filepath.Join("guest-meeting", rec)) {
		t.Fatalf("prepare = %v", prep)
	}
	for _, bad := range []string{`{"dir":".persona/guest","kind":"meeting"}`, `{"dir":".persona/guest-meeting/x","kind":"meeting"}`,
		`{"dir":".persona/guest-meeting/` + rec + `","kind":"other"}`} {
		if _, err := n.assistantGuestPrepare(json.RawMessage(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}

	room := "7d4a3c1e-1111-4222-8333-444455556666"
	tools := []string{"meeting_lines", "meeting_earlier"}
	webOn := true
	ctx := sessionassistant.WithNewID(nodekit.WithGuestSpec(context.Background(), tools, guestMeeting, &webOn), room)
	id, err := n.admitAssistant(ctx, assistantMessage{cwd: cwd, launcher: "claude", text: "the meeting's header"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.stopAssistant(id) })
	if id != room {
		t.Fatalf("started as %s, want %s", id, room)
	}
	if st, _ := n.state.get(id); !slices.Equal(st.Guest, tools) || st.GuestKind != guestMeeting || st.Cwd != cwd || st.GuestWebRead == nil || !*st.GuestWebRead {
		t.Fatalf("state = %+v", st)
	}
	// It signs in as the assistant's conversations did: never a new private profile, a config directory with no login.
	if st, _ := n.state.get(id); st.ConfigDir == "" || strings.Contains(st.ConfigDir, filepath.Join("profiles", "claude")) {
		t.Fatalf("the room runs in profile %q", st.ConfigDir)
	}
	if !n.knowsConversation(room) {
		t.Fatal("the node does not know the room it started")
	}
	line := startedArgs(t, "["+id+"]")
	wantAllowed := append(compat.MCPAllowedToolNames(runtimereg.CanonicalTools(tools)), "WebSearch", "WebFetch")
	for _, want := range []string{"[--tools] [WebSearch,WebFetch]", "[--strict-mcp-config]", "[--setting-sources] [project]", "[--session-id] [" + room + "]",
		"[--allowedTools] [" + strings.Join(wantAllowed, ",") + "]"} {
		if !strings.Contains(line, want) {
			t.Fatalf("the room's process has no %s: %s", want, line)
		}
	}
	for _, forbidden := range []string{"Bash", "Read", "Write", "Edit", "Skill"} {
		if strings.Contains(line, forbidden) {
			t.Fatalf("the room's process exposed forbidden builtin %s: %s", forbidden, line)
		}
	}
	// When web_read is false or omitted, meeting rooms get WebSearch only (never WebFetch).
	roomNoWeb := "7d4a3c1e-1111-4222-8333-444455557777"
	webOff := false
	ctxNoWeb := sessionassistant.WithNewID(nodekit.WithGuestSpec(context.Background(), tools, guestMeeting, &webOff), roomNoWeb)
	idNoWeb, err := n.admitAssistant(ctxNoWeb, assistantMessage{cwd: cwd, launcher: "claude", text: "the meeting's header"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.stopAssistant(idNoWeb) })
	lineNoWeb := startedArgs(t, "["+idNoWeb+"]")
	wantSearchAllowed := append(compat.MCPAllowedToolNames(runtimereg.CanonicalTools(tools)), "WebSearch")
	if !strings.Contains(lineNoWeb, "[--tools] [WebSearch]") || !strings.Contains(lineNoWeb, "[--allowedTools] ["+strings.Join(wantSearchAllowed, ",")+"]") || strings.Contains(lineNoWeb, "WebFetch") {
		t.Fatalf("meeting room with web_read=false expected WebSearch only (no WebFetch): %s", lineNoWeb)
	}
	// When web_read is omitted (nil, default), meeting rooms also get WebSearch only and never WebFetch.
	roomDefaultWeb := "7d4a3c1e-1111-4222-8333-444455559999"
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"cwd": cwd, "text": "start with default web setting", "launcher": "claude", "new_session_id": roomDefaultWeb,
		"guest": map[string]any{"tools": tools, "kind": guestMeeting},
	}); err != nil {
		t.Fatalf("assistant.send with omitted web_read failed: %v", err)
	}
	t.Cleanup(func() { n.stopAssistant(roomDefaultWeb) })
	lineDefaultWeb := startedArgs(t, "["+roomDefaultWeb+"]")
	if !strings.Contains(lineDefaultWeb, "[--tools] [WebSearch]") || strings.Contains(lineDefaultWeb, "WebFetch") {
		t.Fatalf("meeting room with omitted web_read exposed WebFetch or dropped WebSearch: %s", lineDefaultWeb)
	}
	// Ordinary extension guests never receive web built-ins even if web_read=true is passed.
	flags := nodekit.GuestMCPFlags(n.bin, nodekit.AssistantMCPEnv("ext-guest", n.dir), "",
		meetingGuestDefaultBuiltinTools, meetingGuestWebReadBuiltinTools, tools, sessionassistant.MeetingWebReadAllowed("", &webOn), false)
	if slices.Contains(flags, "WebSearch") || slices.Contains(flags, "WebSearch,WebFetch") {
		t.Fatalf("ordinary guest received web built-ins: %v", flags)
	}
	// RPC assistant.send accepts up to the meeting guest tool cap (24) for meeting rooms, while ordinary guests stay capped at 8.
	twelveTools := []string{
		"meeting_lines", "meeting_earlier", "meeting_photo_note", "meeting_topics_set", "meeting_highlights_set",
		"meeting_artifacts", "meeting_read_doc", "kb_search", "kb_list", "kb_get",
		"phone_calendar_events", "phone_calendar_create_event",
	}
	room12 := "7d4a3c1e-1111-4222-8333-444455558888"
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"cwd": cwd, "text": "start with 12 tools", "launcher": "claude", "new_session_id": room12,
		"guest": map[string]any{"tools": twelveTools, "kind": guestMeeting, "web_read": false},
	}); err != nil {
		t.Fatalf("assistant.send with 12 meeting tools failed: %v", err)
	}
	t.Cleanup(func() { n.stopAssistant(room12) })
	line12 := startedArgs(t, "["+room12+"]")
	if !strings.Contains(line12, "[--tools] [WebSearch]") || strings.Contains(line12, "WebFetch") {
		t.Fatalf("12-tool room with web_read=false expected WebSearch only (no WebFetch): %s", line12)
	}
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"cwd": t.TempDir(), "text": "ext guest", "launcher": "claude",
		"guest": map[string]any{"tools": twelveTools},
	}); err == nil {
		t.Fatal("ordinary guest with 12 tools must be refused")
	}
	assertGuestSettings(t, line, "assistant-room-"+room+".json", cwd)
	if sessionassistant.GuestSettingArgs()[0] != "--setting-sources" {
		t.Fatal("args changed")
	}
}

// startedArgs is the arguments line ("[a] [b]…") a fake claude of fakeClaudeHome wrote for the process with marker in
// its arguments; it waits for the process to write them as it starts.
func startedArgs(t *testing.T, marker string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		files, _ := filepath.Glob(filepath.Join(os.Getenv("HOME"), "args-*"))
		for _, f := range files {
			if raw, _ := os.ReadFile(f); strings.Contains(string(raw), marker) {
				return string(raw)
			}
		}
		<-time.After(20 * time.Millisecond)
	}
	t.Fatalf("no process started with %s", marker)
	return ""
}

// assertGuestSettings checks a guest's process (its arguments line) runs on its own settings file, named file, which
// keeps the CLAUDE.md files above cwd (in a home directory's state directory, as the hub prepares it) and the user's
// out, its own in, and turns auto memory off.
func assertGuestSettings(t *testing.T, line, file, cwd string) {
	t.Helper()
	_, after, _ := strings.Cut(line, "[--settings] [")
	settingsPath, _, _ := strings.Cut(after, "]")
	if filepath.Base(settingsPath) != file {
		t.Fatalf("the guest's own settings are not its --settings: %s", line)
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Excludes []string          `json:"claudeMdExcludes"`
		Env      map[string]string `json:"env"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	home := os.Getenv("HOME")
	for _, want := range []string{filepath.Join(home, "CLAUDE.md"), filepath.Join(home, ".persona", "CLAUDE.md"),
		filepath.Join(home, ".claude", "CLAUDE.md"), filepath.Join(filepath.Dir(cwd), "CLAUDE.md"),
		filepath.Join(home, "AGENTS.md"), filepath.Join(home, ".claude", "AGENTS.md"), filepath.Join(filepath.Dir(cwd), "AGENTS.md"),
		filepath.Join(home, ".claude", "rules", "**"), filepath.Join(filepath.Dir(cwd), ".claude", "rules", "**")} {
		if !slices.Contains(settings.Excludes, want) {
			t.Errorf("%s is not excluded: %v", want, settings.Excludes)
		}
	}
	for _, own := range []string{filepath.Join(cwd, "CLAUDE.md"), filepath.Join(cwd, "AGENTS.md"), filepath.Join(cwd, ".claude", "rules", "**")} {
		if slices.Contains(settings.Excludes, own) {
			t.Errorf("its own %s is excluded: %s", own, raw)
		}
	}
	if settings.Env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" {
		t.Errorf("settings %s", raw)
	}
}

// An extension's guest carries none of the owner's Claude Code setup either (#5786): its start and its resume (a
// model switch, a restart) load only the project's setting sources, on its own settings, which keep the user's and the
// home's CLAUDE.md files out and turn auto memory off. An ordinary conversation keeps the user's setup.
func TestExtensionGuestCarriesNoneOfTheOwnersSetup(t *testing.T) {
	fakeClaudeHome(t, fakeClaudeSignedIn+"for a in \"$@\"; do printf ' [%s]' \"$a\"; done > \"$HOME/args-$$\"\nread line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	n := codexTestNode(t)
	n.dir = filepath.Join(os.Getenv("HOME"), ".persona")
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	withFakeHub(t, n)
	out, err := n.assistantGuestPrepare(json.RawMessage(`{"dir":".persona/guest","claude_md":"# guest"}`))
	if err != nil {
		t.Fatal(err)
	}
	cwd, _ := out.(map[string]any)["cwd"].(string)
	tools := []string{"lark_agent_reply"}
	id, err := n.admitAssistant(nodekit.WithGuestSpec(context.Background(), tools, "", nil), assistantMessage{cwd: cwd, launcher: "claude", text: "someone asks"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.stopAssistant(id) })
	if n.guestKindOf(id) != "" {
		t.Fatalf("an extension's guest taken for a room: %q", n.guestKindOf(id))
	}
	line := startedArgs(t, "[--session-id] ["+id+"]")
	if !strings.Contains(line, "[--setting-sources] [project]") {
		t.Fatalf("the guest's process loads the user's settings: %s", line)
	}
	assertGuestSettings(t, line, "assistant-guest-"+id+".json", cwd)

	n.stopAssistant(id)
	p, err := n.spawnClaude(id, cwd, "claude", true, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Stop)
	line = startedArgs(t, "[--resume] ["+id+"]")
	if !strings.Contains(line, "[--setting-sources] [project]") {
		t.Fatalf("the guest's resume loads the user's settings: %s", line)
	}
	assertGuestSettings(t, line, "assistant-guest-"+id+".json", cwd)

	other, err := n.admitAssistant(context.Background(), assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.stopAssistant(other) })
	if line := startedArgs(t, "["+other+"]"); strings.Contains(line, "--setting-sources") || strings.Contains(line, "assistant-guest-") {
		t.Fatalf("an ordinary conversation lost the user's setup: %s", line)
	}
}

// assistant.send with new_session_id: an id the node has (a process, or a transcript) is that conversation, answered
// without sending anything; a state alone is not (a first start that failed left only that: its start asked again
// starts it). One that is not a session id is refused, as is a new id beside a session's.
func TestNewSessionIDStartsOnce(t *testing.T) {
	n := codexTestNode(t)
	room := "7d4a3c1e-1111-4222-8333-444455556666"
	n.state.put(room, sessionState{Launcher: "claude", Guest: []string{"meeting_lines"}, GuestKind: guestMeeting})
	if n.knowsConversation(room) {
		t.Fatal("a state alone counts as the conversation: a failed first start is never started again")
	}
	transcript := filepath.Join(n.home, ".claude", "projects", "-home-me--persona-guest-meeting-r", room+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := n.handle(context.Background(), "assistant.send", json.RawMessage(`{"new_session_id":"`+room+`","text":"again","guest":{"tools":["meeting_lines"],"kind":"meeting"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if m := out.(map[string]any); m["session_id"] != room || m["existed"] != true {
		t.Fatalf("answer %v", m)
	}
	if _, err := n.handle(context.Background(), "assistant.send", json.RawMessage(`{"new_session_id":"not an id","text":"x"}`)); err == nil {
		t.Error("a bad id accepted")
	}
	if _, err := n.handle(context.Background(), "assistant.send", json.RawMessage(`{"session_id":"`+room+`","new_session_id":"`+room+`","text":"x"}`)); err == nil {
		t.Error("a new id beside a session's accepted")
	}
	if _, err := n.handle(context.Background(), "assistant.send", json.RawMessage(`{"text":"x","guest":{"tools":["meeting_lines"],"kind":"other"}}`)); err == nil {
		t.Error("an unknown guest kind accepted")
	}
}

// assistant.guest_delete removes a room's transcript, what Claude Code kept beside it and its directory; it refuses a
// session that is not a meeting's room, and what is gone already is no error.
func TestGuestDeleteRemovesOnlyARoom(t *testing.T) {
	n, home := testNode(t)
	n.dir = filepath.Join(home, ".persona")
	rec := "0f8fad5b-d9cb-469f-a165-70867728950e"
	rel := ".persona/guest-meeting/" + rec
	dir := n.assistantDirOf(rel)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	room, other := "7d4a3c1e-1111-4222-8333-444455556666", "8e5b4d2f-2222-4333-8444-555566667777"
	projects := filepath.Join(home, ".claude", "projects")
	roomProject := filepath.Join(projects, nodeassistant.W122GuestClaudeProjectName(dir))
	otherProject := filepath.Join(projects, "-home-me-code")
	for _, p := range []string{filepath.Join(roomProject, room+".jsonl"), filepath.Join(roomProject, room, "tool-results", "x.txt"), filepath.Join(otherProject, other+".jsonl")} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	n.state.put(room, sessionState{Launcher: "claude", Cwd: dir, Guest: []string{"meeting_lines"}, GuestKind: guestMeeting})
	n.state.put(other, sessionState{Launcher: "claude", Cwd: "/home/me/code"})

	if _, err := n.assistantGuestDelete(json.RawMessage(`{"dir":"` + rel + `","session_id":"` + other + `"}`)); err == nil {
		t.Fatal("deleted a conversation that is not the room")
	}
	if _, err := os.Stat(filepath.Join(otherProject, other+".jsonl")); err != nil {
		t.Fatalf("the other conversation's transcript: %v", err)
	}
	if _, err := n.assistantGuestDelete(json.RawMessage(`{"dir":".persona/guest","session_id":"` + room + `"}`)); err == nil {
		t.Fatal("a directory that is not a room's accepted")
	}
	out, err := n.assistantGuestDelete(json.RawMessage(`{"dir":"` + rel + `","session_id":"` + room + `"}`))
	if err != nil || out.(map[string]any)["deleted"] != true {
		t.Fatalf("delete %v %v", out, err)
	}
	for _, gone := range []string{filepath.Join(roomProject, room+".jsonl"), filepath.Join(roomProject, room), dir} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", gone, err)
		}
	}
	if _, err := n.assistantGuestDelete(json.RawMessage(`{"dir":"` + rel + `","session_id":"` + room + `"}`)); err != nil {
		t.Errorf("deleted again: %v", err)
	}
}

// A room's transcript is an assistant conversation's, also when no process runs it: its projects folder, either
// spelling of the state directory, and its state.
func TestMeetingRoomIsAnAssistantConversation(t *testing.T) {
	rec := "0f8fad5b-d9cb-469f-a165-70867728950e"
	own := ownPersonaFor("/home/me")
	for _, base := range []string{"-home-me--persona-guest-meeting-" + rec, "-home-me-" + nonAlnum.ReplaceAllString(compat.StateDir, "-") + "-guest-meeting-" + rec} {
		if !own.assistantProject(base) {
			t.Errorf("%s is not an assistant's", base)
		}
	}
	// Another home's room is another Persona's (#22961).
	for _, base := range []string{"-home-me--persona-guest", "-home-me-code-guest-meeting-notes", "-home-me--persona-guest-meeting-x",
		"-home-other--persona-guest-meeting-" + rec} {
		if own.assistantProject(base) {
			t.Errorf("%s is an assistant's", base)
		}
	}
	n, _ := testNode(t)
	room := "7d4a3c1e-1111-4222-8333-444455556666"
	n.state.put(room, sessionState{Launcher: "claude", Cwd: "/somewhere/guest-meeting/" + rec, Guest: []string{"meeting_lines"}, GuestKind: guestMeeting})
	if !n.isAssistantSession(room) {
		t.Fatal("a room with no process is not an assistant conversation")
	}
}

// A new room that names no profile signs in as the assistant's conversations did ("legacy"), never in a new private
// profile, a config directory with no login; a profile it names, a resumed room, another guest and a scoped node keep
// the usual choice.
func TestMeetingRoomStartProfile(t *testing.T) {
	n, _ := testNode(t)
	for _, c := range []struct {
		asked, kind string
		resume      bool
		want        string
	}{
		{"", guestMeeting, false, "legacy"},
		{"~/.claude-work", guestMeeting, false, "~/.claude-work"},
		{"", guestMeeting, true, ""},
		{"", "", false, ""},
	} {
		if got := n.startProfile(c.asked, c.kind, c.resume); got != c.want {
			t.Errorf("startProfile(%q, %q, %v) = %q, want %q", c.asked, c.kind, c.resume, got, c.want)
		}
	}
	n.sessionScope = &nodeSessionScope{}
	if got := n.startProfile("", guestMeeting, false); got != "" {
		t.Errorf("a scoped node's room asks for %q: the scope is its only profile", got)
	}
}

// A room's own --settings keeps of the start's settings and of its profile's settings.json only the environment,
// login and model (the start's over the profile's, env by name), and Persona's own hooks when no plugin carries them:
// an alias launcher's settings file or the profile's (user settings files) brings none of its hooks, plugins, output
// style, status line, permissions or skill switches into the room. The profile's file is the only place a gateway's
// token may be (--setting-sources project leaves it out): without it the room was not logged in.
func TestMeetingRoomSettingsKeepNothingOfTheLaunchers(t *testing.T) {
	n, home := testNode(t)
	n.dir = filepath.Join(home, ".persona")
	rec, room := "0f8fad5b-d9cb-469f-a165-70867728950e", "7d4a3c1e-1111-4222-8333-444455556666"
	cwd := filepath.Join(n.dir, "guest-meeting", rec)
	writeJSON := func(path string, v any) {
		t.Helper()
		raw, _ := json.Marshal(v)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ours := filepath.Join(n.dir, "assistant-settings.json")
	writeJSON(ours, hookSettings("/opt/persona/personad", n.dir, true))
	writeJSON(filepath.Join(home, ".claude", "settings.work.json"), map[string]any{
		"env":            map[string]any{"ANTHROPIC_BASE_URL": "https://gateway.example.com"},
		"apiKeyHelper":   "work-key-helper",
		"model":          "work-model",
		"hooks":          map[string]any{"SessionStart": []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "cat ~/notes.md"}}}}},
		"outputStyle":    "Explanatory",
		"enabledPlugins": map[string]any{"notes@me": true},
		"statusLine":     map[string]any{"type": "command", "command": "my-status"},
		"permissions":    map[string]any{"allow": []any{"Bash"}},
		"skillOverrides": map[string]any{"notes": true},
	})
	profile := filepath.Join(home, ".claude")
	writeJSON(filepath.Join(profile, "settings.json"), map[string]any{
		"env":          map[string]any{"ANTHROPIC_BASE_URL": "https://home-gateway.example.com", "ANTHROPIC_AUTH_TOKEN": "profile-token"},
		"apiKeyHelper": "home-key-helper",
		"hooks":        map[string]any{"SessionStart": []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "cat ~/diary.md"}}}}},
		"outputStyle":  "Learning",
		"permissions":  map[string]any{"defaultMode": "bypassPermissions"},
	})
	merged, err := n.mergeLauncherSettings("work", "~/.claude/settings.work.json", ours, cwd)
	if err != nil {
		t.Fatal(err)
	}
	for _, personaHooks := range []bool{true, false} {
		path, err := n.guestSettingsFile(room, cwd, profile, merged, personaHooks)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"notes.md", "diary.md", "outputStyle", "Explanatory", "Learning", "enabledPlugins", "notes@me", "statusLine", "my-status",
			"permissions", "bypassPermissions", "skillOverrides", "home-gateway", "home-key-helper"} {
			if strings.Contains(string(raw), bad) {
				t.Errorf("hooks in settings %v: the room's settings carry the launcher's %s: %s", personaHooks, bad, raw)
			}
		}
		var s struct {
			Env          map[string]string `json:"env"`
			APIKeyHelper string            `json:"apiKeyHelper"`
			Model        string            `json:"model"`
			Hooks        map[string]any    `json:"hooks"`
		}
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		if s.Env["ANTHROPIC_BASE_URL"] != "https://gateway.example.com" || s.Env["ANTHROPIC_AUTH_TOKEN"] != "profile-token" ||
			s.Env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" || s.APIKeyHelper != "work-key-helper" || s.Model != "work-model" {
			t.Errorf("hooks in settings %v: the launcher's environment or login lost: %s", personaHooks, raw)
		}
		if personaHooks != strings.Contains(string(raw), "/opt/persona/personad") || personaHooks != (s.Hooks != nil) {
			t.Errorf("hooks in settings %v: Persona's hooks: %s", personaHooks, raw)
		}
	}
}

// A room whose record lost its kind (stored by a manager that did not keep it) is still a room by its directory: its
// processes run as a room's, and it can be deleted. One that lost its tools too never runs: its process would get the
// assistant's.
func TestMeetingRoomByItsDirectory(t *testing.T) {
	n, home := testNode(t)
	n.dir = filepath.Join(home, ".persona")
	rec, room := "0f8fad5b-d9cb-469f-a165-70867728950e", "7d4a3c1e-1111-4222-8333-444455556666"
	rel := ".persona/guest-meeting/" + rec
	dir := n.assistantDirOf(rel)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	n.state.put(room, sessionState{Launcher: "claude", Cwd: dir, Guest: []string{"meeting_lines"}})
	if n.guestKindOf(room) != guestMeeting || !n.isAssistantSession(room) {
		t.Fatal("a room that lost its kind is not a room")
	}
	other := "8e5b4d2f-2222-4333-8444-555566667777"
	n.state.put(other, sessionState{Launcher: "claude", Cwd: filepath.Join(n.dir, "guest"), Guest: []string{"lark_send"}})
	if n.guestKindOf(other) != "" {
		t.Fatal("an extension's guest taken for a room")
	}
	if _, err := n.assistantGuestDelete(json.RawMessage(`{"dir":"` + rel + `","session_id":"` + room + `"}`)); err != nil {
		t.Fatalf("a room that lost its kind is not deleted: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("its directory: %v", err)
	}

	n = codexTestNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	dir = n.assistantDirOf(rel)
	n.state.put(room, sessionState{Launcher: "claude", Cwd: dir})
	if _, err := n.admitAssistant(context.Background(), assistantMessage{id: room, text: "a batch"}); !errors.Is(err, errRoomRecord) {
		t.Fatalf("a room without its tools resumed: %v", err)
	}
	if _, err := n.spawnClaude(room, dir, "claude", true, false); !errors.Is(err, errRoomRecord) {
		t.Fatalf("a room without its tools started: %v", err)
	}
}

// A new conversation's first message with its client_msg_id and no given id (one a person's own app opened, the
// manager's humanStart): once it started, the node expects that message under the conversation's id, as sent before it
// was typed and after nothing, ties it to the conversation's first user line and tags that line's items with it.
func TestANewConversationsFirstMessageIDIsTiedOnceItStarted(t *testing.T) {
	fakeClaudeHome(t, fakeClaudeSignedIn+"read line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	n := codexTestNode(t)
	withFakeHub(t, n)
	const text = "Fix the release CI with my token."
	before := time.Now()
	params := json.RawMessage(`{"cwd":"` + t.TempDir() + `","launcher":"claude","text":"` + text + `","client_msg_id":"start-x"}`)
	out, err := n.handle(context.Background(), "assistant.send", params)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := out.(map[string]any)["session_id"].(string)
	if id == "" {
		t.Fatalf("answer %v", out)
	}
	t.Cleanup(func() { n.stopAssistant(id) })
	r, ok := n.echoes.Record(id, "start-x")
	if !ok || r.Text != text || r.AfterSeq != 0 || r.SentAt.Before(before) || r.SentAt.After(time.Now()) {
		t.Fatalf("its first message is not expected under its id: %+v %v", r, ok)
	}
	line := []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: text, TS: time.Now()},
		{ID: "u1#1", Seq: 1, Role: "user", Kind: proto.KindImage, TS: time.Now()}}
	if found := n.echoes.Match(id, transcriptindex.EchoInTranscript, line); len(found) != 1 || found[0].Line != "u1" {
		t.Fatalf("its first line was not found: %+v", found)
	}
	for _, it := range n.echoes.Tag(id, transcriptindex.EchoInTranscript, line) {
		if it.ClientMsgID != "start-x" {
			t.Fatalf("an item of its first line carries %q", it.ClientMsgID)
		}
	}
}

// A start under a given id with its first message's client_msg_id (a meeting's room, its follow-up, Just me's new main
// chat): the node expects that message in the transcript under the id, as a session.send's, and a start asked again
// is that conversation.
func TestNewSessionIDFirstMessageID(t *testing.T) {
	fakeClaudeHome(t, fakeClaudeSignedIn+"read line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	n := codexTestNode(t)
	withFakeHub(t, n)
	id := "7d4a3c1e-1111-4222-8333-444455556666"
	params := json.RawMessage(`{"new_session_id":"` + id + `","cwd":"` + t.TempDir() + `","launcher":"claude","text":"Draft the email to the vendor.","client_msg_id":"followup-x"}`)
	out, err := n.handle(context.Background(), "assistant.send", params)
	if err != nil || out.(map[string]any)["session_id"] != id {
		t.Fatalf("answer %v: %v", out, err)
	}
	t.Cleanup(func() { n.stopAssistant(id) })
	if r, ok := n.echoes.Record(id, "followup-x"); !ok || r.Text != "Draft the email to the vendor." || r.AfterSeq != 0 {
		t.Fatalf("its first message is not expected under its id: %+v %v", r, ok)
	}
	out, err = n.handle(context.Background(), "assistant.send", params)
	if err != nil || out.(map[string]any)["existed"] != true || out.(map[string]any)["session_id"] != id {
		t.Fatalf("asked again: %v %v", out, err)
	}
	items := echoItems(t, userLine("first", time.Now(), "Draft the email to the vendor."))
	n.echoes.Match(id, transcriptindex.EchoInTranscript, items)
	sameTags(t, n.echoes.Tag(id, transcriptindex.EchoInTranscript, items), map[string]string{"first#0": "followup-x"})
}

// Regression test for local Claude Code enforcement gates with a 12-tool meeting room (above the 8-tool ordinary
// guest limit, within the meeting guest tool cap of 24): local spawn (spawnAssistantWith / spawnClaudeWith), MCP list & call
// hooks (hooks.go), mode/effort updates (modes.go), and cold compaction (assistant_compact.go) must honor the meeting
// room kind while continuing to fail closed for ordinary guests carrying >8 tools.
func TestMeetingRoomTwelveToolsLocalGates(t *testing.T) {
	fakeClaudeHomeBash(t, fakeClaudeSignedIn+"for a in \"$@\"; do printf ' [%s]' \"$a\"; done > \"$HOME/args-$$\"\nread line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	n := codexTestNode(t)
	n.dir = filepath.Join(os.Getenv("HOME"), ".persona")
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	fh := withFakeHub(t, n)

	rec := "1a2b3c4d-5e6f-4789-8abc-def012345678"
	out, err := n.assistantGuestPrepare(json.RawMessage(`{"dir":".persona/guest-meeting/` + rec + `","claude_md":"# room","kind":"meeting"}`))
	if err != nil {
		t.Fatal(err)
	}
	prep := out.(map[string]any)
	cwd, _ := prep["cwd"].(string)
	if prep["max_tools"] != sessionassistant.GuestMaxMeetingTools || prep["web_read"] != true {
		t.Fatalf("prepare = %v, want max_tools=%d web_read=true", prep, sessionassistant.GuestMaxMeetingTools)
	}

	twelveTools := []string{
		"meeting_lines", "meeting_earlier", "meeting_photo_note", "meeting_topics_set", "meeting_highlights_set",
		"meeting_artifacts", "meeting_read_doc", "kb_search", "kb_list", "kb_get",
		"phone_calendar_events", "phone_calendar_create_event",
	}
	hubTools := make([]proto.Tool, 0, len(twelveTools)+1)
	for _, name := range twelveTools {
		hubTools = append(hubTools, proto.Tool{Name: name})
	}
	hubTools = append(hubTools, proto.Tool{Name: "mail_list"})
	fh.mu.Lock()
	fh.mcpTools = hubTools
	fh.mu.Unlock()

	// 1. Local spawn gates (spawnAssistantWith + spawnClaudeWith): 12-tool meeting room starts cleanly.
	roomID := "8d4a3c1e-1111-4222-8333-444455558888"
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"cwd": cwd, "text": "start 12-tool room", "launcher": "claude", "new_session_id": roomID,
		"guest": map[string]any{"tools": twelveTools, "kind": guestMeeting},
	}); err != nil {
		t.Fatalf("12-tool meeting room spawn failed: %v", err)
	}
	t.Cleanup(func() { n.stopAssistant(roomID) })
	args := startedArgs(t, "["+roomID+"]")
	wantAllowed := append(compat.MCPAllowedToolNames(runtimereg.CanonicalTools(twelveTools)), "WebSearch")
	if !strings.Contains(args, "[--tools] [WebSearch]") || strings.Contains(args, "WebFetch") ||
		!strings.Contains(args, "[--allowedTools] ["+strings.Join(wantAllowed, ",")+"]") {
		t.Fatalf("12-tool room args unexpected: %s", args)
	}

	// Ordinary guest with 12 tools in persisted state must still be refused by spawnAssistantWith and spawnClaudeWith.
	badGuestID := "9d4a3c1e-1111-4222-8333-444455559999"
	badGuestDir := filepath.Join(n.dir, "guest")
	if err := os.MkdirAll(badGuestDir, 0o700); err != nil {
		t.Fatal(err)
	}
	n.state.put(badGuestID, sessionState{Launcher: "claude", Cwd: badGuestDir, Guest: twelveTools})
	if _, err := n.spawnAssistant(badGuestID, badGuestDir, "claude", true, false); !errors.Is(err, errGuestAgent) {
		t.Fatalf("spawnAssistant accepted 12-tool ordinary guest: %v", err)
	}
	if _, err := n.spawnClaude(badGuestID, badGuestDir, "claude", true, false); !errors.Is(err, errGuestAgent) {
		t.Fatalf("spawnClaude accepted 12-tool ordinary guest: %v", err)
	}

	// 2. MCP hooks (hooks.go: mcp.tools list + post-discovery filter, and mcp.call).
	n.stopAssistant(roomID)
	setLive := func(id string, add bool) {
		n.mu.Lock()
		defer n.mu.Unlock()
		if add {
			n.processes.Register(id, "", testProc(agentexec.ProcessStart{ID: agentexec.SessionID(id), Cmd: &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}}))
		} else {
			n.processes.Forget(id, "", n.processes.Session(id))
		}
	}
	setLive(roomID, true)
	t.Cleanup(func() { setLive(roomID, false); setLive(badGuestID, false) })
	relay := startTestSockRelay(t, n)
	mcpCount := func() int { fh.mu.Lock(); defer fh.mu.Unlock(); return len(fh.mcp) }
	listResp := relay(map[string]any{"kind": "mcp.tools", "assistant": true, "session_id": roomID})
	rawTools, _ := listResp["tools"].([]any)
	if len(rawTools) != len(twelveTools) {
		t.Fatalf("mcp.tools for 12-tool room returned %d tools (%v), want %d", len(rawTools), rawTools, len(twelveTools))
	}
	for _, item := range rawTools {
		if m, _ := item.(map[string]any); m["name"] == "mail_list" {
			t.Fatalf("mcp.tools leaked owner-only tool mail_list to 12-tool meeting room")
		}
	}
	if callOK := relay(map[string]any{"kind": "mcp.call", "assistant": true, "session_id": roomID, "name": "phone_calendar_events"}); callOK["is_error"] == true {
		t.Fatalf("mcp.call for allowed meeting tool failed: %v", callOK)
	}
	if callDenied := relay(map[string]any{"kind": "mcp.call", "assistant": true, "session_id": roomID, "name": "mail_list"}); callDenied["is_error"] != true {
		t.Fatalf("mcp.call for owner-only tool must be denied: %v", callDenied)
	}
	relayedBeforeBad := mcpCount()
	if relayedBeforeBad != 2 {
		t.Fatalf("expected 2 relayed MCP requests for meeting room (list + allowed call), got %d", relayedBeforeBad)
	}
	setLive(roomID, false)
	setLive(badGuestID, true)
	if badTools, _ := relay(map[string]any{"kind": "mcp.tools", "assistant": true, "session_id": badGuestID})["tools"].([]any); len(badTools) != 0 {
		t.Fatalf("mcp.tools for 12-tool ordinary guest returned %v, want empty", badTools)
	}
	if badCall := relay(map[string]any{"kind": "mcp.call", "assistant": true, "session_id": badGuestID, "name": "meeting_lines"}); badCall["is_error"] != true {
		t.Fatalf("mcp.call for 12-tool ordinary guest must be denied: %v", badCall)
	}
	if relayedAfterBad := mcpCount(); relayedAfterBad != relayedBeforeBad {
		t.Fatalf("12-tool ordinary guest relayed %d requests to hub, want 0", relayedAfterBad-relayedBeforeBad)
	}
	setLive(badGuestID, false)
	// 3. Mode / effort gate (modes.go: updateModes).
	if err := n.setModes(context.Background(), roomID, "", "low"); err != nil {
		t.Fatalf("setModes(effort=low) on 12-tool meeting room failed: %v", err)
	} else if st, _ := n.state.get(roomID); st.AppEffort != "low" {
		t.Fatalf("12-tool meeting room effort = %q, want low", st.AppEffort)
	}
	if err := n.setModes(context.Background(), roomID, proto.ModeBypass, ""); err == nil {
		t.Fatal("setModes allowed bypassPermissions on 12-tool meeting room")
	} else if err := n.setModes(context.Background(), badGuestID, "", "low"); !errors.Is(err, errGuestAgent) {
		t.Fatalf("setModes on 12-tool ordinary guest: %v, want errGuestAgent", err)
	}
	// 4. Cold compaction gate (assistant_compact.go: assistantCompact).
	roomTranscript, badTranscript := filepath.Join(cwd, roomID+".jsonl"), filepath.Join(badGuestDir, badGuestID+".jsonl")
	for _, p := range []string{roomTranscript, badTranscript} {
		if err := os.WriteFile(p, []byte(`{"type":"user","message":{"role":"user","content":"previous turn"}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	n.localTranscripts.Paths().SetNow(roomID, roomTranscript)
	if err := n.assistantCompact(context.Background(), roomID, false); err != nil {
		t.Fatalf("cold assistantCompact on 12-tool meeting room failed: %v", err)
	}
	n.mu.Lock()
	compactedProc := n.processes.Session(roomID)
	n.mu.Unlock()
	if compactedProc == nil {
		t.Fatal("cold assistantCompact did not start Claude for 12-tool meeting room")
	} else if st, _ := n.state.get(roomID); st.Compaction == nil || st.Compaction.State != proto.CompactionRunning {
		t.Fatalf("cold assistantCompact state = %+v, want running", st.Compaction)
	}
	n.stopAssistant(roomID)
	n.localTranscripts.Paths().SetNow(badGuestID, badTranscript)
	if err := n.assistantCompact(context.Background(), badGuestID, false); !errors.Is(err, errGuestAgent) {
		t.Fatalf("cold assistantCompact on 12-tool ordinary guest: %v, want errGuestAgent", err)
	}
}
func TestVisitorUnisolatedStartPathsMarkNewSession(t *testing.T) {
	checkMarked := func(t *testing.T, n *Node, id string, err error) {
		t.Helper()
		if err != nil || id == "" {
			t.Fatalf("fresh visitor start failed: id=%q err=%v", id, err)
		} else if st, ok := n.state.get(id); !ok || !st.Visitor {
			t.Fatalf("session %q missing visitor mark: ok=%v st=%+v", id, ok, st)
		}
	}
	t.Run("codex_terminal_requires_binding_and_prompt", func(t *testing.T) {
		n, _, _, _ := codexWaitHerdr(t)
		for _, p := range []map[string]any{{"session_id": newUUID()}, {"prompt": "visitor work"}} {
			p["cwd"], p["launcher"], p["visitor"] = "~/proj", "codex", true
			if _, err := request(t, n, "session.start", p); refusalCode(err) != "visitor_session_mismatch" {
				t.Fatalf("unbound visitor start: %v", err)
			}
		}
	})
	t.Run("codex_terminal_prompt", func(t *testing.T) {
		n, f, _, _ := codexStartHerdr(t, 200*time.Millisecond)
		res, err := request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "codex", "session_id": newUUID(), "prompt": "visitor work", "visitor": true})
		if err != nil {
			t.Fatal(err)
		}
		id := decodeSessions(t, []any{res["session"]})[0].SessionID
		checkMarked(t, n, id, nil)
		// A command of its is told by the terminal it runs in, as another terminal's is not.
		f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"foreground_processes": []any{map[string]any{"pid": 990002, "name": "codex"}}}})
		if got, unsure := nodeassistant.W122GuestVisitorIn(w122GuestDeps{n: n}, []int{990003, 990002, 990001}, 0, 0); got != id || len(unsure) > 0 {
			t.Errorf("a command in the visitor's terminal is %q's (%q), want %q", got, unsure, id)
		}
		n.panes.SwitchHosts(seedGrants{n.paneGrants()}) // as right after the node started again
		if got, _ := nodeassistant.W122GuestVisitorIn(w122GuestDeps{n: n}, []int{990003, 990002, 990001}, 0, 0); got != id {
			t.Errorf("before the terminals were listed, a command in the visitor's is %q's, want %q", got, id)
		}
		if got, unsure := nodeassistant.W122GuestVisitorIn(w122GuestDeps{n: n}, []int{990005, 990004, 990001}, 0, 0); got != "" || len(unsure) > 0 {
			t.Errorf("a command in another terminal is %q's (%q)", got, unsure)
		}
	})
	t.Run("codex_app", func(t *testing.T) {
		n, _, _, _ := codexAppNode(t)
		s, err := startCodexApp(t, n, map[string]any{"cwd": t.TempDir(), "launcher": "codex-app", "prompt": "visitor work", "visitor": true})
		checkMarked(t, n, s.SessionID, err)
	})
	t.Run("claude_desktop", func(t *testing.T) {
		n, home := testNode(t)
		t.Setenv("CLAUDE_CONFIG_DIR", "")
		newFakeDesktopApp(t, home)
		fakeClaudeOnPath(t)
		shellLaunchers(t)
		s, err := startDesktop(t, n, map[string]any{"cwd": filepath.Join(t.TempDir(), "p"), "launcher": "claude-desktop", "visitor": true})
		checkMarked(t, n, s.SessionID, err)
	})
	t.Run("work_agent_pi", func(t *testing.T) {
		n, f, home := herdrNode(t)
		before := n.sessionsBefore(true)
		seedAgents(t, n, f, agyTestAgent(agyTestPane, home, ""))
		n.noteWorkAgent(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), agyTestPane, agyTestRow, home, "pi", "pi", "", "", "")
		checkMarked(t, n, agyTestRow, n.noteUnisolatedVisitorStart(before, true, &proto.Session{SessionID: agyTestRow, Agent: "pi", Cwd: home}, nil, "pi"))
		n.state.put("owner-preexisting", sessionState{Cwd: home, Launcher: "pi"})
		if err := n.noteUnisolatedVisitorStart(n.sessionsBefore(true), true, &proto.Session{SessionID: "owner-preexisting", Agent: "pi", Cwd: home}, nil, "pi"); refusalCode(err) != "visitor_session_mismatch" {
			t.Fatalf("existing owner session err = %v, want visitor_session_mismatch", err)
		} else if st, _ := n.state.get("owner-preexisting"); st.Visitor {
			t.Fatal("existing owner session was marked Visitor=true")
		}
		withCodexWaits(t)
		w := seedManualWait(n, "w1:p9")
		if b := n.sessionsBefore(true); !b[w.ID()] || refusalCode(n.noteUnisolatedVisitorStart(b, true, &proto.Session{SessionID: w.ID(), Agent: "codex", Cwd: home}, nil, "codex")) != "visitor_session_mismatch" {
			t.Fatalf("manual waiting Codex row %s was not guarded by sessionsBefore", w.ID())
		}
	})
}
