package tui

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Only a task's run (TaskExecution tells the last input's kind, the origin every one's) and the background supervisor
// are Persona's as a whole. The owner writes in the other supervising roles, so there the sender decides.
func inputManaged(st record.View) bool {
	return st.TaskID() != "" || st.TaskExecution() || st.Origin() == "task" || st.SupervisionRole() == assistantwire.SupervisionRoleBackground
}

// originInbox is the session origin for the user's Inbox; the node root keeps the same wire literal.
const originInbox = "inbox"

const retryAfter = 10 * time.Minute

// cooldown is the process-wide fallback cooldown shared by the start rule and input recovery wait. It lives with the
// owner; the node root holds no TUI mutable state.
var cooldown = &tuisubmit.Cooldown{}

// Cooldown exposes the shared cooldown to the root testkit that resets it between cases.
func Cooldown() *tuisubmit.Cooldown { return cooldown }

// Wanted says whether a Claude start for these options runs interactive Claude Code, and when it was asked for but
// does not, why (shown in the execution report).
func Wanted(interactive, guest, spare bool, roundAnchor, mode string) (bool, string) {
	switch {
	case !interactive || guest || spare || roundAnchor != "":
		return false, ""
	case mode == "plan":
		return false, ""
	case runtime.GOOS == "windows":
		return false, "interactive Claude Code needs tmux, which this computer (Windows) does not have"
	}
	if reason, cooling := cooldown.Reason(time.Now()); cooling {
		return false, reason
	}
	return true, ""
}

// StartModes are the permission mode and effort a conversation's interactive process starts in: what
// Process.SyncSettings would set by control request on a print-mode one. savedEffort is the effort modesOf reports;
// rawEffort is the configured setting read under the node's lock.
func StartModes(mode, savedEffort, rawEffort string, execution modelswitch.Execution) (string, string) {
	effort := savedEffort
	if rawEffort == effortAuto {
		effort = effortAuto
	}
	if execution.UseEffort {
		effort = execution.Effort
	}
	return nodekit.ComparableMode(mode), effort
}

// EffortStale says p is interactive Claude Code started at another effort than the conversation's now, so the next
// idle message resumes it in a new process (an interactive one takes no apply_flag_settings).
func EffortStale(p *nodeassistant.Process, savedEffort, rawEffort string, execution modelswitch.Execution) bool {
	if p.StartedWith().Agent != "claude" || !p.Interactive() {
		return false
	}
	_, effort := StartModes(p.ID(), savedEffort, rawEffort, execution)
	return p.EffortNeedsRestart(effort)
}

// InputPath is where a session's owner input journal lives ("" when the data dir or id is invalid).
func InputPath(dir, id string) string {
	if dir == "" || !nodeclient.ValidSessionID(id) {
		return ""
	}
	return filepath.Join(dir, "claude-inputs", id+".json")
}

// StopInputs marks a session's inputs stopped at the current time.
func StopInputs(dir, id string) error {
	return tuisubmit.StopInputs(InputPath(dir, id), time.Now())
}

// OwnerInput returns the client message id of a message a person's own app sent for p, or "" when it is not the
// owner's to recover (a task, supervision, guest, round, visitor, inbox origin or a slash command). st is the
// session record the node read under its own lock.
func OwnerInput(ctx context.Context, p *nodeassistant.Process, text string, st record.View) string {
	id, _ := ctx.Value(ownerInputKey{}).(string)
	if id == "" || p.StartedWith().Round || p.StartedWith().Guest || p.StartedWith().Visitor || p.Origin() == originInbox || strings.HasPrefix(strings.TrimSpace(text), "/") {
		return ""
	}
	if inputManaged(st) {
		return ""
	}
	return id
}

// RecoveryHost is the single narrow port the recovery owner needs from the node. It has no options: each method is
// one node capability the owner cannot own itself (logging, notification, peer reports, exit-error recording, the
// stop-loss gate, and the admitted restart that ends in a local process).
type RecoveryHost interface {
	Logf(format string, args ...any)
	NotifySoon()
	ReportModelInput(ctx context.Context, proof devicewire.ModelInputReport) error
	// RememberDeliveryUnknown records a delivery-unknown notice for session. When lookupCurrent is true and p is nil
	// (an unconfirmed delivery receipt), the host resolves the session's current process; when lookupCurrent is false
	// (a background damaged-journal warning), p is forwarded as-is so a stale warning never attaches to a replacement.
	RememberDeliveryUnknown(session, message string, p *nodeassistant.Process, lookupCurrent bool)
	WaitReady(ctx context.Context) error
	// RestartForPendingInput runs the hub model decision, fail-closed attestation, admission and local-process
	// lookup for a pending-input restart. ok is false when the decision or admission did not start one.
	RestartForPendingInput(ctx context.Context, id string) (p *nodeassistant.Process, ok bool)
}

// Owner owns interactive-start fallback bookkeeping and input-journal recovery for one node's data directory/state.
type Owner struct {
	dir   string
	state *record.Store
	host  RecoveryHost
}

// New builds the owner with the node's data dir, record store and narrow recovery host.
func New(dir string, state *record.Store, host RecoveryHost) *Owner {
	return &Owner{dir: dir, state: state, host: host}
}

func (o *Owner) inputPath(id string) string { return InputPath(o.dir, id) }

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// FellBack records that p's bridge runs claude -p because its interactive Claude Code did not start: in the log, in
// p's execution report, and for the next starts (the cooldown).
func (o *Owner) FellBack(p *nodeassistant.Process, reason string) {
	if reason == "" {
		reason = "interactive Claude Code did not start"
	}
	p.PrintsBecause(reason)
	cooldown.Hold(reason, time.Now().Add(retryAfter))
	o.host.Logf("assistant %s: interactive Claude Code did not start (%s): running claude -p instead; interactive starts are tried again after %s",
		shortID(p.ID()), reason, retryAfter)
	o.host.NotifySoon()
}

