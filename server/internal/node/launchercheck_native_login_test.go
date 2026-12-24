//go:build !node_shard || node_launcher

package node

import (
	"context"
	"encoding/base64"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func TestNativeLoginPrecheckClaudeSkipsModelRequestWhenSignedOut(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "claude-model-called")
	fakeClaudeHome(t, `
if [ "$1" = "--version" ]; then echo "2.1.50 (Claude Code)"; exit 0; fi
for arg in "$@"; do [ "$arg" = "auth" ] && { printf '{"loggedIn":false,"authMethod":"none"}\n'; exit 1; }; done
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
// config's own whose key an auth command gives per request it asks too (#32720).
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
			home := fakeModelRunCLIHome(t, "codex", "codex", "[ \"$1 $2\" = \"login status\" ] && { "+c.loginStatus+"; }\ntouch \""+marker+"\"\necho OK\n")
			config := filepath.Join(home, ".codex", "config.toml")
			if os.MkdirAll(filepath.Dir(config), 0o700) != nil || os.WriteFile(config, []byte(c.config), 0o600) != nil {
				t.Fatal("writing config.toml")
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
	t.Setenv(agy.FileSignInEnv, "")
	_ = os.Unsetenv(agy.FileSignInEnv)
	marker := filepath.Join(t.TempDir(), "agy-model-called")
	home := fakeModelRunCLIHome(t, "agy", "agy", "touch \""+marker+"\"\necho OK\n")
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), state: newState(), logger: log.New(io.Discard, "", 0)}
	prevNodeOS, prevAgyOS, prevProg, prevKC := agyRuntimeGOOS, agy.RuntimeGOOS, agy.KeychainProgram, agy.KeychainStampFn
	t.Cleanup(func() {
		agyRuntimeGOOS, agy.RuntimeGOOS, agy.KeychainProgram, agy.KeychainStampFn = prevNodeOS, prevAgyOS, prevProg, prevKC
	})
	// 1. Linux and Windows without a token file fail open to the real probe (#19638).
	for _, goos := range []string{"linux", "windows"} {
		agyRuntimeGOOS = goos
		if res := n.launcherCheck(context.Background(), "agy"); !res.OK || res.NotLoggedIn || res.Agent != agyAgent {
			t.Fatalf("%s missing token file: got %+v, want OK", goos, res)
		}
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("%s missing token file: real probe did not run: %v", goos, err)
		}
		_ = os.Remove(marker)
	}

	// 2. macOS missing token file + keychain:none -> NotLoggedIn with zero CLI invocation.
	agyRuntimeGOOS = "darwin"
	agy.KeychainStampFn = func() string { return "keychain:none" }
	if res := n.launcherCheck(context.Background(), "agy"); res.OK || !res.NotLoggedIn {
		t.Fatalf("darwin missing file + keychain:none: got %+v, want NotLoggedIn=true", res)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("agy precheck still invoked agy CLI")
	}

	// 3. macOS missing token file + valid keychain item -> proceeds to probe.
	agy.KeychainStampFn = func() string { return "keychain:20261130000000Z:20261130010000Z" }
	if res := n.launcherCheck(context.Background(), "agy"); !res.OK || res.NotLoggedIn {
		t.Fatalf("darwin with keychain login: got %+v, want OK", res)
	}
	_ = os.Remove(marker)

	// 4. Real agy.KeychainStamp end-to-end with agy 1.6.4 antigravity-unified keychain item and unified-session marker.
	if runtime.GOOS != "windows" {
		kcDir := t.TempDir()
		script := "#!/bin/sh\nf=\"" + kcDir + "/$5\"; [ -f \"$f\" ] || exit 44\n" +
			"[ \"$6\" = -w ] && { sed -n 2p \"$f\"; exit 0; }\n" +
			"printf '    \"cdat\"<timedate>=0x00  \"20261224010000Z\\\\000\"\\n    \"mdat\"<timedate>=0x00  \"%s\\\\000\"\\n' \"$(sed -n 1p \"$f\")\"\n"
		sec := fakeexe.Write(t, filepath.Join(kcDir, "security"), script)
		agy.RuntimeGOOS, agy.KeychainProgram, agy.KeychainStampFn = "darwin", sec, agy.KeychainStamp
		tok := agy.KeyringPrefix + base64.StdEncoding.EncodeToString([]byte(`{"token":{"access_token":"at-1","refresh_token":"rt-unified"},"id_token_email":"unified@example.com"}`))
		uFile := filepath.Join(kcDir, agy.KeychainUnifiedAccount)
		_ = os.MkdirAll(filepath.Join(home, ".gemini"), 0o700)
		_ = os.WriteFile(filepath.Join(home, ".gemini", agy.KeychainUnifiedSessionFile), nil, 0o600)
		_ = os.WriteFile(uFile, []byte("20261224010000Z\n"+tok+"\n"), 0o600)
		if res := n.launcherCheck(context.Background(), "agy"); !res.OK || res.NotLoggedIn {
			t.Fatalf("darwin unified keychain: got %+v, want OK", res)
		}
		_ = os.Remove(marker)
		if got, want := n.runtimeQuotaScope(agyRuntimeID, agyAgent), proto.RuntimeAccountQuotaScope(agyRuntimeID, agyAgent, "account:0874dfa7001863c8:c9ea13ed7e57649b"); got != want {
			t.Fatalf("unified runtimeQuotaScope = %q, want %q", got, want)
		}
		if view, err := n.agyProfilesView(); err != nil || len(view.Profiles) == 0 || view.Profiles[0].SignedIn != proto.BoolTrue || view.Profiles[0].IsolationMode != "keychain" {
			t.Fatalf("unified agyProfilesView = (%+v, %v)", view, err)
		}
		_ = os.Remove(uFile)
		if res := n.launcherCheck(context.Background(), "agy"); res.OK || !res.NotLoggedIn {
			t.Fatalf("darwin both keychain accounts missing: got %+v, want NotLoggedIn=true", res)
		}
	}

	// 5. Linux legacy token file and macOS unified token file pair both proceed to probe.
	agyCfgDir := filepath.Join(home, ".gemini", "antigravity-cli")
	_ = os.MkdirAll(agyCfgDir, 0o700)
	_ = os.WriteFile(filepath.Join(agyCfgDir, "antigravity-oauth-token"), []byte("oauth-token-value"), 0o600)
	agyRuntimeGOOS = "linux"
	if res := n.launcherCheck(context.Background(), "agy"); !res.OK || res.NotLoggedIn {
		t.Fatalf("linux with token file: got %+v, want OK", res)
	}
	_ = os.Remove(filepath.Join(agyCfgDir, "antigravity-oauth-token"))
	_ = os.WriteFile(filepath.Join(agyCfgDir, agy.UnifiedTokenFile), []byte("unified-oauth-token"), 0o600)
	_ = os.WriteFile(filepath.Join(agyCfgDir, agy.UnifiedSessionFile), nil, 0o600)
	agyRuntimeGOOS, agy.KeychainStampFn = "darwin", func() string { return "keychain:none" }
	if res := n.launcherCheck(context.Background(), "agy"); !res.OK || res.NotLoggedIn {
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
