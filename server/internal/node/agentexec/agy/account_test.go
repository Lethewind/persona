package agy

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAccountTrouble(t *testing.T) {
	for _, text := range []string{
		"⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 118h.",
		"⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached.\nResets in 118h.",
		"⚠ RESOURCE_EXHAUSTED: Individual quota reached.",
		"\n⚠ UNAUTHENTICATED (code 401): Please sign in.\n",
		"⚠ UNAUTHENTICATED: Please sign in.",
		"⚠ FAILED_PRECONDITION (code 400): The quota for this project is used up.",
	} {
		if !AccountTrouble(text) {
			t.Errorf("expected an account error: %q", text)
		}
	}
	for _, text := range []string{
		"",
		"Here is the answer about quota planning.",
		"⚠ FAILED_PRECONDITION (code 400): The request is not supported here.",
		"Done.\n⚠ RESOURCE_EXHAUSTED (code 429): Slow down.",
		"⚠ Careful: quota planning is important.",
	} {
		if AccountTrouble(text) {
			t.Errorf("not an account error: %q", text)
		}
	}
}

func TestParseKeychainStamp(t *testing.T) {
	out := []byte(`keychain: "/Users/me/Library/Keychains/login.keychain-db"
class: "genp"
attributes:
    "acct"<blob>="antigravity"
    "cdat"<timedate>=0x32303236313131323136333930345A00  "20261112163904Z\000"
    "mdat"<timedate>=0x32303236313132383130353334305A00  "20261128105340Z\000"
    "svce"<blob>="gemini"
`)
	if got, want := parseKeychainStamp(out), "keychain:20261112163904Z:20261128105340Z"; got != want {
		t.Fatalf("parseKeychainStamp = %q, want %q", got, want)
	}
	if got := parseKeychainStamp([]byte("class: \"genp\"\n")); got != "" {
		t.Fatalf("no dates: want empty, got %q", got)
	}
}

func keyringToken(email, refresh, access string) string {
	doc := `{"token":{"access_token":"` + access + `","token_type":"Bearer","refresh_token":"` + refresh +
		`","expiry":"2026-12-02T16:43:47+08:00","expires_in":3599},"auth_method":"oauth","id_token_email":"` + email + `"}`
	return KeyringPrefix + base64.StdEncoding.EncodeToString([]byte(doc))
}

func TestSignInIdentity(t *testing.T) {
	before := SignInIdentity(keyringToken("me@example.com", "rt-a", "at-1"))
	if want := "account:8c2a47d3bdb8d309:ba2fd7183518f57b"; before != want {
		// The value integrations/antigravity/lib/sign-in.js gives for the same token.
		t.Fatalf("identity = %q, want %q", before, want)
	}
	if got := SignInIdentity(keyringToken("me@example.com", "rt-a", "at-2") + "\n"); got != before {
		t.Fatalf("an access-token refresh changed the identity: %q, then %q", before, got)
	}
	for name, other := range map[string]string{
		"another account":       keyringToken("you@example.com", "rt-b", "at-1"),
		"a new sign-in, same e": keyringToken("me@example.com", "rt-c", "at-1"),
	} {
		if SignInIdentity(other) == before {
			t.Errorf("%s: expected another identity", name)
		}
	}
	if got, want := SignInIdentity(`{"access_token":"at-2","refresh_token":"rt-a"}`), "account:e3b0c44298fc1c14:ba2fd7183518f57b"; got != want {
		t.Errorf("plain token file: %q, want %q", got, want)
	}
	if got, want := SignInIdentity("not a token"), "content:7038d017c27b8ab3"; got != want {
		t.Errorf("unparsable token: %q, want %q", got, want)
	}
	if strings.Contains(before, "rt-a") || strings.Contains(before, "example.com") {
		t.Fatalf("identity leaks the token: %q", before)
	}
}

// tokenFileStamp is a test helper wrapping ReadTokenFileState in the legacy "file:<identity>" format.
func tokenFileStamp(path string) string {
	id, _, exists := ReadTokenFileState(path)
	if !exists {
		return ""
	}
	if strings.HasPrefix(id, "stat:") {
		return id
	}
	return "file:" + id
}

func TestTokenFileStampFollowsTheAccountNotTheWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "antigravity-oauth-token")
	if got := tokenFileStamp(path); got != "" {
		t.Fatalf("no file: want empty, got %q", got)
	}
	write := func(email, refresh, access string) string {
		t.Helper()
		if err := os.WriteFile(path, []byte(keyringToken(email, refresh, access)), 0o600); err != nil {
			t.Fatal(err)
		}
		return tokenFileStamp(path)
	}
	first := write("me@example.com", "rt-a", "at-1")
	if refreshed := write("me@example.com", "rt-a", "at-two-longer"); refreshed != first {
		t.Fatalf("same account rewritten with a new access token: %q, then %q", first, refreshed)
	}
	if switched := write("you@example.com", "rt-b", "at-1"); switched == first {
		t.Fatal("another account in the file kept the stamp")
	}
}

