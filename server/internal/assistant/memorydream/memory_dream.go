package memorydream

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/provenance"
	"github.com/nwverse/persona/server/internal/assistant/memoryquality"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/spaceborrow"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type (
	memoryDreamSource = assistantwire.MemoryDreamSource
	memoryDreamKind   = assistantwire.MemoryDreamKind
	memoryDreamState  = assistantwire.MemoryDreamState
	memoryDreamReason = assistantwire.MemoryDreamReason
)

const (
	dreamStyle       = assistantwire.MemoryDreamKindCommunicationStyle
	dreamNoChange    = assistantwire.MemoryDreamStateNoChange
	dreamChanged     = assistantwire.MemoryDreamStateChanged
	dreamFailed      = assistantwire.MemoryDreamStateFailed
	dreamInterrupted = assistantwire.MemoryDreamReasonInterrupted
)

// Binding is what a memory dreaming pass reads of the owner's settings: the computer the assistant is set to
// run on, the main conversation, whether memory dreaming is on (the saved choice, else the manager's default), and the
// computer confirmed to hold the main conversation. That last one is worked out from the same settings, and only when
// a pass asks for it (mainMachine), since working it out may ask the computers for their sessions. The zero
// Binding has no main conversation and dreaming off.
type Binding struct {
	machine  string
	main     string
	dreaming bool
	confirm  func(context.Context) string
	// supervision is the root's shared supervised directory, constructed with the same restricted-origin
	// closure used by every other supervisor path. The component reads active seats through it so the safety
	// filtering is reused, not re-implemented.
	supervision    supervisionstore.Directory
	hasSupervision bool
	// leaderMachine resolves a seat whose projection machine_id is empty through the root's authoritative
	// conversation-machine lookup (the same directionMachine chain the root mapping used before sinking).
	leaderMachine func(context.Context, string) string
}

// NewBinding is the binding of settings that name machine and main, with memory dreaming on or off; confirm
// works out the computer confirmed to hold main by the same settings ("" for none).
func NewBinding(machine, main string, dreaming bool, confirm func(context.Context) string) Binding {
	return Binding{machine: machine, main: main, dreaming: dreaming, confirm: confirm}
}

// WithLeaderSources attaches the shared supervised directory used by the opt-in leader pass and the root's
// authoritative machine lookup for seats whose projection omits machine_id. The pass itself reads the switch from
// the component store; attaching sources never enables anything.
func (b Binding) WithLeaderSources(dir supervisionstore.Directory, resolveMachine func(context.Context, string) string) Binding {
	b.supervision = dir
	b.hasSupervision = true
	b.leaderMachine = resolveMachine
	return b
}

// mainMachine is the computer confirmed to hold the main conversation; "" when none is.
func (b Binding) mainMachine(ctx context.Context) string {
	if b.confirm == nil {
		return ""
	}
	return b.confirm(ctx)
}

// Loop runs the memory dreaming until ctx ends: it settles the runs a restart or a lost reply left open, then every
// five minutes settles them again and runs the preferences and the style passes.
func (c *Component) Loop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	c.recoverMemoryDreamRuns(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.memoryDreamTick(ctx)
		}
	}
}

func (c *Component) memoryDreamTick(ctx context.Context) {
	c.recoverMemoryDreamRuns(ctx)
	run, cancel := context.WithTimeout(ctx, 90*time.Second)
	c.memoryDream(run)
	cancel()
	if ctx.Err() == nil {
		styleRun, styleCancel := context.WithTimeout(ctx, memoryDreamStyleTimeout)
		defer styleCancel()
		c.memoryDreamStyle(styleRun)
	}
}

// recoveryResumeOnly decides whether a recovered preference intent may only resume an existing node receipt. The
// binding-main drift check applies to the main-chat scope only: a leader run's progress session is intentionally not
// b.main, and treating that as drift forced every recovered leader write into resume_only, which could cancel the
// prepared update when no receipt existed.
func recoveryResumeOnly(agedOut, mainDrift, cannotCommit, busy, leaderScope bool) bool {
	if agedOut || cannotCommit || busy {
		return true
	}
	return mainDrift && !leaderScope
}

