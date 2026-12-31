package sessionops_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testhome"
	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
)

const patience = 20 * time.Second

// TestMain is also the runner of the conversations the node hosts, which it starts as its own program, and the process
// of a plugin (fakecompanion_test.go) or a CLI (fakecli_test.go) the node starts itself.
func TestMain(m *testing.M) {
	if at := os.Getenv(standInAt); at != "" {
		os.Exit(standIn(at, os.Args[1:]))
	}
	if at := os.Getenv(interactiveAt); at != "" && len(os.Args) > 1 && os.Args[1] == "assistant-tui" {
		os.Exit(standIn(at, os.Args[1:]))
	}
	if len(os.Args) > 1 && os.Args[1] == ossandbox.Command {
		os.Exit(confine(os.Args[2:]))
	}
	if to := os.Getenv(relayTo); to != "" {
		os.Exit(relay(to, os.Args[1:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "launch" {
		if program := os.Getenv(managedRuns); program != "" && len(os.Args) > 2 {
			os.Exit(becomes(program, os.Args[3:]))
		}
		if len(os.Args) > 2 && os.Getenv("CLI_FAKE_DIR") != "" {
			os.Exit(runRecoveryLauncher(os.Args[3:]))
		}
		// Managed launcher auth probes invoke `<self> launch <name> ... auth status` through loginShell.
		// Without handling "launch", the test binary would re-run the entire Go test suite recursively.
		os.Exit(1)
	}
	if len(os.Args) > 1 && os.Args[1] == "runner" {
		if noderunner.Command(context.Background(), os.Args[2:], "test") != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// testNode is a node in a home of its own, with the manager's side of its connection.
type testNode struct {
	t         *testing.T
	node      *node.Node // the in-process node the manager side talks to
	ctx       context.Context
	hub       *rpc.Peer
	codexHome string
	socket    string              // where a runtime connects
	drivers   *agentexec.Registry // a resident node's capability registry; nil on a standalone node
	saved     map[string]any      // the state of each session the manager gives the node when it connects
	engine    string              // the terminal engine the manager chose; "" is none
	hangUp    func()              // ends the manager's connection, and with it the node
	leave     func()              // ends the manager's connection alone: a resident node waits for the next one
	managers  chan net.Conn       // where a resident node takes the manager's connections
	ended     chan struct{}       // closed once the node returned

	mu           sync.Mutex
	asked        func(method string)                                               // called when the node asks the manager something, before the answer; nil does nothing
	onRequest    func(context.Context, string, json.RawMessage) (any, bool, error) // optional synchronized request interceptor
	stateLoadErr func(params json.RawMessage) error                                // optional error returned for matching state.load requests
	answers      func(method string, params json.RawMessage) (any, bool)           // the manager's answers, an error among them; false for the usual one
	heard        func(name, params string)                                         // called with mu held at each event the node sends; nil does nothing
	changed      chan struct{}                                                     // closed at each list the node pushes, then replaced
	rows         map[string]proto.Session
	told         map[string][]string // the parameters of the events the node sent, by name
	requested    map[string][]string // the parameters of what the node asked the manager, by method
}

// eachMode runs test on a standalone node, which has no capability registry, and on a resident one, which registers a
// plugin's driver there.
func eachMode(t *testing.T, test func(*testing.T, *testNode)) { eachModeWith(t, nil, test) }

// eachModeWith is eachMode with a manager that has saved the state of some sessions.
func eachModeWith(t *testing.T, saved map[string]any, test func(*testing.T, *testNode)) {
	run := func(t *testing.T, drivers *agentexec.Registry) {
		n := startNodeWith(t, drivers, saved)
		n.configure()
		test(t, n)
	}
	t.Run("standalone", func(t *testing.T) { run(t, nil) })
	t.Run("resident", func(t *testing.T) {
		drivers := &agentexec.Registry{}
		if err := agentexec.RegisterBuiltins(drivers); err != nil {
			t.Fatal(err)
		}
		run(t, drivers)
	})
}

// startNode starts a node, a resident one when it is given a capability registry. It waits for configure.
func startNode(t *testing.T, drivers *agentexec.Registry) *testNode {
	t.Helper()
	return startNodeWith(t, drivers, nil)
}

func startNodeWith(t *testing.T, drivers *agentexec.Registry, saved map[string]any) *testNode {
	t.Helper()
	return startNodeWithPrep(t, drivers, saved, nil)
}

func startNodeWithPrep(t *testing.T, drivers *agentexec.Registry, saved map[string]any, prep func(dataDir string)) *testNode {
	if runtime.GOOS == "windows" {
		t.Skip("the fake plugin dials a Unix socket")
	}
	home := testhome.ShortTempDir(t)
	testhome.ClearPersonaHome(t)
	data := filepath.Join(home, ".persona")
	n := &testNode{t: t, codexHome: filepath.Join(home, ".codex"), socket: filepath.Join(data, "runtime.sock"),
		drivers: drivers, saved: saved, changed: make(chan struct{}), ended: make(chan struct{}), told: map[string][]string{}, requested: map[string][]string{}}
	for _, dir := range []string{data, n.codexHome} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, value := range map[string]string{
		"HOME": home, "PATH": t.TempDir(), "CODEX_HOME": n.codexHome, "CLAUDE_CONFIG_DIR": "",
		"HERDR_SOCKET_PATH": filepath.Join(home, "herdr.sock"), "TMUX": "", "TMUX_PANE": "",
		"PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES": "1",
	} {
		t.Setenv(name, value)
	}
	if prep != nil {
		prep(data)
	}

	n.run()
	return n
}

// restart ends the node and starts it again in the same home, with the states it had the manager save, changed by edit.
func (n *testNode) restart(edit func(saved map[string]any)) {
	n.t.Helper()
	n.hangUp()
	<-n.ended
	n.ended = make(chan struct{})
	n.keeps(edit)
	n.run()
}

// reconnect ends the manager's connection to a resident node and makes the next one, on which the manager gives back the
// states it saved, changed by edit. Who the manager is it says with configure.
func (n *testNode) reconnect(edit func(saved map[string]any)) {
	n.t.Helper()
	n.leave()
	n.keeps(edit)
	n.managers <- n.meets()
}

// keeps has the manager give the node, when it connects, what the node had it save, changed by edit.
func (n *testNode) keeps(edit func(saved map[string]any)) {
	n.t.Helper()
	states := map[string]any{}
	for _, put := range n.events("state.put") {
		var one map[string]any
		if err := json.Unmarshal([]byte(put), &one); err != nil {
			n.t.Fatal(err)
		}
		states[one["session_id"].(string)] = one["state"]
	}
	edit(states)
	n.mu.Lock()
	n.saved = states
	n.mu.Unlock()
}

func (n *testNode) setOnRequest(fn func(context.Context, string, json.RawMessage) (any, bool, error)) {
	n.mu.Lock()
	n.onRequest = fn
	n.mu.Unlock()
}

// run starts the node and connects the manager to it.
func (n *testNode) run() {
	n.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	n.ctx = ctx
	conn := n.meets()
	n.hangUp = func() {
		cancel()
		n.leave()
	}
	var done sync.WaitGroup
	hangUp := n.hangUp
	n.t.Cleanup(func() {
		hangUp()
		done.Wait()
	})
	n.serve(&done, filepath.Dir(n.socket), conn)
}

// meets is the manager's side of a new connection, and returns the node's end of it.
func (n *testNode) meets() net.Conn {
	nodeEnd, hubEnd := net.Pipe()
	n.hub = rpc.New("hub", hubEnd)
	n.hub.OnRequest = func(reqCtx context.Context, method string, params json.RawMessage) (any, error) {
		n.mu.Lock()
		n.requested[method] = append(n.requested[method], string(params))
		asked := n.asked
		reqHook := n.onRequest
		loadErr, answers := n.stateLoadErr, n.answers
		n.mu.Unlock()
		if asked != nil {
			asked(method)
		}
		if reqHook != nil {
			if res, handled, err := reqHook(reqCtx, method, params); handled {
				return res, err
			}
		}
		if method == "state.load" {
			if loadErr != nil {
				if err := loadErr(params); err != nil {
					return nil, err
				}
			}
			n.mu.Lock()
			saved := maps.Clone(n.saved)
			n.mu.Unlock()
			return map[string]any{"sessions": saved, "stop_loss": proto.StopLossSnapshot{Revision: 1}, "keeps_rewinds": true}, nil // nothing is stopped
		}
		if answers != nil {
			if answer, ok := answers(method, params); ok {
				if refusal, ok := answer.(error); ok {
					return nil, refusal
				}
				return answer, nil
			}
		}
		return map[string]any{}, nil
	}
	n.hub.OnEvent = n.event
	hub, over := n.hub, make(chan struct{})
	go func() {
		defer close(over)
		_ = hub.Serve(n.ctx, hubEnd)
	}()
	n.leave = func() {
		_ = hubEnd.Close()
		_ = nodeEnd.Close()
		<-over
	}
	return nodeEnd
}

func (n *testNode) serve(done *sync.WaitGroup, data string, conn net.Conn) {
	n.t.Helper()
	config := node.LocalConfig{DataDir: data, AttachPath: filepath.Join(data, "attach.sock"),
		HookPath: filepath.Join(data, "hook.sock"), RuntimePath: n.socket}
	if n.drivers == nil {
		standalone, err := node.New("test")
		if err != nil {
			n.t.Fatal(err)
		}
		n.node = standalone
		done.Go(func() {
			defer close(n.ended)
			_ = node.ServeStandalone(n.ctx, standalone, config, conn, conn)
		})
		return
	}
	transport, err := node.OpenResidentTransport(n.ctx, config)
	if err != nil {
		n.t.Fatal(err)
	}
	runtimes := node.NewRuntimeHost("test", config.DataDir, config.RuntimePath)
	runtimes.SetDriverRegistry(n.drivers)
	n.managers = make(chan net.Conn, 1)
	n.managers <- conn
	conns := n.managers
	done.Go(func() {
		defer close(n.ended)
		defer transport.Close()
		_ = node.AttachWithTransport(n.ctx, func() (*node.Node, error) {
			resident, err := node.New("test")
			if err == nil {
				resident.SetDriverRegistry(n.drivers)
				n.node = resident
			}
			return resident, err
		}, conns, runtimes, transport)
	})
}

// configure is the manager's handoff, with the app-servers that run the node's Codex threads, and its first list.
func (n *testNode) configure(servers ...proto.CodexServer) {
	n.t.Helper()
	n.must("node.configure", map[string]any{"engine": "none", "machine_id": "box", "codex": map[string]any{
		"homes": []string{n.codexHome}, "legacy_home": n.codexHome, "discovery": false, "servers": servers}})
	if n.engine != "" {
		n.must("engine.use", map[string]any{"engine": n.engine})
	}
	n.must("sessions.list", map[string]any{})
}

func (n *testNode) event(name string, params json.RawMessage) {
	n.mu.Lock()
	n.told[name] = append(n.told[name], string(params))
	if n.heard != nil {
		n.heard(name, string(params))
	}
	n.mu.Unlock()
	var list struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if name != "sessions.changed" || json.Unmarshal(params, &list) != nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.rows = map[string]proto.Session{}
	for _, s := range list.Sessions {
		n.rows[s.SessionID] = s
	}
	close(n.changed)
	n.changed = make(chan struct{})
}

// until waits for done, looked at again at each list the node pushes and every few milliseconds.
func (n *testNode) until(what string, done func() bool) {
	n.t.Helper()
	tick, late := time.NewTicker(20*time.Millisecond), time.NewTimer(patience)
	defer tick.Stop()
	defer late.Stop()
	for !done() {
		n.mu.Lock()
		changed, rows := n.changed, n.rows
		n.mu.Unlock()
		select {
		case <-changed:
		case <-tick.C:
		case <-late.C:
			n.t.Fatalf("timed out waiting for %s; rows: %+v", what, rows)
		}
	}
}

// untilRow waits until the manager sees session id as want describes; a session not listed is the zero row.
func (n *testNode) untilRow(what, id string, want func(proto.Session) bool) {
	n.t.Helper()
	n.until(what, func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		return want(n.rows[id])
	})
}

// reply is what the manager reads back from one request: the result as it was encoded, or the error's fields.
type reply struct{ result, code, message, data string }

func (n *testNode) call(method string, params any) reply {
	return n.callWithin(patience, method, params)
}

func (n *testNode) callWithin(limit time.Duration, method string, params any) reply {
	ctx, cancel := context.WithTimeout(n.ctx, limit)
	defer cancel()
	var result json.RawMessage
	err := n.hub.Call(ctx, method, params, &result)
	if err == nil {
		return reply{result: string(result)}
	}
	if refused, ok := errors.AsType[*rpc.Error](err); ok {
		return reply{code: refused.Code, message: refused.Message, data: string(refused.Data)}
	}
	return reply{message: err.Error()}
}

func (n *testNode) must(method string, params any) {
	n.t.Helper()
	if got := n.call(method, params); got.result == "" {
		n.t.Fatalf("%s: %+v", method, got)
	}
}

// ask sends a request about session id, with more's parameters beside it.
func (n *testNode) ask(method, id string, more map[string]any) reply {
	params := map[string]any{"session_id": id}
	maps.Copy(params, more)
	return n.call(method, params)
}

// dial is a request to the socket the node's hooks and tools use, and its answer.
func (n *testNode) dial(request nodeclient.Request) []byte {
	n.t.Helper()
	ctx, cancel := context.WithTimeout(n.ctx, patience)
	defer cancel()
	line, err := nodeclient.DialAt(ctx, filepath.Join(filepath.Dir(n.socket), "hook.sock"), request)
	if err != nil {
		n.t.Fatalf("%s: %v", request.Kind, err)
	}
	return line
}

// leased is the parameter of a request the manager sends along one route of a session.
func leased(kind proto.SessionRouteKind, id string) map[string]any {
	return map[string]any{"route": proto.SessionRouteRef{Kind: kind, ID: proto.SessionRouteID(id)}}
}

// notSent is a refusal that tells the manager nothing reached the session.
func notSent(code, message string) reply {
	return reply{code: code, message: message, data: `{"delivered":"none"}`}
}

func unavailable(kind proto.SessionRouteKind, id string) reply {
	return notSent("route_unavailable", "leased route "+string(kind)+":"+id+" is unavailable")
}

// events is the parameters of each event of this name the node sent.
func (n *testNode) events(name string) []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.told[name])
}

// shellOffers has the login shell of this home define launchers, and is the node's list with them. Every node of this
// process shares what was found, and a launcher in the shell goes before a plugin's of the same name: they are taken out
// again at the end.
func (n *testNode) shellOffers(rc string) reply {
	n.t.Helper()
	home, found := os.Getenv("HOME"), map[string]any{"refresh": true}
	n.t.Cleanup(func() {
		if err := os.RemoveAll(filepath.Join(home, ".local", "bin")); err != nil {
			n.t.Error(err)
		}
		writeShellRCs(n.t, home, "")
		n.call("launchers.list", found)
	})
	writeShellRCs(n.t, home, rc)
	return n.call("launchers.list", found)
}

func writeShellRCs(t *testing.T, home, body string) {
	t.Helper()
	for _, rc := range []string{".bashrc", ".bash_profile", ".profile", ".zshrc"} {
		if err := os.WriteFile(filepath.Join(home, rc), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
