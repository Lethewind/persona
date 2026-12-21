package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/admissionapi"
	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/loadadmit"
	"github.com/nwverse/persona/server/internal/assistant/models"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The built-in resource lines for Agent placement. Plan and tool starts enforce
// them. Other pinned starts record the same readings without claiming a slot.
// A retained machine needs fresh metrics. An absent optional reading skips its line.

const admissionSettingsKey = "assistant.admission"

// Default thresholds. The hub's own computer (the one the assistant's settings route the main conversation to) gets
// the tighter memory line and its own process cap; every other computer gets the generic line. All are overridable in
// the setting, per machine, without naming any machine in code.
const (
	admissionMaxSwapPercent      = admissionline.DefaultMaxSwapPercent
	admissionDarwinSwapBudgetNum = admissionline.DarwinSwapBudgetNum
	admissionDarwinSwapBudgetDen = admissionline.DarwinSwapBudgetDen
	recommendMinMemoryBytes      = placementrank.RecommendMinMemoryBytes
	placementSlotMemoryBytes     = placementrank.SlotMemoryBytes
	admissionHubMaxClaudeProcs   = admissionline.DefaultHubMaxClaudeProcs
	admissionSettingsFresh       = 5 * time.Second
	// admissionSampleFresh matches devices.metricsFresh (3 samples): an older sample means the node stopped reporting.
	admissionSampleFresh = 30 * time.Second
)

// AdmissionSettings, MachineAdmission and AdmissionWindow are the setting's wire shapes, kept in the wire contract so
// the settings API, the approval card and the gate read one document.
type AdmissionSettings = assistantwire.AdmissionSettings

type MachineAdmission = assistantwire.MachineAdmission

// AdmissionWindow is one optional local-time override.
type AdmissionWindow = assistantwire.AdmissionWindow

// admissionLauncherGroups are the admission setting's launcher groups, and whether the admission gate is on: the
// models read the gateways' quota pools from them.
func (s *Service) admissionLauncherGroups(ctx context.Context) ([]models.LauncherGroup, bool) {
	cfg := s.admissionSettings(ctx)
	return cfg.LauncherGroups, cfg.Enabled == nil || *cfg.Enabled
}

// admissionLimits joins the pure memory/process lines with the start's direction, pool and workload policy.
type admissionLimits struct {
	admissionline.Limits
	DirectionCap int
	// MinMemoryExplicit names an explicit memory floor so recommendations do not raise it.
	MinMemoryExplicit bool
	// Groups contains global launcher-group and execution-pool caps governing this start.
	Groups []admissionline.GroupCap
	// Launcher selects the runtime-pool line; it is empty outside a concrete start decision.
	Launcher string
	// Dynamic is the resolved slot mode; Workload is the declared session class ("" means standard).
	Dynamic, Workload string
}

// withLauncher resets lim.Groups to launcher's global launcher group (if any); call before withPoolLimit.
func (lim admissionLimits) withLauncher(cfg AdmissionSettings, launcher string) admissionLimits {
	lim.Groups = nil
	if g, ok := models.LauncherGroupOf(cfg.LauncherGroups, launcher); ok && g.Cap > 0 {
		lim.Groups = []admissionline.GroupCap{admissionline.GroupCapOf(g)}
	}
	lim.Launcher = strings.TrimSpace(launcher)
	return lim
}

// admissionBook keeps the setting cache and the in-flight claims that make check-then-start atomic: a start counts
// against its machine, direction and launcher group from the moment it passes until its agent is linked into the todo
// (or the start fails), so neither concurrent admits nor the 10-second metrics gap can let two starts take the last slot.
type admissionBook struct {
	mu              sync.Mutex
	cached          *AdmissionSettings
	at              time.Time
	gen             uint64
	machineClaims   map[string]int
	directionClaims map[string]int
	groupClaims     map[string]int // by launcher group name
	reservations    loadadmit.Reservations
	loads           loadadmit.LoadHistory
}

func (s *Service) groupClaims(groupName string) int {
	s.admission.mu.Lock()
	defer s.admission.mu.Unlock()
	return s.admission.groupClaims[groupName]
}

// tryClaimGroup atomically checks active plus in-flight claims for group against capVal and, when capacity remains,
// increments groupClaims[group] and returns an idempotent release function.
func (s *Service) tryClaimGroup(group string, active, capVal int) (func(), int, bool) {
	s.admission.mu.Lock()
	defer s.admission.mu.Unlock()
	inFlight := active + s.admission.groupClaims[group]
	if inFlight >= capVal {
		return nil, inFlight, false
	}
	if s.admission.groupClaims == nil {
		s.admission.groupClaims = map[string]int{}
	}
	s.admission.groupClaims[group]++
	var done bool
	release := func() {
		s.admission.mu.Lock()
		defer s.admission.mu.Unlock()
		if done {
			return
		}
		done = true
		if s.admission.groupClaims[group] > 0 {
			s.admission.groupClaims[group]--
		}
	}
	return release, inFlight, true
}