func (c *Component) memoryDreamCanCommit(ctx context.Context, b Binding, machine string) bool {
	current := c.host.Binding(ctx)
	return ctx.Err() == nil && current.main == b.main && c.host.SameMachine(current.machine, machine) &&
		c.host.SameMachine(current.mainMachine(ctx), machine) &&
		!c.host.Hello(ctx).Assistant.Standby && current.dreaming
}

func (c *Component) dreamTarget(ctx context.Context, b Binding) (string, string, memoryDreamReason) {
	machine := b.mainMachine(ctx)
	if b.main == "" || machine == "" || !c.host.SameMachine(machine, b.machine) {
		return "", "", assistantwire.MemoryDreamReasonNoConversation
	}
	d, ok := c.host.Device(ctx, machine)
	if !ok || !d.Online && !d.Reachable {
		return "", "", assistantwire.MemoryDreamReasonComputerOffline
	}
	chat, ok := c.host.Session(ctx, machine, b.main)
	if !ok || !chat.Assistant || spaceOf(chat) != "" {
		return "", "", assistantwire.MemoryDreamReasonNoConversation
	}
	if (chat.Status != proto.StatusDone && chat.Status != proto.StatusIdle) || chat.State == proto.StateWorking ||
		chat.State == proto.StateNeedsYou || chat.PendingInteractions > 0 {
		return "", "", assistantwire.MemoryDreamReasonConversationBusy
	}
	cwd := c.host.SpaceCwd(ctx, d, "")
	if cwd == "" {
		return "", "", assistantwire.MemoryDreamReasonComputerOffline
	}
	return machine, cwd, ""
}

func (c *Component) memoryDream(ctx context.Context) {
	b, st := c.host.Binding(ctx), c.host.Store()
	if st == nil || c.host.Hello(ctx).Assistant.Standby || !b.dreaming {
		return
	}
	journal := At(st)
	machine, cwd, reason := c.dreamTarget(ctx, b)
	if reason != "" {
		if err := journal.Wait(ctx, reason, time.Time{}); err != nil {
			c.host.Logf("memory dreaming: save waiting state: %v", err)
		}
		return
	}
	preferencesWithEvidenceGate(st, dreamHost{c, b}).Run(ctx, machine, b.main, cwd, c.host.ManagerID())
	// The leader source is opt-in via the component store key and only runs when the root attached the shared
	// supervised directory. The switch is read here so no root Settings field is needed.
	if leadersEnabled(ctx, st) && b.hasSupervision {
		c.memoryDreamLeaders(ctx, b, machine, cwd, st)
	}
}

// maxLeaderDreamPasses bounds one tick's leader passes so a large fleet cannot exceed the tick budget or spend an
// unbounded model budget. Leaders keep their own daily watermark and are revisited on later ticks.
const maxLeaderDreamPasses = 2

// memoryDreamLeaders distills explicit corrections from idle direction-leader conversations. Only leaders hosted on
// the assistant's confirmed machine are processed here: the consolidated note stays the assistant's own dreaming.md
// (same machine and cwd as the main pass), while each leader transcript is read through its own session and watermark.
// Runs are serial because the run journal holds a single active operation.
//
// The per-tick cap counts only leaders that are actually due (daily watermark elapsed) and have new user text. Skipped
// seats never consume the cap, so two already-caught-up leaders cannot starve later seats. Space rows (Health and any
// other space) and rows whose space/eligibility cannot be read are excluded fail closed, matching the main pass.
func (c *Component) memoryDreamLeaders(ctx context.Context, b Binding, machine, cwd string, st Store) {
	targets := leaderTargets(ctx, b.supervision, b)
	// Resolve reachability through the Host's device lookup; cwd for the sink is the assistant cwd already used
	// by the main pass, so leader candidates only need the machine/online facts here.
	for i := range targets {
		if dev, ok := c.host.Device(ctx, targets[i].machine); ok {
			targets[i].online = dev.Online || dev.Reachable
		}
	}
	dh := dreamHost{c, b}
	busy := func(session string) bool { return c.host.SessionBusy(ctx, machine, session) }
	now := time.Now().UTC()
	eligible := make([]dreamLeaderTarget, 0, len(targets))
	for _, leader := range targets {
		if ctx.Err() != nil {
			return
		}
		if !dreamLeaderBasicEligible(leader, b.main, machine, c.host.SameMachine, busy) {
			continue
		}
		// Validate the live session row before reading its transcript: a space conversation (Health included) must
		// never flow into the shared regular dreaming note, and an unknown row fails closed.
		row, ok := c.host.Session(ctx, leader.machine, leader.session)
		if !c.leaderSpaceEligible(ctx, row, ok) {
			continue
		}
		eligible = append(eligible, leader)
	}
	// The cap counts only seats that actually have a pass-worthy input. The probe reads the watermark and transcript;
	// a false result (not due / no new text / read error) skips the seat without consuming the cap, so two idle
	// head-of-list leaders cannot starve later seats.
	passes := pickLeaderPasses(eligible, maxLeaderDreamPasses, func(leader dreamLeaderTarget) bool {
		return c.leaderHasNewInput(ctx, dh, st, leader, now)
	})
	for _, leader := range passes {
		if ctx.Err() != nil {
			return
		}
		p := preferencesWithEvidenceGate(st, dh).
			WithProgressKey(LeaderProgressKey(leader.session)).
			WithScope(progressScopeLeader)
		p.Run(ctx, machine, leader.session, cwd, c.host.ManagerID())
	}
}

