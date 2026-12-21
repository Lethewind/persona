package reconcile

import (
	"context"
	"maps"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	EnvConversationReconcileMode         = "PERSONA_CONVERSATION_RECONCILE_MODE"
	EnvConversationReconcileStuckAfter   = "PERSONA_CONVERSATION_RECONCILE_STUCK_AFTER"
	MethodSessionQueueSendNow            = "session.queue.send_now"
	ReasonMissingResumeKeyReviewRequired = "missing_resume_key_review_required"
	DefaultPatrolStuckAfter              = 5 * time.Minute
	MinPatrolStuckAfter                  = time.Minute
	MaxPatrolStuckAfter                  = 6 * time.Hour
	DefaultPatrolCooldown                = 2 * time.Minute
	defaultPatrolLogGap                  = 5 * time.Minute
)

type PatrolMode struct{ code string }
type PatrolAnomaly struct{ code string }

var (
	PatrolObserve                = PatrolMode{code: "observe"}
	PatrolEnforce                = PatrolMode{code: "enforce"}
	PatrolOff                    = PatrolMode{code: "off"}
	AnomalyStuckRuntimeQueue     = PatrolAnomaly{code: "stuck_runtime_queue"}
	AnomalyStuckManagerQueue     = PatrolAnomaly{code: "stuck_manager_queue"}
	AnomalyViewConflict          = PatrolAnomaly{code: "view_conflict"}
	AnomalyMissingResumeKeyQueue = PatrolAnomaly{code: "missing_resume_key_queue"}
)

func (m PatrolMode) String() string {
	if m.code == "" {
		return PatrolObserve.code
	}
	return m.code
}
func (a PatrolAnomaly) String() string { return a.code }

func ParsePatrolMode(raw string) PatrolMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case PatrolEnforce.code:
		return PatrolEnforce
	case PatrolOff.code:
		return PatrolOff
	default:
		return PatrolObserve
	}
}

func ParsePatrolStuckAfter(raw string) time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(raw)); err == nil && d > 0 {
		return min(max(d, MinPatrolStuckAfter), MaxPatrolStuckAfter)
	}
	return DefaultPatrolStuckAfter
}

// ConversationPatrolSource is the narrow 4-method seam used by ConversationPatrol.
type ConversationPatrolSource interface {
	ListPatrolSnapshots(ctx context.Context) ([]ConversationPatrolSnapshot, bool)
	DrainConversation(ctx context.Context, machine, conv string) bool
	SendQueuedNow(ctx context.Context, machine, conv string) error
	Logf(format string, args ...any)
}

// PatrolManagerQueueStats summarizes one conversation's durable manager queue for patrol safety checks.
type PatrolManagerQueueStats struct {
	count           int
	oldest          time.Time
	hasInDoubt      bool
	hasUnsafe       bool
	supervisionOnly bool
}

func NewPatrolManagerQueueStats(count int, oldest time.Time, hasInDoubt, hasUnsafe, supervisionOnly bool) PatrolManagerQueueStats {
	return PatrolManagerQueueStats{
		count:           max(0, count),
		oldest:          oldest,
		hasInDoubt:      hasInDoubt,
		hasUnsafe:       hasUnsafe,
		supervisionOnly: count > 0 && supervisionOnly,
	}
}

func (s PatrolManagerQueueStats) Count() int            { return s.count }
func (s PatrolManagerQueueStats) Oldest() time.Time     { return s.oldest }
func (s PatrolManagerQueueStats) HasInDoubt() bool      { return s.hasInDoubt }
func (s PatrolManagerQueueStats) HasUnsafe() bool       { return s.hasUnsafe }
func (s PatrolManagerQueueStats) SupervisionOnly() bool { return s.supervisionOnly }

