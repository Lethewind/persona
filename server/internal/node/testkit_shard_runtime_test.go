package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Universal runtime helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

func setRuntimeAnswer(host *fakeRuntime, fn func(string, json.RawMessage) (any, error)) {
	host.mu.Lock()
	host.answer = fn
	host.mu.Unlock()
}

// serveSocket accepts (and closes) connections on sock until the test ends.
func serveSocket(t *testing.T, sock string) {
	ln, err := herdr.Listen(sock)
	if err != nil {
		t.Errorf("listen %s: %v", sock, err)
		return
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
}

// paseoWorkspacesHello is Paseo keeping workspaces of its own (caps.workspaces, runtimeworkspaces.go).
func paseoWorkspacesHello() map[string]any {
	h := paseoHello()
	caps := h["caps"].(map[string]any)
	caps["workspaces"] = true
	return h
}

func runtimeRepoNode(t *testing.T) *runtimeRepo {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Sample Dev")
	t.Setenv("GIT_AUTHOR_EMAIL", "dev@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Sample Dev")
	t.Setenv("GIT_COMMITTER_EMAIL", "dev@example.com")
	n, _ := runtimeNode(t)
	if err := n.useEngine(context.Background(), proto.EnginePaseo); err != nil {
		t.Fatal(err)
	}
	r := &runtimeRepo{n: n}
	r.repo = resolved(t, mkdir(t, filepath.Join(t.TempDir(), "proj")))
	r.trees = filepath.Join(resolved(t, t.TempDir()), "worktrees", "abcd1234")
	runPullGit(t, r.repo, "init", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(r.repo, "app.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runPullGit(t, r.repo, "add", "app.txt")
	runPullGit(t, r.repo, "commit", "-m", "first")
	runPullGit(t, r.repo, "branch", "spare")
	r.rt = dialRuntime(t, n, paseoWorkspacesHello())
	r.rt.answer = func(method string, params json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		switch method {
		case "workspace.prepare":
			return map[string]any{"checkouts": r.trees}, nil
		case "workspace.create":
			r.creates.Add(1)
			branch, name := str(p["branch"]), str(p["name"])
			if branch == "" {
				branch = fmt.Sprintf("generated-%d", r.creates.Load())
			}
			if name == "" {
				name = branch
			}
			dest := filepath.Join(r.trees, name)
			args := []string{"worktree", "add", "--", dest, branch}
			if p["create_branch"] == true {
				args = []string{"worktree", "add", "-b", branch, "--", dest, str(p["base"])}
			}
			if err := os.MkdirAll(r.trees, 0o755); err != nil {
				return nil, err
			}
			if _, err := git(context.Background(), str(p["cwd"]), args...); err != nil {
				return nil, err
			}
			return map[string]any{"workspace": map[string]any{"workspace_id": fmt.Sprintf("wks_new%d", r.creates.Load()), "title": branch,
				"cwd": dest, "kind": "worktree", "branch": branch, "space_id": "prj_1", "space_name": "proj", "repo_root": r.repo, "owned": true}}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	r.mainWorkspace = map[string]any{"workspace_id": "wks_main", "title": "main", "cwd": r.repo, "kind": "checkout", "branch": "main",
		"space_id": "prj_1", "space_name": "proj", "repo_root": r.repo}
	_ = r.rt.peer.Notify("runtime.workspaces", map[string]any{"workspaces": []any{r.mainWorkspace}})
	waitFor(t, "the runtime's workspaces", func() bool { return n.isRuntimeWorkspace("wks_main") })
	return r
}

func dialRuntime(t *testing.T, n *Node, hello map[string]any) *fakeRuntime {
	t.Helper()
	return dialRuntimeAt(t, n.runtimeHost.path, hello)
}

// dialRuntimeAt connects a fake runtime to the runtime socket at path and says hello.
func dialRuntimeAt(t *testing.T, path string, hello map[string]any) *fakeRuntime {
	t.Helper()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	return runtimeOn(t, c, hello)
}

func dshHello() map[string]any {
	return map[string]any{"runtime": "dsh", "name": "DSH", "version": "test", "launcher": "dsh", "launcher_model": "DeepSeek",
		"caps": map[string]any{"start": true, "send": true, "interrupt": true, "rename": true}}
}

// fakeRuntime is a runtime: what it was asked, and how it answers.
type fakeRuntime struct {
	answerCtx rpc.Handler
	peer      *rpc.Peer
	conn      net.Conn
	mu        sync.Mutex
	calls     []string
	params    map[string][]json.RawMessage
	answer    func(method string, params json.RawMessage) (any, error)
	events    []string       // event names the node pushed, in order
	hubs      []bool         // runtime.hub pushes: whether a hub is connected
	driven    []string       // runtime.driven pushes: the sessions the hub started through another runtime
	helloR    map[string]any // what runtime.hello answered
	closed    chan struct{}  // closed when the connection ends (helloAt)
}

func listed(t *testing.T, n *Node) map[string]proto.Session {
	t.Helper()
	raw, err := nodeCall(t, n, "sessions.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var res struct {
		Sessions []proto.Session `json:"sessions"`
	}
	_ = json.Unmarshal(raw, &res)
	out := map[string]proto.Session{}
	for _, s := range res.Sessions {
		out[s.SessionID] = s
	}
	return out
}

// nodeCall is a current-manager call: an existing assistant conversation gets an explicit ordinary origin decision
// unless the fixture sets origin_known itself. nodeCallWithoutAttestation exercises older-manager/store-error upgrades.
func nodeCall(t *testing.T, n *Node, method string, params any) (json.RawMessage, error) {
	t.Helper()
	raw, _ := json.Marshal(params)
	if method == "assistant.send" || method == "session.send" {
		var p map[string]any
		if json.Unmarshal(raw, &p) == nil && p["session_id"] != "" && p["session_id"] != nil {
			if _, set := p["origin_known"]; !set {
				p["origin_known"] = true
				raw, _ = json.Marshal(p)
			}
		}
	}
	return nodeCallRaw(t, n, method, raw)
}

func nodeCallWithoutAttestation(t *testing.T, n *Node, method string, params any) (json.RawMessage, error) {
	t.Helper()
	raw, _ := json.Marshal(params)
	return nodeCallRaw(t, n, method, raw)
}

func (f *fakeRuntime) got(method string) []json.RawMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]json.RawMessage(nil), f.params[method]...)
}

func launchersFor(t *testing.T, n *Node, host string) listedLaunchers {
	t.Helper()
	params := map[string]any{}
	if host != "" {
		params["host"] = host
	}
	raw, err := nodeCall(t, n, "launchers.list", params)
	if err != nil {
		t.Fatal(err)
	}
	var ls listedLaunchers
	if err := json.Unmarshal(raw, &ls); err != nil {
		t.Fatal(err)
	}
	return ls
}

type listedLaunchers struct {
	Launchers []struct {
		proto.Launcher
		AgentType string `json:"agent_type"`
	} `json:"launchers"`
	Host        string `json:"host"`
	HostRuntime bool   `json:"host_runtime"`
}

// sameKindPaseoHello is Paseo's bridge on a machine shaped like the report's: Claude Code's and Codex's built-in
// providers off, a Claude Code provider, a Codex one, and one named like a launcher of the login shell's (krcc).
func sameKindPaseoHello() map[string]any {
	h := paseoHello()
	h["caps"] = map[string]any{"start": true, "send": true, "interrupt": true, "rename": true, "close": true, "modes": true,
		"resume": true, "readonly": true, "same_kind": true}
	efforts := []string{"low", "medium", "high", "max"}
	h["launchers"] = []map[string]any{
		{"name": "claude-sub", "agent": "claude", "model": "Fable", "models": []map[string]any{{"id": "fable[1m]", "default": true, "efforts": efforts}}},
		{"name": "codex-cpa", "agent": "codex", "model": "GPT", "prompt_optional": true, "models": []map[string]any{{"id": "gpt-x", "default": true, "efforts": efforts}}},
		{"name": "krcc", "agent": "claude", "model": "Opus", "models": []map[string]any{{"id": "opus-paseo", "default": true, "efforts": efforts}}},
	}
	return h
}

// shellLaunchersOf puts launchers in the login shell's list (as withShellLaunchers does with names alone), fresh, and
// restores the list and its settings after the test.
func shellLaunchersOf(t *testing.T, list ...proto.Launcher) {
	t.Helper()
	launcherCache.Lock()
	oldAt, oldList, oldSettings := launcherCache.at, launcherCache.list, launcherCache.settings
	launcherCache.at, launcherCache.list = time.Now(), list
	launcherCache.Unlock()
	t.Cleanup(func() {
		launcherCache.Lock()
		launcherCache.at, launcherCache.list, launcherCache.settings = oldAt, oldList, oldSettings
		launcherCache.Unlock()
	})
}

func (ls listedLaunchers) names() []string {
	var out []string
	for _, l := range ls.Launchers {
		out = append(out, l.Name+"/"+l.Source)
	}
	return out
}

func detachTestHub(rh *RuntimeHost, n *Node) {
	if b := rh.hub.Snapshot(); b.Value() == n {
		rh.detach(b)
	}
}

func listenNodeTestRuntime(ctx context.Context, n *Node, path string) (*RuntimeHost, error) {
	rh := newNodeTestRuntime(n, path)
	if err := listenTestRuntime(ctx, rh); err != nil {
		return nil, err
	}
	rh.attach(n)
	return rh, nil
}

// listenTestRuntime isolates the runtime protocol fixtures from the manager
// and hook endpoints. Production starts runtime acceptance with its owner.
func listenTestRuntime(ctx context.Context, rh *RuntimeHost) error {
	owner := newSocketOwner(filepath.Join(filepath.Dir(rh.path), "test-node.run"), nil, rh.path)
	if err := owner.check(ctx, rh.path, false, socketLockWait); err != nil {
		return err
	}
	rh.start(ctx, nil)
	rh.startAutoCompanions()
	rh.bgWG.Go(func() {
		defer owner.close(nil)
		defer rh.stop()
		owner.serve(ctx, rh.path, rh.logger.Printf, nil, func(c net.Conn, _ *socketBinding) {
			rh.bgWG.Go(func() { rh.serve(ctx, c) })
		})
	})
	return nil
}

func lookupTestRuntime(reg *runtimeRegistry, id string) *runtimeConn {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return reg.byRuntime(id)
}

// sharedHost is a resident node's runtime host on a short temp socket, listening until the test ends.
func sharedHost(t *testing.T) *RuntimeHost {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "jrh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	rh := testRuntimeHost(t, "test", filepath.Join(dir, "runtime.sock"))
	rh.logger = log.New(io.Discard, "", 0)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := listenTestRuntime(ctx, rh); err != nil {
		t.Fatal(err)
	}
	return rh
}

// testRuntimeHost keeps the fixture's data beside its endpoint, as in the default
// installation. Hosted runner tests with separate directories pass both explicitly.
func testRuntimeHost(t testing.TB, version, path string) *RuntimeHost {
	t.Helper()
	switch path {
	case "":
		path = RuntimeSocketPath()
	case "runtime.sock":
		return NewRuntimeHost(version, shortTempDir(t), path)
	}
	return NewRuntimeHost(version, filepath.Dir(path), path)
}

func (f *fakeRuntime) hubStates() []bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.hubs)
}

