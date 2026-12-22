package node

import (
	"bytes"
	"context"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistantskills"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Universal misc helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

// nodeTestHomeMarker carries the throw-away HOME across the partition children and the special re-exec modes.
const nodeTestHomeMarker = "PERSONA_NODE_TEST_HOME"

func strs(v any) []string {
	var out []string
	if l, ok := v.([]any); ok {
		for _, s := range l {
			out = append(out, str(s))
		}
	}
	return out
}

// withStartWaits shortens how long n's starts wait for the shell to run claude, then for claude's input box. Set on n
// before its first start, not on package variables: a start another test left running still reads its own node's.
func withStartWaits(n *Node, start, ready time.Duration) {
	n.claudeStart, n.claudeReady = start, ready
	n.readyPoll = 0 // timing-sensitive tests keep the production cadence
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func personaDir(home string) string { return filepath.Join(home, ".persona") }

// waitReports waits until the resume report for pane has completed its per-pane turn. It follows the actual
// asynchronous work rather than sleeping for a guessed amount of time before asserting that nothing was sent.
func waitReports(n *Node, pane string) {
	unlock := n.resumes.Lock(pane)
	unlock()
}

// waitCalls waits until the fake has recorded at least n calls of method.
func waitCalls(t *testing.T, f *fakeHerdr, method string, n int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for len(f.trace(method)) < n {
		if time.Now().After(deadline) {
			t.Fatalf("waited for %d %s calls; got:\n  %s", n, method, strings.Join(f.trace(), "\n  "))
		}
		time.Sleep(10 * time.Millisecond) // sleep-ok: deadline-bounded poll of an in-memory fake trace recorded from RPC goroutines, which exposes no signal channel
	}
}

func sendKeys(pane string, keys ...string) string {
	return call("pane.send_keys", map[string]any{"pane_id": pane, "keys": keys})
}

func paneGet(pane string) string { return call("pane.get", map[string]any{"pane_id": pane}) }

func agentGet(pane string) string { return call("agent.get", map[string]any{"target": pane}) }

func readANSI(pane string) string {
	return call("pane.read", map[string]any{"pane_id": pane, "source": "visible", "lines": 60, "format": "ansi", "strip_ansi": false})
}

func readVisible(pane string) string {
	return call("pane.read", map[string]any{"pane_id": pane, "source": "visible", "lines": 60})
}

func pluginToolsRule(dir string) string {
	return ownToolsRule + ",Bash(sh " + filepath.Join(assistantskills.PluginPath(filepath.Join(dir, "agent-plugin")), "skills", "persona-office", "scripts", "office.sh") + " *)"
}

const startID = "0e000000-0000-4000-8000-0000000000aa"

func withWindowsRestore(t *testing.T, config string) {
	t.Helper()
	withPaneShell(t, "")
	old := herdrRestoreShells
	herdrRestoreShells = windowsRestoreShells
	t.Cleanup(func() { herdrRestoreShells = old })
	withPowerShellTestBash(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	path := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("HERDR_CONFIG_PATH", path)
	if config == noConfig {
		return
	}
	body := "[terminal]\n"
	if config != "" {
		body += "default_shell = " + strconv.Quote(config) + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

const noConfig = "\x00no config file"

// connDeadline bounds one connection: a client that never writes its line cannot hold up the calls behind it.
// PaneCloseIf keeps its connection idle during the final safety checks.
const connDeadline = 30 * time.Second

func powerShellStartFileCommand(file string) (string, bool) {
	if !strings.HasPrefix(filepath.Base(file), startScriptPrefix) || filepath.Ext(file) != ".ps1" {
		return "", false
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return "", false
	}
	// powerShellStartScript wraps the prelude and command in a try block to restore the pane's environment.
	_, body, ok := strings.Cut(string(b), "\ntry {\n")
	end := strings.LastIndex(body, "\n} catch {")
	if !ok || end < 0 {
		return "", false
	}
	return body[:end], true
}

// W10-1e1: shared cluster fixtures/helpers referenced across shard boundaries or by untagged
// tests. Moved here (not copied) from the cluster test files; every shard compiles this file.

// fakeSocketName is a short unique name for a test inbox (an AF_UNIX path must stay under ~104 bytes).
func fakeSocketName() string {
	return fmt.Sprintf("p%d-%s", os.Getpid(), strconv.FormatInt(time.Now().UnixNano()%1e9, 36))
}

func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func stubProcesses(t *testing.T, fn func(context.Context, string) (bool, error)) {
	t.Helper()
	old := processCwdsIn
	processCwdsIn = fn
	t.Cleanup(func() { processCwdsIn = old })
}

// lockedLog is a log the test reads while the node writes it.
type lockedLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

// fakeModelRunCLIHome creates a temporary HOME with a fake executable named bin (and registers it in launcherCache with agent)
// so model.run executes the script through the real login shell without touching host CLIs or user config.

// freshOffline drops the cached scan of offline transcripts (20 s), so the next list sees the ones a test just wrote.
func freshOffline() {
	offlineCache.Lock()
	offlineCache.at, offlineCache.list = time.Time{}, nil
	offlineCache.Unlock()
}

func lookupEnv(env []string, key string) (string, bool) {
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			return v, true
		}
	}
	return "", false
}

func ptr[T any](v T) *T { return &v }

// argAfter is what follows name in args ("" when it is not there).
func argAfter(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// asBash runs script the way the node does where the login shell is bash (`bash -ic`), with defs as the ~/.bashrc,
// in asNode's minimal environment (without fixedBins).
func asBash(t *testing.T, defs, script string) string {
	t.Helper()
	return asBashIn(t, t.TempDir(), defs, script)
}

// zshHome skips the test where there is no zsh on Unix, else makes a temporary home the login shell (zsh) reads its
// startup files from.
func zshHome(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("zsh"); err != nil || runtime.GOOS == "windows" {
		t.Skip("uses zsh on Unix")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	t.Setenv("SHELL", "/bin/zsh")
	return home
}

// asBashIn is asBash with dir as the HOME, for a test that puts something in it first.
func asBashIn(t *testing.T, dir, defs, script string) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	if err := os.WriteFile(filepath.Join(dir, ".bashrc"), []byte(defs), 0o600); err != nil {
		t.Fatal(err)
	}
	script = strings.ReplaceAll(script, fixedBins, "")
	cmd := exec.CommandContext(context.Background(), bash, "-ic", script)
	cmd.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin", "USER=tester", "TERM=dumb"}
	out, err := cmd.Output()
	if err != nil && len(out) == 0 {
		t.Fatalf("bash: %v", err)
	}
	return string(out)
}

func appendLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		if _, err := f.WriteString(l + "\n"); err != nil {
			t.Fatal(err)
		}
	}
}

// fixedBins are the bin directories launcherScript looks for codex, traex and omp in besides the PATH and
// ~/.local/bin. They are this machine's, not the test's: asNode leaves them out (#5547).
const fixedBins = ":/opt/homebrew/bin:/usr/local/bin"

type manualDeadlineContext struct {
	context.Context
	done chan struct{}
	once sync.Once
	mu   sync.Mutex
	err  error
}

func (c *manualDeadlineContext) Done() <-chan struct{} { return c.done }

func (c *manualDeadlineContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}
