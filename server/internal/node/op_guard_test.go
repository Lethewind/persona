package node

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/node/localext/program"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/proto"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// TestOpGuardDoesNotPolluteNodeOrExtensionProcesses asserts the isolation boundary:
// preparing/running the Agent guard never modifies the node's own process environment, and `pluginHost` (which starts
// the `onepassword` extension's resident node process with CleanEnv: true) receives neither guard env vars nor the shim.
func TestOpGuardDoesNotPolluteNodeOrExtensionProcesses(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX pluginHost isolation test")
	}
	t.Setenv(secgate.OpBiometricUnlockEnv, "")
	_ = os.Unsetenv(secgate.OpBiometricUnlockEnv)
	t.Setenv(secgate.OpConfigDirEnv, "")
	_ = os.Unsetenv(secgate.OpConfigDirEnv)
	nodeDir := t.TempDir()
	if err := secgate.EnsureOpGuard(nodeDir); err != nil {
		t.Fatal(err)
	}
	_ = secgate.OpGuardEnvList(nodeDir)
	_ = secgate.OpGuardCommandPrefix(nodeDir, shellQuote, false)
	// Node process itself stays completely clean.
	if v, ok := os.LookupEnv(secgate.OpBiometricUnlockEnv); ok {
		t.Fatalf("node process polluted with %s=%q", secgate.OpBiometricUnlockEnv, v)
	}
	if v, ok := os.LookupEnv(secgate.OpConfigDirEnv); ok {
		t.Fatalf("node process polluted with %s=%q", secgate.OpConfigDirEnv, v)
	}
	if strings.Contains(os.Getenv("PATH"), secgate.OpGuardBinDir(nodeDir)) {
		t.Fatalf("node PATH polluted with op guard bin: %s", os.Getenv("PATH"))
	}
	// Extension node process launched by pluginHost (CleanEnv: true) must NOT inherit guard env or shim PATH.
	realBin := t.TempDir()
	fakeProgram(t, filepath.Join(realBin, "op"), `printf 'REAL_OP\n'`)
	t.Setenv("PATH", realBin+":"+os.Getenv("PATH"))
	pluginsDir := filepath.Join(nodeDir, program.DirName)
	ph := program.Acquire(nodeDir, func(string, ...any) {}, nil, pluginBuiltins{})
	extDir := filepath.Join(pluginsDir, "onepassword", "0.4.6")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(pluginsDir, "onepassword", ".persona-node"), "ok")
	writeFile(t, filepath.Join(extDir, ".persona-digest"), "ok")
	envDump := filepath.Join(t.TempDir(), "ext-env.txt")
	prog := filepath.Join(extDir, "ext-probe")
	fakeProgram(t, prog, `
{
  printf 'BIO=%s\n' "${OP_BIOMETRIC_UNLOCK_ENABLED-unset}"
  printf 'CFG=%s\n' "${OP_CONFIG_DIR-unset}"
  printf 'WHICH_OP=%s\n' "$(command -v op 2>/dev/null || echo missing)"
  printf 'PATH=%s\n' "${PATH-}"
} >`+shellQuote(envDump)+`
sleep 30
`)
	initRaw, _ := json.Marshal(extension.InitializeParams{})
	spec := proto.PluginNodeStart{
		ID: "onepassword", Version: "0.4.6", Keep: extension.KeepAlways,
		Command: "ext-probe", Init: proto.PluginNodeInitPayload(initRaw),
	}
	startRaw, _ := json.Marshal(spec)
	// End the ready wait once the probe has dumped its environment.
	startCtx, endStart := context.WithCancel(context.Background())
	defer endStart()
	startDone := make(chan error, 1)
	go func() { _, err := ph.Handle(startCtx, "plugin.node.start", startRaw, nil); startDone <- err }()
	t.Cleanup(func() {
		_, _ = ph.Handle(context.Background(), "plugin.node.stop", json.RawMessage(`{"id":"onepassword"}`), nil)
	})
	var dumped string
	waitFor(t, "extension probe environment", func() bool {
		b, err := os.ReadFile(envDump)
		if err != nil || !strings.Contains(string(b), "\nPATH=") || !strings.HasSuffix(string(b), "\n") {
			return false
		}
		dumped = string(b)
		return true
	})
	endStart()
	if err := <-startDone; err != nil {
		t.Fatalf("plugin.node.start: %v", err)
	}
	if !strings.Contains(dumped, "BIO=unset") {
		t.Errorf("extension process inherited OP_BIOMETRIC_UNLOCK_ENABLED:\n%s", dumped)
	}
	if !strings.Contains(dumped, "CFG=unset") {
		t.Errorf("extension process inherited OP_CONFIG_DIR:\n%s", dumped)
	}
	if !strings.Contains(dumped, "WHICH_OP="+filepath.Join(realBin, "op")) {
		t.Errorf("extension process did not resolve real op:\n%s", dumped)
	}
	if strings.Contains(dumped, secgate.OpGuardBinDir(nodeDir)) {
		t.Errorf("extension process PATH contains op-guard shim:\n%s", dumped)
	}
	_ = host.StateRunning
}

