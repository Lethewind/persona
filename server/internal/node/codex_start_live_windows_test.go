//go:build !node_shard || node_codex

package node

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nwverse/persona/server/internal/host"
)

// TestCodexStartWindowsLive starts real Codex Agents the way a node on Windows does, and checks what Codex recorded
// (#11145). Explicit opt-in only: it runs a real Codex CLI in a real Windows pseudo console (ConPTY), through
// `personad codex-start` built from this checkout, with the start file and arguments an Orca or Herdr App pane gets.
// It writes only disposable threads in a fresh temporary directory, closes every console it opens and archives its
// threads with Codex's own, reversible archive. No Persona service, engine, setting or other session is touched.
//
//	go build -o <tmp>\personad.exe ./cmd/personad
//	PERSONA_TEST_CODEX_WINDOWS_LIVE=1 PERSONA_TEST_BIN=<tmp>\personad.exe go test ./internal/node -run TestCodexStartWindowsLive -v -timeout 15m
//
// PERSONA_TEST_CODEX names the Codex CLI launcher (npm's codex.cmd, or a packaged codex.exe; default: codex on PATH);
// its directory is put first on PATH for this test's processes only. The Codex App's bundled codex.exe is no terminal
// Agent: without --no-daemon it refuses to run outside the App.
//
// By default Codex runs in a disposable CODEX_HOME whose model provider is a local stub answering OK, so no account or
// model is used and the stub also sees the text Codex sends on. PERSONA_TEST_CODEX_HOME=user runs it in this user's
// ~/.codex instead, with its sign-in and real model.
func TestCodexStartWindowsLive(t *testing.T) {
	if os.Getenv("PERSONA_TEST_CODEX_WINDOWS_LIVE") != "1" {
		t.Skip("set PERSONA_TEST_CODEX_WINDOWS_LIVE=1 and PERSONA_TEST_BIN (a personad.exe built from this checkout)")
	}
	bin := os.Getenv("PERSONA_TEST_BIN")
	if !filepath.IsAbs(bin) {
		t.Fatal("PERSONA_TEST_BIN must be the absolute path of a personad.exe built from this checkout")
	}
	launcher := os.Getenv("PERSONA_TEST_CODEX")
	if launcher == "" {
		launcher, _ = exec.LookPath("codex")
	}
	if !filepath.IsAbs(launcher) {
		t.Fatal("no Codex CLI on PATH: set PERSONA_TEST_CODEX")
	}
	version, _ := exec.Command(launcher, "--version").Output()
	t.Logf("codex: %s (%s)", strings.TrimSpace(string(version)), filepath.Base(launcher))
	t.Setenv("PATH", filepath.Dir(launcher)+string(os.PathListSeparator)+os.Getenv("PATH"))

	root := longPath(t.TempDir())
	home := filepath.Join(root, "home")
	var model *codexStubModel
	if os.Getenv("PERSONA_TEST_CODEX_HOME") == "user" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			t.Fatal(err)
		}
	} else {
		model = newCodexStubModel(t, filepath.Join(home, ".codex"))
		t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	}
	codexHome := filepath.Join(home, ".codex")
	cwd := filepath.Join(root, "work")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	n := &Node{dir: root, home: home, bin: bin, agents: map[string]host.Agent{}, panes: map[string]string{},
		paths: map[string]string{}, state: newState()}

	prompt := codexLivePrompt()
	// What startCodex writes on Windows (codex_start.go): line breaks as \n, controls inert.
	prompt = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(inertControls(prompt))
	t.Logf("first message: %d lines, %d characters, %d UTF-16 units, %d UTF-8 bytes, sha256 %s",
		strings.Count(prompt, "\n")+1, utf8.RuneCountInString(prompt), len(utf16.Encode([]rune(prompt))), len(prompt),
		liveSHA(prompt))

	// 1. A disposable Agent with the long multi-line first message: the rollout's first user message is it, exactly.
	// Orca on Windows opens the pane in Git Bash and sources a start file running `personad codex-start <file>`
	// (hostorca_launch.go launchShell, typedstart.go); the Herdr App runs that command as program arguments
	// (hostherdrcore_program_windows.go). The neighbor goes the Orca way, the failed start the Herdr App way.
	neighbor := startLiveCodex(t, n, bin, cwd, prompt, "neighbor", true)
	defer neighbor.cleanup(t, n)
	neighbor.waitReply(t)
	if model != nil {
		model.sawInput(t, prompt)
	}

	// 2. A second start in the same directory with the same first message, whose start then fails after Codex made
	// its thread. What startCodex does then: identify the thread by its own pane (the node's process scan: the
	// codex.exe with this pane's ORCA_PANE_KEY holding the rollout open), close that pane, and archive only that thread.
	failed := startLiveCodex(t, n, bin, cwd, prompt, "failed", false)
	defer failed.cleanup(t, n)
	if failed.id == neighbor.id {
		t.Fatalf("both starts matched thread %s", failed.id)
	}
	n.codices = newCodexRegistry()
	defer func() { n.codices = nil }()
	n.logger = log.New(liveLog{t}, "node: ", 0)
	identify, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	session := n.failedCodexSession(identify, failed.pane.String(), failed.began)
	cancel()
	if session != n.codexPublicID(codexHome, failed.id) {
		t.Fatalf("the failed start's pane identifies thread %q, want %s", session, failed.id)
	}
	if other := n.failedCodexSession(context.Background(), host.PaneRef{Kind: host.Orca, ID: "persona-test-none"}.String(), failed.began); other != "" {
		t.Fatalf("a pane with no Codex identifies thread %s", other)
	}
	h := &liveHost{t: t, consoles: map[string]*liveCodex{failed.pane.ID: failed, neighbor.pane.ID: neighbor}}
	if err := n.closeFailedCodexStart(context.Background(), codexAbandonedStart{launch: h, created: &host.Created{Pane: failed.pane}, session: session}); err != nil {
		t.Fatalf("failed-start cleanup: %v", err)
	}
	if !slices.Equal(h.closed, []string{failed.pane.ID}) {
		t.Fatalf("cleanup closed %v, want only the failed start's pane %s", h.closed, failed.pane.ID)
	}
	failed.archived = true
	if live, archived := rolloutFiles(codexHome, failed.id); len(live) != 0 || len(archived) != 1 {
		t.Fatalf("the failed start's thread %s: %d rollouts in sessions, %d archived", failed.id, len(live), len(archived))
	}
	if live, archived := rolloutFiles(codexHome, neighbor.id); len(live) != 1 || len(archived) != 0 {
		t.Fatalf("the neighbor's thread %s was touched: %d rollouts in sessions, %d archived", neighbor.id, len(live), len(archived))
	}
	if !neighbor.alive() {
		t.Fatal("the neighbor's console was closed")
	}
	t.Logf("failed start: console closed, thread %s archived; neighbor %s still open and not archived", failed.id, neighbor.id)

	// 3. Starts that fail before Codex runs: refused at once, with what the node reads off the screen, and no thread.
	for _, c := range []struct {
		name, prompt string
		argv         []string
		want         string
	}{
		{"over-long command line", strings.Repeat("x", 33000), []string{"codex"}, "UTF-16"},
		{"missing launcher", prompt, []string{"codex-missing-11145"}, "not found in PATH"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(root, strings.ReplaceAll(c.name, " ", "-"))
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			file := startLiveFile(t, root, codexStartFile{Argv: c.argv, Prompt: c.prompt, Dir: dir, IsolateHooks: true})
			con := openLiveArgv(t, dir, liveEnv(root, "persona-test-"+newUUID()), bin, "codex-start", file)
			defer con.close()
			if code, ok := con.wait(30 * time.Second); !ok || code == 0 {
				t.Fatalf("codex-start did not fail: exit %d (ended %v)\n%s", code, ok, con.screen())
			}
			text := con.screen()
			failure := n.codexStartupFailure(context.Background(), "", text, nil)
			if failure == nil || !strings.Contains(failure.Error(), c.want) {
				t.Fatalf("the node reads %v off the screen, want %q\n%s", failure, c.want, text)
			}
			for _, r := range rollouts(codexHome) {
				if sameDir(r.cwd, dir) && !r.mtime.Before(began) {
					t.Fatalf("a failed start left thread %s", r.id)
				}
			}
			t.Logf("refused before Codex ran: %v", failure)
		})
	}
}

