package node

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestLarkCLIShimProcess is a subprocess entry using the production client, so
// the legacy shim can still be exercised independently of Assistant startup.
func TestLarkCLIShimProcess(t *testing.T) {
	if os.Getenv("PERSONA_TEST_LARK_SHIM") != "1" {
		return
	}
	if i := slices.Index(os.Args, "lark-cli-run"); i >= 0 {
		exitNodeTest(nodeclient.RunLarkCLI(t.Context(), os.Args[i+1:], os.Stdin, os.Stdout, os.Stderr))
	}
	exitNodeTest(2)
}

func runtimeCLIRig(t *testing.T, mode string, space, remote bool) (*Node, *fakeHub, string, string, string) {
	t.Helper()
	needsLarkGateForCommand(t, "lark-cli api GET /documents/example")
	if runtime.GOOS == "windows" {
		t.Skip("POSIX wrapper integration")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required for the actual script regression")
	}
	n := codexTestNode(t)
	hub := withFakeHub(t, n)
	hub.answer = func(proto.Interaction) proto.Resolution { no := false; return proto.Resolution{Allow: &no} }
	n.dir = t.TempDir()
	cwd := t.TempDir()
	real := filepath.Join(t.TempDir(), "lark-cli")
	calls := filepath.Join(t.TempDir(), "calls.jsonl")
	// Use an absolute interpreter so replacing PATH in the explicit bypass control works too.
	code := "#!" + python + "\nimport json,sys\nif '--help' in sys.argv:\n if 'unknown' not in sys.argv: print('Risk: write')\nelse:\n with open(" + fmt.Sprintf("%q", calls) + ",'a') as f: f.write(json.dumps(sys.argv[1:])+'\\n')\n print('{}')\n"
	writeExecutable(t, real, code)
	n.setPolicy(proto.AssistantLark{CLI: &proto.LarkCLI{Bin: real, Profile: "work"}}, time.Now().Add(time.Hour))
	knowsRisks(t, n, map[string]string{"work\x00docs +update": "write", "work\x00docs list": "read", "work\x00docs get": "read", "work\x00docs search": "read", "work\x00im +messages-send": "write", "work\x00drive files delete": "high-risk-write", "work\x00docs dangerous": "high-risk-write"})
	n.processes.Register(testThread, "", testProc(agentexec.ProcessStart{ID: testThread, Agent: "claude", Cwd: cwd}))
	n.noteModes(testThread, mode, "")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(cwd, "lark-cli"), "#!/bin/sh\nexec "+shellQuote(exe)+" -test.run '^TestLarkCLIShimProcess$' -- lark-cli-run -- \"$@\"\n")
	gp := n.gates()
	base, err := gp.OpenSession("lark-cli", testThread, space, remote)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { gp.ReleaseSession(testThread); gp.Close() })
	return n, hub, cwd, base, calls
}

func runRuntimeScript(t *testing.T, cwd, base, script string) error {
	t.Helper()
	python, _ := exec.LookPath("python3")
	cmd := exec.Command(python, "-c", script)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), "PERSONA_TEST_LARK_SHIM=1", "PERSONA_LARK_CLI_GATE="+base, "PATH="+cwd+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Logf("script output: %s", out)
	}
	return err
}

func TestLarkCLIRuntimeReadScript(t *testing.T) {
	n, hub, cwd, base, calls := runtimeCLIRig(t, proto.ModeBypass, false, false)
	// Keep the incident shape: an opaque multi-line interpreter script, including
	// a literal dollar sign in actual argv that is data rather than shell expansion.
	script := "import subprocess,json\n" + strings.Repeat("# local data processing\n", 29) + "subprocess.run(['lark-cli','api','GET','/open-apis/docx/v1/documents/example?text=$value'],check=True)\n"
	command := "python3 - <<'PY'\n" + script + "PY"
	decision, _, err := n.larkCheck(context.Background(), testThread, cwd, command, proto.Interaction{SessionID: testThread, Cwd: cwd})
	if err != nil || decision != "" || len(hub.interactions()) != 0 {
		t.Fatalf("script was checked before argv: decision=%q err=%v cards=%d", decision, err, len(hub.interactions()))
	}
	err = runRuntimeScript(t, cwd, base, script)
	if got := larkCLICalls(t, calls); err != nil || len(got) != 1 || !strings.Contains(got[0], "GET") || len(hub.interactions()) != 0 {
		t.Fatalf("read did not execute without cards: %s %v cards=%d", got, err, len(hub.interactions()))
	}
}

