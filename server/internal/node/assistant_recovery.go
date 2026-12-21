package node

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A failed Claude turn is recovered before its idle state reaches the manager and the scheduled-run watcher. The
// budget belongs to the conversation, not assistantProc: selecting another model restarts that process.
type assistantTurnRecovery struct {
	retried  map[string]bool // one same-model continuation per model
	used     map[string]bool // models this request has already tried, never selected again
	proc     *assistantProc  // working-status placeholder while a model switch has no registered process
	done     chan struct{}   // non-nil while runAssistantRecovery can still send; cleared after its final state update. Guarded by the shared assistantrecovery.Registry mutex (a cross-generation chain field), not by one Node's mutex.
	running  bool
	finished bool // a result completed while handover still owned the process; adopt must not migrate it
	pending  *assistantPendingFailure
	// launcher and from: what the conversation was asked to run when this chain began; switched: it moved to another
	// model. probeFrom is the first concrete identity of a requested launcher default, captured once for this chain.
	// A switched chain that answers holds the conversation there (assistant_fallback_hold.go). Under Node.mu.
	launcher  string
	from      modelExecution
	probeFrom string
	switched  bool
	// lastResult and lastReset are the most recent failure's words and any recovery time they named, kept so the
	// model-recovery marker (#7824) can say why the chain switched and when the configured model is back.
	lastResult string
	lastReset  *time.Time
	// triedOrder keeps r.used in first-use order for the marker's tried-model list.
	triedOrder []string
	// toolSearchRetried: the turn was resent once in a new process with every tool loaded after its endpoint refused
	// tool search (#10365). Its own budget: the same-model and next-model ones stay as they were.
	toolSearchRetried bool
}

// recoveryReg is the AttachWithTransport table shared by every generation and keeper (#33387); callers hold n.mu and compound sections also take registry.mu (n->reg).
func (n *Node) recoveryReg() *assistantrecovery.Registry[*assistantTurnRecovery] {
	if n.keeper() != nil && n.keeper().recovery != nil {
		return n.keeper().recovery // read-only: the keeper/registry are set before the node serves
	}
	if n.recovery == nil {
		n.recovery = assistantrecovery.NewRegistry[*assistantTurnRecovery]() // hand-built node; callers hold n.mu
	}
	return n.recovery
}

func (n *Node) newAssistantRecovery(id, launcher string, execution modelExecution, key, current, replyModel string) *assistantTurnRecovery {
	r := n.buildAssistantRecovery(id, launcher, execution, key, current, replyModel)
	n.recoveryReg().Set(id, r)
	return r
}

// setTurnRecoveryDone publishes the worker's completion channel. The channel is
// a chain field shared across Node generations (adopt resets it and a new
// generation's worker clears it), so it is guarded by the cross-generation
// Registry mutex rather than the mutex of the Node that spawned the worker.
// Callers hold n.mu and the lock order stays node-mu -> registry-mu.
func setTurnRecoveryDone(reg *assistantrecovery.Registry[*assistantTurnRecovery], r *assistantTurnRecovery, done chan struct{}) {
	reg.Lock()
	r.done = done
	reg.Unlock()
}

// clearTurnRecoveryDone clears r.done only when it still names done, so an
// adopt reset or a newer worker's channel is never removed. The compare and
// clear are one registry critical section. It returns whether this call
// cleared the field.
func clearTurnRecoveryDone(reg *assistantrecovery.Registry[*assistantTurnRecovery], r *assistantTurnRecovery, done chan struct{}) bool {
	reg.Lock()
	defer reg.Unlock()
	if r.done != done {
		return false
	}
	r.done = nil
	return true
}

// turnRecoveryDone snapshots r.done under the registry mutex.
func turnRecoveryDone(reg *assistantrecovery.Registry[*assistantTurnRecovery], r *assistantTurnRecovery) chan struct{} {
	reg.Lock()
	defer reg.Unlock()
	if r == nil {
		return nil
	}
	return r.done
}

// buildAssistantRecovery begins a chain and spends its opening budget without inserting it; the caller stores it (#3788). n.mu held.
func (n *Node) buildAssistantRecovery(id, launcher string, execution modelExecution, key, current, replyModel string) *assistantTurnRecovery {
	r := &assistantTurnRecovery{retried: map[string]bool{}, used: map[string]bool{}, launcher: launcher, from: execution}
	if execution.Model == "" || execution.Model == "default" {
		r.probeFrom = replyModel // an unresolved launcher default may still name its concrete model in message_start
	}
	if current != "" {
		r.used[current] = true
		r.triedOrder = append(r.triedOrder, current)
	}
	if from, l, ok := n.recentFallback(id); ok && l == launcher && !execution.NewModelChoice {
		held := n.fallbacks[id]
		if sameModelChoice(execution, from) || held != nil && sameModelChoice(execution, held.to) {
			r.from = from // what the user's setting asks for, not the fallback a failure there came from
			r.retried[key] = true
		}
	}
	return r
}

