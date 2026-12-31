package node

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) codexHomeListBudget() time.Duration {
	if n == nil || n.codices == nil {
		return codexhome.DefaultListWait
	}
	return n.codices.index.ListBudget()
}

// Recheck the default home quickly (e.g. before first Codex use); back off
// remembered non-default absent homes so vanished temporary directories do not
// churn scan slots every second.
func (n *Node) codexAbsentBackoff(home string, misses int) time.Duration {
	return codexhome.AbsentBackoff(sameDir(home, n.codexHome()), misses)
}

// indexCodexHome registers both the rollouts and the App's sidebar threads (including
// threads without a rollout). Neither file source can hold up a different home.
func (n *Node) indexCodexHome(home string, deadline time.Time) bool {
	ok, _ := n.codexHomeStatus(home, deadline)
	return ok
}

// codexHomeStatus indexes home within deadline and reports whether it completed cleanly
// and whether the directory was absent (os.ErrNotExist).
func (n *Node) codexHomeStatus(home string, deadline time.Time) (ok, absent bool) {
	ok, absent, _ = n.codexHomeStatusWithFailure(home, deadline)
	return ok, absent
}

func (n *Node) codexHomeStatusWithFailure(home string, deadline time.Time) (ok, absent bool, failure codexhome.HomeFailure) {
	if n == nil || n.codices == nil {
		return true, false, codexhome.HomeFailure{}
	}
	return n.codices.index.Scan(home, deadline, func(run *codexhome.ScanRun, misses int) (time.Duration, bool, bool) {
		st, err := os.Stat(home)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return n.codexAbsentBackoff(home, misses+1), true, true
			}
			// Propagate permission, mount, or I/O failures as unavailable without caching a fresh failure.
			return 0, false, false
		}
		if !st.IsDir() {
			return 0, false, false
		}
		n.registerRollouts(home, run)
		n.registerCodexAppThreads(home, nil)
		return time.Second, true, false
	}, func() <-chan struct{} {
		return rolloutCacheFor(home).titles.Warm(home)
	})
}

// codexHomeReadable reports whether home completed bounded indexing and exists on disk.
// Callers that open files or directories inside discovered Codex homes use this guard so a
// folder waiting on OS permission or an offline mount cannot stall RPCs or background sweeps.
func (n *Node) codexHomeReadable(home string, deadline time.Time) bool {
	ok, absent := n.codexHomeStatus(home, deadline)
	return ok && !absent
}

// A list can use a previously verified home while a rollout refresh or home scan is within the grace period.
// A confirmed absent home is a completed check (ok=true, absent=true). A live pane can still use its app-server.
// App DB reads and other index work still go through the bounded home worker.
func (n *Node) codexListHomeStatus(home string, deadline time.Time, pass *rolloutRound) (ok, absent bool, failure codexhome.HomeFailure) {
	if pass == nil || n == nil || n.codices == nil {
		return n.codexHomeStatusWithFailure(home, deadline)
	}
	if pass.homeUnavailable(home) {
		return false, false, codexhome.HomeFailure{}
	}
	if pass.rolloutSnapshots[home] != nil {
		return true, false, codexhome.HomeFailure{}
	}
	c := rolloutCacheFor(home)
	useRefresh := func(refresh *rolloutRefresh) codexhome.HomeFailure {
		holder, held := c.lockHolder()
		refreshFailure := pass.useRolloutRefresh(home, refresh)
		if refreshFailure.Reason() != "" {
			refreshFailure = refreshFailure.WithLock(holder, held)
		}
		return refreshFailure
	}
	if refresh := c.refresh.Load(); refresh != nil {
		// A fresh index timestamp cannot clear a rollout refresh that has itself stalled.
		failure = useRefresh(refresh)
		return failure.Reason() == "", false, failure
	}
	ok, absent, failure = n.codexHomeStatusWithFailure(home, deadline)
	if ok {
		return ok, absent, failure
	}
	// The bounded call can start a rollout refresh itself and return while it is still running.
	if refresh := c.refresh.Load(); refresh != nil {
		failure = useRefresh(refresh)
		return failure.Reason() == "", absent, failure
	}
	if !failure.HasScan() {
		return false, absent, failure
	}
	if !c.tryLock("codexListHomeStatus") {
		holder, held := c.lockHolder()
		failure = failure.WithLock(holder, held)
		return false, absent, failure
	}
	snapshot, titles := c.completed, c.titles.Published()
	c.unlock()
	if snapshot == nil || !n.codices.index.CanUseSnapshotForScan(home, failure.ScanRun()) {
		return false, absent, failure
	}
	pass.pinRolloutSnapshot(home, snapshot, titles)
	return true, false, codexhome.HomeFailure{}
}

