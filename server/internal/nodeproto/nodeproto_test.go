package nodeproto

import (
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"testing"
)

// A node built from this code must be one its own manager drives, and speak a range that overlaps it.
func TestANodeOfThisBuildIsCompatibleWithItsManager(t *testing.T) {
	for _, c := range Required {
		if !slices.Contains(Announced, c) {
			t.Errorf("required capability %q is not announced", c)
		}
	}
	seen := map[string]bool{}
	for _, c := range Announced {
		if c == "" || seen[c] {
			t.Errorf("capability %q is empty or announced twice", c)
		}
		seen[c] = true
	}
	if MinVersion > Version || MinManagerVersion > Version || MinVersion < 1 {
		t.Errorf("protocol range: version %d, min node %d, min manager %d", Version, MinVersion, MinManagerVersion)
	}
}

// The contract stays pure: no imports at all, so neither side drags the other in through it.
func TestContractImportsNothing(t *testing.T) {
	pkgs, err := parser.ParseDir(token.NewFileSet(), ".", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pkgs {
		for name, f := range p.Files {
			if p.Name == "nodeproto" && len(f.Imports) > 0 && name != "nodeproto_test.go" {
				t.Errorf("%s imports %d packages: the node contract imports nothing", name, len(f.Imports))
			}
		}
	}
}

// The lane table is one list per lane: no name on two, none twice, and the node_lanes_v1 capability announced with it.
func TestLaneTable(t *testing.T) {
	seen := map[string]string{}
	for lane, names := range map[string][]string{"control": ControlLane, "bulk": BulkLane} {
		for _, n := range names {
			if n == "" {
				t.Fatalf("%s: an empty name", lane)
			}
			if other, ok := seen[n]; ok {
				t.Fatalf("%s is on %s and %s", n, other, lane)
			}
			seen[n] = lane
		}
	}
	if !slices.Contains(Announced, NodeLanes) {
		t.Fatalf("%s is not announced", NodeLanes)
	}
}

func TestValidScratchID(t *testing.T) {
	valid := []string{
		"todo_1234567890abcdef",
		"t1",
		"Task-Alpha_01",
		"0",
		strings.Repeat("a", 96),
	}
	for _, id := range valid {
		if !ValidScratchID(id) {
			t.Errorf("ValidScratchID(%q) = false, want true", id)
		}
	}
	invalid := []string{
		"",
		".",
		"..",
		"../assistant",
		"..\\assistant",
		"todo/sub",
		"todo\\sub",
		".persona-managed",
		"-leading-dash",
		"_leading_underscore",
		"todo.with.dot",
		"todo with space",
		"todo\x00null",
		"todo:colon",
		strings.Repeat("a", 97),
	}
	for _, id := range invalid {
		if ValidScratchID(id) {
			t.Errorf("ValidScratchID(%q) = true, want false", id)
		}
	}
}

func TestScratchWorkspaceCapabilityAnnounced(t *testing.T) {
	if !slices.Contains(Announced, ScratchWorkspace) {
		t.Fatalf("Announced lacks %q", ScratchWorkspace)
	}
}

func TestSpaceWorkspaceCapabilityAnnounced(t *testing.T) {
	if !slices.Contains(Announced, SpaceWorkspace) {
		t.Fatalf("Announced lacks %q", SpaceWorkspace)
	}
}

func TestRepoAdaptersCapabilityRequiresLocalRegistration(t *testing.T) {
	if slices.Contains(Announced, RepoAdapters) || slices.Contains(Required, RepoAdapters) {
		t.Fatalf("%q must depend on a node's local adapter registration", RepoAdapters)
	}
}

// node_instance_v1 is announced: every node built from this code reports its instance in node.info.
// A node answers its manager's telemetry.spans (proto.MethodTelemetrySpans): the manager asks only a node that says so.
func TestTelemetryRelayIsAnnounced(t *testing.T) {
	if !slices.Contains(Announced, TelemetryRelay) {
		t.Fatal("telemetry_relay is not announced")
	}
	if slices.Contains(Required, TelemetryRelay) {
		t.Fatal("telemetry_relay is required: managers must keep driving nodes from before it")
	}
}

func TestNodeInstanceIsAnnounced(t *testing.T) {
	if !slices.Contains(Announced, NodeInstance) {
		t.Fatalf("Announced lacks %q", NodeInstance)
	}
	if slices.Contains(Required, NodeInstance) {
		t.Fatalf("%q is required: managers must keep driving nodes from before it", NodeInstance)
	}
}

func TestCodexReadOnlyNetworkCapabilityAnnouncedAndOptional(t *testing.T) {
	if !slices.Contains(Announced, CodexReadOnlyNetwork) {
		t.Fatalf("Announced lacks %q", CodexReadOnlyNetwork)
	}
	if slices.Contains(Required, CodexReadOnlyNetwork) {
		t.Fatalf("%q is required: managers must keep driving older nodes without it", CodexReadOnlyNetwork)
	}
}

// The hot-update names are stable and never in Announced or Required: a node adds them only behind its local switch.
func TestReservedHotUpdateCapabilitiesAreNotAnnounced(t *testing.T) {
	if !slices.Equal(Reserved, []string{"node_runner_v1", "node_hot_update_v1"}) {
		t.Fatalf("reserved names changed: %v (names are never renamed or reused)", Reserved)
	}
	for _, c := range Reserved {
		if slices.Contains(Announced, c) {
			t.Errorf("switch-gated capability %q is announced unconditionally", c)
		}
		if slices.Contains(Required, c) {
			t.Errorf("reserved capability %q is required", c)
		}
	}
}

// session_host_v1 is optional for rolling upgrades and never in Announced: a node adds it only
// behind its exit-handover gate (node.Node.capabilities), so a node that cannot hand over never claims it.
func TestSessionHostCapabilityOptionalAndGated(t *testing.T) {
	if SessionHost != "session_host_v1" {
		t.Fatalf("SessionHost = %q, want session_host_v1", SessionHost)
	}
	if slices.Contains(Required, SessionHost) {
		t.Fatalf("%q is required: managers must keep driving older nodes without it", SessionHost)
	}
	if slices.Contains(Announced, SessionHost) {
		t.Fatalf("%q must not be in Announced: only a node that hands over announces it", SessionHost)
	}
}

// The home space (#24420) is announced with its method and the params both ends read.
func TestPaneHomeSpaceIsAnnounced(t *testing.T) {
	if !slices.Contains(Announced, PaneHomeSpace) || slices.Contains(Required, PaneHomeSpace) {
		t.Fatalf("Announced %v, Required %v: want %q announced and not required", Announced, Required, PaneHomeSpace)
	}
	if MethodPanesHome != "panes.home" || PaneHomeSpace != "pane_home_space" {
		t.Fatalf("names changed: %q %q", MethodPanesHome, PaneHomeSpace)
	}
}

func TestComputerInspectCapabilityAnnouncedAndOptional(t *testing.T) {
	if ComputerInspect != "computer_inspect_v1" {
		t.Fatalf("ComputerInspect = %q, want computer_inspect_v1", ComputerInspect)
	}
	if !slices.Contains(Announced, ComputerInspect) {
		t.Fatalf("Announced lacks %q", ComputerInspect)
	}
	if slices.Contains(Required, ComputerInspect) {
		t.Fatalf("%q is required: managers must keep driving older nodes without it", ComputerInspect)
	}
}

func TestFallsBackToLegacyCallAndRetireCancel(t *testing.T) {
	for _, m := range []string{StopIfIdle, RetireGuarded, SessionClose, SessionArchiveGuarded} {
		if !SupportsRetireCancel(m) {
			t.Fatalf("SupportsRetireCancel(%q) = false, want true", m)
		}
	}
	if !FallsBackToLegacyCall(SessionClose) {
		t.Fatal("FallsBackToLegacyCall(SessionClose) = false, want true")
	}
	for _, m := range []string{StopIfIdle, RetireGuarded, SessionArchiveGuarded, "session.send"} {
		if FallsBackToLegacyCall(m) {
			t.Fatalf("FallsBackToLegacyCall(%q) = true, want false", m)
		}
	}
}

func TestNativeIdleCapabilityAnnouncedAndOptional(t *testing.T) {
	if !slices.Contains(Announced, NativeIdle) || slices.Contains(Required, NativeIdle) {
		t.Fatal("nodes must advertise native idle without excluding older peers")
	}
}

func TestStopLossSyncOptionalAndControlLane(t *testing.T) {
	if StopLossSync != "stoploss_sync_v1" {
		t.Fatalf("StopLossSync = %q, want stoploss_sync_v1", StopLossSync)
	}
	if !slices.Contains(Announced, StopLossSync) {
		t.Fatalf("Announced lacks %q", StopLossSync)
	}
	if slices.Contains(Required, StopLossSync) {
		t.Fatalf("%q must be optional, never in Required", StopLossSync)
	}
	for _, name := range []string{MethodStopLossSync, EventStopLossSync} {
		if !slices.Contains(ControlLane, name) {
			t.Fatalf("ControlLane lacks %q", name)
		}
	}
}