// A fake `security` that answers the dates from datesFile and, with -w, the secret from secretFile, counting -w reads.
func fakeSecurity(t *testing.T) (program, datesFile, secretFile, readsFile string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake")
	}
	dir := t.TempDir()
	datesFile, secretFile, readsFile = filepath.Join(dir, "dates"), filepath.Join(dir, "secret"), filepath.Join(dir, "reads")
	program = filepath.Join(dir, "security")
	script := `#!/bin/sh
[ -f "` + datesFile + `" ] || exit 44
for a; do
  if [ "$a" = -w ]; then echo x >> "` + readsFile + `"; cat "` + secretFile + `"; exit 0; fi
done
m=$(cat "` + datesFile + `")
echo '    "cdat"<timedate>=0x00  "20261112163904Z\000"'
echo "    \"mdat\"<timedate>=0x00  \"${m}\\000\""
`
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return program, datesFile, secretFile, readsFile
}

func TestKeychainStampReadsTheSecretOnlyAfterTheItemChanged(t *testing.T) {
	program, datesFile, secretFile, readsFile := fakeSecurity(t)
	set := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reads := func() int {
		data, _ := os.ReadFile(readsFile)
		return strings.Count(string(data), "x")
	}
	var c keychainCache
	if got := c.read(program); got != "keychain:none" {
		t.Fatalf("no item: %q", got)
	}

	set(datesFile, "20261202064805Z")
	set(secretFile, keyringToken("me@example.com", "rt-a", "at-1"))
	first := c.read(program)
	if !strings.HasPrefix(first, "keychain:account:") || reads() != 1 {
		t.Fatalf("first read: stamp %q after %d secret reads", first, reads())
	}
	if again := c.read(program); again != first || reads() != 1 {
		t.Fatalf("unchanged item: stamp %q after %d secret reads, want %q after 1", again, reads(), first)
	}

	// agy's hourly refresh: the item is written again for the same account.
	set(datesFile, "20261202074348Z")
	set(secretFile, keyringToken("me@example.com", "rt-a", "at-2"))
	if refreshed := c.read(program); refreshed != first || reads() != 2 {
		t.Fatalf("same-account refresh: stamp %q after %d secret reads, want %q after 2", refreshed, reads(), first)
	}

	// Another account signs in.
	set(datesFile, "20261202080000Z")
	set(secretFile, keyringToken("you@example.com", "rt-b", "at-3"))
	if switched := c.read(program); switched == first || !strings.HasPrefix(switched, "keychain:account:") {
		t.Fatalf("new account: stamp %q, want a new identity", switched)
	}

	// A failed read keeps the last answer.
	last := c.read(program)
	if got, confirmed := c.readContext(t.Context(), filepath.Join(t.TempDir(), "missing-security")); got != last || confirmed {
		t.Fatalf("failed read: %q confirmed=%v, want unconfirmed %q", got, confirmed, last)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, confirmed := c.readContext(ctx, program); got != last || confirmed {
		t.Fatalf("cancelled read: %q confirmed=%v, want unconfirmed %q", got, confirmed, last)
	}

	if err := os.Remove(datesFile); err != nil {
		t.Fatal(err)
	}
	if got := c.read(program); got != "keychain:none" {
		t.Fatalf("item removed: %q", got)
	}
}

func TestKeychainStampFallsBackToCdatWhenSecretUnreadable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake")
	}
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state")
	readsFile := filepath.Join(dir, "reads")
	program := filepath.Join(dir, "security")
	script := `#!/bin/sh
mode=$(sed -n 1p "` + stateFile + `")
cdat=$(sed -n 2p "` + stateFile + `")
mdat=$(sed -n 3p "` + stateFile + `")
if [ "$mode" = "none" ]; then exit 44; fi
for a; do
  if [ "$a" = -w ]; then echo x >> "` + readsFile + `"; exit 1; fi
done
[ -n "$cdat" ] && echo "    \"cdat\"<timedate>=0x00  \"${cdat}\\000\""
echo "    \"mdat\"<timedate>=0x00  \"${mdat}\\000\""
`
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	setState := func(mode, cdat, mdat string) {
		t.Helper()
		if err := os.WriteFile(stateFile, []byte(mode+"\n"+cdat+"\n"+mdat+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reads := func() int {
		data, _ := os.ReadFile(readsFile)
		return strings.Count(string(data), "x")
	}

	var c keychainCache
	setState("present", "20261112163904Z", "20261202055253Z")
	first := c.read(program)
	if want := "keychain:cdat:20261112163904Z"; first != want {
		t.Fatalf("first unreadable secret = %q, want %q", first, want)
	}
	if again := c.read(program); again != first || reads() != 1 {
		t.Fatalf("unchanged dates: stamp %q after %d secret reads, want %q after 1", again, reads(), first)
	}

	// Hourly mdat updates with constant cdat must not flap the stamp.
	setState("present", "20261112163904Z", "20261202065253Z")
	if got := c.read(program); got != first {
		t.Fatalf("hourly mdat #1 changed stamp: %q, want %q", got, first)
	}
	setState("present", "20261112163904Z", "20261202075253Z")
	if got := c.read(program); got != first || reads() != 3 {
		t.Fatalf("hourly mdat #2: stamp %q after %d reads, want %q after 3", got, reads(), first)
	}

	// Sign-out (exit 44) transitions cleanly to keychain:none.
	setState("none", "", "")
	if got := c.read(program); got != "keychain:none" {
		t.Fatalf("sign-out = %q, want keychain:none", got)
	}

	// New sign-in with a new cdat changes the stamp.
	setState("present", "20261203120000Z", "20261203120000Z")
	second := c.read(program)
	if want := "keychain:cdat:20261203120000Z"; second != want || second == first {
		t.Fatalf("new cdat = %q, want %q (different from %q)", second, want, first)
	}

	// Missing cdat falls back to full dates without crashing.
	setState("present", "", "20261203130000Z")
	if got, want := c.read(program), "keychain::20261203130000Z"; got != want {
		t.Fatalf("missing cdat = %q, want %q", got, want)
	}
}

func TestKeychainStampRecoversWhenSecretBecomesReadable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake")
	}
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state")
	secretFile := filepath.Join(dir, "secret")
	readsFile := filepath.Join(dir, "reads")
	program := filepath.Join(dir, "security")
	script := `#!/bin/sh
mode=$(sed -n 1p "` + stateFile + `")
cdat=$(sed -n 2p "` + stateFile + `")
mdat=$(sed -n 3p "` + stateFile + `")
for a; do
  if [ "$a" = -w ]; then
    echo x >> "` + readsFile + `"
    if [ "$mode" = "unreadable" ]; then exit 1; fi
    cat "` + secretFile + `"
    exit 0
  fi
done
echo "    \"cdat\"<timedate>=0x00  \"${cdat}\\000\""
echo "    \"mdat\"<timedate>=0x00  \"${mdat}\\000\""
`
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	setState := func(mode, cdat, mdat string) {
		t.Helper()
		if err := os.WriteFile(stateFile, []byte(mode+"\n"+cdat+"\n"+mdat+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reads := func() int {
		data, _ := os.ReadFile(readsFile)
		return strings.Count(string(data), "x")
	}

	var c keychainCache
	setState("unreadable", "20261112163904Z", "20261202055253Z")
	fallback, confirmed := c.readContext(t.Context(), program)
	if confirmed {
		t.Fatal("an unreadable secret authorized worker reuse")
	}
	if want := "keychain:cdat:20261112163904Z"; fallback != want {
		t.Fatalf("unreadable secret = %q, want %q", fallback, want)
	}
	if got := CanonicalKeychainStamp(fallback); got != fallback {
		t.Fatalf("canonical fallback = %q, want %q", got, fallback)
	}
	if again, confirmed := c.readContext(t.Context(), program); confirmed || again != fallback || reads() != 1 {
		t.Fatalf("unchanged dates while unreadable: %q after %d reads, want %q after 1", again, reads(), fallback)
	}

	// Once dates advance and `security -w` becomes readable again, cache recovers to account:<e>:<r>.
	token := keyringToken("me@example.com", "rt-a", "at-2")
	if err := os.WriteFile(secretFile, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	setState("readable", "20261112163904Z", "20261202065253Z")
	wantAcct := SignInIdentity(token)
	recovered := c.read(program)
	if want := "keychain:" + wantAcct; recovered != want || reads() != 2 {
		t.Fatalf("recovered secret = %q after %d reads, want %q after 2", recovered, reads(), want)
	}
	if got := CanonicalKeychainStamp(recovered); got != wantAcct {
		t.Fatalf("canonical recovered = %q, want %q", got, wantAcct)
	}
	if again := c.read(program); again != recovered || reads() != 2 {
		t.Fatalf("cached after recovery: %q after %d reads, want %q after 2", again, reads(), recovered)
	}

	// Also verify EffectiveSignInStamp surfaces the fallback -> canonical account transition.
	prevKC := KeychainStampFn
	t.Cleanup(func() { KeychainStampFn = prevKC })
	t.Setenv(FileSignInEnv, "")
	if err := os.Unsetenv(FileSignInEnv); err != nil {
		t.Fatal(err)
	}
	missingToken := filepath.Join(dir, "antigravity-oauth-token")
	KeychainStampFn = func() string { return fallback }
	if got := EffectiveSignInStamp(missingToken, nil); got != fallback {
		t.Fatalf("effective stamp while unreadable = %q, want %q", got, fallback)
	}
	KeychainStampFn = func() string { return recovered }
	if got := EffectiveSignInStamp(missingToken, nil); got != wantAcct {
		t.Fatalf("effective stamp after recovery = %q, want %q", got, wantAcct)
	}
}

func TestEffectiveSignInStampCanonical(t *testing.T) {
	tokenJSON := func(email, refresh, access string) string {
		return `{"token":{"access_token":"` + access + `","refresh_token":"` + refresh + `","expires_in":3599},"id_token_email":"` + email + `"}`
	}
	acctA := SignInIdentity(tokenJSON("alpha@example.com", "rt-a", "at-1"))
	acctB := SignInIdentity(tokenJSON("beta@example.com", "rt-b", "at-1"))

	// Direct unit checks for auto, force, and off storage modes.
	dir := t.TempDir()
	tokPath := filepath.Join(dir, "antigravity-oauth-token")
	kc := "keychain:" + acctA
	kcCalls := 0
	prevKC := KeychainStampFn
	KeychainStampFn = func() string {
		kcCalls++
		return kc
	}
	t.Cleanup(func() { KeychainStampFn = prevKC })
	t.Setenv(FileSignInEnv, "")
	if err := os.Unsetenv(FileSignInEnv); err != nil {
		t.Fatal(err)
	}

	// auto mode: coexist -> delete file -> recreate file for same account returns identical canonical stamp.
	if err := os.WriteFile(tokPath, []byte(tokenJSON("alpha@example.com", "rt-a", "at-1")), 0o600); err != nil {
		t.Fatal(err)
	}
	sCoexist := EffectiveSignInStamp(tokPath, nil)
	if sCoexist != acctA {
		t.Fatalf("coexist stamp = %q, want %q", sCoexist, acctA)
	}
	if kcCalls != 0 {
		t.Fatalf("valid token file in auto mode must not query keychain, got %d calls", kcCalls)
	}
	if err := os.Remove(tokPath); err != nil {
		t.Fatal(err)
	}
	sKeychainOnly := EffectiveSignInStamp(tokPath, nil)
	if sKeychainOnly != sCoexist {
		t.Fatalf("after file delete, same-account keychain stamp = %q, want %q", sKeychainOnly, sCoexist)
	}
	if err := os.WriteFile(tokPath, []byte(tokenJSON("alpha@example.com", "rt-a", "at-2")), 0o600); err != nil {
		t.Fatal(err)
	}
	sRecreated := EffectiveSignInStamp(tokPath, nil)
	if sRecreated != sCoexist {
		t.Fatalf("after file recreate, same-account stamp = %q, want %q", sRecreated, sCoexist)
	}

	// auto mode: deleting file when keychain holds another account B immediately changes stamp.
	kc = "keychain:" + acctB
	if err := os.Remove(tokPath); err != nil {
		t.Fatal(err)
	}
	if got := EffectiveSignInStamp(tokPath, nil); got != acctB || got == sCoexist {
		t.Fatalf("cross-account fallback = %q, want %q", got, acctB)
	}

	// auto mode: both file absent and keychain signed out -> "none".
	kc = "keychain:none"
	if got := EffectiveSignInStamp(tokPath, nil); got != "none" {
		t.Fatalf("signed-out stamp = %q, want none", got)
	}

	// off mode (AGY_CLI_FORCE_FILE_TOKEN_STORAGE=0): ignores stray token file create/update/delete.
	kc = "keychain:" + acctA
	offEnv := []string{FileSignInEnv + "=0"}
	if got := EffectiveSignInStamp(tokPath, offEnv); got != acctA {
		t.Fatalf("off mode (no file) = %q, want %q", got, acctA)
	}
	if err := os.WriteFile(tokPath, []byte(tokenJSON("alpha@example.com", "rt-a", "at-stray")), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := EffectiveSignInStamp(tokPath, offEnv); got != acctA {
		t.Fatalf("off mode (same-account stray file) = %q, want %q", got, acctA)
	}
	if err := os.WriteFile(tokPath, []byte(tokenJSON("beta@example.com", "rt-b", "at-stray")), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := EffectiveSignInStamp(tokPath, offEnv); got != acctA {
		t.Fatalf("off mode (other-account stray file) = %q, want %q", got, acctA)
	}
	if err := os.Remove(tokPath); err != nil {
		t.Fatal(err)
	}
	if got := EffectiveSignInStamp(tokPath, offEnv); got != acctA {
		t.Fatalf("off mode (deleted stray file) = %q, want %q", got, acctA)
	}

	// force mode (AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1): ignores keychain completely.
	callsBeforeForce := kcCalls
	forceEnv := []string{FileSignInEnv + "=1"}
	if got := EffectiveSignInStamp(tokPath, forceEnv); got != "none" {
		t.Fatalf("force mode (no file) = %q, want none", got)
	}
	if kcCalls != callsBeforeForce {
		t.Fatalf("force mode must not query keychain")
	}
}

func TestKeychainStampPreservesResolvedIdentityAndRetriesAfterCooldown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake")
	}
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state")
	secretFile := filepath.Join(dir, "secret")
	readsFile := filepath.Join(dir, "reads")
	program := filepath.Join(dir, "security")
	script := `#!/bin/sh
mode=$(sed -n 1p "` + stateFile + `")
cdat=$(sed -n 2p "` + stateFile + `")
mdat=$(sed -n 3p "` + stateFile + `")
if [ "$mode" = "none" ]; then exit 44; fi
for a; do
  if [ "$a" = -w ]; then
    echo x >> "` + readsFile + `"
    if [ "$mode" = "unreadable" ]; then exit 1; fi
    cat "` + secretFile + `"
    exit 0
  fi
done
echo "    \"cdat\"<timedate>=0x00  \"${cdat}\\000\""
echo "    \"mdat\"<timedate>=0x00  \"${mdat}\\000\""
`
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	setState := func(mode, cdat, mdat, secret string) {
		t.Helper()
		if secret != "" {
			if err := os.WriteFile(secretFile, []byte(secret), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(stateFile, []byte(mode+"\n"+cdat+"\n"+mdat+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reads := func() int {
		data, _ := os.ReadFile(readsFile)
		return strings.Count(string(data), "x")
	}

	now := time.Unix(1_700_000_000, 0)
	prevNow := keychainNow
	keychainNow = func() time.Time { return now }
	t.Cleanup(func() { keychainNow = prevNow })

	var c keychainCache
	setState("readable", "20261210072229Z", "20261217043033Z", keyringToken("me@example.com", "rt-a", "at-1"))
	first := c.read(program)
	if !strings.HasPrefix(first, "keychain:account:") || reads() != 1 {
		t.Fatalf("initial readable = %q (%d reads), want keychain:account:* (1 read)", first, reads())
	}

	// Temporary -w failure on an mdat write with same cdat preserves first and skips retries within cooldown.
	setState("unreadable", "20261210072229Z", "20261217053033Z", "")
	if got := c.read(program); got != first || reads() != 2 {
		t.Fatalf("transient unreadable secret = %q (%d reads), want %q (2 reads)", got, reads(), first)
	}
	now = now.Add(15 * time.Second)
	if got := c.read(program); got != first || reads() != 2 {
		t.Fatalf("within cooldown = %q (%d reads), want %q (2 reads)", got, reads(), first)
	}

	// Concurrent account switch on that same mdat is discovered once cooldown expires.
	setState("readable", "20261210072229Z", "20261217053033Z", keyringToken("other@example.com", "rt-b", "at-2"))
	now = now.Add(keychainRetryWait)
	if got := c.read(program); got == first || !strings.HasPrefix(got, "keychain:account:") || reads() != 3 {
		t.Fatalf("post-cooldown switch = %q (%d reads), want new account (3 reads)", got, reads())
	}

	// Recreated item (new cdat) with unreadable -w falls back; sign-out returns keychain:none.
	setState("unreadable", "20261218010000Z", "20261218010000Z", "")
	if got, want := c.read(program), "keychain:cdat:20261218010000Z"; got != want {
		t.Fatalf("new cdat while unreadable = %q, want %q", got, want)
	}
	setState("none", "", "", "")
	if got := c.read(program); got != "keychain:none" {
		t.Fatalf("sign-out = %q, want keychain:none", got)
	}
}

// On Linux and Windows the default account's agy sign-in usually lives in the system keyring (Secret Service,
// Credential Manager), which is not read: without a valid token file its state is unknown, never "not signed in" with
// file isolation (#37938). A valid file, forced file storage and the macOS login keychain still answer.
func TestDefaultSignInIsUnknownWhereTheKeyringIsUnread(t *testing.T) {
	t.Setenv(FileSignInEnv, "")
	if err := os.Unsetenv(FileSignInEnv); err != nil {
		t.Fatal(err)
	}
	valid := `{"id_token_email":"fixture` + "@" + `example.test","refresh_token":"secret-marker"}`
	for _, tc := range []struct {
		name, goos, token, keychain string
		env                         []string
		identity                    string
		signedIn                    proto.OptionalBool
		storage                     string
	}{
		{name: "linux keyring, no token file", goos: "linux", signedIn: proto.BoolUnset},
		{name: "windows credential manager, empty token file", goos: "windows", token: "-", signedIn: proto.BoolUnset},
		{name: "linux, file storage turned off", goos: "linux", env: []string{FileSignInEnv + "=0"}, signedIn: proto.BoolUnset},
		{name: "linux valid token file", goos: "linux", token: valid, signedIn: proto.BoolTrue, storage: "file"},
		{name: "windows valid token file", goos: "windows", token: valid, signedIn: proto.BoolTrue, storage: "file"},
		{name: "windows forced file storage, no token file", goos: "windows", env: []string{FileSignInEnv + "=1"}, signedIn: proto.BoolFalse, storage: "file"},
		{name: "macOS keychain signed in", goos: "darwin", keychain: "keychain:fixture-account", identity: "fixture-account", signedIn: proto.BoolTrue, storage: "keychain"},
		{name: "macOS keychain empty", goos: "darwin", keychain: "keychain:none", signedIn: proto.BoolFalse, storage: "file"},
		{name: "macOS keychain unreadable", goos: "darwin", signedIn: proto.BoolFalse, storage: "file"},
		{name: "macOS valid token file", goos: "darwin", token: valid, keychain: "keychain:other", signedIn: proto.BoolTrue, storage: "file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "antigravity-oauth-token")
			switch tc.token {
			case "":
			case "-":
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.WriteFile(path, []byte(tc.token), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			identity, signedIn, storage := DefaultSignIn(path, tc.env, tc.goos, func() string { return tc.keychain })
			if fileID, valid, _ := ReadTokenFileState(path); valid {
				tc.identity = fileID
			}
			if signedIn != tc.signedIn || storage != tc.storage || signedIn == proto.BoolTrue && (identity == "" || identity != tc.identity) {
				t.Fatalf("DefaultSignIn = %q, %v, %q; want %q, %v, %q", identity, signedIn, storage, tc.identity, tc.signedIn, tc.storage)
			}
		})
	}
}

// fakeMultiAccountSecurity creates a fake macOS `security` binary that serves distinct per-account entries
// ("antigravity" and "antigravity-unified") from files under dir and logs every invocation.
func fakeMultiAccountSecurity(t *testing.T) (program, stateDir, callsFile string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake")
	}
	dir := t.TempDir()
	stateDir = filepath.Join(dir, "accounts")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	callsFile = filepath.Join(dir, "calls")
	program = filepath.Join(dir, "security")
	script := `#!/bin/sh
echo "$@" >> "` + callsFile + `"
acct=""
secret=0
while [ $# -gt 0 ]; do
  case "$1" in
    -a) acct="$2"; shift 2 ;;
    -w) secret=1; shift ;;
    *) shift ;;
  esac
done
file="` + stateDir + `/${acct}"
[ -f "$file" ] || exit 44
mode=$(sed -n 1p "$file")
cdat=$(sed -n 2p "$file")
mdat=$(sed -n 3p "$file")
val=$(sed -n 4p "$file")
case "$mode" in
  missing) exit 44 ;;
  error) exit 1 ;;
esac
if [ "$secret" -eq 1 ]; then
  case "$mode" in
    unreadable) exit 1 ;;
    secret-missing) exit 44 ;;
  esac
  printf '%s\n' "$val"
  exit 0
fi
echo "    \"acct\"<blob>=\"${acct}\""
[ -n "$cdat" ] && echo "    \"cdat\"<timedate>=0x00  \"${cdat}\\000\""
echo "    \"mdat\"<timedate>=0x00  \"${mdat}\\000\""
`
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return program, stateDir, callsFile
}

func TestKeychainStampSupportsUnifiedAndLegacyAccounts(t *testing.T) {
	program, stateDir, callsFile := fakeMultiAccountSecurity(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	markerPath := filepath.Join(home, ".gemini", KeychainUnifiedSessionFile)

	setAcct := func(acct, mode, cdat, mdat, secret string) {
		t.Helper()
		p := filepath.Join(stateDir, acct)
		if mode == "" {
			_ = os.Remove(p)
			return
		}
		if err := os.WriteFile(p, []byte(mode+"\n"+cdat+"\n"+mdat+"\n"+secret+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setMarker := func(present bool) {
		t.Helper()
		if present {
			if err := os.MkdirAll(filepath.Dir(markerPath), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(markerPath, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return
		}
		_ = os.Remove(markerPath)
	}
	clearCalls := func() {
		t.Helper()
		_ = os.Remove(callsFile)
	}
	readCalls := func() []string {
		data, err := os.ReadFile(callsFile)
		if err != nil {
			return nil
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) == 1 && lines[0] == "" {
			return nil
		}
		return lines
	}

	unifiedToken := keyringToken("unified@example.com", "rt-unified", "at-u1")
	legacyToken := keyringToken("legacy@example.com", "rt-legacy", "at-l1")
	// Matches integrations/antigravity/test/account-switch.test.js for identical Go/TS identities.
	const (
		wantUnified = "keychain:account:0874dfa7001863c8:c9ea13ed7e57649b"
		wantLegacy  = "keychain:account:2aa1d6a92ecb8130:0e451d3f4a2269b2"
	)

	// 1. Unified-only with ~/.gemini/antigravity-unified-session marker: probes antigravity-unified directly.
	var c keychainCache
	setMarker(true)
	setAcct(KeychainUnifiedAccount, "ok", "20261224010000Z", "20261224010000Z", unifiedToken)
	setAcct(KeychainAccount, "", "", "", "")
	clearCalls()
	if got, confirmed := c.readContext(t.Context(), program); got != wantUnified || !confirmed {
		t.Fatalf("unified-only with marker = (%q, %v), want (%q, true)", got, confirmed, wantUnified)
	}
	if calls := readCalls(); len(calls) != 2 ||
		!strings.Contains(calls[0], "-a "+KeychainUnifiedAccount) ||
		!strings.Contains(calls[1], "-a "+KeychainUnifiedAccount+" -w") {
		t.Fatalf("unified-only with marker calls = %q, want direct unified dates + secret", calls)
	}

	// 2. Unified-only without marker: probes legacy (44), then falls back to antigravity-unified.
	c = keychainCache{}
	setMarker(false)
	clearCalls()
	if got, confirmed := c.readContext(t.Context(), program); got != wantUnified || !confirmed {
		t.Fatalf("unified-only without marker = (%q, %v), want (%q, true)", got, confirmed, wantUnified)
	}
	if calls := readCalls(); len(calls) != 3 ||
		!strings.Contains(calls[0], "-a "+KeychainAccount) ||
		!strings.Contains(calls[1], "-a "+KeychainUnifiedAccount) ||
		!strings.Contains(calls[2], "-a "+KeychainUnifiedAccount+" -w") {
		t.Fatalf("unified-only without marker calls = %q, want legacy(44) -> unified -> unified -w", calls)
	}

	// 3. Legacy-only without marker: probes antigravity directly.
	c = keychainCache{}
	setMarker(false)
	setAcct(KeychainUnifiedAccount, "", "", "", "")
	setAcct(KeychainAccount, "ok", "20261224010000Z", "20261224010000Z", legacyToken)
	clearCalls()
	if got, confirmed := c.readContext(t.Context(), program); got != wantLegacy || !confirmed {
		t.Fatalf("legacy-only without marker = (%q, %v), want (%q, true)", got, confirmed, wantLegacy)
	}
	if calls := readCalls(); len(calls) != 2 ||
		!strings.Contains(calls[0], "-a "+KeychainAccount) ||
		!strings.Contains(calls[1], "-a "+KeychainAccount+" -w") {
		t.Fatalf("legacy-only without marker calls = %q, want direct legacy dates + secret", calls)
	}

	// 4. Legacy-only with marker: probes unified (44), then falls back to legacy.
	c = keychainCache{}
	setMarker(true)
	clearCalls()
	if got, confirmed := c.readContext(t.Context(), program); got != wantLegacy || !confirmed {
		t.Fatalf("legacy-only with marker = (%q, %v), want (%q, true)", got, confirmed, wantLegacy)
	}
	if calls := readCalls(); len(calls) != 3 ||
		!strings.Contains(calls[0], "-a "+KeychainUnifiedAccount) ||
		!strings.Contains(calls[1], "-a "+KeychainAccount) ||
		!strings.Contains(calls[2], "-a "+KeychainAccount+" -w") {
		t.Fatalf("legacy-only with marker calls = %q, want unified(44) -> legacy -> legacy -w", calls)
	}

	// 5. Both items coexist with identical cdat/mdat: marker picks unified, removing marker switches immediately to legacy.
	c = keychainCache{}
	setAcct(KeychainUnifiedAccount, "ok", "20261224020000Z", "20261224020000Z", unifiedToken)
	setAcct(KeychainAccount, "ok", "20261224020000Z", "20261224020000Z", legacyToken)
	setMarker(true)
	if got, confirmed := c.readContext(t.Context(), program); got != wantUnified || !confirmed {
		t.Fatalf("both with marker = (%q, %v), want (%q, true)", got, confirmed, wantUnified)
	}
	setMarker(false)
	if got, confirmed := c.readContext(t.Context(), program); got != wantLegacy || !confirmed {
		t.Fatalf("both without marker (same dates) = (%q, %v), want (%q, true)", got, confirmed, wantLegacy)
	}

	// 6. Both missing (exit 44 on both): returns keychain:none with confirmed=true regardless of marker.
	setAcct(KeychainUnifiedAccount, "", "", "", "")
	setAcct(KeychainAccount, "", "", "", "")
	for _, marker := range []bool{false, true} {
		setMarker(marker)
		clearCalls()
		if got, confirmed := c.readContext(t.Context(), program); got != "keychain:none" || !confirmed {
			t.Fatalf("both missing (marker=%v) = (%q, %v), want (keychain:none, true)", marker, got, confirmed)
		}
		if calls := readCalls(); len(calls) != 2 {
			t.Fatalf("both missing (marker=%v) expected 2 probes, got %q", marker, calls)
		}
	}

	// 7. Non-44 error on first candidate or fallback candidate never reports keychain:none and keeps prior answer.
	c = keychainCache{}
	setMarker(true)
	setAcct(KeychainUnifiedAccount, "ok", "20261224030000Z", "20261224030000Z", unifiedToken)
	setAcct(KeychainAccount, "", "", "", "")
	if got, confirmed := c.readContext(t.Context(), program); got != wantUnified || !confirmed {
		t.Fatalf("seed unified = (%q, %v), want (%q, true)", got, confirmed, wantUnified)
	}
	setAcct(KeychainUnifiedAccount, "error", "", "", "")
	if got, confirmed := c.readContext(t.Context(), program); got != wantUnified || confirmed {
		t.Fatalf("first candidate error = (%q, %v), want unconfirmed %q", got, confirmed, wantUnified)
	}
	setAcct(KeychainUnifiedAccount, "missing", "", "", "")
	setAcct(KeychainAccount, "error", "", "", "")
	if got, confirmed := c.readContext(t.Context(), program); got != wantUnified || confirmed {
		t.Fatalf("fallback candidate error = (%q, %v), want unconfirmed %q", got, confirmed, wantUnified)
	}

	// 8. Secret disappears (44) between dates and -w while the alternate candidate still exists: never reports keychain:none.
	setAcct(KeychainUnifiedAccount, "secret-missing", "20261224040000Z", "20261224040000Z", "")
	setAcct(KeychainAccount, "ok", "20261224010000Z", "20261224010000Z", legacyToken)
	if got, confirmed := c.readContext(t.Context(), program); got != wantUnified || confirmed {
		t.Fatalf("transient secret-missing with alternate present = (%q, %v), want unconfirmed %q", got, confirmed, wantUnified)
	}

	// 9. Secret disappears (44) and alternate is also missing (44): transitions cleanly to keychain:none.
	setAcct(KeychainAccount, "missing", "", "", "")
	if got, confirmed := c.readContext(t.Context(), program); got != "keychain:none" || !confirmed {
		t.Fatalf("secret-missing with alternate missing = (%q, %v), want (keychain:none, true)", got, confirmed)
	}
}

func TestKeychainStampPublicAPIsWithUnifiedAccount(t *testing.T) {
	program, stateDir, _ := fakeMultiAccountSecurity(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(FileSignInEnv, "")
	if err := os.Unsetenv(FileSignInEnv); err != nil {
		t.Fatal(err)
	}

	prevOS, prevProg, prevFn := RuntimeGOOS, KeychainProgram, KeychainStampFn
	t.Cleanup(func() {
		RuntimeGOOS, KeychainProgram, KeychainStampFn = prevOS, prevProg, prevFn
	})
	RuntimeGOOS, KeychainProgram, KeychainStampFn = "darwin", program, KeychainStamp

	unifiedToken := keyringToken("unified@example.com", "rt-unified", "at-u1")
	const wantAccount = "account:0874dfa7001863c8:c9ea13ed7e57649b"

	marker := filepath.Join(home, ".gemini", KeychainUnifiedSessionFile)
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	acctFile := filepath.Join(stateDir, KeychainUnifiedAccount)
	if err := os.WriteFile(acctFile, []byte("ok\n20261224010000Z\n20261224010000Z\n"+unifiedToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := KeychainStamp(); got != "keychain:"+wantAccount {
		t.Fatalf("KeychainStamp() = %q, want %q", got, "keychain:"+wantAccount)
	}
	if got := ConfirmedKeychainStamp(t.Context()); got != "keychain:"+wantAccount {
		t.Fatalf("ConfirmedKeychainStamp() = %q, want %q", got, "keychain:"+wantAccount)
	}
	missingToken := filepath.Join(home, ".gemini", "antigravity-cli", LegacyTokenFile)
	if got := EffectiveSignInStamp(missingToken, nil); got != wantAccount {
		t.Fatalf("EffectiveSignInStamp() = %q, want %q", got, wantAccount)
	}
	if id, signedIn, storage := DefaultSignIn(missingToken, nil, "darwin", KeychainStamp); id != wantAccount || signedIn != proto.BoolTrue || storage != "keychain" {
		t.Fatalf("DefaultSignIn() = (%q, %v, %q), want (%q, true, keychain)", id, signedIn, storage, wantAccount)
	}

	// Removing the unified item (leaving both unified and legacy absent) reports signed-out.
	if err := os.Remove(acctFile); err != nil {
		t.Fatal(err)
	}
	if got := KeychainStamp(); got != "keychain:none" {
		t.Fatalf("KeychainStamp() after sign-out = %q, want keychain:none", got)
	}
	if got := ConfirmedKeychainStamp(t.Context()); got != "keychain:none" {
		t.Fatalf("ConfirmedKeychainStamp() after sign-out = %q, want keychain:none", got)
	}
	if _, signedIn, _ := DefaultSignIn(missingToken, nil, "darwin", KeychainStamp); signedIn != proto.BoolFalse {
		t.Fatalf("DefaultSignIn() after sign-out signedIn = %v, want false", signedIn)
	}
}
