package convswitch

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// conversations_switch coordinates batches; logical_switch.go remains the only
// engine-transition protocol. A batch is durable before its first operation, so
// a restart can replay the same per-conversation operation without duplicating a
// prepared process. Nothing here sends input or interrupts a running turn.
const conversationSwitchesKey = "assistant.conversation_switches"

var (
	errConversationSwitchBatchNotFound = errors.New("conversation switch batch not found")
	errConversationSwitchInvalid       = errors.New("invalid conversation switch")
)

// An item's outcome: ready to start, queued behind its conversation's turn, switching, switched or refused.
const (
	Ready     = "ready"
	Queued    = "queued"
	Switching = "switching"
	Switched  = "switched"
	Refused   = "refused"
)

// Refusal reasons for a fresh segment. They are both the item's Code and the suffix of its localized message in
// assistant-conversation_segments; "busy" remains the reason for the database contention and ordinary turn queue.
const (
	ReasonNeedsYou         = "needs_you"
	ReasonPendingSwitch    = "pending_switch"
	ReasonUnknown          = "unknown"
	ReasonBlocked          = "blocked"
	ReasonStateUnavailable = "state_unavailable"
)

// ConversationSwitchItem is one conversation's switch in a batch: its before-image, its target and how it went.
type ConversationSwitchItem struct {
	// Version is local to the saved item. Older records start at zero.
	Version        uint64                       `json:"item_version,omitempty"`
	ListedPick     bool                         `json:"listed_pick,omitempty"`
	ResetPick      bool                         `json:"reset_pick,omitempty"`
	Machine        string                       `json:"machine"`
	ConversationID string                       `json:"conversation_id"`
	ExpectedEpoch  int64                        `json:"expected_epoch"`
	Before         models.ConversationExecution `json:"before"`
	Target         models.ConversationExecution `json:"target"`
	OperationID    string                       `json:"operation_id,omitempty"`
	Outcome        string                       `json:"outcome"`
	// Phase projects the underlying logical switch operation's phase
	// ("preparing", "prepared", "active", "accepted", "rejected", "in_doubt"),
	// or "accepted"/"rejected" for synchronously settled non-preview items.
	// Omitted on previews and items that have not started an operation yet.
	Phase  string `json:"phase,omitempty"`
	Reason string `json:"reason,omitempty"`
	Code   string `json:"code,omitempty"`
	// FreshSegment explicitly selects a handoff and an empty new segment even when Before and Target are the same
	// execution. It stays on the item so restore_batch_id cannot turn that rotation back into an in-place pick.
	FreshSegment bool `json:"fresh_segment,omitempty"`
	// Level is how it switched (classifySwitch), once it started: a live switch or a resume keeps the epoch, a
	// handoff (and an item saved before levels) begins the next one.
	Level proto.SwitchLevel `json:"level,omitempty"`
	// SummarySource and SummaryFallback report how a handoff switch obtained its continuation summary once the
	// handoff has been built (omitted on live/resume switches, previews, and items before handoff preparation).
	SummarySource   proto.HandoffSummarySource `json:"summary_source,omitempty"`
	SummaryFallback string                     `json:"summary_fallback,omitempty"`

	// Cancel marks a restore of an item whose switch has not activated: it cancels the original operation
	// OperationID instead of starting a switch back. It is saved with its batch before the cancel runs, so a restart
	// finishes it (runConversationSwitchCancel).
	Cancel       bool                  `json:"cancel,omitempty"`
	BlockedInput *db.ConversationInput `json:"blocked_input,omitempty"`
}

// ConversationSwitchBatch is a batch of switches, saved before its first operation starts.
type ConversationSwitchBatch struct {
	ID        string                   `json:"id"`
	Space     string                   `json:"space,omitempty"`
	RestoreOf string                   `json:"restore_of,omitempty"`
	CreatedAt time.Time                `json:"created_at"`
	Items     []ConversationSwitchItem `json:"items"`
	// FirstTurn: an item's switch is done only when the target took its first input, which carries the switch's
	// summary of what went before; an activated item with none pending waits for one instead of being accepted idle.
	// The usage-limit fallback's batches (limit_fallback.go) are made so; a batch someone asks for is not.
	FirstTurn bool `json:"first_turn,omitempty"`
	// Fallback marks a batch that moves a stopped conversation to a backup launcher (limit_fallback.go).
	Fallback *ConversationSwitchFallback `json:"fallback,omitempty"`
	// MachineFallback marks a batch automatic cross-machine failover opened (machine_fallback.go).
	MachineFallback *ConversationSwitchMachineFallback `json:"machine_fallback,omitempty"`
	// AutoFresh marks a batch automatic idle fresh_segment rotation opened (internal/assistant/autofresh).
	AutoFresh *ConversationSwitchAutoFresh `json:"auto_fresh,omitempty"`
}

// ConversationSwitchState is the book's saved state (conversationSwitchesKey in persona_settings): its batches.
type ConversationSwitchState struct {
	Batches []ConversationSwitchBatch `json:"batches,omitempty"`
}

// ConversationSwitchReport is what the tool and the routes answer for a batch or a preview.
type ConversationSwitchReport struct {
	BatchID   string                   `json:"batch_id,omitempty"`
	Preview   bool                     `json:"preview,omitempty"`
	RestoreOf string                   `json:"restore_of,omitempty"`
	Settled   bool                     `json:"settled"`
	Note      string                   `json:"note,omitempty"`
	Items     []ConversationSwitchItem `json:"items"`
}

type conversationSwitchBook struct {
	mu        sync.Mutex
	writes    uint64
	starting  map[string]bool
	scheduled bool
	idle      bool
	// due: when a usage-limit fallback next needs a look though nothing is under way (its restore); zero: none.
	due                 time.Time
	autoFresh           segmentrotate.Book
	machineFallbackRate machineFallbackRateLimiter
}

// Cover the gap from observing no receipt to starting the operation. A
// competing pass skips this start without waiting or blocking other items.
func (b *conversationSwitchBook) tryStart(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.starting[id] {
		return false
	}
	if b.starting == nil {
		b.starting = make(map[string]bool)
	}
	b.starting[id] = true
	return true
}