// assistantPendingFailure is a new turn result that arrived while its recovery send was still returning. It is not a
// duplicate of the previous result: swallowing it would leave the conversation working forever.
type assistantPendingFailure struct {
	text  string
	kinds []string
}

type assistantRecoveryContextKey struct{}

// assistantModelServiceFailure is an internal error-kind entry: Codex's structured error proved a 429/5xx even when its
// message has no status; not published as TurnErrorKind. The value is assistantrecovery.ModelServiceFailure.
const assistantModelServiceFailure = assistantrecovery.ModelServiceFailure

// assistantRecordKind is an internal error-kind entry: the agent's record classified the turn, so its kind (kinds[0], ""
// for none) is the whole answer on a usage limit and words are not read (#3788). Value: assistantrecovery.RecordKind.
const assistantRecordKind = assistantrecovery.RecordKind

type assistantRecoveryCall struct {
	recovery *assistantTurnRecovery
	restart  bool
}

var (
	errAssistantRecoveryCancelled = errors.New("assistant recovery superseded")
	errAssistantRecoveryTasks     = errors.New("assistant background tasks are running or not explicitly known to be empty")
)

func withAssistantRecovery(ctx context.Context, recovery *assistantTurnRecovery, restart bool) context.Context {
	return context.WithValue(ctx, assistantRecoveryContextKey{}, assistantRecoveryCall{recovery: recovery, restart: restart})
}

func assistantRecoveryOf(ctx context.Context) (*assistantTurnRecovery, bool) {
	call, _ := ctx.Value(assistantRecoveryContextKey{}).(assistantRecoveryCall)
	return call.recovery, call.restart
}

// noteAssistantRecoveryProcess follows the current process through a model replacement. During keeper handover it
// distinguishes a current result from a replaced process's late result; the latter must not overwrite pending work.
func (n *Node) noteAssistantRecoveryProcess(ctx context.Context, p *assistantProc) {
	recovery, _ := assistantRecoveryOf(ctx)
	if recovery == nil || p == nil {
		return
	}
	n.mu.Lock()
	if n.recoveryReg().Lookup(p.id) == recovery {
		recovery.proc = p
	}
	n.mu.Unlock()
}

// The failure-classification regexes and rules are the node-free assistantrecovery core. The root package keeps these
// identifiers as thin aliases because modelrun.go and the root tests match on them directly.
var (
	assistantServerError = assistantrecovery.ServerErrorRe
	assistantRateLimit   = assistantrecovery.RateLimitRe
	assistantClientError = assistantrecovery.ClientErrorRe
)

// The pure rules are the single source in assistantrecovery; these root aliases keep existing call sites and tests.
var (
	assistantRecoverableError      = assistantrecovery.RecoverableError
	assistantSafeguardsRefusal     = assistantrecovery.SafeguardsRefusal
	assistantModelUnavailable      = assistantrecovery.ModelUnavailable
	assistantModelRouteUnavailable = assistantrecovery.ModelRouteUnavailable
	assistantRecoverable           = assistantrecovery.Recoverable
	resolvedAssistantDefault       = assistantrecovery.ResolvedDefault
	modelRecoveryIsOriginal        = assistantrecovery.IsOriginal
	modelRecoveryTargetsModel      = assistantrecovery.TargetsModel
)

// recoverySwitched: conversation id's chain has moved it to another model.
func (n *Node) recoverySwitched(id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	r := n.recoveryReg().Lookup(id)
	return r != nil && r.switched
}

// claudeResultKinds reads what the transcript says of the just-ended failed turn (transcript.claudeErrorKind): a result
// carries only text, a usage-limit text need not say "usage limit" (#3495), and not every such text is one (#3788). A turn
// Claude continues alone after the reset counts as a usage limit (typing would cancel it); a turn error brings
// assistantRecordKind. Read fresh, not the list cache that holds a growing transcript's meta for seconds.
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
	if f.resumes {
		return []string{proto.TurnErrorUsageLimit, assistantRecordKind}
	}
	if f.text == "" {
		return nil // no failed turn written (yet): the words decide
	}
	if f.kind == proto.TurnErrorUsageLimit && assistantwire.GatewayQuotaText(f.text) {
		st, _ := n.state.get(id)
		if !n.recoveryProtected(id) || st.TaskExecution {
			// Workers and strict task turns keep their existing bounded same-model retry policy.
			return []string{proto.TurnErrorTransient, assistantRecordKind}
		}
		// Ordinary protected conversations retain the reset wait, without choosing another model.
	}
	return []string{f.kind, assistantRecordKind}
}

