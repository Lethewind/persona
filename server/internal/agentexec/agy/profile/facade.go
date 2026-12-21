package profile

import (
	"context"
	"io"
	"os"
	"time"
)

// Exported facade for the node root adapters and CLI wiring. The implementations
// keep their domain-internal names; the node package binds thin lowercase
// wrappers so its white-box tests and call sites stay unchanged.

const (
	// Dir is the profiles directory under a Persona home.
	Dir = "agy-profiles"
	// Registry is the registry file name inside Dir.
	Registry = "profiles.json"
	// TokenFile is the legacy Antigravity OAuth token file name.
	TokenFile = "antigravity-oauth-token"
	// Prefix is the launcher prefix for a managed profile.
	Prefix = "agy@"
)

// IDPattern is the accepted profile id grammar.
var IDPattern = agyProfileID

// ValidID reports whether id is a usable profile id.
func ValidID(id string) bool { return validAgyProfileID(id) }

// ValidName reports whether a display name is allowed.
func ValidName(name string) bool { return validAgyProfileName(name) }

// Scope returns the quota/account scope for a profile id.
func Scope(id string) string { return agyProfileScope(id) }

// HomeDir returns the private virtual HOME of a profile.
func HomeDir(home, id string) string { return agyProfileHome(home, id) }

// DataDir returns the native Antigravity data directory shared by a profile.
func DataDir(home string) string { return agyProfileData(home) }

// Load reads the registered profiles from a home.
func Load(home string) ([]Profile, error) {
	ps, err := loadAgyProfiles(home)
	if err != nil {
		return nil, err
	}
	out := make([]Profile, len(ps))
	for i, p := range ps {
		out[i] = p
	}
	return out, nil
}

// EnabledEnv returns the environment for an enabled profile.
func EnabledEnv(home, id string) (map[string]string, error) { return enabledAgyProfileEnv(home, id) }

// Env builds the profile environment map.
func Env(home, id string) map[string]string { return agyProfileEnv(home, id) }

// ProcessEnv merges env into a base environment.
func ProcessEnv(base []string, env map[string]string) []string {
	return agyProfileProcessEnv(base, env)
}

// RunEnv builds the environment for running agy with a profile HOME.
func RunEnv(base []string, home, id string) []string { return agyProfileRunEnv(base, home, id) }

// ReadSignIn reads the profile's sign-in identity and validity.
func ReadSignIn(home, id string) (string, bool, error) { return readAgyProfileSignIn(home, id) }

// ReadSignInAccount is ReadSignIn plus the email the sign-in names, or "" when it names none.
func ReadSignInAccount(home, id string) (identity, email string, signedIn bool, err error) {
	return readAgyProfileSignInAccount(home, id)
}

// Binding maps a sign-in identity to a dedupe binding key.
func Binding(identity string, signedIn bool) string { return agyProfileBinding(identity, signedIn) }

// WriteStatus writes the profile status report.
func WriteStatus(home, id string, asJSON bool, out io.Writer) error {
	return WriteAgyProfileStatus(home, id, asJSON, out)
}

// Login runs the CLI login with an explicit finder.
func LoginWith(ctx context.Context, home, id string, noBrowser bool, in io.Reader, out io.Writer, findBin func() string) error {
	return LoginWithFinder(ctx, home, id, noBrowser, in, out, findBin)
}

// OAuthURL validates and canonicalizes a Google OAuth authorization URL.
func OAuthURL(raw string) string { return agyOAuthAuthorizationURL(raw) }

// LoginOutput is the line-filtering writer for CLI login output.
type LoginOutput = agyLoginOutput

// NewLoginOutput builds a login output filter writing to out.
func NewLoginOutput(out io.Writer) *LoginOutput { return &agyLoginOutput{out: out} }

// LoginURLPattern is the OAuth URL detector used by the login filter.
var LoginURLPattern = agyLoginURL

// NewProfileRecord builds a Profile record.
func NewProfileRecord(id, name string, enabled bool, priority int, at time.Time) Profile {
	return NewProfile(id, name, enabled, priority, at)
}

// SharedHome lists host HOME entries linked into a profile virtual home.
var SharedHome = agyProfileSharedHome

// SharedData lists host data-dir entries linked into a profile data dir.
var SharedData = agyProfileSharedData

// PrivateData lists data entries that must never be symlinked into a profile.
var PrivateData = agyProfilePrivateData

// CheckPrivateData rejects symlinked private data entries.
func CheckPrivateData(data *os.Root) error { return checkAgyProfilePrivateData(data) }

// LinkEntries symlinks the named host entries into dest when present.
func LinkEntries(dest *os.Root, source string, names []string) error {
	return linkAgyProfileEntries(dest, source, names)
}

// Status is the status-report record for one profile.
type Status = agyProfileStatus