// logHomeUnavailable records why a list marked a home unavailable. The cache's
// data mutex may be held by the very I/O being reported, so rows and refresh
// state are read without taking it.
func logCodexHomeUnavailable(logf func(string, ...any), index *codexhome.HomeIndex, home string, failure codexhome.HomeFailure) {
	if logf == nil || failure.Reason() == "" {
		return
	}
	c := rolloutCacheFor(home)
	now := time.Now()
	allowed, suppressed := c.unavailableLog.Allow(now, time.Minute)
	if !allowed {
		return
	}

	failure, _, _ = index.UnavailableObservation(home, failure)
	// The cache's data mutex may be held by the very I/O we are reporting.
	var rows int
	if snapshot := c.published.Load(); snapshot != nil {
		rows = len(snapshot.rollouts)
	}
	if !failure.HasRefresh() {
		if refresh := c.refresh.Load(); refresh != nil {
			previousRows := -1
			if refresh.previous != nil {
				previousRows = len(refresh.previous.rollouts)
			}
			failure = failure.WithRefresh(refresh.started, previousRows, refresh.indexRun)
		}
	}
	refreshStarted := failure.RefreshStarted()
	if failure.HasRefresh() {
		rows = failure.RefreshRows()
		if rows < 0 {
			rows = 0
		}
	}
	if !failure.HasScan() && failure.RefreshRun() != nil {
		failure = failure.WithScanRun(failure.RefreshRun())
	}
	scanStarted, probeStarted := failure.ScanStarted(), failure.ProbeStarted()
	logf("%s", codexhome.UnavailableLogLine(codexhome.NewUnavailableLogInfo(
		home, failure.Reason(), failure.Holder(), failure.Held(), rows, suppressed, now,
		scanStarted, probeStarted, refreshStarted,
	)))
}

// codexHomeStalled reports whether home already has a scan or probe that overran its wait
// budget and has not completed yet.
func (n *Node) codexHomeStalled(home string) bool {
	return n != nil && n.codices != nil && n.codices.index.Stalled(home)
}

// codexHomeKnownAbsent reports whether a fresh bounded scan already confirmed home does not exist.
func (n *Node) codexHomeKnownAbsent(home string) bool {
	return n != nil && n.codices != nil && n.codices.index.KnownAbsent(home)
}

// codexHomeOf returns the registered home for id, falling back to the node's default Codex home.
func (n *Node) codexHomeOf(id string) string {
	src, _ := n.codexSource(id)
	return firstNonEmpty(src.home, n.codexHome())
}

// A live pane is decorated before the history rows, sometimes between host refreshes.
// Do not re-enter a filesystem read that is stalled or held by an unverified reader.
// A usable rollout snapshot defers pane decoration while keeping history available.
func (n *Node) liveCodexHomeReady(id string, deadline time.Time, pass *rolloutRound) bool {
	src, ok := n.codexSource(id)
	if !ok {
		// A pane can already have its own transcript before its home is in
		// the Codex registry. The normal transcript lookup revalidates that
		// path; it needs no inferred home or new public identity here.
		n.mu.Lock()
		path := n.localTranscripts.Paths().Path(id)
		n.mu.Unlock()
		return path != ""
	}
	if pass.homeUnavailable(src.home) || pass != nil && pass.rolloutSnapshots[src.home] != nil {
		return false
	}
	c := rolloutCacheFor(src.home)
	if !c.tryLock("liveCodexHomeReady.freshness") {
		c.useRolloutSnapshotOnContention(src.home, pass)
		return false
	}
	fresh := src.path != "" && time.Since(c.at) < rolloutScanInterval
	c.unlock()
	if fresh {
		return true // the pane lookup just read this home; unrelated history work cannot take its slot
	}
	if ok, _, failure := n.codexListHomeStatus(src.home, deadline, pass); !ok {
		pass.markHomeUnavailable(src.home, failure)
		return false
	}
	if pass != nil && pass.rolloutSnapshots[src.home] != nil {
		return false
	}
	if !c.tryLock("liveCodexHomeReady.recheck") {
		c.useRolloutSnapshotOnContention(src.home, pass)
		return false
	}
	c.unlock()
	return true
}