// clearAssistantRecovery ends p's chain on a result that needs no recovery. answered: the turn succeeded, so a chain
// that had moved to another model holds the conversation on it (assistant_fallback_hold.go).
func (n *Node) clearAssistantRecovery(p *assistantProc, answered bool) {
	if p == nil || p.id == "" {
		return
	}
	p.mu.Lock()
	launcher, model := p.launcher, p.model
	p.mu.Unlock()
	n.mu.Lock()
	if n.recoveryClosed && n.processes.Session(p.id) != p {
		reg := n.recoveryReg()
		reg.Lock()
		if r := reg.Table()[p.id]; r != nil && (r.proc == nil || r.proc == p) {
			r.finished = true // the result handler may clear busy only after adopt has inspected it
		}
		reg.Unlock()
		owner := p.ownerOr(n)
		n.mu.Unlock()
		if owner != n { // the result handler read the old owner before adoption; finish on the current one
			owner.clearAssistantRecovery(p, answered)
		}
		return
	}
	needPersist := false
	var completed *assistantTurnRecovery
	if n.processes.Session(p.id) == p { // a replaced process's late result cannot clear its replacement's recovery
		r, _ := n.recoveryReg().Pop(p.id)
		completed = r
		if answered && r != nil && r.switched && r.launcher == launcher { // side effects stay under n.mu (n.mu->state.mu)
			if r.from.Model == model.Model {
				needPersist = n.releaseModelRecoveryLocked(p.id, r.from.Model)
			}
			n.holdFallback(p.id, launcher, r.from, model) // after any release: a configured answer keeps the sticky hold (#3788)
		}
	}
	n.mu.Unlock()
	p.mu.Lock()
	if completed != nil && p.turnRecovery == completed {
		p.turnRecovery = nil // the next queued turn must not inherit the finished turn's chain
	}
	p.mu.Unlock()
	if needPersist {
		n.persistModelRecovery(p.id)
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
	reg := n.recoveryReg()
	r := reg.Lookup(id)
	held := r != nil && (r.running || r.pending != nil)
	p := n.processes.Session(id)
	if r != nil && p != nil {
		p.mu.Lock()
		p.turnRecovery = r // cancellation of the map entry does not rewrite this process's busy turn
		p.mu.Unlock()
	}
	reg.Delete(id)
	n.mu.Unlock()
	if held && p != nil {
		p.mu.Lock()
		p.busy = false
		p.mu.Unlock()
	}
}

// recoverAssistantResult reserves this model's same-model retry or, after it fails, a move to the next model. True keeps
// the turn working: publishing the error now would let a scheduled run fail and rerun the task before recovery ends.
func (n *Node) recoverAssistantResult(p *assistantProc, failed bool, result string, kinds ...string) bool {
	return n.recoverAssistantResultFor(p, nil, failed, result, kinds...)
}

// recoverAssistantResultFor optionally requires the recovery that captured a pending result to still own the session.
// That identity check prevents a result delayed by process replacement from restarting a turn the user has cancelled.
func (n *Node) recoverAssistantResultFor(p *assistantProc, expected *assistantTurnRecovery, failed bool, result string, kinds ...string) bool {
	if proto.IsExternalLauncher(p.launcher) {
		return false // an explicit adapter pick never enters automatic model recovery
	}
	// A model the chain switched to that the gateway lacks was the recovery's pick: spent, remembered for the launcher,
	// and the chain moves on (#4283, #5234). A user-picked model stays theirs unless it answered within the hour, when
	// the gateway only failed momentarily (#5234). Predicates live in the node-free assistantrecovery core; here are the
	// lock reads and side effects (tool-search memory, budgets, goroutine).
	unavailable := failed && assistantModelRouteUnavailable(result) && n.recoverySwitched(p.id)
	p.mu.Lock()
	executionProtected := strictProtectedExecution(p.model)
	strict := p.model.Strict
	replyModel := p.replyModel
	repliedAt := p.repliedAt
	agent := p.agent
	toolSearchForceOff := p.toolSearch.forceOff
	p.mu.Unlock()
	v := assistantrecovery.ClassifyFailure(failed, strict, executionProtected, unavailable, toolSearchForceOff,
		n.recoveryProtected(p.id), agent, result, replyModel, repliedAt, time.Now(), assistantrecovery.AnsweredRecently, kinds)
	if v.DeferScheduler() {
		// Ordinary service failures go to the manager's durable scheduler. Strict task turns keep their bounded
		// same-model retry here, where the exact execution and existing retry budget are known.
		return false
	}
	ordinary := v.Ordinary()
	unavailable = v.Unavailable()
	toolSearch := v.ToolSearch()
	// The endpoint refused Claude Code's tool search (#10365): remember it for the launcher/model so the next start
	// loads every tool and the turn is resent once in such a process; refused again, the turn ends (no loop).
	if toolSearch && n.noteToolSearchRefused(p.launcher, p.model.Model, p.endpoint) {
		n.logger.Printf("assistant %s: %s refused tool search for model %q: remembered, its next start loads every tool", short(p.id), p.launcher, p.model.Model)
	}
	// The owner picked this model for the main/supervisor conversation; quota/service failures belong to the manager's
	// durable wait path and a refusal must not switch models. Tool search gets one independent same-model restart below.
	if v.ProtectedStop() {
		return false
	}
	if v.Stop() {
		return false
	}
	p.mu.Lock()
	if p.manual || p.compacting {
		p.mu.Unlock()
		return false
	}
	launcher, cwd, execution := p.launcher, p.cwd, p.model
	replyModel = p.replyModel
	busy, turnRecovery := p.busy, p.turnRecovery
	key := execution.Model // the launcher's default stays one budget even when its concrete name arrives on a later attempt
	current := key
	if current == "" {
		current = replyModel // used only to locate that default in the launcher's ordered list
	}
	p.mu.Unlock()

	n.mu.Lock()
	reg := n.recoveryReg()
	r := reg.Lookup(p.id)
	if busy && turnRecovery != nil && (expected == nil || turnRecovery == expected) {
		// The busy process's own chain is authoritative even if a newer request has already entered the map.
		r = turnRecovery
	}
	if n.recoveryClosed {
		owner := p.ownerOr(n)
		if owner != n { // a result that read the old owner just before adoption continues on the new one
			n.mu.Unlock()
			return owner.recoverAssistantResultFor(p, expected, failed, result, kinds...)
		}
		if assistantRecoveryGapGate != nil {
			assistantRecoveryGapGate()
		} // test seam: adopt runs in the owner-read/adoption-lock gap
		// Publish a gap failure atomically with adopt's claim under the same k.mu -> reg.mu order (#33387, W5-5).
		keeper := n.keeper()
		if keeper != nil {
			keeper.mu.Lock()
		}
		// Recheck under k.mu: adopt binds the new owner there; forward instead of parking a failure its snapshot passed (#33387 W5-5b).
		if owner = p.ownerOr(n); owner != n {
			if keeper != nil {
				keeper.mu.Unlock()
			}
			n.mu.Unlock()
			return owner.recoverAssistantResultFor(p, expected, failed, result, kinds...)
		}
		reg.Lock()
		release := func() {
			reg.Unlock()
			if keeper != nil {
				keeper.mu.Unlock()
			}
			n.mu.Unlock()
		}
		table := reg.Table()
		r = table[p.id] // under reg: adopt may have migrated the entry since the unlocked lookup
		if busy && turnRecovery != nil && (expected == nil || turnRecovery == expected) {
			r = turnRecovery
		}
		if r != nil && r.probeFrom == "" && (r.from.Model == "" || r.from.Model == "default") &&
			(execution.Model == "" || execution.Model == "default") {
			r.probeFrom = replyModel
		}
		if r == nil {
			// Start the budget for the keeper to carry (#3495) only while adopt will see it.
			carries := keeper != nil && keeper.sessions.Has(p.id, p)
			if expected != nil || n.processes.Session(p.id) != p && !carries {
				release()
				return false
			}
			r = n.buildAssistantRecovery(p.id, launcher, execution, key, current, replyModel)
		}
		if (expected != nil && r != expected) || (r.proc != nil && r.proc != p) {
			release()
			return false
		}
		table[p.id] = r
		r.pending = &assistantPendingFailure{text: result, kinds: kinds}
		r.lastResult = result
		if t, ok := GatewayAvailableAgain(result, time.Now()); ok {
			t := t
			r.lastReset = &t
		}
		r.finished = false
		r.proc = p
		release()
		p.mu.Lock()
		p.busy = true
		p.mu.Unlock()
		return true
	}
	if r != nil && r.probeFrom == "" && (r.from.Model == "" || r.from.Model == "default") &&
		(execution.Model == "" || execution.Model == "default") {
		r.probeFrom = replyModel // a retry may be the first attempt that names the concrete launcher default
	}
	if n.processes.Session(p.id) != p || (expected != nil && r != expected) {
		n.mu.Unlock()
		return false
	}
	if r == nil {
		r = n.buildAssistantRecovery(p.id, launcher, execution, key, current, replyModel)
	}
	reg.Set(p.id, r)
	r.proc = p
	if r.running {
		r.pending = &assistantPendingFailure{text: result, kinds: kinds}
		r.lastResult = result
		if t, ok := GatewayAvailableAgain(result, time.Now()); ok {
			t := t
			r.lastReset = &t
		}
		n.mu.Unlock()
		p.mu.Lock()
		p.busy = true
		p.mu.Unlock()
		return true
	}
	if toolSearch && assistantrecovery.ToolSearchRetry(&r.toolSearchRetried) {
		// The same model in a new process (runAssistantRecovery restarts a stale one); no other budget spent.
		r.running = true
		done := make(chan struct{})
		setTurnRecoveryDone(reg, r, done)
		n.mu.Unlock()
		p.mu.Lock()
		p.busy = true
		p.mu.Unlock()
		n.logger.Printf("assistant %s: resent once with every tool loaded", short(p.id))
		go func() {
			defer func() {
				clearTurnRecoveryDone(reg, r, done)
				close(done)
			}()
			n.runAssistantRecovery(p, r, launcher, cwd, execution, current, true)
		}()
		return true
	}
	if !ordinary { // a refusal again, its one retry spent: the user's to see
		n.mu.Unlock()
		return false
	}
	if unavailable {
		n.noteUnavailable(launcher, key)
		if replyModel != "" && replyModel != key {
			n.noteUnavailable(launcher, replyModel)
		}
	}
	if unavailable || p.agent == "claude" && assistantSafeguardsRefusal(result) {
		// Claude Code continues a safeguards refusal once by itself ("continuing once with that noted"): a resend on the
		// same model would be the third try at it (#4283).
		assistantrecovery.SpendRetry(r.retried, key)
	}
	same := assistantrecovery.SameModelRetry(r.retried, key)
	if !same && execution.Strict {
		// Leave the chain for the result handler to clear from both the Node and the process.
		n.mu.Unlock()
		return false
	}
	if current != "" {
		r.used[current] = true
		r.triedOrder = append(r.triedOrder, current)
	}
	if replyModel != "" && replyModel != current {
		r.used[replyModel] = true // an alias and the concrete model it resolved to share one retry budget
		r.triedOrder = append(r.triedOrder, replyModel)
	}
	r.lastResult = result
	if t, ok := GatewayAvailableAgain(result, time.Now()); ok {
		t := t
		r.lastReset = &t
	}
	r.running = true
	done := make(chan struct{})
	setTurnRecoveryDone(reg, r, done)
	n.mu.Unlock()

	if unavailable {
		n.clearStalePersistedModel(p.id, launcher, key)
		if replyModel != "" && replyModel != key {
			n.clearStalePersistedModel(p.id, launcher, replyModel)
		}
	}

	p.mu.Lock()
	p.busy = true // before the goroutine can finish: the caller must never overwrite an already-published final idle
	p.mu.Unlock()
	go func() {
		defer func() {
			clearTurnRecoveryDone(reg, r, done)
			close(done)
		}()
		n.runAssistantRecovery(p, r, launcher, cwd, execution, current, same)
	}()
	return true
}

// nextAssistantModel shells to assistantrecovery.NextModel (pure ordering/fit/preference); the root assistantFit supplies inputs.
func nextAssistantModel(list proto.LauncherModels, current string, used map[string]bool, fit assistantFit) (string, bool) {
	return assistantrecovery.NextModel(list, current, used, assistantrecovery.NewFit(fit.need, fit.prefer, fit.windows))
}

// assistantExecutionForModel keeps the requested effort when the fallback supports it, matching the model picker.
func assistantExecutionForModel(execution modelExecution, list proto.LauncherModels, id string) modelExecution {
	execution.Model = id
	execution.Effort = assistantrecovery.NormalizeEffort(list, id, execution.Effort)
	return execution
}

// assistantRecoveryModels is launchers.models, replaced by deterministic tests without a CLI or model call.
var assistantRecoveryModels = func(ctx context.Context, n *Node, launcher string) (proto.LauncherModels, error) {
	return n.launcherModels(withLauncherPurpose(ctx, "assistant"), launcher, "", false)
}

// assistantRecoverySend is the ordinary assistantSend recovery path, replaceable by a deterministic process handoff test.
var assistantRecoverySend func(context.Context, *Node, *assistantProc, string, string, modelExecution) error

// assistantRecoveryGapGate is a test seam in the closed branch between the owner read and the adoption lock (#33387 W5-5b).
var assistantRecoveryGapGate func()

func init() {
	assistantRecoverySend = sendAssistantRecovery
}

func sendAssistantRecovery(ctx context.Context, n *Node, p *assistantProc, launcher, cwd string, execution modelExecution) error {
	execution.OriginDecisionRequired = true
	_, err := n.assistantSend(ctx, p.id, cwd, launcher, prompts.RenderModelRetry(), nil, "", "", execution)
	return err
}

func (n *Node) runAssistantRecovery(p *assistantProc, r *assistantTurnRecovery, launcher, cwd string, execution modelExecution, current string, same bool) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if !same && (strictProtectedExecution(execution) || n.recoveryProtected(p.id)) {
		// A recovery queued before an upgrade/handover must obey the current policy too.
		n.finishAssistantRecovery(p, r)
		return
	}
	if !same {
		list, err := assistantRecoveryModels(ctx, n, launcher)
		if err != nil {
			n.logger.Printf("assistant %s: list fallback models: %v", p.id[:8], err)
			n.finishAssistantRecovery(p, r)
			return
		}
		if resolved := resolvedAssistantDefault(list, current); resolved != "" {
			r.used[resolved] = true // the default that failed before naming its model: never selected again (#3495)
		}
		n.mu.Lock()
		n.markUnavailableUsed(launcher, r.used) // a model another chain found the gateway does not serve (#5234)
		n.mu.Unlock()
		fit := n.assistantFallbackFit(ctx, p.id, launcher, list, r.from.Model, current)
		next, ok := nextAssistantModel(list, current, r.used, fit)
		if !ok {
			if fit.need > 0 && len(fit.windows) > 0 {
				n.logger.Printf("assistant %s: no fallback model left whose window holds %d tokens", p.id[:8], fit.need)
			}
			n.finishAssistantRecovery(p, r)
			return
		}
		if w := fit.windows[next]; w > 0 {
			n.logger.Printf("assistant %s: fallback %s (window %d) for a conversation needing %d", p.id[:8], next, w, fit.need)
		}
		execution = assistantExecutionForModel(execution, list, next)
		execution.PersistedModel = false
		execution.FromRecovery = true
		r.used[next] = true
		r.triedOrder = append(r.triedOrder, next)
		n.mu.Lock()
		r.switched = true
		if r.probeFrom == "" { // same lock as the result handler's probeFrom/lastResult reads/writes (#33387)
			r.probeFrom = resolvedAssistantDefault(list, r.from.Model)
		}
		probeFrom, lastResult, lastReset := r.probeFrom, r.lastResult, r.lastReset
		n.mu.Unlock()
		// Publish the switch with the marker names so the apps show the model answering and why it moved (#7824).
		n.recordRecoverySwitch(p.id, launcher, r.from.Model, probeFrom, next,
			ModelRecoveryReason(lastResult), lastReset, r.triedOrder, r.from)
	}
	// Another model, or the same one whose endpoint refused tool search or whose categories changed since start: a new process.
	err := assistantRecoverySend(withAssistantRecovery(ctx, r, !same || n.toolSearchStale(p) || n.categoriesStale(p, cwd)), n, p, launcher, cwd, execution)
	var pending *assistantPendingFailure
	var currentProc *assistantProc
	n.mu.Lock()
	if n.recoveryReg().Lookup(p.id) == r {
		r.running = false
		pending, r.pending = r.pending, nil
		currentProc = n.processes.Session(p.id)
	}
	n.mu.Unlock()
	if err == nil {
		if pending != nil {
			// A model switch replaces assistantProc. Its first result may already be pending when the send returns;
			// retry that current process, not the old process that started this recovery attempt.
			if currentProc != nil && n.recoverAssistantResultFor(currentProc, r, true, pending.text, pending.kinds...) {
				return
			}
			if currentProc == nil {
				currentProc = p
			}
			n.finishAssistantRecovery(currentProc, r)
		}
		return
	}
	n.logger.Printf("assistant %s: model recovery did not start: %v", p.id[:8], err)
	if currentProc == nil {
		currentProc = p
	}
	n.finishAssistantRecovery(currentProc, r)
}

