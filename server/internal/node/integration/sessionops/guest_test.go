package sessionops_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

const (
	recordingDir = "0f8fad5b-d9cb-469f-a165-70867728950e"
	roomID       = "7d4a3c1e-1111-4222-8333-444455556666"
	guestID      = "8e5b4d2f-2222-4333-8444-555566667777"
	onlyClaude   = "a guest conversation runs on Claude Code only"
)

// twelve is more tools than a guest may have who is not a meeting's room.
var twelve = strings.Fields(`meeting_lines meeting_earlier meeting_photo_note meeting_topics_set meeting_highlights_set meeting_artifacts
	meeting_read_doc kb_search kb_list kb_get phone_calendar_events phone_calendar_create_event`)

// guests is a node whose manager tells what the guests' tools ask of it.
type guests struct {
	*testNode
	claude *claudeCLI

	tools []proto.Tool
	lark  proto.AssistantLark
	mcp   []map[string]any // what it was asked for a tool server
}

func newGuests(t *testing.T, saved map[string]any) *guests {
	t.Helper()
	quietSkills(t)
	g := &guests{testNode: startNodeWithPrep(t, nil, saved, func(data string) {
		for _, state := range saved {
			if dir, _ := state.(map[string]any)["cwd"].(string); dir != "" {
				state.(map[string]any)["cwd"] = filepath.Join(data, dir)
			}
		}
	})}
	g.answers = func(method string, params json.RawMessage) (any, bool) {
		g.mu.Lock()
		defer g.mu.Unlock()
		switch method {
		case "assistant.lark":
			return g.lark, true
		case "mcp.tools", "mcp.call":
			asked := map[string]any{}
			_ = json.Unmarshal(params, &asked)
			if asked["catalog_only"] != true { // the node reading ahead what tools there are
				g.mcp = append(g.mcp, asked)
			}
			if method == "mcp.tools" {
				return map[string]any{"tools": g.tools}, true
			}
			return map[string]any{"content": []any{map[string]any{"type": "text", "text": "ok"}}}, true
		}
		return nil, false
	}
	g.claude = g.installClaude(nil)
	g.configure()
	return g
}

func (g *guests) relayed() []map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.mcp)
}

// prepared is the directory of a guest the node made at this place in the home.
func (g *guests) prepared(dir, kind string) string {
	g.t.Helper()
	params := map[string]any{"dir": dir, "claude_md": "# guest"}
	if kind != "" {
		params["kind"] = kind
	}
	got := g.call("assistant.guest_prepare", params)
	var made struct {
		Cwd string `json:"cwd"`
	}
	if json.Unmarshal([]byte(got.result), &made) != nil || made.Cwd == "" {
		g.t.Fatalf("assistant.guest_prepare: %+v", got)
	}
	return made.Cwd
}

func (g *guests) sends(text string, more map[string]any) reply {
	params := map[string]any{"launcher": "claude", "text": text}
	maps.Copy(params, more)
	return g.call("assistant.send", params)
}

// begins starts a conversation, and is its id and its process.
func (g *guests) begins(more map[string]any) (string, *cliRun) {
	g.t.Helper()
	id := startAssistantReplyOf(g.t, g.sends("hello", more)).SessionID
	var run *cliRun
	g.until("the process of "+id, func() bool {
		i := slices.IndexFunc(g.claude.all(), func(r *cliRun) bool { return r.flag("--session-id") == id })
		if i >= 0 {
			run = g.claude.all()[i]
		}
		return i >= 0
	})
	return id, run
}

// asTools is what these tools of Persona's are called in Claude Code.
func asTools(names ...string) string {
	return strings.Join(compat.MCPAllowedToolNames(names), ",")
}

// servers is the tool servers the process has.
func (r *cliRun) servers(t *testing.T) map[string]map[string]any {
	t.Helper()
	raw := []byte(r.flag("--mcp-config"))
	if b, err := os.ReadFile(string(raw)); err == nil {
		raw = b
	}
	var config struct {
		Servers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatalf("%q: %v", r.Args, err)
	}
	return config.Servers
}

