package agy

import (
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
	if got := c.read(filepath.Join(t.TempDir(), "missing-security")); got != last {
		t.Fatalf("failed read: %q, want the last answer %q", got, last)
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
	fallback := c.read(program)
	if want := "keychain:cdat:20261112163904Z"; fallback != want {
		t.Fatalf("unreadable secret = %q, want %q", fallback, want)
	}
	if got := CanonicalKeychainStamp(fallback); got != fallback {
		t.Fatalf("canonical fallback = %q, want %q", got, fallback)
	}
	if again := c.read(program); again != fallback || reads() != 1 {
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