// readAdmissionSettings reads the setting with the same short cache and write-generation fencing as the assistant's
// own settings (profile.go savedSettings). Store read errors are returned without overwriting or poisoning the cache;
// a storeless hub uses the code defaults.
func (s *Service) readAdmissionSettings(ctx context.Context) (AdmissionSettings, error) {
	b := &s.admission
	st := s.store()
	b.mu.Lock()
	if b.cached != nil && (st == nil || time.Since(b.at) < admissionSettingsFresh) {
		v := *b.cached
		b.mu.Unlock()
		return v, nil
	}
	gen := b.gen
	b.mu.Unlock()
	var v AdmissionSettings
	if st != nil {
		if _, err := st.Setting(ctx, admissionSettingsKey, &v); err != nil {
			s.logf("admission: settings: %v", err)
			return AdmissionSettings{}, err
		}
	}
	b.mu.Lock()
	if b.gen == gen {
		cp := v
		b.cached, b.at = &cp, time.Now()
	} else if b.cached != nil {
		v = *b.cached
	}
	b.mu.Unlock()
	return v, nil
}

// admissionSettings reads the setting with last-good fallback on transient store errors (matching settingsLastGood):
// a failed read never caches the zero value over previously loaded settings or poisons the cache for healthy callers.
func (s *Service) admissionSettings(ctx context.Context) AdmissionSettings {
	if v, err := s.readAdmissionSettings(ctx); err == nil {
		return v
	}
	b := &s.admission
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cached != nil {
		return *b.cached
	}
	return AdmissionSettings{}
}

func (s *Service) admissionEnabled(ctx context.Context) bool {
	return admissionline.AdmissionEnabled(s.admissionSettings(ctx))
}

// limitsForAt resolves the lines for machineID and the starting task's direction and project at one instant: the
// computer's matched time window, then its static lines, the global matched window, the global (or hub) static lines
// and the OS defaults, each line falling back in that order. now is the scheduler's clock, so a queue sweep and a
// start at the same instant read the same window.
func (s *Service) limitsForAt(ctx context.Context, now time.Time, machineID, direction, project string, cfg AdmissionSettings) admissionLimits {
	osName, nodeTimezone, isHub := s.admissionMachineFacts(ctx, machineID)
	eff := admissionline.EffectiveLimits(cfg, machineID, osName, isHub, nodeTimezone, now, s.location(ctx))
	lim := eff.Limits()
	if s.devs != nil {
		lim.UseExternalSignals(admissionline.ResolveExternalSignals(cfg.ExternalSignals, machineID, s.devs.Canonical(machineID)))
	}
	return admissionLimits{Limits: lim, DirectionCap: s.directionCap(ctx, direction, project, cfg),
		MinMemoryExplicit: eff.MinMemoryExplicit(), Dynamic: admissionline.DynamicSlotsMode(cfg)}
}

// admissionMachineFacts is what effective-limit resolution needs about one computer: its OS, whether it is the hub's
// own computer, and the time zone its node reported.
func (s *Service) admissionMachineFacts(ctx context.Context, machineID string) (osName, nodeTimezone string, isHub bool) {
	isHub = s.settings(ctx).MachineID == machineID
	if s.devs != nil {
		if m, _, _ := s.devs.MachineResources(machineID); m != nil {
			osName = machinePlatformOS(m)
			nodeTimezone = loadadmit.MachineTimezone(m)
		}
	}
	return osName, nodeTimezone, isHub
}

// limitsFor resolves the lines as of the scheduler's clock.
func (s *Service) limitsFor(ctx context.Context, machineID, direction, project string, cfg AdmissionSettings) admissionLimits {
	return s.limitsForAt(ctx, s.placementNow(), machineID, direction, project, cfg)
}

// directionCap resolves one start's direction line. The count is taken per supervising conversation, so the first and
// exact match is DirectionCapByDirection keyed by that conversation id; the same map also accepts the direction's
// displayed name for a hand-written setting. A task's knowledge-base project stays as the fallback the original gate
// shipped with, then the global DirectionCap. Nil and zero mean unlimited; only a positive value imposes a limit.
func (s *Service) directionCap(ctx context.Context, direction, project string, cfg AdmissionSettings) int {
	name, _ := s.directionDisplayName(ctx, direction)
	return admissionline.DirectionCap(cfg, direction, name, project)
}

// directionDisplayName is the displayed name of a current leader conversation (the directions tree's name), so a
// direction_cap_by_direction entry written with a name resolves to the same line as one written with the id. False
// for a conversation that is not a current leader (the main conversation): configure its line by id.
func (s *Service) directionDisplayName(ctx context.Context, id string) (string, bool) {
	_, names := s.currentLeaders(ctx, s.settings(ctx))
	name, ok := names[id]
	return name, ok && strings.TrimSpace(name) != ""
}

// machineFacts is what the gate reads for one machine. managed=false means the resource layer does not retain this
// computer at all (no fleet bus, or a machine outside it): the caller skips machine-level checks rather than inventing
// a reason. A managed computer whose metrics are missing or stale returns a message: it denies. A fresh sample that
// simply lacks a load average (Windows has none) is not a reason to deny: the load condition is skipped for it, the
// same way a missing claude process count skips the process condition.
func (s *Service) machineFacts(machineID string) (facts loadadmit.ResourceFacts, managed bool, why *i18n.Message) {
	if s.devs == nil {
		return loadadmit.ResourceFacts{}, false, nil // no fleet manager: the caller treats this as inert
	}
	m, sample, _ := s.devs.MachineResources(machineID)
	if m == nil {
		return loadadmit.ResourceFacts{}, false, nil // not retained by the resource layer: nothing to decide on
	}
	if sample == nil {
		return loadadmit.ResourceFacts{}, true, admissionline.Message("assistant-tasks.admission_no_metrics")
	}
	if obs := sample.ObservedAt(); obs.IsZero() || time.Since(obs) > admissionSampleFresh {
		return loadadmit.ResourceFacts{}, true, admissionline.Message("assistant-tasks.admission_stale")
	}
	cores := 0
	if m.System != nil {
		cores = m.System.Cores
	}
	diskFree, diskTotal, diskMount := placementrank.EffectiveDiskFree(sample.Disks, sample.DiskUsed, sample.DiskTotal)
	facts, reason := loadadmit.AssembleResourceFacts(machinePlatformOS(m), cores, sample, diskFree, diskTotal, diskMount)
	if reason != "" {
		return loadadmit.ResourceFacts{}, true, admissionline.Message("assistant-tasks.admission_" + reason)
	}
	return facts, true, nil
}

