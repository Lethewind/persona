package modelhttp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSetOverrideRejectsMalformedTOMLKeysWithoutHanging(t *testing.T) {
	malformed := []struct {
		name string
		raw  string
	}{
		{name: "comment key", raw: "#comment=value"},
		{name: "indented comment key", raw: "   # comment=1"},
		{name: "table header with comment key", raw: "[tbl]\n#comment=1"},
		{name: "multiple table headers", raw: "[a]\n[b]\nc=1"},
		{name: "multiline table header key", raw: "[a]\nb=1"},
	}

	runBounded := func(t *testing.T, label string, fn func() error) {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			done <- fn()
		}()
		timer := time.NewTimer(250 * time.Millisecond)
		defer timer.Stop()
		select {
		case err := <-done:
			if err == nil {
				t.Fatalf("%s: expected error, got nil", label)
			}
		case <-timer.C:
			t.Fatalf("%s: hung in infinite loop", label)
		}
	}

	for _, tc := range malformed {
		t.Run("SetCodexOverride/"+tc.name, func(t *testing.T) {
			cfg := map[string]any{}
			runBounded(t, "SetCodexOverride("+tc.raw+")", func() error {
				return SetCodexOverride(cfg, tc.raw)
			})
			if len(cfg) != 0 {
				t.Fatalf("config mutated on invalid override %q: %v", tc.raw, cfg)
			}
		})
		t.Run("SetDottedOverride/"+tc.name, func(t *testing.T) {
			cfg := CodexConfigTree{}
			runBounded(t, "SetDottedOverride("+tc.raw+")", func() error {
				return SetDottedOverride(cfg, tc.raw)
			})
			if len(cfg) != 0 {
				t.Fatalf("config tree mutated on invalid override %q: %v", tc.raw, cfg)
			}
		})
	}

	t.Run("nil destination map returns error", func(t *testing.T) {
		if err := SetCodexOverride(nil, "model_provider=custom"); err == nil {
			t.Fatal("SetCodexOverride(nil, ...) = nil, want error")
		}
		if err := SetDottedOverride(nil, "model_provider=custom"); err == nil {
			t.Fatal("SetDottedOverride(nil, ...) = nil, want error")
		}
	})

	t.Run("valid dotted and quoted keys still apply", func(t *testing.T) {
		cfg := map[string]any{}
		if err := SetCodexOverride(cfg, `model_providers."provider.name".base_url="https://gw.example.com"`); err != nil {
			t.Fatalf("SetCodexOverride valid key: %v", err)
		}
		providers, _ := cfg["model_providers"].(map[string]any)
		prov, _ := providers["provider.name"].(map[string]any)
		if got, _ := prov["base_url"].(string); got != "https://gw.example.com" {
			t.Fatalf("base_url = %q, want https://gw.example.com", got)
		}

		tree := CodexConfigTree{}
		if err := SetDottedOverride(tree, `model_providers."provider.name".base_url="https://gw.example.com"`); err != nil {
			t.Fatalf("SetDottedOverride valid key: %v", err)
		}
		if got, _ := tree.Tree("model_providers").Tree("provider.name")["base_url"].(string); got != "https://gw.example.com" {
			t.Fatalf("tree base_url = %q, want https://gw.example.com", got)
		}
	})
}

func TestCodexConfigSkipsOtherValueFlagArguments(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "config.toml"), []byte("model_provider = \"custom\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(cwd, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		argv []string
	}{
		{name: "-m value starting with -c", argv: []string{"codex", "-m", "-claude"}},
		{name: "--model value starting with -p", argv: []string{"codex", "--model", "-preview"}},
		{name: "-o value literally -p", argv: []string{"codex", "-o", "-p", "nonexistent-profile"}},
		{name: "-o value literally -c", argv: []string{"codex", "-o", "-c", "model_provider=other"}},
		{name: "--output-last-message starting with -p", argv: []string{"codex", "--output-last-message", "-prod.txt"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := CodexConfig(tc.argv, nil, cwd, home)
			if err != nil {
				t.Fatalf("CodexConfig(%v) error = %v, want nil", tc.argv, err)
			}
			if got, _ := cfg["model_provider"].(string); got != "custom" {
				t.Fatalf("model_provider = %q, want custom", got)
			}
		})
	}

	for _, compact := range [][]string{{"codex", "-pother"}, {"codex", "-cmodel_provider=other"}} {
		if _, err := CodexConfig(compact, nil, cwd, home); err == nil || !strings.Contains(err.Error(), "compact provider options") {
			t.Fatalf("CodexConfig(%v) error = %v, want compact provider options error", compact, err)
		}
	}
}

func TestCodexConfigRecognizesSymlinkedAndUncleanCodexHome(t *testing.T) {
	base := t.TempDir()
	realHome := filepath.Join(base, "real-home")
	subDir := filepath.Join(realHome, "work")
	if err := os.MkdirAll(filepath.Join(realHome, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realHome, ".codex", "config.toml"), []byte("model_provider = \"custom\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkHome := filepath.Join(base, "link-home")
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	t.Run("cwd equals symlinked home", func(t *testing.T) {
		cfg, err := CodexConfig([]string{"codex"}, nil, linkHome, linkHome)
		if err != nil {
			t.Fatalf("CodexConfig under symlinked home error = %v, want nil", err)
		}
		if got, _ := cfg["model_provider"].(string); got != "custom" {
			t.Fatalf("model_provider = %q, want custom", got)
		}
	})

	t.Run("cwd inside symlinked home without git boundary", func(t *testing.T) {
		cfg, err := CodexConfig([]string{"codex"}, nil, filepath.Join(linkHome, "work"), linkHome)
		if err != nil {
			t.Fatalf("CodexConfig under symlinked home subdir error = %v, want nil", err)
		}
		if got, _ := cfg["model_provider"].(string); got != "custom" {
			t.Fatalf("model_provider = %q, want custom", got)
		}
	})

	t.Run("CODEX_HOME with trailing slash", func(t *testing.T) {
		env := []string{"CODEX_HOME=" + filepath.Join(realHome, ".codex") + string(filepath.Separator)}
		cfg, err := CodexConfig([]string{"codex"}, env, realHome, realHome)
		if err != nil {
			t.Fatalf("CodexConfig with trailing slash CODEX_HOME error = %v, want nil", err)
		}
		if got, _ := cfg["model_provider"].(string); got != "custom" {
			t.Fatalf("model_provider = %q, want custom", got)
		}
	})

	t.Run("distinct project codex config is still rejected", func(t *testing.T) {
		project := filepath.Join(base, "project")
		if err := os.MkdirAll(filepath.Join(project, ".codex"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(project, ".codex", "config.toml"), []byte("model_provider = \"openai\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := CodexConfig([]string{"codex"}, nil, project, realHome); err == nil || !strings.Contains(err.Error(), "project provider trust") {
			t.Fatalf("CodexConfig with distinct project config error = %v, want project provider trust error", err)
		}
	})
}