// codexLivePrompt is a harmless first message of more than 40 lines: CJK, characters outside the BMP, both quotes,
// blank lines and text cmd.exe or a shell would read as code.
func codexLivePrompt() string {
	var b strings.Builder
	b.WriteString("# 测试标题：多行首条消息（Windows 验收）🧪\n\n")
	b.WriteString("This is a harmless acceptance test for a multi-line first message. Do not run any tool or command.\n")
	b.WriteString("Reply with exactly the two letters OK and nothing else.\n\n")
	for i := 1; i <= 36; i++ {
		switch i % 6 {
		case 0:
			b.WriteString("\n")
		case 1:
			fmt.Fprintf(&b, "第%d行：中文、日本語のかな、한국어 and emoji 😀🚀𝄞 (non-BMP)\n", i)
		case 2:
			fmt.Fprintf(&b, "Line %d: 'single quotes', \"double quotes\", `backticks` and it's \"mixed\" 'quoting'\n", i)
		case 3:
			fmt.Fprintf(&b, "Line %d: literal text, not code: %%PATH%% $HOME & | < > ^ ; $(echo no) \\path\\to\\file\n", i)
		case 4:
			fmt.Fprintf(&b, "Line %d:   leading spaces and a tab\tinside, trailing text stays\n", i)
		case 5:
			fmt.Fprintf(&b, "Line %d: 全角符号「」『』，。！？ and a surrogate pair 🧩\n", i)
		}
	}
	b.WriteString("\nLast line: reply with exactly OK. 最后一行：只回复 OK。")
	return b.String()
}

