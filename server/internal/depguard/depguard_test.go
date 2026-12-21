package depguard

import (
	"slices"
	"strings"
	"testing"
)

func TestUnderIsSegmentAware(t *testing.T) {
	cases := []struct {
		pkg  string
		root string
		want bool
	}{
		{"internal/hub", "internal/hub", true},
		{"internal/hub/rewind", "internal/hub", true},
		{"internal/hub/inboxdelta", "internal/hub", true},
		{"internal/hub/a/b", "internal/hub", true},
		{"internal/hubfoo", "internal/hub", false},
		{"internal/hubclient", "internal/hub", false},
		{"internal/hubedgex", "internal/hubedge", false},
		{"internal/relayproto", "internal/relay", false},
		{"internal/relay/x", "internal/relay", true},
	}
	for _, tc := range cases {
		if got := Under(tc.pkg, tc.root); got != tc.want {
			t.Errorf("Under(%q, %q) = %v, want %v", tc.pkg, tc.root, got, tc.want)
		}
	}
}

func TestIsHubOwnCoversTheWholeHubTree(t *testing.T) {
	for _, pkg := range []string{
		"internal/hub",
		"internal/hub/rewind",
		"internal/hub/inboxdelta",
		"internal/hub/inboxdelta/deltatest",
		"internal/hub/a/b",
		"cmd/persona-hub",
		"internal/hubcli",
		"internal/hubedge",
		"internal/apns",
	} {
		if !IsHubOwn(pkg) {
			t.Errorf("IsHubOwn(%q) = false, want true", pkg)
		}
	}
}

func TestIsHubOwnRejectsLookAlikePrefixes(t *testing.T) {
	for _, pkg := range []string{"internal/hubfoo", "internal/hubclient", "internal/hubedgex", "internal/hub2"} {
		if IsHubOwn(pkg) {
			t.Errorf("IsHubOwn(%q) = true, want false: a prefix must match a whole path segment", pkg)
		}
	}

	// internal/hubclient is a Shared package. The hub may link it through Shared exact-match, but never because the
	// "internal/hub" root prefixes it.
	if !HubAllowed("internal/hubclient") {
		t.Error("HubAllowed(internal/hubclient) = false, want true via Shared")
	}
}

func TestHubAllowedMatchesSharedAndExceptionsExactly(t *testing.T) {
	// A Shared root itself is allowed exactly.
	if !HubAllowed("internal/db") {
		t.Error("HubAllowed(internal/db) = false, want true for the exact Shared entry")
	}
	// A Shared subpackage is allowed only because it is listed on its own.
	if !HubAllowed("internal/conversationlog/logwire") {
		t.Error("HubAllowed(internal/conversationlog/logwire) = false, want true: explicitly listed Shared subpackage")
	}
	// An unlisted subpackage of a Shared root is not implicitly allowed (the rule stays exact).
	for _, pkg := range []string{
		"internal/conversationlog/notListed",
		"internal/conversationlog/logwire/extra",
		"internal/foo/sub",
	} {
		if HubAllowed(pkg) {
			t.Errorf("HubAllowed(%q) = true, want false: Shared entries must not open their subtree", pkg)
		}
	}

	// HubExceptions are exact too: the listed extension subpackages pass, an unlisted one does not.
	if !HubAllowed("internal/extension") {
		t.Error("HubAllowed(internal/extension) = false, want true")
	}
	if !HubAllowed("internal/extension/sandbox") {
		t.Error("HubAllowed(internal/extension/sandbox) = false, want true: explicitly listed exception")
	}
	if HubAllowed("internal/extension/unlisted") {
		t.Error("HubAllowed(internal/extension/unlisted) = true, want false: HubExceptions must stay exact")
	}
}

