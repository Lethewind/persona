package node

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// handoffTestValue is the one value staged in these tests: nothing the node sends or logs may carry it.
const handoffTestValue = "synthetic-handoff-value-5b1e9d"

// handoffTestNode is launchKeyTestNode with hand-offs of its own (not the test process's).
func handoffTestNode() *Node {
	n := launchKeyTestNode()
	n.secrets = newSecretStage()
	residentOf(n) // resident: only such a node takes hand-offs
	return n
}

// skipWhereStagingIsRefused skips the calling test when err is the node's refusal of every hand-off on Windows
// (secretStageCall: personad launch stays alive as claude's parent there and would hold the values), as the secret.run
// tests skip there. Any other error is left to the caller; TestSecretStageRefusesOnlyWindows checks the refusal.
func skipWhereStagingIsRefused(t *testing.T, err error) {
	t.Helper()
	if runtime.GOOS == "windows" && strings.Contains(err.Error(), "not handed to Agents on Windows") {
		t.Skip("secret.stage refuses Windows: hand-offs are not given to Agents there yet")
	}
}

// stageForTest does what the manager does: a check for a key, then the values sealed to it.
func stageForTest(t *testing.T, n *Node, env ...proto.SecretEnvVar) (proto.SecretStageResult, error) {
	t.Helper()
	out, err := n.secretStageCall(json.RawMessage(`{"check":true}`))
	if err != nil {
		skipWhereStagingIsRefused(t, err)
		t.Fatalf("check: %v", err)
	}
	k := out.(proto.SecretStageResult)
	if k.Key == "" || k.KeyID == "" || k.Ticket != "" {
		t.Fatalf("check answered %+v", k)
	}
	sealed, err := proto.SealSecretEnv(k.Key, k.KeyID, env)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte(handoffTestValue)) {
		t.Fatal("sealed in the clear")
	}
	raw, _ := json.Marshal(proto.SecretStageParams{KeyID: k.KeyID, Sealed: sealed})
	res, err := n.secretStageCall(raw)
	if err != nil {
		return proto.SecretStageResult{}, err
	}
	return res.(proto.SecretStageResult), nil
}

func envVar(name, value string) proto.SecretEnvVar {
	return proto.SecretEnvVar{Name: name, Value: []byte(value)}
}

