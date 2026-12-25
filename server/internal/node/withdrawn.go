package node

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Claude can restore the prompt shortly after it stops (#24231). A locked
// send rechecks missed withdrawals (#38633, protocol.md "Withdrawn messages").
var withdrawLooks = []time.Duration{0, 400 * time.Millisecond, 1200 * time.Millisecond, 3 * time.Second}

// A restored verdict has no pane or box until a fresh observation.
type withdrawnTurn struct {
	line string
	raw  string
	box  string // exact visible rows, including paste numbers
	at   time.Time
	pane string
}

type withdrawState struct {
	mu     sync.Mutex
	turns  map[string]withdrawnTurn
	looked map[string]time.Time
	looks  nodekit.Background // the lookForWithdrawn goroutines, which end with the connection
}

// covers: the session's latest verdict is for the message that came in at `at` (the open turn's), or a later one.
func (s *withdrawState) covers(id string, at time.Time) bool {
	return !at.IsZero() && !at.After(s.latest(id).at)
}

func (s *withdrawState) latest(id string) withdrawnTurn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turns[id]
}

// A stale idle status can use up the checks before Claude even starts.
// Re-arm on actual host activity or an explicit Stop, never on inferred work.
func (s *withdrawState) rearm(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.looked, id)
}

func (s *withdrawState) set(id string, w withdrawnTurn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.turns == nil {
		s.turns = map[string]withdrawnTurn{}
	}
	s.turns[id] = w
}

// A cleared prompt still settles the turn but can never authorize another clear.
func (s *withdrawState) cleared(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turns[id] = withdrawnTurn{at: s.turns[id].at}
}

func (s *withdrawState) first(id string, at time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.looked == nil {
		s.looked = map[string]time.Time{}
	}
	if prev, ok := s.looked[id]; ok && prev.Equal(at) {
		return false
	}
	s.looked[id] = at
	return true
}

// An open turn counts as over only after a verdict. Check once per rest period.
func (n *Node) atRestOpen(id string, a host.Agent, m quickMeta) bool {
	if n.withdraws.covers(id, m.lastPromptAt) {
		return true
	}
	if a.AgentStatus == proto.StatusUnknown || !restingClaude(a, a.AgentStatus) || claudeSpinnerTitle(a.RawTitle) ||
		n.plainScreen(a.PaneID) || !n.withdraws.first(id, m.lastPromptAt) {
		return false
	}
	n.withdraws.looks.Go(func(ctx context.Context) { n.lookForWithdrawn(ctx, id, a.PaneID) })
	return false
}

// lookForWithdrawn looks at the session's transcript and terminal at withdrawLooks until one look decides.
func (n *Node) lookForWithdrawn(ctx context.Context, id, pane string) {
	nodekit.PollAt(ctx, withdrawLooks, func() bool { return n.lookOnce(id, pane) })
}

func (n *Node) missedWithdrawal(id, reason string) {
	n.logf("session %s: withdrawal check at_ms=%d reason=%s", id, time.Now().UnixMilli(), reason)
}

