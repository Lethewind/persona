//go:build !node_shard || node_agy

package node

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/agentexec/agy/agygeminidir"
	"github.com/nwverse/persona/server/internal/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/proto"
)

// An agy the node starts from the login session stays on the token file other agy sessions use: saving a token to
// the OS keyring would make agy delete that file (#19904).

// agyTokenHome is a HOME whose agy data directory holds a token file when token is true.
func agyTokenHome(t *testing.T, token bool) (home, dataDir string) {
	t.Helper()
	home = t.TempDir()
	dataDir = filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if token {
		if err := os.WriteFile(filepath.Join(dataDir, "antigravity-oauth-token"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home, dataDir
}

func fileSignInValues(env []string) []string {
	var out []string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, agy.FileSignInEnv+"="); ok {
			out = append(out, v)
		}
	}
	return out
}

// TestAgyKeepsFileSignIn moved to agentexec/agy/signin_files_test.go (W6-5 #33387).

// agyTokenIso is a model.run folder whose data directory links a token file when token is true.
func agyTokenIso(t *testing.T, token, byFlag bool) agygeminidir.Isolation {
	t.Helper()
	_, data := agyTokenHome(t, token)
	iso, err := agygeminidir.Prepare(t.TempDir(), data, "", agy.SignInFiles, byFlag)
	if err != nil {
		t.Fatal(err)
	}
	return iso
}

func TestAgyWarmProcessEnvKeepsFileSignIn(t *testing.T) {
	withToken, without := agyTokenIso(t, true, true), agyTokenIso(t, false, false)
	base := []string{"PATH=/usr/bin", "HOME=/real-home"}
	if got := fileSignInValues(agyWarmProcessEnv(base, withToken)); !slices.Equal(got, []string{"1"}) {
		t.Errorf("isolated home with a token file: %v, want [1]", got)
	}
	if got := fileSignInValues(agyWarmProcessEnv(base, without)); len(got) != 0 {
		t.Errorf("isolated home without a token file: %v, want none", got)
	}
	explicit := append(slices.Clone(base), agy.FileSignInEnv+"=0")
	if got := fileSignInValues(agyWarmProcessEnv(explicit, withToken)); !slices.Equal(got, []string{"0"}) {
		t.Errorf("explicit value: %v, want [0]", got)
	}
	if !slices.Contains(agyWarmProcessEnv(base, withToken), "HOME=/real-home") || !slices.Contains(agyWarmProcessEnv(base, without), "HOME="+without.Home()) {
		t.Error("HOME is replaced only for an agy without the folder flag")
	}
}

func TestAgyWarmShellLauncherKeepsFileSignIn(t *testing.T) {
	t.Setenv(agy.FileSignInEnv, "")
	os.Unsetenv(agy.FileSignInEnv)
	for _, token := range []bool{true, false} {
		cmd, err := (&Node{}).buildAgyWarmCmd(proto.ModelRunParams{Launcher: "agy"}, false, modelpool.Launch{}, t.TempDir(), agyTokenIso(t, token, token))
		if err != nil {
			t.Fatal(err)
		}
		script := strings.Join(cmd.Args, " ")
		if got := strings.Contains(script, agy.FileSignInEnv+`="${`); got != token {
			t.Errorf("token file %v: script sets %s: %v\n%s", token, agy.FileSignInEnv, got, script)
		}
	}
}

func TestAgyUsageCommandKeepsFileSignIn(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	os.Unsetenv("ANTIGRAVITY_CLI_CONFIG_DIR")
	t.Setenv(agy.FileSignInEnv, "")
	os.Unsetenv(agy.FileSignInEnv)
	launcher := agyUsageLauncher{name: "agy", path: "/bin/true"}
	dir := t.TempDir()

	home, _ := agyTokenHome(t, true)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	withToken := agyUsageCommand(context.Background(), launcher, "log", dir)
	if got := fileSignInValues(withToken.Env); !slices.Equal(got, []string{"1"}) {
		t.Errorf("default data directory with a token file: %v, want [1]", got)
	}
	if runtime.GOOS != "windows" && !slices.Contains(withToken.Env, "PWD="+dir) {
		t.Errorf("an environment set for the variable must still carry PWD=%s", dir)
	}

	home, _ = agyTokenHome(t, false)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cmd := agyUsageCommand(context.Background(), launcher, "log", dir)
	if cmd.Env != nil {
		t.Errorf("without a token file the command must inherit the environment, got Env %v", fileSignInValues(cmd.Env))
	}

	_, configured := agyTokenHome(t, true)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", configured)
	if got := fileSignInValues(agyUsageCommand(context.Background(), launcher, "log", dir).Environ()); !slices.Equal(got, []string{"1"}) {
		t.Errorf("configured data directory with a token file: %v, want [1]", got)
	}
}

func TestAgyFileSignInAssignmentLetsAnExplicitValueWin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh")
	}
	_, dataDir := agyTokenHome(t, true)
	a := agy.FileSignInAssignment(dataDir)
	if a == "" {
		t.Fatal("a data directory with a token file needs the assignment")
	}
	for _, c := range []struct{ preset, want string }{{"unset " + agy.FileSignInEnv, "1"}, {agy.FileSignInEnv + "=0", "0"}, {agy.FileSignInEnv + "=", ""}} {
		out, err := exec.Command("/bin/sh", "-c", c.preset+"; export "+a+"; printf %s \"$"+agy.FileSignInEnv+"\"").Output()
		if err != nil {
			t.Fatal(err)
		}
		if string(out) != c.want {
			t.Errorf("%s: got %q, want %q", c.preset, out, c.want)
		}
	}
	_, without := agyTokenHome(t, false)
	if a := agy.FileSignInAssignment(without); a != "" {
		t.Errorf("without a token file: %q, want none", a)
	}
}