func (b *conversationSwitchBook) finishStart(id string) {
	b.mu.Lock()
	delete(b.starting, id)
	b.mu.Unlock()
}

func (b *conversationSwitchBook) revision() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.writes
}

// remember caches only scheduling hints. A slow read cannot put newer work to
// sleep. Overlapping commits may return out of order, so let the next wake read
// the durable state if another write finished during this one.
func (b *conversationSwitchBook) remember(start uint64, state ConversationSwitchState, wrote bool) {
	idle := conversationSwitchStateIdle(state) && !limitFallbackPending(state)
	due := limitFallbackDue(state)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.writes == start {
		b.idle, b.due = idle, due
	} else if wrote {
		b.idle = false
	}
	if wrote {
		b.writes++
	}
}

// Rotations is the idle fresh_segment rotation's book: its cooldowns and backoffs, its clock and its policy
// override.
func (c *Component) Rotations() *segmentrotate.Book { return &c.conversationSwitches.autoFresh }

// ConversationsSwitchArgs are the tool's and the route's arguments: a forward switch, a restore or a batch's status.
type ConversationsSwitchArgs struct {
	ConversationIDs []string `json:"conversation_ids,omitempty"`
	Machine         string   `json:"machine_id,omitempty"`
	TargetMachine   string   `json:"target_machine_id,omitempty"`
	Runtime         string   `json:"runtime,omitempty"`
	Channel         string   `json:"channel,omitempty"`
	Launcher        string   `json:"launcher,omitempty"`
	Model           string   `json:"model,omitempty"`
	Effort          string   `json:"effort,omitempty"`
	PermissionMode  string   `json:"permission_mode,omitempty"`
	FreshSegment    bool     `json:"fresh_segment,omitempty"`
	Preview         bool     `json:"preview,omitempty"`
	RestoreBatchID  string   `json:"restore_batch_id,omitempty"`
	BatchID         string   `json:"batch_id,omitempty"`

	// space is set only by the MCP caller. Nil is the full-role HTTP scope.
	space *string
	// cancelUnfinished lets restore_batch_id cancel an item whose switch has not activated (#15317). Set for the
	// person's preview and execution; the usage-limit fallback's automatic restore plans as before and never cancels.
	cancelUnfinished bool
}

// Resolver finds conversation id on machine for a batch item, as the batch's caller may see it.
type Resolver func(ctx context.Context, machine, id string) (proto.Session, error)
type conversationSwitchConfirm func(string) (bool, string, error)

// LogicalSwitchRequest is what a logical switch of a conversation begins from (beginLogicalSwitch, logical_switch.go):
// the body of POST /api/v1/assistant/conversations/{id}/switch, what a batch item asks for, and the target a
// direction clear records. The switch store keeps it, marshalled, as the operation's Request (db.ConversationSwitch).
type LogicalSwitchRequest struct {
	ExpectedPickRevision *int64 `json:"-"`
	OperationID          string `json:"operation_id"`
	ExpectedEpoch        int64  `json:"expected_epoch"`
	MachineID            string `json:"machine_id"`
	// Runtime, Channel, Model and Effort are the spec the target segment runs (docs/assistant/execution-spec.md
	// "Execution identity"); Launcher is the alias that runs it, filled from the spec, or, from a caller that names
	// only a launcher, the one the spec is read from (specSwitchRequest).
	Runtime            string                     `json:"runtime,omitempty"`
	Channel            string                     `json:"channel,omitempty"`
	Launcher           string                     `json:"launcher"`
	Model              string                     `json:"model,omitempty"`
	Effort             string                     `json:"effort,omitempty"`
	PermissionMode     string                     `json:"permission_mode,omitempty"`
	ConfigDir          string                     `json:"config_dir,omitempty"`
	AllowOfflineSource bool                       `json:"allow_offline_source,omitempty"`
	FreshSegment       bool                       `json:"fresh_segment,omitempty"`
	Carry              assistantwire.SegmentCarry `json:"carry,omitempty"`              // Explicit in-place rotation only. Older switches always hand off.
	AutoFreshSegment   bool                       `json:"auto_fresh_segment,omitempty"` // manager-owned receipt metadata
	// Manager-owned evidence for rechecking an offline handoff after a restart.
	MachineFallback *ConversationSwitchMachineFallback `json:"machine_fallback,omitempty"`
	// FollowsDefault: a handoff of a conversation that follows the defaults onto their other kind of agent
	// (follow_handoff.go). Manager-owned: the target segment then gets no model of its own.
	FollowsDefault bool `json:"follows_default,omitempty"`
}

// NeedsFreshSegmentExecution reports whether a fresh_segment request relies on server-first resolution
// of the conversation's current execution (omitting machine_id or launcher/runtime/channel).
func (r LogicalSwitchRequest) NeedsFreshSegmentExecution() bool {
	return r.FreshSegment && (r.MachineID == "" || (r.Launcher == "" && r.Runtime == "" && r.Channel == ""))
}

// ApplyFreshSegmentExecution fills omitted target execution fields from the conversation's current execution.
func (r *LogicalSwitchRequest) ApplyFreshSegmentExecution(cur models.ConversationExecution) {
	if r.MachineID == "" {
		r.MachineID = cur.Machine
	}
	if r.Launcher == "" && r.Runtime == "" && r.Channel == "" {
		r.Runtime, r.Channel, r.Launcher = cur.Runtime, cur.Channel, cur.Launcher
	}
	if r.Model == "" {
		r.Model = cur.Model
	}
	if r.Effort == "" {
		r.Effort = cur.Effort
	}
	if r.PermissionMode == "" {
		r.PermissionMode = cur.PermissionMode
	}
}