// ScheduleReports queues a session's input-delivery reports on the node connection's serve context.
func ScheduleReports(serveCtx context.Context, session string) {
	if serveCtx != nil {
		tuisubmit.ScheduleInputReport(serveCtx, session)
	}
}

// PassInputs: the owner's message goes into a process that tracks none (print mode, a round, Codex). What waited
// before it is not replayed after it. parentCtx is the node's detached background context for the settle goroutine;
// serveCtx carries the active connection's immediate report-wake channel.
func (o *Owner) PassInputs(ctx, parentCtx, serveCtx context.Context, p *nodeassistant.Process) {
	path := o.inputPath(p.ID())
	if ctx.Value(ownerInputKey{}) == nil || p.StartedWith().InputJournal != "" || !tuisubmit.HasInputs(path) {
		return
	}
	if err := tuisubmit.PassInputs(path, time.Now()); err != nil {
		o.host.Logf("assistant %s: could not settle pending messages: %v", shortID(p.ID()), err)
	}
	go o.settleInputs(nodekit.StartContext(parentCtx), serveCtx, p.ID())
}

// settleInputs reports what became of a session's messages and says whether any waits for a new process.
func (o *Owner) settleInputs(ctx, serveCtx context.Context, id string) bool {
	waiting, settled, quarantined, ok := tuisubmit.RecoverSession(ctx, o.inputPath(id))
	if quarantined {
		o.warnRecovery(id, nil)
	}
	if settled {
		ScheduleReports(serveCtx, id)
	}
	return waiting && ok // else a resident bridge may still own it
}

// RecoverAfterConfig replays every input journal once the assistant configuration is ready. It is one of the two
// background recovery goroutine entries the node keeps.
func (o *Owner) RecoverAfterConfig(ctx, parentCtx, serveCtx context.Context, configReady <-chan struct{}) {
	if o.dir == "" {
		return
	}
	if configReady != nil {
		select {
		case <-configReady:
		case <-ctx.Done():
			return
		}
	}
	tuisubmit.ForEachInputJournal(ctx, filepath.Join(o.dir, "claude-inputs"), func(id string) {
		o.Recover(ctx, parentCtx, serveCtx, id)
	})
}

// Recover settles one session's pending inputs and, when they wait for a process and a start is allowed, asks the
// node host to restart the conversation and hands them to it. Waiting and restart use a bounded timeout context;
// asynchronous post-restart settlement keeps parentCtx and wakes reports on serveCtx.
func (o *Owner) Recover(ctx, parentCtx, serveCtx context.Context, id string) {
	ctx = nodekit.StartContext(ctx)
	path := o.inputPath(id)
	if ctx.Err() != nil || !tuisubmit.HasInputs(path) {
		return
	}
	st, known := o.state.Get(id)
	if !known || st.SegmentRetired() || st.Visitor() || st.Origin() == originInbox || inputManaged(st) {
		return
	}
	if st.StopCause().UserStopped() && st.StopCauseAt() > 0 { // a stop that wrote no mark: at its own time, never now
		_ = tuisubmit.StopInputs(path, time.Unix(0, st.StopCauseAt()))
	}
	if !o.settleInputs(ctx, serveCtx, id) {
		return
	}
	if left := cooldown.Left(time.Now()); left > 0 { // a print-mode start now would replay nothing
		select {
		case <-time.After(left):
			o.Recover(ctx, parentCtx, serveCtx, id)
		case <-ctx.Done():
		}
		return
	}
	waitCtx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	if err := o.host.WaitReady(waitCtx); err != nil {
		return
	}
	p, ok := o.host.RestartForPendingInput(waitCtx, id)
	if !ok {
		return
	}
	if p != nil && p.StartedWith().InputJournal == "" && !p.StartedWith().Round { // a print-mode process replays nothing
		o.PassInputs(context.WithValue(ctx, ownerInputKey{}, ""), parentCtx, serveCtx, p)
	}
}

// RetryReports sends every journal's pending model-input reports to the manager. It is the second background recovery
// goroutine entry the node keeps.
func (o *Owner) RetryReports(ctx context.Context) {
	if o.dir == "" {
		return
	}
	tuisubmit.RunInputReports(ctx, filepath.Join(o.dir, "claude-inputs"),
		func(ctx context.Context, proof devicewire.ModelInputReport) error {
			return o.host.ReportModelInput(ctx, proof)
		}, o.noteReport)
}

func (o *Owner) noteReport(session string, unconfirmed bool, err error) {
	if err != nil {
		o.host.Logf("assistant %s: could not report pending message outcomes: %v", shortID(session), err)
	}
	if unconfirmed {
		o.host.RememberDeliveryUnknown(session, i18n.T(i18n.Default, "hub-send.model_input_unconfirmed"), nil, true)
		o.host.NotifySoon()
	}
}

// WarnRecovery records that a session's pending input journal could not be recovered and the delivery is unknown.
func (o *Owner) WarnRecovery(session string, p *nodeassistant.Process) {
	o.warnRecovery(session, p)
}

func (o *Owner) warnRecovery(session string, p *nodeassistant.Process) {
	o.host.RememberDeliveryUnknown(session, i18n.T(i18n.Default, "hub-send.model_input_recovery_unavailable"), p, false)
	o.host.NotifySoon()
}