// leaderSpaceEligible is the fail-closed space gate for a leader seat. It requires a live row whose subdirectory-aware
// working space is empty (Health and every other space, including a space subdirectory, excluded), and then asks the
// authoritative ConversationRowSpace resolution to positively confirm the regular space as known and empty. The second
// check closes the unresolved logical-placeholder case: fleetSessionRow can return ok=true with empty Space/Cwd when
// LogicalRowSpace cannot establish the segment's space, where runSpace alone would admit an unresolved possibly-private
// leader into the shared regular note. This mirrors the known-and-empty predicate filterMemoryDreamSources applies.
func (c *Component) leaderSpaceEligible(ctx context.Context, row proto.Session, ok bool) bool {
	if !ok || runSpace(row) != "" {
		return false
	}
	space, known := c.host.ConversationRowSpace(ctx, row)
	return leaderSpaceAllowed(row, true, space, known)
}

// leaderSpaceAllowed is the pure predicate behind leaderSpaceEligible. The row-level runSpace check and the
// authoritative resolution must both name the regular space; an unknown authoritative space fails closed.
func leaderSpaceAllowed(row proto.Session, rowOK bool, authoritativeSpace string, spaceKnown bool) bool {
	return rowOK && runSpace(row) == "" && spaceKnown && authoritativeSpace == ""
}

// pickLeaderPasses walks targets in stable order and returns at most limit targets for which probe is true. Probe
// rejections do not consume the limit: the per-tick cap applies to actual passes, not to the first cheaply eligible
// seats.
func pickLeaderPasses(targets []dreamLeaderTarget, limit int, probe func(dreamLeaderTarget) bool) []dreamLeaderTarget {
	out := make([]dreamLeaderTarget, 0, min(limit, len(targets)))
	for _, target := range targets {
		if len(out) >= limit {
			break
		}
		if probe(target) {
			out = append(out, target)
		}
	}
	return out
}

// leaderHasNewInput reports whether a leader is due for its daily pass and has new user text beyond its watermark. It
// performs the same due/scope/input checks Preferences.Run uses, so the cap decision matches the pass that follows.
func (c *Component) leaderHasNewInput(ctx context.Context, dh dreamHost, st Store, leader dreamLeaderTarget, now time.Time) bool {
	key := LeaderProgressKey(leader.session)
	var progress Progress
	if _, err := st.Setting(ctx, key, &progress); err != nil {
		c.host.Logf("memory dreaming: read leader progress: %v", err)
		return false
	}
	if !progress.CheckedAt.IsZero() && now.Before(progress.CheckedAt.Add(Interval)) {
		return false
	}
	scanSeq := progress.Seq
	if progress.Machine != leader.machine || progress.Session != leader.session {
		scanSeq = 0
	}
	page, err := dh.Recent(ctx, leader.machine, leader.session)
	if err != nil {
		c.host.Logf("memory dreaming: leader recent: %v", err)
		return false
	}
	// Mirror Preferences.Run's watermark reset exactly: a changed transcript history (compaction / logical
	// history id) restarts the sequence, otherwise the cap probe could see no delta and skip a seat the real
	// pass would re-scan.
	if scanSeq != 0 && page.History != "" && progress.History != "" && progress.History != page.History {
		scanSeq = 0
	}
	batch := collectMessages(spaceborrow.Without(leader.session, page.Items), scanSeq, dh.Message)
	return len(batch.messages) > 0
}

