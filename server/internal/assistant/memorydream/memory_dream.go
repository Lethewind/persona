package memorydream

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/provenance"
	"github.com/nwverse/persona/server/internal/assistant/memoryquality"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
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
}

// NewBinding is the binding of settings that name machine and main, with memory dreaming on or off; confirm
// works out the computer confirmed to hold main by the same settings ("" for none).
func NewBinding(machine, main string, dreaming bool, confirm func(context.Context) string) Binding {
	return Binding{machine: machine, main: main, dreaming: dreaming, confirm: confirm}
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
			checkpoint = PreferenceCheckpoint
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
	resumeOnly := time.Since(run.StartedAt) >= 5*time.Minute || b.main != progress.Session ||
		!c.memoryDreamCanCommit(ctx, b, progress.Machine) || c.host.SessionBusy(ctx, progress.Machine, progress.Session)
	provReq := dreamProvenanceRequest(run.ID, progress.Machine, progress.Session, change)
	pStore, hasProv := provenance.StoreOf(c.host.Store())
	if hasProv && !resumeOnly {
		if berr := ensureDreamBaseline(ctx, pStore, progress.Machine, progress.Session, change); berr != nil {
			return dreamFailed, assistantwire.MemoryDreamReasonMemory, berr
		}
		decision, gerr := provenance.GuardAutomatedWrite(ctx, pStore, provReq, c.host.Logf)
		if gerr != nil {
			return dreamFailed, assistantwire.MemoryDreamReasonMemory, gerr
		}
		if !decision.Allowed() {
			return dreamNoChange, "", nil
		}
	}
	state, err := c.applyMemoryDream(ctx, run, change, resumeOnly)
	if err == nil && hasProv && state == Applied {
		if rerr := recordDreamProvenanceDedup(ctx, pStore, provReq, run.ID, dreamAfterRaw(change)); rerr != nil {
			c.host.Logf("memory dreaming: record provenance on recovery: %v", rerr)
		}
	}
	result, reason := Outcome(state)
	return result, reason, err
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
	var state WriteState
	var err error
	change := *entry.Change
	if entry.Kind == dreamStyle {
		state, err = c.undoMemoryDreamStyle(ctx, entry.MemoryDreamRunIntent, change)
	} else if change.Progress != nil {
		var out WriteResult
		err = c.host.Call(ctx, change.Progress.Machine, assistantwire.DeviceAssistantMemory, map[string]any{
			"op": "dream-undo", "cwd": change.Cwd, "operation_id": entry.ID,
		}, &out)
		state = out.State
	}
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
	if undo == assistantwire.MemoryDreamUndoUndone && entry.Kind != dreamStyle {
		if pStore, ok := provenance.StoreOf(c.host.Store()); ok {
			restored := dreamBeforeRaw(change)
			var machine, session string
			if change.Progress != nil {
				machine, session = change.Progress.Machine, change.Progress.Session
			}
			undoLineage := assistantwire.ProvenanceLineageID(string(entry.ID) + ":undo")
			note := "memory dream undo " + string(entry.ID)
			if restored == "" {
				note = "memory dream undo removed " + string(entry.ID)
			}
			req := provenance.NewWriteRequest(
				assistantwire.ArtifactKindMemoryFile, "", "dreaming.md",
				assistantwire.ProvenanceSourceOwnerRollback, restored,
			).WithAuthor("owner").WithMachine(wireids.MachineID(machine)).WithSessionRef(session).WithLineage(undoLineage).WithNote(note)
			if rerr := recordDreamProvenanceDedup(ctx, pStore, req, assistantwire.MemoryDreamOperationID(undoLineage), restored); rerr != nil {
				c.host.Logf("memory dreaming: record provenance on undo: %v", rerr)
			}
		}
	}
	return undo, nil
}