// firstMessageRollouts reads the completed index. A start polls until its first
// message appears, so it can pass a busy home and check again on the next look.
func (n *Node) firstMessageRollouts(home string, deadline time.Time) []codexRollout {
	if n.codices == nil {
		return rollouts(home)
	}
	c := rolloutCacheFor(home)
	if !c.tryLock("firstMessageRollouts.freshness") {
		return nil
	}
	if c.completed != nil && time.Since(c.at) < rolloutScanInterval {
		list := c.completed.rollouts
		c.unlock()
		return list
	}
	c.unlock()
	// The rollout cache may have been invalidated since the last catalog check.
	// Reusing an older, incomplete list could turn two candidate threads into one.
	n.codices.index.Invalidate(home)
	if !n.indexCodexHome(home, deadline) {
		return nil
	}
	if !c.tryLock("firstMessageRollouts.recheck") {
		return nil
	}
	defer c.unlock()
	if c.completed == nil {
		return nil
	}
	return c.completed.rollouts
}

// unavailableCodexRow keeps the identity and context the node last confirmed.
// Historical display data stays separate from current ownership and operation authority.
func (n *Node) unavailableCodexRow(s proto.Session) proto.Session {
	var ownerThread remoteThread
	row := codexhome.UnavailableRow(s, codexhome.NewRowPorts(
		func(id string) (codexhome.AgentSnapshot, bool) {
			agent, live := n.agent(id)
			return codexhome.NewAgentSnapshot(agent.Agent, agent.PaneID, agent.TabID, agent.WorkspaceID, agent.AgentStatus), live
		},
		func(id string) (codexhome.OwnerSnapshot, bool) {
			owner, thread, err := n.codexOwner(id)
			if err != nil {
				return codexhome.OwnerSnapshot{}, false
			}
			ownerThread = thread
			edit, sendNow := ownerQueueControls(owner, thread)
			status := thread.status
			if n.codexExitedIdle(id, thread) {
				status = proto.StatusOffline
			}
			return codexhome.NewOwnerSnapshot(owner.spec.ID, status, thread.parent, thread.turn,
				thread.title, thread.cwd, thread.model, thread.effort, thread.joined, edit, sendNow), true
		},
		n.withdrawnQueuedIDs,
		nativeCodexPaneCapabilities,
	))
	row.Plan = s.Plan
	ownerThread.checklist.Apply(&row, time.Time{})
	return row
}

// codexCLI is Codex in a terminal. Its own threads and app-servers are listed by codexSessionsIn.
type codexCLI struct{ plainCLI }

func (c codexCLI) owner(m paneSend) paneOwner {
	return codexSend{paneSend: m, waitsForPaste: c.n.codexPaste.Waits}
}
func (codexCLI) live(r *listedPane) liveRow                { return &codexPaneRow{listedPane: r} }
func (codexCLI) resumable() bool                           { return true }
func (codexCLI) restored(s *proto.Session, st record.View) { showReadonlyAsPlan(s, st) }
func (c codexCLI) toolLoop(s *proto.Session, pass *listRound) {
	s.ToolLoop = c.n.toolLoopOfIn(s.SessionID, pass)
}

func (c codexCLI) contextSources(s *proto.Session, detail bool) (profile, transcriptPath string, tools, deferred []string) {
	if detail {
		transcriptPath = c.n.transcriptPath(s.SessionID)
	}
	return c.n.codexHomeOf(s.SessionID), transcriptPath, nil, nil
}

