package larkgate

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestLarkCLIReadOnlyArgs(t *testing.T) {
	needsLarkGate(t)
	cfg := proto.AssistantLark{Rules: []proto.LarkRule{
		{Method: "CLI", Path: "auth/status", Action: "deny"},
		{Method: "GET", Path: "/confirm", Action: "confirm"},
	}}
	const (
		unproven = "node-larkgate.readonly_required"
		denied   = "node-larkgate.runtime_denied"
	)
	for _, tc := range []struct{ line, risk, want string }{
		{"--help", "", ""}, {"api GET /me", "", ""}, {"im +chat-messages-list", "read", ""},
		{"auth status", "", denied}, {"api GET /confirm", "", denied},
		{"im +chat-messages-list", larkCLIMissing, unproven},
		{"im +messages-send --chat-id oc_1 --text hi", "read", unproven},
		{"im --as user +messages-reply", "write", unproven},
		{"api POST /messages", "", unproven},
		{"api GET /me --data @file", "", unproven},
		{"im +chat-messages-list --output=file", "read", unproven},
		{"im +messages-resources-download --file-key x", "read", unproven},
		{"auth login", "", unproven},
		{"--profile other auth status", "", unproven},
		{"unknown operation", "", unproven},
	} {
		for _, actual := range []bool{false, true} {
			risk := func([]string) string { return tc.risk }
			if got := proveLarkCLIReadOnlyArgs(cfg, strings.Fields(tc.line), risk, false, actual); got != tc.want {
				t.Errorf("%q (actual %v): reason %q, want %q", tc.line, actual, got, tc.want)
			}
		}
	}
	// Only the runtime sees literal argv. A hook cannot assume that a
	// dollar sign in a route will survive shell expansion.
	args := []string{"api", "GET", "/items/$id"}
	if got := proveLarkCLIReadOnlyArgs(cfg, args, nil, false, false); got != unproven {
		t.Errorf("hook route: %q", got)
	}
	if got := proveLarkCLIReadOnlyArgs(cfg, args, nil, false, true); got != "" {
		t.Errorf("runtime route: %q", got)
	}
}