// checkpointKeyForRun returns the watermark setting a finished run checkpoints to. The main chat keeps the legacy
// ProgressKey; a direction-leader run uses that session's own key, so recovery of an interrupted leader run never
// overwrites the main chat's checkpoint. The persisted Scope decides first; only pre-Scope legacy intents fall back to
// the session-vs-current-main heuristic.
func checkpointKeyForRun(run Run, main string) string {
	if run.Change != nil && run.Change.Progress != nil && recoveryLeaderScope(run.Change.Progress, main) &&
		run.Change.Progress.Session != "" {
		return LeaderProgressKey(run.Change.Progress.Session)
	}
	return ProgressKey
}

// recoveryLeaderScope reports whether a recovered progress record belongs to a direction leader for checkpoint-key
// routing. New intents carry an explicit Scope; legacy intents (Scope empty) keep the session-vs-main heuristic.
func recoveryLeaderScope(progress *Progress, currentMain string) bool {
	if progress == nil {
		return false
	}
	switch progress.Scope {
	case progressScopeLeader:
		return true
	case progressScopeMain:
		return false
	default:
		return progress.Session != "" && progress.Session != currentMain
	}
}

// explicitLeaderScope is the strict scope signal used to exempt a recovery from the main-chat drift safeguard. Only a
// record that explicitly says leader qualifies: an explicit main scope and every pre-Scope legacy intent stay under
// the drift protection. A legacy record whose session differs from the rotated current main is indistinguishable from a
// rotated-away main run, so failing toward the main safeguard is the privacy-safe choice (at most one upgrade-window
// leader recovery is canceled and retried on its next daily pass; a stale full write to the shared note is not).
func explicitLeaderScope(progress *Progress) bool {
	return progress != nil && progress.Scope == progressScopeLeader
}

// dreamLeaderBasicEligible applies the cheap seat-level filters: non-empty, not the main chat, hosted on the
// assistant's confirmed machine, online and not busy. Space/live-row and due/input checks happen separately in the
// scheduling loop because they need a session read or the watermark store.
func dreamLeaderBasicEligible(leader dreamLeaderTarget, main, machine string, sameMachine func(string, string) bool, busy func(string) bool) bool {
	if leader.session == "" || leader.session == main {
		return false
	}
	if leader.machine == "" || !sameMachine(leader.machine, machine) || !leader.online {
		return false
	}
	if busy(leader.session) {
		return false
	}
	return true
}

// selectDreamLeaders picks at most maxLeaderDreamPasses leaders that may be distilled in one tick using only the cheap
// seat-level filters. It remains for unit coverage of the filter/cap rule; production scheduling additionally checks
// live space, due state and new input so skipped seats do not consume the cap.
func selectDreamLeaders(leaders []dreamLeaderTarget, main, machine string, sameMachine func(string, string) bool, busy func(string) bool) []dreamLeaderTarget {
	out := make([]dreamLeaderTarget, 0, maxLeaderDreamPasses)
	for _, leader := range leaders {
		if len(out) >= maxLeaderDreamPasses {
			break
		}
		if dreamLeaderBasicEligible(leader, main, machine, sameMachine, busy) {
			out = append(out, leader)
		}
	}
	return out
}

type dreamHost struct {
	c *Component
	b Binding
}

