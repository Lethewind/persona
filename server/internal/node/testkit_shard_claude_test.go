package node

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/acceptloop"
	"github.com/nwverse/persona/server/internal/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Universal claude helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

// W10-1e1: shared cluster fixtures/helpers referenced across shard boundaries or by untagged
// tests. Moved here (not copied) from the cluster test files; every shard compiles this file.

// writeClaudePID writes ~/.claude/sessions/<pid>.json naming the session a claude process runs.
func writeClaudePID(t *testing.T, home string, pid int, id string) {
	t.Helper()
	dir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"pid": pid, "sessionId": id})
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(pid)+".json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// startCmd is the command a Claude start types into its herdr pane (and herdr's resume of it evals): the node's
// directory in front and the assistant's environment left out (agentenv.go), herdr told the agent is Claude
// (HERDR_AGENT), then the launcher with Persona's flags.
func startCmd(launcher, args, dir string) string { return claudeCmd(launcher, args, dir, shellQuote) }

// writeClaudeProc writes sessions/<pid>.json as a running claude does, with the given fields.
func writeClaudeProc(t *testing.T, home string, pid int, fields map[string]any) {
	t.Helper()
	dir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	fields["pid"] = pid
	b, _ := json.Marshal(fields)
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(pid)+".json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func claudeRoot(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func shortPluginWaits(t *testing.T) {
	oldPick, oldSubmit, oldConfirm := ccPluginPickupWait, ccPluginSubmitWait, ccPluginConfirmWait
	ccPluginPickupWait, ccPluginSubmitWait, ccPluginConfirmWait = 500*time.Millisecond, 300*time.Millisecond, 600*time.Millisecond
	t.Cleanup(func() { ccPluginPickupWait, ccPluginSubmitWait, ccPluginConfirmWait = oldPick, oldSubmit, oldConfirm })
}

// pluginPost is one request of the plugin's: the status and the JSON answer.
func pluginPost(t *testing.T, c *http.Client, what string, body map[string]any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	res, err := c.Post("http://persona/claude-plugin/v1/"+what, "application/json", strings.NewReader(string(b)))
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out
}

// pluginSocket serves n's node socket at a short path of its own (the node's own path is the user's), and gives a
// client for it: what the Persona plugin's $.http.fetch is, from this test's process (the claude whose sessions/<pid>.json
// writeOutsideClaude writes).
func pluginSocket(t *testing.T, n *Node) *http.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "ccp")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "n.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var mu sync.Mutex
	conns := map[net.Conn]struct{}{}
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		acceptloop.Run(ctx, ln, t.Logf, func(c net.Conn) {
			mu.Lock()
			conns[c] = struct{}{}
			mu.Unlock()
			wg.Add(1)
			go func() {
				defer func() {
					mu.Lock()
					delete(conns, c)
					mu.Unlock()
					wg.Done()
				}()
				n.serveSock(ctx, c)
			}()
		})
	}()
	t.Cleanup(func() {
		cancel()
		_ = ln.Close()
		<-acceptDone // no handler can add a connection or outlive the test's cleanup now
		mu.Lock()
		for c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
		wg.Wait()
		_ = os.RemoveAll(dir)
	})
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		}}}
}

// shortPeerWait shortens how long a send waits for the session to take a message.
func shortPeerWait(t *testing.T, d time.Duration) {
	old := peerConfirmWait
	peerConfirmWait = d
	t.Cleanup(func() { peerConfirmWait = old })
}

// noPaneEnv makes every claude read as running outside the engines' panes (no pane variable in its environment).
func noPaneEnv(t *testing.T) {
	old := paneEnvOfPID
	paneEnvOfPID = func(int) map[string]string { return nil }
	t.Cleanup(func() { paneEnvOfPID = old })
}

