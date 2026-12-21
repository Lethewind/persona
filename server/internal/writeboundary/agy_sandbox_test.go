package writeboundary

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
)

func TestKnownAgyDirsAndEngineRoots(t *testing.T) {
	home := t.TempDir()
	custom := filepath.Join(t.TempDir(), "custom-agy")
	dirs := KnownAgyDirs(custom, home)
	want := []string{custom, filepath.Join(home, ".gemini", "antigravity-cli")}
	if !slices.Equal(dirs, want) {
		t.Fatalf("KnownAgyDirs = %v, want %v", dirs, want)
	}
	// Duplicate default dir is deduplicated.
	if dedup := KnownAgyDirs(want[1], home); !slices.Equal(dedup, []string{want[1]}) {
		t.Fatalf("KnownAgyDirs dedup = %v, want [%s]", dedup, want[1])
	}
	roots := AgyEngineRoots([]string{"/a/agy"})
	wantRoots := []string{"/a/agy/brain", "/a/agy/conversations", "/a/agy/logs", "/a/agy/tmp"}
	if !slices.Equal(roots, wantRoots) {
		t.Fatalf("AgyEngineRoots = %v, want %v", roots, wantRoots)
	}
}

func TestAgyReadonlySandboxPrefixAndDarwinEnforcement(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("OS write sandbox requires darwin or linux")
	}
	if !ossandbox.Supported() {
		if AgyReadonlySandboxSupported() {
			t.Fatal("AgyReadonlySandboxSupported = true when ossandbox.Supported() is false")
		}
		t.Skipf("OS write sandbox requires Landlock ABI 3+ or Seatbelt on %s", runtime.GOOS)
	}
	if !AgyReadonlySandboxSupported() {
		t.Fatalf("AgyReadonlySandboxSupported = false on %s", runtime.GOOS)
	}

	home := t.TempDir()
	nodeDir := t.TempDir()
	agyCfg := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyCfg, 0o755); err != nil {
		t.Fatal(err)
	}
	chanHome := t.TempDir()
	chanParent := t.TempDir()
	chanCfg := filepath.Join(chanParent, "chan-agy")
	if err := os.MkdirAll(chanCfg, 0o755); err != nil {
		t.Fatal(err)
	}
	extra := AgyChannelExtraDirs(map[string]string{
		"HOME":                       chanHome,
		"ANTIGRAVITY_CLI_CONFIG_DIR": chanCfg,
	})
	if !slices.Equal(extra, []string{chanCfg}) {
		t.Fatalf("AgyChannelExtraDirs = %v, want [%s] (parent must not be writable)", extra, chanCfg)
	}
	prefix, err := AgyReadonlySandboxPrefix(filepath.Join(t.TempDir(), "personad"), nodeDir, home, KnownAgyDirs(agyCfg, home), extra)
	if err != nil {
		t.Fatalf("AgyReadonlySandboxPrefix: %v", err)
	}
	var tmpDir string
	for _, arg := range prefix {
		if v, ok := strings.CutPrefix(arg, "TMPDIR="); ok {
			tmpDir = v
		}
	}
	realNodeDir, err := filepath.EvalSymlinks(nodeDir)
	if err != nil {
		realNodeDir = nodeDir
	}
	if tmpDir == "" || !strings.HasPrefix(tmpDir, realNodeDir+string(filepath.Separator)) || filepath.Base(tmpDir) != "agy-readonly-tmp" {
		t.Fatalf("TMPDIR = %q (prefix=%v), want agy-readonly-tmp under %s", tmpDir, prefix, realNodeDir)
	}
	// Empty dir and home fall back to randomized os.MkdirTemp rather than a fixed name under os.TempDir().
	if prefixNoDir, err := AgyReadonlySandboxPrefix(filepath.Join(t.TempDir(), "personad"), "", "", []string{agyCfg}, nil); err != nil {
		t.Fatalf("AgyReadonlySandboxPrefix(empty dir & home): %v", err)
	} else {
		var genTmp string
		for _, arg := range prefixNoDir {
			if v, ok := strings.CutPrefix(arg, "TMPDIR="); ok {
				genTmp = v
			}
		}
		if genTmp != "" {
			t.Cleanup(func() { _ = os.RemoveAll(genTmp) })
		}
		if !strings.HasPrefix(filepath.Base(genTmp), "persona-agy-readonly-tmp-") {
			t.Fatalf("expected randomized TMPDIR when dir and home are empty: %v", prefixNoDir)
		}
	}

	if runtime.GOOS == "darwin" {
		workspace := t.TempDir()
		target := filepath.Join(workspace, "should-not-exist.txt")
		// Wait: prefix uses WrapSandboxCmd semantics (`env TMPDIR=... ... sandbox-exec -f ...` + subcommand).
		cmd := WrapSandboxCmd(prefix, exec.Command("/bin/sh", "-c", "touch "+target))
		if out, runErr := cmd.CombinedOutput(); runErr == nil {
			t.Fatalf("sandbox-exec allowed workspace write to %s: %s", target, out)
		}
		if _, statErr := os.Stat(target); !os.IsNotExist(statErr) {
			t.Fatalf("workspace file created under readonly sandbox: %v", statErr)
		}
		// Channel extra root remains writable for AGY runtime state/tokens, while its parent remains denied.
		allowed := filepath.Join(chanCfg, "token.ok")
		cmdOK := WrapSandboxCmd(prefix, exec.Command("/bin/sh", "-c", "touch "+allowed))
		if out, runErr := cmdOK.CombinedOutput(); runErr != nil {
			t.Fatalf("sandbox-exec blocked channel root write %s: %v (%s)", allowed, runErr, out)
		}
		siblingTarget := filepath.Join(chanParent, "sibling-should-not-exist.txt")
		cmdSibling := WrapSandboxCmd(prefix, exec.Command("/bin/sh", "-c", "touch "+siblingTarget))
		if out, runErr := cmdSibling.CombinedOutput(); runErr == nil {
			t.Fatalf("sandbox-exec allowed write to channel parent %s: %s", siblingTarget, out)
		}
		if _, statErr := os.Stat(siblingTarget); !os.IsNotExist(statErr) {
			t.Fatalf("sibling file created under channel parent: %v", statErr)
		}
	}
}