type ConversationPatrolSnapshot struct {
	machine, conv                                                                     string
	row                                                                               proto.Session
	oldestManagerQueued, runtimeQueuedSince                                           time.Time
	managerQueued                                                                     int
	managerQueueKnown, hasPendingInteract, draining, logicalSwitchPending, userPaused bool
	hasInDoubt, hasUnsafeQueueItem, managerSupervisionOnly                            bool
	isInboxOrGuest, missingResume                                                     bool
}

func NewConversationPatrolSnapshot(
	machine, conv string, row proto.Session, pendingInteract bool, mgr PatrolManagerQueueStats, managerQueueKnown bool, runtimeSince time.Time,
	draining, logicalSwitchPending, userPaused, isInboxOrGuest, missingResume bool,
) ConversationPatrolSnapshot {
	return ConversationPatrolSnapshot{
		machine: machine, conv: conv, row: row, hasPendingInteract: pendingInteract,
		managerQueued: max(0, mgr.count), managerQueueKnown: managerQueueKnown,
		oldestManagerQueued: mgr.oldest, runtimeQueuedSince: runtimeSince,
		draining: draining, logicalSwitchPending: logicalSwitchPending, userPaused: userPaused,
		hasInDoubt: mgr.hasInDoubt, hasUnsafeQueueItem: mgr.hasUnsafe,
		managerSupervisionOnly: mgr.count > 0 && mgr.supervisionOnly,
		isInboxOrGuest:         isInboxOrGuest, missingResume: missingResume,
	}
}

func InspectPatrolManagerQueue[M any](queue []M, metaOf func(M) WakeMeta, queuedAtOf func(M) time.Time) PatrolManagerQueueStats {
	var oldest time.Time
	hasInDoubt, hasUnsafe, supervisionOnly := false, false, len(queue) > 0
	for _, item := range queue {
		if at := queuedAtOf(item); !at.IsZero() && (oldest.IsZero() || at.Before(oldest)) {
			oldest = at
		}
		meta := metaOf(item)
		hasInDoubt = hasInDoubt || meta.InDoubt()
		hasUnsafe = hasUnsafe || !IsSafeAutoRecoverWake(meta)
		supervisionOnly = supervisionOnly && meta.tool == "supervise"
	}
	return PatrolManagerQueueStats{
		count:           len(queue),
		oldest:          oldest,
		hasInDoubt:      hasInDoubt,
		hasUnsafe:       hasUnsafe,
		supervisionOnly: supervisionOnly,
	}
}

type RecoverySafety struct {
	safe   bool
	reason string
}

func (r RecoverySafety) Safe() bool     { return r.safe }
func (r RecoverySafety) Reason() string { return r.reason }

func isOfflineOrPlaceholder(row proto.Session) bool {
	return row.LogicalPlaceholder || row.Status == proto.StatusOffline || row.State == proto.StateOffline
}

// classifyPureWakeRuntimeText fails closed unless text is a verified pure supervision digest,
// pure wake, or non-owner/non-card quiet task notice (never user prompts, owner-quoted/subscribed
// relays, routed internal cards, or scheduled routines), and reports whether it is a supervision item.
func classifyPureWakeRuntimeText(text string) (pure, supervision bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || prompts.UserAuthoredContext(trimmed) || strings.Contains(trimmed, "interaction_id=") {
		return false, false
	}
	src := prompts.ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: trimmed})
	if src != nil {
		if src.OwnerQuoted || src.OwnerSubscribed || src.Kind == proto.SourcePatrol {
			return false, false
		}
		if src.Kind != "" && src.Kind != proto.SourceSupervision && src.Kind != proto.SourceNotice && src.Kind != proto.SourceFollowup {
			return false, false
		}
	}
	in := prompts.ParseInjected(trimmed)
	if in == nil || prompts.IsRoutedCardInjected(in) {
		return false, false
	}
	isSupervision := src != nil && src.Kind == proto.SourceSupervision
	switch in.Kind {
	case proto.InjectedSystem:
		return in.State == "supervise", in.State == "supervise"
	case proto.InjectedFollowup:
		return in.State == "wake", in.State == "wake" && isSupervision
	case proto.InjectedTaskNotice:
		pure = in.State == "done" || in.State == "interrupted" || in.State == "failed"
		return pure, pure && isSupervision
	default:
		return false, false
	}
}