// dynamicSlots evaluates headroom from the current facts plus recent-start and claim reservations.
func (s *Service) dynamicSlots(machineID string, facts loadadmit.ResourceFacts, lim admissionLimits, claims int, resolved ...loadadmit.ExternalReading) loadadmit.Result {
	budget := loadadmit.SessionBudget(lim.Workload, lim.SessionMemoryBytes())
	reserved := loadadmit.ReservedMemory(s.admission.reservations.Memory(machineID, time.Now()), claims, budget)
	var samples []float64
	if facts.Load1() != nil {
		samples = s.admission.loads.Observe(machineID, facts.SampleT(), *facts.Load1())
	}
	in := loadadmit.SlotInput(facts, lim.Workload, lim.MinMemory(), reserved, lim.MaxSwap(), samples).
		WithSessionMemory(lim.SessionMemoryBytes()).WithExternalReading(loadadmit.ExternalReadingFromFacts(facts, lim.ExternalSignals(), time.Now(), resolved...))
	return loadadmit.Evaluate(in)
}

// workingSessions counts a machine's sessions the fleet last saw working a turn. ok is false only when the fleet has no
// snapshot for the machine at all (the fleet bus is off, or it never reported a list): a reporting machine with an
// empty or all-idle list is ok with the true count, including zero. It reads the same snapshot setSessions keeps for
// the session lists, so it costs one short lock and no node RPC.
func (s *Service) workingSessions(machineID string) (count int, ok bool) {
	if s.devs == nil {
		return 0, false
	}
	machineID = s.devs.Canonical(machineID)
	s.fleet.mu.Lock()
	prev, has := s.fleet.prev[machineID]
	s.fleet.mu.Unlock()
	if !has {
		return 0, false
	}
	for _, p := range prev {
		if p.Status == proto.StatusWorking {
			count++
		}
	}
	return count, true
}

// machineViolation checks the machine-level lines for machineID against the claims held right now, WITHOUT taking a
// claim. It is the read-only view used when ranking recommendations and on the pre-confirmation agent_start check.
// nil means it passes, including when the resource layer does not retain the machine (nothing to read, nothing to deny).
func (s *Service) machineViolation(ctx context.Context, machineID string, lim admissionLimits) *i18n.Message {
	s.admission.mu.Lock()
	claims := s.admission.machineClaims[machineID]
	s.admission.mu.Unlock()
	return s.machineViolationWith(placementOf(ctx), machineID, lim, claims)
}

// machineViolationWith applies the lines to facts plus an explicit claim count. The shared facts read happens outside
// the admission lock; only the claim count is shared state and is passed in by the caller that holds the lock.
func (s *Service) machineViolationWith(p *placement, machineID string, lim admissionLimits, claims int) *i18n.Message {
	facts, managed, why := s.machineFacts(machineID)
	if !managed {
		return nil
	}
	if why != nil {
		p.violation(machineID, why)
		return why
	}
	var first *i18n.Message
	hit := func(msg *i18n.Message) {
		p.violation(machineID, msg)
		if first == nil {
			first = msg
		}
	}
	// Memory uses the measured available sample plus warm-up reservations for starts it cannot see yet. The process
	// line counts working sessions from the fleet snapshot when one exists, not idle runtime processes.
	working, hasWorking := s.workingSessions(machineID)
	memory := loadadmit.NewMemoryPolicy(lim.MinMemory(), lim.Workload, lim.SessionMemoryBytes(),
		s.admission.reservations.Memory(machineID, time.Now()), claims, loadadmit.ExternalFromFacts(facts, lim.ExternalSignals(), time.Now()))
	for _, v := range loadadmit.CoreViolations(facts, lim.MinMemory(), lim.MaxProcs(), lim.LoadPerCore(), lim.MaxSwap(),
		claims, working, hasWorking, memory) {
		hit(admissionline.Message(v.Key(), v.Args()))
	}
	// The health line (#20496): a problem the node would refuse every start for (a full disk holding Persona's data or
	// the home directory, processes or open files at their limit) waits or moves the task here instead.
	for _, pr := range facts.Problems() {
		if key := admissionline.ProblemKeys[pr.Kind]; key != "" && pr.RefusesStarts() { // a newer node's kind: its own refusal
			hit(admissionline.Message(key, apierr.MachineProblemArgs(pr)))
		}
	}
	for _, v := range loadadmit.DiskViolations(facts, lim.MinFreeDisk()) {
		hit(admissionline.Message(v.Key(), v.Args()))
	}
	// A full runtime pool makes the start wait at the gateway instead of queueing behind a busy runtime; a flexible
	// task may move to another eligible machine.
	for _, v := range loadadmit.PoolViolations(facts.Pools(), lim.Launcher) {
		hit(admissionline.Message(v.Key(), v.Args()))
	}
	if lim.Dynamic == admissionline.DynamicSlotsOn {
		slots := s.dynamicSlots(machineID, facts, lim, claims, memory.ExternalReading()).Total()
		if slots < 1 {
			hit(admissionline.Message("assistant-tasks.admission_slots", i18n.Args{
				"workload": firstNonEmpty(lim.Workload, loadadmit.WorkloadStandard)}))
		}
	}
	return first
}

