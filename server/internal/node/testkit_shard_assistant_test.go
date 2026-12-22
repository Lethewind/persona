package node

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
	"github.com/nwverse/persona/server/internal/transcript"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// Universal assistant helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

func askCall(id, toolUse, input string) string {
	return `{"type":"assistant","uuid":"a-` + toolUse + `","timestamp":"2026-11-04T09:00:09Z","sessionId":"` + id + `","message":{"role":"assistant",` +
		`"content":[{"type":"tool_use","id":"` + toolUse + `","name":"AskUserQuestion","input":` + input + `}]}}`
}

// multiAsk is an AskUserQuestion of four questions, one of them multi-select, the shape Claude Code writes (made-up
// words, the keys in the order the desktop app's Claude Code writes them).
const multiAsk = `{"questions":[` +
	`{"header":"Source","multiSelect":false,"options":[{"description":"The app's own setting","label":"App"},{"description":"The account's","label":"Account"}],"question":"Which setting wins?"},` +
	`{"header":"Folding","multiSelect":false,"options":[{"description":"One line","label":"Fold"},{"description":"All of it","label":"Expand"}],"question":"How are long rows shown?"},` +
	`{"header":"Badges","multiSelect":true,"options":[{"label":"Unread"},{"label":"Mentions"},{"label":"Drafts"}],"question":"Which counts show?"},` +
	`{"header":"Alerts","multiSelect":false,"options":[{"label":"Always"},{"label":"Never"}],"question":"Alert on a mention?"}]}`

func writePruneFile(t *testing.T, lines []string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), pruneID+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func refusalTurnLines(text string) []string {
	return []string{
		prunePrompt("u-r-"+text, text),
		pruningLine("system", `"subtype":"model_refusal_no_fallback"`),
		pruneSynthetic("e-r-"+text, `"error":"invalid_request",`,
			pruneText("API Error: Opus 5.5 can't help with this. Start a new session to continue.")),
	}
}

// overflowFixtureText is the exact production gateway fixture (#24951), used verbatim as a positive.
const overflowFixtureText = "prompt length 1202961 exceeds max length 1040384"

// withSubmitWindow shortens how long a send waits for the transcript to take its prompt, and how often it looks.
func withSubmitWindow(t *testing.T, window, poll time.Duration) {
	w, p := submitWindow, submitPoll
	submitWindow, submitPoll = window, poll
	t.Cleanup(func() { submitWindow, submitPoll = w, p })
}

// withSubmitGrace shortens how long a prompt may sit in the box before Enter is pressed for it.
func withSubmitGrace(t *testing.T, grace time.Duration) {
	g := submitGrace
	submitGrace = grace
	t.Cleanup(func() { submitGrace = g })
}

// cachedSessions is the list built from the last look at herdr (what pushes carry), asking herdr nothing.
func cachedSessions(n *Node) []proto.Session { return n.sessionList(context.Background(), false) }

func decodeSessions(t *testing.T, v any) []proto.Session {
	t.Helper()
	b, _ := json.Marshal(v)
	var list []proto.Session
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	return list
}