func TestAgyLauncherModelsKeepsFileSignIn(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	os.Unsetenv("ANTIGRAVITY_CLI_CONFIG_DIR")
	for _, token := range []bool{true, false} {
		home, _ := agyTokenHome(t, token)
		cmd, err := (&Node{home: home}).agentModelsCommand(context.Background(), "agy", agyAgent, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		script := strings.Join(cmd.Args, " ")
		if got := strings.Contains(script, "export "+agy.FileSignInEnv+`="${`); got != token {
			t.Errorf("token file %v: models script keeps the file sign-in: %v\n%s", token, got, script)
		}
	}
}

func TestAgyUnifiedTokenFileSupport(t *testing.T) {
	home, dataDir := agyTokenHome(t, false)
	unifiedPath := filepath.Join(dataDir, agy.UnifiedTokenFile)
	sessionPath := filepath.Join(dataDir, agy.UnifiedSessionFile)
	legacyPath := filepath.Join(dataDir, agy.LegacyTokenFile)

	unifiedJSON := `{"id_token_email":"unified@example.com","unified":true,"token":{"access_token":"at-u","refresh_token":"rt-u"}}`
	legacyJSON := `{"id_token_email":"legacy@example.com","token":{"access_token":"at-l","refresh_token":"rt-l"}}`

	// Unified token without session marker is inactive in agy 1.5.31.
	if err := os.WriteFile(unifiedPath, []byte(unifiedJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if agy.KeepsFileSignIn(nil, dataDir) {
		t.Fatal("unified token without session marker must not activate file sign-in")
	}
	if _, _, exists := agy.ReadTokenFileState(legacyPath); exists {
		t.Fatal("unified token without session marker must not resolve as active")
	}

	// Adding the session marker activates antigravity-oauth-token-unified.
	if err := os.WriteFile(sessionPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !agy.KeepsFileSignIn(nil, dataDir) {
		t.Fatal("unified token + session marker must keep agy on file storage")
	}
	wantUnified := agy.SignInIdentity(unifiedJSON)
	if id, valid, exists := agy.ReadTokenFileState(legacyPath); !exists || !valid || id != wantUnified {
		t.Fatalf("readAgyTokenFileState(unified) = (%q, %v, %v), want (%q, true, true)", id, valid, exists, wantUnified)
	}

	// Unified + session takes precedence over legacy when both exist.
	if err := os.WriteFile(legacyPath, []byte(legacyJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if id, valid, exists := agy.ReadTokenFileState(legacyPath); !exists || !valid || id != wantUnified {
		t.Fatalf("readAgyTokenFileState(both) = (%q, %v, %v), want (%q, true, true)", id, valid, exists, wantUnified)
	}

	// The model.run folder links both unified files so agy 1.5.31 reads them.
	n := &Node{home: home}
	for _, byFlag := range []bool{false, true} {
		iso, err := agygeminidir.Prepare(t.TempDir(), dataDir, home, agy.SignInFiles, byFlag)
		for _, name := range []string{agy.UnifiedTokenFile, agy.UnifiedSessionFile} {
			if _, statErr := os.Stat(filepath.Join(iso.DataDir(), name)); err != nil || statErr != nil {
				t.Errorf("flag=%v: missing %s in the model.run folder: %v %v", byFlag, name, err, statErr)
			}
		}
	}

	// Secret and path guards protect unified token files just like the legacy file.
	for _, name := range []string{agy.UnifiedTokenFile, agy.UnifiedSessionFile} {
		p := filepath.Join(dataDir, name)
		if !n.agentSecret(p) {
			t.Errorf("agentSecret(%s) = false, want true", name)
		}
		if err := n.offLimits(p); err == nil {
			t.Errorf("offLimits(%s) = nil, want error", name)
		}
	}
	denyEntries := n.inboxSecretDenyEntries(true)
	for _, name := range []string{agy.UnifiedTokenFile, agy.UnifiedSessionFile} {
		want := filepath.Join(dataDir, name)
		if !slices.ContainsFunc(denyEntries, func(e inboxSecretEntry) bool { return e.path == want }) {
			t.Errorf("inboxSecretDenyEntries missing %s", want)
		}
	}
}