// admissionRuntimePoolFullKey is the refusal of a start whose launcher's runtime pool on the computer is full.
const admissionRuntimePoolFullKey = "assistant-tasks.admission_runtime_pool_full"

// recommendMachine names the reachable computer best able to take work now: fresh metrics, every machine line
// passing (including the memory floor), lowest working-to-slot ratio, then more available memory and lower
// load1-per-core. except and the optional suitable filter narrow the field; shadow ordering keeps the legacy
// ratio while dynamic slots are enforced only when enabled.
func (s *Service) recommendMachine(ctx context.Context, except string, suitable func(Device) bool, workload ...string) (Device, bool) {
	candidates := s.rankedAdmissionCandidates(ctx, except, suitable, workload...)
	if len(candidates) == 0 {
		return Device{}, false
	}
	return candidates[0].d, true
}

type rankedAdmissionCandidate struct {
	d     Device
	score placementrank.CandidateScore
}

func (s *Service) rankedAdmissionCandidates(ctx context.Context, except string, suitable func(Device) bool, workload ...string) []rankedAdmissionCandidate {
	if s.devs == nil {
		return nil
	}
	cfg := s.admissionSettings(ctx)
	var candidates []rankedAdmissionCandidate
	for _, d := range s.devices(ctx) {
		if d.ID == except {
			continue
		}
		p := placementOf(ctx)
		if p != nil {
			p.candidate(d.ID)
		}
		if !d.Reachable {
			p.hit(d.ID, "offline", nil)
			continue
		}
		if suitable != nil && !suitable(d) {
			continue
		}
		facts, managed, why := s.machineFacts(d.ID)
		if !managed {
			p.hit(d.ID, "no_resources", nil)
			continue
		}
		if why != nil {
			p.violation(d.ID, why)
			continue
		}
		lim := s.limitsForAt(ctx, s.placementNow(), d.ID, "", "", cfg)
		if len(workload) > 0 {
			lim.Workload = workload[0]
		}
		if !lim.MinMemoryExplicit {
			lim.RaiseMinMemory(recommendMinMemoryBytes)
		}
		s.admission.mu.Lock()
		claims := s.admission.machineClaims[d.ID]
		s.admission.mu.Unlock()
		if s.machineViolationWith(p, d.ID, lim, claims) != nil {
			continue
		}
		working := 0
		if w, has := s.workingSessions(d.ID); has {
			working = w
		} else if facts.ClaudeProcs() != nil && *facts.ClaudeProcs() > 0 {
			working = *facts.ClaudeProcs()
		}
		score, ok := placementrank.ScoreCandidateWithClaims(d.ID, facts.Available(), facts.DiskFree(), working, claims, facts.Load1(), facts.Cores())
		if !ok {
			continue
		}
		score = score.WithFreeSlots(s.dynamicSlots(d.ID, facts, lim, claims).Total())
		score = placementrank.ApplyContextManifestBonus(ctx, s.devs, d.ID, score)
		if p != nil {
			c := p.candidate(d.ID)
			loadRate, avail, ratio, act := score.LoadPerCore(), facts.Available(), score.SlotRatio(), working
			c.LoadPerCore, c.FreeBytes, c.DiskFreeBytes, c.WorkingAgents, c.SlotRatio = &loadRate, &avail, facts.DiskFree(), &act, &ratio
		}
		candidates = append(candidates, rankedAdmissionCandidate{d: d, score: score})
	}
	slices.SortFunc(candidates, func(a, b rankedAdmissionCandidate) int {
		return placementrank.CompareScoresForMode(admissionline.DynamicSlotsMode(cfg), a.score, b.score)
	})
	return candidates
}

// admitTaskStart is the gate for startTaskAgent. A fixed task that fails is refused. A flexible task is moved to the
// recommended machine when one can host its directory (its plan row records the reroute); when no machine can, it is
// refused too. The direction cap cannot be fixed by moving machines, so it refuses either policy. The returned release
// is idempotent and must run once the agent is linked into its todo or the start has failed for good — not when the
// session.start RPC returns — so the slot stays counted through the metrics/ledger gap.
func (s *Service) admitTaskStart(ctx context.Context, t *PlanTask) (func(), error) {
	return s.placeStart(ctx, t, placementPlan)
}

