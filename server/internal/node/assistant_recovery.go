package node

import (
	"context"
	"errors"
	"os"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A failed turn is recovered before its idle state reaches the manager and the scheduled-run watcher. What was tried and
// what comes next is the owner's (nodeassistant.Recoveries); the node sends it and says what came of it.

// recoveries is shared by every connection of a resident node and its keeper (#33387); callers hold n.mu.
func (n *Node) recoveries() *nodeassistant.Recoveries {
	if n.assistantState.recoveries == nil {
		n.assistantState.recoveries = nodeassistant.NewRecoveries() // hand-built node
	}
	return n.assistantState.recoveries
}

type assistantRecoveryContextKey struct{}

type assistantRecoveryCall struct {
	recovery *nodeassistant.Recovery
	restart  bool
}

var (
	errAssistantRecoveryCancelled = errors.New("assistant recovery superseded")
	errAssistantRecoveryTasks     = errors.New("assistant background tasks are running or not explicitly known to be empty")
)

func withAssistantRecovery(ctx context.Context, recovery *nodeassistant.Recovery, restart bool) context.Context {
	return context.WithValue(ctx, assistantRecoveryContextKey{}, assistantRecoveryCall{recovery: recovery, restart: restart})
}

func assistantRecoveryOf(ctx context.Context) (*nodeassistant.Recovery, bool) {
	call, _ := ctx.Value(assistantRecoveryContextKey{}).(assistantRecoveryCall)
	return call.recovery, call.restart
}

// noteAssistantRecoveryProcess follows the current process through a model replacement. During keeper handover it
// distinguishes a current result from a replaced process's late result; the latter must not overwrite pending work.
func (n *Node) noteAssistantRecoveryProcess(ctx context.Context, p *nodeassistant.Process) {
	recovery, _ := assistantRecoveryOf(ctx)
	if recovery == nil || p == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.recoveries().Follows(recovery, p)
}

// claudeResultKinds reads what the transcript says of the just-ended failed turn (transcript.claudeErrorKind): a result
// carries only text, a usage-limit text need not say "usage limit" (#3495), and not every such text is one (#3788). A turn
// Claude continues alone after the reset counts as a usage limit (typing would cancel it); a turn error brings
// assistantrecovery.RecordKind. Read fresh, not the list cache that holds a growing transcript's meta for seconds.
func (n *Node) claudeResultKinds(id string) []string {
	path := n.transcriptPath(id)
	if path == "" {
		return nil
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	f := readQuickMeta(path, st).turnErr
	return n.recoveryRecords().ResultKinds(id, f.resumes, f.text, f.kind)
}

// clearAssistantRecovery ends p's chain on a result that needs no recovery. answered: the turn succeeded, so a chain
// that had moved to another model holds the conversation on it (assistant/holds.go).
func (n *Node) clearAssistantRecovery(p *nodeassistant.Process, answered bool) {
	if p == nil || p.ID() == "" {
		return
	}
	n.mu.Lock()
	if n.assistantState.recoveryClosed && n.processes.Session(p.ID()) != p {
		n.recoveries().OverBetween(p.ID(), p) // the result handler may clear busy only after adopt has inspected it
		owner := ownerOf(p, n)
		n.mu.Unlock()
		if owner != n { // the result handler read the old owner before adoption; finish on the current one
			owner.clearAssistantRecovery(p, answered)
		}
		return
	}
	needPersist := false
	var completed *nodeassistant.Recovery
	if n.processes.Session(p.ID()) == p { // a replaced process's late result cannot clear its replacement's recovery
		completed, needPersist = n.recoveries().FinishModel(&n.processes, n.recoveryRecords(), p, answered)
	}
	n.mu.Unlock()
	p.LeaveRecovery(completed) // the next queued turn must not inherit the finished turn's chain
	if needPersist {
		n.processes.RecordMark(n.recoveryRecords(), p.ID())
		n.notifySessions()
	}
}

// cancelAssistantRecovery lets a user's newer message take over and releases the old turn's held busy flag, so a newer
// send refused before delivery does not leave the conversation working forever. No idle event is published: a successful
// send marks itself working, a refused one returns to its caller. A delivered recovery turn is answering (its busy is the
// process's own); clearing it would restart the process mid-answer (#3495).
func (n *Node) cancelAssistantRecovery(id string) {
	if id == "" {
		return
	}
	n.mu.Lock()
	n.recoveries().Cancel(id, n.seat().Holder(id)) // also between two connections: a Codex stays there after a Stop
	n.mu.Unlock()
}

// recoverAssistantResult reserves this model's same-model retry or, after it fails, a move to the next model. True keeps
// the turn working: publishing the error now would let a scheduled run fail and rerun the task before recovery ends.
func (n *Node) recoverAssistantResult(p *nodeassistant.Process, failed bool, result string, kinds ...string) bool {
	return n.recoverAssistantResultFor(p, nil, failed, result, kinds...)
}

// recoverAssistantResultFor optionally requires the recovery that captured a pending result to still own the session.
// That identity check prevents a result delayed by process replacement from restarting a turn the user has cancelled.
func (n *Node) recoverAssistantResultFor(p *nodeassistant.Process, expected *nodeassistant.Recovery, failed bool, result string, kinds ...string) bool {
	on, attempt, held := n.reserveRecovery(p, expected, failed, result, kinds...)
	if attempt != nil {
		go on.runAssistantRecovery(p, attempt)
	}
	return held
}

// reserveRecovery decides on a failed turn without sending anything: held says that the turn goes on, attempt what is to be
// sent for it now (nil: one is being sent already, or the next connection looks at it), and on the node to send it from.
func (n *Node) reserveRecovery(p *nodeassistant.Process, expected *nodeassistant.Recovery, failed bool, result string, kinds ...string) (on *Node, attempt *nodeassistant.Attempt, held bool) {
	if proto.IsExternalLauncher(p.StartedWith().Launcher) {
		return n, nil, false // an explicit adapter pick never enters automatic model recovery
	}
	// A model the chain switched to that the gateway lacks was the recovery's pick: spent, remembered for the launcher,
	// and the chain moves on (#4283, #5234). A user-picked model stays theirs unless it answered within the hour, when
	// the gateway only failed momentarily (#5234). Predicates live in the node-free assistantrecovery core; here are the
	// lock reads and side effects (tool-search memory, budgets, goroutine).
	n.mu.Lock()
	recoveries := n.recoveries()
	n.mu.Unlock()
	unavailable := failed && assistantrecovery.ModelRouteUnavailable(result) && recoveries.Switched(p.ID(), nil)
	asked, ran, _ := p.TurnAsked()
	replyModel := asked.ReplyModel
	v, stop, toolSearchRemembered := nodeassistant.W122FailureVerdict(w122RecoveryDeps{n}, p.ID(), p.StartedWith().Launcher, p.RunningModel(), p.StartedWith().Endpoint,
		result, failed, unavailable, nodeassistant.ProtectedExecution(ran), ran.Strict, p.StartedWith().ToolSearchOff, p.StartedWith().Agent, replyModel, asked.RepliedAt, kinds)
	if toolSearchRemembered {
		// The endpoint refused Claude Code's tool search (#10365): the rule remembered it for the launcher/model, so
		// the next start loads every tool and the turn is resent once in such a process; refused again, the turn ends.
		n.logger.Printf("assistant %s: %s refused tool search for model %q: remembered, its next start loads every tool", short(p.ID()), p.StartedWith().Launcher, p.RunningModel())
	}
	if stop {
		// Deferral: ordinary service failures go to the manager's durable scheduler; strict task turns keep their
		// bounded same-model retry here. Protected/Stop verdicts belong to the owner's durable wait path.
		return n, nil, false
	}
	failure := nodeassistant.NewFailure(result, kinds)
	n.mu.Lock()
	if n.assistantState.recoveryClosed {
		owner := ownerOf(p, n)
		if owner != n { // a result that read the old owner just before adoption continues on the new one
			n.mu.Unlock()
			return owner.reserveRecovery(p, expected, failed, result, kinds...)
		}
		if assistantRecoveryGapGate != nil {
			assistantRecoveryGapGate()
		} // test seam: adopt runs in the owner-read/adoption-lock gap
		parked, here := n.seat().Park(p, expected, failure, recoveries)
		n.mu.Unlock()
		if !here { // the next connection took p over meanwhile
			return ownerOf(p, n).reserveRecovery(p, expected, failed, result, kinds...)
		}
		return n, nil, parked
	}
	attempt, held = recoveries.Next(&n.processes, p, expected, failure, v)
	n.mu.Unlock()
	if attempt == nil {
		return n, nil, held
	}
	if attempt.AllTools() {
		// The same model in a new process (runAssistantRecovery restarts a stale one); no other budget spent.
		n.logger.Printf("assistant %s: resent once with every tool loaded", short(p.ID()))
	} else if v.Unavailable() {
		model, reply := attempt.Unserved()
		n.state.ClearStaleModel(p.ID(), p.StartedWith().Launcher, model)
		if reply != model {
			n.state.ClearStaleModel(p.ID(), p.StartedWith().Launcher, reply)
		}
	}
	return n, attempt, true
}

// assistantRecoveryModels is launchers.models, replaced by deterministic tests without a CLI or model call.
var assistantRecoveryModels = func(ctx context.Context, n *Node, launcher string) (proto.LauncherModels, error) {
	return n.launcherModels(withLauncherPurpose(ctx, "assistant"), launcher, "", false)
}

// assistantRecoveryGapGate is a test seam once recoveries are closed: as a hand-over goes on, and before a result takes the adoption lock (#33387 W5-5b).
var assistantRecoveryGapGate func()

// runAssistantRecovery sends the attempt, and goes on from a failure that came while it was being sent.
func (n *Node) runAssistantRecovery(p *nodeassistant.Process, attempt *nodeassistant.Attempt) {
	defer attempt.Ended()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	launcher, cwd, r := p.StartedWith().Launcher, p.StartedWith().Cwd, attempt.Recovery()
	if attempt.Switches() && !n.switchRecovery(ctx, p, attempt) {
		n.finishAssistantRecovery(p, r, attempt.End)
		return
	}
	restart := attempt.Switches() || n.toolSearchStale(p) || n.categoriesStale(p, cwd)
	execution := executionOf(p, attempt.Execution())
	execution.OriginDecisionRequired = true
	ctx = withAssistantRecovery(ctx, r, restart)
	if execution.Supervision {
		ctx = sessionassistant.WithSupervision(ctx)
	}
	_, err := n.admitAssistant(ctx, assistantMessage{id: p.ID(), cwd: cwd, launcher: launcher, text: prompts.RenderModelRetry()}, execution)
	n.attemptSent(p, attempt, err)
}

// attemptSent goes on once p's attempt went out, or could not (err).
func (n *Node) attemptSent(p *nodeassistant.Process, attempt *nodeassistant.Attempt, err error) {
	var pending *nodeassistant.Failure
	n.mu.Lock()
	if err == nil {
		pending = attempt.Sent()
	}
	// A model switch replaces nodeassistant.Process. Its first result may already be pending when the send returns: go on
	// from that current process, not the old one that started this attempt. The next connection may have it by now.
	last, now := p, n.seat().Holder(p.ID())
	if now != nil {
		last = now
	}
	n.mu.Unlock()
	if err != nil {
		n.logger.Printf("assistant %s: model recovery did not start: %v", p.ID()[:8], err)
	} else if pending == nil {
		return // the conversation goes on with what it sent, or without this attempt
	} else if text, kinds := pending.Said(); now != nil && n.recoverAssistantResultFor(last, attempt.Recovery(), true, text, kinds...) {
		return
	}
	n.finishAssistantRecovery(last, attempt.Recovery(), attempt.End)
}

// switchRecovery picks the model the attempt goes on with, and shows the switch. It says no when there is none.
func (n *Node) switchRecovery(ctx context.Context, p *nodeassistant.Process, attempt *nodeassistant.Attempt) bool {
	id, launcher := p.ID(), p.StartedWith().Launcher
	if n.recoveryRecords().ModelSession(id).ProtectedTurn(attempt.Execution()) {
		return false // a recovery queued before an upgrade/handover must obey the current policy too
	}
	list, err := assistantRecoveryModels(ctx, n, launcher)
	if err != nil {
		n.logger.Printf("assistant %s: list fallback models: %v", id[:8], err)
		return false
	}
	list = assistantrecovery.ResolveListModels(list, func(model string) string { return n.claudeModelArg(launcher, model) })
	fit := n.assistantFallbackFit(ctx, id, launcher, list, attempt)
	moved, ok := attempt.Switch(&n.processes, list, fit)
	if !ok {
		if fit.Need() > 0 && len(fit.Windows()) > 0 {
			n.logger.Printf("assistant %s: no fallback model left whose window holds %d tokens", id[:8], fit.Need())
		}
		return false
	}
	if w := fit.Windows()[moved.To()]; w > 0 {
		n.logger.Printf("assistant %s: fallback %s (window %d) for a conversation needing %d", id[:8], moved.To(), w, fit.Need())
	}
	n.processes.MarkSwitch(n.recoveryRecords(), id, launcher, moved)
	return true
}

// finishAssistantRecoveryOnExit waits for an in-flight send before treating exit as final: a failed starter may be
// replaced by admitAssistant's missing-command retry, so its old exit must not clear the replacement's recovery.
func (n *Node) finishAssistantRecoveryOnExit(p *nodeassistant.Process, r *nodeassistant.Recovery, waitErr error) {
	defer n.execution().Writes().Take(p.ID())()
	n.mu.Lock()
	current := n.processes.Session(p.ID())
	recoveries := n.recoveries()
	valid := recoveries.Of(p.ID()) == r
	n.mu.Unlock()
	if valid && current == nil {
		n.finishAssistantRecovery(p, r, func(on *nodeassistant.Process) (nodeassistant.ChainEnd, bool) { return recoveries.End(p.ID(), r, on) }, waitErr)
	} else if !valid { // cancelled meanwhile (a Stop): the exit is the last word, as without a recovery (#3495)
		n.emitLive(p, "")
		n.notifySessions()
	}
}

// finishAssistantRecovery publishes the exhausted or undeliverable recovery's final idle state. Its transcript keeps
// the original upstream error; the scheduled-run watcher can fail only now, not between two recovery attempts. ends takes
// chain r away, and the turn it held in the conversation's process (nil: p is not that any more), or says that it is not
// over: then nothing of it is touched.
func (n *Node) finishAssistantRecovery(p *nodeassistant.Process, r *nodeassistant.Recovery, ends func(on *nodeassistant.Process) (nodeassistant.ChainEnd, bool), exit ...error) {
	n = ownerOf(p, n) // an attempt that hung through a take-over ends here too
	n.mu.Lock()
	var on *nodeassistant.Process
	if n.seat().Registered(p) {
		on = p
	}
	end, ok := ends(on) // an exhausted chain leaves no bookkeeping behind
	n.mu.Unlock()
	if !ok {
		return
	}
	if len(exit) > 0 && end.Words() == "" && on == nil {
		n.recordAssistantExitError(p.ID(), p, exit[0])
	}
	if tried, resets, exhausted := end.Exhausted(); exhausted {
		// A switched chain keeps From/To; a tool-search-only resend (#10365) records none (the hub words it itself).
		n.processes.MarkExhausted(n.recoveryRecords(), p.ID(), assistantrecovery.Reason(end.Words()), resets, tried)
	}
	if end.NoRoute() {
		n.handleModelRouteFailureForced(p, end.Words(), true)
	}
	n = ownerOf(p, n) // taken over since: that connection showed the turn still held
	n.emitLive(p, "")
	n.notifySessions()
}

// handleModelRouteFailure clears a stale persisted/recovery-selected model from session record on model_not_found/route so
// later turns fall back to the launcher default instead of repeating the failure (#15622); an explicit per-turn pick stays.
func (n *Node) handleModelRouteFailure(p *nodeassistant.Process, result string) {
	n.handleModelRouteFailureForced(p, result, false)
}

func (n *Node) handleModelRouteFailureForced(p *nodeassistant.Process, result string, forceFromRecovery bool) {
	if p == nil || p.ID() == "" || !assistantrecovery.ModelRouteUnavailable(result) {
		return
	}
	launcher := p.StartedWith().Launcher
	runs := p.Runs()
	model, persisted, fromRecovery := runs.Model, runs.PersistedModel, forceFromRecovery || runs.FromRecovery
	if model == "" {
		return
	}
	if nodeassistant.W122HandleRouteFailure(w122RecoveryDeps{n}, n.state, p.ID(), launcher, model, persisted, fromRecovery, n.recoveryRecords().ModelSession(p.ID())) {
		n.processes.ClearMark(n.recoveryRecords(), p.ID())
	}
}

// sanitizePersistedModel resets a persisted record.View.Model to the launcher default when reuse would trap the
// conversation on a stale/unavailable/recovery-selected model (#15622). Explicit per-turn choices never reach it.
func (n *Node) sanitizePersistedModel(ctx context.Context, id, launcher string, st record.View, execution *modelExecution, crossEngine, followsSetting bool, callerEffort string) {
	nodeassistant.W122SanitizePersistedModel(w122RecoveryDeps{n}, ctx, id, launcher,
		st.ModelFromRecovery(), st.ModelRecovery(), &execution.Execution, crossEngine, followsSetting, callerEffort)
}

// persistedModelAvailableOnLauncher reports whether a persisted model is valid for launcher without spawning a CLI
// probe. The pure matching rules live in assistantrecovery.PersistedModelAvailable; this shell supplies the Node
// lookups.
func (n *Node) persistedModelAvailableOnLauncher(ctx context.Context, launcher, model string, requireKnown bool) bool {
	return assistantrecovery.PersistedModelAvailable(ctx, launcher, model, requireKnown,
		n.managed.Launcher, n.resolveClaudeModelArg, n.cachedLauncherModels, func(l proto.ManagedLauncher) map[string]bool {
			return assistantrecovery.ManagedConfiguredModels(l, providerEnv)
		})
}

func (n *Node) cachedLauncherModels(name, agent string) (proto.LauncherModels, bool) {
	fp := n.catalogFingerprint(name)
	candidates := []string{agent}
	if agent == "" {
		candidates = []string{"claude", "codex"}
	}
	launcherModelsCache.Lock()
	defer launcherModelsCache.Unlock()
	for _, a := range candidates {
		if a == "" {
			continue
		}
		key := n.home + "\x00" + name + "\x00" + a + "\x00" + fp
		if at, ok := launcherModelsCache.at[key]; ok && time.Since(at) < launcherModelsStale {
			return launcherModelsCache.got[key], true
		}
	}
	return proto.LauncherModels{}, false
}

// w122RecoveryDeps adapts Node state to the assistant package's recovery
// rules ports. W122* methods only convert fields/root types; locking and the
// recovery registry stay on the Node side.
type w122RecoveryDeps struct{ n *Node }

func (d w122RecoveryDeps) W122Logf(format string, args ...any) {
	d.n.logger.Printf(format, args...)
}

func (d w122RecoveryDeps) W122ModelUnavailable(launcher, model string) bool {
	return d.n.processes.Unavailable(launcher, model, oneMillionSuffix)
}
func (d w122RecoveryDeps) W122ClaudeArg(launcher, model string) string {
	return d.n.claudeModelArg(launcher, model)
}
func (d w122RecoveryDeps) W122AssistantAgent(ctx context.Context, launcher string) (string, error) {
	return d.n.assistantAgent(ctx, launcher)
}
func (d w122RecoveryDeps) W122ResolveClaudeArg(ctx context.Context, launcher, model string) (string, error) {
	return d.n.resolveClaudeModelArg(ctx, launcher, model)
}
func (d w122RecoveryDeps) W122PersistedAvailable(ctx context.Context, launcher, model string, requireKnown bool) bool {
	return d.n.persistedModelAvailableOnLauncher(ctx, launcher, model, requireKnown)
}

func (d w122RecoveryDeps) W122RouteUnavailable(id, launcher, model, resolved string) {
	d.n.processes.RouteUnavailable(id, launcher, model, resolved, time.Now())
}

func (d w122RecoveryDeps) W122Protected(id string) bool { return d.n.recoveryRecords().Protected(id) }
func (d w122RecoveryDeps) W122NoteToolSearchRefused(launcher, model, endpoint string) bool {
	return d.n.noteToolSearchRefused(launcher, model, endpoint)
}
