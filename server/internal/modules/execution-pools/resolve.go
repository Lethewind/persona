package executionpools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Cross-machine execution pool resolver, concurrency reservations, task routing and admission cap
// (docs/assistant/execution-pools.md): given a pool id (or alias), optional sticky machine, optional allowed machine
// filter, and optional spec override, picks the best runnable (machine, candidate) pair using the core's execution
// matrix, online readiness, sticky affinity, quota headroom, and concurrency saturation accounting.

const (
	poolReasonAPI            = "api"
	poolReasonSticky         = "sticky"
	poolReasonFirst          = "first"
	poolReasonHeadroom       = "headroom"
	poolReasonFailover       = "failover"
	poolReasonNoReadyMachine = "no_ready_machine"
)

// defaultPoolReservationTTL bounds how long an HTTP session start may hold an unlinked pool slot before the module
// automatically reclaims it (for example if the hub crashes before calling execution.pool_release).
const (
	defaultPoolReservationTTL   = 4 * time.Minute
	poolReservationStoreTimeout = 5 * time.Second
)

type poolReservation struct {
	groupName string
	expiresAt time.Time
	release   func()
	timer     *time.Timer
	restored  bool // loaded from PG on startup; timer expiry stays read-only (W5-1 Stage-A probation safe)
}

func poolAdmissionGroupName(id proto.ExecutionPoolID) string {
	return "pool:" + id.String()
}

// PoolID returns the canonical id of the pool poolRef (an id or alias) names.
func (s *Service) PoolID(ctx context.Context, poolRef string) (string, bool) {
	ep, ok := s.lookupEffectivePool(ctx, poolRef)
	if !ok || ep.config.ID == "" {
		return "", false
	}
	return ep.config.ID.String(), true
}

