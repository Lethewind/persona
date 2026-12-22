package main

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// The dispatcher runs the queue. Every round it takes the ready tasks the scheduler admits, and moves each
// running attempt one step along:
//
//	preparing  the computer's program checks the repository out into a worktree (ats.prepare)
//	working    a Persona agent session works in the worktree; the task is needs_input while the session waits
//	           for the user (a question, an approval) or ended its turn saying it is blocked
//	accepting  the computer's program runs the acceptance command (ats.accept); its exit code is the verdict
//
// and then records the outcome, removes the worktree and writes the outcome to the task's to-do. The queue
// records each running attempt (Task.Exec), so a restart picks it up where it was.

const (
	dispatchInterval        = 15 * time.Second
	refreshInterval         = 60 * time.Second
	stablePolls             = 2
	pruneMaxAge             = 30 * 24 * time.Hour
	pruneKeep               = 500
	lostSessionAfter        = 2 * time.Minute
	blockedMarker           = "ATS_BLOCKED:"
	blockedWaitingPrefix    = "Agent 说它卡住了："
	hostHookFailureClass    = "host_hook_failure"
	waitingInSession        = "Agent 在会话里等你回答或批准"
	nodeCallTimeout         = 25 * time.Second
	maxReadonlyPlanDeclines = 3
	maxTickAdvanceWorkers   = 8
	launcherProbeTimeout    = 5 * time.Second
	launcherProbeTTL        = 30 * time.Second
	breakerCooldown         = 3 * time.Minute
	startingTimeout         = 5 * time.Minute
	gatewayStartupWindow    = 30 * time.Second
	autoContinueGrace       = 45 * time.Second
	maxAutoContinues        = 2
	autoContinuePrompt      = "The response stream dropped mid-response. Continue in this session, keeping the work you already verified. Finish the remaining reasoning and actions, then provide the complete final answer."
)

type launcherProbeState struct {
	reachable   bool
	until       time.Time
	err         string
	models      map[string]struct{}
	modelsKnown bool
}

func (s launcherProbeState) supportsModel(model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "" || !s.modelsKnown {
		return true
	}
	_, ok := s.models[model]
	return ok
}

type dispatcher struct {
	q      *Queue
	api    hubAPI
	nodes  nodeCaller
	writer *DecisionWriter
	cfg    func() ExtConfig
	now    func() time.Time
	// refresh reads what the hub knows that the scheduler needs (quota); called once a minute.
	refresh func(ctx context.Context)
	// changed tells the apps the queue page's data changed.
	changed func()

	offlineFailoverAfter time.Duration

	mu           sync.Mutex
	accepted     map[string]acceptResult // acceptance results the node program reported, by attempt key
	planDeclines map[string]int          // count of ExitPlanMode auto-declines per attempt key
	lastRefresh  time.Time
	wake         chan struct{}

	probeMu            sync.Mutex
	probeCache         map[string]launcherProbeState
	modelUnavailable   map[string]time.Time
	authUnavailable    map[string]time.Time
	runtimeUnavailable map[string]time.Time
}

func newDispatcher(q *Queue, api hubAPI, nodes nodeCaller, writer *DecisionWriter, cfg func() ExtConfig, now func() time.Time) *dispatcher {
	return &dispatcher{q: q, api: api, nodes: nodes, writer: writer, cfg: cfg, now: now,
		accepted: map[string]acceptResult{}, planDeclines: map[string]int{}, wake: make(chan struct{}, 1),
		probeCache: map[string]launcherProbeState{}, modelUnavailable: map[string]time.Time{},
		authUnavailable: map[string]time.Time{}, runtimeUnavailable: map[string]time.Time{}}
}

// run is the background loop; it ends with ctx.
func (d *dispatcher) run(ctx context.Context) {
	t := time.NewTicker(dispatchInterval)
	defer t.Stop()
	for {
		d.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-d.wake:
		}
	}
}

// poke asks for a round now (a task was queued, an acceptance command finished).
func (d *dispatcher) poke() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// onAccepted takes an acceptance result the node program sent.
func (d *dispatcher) onAccepted(res acceptResult) {
	key, err := attemptKey(res.TaskID, res.Attempt)
	if err != nil {
		return
	}
	res.Done = true
	d.mu.Lock()
	t, err := d.q.GetTask(res.TaskID)
	if err != nil || !isActiveState(t.State) || t.AttemptNo != res.Attempt {
		d.mu.Unlock()
		return
	}
	d.accepted[key] = res
	d.mu.Unlock()
	d.poke()
}

func (d *dispatcher) tick(ctx context.Context) {
	now := d.now()
	_ = d.q.RenewLeases(now)
	refreshSlots := sync.OnceValue(func() bool { return d.refreshMachines(ctx) })

	d.mu.Lock()
	slow := now.Sub(d.lastRefresh) >= refreshInterval
	if slow {
		d.lastRefresh = now
	}
	d.mu.Unlock()
	if slow {
		refreshSlots()
		if d.refresh != nil {
			d.refresh(ctx)
		}
		_, _ = d.q.Prune(now, pruneMaxAge, pruneKeep)
	}

	d.retryPendingTodoDetaches(ctx)
	moved := d.advanceBatch(ctx, d.q.ActiveTasks(), refreshSlots)
	leased, _, _, err := d.q.dispatchNext(8, d.now(), d.taskLauncherReady(d.cfg()))
	if err == nil && d.advanceBatch(ctx, leased, refreshSlots) {
		moved = true
	}
	if d.writer != nil && d.writer.HasTodosWriteScope() {
		wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, _ = d.writer.SyncQueueOutcomes(wctx, d.q)
		cancel()
	}
	if moved && d.changed != nil {
		d.changed()
	}
}

func pruneCooldownMap(cooldowns map[string]time.Time, now time.Time) {
	for key, until := range cooldowns {
		if !now.Before(until) {
			delete(cooldowns, key)
		}
	}
}

// refreshMachines sets the scheduler's slots from the hub's list of computers: the ones the extension's program
// is switched on for, each with the configured number of tasks at a time.
func (d *dispatcher) refreshMachines(ctx context.Context) bool {
	now := d.now()
	d.probeMu.Lock()
	for key, st := range d.probeCache {
		if !now.Before(st.until) {
			delete(d.probeCache, key)
		}
	}
	pruneCooldownMap(d.modelUnavailable, now)
	pruneCooldownMap(d.authUnavailable, now)
	pruneCooldownMap(d.runtimeUnavailable, now)
	d.probeMu.Unlock()

	cfg := d.cfg()
	cctx, cancelList := context.WithTimeout(ctx, 10*time.Second)
	machines, err := d.api.Machines(cctx)
	cancelList()
	if err != nil {
		return false // keep the last known slots: a hub that is briefly unreachable must not look like no computers
	}
	on := map[string]bool{}
	for _, id := range cfg.Machines {
		on[id] = true
	}
	var slots []MachineSlot
	for _, m := range machines {
		if !on[m.ID] {
			continue
		}
		slots = append(slots, MachineSlot{Name: m.ID, Title: m.Name, Online: m.Online, MaxSlots: cfg.parallel()})
	}
	pctx, cancelProbes := context.WithTimeout(ctx, 10*time.Second)
	defer cancelProbes()
	var probes sync.WaitGroup
	for i, slot := range slots {
		if !slot.Online {
			continue
		}
		candidates := cfg.launchersFor(slot.Name, slot.Title)
		if len(candidates) == 0 {
			continue
		}
		probes.Go(func() {
			reachable := false
			for _, launcher := range candidates {
				if pctx.Err() != nil {
					break
				}
				if d.launcherProbe(pctx, slot.Name, launcher, true).reachable {
					reachable = true
				}
			}
			slots[i].Degraded = !reachable
		})
	}
	probes.Wait()
	return d.q.SetMachines(slots) == nil
}

func (d *dispatcher) advanceBatch(ctx context.Context, tasks []*Task, refreshSlots func() bool) bool {
	if len(tasks) == 0 {
		return false
	}
	if len(tasks) == 1 {
		return d.advance(ctx, tasks[0], refreshSlots)
	}
	var (
		wg    sync.WaitGroup
		moved atomic.Bool
		sem   = make(chan struct{}, maxTickAdvanceWorkers)
	)
	for _, t := range tasks {
		wg.Add(1)
		sem <- struct{}{}
		go func(task *Task) {
			defer wg.Done()
			defer func() { <-sem }()
			if d.advance(ctx, task, refreshSlots) {
				moved.Store(true)
			}
		}(t)
	}
	wg.Wait()
	return moved.Load()
}

// advance moves one running attempt a step along; it reports whether the task changed.
func (d *dispatcher) advance(ctx context.Context, t *Task, refreshSlots func() bool) bool {
	if len(t.Attempts) == 0 {
		return false
	}
	att := t.Attempts[len(t.Attempts)-1]
	e := t.Exec
	if e == nil || e.Phase == "" {
		var err error
		t, err = d.q.UpdateExec(t.ID, t.FenceToken, d.now(), func(e *Execution) {
			e.MachineID, e.Phase = att.Machine, PhasePreparing
		})
		if err != nil {
			return false
		}
		e = t.Exec
	}
	switch e.Phase {
	case PhasePreparing:
		if waiting, changed := d.waitIfOffline(ctx, t, att, false, d.cfg().taskTimeout(), refreshSlots); waiting {
			return changed
		}
		return d.prepare(ctx, t, att)
	case PhaseWorking:
		return d.watch(ctx, t, att, refreshSlots)
	case PhaseAccepting:
		return d.collect(ctx, t, att, refreshSlots)
	}
	return false
}

