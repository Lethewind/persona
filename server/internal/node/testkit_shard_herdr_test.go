package node

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/herdrcore"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/osproc/osproctest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
)

// Universal herdr helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

// hcNode is a Node whose engine is herdr-core, on a fake herdr-core; the fake herdr it also gets (herdrNode's) is not
// registered, so a call to it would show in its trace.
func hcNode(t *testing.T) (*Node, *fakeHerdr, *fakeHC, string) {
	t.Helper()
	n, f, home := herdrNode(t)
	hc := newFakeHC(t)
	n.hosts = host.NewRegistry(newHerdrCoreHost(&herdrcore.Client{Socket: hc.sock}))
	n.eng.name = proto.EngineHerdrCore
	return n, f, hc, home
}

// hcTerminal is a terminal.list entry: status nil when app is "", the Herdr app's labels when space is set.
func hcTerminal(addr, app, state string, fgPid int, fgArgv0, cwd, space, tab, where string) map[string]any {
	t := map[string]any{
		"address": addr, "argv": []string{"zsh"}, "cwd": cwd, "state": "live", "created_ms": 1, "screen": "exact",
		"cols": 120, "rows": 40, "pid": fgPid - 1, "title": "✳ " + addr, "turn": 1, "labels": map[string]string{},
		"status": nil,
	}
	if app != "" {
		t["status"] = map[string]any{"app": app, "state": state}
	}
	if fgPid > 0 {
		t["foreground"] = map[string]any{"pid": fgPid, "name": "2.1.0", "argv": []string{fgArgv0}, "cwd": cwd}
	}
	if space != "" {
		t["labels"] = map[string]string{herdrSpaceLabel: space, herdrTabLabel: tab, herdrWhereLabel: where}
	}
	return t
}

func (f *fakeHC) reset() {
	f.mu.Lock()
	f.log = nil
	f.mu.Unlock()
}

// trace is the calls so far ("method {params}"), leaving out the listing ones a refresh makes (terminal.list,
// doc.get) unless asked for.
func (f *fakeHC) trace(methods ...string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.log {
		if len(methods) > 0 && !slices.Contains(methods, c.Method) ||
			len(methods) == 0 && (c.Method == "terminal.list" || c.Method == "doc.get" || c.Method == "hello") {
			continue
		}
		out = append(out, c.String())
	}
	return out
}

func (f *fakeHC) handle(method string, fn func(p map[string]any) any) {
	f.mu.Lock()
	f.on[method] = fn
	f.mu.Unlock()
}

func (f *fakeHC) setScreen(terminal, text string) {
	f.mu.Lock()
	f.screen[terminal] = text
	f.mu.Unlock()
}

func (f *fakeHC) setTerminals(terms ...map[string]any) {
	f.mu.Lock()
	f.terms = terms
	f.mu.Unlock()
}

