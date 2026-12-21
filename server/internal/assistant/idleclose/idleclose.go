// Package idleclose decides when an idle or completed Agent session may receive a guarded stop.
// It keeps the timing and safety rules independent from the hub's session inventory and storage.
//
//persona:layer library
package idleclose

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// DefaultIdleCloseHours is idle_close_hours when unset; 0 turns the ordinary idle tier off.
	DefaultIdleCloseHours = 12
	MaxIdleCloseHours     = 24 * 365
	// IdleStalledFactor: an open task untouched for this many idle times no longer protects its agents.
	IdleStalledFactor = 3
	// DefaultDoneCloseMinutes is done_close_minutes when unset; 0 turns the completed tier off.
	DefaultDoneCloseMinutes = 30
	MaxDoneCloseMinutes     = 24 * 365 * 60
)

// Tier names the rule that made a session eligible. The completed tier has a shorter grace, but bypasses recent
// open-to-do updates only when there is no open to-do or every bound to-do is an intentional decision wait.
const (
	TierIdle = "idle"
	TierDone = "done"
)

// TaskProtection is what the root knows about the session's open to-do. UserCheck is personal acceptance and always
// protects the Agent; touched only protects the ordinary idle tier while the to-do is active. Its zero value has no
// open-to-do protection.
type TaskProtection struct {
	open         bool
	touched      time.Time
	userCheck    bool
	decisionWait bool
	unknown      bool
}

// NewTaskProtection builds the root's to-do facts for Closeable.
func NewTaskProtection(open bool, touched time.Time, userCheck bool) TaskProtection {
	return TaskProtection{open: open, touched: touched, userCheck: userCheck}
}

// WithDecisionWait says every open to-do bound to the session is an intentional decision wait. It is the only open-to-do
// state that permits the completed tier to bypass the ordinary recent-update protection.
func (t TaskProtection) WithDecisionWait(waiting bool) TaskProtection {
	t.decisionWait = waiting
	return t
}

// WithUnknown marks unresolved active task ownership (e.g. a missing active index row) so both timing tiers fail closed.
func (t TaskProtection) WithUnknown(unknown bool) TaskProtection {
	t.unknown = unknown
	return t
}

// HasActiveOrUnknownTask reports any open, user-check, or missing-record task link protecting the session.
func (t TaskProtection) HasActiveOrUnknownTask() bool {
	return t.open || t.userCheck || t.unknown
}

// BlocksIdle reports task protections that veto even the long-idle stalled-task tier.
func (t TaskProtection) BlocksIdle() bool { return t.userCheck || t.unknown }

// Decision is the policy result. Its state stays private to satisfy the library-layer record rules; the accessors
// expose exactly what the caller logs and branches on.
type Decision struct {
	close bool
	tier  string
	quiet time.Duration
}

// ShouldClose reports whether the selected tier permits a guarded stop.
func (d Decision) ShouldClose() bool { return d.close }

// Tier is TierIdle or TierDone when ShouldClose is true.
func (d Decision) Tier() string { return d.tier }

// Quiet is the time since the later of the observation start and the session's last activity.
func (d Decision) Quiet() time.Duration { return d.quiet }

// IdleAfter resolves idle_close_hours. An unset or invalid stored value keeps the default.
func IdleAfter(hours *int) time.Duration {
	h := DefaultIdleCloseHours
	if hours != nil && *hours >= 0 && *hours <= MaxIdleCloseHours {
		h = *hours
	}
	return time.Duration(h) * time.Hour
}

// Guarded archive limits and audit vocabulary shared by the manager's idle-archive HTTP layer.
const (
	MinArchiveMinutes     = 1
	MaxArchiveMinutes     = 365 * 24 * 60
	MaxArchiveReasonRunes = 200

	CodeCloseOffline = "close_offline"

	OutcomeArchivedNotRunning = "archived_not_running"
	OutcomeArchivedOnly       = "archived_only"
	OutcomeAlreadyArchived    = "already_archived"
)

