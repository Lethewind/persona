package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Codex questions and approvals as cards (docs/integrations/codex.md "Questions and approvals"). Codex in a terminal has no hook Persona can
// answer through, so the node follows each live Codex and compatible variants session's rollout for the questions it asks
// (transcript.CodexAsks) and, while the host says it waits on the user, reads its screen for an approval
// (screen.ReadCodex). The open ones go to the hub as one list (codex.interactions) whenever it changes; the hub keeps
// a card for each and hands the phone's answer back (codex.answer). An answer is typed only after the screen shows
// what its card asked, and counts once Codex took it: the rollout closes the question, the approval leaves the screen.

const (
	// codexAskMaxAge: an async question older than this is not brought back (a restarted node rereads the rollout).
	codexAskMaxAge = codexask.AskMaxAge
	// codexTailMax is how much of a rollout's end the first read takes.
	codexTailMax = codexask.TailMax
)

// codexHold: a card answered from the phone is not listed again for this long while Codex takes the answer (its
// rollout may lag the keys by a moment).
var codexHold = 45 * time.Second

// codexConfirm is how long an answer may take to show in the rollout or on screen before it is reported as not taken.
var codexConfirm = 12 * time.Second

// Status may keep the host's blocked state while the rollout is unreadable.
// Bound open calls that can outlive their status check on a stalled filesystem.
var codexStatusReads = make(chan struct{}, 8)

// codexStep is the pause after keys before the screen is read again; codexPoll, between looks while waiting.
var (
	codexStep = 350 * time.Millisecond
	codexPoll = 500 * time.Millisecond
)

// codexTail reads one rollout's new lines into its open questions. The byte
// cursor, stability and framing rules live in codexask.TailCursor; the parser
// stays here because transcript is the node-side line model.
type codexTail struct {
	cursor codexask.TailCursor
	mu     sync.Mutex // serializes this rollout's cursor and question parser
	path   string
	asks   transcript.CodexAsks
}

// codexTailFS supplies the platform ctime reader and the settled-file rule the
// cursor cannot own from the node-free codexask package.
var codexTailFS = codexask.NewTailFS(time.Now, fileChangeTime, nodekit.SettledFileInfo)

// codexCard is an open question or approval of one session.
type codexCard struct {
	ix       proto.Interaction
	pane     string
	ask      *transcript.CodexAsk
	approval *screen.CodexApprovalDialog
	desktop  *codexSource
}

type codexCards struct {
	lastNativePublish        time.Time
	publication              sync.Mutex
	mu                       sync.Mutex
	tails                    map[string]*codexTail             // session id → its rollout
	sent                     string                            // sorted card ids last listed to the hub
	sentOccurrences          string                            // sorted card ids plus occurrence times used for change detection
	holds                    codexask.HoldBook                 // card id → answered from the phone until Codex takes it
	dismissed                map[string]codexask.DismissedCard // card id → handed back to the computer from the phone
	approvals                map[string]bool                   // session id → last screen scan saw a Codex approval dialog
	created                  codexask.ApprovalBook             // approval card id → first-seen occurrence while open
	childApprovalCommands    map[codexApprovalPane]map[codexApprovalRequest]codexApprovalEvidence
	childApprovalSettlements uint64
	askOccurrences           codexask.AskOccurrenceBook      // session, call id → last timestamp-less question occurrence
	outsideAsks              map[string]string               // session id → card id of the active clq_ card last listed to the hub
	outsideAskCache          map[string]outsideAskCacheEntry // session id → stat-cached bounded read-only pending AskUserQuestion
	pagerAt                  map[string]time.Time            // pane → when its transcript pager was last closed to show a dialog
	joins                    map[string]codexJoinState       // session id → joining it on its app-server (codex_daemon.go)
	input                    agyInputs                       // commands waiting for input in agy panes (agyinput.go)
}

// approvalOccurrenceCard keeps one open dialog's identity stable across screen
// scans. approvalGone / setApproval(false) clear it, so a later dialog with the
// same node ID is a new occurrence rather than a continuation of this card.
func (c *codexCards) approvalOccurrenceCard(session string, a codexAgent, title string, d *screen.CodexApprovalDialog) proto.Interaction {
	ix := approvalCard(session, a, title, d)
	c.mu.Lock()
	defer c.mu.Unlock()
	ix.CreatedAt = c.created.Ensure(session, ix.ID, ix.CreatedAt)
	return ix
}

func (c *codexCards) approvalOccurrenceMatches(session, id string, at time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.created.Matches(session, id, at)
}

// watchCodexCards lists the open Codex questions and approvals to the hub whenever they change.
func (n *Node) watchCodexCards(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		n.joinCodexPanes(ctx)
		n.syncCodexCards(ctx)
	}
}