func liveSHA(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:16]
}

// rolloutFiles are thread id's rollout files in home's sessions and in its archived_sessions.
func rolloutFiles(home, id string) (live, archived []string) {
	live, _ = filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*"+id+".jsonl*"))
	archived, _ = filepath.Glob(filepath.Join(home, "archived_sessions", "rollout-*"+id+".jsonl*"))
	return live, archived
}

func startLiveFile(t *testing.T, root string, f codexStartFile) string {
	t.Helper()
	dir, err := os.MkdirTemp(root, "codex-start-")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "start.json")
	b, _ := json.Marshal(f)
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// liveCodex is one started Agent: its console, the Orca pane key it runs under, and the thread the start matched.
type liveCodex struct {
	*liveConsole
	pane             host.PaneRef
	began            time.Time
	id, rollout      string
	closed, archived bool
}

// liveEnv is this test's environment for a console: the engine, Persona and Orca hook variables this test inherited
// (it may itself run in an Orca pane) are left out, and the console gets a pane key of its own, as an Orca pane does.
func liveEnv(root, paneKey string) []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		upper := strings.ToUpper(name)
		if strings.HasPrefix(upper, "ORCA_") || strings.HasPrefix(upper, "HERDR_") || strings.HasPrefix(upper, "TERN_") ||
			strings.HasPrefix(upper, "PERSONA_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "ORCA_PANE_KEY="+paneKey, "PERSONA_HOME="+filepath.Join(root, "persona"))
}