func (h dreamHost) Recent(ctx context.Context, machine, session string) (Page, error) {
	var page Page
	err := h.c.host.Call(ctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": session, "turns": 8, "lazy_images": true}, &page)
	return page, err
}

func (h dreamHost) Memory(ctx context.Context, machine, cwd string) (Snapshot, error) {
	var snapshot Snapshot
	err := h.c.host.Call(ctx, machine, assistantwire.DeviceAssistantMemory, map[string]any{"op": "dream-read", "cwd": cwd}, &snapshot)
	return snapshot, err
}

type memoryDreamJSONModel interface {
	JSONMax(context.Context, string, string, int, any) error
}

func (h dreamHost) Generate(ctx context.Context, input string) (string, error) {
	return generateMemoryDream(ctx, h.c.host.Models().PurposeModel("kb"), input)
}

func generateMemoryDream(ctx context.Context, model memoryDreamJSONModel, input string) (string, error) {
	var result struct {
		Body string `json:"body"`
	}
	err := model.JSONMax(ctx, prompts.RenderMemoryDream(), input, 1800, &result)
	return result.Body, err
}

func (h dreamHost) GenerateEvidence(ctx context.Context, input string) (preferenceEvidenceResult, error) {
	return generatePreferenceEvidence(ctx, h.c.host.Models().PurposeModel("kb"), input)
}

func generatePreferenceEvidence(ctx context.Context, model memoryDreamJSONModel, input string) (preferenceEvidenceResult, error) {
	var result preferenceEvidenceResult
	err := model.JSONMax(ctx, prompts.RenderMemoryDreamEvidence(), input, 1800, &result)
	return result, err
}

func (h dreamHost) CanWrite(ctx context.Context, machine, session string) bool {
	return h.c.memoryDreamCanCommit(ctx, h.b, machine) && !h.c.host.SessionBusy(ctx, machine, session)
}

func (h dreamHost) Apply(ctx context.Context, run Run, change Change, resumeOnly bool) (WriteState, error) {
	return h.c.applyMemoryDream(ctx, run, change, resumeOnly)
}

func (h dreamHost) Message(it proto.Item) (string, bool) { return h.c.host.UserText(it) }
func (h dreamHost) Log(line string, args ...any)         { h.c.host.Logf(line, args...) }
func (h dreamHost) Nonce() string                        { return randomHex(12) }

func (c *Component) applyMemoryDream(ctx context.Context, run Run, change Change, resumeOnly bool) (WriteState, error) {
	var out WriteResult
	err := c.host.Call(ctx, change.Progress.Machine, assistantwire.DeviceAssistantMemory, map[string]any{
		"op": "dream-apply", "cwd": change.Cwd, "revision": change.Revision,
		"operation_id": run.ID, "content": change.After, "resume_only": resumeOnly,
	}, &out)
	return out.State, err
}

func (c *Component) prepareMemoryDreamChange(ctx context.Context, run Run, change Change) error {
	return At(c.host.Store()).Prepare(ctx, run, change)
}

func (c *Component) finishMemoryDreamRun(ctx context.Context, run Run, state memoryDreamState, reason memoryDreamReason) error {
	now := time.Now()
	var err error
	if run.Kind == dreamStyle {
		err = At(c.host.Store()).FinishWithStyleCheckpoint(ctx, run, state, reason, now, memoryDreamStyleKey)
	} else {
		var checkpoint Checkpoint
		if state != dreamFailed {
			// A leader run checkpoints to its own per-session watermark; the main chat keeps the legacy key.
			checkpoint = preferenceCheckpoint(checkpointKeyForRun(run, c.host.Binding(ctx).main))
		}
		err = At(c.host.Store()).Finish(ctx, run, state, reason, now, checkpoint)
	}
	if err != nil {
		return err
	}
	if run.Change != nil && run.Change.ProposalID != "" {
		ps := ProposalsAt(c.host.Store())
		if state == dreamChanged {
			_, _ = ps.SettleFromRun(ctx, run.Change.ProposalID, run.ID, now)
		} else {
			_ = ps.ReleaseApplying(ctx, run.Change.ProposalID, run.ID)
		}
	}
	return nil
}

func (c *Component) recoverMemoryDreamRuns(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 45*time.Second)
	defer cancel()
	if c.host.Store() == nil || c.host.Hello(ctx).Assistant.Standby {
		return
	}
	At(c.host.Store()).recover(ctx, c.isInFlightRun, c.isInFlightUndo, c.memoryDreamOutcome, c.finishMemoryDreamRun, c.finishMemoryDreamUndo, c.host.Logf)
	if err := reconcileClaimedProposals(ctx, c.host.Store(), time.Now().UTC(), 30*time.Second, c.isInFlightRun); err != nil {
		c.host.Logf("memory dreaming: reconcile proposals: %v", err)
	}
}

