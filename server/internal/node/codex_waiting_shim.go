package node

import (
	"github.com/nwverse/persona/server/internal/node/transcriptindex"

	"context"
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/codexrewrite"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Starting a Codex with no first message (docs/integrations/codex.md "Starting without a first message", #4961).
//
// A start without a prompt returns a waiting row. Once a thread exists,
// it can be attached only through the following evidence.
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

func codexWaitID() string { return codexask.WaitID() }

func isCodexWaitID(id string) bool { return codexask.IsWaitID(id) }

// codexLook is what the looks for one waiting row's thread have come to (lookForCodexThreads).
type codexLook struct {
	// judged counts the looks each new thread in the directory went through without being attached: after
	// codexJudgeLooks it no longer makes every look scan the processes (one Codex outside herdr in the same repository
	// would have it scan every second for as long as the row waits).
	judged map[string]int
	// note is why the last look, or the first message, attached nothing; logged when it changes; n.mu.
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

// codexLoadingRE: Codex 0.153 draws its input box before its model is known ("model:     loading" in the header).
var codexLoadingRE = codexask.LoadingRE

// codexBusyStarting: Codex starts its MCP servers after the model ("• Starting MCP servers (1/3): …"), and herdr
// shows the pane working meanwhile.
func codexBusyStarting(text string) bool { return codexask.BusyStarting(text) }

// waitCodexBox waits for the input box of the Codex that a start opened in pane.
func (n *Node) waitCodexBox(ctx context.Context, pane string, maxWait time.Duration, exit ...*paneStartExit) error {
	return n.codexStartWait(pane, codexStartPoll, maxWait, exit...).Box(ctx, adoptedPane(ctx) != nil)
}

// answerCodexStartDialog answers what Codex shows before its input box (codexstart.DialogKeys); true when it did.
func (n *Node) answerCodexStartDialog(ctx context.Context, pane, text string) bool {
	keys := codexstart.DialogKeys(text)
	if keys == nil {
		return false
	}
	_ = n.sendKeys(ctx, pane, keys...)
	_ = sleepCtx(ctx, codexDialogPause)
	return true
}

// openCodexWait makes the waiting row of a Codex the start opened with no message and answers with it.
func (n *Node) openCodexWait(ctx context.Context, pane, cwd, launcher, mode string, execution modelExecution, began time.Time, reportToken string) *proto.Session {
	id, excluded := codexWaitID(), ""
	if restored, ok := ctx.Value(clearRestoreWaitKey{}).(string); ok {
		id = restored
	}
	if p := clearingSession(ctx); p != nil {
		excluded = p.id
	}
	w := panes.NewWait(id, pane, cwd, began, false, excluded)
	at := startPlace{pane: pane, backend: localws.LaunchFrom(ctx) != nil && host.ParsePane(pane).Kind == host.Orca, cleared: clearingSession(ctx), retry: retryStartFrom(ctx)}
	n.state.startCodexWait(id, at, launcher, cwd, mode, execution, began)
	// The hub gives the binding back after a restart, which is how the row is known again (codexWaitOf).
	previous := n.panes.AddWait(n.paneGrants(), w, reportToken)
	n.mu.Lock()
	n.lookForWaitsLocked()
	n.mu.Unlock()
	if previous != nil && previous.Manual() {
		n.state.detachPane(previous.ID()) // an explicit start took a pane discovered while its tab was opening
	}
	n.logf("codex %s: open with no first message, row %s", pane, id)
	_ = n.refreshHosts(ctx)
	if excluded != "" {
		// Some Codex versions already report the new native thread. A lazy thread stays on its empty waiting row.
		if thread, how := n.codexWaitThread(w, n.codexHeldThreads()); thread != "" {
			n.attachCodexWait(ctx, w, thread, how)
		}
		if thread := n.panes.View().Attached(id); thread != "" {
			return n.sessionFor(thread, n.codexStartAgent(ctx, thread, pane, cwd, proto.StatusIdle))
		}
	}
	a := n.codexStartAgent(ctx, id, pane, cwd, proto.StatusIdle)
	s := n.sessionFor(id, a)
	codexWaitRow(s, a)
	s.UpdatedAt = began.UTC()
	return s
}

// lookForWaitsLocked starts looking for the threads of the waiting rows, one just added; the caller holds n.mu.
func (n *Node) lookForWaitsLocked() {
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
func (n *Node) codexWaitOf(pane string) *panes.Wait {
	v := n.panes.View()
	w, id := v.Wait(pane), v.Session(pane)
	if w != nil || !isCodexWaitID(id) || n.state == nil {
		return w
	}
	st, ok := n.state.get(id)
	if !ok || st.Pane != pane {
		return nil
	}
	w = n.panes.RestoreWait(panes.NewWait(id, pane, st.Cwd, st.StartedAt, st.Launcher == "", ""))
	n.mu.Lock()
	n.lookForWaitsLocked()
	n.mu.Unlock()
	return w
}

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
			if !codexdesktop.PathWithin(path, home) {
				continue
			}
			thread := rolloutThreadID(home, path)
			if thread == "" || metaOf(home, path).sub {
				continue
			}
			id := n.codexPublicID(home, thread)
			if n.herdrSessionBlocked(p.herdrSession) && !n.isAssistantSession(id) && !n.listPolicy.KeepHas(id) {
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
func (n *Node) newCodexThreads(w *panes.Wait, held codexHeld) []newThread {
	resolved := w.Cwd()
	if r, err := filepath.EvalSymlinks(w.Cwd()); err == nil {
		resolved = r
	}
	filter := codexask.NewThreadFilter(w.Pane(), w.Cwd(), resolved, w.Began(), held.owner,
		func(id string) (string, bool) {
			if a, live := n.agent(id); live {
				return a.PaneID, true
			}
			return "", false
		}, localpath.SameDir)
	selected := codexask.SelectNewLazyThreads(slices.Collect(n.recentCodexThreads(w.Pane())), filter)
	out := make([]newThread, 0, len(selected))
	for _, t := range selected {
		out = append(out, newThread{id: t.ID(), first: t.First(), began: t.Began()})
	}
	return out
}

// recentCodexThreads are the recent rollouts of the Codex homes pane may write to. A rollout is read, and its public id
// registered, only when a rule asks.
func (n *Node) recentCodexThreads(pane string) iter.Seq[codexask.LazyThread] {
	return func(yield func(codexask.LazyThread) bool) {
		scanBy := time.Now().Add(n.codexHomeListBudget())
		for _, home := range n.codexRolloutHomes(pane) {
			for _, r := range n.firstMessageRollouts(home, scanBy) {
				if !yield(codexask.NewLazyThread(r.cwd, r.mtime, r.sub,
					func() (time.Time, string) { return codexThreadStart(r.path) },
					func() string { return n.codexPublicID(home, r.id) })) {
					return
				}
			}
		}
	}
}

// codexWaitThread is the thread rules 1 and 2 give a waiting row, and which rule; "" for none. The matching rules
// live in codexask.ChooseHeldThread.
func (n *Node) codexWaitThread(w *panes.Wait, held codexHeld) (string, string) {
	n.mu.Lock()
	named, titled := w.Threads()
	n.mu.Unlock()
	byPane := map[string][]codexask.HeldThread{}
	for pane, ts := range held.byPane {
		byPane[pane] = make([]codexask.HeldThread, len(ts))
		for i, t := range ts {
			byPane[pane][i] = codexask.NewHeldThread(t.home, t.id, t.path)
		}
	}
	core := codexask.NewHeldThreads(byPane, held.owner, held.ok)
	return codexask.ChooseHeldThread(core, w.Pane(), named, titled)
}

// codexTitleThread is the thread a waiting pane's title names ("<name> | <directory>"), when exactly one thread of
// the pane's Codex home has that whole name: what a /resume in that Codex shows, which on the shared app-server no
// process of the pane's holds (rule 1) and no new thread begins (rules 3, 4). A name cut short ("…") or shared by two
// threads names none.
func (n *Node) codexTitleThread(home string, a host.Agent) string {
	name, _, ok := codexrewrite.TitleName(a.Title)
	if !ok || strings.HasSuffix(name, "...") || strings.HasSuffix(name, "…") {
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
		v := n.panes.View() // under n.mu: a row added since finds the look over, and starts another
		maps.DeleteFunc(n.codexLooks, func(w *panes.Wait, _ *codexLook) bool { return v.Wait(w.Pane()) != w })
		waits := v.Waits()
		if len(waits) == 0 {
			n.codexWaitLooking = false
			n.mu.Unlock()
			return
		}
		n.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		n.lookForCodexThreadsOnce(ctx, waits, tick%codexWaitScanEvery == 0)
		cancel()
	}
}

// codexLookLocked is what the looks for w's thread have come to so far; the caller holds n.mu. The look itself is the
// only one to read or write its counts, so it may let go of the lock.
func (n *Node) codexLookLocked(w *panes.Wait) *codexLook {
	look := n.codexLooks[w]
	if look == nil {
		if n.codexLooks == nil {
			n.codexLooks = map[*panes.Wait]*codexLook{}
		}
		look = &codexLook{judged: map[string]int{}}
		n.codexLooks[w] = look
	}
	return look
}

// codexWaitScanEvery: with no new thread in a waiting row's directory and none named by herdr, the Codex processes
// are Scanned only every this many looks (a row may wait for hours; a scan lists every process's environment). A
// thread rule 1 finds with no new rollout is an older one the user resumed in that Codex.
const codexWaitScanEvery = 15

// lookForCodexThreadsOnce is one look: each row whose thread rule 1 or 2 knows is attached, then rule 4 over the
// rest; a row whose pane runs no codex any more goes. The processes are Scanned when a row has a thread to find or
// full says so.
func (n *Node) lookForCodexThreadsOnce(ctx context.Context, waits []*panes.Wait, full bool) {
	var live []*panes.Wait
	for _, w := range waits {
		if n.codexWaitGone(ctx, w) {
			continue
		}
		live = append(live, w)
		n.mu.Lock()
		reported, titled := w.Threads()
		look := n.codexLookLocked(w)
		n.mu.Unlock()
		if reported != "" || titled != "" {
			full = true
		}
		for _, t := range n.newCodexThreads(w, codexHeld{}) {
			if codexask.JudgeBelow(look.judged, t.id, codexJudgeLooks) {
				full = true
			}
		}
	}
	if !full {
		return
	}
	held := n.codexHeldThreads()
	var rest []*panes.Wait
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
		if n.panes.View().WaitByID(w.ID()) != w {
			continue
		}
		n.mu.Lock()
		look := n.codexLookLocked(w)
		n.mu.Unlock()
		for _, t := range n.newCodexThreads(w, held) {
			codexask.Judge(look.judged, t.id)
		}
	}
}

// codexJudgeLooks: a new thread that no rule attached in this many looks is looked at again only with the periodic
// full scan (codexWaitScanEvery).
const codexJudgeLooks = 3

// codexWaitGone drops a waiting row whose pane runs no codex any more (codexWaitGone looks in a row): the user quit
// Codex before it had a thread, or closed the tab. Its terminal is left as it is.
func (n *Node) codexWaitGone(ctx context.Context, w *panes.Wait) bool {
	n.mu.Lock()
	look := n.codexLookLocked(w)
	n.mu.Unlock()
	if _, live := n.agent(w.ID()); live {
		look.missing = 0
		return false
	}
	if a, err := n.paneAgent(ctx, w.Pane()); err == nil && a != nil && a.Agent == "codex" {
		look.missing = 0
		return false
	}
	if look.missing++; look.missing < codexWaitGone {
		return false
	}
	if n.panes.DropWait(readonlyreport.NewWaitGrants(&n.readonlyReports, n.serveCtx), w) { // else it went before, and the record under its id may be another row's now
		n.codexWaitEnded(w)
	}
	return true
}

// codexWaitEnded finishes what the book began by ending w (nil: no row ended), once the caller has let go of n.mu.
func (n *Node) codexWaitEnded(w *panes.Wait) {
	if w != nil {
		n.state.detachPane(w.ID())
		n.logf("codex %s: left its pane before it had a thread; row %s goes", w.Pane(), w.ID())
		n.notifySessions()
	}
}

// attachCodexByScreen is rule 4, for the rows whose codex process holds no rollout (the TUI of a shared app-server):
// a row takes a thread only when that thread is the one new thread in its directory since it began, the thread is
// at least two seconds old (a codex process of its own would hold it by then: rule 1), and its first message shows
// on the screen of this row's pane and of no other waiting row's.
func (n *Node) attachCodexByScreen(ctx context.Context, waits []*panes.Wait, held codexHeld) {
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
	all := n.panes.View().Waits()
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
		var on []string
		for _, o := range all {
			if codexMessageShown(screenOf(o.Pane()), t.first) {
				on = append(on, o.Pane())
			}
		}
		decision := codexask.ScreenRule(codexask.NewThread(t.id, t.first, t.began), on, w.Pane(), time.Now())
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
func (n *Node) codexWaitNote(w *panes.Wait, note string) {
	n.mu.Lock()
	look := n.codexLookLocked(w)
	changed := look.note != note
	look.note = note
	n.mu.Unlock()
	if changed {
		n.logf("codex %s: row %s not attached: %s", w.Pane(), w.ID(), note)
	}
}

// attachCodexWait binds w's pane to the thread and forwards requests that still name the waiting row; false: no change.
func (n *Node) attachCodexWait(ctx context.Context, w *panes.Wait, thread, how string) bool {
	thread = readonlyreport.NormalizeCodexThread(w.Pane(), thread, n.codexPublicForPane)
	if thread == "" || thread == w.Excluded() || thread == w.ID() {
		return false
	}
	state := n.state
	var attached bool
	if state == nil {
		n.mu.Lock()
		grants := readonlyreport.NewWaitGrants(&n.readonlyReports, n.serveCtx) // the look outlasts its connection by a round
		attached = n.panes.Promote(grants, w, thread, time.Now())
		n.mu.Unlock()
	} else {
		attached = state.promoteWait(w, thread, func(promote func(*panes.PaneBook, panes.GrantStore, time.Time)) {
			n.mu.Lock()
			defer n.mu.Unlock()
			grants := readonlyreport.NewWaitGrants(&n.readonlyReports, n.serveCtx)
			promote(&n.panes, grants, time.Now())
		})
	}
	if !attached {
		return false
	}
	n.logf("codex %s: thread %s attached to row %s (%s)", w.Pane(), thread, w.ID(), how)
	if !w.Manual() {
		n.namePersonaTab(ctx, w.Pane(), thread)
		if w.Excluded() != "" {
			n.mu.Lock()
			v := n.panes.View()
			mark := n.personaTabLocked(v, v.Agent(thread))
			n.mu.Unlock()
			if mark == w.ID() {
				if h, ref, err := n.paneHost(w.Pane()); err == nil {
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
func (n *Node) sendFirstCodex(ctx context.Context, w *panes.Wait, text string, images []proto.Image) (*proto.Session, error) {
	if len(images) > 0 {
		return nil, refusal("codex_first_text", "Codex 的第一条消息只能是文字：去掉图片或文件再发，这次什么都没输入。", nil)
	}
	if strings.TrimSpace(text) == "" {
		return nil, refusal("codex_first_text", "第一条消息是空的，这次什么都没输入。", nil)
	}
	if err := n.codexBoxFor(ctx, w.Pane()); err != nil {
		return nil, err
	}
	text = inertControls(text) // as typed: the thread's first message is matched against it
	sent := time.Now()
	if err := n.typeCodexFirst(ctx, w.Pane(), text); err != nil {
		return nil, err
	}
	n.execution().Input().Typed(w.Pane(), text)
	thread, how, err := n.waitFirstThread(ctx, w, text, sent)
	if err != nil {
		return nil, err
	}
	if thread == "" {
		n.codexWaitNote(w, how)
		return nil, nil
	}
	if !n.attachCodexWait(ctx, w, thread, how) {
		thread = n.panes.View().Attached(w.ID()) // another look attached it, or the candidate belongs to a different pane
		if thread == "" {
			return nil, nil
		}
	}
	return n.codexWaitSession(w, thread), nil
}

// codexWaitSession is the session of the thread w became, as listed, else as its pane runs it.
func (n *Node) codexWaitSession(w *panes.Wait, thread string) *proto.Session {
	a, ok := n.agent(thread)
	if !ok {
		a = host.Agent{Agent: "codex", PaneID: w.Pane(), Cwd: w.Cwd(), AgentStatus: proto.StatusWorking}
	}
	s := n.sessionFor(thread, a)
	s.Agent = "codex"
	return s
}

// waitFirstThread waits for the thread a first message typed at sent began: rule 1 or 2, else rule 3. "" with the
// reason when rule 3 found more than one; an error when none came in codexFirstWait (the message went in: it may
// still make its thread, so it is not to be sent again).
func (n *Node) waitFirstThread(ctx context.Context, w *panes.Wait, text string, sent time.Time) (string, string, error) {
	deadline := time.Now().Add(codexFirstWait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return "", "", uncertain(ctx.Err())
		case <-time.After(codexStartPoll):
		}
		if n.panes.View().WaitByID(w.ID()) != w { // attached meanwhile (the look found it first)
			if t := n.panes.View().Attached(w.ID()); t != "" {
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
						return refusal(screen.InputDraft, codexask.DraftMessage(s.Draft), map[string]any{"draft": s.Draft})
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
func (n *Node) sendFirstCodexCall(ctx context.Context, w *panes.Wait, params json.RawMessage, text string, images []proto.Image) (any, error) {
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
		unlock, err := n.inputTurn(ctx, w.ID())
		if err != nil {
			return err
		}
		defer unlock()
		if n.panes.View().WaitByID(w.ID()) != w {
			thread := n.panes.View().Attached(w.ID())
			if thread == "" {
				return n.stoppedRefusal(w.ID()) // Codex left its tab before a first message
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
		if sessionexec.IsExitCommand(text) && len(images) == 0 { // "/exit": Codex quits as any agent's would, nothing typed (control.go)
			return n.exitAgent(ctx, w.ID())
		}
		s, err = n.sendFirstCodex(ctx, w, text, images)
		return err
	})
	if err != nil {
		return nil, err
	}
	out := map[string]any{"ok": true}
	if s != nil && s.SessionID != w.ID() {
		out["session"] = s
		if opts.ClientMsgID != "" && n.echoes.Expect(transcriptindex.EchoRecord{SessionID: s.SessionID, ClientMsgID: opts.ClientMsgID, Text: text, Source: meta.Source, SentAt: sent}) {
			if cur, ok := n.echoes.Record(s.SessionID, opts.ClientMsgID); ok {
				n.notifyEcho(cur)
			}
		}
	}
	return out, nil
}
