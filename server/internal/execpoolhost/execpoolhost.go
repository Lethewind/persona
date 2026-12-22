// Package execpoolhost is the seam between the core and the execution pools module
// (internal/modules/execution-pools, docs/architecture/core-and-modules.md "The switch"):
// what the core asks of the module (Layer) and what the module asks of the core (Host),
// each in terms both sides name (the standard library, the contracts and the leaf libraries).
// The composition root (internal/modules/all) provides the module in the init of its file,
// under the module's build constraint; without it nothing is provided and the core runs
// without execution pools: no pool or topology routes, no execution_pools or
// execution_pool_reserve capability, no pool bus resolution/reservation, no task pool
// routing and no pool admission cap.
//
// The module is provided while the program initializes, before main runs, and only read afterwards.
//
//persona:layer application
package execpoolhost

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// ModuleID is the execution pools module's id (its module.json): the modules row switches it on or off by this name.
const ModuleID = "execution-pools"

// PoolsSettingKey is the settings table key where saved execution pools live; startup reads it to keep the opt-in
// module on for hubs that saved pools before it became opt-in.
const PoolsSettingKey = "execution.pools"

// Settings is the core's settings rows (the settings table).
type Settings = interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// ExecVerdict is one combination judgement from the core's execution matrix.
type ExecVerdict = interface {
	Spec() proto.ExecutionSpec
	Launcher() string
	WireModel() string
	Blocked() bool
	Level() proto.CombinationLevel
	Rank() int
	Err() error
	Format(lang i18n.Lang) proto.CombinationVerdict
}

// ExecDecl is a point-in-time snapshot of the core's execution declarations (runtimes, channels, machines and aliases).
type ExecDecl = interface {
	Alias(name string) (proto.ExecutionSpec, bool)
	HasRuntime(runtime string) bool
	// CheckChannelModel reports whether channel is known, whether model explicitly matched a listed channel model,
	// whether model is offered (true when model is empty or the channel publishes no catalog), and the matched
	// canonical model ID and extracted effort suffix when listed.
	CheckChannelModel(channel, model string) (displayName string, channelKnown, listed, modelOffered bool, canonical, suffixEffort string)
	Resolve(spec proto.ExecutionSpec, machine string) ExecVerdict
	MachineIDs() []string
	MachineOnline(id string) bool
	LaunchersForChannel(channel string) []string
}

// Layer is what the core asks of the execution pools module.
type Layer interface {
	// Routes registers the module's HTTP routes through handle, in their order.
	Routes(handle func(pattern string, fn http.HandlerFunc))
	// HandleBus handles the execution.pool_resolve, execution.pool_reserve and execution.pool_release bus methods.
	HandleBus(ctx context.Context, method string, decode func(any) error) (any, error)
	// ResolveTask resolves a task's pool reference into machine and launch defaults.
	ResolveTask(ctx context.Context, pool, project, cwd, machine, stickyMachine, model, effort string) (
		resolvedMachine, resolvedCwd, launcher, resolvedModel, resolvedEffort, speed, permissionMode string, err error,
	)
	// AdmissionLimit returns the synthetic admission launcher group for poolID when it is a capped node pool,
	// or ok=false when no pool cap applies. When machineScoped is true (member_mode=explicit), machines holds the
	// pool's resolved member computers and concurrency is counted only on those computers.
	AdmissionLimit(ctx context.Context, poolID, launcher string) (groupName string, launchers, machines []string, machineScoped bool, cap int, ok bool)
	// PoolID returns the canonical id of the pool poolRef (an id or alias) names, or ok=false when none does: work an
	// alias started and work the id started belong to the same pool.
	PoolID(ctx context.Context, poolRef string) (id string, ok bool)
}

// Host is what the execution pools module asks of the core: the same methods as the module's own Host.
type Host interface {
	Logf(format string, args ...any)
	// Settings is nil when the manager has no store.
	Settings() Settings
	// Setting reads a settings row through the core's per-request memo when a store is available.
	Setting(ctx context.Context, key string, out any) (bool, error)
	// PutSettings writes multiple settings rows atomically when the store supports batched transactions,
	// else in key order stopping at the first error.
	PutSettings(ctx context.Context, values map[string]any) error
	// ExecDecl gathers the core's current execution declarations.
	ExecDecl(ctx context.Context) ExecDecl
	// DeviceIDs lists all known machine IDs.
	DeviceIDs(ctx context.Context) []string
	// MachineIDByName resolves a machine ID or display name to its canonical machine ID.
	MachineIDByName(ctx context.Context, name string) (string, bool)
	// Sessions lists the known sessions on machineID.
	Sessions(ctx context.Context, machineID string) ([]proto.Session, error)
	// HeadroomChecker captures the current usage accounts once and returns a scorer for (machine, launcher, model, now).
	HeadroomChecker(ctx context.Context) func(machine, launcher, model string, now time.Time) (known bool, h float64, percent float64)
	// GroupClaims returns the current in-flight admission claims for launcher group.
	GroupClaims(group string) int
	// TryClaimGroup atomically checks active plus in-flight claims for group against cap and, when capacity remains,
	// increments the group's claim count and returns an idempotent release function.
	TryClaimGroup(group string, active, cap int) (release func(), inFlight int, ok bool)
	// PoolOwner returns a lookup of the execution pool that started a session ("" when none is known): a pool's
	// max_concurrent_tasks leaves out sessions another pool started, even on the same launcher.
	PoolOwner(ctx context.Context) func(machineID, sessionID string) string
	// NotePoolSession records that a session started through poolID (an HTTP start that held a reservation).
	NotePoolSession(ctx context.Context, machineID, sessionID, poolID string)
	RequestLang(r *http.Request) i18n.Lang
	AppLang(ctx context.Context, lang string) i18n.Lang
}

var port = moduleswitch.NewPort[func(Host) Layer]("execpoolhost")

// Provide provides the module under its id: new makes its layer for one manager's host (init only; twice panics).
func Provide(module string, new func(Host) Layer) { port.Provide(module, new) }

// InBuild says whether the execution pools module is in this build and s has it on.
func InBuild(s moduleswitch.Set) bool { return port.On(s) }

// New is the module's layer for h; false when the module is not in this build or s switched it off (the `modules`
// setting the manager started with), so it is absent exactly as one built out.
func New(s moduleswitch.Set, h Host) (Layer, bool) {
	newLayer, ok := port.Get(s)
	if !ok {
		return nil, false
	}
	return newLayer(h), true
}
