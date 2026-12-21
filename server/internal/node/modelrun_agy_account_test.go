//go:build !node_shard || node_runtime

package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/proto"
)

// The warm model.run worker follows a new agy sign-in kept in the macOS login keychain, and is not reused after agy
// answered with an account error (#17860). agy's hourly refresh of the same account's token is not a new sign-in
// (#20670). The pure sign-in identity and keychain resolution tests live with the extracted
// server/internal/agentexec/agy package; these tests cover the warm-worker integration through the node shim.

func TestModelRunAgyWarmFollowsKeychainSignIn(t *testing.T) {
	fx := setupFakeAgyWarm(t, nil)
	stamp := "keychain:account:aaaa:bbbb"
	prev := agy.KeychainStampFn
	agy.KeychainStampFn = func() string { return stamp }
	t.Cleanup(func() { agy.KeychainStampFn = prev })

	if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "before"}); err != nil {
		t.Fatal(err)
	}
	first := warmWorkerPID(t, fx)
	if first == 0 {
		t.Fatal("expected a warm worker after the first request")
	}
	if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "same sign-in"}); err != nil {
		t.Fatal(err)
	}
	if got := warmWorkerPID(t, fx); got != first {
		t.Fatalf("same sign-in: expected the warm worker %d to be reused, got %d", first, got)
	}

	stamp = "keychain:account:cccc:dddd" // the user signed in again: the keychain item holds another account
	if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "after"}); err != nil {
		t.Fatal(err)
	}
	if got := warmWorkerPID(t, fx); got == first || got == 0 {
		t.Fatalf("expected a new warm worker after the keychain sign-in changed, still %d", got)
	}
}

func TestModelRunAgyWarmDropsWorkerAfterAccountError(t *testing.T) {
	fx := setupFakeAgyWarm(t, nil)
	got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "TRIGGER_QUOTA_LINE"})
	if err != nil {
		t.Fatal(err)
	}
	if ans, ok := got.(proto.ModelRunAnswer); !ok || !strings.Contains(ans.Text, "Individual quota reached") {
		t.Fatalf("expected agy's error line to be answered as before, got %#v", got)
	}
	if got := warmWorkerPID(t, fx); got != 0 {
		t.Fatalf("a worker that answered with a quota error must not be kept for the next request, kept %d", got)
	}
	if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "next"}); err != nil {
		t.Fatal(err)
	}
	if warmWorkerPID(t, fx) == 0 {
		t.Fatal("expected a fresh warm worker for the next request")
	}
}

// TestModelRunAgyWarmReuseAcrossStorageMoves verifies end to end that moving the same account between the token file
// and the keychain keeps the warm worker, while a real account switch or full sign-out replaces it. The canonical
// stamp unit cases are in the extracted agy package.
func TestModelRunAgyWarmReuseAcrossStorageMoves(t *testing.T) {
	tokenJSON := func(email, refresh, access string) string {
		return `{"token":{"access_token":"` + access + `","refresh_token":"` + refresh + `","expires_in":3599},"id_token_email":"` + email + `"}`
	}
	acctA := agy.SignInIdentity(tokenJSON("alpha@example.com", "rt-a", "at-1"))
	acctB := agy.SignInIdentity(tokenJSON("beta@example.com", "rt-b", "at-1"))

	prevKC := agy.KeychainStampFn
	t.Cleanup(func() { agy.KeychainStampFn = prevKC })
	kc := "keychain:" + acctA
	agy.KeychainStampFn = func() string { return kc }
	t.Setenv(agy.FileSignInEnv, "")
	if err := os.Unsetenv(agy.FileSignInEnv); err != nil {
		t.Fatal(err)
	}

	fx := setupFakeAgyWarm(t, nil)
	fxToken := filepath.Join(fx.realAgy, "antigravity-oauth-token")
	if err := os.WriteFile(fxToken, []byte(tokenJSON("alpha@example.com", "rt-a", "at-1")), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "coexist"}); err != nil {
		t.Fatal(err)
	}
	pidA := warmWorkerPID(t, fx)
	if pidA == 0 {
		t.Fatal("expected warm worker after initial request")
	}

	if err := os.Remove(fxToken); err != nil {
		t.Fatal(err)
	}
	if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "keychain-only"}); err != nil {
		t.Fatal(err)
	}
	if got := warmWorkerPID(t, fx); got != pidA {
		t.Fatalf("deleting token file for same keychain account replaced warm worker: %d -> %d", pidA, got)
	}

	if err := os.WriteFile(fxToken, []byte(tokenJSON("alpha@example.com", "rt-a", "at-2")), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "recreated"}); err != nil {
		t.Fatal(err)
	}
	if got := warmWorkerPID(t, fx); got != pidA {
		t.Fatalf("recreating token file for same account replaced warm worker: %d -> %d", pidA, got)
	}

	// Deleting file when keychain actually holds account B must replace the warm worker.
	kc = "keychain:" + acctB
	if err := os.Remove(fxToken); err != nil {
		t.Fatal(err)
	}
	if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "switch-to-b"}); err != nil {
		t.Fatal(err)
	}
	pidB := warmWorkerPID(t, fx)
	if pidB == 0 || pidB == pidA {
		t.Fatalf("expected warm worker replacement when switching to keychain account B, PID stayed %d", pidB)
	}

	// Signing out both storages must replace the warm worker again.
	kc = "keychain:none"
	if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "signed-out"}); err != nil {
		t.Fatal(err)
	}
	if got := warmWorkerPID(t, fx); got == 0 || got == pidB {
		t.Fatalf("expected warm worker replacement on full sign-out, PID stayed %d", got)
	}
}