func (c *Component) memoryDreamOutcome(ctx context.Context, run Run) (memoryDreamState, memoryDreamReason, error) {
	if run.Change == nil {
		return dreamFailed, dreamInterrupted, nil
	}
	if run.Kind == dreamStyle {
		return c.recoverMemoryDreamStyle(ctx, run, *run.Change)
	}
	change := *run.Change
	if change.After == "" {
		return dreamNoChange, "", nil
	}
	b := c.host.Binding(ctx)
	progress := change.Progress
	progressMachine, progressSession := "", ""
	if progress != nil {
		progressMachine, progressSession = progress.Machine, progress.Session
	}
	// Only an explicitly persisted leader scope is exempt from the main-drift safeguard. New intents carry Scope;
	// pre-Scope intents stay under the drift guard because a rotated-away main is indistinguishable from a legacy
	// leader by session alone.
	isLeaderScope := explicitLeaderScope(progress)
	mainDrift := progress != nil && b.main != progressSession
	resumeOnly := recoveryResumeOnly(
		time.Since(run.StartedAt) >= 5*time.Minute,
		mainDrift,
		!c.memoryDreamCanCommit(ctx, b, progressMachine),
		c.host.SessionBusy(ctx, progressMachine, progressSession),
		isLeaderScope,
	)
	pStore, hasProv := provenance.StoreOf(c.host.Store())
	afterRaw, hasAfterRaw := dreamAfterRaw(change)
	var state WriteState
	var applyErr error
	blocked := false
	lockErr := provenance.WithArtifactLock(pStore, dreamArtifactID(progress.Machine, change.Cwd), func() error {
		if hasProv && !resumeOnly {
			if berr := ensureDreamBaselineLocked(ctx, pStore, progress.Machine, progress.Session, change); berr != nil {
				return berr
			}
			if hasAfterRaw {
				provReq := dreamProvenanceRequest(run.ID, progress.Machine, progress.Session, change, afterRaw)
				decision, gerr := provenance.GuardAutomatedWriteLocked(ctx, pStore, provReq, c.host.Logf)
				if gerr != nil {
					return gerr
				}
				if !decision.Allowed() {
					blocked = true
					return nil
				}
			} else if provenance.GuardMode() == assistantwire.ProvenanceGuardEnforce {
				pinned, perr := isOwnerPinnedDreamLocked(ctx, pStore, progress.Machine, change.Cwd)
				if perr != nil {
					return perr
				}
				if pinned {
					c.host.Logf("memory dreaming: skipping recovery of owner-pinned legacy intent %s in enforce mode without raw frontmatter", run.ID)
					blocked = true
					return nil
				}
			}
		}
		state, applyErr = c.applyMemoryDream(ctx, run, change, resumeOnly)
		if applyErr == nil && hasProv && state == Applied && hasAfterRaw {
			provReq := dreamProvenanceRequest(run.ID, progress.Machine, progress.Session, change, afterRaw)
			if rerr := recordDreamProvenanceDedupLocked(ctx, pStore, provReq, run.ID, afterRaw); rerr != nil {
				c.host.Logf("memory dreaming: record provenance on recovery: %v", rerr)
			}
		}
		return nil
	})
	if lockErr != nil {
		return dreamFailed, assistantwire.MemoryDreamReasonMemory, lockErr
	}
	if blocked {
		return dreamNoChange, "", nil
	}
	result, reason := Outcome(state)
	return result, reason, applyErr
}

