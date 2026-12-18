package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autopull"
	"github.com/nwverse/persona/server/internal/assistant/instprep"
	"github.com/nwverse/persona/server/internal/assistant/selfcheck"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Read-only, fail-open 24h & 7d throughput metrics attached to GET /api/v1/assistant/self-check.
//
// Aggregates four observational signals from existing tables without adding storage or affecting
// SelfCheckReport.Actionable():
//   1. Token & turn throughput (machine_usage via db.UsageSpans; turns are model requests), split
//      deterministically by machine and engine.
//   2. Daytime vs nighttime turn and token share in the owner's timezone, aligned with configured
//      todos_v2_quiet_hours (falling back to 23:00-08:59 local when unset or invalid).
//   3. Concurrent active worker watermark (O(N log N) sweep-line over bounded session_work_events intervals +
//      5-minute worker state samples + decorated reachable live active workers when available).
//   4. Human interventions per 1,000 turns (NorthStarCards / ConfirmationCounts over total turns, safe 0 on zero turns).

const (
	selfCheckThroughputTopLimit = 16
	selfCheckThroughputDays     = 7
	selfCheckThroughputTimeout  = 8 * time.Second
	selfCheckWorkerOpenCap      = 2 * time.Hour
	selfCheckDefaultNightWindow = "23:00-08:59"
	selfCheckMethodFsStat       = "fs.stat"
	selfCheckMethodFileRead     = "file.read"
)

var selfCheckDefaultQuietWindow, _ = settings.ParseQuietHours("23:00-09:00")

var selfCheckWorkerEventKinds = []string{
	"sample",
	"resumed",
	"continued",
	"limit_continued",
	"woke",
	"triaged",
	"failed",
	"withdrawn",
}

type selfCheckUsageSpanStore interface {
	UsageSpans(ctx context.Context, bounds []time.Time, by db.UsageBy) ([]db.UsageSpan, error)
}

type selfCheckWorkEventStore interface {
	WorkEventsBetween(ctx context.Context, since, until time.Time, kinds []string) ([]db.WorkEvent, error)
}

type workerInterval struct {
	start time.Time
	end   time.Time
}

// collectSelfCheckThroughput gathers observational 24h and 7d throughput metrics anchored at until in loc.
// Strictly read-only, bounded by selfCheckThroughputTimeout, and fail-open: returns nil when ctx is canceled
// or no underlying database sub-source is available or succeeds (even when live Devices is configured).
func (s *Service) collectSelfCheckThroughput(
	ctx context.Context,
	until time.Time,
	loc *time.Location,
	prefetched7dCards []db.NorthStarCard,
	hasPrefetched7dCards bool,
) *assistantwire.SelfCheckThroughput {
	if ctx.Err() != nil {
		return nil
	}
	tctx, cancel := context.WithTimeout(ctx, selfCheckThroughputTimeout)
	defer cancel()

	if loc == nil {
		loc = time.UTC
	}
	// Truncate to Postgres timestamptz microsecond resolution so span boundaries and inclusive -1µs clamps
	// never collapse to duplicate timestamps when now has sub-microsecond nanoseconds.
	until = until.UTC().Truncate(time.Microsecond)
	win24hStart := until.Add(-24 * time.Hour)
	win7dStart := until.Add(-selfCheckThroughputDays * 24 * time.Hour)

	nightWindowLabel, nightWin := resolveSelfCheckNightWindow(selfCheckSettings(tctx, s))
	out := &assistantwire.SelfCheckThroughput{
		Timezone:    loc.String(),
		NightWindow: nightWindowLabel,
		ByMachine:   []assistantwire.SelfCheckMachineThroughput{},
		ByEngine:    []assistantwire.SelfCheckEngineThroughput{},
	}

	usageHasData, usageComplete := s.collectSelfCheckUsageThroughput(tctx, out, win7dStart, win24hStart, until, loc, nightWin)
	workersHistoryOK := s.collectSelfCheckWorkerConcurrency(tctx, out, win7dStart, win24hStart, until)
	interventionsOK := s.collectSelfCheckThroughputInterventions(tctx, out, win7dStart, win24hStart, until, prefetched7dCards, hasPrefetched7dCards)
	eff := collectSelfCheckEfficiency(tctx, s, win7dStart, win24hStart, until, out.TotalTokens7d, !usageComplete)
	effHasSignal := selfcheck.HasEfficiencySignal(eff)

	if !usageHasData && !workersHistoryOK && !interventionsOK && !effHasSignal {
		return nil
	}
	out.UsageUnknown = !usageComplete
	out.WorkersUnknown = !workersHistoryOK
	out.InterventionsUnknown = !interventionsOK
	out.Efficiency = eff

	if usageHasData && interventionsOK {
		out.InterventionsPer1kTurns24h = selfcheck.FiniteRatePer1k(out.HumanInterventions24h, out.TotalTurns24h)
		out.InterventionsPer1kTurns7d = selfcheck.FiniteRatePer1k(out.HumanInterventions7d, out.TotalTurns7d)
	}
	return out
}

