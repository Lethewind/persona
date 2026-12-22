package execpolicy

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestGateRouteUsesWholePrefixSegments(t *testing.T) {
	for _, prefix := range []string{"agent/v1", "/agent/v1", "/agent/v1/"} {
		if got := GatePathPrefix(prefix); got != "/agent/v1" {
			t.Errorf("prefix %q produced %q", prefix, got)
		}
		for _, test := range []struct{ path, want string }{
			{"/agent/v1/private", "/private"},
			{"agent/v1/private", "/private"},
			{"/agent/v10/private", "/agent/v10/private"},
			{"/agent/v1", "/"},
			{"/private", "/private"},
		} {
			if got := GateRelativePath(test.path, prefix); got != test.want {
				t.Errorf("path %q with prefix %q produced %q, want %q", test.path, prefix, got, test.want)
			}
		}
	}
}

func TestEditedGateRequiresOriginalRelaySocket(t *testing.T) {
	old := proto.CommandGate{Command: "example", Relay: true, SocketEnv: "FIRST_SOCKET", Auth: &proto.GateAuth{}}
	cfg := proto.AssistantLark{Gates: []proto.CommandGate{{Command: "other"}, old}}
	if got := EditedGateIndex(old, cfg.Gates); got != 1 {
		t.Fatalf("original relay after reorder: gate %d", got)
	}
	cfg.Gates[1].SocketEnv = "SECOND_SOCKET"
	if got := EditedGateIndex(old, cfg.Gates); got != -1 {
		t.Fatalf("edit followed a changed relay to gate %d", got)
	}
}