func (n *Node) syncCodexCards(ctx context.Context) {
	n.cx.publication.Lock()
	defer n.cx.publication.Unlock()
	var cards []proto.Interaction
	skippable := map[string]bool{}
	for _, c := range n.codexCardsNow(ctx, "") {
		cards = append(cards, c.ix)
		if c.ix.IsNativeCodexQuestion() && c.ask.HasStableOccurrence(c.desktop != nil && c.desktop.path == "") {
			skippable[c.ix.ID] = true
		}
	}
	// The questions of Claude sessions outside Persona's terminals ride along: the hub keeps them as it keeps these
	// (claudeoutside_ask.go). So do the commands waiting for input in agy panes (agyinput.go).
	cards = append(cards, n.outsideAskCards()...)
	cards = append(cards, n.commandInputCards(ctx)...)
	cards = append(cards, n.cursorApprovalCards(ctx)...) // Cursor panes' approval boxes (cursorask.go)
	cards = append(cards, n.runtimes.inputCards()...)
	// Matching blocked folders may resolve a symlink on the filesystem.
	cards = slices.DeleteFunc(cards, func(ix proto.Interaction) bool { return n.sessionBlocked(ix.SessionID, ix.Cwd) })
	facts := n.nativeQuestionFacts(ctx)
	factWire, _ := json.Marshal(facts)
	now := time.Now()
	n.cx.mu.Lock()
	var list []proto.Interaction
	var ids []string
	var skipIDs []proto.CodexQuestionID
	var occurrences []string
	var outsideAsks map[string]string
	for _, ix := range cards {
		if _, gone := n.cx.dismissed[ix.ID]; gone {
			codexask.TouchDismissed(n.cx.dismissed, ix.ID, now) // still asked: still the computer's
			continue
		}
		if n.cx.holds.Active(ix.ID, now) {
			continue
		}
		list = append(list, ix)
		ids = append(ids, ix.ID)
		occurrence := ix.ID + "\x00" + ix.CreatedAt.UTC().Format(time.RFC3339Nano)
		if ix.QuestionSourceUnavailable {
			occurrence += ":unavailable"
		}
		if ix.TerminalOnly {
			occurrence += ":terminal"
		}
		if skippable[ix.ID] {
			skipIDs = append(skipIDs, proto.CodexQuestionID(ix.ID))
			occurrence += ":skippable"
		}
		occurrences = append(occurrences, occurrence)
		if strings.HasPrefix(ix.ID, outsideAskPrefix) {
			if outsideAsks == nil {
				outsideAsks = map[string]string{}
			}
			outsideAsks[ix.SessionID] = ix.ID
		}
	}
	sort.Strings(ids)
	sort.Strings(occurrences)
	key := strings.Join(occurrences, ",") + ":" + shortHash(string(factWire))
	changed := key != n.cx.sentOccurrences || (len(facts) > 0 || slices.ContainsFunc(list, proto.Interaction.IsNativeCodexQuestion)) && time.Since(n.cx.lastNativePublish) > time.Minute
	n.cx.sent = strings.Join(ids, ",")
	outsideAskAdded := false
	for sid := range outsideAsks {
		if n.cx.outsideAsks[sid] == "" {
			outsideAskAdded = true
			break
		}
	}
	outsideAskRemoved := false
	for sid := range n.cx.outsideAsks {
		if outsideAsks[sid] == "" {
			outsideAskRemoved = true
			break
		}
	}
	outsideAskChanged := !maps.Equal(n.cx.outsideAsks, outsideAsks)
	if outsideAskAdded && outsideAskRemoved {
		// Keep removed sessions approvable until codex.interactions withdraws their cards below.
		merged := maps.Clone(n.cx.outsideAsks)
		maps.Copy(merged, outsideAsks)
		n.cx.outsideAsks = merged
	} else if !outsideAskRemoved {
		n.cx.outsideAsks = outsideAsks
	}
	n.cx.mu.Unlock()
	if outsideAskAdded {
		// Flush sessions.changed (Approve = true) onto the wire before codex.interactions so clients never see a new
		// clq_ card before Approve = true has actually been written, even if pollAgents already updated lastList.
		n.outsideListGen.Add(1)
		n.flushOutsideSessions(ctx)
	}
	if changed && n.peer != nil && ctx.Err() == nil {
		if list == nil {
			list = []proto.Interaction{}
		}
		if err := n.peer.Notify("codex.interactions", proto.CodexInteractions{
			Interactions: list, NativeEvidence: true, Facts: facts, SkippableQuestions: skipIDs,
		}); err == nil {
			n.cx.mu.Lock()
			n.cx.sentOccurrences = key
			n.cx.lastNativePublish = now
			n.cx.mu.Unlock()
		}
	}
	if outsideAskRemoved {
		// Clear removed sessions only after codex.interactions withdrew their cards, then flush Approve = false.
		n.cx.mu.Lock()
		n.cx.outsideAsks = outsideAsks
		n.cx.mu.Unlock()
		n.outsideListGen.Add(1)
		n.flushOutsideSessions(ctx)
	} else if outsideAskChanged && !outsideAskAdded {
		n.outsideListGen.Add(1)
		n.flushOutsideSessions(ctx)
	}
}