func TestLarkCLIRuntimeSendScript(t *testing.T) {
	// Default mode: Full access lets the send through without a card (#25228, TestLarkCLIRuntimePolicies).
	n, hub, cwd, base, calls := runtimeCLIRig(t, proto.ModeDefault, false, false)
	script := "import subprocess\nsubprocess.run(['lark-cli','im','+messages-send','--as','user','--text','hello $literal'],check=True)\n"
	command := "python3 - <<'PY'\n" + script + "PY"
	if d, _, err := n.larkCheck(context.Background(), testThread, cwd, command, proto.Interaction{SessionID: testThread, Cwd: cwd}); d != "" || err != nil || len(hub.interactions()) != 0 {
		t.Fatalf("premature script card: %q %v", d, err)
	}
	err := runRuntimeScript(t, cwd, base, script)
	cards := hub.interactions()
	if err == nil || len(cards) != 1 || !cards[0].OutwardWrite || strings.Contains(cards[0].Summary, "subprocess") {
		t.Fatalf("need one actual send card: %+v", cards)
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatalf("denied send reached CLI: %v", err)
	}
}

func TestLarkCLIReadonlySocket(t *testing.T) {
	n, hub, _, _, calls := runtimeCLIRig(t, proto.ModeBypass, false, false)
	t.Setenv("PERSONA_HOME", shortTempDir(t))
	t.Setenv("PERSONA_LARK_CLI_GATE", "")
	n.editPolicy(func(c *proto.AssistantLark) {
		c.Rules = []proto.LarkRule{{Method: "CLI", Path: "/docs/get", Action: "deny"}, {Method: "CLI", Path: "/docs/list", Action: "confirm"}}
	})
	// Even an upstream read rating must not authorize downloads or exports.
	writeExecutable(t, n.policyConfig().CLI.Bin, "#!/bin/sh\ncase \"$*\" in\n*' --help') echo 'Risk: read';;\n*) echo \"$*\" >> "+shellQuote(calls)+";;\nesac\n")
	n.runtimes = newRuntimeRegistry()
	if _, err := n.listenOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	run := func(command string, want bool) {
		t.Helper()
		var stderr strings.Builder
		if code := nodeclient.RunLarkCLI(t.Context(), strings.Fields("-- "+command), nil, io.Discard, &stderr); (code == 0) != want || len(hub.interactions()) != 0 {
			t.Fatalf("%s: exit %d, cards %d, %s", command, code, len(hub.interactions()), stderr.String())
		}
	}
	for _, command := range []string{"--help", "--version", "im +chat-messages-list", "docs +search --query -foo", "docs +fetch --keyword -out"} {
		run(command, true)
	}
	for _, command := range []string{
		"docs get", "docs list", "im +messages-send", "auth login", "im +messages-resources-download", "--profile other docs search",
		"docs search -o out", "docs search --output=out", "im +chat-messages-list --download-resources", "docs search -qo out",
		"drive +export", "slides +xml-get", "api GET /items/delete", "api GET /items --params @input", "--unknown=x docs get",
	} {
		run(command, false)
	}
	if got := larkCLICalls(t, calls); !slices.Equal(got, []string{"--profile work --version", "--profile work im +chat-messages-list", "--profile work docs +search --query -foo", "--profile work docs +fetch --keyword -out"}) {
		t.Fatalf("executed %q", got)
	}
	for guest, cwd := range map[bool]string{false: "relative", true: n.home} {
		input, _ := json.Marshal(nodeproto.CLIInvocation{Args: []string{"--version"}, Cwd: cwd})
		raw, err := nodeclient.Dial(t.Context(), nodeclient.Request{Kind: nodeclient.LarkCLIReadonlyKind, Guest: guest, Input: input})
		var reply nodeproto.CLIApproval
		if err != nil || json.Unmarshal(raw, &reply) != nil || reply.Allow || reply.Reason == "" || reply.Bin != "" {
			t.Fatalf("guest=%v: %s %v", guest, raw, err)
		}
	}
	old := hookPeerPID
	hookPeerPID = func(net.Conn) (int, error) { return 0, nil }
	run("--version", false)
	hookPeerPID = old
	const id = "agy-socket-worker"
	recordtest.Put(n.state, id, recordtest.Row{Launcher: agyAgent, RuntimeAssistant: true, Guest: []string{"meeting_say"}, GuestKind: sessionassistant.GuestMeeting})
	h := n.runtimes.add(nil)
	h.ready, h.pid, h.procID = true, os.Getppid(), osproc.Identify(os.Getppid())
	h.hello.Runtime, h.hello.Agent, h.hello.Caps.Assistant, h.hello.Caps.GuestIsolation = agyRuntimeID, agyAgent, true, true
	saidHello(h)
	h.attestedPIDs = map[string]attestedWorker{id: {pid: os.Getpid(), procID: osproc.Identify(os.Getpid())}}
	h.assistantPIDs = map[string]int{id: os.Getpid()}
	run("--version", false)
	recordtest.Put(n.state, id, recordtest.Row{Launcher: agyAgent, RuntimeAssistant: true})
	n.runtimes.demoteAttestedWorker(h, id)
	run("--version", false)
}