// Routes registers the memory dreaming's review routes: the runs' status and undo, and the proposals' list, approval
// and rejection.
func (c *Component) Routes() {
	memorycontrols.Serve(c.host)
	memoryquality.Serve(c.host.Handle)
	Serve(c.host.Handle, requestrole.Full, c.writeMemoryDreamStatus, func(ctx context.Context, id string) (assistantwire.MemoryDreamUndo, error) {
		if c.host.Hello(ctx).Assistant.Standby {
			return "", ErrUnavailable
		}
		releaseUndo := c.trackInFlightUndo(assistantwire.MemoryDreamOperationID(id))
		defer releaseUndo()
		entry, err := At(c.host.Store()).RequestUndo(ctx, id, time.Now())
		if err != nil || entry.Undo != assistantwire.MemoryDreamUndoPending {
			return entry.Undo, err
		}
		return c.finishMemoryDreamUndo(ctx, entry)
	})
	ServeProposals(
		c.host.Handle,
		requestrole.Full,
		func(ctx context.Context) (assistantwire.MemoryDreamProposalsResponse, error) {
			return c.listMemoryDreamProposals(ctx)
		},
		func(ctx context.Context, id assistantwire.MemoryDreamProposalID) (assistantwire.MemoryDreamProposalDecisionResponse, error) {
			return c.approveMemoryDreamProposal(ctx, id)
		},
		func(ctx context.Context, id assistantwire.MemoryDreamProposalID) (assistantwire.MemoryDreamProposalDecisionResponse, error) {
			return c.rejectMemoryDreamProposal(ctx, id)
		},
	)
}

func (c *Component) writeMemoryDreamStatus(w http.ResponseWriter, r *http.Request, code int) {
	ctx := r.Context()
	b := c.host.Binding(ctx)
	var reason memoryDreamReason
	if b.main == "" {
		reason = assistantwire.MemoryDreamReasonNoConversation
	}
	status, err := At(c.host.Store()).Status(ctx, b.dreaming, reason, time.Now())
	if err != nil {
		WriteStatus(w, code, status, err)
		return
	}
	references := c.filterMemoryDreamSources(ctx, &status)
	// A deletion can commit while visibility is being checked. Serialize the final
	// tombstone check and response with deletion without holding the lock over node reads.
	release := c.host.HoldDeletes()
	defer release()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err = ProtectDeletedSources(&status, c.host.ManagerID(), references, func(id string) (bool, error) {
		err := c.host.ConversationIDAvailable(ctx, id)
		if durablehistory.IsConversationDeleted(err) {
			return true, nil
		}
		return false, err
	})
	WriteStatus(w, code, status, err)
}

// A link from personal memory must still reach a conversation visible in that space.
func (c *Component) filterMemoryDreamSources(ctx context.Context, status *assistantwire.MemoryDreamStatus) [][]string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	visibility := sync.OnceValues(func() (*assistantwire.InboxVisibilityConfig, error) {
		inbox, err := c.host.QueryInboxConfig(ctx)
		return inbox.Visibility, err
	})
	devices := sync.OnceValue(func() []assistantwire.Device { return c.host.DeviceList(ctx) })
	return FilterSources(status, c.host.ManagerID(), func(kind memoryDreamKind, machine, id string) bool {
		if ctx.Err() != nil || !validSessionID(id) || c.host.ConversationIDAvailable(ctx, id) != nil ||
			c.host.ConversationAvailable(ctx, machine, id) != nil || c.host.ShadowedAssistant(ctx, machine, id) ||
			c.host.JustMeNow(machine, id) {
			return false
		}
		row, ok := c.host.HistorySession(ctx, machine, id)
		if !ok || !c.host.IsAssistantRow(row) || row.IsDeleted() || runSpace(row) != "" {
			return false
		}
		space, known := c.host.ConversationRowSpace(ctx, row)
		if !known || space != "" {
			return false
		}
		noted, err := c.host.ReadNotedSpaces(ctx, []string{id})
		if err != nil || noted[id] != "" {
			return false
		}
		if kind == dreamStyle {
			vis, err := visibility()
			return err == nil && !c.host.OriginBlocked(ctx, machine, id, vis, devices())
		}
		return kind == assistantwire.MemoryDreamKindPreferences
	}, c.visibleMemoryDreamMessage(ctx))
}

