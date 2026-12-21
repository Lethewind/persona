package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// RouteMachineCapabilities serves the read-only fleet capability manifest and drift view.
const RouteMachineCapabilities = "GET /api/v1/assistant/machine-capabilities"

func init() {
	Routes = append(Routes, RouteMachineCapabilities)
}

// ManifestPlacementMode governs whether declared manifest constraints only observe/rank or hard-filter placement.
type ManifestPlacementMode string

const (
	ManifestPlacementObserve ManifestPlacementMode = "observe"
	ManifestPlacementEnforce ManifestPlacementMode = "enforce"
)

// Valid reports whether m is a supported manifest placement mode.
func (m ManifestPlacementMode) Valid() bool {
	return m == ManifestPlacementObserve || m == ManifestPlacementEnforce
}

// CapabilityDriftKind identifies which manifest dimension drifted across online nodes.
type CapabilityDriftKind string

const (
	CapabilityDriftCLI    CapabilityDriftKind = "cli"
	CapabilityDriftSkills CapabilityDriftKind = "skills"
	CapabilityDriftEgress CapabilityDriftKind = "egress"
	CapabilityDriftRepo   CapabilityDriftKind = "repo"
)

// Valid reports whether k is one of the defined capability drift kinds.
func (k CapabilityDriftKind) Valid() bool {
	switch k {
	case CapabilityDriftCLI, CapabilityDriftSkills, CapabilityDriftEgress, CapabilityDriftRepo:
		return true
	default:
		return false
	}
}

// CapabilityDriftVariant groups online machines sharing one observed value for a drifted capability.
type CapabilityDriftVariant struct {
	Value      string              `json:"value"`
	MachineIDs []wireids.MachineID `json:"machine_ids"`
}

// CapabilityDriftItem reports one non-blocking capability divergence across online nodes.
type CapabilityDriftItem struct {
	Kind     CapabilityDriftKind      `json:"kind"`
	Subject  string                   `json:"subject"`
	Variants []CapabilityDriftVariant `json:"variants"`
	Summary  string                   `json:"summary,omitempty"`
}

// FleetCapabilityDriftSummary is the report-only fleet capability drift rollup embedded in
// GET /api/v1/health/deep and GET /api/v1/assistant/machine-capabilities.
type FleetCapabilityDriftSummary struct {
	Mode          ManifestPlacementMode `json:"mode"`
	NodesOnline   int                   `json:"nodes_online"`
	NodesReported int                   `json:"nodes_reported"`
	NodesMissing  int                   `json:"nodes_missing"`
	Drifted       bool                  `json:"drifted"`
	Items         []CapabilityDriftItem `json:"items,omitempty"`
	ComputedAt    time.Time             `json:"computed_at,omitzero"`
}

// MachineCapabilityEntry pairs one machine's identity with its cached read-only manifest.
type MachineCapabilityEntry struct {
	MachineID wireids.MachineID                `json:"machine_id"`
	Name      string                           `json:"name"`
	Online    bool                             `json:"online"`
	Supported bool                             `json:"supported"`
	Manifest  *proto.MachineCapabilityManifest `json:"manifest,omitempty"`
}

// MachineCapabilitiesResponse is returned by GET /api/v1/assistant/machine-capabilities.
type MachineCapabilitiesResponse struct {
	Mode     ManifestPlacementMode       `json:"mode"`
	Machines []MachineCapabilityEntry    `json:"machines"`
	Drift    FleetCapabilityDriftSummary `json:"drift"`
}