func (a *ConversationsSwitchArgs) validate(status bool) error {
	a.Machine = strings.TrimSpace(a.Machine)
	a.TargetMachine = strings.TrimSpace(a.TargetMachine)
	a.Launcher = strings.TrimSpace(a.Launcher)
	a.Runtime, a.Channel = strings.TrimSpace(a.Runtime), strings.TrimSpace(a.Channel)
	a.Model = strings.TrimSpace(a.Model)
	a.Effort = strings.TrimSpace(a.Effort)
	a.PermissionMode = strings.TrimSpace(a.PermissionMode)
	a.RestoreBatchID = strings.TrimSpace(a.RestoreBatchID)
	a.BatchID = strings.TrimSpace(a.BatchID)
	for i := range a.ConversationIDs {
		a.ConversationIDs[i] = strings.TrimSpace(a.ConversationIDs[i])
	}
	if status {
		if a.BatchID == "" || a.RestoreBatchID != "" || len(a.ConversationIDs) != 0 || a.Machine != "" || a.TargetMachine != "" || a.Launcher != "" || a.Runtime != "" || a.Channel != "" || a.Model != "" || a.Effort != "" || a.PermissionMode != "" || a.FreshSegment || a.Preview {
			return errors.New("batch_id alone selects a batch status")
		}
		return nil
	}
	if a.BatchID != "" {
		return errors.New("batch_id is only for status; use restore_batch_id to restore")
	}
	if a.RestoreBatchID != "" {
		if len(a.ConversationIDs) != 0 || a.Machine != "" || a.TargetMachine != "" || a.Launcher != "" || a.Runtime != "" || a.Channel != "" || a.Model != "" || a.Effort != "" || a.PermissionMode != "" {
			return errors.New("restore_batch_id cannot be combined with conversation IDs or a target")
		}
		return nil
	}
	if len(a.ConversationIDs) == 0 || len(a.ConversationIDs) > 50 {
		return errors.New("name 1 to 50 conversation_ids, or use restore_batch_id")
	}
	if a.Launcher == "" && a.Runtime == "" && a.Channel == "" {
		return errors.New("a runtime and channel, or a launcher, is required for a forward switch")
	}
	seen := map[string]bool{}
	for _, id := range a.ConversationIDs {
		if id == "" || len(id) > 256 {
			return errors.New("conversation IDs must be nonempty and at most 256 bytes")
		}
		if seen[id] {
			return fmt.Errorf("conversation %s is named twice", id)
		}
		seen[id] = true
	}
	return nil
}

// normalizeMachines turns a machine id, display name or ssh alias in either machine field into the stable id the
// execution declarations and session lookups use. Unknown names fail before any target spec is projected, with the
// machines the caller could have named.
func (c *Component) normalizeMachines(ctx context.Context, a *ConversationsSwitchArgs) error {
	devices := c.host.DeviceList(ctx)
	if len(devices) == 0 {
		// Standalone and test hosts have no inventory to validate against. Keep an id (or a name the caller's
		// resolver may still understand) instead of rejecting every explicit machine.
		return nil
	}
	for _, value := range []*string{&a.Machine, &a.TargetMachine} {
		if *value == "" {
			continue
		}
		d, matches, err := assistantwire.ResolveMachine(devices, *value)
		if err != nil {
			args := i18n.Args{"machine": *value}
			key := "assistant-conversation_segments.unknown_machine"
			candidates := assistantwire.MachineCandidates(devices)
			if errors.Is(err, assistantwire.ErrAmbiguousMachine) {
				key = "assistant-conversation_segments.ambiguous_machine"
				candidates = assistantwire.MachineCandidates(matches)
			}
			args["machines"] = strings.Join(candidates, ", ")
			return fmt.Errorf("%w: %w", errConversationSwitchInvalid, i18n.Err(key, args))
		}
		*value = d.ID
	}
	return nil
}

// Load reads the book's saved state; found says whether there was any.
func (c *Component) Load(ctx context.Context) (ConversationSwitchState, bool, error) {
	var state ConversationSwitchState
	store := c.host.Store()
	if store == nil {
		return state, false, errors.New("no database")
	}
	found, err := store.Setting(ctx, conversationSwitchesKey, &state)
	return state, found, err
}

func (item ConversationSwitchItem) pending() bool {
	return item.Outcome == Queued || item.Outcome == Switching || item.Outcome == Ready
}

// ItemsSettled says no item of items is ready, queued or switching.
func ItemsSettled(items []ConversationSwitchItem) bool {
	for _, item := range items {
		if item.pending() {
			return false
		}
	}
	return true
}

func conversationSwitchStateIdle(state ConversationSwitchState) bool {
	for _, batch := range state.Batches {
		if !ItemsSettled(batch.Items) {
			return false
		}
	}
	return true
}

// Pending says a batch of state has an item of machine's conversation id that is not settled.
func Pending(state ConversationSwitchState, machine, id string) bool {
	for _, batch := range state.Batches {
		for _, item := range batch.Items {
			if item.Machine == machine && item.ConversationID == id && item.pending() {
				return true
			}
		}
	}
	return false
}

// PlanItem plans conversation id on machine's switch to target, refused with its reason when it cannot switch:
// freshSegment asks for a new segment even when the execution stays; require, for a restore, is the execution the
// conversation must still run.
func (s *Component) PlanItem(ctx context.Context, state ConversationSwitchState, _ ports.LogicalSwitchStore, machine, id string, target models.ConversationExecution, freshSegment bool, require *models.ConversationExecution, resolve Resolver) ConversationSwitchItem {
	return s.planItem(ctx, state, s.host.ConversationSwitch(), machine, id, target, freshSegment, require, resolve)
}

