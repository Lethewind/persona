package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
)

// Starting a Codex with no first message (docs/integrations/codex.md "Starting without a first message", #4961).
//
// Codex makes its thread only when it gets its first message, so a start without one has no thread id to answer with.
// The node runs the launcher in a new tab as for a start with a message (codex-start, with no message), waits for
// Codex's input box (answering the folder trust dialog, skipping an update offer), and answers with a row of its own:
// a waiting row (codexWait), keyed by an id the node makes, for the pane. The row takes the first message from the
// apps (sendFirstCodex) and opens its terminal; the user may as well type the message there. Once the thread exists
// it is attached to the row, never guessed from the directory:
//
//  1. the rollout the pane's own codex process holds open (its HERDR_PANE_ID): Codex 0.153, and any launcher whose
//     thread runs in its own process. Never an app-server's: a daemon a pane started inherits that pane's
//     HERDR_PANE_ID and holds every thread it runs;
//  2. the thread herdr's codex integration names for the pane;
//  3. a first message sent from the apps: the one thread begun since the row whose first message is exactly it and
//     that no other pane runs;
//  4. on the shared app-server daemon (0.163 and later), whose TUI holds no rollout: the only new thread in the
//     directory since the row began, when its first message shows on the screen of exactly one waiting pane.
//
// Anything else attaches nothing and is logged: the row stays, its terminal works, and the thread is listed as Codex
// history like any other. The row goes when codex leaves its pane.

// codexWaitPrefix starts a waiting row's id: a UUID whose first group is fixed, so the row is known as one after the
// node restarts, from the pane binding the hub gives back (loadState), with nothing more stored. A Codex thread's id (a
// UUIDv7) starts with its time in milliseconds, which reaches c0de0000 in some six thousand years; a Claude session's
// is random. The id construction and predicate live in codexask (#33387).
const codexWaitPrefix = codexask.WaitPrefix

func codexWaitID() string { return codexask.WaitID() }

func isCodexWaitID(id string) bool { return codexask.IsWaitID(id) }

// codexWait is a Codex opened with no first message, until its thread is known.
type codexWait struct {
	id, pane, cwd string
	// A manual tab belongs to the user. Only its temporary row has a record, with no launcher.
	manual bool
	// began is when codex was run in the pane: rules 3 and 4 take only threads begun after it.
	began time.Time
	// herdr is the thread herdr's codex integration names for the pane, titled the one its title names (setAgentsAt,
	// codexTitleThread); "" for none.
	herdr, titled string
	// excluded is the previous thread of a pane restarted by Clear Context.
	excluded string
	// judged counts the looks each new thread in the directory went through without being attached: after
	// codexJudgeLooks it no longer makes every look scan the processes (one Codex outside herdr in the same repository
	// would have it scan every second for as long as the row waits).
	judged map[string]int
	// note is why the last look attached nothing; logged when it changes.
	note string
	// missing counts the looks in a row that found no codex in the pane.
	missing int
}

var (
	// codexWaitTick is how often the waiting rows' threads are looked for.
	codexWaitTick = time.Second
	// codexBoxWait is how long a first message waits for Codex's input box (models loading, MCP servers starting).
	codexBoxWait = 20 * time.Second
	// codexFirstWait is how long a first message waits for its thread once typed.
	codexFirstWait = 45 * time.Second
	// codexWaitGone is how many looks in a row may find no codex in a waiting row's pane before the row goes.
	codexWaitGone = 10
	// codexStartPoll is how often a start or a first message looks at Codex's screen and threads again.
	codexStartPoll = 500 * time.Millisecond
	// codexDialogPause lets a dialog answered at the start go before the next look, which would otherwise answer it again.
	codexDialogPause = time.Second
)

// errCodexBoxLate: Codex runs in the new tab but its input box did not come up in time.
var errCodexBoxLate = errors.New("codex box late")

// codexLoadingRE: Codex 0.153 draws its input box before its model is known ("model:     loading" in the header).
var codexLoadingRE = codexask.LoadingRE

// codexBusyStarting: Codex starts its MCP servers after the model ("• Starting MCP servers (1/3): …"), and herdr
// shows the pane working meanwhile.
func codexBusyStarting(text string) bool { return codexask.BusyStarting(text) }