// apart checks that the process of a guest loads nothing of the owner's setup: only the settings in a file of its own,
// which keep every instruction file above its directory and the owner's own out, and remember nothing.
func apart(t *testing.T, run *cliRun, file, dir string) {
	t.Helper()
	path := run.flag("--settings")
	if filepath.Base(path) != file || run.flag("--setting-sources") != "project" || !slices.Contains(run.Args, "--strict-mcp-config") {
		t.Fatalf("started as %q", run.Args)
	}
	raw, err := os.ReadFile(path)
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
	home, above := os.Getenv("HOME"), filepath.Dir(dir)
	for _, out := range []string{filepath.Join(home, "CLAUDE.md"), filepath.Join(home, ".persona", "CLAUDE.md"), filepath.Join(home, ".claude", "CLAUDE.md"),
		filepath.Join(above, "CLAUDE.md"), filepath.Join(home, "AGENTS.md"), filepath.Join(home, ".claude", "AGENTS.md"), filepath.Join(above, "AGENTS.md"),
		filepath.Join(home, ".claude", "rules", "**"), filepath.Join(above, ".claude", "rules", "**")} {
		if !slices.Contains(settings.Excludes, out) {
			t.Errorf("%s is not kept out: %v", out, settings.Excludes)
		}
	}
	for _, own := range []string{filepath.Join(dir, "CLAUDE.md"), filepath.Join(dir, "AGENTS.md"), filepath.Join(dir, ".claude", "rules", "**")} {
		if slices.Contains(settings.Excludes, own) {
			t.Errorf("its own %s is kept out", own)
		}
	}
	if settings.Env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" {
		t.Errorf("it remembers: %s", raw)
	}
}

// A guest's process has Persona's tools it was given and no others: none built in, no extension's server, nothing of the
// owner's setup. It is never the process kept ready, which goes to the next conversation of the owner's. What it
// started on it stays on, whatever a later message names. An ordinary conversation keeps everything.
func TestGuestStarts(t *testing.T) {
	g := newGuests(t, nil)
	t.Setenv("PERSONA_EXAMPLE_AGENT", fakeexe.Write(t, filepath.Join(t.TempDir(), "example-agent"), "#!/bin/sh\necho 'Usage: example-agent mcp-server --control'\n"))
	g.mu.Lock()
	g.lark = proto.AssistantLark{MCPServers: []proto.AssistantMCPServer{{Plugin: "example", ID: "example", Command: "example-agent", Env: "PERSONA_EXAMPLE_AGENT",
		Args: []string{"mcp-server", "--control"}, Requires: []string{"mcp-server", "--control"}, Allow: []string{"hub_agents"}, Deny: []string{"approval_decide"}}}}
	g.mu.Unlock()
	g.must("assistant.warm", map[string]any{"launcher": "claude", "cwd": startAssistantDir()})
	g.until("the process kept ready", func() bool { return len(g.claude.all()) == 1 })
	spare := g.claude.last()

	dir := g.prepared(".persona/guest", "")
	id, run := g.begins(map[string]any{"cwd": dir, "guest": map[string]any{"tools": []string{"lark_agent_reply"}}})
	if run == spare || gone(spare) {
		t.Fatal("a guest took the process kept ready")
	}
	if i := slices.Index(run.Args, "--tools"); i < 0 || run.flag("--tools") != "" || run.flag("--allowedTools") != asTools("lark_agent_reply") {
		t.Fatalf("started as %q", run.Args)
	}
	apart(t, run, "assistant-guest-"+id+".json", dir)
	servers := run.servers(t)
	env, _ := servers["persona"]["env"].(map[string]any)
	if len(servers) != 1 || env["PERSONA_GUEST"] != "1" || env["PERSONA_SESSION_ID"] != id || env["PERSONA_ASSISTANT"] != "1" {
		t.Fatalf("its tool servers are %v", servers)
	}
	if state := g.stored(id); !slices.Equal(state["guest"].([]any), []any{"lark_agent_reply"}) || state["cwd"] != dir || state["guest_kind"] != nil {
		t.Fatalf("saved %v", state)
	}

	if got := g.sends("more", map[string]any{"session_id": id, "launcher": "codex", "model_fingerprint": "fp"}); got.result == "" {
		t.Fatalf("a later message: %+v", got)
	}
	g.until("the later message", func() bool { return len(run.read("more")) == 1 })
	if state := g.stored(id); state["launcher"] != "claude" || state["guest"] == nil {
		t.Fatalf("saved %v", state)
	}

	owners := map[string]any{"cwd": startAssistantDir()}
	maps.Copy(owners, asksFirst)
	if got := g.sends("the owner's", owners); got.result == "" {
		t.Fatalf("%+v", got)
	}
	g.until("the owner's message", func() bool { return len(spare.read("the owner's")) == 1 })
	if spare.servers(t)["example"] == nil || slices.Contains(spare.Args, "--strict-mcp-config") || slices.Contains(spare.Args, "--setting-sources") ||
		strings.Contains(spare.flag("--settings"), "assistant-guest-") {
		t.Fatalf("the owner's runs as %q", spare.Args)
	}
	builtin := strings.Split(spare.flag("--tools"), ",")
	if allowed := strings.Split(spare.flag("--allowedTools"), ","); !slices.Contains(builtin, "Bash") || !slices.Contains(allowed, "mcp__persona") {
		t.Fatalf("the owner's has the tools %q, may use %q", builtin, allowed)
	}
}

