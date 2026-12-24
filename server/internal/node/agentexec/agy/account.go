package agy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// The agy CLI reads its account once when a process starts, keeps it in memory and writes that account's token back at
// every hourly refresh, so a sign-in made after the warm model.run worker started never reaches it (#10368, #17860).
// The worker's key therefore stamps who the CLI is signed in as via a single storage-agnostic canonical stamp
// (EffectiveSignInStamp) resolved across antigravity-oauth-token in its data directory and, on macOS, the
// login-keychain item (KeychainStamp).
//
// The stamp is the account, not the write. agy rewrites the stored token at every hourly access-token refresh, which
// changes the file's size and mtime and the keychain item's dates for the same account; a stamp of those replaced the
// worker every hour for nothing (#20670). SignInIdentity hashes the token's email and refresh token instead, the same
// identity as the Antigravity companion's integrations/antigravity/lib/sign-in.js.

const (
	KeychainService            = "gemini"
	KeychainAccount            = "antigravity"
	KeychainUnifiedAccount     = "antigravity-unified"
	KeychainUnifiedSessionFile = "antigravity-unified-session"
	KeychainMissing            = 44 // `security` exits 44 when the item does not exist
	KeychainWait               = 5 * time.Second
)

// FileSignInEnv is the agy setting that keeps its sign-in in the token file of its data directory, never the OS
// keyring.
const (
	FileSignInEnv      = "AGY_CLI_FORCE_FILE_TOKEN_STORAGE"
	LegacyTokenFile    = "antigravity-oauth-token"
	UnifiedTokenFile   = "antigravity-oauth-token-unified"
	UnifiedSessionFile = "antigravity-oauth-token-unified-session"
)

// SignInFiles are the sign-in files a model.run's own agy folder links.
var SignInFiles = []string{LegacyTokenFile, UnifiedTokenFile, UnifiedSessionFile}

// ActiveTokenPath returns the OAuth token file agy reads from dataDir under file token storage:
// agy 1.5.31+ reads antigravity-oauth-token-unified when antigravity-oauth-token-unified-session exists,
// and antigravity-oauth-token otherwise (#32446).
func ActiveTokenPath(dataDir string) string {
	if _, err := os.Stat(filepath.Join(dataDir, UnifiedSessionFile)); err == nil {
		return filepath.Join(dataDir, UnifiedTokenFile)
	}
	return filepath.Join(dataDir, LegacyTokenFile)
}

func ResolvedTokenPath(path string) string {
	if filepath.Base(path) == LegacyTokenFile {
		return ActiveTokenPath(filepath.Dir(path))
	}
	return path
}

// KeepsFileSignIn reports whether an agy using dataDir must stay on its token file (#19904, #32446). agy keeps its
// sign-in in the OS keyring, or in its data directory's token file (antigravity-oauth-token, or
// antigravity-oauth-token-unified paired with antigravity-oauth-token-unified-session on agy 1.5.31+) where it can't
// use the keyring (an SSH session, say). After saving a token to the keyring it deletes that file as a leftover copy,
// and without AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1 agy 1.5.31 outside SSH falls back only to the legacy filename. A value
// env already sets wins.
func KeepsFileSignIn(env []string, dataDir string) bool {
	if slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, FileSignInEnv+"=") }) {
		return false
	}
	_, err := os.Stat(ActiveTokenPath(dataDir))
	return err == nil
}

// FileSignInAssignment is the shell assignment that keeps an agy a script starts on dataDir's token file, or ""
// without the file. A value the environment or the shell's startup files set wins.
func FileSignInAssignment(dataDir string) string {
	if !KeepsFileSignIn(nil, dataDir) {
		return ""
	}
	return FileSignInEnv + `="${` + FileSignInEnv + `-1}"`
}

// WithFileSignIn is env with FileSignInEnv set when KeepsFileSignIn says so.
func WithFileSignIn(env []string, dataDir string) []string {
	if !KeepsFileSignIn(env, dataDir) {
		return env
	}
	return append(slices.Clip(env), FileSignInEnv+"=1")
}

