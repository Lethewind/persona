//go:build !node_shard || node_runtime

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/agentexec/agy/agygeminidir"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestModelRunAgyWarmManagedConfigDirAndHome(t *testing.T) {
	t.Run("ANTIGRAVITY_CLI_CONFIG_DIR", func(t *testing.T) {
		fx := setupFakeAgyWarm(t, nil)
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")

		defaultTok := `{"email":"default@example.com","refresh_token":"ref-default"}`
		if err := os.WriteFile(filepath.Join(fx.realAgy, "antigravity-oauth-token"), []byte(defaultTok), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fx.realAgy, "settings.json"), []byte(`{"customModelsConfig":{"tag":"default"}}`), 0o600); err != nil {
			t.Fatal(err)
		}

		acct2Dir := filepath.Join(t.TempDir(), "acct2-agy")
		if err := os.MkdirAll(acct2Dir, 0o700); err != nil {
			t.Fatal(err)
		}
		acct2Tok := `{"email":"acct2@example.com","refresh_token":"ref-acct2"}`
		if err := os.WriteFile(filepath.Join(acct2Dir, "antigravity-oauth-token"), []byte(acct2Tok), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(acct2Dir, "settings.json"), []byte(`{"customModelsConfig":{"tag":"acct2"}}`), 0o600); err != nil {
			t.Fatal(err)
		}

		setAgyWarmManaged(fx.node, proto.ManagedLauncher{
			Name:  "agy-acct2",
			Agent: agyAgent,
			Env:   "ANTIGRAVITY_CLI_CONFIG_DIR=" + acct2Dir,
		})

		got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{
			Launcher: "agy-acct2",
			Model:    "gemini-4-hydrogen-low",
			Prompt:   "first",
		})
		if err != nil {
			t.Fatalf("first run failed: %v", err)
		}
		if a, ok := got.(proto.ModelRunAnswer); !ok || a.Text != "warm(sys=):first" {
			t.Fatalf("unexpected first answer: %#v", got)
		}

		startups := countAgyStartups(t, fx.tracePath)
		if len(startups) != 1 {
			t.Fatalf("expected 1 startup, got %d", len(startups))
		}
		st := startups[0]
		if st.ConfigDirEnv != "" {
			t.Fatalf("warm worker should keep ANTIGRAVITY_CLI_CONFIG_DIR unset for isolation, got %q", st.ConfigDirEnv)
		}
		var settings map[string]any
		if err := json.Unmarshal([]byte(st.SettingsJSON), &settings); err != nil {
			t.Fatalf("parse worker settings.json: %v", err)
		}
		cm, _ := settings["customModelsConfig"].(map[string]any)
		if cm["tag"] != "acct2" {
			t.Fatalf("customModelsConfig = %#v, want tag=acct2", cm)
		}
		gotTok, err := os.ReadFile(filepath.Join(st.GeminiDir, "antigravity-cli", "antigravity-oauth-token"))
		if err != nil {
			t.Fatalf("read isolated oauth token: %v", err)
		}
		if string(gotTok) != acct2Tok {
			t.Fatalf("isolated oauth token = %q, want acct2 token %q", string(gotTok), acct2Tok)
		}

		// Rotating the default account token must NOT invalidate acct2's warm worker.
		if err := os.WriteFile(filepath.Join(fx.realAgy, "antigravity-oauth-token"), []byte(`{"email":"default-rotated@example.com","refresh_token":"ref-default-2"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{
			Launcher: "agy-acct2",
			Model:    "gemini-4-hydrogen-low",
			Prompt:   "second",
		}); err != nil {
			t.Fatalf("second run failed: %v", err)
		}
		if startups := countAgyStartups(t, fx.tracePath); len(startups) != 1 {
			t.Fatalf("default token change should not restart acct2 worker, got %d startups", len(startups))
		}

		// Rotating acct2's token MUST invalidate and replace acct2's warm worker.
		acct2Tok2 := `{"email":"acct2-new@example.com","refresh_token":"ref-acct2-new"}`
		if err := os.WriteFile(filepath.Join(acct2Dir, "antigravity-oauth-token"), []byte(acct2Tok2), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{
			Launcher: "agy-acct2",
			Model:    "gemini-4-hydrogen-low",
			Prompt:   "third",
		}); err != nil {
			t.Fatalf("third run failed: %v", err)
		}
		startups = countAgyStartups(t, fx.tracePath)
		if len(startups) != 2 {
			t.Fatalf("acct2 token rotation should replace warm worker, got %d startups", len(startups))
		}
		if startups[1].PID == startups[0].PID {
			t.Fatalf("expected new PID after acct2 token rotation, still %d", startups[1].PID)
		}
		gotTok2, err := os.ReadFile(filepath.Join(startups[1].GeminiDir, "antigravity-cli", "antigravity-oauth-token"))
		if err != nil {
			t.Fatalf("read rotated isolated oauth token: %v", err)
		}
		if string(gotTok2) != acct2Tok2 {
			t.Fatalf("rotated isolated oauth token = %q, want %q", string(gotTok2), acct2Tok2)
		}
	})

	t.Run("HOME override and clearing node config dir", func(t *testing.T) {
		fx := setupFakeAgyWarm(t, nil)
		// Simulate node process having ANTIGRAVITY_CLI_CONFIG_DIR set; the managed launcher clears it and sets HOME.
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", fx.realAgy)

		// Remove default token so only acct2 has a token file (verifies file-signin env is derived from acct2).
		_ = os.Remove(filepath.Join(fx.realAgy, "antigravity-oauth-token"))
		if err := os.WriteFile(filepath.Join(fx.realAgy, "settings.json"), []byte(`{"customModelsConfig":{"tag":"default"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS == "darwin" {
			if err := os.MkdirAll(filepath.Join(fx.home, "Library", "Keychains"), 0o700); err != nil {
				t.Fatal(err)
			}
		}

		acct2Home := filepath.Join(t.TempDir(), "acct2-home")
		acct2Data := filepath.Join(acct2Home, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(acct2Data, 0o700); err != nil {
			t.Fatal(err)
		}
		acct2Tok := `{"email":"home-acct@example.com","refresh_token":"ref-home"}`
		if err := os.WriteFile(filepath.Join(acct2Data, "antigravity-oauth-token"), []byte(acct2Tok), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(acct2Data, "settings.json"), []byte(`{"customModelsConfig":{"tag":"home-acct"}}`), 0o600); err != nil {
			t.Fatal(err)
		}

		setAgyWarmManaged(fx.node, proto.ManagedLauncher{
			Name:  "agy-home",
			Agent: agyAgent,
			Env:   "ANTIGRAVITY_CLI_CONFIG_DIR=\nHOME=" + acct2Home,
		})

		got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{
			Launcher: "agy-home",
			Model:    "gemini-4-hydrogen-low",
			Prompt:   "from-home",
		})
		if err != nil {
			t.Fatalf("run failed: %v", err)
		}
		if a, ok := got.(proto.ModelRunAnswer); !ok || a.Text != "warm(sys=):from-home" {
			t.Fatalf("unexpected answer: %#v", got)
		}

		startups := countAgyStartups(t, fx.tracePath)
		if len(startups) != 1 {
			t.Fatalf("expected 1 startup, got %d", len(startups))
		}
		st := startups[0]
		var settings map[string]any
		if err := json.Unmarshal([]byte(st.SettingsJSON), &settings); err != nil {
			t.Fatalf("parse worker settings.json: %v", err)
		}
		cm, _ := settings["customModelsConfig"].(map[string]any)
		if cm["tag"] != "home-acct" {
			t.Fatalf("customModelsConfig = %#v, want tag=home-acct", cm)
		}
		gotTok, err := os.ReadFile(filepath.Join(st.GeminiDir, "antigravity-cli", "antigravity-oauth-token"))
		if err != nil {
			t.Fatalf("read isolated oauth token: %v", err)
		}
		if string(gotTok) != acct2Tok {
			t.Fatalf("isolated oauth token = %q, want %q", string(gotTok), acct2Tok)
		}
		// agy gets its folder by flag, so the launcher's HOME reaches it unchanged (its keychain sign-in included) and
		// the default user's HOME does not.
		if st.Home != acct2Home || st.GeminiDir == filepath.Join(acct2Home, ".gemini") {
			t.Fatalf("worker HOME = %q, folder = %q; want HOME %q and a folder of its own", st.Home, st.GeminiDir, acct2Home)
		}
		if _, err := os.Lstat(filepath.Join(filepath.Dir(st.GeminiDir), "Library")); !os.IsNotExist(err) {
			t.Fatalf("no Library/Keychains link without a replaced HOME, err=%v", err)
		}

		// Verify file-token storage env is enabled because acct2Data has antigravity-oauth-token even though default has none.
		key, launch, req, ok, err := fx.node.agyWarmKeyFor(context.Background(), proto.ModelRunParams{Launcher: "agy-home"}, false)
		if err != nil || !ok {
			t.Fatalf("agyWarmKeyFor failed: ok=%v err=%v", ok, err)
		}
		if key.RealDataRoot() != acct2Data {
			t.Fatalf("key.realDataRoot = %q, want %q", key.RealDataRoot(), acct2Data)
		}
		iso, _ := agygeminidir.Prepare(t.TempDir(), acct2Data, "", agy.SignInFiles, true)
		cmd, err := fx.node.buildAgyWarmCmd(req, false, launch, t.TempDir(), iso)
		if err != nil {
			t.Fatalf("buildAgyWarmCmd failed: %v", err)
		}
		if !slices.Contains(cmd.Env, agy.FileSignInEnv+"=1") {
			t.Fatalf("expected %s=1 in warm worker env when managed data root has token file", agy.FileSignInEnv)
		}
		for _, kv := range cmd.Env {
			if strings.HasPrefix(kv, "ANTIGRAVITY_CLI_CONFIG_DIR=") {
				t.Fatalf("unexpected ANTIGRAVITY_CLI_CONFIG_DIR in warm worker env: %q", kv)
			}
		}
	})

	t.Run("cold setup and macOS sourceHome Keychains parity", func(t *testing.T) {
		defaultHome := t.TempDir()
		defaultData := filepath.Join(defaultHome, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(defaultData, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(defaultData, "settings.json"), []byte(`{"customModelsConfig":{"tag":"default"}}`), 0o600); err != nil {
			t.Fatal(err)
		}

		altHome := t.TempDir()
		altData := filepath.Join(altHome, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(altData, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(altData, "antigravity-oauth-token"), []byte("alt-tok"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(altData, "settings.json"), []byte(`{"customModelsConfig":{"tag":"alt"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		altKeychains := filepath.Join(altHome, "Library", "Keychains")
		if runtime.GOOS == "darwin" {
			if err := os.MkdirAll(altKeychains, 0o700); err != nil {
				t.Fatal(err)
			}
		}

		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
		n := &Node{home: defaultHome}
		gotData, gotHome := n.agyDataRootForEnv([]string{"HOME=" + altHome})
		if gotData != altData || gotHome != altHome {
			t.Fatalf("agyDataRootForEnv = (%q, %q), want (%q, %q)", gotData, gotHome, altData, altHome)
		}

		workDir := t.TempDir()
		settingsPath, err := n.writeAgyModelRunFilesFrom(workDir, gotData, "sys", "", nil, nil)
		if err != nil {
			t.Fatalf("writeAgyModelRunFilesFrom: %v", err)
		}
		raw, err := os.ReadFile(settingsPath)
		if err != nil {
			t.Fatalf("read cold settings: %v", err)
		}
		var settings map[string]any
		if err := json.Unmarshal(raw, &settings); err != nil {
			t.Fatalf("parse cold settings: %v", err)
		}
		cm, _ := settings["customModelsConfig"].(map[string]any)
		if cm["tag"] != "alt" {
			t.Fatalf("cold customModelsConfig = %#v, want tag=alt", cm)
		}

		for _, byFlag := range []bool{true, false} {
			iso, err := agygeminidir.Prepare(t.TempDir(), gotData, gotHome, agy.SignInFiles, byFlag)
			tok, readErr := os.ReadFile(filepath.Join(iso.DataDir(), "antigravity-oauth-token"))
			if err != nil || readErr != nil || string(tok) != "alt-tok" {
				t.Fatalf("flag=%v: cold isolated token = %q, %v %v, want alt-tok", byFlag, tok, err, readErr)
			}
			// By flag HOME stays, so agy finds the keychain where it is; a replaced HOME links it (macOS).
			target, err := os.Readlink(filepath.Join(filepath.Dir(iso.GeminiDir()), "Library", "Keychains"))
			if want := runtime.GOOS == "darwin" && !byFlag; (err == nil) != want || want && target != altKeychains {
				t.Fatalf("flag=%v: Keychains link = %q (err=%v), want one: %v", byFlag, target, err, want)
			}
		}
	})
}
