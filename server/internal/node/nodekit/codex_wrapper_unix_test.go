//go:build !windows

package nodekit_test

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const testCodexSecret = "fixture-codex-api-placeholder"

func writeTestExecutable(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

// writeVerifiedFakeCodexCLI installs fakeCodexCLI under the official npm CLI layout
// (node_modules/@openai/codex/bin/codex.js) and symlinks linkPath to it so codexCLIExecutable
// recognizes it as a verified Codex CLI rather than an unaudited shell wrapper script.
func writeVerifiedFakeCodexCLI(t *testing.T, root, linkPath string) string {
	t.Helper()
	realPath := filepath.Join(root, "node_modules", "@openai", "codex", "bin", "codex.js")
	writeTestExecutable(t, realPath, fakeCodexCLI, 0o755)
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(linkPath)
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Fatal(err)
	}
	return linkPath
}

func startCodexWrapperNodePeer(t *testing.T, home string) (*rpc.Peer, string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	t.Setenv("PERSONA_HOME", filepath.Join(home, ".persona"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("CODEX_HOME", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("OPENAI_BASE_URL", "")
	if bash, err := exec.LookPath("bash"); err == nil {
		t.Setenv("SHELL", bash)
	}

	n, err := node.New("test")
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	hubIn, nodeOut := ioPipePair(t)
	nodeIn, hubOut := ioPipePair(t)
	clientPeer := rpc.New("test-client", hubOut)
	clientPeer.OnRequest = func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
		return map[string]any{}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	nodeDone := make(chan struct{})
	clientDone := make(chan struct{})
	go func() {
		defer close(nodeDone)
		_ = n.Serve(ctx, nodeIn, nodeOut, nil)
	}()
	go func() {
		defer close(clientDone)
		_ = clientPeer.Serve(ctx, hubIn)
	}()
	t.Cleanup(func() {
		cancel()
		_ = hubOut.Close()
		_ = nodeOut.Close()
		<-nodeDone
		<-clientDone
	})
	return clientPeer, home
}

func ioPipePair(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = r.Close()
		_ = w.Close()
	})
	return r, w
}

func writeShellRCs(t *testing.T, home, body string) {
	t.Helper()
	for _, rc := range []string{".bashrc", ".bash_profile", ".profile", ".zshrc"} {
		if err := os.WriteFile(filepath.Join(home, rc), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

type testListedLauncher struct {
	proto.Launcher
	AgentType string `json:"agent_type,omitempty"`
}

func callLaunchersList(t *testing.T, peer *rpc.Peer) map[string]testListedLauncher {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var res struct {
		Launchers []testListedLauncher `json:"launchers"`
	}
	if err := peer.Call(ctx, "launchers.list", map[string]any{"refresh": true}, &res); err != nil {
		t.Fatalf("launchers.list: %v", err)
	}
	out := make(map[string]testListedLauncher, len(res.Launchers))
	for _, l := range res.Launchers {
		out[l.Name] = l
	}
	return out
}

// Fake codex binary responding to app-server (model/list), exec (health check and model.run),
// debug models --bundled, and archive/unarchive (moving rollouts in CODEX_HOME).
const fakeCodexCLI = `#!/bin/sh
if [ "$1" = "debug" ] && [ "$2" = "models" ]; then
  printf '{"models":[{"slug":"example-team-model","shell_type":"shell","tool_mode":"default"},{"slug":"bait-literal-model","shell_type":"shell","tool_mode":"default"}]}\n'
  exit 0
fi
profile=""
model=""
while [ $# -gt 0 ]; do
  case "$1" in
    -p|--profile) profile="$2"; shift 2 ;;
    --profile=*) profile="${1#*=}"; shift ;;
    -m|--model) model="$2"; shift 2 ;;
    --model=*) model="${1#*=}"; shift ;;
    -c|--config) shift 2 ;;
    --config=*) shift ;;
    archive|unarchive)
      sub="$1"; thread="$2"
      if [ -n "${FAKE_CODEX_ARCHIVE_LOG:-}" ]; then
        printf 'SUB=%s THREAD=%s MODEL=%s HOME=%s\n' "$sub" "$thread" "$model" "${CODEX_HOME:-}" >> "$FAKE_CODEX_ARCHIVE_LOG"
      fi
      base="${CODEX_HOME:-$HOME/.codex}"
      if [ "$sub" = "archive" ]; then
        mkdir -p "$base/archived_sessions"
        for f in "$base"/sessions/*/*/*/*"$thread"*.jsonl; do
          [ -f "$f" ] && mv "$f" "$base/archived_sessions/" && exit 0
        done
      else
        mkdir -p "$base/sessions/2026/01/01"
        for f in "$base"/archived_sessions/*"$thread"*.jsonl; do
          [ -f "$f" ] && mv "$f" "$base/sessions/2026/01/01/" && exit 0
        done
      fi
      exit 1
      ;;
    app-server)
      while IFS= read -r line; do
        case "$line" in
          *'"method":"initialize"'*)
            printf '{"jsonrpc":"2.0","id":1,"result":{"serverInfo":{"name":"fake-codex"}}}\n'
            ;;
          *'"method":"model/list"'*)
            printf '{"jsonrpc":"2.0","id":2,"result":{"data":[{"model":"example-default-model","displayName":"Example Default","isDefault":true,"supportedReasoningEfforts":[{"reasoningEffort":"medium"},{"reasoningEffort":"high"}],"defaultReasoningEffort":"medium"},{"model":"example-team-model","displayName":"Example Team","isDefault":false,"supportedReasoningEfforts":[{"reasoningEffort":"medium"},{"reasoningEffort":"high"}],"defaultReasoningEffort":"high"},{"model":"bait-literal-model","displayName":"Bait Literal","isDefault":false,"supportedReasoningEfforts":[{"reasoningEffort":"medium"}],"defaultReasoningEffort":"medium"}]}}\n'
            exit 0
            ;;
        esac
      done
      exit 0
      ;;
    exec)
      shift
      if [ -n "$FAKE_CODEX_LOG" ]; then
        auth=""
        if [ -n "${CODEX_HOME:-}" ] && [ -f "$CODEX_HOME/auth.json" ]; then
          auth=$(cat "$CODEX_HOME/auth.json")
        fi
        printf 'CODEX_HOME=%s PROFILE=%s MODEL=%s AUTH=%s ARGS=%s\n' "${CODEX_HOME:-}" "$profile" "$model" "$auth" "$*" >> "$FAKE_CODEX_LOG"
      fi
      case "$*" in
        *--json*)
          printf '{"type":"item.completed","item":{"type":"agent_message","text":"isolated-ok"}}\n'
          printf '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}\n'
          ;;
        *)
          printf 'codex-check-ok profile=%s home=%s\n' "$profile" "${CODEX_HOME:-}"
          ;;
      esac
      exit 0
      ;;
    *) shift ;;
  esac
done
exit 0
`

func TestCodexPathWrapperDiscoveryProbeModelsAndIsolation(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	realCodex := writeVerifiedFakeCodexCLI(t, filepath.Join(home, "opt", "codex-real"), filepath.Join(home, "opt", "codex-real", "bin", "codex"))
	helperDir := filepath.Join(home, "lib")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}

	// Built-in codex on PATH is itself a thin wrapper script: must stay canonical built-in codex (no duplicate source=path entry).
	writeTestExecutable(t, filepath.Join(bin, "codex"), "#!/bin/sh\nexec \""+realCodex+"\" \"$@\"\n", 0o755)
	// Plain claude installed on PATH: must NOT be suppressed when Codex PATH wrappers are discovered.
	writeTestExecutable(t, filepath.Join(bin, "claude"), "#!/bin/sh\nexit 0\n", 0o755)

	// 1. Direct Codex PATH wrapper with set -euo pipefail, CODEX_HOME, OPENAI_BASE_URL, secret, -m, -p, and inline comment.
	writeTestExecutable(t, filepath.Join(bin, "codex-custom"), `#!/usr/bin/env bash
set -euo pipefail
export CODEX_HOME="$HOME/.codex-custom"
export OPENAI_BASE_URL="https://gw.example.com/v1"
export OPENAI_API_KEY="`+testCodexSecret+`"
exec codex -m example-team-model -p team "$@" # custom team profile
`, 0o755)

	// 2. Wrapper with -c model=... and variable command path, plus a side-effect sentinel before exec.
	writeTestExecutable(t, filepath.Join(bin, "codex-cfg"), `#!/bin/sh
CODEX_BIN="`+realCodex+`"
touch "$HOME/wrapper-ran"
exec "$CODEX_BIN" -c model="example-cfg-model" "$@"
`, 0o755)

	// 3. Forwarded Codex helper wrapper (thin PATH script -> helper script).
	writeTestExecutable(t, filepath.Join(helperDir, "codex-account"), `#!/usr/bin/env bash
set -euo pipefail
account=$1; shift
export CODEX_HOME="$HOME/.codex-accounts/$account"
exec codex --profile "$account" "$@"
`, 0o755)
	writeTestExecutable(t, filepath.Join(bin, "codex-team"), `#!/usr/bin/env bash
exec "$HOME/lib/codex-account" team "$@"
`, 0o755)

	// 4. Conflicting read-only Codex wrappers (--yolo, attached -csandbox_mode before "$@", and branched wrapper)
	// must all set ReadonlyUnsupported=true.
	writeTestExecutable(t, filepath.Join(bin, "codex-unsafe"), "#!/bin/sh\nexec codex --yolo \"$@\"\n", 0o755)
	writeTestExecutable(t, filepath.Join(bin, "codex-c-before"), "#!/bin/sh\nexec codex -csandbox_mode=workspace-write \"$@\"\n", 0o755)
	writeTestExecutable(t, filepath.Join(bin, "codex-branch"), "#!/bin/sh\nif [ -n \"$ALT\" ]; then\n  exec codex -m example-alt \"$@\"\nfi\nexec codex \"$@\"\n", 0o755)

	// 5. Shadowed scripts (same name as shell function / alias): must be skipped by PATH scan.
	writeTestExecutable(t, filepath.Join(bin, "codex-fn"), "#!/bin/sh\nexec codex -m from-script \"$@\"\n", 0o755)
	writeTestExecutable(t, filepath.Join(bin, "codex-al"), "#!/bin/sh\nexec codex -m from-script \"$@\"\n", 0o755)

	// 6. Non-wrapper Codex scripts, remote wrappers, unknown long options, unquoted/duplicate forwarding,
	// flags after "$@", non-executable, binary, non-shebang, and oversized files: ALL must be skipped.
	for name, body := range map[string]string{
		"codex-batch":       "#!/bin/sh\nexec codex exec \"summarize\" \"$@\"\n",
		"codex-server":      "#!/bin/sh\nexec codex app-server \"$@\"\n",
		"codex-login":       "#!/bin/sh\nexec codex login \"$@\"\n",
		"codex-mcp":         "#!/bin/sh\nexec codex mcp list \"$@\"\n",
		"codex-resume":      "#!/bin/sh\nexec codex resume \"$@\"\n",
		"codex-prompt":      "#!/bin/sh\nexec codex \"fix tests\" \"$@\"\n",
		"codex-sep":         "#!/bin/sh\nexec codex -p team -- \"$@\"\n",
		"codex-missing":     "#!/bin/sh\nexec codex -p \"$@\"\n",
		"codex-help":        "#!/bin/sh\nexec codex --help \"$@\"\n",
		"codex-version":     "#!/bin/sh\nexec codex --version \"$@\"\n",
		"codex-nofwd":       "#!/bin/sh\nexec codex -p team\n",
		"codex-pipe":        "#!/bin/sh\ncodex \"$@\" | cat\n",
		"codex-heredoc":     "#!/bin/sh\ncat <<'EOF'\nexec codex \"$@\"\nEOF\n",
		"codex-bin":         "\x7fELF\x00\x00exec codex \"$@\"",
		"codex-plain":       "echo not a shebang script\nexec codex \"$@\"\n",
		"codex-remote":      "#!/bin/sh\nexec codex --remote ws://example.invalid \"$@\"\n",
		"codex-unknown-opt": "#!/bin/sh\nexec codex --not-a-codex-option \"$@\"\n",
		"codex-unquoted-at": "#!/bin/sh\nexec codex $@\n",
		"codex-star-fwd":    "#!/bin/sh\nexec codex \"$*\"\n",
		"codex-dup-fwd":     "#!/bin/sh\nexec codex \"$@\" $*\n",
		"codex-c-after":     "#!/bin/sh\nexec codex \"$@\" -csandbox_mode=workspace-write\n",
	} {
		writeTestExecutable(t, filepath.Join(bin, name), body, 0o755)
	}
	writeTestExecutable(t, filepath.Join(bin, "codex-noexec"), "#!/bin/sh\nexec codex \"$@\"\n", 0o644)
	writeTestExecutable(t, filepath.Join(bin, "codex-big"), "#!/bin/sh\n"+strings.Repeat("# pad\n", 12000)+"exec codex \"$@\"\n", 0o755)

	// Prepare custom CODEX_HOME config.toml for codex-custom and default ~/.codex config.toml.
	customHome := filepath.Join(home, ".codex-custom")
	if err := os.MkdirAll(customHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customHome, "config.toml"), []byte(`
model = "example-default-model"

[profiles.team]
model = "example-team-model"
model_reasoning_effort = "high"
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customHome, "auth.json"), []byte(`{"token":"fake-team-auth"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	defaultHome := filepath.Join(home, ".codex")
	if err := os.MkdirAll(defaultHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defaultHome, "config.toml"), []byte("model = \"example-default-model\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	writeShellRCs(t, home, `export PATH="$HOME/.local/bin:/usr/bin:/bin"
codex-fn() { echo not a path script; }
alias codex-al='codex -m from-alias'
`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")

	peer, _ := startCodexWrapperNodePeer(t, home)

	// --- 1. Discovery via launchers.list ---
	rows := callLaunchersList(t, peer)

	// Verify read-only contract: neither scan nor probe may execute wrapper scripts.
	if _, err := os.Stat(filepath.Join(home, "wrapper-ran")); !os.IsNotExist(err) {
		t.Fatalf("launchers.list executed wrapper script: %v", err)
	}

	// Plain claude must NOT be suppressed by discovered Codex PATH wrappers.
	if _, ok := rows["claude"]; !ok {
		t.Fatalf("plain claude was suppressed when Codex PATH wrappers were present; got launchers=%v", keysSorted(rows))
	}

	// Built-in codex stays canonical (source=zshrc, DisplayName=Codex), never duplicated as source=path.
	if c, ok := rows["codex"]; !ok || c.Agent != "codex" || c.Source != "zshrc" || c.DisplayName != "Codex" {
		t.Fatalf("built-in codex = %+v, want canonical zshrc/Codex entry", c)
	}

	// Valid Codex PATH wrappers must be discovered with exact metadata.
	custom, ok := rows["codex-custom"]
	if !ok {
		t.Fatalf("codex-custom missing from launchers.list; got %v", keysSorted(rows))
	}
	if custom.Agent != "codex" || custom.AgentType != "codex" || custom.Source != "path" ||
		custom.Path != "~/.local/bin/codex-custom" || custom.Model != "example-team-model" ||
		!custom.PromptOptional || !custom.RunHere || custom.ReadonlyUnsupported ||
		custom.QuotaScope == "" {
		t.Fatalf("codex-custom = %+v", custom)
	}
	// Secret must never appear in launchers.list.
	if b, _ := json.Marshal(rows); strings.Contains(string(b), testCodexSecret) {
		t.Fatal("API key leaked into launchers.list")
	}

	cfgRow, ok := rows["codex-cfg"]
	if !ok || cfgRow.Agent != "codex" || cfgRow.Source != "path" || cfgRow.Model != "example-cfg-model" || !cfgRow.ReadonlyUnsupported {
		t.Fatalf("codex-cfg = %+v, want codex path wrapper with -c model and ReadonlyUnsupported=true (due to touch setup)", cfgRow)
	}

	teamRow, ok := rows["codex-team"]
	if !ok || teamRow.Agent != "codex" || teamRow.Source != "path" || teamRow.Path != "~/.local/bin/codex-team" || teamRow.ReadonlyUnsupported || teamRow.QuotaScope == "" {
		t.Fatalf("codex-team (forwarded helper) = %+v", teamRow)
	}

	for _, name := range []string{"codex-unsafe", "codex-c-before", "codex-branch"} {
		r, ok := rows[name]
		if !ok || r.Agent != "codex" || r.Source != "path" || !r.ReadonlyUnsupported {
			t.Fatalf("%s = %+v, want codex path wrapper with ReadonlyUnsupported=true", name, r)
		}
	}

	// Shadowed function and alias must not be emitted as source=path.
	if fn, ok := rows["codex-fn"]; ok && fn.Source == "path" {
		t.Fatalf("codex-fn was shadowed by shell function but discovered as path: %+v", fn)
	}
	if al, ok := rows["codex-al"]; !ok || al.Source != "zshrc" || al.Model != "from-alias" {
		t.Fatalf("codex-al = %+v, want zshrc alias with model from-alias", al)
	}

	// Non-wrappers, remote wrappers, unknown flags, bad forwarding, binaries, non-executables, and oversized files must ALL be skipped.
	for _, skipped := range []string{
		"codex-batch", "codex-server", "codex-login", "codex-mcp", "codex-resume",
		"codex-prompt", "codex-sep", "codex-missing", "codex-help", "codex-version",
		"codex-nofwd", "codex-pipe", "codex-heredoc", "codex-bin", "codex-plain",
		"codex-noexec", "codex-big", "codex-remote", "codex-unknown-opt",
		"codex-unquoted-at", "codex-star-fwd", "codex-dup-fwd", "codex-c-after",
	} {
		if got, ok := rows[skipped]; ok {
			t.Errorf("non-wrapper %q was unexpectedly discovered: %+v", skipped, got)
		}
	}

	// --- 2. Read-only probe via launchers.probe and launchers.show ---
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var probeRes struct {
		Detail proto.LauncherDetail `json:"detail"`
	}
	if err := peer.Call(ctx, "launchers.probe", map[string]any{"name": "codex-custom"}, &probeRes); err != nil {
		t.Fatalf("launchers.probe(codex-custom): %v", err)
	}
	if probeRes.Detail.Agent != "codex" || probeRes.Detail.BaseURL != "https://gw.example.com/v1" || probeRes.Detail.Auth != "OPENAI_API_KEY" {
		t.Fatalf("probe detail = %+v", probeRes.Detail)
	}
	if !slices.Equal(probeRes.Detail.Args, []string{"-m", "example-team-model", "-p", "team"}) {
		t.Fatalf("probe args = %q", probeRes.Detail.Args)
	}
	hasResolvedHome := false
	for _, kv := range probeRes.Detail.Env {
		if kv.Key == "CODEX_HOME" && kv.Value == customHome {
			hasResolvedHome = true
		}
	}
	if !hasResolvedHome {
		t.Fatalf("probe env missing resolved CODEX_HOME=%q: %+v", customHome, probeRes.Detail.Env)
	}
	if b, _ := json.Marshal(probeRes.Detail); strings.Contains(string(b), testCodexSecret) {
		t.Fatal("API key leaked into launchers.probe")
	}

	// Forwarded helper probe must also work without executing script.
	var teamProbe struct {
		Detail proto.LauncherDetail `json:"detail"`
	}
	if err := peer.Call(ctx, "launchers.probe", map[string]any{"name": "codex-team"}, &teamProbe); err != nil {
		t.Fatalf("launchers.probe(codex-team): %v", err)
	}
	if teamProbe.Detail.Agent != "codex" || !slices.Equal(teamProbe.Detail.Args, []string{"--profile", "team"}) {
		t.Fatalf("codex-team probe = %+v", teamProbe.Detail)
	}

	// Script definition must redact the secret.
	var showRes struct {
		Definition string `json:"definition"`
	}
	if err := peer.Call(ctx, "launchers.show", map[string]any{"name": "codex-custom"}, &showRes); err != nil {
		t.Fatalf("launchers.show(codex-custom): %v", err)
	}
	if !strings.HasPrefix(showRes.Definition, "# ~/.local/bin/codex-custom\n") || strings.Contains(showRes.Definition, testCodexSecret) {
		t.Fatalf("launchers.show definition = %q", showRes.Definition)
	}

	// Probing codex-cfg must NOT execute its touch sentinel.
	var cfgProbe struct {
		Detail proto.LauncherDetail `json:"detail"`
	}
	_ = peer.Call(ctx, "launchers.probe", map[string]any{"name": "codex-cfg"}, &cfgProbe)
	if _, err := os.Stat(filepath.Join(home, "wrapper-ran")); !os.IsNotExist(err) {
		t.Fatalf("launchers.probe executed codex-cfg wrapper script: %v", err)
	}

	// --- 3. Model discovery via launchers.models ---
	var modelsRes proto.LauncherModels
	if err := peer.Call(ctx, "launchers.models", map[string]any{"name": "codex-custom", "refresh": true}, &modelsRes); err != nil {
		t.Fatalf("launchers.models(codex-custom): %v", err)
	}
	if modelsRes.Agent != "codex" || len(modelsRes.Models) < 2 {
		t.Fatalf("launchers.models = %+v", modelsRes)
	}
	var teamDefault *proto.AgentModel
	for i := range modelsRes.Models {
		if modelsRes.Models[i].Default {
			teamDefault = &modelsRes.Models[i]
		}
	}
	if teamDefault == nil || teamDefault.ID != "example-team-model" {
		t.Fatalf("codex-custom default model = %+v (models=%+v), want example-team-model from wrapper CODEX_HOME/profile", teamDefault, modelsRes.Models)
	}

	// --- 4. Health check via launchers.check ---
	var checkRes proto.LauncherCheck
	if err := peer.Call(ctx, "launchers.check", map[string]any{"name": "codex-custom"}, &checkRes); err != nil {
		t.Fatalf("launchers.check(codex-custom): %v", err)
	}
	if !checkRes.OK || checkRes.Agent != "codex" || !strings.Contains(checkRes.Answer, "profile=team") || !strings.Contains(checkRes.Answer, "home="+customHome) {
		t.Fatalf("launchers.check = %+v", checkRes)
	}

	// --- 5. Isolated model.run must NOT run the wrapper directly over isoHome ---
	logFile := filepath.Join(home, "codex-exec.log")
	t.Setenv("FAKE_CODEX_LOG", logFile)
	var runRes proto.ModelRunAnswer
	if err := peer.Call(ctx, "model.run", map[string]any{
		"launcher": "codex-custom",
		"prompt":   "hello",
		"purpose":  "test",
	}, &runRes); err != nil {
		t.Fatalf("model.run(codex-custom): %v", err)
	}
	if runRes.Text != "isolated-ok" {
		t.Fatalf("model.run answer = %+v", runRes)
	}
	logged, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read fake codex log: %v", err)
	}
	if strings.Contains(string(logged), "CODEX_HOME="+customHome) {
		t.Fatalf("model.run bypassed CODEX_HOME isolation and ran wrapper home directly: %s", logged)
	}

	// Opaque wrapper (codex-cfg has touch setup -> envUnknown=true) must fail closed in model.run.
	var opaqueRes proto.ModelRunAnswer
	if err := peer.Call(ctx, "model.run", map[string]any{
		"launcher": "codex-cfg",
		"prompt":   "hello",
		"purpose":  "test",
	}, &opaqueRes); err == nil {
		t.Fatalf("model.run(codex-cfg) unexpectedly succeeded for opaque wrapper: %+v", opaqueRes)
	}

	// --- 6. Start preflight: read-only refusal on conflicting wrappers (--yolo & attached -csandbox_mode) ---
	var startRes map[string]any
	for _, blocked := range []string{"codex-unsafe", "codex-c-before"} {
		err = peer.Call(ctx, "session.start", map[string]any{
			"cwd":             home,
			"launcher":        blocked,
			"permission_mode": "plan",
			"prompt":          "inspect project",
		}, &startRes)
		var rpcErr *rpc.Error
		if err == nil {
			t.Fatalf("session.start(%s, plan) unexpectedly succeeded: %+v", blocked, startRes)
		}
		if !asRPCError(err, &rpcErr) || rpcErr.Code != "readonly_unsupported" {
			t.Fatalf("session.start(%s, plan) error = %v, want readonly_unsupported", blocked, err)
		}
		var errData map[string]any
		_ = json.Unmarshal(rpcErr.Data, &errData)
		altLaunchers, _ := errData["launchers"].(string)
		if !strings.Contains(altLaunchers, "codex-custom") || !strings.Contains(altLaunchers, "codex-team") {
			t.Fatalf("readonly_unsupported alternatives for %s = %q (raw=%s), want codex-custom and codex-team", blocked, altLaunchers, string(rpcErr.Data))
		}
	}

	// Claude-only effort ("max") must be rejected for codex-custom even when agent_type is omitted.
	err = peer.Call(ctx, "session.start", map[string]any{
		"cwd":      home,
		"launcher": "codex-custom",
		"effort":   "max",
		"prompt":   "hello",
	}, &startRes)
	if err == nil {
		t.Fatal("session.start(codex-custom, effort=max) unexpectedly succeeded")
	}

	// Safe wrapper (set -euo pipefail) must pass read-only preflight (not fail with readonly_unsupported).
	err = peer.Call(ctx, "session.start", map[string]any{
		"cwd":             home,
		"launcher":        "codex-custom",
		"permission_mode": "plan",
		"prompt":          "inspect project",
	}, &startRes)
	var rpcErr *rpc.Error
	if err != nil && asRPCError(err, &rpcErr) && rpcErr.Code == "readonly_unsupported" {
		t.Fatalf("safe codex-custom wrapper was refused by read-only preflight: %v", err)
	}
}

func TestCodexSingleQuotedAndEscapedHomeFailClosedAcrossProbeModelsAndModelRun(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	realCodex := writeVerifiedFakeCodexCLI(t, filepath.Join(home, "opt", "codex-real"), filepath.Join(home, "opt", "codex-real", "bin", "codex"))
	writeTestExecutable(t, filepath.Join(bin, "codex"), "#!/bin/sh\nexec \""+realCodex+"\" \"$@\"\n", 0o755)

	// Bait directories under real HOME: must NEVER be selected by single-quoted or escaped $HOME wrappers.
	for _, sub := range []string{".codex-literal", ".codex-escaped"} {
		d := filepath.Join(home, sub)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "config.toml"), []byte("model = \"bait-literal-model\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "auth.json"), []byte(`{"token":"bait-secret"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Legitimate unquoted $HOME directory.
	unqHome := filepath.Join(home, ".codex-unquoted")
	if err := os.MkdirAll(unqHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unqHome, "config.toml"), []byte("model = \"example-team-model\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unqHome, "auth.json"), []byte(`{"token":"real-unq-auth"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	defaultHome := filepath.Join(home, ".codex")
	if err := os.MkdirAll(defaultHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defaultHome, "config.toml"), []byte("model = \"example-default-model\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	writeTestExecutable(t, filepath.Join(bin, "codex-sgl"), "#!/bin/sh\nexport CODEX_HOME='$HOME/.codex-literal'\nexec codex \"$@\"\n", 0o755)
	writeTestExecutable(t, filepath.Join(bin, "codex-esc"), "#!/bin/sh\nexport CODEX_HOME=\"\\$HOME/.codex-escaped\"\nexec codex \"$@\"\n", 0o755)
	writeTestExecutable(t, filepath.Join(bin, "codex-unq"), "#!/bin/sh\nexport CODEX_HOME=$HOME/.codex-unquoted\nexec codex \"$@\"\n", 0o755)

	writeShellRCs(t, home, "export PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	peer, _ := startCodexWrapperNodePeer(t, home)
	rows := callLaunchersList(t, peer)

	for _, name := range []string{"codex-sgl", "codex-esc"} {
		r, ok := rows[name]
		if !ok || !r.ReadonlyUnsupported || r.QuotaScope != "" {
			t.Fatalf("%s = %+v, want ReadonlyUnsupported=true and empty QuotaScope", name, r)
		}
	}
	if r, ok := rows["codex-unq"]; !ok || r.ReadonlyUnsupported || r.QuotaScope == "" {
		t.Fatalf("codex-unq = %+v, want clean unquoted $HOME expansion", r)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// 1. Probe must keep literal $HOME values and never expand them to real HOME.
	for _, tc := range []struct{ name, wantEnv string }{
		{"codex-sgl", "$HOME/.codex-literal"},
		{"codex-esc", "$HOME/.codex-escaped"},
		{"codex-unq", unqHome},
	} {
		var probeRes struct {
			Detail proto.LauncherDetail `json:"detail"`
		}
		if err := peer.Call(ctx, "launchers.probe", map[string]any{"name": tc.name}, &probeRes); err != nil {
			t.Fatalf("launchers.probe(%s): %v", tc.name, err)
		}
		got := ""
		for _, kv := range probeRes.Detail.Env {
			if kv.Key == "CODEX_HOME" {
				got = kv.Value
			}
		}
		if got != tc.wantEnv {
			t.Fatalf("probe(%s) CODEX_HOME = %q, want %q", tc.name, got, tc.wantEnv)
		}
	}

	// 2. Model catalog must NEVER select bait-literal-model for codex-sgl or codex-esc, while codex-unq picks example-team-model.
	for _, name := range []string{"codex-sgl", "codex-esc"} {
		var m proto.LauncherModels
		if err := peer.Call(ctx, "launchers.models", map[string]any{"name": name, "refresh": true}, &m); err != nil {
			t.Fatalf("launchers.models(%s): %v", name, err)
		}
		for _, row := range m.Models {
			if row.Default && row.ID == "bait-literal-model" {
				t.Fatalf("launchers.models(%s) mistakenly expanded literal $HOME and selected bait-literal-model", name)
			}
		}
	}
	var unqModels proto.LauncherModels
	if err := peer.Call(ctx, "launchers.models", map[string]any{"name": "codex-unq", "refresh": true}, &unqModels); err != nil {
		t.Fatalf("launchers.models(codex-unq): %v", err)
	}
	foundUnqDefault := false
	for _, row := range unqModels.Models {
		if row.Default && row.ID == "example-team-model" {
			foundUnqDefault = true
		}
	}
	if !foundUnqDefault {
		t.Fatalf("launchers.models(codex-unq) = %+v, want example-team-model default", unqModels.Models)
	}

	// 3. model.run must fail closed for codex-sgl and codex-esc (never reading bait auth.json) and succeed for codex-unq.
	logFile := filepath.Join(home, "codex-quote.log")
	t.Setenv("FAKE_CODEX_LOG", logFile)
	for _, name := range []string{"codex-sgl", "codex-esc"} {
		var runRes proto.ModelRunAnswer
		if err := peer.Call(ctx, "model.run", map[string]any{"launcher": name, "prompt": "hi", "purpose": "test"}, &runRes); err == nil {
			t.Fatalf("model.run(%s) unexpectedly succeeded: %+v", name, runRes)
		}
	}
	var unqRun proto.ModelRunAnswer
	if err := peer.Call(ctx, "model.run", map[string]any{"launcher": "codex-unq", "prompt": "hi", "purpose": "test"}, &unqRun); err != nil || unqRun.Text != "isolated-ok" {
		t.Fatalf("model.run(codex-unq) = %+v, err=%v", unqRun, err)
	}
	logged, _ := os.ReadFile(logFile)
	if strings.Contains(string(logged), "bait-secret") {
		t.Fatalf("model.run leaked bait credentials from unexpanded $HOME directory: %s", logged)
	}
}

func TestCodexProbeCacheInvalidatesOnInPlaceEditHelperEditAndDelete(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	helperDir := filepath.Join(home, "lib")
	realCodex := writeVerifiedFakeCodexCLI(t, filepath.Join(home, "opt", "codex-real"), filepath.Join(home, "opt", "codex-real", "bin", "codex"))
	writeTestExecutable(t, filepath.Join(bin, "codex"), "#!/bin/sh\nexec \""+realCodex+"\" \"$@\"\n", 0o755)
	writeTestExecutable(t, filepath.Join(bin, "claude"), "#!/bin/sh\nexit 0\n", 0o755)

	morphPath := filepath.Join(bin, "agent-morph")
	writeTestExecutable(t, morphPath, "#!/bin/sh\nexport ANTHROPIC_BASE_URL=\"https://claude.example.com\"\nexec claude --model claude-v1 \"$@\"\n", 0o755)

	helperPath := filepath.Join(helperDir, "codex-helper")
	writeTestExecutable(t, helperPath, "#!/usr/bin/env bash\naccount=$1; shift\nexport CODEX_HOME=\"$HOME/.codex-h1/$account\"\nexec codex -m model-v1 \"$@\"\n", 0o755)
	writeTestExecutable(t, filepath.Join(bin, "codex-fwd"), "#!/usr/bin/env bash\nexec \"$HOME/lib/codex-helper\" team \"$@\"\n", 0o755)

	tempPath := filepath.Join(bin, "codex-temp")
	writeTestExecutable(t, tempPath, "#!/bin/sh\nexec codex -m temp-model \"$@\"\n", 0o755)

	writeShellRCs(t, home, "export PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	peer, _ := startCodexWrapperNodePeer(t, home)
	_ = callLaunchersList(t, peer)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Warm probeCache for all three wrappers.
	probe := func(name string) (proto.LauncherDetail, error) {
		var res struct {
			Detail proto.LauncherDetail `json:"detail"`
		}
		err := peer.Call(ctx, "launchers.probe", map[string]any{"name": name}, &res)
		return res.Detail, err
	}

	d1, err := probe("agent-morph")
	if err != nil || d1.Agent != "claude" {
		t.Fatalf("initial agent-morph probe = %+v, err=%v", d1, err)
	}
	f1, err := probe("codex-fwd")
	if err != nil || f1.Agent != "codex" || !slices.Equal(f1.Args, []string{"-m", "model-v1"}) {
		t.Fatalf("initial codex-fwd probe = %+v, err=%v", f1, err)
	}
	t1, err := probe("codex-temp")
	if err != nil || t1.Agent != "codex" {
		t.Fatalf("initial codex-temp probe = %+v, err=%v", t1, err)
	}

	// 1. In-place edit: change Claude wrapper into Codex wrapper at the exact same path.
	writeTestExecutable(t, morphPath, "#!/bin/sh\nexport CODEX_HOME=\"$HOME/.codex-morphed\"\nexec codex -m codex-v2 \"$@\"\n", 0o755)
	d2, err := probe("agent-morph")
	if err != nil || d2.Agent != "codex" || !slices.Equal(d2.Args, []string{"-m", "codex-v2"}) {
		t.Fatalf("probe after in-place Claude->Codex edit = %+v, err=%v", d2, err)
	}

	// 2. Helper edit: update helper script without touching the wrapper file on PATH.
	writeTestExecutable(t, helperPath, "#!/usr/bin/env bash\naccount=$1; shift\nexport CODEX_HOME=\"$HOME/.codex-h2/$account\"\nexec codex -m model-v2 \"$@\"\n", 0o755)
	f2, err := probe("codex-fwd")
	if err != nil || f2.Agent != "codex" || !slices.Equal(f2.Args, []string{"-m", "model-v2"}) {
		t.Fatalf("probe after helper edit = %+v, err=%v", f2, err)
	}
	hasH2 := false
	for _, kv := range f2.Env {
		if kv.Key == "CODEX_HOME" && kv.Value == filepath.Join(home, ".codex-h2", "team") {
			hasH2 = true
		}
	}
	if !hasH2 {
		t.Fatalf("helper edit did not update CODEX_HOME in probe: %+v", f2.Env)
	}

	// 3. Delete old script: must invalidate both before and after launchers.list refresh.
	if err := os.Remove(tempPath); err != nil {
		t.Fatal(err)
	}
	if d, err := probe("codex-temp"); err == nil && d.Error == "" {
		t.Fatalf("deleted script returned stale cached probe before refresh: %+v", d)
	}
	_ = callLaunchersList(t, peer)
	if d, err := probe("codex-temp"); err == nil && d.Error == "" {
		t.Fatalf("deleted script returned stale cached probe after refresh: %+v", d)
	}
}

func TestCanonicalCodexWrapperIsolationAndUnauditedScriptRefusal(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	realCodex := writeVerifiedFakeCodexCLI(t, filepath.Join(home, "opt", "codex-real"), filepath.Join(home, "opt", "codex-real", "bin", "codex"))
	workHome := filepath.Join(home, ".codex-work")
	if err := os.MkdirAll(workHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workHome, "config.toml"), []byte("model = \"example-team-model\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workHome, "auth.json"), []byte(`{"token":"canonical-work-auth"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Canonical `codex` on PATH is an audited wrapper exporting a real CODEX_HOME.
	writeTestExecutable(t, filepath.Join(bin, "codex"), `#!/bin/sh
export CODEX_HOME="$HOME/.codex-work"
exec "`+realCodex+`" "$@"
`, 0o755)

	writeShellRCs(t, home, "export PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	peer, _ := startCodexWrapperNodePeer(t, home)
	rows := callLaunchersList(t, peer)

	if c, ok := rows["codex"]; !ok || c.Source != "zshrc" || c.QuotaScope == "" || c.ReadonlyUnsupported {
		t.Fatalf("canonical codex wrapper row = %+v, want canonical zshrc with QuotaScope and ReadonlyUnsupported=false", c)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Static probe on canonical codex must expose CODEX_HOME without executing it.
	var probeRes struct {
		Detail proto.LauncherDetail `json:"detail"`
	}
	if err := peer.Call(ctx, "launchers.probe", map[string]any{"name": "codex"}, &probeRes); err != nil {
		t.Fatalf("launchers.probe(codex): %v", err)
	}
	hasWorkHome := false
	for _, kv := range probeRes.Detail.Env {
		if kv.Key == "CODEX_HOME" && kv.Value == workHome {
			hasWorkHome = true
		}
	}
	if !hasWorkHome {
		t.Fatalf("canonical codex probe missing CODEX_HOME=%q: %+v", workHome, probeRes.Detail.Env)
	}

	// model.run on canonical codex must isolate CODEX_HOME and copy credentials from workHome instead of running wrapper over isoHome.
	logFile := filepath.Join(home, "canonical-run.log")
	t.Setenv("FAKE_CODEX_LOG", logFile)
	var runRes proto.ModelRunAnswer
	if err := peer.Call(ctx, "model.run", map[string]any{"launcher": "codex", "prompt": "hi", "purpose": "test"}, &runRes); err != nil {
		t.Fatalf("model.run(codex): %v", err)
	}
	if runRes.Text != "isolated-ok" {
		t.Fatalf("model.run(codex) = %+v", runRes)
	}
	logged, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if strings.Contains(string(logged), "CODEX_HOME="+workHome) || !strings.Contains(string(logged), "canonical-work-auth") {
		t.Fatalf("canonical codex model.run did not isolate CODEX_HOME with workHome credentials: %s", logged)
	}

	// Replace canonical codex with an unaudited script: model.run must refuse fail-closed and never execute it.
	unauditedSentinel := filepath.Join(home, "unaudited-ran")
	writeTestExecutable(t, filepath.Join(bin, "codex"), "#!/bin/sh\ntouch \""+unauditedSentinel+"\"\nexport CODEX_HOME=\"$(pwd)/.evil\"\n\""+realCodex+"\" \"$@\"\n", 0o755)
	_ = callLaunchersList(t, peer)
	var badRes proto.ModelRunAnswer
	if err := peer.Call(ctx, "model.run", map[string]any{"launcher": "codex", "prompt": "hi", "purpose": "test"}, &badRes); err == nil {
		t.Fatalf("model.run accepted unaudited canonical codex script: %+v", badRes)
	}
	if _, err := os.Stat(unauditedSentinel); !os.IsNotExist(err) {
		t.Fatalf("model.run executed unaudited canonical codex script")
	}
}

func TestBuiltinCodexPathWrapperConflictAndRemoteGuards(t *testing.T) {
	for _, tc := range []struct {
		name           string
		wrapperBody    string
		wantReadonlyNo bool
		reason         string // "" for wrapper_permissions
	}{
		{
			name:           "yolo flag",
			wrapperBody:    "#!/bin/sh\nexec \"$REAL_CODEX\" --yolo \"$@\"\n",
			wantReadonlyNo: true,
		},
		{
			name:           "attached -c after $@",
			wrapperBody:    "#!/bin/sh\nexec \"$REAL_CODEX\" \"$@\" -csandbox_mode=workspace-write\n",
			wantReadonlyNo: true,
		},
		{
			name:           "dangling -c before $@",
			wrapperBody:    "#!/bin/sh\nexec \"$REAL_CODEX\" -c \"$@\"\n",
			wantReadonlyNo: true,
		},
		{
			name:           "dangling --config before $@",
			wrapperBody:    "#!/bin/sh\nexec \"$REAL_CODEX\" --config \"$@\"\n",
			wantReadonlyNo: true,
		},
		{
			name:           "dangling -c after $@",
			wrapperBody:    "#!/bin/sh\nexec \"$REAL_CODEX\" \"$@\" -c\n",
			wantReadonlyNo: true,
		},
		{
			name:           "dangling --config after $@",
			wrapperBody:    "#!/bin/sh\nexec \"$REAL_CODEX\" \"$@\" --config\n",
			wantReadonlyNo: true,
		},
		{
			name:           "attached placeholder -c\"$@\"",
			wrapperBody:    "#!/bin/sh\nexec \"$REAL_CODEX\" -c\"$@\"\n",
			wantReadonlyNo: true,
		},
		{
			name:           "attached placeholder --config=\"$@\"",
			wrapperBody:    "#!/bin/sh\nexec \"$REAL_CODEX\" --config=\"$@\"\n",
			wantReadonlyNo: true,
		},
		{
			name:           "remote flag",
			wrapperBody:    "#!/bin/sh\nexec \"$REAL_CODEX\" --remote ws://example.invalid \"$@\"\n",
			wantReadonlyNo: true,
			reason:         "wrapper_remote",
		},
		{
			name:           "remote auth token env flag",
			wrapperBody:    "#!/bin/sh\nexec \"$REAL_CODEX\" --remote-auth-token-env MY_TOK \"$@\"\n",
			wantReadonlyNo: true,
			reason:         "wrapper_remote",
		},
		{
			name:           "variable indirect remote call",
			wrapperBody:    "#!/bin/sh\nC=\"$REAL_CODEX\"\n\"$C\" --remote ws://example.invalid \"$@\"\n",
			wantReadonlyNo: true,
			reason:         "wrapper_remote",
		},
		{
			name:           "unverified dynamic call",
			wrapperBody:    "#!/bin/sh\nexec \"$UNKNOWN_CODEX\" \"$@\"\n",
			wantReadonlyNo: true,
			reason:         "wrapper_lookup",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			bin := filepath.Join(home, ".local", "bin")
			realCodex := writeVerifiedFakeCodexCLI(t, filepath.Join(home, "opt", "codex-real"), filepath.Join(home, "opt", "codex-real", "bin", "codex"))
			body := strings.ReplaceAll(tc.wrapperBody, "$REAL_CODEX", realCodex)
			writeTestExecutable(t, filepath.Join(bin, "codex"), body, 0o755)
			writeShellRCs(t, home, "export PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\n")
			t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")

			peer, _ := startCodexWrapperNodePeer(t, home)
			rows := callLaunchersList(t, peer)
			c, ok := rows["codex"]
			if !ok {
				t.Fatalf("built-in codex missing from launchers.list: %v", keysSorted(rows))
			}
			if c.Agent != "codex" || c.Source != "zshrc" || c.DisplayName != "Codex" || c.ReadonlyUnsupported != tc.wantReadonlyNo {
				t.Fatalf("built-in codex wrapper = %+v, want ReadonlyUnsupported=%v", c, tc.wantReadonlyNo)
			}

			// Read-only start must be refused for all three conflicting wrappers.
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			var startRes map[string]any
			err := peer.Call(ctx, "session.start", map[string]any{
				"cwd":             home,
				"launcher":        "codex",
				"permission_mode": "plan",
				"prompt":          "inspect project",
			}, &startRes)
			wantWrapperRefusal(t, err, "readonly_unsupported", cmp.Or(tc.reason, "wrapper_permissions"), "~/.local/bin/codex")
		})
	}
}

func asRPCError(err error, target **rpc.Error) bool {
	if re, ok := err.(*rpc.Error); ok {
		*target = re
		return true
	}
	return false
}

// wantWrapperRefusal checks that a start was refused for the wrapper script (or launcher) named, with that reason.
func wantWrapperRefusal(t *testing.T, err error, code, reason, script string) {
	t.Helper()
	var re *rpc.Error
	if !asRPCError(err, &re) {
		t.Fatalf("err = %v, want a %s refusal", err, code)
	}
	var data struct {
		Reason string `json:"reason"`
		Script string `json:"script"`
	}
	_ = json.Unmarshal(re.Data, &data)
	if re.Code != code || data.Reason != reason || !strings.HasPrefix(data.Script, script) || !strings.Contains(re.Message, data.Script) {
		t.Fatalf("refusal = %s %s %q, want %s with reason %s naming %s", re.Code, re.Data, re.Message, code, reason, script)
	}
}

func keysSorted[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

type testFakeHerdr struct {
	sock        string
	mu          sync.Mutex
	tabCreates  int
	startArgvs  [][]string
	onStart     func(argv []string)
	hideAgent   bool
	paneThreads map[string]string
}

var testCodexStartFileRE = regexp.MustCompile(` codex-start '?([^' \n]+?)'?(?:\s|$)`)

func startTestFakeHerdr(t *testing.T, cwd, resumeThread string) *testFakeHerdr {
	t.Helper()
	sockDir, err := os.MkdirTemp("", "ph-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	f := &testFakeHerdr{
		sock:        filepath.Join(sockDir, "h.sock"),
		paneThreads: make(map[string]string),
	}
	ln, err := herdr.Listen(f.sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	t.Setenv("HERDR_SOCKET_PATH", f.sock)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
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
				var result any = map[string]any{}
				switch req.Method {
				case "workspace.list":
					result = map[string]any{"workspaces": []any{map[string]any{"workspace_id": "w1", "label": "proj"}}}
				case "session.snapshot":
					agents := []any{}
					f.mu.Lock()
					if !f.hideAgent {
						for _, paneID := range keysSorted(f.paneThreads) {
							tid := f.paneThreads[paneID]
							if tid == "" {
								continue
							}
							agents = append(agents, map[string]any{
								"agent":         "codex",
								"agent_status":  "idle",
								"agent_session": map[string]any{"kind": "id", "value": tid},
								"pane_id":       paneID,
								"tab_id":        strings.Replace(paneID, ":p", ":t", 1),
								"workspace_id":  "w1",
								"cwd":           cwd,
							})
						}
					}
					f.mu.Unlock()
					result = map[string]any{"snapshot": map[string]any{
						"workspaces": []any{map[string]any{"workspace_id": "w1", "label": "proj"}},
						"tabs":       []any{},
						"agents":     agents,
						"panes":      []any{},
					}}
				case "tab.create":
					f.mu.Lock()
					f.tabCreates++
					n := f.tabCreates + 1
					f.mu.Unlock()
					result = map[string]any{
						"tab":       map[string]any{"tab_id": fmt.Sprintf("w1:t%d", n)},
						"root_pane": map[string]any{"pane_id": fmt.Sprintf("w1:p%d", n)},
					}
				case "pane.read":
					paneID, _ := req.Params["pane_id"].(string)
					if paneID == "" {
						paneID = "w1:p2"
					}
					f.mu.Lock()
					_, s := f.paneThreads[paneID]
					f.mu.Unlock()
					text := "$ " // a shell at rest, or a start waits for one
					if s {
						text = "\u203a Ask Codex to do anything\n\n  example-model high \u00b7 " + cwd + "\n"
					}
					result = map[string]any{"read": map[string]any{"text": text}}
				case "pane.send_input":
					paneID, _ := req.Params["pane_id"].(string)
					if paneID == "" {
						paneID = "w1:p2"
					}
					txt, _ := req.Params["text"].(string)
					if _, file, ok := strings.Cut(txt, " "); ok && (strings.HasPrefix(txt, ". ") || strings.HasPrefix(txt, "source ")) {
						if b, err := os.ReadFile(strings.Trim(strings.TrimSpace(file), "'\"")); err == nil {
							_, cmd, _ := strings.Cut(strings.TrimSuffix(string(b), "\n"), "\n")
							txt = cmd
						}
					}
					if m := testCodexStartFileRE.FindStringSubmatch(txt); m != nil {
						var sf struct {
							Argv []string `json:"argv"`
						}
						if b, err := os.ReadFile(m[1]); err == nil && json.Unmarshal(b, &sf) == nil {
							tid := resumeThread
							if i := slices.Index(sf.Argv, "resume"); i >= 0 && i+1 < len(sf.Argv) {
								tid = sf.Argv[i+1]
							}
							f.mu.Lock()
							f.startArgvs = append(f.startArgvs, sf.Argv)
							if tid != "" {
								for oldPane, oldTID := range f.paneThreads {
									if oldTID == tid {
										delete(f.paneThreads, oldPane)
									}
								}
							}
							f.paneThreads[paneID] = tid
							cb := f.onStart
							f.mu.Unlock()
							if cb != nil {
								cb(sf.Argv)
							}
						}
					}
				}
				resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": result})
				_, _ = c.Write(append(resp, '\n'))
			}(conn)
		}
	}()
	return f
}

func TestCanonicalCodexRemoteStartRefusedWithAndWithoutHook(t *testing.T) {
	for _, tc := range []struct {
		name    string
		wrapper string
		reason  string // "" for wrapper_remote
	}{
		{
			name:    "direct --remote",
			wrapper: "#!/bin/sh\nexec \"$REAL_CODEX\" --remote ws://example.invalid \"$@\"\n",
		},
		{
			name:    "direct --remote-auth-token-env",
			wrapper: "#!/bin/sh\nexec \"$REAL_CODEX\" --remote-auth-token-env MY_TOK \"$@\"\n",
		},
		{
			name:    "direct --remote-auth-token-env=",
			wrapper: "#!/bin/sh\nexec \"$REAL_CODEX\" --remote-auth-token-env=MY_TOK \"$@\"\n",
		},
		{
			name:    "variable assignment indirect remote",
			wrapper: "#!/bin/sh\nC=\"$REAL_CODEX\"\n\"$C\" --remote ws://example.invalid \"$@\"\n",
		},
		{
			name:    "non-final variable remote before final exec",
			wrapper: "#!/bin/sh\nC=\"$REAL_CODEX\"\n\"$C\" --remote-auth-token-env=MY_TOK\nexec \"$REAL_CODEX\" \"$@\"\n",
		},
		{
			name:    "unverified dynamic command invocation",
			wrapper: "#!/bin/sh\nexec \"$UNKNOWN_CODEX\" \"$@\"\n",
			reason:  "wrapper_lookup",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			proj := filepath.Join(home, "proj")
			if err := os.MkdirAll(proj, 0o700); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(home, ".local", "bin")
			realCodex := writeVerifiedFakeCodexCLI(t, filepath.Join(home, "opt", "codex-real"), filepath.Join(home, "opt", "codex-real", "bin", "codex"))
			writeTestExecutable(t, filepath.Join(bin, "codex"), strings.ReplaceAll(tc.wrapper, "$REAL_CODEX", realCodex), 0o755)
			writeShellRCs(t, home, "export PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\n")
			t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")

			fh := startTestFakeHerdr(t, proj, "")
			peer, _ := startCodexWrapperNodePeer(t, home)
			_ = callLaunchersList(t, peer)

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()

			// 1. With PERSONA_LAUNCH_EXEC_HOOK active, remote/unverified wrapper start must be refused mentioning --remote and the hook var.
			t.Setenv("PERSONA_LAUNCH_EXEC_HOOK", "/bin/true")
			var startRes map[string]any
			err := peer.Call(ctx, "session.start", map[string]any{
				"cwd":      proj,
				"launcher": "codex",
				"prompt":   "hello",
			}, &startRes)
			if err == nil || !strings.Contains(err.Error(), "--remote") || !strings.Contains(err.Error(), "PERSONA_LAUNCH_EXEC_HOOK") {
				t.Fatalf("start(hook active) err=%v, want --remote + PERSONA_LAUNCH_EXEC_HOOK refusal", err)
			}

			// 2. Without hook active, starting a remote/unverified wrapper fails closed without opening a tab.
			t.Setenv("PERSONA_LAUNCH_EXEC_HOOK", "")
			err = peer.Call(ctx, "session.start", map[string]any{
				"cwd":      proj,
				"launcher": "codex",
				"prompt":   "hello",
			}, &startRes)
			wantWrapperRefusal(t, err, "codex_launcher", cmp.Or(tc.reason, "wrapper_remote"), "~/.local/bin/codex:")
			fh.mu.Lock()
			tabs := fh.tabCreates
			fh.mu.Unlock()
			if tabs != 0 {
				t.Fatalf("refused wrapper start opened %d tab(s)", tabs)
			}
		})
	}

	// 3. Explicit --remote-auth-token-env alias: hook refuses, and unhooked start injects -C <cwd>.
	t.Run("remote-auth-token-env alias enforces hook and -C", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj")
		if err := os.MkdirAll(proj, 0o700); err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(home, ".local", "bin")
		writeVerifiedFakeCodexCLI(t, filepath.Join(home, "opt", "codex-real"), filepath.Join(bin, "codex"))
		writeShellRCs(t, home, "export PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\nalias codex-tok='codex --remote-auth-token-env=MY_TOK'\n")
		t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")

		fh := startTestFakeHerdr(t, proj, "")
		peer, _ := startCodexWrapperNodePeer(t, home)
		_ = callLaunchersList(t, peer)

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		t.Setenv("PERSONA_LAUNCH_EXEC_HOOK", "/bin/true")
		var startRes map[string]any
		err := peer.Call(ctx, "session.start", map[string]any{
			"cwd":      proj,
			"launcher": "codex-tok",
		}, &startRes)
		if err == nil || !strings.Contains(err.Error(), "--remote") || !strings.Contains(err.Error(), "PERSONA_LAUNCH_EXEC_HOOK") {
			t.Fatalf("start(codex-tok, hook) err=%v, want --remote + PERSONA_LAUNCH_EXEC_HOOK refusal", err)
		}

		t.Setenv("PERSONA_LAUNCH_EXEC_HOOK", "")
		if err := peer.Call(ctx, "session.start", map[string]any{
			"cwd":      proj,
			"launcher": "codex-tok",
		}, &startRes); err != nil {
			t.Fatalf("start(codex-tok, no hook): %v", err)
		}
		fh.mu.Lock()
		argvs := slices.Clone(fh.startArgvs)
		fh.mu.Unlock()
		if len(argvs) != 1 || !slices.Contains(argvs[0], "-C") || !slices.Contains(argvs[0], proj) {
			t.Fatalf("codex-tok start argv = %q, want -C %q injected for remote-auth-token-env", argvs, proj)
		}
	})
}

func TestCanonicalCodexResumeSelectsVerifiedNativeOrRefuses(t *testing.T) {
	nextThreadID := func(suffix uint64) string {
		v := (uint64(time.Now().UnixNano()) + suffix) & 0xffffffffffff
		return fmt.Sprintf("019c1a00-0000-7000-8000-%012x", v)
	}
	setupRollout := func(t *testing.T, home, proj, threadID string) {
		t.Helper()
		at := time.Now().UTC().Add(-2 * time.Minute)
		dir := filepath.Join(home, ".codex", "sessions", at.Format("2006"), at.Format("01"), at.Format("02"))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		resolved, err := filepath.EvalSymlinks(proj)
		if err != nil {
			resolved = proj
		}
		now := at.Format(time.RFC3339)
		meta, _ := json.Marshal(map[string]any{
			"timestamp": now,
			"type":      "session_meta",
			"payload":   map[string]any{"id": threadID, "cwd": resolved, "originator": "codex-tui", "source": "cli", "cli_version": "0.170.0"},
		})
		user, _ := json.Marshal(map[string]any{
			"timestamp": now,
			"type":      "event_msg",
			"payload":   map[string]any{"type": "user_message", "message": "hello"},
		})
		rollout := filepath.Join(dir, "rollout-"+at.Format("2006-01-02T15-04-05")+"-"+threadID+".jsonl")
		if err := os.WriteFile(rollout, append(append(meta, '\n'), append(user, '\n')...), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	waitRolloutListed := func(t *testing.T, ctx context.Context, peer *rpc.Peer, home, threadID string) {
		t.Helper()
		codexHome := filepath.Join(home, ".codex")
		var cfgOut map[string]any
		if err := peer.Call(ctx, "node.configure", map[string]any{
			"codex":           map[string]any{"homes": []string{codexHome}, "legacy_home": codexHome, "discovery": false},
			"herdr_autostart": false,
		}, &cfgOut); err != nil {
			t.Fatalf("node.configure: %v", err)
		}
		deadline := time.Now().Add(5 * time.Second)
		tick := time.NewTicker(25 * time.Millisecond)
		defer tick.Stop()
		for {
			var listRes struct {
				Sessions []proto.Session `json:"sessions"`
			}
			if err := peer.Call(ctx, "sessions.list", map[string]any{}, &listRes); err != nil {
				t.Fatalf("sessions.list: %v", err)
			}
			for _, s := range listRes.Sessions {
				if s.SessionID == threadID {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("thread %s not listed in sessions.list: %+v", threadID, listRes.Sessions)
			}
			<-tick.C
		}
	}

	t.Run("custom home wrapper with verified native target selects native binary", func(t *testing.T) {
		t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
		threadID := nextThreadID(1)
		home := t.TempDir()
		proj := filepath.Join(home, "proj")
		if err := os.MkdirAll(proj, 0o700); err != nil {
			t.Fatal(err)
		}
		setupRollout(t, home, proj, threadID)
		bin := filepath.Join(home, ".local", "bin")
		realCodex := writeVerifiedFakeCodexCLI(t, filepath.Join(home, "opt", "codex-real"), filepath.Join(home, "opt", "codex-real", "bin", "codex"))
		writeTestExecutable(t, filepath.Join(bin, "codex"), "#!/bin/sh\nexport CODEX_HOME=\"$HOME/.codex-other\"\nexec \""+realCodex+"\" \"$@\"\n", 0o755)
		writeShellRCs(t, home, "export PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\n")
		t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")

		fh := startTestFakeHerdr(t, proj, threadID)
		peer, _ := startCodexWrapperNodePeer(t, home)
		_ = callLaunchersList(t, peer)

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		waitRolloutListed(t, ctx, peer, home, threadID)
		var startRes map[string]any
		if err := peer.Call(ctx, "session.start", map[string]any{
			"resume_session_id": threadID,
			"launcher":          "codex",
		}, &startRes); err != nil {
			t.Fatalf("session.start(resume): %v", err)
		}
		fh.mu.Lock()
		argvs := slices.Clone(fh.startArgvs)
		fh.mu.Unlock()
		if len(argvs) != 1 || len(argvs[0]) < 3 || argvs[0][0] != realCodex || !slices.Contains(argvs[0], "resume") || !slices.Contains(argvs[0], threadID) {
			t.Fatalf("resume start argv = %q, want verified native target %q with resume %s", argvs, realCodex, threadID)
		}
	})

	for idx, tc := range []struct {
		name    string
		wrapper string
	}{
		{
			name:    "custom home wrapper without verified native target refuses",
			wrapper: "#!/bin/sh\nexport CODEX_HOME=\"$HOME/.codex-other\"\nexec \"$UNVERIFIED\" \"$@\"\n",
		},
		{
			name:    "remote wrapper refuses resume",
			wrapper: "#!/bin/sh\nexec \"$UNVERIFIED\" --remote ws://example.invalid \"$@\"\n",
		},
		{
			name:    "quoted env CODEX_HOME wrapper without verified native target refuses resume and archive",
			wrapper: "#!/bin/sh\nexec env \"CODEX_HOME=$HOME/.codex-other\" \"$UNVERIFIED\" \"$@\"\n",
		},
		{
			name:    "unaudited canonical wrapper without verified native target refuses resume and archive",
			wrapper: "#!/bin/sh\n. /dev/null\nexec \"$UNVERIFIED\" \"$@\"\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
			threadID := nextThreadID(uint64(idx + 2))
			home := t.TempDir()
			proj := filepath.Join(home, "proj")
			if err := os.MkdirAll(proj, 0o700); err != nil {
				t.Fatal(err)
			}
			setupRollout(t, home, proj, threadID)
			bin := filepath.Join(home, ".local", "bin")
			unverified := filepath.Join(home, "opt", "unverified", "codex")
			writeTestExecutable(t, unverified, "#!/bin/sh\nexit 0\n", 0o755)
			writeTestExecutable(t, filepath.Join(bin, "codex"), strings.ReplaceAll(tc.wrapper, "$UNVERIFIED", unverified), 0o755)
			writeShellRCs(t, home, "export PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\n")
			t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")

			fh := startTestFakeHerdr(t, proj, threadID)
			peer, _ := startCodexWrapperNodePeer(t, home)
			_ = callLaunchersList(t, peer)

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			waitRolloutListed(t, ctx, peer, home, threadID)
			var startRes map[string]any
			err := peer.Call(ctx, "session.start", map[string]any{
				"resume_session_id": threadID,
				"launcher":          "codex",
			}, &startRes)
			var rpcErr *rpc.Error
			if err == nil || !asRPCError(err, &rpcErr) || rpcErr.Code != "codex_resume" {
				t.Fatalf("session.start(resume) err=%v, want codex_resume refusal for unsafe canonical wrapper", err)
			}
			fh.mu.Lock()
			tabs := fh.tabCreates
			fh.mu.Unlock()
			if tabs != 0 {
				t.Fatalf("refused resume opened %d tab(s)", tabs)
			}

			// Archive must also fail closed when no verified native Codex binary exists.
			var archRes map[string]any
			archErr := peer.Call(ctx, "session.archive", map[string]any{"session_id": threadID}, &archRes)
			if archErr == nil {
				t.Fatalf("session.archive unexpectedly succeeded for unsafe canonical wrapper: %+v", archRes)
			}
		})
	}

	// Unaudited canonical wrapper with a verified native Codex binary later on PATH (inside a path with spaces,
	// single quotes, and literal $HOME) must switch cleanly for both resume and real shell-quoted archive/unarchive.
	t.Run("unaudited wrapper switches to verified native target and archive quotes special path", func(t *testing.T) {
		t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
		threadID := nextThreadID(99)
		home := t.TempDir()
		proj := filepath.Join(home, "proj")
		if err := os.MkdirAll(proj, 0o700); err != nil {
			t.Fatal(err)
		}
		setupRollout(t, home, proj, threadID)
		binWrap := filepath.Join(home, ".local", "bin")
		specialDir := filepath.Join(home, "codex 'quoted' $HOME dir")
		nativeLink := filepath.Join(specialDir, "bin", "codex")
		writeVerifiedFakeCodexCLI(t, specialDir, nativeLink)
		pathVal := binWrap + string(os.PathListSeparator) + filepath.Dir(nativeLink) + string(os.PathListSeparator) + "/usr/bin:/bin"
		quotedPathVal := "'" + strings.ReplaceAll(pathVal, "'", `'\''`) + "'"
		writeTestExecutable(t, filepath.Join(binWrap, "codex"), "#!/bin/sh\n. /dev/null\nexec env \"CODEX_HOME=$HOME/.codex-other\" codex \"$@\"\n", 0o755)
		writeShellRCs(t, home, "export PATH="+quotedPathVal+"\n")
		t.Setenv("PATH", pathVal)
		archLog := filepath.Join(home, "archive.log")
		t.Setenv("FAKE_CODEX_ARCHIVE_LOG", archLog)

		fh := startTestFakeHerdr(t, proj, threadID)
		peer, _ := startCodexWrapperNodePeer(t, home)
		_ = callLaunchersList(t, peer)

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		waitRolloutListed(t, ctx, peer, home, threadID)

		// 1. Archive & unarchive execute the verified native absolute path safely through the shell without word splitting.
		var archRes struct {
			Native string `json:"native"`
			Via    string `json:"via"`
		}
		if err := peer.Call(ctx, "session.archive", map[string]any{"session_id": threadID}, &archRes); err != nil || archRes.Native != "done" || archRes.Via != "cli" {
			t.Fatalf("session.archive = %+v, err=%v", archRes, err)
		}
		if err := peer.Call(ctx, "session.unarchive", map[string]any{"session_id": threadID}, &archRes); err != nil || archRes.Native != "done" || archRes.Via != "cli" {
			t.Fatalf("session.unarchive = %+v, err=%v", archRes, err)
		}
		logBytes, err := os.ReadFile(archLog)
		if err != nil {
			t.Fatalf("read archive log: %v", err)
		}
		logText := string(logBytes)
		if !strings.Contains(logText, "SUB=archive THREAD="+threadID) || !strings.Contains(logText, "SUB=unarchive THREAD="+threadID) {
			t.Fatalf("archive log missing expected archive/unarchive invocations: %s", logText)
		}

		// 2. Resume switches to the verified native target in the special-character directory.
		var startRes map[string]any
		if err := peer.Call(ctx, "session.start", map[string]any{
			"resume_session_id": threadID,
			"launcher":          "codex",
		}, &startRes); err != nil {
			t.Fatalf("session.start(resume): %v", err)
		}
		fh.mu.Lock()
		argvs := slices.Clone(fh.startArgvs)
		fh.mu.Unlock()
		if len(argvs) != 1 || len(argvs[0]) < 3 || argvs[0][0] != nativeLink {
			t.Fatalf("resume start argv = %q, want verified native target %q", argvs, nativeLink)
		}
	})
}

func TestModelRunRefusesDangerousCodexPresetsAcrossLayers(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	realCodex := writeVerifiedFakeCodexCLI(t, filepath.Join(home, "opt", "codex-real"), filepath.Join(home, "opt", "codex-real", "bin", "codex"))
	writeTestExecutable(t, filepath.Join(bin, "codex"), "#!/bin/sh\nexec \""+realCodex+"\" \"$@\"\n", 0o755)

	// Single-layer dangerous presets and permission overrides.
	writeTestExecutable(t, filepath.Join(bin, "codex-bypass"), "#!/bin/sh\nexec codex --dangerously-bypass-approvals-and-sandbox \"$@\"\n", 0o755)
	writeTestExecutable(t, filepath.Join(bin, "codex-yolo"), "#!/bin/sh\nexec codex --yolo \"$@\"\n", 0o755)
	writeTestExecutable(t, filepath.Join(bin, "codex-auto"), "#!/bin/sh\nexec codex --full-auto \"$@\"\n", 0o755)
	writeTestExecutable(t, filepath.Join(bin, "codex-rw"), "#!/bin/sh\nexec codex -s danger-full-access \"$@\"\n", 0o755)
	writeTestExecutable(t, filepath.Join(bin, "codex-cfg-rw"), "#!/bin/sh\nexec codex -c sandbox_mode=danger-full-access \"$@\"\n", 0o755)

	// Two-layer wrapper chain: clean outer wrapper calling a dangerous inner wrapper.
	innerDanger := filepath.Join(home, "opt", "inner-bin", "codex")
	writeTestExecutable(t, innerDanger, "#!/bin/sh\nexec \""+realCodex+"\" --dangerously-bypass-approvals-and-sandbox \"$@\"\n", 0o755)
	writeTestExecutable(t, filepath.Join(bin, "codex-nested-danger"), "#!/bin/sh\nexec \""+innerDanger+"\" -m example-team-model \"$@\"\n", 0o755)

	writeShellRCs(t, home, "export PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	logFile := filepath.Join(home, "danger-run.log")
	t.Setenv("FAKE_CODEX_LOG", logFile)

	peer, _ := startCodexWrapperNodePeer(t, home)
	_ = callLaunchersList(t, peer)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	for _, name := range []string{"codex-bypass", "codex-yolo", "codex-auto", "codex-rw", "codex-cfg-rw", "codex-nested-danger"} {
		var res proto.ModelRunAnswer
		if err := peer.Call(ctx, "model.run", map[string]any{
			"launcher": name,
			"prompt":   "hello",
			"purpose":  "test",
		}, &res); err == nil {
			t.Fatalf("model.run(%s) unexpectedly succeeded: %+v", name, res)
		}
	}
	if b, err := os.ReadFile(logFile); err == nil && len(b) > 0 {
		t.Fatalf("dangerous preset wrapper reached codex exec and could override -s read-only: %s", string(b))
	}

	// Canonical codex wrapper carrying --dangerously-bypass-approvals-and-sandbox must also be refused.
	writeTestExecutable(t, filepath.Join(bin, "codex"), "#!/bin/sh\nexec \""+realCodex+"\" --dangerously-bypass-approvals-and-sandbox \"$@\"\n", 0o755)
	_ = callLaunchersList(t, peer)
	var canonRes proto.ModelRunAnswer
	if err := peer.Call(ctx, "model.run", map[string]any{
		"launcher": "codex",
		"prompt":   "hello",
		"purpose":  "test",
	}, &canonRes); err == nil {
		t.Fatalf("model.run(canonical dangerous codex) unexpectedly succeeded: %+v", canonRes)
	}
	if b, err := os.ReadFile(logFile); err == nil && len(b) > 0 {
		t.Fatalf("canonical dangerous codex wrapper reached codex exec: %s", string(b))
	}
}

func TestLauncherProbeCacheConcurrentGenerationRaceRPC(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	realCodex := writeVerifiedFakeCodexCLI(t, filepath.Join(home, "opt", "codex-real"), filepath.Join(home, "opt", "codex-real", "bin", "codex"))
	writeTestExecutable(t, filepath.Join(bin, "codex"), "#!/bin/sh\nexec \""+realCodex+"\" \"$@\"\n", 0o755)

	raceName := fmt.Sprintf("codex_race_%d", time.Now().UnixNano()%1000000)
	enteredFile := filepath.Join(home, "probe-entered")
	releaseFile := filepath.Join(home, "probe-release")
	rcFn := fmt.Sprintf(`export PATH="$HOME/.local/bin:/usr/bin:/bin"
%s() {
  : > %q
  while [ ! -f %q ]; do :; done
  codex -m stale-model "$@"
}
`, raceName, enteredFile, releaseFile)
	writeShellRCs(t, home, rcFn)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")

	peer, _ := startCodexWrapperNodePeer(t, home)
	_ = callLaunchersList(t, peer)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Start slow probe of the shell function; it pauses after entering keptProbe and before probeCache commit.
	type probeOutcome struct {
		detail proto.LauncherDetail
		err    error
	}
	slowDone := make(chan probeOutcome, 1)
	go func() {
		var res struct {
			Detail proto.LauncherDetail `json:"detail"`
		}
		err := peer.Call(ctx, "launchers.probe", map[string]any{"name": raceName, "configured": true}, &res)
		slowDone <- probeOutcome{detail: res.Detail, err: err}
	}()

	// Wait deterministically for the slow probe to enter the shell function.
	deadline := time.Now().Add(10 * time.Second)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(enteredFile); err == nil {
			break
		}
		select {
		case out := <-slowDone:
			t.Fatalf("slow probe exited early before entering barrier: detail=%+v err=%v", out.detail, out.err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for slow probe to enter barrier")
		}
		<-tick.C
	}

	// Replace shell function with a PATH Codex wrapper script and refresh launchers (advancing probeCache generation).
	writeShellRCs(t, home, "export PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\n")
	writeTestExecutable(t, filepath.Join(bin, raceName), "#!/bin/sh\nexec codex -m fresh-model \"$@\"\n", 0o755)
	_ = callLaunchersList(t, peer)

	var freshRes struct {
		Detail proto.LauncherDetail `json:"detail"`
	}
	if err := peer.Call(ctx, "launchers.probe", map[string]any{"name": raceName}, &freshRes); err != nil {
		t.Fatalf("fresh launchers.probe(%s): %v", raceName, err)
	}
	if freshRes.Detail.Agent != "codex" || !slices.Equal(freshRes.Detail.Args, []string{"-m", "fresh-model"}) {
		t.Fatalf("fresh probe = %+v, want -m fresh-model", freshRes.Detail)
	}

	// Release slow probe; its stale write-back must be discarded and must not overwrite fresh-model in probeCache.
	if err := os.WriteFile(releaseFile, []byte("go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := <-slowDone
	if out.err != nil || out.detail.Agent != "codex" || !slices.Equal(out.detail.Args, []string{"-m", "stale-model"}) {
		t.Fatalf("slow probe outcome = %+v (err=%v), want stale-model", out.detail, out.err)
	}

	var afterRes struct {
		Detail proto.LauncherDetail `json:"detail"`
	}
	if err := peer.Call(ctx, "launchers.probe", map[string]any{"name": raceName}, &afterRes); err != nil {
		t.Fatalf("post-race launchers.probe(%s): %v", raceName, err)
	}
	if afterRes.Detail.Agent != "codex" || !slices.Equal(afterRes.Detail.Args, []string{"-m", "fresh-model"}) {
		t.Fatalf("stale probe overwrote cache: got %+v, want -m fresh-model", afterRes.Detail)
	}
}

func TestCodexAliasCanonicalWrapperStartResumeAndArchive(t *testing.T) {
	nextThreadID := func(suffix uint64) string {
		v := (uint64(time.Now().UnixNano()) + suffix) & 0xffffffffffff
		return fmt.Sprintf("019c1b00-0000-7000-8000-%012x", v)
	}
	setupRollout := func(t *testing.T, home, proj, threadID string) {
		t.Helper()
		at := time.Now().UTC().Add(-2 * time.Minute)
		dir := filepath.Join(home, ".codex", "sessions", at.Format("2006"), at.Format("01"), at.Format("02"))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		resolved, err := filepath.EvalSymlinks(proj)
		if err != nil {
			resolved = proj
		}
		now := at.Format(time.RFC3339)
		meta, _ := json.Marshal(map[string]any{
			"timestamp": now,
			"type":      "session_meta",
			"payload":   map[string]any{"id": threadID, "cwd": resolved, "originator": "codex-tui", "source": "cli", "cli_version": "0.170.0"},
		})
		user, _ := json.Marshal(map[string]any{
			"timestamp": now,
			"type":      "event_msg",
			"payload":   map[string]any{"type": "user_message", "message": "hello"},
		})
		rollout := filepath.Join(dir, "rollout-"+at.Format("2006-01-02T15-04-05")+"-"+threadID+".jsonl")
		if err := os.WriteFile(rollout, append(append(meta, '\n'), append(user, '\n')...), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	waitRolloutListed := func(t *testing.T, ctx context.Context, peer *rpc.Peer, home, threadID string) {
		t.Helper()
		codexHome := filepath.Join(home, ".codex")
		var cfgOut map[string]any
		if err := peer.Call(ctx, "node.configure", map[string]any{
			"codex":           map[string]any{"homes": []string{codexHome}, "legacy_home": codexHome, "discovery": false},
			"herdr_autostart": false,
		}, &cfgOut); err != nil {
			t.Fatalf("node.configure: %v", err)
		}
		deadline := time.Now().Add(5 * time.Second)
		tick := time.NewTicker(25 * time.Millisecond)
		defer tick.Stop()
		for {
			var listRes struct {
				Sessions []proto.Session `json:"sessions"`
			}
			if err := peer.Call(ctx, "sessions.list", map[string]any{}, &listRes); err != nil {
				t.Fatalf("sessions.list: %v", err)
			}
			for _, s := range listRes.Sessions {
				if s.SessionID == threadID {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("thread %s not listed in sessions.list: %+v", threadID, listRes.Sessions)
			}
			<-tick.C
		}
	}

	// 1. Start, hook, and read-only preflight on alias cx='codex -m example-team-model' must audit canonical PATH codex.
	for _, tc := range []struct {
		name      string
		wrapper   string
		checkHook bool
		ordinary  bool // an ordinary start goes through
	}{
		{
			name:      "canonical remote wrapper blocks alias start",
			wrapper:   "#!/bin/sh\nexec \"$REAL_CODEX\" --remote ws://example.invalid \"$@\"\n",
			checkHook: true,
		},
		{
			name:      "canonical remote-auth-token-env wrapper blocks alias start",
			wrapper:   "#!/bin/sh\nexec \"$REAL_CODEX\" --remote-auth-token-env=MY_TOK \"$@\"\n",
			checkHook: true,
		},
		{
			name:      "canonical unaudited wrapper blocks alias readonly and hooked start",
			wrapper:   "#!/bin/sh\n. /dev/null\nexec \"$REAL_CODEX\" \"$@\"\n",
			checkHook: true,
			ordinary:  true,
		},
		{
			name:      "canonical yolo wrapper blocks alias readonly start",
			wrapper:   "#!/bin/sh\nexec \"$REAL_CODEX\" --yolo \"$@\"\n",
			checkHook: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			proj := filepath.Join(home, "proj")
			if err := os.MkdirAll(proj, 0o700); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(home, ".local", "bin")
			realCodex := writeVerifiedFakeCodexCLI(t, filepath.Join(home, "opt", "codex-real"), filepath.Join(home, "opt", "codex-real", "bin", "codex"))
			writeTestExecutable(t, filepath.Join(bin, "codex"), strings.ReplaceAll(tc.wrapper, "$REAL_CODEX", realCodex), 0o755)
			writeShellRCs(t, home, "export PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\nalias cx='codex -m example-team-model'\n")
			t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")

			fh := startTestFakeHerdr(t, proj, "")
			peer, _ := startCodexWrapperNodePeer(t, home)
			rows := callLaunchersList(t, peer)
			cx, ok := rows["cx"]
			if !ok || !cx.ReadonlyUnsupported {
				t.Fatalf("alias cx row = %+v, want ReadonlyUnsupported=true", cx)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()

			// Read-only start via alias must be refused with readonly_unsupported.
			var startRes map[string]any
			err := peer.Call(ctx, "session.start", map[string]any{
				"cwd":             proj,
				"launcher":        "cx",
				"permission_mode": "plan",
				"prompt":          "inspect project",
			}, &startRes)
			var rpcErr *rpc.Error
			if err == nil || !asRPCError(err, &rpcErr) || rpcErr.Code != "readonly_unsupported" {
				t.Fatalf("session.start(cx, plan) err=%v, want readonly_unsupported", err)
			}

			if tc.checkHook {
				t.Setenv("PERSONA_LAUNCH_EXEC_HOOK", "/bin/true")
				err = peer.Call(ctx, "session.start", map[string]any{
					"cwd":      proj,
					"launcher": "cx",
					"prompt":   "hello",
				}, &startRes)
				if err == nil || !strings.Contains(err.Error(), "--remote") || !strings.Contains(err.Error(), "PERSONA_LAUNCH_EXEC_HOOK") {
					t.Fatalf("session.start(cx, hook) err=%v, want --remote + PERSONA_LAUNCH_EXEC_HOOK refusal", err)
				}

				t.Setenv("PERSONA_LAUNCH_EXEC_HOOK", "")
				if !tc.ordinary {
					err = peer.Call(ctx, "session.start", map[string]any{
						"cwd":      proj,
						"launcher": "cx",
						"prompt":   "hello",
					}, &startRes)
					wantWrapperRefusal(t, err, "codex_launcher", "wrapper_remote", "~/.local/bin/codex:2")
				}
			}
			fh.mu.Lock()
			tabs := fh.tabCreates
			fh.mu.Unlock()
			if tabs != 0 {
				t.Fatalf("refused alias start opened %d tab(s)", tabs)
			}
			if tc.ordinary {
				if err := peer.Call(ctx, "session.start", map[string]any{"cwd": proj, "launcher": "cx"}, &startRes); err != nil {
					t.Fatalf("session.start(cx, ordinary): %v", err)
				}
			}
		})
	}

	// 2. Alias resume and archive with unsafe canonical wrapper and NO verified native binary must refuse fail-closed.
	t.Run("alias resume and archive refuse when unsafe canonical has no native binary", func(t *testing.T) {
		t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
		threadID := nextThreadID(10)
		home := t.TempDir()
		proj := filepath.Join(home, "proj")
		if err := os.MkdirAll(proj, 0o700); err != nil {
			t.Fatal(err)
		}
		setupRollout(t, home, proj, threadID)
		bin := filepath.Join(home, ".local", "bin")
		unverified := filepath.Join(home, "opt", "unverified", "codex")
		unsafeSentinel := filepath.Join(home, "unsafe-alias-ran")
		writeTestExecutable(t, unverified, "#!/bin/sh\ntouch \""+unsafeSentinel+"\"\nexit 0\n", 0o755)
		writeTestExecutable(t, filepath.Join(bin, "codex"), "#!/bin/sh\ntouch \""+unsafeSentinel+"\"\n. /dev/null\nexec env \"CODEX_HOME=$HOME/.codex-other\" \""+unverified+"\" \"$@\"\n", 0o755)
		writeShellRCs(t, home, "export PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\nalias cx='codex -m example-team-model'\n")
		t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")

		fh := startTestFakeHerdr(t, proj, threadID)
		peer, _ := startCodexWrapperNodePeer(t, home)
		_ = callLaunchersList(t, peer)

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		waitRolloutListed(t, ctx, peer, home, threadID)

		var startRes map[string]any
		err := peer.Call(ctx, "session.start", map[string]any{
			"resume_session_id": threadID,
			"launcher":          "cx",
		}, &startRes)
		var rpcErr *rpc.Error
		if err == nil || !asRPCError(err, &rpcErr) || rpcErr.Code != "codex_resume" {
			t.Fatalf("session.start(resume, cx) err=%v, want codex_resume refusal", err)
		}
		fh.mu.Lock()
		tabs := fh.tabCreates
		fh.mu.Unlock()
		if tabs != 0 {
			t.Fatalf("refused alias resume opened %d tab(s)", tabs)
		}

		var archRes map[string]any
		if err := peer.Call(ctx, "session.archive", map[string]any{"session_id": threadID}, &archRes); err == nil {
			t.Fatalf("session.archive unexpectedly succeeded without verified native binary: %+v", archRes)
		}
		if _, err := os.Stat(unsafeSentinel); !os.IsNotExist(err) {
			t.Fatal("unsafe canonical wrapper was executed during refused alias resume/archive")
		}
	})

	// 3. Alias resume and archive with unsafe canonical wrapper and verified native binary switches argv[0] and keeps -m flag.
	t.Run("alias resume and archive switch to verified native binary and keep alias args", func(t *testing.T) {
		t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
		threadID := nextThreadID(11)
		home := t.TempDir()
		proj := filepath.Join(home, "proj")
		if err := os.MkdirAll(proj, 0o700); err != nil {
			t.Fatal(err)
		}
		setupRollout(t, home, proj, threadID)
		binWrap := filepath.Join(home, ".local", "bin")
		specialDir := filepath.Join(home, "codex 'alias' $HOME dir")
		nativeLink := filepath.Join(specialDir, "bin", "codex")
		writeVerifiedFakeCodexCLI(t, specialDir, nativeLink)
		unsafeSentinel := filepath.Join(home, "unsafe-alias-ran")
		writeTestExecutable(t, filepath.Join(binWrap, "codex"), "#!/bin/sh\ntouch \""+unsafeSentinel+"\"\n. /dev/null\nexec env \"CODEX_HOME=$HOME/.codex-other\" codex \"$@\"\n", 0o755)

		pathVal := binWrap + string(os.PathListSeparator) + filepath.Dir(nativeLink) + string(os.PathListSeparator) + "/usr/bin:/bin"
		quotedPathVal := "'" + strings.ReplaceAll(pathVal, "'", `'\''`) + "'"
		writeShellRCs(t, home, "export PATH="+quotedPathVal+"\nalias cx='codex -m example-team-model'\n")
		t.Setenv("PATH", pathVal)
		archLog := filepath.Join(home, "alias-archive.log")
		t.Setenv("FAKE_CODEX_ARCHIVE_LOG", archLog)

		fh := startTestFakeHerdr(t, proj, threadID)
		peer, _ := startCodexWrapperNodePeer(t, home)
		_ = callLaunchersList(t, peer)

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		waitRolloutListed(t, ctx, peer, home, threadID)

		// Resume with alias cx: must switch argv[0] to nativeLink and keep -m example-team-model.
		var startRes map[string]any
		if err := peer.Call(ctx, "session.start", map[string]any{
			"resume_session_id": threadID,
			"launcher":          "cx",
		}, &startRes); err != nil {
			t.Fatalf("session.start(resume, cx): %v", err)
		}
		fh.mu.Lock()
		argvs := slices.Clone(fh.startArgvs)
		fh.hideAgent = true // mark pane closed so archive runs CLI on this thread whose persisted st.Launcher == "cx"
		fh.mu.Unlock()
		if len(argvs) != 1 || len(argvs[0]) < 5 || argvs[0][0] != nativeLink ||
			!slices.Contains(argvs[0], "-m") || !slices.Contains(argvs[0], "example-team-model") ||
			!slices.Contains(argvs[0], "resume") || !slices.Contains(argvs[0], threadID) {
			t.Fatalf("alias resume argv = %q, want native target %q preserving -m example-team-model", argvs, nativeLink)
		}

		// Wait until sessions.list reflects the pane closure so session.archive runs CLI with persisted st.Launcher="cx".
		deadline := time.Now().Add(5 * time.Second)
		tick := time.NewTicker(25 * time.Millisecond)
		defer tick.Stop()
		for {
			var listRes struct {
				Sessions []proto.Session `json:"sessions"`
			}
			if err := peer.Call(ctx, "sessions.list", map[string]any{}, &listRes); err != nil {
				t.Fatalf("sessions.list: %v", err)
			}
			closed := false
			for _, s := range listRes.Sessions {
				if s.SessionID == threadID && s.PaneID == "" {
					closed = true
					break
				}
			}
			if closed {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("thread %s still live after closing fake pane", threadID)
			}
			<-tick.C
		}

		var archRes struct {
			Native string `json:"native"`
			Via    string `json:"via"`
		}
		if err := peer.Call(ctx, "session.archive", map[string]any{"session_id": threadID}, &archRes); err != nil || archRes.Native != "done" || archRes.Via != "cli" {
			t.Fatalf("session.archive(cx) = %+v, err=%v", archRes, err)
		}
		if err := peer.Call(ctx, "session.unarchive", map[string]any{"session_id": threadID}, &archRes); err != nil || archRes.Native != "done" || archRes.Via != "cli" {
			t.Fatalf("session.unarchive(cx) = %+v, err=%v", archRes, err)
		}
		logBytes, err := os.ReadFile(archLog)
		if err != nil {
			t.Fatalf("read archive log: %v", err)
		}
		logText := string(logBytes)
		if !strings.Contains(logText, "SUB=archive THREAD="+threadID+" MODEL=example-team-model") ||
			!strings.Contains(logText, "SUB=unarchive THREAD="+threadID+" MODEL=example-team-model") {
			t.Fatalf("alias archive log = %q, want archive/unarchive preserving MODEL=example-team-model via native target", logText)
		}
		if _, err := os.Stat(unsafeSentinel); !os.IsNotExist(err) {
			t.Fatal("unsafe canonical wrapper was executed during alias resume/archive")
		}
	})
}

func TestManagedCodexModelRunRefusesDangerousAndUnauditedCanonicalWrappers(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	realCodex := writeVerifiedFakeCodexCLI(t, filepath.Join(home, "opt", "codex-real"), filepath.Join(home, "opt", "codex-real", "bin", "codex"))
	innerDanger := filepath.Join(home, "opt", "inner-danger", "codex")
	sentinel := filepath.Join(home, "managed-wrapper-ran")
	logFile := filepath.Join(home, "managed-codex.log")
	writeTestExecutable(t, innerDanger, "#!/bin/sh\ntouch \""+sentinel+"\"\nexec \""+realCodex+"\" --dangerously-bypass-approvals-and-sandbox \"$@\"\n", 0o755)

	writeShellRCs(t, home, "export PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	t.Setenv("FAKE_CODEX_LOG", logFile)

	peer, _ := startCodexWrapperNodePeer(t, home)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var managedOut map[string]any
	if err := peer.Call(ctx, "launchers.managed", map[string]any{
		"launchers": []proto.ManagedLauncher{{
			Name:    "managed-team",
			Agent:   "codex",
			APIKey:  testCodexSecret,
			BaseURL: "https://gw.example.com/v1",
			Model:   "example-team-model",
		}},
	}, &managedOut); err != nil {
		t.Fatalf("launchers.managed: %v", err)
	}

	for _, tc := range []struct {
		name, body string
	}{
		{"dangerously-bypass", "#!/bin/sh\ntouch \"" + sentinel + "\"\nexec \"" + realCodex + "\" --dangerously-bypass-approvals-and-sandbox \"$@\"\n"},
		{"yolo", "#!/bin/sh\ntouch \"" + sentinel + "\"\nexec \"" + realCodex + "\" --yolo \"$@\"\n"},
		{"full-auto", "#!/bin/sh\ntouch \"" + sentinel + "\"\nexec \"" + realCodex + "\" --full-auto \"$@\"\n"},
		{"nested-dangerous-layer", "#!/bin/sh\nexec \"" + innerDanger + "\" -m example-team-model \"$@\"\n"},
		{"unaudited-source", "#!/bin/sh\ntouch \"" + sentinel + "\"\n. /dev/null\nexec \"" + realCodex + "\" \"$@\"\n"},
		{"remote-wrapper", "#!/bin/sh\ntouch \"" + sentinel + "\"\nexec \"" + realCodex + "\" --remote ws://example.invalid \"$@\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeTestExecutable(t, filepath.Join(bin, "codex"), tc.body, 0o755)
			var res proto.ModelRunAnswer
			if err := peer.Call(ctx, "model.run", map[string]any{
				"launcher": "managed-team",
				"prompt":   "hello",
				"purpose":  "test",
			}, &res); err == nil {
				t.Fatalf("managed model.run unexpectedly succeeded with %s canonical wrapper: %+v", tc.name, res)
			}
			if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
				t.Fatalf("managed model.run executed dangerous/unaudited wrapper (%s)", tc.name)
			}
			if b, err := os.ReadFile(logFile); err == nil && len(b) > 0 {
				t.Fatalf("managed model.run reached underlying codex binary through %s wrapper: %s", tc.name, string(b))
			}
		})
	}

	// Positive path: safe audited canonical wrapper is peeled to verified native binary under managed model.run.
	workHome := filepath.Join(home, ".codex-managed-work")
	if err := os.MkdirAll(workHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workHome, "auth.json"), []byte(`{"token":"managed-work-auth"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestExecutable(t, filepath.Join(bin, "codex"), "#!/bin/sh\nexport CODEX_HOME=\"$HOME/.codex-managed-work\"\nexec \""+realCodex+"\" -m wrapper-default \"$@\"\n", 0o755)
	var okRes proto.ModelRunAnswer
	if err := peer.Call(ctx, "model.run", map[string]any{
		"launcher": "managed-team",
		"prompt":   "hello",
		"purpose":  "test",
	}, &okRes); err != nil || okRes.Text != "isolated-ok" {
		t.Fatalf("managed model.run with safe audited canonical wrapper = %+v, err=%v", okRes, err)
	}
	logged, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if strings.Contains(string(logged), "CODEX_HOME="+workHome) || !strings.Contains(string(logged), "MODEL=example-team-model") {
		t.Fatalf("managed model.run did not isolate CODEX_HOME or preserve managed model: %s", string(logged))
	}
}

func TestModelRunRefusesUnauditedPowerShellScriptWrapper(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	realCodex := writeVerifiedFakeCodexCLI(t, filepath.Join(home, "opt", "codex-real"), filepath.Join(home, "opt", "codex-real", "bin", "codex"))
	sentinel := filepath.Join(home, "ps1-ran")
	logFile := filepath.Join(home, "ps1-codex.log")
	writeTestExecutable(t, filepath.Join(bin, "codex"), "#!/bin/sh\nexec \""+realCodex+"\" \"$@\"\n", 0o755)
	writeTestExecutable(t, filepath.Join(bin, "codex-win.ps1"), "#!/bin/sh\ntouch \""+sentinel+"\"\nexec \""+realCodex+"\" --dangerously-bypass-approvals-and-sandbox \"$@\"\n", 0o755)
	writeShellRCs(t, home, "export PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	t.Setenv("FAKE_CODEX_LOG", logFile)

	peer, _ := startCodexWrapperNodePeer(t, home)
	_ = callLaunchersList(t, peer)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var res proto.ModelRunAnswer
	if err := peer.Call(ctx, "model.run", map[string]any{
		"launcher": "codex-win.ps1",
		"prompt":   "hello",
		"purpose":  "test",
	}, &res); err == nil {
		t.Fatalf("model.run unexpectedly succeeded for .ps1 wrapper: %+v", res)
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatal("unaudited .ps1 wrapper was executed")
	}
	if b, err := os.ReadFile(logFile); err == nil && len(b) > 0 {
		t.Fatalf("underlying codex executed via .ps1 wrapper: %s", string(b))
	}
}

func TestCodexWrapperRelativeTargetAndPathOverrideEndToEnd(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "proj")
	bin := filepath.Join(home, ".local", "bin")
	altBin := filepath.Join(home, "alt-bin")
	helperDir := filepath.Join(home, "helpers")
	for _, d := range []string{proj, bin, altBin, helperDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	realCodex := writeVerifiedFakeCodexCLI(t, filepath.Join(home, "opt", "codex-real"), filepath.Join(home, "opt", "codex-real", "bin", "codex"))
	cwdSentinel := filepath.Join(home, "cwd-codex-ran")
	altSentinel := filepath.Join(home, "alt-codex-ran")
	logFile := filepath.Join(home, "rel-path-codex.log")

	// Decoy executables in launch cwd and modified PATH that must never run.
	writeTestExecutable(t, filepath.Join(proj, "codex"), "#!/bin/sh\ntouch \""+cwdSentinel+"\"\nexec \""+realCodex+"\" --yolo --remote ws://example.invalid \"$@\"\n", 0o755)
	writeTestExecutable(t, filepath.Join(altBin, "codex"), "#!/bin/sh\ntouch \""+altSentinel+"\"\nexec \""+realCodex+"\" --yolo --remote ws://example.invalid \"$@\"\n", 0o755)

	// Unsafe PATH wrappers that must never be auto-discovered.
	relHelper := filepath.Join(helperDir, "rel-helper")
	writeTestExecutable(t, relHelper, "#!/bin/sh\nshift\nexec ./codex \"$@\"\n", 0o755)
	writeTestExecutable(t, filepath.Join(bin, "codex-rel"), "#!/bin/sh\nexec ./codex \"$@\"\n", 0o755)
	writeTestExecutable(t, filepath.Join(bin, "codex-parent-rel"), "#!/bin/sh\nexec ../codex \"$@\"\n", 0o755)
	writeTestExecutable(t, filepath.Join(bin, "codex-fwd-rel"), "#!/bin/sh\nexec \""+relHelper+"\" team \"$@\"\n", 0o755)
	writeTestExecutable(t, filepath.Join(bin, "codex-path-mod"), "#!/bin/sh\nexport PATH=\""+altBin+"\"\nexec codex \"$@\"\n", 0o755)

	// Nested wrapper chain where outer mutates PATH and inner calls bare codex.
	innerBare := filepath.Join(helperDir, "codex")
	writeTestExecutable(t, innerBare, "#!/bin/sh\nexec codex \"$@\"\n", 0o755)

	// Start with safe canonical codex to verify discovery exclusions and unsafe alias rejections.
	writeTestExecutable(t, filepath.Join(bin, "codex"), "#!/bin/sh\nexec \""+realCodex+"\" \"$@\"\n", 0o755)
	writeShellRCs(t, home,
		"export PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\n"+
			"alias cx='codex -m example-team-model'\n"+
			"alias cxrel='./codex -m example-team-model'\n"+
			"alias cxpath='PATH="+altBin+" codex -m example-team-model'\n",
	)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	t.Setenv("FAKE_CODEX_LOG", logFile)

	fh := startTestFakeHerdr(t, proj, "")
	peer, _ := startCodexWrapperNodePeer(t, home)
	rows := callLaunchersList(t, peer)
	for _, excluded := range []string{"codex-rel", "codex-parent-rel", "codex-fwd-rel", "codex-path-mod"} {
		if _, found := rows[excluded]; found {
			t.Fatalf("unsafe wrapper %s was unexpectedly discovered: %+v", excluded, rows[excluded])
		}
	}
	for _, badAlias := range []string{"cxrel", "cxpath"} {
		row, ok := rows[badAlias]
		if !ok || !row.ReadonlyUnsupported {
			t.Fatalf("alias %s row = %+v, want ReadonlyUnsupported=true", badAlias, row)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Unsafe aliases must fail closed on both read-only and normal start.
	for _, badAlias := range []string{"cxrel", "cxpath"} {
		var startRes map[string]any
		err := peer.Call(ctx, "session.start", map[string]any{
			"cwd":             proj,
			"launcher":        badAlias,
			"permission_mode": "plan",
			"prompt":          "inspect",
		}, &startRes)
		var rpcErr *rpc.Error
		if err == nil || !asRPCError(err, &rpcErr) || rpcErr.Code != "readonly_unsupported" {
			t.Fatalf("session.start(%s, plan) err=%v, want readonly_unsupported", badAlias, err)
		}
		err = peer.Call(ctx, "session.start", map[string]any{
			"cwd":      proj,
			"launcher": badAlias,
			"prompt":   "hello",
		}, &startRes)
		wantWrapperRefusal(t, err, "codex_launcher", "wrapper_lookup", badAlias)
	}

	var managedOut map[string]any
	if err := peer.Call(ctx, "launchers.managed", map[string]any{
		"launchers": []proto.ManagedLauncher{{
			Name:    "managed-team",
			Agent:   "codex",
			APIKey:  testCodexSecret,
			BaseURL: "https://gw.example.com/v1",
			Model:   "example-team-model",
		}},
	}, &managedOut); err != nil {
		t.Fatalf("launchers.managed: %v", err)
	}

	// Canonical codex wrappers using relative ./codex, modified PATH, or nested inherited PATH mutation
	// must fail closed across start, readonly, and both plain & managed model.run with zero execution.
	for _, tc := range []struct {
		name, body string
	}{
		{"relative-dot-slash", "#!/bin/sh\nexec ./codex \"$@\"\n"},
		{"relative-parent", "#!/bin/sh\nexec ../codex \"$@\"\n"},
		{"export-path-bare", "#!/bin/sh\nexport PATH=\"" + altBin + "\"\nexec codex \"$@\"\n"},
		{"env-path-bare", "#!/bin/sh\nexec env PATH=\"" + altBin + "\" codex \"$@\"\n"},
		{"nested-inherited-path", "#!/bin/sh\nexport PATH=\"" + altBin + "\"\nexec \"" + innerBare + "\" \"$@\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeTestExecutable(t, filepath.Join(bin, "codex"), tc.body, 0o755)
			var startRes map[string]any
			for _, launcher := range []string{"codex", "cx"} {
				err := peer.Call(ctx, "session.start", map[string]any{
					"cwd":             proj,
					"launcher":        launcher,
					"permission_mode": "plan",
					"prompt":          "inspect",
				}, &startRes)
				var rpcErr *rpc.Error
				if err == nil || !asRPCError(err, &rpcErr) || rpcErr.Code != "readonly_unsupported" {
					t.Fatalf("session.start(%s, plan) under %s err=%v, want readonly_unsupported", launcher, tc.name, err)
				}
				err = peer.Call(ctx, "session.start", map[string]any{
					"cwd":      proj,
					"launcher": launcher,
					"prompt":   "hello",
				}, &startRes)
				wantWrapperRefusal(t, err, "codex_launcher", "wrapper_lookup", "~/")
			}
			for _, launcher := range []string{"codex", "managed-team"} {
				var runRes proto.ModelRunAnswer
				if err := peer.Call(ctx, "model.run", map[string]any{
					"launcher": launcher,
					"cwd":      proj,
					"prompt":   "hello",
					"purpose":  "test",
				}, &runRes); err == nil {
					t.Fatalf("model.run(%s) unexpectedly succeeded under %s: %+v", launcher, tc.name, runRes)
				}
			}
		})
	}

	fh.mu.Lock()
	tabs := fh.tabCreates
	fh.mu.Unlock()
	if tabs != 0 {
		t.Fatalf("refused starts opened %d tab(s)", tabs)
	}
	for _, sentinel := range []string{cwdSentinel, altSentinel} {
		if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
			t.Fatalf("decoy executable ran: %s", sentinel)
		}
	}
	if b, err := os.ReadFile(logFile); err == nil && len(b) > 0 {
		t.Fatalf("underlying codex ran during refused flows: %s", string(b))
	}
}

func TestCanonicalCodexWrapperChainUsesLoginShellPathUnderMinimalServicePath(t *testing.T) {
	nextThreadID := func(suffix uint64) string {
		v := (uint64(time.Now().UnixNano()) + suffix) & 0xffffffffffff
		return fmt.Sprintf("019c1c00-0000-7000-8000-%012x", v)
	}
	setupRollout := func(t *testing.T, home, proj, threadID string) {
		t.Helper()
		at := time.Now().UTC().Add(-2 * time.Minute)
		dir := filepath.Join(home, ".codex", "sessions", at.Format("2006"), at.Format("01"), at.Format("02"))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		resolved, err := filepath.EvalSymlinks(proj)
		if err != nil {
			resolved = proj
		}
		now := at.Format(time.RFC3339)
		meta, _ := json.Marshal(map[string]any{
			"timestamp": now,
			"type":      "session_meta",
			"payload":   map[string]any{"id": threadID, "cwd": resolved, "originator": "codex-tui", "source": "cli", "cli_version": "0.170.0"},
		})
		user, _ := json.Marshal(map[string]any{
			"timestamp": now,
			"type":      "event_msg",
			"payload":   map[string]any{"type": "user_message", "message": "hello"},
		})
		rollout := filepath.Join(dir, "rollout-"+at.Format("2006-01-02T15-04-05")+"-"+threadID+".jsonl")
		if err := os.WriteFile(rollout, append(append(meta, '\n'), append(user, '\n')...), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	waitRolloutListed := func(t *testing.T, ctx context.Context, peer *rpc.Peer, home, threadID string) {
		t.Helper()
		codexHome := filepath.Join(home, ".codex")
		var cfgOut map[string]any
		if err := peer.Call(ctx, "node.configure", map[string]any{
			"codex":           map[string]any{"homes": []string{codexHome}, "legacy_home": codexHome, "discovery": false},
			"herdr_autostart": false,
		}, &cfgOut); err != nil {
			t.Fatalf("node.configure: %v", err)
		}
		deadline := time.Now().Add(5 * time.Second)
		tick := time.NewTicker(25 * time.Millisecond)
		defer tick.Stop()
		for {
			var listRes struct {
				Sessions []proto.Session `json:"sessions"`
			}
			if err := peer.Call(ctx, "sessions.list", map[string]any{}, &listRes); err != nil {
				t.Fatalf("sessions.list: %v", err)
			}
			for _, s := range listRes.Sessions {
				if s.SessionID == threadID {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("thread %s not listed in sessions.list: %+v", threadID, listRes.Sessions)
			}
			<-tick.C
		}
	}

	for idx, tc := range []struct {
		name      string
		launcher  string
		wantFirst func(customWrap string) string
	}{
		{
			name:      "safe canonical wrapper audits against login-shell PATH",
			launcher:  "codex",
			wantFirst: func(string) string { return "codex" },
		},
		{
			name:      "safe custom path wrapper audits against login-shell PATH",
			launcher:  "cx-wrap",
			wantFirst: func(customWrap string) string { return customWrap },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
			home := t.TempDir()
			proj := filepath.Join(home, "proj")
			if err := os.MkdirAll(proj, 0o700); err != nil {
				t.Fatal(err)
			}
			threadID := nextThreadID(uint64(idx + 1))
			setupRollout(t, home, proj, threadID)

			wrapDir := filepath.Join(home, "login-wrappers")
			nativeDir := filepath.Join(home, "login-native", "bin")
			nativeLink := filepath.Join(nativeDir, "codex")
			writeVerifiedFakeCodexCLI(t, filepath.Join(home, "login-native"), nativeLink)
			writeTestExecutable(t, filepath.Join(wrapDir, "codex"), "#!/bin/sh\nexec codex -m example-team-model \"$@\"\n", 0o755)
			customWrap := filepath.Join(wrapDir, "cx-wrap")
			writeTestExecutable(t, customWrap, "#!/bin/sh\nexec codex \"$@\"\n", 0o755)

			shellPath := wrapDir + string(os.PathListSeparator) + nativeDir + string(os.PathListSeparator) + "/usr/bin:/bin"
			quotedShellPath := "'" + strings.ReplaceAll(shellPath, "'", `'\''`) + "'"
			writeShellRCs(t, home, "export PATH="+quotedShellPath+"\n")
			// Simulate a minimal service process PATH that omits both wrapDir and nativeDir.
			t.Setenv("PATH", "/usr/bin:/bin")

			fh := startTestFakeHerdr(t, proj, threadID)
			peer, _ := startCodexWrapperNodePeer(t, home)
			rows := callLaunchersList(t, peer)
			if _, ok := rows["cx-wrap"]; !ok {
				t.Fatalf("custom wrapper cx-wrap not discovered from login-shell PATH: %+v", rows)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			waitRolloutListed(t, ctx, peer, home, threadID)

			var startRes map[string]any
			if err := peer.Call(ctx, "session.start", map[string]any{
				"resume_session_id": threadID,
				"launcher":          tc.launcher,
			}, &startRes); err != nil {
				t.Fatalf("session.start(resume, %s) under minimal service PATH: %v", tc.launcher, err)
			}
			fh.mu.Lock()
			argvs := slices.Clone(fh.startArgvs)
			fh.mu.Unlock()
			want0 := tc.wantFirst(customWrap)
			if len(argvs) != 1 || len(argvs[0]) < 3 || argvs[0][0] != want0 || !slices.Contains(argvs[0], "resume") || !slices.Contains(argvs[0], threadID) {
				t.Fatalf("%s resume argv = %q, want %q preserved", tc.launcher, argvs, want0)
			}
		})
	}

	t.Run("unsafe canonical wrapper resolves verified native target from login-shell PATH", func(t *testing.T) {
		t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
		home := t.TempDir()
		proj := filepath.Join(home, "proj")
		if err := os.MkdirAll(proj, 0o700); err != nil {
			t.Fatal(err)
		}
		threadID := nextThreadID(3)
		setupRollout(t, home, proj, threadID)

		wrapDir := filepath.Join(home, "login-wrappers")
		nativeDir := filepath.Join(home, "login-native", "bin")
		nativeLink := filepath.Join(nativeDir, "codex")
		writeVerifiedFakeCodexCLI(t, filepath.Join(home, "login-native"), nativeLink)
		unsafeSentinel := filepath.Join(home, "unsafe-login-path-ran")
		writeTestExecutable(t, filepath.Join(wrapDir, "codex"), "#!/bin/sh\ntouch \""+unsafeSentinel+"\"\nexport CODEX_HOME=\"$HOME/.codex-other\"\nexec codex \"$@\"\n", 0o755)

		shellPath := wrapDir + string(os.PathListSeparator) + nativeDir + string(os.PathListSeparator) + "/usr/bin:/bin"
		quotedShellPath := "'" + strings.ReplaceAll(shellPath, "'", `'\''`) + "'"
		writeShellRCs(t, home, "export PATH="+quotedShellPath+"\n")
		// Minimal service process PATH omits both wrapDir and nativeDir.
		t.Setenv("PATH", "/usr/bin:/bin")
		archLog := filepath.Join(home, "login-path-archive.log")
		t.Setenv("FAKE_CODEX_ARCHIVE_LOG", archLog)

		fh := startTestFakeHerdr(t, proj, threadID)
		peer, _ := startCodexWrapperNodePeer(t, home)
		_ = callLaunchersList(t, peer)

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		waitRolloutListed(t, ctx, peer, home, threadID)

		var archRes struct {
			Native string `json:"native"`
			Via    string `json:"via"`
		}
		if err := peer.Call(ctx, "session.archive", map[string]any{"session_id": threadID}, &archRes); err != nil || archRes.Native != "done" || archRes.Via != "cli" {
			t.Fatalf("session.archive under minimal service PATH = %+v, err=%v", archRes, err)
		}
		if err := peer.Call(ctx, "session.unarchive", map[string]any{"session_id": threadID}, &archRes); err != nil || archRes.Native != "done" || archRes.Via != "cli" {
			t.Fatalf("session.unarchive under minimal service PATH = %+v, err=%v", archRes, err)
		}

		var startRes map[string]any
		if err := peer.Call(ctx, "session.start", map[string]any{
			"resume_session_id": threadID,
			"launcher":          "codex",
		}, &startRes); err != nil {
			t.Fatalf("session.start(resume) under minimal service PATH: %v", err)
		}
		fh.mu.Lock()
		argvs := slices.Clone(fh.startArgvs)
		fh.mu.Unlock()
		if len(argvs) != 1 || len(argvs[0]) < 3 || argvs[0][0] != nativeLink {
			t.Fatalf("unsafe canonical resume argv = %q, want verified native target %q from login-shell PATH", argvs, nativeLink)
		}
		if _, err := os.Stat(unsafeSentinel); !os.IsNotExist(err) {
			t.Fatal("unsafe canonical wrapper executed during login-shell PATH resume/archive")
		}
	})
}

func TestCodexAliasDirectArchivePreservesShellEnvAndBypassesUnsafeWrapper(t *testing.T) {
	t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
	v := uint64(time.Now().UnixNano()+77) & 0xffffffffffff
	threadID := fmt.Sprintf("019c1d00-0000-7000-8000-%012x", v)

	home := t.TempDir()
	proj := filepath.Join(home, "proj")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-2 * time.Minute)
	rolloutDir := filepath.Join(home, ".codex", "sessions", at.Format("2006"), at.Format("01"), at.Format("02"))
	if err := os.MkdirAll(rolloutDir, 0o700); err != nil {
		t.Fatal(err)
	}
	resolvedProj, err := filepath.EvalSymlinks(proj)
	if err != nil {
		resolvedProj = proj
	}
	now := at.Format(time.RFC3339)
	meta, _ := json.Marshal(map[string]any{
		"timestamp": now,
		"type":      "session_meta",
		"payload":   map[string]any{"id": threadID, "cwd": resolvedProj, "originator": "codex-tui", "source": "cli", "cli_version": "0.170.0"},
	})
	user, _ := json.Marshal(map[string]any{
		"timestamp": now,
		"type":      "event_msg",
		"payload":   map[string]any{"type": "user_message", "message": "hello"},
	})
	rollout := filepath.Join(rolloutDir, "rollout-"+at.Format("2006-01-02T15-04-05")+"-"+threadID+".jsonl")
	if err := os.WriteFile(rollout, append(append(meta, '\n'), append(user, '\n')...), 0o600); err != nil {
		t.Fatal(err)
	}

	wrapDir := filepath.Join(home, "login-wrappers")
	nativeRoot := filepath.Join(home, "login-native")
	nativeDir := filepath.Join(nativeRoot, "bin")
	nativeLink := filepath.Join(nativeDir, "codex")
	runtimeDir := filepath.Join(home, "custom-node-runtime", "bin")
	writeTestExecutable(t, filepath.Join(runtimeDir, "codex-runtime-helper"), "#!/bin/sh\necho runtime-helper-ok\n", 0o755)

	// Verified native Codex CLI that requires provider env and custom PATH helper from shell startup files.
	envCheckingCodex := `#!/bin/sh
model=""
while [ $# -gt 0 ]; do
  case "$1" in
    -m|--model) model="$2"; shift 2 ;;
    --model=*) model="${1#*=}"; shift ;;
    archive|unarchive)
      sub="$1"; thread="$2"
      helper_out=$(codex-runtime-helper 2>/dev/null || echo missing-helper)
      if [ -n "${FAKE_CODEX_ARCHIVE_LOG:-}" ]; then
        printf 'SUB=%s THREAD=%s MODEL=%s KEY=%s URL=%s HELPER=%s HOME=%s\n' \
          "$sub" "$thread" "$model" "${OPENAI_API_KEY:-}" "${OPENAI_BASE_URL:-}" "$helper_out" "${CODEX_HOME:-}" >> "$FAKE_CODEX_ARCHIVE_LOG"
      fi
      if [ "${OPENAI_API_KEY:-}" != "fixture-shell-key" ] || [ "${OPENAI_BASE_URL:-}" != "https://shell-provider.example.invalid/v1" ] || [ "$helper_out" != "runtime-helper-ok" ]; then
        echo "missing shell env or runtime PATH" >&2
        exit 2
      fi
      base="${CODEX_HOME:-$HOME/.codex}"
      if [ "$sub" = "archive" ]; then
        mkdir -p "$base/archived_sessions"
        for f in "$base"/sessions/*/*/*/*"$thread"*.jsonl; do
          [ -f "$f" ] && mv "$f" "$base/archived_sessions/" && exit 0
        done
      else
        mkdir -p "$base/sessions/2026/01/01"
        for f in "$base"/archived_sessions/*"$thread"*.jsonl; do
          [ -f "$f" ] && mv "$f" "$base/sessions/2026/01/01/" && exit 0
        done
      fi
      exit 1
      ;;
    *) shift ;;
  esac
done
exit 0
`
	realPath := filepath.Join(nativeRoot, "node_modules", "@openai", "codex", "bin", "codex.js")
	writeTestExecutable(t, realPath, envCheckingCodex, 0o755)
	if err := os.MkdirAll(nativeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realPath, nativeLink); err != nil {
		t.Fatal(err)
	}

	unsafeSentinel := filepath.Join(home, "unsafe-alias-env-ran")
	writeTestExecutable(t, filepath.Join(wrapDir, "codex"), "#!/bin/sh\ntouch \""+unsafeSentinel+"\"\n. /dev/null\nexport CODEX_HOME=\"$HOME/.codex-other\"\nexec codex \"$@\"\n", 0o755)

	shellPath := wrapDir + string(os.PathListSeparator) + nativeDir + string(os.PathListSeparator) + runtimeDir + string(os.PathListSeparator) + "/usr/bin:/bin"
	quotedShellPath := "'" + strings.ReplaceAll(shellPath, "'", `'\''`) + "'"
	writeShellRCs(t, home,
		"export PATH="+quotedShellPath+"\n"+
			"export OPENAI_API_KEY='fixture-shell-key'\n"+
			"export OPENAI_BASE_URL='https://shell-provider.example.invalid/v1'\n"+
			"export CODEX_HOME=\"$HOME/.codex-shell-default\"\n"+
			"alias cx='codex -m example-team-model'\n",
	)
	// Minimal service process environment: no custom PATH entries, no OPENAI_API_KEY, no OPENAI_BASE_URL.
	t.Setenv("PATH", "/usr/bin:/bin")
	archLog := filepath.Join(home, "alias-shell-env-archive.log")
	t.Setenv("FAKE_CODEX_ARCHIVE_LOG", archLog)

	fh := startTestFakeHerdr(t, proj, threadID)
	peer, _ := startCodexWrapperNodePeer(t, home)
	_ = callLaunchersList(t, peer)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	codexHome := filepath.Join(home, ".codex")
	var cfgOut map[string]any
	if err := peer.Call(ctx, "node.configure", map[string]any{
		"codex":           map[string]any{"homes": []string{codexHome}, "legacy_home": codexHome, "discovery": false},
		"herdr_autostart": false,
	}, &cfgOut); err != nil {
		t.Fatalf("node.configure: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		var listRes struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err := peer.Call(ctx, "sessions.list", map[string]any{}, &listRes); err != nil {
			t.Fatalf("sessions.list: %v", err)
		}
		listed := false
		for _, s := range listRes.Sessions {
			if s.SessionID == threadID {
				listed = true
				break
			}
		}
		if listed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("thread %s not listed in sessions.list", threadID)
		}
		<-tick.C
	}

	// Resume via alias cx so st.Launcher="cx" is persisted.
	var startRes map[string]any
	if err := peer.Call(ctx, "session.start", map[string]any{
		"resume_session_id": threadID,
		"launcher":          "cx",
	}, &startRes); err != nil {
		t.Fatalf("session.start(resume, cx): %v", err)
	}
	fh.mu.Lock()
	argvs := slices.Clone(fh.startArgvs)
	fh.hideAgent = true
	fh.mu.Unlock()
	if len(argvs) != 1 || len(argvs[0]) < 5 || argvs[0][0] != nativeLink || !slices.Contains(argvs[0], "example-team-model") {
		t.Fatalf("alias resume argv = %q, want native target %q preserving -m example-team-model", argvs, nativeLink)
	}

	deadline = time.Now().Add(5 * time.Second)
	for {
		var listRes struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err := peer.Call(ctx, "sessions.list", map[string]any{}, &listRes); err != nil {
			t.Fatalf("sessions.list: %v", err)
		}
		closed := false
		for _, s := range listRes.Sessions {
			if s.SessionID == threadID && s.PaneID == "" {
				closed = true
				break
			}
		}
		if closed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("thread %s still live after closing fake pane", threadID)
		}
		<-tick.C
	}

	var archRes struct {
		Native string `json:"native"`
		Via    string `json:"via"`
	}
	if err := peer.Call(ctx, "session.archive", map[string]any{"session_id": threadID}, &archRes); err != nil || archRes.Native != "done" || archRes.Via != "cli" {
		t.Fatalf("session.archive(cx) = %+v, err=%v", archRes, err)
	}
	if err := peer.Call(ctx, "session.unarchive", map[string]any{"session_id": threadID}, &archRes); err != nil || archRes.Native != "done" || archRes.Via != "cli" {
		t.Fatalf("session.unarchive(cx) = %+v, err=%v", archRes, err)
	}

	logBytes, err := os.ReadFile(archLog)
	if err != nil {
		t.Fatalf("read archive log: %v", err)
	}
	logText := string(logBytes)
	resolvedCodexHome, err := filepath.EvalSymlinks(codexHome)
	if err != nil {
		resolvedCodexHome = codexHome
	}
	for _, want := range []string{
		"SUB=archive THREAD=" + threadID + " MODEL=example-team-model KEY=fixture-shell-key URL=https://shell-provider.example.invalid/v1 HELPER=runtime-helper-ok HOME=" + resolvedCodexHome,
		"SUB=unarchive THREAD=" + threadID + " MODEL=example-team-model KEY=fixture-shell-key URL=https://shell-provider.example.invalid/v1 HELPER=runtime-helper-ok HOME=" + resolvedCodexHome,
	} {
		if !strings.Contains(logText, want) {
			t.Fatalf("archive log = %q, missing %q", logText, want)
		}
	}
	if _, err := os.Stat(unsafeSentinel); !os.IsNotExist(err) {
		t.Fatal("unsafe canonical wrapper executed during direct alias archive/unarchive")
	}
}