// outsideClaude writes the sessions/<pid>.json of a claude outside Persona's panes (this test's own pid: alive),
// with its inbox, and the key file next to it.
func writeOutsideClaude(t *testing.T, home, id, entrypoint, status string, inbox *fakeInbox, extra map[string]any) {
	t.Helper()
	fields := map[string]any{"sessionId": id, "cwd": home, "kind": "interactive", "entrypoint": entrypoint, "status": status,
		"version": "2.1.308"}
	if inbox != nil {
		fields["messagingSocketPath"], fields["peerProtocol"] = inbox.path, 1
		fields["peerFeatures"] = []string{"notify_idle", "artifact_yield"}
	}
	for k, v := range extra {
		fields[k] = v
	}
	writeClaudeProc(t, home, os.Getpid(), fields)
	if inbox != nil {
		writeInboxKey(t, home, os.Getpid(), inbox.path, inbox.token)
	}
}

// writeClaudeRun writes a Claude transcript in dir whose lines carry these entrypoints, one exchange each.
func writeClaudeRun(t *testing.T, dir, id string, age time.Duration, entrypoints ...string) string {
	t.Helper()
	var b strings.Builder
	for i, ep := range entrypoints {
		fmt.Fprintf(&b, `{"type":"user","uuid":"u%d","timestamp":"2026-11-05T07:31:12Z","cwd":"/src/app","entrypoint":%q,"message":{"role":"user","content":[{"type":"text","text":"summarize the diff"}]}}`+"\n", i, ep)
		fmt.Fprintf(&b, `{"type":"assistant","uuid":"a%d","timestamp":"2026-11-05T07:31:20Z","entrypoint":%q,"message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`+"\n", i, ep)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, []byte(b.String()+strings.Repeat(" ", 4096)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	_ = os.Chtimes(p, at, at)
	return p
}

// useSignedInClaudeProbe isolates restart tests from the developer machine's Claude login and CLI version.
func useSignedInClaudeProbe(t *testing.T) {
	t.Helper()
	fakeClaudeHomeBash(t, `case " $* " in
  *" auth status "*) echo '{"loggedIn":true,"authMethod":"api_key_helper","apiProvider":"firstParty"}'; exit 0 ;;
  *" --version"*) echo '2.1.308' ;;
esac
`)
}

// claudeHome lays out a home with the default ~/.claude and a profile directory, each with a transcript.
func claudeHome(t *testing.T) (*Node, string) {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	profile := filepath.Join(home, ".config", "cc", "work")
	for dir, id := range map[string]string{filepath.Join(home, ".claude"): "aaaaaaaa-0000-0000-0000-000000000001", profile: "bbbbbbbb-0000-0000-0000-000000000002"} {
		p := filepath.Join(dir, "projects", "-src-app")
		_ = os.MkdirAll(p, 0o700)
		_ = os.WriteFile(filepath.Join(p, id+".jsonl"), []byte("{}\n"), 0o600)
		_ = os.MkdirAll(filepath.Join(dir, "sessions"), 0o700)
	}
	n := &Node{home: home, paths: map[string]string{}, cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return map[int]procEnv{4242: {ConfigDir: profile}} }
	return n, profile
}

func workingClaude() map[string]any {
	return claudeAgent(sidA, proto.StatusWorking, "w1:p1", "w1:t1", "w1", "/tmp/s", "")
}

func claudeCmd(launcher, args, dir string, q func(string) string) string {
	return inAgentEnv(dir, "HERDR_AGENT=claude "+launcher+" "+args+" --settings "+q(filepath.Join(dir, "claude-settings.json"))+
		" --mcp-config "+q(filepath.Join(dir, "mcp.json"))+" --allowedTools "+q(ownToolsRule), q)
}

func claudeTakes(class, content string) bool { return peer.Takes(class, content) }

func (p *fakePlugin) messages() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]map[string]any(nil), p.got...)
}

