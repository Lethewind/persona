package loadadmit

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ResourceFacts is the resource view the admission gate reads for one machine. It keeps the raw
// health, runtime-pool and disk samples as well as scalar headroom values so the hard lines and
// the dynamic slot rule evaluate the same snapshot. Accessors follow the server's exported-record
// rule; AssembleResourceFacts is the only construction path.
type ResourceFacts struct {
	os          string
	sampleT     int64
	nodeSampleT int64
	receivedAt  time.Time
	cores       int
	load1       *float64
	available   int64
	memTotal    int64
	swapUsed    int64
	swapTotal   int64
	claudeProcs *int
	problems    []proto.MachineProblem
	pools       []proto.RuntimePool
	disks       []proto.DiskSpace
	diskFree    *int64
	diskTotal   *int64
	diskMount   string
	external    *proto.ExternalSignalSample
}

// OS is the lowercase OS name.
func (f ResourceFacts) OS() string { return f.os }

// SampleT is the node metric timestamp in Unix seconds.
func (f ResourceFacts) SampleT() int64 { return f.sampleT }

// Cores is the reported core count.
func (f ResourceFacts) Cores() int { return f.cores }

// Load1 is the 1-minute load, nil when unreported.
func (f ResourceFacts) Load1() *float64 { return f.load1 }

// Available is memory available in bytes.
func (f ResourceFacts) Available() int64 { return f.available }

// MemTotal is total physical memory in bytes.
func (f ResourceFacts) MemTotal() int64 { return f.memTotal }

// SwapUsed is used swap bytes; zero when no valid swap reading exists.
func (f ResourceFacts) SwapUsed() int64 { return f.swapUsed }

// SwapTotal is total swap bytes; zero when no valid swap reading exists.
func (f ResourceFacts) SwapTotal() int64 { return f.swapTotal }

// ClaudeProcs is the node process count, nil when unreported.
func (f ResourceFacts) ClaudeProcs() *int { return f.claudeProcs }

// Problems are the node's current machine-health findings.
func (f ResourceFacts) Problems() []proto.MachineProblem { return f.problems }

// Pools are the launcher runtime worker pools.
func (f ResourceFacts) Pools() []proto.RuntimePool { return f.pools }

// Disks are the writable disks from the latest sample.
func (f ResourceFacts) Disks() []proto.DiskSpace { return f.disks }

// DiskFree is the effective least-free disk's free bytes, nil when unreported.
func (f ResourceFacts) DiskFree() *int64 { return f.diskFree }

// DiskTotal is the effective disk's total bytes, nil when unreported.
func (f ResourceFacts) DiskTotal() *int64 { return f.diskTotal }

// DiskMount is the effective disk's mount point, when reported.
func (f ResourceFacts) DiskMount() string { return f.diskMount }

// External is the optional node-reported heavy-task/host-memory summary; nil from older nodes.
func (f ResourceFacts) External() *proto.ExternalSignalSample { return f.external }

// MachineTimezone returns the node-reported IANA zone, or "" when the system block is absent.
func MachineTimezone(m *proto.Machine) string {
	if m.System != nil {
		return m.System.Timezone
	}
	return ""
}

// AssembleResourceFacts validates the scalar memory reading and copies one metric sample into the
// gate's fact shape. reason is "" for a usable sample, "no_cores" or "memory_ambiguous"; freshness
// and missing-sample handling stay with the caller's device source.
func AssembleResourceFacts(osName string, cores int, sample *proto.MetricSample, diskFree, diskTotal *int64, diskMount string) (ResourceFacts, string) {
	if cores <= 0 {
		return ResourceFacts{}, "no_cores"
	}
	if sample.MemTotal <= 0 || sample.MemUsed < 0 || sample.MemUsed > sample.MemTotal {
		return ResourceFacts{}, "memory_ambiguous"
	}
	sampleT := sample.T
	if obs := sample.ObservedAt(); !obs.IsZero() {
		sampleT = obs.Unix()
	}
	f := ResourceFacts{
		os: strings.ToLower(strings.TrimSpace(osName)), sampleT: sampleT, nodeSampleT: sample.T, receivedAt: sample.ReceivedAt,
		cores: cores, load1: sample.Load,
		available: sample.MemTotal - sample.MemUsed, memTotal: sample.MemTotal,
		claudeProcs: sample.ClaudeProcs, problems: sample.Problems, pools: sample.RuntimePools,
		disks: sample.Disks, diskFree: diskFree, diskTotal: diskTotal, diskMount: diskMount,
		external: sample.External,
	}
	if sample.SwapTotal > 0 && sample.SwapUsed >= 0 && sample.SwapUsed <= sample.SwapTotal {
		f.swapUsed, f.swapTotal = sample.SwapUsed, sample.SwapTotal
	}
	return f, ""
}

// SlotInput converts the shared fact snapshot into the pure slot-rule input. The caller supplies
// the resolved memory floor, startup reservation, swap ceiling, workload and smoothed samples.
func SlotInput(f ResourceFacts, workload string, memoryFloor, reservedMemory int64, maxSwap float64, samples []float64) Input {
	return Input{
		osName: f.os, cores: f.cores, load1: f.load1, loadSamples: samples,
		available: f.available, totalMemory: f.memTotal, memoryFloor: memoryFloor,
		inFlightMemory: reservedMemory, swapUsed: f.swapUsed, swapTotal: f.swapTotal,
		maxSwapPercent: maxSwap, diskFree: f.diskFree, workload: workload,
	}
}
