package sessionops_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
)

// confinedTo is the environment variable that tells a process which directories the operating system lets it write.
const confinedTo = "PERSONA_TEST_CONFINED_TO"

// confine is the program the node puts before a CLI it confines. It confines nothing here: it tells the CLI where it may
// write and becomes it.
func confine(args []string) int {
	if len(args) < 3 || args[1] != "--" {
		return 1
	}
	return execProcess(args[2], args[2:], append(os.Environ(), confinedTo+"="+args[0]))
}

// confinesWrites has this computer able to confine what a process writes, whatever its kernel.
func confinesWrites(t *testing.T) {
	t.Helper()
	t.Cleanup(ossandbox.SetSupportedForTest(func() bool { return true }))
}

// mayWrite says whether the operating system lets the process write in dir.
func (l launched) mayWrite(dir string) bool {
	if runtime.GOOS != "linux" { // the profile there is not read back
		return true
	}
	var roots []string
	_ = json.Unmarshal([]byte(l.env(confinedTo)), &roots)
	return slices.Contains(roots, dir)
}

// manager is what the manager says of the write boundary, and what it was asked about it.
type manager struct {
	mu     sync.Mutex
	policy any // proto.AssistantLark, or the error it fails with
	allow  bool
	cards  []proto.Interaction
}

func (m *manager) asked() []proto.Interaction {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.cards)
}

// allows is what the user answers every card with.
func (m *manager) allows(yes bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.allow = yes
}

func (m *manager) says(policy any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.policy = policy
}

var errAway = errors.New("the manager cannot answer now")

// managed is a manager that tells where the main conversation may write. It has not said so yet.
func (n *testNode) managed() *manager {
	m := &manager{policy: errAway}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.answers = func(method string, params json.RawMessage) (any, bool) {
		m.mu.Lock()
		defer m.mu.Unlock()
		switch method {
		case "assistant.lark":
			return m.policy, true
		case "assistant.model":
			if m.policy == errAway {
				return errAway, true
			}
		case "interaction.create":
			var asked struct {
				Interaction proto.Interaction `json:"interaction"`
			}
			_ = json.Unmarshal(params, &asked)
			m.cards = append(m.cards, asked.Interaction)
			return proto.Resolution{Allow: proto.Bool(m.allow)}, true
		}
		return nil, false
	}
	return m
}

// sets has the manager say this boundary, and the node read it.
func (n *testNode) sets(m *manager, policy proto.AssistantWriteBoundary) {
	n.t.Helper()
	m.says(proto.AssistantLark{WriteBoundary: policy})
	n.must("assistant.lark.invalidate", map[string]any{})
}

// boundary is sets on a manager of its own.
func (n *testNode) boundary(policy proto.AssistantWriteBoundary) { n.sets(n.managed(), policy) }

var (
	noBoundary = proto.AssistantWriteBoundary{Mode: proto.AssistantWriteOff}
	enforced   = proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}
	confirmed  = proto.AssistantWriteBoundary{Mode: proto.AssistantWriteConfirm}
)

// sandboxed is a boundary the operating system holds the process to as well.
func sandboxed(mode proto.AssistantWriteMode, roots ...string) proto.AssistantWriteBoundary {
	return proto.AssistantWriteBoundary{Mode: mode, OSSandbox: true, WritableRoots: roots}
}

// mainAsks is a message to the main conversation, which does not run without asking.
func mainAsks(more ...map[string]any) map[string]any {
	params := map[string]any{"is_main": true}
	maps.Copy(params, asksFirst)
	for _, m := range more {
		maps.Copy(params, m)
	}
	return params
}

// verdict is what the node answers a hook with.
type verdict struct{ decision, reason, whole string }

func (v verdict) refused() bool { return v.decision == "deny" }

// delegates says the refusal tells the conversation to hand the work to a task.
func (v verdict) delegates() bool { return v.refused() && strings.Contains(v.reason, "task_plan") }

// unverified says the refusal is for want of a policy to go by.
func (v verdict) unverified(t *testing.T) bool {
	return v.refused() && v.reason == i18n.T(i18n.From(t.Context()), "node-write-boundary.policy_unknown")
}