func (p *fakePlugin) take(m map[string]any) {
	p.mu.Lock()
	p.got = append(p.got, m)
	mode := p.mode
	p.mu.Unlock()
	text, _ := m["text"].(string)
	switch mode {
	case "submit":
		line, _ := json.Marshal(map[string]any{"type": "user", "uuid": newUUID(), "sessionId": p.session,
			"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "message": map[string]any{"role": "user", "content": text},
			"origin": map[string]any{"kind": "plugin", "name": "persona", "asUser": true}, "promptSource": "system"})
		f, err := os.OpenFile(p.transcript, os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = f.Write(append(line, '\n'))
			_ = f.Close()
		}
		pluginPost(p.t, p.c, "ack", map[string]any{"session_id": p.session, "id": m["id"], "submitted": true})
	case "queue":
		line, _ := json.Marshal(map[string]any{"type": "queue-operation", "operation": "enqueue", "sessionId": p.session,
			"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "content": text})
		f, err := os.OpenFile(p.transcript, os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = f.Write(append(line, '\n'))
			_ = f.Close()
		}
		pluginPost(p.t, p.c, "ack", map[string]any{"session_id": p.session, "id": m["id"], "submitted": true})
	case "refuse":
		pluginPost(p.t, p.c, "ack", map[string]any{"session_id": p.session, "id": m["id"], "submitted": false, "reason": "late"})
	}
}

func startFakePlugin(t *testing.T, c *http.Client, session, transcript, mode string) *fakePlugin {
	return startFakePluginAs(t, c, session, transcript, mode, "0.1.0", nil)
}

// fakePlugin is Persona's plugin in a session: it polls, and does with each message what its mode says. "submit"
// writes the prompt into the transcript as Claude Code does for a plugin's asUser prompt, then says submitted;
// "queue" writes the queue entry Claude Code writes for one submitted while a turn runs or a dialog waits, then says
// submitted; "refuse" says it did not submit; "silent" takes the message and does nothing.
type fakePlugin struct {
	t          *testing.T
	c          *http.Client
	session    string
	transcript string

	mu    sync.Mutex
	mode  string
	got   []map[string]any
	ready chan struct{} // the first authenticated HTTP poll completed
}

// startFakePluginAs is startFakePlugin for a plugin of version with capabilities (0.2.0: busy_input, interrupt).
func startFakePluginAs(t *testing.T, c *http.Client, session, transcript, mode, version string, caps []string) *fakePlugin {
	p := &fakePlugin{t: t, c: c, session: session, transcript: transcript, mode: mode, ready: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		var ready sync.Once
		for ctx.Err() == nil {
			b, _ := json.Marshal(map[string]any{"session_id": session, "plugin_version": version, "engine_version": "2.1.308", "capabilities": caps, "wait_ms": 1000})
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://persona/claude-plugin/v1/poll", strings.NewReader(string(b)))
			res, err := c.Do(req)
			if err != nil {
				select {
				case <-ctx.Done():
				case <-time.After(20 * time.Millisecond):
				}
				continue
			}
			var answer struct {
				Messages []map[string]any `json:"messages"`
			}
			decodeErr := json.NewDecoder(res.Body).Decode(&answer)
			res.Body.Close()
			if res.StatusCode == http.StatusOK && decodeErr == nil {
				ready.Do(func() { close(p.ready) })
			}
			for _, m := range answer.Messages {
				p.take(m)
			}
		}
	}()
	return p
}

// fakeClaudeIn is a headless claude's stdin: it keeps the user messages written to it and answers the queue's
// control requests as Claude Code 2.1.322 does (assistant_queue.go).
type fakeClaudeIn struct {
	p *assistantProc

	mu       sync.Mutex
	users    []fakeUserLine
	controls []map[string]any
	taken    map[string]bool // ids claude took in already: cancel_async_message answers cancelled false
	sendNow  string          // the interrupt's send_now answer
	refuse   string          // an error for every control request (a Claude Code without them)
	// queueAtOnce: claude says it queued a user message before the write returns, as its reader may get the line
	// before the writer goes on (assistant_round_hold_test.go).
	queueAtOnce bool
	failUsers   error                        // the write of every user message fails with it
	onControl   func(request map[string]any) // runs before a control request is answered, no lock held
}

type fakeUserLine struct {
	id   string
	text string // the last text block: the user's words
}

func (f *fakeClaudeIn) Write(b []byte) (int, error) {
	var m struct {
		Type      string         `json:"type"`
		UUID      string         `json:"uuid"`
		RequestID string         `json:"request_id"`
		Request   map[string]any `json:"request"`
		Message   struct {
			Content []map[string]any `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return 0, err
	}
	var answer *assistantControlResponse
	f.mu.Lock()
	switch m.Type {
	case "user":
		if err := f.failUsers; err != nil {
			f.mu.Unlock()
			return 0, err
		}
		text, _ := m.Message.Content[len(m.Message.Content)-1]["text"].(string)
		f.users = append(f.users, fakeUserLine{id: m.UUID, text: text})
		if f.queueAtOnce {
			defer f.p.commandLifecycle(m.UUID, "queued")
		}
	case "control_request":
		f.controls = append(f.controls, m.Request)
		a := assistantControlResponse{RequestID: m.RequestID, Subtype: "success"}
		switch {
		case f.refuse != "":
			a.Subtype, a.Error = "error", f.refuse
		case m.Request["subtype"] == "cancel_async_message":
			id, _ := m.Request["message_uuid"].(string)
			a.Response, _ = json.Marshal(map[string]bool{"cancelled": !f.taken[id]})
		case m.Request["subtype"] == "interrupt":
			a.Response, _ = json.Marshal(map[string]any{"send_now": f.sendNow})
		}
		answer = &a
	}
	onControl := f.onControl
	f.mu.Unlock()
	if answer != nil {
		if onControl != nil {
			onControl(m.Request)
		}
		f.p.controlResponse(*answer)
	}
	return len(b), nil
}

func (f *fakeClaudeIn) Close() error { return nil }

func (f *fakeClaudeIn) userLines() []fakeUserLine {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.users)
}

func (f *fakeClaudeIn) requests() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.controls)
}

func writeFakeClaudeTranscript(t *testing.T, n *Node, id string) {
	t.Helper()
	dir := filepath.Join(n.home, ".claude", "projects", "-assistant")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(`{"type":"user"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fakeClaudeHome puts a fake claude on PATH, run through the interactive zsh the assistant starts in.
func fakeClaudeHome(t *testing.T, script string) {
	t.Helper()
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("no zsh")
	}
	fakeClaudeHomeFiles(t, script)
}

// fakeClaudeSignedIn, put before a fake claude's script, answers the sign-in check (`claude auth status --json`,
// claudeauth.go) as a signed-in Claude Code. A cold start in a new private profile and the launcher check ask it
// first; a script that does not answer it keeps the check waiting out claudeAuthTimeout (20 s), after which the start
// or the check goes on just as it does for a signed-in profile.
const fakeClaudeSignedIn = `case " $* " in *" auth status "*) echo '{"loggedIn":true}'; exit 0 ;; esac
`

// fakeClaudeHomeBash uses the assistant's production bash fallback for a regression that must execute without zsh.
func fakeClaudeHomeBash(t *testing.T, script string) {
	t.Helper()
	// bash is the login shell where zsh is missing; a Windows node runs PowerShell, and a bare bash there is WSL's.
	if _, err := exec.LookPath("bash"); err != nil && runtime.GOOS != "windows" {
		t.Fatalf("no bash: %v", err)
	}
	fakeClaudeHomeFiles(t, script)
	// Only here: the launcher profile probe dates every shell file it reads (assistant_profile_probe.go), and the
	// zsh fixtures settle only ~/.zshrc, so a fresh ~/.bashrc beside it would read as a profile still being edited.
	bashrc := filepath.Join(os.Getenv("HOME"), ".bashrc")
	_ = os.WriteFile(bashrc, nil, 0o600)
	settleFile(t, bashrc)
}

func fakeClaudeHomeFiles(t *testing.T, script string) {
	t.Helper()
	// Short: tests put the node's data directory at $HOME/.persona, and the runner's socket mirror lives under
	// $HOME/.cache when a data directory is too long for its sockets.
	home := shortTempDir(t)
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	fakeexe.WriteMode(t, filepath.Join(bin, "claude"), "#!/bin/sh\n"+script, 0o700) // claude.exe on Windows (#32726)
	_ = os.WriteFile(filepath.Join(home, ".zshrc"), nil, 0o600)
	// The launcher's zsh is a login shell on macOS (shellFlagFor), and /etc/zprofile's path_helper puts /etc/paths and
	// /etc/paths.d ahead of the PATH below: Homebrew's /opt/homebrew/bin among them, so a claude installed there would
	// answer instead of the fake. The shell keeps the PATH it started with, as on Linux, where it is no login shell:
	// ~/.zshenv, read before /etc/zprofile, keeps it, and ~/.zprofile, read after, puts it back. Both are dated back
	// (settleFile), as a profile nobody is editing.
	for name, text := range map[string]string{
		".zshenv":   "persona_test_path=$PATH\n",
		".zprofile": "[[ -n $persona_test_path ]] && PATH=$persona_test_path\n",
	} {
		path := filepath.Join(home, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		settleFile(t, path)
	}
	// The fake claude is meant to work, so mark its first-run setup finished: the launcher check's onboarding gate
	// (claudeonboarding.go) otherwise stops before it ever runs.
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"hasCompletedOnboarding":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	path := bin + string(os.PathListSeparator) + "/usr/bin" + string(os.PathListSeparator) + "/bin"
	if runtime.GOOS == "windows" {
		path = bin // PowerShell starts claude.exe from here; Windows has no /usr/bin
	}
	t.Setenv("PATH", path)
	// The launcher assertions are about what the launcher declares, not what the developer's own shell exports (a
	// gateway of its own included: tool search follows it, #10365, and resumeModelOf follows claudeModelVars).
	for _, k := range append([]string{"CLAUDE_CODE_AUTO_COMPACT_WINDOW", "CLAUDE_CODE_MAX_CONTEXT_TOKENS", "ENABLE_TOOL_SEARCH", "ANTHROPIC_BASE_URL"}, claudeModelVars...) {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	// Nor the machine's managed Claude Code policy (claudeEndpoint and resumeModelOf read it first).
	managed := claudeManagedSettingsFiles
	managedPaths, managedDirs := claudeManagedSettings, claudeManagedSettingsDirs
	claudeManagedSettingsFiles = func() []string { return nil }
	claudeManagedSettings, claudeManagedSettingsDirs = nil, nil
	t.Cleanup(func() {
		claudeManagedSettingsFiles = managed
		claudeManagedSettings, claudeManagedSettingsDirs = managedPaths, managedDirs
	})
}

// runFakeClaudeUsageCLI implements both Claude Code's stream-json control protocol and `-p /usage` for tests.
// Invoked from TestMain before the test harness unsets CLAUDE_CONFIG_DIR.
func runFakeClaudeUsageCLI() {
	if os.Getenv("PERSONA_TEST_REQUIRE_WRAPPER") == "1" && os.Getenv("PERSONA_TEST_CLAUDE_WRAPPER") != "1" {
		os.Exit(1)
	}
	cfgEnv, set := os.LookupEnv("CLAUDE_CONFIG_DIR")
	dir := cfgEnv
	if !set {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".claude")
	}
	if _, err := os.Stat(filepath.Join(dir, "fixture-control")); err != nil {
		if h := os.Getenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR"); h != "" {
			dir = h
		}
	}
	val := "<unset>"
	if set {
		val = cfgEnv
	}
	_ = os.WriteFile(filepath.Join(dir, "fixture-config-dir-env"), []byte(val), 0o600)
	f, err := os.OpenFile(filepath.Join(dir, "fixture-count"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		_, _ = f.WriteString("1\n")
		_ = f.Close()
	}

	args := os.Args
	// The --settings this invocation got, so a test can read what a directory's claude is started with. The file itself
	// lives in the probe's own temporary directory and is gone by the time the test looks.
	if i := slices.Index(args, "--settings"); i >= 0 && i+1 < len(args) {
		rec := map[string]any{"path": args[i+1]}
		if st, err := os.Stat(args[i+1]); err == nil {
			rec["mode"] = st.Mode().Perm().String()
		}
		if b, err := os.ReadFile(args[i+1]); err == nil {
			var s map[string]any
			if json.Unmarshal(b, &s) == nil {
				rec["settings"] = s
			}
		}
		if b, err := json.Marshal(rec); err == nil {
			if f, err := os.OpenFile(filepath.Join(dir, "fixture-settings"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
				_, _ = f.Write(append(b, '\n'))
				_ = f.Close()
			}
		}
	}
	if slices.Contains(args, "/usage") {
		body, _ := os.ReadFile(filepath.Join(dir, "fixture-print"))
		_, _ = os.Stdout.Write(body)
		return
	}

	// As Claude Code does: sessions/<pid>.json while it runs, removed when it ends on its own (end of input), left
	// behind when it is killed.
	register := os.Getenv("PERSONA_TEST_CLAUDE_USAGE_REGISTER") == "1"
	if register {
		reg := filepath.Join(dir, "sessions", strconv.Itoa(os.Getpid())+".json")
		_ = os.MkdirAll(filepath.Dir(reg), 0o700)
		_ = os.WriteFile(reg, []byte(`{"pid":`+strconv.Itoa(os.Getpid())+`}`), 0o600)
		defer os.Remove(reg)
	}

	scanner := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		var msg struct {
			Type      string `json:"type"`
			RequestID string `json:"request_id"`
			Request   struct {
				Subtype string `json:"subtype"`
			} `json:"request"`
		}
		if json.Unmarshal(scanner.Bytes(), &msg) != nil || msg.Type != "control_request" {
			continue
		}
		switch msg.Request.Subtype {
		case "initialize":
			body, _ := os.ReadFile(filepath.Join(dir, "fixture-control"))
			if strings.TrimSpace(string(body)) == "init-crash" {
				os.Exit(1)
			}
			_ = out.Encode(map[string]any{
				"type": "control_response",
				"response": map[string]any{
					"subtype":    "success",
					"request_id": msg.RequestID,
					"response":   map[string]any{"account": map[string]any{"subscriptionType": "Claude Pro"}},
				},
			})
		case "get_usage":
			body, err := os.ReadFile(filepath.Join(dir, "fixture-control"))
			if err != nil {
				os.Exit(1)
			}
			switch strings.TrimSpace(string(body)) {
			case "block":
				_ = os.WriteFile(filepath.Join(dir, "fixture-started"), nil, 0o600)
				continue // stay blocked in scanner.Scan() until killed by cancel
			case "unsupported":
				_ = out.Encode(map[string]any{
					"type": "control_response",
					"response": map[string]any{
						"subtype":    "error",
						"request_id": msg.RequestID,
						"error":      "Unsupported control request subtype: get_usage",
					},
				})
				return
			default:
				_ = out.Encode(map[string]any{
					"type": "control_response",
					"response": map[string]any{
						"subtype":    "success",
						"request_id": msg.RequestID,
						"response":   json.RawMessage(body),
					},
				})
				if register {
					continue // wait for more input, as Claude Code does
				}
				return
			}
		}
	}
}

func hookCommands(t *testing.T, s map[string]any, event string) []string {
	t.Helper()
	hooks, _ := s["hooks"].(map[string]any)
	list, _ := hooks[event].([]any)
	var out []string
	for _, m := range list {
		for _, h := range m.(map[string]any)["hooks"].([]any) {
			out = append(out, h.(map[string]any)["command"].(string))
		}
	}
	return out
}

// claudeComesUp lists the claude a start types into pane w1:p1 as the session it starts (--session-id or --resume),
// its empty input box on the screen, when up says yes to the typed command.
func claudeComesUp(t *testing.T, f *fakeHerdr, cwd string, up func(typed string) bool) {
	t.Helper()
	plain, ansi := screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi")
	comesUpWhen(f, "w1:p1", up)
	f.after(func(c herdrCall) {
		if c.Method != "pane.send_input" || str(c.Params["pane_id"]) != "w1:p1" {
			return
		}
		typed := str(c.Params["text"])
		if !up(typed) {
			return
		}
		id := ""
		if m := sessionIDArg.FindStringSubmatch(typed); m != nil {
			id = m[1]
		} else if i := strings.Index(typed, "--resume "); i >= 0 {
			id = strings.Fields(typed[i+len("--resume "):])[0]
		}
		if id != "" {
			f.setScreens("w1:p1", plain, ansi)
			f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(id, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, "")}, nil))
		}
	})
}

func claudeIn(pane, id, status string) host.Agent {
	return host.Agent{Agent: "claude", AgentSession: &host.AgentSession{Kind: "id", Value: id}, AgentStatus: status,
		PaneID: pane, Cwd: "/work/repo"}
}