// Verify a logical message through the same reader as the conversation page. This also
// withholds anchors into retired segments that the user cleared from the visible history.
func (c *Component) visibleMemoryDreamMessage(ctx context.Context) func(string, string, string) bool {
	index := sync.OnceValues(func() (map[[2]string]*db.LogicalConversation, error) {
		return c.host.LogicalIndex()
	})
	return func(machine, session, item string) bool {
		rows, err := index()
		if err != nil || ctx.Err() != nil {
			return false
		}
		logical, err := c.host.PhysicalLogicalIndex(rows, machine, session)
		if err != nil {
			return false
		}
		if logical == nil {
			_, _, scoped := proto.ParseSegmentItemID(item)
			return !scoped
		}
		var message proto.Item
		if err := c.host.Call(ctx, machine, "session.item", map[string]any{"session_id": session, "item_id": item}, &message); err != nil {
			return false
		}
		return message.ID == item && (logical.ClearFloorSeq == nil || message.Seq > *logical.ClearFloorSeq)
	}
}

func (c *Component) finishMemoryDreamUndo(ctx context.Context, entry Entry) (assistantwire.MemoryDreamUndo, error) {
	change := *entry.Change
	if entry.Kind == dreamStyle {
		state, err := c.undoMemoryDreamStyle(ctx, entry.MemoryDreamRunIntent, change)
		return c.settleMemoryDreamUndo(ctx, entry, state, err)
	}
	var machine, session string
	if change.Progress != nil {
		machine, session = change.Progress.Machine, change.Progress.Session
	}
	pStore, hasProv := provenance.StoreOf(c.host.Store())
	var undo assistantwire.MemoryDreamUndo
	var undoErr error
	_ = provenance.WithArtifactLock(pStore, dreamArtifactID(machine, change.Cwd), func() error {
		var state WriteState
		var err error
		if change.Progress != nil {
			var out WriteResult
			err = c.host.Call(ctx, machine, assistantwire.DeviceAssistantMemory, map[string]any{
				"op": "dream-undo", "cwd": change.Cwd, "operation_id": entry.ID,
			}, &out)
			state = out.State
		}
		undo, undoErr = c.settleMemoryDreamUndo(ctx, entry, state, err)
		if undoErr != nil || undo != assistantwire.MemoryDreamUndoUndone || !hasProv {
			return nil
		}
		restored, hasBefore := dreamBeforeRaw(change)
		if !hasBefore {
			c.host.Logf("memory dreaming: skipping undo provenance for %s: legacy intent lacks raw frontmatter", entry.ID)
			return nil
		}
		undoLineage := assistantwire.ProvenanceLineageID(string(entry.ID) + ":undo")
		req := provenance.NewWriteRequest(
			assistantwire.ArtifactKindMemoryFile, dreamArtifactScope(machine, change.Cwd), "dreaming.md",
			assistantwire.ProvenanceSourceOwnerRollback, restored,
		).WithAuthor("owner").WithMachine(wireids.MachineID(machine)).WithSessionRef(session).WithLineage(undoLineage)
		if restored == "" && (change.AfterRaw == "" || strings.HasPrefix(change.AfterRaw, dreamNoteHeader)) {
			req = req.WithDeleteTombstone("memory dream undo removed " + string(entry.ID))
		} else {
			req = req.WithNote("memory dream undo " + string(entry.ID))
		}
		if rerr := recordDreamProvenanceDedupLocked(ctx, pStore, req, assistantwire.MemoryDreamOperationID(undoLineage), restored); rerr != nil {
			c.host.Logf("memory dreaming: record provenance on undo: %v", rerr)
		}
		return nil
	})
	return undo, undoErr
}

func (c *Component) settleMemoryDreamUndo(ctx context.Context, entry Entry, state WriteState, err error) (assistantwire.MemoryDreamUndo, error) {
	if err != nil {
		return assistantwire.MemoryDreamUndoPending, nil
	}
	undo := assistantwire.MemoryDreamUndoConflict
	if state == Undone {
		undo = assistantwire.MemoryDreamUndoUndone
	} else if state == Missing {
		undo = assistantwire.MemoryDreamUndoExpired
	} else if state != Conflict {
		return assistantwire.MemoryDreamUndoPending, errors.New("unknown memory organization undo receipt")
	}
	if err := At(c.host.Store()).FinishUndo(ctx, entry.ID, undo); err != nil {
		return undo, err
	}
	return undo, nil
}