func envOf(env []string, name string) (string, bool) {
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == name {
			return v, true
		}
	}
	return "", false
}

// paseoHello is a runtime running Claude Code and other agents through their SDKs (Paseo, docs/integrations/paseo.md).
func paseoHello() map[string]any {
	return map[string]any{"runtime": "paseo", "name": "Paseo", "version": "test",
		"caps": map[string]any{"start": true, "send": true, "interrupt": true, "rename": true, "close": true}}
}

const sdkSession = "dddddddd-0000-4000-8000-000000000001"

// sdkTranscript writes the Claude transcript of session id in the test home: a prompt and an answer, padded past the
// size under which a transcript is not listed offline. Returns its path.
func sdkTranscript(t *testing.T, n *Node, id, answer string) string {
	t.Helper()
	t.Cleanup(freshOffline) // the scan is the package's: the next test must not list this test's transcript
	return writeTranscript(t, n.home, "/w/app", id, time.Now().Add(-time.Minute),
		`{"type":"user","uuid":"u1","timestamp":"2026-11-04T10:00:00Z","cwd":"/w/app","message":{"role":"user","content":"fix the build"}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-11-04T10:00:05Z","message":{"role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"`+answer+`"}]}}`,
		strings.Repeat(" ", 4096))
}

// helloAt connects a fake runtime and says hello, returning the node's answer instead of failing the test on it.
func helloAt(t *testing.T, path string, hello map[string]any) (*fakeRuntime, error) {
	t.Helper()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeRuntime{conn: c, params: map[string][]json.RawMessage{}}
	f.peer = rpc.New("d", c)
	f.peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		f.mu.Lock()
		f.calls = append(f.calls, method)
		f.params[method] = append(f.params[method], params)
		answer := f.answer
		f.mu.Unlock()
		if answer != nil {
			return answer(method, params)
		}
		return map[string]any{"ok": true}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = f.peer.Serve(ctx, c); close(done) }()
	t.Cleanup(func() { cancel(); _ = c.Close() })
	cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer ccancel()
	var res map[string]any
	err = f.peer.Call(cctx, "runtime.hello", hello, &res)
	f.helloR = res
	f.closed = done
	return f, err
}