// RuntimeGOOS is overridden in tests to exercise macOS Keychain behavior on Linux.
var RuntimeGOOS = runtime.GOOS

// KeychainProgram is the macOS keychain tool; tests point it at a fake.
var KeychainProgram = "/usr/bin/security"

var keychainDate = lazyre.New(`^\s*"(cdat|mdat)"<timedate>=.*?"([0-9]{14}Z)`)

// keychainUnifiedSessionPath locates ~/.gemini/antigravity-unified-session, which agy 1.6.4+ creates
// alongside its macOS Keychain item under account "antigravity-unified".
var keychainUnifiedSessionPath = func() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".gemini", KeychainUnifiedSessionFile)
}

func hasUnifiedKeychainSession() bool {
	path := keychainUnifiedSessionPath()
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

// keychainAccounts returns the macOS Keychain account probe order.
// agy 1.6.4+ stores OAuth credentials under account "antigravity-unified" alongside
// ~/.gemini/antigravity-unified-session, while older releases use "antigravity".
// When both items coexist, the marker picks the active item; when only one exists, falling back to
// the other on exit 44 ensures neither layout is misclassified as signed out.
func keychainAccounts(unifiedSession bool) [2]string {
	if unifiedSession {
		return [2]string{KeychainUnifiedAccount, KeychainAccount}
	}
	return [2]string{KeychainAccount, KeychainUnifiedAccount}
}

// KeychainStampFn is replaced in tests. It defaults to KeychainStamp.
var KeychainStampFn = KeychainStamp

// keychainCache remembers the item's dates and the identity read for them, so the secret is read only after the
// item was written, about once an hour, not at every model.run.
var (
	keychainNow       = time.Now
	keychainRetryWait = time.Minute
)

type keychainCache struct {
	sync.Mutex
	program    string // program binary whose cached reading this is
	stamp      string // the last answer
	account    string // Keychain account name ("antigravity-unified" or "antigravity") dates/identity came from
	dates      string // the dates the identity (or cdat fallback) was read for
	identity   string // non-empty while stamp is cached for program + account + dates
	failedAcct string // account name for failedDate
	failedDate string // last dates whose -w read failed while preserving a resolved identity
	failedAt   time.Time
}

var keychainLast keychainCache

// KeychainStamp answers "keychain:<identity>" for the signed-in account, "keychain:none" without an item, or "" off
// macOS. A failed read keeps the last answer, so a transient failure never looks like a new sign-in.
func KeychainStamp() string {
	if RuntimeGOOS != "darwin" {
		return ""
	}
	return keychainLast.read(KeychainProgram)
}

func (c *keychainCache) read(program string) string {
	stamp, _ := c.readContext(context.Background(), program)
	return stamp
}

// A cached answer after a failed read is useful for display, but cannot authorize worker reuse.
func ConfirmedKeychainStamp(ctx context.Context) string {
	if RuntimeGOOS != "darwin" {
		return ""
	}
	stamp, confirmed := keychainLast.readContext(ctx, KeychainProgram)
	if !confirmed {
		return ""
	}
	return stamp
}

func (c *keychainCache) resetToNone(program string) {
	c.program = program
	c.stamp, c.account, c.dates, c.identity = "keychain:none", "", "", ""
	c.failedAcct, c.failedDate, c.failedAt = "", "", time.Time{}
}

func (c *keychainCache) readContext(parent context.Context, program string) (string, bool) {
	ctx, cancel := context.WithTimeout(parent, KeychainWait)
	defer cancel()
	accounts := keychainAccounts(hasUnifiedKeychainSession())
	acct, dates, missing, ok := runKeychainDates(ctx, program, accounts)
	c.Lock()
	sameProgram := c.program == program
	switch {
	case missing:
		c.resetToNone(program)
		c.Unlock()
		return "keychain:none", true
	case !ok || dates == "":
		defer c.Unlock()
		return c.stamp, false
	case sameProgram && acct == c.account && dates == c.dates && c.identity != "":
		defer c.Unlock()
		return c.stamp, keychainHasResolvedIdentity(c.identity)
	case sameProgram && acct == c.account && acct == c.failedAcct && dates == c.failedDate &&
		keychainHasResolvedIdentity(c.identity) && keychainNow().Sub(c.failedAt) < keychainRetryWait:
		defer c.Unlock()
		return c.stamp, false
	}
	c.Unlock()
	// The item was written since the last read: read the secret from the exact account that matched above.
	// Only a hash of it is kept.
	secret, missing, ok := runKeychainForAccount(ctx, program, acct, true)
	transientSwitch := false
	if missing {
		other := accounts[0]
		if other == acct {
			other = accounts[1]
		}
		_, otherMissing, _ := runKeychainForAccount(ctx, program, other, false)
		if !otherMissing {
			// The matched item disappeared while the alternate candidate still exists or could not be checked;
			// do not misreport keychain:none.
			missing = false
			transientSwitch = true
		}
	}
	c.Lock()
	defer c.Unlock()
	sameProgram = c.program == program
	switch {
	case ctx.Err() != nil || transientSwitch:
		return c.stamp, false
	case missing:
		c.resetToNone(program)
	case ok:
		c.program, c.account, c.dates, c.identity = program, acct, dates, SignInIdentity(string(secret))
		c.stamp = "keychain:" + c.identity
		c.failedAcct, c.failedDate, c.failedAt = "", "", time.Time{}
	default:
		// Unreadable secret (e.g. non-interactive launchd or locked Keychain): keep an already-resolved identity when
		// account and cdat match without advancing c.dates, retrying after keychainRetryWait so a switch is not hidden (#22245).
		if sameProgram && acct == c.account {
			if cdat := keychainCdat(dates); cdat != "" && cdat == keychainCdat(c.dates) && keychainHasResolvedIdentity(c.identity) {
				c.failedAcct, c.failedDate, c.failedAt = acct, dates, keychainNow()
				return c.stamp, false
			}
		}
		fallback := keychainCdatFallback(dates)
		c.program, c.stamp, c.account, c.dates, c.identity = program, fallback, acct, dates, fallback
		c.failedAcct, c.failedDate, c.failedAt = "", "", time.Time{}
	}
	return c.stamp, ok || missing
}

func keychainHasResolvedIdentity(id string) bool {
	return strings.HasPrefix(id, "account:") || strings.HasPrefix(id, "content:")
}

func keychainCdat(dates string) string {
	if parts := strings.Split(dates, ":"); len(parts) >= 2 && parts[1] != "" {
		return parts[1]
	}
	return ""
}

func keychainCdatFallback(dates string) string {
	if cdat := keychainCdat(dates); cdat != "" {
		return "keychain:cdat:" + cdat
	}
	return dates
}

// runKeychainForAccount runs `security find-generic-password` for one Keychain account name, with -w (the secret)
// when secret is set. missing reports that the item does not exist (exit 44); ok that out holds an answer.
func runKeychainForAccount(ctx context.Context, program, account string, secret bool) (out []byte, missing, ok bool) {
	args := []string{"find-generic-password", "-s", KeychainService, "-a", account}
	if secret {
		args = append(args, "-w")
	}
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.WaitDelay = 200 * time.Millisecond
	out, err := cmd.Output()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return out, false, true
	case errors.As(err, &exitErr) && exitErr.ExitCode() == KeychainMissing:
		return nil, true, false
	}
	return nil, false, false
}