// listSessions is sessions.list: a fresh look at herdr and the sessions it gives.
func listSessions(t *testing.T, n *Node) []proto.Session {
	t.Helper()
	res, err := request(t, n, "sessions.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	return decodeSessions(t, res["sessions"])
}

// withFirstPromptWaits shortens how long a start waits for its first message to reach the transcript, and for the
// input box to come back before typing it again (firstprompt.go).
func withFirstPromptWaits(t *testing.T, wait, recover time.Duration) {
	oldWait, oldRecover, oldPoll := firstPromptWait, firstPromptRecover, firstPromptPoll
	firstPromptWait, firstPromptRecover, firstPromptPoll = wait, recover, 20*time.Millisecond
	t.Cleanup(func() { firstPromptWait, firstPromptRecover, firstPromptPoll = oldWait, oldRecover, oldPoll })
}

// bgTranscript writes a Claude transcript with a title and one exchange, padded past what the offline list skips.
func bgTranscript(t *testing.T, home, cwd, id, title string) string {
	t.Helper()
	return writeTranscript(t, home, cwd, id, time.Now(),
		`{"type":"ai-title","aiTitle":"`+title+`","sessionId":"`+id+`"}`,
		`{"type":"user","uuid":"u1","timestamp":"2026-11-04T09:00:00Z","cwd":"`+cwd+`","sessionId":"`+id+`","message":{"role":"user","content":"deploy it"}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-11-04T09:00:05Z","sessionId":"`+id+`","message":{"role":"assistant","content":[{"type":"text","text":"on it"}]}}`,
		strings.Repeat(" ", 4096))
}

const pruneID = "11111111-2222-3333-4444-555555555555"

// modeTranscript is session sidA's transcript, its user line in permission mode mode, under cwd.
func modeTranscript(t *testing.T, home, cwd, mode string) string {
	t.Helper()
	c, _ := json.Marshal(cwd)
	return writeTranscript(t, home, cwd, sidA, time.Now(),
		`{"type":"user","uuid":"u1","timestamp":"2026-11-16T03:00:00Z","cwd":`+string(c)+`,"sessionId":"`+sidA+`","permissionMode":"`+mode+`","message":{"role":"user","content":"deploy it"}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-11-16T03:00:05Z","sessionId":"`+sidA+`","message":{"role":"assistant","content":[{"type":"text","text":"on it"}]}}`,
		strings.Repeat(" ", 4096))
}

// writeTranscript writes ~/.claude/projects/<cwd as claude names it>/<id>.jsonl with lines, modified at mtime.
func writeTranscript(t *testing.T, home, cwd, id string, mtime time.Time, lines ...string) string {
	t.Helper()
	dir := filepath.Join(home, ".claude", "projects", nonAlnum.ReplaceAllString(cwd, "-"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return p
}

func ids(list []proto.Session) []string {
	var out []string
	for _, s := range list {
		out = append(out, s.SessionID)
	}
	sort.Strings(out)
	return out
}

func byID(list []proto.Session) map[string]proto.Session {
	m := map[string]proto.Session{}
	for _, s := range list {
		m[s.SessionID] = s
	}
	return m
}

const (
	sidA = "0d000000-0000-4000-8000-00000000000a"
	sidB = "0d000000-0000-4000-8000-00000000000b"
	sidC = "0d000000-0000-4000-8000-00000000000c"

	// a compatible CLI thread ids (placeholders).
	thread1 = "0f000000-0000-4000-8000-000000000001"
	thread2 = "0f000000-0000-4000-8000-000000000002"
	thread3 = "0f000000-0000-4000-8000-000000000003"
)

// W10-1e1: shared cluster fixtures/helpers referenced across shard boundaries or by untagged
// tests. Moved here (not copied) from the cluster test files; every shard compiles this file.

func pruneText(s string) string { return `[{"type":"text","text":` + quote(s) + `}]` }

func pruneSynthetic(uuid, extra, content string) string {
	return pruningLine("assistant", `"uuid":"`+uuid+`"`, extra,
		`"message":{"role":"assistant","model":"<synthetic>","content":`+content+`}`)
}

func prunePrompt(uuid, text string) string {
	return pruningLine("user", `"uuid":"`+uuid+`"`, `"message":{"role":"user","content":`+quote(text)+`}`)
}

func pruningLine(typ string, extra ...string) string {
	parts := []string{`"type":"` + typ + `"`}
	for _, e := range extra {
		if e = strings.TrimSuffix(e, ","); e != "" {
			parts = append(parts, e)
		}
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// waitPolling waits until the node has the plugin's poll waiting.
func waitPolling(t *testing.T, n *Node, session string) {
	t.Helper()
	waitFor(t, "the plugin's poll", func() bool {
		n.ccPlugins.Mu.Lock()
		defer n.ccPlugins.Mu.Unlock()
		s := n.ccPlugins.Sessions[session]
		return s != nil && s.Poll != nil
	})
}

func findTranscript(t *testing.T, home, id string) string {
	t.Helper()
	found, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", id+".jsonl"))
	if len(found) != 1 {
		t.Fatalf("transcript of %s: %v", id, found)
	}
	return found[0]
}

// --- W10-1e3 assistant cluster shared helpers (Refs #33387) ---
// Moved from assistant*/guest* shard-tagged test files so every shard compiles them.

// stubStartMarks makes procStartMarkOf answer from marks ("" for a pid not in it: gone).
func stubStartMarks(t *testing.T, marks map[int]string) {
	t.Helper()
	was := procStartMarkOf
	t.Cleanup(func() { procStartMarkOf = was })
	procStartMarkOf = func(pid int) string { return marks[pid] }
}

type stdinBuf struct{ bytes.Buffer }

func (*stdinBuf) Close() error { return nil }

func controlTranscript(t *testing.T, f *cliFixture, id string) {
	t.Helper()
	// The fake claude emits events without writing a transcript. Give session listing the same
	// transcript presence it has in production; saved settings must override even old transcript metadata.
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.n.mu.Lock()
	f.n.paths[id] = path
	f.n.mu.Unlock()
}

// driftLines is a Claude transcript that starts in start and goes on in later after a `cd`, as Claude Code writes
// it, padded past the offline scan's smallest transcript.
func driftLines(start, later string) string {
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	return strings.Join([]string{
		`{"type":"user","uuid":"u1","timestamp":"2026-11-09T01:00:00Z","cwd":` + q(start) + `,"message":{"role":"user","content":"look at the skill"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","timestamp":"2026-11-09T01:00:02Z","cwd":` + q(start) + `,"message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"cd ` + later + `"}}]}}`,
		`{"type":"user","uuid":"u2","parentUuid":"a1","timestamp":"2026-11-09T01:00:03Z","cwd":` + q(later) + `,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":""}]}}`,
		`{"type":"assistant","uuid":"a2","parentUuid":"u2","timestamp":"2026-11-09T01:00:05Z","cwd":` + q(later) + `,"message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`,
		strings.Repeat(" ", 4096),
	}, "\n") + "\n"
}

// writeDrift writes driftLines(start, later) as session id under the projects directory Claude Code keeps for start.
func writeDrift(t *testing.T, home, id, start, later string) string {
	t.Helper()
	dir := filepath.Join(home, ".claude", "projects", nonAlnum.ReplaceAllString(start, "-"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, []byte(driftLines(start, later)), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

type emptyStartInput struct {
	Type    string `json:"type"`
	Message struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
}

func emptyStartUserInputs(t *testing.T, stdin string) []emptyStartInput {
	t.Helper()
	var inputs []emptyStartInput
	for line := range strings.SplitSeq(strings.TrimSpace(stdin), "\n") {
		if line == "" {
			continue
		}
		var input emptyStartInput
		if err := json.Unmarshal([]byte(line), &input); err != nil {
			t.Fatal(err)
		}
		if input.Type == "user" {
			inputs = append(inputs, input)
		}
	}
	return inputs
}

// Answer the profile's sign-in check before a fake records a conversation start.
const fakeCLIAuthStatus = `case " $* " in
  *" auth status "*)
    printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-auth-argv"
    echo '{"loggedIn":true}'
    exit 0 ;;
esac
`

// fakeCLI is the machine's claude -p in cliTest: it appends its args to $CLI_FAKE_DIR/cli-argv and keeps its
// CLAUDE_CONFIG_DIR in cli-profile, keeps every stdin line in stdin.jsonl, answers control requests (an error from
// control-mode-error.json, control-model-error.json or control-effort-error.json, held while control-hold exists,
// after the lines in control-extra.jsonl, exiting at control-exit), and plays a fixed turn for each user message (no
// result while $CLI_FAKE_DIR/hold exists).
const fakeCLI = fakeCLIAuthStatus + `printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
printf '%s\n' "$CLAUDE_CONFIG_DIR" > "$CLI_FAKE_DIR/cli-profile"
echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$CLI_FAKE_DIR/stdin.jsonl"
  case "$line" in
    *'"type":"control_request"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      if [ -f "$CLI_FAKE_DIR/control-extra.jsonl" ]; then cat "$CLI_FAKE_DIR/control-extra.jsonl"; fi
      if [ -f "$CLI_FAKE_DIR/control-hold" ]; then
        printf '%s\n' "$id" > "$CLI_FAKE_DIR/control-waiting"
        while [ -f "$CLI_FAKE_DIR/control-hold" ]; do sleep 0.02; done
      fi
      if [ -f "$CLI_FAKE_DIR/control-exit" ]; then exit 0; fi
      case "$line" in
        *'"subtype":"set_permission_mode"'*|*'"subtype":"apply_flag_settings"'*|*'"subtype":"set_model"'*)
          case "$line" in
            *'"subtype":"set_permission_mode"'*) error_file="$CLI_FAKE_DIR/control-mode-error.json" ;;
            *'"subtype":"set_model"'*) error_file="$CLI_FAKE_DIR/control-model-error.json" ;;
            *) error_file="$CLI_FAKE_DIR/control-effort-error.json" ;;
          esac
          if [ -f "$error_file" ]; then
            printf '{"type":"control_response","response":{"subtype":"error","request_id":"%s","error":%s}}\n' "$id" "$(cat "$error_file")"
          else
            echo "{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":\"$id\"}}"
          fi ;;
        *) echo "{\"type\":\"control_response\",\"response\":{\"subtype\":\"error\",\"request_id\":\"$id\",\"error\":\"unsupported\"}}" ;;
      esac ;;
    *'"type":"user"'*)
      echo '{"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":5}}},"parent_tool_use_id":null}'
      echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hel"}},"parent_tool_use_id":null}'
      echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"lo"}},"parent_tool_use_id":null}'
      echo '{"type":"stream_event","event":{"type":"message_stop"},"parent_tool_use_id":null}'
      if [ ! -e "$CLI_FAKE_DIR/hold" ]; then echo '{"type":"result","subtype":"success","result":"hello"}'; fi ;;
  esac
done
`

type cliFixture struct {
	n   *Node
	fh  *fakeHub
	dir string // $CLI_FAKE_DIR
	log *syncBuffer
}

// cliTest is a node whose assistant conversations run fakeCLI as the machine's claude, with a fake hub.
func cliTest(t *testing.T) *cliFixture {
	return cliTestHome(t, fakeClaudeHome)
}

// cliTestBash runs a regression through the production bash fallback instead of skipping on a host without zsh.
func cliTestBash(t *testing.T) *cliFixture {
	return cliTestHome(t, fakeClaudeHomeBash)
}

func cliTestHome(t *testing.T, home func(*testing.T, string)) *cliFixture {
	t.Helper()
	home(t, fakeCLI)
	dir := t.TempDir()
	t.Setenv("CLI_FAKE_DIR", dir)
	n := codexTestNode(t)
	// Every conversation runs in a runner under the node data dir; use a short private directory so the runner's
	// unix socket paths fit (the default t.TempDir() name is long, #23124).
	nodeDir, err := os.MkdirTemp("", "pr4-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(nodeDir) })
	n.dir = nodeDir
	writeNodeClaudeSettings(t, n.dir, n.bin)
	buf := &syncBuffer{}
	n.logger = log.New(buf, "", 0)
	fh := withFakeHub(t, n)
	// Every process it started, the warm spare and any retired attempt too, has exited when the test ends:
	// liveAssistants is the test binary's, and a later test reading it (update_inventory.go) would find one still running.
	t.Cleanup(n.stopAllAssistants)
	return &cliFixture{n: n, fh: fh, dir: dir, log: buf}
}

// fakeLaunch makes the node's personad a `personad launch <name>` that runs the machine's claude (fakeCLI) with the
// args after the launcher's name: a managed launcher's conversation then starts as a shell launcher's does.
func (f *cliFixture) fakeLaunch(t *testing.T) {
	t.Helper()
	f.n.bin = fakeexe.WriteMode(t, filepath.Join(os.Getenv("HOME"), "bin", "personad"), "#!/bin/sh\nshift 2\nexec claude \"$@\"\n", 0o700)
}

// cliExec is a start's model configuration as the hub resolves it (a fingerprint came).
func cliExec() modelExecution {
	return modelExecution{Fingerprint: "fp"}
}

// cliWait waits for what a conversation's process does, with room for a loaded machine.
func cliWait(t *testing.T, what string, ok func() bool) {
	t.Helper()
	waitWithin(t, 10*time.Second, what, ok)
}

func (f *cliFixture) file(name string) string {
	b, _ := os.ReadFile(filepath.Join(f.dir, name))
	return string(b)
}

func (f *cliFixture) proc(id string) *assistantProc {
	f.n.mu.Lock()
	defer f.n.mu.Unlock()
	return f.n.processes.Session(id)
}

// idle waits for the end of the turn as the node publishes it (assistantSessions): an idle process and no model
// recovery still holding the turn. busy alone is not enough: a recovery that moves to the next model registers the
// replacement process before it marks it busy and sends it the retry, and that gap is still the same turn (#3815).
func (f *cliFixture) idle(t *testing.T, id string) {
	t.Helper()
	cliWait(t, "the turn's result", func() bool { return f.turnOver(id) })
}

// turnOver: conversation id has a registered process that is not busy, and no recovery holds its turn.
func (f *cliFixture) turnOver(id string) bool {
	f.n.mu.Lock()
	p, recovering := f.n.processes.Session(id), f.n.recoveryReg().Lookup(id) != nil
	f.n.mu.Unlock()
	if p == nil || recovering {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.busy
}

func (f *cliFixture) session(t *testing.T, id string) proto.Session {
	t.Helper()
	for _, s := range f.n.assistantSessions() {
		if s.SessionID == id {
			return s
		}
	}
	t.Fatalf("no session %s", id)
	return proto.Session{}
}

func newInstructionNode(t *testing.T) *Node {
	t.Helper()
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return n
}

func interjectLog(t *testing.T) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(os.Getenv("HOME"), "stdin.jsonl"))
	return string(b)
}

func (f *cliFixture) starts() int {
	n := 0
	for _, line := range strings.Split(f.file("cli-argv"), "\n") {
		if strings.Contains(line, "--model") {
			n++
		}
	}
	return n
}

func mcpFlag(t *testing.T, flags []string, key string) string {
	t.Helper()
	i := slices.Index(flags, key)
	if i < 0 || i+1 >= len(flags) {
		t.Fatalf("missing %s in %v", key, flags)
	}
	return flags[i+1]
}

func prepareAssistantForTest(t *testing.T, n *Node, dir string, connectors []string, clis map[string]string) string {
	t.Helper()
	params, err := json.Marshal(map[string]any{"dir": dir, "claude_md": "# Example", "connectors": connectors, "clis": clis})
	if err != nil {
		t.Fatal(err)
	}
	out, err := n.handle(context.Background(), "assistant.prepare", params)
	if err != nil {
		t.Fatal(err)
	}
	return out.(map[string]any)["cwd"].(string)
}

// settleFile dates path back past profileProbeSettle, as a ~/.zshrc nobody is editing.
func settleFile(t *testing.T, path string) { settleFileBy(t, path, time.Hour) }

// settleFileBy dates path back by ago: two edits settled by different amounts keep different times on a file system
// that keeps only whole seconds.
func settleFileBy(t *testing.T, path string, ago time.Duration) {
	t.Helper()
	old := time.Now().Add(-ago)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

const queueTestID = "11111111-2222-3333-4444-555555555555"

// queueTestProc is a busy Persona conversation on the CLI with texts written to it while it worked, each one queued
// by claude.
func queueTestProc(t *testing.T, texts ...string) (*Node, *assistantProc, *fakeClaudeIn) {
	t.Helper()
	n := assistantNode(t)
	f := &fakeClaudeIn{taken: map[string]bool{}}
	p := &assistantProc{id: queueTestID, agent: "claude", stdin: f, exited: make(chan struct{}), busy: true}
	f.p = p
	n.processes.Register(queueTestID, "", p)
	for _, text := range texts {
		writeQueued(t, n, p, f, text)
	}
	return n, p, f
}

// writeQueued writes text as assistantSend does and has claude queue it, through its stdout.
func writeQueued(t *testing.T, n *Node, p *assistantProc, f *fakeClaudeIn, text string) {
	t.Helper()
	in := assistantInput{text: text, content: []map[string]any{{"type": "text", "text": "<snapshot>"}, {"type": "text", "text": text}}}
	if err := p.writeInput(in); err != nil {
		t.Fatal(err)
	}
	lines := f.userLines()
	lifecycle(n, p, lines[len(lines)-1].id, "queued")
}

func lifecycle(n *Node, p *assistantProc, id, state string) {
	n.readAssistant(p, strings.NewReader(`{"type":"command_lifecycle","command_uuid":"`+id+`","state":"`+state+`"}`+"\n"))
}

type reapHookStdin struct {
	mu      sync.Mutex
	closes  int
	writes  int
	onWrite func()
}

func (s *reapHookStdin) Write(p []byte) (int, error) {
	s.mu.Lock()
	s.writes++
	fn := s.onWrite
	s.onWrite = nil
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
	return len(p), nil
}

func (s *reapHookStdin) Close() error {
	s.mu.Lock()
	s.closes++
	s.mu.Unlock()
	return nil
}

func (s *reapHookStdin) counts() (closes, writes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closes, s.writes
}

func reapTestProc(id string, idleFor time.Duration) (*assistantProc, *reapHookStdin) {
	in := &reapHookStdin{}
	return &assistantProc{
		id:         id,
		agent:      "claude",
		stdin:      in,
		cmd:        &exec.Cmd{},
		exited:     make(chan struct{}),
		lastActive: time.Now().Add(-idleFor),
	}, in
}

// writeRefusalTranscript puts lines as conversation id's transcript on n.
func writeRefusalTranscript(t *testing.T, n *Node, id string, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), id+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.paths[id] = path
	return path
}

// assistantRuntimeHello is a runtime whose launcher can run the assistant (caps.assistant).
func assistantRuntimeHello() map[string]any {
	return map[string]any{"runtime": "dsh", "name": "DSH", "launcher": "dsh",
		"caps": map[string]any{"start": true, "send": true, "interrupt": true, "assistant": true}}
}

type hubCalls struct {
	mu    sync.Mutex
	tools []json.RawMessage
	calls []json.RawMessage
}

// assistantHub answers what the hub answers an assistant on a runtime: the snapshot, its tools, their calls.
func assistantHub(hub *runtimeHub) *hubCalls {
	c := &hubCalls{}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	hub.answer = func(method string, params json.RawMessage) (any, error, bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		switch method {
		case "assistant.context":
			return map[string]any{"text": "- 现在：测试时间\n- 在线电脑：测试机"}, nil, true
		case "assistant.lark":
			return map[string]any{}, nil, true
		case "mcp.tools":
			c.tools = append(c.tools, params)
			var p struct {
				Assistant bool `json:"assistant"`
			}
			_ = json.Unmarshal(params, &p)
			tools := []proto.Tool{{Name: "phone_contacts", InputSchema: json.RawMessage(`{"type":"object"}`)}}
			if p.Assistant {
				tools = append(tools, proto.Tool{Name: "ask_user", InputSchema: json.RawMessage(`{"type":"object"}`)})
			}
			return map[string]any{"tools": tools}, nil, true
		case "mcp.call":
			c.calls = append(c.calls, params)
			return proto.TextResult("ok", false), nil, true
		}
		return nil, nil, false
	}
	return c
}

func startedAssistant(t *testing.T, n *Node, host *fakeRuntime) string {
	t.Helper()
	host.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": "session-a1", "cwd": filepath.Join(n.home, ".persona", "assistant"), "status": "idle"}}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	raw, err := nodeCall(t, n, "assistant.send", map[string]any{"launcher": "dsh", "cwd": filepath.Join(n.home, ".persona", "assistant"), "text": "hello"})
	if err != nil {
		t.Fatal(err)
	}
	var res struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(raw, &res)
	if res.SessionID != "session-a1" {
		t.Fatalf("assistant.send %s", raw)
	}
	return res.SessionID
}

func toolList(ts []proto.Tool) string {
	var out []string
	for _, x := range ts {
		out = append(out, x.Name)
	}
	return strings.Join(out, ",")
}

// testToneCard stands for the manager's rendered tone card block (style_instructions); the node treats it as opaque.
const testToneCard = "<tone-card name=\"Short\">\nKey points first, no greetings.\n</tone-card>"

func assistantNode(t *testing.T) *Node {
	t.Helper()
	return &Node{home: t.TempDir(), paths: map[string]string{}, files: map[string]*transcript.File{},
		agents: map[string]host.Agent{}, state: &stateFile{Sessions: map[string]sessionState{}}, logger: log.New(io.Discard, "", 0),
		metas: map[string]quickMeta{}, bgScans: map[string]*bgScan{}} // a model recovery reads the transcript's meta (#10277)
}

// tasksHub stands in for the hub's copy of the session state: what a node writes (state.put) is what the next
// connection's node loads (state.load).
func tasksHub(t *testing.T, n *Node, hub map[string]sessionState) {
	t.Helper()
	n.state.persist = func(id string, v sessionState) { hub[id] = v }
}

// userSetupNode is a node whose home is home and whose own default Claude profile is ~/.claude.
func userSetupNode(t *testing.T, home string) *Node {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	os.Unsetenv("CLAUDE_CONFIG_DIR")
	n := assistantNode(t)
	n.home, n.dir = home, filepath.Join(home, ".persona")
	return n
}

// writtenSettings is what assistantCompactionSettings writes for a conversation in cwd and profile on settings.
func writtenSettings(t *testing.T, n *Node, cwd, settings, profile string) map[string]any {
	t.Helper()
	path, err := n.assistantCompactionSettings("test-id", cwd, settings, assistantCompaction{profile: profile})
	if err != nil {
		t.Fatal(err)
	}
	s, err := readLauncherSettings(path, cwd, n.home)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func excludesOf(s map[string]any) []string {
	var out []string
	list, _ := s["claudeMdExcludes"].([]any)
	for _, v := range list {
		f, _ := v.(string)
		out = append(out, f)
	}
	return out
}

// homeSpellings is home as written and, when it differs, as its symlinks resolve (t.TempDir is below one on macOS).
func homeSpellings(t *testing.T, home string) []string {
	t.Helper()
	real, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	if real != home {
		return []string{home, real}
	}
	return []string{home}
}

func (h *fakeHub) ackCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.acks)
}

func readSettings(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func scopedTestNode(t *testing.T) *Node {
	t.Helper()
	n, home := testNode(t)
	n.dir = filepath.Join(home, "work-node")
	n.logger = log.New(io.Discard, "", 0)
	n.metas, n.bgScans = map[string]quickMeta{}, map[string]*bgScan{}
	scope := filepath.Join(n.dir, "assistant-m-work")
	claude, codex := filepath.Join(n.dir, "claude"), filepath.Join(n.dir, "codex")
	for _, p := range []string{scope, claude, codex} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PERSONA_HOME", n.dir)
	t.Setenv(nodeSessionDirEnv, scope)
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	t.Setenv("CODEX_HOME", codex)
	var err error
	n.sessionScope, err = readNodeSessionScope(home, n.dir)
	if err != nil {
		t.Fatal(err)
	}
	n.cdirs, n.codices = newClaudeDirs(), newCodexRegistry()
	n.configureCodex(proto.CodexConfig{})
	n.cdirs.scan = func() map[int]procEnv { t.Fatal("scoped node scanned the user's Claude processes"); return nil }
	n.codices.scan = func() []codexProcess { t.Fatal("scoped node scanned the user's Codex processes"); return nil }
	return n
}

// switchNode is a node with Claude session sidA in herdr pane w1:p1 with status (Persona started it on plain claude in
// ~/proj, its transcript in ~/.claude: finishedTurn when transcript is nil), the managed launchers work (a gateway
// running Claude Code on its own model), bare (one that names no model), cx (Codex) and elsewhere (another Claude
// profile), no shell launchers, a login shell with no $CLAUDE_CONFIG_DIR and an empty input box on the pane. persisted
// collects what the record writes through.
func switchNode(t *testing.T, status string, transcript func(cwd string) []string) (n *Node, f *fakeHerdr, home, cwd string, persisted func() []sessionState) {
	t.Helper()
	n, f, home = herdrNode(t)
	withLoginShellConfigDir(t, "", true)
	withShellLaunchers(t)
	cwd = mkdir(t, filepath.Join(home, "proj"))
	if transcript == nil {
		transcript = finishedTurn
	}
	writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour), transcript(cwd)...)
	var mu sync.Mutex
	var puts []sessionState
	n.state.persist = func(id string, v sessionState) {
		if id == sidA {
			mu.Lock()
			puts = append(puts, v)
			mu.Unlock()
		}
	}
	n.state.put(sidA, sessionState{Launcher: "claude", Cwd: cwd, StartedAt: time.Now().Add(-2 * time.Hour).UTC()})
	knownProbes(t, "work", "bare", "elsewhere")
	n.setManaged([]proto.ManagedLauncher{
		{Name: "work", BaseURL: "https://gateway.example.com", Model: "glm-5"},
		{Name: "bare", BaseURL: "https://bare.example.com"},
		{Name: "cx", Agent: "codex", BaseURL: "https://codex.example.com"},
		{Name: "elsewhere", BaseURL: "https://gateway.example.com", Model: "glm-5", Env: "CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude-work")},
	})
	f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(sidA, status, "w1:p1", "w1:t1", "w1", cwd, "")}, nil))
	f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"foreground_processes": []any{
		map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}}}})
	f.setScreens("w1:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi"))
	listSessions(t, n)
	// Persona started it: the refresh gives herdr its resume command in the background, once (backfillResume).
	waitCalls(t, f, "pane.report_agent_session", 1)
	f.reset()
	return n, f, home, cwd, func() []sessionState {
		mu.Lock()
		defer mu.Unlock()
		return append([]sessionState(nil), puts...)
	}
}