// push sends one notification to every subscriber.
func (f *fakeHC) push(method string, params any) {
	f.mu.Lock()
	subs := slices.Clone(f.subs)
	f.mu.Unlock()
	for _, c := range subs {
		f.write(c, map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	}
}

func (f *fakeHC) write(c net.Conn, msg any) {
	b, _ := json.Marshal(msg)
	_, _ = c.Write(append(b, '\n'))
}

// A plain hello may be followed by events.subscribe on the same connection.
func (f *fakeHC) serveRequest(c net.Conn, r *bufio.Reader) bool {
	line, err := r.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		c.Close()
		return false
	}
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params map[string]any  `json:"params"`
	}
	_ = json.Unmarshal(line, &req)
	if req.Params == nil {
		req.Params = map[string]any{}
	}
	if req.Method == "hello" && req.Params["framed"] == true && f.framed != nil {
		defer c.Close()
		f.write(c, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"features": []string{"framed", "attach", "resize_notifications"}}})
		f.framed(c, r)
		return false
	}
	if req.Method == "events.subscribe" {
		f.write(c, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"seq": 0, "terminals": []any{}}})
		f.mu.Lock()
		f.subs = append(f.subs, c)
		f.mu.Unlock()
		f.subbed <- struct{}{}
		return false // kept open for push
	}
	f.mu.Lock()
	f.log = append(f.log, herdrCall{Method: req.Method, Params: req.Params})
	h, delay := f.on[req.Method], f.listDelay
	var result any = map[string]any{}
	switch req.Method {
	case "terminal.list":
		result = map[string]any{"terminals": slices.Clone(f.terms), "hidden_finished": 0}
	case "terminal.get":
		result = hcFail{"not_found"}
		for _, t := range f.terms {
			if t["address"] == req.Params["terminal"] {
				result = t
			}
		}
	case "terminal.read":
		result = map[string]any{"text": f.screen[str(req.Params["terminal"])], "complete": true, "how": "screen"}
	case "terminal.label":
		if h != nil {
			break
		}
		for _, t := range f.terms {
			if t["address"] == req.Params["terminal"] {
				labels, _ := t["labels"].(map[string]any)
				if labels == nil {
					labels = map[string]any{}
					for key, value := range t["labels"].(map[string]string) {
						labels[key] = value
					}
				}
				for key, value := range req.Params["labels"].(map[string]any) {
					labels[key] = value
				}
				t["labels"], result = labels, t
			}
		}
	case "doc.get":
		result = map[string]any{"value": f.doc, "version": f.docVer}
	case "doc.set":
		if h != nil {
			break // the handler answers (and decides what is written)
		}
		if v, _ := req.Params["version"].(float64); v != f.docVer {
			result = hcFail{"conflict"}
		} else {
			f.doc, f.docVer = req.Params["value"], f.docVer+1
			result = map[string]any{"version": f.docVer}
		}
	case "terminal.run":
		if h != nil {
			break
		}
		// The machine's shell in a new terminal, in front.
		f.ran++
		cwd, _ := req.Params["cwd"].(string)
		t := hcTerminal(fmt.Sprintf("t%d", 100+f.ran), "", "", 9000+f.ran, "zsh", cwd, "", "", "")
		if l, ok := req.Params["labels"].(map[string]any); ok {
			t["labels"] = l
		}
		f.terms = append(f.terms, t)
		result = t
	}
	f.mu.Unlock()
	if req.Method == "terminal.list" && delay > 0 {
		time.Sleep(delay) // sleep-ok: the fake terminal.list injects the caller-supplied latency to exercise timing/ordering
	}
	if h != nil {
		result = h(req.Params)
	}
	resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	if e, ok := result.(hcFail); ok {
		resp["error"] = map[string]any{"code": -32000, "message": e.Kind, "data": map[string]any{"kind": e.Kind}}
	} else {
		resp["result"] = result
	}
	f.write(c, resp)
	if req.Method == "hello" {
		return true
	}
	c.Close()
	return false
}

func (f *fakeHC) serveConn(c net.Conn) {
	r := bufio.NewReader(c)
	for f.serveRequest(c, r) {
	}
}

func newFakeHC(t *testing.T) *fakeHC {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "hc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fakeHC{sock: filepath.Join(dir, "c.sock"), screen: map[string]string{}, on: map[string]func(map[string]any) any{},
		subbed: make(chan struct{}, 8), docVer: 1}
	ln, sock, err := listenHCTest(f.sock)
	f.sock = sock
	if err != nil {
		t.Fatal(err)
	}
	f.stop = ln.Close
	t.Cleanup(func() {
		ln.Close()
		f.mu.Lock()
		for _, c := range f.subs {
			c.Close()
		}
		f.mu.Unlock()
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serveConn(c)
		}
	}()
	return f
}

// hcFail makes a handler answer with a herdr-core error of that kind.
type hcFail struct{ Kind string }

// fakeHC is a scriptable herdr-core socket (JSON-RPC 2.0, one message per line): it serves connections at once (an
// events.subscribe connection stays open), records every call but the subscription in order, answers terminal.list,
// terminal.get, terminal.read and doc.get from its state, and pushes events to its subscribers.
type fakeHC struct {
	sock string

	mu        sync.Mutex
	log       []herdrCall
	terms     []map[string]any
	doc       any
	docVer    float64 // the document's version: doc.set writes only at it
	ran       int     // terminals terminal.run started (t101, t102…)
	screen    map[string]string
	on        map[string]func(p map[string]any) any
	listDelay time.Duration
	framed    func(net.Conn, *bufio.Reader)
	stop      func() error
	subs      []net.Conn
	subbed    chan struct{}
}

