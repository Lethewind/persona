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
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func terminalInputHeld(text string) bool {
	hint, _ := nodekit.SendNowOffer(text)
	return hint != "" || strings.Contains(text, "Press up to edit queued messages") || screen.Choosing(text) || screen.ParseDialog(text) != nil
}

func (p terminalEditPort) TerminalInputHeld(text string) bool { return terminalInputHeld(text) }

// resumeSelection captures the pick prev held before the tab opened; with no stored pick it samples the switch book's
// memory. The returned context is always non-nil for a resume (its pick may be nil); the query only re-checks that exact
// memory instance and the absence of a same-id switch, never a newer pick with the same text.
func (n *Node) resumeSelection(id string, stored record.PickClaim) *record.ResumePick {
	gone := modelpool.ErrQueuedModelGone.Error()
	if pick, held := stored.Resume(gone); held {
		return pick
	}
	b := n.books()
	mem := b.Picks().Queued(id)
	var current func(string) bool
	if mem != nil {
		current = func(resolved string) bool {
			return resolved == id && b.Picks().Queued(id) == mem && b.Switches().Unrecorded(id) == nil
		}
	}
	return record.MemoryPick(mem, current, gone)
}

func (n *Node) queuedModelModes(ctx context.Context, id, model, effort string, cancel bool) (any, error) {
	if err := n.state.Loaded(ctx); err != nil {
		return nil, err
	}
	defer n.execution().Writes().Take(id)()
	defer n.books().Picks().Input().Take(id)()
	result, err := n.terminalEdits().QueueModel(ctx, id, model, effort, cancel)
	if err != nil {
		return nil, err
	}
	if result.Status() == "ok" {
		answer := n.modesAnswer(id, "", result.Applied())
		answer["changed"] = result.Changed()
		return answer, nil
	}
	reply := map[string]any{result.Status(): true}
	if result.Effort() != "" {
		reply["pending_effort"] = result.Effort()
	}
	return reply, nil
}

// atRest checks every list refresh, including rows already at rest when the node
// attached. The input lock also reserves the attempt before starting a goroutine.
func (n *Node) atRest(id, status string) {
	q := n.switching().QueuedModel(id)
	if q == nil || n.state != nil && n.state.IsLoading() {
		return
	}
	expired := time.Since(q.At) > switchflow.MaxAge
	if q.Error != "" && !expired {
		return
	}
	rested, due := n.books().Picks().ObserveQueued(id, q.At, status)
	if rested {
		if events, ok := n.watcherSignal(host.ParsePane(q.Pane).Kind); ok {
			events.Poke(true)
		} else {
			n.notifySessionsSoon()
		}
	}
	gone := status == proto.StatusOffline
	if !expired && (n.switching().UnderWay(id) || n.isDriving(id) || !gone && (!modelpool.ModelAtRest(status) || !due)) {
		return
	}
	if unlock, ok := n.execution().Writes().TryTake(id); ok {
		parent := n.serveCtx
		if parent == nil {
			parent = context.Background()
		}
		go func() {
			defer unlock()
			n.terminalEdits().ApplyQueuedModelLocked(parent, id)
		}()
	}
}

// Check disappeared sessions even when they have no transcript to list.
func (n *Node) checkMissingQueuedModels(agents map[string]host.Agent) {
	var missing []string
	if n.state != nil {
		for _, id := range n.state.QueuedModelIDs() {
			if agents[id].Agent != "claude" {
				missing = append(missing, id)
			}
		}
	}
	for _, id := range n.books().Picks().QueuedIDs() {
		if agents[id].Agent != "claude" {
			missing = append(missing, id)
		}
	}
	for _, id := range missing {
		n.atRest(id, proto.StatusOffline)
	}
}

// Bind the live pane and switch-store effects; the modelpool engine owns
// validation, merging, confirmation, retry decisions and audit outcomes.
type terminalEditPort struct{ n *Node }

func (n *Node) terminalEdits() modelpool.TerminalEdits {
	return modelpool.NewTerminalEdits(terminalEditPort{n}, n.switching(), n.books().Picks(), switchflow.MaxAge)
}