func (d *dispatcher) waitIfOffline(ctx context.Context, t *Task, att Attempt, sessionOffline bool, timeout time.Duration, refreshSlots func() bool) (waiting, changed bool) {
	e := t.Exec
	if !sessionOffline && !d.q.machineOffline(e.MachineID) {
		return false, false
	}
	now := d.now()
	if now.Sub(e.PhaseSince) >= timeout {
		if e.Phase == PhaseWorking {
			d.timeoutAttempt(ctx, t, att, timeout)
		} else {
			d.finish(ctx, t, att, outcome{state: StateFailed, errClass: "timeout", message: "等待离线电脑恢复超时"})
		}
		return true, true
	}
	if e.OfflineSince == nil {
		_, err := d.q.UpdateExec(t.ID, t.FenceToken, now, func(e *Execution) {
			e.OfflineSince = &now
			e.SeenUpdate, e.Stable = "", 0
		})
		return true, err == nil
	}
	grace := d.offlineFailoverAfter
	if grace <= 0 {
		grace = d.cfg().offlineFailover()
	}
	if now.Sub(*e.OfflineSince) < grace || !refreshSlots() {
		return true, false
	}
	if !sessionOffline && !d.q.machineOffline(e.MachineID) {
		return false, false
	}
	if !d.hasAlternateOnlineMachine(ctx, t, e.MachineID) {
		return true, false
	}
	if e.Phase == PhaseWorking && e.SessionID != "" {
		d.interruptSession(ctx, e)
	}
	d.finish(ctx, t, att, outcome{state: StateFailed, errClass: "machine_offline", message: "电脑或 Agent 会话持续离线，转到其他可用电脑重试"})
	return true, true
}

func (d *dispatcher) hasAlternateOnlineMachine(ctx context.Context, t *Task, current string) bool {
	cfg := d.cfg()
	ready := false
	// 把空闲候选的启动器探测结果先写入缓存，供本轮调度筛选。
	for _, slot := range d.q.offlineRetryAlternates(t, current, d.now()) {
		if d.offlineRetryLauncherReady(ctx, cfg, t, slot.Name) {
			ready = true
		}
	}
	return ready && ctx.Err() == nil
}

func (d *dispatcher) offlineRetryLauncherReady(ctx context.Context, cfg ExtConfig, t *Task, machineID string) bool {
	if len(cfg.Machines) > 0 && !slices.Contains(cfg.Machines, machineID) {
		return false
	}
	agentType := effectiveAgentType(t.AgentType)
	model := effectiveTaskModel(cfg, t, t.ModelTier, agentType)
	_, errClass, _ := d.resolveTaskLauncher(ctx, cfg, t, machineID, agentType, model)
	return errClass == ""
}

func (d *dispatcher) nodeCall(ctx context.Context, machine, method string, params, out any) error {
	cctx, cancel := context.WithTimeout(ctx, nodeCallTimeout)
	defer cancel()
	return d.nodes.Call(cctx, machine, method, params, out)
}

func (d *dispatcher) resolveHealthyLauncher(ctx context.Context, machineID string, candidates []string, allowProbe bool) (chosen string, allUnreachable bool, detail string) {
	chosen, errClass, detail := d.resolveHealthyLauncherForModel(ctx, machineID, candidates, "", allowProbe)
	return chosen, errClass != "", detail
}

func (d *dispatcher) resolveHealthyLauncherForModel(ctx context.Context, machineID string, candidates []string, model string, allowProbe bool) (chosen, errClass, detail string) {
	if len(candidates) == 0 {
		return "", "", ""
	}
	now := d.now()
	var failures []string
	var modelMiss, authMiss bool
	for _, launcher := range candidates {
		d.probeMu.Lock()
		authCooling := now.Before(d.authUnavailable[scopeCooldownKey(machineID, launcher)])
		modelCooling := now.Before(d.modelUnavailable[modelCooldownKey(machineID, launcher, model)])
		d.probeMu.Unlock()
		if authCooling {
			authMiss = true
			failures = append(failures, launcher+": auth cooling")
			continue
		}
		if modelCooling {
			modelMiss = true
			failures = append(failures, launcher+": model "+model+" cooling")
			continue
		}
		if launcher == "" {
			return "", "", ""
		}
		st := d.launcherProbe(ctx, machineID, launcher, allowProbe)
		if !st.reachable {
			failures = append(failures, launcher+": "+st.err)
			continue
		}
		if !st.supportsModel(model) {
			modelMiss = true
			failures = append(failures, launcher+": model "+model+" not supported")
			continue
		}
		return launcher, "", ""
	}
	switch {
	case modelMiss:
		errClass = "model_unavailable"
	case authMiss:
		errClass = "machine_auth_error"
	default:
		errClass = "gateway_unreachable"
	}
	return "", errClass, strings.Join(failures, "；")
}

func isProbeTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "deadline exceeded") || strings.Contains(lower, "timed out") || strings.Contains(lower, "i/o timeout")
}

func (d *dispatcher) launcherProbe(ctx context.Context, machineID, launcher string, allowProbe bool) launcherProbeState {
	key := machineID + "\x00" + launcher
	d.probeMu.Lock()
	st := d.probeCache[key]
	d.probeMu.Unlock()
	if d.now().Before(st.until) {
		return st
	}
	if !allowProbe || ctx.Err() != nil {
		return launcherProbeState{reachable: true}
	}
	pctx, cancel := context.WithTimeout(ctx, launcherProbeTimeout)
	var res probeLauncherResult
	err := d.nodeCall(pctx, machineID, "ats.probe_launcher", probeLauncherParams{Launcher: launcher}, &res)
	cancel()

	now := d.now()
	d.probeMu.Lock()
	defer d.probeMu.Unlock()
	// 探测期间若已发生会话网关错误，仍须等待熔断期结束。
	if current := d.probeCache[key]; !current.reachable && now.Before(current.until) {
		return current
	}
	if err != nil {
		if isProbeTimeoutErr(err) {
			st = launcherProbeState{until: now.Add(launcherProbeTTL), err: "probe timeout: " + firstLinePreview(err.Error(), 200)}
			d.probeCache[key] = st
			return st
		}
		// Older nodes may lack the probe method. Leave other RPC errors to prepare.
		return launcherProbeState{reachable: true}
	}
	if res.Reachable && res.Skipped {
		return launcherProbeState{reachable: true}
	}
	st = launcherProbeState{reachable: res.Reachable, until: now.Add(launcherProbeTTL), modelsKnown: res.ModelsKnown}
	if res.ModelsKnown {
		st.models = make(map[string]struct{}, len(res.Models))
		for _, model := range res.Models {
			if model = strings.ToLower(strings.TrimSpace(model)); model != "" {
				st.models[model] = struct{}{}
			}
		}
	}
	if !res.Reachable {
		st.until = now.Add(breakerCooldown)
		st.err = strings.TrimSpace(res.Endpoint + " " + res.Error)
	}
	d.probeCache[key] = st
	return st
}

func (d *dispatcher) invalidateProbe(machineID, launcher, detail string) {
	if launcher == "" {
		return
	}
	st := launcherProbeState{until: d.now().Add(breakerCooldown), err: detail}
	d.probeMu.Lock()
	d.probeCache[machineID+"\x00"+launcher] = st
	d.probeMu.Unlock()
}

func (d *dispatcher) machineKeys(machineID string) []string {
	if d.q != nil {
		for _, m := range d.q.Machines() {
			if strings.EqualFold(m.Name, machineID) {
				return []string{m.Name, m.Title}
			}
		}
	}
	return []string{machineID}
}

func taskCandidates(cfg ExtConfig, t *Task, agentType string, machineKeys ...string) []string {
	if candidates := launchersForSpec(t.Launcher, machineKeys...); len(candidates) > 0 {
		return candidates
	}
	if agentType == AgentClaude {
		if candidates := cfg.launchersFor(machineKeys...); len(candidates) > 0 {
			return candidates
		}
		return []string{""}
	}
	// Pass the engine as the launcher so the hub picks its native launcher.
	return []string{agentType}
}

func effectiveTaskModel(cfg ExtConfig, t *Task, tier, agentType string) string {
	if model := strings.TrimSpace(t.Model); model != "" {
		return model
	}
	if agentType == AgentClaude {
		return cfg.model(cmpOr(tier, t.ModelTier))
	}
	return ""
}

func scopeCooldownKey(machineID, scope string) string {
	return machineID + "\x00" + scope
}

func modelCooldownKey(machineID, launcher, model string) string {
	return scopeCooldownKey(machineID, launcher) + "\x00" + strings.ToLower(strings.TrimSpace(model))
}

func (d *dispatcher) markModelUnavailable(machineID, launcher, model string, ttl time.Duration) {
	until := d.now().Add(ttl)
	d.probeMu.Lock()
	key := modelCooldownKey(machineID, launcher, model)
	if until.After(d.modelUnavailable[key]) {
		d.modelUnavailable[key] = until
	}
	d.probeMu.Unlock()
}

func (d *dispatcher) markAuthUnavailable(machineID, launcher string) {
	d.probeMu.Lock()
	d.authUnavailable[scopeCooldownKey(machineID, launcher)] = d.now().Add(breakerCooldown)
	d.probeMu.Unlock()
}

func (d *dispatcher) markRuntimeUnavailable(machineID, agentType string) {
	d.probeMu.Lock()
	d.runtimeUnavailable[scopeCooldownKey(machineID, agentType)] = d.now().Add(breakerCooldown)
	d.probeMu.Unlock()
}

// 调用方须持有 probeMu。
func (d *dispatcher) candidateReadyLocked(machineID, launcher, model string, now time.Time) bool {
	key := scopeCooldownKey(machineID, launcher)
	if now.Before(d.authUnavailable[key]) || now.Before(d.modelUnavailable[modelCooldownKey(machineID, launcher, model)]) {
		return false
	}
	st := d.probeCache[key]
	return !now.Before(st.until) || (st.reachable && st.supportsModel(model))
}

// 调度持有队列锁，回调只读取探测和冷却状态。
func (d *dispatcher) taskLauncherReady(cfg ExtConfig) func(*Task, MachineSlot, string) bool {
	return func(t *Task, slot MachineSlot, tier string) bool {
		agentType := effectiveAgentType(t.AgentType)
		candidates := taskCandidates(cfg, t, agentType, slot.Name, slot.Title)
		model := effectiveTaskModel(cfg, t, tier, agentType)
		now := d.now()
		d.probeMu.Lock()
		defer d.probeMu.Unlock()
		if now.Before(d.runtimeUnavailable[scopeCooldownKey(slot.Name, agentType)]) {
			return false
		}
		for _, launcher := range candidates {
			if d.candidateReadyLocked(slot.Name, launcher, model, now) {
				return true
			}
		}
		return false
	}
}

