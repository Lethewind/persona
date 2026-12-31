//go:build !node_shard || node_assistant

package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"

	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Refuse before replacing a process or delivering input in another launcher's
// private profile, including a request carrying the old provider's model.
func TestAssistantLauncherSwitchRefusesAnotherPrivateProfile(t *testing.T) {
	for _, live := range []bool{false, true} {
		name := "cold"
		if live {
			name = "live"
		}
		t.Run(name, func(t *testing.T) {
			f := cliTest(t)
			n := f.n
			n.home = os.Getenv("HOME")
			n.dir = filepath.Join(n.home, ".persona")
			testSetScan(n, func() map[int]claude.ProcEnv { return nil })
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			os.Unsetenv("CLAUDE_CONFIG_DIR")
			f.fakeLaunch(t)
			n.setManaged([]proto.ManagedLauncher{{Name: "gateway", Kind: "api", API: "messages", Model: "gateway-model"}})
			id := "a5500000-0000-4000-8000-000000000453"
			cwd := filepath.Join(n.dir, "assistant")
			profile := filepath.Join(n.dir, "profiles", "gateway")
			writeProfileTranscript(t, profile, cwd, id)
			putSessionState(t, n, id, map[string]any{"launcher": "gateway", "cwd": cwd, "config_dir": profile, "model": "gateway-model"})
			if live {
				if _, err := nodeCall(t, n, "assistant.send", map[string]any{"session_id": id, "launcher": "gateway", "text": "first", "model_fingerprint": "gateway"}); err != nil {
					t.Fatal(err)
				}
				f.idle(t, id)
			}
			before, _ := recordtest.Get(n.state, id)
			old := f.proc(id)
			input, launches := f.file("stdin.jsonl"), f.file("cli-argv")
			for _, model := range []string{"", "gateway-model"} {
				_, err := nodeCall(t, n, "assistant.send", map[string]any{"session_id": id, "launcher": "claude", "text": "do not deliver", "model": model, "model_fingerprint": "plain"})
				var message *rpc.Error
				if !errors.As(err, &message) || message.Code != "assistant_launcher_profile_switch" {
					t.Fatalf("model %q: got %v, want actionable profile refusal", model, err)
				}
			}
			after, _ := recordtest.Get(n.state, id)
			if after.Launcher != before.Launcher || after.ConfigDir != before.ConfigDir || after.Model != before.Model {
				t.Fatal("refusal changed saved selection")
			}
			if f.proc(id) != old || old != nil && !old.Alive() {
				t.Fatal("refusal replaced or stopped original process")
			}
			if f.file("stdin.jsonl") != input || f.file("cli-argv") != launches {
				t.Fatal("refusal started a CLI or delivered input")
			}
		})
	}
}

func TestAssistantLauncherProfileSwitchBoundaries(t *testing.T) {
	f, _ := resumeTest(t)
	n := f.n
	writeFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"), "function gateway { command claude \"$@\"; }\n")
	const id = "a5500000-0000-4000-8000-000000000454"
	cwd := filepath.Join(n.dir, "assistant")
	private := filepath.Join(n.dir, "profiles", "gateway")
	writeProfileTranscript(t, private, cwd, id)
	putSessionState(t, n, id, map[string]any{"launcher": "gateway", "cwd": cwd, "config_dir": private})
	if got, err := n.selectProfile(context.Background(), id, "gateway", "", true); err != nil || got != private {
		t.Fatalf("same launcher: %q %v", got, err)
	}
	if _, err := n.selectProfile(context.Background(), id, "claude", "default", true); err == nil {
		t.Fatal("explicit directory bypassed profile ownership")
	}
	ageTranscript(t, private, id)
	writeProfileTranscript(t, filepath.Join(n.home, ".claude"), cwd, id)
	n.mu.Lock()
	n.localTranscripts.Paths().ForgetFresh(id)
	n.localTranscripts.Paths().Delete(id)
	n.mu.Unlock()
	if got, err := n.selectProfile(context.Background(), id, "claude", "", true); err != nil || got != "default" {
		t.Fatalf("moved transcript: %q %v", got, err)
	}
}

// Older or previously misrecorded session metadata must not bypass the actual
// managed profile's ownership.
func TestAssistantLauncherProfileOwnershipWithoutCurrentLauncher(t *testing.T) {
	for _, recorded := range []string{"", "claude", "gateway"} {
		t.Run("recorded-"+recorded, func(t *testing.T) {
			f, _ := resumeTest(t)
			n := f.n
			n.setManaged([]proto.ManagedLauncher{{Name: "gateway", Kind: "api", API: "messages"}})
			id := "a5500000-0000-4000-8000-000000000455"
			cwd := filepath.Join(n.dir, "assistant")
			profile := filepath.Join(n.dir, "profiles", "gateway")
			writeProfileTranscript(t, profile, cwd, id)
			putSessionState(t, n, id, map[string]any{"launcher": recorded, "cwd": cwd, "config_dir": profile})
			for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
				_, err := n.selectProfile(i18n.With(context.Background(), lang), id, "claude", "", true)
				var message *rpc.Error
				if !errors.As(err, &message) || message.Code != "assistant_launcher_profile_switch" || message.Message != i18n.T(lang, "rpc-errors.assistant_launcher_profile_switch") {
					t.Fatalf("locale %s: got %v, want localized profile refusal", lang, err)
				}
			}
		})
	}
}