// collectSelfCheckUsageThroughput queries machine_usage spans aligned to local clock hours so one bounded
// 7d read yields exact 24h/7d totals, per-machine/per-engine splits, and daytime/nighttime shares.
// Returns (hasData, complete): if UsageByMachine succeeds but UsageByAgent fails or ctx cancels, hasData is
// true (retaining totals and machine splits) while complete is false so UsageUnknown is set honestly.
func (s *Service) collectSelfCheckUsageThroughput(
	ctx context.Context,
	out *assistantwire.SelfCheckThroughput,
	win7dStart, win24hStart, until time.Time,
	loc *time.Location,
	nightWin settings.QuietWindow,
) (hasData, complete bool) {
	if ctx.Err() != nil {
		return false, false
	}
	uStore, ok := s.store().(selfCheckUsageSpanStore)
	if !ok {
		return false, false
	}
	bounds := buildThroughputUsageBoundsForWindow(win7dStart, win24hStart, until, loc, nightWin)
	if len(bounds) < 2 {
		return false, false
	}
	spanCount := len(bounds) - 1

	machineSpans, err := uStore.UsageSpans(ctx, bounds, db.UsageByMachine)
	if err != nil {
		s.logf("self_check: throughput usage by machine: %v", err)
		return false, false
	}
	if ctx.Err() != nil {
		return false, false
	}

	byMachine := map[string]*assistantwire.SelfCheckMachineThroughput{}
	for _, sp := range machineSpans {
		if sp.Span < 0 || sp.Span >= spanCount {
			continue
		}
		tok := spanTotalTokens(sp)
		turns := max(int64(sp.Requests), 0)
		if tok == 0 && turns == 0 {
			continue
		}
		spanStart := bounds[sp.Span]
		in24h := !spanStart.Before(win24hStart)
		day := !nightWin.Contains(spanStart.In(loc))

		out.TotalTokens7d += tok
		out.TotalTurns7d += turns
		if day {
			out.DayNight7d.DayTokens += tok
			out.DayNight7d.DayTurns += turns
		} else {
			out.DayNight7d.NightTokens += tok
			out.DayNight7d.NightTurns += turns
		}
		if in24h {
			out.TotalTokens24h += tok
			out.TotalTurns24h += turns
			if day {
				out.DayNight24h.DayTokens += tok
				out.DayNight24h.DayTurns += turns
			} else {
				out.DayNight24h.NightTokens += tok
				out.DayNight24h.NightTurns += turns
			}
		}

		machineKey := selfcheck.NormalizeMachineID(sp.Machine)
		entry := byMachine[machineKey]
		if entry == nil {
			machineName := ""
			if machineKey != "" && machineKey != "unknown" {
				if m, ok := s.fleetMachine(machineKey); ok {
					machineName = strings.TrimSpace(m.Name)
				}
			}
			entry = &assistantwire.SelfCheckMachineThroughput{
				MachineID:   wireids.MachineID(machineKey),
				MachineName: machineName,
			}
			byMachine[machineKey] = entry
		}
		entry.Tokens7d += tok
		entry.Turns7d += turns
		if in24h {
			entry.Tokens24h += tok
			entry.Turns24h += turns
		}
	}

	out.AvgDailyTokens7d = out.TotalTokens7d / selfCheckThroughputDays
	selfcheck.FinalizeDayNightSplit(&out.DayNight24h)
	selfcheck.FinalizeDayNightSplit(&out.DayNight7d)

	machines := make([]assistantwire.SelfCheckMachineThroughput, 0, len(byMachine))
	for _, entry := range byMachine {
		machines = append(machines, *entry)
	}
	slices.SortFunc(machines, func(a, b assistantwire.SelfCheckMachineThroughput) int {
		return cmp.Or(
			cmp.Compare(b.Tokens7d, a.Tokens7d),
			cmp.Compare(b.Tokens24h, a.Tokens24h),
			strings.Compare(string(a.MachineID), string(b.MachineID)),
		)
	})
	if len(machines) > selfCheckThroughputTopLimit {
		machines = machines[:selfCheckThroughputTopLimit]
	}
	out.ByMachine = machines

	if ctx.Err() != nil {
		return true, false
	}
	agentSpans, err := uStore.UsageSpans(ctx, bounds, db.UsageByAgent)
	if err != nil {
		s.logf("self_check: throughput usage by engine: %v", err)
		return true, false
	}
	if ctx.Err() != nil {
		return true, false
	}
	byEngine := map[string]*assistantwire.SelfCheckEngineThroughput{}
	for _, sp := range agentSpans {
		if sp.Span < 0 || sp.Span >= spanCount {
			continue
		}
		tok := spanTotalTokens(sp)
		turns := max(int64(sp.Requests), 0)
		if tok == 0 && turns == 0 {
			continue
		}
		in24h := !bounds[sp.Span].Before(win24hStart)
		engine := selfcheck.NormalizeEngine(sp.Agent)
		entry := byEngine[engine]
		if entry == nil {
			entry = &assistantwire.SelfCheckEngineThroughput{Engine: engine}
			byEngine[engine] = entry
		}
		entry.Tokens7d += tok
		entry.Turns7d += turns
		if in24h {
			entry.Tokens24h += tok
			entry.Turns24h += turns
		}
	}
	engines := make([]assistantwire.SelfCheckEngineThroughput, 0, len(byEngine))
	for _, entry := range byEngine {
		engines = append(engines, *entry)
	}
	slices.SortFunc(engines, func(a, b assistantwire.SelfCheckEngineThroughput) int {
		return cmp.Or(
			cmp.Compare(b.Tokens7d, a.Tokens7d),
			cmp.Compare(b.Tokens24h, a.Tokens24h),
			strings.Compare(a.Engine, b.Engine),
		)
	})
	if len(engines) > selfCheckThroughputTopLimit {
		engines = engines[:selfCheckThroughputTopLimit]
	}
	out.ByEngine = engines
	return true, true
}

