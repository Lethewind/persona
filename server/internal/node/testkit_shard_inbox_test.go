package node

import (
	"bufio"
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/proto"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Universal inbox helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

// users are the user lines the inbox read.
func (f *fakeInbox) users() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, l := range f.lines {
		if l["type"] == "user" {
			out = append(out, l)
		}
	}
	return out
}

func (f *fakeInbox) conn(c net.Conn) {
	defer c.Close()
	f.mu.Lock()
	mode := f.mode
	f.mu.Unlock()
	if mode == "drop-auth" {
		return
	}
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 64<<10), peerLineMax+64)
	authed := false
	first := true
	for sc.Scan() {
		var m map[string]any
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			return
		}
		f.mu.Lock()
		f.lines = append(f.lines, m)
		f.mu.Unlock()
		if m["type"] == "auth" {
			if first {
				authed = m["token"] == f.token
				if !authed && f.requireAut {
					return
				}
			}
			first = false
			continue
		}
		first = false
		if f.requireAut && !authed {
			return
		}
		if m["type"] != "user" {
			continue
		}
		content, _ := m["message"].(map[string]any)["content"].(string)
		var line []byte
		switch {
		case mode == "discard":
			continue // refused, dropped or expired: nothing written
		case mode == "take" || (mode == peerModeBypass || mode == peerModePrompting) && claudeTakes(mode, content):
			line, _ = json.Marshal(map[string]any{"type": "queue-operation", "operation": "enqueue",
				"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "content": "Another Claude session sent a message:\n" + content})
		default: // held for approval: Claude Code's notice in the transcript (peerHeldSeen)
			name := ""
			if e := claudeEnvelopeRe.FindStringSubmatch(content); e != nil {
				name = e[4]
			}
			line, _ = json.Marshal(map[string]any{"type": "system", "subtype": "informational", "level": "warning",
				"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
				"content": "Held peer message — from an unidentified session [verified pid 1] (peer claims name: " + name +
					"); preview: «…» — not delivered to Claude (1 held). Review it below."})
		}
		file, err := os.OpenFile(f.transcript, os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = file.Write(append(line, '\n'))
			_ = file.Close()
		}
	}
}

func (f *fakeInbox) serve() {
	for {
		c, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.conn(c)
	}
}

// newFakeInbox listens where a claude's messagingSocketPath would be (listenFakeInbox, per platform).
func newFakeInbox(t *testing.T, transcript string) *fakeInbox {
	t.Helper()
	ln, path := listenFakeInbox(t)
	f := &fakeInbox{t: t, ln: ln, path: path, token: "0123456789abcdef0123456789abcdef", requireAut: peerAuthRequired,
		transcript: transcript, mode: "take"}
	go f.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return f
}

// setMode changes how the inbox treats the next connections. The accept loop is already running, and the socket
// between the node and the inbox orders nothing for the race detector, so the mode is written under the lock that
// each connection reads it under.
func (f *fakeInbox) setMode(mode string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode = mode
}

// fakeInbox is a Claude Code peer inbox as 2.1.308 runs one (claudepeer.go): a socket or pipe whose connections are
// one JSON object per line; the first line must be {"type":"auth","token":…} where the inbox requires auth; a user
// line is taken (the transcript gets a queue-operation, as the session writes when it queues a message), held (taken
// but not run, nothing written: a bypass session waiting for the person at the computer) or left alone. Nothing is
// ever written back on the connection.
type fakeInbox struct {
	t          *testing.T
	ln         net.Listener
	path       string // messagingSocketPath
	token      string
	requireAut bool
	transcript string // where a taken message is written

	mu    sync.Mutex
	mode  string           // "take" (default), "hold" (its notice written), "discard" (nothing written), "drop-auth" (close at once, like a bad auth line), or a session's class, "bypass" / "prompting" (claudeTakes, else hold); setMode
	lines []map[string]any // every line read, auth lines included
}

func inboxPriority(t *testing.T, inbox *fakeInbox, i int) (priority, content string) {
	t.Helper()
	users := inbox.users()
	if len(users) <= i {
		t.Fatalf("the inbox read %d messages, want message %d", len(users), i+1)
	}
	priority, _ = users[i]["priority"].(string)
	content, _ = users[i]["message"].(map[string]any)["content"].(string)
	return priority, content
}

// envelopeHead is the first line (the envelope's opening tag) of the i-th message the inbox read.
func envelopeHead(t *testing.T, inbox *fakeInbox, i int) string {
	t.Helper()
	us := inbox.users()
	if len(us) <= i {
		t.Fatalf("the inbox read %d messages, want %d", len(us), i+1)
	}
	content, _ := us[i]["message"].(map[string]any)["content"].(string)
	h, _, _ := strings.Cut(content, "\n")
	return h
}

