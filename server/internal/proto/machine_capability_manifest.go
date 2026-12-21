package proto

import "time"

const (
	// MethodMachineCapabilityManifest is the read-only node RPC returning a redacted
	// declarative capability snapshot (CLIs, shared skill fingerprint, egress, repos).
	MethodMachineCapabilityManifest = "machine.capability_manifest"

	// CapabilityManifestSchemaV1 is the current MachineCapabilityManifest schema version.
	CapabilityManifestSchemaV1 = 1
)

// MachineCapabilityManifestParams configures an on-demand machine.capability_manifest probe.
type MachineCapabilityManifestParams struct {
	Refresh bool `json:"refresh,omitempty"`
}

// CapabilityCLIState is the closed readiness enum for one probed CLI entry.
type CapabilityCLIState string

const (
	CapabilityCLIReady           CapabilityCLIState = "ready"
	CapabilityCLIMissing         CapabilityCLIState = "missing"
	CapabilityCLIUnauthenticated CapabilityCLIState = "unauthenticated"
	CapabilityCLIDaemonDown      CapabilityCLIState = "daemon_unreachable"
	CapabilityCLIPermission      CapabilityCLIState = "permission_denied"
	CapabilityCLIError           CapabilityCLIState = "error"
)

// Valid reports whether s is one of the defined CLI readiness states.
func (s CapabilityCLIState) Valid() bool {
	switch s {
	case CapabilityCLIReady, CapabilityCLIMissing, CapabilityCLIUnauthenticated,
		CapabilityCLIDaemonDown, CapabilityCLIPermission, CapabilityCLIError:
		return true
	default:
		return false
	}
}

// CapabilityCLI describes one probed developer or agent CLI without exposing paths or secrets.
type CapabilityCLI struct {
	Name    string             `json:"name"`
	Found   bool               `json:"found"`
	Version string             `json:"version,omitempty"`
	State   CapabilityCLIState `json:"state"`
}

// CapabilitySkills summarizes the node's shared skills directory with a deterministic digest.
type CapabilitySkills struct {
	Fingerprint string   `json:"fingerprint,omitempty"`
	FileCount   int      `json:"file_count,omitempty"`
	TotalBytes  int64    `json:"total_bytes,omitempty"`
	Truncated   bool     `json:"truncated,omitempty"`
	Names       []string `json:"names,omitempty"`
}

// CapabilityEgress declares static allowlisted network-egress labels without URLs, IPs, or credentials.
type CapabilityEgress struct {
	Class           string `json:"class,omitempty"`
	Region          string `json:"region,omitempty"`
	ProxyConfigured bool   `json:"proxy_configured,omitempty"`
}

// CapabilityRepo summarizes one canonicalized local git repository origin (credentials stripped).
type CapabilityRepo struct {
	Origin string `json:"origin"`
}

// MachineCapabilityManifest is the read-only declarative capability snapshot reported by a node.
type MachineCapabilityManifest struct {
	SchemaVersion int              `json:"schema_version"`
	CheckedAt     time.Time        `json:"checked_at,omitzero"`
	OS            string           `json:"os,omitempty"`
	Arch          string           `json:"arch,omitempty"`
	CLIs          []CapabilityCLI  `json:"clis,omitempty"`
	Skills        CapabilitySkills `json:"skills,omitzero"`
	Egress        CapabilityEgress `json:"egress,omitzero"`
	Repos         []CapabilityRepo `json:"repos,omitempty"`
}