func (s *Component) planItem(ctx context.Context, state ConversationSwitchState, switches ConversationSwitch, machine, id string, target models.ConversationExecution, freshSegment bool, require *models.ConversationExecution, resolve Resolver) ConversationSwitchItem {
	item := ConversationSwitchItem{Machine: machine, ConversationID: id, Target: target, FreshSegment: freshSegment}
	refuse := func(reason string) ConversationSwitchItem {
		item.Outcome, item.Reason = Refused, reason
		return item
	}
	row, err := resolve(ctx, machine, id)
	if err != nil {
		return refuse(err.Error())
	}
	// MCP lookup accepts the same unambiguous prefixes as the other conversation tools.
	// Durable operations always use the resolved public identity, never the prefix.
	machine, id = cmp.Or(row.MachineID, machine), cmp.Or(row.SessionID, id)
	item.Machine, item.ConversationID = machine, id
	if Pending(state, machine, id) {
		return refuse("another batch switch is already queued or running")
	}
	if !row.Assistant || row.PaneID != "" || row.IsDeleted() || (item.FreshSegment && row.Archived) {
		return refuse("not an available Assistant conversation")
	}
	source, err := switches.Inspect(ctx, item.operation(), row)
	if err != nil {
		return refuse(err.Error())
	}
	item.ExpectedEpoch, item.Before = source.epoch, source.execution
	item.Target.Machine = cmp.Or(item.Target.Machine, item.Before.Machine)
	if require == nil {
		// advanceLogicalConversation inherits the source permission mode when omitted;
		// record that same effective mode so restore_batch_id's fence matches the prepared segment.
		item.Target.PermissionMode = cmp.Or(item.Target.PermissionMode, item.Before.PermissionMode)
	}
	if source.pending.id != "" {
		return refuse("another logical switch is still running")
	}
	if require != nil && !s.host.Models().SameExecutionNow(ctx, item.Before, *require) {
		return refuse(errChanged.Error())
	}
	outcome, reason := s.readiness(&item, row)
	item.Outcome = outcome
	if item.Outcome == Refused {
		item.Code, item.Reason = reason, s.host.Refusal(ctx, reason).Error()
	}
	return item
}

// An explicit fresh segment can wait for the current turn, but cannot outlive
// a pending decision. Recheck the same constraints when the queue wakes. The second return is the precise refusal
// reason (also the item's code), empty for ready and queued outcomes. With no pending decision, switch or blockage an
// offline source is fine: the new segment does not resume or depend on its old process, just like the non-fresh path.
func (s *Component) readiness(item *ConversationSwitchItem, row proto.Session) (outcome, reason string) {
	blocked, needsYou := s.host.ConversationSwitchBlocked(item.Machine, item.ConversationID, row, item.FreshSegment)
	if item.FreshSegment {
		switch {
		case row.State == proto.StateNeedsYou || needsYou:
			return Refused, ReasonNeedsYou
		case row.PendingSwitchValue() != nil:
			return Refused, ReasonPendingSwitch
		case row.State == proto.StateUnknown:
			return Refused, ReasonUnknown
		case blocked:
			return Refused, ReasonBlocked
		}
		if row.State == proto.StateOffline && row.Status == proto.StatusWorking {
			// StateOffline is the unified connection/session state; the last working status can be stale after the
			// link drops. It must not queue a fresh handoff forever, and a new segment does not resume that process.
			return Ready, ""
		}
		if row.Status == proto.StatusWorking || row.State == proto.StateWorking {
			return Queued, ""
		}
		switch row.Status {
		case proto.StatusOffline, proto.StatusIdle, proto.StatusDone:
			return Ready, ""
		default:
			return Refused, ReasonStateUnavailable
		}
	}
	if blocked || row.Status == proto.StatusWorking {
		return Queued, ""
	}
	return Ready, ""
}

func checkConversationSwitchUnique(items []ConversationSwitchItem) error {
	seen := map[string]bool{}
	for _, item := range items {
		key := item.Machine + "\x00" + item.ConversationID
		if seen[key] {
			return fmt.Errorf("%w: conversation %s resolves to the same conversation more than once", errConversationSwitchInvalid, item.ConversationID)
		}
		seen[key] = true
	}
	return nil
}

// Plan is read-only. In particular, preview neither
// reconciles old batches nor validates a target by starting a node operation.
func (c *Component) Plan(ctx context.Context, state ConversationSwitchState, a ConversationsSwitchArgs, resolve Resolver) ([]ConversationSwitchItem, error) {
	switches := c.host.ConversationSwitch()
	if switches == nil {
		return nil, c.host.Refusal(ctx, "unavailable")
	}
	if a.RestoreBatchID == "" {
		target := models.ConversationExecution{Machine: a.TargetMachine, Runtime: a.Runtime, Channel: a.Channel, Launcher: a.Launcher, Model: a.Model, Effort: a.Effort, PermissionMode: a.PermissionMode}
		if !proto.IsExternalLauncher(a.Launcher) {
			// The target is a spec: its alias and its empty dimensions are filled once, here, for every item.
			projectMachine := cmp.Or(a.TargetMachine, a.Machine)
			got, err := c.host.Models().ExecDecl(ctx).ProjectSpec(a.Launcher, proto.ExecutionSpec{Runtime: a.Runtime, Channel: a.Channel, Model: a.Model, Effort: a.Effort}, projectMachine)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", errConversationSwitchInvalid, err)
			}
			target.Launcher, target.Runtime, target.Channel, target.Model, target.Effort = got.Launcher, got.Spec.Runtime, got.Spec.Channel, got.Spec.Model, got.Spec.Effort
		}
		items := make([]ConversationSwitchItem, 0, len(a.ConversationIDs))
		for _, id := range a.ConversationIDs {
			items = append(items, c.planItem(ctx, state, switches, a.Machine, id, target, a.FreshSegment, nil, resolve))
		}
		return items, checkConversationSwitchUnique(items)
	}
	var original *ConversationSwitchBatch
	for i := range state.Batches {
		if state.Batches[i].ID == a.RestoreBatchID && (a.space == nil || state.Batches[i].Space == *a.space) {
			original = &state.Batches[i]
			break
		}
	}
	if original == nil {
		return nil, errConversationSwitchBatchNotFound
	}
	items := make([]ConversationSwitchItem, 0, len(original.Items))
	for _, old := range original.Items {
		if old.Outcome == Switching && a.cancelUnfinished {
			items = append(items, c.planConversationSwitchCancel(ctx, switches, old, resolve))
			continue
		}
		if old.Outcome != Switched {
			items = append(items, ConversationSwitchItem{Machine: old.Machine, ConversationID: old.ConversationID, Before: old.Target, Target: old.Before, Outcome: Refused, Reason: "the original batch item has not completed a switch"})
			continue
		}
		require := old.Target
		if require.PermissionMode == "" {
			require.PermissionMode = old.Before.PermissionMode
		}
		items = append(items, c.planItem(ctx, state, switches, old.Machine, old.ConversationID, old.Before, old.FreshSegment || a.FreshSegment, &require, resolve))
	}
	return items, checkConversationSwitchUnique(items)
}