// reroutePlanTask moves t to alt and records the trail, the same fields healthyPlace writes.
func (s *Service) reroutePlanTask(ctx context.Context, t *PlanTask, from, alt Device, reason string) {
	if p := placementOf(ctx); p != nil {
		p.ReasonKey = "lowest_load"
		p.Headroom = s.machineHeadroom(alt.ID)
	}
	note := i18n.T(s.lang(ctx), "assistant-tasks.admission_reroute", i18n.Args{
		"from": firstNonEmpty(from.Name, from.ID), "to": firstNonEmpty(alt.Name, alt.ID), "reason": reason})
	if t.Reroute == nil {
		t.Reroute = &PlanReroute{FromMachine: firstNonEmpty(from.Name, from.ID)}
	}
	reroute := *t.Reroute
	t.Reroute = &reroute
	t.Reroute.ToMachine = firstNonEmpty(alt.Name, alt.ID)
	t.Reroute.Reason = note
	if t.scratchWorkspace() {
		t.Machine, t.Cwd, t.WorkspaceResolved = alt.ID, "", nil
	} else {
		t.Machine, t.Cwd = alt.ID, s.rerouteCwd(ctx, *t, from, alt)
	}
	t.noteWhy(note)
}

// admissionDeniedError marks a refusal made by the admission gate (machine resources or direction capacity), as
// against a launcher or shell failure. A plan task that hits one is queued and retried by the admission queue loop
// instead of being failed (task_queue.go, #6909); an agent_start tool call still returns it to the caller directly.
type admissionDeniedError struct {
	// msg is the user-facing admission_refused sentence for the request's language.
	msg *i18n.Message
	// reason is the specific gate line (load, memory, process or direction cap) the task is waiting on.
	reason *i18n.Message
	// recommended is the ID of the healthy computer named in msg, if one was found.
	recommended string
}

func (e *admissionDeniedError) Error() string { return e.msg.Error() }
func (e *admissionDeniedError) Unwrap() error { return e.msg }

// isAdmissionDenied reports whether err is (or wraps) an admission-gate refusal.
func isAdmissionDenied(err error) bool {
	var denied *admissionDeniedError
	return errors.As(err, &denied)
}

// admissionRefused words a fixed-policy denial, naming the least-loaded compatible alternative when one exists, and
// records one structured log line so a blocked dispatch is visible in the hub log without reading the todo ledger. The
// line carries only the machine id, the direction id (empty for an agent_start check), the reason's stable i18n key and
// its numeric args; the user-facing sentence stays in the returned error.
func (s *Service) admissionRefused(ctx context.Context, task *PlanTask, direction, launcher string, reason *i18n.Message) error {
	machineID := ""
	if task != nil {
		machineID = task.Machine
	}
	if p := placementOf(ctx); p != nil && reason != nil {
		p.ReasonKey = reason.Key
		p.violation(machineID, reason)
	}
	if reason != nil {
		s.logf("admission: refused: machine=%s direction=%s reason=%s args=%v", machineID, direction, reason.Key, reason.Args)
	}
	machine := machineID
	if d, ok := s.device(ctx, machineID); ok {
		machine = firstNonEmpty(d.Name, machineID)
	}
	recommend, recommended := "", ""
	// Another computer frees no slot in a shared limit (launcher group or direction cap), so name none.
	if reason == nil || !admissionline.SharedLimit(reason) && (task == nil || !task.noRecommendation) {
		var suitable func(Device) bool
		if task != nil {
			ctx = placementrank.WithManifestConstraints(ctx, task.PlacementConstraints)
			from, _ := s.machineByName(ctx, machineID)
			suitable = func(alt Device) bool {
				if verdict, ok := s.currentPlacementMachineVerdict(alt.ID, s.placementNow()); ok && verdict.Level == placementMachineVerdictBlocked && task.placementForceReason() == "" {
					return false
				}
				return s.admissionRerouteCompatible(ctx, *task, from, alt, launcher)
			}
		} else {
			admCfg := s.admissionSettings(ctx)
			suitable = func(alt Device) bool {
				return len(admissionline.DedicatedCapabilitiesFor(admCfg, alt.ID, s.canonical)) == 0
			}
		}
		if alt, ok := s.recommendMachine(ctx, machineID, suitable); ok {
			recommended = alt.ID
			if p := placementOf(ctx); p != nil {
				p.Recommendation = alt.ID
			}
			recommend = i18n.T(s.lang(ctx), "assistant-tasks.admission_recommend", i18n.Args{
				"machine": firstNonEmpty(alt.Name, alt.ID)})
		}
	}
	return &admissionDeniedError{
		msg: admissionline.Message("assistant-tasks.admission_refused", i18n.Args{
			"machine": machine, "reason": reason.Text(s.lang(ctx)), "recommend": recommend}),
		reason: reason, recommended: recommended,
	}
}

// checkAgentStart is the agent_start tool's machine-level and launcher-group check without a claim: run it before the
// phone confirmation card so the user is never asked to approve a start that will be refused. launcher is the one the
// start runs (startLauncher already applied).
func (s *Service) checkAgentStart(ctx context.Context, machineID, launcher string) error {
	return s.checkAgentStartInPool(ctx, machineID, launcher, "")
}

func (s *Service) checkAgentStartInPool(ctx context.Context, machineID, launcher, pool string) error {
	_, err := s.placeStart(ctx, &PlanTask{Machine: machineID, Launcher: launcher, Pool: pool}, placementPreflight)
	return err
}

// admitAgentStart re-checks the (possibly rerouted) target and atomically reserves its machine slot. The release runs
// when the tool call ends, after the start attempt. A full launcher group refuses it at once: a tool call cannot wait in the admission queue.
func (s *Service) admitAgentStart(ctx context.Context, machineID, launcher string) (func(), error) {
	return s.admitAgentStartInPool(ctx, machineID, launcher, "")
}