func (d *dispatcher) resolveTaskLauncher(ctx context.Context, cfg ExtConfig, t *Task, machineID, agentType, model string) (string, string, string) {
	d.probeMu.Lock()
	runtimeCooling := d.now().Before(d.runtimeUnavailable[scopeCooldownKey(machineID, agentType)])
	d.probeMu.Unlock()
	if runtimeCooling {
		return "", "machine_runtime_error", agentType + " runtime cooling on " + machineID
	}
	candidates := taskCandidates(cfg, t, agentType, d.machineKeys(machineID)...)
	allowProbe := agentType != "agy" && (agentType == AgentClaude || strings.TrimSpace(t.Launcher) != "")
	return d.resolveHealthyLauncherForModel(ctx, machineID, candidates, model, allowProbe)
}

func (d *dispatcher) hasAlternateRoute(t *Task, failedMachine, failedLauncher, agentType, model string) bool {
	cfg, now := d.cfg(), d.now()
	d.q.mu.RLock()
	machines := d.q.machinesLocked()
	hookCooling := d.q.coolingHookHostsLocked(now)
	d.q.mu.RUnlock()

	d.probeMu.Lock()
	defer d.probeMu.Unlock()
	for _, m := range machines {
		if !m.Online || m.MaxSlots <= 0 || !m.matches(strings.TrimSpace(t.Machine)) ||
			(len(cfg.Machines) > 0 && !slices.Contains(cfg.Machines, m.Name)) ||
			hookCooling[hookHost{m.Name, agentType}] || machineExcludedByRepoError(t, m.Name) ||
			now.Before(d.runtimeUnavailable[scopeCooldownKey(m.Name, agentType)]) {
			continue
		}
		if m.Name == failedMachine && failedLauncher == "" {
			continue
		}
		for _, launcher := range taskCandidates(cfg, t, agentType, m.Name, m.Title) {
			if m.Name == failedMachine && launcher == failedLauncher {
				continue
			}
			if d.candidateReadyLocked(m.Name, launcher, model, now) {
				return true
			}
		}
	}
	return false
}

func isMachineRepoError(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "repo_not_allowed") ||
		strings.Contains(lower, "ref_not_found") ||
		strings.Contains(lower, "repo_missing") ||
		strings.Contains(lower, "not a git repository") ||
		strings.Contains(lower, "no such file or directory") ||
		strings.Contains(lower, "repo:")
}

func (d *dispatcher) hasUntriedRepoAlternate(t *Task, failedMachine string, cfg ExtConfig) bool {
	for _, m := range d.q.Machines() {
		if m.isHealthyAlternate(t.Machine, failedMachine, false) &&
			(len(cfg.Machines) == 0 || slices.Contains(cfg.Machines, m.Name)) &&
			!machineExcludedByRepoError(t, m.Name) {
			return true
		}
	}
	return false
}

// prepare checks the worktree out and starts the agent session in it.
func (d *dispatcher) prepare(ctx context.Context, t *Task, att Attempt) bool {
	e := t.Exec
	cfg := d.cfg()
	agentType := effectiveAgentType(att.Harness, t.AgentType)
	model := effectiveTaskModel(cfg, t, att.ModelTier, agentType)
	launcher, errClass, detail := d.resolveTaskLauncher(ctx, cfg, t, e.MachineID, agentType, model)
	if errClass != "" {
		hasAlt := d.hasAlternateRoute(t, e.MachineID, "", agentType, model)
		msg := "所有候选启动器网关不可达：" + detail
		switch errClass {
		case "model_unavailable":
			msg = "当前电脑的候选启动器不支持所选模型：" + detail
			if !hasAlt {
				errClass = "config_error"
			}
		case "machine_auth_error":
			msg = "当前电脑的 Agent 登录失效：" + detail
			if !hasAlt {
				errClass = "auth_expired"
			}
		case "machine_runtime_error":
			msg = "当前电脑的 Agent 运行环境不可用：" + detail
			if !hasAlt {
				errClass = "config_error"
			}
		}
		d.finish(ctx, t, att, outcome{state: StateFailed, errClass: errClass, message: msg, hasAlternateRoute: hasAlt})
		return true
	}
	readonly := t.PermissionProfile != PermissionDefault
	prev := lastFailedReport(t)
	// A writable retry goes on from what the earlier attempt committed, when that commit is on this computer.
	resume := ""
	if !readonly && prev != nil {
		resume = resumeCommit(t, e.MachineID)
	}
	var ws prepareResult
	call := func(ref string) error {
		ws = prepareResult{}
		return d.nodeCall(ctx, e.MachineID, "ats.prepare", prepareParams{
			TaskID: t.ID, Attempt: att.AttemptNo, Repo: t.Workspace.Repo, Ref: ref, Readonly: readonly,
		}, &ws)
	}
	var err error
	if resume != "" {
		if err = call(resume); err != nil && strings.Contains(err.Error(), "ref_not_found") {
			resume = "" // the earlier attempt's branch was deleted since: start from the base again
			err = call(t.Workspace.BaseSHA)
		}
	} else {
		err = call(t.Workspace.BaseSHA)
	}
	if err != nil {
		msg := err.Error()
		errClass := "infra_error"
		if !strings.Contains(msg, "fetch_failed:") && isMachineRepoError(msg) {
			errClass = "rejected"
			if strings.TrimSpace(t.Machine) == "" && d.hasUntriedRepoAlternate(t, e.MachineID, cfg) {
				errClass = "machine_repo_error"
			}
		}
		d.finish(ctx, t, att, outcome{state: StateFailed, errClass: errClass, message: "准备工作目录失败：" + msg})
		return true
	}
	updated, err := d.q.UpdateExec(t.ID, t.FenceToken, d.now(), func(e *Execution) {
		e.Worktree, e.Branch, e.BaseSHA = ws.Path, ws.Branch, ws.BaseSHA
		e.OfflineSince = nil
	})
	if err != nil {
		// The attempt is no longer active (for example canceled during ats.prepare): release the worktree
		// and untouched branch without starting an agent session.
		t.Exec.Worktree, t.Exec.Branch, t.Exec.BaseSHA = ws.Path, ws.Branch, ws.BaseSHA
		d.cleanup(context.WithoutCancel(ctx), t, att.AttemptNo, true)
		return false
	}
	t = updated
	e = t.Exec

	mode := cfg.readonlyMode()
	if !readonly {
		mode = cfg.writeMode()
	}
	cctx, cancel := context.WithTimeout(ctx, sessionStartTimeout(agentType))
	sid, err := d.api.CreateSession(cctx, sessionRequest{
		MachineID: e.MachineID, Cwd: ws.Path, AgentType: agentType, Launcher: launcher, Prompt: buildPrompt(t, ws, readonly, prev, resume != ""),
		PermissionMode: mode, Model: model, TabName: "ATS · " + firstLinePreview(t.Title, 40), Async: true,
	})
	cancel()
	if err != nil {
		e.Launcher, e.Model = launcher, model
		d.finishStartError(ctx, t, att, err.Error(), "启动 Agent 会话失败：")
		return true
	}
	if _, err := d.q.UpdateExec(t.ID, t.FenceToken, d.now(), func(e *Execution) {
		e.Phase, e.Worktree, e.Branch, e.BaseSHA, e.SessionID = PhaseWorking, ws.Path, ws.Branch, ws.BaseSHA, sid
		e.Launcher, e.Model = launcher, model
	}); err != nil {
		// The attempt is no longer active (for example canceled while CreateSession was in flight):
		// interrupt the live session and release the worktree and branch instead of leaking them.
		t.Exec.Worktree, t.Exec.Branch, t.Exec.BaseSHA, t.Exec.SessionID = ws.Path, ws.Branch, ws.BaseSHA, sid
		d.cleanup(context.WithoutCancel(ctx), t, att.AttemptNo, true)
		return false
	}
	if todo := t.TodoID(); todo != "" {
		actx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := d.api.AttachTodo(actx, todo, e.MachineID, sid)
		cancel()
		if err != nil {
			warning := firstLinePreview(err.Error(), 500)
			slog.Warn("ATS could not attach session to to-do", "task_id", t.ID, "attempt", att.AttemptNo,
				"todo_id", todo, "machine_id", e.MachineID, "session_id", sid, "error", warning)
			if _, err := d.q.UpdateExec(t.ID, t.FenceToken, d.now(), func(e *Execution) {
				e.TodoAttachError = warning
			}); err != nil {
				slog.Warn("ATS could not save to-do attachment error", "task_id", t.ID, "attempt", att.AttemptNo, "error", err)
			}
		} else if cur, err := d.q.GetTask(t.ID); err == nil && (cur.FenceToken != t.FenceToken || !isActiveState(cur.State)) {
			// A cancel can finish before the hub applies the attachment.
			if !d.detachTodoSession(ctx, t.ID, att.AttemptNo, todo, e.MachineID, sid) {
				_ = d.q.SetAttemptTodoDetachPending(t.ID, att.AttemptNo, true)
			}
		}
	}
	return true
}

// lastFailedReport is the report of the task's latest attempt when that attempt failed: what a new attempt is
// told about.
func lastFailedReport(t *Task) *EvidenceReport {
	if len(t.Reports) == 0 {
		return nil
	}
	rep := t.Reports[len(t.Reports)-1]
	if strings.EqualFold(strings.TrimSpace(rep.Outcome), StateSucceeded) {
		return nil
	}
	return &rep
}

// resumeCommit is the commit the task's earlier attempts left on machine: the latest report that has one, of an
// attempt that ran there (a commit made on another computer is not in this one's repository).
func resumeCommit(t *Task, machine string) string {
	for i := len(t.Reports) - 1; i >= 0; i-- {
		rep := t.Reports[i]
		sha := ""
		for _, a := range rep.Artifacts {
			if a.Kind == "commit" && strings.TrimSpace(a.Path) != "" {
				sha = strings.TrimSpace(a.Path)
			}
		}
		if sha == "" {
			continue
		}
		for _, att := range t.Attempts {
			if att.AttemptNo == rep.AttemptNo && att.Machine == machine {
				return sha
			}
		}
		return ""
	}
	return ""
}