func (n *Node) lookOnce(id, pane string) bool {
	unlock, free := n.execution().Writes().TryTake(id)
	if !free {
		n.missedWithdrawal(id, "input locked")
		return false
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, done := n.lookForWithdrawalLocked(ctx, id, pane, false)
	return done
}

// lookForWithdrawalLocked returns a verdict and whether background checks can stop.
// Both callers hold the session input lock. Never wait for it under a push lock.
func (n *Node) lookForWithdrawalLocked(ctx context.Context, id, pane string, sending bool) (withdrawnTurn, bool) {
	n.mu.Lock()
	target := n.agents[id]
	n.mu.Unlock()
	if target.Agent != "claude" || target.PaneID != pane {
		n.missedWithdrawal(id, "Claude pane changed")
		return withdrawnTurn{}, true
	}
	f, err := n.file(id)
	if err != nil || n.refresh(id, f) != nil {
		n.missedWithdrawal(id, "transcript unavailable")
		return withdrawnTurn{}, false
	}
	previous := n.withdraws.latest(id)
	w := previous
	recorded := w.line != "" && f.CurrentWithdrawal(w.line)
	if !recorded {
		line, _, at, ok := f.Unanswered()
		if !ok {
			n.missedWithdrawal(id, "no unanswered prompt")
			return withdrawnTurn{}, true
		}
		w = withdrawnTurn{line: line, at: at}
		if r, ok := n.echoes.byLine(id, line); ok && !r.Withdrawn.IsZero() {
			recorded = n.withdrawn(id, f, w)
		}
	}
	if recorded && (w.pane != "" || !sending) {
		return w, true
	}
	// After restart a recorded withdrawal has no visible snapshot. A send
	// can verify literal text again, but a paste label hides its contents.
	raw, ok := f.WithdrawnWords(w.line)
	if !ok || sending && screen.HasCollapsedPaste(raw) {
		n.missedWithdrawal(id, "no verifiable text")
		return withdrawnTurn{}, true
	}
	w.raw = raw
	w.pane = pane
	if w.box, _ = n.withdrawalBox(ctx, id, w); w.box == "" {
		return withdrawnTurn{}, false
	}
	if previous.pane == pane && previous.line != w.line && previous.box == w.box {
		n.missedWithdrawal(id, "ambiguous repeat of a previous prompt")
		return withdrawnTurn{}, true
	}
	if !recorded && !n.withdrawn(id, f, w) {
		n.missedWithdrawal(id, "transcript changed")
		return withdrawnTurn{}, false
	}
	return w, true
}

// Read the host's own status. The derived session status can still be
// working precisely because the node hasn't observed this withdrawal yet.
func (n *Node) withdrawalBox(ctx context.Context, id string, w withdrawnTurn) (string, screen.Input) {
	a, err := n.paneAgent(ctx, w.pane)
	if err != nil || a == nil || a.Agent != "claude" || n.paneCaller(w.pane) != id || (a.SessionID() != "" && a.SessionID() != id) {
		n.missedWithdrawal(id, "unverified Claude pane")
	} else if pidSession := n.sessionFromKnownProcess(w.pane); pidSession != "" && pidSession != id {
		n.missedWithdrawal(id, "session changed")
	} else if a.AgentStatus != proto.StatusIdle && a.AgentStatus != proto.StatusDone || claudeSpinnerTitle(a.RawTitle) {
		n.missedWithdrawal(id, "host busy")
	} else if ansi, err := n.readPaneANSI(ctx, w.pane, "visible", 60); err != nil {
		n.missedWithdrawal(id, "screen unavailable")
	} else if !claudeAtRestOnScreen(ansi) {
		n.missedWithdrawal(id, "screen busy")
	} else if box, ok := screen.WithdrawnDraft(ansi, w.raw); ok {
		return box, screen.ClaudeInput(ansi)
	} else {
		n.missedWithdrawal(id, "no matching draft")
	}
	return "", screen.Input{}
}

// Publish the new history token before the echo. Restored echoes carry no pane.
func (n *Node) withdrawn(id string, f *transcript.File, w withdrawnTurn) bool {
	line, seen := w.line, w.pane != ""
	mu := n.pushLock(id)
	mu.Lock()
	span, ok := f.Withdraw(line)
	if ok {
		n.pushItems(id, nil, span) // the token moved: the apps read the chat again, with the mark
	}
	mu.Unlock()
	if !ok {
		return false
	}
	n.withdraws.set(id, w)
	if r, ok := n.echoes.markWithdrawn(id, line, time.Now()); ok && seen {
		n.notifyEcho(r)
	}
	n.forgetMeta(n.transcriptPath(id)) // the session list's quick read: the turn is over
	if n.events != nil {
		n.events.Poke(true)
	}
	n.logf("session %s: Claude took back its newest message before answering it (%s)", id,
		map[bool]string{true: "seen in the terminal", false: "as recorded"}[seen])
	return true
}

// claudeAtRestOnScreen: no work line above Claude's input box, and no "esc to interrupt" under it.
func claudeAtRestOnScreen(ansi string) bool {
	if _, working := claude.ParseStatus(ansi); working {
		return false
	}
	lines := strings.Split(screen.Plain(ansi), "\n")
	for i := len(lines) - 1; i >= 0 && i >= len(lines)-4; i-- {
		if strings.Contains(lines[i], "esc to interrupt") {
			return false
		}
	}
	return true
}

// A send owns the input lock. Check the initial read, then read again after
// publishing the verdict. A human can edit the box while the push is in flight.
func (n *Node) clearWithdrawnDraft(ctx context.Context, id, pane, shown string) bool {
	if id == "" || !claudeAtRestOnScreen(shown) {
		return false
	}
	w, _ := n.lookForWithdrawalLocked(ctx, id, pane, true)
	// The first observation may be after a same-size paste was replaced.
	// Its label can identify a takeback for display, never authorize erasure.
	if w.pane != pane || screen.HasCollapsedPaste(w.raw) {
		return false
	}
	if box, ok := screen.WithdrawnDraft(shown, w.raw); !ok || box != w.box {
		return false
	}
	f, err := n.file(id)
	if err != nil || n.refresh(id, f) != nil {
		return false
	}
	box, in := n.withdrawalBox(ctx, id, w)
	if box != w.box || !f.CurrentWithdrawal(w.line) || ctx.Err() != nil {
		n.missedWithdrawal(id, "draft or turn changed before clearing")
		return false
	}
	keys := []string{"ctrl+c"}
	if in.Clearable != "" {
		keys = screen.ClearKeys
	}
	// A lost acknowledgment or readback must not authorize another clear.
	n.withdraws.cleared(id)
	return n.sendKeys(ctx, pane, keys...) == nil
}