// TerminalGraceMinutes resolves the optional terminal-reclaim quiet window. Unset or invalid
// values keep the historical 30-minute default; the valid range is one minute through one day.
func TerminalGraceMinutes(stored *int) int {
	if stored != nil && *stored >= 1 && *stored <= 1440 {
		return *stored
	}
	return 30
}

// DoneAfter resolves done_close_minutes. An unset or invalid stored value keeps the default.
func DoneAfter(minutes *int) time.Duration {
	m := DefaultDoneCloseMinutes
	if minutes != nil && *minutes >= 0 && *minutes <= MaxDoneCloseMinutes {
		m = *minutes
	}
	return time.Duration(m) * time.Minute
}

// ValidDoneMinutes reports whether the settings write accepts a completed-tier delay.
func ValidDoneMinutes(minutes int) bool {
	return minutes >= 0 && minutes <= MaxDoneCloseMinutes
}

// HasDoneEvidence reports the two terminal display states plus the runtime's explicit completed work phase. The status
// alone is only a herdr unread marker: a viewed terminal changes done to idle, while triage/failure may leave Work nil.
func HasDoneEvidence(c proto.Session) bool {
	return (c.Status == proto.StatusDone || c.Status == proto.StatusIdle) &&
		c.Work != nil && c.Work.Phase == proto.WorkDone
}

// TodoGateFact is the pure state the root collected for one open to-do linked to a session. Its fields stay private
// under the library record rule; NewTodoGateFact is the only constructor.
type TodoGateFact struct {
	updatedAt    time.Time
	decisionWait bool
	userCheck    bool
}

// NewTodoGateFact builds one open-to-do fact.
func NewTodoGateFact(updatedAt time.Time, decisionWait, userCheck bool) TodoGateFact {
	return TodoGateFact{updatedAt: updatedAt, decisionWait: decisionWait, userCheck: userCheck}
}

// EvaluateTodoGate aggregates every open to-do linked to a session. waiting is true only when at least one fact
// exists and all of them are decision waits, or when there is no open to-do. A missing active index row fails closed.
// touched is the newest update, so ordinary idle protection can consider a second, recently active to-do.
func EvaluateTodoGate(facts []TodoGateFact, missingActive bool) (open bool, touched time.Time, userCheck, waiting bool) {
	waiting = true
	for _, f := range facts {
		open = true
		if f.updatedAt.After(touched) {
			touched = f.updatedAt
		}
		userCheck = userCheck || f.userCheck
		waiting = waiting && f.decisionWait
	}
	if missingActive {
		open, waiting = true, false
	}
	return
}

// EvaluateTodoGateProtection aggregates facts into a TaskProtection, preserving an explicit unknown-task veto on missingActive.
func EvaluateTodoGateProtection(facts []TodoGateFact, missingActive bool) TaskProtection {
	open, touched, userCheck, waiting := EvaluateTodoGate(facts, missingActive)
	return NewTaskProtection(open, touched, userCheck).WithDecisionWait(waiting).WithUnknown(missingActive)
}

// Closeable applies the work-state and to-do protections before the ordinary and completed timing rules.
// The caller still applies owner activity, App viewers, node refusals and the node's own final guard.
func Closeable(c proto.Session, since, now time.Time, idle, done time.Duration, task TaskProtection) Decision {
	if task.userCheck || task.unknown {
		return Decision{}
	}
	if c.PaneID == "" && !RuntimeCanAutoRetire(c) {
		return Decision{}
	}
	if c.Work != nil && (c.Work.Phase == proto.WorkBlocked || !c.Work.WakeAt.IsZero()) {
		return Decision{}
	}
	if done > 0 && HasDoneEvidence(c) && (!task.open || task.decisionWait) && RetirableAfter(c, since, now, done) {
		return Decision{close: true, tier: TierDone, quiet: Quiet(c, since, now)}
	}
	if idle <= 0 {
		return Decision{}
	}
	if task.open && now.Sub(task.touched) < idle*IdleStalledFactor {
		return Decision{}
	}
	if !RetirableAfter(c, since, now, idle) {
		return Decision{}
	}
	return Decision{close: true, tier: TierIdle, quiet: Quiet(c, since, now)}
}

