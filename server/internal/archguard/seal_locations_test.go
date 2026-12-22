package archguard

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every place in the server that seals, or makes a key box, counted per file (package secretkey itself aside). A new
// one fails here: if it seals with the manager's secret.key, put where it keeps what it seals into db.sealedTables or
// db.sealedSettings (the key rotation re-seals only those, then deletes the old key), and then the count. Values that
// never reach the database count too (the mail OAuth state in a URL).
func TestPlacesThatSealAreKnown(t *testing.T) {
	want := map[string]int{
		// the manager's secret.key
		"internal/assistant/service.go":                              2, // its box; and reg.Seal(), which closes the kernel's registry and holds no key
		"internal/assistant/models/models_launchers.go":              2, // sealKey: launchers.managed
		"internal/assistant/models/models_launchers_save.go":         3, // its calls: launchers.managed
		"internal/assistant/models/models_import.go":                 1, // launchers.managed: key, headers and env
		"internal/assistant/models/models_launchers_scope.go":        1, // launchers.machine_keys
		"internal/assistant/models/launcher_secrets.go":              1, // sealKey: a reference in key_sealed, launchers.managed / launchers.machine_keys
		"internal/assistant/models/keyrotate.go":                     1, // the rotation itself
		"internal/assistant/models/execution_channels.go":            1, // execution.channels (and its ledger): headers
		"internal/assistant/models/execution_channel_credentials.go": 2, // execution.channels (and its ledger): key and its reference
		"internal/assistant/models/execution_extension_channels.go":  1, // execution.channels: an adopted extension channel's headers
		"internal/extmgr/manager.go":                                 3, // its box, sealKey
		"internal/extmgr/extensions.go":                              1, // hubSealer: the registry's plugin_secrets
		"internal/extmgr/extension_secrets.go":                       1,
		"internal/extmgr/bots.go":                                    1, // bots.feishu
		"internal/extmgr/bots_register.go":                           2, // bots.feishu: the registration's device code and app secret
		"internal/extmgr/larksync_host.go":                           1, // larkSyncHost.SealSecret: bots.feishu.sync, .sync.bots and .sync.bindings (user tokens)
		"internal/extmgr/larkmeeting_host.go":                        1, // larkMeetingHost.SealSecret: bots.feishu.meeting_joins (a waiting join's meeting password)
		"internal/extmgr/meetings_api.go":                            1, // meetingsHost.SealSecret: meetings.bookings (a booking's passcode)
		"internal/extmgr/connectors.go":                              1, // connector_secrets
		"internal/extmgr/secret_kept.go":                             1, // secrets.launcher_kept: the launcher and extension secrets a provider gave
		"internal/extmgr/secret_words.go":                            1, // secrets.described: references' words a provider gave
		"internal/extmgr/extension_market_edit.go":                   1, // plugin_markets.token_sealed
		"internal/extmgr/extension_market_routes.go":                 1, // plugin_markets.token_sealed
		"internal/extension/registry_settings.go":                    1, // plugin_secrets
		"internal/extmgr/mailhost/store.go":                          2, // rewrap mail_accounts and mail.microsoft_client for the process pipe and back
		"extensions/mail/store.go":                                   1, // transport box for accounts, Microsoft settings and sign-in state
		"extensions/mail/program/box.go":                             1, // AES-GCM with only the derived Mail key
		"internal/devices/sharing.go":                                2, // its box and sealShareToken: agent_shares.token_sealed
		// other keys
		"internal/assistant/knowledge/kb_owner.go": 1, // handles.key's cipher for the owner record
		"internal/hub/secretkey.go":                3, // the hub's own secret.key
		"internal/hub/federation/peer_pair.go":     2, // the hub's key: linked hubs' tokens
		// Host port/forwarding seams for the moved peer core; the actual Seal
		// calls remain the two above in peer_pair.go.
		"internal/hub/federation/host.go":                      1, // federation.Host SealKey port
		"internal/hub/federation/host_aliases.go":              2, // lowercase sealKey forward + Host call
		"internal/hub/peer_federation.go":                      2, // root federationPort SealKey adapter
		"internal/hub/devices_service.go":                      1, // the hub's key: the computers' connector credentials
		"internal/hub/previeworigin/previeworigin.go":          1, // the hub's HKDF-derived session key: self-contained preview session cookies, never stored
		"internal/modules/health/offline_catalog.go":           1, // a random key in memory: five-minute exercise-image links, never stored
		"internal/hub/artifacts_store.go":                      1, // the hub's key via HKDF ("persona/artifacts/link-seal/v1"): published_artifacts.token_sealed
		"internal/operations/dr/crypto.go":                     1, // offline PSDR0001 DR archive chunk encryption (AES-256-GCM), never stored in Postgres
		"internal/hub/push_transport.go":                       1, // a phone's push key (pushcrypto)
		"internal/pushcrypto/pushcrypto.go":                    1, // HPKE to a phone
		"internal/webpush/webpush.go":                          1, // RFC 8291 to a browser's subscription keys: a message, never stored
		"internal/proto/secretenv.go":                          1, // HPKE to a node's one-time stage key: a hand-off, never stored
		"internal/proto/secretstore.go":                        1, // HPKE to the provider node's one-time key: write values, never stored by Persona
		"internal/relay/relay.go":                              1, // the push relay's grants
		"internal/modules/screen-share/screenlink/udp_wire.go": 1, // a live screen's UDP packets: keys from the direct route's TLS exporter, never stored
		"internal/extmgr/browser_cookies_sync.go":              1, // ephemeral per-hub random AES-256-GCM relay key for cross-machine cookie sync, never stored
	}
	lineComment := regexp.MustCompile(`(?m)^\s*//.*$`) // comments may name them freely
	seal := regexp.MustCompile(`\.Seal\(|[sS]ealKey\(|\.encrypt\(|SealWith(AAD)?\(|secretkey\.New`)
	got := map[string]int{}
	root := filepath.Join("..", "..")
	for _, dir := range []string{"internal", "cmd", "extensions"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			if strings.HasPrefix(rel, "internal/secretkey/") {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if n := len(seal.FindAllIndex(lineComment.ReplaceAll(b, nil), -1)); n > 0 {
				got[rel] = n
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for f, n := range got {
		if want[f] != n {
			t.Errorf("%s seals in %d places, %d known: if with the manager's secret.key, add where it keeps them to "+
				"db.sealedTables or db.sealedSettings; then the count here", f, n, want[f])
		}
	}
	for f := range want {
		if got[f] == 0 {
			t.Errorf("%s no longer seals: drop it here", f)
		}
	}
}
