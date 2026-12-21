package modelswitch_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

// fingerprintOf replicates the node root's Node.fingerprintOf preparation over
// the typed domain core: the model name is pulled before turn-field clearing,
// FingerprintFields applies the effective source/origin policy, and the
// managed catalog entry (when present) is appended via FingerprintBytes.
// These suites moved from internal/node (W10-1b3) and keep every assertion.
func fingerprintOf(m modelswitch.Execution, turn bool, catalog proto.ManagedLauncher, hasCatalog bool) string {
	model := m.Model
	m = modelswitch.FingerprintFields(m, turn)
	return modelswitch.FingerprintBytes(m, model, catalog, hasCatalog)
}

func TestModelFingerprintTracksManagedProviderChanges(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "")
	option := modelswitch.Execution{Model: "specific", Fingerprint: "binding"}
	first := fingerprintOf(option, true, proto.ManagedLauncher{Name: "provider", Model: "default", APIKey: "key-one"}, true)
	second := fingerprintOf(option, true, proto.ManagedLauncher{Name: "provider", Model: "default", APIKey: "key-two"}, true)
	if first == second {
		t.Fatal("credential change reused old process")
	}
	if first == fingerprintOf(modelswitch.Execution{Model: "different", Fingerprint: "binding"}, true, proto.ManagedLauncher{Name: "provider", Model: "default", APIKey: "key-one"}, true) {
		t.Fatal("model change reused old process")
	}
}

// Every provider field (#2455) is in the fingerprint.
func TestModelFingerprintTracksProviderFields(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "")
	base := proto.ManagedLauncher{Name: "p", Kind: "api", BaseURL: "https://gw.example.com", APIKey: "sk-test-k", Model: "m"}
	opt := modelswitch.Execution{Model: "m", Fingerprint: "b"}
	plain := fingerprintOf(opt, true, base, true)
	for name, change := range map[string]func(*proto.ManagedLauncher){
		"models":         func(l *proto.ManagedLauncher) { l.Models = []proto.ProviderModel{{ID: "m", ContextWindow: 1000000}} },
		"opus":           func(l *proto.ManagedLauncher) { l.OpusModel = "o" },
		"sonnet":         func(l *proto.ManagedLauncher) { l.SonnetModel = "s" },
		"haiku":          func(l *proto.ManagedLauncher) { l.HaikuModel = "h" },
		"fable":          func(l *proto.ManagedLauncher) { l.FableModel = "f" },
		"subagent force": func(l *proto.ManagedLauncher) { l.SubagentForce = true },
		"headers":        func(l *proto.ManagedLauncher) { l.Headers = "X-Test: 1" },
		"proxy":          func(l *proto.ManagedLauncher) { l.Proxy = "http://proxy.example.com" },
		"no proxy":       func(l *proto.ManagedLauncher) { l.NoProxy = "localhost" },
		"timeout":        func(l *proto.ManagedLauncher) { l.TimeoutMS = 1 },
		"compact":        func(l *proto.ManagedLauncher) { l.CompactWindow = 1 },
		"max context":    func(l *proto.ManagedLauncher) { l.MaxContext = 1 },
		"effort":         func(l *proto.ManagedLauncher) { l.Effort = "high" },
	} {
		l := base
		change(&l)
		if fingerprintOf(opt, true, l, true) == plain {
			t.Errorf("%s change reused old process", name)
		}
	}
}

func TestCodexProcessKeysUseEffectiveSource(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "")
	prepared := modelswitch.Execution{Model: "model-a", Fingerprint: "choice", ProcFingerprint: "provider"}
	// codexTestNode has no managed "codex" catalog, so the root fingerprint
	// path passes hasCatalog=false with the zero entry.
	keys := []struct {
		name string
		turn bool
	}{{"executionFingerprint", true}, {"processKey", false}}
	for _, key := range keys {
		want := fingerprintOf(prepared, key.turn, proto.ManagedLauncher{}, false)
		first := prepared
		first.Source = modelhttp.Source{Role: "main", Session: "public-chat"}
		if fingerprintOf(first, key.turn, proto.ManagedLauncher{}, false) != want {
			t.Fatal("assigning a session to the default source changed process identity")
		}
		changed := first
		changed.Source.Role = "leader"
		if fingerprintOf(changed, key.turn, proto.ManagedLauncher{}, false) == want {
			t.Fatal("a role change must invalidate the process")
		}
		changed = first
		changed.SupervisionInstructions = "Apply the updated review policy."
		if fingerprintOf(changed, key.turn, proto.ManagedLauncher{}, false) == want {
			t.Fatal("a policy change must invalidate the process")
		}
		taskImplicit := prepared
		taskImplicit.Origin = "task"
		taskExplicit := prepared
		taskExplicit.Source = modelhttp.Source{Role: "background", Session: "task-chat"}
		if fingerprintOf(taskImplicit, key.turn, proto.ManagedLauncher{}, false) == want {
			t.Fatal("background task origin must not share a main-role process key")
		}
		if fingerprintOf(taskImplicit, key.turn, proto.ManagedLauncher{}, false) != fingerprintOf(taskExplicit, key.turn, proto.ManagedLauncher{}, false) {
			t.Fatal("implicit task origin and explicit background source must share process identity")
		}
	}
}
