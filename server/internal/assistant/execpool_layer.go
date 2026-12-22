package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/execpoolhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The execution pools module (internal/modules/execution-pools, docs/architecture/core-and-modules.md "The switch"):
// named capability pools, network topology zones, cross-machine pool resolution/reservation, task pool routing and
// pool admission caps. The core reaches it only through internal/execpoolhost; s.execPools is nil when the module is
// left out of the build (persona_without_execution_pools, persona_core_only) or switched off (the modules row; it is
// opt-in), and then the core serves no pool or topology routes, announces no execution_pools or execution_pool_reserve
// capability, refuses pool bus methods and task pool assignments, and applies no pool admission cap while keeping any
// saved pool rows untouched.

// errPoolsOff is a pool asked for while the module is off.
var errPoolsOff = i18n.ErrEnglish("assistant-execution.err_pools_off")

// poolCapabilities are the hello capabilities only a manager with pools on announces.
var poolCapabilities = []string{assistantwire.CapabilityExecutionPools, assistantwire.CapabilityExecutionPoolReserve}

// executionPoolRoutes loads the execution pools module layer, unless the build omits it or the modules row leaves it
// off, and registers its HTTP routes in the core's order.
func (s *Service) executionPoolRoutes() {
	if l, ok := execpoolhost.New(s.moduleSwitch, execPoolHost{s}); ok {
		s.execPools = l
		s.models().SetPoolPort(purposePoolAdapter{s: s})
		l.Routes(s.handle)
	}
}

type purposePoolAdapter struct{ s *Service }

func (a purposePoolAdapter) LookupNodePool(ctx context.Context, idOrAlias string) (proto.ExecutionPoolID, error) {
	if a.s.execPools == nil {
		return "", errPoolsOff
	}
	res, err := a.ResolvePurposePool(ctx, idOrAlias, "")
	if err != nil {
		return "", err
	}
	if res.Kind != proto.ExecutionPoolNode {
		return "", i18n.Err("assistant-execution.err_pool_not_node", i18n.Args{"pool": idOrAlias})
	}
	return res.PoolID, nil
}

func (a purposePoolAdapter) ResolvePurposePool(ctx context.Context, poolID, machine string) (proto.ExecutionPoolResolveResult, error) {
	if a.s.execPools == nil {
		return proto.ExecutionPoolResolveResult{}, errPoolsOff
	}
	req := proto.ExecutionPoolResolveRequest{Pool: poolID}
	if m := strings.TrimSpace(machine); m != "" {
		req.StickyMachine, req.AllowedMachines = m, []string{m}
	}
	raw, err := json.Marshal(assistantwire.ExecutionPoolResolveParams{Request: req})
	if err != nil {
		return proto.ExecutionPoolResolveResult{}, err
	}
	out, err := a.s.execPools.HandleBus(ctx, assistantwire.MethodExecutionPoolResolve, func(dst any) error {
		return json.Unmarshal(raw, dst)
	})
	if err != nil {
		return proto.ExecutionPoolResolveResult{}, err
	}
	res, _ := out.(proto.ExecutionPoolResolveResult)
	return res, nil
}

// poolsOn says whether the execution pools module is loaded.
func (s *Service) poolsOn() bool { return s.execPools != nil }

// withPools leaves the pool capabilities out of caps unless the module is loaded (no service yet: off).
func withPools(caps []string, svc *Service) []string {
	if svc != nil && svc.poolsOn() {
		return caps
	}
	return slices.DeleteFunc(caps, func(c string) bool { return slices.Contains(poolCapabilities, c) })
}

// handleExecPoolBus dispatches the execution.pool_* bus methods to the module when loaded, or refuses them when off.
func (s *Service) handleExecPoolBus(ctx context.Context, method string, decode func(any) error) (any, error) {
	if s.execPools == nil {
		if method == assistantwire.MethodExecutionPoolRelease {
			var raw json.RawMessage
			if err := decode(&raw); err != nil {
				return nil, err
			}
			return map[string]any{"released": false}, nil
		}
		return nil, badRequest(errPoolsOff)
	}
	return s.execPools.HandleBus(ctx, method, decode)
}

