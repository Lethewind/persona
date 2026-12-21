package main

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/depguard"
)

// The manager's program links none of the hub's own packages (its server, its edge, its command line and the web app
// it serves, push and the relay's), on every platform the guards check (docs/server/server.md "Programs"). The
// manager talks to the hub over the bus only. HubOwn is prefix-matched, so an extracted internal/hub subpackage is
// rejected here as well without being listed separately.
func TestPersonaManagerDoesNotLinkTheHub(t *testing.T) {
	for _, target := range depguard.Platforms {
		goos, goarch, _ := strings.Cut(target, "/")
		for _, dep := range depguard.Deps(t, ".", goos, goarch) {
			if depguard.IsHubOwn(dep) {
				t.Errorf("persona-manager (%s) links %s, the hub's", target, dep)
			}
		}
	}
}

// TestPersonaManagerDoesNotLinkTheNodeAgentExecRoot pins the Wave 10 (#33387) device-plane boundary. W10-1 sinks the
// agentexec execution domain under internal/node/<domain>; the descriptor facts themselves live in the plane-neutral
// Shared leaf internal/agentdesc, which the control plane (assistant/models) links directly. The manager may embed the
// local node (persona-manager node) and therefore still links the legacy top-level internal/agentexec contract and its
// builtin forwarding shell, but it must never link the re-homed internal/node/agentexec execution root, directly or
// through a non-Shared leaf. This is a forward tripwire: the root is absent until the W10-1 sink lands, and any later
// manager dependency that pulls it fails here on every platform.
func TestPersonaManagerDoesNotLinkTheNodeAgentExecRoot(t *testing.T) {
	for _, target := range depguard.Platforms {
		goos, goarch, _ := strings.Cut(target, "/")
		deps := depguard.Deps(t, ".", goos, goarch)
		var linksSharedDesc bool
		for _, dep := range deps {
			if depguard.ManagerForbiddenDeviceDep(dep) {
				t.Errorf("persona-manager (%s) links %s, the re-homed device execution root %s: "+
					"reach agent descriptors through the Shared internal/agentdesc leaf instead",
					target, dep, depguard.NodeAgentExecRoot)
			}
			if dep == "internal/agentdesc" {
				linksSharedDesc = true
			}
		}
		if !linksSharedDesc {
			t.Errorf("persona-manager (%s) does not link the Shared internal/agentdesc descriptor leaf: "+
				"the control-plane descriptor path must stay on the plane-neutral leaf", target)
		}
	}
}