// Another agent cannot take its built-in tools away, so no guest runs on it.
func TestGuestOnAnotherAgentRefused(t *testing.T) {
	g := newGuests(t, nil)
	codex := g.installCodex()
	got := g.sends("hi", map[string]any{"launcher": "codex", "cwd": g.prepared(".persona/guest", ""), "guest": map[string]any{"tools": []string{"lark_agent_reply"}}})
	if got.result != "" || !strings.Contains(got.message, onlyClaude) || len(codex.all())+len(g.claude.all()) != 0 {
		t.Fatalf("%+v, %d processes", got, len(codex.all())+len(g.claude.all()))
	}
}

// The owner's settings, which a guest does not load, do not keep one from starting when they cannot be read.
func TestGuestStartsDespiteTheOwnersSettings(t *testing.T) {
	g := newGuests(t, nil)
	settings := filepath.Join(os.Getenv("HOME"), ".claude", "settings.json")
	writes(t, settings, []byte("not valid JSON"))
	if _, err := os.Stat(filepath.Join(g.data(), "profiles", "claude")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a profile is there already: %v", err)
	}
	g.begins(map[string]any{"cwd": g.prepared(".persona/guest", ""), "guest": map[string]any{"tools": []string{"larkbridge_docs"}}})
}

// A guest's directory holds its instructions alone, and is in the home. A meeting's room has one of its own.
func TestGuestPrepare(t *testing.T) {
	g := newGuests(t, nil)
	dir := g.prepared(".persona/guest", "")
	if dir != filepath.Join(os.Getenv("HOME"), ".persona", "guest") {
		t.Fatalf("prepared %s", dir)
	}
	var names []string
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"AGENTS.md", "CLAUDE.md"}) {
		t.Fatalf("it holds %q", names)
	}
	room := ".persona/guest-meeting/" + recordingDir
	for _, bad := range []map[string]any{{"dir": "../x"}, {"dir": "/tmp/x"}, {"dir": ""}, {"dir": ".persona/guest", "kind": "meeting"},
		{"dir": ".persona/guest-meeting/x", "kind": "meeting"}, {"dir": room, "kind": "other"}} {
		if got := g.call("assistant.guest_prepare", bad); got.result != "" {
			t.Errorf("%v: %+v", bad, got)
		}
	}
	got := g.call("assistant.guest_prepare", map[string]any{"dir": room, "claude_md": "# room", "kind": "meeting"})
	var made struct {
		Cwd, Kind string
		StartIDs  bool `json:"start_ids"`
		MaxTools  int  `json:"max_tools"`
		WebRead   bool `json:"web_read"`
	}
	if json.Unmarshal([]byte(got.result), &made) != nil || made.Kind != "meeting" || !made.StartIDs || made.MaxTools != 24 || !made.WebRead ||
		!strings.HasSuffix(made.Cwd, filepath.Join("guest-meeting", recordingDir)) {
		t.Fatalf("a room's: %+v", got)
	}
}