// codexCardsNow reads the open cards of every live Codex and compatible variants session, or of only one.
func (n *Node) codexCardsNow(ctx context.Context, only string) []codexCard {
	n.mu.Lock()
	agents := map[string]codexAgent{}
	for id, a := range n.agents {
		// botmux's sessions are answered in Feishu, as its Claude Code ones: their screens are botmux's.
		if (a.Agent == "codex" || a.Agent == traexAgent) && a.PaneID != "" && host.ParsePane(a.PaneID).Kind != host.Botmux &&
			(only == "" || id == only) {
			agents[id] = codexAgent{kind: a.Agent, pane: a.PaneID, cwd: a.Cwd, pid: a.ForegroundPID, readDialog: codexDialogDue(a)}
		}
	}
	n.mu.Unlock()
	for id, a := range agents {
		// A joined thread's app-server hands Persona its approvals and overlay questions itself (codex_remote_asks.go):
		// only its async questions, which are messages rather than requests, are read here.
		a.joined = n.codexJoined(id)
		agents[id] = a
	}
	desktop := n.desktopCodexAskSources(only)
	var out []codexCard
	own := n.lazyOwnPersona()
	for id, a := range agents {
		if a.kind == "codex" {
			row, known := n.nativeQuestionRow(ctx, id)
			if !known || row.PaneID != a.pane || !n.nativeQuestionVisible(row, own) {
				continue
			}
			a.cwd = row.Cwd
		}
		path, title := n.codexPath(id), n.codexTitle(id)
		if a.kind == traexAgent {
			path, title = n.traexPath(id), n.traexTitle(id)
		}
		if title == "" {
			title = filepath.Base(a.cwd)
		}
		waiting := false
		open, read := n.cx.readAsks(id, path, true)
		for _, ask := range open {
			if ask.Async && !ask.At.IsZero() && time.Since(ask.At) > codexAskMaxAge {
				continue
			}
			if a.joined && !ask.Async {
				continue
			}
			waiting = waiting || !ask.Async
			ix := ask.QuestionCard(id, a.kind, a.cwd, title, time.Now().Add(24*time.Hour))
			ix.CanQueueAnswer = ask.Async && a.kind == "codex"
			ix.QuestionSourceUnavailable = ix.IsNativeCodexQuestion() && !read
			ix.CanAnswerWorking = ix.CanQueueAnswer
			ix.CanInterruptAnswer = ix.CanQueueAnswer
			out = append(out, codexCard{ix: ix, pane: a.pane, ask: &ask})
		}
		if waiting || a.joined || !a.readDialog {
			// Only clear the cached approval bit without reading the screen when the host is no longer blocked or
			// the thread is joined on its app-server; an open rollout question alone must not drop a visible TUI approval.
			if only == "" && (a.joined || !a.readDialog) {
				n.cx.setApproval(id, false)
			}
			continue
		}
		checkpoint := n.cx.childApprovalCheckpoint()
		view, read := n.codexApprovalOn(ctx, a.pane)
		owned := read && n.codexOwnsApprovalScreen(id, host.Agent{Agent: a.kind, PaneID: a.pane, ForegroundPID: a.pid}, view, checkpoint)
		if d := view.Approval; d != nil && !owned {
			if only == "" {
				n.cx.setApproval(id, true)
			}
			out = append(out, codexCard{ix: n.cx.approvalOccurrenceCard(id, a, title, d), pane: a.pane, approval: d})
		} else if read {
			if only == "" {
				n.cx.setApproval(id, false)
			}
			n.cx.approvalGone(id)
		}
	}
	for id, src := range desktop {
		if _, terminal := agents[id]; terminal {
			continue
		}
		row, known := n.lastCodexRow(id)
		a := codexAgent{kind: "codex", cwd: row.Cwd}
		agents[id] = a // Keep the incremental tail while this desktop chat is listed.
		if !known || !n.nativeQuestionVisible(row, own) {
			continue
		}
		path := src.path
		if path == "" {
			path = n.codexAppHistoryFile(src)
		}
		unknown := n.desktopQuestionUnavailable(id)
		open, read := n.cx.readAsks(id, path, !unknown)
		for _, ask := range open {
			if !ask.Async || !ask.At.IsZero() && time.Since(ask.At) > codexAskMaxAge {
				continue
			}
			ix := ask.QuestionCard(id, a.kind, a.cwd, row.Title, time.Now().Add(24*time.Hour))
			ix.CanQueueAnswer, ix.CanAnswerWorking = true, true
			ix.QuestionSourceUnavailable = !read
			ix.TerminalOnly = read && row.SessionID != "" && (row.Capabilities == nil || !row.Capabilities.AnswerQuestions)
			out = append(out, codexCard{ix: ix, ask: &ask, desktop: &src})
		}
	}
	if only == "" {
		n.cx.forget(agents)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ix.CreatedAt.Before(out[j].ix.CreatedAt) })
	return out
}

func (n *Node) desktopCodexAskSources(only string) map[string]codexSource {
	sources := map[string]codexSource{}
	if n.codices != nil {
		n.codices.mu.Lock()
		defer n.codices.mu.Unlock()
		for id, src := range n.codices.desktopAsks {
			if only == "" || id == only {
				sources[id] = src
			}
		}
	}
	return sources
}

type codexAgent struct {
	kind, pane, cwd string
	pid             int
	readDialog      bool
	joined          bool // on its app-server (codex_daemon.go)
}

// codexJoined: Persona has joined the session's thread on the app-server that runs it (codex_remote.go,
// codex_daemon.go), which sends its approvals and overlay questions as cards of their own; reading the TUI for those too
// would ask twice.
func (n *Node) codexJoined(id string) bool {
	_, t, err := n.codexOwner(id)
	return err == nil && t.joined
}

// forget drops the rollouts of sessions no longer live.
func (c *codexCards) forget(live map[string]codexAgent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id := range c.tails {
		if _, ok := live[id]; !ok {
			delete(c.tails, id)
		}
	}
	liveSessions := make(map[string]bool, len(live))
	for id := range live {
		liveSessions[id] = true
	}
	c.created.SweepSessions(liveSessions)
	for pane := range c.childApprovalCommands {
		if a, ok := live[pane.session]; !ok || a.pane != pane.pane || a.pid != pane.pid {
			delete(c.childApprovalCommands, pane)
		}
	}
	c.askOccurrences.SweepSessions(liveSessions)
	c.holds.Sweep(time.Now())
	// A card handed back stays the computer's while Codex asks it; once it has been off the list for codexHold (a
	// screen read can fail now and then), the same approval asked again is a new one and goes to the phone (#3766).
	codexask.SweepDismissed(c.dismissed, time.Now(), codexHold)
}