// Same-protocol managed API-key Claude gateways carry their credentials exclusively in providerEnv and do not rely on
// OAuth login state in the profile directory. Resuming in the transcript's existing configDir preserves full history
// across channels without 409, while OAuth-only or non-managed profiles remain isolated.
func TestAssistantLauncherSwitchAllowsSameProtocolManagedAPIKeyChannels(t *testing.T) {
	f := cliTestBash(t)
	n := f.n
	n.home = os.Getenv("HOME")
	n.dir = filepath.Join(n.home, ".persona")
	testSetScan(n, func() map[int]claude.ProcEnv { return nil })
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	os.Unsetenv("CLAUDE_CONFIG_DIR")
	f.fakeLaunch(t)
	n.setManaged([]proto.ManagedLauncher{
		{Name: "gw-a", Kind: "api", API: "messages", BaseURL: "https://gw-a.example.com", APIKey: "sk-gw-a", Model: "claude-sonnet-5-5"},
		{Name: "gw-b", Kind: "api", API: "messages", BaseURL: "https://gw-b.example.com", APIKey: "sk-gw-b", Auth: "bearer", Model: "claude-sonnet-5-5"},
		{Name: "gw-oauth", Kind: "launcher", BaseURL: "https://gw-oauth.example.com"},
		{Name: "gw-custom-dir", Kind: "api", API: "messages", BaseURL: "https://gw-c.example.com", APIKey: "sk-gw-c", Env: "CLAUDE_CONFIG_DIR=/tmp/custom-claude"},
	})
	id := "a5500000-0000-4000-8000-000000000456"
	cwd := filepath.Join(n.dir, "assistant")
	profileA := filepath.Join(n.dir, "profiles", "gw-a")
	writeProfileTranscript(t, profileA, cwd, id)
	putSessionState(t, n, id, map[string]any{"launcher": "gw-a", "cwd": cwd, "config_dir": profileA, "model": "claude-sonnet-5-5"})

	// Same-protocol managed API-key -> managed API-key reuses gw-a's configDir so --resume finds the transcript.
	got, err := n.selectProfile(context.Background(), id, "gw-b", "", true)
	if err != nil {
		t.Fatalf("gw-a -> gw-b profile selection failed: %v", err)
	}
	if !nodeassistant.SameScopePath(got, profileA) {
		t.Fatalf("configDir = %q, want original transcript profile %q", got, profileA)
	}

	// End-to-end send on gw-b resumes cleanly without HTTP 409.
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"session_id": id, "launcher": "gw-b", "text": "continue on gw-b",
		"model": "claude-sonnet-5-5", "model_fingerprint": "fp-gwb", "proc_fingerprint": "proc-gwb",
	}); err != nil {
		t.Fatalf("assistant.send across same-protocol managed API-key channels failed: %v", err)
	}
	f.idle(t, id)
	if st, ok := recordtest.Get(n.state, id); !ok || st.Launcher != "gw-b" || !nodeassistant.SameScopePath(st.ConfigDir, profileA) {
		t.Fatalf("state after cross-channel resume = %+v (want launcher=gw-b, config_dir=%q)", st, profileA)
	}

	// Isolation boundaries still refuse non-managed, OAuth-only, and custom-config-dir launchers.
	for _, target := range []string{"claude", "gw-oauth", "gw-custom-dir"} {
		_, err := n.selectProfile(context.Background(), id, target, "", true)
		var message *rpc.Error
		if !errors.As(err, &message) || message.Code != "assistant_launcher_profile_switch" {
			t.Fatalf("gw-a -> %s: got %v, want assistant_launcher_profile_switch", target, err)
		}
	}

	// A profile holding OAuth credentials on disk must remain isolated even when the target is an API-key launcher.
	if err := os.WriteFile(filepath.Join(profileA, ".credentials.json"), []byte(`{"oauth":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = n.selectProfile(context.Background(), id, "gw-b", "", true)
	var message *rpc.Error
	if !errors.As(err, &message) || message.Code != "assistant_launcher_profile_switch" {
		t.Fatalf("oauth-tainted profile -> gw-b: got %v, want assistant_launcher_profile_switch", err)
	}
}

func TestCrossManagedProfileEnvSkipsAPIKeyApproval(t *testing.T) {
	nodeDir := t.TempDir()
	otherProfile := filepath.Join(nodeDir, "profiles", "gw-a")
	ownProfile := filepath.Join(nodeDir, "profiles", "gw-b")
	externalProfile := t.TempDir()
	if !crossManagedProfileEnv([]string{"CLAUDE_CONFIG_DIR=" + otherProfile}, "gw-b", nodeDir) {
		t.Fatal("other managed launcher profile must be detected as cross-profile")
	}
	if crossManagedProfileEnv([]string{"CLAUDE_CONFIG_DIR=" + ownProfile}, "gw-b", nodeDir) {
		t.Fatal("own managed profile must not be flagged as cross-profile")
	}
	if crossManagedProfileEnv([]string{"CLAUDE_CONFIG_DIR=" + externalProfile}, "gw-b", nodeDir) {
		t.Fatal("non-Persona config dir must not be flagged as cross-profile")
	}
	if crossManagedProfileEnv(nil, "gw-b", nodeDir) {
		t.Fatal("unset CLAUDE_CONFIG_DIR must not be flagged as cross-profile")
	}
}