// withOrcaInstalled makes Orca installed (found, at version, "" for none) for one test, or not (TestMain's default).
func withOrcaInstalled(t *testing.T, found bool, version string) {
	t.Helper()
	old := orcaInstalled
	orcaInstalled = func() (bool, string) { return found, version }
	t.Cleanup(func() { orcaInstalled = old })
}

func orcaSessionWithPID(t *testing.T, pid int) (*Node, *orcarttest.Fake, *fakeProcs) {
	t.Helper()
	n, _, o, procs, home := orcaNode(t)
	writeTranscript(t, home, orcaCwd, sidA, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"x"}`)
	writeClaudePID(t, home, pid, sidA)
	o.SetTerminals(orcaTerm("term_1", "tab1", "leaf1", "claude"))
	o.SetWorktrees(orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x",
		orcarttest.Agent("tab1:leaf1", "claude", "done")))
	procs.set("tab1:leaf1", orcaProc{pid: pid, agent: "claude"})
	if m := byID(listSessions(t, n)); m[sidA].PaneID != "orca:tab1:leaf1" {
		t.Fatalf("not listed: %v", m)
	}
	o.Reset()
	return n, o, procs
}

// orcaSession is a node with one claude session in Orca's terminal term_1 (pane tab1:leaf1).
func orcaSession(t *testing.T) (*Node, *orcarttest.Fake, *fakeProcs) {
	t.Helper()
	return orcaSessionWithPID(t, 4242)
}

func orcaTerm(handle, tab, leaf, identity string) map[string]any {
	return orcarttest.Terminal(handle, tab, leaf, "repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x", "✳ "+handle, identity)
}

// orcaNode is a Node whose engine is Orca, on a fake runtime and process table; the fake herdr it also gets
// (herdrNode's) is not registered, so a call to it would show in its trace.
func orcaNode(t *testing.T) (*Node, *fakeHerdr, *orcarttest.Fake, *fakeProcs, string) {
	t.Helper()
	n, f, home := herdrNode(t)
	o := orcarttest.New(t)
	procs := &fakeProcs{}
	h := newOrcaHost(&orcart.Client{MetaPath: o.MetaPath})
	h.scan = procs.scan
	n.hosts = host.NewRegistry(h)
	n.eng.name = proto.EngineOrca
	t.Cleanup(n.starts.close) // before the fake Orca runtime closes
	return n, f, o, procs, home
}

func (p *fakeProcs) set(pane string, procs ...orcaProc) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.procs == nil {
		p.procs = map[string][]orcaProc{}
	}
	if len(procs) == 0 {
		delete(p.procs, pane)
		return
	}
	p.procs[pane] = procs
}

func (p *fakeProcs) scan() (map[string][]orcaProc, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scans++
	out := map[string][]orcaProc{}
	for k, v := range p.procs {
		out[k] = slices.Clone(v)
	}
	return out, p.err
}

// fakeProcs is the process table the Orca host scans: agent processes by pane key.
type fakeProcs struct {
	mu    sync.Mutex
	procs map[string][]orcaProc
	err   error
	scans int
}

// noHerdrSocket and noHerdrCoreSocket are where the package's tests find the user's herdr and herdr-core: nowhere
// (TestMain).
const (
	noHerdrSocket     = "/tmp/persona-test-no-herdr/herdr.sock"
	noHerdrCoreSocket = "/tmp/persona-test-no-herdr-core/default.sock"
)

const orcaCwd = "/tmp/orcaproj"

// startHerdr answers agent.get for pane as a claude in status, and a snapshot with no agents.
func startHerdr(f *fakeHerdr, pane, status string) {
	f.reply("agent.get", map[string]any{"agent": map[string]any{"agent": "claude", "agent_status": status, "pane_id": pane,
		"tab_id": "tab-of-" + pane, "workspace_id": "ws-of-" + pane}})
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
}

// assertAgentCommand checks what a Claude Agent's command line does, not how it is laid out: it runs launcher, and
// each flag of want (flag, value pairs) has that value, quoted by q as the command quotes it (shellQuote where typed,
// dquote in herdr's resume command); a flag wanted with "" must be absent.
func assertAgentCommand(t *testing.T, cmd, launcher string, q func(string) string, want ...string) {
	t.Helper()
	if !strings.Contains(cmd, " "+launcher+" ") {
		t.Errorf("runs another launcher than %q: %s", launcher, cmd)
	}
	words := strings.Fields(cmd)
	for i := 0; i+1 < len(want); i += 2 {
		flag, value := want[i], want[i+1]
		at := slices.Index(words, flag)
		switch {
		case value == "" && at >= 0:
			t.Errorf("%s in %s", flag, cmd)
		case value != "" && (at < 0 || at+1 >= len(words) || words[at+1] != q(value)):
			t.Errorf("no %s %s in %s", flag, q(value), cmd)
		}
	}
}

// startTypedInto is the command a start typed into pane (pane.send_input's text, the start file's command): exactly one,
// since a second would run a second Agent on the session.
func startTypedInto(t *testing.T, f *fakeHerdr, pane string) string {
	t.Helper()
	var typed []string
	for _, c := range callsOf(f, "pane.send_input") {
		if c.Params["pane_id"] == pane {
			typed = append(typed, str(c.Params["text"]))
		}
	}
	if len(typed) != 1 {
		t.Fatalf("%d start commands typed into %s, want 1:\n  %s", len(typed), pane, strings.Join(f.trace(), "\n  "))
	}
	return typed[0]
}

func hcSessionWithPID(t *testing.T, pid int) (*Node, *fakeHC) {
	t.Helper()
	n, _, hc, home := hcNode(t)
	writeTranscript(t, home, hcCwd, sidA, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"x"}`)
	writeClaudePID(t, home, pid, sidA)
	hc.setTerminals(hcTerminal("t1", "claude-code", "idle", pid, "claude", hcCwd, "", "", ""))
	if m := byID(listSessions(t, n)); m[sidA].PaneID != "herdr-core:t1" {
		t.Fatalf("not listed: %v", m)
	}
	hc.reset()
	return n, hc
}

