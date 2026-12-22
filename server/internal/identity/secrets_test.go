package identity

import (
	"path"
	"testing"
)

// DataSecretName is the one classification the path guard, the agent sandbox's lists and `hub doctor` share: known
// credential names by their start (backups included), or any base name ending in a key or credential suffix. It takes
// a base name: matching happens only at the top of a data directory, so a project's same-named file below it is left
// to its caller's depth check.
func TestDataSecretName(t *testing.T) {
	secret := []string{
		"hub.json", "hub.json.bak", "link.json", "tailcat.json", "tailcat-hub.json", "daemons.json",
		"manager.json", "manager.json.before-x", "apns.json", "apns_key.p8", "relay.json", "relay.secret",
		"relay-tunnel.token", "devices.json.migrated", "mail_accounts.json.1",
		"secret.key", "secret.key.bak", "handles.key~", "hub.key-old", "private.pem", "certificate.crt",
		"edge.token", "edge.token.bak", "edge.secret", "edge.password", "db-password.token",
		"hub.json.tmp-12345", // the copy a rewrite renames into place (managerconf.WriteFileAtomic)
	}
	for _, name := range secret {
		if !DataSecretName(name) {
			t.Errorf("%q: want a credential name", name)
		}
	}
	readable := []string{
		"mcp.json", "claude-settings.json", "notes.md",
		"notes.keywords", "notes.pemfile", "notes.p8data", "notes.crtinfo", // suffixes, not extensions
		"edge.tok", "edge.tokens", "edge.secrets", "edge.passwords", // near-miss extensions
		"db-password",     // protected because docker/ is a secret folder, not by its base name
		".hub.json.12345", // the dot-prefixed copy the sandbox alone adds
	}
	for _, name := range readable {
		if DataSecretName(name) {
			t.Errorf("%q: want an ordinary name", name)
		}
	}
}

func TestDataSecretNameCaseInsensitive(t *testing.T) {
	secret := []string{
		"HUB.JSON", "Hub.Json.Bak", "APNS.json", "Manager.JSON", "RELAY.SECRET", "Mail_Accounts.json",
		"AuthKey_12345.P8", "Private.PEM", "Secret.KEY", "Secret.KEY.BAK", "Edge.TOKEN~1", "Cert.CRT", "DB.PASSWORD-old",
	}
	for _, name := range secret {
		if !DataSecretName(name) {
			t.Errorf("%q: want a credential name regardless of case", name)
		}
	}
	readable := []string{
		"MCP.JSON", "NOTES.MD", "Notes.KEYWORDS", "Edge.TOKENS", ".HUB.JSON.12345",
	}
	for _, name := range readable {
		if DataSecretName(name) {
			t.Errorf("%q: want an ordinary name", name)
		}
	}
}

func TestDataCredentialGlobs(t *testing.T) {
	for _, name := range []string{
		"secret.key", ".key", "secret.key.bak", "secret.key.", "handles.key~", "handles.key~1", "hub.key-old",
		"apns.p8", "private.pem", "certificate.crt", "edge.token", "edge.secret", "edge.password",
		"hub.json", "secret.keypad", "secret.key/other", "key", "notes.md", "edge.tokens",
	} {
		want := credentialExt.MatchString(name)
		got := false
		for _, glob := range DataCredentialGlobs() {
			matched, err := path.Match(glob, name)
			if err != nil {
				t.Fatalf("invalid generated glob %q: %v", glob, err)
			}
			got = got || matched
		}
		if got != want {
			t.Errorf("%q: glob match=%v, credential pattern match=%v", name, got, want)
		}
	}
}

// The managed Antigravity profiles folder is closed whole by its fixed home-relative path: disabled or
// deregistered profiles leave their OAuth token files on disk, so the classification never consults a registry.
func TestAgyManagedProfilePath(t *testing.T) {
	inside := []string{
		AgyManagedProfileDir,
		".persona/agy-profiles/",
		".persona//agy-profiles//work",
		".persona/agy-profiles/work",
		".persona/agy-profiles/work/home/.gemini/antigravity-cli/antigravity-oauth-token",
		".Persona/Agy-Profiles/Left/home", // the caller folds case; the classifier normalizes it too
		" .persona/agy-profiles/left ",
		"./.persona/agy-profiles/profiles.json",
	}
	for _, rel := range inside {
		if !AgyManagedProfilePath(rel) {
			t.Errorf("%q: want a managed profile path", rel)
		}
	}
	outside := []string{
		"", ".", "..", ".persona", ".persona/agy-profile",
		".persona/agy-profiles-backup",
		".persona/agy-profiles-backup/work/antigravity-oauth-token", // lookalike sibling must stay open
		".persona/other/agy-profiles/work",                          // anchored at the home root, not any depth
		"work/.persona/agy-profiles",
		"../.persona/agy-profiles",
		".gemini/antigravity-cli/antigravity-oauth-token",
	}
	for _, rel := range outside {
		if AgyManagedProfilePath(rel) {
			t.Errorf("%q: want an ordinary path", rel)
		}
	}
}