// approvalGone forgets the approval cards handed back or answered in a session whose screen was just read with no
// approval on it: the dialog is gone, so the same approval asked again is a new one and is listed at once (#3766,
// #4585). An answered approval needs no hold for its rollout: codexApprove saw the dialog leave before it said done.
func (c *codexCards) approvalGone(session string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.created.ClearSession(session)
	codexask.ClearDismissedPrefix(c.dismissed, session, "cxa_")
	c.holds.ClearSessionPrefix(session, "cxa_")
}

func (c *codexCards) hold(session, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.holds.Hold(session, id, time.Now(), codexHold)
}

func (c *codexCards) dismiss(session, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dismissed == nil {
		c.dismissed = map[string]codexask.DismissedCard{}
	}
	codexask.Dismiss(c.dismissed, session, id, time.Now())
}

func (c *codexCards) tail(id, path string) *codexTail {
	if path == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tails == nil {
		c.tails = map[string]*codexTail{}
	}
	t := c.tails[id]
	if t == nil || t.path != path {
		t = &codexTail{path: path, cursor: codexask.NewTailCursor(-1)}
		c.tails[id] = t
	}
	return t
}

// asks reads just this rollout under its own lock. An open waiting for filesystem
// access cannot keep another session from reading its questions or approval state.
func (c *codexCards) asks(id, path string) []transcript.CodexAsk {
	open, _ := c.readAsks(id, path, true)
	return open
}
func (c *codexCards) readAsks(id, path string, readNow bool) ([]transcript.CodexAsk, bool) {
	t := c.tail(id, path)
	if t == nil {
		return nil, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	read := readNow && t.read()
	open := t.asks.Open()
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now().UTC()
	stamps := make([]codexask.AskStamp, len(open))
	for i := range open {
		stamps[i] = codexask.NewAskStamp(open[i].CallID, open[i].At)
	}
	results := c.askOccurrences.Stamp(id, stamps, now)
	for i, result := range results {
		if !result.Synthetic() {
			continue
		}
		open[i].At = result.At()
		open[i].SyntheticAt = true
		t.asks.StampOpen(open[i].CallID, result.At())
	}
	return open, read
}

// A status check may clear the host's blocked state only after it sees that
// no blocking question remains. Leave the host's state in place on a slow read.
func (c *codexCards) hasBlockingAsk(id, path string) bool {
	t := c.tail(id, path)
	if t == nil {
		return false
	}
	if !t.mu.TryLock() {
		return true
	}
	select {
	case codexStatusReads <- struct{}{}:
	default:
		t.mu.Unlock()
		return true
	}
	done := make(chan bool, 1)
	go func() {
		blocked := !t.read() || slices.ContainsFunc(t.asks.Open(), func(q transcript.CodexAsk) bool { return !q.Async })
		t.mu.Unlock()
		<-codexStatusReads
		done <- blocked
	}()
	select {
	case blocked := <-done:
		return blocked
	case <-time.After(100 * time.Millisecond):
		return true
	}
}

func (c *codexCards) setApproval(id string, on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !on {
		delete(c.approvals, id)
		c.created.ClearSession(id)
		return
	}
	if c.approvals == nil {
		c.approvals = map[string]bool{}
	}
	c.approvals[id] = true
}

func (c *codexCards) hasApproval(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.approvals[id]
}

// hasOutsideAsk reports whether session currently has an active outside AskUserQuestion (clq_) card published to the
// hub that has not been dismissed or held.
func (c *codexCards) hasOutsideAsk(session string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	id := c.outsideAsks[session]
	if id == "" {
		return false
	}
	if _, gone := c.dismissed[id]; gone {
		return false
	}
	if c.holds.Active(id, time.Now()) {
		return false
	}
	return true
}

// read reads one rollout's new lines through the codexask cursor. The cursor
// owns stat stability and byte framing; the reset callback clears the parser
// before the new lines are fed.
func (t *codexTail) read() bool {
	_, ok := t.cursor.Read(t.path, codexTailMax, codexTailFS,
		func() { t.asks = transcript.CodexAsks{} },
		func(line []byte) { t.asks.Feed(line) })
	return ok
}

// approvalCard is the permission card of an approval on screen: the command (or the edits, the permissions) asked
// about, Codex's reason, and what its "always" option would allow. The typed builder lives in codexask (#33387).
func approvalCard(session string, a codexAgent, title string, d *screen.CodexApprovalDialog) proto.Interaction {
	return codexask.ApprovalCard(session, a.kind, a.cwd, title, d)
}

// alwaysLabel says in the app's words what the approval's "don't ask again" option allows, "" when it has none.
func alwaysLabel(d *screen.CodexApprovalDialog) string { return codexask.AlwaysLabel(d) }

func shortHash(s string) string { return codexask.ShortHash(s) }

// codexScreen reads a Codex pane from the end of its output, colored when the host can: a pane scrolled back at the
// computer reads as what Codex shows, and the transcript pager (an alternate screen) reads as itself.
func (n *Node) codexScreen(ctx context.Context, pane string) (screen.CodexScreen, error) {
	if !n.plainScreen(pane) {
		if text, err := n.readPaneANSI(ctx, pane, "recent", 60); err == nil {
			return screen.ReadCodex(text), nil
		} else if errors.Is(err, errTerminalFinished) {
			return screen.CodexScreen{}, err
		}
	}
	text, err := n.readPane(ctx, pane, "recent", 60)
	if err != nil {
		return screen.CodexScreen{}, err
	}
	return screen.ReadCodex(text), nil
}

// codexPagerGap: the transcript pager over a pending dialog is closed at most this often (the user may open it again).
const codexPagerGap = 10 * time.Second

// codexApprovalOn reads the screen of a blocked Codex. The 0.153 transcript pager (Ctrl+T) hides a dialog that
// came while it was open, though Codex waits on it: the pager is read-only, so it is closed ("q", its own key)
// to show the dialog. A failed read or a pager left open says nothing.
func (n *Node) codexApprovalOn(ctx context.Context, pane string) (screen.CodexScreen, bool) {
	rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	s, err := n.codexScreen(rctx, pane)
	if err != nil {
		return screen.CodexScreen{}, false
	}
	if s.View == screen.CodexTranscript {
		n.cx.mu.Lock()
		due := time.Since(n.cx.pagerAt[pane]) > codexPagerGap
		if due {
			if n.cx.pagerAt == nil {
				n.cx.pagerAt = map[string]time.Time{}
			}
			n.cx.pagerAt[pane] = time.Now()
		}
		n.cx.mu.Unlock()
		if !due {
			return screen.CodexScreen{}, false
		}
		n.logf("codex %s: closing the transcript pager over a pending dialog", pane)
		if n.sendKeys(rctx, pane, "q") != nil {
			return screen.CodexScreen{}, false
		}
		time.Sleep(codexStep)
		if s, err = n.codexScreen(rctx, pane); err != nil {
			return screen.CodexScreen{}, false
		}
		if s.View == screen.CodexTranscript {
			return screen.CodexScreen{}, false // still the pager: what is under it is not known
		}
	}
	return s, true
}

// codexAnswer answers a card from the phone: only into the question or approval it was made from, as it is on screen
// and in the rollout now. A refusal (rpc error with a code) typed nothing.
func (n *Node) codexAnswer(ctx context.Context, session, id string, r proto.Resolution) error {
	return n.codexAnswerAt(ctx, session, id, time.Time{}, r)
}

// codexAnswerAt additionally pins a newer manager's answer to the occurrence it
// saw. A zero timestamp is the legacy ID-only contract for older peers.
func (n *Node) codexAnswerAt(ctx context.Context, session, id string, createdAt time.Time, r proto.Resolution) error {
	return n.codexAnswerAtMode(ctx, session, id, createdAt, r, false)
}

func (n *Node) codexAnswerAtMode(ctx context.Context, session, id string, createdAt time.Time, r proto.Resolution, waitUntilIdle bool) error {
	return n.codexAnswerAtDelivery(ctx, session, id, createdAt, r, waitUntilIdle, false)
}

func (n *Node) codexAnswerAtDelivery(ctx context.Context, session, id string, createdAt time.Time, r proto.Resolution, waitUntilIdle, allowNative bool) error {
	switch codexask.IDRoute(id, outsideAskPrefix, runtimeInputPrefix, proto.CommandInputPrefix, cursor.ECursorApprovalPrefix) {
	case codexask.RouteOutside:
		if !createdAt.IsZero() {
			found := false
			for _, ix := range n.outsideAskCards() {
				if ix.ID == id && ix.CreatedAt.Equal(createdAt) {
					found = true
					break
				}
			}
			if !found {
				return refusal(screen.PromptChanged, outsideAskGone, nil)
			}
		}
		if waitUntilIdle && allowNative && !r.Dismiss && !r.Cancel && r.Action != "interrupt_and_deliver" {
			return codexAnswerWaiting("This Claude question has no confirmed hook response channel; sending through its inbox would interrupt the turn.", "claude_hook_unavailable")
		}
		return n.outsideAnswer(ctx, session, id, r) // a Claude session's question outside Persona's terminals
	case codexask.RouteRuntimeInput:
		return n.runtimeInputAnswer(ctx, session, id, r)
	case codexask.RouteCommandInput:
		return n.commandInputAnswer(ctx, session, id, r) // a command waiting for input in an agy pane
	case codexask.RouteCursor:
		return n.cursorAnswer(ctx, session, id, createdAt, r) // an approval box in a Cursor pane (cursorask.go)
	}
	if r.Cancel {
		// Skipping an async rollout card is a Persona action. There is no question-only
		// cancellation through the rollout, terminal, or desktop reply transport.
		return fmt.Errorf("question cancellation is unavailable through this Codex answer route")
	}
	if waitUntilIdle {
		unlock, ok := n.execution().Writes().TryTake(session)
		if !ok {
			return codexAnswerWaiting("Another delivery is using this Agent.", "delivery_busy")
		}
		defer unlock()
	} else {
		defer n.execution().Writes().Take(session)()
	}
	var card *codexCard
	if !createdAt.IsZero() {
		for _, c := range n.codexCardsNow(ctx, session) {
			if c.ix.ID == id {
				if c.ix.CreatedAt.Equal(createdAt) {
					card = &c
				}
				break
			}
		}
		if card == nil {
			if waitUntilIdle && strings.HasPrefix(id, "cxq_") && n.nativeQuestionReadUnknown(ctx, session) {
				return codexAnswerWaiting("The question source is temporarily unavailable.", "transcript_unavailable")
			}
			if waitUntilIdle {
				return refusal(proto.CodexAnswerGone, "The Agent has ended or the question is no longer open.", nil)
			}
			return refusal(screen.PromptChanged, "Codex 已经不在等这个回答了（可能在电脑上答过了，或者这一轮被中断了），这次什么都没输入。", nil)
		}
	}
	if r.Dismiss {
		n.cx.dismiss(session, id)
		return nil
	}
	if card == nil {
		for _, c := range n.codexCardsNow(ctx, session) {
			if c.ix.ID == id {
				card = &c
				break
			}
		}
	}
	if card == nil {
		return refusal(screen.PromptChanged, "Codex 已经不在等这个回答了（可能在电脑上答过了，或者这一轮被中断了），这次什么都没输入。", nil)
	}
	if card.ix.QuestionSourceUnavailable {
		return codexAnswerWaiting("The question source is temporarily unavailable.", "transcript_unavailable")
	}
	var err error
	target := codexask.DispatchRoute(
		card.approval != nil,
		card.desktop != nil,
		card.ix.CanQueueAnswer,
		card.ask != nil && card.ask.Async,
		false, // the joined upgrade below is applied only to a plain async route
		waitUntilIdle,
	)
	if target == codexask.RouteAsync && n.codexJoined(session) {
		target = codexask.RouteRemote
	}
	switch target {
	case codexask.RouteApproval:
		err = n.codexApprove(ctx, card, r)
	case codexask.RouteDesktop:
		n.cx.mu.Lock()
		held := n.cx.holds.Active(id, time.Now())
		n.cx.mu.Unlock()
		if held {
			return refusal("codex_busy", "Codex is already processing this answer.", nil)
		}
		err = n.codexReplyDesktop(ctx, session, card, r, waitUntilIdle, allowNative)
	case codexask.RouteQueued:
		err = n.deliverCodexQuestion(ctx, session, card, r, allowNative)
	case codexask.RouteRemote:
		err = n.codexReplyRemote(ctx, session, card, r)
	case codexask.RouteAsync:
		err = n.codexReply(ctx, session, card, r)
	default:
		err = n.codexOverlay(ctx, session, card, r)
	}
	if err == nil {
		n.cx.hold(session, id)
	}
	return err
}

// codexReady brings a Codex pane to its empty input box: the transcript pager closes and 0.163's async question
// pane folds back over the box (both only shown, nothing in them is lost). A draft typed at the computer, or a dialog
// that has the keyboard, refuses with nothing typed; so does a screen it cannot read when strict (an answer), while a
// message goes through as it always did.
func (n *Node) codexReady(ctx context.Context, pane string, strict bool) error {
	for try := 0; try < 3; try++ {
		s, err := n.codexScreen(ctx, pane)
		if err != nil {
			return err
		}
		switch s.View {
		case screen.CodexTranscript:
			err = n.sendKeys(ctx, pane, "q")
		case screen.CodexAsyncPane:
			err = n.sendKeys(ctx, pane, "shift+right")
		case screen.CodexComposer:
			if s.Draft != "" {
				return refusal(screen.InputDraft, codexDraftMessage(s.Draft), map[string]any{"draft": s.Draft})
			}
			return nil
		case screen.CodexApproval:
			return refusal(screen.DialogOpen, "电脑上的 Codex 正等你批准一个操作：先处理那张审批卡片，这次什么都没输入。", nil)
		case screen.CodexQuestion:
			return refusal(screen.DialogOpen, "电脑上的 Codex 正开着一道选择题：先答完它，这次什么都没输入。", nil)
		case screen.CodexDialog:
			return refusal(screen.DialogOpen, dialogMessage, nil)
		default:
			if !strict {
				return nil
			}
			return refusal(screen.DialogOpen, "没认出电脑上的 Codex 现在是哪个界面（不在输入框上），这次什么都没输入。", nil)
		}
		if err != nil {
			return err
		}
		time.Sleep(codexStep)
	}
	return refusal(screen.DialogOpen, "电脑上的 Codex 没回到输入框，这次什么都没输入。", nil)
}

func codexDraftMessage(draft string) string { return codexask.DraftMessage(draft) }

// codexType types text into an empty Codex input box as one paste (a newline or an "@" in it stays text) and submits
// it once the box shows it. Callers check the empty box with codexReady. Match exactly what we pasted, including
// any control characters rendered as text.
func (n *Node) codexType(ctx context.Context, pane, text string, shows func(draft, pasted string) bool) error {
	text = inertControls(text)
	if err := n.sendText(ctx, pane, pasteStart+text+pasteEnd); err != nil {
		return err
	}
	var s screen.CodexScreen
	for wait := time.Now().Add(2 * time.Second); ; {
		time.Sleep(codexStep)
		var err error
		if s, err = n.codexScreen(ctx, pane); err != nil {
			if errors.Is(err, errTerminalFinished) {
				n.refreshFinishedHerdrPane(pane)
			}
			return uncertain(err)
		}
		if s.View == screen.CodexComposer && shows(s.Draft, text) {
			break
		}
		if time.Now().After(wait) {
			return uncertain(fmt.Errorf("粘贴进 Codex 的输入框后没看到它（%s），没有按回车：在电脑上看看输入框", s.View))
		}
	}
	err := n.sendKeys(ctx, pane, "enter")
	if errors.Is(err, errTerminalFinished) {
		n.refreshFinishedHerdrPane(pane)
	}
	return uncertain(err)
}

// codexSubmitted confirms that a terminal send left the composer, not just that the host accepted Enter.
// A remaining draft or another view is never cleared, submitted again, or treated as proof of delivery.
func (n *Node) codexSubmitted(ctx context.Context, pane string) error {
	ctx, cancel := context.WithTimeout(ctx, codexConfirm)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return uncertain(fmt.Errorf("Codex submission was not confirmed; check the computer before sending again: %w", ctx.Err()))
		case <-time.After(codexStep):
		}
		s, err := n.codexScreen(ctx, pane)
		if err != nil {
			if errors.Is(err, errTerminalFinished) {
				n.refreshFinishedHerdrPane(pane)
			}
			return uncertain(err)
		}
		if s.View == screen.CodexComposer && s.Draft == "" {
			return nil
		}
	}
}