// planConversationSwitchCancel plans restoring old, whose switch is under way, by cancelling that switch. It is
// read-only. Only a switch that has not activated its target can be cancelled, and only while the conversation is
// still at old's epoch on its saved before-image; anything else is refused as before, and an activated switch is
// restored once it settles.
func (s *Component) planConversationSwitchCancel(ctx context.Context, switches ConversationSwitch, old ConversationSwitchItem, resolve Resolver) ConversationSwitchItem {
	item := ConversationSwitchItem{Machine: old.Machine, ConversationID: old.ConversationID, ExpectedEpoch: old.ExpectedEpoch, Before: old.Before, Target: old.Before, OperationID: old.OperationID}
	refuse := func(reason string) ConversationSwitchItem {
		// The same shape as any other unfinished item restore_batch_id refuses.
		return ConversationSwitchItem{Machine: old.Machine, ConversationID: old.ConversationID, Before: old.Target, Target: old.Before, Outcome: Refused, Reason: reason}
	}
	key := old.operation()
	row, err := resolve(ctx, old.Machine, old.ConversationID)
	if err != nil {
		return refuse(err.Error())
	}
	source, err := switches.Inspect(ctx, key, row)
	if err != nil {
		return refuse(err.Error())
	}
	if !source.canCancel(key) {
		return refuse("the original batch item has not completed a switch")
	}
	if !s.host.Models().SameExecutionNow(ctx, source.execution, old.Before) {
		return refuse(errChanged.Error())
	}
	item.Outcome, item.Cancel = Ready, true
	return item
}

// runConversationSwitchCancel finishes the saved cancel of a restore batch's item (Cancel): it cancels the original
// operation, or finds that an earlier pass of this batch did before a crash lost the outcome. The cancel shares the
// conversation's row lock with activation and is fenced by its epoch, so a switch that activated meanwhile is left
// to finish and this item is refused. A lock held for a moment is retried on the next pass.
func (c *Component) runConversationSwitchCancel(ctx context.Context, switches ConversationSwitch, batchID string, item *ConversationSwitchItem) bool {
	if item.Outcome != Queued && item.Outcome != Ready {
		return false
	}
	reason := "cancelled by restore batch " + batchID + "; the conversation kept its original settings"
	receipt, err := switches.CancelBeforeActivation(ctx, item.operation(), reason)
	switch {
	case err != nil:
		item.Outcome, item.Phase, item.Reason, item.OperationID = Refused, "rejected", err.Error(), ""
	case receipt.phase == "":
		return false
	case receipt.phase != "accepted":
		item.Outcome, item.Phase, item.Reason, item.OperationID = Refused, "rejected", "the switch went ahead before it could be cancelled; restore the batch again once it finishes", ""
	default:
		item.Outcome, item.Phase, item.Reason = Switched, "accepted", "the unfinished switch was cancelled; the conversation kept its original settings"
	}
	return true
}

// ActionableItems counts the items that are not refused.
func ActionableItems(items []ConversationSwitchItem) int {
	n := 0
	for _, item := range items {
		if item.Outcome != Refused {
			n++
		}
	}
	return n
}

func conversationSwitchSummary(items []ConversationSwitchItem, a ConversationsSwitchArgs) string {
	lines := make([]string, 0, len(items))
	for _, item := range items {
		if item.Outcome != Refused {
			if item.Target.Machine != "" && item.Target.Machine != item.Machine {
				lines = append(lines, fmt.Sprintf("%s · %s → %s · %s/%s", item.Machine, item.ConversationID, item.Target.Machine, item.Target.Launcher, cmp.Or(item.Target.Model, "launcher default")))
			} else {
				lines = append(lines, fmt.Sprintf("%s · %s → %s/%s", item.Machine, item.ConversationID, item.Target.Launcher, cmp.Or(item.Target.Model, "launcher default")))
			}
		}
	}
	if a.RestoreBatchID != "" {
		return "Restore batch " + a.RestoreBatchID + "\n\n" + strings.Join(lines, "\n")
	}
	return "Switch Assistant conversations\n\n" + strings.Join(lines, "\n")
}

// SummaryMeta is the summary source and fallback a handoff's preparation recorded (raw: its JSON).
func SummaryMeta(raw json.RawMessage) (proto.HandoffSummarySource, string) {
	if len(raw) == 0 {
		return "", ""
	}
	var meta struct {
		SummarySource   proto.HandoffSummarySource `json:"summary_source,omitempty"`
		SummaryFallback string                     `json:"summary_fallback,omitempty"`
	}
	if json.Unmarshal(raw, &meta) != nil {
		return "", ""
	}
	return meta.SummarySource, meta.SummaryFallback
}

// record projects a session receipt without advancing the underlying operation.
func (item *ConversationSwitchItem) record(r Receipt) bool {
	changed := item.Outcome != Switching || item.Phase != r.phase || item.Level != r.level
	item.Outcome, item.Phase, item.Level = Switching, r.phase, r.level
	if r.summary != "" || r.fallback != "" {
		item.SummarySource, item.SummaryFallback = r.summary, r.fallback
		changed = true
	}
	if item.BlockedInput != nil || r.blocked != nil {
		item.BlockedInput, item.Reason = r.blocked, ""
		if r.blocked != nil {
			item.Reason = "blocked_input: " + r.blocked.ClientMsgID + ": " + r.blocked.BlockedReason
		}
		changed = true
	}
	switch r.phase {
	case "accepted":
		item.Outcome, item.Reason = Switched, ""
		return true
	case "rejected":
		item.Outcome, item.Reason = Refused, cmp.Or(r.reason, "the logical switch was rejected")
		return true
	}
	return changed
}

func conversationSwitchBusyError(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == assistantwire.CodeConversationBusy
}

