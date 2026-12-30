package proto

import "time"

// Execution pools (docs/assistant/execution-pools.md): a named capability pool bundles a set of machines (or a
// stateless direct-API route), one or more ordered ExecutionSpec candidates, and an optional concurrency cap behind
// one stable id. Pools are only the ones the owner saves in execution.pools (#18707).

// ExecutionPoolID is the typed slug identifier of an execution pool.
type ExecutionPoolID string

// String returns the raw pool identifier string.
func (id ExecutionPoolID) String() string { return string(id) }

// ExecutionPoolKind distinguishes stateful machine-backed pools from stateless direct-API pools.
type ExecutionPoolKind string

// ExecutionPoolNode runs interactive or headless Agent sessions on member computers.
const ExecutionPoolNode ExecutionPoolKind = "node"

// ExecutionPoolAPI runs stateless direct-API model calls without machine session affinity.
const ExecutionPoolAPI ExecutionPoolKind = "api"

// Valid reports whether k is a known pool kind.
func (k ExecutionPoolKind) Valid() bool {
	return k == ExecutionPoolNode || k == ExecutionPoolAPI
}

// ExecutionPoolMemberMode controls how a node pool chooses its eligible member computers.
type ExecutionPoolMemberMode string

// PoolMembersAutoMatching dynamically includes every known computer that can run at least one candidate of the pool.
const PoolMembersAutoMatching ExecutionPoolMemberMode = "auto_matching"

// PoolMembersExplicit restricts the pool to its explicitly configured Machines list in declared order.
const PoolMembersExplicit ExecutionPoolMemberMode = "explicit"

// Valid reports whether m is a known member mode.
func (m ExecutionPoolMemberMode) Valid() bool {
	return m == PoolMembersAutoMatching || m == PoolMembersExplicit
}

// ExecutionPoolSource records where a pool came from: every pool is one the owner saved.
type ExecutionPoolSource string

const (
	// PoolSourceExplicit is a pool saved in execution.pools.
	PoolSourceExplicit ExecutionPoolSource = "explicit"
)

// ExecutionPoolCandidate is one ordered execution option within a pool.
type ExecutionPoolCandidate struct {
	// Spec holds the four-dimension execution target (runtime, channel, model, effort).
	Spec ExecutionSpec `json:"spec,omitempty"`
	// Launcher is the optional launcher alias compatibility target; when empty on a node pool, Spec is projected onto
	// its matching alias.
	Launcher string `json:"launcher,omitempty"`
	// Speed is the optional start speed ("standard", "fast", "ultrafast").
	Speed string `json:"speed,omitempty"`
	// PermissionMode is the optional default permission mode for starts from this candidate.
	PermissionMode string `json:"permission_mode,omitempty"`
}

// ExecutionPoolConfig is the stored and editable shape of an execution pool.
type ExecutionPoolConfig struct {
	// ID is the pool's stable slug identifier.
	ID ExecutionPoolID `json:"id"`
	// Name is the human-readable label.
	Name string `json:"name,omitempty"`
	// Description summarizes when to use this pool.
	Description string `json:"description,omitempty"`
	// Kind is node (default) or api.
	Kind ExecutionPoolKind `json:"kind,omitempty"`
	// MemberMode is auto_matching (default) or explicit (node pools only).
	MemberMode ExecutionPoolMemberMode `json:"member_mode,omitempty"`
	// Machines are the member computer IDs when MemberMode is explicit (or an optional allowlist).
	Machines []string `json:"machines,omitempty"`
	// Spec is candidate 0's execution spec; flat fields mirror Candidates[0] for single-candidate pools.
	Spec ExecutionSpec `json:"spec,omitempty"`
	// Launcher is candidate 0's launcher alias.
	Launcher string `json:"launcher,omitempty"`
	// Speed is candidate 0's start speed.
	Speed string `json:"speed,omitempty"`
	// PermissionMode is candidate 0's default permission mode.
	PermissionMode string `json:"permission_mode,omitempty"`
	// Candidates lists ordered execution candidates when a pool has more than one option.
	Candidates []ExecutionPoolCandidate `json:"candidates,omitempty"`
	// Aliases are legacy tier or purpose identifiers that also resolve to this pool.
	Aliases []string `json:"aliases,omitempty"`
	// MaxConcurrentTasks caps active tasks across the pool; 0 means unlimited.
	MaxConcurrentTasks int `json:"max_concurrent_tasks,omitempty"`
	// Source is read-only provenance: explicit.
	Source ExecutionPoolSource `json:"source,omitempty"`
	// LegacyRef is read-only provenance of a pool saved from one an older hub generated from a legacy tier
	// ("tier:<name>") or purpose ("purpose:<id>"); new pools have none.
	LegacyRef string `json:"legacy_ref,omitempty"`
	// Updated is when the pool was last saved.
	Updated time.Time `json:"updated,omitzero"`
}

// ExecutionPoolView enriches ExecutionPoolConfig with live readiness and slot availability.
type ExecutionPoolView struct {
	ExecutionPoolConfig
	// ReadyMachines lists online member computers currently able to run at least one candidate (non-blocked).
	ReadyMachines []string `json:"ready_machines"`
	// ActiveTasks is the number of currently active tasks running on this pool's scope.
	ActiveTasks int `json:"active_tasks"`
	// AvailableSlots is remaining concurrency slots (MaxConcurrentTasks - ActiveTasks, floored at 0), or -1 when unlimited.
	AvailableSlots int `json:"available_slots"`
}