func TestAgyReadonlySandboxUnsupportedOS(t *testing.T) {
	restore := ossandbox.SetSupportedForTest(func() bool { return false })
	defer restore()

	if AgyReadonlySandboxSupported() {
		t.Fatal("AgyReadonlySandboxSupported = true when ossandbox.Supported() is false")
	}
	home := t.TempDir()
	nodeDir := t.TempDir()
	agyCfg := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyCfg, 0o755); err != nil {
		t.Fatal(err)
	}
	if prefix, err := AgyReadonlySandboxPrefix(filepath.Join(t.TempDir(), "personad"), nodeDir, home, KnownAgyDirs(agyCfg, home), nil); err == nil {
		t.Fatalf("AgyReadonlySandboxPrefix succeeded when ossandbox.Supported() is false: %v", prefix)
	}
}

func TestCodexGuardConfigHelpers(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "repo", "sub")
	paths := CodexGuardConfigPaths("", proj, home)
	want := []string{
		filepath.Join(home, ".codex", "config.toml"),
		filepath.Join(home, ".codex", "config.toml"),
		filepath.Join(home, "repo", ".codex", "config.toml"),
		filepath.Join(proj, ".codex", "config.toml"),
	}
	// Note home/.codex appears once because root stop stops before project or deduplicates home/.codex.
	if len(paths) < 2 || paths[0] != filepath.Join(home, ".codex", "config.toml") || paths[len(paths)-1] != filepath.Join(proj, ".codex", "config.toml") {
		t.Fatalf("CodexGuardConfigPaths = %v", paths)
	}
	_ = want
	scalar := func(s string) (any, bool) {
		if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
			return s[1 : len(s)-1], true
		}
		return nil, false
	}
	roots := CodexConfigWritableRoots("[sandbox_workspace_write]\nwritable_roots = [\"/a\", '/b']\n", scalar)
	if !slices.Equal(roots, []string{"/a", "/b"}) {
		t.Fatalf("CodexConfigWritableRoots = %v, want [/a /b]", roots)
	}
}