// What a guest's tool server asks reaches the manager as a guest's: because the server says so, or because the node knows
// whose it is.
func TestGuestToolsTellTheManager(t *testing.T) {
	g := newGuests(t, nil)
	id, run := g.begins(map[string]any{"cwd": g.prepared(".persona/guest", ""), "guest": map[string]any{"tools": []string{"lark_agent_reply"}}})
	run.asks(g.testNode, nodeclient.Request{Kind: "mcp.tools", Assistant: true, SessionID: id})
	run.asks(g.testNode, nodeclient.Request{Kind: "mcp.call", Assistant: true, SessionID: id, Name: "lark_agent_reply"})
	g.dial(nodeclient.Request{Kind: "mcp.tools", Assistant: true, SessionID: "other", Guest: true})
	g.dial(nodeclient.Request{Kind: "mcp.call", Assistant: true, SessionID: "ordinary", Name: "kb_search"})
	var guest []bool
	for _, asked := range g.relayed() {
		is, _ := asked["guest"].(bool)
		guest = append(guest, is)
	}
	if !slices.Equal(guest, []bool{true, true, true, false}) {
		t.Fatalf("the manager was asked %v", g.relayed())
	}
}

// A meeting's room starts under the id the manager gives it, not in the process kept ready, signed in as the assistant's
// conversations are. It has its tools and web search, and reads pages only when it was said that it may. Started again
// it is there already, and nothing is sent.
func TestGuestRoom(t *testing.T) {
	g := newGuests(t, nil)
	dir := g.prepared(".persona/guest-meeting/"+recordingDir, "meeting")
	tools := []string{"meeting_lines", "meeting_earlier"}
	begins := func(id string, guest map[string]any) *cliRun {
		t.Helper()
		guest["kind"] = "meeting"
		got, run := g.begins(map[string]any{"cwd": dir, "new_session_id": id, "guest": guest})
		if got != id {
			t.Fatalf("started as %s, want %s", got, id)
		}
		return run
	}
	run := begins(roomID, map[string]any{"tools": tools, "web_read": true})
	apart(t, run, "assistant-room-"+roomID+".json", dir)
	if run.flag("--tools") != "WebSearch,WebFetch" || run.flag("--allowedTools") != asTools("meeting_earlier", "meeting_lines")+",WebSearch,WebFetch" {
		t.Fatalf("started as %q", run.Args)
	}
	for _, name := range []string{"Bash", "Read", "Write", "Edit", "Skill"} {
		if slices.Contains(strings.Split(run.flag("--tools")+","+run.flag("--allowedTools"), ","), name) {
			t.Errorf("it may use %s", name)
		}
	}
	state := g.stored(roomID)
	if profile, _ := state["config_dir"].(string); profile == "" || strings.Contains(profile, filepath.Join("profiles", "claude")) {
		t.Fatalf("it is signed in at %q", profile)
	}
	if !slices.Equal(state["guest"].([]any), []any{"meeting_lines", "meeting_earlier"}) || state["guest_kind"] != "meeting" || state["cwd"] != dir || state["guest_web_read"] != true {
		t.Fatalf("saved %v", state)
	}
	got := g.sends("hello", map[string]any{"cwd": dir, "new_session_id": roomID, "guest": map[string]any{"tools": tools, "kind": "meeting"}})
	if !strings.Contains(got.result, `"existed":true`) || len(g.claude.all()) != 1 || len(run.users()) != 1 {
		t.Fatalf("started again: %+v", got)
	}

	n := 0
	for name, guest := range map[string]map[string]any{"may not read": {"tools": tools, "web_read": false}, "not said": {"tools": tools}, "twelve tools": {"tools": twelve, "web_read": false}} {
		n++
		run := begins(strings.Replace(roomID, "6666", "777"+string(rune('0'+n)), 1), guest)
		sorted := slices.Sorted(slices.Values(guest["tools"].([]string)))
		if run.flag("--tools") != "WebSearch" || run.flag("--allowedTools") != asTools(sorted...)+",WebSearch" {
			t.Fatalf("%s: started as %q", name, run.Args)
		}
	}

	other := g.prepared(".persona/guest", "")
	if _, run := g.begins(map[string]any{"cwd": other, "guest": map[string]any{"tools": tools, "web_read": true}}); run.flag("--tools") != "" || strings.Contains(run.flag("--allowedTools"), "Web") {
		t.Fatalf("a guest who is no room has the web: %q", run.Args)
	}
	before := len(g.claude.all())
	if got := g.sends("hello", map[string]any{"cwd": other, "guest": map[string]any{"tools": twelve}}); got.result != "" || len(g.claude.all()) != before {
		t.Fatalf("a guest who is no room has twelve tools: %+v", got)
	}
}