func TestLarkCLIReadonlyStaleProof(t *testing.T) {
	n, _, _, _, _ := runtimeCLIRig(t, proto.ModeDefault, false, false)
	n.observeAssistantLarkTransport()
	cfg, gen := n.policyConfig(), n.policy.Snapshot().Generation()
	allowed := func() bool { return n.larkCLIReadonlyReply(t.Context(), cfg, gen, cfg.CLI.Bin).Allow }
	if !allowed() {
		t.Fatal("current proof rejected")
	}
	n.policy.Invalidate()
	n.setPolicy(n.policyConfig(), time.Now())
	if allowed() {
		t.Fatal("old generation accepted after refresh")
	}
	gen = n.policy.Snapshot().Generation()
	n.observeAssistantLarkTransportState(n.larkCfgTransport+1, false)
	if allowed() {
		t.Fatal("transport change accepted")
	}
}

func TestLarkCLIRuntimePolicies(t *testing.T) {
	for _, tc := range []struct {
		name, mode, actionID                   string
		args                                   []string
		space, remote, deny, allow, docEnforce bool
		cards                                  int
		run                                    bool
	}{
		{name: "list read", mode: proto.ModeDefault, args: []string{"docs", "list"}, run: true},
		{name: "get read", mode: proto.ModeDefault, args: []string{"docs", "get"}, run: true},
		{name: "search read", mode: proto.ModeDefault, args: []string{"docs", "search"}, run: true},
		{name: "profile override", mode: proto.ModeBypass, args: []string{"--profile", "other", "docs", "get"}, run: true},
		{name: "bot send", mode: proto.ModeBypass, args: []string{"im", "+messages-send", "--as", "bot"}, run: true},
		// Last --as wins under pflag rules: --as bot --as user is an owner send and stays on the hard boundary.
		{name: "last actor user", mode: proto.ModeBypass, args: []string{"im", "+messages-send", "--as", "bot", "--as", "user"}, cards: 1},
		{name: "default user send", mode: proto.ModeDefault, args: []string{"im", "+messages-send", "--as", "user"}, cards: 1},
		{name: "ordinary bypass write", mode: proto.ModeBypass, args: []string{"docs", "+update"}, run: true},
		{name: "enforce doc redirect without action_id", mode: proto.ModeBypass, args: []string{"docs", "+update"}, docEnforce: true, run: false},
		{name: "enforce doc allowed with action_id", mode: proto.ModeBypass, args: []string{"docs", "+update"}, docEnforce: true, actionID: "obe_0123456789abcdef0123456789abcdef", run: true},
		{name: "default write", mode: proto.ModeDefault, args: []string{"docs", "+update"}, cards: 1},
		{name: "space write", mode: proto.ModeBypass, args: []string{"docs", "+update"}, space: true, cards: 1},
		{name: "remote write", mode: proto.ModeBypass, args: []string{"docs", "+update"}, remote: true, cards: 1},
		{name: "space read", mode: proto.ModeBypass, args: []string{"api", "GET", "/documents/example"}, space: true, run: true},
		{name: "deny read", mode: proto.ModeBypass, args: []string{"api", "GET", "/documents/example"}, deny: true},
		{name: "configured send", mode: proto.ModeBypass, args: []string{"im", "+messages-send"}, allow: true, run: true},
		{name: "space configured send", mode: proto.ModeBypass, args: []string{"im", "+messages-send"}, allow: true, space: true, cards: 1},
		{name: "remote configured send", mode: proto.ModeBypass, args: []string{"im", "+messages-send"}, allow: true, remote: true, cards: 1},
		{name: "delete", mode: proto.ModeBypass, args: []string{"drive", "files", "delete"}, run: true},
		{name: "high risk", mode: proto.ModeBypass, args: []string{"docs", "dangerous"}, run: true},
		{name: "unknown", mode: proto.ModeBypass, args: []string{"custom", "unknown"}, run: true},
		{name: "default delete", mode: proto.ModeDefault, args: []string{"drive", "files", "delete"}, cards: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, hub, cwd, base, calls := runtimeCLIRig(t, tc.mode, tc.space, tc.remote)
			n.mu.Lock()
			n.editPolicy(func(c *proto.AssistantLark) {
				if tc.deny {
					c.Rules = []proto.LarkRule{{Method: "*", Path: "**", Action: "deny"}, {Method: "*", Path: "**", Action: "allow"}}
				}
				if tc.allow {
					c.Rules = []proto.LarkRule{{Method: "CLI", Path: "/im/+messages-send", Action: "allow"}}
				}
				if tc.docEnforce {
					c.OutboundDocBriefMode = proto.OutboundComposeModeEnforce
				}
			})
			n.mu.Unlock()
			argv, _ := json.Marshal(append([]string{"lark-cli"}, tc.args...))
			envSet := fmt.Sprintf("import os\nif %q: os.environ['PERSONA_OUTBOUND_ACTION_ID']=%q\n", tc.actionID, tc.actionID)
			err := runRuntimeScript(t, cwd, base, envSet+"import subprocess\nsubprocess.run("+string(argv)+",check=True)\n")
			_, stat := os.Stat(calls)
			if (err == nil) != tc.run || (stat == nil) != tc.run || len(hub.interactions()) != tc.cards {
				t.Fatalf("run=%v execution=%v cards=%d want run=%v cards=%d", err == nil, stat == nil, len(hub.interactions()), tc.run, tc.cards)
			}
		})
	}
}