// hcSession is a node with one claude session in herdr-core terminal t1.
func hcSession(t *testing.T) (*Node, *fakeHC) {
	t.Helper()
	return hcSessionWithPID(t, 4242)
}

const hcCwd = "/tmp/hcproj"

// hostProcListerFrom adapts the node's rich proc table used by white-box tests
// to the typed hostproc.Lister the extracted classic host consumes.
func hostProcListerFrom(p map[int]proc) hostproc.Lister {
	return func(context.Context) (map[int]hostproc.Proc, error) {
		out := make(map[int]hostproc.Proc, len(p))
		for pid, pr := range p {
			out[pid] = hostproc.NewProc(pr.ppid, pr.tty, pr.cmd)
		}
		return out, nil
	}
}

// bindPane is what a hook event (or a start) tells the node: this pane runs this session.
func bindPane(n *Node, pane, id string) { n.bindPane(pane, id) }

// seedAgents makes herdr report agents (and nothing else) and lets the node see them, then forgets those calls.
func seedAgents(t *testing.T, n *Node, f *fakeHerdr, agents ...any) {
	t.Helper()
	f.reply("session.snapshot", snapshot(nil, nil, agents, nil))
	listSessions(t, n)
	f.reset()
}

// herdrNode is a Node wired to a fresh fake herdr, with a temp home (~/.claude/projects exists, empty) and every map
// the herdr paths touch. The two package-level caches that outlive a test (the offline list and the compatible CLI's panes and
// statuses) are cleared before and after it; the other caches are keyed by the test's own temp paths.
func herdrNode(t *testing.T, concurrent ...bool) (*Node, *fakeHerdr, string) {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	// herdr's config is the temp home's, not one the environment points at (herdr.WorktreesDir)
	t.Setenv("HERDR_CONFIG_PATH", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	osproctest.HerdrTerminalShell(t)
	// The fixture's claudes are this test process or made-up pids: their engine pane variables are the fixture's, not those
	// of the terminal the tests were started in (a developer's herdr pane would otherwise make every claude "driven"
	// there, and a send would type into that pane instead of being refused). A test that wants a pane sets its own.
	oldPaneEnv := paneEnvOfPID
	paneEnvOfPID = func(int) map[string]string { return nil }
	t.Cleanup(func() { paneEnvOfPID = oldPaneEnv })
	f := newFakeHerdr(t, concurrent...)
	n, home := testNode(t)
	n.hosts, n.dir, n.bin = herdrHosts(&herdr.Client{Socket: f.sock}), filepath.Join(home, ".persona"), "/tmp/persona-test/personad"
	n.panes, n.panePIDs, n.modes, n.driving = map[string]string{}, map[string]panePID{}, map[string]sessionModes{}, map[string]bool{}
	n.files, n.metas, n.bgScans = map[string]*transcript.File{}, map[string]quickMeta{}, map[string]*bgScan{}
	for _, d := range []string{n.dir, filepath.Join(home, ".claude", "projects")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeNodeClaudeSettings(t, n.dir, n.bin) // its hooks name this node's personad
	resetGlobalCaches := func() {
		offlineCache.Lock()
		offlineCache.at, offlineCache.list = time.Time{}, nil
		offlineCache.Unlock()
		traexCache.Lock()
		traexCache.panes, traexCache.status = map[int]string{}, map[string]traexState{}
		traexCache.Unlock()
	}
	resetGlobalCaches()
	t.Cleanup(resetGlobalCaches)
	withFirstPromptWaits(t, 400*time.Millisecond, 3*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	n.firstPromptParent = ctx
	t.Cleanup(n.resumeWait.Wait) // background herdr resume reports can still write n.dir (op-guard) or call the fake socket
	t.Cleanup(n.engLists.Wait)   // a prompt check can still request a list before it stops
	t.Cleanup(func() {
		cancel()           // assertions are finished; do not wait out recovery on a fake that never writes a transcript
		n.firstWait.Wait() // before restoring waits or closing the socket used by an in-flight check
	})
	t.Cleanup(n.starts.close) // before firstWait, caches and the fake socket: starts can still use all of them
	return n, f, home
}

func agentOf(kind, session, status, pane, tab, ws, cwd, title string) map[string]any {
	a := map[string]any{"agent": kind, "agent_status": status, "pane_id": pane, "tab_id": tab, "workspace_id": ws,
		"cwd": cwd, "terminal_title_stripped": title, "terminal_title": title}
	if session != "" {
		a["agent_session"] = map[string]any{"kind": "id", "value": session}
	}
	return a
}

// claudeAgent is a herdr agent entry for a claude whose session herdr knows ("" leaves agent_session out).
func claudeAgent(session, status, pane, tab, ws, cwd, title string) map[string]any {
	return agentOf("claude", session, status, pane, tab, ws, cwd, title)
}

// snapshot is a session.snapshot result.
func snapshot(workspaces, tabs, agents, panes []any) map[string]any {
	nonNil := func(v []any) []any {
		if v == nil {
			return []any{}
		}
		return v
	}
	return map[string]any{"snapshot": map[string]any{"workspaces": nonNil(workspaces), "tabs": nonNil(tabs),
		"agents": nonNil(agents), "panes": nonNil(panes)}}
}

func assertTrace(t *testing.T, got, want []string) {
	t.Helper()
	if slices.Equal(got, want) {
		return
	}
	t.Fatalf("herdr calls differ\n got:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
}

// squeeze collapses runs of the same call into one (polls whose count depends on timing).
func squeeze(trace []string) []string {
	var out []string
	for _, c := range trace {
		if len(out) == 0 || out[len(out)-1] != c {
			out = append(out, c)
		}
	}
	return out
}

// call builds the canonical form of an expected call.
func call(method string, params map[string]any) string {
	if params == nil {
		params = map[string]any{}
	}
	// Round-trip so numbers and slices print the way the recorder's decoded params do.
	b, _ := json.Marshal(params)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return herdrCall{Method: method, Params: m}.String()
}

func keysOf(c herdrCall) []string {
	var out []string
	if ks, ok := c.Params["keys"].([]any); ok {
		for _, k := range ks {
			out = append(out, str(k))
		}
	}
	return out
}

func isKeys(keys ...string) func(c herdrCall) bool {
	return func(c herdrCall) bool {
		if c.Method != "pane.send_keys" {
			return false
		}
		return len(keys) == 0 || slices.Equal(keysOf(c), keys)
	}
}

// reset forgets the calls recorded so far.
func (f *fakeHerdr) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = nil
}

// trace is the recorded calls in canonical form; with methods, only those.
func (f *fakeHerdr) trace(methods ...string) []string {
	var out []string
	for _, c := range f.calls() {
		if len(methods) == 0 || slices.Contains(methods, c.Method) {
			out = append(out, c.String())
		}
	}
	return out
}

// calls returns every recorded call so far.
func (f *fakeHerdr) calls() []herdrCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.log)
}

// screenSteps shows screens[0] on pane, moving to the next one after each call that step matches.
func (f *fakeHerdr) screenSteps(pane string, step func(c herdrCall) bool, screens ...string) {
	var mu sync.Mutex
	at := 0
	f.setScreen(pane, screens[0])
	f.after(func(c herdrCall) {
		if str(c.Params["pane_id"]) != pane || !step(c) {
			return
		}
		mu.Lock()
		if at+1 < len(screens) {
			at++
		}
		s := screens[at]
		mu.Unlock()
		f.setScreen(pane, s)
	})
}

// after runs fn after every call (outside the fake's lock, so fn may call setScreen).
func (f *fakeHerdr) after(fn func(c herdrCall)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hooks = append(f.hooks, fn)
}

// setScreens gives pane a plain and a colored (format ansi) screen.
func (f *fakeHerdr) setScreens(pane, plain, ansi string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.screen[pane], f.ansi[pane] = plain, ansi
}

// setScreen is what pane.read of pane returns from now on (when pane.read has no handler).
func (f *fakeHerdr) setScreen(pane, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.screen[pane] = text
}

// reply answers method with a fixed result.
func (f *fakeHerdr) reply(method string, result any) {
	f.handle(method, func(map[string]any) any { return result })
}

// handle answers method with fn (a herdrFail result is sent as a herdr error).
func (f *fakeHerdr) handle(method string, fn func(p map[string]any) any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.on[method] = fn
}

func str(v any) string { s, _ := v.(string); return s }

func (f *fakeHerdr) limitReplies(bytes int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replyLimit = bytes
}

func (f *fakeHerdr) serveConn(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(connDeadline))
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return
	}
	var req struct {
		ID     string         `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	_ = json.Unmarshal(line, &req)
	if req.Params == nil {
		req.Params = map[string]any{}
	}
	call := herdrCall{Method: req.Method, Params: req.Params}
	if req.Method == "pane.send_input" {
		if cmd, ok := startFileCommand(str(req.Params["text"])); ok {
			call.Typed = str(req.Params["text"])
			call.Params["text"] = cmd
		}
	}
	f.mu.Lock()
	h := f.on[req.Method]
	var result any = map[string]any{}
	if h == nil && req.Method == "pane.read" {
		pane := str(req.Params["pane_id"])
		text, ok := f.ansi[pane]
		if !ok || req.Params["format"] != "ansi" {
			text = f.screen[pane]
		}
		result = map[string]any{"read": map[string]any{"text": text}}
	}
	if req.Method != "ping" { // the server's version (herdr.Client.ServerVersion): a read, not something the node did
		f.log = append(f.log, call)
	}
	hooks := slices.Clone(f.hooks)
	limit := f.replyLimit
	f.mu.Unlock()
	if h != nil {
		result = h(req.Params)
	}
	// Hooks run after the answer is chosen: a send_keys that changes the screen shows on the next read.
	for _, hook := range hooks {
		hook(call)
	}
	resp := map[string]any{"id": req.ID}
	if e, ok := result.(herdrFail); ok {
		resp["error"] = map[string]any{"code": e.Code, "message": e.Message}
	} else {
		resp["result"] = result
	}
	b, _ := json.Marshal(resp)
	b = append(b, '\n')
	if limit > 0 && len(b) > limit {
		b = b[:limit]
	}
	_, _ = c.Write(b)
}

func newFakeHerdr(t *testing.T, concurrent ...bool) *fakeHerdr {
	t.Helper()
	// Not under t.TempDir(): unix socket paths are limited to 108 bytes (104 on macOS), and tests bind the node's
	// runtime socket next to this one (#32723).
	dir := shortTempDir(t)
	f := &fakeHerdr{sock: filepath.Join(dir, "h.sock"), on: map[string]func(map[string]any) any{},
		screen: map[string]string{}, ansi: map[string]string{}}
	ln, err := herdr.Listen(f.sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if len(concurrent) > 0 && concurrent[0] {
				go f.serveConn(c) // a guarded close keeps an idle connection open during its last reads
			} else {
				f.serveConn(c) // preserve request order in tests that assert a serial trace
			}
		}
	}()
	return f
}

// herdrFail makes a handler answer with a herdr error instead of a result.
type herdrFail struct{ Code, Message string }

func unquotePowerShellLiteral(literal string) string {
	return powerShellLiteralUnescaper.Replace(literal[1 : len(literal)-1])
}

// powerShellQuote doubles each of PowerShell's single-quote delimiters.
const powerShellLiteralPattern = `'(?:[^'‘’‚‛]|''|‘‘|’’|‚‚|‛‛)*'`

