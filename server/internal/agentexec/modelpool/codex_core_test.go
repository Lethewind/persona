package modelpool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestToolFreeCatalogSanitizesModels(t *testing.T) {
	raw := []byte(`{"models":[{"slug":"gpt-x","id":"x","context_window":128000}]}`)
	got := ToolFreeCatalog(raw)
	if got == nil {
		t.Fatal("expected sanitized catalog")
	}
	text := string(got)
	for _, want := range []string{
		`"slug":"gpt-x"`,
		`"shell_type":"disabled"`,
		`"tool_mode":"direct"`,
		`"multi_agent_version":"disabled"`,
		`"apply_patch_tool_type":null`,
		`"experimental_supported_tools":[]`,
		`"supports_search_tool":false`,
		`"supports_experimental_context":false`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("catalog missing %s in %s", want, text)
		}
	}
}

func TestToolFreeCatalogRejectsEmptyOrSlugless(t *testing.T) {
	if ToolFreeCatalog([]byte(`{"models":[]}`)) != nil {
		t.Fatal("empty models must yield nil")
	}
	if ToolFreeCatalog([]byte(`{"models":[{"id":"no-slug"}]}`)) != nil {
		t.Fatal("model without slug must yield nil")
	}
	if ToolFreeCatalog([]byte(`not json`)) != nil {
		t.Fatal("invalid JSON must yield nil")
	}
}

func TestFilterCatalogEnv(t *testing.T) {
	in := []string{
		"PATH=/usr/bin", "SECRET_TOKEN=shh", "HOME=/home/u",
		"LANG=en_US.UTF-8", "HTTPS_PROXY=http://proxy", "https_proxy=http://p2",
		"SSL_CERT_FILE=/c/ca", "TMPDIR=/tmp", "SYSTEMROOT=C:\\Windows",
	}
	got := filterCatalogEnv(in)
	joined := strings.Join(got, "\n")
	for _, keep := range []string{"LANG=", "HTTPS_PROXY=", "https_proxy=", "SSL_CERT_FILE=", "TMPDIR=", "SYSTEMROOT="} {
		if !strings.Contains(joined, keep) {
			t.Errorf("expected to keep %s", keep)
		}
	}
	for _, drop := range []string{"PATH=", "SECRET_TOKEN=", "HOME="} {
		if strings.Contains(joined, drop) {
			t.Errorf("expected to drop %s", drop)
		}
	}
}

