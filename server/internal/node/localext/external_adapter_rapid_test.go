package localext

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidExternalModelIDOracle is an independent differential property for
// the adapter model-id rule: ExternalAdapterModelID must accept exactly the
// ids proto.ValidModelID accepts that also carry no scheme, marker or path
// separator, and must reject every generated injection vector. The oracle
// recomputes the same predicates directly rather than calling the rule.
func TestRapidExternalModelIDOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		id := rapid.StringMatching(`[A-Za-z0-9~./_:\[\]@-]{1,80}`).Draw(rt, "model-id")
		got := ExternalAdapterModelID(id)

		oracle := proto.ValidModelID(id) &&
			!strings.Contains(id, "//") &&
			!strings.Contains(strings.ToLower(id), "www.")
		lower := strings.ToLower(id)
		for _, scheme := range []string{"http:", "https:", "file:", "mailto:", "data:", "ftp:", "ssh:"} {
			if strings.HasPrefix(lower, scheme) {
				oracle = false
			}
		}
		if got != oracle {
			rt.Fatalf("ExternalAdapterModelID(%q) = %v, independent oracle = %v", id, got, oracle)
		}
	})
}

// TestRapidExternalInventoryNeverAcceptsInjection mutates a valid inventory
// with one forbidden value at a time and asserts validation rejects it. Each
// vector is chosen per field against the field's actual grammar (display text
// allows slashes and dots but forbids schemes, option markers and shell
// metacharacters; identifiers use the token grammar).
func TestRapidExternalInventoryNeverAcceptsInjection(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		inv := externalRulesRapidInventory()
		field := rapid.IntRange(0, 4).Draw(rt, "field")
		var bad string
		switch field {
		case 0: // target ID token grammar
			bad = rapid.SampledFrom([]string{"--target", "a b", "a/b", "id;x", "a=b"}).Draw(rt, "bad-id")
			inv.Targets[0].ID = bad
		case 1: // display text grammar
			bad = rapid.SampledFrom([]string{"https://evil.example/x", "EXAMPLE_KEY=v", "local\nsecret",
				"--exec", "a`b", "a$b"}).Draw(rt, "bad-name")
			inv.Targets[0].Name = bad
		case 2: // engine token grammar
			bad = rapid.SampledFrom([]string{"claude-code;exec", "engine/x", "eng ine"}).Draw(rt, "bad-engine")
			inv.Targets[0].Engine = bad
		case 3: // model ID grammar
			bad = rapid.SampledFrom([]string{"https://evil/m", "a//b", "--model", "a+b"}).Draw(rt, "bad-model-id")
			inv.Targets[0].Models[0].ID = bad
		case 4: // model display text grammar
			bad = rapid.SampledFrom([]string{"See https://example.com/private", "m--x", "m\nx", "m`x"}).Draw(rt, "bad-model-name")
			inv.Targets[0].Models[0].Name = bad
		}
		if err := ValidateExternalInventory(&inv); err == nil {
			rt.Fatalf("validated inventory with injected %q in field %d: %+v", bad, field, inv.Targets[0])
		}
	})
}

func externalRulesRapidInventory() proto.ExternalInventory {
	return proto.ExternalInventory{Protocol: proto.ExternalAdapterProtocol, Targets: []proto.ExternalTarget{{
		ID: "claude-code_0123456789abcdef0123456789abcdef", Name: "Local model service", Engine: "claude-code",
		Revision: "sha256:" + strings.Repeat("a", 64), CredentialState: "configured",
		Capabilities: proto.ExternalCapabilities{Contexts: []string{"main-chat"}, Runtimes: []string{"cli"}, Platforms: []string{"posix"}},
		Models: []proto.AgentModel{{ID: "example-model", Name: "Example model", Default: true,
			Efforts: []string{"low", "high"}, DefaultEffort: "high"}},
	}}}
}
