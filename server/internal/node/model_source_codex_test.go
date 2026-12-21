//go:build !node_shard || node_runtime

package node

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/pelletier/go-toml/v2"
)

// The pure Codex source-rule suites now live in agentexec/modelswitch
// (source_codex_rules_test.go). This file retains the node-coupled suites:
// the test-binary launch guard, the real zsh shell path, the codex-start
// re-exec helper, and the managed-launcher provider naming that needs the
// root-only codexProviderArgs seam.

func TestModelSourceLaunchKeepsCodexGuard(t *testing.T) {
	const childEnv = "PERSONA_TEST_SOURCE_LAUNCH_GUARD"
	if os.Getenv(childEnv) == "1" {
		err := ModelSourceLaunch([]string{"codex", "--sandbox", "workspace-write"})
		if rpcCode(err) != "codex_writable_symlink" {
			t.Fatalf("source wrapper lost the native launch guard: %v", err)
		}
		return
	}
	home, cwd, sourceEnv := sourceCodexFixture(t, sourceCodexProvider)
	if err := os.Symlink(t.TempDir(), filepath.Join(cwd, ".aws")); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, "bin")
	fake := filepath.Join(bin, "codex")
	writeFile(t, fake, "#!/bin/sh\nexit 73\n")
	if err := os.Chmod(fake, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestModelSourceLaunchKeepsCodexGuard$")
	cmd.Dir = cwd
	cmd.Env = append(withoutEnv(os.Environ(), []string{"HOME", "USERPROFILE", "CODEX_HOME", "PATH", childEnv, modelhttp.SourceHostsEnv, modelSourceEnv, modelSourceBinEnv}),
		"HOME="+home, "USERPROFILE="+home, "CODEX_HOME="+filepath.Join(home, ".codex"), "PATH="+bin,
		childEnv+"=1", modelhttp.SourceHostsEnv+"=*.example.com")
	cmd.Env = append(cmd.Env, sourceEnv...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("source launch guard: %v: %s", err, out)
	}
}

func TestCodexSourceShellRunsAfterLauncherEnvironment(t *testing.T) {
	shell, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh is not installed")
	}
	home := t.TempDir()
	out := filepath.Join(home, "seen")
	helper := filepath.Join(home, "helper")
	writeFile(t, helper, "#!/bin/sh\nprintf '%s\\n' \"$OPENAI_BASE_URL\" \"$@\" > \"$SOURCE_OUT\"\n")
	if err := os.Chmod(helper, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(home, ".zshrc"), "provider() { OPENAI_BASE_URL=https://gw.example.com command codex -c 'model_provider=custom' \"$@\"; }\n")
	cmd := exec.Command(shell, "-ic", codexShell("provider"), "persona", "-c", "features.memories=false")
	cmd.Env = []string{"HOME=" + home, "ZDOTDIR=" + home, "PATH=/usr/bin:/bin", "SOURCE_OUT=" + out, modelhttp.SourceHostsEnv + "=*.example.com", modelSourceBinEnv + "=" + helper}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("shell failed: %v: %s", err, output)
	}
	seen, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(seen) != "https://gw.example.com\nmodel-source\ncodex\n-c\nmodel_provider=custom\napp-server\n-c\nfeatures.memories=false\n" {
		t.Fatalf("final helper arguments=%s", seen)
	}
}