func (s *Service) admitAgentStartInPool(ctx context.Context, machineID, launcher, pool string) (func(), error) {
	return s.placeStart(ctx, &PlanTask{Machine: machineID, Launcher: launcher, Pool: pool}, placementReserve)
}

// claimIfAllowed evaluates every line against the current claims and, only when they all pass, reserves one slot on
// the machine and direction in the SAME critical section. This is the atomic check-and-claim: no two concurrent starts
// can both read the pre-admit counts and both take the final slot. The machine facts come from the devices manager's
// in-memory snapshots (no node RPC or lock cycle back into this package), so reading them under admission.mu cannot
// stall; only the claim maps are mutable shared state, and every mutation is here.
func (s *Service) claimIfAllowed(ctx context.Context, machineID, direction string, lim admissionLimits) (func(), *i18n.Message) {
	release := func() {}
	s.admission.mu.Lock()
	defer s.admission.mu.Unlock()
	if violation := s.placementViolationLocked(placementOf(ctx), machineID, direction, lim); violation != nil {
		return release, violation
	}
	if s.admission.machineClaims == nil {
		s.admission.machineClaims = map[string]int{}
	}
	if s.admission.directionClaims == nil {
		s.admission.directionClaims = map[string]int{}
	}
	if s.admission.groupClaims == nil {
		s.admission.groupClaims = map[string]int{}
	}
	s.admission.machineClaims[machineID]++
	if lim.Dynamic == admissionline.DynamicSlotsOn || lim.SessionMemoryBytes() != nil {
		s.admission.reservations.NoteBytes(machineID, loadadmit.SessionBudget(lim.Workload, lim.SessionMemoryBytes()), time.Now())
	}
	if direction != "" {
		s.admission.directionClaims[direction]++
	}
	claimedGroups := admissionline.ClaimNames(lim.Groups)
	for _, group := range claimedGroups {
		s.admission.groupClaims[group]++
	}
	var done bool
	return func() {
		s.admission.mu.Lock()
		defer s.admission.mu.Unlock()
		if done { // idempotent: link and failure paths can both run
			return
		}
		done = true
		if s.admission.machineClaims[machineID] > 0 {
			s.admission.machineClaims[machineID]--
		}
		if direction != "" && s.admission.directionClaims[direction] > 0 {
			s.admission.directionClaims[direction]--
		}
		for _, group := range claimedGroups {
			if s.admission.groupClaims[group] > 0 {
				s.admission.groupClaims[group]--
			}
		}
	}, nil
}

func (s *Service) placementViolation(ctx context.Context, machine, direction string, lim admissionLimits) *i18n.Message {
	s.admission.mu.Lock()
	defer s.admission.mu.Unlock()
	return s.placementViolationLocked(placementOf(ctx), machine, direction, lim)
}

// placementViolationLocked runs the same lines for a reservation and a report. The
// first refusal still determines the queue and the error seen by the caller.
func (s *Service) placementViolationLocked(p *placement, machine, direction string, lim admissionLimits) *i18n.Message {
	first := s.groupViolationLocked(lim)
	p.violation(machine, first)
	if why := s.machineViolationWith(p, machine, lim, s.admission.machineClaims[machine]); first == nil {
		first = why
	}
	if direction != "" && lim.DirectionCap > 0 {
		running := s.directionCountLocked(direction) + s.admission.directionClaims[direction]
		if running >= lim.DirectionCap {
			why := admissionline.Message("assistant-tasks.admission_direction_full", i18n.Args{"running": running, "limit": lim.DirectionCap})
			p.violation(machine, why)
			if first == nil {
				first = why
			}
		}
	}
	return first
}

// admissionGroupFullKey is the refusal of a full launcher group. The admission queue waits it out without a time
// limit (task_queue.go): a shared pool that is full is expected to free up, and nothing else can be done meanwhile.
const admissionGroupFullKey = "assistant-tasks.admission_launcher_group_full"

// groupViolation is the launcher-group line against the claims held right now, WITHOUT taking a claim.
func (s *Service) groupViolation(lim admissionLimits) *i18n.Message {
	if len(lim.Groups) == 0 {
		return nil
	}
	s.admission.mu.Lock()
	defer s.admission.mu.Unlock()
	return s.groupViolationLocked(lim)
}

// groupViolationLocked is groupViolation for a caller holding admission.mu.
func (s *Service) groupViolationLocked(lim admissionLimits) *i18n.Message {
	for _, g := range lim.Groups {
		if g.Cap() <= 0 {
			continue
		}
		if running := s.groupCountLocked(g) + s.admission.groupClaims[g.Name()]; running >= g.Cap() {
			return admissionline.Message(admissionGroupFullKey, i18n.Args{"group": g.Name(), "running": running, "limit": g.Cap()})
		}
	}
	return nil
}

// taskDirection resolves the direction (supervising conversation) a plan task's running agents count against: its
// todo's stored ledger, else the plan task's own supervisor. "" means the direction cannot be established and the
// direction cap is not evaluated for this start.
func (s *Service) taskDirection(ctx context.Context, t *PlanTask) string {
	if t.TodoID != "" {
		if todo, ok := s.todoNow(t.TodoID); ok && todo.Supervision != nil && todo.Supervision.Supervisor != "" {
			return todo.Supervision.Supervisor
		}
	}
	return t.Supervisor
}