func withInstance(hello map[string]any, instance string) map[string]any {
	out := map[string]any{}
	for k, v := range hello {
		out[k] = v
	}
	out["instance"] = instance
	return out
}

// paseoEngineHello is the Paseo runtime with a launcher per provider, the phone's modes and session takeovers.
func paseoEngineHello() map[string]any {
	h := paseoHello()
	h["caps"] = map[string]any{"start": true, "send": true, "interrupt": true, "rename": true, "close": true, "modes": true, "resume": true}
	h["launchers"] = []map[string]any{
		{"name": "paseo-claude", "agent": "claude", "model": "Opus 5.5", "models": []map[string]any{
			{"id": "claude-opus-5-5", "name": "Opus 5.5", "default": true, "efforts": []string{"low", "high", "max", "turbo"}},
			{"id": "", "name": "no id"}}},
		{"name": "paseo-codex", "agent": "paseo", "model": "GPT"},
		{"name": "bad name!", "agent": "claude"},
		{"name": "paseo-claude", "agent": "claude"},
	}
	return h
}

// enablePaseo makes Paseo one of n's hosts: its runtime's providers are offered and started only then.
func enablePaseo(n *Node) {
	n.eng.mu.Lock()
	n.eng.set = &proto.EngineChoice{Hosts: []string{proto.EngineHerdr, proto.EnginePaseo}, Default: proto.EngineHerdr}
	n.eng.mu.Unlock()
}