func TestCodexRunProviderRewritesArgsAndMergesProvider(t *testing.T) {
	profile := t.TempDir()
	cfg := `model_provider = "custom"

[model_providers.custom]
name = "fixture"
base_url = "https://gw.example.com/v1"
model_catalog_url = "https://catalog.example.com"
wire_api = "responses"
`
	if err := os.WriteFile(filepath.Join(profile, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"codex", "exec", "-c", "model_provider=custom", "-"}
	newArgs, config, err := CodexRunProvider(args, nil, profile)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(newArgs, " "); strings.Contains(got, "-c") {
		t.Fatalf("config overrides must be rewritten out of argv: %v", newArgs)
	}
	if !slicesEqual(newArgs, []string{"codex", "exec", "-"}) {
		t.Fatalf("argv = %v", newArgs)
	}
	if config["model_provider"] != "custom" {
		t.Fatalf("model_provider = %v", config["model_provider"])
	}
	providers, ok := config["model_providers"].(modelhttp.CodexConfigTree)
	if !ok {
		t.Fatalf("model_providers type %T", config["model_providers"])
	}
	custom, ok := providers["custom"].(modelhttp.CodexConfigTree)
	if !ok {
		t.Fatalf("custom provider %#v", providers)
	}
	if _, present := custom["model_catalog_url"]; present {
		t.Fatal("model_catalog_url must be removed from the merged provider")
	}
	if custom["base_url"] != "https://gw.example.com/v1" {
		t.Fatalf("base_url lost: %#v", custom)
	}
}

func TestCodexRunProviderInlineTableOverride(t *testing.T) {
	// A complete inline provider table replaces the file table, matching the
	// node's setSourceOverride semantics.
	args := []string{"codex", "-c", `model_providers.custom={name="fixture",base_url="https://gw.example.com/v1",wire_api="responses"}`, "-c", "model_provider=custom"}
	_, config, err := CodexRunProvider(args, nil, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	custom := config["model_providers"].(modelhttp.CodexConfigTree)["custom"].(modelhttp.CodexConfigTree)
	if custom["base_url"] != "https://gw.example.com/v1" || custom["wire_api"] != "responses" {
		t.Fatalf("inline provider not merged: %#v", custom)
	}
}

func TestCodexRunProviderErrors(t *testing.T) {
	if _, _, err := CodexRunProvider([]string{"codex", "-c"}, nil, t.TempDir()); err == nil ||
		!strings.Contains(err.Error(), "missing launcher configuration value") {
		t.Fatalf("missing value err=%v", err)
	}
	if _, _, err := CodexRunProvider([]string{"codex", "-c", "not-an-override"}, nil, t.TempDir()); err == nil ||
		!strings.Contains(err.Error(), "invalid model provider override") {
		t.Fatalf("bad override err=%v", err)
	}
}

func TestCodexRunProviderDropsIgnoreUserConfig(t *testing.T) {
	newArgs, _, err := CodexRunProvider([]string{"codex", "--ignore-user-config", "exec"}, nil, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if slicesContains(newArgs, "--ignore-user-config") {
		t.Fatalf("--ignore-user-config must be consumed: %v", newArgs)
	}
}

func TestCodexRunProviderResolvesProfilesAndOverrides(t *testing.T) {
	profileDir := t.TempDir()
	cfg := `model_provider = "unused"

[model_providers.unused]
name = "unused"
base_url = "https://unused.example.com/v1"

[model_providers.relay]
name = "relay"
base_url = "https://relay.example.com/v1"
model_catalog_url = "https://relay.example.com/models"
env_key = "RELAY_KEY"

[profiles.work]
model_provider = "relay"
model = "gpt-profile"
model_reasoning_effort = "medium"
approval_policy = "on-request"
web_search = "live"

[profiles.work.mcp_servers.bad]
command = "never"
`
	if err := os.WriteFile(filepath.Join(profileDir, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		args []string
		env  []string
	}{
		{name: "short_flag", args: []string{"codex", "-p", "work", "exec", "-"}},
		{name: "long_flag", args: []string{"codex", "--profile", "work", "exec", "-"}},
		{name: "long_equals", args: []string{"codex", "--profile=work", "exec", "-"}},
		{name: "short_attached", args: []string{"codex", "-pwork", "exec", "-"}},
		{name: "config_override_profile", args: []string{"codex", "-c", "profile=work", "exec", "-"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			newArgs, config, err := CodexRunProvider(tc.args, tc.env, profileDir)
			if err != nil {
				t.Fatalf("CodexRunProvider(%v) error = %v", tc.args, err)
			}
			if !slicesEqual(newArgs, []string{"codex", "exec", "-"}) {
				t.Fatalf("argv = %v, want [codex exec -]", newArgs)
			}
			if config["model_provider"] != "relay" {
				t.Fatalf("model_provider = %v, want relay", config["model_provider"])
			}
			if config["model"] != "gpt-profile" || config["model_reasoning_effort"] != "medium" {
				t.Fatalf("profile model/effort = (%v, %v), want (gpt-profile, medium)", config["model"], config["model_reasoning_effort"])
			}
			providers, ok := config["model_providers"].(modelhttp.CodexConfigTree)
			if !ok {
				t.Fatalf("model_providers type = %T", config["model_providers"])
			}
			relay, ok := providers["relay"].(modelhttp.CodexConfigTree)
			if !ok || relay["base_url"] != "https://relay.example.com/v1" {
				t.Fatalf("relay provider = %#v", providers)
			}
			if _, present := relay["model_catalog_url"]; present {
				t.Fatal("model_catalog_url must be removed from profile-selected provider")
			}
			for _, unsafe := range []string{"approval_policy", "web_search", "mcp_servers", "profiles", "profile"} {
				if _, present := config[unsafe]; present {
					t.Fatalf("unsafe profile key %q leaked into isolated config: %#v", unsafe, config)
				}
			}
		})
	}

	t.Run("cli_config_overrides_win_over_profile", func(t *testing.T) {
		args := []string{
			"codex", "-p", "work",
			"-c", ` model = "gpt-cli" `,
			"-c", `model_providers.relay.wire_api="responses"`,
			"exec", "-",
		}
		newArgs, config, err := CodexRunProvider(args, nil, profileDir)
		if err != nil {
			t.Fatalf("CodexRunProvider() error = %v", err)
		}
		if !slicesEqual(newArgs, []string{"codex", "exec", "-"}) {
			t.Fatalf("argv = %v", newArgs)
		}
		if config["model"] != "gpt-cli" {
			t.Fatalf("model = %v, want gpt-cli", config["model"])
		}
		relay := config["model_providers"].(modelhttp.CodexConfigTree)["relay"].(modelhttp.CodexConfigTree)
		if relay["wire_api"] != "responses" || relay["base_url"] != "https://relay.example.com/v1" {
			t.Fatalf("merged relay provider = %#v", relay)
		}
	})

	t.Run("top_level_profile_in_codex_home_config", func(t *testing.T) {
		homeDir := t.TempDir()
		homeCfg := `profile = "work"

[model_providers.relay]
name = "relay"
base_url = "https://home-relay.example.com/v1"

[profiles.work]
model_provider = "relay"
model = "gpt-home"
`
		if err := os.WriteFile(filepath.Join(homeDir, "config.toml"), []byte(homeCfg), 0o600); err != nil {
			t.Fatal(err)
		}
		_, config, err := CodexRunProvider([]string{"codex", "exec", "-"}, []string{"CODEX_HOME=" + homeDir}, homeDir)
		if err != nil {
			t.Fatalf("CodexRunProvider() error = %v", err)
		}
		if config["model_provider"] != "relay" || config["model"] != "gpt-home" {
			t.Fatalf("config = %#v", config)
		}
	})

	t.Run("missing_or_unknown_profile_errors", func(t *testing.T) {
		if _, _, err := CodexRunProvider([]string{"codex", "-p"}, nil, profileDir); err == nil {
			t.Fatal("expected error for missing -p value")
		}
		if _, _, err := CodexRunProvider([]string{"codex", "--profile="}, nil, profileDir); err == nil {
			t.Fatal("expected error for empty --profile=")
		}
		if _, _, err := CodexRunProvider([]string{"codex", "-p", "nonexistent", "exec", "-"}, nil, profileDir); err == nil {
			t.Fatal("expected error for unknown profile")
		}
	})

	t.Run("respects_double_dash_and_value_flags", func(t *testing.T) {
		args := []string{"codex", "exec", "-m", "-custom-model", "-o", "-profile", "--", "-p", "work", "-c", "not-an-override"}
		newArgs, _, err := CodexRunProvider(args, nil, profileDir)
		if err != nil {
			t.Fatalf("CodexRunProvider() unexpected error = %v", err)
		}
		if !slicesEqual(newArgs, args) {
			t.Fatalf("argv = %v, want %v", newArgs, args)
		}
	})
}

func TestChoosesProvider(t *testing.T) {
	cases := []struct {
		args []string
		want bool
	}{
		{[]string{"codex", "-c", "model_provider=custom"}, true},
		{[]string{"codex", "--config=model_provider=custom"}, true},
		{[]string{"codex", "-cmodel_provider=custom"}, true},
		{[]string{"codex", "-c", "profile=work"}, true},
		{[]string{"codex", "-c=model_provider=custom"}, true},
		{[]string{"codex", "-p", "work"}, true},
		{[]string{"codex", "--profile", "work"}, true},
		{[]string{"codex", "--oss"}, true},
		{[]string{"codex", "-c", "model=gpt-x"}, false},
		{[]string{"codex", "exec", "--", "-c", "model_provider=custom"}, false},
		{[]string{"codex", "exec"}, false},
	}
	for _, tc := range cases {
		if got := ChoosesProvider(tc.args); got != tc.want {
			t.Errorf("ChoosesProvider(%v)=%v want %v", tc.args, got, tc.want)
		}
	}
}

func TestBuildNativeCodexSpec(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "codex.exe")
	if err := os.WriteFile(exe, []byte("fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	t.Run("assignment prefix and args", func(t *testing.T) {
		spec, handled, err := BuildNativeCodexSpec([]string{"FOO=bar", exe}, []string{"exec", "-"}, []string{}, func(string) string {
			t.Fatal("onDisk should not be called when LookPath succeeds")
			return ""
		})
		if err != nil || !handled {
			t.Fatalf("handled=%v err=%v", handled, err)
		}
		if spec.Path() != exe {
			t.Fatalf("path=%q", spec.Path())
		}
		if !slicesEqual(spec.Argv(), []string{exe, "exec", "-"}) {
			t.Fatalf("argv=%v", spec.Argv())
		}
		if !slicesContains(spec.Env(), "FOO=bar") {
			t.Fatalf("env=%v", spec.Env())
		}
	})

	t.Run("unknown name not handled", func(t *testing.T) {
		other := filepath.Join(dir, "ssh.exe")
		if err := os.WriteFile(other, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, handled, err := BuildNativeCodexSpec([]string{other}, nil, nil, nil)
		if err != nil || handled {
			t.Fatalf("unknown wrapper handled=%v err=%v", handled, err)
		}
	})

	t.Run("extensionless absolute wrapper not handled", func(t *testing.T) {
		wrapper := filepath.Join(dir, "codex-wrapper")
		if err := os.WriteFile(wrapper, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, handled, err := BuildNativeCodexSpec([]string{wrapper}, nil, nil, nil)
		if err != nil || handled {
			t.Fatalf("extensionless wrapper handled=%v err=%v", handled, err)
		}
	})

	t.Run("no executable after assignments", func(t *testing.T) {
		_, handled, err := BuildNativeCodexSpec([]string{"A=1"}, nil, nil, nil)
		if !handled || err == nil || !strings.Contains(err.Error(), "no executable") {
			t.Fatalf("handled=%v err=%v", handled, err)
		}
	})

	t.Run("onDisk fallback", func(t *testing.T) {
		empty := t.TempDir()
		t.Setenv("PATH", empty)
		found := filepath.Join(t.TempDir(), "codex.exe")
		if err := os.WriteFile(found, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
		spec, handled, err := BuildNativeCodexSpec([]string{"codex"}, nil, nil, func(bin string) string {
			if bin != "codex" {
				t.Fatalf("onDisk bin=%q", bin)
			}
			return found
		})
		if err != nil || !handled || spec.Path() != found {
			t.Fatalf("spec=%+v handled=%v err=%v", spec, handled, err)
		}
	})

	t.Run("missing executable error", func(t *testing.T) {
		empty := t.TempDir()
		t.Setenv("PATH", empty)
		_, handled, err := BuildNativeCodexSpec([]string{"codex"}, nil, nil, func(string) string { return "" })
		if !handled || err == nil || !strings.Contains(err.Error(), "Codex executable not found") {
			t.Fatalf("handled=%v err=%v", handled, err)
		}
	})
}

func TestAgyModelRunAgentMarkdown(t *testing.T) {
	md := AgyModelRunAgentMarkdown("Be brief")
	if !strings.Contains(md, "name: "+AgyModelRunAgentName) || !strings.Contains(md, "Be brief") ||
		!strings.Contains(md, "tools: []") {
		t.Fatalf("markdown missing boundaries:\n%s", md)
	}
	if got := AgyModelRunAgentMarkdown("   "); !strings.Contains(got, "Respond directly to the user's request.") {
		t.Fatal("empty system prompt must get the default body")
	}
}

func TestAgyDataRootForEnvPrecedence(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	home := t.TempDir()
	altHome := t.TempDir()
	wantData := filepath.Join(altHome, ".gemini", "antigravity-cli")

	data, sourceHome := AgyDataRootForEnv([]string{"HOME=" + altHome}, home, filepath.Join(home, "fallback"))
	if sourceHome != altHome || data != wantData {
		t.Fatalf("home precedence data=%q home=%q want %q/%q", data, sourceHome, wantData, altHome)
	}

	custom := filepath.Join(t.TempDir(), "cfg")
	data, _ = AgyDataRootForEnv([]string{"HOME=" + altHome, "ANTIGRAVITY_CLI_CONFIG_DIR=" + custom}, home, "")
	if data != custom {
		t.Fatalf("explicit config dir = %q want %q", data, custom)
	}

	// Empty explicit config dir falls back to the source home default.
	data, _ = AgyDataRootForEnv([]string{"HOME=" + altHome, "ANTIGRAVITY_CLI_CONFIG_DIR="}, home, "")
	if data != wantData {
		t.Fatalf("empty config dir = %q want %q", data, wantData)
	}
}

func TestAgyIsolatedHomeNotFoundError(t *testing.T) {
	err := AgyIsolatedHomeNotFoundError("agy", "detail line")
	if err == nil || !strings.Contains(err.Error(), "agy executable not found under isolated HOME") ||
		!strings.Contains(err.Error(), "detail line") {
		t.Fatalf("err=%v", err)
	}
	if err := AgyIsolatedHomeNotFoundError("agy", ""); err == nil || !strings.Contains(err.Error(), "$HOME") {
		t.Fatalf("bare hint err=%v", err)
	}
}

func TestIsAgyColdEffortUnsupported(t *testing.T) {
	if !IsAgyColdEffortUnsupported("error: effort level 'x' is not supported for this model") {
		t.Fatal("expected effort unsupported")
	}
	if IsAgyColdEffortUnsupported("effort conflicts with model setting") {
		t.Fatal("conflict must not be classified as unsupported")
	}
	if IsAgyColdEffortUnsupported("some unrelated failure") {
		t.Fatal("no effort mention must be false")
	}
}

func TestRunAgyColdIsolatedRetryStateMachine(t *testing.T) {
	ctx := t.Context()
	var calls int
	// First attempt refuses the folder flag; the core forgets and retries by flag=false.
	refused := errSentinel("refused")
	var prepared []bool
	var forgotten int
	ans, err := RunAgyColdIsolated[int](ctx, proto.ModelRunParams{}, true, refused,
		func(byFlag bool) (int, error) {
			prepared = append(prepared, byFlag)
			return len(prepared), nil
		},
		func() { forgotten++ },
		func(iso int, includeEffort bool) (proto.ModelRunAnswer, bool, error) {
			calls++
			if calls == 1 {
				return proto.ModelRunAnswer{}, false, refused
			}
			return proto.ModelRunAnswer{Text: "ok"}, false, nil
		},
	)
	if err != nil || ans.Text != "ok" {
		t.Fatalf("ans=%+v err=%v", ans, err)
	}
	if forgotten != 1 || len(prepared) != 2 || prepared[0] != true || prepared[1] != false {
		t.Fatalf("prepared=%v forgotten=%d", prepared, forgotten)
	}
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func slicesContains(s []string, want string) bool {
	for _, v := range s {
		if v == want {
			return true
		}
	}
	return false
}

type errSentinel string

func (e errSentinel) Error() string { return string(e) }