// runKeychainDates probes the candidate Keychain accounts in priority order without reading the secret.
// It returns missing=true only when every candidate exits 44; any non-44 error aborts and returns missing=false, ok=false.
func runKeychainDates(ctx context.Context, program string, accounts [2]string) (account, dates string, missing, ok bool) {
	for _, acct := range accounts {
		out, m, found := runKeychainForAccount(ctx, program, acct, false)
		if found {
			parsed := parseKeychainStamp(out)
			if parsed == "" {
				return "", "", false, false
			}
			return acct, parsed, false, true
		}
		if !m {
			return "", "", false, false
		}
	}
	return "", "", true, false
}

func FileStorageMode(env []string) string {
	var raw string
	found := false
	prefix := FileSignInEnv + "="
	for _, kv := range env {
		if val, ok := strings.CutPrefix(kv, prefix); ok {
			raw, found = val, true
		}
	}
	if !found {
		raw, found = os.LookupEnv(FileSignInEnv)
	}
	if !found {
		return "auto"
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true":
		return "force"
	default:
		return "off"
	}
}

func CanonicalKeychainStamp(item string) string {
	if item == "keychain:none" {
		return "none"
	}
	if rest, ok := strings.CutPrefix(item, "keychain:"); ok {
		if strings.HasPrefix(rest, "account:") || strings.HasPrefix(rest, "content:") {
			return rest
		}
	}
	return item
}

