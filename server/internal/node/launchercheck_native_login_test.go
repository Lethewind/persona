//go:build !node_shard || node_launcher

package node

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestNativeLoginPrecheckClaudeSkipsModelRequestWhenSignedOut(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "claude-model-called")
	fakeClaudeHome(t, `
if [ "$1" = "--version" ]; then
  echo "2.1.50 (Claude Code)"
  exit 0
fi
for arg in "$@"; do
  if [ "$arg" = "auth" ]; then
    printf '{"loggedIn":false,"authMethod":"none"}\n'
    exit 1
  fi
done
touch "`+marker+`"
printf '{"type":"result","subtype":"success","is_error":false,"result":"ok"}\n'
`)
	home := os.Getenv("HOME")
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), state: newState(), logger: log.New(io.Discard, "", 0)}
	res := n.launcherCheck(context.Background(), "claude")
	if res.OK || !res.NotLoggedIn || res.Agent != "claude" {
		t.Fatalf("expected NotLoggedIn=true for signed-out native claude, got %+v", res)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("native claude precheck still invoked CLI model request (marker exists)")
	}
}

// Signed out, the codex pre-check answers without asking the model; signed in, it asks. On a model provider of the
// config's own whose key an auth command gives per request it asks too: with no auth.json there, `codex login status`
// exits 1 all the same, which is no sign-out (#32720).
func TestNativeLoginPrecheckCodex(t *testing.T) {
	const ownProvider = "model_provider = \"custom\"\n\n[model_providers.custom]\nname = \"Custom\"\nbase_url = \"https://models.example/v1\"\n\n[model_providers.custom.auth]\ncommand = \"print-token\"\n"
	for _, c := range []struct {
		name, loginStatus, config string
		signedOut                 bool
	}{
		{"signed out", `echo "Not logged in" >&2; exit 1`, "", true},
		{"signed in", `echo "Logged in"; exit 0`, "", false},
		{"own provider", `echo "Not logged in" >&2; exit 1`, ownProvider, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "codex-model-called")
			home := fakeModelRunCLIHome(t, "codex", "codex", `[ "$1 $2" = "login status" ] && { `+c.loginStatus+`; }
touch "`+marker+`"
echo OK
`)
			config := filepath.Join(home, ".codex", "config.toml")
			if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil || os.WriteFile(config, []byte(c.config), 0o600) != nil {
				t.Fatal("writing config.toml:", err)
			}
			n := &Node{home: home, dir: filepath.Join(home, ".persona"), state: newState(), logger: log.New(io.Discard, "", 0)}
			res := n.launcherCheck(context.Background(), "codex")
			if _, err := os.Stat(marker); res.Agent != "codex" || res.NotLoggedIn != c.signedOut || res.OK == c.signedOut || os.IsNotExist(err) != c.signedOut {
				t.Fatalf("got %+v (model asked: %v), want signed out: %v", res, err == nil, c.signedOut)
			}
		})
	}
}

func TestNativeLoginPrecheckAgyTokenFileAndKeychain(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")

	marker := filepath.Join(t.TempDir(), "agy-model-called")
	home := fakeModelRunCLIHome(t, "agy", "agy", `
touch "`+marker+`"
echo "OK"
`)
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), state: newState(), logger: log.New(io.Discard, "", 0)}

	// 1. Linux and Windows (no token file) -> proceeds to probe: agy keeps a sign-in there in the system keyring, which
	// the precheck cannot read, so a missing file proves nothing (#19638).
	prevOS := agyRuntimeGOOS
	t.Cleanup(func() { agyRuntimeGOOS = prevOS })
	for _, goos := range []string{"linux", "windows"} {
		agyRuntimeGOOS = goos
		res := n.launcherCheck(context.Background(), "agy")
		if !res.OK || res.NotLoggedIn || res.Agent != agyAgent {
			t.Fatalf("%s missing token file: got %+v, want OK from the real probe", goos, res)
		}
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("%s missing token file: the real probe did not run: %v", goos, err)
		}
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
	}

	// 2. macOS with missing token file AND keychain:none -> NotLoggedIn: true, zero CLI invocation.
	prevKC := agy.KeychainStampFn
	t.Cleanup(func() { agy.KeychainStampFn = prevKC })
	agyRuntimeGOOS = "darwin"
	agy.KeychainStampFn = func() string { return "keychain:none" }
	res := n.launcherCheck(context.Background(), "agy")
	if res.OK || !res.NotLoggedIn {
		t.Fatalf("darwin missing file + keychain:none: got %+v, want NotLoggedIn=true", res)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("agy precheck still invoked agy CLI")
	}

	// 3. macOS with missing token file BUT valid keychain item -> proceeds to probe.
	agy.KeychainStampFn = func() string { return "keychain:20261130000000Z:20261130010000Z" }
	res = n.launcherCheck(context.Background(), "agy")
	if !res.OK || res.NotLoggedIn {
		t.Fatalf("darwin with keychain login: got %+v, want OK", res)
	}

	// 4. Linux with token file present -> proceeds to probe.
	agyRuntimeGOOS = "linux"
	agyCfgDir := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyCfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agyCfgDir, "antigravity-oauth-token"), []byte("oauth-token-value"), 0o600); err != nil {
		t.Fatal(err)
	}
	res = n.launcherCheck(context.Background(), "agy")
	if !res.OK || res.NotLoggedIn {
		t.Fatalf("linux with token file: got %+v, want OK", res)
	}

	// 5. macOS with keychain:none BUT unified token pair -> proceeds to probe.
	if err := os.Remove(filepath.Join(agyCfgDir, "antigravity-oauth-token")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agyCfgDir, agy.UnifiedTokenFile), []byte("unified-oauth-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agyCfgDir, agy.UnifiedSessionFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	agyRuntimeGOOS = "darwin"
	agy.KeychainStampFn = func() string { return "keychain:none" }
	res = n.launcherCheck(context.Background(), "agy")
	if !res.OK || res.NotLoggedIn {
		t.Fatalf("darwin with unified token file + keychain:none: got %+v, want OK", res)
	}
}

func TestManagedLauncherNeverHitsNativeLoginPrecheck(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), state: newState(), logger: log.New(io.Discard, "", 0)}
	n.setManaged([]proto.ManagedLauncher{{Name: "claude", BaseURL: "https://gw.example", APIKey: "k"}})
	if _, done := n.nativeLoginPrecheck(context.Background(), "claude", launcherCheckOpts{}); done {
		t.Fatal("managed launcher overriding name 'claude' must never short-circuit native login precheck")
	}
}