// toolCall is a tool a conversation is about to use in dir. vouched is the word of a process started with the boundary.
type toolCall struct {
	id, dir, tool string
	input         map[string]any
	mode          string
	vouched       bool
}

// hooked is the node's answer to the hook that tells it.
func (n *testNode) hooked(call toolCall) verdict {
	n.t.Helper()
	event, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "session_id": call.id, "cwd": call.dir, "tool_name": call.tool,
		"tool_use_id": "call_write", "tool_input": call.input, "permission_mode": call.mode})
	line := n.dial(nodeclient.Request{Kind: "hook", Input: event, Attempt: nodeclient.NewAttempt(), WriteBoundary: call.vouched})
	var answer struct {
		Output json.RawMessage `json:"output"`
	}
	var output struct {
		Specific struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if json.Unmarshal(line, &answer) != nil {
		n.t.Fatalf("the hook was answered %s", line)
	}
	_ = json.Unmarshal(answer.Output, &output)
	return verdict{output.Specific.Decision, output.Specific.Reason, string(answer.Output)}
}

const goesOn = `{"continue":true}` // the answer that says nothing of the call

// hook is a call of the conversation's own, which runs without asking.
func (c *talks) hook(dir, tool string, input map[string]any) verdict {
	c.t.Helper()
	return c.hooked(toolCall{id: c.id, dir: dir, tool: tool, input: input, mode: proto.ModeBypass})
}

func command(line string) map[string]any { return map[string]any{"command": line} }
func file(path string) map[string]any    { return map[string]any{"file_path": path} }

// The main conversation writes in its own directory and its memory. A write anywhere else is refused before its mode has
// a say, by path, through a link, or by a shell nobody confines. A shell the operating system confines goes on, until the
// policy lets it write in fewer places than the process may. With the boundary off, and for another conversation, the
// hook says what it said before there was one.
func TestWriteBoundaryOfTheMainClaude(t *testing.T) {
	confinesWrites(t)
	n := startNode(t, nil)
	n.configure()
	manager := n.managed()
	n.sets(manager, enforced)
	c := n.talk("claude", n.prepares(".persona/assistant", []string{}))
	repo := t.TempDir()
	if err := os.Symlink(repo, filepath.Join(c.dir, "out")); err != nil {
		t.Fatal(err)
	}
	c.says("hello", mainAsks())
	for tool, line := range map[string]string{"Bash": "echo x > " + filepath.Join(repo, "a.cc"), "PowerShell": "Set-Content -Path a.txt -Value x"} {
		if got := c.hook(repo, tool, command(line)); !got.delegates() {
			t.Fatalf("an unconfined %s: %s", tool, got.whole)
		}
	}

	a, b := t.TempDir(), t.TempDir()
	n.sets(manager, sandboxed(proto.AssistantWriteEnforce, a, b))
	if run := c.says("confined", mainAsks()); !run.mayWrite(a) || !run.mayWrite(b) || !run.mayWrite(c.dir) || runtime.GOOS == "linux" && run.mayWrite(repo) {
		t.Fatalf("the process may write in %s", run.env(confinedTo))
	}
	if got := c.hook(repo, "Bash", command("git clone ./repo ./copy")); got.refused() {
		t.Fatalf("a confined Bash: %s", got.whole)
	}
	if got := c.hook(repo, "PowerShell", command("Get-Location")); got.whole != goesOn {
		t.Fatalf("a confined PowerShell: %s", got.whole)
	}
	n.sets(manager, sandboxed(proto.AssistantWriteEnforce, a))
	for tool, line := range map[string]string{"Bash": "git clone ./repo ./copy", "PowerShell": "Get-Location"} {
		if got := c.hook(repo, tool, command(line)); !got.refused() {
			t.Fatalf("%s, confined to more than the policy allows: %s", tool, got.whole)
		}
	}
	if asked := manager.asked(); len(asked) != 0 {
		t.Fatalf("an enforced boundary asked the user: %+v", asked)
	}
	n.sets(manager, sandboxed(proto.AssistantWriteConfirm, a))
	if got := c.hook(repo, "Bash", command("git status")); !got.refused() || len(manager.asked()) != 1 {
		t.Fatalf("a boundary to confirm, the shell confined to more: %s, %d cards", got.whole, len(manager.asked()))
	}

	n.sets(manager, enforced)
	for _, w := range []struct {
		tool, path string
		allowed    bool
	}{
		{"edit_file", filepath.Join(repo, "a.cc"), false},
		{"edit_file", "out/a.cc", false},
		{"Edit", filepath.Join(c.dir, "notes.md"), true},
		{"Edit", "memory/notes.md", true},
	} {
		if got := c.hook(c.dir, w.tool, file(w.path)); w.allowed && got.decision != "allow" || !w.allowed && !got.delegates() {
			t.Errorf("%s %s: %s", w.tool, w.path, got.whole)
		}
	}
	if got := c.hook(c.dir, "mcp__larkx__larkx_send", map[string]any{"text": "hello"}); got.refused() || len(manager.asked()) != 1 {
		t.Fatalf("a connector's tool: %s, %d cards", got.whole, len(manager.asked()))
	}
	n.sets(manager, noBoundary)
	if got := c.hook(repo, "Edit", file(filepath.Join(repo, "a.cc"))); got.refused() {
		t.Fatalf("Edit with the boundary off: %s", got.whole)
	}
	if got := c.hook(repo, "PowerShell", command("Set-Content -Path a.txt -Value x")); got.whole != goesOn {
		t.Fatalf("PowerShell with the boundary off: %s", got.whole)
	}

	n.sets(manager, enforced)
	other := *c
	other.id = ""
	other.says("another conversation", asksFirst)
	if got := other.hook(repo, "Edit", file("code.go")); got.whole != "null" && got.whole != "" {
		t.Fatalf("Edit of another conversation: %s", got.whole)
	}
}