// codex-start hands the file's allowlist to what it runs, with the source; a pane that had none still gets it.
func TestCodexStartPassesTheNodesHosts(t *testing.T) {
	envBin, err := exec.LookPath("env")
	if err != nil {
		t.Skip("no env(1)")
	}
	for _, tc := range []struct{ name, hosts, want string }{
		{"from the file", "*.example.com", modelhttp.SourceHostsEnv + "=*.example.com"},
		{"none", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "start.json")
			source := modelhttp.Source{Role: "task_agent", Todo: "todo_1"}
			b, _ := json.Marshal(codexStartFile{Source: source, SourceHosts: tc.hosts, Argv: []string{envBin}})
			if err := os.WriteFile(file, b, 0o600); err != nil {
				t.Fatal(err)
			}
			args, _ := json.Marshal([]string{file})
			cmd := exec.Command(os.Args[0], "-test.run=^TestCodexStartHelper$")
			cmd.Env = append(withoutEnv(os.Environ(), []string{modelhttp.SourceHostsEnv}), "PERSONA_CODEX_START_HELPER=1", "PERSONA_CODEX_START_ARGS="+string(args))
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			var hosts []string
			sourced := false
			for _, kv := range strings.Split(string(out), "\n") {
				if strings.HasPrefix(kv, modelhttp.SourceHostsEnv+"=") {
					hosts = append(hosts, kv)
				}
				sourced = sourced || strings.HasPrefix(kv, modelSourceEnv+"=")
			}
			want := []string{}
			if tc.want != "" {
				want = []string{tc.want}
			}
			if !reflect.DeepEqual(append([]string{}, hosts...), want) || !sourced {
				t.Errorf("allowlist %q (source passed: %v), want %q", hosts, sourced, want)
			}
		})
	}
}

// codexReadsOverrides is the providers Codex makes of argv's -c overrides: it splits a key at every "." and takes each
// part as written, quotes and all, and parses the value as TOML.
func codexReadsOverrides(t *testing.T, argv []string) map[string]any {
	t.Helper()
	config := map[string]any{}
	for i := 1; i < len(argv); i++ {
		if argv[i] == "--" {
			break
		}
		if argv[i] != "-c" || i+1 == len(argv) {
			continue
		}
		i++
		key, value, _ := strings.Cut(argv[i], "=")
		var wrapped struct{ Value any }
		if err := toml.Unmarshal([]byte("Value="+value), &wrapped); err != nil {
			t.Fatalf("codex could not read %q: %v", argv[i], err)
		}
		parts := strings.Split(key, ".")
		current := config
		for _, part := range parts[:len(parts)-1] {
			next, _ := current[part].(map[string]any)
			if next == nil {
				next = map[string]any{}
				current[part] = next
			}
			current = next
		}
		current[parts[len(parts)-1]] = wrapped.Value
	}
	providers, _ := config["model_providers"].(map[string]any)
	return providers
}

// A managed Codex launcher's agent_start: the source headers go onto Persona's own provider, which keeps its name.
// They used to name it `model_providers."persona-launcher"`, which Codex reads as another provider with no name, and
// Codex 0.171 would not start: `provider name must not be empty`.
func TestCodexModelSourceKeepsTheLaunchersProviderNamed(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")
	home, cwd, env := sourceCodexFixture(t, "")
	launcher := []string{"OPENAI_BASE_URL=https://gw.example.com/v1", "OPENAI_API_KEY=example"}
	input := append([]string{"codex"}, codexProviderArgs(nil, launcher, "")...)
	input = append(input, "-m", "example-model", "--", "prompt")
	argv, outEnv := codexModelSource(input, append(env, launcher...), cwd, home)
	if reflect.DeepEqual(argv, input) {
		t.Fatal("no source headers for the launcher's provider")
	}
	for _, arg := range argv {
		if strings.HasPrefix(arg, `model_providers."`) {
			t.Fatalf("a quoted provider key Codex would read as another provider: %q", argv)
		}
	}
	providers := codexReadsOverrides(t, argv)
	if len(providers) != 1 {
		t.Fatalf("codex reads providers %v, want persona-launcher alone", providers)
	}
	provider, _ := providers["persona-launcher"].(map[string]any)
	if name, _ := provider["name"].(string); strings.TrimSpace(name) == "" {
		t.Fatalf("persona-launcher has no name: %v", provider)
	}
	bindings, _ := provider["env_http_headers"].(map[string]any)
	variable, _ := bindings[modelhttp.RoleHeader].(string)
	if envValue(outEnv, variable) != "task_agent" {
		t.Fatalf("the role header is not on persona-launcher: %v", bindings)
	}
	if argv[len(argv)-2] != "--" || argv[len(argv)-1] != "prompt" {
		t.Fatalf("prompt moved: %q", argv)
	}
}