// startFileCommand reads the command behind a POSIX source line or a PowerShell start line.
// The fake reads the file before the node can remove it, so hooks see the command the pane would run.
func startFileCommand(text string) (string, bool) {
	if match := powerShellStartLineRE.FindStringSubmatch(text); match != nil {
		return powerShellStartFileCommand(unquotePowerShellLiteral(match[1]))
	}
	_, file, ok := strings.Cut(text, " ")
	if !ok || !strings.HasPrefix(text, ". ") && !strings.HasPrefix(text, "source ") {
		return "", false
	}
	file, _, _ = strings.Cut(file, " && true ")
	file = strings.TrimSuffix(strings.TrimPrefix(file, "'"), "'")
	if !strings.HasPrefix(filepath.Base(file), startScriptPrefix) {
		return "", false
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return "", false
	}
	_, cmd, _ := strings.Cut(strings.TrimSuffix(string(b), "\n"), "\n") // after its rm of itself
	return cmd, true
}

// String is the canonical form tests compare: the method and its params as JSON with sorted keys.
func (c herdrCall) String() string {
	b, _ := json.Marshal(c.Params)
	return c.Method + " " + string(b)
}

// herdrCall is one recorded request.
type herdrCall struct {
	Method string
	Params map[string]any
	Typed  string // a scripted start's original input line; Params has the command from the start file
}