// errorClassInWords says an error class to the agent of the next attempt.
func errorClassInWords(class string) string {
	switch class {
	case "task_failed":
		return "the work did not pass (the acceptance command failed, or the agent's turn ended in an error)"
	case "incomplete":
		return "the agent reported the work is not done"
	case "empty_reply":
		return "the agent ended its turn without any reply text"
	case "readonly_dirty":
		return "the agent modified the worktree during a read-only task"
	case "timeout":
		return "it ran out of time"
	case "infra_error":
		return "the computer or the agent session failed, not necessarily the work"
	case "machine_repo_error":
		return "the repository or ref was unavailable on that computer"
	case hostHookFailureClass:
		return "a tool hook could not run in the agent runtime on that computer"
	case "machine_offline":
		return "the computer or the agent session went offline"
	case "rate_limited":
		return "the model service's rate or usage limit was reached"
	case "gateway_unreachable", "gateway_error":
		return "the inference gateway was unavailable"
	case "model_unavailable":
		return "the configured model was unavailable on that launcher"
	case "machine_auth_error":
		return "the agent's credentials on that launcher had expired"
	case "machine_runtime_error":
		return "the agent runtime was unavailable on that computer"
	case "stream_interrupted":
		return "the agent's response stream was interrupted"
	case "lost":
		return "the agent session disappeared"
	case "config_error":
		return "the configured model was not available"
	case "auth_expired":
		return "the agent was not signed in"
	case "":
		return "it failed"
	}
	return "it failed (" + class + ")"
}

const (
	// promptFailureRunes is how much of the earlier attempt's report a retry is told: its first line (how the
	// acceptance command ended) and the end of the output. The agent can run the command again for the rest.
	promptFailureRunes = 800
	summaryRunes       = 1200
)

// summaryMarker is the line the agent is asked to put before its closing summary.
const summaryMarker = "Summary:"

func agentSummary(reply string) string {
	closeout, hasProgress := closeoutSummary(reply)
	if hasProgress {
		return closeout
	}
	if explicit := explicitSummary(reply); explicit != "" {
		return explicit
	}
	if closeout != "" {
		return closeout
	}
	return headRunes(reply, summaryRunes)
}

func explicitSummary(reply string) string {
	if !strings.Contains(reply, summaryMarker) {
		return ""
	}
	var rest, tail string
	for line := range scanReplyLines(reply) {
		if line.skipped {
			continue
		}
		text := strings.TrimLeft(strings.TrimSpace(line.text), "#*_ ")
		if value, ok := strings.CutPrefix(text, summaryMarker); ok {
			rest, tail = strings.TrimLeft(value, "*_ "), reply[line.end:]
		}
	}
	if sum := strings.TrimSpace(rest + "\n" + tail); sum != "" {
		return headRunes(sum, summaryRunes)
	}
	return ""
}

const workReportHeading = "### Persona "

var markdownWorkReport = regexp.MustCompile(
	`\A` + workReportHeading + `(?:work report|工作报告|作業報告)\r?\n(?:\r?\n)?` +
		`- Status: (?:done|not_done|blocked)\r?\n` +
		`- Merged: (?:yes|no|n/a)\r?\n` +
		`- Deployed: (?:yes|no|n/a)\r?\n` +
		`((?:- (?:Did|Artifact|Delivery|Unblock|Verified|Missing|Waiting|Next): [^\r\n]+\r?\n)*)(?:\r?\n)?---[ \t]*\z`,
)

func closeoutSummary(reply string) (string, bool) {
	if !strings.Contains(reply, "<closeout") && !strings.Contains(reply, workReportHeading) {
		return "", false
	}
	var summary string
	var hasProgress bool
	var xml xmlCloseoutScanner
	reportStart := -1
	for line := range scanReplyLines(reply) {
		if line.skipped {
			reportStart = -1
			continue
		}
		switch {
		case strings.HasPrefix(line.text, workReportHeading):
			reportStart = line.start
		case reportStart >= 0 && strings.TrimRight(line.text, " \t") == "---":
			report := reply[reportStart : line.start+len(line.text)]
			if fields := markdownWorkReport.FindStringSubmatch(report); fields != nil {
				if s, prog := closeoutSummaryFields(fields[1]); s != "" {
					summary, hasProgress = s, prog
				}
			}
			reportStart = -1
		}
		if s, prog := xml.scanLine(line.text); s != "" {
			summary, hasProgress = s, prog
		}
	}
	return truncateRunes(summary, summaryRunes), hasProgress
}

var xmlCloseoutTags = regexp.MustCompile(`<closeout(?:[ \t]+[^<>\r\n]*)?>|</closeout>`)

type xmlCloseoutScanner struct {
	body strings.Builder
	open bool
}

func (s *xmlCloseoutScanner) scanLine(line string) (summary string, hasProgress bool) {
	if !s.open && !strings.Contains(line, "<closeout") {
		return "", false
	}
	tags := xmlCloseoutTags.FindAllStringIndex(line, -1)
	var code [][2]int
	if len(tags) > 0 {
		code = inlineCodeSpans(line)
	}
	start := 0
	for _, tag := range tags {
		for len(code) > 0 && code[0][1] <= tag[0] {
			code = code[1:]
		}
		if len(code) > 0 && code[0][0] < tag[1] {
			continue
		}
		token := line[tag[0]:tag[1]]
		switch {
		case token == "</closeout>":
			if s.open {
				s.body.WriteString(line[start:tag[0]])
				if sum, prog := closeoutSummaryFields(s.body.String()); sum != "" {
					summary, hasProgress = sum, prog
				}
				s.body.Reset()
				s.open = false
			}
		case strings.HasSuffix(token, "/>"):
			continue
		default:
			s.body.Reset()
			s.open = true
		}
		start = tag[1]
	}
	if s.open {
		s.body.WriteString(line[start:])
		s.body.WriteByte('\n')
	}
	return summary, hasProgress
}

var backtickRuns = regexp.MustCompile("`+")

func inlineCodeSpans(line string) [][2]int {
	runs := backtickRuns.FindAllStringIndex(line, -1)
	var spans [][2]int
	for i := 0; i < len(runs); i++ {
		start, end := runs[i][0], runs[i][1]
		backslashes := 0
		for pos := start; pos > 0 && line[pos-1] == '\\'; pos-- {
			backslashes++
		}
		if backslashes%2 != 0 {
			start++
		}
		if start == end {
			continue
		}
		for j := i + 1; j < len(runs); j++ {
			if runs[j][1]-runs[j][0] == end-start {
				spans = append(spans, [2]int{start, runs[j][1]})
				i = j
				break
			}
		}
	}
	return spans
}

type replyLine struct {
	start, end int
	text       string
	skipped    bool
}

func scanReplyLines(reply string) iter.Seq[replyLine] {
	return func(yield func(replyLine) bool) {
		var blocks replyBlocks
		offset := 0
		for raw := range strings.Lines(reply) {
			text := strings.TrimSuffix(strings.TrimSuffix(raw, "\n"), "\r")
			end := offset + len(raw)
			if !yield(replyLine{start: offset, end: end, text: text, skipped: blocks.skipLine(text)}) {
				return
			}
			offset = end
		}
	}
}

type replyBlock uint8

const (
	replyBlockBoundary replyBlock = iota
	replyParagraph
	replyIndentedCode
)

type replyBlocks struct {
	block                        replyBlock
	fence                        byte
	fenceLength, fenceQuoteDepth int
}

func (s *replyBlocks) skipLine(line string) bool {
	depth, indent, text := replyLinePrefix(line)
	var marker byte
	var length int
	if indent < 4 && text != "" && (text[0] == '`' || text[0] == '~') {
		marker = text[0]
		length = leadingByteCount(text, marker)
	}
	if s.fenceLength > 0 {
		if depth >= s.fenceQuoteDepth {
			if depth == s.fenceQuoteDepth && marker == s.fence && length >= s.fenceLength &&
				strings.Trim(text[length:], " \t") == "" {
				s.fenceLength = 0
			}
			return true
		}
		s.fenceLength = 0
	}
	if length >= 3 && (marker != '`' || !strings.ContainsRune(text[length:], '`')) {
		s.fence, s.fenceLength, s.fenceQuoteDepth = marker, length, depth
		s.block = replyBlockBoundary
		return true
	}
	switch {
	case depth > 0:
		s.block = replyBlockBoundary
		return true
	case text == "":
		if s.block != replyIndentedCode {
			s.block = replyBlockBoundary
		}
		return s.block == replyIndentedCode || indent >= 4
	case indent >= 4:
		if s.block != replyParagraph {
			s.block = replyIndentedCode
		}
		// Indented paragraph continuations also cannot supply a summary marker.
		return true
	case isATXHeadingOrThematicBreak(text):
		s.block = replyBlockBoundary
	default:
		s.block = replyParagraph
	}
	return false
}

func replyLinePrefix(line string) (quoteDepth, indent int, text string) {
	for {
		indent, text = leadingIndent(line)
		if indent >= 4 || !strings.HasPrefix(text, ">") {
			return quoteDepth, indent, text
		}
		quoteDepth++
		line = text[1:]
		if len(line) > 0 && (line[0] == ' ' || line[0] == '\t') {
			line = line[1:]
		}
	}
}

func leadingIndent(line string) (columns int, rest string) {
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ':
			columns++
		case '\t':
			columns += 4 - columns%4
		default:
			return columns, line[i:]
		}
	}
	return columns, ""
}

func leadingByteCount(text string, b byte) int {
	n := 0
	for n < len(text) && text[n] == b {
		n++
	}
	return n
}

func isATXHeadingOrThematicBreak(text string) bool {
	switch marker := text[0]; marker {
	case '#':
		n := leadingByteCount(text, marker)
		return n <= 6 && (n == len(text) || text[n] == ' ' || text[n] == '\t')
	case '-', '*', '_':
		n := 0
		for i := 0; i < len(text); i++ {
			switch text[i] {
			case marker:
				n++
			case ' ', '\t':
			default:
				return false
			}
		}
		return n >= 3
	}
	return false
}