// finishAssistantRecoveryOnExit waits for an in-flight send before treating exit as final: a failed starter may be
// replaced by assistantSend's missing-command retry, so its old exit must not clear the replacement's recovery.
func (n *Node) finishAssistantRecoveryOnExit(p *assistantProc, r *assistantTurnRecovery) {
	defer n.execution().Writes().Take(p.id)()
	n.mu.Lock()
	current := n.processes.Session(p.id)
	valid := n.recoveryReg().Lookup(p.id) == r
	n.mu.Unlock()
	if valid && current == nil {
		n.finishAssistantRecovery(p, r)
	} else if !valid { // cancelled meanwhile (a Stop): the exit is the last word, as without a recovery (#3495)
		n.emitDelta(p.id, "")
		n.notifySessions()
	}
}

// finishAssistantRecovery publishes the exhausted or undeliverable recovery's final idle state. Its transcript keeps
// the original upstream error; the scheduled-run watcher can fail only now, not between two recovery attempts.
func (n *Node) finishAssistantRecovery(p *assistantProc, r *assistantTurnRecovery) {
	n.mu.Lock()
	current := n.processes.Session(p.id) == p
	lastResult, lastReset := r.lastResult, r.lastReset
	ok := n.recoveryReg().DeleteIf(p.id, func(v *assistantTurnRecovery) bool { return v == r },
		func(v *assistantTurnRecovery) { v.running = false }) // an exhausted chain leaves no bookkeeping behind
	n.mu.Unlock()
	if !ok {
		return
	}
	// The failure card needs the exhausted marker for Retry with cause and reset time. A switched chain keeps From/To;
	// one that never moved leaves them empty; a tool-search-only resend (#10365) records none (the hub words it itself).
	if !r.toolSearchRetried || r.switched || len(r.retried) > 0 {
		n.recordRecoveryExhausted(p.id, ModelRecoveryReason(lastResult), lastReset, r.triedOrder)
	}
	if r.switched && assistantModelRouteUnavailable(lastResult) {
		n.handleModelRouteFailureForced(p, lastResult, true)
	}
	if current {
		p.mu.Lock()
		p.busy = false
		p.lastActive = time.Now()
		if p.turnRecovery == r {
			p.turnRecovery = nil
		}
		p.mu.Unlock()
	}
	n.emitDelta(p.id, "")
	n.notifySessions()
}

