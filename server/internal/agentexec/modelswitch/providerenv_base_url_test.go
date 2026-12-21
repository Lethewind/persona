package modelswitch

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// The node writes a managed launcher's three settings files (the start's "<launcher>-settings.json", the sign-in
// check's "-auth-settings.json" and the hooks-as-plugin start's "-env-settings.json") from one call, providerEnv(l, "",
// "", false) through node managedSettingsEnv, so they agree whenever the launcher the hub gave agrees with itself. The
// env's ANTHROPIC_BASE_URL wins over base_url: a launcher with a public base_url and a loopback env address ran every
// file against the loopback one (#36162), which is why the manager puts one address in both for each computer
// (assistant/models/models_launchers_baseurl.go).
func TestProviderEnvBaseURLFollowsTheDeliveredLauncher(t *testing.T) {
	const public, loopback = "https://gw.example.com", "http://127.0.0.1:8088"
	for _, c := range []struct {
		name string
		l    proto.ManagedLauncher
		want string
	}{
		{"base only", proto.ManagedLauncher{Name: "gate", BaseURL: public, Model: "m1"}, public},
		{"base and env agree", proto.ManagedLauncher{Name: "gate", BaseURL: public, Model: "m1", Env: "ANTHROPIC_BASE_URL=" + public}, public},
		{"the env's address wins", proto.ManagedLauncher{Name: "gate", BaseURL: public, Model: "m1", Env: "ANTHROPIC_BASE_URL=" + loopback}, loopback},
	} {
		if got := providerEnv(c.l, "", "", false)["ANTHROPIC_BASE_URL"]; got != c.want {
			t.Fatalf("%s: ANTHROPIC_BASE_URL %q, want %q", c.name, got, c.want)
		}
	}
}
