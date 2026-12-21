package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

const queuedModelAttemptWait = 15 * time.Second

var errQueuedModelGone = i18n.ErrEnglish("model-queue.offline")

// errQueuedModelBusy is built where it is returned: the node package must not translate during package
// initialization (launchagent_language_test.go).
func errQueuedModelBusy() error {
	return refusal("agent_busy", i18n.T(i18n.En, "model-queue.busy"), nil)
}

// queuedModel belongs to the process that was running when the model was picked.
// Only the embedded value leaves the node as part of a session row.
type queuedModel struct {
	proto.QueuedModel
	Pane         string `json:"pane"`
	PID          int    `json:"pid,omitempty"`
	ProcessStart string `json:"process_start,omitempty"`
	ModelApplied bool   `json:"model_applied,omitempty"`
}

func (q *queuedModel) failed(reason string) *queuedModel {
	if q.Error != "" {
		return q
	}
	failed := *q
	failed.Error = reason
	return &failed
}

type queuedModelRetry struct {
	at, retryAt time.Time
	delay       time.Duration
	status      string
}

func modelAtRest(status string) bool {
	return status == proto.StatusIdle || status == proto.StatusDone || status == proto.StatusInterrupted
}

func (n *Node) queuedModelOf(id string) *queuedModel {
	if n.state != nil {
		if st, ok := n.state.get(id); ok && st.PendingModel != nil {
			return st.PendingModel
		}
	}
	s := n.switches()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queuedModels[id]
}

func (n *Node) queuedModelRow(id string) *proto.QueuedModel {
	if q := n.queuedModelOf(id); q != nil && time.Since(q.At) <= switchMaxAge {
		return &q.QueuedModel
	}
	return nil
}

// putQueuedModel is called with typing locked. A new pick replaces a launcher
// switch in the same state write or under the same memory lock.
func (n *Node) putQueuedModel(id string, q *queuedModel) {
	recorded := n.state != nil && n.state.setQueuedModel(id, q)
	s := n.switches()
	s.mu.Lock()
	delete(s.queuedModels, id)
	if !recorded && q != nil {
		if s.queuedModels == nil {
			s.queuedModels = make(map[string]*queuedModel)
		}
		s.queuedModels[id] = q
	}
	if q != nil && q.Error == "" {
		delete(s.pending, id)
	}
	s.mu.Unlock()
}

func (n *Node) clearQueuedModelRetry(id string) {
	s := n.switches()
	s.mu.Lock()
	delete(s.modelRetries, id)
	s.mu.Unlock()
}

func (n *Node) clearQueuedModelMemory(id string) {
	s := n.switches()
	s.mu.Lock()
	delete(s.queuedModels, id)
	delete(s.modelRetries, id)
	s.mu.Unlock()
}

func (n *Node) queuedModelModes(ctx context.Context, id, model, effort string, cancel bool) (any, error) {
	if err := n.state.loaded(ctx); err != nil {
		return nil, err
	}
	defer n.execution().Writes().Take(id)()
	defer n.switches().modesInput.Take(id)()
	pending := n.queuedModelOf(id)
	if cancel {
		return n.cancelQueuedModel(id, pending), nil
	}
	// The apply path refuses guests (model_switch.go): never queue a pick that can only be dropped.
	if isGuest, _, _, _, _ := n.guestSessionInfo(id, ""); isGuest {
		return nil, errors.New("guest sessions cannot switch models")
	}
	model = strings.TrimSpace(model)
	if _, err := modelCommand(model); err != nil {
		return nil, err
	}
	if err := validModes("", effort); err != nil {
		return nil, err
	}
	if err := n.switchingRefusal(id); err != nil {
		return nil, err
	}
	if err := n.agentsListRefusal(id); err != nil {
		return nil, err
	}
	a, live := n.agent(id)
	if !live || !n.modelQueuePane(id, a.PaneID, a.Agent) {
		return nil, n.noPaneForModes(id)
	}
	if route, ok := sessionRouteFrom(ctx); ok {
		if pane, err := n.paneForRoute(id, route); err != nil || pane != a.PaneID {
			return nil, routeUnavailable(route)
		}
	}
	a, err := n.refreshQueuedModelAgent(ctx, id, a.PaneID)
	if err != nil {
		return nil, err
	}
	st, _ := n.state.get(id)
	current := cmp.Or(n.shownModel(id, n.transcriptModel(id)), st.Model)
	if current != "" && (current == model || current == n.claudeModelArg(st.Launcher, model)) {
		return n.cancelQueuedModel(id, pending), nil
	}
	q := &queuedModel{QueuedModel: proto.QueuedModel{Model: model, Effort: effort, At: time.Now().UTC()}, Pane: a.PaneID}
	q.PID, q.ProcessStart = n.liveClaudeProcess(ctx, id)
	if modelAtRest(a.AgentStatus) && !n.isDriving(id) && !n.restarting(id) {
		_, changed, applied, err := n.setModelAndModes(ctx, id, model, "", effort, false, q)
		if changed || err == nil {
			n.putQueuedModel(id, nil)
			n.clearQueuedModelRetry(id)
			n.notifySessionsSoon()
		}
		if err == nil {
			answer := n.modesAnswer(id, "", applied)
			answer["changed"] = changed
			return answer, nil
		}
		if changed || rpcCode(err) != "agent_busy" {
			return nil, err
		}
	}
	n.putQueuedModel(id, q)
	s := n.switches()
	s.mu.Lock()
	if s.modelRetries == nil {
		s.modelRetries = make(map[string]queuedModelRetry)
	}
	s.modelRetries[id] = queuedModelRetry{at: q.At, status: a.AgentStatus}
	s.mu.Unlock()
	n.notifySessionsSoon()
	return map[string]any{"queued": true}, nil
}

