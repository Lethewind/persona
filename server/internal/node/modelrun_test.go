package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/agentexec/agy/agygeminidir"
	"github.com/nwverse/persona/server/internal/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/runtimepkg"
	"github.com/pelletier/go-toml/v2"
)

func checkCodexExecArgs(t *testing.T, args []string) {
	t.Helper()
	for _, arg := range args {
		if strings.HasPrefix(arg, "-c") || strings.HasPrefix(arg, "--config") || arg == "--ignore-user-config" {
			t.Errorf("unexpected Codex config argument %q", arg)
		}
	}
}

func runModel(t *testing.T, p proto.ModelRunParams) (any, error) {
	t.Helper()
	home := os.Getenv("HOME")
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), logger: log.New(io.Discard, "", 0)}
	raw, _ := json.Marshal(p)
	return n.modelRun(context.Background(), raw)
}

func runCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// model.run runs claude once, headless, with no tools, MCP servers, hooks or session, the system prompt from a file and
// the conversation on stdin, and answers with its result; a CLI that is not logged in and a run past its time say so
// with their codes, and a word that is no launcher never runs.
func TestModelRunAnswersWithAHeadlessClaude(t *testing.T) {
	out := t.TempDir()
	fakeClaudeHome(t, `printf '%s\n' "$@" > `+shellQuote(filepath.Join(out, "args"))+`
cat > `+shellQuote(filepath.Join(out, "stdin"))+`
pwd > `+shellQuote(filepath.Join(out, "cwd"))+`
while [ $# -gt 0 ]; do
  [ "$1" = --system-prompt-file ] && cat "$2" > `+shellQuote(filepath.Join(out, "system"))+`
  [ "$1" = --settings ] && cat "$2" > `+shellQuote(filepath.Join(out, "settings"))+`
  shift
done
printf '{"type":"result","subtype":"success","is_error":false,"result":"pong","modelUsage":{"m-1":{}},"usage":{"input_tokens":14,"output_tokens":7,"cache_read_input_tokens":95,"cache_creation_input_tokens":83}}\n'
`)
	got, err := runModel(t, proto.ModelRunParams{Launcher: "claude", Model: "m-1", Effort: "high", System: "be brief", Prompt: "ping"})
	usage := aiwire.Usage{InputTokens: 14, OutputTokens: 7, CacheReadInputTokens: 95, CacheCreationInputTokens: 83}
	if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "pong" || a.Model != "m-1" || a.Usage != usage {
		t.Fatalf("answer: %#v %v", got, err)
	}
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(out, name))
		return strings.TrimSpace(string(b))
	}
	args := "\n" + read("args") + "\n"
	for _, want := range []string{"\n-p\n", "\n--no-session-persistence\n", "\n--tools\n\n", "\n--strict-mcp-config\n", "\n--max-turns\n1\n", "\n--model\nm-1\n", "\n--effort\nhigh\n"} {
		if !strings.Contains(args, want) {
			t.Errorf("args lack %q: %q", want, args)
		}
	}
	if read("stdin") != "ping" || read("system") != "be brief" || !strings.Contains(read("settings"), `"disableAllHooks":true`) || !strings.Contains(read("settings"), `"verbose":false`) {
		t.Errorf("stdin %q, system %q, settings %q", read("stdin"), read("system"), read("settings"))
	}
	if cwd := read("cwd"); !strings.Contains(cwd, launcherCheckDir) {
		t.Errorf("ran in %q", cwd)
	} else if _, err := os.Stat(cwd); !os.IsNotExist(err) {
		t.Errorf("its directory was left behind: %v", err)
	}

	fakeClaudeHome(t, `printf '{"type":"result","subtype":"success","is_error":true,"result":"Not logged in · Please run /login"}\n'`)
	if _, err := runModel(t, proto.ModelRunParams{Launcher: "claude", Prompt: "ping"}); runCode(err) != proto.CodeModelRunLoggedOut {
		t.Fatalf("logged out: %v", err)
	}

	fakeClaudeHome(t, "sleep 5\n")
	if _, err := runModel(t, proto.ModelRunParams{Launcher: "claude", Prompt: "ping", TimeoutMS: 300}); runCode(err) != proto.CodeModelRunTimeout {
		t.Fatalf("timeout: %v", err)
	}

	if _, err := runModel(t, proto.ModelRunParams{Launcher: "reboot", Prompt: "ping"}); err == nil || runCode(err) != "" {
		t.Fatalf("not a launcher: %v", err)
	}
}