func externalAdapterTestExecutable(t *testing.T, dir string) string {
	t.Helper()
	self, err := os.Executable()
	externalAdapterMust(t, err)
	// Keep the helper below the same owned root as its configuration. A hard link
	// avoids copying the test binary; the copy fallback covers separate filesystems.
	helper := filepath.Join(dir, "adapter-helper")
	if err := os.Link(self, helper); err != nil {
		staged, stageErr := externalAdapterStagedHelper()
		if stageErr != nil || os.Link(staged, helper) != nil {
			if err := copyExternalAdapterHelper(self, helper); err != nil {
				t.Fatalf("copy helper: %v", err)
			}
		}
	}
	externalAdapterMust(t, os.Chmod(helper, 0o700))
	return helper
}

func (f *fakeRuntime) drivenSessions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.driven)
}

// W10-1e2 closure batch 2 (Refs #33387).

// W10-1e2 closure batch 2 (Refs #33387).

func newNodeTestRuntime(n *Node, path string) *RuntimeHost {
	rh := NewRuntimeHost(n.Version, n.dir, path)
	rh.logger, rh.autoCompanions = n.logger, n.autoCompanions
	if n.runtimes != nil {
		rh.reg = n.runtimes
	}
	if rh.reg.logf == nil && n.logger != nil {
		rh.reg.logf = n.logger.Printf
	}
	return rh
}

