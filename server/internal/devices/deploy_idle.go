package devices

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// deployIdleCheckTimeout bounds one sessions.list probe while an automatic update waits for idle.
const deployIdleCheckTimeout = 15 * time.Second

// deployIdleTimeoutMaxBackoff caps the retry interval after consecutive per-probe idle-check timeouts.
const deployIdleTimeoutMaxBackoff = 30 * time.Second

// nodeUpdateBusy asks the node once whether it would refuse an update's commit now: the legacy update protocol's wait
// for idle (deploy_legacy.go waitNodeIdle). handoff asks the node to refuse new headless turns meanwhile
// (update_handoff); without it nothing pauses.
func (m *Machine) nodeUpdateBusy(ctx context.Context, handoff bool) (bool, error) {
	sessions, ownBusy, err := m.listForUpdate(ctx, handoff)
	if err != nil || ownBusy != nil {
		return ownBusy != nil && *ownBusy, err
	}
	// A node that commits on the old rule refuses while anything works: wait for that here too, rather than
	// transfer the whole build again on every refusal.
	return m.machinePending() || slices.ContainsFunc(sessions, sessionAtWork), nil // a question of its agents waits on the phone
}

// stdioRestartHolders asks the node once whether restarting it now, as the automatic update of a node that cannot
// hand over does (deploy.go waitAutoDeployIdle, #23086), would cut work, and whose: holders are the sessions it would
// cut, none when the node judged it itself. A node that reports its own check (update_busy) is trusted. One that does
// not (every build since #23899) is judged by restartCutsWork rather than by the legacy commit rule, which waits on
// every Agent at work: a computer with a dozen Agents in herdr panes was never idle by it, and its update never went
// (#24458).
func (m *Machine) stdioRestartHolders(ctx context.Context) (busy bool, holders []proto.Session, err error) {
	sessions, ownBusy, err := m.listForUpdate(ctx, false)
	if err != nil || ownBusy != nil {
		return ownBusy != nil && *ownBusy, nil, err
	}
	for _, s := range sessions {
		if restartCutsWork(s) {
			holders = append(holders, s)
		}
	}
	return len(holders) > 0, holders, nil
}

// listForUpdate lists the node's sessions for an update's idle check. ownBusy is the node's own check when it reports
// one (node_update_idle), and then sessions are not needed.
func (m *Machine) listForUpdate(ctx context.Context, handoff bool) (sessions []proto.Session, ownBusy *bool, err error) {
	params := map[string]any{}
	if handoff {
		params["update_handoff"] = true
	}
	var list struct {
		Sessions   []proto.Session `json:"sessions"`
		Incomplete bool            `json:"incomplete"`
		UpdateBusy *bool           `json:"update_busy"` // the node's own commit check (node_update_idle)
	}
	snapshot := new(sessionSnapshot)
	check, cancel := context.WithTimeout(ctx, cmp.Or(m.deployIdleCheckTimeout, deployIdleCheckTimeout))
	err = m.callWithSnapshot(check, "sessions.list", params, &list, snapshot)
	cancel()
	if err != nil {
		return nil, nil, explain(i18n.Err("devices-deploy.idle_check_failed", i18n.Args{"err": err.Error()}), err)
	}
	complete := !list.Incomplete && list.Sessions != nil
	_, accepted := m.acceptSessionsListWithCompleteness(snapshot, list.Sessions, complete, false)
	// An event may have superseded the RPC. Only the current complete list
	// on that same connection can stand in for its rows. A peer's own
	// update_busy answer belongs exclusively to the RPC that supplied it.
	m.mu.Lock()
	ownCheck := nodeHas(m.info, nodeproto.NodeUpdateIdle) && list.UpdateBusy != nil
	live := snapshot.peer == m.peer && m.currentConnectionListCompleteLocked(time.Now())
	if ownCheck && (!accepted || snapshot.revision != m.sessionRevision || snapshot.seq != m.appliedListSeq) {
		live = false
	}
	sessions = slices.Clone(m.sessions)
	m.mu.Unlock()
	if !complete || !live || ctx.Err() != nil || slices.ContainsFunc(sessions, uncertainUpdateRow) {
		busy := true
		return nil, &busy, nil
	}
	if ownCheck {
		// Only the node knows whether a conversation it runs headless is busy: its rows do not say so (#6364).
		return nil, list.UpdateBusy, nil
	}
	return sessions, nil, nil
}