func (p terminalEditPort) RefreshHost(ctx context.Context, h host.Host) error {
	return p.n.refreshHosts(ctx, h)
}
func (p terminalEditPort) ModelQueuePane(id, pane, agent string) bool {
	return p.n.modelQueuePane(id, pane, agent)
}
func (p terminalEditPort) AgentsListRefusal(id string) error { return p.n.agentsListRefusal(id) }
func (p terminalEditPort) AwaitingInput(id string) bool      { return p.n.terminalAwaitingInput(id) }
func (p terminalEditPort) DialogRefusal(text string) error   { return dialogRefusal(text) }
func (p terminalEditPort) PaneGone(err error) bool           { return paneGone(err) }
func (p terminalEditPort) Finished(err error) bool           { return errors.Is(err, errTerminalFinished) }
func (p terminalEditPort) UnreadBox() error                  { return unreadBoxRefusal() }
func (p terminalEditPort) TryWrite(id string) (func(), bool) {
	return p.n.execution().Writes().TryTake(id)
}
func (p terminalEditPort) Driving(id string) bool              { return p.n.isDriving(id) }
func (p terminalEditPort) NeedsRestart(id, mode string) bool   { return p.n.needsModeRestart(id, mode) }
func (p terminalEditPort) NotifySoon()                         { p.n.notifySessionsSoon() }
func (p terminalEditPort) HookProcess(id string) (int, string) { return p.n.hooks.Process(id) }
func (p terminalEditPort) ValidateRoute(ctx context.Context, id, want string) error {
	if route, ok := sessionRouteFrom(ctx); ok {
		if pane, err := p.n.paneForRoute(id, route); err != nil || pane != want {
			return routeUnavailable(route)
		}
	}
	return nil
}
func (p terminalEditPort) Launcher(id string) string {
	st, _ := p.n.state.Get(id)
	return st.Launcher()
}
func (p terminalEditPort) CurrentModel(id string) (string, string) {
	n := p.n
	st, _ := n.state.Get(id)
	return st.Launcher(), cmp.Or(n.shownModel(id, n.transcriptModel(id)), st.Model())
}
func (p terminalEditPort) ResolveModel(ctx context.Context, launcher, model string) (string, error) {
	return p.n.resolveClaudeModelArg(ctx, launcher, model)
}
func (p terminalEditPort) LiveProcess(ctx context.Context, id string) (int, string) {
	proc := p.n.liveClaudeProcessInfo(ctx, id)
	return proc.PID(), proc.Start()
}
func (p terminalEditPort) ApplyModel(ctx context.Context, id, model, effort string, q *recordwire.QueuedModel) (bool, string, error) {
	_, changed, applied, err := p.n.setModelAndModes(ctx, id, model, "", effort, false, q)
	return changed, applied, err
}

func (p terminalEditPort) Agent(id string) (host.Agent, bool) { return p.n.agent(id) }

func (p terminalEditPort) AgentProcess(id string) (int, string) {
	return p.n.agentProcessIn(id, nil)
}

func (p terminalEditPort) Logf(format string, args ...any) { p.n.logf(format, args...) }

func (p terminalEditPort) PaneHost(pane string) (host.Host, host.PaneRef, error) {
	return p.n.paneHost(pane)
}

func (p terminalEditPort) ProbeWait() time.Duration { return switchflow.ProbeWait }

func (p terminalEditPort) ProcessAlive(pid int, start string) bool { return processAlive(pid, start) }

func (p terminalEditPort) ProcessUnknownError() error { return errRestartProcessUnknown }

func (p terminalEditPort) ReadPane(ctx context.Context, pane, source string, lines int) (string, error) {
	return p.n.readPane(ctx, pane, source, lines)
}

func (p terminalEditPort) ReportModeRestart(id, mode, outcome, reason string) {
	p.n.reportModeRestart(id, mode, outcome, reason)
}
func (p terminalEditPort) IsGuest(id string) bool {
	guest, _, _, _, _ := p.n.guests(nil).Resolve(id, "")
	return guest
}
func (p terminalEditPort) IsDispatchReadonly(id string) bool { return p.n.isReadonlyProtected(nil, id) }
func (p terminalEditPort) Refuse(code, message string, data json.RawMessage) error {
	return refusal(code, message, rawMap(data))
}
func (p terminalEditPort) RefuseI18n(ctx context.Context, code, key string, data json.RawMessage) error {
	return refusal(code, i18n.T(i18n.From(ctx), key), rawMap(data))
}
func (p terminalEditPort) NoPaneForModes(id string) error     { return p.n.noPaneForModes(id) }
func (p terminalEditPort) NoteModes(id, mode, effort string)  { p.n.noteModes(id, mode, effort) }
func (p terminalEditPort) ModesOf(id string) (string, string) { return p.n.modesOf(id) }
func (p terminalEditPort) DriveModes(id string) func()        { return p.n.driveModes(id) }
func (p terminalEditPort) TuiSetMode(ctx context.Context, id, pane, mode string) (bool, error) {
	return p.n.drivePermission(ctx, id, pane, mode)
}
func (p terminalEditPort) PreservePlanThen(id, prevMode, newMode string) {
	p.n.state.PreservePlanThen(id, prevMode, newMode)
}
func (p terminalEditPort) FollowResumeMode(id, mode string) {
	p.n.followClaudeResumeMode(id, mode, true)
}
func (p terminalEditPort) ValidModes(mode, effort string) error { return validModes(mode, effort) }