// A hand-off is sealed to a one-time key; its values go once, with the machine's launch key, to the first who asks
// with the ticket; nobody after.
func TestSecretStageAndTake(t *testing.T) {
	launchKeyHome(t)
	n := handoffTestNode()
	key, err := ensureLaunchKey(nodeclient.LaunchKeyPath())
	if err != nil {
		t.Fatal(err)
	}
	nine := []proto.SecretEnvVar{}
	for i := range 9 {
		nine = append(nine, envVar(fmt.Sprintf("A%d", i), handoffTestValue))
	}
	for what, env := range map[string][]proto.SecretEnvVar{
		"none":          nil,
		"PATH":          {envVar("PATH", handoffTestValue)},
		"a loader's":    {envVar("LD_PRELOAD", handoffTestValue)},
		"a mac loader":  {envVar("DYLD_INSERT_LIBRARIES", handoffTestValue)},
		"Persona's":     {envVar("PERSONA_HOME", handoffTestValue)},
		"the Agent's":   {envVar("ANTHROPIC_BASE_URL", handoffTestValue)},
		"a proxy":       {envVar("HTTPS_PROXY", handoffTestValue)},
		"git's command": {envVar("GIT_SSH_COMMAND", handoffTestValue)},
		"an editor":     {envVar("EDITOR", handoffTestValue)},
		"lower case":    {envVar("github_token", handoffTestValue)},
		"too short":     {envVar("GITHUB_TOKEN", "fifteen-bytes!!")},
		"a NUL":         {envVar("GITHUB_TOKEN", "abcdefghijklmnop\x00q")},
		"twice":         {envVar("A_TOKEN", handoffTestValue), envVar("A_TOKEN", handoffTestValue)},
		"nine":          nine,
		// a value where the name goes: never said back
		"swapped": {envVar(handoffTestValue, "GITHUB_TOKEN-is-the-name")},
	} {
		if _, err := stageForTest(t, n, env...); err == nil || strings.Contains(err.Error(), handoffTestValue) {
			t.Errorf("%s: %v", what, err)
		}
	}

	// A key works once, and only for what was sealed to it.
	out, _ := n.secretStageCall(json.RawMessage(`{"check":true}`))
	k := out.(proto.SecretStageResult)
	other, _ := n.secretStageCall(json.RawMessage(`{"check":true}`))
	sealed, _ := proto.SealSecretEnv(other.(proto.SecretStageResult).Key, other.(proto.SecretStageResult).KeyID, []proto.SecretEnvVar{envVar("GITHUB_TOKEN", handoffTestValue)})
	raw, _ := json.Marshal(proto.SecretStageParams{KeyID: k.KeyID, Sealed: sealed})
	if _, err := n.secretStageCall(raw); err == nil {
		t.Fatal("opened with another key")
	}
	raw, _ = json.Marshal(proto.SecretStageParams{KeyID: k.KeyID, Sealed: sealed}) // the node zeroed the first
	if _, err := n.secretStageCall(raw); err == nil || !strings.Contains(err.Error(), "used") {
		t.Fatalf("the key again: %v", err)
	}
	if _, err := n.secretStageCall(json.RawMessage(`{"env":[{"name":"GITHUB_TOKEN","value":"` + base64.StdEncoding.EncodeToString([]byte(handoffTestValue)) + `"}]}`)); err == nil {
		t.Fatal("values in the clear were taken")
	}

	res, err := stageForTest(t, n, envVar("GITHUB_TOKEN", handoffTestValue))
	if err != nil || len(res.Ticket) != 64 || time.Until(res.ExpiresAt) > proto.SecretStageKeep || time.Until(res.ExpiresAt) < time.Minute {
		t.Fatalf("staged: %+v %v", res, err)
	}
	ask := func(ticket, k string) map[string]any {
		return n.secretEnvFor(sockRequest{Kind: "secret.env", Ticket: ticket, LaunchKey: k})
	}
	for what, k := range map[string]string{"no key": "", "another key": strings.Repeat("0", launchKeyLen)} {
		if resp := ask(res.Ticket, k); resp["error"] == nil || resp["env"] != nil {
			t.Fatalf("%s: %v", what, resp)
		}
	}
	if !n.handoffs().has(res.Ticket) {
		t.Fatal("a refused caller used the ticket up")
	}
	// Fetched before a start named it: refused, and gone (whoever asked was not that start).
	if resp := ask(res.Ticket, key); resp["error"] == nil || resp["env"] != nil || n.handoffs().has(res.Ticket) {
		t.Fatalf("fetched before its start: %v", resp)
	}
	res, _ = stageForTest(t, n, envVar("GITHUB_TOKEN", handoffTestValue))
	if !n.handoffs().reserve(res.Ticket) || n.handoffs().reserve(res.Ticket) || n.handoffs().has(res.Ticket) {
		t.Fatal("reserved once, and only once")
	}
	if resp := ask(res.Ticket, key); fmtEnv(resp) != "GITHUB_TOKEN="+handoffTestValue {
		t.Fatalf("with the key and the ticket: %v", resp)
	}
	if resp := ask(res.Ticket, key); resp["error"] == nil || resp["env"] != nil {
		t.Fatalf("a second time: %v", resp)
	}
	if resp := ask("not-a-ticket", key); resp["error"] == nil {
		t.Fatalf("an unknown ticket: %v", resp)
	}

	// Not used in time: gone.
	res, _ = stageForTest(t, n, envVar("GITHUB_TOKEN", handoffTestValue))
	s := n.handoffs()
	s.mu.Lock()
	st := s.staged[res.Ticket]
	st.expires = time.Now().Add(-time.Second)
	s.staged[res.Ticket] = st
	s.mu.Unlock()
	if n.handoffs().has(res.Ticket) || n.handoffs().reserve(res.Ticket) {
		t.Fatal("expired, still good")
	}
	if resp := ask(res.Ticket, key); resp["error"] == nil {
		t.Fatalf("expired: %v", resp)
	}
}

func fmtEnv(resp map[string]any) string {
	env, _ := resp["env"].([]string)
	return strings.Join(env, " ")
}