// IsPureWakeRuntimeText fails closed unless text is a verified pure supervision digest, pure wake,
// or non-owner/non-card quiet task notice (never user prompts, owner-quoted/subscribed relays,
// routed internal cards, or scheduled routines).
func IsPureWakeRuntimeText(text string) bool {
	pure, _ := classifyPureWakeRuntimeText(text)
	return pure
}

func isTransientSafetyReason(reason string) bool {
	switch reason {
	case "", "conversation_active", "conversation_recovering", "pending_interaction",
		"user_paused", "session_offline_or_placeholder", "relay_state_unknown", "supervision_hold":
		return true
	default:
		return false
	}
}

// ClassifyRecoverySafety enforces the Fail-Closed gate for enforce-mode automatic recovery.
func ClassifyRecoverySafety(snap ConversationPatrolSnapshot) RecoverySafety {
	return ClassifyRecoverySafetyAt(snap, time.Now().UTC())
}

// ClassifyRecoverySafetyAt enforces the Fail-Closed gate for enforce-mode automatic recovery at now.
func ClassifyRecoverySafetyAt(snap ConversationPatrolSnapshot, now time.Time) RecoverySafety {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	row := snap.row
	switch {
	case snap.missingResume:
		return RecoverySafety{reason: ReasonMissingResumeKeyReviewRequired}
	case isOfflineOrPlaceholder(row):
		return RecoverySafety{reason: "session_offline_or_placeholder"}
	case row.Status == proto.StatusBlocked || row.State == proto.StateNeedsYou || row.PendingInteractions > 0 || snap.hasPendingInteract:
		return RecoverySafety{reason: "pending_interaction"}
	case snap.userPaused:
		return RecoverySafety{reason: "user_paused"}
	case row.Status == proto.StatusWorking || row.Starting || todoruntime.BackgroundRunning(row) || row.Compaction.Running():
		return RecoverySafety{reason: "conversation_active"}
	case row.PendingSwitchValue() != nil || snap.logicalSwitchPending || snap.draining || logicalrow.HasPendingInput(&row):
		return RecoverySafety{reason: "conversation_recovering"}
	case !snap.managerQueueKnown:
		return RecoverySafety{reason: "relay_state_unknown"}
	case snap.isInboxOrGuest:
		return RecoverySafety{reason: "inbox_or_guest_conversation"}
	case snap.hasInDoubt || (row.Hierarchy != nil && len(row.Hierarchy.QueuedUnconfirmed) > 0):
		return RecoverySafety{reason: "in_doubt_delivery"}
	case snap.hasUnsafeQueueItem:
		return RecoverySafety{reason: "unsafe_queue_item"}
	}
	runtimeQueued := max(0, len(row.Queued)-int(row.QueuedRelayed))
	hasSupervision := false
	for i := 0; i < runtimeQueued && i < len(row.Queued); i++ {
		pure, supervision := classifyPureWakeRuntimeText(row.Queued[i])
		if !pure {
			return RecoverySafety{reason: "unsafe_runtime_queue_stuck"}
		}
		hasSupervision = hasSupervision || supervision
	}
	if (hasSupervision || (runtimeQueued == 0 && snap.managerSupervisionOnly)) && supervisequeue.HoldForSessionAt(&row, true, false, now) {
		return RecoverySafety{reason: "supervision_hold"}
	}
	return RecoverySafety{safe: true}
}

type PatrolReport struct {
	mode                                 PatrolMode
	scanned, recovered, blocked, skipped int
	anomalies                            map[string]int
}

func (r PatrolReport) Mode() PatrolMode                 { return r.mode }
func (r PatrolReport) Scanned() int                     { return r.scanned }
func (r PatrolReport) Recovered() int                   { return r.recovered }
func (r PatrolReport) Blocked() int                     { return r.blocked }
func (r PatrolReport) CooldownSkipped() int             { return r.skipped }
func (r PatrolReport) AnomalyCount(a PatrolAnomaly) int { return r.anomalies[a.code] }