// fillWindow keeps the window the Codex service/rollout recorded: the managed launcher catalog must not overwrite
// the native value.
func (codexCLI) fillWindow(*proto.Session, *agyRound) {}

// findRollout is this source's current rollout path for the session.
func (c codexCLI) findRollout(id string, pass *listRound) string {
	return c.n.codexPathIn(id, pass.rolloutFacts())
}

// codexPaneRow is the row of a live Codex pane, of the thread in home.
type codexPaneRow struct {
	*listedPane
	home string
}

// status waits for the home first: a turn may start meanwhile.
func (r *codexPaneRow) status() bool {
	if r.n.codices != nil && !isCodexWaitID(r.id) {
		r.home = r.n.codexHomeOf(r.id)
	}
	if r.home != "" && (r.pane.Kind == host.Herdr || r.pane.Kind == host.HerdrCore) && !r.n.liveCodexHomeReady(r.id, r.deadline, r.pass.rolloutFacts()) {
		return r.lastKnown()
	}
	return r.listedPane.status()
}

func (r *codexPaneRow) identify() bool {
	n, s := r.n, &r.s
	if isCodexWaitID(r.id) { // opened with no first message: no thread, no transcript yet (codex_waiting.go)
		n.placeIn(s, r.a)
		codexWaitRow(s, r.a)
		if w := n.panes.View().WaitByID(r.id); w != nil {
			s.UpdatedAt = w.Began().UTC()
			if w.Manual() && s.HerdrTabName() != "" {
				s.Title = s.HerdrTabName()
			}
		}
		n.decorateIn(s, r.pass)
		return false
	}
	title, ok := n.codexTitleIn(r.id, r.pass.rolloutFacts())
	if !ok {
		return r.lastKnown()
	}
	if r.pane.Kind != host.Botmux {
		s.Title = title                                     // the terminal title is "dots | codex | Ready"
		s.CodexRoute, s.CodexRouteNote = n.codexRoute(r.id) // codex_daemon.go
	} else if title != "" {
		s.Title = title
	}
	return true
}

func (r *codexPaneRow) placed() bool {
	if r.s.Status == proto.StatusWorking && r.n.codexTurnOverIn(r.id, time.Now(), r.pass) {
		r.s.Status = proto.StatusDone
	}
	return r.readable()
}

func (r *codexPaneRow) readable() bool {
	if r.home != "" && r.pass.rolloutFacts().homeUnavailable(r.home) {
		return r.lastKnown()
	}
	return true
}

// refreshingCodexPaneRow reuses the last confirmed live pane row during a routine grace-period rollout refresh
// (when the home is healthy and pinned to a completed snapshot), updating in-memory pane/owner state without
// touching disk or flapping the pane to an unavailable app-server row every rolloutScanInterval.
func (n *Node) refreshingCodexPaneRow(id string, a host.Agent) (proto.Session, bool) {
	last, ok := n.lastCodexPaneRow(id)
	if !ok || last.PaneID == "" || last.PaneID != a.PaneID {
		return proto.Session{}, false
	}
	kind := host.ParsePane(a.PaneID).Kind
	if kind != host.Herdr && kind != host.HerdrCore {
		return proto.Session{}, false
	}
	owner, ownerThread, ownerErr := n.codexOwner(id)
	if last.CodexRoute == codexdaemon.RouteAppServer && ownerErr != nil {
		return proto.Session{}, false
	}
	row := last
	row.TabID, row.WorkspaceID = a.TabID, a.WorkspaceID
	if a.AgentStatus != "" && !(last.Status == proto.StatusBlocked && (a.AgentStatus == proto.StatusIdle || a.AgentStatus == proto.StatusDone)) {
		row.Status = a.AgentStatus
	}
	n.mu.Lock()
	if n.settings.Driving(id) && row.Status == proto.StatusBlocked {
		row.Status = proto.StatusIdle
	}
	n.mu.Unlock()
	row.CodexRoute, row.CodexRouteNote = n.codexRoute(id)
	if ownerErr == nil {
		ownerThread.checklist.Apply(&row, time.Time{})
		if ownerThread.model != "" {
			row.Model = ownerThread.model
		}
		if owner != nil && owner.wire != nil && ownerThread.id != "" && !ownerThread.archived && row.Capabilities != nil {
			owner.projectQueue(&row, ownerThread)
		}
		if ownerThread.status == proto.StatusWorking || ownerThread.status == proto.StatusBlocked {
			row.Status = ownerThread.status
		}
	}
	if withdrawn := n.withdrawnQueuedIDs(id); len(withdrawn) > 0 {
		row.SetWithdrawnQueuedIDs(withdrawn)
	}
	return row, true
}