// Through the real socket, with what personad launch --ticket sends.
func TestSecretEnvOverTheSocket(t *testing.T) {
	launchKeyHome(t)
	n := handoffTestNode()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ln, err := n.listenOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	res, err := stageForTest(t, n, envVar("GITHUB_TOKEN", handoffTestValue), envVar("NPM_TOKEN", handoffTestValue+"-2"))
	if err != nil {
		t.Fatal(err)
	}
	n.handoffs().reserve(res.Ticket) // its start named it
	env, err := fetchSecretEnv(ctx, res.Ticket)
	if err != nil || strings.Join(env, " ") != "GITHUB_TOKEN="+handoffTestValue+" NPM_TOKEN="+handoffTestValue+"-2" {
		t.Fatalf("fetched: %v %v", env, err)
	}
	if _, err := fetchSecretEnv(ctx, res.Ticket); err == nil || !strings.Contains(err.Error(), "approve it again") {
		t.Fatalf("again: %v", err)
	}
}

// Staging hides the values in what the node sends from then on, a terminal frame's base64 included, at any offset.
func TestStagedValuesAreHidden(t *testing.T) {
	launchKeyHome(t)
	n := handoffTestNode()
	if _, err := stageForTest(t, n, envVar("GITHUB_TOKEN", handoffTestValue)); err != nil {
		t.Fatal(err)
	}
	if got := n.scrubBytes([]byte("out: " + handoffTestValue)); string(got) != "out: "+proto.Redacted {
		t.Fatalf("terminal bytes: %q", got)
	}
	for _, lead := range []string{"", "a", "ab"} { // every base64 alignment
		frame := base64.StdEncoding.EncodeToString([]byte("\x1b[1m" + lead + handoffTestValue + "\r\n"))
		dec, err := base64.StdEncoding.DecodeString(n.handoffs().scrub.Base64(frame))
		if err != nil || bytes.Contains(dec, []byte(handoffTestValue)) || !bytes.Contains(dec, []byte(lead+proto.Redacted)) {
			t.Fatalf("frame with %q in front: %v %q", lead, err, dec)
		}
	}
	var out bytes.Buffer
	p := rpc.New("t", &out)
	p.LineFilter = n.handoffs().scrub.Filter
	_ = p.Notify("session.items", map[string]any{"items": []any{map[string]any{"text": handoffTestValue}}})
	if strings.Contains(out.String(), handoffTestValue) {
		t.Fatalf("sent: %s", out.String())
	}
}

// Every connection's Node of a process shares its hand-offs: a reconnect keeps the values hidden.
func TestHandoffsOutliveAConnection(t *testing.T) {
	a, b := &Node{}, &Node{}
	if a.handoffs() != b.handoffs() {
		t.Fatal("two connections, two stages")
	}
}