// writeInboxKey writes <pid>.<sha256>.key as Claude Code does.
func writeInboxKey(t *testing.T, home string, pid int, socket, token string) {
	t.Helper()
	name := peerKeyName(pid, socket)
	if name == "" {
		t.Fatalf("no key name for %s", socket)
	}
	b, _ := json.Marshal(map[string]any{"peerToken": token, "procStartFt": "1", "pidDomain": "test:host"})
	if err := os.WriteFile(filepath.Join(home, ".claude", "sessions", name), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func dialBuiltinAgyForInbox(t *testing.T, n *Node, instance string, capOverrides map[string]any) (*fakeRuntime, *runtimeConn) {
	t.Helper()
	n.runtimeHost.agy().mu.Lock()
	n.runtimeHost.agy().instance = instance
	n.runtimeHost.agy().mu.Unlock()
	fr := dialRuntime(t, n, builtinAgyInboxHello(instance, capOverrides))
	var conn *runtimeConn
	waitFor(t, "built-in agy registered", func() bool {
		conn = n.runtimeOf(agyAgent)
		return conn != nil && conn.ready
	})
	// dialRuntime dials from the test process itself, so serveConn zeros h.pid as a same-process relay; assign the
	// test runner's PID as the companion PID so spawnTestWorkerChild(t) is verified as a real strict descendant.
	conn.mu.Lock()
	conn.pid = os.Getpid()
	conn.mu.Unlock()
	return fr, conn
}

func newManualDeadlineContext(parent context.Context) (*manualDeadlineContext, func()) {
	c := &manualDeadlineContext{
		Context: parent,
		done:    make(chan struct{}),
	}
	return c, func() {
		c.once.Do(func() {
			c.mu.Lock()
			c.err = context.DeadlineExceeded
			c.mu.Unlock()
			close(c.done)
		})
	}
}

func spawnTestWorkerChild(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestAgyInboxWorkerHelper$")
	cmd.Env = append(os.Environ(), "PERSONA_TEST_INBOX_WORKER_HELPER=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd.Process.Pid
}

func builtinAgyInboxHello(instance string, capOverrides map[string]any) map[string]any {
	caps := map[string]any{
		"start":                 true,
		"send":                  true,
		"interrupt":             true,
		"close":                 true,
		"modes":                 true,
		"model":                 true,
		"assistant":             true,
		"assistant_environment": true,
		"inbox_policy":          true,
	}
	for k, v := range capOverrides {
		caps[k] = v
	}
	return map[string]any{
		"runtime":  agyRuntimeID,
		"name":     "Antigravity",
		"agent":    agyAgent,
		"launcher": agyAgent,
		"instance": instance,
		"caps":     caps,
	}
}

func newInboxReadOnlyFixture(t *testing.T, enabled bool, mode string) inboxReadOnlyFixture {
	t.Helper()
	home := t.TempDir()
	personaDir := filepath.Join(home, ".persona")
	assistantDir := filepath.Join(personaDir, "assistant")
	repo := filepath.Join(home, "repo")
	srcDir := filepath.Join(repo, "server", "internal", "node")
	for _, dir := range []string{
		assistantDir,
		srcDir,
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".config", "gh"),
		filepath.Join(home, ".lark-cli"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for path, data := range map[string]string{
		filepath.Join(repo, "a.txt"):                      "hello\nworld\n",
		filepath.Join(repo, "f"):                          "alpha\nbeta\n",
		filepath.Join(repo, "data.json"):                  `{"env":"dev","items":[{"name":"a"}]}`,
		filepath.Join(repo, ".env"):                       "SECRET=1\n",
		filepath.Join(personaDir, "hub.json"):             `{"token":"tok"}`,
		filepath.Join(personaDir, "secret.key"):           "top-secret\n",
		filepath.Join(home, ".ssh", "id_rsa"):             "PRIVATE KEY\n",
		filepath.Join(home, ".zshrc"):                     "export FOO=bar\n",
		filepath.Join(home, ".bash_history"):              "secret-cmd\n",
		filepath.Join(home, ".config", "gh", "hosts.yml"): "github.com:\n",
	} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	symlinkRoot := t.TempDir()
	if err := os.Symlink(assistantDir, filepath.Join(symlinkRoot, "link_to_persona")); err != nil {
		t.Fatal(err)
	}

	cfg := olCfg()
	cfg.Gates[0].Rules = []proto.LarkRule{
		{Method: "GET", Path: "/private", Action: "confirm"},
		{Method: "GET", Path: "**", Action: "allow"},
		{Method: "HEAD", Path: "**", Action: "allow"},
		{Method: "*", Path: "**", Action: "confirm"},
	}
	cfg.CLI = &proto.LarkCLI{Bin: "/nonexistent/lark-cli"}
	cfg.Policy = proto.CommandGatePolicy{AllowInboxLocalReadOnlyBash: enabled}

	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	n.home = home
	n.dir = personaDir
	n.setPolicy(cfg, time.Now().Add(time.Hour))
	n.larkRisks = map[string]string{
		"\x00im +messages-send":               "write",
		"\x00im +chat-messages-list":          "read",
		"\x00im +chat-search":                 "read",
		"\x00im +messages-resources-download": "write",
	}
	n.processes.Register(testThread, "", &assistantProc{id: testThread, agent: "claude", origin: originInbox, cwd: repo, exited: make(chan struct{})})
	if mode == "" {
		mode = proto.ModeDefault
	}
	n.persistModes(testThread, mode, "")
	fh.answer = func(proto.Interaction) proto.Resolution {
		no := false
		return proto.Resolution{Allow: &no}
	}
	return inboxReadOnlyFixture{n: n, fh: fh, home: home, repo: repo, symlinkRoot: symlinkRoot}
}

type inboxReadOnlyFixture struct {
	n           *Node
	fh          *fakeHub
	home        string
	repo        string
	symlinkRoot string
}