// directionCountLocked is the ledger part of a direction's in-flight count: open tasks of the direction whose linked
// execution Agent is actually working a turn in the fleet's latest session snapshot. A task that is parked, waiting
// for the owner's decision, or finished and held short of live keeps its agent linked but idle, so it occupies no
// direction slot, and neither does an agent whose session is not working. It only reads the todo book (its RLock),
// never the admission lock, so it is safe to call while admission.mu is held. The fleet snapshot is read after the
// todo lock is released, so this never nests the fleet lock under the todo lock.
func (s *Service) directionCountLocked(direction string) int {
	type linkedAgent struct{ machine, session string }
	var candidates []linkedAgent
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t.DoneAt != nil || t.Cancelled() || t.Supervision == nil || t.Supervision.Supervisor != direction {
			continue
		}
		if directionIdle(t) {
			continue
		}
		for _, a := range t.Agents {
			if a.active() {
				candidates = append(candidates, linkedAgent{a.MachineID, a.SessionID})
				break // one slot per task, however many agents it links
			}
		}
	}
	s.todos.mu.RUnlock()
	n := 0
	for _, a := range candidates {
		if s.seenWorking(a.machine, a.session) {
			n++
		}
	}
	return n
}

// groupCountLocked counts open non-idle tasks with a working linked Agent matching g's scope (every computer when
// unscoped, or member computers when machine-scoped). Each task counts once; the fleet snapshot is read after
// releasing the todo read lock.
func (s *Service) groupCountLocked(g admissionline.GroupCap) int {
	m := g.Matcher(s.canonical)
	if m.Empty() {
		return 0
	}
	type linkedAgent struct{ machine, session string }
	var tasks [][]linkedAgent
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t.DoneAt != nil || t.Cancelled() || directionIdle(t) {
			continue
		}
		var agents []linkedAgent
		for _, a := range t.Agents {
			if a.active() {
				agents = append(agents, linkedAgent{a.MachineID, a.SessionID})
			}
		}
		if len(agents) > 0 {
			tasks = append(tasks, agents)
		}
	}
	s.todos.mu.RUnlock()
	n := 0
	for _, agents := range tasks {
		for _, a := range agents {
			if canon := s.canonical(a.machine); m.AllowsMachine(canon) {
				if row := s.fleetPrevious(canon)[a.session]; row.Status == proto.StatusWorking && m.AllowsLauncher(row.Launcher) {
					n++
					break // one slot per task
				}
			}
		}
	}
	return n
}

// groupInFlight counts a launcher group's running tasks plus starts admitted but not linked yet (tests, diagnostics).
func (s *Service) groupInFlight(g models.LauncherGroup) int {
	s.admission.mu.Lock()
	defer s.admission.mu.Unlock()
	return s.groupCountLocked(admissionline.GroupCapOf(g)) + s.admission.groupClaims[g.Name]
}

// directionIdle says an open task's linked agent is not consuming a direction slot: parked tasks, tasks waiting for
// the owner to decide (a needs_user review or the done judge's owner wait), and tasks whose work is finished and held
// short of live (stopped at a PR, merged but not deployed, or deployed off by default).
func directionIdle(t *Todo) bool {
	if v := t.Supervision; v != nil {
		if v.parking() != nil || v.State == reviewNeedsUser || v.Waits != nil {
			return true
		}
	}
	return t.Delivery != nil && t.Delivery.held()
}

// directionInFlight counts a direction's linked active agents plus starts admitted but not linked yet. Used by tests
// and diagnostics; the hot admit path calls directionCountLocked directly while holding the admission lock.
func (s *Service) directionInFlight(ctx context.Context, direction string) int {
	s.admission.mu.Lock()
	claims := s.admission.directionClaims[direction]
	s.admission.mu.Unlock()
	return s.directionCountLocked(direction) + claims
}

// humanBytes renders a byte size with binary units for the denial sentences (admissionline.HumanBytes).
var humanBytes = admissionline.HumanBytes

// ---- persona_settings: read and change assistant.admission with the phone approval card ----