func closeoutSummaryFields(body string) (string, bool) {
	var lines []string
	var hasProgress bool
	for line := range strings.Lines(body) {
		sep := strings.IndexAny(line, ":：")
		if sep < 0 {
			continue
		}
		_, width := utf8.DecodeRuneInString(line[sep:])
		value := strings.TrimSpace(line[sep+width:])
		switch strings.ToLower(value) {
		case "", "none", "n/a", "null", "-", "--", "无", "暂无":
			continue
		}
		key := strings.Trim(strings.TrimSpace(line[:sep]), "-* \t")
		switch strings.ToLower(key) {
		case "did":
			lines = append(lines, "已做："+value)
			hasProgress = true
		case "verified":
			lines = append(lines, "验证："+value)
			hasProgress = true
		case "missing":
			lines = append(lines, "缺少："+value)
		case "waiting":
			lines = append(lines, "等待："+value)
		}
	}
	return strings.Join(lines, "\n"), hasProgress
}

// headRunes is the beginning of s, at most max runes of it, line breaks kept.
func headRunes(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return string(r)
	}
	return strings.TrimSpace(string(r[:max])) + "…"
}

// tailRunes is the end of s, at most max runes of it, line breaks kept.
func tailRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return "…" + strings.TrimSpace(string(r[len(r)-max:]))
}

// buildPrompt is what the agent is told: the task, the rules of running unattended and, for a retry, how the
// earlier attempt ended (prev) and whether the worktree goes on from its commit (resumed).
func buildPrompt(t *Task, ws prepareResult, readonly bool, prev *EvidenceReport, resumed bool) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(t.Prompt))
	b.WriteString("\n\n---\n")
	fmt.Fprintf(&b, "You are running unattended as queued task %s, in a git worktree of its own checked out at commit %s.\n", t.ID, ws.BaseSHA)
	if readonly {
		b.WriteString("- This task is read-only: do not change, create or delete files, and do not run commands that do. Investigate and report.\n")
		b.WriteString("- This is an unattended read-only inspection task: do not write plan files or call ExitPlanMode; run read-only inspection commands directly and output your final report.\n")
	} else {
		fmt.Fprintf(&b, "- Work only inside this worktree. Commit your work on the current branch (%s) if you can; changes left uncommitted are committed to it for you when you finish. Do not push, and do not touch other branches or worktrees.\n", ws.Branch)
	}
	b.WriteString("- Nobody is watching: avoid commands that need approval when a file edit does the job.\n")
	if t.Acceptance != nil && strings.TrimSpace(t.Acceptance.Command) != "" {
		fmt.Fprintf(&b, "- When you finish, this command is run in the worktree and must exit 0 for the task to pass: %s\n", strings.TrimSpace(t.Acceptance.Command))
	}
	fmt.Fprintf(&b, "- If you cannot go on without the user, end your reply with one line: %s <what you need>\n", blockedMarker)
	fmt.Fprintf(&b, "- End your reply with a line \"%s\" followed by at most five lines: what you did, what you found, and anything left open. That part is what the user reads first.\n", summaryMarker)
	if prev != nil {
		attempt := prev.AttemptNo + 1
		if n := len(t.Attempts); n > 0 {
			attempt = t.Attempts[n-1].AttemptNo
		}
		fmt.Fprintf(&b, "\n---\nThis is attempt %d of this task. Attempt %d did not succeed: %s.\n", attempt, prev.AttemptNo, errorClassInWords(prev.ErrorClass))
		msg := outputEnd(prev.Message, promptFailureRunes)
		if msg != "" {
			fmt.Fprintf(&b, "How it ended (the end of the output):\n%s\n", indentBlock(msg))
		}
		// A turn that ended in an error reports the agent's reply as its message: not said twice.
		if sum := strings.TrimSpace(prev.Summary); sum != "" && !strings.HasSuffix(msg, sum) {
			fmt.Fprintf(&b, "What that attempt's agent said at its end:\n%s\n", indentBlock(sum))
		}
		switch {
		case resumed:
			fmt.Fprintf(&b, "Your worktree starts from that work (commit %s): look at what is there and continue from it; do not start over.\n", ws.BaseSHA)
		case readonly:
		default:
			b.WriteString("Your worktree starts again from the base commit: none of that attempt's changes are in it.\n")
		}
	}
	return b.String()
}

func indentBlock(s string) string {
	return "    " + strings.ReplaceAll(s, "\n", "\n    ")
}

type watchedSession struct {
	hubSession
	TurnErrorResetsAt string `json:"turn_error_resets_at"`
}

func (c *hubClient) sessionWithReset(ctx context.Context, machineID, sessionID string) (*watchedSession, error) {
	var out struct {
		Sessions []watchedSession `json:"sessions"`
	}
	q := url.Values{"machine_id": {machineID}, "session_id": {sessionID}}
	if err := c.do(ctx, http.MethodGet, "/api/v1/sessions?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	for i := range out.Sessions {
		if out.Sessions[i].SessionID == sessionID {
			return &out.Sessions[i], nil
		}
	}
	return nil, nil
}

func (d *dispatcher) readSession(ctx context.Context, machineID, sessionID string) (*watchedSession, error) {
	if api, ok := d.api.(interface {
		sessionWithReset(ctx context.Context, machineID, sessionID string) (*watchedSession, error)
	}); ok {
		return api.sessionWithReset(ctx, machineID, sessionID)
	}
	s, err := d.api.Session(ctx, machineID, sessionID)
	if err != nil || s == nil {
		return nil, err
	}
	return &watchedSession{hubSession: *s}, nil
}

// watch reads the session's state: waiting for the user, still working, or done with its turn.
func (d *dispatcher) watch(ctx context.Context, t *Task, att Attempt, refreshSlots func() bool) bool {
	e := t.Exec
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	s, err := d.readSession(cctx, e.MachineID, e.SessionID)
	cancel()
	now := d.now()
	elapsed := now.Sub(e.PhaseSince)
	timeout := d.cfg().taskTimeout()
	var state string
	var sessionOffline, sessionActive, working bool
	if s != nil {
		state = cmpOr(s.State, s.Status)
		working = state == "working" || s.BackgroundWorking
		sessionOffline = s.State == "offline" || s.Status == "offline" || state == "unknown"
		sessionActive = working || state == "unread" || state == "idle" || state == "needs_you"
	}
	if waiting, changed := d.waitIfOffline(ctx, t, att, sessionOffline, timeout, refreshSlots); waiting {
		return changed
	}
	if (err != nil || s == nil || (e.OfflineSince != nil && !sessionActive)) && elapsed >= timeout {
		d.timeoutAttempt(ctx, t, att, timeout)
		return true
	}
	if err != nil {
		return false // the hub is briefly unreachable: look again next round
	}
	if s == nil {
		if elapsed > lostSessionAfter && (e.OfflineSince == nil || now.Sub(*e.OfflineSince) > lostSessionAfter) {
			d.finish(ctx, t, att, outcome{state: StateFailed, errClass: "lost", message: "Agent 会话不见了（被关闭或电脑重装）"})
			return true
		}
		return false
	}
	clearedOffline := e.OfflineSince != nil && sessionActive
	if model := strings.TrimSpace(s.Model); clearedOffline || (model != "" && model != e.Model) {
		updated, err := d.q.UpdateExec(t.ID, t.FenceToken, now, func(e *Execution) {
			e.Model = cmpOr(model, e.Model)
			if clearedOffline {
				e.OfflineSince = nil
			}
		})
		if err != nil {
			return false
		}
		t = updated
		e = t.Exec
	}
	resumed := working && e.ContinuedAt != nil && s.UpdatedAt != e.ContinuedErrorAt
	// Hub 可能先报会话恢复，再清除上轮的错误文本。
	continuationWorking := resumed || (working && e.ContinueCount > 0 && e.ContinuedAt == nil)
	switch {
	case s.StartError != "":
		d.finishStartError(ctx, t, att, s.StartError, "Agent 会话没有启动：")
		return true
	case s.Starting:
		if elapsed >= startingTimeout {
			d.finish(ctx, t, att, outcome{state: StateFailed, errClass: "infra_error", message: "Agent 会话启动超时"})
			return true
		}
		return clearedOffline
	case s.TurnError != "" && !continuationWorking:
		if e.ContinuedAt != nil && now.Sub(*e.ContinuedAt) < autoContinueGrace && s.UpdatedAt == e.ContinuedErrorAt {
			if elapsed >= timeout {
				d.timeoutAttempt(ctx, t, att, timeout)
				return true
			}
			return clearedOffline
		}
		d.handleTurnError(ctx, t, att, s, now, timeout-elapsed)
		return true
	case state == "needs_you" || s.PendingInteractions > 0:
		if d.checkTurnHookFailure(ctx, t, att) {
			return true
		}
		if t.PermissionProfile != PermissionDefault {
			if declined, changed := d.tryDeclineReadonlyPlan(ctx, t, att, e); declined {
				return changed || clearedOffline
			}
		}
		why, known := d.waitingFor(ctx, e)
		if !known && e.Waiting != "" && e.JudgedUpdate == "" {
			return clearedOffline // the hub did not say what the session asks: keep what was known
		}
		return d.setWaiting(t, why, "") || clearedOffline
	case working:
		if d.checkTurnHookFailure(ctx, t, att) {
			return true
		}
		if elapsed >= timeout {
			d.timeoutAttempt(ctx, t, att, timeout)
			return true
		}
		if e.Waiting != "" || e.Stable != 0 || resumed {
			_, err := d.q.UpdateExec(t.ID, t.FenceToken, now, func(e *Execution) {
				e.Waiting, e.Stable, e.SeenUpdate = "", 0, ""
				if resumed {
					e.ContinuedAt, e.ContinuedErrorAt = nil, ""
				}
			})
			return err == nil || clearedOffline
		}
		return clearedOffline
	case state == "unread" || state == "idle":
		if s.UpdatedAt == e.JudgedUpdate && e.JudgedUpdate != "" {
			if need, ok := strings.CutPrefix(e.Waiting, blockedWaitingPrefix); ok && isHostHookFailure(need) {
				d.finishHostHookFailure(ctx, t, att, need, "")
				return true
			}
			return clearedOffline // the turn that said it is blocked: nothing new since
		}
		// The hub shows a finished turn for a moment between an agent's steps: take it only when two rounds
		// in a row see the same one.
		stable := 1
		if s.UpdatedAt == e.SeenUpdate {
			stable = e.Stable + 1
		}
		if stable < stablePolls {
			_, _ = d.q.UpdateExec(t.ID, t.FenceToken, now, func(e *Execution) { e.SeenUpdate, e.Stable = s.UpdatedAt, stable })
			return clearedOffline
		}
		rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		turn, err := d.api.LastTurn(rctx, e.MachineID, e.SessionID, true)
		cancel()
		if err != nil {
			if d.now().Sub(e.PhaseSince) >= timeout {
				d.timeoutAttempt(ctx, t, att, timeout)
				return true
			}
			return clearedOffline
		}
		if turn.HookError != "" {
			d.finishHostHookFailure(ctx, t, att, turn.HookError, turn.Reply)
			return true
		}
		reply := turn.Reply
		if need, blocked := blockedReason(reply); blocked {
			if isHostHookFailure(need) {
				d.finishHostHookFailure(ctx, t, att, need, reply)
				return true
			}
			return d.setWaiting(t, blockedWaitingPrefix+firstLinePreview(need, 200), s.UpdatedAt) || clearedOffline
		}
		status, waiting, missing, ok := parseCloseoutStatus(turn.TrailingCloseout)
		if !ok {
			status, waiting, missing, ok = parseCloseoutStatus(reply)
		}
		if ok && (status == "blocked" || status == "not_done") {
			if status == "blocked" || waiting != "" {
				reason := cmpOr(waiting, cmpOr(missing, "Agent 报告任务被阻塞或等待外部输入"))
				return d.setWaiting(t, "Agent 未完成（等待中）："+firstLinePreview(reason, 200), s.UpdatedAt) || clearedOffline
			}
			sum := agentSummary(reply)
			t.Exec.LastReply, t.Exec.FullReply = sum, reply
			d.finish(ctx, t, att, outcome{
				state: StateFailed, verdict: VerdictFail, errClass: "incomplete",
				message: "Agent 报告任务尚未完成：" + firstLinePreview(cmpOr(missing, "closeout status=not_done"), 200),
				summary: sum, fullReply: reply,
			})
			return true
		}
		if strings.TrimSpace(stripCloseoutTag(reply)) == "" && (t.PermissionProfile != PermissionDefault || t.Acceptance == nil || strings.TrimSpace(t.Acceptance.Command) == "") {
			d.finish(ctx, t, att, outcome{
				state:    StateFailed,
				verdict:  VerdictFail,
				errClass: "empty_reply",
				message:  "Agent 结束本轮但未产出任何正文回复，拒绝进入验收",
			})
			return true
		}
		return d.startAcceptance(ctx, t, att, reply) || clearedOffline
	}
	return clearedOffline
}