func ReadTokenFileState(path string) (identity string, valid bool, exists bool) {
	path = ResolvedTokenPath(path)
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		id, ok := ParseToken(string(data))
		return id, ok, true
	case errors.Is(err, os.ErrNotExist):
		return "", false, false
	default:
		return fmt.Sprintf("stat:%+v", StatFileStamp(path)), false, true
	}
}

// DefaultSignIn answers the default account's sign-in for the profile list: its identity, whether it is signed in, and
// where the sign-in is kept ("file" or "keychain"). A valid token file answers everywhere, and so does the macOS login
// keychain. On Linux and Windows agy keeps a sign-in in the system keyring (Secret Service, Credential Manager), which
// is not read here, so without a valid file the state is unknown, with no storage, rather than signed out with file
// isolation, as the launcher check treats a missing file there (#19638, #37938). Forced file storage leaves the file as
// the only place.
func DefaultSignIn(tokenPath string, env []string, goos string, keychainStamp func() string) (identity string, signedIn proto.OptionalBool, storage string) {
	identity, valid, _ := ReadTokenFileState(tokenPath)
	if valid {
		return identity, proto.BoolTrue, "file"
	}
	if keychain, ok := strings.CutPrefix(keychainStamp(), "keychain:"); ok && keychain != "none" && keychain != "" {
		return keychain, proto.BoolTrue, "keychain"
	}
	if goos != "darwin" && FileStorageMode(env) != "force" {
		return "", proto.BoolUnset, ""
	}
	return identity, proto.BoolFalse, "file"
}

// EffectiveSignInStamp resolves the canonical storage-agnostic sign-in identity for a warm agy worker, matching
// integrations/antigravity/src/sign-in.ts so moving the same account between antigravity-oauth-token and the macOS
// login keychain does not invalidate the worker. It uses the package-level GOOS and keychain seams.
func EffectiveSignInStamp(tokenPath string, env []string) string {
	return effectiveSignInStamp(tokenPath, env, RuntimeGOOS, KeychainStampFn)
}

// EffectiveSignInStampWith is EffectiveSignInStamp with explicit GOOS and keychain-reader seams, so the node package
// can inject its own overridable test variables without an import cycle.
func EffectiveSignInStampWith(tokenPath string, env []string, goos string, keychainStamp func() string) string {
	return effectiveSignInStamp(tokenPath, env, goos, keychainStamp)
}

func effectiveSignInStamp(tokenPath string, env []string, goos string, keychainStamp func() string) string {
	mode := FileStorageMode(env)
	if mode == "off" {
		kc := keychainStamp()
		if kc != "" || goos == "darwin" {
			return CanonicalKeychainStamp(kc)
		}
		fileID, _, exists := ReadTokenFileState(tokenPath)
		if !exists {
			return "none"
		}
		return fileID
	}
	fileID, valid, exists := ReadTokenFileState(tokenPath)
	if mode == "force" || (mode == "auto" && valid) {
		if !exists {
			return "none"
		}
		return fileID
	}
	kc := keychainStamp()
	if kc == "" {
		if !exists {
			return "none"
		}
		return fileID
	}
	canonical := CanonicalKeychainStamp(kc)
	if !exists {
		return canonical
	}
	if canonical == "none" {
		return fileID
	}
	return fileID + " " + canonical
}

