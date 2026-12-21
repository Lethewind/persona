package profile_test

import (
	"encoding/base64"
	"regexp"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/agentexec/usagequota"
)

// usageAccountOnComputer signs profile "work" in with token in a computer of its own (its own HOME) and returns the
// key and label its usage reading carries.
func usageAccountOnComputer(t *testing.T, token string) (key, label string) {
	t.Helper()
	home := t.TempDir()
	addImportProfileFixture(t, home, "work")
	writeImportFixture(t, importTokenPath(home, "work"), token)
	identity, email, signedIn, err := profile.ReadSignInAccount(home, "work")
	if err != nil || !signedIn {
		t.Fatalf("ReadSignInAccount = %q, %t, %v", identity, signedIn, err)
	}
	if plain, plainSignedIn, err := profile.ReadSignIn(home, "work"); err != nil || plain != identity || plainSignedIn != signedIn {
		t.Fatalf("ReadSignIn = %q, %t, %v; want the identity ReadSignInAccount read", plain, plainSignedIn, err)
	}
	return profile.UsageAccount(identity, email)
}

// Each computer signs a profile in on its own (its own refresh token). Its readings must still carry the account's
// key, the one the built-in runtime:agy and wrapper readings use, so the hub shows one account.
func TestUsageAccountKeysProfileReadingsByAccount(t *testing.T) {
	alice := usagequota.AgyAccountKey("alice@example.com")
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(alice) {
		t.Fatalf("account key %q is not the opaque SHA-256 runtime:agy uses", alice)
	}
	keyring := agy.KeyringPrefix + base64.StdEncoding.EncodeToString([]byte(importTokenFixture("alice@example.com", "server-refresh")))
	for name, token := range map[string]string{
		"laptop":  importTokenFixture("alice@example.com", "laptop-refresh"),
		"desktop": importTokenFixture("Alice@Example.com", "desktop-refresh"),
		"keyring": keyring,
	} {
		if key, label := usageAccountOnComputer(t, token); key != alice || label != "alice@example.com" {
			t.Errorf("%s: key %q label %q; want the account key %q shared with runtime:agy", name, key, label, alice)
		}
	}
	if bob, _ := usageAccountOnComputer(t, importTokenFixture("bob@example.com", "laptop-refresh")); bob != usagequota.AgyAccountKey("bob@example.com") || bob == alice {
		t.Errorf("another account with the same refresh token was keyed %q", bob)
	}

	// A sign-in naming no email keeps the per-sign-in key: never merged, never empty, no label.
	first, firstLabel := usageAccountOnComputer(t, `{"token":{"refresh_token":"first-refresh"}}`)
	second, _ := usageAccountOnComputer(t, `{"token":{"refresh_token":"second-refresh"}}`)
	want := agy.SignInDigest(agy.SignInIdentity(`{"token":{"refresh_token":"first-refresh"}}`))
	if first != want || firstLabel != "" || second == "" || second == first {
		t.Errorf("email-less sign-ins keyed %q (label %q) and %q, want %q and a distinct key", first, firstLabel, second, want)
	}
	if key, label := profile.UsageAccount("account:x:y", "not-an-email"); key != agy.SignInDigest("account:x:y") || label != "" {
		t.Errorf("a value without @ became the account: %q, %q", key, label)
	}
}