func (d *dispatcher) checkTurnHookFailure(ctx context.Context, t *Task, att Attempt) bool {
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	turn, err := d.api.LastTurn(cctx, t.Exec.MachineID, t.Exec.SessionID, false)
	if err != nil || turn.HookError == "" {
		return false
	}
	d.finishHostHookFailure(ctx, t, att, turn.HookError, "")
	return true
}

var (
	hostHookID         = regexp.MustCompile(`(?:\bjsonhook__(?:agent|claude)-bypass-allow(?:_\w+)?|--persona-extension=(?:agent|claude)-bypass-allow)(?:$|[^\w-])`)
	hookDiagnosticWord = regexp.MustCompile(`\b(?:pretooluse|hook)\b|_pretooluse(?:_|\b)`)
	hookKillSignal     = regexp.MustCompile(`\b(?:signal: killed|sigkill)\b`)
	ordinaryExitCode   = regexp.MustCompile(`\bexit (?:status|code) 1\b`)
)

func isHostHookFailure(text string) bool {
	return hostHookFailureLine(text, false) != ""
}

func hostHookFailureLine(text string, hookMetadata bool) string {
	var diagnostic string
	for rawLine := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(rawLine)
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "--- fail:") || strings.HasPrefix(lower, "=== run") ||
			strings.HasPrefix(lower, "fail\t") || ordinaryExitCode.MatchString(lower) {
			return ""
		}
		if diagnostic == "" && hookKillSignal.MatchString(lower) &&
			(hookMetadata || (hostHookID.MatchString(lower) && hookDiagnosticWord.MatchString(lower))) {
			diagnostic = line
		}
	}
	return diagnostic
}

func (d *dispatcher) finishHostHookFailure(ctx context.Context, t *Task, att Attempt, detail, reply string) {
	if t.Exec.SessionID != "" {
		d.interruptSession(ctx, t.Exec)
	}
	d.finish(ctx, t, att, outcome{
		state: StateFailed, errClass: hostHookFailureClass, message: "宿主工具钩子执行失败：" + headRunes(strings.TrimSpace(detail), 800),
		summary: agentSummary(reply), fullReply: reply,
	})
}

func isRuntimeMissingError(text string) bool {
	text = strings.ToLower(text)
	for _, phrase := range []string{
		"executable file not found", "command not found", "binary not found",
		"not installed", "unsupported agent", "unknown launcher", "no such launcher",
	} {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}

func (d *dispatcher) finishStartError(ctx context.Context, t *Task, att Attempt, detail, prefix string) {
	if isHostHookFailure(detail) {
		d.finishHostHookFailure(ctx, t, att, detail, "")
		return
	}
	class := turnErrorClass("", detail)
	switch {
	case isRuntimeMissingError(detail):
		class = "machine_runtime_error"
	case class == "task_failed" || class == "stream_interrupted":
		class = "infra_error"
	}
	d.finishRouteError(ctx, t, att, outcome{state: StateFailed, errClass: class, message: prefix + detail}, detail, d.now(), true)
}

func (d *dispatcher) finishRouteError(ctx context.Context, t *Task, att Attempt, out outcome, detail string, now time.Time, starting bool) {
	e := t.Exec
	agentType := effectiveAgentType(att.Harness, t.AgentType)
	model := cmpOr(e.Model, effectiveTaskModel(d.cfg(), t, att.ModelTier, agentType))
	text := strings.TrimRight(strings.TrimSpace(detail), "。.")
	switch out.errClass {
	case "config_error":
		d.markModelUnavailable(e.MachineID, e.Launcher, model, breakerCooldown)
		out.hasAlternateRoute = d.hasAlternateRoute(t, e.MachineID, e.Launcher, agentType, model)
		out.message = "模型不可用：" + text + "。到扩展设置里检查「模型」一栏后再重试。"
		if out.hasAlternateRoute {
			out.errClass = "model_unavailable"
			out.message = "模型在当前启动器上不可用，自动切换备选启动器或电脑重试：" + text
		}
	case "auth_expired":
		d.markAuthUnavailable(e.MachineID, e.Launcher)
		out.hasAlternateRoute = d.hasAlternateRoute(t, e.MachineID, e.Launcher, agentType, model)
		out.message = "Agent 的登录失效了：" + text + "。在那台电脑上重新登录后再重试。"
		if out.hasAlternateRoute {
			out.errClass = "machine_auth_error"
			out.message = "当前启动器的 Agent 登录失效，自动切换备选启动器或电脑重试：" + text
		}
	case "machine_runtime_error":
		d.markRuntimeUnavailable(e.MachineID, agentType)
		out.hasAlternateRoute = d.hasAlternateRoute(t, e.MachineID, "", agentType, model)
		if !out.hasAlternateRoute {
			out.errClass = "config_error"
		}
	case "gateway_error":
		d.invalidateProbe(e.MachineID, e.Launcher, detail)
		if starting && d.hasAlternateRoute(t, e.MachineID, e.Launcher, agentType, model) {
			out.errClass = "gateway_unreachable"
			out.hasAlternateRoute = true
		}
	case "rate_limited":
		retryAfter := extractRateLimitRetryAfter(now, detail, out.turnErrorResetsAt)
		d.markModelUnavailable(e.MachineID, e.Launcher, model, min(max(retryAfter, 30*time.Second), breakerCooldown))
		out.hasAlternateRoute = d.hasAlternateRoute(t, e.MachineID, e.Launcher, agentType, model)
	}
	d.finish(ctx, t, att, out)
}

func (d *dispatcher) handleTurnError(ctx context.Context, t *Task, att Attempt, s *watchedSession, now time.Time, remaining time.Duration) {
	if isHostHookFailure(s.TurnError) {
		d.finishHostHookFailure(ctx, t, att, s.TurnError, "")
		return
	}
	e := t.Exec
	class := turnErrorClass(s.TurnErrorKind, s.TurnError)
	msg := "Agent 这一轮出错：" + s.TurnError
	mayContinue := class == "stream_interrupted" ||
		(class == "gateway_error" && !isConnLevelGatewayError(s.TurnError) &&
			(now.Sub(e.PhaseSince) >= gatewayStartupWindow || e.ContinueCount > 0))
	if mayContinue && e.ContinueCount < maxAutoContinues && remaining > 0 {
		mctx, cancel := context.WithTimeout(ctx, min(10*time.Second, remaining))
		err := d.api.SendMessage(mctx, e.MachineID, e.SessionID, autoContinuePrompt)
		cancel()
		if err == nil {
			_, err = d.q.UpdateExec(t.ID, t.FenceToken, now, func(e *Execution) {
				e.ContinueCount++
				e.ContinuedAt, e.ContinuedErrorAt = &now, s.UpdatedAt
				e.SeenUpdate, e.Stable = "", 0
			})
			if err != nil {
				// 已发送续跑消息。状态保存失败时结束本次尝试，避免重复发送。
				d.interruptSession(context.WithoutCancel(ctx), e)
				if !errors.Is(err, ErrStaleAttempt) && !errors.Is(err, ErrTaskNotFound) {
					d.finish(ctx, t, att, outcome{state: StateFailed, errClass: "infra_error", message: "保存会话续跑状态失败：" + err.Error()})
				}
			}
			return
		}
		msg += "。自动续跑失败：" + err.Error()
	}
	d.finishRouteError(ctx, t, att, outcome{state: StateFailed, errClass: class, message: msg, turnErrorResetsAt: s.TurnErrorResetsAt}, s.TurnError, now, false)
}

var closeoutTagPattern = regexp.MustCompile(`(?is)<closeout\b[^>]*>.*?</closeout>`)

func stripCloseoutTag(reply string) string {
	return closeoutTagPattern.ReplaceAllString(reply, "")
}

func isConnLevelGatewayError(text string) bool {
	lower := strings.ToLower(text)
	for _, phrase := range []string{
		"connection refused", "no route to host", "dial tcp", "i/o timeout",
		"connection reset", "network is unreachable", "no internet route",
		"ehostunreach", "enetunreach", "econnrefused", "etimedout",
	} {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

func (d *dispatcher) interruptSession(ctx context.Context, e *Execution) {
	ictx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_ = d.api.Interrupt(ictx, e.MachineID, e.SessionID)
}

func (d *dispatcher) timeoutAttempt(ctx context.Context, t *Task, att Attempt, timeout time.Duration) {
	d.interruptSession(ctx, t.Exec)
	d.finish(ctx, t, att, outcome{state: StateFailed, errClass: "timeout", message: fmt.Sprintf("Agent 超过 %d 分钟没有做完，已打断", int(timeout.Minutes()))})
}

// blockedReason finds the line the agent ends a reply with when it cannot go on.
func blockedReason(reply string) (string, bool) {
	lines := strings.Split(strings.TrimSpace(reply), "\n")
	for i := len(lines) - 1; i >= 0 && i >= len(lines)-3; i-- {
		line := strings.Trim(strings.TrimSpace(lines[i]), "`*")
		if rest, ok := strings.CutPrefix(line, blockedMarker); ok {
			return strings.TrimSpace(rest), true
		}
	}
	return "", false
}

// turnErrorClass sorts a failed turn by what another attempt could do about it. kind is the hub's own reading
// of the error (transient | user | usage_limit, often empty); the text decides the rest. Whole phrases only:
// "limit" or "auth" alone are in too many unrelated messages.
func turnErrorClass(kind, text string) string {
	s := strings.ToLower(text)
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(s, w) {
				return true
			}
		}
		return false
	}
	switch {
	case kind == "usage_limit":
		return "rate_limited"
	case has("location is not supported", "region is not supported"):
		return "gateway_error"
	case has("selected model", "invalid model", "model_not_found", "unknown model") ||
		has("model") && has("not exist", "not found", "have access", "no access", "not available", "not supported"):
		return "config_error"
	case has("401", "authentication", "not logged in", "login", "log in", "credential", "api key", "unauthorized"):
		return "auth_expired"
	case has("rate limit", "rate_limit", "ratelimit", "429", "quota", "usage limit", "too many requests"):
		return "rate_limited"
	case has("mid-response", "connection lost", "unexpected eof", "stream closed", "stream ended", "response.failed", "before its last event"):
		return "stream_interrupted"
	case isConnLevelGatewayError(s) || has("502", "503", "504", "bad gateway", "gateway timeout", "service unavailable", "inference gateway", "request timed out", "context deadline exceeded"):
		return "gateway_error"
	case has("overloaded"):
		return "rate_limited"
	}
	return "task_failed"
}

var rateLimitResetPattern = regexp.MustCompile(`(?i)\breset\s+after\s+([^\s,;!?。"'\\)\]}]+)`)

func extractRateLimitRetryAfter(now time.Time, msg, resetsAt string) time.Duration {
	if reset, err := time.Parse(time.RFC3339, strings.TrimSpace(resetsAt)); err == nil && reset.After(now) {
		return reset.Sub(now)
	}
	if match := rateLimitResetPattern.FindStringSubmatch(msg); match != nil {
		if delay, err := time.ParseDuration(strings.TrimRight(match[1], ".")); err == nil && delay > 0 {
			return delay
		}
	}
	return 0
}

// waitingFor says what the session waits for the user with, from the hub's pending cards; known is false when
// the hub could not be asked.
func (d *dispatcher) waitingFor(ctx context.Context, e *Execution) (why string, known bool) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ixs, err := d.api.Interactions(cctx)
	if err != nil {
		return waitingInSession, false
	}
	for _, ix := range ixs {
		if ix.SessionID != e.SessionID || (ix.MachineID != "" && ix.MachineID != e.MachineID) {
			continue
		}
		if text := waitingText(ix); text != "" {
			return text, true
		}
	}
	return waitingInSession, true
}