// waitCodexBox waits for the input box of Codex to be offered, for at most maxWait.
// The folder trust dialog and an update offer are answered on the way as
// waitCodexThread does. nil once the box shows with the model known; errCodexBoxLate when codex runs but its box did
// not come in time; the launcher's failure (codex-start's line) at once.
func (n *Node) waitCodexBox(ctx context.Context, pane string, maxWait time.Duration, exit ...*paneStartExit) error {
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(time.Until(deadline), codexStartPoll)):
		}
		text, err := n.readPane(ctx, pane, "visible", screen.DialogLines)
		if err != nil {
			continue
		}
		if err := n.codexStartupFailure(ctx, pane, text, exit); err != nil {
			return err
		}
		if codexSignInScreen(text) { // no input box comes before someone signs in (codex_start.go)
			return codexNotLoggedIn()
		}
		if n.answerCodexStartDialog(ctx, pane, text) {
			continue
		}
		if screen.ReadCodex(text).View == screen.CodexComposer && !codexLoadingRE.MatchString(text) {
			return nil
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if agent, err := n.paneAgent(ctx, pane); err == nil && agent != nil && agent.Agent == "codex" {
		return errCodexBoxLate
	}
	args := i18n.Args{"seconds": maxWait.Seconds()}
	code := "codex_no_box"
	key := "node-codex-start.no_box"
	if adoptedPane(ctx) != nil { // Run Agent Here (#5504) leaves the user's pane open.
		code = "codex_no_box_here"
		key = "node-codex-start.no_box_here"
	}
	return refusal(code, i18n.T(i18n.Default, key, args), args)
}

// answerCodexStartDialog answers what Codex shows before its input box as the user would for a start they asked for:
// the folder is trusted (they chose it), an update offer is skipped — with Skip's own key only, never enter, which
// would take the highlighted "Update now" and run the installer. true when it pressed a key.
func (n *Node) answerCodexStartDialog(ctx context.Context, pane, text string) bool {
	if d, keys := matchStartDialog(codexStartDialogs, text, startDialogPolicy{}); d != nil { // startdialogs.go
		_ = n.sendKeys(ctx, pane, keys...)
		_ = sleepCtx(ctx, codexDialogPause)
		return true
	}
	return false
}

// Codex's own update offer has these three choices. Escape skips it independently
// of the highlighted choice or whether this CLI requires Enter after a number.
// Never type Enter here: the default choice runs the installer. Other dialogs,
// or an update offer quoted inside a composer, do not authorize any key.
func codexSkipUpdateKeys(text string) []string { return codexask.SkipUpdateKeys(text) }

// openCodexWait makes the waiting row of a Codex the start opened with no message and answers with it.
func (n *Node) openCodexWait(ctx context.Context, pane, cwd, launcher, mode string, execution modelExecution, began time.Time, reportToken string) *proto.Session {
	w := &codexWait{id: codexWaitID(), pane: pane, cwd: cwd, began: began}
	if id, ok := ctx.Value(clearRestoreWaitKey{}).(string); ok {
		w.id = id
	}
	if p := clearingSession(ctx); p != nil {
		w.excluded = p.id
	}
	st := sessionState{Pane: pane, Launcher: launcher, Cwd: cwd, StartedAt: began.UTC(), Model: execution.Model, ModelEffort: execution.Effort, CodexStartTier: execution.ServiceTier}
	st.OrcaBackendWorkspace = localws.LaunchFrom(ctx) != nil && host.ParsePane(pane).Kind == host.Orca
	if mode == proto.ModeBypass { // as a start with a message keeps it (codex_start.go), for the thread to take
		st.AppMode = mode
	}
	if codexModeIsReadOnly(mode) {
		st.AppMode = proto.ModePlan
		st.PlanThen = proto.PlanAfterMode(execution.PlanThen)
	}
	keepClearMetadata(ctx, &st)
	n.state.put(w.id, st)
	n.mu.Lock()
	previous := n.codexWaiting[pane]
	n.panes[pane] = w.id // given back by the hub after a restart, which is how the row is known again (codexWaitOf)
	n.addCodexWaitLocked(w)
	n.bindReadonlyReportsLocked(reportToken, pane, w.id)
	n.mu.Unlock()
	if previous != nil && previous.manual {
		n.state.setPane(previous.id, "") // an explicit start took a pane discovered while its tab was opening
	}
	n.logf("codex %s: open with no first message, row %s", pane, w.id)
	_ = n.refreshHosts(ctx)
	if w.excluded != "" {
		// Some Codex versions already report the new native thread. A lazy thread stays on its empty waiting row.
		if thread, how := n.codexWaitThread(w, n.codexHeldThreads()); thread != "" {
			n.attachCodexWait(ctx, w, thread, how)
		}
		if thread := n.codexAttachedThread(w.id); thread != "" {
			return n.sessionFor(thread, n.codexStartAgent(ctx, thread, pane, cwd, proto.StatusIdle))
		}
	}
	a := n.codexStartAgent(ctx, w.id, pane, cwd, proto.StatusIdle)
	s := n.sessionFor(w.id, a)
	codexWaitRow(s, a)
	s.UpdatedAt = began.UTC()
	return s
}

