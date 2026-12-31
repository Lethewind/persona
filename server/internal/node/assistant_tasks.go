package node

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/node/steerrest"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func init() {
	nodeRPC(assistantwire.DeviceAssistantStopBackgroundTasks, (*Node).assistantStopBackgroundTasksRPC)
}

type stoppedBackgroundTasksKey struct{}

// withStoppedBackgroundTasks attaches the background task descriptions explicitly stopped by the owner
// so admitAssistant delivers the stopped-tasks notice into the agent's next message.
func withStoppedBackgroundTasks(ctx context.Context, tasks []string) context.Context {
	if len(tasks) == 0 {
		return ctx
	}
	return context.WithValue(ctx, stoppedBackgroundTasksKey{}, slices.Clone(tasks))
}

func stoppedBackgroundTasksFrom(ctx context.Context) []string {
	tasks, _ := ctx.Value(stoppedBackgroundTasksKey{}).([]string)
	return tasks
}

// clearTasks empties a conversation's remembered list once its process was stopped on purpose.
func (n *Node) clearTasks(id string) {
	n.mu.Lock()
	process := n.processes.Session(id)
	n.mu.Unlock()
	n.state.SetAssistantTasks(launchOf(process, id), nil)
}

// launchOf is what conversation id's process p was started with; a nil p names nothing.
func launchOf(p *nodeassistant.Process, id string) recordwire.AssistantLaunch {
	if p == nil {
		return recordwire.AssistantLaunch{ID: wireids.SessionID(id)}
	}
	return recordwire.AssistantLaunch{ID: wireids.SessionID(id), Cwd: p.StartedWith().Cwd, Launcher: p.StartedWith().Launcher}
}

// commitAssistantTasks is the only way a process's list reaches its record: change applies once, on the connection p is
// on (n while none is bound), under the lock that orders what that connection sends the hub.
func (n *Node) commitAssistantTasks(p *nodeassistant.Process, change nodeassistant.TaskChange) {
	for here := false; !here; {
		o := ownerOf(p, n)
		here = o.state.CommitProcessTasks(p.ID(), func(recorded bool) (launch recordwire.AssistantLaunch, tasks []string, save, applied bool) {
			o.mu.Lock()
			tasks, save, applied = o.seat().ChangeTasks(p, change, recorded, o.assistantState.recoveryClosed)
			o.mu.Unlock()
			return launchOf(p, p.ID()), tasks, save, applied
		})
	}
}

// requestTaskSync schedules one reader and coalesces triggers into a trailing
// read. The shared completion closes once the worker has drained those triggers.
func requestTaskSync(p *nodeassistant.Process) <-chan struct{} { return scheduleTaskSync(p, true) }

func scheduleTaskSync(p *nodeassistant.Process, supersede bool) <-chan struct{} {
	done, start := p.BeginTaskSync(supersede)
	if start {
		go runTaskSync(p)
	}
	return done
}

// syncTasks reports whether the inventory was observed and no sync worker was in flight when it checked.
// Callers deciding whether they can stop the process must recheck tasksObserved, tasksSyncDone and len(p.tasks) under p.mu.
func syncTasks(ctx context.Context, p *nodeassistant.Process) bool {
	return ctx.Err() == nil && p.AwaitTaskSync(ctx, requestTaskSync(p))
}

// runTaskSync reads until no read is asked for any more.
func runTaskSync(p *nodeassistant.Process) {
	for revision, more := p.NextTaskRead(true); more; revision, more = p.NextTaskRead(false) {
		ctx, cancel := context.WithTimeout(context.Background(), nodeassistant.TaskSyncTimeout)
		tasks, err := p.Codex().ReadBackgroundTasks(ctx)
		cancel()
		commitTaskRead(p, revision, tasks, err)
	}
}

// commitTaskRead applies one completed read of p's background terminals.
func commitTaskRead(p *nodeassistant.Process, revision uint64, tasks []string, err error) {
	read := nodeassistant.NewTaskListRead(revision, tasks, err)
	ownerOf(p, nil).commitAssistantTasks(p, nodeassistant.TasksObserved(read))
	n := ownerOf(p, nil)
	committed, changed := read.Outcome()
	if committed && err != nil && !errors.Is(err, context.Canceled) {
		n.logger.Printf("assistant codex %s: list background terminals: %v", short(p.ID()), err)
	}
	if changed {
		n.notifySessionsSoon()
	}
	if p.Retiring() {
		n.settleSoon(p)
	}
}