// ExecutionPoolRevision is one rollback point in GET /api/v1/execution/pools.
type ExecutionPoolRevision struct {
	// Revision is the pool catalog revision restored by this point.
	Revision int64 `json:"revision"`
	// At is when the change that created this rollback point happened.
	At time.Time `json:"at"`
	// Action is save, delete, or rollback.
	Action string `json:"action"`
	// Pool is the pool id that was changed, when applicable.
	Pool ExecutionPoolID `json:"pool,omitempty"`
	// IDs are the saved pool ids in this point.
	IDs []ExecutionPoolID `json:"ids"`
}

// ExecutionPoolCatalogView is GET /api/v1/execution/pools.
type ExecutionPoolCatalogView struct {
	// Revision is the current pool catalog revision.
	Revision int64 `json:"revision"`
	// Pools contains the saved pools, sorted by ID.
	Pools []ExecutionPoolView `json:"pools"`
	// Rollbacks lists available rollback points, newest first.
	Rollbacks []ExecutionPoolRevision `json:"rollbacks"`
}

// ExecutionPoolResolveRequest is POST /api/v1/execution/pools/resolve.
type ExecutionPoolResolveRequest struct {
	// Pool is the pool id or alias to resolve.
	Pool string `json:"pool"`
	// Project optionally names a project ID, display name, or working directory path matched against topology project
	// placement rules to narrow eligible machines.
	Project string `json:"project,omitempty"`
	// StickyMachine prefers this computer when it is eligible, online, and runnable (e.g. retries/continuations).
	StickyMachine string `json:"sticky_machine,omitempty"`
	// AllowedMachines optionally restricts resolution to the intersection with this list (e.g. project constraints).
	AllowedMachines []string `json:"allowed_machines,omitempty"`
	// MachineDirs optionally supplies per-machine working directories (e.g. from a project/workboard extension) so
	// ResolvedCwd is populated for the selected machine without Core storing project workspaces.
	MachineDirs map[string]string `json:"machine_dirs,omitempty"`
	// SpecOverride overrides non-empty dimensions of the chosen candidate's spec.
	SpecOverride ExecutionSpec `json:"spec_override,omitempty"`
}

// ExecutionPoolCandidateCheck records how one (machine, candidate) option was judged during resolution.
type ExecutionPoolCandidateCheck struct {
	Machine         string           `json:"machine,omitempty"`
	Online          bool             `json:"online,omitempty"`
	Candidate       int              `json:"candidate"`
	Launcher        string           `json:"launcher,omitempty"`
	Spec            ExecutionSpec    `json:"spec,omitempty"`
	Level           CombinationLevel `json:"level"`
	HeadroomKnown   bool             `json:"headroom_known,omitempty"`
	HeadroomPercent float64          `json:"headroom_percent,omitempty"`
	Reason          string           `json:"reason,omitempty"`
}

// ExecutionPoolResolveResult is the resolved execution target and diagnostics from POST /api/v1/execution/pools/resolve.
type ExecutionPoolResolveResult struct {
	PoolID             ExecutionPoolID               `json:"pool_id"`
	PoolName           string                        `json:"pool_name,omitempty"`
	Kind               ExecutionPoolKind             `json:"kind"`
	MatchedProject     ProjectRouteID                `json:"matched_project,omitempty"`
	AllowedMachines    []string                      `json:"allowed_machines,omitempty"`
	ResolvedCwd        string                        `json:"resolved_cwd,omitempty"`
	Machine            string                        `json:"machine,omitempty"`
	StickyHit          bool                          `json:"sticky_hit,omitempty"`
	Candidate          int                           `json:"candidate"`
	Of                 int                           `json:"of"`
	Spec               ExecutionSpec                 `json:"spec"`
	Launcher           string                        `json:"launcher,omitempty"`
	Speed              string                        `json:"speed,omitempty"`
	PermissionMode     string                        `json:"permission_mode,omitempty"`
	Reason             string                        `json:"reason"`
	Verdict            CombinationVerdict            `json:"verdict"`
	ActiveTasks        int                           `json:"active_tasks"`
	MaxConcurrentTasks int                           `json:"max_concurrent_tasks,omitempty"`
	Saturated          bool                          `json:"saturated,omitempty"`
	Checks             []ExecutionPoolCandidateCheck `json:"checks,omitempty"`
}

// TopologyZoneID is the typed slug identifier of a network zone or machine group.
type TopologyZoneID string

// String returns the raw zone identifier string.
func (id TopologyZoneID) String() string { return string(id) }

// ProjectRouteID is the typed slug identifier of a project placement rule.
type ProjectRouteID string

// String returns the raw project route identifier string.
func (id ProjectRouteID) String() string { return string(id) }

// TopologyZone groups physical computers that share a network boundary, trust level, or hardware role.
type TopologyZone struct {
	ID          TopologyZoneID `json:"id"`
	Name        string         `json:"name,omitempty"`
	Description string         `json:"description,omitempty"`
	Machines    []string       `json:"machines,omitempty"`
}

// ProjectRoute pins a project or repository path pattern to a topology zone and/or explicit machines.
type ProjectRoute struct {
	ID          ProjectRouteID  `json:"id"`
	Name        string          `json:"name,omitempty"`
	Match       string          `json:"match,omitempty"`
	Zone        TopologyZoneID  `json:"zone,omitempty"`
	Machines    []string        `json:"machines,omitempty"`
	DefaultPool ExecutionPoolID `json:"default_pool,omitempty"`
}

// ExecutionTopologyConfig is stored in settings under execution.topology.
type ExecutionTopologyConfig struct {
	Zones         []TopologyZone `json:"zones,omitempty"`
	ProjectRoutes []ProjectRoute `json:"project_routes,omitempty"`
}

// ExecutionTopologyView is GET /api/v1/execution/topology.
type ExecutionTopologyView struct {
	Revision      int64          `json:"revision"`
	Zones         []TopologyZone `json:"zones"`
	ProjectRoutes []ProjectRoute `json:"project_routes"`
}
