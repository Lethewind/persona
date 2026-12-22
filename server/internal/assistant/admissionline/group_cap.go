package admissionline

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// GroupCap is one concurrency group evaluated by the admission gate and autopull: either a global
// assistant.admission launcher group (machineScoped=false, counted across all computers) or a synthetic execution
// pool group (machineScoped=true for explicit-member pools, counted only on the pool's resolved member computers).
// A pool group also names its pool (OwnedBy): work that another pool started then never counts against it, even when
// the two pools run the same launchers.
type GroupCap struct {
	name          string
	launchers     []string
	machines      []string
	machineScoped bool
	cap           int
	pool          string
}

// GroupCapOf adapts a global admission launcher group into an unscoped GroupCap.
func GroupCapOf(g assistantwire.LauncherGroup) GroupCap {
	return GroupCap{
		name:      g.Name,
		launchers: slices.Clone(g.Launchers),
		cap:       g.Cap,
	}
}

// PoolGroupCap builds a synthetic execution-pool concurrency cap, optionally restricted to member computers.
func PoolGroupCap(name string, launchers, machines []string, machineScoped bool, cap int) GroupCap {
	var scopedMachines []string
	if machineScoped {
		scopedMachines = slices.Clone(machines)
	}
	return GroupCap{
		name:          name,
		launchers:     slices.Clone(launchers),
		machines:      scopedMachines,
		machineScoped: machineScoped,
		cap:           cap,
	}
}

// OwnedBy returns a copy of g that counts only work owned by pool or by no pool: a task or session another pool
// started is left out even when it runs one of g's launchers. "" keeps the launcher-only count.
func (g GroupCap) OwnedBy(pool string) GroupCap {
	g.launchers = slices.Clone(g.launchers)
	g.machines = slices.Clone(g.machines)
	g.pool = strings.TrimSpace(pool)
	return g
}

// Pool is the execution pool whose cap this group is, "" for a global launcher group.
func (g GroupCap) Pool() string { return g.pool }

// Name is the group's claim-book key and refusal label.
func (g GroupCap) Name() string { return g.name }

// Launchers returns a copy of the launcher names counted in this group.
func (g GroupCap) Launchers() []string { return slices.Clone(g.launchers) }

// Machines returns a copy of the member machine names when the group is machine-scoped.
func (g GroupCap) Machines() []string { return slices.Clone(g.machines) }

// MachineScoped reports whether counting is restricted to the group's member computers.
func (g GroupCap) MachineScoped() bool { return g.machineScoped }

// Cap is the maximum concurrent working tasks permitted in this group.
func (g GroupCap) Cap() int { return g.cap }

// ClaimNames returns the deduplicated non-empty names of active groups (Cap > 0) in order.
func ClaimNames(groups []GroupCap) []string {
	var out []string
	for _, g := range groups {
		if g.cap <= 0 || g.name == "" || slices.Contains(out, g.name) {
			continue
		}
		out = append(out, g.name)
	}
	return out
}

// GroupMatcher is a compiled membership predicate for one GroupCap.
type GroupMatcher struct {
	launchers     map[string]bool
	machines      map[string]bool
	machineScoped bool
	pool          string
}

// Matcher compiles g into a GroupMatcher, canonicalizing member computers with canonical when machine-scoped.
func (g GroupCap) Matcher(canonical func(string) string) GroupMatcher {
	m := GroupMatcher{
		launchers:     make(map[string]bool, len(g.launchers)),
		machineScoped: g.machineScoped,
		pool:          g.pool,
	}
	for _, name := range g.launchers {
		if name = strings.TrimSpace(name); name != "" {
			m.launchers[name] = true
		}
	}
	if g.machineScoped {
		m.machines = make(map[string]bool, len(g.machines))
		for _, raw := range g.machines {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				continue
			}
			if canonical != nil {
				raw = strings.TrimSpace(canonical(raw))
			}
			if raw != "" {
				m.machines[raw] = true
			}
		}
	}
	return m
}

// Empty reports whether no task can match this group (no launchers, or a machine-scoped group with no member computers).
func (m GroupMatcher) Empty() bool {
	return len(m.launchers) == 0 || (m.machineScoped && len(m.machines) == 0)
}

// AllowsLauncher reports whether launcher belongs to this group.
func (m GroupMatcher) AllowsLauncher(launcher string) bool {
	return m.launchers[strings.TrimSpace(launcher)]
}

// AllowsMachine reports whether canonical machine ID canon belongs to this group's scope.
func (m GroupMatcher) AllowsMachine(canon string) bool {
	if !m.machineScoped {
		return true
	}
	canon = strings.TrimSpace(canon)
	return canon != "" && m.machines[canon]
}

// AllowsOwner reports whether work owned by owner (the execution pool that started it, "" none) counts in this group.
// A global launcher group counts every owner; a pool group leaves out work another pool started, so two pools that
// share a launcher never fill each other's cap. Work no pool started still counts, as it always has.
func (m GroupMatcher) AllowsOwner(owner string) bool {
	owner = strings.TrimSpace(owner)
	return m.pool == "" || owner == "" || owner == m.pool
}
