package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Universal policy helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

func olCfg(user ...proto.LarkRule) proto.AssistantLark {
	return proto.AssistantLark{Gates: []proto.CommandGate{exampleGate("", user...)}}
}

// olGate is the example gate with its API on host.
func olGate(host string) []proto.CommandGate {
	return []proto.CommandGate{exampleGate("https://" + host)}
}

func readCardBypassNode(t *testing.T, cfg proto.AssistantLark) (*Node, *fakeHub) {
	t.Helper()
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	n.setPolicy(cfg, time.Now().Add(time.Hour))
	n.processes.Register(testThread, "", testProc(agentexec.ProcessStart{ID: testThread, Agent: "claude"}))
	n.writeModes(testThread, "", proto.ModeBypass, "", false, false)
	fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: boolp(false)} }
	return n, fh
}

func (n *Node) hookReport(pane, event, conv string) map[string]any {
	in, _ := json.Marshal(nodeclient.AgyReport{Event: event, Conversation: conv})
	return n.agyHookKind(sockRequest{Kind: nodeclient.AgyHookKind, Pane: pane, Input: in})
}

// needsLarkGateForCommand skips only subtests whose command exercises lark-cli when the lark module is absent, so
// generic CommandGate and dynamic-command cases continue to run in persona_without_lark and persona_core_only builds.
func needsLarkGateForCommand(t testing.TB, command string) {
	t.Helper()
	if larkgateport.Get(moduleswitch.Set{}) != nil {
		return
	}
	for _, needle := range []string{"lark-cli", `lark\-cli`, "lark-c?i", "lark-{cli", "lark''-cli", `lark""-cli`, `lark-c\li`} {
		if strings.Contains(command, needle) {
			t.Skip("built without the lark module (internal/node/larkgateport)")
		}
	}
}

// needsLarkGate skips tests of Feishu/Lark-specific lark-cli gate rules when the build leaves out the lark module
// (-tags persona_without_lark or -tags persona_core_only).
func needsLarkGate(t testing.TB) {
	t.Helper()
	if larkgateport.Get(moduleswitch.Set{}) == nil {
		t.Skip("built without the lark module (internal/node/larkgateport)")
	}
}

