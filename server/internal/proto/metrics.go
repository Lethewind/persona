package proto

import "time"

// MetricSample is one reading of a machine, every MetricEvery (sysmon; docs/server/machines.md "Collection definitions"). A nil field
// was not measured (the first sample has no CPU or network rate: those need two readings).
type MetricSample struct {
	T         int64     `json:"t"`               // Unix seconds
	CPU       *float64  `json:"cpu,omitempty"`   // busy %, all cores (0–100)
	Cores     []float64 `json:"cores,omitempty"` // busy % per core (Linux, Windows; the latest sample only, not kept)
	Load      *float64  `json:"load,omitempty"`  // 1-minute load average
	MemUsed   int64     `json:"mem_used"`        // bytes
	MemTotal  int64     `json:"mem_total"`
	SwapUsed  int64     `json:"swap_used"`
	SwapTotal int64     `json:"swap_total"`
	NetRx     *float64  `json:"net_rx,omitempty"` // bytes/s received on physical interfaces
	NetTx     *float64  `json:"net_tx,omitempty"` // bytes/s sent
	DiskUsed  int64     `json:"disk_used"`        // the system disk (/, or the macOS data volume), like df
	DiskTotal int64     `json:"disk_total"`       // used + available
	// ClaudeProcs is the node user's running claude processes at sampling time (the admission gate's process cap).
	// Nil when the platform cannot count them (older nodes, non-Linux): callers skip the process check, never read it
	// as zero.
	ClaudeProcs     *int     `json:"claude_procs,omitempty"`
	BatteryPercent  *float64 `json:"battery_percent,omitempty"`  // battery charge % (0–100), nil when absent/unreadable
	BatteryCharging *bool    `json:"battery_charging,omitempty"` // true while charging, nil when absent/unknown
	TempC           *float64 `json:"temp_c,omitempty"`           // host/SoC/CPU temperature in °C (0, 125], nil when absent/invalid
	// Problems is what keeps the computer from running Agents now (sysmon.Health, docs/server/machines.md "Health
	// problems"): empty when nothing does, and from nodes older than #20496, which do not read them.
	Problems []MachineProblem `json:"problems,omitempty"`
	GPUs     []GPUMetric      `json:"gpus,omitempty"` // the latest sample only, not kept
	// RuntimePools are the bounded worker pools the computer's runtimes reported (runtime.pools), such as the
	// Antigravity companion's shared worker pool: the admission gate waits instead of starting a task on a launcher
	// whose pool is full (#23413). Empty from older nodes and runtimes; the latest sample only, not kept.
	RuntimePools []RuntimePool `json:"runtime_pools,omitempty"`
	// Disks are the writable disks the health read looked at (sysmon.HealthDisks: the ones holding Persona's data, the
	// latest starts' directories, the home and temporary directories and Linux's root), each with its free space: the
	// admission gate's free-disk line reads them (min_free_disk_bytes). Empty from older nodes, which the line then
	// skips, never reading it as no space; the latest sample only, not kept.
	Disks []DiskSpace `json:"disks,omitempty"`
	// External is the optional node-local heavy-task peak and host/parent memory summary. Nil on older nodes and when
	// no signal is configured or readable; the Hub then keeps its ordinary admission behavior.
	External *ExternalSignalSample `json:"external,omitempty"`
	// ReceivedAt is when the manager received this sample (local monotonic-carrying clock; never sent on the wire).
	ReceivedAt time.Time `json:"-"`
}

// ObservedAt returns the manager-local receipt time when present, falling back to the node's Unix timestamp T.
func (s MetricSample) ObservedAt() time.Time {
	if !s.ReceivedAt.IsZero() {
		return s.ReceivedAt
	}
	if s.T > 0 {
		return time.Unix(s.T, 0)
	}
	return time.Time{}
}

// ExternalSignalSample is the small Hub-facing summary of files the node reads locally. Present distinguishes a real
// zero available-memory reading from an absent signal. SampleUnix is the document's own timestamp or file mtime.
type ExternalSignalSample struct {
	HeavyPresent       bool  `json:"heavy_present,omitempty"`
	HeavyReservedBytes int64 `json:"heavy_reserved_bytes,omitempty"`
	HeavySampleUnix    int64 `json:"heavy_sample_unix,omitempty"`
	HostPresent        bool  `json:"host_present,omitempty"`
	HostAvailableBytes int64 `json:"host_available_bytes,omitempty"`
	HostSampleUnix     int64 `json:"host_sample_unix,omitempty"`
}

// DiskSpace is one writable disk of a computer: its mount point, what of the computer's it holds (DiskHolds…, the most
// important first), and its free and total bytes (free like df's available, so used is Total − Free).
type DiskSpace struct {
	Mount string   `json:"mount"`
	Holds []string `json:"holds,omitempty"`
	Free  int64    `json:"free"`
	Total int64    `json:"total"`
}

// RuntimePool is one runtime's bounded pool of workers on a computer: at most Limit run at once, Busy hold a slot now
// and Waiting starts wait for one. Launchers are the launchers whose starts take a slot from it.
type RuntimePool struct {
	Runtime   string   `json:"runtime"`
	Name      string   `json:"name"`
	Launchers []string `json:"launchers,omitempty"`
	Limit     int      `json:"limit"`
	Busy      int      `json:"busy"`
	Waiting   int      `json:"waiting,omitempty"`
}