// Only a new Claude Code start whose command personad can exec takes a ticket, and only one staged and no other
// start's; its command line carries the ticket, never a value, and runs the agent through personad launch.
func TestSecretStartCommand(t *testing.T) {
	launchKeyHome(t)
	n := handoffTestNode()
	n.bin = "/opt/persona/personad"
	n.setManaged([]proto.ManagedLauncher{{Name: "gw", BaseURL: "http://gw.example.com", Model: "m1", APIKey: launchKeyTestSecret},
		{Name: "cx", Agent: "codex", BaseURL: "http://gw.example.com", Model: "m1", APIKey: launchKeyTestSecret}})
	res, err := stageForTest(t, n, envVar("GITHUB_TOKEN", handoffTestValue))
	if err != nil {
		t.Fatal(err)
	}
	code := func(err error) string {
		var re *rpc.Error
		if errors.As(err, &re) {
			return re.Code
		}
		return ""
	}
	for what, err := range map[string]error{
		"codex":                    n.secretStartProblem("codex", "codex", "", res.Ticket),
		"a Codex managed launcher": n.secretStartProblem("claude", "cx", "", res.Ticket),
		"a resume":                 n.secretStartProblem("claude", "gw", "11111111-2222-3333-4444-555555555555", res.Ticket),
		"a launcher not listed":    n.secretStartProblem("claude", "myclaude", "", res.Ticket),
		"not staged":               n.secretStartProblem("claude", "gw", "", "nope"),
		"omp":                      n.secretStartProblem(ompAgent, ompAgent, "", res.Ticket),
	} {
		if code(err) == "" {
			t.Errorf("%s: %v", what, err)
		}
	}
	if c := code(n.secretStartProblem("claude", "gw", "", "nope")); c != secretEnvGoneCode {
		t.Errorf("not staged: %q", c)
	}
	if err := n.secretStartProblem("claude", "gw", "", res.Ticket); err != nil {
		t.Fatalf("gw: %v", err)
	}
	if code(n.secretStartProblem("claude", "claude", "", res.Ticket)) != secretEnvGoneCode {
		t.Fatal("a second start took the same ticket")
	}

	spec := claudeLaunch{Launcher: "gw"}
	line := n.withSecretTicket(n.claudeCommandLine(spec, "--session-id x", shellQuote), "gw", res.Ticket, shellQuote)
	if !strings.HasPrefix(line, "/opt/persona/personad launch --ticket "+res.Ticket+" gw --session-id x") || strings.Contains(line, handoffTestValue) {
		t.Fatalf("managed: %s", line)
	}
	spec.Launcher = "claude"
	line = n.withSecretTicket(n.claudeCommandLine(spec, "--session-id x", shellQuote), "claude", res.Ticket, shellQuote)
	if !strings.HasPrefix(line, "/opt/persona/personad launch --ticket "+res.Ticket+" -- claude --session-id x") {
		t.Fatalf("plain claude: %s", line)
	}
	dir := "~/.claude-work"
	n.claudeStartDir.Store(&dir)
	line = n.withSecretTicket(n.claudeCommandLine(spec, "--session-id x", shellQuote), "claude", res.Ticket, shellQuote)
	if !strings.HasPrefix(line, `CLAUDE_CONFIG_DIR="$HOME"/.claude-work /opt/persona/personad launch --ticket `+res.Ticket+" -- claude --session-id x") {
		t.Fatalf("plain claude with its directory: %s", line)
	}
	if err := LaunchWithSecrets(context.Background(), res.Ticket, false, []string{"sh", "-c", "env"}); err == nil || !strings.Contains(err.Error(), "only -- claude") {
		t.Fatalf("another command: %v", err)
	}
}

// withListedLaunchers has the launcher list hold list, with scripts where they are, for one test.
func withListedLaunchers(t *testing.T, list []proto.Launcher, scripts map[string]string) {
	t.Helper()
	saveAndRestoreNodeLauncherState(t)
	tkSetDiscoveryList(list)
	tkSetDiscoveryScripts(scripts)
}

// A launcher script on PATH and a function or alias of the login shell take a hand-off too (#20563, owner decision
// 2026-12-02): the script is exec'd by its path, a function or alias through the login shell; another agent's
// launcher, a runtime's and one the computer does not list still do not.
func TestSecretStartThroughScriptsAndShellLaunchers(t *testing.T) {
	launchKeyHome(t)
	n := handoffTestNode()
	n.bin = "/opt/persona/personad"
	withListedLaunchers(t, []proto.Launcher{{Name: "claude-work", Source: "path", Path: "~/.local/bin/claude-work"},
		{Name: "ca", ShellKind: proto.LauncherShellFunction}, {Name: "cb", Source: "zshrc", ShellKind: proto.LauncherShellAlias},
		{Name: "cx-alias", Agent: "codex", Source: "zshrc"}, {Name: "rt", Source: "zshrc", External: &proto.ExternalLauncher{}},
		{Name: "lost-script", Source: "path"}},
		map[string]string{"claude-work": "/home/me/.local/bin/claude-work"})
	for _, name := range []string{"claude-work", "ca", "cb"} {
		res, err := stageForTest(t, n, envVar("GITHUB_TOKEN", handoffTestValue))
		if err != nil {
			t.Fatal(err)
		}
		if err := n.secretStartProblem("claude", name, "", res.Ticket); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	res, err := stageForTest(t, n, envVar("GITHUB_TOKEN", handoffTestValue))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cx-alias", "rt", "lost-script", "not-listed", "ca;rm"} {
		if err := n.secretStartProblem("claude", name, "", res.Ticket); err == nil {
			t.Errorf("%s took a hand-off", name)
		}
	}
	line := n.withSecretTicket(n.claudeCommandLine(claudeLaunch{Launcher: "claude-work"}, "--session-id x", shellQuote), "claude-work", "tk", shellQuote)
	if !strings.HasPrefix(line, "/opt/persona/personad launch --ticket tk -- /home/me/.local/bin/claude-work --session-id x") {
		t.Fatalf("script: %s", line)
	}
	line = n.withSecretTicket(n.claudeCommandLine(claudeLaunch{Launcher: "ca"}, "--session-id x", shellQuote), "ca", "tk", shellQuote)
	if !strings.HasPrefix(line, "/opt/persona/personad launch --ticket tk --shell -- ca --session-id x") {
		t.Fatalf("function: %s", line)
	}
}