// pick is POST …/modes with params for sidA.
func pick(t *testing.T, n *Node, params map[string]any) error {
	t.Helper()
	p := map[string]any{"session_id": sidA}
	for k, v := range params {
		p[k] = v
	}
	_, err := request(t, n, "session.modes", p)
	return err
}

// rowOf is session id's row in a fresh list.
func rowOf(t *testing.T, n *Node, id string) proto.Session {
	t.Helper()
	for _, s := range listSessions(t, n) {
		if s.SessionID == id {
			return s
		}
	}
	t.Fatalf("%s is not listed", id)
	return proto.Session{}
}

// finishedTurn is a transcript whose last turn ended an hour ago: an idle agent with nothing in the background.
func finishedTurn(cwd string) []string {
	return []string{`{"type":"user","cwd":"` + cwd + `","message":{"role":"user","content":"hi"},"uuid":"u1"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hello"}]},"uuid":"a1","parentUuid":"u1"}`,
		`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","durationMs":1000}`}
}

// tell is the user's message from the chat (apply_switch) to sidA; others false is any other sender's.
func tell(t *testing.T, n *Node, text string, user bool) error {
	t.Helper()
	p := map[string]any{"session_id": sidA, "text": text}
	if user {
		p["apply_switch"] = true
	}
	_, err := request(t, n, "session.send", p)
	return err
}

