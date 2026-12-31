package modelpool

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

const queuedModelAttemptWait = 15 * time.Second

var ErrQueuedModelGone = i18n.ErrEnglish("model-queue.offline")

// Resolve the message only when refusing a request, not at package initialization.
func (n TerminalEdits) busy() error {
	return n.port.Refuse("agent_busy", i18n.T(i18n.En, "model-queue.busy"), nil)
}

func (n TerminalEdits) activeOn(q *recordwire.QueuedModel, id, pane string) bool {
	return q.Error == "" && time.Since(q.At) <= n.maxAge && q.Pane == pane && n.sameTerminalProcess(id, q.PID, q.ProcessStart)
}

func (n TerminalEdits) sameTerminalProcess(id string, pid int, start string) bool {
	if pid <= 0 {
		return true
	}
	if !n.port.ProcessAlive(pid, start) {
		return false
	}
	hooked, mark := n.port.HookProcess(id)
	return hooked <= 0 || hooked == pid && (mark == "" || start == "" || start == mark)
}

func ModelAtRest(status string) bool {
	return status == proto.StatusIdle || status == proto.StatusDone || status == proto.StatusInterrupted
}

// ModelResult is projected to the existing RPC reply in the node adapter.
type ModelResult struct {
	status  string
	effort  string
	applied string
	changed bool
}

func (r ModelResult) Status() string  { return r.status }
func (r ModelResult) Effort() string  { return r.effort }
func (r ModelResult) Applied() string { return r.applied }
func (r ModelResult) Changed() bool   { return r.changed }

// QueueModel merges the latest request under both write and pane reservations.
func (n TerminalEdits) QueueModel(ctx context.Context, id, model, effort string, cancel bool) (ModelResult, error) {
	pending := n.switches.QueuedModel(id)
	if cancel {
		return n.cancelQueuedModel(id, pending), nil
	}
	// The apply path refuses guests (model_switch.go): never queue a pick that can only be dropped.
	if isGuest := n.port.IsGuest(id); isGuest {
		return ModelResult{}, errors.New("guest sessions cannot switch models")
	}
	model = strings.TrimSpace(model)
	if _, err := modelswitch.ModelCommand(model); err != nil {
		return ModelResult{}, err
	}
	if err := n.port.ValidModes("", effort); err != nil {
		return ModelResult{}, err
	}
	if err := n.switches.Refusal(id); err != nil {
		return ModelResult{}, err
	}
	if err := n.port.AgentsListRefusal(id); err != nil {
		return ModelResult{}, err
	}
	a, live := n.port.Agent(id)
	if !live || !n.port.ModelQueuePane(id, a.PaneID, a.Agent) {
		return ModelResult{}, n.port.NoPaneForModes(id)
	}
	if err := n.port.ValidateRoute(ctx, id, a.PaneID); err != nil {
		return ModelResult{}, err
	}
	a, err := n.RefreshAgent(ctx, id, a.PaneID)
	if err != nil {
		return ModelResult{}, err
	}
	launcher, current := n.port.CurrentModel(id)
	resolved, err := n.port.ResolveModel(ctx, launcher, model)
	if err != nil {
		return ModelResult{}, err
	}
	q := &recordwire.QueuedModel{QueuedModel: proto.QueuedModel{Model: model, At: time.Now().UTC()}, Pane: a.PaneID}
	q.PID, q.ProcessStart = n.port.LiveProcess(ctx, id)
	// Field-wise replacement. Never inherit a failed request, or a pick made
	// for another Claude that happened to run in the same pane.
	if pending != nil && n.activeOn(pending, id, a.PaneID) {
		effort = cmp.Or(effort, pending.Effort)
		if pending.Model == model && (pending.ConfirmationOffset != nil || pending.ModelApplied) {
			// A submitted command stays bound to its original process. An
			// updated effort must not replay the model or its confirmation.
			q.ConfirmationOffset = pending.ConfirmationOffset
			q.ModelApplied = pending.ModelApplied
			q.PID, q.ProcessStart = pending.PID, pending.ProcessStart
		}
	}
	share := n.picks
	change := share.EffortChange(id)
	if !change.failed && change.pane == a.PaneID && n.sameTerminalProcess(id, change.pid, change.start) {
		effort = cmp.Or(effort, change.target)
	}
	if err := n.validateTerminalEffort(ctx, id, resolved, effort); err != nil {
		return ModelResult{}, err
	}
	q.Effort = effort
	if current != "" && (current == model || current == resolved) {
		if effort == "" {
			return n.cancelQueuedModel(id, pending), nil
		}
		// Reselecting the current model cancels only the model dimension.
		n.cancelQueuedModel(id, pending)
		var waits bool
		if err := n.SetTerminalEffort(ctx, id, a.PaneID, effort, &waits, false); err != nil {
			return ModelResult{}, err
		}
		n.port.NotifySoon()
		if waits {
			return ModelResult{status: "queued", effort: effort}, nil
		}
		return ModelResult{status: "ok", changed: true}, nil
	}
	share.SetEffortChange(id, effortChange{})
	if ModelAtRest(a.AgentStatus) && !n.port.Driving(id) && !n.switches.UnderWay(id) && !n.port.AwaitingInput(id) {
		if q.ModelApplied {
			model = ""
		}
		changed, applied, err := n.port.ApplyModel(ctx, id, model, effort, q)
		if !queuedModelWaits(err) {
			n.switches.QueueModel(id, nil)
			n.picks.clearRetry(id)
			n.port.NotifySoon()
			if err != nil {
				return ModelResult{}, err
			}
			return ModelResult{status: "ok", applied: applied, changed: changed}, nil
		}
		q.ModelApplied = q.ModelApplied || changed
	}
	n.switches.QueueModel(id, q)
	n.picks.startRetry(id, q.At, a.AgentStatus)
	n.port.NotifySoon()
	return ModelResult{status: "queued"}, nil
}