// refreshCodexTasks reads the background terminals of an idle Codex process again if they may have ended unnoticed, or
// waits for the read on its way (staleInventory).
func refreshCodexTasks(ctx context.Context, p *nodeassistant.Process, retiring, observe bool) {
	done, stale := p.StaleInventory(retiring, observe)
	switch {
	case !stale:
	case done != nil:
		p.AwaitTaskSync(ctx, done)
	default:
		syncTasks(ctx, p)
	}
}

// recordBackgroundTasksChanged takes the list of a background_tasks_changed event in (taskSnapshot); changed: other tasks
// run now.
func (n *Node) recordBackgroundTasksChanged(p *nodeassistant.Process, raw json.RawMessage) (tasks []string, changed bool, err error) {
	s := nodeassistant.NewTaskSnapshot(raw)
	ownerOf(p, n).commitAssistantTasks(p, nodeassistant.TasksObserved(s))
	return s.Outcome()
}

// recordStreamTaskEvent takes a task_started, task_updated or task_notification event in, under the same rule.
func (n *Node) recordStreamTaskEvent(p *nodeassistant.Process, subtype string, line []byte) (handled, changed bool) {
	e := nodeassistant.NewTaskEvent(subtype, line)
	ownerOf(p, n).commitAssistantTasks(p, nodeassistant.TasksObserved(e))
	return e.Outcome()
}

// busyRefusal builds a CodeConversationBusy refusal carrying a structured reason distinguishing
// background-task-only blocking from a running turn or compaction.
func busyRefusal(ctx context.Context, p *nodeassistant.Process, msgKey, bgKey string) error {
	lang := i18n.From(ctx)
	busy, compacting, details := p.HoldsUp()

	if len(details) > 0 && !busy && !compacting {
		return backgroundBusyRefusal(lang, bgKey, details)
	}
	reason := assistantwire.BusyReasonTurn
	if compacting && !busy {
		reason = assistantwire.BusyReasonCompacting
	}
	return refusal(assistantwire.CodeConversationBusy, i18n.T(lang, msgKey), map[string]any{
		"reason": reason,
	})
}

// backgroundBusyRefusal refuses a message that only running background tasks hold back, listing them (reason
// background_tasks): the hub keeps the message, sends it once they end, and offers to stop them and send it.
func backgroundBusyRefusal(lang i18n.Lang, key string, details []proto.BackgroundTask) error {
	msg, blocking := subagentlife.Blocking(lang, key, details)
	return refusal(assistantwire.CodeConversationBusy, msg, map[string]any{"reason": assistantwire.BusyReasonBackgroundTasks,
		"background_tasks": blocking, "background_tasks_count": len(details)})
}

// runtimeBackgroundRefusal words a runtime's refusal of a message that cannot join the request its background work
// holds open (an Antigravity conversation whose model, mode or rules differ, #32474) as busyRefusal does for Claude,
// with the session's background tasks. Any other error is returned as it came.
func (n *Node) runtimeBackgroundRefusal(ctx context.Context, id string, err error) error {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeConversationBusy || !subagentlife.HeldByBackground(re.Data) {
		return err
	}
	row, _, _ := n.runtimes.rowOf(id)
	key := "rpc-errors.runtime_background_work" // agy holds the request, its tasks are not listed yet
	if len(row.Background) > 0 {
		key = "rpc-errors.runtime_background_tasks"
	}
	return backgroundBusyRefusal(i18n.From(ctx), key, row.Background)
}

func (n *Node) assistantStopBackgroundTasksRPC(ctx context.Context, p assistantwire.StopBackgroundTasksParams) (assistantwire.StopBackgroundTasksResult, error) {
	if p.Lang != "" {
		ctx = i18n.With(ctx, i18n.Lang(p.Lang))
	}
	stopped, err := n.assistantStopBackgroundTasks(ctx, string(p.Session))
	if err != nil {
		return assistantwire.StopBackgroundTasksResult{}, err
	}
	return assistantwire.StopBackgroundTasksResult{StoppedTasks: stopped}, nil
}