func uncertainUpdateRow(s proto.Session) bool {
	if s.Status == proto.StatusInterrupted {
		return proto.BlocksPlannedSwitch(s)
	}
	// Older providers may supply only one field. Every supplied value has
	// to be understood before the usual restart ownership rules apply.
	switch s.Status {
	case "", proto.StatusIdle, proto.StatusDone, proto.StatusWorking, proto.StatusBlocked, proto.StatusOffline:
	default:
		return true
	}
	switch s.State {
	case "", proto.StateIdle, proto.StateUnread, proto.StateWorking, proto.StateNeedsYou, proto.StateOffline:
	default:
		return true
	}
	return s.SessionID == "" || s.Status == "" && s.State == ""
}

// sessionAtWork: the old commit check (nodes before node_update_idle) refuses while s is at work.
func sessionAtWork(s proto.Session) bool {
	if s.Starting || s.BlocksSteer() || s.State == proto.StateWorking || s.Status == proto.StatusWorking || len(s.Queued) > 0 || len(s.Background) > 0 {
		return true
	}
	return slices.ContainsFunc(s.Subagents, func(sub proto.Subagent) bool { return sub.Running })
}

// restartCutsWork: restarting a node that cannot hand over would cut s's work. Only a launch still starting is the
// node's wherever it opens. Past that, a session whose process the node neither runs nor parents (outlivesNode) goes on
// through the restart: its turn, background commands and subagents go on, and only its calls to Persona's tools fail
// for the few seconds the node is away, as the hub's own update already counts it for terminal hosts
// (hub/selfupdate_install.go updateBusy). Any other session at work may be the node's own (a conversation it runs
// headless, a host it does not name) and waits, its question on the phone included.
func restartCutsWork(s proto.Session) bool {
	if s.Starting {
		return true
	}
	return !outlivesNode(s) && sessionAtWork(s)
}

// outlivesNode: s runs in a process the node did not start and is not the parent of, as the node itself says where s
// runs (#24458):
//   - a terminal host's pane (herdr's and the Herdr App's panes, Orca's terminals and chats): that app's process;
//   - a runtime engine's Agent (Paseo, Cindy, T3 Code): the engine's own daemon or app, which the user runs and the
//     node only bridges to;
//   - a Claude Code the node found running outside Persona's terminals (source_kind claude_cli: a tmux pane, screen,
//     any terminal of the user's; claude_desktop: Claude's desktop app), whose process a terminal or the app runs.
//
// A claude the node does run (the assistant's terminal bridge, a `claude -p` its conversation's shell runs) is that
// conversation's work, and the conversation's own row (no host) holds the update while it works. Left out, as not known
// to outlive the node: Claude's own background sessions (claude_bg, run by a daemon some claude started) and sessions
// of the hosts the node does not name here.
func outlivesNode(s proto.Session) bool {
	switch {
	case terminalHosted(s.Host), proto.RuntimeEngine(s.Host):
		return true
	}
	return s.SourceKind == proto.SourceClaudeTerminal || s.SourceKind == proto.SourceClaudeDesktop
}

// terminalHosted: host (proto.Session.Host) is a terminal app whose sessions outlive the node.
func terminalHosted(host string) bool {
	return host == proto.EngineHerdr || host == proto.EngineHerdrCore || host == proto.EngineOrca
}

// deployIdleLogEvery is how often at most the wait for idle logs that what holds it changed (Machine.deployIdleLogEvery).
const deployIdleLogEvery = 10 * time.Minute

// idleHoldersNamed is how many holders a line of the wait names; the rest are counted.
const idleHoldersNamed = 8

// idleHolders describes the sessions an update waits for in the hub's log: key compares two looks (every holder),
// text is what a line says.
type idleHolders struct{ key, text string }

// describeHolders names each session by its id's first characters, its agent, where it runs and why it holds the
// update; never by its title, folder or what it says. No sessions: the node judged it itself (update_busy).
func describeHolders(sessions []proto.Session) idleHolders {
	if len(sessions) == 0 {
		const own = "the node says a restart would cut work (update_busy)"
		return idleHolders{key: own, text: own}
	}
	names := make([]string, 0, len(sessions))
	for _, s := range sessions {
		names = append(names, describeHolder(s))
	}
	slices.Sort(names)
	text := strings.Join(names[:min(len(names), idleHoldersNamed)], ", ")
	if more := len(names) - idleHoldersNamed; more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	}
	count := "1 session"
	if len(names) > 1 {
		count = fmt.Sprintf("%d sessions", len(names))
	}
	return idleHolders{key: strings.Join(names, ", "), text: count + ": " + text}
}