// fakeHerdr is a scriptable herdr API socket for node tests. It answers one JSON line per connection (like herdr),
// records every call in order, answers each method from a handler (default: an empty result), serves pane.read from
// a per-pane screen that hooks can change after given calls, and can return herdr errors.
//
// The recorder is what the characterization tests pin: the exact herdr calls (method + params) the node makes.
type fakeHerdr struct {
	sock   string
	mu     sync.Mutex
	log    []herdrCall
	on     map[string]func(p map[string]any) any
	screen map[string]string // pane id -> what pane.read returns
	ansi   map[string]string // pane id -> what pane.read with format ansi returns (else screen)
	hooks  []func(c herdrCall)
	// replyLimit simulates herdr's partial socket write; zero sends complete replies.
	replyLimit int
}

// zshWithShellPID answers pane.process_info with a login zsh in front whose shell PID is pid.
func zshWithShellPID(f *fakeHerdr, pid int) {
	f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"shell_pid": pid, "foreground_processes": []any{
		map[string]any{"pid": pid, "name": "zsh", "argv0": "-zsh"}}}})
}

func hcHost(hc *fakeHC) *herdrCoreHost {
	return newHerdrCoreHost(&herdrcore.Client{Socket: hc.sock})
}

func herdrTakes(argv []string) bool {
	size := 0
	for _, a := range argv {
		if strings.Contains(a, "'") || strings.IndexFunc(a, unicode.IsControl) >= 0 {
			return false
		}
		size += len(a)
	}
	return len(argv) > 0 && len(argv) <= 64 && size <= maxResumeArgv && argv[0] != "" && argv[0][0] != '-' &&
		strings.IndexFunc(argv[0], func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.')
		}) < 0
}