func newBypassScriptPolicyTestNode(t *testing.T, policy proto.CommandGatePolicy, mode string, authProxy bool, extraRules ...proto.LarkRule) (*Node, *fakeHub, string, string) {
	t.Helper()
	home := t.TempDir()
	work := filepath.Join(home, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	olGate := exampleGate("http://127.0.0.1:18000", extraRules...)
	olGate.Command = "ol"
	olGate.Script = "example/scripts/ol.sh"
	if authProxy {
		olGate.Auth = &proto.GateAuth{Header: "Authorization", Value: "Bearer ${EXAMPLE_TOKEN}"}
	}
	cfg := proto.AssistantLark{
		CLI:    &proto.LarkCLI{Bin: "/nonexistent/lark-cli"},
		Gates:  []proto.CommandGate{olGate},
		Policy: policy,
	}
	n, fh := readCardBypassNode(t, cfg)
	n.home = home
	n.dir = filepath.Join(home, ".persona")
	n.writeModes(testThread, "", mode, "", false, false)
	knowsRisks(t, n, map[string]string{
		"\x00im +chat-messages-list": "read",
		"\x00auth status":            "read",
		"\x00im +messages-send":      "write",
		"\x00im +messages-reply":     "write",
	})
	return n, fh, home, work
}

func autoApproveCheck(t *testing.T, n *Node, cwd, cmd string) larkCheckOutcome {
	t.Helper()
	res, err := n.larkCheckOutcome(context.Background(), testThread, cwd, cmd,
		proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (n *Node) editPolicy(edit func(*proto.AssistantLark)) {
	snapshot := n.policy.Snapshot()
	cfg := snapshot.Config()
	edit(&cfg)
	n.policy.Publish(snapshot, cfg, snapshot.FetchedAt())
}

func (n *Node) policyConfig() proto.AssistantLark { return n.policy.Snapshot().Config() }

// Fixtures publish detached configurations through the same store as a refresh.
func (n *Node) setPolicy(cfg proto.AssistantLark, at time.Time) {
	n.policy.Publish(n.policy.Snapshot(), cfg, at)
}

// refusalData is a refusal's data as JSON.
func refusalData(t *testing.T, err error) string {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("not a refusal: %v", err)
	}
	return string(re.Data)
}

type fakeAPI struct {
	*httptest.Server
	mu   sync.Mutex
	seen []apiSeen
}

// gateNode is a node the hub gave the proxied example gate on api, with the example skill in cwd.

// ledgerNode is gateNode with a hub behind it that takes the proxy's reports.
func ledgerNode(t *testing.T, api string, user ...proto.LarkRule) (*Node, *ledgerHub, *lockedLog) {
	t.Helper()
	n, _ := gateNode(t, api, user...)
	logs := &lockedLog{}
	n.logger = log.New(logs, "", 0)
	h := &ledgerHub{}
	ctx, cancel := context.WithCancel(context.Background())
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	n.peer = rpc.New("n", n2hW)
	hub := rpc.New("h", h2nW)
	hub.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method != proto.MethodLarkSent {
			return nil, nil
		}
		h.mu.Lock()
		hold, fail := h.hold, h.fail
		h.mu.Unlock()
		if hold != nil {
			<-hold
		}
		if fail {
			return nil, errors.New("manager down")
		}
		var s proto.LarkSent
		_ = json.Unmarshal(params, &s)
		h.mu.Lock()
		h.got = append(h.got, s)
		h.mu.Unlock()
		return struct{}{}, nil
	}
	peer := n.peer
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = n2hW.Close(); _ = h2nW.Close() })
	return n, h, logs
}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	a := &fakeAPI{}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" && slices.Contains(portProbeAgents, r.Header.Get("User-Agent")) {
			// A Persona node on the machine running these tests (the tests run under its agents) finds this server
			// among an agent's ports and probes it (ports.go): that GET / is not a request the gate passed on. Only
			// the probe's whole shape is left out, never a request the gate forwards.
			return
		}
		if r.Method == http.MethodGet && r.Header.Get("User-Agent") == larkgate.LarkCardContextAgent && isFakeAPICardContextPath(r.URL.Path) {
			// The node's read-only approval-card context lookup is not a gated command forwarded by the proxy.
			w.WriteHeader(http.StatusNotFound)
			return
		}
		b, _ := io.ReadAll(r.Body)
		a.mu.Lock()
		a.seen = append(a.seen, apiSeen{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Auth: r.Header.Get("Authorization"),
			Origin: r.Header.Get("Origin"), Host: r.Host, Account: r.Header.Get("X-Example-Account"), Cookie: r.Header.Get("Cookie"),
			Other: r.Header.Get("X-Other"), Body: string(b)})
		a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if i := strings.LastIndex(r.URL.Path, "/status/"); i >= 0 { // the API answers this one with the status it names
			code, _ := strconv.Atoi(r.URL.Path[i+len("/status/"):])
			w.WriteHeader(code)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/boom") { // the API fails this one
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"ok":false}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(a.Close)
	return a
}

// proxiedGate is the example gate as a hub hands it over since #1317: its credentials go on the requests at the
// node's proxy (Authorization: Bearer ${EXAMPLE_TOKEN}), not into the assistant's environment.
func proxiedGate(base string, user ...proto.LarkRule) proto.CommandGate {
	g := exampleGate(base, user...)
	g.Auth = &proto.GateAuth{Header: "Authorization", Value: "Bearer ${EXAMPLE_TOKEN}"}
	return g
}

// send is a request to url, as the gated command's script, or anything else the assistant runs, would make it;
// header is name, value, ….
func send(t *testing.T, method, url, body string, header ...string) (int, string) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil { // an answer cut short is not an empty or a shorter one
		t.Errorf("%s %s: the answer broke off after %d bytes: %v", method, url, len(b), err)
	}
	return res.StatusCode, string(b)
}

func (a *fakeAPI) requests() []apiSeen {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]apiSeen(nil), a.seen...)
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// fakeCodexHome makes `codex` on the interactive shell's PATH (zsh or bash, as fakeClaudeHome does for claude) a
// stand-in for `codex app-server`: this test binary, run as TestFakeCodexAppServer. It answers the handshake and thread/start with the
// thread id given, and writes the address it was given at the example gate (EXAMPLE_BASE) to the file returned.

func newSpaceRig(t *testing.T, user ...proto.LarkRule) *spaceRig {
	t.Helper()
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	api := newFakeAPI(t)
	hub := newScriptHub(t, func(context.Context, proto.Interaction) (any, error) {
		return proto.Resolution{Allow: boolp(true)}, nil
	}, notifyOK)
	n := hub.n
	n.mu.Lock()
	n.dir = t.TempDir()
	n.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{proxiedGate(api.URL, user...)}}, time.Now())
	n.mu.Unlock()
	t.Cleanup(func() { n.gates().Close() })
	return &spaceRig{t: t, n: n, api: api, hub: hub, state: filepath.Join(t.TempDir(), ".persona")}
}