// TestCliCallAllowsVerifiedAgentOnePasswordMetadataAndRejectsUnverified verifies that Persona-started Agent sessions
// can call `personad tool onepassword_vaults` / `onepassword_search` / `onepassword_item` (routed via mcp.call as a
// verified non-assistant session, never returning the "assistant only" error), while unverified external callers are
// rejected.
func TestCliCallAllowsVerifiedAgentOnePasswordMetadataAndRejectsUnverified(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	n, hub := runtimeNode(t)
	var seen []map[string]any
	hub.mu.Lock()
	hub.answer = func(method string, raw json.RawMessage) (any, error, bool) {
		if method != "mcp.call" {
			return nil, nil, false
		}
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		seen = append(seen, p)
		return proto.TextResult("1 vaults Persona can read:\n- Dev (ID vlt1)\n", false), nil, true
	}
	hub.mu.Unlock()
	// Bind a real local Unix socket connection from this process (simulating a Codex thread or Claude session caller).
	dir, err := os.MkdirTemp("", "opcli")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	clientConn, err := net.Dial("unix", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer clientConn.Close()
	serverConn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer serverConn.Close()
	// 1. Unverified caller (not an assistant and no matching local Agent session): rejected cleanly.
	for _, tool := range onePasswordReadTools {
		res := n.cliCall(context.Background(), serverConn, sockRequest{Name: tool, Args: json.RawMessage(`{}`)})
		if !res.IsError {
			t.Fatalf("%s unverified caller succeeded: %+v", tool, res)
		}
		if strings.Contains(res.Content[0].Text, "只能在助手的对话里用") {
			t.Fatalf("%s returned assistant-only error instead of verified session error: %s", tool, res.Content[0].Text)
		}
	}
	// 2. Verified Claude Agent session (sessions/<pid>.json matches current process): allowed and forwarded to hub.
	claudeDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	const agentSession = "44444444-4444-4444-8444-444444444444"
	writeFile(t, filepath.Join(claudeDir, "sessions", strconv.Itoa(os.Getpid())+".json"), `{"sessionId":"`+agentSession+`"}`)
	for _, tool := range onePasswordReadTools {
		res := n.cliCall(context.Background(), serverConn, sockRequest{Name: tool, Args: json.RawMessage(`{}`)})
		if res.IsError {
			t.Fatalf("%s verified agent call failed: %+v", tool, res)
		}
	}
	if len(seen) != len(onePasswordReadTools) {
		t.Fatalf("hub received %d calls, want %d", len(seen), len(onePasswordReadTools))
	}
	for i, p := range seen {
		if p["name"] != onePasswordReadTools[i] || p["session_id"] != agentSession || p["assistant"] != false {
			t.Errorf("hub call %d = %+v, want name=%s session=%s assistant=false", i, p, onePasswordReadTools[i], agentSession)
		}
	}
}

// node.configure carries the switch; a call that says nothing of it (an older hub, another setting) keeps the last
// choice, and the node keeps it across a restart (the marker) until the hub says again.
func TestNodeConfigureOpGuard(t *testing.T) {
	n, _ := testNode(t)
	if _, err := request(t, n, "node.configure", map[string]any{"op_guard": false}); err != nil {
		t.Fatal(err)
	}
	if !secgate.OpGuardAllowed(n.dir) {
		t.Fatal("node.configure op_guard false did not turn the guard off")
	}
	if _, err := request(t, n, "node.configure", map[string]any{"claude_live_replies": true}); err != nil {
		t.Fatal(err)
	}
	if !secgate.OpGuardAllowed(n.dir) {
		t.Fatal("a node.configure without op_guard changed it")
	}
	// A new node process on the same directory, before the hub's word: the owner's choice stands.
	if err := writeGeneratedFiles(n.dir, nil); err != nil {
		t.Fatal(err)
	}
	if !secgate.OpGuardAllowed(n.dir) {
		t.Fatal("writing the generated config at startup dropped the owner's choice")
	}
	if _, err := request(t, n, "node.configure", map[string]any{"op_guard": true}); err != nil {
		t.Fatal(err)
	}
	if secgate.OpGuardAllowed(n.dir) {
		t.Fatal("node.configure op_guard true did not turn the guard on")
	}
}