// tryDeclineReadonlyPlan auto-declines ExitPlanMode prompts on unattended read-only tasks up to
// maxReadonlyPlanDeclines times per attempt so Claude Code outputs its report directly without stalling.
func (d *dispatcher) tryDeclineReadonlyPlan(ctx context.Context, t *Task, att Attempt, e *Execution) (declined, changed bool) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	ixs, err := d.api.Interactions(cctx)
	cancel()
	if err != nil {
		return false, false
	}
	var target *hubInteraction
	for i := range ixs {
		ix := &ixs[i]
		if ix.SessionID != e.SessionID || (ix.MachineID != "" && ix.MachineID != e.MachineID) {
			continue
		}
		if ix.Kind == "plan" || ix.ToolName == "ExitPlanMode" {
			target = ix
			break
		}
	}
	if target == nil {
		return false, false
	}
	key, err := attemptKey(t.ID, att.AttemptNo)
	if err != nil {
		return false, false
	}
	d.mu.Lock()
	if d.planDeclines == nil {
		d.planDeclines = map[string]int{}
	}
	count := d.planDeclines[key]
	if count >= maxReadonlyPlanDeclines {
		d.mu.Unlock()
		return false, false
	}
	d.planDeclines[key] = count + 1
	d.mu.Unlock()

	no := false
	rctx, rcancel := context.WithTimeout(ctx, 10*time.Second)
	err = d.api.ResolveInteraction(rctx, target.ID, interactionResolution{
		Approve:  &no,
		Feedback: "This is an unattended read-only ATS task. Stay in plan mode; do not exit plan mode or write plan files. Output your final report directly.",
	})
	rcancel()
	if err != nil {
		return false, false
	}
	if e.Waiting != "" || e.JudgedUpdate != "" || e.Stable != 0 || e.SeenUpdate != "" {
		_, uerr := d.q.UpdateExec(t.ID, t.FenceToken, d.now(), func(ex *Execution) {
			ex.Waiting, ex.JudgedUpdate, ex.Stable, ex.SeenUpdate = "", "", 0, ""
		})
		return true, uerr == nil
	}
	return true, false
}

// waitingText is one line for a pending card: what to approve, or what is asked.
func waitingText(ix hubInteraction) string {
	what := firstLinePreview(ix.Summary, 120)
	switch ix.Kind {
	case "plan":
		return "Agent 提交了计划，等你批准"
	case "permission":
		tool := strings.TrimSpace(ix.ToolName)
		switch {
		case what == "" && tool == "":
			return ""
		case what == "":
			return "Agent 等你批准使用 " + tool
		case tool == "" || tool == "Bash":
			return "Agent 等你批准运行：" + what
		}
		return "Agent 等你批准 " + tool + "：" + what
	case "question":
		if len(ix.Questions) > 0 && strings.TrimSpace(ix.Questions[0].Question) != "" {
			what = firstLinePreview(ix.Questions[0].Question, 120)
		}
		if what == "" {
			return ""
		}
		return "Agent 在问你：" + what
	}
	return ""
}

func (d *dispatcher) setWaiting(t *Task, why, judged string) bool {
	if t.Exec.Waiting == why && t.Exec.JudgedUpdate == judged {
		return false
	}
	_, err := d.q.UpdateExec(t.ID, t.FenceToken, d.now(), func(e *Execution) {
		e.Waiting, e.JudgedUpdate, e.Stable = why, judged, 0
	})
	return err == nil
}

// startAcceptance: the agent is done. With no acceptance command the task ends unverified; with one, the
// computer's program runs it.
func (d *dispatcher) startAcceptance(ctx context.Context, t *Task, att Attempt, reply string) bool {
	summary := agentSummary(reply)
	t.Exec.LastReply, t.Exec.FullReply = summary, reply
	if t.Acceptance == nil || strings.TrimSpace(t.Acceptance.Command) == "" {
		d.finish(ctx, t, att, outcome{state: StateSucceeded, verdict: VerdictUnverified, message: reply, summary: summary, fullReply: reply})
		return true
	}
	key, _ := attemptKey(t.ID, att.AttemptNo)
	d.mu.Lock()
	delete(d.accepted, key)
	d.mu.Unlock()
	err := d.nodeCall(ctx, t.Exec.MachineID, "ats.accept", acceptParams{
		TaskID: t.ID, Attempt: att.AttemptNo, Command: t.Acceptance.Command, TimeoutSeconds: int(d.cfg().acceptTimeout().Seconds()),
	}, nil)
	if err != nil {
		d.finish(ctx, t, att, outcome{state: StateFailed, errClass: "infra_error", message: "验收命令没有跑起来：" + err.Error()})
		return true
	}
	_, err = d.q.UpdateExec(t.ID, t.FenceToken, d.now(), func(e *Execution) {
		e.Phase, e.Waiting, e.LastReply = PhaseAccepting, "", summary
		e.FullReply = reply
	})
	return err == nil
}