// ConversationPatrol performs level-triggered reconciliation over conversation execution invariants.
type ConversationPatrol struct {
	src                                          ConversationPatrolSource
	mode                                         PatrolMode
	modeOverride, stuckOverride                  bool
	stuckAfter, cooldown, logGap                 time.Duration
	mu                                           sync.Mutex
	runtimeSince, managerSince, lastAct, lastLog map[string]time.Time
	blocked                                      map[string]string
	recovering                                   map[string]bool
}

func NewConversationPatrol(src ConversationPatrolSource) *ConversationPatrol {
	return &ConversationPatrol{
		src: src, mode: ParsePatrolMode(os.Getenv(EnvConversationReconcileMode)),
		stuckAfter: ParsePatrolStuckAfter(os.Getenv(EnvConversationReconcileStuckAfter)),
		cooldown:   DefaultPatrolCooldown, logGap: defaultPatrolLogGap,
		runtimeSince: map[string]time.Time{}, managerSince: map[string]time.Time{},
		lastAct: map[string]time.Time{}, lastLog: map[string]time.Time{},
		blocked: map[string]string{}, recovering: map[string]bool{},
	}
}

func (p *ConversationPatrol) Configure(mode PatrolMode, stuckAfter, cooldown time.Duration) *ConversationPatrol {
	p.mu.Lock()
	defer p.mu.Unlock()
	if mode.code != "" {
		p.mode, p.modeOverride = mode, true
	}
	if stuckAfter > 0 {
		p.stuckAfter, p.stuckOverride = min(max(stuckAfter, MinPatrolStuckAfter), MaxPatrolStuckAfter), true
	}
	if cooldown > 0 {
		p.cooldown = cooldown
	}
	return p
}

func (p *ConversationPatrol) modeLocked() PatrolMode {
	if p.modeOverride {
		return p.mode
	}
	return ParsePatrolMode(os.Getenv(EnvConversationReconcileMode))
}