// assistantStopBackgroundTasks stops running background tasks/monitors of conversation id when the owner explicitly
// chooses "stop background tasks and send". It refuses if a foreground turn, compaction, pending ask, or held input
// is active so foreground work is never interrupted silently.
func (n *Node) assistantStopBackgroundTasks(ctx context.Context, id string) ([]string, error) {
	if id == "" {
		return nil, errors.New("session_id is required")
	}
	defer n.execution().Writes().Take(id)()
	defer n.assistantExec().Life().Take(id)()
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p == nil || !p.Alive() {
		if row, h, ok := n.runtimes.rowOf(id); ok && h != nil {
			if cli, stops := n.cli(h.agent()).(backgroundStopper); stops {
				return cli.stopBackground(ctx, h, id, row)
			}
		}
		n.clearTasks(id)
		n.notifySessionsSoon()
		return nil, nil
	}
	busy, compacting, stopped := p.HoldsUp()
	isCodex := p.Codex() != nil
	if busy || compacting {
		reason := assistantwire.BusyReasonTurn
		if compacting && !busy {
			reason = assistantwire.BusyReasonCompacting
		}
		return nil, refusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "rpc-errors.assistant_stop_background_busy"), map[string]any{
			"reason": reason,
		})
	}
	if isCodex {
		_ = p.Codex().CleanBackgroundTerminals(context.WithoutCancel(ctx))
	}
	n.cancelAssistantRecovery(id)
	n.stopAssistantProcessAndForgetTasks(id)
	stopAndWait([]*nodeassistant.Process{p})
	n.notifySessionsSoon()
	return subagentlife.Names(i18n.From(ctx), stopped), nil
}

// backgroundStopper is a CLI whose runtime ends a conversation's background work and keeps the conversation.
type backgroundStopper interface {
	stopBackground(ctx context.Context, h *runtimeConn, id string, row proto.Session) ([]string, error)
}

// stopBackground ends the request background work holds open (#32474/#32423): agy stops those commands and the
// runtime keeps its FIFO queue, admitting the head as a new turn. A live foreground turn or owner question is refused; only a background-held Working projection passes the turnfsm StopGate.
func (c agyCLI) stopBackground(ctx context.Context, h *runtimeConn, id string, row proto.Session) ([]string, error) {
	n := c.n
	if !steerrest.AgyStopAllow(row, n.runtimes.agyTurnActive(h, id)) {
		return nil, refusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "rpc-errors.assistant_stop_background_busy"), map[string]any{"reason": assistantwire.BusyReasonTurn})
	}
	params, _ := json.Marshal(map[string]any{"session_id": id, "stop_background": true, "source": "send_now_stop_background", "reason": "stop_background"})
	if _, err, _ := n.runtimeHandle(ctx, h, "session.queue.send_now", params); err != nil {
		return nil, err
	}
	return subagentlife.Names(i18n.From(ctx), row.Background), nil
}

// hasRunningSubagent reports whether conversation id has any unfinished, non-stale native subagent on disk
// whose completion has not yet been recorded in the parent transcript. Caller must not hold n.mu or p.mu.
func (n *Node) hasRunningSubagent(id string) bool {
	if n == nil || id == "" {
		return false
	}
	path := n.transcriptPath(id)
	if path == "" {
		return false
	}
	sc := n.backgroundScan(path)
	var ended func(agentID, toolUseID string) bool
	if sc != nil {
		ended = func(agentID, toolUseID string) bool {
			sc.mu.Lock()
			defer sc.mu.Unlock()
			return !sc.pending && sc.meta.SubagentEnded(agentID, toolUseID)
		}
	}
	return subagentlife.HasRunningSubagentOnDisk(subagentlife.Directory(path), time.Now(), ended)
}

func (n *Node) runningSubagentSet(ids []string) map[string]bool {
	var out map[string]bool
	for _, id := range ids {
		if n.hasRunningSubagent(id) {
			if out == nil {
				out = map[string]bool{}
			}
			out[id] = true
		}
	}
	return out
}

// categoriesIdleRecycleAllowed reports whether a categories-stale resident process has no turn/compaction/queued
// input running and its explicitly reported background-task inventory is now empty after a fresh sync, so replacing
// it with a process that carries the new PERSONA_CATEGORIES loses no active work (#20009). It must be called outside
// p.mu (the inventory refresh performs control RPCs and takes p.mu itself). A task list that was never explicitly
// observed (or is empty) is left to the ordinary active decision: the #13246 guard seeds task fields directly in
// tests and must not trigger a probe or recycle.
func (n *Node) categoriesIdleRecycleAllowed(ctx context.Context, p *nodeassistant.Process) bool {
	if !p.HostsSubagents() || !p.OnlyReportedTasks() || n.hasRunningSubagent(p.ID()) {
		return false
	}
	return p.RefreshClaudeTasks(ctx) == 0 && !n.hasRunningSubagent(p.ID())
}