// codexPasted accepts the long-paste marker and numbered chips ("#2"),
// multi-chip pastes, and chips with a visible tail (#2133). The marker rule
// lives in codexask; the chip/tail predicate stays with the start-input rules.
func codexPasted(draft, text string) bool {
	return codexask.Pasted(draft, text, codexFirstPromptShown)
}

func codexReplyText(card *codexCard, r proto.Resolution) (string, error) {
	ask := &codexask.ReplyAsk{CallID: card.ask.CallID}
	for _, q := range card.ask.Questions {
		ask.Questions = append(ask.Questions, codexask.ReplyQuestion{Index: q.Index, Question: q.Question})
	}
	return codexask.ReplyText(ask, r)
}

// codexReply answers an async question: the reply envelope Codex's own clients send, as a message.
func (n *Node) codexReply(ctx context.Context, session string, card *codexCard, r proto.Resolution) error {
	msg, err := codexReplyText(card, r)
	if err != nil {
		return err
	}
	if err := n.codexReady(ctx, card.pane, true); err != nil {
		return err
	}
	if err := n.codexType(ctx, card.pane, msg, codexBoxShows); err != nil {
		return err
	}
	// Taken: the rollout has the reply (the question closes), or the turn queued it to send after the current step.
	return n.codexTaken(ctx, session, card, queuedReply)
}