func TestSecretLaunchArgv(t *testing.T) {
	script := filepath.Join(t.TempDir(), "claude-work")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec claude \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(plain, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	login := func() string { return "sh" }
	exe, argv, err := secretLaunchArgv(false, []string{script, "--session-id", "x y"}, login)
	if err != nil || exe != script || !slices.Equal(argv, []string{script, "--session-id", "x y"}) {
		t.Fatalf("script: %s %q %v", exe, argv, err)
	}
	exe, argv, err = secretLaunchArgv(true, []string{"ca", "--session-id", "x y; rm -rf ~"}, login)
	if err != nil || filepath.Base(exe) != "sh" || !slices.Equal(argv, []string{"sh", shellFlag("sh"), `ca "$@"`, "ca", "--session-id", "x y; rm -rf ~"}) {
		t.Fatalf("shell: %s %q %v", exe, argv, err)
	}
	for what, c := range map[string]struct {
		shell bool
		argv  []string
	}{
		"a relative command":       {false, []string{"sh", "-c", "env"}},
		"a file that is not run":   {false, []string{plain}},
		"a missing file":           {false, []string{filepath.Join(t.TempDir(), "gone")}},
		"shell code as the name":   {true, []string{"ca; env"}},
		"a path as a shell name":   {true, []string{script}},
		"no command":               {false, nil},
		"no command for the shell": {true, nil},
	} {
		if _, _, err := secretLaunchArgv(c.shell, c.argv, login); err == nil {
			t.Errorf("%s: accepted", what)
		}
	}
}

// secret_env comes only from a resident node: a node that serves one connection forgets what it hides.
func TestSecretEnvOnlyFromAResidentNode(t *testing.T) {
	if caps := (&Node{}).capabilities(); slices.Contains(caps, nodeproto.SecretEnv) || !slices.Contains(caps, nodeproto.SecretRun) {
		t.Fatalf("one connection's node: %v", caps)
	}
	if caps := (&Node{handsOn: newResidentShare().kept}).capabilities(); !slices.Contains(caps, nodeproto.SecretEnv) {
		t.Fatalf("a resident node: %v", caps)
	}
}

// A node that serves one connection takes no hand-off: it would forget what it hides with that connection.
func TestSecretStageNeedsAResidentNode(t *testing.T) {
	n := handoffTestNode()
	n.handsOn = nil
	if _, err := n.secretStageCall(json.RawMessage(`{"check":true}`)); err == nil || !strings.Contains(err.Error(), "resident") {
		t.Fatalf("one connection's node: %v", err)
	}
}

// A resident node refuses hand-offs on Windows, Agent starts and fills alike (personad launch would hold the values
// there); anywhere else it answers a check with a key. The tests that stage one skip on Windows
// (skipWhereStagingIsRefused).
func TestSecretStageRefusesOnlyWindows(t *testing.T) {
	n := handoffTestNode()
	for _, params := range []string{`{"check":true}`, `{"check":true,"fill":true}`} {
		out, err := n.secretStageCall(json.RawMessage(params))
		if runtime.GOOS == "windows" {
			if err == nil || !strings.Contains(err.Error(), "not handed to Agents on Windows") {
				t.Errorf("%s on Windows: %+v, %v; want the refusal", params, out, err)
			}
			continue
		}
		if k, ok := out.(proto.SecretStageResult); err != nil || !ok || k.Key == "" || k.KeyID == "" {
			t.Errorf("%s: %+v, %v; want a key", params, out, err)
		}
	}
}