// Busy reports work that must finish before a quiet period can run. The root uses it to restart its in-memory
// observation clock when a busy session becomes idle, so a long background task does not get closed immediately
// after it ends merely because its old first-sighting time has expired.
func Busy(c proto.Session) bool {
	if c.Work != nil && (c.Work.Phase == proto.WorkBlocked || !c.Work.WakeAt.IsZero()) {
		return true
	}
	switch {
	case c.Status == proto.StatusWorking || c.Status == proto.StatusBlocked || c.Status == proto.StatusUnknown:
		return true
	case c.State == proto.StateWorking || c.State == proto.StateNeedsYou || c.PendingInteractions > 0 || c.AwaitsReply:
		return true
	}
	return HasUnfinishedWork(c)
}

// Quiet is how long the session has had no observed activity, counted from the later of since and UpdatedAt.
func Quiet(c proto.Session, since, now time.Time) time.Duration {
	last := since
	if c.UpdatedAt.After(last) {
		last = c.UpdatedAt
	}
	return now.Sub(last)
}

// RetirableAfter is the shared guarded-stop predicate for completed tasks, spawned agents and idle sweeps.
func RetirableAfter(s proto.Session, since, now time.Time, quiet time.Duration) bool {
	isRuntime := RuntimeCanClose(s)
	switch {
	case s.Assistant, s.Starting, !s.StartedByPersona, s.Archived:
		return false
	case !isRuntime && s.SourceKind != "":
		return false
	case s.Status == proto.StatusOffline || (!isRuntime && s.PaneID == ""):
		return false // not running: nothing to close
	case isRuntime && s.Status != proto.StatusIdle && s.Status != proto.StatusDone:
		return false // align with node runtimeCloseTarget (never loop on StatusInterrupted)
	case s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked || s.Status == proto.StatusUnknown:
		return false // working, waiting, or the engine cannot tell
	case s.State == proto.StateWorking || s.State == proto.StateNeedsYou || s.PendingInteractions > 0 || s.AwaitsReply:
		return false
	case s.Work != nil && (s.Work.Phase == proto.WorkBlocked || !s.Work.WakeAt.IsZero()):
		return false
	case HasUnfinishedWork(s):
		return false // more to come, or something it runs that the user may be using
	}
	// Only agents a node quits with Ctrl+C in their pane (node retire.go stoppable), or runtime-backed sessions with
	// an explicit close capability (session.retire close_terminal). agy quits in panes too (#11087).
	if !isRuntime && s.Agent != "" && s.Agent != "claude" && s.Agent != "codex" && s.Agent != "traex" && s.Agent != "agy" {
		return false
	}
	return Quiet(s, since, now) >= quiet
}

// HasPendingUndelivered reports held or waiting owner input on the row (matching logicalrow.HasPendingInput).
func HasPendingUndelivered(c proto.Session) bool {
	return c.Undelivered != nil && slices.ContainsFunc(*c.Undelivered, func(m proto.UndeliveredMessage) bool {
		return !m.Reason.Valid() || m.State == proto.UndeliveredWaiting
	})
}

// HasUnfinishedWork protects queued/undelivered input, loops, open ports and background agents, shells and workflows.
func HasUnfinishedWork(c proto.Session) bool {
	// An open port can still serve the user after the turn finishes. Keep that protection against automatic
	// retirement even for a daemon.
	if len(c.Queued) > 0 || HasPendingUndelivered(c) || c.Loop != nil || len(c.Ports) > 0 {
		return true
	}
	return todoruntime.BackgroundRunning(c)
}

// RuntimeCanClose reports whether c is a runtime-backed session with an explicit close capability.
func RuntimeCanClose(c proto.Session) bool {
	return c.SourceKind == proto.SourceRuntime &&
		!c.Assistant &&
		c.PaneID == "" &&
		c.Capabilities != nil &&
		!c.Capabilities.Terminal &&
		c.Capabilities.Close != nil && *c.Capabilities.Close
}