func (s *Component) runConversationSwitchItem(ctx context.Context, switches ConversationSwitch, state *ConversationSwitchState, batch *ConversationSwitchBatch, item *ConversationSwitchItem) bool {
	if item.Cancel {
		return s.runConversationSwitchCancel(ctx, switches, batch.ID, item)
	}
	if !item.pending() {
		return false
	}
	if item.Outcome != Switching {
		if !s.conversationSwitches.tryStart(item.OperationID) {
			return false
		}
		defer s.conversationSwitches.finishStart(item.OperationID)
	}
	// An operation can be durable before the settings write. Always recover it
	// before rechecking admission or starting another switch.
	key := item.operation()
	receipt, err := switches.Observe(ctx, key)
	if err != nil {
		s.host.Logf("conversations_switch %s: operation read: %v", item.OperationID, err)
		return false
	}
	if receipt.phase != "" {
		changed := item.record(receipt)
		if receipt.phase == "active" && receipt.blocked == nil && !batch.FirstTurn {
			accepted, err := switches.AcceptIdle(ctx, key)
			if err != nil {
				s.host.Logf("conversations_switch %s: idle acceptance: %v", item.OperationID, err)
			} else if accepted.phase != "" {
				changed = item.record(accepted) || changed
			}
		}
		if changed {
			s.host.HistoryWake()
		}
		return changed
	}
	if item.Outcome == Switching {
		item.Outcome, item.Phase = Queued, ""
		return true
	}
	// Reconcile an operation already begun even if the reset passed before its batch was saved.
	if fb := batch.Fallback; fb != nil && !time.Now().Before(fb.Deadline(batch.CreatedAt)) {
		item.Outcome, item.Phase = Refused, "rejected"
		item.Reason = "the usage limit reset before the switch could start"
		if !fb.FailedTurnAt.IsZero() {
			item.Reason = "the switch could not start in the gateway recovery window"
		}
		return true
	}
	automaticRestore := batch.RestoreOf != "" && batch.FirstTurn
	mf := batch.MachineFallback
	row, known := s.host.Session(ctx, item.Machine, item.ConversationID)
	if !known || !row.Assistant || row.PaneID != "" || row.IsDeleted() {
		// Disconnected nodes can lose their cached row before their next snapshot. An explicit deletion is final.
		if automaticRestore && !row.IsDeleted() && s.host.LimitRestoreNodeOffline(ctx, item.Machine) {
			return false
		}
		if mf != nil && !known && !row.IsDeleted() {
			row = offlineRow(key.ref, item.Before)
		} else {
			item.Outcome, item.Phase, item.Reason = Refused, "rejected", "the conversation is no longer available"
			return true
		}
	}
	source, err := switches.Inspect(ctx, key, row)
	if err != nil {
		if errors.Is(err, db.ErrConversationEpoch) || errors.Is(err, errUnavailable) {
			item.Outcome, item.Phase, item.Reason = Refused, "rejected", err.Error()
			return true
		}
		s.host.Logf("conversations_switch %s: inspect: %v", item.OperationID, err)
		return false
	}
	fb := batch.Fallback
	if fb != nil && fb.PickRevision != 0 && source.pick.Revision+1 != fb.PickRevision ||
		automaticRestore && !source.ownsFallback(ctx, s.host.Models(), state, batch.RestoreOf) {
		item.Outcome, item.Phase, item.Reason = Refused, "rejected", errChanged.Error()
		return true
	}
	if row.Archived && strings.HasPrefix(item.OperationID, "fb_sw_") {
		item.Outcome, item.Phase = Refused, "rejected"
		return true
	}
	if af := batch.AutoFresh; af != nil {
		if !s.host.AutoFresh().Valid(ctx, *state, *item, *af) {
			item.Outcome, item.Phase, item.Reason = Refused, "rejected", "the conversation is no longer eligible for automatic rotation"
			return true
		}
	} else if item.FreshSegment {
		if row.Archived || source.pending.id != "" {
			item.Outcome, item.Phase, item.Reason = Refused, "rejected", "the conversation is no longer available for a fresh segment"
			return true
		}
		outcome, reason := s.readiness(item, row)
		switch outcome {
		case Queued:
			return false
		case Refused:
			item.Outcome, item.Phase, item.Code, item.Reason = Refused, "rejected", reason, s.host.Refusal(ctx, reason).Error()
			return true
		}
	}
	if fb != nil {
		valid, held := s.host.LimitFallbackStatus(ctx, *item, row, *fb)
		if !valid {
			item.Outcome, item.Phase, item.Reason = Refused, "rejected", "the stopped turn or backup launcher is no longer eligible"
			return true
		}
		allowed, known := s.host.Models().LimitFallbackStillAllowed(ctx, item.Before, item.Target, row)
		if known && !allowed {
			item.Outcome, item.Phase, item.Reason = Refused, "rejected", "the backup launcher is no longer enabled"
			return true
		}
		if !known || held {
			return false
		}
	}
	receipt, err = switches.Apply(ctx, item.conditional(batch, source, s.host.Models().ExecDecl(ctx)))
	// The row can still be cached when the original launcher's live check finds its link down.
	// Keep this automatic return's durable operation and recheck its epoch and settings on the next pass.
	if automaticRestore && err != nil && s.host.LinkDown(err) {
		return false
	}
	if conversationSwitchBusyError(err) || errors.Is(err, db.ErrConversationSwitchBusy) {
		if item.FreshSegment {
			item.Outcome, item.Phase, item.Code, item.Reason = Refused, "rejected", assistantwire.CodeConversationBusy, err.Error()
			return true
		}
		item.Outcome, item.Phase = Queued, ""
		return false
	}
	if err != nil {
		item.Outcome, item.Phase, item.Reason = Refused, "rejected", err.Error()
		return true
	}
	return item.record(receipt)
}

// EpochAfter is the conversation's epoch once item switched: a handoff begins a new segment, a live switch or a
// resume keeps the one it ran on.
func (item ConversationSwitchItem) EpochAfter() int64 {
	if item.Level == models.SwitchLive || item.Level == models.SwitchResume {
		return item.ExpectedEpoch
	}
	return item.ExpectedEpoch + 1
}