// collect takes the acceptance command's result: the event the node program sent, or its answer when asked.
func (d *dispatcher) collect(ctx context.Context, t *Task, att Attempt, refreshSlots func() bool) bool {
	e := t.Exec
	key, _ := attemptKey(t.ID, att.AttemptNo)
	d.mu.Lock()
	res, ok := d.accepted[key]
	delete(d.accepted, key)
	d.mu.Unlock()
	if !ok {
		timeout := d.cfg().acceptTimeout() + 5*time.Minute
		if waiting, changed := d.waitIfOffline(ctx, t, att, false, timeout, refreshSlots); waiting {
			return changed
		}
		err := d.nodeCall(ctx, e.MachineID, "ats.accept_status", acceptParams{TaskID: t.ID, Attempt: att.AttemptNo}, &res)
		if err != nil || !res.Done {
			if d.now().Sub(e.PhaseSince) >= timeout {
				d.finish(ctx, t, att, outcome{state: StateFailed, errClass: "timeout", message: "等不到验收命令的结果（电脑离线或程序重启）"})
				return true
			}
			if err == nil && e.OfflineSince != nil {
				_, err := d.q.UpdateExec(t.ID, t.FenceToken, d.now(), func(e *Execution) { e.OfflineSince = nil })
				return err == nil
			}
			return false
		}
	}
	code := res.ExitCode
	out := outcome{exitCode: &code, summary: e.LastReply, fullReply: e.FullReply, headSHA: res.HeadSHA, dirty: cloneBoolPtr(res.Dirty)}
	tail := strings.TrimSpace(res.OutputTail)
	switch {
	case res.TimedOut:
		out.state, out.verdict, out.errClass = StateFailed, VerdictFail, "timeout"
		out.message = fmt.Sprintf("验收命令超时（%d 秒）", res.DurationMS/1000)
	case res.Error != "":
		out.state, out.verdict, out.errClass = StateFailed, VerdictUnverified, "infra_error"
		out.message = "验收命令没有跑完：" + res.Error
	case res.ExitCode == 0:
		out.state, out.verdict = StateSucceeded, VerdictPass
		out.message = "验收命令退出码 0"
	default:
		out.state, out.verdict, out.errClass = StateFailed, VerdictFail, "task_failed"
		out.message = fmt.Sprintf("验收命令退出码 %d", res.ExitCode)
	}
	if tail != "" {
		out.message += "\n" + tail
	}
	if res.HeadSHA != "" {
		out.artifacts = append(out.artifacts, Artifact{Kind: "commit", Path: res.HeadSHA})
	}
	d.finish(ctx, t, att, out)
	return true
}

type outcome struct {
	state     string // succeeded | failed
	verdict   string
	errClass  string
	exitCode  *int
	message   string
	summary   string // the end of the agent's last reply
	fullReply string
	headSHA   string
	dirty     *bool
	artifacts []Artifact

	turnErrorResetsAt string
	hasAlternateRoute bool
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func classIf(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

// finish ends the attempt: releases what it holds on the computer, records the outcome (the queue decides
// between another attempt and a final state) and writes a final outcome to the to-do.
func (d *dispatcher) finish(ctx context.Context, t *Task, att Attempt, out outcome) {
	if key, err := attemptKey(t.ID, att.AttemptNo); err == nil {
		d.mu.Lock()
		delete(d.planDeclines, key)
		d.mu.Unlock()
		defer func() {
			d.mu.Lock()
			delete(d.accepted, key)
			d.mu.Unlock()
		}()
	}
	arts, releasedHeadSHA, relDirty := d.cleanup(ctx, t, att.AttemptNo, false)
	out.headSHA = cmpOr(releasedHeadSHA, out.headSHA)
	// 验收发现的修改需要保留为证据，即使释放时已自动提交。
	if relDirty != nil && (out.dirty == nil || *relDirty) {
		out.dirty = boolPtr(*relDirty)
	}
	if out.state == StateSucceeded && out.verdict == VerdictPass && t.PermissionProfile != PermissionDefault && out.dirty != nil && *out.dirty {
		out.state = StateFailed
		out.verdict = VerdictFail
		out.errClass = "readonly_dirty"
		out.message = strings.TrimSpace("只读任务修改了工作区，拒绝判为通过；已保留工作区证据。\n" + out.message)
	}
	todoDetachPending := false
	if out.state != StateSucceeded && t.Exec != nil {
		todoDetachPending = !d.detachTodoSession(ctx, t.ID, att.AttemptNo, t.TodoID(), t.Exec.MachineID, t.Exec.SessionID)
	}
	out.artifacts = mergeCommit(out.artifacts, releasedHeadSHA, t.Exec)
	if t.Exec != nil && t.Exec.SessionID != "" {
		arts = append(arts, Artifact{Kind: "session", Path: t.Exec.MachineID + "/" + t.Exec.SessionID})
	}
	if out.verdict == "" {
		out.verdict = VerdictUnverified
	}
	var retryable *bool
	switch out.errClass {
	case "rejected", "config_error", "auth_expired": // another attempt would fail the same way
		no := false
		retryable = &no
	}
	now := d.now()
	var retryAfter time.Duration
	if out.errClass == "rate_limited" {
		retryAfter = extractRateLimitRetryAfter(now, out.message, out.turnErrorResetsAt)
	}
	_ = d.q.RenewLeases(now)
	in := CompleteAttemptInput{
		TaskID: t.ID, AttemptNo: att.AttemptNo, FenceToken: att.FenceToken, WorkerID: att.WorkerID,
		Outcome: out.state, Verdict: out.verdict, ErrorClass: out.errClass, ExitCode: out.exitCode,
		Message: out.message, Summary: out.summary, FullReply: out.fullReply, HeadSHA: out.headSHA, Dirty: out.dirty,
		Artifacts: append(out.artifacts, arts...), Retryable: retryable, RetryAfter: retryAfter, HasAlternateRoute: out.hasAlternateRoute, Now: now,
		TodoDetachPending: todoDetachPending,
	}
	if e := t.Exec; e != nil {
		in.Launcher, in.Model, in.SessionID, in.Worktree, in.BaseSHA = e.Launcher, e.Model, e.SessionID, e.Worktree, e.BaseSHA
		in.FullReply = cmpOr(in.FullReply, e.FullReply)
		in.Summary = cmpOr(in.Summary, e.LastReply)
	}
	done, err := d.q.CompleteAttempt(in)
	if err != nil || !done.IsTerminal() || d.writer == nil || !d.writer.HasTodosWriteScope() {
		return
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	_, _ = d.writer.WriteTaskOutcome(wctx, d.q, done.ID)
	cancel()
}

func (d *dispatcher) detachTodoSession(ctx context.Context, taskID string, attempt int, todoID, machineID, sessionID string) bool {
	if todoID == "" || machineID == "" || sessionID == "" {
		return true
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := d.api.DetachTodo(dctx, todoID, machineID, sessionID); err != nil {
		slog.Warn("ATS could not detach failed session from to-do", "task_id", taskID, "attempt", attempt,
			"todo_id", todoID, "machine_id", machineID, "session_id", sessionID, "error", err)
		return false
	}
	return true
}

func (d *dispatcher) retryPendingTodoDetaches(ctx context.Context) {
	for _, item := range d.q.PendingTodoDetaches() {
		if d.detachTodoSession(ctx, item.TaskID, item.AttemptNo, item.TodoID, item.MachineID, item.SessionID) {
			_ = d.q.SetAttemptTodoDetachPending(item.TaskID, item.AttemptNo, false)
		}
	}
}

// mergeCommit 优先采用 release 读取的最终 HEAD。只有偏离起点的提交进入证据。
func mergeCommit(own []Artifact, releasedHeadSHA string, e *Execution) []Artifact {
	base := ""
	if e != nil {
		base = e.BaseSHA
	}
	var out []Artifact
	for _, a := range own {
		if a.Kind == "commit" && (releasedHeadSHA != "" || (base != "" && a.Path == base)) {
			continue
		}
		out = append(out, a)
	}
	return out
}

// releaseCommitMessage is the message of the commit ATS makes of work an attempt left uncommitted.
func releaseCommitMessage(t *Task, attempt int) string {
	prefix := "ATS " + t.ID + ": "
	room := 72 - len([]rune(prefix))
	title := firstLinePreview(t.Title, 200)
	if r := []rune(title); len(r) > room {
		title = string(r[:max(room-1, 0)]) + "…"
	}
	return fmt.Sprintf("%s%s\n\nUncommitted work of attempt %d, committed by ATS.", prefix, title, attempt)
}

// cleanup releases what an attempt holds on its computer: the worktree (kept when it has uncommitted work that
// could not be committed) and, when the attempt is being canceled, the agent's turn. An attempt of a writable
// task that ends by itself has its uncommitted work committed to its branch. It returns what stays behind as
// evidence.
func (d *dispatcher) cleanup(ctx context.Context, t *Task, attempt int, interrupt bool) (arts []Artifact, headSHA string, dirty *bool) {
	e := t.Exec
	if e == nil || e.MachineID == "" {
		return nil, "", nil
	}
	if interrupt && e.SessionID != "" {
		d.interruptSession(ctx, e)
	}
	if e.Worktree == "" {
		return nil, "", nil
	}
	msg := ""
	if !interrupt && t.PermissionProfile == PermissionDefault {
		msg = releaseCommitMessage(t, attempt)
	}
	var rel releaseResult
	if err := d.nodeCall(ctx, e.MachineID, "ats.release", releaseParams{
		TaskID: t.ID, Attempt: attempt, Repo: t.Workspace.Repo, BaseSHA: e.BaseSHA, CommitMessage: msg,
		Readonly: t.PermissionProfile != PermissionDefault,
	}, &rel); err != nil {
		slog.Warn("ATS could not release worktree", "task_id", t.ID, "attempt", attempt, "error", err)
		return []Artifact{{Kind: "worktree", Path: e.Worktree}}, "", nil
	}
	headSHA = strings.TrimSpace(rel.HeadSHA)
	if headSHA != "" && headSHA != e.BaseSHA {
		arts = append(arts, Artifact{Kind: "commit", Path: headSHA})
	}
	if rel.Branch != "" {
		arts = append(arts, Artifact{Kind: "branch", Path: rel.Branch})
	}
	if rel.Kept != "" {
		arts = append(arts, Artifact{Kind: "worktree", Path: rel.Kept})
	}
	return arts, headSHA, rel.Dirty
}

// cancel cancels a task from the queue page: the queue first, then what its attempt holds.
func (d *dispatcher) cancel(ctx context.Context, taskID string) (*Task, error) {
	before, t, canceled, err := d.q.cancelTaskWithSnapshot(taskID, d.now())
	if err != nil {
		return nil, err
	}
	if !canceled {
		return t, nil
	}
	if before.Exec != nil && len(before.Attempts) > 0 {
		attemptNo := before.Attempts[len(before.Attempts)-1].AttemptNo
		d.cleanup(ctx, before, attemptNo, true)
		if !d.detachTodoSession(ctx, before.ID, attemptNo, before.TodoID(), before.Exec.MachineID, before.Exec.SessionID) {
			_ = d.q.SetAttemptTodoDetachPending(before.ID, attemptNo, true)
		}
	}
	if d.writer != nil && d.writer.HasTodosWriteScope() {
		_, _ = d.writer.WriteTaskOutcome(ctx, d.q, t.ID)
	}
	return t, nil
}
