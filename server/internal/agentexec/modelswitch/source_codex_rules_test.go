package modelswitch_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/modelhttp"
)

// This file holds the pure Codex model-source rule suites moved verbatim from
// the node root package (W10-1b3). The node-only launch-guard, real-shell and
// process re-exec suites stay in internal/node; these tests exercise the same
// rules through the domain package's exported typed ports.

func writeCodexFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func sourceCodexFixture(t *testing.T, config string) (string, string, []string) {
	t.Helper()
	home, cwd := t.TempDir(), t.TempDir()
	writeCodexFile(t, filepath.Join(home, ".codex", "config.toml"), config)
	if err := os.Mkdir(filepath.Join(cwd, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := modelswitch.ModelSourceEnvironment(modelhttp.Source{Role: "task_agent", Todo: "todo_123"}, "/example/personad")
	return home, cwd, env
}

const sourceCodexProvider = `model_provider = "custom"
[model_providers.custom]
name = "Example"
base_url = "https://gw.example.com/v1"
wire_api = "responses"
http_headers = { "Authorization" = "example-credential", "X-Team" = "blue", "x-persona-todo" = "todo_old" }
env_http_headers = { "X-Extra" = "EXAMPLE_EXTRA", "x-persona-routine" = "OLD_ROUTINE" }
`

func TestCodexModelSourcePreservesHeadersWithoutExposingValues(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")
	home, cwd, env := sourceCodexFixture(t, sourceCodexProvider)
	env = append(env, "EXAMPLE_EXTRA=existing-value", "OLD_ROUTINE=old")
	for _, role := range []string{"main", "leader", "routine", "task_agent", "background"} {
		source := modelhttp.Source{Role: role, Todo: "todo_123", Session: "session_456"}
		raw, _ := json.Marshal(source)
		inputEnv := append(modelswitch.WithoutEnv(env, []string{modelswitch.ModelSourceEnv}), modelswitch.ModelSourceEnv+"="+string(raw))
		argv, outEnv := modelswitch.CodexModelSource([]string{"codex", "--model", "model", "--", "prompt"}, inputEnv, cwd, home)
		if strings.Contains(strings.Join(argv, " "), "example-credential") || strings.Contains(strings.Join(argv, " "), "existing-value") {
			t.Fatal("credential exposed in argv")
		}
		if argv[len(argv)-2] != "--" || argv[len(argv)-1] != "prompt" {
			t.Fatal("prompt moved into config arguments")
		}
		cfg, err := modelhttp.CodexConfig(argv, outEnv, cwd, home)
		if err != nil {
			t.Fatal(err)
		}
		provider := cfg["model_providers"].(map[string]any)["custom"].(map[string]any)
		bindings := provider["env_http_headers"].(map[string]any)
		want := map[string]string{"Authorization": "example-credential", "X-Team": "blue", "X-Extra": "existing-value", modelhttp.RoleHeader: role, modelhttp.TodoHeader: "todo_123", modelhttp.SessionHeader: "session_456"}
		if len(bindings) != len(want) {
			t.Fatalf("bindings=%v", bindings)
		}
		for name, value := range want {
			variable, _ := bindings[name].(string)
			if modelhttp.CodexEnvValue(outEnv, variable) != value {
				t.Fatalf("lost header %s", name)
			}
		}
		if provider["base_url"] != "https://gw.example.com/v1" || provider["wire_api"] != "responses" {
			t.Fatal("provider routing changed")
		}
	}
	before, _ := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if string(before) != sourceCodexProvider {
		t.Fatal("user provider config changed")
	}
}

func TestCodexModelSourceUsesEffectiveDestination(t *testing.T) {
	for _, tc := range []struct {
		name, hosts, config string
		args                []string
		inject              bool
	}{
		{"empty allowlist", "", sourceCodexProvider, nil, false},
		{"custom provider", "*.example.com", sourceCodexProvider, nil, true},
		{"official provider URL", "*.example.com", strings.ReplaceAll(sourceCodexProvider, "https://gw.example.com/v1", "https://api.openai.com/v1"), nil, false},
		{"CLI overrides to official", "*.example.com", sourceCodexProvider, []string{"-c", `model_providers.custom.base_url="https://api.openai.com/v1"`}, false},
		{"CLI overrides to gateway", "*.example.com", strings.ReplaceAll(sourceCodexProvider, "https://gw.example.com/v1", "https://api.openai.com/v1"), []string{"-c", `model_providers.custom.base_url="https://gw.example.com/v1"`}, true},
		{"compact config override", "*.example.com", sourceCodexProvider, []string{`-cmodel_providers.custom.base_url="https://api.openai.com/v1"`}, false},
		{"compact profile option", "*.example.com", sourceCodexProvider, []string{"-pother"}, false},
		{"built-in provider", "*.example.com", `model_provider="openai"`, nil, false},
		{"remote app-server", "*.example.com", sourceCodexProvider, []string{"--remote", "ws://localhost:1234"}, false},
		{"profile selects official", "*.example.com", sourceCodexProvider + "\n[profiles.official]\nmodel_provider='openai'\n", []string{"--profile", "official"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(modelhttp.SourceHostsEnv, tc.hosts)
			home, cwd, env := sourceCodexFixture(t, tc.config)
			input := append([]string{"codex"}, tc.args...)
			out, _ := modelswitch.CodexModelSource(input, env, cwd, home)
			if (!reflect.DeepEqual(input, out)) != tc.inject {
				t.Fatalf("injected=%v, want %v", !reflect.DeepEqual(input, out), tc.inject)
			}
		})
	}
}

func TestCodexModelSourceDoesNotGuessProjectTrust(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")
	home, cwd, env := sourceCodexFixture(t, sourceCodexProvider)
	writeCodexFile(t, filepath.Join(cwd, ".codex", "config.toml"), "model_provider='openai'\n")
	in := []string{"codex", "app-server"}
	if got, _ := modelswitch.CodexModelSource(in, env, cwd, home); !reflect.DeepEqual(got, in) {
		t.Fatal("injected with unknown project trust")
	}
}

func TestCodexSourceOverrideReplacesInlineTables(t *testing.T) {
	config := map[string]any{}
	for _, override := range []string{`model_providers."provider.name"={base_url="https://gw.example.com",http_headers={"X-Team"="blue"}}`, `model_providers."provider.name".http_headers={}`} {
		if err := modelhttp.SetCodexOverride(config, override); err != nil {
			t.Fatal(err)
		}
	}
	provider := config["model_providers"].(map[string]any)["provider.name"].(map[string]any)
	if len(provider["http_headers"].(map[string]any)) != 0 || provider["base_url"] != "https://gw.example.com" {
		t.Fatal("inline override did not replace the selected leaf")
	}
}

func TestCodexSourceResolvesLauncherHomeAndWorkingDirectory(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")
	home, cwd, env := sourceCodexFixture(t, sourceCodexProvider)
	other := t.TempDir()
	writeCodexFile(t, filepath.Join(other, ".codex", "config.toml"), strings.ReplaceAll(sourceCodexProvider, "https://gw.example.com/v1", "https://api.openai.com/v1"))
	input := []string{"codex", "app-server"}
	if got, _ := modelswitch.CodexModelSource(input, append(env, "HOME="+other), cwd, home); !reflect.DeepEqual(got, input) {
		t.Fatal("used the node home instead of the launcher home")
	}
	if got, _ := modelswitch.CodexModelSource(input, append(env, "HOME="+home, "HOME="+other), cwd, home); !reflect.DeepEqual(got, input) {
		t.Fatal("injected with an ambiguous provider home")
	}
	project := t.TempDir()
	writeCodexFile(t, filepath.Join(project, ".codex", "config.toml"), "model_provider='openai'\n")
	for _, args := range [][]string{{"-C", project}, {"--cd=" + project}, {"-C" + project}} {
		input := append([]string{"codex"}, args...)
		if got, _ := modelswitch.CodexModelSource(input, env, cwd, home); !reflect.DeepEqual(got, input) {
			t.Fatal("ignored the launcher's working directory")
		}
	}
}

// A pane's shell has its engine's environment, not the node's: the node's allowlist reaches codex-start through its
// file, and personad launch through launcher.env. Once adopted, CodexModelSource injects the source as the node would.
func TestCodexModelSourceAdoptsTheNodesHosts(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "")
	home, cwd, env := sourceCodexFixture(t, sourceCodexProvider)
	if argv, _ := modelswitch.CodexModelSource([]string{"codex"}, env, cwd, home); len(argv) != 1 {
		t.Fatalf("injected without an allowlist: %q", argv)
	}
	if got := modelswitch.AdoptSourceHosts("  "); got != "" || os.Getenv(modelhttp.SourceHostsEnv) != "" {
		t.Fatalf("an empty allowlist was adopted: %q", got)
	}
	if got := modelswitch.AdoptSourceHosts(" *.example.com "); got != modelhttp.SourceHostsEnv+"=*.example.com" {
		t.Fatalf("adopted %q", got)
	}
	argv, outEnv := modelswitch.CodexModelSource([]string{"codex"}, env, cwd, home)
	cfg, err := modelhttp.CodexConfig(argv, outEnv, cwd, home)
	if err != nil {
		t.Fatal(err)
	}
	bindings := cfg["model_providers"].(map[string]any)["custom"].(map[string]any)["env_http_headers"].(map[string]any)
	for name, value := range map[string]string{modelhttp.RoleHeader: "task_agent", modelhttp.TodoHeader: "todo_123"} {
		variable, _ := bindings[name].(string)
		if modelhttp.CodexEnvValue(outEnv, variable) != value {
			t.Fatalf("header %s not injected after adopting the allowlist: %v", name, bindings)
		}
	}
}

// The node writes its allowlist into a start that carries a source, and only into one.
func TestSourceHostsForAStart(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "gw.example.com")
	if got := modelswitch.SourceHostsFor(modelhttp.Source{Role: "task_agent", Todo: "todo_1"}); got != "gw.example.com" {
		t.Fatalf("with a source: %q", got)
	}
	if got := modelswitch.SourceHostsFor(modelhttp.Source{}); got != "" {
		t.Fatalf("without a source: %q", got)
	}
	t.Setenv(modelhttp.SourceHostsEnv, "")
	if got := modelswitch.SourceHostsFor(modelhttp.Source{Role: "task_agent"}); got != "" {
		t.Fatalf("no allowlist on the node: %q", got)
	}
}

// A provider whose id is no bare key cannot be named in a -c key Codex reads: it gets no source headers rather than a
// provider of its own that has no name.
func TestCodexModelSourceSkipsAProviderCodexCannotName(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")
	config := strings.ReplaceAll(strings.ReplaceAll(sourceCodexProvider, `model_provider = "custom"`, `model_provider = "gw.custom"`),
		"[model_providers.custom]", `[model_providers."gw.custom"]`)
	home, cwd, env := sourceCodexFixture(t, config)
	input := []string{"codex", "app-server"}
	if got, gotEnv := modelswitch.CodexModelSource(input, env, cwd, home); !reflect.DeepEqual(got, input) || !reflect.DeepEqual(gotEnv, env) {
		t.Fatalf("injected for a provider Codex cannot name: %q", got)
	}
	for _, key := range []string{"custom", "persona-launcher", "a_b-9"} {
		if !modelswitch.CodexBareKey(key) {
			t.Fatalf("%q is a bare key", key)
		}
	}
	for _, key := range []string{"", "gw.custom", `"custom"`, "a b"} {
		if modelswitch.CodexBareKey(key) {
			t.Fatalf("%q is no bare key", key)
		}
	}
}