func conversationSwitchReportNote(batchID string, preview, settled bool, items []ConversationSwitchItem) string {
	if preview {
		return ""
	}
	if !settled {
		if batchID != "" {
			return fmt.Sprintf("Switch is still in progress (settled: false). If this conversation is queued, finish this turn. Check batch_id %q for settled: true before confirming completion.", batchID)
		}
		return "Switch is still in progress (settled: false). Switching or queued items are not complete yet."
	}
	switched, refused := 0, 0
	for _, item := range items {
		switch item.Outcome {
		case Switched:
			switched++
		case Refused:
			refused++
		}
	}
	switch {
	case refused > 0 && switched == 0:
		return "Switch settled with no conversations switched; check each item's reason."
	case refused > 0:
		return "Switch settled with partial results; check each item's outcome and reason."
	default:
		return "Switch settled; all items completed."
	}
}

func newConversationSwitchReport(batchID, restoreOf string, preview bool, items []ConversationSwitchItem) ConversationSwitchReport {
	out := make([]ConversationSwitchItem, len(items))
	copy(out, items)
	if !preview {
		for i := range out {
			out[i].Version = 0
			if out[i].Phase != "" {
				continue
			}
			switch out[i].Outcome {
			case Switched:
				out[i].Phase = "accepted"
			case Refused:
				out[i].Phase = "rejected"
			}
		}
	}
	settled := ItemsSettled(out)
	return ConversationSwitchReport{
		BatchID:   batchID,
		Preview:   preview,
		RestoreOf: restoreOf,
		Settled:   settled,
		Note:      conversationSwitchReportNote(batchID, preview, settled, out),
		Items:     out,
	}
}

func makeConversationSwitchReport(batch ConversationSwitchBatch, preview bool) ConversationSwitchReport {
	return newConversationSwitchReport(batch.ID, batch.RestoreOf, preview, batch.Items)
}

func conversationSwitchPreviewReport(items []ConversationSwitchItem, restore string) ConversationSwitchReport {
	return newConversationSwitchReport("", restore, true, items)
}

func (c *Component) previewConversationSwitches(ctx context.Context, a ConversationsSwitchArgs, resolve Resolver) (ConversationSwitchReport, error) {
	a.cancelUnfinished = true
	state, _, err := c.Load(ctx)
	if err != nil {
		return ConversationSwitchReport{}, err
	}
	items, err := c.Plan(ctx, state, a, resolve)
	if err != nil {
		return ConversationSwitchReport{}, err
	}
	return conversationSwitchPreviewReport(items, a.RestoreBatchID), nil
}

func (c *Component) executeConversationSwitches(ctx context.Context, a ConversationsSwitchArgs, space string, resolve Resolver, confirm conversationSwitchConfirm) (ConversationSwitchReport, string, error) {
	a.cancelUnfinished = true
	var approvedState ConversationSwitchState
	var allowed map[string]ConversationSwitchItem
	if confirm != nil {
		state, err := c.Refresh(ctx)
		if err != nil {
			return ConversationSwitchReport{}, "", err
		}
		items, err := c.Plan(ctx, state, a, resolve)
		if err != nil {
			return ConversationSwitchReport{}, "", err
		}
		if ActionableItems(items) == 0 {
			return newConversationSwitchReport("", a.RestoreBatchID, false, items), "", nil
		}
		ok, outcome, err := confirm(conversationSwitchSummary(items, a))
		if err != nil || !ok {
			if err == nil && outcome == "" {
				outcome = "declined"
			}
			return ConversationSwitchReport{}, outcome, err
		}
		// Replanning can change the destination or inherited permission under the same conversation ID.
		approvedState = state
		allowed = make(map[string]ConversationSwitchItem, len(items))
		for _, item := range items {
			if item.Outcome != Refused {
				allowed[item.Machine+"\x00"+item.ConversationID] = item
			}
		}
	}

	state, err := c.Refresh(ctx)
	if err != nil {
		return ConversationSwitchReport{}, "", err
	}
	items, err := c.Plan(ctx, state, a, resolve)
	if err != nil {
		return ConversationSwitchReport{}, "", err
	}
	if allowed != nil {
		for i := range items {
			if items[i].Outcome == Refused {
				continue
			}
			approved, ok := allowed[items[i].Machine+"\x00"+items[i].ConversationID]
			if !ok {
				items[i].Outcome, items[i].OperationID, items[i].Cancel = Refused, "", false
				items[i].Reason = "the item became eligible while confirmation was open; preview and confirm it again"
			} else if approved.Cancel != items[i].Cancel || approved.OperationID != items[i].OperationID ||
				approved.ExpectedEpoch != items[i].ExpectedEpoch || approved.Target != items[i].Target || approved.Before != items[i].Before {
				// A switch that activated (or settled) while confirmation was open is not cancelled, nor switched back unasked.
				items[i].Outcome, items[i].OperationID, items[i].Cancel = Refused, "", false
				items[i].Reason = "the switch moved on while confirmation was open; preview and confirm it again"
			}
		}
	}
	if ActionableItems(items) == 0 {
		return newConversationSwitchReport("", a.RestoreBatchID, false, items), "", nil
	}
	batch := ConversationSwitchBatch{ID: randomHex(16), Space: space, RestoreOf: a.RestoreBatchID, CreatedAt: time.Now().UTC(), Items: items}
	for i := range batch.Items {
		item := &batch.Items[i]
		switch {
		case item.Cancel:
			// A switch that has not activated is cancelled, not switched back. The item keeps the original operation's
			// ID, and the cancel runs only once this batch is saved (runConversationSwitchCancel).
			item.Outcome = Queued
		case item.Outcome != Refused:
			item.OperationID = randomHex(16)
			item.Outcome = Queued
		}
	}
	// The before-images and operation IDs are durable before the first node or
	// logical-segment mutation. This is the crash-recovery boundary.
	if allowed != nil && !admissionCheck(approvedState, batch)(state) {
		return ConversationSwitchReport{}, "", db.ErrConversationSwitchBusy
	}
	if err := c.Submit(ctx, &state, batch); err != nil {
		return ConversationSwitchReport{}, "", err
	}
	if err := c.Advance(ctx, &state); err != nil {
		return ConversationSwitchReport{}, "", err
	}
	saved := state.batch(batch.ID)
	if saved == nil {
		return ConversationSwitchReport{}, "", errConversationSwitchBatchNotFound
	}
	return makeConversationSwitchReport(*saved, false), "", nil
}