// matchers is which tools the Claude process asks the node about before it uses them: by the plugins it was started
// with, then by its settings.
func (l launched) matchers(t *testing.T) []string {
	t.Helper()
	var out []string
	from := func(raw []byte) {
		var file struct {
			Hooks map[string][]struct{ Matcher string }
		}
		if err := json.Unmarshal(raw, &file); err != nil {
			t.Fatal(err)
		}
		for _, h := range file.Hooks["PreToolUse"] {
			out = append(out, h.Matcher)
		}
	}
	for i, arg := range l.Args {
		if arg == "--plugin-dir" && i+1 < len(l.Args) {
			if raw, err := os.ReadFile(filepath.Join(l.Args[i+1], "hooks", "hooks.json")); err == nil {
				from(raw)
			}
		}
	}
	if settings := l.flag("--settings"); strings.HasPrefix(settings, "{") {
		from([]byte(settings))
	} else if settings != "" {
		raw, err := os.ReadFile(settings)
		if err != nil {
			t.Fatal(err)
		}
		from(raw)
	}
	return out
}

const writesMatcher = "^(Edit|Write|MultiEdit|NotebookEdit|edit_file|write_file|PowerShell)$"

// Only the main conversation's process asks about its writes, besides what every process asks about, and only with a
// boundary. It is started again when it is to be confined, not when a boundary to confirm becomes an enforced one.
func TestWriteBoundaryStartsTheMainClaude(t *testing.T) {
	t.Run("its hooks in a plugin", func(t *testing.T) { startsTheMainClaude(t) })
	t.Run("its hooks in the settings", func(t *testing.T) { // a Claude Code from before it could load them from a plugin
		t.Setenv(claudeVersion, "2.1.100")
		startsTheMainClaude(t)
	})
}