// getAdmission renders the whole admission setting for persona_settings (the code defaults fill every nil field, so
// the reader always sees the effective lines).
func (s *Service) getAdmission(ctx context.Context) (string, error) {
	v, err := s.readAdmissionSettings(ctx)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// setAdmission replaces the admission setting after the user approves the change card. A half-filled document is
// valid: every pointer field nil means "keep the code default", direction_cap zero means unlimited, and other explicit
// non-positive lines are refused.
func (s *Service) setAdmission(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var in AdmissionSettings
	if err := json.Unmarshal(v, &in); err != nil {
		return nil, fmt.Errorf("value must be an AdmissionSettings JSON object: %v", err)
	}
	if err := admissionline.ValidateSettings(in); err != nil {
		return nil, err
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	was, err := s.readAdmissionSettings(ctx)
	if err != nil {
		return nil, err
	}
	in.Revision = was.Revision // compare the lines, not the document revision
	before, _ := json.Marshal(was)
	after, _ := json.Marshal(in)
	if bytes.Equal(before, after) {
		return &ownChange{summary: "assistant.admission did not change"}, nil
	}
	cfg := s.settings(ctx)
	machines := s.machineApprovalNames(ctx, slices.Concat(slices.Collect(maps.Keys(was.Machines)), slices.Collect(maps.Keys(in.Machines)), slices.Collect(maps.Keys(was.ExternalSignals)), slices.Collect(maps.Keys(in.ExternalSignals))))
	directions := s.directionApprovalNames(ctx, cfg, slices.Collect(maps.Keys(was.DirectionCapByDirection)), slices.Collect(maps.Keys(in.DirectionCapByDirection)))
	projects, _ := s.projectNames(ctx, append(slices.Collect(maps.Keys(was.DirectionCapByProject)), slices.Collect(maps.Keys(in.DirectionCapByProject))...)...)
	cardText := func(l i18n.Lang) string {
		return admissionline.NamedChangeCard(l, was, in, cfg.MachineID, machines, directions, projects)
	}
	applyFn := func(ctx context.Context) (string, error) {
		saved, err := s.compareAdmissionSetting(ctx, was.Revision, in)
		if err != nil {
			return "", err
		}
		if !saved {
			return "", fmt.Errorf("%w: assistant.admission changed while the card was open; read it again", approvalops.ErrStale)
		}
		return "assistant.admission updated; the next execution-agent start uses the new lines.", nil
	}
	return &ownChange{
		preview: &settingChangePreview{
			before: settings.RedactJSONForPreview(before),
			after:  settings.RedactJSONForPreview(after),
		},
		proposalDigest: settingProposalDigest(admissionSettingsKey, "set", string(before), string(after)),
		cardText:       cardText,
		cardDiff: func(l i18n.Lang) *settings.CardDiff {
			title, note, _ := strings.Cut(cardText(l), "\n")
			return settings.NewCardDiff(l, []settings.CardDiffGroup{{Title: title, Note: note}})
		},
		apply:      applyFn,
		reversible: &reversibleSetting{before: before, after: after, customSave: applyFn},
	}, nil
}

// compareAdmissionSetting writes in with the revision expected+1 and refreshes the cache when the write won, so
// concurrent stale reads cannot overwrite the approved lines and the next start sees them at once.
func (s *Service) compareAdmissionSetting(ctx context.Context, expected int64, in AdmissionSettings) (bool, error) {
	cas, ok := s.store().(interface {
		CompareSetting(context.Context, string, int64, any) (bool, error)
	})
	if !ok {
		return false, errors.New("the store cannot compare settings")
	}
	in.Revision = expected + 1
	saved, err := cas.CompareSetting(ctx, admissionSettingsKey, expected, in)
	if err != nil {
		return false, err
	}
	if !saved {
		return false, nil
	}
	cp := in
	s.admission.mu.Lock()
	s.admission.gen++
	s.admission.cached, s.admission.at = &cp, time.Now()
	s.admission.mu.Unlock()
	s.wakePendingPlacement()
	return true, nil
}

// ---- the admission settings API (admissionapi) ----

// admissionAPIHost is admissionapi.Host over the running manager: the cached setting with each computer's effective
// lines, and the compare-and-set write.
type admissionAPIHost struct{ s *Service }

func (h admissionAPIHost) AdmissionView(ctx context.Context) (assistantwire.AdmissionView, error) {
	cfg, err := h.s.readAdmissionSettings(ctx)
	if err != nil {
		return assistantwire.AdmissionView{}, err
	}
	return h.s.admissionView(ctx, cfg), nil
}

func (h admissionAPIHost) SaveAdmission(ctx context.Context, expected int64, raw json.RawMessage) (assistantwire.AdmissionView, error) {
	var in AdmissionSettings
	if err := json.Unmarshal(raw, &in); err != nil {
		return assistantwire.AdmissionView{}, fmt.Errorf("%w: %v", admissionapi.ErrValidation, err)
	}
	if err := admissionline.ValidateSettings(in); err != nil {
		return assistantwire.AdmissionView{}, fmt.Errorf("%w: %v", admissionapi.ErrValidation, err)
	}
	saved, err := h.s.compareAdmissionSetting(ctx, expected, in)
	if err != nil {
		return assistantwire.AdmissionView{}, err
	}
	if !saved {
		return assistantwire.AdmissionView{}, admissionapi.ErrConflict
	}
	cfg, err := h.s.readAdmissionSettings(ctx)
	if err != nil {
		return assistantwire.AdmissionView{}, err
	}
	return h.s.admissionView(ctx, cfg), nil
}

// admissionView is GET's answer: the stored document with its revision, the built-in defaults and each computer's
// effective lines at the scheduler's clock.
func (s *Service) admissionView(ctx context.Context, cfg AdmissionSettings) assistantwire.AdmissionView {
	out := assistantwire.AdmissionView{
		Revision: cfg.Revision,
		Settings: cfg,
		Defaults: admissionline.DefaultAdmissionDefaults(),
		Machines: []assistantwire.AdmissionMachineView{},
	}
	now, loc := s.placementNow(), s.location(ctx)
	for _, d := range s.devices(ctx) {
		osName, nodeTimezone, isHub := s.admissionMachineFacts(ctx, d.ID)
		eff := admissionline.EffectiveLimits(cfg, d.ID, osName, isHub, nodeTimezone, now, loc)
		out.Machines = append(out.Machines, admissionline.MachineView(d.ID, d.Name, osName, isHub, eff,
			admissionline.DedicatedCapabilitiesFor(cfg, d.ID, s.canonical)))
	}
	return out
}
