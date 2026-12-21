package node

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// The live status-line parser and the change/retry merge decision live in
// agentexec/claude/statusline.go. This file keeps the watch-pump orchestration,
// the one-read-at-a-time goroutine and the wire push, plus same-name wrappers
// for the white-box tests and the live-pane diagnostic.

// statusLineRE stays available to the herdrlive diagnostic test.
var statusLineRE = claude.StatusLineRE

func parseClaudeStatus(text string) (proto.SessionLive, bool) {
	return claude.ParseStatus(text)
}

func sameLive(a, b *proto.SessionLive) bool { return claude.SameLive(a, b) }

// liveEvery is how often a watched, working Claude's status line is read (in whole ticks of the watch pump,
// session_watch.go); liveReadTimeout bounds one read. liveEvery is atomic because a pump goroutine can read it
// while a test overrides it after a prior test's pump is still starting.
var (
	liveEveryNanos  atomic.Int64
	liveReadTimeout = 3 * time.Second
)

func init() { liveEveryNanos.Store(int64(time.Second)) }

// liveEvery is the current status-line cadence.
func liveEvery() time.Duration { return time.Duration(liveEveryNanos.Load()) }

// liveLines is how much of the visible screen is read: the status line sits right above the input box at the bottom.
const liveLines = 60

// liveTicks is liveEvery in ticks of the watch pump (at least one).
func liveTicks() int { return max(1, int(liveEvery()/watchEvery)) }

// liveWatch is a watch's status-line state machine; its one-read-at-a-time gate,
// ordering lock and change/end projection live in agentexec/claude.LiveTracker.
type liveWatch = claude.LiveTracker

// livePort adapts the Node status-line effects to claude.LivePort.
type livePort struct{ n *Node }

func (p livePort) LivePane(id string) string { return p.n.livePane(id) }

func (p livePort) PluginCompactionLive(id string, now time.Time) *proto.SessionLive {
	return p.n.pluginCompactionLive(id, now)
}

func (p livePort) ReadLive(ctx context.Context, pane string) (*proto.SessionLive, bool) {
	return p.n.readLive(ctx, pane)
}

func (p livePort) PushLive(id string, l *proto.SessionLive) { p.n.pushLive(id, l) }

// pumpLive is a watch's status line, read once every liveTicks ticks of the pump: about once a second while the agent
// works, pushed as session.live only when it changed (At aside), and live: null once the turn stops or the line goes
// (when something was sent; endLive sends it when the watch ends). The read runs in a goroutine of its own, one at a
// time per watch, so a slow screen read holds up neither the transcript nor another session; an agent at rest with
// nothing out costs no goroutine. The scheduling state machine lives in claude.PumpLive.
func (n *Node) pumpLive(w *watch) {
	claude.PumpLive(w.ctx, w.id, &w.live, livePort{n})
}

// pluginCompactionLive is what Persona's plugin reported a pane-less outside Claude is compacting, refreshed every
// few seconds so clients keep the line. The pump calls it only when no readable pane exists. A report whose process
// exited, or whose end was lost past ccPluginCompactionTTL, is no live line.
func (n *Node) pluginCompactionLive(id string, now time.Time) *proto.SessionLive {
	c, ok := n.ccPlugins.compaction(id)
	if !ok {
		return nil
	}
	if now.Sub(c.Started) >= ccPluginCompactionTTL || !processAlive(c.Pid, c.ProcStart) {
		n.ccPlugins.endCompaction(id, c.Pid)
		return nil
	}
	elapsed := int(now.Sub(c.Started) / time.Second)
	every := max(1, ccPluginCompactionEveryS)
	if elapsed < every {
		elapsed = 1
	} else {
		elapsed -= elapsed % every
	}
	return &proto.SessionLive{
		Verb:     "Compacting conversation",
		ElapsedS: elapsed,
		At:       now.UTC().Format(time.RFC3339),
	}
}

// wakeCompactionLive lets a compaction report update its watched session now, rather than at the next live tick.
func (n *Node) wakeCompactionLive(id string) {
	n.mu.Lock()
	w := n.watches[id]
	n.mu.Unlock()
	if w != nil {
		go n.pumpLive(w)
	}
}

// setLive pushes l as the watch's status line. The tracker applies the retry
// carry-over and change/end gate and emits a terminal null when the line goes
// away; this shell only does the wire push.
func (n *Node) setLive(w *watch, l *proto.SessionLive) {
	// The push runs under the tracker's ordering lock, exactly as the old
	// liveWatch.mu did around merge, record and peer.Notify.
	w.live.Emit(l, func(emit *proto.SessionLive) { n.pushLive(w.id, emit) })
}

// endLive: the watch ended (session.unwatch, or its connection closed). A line that went out ends with null.
func (n *Node) endLive(w *watch) {
	w.live.End(func(frame *proto.SessionLive) { n.pushLive(w.id, frame) })
}

func (n *Node) pushLive(id string, l *proto.SessionLive) {
	if n.peer != nil {
		_ = n.peer.Notify("session.live", map[string]any{"session_id": id, "live": l})
	}
}

// liveHosts are the hosts whose screens readLive reads, each as plain text through readPane, which parseClaudeStatus
// takes as it is (the previous tracker's #3904; tmux since #17413). botmux has no screen of its own.
var liveHosts = map[string]bool{host.Herdr: true, host.HerdrCore: true, host.Orca: true, host.Tmux: true}

// livePane is the pane whose status line is read for session id: "" when it is not a working Claude on a screen
// readLive can read (then the line is null).
func (n *Node) livePane(id string) string {
	a, found := n.agent(id)
	if !found || a.Agent != "claude" || a.AgentStatus != proto.StatusWorking || a.PaneID == "" ||
		!liveHosts[n.hosts.Ref(a.PaneID).Kind] || n.isAssistantSession(id) {
		return ""
	}
	return a.PaneID
}

// readLive is the status line on pane now: nil when it shows none; ok is false when the screen could not be read (keep
// what was sent; a failing read is not logged, it would be every second).
func (n *Node) readLive(ctx context.Context, pane string) (*proto.SessionLive, bool) {
	rctx, cancel := context.WithTimeout(ctx, liveReadTimeout)
	defer cancel()
	text, err := n.readPane(rctx, pane, "visible", liveLines)
	if err != nil {
		return nil, false
	}
	l, ok := parseClaudeStatus(text)
	if !ok {
		return nil, true
	}
	l.At = time.Now().UTC().Format(time.RFC3339)
	return &l, true
}