// codexTaken waits for Codex to take an answer: the card's question no longer open in the rollout (or, when shown
// says so, the screen moved on). It fails, marked possibly delivered, when neither happens in time.
func (n *Node) codexTaken(ctx context.Context, session string, card *codexCard, shown func(screen.CodexScreen) bool) error {
	for deadline := time.Now().Add(codexConfirm); time.Now().Before(deadline); {
		time.Sleep(codexPoll)
		open := false
		for _, c := range n.codexCardsNow(ctx, session) {
			if c.ix.ID == card.ix.ID {
				open = true
			}
		}
		if !open {
			return nil
		}
		if shown != nil {
			if s, err := n.codexScreen(ctx, card.pane); err == nil && shown(s) {
				return nil
			}
		}
	}
	return uncertain(fmt.Errorf("按了回车，但 %s 秒内 Codex 的会话记录里还没有这个回答：在电脑上看看", fmt.Sprint(int(codexConfirm.Seconds()))))
}

// queuedReply: Codex queued the reply ("Queued follow-up inputs", sent when the current step ends) rather than
// sending it at once; it is in Codex's hands.
func queuedReply(s screen.CodexScreen) bool { return codexask.QueuedReply(s) }

// codexOverlay answers request_user_input's overlay question by question: an option by its number (which also moves
// on), anything else as notes on "None of the above". Before each key the overlay must show that question.
func (n *Node) codexOverlay(ctx context.Context, session string, card *codexCard, r proto.Resolution) error {
	qs := card.ask.Questions
	for _, q := range qs {
		if strings.TrimSpace(r.Answers[q.Question]) == "" {
			return fmt.Errorf("每道题都要回答：「%s」还没答", q.Question)
		}
	}
	for i, q := range qs {
		s, err := n.codexScreen(ctx, card.pane)
		if err == nil && s.View == screen.CodexTranscript {
			_ = n.sendKeys(ctx, card.pane, "q")
			time.Sleep(codexStep)
			s, err = n.codexScreen(ctx, card.pane)
		}
		// Moved on to a later question at the computer without submitting: back to the first one (ctrl+p works from
		// the options and the notes alike).
		if o := s.Question; err == nil && i == 0 && o != nil && o.Total == len(qs) && o.Index > 1 && !o.Notes {
			keys := make([]string, o.Index-1)
			for k := range keys {
				keys[k] = "ctrl+p"
			}
			_ = n.sendKeys(ctx, card.pane, keys...)
			time.Sleep(codexStep)
			s, err = n.codexScreen(ctx, card.pane)
		}
		if err != nil {
			return answeredSoFar(i, err)
		}
		o := s.Question
		if o == nil || o.Index != i+1 || o.Total != len(qs) || !sameText(o.Question, q.Question) {
			if i == 0 {
				return refusal(screen.PromptChanged, "电脑上的 Codex 已经不在这道题上了（可能在电脑上答过了，或者换到了别的题），这次什么都没按。", nil)
			}
			return answeredSoFar(i, fmt.Errorf("答完第 %d 题后电脑上的界面不是第 %d 题了", i, i+1))
		}
		if o.Notes {
			if i == 0 {
				return refusal(screen.DialogOpen, "电脑上有人正在这道题的备注框里写东西，这次什么都没按。", nil)
			}
			return answeredSoFar(i, fmt.Errorf("第 %d 题的备注框开着", i+1))
		}
		answer := strings.TrimSpace(r.Answers[q.Question])
		if opt := matchOption(o.Options, answer); opt != nil {
			err = n.sendKeys(ctx, card.pane, opt.Key)
		} else {
			err = n.codexNotes(ctx, card.pane, o, answer)
		}
		if err != nil {
			return answeredSoFar(i, err)
		}
		time.Sleep(codexStep)
	}
	return n.codexTaken(ctx, session, card, nil)
}