func (c *Component) conversationSwitchStatus(ctx context.Context, id string, space *string) (ConversationSwitchReport, error) {
	state, err := c.Refresh(ctx)
	if err != nil {
		return ConversationSwitchReport{}, err
	}
	if batch := state.batch(id); batch != nil && (space == nil || batch.Space == *space) {
		return makeConversationSwitchReport(*batch, false), nil
	}
	return ConversationSwitchReport{}, errConversationSwitchBatchNotFound
}

// Wake runs the book once in the background, unless a run is under way or the book is idle with no fallback's
// restore due.
func (c *Component) Wake() {
	book := &c.conversationSwitches
	book.mu.Lock()
	if book.scheduled || book.idle && (book.due.IsZero() || time.Now().Before(book.due)) {
		book.mu.Unlock()
		return
	}
	book.scheduled = true
	book.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		defer func() {
			book.mu.Lock()
			book.scheduled = false
			book.mu.Unlock()
		}()
		if _, err := c.Refresh(ctx); err != nil {
			c.host.Logf("conversations_switch: refresh: %v", err)
		}
	}()
}

func writeConversationSwitchError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errConversationSwitchBatchNotFound):
		apierr.Write(w, http.StatusNotFound, err)
	case errors.Is(err, errConversationSwitchInvalid):
		apierr.Write(w, http.StatusBadRequest, err)
	default:
		apierr.Call(w, err)
	}
}

// Routes serves a batch's start (POST /api/v1/assistant/conversation-switches) and its status.
func (c *Component) Routes() {
	c.host.Handle("POST /api/v1/assistant/conversation-switches", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, 403, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		var a ConversationsSwitchArgs
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil {
			apierr.Write(w, 400, err)
			return
		}
		if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			apierr.Write(w, 400, errors.New("one JSON object is required"))
			return
		}
		if err := a.validate(false); err != nil {
			apierr.Write(w, 400, err)
			return
		}
		if err := c.normalizeMachines(r.Context(), &a); err != nil {
			writeConversationSwitchError(w, err)
			return
		}
		explicitMachine := a.Machine
		defaultMachine := cmp.Or(explicitMachine, c.host.MachineID(r.Context()))
		a.Machine = defaultMachine
		resolve := func(ctx context.Context, targetMachine, id string) (proto.Session, error) {
			machine := targetMachine
			if explicitMachine == "" && (machine == "" || machine == defaultMachine) {
				machine = cmp.Or(c.host.DirectionMachine(ctx, id), defaultMachine)
			}
			machine = cmp.Or(machine, defaultMachine)
			row, ok := c.host.Session(ctx, machine, id)
			if !ok {
				return proto.Session{}, fmt.Errorf("conversation not found")
			}
			row.MachineID = machine
			return row, nil
		}
		if a.Preview {
			report, err := c.previewConversationSwitches(r.Context(), a, resolve)
			if err != nil {
				writeConversationSwitchError(w, err)
				return
			}
			apierr.WriteJSON(w, report)
			return
		}
		report, _, err := c.executeConversationSwitches(r.Context(), a, "", resolve, nil)
		if err != nil {
			writeConversationSwitchError(w, err)
			return
		}
		apierr.WriteJSON(w, report)
	})
	c.host.Handle("GET /api/v1/assistant/conversation-switches/{batch}", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, 403, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		report, err := c.conversationSwitchStatus(r.Context(), r.PathValue("batch"), nil)
		if err != nil {
			writeConversationSwitchError(w, err)
			return
		}
		apierr.WriteJSON(w, report)
	})
}

// Tool is the conversations_switch tool, called from conversation self on machine.
func (c *Component) Tool(ctx context.Context, machine, self string, raw json.RawMessage) (string, error) {
	var a ConversationsSwitchArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	status := a.BatchID != ""
	if err := a.validate(status); err != nil {
		return "", err
	}
	space, err := c.host.KnownSpace(ctx, self)
	if err != nil {
		return "", err
	}
	a.space = &space
	if status {
		report, err := c.conversationSwitchStatus(ctx, a.BatchID, &space)
		if err != nil {
			return "", err
		}
		encoded, _ := json.MarshalIndent(report, "", "  ")
		return string(encoded), nil
	}
	if err := c.normalizeMachines(ctx, &a); err != nil {
		return "", err
	}
	explicitMachine := a.Machine
	defaultMachine := cmp.Or(explicitMachine, c.host.MachineID(ctx))
	a.Machine = defaultMachine
	resolve := func(ctx context.Context, targetMachine, id string) (proto.Session, error) {
		target := cmp.Or(targetMachine, defaultMachine)
		if explicitMachine == "" && target == defaultMachine {
			target = ""
		}
		row, err := c.host.AccessibleConversationOnMachine(ctx, target, self, id)
		if err != nil {
			return proto.Session{}, err
		}
		row.MachineID = cmp.Or(row.MachineID, target, defaultMachine)
		return row, nil
	}
	if a.Preview {
		report, err := c.previewConversationSwitches(ctx, a, resolve)
		if err != nil {
			return "", err
		}
		encoded, _ := json.MarshalIndent(report, "", "  ")
		return "Preview, nothing done yet\n" + string(encoded), nil
	}
	confirm := func(summary string) (bool, string, error) {
		return c.host.ConfirmOutbound(ctx, machine, self, "conversations_switch", "", summary, raw)
	}
	report, outcome, err := c.executeConversationSwitches(ctx, a, space, resolve, confirm)
	if err != nil {
		return "", err
	}
	if outcome != "" {
		return outboundNotDone(outcome, "The user declined on the phone: no conversation was switched and nothing was sent.", "no conversation was switched and nothing was sent"), nil
	}
	encoded, _ := json.MarshalIndent(report, "", "  ")
	return string(encoded), nil
}