// RuntimeCanAutoRetire reports whether c is a non-pane runtime session whose close is explicitly reversible
// (suppressing the live row without archiving or blocking future sends), making it safe for automatic idle retirement.
func RuntimeCanAutoRetire(c proto.Session) bool {
	return RuntimeCanClose(c) && c.Capabilities.ReversibleClose
}

// Trackable reports whether an idle sweep should observe and consider c for retirement:
// either a running terminal pane or a non-pane runtime session that advertises reversible close.
func Trackable(c proto.Session) bool {
	return c.Status != proto.StatusOffline && (c.PaneID != "" || (RuntimeCanAutoRetire(c) && c.Status != proto.StatusInterrupted))
}

// SessionIDs returns c.SessionID followed by any unique non-empty conversation aliases.
func SessionIDs(c proto.Session) []string {
	out := make([]string, 0, 1+len(c.Aliases()))
	if c.SessionID != "" {
		out = append(out, c.SessionID)
	}
	for _, a := range c.Aliases() {
		if a != "" && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// SessionPinned reports whether machine/sessionID is protected by either fleet session pins ("machine/session")
// or pinned conversation references.
func SessionPinned(machine, sessionID string, fleetSessionPins []string, convPins []assistantwire.ConversationPin, sameMachine func(a, b string) bool) bool {
	if sessionID == "" {
		return false
	}
	matchMachine := func(m string) bool {
		if sameMachine != nil {
			return sameMachine(m, machine)
		}
		return m == machine
	}
	for _, ref := range fleetSessionPins {
		if m, sid, ok := strings.Cut(ref, "/"); ok && sid == sessionID && matchMachine(m) {
			return true
		}
	}
	for _, pin := range convPins {
		if string(pin.ConversationID) == sessionID && (pin.MachineID == "" || matchMachine(string(pin.MachineID))) {
			return true
		}
	}
	return false
}

// SessionOrAliasPinned checks SessionPinned across c.SessionID and every conversation alias of c.
func SessionOrAliasPinned(machine string, c proto.Session, fleetSessionPins []string, convPins []assistantwire.ConversationPin, sameMachine func(a, b string) bool) bool {
	for _, id := range SessionIDs(c) {
		if SessionPinned(machine, id, fleetSessionPins, convPins, sameMachine) {
			return true
		}
	}
	return false
}

// BlockedAtTaskStartup reports a never-started terminal pane blocked at its startup screen.
func BlockedAtTaskStartup(c proto.Session) bool {
	return c.StartedByPersona && !c.Assistant && c.SourceKind == "" && !c.Starting && c.PaneID != "" &&
		c.Status == proto.StatusBlocked && c.State != proto.StateWorking && c.UpdatedAt.IsZero() &&
		!c.BackgroundWorking && !c.BackgroundWaiting && !HasUnfinishedWork(c)
}

// RetireGuardedParams builds the node session.retire_guarded request payload for a non-pane reversible runtime session.
func RetireGuardedParams(c proto.Session, cause proto.StopCause) map[string]any {
	return map[string]any{
		"session_id": c.SessionID, "close_terminal": false, "runtime_only": true, "stop_cause": cause,
		"expected_rev": c.Rev, "has_expected_rev": true, "expected_updated_at": c.UpdatedAt,
	}
}

// MaxTime returns the later of a and b.
func MaxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// AnySessionID reports whether pred returns true for c.SessionID or any alias of c.
func AnySessionID(c proto.Session, pred func(sid string) bool) bool {
	return slices.ContainsFunc(SessionIDs(c), pred)
}

// AnySessionLive reports whether any session in list matches target (by canonical ID or alias) and is still live.
func AnySessionLive(list []proto.Session, target proto.Session) bool {
	want := SessionIDs(target)
	for i := range list {
		if sessionMatchesLive(list[i], want) {
			return true
		}
	}
	return false
}

// AnySessionLiveMap checks AnySessionLive over a session map keyed by ID.
func AnySessionLiveMap(byID map[string]proto.Session, target proto.Session) bool {
	want := SessionIDs(target)
	for _, row := range byID {
		if sessionMatchesLive(row, want) {
			return true
		}
	}
	return false
}

func sessionMatchesLive(row proto.Session, want []string) bool {
	if row.Status == proto.StatusOffline || (row.PaneID == "" && row.SourceKind != proto.SourceRuntime) {
		return false
	}
	for _, id := range SessionIDs(row) {
		if slices.Contains(want, id) {
			return true
		}
	}
	return false
}

// StepDoneSeen advances the observed done-task retirement state for one session row.
func StepDoneSeen(prevDone, prevRunning time.Time, prevStopped, prevResumed bool, done time.Time, c proto.Session, now time.Time, stopped bool) (outDone, outRunning time.Time, outStopped, outResumed bool) {
	outDone, outRunning, outStopped, outResumed = prevDone, prevRunning, prevStopped, prevResumed
	if !SameTaskCompletion(outDone, done) {
		outDone, outRunning, outStopped, outResumed = done, time.Time{}, false, false
	}
	outStopped = outStopped || stopped
	switch {
	case c.Starting:
	case c.Status == proto.StatusOffline || (!RuntimeCanClose(c) && c.PaneID == ""):
		outStopped, outRunning = true, time.Time{}
	default:
		if outStopped {
			outResumed = true
		}
		if outRunning.IsZero() {
			outRunning = now
		}
	}
	return outDone, outRunning, outStopped, outResumed
}

// RetiredCapabilities returns the read-only capabilities recorded when archiving a retired task session.
func RetiredCapabilities(prev *proto.SessionCapabilities, stopCause proto.StopCause, hasCause bool) *proto.SessionCapabilities {
	caps := &proto.SessionCapabilities{Read: true}
	if prev != nil {
		caps.Terminal = prev.Terminal
	}
	if hasCause {
		caps.StopCause = stopCause
	}
	return caps
}

// HeldForSession returns held owner messages indexed under c.SessionID or any of its conversation aliases.
func HeldForSession(held map[string][]proto.UndeliveredMessage, c proto.Session) []proto.UndeliveredMessage {
	if len(held) == 0 {
		return nil
	}
	var out []proto.UndeliveredMessage
	for _, sid := range SessionIDs(c) {
		if u := held[sid]; len(u) > 0 {
			if len(out) == 0 {
				out = u
			} else {
				out = append(slices.Clip(out), u...)
			}
		}
	}
	return out
}

// LatestSeenRunning advances since using any recorded running timestamp across c.SessionID and its aliases.
func LatestSeenRunning(since time.Time, c proto.Session, lookup func(sid string) time.Time) time.Time {
	for _, sid := range SessionIDs(c) {
		if t := lookup(sid); t.After(since) {
			since = t
		}
	}
	return since
}

// IsPaneNotFoundError reports whether an RPC error code/message denotes a missing Herdr pane.
func IsPaneNotFoundError(code, msg string) bool {
	if code != "" {
		return code == "pane_not_found"
	}
	return strings.HasPrefix(msg, "pane_not_found: ")
}

// DoneBook tracks per-(machine, session) in-memory completion timestamps.
type DoneBook struct {
	mu   sync.Mutex
	done map[[2]string]time.Time
}

func (b *DoneBook) Note(machine, session string, at time.Time) {
	if machine == "" || session == "" {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	b.mu.Lock()
	if b.done == nil {
		b.done = map[[2]string]time.Time{}
	}
	b.done[[2]string{machine, session}] = at
	b.mu.Unlock()
}

func (b *DoneBook) Clear(machine, session string) {
	if machine == "" || session == "" {
		return
	}
	b.mu.Lock()
	delete(b.done, [2]string{machine, session})
	b.mu.Unlock()
}

func (b *DoneBook) Get(machine, session string) (time.Time, bool) {
	b.mu.Lock()
	at, ok := b.done[[2]string{machine, session}]
	b.mu.Unlock()
	return at, ok
}

func (b *DoneBook) Prune(active map[[2]string]bool) {
	b.mu.Lock()
	for k := range b.done {
		if !active[k] {
			delete(b.done, k)
		}
	}
	b.mu.Unlock()
}

// SameTaskCompletion compares two completion timestamps at microsecond precision.
func SameTaskCompletion(a, b time.Time) bool {
	return a.Truncate(time.Microsecond).Equal(b.Truncate(time.Microsecond))
}

// StopBook records the task completion timestamp for which each linked agent was observed stopped.
type StopBook struct {
	completions map[string]time.Time
	dirty       bool
}

func (b *StopBook) Loaded() bool                      { return b.completions != nil }
func (b *StopBook) Dirty() bool                       { return b.dirty }
func (b *StopBook) ClearDirty()                       { b.dirty = false }
func (b *StopBook) Completions() map[string]time.Time { return b.completions }

func (b *StopBook) SetLoaded(completions map[string]time.Time) {
	if completions == nil {
		completions = map[string]time.Time{}
	}
	b.completions = completions
}

func (b *StopBook) Recorded(key string) time.Time { return b.completions[key] }

func (b *StopBook) Note(key string, doneAt time.Time) {
	doneAt = doneAt.Truncate(time.Microsecond)
	if !b.completions[key].Equal(doneAt) {
		b.completions[key] = doneAt
		b.dirty = true
	}
}

func (b *StopBook) Prune(current map[string]time.Time) {
	for key, recorded := range b.completions {
		if !SameTaskCompletion(recorded, current[key]) {
			delete(b.completions, key)
			b.dirty = true
		}
	}
}

// ForceCloseParams builds the session.close payload for force-archiving a confirmation-blocked session.
func ForceCloseParams(sid string, rev int64, ixIDs []string) map[string]any {
	params := map[string]any{"session_id": sid, "force": true}
	if rev > 0 {
		params["expected_rev"] = rev
	}
	if len(ixIDs) == 1 {
		params["interaction_id"] = ixIDs[0]
	} else if len(ixIDs) > 1 {
		params["interaction_ids"] = ixIDs
	}
	return params
}

// CancelResolution returns the non-approving cancellation resolution for a confirmation interaction kind.
func CancelResolution(kind string) (proto.Resolution, bool) {
	no := false
	switch kind {
	case proto.IxPermission:
		return proto.Resolution{Allow: &no}, true
	case proto.IxPlan:
		return proto.Resolution{Approve: &no}, true
	case proto.IxScreen:
		return proto.Resolution{Dismiss: true}, true
	default:
		return proto.Resolution{}, false
	}
}

// IsAntigravityDesktop reports whether row, raw, or sid identifies an Antigravity Desktop companion session.
func IsAntigravityDesktop(row, raw proto.Session, sid string) bool {
	return row.Agent == "antigravity-desktop" || raw.Agent == "antigravity-desktop" || strings.HasPrefix(sid, "desktop-agy-")
}

// CollectForceConfirmations filters pending interactions for (machineID, sid), reporting whether a non-confirmation
// question interaction blocks force-archive or whether no confirmations were captured.
func CollectForceConfirmations(pending []proto.Interaction, machineID, sid string) (ixIDs []string, hasQuestion bool) {
	for _, ix := range pending {
		if ix.MachineID != machineID || ix.SessionID != sid {
			continue
		}
		if ix.Kind != proto.IxPermission && ix.Kind != proto.IxPlan && ix.Kind != proto.IxScreen {
			return nil, true
		}
		if ix.ID != "" {
			ixIDs = append(ixIDs, ix.ID)
		}
	}
	return ixIDs, false
}

// CapturedIDSet builds a membership lookup map from confirmation interaction IDs.
func CapturedIDSet(ids []string) map[string]bool {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

// SeedIdleSeen computes the initial observation timestamp for an idle-close session row.
func SeedIdleSeen(prev time.Time, hasPrev, primed bool, updatedAt, now time.Time) time.Time {
	if hasPrev {
		return prev
	}
	if !primed && !updatedAt.IsZero() && updatedAt.Before(now) {
		return updatedAt
	}
	return now
}

// RetireCauseAndExclude derives the stop cause and optional excluded spawned todo ID from a retirement label.
func RetireCauseAndExclude(who string) (proto.StopCause, string) {
	cause := proto.StopTaskCompleted
	if who == "idle" {
		cause = proto.StopIdle
	}
	if e, ok := strings.CutPrefix(who, "spawned "); ok {
		return cause, e
	}
	return cause, ""
}

// ErrArchiveGenerationChanged signals that an agent archive record changed concurrently before automatic persistence.
var ErrArchiveGenerationChanged = errors.New("agent archive generation changed")

type expectedArchiveGenKey struct{}

// WithExpectedArchiveGen attaches an expected prior archive generation timestamp to ctx for CAS archive persistence.
func WithExpectedArchiveGen(ctx context.Context, expected time.Time) context.Context {
	return context.WithValue(ctx, expectedArchiveGenKey{}, expected)
}

// ExpectedArchiveGen extracts the expected prior archive generation timestamp from ctx, if any.
func ExpectedArchiveGen(ctx context.Context) (time.Time, bool) {
	if ctx == nil {
		return time.Time{}, false
	}
	v, ok := ctx.Value(expectedArchiveGenKey{}).(time.Time)
	return v, ok
}

type retirementTokenKey struct{}

// WithRetirementToken binds an opaque companion retirement token to ctx so automatic native archival cannot target a
// replacement profile or renewed session.
func WithRetirementToken(ctx context.Context, token string) context.Context {
	if token = strings.TrimSpace(token); token == "" {
		return ctx
	}
	return context.WithValue(ctx, retirementTokenKey{}, token)
}

// WithAutoArchiveGuard binds both an expected archive generation and optional retirement token to ctx.
func WithAutoArchiveGuard(ctx context.Context, expectGen time.Time, token string) context.Context {
	return WithRetirementToken(WithExpectedArchiveGen(ctx, expectGen), token)
}

// RetirementToken extracts any retirement token bound to ctx.
func RetirementToken(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(retirementTokenKey{}).(string)
	return v
}

// WatchVetoed reports whether a retirement watch context was cancelled by new activity while its parent context
// remained alive (excluding normal deadline expirations).
func WatchVetoed(parentErr, watchErr error) bool {
	return parentErr == nil && watchErr != nil && !errors.Is(watchErr, context.DeadlineExceeded)
}

// RequiresDesktopRetirementToken reports whether s is a non-pane Antigravity Desktop session whose automatic archive
// requires a companion-issued retirement token (checked from immutable identity, not stripped capabilities).
func RequiresDesktopRetirementToken(s proto.Session) bool {
	if s.Assistant || s.PaneID != "" {
		return false
	}
	lowID := strings.ToLower(strings.TrimSpace(s.SessionID))
	return s.Agent == "antigravity-desktop" || strings.HasPrefix(lowID, "desktop-agy-")
}

// RequiresRetirementToken reports whether automatic native archival for s requires an opaque companion retirement token.
func RequiresRetirementToken(s proto.Session, src *proto.ArchiveSource) bool {
	return src != nil && (src.Kind == proto.ArchiveSourceTaskRetired || src.Kind == proto.ArchiveSourceAutoClosed) &&
		RequiresDesktopRetirementToken(s)
}

// StopIfIdleParams constructs the guarded terminal retirement RPC payload.
func StopIfIdleParams(sessionID string, cause proto.StopCause, closeTerminal bool) map[string]any {
	params := map[string]any{"session_id": sessionID, "retire": true, "stop_cause": cause}
	if closeTerminal {
		params["close_terminal"] = true
	}
	return params
}

// StartupScreenCard reports whether an interaction is a plain, unclaimed, non-sensitive startup screen card.
func StartupScreenCard(ix proto.Interaction, claimed, hasPrepared bool) bool {
	return ix.Kind == proto.IxScreen && !ix.Private && !ix.Secret && len(ix.Fields) == 0 && !claimed && !hasPrepared
}