func TestLarkCLIRuntimeShimBypasses(t *testing.T) {
	for _, kind := range []string{"absolute", "PATH"} {
		t.Run(kind, func(t *testing.T) {
			n, hub, cwd, base, calls := runtimeCLIRig(t, proto.ModeBypass, false, false)
			bin := n.policyConfig().CLI.Bin
			argv, _ := json.Marshal([]string{bin, "im", "+messages-send"})
			script := "import subprocess\nsubprocess.run(" + string(argv) + ",check=True)\n"
			if kind == "PATH" {
				script = "import os,subprocess\nos.environ['PATH']=" + fmt.Sprintf("%q", filepath.Dir(bin)) + "\nsubprocess.run(['lark-cli','im','+messages-send'],check=True)\n"
			}
			if err := runRuntimeScript(t, cwd, base, script); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(calls); err != nil || len(hub.interactions()) != 0 {
				t.Fatalf("expected documented shim bypass, execution=%v cards=%d", err, len(hub.interactions()))
			}
		})
	}
}

func TestLarkCLIRuntimeLeaseRevocation(t *testing.T) {
	n, hub, cwd, base, calls := runtimeCLIRig(t, proto.ModeBypass, false, false)
	n.gates().ReleaseSession(testThread)
	if n.gateOwner().Existing().AsksLarkCLI(testThread) {
		t.Fatal("released session still defers static checks")
	}
	if err := runRuntimeScript(t, cwd, base, "import subprocess\nsubprocess.run(['lark-cli','api','GET','/documents/example'],check=True)\n"); err == nil {
		t.Fatal("revoked shim executed")
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) || len(hub.interactions()) != 0 {
		t.Fatal("revocation executed a call")
	}
}

func TestLarkCLIRuntimePreparedEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell")
	}
	dir, cwd := t.TempDir(), t.TempDir()
	bin := writeExecutable(t, filepath.Join(dir, "lark-cli"), "#!/bin/sh\necho \"$LARKSUITE_CLI_PROFILE $*\"\n")
	n := &Node{dir: t.TempDir(), bin: "personad"}
	n.setPolicy(proto.AssistantLark{CLI: &proto.LarkCLI{Bin: bin, Profile: "work"}}, time.Now())
	t.Setenv("PATH", t.TempDir())
	env, release, _ := n.assistantRuntimeEnv(cwd, testThread)
	defer release()
	defer n.gates().Close()
	if _, ok := lookupEnv(env, "PERSONA_LARK_CLI_GATE"); ok || n.gateOwner().Existing().AsksLarkCLI(testThread) {
		t.Fatal("unexpected runtime CLI lease")
	}
	cmd := exec.Command("/bin/sh", "-ec", "lark-cli docs get; LARKSUITE_CLI_PROFILE=other lark-cli docs get; lark-cli --profile custom docs get")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "work docs get\nother docs get\nwork --profile custom docs get\n" {
		t.Fatalf("local CLI calls: %q, %v", out, err)
	}
}

func TestLarkCLIRuntimeCodexBypassWithoutCommandCallback(t *testing.T) {
	if approval, _ := codex.ThreadPolicy(proto.ModeBypass); approval != "never" {
		t.Fatal("test must cover native Codex approvals disabled")
	}
	n, hub, cwd, base, calls := runtimeCLIRig(t, proto.ModeBypass, false, false)
	n.mu.Lock()
	n.processes.Register(testThread, "", testProc(agentexec.ProcessStart{ID: testThread, Agent: "cx_test", Cwd: cwd}))
	n.mu.Unlock()
	// Native Codex approvals are disabled, so the child shim itself is the gate. The reconciled owner-send
	// red line still raises one phone card and, with the test hub refusing, the send never reaches the CLI.
	err := runRuntimeScript(t, cwd, base, "import subprocess\nsubprocess.run(['lark-cli','im','+messages-send','--as','user','--text','hello'],check=True)\n")
	if err == nil || len(hub.interactions()) != 1 {
		t.Fatalf("Codex Full access owner send: err=%v cards=%d, want one refused card", err, len(hub.interactions()))
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatal("Codex Full access owner send executed despite the hard boundary")
	}
}

func TestLarkCLIRuntimeKeepsIdentifiedStaticDeny(t *testing.T) {
	n, hub, cwd, _, _ := runtimeCLIRig(t, proto.ModeBypass, false, false)
	n.editPolicy(func(c *proto.AssistantLark) {
		c.Rules = []proto.LarkRule{{Method: "GET", Path: "/documents/**", Action: "deny"}}
	})
	decision, _, err := n.larkCheck(context.Background(), testThread, cwd, "lark-cli api GET /documents/example", proto.Interaction{SessionID: testThread, Cwd: cwd})
	if err != nil || decision != "deny" || len(hub.interactions()) != 0 {
		t.Fatalf("identified deny lost before deferral: %q %v", decision, err)
	}
}