// codexNotes gives a free answer: the cursor goes to "None of the above", tab opens its notes, the text goes in as a
// paste, enter submits the question.
func (n *Node) codexNotes(ctx context.Context, pane string, o *screen.CodexQuestionDialog, text string) error {
	other, sel := o.Other(), o.Selected()
	if other == nil || sel == nil {
		return fmt.Errorf("这道题没有「None of the above」可以写自己的回答")
	}
	var keys []string
	for k := atoiKey(sel.Key); k < atoiKey(other.Key); k++ {
		keys = append(keys, "down")
	}
	for k := atoiKey(sel.Key); k > atoiKey(other.Key); k-- {
		keys = append(keys, "up")
	}
	if err := n.sendKeys(ctx, pane, append(keys, "tab")...); err != nil {
		return err
	}
	time.Sleep(codexStep)
	s, err := n.codexScreen(ctx, pane)
	if err != nil {
		return err
	}
	if s.Question == nil || !s.Question.Notes || s.Question.Selected() == nil || s.Question.Selected().Key != other.Key {
		return fmt.Errorf("没能打开「None of the above」的备注框")
	}
	if err := n.sendText(ctx, pane, pasteStart+inertControls(text)+pasteEnd); err != nil {
		return err
	}
	time.Sleep(codexStep)
	if s, err = n.codexScreen(ctx, pane); err != nil {
		return err
	}
	if s.Question == nil || !s.Question.Notes || s.Question.NotesText == "" {
		return fmt.Errorf("备注框里没看到刚输入的回答，没有提交")
	}
	return n.sendKeys(ctx, pane, "enter")
}