func startsTheMainClaude(t *testing.T) {
	confinesWrites(t)
	n := startNode(t, nil)
	n.configure()
	manager := n.managed()
	n.sets(manager, noBoundary)
	dir := n.prepares(".persona/assistant", []string{})
	c := n.talk("claude", dir)
	protected := func(run *cliRun) bool {
		return slices.Contains(run.matchers(t), writesMatcher) && run.env("PERSONA_MAIN_WRITE_BOUNDARY") == "1"
	}
	unprotected := func(run *cliRun) bool {
		return !slices.Contains(run.matchers(t), writesMatcher) && run.env("PERSONA_MAIN_WRITE_BOUNDARY") != "1"
	}
	before := c.says("no boundary", mainAsks())
	if !unprotected(before) {
		t.Fatalf("with the boundary off it asks about %q", before.matchers(t))
	}
	n.sets(manager, confirmed)
	first := c.says("a boundary to confirm", mainAsks())
	if got := first.matchers(t); first == before || !protected(first) || !slices.Equal(got, append(before.matchers(t), writesMatcher)) || !slices.Contains(got, "Bash") {
		t.Fatalf("with a boundary it asks about %q, before %q", got, before.matchers(t))
	}
	if got := before.matchers(t); slices.Contains(got, writesMatcher) {
		t.Fatalf("the settings of the others changed: %q", got)
	}
	n.sets(manager, enforced)
	if run := c.says("enforced", mainAsks()); run != first {
		t.Fatal("a boundary to confirm that is enforced now needs no new process")
	}
	n.sets(manager, sandboxed(proto.AssistantWriteEnforce))
	if run := c.says("confined", mainAsks()); run == first || !protected(run) || run.env(confinedTo) == unknownIn && runtime.GOOS == "linux" {
		t.Fatal("the process to be confined was not started again")
	}
	for name, more := range map[string]map[string]any{"another conversation": asksFirst, "an Inbox conversation": mainAsks(map[string]any{"origin": "inbox"})} {
		other := *c
		other.id = ""
		if run := other.says(name, more); !unprotected(run) || run.env(confinedTo) != unknownIn {
			t.Errorf("%s asks about %q", name, run.matchers(t))
		}
	}
}

const applyPatch = "apply_patch" // the tool Codex edits files with

// patch is an edit Codex makes to one file.
func patch(path string) string {
	return "*** Begin Patch\n*** Add File: " + path + "\n+content\n*** End Patch"
}

// codexMain is the main conversation on Codex, its turn running.
type codexMain struct {
	*testNode
	manager *manager
	codex   *codexCLI
	run     *cliRun
	id      string
	dir     string
	calls   int
}

func (n *testNode) codexMain(m *manager) *codexMain {
	n.t.Helper()
	c := &codexMain{testNode: n, manager: m, codex: n.installCodex(), dir: startAssistantDir()}
	thread := threadAt(writeRollout(n.t, n.codexHome, codexThread, c.dir))
	c.codex.finds("thread/start", thread)
	c.codex.finds("thread/resume", thread)
	c.begins("hello")
	return c
}

// begins sends a message, whose turn runs.
func (c *codexMain) begins(text string) {
	c.t.Helper()
	before := c.codex.count("turn/start")
	params := mainAsks(map[string]any{"launcher": "codex", "cwd": c.dir, "text": text, "origin_known": true})
	c.id = startAssistantReplyOf(c.t, c.ask("assistant.send", c.id, params)).SessionID
	c.until("the turn of "+text, func() bool { return c.codex.count("turn/start") == before+1 })
	c.run = c.codex.last()
}

// again ends the turn and begins another one.
func (c *codexMain) again(text string) {
	c.t.Helper()
	c.codex.ends("turn-1", "completed")
	c.until("the turn's end", func() bool { s := c.row(c.id).Status; return s == proto.StatusDone || s == proto.StatusIdle })
	c.begins(text)
}

// preTool is the node's answer to the write hook Codex runs before a tool.
func (c *codexMain) preTool(thread, tool, line string) nodeclient.CodexBoundaryReply {
	c.t.Helper()
	c.calls++
	return c.preToolAs(thread, tool, line, fmt.Sprintf("call-%d", c.calls))
}

func (c *codexMain) preToolAs(thread, tool, line, use string) nodeclient.CodexBoundaryReply {
	c.t.Helper()
	body, _ := json.Marshal(map[string]any{"Session": thread, "Turn": "turn-1", "Cwd": c.dir, "Tool": tool, "ToolUse": use, "Input": command(line)})
	got := c.dial(nodeclient.Request{Kind: nodeclient.CodexBoundaryKind, SessionID: c.run.boundaryKey(), Input: body})
	var reply nodeclient.CodexBoundaryReply
	if json.Unmarshal(got, &reply) != nil || !reply.Known() {
		c.t.Fatalf("the write hook was answered %s", got)
	}
	return reply
}