// applyTaskPool resolves an optional PlanTask.Pool into machine and launch defaults.
// Explicit task fields (model, effort, speed, permission, launcher) always win over pool defaults.
func (s *Service) applyTaskPool(ctx context.Context, t *PlanTask) error {
	poolID := strings.TrimSpace(t.Pool)
	if poolID == "" {
		return nil
	}
	if s.execPools == nil {
		return errPoolsOff
	}
	t.Pool = poolID
	sticky := ""
	if m := strings.TrimSpace(t.Machine); m == "" || m == "auto" {
		if cont := strings.TrimSpace(t.Continues); cont != "" {
			if prevTodo, ok := s.todoNow(cont); ok {
				for i := len(prevTodo.Agents) - 1; i >= 0; i-- {
					if mid := strings.TrimSpace(prevTodo.Agents[i].MachineID); mid != "" {
						sticky = mid
						break
					}
				}
			}
		}
	}
	machine, cwd, launcher, model, effort, speed, permMode, err := s.execPools.ResolveTask(
		ctx, poolID, t.Project, t.Cwd, t.Machine, sticky, t.Model, t.Effort,
	)
	if err != nil {
		// When the pool conflicts with the task's project/machine placement, prefer cloning the linked repository onto
		// a pool machine that supports node-prepared workspaces; otherwise fail closed.
		if clonedMachine, clonedCwd, clonedLauncher, clonedModel, clonedEffort, clonedSpeed, clonedPerm, ok := s.tryResolvePoolViaClone(ctx, t, poolID, sticky); ok {
			machine, cwd, launcher, model, effort, speed, permMode = clonedMachine, clonedCwd, clonedLauncher, clonedModel, clonedEffort, clonedSpeed, clonedPerm
			if t.Workspace == nil || t.Workspace.Mode == workspaceNone {
				t.Workspace = &TaskWorkspace{Mode: workspaceNew}
			}
		} else {
			return err
		}
	}
	t.Machine = machine
	// The pool chose the computer among its own; the load and health detours choose among every computer, so they
	// leave a pool's task where it is (a full computer queues it, admission.go).
	t.MachinePolicy = machineFixed
	if cwd != "" {
		t.Cwd = cwd
	}
	if t.Launcher == "" && launcher != "" {
		t.Launcher = launcher
	}
	if t.Model == "" && model != "" {
		t.Model = model
	}
	if t.Effort == "" && effort != "" {
		t.Effort = effort
	}
	if t.Speed == "" && speed != "" {
		t.Speed = speed
	}
	if t.Permission == "" && !t.Readonly && permMode != "" {
		// The pool's mode is the one this start asks for, as if the caller had named it: a start settles its mode from
		// CallerPermission, and from an empty one a runtime that allows everything starts wider than the plan showed.
		mode := permMode
		t.Permission, t.CallerPermission = mode, &mode
	}
	return nil
}

// taskHasCloneableRepository reports whether the task carries a linked repository with a clone URL that a node can
// clone automatically into a new task workspace.
func (s *Service) taskHasCloneableRepository(ctx context.Context, t PlanTask) bool {
	if t.Workspace != nil && t.Workspace.Mode != workspaceNone && t.Workspace.Mode != workspaceNew {
		return false
	}
	todoID := firstNonEmpty(t.TodoID, t.ReuseTodo, t.ReservedTodoID)
	if todoID == "" {
		return false
	}
	set, err := s.savedTodoRepositories(ctx, todoID)
	if err != nil {
		return false
	}
	for _, row := range set.Repositories {
		if row.SourceSnapshot.CloneURL != "" && managedworkspace.AutomaticRepository(row) {
			return true
		}
	}
	return false
}

// taskCanCloneOnMachine reports whether the task has a cloneable repository and machine can prepare a cloned workspace.
func (s *Service) taskCanCloneOnMachine(ctx context.Context, t PlanTask, machine string) bool {
	if strings.TrimSpace(machine) == "" || !s.taskHasCloneableRepository(ctx, t) {
		return false
	}
	support, err := s.managedWorkspace().Capabilities(ctx, machine, "", "")
	return err == nil && managedworkspace.SupportsDispatch(support)
}

