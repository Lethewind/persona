package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// EventPlacementPending is a one-way wake event sent from the assistant to the extension layer when a task enters
	// the pending_placement queue. Extensions receive event.placement.pending only with the tasks.schedule scope.
	EventPlacementPending = "placement.pending"
)

func init() {
	Routes = append(Routes,
		"GET /api/v1/assistant/machine-resources",
		"POST /api/v1/assistant/placement/recommend",
		"GET /api/v1/assistant/placement/pending",
		"PUT /api/v1/assistant/placement/machine-verdicts",
		"GET /api/v1/assistant/placement/audit",
		"POST /api/v1/assistant/placement/{todo_id}/assign",
		"POST /api/v1/assistant/placement/{todo_id}/defer",
	)
}

// Placement-specific scheduling identifiers. Shared IDs use wireids directly.
type (
	PlanID  string
	BatchID string
)

// PlacementTaskRole is the closed role enum exposed on PlacementPendingTask.
type PlacementTaskRole string

const (
	PlacementTaskRoleWorker PlacementTaskRole = "worker"
	PlacementTaskRoleLeader PlacementTaskRole = "leader"
)

func (r PlacementTaskRole) Valid() bool {
	return r == PlacementTaskRoleWorker || r == PlacementTaskRoleLeader
}

// MachineResourceState is the closed reachability state enum exposed on MachineResourceSummary.
type MachineResourceState string

const (
	MachineResourceStateOnline       MachineResourceState = "online"
	MachineResourceStatePending      MachineResourceState = "pending"
	MachineResourceStateOffline      MachineResourceState = "offline"
	MachineResourceStateUnresponsive MachineResourceState = "unresponsive"
)

func (s MachineResourceState) Valid() bool {
	return s == MachineResourceStateOnline || s == MachineResourceStatePending || s == MachineResourceStateOffline || s == MachineResourceStateUnresponsive
}

// PlacementPendingEvent carries only opaque scheduling identifiers, never task prompts or private space data.
type PlacementPendingEvent struct {
	PlanID    PlanID         `json:"plan_id"`
	TodoID    wireids.TodoID `json:"todo_id"`
	BatchSize int            `json:"batch_size"`
}

// PlacementConstraints describes optional automatic machine selection constraints on a planned task.
type PlacementConstraints struct {
	OS                       string   `json:"os,omitempty"`
	Capabilities             []string `json:"capabilities,omitempty"`
	RequireHub               bool     `json:"require_hub,omitempty"`
	Workload                 string   `json:"workload,omitempty"`
	CandidateMachines        []string `json:"candidate_machines,omitempty"`
	RequiredCLIs             []string `json:"required_clis,omitempty"`
	RequiredRepoOrigin       string   `json:"required_repo_origin,omitempty"`
	RequiredEgressClass      string   `json:"required_egress_class,omitempty"`
	RequiredSkillFingerprint string   `json:"required_skill_fingerprint,omitempty"`
}

// PlacementPendingTask is the sanitized scheduling view of one task awaiting machine assignment.
// It deliberately omits prompts, titles, context, attachments, and private-space metadata.
type PlacementPendingTask struct {
	PlanID               PlanID                `json:"plan_id"`
	TodoID               wireids.TodoID        `json:"todo_id"`
	Version              int                   `json:"version"`
	Role                 PlacementTaskRole     `json:"role"`
	Readonly             bool                  `json:"readonly"`
	Launcher             string                `json:"launcher,omitempty"`
	Tier                 string                `json:"tier,omitempty"`
	Host                 string                `json:"host,omitempty"`
	CwdHint              string                `json:"cwd_hint,omitempty"`
	MachinePolicy        string                `json:"machine_policy,omitempty"`
	PlacementConstraints *PlacementConstraints `json:"placement_constraints,omitempty"`
	BatchID              BatchID               `json:"batch_id"`
	BatchSize            int                   `json:"batch_size"`
	BatchIndex           int                   `json:"batch_index"`
	Attempt              int                   `json:"attempt"`
	QueuedAt             time.Time             `json:"queued_at"`
	FallbackAt           time.Time             `json:"fallback_at"`
	LastReason           string                `json:"last_reason,omitempty"`
}