// edits is Codex saying which files an edit is to change, and asking whether it may.
func (c *codexMain) edits(request int, item string, paths ...string) string {
	c.t.Helper()
	changes := make([]map[string]any, 0, len(paths))
	for _, path := range paths {
		changes = append(changes, map[string]any{"path": path, "kind": map[string]any{"type": "add"}, "diff": "+content"})
	}
	c.codex.tells("item/started", map[string]any{"turnId": "turn-1", "item": map[string]any{"type": "fileChange", "id": item, "status": "inProgress", "changes": changes}})
	reply := c.codex.answered(request, "item/fileChange/requestApproval", map[string]any{"turnId": "turn-1", "itemId": item, "cwd": c.dir})
	var decided struct {
		Decision string `json:"decision"`
	}
	_ = json.Unmarshal(reply.Result, &decided)
	return decided.Decision
}

// Codex runs the main conversation only with its write hook loaded and trusted, beside what every conversation gets.
func TestWriteBoundaryHookCodexTrusts(t *testing.T) {
	quietSkills(t)
	t.Run("off", func(t *testing.T) {
		n := startNode(t, nil)
		n.configure()
		manager := n.managed()
		n.sets(manager, noBoundary)
		c := n.codexMain(manager)
		if starts := c.codex.got("thread/start"); c.run.boundaryKey() != "" || c.codex.count("hooks/list") != 0 || len(starts) != 1 || strings.Contains(starts[0], "hooks.state") {
			t.Fatalf("the process has a write hook: %q %s", c.run.Args, starts)
		}
	})
	t.Run("trusted", func(t *testing.T) {
		n := startNode(t, nil)
		n.configure()
		manager := n.managed()
		n.sets(manager, enforced)
		c := n.codexMain(manager)
		starts := c.codex.got("thread/start")
		lists := slices.DeleteFunc(c.codex.got("hooks/list"), func(params string) bool { return strings.Contains(params, `"cwds":[]`) }) // not about this hook
		if len(lists) < 2 || strings.Contains(lists[0], "threadId") || !strings.Contains(lists[1], codexThread) || len(starts) != 1 {
			t.Fatalf("lists of hooks %s, %d threads", lists, len(starts))
		}
		for _, part := range []string{`"mcp_servers.persona.command"`, `"hooks.state":{"here":{"trusted_hash":"sha256:sample"}}`, `"approvalPolicy":"on-request"`} {
			if !strings.Contains(starts[0], part) {
				t.Errorf("the thread was started without %s: %s", part, starts[0])
			}
		}
	})
	t.Run("missing", func(t *testing.T) {
		n := startNode(t, nil)
		n.configure()
		n.sets(n.managed(), enforced)
		codex := n.installCodex()
		codex.finds("hooks/list", map[string]any{})
		got := n.call("assistant.send", mainAsks(map[string]any{"launcher": "codex", "cwd": startAssistantDir(), "text": "hello"}))
		if got.result != "" || codex.count("hooks/list") == 0 || codex.count("thread/start") != 0 {
			t.Fatalf("started without its write hook: %+v, %d threads", got, codex.count("thread/start"))
		}
	})
}