// Everywhere the node checks a guest's tools a room may have more of them than another guest: its tools are listed and
// called, without those of the owner's, and its effort is set. Another guest's record with as many does nothing.
func TestGuestRoomWithManyTools(t *testing.T) {
	saved := map[string]any{guestID: map[string]any{"launcher": "claude", "cwd": "guest", "guest": twelve, "origin_known": true}}
	g := newGuests(t, saved)
	writeClaudeTranscript(t, os.Getenv("HOME"), filepath.Join(g.data(), "guest"), guestID, claudeUserLine("", "previous turn"))
	for _, name := range append(slices.Clone(twelve), "mail_list") {
		g.tools = append(g.tools, proto.Tool{Name: name})
	}
	_, run := g.begins(map[string]any{"cwd": g.prepared(".persona/guest-meeting/"+recordingDir, "meeting"), "new_session_id": roomID, "guest": map[string]any{"tools": twelve, "kind": "meeting"}})
	tools := func(raw []byte) (names []string) {
		var list struct {
			Tools []proto.Tool `json:"tools"`
		}
		if err := json.Unmarshal(raw, &list); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		for _, tool := range list.Tools {
			names = append(names, tool.Name)
		}
		return names
	}
	refused := func(raw []byte) bool {
		var result struct {
			IsError bool `json:"is_error"`
		}
		return json.Unmarshal(raw, &result) != nil || result.IsError
	}
	if got := tools(run.asks(g.testNode, nodeclient.Request{Kind: "mcp.tools", Assistant: true, SessionID: roomID})); !slices.Equal(got, twelve) {
		t.Fatalf("its tools are %q", got)
	}
	calls := func(name string) bool {
		return !refused(run.asks(g.testNode, nodeclient.Request{Kind: "mcp.call", Assistant: true, SessionID: roomID, Name: name}))
	}
	if !calls("phone_calendar_events") || calls("mail_list") || len(g.relayed()) != 2 {
		t.Fatalf("the manager was asked %v", g.relayed())
	}
	if got := tools(g.dial(nodeclient.Request{Kind: "mcp.tools", Assistant: true, SessionID: guestID})); len(got) != 0 {
		t.Fatalf("the other guest's tools are %q", got)
	}
	if !refused(g.dial(nodeclient.Request{Kind: "mcp.call", Assistant: true, SessionID: guestID, Name: "meeting_lines"})) || len(g.relayed()) != 2 {
		t.Fatalf("the manager was asked %v", g.relayed())
	}

	if got := g.ask("session.modes", roomID, map[string]any{"effort": "low"}); got.result == "" || g.stored(roomID)["app_effort"] != "low" {
		t.Fatalf("its effort: %+v, saved %v", got, g.stored(roomID))
	}
	if got := g.ask("session.modes", roomID, map[string]any{"permission_mode": proto.ModeBypass}); got.result != "" {
		t.Fatalf("it asks no more: %+v", got)
	}
	for method, params := range map[string]map[string]any{"session.modes": {"effort": "low"}, "assistant.send": {"text": "more"}, "session.send": {"text": "more"}, compactAssistant: nil} {
		if got := g.ask(method, guestID, params); got.result != "" || !strings.Contains(got.message, onlyClaude) {
			t.Errorf("%s of the other guest: %+v", method, got)
		}
	}
	if len(g.claude.all()) != 1 || g.compaction(guestID) != nil {
		t.Fatalf("%d processes", len(g.claude.all()))
	}
}