// watchManualCodexLocked gives an unbound Codex its own row. The caller has checked the current host snapshot and
// holds n.mu, so overlapping refreshes create just one id. Only Persona starts have a recorded launcher.
func (n *Node) watchManualCodexLocked(a host.Agent) *codexWait {
	w := &codexWait{id: codexWaitID(), pane: a.PaneID, cwd: firstNonEmpty(a.ForegroundCwd, a.Cwd), began: time.Now().UTC(), manual: true}
	if n.panes == nil {
		n.panes = map[string]string{}
	}
	n.panes[w.pane] = w.id
	n.addCodexWaitLocked(w)
	return w
}

// saveManualCodexWait records the temporary binding for a restart, after the snapshot releases n.mu. If the thread
// was identified or its pane disappeared during this write, leave the temporary record unbound.
func (n *Node) saveManualCodexWait(w *codexWait) {
	n.state.put(w.id, sessionState{Pane: w.pane, Cwd: w.cwd, StartedAt: w.began})
	if n.codexWaitByID(w.id) != w {
		n.state.setPane(w.id, "")
	}
}

// addCodexWaitLocked registers w and starts looking for its thread; the caller holds n.mu.
func (n *Node) addCodexWaitLocked(w *codexWait) {
	if n.codexWaiting == nil {
		n.codexWaiting = map[string]*codexWait{}
	}
	n.codexWaiting[w.pane] = w
	if !n.codexWaitLooking {
		n.codexWaitLooking = true
		var disconnected <-chan struct{}
		if n.peer != nil {
			disconnected = n.peer.Done()
		}
		go n.lookForCodexThreads(codexWaitTick, disconnected)
	}
}