// Codex asks the node before each shell command and each edit. A write outside is refused, a shell only the operating
// system confines goes on, and what the user confirmed once is not asked again when Codex asks for its approval.
func TestWriteBoundaryOfTheMainCodex(t *testing.T) {
	quietSkills(t)
	confinesWrites(t)
	n := startNode(t, nil)
	n.configure()
	manager := n.managed()
	n.sets(manager, enforced)
	c := n.codexMain(manager)
	repo, a, b := t.TempDir(), t.TempDir(), t.TempDir()
	outside := filepath.Join(repo, "source.cc")
	refused := func(what string, got nodeclient.CodexBoundaryReply) {
		t.Helper()
		if got.Allowed() || !strings.Contains(got.Reason(), "task_plan") {
			t.Fatalf("%s: %+v", what, got)
		}
	}
	allowed := func(what string, got nodeclient.CodexBoundaryReply) {
		t.Helper()
		if !got.Allowed() {
			t.Fatalf("%s: %+v", what, got)
		}
	}
	refused("an edit outside", c.preTool(codexThread, applyPatch, patch(outside)))
	refused("an unconfined shell", c.preTool(codexThread, "Bash", "git clone https://example.com/repo"))
	if got := c.edits(2, "two-files", filepath.Join(c.dir, "notes.md"), filepath.Join(repo, "a.cc")); got != "decline" {
		t.Fatalf("an edit of two files, one of them outside: %q", got)
	}
	n.until("the turn to be told", func() bool {
		told := c.codex.got("turn/steer")
		return len(told) > 0 && strings.Contains(told[0], "task_plan")
	})
	if asked := manager.asked(); len(asked) != 0 {
		t.Fatalf("an enforced boundary asked the user: %+v", asked)
	}
	allowed("its own notes", c.preTool(codexThread, applyPatch, patch("memory/notes.md")))
	if got := c.preTool("another-thread", "Bash", "git status"); got.Allowed() {
		t.Fatalf("a hook of another thread: %+v", got)
	}

	n.sets(manager, sandboxed(proto.AssistantWriteEnforce, a, b))
	c.again("confined")
	if !c.run.mayWrite(a) || !c.run.mayWrite(b) || runtime.GOOS == "linux" && c.run.mayWrite(repo) {
		t.Fatalf("the process may write in %s", c.run.env(confinedTo))
	}
	allowed("a confined shell", c.preTool(codexThread, "Bash", "git status"))
	n.sets(manager, sandboxed(proto.AssistantWriteEnforce, a))
	refused("a shell confined to more than the policy allows", c.preTool(codexThread, "Bash", "git status"))
	n.sets(manager, sandboxed(proto.AssistantWriteConfirm, a))
	if got := c.preTool(codexThread, "Bash", "git status"); got.Allowed() || len(manager.asked()) != 1 {
		t.Fatalf("the same with a boundary to confirm: %+v, %d cards", got, len(manager.asked()))
	}
	n.sets(manager, sandboxed(proto.AssistantWriteEnforce, a))
	c.again("confined to fewer")
	allowed("a shell confined to what the policy allows", c.preTool(codexThread, "Bash", "git status"))

	n.sets(manager, confirmed)
	manager.allows(true)
	before := len(manager.asked())
	allowed("an edit the user confirms", c.preToolAs(codexThread, applyPatch, patch(outside), "confirmed-edit"))
	got, cards := c.edits(6, "confirmed-edit", outside), manager.asked()[before:]
	if got != "accept" || len(cards) != 1 || len(cards[0].AlwaysKeys) != 0 {
		t.Fatalf("the approval of the confirmed edit: %q, cards %+v", got, cards)
	}
	n.sets(manager, noBoundary)
	allowed("an edit outside with the boundary off", c.preTool(codexThread, applyPatch, patch(outside)))
}

// A launcher whose own settings switch the hooks off cannot hold the main conversation to its boundary: it is not
// started. It runs with the boundary off.
func TestWriteBoundaryRefusedByTheSettings(t *testing.T) {
	quietSkills(t)
	n := startNode(t, nil)
	n.configure()
	manager := n.managed()
	n.sets(manager, enforced)
	c := n.talk("claude", n.prepares(".persona/assistant", []string{}))
	c.launcher = "claude-quiet"
	fakeexe.WriteMode(t, filepath.Join(os.Getenv("HOME"), ".local", "bin", c.launcher), "#!/bin/sh\nexec claude --settings '{\"disableAllHooks\":true}' \"$@\"\n", 0o700)
	if got := c.sends("hello", mainAsks()); !strings.Contains(got.message, "prevent the write boundary hook") || len(c.cli.all()) != 0 {
		t.Fatalf("started without its write hook: %+v", got)
	}
	n.sets(manager, noBoundary)
	c.says("hello", mainAsks())
}