func (n *Node) cancelQueuedModel(id string, pending *queuedModel) map[string]any {
	if pending == nil {
		return map[string]any{"applied": true}
	}
	n.putQueuedModel(id, nil)
	n.clearQueuedModelRetry(id)
	n.notifySessionsSoon()
	if time.Since(pending.At) > switchMaxAge {
		return map[string]any{"applied": true}
	}
	return map[string]any{"cancelled": true}
}

// atRest checks every list refresh, including rows already at rest when the node
// attached. The input lock also reserves the attempt before starting a goroutine.
func (n *Node) atRest(id, status string) {
	q := n.queuedModelOf(id)
	if q == nil || n.state != nil && n.state.isLoading() {
		return
	}
	expired := time.Since(q.At) > switchMaxAge
	if q.Error != "" && !expired {
		return
	}
	s := n.switches()
	s.mu.Lock()
	retry := s.modelRetries[id]
	if retry.at != q.At {
		retry = queuedModelRetry{at: q.At}
	}
	previous := retry.status
	retry.status = status
	if s.modelRetries == nil {
		s.modelRetries = make(map[string]queuedModelRetry)
	}
	s.modelRetries[id] = retry
	s.mu.Unlock()
	if (previous == proto.StatusWorking || previous == proto.StatusBlocked) &&
		(status == proto.StatusIdle || status == proto.StatusDone) {
		if events, ok := n.watcherSignal(host.ParsePane(q.Pane).Kind); ok {
			events.Poke(true)
		} else {
			n.notifySessionsSoon()
		}
	}
	gone := status == proto.StatusOffline
	if !expired && (n.restarting(id) || n.isDriving(id) || !gone && (!modelAtRest(status) || time.Now().Before(retry.retryAt))) {
		return
	}
	if unlock, ok := n.execution().Writes().TryTake(id); ok {
		parent := n.serveCtx
		if parent == nil {
			parent = context.Background()
		}
		go func() {
			defer unlock()
			n.applyQueuedModelLocked(parent, id)
		}()
	}
}

// Check disappeared sessions even when they have no transcript to list.
func (n *Node) checkMissingQueuedModels(agents map[string]host.Agent) {
	var missing []string
	if n.state != nil {
		n.state.mu.Lock()
		for id, st := range n.state.Sessions {
			if st.PendingModel != nil && agents[id].Agent != "claude" {
				missing = append(missing, id)
			}
		}
		n.state.mu.Unlock()
	}
	s := n.switches()
	s.mu.Lock()
	for id := range s.queuedModels {
		if agents[id].Agent != "claude" {
			missing = append(missing, id)
		}
	}
	s.mu.Unlock()
	for _, id := range missing {
		n.atRest(id, proto.StatusOffline)
	}
}

// refreshQueuedModelAgent verifies the current host snapshot. A failed read does
// not establish either an idle or a vanished Agent.
func (n *Node) refreshQueuedModelAgent(ctx context.Context, id, pane string) (host.Agent, error) {
	h, _, err := n.paneHost(pane)
	if err != nil {
		return host.Agent{}, errQueuedModelGone
	}
	if err := n.refreshHosts(ctx, h); err != nil {
		return host.Agent{}, err
	}
	a, live := n.agent(id)
	if !live || a.Agent != "claude" || a.PaneID != pane || a.AgentStatus == proto.StatusOffline {
		return host.Agent{}, errQueuedModelGone
	}
	return a, nil
}