// spaceRig is a node on a fake hub, with the proxied example gate (the given rules first) and a phone that says yes to
// every card. processIn starts an assistant process the way the node does, so that the address it gets at the gate
// proxy is the one a real process would.
type spaceRig struct {
	t     *testing.T
	n     *Node
	api   *fakeAPI
	hub   *scriptHub
	state string // the state directory (.persona) a conversation's directory is in
}

// skillIn puts the skill of every gate the node has in cwd, where assistantLarkEnv looks for its script.

// addGate gives the node another command gate, as a second extension would.
func (r *spaceRig) addGate(g proto.CommandGate) {
	r.n.mu.Lock()
	defer r.n.mu.Unlock()
	r.n.editPolicy(func(c *proto.AssistantLark) { c.Gates = append(c.Gates, g) })
}

// processIn starts an assistant process for session in cwd, which has the gates' skills; base is its own address at
// the example gate's proxy.
func (r *spaceRig) processIn(cwd, session string) (base string) {
	r.t.Helper()
	r.skillIn(cwd)
	env, release := r.n.assistantLarkEnv(cwd, session)
	r.t.Cleanup(release)
	base, ok := envOf(env, "EXAMPLE_BASE")
	if !ok {
		r.t.Fatalf("no address at the gate proxy in the process's environment: %v", env)
	}
	return base
}

// processNamed is processIn for a process whose conversation has no id yet (a new Codex conversation): name gives it
// one later. env is what the process got, with the address of each gate.
func (r *spaceRig) processNamed(cwd string) (env []string, name func(id string)) {
	r.t.Helper()
	r.skillIn(cwd)
	env, release, name := r.n.assistantLarkEnvNamed(cwd, "")
	r.t.Cleanup(release)
	return env, name
}

// cards is how many cards the phone was asked.
func (r *spaceRig) cards() int {
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	return len(r.hub.created)
}

// check runs command through the gate as the node does for a Bash call of the process's conversation, and says what it
// decided.
func (r *spaceRig) check(cwd, session, command string) string {
	r.t.Helper()
	ix := proto.Interaction{SessionID: session, ExpiresAt: time.Now().Add(time.Minute)}
	d, _, err := r.n.larkCheck(context.Background(), session, cwd, command, ix)
	if err != nil {
		r.t.Fatal(err)
	}
	return d
}

// apiSeen is a request the example API got.
type apiSeen struct {
	Method, Path, Query, Auth, Origin, Host, Account, Cookie, Other, Body string
}

func isFakeAPICardContextPath(p string) bool {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	if len(parts) >= 2 && (parts[0] == "api" || parts[0] == "agent") && parts[1] == "v1" {
		parts = parts[2:]
	}
	return len(parts) == 2 && (parts[0] == "conversations" || parts[0] == "messages") && parts[1] != ""
}

// grantGate lets c, a call of command's gate, go once in session, as larkCheck does once it let it through.
func grantGate(n *Node, command, session string, c larkgate.LarkCall, through proto.LarkLetThrough) {
	snapshot := n.policy.Snapshot()
	if c.Gate = slices.IndexFunc(snapshot.Config().Gates, func(g proto.CommandGate) bool { return g.Command == command }); c.Gate < 0 {
		panic("unknown gate in test")
	}
	n.gates().Issue(snapshot, session, []larkgate.LarkCall{c}, through, time.Now())
}

// openGate opens an address for a process outside the health space, for the tests that are not about the space.
func openGate(n *Node, command, session string) (base string, release func(), err error) {
	return n.gates().OpenIn(command, session, false, false)
}

// lastCard is the card the phone was asked last.
func (h *scriptHub) lastCard() proto.Interaction {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.created[len(h.created)-1]
}