func (p *ConversationPatrol) Mode() PatrolMode {
	if p == nil {
		return PatrolObserve
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.modeLocked()
}

func (p *ConversationPatrol) Status(conv string) (bool, string) {
	if p == nil || conv == "" {
		return false, ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.modeLocked() == PatrolOff {
		return false, ""
	}
	return p.recovering[conv], p.blocked[conv]
}

func (p *ConversationPatrol) logLimited(key string, now time.Time, format string, args ...any) {
	p.mu.Lock()
	emit := p.logGap <= 0 || p.lastLog[key].IsZero() || now.Sub(p.lastLog[key]) >= p.logGap
	if emit {
		p.lastLog[key] = now
	}
	p.mu.Unlock()
	if emit {
		p.src.Logf(format, args...)
	}
}

func (p *ConversationPatrol) observeSnap(snap ConversationPatrolSnapshot, now time.Time) (rtQ, mgrQ int, curRec bool, curBlocked string, rtSince, mgrSince time.Time) {
	conv := snap.conv
	rtQ = max(0, len(snap.row.Queued)-int(snap.row.QueuedRelayed))
	mgrQ = snap.managerQueued
	if !snap.managerQueueKnown {
		mgrQ = max(snap.managerQueued, int(snap.row.QueuedRelayed))
	}
	active := snap.row.Status == proto.StatusWorking || snap.row.Starting
	offline := isOfflineOrPlaceholder(snap.row)
	p.mu.Lock()
	defer p.mu.Unlock()
	if rtQ == 0 || active {
		delete(p.runtimeSince, conv)
		delete(p.blocked, conv)
	}
	if mgrQ == 0 || active {
		delete(p.managerSince, conv)
	}
	if offline {
		delete(p.runtimeSince, conv)
		delete(p.managerSince, conv)
		return rtQ, mgrQ, p.recovering[conv], p.blocked[conv], time.Time{}, time.Time{}
	}
	track := func(m map[string]time.Time, on bool, existing time.Time) time.Time {
		if !on {
			return time.Time{}
		}
		if !existing.IsZero() {
			return existing
		}
		if m[conv].IsZero() {
			m[conv] = now
		}
		return m[conv]
	}
	return rtQ, mgrQ, p.recovering[conv], p.blocked[conv],
		track(p.runtimeSince, rtQ > 0 && !active && !snap.userPaused, snap.runtimeQueuedSince),
		track(p.managerSince, mgrQ > 0 && rtQ == 0 && !snap.draining && !active && !snap.userPaused, snap.oldestManagerQueued)
}

// Sweep runs one level-triggered scan; observe mode (default) performs zero writes, send_now calls, deletes, or popups.
func (p *ConversationPatrol) Sweep(ctx context.Context, now time.Time) PatrolReport {
	if p == nil || p.src == nil {
		return PatrolReport{mode: PatrolOff}
	}
	mode := p.Mode()
	if mode == PatrolOff {
		p.mu.Lock()
		clear(p.blocked)
		clear(p.recovering)
		p.mu.Unlock()
		return PatrolReport{mode: PatrolOff}
	}
	p.mu.Lock()
	stuckAfter := p.stuckAfter
	if !p.stuckOverride {
		stuckAfter = ParsePatrolStuckAfter(os.Getenv(EnvConversationReconcileStuckAfter))
	}
	p.mu.Unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	snaps, complete := p.src.ListPatrolSnapshots(ctx)
	report, seen := PatrolReport{mode: mode, scanned: len(snaps), anomalies: map[string]int{}}, make(map[string]bool, len(snaps))
	record := func(conv string, a PatrolAnomaly, detail string) {
		report.anomalies[a.code]++
		p.logLimited(conv+"|"+a.code, now, "conversation reconcile [%s] %s anomaly=%s %s", mode.String(), conv, a.code, detail)
	}
	for _, snap := range snaps {
		conv := snap.conv
		if conv == "" {
			continue
		}
		seen[conv] = true
		rtQ, mgrQ, curRec, curBlocked, rtSince, mgrSince := p.observeSnap(snap, now)
		view := DeriveConversationState(NewConversationSignals(snap.row, snap.hasPendingInteract, mgrQ, snap.managerQueueKnown, snap.draining, snap.logicalSwitchPending, snap.userPaused, curRec, curBlocked))
		projIdle := snap.row.State == proto.StateIdle || snap.row.State == proto.StateUnread ||
			(snap.row.State == "" && (snap.row.Status == proto.StatusIdle || snap.row.Status == proto.StatusDone))
		if !isOfflineOrPlaceholder(snap.row) && projIdle && view.Reason() != "user_paused" &&
			(view.State() == StatePaused || view.State() == StateRecovering || view.State() == StateBlocked) {
			record(conv, AnomalyViewConflict, "projected="+snap.row.State+" derived="+view.State().String()+" reason="+view.Reason())
		}
		missingResume := rtQ > 0 && (snap.missingResume || curBlocked == ReasonMissingResumeKeyReviewRequired)
		stuckRT, stuckMgr := !rtSince.IsZero() && now.Sub(rtSince) >= stuckAfter, !mgrSince.IsZero() && now.Sub(mgrSince) >= stuckAfter
		if missingResume {
			record(conv, AnomalyMissingResumeKeyQueue, "runtime_queued_preserved=true")
		}
		if stuckRT {
			record(conv, AnomalyStuckRuntimeQueue, "age="+now.Sub(rtSince).Round(time.Second).String())
		}
		if stuckMgr {
			record(conv, AnomalyStuckManagerQueue, "age="+now.Sub(mgrSince).Round(time.Second).String())
		}
		if mode == PatrolEnforce && (missingResume || stuckRT || stuckMgr) {
			p.enforceOne(ctx, snap, now, missingResume, stuckRT, stuckMgr, &report, record)
		}
	}
	if complete {
		p.mu.Lock()
		maps.DeleteFunc(p.runtimeSince, func(k string, _ time.Time) bool { return !seen[k] })
		maps.DeleteFunc(p.managerSince, func(k string, _ time.Time) bool { return !seen[k] })
		maps.DeleteFunc(p.blocked, func(k string, _ string) bool { return !seen[k] })
		maps.DeleteFunc(p.lastAct, func(k string, _ time.Time) bool { return !seen[k] })
		maps.DeleteFunc(p.lastLog, func(k string, _ time.Time) bool {
			conv, _, _ := strings.Cut(k, "|")
			return !seen[conv]
		})
		p.mu.Unlock()
	}
	return report
}

func (p *ConversationPatrol) enforceOne(ctx context.Context, snap ConversationPatrolSnapshot, now time.Time, missingResume, stuckRT, stuckMgr bool, report *PatrolReport, record func(string, PatrolAnomaly, string)) {
	conv := snap.conv
	setBlocked := func(reason string) {
		p.mu.Lock()
		p.blocked[conv] = reason
		p.mu.Unlock()
	}
	if missingResume {
		setBlocked(ReasonMissingResumeKeyReviewRequired)
		report.blocked++
		return
	}
	if safety := ClassifyRecoverySafetyAt(snap, now); !safety.Safe() {
		// Only isolate unsafe runtime queues into p.blocked; never block manager-only queues where drainRelays owns delivery/reconciliation.
		if stuckRT {
			if r := safety.Reason(); !isTransientSafetyReason(r) {
				setBlocked(r)
			} else if r != "" {
				p.logLimited(conv+"|rt_hold", now, "conversation reconcile [enforce] %s hold stuck_runtime_queue recovery: %s", conv, r)
			}
		} else {
			p.logLimited(conv+"|mgr_unsafe", now, "conversation reconcile [enforce] %s skip stuck_manager_queue recovery: %s", conv, safety.Reason())
		}
		report.blocked++
		return
	}
	p.mu.Lock()
	cooling := !p.lastAct[conv].IsZero() && now.Sub(p.lastAct[conv]) < p.cooldown
	if !cooling {
		p.lastAct[conv] = now
		if stuckRT {
			p.recovering[conv] = true
		}
	}
	p.mu.Unlock()
	if cooling {
		report.skipped++
		return
	}
	finish := func(clearBlk bool, setBlk string, resetRT bool) {
		p.mu.Lock()
		delete(p.recovering, conv)
		if clearBlk {
			delete(p.blocked, conv)
		}
		if setBlk != "" {
			p.blocked[conv] = setBlk
		}
		if resetRT {
			p.runtimeSince[conv] = now
		}
		p.mu.Unlock()
	}
	if stuckRT {
		err := p.src.SendQueuedNow(ctx, snap.machine, conv)
		if err == nil {
			finish(true, "", true)
			report.recovered++
			p.src.Logf("conversation reconcile [enforce] %s recovered stuck_runtime_queue via %s", conv, MethodSessionQueueSendNow)
		} else if code, ok := supervisequeue.ErrorCode(err); ok && code == "queue_changed" {
			finish(false, ReasonMissingResumeKeyReviewRequired, false)
			record(conv, AnomalyMissingResumeKeyQueue, "send_now=queue_changed preserved=true")
			report.blocked++
		} else {
			finish(false, "", false)
			p.logLimited(conv+"|send_now_err", now, "conversation reconcile [enforce] %s %s failed: %v", conv, MethodSessionQueueSendNow, err)
		}
	} else if stuckMgr {
		ok := p.src.DrainConversation(ctx, snap.machine, conv)
		finish(ok, "", false)
		if ok {
			report.recovered++
			p.src.Logf("conversation reconcile [enforce] %s triggered drain for stuck_manager_queue", conv)
		}
	}
}