const taskTerminalTestToken = "838e2748-4eee-46e2-9bcb-69bc5f760512"

// The pane owns an idle foreground process. The package test runner may have
// children from unrelated tests, which are live work to the real cleanup check.
func idleTaskTerminalPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestTaskTerminalFixtureProcess$")
	cmd.Env = append(os.Environ(), "PERSONA_TEST_IDLE_TASK_TERMINAL=1")
	cmd.SysProcAttr = osproc.DetachedAttr()
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		input.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		input.Close()
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	})
	return cmd.Process.Pid
}

type lockedLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// ownAssistantDir makes and returns n's own assistant directory, in its state directory (PERSONA_HOME for the test),
// with links resolved so the fake CLI's $PWD matches it. Since #22244 a cold send or recovery resumes a Claude
// conversation only from a directory the node owns (ownedCodexAssistantDir): a ".persona/assistant" anywhere else is no
// longer this node's assistant, and session.send refuses it as a stopped Agent.
func ownAssistantDir(t *testing.T, n *Node) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(n.dir)
	if err != nil {
		t.Fatal(err)
	}
	n.dir = dir
	t.Setenv("PERSONA_HOME", dir)
	cwd := filepath.Join(dir, "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	return cwd
}

// tellNow is the assistant's message to sidA with switch_now (apply_switch left out: switch_now implies it).
func tellNow(t *testing.T, n *Node, id, text string) error {
	t.Helper()
	_, err := request(t, n, "session.send", map[string]any{"session_id": id, "text": text, "switch_now": true})
	return err
}

// longTurn is finishedTurn with a reply long enough for the transcript to be listed once nothing runs it (an offline
// row: a transcript under 2 KB is a probe's, scanOffline).
func longTurn(cwd string) []string {
	return []string{`{"type":"user","cwd":"` + cwd + `","message":{"role":"user","content":"hi"},"uuid":"u1"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"` + strings.Repeat("hello ", 500) + `"}]},"uuid":"a1","parentUuid":"u1"}`,
		`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","durationMs":1000}`}
}

func (b *lockedLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func paneRow(t *testing.T, n *Node, id string) proto.Session {
	t.Helper()
	for _, s := range n.sessionList(context.Background(), false) {
		if s.SessionID == id {
			return s
		}
	}
	t.Fatalf("no row for %s", id)
	return proto.Session{}
}