// startLiveCodex runs codex-start in a new console the way an Orca pane (through Git Bash, gitBash) or a Herdr App
// terminal does on Windows (the start file carries the message; IsolateHooks as for Orca), answers only the dialogs
// waitCodexThread answers, and returns once a rollout begun by this start in cwd has prompt as its first user message.
func startLiveCodex(t *testing.T, n *Node, bin, cwd, prompt, name string, gitBash bool) *liveCodex {
	t.Helper()
	codexHome := filepath.Join(n.home, ".codex")
	taken := map[string]bool{}
	for _, r := range rollouts(codexHome) {
		taken[r.id] = true
	}
	began := time.Now()
	file := startLiveFile(t, n.dir, codexStartFile{Argv: []string{"codex"}, Prompt: prompt, Dir: cwd, IsolateHooks: true})
	c := &liveCodex{pane: host.PaneRef{Kind: host.Orca, ID: "persona-test-" + newUUID()}, began: began}
	argv := []string{bin, "codex-start", file}
	if gitBash {
		bash, err := interactiveShell()
		if err != nil {
			t.Fatal(err)
		}
		script := filepath.Join(filepath.Dir(file), "start.sh") // what the typed line sources, as Orca's start file
		if err := os.WriteFile(script, []byte(shellQuote(bin)+" codex-start "+shellQuote(file)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		argv = []string{bash, script}
	}
	t.Logf("%s: %s", name, filepath.Base(argv[0]))
	c.liveConsole = openLiveArgv(t, cwd, liveEnv(n.dir, c.pane.ID), argv...)
	var answered time.Time // keys sent to a dialog: not again until its screen has had a moment to change
	waitWithin(t, 150*time.Second, name+"'s thread with the first message", func() bool {
		for _, r := range rollouts(codexHome) {
			if taken[r.id] || !sameDir(r.cwd, cwd) {
				continue
			}
			at, first := codexThreadStart(r.path)
			if at.Before(began.Add(-2*time.Second)) || first == "" {
				continue
			}
			c.id, c.rollout = r.id, r.path
			t.Logf("%s: thread %s (session_meta %s, %.1fs after the start), first user message %d lines, %d characters, %d UTF-8 bytes, sha256 %s",
				name, r.id, at.Format(time.RFC3339), at.Sub(began).Seconds(), strings.Count(first, "\n")+1,
				utf8.RuneCountInString(first), len(first), liveSHA(first))
			if first != prompt {
				t.Errorf("%s: the first user message differs from the message sent\n%s", name, firstDifference(prompt, first))
			}
			if strings.TrimSpace(first) != strings.TrimSpace(prompt) {
				t.Errorf("%s: waitCodexThread would not match this thread", name)
			}
			return true
		}
		text := c.screen()
		if failure := n.codexStartupFailure(context.Background(), "", text, nil); failure != nil {
			t.Fatalf("%s: codex-start failed: %v\n%s", name, failure, text)
		}
		if codexSignInScreen(text) {
			t.Fatalf("%s: the node reads Codex's sign-in screen\n%s", name, text)
		}
		if code, ended := c.wait(0); ended {
			t.Fatalf("%s: codex-start exited %d before its thread appeared\n%s", name, code, text)
		}
		if time.Since(answered) < time.Second {
			return false
		}
		if keys := codexTrustKeys(text); keys != nil {
			t.Logf("%s: answering the folder trust dialog with %v", name, keys)
			c.keys(t, keys...)
			answered = time.Now()
		} else if keys := codexSkipUpdateKeys(text); keys != nil {
			t.Logf("%s: skipping the update offer with %v", name, keys)
			c.keys(t, keys...)
			answered = time.Now()
		}
		return false
	})
	return c
}

func firstDifference(want, got string) string {
	w, g := []rune(want), []rune(got)
	i := 0
	for i < len(w) && i < len(g) && w[i] == g[i] {
		i++
	}
	snip := func(r []rune) string { return fmt.Sprintf("%q", string(r[i:min(len(r), i+40)])) }
	return fmt.Sprintf("first difference at character %d of %d/%d: sent %s, recorded %s", i, len(w), len(g), snip(w), snip(g))
}

// waitReply waits for the Agent's answer to its first message in the rollout.
func (c *liveCodex) waitReply(t *testing.T) {
	t.Helper()
	var reply string
	waitWithin(t, 150*time.Second, "the reply to the first message", func() bool {
		var done bool
		reply, done = rolloutReply(c.rollout)
		return done
	})
	t.Logf("reply: %q", reply)
	if strings.TrimSpace(strings.Trim(reply, ".")) != "OK" {
		t.Errorf("unexpected reply %q", reply)
	}
}

// rolloutReply reads the assistant's last text in a rollout and whether its turn completed, from any record shape
// Codex writes it in (event_msg agent_message, an assistant message item, a completed AgentMessage item).
func rolloutReply(path string) (reply string, done bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for sc.Scan() {
		var l struct {
			Type    string `json:"type"`
			Payload struct {
				Type    string `json:"type"`
				Role    string `json:"role"`
				Message string `json:"message"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
				Item struct {
					Type    string `json:"type"`
					Text    string `json:"text"`
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"item"`
			} `json:"payload"`
		}
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		texts := func(cs []struct {
			Text string `json:"text"`
		}) string {
			var b strings.Builder
			for _, c := range cs {
				b.WriteString(c.Text)
			}
			return b.String()
		}
		switch {
		case l.Type == "event_msg" && l.Payload.Type == "agent_message":
			reply = l.Payload.Message
		case l.Type == "response_item" && l.Payload.Type == "message" && l.Payload.Role == "assistant":
			reply = texts(l.Payload.Content)
		case l.Payload.Type == "item_completed" && l.Payload.Item.Type == "AgentMessage":
			reply = cmp.Or(l.Payload.Item.Text, texts(l.Payload.Item.Content))
		case l.Type == "event_msg" && (l.Payload.Type == "task_complete" || l.Payload.Type == "turn_complete"):
			done = true
		}
	}
	return reply, done && reply != ""
}

// archiveLiveCodex archives a thread whose console has closed, through the node's own native archive.
func archiveLiveCodex(t *testing.T, n *Node, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var res nativeArchiveResult
	var err error
	// The closed process releases its rollout a moment later: until then the archive refuses it as still open.
	waitWithin(t, time.Minute, "the archive of "+id, func() bool {
		res, err = n.nativeArchive(ctx, id, true)
		return err == nil
	})
	if res.Native != nativeArchiveDone {
		t.Fatalf("archive of %s: %+v", id, res)
	}
	t.Logf("archived %s: %+v", id, res)
}

func (c *liveCodex) cleanup(t *testing.T, n *Node) {
	if c == nil {
		return
	}
	c.close(t)
	if c.id != "" && !c.archived {
		archiveLiveCodex(t, n, c.id)
		c.archived = true
	}
}

// close for a test: the console and every program it started (codex-start, then codex.exe under it) are gone, or
// the test fails.
func (c *liveCodex) close(t *testing.T) {
	t.Helper()
	if c.closed {
		return
	}
	c.closed = true
	tree := descendants(c.pid)
	var handles []windows.Handle
	for _, pid := range tree {
		if p, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid); err == nil {
			handles = append(handles, p)
		}
	}
	c.liveConsole.close()
	for i, p := range handles {
		ev, _ := windows.WaitForSingleObject(p, 10_000)
		windows.CloseHandle(p)
		if ev != windows.WAIT_OBJECT_0 {
			t.Errorf("process %d (under the console's program %d) still runs after its console closed", tree[i], c.pid)
		}
	}
	t.Logf("console of program %d closed; %d processes under it ended", c.pid, len(handles))
}

// descendants are the processes under pid, children first.
func descendants(pid uint32) []uint32 {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)
	parent := map[uint32][]uint32{}
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		parent[e.ParentProcessID] = append(parent[e.ParentProcessID], e.ProcessID)
	}
	var out []uint32
	queue := []uint32{pid}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		for _, child := range parent[p] {
			if !slices.Contains(out, child) && child != pid {
				out = append(out, child)
				queue = append(queue, child)
			}
		}
	}
	return out
}