const KeyringPrefix = "go-keyring-base64:"

func ParseToken(text string) (identity string, valid bool) {
	raw := strings.TrimSpace(text)
	if raw == "" {
		return "content:" + SignInDigest(""), false
	}
	doc, ok := tokenDocument(raw)
	if !ok {
		return "content:" + SignInDigest(raw), false
	}
	var value struct {
		Email        *string         `json:"id_token_email"`
		Token        json.RawMessage `json:"token"`
		RefreshToken *string         `json:"refresh_token"`
		AccessToken  *string         `json:"access_token"`
	}
	if json.Unmarshal([]byte(doc), &value) == nil {
		refresh := value.RefreshToken
		access := value.AccessToken
		var token struct {
			RefreshToken *string `json:"refresh_token"`
			AccessToken  *string `json:"access_token"`
		}
		if len(value.Token) > 0 && value.Token[0] == '{' && json.Unmarshal(value.Token, &token) == nil {
			refresh = token.RefreshToken
			access = token.AccessToken
		}
		email, rt, at := Deref(value.Email), Deref(refresh), Deref(access)
		if strings.TrimSpace(email) != "" || strings.TrimSpace(rt) != "" {
			return "account:" + SignInDigest(email) + ":" + SignInDigest(rt), true
		}
		return "content:" + SignInDigest(raw), strings.TrimSpace(at) != ""
	}
	return "content:" + SignInDigest(raw), false
}

// tokenDocument is a stored token's JSON text: raw itself, or its decoded value under the keyring prefix. ok is false
// when that is empty or does not decode.
func tokenDocument(raw string) (string, bool) {
	if rest, ok := strings.CutPrefix(raw, KeyringPrefix); ok {
		b, err := base64.StdEncoding.DecodeString(rest)
		if err != nil {
			return "", false
		}
		raw = strings.TrimSpace(string(b))
	}
	return raw, raw != ""
}

// TokenEmail is the email a stored agy token is signed in as (its id_token_email), or "" when it names none. Usage
// keys an account by it (usagequota.AgyAccountKey) so every sign-in of one account, on any computer, is one account.
func TokenEmail(text string) string {
	doc, ok := tokenDocument(strings.TrimSpace(text))
	if !ok {
		return ""
	}
	var value struct {
		Email *string `json:"id_token_email"`
	}
	if json.Unmarshal([]byte(doc), &value) != nil {
		return ""
	}
	return strings.TrimSpace(Deref(value.Email))
}

// SignInIdentity is who a stored agy token belongs to: hashes of its email and refresh token (an access-token
// refresh keeps both), or a hash of the whole value when it does not parse. Nothing in the clear leaves it.
func SignInIdentity(text string) string {
	id, _ := ParseToken(text)
	return id
}

func Deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func SignInDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:16]
}

func parseKeychainStamp(out []byte) string {
	dates := map[string]string{}
	for _, line := range bytes.Split(out, []byte("\n")) {
		if m := keychainDate.FindSubmatch(line); m != nil {
			dates[string(m[1])] = string(m[2])
		}
	}
	if dates["mdat"] == "" {
		return ""
	}
	return "keychain:" + dates["cdat"] + ":" + dates["mdat"]
}

// AccountTrouble reports whether a turn's whole answer is agy's quota or sign-in error line (proto.CLIErrorKind):
// the worker that gave it may hold an account the CLI has since left, so it is not kept for the next request.
func AccountTrouble(text string) bool {
	kind, _ := proto.CLIErrorKind(text)
	return kind == proto.CLIErrorQuota || kind == proto.CLIErrorSignedOut
}