// handleModelRouteFailure clears a stale persisted/recovery-selected model from sessionState on model_not_found/route so
// later turns fall back to the launcher default instead of repeating the failure (#15622); an explicit per-turn pick stays.
func (n *Node) handleModelRouteFailure(p *assistantProc, result string) {
	n.handleModelRouteFailureForced(p, result, false)
}

func (n *Node) handleModelRouteFailureForced(p *assistantProc, result string, forceFromRecovery bool) {
	if p == nil || p.id == "" || !assistantModelRouteUnavailable(result) {
		return
	}
	p.mu.Lock()
	launcher := p.launcher
	model := p.model.Model
	persisted := p.model.PersistedModel
	fromRecovery := forceFromRecovery || p.model.FromRecovery
	p.mu.Unlock()
	if model == "" {
		return
	}
	st, ok := n.state.get(p.id)
	staleRecovery := ok && (st.ModelFromRecovery ||
		(st.ModelRecovery != nil && st.ModelRecovery.To == model && !modelRecoveryIsOriginal(st.ModelRecovery, model)))
	if !persisted && !fromRecovery && !staleRecovery {
		return
	}
	n.noteModelRouteUnavailable(p.id, launcher, model)
	if n.clearStalePersistedModel(p.id, launcher, model) {
		n.logger.Printf("assistant %s: cleared stale persisted model %q on %s after model-route failure", short(p.id), model, launcher)
	}
	if ok && st.ModelRecovery != nil && st.ModelRecovery.To == model && !modelRecoveryIsOriginal(st.ModelRecovery, model) && !st.ModelRecovery.ChainExhausted {
		n.clearModelRecovery(p.id)
	}
}