// lastKnown makes the row what the node last knew of the thread: its home cannot be read in this rebuild.
func (r *codexPaneRow) lastKnown() (more bool) {
	if r.home != "" && r.pass.rolloutFacts().refreshingRollouts(r.home) && !r.pass.rolloutFacts().homeUnavailable(r.home) {
		if row, ok := r.n.refreshingCodexPaneRow(r.id, r.a); ok {
			r.s = row
			r.pass.codexFacts().markRowUnavailable(r.id)
			return false
		}
	}
	last, ok := r.n.lastCodexRow(r.id)
	if !ok {
		last = proto.Session{SessionID: r.id, Agent: r.a.Agent, Cwd: r.s.Cwd, Title: r.a.Title}
	}
	r.s = r.n.unavailableCodexRow(last)
	r.pass.codexFacts().markRowUnavailable(r.id)
	return false
}

func (r *codexPaneRow) dialog(string) string {
	if !codexask.RestingPane(r.pane, r.s.Status) {
		return ""
	}
	r.watched = true
	return r.n.restingDialogOn(r.id, r.a.PaneID, true)
}

// settled shows what the thread's app-server suggests to send next.
func (r *codexPaneRow) settled() {
	if s := &r.s; nodeassistant.CodexAppServerSuggestionEligible(s.Suggestion, s.CodexRoute, codexdaemon.RouteAppServer, s.Status) {
		if s.Suggestion = r.n.listPolicy.Suggestions().Text(r.id); s.Suggestion == "" && r.n.listPolicy.Suggestions().Pending(r.id) {
			s.SetNativeSuggestionPending(true)
		}
	}
}

func (r *codexPaneRow) said(m quickMeta) (title, model string) { return "", m.model }
func (r *codexPaneRow) modes()                                 {} // merge puts them, with the owner's

func (r *codexPaneRow) workingOverBlocked(ctx context.Context, since time.Time) bool {
	return r.n.codexRolloutWorkingOverBlocked(ctx, r.id, r.a.PaneID, r.path, r.meta, since, r.now)
}

func (r *codexPaneRow) merge() {
	if o := r.n.codexHook(r.id); o.pane == r.a.PaneID && r.pane.Kind != host.Botmux {
		if _, _, err := r.n.codexOwner(r.id); err == errCodexNoOwner {
			o.apply(&r.s, r.meta)
		}
	}
	r.n.codexPaneControls(&r.s, r.meta)
	r.introducedAs(r.id)
}

func (r *codexPaneRow) archived() bool {
	facts := r.pass.codexFacts()
	return !facts.rowUnavailable(r.id) && r.n.codexSessionArchived(r.id, facts)
}

func (r *codexPaneRow) decorated() {
	// A node restart loses in-memory picks. Only a native model change in this
	// terminal's rollout can supersede its launch choice, never a reply's model.
	if s, at := &r.s, r.meta.codexModelSwitchAt; s.CodexRoute == codexdaemon.RouteTerminal && s.RequestedModel != nil &&
		!at.IsZero() && s.Model == r.meta.model && s.Model != *s.RequestedModel {
		if st, ok := r.n.state.PersonaStart(r.id); ok && !at.Before(st.StartedAt()) {
			model := r.meta.model
			s.RequestedModel = &model
		}
	}
	r.pass.codexFacts().keepLiveRow(r.s)
}