// codexStubModel is a local model provider for a disposable CODEX_HOME: every turn is answered OK, and the user text
// Codex sent is kept.
type codexStubModel struct {
	server *httptest.Server
	mu     sync.Mutex
	inputs []string
}

func newCodexStubModel(t *testing.T, codexHome string) *codexStubModel {
	t.Helper()
	m := &codexStubModel{}
	m.server = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.server.Close)
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`model = "persona-stub"
model_provider = "persona-stub"

[model_providers.persona-stub]
name = "Persona stub"
base_url = %q
wire_api = "responses"
requires_openai_auth = false
request_max_retries = 0
stream_max_retries = 0
`, m.server.URL+"/v1")
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m *codexStubModel) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/responses") {
		http.NotFound(w, r)
		return
	}
	var body struct {
		Input []struct {
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"input"`
	}
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &body)
	m.mu.Lock()
	for _, item := range body.Input {
		for _, c := range item.Content {
			if item.Role == "user" && c.Type == "input_text" {
				m.inputs = append(m.inputs, c.Text)
			}
		}
	}
	m.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	for _, ev := range []map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "resp_stub"}},
		{"type": "response.output_item.done", "item": map[string]any{"type": "message", "role": "assistant", "id": "msg_stub",
			"content": []map[string]any{{"type": "output_text", "text": "OK"}}}},
		{"type": "response.completed", "response": map[string]any{"id": "resp_stub", "usage": map[string]any{
			"input_tokens": 0, "output_tokens": 0, "total_tokens": 0}}},
	} {
		b, _ := json.Marshal(ev)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev["type"], b)
	}
}

// sawInput: Codex sent prompt, exactly, to the model as a user message.
func (m *codexStubModel) sawInput(t *testing.T, prompt string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if slices.Contains(m.inputs, prompt) {
		t.Logf("the model received the first message exactly (%d user texts in its requests)", len(m.inputs))
		return
	}
	t.Errorf("the model never received the first message exactly; %d user texts", len(m.inputs))
	for _, in := range m.inputs {
		t.Logf("user text: %s", firstDifference(prompt, in))
	}
}

// liveHost is the engine for this test's consoles, as far as failed-start cleanup uses one: it closes a pane.
type liveHost struct {
	t        *testing.T
	consoles map[string]*liveCodex
	closed   []string
}

func (h *liveHost) Spaces(context.Context) ([]host.Space, error) { return nil, nil }
func (h *liveHost) CreateSpace(context.Context, string, string) (*host.Created, error) {
	return nil, host.ErrUnsupported
}
func (h *liveHost) CreateSlot(context.Context, string, string, string) (*host.Created, error) {
	return nil, host.ErrUnsupported
}
func (h *liveHost) Run(context.Context, host.PaneRef, string) error       { return host.ErrUnsupported }
func (h *liveHost) NameAgent(context.Context, host.PaneRef, string) error { return nil }
func (h *liveHost) RenameSpace(context.Context, string, string) error     { return nil }
func (h *liveHost) RenameSlot(context.Context, string, string) error      { return nil }
func (h *liveHost) Close(_ context.Context, pane host.PaneRef, _, _ string) error {
	c, ok := h.consoles[pane.ID]
	if !ok {
		return fmt.Errorf("pane %s is not this test's", pane)
	}
	h.closed = append(h.closed, pane.ID)
	c.close(h.t)
	return nil
}

// liveLog passes the node's log lines (the cleanup's close and archive receipts) to the test log.
type liveLog struct{ t *testing.T }

func (l liveLog) Write(p []byte) (int, error) {
	l.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}