// tryResolvePoolViaClone resolves poolID without conflicting project/machine placement constraints when the task can
// clone its repository onto a pool machine that supports node-prepared workspaces.
func (s *Service) tryResolvePoolViaClone(ctx context.Context, t *PlanTask, poolID, sticky string) (
	machine, cwd, launcher, model, effort, speed, permMode string, ok bool,
) {
	if !s.taskHasCloneableRepository(ctx, *t) {
		return "", "", "", "", "", "", "", false
	}
	machine, cwd, launcher, model, effort, speed, permMode, err := s.execPools.ResolveTask(
		ctx, poolID, "", "", "", sticky, t.Model, t.Effort,
	)
	if err != nil || strings.TrimSpace(machine) == "" {
		return "", "", "", "", "", "", "", false
	}
	if !s.taskCanCloneOnMachine(ctx, *t, machine) {
		return "", "", "", "", "", "", "", false
	}
	return machine, cwd, launcher, model, effort, speed, permMode, true
}

// withPoolLimit appends an execution pool's max_concurrent_tasks cap (machine-scoped for explicit pools) alongside any
// global admission launcher_group so pool saturation reuses claimIfAllowed and TaskQueue without shadowing.
func (s *Service) withPoolLimit(ctx context.Context, lim admissionLimits, poolID, launcher string) admissionLimits {
	if strings.TrimSpace(poolID) == "" || s.execPools == nil {
		return lim
	}
	name, launchers, machines, scoped, capVal, ok := s.execPools.AdmissionLimit(ctx, poolID, launcher)
	if !ok || capVal <= 0 {
		return lim
	}
	// The cap leaves out work another pool started on the same launchers (pool_owners.go): bring back the ownership a
	// restart lost before admission reads it under its lock.
	s.refreshPoolOwners(ctx)
	group := admissionline.PoolGroupCap(name, launchers, machines, scoped, capVal).OwnedBy(s.canonicalPoolID(ctx, poolID))
	lim.Groups = append(slices.Clone(lim.Groups), group)
	return lim
}

// execPoolHost is the core as the execution pools module reaches it (execpoolhost.Host).
type execPoolHost struct{ s *Service }

func (h execPoolHost) Logf(format string, args ...any) { h.s.logf(format, args...) }

func (h execPoolHost) Settings() execpoolhost.Settings {
	if st := h.s.store(); st != nil {
		return st
	}
	return nil
}

func (h execPoolHost) Setting(ctx context.Context, key string, out any) (bool, error) {
	st := h.s.store()
	if st == nil {
		return false, nil
	}
	return models.MemoSetting(ctx, st, key, out)
}

func (h execPoolHost) PutSettings(ctx context.Context, values map[string]any) error {
	st := h.s.store()
	if st == nil {
		return errors.New("settings store is unavailable")
	}
	if batch, ok := st.(interface {
		PutSettings(context.Context, map[string]any) error
	}); ok {
		return batch.PutSettings(ctx, values)
	}
	for _, k := range slices.Sorted(maps.Keys(values)) {
		if err := st.PutSetting(ctx, k, values[k]); err != nil {
			return err
		}
	}
	return nil
}

func (h execPoolHost) ExecDecl(ctx context.Context) execpoolhost.ExecDecl {
	return execDeclAdapter{h.s.models().ExecDecl(ctx)}
}

func (h execPoolHost) DeviceIDs(ctx context.Context) []string {
	devs := h.s.devices(ctx)
	out := make([]string, 0, len(devs))
	for _, dev := range devs {
		out = append(out, dev.ID)
	}
	return out
}

func (h execPoolHost) MachineIDByName(ctx context.Context, name string) (string, bool) {
	if m, ok := h.s.machineByName(ctx, name); ok {
		return h.s.canonical(m.ID), true
	}
	if name = strings.TrimSpace(name); name != "" {
		if canon := strings.TrimSpace(h.s.canonical(name)); canon != "" && canon != name {
			return canon, true
		}
	}
	return "", false
}

func (h execPoolHost) Sessions(ctx context.Context, machineID string) ([]proto.Session, error) {
	return h.s.sessions(ctx, machineID)
}