func herdrTypes(argv []string) string {
	words := make([]string, len(argv))
	for i, a := range argv {
		if a != "" && strings.IndexFunc(a, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_-./:@%+=", r))
		}) < 0 {
			words[i] = a
		} else {
			words[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
	}
	return strings.Join(words, " ")
}

// withPaneShell makes the shell herdr opens panes with shell for the test (TestMain: zsh).
func withPaneShell(t *testing.T, shell string) {
	t.Helper()
	old := herdrPaneShell
	herdrPaneShell = func() string { return shell }
	t.Cleanup(func() { herdrPaneShell = old })
}

func waitAsyncStart(t *testing.T, n *Node) error {
	t.Helper()
	rec := n.starts.get(startID)
	if rec == nil {
		t.Fatal("no async start")
	}
	select {
	case <-rec.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the async start did not end")
	}
	n.starts.mu.Lock()
	defer n.starts.mu.Unlock()
	return rec.err
}

// downHerdrNode is a node on herdr whose socket nothing serves (herdr not running), under /tmp (socket path limit).
func downHerdrNode(t *testing.T) (*Node, string) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "hs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "herdr", "herdr.sock")
	n, _ := testNode(t)
	// Its own state directory: a start writes its task instructions there, not into the package's source (#13393).
	n.hosts, n.dir = herdrHosts(&herdr.Client{Socket: sock}), t.TempDir()
	return n, sock
}