// codexWaitOf is the waiting row of a Codex pane, nil for none. After a restart the row is known again from the
// pane's binding to a waiting row's id and that id's record.
func (n *Node) codexWaitOf(pane string) *codexWait {
	n.mu.Lock()
	w := n.codexWaiting[pane]
	id := n.panes[pane]
	n.mu.Unlock()
	if w != nil || !isCodexWaitID(id) {
		return w
	}
	st, ok := n.state.get(id)
	if !ok || st.Pane != pane {
		return nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if w = n.codexWaiting[pane]; w == nil && n.panes[pane] == id {
		w = &codexWait{id: id, pane: pane, cwd: st.Cwd, began: st.StartedAt, manual: st.Launcher == ""}
		n.addCodexWaitLocked(w)
	}
	return w
}

// codexWaitByID is the waiting row id names, nil when it is none (or its thread came).
func (n *Node) codexWaitByID(id string) *codexWait {
	if !isCodexWaitID(id) {
		return nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, w := range n.codexWaiting {
		if w.id == id {
			return w
		}
	}
	return nil
}

// codexAttachedThread is the thread a waiting row became, "" while it waits or for any other id: a client that
// looked before the thread came still names the row.
func (n *Node) codexAttachedThread(id string) string {
	if !isCodexWaitID(id) {
		return ""
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.codexAttached[id].thread
}

// codexAttach is the thread a waiting row became, and when.
type codexAttach struct {
	thread string
	at     time.Time
}

// codexAttachedFor is how long requests that still name a row reach its thread: a page open on the row follows the
// pane to the thread within seconds (the apps), a node restart forgets them all.
const codexAttachedFor = time.Hour

// codexWaitRow makes a listed row the waiting row it is: Codex is open but no turn has run, whatever herdr says of
// the pane (Codex starting its MCP servers reads as working, then done), unless a dialog holds it.
func codexWaitRow(s *proto.Session, a host.Agent) { codexask.WaitRow(s, a) }

// codexHeld is what the Codex processes hold open now: by herdr pane, the threads its own codex process (not an
// app-server) writes; and every thread such a process holds, with its pane ("" outside herdr).
type codexHeld struct {
	byPane map[string][]heldThread
	owner  map[string]string
	ok     bool // every process could be read
}

type heldThread struct{ home, id, path string }

// codexHeldThreads scans the Codex processes and the rollouts they hold open.
func (n *Node) codexHeldThreads() codexHeld {
	held := codexHeld{byPane: map[string][]heldThread{}, owner: map[string]string{}}
	var procs []codexProcess
	listed := true
	if n.codices != nil {
		n.codices.mu.Lock()
		scan, checked := n.codices.scan, n.codices.checked
		n.codices.mu.Unlock()
		switch {
		case checked != nil:
			procs, listed = checked()
		case scan != nil:
			procs = scan()
		default:
			procs, listed = scanCodexProcessesChecked()
		}
	}
	var tuis []codexProcess
	for _, p := range procs {
		if p.endpoint == "" { // an app-server holds the threads of every client it serves
			tuis = append(tuis, p)
		}
	}
	open, read := scanOpenRollouts(tuis)
	held.ok = listed && read
	for _, p := range tuis {
		home := canonicalCodexHome(firstNonEmpty(p.home, n.codexHome()), n.home)
		var pane string
		switch {
		case p.pane != "":
			if n.hosts != nil {
				pane = n.herdrPaneIn(p.pane, p.herdrSession)
			} else {
				pane = p.pane
			}
		case p.herdrCore != "":
			pane = host.PaneRef{Kind: host.HerdrCore, ID: p.herdrCore}.String()
		case p.ternPane != "":
			pane = host.PaneRef{Kind: host.Tern, ID: p.ternPane}.String()
		case p.orcaPane != "":
			pane = host.PaneRef{Kind: host.Orca, ID: p.orcaPane}.String()
		}
		for _, path := range open[p.pid] {
			if !pathWithin(path, home) {
				continue
			}
			thread := rolloutThreadID(home, path)
			if thread == "" || metaOf(home, path).sub {
				continue
			}
			id := n.codexPublicID(home, thread)
			if n.herdrSessionBlocked(p.herdrSession) && !n.isAssistantSession(id) && !n.keptSessions()[id] {
				n.noteHerdrSessionID(id, p.herdrSession)
				continue
			}
			held.owner[id] = pane
			if pane != "" {
				held.byPane[pane] = append(held.byPane[pane], heldThread{home: home, id: id, path: path})
			}
		}
	}
	return held
}

// newThread is a thread begun since a waiting row, with its first message.
type newThread struct {
	id, first string
	began     time.Time
}

// newCodexThreads are the threads begun in w's directory since w began that have their first message, no other
// pane runs and no Codex process holds open for a pane other than w's. The filter order and ownership rules are
// codexask.SelectNewLazyThreads; this method only collects the rollout metadata and supplies the read/register ports.
func (n *Node) newCodexThreads(w *codexWait, held codexHeld) []newThread {
	resolved := w.cwd
	if r, err := filepath.EvalSymlinks(w.cwd); err == nil {
		resolved = r
	}
	filter := codexask.NewThreadFilter(w.pane, w.cwd, resolved, w.began, held.owner,
		func(id string) (string, bool) {
			if a, live := n.agent(id); live {
				return a.PaneID, true
			}
			return "", false
		})
	var lazy []codexask.LazyThread
	scanBy := time.Now().Add(n.codexHomeListBudget())
	for _, home := range n.codexRolloutHomes(w.pane) {
		for _, r := range n.firstMessageRollouts(home, scanBy) {
			h, path, rawID := home, r.path, r.id // bind per iteration for the deferred ports
			lazy = append(lazy, codexask.NewLazyThread(r.cwd, r.mtime, r.sub,
				func() (time.Time, string) { return codexThreadStart(path) },
				func() string { return n.codexPublicID(h, rawID) }))
		}
	}
	selected := codexask.SelectNewLazyThreads(lazy, filter)
	out := make([]newThread, 0, len(selected))
	for _, t := range selected {
		out = append(out, newThread{id: t.ID(), first: t.First(), began: t.Began()})
	}
	return out
}

// codexWaitThread is the thread rules 1 and 2 give a waiting row, and which rule; "" for none. The matching rules
// live in codexask.ChooseHeldThread.
func (n *Node) codexWaitThread(w *codexWait, held codexHeld) (string, string) {
	n.mu.Lock()
	named, titled := w.herdr, w.titled
	n.mu.Unlock()
	byPane := map[string][]codexask.HeldThread{}
	for pane, ts := range held.byPane {
		byPane[pane] = make([]codexask.HeldThread, len(ts))
		for i, t := range ts {
			byPane[pane][i] = codexask.NewHeldThread(t.home, t.id, t.path)
		}
	}
	core := codexask.NewHeldThreads(byPane, held.owner, held.ok)
	return codexask.ChooseHeldThread(core, w.pane, named, titled)
}

// codexTitleThread is the thread a waiting pane's title names ("<name> | <directory>"), when exactly one thread of
// the pane's Codex home has that whole name: what a /resume in that Codex shows, which on the shared app-server no
// process of the pane's holds (rule 1) and no new thread begins (rules 3, 4). A name cut short ("…") or shared by two
// threads names none.
func (n *Node) codexTitleThread(home string, a host.Agent) string {
	i := strings.LastIndex(a.Title, " | ")
	if i <= 0 {
		return ""
	}
	name := strings.TrimSpace(a.Title[:i])
	name = strings.TrimPrefix(name, "[ . ] Action Required | ")
	name = strings.TrimPrefix(name, "[ ! ] Action Required | ")
	if name == "" || strings.HasSuffix(name, "...") || strings.HasSuffix(name, "…") {
		return ""
	}
	var found []string
	for _, id := range threadsNamed(home, func(t string) bool { return t == name }) {
		if p := rolloutPath(home, id); p != "" && metaOf(home, p).sub {
			continue
		}
		found = append(found, id)
	}
	if len(found) != 1 {
		return ""
	}
	return n.codexPublicID(home, found[0])
}

// lookForCodexThreads looks for the waiting rows' threads every `every` (codexWaitTick, read by the caller) until none
// waits or this node's connection ends. A new node restores the rows from state.load.
func (n *Node) lookForCodexThreads(every time.Duration, disconnected <-chan struct{}) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for tick := 0; ; tick++ {
		select {
		case <-disconnected:
			n.mu.Lock()
			n.codexWaitLooking = false
			n.mu.Unlock()
			return
		case <-ticker.C:
		}
		n.mu.Lock()
		if len(n.codexWaiting) == 0 {
			n.codexWaitLooking = false
			n.mu.Unlock()
			return
		}
		waits := make([]*codexWait, 0, len(n.codexWaiting))
		for _, w := range n.codexWaiting {
			waits = append(waits, w)
		}
		n.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		n.lookForCodexThreadsOnce(ctx, waits, tick%codexWaitScanEvery == 0)
		cancel()
	}
}

// codexWaitScanEvery: with no new thread in a waiting row's directory and none named by herdr, the Codex processes
// are scanned only every this many looks (a row may wait for hours; a scan lists every process's environment). A
// thread rule 1 finds with no new rollout is an older one the user resumed in that Codex.
const codexWaitScanEvery = 15

// lookForCodexThreadsOnce is one look: each row whose thread rule 1 or 2 knows is attached, then rule 4 over the
// rest; a row whose pane runs no codex any more goes. The processes are scanned when a row has a thread to find or
// full says so.
func (n *Node) lookForCodexThreadsOnce(ctx context.Context, waits []*codexWait, full bool) {
	var live []*codexWait
	for _, w := range waits {
		if n.codexWaitGone(ctx, w) {
			continue
		}
		live = append(live, w)
		n.mu.Lock()
		named := w.herdr != "" || w.titled != ""
		n.mu.Unlock()
		if named {
			full = true
		}
		for _, t := range n.newCodexThreads(w, codexHeld{}) {
			if codexask.JudgeBelow(w.judged, t.id, codexJudgeLooks) {
				full = true
			}
		}
	}
	if !full {
		return
	}
	held := n.codexHeldThreads()
	var rest []*codexWait
	for _, w := range live {
		if thread, how := n.codexWaitThread(w, held); thread != "" {
			n.attachCodexWait(ctx, w, thread, how)
			continue
		} else if how != "" {
			n.codexWaitNote(w, how)
			continue
		}
		rest = append(rest, w)
	}
	n.attachCodexByScreen(ctx, rest, held)
	for _, w := range rest {
		if n.codexWaitByID(w.id) != w {
			continue
		}
		if w.judged == nil {
			w.judged = map[string]int{}
		}
		for _, t := range n.newCodexThreads(w, held) {
			codexask.Judge(w.judged, t.id)
		}
	}
}

// codexJudgeLooks: a new thread that no rule attached in this many looks is looked at again only with the periodic
// full scan (codexWaitScanEvery).
const codexJudgeLooks = 3

// codexWaitGone drops a waiting row whose pane runs no codex any more (codexWaitGone looks in a row): the user quit
// Codex before it had a thread, or closed the tab. Its terminal is left as it is.
func (n *Node) codexWaitGone(ctx context.Context, w *codexWait) bool {
	if _, live := n.agent(w.id); live {
		w.missing = 0
		return false
	}
	if a, err := n.paneAgent(ctx, w.pane); err == nil && a != nil && a.Agent == "codex" {
		w.missing = 0
		return false
	}
	if w.missing++; w.missing < codexWaitGone {
		return false
	}
	n.mu.Lock()
	if n.codexWaiting[w.pane] == w {
		delete(n.codexWaiting, w.pane)
	}
	if n.panes[w.pane] == w.id {
		delete(n.panes, w.pane)
		n.revokePaneReportsLocked(w.pane)
	}
	n.mu.Unlock()
	n.state.setPane(w.id, "")
	n.logf("codex %s: left its pane before it had a thread; row %s goes", w.pane, w.id)
	n.notifySessions()
	return true
}

// attachCodexByScreen is rule 4, for the rows whose codex process holds no rollout (the TUI of a shared app-server):
// a row takes a thread only when that thread is the one new thread in its directory since it began, the thread is
// at least two seconds old (a codex process of its own would hold it by then: rule 1), and its first message shows
// on the screen of this row's pane and of no other waiting row's.
func (n *Node) attachCodexByScreen(ctx context.Context, waits []*codexWait, held codexHeld) {
	if len(waits) == 0 {
		return
	}
	screens := map[string]string{}
	screenOf := func(pane string) string {
		if s, ok := screens[pane]; ok {
			return s
		}
		text, _ := n.readPane(ctx, pane, "recent", 200)
		screens[pane] = text
		return text
	}
	n.mu.Lock()
	all := make([]*codexWait, 0, len(n.codexWaiting))
	for _, w := range n.codexWaiting {
		all = append(all, w)
	}
	n.mu.Unlock()
	for _, w := range waits {
		threads := n.newCodexThreads(w, held)
		switch {
		case len(threads) == 0:
			continue
		case len(threads) > 1:
			n.codexWaitNote(w, fmt.Sprintf("%d new threads in its directory", len(threads)))
			continue
		case time.Since(threads[0].began) < 2*time.Second:
			continue
		}
		t := threads[0]
		if time.Since(t.began) < 2*time.Second {
			continue
		}
		var on []string
		for _, o := range all {
			if codexMessageShown(screenOf(o.pane), t.first) {
				on = append(on, o.pane)
			}
		}
		decision := codexask.ScreenRule(codexask.NewThread(t.id, t.first, t.began), on, w.pane, time.Now())
		switch {
		case decision.Attach():
			n.attachCodexWait(ctx, w, t.id, "its first message shows on this pane only")
		case decision.Note() != "":
			n.codexWaitNote(w, decision.Note())
		}
	}
}

// codexMessageShown: the screen shows message as a user message of Codex's: a "› " line with the lines indented
// under it, the same text once the wrapping and the indent are taken out. The input box is such a block too, and
// counts (a message still in a box makes the match ambiguous, never wrong).
func codexMessageShown(text, message string) bool { return codexask.MessageShown(text, message) }

// codexWaitNote logs why a waiting row has no thread yet, once per reason.
func (n *Node) codexWaitNote(w *codexWait, note string) {
	n.mu.Lock()
	changed := w.note != note
	w.note = note
	n.mu.Unlock()
	if changed {
		n.logf("codex %s: row %s not attached: %s", w.pane, w.id, note)
	}
}

// attachCodexWait binds w's pane to the thread and forwards requests that still name the waiting row. An app
// start's record follows its thread. A manually opened tab stays the user's.
func (n *Node) attachCodexWait(ctx context.Context, w *codexWait, thread, how string) bool {
	if thread == w.excluded {
		return false
	}
	n.mu.Lock()
	waits := n.codexWaiting[w.pane] == w
	n.mu.Unlock()
	if !waits {
		return false
	}
	// The thread's record first, then the pane moves to it in the same step that ends the wait: a list built in between
	// would find the pane still bound to the row's id and make the row again (codexWaitOf).
	if !w.manual {
		st, _ := n.state.get(w.id)
		n.state.put(thread, sessionState{Pane: w.pane, Launcher: st.Launcher, Cwd: st.Cwd, Model: st.Model, ModelEffort: st.ModelEffort, CodexStartTier: st.CodexStartTier,
			StartedAt: st.StartedAt, AppMode: st.AppMode, AppModeExplicit: st.AppModeExplicit, CreationID: st.CreationID, Incarnation: st.Incarnation, TodoCreationID: st.TodoCreationID,
			OrcaBackendWorkspace: st.OrcaBackendWorkspace, PersonaTab: st.PersonaTab, PlanThen: st.PlanThen,
			InheritedTitle: st.InheritedTitle, TaskID: st.TaskID, WorkspaceID: st.WorkspaceID, WorkspaceHost: st.WorkspaceHost,
			WorkspaceLabel: st.WorkspaceLabel, SideOf: st.SideOf, IsSubagent: st.IsSubagent, ParentSessionID: st.ParentSessionID,
			ParentMachineID: st.ParentMachineID, SubagentOrigin: st.SubagentOrigin})
	}
	n.mu.Lock()
	occupied := n.agents[thread].PaneID
	// Only live owners block an identified manual resume. n.panes also remembers closed Persona starts for restore.
	belongsElsewhere := w.manual && (occupied != "" && occupied != w.pane || !n.codexThreadAvailableLocked(w.pane, thread, n.codexManual))
	if n.codexWaiting[w.pane] != w || belongsElsewhere {
		n.mu.Unlock()
		return false
	}
	delete(n.codexWaiting, w.pane)
	n.panes[w.pane] = thread
	for token, grant := range n.readonlyReports {
		if grant.pane == w.pane && grant.session == w.id {
			n.bindReadonlyReportsLocked(token, w.pane, thread)
		}
	}
	if n.codexAttached == nil {
		n.codexAttached = map[string]codexAttach{}
	}
	for id, a := range n.codexAttached { // a client that still names a row asks within minutes, not hours
		if time.Since(a.at) > codexAttachedFor {
			delete(n.codexAttached, id)
		}
	}
	n.codexAttached[w.id] = codexAttach{thread: thread, at: time.Now()}
	if w.manual {
		if n.codexManual == nil {
			n.codexManual = map[string]string{}
		}
		n.codexManual[w.pane] = thread
	}
	n.mu.Unlock()
	n.state.setPane(w.id, "")
	n.logf("codex %s: thread %s attached to row %s (%s)", w.pane, thread, w.id, how)
	if !w.manual {
		n.namePersonaTab(ctx, w.pane, thread)
		if w.excluded != "" {
			n.mu.Lock()
			a := n.agents[w.id]
			mark := n.personaTabLocked(a)
			n.mu.Unlock()
			if mark == w.id {
				if h, ref, err := n.paneHost(w.pane); err == nil {
					if launch, ok := h.(host.Launcher); ok {
						n.markPersonaTab(ctx, launch, ref, thread)
					}
				}
			}
		}
	}
	_ = n.refreshHosts(ctx)
	n.notifySessions()
	return true
}

// sendFirstCodex types the first message into a waiting row's Codex and answers with the session of the thread it
// began; nil (and no error) when the message went in but its thread could not be told apart (rule 3 found two), in
// which case the row stays until rule 1 or 2 knows it.
func (n *Node) sendFirstCodex(ctx context.Context, w *codexWait, text string, images []proto.Image) (*proto.Session, error) {
	if len(images) > 0 {
		return nil, refusal("codex_first_text", "Codex 的第一条消息只能是文字：去掉图片或文件再发，这次什么都没输入。", nil)
	}
	if strings.TrimSpace(text) == "" {
		return nil, refusal("codex_first_text", "第一条消息是空的，这次什么都没输入。", nil)
	}
	if err := n.codexBoxFor(ctx, w.pane); err != nil {
		return nil, err
	}
	text = inertControls(text) // as typed: the thread's first message is matched against it
	sent := time.Now()
	if err := n.typeCodexFirst(ctx, w.pane, text); err != nil {
		return nil, err
	}
	n.execution().Input().Typed(w.pane, text)
	thread, how, err := n.waitFirstThread(ctx, w, text, sent)
	if err != nil {
		return nil, err
	}
	if thread == "" {
		n.codexWaitNote(w, how)
		return nil, nil
	}
	if !n.attachCodexWait(ctx, w, thread, how) {
		thread = n.codexAttachedThread(w.id) // another look attached it, or the candidate belongs to a different pane
		if thread == "" {
			return nil, nil
		}
	}
	return n.codexWaitSession(w, thread), nil
}

// codexWaitSession is the session of the thread w became, as listed, else as its pane runs it.
func (n *Node) codexWaitSession(w *codexWait, thread string) *proto.Session {
	a, ok := n.agent(thread)
	if !ok {
		a = host.Agent{Agent: "codex", PaneID: w.pane, Cwd: w.cwd, AgentStatus: proto.StatusWorking}
	}
	s := n.sessionFor(thread, a)
	s.Agent = "codex"
	return s
}

// waitFirstThread waits for the thread a first message typed at sent began: rule 1 or 2, else rule 3. "" with the
// reason when rule 3 found more than one; an error when none came in codexFirstWait (the message went in: it may
// still make its thread, so it is not to be sent again).
func (n *Node) waitFirstThread(ctx context.Context, w *codexWait, text string, sent time.Time) (string, string, error) {
	deadline := time.Now().Add(codexFirstWait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return "", "", uncertain(ctx.Err())
		case <-time.After(codexStartPoll):
		}
		if n.codexWaitByID(w.id) != w { // attached meanwhile (the look found it first)
			if t := n.codexAttachedThread(w.id); t != "" {
				return t, "attached by the look", nil
			}
			return "", "", codexFirstUnconfirmed("Codex 在会话出现前离开了这个标签")
		}
		held := n.codexHeldThreads()
		if thread, how := n.codexWaitThread(w, held); thread != "" {
			return thread, how, nil
		}
		candidates := n.newCodexThreads(w, held)
		threads := make([]codexask.Thread, len(candidates))
		for i, t := range candidates {
			threads[i] = codexask.NewThread(t.id, t.first, t.began)
		}
		match := codexask.MatchFirstMessage(threads, text, sent)
		switch {
		case len(match) == 1:
			return match[0], "its first message is the one sent", nil
		case len(match) > 1:
			return "", fmt.Sprintf("%d new threads begin with the message sent", len(match)), nil
		}
	}
	return "", "", codexFirstUnconfirmed(fmt.Sprintf("消息已经输入 Codex，但 %d 秒内没等到它的会话出现：在电脑上看看", int(codexFirstWait.Seconds())))
}

// codexFirstUnconfirmed: the first message was typed, its thread did not show: it may still come, so the message is
// not to be sent again (delivered unknown).
func codexFirstUnconfirmed(message string) error { return codexask.FirstUnconfirmed(message) }

// codexBoxFor brings a waiting row's Codex to its empty input box for the first message (codexBoxWait at most): the
// trust dialog and an update offer are answered, a model still loading and MCP servers starting are waited out, the
// transcript pager and 0.163's question pane are folded away (codexReady). A draft typed at the computer, an approval,
// a question or a dialog not ours to answer refuses with nothing typed; so does a box that does not come in time.
func (n *Node) codexBoxFor(ctx context.Context, pane string) error {
	deadline := time.Now().Add(codexBoxWait)
	for {
		text, err := n.readPane(ctx, pane, "visible", screen.DialogLines)
		if err == nil && !n.answerCodexStartDialog(ctx, pane, text) {
			s, err := n.codexScreen(ctx, pane)
			if err == nil {
				switch s.View {
				case screen.CodexComposer:
					if s.Draft != "" {
						return refusal(screen.InputDraft, codexDraftMessage(s.Draft), map[string]any{"draft": s.Draft})
					}
					if !codexLoadingRE.MatchString(text) && !codexBusyStarting(text) {
						return nil
					}
				case screen.CodexTranscript, screen.CodexAsyncPane, screen.CodexApproval, screen.CodexQuestion, screen.CodexDialog:
					if err := n.codexReady(ctx, pane, true); err != nil {
						return err
					}
				}
			}
		}
		if time.Now().After(deadline) {
			return refusal("codex_not_ready", "电脑上的 Codex 还没到输入框（还在加载，或开着别的界面），这次什么都没输入。", nil)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(codexStartPoll):
		}
	}
}

// codexWaitCalls answers what a waiting row has no thread for: an empty conversation, nothing to watch, no modes.
// Its terminal calls are the pane's as usual (handled false).
func (n *Node) codexWaitCalls(method, id string, userInputs bool) (any, error, bool) {
	switch method {
	case "session.items":
		history := "codex-wait:" + id
		if userInputs {
			return proto.UserInputIndex{Inputs: []proto.UserInputPosition{}, History: history}, nil, true
		}
		return map[string]any{"items": []proto.Item{}, "has_more": false, "history": history, "to_seq": 0}, nil, true
	case "session.item", "session.image", "session.visualization":
		return nil, fmt.Errorf("no item"), true
	case "session.watch", "session.unwatch":
		return okResult(nil), nil, true
	case "session.modes", "session.queue.edit", "session.queue.send_now", "session.fork":
		return nil, refusal("codex_waiting", "Codex 还没收到第一条消息：这个操作要等它有了会话", nil), true
	}
	return nil, nil, false
}

// sendFirstCodexCall is session.send to a waiting row: the first message, once per client_msg_id, answered with the
// session of the thread it began ("session", left out when it could not be told apart). The apps' echo of the
// message is the thread's: its first line carries the client_msg_id as a message to the thread would (echo.go).
func (n *Node) sendFirstCodexCall(ctx context.Context, w *codexWait, params json.RawMessage, text string, images []proto.Image) (any, error) {
	var opts sendOpts
	_ = json.Unmarshal(params, &opts)
	var meta struct {
		Source *proto.MessageSource `json:"message_source"`
	}
	_ = json.Unmarshal(params, &meta)
	var s *proto.Session
	sent := time.Now()
	err := n.execution().Deliveries().Once(opts.ClientMsgID, func() error {
		// One first message at a time (two phones, a quick second tap): the second finds the thread the first began
		// and goes to it as any message does.
		unlock, err := n.inputTurn(ctx, w.id)
		if err != nil {
			return err
		}
		defer unlock()
		if n.codexWaitByID(w.id) != w {
			thread := n.codexAttachedThread(w.id)
			if thread == "" {
				return n.stoppedRefusal(w.id) // Codex left its tab before a first message
			}
			// as session.send to the thread: its echo counted from where its transcript is now (node.go)
			if err := n.sendWithEcho(thread, opts.ClientMsgID, text, len(images), n.echoBase(thread), meta.Source, nil, func() error {
				return n.send(ctx, thread, text, images, opts)
			}); err != nil {
				return err
			}
			s = n.codexWaitSession(w, thread)
			return nil
		}
		if exitCommand(text) && len(images) == 0 { // "/exit": Codex quits as any agent's would, nothing typed (control.go)
			return n.exitAgent(ctx, w.id)
		}
		s, err = n.sendFirstCodex(ctx, w, text, images)
		return err
	})
	if err != nil {
		return nil, err
	}
	out := map[string]any{"ok": true}
	if s != nil && s.SessionID != w.id {
		out["session"] = s
		if opts.ClientMsgID != "" && n.echoes.expect(echoRecord{SessionID: s.SessionID, ClientMsgID: opts.ClientMsgID, Text: text, Source: meta.Source, SentAt: sent}) {
			if cur, ok := n.echoes.record(s.SessionID, opts.ClientMsgID); ok {
				n.notifyEcho(cur)
			}
		}
	}
	return out, nil
}

// withSessionID is params with session_id replaced: calls that read their own fields from params see the same id.
func withSessionID(params json.RawMessage, id string) json.RawMessage {
	return codexask.WithSessionID(params, id)
}

// withParam is params with key set to value, for the calls that read their own fields from params (an @-quote's note
// in a message's text, session_mention.go); params as they are when they are no JSON object.
func withParam(params json.RawMessage, key string, value any) json.RawMessage {
	return codexask.WithParam(params, key, value)
}