// ensureReservationsRestored lazily reloads active reservations from Postgres once via non-lock-holding
// bounded singleflight. Strictly read-only (SELECT only, never DELETE; W5-1 Hook #9) and retryable on failure.
func (s *Service) ensureReservationsRestored(ctx context.Context) error {
	st := s.reservationStore()
	if st == nil || s.h == nil || s.restored.Load() {
		return nil
	}
	s.restoreMu.Lock()
	if s.restored.Load() {
		s.restoreMu.Unlock()
		return nil
	}
	flight := s.restoreFlight
	if flight == nil {
		flight = &poolRestoreFlight{done: make(chan struct{})}
		s.restoreFlight = flight
		go s.runReservationsRestore(st, flight)
	}
	s.restoreMu.Unlock()
	select {
	case <-flight.done:
		return flight.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) runReservationsRestore(st poolReservationStore, flight *poolRestoreFlight) {
	rctx, cancel := context.WithTimeout(context.Background(), poolReservationStoreTimeout)
	defer cancel()
	type pendingRestore struct {
		resKey    assistantwire.ExecutionPoolReservationID
		groupName string
		remaining time.Duration
	}
	var loaded []pendingRestore
	err := st.ListExecutionPoolReservations(rctx, func(reservationKey, _ string, groupName, _ string, _ int64, remaining time.Duration) {
		if reservationKey != "" && groupName != "" && remaining > 0 {
			loaded = append(loaded, pendingRestore{assistantwire.ExecutionPoolReservationID(reservationKey), groupName, remaining})
		}
	})
	if err != nil {
		s.logf("execution-pools: restore reservations: %v", err)
	} else {
		now := time.Now()
		for _, item := range loaded {
			if release, _, ok := s.h.TryClaimGroup(item.groupName, 0, math.MaxInt); ok {
				s.installReservation(item.resKey, item.groupName, now.Add(item.remaining), item.remaining, release, true)
			}
		}
		s.restored.Store(true)
	}
	flight.err = err
	s.restoreMu.Lock()
	if s.restoreFlight == flight {
		s.restoreFlight = nil
	}
	s.restoreMu.Unlock()
	close(flight.done)
}

func (s *Service) installReservation(id assistantwire.ExecutionPoolReservationID, group string, expiresAt time.Time, ttl time.Duration, release func(), restored bool) {
	s.resMu.Lock()
	if s.reservations == nil {
		s.reservations = map[assistantwire.ExecutionPoolReservationID]*poolReservation{}
	}
	if _, exists := s.reservations[id]; exists {
		s.resMu.Unlock()
		if release != nil {
			release()
		}
		return
	}
	s.reservations[id] = &poolReservation{groupName: group, expiresAt: expiresAt, release: release, restored: restored, timer: time.AfterFunc(ttl, func() { s.expireReservation(id) })}
	s.resMu.Unlock()
}

func (s *Service) sweepExpiredReservations(now time.Time) {
	type expiredReservation struct {
		id  assistantwire.ExecutionPoolReservationID
		res *poolReservation
	}
	var expired []expiredReservation
	s.resMu.Lock()
	for id, r := range s.reservations {
		if !now.Before(r.expiresAt) {
			delete(s.reservations, id)
			expired = append(expired, expiredReservation{id: id, res: r})
		}
	}
	s.resMu.Unlock()
	for _, item := range expired {
		if item.res.timer != nil {
			item.res.timer.Stop()
		}
		if item.res.release != nil {
			item.res.release()
		}
		s.deleteExpiredReservation(item.id, item.res)
	}
}

func (s *Service) expireReservation(id assistantwire.ExecutionPoolReservationID) {
	s.resMu.Lock()
	r, ok := s.reservations[id]
	delete(s.reservations, id)
	s.resMu.Unlock()
	if !ok {
		return
	}
	if r.release != nil {
		r.release()
	}
	s.deleteExpiredReservation(id, r)
}

// deleteExpiredReservation removes a locally created expired row via conditional delete so a retired/clock-skewed
// manager never deletes a live PG row. Restored rows stay strictly read-only on expiry (W5-1 Stage-A probation safe).
func (s *Service) deleteExpiredReservation(id assistantwire.ExecutionPoolReservationID, r *poolReservation) {
	if r.restored {
		return
	}
	if st := s.reservationStore(); st != nil {
		dctx, cancel := context.WithTimeout(context.Background(), poolReservationStoreTimeout)
		err := st.DeleteExpiredExecutionPoolReservation(dctx, string(id))
		cancel()
		if err != nil {
			s.logf("execution-pools: delete expired reservation %s: %v", id, err)
		}
	}
}

func (s *Service) poolGroupClaims(ctx context.Context, groupName string) (int, error) {
	if err := s.ensureReservationsRestored(ctx); err != nil {
		return 0, err
	}
	s.sweepExpiredReservations(time.Now())
	return s.h.GroupClaims(groupName), nil
}

func (s *Service) reservePoolGroupSlot(ctx context.Context, poolID proto.ExecutionPoolID, workingActive, maxConcurrent int) (assistantwire.ExecutionPoolReservationID, int, bool, error) {
	group := poolAdmissionGroupName(poolID)
	if err := s.ensureReservationsRestored(ctx); err != nil {
		return "", workingActive + s.h.GroupClaims(group), false, err
	}
	s.sweepExpiredReservations(time.Now())
	release, inFlight, ok := s.h.TryClaimGroup(group, workingActive, maxConcurrent)
	if !ok {
		return "", inFlight, false, nil
	}
	id := assistantwire.ExecutionPoolReservationID("res-" + randomHex(12))
	s.resMu.Lock()
	ttl := s.reservationTTL
	s.resMu.Unlock()
	if ttl <= 0 {
		ttl = defaultPoolReservationTTL
	}
	if st := s.reservationStore(); st != nil {
		if err := st.PutExecutionPoolReservation(ctx, string(id), poolID.String(), group, ttl); err != nil {
			if release != nil {
				release()
			}
			return "", inFlight, false, err
		}
	}
	s.installReservation(id, group, time.Now().Add(ttl), ttl, release, false)
	return id, inFlight, true, nil
}

// releaseExecutionPoolSlot releases an HTTP pool slot reservation by id; repeating it or calling after TTL expiry is a no-op.
func (s *Service) releaseExecutionPoolSlot(id assistantwire.ExecutionPoolReservationID) bool {
	return s.releaseExecutionPoolSlotCtx(context.Background(), id)
}

// releaseStartedPoolSlot releases a reservation whose start made the session machineID/sessionID: the core then
// counts that session against the reserving pool's cap only, never against another pool on the same launcher.
func (s *Service) releaseStartedPoolSlot(ctx context.Context, id assistantwire.ExecutionPoolReservationID, machineID, sessionID string) bool {
	machineID, sessionID = strings.TrimSpace(machineID), strings.TrimSpace(sessionID)
	if id != "" && machineID != "" && sessionID != "" && s.h != nil && s.ensureReservationsRestored(ctx) == nil {
		s.resMu.Lock()
		r, ok := s.reservations[id]
		s.resMu.Unlock()
		if pool, named := strings.CutPrefix(r.groupName, "pool:"); ok && named && pool != "" {
			s.h.NotePoolSession(ctx, machineID, sessionID, pool)
		}
	}
	return s.releaseExecutionPoolSlotCtx(ctx, id)
}

func (s *Service) releaseExecutionPoolSlotCtx(ctx context.Context, id assistantwire.ExecutionPoolReservationID) bool {
	if id == "" || s.ensureReservationsRestored(ctx) != nil {
		return false // never run bare DELETE while restore failed/in-flight (avoids orphaning restored claims)
	}
	s.sweepExpiredReservations(time.Now())
	s.resMu.Lock()
	r, ok := s.reservations[id]
	delete(s.reservations, id)
	s.resMu.Unlock()
	if ok {
		if r.timer != nil {
			r.timer.Stop()
		}
		if r.release != nil {
			r.release()
		}
	}
	if st := s.reservationStore(); st != nil {
		if err := st.DeleteExecutionPoolReservation(ctx, string(id)); err != nil {
			s.logf("execution-pools: delete reservation %s: %v", id, err)
		}
	}
	return ok
}

// poolCandidateLaunchers resolves the declared launchers for a channel-scoped candidate (c.Launcher == "" and
// c.Spec.Channel != ""). Declared channel aliases are narrowed to c.Spec.Runtime when set; if none match, only
// self-identifying native ("native:<rt>") and shell ("shell:<name>") channels fall back to their implied launcher
// name, so a non-native gateway channel never falls back to a bare runtime name.
func poolCandidateLaunchers(decl execDecl, c proto.ExecutionPoolCandidate) []string {
	var out []string
	if decl != nil {
		for _, name := range decl.LaunchersForChannel(c.Spec.Channel) {
			if c.Spec.Runtime != "" {
				if aliasSpec, ok := decl.Alias(name); ok && aliasSpec.Runtime != "" && aliasSpec.Runtime != c.Spec.Runtime {
					continue
				}
			}
			out = append(out, name)
		}
	}
	if len(out) > 0 {
		return out
	}
	if nativeRT, isNative := proto.NativeChannelRuntime(c.Spec.Channel); isNative && (c.Spec.Runtime == "" || c.Spec.Runtime == nativeRT) {
		return []string{nativeRT}
	}
	if shellLauncher, isShell := proto.ShellChannelLauncher(c.Spec.Channel); isShell {
		return []string{shellLauncher}
	}
	return nil
}

// resolveMachineNames trims, resolves known display names or host/canonical aliases via Host.MachineIDByName (never
// calling Host.ExecDecl), and deduplicates machine references, keeping trimmed fallback names for unknown/offline
// entries.
func (s *Service) resolveMachineNames(ctx context.Context, raw []string) []string {
	var out []string
	for _, entry := range raw {
		m := strings.TrimSpace(entry)
		if m == "" {
			continue
		}
		if s.h != nil {
			if resolved, ok := s.h.MachineIDByName(ctx, m); ok {
				if resolved = strings.TrimSpace(resolved); resolved != "" {
					m = resolved
				}
			}
		}
		if !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	return out
}

func (s *Service) poolExplicitMachines(ctx context.Context, p proto.ExecutionPoolConfig) []string {
	return s.resolveMachineNames(ctx, p.Machines)
}

// AdmissionLimit returns the synthetic admission launcher group (name, launchers, machines, machineScoped, cap) for
// poolID when it is a capped node pool, or ok=false when no pool cap applies.
func (s *Service) AdmissionLimit(ctx context.Context, poolID, launcher string) (string, []string, []string, bool, int, bool) {
	_ = s.ensureReservationsRestored(ctx)
	s.sweepExpiredReservations(time.Now())
	if strings.TrimSpace(poolID) == "" {
		return "", nil, nil, false, 0, false
	}
	ep, ok := s.lookupEffectivePool(ctx, poolID)
	if !ok || ep.config.Kind != proto.ExecutionPoolNode || ep.config.MaxConcurrentTasks <= 0 {
		return "", nil, nil, false, 0, false
	}
	var launchers []string
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name != "" && !strings.Contains(name, " ") && !slices.Contains(launchers, name) {
			launchers = append(launchers, name)
		}
	}
	var (
		decl       execDecl
		declLoaded bool
	)
	for _, c := range poolCandidates(ep.config) {
		if c.Launcher != "" {
			add(c.Launcher)
			continue
		}
		if c.Spec.Channel != "" {
			if !declLoaded {
				if s.h != nil {
					decl = s.h.ExecDecl(ctx)
				}
				declLoaded = true
			}
			for _, name := range poolCandidateLaunchers(decl, c) {
				add(name)
			}
			continue
		}
		add(c.Spec.Runtime)
	}
	add(launcher)
	if len(launchers) == 0 {
		return "", nil, nil, false, 0, false
	}
	var (
		machines      []string
		machineScoped bool
	)
	if ep.config.MemberMode == proto.PoolMembersExplicit {
		machineScoped = true
		machines = s.poolExplicitMachines(ctx, ep.config)
	}
	return poolAdmissionGroupName(ep.config.ID), launchers, machines, machineScoped, ep.config.MaxConcurrentTasks, true
}

func poolBusErr(err error, lang i18n.Lang) error {
	if errors.Is(err, errPoolNotFound) {
		return badRequest(err, lang)
	}
	return err
}

// HandleBus serves execution.pool_resolve, execution.pool_reserve and execution.pool_release.
func (s *Service) HandleBus(ctx context.Context, method string, decode func(any) error) (any, error) {
	switch method {
	case assistantwire.MethodExecutionPoolResolve:
		var p assistantwire.ExecutionPoolResolveParams
		if err := decode(&p); err != nil {
			return nil, err
		}
		lang := s.h.AppLang(ctx, p.Lang)
		res, err := s.resolveExecutionPool(ctx, p.Request, lang)
		return res, poolBusErr(err, lang)
	case assistantwire.MethodExecutionPoolReserve:
		var p assistantwire.ExecutionPoolResolveParams
		if err := decode(&p); err != nil {
			return nil, err
		}
		lang := s.h.AppLang(ctx, p.Lang)
		res, reservationID, err := s.reserveExecutionPool(ctx, p.Request, lang)
		if err != nil {
			return nil, poolBusErr(err, lang)
		}
		return assistantwire.ExecutionPoolReserveResult{Result: res, ReservationID: reservationID}, nil
	case assistantwire.MethodExecutionPoolRelease:
		var p assistantwire.ExecutionPoolReleaseParams
		if err := decode(&p); err != nil {
			return nil, err
		}
		return assistantwire.ExecutionPoolReleaseResult{Released: s.releaseStartedPoolSlot(ctx, p.ReservationID, p.MachineID.String(), p.SessionID.String())}, nil
	}
	return nil, fmt.Errorf("unknown execution pool bus method %q", method)
}

// candidateVerdict wraps either a core ExecVerdict (possibly with launcher overridden to the candidate's named
// launcher) or a local blocked verdict when a candidate names a launcher that is no longer declared.
type candidateVerdict struct {
	base           execVerdict
	spec           proto.ExecutionSpec
	launcher       string
	missingChannel bool
}

func (v candidateVerdict) blocked() bool {
	if v.missingChannel {
		return true
	}
	return v.base.Blocked()
}

func (v candidateVerdict) level() proto.CombinationLevel {
	if v.missingChannel {
		return proto.CombinationBlocked
	}
	return v.base.Level()
}

func (v candidateVerdict) rank() int {
	if v.missingChannel {
		return 0
	}
	return v.base.Rank()
}

func (v candidateVerdict) resolvedSpec() proto.ExecutionSpec {
	if v.missingChannel {
		return v.spec
	}
	return v.base.Spec()
}

func (v candidateVerdict) wireModel() string {
	if v.missingChannel {
		return ""
	}
	return v.base.WireModel()
}

func (v candidateVerdict) wire(lang i18n.Lang) proto.CombinationVerdict {
	if v.missingChannel {
		return proto.CombinationVerdict{
			Spec:  v.spec,
			Level: proto.CombinationBlocked,
			Reasons: []proto.CombinationReason{{
				Code:      proto.ReasonChannelUnknown,
				Dimension: "channel",
				Text:      i18n.T(lang, "assistant-execution.reason_channel_unknown", i18n.Args{"channel": v.launcher}),
			}},
		}
	}
	return v.base.Format(lang)
}

// poolCandidateMachines returns the ordered list of computers eligible for pool p, narrowed by allowed when non-empty.
func (s *Service) poolCandidateMachines(ctx context.Context, p proto.ExecutionPoolConfig, decl execDecl, allowed []string) []string {
	var base []string
	if p.MemberMode == proto.PoolMembersExplicit {
		base = s.poolExplicitMachines(ctx, p)
	} else {
		base = decl.MachineIDs()
	}
	if len(allowed) == 0 {
		return base
	}
	allowSet := map[string]bool{}
	for _, m := range s.resolveMachineNames(ctx, allowed) {
		allowSet[m] = true
	}
	if len(allowSet) == 0 {
		return base
	}
	var out []string
	for _, m := range base {
		if allowSet[m] {
			out = append(out, m)
		}
	}
	return out
}

// resolvePoolCandidateVerdict evaluates one pool candidate on machine using the four-dimension matrix.
func resolvePoolCandidateVerdict(decl execDecl, cand proto.ExecutionPoolCandidate, machine string, override proto.ExecutionSpec) candidateVerdict {
	spec := override.Trimmed().Inherit(cand.Spec.Trimmed())
	if cand.Launcher == "" {
		v := decl.Resolve(spec, machine)
		return candidateVerdict{base: v, launcher: v.Launcher()}
	}
	// A candidate that names its launcher runs under that launcher and nothing else: the runtime and channel it leaves
	// out are the launcher's, and the start keeps its name even where another launcher runs the same pair. One that is
	// gone blocks the candidate, so the pool's next one is tried instead of whatever else happens to run.
	aliasSpec, ok := decl.Alias(cand.Launcher)
	if !ok || !launcherAgrees(aliasSpec, spec) { // gone, or no longer what the candidate says beside it (a save refuses that)
		return candidateVerdict{spec: spec, launcher: cand.Launcher, missingChannel: true}
	}
	spec.Runtime, spec.Channel = cmp.Or(spec.Runtime, aliasSpec.Runtime), cmp.Or(spec.Channel, aliasSpec.Channel)
	v := decl.Resolve(spec, machine)
	return candidateVerdict{base: v, launcher: cand.Launcher}
}

// countPoolActiveTasks counts currently working sessions across the pool's member scope and launchers, leaving out
// sessions another pool started: two pools that share a launcher never fill each other's cap.
func (s *Service) countPoolActiveTasks(ctx context.Context, p proto.ExecutionPoolConfig) int {
	if p.Kind != proto.ExecutionPoolNode || s.h == nil {
		return 0
	}
	ownerOf := s.h.PoolOwner(ctx)
	cands := poolCandidates(p)
	launchers := map[string]bool{}
	runtimes := map[string]bool{}
	models := map[string]bool{}
	var (
		decl       execDecl
		declLoaded bool
	)
	for _, c := range cands {
		if c.Launcher != "" {
			launchers[c.Launcher] = true
			continue
		}
		if c.Spec.Channel != "" {
			if !declLoaded {
				if s.h != nil {
					decl = s.h.ExecDecl(ctx)
				}
				declLoaded = true
			}
			for _, name := range poolCandidateLaunchers(decl, c) {
				launchers[name] = true
			}
			continue
		}
		if c.Spec.Runtime != "" {
			runtimes[c.Spec.Runtime] = true
			continue
		}
		if c.Spec.Model != "" {
			models[c.Spec.Model] = true
		}
	}
	var machineIDs []string
	if p.MemberMode == proto.PoolMembersExplicit {
		machineIDs = s.poolExplicitMachines(ctx, p)
	} else {
		machineIDs = s.h.DeviceIDs(ctx)
	}
	count := 0
	for _, mID := range machineIDs {
		sessions, err := s.h.Sessions(ctx, mID)
		if err != nil {
			continue
		}
		for _, sess := range sessions {
			if sess.State != proto.StateWorking {
				continue
			}
			if ownerOf != nil {
				if owner := ownerOf(mID, sess.SessionID); owner != "" && owner != p.ID.String() {
					continue // another pool started it: that pool's slot, not this one's
				}
			}
			matched := false
			if sess.Launcher != "" {
				matched = launchers[sess.Launcher]
			} else if sess.Agent != "" && launchers[sess.Agent] {
				matched = true
			}
			if !matched && sess.Agent != "" && runtimes[sess.Agent] {
				matched = true
			}
			if !matched && sess.Model != "" && models[sess.Model] {
				matched = true
			}
			if matched {
				count++
			}
		}
	}
	return count
}

// resolveExecutionPool resolves a pool request to a concrete target with full diagnostics without taking a reservation.
func (s *Service) resolveExecutionPool(ctx context.Context, req proto.ExecutionPoolResolveRequest, lang i18n.Lang) (proto.ExecutionPoolResolveResult, error) {
	out, workingActive, err := s.resolveExecutionPoolWorking(ctx, req, lang)
	if err != nil {
		return out, err
	}
	if out.Kind == proto.ExecutionPoolNode {
		claims, err := s.poolGroupClaims(ctx, poolAdmissionGroupName(out.PoolID))
		if err != nil {
			return proto.ExecutionPoolResolveResult{}, err
		}
		out.ActiveTasks = workingActive + claims
		out.Saturated = out.MaxConcurrentTasks > 0 && out.ActiveTasks >= out.MaxConcurrentTasks
	}
	return out, nil
}

// reserveExecutionPool resolves a pool request and, for runnable capped node pools, atomically claims one slot
// so concurrent HTTP starts cannot oversubscribe max_concurrent_tasks.
func (s *Service) reserveExecutionPool(ctx context.Context, req proto.ExecutionPoolResolveRequest, lang i18n.Lang) (proto.ExecutionPoolResolveResult, assistantwire.ExecutionPoolReservationID, error) {
	out, workingActive, err := s.resolveExecutionPoolWorking(ctx, req, lang)
	if err != nil || out.Kind != proto.ExecutionPoolNode {
		return out, "", err
	}
	if out.Machine == "" || out.Verdict.Level == proto.CombinationBlocked || out.MaxConcurrentTasks <= 0 {
		claims, err := s.poolGroupClaims(ctx, poolAdmissionGroupName(out.PoolID))
		if err != nil {
			return out, "", err
		}
		out.ActiveTasks = workingActive + claims
		out.Saturated = out.MaxConcurrentTasks > 0 && out.ActiveTasks >= out.MaxConcurrentTasks
		return out, "", nil
	}
	id, inFlight, ok, err := s.reservePoolGroupSlot(ctx, out.PoolID, workingActive, out.MaxConcurrentTasks)
	if err != nil {
		return out, "", err
	}
	out.ActiveTasks = inFlight
	out.Saturated = !ok
	return out, id, nil
}

type poolHeadroom struct {
	known   bool
	h       float64
	percent float64
}

func (s *Service) resolveExecutionPoolWorking(ctx context.Context, req proto.ExecutionPoolResolveRequest, lang i18n.Lang) (proto.ExecutionPoolResolveResult, int, error) {
	var matchedRoute *proto.ProjectRoute
	var projMachines []string
	if proj := strings.TrimSpace(req.Project); proj != "" {
		matchedRoute, projMachines = s.resolveProjectPlacement(ctx, proj)
	}
	poolRef := strings.TrimSpace(req.Pool)
	if poolRef == "" && matchedRoute != nil && matchedRoute.DefaultPool != "" {
		poolRef = matchedRoute.DefaultPool.String()
	}
	ep, ok := s.lookupEffectivePool(ctx, poolRef)
	if !ok {
		return proto.ExecutionPoolResolveResult{}, 0, errPoolNotFound
	}
	p := ep.config
	cands := poolCandidates(p)
	override := req.SpecOverride.Trimmed()
	out := proto.ExecutionPoolResolveResult{
		PoolID:             p.ID,
		PoolName:           p.Name,
		Kind:               p.Kind,
		Of:                 len(cands),
		MaxConcurrentTasks: p.MaxConcurrentTasks,
	}
	if matchedRoute != nil {
		out.MatchedProject = matchedRoute.ID
	}

	if p.Kind == proto.ExecutionPoolAPI {
		spec := override.Inherit(cands[0].Spec.Trimmed())
		out.Spec = spec
		out.Launcher = cands[0].Launcher
		out.Speed = cands[0].Speed
		out.PermissionMode = cands[0].PermissionMode
		out.Reason = poolReasonAPI
		out.Verdict = proto.CombinationVerdict{
			Spec:        spec,
			Level:       proto.CombinationAllowed,
			Recommended: true,
		}
		return out, 0, nil
	}

	decl := s.h.ExecDecl(ctx)
	active := s.countPoolActiveTasks(ctx, p)
	out.ActiveTasks = active
	if p.MaxConcurrentTasks > 0 && active >= p.MaxConcurrentTasks {
		out.Saturated = true
	}

	sticky := strings.TrimSpace(req.StickyMachine)
	if sticky != "" {
		if mID, ok := s.h.MachineIDByName(ctx, sticky); ok {
			sticky = mID
		}
	}
	constrained := len(req.AllowedMachines) > 0
	allowed := s.resolveMachineNames(ctx, req.AllowedMachines)
	if matchedRoute != nil {
		// A route that names where its project runs holds even while nothing is there (an empty zone): the
		// project then has no computer, rather than every computer of the pool.
		if matchedRoute.Zone != "" || len(matchedRoute.Machines) > 0 {
			constrained = true
			projResolved := s.resolveMachineNames(ctx, projMachines)
			if len(projResolved) == 0 || (len(req.AllowedMachines) > 0 && len(allowed) == 0) {
				allowed = nil
			} else {
				allowed = intersectMachineLists(allowed, projResolved)
			}
		}
	}
	if len(allowed) > 0 {
		out.AllowedMachines = slices.Clone(allowed)
	}
	var machines []string
	if constrained && len(allowed) == 0 {
		machines = nil
	} else {
		machines = s.poolCandidateMachines(ctx, p, decl, allowed)
	}
	checkHeadroom := s.h.HeadroomChecker(ctx)
	now := time.Now()

	type option struct {
		machine   string
		online    bool
		stickyHit bool
		candIdx   int
		cand      proto.ExecutionPoolCandidate
		verdict   candidateVerdict
		headroom  poolHeadroom
		check     proto.ExecutionPoolCandidateCheck
	}

	var viable []option
	var firstBlocked *option

	for _, mID := range machines {
		online := decl.MachineOnline(mID)
		for ci, cand := range cands {
			v := resolvePoolCandidateVerdict(decl, cand, mID, override)
			vSpec := v.resolvedSpec()
			var h poolHeadroom
			if checkHeadroom != nil {
				h.known, h.h, h.percent = checkHeadroom(mID, v.launcher, cmp.Or(v.wireModel(), vSpec.Model), now)
			}
			chk := proto.ExecutionPoolCandidateCheck{
				Machine:         mID,
				Online:          online,
				Candidate:       ci,
				Launcher:        v.launcher,
				Spec:            vSpec,
				Level:           v.level(),
				HeadroomKnown:   h.known,
				HeadroomPercent: h.percent,
			}
			if v.blocked() {
				w := v.wire(lang)
				if len(w.Reasons) > 0 {
					chk.Reason = w.Reasons[0].Text
				}
			} else if !online {
				chk.Reason = "offline"
			} else if h.known && h.h <= 0 {
				chk.Reason = "quota_exhausted"
			}
			out.Checks = append(out.Checks, chk)

			opt := option{
				machine:   mID,
				online:    online,
				stickyHit: sticky != "" && mID == sticky,
				candIdx:   ci,
				cand:      cand,
				verdict:   v,
				headroom:  h,
				check:     chk,
			}
			if v.blocked() {
				if firstBlocked == nil {
					cp := opt
					firstBlocked = &cp
				}
				continue
			}
			viable = append(viable, opt)
		}
	}

	if len(viable) == 0 {
		out.Reason = poolReasonNoReadyMachine
		if firstBlocked != nil {
			out.Machine = firstBlocked.machine
			out.Candidate = firstBlocked.candIdx
			out.Spec = firstBlocked.verdict.resolvedSpec()
			out.Launcher = firstBlocked.verdict.launcher
			out.Verdict = firstBlocked.verdict.wire(lang)
		} else {
			out.Verdict = proto.CombinationVerdict{
				Spec:  override.Inherit(cands[0].Spec),
				Level: proto.CombinationBlocked,
				Reasons: []proto.CombinationReason{{
					Code:      proto.ReasonMachineUnknown,
					Dimension: "machine",
					Text:      i18n.T(lang, "assistant-execution.err_pool_no_ready_machine", i18n.Args{"pool": p.ID.String()}),
				}},
			}
		}
		return out, active, nil
	}

	// Deterministic ranking:
	// 1. Online before offline
	// 2. Healthy quota headroom (unknown or H > 0) before known exhausted (H <= 0)
	// 3. Sticky machine hit (when online & healthy headroom)
	// 4. Verdict quality (allowed before notice, native before bridged)
	// 5. Declared candidate order
	// 6. Known headroom before unknown, and higher known H first
	// 7. Machine ID (stable deterministic tie-break)
	slices.SortStableFunc(viable, func(a, b option) int {
		aExhausted := a.headroom.known && a.headroom.h <= 0
		bExhausted := b.headroom.known && b.headroom.h <= 0
		if a.online != b.online {
			if a.online {
				return -1
			}
			return 1
		}
		if aExhausted != bExhausted {
			if !aExhausted {
				return -1
			}
			return 1
		}
		if a.stickyHit != b.stickyHit {
			if a.stickyHit {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(a.verdict.rank(), b.verdict.rank()); c != 0 {
			return c
		}
		if c := cmp.Compare(a.candIdx, b.candIdx); c != 0 {
			return c
		}
		if a.headroom.known != b.headroom.known {
			if a.headroom.known {
				return -1
			}
			return 1
		}
		if a.headroom.known {
			if c := cmp.Compare(b.headroom.h, a.headroom.h); c != 0 {
				return c
			}
		}
		return cmp.Compare(a.machine, b.machine)
	})

	best := viable[0]
	out.Machine = best.machine
	if dir := strings.TrimSpace(req.MachineDirs[best.machine]); dir != "" {
		out.ResolvedCwd = dir
	}
	out.StickyHit = best.stickyHit
	out.Candidate = best.candIdx
	out.Spec = best.verdict.resolvedSpec()
	out.Launcher = best.verdict.launcher
	out.Speed = best.cand.Speed
	out.PermissionMode = best.cand.PermissionMode
	out.Verdict = best.verdict.wire(lang)

	switch {
	case best.stickyHit:
		out.Reason = poolReasonSticky
	case sticky != "" && !best.stickyHit:
		out.Reason = poolReasonFailover
	case best.candIdx > 0:
		out.Reason = poolReasonHeadroom
	default:
		out.Reason = poolReasonFirst
	}
	return out, active, nil
}

// ResolveTask resolves a task's pool reference into machine and launch defaults.
func (s *Service) ResolveTask(ctx context.Context, pool, project, cwd, machine, stickyMachine, model, effort string) (
	resolvedMachine, resolvedCwd, launcher, resolvedModel, resolvedEffort, speed, permissionMode string, err error,
) {
	poolID := strings.TrimSpace(pool)
	if poolID == "" {
		return "", "", "", "", "", "", "", nil
	}
	req := proto.ExecutionPoolResolveRequest{
		Pool:    poolID,
		Project: cmp.Or(strings.TrimSpace(project), strings.TrimSpace(cwd)),
		SpecOverride: proto.ExecutionSpec{
			Model:  strings.TrimSpace(model),
			Effort: strings.TrimSpace(effort),
		},
	}
	explicit := ""
	if m := strings.TrimSpace(machine); m != "" && m != "auto" {
		// A computer the task names is where it runs, as POST /api/v1/sessions holds machine_id: the pool chooses
		// what runs there, and refuses a computer that is not one of its own.
		explicit = m
		if named, ok := s.h.MachineIDByName(ctx, m); ok {
			explicit = named
		}
		req.StickyMachine, req.AllowedMachines = explicit, []string{explicit}
	} else if st := strings.TrimSpace(stickyMachine); st != "" {
		req.StickyMachine = st
	}
	res, err := s.resolveExecutionPool(ctx, req, i18n.Lang("en"))
	if err != nil {
		return "", "", "", "", "", "", "", fmt.Errorf("pool %q: %w", poolID, poolErr(err))
	}
	if res.Kind != proto.ExecutionPoolNode {
		return "", "", "", "", "", "", "", fmt.Errorf("pool %q: %w", poolID, i18n.Err("assistant-execution.err_pool_not_node", i18n.Args{"pool": poolID}))
	}
	if res.Verdict.Level == proto.CombinationBlocked || res.Machine == "" {
		msg := i18n.T(i18n.Lang("en"), "assistant-execution.err_pool_no_ready_machine", i18n.Args{"pool": poolID})
		if len(res.Verdict.Reasons) > 0 && res.Verdict.Reasons[0].Text != "" {
			msg = res.Verdict.Reasons[0].Text
		}
		return "", "", "", "", "", "", "", fmt.Errorf("pool %q: %s", poolID, msg)
	}
	if explicit != "" && res.Machine != explicit {
		return "", "", "", "", "", "", "", fmt.Errorf("pool %q: %s", poolID, i18n.T(i18n.Lang("en"), "assistant-execution.err_pool_no_ready_machine", i18n.Args{"pool": poolID}))
	}
	resolvedModel = cmp.Or(res.Verdict.WireModel, res.Spec.Model)
	if res.Verdict.WireModel != "" && res.Verdict.WireModel != res.Spec.Model {
		resolvedEffort = res.Verdict.WireEffort
	} else {
		resolvedEffort = cmp.Or(res.Verdict.WireEffort, res.Spec.Effort)
	}
	return res.Machine, res.ResolvedCwd, res.Launcher, resolvedModel, resolvedEffort, res.Speed, res.PermissionMode, nil
}