func (fl *fakeLaunch) launch(_ context.Context, bin, sock string) (<-chan error, error) {
	fl.starts.Add(1)
	fl.mu.Lock()
	fl.bins = append(fl.bins, bin)
	fl.mu.Unlock()
	exited := make(chan error, 1)
	if fl.fail != nil {
		exited <- fl.fail
		return exited, nil
	}
	go func() {
		if fl.gate != nil {
			<-fl.gate // a server takes a moment to listen: concurrent callers find it down meanwhile
		}
		serveSocket(fl.t, sock)
	}()
	return exited, nil
}

func withLaunchHerdr(t *testing.T, fl *fakeLaunch) {
	t.Helper()
	fl.t = t
	prevLaunch, prevFind, prevWait := launchHerdr, findHerdr, herdrReadyWait
	launchHerdr = fl.launch
	findHerdr = func(context.Context, string) string { return "/opt/test/bin/herdr" }
	herdrReadyWait = 3 * time.Second
	t.Cleanup(func() { launchHerdr, findHerdr, herdrReadyWait = prevLaunch, prevFind, prevWait })
}

// fakeLaunch counts starts of herdr's server and, unless fail says why not, serves its socket like a started one.
type fakeLaunch struct {
	t      *testing.T
	starts atomic.Int32
	gate   chan struct{} // a slow server opens only once the test lets it
	fail   error         // the server exits with it
	bins   []string
	mu     sync.Mutex
}

// isEnter: c is a send_keys whose keys include enter.
func isEnter(c herdrCall) bool {
	return c.Method == "pane.send_keys" && slices.ContainsFunc(keysOf(c), func(k string) bool { return strings.EqualFold(k, "enter") })
}

func setAgentStatus(n *Node, id, status string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	a := n.agents[id]
	a.AgentStatus = status
	n.agents[id] = a
}

// quitsToShell makes the agent leave pane w1:p1 for its shell in dir after two Ctrl+C.
func quitsToShell(f *fakeHerdr, dir string) {
	quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", dir, sidA))
}

// drove is what a test that expects the terminal untouched finds pressed or typed there.
func drove(f *fakeHerdr) []string {
	return f.trace("pane.send_keys", "pane.send_input", "pane.send_text", "agent.prompt")
}

// comesUpWhen makes the claude a start types into pane come up (agent.get names it) only for a typed command up says
// yes to, so a start of another launcher waits in vain.
func comesUpWhen(f *fakeHerdr, pane string, up func(typed string) bool) {
	var mu sync.Mutex
	ok := false
	f.after(func(c herdrCall) {
		if c.Method == "pane.send_input" && str(c.Params["pane_id"]) == pane {
			mu.Lock()
			ok = up(str(c.Params["text"]))
			mu.Unlock()
		}
	})
	f.handle("agent.get", func(map[string]any) any {
		mu.Lock()
		defer mu.Unlock()
		if !ok {
			return map[string]any{"agent": nil}
		}
		return map[string]any{"agent": map[string]any{"agent": "claude", "agent_status": proto.StatusIdle, "pane_id": pane,
			"tab_id": "w1:t1", "workspace_id": "w1"}}
	})
}

// typedStarts are the commands starts typed into pane, in order.
func typedStarts(f *fakeHerdr, pane string) []string {
	var out []string
	for _, c := range f.calls() {
		if c.Method == "pane.send_input" && str(c.Params["pane_id"]) == pane {
			out = append(out, str(c.Params["text"]))
		}
	}
	return out
}