// collectSelfCheckWorkerConcurrency computes 24h & 7d peak concurrent active workers from session_work_events
// and reads the live instantaneous active worker count from reachable fleet machines. Returns true ONLY when
// historical work-events could be read (decoupled from live Devices presence so DB errors are never masked).
func (s *Service) collectSelfCheckWorkerConcurrency(
	ctx context.Context,
	out *assistantwire.SelfCheckThroughput,
	win7dStart, win24hStart, until time.Time,
) bool {
	if ctx.Err() != nil {
		return false
	}
	if currentActive, liveOK := s.currentActiveWorkers(ctx); liveOK {
		out.CurrentActiveWorkers = currentActive
	}

	evStore, ok := s.store().(selfCheckWorkEventStore)
	if !ok {
		return false
	}
	queryStart := win7dStart.Add(-selfCheckWorkerOpenCap)
	inclusiveUntil := selfcheck.InclusiveUntil(queryStart, until)
	events, err := evStore.WorkEventsBetween(ctx, queryStart, inclusiveUntil, selfCheckWorkerEventKinds)
	if err != nil {
		s.logf("self_check: throughput work events: %v", err)
		return false
	}
	if ctx.Err() != nil {
		return false
	}

	intervals := buildWorkerIntervals(events, until)
	sweepPeak24h := peakConcurrentIntervals(intervals, win24hStart, until)
	sweepPeak7d := peakConcurrentIntervals(intervals, win7dStart, until)

	var samplePeak24h, samplePeak7d int
	for _, e := range events {
		if e.Kind != "sample" || e.At.Before(win7dStart) || !e.At.Before(until) {
			continue
		}
		w := selfcheck.WorkEventInt(e.Detail, proto.StateWorking)
		if w > samplePeak7d {
			samplePeak7d = w
		}
		if !e.At.Before(win24hStart) && w > samplePeak24h {
			samplePeak24h = w
		}
	}

	out.PeakConcurrentWorkers24h = max(sweepPeak24h, samplePeak24h, out.CurrentActiveWorkers)
	out.PeakConcurrentWorkers7d = max(sweepPeak7d, samplePeak7d, out.PeakConcurrentWorkers24h)
	return true
}