func nodeCallRaw(t *testing.T, n *Node, method string, raw json.RawMessage) (json.RawMessage, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := n.handle(ctx, method, raw)
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(res)
	return b, nil
}

// runtimeOn is a fake runtime on connection c to the node's runtime host, once it has said hello.
func runtimeOn(t *testing.T, c net.Conn, hello map[string]any) *fakeRuntime {
	t.Helper()
	f := &fakeRuntime{conn: c, params: map[string][]json.RawMessage{}}
	f.peer = rpc.New("d", c)
	f.peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		f.mu.Lock()
		f.calls = append(f.calls, method)
		f.params[method] = append(f.params[method], params)
		answer, answerCtx := f.answer, f.answerCtx
		f.mu.Unlock()
		if answerCtx != nil {
			return answerCtx(ctx, method, params)
		}
		if answer != nil {
			return answer(method, params)
		}
		return map[string]any{"ok": true}, nil
	}
	f.peer.OnEvent = func(event string, params json.RawMessage) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.events = append(f.events, event)
		if event == "runtime.hub" {
			var p struct {
				Connected bool `json:"connected"`
			}
			_ = json.Unmarshal(params, &p)
			f.hubs = append(f.hubs, p.Connected)
		}
		if event == "runtime.driven" {
			var p struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(params, &p)
			f.driven = append(f.driven, p.SessionID)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = f.peer.Serve(ctx, c) }()
	t.Cleanup(func() { cancel(); _ = c.Close() })
	var res map[string]any
	cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer ccancel()
	if err := f.peer.Call(cctx, "runtime.hello", hello, &res); err != nil {
		t.Fatal(err)
	}
	if p, _ := res["protocol"].(float64); int(p) != RuntimeProtocol {
		t.Fatalf("protocol %v", res["protocol"])
	}
	f.helloR = res
	return f
}

// manageAnswers has the fake runtime rename and archive its workspaces as Paseo does: a title, a project's name, and an
// archive that removes a worktree it made from the disk (forced, as Paseo's is), its branch kept. archiveErr, when
// set, is its refusal instead.
func (r *runtimeRepo) manageAnswers(t *testing.T, archiveErr error) {
	t.Helper()
	r.rt.mu.Lock()
	defer r.rt.mu.Unlock()
	prev := r.rt.answer
	r.rt.answer = func(method string, params json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		switch method {
		case "workspace.rename":
			if id := str(p["workspace_id"]); id != "" {
				return map[string]any{"workspace": map[string]any{"workspace_id": id, "title": p["title"], "cwd": r.repo, "kind": "checkout",
					"branch": "main", "space_id": "prj_1", "space_name": "proj", "repo_root": r.repo}}, nil
			}
			return map[string]any{"space_name": "space " + str(p["title"])}, nil
		case "workspace.archive":
			if archiveErr != nil {
				return nil, archiveErr
			}
			for _, w := range r.n.runtimeWorkspaces() {
				if w.ID == str(p["workspace_id"]) && w.Owned {
					if _, err := git(context.Background(), r.repo, "worktree", "remove", "--force", w.Cwd); err != nil {
						return nil, err
					}
				}
			}
			return map[string]any{"archived_at": "2026-11-12T00:00:00.000Z"}, nil
		}
		return prev(method, params)
	}
}

// tellSessions has the fake runtime say its sessions (runtime.sessions) and waits until the node has them as said.
func (r *runtimeRepo) tellSessions(t *testing.T, sessions ...map[string]any) {
	t.Helper()
	list := make([]any, len(sessions))
	for i, s := range sessions {
		list[i] = s
	}
	_ = r.rt.peer.Notify("runtime.sessions", map[string]any{"sessions": list})
	h, _, _ := r.n.runtimeEngine(proto.EnginePaseo)
	waitFor(t, "the sessions", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		if len(h.sessions) != len(sessions) {
			return false
		}
		for i, s := range sessions {
			if h.sessions[i].SessionID != s["session_id"] || h.sessions[i].Status != s["status"] || h.sessions[i].Starting != (s["starting"] == true) {
				return false
			}
		}
		return true
	})
}