// noteModelRouteUnavailable records model (and its resolved gateway arg, if any) as unavailable on launcher and drops
// any active fallback hold targeting that failing model.
func (n *Node) noteModelRouteUnavailable(id, launcher, model string) {
	if launcher == "" || model == "" {
		return
	}
	resolved := n.claudeModelArg(launcher, model)
	n.mu.Lock()
	n.noteUnavailable(launcher, model)
	if resolved != "" && resolved != model {
		n.noteUnavailable(launcher, resolved)
	}
	if f := n.fallbacks[id]; f != nil && f.launcher == launcher && f.to.Model == model {
		delete(n.fallbacks, id)
	}
	n.mu.Unlock()
}

// clearStalePersistedModel clears session id's persisted Model when it still names badModel on launcher, resetting
// ModelFingerprint to "launcher-default" so the next turn starts cleanly on the launcher's default model.
func (n *Node) clearStalePersistedModel(id, launcher, badModel string) bool {
	if id == "" || badModel == "" || n.state == nil {
		return false
	}
	cleared := false
	n.state.update(id, func(v *sessionState) bool {
		if v.Model != badModel || (launcher != "" && v.Launcher != "" && v.Launcher != launcher) {
			return false
		}
		v.Model = ""
		v.ModelEffort = ""
		v.ModelFingerprint = "launcher-default"
		v.ModelFromRecovery = false
		cleared = true
		return true
	})
	return cleared
}