func (s *Service) collectSelfCheckThroughputInterventions(
	ctx context.Context,
	out *assistantwire.SelfCheckThroughput,
	win7dStart, win24hStart, until time.Time,
	prefetched7dCards []db.NorthStarCard,
	hasPrefetched7dCards bool,
) bool {
	if ctx.Err() != nil {
		return false
	}
	countCards := func(cards []db.NorthStarCard) {
		for _, c := range cards {
			if probeDir(c.Cwd) || c.UserNotifiedAt == nil {
				continue
			}
			at := *c.UserNotifiedAt
			if at.Before(win7dStart) || !at.Before(until) {
				continue
			}
			out.HumanInterventions7d++
			if !at.Before(win24hStart) {
				out.HumanInterventions24h++
			}
		}
	}
	if hasPrefetched7dCards {
		countCards(prefetched7dCards)
		return true
	}

	st := s.store()
	inclusiveUntil := selfcheck.InclusiveUntil(win7dStart, until)

	if nsStore, ok := st.(northStarStore); ok {
		cards, err := nsStore.NorthStarCards(ctx, win7dStart, inclusiveUntil)
		if err != nil {
			s.logf("self_check: throughput north star cards: %v", err)
		} else if ctx.Err() == nil {
			countCards(cards)
			return true
		}
	}

	if ctx.Err() != nil {
		return false
	}
	confStore, ok := st.(confirmationStore)
	if !ok {
		return false
	}
	inclusiveUntil24h := selfcheck.InclusiveUntil(win24hStart, until)
	rows24h, err := confStore.ConfirmationCounts(ctx, win24hStart, inclusiveUntil24h)
	if err != nil {
		s.logf("self_check: throughput confirmation counts 24h: %v", err)
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	rows7d, err := confStore.ConfirmationCounts(ctx, win7dStart, inclusiveUntil)
	if err != nil {
		s.logf("self_check: throughput confirmation counts 7d: %v", err)
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	for _, r := range rows24h {
		out.HumanInterventions24h += max(r.UserNotified, 0)
	}
	for _, r := range rows7d {
		out.HumanInterventions7d += max(r.UserNotified, 0)
	}
	if out.HumanInterventions7d < out.HumanInterventions24h {
		out.HumanInterventions7d = out.HumanInterventions24h
	}
	return true
}

// currentActiveWorkers counts currently working non-assistant, non-hidden, non-archived agent sessions across
// reachable fleet machines using decorated s.listedSessions (aligning with sampleWork and machines_list.go).
func (s *Service) currentActiveWorkers(ctx context.Context) (count int, known bool) {
	if s.devs == nil || ctx.Err() != nil {
		return 0, false
	}
	seen := map[[2]string]bool{}
	for _, d := range s.devs.List() {
		if ctx.Err() != nil {
			break
		}
		if !d.Reachable {
			continue
		}
		if shown, ok := s.devs.Shown(d.ID); ok && !shown.Listed {
			continue
		}
		list, err := s.listedSessions(ctx, d.ID)
		if err != nil {
			s.logf("self_check: throughput listed sessions %s: %v", d.ID, err)
			continue
		}
		for _, c := range list {
			if c.HiddenByDirectory() || c.Assistant || c.Archived || c.State != proto.StateWorking {
				continue
			}
			k := [2]string{d.ID, c.SessionID}
			if !seen[k] {
				seen[k] = true
				count++
			}
		}
	}
	return count, true
}

// buildWorkerIntervals pairs per-session start and end work events into bounded, per-session non-overlapping
// intervals up to until. Every interval — both explicitly closed and unclosed — is capped at
// selfCheckWorkerOpenCap so a missed turn-end event (triage disabled, settle-window restart, or delayed
// withdrawn) can never fabricate multi-day synthetic concurrency spikes across the 7d or 24h windows.
func buildWorkerIntervals(events []db.WorkEvent, until time.Time) []workerInterval {
	if len(events) == 0 {
		return nil
	}
	ordered := events
	if !slices.IsSortedFunc(events, func(a, b db.WorkEvent) int { return a.At.Compare(b.At) }) {
		ordered = slices.Clone(events)
		slices.SortStableFunc(ordered, func(a, b db.WorkEvent) int { return a.At.Compare(b.At) })
	}

	open := map[[2]string]time.Time{}
	intervals := make([]workerInterval, 0, len(ordered)/2+1)
	emitBounded := func(start, end time.Time) {
		if capEnd := start.Add(selfCheckWorkerOpenCap); capEnd.Before(end) {
			end = capEnd
		}
		if end.After(until) {
			end = until
		}
		if start.Before(end) {
			intervals = append(intervals, workerInterval{start: start, end: end})
		}
	}

	for _, e := range ordered {
		if e.SessionID == "" {
			continue
		}
		key := [2]string{e.MachineID, e.SessionID}
		switch e.Kind {
		case "resumed", "continued", "limit_continued", "woke":
			if !e.At.Before(until) {
				continue
			}
			if prev, isOpen := open[key]; isOpen {
				if e.At.Sub(prev) > selfCheckWorkerOpenCap {
					emitBounded(prev, prev.Add(selfCheckWorkerOpenCap))
					open[key] = e.At
				}
			} else {
				open[key] = e.At
			}
		case "triaged", "failed":
			if prev, isOpen := open[key]; isOpen {
				emitBounded(prev, e.At)
				delete(open, key)
			}
		case "withdrawn":
			if by, _ := e.Detail["by"].(string); by == "gone" {
				if prev, isOpen := open[key]; isOpen {
					emitBounded(prev, e.At)
					delete(open, key)
				}
			}
		}
	}

	for _, start := range open {
		if !start.Before(until) {
			continue
		}
		emitBounded(start, until)
	}
	return intervals
}

// peakConcurrentIntervals delegates sweep-line concurrency calculation to assistant/selfcheck.
func peakConcurrentIntervals(intervals []workerInterval, winStart, winEnd time.Time) int {
	converted := make([]selfcheck.WorkerInterval, len(intervals))
	for i, iv := range intervals {
		converted[i] = selfcheck.NewWorkerInterval(iv.start, iv.end)
	}
	return selfcheck.PeakConcurrentIntervals(converted, winStart, winEnd)
}

// resolveSelfCheckNightWindow resolves the local night-window specification for day/night throughput
// classification from assistant.todos_v2_quiet_hours, falling back to 23:00-08:59 ([23:00, 09:00)) when unset or invalid.
func resolveSelfCheckNightWindow(cfg Settings) (string, settings.QuietWindow) {
	if qh := cfg.todosV2QuietHours(); qh != "" {
		if win, ok := settings.ParseQuietHours(qh); ok {
			return qh, win
		}
	}
	return selfCheckDefaultNightWindow, selfCheckDefaultQuietWindow
}

// buildThroughputUsageBoundsForWindow delegates span boundary generation (aligned to local hours
// and sub-hour night-window boundaries) to assistant/autopull.
func buildThroughputUsageBoundsForWindow(win7dStart, win24hStart, until time.Time, loc *time.Location, nightWin settings.QuietWindow) []time.Time {
	start, end := nightWin.Minutes()
	return autopull.BuildThroughputUsageBounds(win7dStart, win24hStart, until, loc, start, end)
}

func spanTotalTokens(sp db.UsageSpan) int64 {
	return max(sp.Input, 0) + max(sp.CacheWrite, 0) + max(sp.CacheRead, 0) + max(sp.Output, 0)
}

func isProbeTodo(t *Todo) bool {
	hasCwd := false
	for _, a := range t.Agents {
		if cwd := strings.TrimSpace(a.Cwd); cwd != "" {
			hasCwd = true
			if !probeDir(cwd) {
				return false
			}
		}
	}
	return hasCwd
}

func collectSelfCheckEfficiency(
	ctx context.Context,
	s *Service,
	win7dStart, win24hStart, until time.Time,
	totalTokens7d int64,
	usageUnknown bool,
) *assistantwire.SelfCheckEfficiency {
	if ctx.Err() != nil {
		return nil
	}
	if err := selfCheckLoadTodos(ctx, s); err != nil {
		s.logf("self_check: throughput efficiency load todos: %v", err)
		return &assistantwire.SelfCheckEfficiency{Unknown: true}
	}
	type indexedSample struct {
		todoID string
		sample selfcheck.TodoSample
	}
	s.todos.mu.RLock()
	entries := make([]indexedSample, 0, len(s.todos.todos))
	var repoQueryIDs []string
	for _, t := range s.todos.todos {
		if t == nil || t.isConcern() {
			continue
		}
		probe := isProbeTodo(t)
		sample := selfcheck.NewTodoSample(probe)
		extractPRs := false
		if t.DoneAt != nil && !t.DoneAt.IsZero() && !t.Cancelled() && t.DoneBy != db.DoneByCancelled && t.StartError == "" {
			sample = sample.WithCompleted(*t.DoneAt)
			extractPRs = !probe && !t.DoneAt.Before(win7dStart) && t.DoneAt.Before(until)
		}
		if t.Supervision != nil && t.Supervision.AutoReview != nil {
			ar := t.Supervision.AutoReview
			at := ar.StartedAt
			if ar.EndedAt != nil && !ar.EndedAt.IsZero() {
				at = *ar.EndedAt
			}
			rProbe := probeDir(ar.Cwd) || probeDir(ar.RepoRoot)
			rState := assistantwire.AutoReviewRunState(ar.State)
			sample = sample.WithAutoReview(at, rProbe, rState, ar.Outcome, ar.Blocking)
			if !extractPRs && !probe && !rProbe && !at.IsZero() && !at.Before(win7dStart) && at.Before(until) && selfcheck.IsValidTerminalReview(rState, ar.Outcome, ar.Blocking) {
				extractPRs = true
			}
		}
		if extractPRs {
			if t.ID != "" {
				repoQueryIDs = append(repoQueryIDs, t.ID)
			}
			urls := make([]string, 0, 2+len(t.PRs)+len(t.OtherPRs))
			urls = append(urls, t.PRURL)
			urls = append(urls, t.PRs...)
			if t.PRStatus != nil {
				urls = append(urls, t.PRStatus.URL)
			}
			for _, p := range t.OtherPRs {
				urls = append(urls, p.URL)
			}
			for _, a := range registeredDeliverables(*t) {
				urls = append(urls, a.URL)
			}
			texts := []string{t.Notes, t.DoneReason}
			if t.Check != nil {
				texts = append(texts, t.Check.Reason)
			}
			if t.Supervision != nil && t.Supervision.Progress != nil {
				p := t.Supervision.Progress
				texts = append(texts, p.Text, p.Detail)
				texts = append(texts, p.Evidence...)
			}
			sample = sample.WithURLs(urls...).WithTexts(texts...)
		}
		entries = append(entries, indexedSample{todoID: t.ID, sample: sample})
	}
	s.todos.mu.RUnlock()

	if len(repoQueryIDs) > 0 {
		if batchStore, ok := s.store().(todoRepositoryBatchStore); ok {
			if byTodo, err := batchStore.ListTodoRepositories(ctx, repoQueryIDs); err == nil {
				for i := range entries {
					for _, repo := range byTodo[entries[i].todoID] {
						for _, link := range repo.Links {
							if link.Role == repositorywire.LinkRoleReference {
								if link.CanonicalURL != "" {
									entries[i].sample = entries[i].sample.WithExcludedURLs(link.CanonicalURL)
								}
								continue
							}
							if link.Kind == "pull_request" {
								entries[i].sample = entries[i].sample.WithKnownPR(true)
							}
							if link.CanonicalURL != "" {
								entries[i].sample = entries[i].sample.WithURLs(link.CanonicalURL)
							}
						}
					}
				}
			}
		}
	}
	samples := make([]selfcheck.TodoSample, len(entries))
	for i := range entries {
		samples[i] = entries[i].sample
	}
	return selfcheck.ComputeEfficiency(samples, win7dStart, win24hStart, until, totalTokens7d, usageUnknown)
}

func collectSelfCheckInstructionBloat(ctx context.Context, s *Service) *assistantwire.SelfCheckInstructionBloat {
	if ctx.Err() != nil {
		return nil
	}
	cfg := selfCheckSettings(ctx, s)
	var assistantNotes string
	if cfg.Notes != nil {
		assistantNotes = strings.TrimSpace(*cfg.Notes)
	} else if s.hub != nil {
		assistantNotes = s.notes(ctx)
	}
	var (
		ids   []string
		names map[string]string
	)
	if s.hub != nil {
		ids, names = s.currentLeaders(ctx, cfg)
	} else {
		ids, names = s.currentLeadersNamed(ctx, cfg, nil, false)
	}
	inactiveSet := map[string]bool{}
	if s.hub != nil {
		if inactive, err := s.inactiveDirectionLeaders(ctx, ids); err == nil {
			for _, id := range inactive {
				inactiveSet[id] = true
			}
		}
	}
	var eng *kb.Engine
	if s.knowledge != nil && s.hub != nil {
		if e, err := s.knowledge.Get(ctx); err == nil {
			eng = e
		}
	}

	directionsUnknown := false
	var dirInputs []selfcheck.DirectionNoteInput
	var rawRepos []selfcheck.RepoTarget
	seenProjects := map[string]bool{}
	addProjectDirs := func(p *kb.Project, fallbackMachine string) {
		if p == nil {
			return
		}
		for _, rawDir := range p.Dirs {
			if m, dirPath, valid := autopull.ParseProjectDir(rawDir); valid {
				rawRepos = append(rawRepos, selfcheck.NewRepoTarget(cmp.Or(m, fallbackMachine), dirPath))
			}
		}
	}

	for _, id := range ids {
		if id == "" || id == cfg.Main || id == cfg.BackgroundSupervisor || inactiveSet[id] {
			continue
		}
		d, exists, loaded := s.directionSnapshot(ctx, id)
		if !loaded {
			directionsUnknown = true
			continue
		}
		if !exists || d.EndedAt != nil {
			continue
		}
		if d.Notes != "" {
			dirInputs = append(dirInputs, selfcheck.NewDirectionNoteInput(id, cmp.Or(strings.TrimSpace(names[id]), strings.TrimSpace(d.Name)), d.Notes))
		}
		if proj := strings.TrimSpace(d.Project); proj != "" && eng != nil {
			seenProjects[proj] = true
			if p := autopull.ResolveKBProject(eng, proj); p != nil {
				seenProjects[p.Slug] = true
				fallbackMachine := strings.TrimSpace(d.MachineID)
				if fallbackMachine == "" && s.hub != nil {
					fallbackMachine = s.directionMachine(ctx, cfg, id)
				}
				fallbackMachine = cmp.Or(fallbackMachine, cfg.MachineID)
				addProjectDirs(p, fallbackMachine)
			}
		}
	}
	if eng != nil {
		for _, p := range eng.Store.Projects() {
			if p == nil || seenProjects[p.Slug] || !settings.IsActiveProjectStatus(p.Status) {
				continue
			}
			addProjectDirs(p, cfg.MachineID)
		}
	}
	if bs, ok := s.store().(workspaceBoardStore); ok && bs != nil {
		if st, err := bs.WorkspaceBoard(ctx); err == nil {
			for _, c := range st.Cards {
				if !c.Archived && strings.TrimSpace(c.Cwd) != "" {
					if m, dirPath, valid := autopull.ParseProjectDir(c.Cwd); valid {
						rawRepos = append(rawRepos, selfcheck.NewRepoTarget(cmp.Or(m, s.effectiveBoardMachine(c.MachineID), cfg.MachineID), dirPath))
					}
				}
			}
		}
	}

	repos := selfcheck.DedupeRepoTargets(rawRepos, s.canonical, selfcheck.BloatMaxRepos)
	knownReachable := map[string]bool{}
	hasDeviceRoster := false
	if s.devs != nil {
		if devs := s.devs.List(); len(devs) > 0 {
			hasDeviceRoster = true
			for _, d := range devs {
				if d.ID != "" {
					knownReachable[s.canonical(d.ID)] = d.Reachable
				}
			}
		}
	}

	probe := func(pctx context.Context, machine, repoRoot string) ([]selfcheck.RepoFileMeasure, int) {
		if machine == "" {
			return nil, 1
		}
		if hasDeviceRoster {
			if reachable, known := knownReachable[s.canonical(machine)]; known && !reachable {
				return nil, 1
			}
		}
		callNode := func(method string, params, out any) error {
			if s.devs != nil && s.devs.Has(machine) {
				return s.nodeCall(pctx, machine, method, params, out)
			}
			if s.hub == nil {
				return ErrNoDevice
			}
			return s.call(pctx, machine, method, params, out)
		}
		paths := make([]string, len(selfcheck.InstructionFileNames))
		for i, name := range selfcheck.InstructionFileNames {
			paths[i] = selfcheck.JoinRepoPath(repoRoot, name)
		}
		var statRes struct {
			Stats []struct {
				Path string `json:"path"`
				Kind string `json:"kind"`
				Size int64  `json:"size"`
			} `json:"stats"`
		}
		if err := callNode(selfCheckMethodFsStat, map[string]any{"paths": paths}, &statRes); err != nil {
			return nil, 1
		}
		byPath := make(map[string]struct {
			kind string
			size int64
		}, len(statRes.Stats))
		for _, st := range statRes.Stats {
			byPath[st.Path] = struct {
				kind string
				size int64
			}{kind: st.Kind, size: st.Size}
		}
		var measures []selfcheck.RepoFileMeasure
		skipped := 0
		for i, name := range selfcheck.InstructionFileNames {
			st, ok := byPath[paths[i]]
			if !ok {
				skipped++
				continue
			}
			switch st.kind {
			case "missing":
				continue
			case "denied":
				skipped++
			case "file":
				if st.size <= 0 {
					measures = append(measures, selfcheck.NewRepoFileMeasure(name, 0, 0))
					continue
				}
				if st.size > selfcheck.BloatMaxReadBytes || pctx.Err() != nil {
					measures = append(measures, selfcheck.NewRepoFileMeasure(name, st.size, 0))
					continue
				}
				var fc struct {
					Size      int64  `json:"size"`
					Text      string `json:"text"`
					Truncated bool   `json:"truncated"`
				}
				if err := callNode(selfCheckMethodFileRead, map[string]any{"path": paths[i], "offset": 0, "stream": false}, &fc); err != nil {
					measures = append(measures, selfcheck.NewRepoFileMeasure(name, st.size, 0))
					continue
				}
				size := st.size
				if size <= 0 {
					size = max(fc.Size, int64(len(fc.Text)))
				}
				lines := 0
				if !fc.Truncated {
					_, lines = selfcheck.MeasureText(fc.Text)
				}
				measures = append(measures, selfcheck.NewRepoFileMeasure(name, size, lines))
			}
		}
		return measures, skipped
	}

	out := selfcheck.AuditInstructionBloat(ctx, assistantNotes, dirInputs, repos, directionsUnknown, probe)
	if s.hub != nil {
		var extPlugins struct {
			Instructions      string                                    `json:"instructions"`
			InstructionBlocks []assistantwire.ExtensionInstructionBlock `json:"instruction_blocks"`
		}
		if err := s.appCall(ctx, AppPlugins, PluginsAssistant, struct {
			Machine string `json:"machine_id"`
		}{Machine: cfg.MachineID}, &extPlugins); err == nil {
			selfcheck.AppendExtensionInstructionsBloat(out, instprep.EffectiveExtensionInstructionsText(cfg.ExtensionInstructionsMode, extPlugins.Instructions, extPlugins.InstructionBlocks))
		}
	}
	return out
}