// model.run executes Codex headlessly with full zero-tool, zero-MCP, zero-hook, and ephemeral isolation flags, parses
// JSONL events and usage, maps logged-out / timeout / bad-model errors, and fails closed on missing isolation flags.
func TestModelRunAnswersWithIsolatedCodex(t *testing.T) {
	out := t.TempDir()
	home := fakeModelRunCLIHome(t, "codex", "codex", `set -eu
printf '%s\n' "$@" > `+shellQuote(filepath.Join(out, "args"))+`
cat > `+shellQuote(filepath.Join(out, "stdin"))+`
pwd > `+shellQuote(filepath.Join(out, "cwd"))+`
printf '%s' "$CODEX_HOME" > `+shellQuote(filepath.Join(out, "home"))+`
test "$OPENAI_API_KEY:$CODEX_API_KEY" = 'fixture-openai:fixture-codex'
cp "$CODEX_HOME/config.toml" "$CODEX_HOME/models.json" "$CODEX_HOME/auth.json" system.md `+shellQuote(out)+`
printf '{"type":"thread.started","thread_id":"t-1"}\n'
printf '{"type":"item.completed","item":{"id":"item_0","type":"error","message":"Ignoring malformed agent role definition"}}\n'
printf '{"type":"turn.started"}\n'
printf '{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"codex-pong"}}\n'
printf '{"type":"turn.completed","usage":{"input_tokens":1000,"cached_input_tokens":400,"cache_write_input_tokens":50,"output_tokens":12}}\n'
`)
	nodeDir := filepath.Join(home, ".persona")
	profile := filepath.Join(home, ".codex")
	for _, dir := range []string{profile, nodeDir} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("OPENAI_API_KEY", "fixture-openai")
	t.Setenv("CODEX_API_KEY", "fixture-codex")
	const original = "[mcp_servers.unwanted]\ncommand = 'never'\n"
	for name, data := range map[string]string{"config.toml": original, "auth.json": `{"fixture":true}`} {
		if err := os.WriteFile(filepath.Join(profile, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := runModel(t, proto.ModelRunParams{
		Launcher: "codex", Model: "gpt-6.1-terra", Effort: "ultra", System: "be brief", Prompt: "ping codex",
	})
	wantUsage := aiwire.Usage{InputTokens: 600, OutputTokens: 12, CacheReadInputTokens: 400, CacheCreationInputTokens: 50}
	if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "codex-pong" || a.Model != "gpt-6.1-terra" || a.Usage != wantUsage {
		t.Fatalf("answer: %#v %v", got, err)
	}
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(out, name))
		return strings.TrimSpace(string(b))
	}
	args := "\n" + read("args") + "\n"
	checkCodexExecArgs(t, strings.Split(read("args"), "\n"))
	for _, want := range []string{
		"\nexec\n",
		"\n--ephemeral\n",
		"\n--ignore-rules\n",
		"\n--skip-git-repo-check\n",
		"\n-s\nread-only\n",
		"\n--json\n",
		"\n--disable\ncurrent_time_reminder\n",
		"\n--disable\nshell_tool\n",
		"\n--disable\nunified_exec\n",
		"\n--disable\napps\n",
		"\n--disable\nplugins\n",
		"\n--disable\nhooks\n",
		"\n--disable\nmulti_agent_v2\n",
		"\n--disable\nmulti_agent\n",
		"\n--disable\nsleep_tool\n",
		"\n--disable\nview_image\n",
		"\n--disable\ngoals\n",
		"\n--disable\ncode_mode_host\n",
		"\n--disable\nbrowser_use\n",
		"\n--disable\ncomputer_use\n",
		"\n--disable\nimage_generation\n",
		"\n--disable\nmemories\n",
		"\n-m\ngpt-6.1-terra\n",
		"\n-\n",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("codex args lack %q: %q", want, args)
		}
	}
	isolated := read("home")
	if filepath.Dir(isolated) != nodeDir || read("auth.json") != `{"fixture":true}` {
		t.Fatal("run did not use a private node-local home with the original login")
	}
	if _, err := os.Stat(isolated); !os.IsNotExist(err) {
		t.Fatalf("Codex home was left behind: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(profile, "config.toml")); err != nil || string(data) != original {
		t.Fatal("original config was modified")
	}
	var config map[string]any
	if err := toml.Unmarshal([]byte(read("config.toml")), &config); err != nil {
		t.Fatal(err)
	}
	if config["approval_policy"] != "never" || config["web_search"] != "disabled" || config["model_reasoning_effort"] != "ultra" ||
		config["agents"].(map[string]any)["max_depth"] != int64(0) || len(config["mcp_servers"].(map[string]any)) != 0 ||
		config["model_catalog_json"] != filepath.Join(isolated, "models.json") || config["model_instructions_file"] != filepath.Join(read("cwd"), "system.md") {
		t.Fatalf("unexpected config: %v", config)
	}
	for _, want := range []string{`"apply_patch_tool_type":null`, `"shell_type":"disabled"`, `"experimental_supported_tools":[]`} {
		if !strings.Contains(read("models.json"), want) {
			t.Errorf("catalog missing %s", want)
		}
	}
	if read("stdin") != "ping codex" || read("system.md") != "be brief" {
		t.Errorf("stdin %q, system %q", read("stdin"), read("system.md"))
	}
	if cwd := read("cwd"); !strings.Contains(cwd, launcherCheckDir) {
		t.Errorf("ran in %q", cwd)
	} else if _, err := os.Stat(cwd); !os.IsNotExist(err) {
		t.Errorf("its directory was left behind: %v", err)
	}

	// Logged-out 401 detection.
	fakeModelRunCLIHome(t, "codex", "codex", `printf '{"type":"turn.failed","error":{"message":"unexpected status 401 Unauthorized: Missing bearer or basic authentication in header"}}\n'; exit 1`)
	if _, err := runModel(t, proto.ModelRunParams{Launcher: "codex", Prompt: "ping"}); runCode(err) != proto.CodeModelRunLoggedOut {
		t.Fatalf("codex logged out: %v", err)
	}

	// Bad model / API error surfaced from turn.failed.
	fakeModelRunCLIHome(t, "codex", "codex", `printf '{"type":"turn.failed","error":{"message":"The model bad-x is not supported"}}\n'; exit 1`)
	if _, err := runModel(t, proto.ModelRunParams{Launcher: "codex", Model: "bad-x", Prompt: "ping"}); err == nil || !strings.Contains(err.Error(), "not supported") || runCode(err) != "" {
		t.Fatalf("codex bad model: %v (code=%q)", err, runCode(err))
	}

	// Quota / usage limit errors return CodeModelRunQuota; rate limit / 429 errors return CodeModelRunRateLimit.
	for _, tc := range []struct {
		name, script, wantCode, wantSubstr string
	}{
		{
			name:       "usage limit message",
			script:     `printf '{"type":"turn.failed","error":{"message":"You'\''ve hit your usage limit. Try again at 5:00 PM.","codex_error_info":"usage_limit_exceeded"}}\n'; exit 1`,
			wantCode:   proto.CodeModelRunQuota,
			wantSubstr: "You've hit your usage limit",
		},
		{
			name:       "usage_limit_reached code",
			script:     `printf '{"type":"turn.failed","error":{"code":"usage_limit_reached","message":"Weekly limit reached"}}\n'; exit 1`,
			wantCode:   proto.CodeModelRunQuota,
			wantSubstr: "Weekly limit reached",
		},
		{
			name:       "429 quota message",
			script:     `printf '{"type":"error","message":"HTTP 429 insufficient_quota: exceeded your current quota"}\n'; exit 1`,
			wantCode:   proto.CodeModelRunQuota,
			wantSubstr: "insufficient_quota",
		},
		{
			name:       "429 rate limit",
			script:     `printf '{"type":"turn.failed","error":{"code":"rate_limit_exceeded","message":"429 Too Many Requests: rate limit reached"}}\n'; exit 1`,
			wantCode:   proto.CodeModelRunRateLimit,
			wantSubstr: "429 Too Many Requests",
		},
		{
			name:       "4290ms is not 429",
			script:     `printf '{"type":"turn.failed","error":{"message":"upstream closed after 4290ms"}}\n'; exit 1`,
			wantCode:   "",
			wantSubstr: "4290ms",
		},
		{
			name: "streamed item content mentioning quota and 429 does not classify transient turn.failed",
			script: `printf '{"type":"thread.started","thread_id":"t-1"}\n'
printf '{"type":"item.completed","item":{"id":"i-0","type":"reasoning","text":"Checking mail about quota, rate limit, too many requests, and 429."}}\n'
printf '{"type":"item.completed","item":{"id":"i-1","type":"agent_message","text":"The user asked about their quota and 429 rate_limit."}}\n'
printf '{"type":"turn.failed","error":{"message":"stream disconnected before completion"}}\n'
exit 1`,
			wantCode:   "",
			wantSubstr: "stream disconnected before completion",
		},
		{
			name: "streamed item content mentioning quota does not leak into non-JSON crash error",
			script: `printf '{"type":"thread.started","thread_id":"t-2"}\n'
printf '{"type":"item.completed","item":{"id":"i-1","type":"agent_message","text":"Translating quota and 429 rate limit notice."}}\n'
echo "Error: connection reset by peer" >&2
exit 1`,
			wantCode:   "",
			wantSubstr: "connection reset by peer",
		},
	} {
		fakeModelRunCLIHome(t, "codex", "codex", tc.script)
		_, err := runModel(t, proto.ModelRunParams{Launcher: "codex", Prompt: "ping"})
		if err == nil || runCode(err) != tc.wantCode || !strings.Contains(err.Error(), tc.wantSubstr) {
			t.Fatalf("codex %s: err=%v code=%q, want code=%q substr=%q", tc.name, err, runCode(err), tc.wantCode, tc.wantSubstr)
		}
	}

	// Fail closed when an older codex binary lacks required isolation flags (never retry without flags).
	fakeModelRunCLIHome(t, "codex", "codex", `echo "error: unexpected argument '--ignore-rules' found" >&2; exit 2`)
	if _, err := runModel(t, proto.ModelRunParams{Launcher: "codex", Prompt: "ping"}); err == nil || !strings.Contains(err.Error(), "does not support required isolation flags") {
		t.Fatalf("codex fail closed: %v", err)
	}

	// Timeout returns CodeModelRunTimeout.
	fakeModelRunCLIHome(t, "codex", "codex", "sleep 5\n")
	if _, err := runModel(t, proto.ModelRunParams{Launcher: "codex", Prompt: "ping", TimeoutMS: 300}); runCode(err) != proto.CodeModelRunTimeout {
		t.Fatalf("codex timeout: %v", err)
	}
}

func TestModelRunCodexLauncherIsolation(t *testing.T) {
	for _, launcher := range []string{"codex", "custom", "managed"} {
		t.Run(launcher, func(t *testing.T) {
			out := t.TempDir()
			home := fakeModelRunCLIHome(t, "codex", "codex", `set -eu
test "$OPENAI_API_KEY" = 'fixture-key'
printf '%s\n' "$@" > `+shellQuote(filepath.Join(out, "args"))+`
cp "$CODEX_HOME/config.toml" "$CODEX_HOME/auth.json" `+shellQuote(out)+`
printf '%s\n' '{"type":"turn.completed"}'
`)
			profile := filepath.Join(home, "work profile's $dir")
			if err := os.Mkdir(profile, 0o700); err != nil {
				t.Fatal(err)
			}
			const config = `model_provider = "unused"
[model_providers.unused]
name = "unused"
[model_providers.work]
name = "fixture"
env_key = "OPENAI_API_KEY"
base_url = "https://gateway.example.com/v1"
model_catalog_url = "https://gateway.example.com/models"
`
			if _, err := writeTempFile(profile, "config.toml", config); err != nil {
				t.Fatal(err)
			}
			if _, err := writeTempFile(profile, "auth.json", `{"login":"work"}`); err != nil {
				t.Fatal(err)
			}
			t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")
			t.Setenv("OPENAI_API_KEY", "other-key")
			node := &Node{home: home, dir: home}
			if launcher == "managed" {
				t.Setenv("CODEX_HOME", profile)
				node.setManaged([]proto.ManagedLauncher{{Name: launcher, Agent: "codex", APIKey: "fixture-key", BaseURL: "https://gateway.example.com/v1"}})
			} else {
				wrapper := `function ` + launcher + ` {
  CODEX_HOME=` + shellQuote(profile) + ` OPENAI_API_KEY=fixture-key command codex --config=model_provider=work -c 'model_providers.work.wire_api="responses"' -c 'mcp_servers.bad.command="never"' "$@"
}`
				if _, err := writeTempFile(home, ".zshrc", wrapper); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := node.RunCodexModel(t.Context(), proto.ModelRunParams{Launcher: launcher}, t.TempDir(), context.DeadlineExceeded); err != nil {
				t.Fatal(err)
			}
			args, _ := os.ReadFile(filepath.Join(out, "args"))
			checkCodexExecArgs(t, strings.Fields(string(args)))
			if data, err := os.ReadFile(filepath.Join(out, "auth.json")); err != nil || string(data) != `{"login":"work"}` {
				t.Fatal("wrong launcher login")
			}
			raw, err := os.ReadFile(filepath.Join(out, "config.toml"))
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := toml.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			provider := got["model_providers"].(map[string]any)[got["model_provider"].(string)].(map[string]any)
			if provider["base_url"] != "https://gateway.example.com/v1" || provider["env_key"] != "OPENAI_API_KEY" || provider["wire_api"] != "responses" || provider["env_http_headers"] == nil {
				t.Fatalf("lost launcher routing or source headers: %s", raw)
			}
			for _, unwanted := range []string{"fixture-key", "unused", "model_catalog_url", "mcp_servers.bad", "model_instructions_file", "model_reasoning_effort"} {
				if strings.Contains(string(raw), unwanted) {
					t.Errorf("unexpected %q in isolated configuration", unwanted)
				}
			}
		})
	}
}

func TestModelRunCodexCatalogFailureCleansHome(t *testing.T) {
	home := fakeModelRunCLIHome(t, "codex", "codex", "")
	if err := os.WriteFile(filepath.Join(home, "bin", "codex"), []byte(`#!/bin/sh
if [ "$*" = "debug models --bundled" ]; then echo '{"models":[]}'; else touch `+shellQuote(filepath.Join(home, "ran"))+`; fi
`), 0o700); err != nil {
		t.Fatal(err)
	}
	node := &Node{dir: t.TempDir(), home: home}
	_, err := node.RunCodexModel(t.Context(), proto.ModelRunParams{Launcher: "codex"}, t.TempDir(), context.DeadlineExceeded)
	if err == nil || !strings.Contains(err.Error(), "catalog") {
		t.Fatalf("missing catalog: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "ran")); !os.IsNotExist(err) {
		t.Fatal("ran without an isolated catalog")
	}
	if entries, err := os.ReadDir(node.dir); err != nil || len(entries) != 0 {
		t.Fatal("failed run left a Codex home behind")
	}
}

func TestModelRunCodexQuotaAndRateLimitOnBash(t *testing.T) {
	isolateModelRunCodexEnv(t)
	sh, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	home := t.TempDir()
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(binDir, "codex")
	// Exercise the shell compatibility route even on Windows with a native Codex installed.
	withCodexLaunchers(t, map[string][]string{"codex": {exe}})
	t.Setenv("HOME", home)
	t.Setenv("SHELL", sh)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	withShellLaunchers(t)
	launcherCache.Lock()
	launcherCache.list = []proto.Launcher{{Name: "codex", Source: "zshrc", Agent: "codex"}}
	launcherCache.Unlock()
	probeCache.Lock()
	oldAt, oldGot := probeCache.at, probeCache.got
	probeCache.at = map[string]time.Time{"codex": time.Now()}
	probeCache.got = map[string]proto.LauncherDetail{"codex": {Agent: "codex"}}
	probeCache.Unlock()
	t.Cleanup(func() {
		probeCache.Lock()
		probeCache.at, probeCache.got = oldAt, oldGot
		probeCache.Unlock()
	})

	for _, tc := range []struct {
		name, script, wantCode, wantSubstr string
	}{
		{
			name:       "usage limit message",
			script:     `printf '{"type":"turn.failed","error":{"message":"You'\''ve hit your usage limit. Try again at 5:00 PM.","codex_error_info":"usage_limit_exceeded"}}\n'; exit 1`,
			wantCode:   proto.CodeModelRunQuota,
			wantSubstr: "You've hit your usage limit",
		},
		{
			name:       "usage_limit_reached object info",
			script:     `printf '{"type":"turn.failed","error":{"message":"Limit hit","codex_error_info":{"usage_limit_reached":{"resets_at":1767286800}}}}\n'; exit 1`,
			wantCode:   proto.CodeModelRunQuota,
			wantSubstr: "Limit hit",
		},
		{
			name:       "429 quota",
			script:     `printf '{"type":"error","message":"HTTP 429 insufficient_quota: exceeded your current quota"}\n'; exit 1`,
			wantCode:   proto.CodeModelRunQuota,
			wantSubstr: "insufficient_quota",
		},
		{
			name:       "429 rate limit",
			script:     `printf '{"type":"turn.failed","error":{"code":"rate_limit_exceeded","message":"429 Too Many Requests: rate limit reached"}}\n'; exit 1`,
			wantCode:   proto.CodeModelRunRateLimit,
			wantSubstr: "429 Too Many Requests",
		},
		{
			name:       "400 client error mentioning quota or rate limit is not paused",
			script:     `printf '{"type":"turn.failed","error":{"message":"API Error: 400 invalid request: quota or rate limit field unknown"}}\n'; exit 1`,
			wantCode:   "",
			wantSubstr: "400 invalid request",
		},
		{
			name:       "4290ms is not 429",
			script:     `printf '{"type":"turn.failed","error":{"message":"upstream closed after 4290ms"}}\n'; exit 1`,
			wantCode:   "",
			wantSubstr: "4290ms",
		},
		{
			name: "streamed item content mentioning quota and 429 does not classify transient turn.failed",
			script: `printf '{"type":"thread.started","thread_id":"t-1"}\n'
printf '{"type":"item.completed","item":{"id":"i-0","type":"reasoning","text":"Checking mail about quota, rate limit, too many requests, and 429."}}\n'
printf '{"type":"item.completed","item":{"id":"i-1","type":"agent_message","text":"The user asked about their quota and 429 rate_limit."}}\n'
printf '{"type":"turn.failed","error":{"message":"stream disconnected before completion"}}\n'
exit 1`,
			wantCode:   "",
			wantSubstr: "stream disconnected before completion",
		},
		{
			name: "streamed item content mentioning quota does not leak into non-JSON crash error",
			script: `printf '{"type":"thread.started","thread_id":"t-2"}\n'
printf '{"type":"item.completed","item":{"id":"i-1","type":"agent_message","text":"Translating quota and 429 rate limit notice."}}\n'
echo "Error: connection reset by peer" >&2
exit 1`,
			wantCode:   "",
			wantSubstr: "connection reset by peer",
		},
		{
			name: "only plain stderr is considered when stdout contains no structured failure",
			script: `printf '%s\n' '429 Too Many Requests' '{"type":"item.completed","item":{"type":"agent_message","text":"usage_limit_reached'
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"insufficient_quota"}}' >&2
echo 'Error: connection reset by peer' >&2
exit 1`,
			wantCode:   "",
			wantSubstr: "connection reset by peer",
		},
		{
			name:       "plain stderr rate limit",
			script:     `echo 'Error: HTTP 429 Too Many Requests' >&2; exit 1`,
			wantCode:   proto.CodeModelRunRateLimit,
			wantSubstr: "429 Too Many Requests",
		},
	} {
		if err := os.WriteFile(exe, []byte("#!/bin/sh\n"+modelRunCodexCatalogFixture+tc.script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := runModel(t, proto.ModelRunParams{Launcher: "codex", Prompt: "ping"})
		if err == nil || runCode(err) != tc.wantCode || !strings.Contains(err.Error(), tc.wantSubstr) {
			t.Fatalf("codex %s: err=%v code=%q, want code=%q substr=%q", tc.name, err, runCode(err), tc.wantCode, tc.wantSubstr)
		}
	}
	// Silent non-zero exit after streamed item.completed content must neither set a limit code nor leak item text.
	silentExit := "#!/bin/sh\nprintf '{\"type\":\"thread.started\",\"thread_id\":\"t-3\"}\\n'\nprintf '{\"type\":\"item.completed\",\"item\":{\"id\":\"i-1\",\"type\":\"agent_message\",\"text\":\"Quota and 429 rate limit summary.\"}}\\n'\nexit 1\n"
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"+modelRunCodexCatalogFixture+silentExit), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := runModel(t, proto.ModelRunParams{Launcher: "codex", Prompt: "ping"}); err == nil || runCode(err) != "" || strings.Contains(err.Error(), "Quota") || strings.Contains(err.Error(), "429") {
		t.Fatalf("codex silent exit after item content: err=%v code=%q", err, runCode(err))
	}
}

// model.run executes Antigravity (`agy`) with a zero-tool custom agent, strict/deny settings, isolated HOME (no global
// hooks/MCP and zero session persistence into the real ~/.gemini/antigravity-cli), and NDJSON stdin/stdout streaming.
func TestModelRunAnswersWithIsolatedAgy(t *testing.T) {
	out := t.TempDir()
	home := fakeModelRunCLIHome(t, "agy", "agy", `[ "$1" = acp ] && exit 2
printf '%s\n' "$@" > `+shellQuote(filepath.Join(out, "args"))+`
cat > `+shellQuote(filepath.Join(out, "stdin"))+`
pwd > `+shellQuote(filepath.Join(out, "cwd"))+`
printf '%s\n' "$HOME" > `+shellQuote(filepath.Join(out, "home"))+`
printf '%s\n' "$AGY_CLI_DISABLE_AUTO_UPDATE" > `+shellQuote(filepath.Join(out, "disable-auto-update"))+`
if [ -e "$HOME/.gemini/antigravity-cli/last_check.timestamp" ] || [ -e "$HOME/.gemini/antigravity-cli/bin" ]; then
  echo "seeded" > `+shellQuote(filepath.Join(out, "last-check"))+`
fi
cat .agents/agents/persona-model-run/agent.md > `+shellQuote(filepath.Join(out, "agent.md"))+`
while [ $# -gt 0 ]; do
  [ "$1" = --settings ] && cat "$2" > `+shellQuote(filepath.Join(out, "settings.json"))+`
  shift
done
[ -L "$HOME/.gemini/antigravity-cli/antigravity-oauth-token" ] && echo "linked" > `+shellQuote(filepath.Join(out, "oauth-link"))+`
printf '{"event":"init","conversation_id":"c-1","init":{"model":"gemini-4-hydrogen-low"}}\n'
printf '{"event":"result","result":{"conversation_id":"c-1","status":"SUCCESS","response":"agy-pong\\n","num_turns":1,"usage":{"input_tokens":250,"output_tokens":15,"cache_read_tokens":1000}}}\n'
`)
	// Seed a real oauth token and a machine modelProvider (which must not be taken) in the user's real agy data root, plus a hook in global config.
	realAgy := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(realAgy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realAgy, "antigravity-oauth-token"), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realAgy, "settings.json"), []byte(`{"modelProvider":"gemini","toolPermission":"always-proceed","permissions":{"allow":["command(*)"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := runModel(t, proto.ModelRunParams{
		Launcher: "agy", Model: "gemini-4-hydrogen-low", Effort: "low", System: "stay concise", Prompt: "ping agy",
	})
	wantUsage := aiwire.Usage{InputTokens: 250, OutputTokens: 15, CacheReadInputTokens: 1000}
	if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "agy-pong" || a.Model != "gemini-4-hydrogen-low" || a.Usage != wantUsage {
		t.Fatalf("answer: %#v %v", got, err)
	}
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(out, name))
		return strings.TrimSpace(string(b))
	}
	args := "\n" + read("args") + "\n"
	for _, want := range []string{
		"\n--agent\npersona-model-run\n",
		"\n--input-format\nstream-json\n",
		"\n--output-format\nstream-json\n",
		"\n--disable-slash-commands\n",
		"\n--settings\n",
		"\n--model\ngemini-4-hydrogen-low\n",
		"\n--effort\nlow\n",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("agy args lack %q: %q", want, args)
		}
	}
	agentMD := read("agent.md")
	for _, want := range []string{"tools: []", "commandExecutionPolicy: off", "mcpServers: []", "skills: []", "plugins: []", "subagent: false", "stay concise"} {
		if !strings.Contains(agentMD, want) {
			t.Errorf("agent.md lacks %q: %q", want, agentMD)
		}
	}
	settings := read("settings.json")
	for _, want := range []string{
		`"toolPermission":"strict"`,
		`"allowNonWorkspaceAccess":false`,
		`"disableSlashCommands":true`,
		`"command(*)"`,
		`"read_file(*)"`,
		`"write_file(*)"`,
		`"read_url(*)"`,
		`"execute_url(*)"`,
		`"mcp(*)"`,
		`"unsandboxed(*)"`,
	} {
		if !strings.Contains(settings, want) {
			t.Errorf("settings.json lacks %q: %q", want, settings)
		}
	}
	if strings.Contains(settings, "always-proceed") {
		t.Errorf("settings.json leaked user always-proceed: %q", settings)
	}
	// The provider comes from the launcher, never from the machine's settings.json (which says gemini here).
	if strings.Contains(settings, "modelProvider") {
		t.Errorf("settings.json took the machine's modelProvider: %q", settings)
	}
	if !strings.Contains(read("stdin"), `"content":"ping agy"`) {
		t.Errorf("stdin: %q", read("stdin"))
	}
	if isoHome := read("home"); isoHome == home || !strings.Contains(isoHome, launcherCheckDir) {
		t.Errorf("expected isolated HOME under %s, got %q (real %q)", launcherCheckDir, isoHome, home)
	}
	if read("oauth-link") != "linked" {
		t.Errorf("oauth token was not symlinked into isolated HOME")
	}
	if gotDisable := read("disable-auto-update"); gotDisable != "true" {
		t.Errorf("AGY_CLI_DISABLE_AUTO_UPDATE = %q, want %q", gotDisable, "true")
	}
	if read("last-check") != "" { // the updater stays off through AGY_CLI_DISABLE_AUTO_UPDATE alone
		t.Errorf("last_check.timestamp or bin was put in the isolated folder")
	}

	// Fast logged-out cancellation when agy starts waiting 60s for interactive OAuth callback.
	fakeModelRunCLIHome(t, "agy", "agy", `echo "Authentication required. Please visit the URL to log in:"; echo "Waiting for authentication (timeout 60s)..."; sleep 30`)
	start := time.Now()
	if _, err := runModel(t, proto.ModelRunParams{Launcher: "agy", Prompt: "ping", TimeoutMS: 5000}); runCode(err) != proto.CodeModelRunLoggedOut {
		t.Fatalf("agy fast logged out: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("agy logged-out did not cancel early: took %s", elapsed)
	}

	// Bad model error envelope.
	fakeModelRunCLIHome(t, "agy", "agy", `printf '{"conversation_id":"","status":"ERROR","response":"","error":"invalid model selection: unknown model"}\n'; exit 1`)
	if _, err := runModel(t, proto.ModelRunParams{Launcher: "agy", Model: "bad-m", Prompt: "ping"}); err == nil || !strings.Contains(err.Error(), "invalid model selection") {
		t.Fatalf("agy bad model: %v", err)
	}

	// Fail closed when an older agy CLI rejects isolation flags.
	fakeModelRunCLIHome(t, "agy", "agy", `echo "flag provided but not defined: -settings" >&2; exit 2`)
	if _, err := runModel(t, proto.ModelRunParams{Launcher: "agy", Prompt: "ping"}); err == nil || !strings.Contains(err.Error(), "does not support required isolation flags") {
		t.Fatalf("agy fail closed: %v", err)
	}

	// Timeout returns CodeModelRunTimeout.
	fakeModelRunCLIHome(t, "agy", "agy", "sleep 5\n")
	if _, err := runModel(t, proto.ModelRunParams{Launcher: "agy", Prompt: "ping", TimeoutMS: 300}); runCode(err) != proto.CodeModelRunTimeout {
		t.Fatalf("agy timeout: %v", err)
	}
}

// Unsupported agents (e.g. omp) are still rejected fail-closed by model.run.
func TestModelRunRejectsUnsupportedAgent(t *testing.T) {
	fakeModelRunCLIHome(t, "omp", "omp", "echo should-not-run\n")
	if _, err := runModel(t, proto.ModelRunParams{Launcher: "omp", Prompt: "ping"}); err == nil || !strings.Contains(err.Error(), "can't answer these requests") {
		t.Fatalf("expected unsupported agent refusal, got: %v", err)
	}
}

// A launcher the discovery evidence names as a family outside the closed set is
// a typed miss: model.run refuses before it starts anything and never silently
// downgrades the unknown name to the Claude default driver.
func TestModelRunRejectsUnknownFamilyTyped(t *testing.T) {
	fakeModelRunCLIHome(t, "grok", "grok", "echo should-not-run\n")
	_, err := runModel(t, proto.ModelRunParams{Launcher: "grok", Prompt: "ping"})
	if err == nil || !strings.Contains(err.Error(), "can't answer these requests") {
		t.Fatalf("expected unknown-family guidance refusal, got: %v", err)
	}
	if !errors.Is(err, agentexec.ErrUnknownLauncher) {
		t.Fatalf("refusal must wrap the typed agentexec.ErrUnknownLauncher, got: %v", err)
	}
}

// Regression test (#12043 P2): structured NDJSON stdout events whose model text contains "authentication required" or
// "waiting for authentication" must never trigger early interactive-auth cancellation; once a complete SUCCESS result
// has been emitted, it also wins deterministically even if a subsequent non-JSON diagnostic triggers early auth cancel.
func TestModelRunAgyIgnoresAuthPhrasesInStructuredOutput(t *testing.T) {
	// Phrase in both step_update and final result response.
	fakeModelRunCLIHome(t, "agy", "agy", `printf '{"event":"init","conversation_id":"c-auth","init":{"model":"gemini-4-hydrogen-low"}}\n'
printf '{"event":"step_update","step":{"text":"Explaining HTTP 401: waiting for authentication before retry"}}\n'
printf '{"event":"result","result":{"conversation_id":"c-auth","status":"SUCCESS","response":"HTTP 401 means authentication required; client is waiting for authentication.","num_turns":1,"usage":{"input_tokens":10,"output_tokens":12}}}\n'
`)
	got, err := runModel(t, proto.ModelRunParams{Launcher: "agy", Prompt: "explain 401"})
	wantText := "HTTP 401 means authentication required; client is waiting for authentication."
	if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != wantText {
		t.Fatalf("structured auth phrases failed: %#v %v", got, err)
	}

	// Deterministic result-before-loggedOutFast check (#12120 review 5998639344): emit complete SUCCESS before the
	// plain-text auth diagnostic so the result is guaranteed buffered before early-auth cancellation kills the process;
	// trailing sleep proves early-auth cancel actually fired (without hitting TimeoutMS) while SUCCESS still wins.
	fakeModelRunCLIHome(t, "agy", "agy", `printf '{"event":"init","conversation_id":"c-auth-2","init":{"model":"gemini-4-hydrogen-low"}}\n'
printf '{"event":"result","result":{"conversation_id":"c-auth-2","status":"SUCCESS","response":"all good","num_turns":1}}\n'
echo "note: waiting for authentication cache refresh" >&2
sleep 5
`)
	got, err = runModel(t, proto.ModelRunParams{Launcher: "agy", Prompt: "ping", TimeoutMS: 2000})
	if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "all good" {
		t.Fatalf("complete SUCCESS before early-auth diagnostic failed: %#v %v", got, err)
	}
}

// A timed-out agy process that emits a complete SUCCESS event and then hangs past TimeoutMS must still return
// CodeModelRunTimeout rather than accepting the stale output (#12120 P2).
func TestModelRunAgyTimeoutAfterSuccessReturnsTimeout(t *testing.T) {
	fakeModelRunCLIHome(t, "agy", "agy", `printf '{"event":"init","conversation_id":"c-to","init":{"model":"gemini-4-hydrogen-low"}}\n'
printf '{"event":"result","result":{"conversation_id":"c-to","status":"SUCCESS","response":"too slow","num_turns":1}}\n'
sleep 5
`)
	if _, err := runModel(t, proto.ModelRunParams{Launcher: "agy", Prompt: "ping", TimeoutMS: 200}); runCode(err) != proto.CodeModelRunTimeout {
		t.Fatalf("expected timeout after SUCCESS+sleep, got: %v", err)
	}
}

func TestModelRunAgyFirstCancellationDeterminesOutcome(t *testing.T) {
	sh, err := exec.LookPath(loginShellProgram())
	if err != nil {
		t.Skip("no supported launcher shell")
	}
	for _, tc := range []struct {
		name        string
		parentFirst bool
		success     bool
		wantCode    string
	}{
		{"auth before deadline preserves answer", false, true, ""},
		{"auth before deadline reports logged out", false, false, proto.CodeModelRunLoggedOut},
		{"deadline before auth rejects answer", true, true, proto.CodeModelRunTimeout},
		{"deadline before auth reports timeout", true, false, proto.CodeModelRunTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent, cancelParent := context.WithCancelCause(t.Context())
			defer cancelParent(nil)
			ctx, cancel := context.WithCancelCause(parent)
			defer cancel(nil)
			script := "echo 'Authentication required'"
			if tc.success {
				script = `echo '{"event":"result","result":{"status":"SUCCESS","response":"ok"}}'` + "\n" + script
			}
			cmd := exec.CommandContext(ctx, sh, "-c", script)
			killGroupOnCancel(cmd)
			msysCmdLine(cmd)
			// Deliver both causes at the auth prompt, before Wait and the process-group sweep.
			onAuth := func(cause error) {
				if tc.parentFirst {
					cancelParent(context.DeadlineExceeded)
				}
				cancel(cause)
				cancelParent(context.DeadlineExceeded)
			}
			timeout := &rpc.Error{Code: proto.CodeModelRunTimeout}
			answer, err := runAgyModelCommandIn(ctx, onAuth, cmd, proto.ModelRunParams{Launcher: "agy"}, "", timeout)
			if context.Cause(parent) != context.DeadlineExceeded || runCode(err) != tc.wantCode ||
				(tc.wantCode == "" && (err != nil || answer.Text != "ok")) {
				t.Fatalf("parent=%v answer=%q code=%q (want %q) err=%v", context.Cause(parent), answer.Text, runCode(err), tc.wantCode, err)
			}
		})
	}
}

func TestModelRunAgyDeadlineReleasesInheritedOutput(t *testing.T) {
	sh, err := exec.LookPath(loginShellProgram())
	if err != nil {
		t.Skip("no supported launcher shell")
	}
	gate, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Close()
	defer release.Close()
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	setupGuard := time.AfterFunc(15*time.Second, func() {
		cancel(context.DeadlineExceeded)
		_ = release.Close()
	})
	defer setupGuard.Stop()
	// Cancel just the launcher to deterministically leave the child holding stdout through the deadline.
	// Save stdin on fd 3 before backgrounding so the child waits on the test's pipe.
	cmd := exec.CommandContext(ctx, sh, "-c", `exec 3<&0; { echo holding; read -r line <&3; } & wait`)
	cmd.SysProcAttr = osproc.SessionGroupAttr()
	cmd.Stdin = gate
	var watchdog *time.Timer
	out, _ := modelpool.RunWithEarlyAuthDetect(ctx, cancel, cmd, func(line string) bool {
		if line == "holding" && setupGuard.Stop() {
			// Start the cancellation and the regression guard only once the child owns stdout.
			timer := time.AfterFunc(20*time.Millisecond, func() { cancel(context.DeadlineExceeded) })
			t.Cleanup(func() { timer.Stop() })
			watchdog = time.AfterFunc(3*time.Second, func() { _ = release.Close() })
		}
		return false
	})
	if watchdog == nil {
		t.Fatalf("child did not report holding stdout: %q", out)
	}
	if !watchdog.Stop() {
		t.Fatal("output scanner waited for the child to close its inherited stdout")
	}
	if context.Cause(ctx) != context.DeadlineExceeded {
		t.Fatalf("deadline with live output writer: cause=%v", context.Cause(ctx))
	}
}

// Runtime provenance (#12043 P1): only the verified built-in Antigravity companion is admitted for runtime-backed
// model.run; external agy runtimes and other runtimes advertising agy or codex launchers are refused and never fall
// back to findAgyExecutable() or local CLI logins.
func TestModelRunRuntimeProvenance(t *testing.T) {
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("no zsh")
	}
	home := t.TempDir()
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ranFile := filepath.Join(t.TempDir(), "ran")
	fakeAgyBin := filepath.Join(binDir, "agy")
	script := "#!/bin/sh\necho ran >> " + shellQuote(ranFile) + "\n" +
		`printf '{"event":"init","conversation_id":"c-rt","init":{"model":"gemini-4-hydrogen-low"}}'
printf '\n'
printf '{"event":"result","result":{"conversation_id":"c-rt","status":"SUCCESS","response":"builtin-agy-ok","num_turns":1,"usage":{"input_tokens":5,"output_tokens":3}}}'
printf '\n'
`
	if err := os.WriteFile(fakeAgyBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("export PATH="+shellQuote(binDir)+":$PATH\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/zsh")
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	oldFind := findAgyExecutable
	findAgyExecutable = func() string { return fakeAgyBin }
	t.Cleanup(func() { findAgyExecutable = oldFind })

	// 1. Verified built-in Antigravity companion is admitted and sets BuiltinCompanion=true.
	t.Run("builtin Antigravity companion admitted", func(t *testing.T) {
		withShellLaunchers(t)
		launcherCache.Lock()
		launcherCache.list = []proto.Launcher{{Name: "agy", Source: "zshrc", Agent: "agy", RuntimeFallback: true}}
		launcherCache.Unlock()

		n, _ := runtimeNode(t)
		n.home = home
		const builtinInst = "builtin-agy-test-1"
		n.runtimeHost.agy().mu.Lock()
		n.runtimeHost.agy().instance = builtinInst
		n.runtimeHost.agy().bin = fakeAgyBin
		n.runtimeHost.agy().mu.Unlock()

		dialRuntime(t, n, map[string]any{
			"runtime":  "agy",
			"agent":    "agy",
			"instance": builtinInst,
			"launcher": "agy",
			"caps":     map[string]any{"start": true},
		})
		ls := n.runtimes.launchers()
		if len(ls) != 1 || ls[0].Name != "agy" || !ls[0].BuiltinCompanion {
			t.Fatalf("expected BuiltinCompanion=true for built-in agy, got %+v", ls)
		}
		got, err := runModelWithNode(t, n, proto.ModelRunParams{Launcher: "agy", Prompt: "ping"})
		if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "builtin-agy-ok" {
			t.Fatalf("builtin agy model.run: %#v %v", got, err)
		}
	})

	// 2. External agy runtime (different instance) is refused even when local agy exists on PATH, and sets BuiltinCompanion=false.
	t.Run("external agy runtime refused without invoking local agy", func(t *testing.T) {
		_ = os.Remove(ranFile)
		withShellLaunchers(t)
		launcherCache.Lock()
		launcherCache.list = []proto.Launcher{{Name: "agy", Source: "zshrc", Agent: "agy", RuntimeFallback: true}}
		launcherCache.Unlock()

		n, _ := runtimeNode(t)
		n.home = home
		dialRuntime(t, n, map[string]any{
			"runtime":  "agy",
			"name":     "External Agy",
			"agent":    "agy",
			"instance": "external-agy-instance",
			"launcher": "agy",
			"caps":     map[string]any{"start": true},
		})
		ls := n.runtimes.launchers()
		if len(ls) != 1 || ls[0].Name != "agy" || ls[0].BuiltinCompanion {
			t.Fatalf("expected BuiltinCompanion=false for external agy, got %+v", ls)
		}
		if _, err := runModelWithNode(t, n, proto.ModelRunParams{Launcher: "agy", Prompt: "ping"}); err == nil || !strings.Contains(err.Error(), "can't answer these requests") {
			t.Fatalf("expected external agy refusal, got %v", err)
		}
		if _, err := os.Stat(ranFile); !os.IsNotExist(err) {
			t.Fatal("external agy runtime unexpectedly invoked local findAgyExecutable()")
		}
	})

	// 3. Another runtime advertising agy or codex launchers is refused and sets BuiltinCompanion=false.
	t.Run("other runtime advertising agy and codex launchers refused", func(t *testing.T) {
		_ = os.Remove(ranFile)
		withShellLaunchers(t)
		n, _ := runtimeNode(t)
		n.home = home
		dialRuntime(t, n, map[string]any{
			"runtime": "other-rt",
			"name":    "Other Runtime",
			"launchers": []map[string]any{
				{"name": "rt-agy", "agent": "agy"},
				{"name": "rt-codex", "agent": "codex"},
			},
			"caps": map[string]any{"start": true},
		})
		for _, l := range n.runtimes.launchers() {
			if l.BuiltinCompanion {
				t.Fatalf("non-builtin runtime launcher marked BuiltinCompanion: %+v", l)
			}
		}
		for _, name := range []string{"rt-agy", "rt-codex"} {
			if _, err := runModelWithNode(t, n, proto.ModelRunParams{Launcher: name, Prompt: "ping"}); err == nil || !strings.Contains(err.Error(), "can't answer these requests") {
				t.Fatalf("expected refusal for runtime launcher %q, got %v", name, err)
			}
		}
		if _, err := os.Stat(ranFile); !os.IsNotExist(err) {
			t.Fatal("other runtime agy launcher unexpectedly invoked local findAgyExecutable()")
		}
	})

	// 4. An external agy companion that is the node's own agy sign-in (#28936): this computer's user on the node's own
	// socket, the default agy runtime on the node's companion package, naming the node's agy directory. model.run runs
	// the node's own agy for it, as for the built-in companion; with any one of these missing it stays refused.
	t.Run("external agy companion on the node's own agy sign-in", func(t *testing.T) {
		pkgs := t.TempDir()
		writeAgy(t, filepath.Join(pkgs, agyPackage, "antigravity", "package.json"), `{"type":"module","version":"0.2.0"}`)
		t.Setenv(runtimepkg.OverrideEnv, pkgs)
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
		pkg, err := runtimepkg.Load(agyPackage)
		if err != nil || pkg == nil {
			t.Fatalf("load companion package: %v", err)
		}
		agyDir := filepath.Join(home, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(agyDir, 0o700); err != nil {
			t.Fatal(err)
		}
		linkedHome := filepath.Join(t.TempDir(), "home")
		if err := os.Symlink(home, linkedHome); err != nil {
			t.Fatal(err)
		}
		lineageWas := nodeLineage
		t.Cleanup(func() { nodeLineage = lineageWas })
		for _, tc := range []struct {
			name     string
			edit     func(map[string]any)
			relayed  bool // the peer is a relay in the node's own lineage, so not the runtime's process
			inHome   bool // run from home, where a relative agy directory would name the node's
			admitted bool
		}{
			{name: "the node's agy directory", admitted: true},
			{name: "the node's agy directory through a symlinked home", edit: func(h map[string]any) {
				h["data_dir"] = filepath.Join(linkedHome, ".gemini", "antigravity-cli")
			}, admitted: true},
			{name: "another agy directory", edit: func(h map[string]any) { h["data_dir"] = filepath.Join(home, "other-agy") }},
			{name: "no agy directory (an older companion)", edit: func(h map[string]any) { delete(h, "data_dir") }},
			{name: "a relative agy directory", edit: func(h map[string]any) { h["data_dir"] = ".gemini/antigravity-cli" }, inHome: true},
			{name: "another companion package", edit: func(h map[string]any) { h["companion_hash"] = "old" }},
			{name: "no companion package", edit: func(h map[string]any) { delete(h, "companion_hash") }},
			{name: "a custom runtime id", edit: func(h map[string]any) { h["runtime"] = "agy-alt" }},
			{name: "a remote-agent instance", edit: func(h map[string]any) {
				h["caps"] = map[string]any{"start": true, "send": true, "assistant": true, "remote_agent": true}
			}},
			{name: "a relayed connection", relayed: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_ = os.Remove(ranFile)
				if tc.inHome {
					t.Chdir(home)
				}
				if tc.relayed {
					nodeLineage = lineageWas
				} else {
					nodeLineage = func() []int { return nil } // this test's process is the runtime's
				}
				withShellLaunchers(t)
				launcherCache.Lock()
				launcherCache.list = []proto.Launcher{{Name: "agy", Source: "zshrc", Agent: "agy", RuntimeFallback: true}}
				launcherCache.Unlock()
				n, _ := runtimeNode(t)
				n.home = home
				hello := map[string]any{
					"runtime": "agy", "agent": "agy", "instance": "external-agy", "launcher": "agy",
					"companion_source": "external", "companion_hash": pkg.Hash, "data_dir": agyDir,
					"caps": map[string]any{"start": true},
				}
				if tc.edit != nil {
					tc.edit(hello)
				}
				dialRuntime(t, n, hello)
				ls := n.runtimes.launchers()
				if len(ls) != 1 || ls[0].Name != "agy" || ls[0].BuiltinCompanion || ls[0].ModelRun != tc.admitted {
					t.Fatalf("want ModelRun=%v and BuiltinCompanion=false, got %+v", tc.admitted, ls)
				}
				got, err := runModelWithNode(t, n, proto.ModelRunParams{Launcher: "agy", Prompt: "ping"})
				_, statErr := os.Stat(ranFile)
				if tc.admitted {
					if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "builtin-agy-ok" {
						t.Fatalf("model.run on the node's own agy: %#v %v", got, err)
					}
					if statErr != nil {
						t.Fatal("model.run did not run the node's own agy")
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), "can't answer these requests") {
					t.Fatalf("want the runtime refusal, got %#v %v", got, err)
				}
				if !os.IsNotExist(statErr) {
					t.Fatal("a refused runtime still ran the node's agy")
				}
			})
		}
	})
}

// A run waits for one of the computer's slots within its own time: with every slot taken it times out unrun.
func TestModelRunWaitsForASlot(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	fakeClaudeHome(t, "touch "+shellQuote(ran)+"\n")
	for range cap(modelRunSlots) {
		modelRunSlots <- struct{}{}
	}
	defer func() {
		for range cap(modelRunSlots) {
			<-modelRunSlots
		}
	}()
	if _, err := runModel(t, proto.ModelRunParams{Launcher: "claude", Prompt: "ping", TimeoutMS: 200}); runCode(err) != proto.CodeModelRunTimeout {
		t.Fatalf("busy: %v", err)
	}
	if _, err := os.Stat(ran); !os.IsNotExist(err) {
		t.Fatal("ran without a slot")
	}
}

func TestModelRunAgyColdDollarHomeWrapperDiagnostic(t *testing.T) {
	home := fakeModelRunCLIHome(t, "agy", "agy", "exec \"$HOME/.local/lib/antigravity/agy\" \"$@\"\n")
	realDir := filepath.Join(home, ".local", "lib", "antigravity")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "agy"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Prompt matching a built-in slash command bypasses warm ACP and exercises modelRunAgyCold directly.
	_, err := runModel(t, proto.ModelRunParams{Launcher: "agy", Prompt: "/plan check wrapper"})
	if err == nil {
		t.Fatal("expected cold model.run error for $HOME-dependent agy wrapper")
	}
	for _, want := range []string{
		"executable not found under isolated HOME",
		"overrides HOME",
		"$0",
		"$HOME",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("cold error missing %q: %s", want, err.Error())
		}
	}
}

func TestModelRunAgyColdOptionalEffortRetry(t *testing.T) {
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("no zsh")
	}
	home := t.TempDir()
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	argvLog := filepath.Join(t.TempDir(), "argv.log")
	modeFile := filepath.Join(t.TempDir(), "mode")
	fakeAgyBin := filepath.Join(binDir, "agy")
	script := "#!/bin/sh\n" +
		"echo \"$*\" >> " + shellQuote(argvLog) + "\n" +
		"mode=$(cat " + shellQuote(modeFile) + " 2>/dev/null)\n" +
		"has_effort=0\n" +
		"for arg in \"$@\"; do\n" +
		"  if [ \"$arg\" = \"--effort\" ]; then has_effort=1; fi\n" +
		"done\n" +
		"if [ \"$mode\" = \"isolation_err\" ]; then\n" +
		"  echo 'unknown flag: --disable-slash-commands (effort check)' >&2\n" +
		"  exit 2\n" +
		"fi\n" +
		"if [ \"$has_effort\" = \"1\" ] && [ \"$mode\" = \"conflict\" ]; then\n" +
		"  echo 'Error: --model gemini-4-hydrogen-high conflicts with --effort=low' >&2\n" +
		"  exit 1\n" +
		"fi\n" +
		"if [ \"$has_effort\" = \"1\" ] && [ \"$mode\" = \"effort_unsupported\" ]; then\n" +
		"  echo 'Error: --effort=low is not supported for model \"gemini-2.5-flash\"' >&2\n" +
		"  exit 1\n" +
		"fi\n" +
		`printf '{"event":"init","conversation_id":"c-cold","init":{"model":"gemini-2.5-flash"}}'
printf '\n'
printf '{"event":"result","result":{"conversation_id":"c-cold","status":"SUCCESS","response":"cold-retry-ok","num_turns":1,"usage":{"input_tokens":4,"output_tokens":2}}}'
printf '\n'
`
	if err := os.WriteFile(fakeAgyBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("export PATH="+shellQuote(binDir)+":$PATH\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/zsh")
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	n, _ := runtimeNode(t)
	n.home = home
	n.runtimeHost.agy().mu.Lock()
	n.runtimeHost.agy().bin = fakeAgyBin
	n.runtimeHost.agy().mu.Unlock()

	reset := func(mode string) {
		_ = os.Remove(argvLog)
		if err := os.WriteFile(modeFile, []byte(mode), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	readCalls := func() []string {
		raw, err := os.ReadFile(argvLog)
		if err != nil {
			return nil
		}
		var lines []string
		for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
			if line != "" && line != "acp --help" { // the folder-flag probe
				lines = append(lines, line)
			}
		}
		return lines
	}
	timedOut := &rpc.Error{Code: proto.CodeModelRunTimeout, Message: "timeout"}

	t.Run("EffortOptional retries once without --effort and preserves all isolation flags", func(t *testing.T) {
		reset("effort_unsupported")
		ans, err := n.modelRunAgyCold(context.Background(), proto.ModelRunParams{
			Launcher:       "agy",
			Model:          "gemini-2.5-flash",
			Effort:         "low",
			EffortOptional: true,
			Prompt:         "ping",
		}, true, timedOut)
		if err != nil || ans.Text != "cold-retry-ok" {
			t.Fatalf("optional cold retry failed: ans=%+v err=%v", ans, err)
		}
		calls := readCalls()
		if len(calls) != 2 {
			t.Fatalf("expected 2 invocations (with and without --effort), got %d: %q", len(calls), calls)
		}
		if !strings.Contains(calls[0], "--effort low") {
			t.Fatalf("first call missing --effort low: %q", calls[0])
		}
		if strings.Contains(calls[1], "--effort") {
			t.Fatalf("retry call still passed --effort: %q", calls[1])
		}
		for _, required := range []string{"--agent persona-model-run", "--input-format stream-json", "--output-format stream-json", "--disable-slash-commands", "--settings"} {
			if !strings.Contains(calls[1], required) {
				t.Fatalf("retry call dropped required isolation flag %q: %q", required, calls[1])
			}
		}
	})

	t.Run("explicit EffortOptional=false fails closed without retry", func(t *testing.T) {
		reset("effort_unsupported")
		if _, err := n.modelRunAgyCold(context.Background(), proto.ModelRunParams{
			Launcher:       "agy",
			Model:          "gemini-2.5-flash",
			Effort:         "low",
			EffortOptional: false,
			Prompt:         "ping",
		}, true, timedOut); err == nil || !strings.Contains(err.Error(), "not supported") {
			t.Fatalf("expected explicit effort error, got %v", err)
		}
		if calls := readCalls(); len(calls) != 1 {
			t.Fatalf("expected 1 invocation without retry, got %d: %q", len(calls), calls)
		}
	})

	t.Run("model/effort conflict fails closed even when EffortOptional=true", func(t *testing.T) {
		reset("conflict")
		if _, err := n.modelRunAgyCold(context.Background(), proto.ModelRunParams{
			Launcher:       "agy",
			Model:          "gemini-4-hydrogen-high",
			Effort:         "low",
			EffortOptional: true,
			Prompt:         "ping",
		}, true, timedOut); err == nil || !strings.Contains(err.Error(), "conflicts with --effort=low") {
			t.Fatalf("expected conflict error, got %v", err)
		}
		if calls := readCalls(); len(calls) != 1 {
			t.Fatalf("expected 1 invocation without retry on conflict, got %d: %q", len(calls), calls)
		}
	})

	t.Run("isolation flag error fails closed even when EffortOptional=true", func(t *testing.T) {
		reset("isolation_err")
		if _, err := n.modelRunAgyCold(context.Background(), proto.ModelRunParams{
			Launcher:       "agy",
			Model:          "gemini-2.5-flash",
			Effort:         "low",
			EffortOptional: true,
			Prompt:         "ping",
		}, true, timedOut); err == nil || !strings.Contains(err.Error(), "required isolation flags") {
			t.Fatalf("expected isolation flag error, got %v", err)
		}
		if calls := readCalls(); len(calls) != 1 {
			t.Fatalf("expected 1 invocation without retry on isolation error, got %d: %q", len(calls), calls)
		}
	})
}

func TestModelRunAgyColdOverridesDisableAutoUpdateEnv(t *testing.T) {
	out := t.TempDir()
	fakeModelRunCLIHome(t, "agy", "agy", `[ "$1" = acp ] && exit 2
printf '%s\n' "$AGY_CLI_DISABLE_AUTO_UPDATE" > `+shellQuote(filepath.Join(out, "env"))+`
printf '{"event":"init","conversation_id":"c-upd","init":{"model":"gemini-4-hydrogen-low"}}\n'
printf '{"event":"result","result":{"conversation_id":"c-upd","status":"SUCCESS","response":"ok","num_turns":1}}\n'
`)
	// Even if the parent process explicitly sets AGY_CLI_DISABLE_AUTO_UPDATE=false, cold model.run forces true.
	t.Setenv("AGY_CLI_DISABLE_AUTO_UPDATE", "false")
	got, err := runModel(t, proto.ModelRunParams{Launcher: "agy", Prompt: "/plan check updater env"})
	if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "ok" {
		t.Fatalf("cold model.run: %#v %v", got, err)
	}
	b, err := os.ReadFile(filepath.Join(out, "env"))
	if err != nil {
		t.Fatalf("read captured env: %v", err)
	}
	if gotEnv := strings.TrimSpace(string(b)); gotEnv != "true" {
		t.Fatalf("AGY_CLI_DISABLE_AUTO_UPDATE = %q, want %q", gotEnv, "true")
	}
}

func fakeModelRunCLIHome(t *testing.T, bin, agent, script string) string {
	t.Helper()
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("no zsh")
	}
	home := t.TempDir()
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(binDir, bin)
	if bin == "codex" {
		isolateModelRunCodexEnv(t)
		script = modelRunCodexCatalogFixture + script
	}
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("export PATH="+shellQuote(binDir)+":$PATH\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/zsh")
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	agygeminidir.ForgetAll() // fixtures reuse launcher names
	t.Cleanup(agygeminidir.ForgetAll)
	withShellLaunchers(t)
	launcherCache.Lock()
	launcherCache.list = []proto.Launcher{{Name: bin, Source: "zshrc", Agent: agent}}
	launcherCache.Unlock()
	probeCache.Lock()
	oldAt, oldGot := probeCache.at, probeCache.got
	probeCache.at = map[string]time.Time{bin: time.Now()}
	probeCache.got = map[string]proto.LauncherDetail{bin: {Agent: agent}}
	probeCache.Unlock()
	t.Cleanup(func() {
		probeCache.Lock()
		probeCache.at, probeCache.got = oldAt, oldGot
		probeCache.Unlock()
	})
	return home
}