func (h execPoolHost) HeadroomChecker(ctx context.Context) func(machine, launcher, model string, now time.Time) (bool, float64, float64) {
	accounts := h.s.models().UsageAccounts(ctx)
	return func(machine, launcher, model string, now time.Time) (bool, float64, float64) {
		hr := h.s.models().CandidateHeadroomAt(ctx, accounts, machine, launcher, model, now)
		return hr.Known, hr.H, hr.Percent
	}
}

func (h execPoolHost) GroupClaims(group string) int { return h.s.groupClaims(group) }

// PoolOwner returns the lookup of the pool that started a session ("" none), after rebuilding what a restart lost.
func (h execPoolHost) PoolOwner(ctx context.Context) func(machineID, sessionID string) string {
	h.s.refreshPoolOwners(ctx)
	return h.s.sessionPool
}

// NotePoolSession records that a session started through a pool (an HTTP start's reservation) runs for that pool.
func (h execPoolHost) NotePoolSession(ctx context.Context, machineID, sessionID, poolID string) {
	h.s.notePoolSession(ctx, machineID, sessionID, poolID)
}

func (h execPoolHost) TryClaimGroup(group string, active, capVal int) (func(), int, bool) {
	return h.s.tryClaimGroup(group, active, capVal)
}

func (h execPoolHost) RequestLang(r *http.Request) i18n.Lang { return h.s.requestLang(r) }

func (h execPoolHost) AppLang(ctx context.Context, lang string) i18n.Lang {
	return h.s.appLang(ctx, lang)
}

type execDeclAdapter struct{ d models.ExecDecl }

func (a execDeclAdapter) Alias(name string) (proto.ExecutionSpec, bool) {
	al, ok := a.d.Alias(name)
	if !ok {
		return proto.ExecutionSpec{}, false
	}
	return al.Spec, true
}

func (a execDeclAdapter) HasRuntime(runtime string) bool {
	_, ok := a.d.Runtimes[runtime]
	return ok
}

func (a execDeclAdapter) CheckChannelModel(channel, model string) (string, bool, bool, bool, string, string) {
	ch, ok := a.d.Channels[channel]
	if !ok {
		return "", false, false, false, "", ""
	}
	display := cmp.Or(ch.DisplayName, ch.Name)
	if model == "" || len(ch.Models) == 0 {
		return display, true, false, true, model, ""
	}
	m, suffixEffort, listed := models.FindModel(ch, model)
	if !listed {
		return display, true, false, false, "", ""
	}
	return display, true, true, true, cmp.Or(m.Canonical, model), suffixEffort
}

func (a execDeclAdapter) Resolve(spec proto.ExecutionSpec, machine string) execpoolhost.ExecVerdict {
	return execVerdictAdapter{a.d.Resolve(spec, machine)}
}

func (a execDeclAdapter) MachineIDs() []string {
	return slices.Sorted(maps.Keys(a.d.Machines))
}

func (a execDeclAdapter) MachineOnline(id string) bool {
	mr, ok := a.d.Machines[id]
	return ok && mr.Online
}

func (a execDeclAdapter) LaunchersForChannel(channel string) []string {
	var out []string
	for _, al := range a.d.Aliases {
		if al.Spec.Channel == channel {
			out = append(out, al.Name)
		}
	}
	return out
}

type execVerdictAdapter struct{ v models.ExecVerdict }

func (a execVerdictAdapter) Spec() proto.ExecutionSpec                   { return a.v.Spec }
func (a execVerdictAdapter) Launcher() string                            { return a.v.Launcher }
func (a execVerdictAdapter) WireModel() string                           { return a.v.WireModel }
func (a execVerdictAdapter) Blocked() bool                               { return a.v.Blocked() }
func (a execVerdictAdapter) Level() proto.CombinationLevel               { return a.v.Level() }
func (a execVerdictAdapter) Rank() int                                   { return a.v.Rank() }
func (a execVerdictAdapter) Err() error                                  { return a.v.Err() }
func (a execVerdictAdapter) Format(l i18n.Lang) proto.CombinationVerdict { return a.v.ProtoVerdict(l) }