// A conversation is started under a given id once: when it has a transcript it is there. A record alone is a start that
// failed, which is made again.
func TestGuestNewID(t *testing.T) {
	saved := map[string]any{}
	for _, id := range []string{roomID, guestID} {
		saved[id] = map[string]any{"launcher": "claude", "cwd": "guest-meeting/" + recordingDir, "guest": []string{"meeting_lines"}, "guest_kind": "meeting"}
	}
	g := newGuests(t, saved)
	dir := g.prepared(".persona/guest-meeting/"+recordingDir, "meeting")
	guest := map[string]any{"tools": []string{"meeting_lines"}, "kind": "meeting"}
	writeClaudeTranscript(t, os.Getenv("HOME"), dir, roomID, "{}")
	got := g.sends("again", map[string]any{"cwd": dir, "new_session_id": roomID, "guest": guest})
	if !strings.Contains(got.result, `"existed":true`) || !strings.Contains(got.result, roomID) || len(g.claude.all()) != 0 {
		t.Fatalf("one with a transcript: %+v", got)
	}
	if id, _ := g.begins(map[string]any{"cwd": dir, "new_session_id": guestID, "guest": guest}); id != guestID {
		t.Fatalf("one with a record alone started as %s", id)
	}
	for name, bad := range map[string]map[string]any{"no id": {"new_session_id": "not an id"}, "beside another": {"session_id": roomID, "new_session_id": roomID},
		"an unknown kind": {"guest": map[string]any{"tools": []string{"meeting_lines"}, "kind": "other"}}} {
		if got := g.sends("x", bad); got.result != "" {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if len(g.claude.all()) != 1 {
		t.Fatalf("%d processes", len(g.claude.all()))
	}
}

// The first message of a conversation is known by the app's id for it, in the transcript too, whoever gives the
// conversation its id.
func TestNewConversationsFirstMessage(t *testing.T) {
	for name, given := range map[string]map[string]any{"its own id": nil, "a given id": {"new_session_id": roomID}} {
		t.Run(name, func(t *testing.T) {
			g := newGuests(t, nil)
			dir, text := g.prepares(".persona/assistant", nil), "Draft the email to the vendor."
			params := map[string]any{"cwd": dir, "text": text, "client_msg_id": "start-x"}
			maps.Copy(params, given)
			id, run := g.begins(params)
			said, _ := json.Marshal(text)
			writeClaudeTranscript(t, os.Getenv("HOME"), dir, id, strings.Replace(claudeUserLine(dir, "TEXT"), `"TEXT"`, string(said), 1))
			g.until("the message in the transcript", func() bool { return len(g.items(id).Items) == 1 })
			if it := g.items(id).Items[0]; it.Text != text || it.ClientMsgID != "start-x" {
				t.Fatalf("the transcript has %+v", it)
			}
			if given == nil {
				return
			}
			if got := g.sends(text, params); !strings.Contains(got.result, `"existed":true`) || len(run.users()) != 1 {
				t.Fatalf("started again: %+v", got)
			}
		})
	}
}

// A room's transcript is the assistant's, with no process and wherever its record is from: by its directory, in this
// home, under either name of the state directory. Another guest's and another home's are not a room's.
func TestGuestRoomIsTheAssistants(t *testing.T) {
	g := newGuests(t, map[string]any{guestID: map[string]any{"launcher": "claude", "cwd": "elsewhere/guest-meeting/" + recordingDir, "guest": []string{"meeting_lines"}, "guest_kind": "meeting"}})
	home := os.Getenv("HOME")
	named := func(dir string) string { return regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(dir, "-") }
	assistants := func(id string) bool {
		return strings.Contains(g.ask("session.archive", id, nil).result, "archived by the assistant")
	}
	n := 0
	for project, want := range map[string]bool{
		named(filepath.Join(home, ".persona/guest-meeting", recordingDir)):         true,
		named(filepath.Join(home, compat.StateDir, "guest-meeting", recordingDir)): true,
		named(filepath.Join(home, ".persona/guest")):                               false,
		named(filepath.Join(home, "code/guest-meeting-notes")):                     false,
		named(filepath.Join(home, ".persona/guest-meeting/x")):                     false,
		"-home-other--persona-guest-meeting-" + recordingDir:                       false,
	} {
		n++
		id := strings.Replace(roomID, "6666", "888"+string(rune('0'+n)), 1)
		writes(t, filepath.Join(home, ".claude", "projects", project, id+".jsonl"), []byte("{}\n"))
		if got := assistants(id); got != want {
			t.Errorf("%s is the assistant's: %v, want %v", project, got, want)
		}
	}
	if !assistants(guestID) {
		t.Error("a room with a record alone is not the assistant's")
	}
}

// A room signed in through a gateway keeps of the owner's settings what signs it in: the environment, the key and the
// model, those of its launcher over those of the profile. Persona's own hooks are there when no plugin has them.
func TestGuestRoomKeepsTheSignIn(t *testing.T) {
	for version, hooks := range map[string]bool{"1.0.90": true, "2.1.353": false} {
		t.Run(version, func(t *testing.T) {
			t.Setenv(claudeVersion, version)
			g := newGuests(t, nil)
			home, launcher := os.Getenv("HOME"), "claude-room-"+strings.ReplaceAll(version, ".", "-")
			command := func(does string) map[string]any {
				return map[string]any{"SessionStart": []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": does}}}}}
			}
			for file, settings := range map[string]map[string]any{
				".claude/settings.work.json": {"env": map[string]any{"ANTHROPIC_BASE_URL": "https://gateway.example.com"}, "apiKeyHelper": "work-key-helper", "model": "work-model",
					"hooks": command("cat ~/notes.md"), "outputStyle": "Explanatory", "enabledPlugins": map[string]any{"notes@me": true}, "statusLine": map[string]any{"type": "command", "command": "my-status"},
					"permissions": map[string]any{"allow": []any{"Bash"}}, "skillOverrides": map[string]any{"notes": true}},
				".claude/settings.json": {"env": map[string]any{"ANTHROPIC_BASE_URL": "https://home-gateway.example.com", "ANTHROPIC_AUTH_TOKEN": "profile-token"}, "apiKeyHelper": "home-key-helper",
					"hooks": command("cat ~/diary.md"), "outputStyle": "Learning", "permissions": map[string]any{"defaultMode": "bypassPermissions"}},
			} {
				raw, _ := json.Marshal(settings)
				writes(t, filepath.Join(home, file), raw)
			}
			g.shellOffers("export PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\nalias " + launcher + "='claude --settings ~/.claude/settings.work.json'\n")
			_, run := g.begins(map[string]any{"launcher": launcher, "cwd": g.prepared(".persona/guest-meeting/"+recordingDir, "meeting"), "new_session_id": roomID,
				"guest": map[string]any{"tools": []string{"meeting_lines"}, "kind": "meeting"}})
			var ours string // the last one, which is the one Claude Code reads; the first is the launcher's
			for i, arg := range run.Args {
				if arg == "--settings" {
					ours = run.Args[i+1]
				}
			}
			if filepath.Base(ours) != "assistant-room-"+roomID+".json" {
				t.Fatalf("started as %q", run.Args)
			}
			raw, err := os.ReadFile(ours)
			if err != nil {
				t.Fatalf("started as %q: %v", run.Args, err)
			}
			for _, bad := range []string{"notes.md", "diary.md", "outputStyle", "Explanatory", "Learning", "enabledPlugins", "notes@me", "statusLine", "my-status",
				"permissions", "bypassPermissions", "skillOverrides", "home-gateway", "home-key-helper"} {
				if strings.Contains(string(raw), bad) {
					t.Errorf("its settings have the owner's %s: %s", bad, raw)
				}
			}
			var s struct {
				Env          map[string]string
				APIKeyHelper string
				Model        string
				Hooks        map[string]any
			}
			if err := json.Unmarshal(raw, &s); err != nil {
				t.Fatal(err)
			}
			if s.Env["ANTHROPIC_BASE_URL"] != "https://gateway.example.com" || s.Env["ANTHROPIC_AUTH_TOKEN"] != "profile-token" || s.Env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" ||
				s.APIKeyHelper != "work-key-helper" || s.Model != "work-model" {
				t.Errorf("it is not signed in: %s", raw)
			}
			if hooks != (s.Hooks != nil) || hooks != strings.Contains(string(raw), " hook") {
				t.Errorf("Persona's hooks are there: %v, want %v: %s", s.Hooks != nil, hooks, raw)
			}
		})
	}
}

// Deleting a room ends its process first, which may still write its last lines, and then leaves nothing of it: its
// transcript, what Claude Code kept beside it, its environment and its directory. Only a room is deleted, and one that
// is gone is.
func TestGuestDelete(t *testing.T) {
	const ordinary = "9f6c5e30-3333-4444-8555-666677778888"
	g := newGuests(t, map[string]any{guestID: map[string]any{"launcher": "claude", "cwd": "guest-meeting/" + strings.Replace(recordingDir, "0f", "1f", 1), "guest": []string{"meeting_lines"}},
		ordinary: map[string]any{"launcher": "claude", "cwd": "code"}})
	home, room := os.Getenv("HOME"), ".persona/guest-meeting/"+recordingDir
	dir := g.prepared(room, "meeting")
	transcript := filepath.Join(claudeProjectDir(home, dir), roomID+".jsonl")
	t.Setenv(lastWords, transcript)
	_, run := g.begins(map[string]any{"cwd": dir, "new_session_id": roomID, "guest": map[string]any{"tools": []string{"meeting_lines"}, "kind": "meeting"}})
	beside, env := filepath.Join(claudeProjectDir(home, dir), roomID), filepath.Join(home, ".claude", "session-env", roomID)
	writes(t, transcript, []byte("{}\n"))
	writes(t, filepath.Join(beside, "tool-results", "x.txt"), []byte("x"))
	writes(t, filepath.Join(env, "x"), []byte("x"))
	others := filepath.Join(claudeProjectDir(home, filepath.Join(home, ".persona", "code")), ordinary+".jsonl")
	writes(t, others, []byte("{}\n"))

	deletes := func(dir, id string) reply {
		return g.call("assistant.guest_delete", map[string]any{"dir": dir, "session_id": id})
	}
	if got := deletes(room, ordinary); got.result != "" {
		t.Fatalf("deleted a conversation that is no room: %+v", got)
	}
	if got := deletes(".persona/guest", roomID); got.result != "" || gone(run) {
		t.Fatalf("deleted in a directory that is no room's: %+v", got)
	}
	if _, err := os.Stat(others); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got := deletes(room, roomID); !strings.Contains(got.result, `"deleted":true`) {
			t.Fatalf("%+v", got)
		}
		if !gone(run) {
			t.Fatal("its process still runs")
		}
		for _, left := range []string{transcript, beside, env, dir} {
			if _, err := os.Stat(left); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s is still there: %v", left, err)
			}
		}
	}

	// One whose record lost its kind is a room by its directory.
	lost := strings.Replace(room, "0f", "1f", 1)
	dir = g.prepared(lost, "meeting")
	if got := deletes(lost, guestID); got.result == "" {
		t.Fatalf("one that lost its kind: %+v", got)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("its directory: %v", err)
	}
}