// bypassClassifiedOwnerMessageSend predicts the Full-access hard boundary: the same relaxed classification the gate
// runs, reporting whether a parsed call is an owner-identity message send/reply/forward. The risk callback only
// reproduces the seeded metadata used by these tables; send detection does not depend on the risk level.
func bypassClassifiedOwnerMessageSend(t *testing.T, command string, gates []proto.CommandGate) bool {
	t.Helper()
	cfg := olCfg()
	if len(gates) > 0 {
		cfg.Gates = gates
	}
	risk := larkgate.LarkRisk(func(words []string) string {
		switch strings.Join(words, " ") {
		case "docs +fetch":
			return "read"
		case "docs +create":
			return "write"
		case "im messages get":
			return larkgate.LarkCLIMissing
		default:
			return ""
		}
	})
	extraPATH := func() []string { return []string{"/opt/login/bin"} }
	v := classifyLarkRelaxedWithPolicy(command, cfg.Gates, t.TempDir(), risk, extraPATH, true, larkgate.LarkDownloadOpts{})
	return larkCallsHaveUserMessageSend(v.Calls)
}

// assertAssistantBypassClassification checks a command in a local Full access Assistant conversation.
// #25228 lets every classified command through without a card, except the product's hard red line: an
// owner-identity message send/reply/forward still asks on the phone even in Full access. The passed
// cards hint is therefore replaced by the classified owner-send outcome.
func assertAssistantBypassClassification(t *testing.T, command string, cards int, gates ...proto.CommandGate) {
	t.Helper()
	cards = 0
	if bypassClassifiedOwnerMessageSend(t, command, gates) {
		cards = 1
	}
	needsLarkGateForCommand(t, command)

	for _, adapter := range []string{"claude", "codex"} {
		t.Run(adapter, func(t *testing.T) {
			n := codexTestNode(t)
			fh := withFakeHub(t, n)
			cwd := t.TempDir()
			p, _, f := newFakeCodexOn(t, n, cwd, agentexec.CodexLink{Thread: testThread}, func(s *procNow) { s.ID = testThread })
			n.processes.Register(testThread, "", p)
			n.setPolicy(olCfg(), time.Now().Add(time.Hour))
			if len(gates) > 0 {
				n.editPolicy(func(c *proto.AssistantLark) { c.Gates = gates })
			}
			n.editPolicy(func(c *proto.AssistantLark) { c.CLI = &proto.LarkCLI{Bin: "/nonexistent/lark-cli"} })
			// Seed metadata without starting the CLI or executing the classified commands.
			knowsRisks(t, n, map[string]string{"\x00docs +fetch": "read", "\x00docs +create": "write", "\x00im messages get": larkgate.LarkCLIMissing})
			// The login shell's PATH: what the assistant's Bash resolves programs in, which this process's own PATH
			// may lack (#12483). No shell is asked in tests.
			n.larkKnown.Through(func(context.Context, string) []byte { return []byte(larkgate.LarkLoginPATHMark + "/opt/login/bin\n") }).TrustedPATH(proto.AssistantLark{})()
			n.noteModes(testThread, proto.ModeBypass, "")
			fh.answer = func(proto.Interaction) proto.Resolution { no := false; return proto.Resolution{Allow: &no} }
			decision, want := "", "allow"
			if cards > 0 {
				want = "deny"
			}
			if adapter == "claude" {
				raw, _ := json.Marshal(map[string]string{"command": command})
				out, err := preToolOutput(n.larkGate(context.Background(), hookInput{SessionID: testThread, Cwd: cwd, ToolInput: raw}, command, proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)}))
				if err != nil {
					t.Fatal(err)
				}
				if out == nil {
					// The empty gate decision falls through to this conversation's bypass mode.
					mode, _ := n.modesOf(testThread)
					if mode != proto.ModeBypass {
						t.Fatalf("fallback mode=%q", mode)
					}
					decision = "allow"
				} else {
					decision, _ = out.(map[string]any)["hookSpecificOutput"].(map[string]any)["permissionDecision"].(string)
				}
			} else {
				want = "accept"
				if cards > 0 {
					want = "decline"
				}
				res := f.request(1, "item/commandExecution/requestApproval", map[string]any{"threadId": testThread, "itemId": "call_ordinary", "command": command, "cwd": cwd})
				decision, _ = res["decision"].(string)
			}
			t.Logf("classification only: %s decision=%s cards=%d; want %s/%d", adapter, decision, len(fh.interactions()), want, cards)
			if decision != want || len(fh.interactions()) != cards {
				t.Fatalf("decision=%s cards=%d; want %s/%d", decision, len(fh.interactions()), want, cards)
			}
		})
	}
}

// permIs says fi has the permission bits want, where a FileInfo carries real ones (osproc.PosixFileMode, #33026).
func permIs(fi os.FileInfo, want os.FileMode) bool {
	return !osproc.PosixFileMode || fi.Mode().Perm() == want
}