func atoiKey(k string) int { return codexask.AtoiKey(k) }

// answeredSoFar marks a failure after some questions were answered: Codex has those, the rest wait on the computer.
func answeredSoFar(done int, err error) error { return codexask.AnsweredSoFar(done, err) }

// matchOption finds the option the answer names (Codex marks the recommended one with " (Recommended)").
func matchOption(opts []screen.CodexOption, answer string) *screen.CodexOption {
	return codexask.MatchOption(opts, answer)
}

// sameText compares texts as the terminal may have wrapped them.
func sameText(a, b string) bool { return codexask.SameText(a, b) }

// codexApprove answers an approval: allow (once, or "don't ask again" when the card offered it), or refuse — with the
// user's reason it stops the turn ("tell Codex what to do differently") and the reason goes in as the next message.
func (n *Node) codexApprove(ctx context.Context, card *codexCard, r proto.Resolution) error {
	if r.Allow == nil {
		return fmt.Errorf("审批要选同意或拒绝")
	}
	d := card.approval
	var opt *screen.CodexOption
	switch {
	case *r.Allow && r.Always:
		if opt = d.Role(screen.RoleSession); opt == nil {
			opt = d.Role(screen.RoleAlways)
		}
	case *r.Allow:
		opt = d.Role(screen.RoleAllow)
	case strings.TrimSpace(r.Message) != "":
		opt = d.Role(screen.RoleCancel)
	default:
		if opt = d.Role(screen.RoleDecline); opt == nil {
			opt = d.Role(screen.RoleCancel)
		}
	}
	if opt == nil {
		return fmt.Errorf("这个审批没有对应的选项")
	}
	if !n.cx.approvalOccurrenceMatches(card.ix.SessionID, card.ix.ID, card.ix.CreatedAt) {
		return refusal(screen.PromptChanged, "电脑上的审批已经变了（可能在电脑上答过了），这次什么都没按。", nil)
	}
	s, err := n.codexScreen(ctx, card.pane)
	if err == nil && s.View == screen.CodexTranscript {
		_ = n.sendKeys(ctx, card.pane, "q")
		time.Sleep(codexStep)
		s, err = n.codexScreen(ctx, card.pane)
	}
	if err != nil {
		return err
	}
	if s.Approval == nil || s.Approval.Rev != d.Rev {
		return refusal(screen.PromptChanged, "电脑上的审批已经变了（可能在电脑上答过了），这次什么都没按。", nil)
	}
	if !n.cx.approvalOccurrenceMatches(card.ix.SessionID, card.ix.ID, card.ix.CreatedAt) {
		return refusal(screen.PromptChanged, "电脑上的审批已经变了（可能在电脑上答过了），这次什么都没按。", nil)
	}
	if err := n.sendKeys(ctx, card.pane, opt.Key); err != nil {
		return err
	}
	gone := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		time.Sleep(codexStep)
		if s, err := n.codexScreen(ctx, card.pane); err == nil && (s.Approval == nil || s.Approval.Rev != d.Rev) {
			gone = true
			break
		}
	}
	if !gone {
		return uncertain(fmt.Errorf("按了「%s」，审批还在电脑上：在电脑上看看", opt.Label))
	}
	if opt.Role() != screen.RoleCancel || strings.TrimSpace(r.Message) == "" {
		return nil
	}
	// The turn stopped; the reason is the next message, once the box is back.
	var last error
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(codexPoll) {
		if last = n.codexReady(ctx, card.pane, true); last == nil {
			return n.codexType(ctx, card.pane, strings.TrimSpace(r.Message), codexPasted)
		}
	}
	return uncertain(fmt.Errorf("已经拒绝并停下了这一轮，但理由没发出去（%v）：在电脑上告诉它", last))
}