// sanitizePersistedModel resets a persisted sessionState.Model to the launcher default when reuse would trap the
// conversation on a stale/unavailable/recovery-selected model (#15622). Explicit per-turn choices never reach it.
func (n *Node) sanitizePersistedModel(ctx context.Context, id, launcher string, st sessionState, execution *modelExecution, crossEngine, followsSetting bool, callerEffort string) {
	model := execution.Model
	if model == "" {
		return
	}
	drop := func(reason string) {
		n.logger.Printf("assistant %s: dropping persisted model %q on %s (%s); falling back to launcher default", short(id), model, launcher, reason)
		execution.Model = ""
		execution.Effort = callerEffort
		execution.UseEffort = true
		execution.Fingerprint = "launcher-default"
		execution.PersistedModel = false
	}
	if !proto.ValidModelID(model) {
		drop("invalid model id")
		return
	}
	if n.isModelUnavailable(launcher, model) {
		drop("marked unavailable")
		return
	}
	if resolved := n.claudeModelArg(launcher, model); resolved != "" && resolved != model && n.isModelUnavailable(launcher, resolved) {
		drop("resolved model marked unavailable")
		return
	}
	if st.ModelFromRecovery {
		drop("persisted from automatic recovery")
		return
	}
	if r := st.ModelRecovery; modelRecoveryTargetsModel(r, model) {
		if !crossEngine && r.From != "" && r.From != model && proto.ValidModelID(r.From) && !n.isModelUnavailable(launcher, r.From) &&
			n.persistedModelAvailableOnLauncher(ctx, launcher, r.From, false) {
			n.logger.Printf("assistant %s: restoring configured model %q in place of recovery model %q on %s", short(id), r.From, model, launcher)
			execution.Model = r.From
			return
		}
		drop("persisted from model recovery")
		return
	}
	if agent, err := n.assistantAgent(ctx, launcher); err == nil && agent == "claude" {
		if _, err := n.resolveClaudeModelArg(ctx, launcher, model); err != nil {
			drop("unresolved tier alias")
			return
		}
	}
	if !crossEngine {
		return
	}
	// The request's options belonged to a different engine, but the saved model may belong to the launcher we
	// are actually resuming on. For a session that follows global settings, require proof from that launcher
	// before reusing a saved model; an unknown legacy model still falls back to the launcher's default.
	if !n.persistedModelAvailableOnLauncher(ctx, launcher, model, followsSetting) {
		drop("not in launcher configuration or catalog")
	}
}

// persistedModelAvailableOnLauncher reports whether a persisted model is valid for launcher without spawning a CLI
// probe. The pure matching rules live in assistantrecovery.PersistedModelAvailable; this shell supplies the Node
// lookups.
func (n *Node) persistedModelAvailableOnLauncher(ctx context.Context, launcher, model string, requireKnown bool) bool {
	return assistantrecovery.PersistedModelAvailable(ctx, launcher, model, requireKnown,
		n.managedLauncher, n.resolveClaudeModelArg, n.cachedLauncherModels, managedConfiguredModels)
}

// managedConfiguredModels is the node shell for the pure configured-model identity set; providerEnv stays in the
// launcher environment layer and is injected.
func managedConfiguredModels(l proto.ManagedLauncher) map[string]bool {
	return assistantrecovery.ManagedConfiguredModels(l, providerEnv)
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