// describeHolder is one session: "01234567 (claude, node, working)".
func describeHolder(s proto.Session) string {
	id := s.SessionID
	if r := []rune(id); len(r) > 8 {
		id = string(r[:8])
	}
	agent := s.Agent
	if agent == "" {
		agent = "claude"
	}
	where := s.Host // "node": neither a host nor a source names it, the node's own (its rows never say Assistant)
	switch {
	case where != "":
	case s.SourceKind != "":
		where = s.SourceKind
	default:
		where = "node"
	}
	return fmt.Sprintf("%s (%s, %s, %s)", id, agent, where, holdReason(s))
}

// holdReason: why s holds the update, in sessionAtWork's order.
func holdReason(s proto.Session) string {
	switch {
	case s.Starting:
		return "starting"
	case s.State == proto.StateWorking || s.Status == proto.StatusWorking:
		return "working"
	case s.State == proto.StateNeedsYou:
		return "needs you"
	case s.PendingInteractions > 0:
		return "asks on the phone"
	case len(s.Background) > 0:
		return "background work"
	default:
		return "subagents"
	}
}

// idleWaitLog writes one wait for idle (waitAutoDeployIdle) to the hub's log, which said nothing of it before (#24458:
// a computer waited hours on end, the wait was cut by every hub restart, and nothing said on whom): what holds it when
// it starts, again when that changes (at most once every Machine.deployIdleLogEvery), and how long it waited and on whom
// when it ends. A wait that finds the machine idle at its first look writes nothing.
type idleWaitLog struct {
	m       *Machine
	target  string
	since   time.Time   // the first look that found work; zero while none has
	at      time.Time   // when the last line was written
	written string      // the holders that line named (idleHolders.key)
	last    idleHolders // the holders at the latest look that found work
}

// busy notes a look that found holders at work.
func (w *idleWaitLog) busy(holders []proto.Session, now time.Time) {
	w.last = describeHolders(holders)
	switch {
	case w.since.IsZero():
		w.since = now
		w.m.d.logf("[%s] update to build %s waits for idle: the restart would cut %s", w.m.cfg.ID, w.target, w.last.text)
	case w.last.key != w.written && now.Sub(w.at) >= w.m.deployIdleLogEvery:
		w.m.d.logf("[%s] update to build %s still waits for idle (%s so far): the restart would cut %s", w.m.cfg.ID, w.target,
			now.Sub(w.since).Round(time.Second), w.last.text)
	default:
		return
	}
	w.at, w.written = now, w.last.key
}

// checkTimedOut notes a transient per-probe sessions.list timeout while the node stays online, rate-limited like busy
// so slow probes neither spam the log nor erase the last known holders.
func (w *idleWaitLog) checkTimedOut(err error, now time.Time) {
	const timeoutKey = "idle check timed out"
	switch {
	case w.since.IsZero():
		w.since = now
		w.last = idleHolders{key: timeoutKey, text: timeoutKey}
		w.m.d.logf("[%s] update to build %s waits for idle: idle check timed out (%v); will retry", w.m.cfg.ID, w.target, err)
		w.at, w.written = now, timeoutKey
	case now.Sub(w.at) >= w.m.deployIdleLogEvery:
		w.m.d.logf("[%s] update to build %s still waits for idle (%s so far): idle check timed out (%v); will retry", w.m.cfg.ID, w.target,
			now.Sub(w.since).Round(time.Second), err)
		w.at = now
	}
}

// goesOn notes that the wait ended and the update goes on (why: "idle", "Redeploy pressed"), if it waited at all.
func (w *idleWaitLog) goesOn(why string, now time.Time) {
	if !w.since.IsZero() {
		w.m.d.logf("[%s] update to build %s goes on: %s after waiting %s; last held by %s", w.m.cfg.ID, w.target, why,
			now.Sub(w.since).Round(time.Second), w.last.text)
	}
}

// stopped notes that the wait ended without the update (err: why), if it waited at all.
func (w *idleWaitLog) stopped(err error, now time.Time) {
	if !w.since.IsZero() {
		w.m.d.logf("[%s] update to build %s stopped waiting for idle after %s (%v); last held by %s", w.m.cfg.ID, w.target,
			now.Sub(w.since).Round(time.Second), err, w.last.text)
	}
}