func (n *Node) queuedModelInputReady(ctx context.Context, id, pane string, q *queuedModel) (string, error) {
	if q.Pane != pane || q.PID > 0 && !processAlive(q.PID, q.ProcessStart) {
		return "", errQueuedModelGone
	}
	text, err := n.readPane(ctx, pane, "visible", 60)
	if errors.Is(err, errTerminalFinished) {
		return "", errQueuedModelGone
	}
	if err != nil {
		return "", unreadBoxRefusal()
	}
	if screen.Choosing(text) {
		return "", dialogRefusal(text)
	}
	a, live := n.agent(id)
	if pid, start := n.hooks.Process(id); !live || a.Agent != "claude" || a.PaneID != pane || a.AgentStatus == proto.StatusOffline ||
		pid > 0 && q.PID > 0 && (pid != q.PID || q.ProcessStart != "" && start != "" && start != q.ProcessStart) {
		return "", errQueuedModelGone
	}
	hint, _ := nodekit.SendNowOffer(text)
	if !modelAtRest(a.AgentStatus) || n.isDriving(id) || n.restarting(id) || n.agentsListRefusal(id) != nil || hint != "" ||
		strings.Contains(text, "Press up to edit queued messages") {
		return "", errQueuedModelBusy()
	}
	return text, ctx.Err()
}

// applyQueuedModelLocked is shared by list refreshes and sends. Sends check even
// during a retry delay because the box may have just become available.
func (n *Node) applyQueuedModelLocked(ctx context.Context, id string) error {
	if ctx.Err() != nil {
		return nil
	}
	defer n.switches().modesInput.Take(id)()
	q := n.queuedModelOf(id)
	if q == nil || ctx.Err() != nil {
		return nil
	}
	if time.Since(q.At) > switchMaxAge {
		n.putQueuedModel(id, nil)
		n.clearQueuedModelRetry(id)
		return nil
	}
	if q.Error != "" || n.isDriving(id) || n.restarting(id) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, queuedModelAttemptWait)
	defer cancel()
	if q.PID > 0 && !processAlive(q.PID, q.ProcessStart) {
		n.settleQueuedModel(id, q, false, errQueuedModelGone)
		return nil
	}
	a, err := n.refreshQueuedModelAgent(ctx, id, q.Pane)
	if errors.Is(err, errQueuedModelGone) {
		n.settleQueuedModel(id, q, false, err)
		return nil
	}
	if err != nil {
		n.backoffQueuedModel(id, q)
		return nil
	}
	if !modelAtRest(a.AgentStatus) || n.agentsListRefusal(id) != nil {
		n.backoffQueuedModel(id, q)
		return nil
	}
	// Claim the pick before typing. A cancel that acquires the lock after a
	// successful application sees no queued change.
	n.putQueuedModel(id, nil)
	model := q.Model
	if q.ModelApplied {
		model = ""
	}
	_, changed, _, err := n.setModelAndModes(ctx, id, model, "", q.Effort, false, q)
	n.settleQueuedModel(id, q, changed, err)
	return err
}

func (n *Node) settleQueuedModel(id string, q *queuedModel, changed bool, err error) {
	if queuedModelWaits(err) {
		retry := *q
		retry.ModelApplied = q.ModelApplied || changed
		n.putQueuedModel(id, &retry)
		n.backoffQueuedModel(id, q)
	} else {
		if err != nil {
			n.putQueuedModel(id, q.failed(err.Error()))
		}
		n.clearQueuedModelRetry(id)
	}
	n.notifySessionsSoon()
}

func queuedModelWaits(err error) bool {
	switch rpcCode(err) {
	case screen.InputDraft, screen.DialogOpen, "agent_busy":
		return true
	case notDelivered:
		var e *rpc.Error
		var detail struct {
			Reason string `json:"reason"`
		}
		return errors.As(err, &e) && json.Unmarshal(e.Data, &detail) == nil && detail.Reason == "screen_unreadable"
	}
	return false
}

func (n *Node) backoffQueuedModel(id string, q *queuedModel) {
	s := n.switches()
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.modelRetries[id]
	if r.at != q.At {
		r = queuedModelRetry{at: q.At}
	}
	r.delay = min(max(2*r.delay, time.Second), time.Minute)
	r.retryAt = time.Now().Add(r.delay)
	if s.modelRetries == nil {
		s.modelRetries = make(map[string]queuedModelRetry)
	}
	s.modelRetries[id] = r
}