func (n TerminalEdits) cancelQueuedModel(id string, pending *recordwire.QueuedModel) ModelResult {
	if pending == nil {
		return ModelResult{status: "applied"}
	}
	n.switches.QueueModel(id, nil)
	n.picks.clearRetry(id)
	n.port.NotifySoon()
	if time.Since(pending.At) > n.maxAge {
		return ModelResult{status: "applied"}
	}
	return ModelResult{status: "cancelled"}
}

// RefreshAgent verifies the current host snapshot. A failed read does
// not establish either an idle or a vanished Agent.
func (n TerminalEdits) RefreshAgent(ctx context.Context, id, pane string) (host.Agent, error) {
	h, _, err := n.port.PaneHost(pane)
	if err != nil {
		return host.Agent{}, ErrQueuedModelGone
	}
	if err := n.port.RefreshHost(ctx, h); err != nil {
		return host.Agent{}, err
	}
	a, live := n.port.Agent(id)
	if !live || a.Agent != "claude" || a.PaneID != pane || a.AgentStatus == proto.StatusOffline {
		return host.Agent{}, ErrQueuedModelGone
	}
	return a, nil
}

func (n TerminalEdits) InputReady(ctx context.Context, id, pane string, q *recordwire.QueuedModel) (string, error) {
	if q.Pane != pane || q.PID > 0 && !n.port.ProcessAlive(q.PID, q.ProcessStart) {
		return "", ErrQueuedModelGone
	}
	text, err := n.port.ReadPane(ctx, pane, "visible", 60)
	if n.port.Finished(err) {
		return "", ErrQueuedModelGone
	}
	if err != nil {
		return "", n.port.UnreadBox()
	}
	if n.port.AwaitingInput(id) || screen.Choosing(text) || screen.ParseDialog(text) != nil {
		return "", n.port.DialogRefusal(text)
	}
	a, live := n.port.Agent(id)
	if pid, start := n.port.HookProcess(id); !live || a.Agent != "claude" || a.PaneID != pane || a.AgentStatus == proto.StatusOffline ||
		pid > 0 && q.PID > 0 && (pid != q.PID || q.ProcessStart != "" && start != "" && start != q.ProcessStart) {
		return "", ErrQueuedModelGone
	}
	if !ModelAtRest(a.AgentStatus) || n.port.Driving(id) || n.switches.UnderWay(id) || n.port.AgentsListRefusal(id) != nil || n.port.TerminalInputHeld(text) {
		return "", n.busy()
	}
	return text, ctx.Err()
}

// ApplyQueuedModelLocked is shared by list refreshes and sends. Sends check even
// during a retry delay because the box may have just become available.
func (n TerminalEdits) ApplyQueuedModelLocked(ctx context.Context, id string) error {
	if ctx.Err() != nil {
		return nil
	}
	defer n.picks.input.Take(id)()
	n.applyTerminalPermission(ctx, id)
	q := n.switches.QueuedModel(id)
	if q == nil || ctx.Err() != nil {
		return nil
	}
	if time.Since(q.At) > n.maxAge {
		n.switches.QueueModel(id, nil)
		n.picks.clearRetry(id)
		return nil
	}
	if q.Error != "" || n.port.Driving(id) || n.switches.UnderWay(id) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, queuedModelAttemptWait)
	defer cancel()
	if q.PID > 0 && !n.port.ProcessAlive(q.PID, q.ProcessStart) {
		n.settleQueuedModel(id, q, false, ErrQueuedModelGone)
		return nil
	}
	a, err := n.RefreshAgent(ctx, id, q.Pane)
	if errors.Is(err, ErrQueuedModelGone) {
		n.settleQueuedModel(id, q, false, err)
		return nil
	}
	if err != nil {
		n.picks.backoff(id, q.At)
		return nil
	}
	if !ModelAtRest(a.AgentStatus) || n.port.AgentsListRefusal(id) != nil || n.port.AwaitingInput(id) {
		n.picks.backoff(id, q.At)
		return nil
	}
	if err := n.validateTerminalEffort(ctx, id, q.Model, q.Effort); err != nil {
		n.settleQueuedModel(id, q, false, err)
		return err
	}
	// Claim the pick before typing. A cancel that acquires the lock after a
	// successful application sees no queued change.
	n.switches.QueueModel(id, nil)
	attempt := *q // a command may add a confirmation offset; published picks are immutable
	q = &attempt
	model := q.Model
	if q.ModelApplied {
		model = ""
	}
	changed, _, err := n.port.ApplyModel(ctx, id, model, q.Effort, q)
	n.settleQueuedModel(id, q, changed, err)
	return err
}

func (n TerminalEdits) settleQueuedModel(id string, q *recordwire.QueuedModel, changed bool, err error) {
	if queuedModelWaits(err) {
		retry := *q
		retry.ModelApplied = q.ModelApplied || changed
		n.switches.QueueModel(id, &retry)
		n.picks.backoff(id, q.At)
	} else {
		if err != nil {
			n.switches.QueueModel(id, q.Failed(err.Error()))
		}
		n.picks.clearRetry(id)
	}
	n.port.NotifySoon()
}

func queuedModelWaits(err error) bool {
	if err == nil {
		return false
	}
	switch editErrorCode(err) {
	case screen.InputDraft, screen.DialogOpen, "agent_busy":
		return true
	case "not_delivered":
		var e *rpc.Error
		var detail struct {
			Reason string `json:"reason"`
		}
		return errors.As(err, &e) && json.Unmarshal(e.Data, &detail) == nil && detail.Reason == "screen_unreadable"
	}
	return false
}