// Full reports whether a new start on the pool would have to wait for a slot.
func (p RuntimePool) Full() bool { return p.Limit > 0 && p.Busy+p.Waiting >= p.Limit }

// GPUMetric is a reading from one GPU. A nil value means the driver did not report the metric.
type GPUMetric struct {
	Index              int      `json:"index"`
	Name               string   `json:"name"`
	UtilizationPercent *float64 `json:"utilization_percent,omitempty"`
	MemoryUsedBytes    *int64   `json:"memory_used_bytes,omitempty"`
	MemoryTotalBytes   *int64   `json:"memory_total_bytes,omitempty"`
}

// MachineProblem is one thing that keeps a computer from running Agents: a disk nearly full, the user's processes or
// the node's open files near their limit. Used and Limit are bytes for a disk (used like df, so free is Limit − Used)
// and counts for the others. A critical problem refuses Agent starts on the computer (MachineUnhealthy).
type MachineProblem struct {
	Kind     MachineProblemKind `json:"kind"`
	Severity string             `json:"severity"` // ProblemWarning or ProblemCritical
	Used     int64              `json:"used"`
	Limit    int64              `json:"limit"`
	// Mount is the disk's mount point and Holds what of the computer's it holds (DiskHolds…, the most important
	// first); a disk problem only.
	Mount string   `json:"mount,omitempty"`
	Holds []string `json:"holds,omitempty"`
	// Culprit is the program holding the most ended processes it never reaped, and CulpritCount how many, when that
	// is 50 or more; a processes problem only.
	Culprit      string `json:"culprit,omitempty"`
	CulpritCount int    `json:"culprit_count,omitempty"`
}

// MachineProblemKind is what a MachineProblem is about. Its JSON is the plain string; a reader skips a kind it does
// not know (Valid false), which a newer node may send.
type MachineProblemKind string

// The kinds of MachineProblem.
const (
	ProblemDisk      MachineProblemKind = "disk"       // a disk Persona or the Agents write to is nearly full
	ProblemProcesses MachineProblemKind = "processes"  // the user's processes (Linux: tasks, or the service's cgroup) near their limit
	ProblemOpenFiles MachineProblemKind = "open_files" // the node's open files near its limit
)

// Valid reports whether k is one of the kinds above.
func (k MachineProblemKind) Valid() bool {
	switch k {
	case ProblemDisk, ProblemProcesses, ProblemOpenFiles:
		return true
	}
	return false
}

// The severities of MachineProblem: a warning says so; a critical problem also refuses Agent starts.
const (
	ProblemWarning  = "warning"
	ProblemCritical = "critical"
)

// What a disk in a MachineProblem holds.
const (
	DiskHoldsPersona   = "persona"   // Persona's runtime directory (~/.persona)
	DiskHoldsWorkspace = "workspace" // the working directory of an Agent started lately
	DiskHoldsHome      = "home"      // the home directory: the Agents' settings and transcripts
	DiskHoldsTemp      = "temp"      // the temporary directory builds and tools write to
	DiskHoldsSystem    = "system"    // Linux's root filesystem: the system, its services, containers' data
)

// RefusesStarts is whether p breaks any Agent start on its computer: processes or open files at their limit, or a
// full disk that holds Persona's data or the home directory (where the Agents write their settings and transcripts).
// A full disk holding only other Agents' directories refuses only the starts in them, which the node checks itself.
func (p MachineProblem) RefusesStarts() bool {
	if p.Severity != ProblemCritical {
		return false
	}
	if p.Kind != ProblemDisk {
		return true
	}
	for _, h := range p.Holds {
		if h == DiskHoldsPersona || h == DiskHoldsHome {
			return true
		}
	}
	return false
}

// MachineUnhealthy is the code of a start the node refuses for a critical MachineProblem (node/machine_health.go):
// the refusal's data has the problem's fields (reason is its kind), which the hub words in the reader's language.
const MachineUnhealthy = "machine_unhealthy"

// MetricPoint is one step of a machine's history (GET /api/v1/machines/{id}/metrics): the average over the step,
// or a break (Gap) where the machine sent nothing, which charts must not bridge. Memory, swap and disk are bytes used.
type MetricPoint struct {
	T              int64    `json:"t"` // Unix seconds, the step's start
	Gap            bool     `json:"gap,omitempty"`
	CPU            *float64 `json:"cpu,omitempty"`
	Load           *float64 `json:"load,omitempty"`
	Mem            *float64 `json:"mem,omitempty"`
	Swap           *float64 `json:"swap,omitempty"`
	Rx             *float64 `json:"rx,omitempty"`
	Tx             *float64 `json:"tx,omitempty"`
	Disk           *float64 `json:"disk,omitempty"`
	BatteryPercent *float64 `json:"battery_percent,omitempty"`
	TempC          *float64 `json:"temp_c,omitempty"`
}

// MetricEvery is how often a node samples (and the finest step of the history).
const MetricEvery = 10 * time.Second