// runtimeRepo is a node whose only engine is Paseo, its runtime keeping workspaces, on a real repository: branch main
// with one commit, a second local branch "spare". The fake runtime makes worktrees as Paseo does: git worktree add in
// its own folder (trees), a new branch from base, an existing one as it is.
type runtimeRepo struct {
	n             *Node
	rt            *fakeRuntime
	repo, trees   string
	creates       atomic.Int32
	mainWorkspace map[string]any
}

func copyExternalAdapterHelper(source, target string) (err error) {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	_, err = io.Copy(out, in)
	return err
}

func externalAdapterMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// W10-1e2 universal callers of test-only methods on shared/production types (Refs #33387).

// runtimeWorkspaces is every workspace of the machine's engine runtimes (tests).
func (n *Node) runtimeWorkspaces() []runtimeWorkspace {
	runtimes, _ := n.catalogRuntimes()
	var out []runtimeWorkspace
	for _, h := range runtimes {
		out = append(out, h.workspacesCopy()...)
	}
	return out
}

// W10-1e2 runtime helpers referenced by the earlier agy/t3codebridge/host shards (Refs #33387).

func runModelWithNode(t *testing.T, n *Node, p proto.ModelRunParams) (any, error) {
	t.Helper()
	raw, _ := json.Marshal(p)
	return n.modelRun(context.Background(), raw)
}

// runtimeGone: no connection of runtime rt is left.
func runtimeGone(n *Node, rt string) bool {
	n.runtimes.mu.Lock()
	defer n.runtimes.mu.Unlock()
	return n.runtimes.byRuntime(rt) == nil
}

func setModel(t *testing.T, n *Node, id, model string) error {
	t.Helper()
	_, err := request(t, n, "session.modes", map[string]any{"session_id": id, "model": model})
	return err
}

// spawnedBy is the session_meta of a Codex subagent thread: the thread that spawned it and the chat it belongs to.
func spawnedBy(parent, root string) map[string]any {
	return map[string]any{"session_id": root, "forked_from_id": parent, "parent_thread_id": parent, "thread_source": "subagent",
		"source": map[string]any{"subagent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": parent, "depth": 1}}}}
}

const runtimeCompactTestID = "agy-11111111-2222-3333-4444-555555555555"

func runtimeCompactFixture(t *testing.T) (*Node, *fakeRuntime, func(string, int64, string)) {
	t.Helper()
	n, hub := runtimeNode(t)
	hub.mu.Lock()
	hub.answer = func(method string, _ json.RawMessage) (any, error, bool) {
		return map[string]string{"text": "- Example snapshot"}, nil, method == "assistant.context"
	}
	hub.mu.Unlock()
	hello := assistantRuntimeHello()
	hello["runtime"], hello["name"], hello["launcher"] = "agy", "Antigravity", "agy"
	host := dialRuntime(t, n, hello)
	cwd := filepath.Join(n.home, ".persona", "assistant")
	push := func(status string, rev int64, turnError string) {
		t.Helper()
		pushAgyRow(t, n, host, proto.Session{SessionID: runtimeCompactTestID, Cwd: cwd, Status: status, Rev: rev, TurnError: turnError})
	}
	push(proto.StatusIdle, 1, "")
	return n, host, push
}

// listNode is a node with one connected runtime and nothing else to list: no engine, no running Claude, no Codex.
func listNode(tb testing.TB) (*Node, *runtimeConn) {
	tb.Helper()
	n, _ := testNode(tb)
	n.runtimes = newRuntimeRegistry()
	n.cdirs = newClaudeDirs()
	n.cdirs.scan = func() map[int]procEnv { return nil }
	n.metas, n.bgScans = map[string]quickMeta{}, map[string]*bgScan{}
	n.modes = map[string]sessionModes{}
	return n, n.runtimes.add(nil)
}

// listID is the fixtures' session id number i.
func listID(i int) string { return fmt.Sprintf("0e000000-0000-4000-8000-%012d", i) }