// MachineResourceSummary is one machine's read-only resource snapshot served by GET /api/v1/assistant/machine-resources.
// Nullable fields remain explicit null when unknown, stale, offline, pending, future, or ambiguous.
type MachineResourceSummary struct {
	ID                   wireids.MachineID    `json:"id"`
	Name                 string               `json:"name"`
	State                MachineResourceState `json:"state"`
	Online               bool                 `json:"online"`
	OS                   *string              `json:"os"`
	Arch                 *string              `json:"arch"`
	Cores                *int                 `json:"cores"`
	CPUBusyPercent       *float64             `json:"cpu_busy_percent"`
	Load1M               *float64             `json:"load_1m"`
	MemoryAvailableBytes *int64               `json:"memory_available_bytes"`
	MemoryTotalBytes     *int64               `json:"memory_total_bytes"`
	DiskFreeBytes        *int64               `json:"disk_free_bytes"`
	DiskTotalBytes       *int64               `json:"disk_total_bytes"`
	RxBytesPerSec        *float64             `json:"rx_bytes_per_sec"`
	TxBytesPerSec        *float64             `json:"tx_bytes_per_sec"`
	SampleAgeSeconds     *float64             `json:"sample_age_seconds"`
	WorkingAgents        *int                 `json:"working_agents"`
	FailingLaunchers     []string             `json:"failing_launchers"`
	IsHub                bool                 `json:"is_hub"`
}

// MachinePlacementExclusionArgs carries strongly typed, optional parameters for a
// MachinePlacementExclusion reason when an admission line or placement filter supplies them.
type MachinePlacementExclusionArgs struct {
	Available    string   `json:"available,omitempty"`
	Free         string   `json:"free,omitempty"`
	Used         string   `json:"used,omitempty"`
	Total        string   `json:"total,omitempty"`
	Memory       string   `json:"memory,omitempty"`
	Limit        string   `json:"limit,omitempty"`
	Mount        string   `json:"mount,omitempty"`
	Load         string   `json:"load,omitempty"`
	Percent      *int     `json:"percent,omitempty"`
	Count        *int     `json:"count,omitempty"`
	Busy         *int     `json:"busy,omitempty"`
	Cores        *int     `json:"cores,omitempty"`
	Multiplier   *float64 `json:"multiplier,omitempty"`
	Culprit      string   `json:"culprit,omitempty"`
	CulpritCount *int     `json:"culprit_count,omitempty"`
	Launcher     string   `json:"launcher,omitempty"`
	HealthReason string   `json:"health_reason,omitempty"`
	Actual       string   `json:"actual,omitempty"`
	Required     string   `json:"required,omitempty"`
	Capability   string   `json:"capability,omitempty"`
	Capabilities string   `json:"capabilities,omitempty"`
}

// MachinePlacementExclusion is one structured reason a computer is excluded from automatic placement.
type MachinePlacementExclusion struct {
	Key    string                         `json:"key"`
	Reason string                         `json:"reason"`
	Args   *MachinePlacementExclusionArgs `json:"args,omitempty"`
}

// MachinePlacementHeadroom carries the key resource readings used to rank and explain a placement candidate.
type MachinePlacementHeadroom struct {
	MemoryAvailableBytes *int64   `json:"memory_available_bytes,omitempty"`
	MemoryTotalBytes     *int64   `json:"memory_total_bytes,omitempty"`
	DiskFreeBytes        *int64   `json:"disk_free_bytes,omitempty"`
	DiskTotalBytes       *int64   `json:"disk_total_bytes,omitempty"`
	DiskMount            string   `json:"disk_mount,omitempty"`
	WorkingAgents        *int     `json:"working_agents,omitempty"`
	InFlightClaims       int      `json:"in_flight_claims,omitempty"`
	Cores                *int     `json:"cores,omitempty"`
	Load1M               *float64 `json:"load_1m,omitempty"`
	LoadPerCore          *float64 `json:"load_per_core,omitempty"`
	SlotRatio            *float64 `json:"slot_ratio,omitempty"`
	// FreeSlots is the dynamic-admission estimate of additional starts this machine can take. It is
	// observational in shadow mode and is the enforced headroom line when dynamic slots are on.
	FreeSlots *int `json:"free_slots,omitempty"`
}

