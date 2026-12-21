package organization

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type limitTree struct{ Tree }

func (limitTree) OpenIDs() []string { return nil }

type limitHost struct {
	Host
	cfg          assistantwire.AdmissionSettings
	directionCfg assistantwire.AdmissionSettings
	machineCfg   assistantwire.AdmissionSettings
}

func (h *limitHost) DirectionRunning(string) int { return 0 }
func (h *limitHost) DirectionCap(_, _ string, cfg assistantwire.AdmissionSettings) int {
	h.directionCfg = cfg
	return *cfg.DirectionCap
}
func (h *limitHost) MachineLimit(_ string, cfg assistantwire.AdmissionSettings) int {
	h.machineCfg = cfg
	return *cfg.MaxClaudeProcs
}

func TestSnapshotLimitCallsUseBuildAdmission(t *testing.T) {
	directionCap, machineLimit := 7, 3
	cfg := assistantwire.AdmissionSettings{DirectionCap: &directionCap, MaxClaudeProcs: &machineLimit}
	host := &limitHost{cfg: cfg}
	build := &organizationBuild{
		s: host, cfg: settings{main: "main"}, tb: limitTree{}, tasks: map[string]Task{}, admission: cfg,
		attempted: map[string]bool{"mac": true}, devices: map[string]assistantwire.Device{"mac": {}},
		machineFresh: map[string]availability{
			"mac": observed(Offline, "test_offline", "test", nil),
		},
	}
	direction := build.directionConcurrency("main", "main")
	if direction.Limit.Value == nil || *direction.Limit.Value != directionCap {
		t.Fatalf("direction limit = %+v, want %d", direction.Limit, directionCap)
	}
	if host.directionCfg.DirectionCap != cfg.DirectionCap {
		t.Fatal("direction cap did not receive the build's admission config")
	}
	machines := build.machines()
	if len(machines) != 1 || machines[0].ConcurrencyLimit.Value == nil ||
		*machines[0].ConcurrencyLimit.Value != machineLimit {
		t.Fatalf("machine limits = %+v, want %d", machines, machineLimit)
	}
	if host.machineCfg.MaxClaudeProcs != cfg.MaxClaudeProcs {
		t.Fatal("machine limit did not receive the build's admission config")
	}
}

type freshnessHost struct {
	Host
	connectedAt time.Time
	sample      *proto.MetricSample
}

func (h *freshnessHost) MachineFreshness(_ string, _ assistantwire.Device, _ time.Time) (bool, time.Time, time.Time, time.Time, *proto.MetricSample, bool) {
	return true, time.Time{}, h.connectedAt, h.connectedAt, h.sample, false
}

// TestMachineAvailabilityClampsLiveReceivedAtAfterBuildNow verifies [P1-4]: a live metric sample
// whose Manager-local ReceivedAt arrives slightly after organization.Build() captured b.now must
// NOT falsely trigger metrics_clock_in_future, while legacy ReceivedAt.IsZero() future T still does.
func TestMachineAvailabilityClampsLiveReceivedAtAfterBuildNow(t *testing.T) {
	buildNow := time.Date(2026, 12, 19, 16, 0, 0, 0, time.UTC)
	connAt := buildNow.Add(-time.Minute)

	// 1. Live sample with Manager local ReceivedAt 150ms AFTER b.now (and node T +10m skewed): Available!
	host := &freshnessHost{
		connectedAt: connAt,
		sample: &proto.MetricSample{
			T:          buildNow.Add(10 * time.Minute).Unix(),
			ReceivedAt: buildNow.Add(150 * time.Millisecond),
		},
	}
	b := &organizationBuild{
		s:          host,
		now:        buildNow,
		devices:    map[string]assistantwire.Device{"mac": {ID: "mac", Online: true, Reachable: true}},
		lists:      map[string][]proto.Session{"mac": {}},
		listErrors: map[string]error{},
	}
	got := b.machineAvailability("mac")
	if got.Status != orgAvailable || got.Reason != "" {
		t.Fatalf("live ReceivedAt > b.now got %+v, want Available", got)
	}

	// 2. Fallback path (ReceivedAt.IsZero()) with node T in the future still reports metrics_clock_in_future.
	host.sample = &proto.MetricSample{T: buildNow.Add(2 * time.Minute).Unix()}
	gotFuture := b.machineAvailability("mac")
	if gotFuture.Status != orgUnknown || gotFuture.Reason != "metrics_clock_in_future" {
		t.Fatalf("zero ReceivedAt with future T got %+v, want metrics_clock_in_future", gotFuture)
	}
}