func TestHubAllowedAcceptsEveryListedEntry(t *testing.T) {
	for _, pkg := range HubOwn {
		if !HubAllowed(pkg) {
			t.Errorf("HubAllowed(%q) = false for a HubOwn entry", pkg)
		}
	}
	for _, pkg := range Shared {
		if !HubAllowed(pkg) {
			t.Errorf("HubAllowed(%q) = false for a Shared entry", pkg)
		}
	}
	for _, pkg := range HubExceptions {
		if !HubAllowed(pkg) {
			t.Errorf("HubAllowed(%q) = false for a HubExceptions entry", pkg)
		}
	}
}

func TestHubOwnHasOneHubTreeRootOnly(t *testing.T) {
	if !slices.Contains(HubOwn, "internal/hub") {
		t.Fatal("HubOwn must contain the \"internal/hub\" prefix root")
	}
	for _, root := range HubOwn {
		if strings.HasPrefix(root, "internal/hub/") {
			t.Errorf("HubOwn entry %q is redundant: \"internal/hub\" already covers the whole subtree; remove the "+
				"per-subpackage enumeration so hub splits do not touch this list", root)
		}
	}
}

// TestNodeAgentExecBoundaryIsSegmentAware pins the Wave 10 manager negative
// assertion: only the re-homed internal/node/agentexec execution root and its
// subtree are forbidden; the legacy top-level contract and the Shared agentdesc
// leaf remain allowed, and a prefix look-alike must not match.
func TestNodeAgentExecBoundaryIsSegmentAware(t *testing.T) {
	for _, pkg := range []string{
		"internal/node/agentexec",
		"internal/node/agentexec/codex",
		"internal/node/agentexec/codex/codexdaemon",
	} {
		if !IsNodeAgentExec(pkg) || !ManagerForbiddenDeviceDep(pkg) {
			t.Errorf("%q must be forbidden for the manager", pkg)
		}
	}
	for _, pkg := range []string{
		"internal/node/agentexecutive", // prefix look-alike, different segment
		"internal/node/agent",
		"internal/agentexec", // legacy top-level contract still embedded by persona-manager node
		"internal/agentexec/builtin",
		"internal/agentdesc", // plane-neutral Shared leaf
		"internal/node",
		"internal/node/secgate",
	} {
		if IsNodeAgentExec(pkg) || ManagerForbiddenDeviceDep(pkg) {
			t.Errorf("%q must remain allowed for the manager (not the re-homed execution root)", pkg)
		}
	}
}

// TestAgentDescIsShared keeps the plane-neutral descriptor leaf on the Shared
// list so the hub's exact-match allow rule and the manager link guards agree.
func TestAgentDescIsShared(t *testing.T) {
	if !slices.Contains(Shared, "internal/agentdesc") {
		t.Fatal("internal/agentdesc must be listed in depguard.Shared")
	}
	if !HubAllowed("internal/agentdesc") {
		t.Error("the hub must be allowed to link the Shared internal/agentdesc leaf")
	}
}

// TestDualHostCollectorsAreRegistered pins the Wave 10 (#33387) dual-host
// classification: usagemeter/local is a collector linked by both the manager
// (embedded local node) and the standalone node, deliberately left at its
// top-level path by W10-2; its parent usagemeter stays a Shared pure classifier
// and the hub must not link the /local collector.
func TestDualHostCollectorsAreRegistered(t *testing.T) {
	if !slices.Contains(DualHostCollectors, "internal/usagemeter/local") {
		t.Fatal("internal/usagemeter/local must be registered as a dual-host collector")
	}
	for _, pkg := range []string{"internal/usagemeter/local", "internal/usagemeter/local/sources"} {
		if !IsDualHostCollector(pkg) {
			t.Errorf("IsDualHostCollector(%q) = false, want true", pkg)
		}
	}
	if IsDualHostCollector("internal/usagemeter") {
		t.Error("the Shared pure classifier internal/usagemeter root is not itself the /local collector")
	}
	if !slices.Contains(Shared, "internal/usagemeter") {
		t.Error("internal/usagemeter pure classifier must stay Shared")
	}
	if HubAllowed("internal/usagemeter/local") {
		t.Error("the hub must not link the dual-host internal/usagemeter/local collector")
	}
}