// MachinePlacementRecommendation is one computer's placement recommendation entry, ordered from most
// recommended eligible computer to least recommended, followed by ineligible computers.
type MachinePlacementRecommendation struct {
	MachineID  wireids.MachineID           `json:"machine_id"`
	Name       string                      `json:"name"`
	Eligible   bool                        `json:"eligible"`
	Rank       int                         `json:"rank,omitempty"`
	IsHub      bool                        `json:"is_hub,omitempty"`
	Summary    string                      `json:"summary"`
	Headroom   *MachinePlacementHeadroom   `json:"headroom,omitempty"`
	Exclusions []MachinePlacementExclusion `json:"exclusions,omitempty"`
}

// PlacementRecommendRequest is the complete read-only input for task-aware machine recommendations. PlanID and
// TaskIndex correlate a caller's plan draft; the explicit constraints below are authoritative and no plan is mutated.
type PlacementRecommendRequest struct {
	PlanID                   PlanID   `json:"plan_id,omitempty"`
	TaskIndex                int      `json:"task_index,omitempty"`
	OS                       string   `json:"os,omitempty"`
	Capabilities             []string `json:"capabilities,omitempty"`
	RequireHub               bool     `json:"require_hub,omitempty"`
	CandidateMachines        []string `json:"candidate_machines,omitempty"`
	Launcher                 string   `json:"launcher,omitempty"`
	Tier                     string   `json:"tier,omitempty"`
	Workload                 string   `json:"workload,omitempty"`
	Host                     string   `json:"host,omitempty"`
	Pool                     string   `json:"pool,omitempty"`
	Cwd                      string   `json:"cwd,omitempty"`
	WorkspaceMode            string   `json:"workspace_mode,omitempty"`
	CheckCwd                 bool     `json:"check_cwd,omitempty"`
	RequiredCLIs             []string `json:"required_clis,omitempty"`
	RequiredRepoOrigin       string   `json:"required_repo_origin,omitempty"`
	RequiredEgressClass      string   `json:"required_egress_class,omitempty"`
	RequiredSkillFingerprint string   `json:"required_skill_fingerprint,omitempty"`
}

// PlacementRecommendResponse is the ranked, read-only recommendation answer. AutoMachineID is empty when no computer
// satisfies every constraint. PinnedLocal reports an explicit hub pin rather than an automatic hub fallback.
type PlacementRecommendResponse struct {
	AutoMachineID   wireids.MachineID                `json:"auto_machine_id"`
	AutoMachineName string                           `json:"auto_machine_name"`
	AutoReason      string                           `json:"auto_reason"`
	HubFallback     bool                             `json:"hub_fallback"`
	PinnedLocal     bool                             `json:"pinned_local"`
	PinnedReason    string                           `json:"pinned_reason"`
	Recommendations []MachinePlacementRecommendation `json:"recommendations"`
}

// MachineResourcesResponse preserves the original four-field machine-resources response.
type MachineResourcesResponse struct {
	Complete        bool                             `json:"complete"`
	ExcludedCount   int                              `json:"excluded_count"`
	Machines        []MachineResourceSummary         `json:"machines"`
	Recommendations []MachinePlacementRecommendation `json:"recommendations"`
}

// DispatchMachineResourcesResponse is the explicit for_dispatch projection. Both automatic fields are always present.
type DispatchMachineResourcesResponse struct {
	Complete        bool                             `json:"complete"`
	ExcludedCount   int                              `json:"excluded_count"`
	Machines        []MachineResourceSummary         `json:"machines"`
	Recommendations []MachinePlacementRecommendation `json:"recommendations"`
	AutoMachineID   wireids.MachineID                `json:"auto_machine_id"`
	HubFallback     bool                             `json:"hub_fallback"`
}

// MachineResourcesQuery selects the ordinary resource read, its dispatch projection, capability manifests, or a task-only recommendation.
type MachineResourcesQuery struct {
	ExcludeSpaces  bool
	ForDispatch    bool
	Capabilities   bool
	Recommendation *PlacementRecommendRequest
}

// MachineResourcesResult carries only the projection named by MachineResourcesQuery.
type MachineResourcesResult struct {
	Resources         MachineResourcesResponse
	DispatchResources DispatchMachineResourcesResponse
	Recommendation    PlacementRecommendResponse
	Capabilities      MachineCapabilitiesResponse
}
