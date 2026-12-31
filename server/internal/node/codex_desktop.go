package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexlivetools"
	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

const (
	codexDesktopUnavailableKey  = "codex-desktop.control_unavailable"
	codexDesktopQueuePausedKey  = "codex-desktop.queue_paused_after_interrupt"
	codexDesktopRecoverableKey  = "codex-desktop.recoverable_resume_or_continue"
	codexDesktopContinueOnlyKey = "codex-desktop.recoverable_continue_only"
)

// A desktop follower can only start a turn. Starting over a live turn can
// deliver twice, so wait for the App's own turn record after its interrupt.
func (n *Node) sendCodexDesktopFollowup(ctx context.Context, id string, src codexSource, text string, images []proto.Image, steer bool) error {
	if steer && !n.steerBlocked(id) {
		if working, _ := n.codexDesktopTurnState(ctx, src); working {
			err := interruptForSteer(ctx, func(ctx context.Context) (bool, error) {
				return false, n.cdxDriver().InterruptCodexDesktop(ctx, toCdxSource(src))
			}, func(ctx context.Context) bool {
				busy, mark := n.codexDesktopTurnState(ctx, src)
				return !busy && mark != ""
			})
			if err != nil {
				return err
			}
		}
	}
	return n.sendCodexDesktop(ctx, src, text, images)
}

// sendCodexDesktop runs a turn in a thread the Codex App has loaded.
func (n *Node) sendCodexDesktop(ctx context.Context, src codexSource, text string, images []proto.Image) error {
	// Refuse before saving attachments or holding a message behind a running turn on an unavailable App.
	if !codexdesktop.CodexDesktopAvailable(src.home) {
		return codexdesktop.CodexDesktopUnavailable(ctx)
	}
	paths, err := n.saveImages(images)
	if err != nil {
		return refusal("bad_image", err.Error(), nil)
	}
	text = n.attachOriginalImageNotes(text, images)
	msg := codexdesktop.NewMessage(runtimeextras.OnceIDFrom(ctx), text, paths, cmp.Or(sessionexec.SendTrace(ctx), newUUID()), "")
	// Serialize both native-queue and legacy-bus delivery per thread (codex_desktop_queue.go), and while the App runs a
	// turn on the legacy bus hold the message until the turn ends so it is never steered into the running turn.
	return n.cdxDriver().SendOrHoldCodexDesktop(ctx, toCdxSource(src), msg)
}

// The Codex App's threads are listed like its sidebar: grouped by its projects, newest first, and those of the last
// few days with a state like herdr's — working while a turn runs; after it, done ("Unread") while the App's sidebar
// still marks the thread unread, idle once it was looked at in the App (or, as for any agent, in Persona).
// A process holding the rollout open only ever said "unknown", which the phone folds away with the quiet ones.
const codexDesktopRecent = 72 * time.Hour

// codexAppState joins the App's legacy sidebar state with its native project catalog and thread assignments.
// Projects and memberships migrate independently, so both sources remain readable until that migration finishes.
type codexAppState struct {
	unread      map[string]bool
	projectless map[string]bool
	assigned    map[string]string // thread → project id
	projects    map[string]appdb.CodexAppProject
	sidebar     []string // the threads of both lists that are valid ids, sorted: what codexAppThreads looks up

	order []string // the App's projects in its sidebar's order (project-order)

	folderOnce  sync.Once
	folderIndex codexdesktop.FolderIndex // folder → name/place projection, built once
}

type codexAppStateCache struct {
	stamp    string
	revision uint64
	state    *codexAppState
}

var codexAppStates sync.Map // home → codexAppStateCache

func loadCodexAppState(home string) *codexAppState {
	snapshot, snapshotErr := codexDesktopProjectSnapshot(home)
	if v, ok := codexAppStates.Load(home); ok {
		c := v.(codexAppStateCache)
		if snapshotErr != nil || c.stamp == snapshot.Stamp() && c.revision == snapshot.Revision() {
			return c.state
		}
	}
	if snapshot.Projects() == nil {
		return nil
	}
	built := codexdesktop.BuildAppState(snapshot, appdb.SidebarMax)
	s := &codexAppState{
		unread:      built.Unread(),
		projectless: built.Projectless(),
		assigned:    built.Assigned(),
		projects:    snapshot.Projects(),
		order:       snapshot.Order(),
		sidebar:     built.Sidebar(),
	}
	codexAppStates.Store(home, codexAppStateCache{stamp: snapshot.Stamp(), revision: snapshot.Revision(), state: s})
	return s
}

// project: the App project a thread is listed under — the one it was put in, else the one whose root holds its cwd.
func (a *codexAppState) project(thread, cwd string) (id, name string) {
	if a == nil {
		return "", ""
	}
	return codexdesktop.MatchProject(a.assigned, a.projects, thread, cwd)
}

// folderName: the App's name for the project whose folder is root (a real path, as codexProjectRoot gives a
// repository's root); "" when no project of the App has that folder. The pure projection lives in codexdesktop.
func (a *codexAppState) folderName(root string) string {
	if a == nil || root == "" {
		return ""
	}
	a.folders()
	return a.folderIndex.Name(root)
}

// folderPlace: where the App's sidebar lists the project whose folder is root (as for folderName), from 1 down its
// project-order; 0 when no project with that folder is in the order.
func (a *codexAppState) folderPlace(root string) int {
	if a == nil || root == "" {
		return 0
	}
	a.folders()
	return a.folderIndex.Place(root)
}

// folders reads the projects' folders once: real paths, as codexProjectRoot gives a repository's root.
func (a *codexAppState) folders() {
	a.folderOnce.Do(func() {
		a.folderIndex = codexdesktop.NewFolderIndex(a.order, a.projects)
	})
}

// inNoProject: the App keeps chat thread in no project (its sidebar's chats outside every project).
func (a *codexAppState) inNoProject(thread string) bool { return a != nil && a.projectless[thread] }

// listed: the thread is one of the App's sidebar chats (put in a project, or a chat without one). Other tools that
// run the App's own codex binary write "Codex Desktop" rollouts too; the App does not list those.
func (a *codexAppState) listed(thread string) bool {
	return a != nil && (a.assigned[thread] != "" || a.projectless[thread])
}

// placeCodexDesktopIn places a Codex App thread, with the App's state looked up once per home in a list pass (listRound).
func (n *Node) placeCodexDesktopIn(s *proto.Session, src codexSource, group string, subagent bool, pass *codexRound) {
	app := pass.appState(src.home)
	s.SpaceKind = "codex_app"
	if pid, name := app.project(group, s.Cwd); pid != "" && name != "" && (app == nil || !app.projectless[group]) {
		s.SpaceID, s.SpaceName = "codex-app:"+pid, name
	} else {
		s.SpaceID, s.SpaceName = "codex-app:chats", "Codex 对话"
	}
	if src.path == "" || s.UpdatedAt.IsZero() || time.Since(s.UpdatedAt) >= codexDesktopRecent {
		return
	}
	s.Status = n.codexDesktopTurn(src.path)
	unread := app != nil && app.unread[src.thread]
	placement := codexdesktop.ResolvePlacement(s.Status, subagent, app != nil, unread,
		n.codexSourceArchived(s.SessionID, src, pass), s.Capabilities != nil && s.Capabilities.Send)
	s.Status = placement.Status()
	if placement.EnableInterrupt() {
		// Stopped from the phone as with the App's stop button (interruptCodexDesktop); a subagent stops with its chat.
		s.Capabilities.Interrupt = true
	}
}

type codexTurnMark struct {
	size        int64
	status      string
	interrupted bool
	offset      int64
	mtime       time.Time
}

const codexDesktopTurnLineMax = 1 << 20

// codexDesktopTurnZstMax caps total decompressed bytes Scanned from a .jsonl.zst rollout.
const codexDesktopTurnZstMax = 64 << 20

// codexDesktopTurn follows turn boundaries across the rollout. Cold uncompressed reads scan backward from EOF
// until the latest task boundary; subsequent reads scan only appended complete lines from the saved offset.
func (n *Node) codexDesktopTurn(path string) string {
	s, _, _ := n.codexDesktopTurnInfo(path)
	return s
}

// codexDesktopTurnInfo follows turn boundaries across the rollout and reports whether the latest
// completed turn ended as interrupted (`turn_aborted`), and the size of the rollout it read: -1 when it could not. The
// cache is shared with the listing, so a caller that needs both takes them from one look.
func (n *Node) codexDesktopTurnInfo(path string) (status string, interrupted bool, read int64) {
	var c codexTurnMark
	v, ok := codexTurnMarks.Load(path)
	if ok {
		c = v.(codexTurnMark)
	}
	var off, size int64
	var mtime time.Time
	var store bool
	status, interrupted, off, size, mtime, store = codexdesktop.ScanRolloutTurn(
		path, ok, c.size, c.mtime, c.status, c.interrupted, c.offset,
		proto.StatusWorking, proto.StatusDone, proto.StatusUnknown,
		codexDesktopTurnLineMax, codexDesktopTurnZstMax, codexlivetools.BackwardLines, codexRolloutReader,
	)
	if store {
		codexTurnMarks.Store(path, codexTurnMark{size: size, status: status, interrupted: interrupted, offset: off, mtime: mtime})
	} else if size = -1; ok {
		size = c.size
	}
	return status, interrupted, size
}

type codexTurnCache struct {
	mu  sync.Mutex
	lru *lru[string, codexTurnMark]
}

func (c *codexTurnCache) Load(path string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lru == nil {
		return nil, false
	}
	v, ok := c.lru.get(path)
	if !ok {
		return nil, false
	}
	return v, true
}

func (c *codexTurnCache) Store(path string, mark codexTurnMark) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lru == nil {
		c.lru = newLRU[string, codexTurnMark](1024)
	}
	c.lru.put(path, mark)
}

func (c *codexTurnCache) Delete(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lru != nil {
		c.lru.delete(path)
	}
}

var codexTurnMarks codexTurnCache

func readCodexOriginIn(path string, pass *codexRound) codexdesktop.Origin {
	return codexdesktop.ReadOrigin(path, pass.rolloutFacts().files().stat)
}

// codexThreadOriginIn is where src's thread came from: its rollout's first line, or, once the App moved the rollout into
// its database and deleted it, the database row (appdb.Thread.origin, #8191). Without either it says nothing.
func codexThreadOriginIn(src codexSource, pass *codexRound) codexdesktop.Origin {
	if t, ok := codexAppThreadOfIn(src, pass.rolloutFacts()); ok {
		return codexdesktop.AppRowOrigin(t)
	}
	return readCodexOriginIn(src.path, pass)
}

// codexAppOriginIn reports whether src is a user-facing Codex App thread (not exec, subagent, or guardian review).
func codexAppOriginIn(src codexSource, pass *codexRound) bool {
	return codexThreadOriginIn(src, pass).OfApp()
}

// desktopOriginThread: use the usual desktop safeguards for a desktop origin or an ambiguous stamp
// corroborated by the same home's sidebar.
func desktopOriginThread(o codexdesktop.Origin, src codexSource, pass *codexRound) bool {
	return o.Desktop() || o.SharedStamp() && pass.appState(src.home).listed(src.thread)
}

// codexAppRunningNow reports whether the Codex desktop App is currently running for home (either via its live IPC bus
// or as a desktop App / bundled stdio app-server process), and whether process inspection completed cleanly.
func (n *Node) codexAppRunningNow(home string) (running, complete bool) {
	if home != "" && codexdesktop.CodexDesktopAvailable(home) {
		return true, true
	}
	return n.codexDesktopProcessRunning(home)
}

func (n *Node) codexDesktopProcessRunning(home string) (running, complete bool) {
	if n.codices == nil {
		return false, true
	}
	n.codices.mu.Lock()
	scan, checked := n.codices.scan, n.codices.checked
	n.codices.mu.Unlock()
	var procs []codexProcess
	listed := true
	switch {
	case checked != nil:
		procs, listed = checked()
	case scan != nil:
		procs = scan()
	default:
		return false, true
	}
	target := canonicalCodexHome(home, n.home)
	for _, p := range procs {
		if !p.desktop {
			continue
		}
		pHome := canonicalCodexHome(firstNonEmpty(p.home, n.codexHome()), n.home)
		if target == "" || pHome == "" || pHome == target {
			return true, listed
		}
	}
	return false, listed
}

// codexTurnRunning reports whether src's rollout currently shows an unfinished turn.
func (n *Node) codexTurnRunning(src codexSource, m quickMeta) bool {
	if m.turnOpen && !m.turnClosed {
		return true
	}
	if src.path == "" {
		return false
	}
	st, err := os.Stat(src.path)
	if err != nil || time.Since(st.ModTime()) >= codexDesktopRecent {
		return false
	}
	return n.codexDesktopTurn(src.path) == proto.StatusWorking
}

// codexDesktopChat identifies an App chat independently of whether the App still exposes its control bus.
// An unavailable bus must not turn an App chat into a CLI session or invite a second writer.
func codexDesktopChat(src codexSource) bool { return codexDesktopChatIn(src, nil) }

// codexDesktopChatIn is codexDesktopChat with sidebar state read once per home in a list pass (listRound).
func codexDesktopChatIn(src codexSource, pass *codexRound) bool {
	if src.path == "" { // its rollout is gone: one the App's sidebar lists and its database has (codex_appdb.go), not a subagent
		t, ok := codexAppThreadOfIn(src, pass.rolloutFacts())
		return codexdesktop.NewChatFacts(true, ok, ok && codexdesktop.AppRowOrigin(t).Sub(), false, false, false,
			false, false, false, false, false, false, false, false, false, "", "").Eligible()
	}
	o := readCodexOriginIn(src.path, pass)
	db, dbOK := pass.rolloutFacts().appThreads(src.home)[src.thread]
	facts := codexdesktop.NewChatFacts(
		false, false, false,
		o.Exec(), o.Sub(), o.Parent() != "",
		o.Persona(), o.UserChat(), o.Desktop(), o.SharedStamp(), o.Source() == "vscode", pass.appState(src.home).listed(src.thread),
		dbOK, dbOK && codexdesktop.AppRowOrigin(db).Sub(), dbOK && codexdesktop.AppRowOrigin(db).Exec(), db.Source, db.Originator,
	)
	return facts.Eligible()
}

// cdxDriver is the driver of the Codex App's chats, made on first use and owned by the Node. Making it takes no lock, so a
// caller may hold n.mu.
func (n *Node) cdxDriver() *codexdesktop.Driver {
	n.cdxOnce.Do(func() { n.cdx = codexdesktop.NewDriver(appChats{n}, n.logf) })
	return n.cdx
}

// The driver runs the App's CLI and reads this computer's processes the way the node does.
func init() {
	codexdesktop.CodexRolloutReader = codexRolloutReader
	codexdesktop.StartCodexStdio = func(ctx context.Context, cli, home, dir string) (*codexdesktop.CodexStdio, error) {
		s, err := startCodexStdio(ctx, cli, home, dir)
		if err != nil {
			return nil, err
		}
		return codexdesktop.NewCodexStdio(func(ctx context.Context, method string, params, out any) error {
			err := s.call(ctx, method, params, out)
			var rejected *codexAppServerError
			if errors.As(err, &rejected) {
				return codexdesktop.NewRPCError(rejected.Code, rejected.Message)
			}
			return err
		}, s.close), nil
	}
	codexdesktop.BundledCodexCLIs = func() []string { return bundledCodexCLIs() }
	codexdesktop.ScanCodexProcesses = func() (out []codexdesktop.Process) {
		for _, p := range scanCodexProcesses() {
			out = append(out, codexdesktop.NewProcess(p.pid, p.home, p.desktop, p.endpoint))
		}
		return out
	}
	codexdesktop.ProcessExecPath = processExecPath
	codexdesktop.PrepareDesktopChild = prepareDesktopChild
	codexdesktop.KillGroupOnCancel = killGroupOnCancel
	codexdesktop.AgentExecutableOnDisk = agentExecutableOnDisk
	codexdesktop.DesktopSeedEnv = desktopSeedEnv
}

func toCdxSource(s codexSource) codexdesktop.Source {
	return codexdesktop.NewSource(s.home, s.thread, s.path)
}

func toNodeSource(s codexdesktop.Source) codexSource {
	return codexSource{home: s.Home(), thread: s.Thread(), path: s.Path()}
}

// appChats is the node's record of the App's chats, as the driver reads and notes it.
type appChats struct{ n *Node }

func (a appChats) TurnState(ctx context.Context, src codexdesktop.Source) (bool, string) {
	return a.n.codexDesktopTurnState(ctx, toNodeSource(src))
}

func (a appChats) QueuePaused(ctx context.Context, src codexdesktop.Source) bool {
	return a.n.codexDesktopQueuePaused(ctx, toNodeSource(src))
}

func (a appChats) Queued(src codexdesktop.Source, clientID string) {
	a.n.noteCodexQueued(a.n.codexSessionIDFor(src.Home(), src.Thread()), src.Home(), src.Thread(), clientID, codexqueue.SourceSQLite)
}

// Undelivered replaces the receipt the sender was given: an accepted send's own result never changes.
func (a appChats) Undelivered(src codexdesktop.Source, clientID string, err, answer error) {
	id := a.n.codexPublicID(src.Home(), src.Thread())
	a.n.logf("codex app %s: held message %s delivery failed: %v", id, clientID, err)
	if clientID == "" {
		return
	}
	a.n.execution().Deliveries().Replace(clientID, answer)
	if _, ok := a.n.echoes.Record(id, clientID); ok && !maybeDelivered(err) {
		a.n.echoes.Forget(id, clientID)
	}
}

func (a appChats) Changed() { a.n.notifyCodex() }

// answerCodexDesktop answers a question of a chat of the App. A desktop transport receipt can mean only that the App
// queued the input: the reply to this exact question appearing in its own transcript confirms delivery.
func (n *Node) answerCodexDesktop(ctx context.Context, session string, card *codexCard, r proto.Resolution, canWait, allowNative bool) error {
	msg, err := codexReplyText(card, r)
	if err != nil {
		return err
	}
	src := *card.desktop
	row, known := n.lastCodexRow(session)
	if !known || !n.nativeQuestionVisible(row, n.ownPersonaOf) || row.IsSubagent || row.ParentThreadID != "" || row.Capabilities == nil || !row.Capabilities.AnswerQuestions {
		return refusal("codex_read_only", "This session cannot answer native questions.", nil)
	}
	c, owner, ownerErr := n.codexOwner(session)
	if c != nil && owner.parent != "" {
		return refusal("codex_read_only", "This question has no unambiguous writable owner.", nil)
	}
	wait := func(message, reason string, otherwise error) error {
		if canWait {
			return codexask.AnswerWaiting(message, reason)
		}
		return otherwise
	}
	if n.desktopQuestionUnavailable(session) {
		return wait("The question source is temporarily unavailable.", "transcript_unavailable",
			refusal("codex_read_only", "This question has no unambiguous writable owner.", nil))
	}
	if n.codexBlocked(session) || ownerErr != nil && !errors.Is(ownerErr, errCodexNoOwner) {
		return wait("The question has no unambiguous writable owner right now.", "protocol_unavailable",
			refusal("codex_read_only", "This question has no unambiguous writable owner.", nil))
	}
	if c == nil && (!codexDesktopChat(src) || !codexdesktop.CodexDesktopAvailable(src.home)) {
		return wait("The Codex App is unavailable.", "protocol_unavailable", codexdesktop.CodexDesktopUnavailable(ctx))
	}
	path := src.path
	if path == "" {
		path = n.codexAppHistoryFile(src)
	}
	tail := n.cx.tail(session, path)
	if tail == nil {
		return codexask.AnswerWaiting("The conversation record is unavailable.", "transcript_unavailable")
	}

	// The session typing lock serializes receipt watchers. The desktop send lock
	// is needed only through submission, so other sends can proceed while we wait.
	tail.mu.Lock()
	readable := tail.read()
	open := hasCodexQuestion(tail.asks.Open(), card)
	tail.asks.ExpectReply(msg)
	tail.mu.Unlock()
	defer func() {
		tail.mu.Lock()
		tail.asks.ExpectReply("")
		tail.mu.Unlock()
	}()
	if !readable {
		return codexask.AnswerWaiting("The conversation record is unavailable.", "transcript_unavailable")
	}
	if !open {
		return refusal(screen.PromptChanged, "Codex is no longer waiting for this answer.", nil)
	}

	// All transport retries of this occurrence carry the same client message ID.
	ctx = sessionexec.WithSendTrace(ctx, fmt.Sprintf("%s-%d", card.ix.ID, card.ix.CreatedAt.UnixNano()))
	err = n.cdxDriver().InOrder(ctx, toCdxSource(src), func(chat codexdesktop.Order) error {
		return n.submitDesktopAnswer(ctx, session, card, msg, chat, canWait, allowNative)
	})
	if err != nil && !maybeDelivered(err) {
		return err
	}

	// This stays bounded even for older managers that give the node no deadline.
	confirm, cancel := context.WithTimeout(ctx, codexConfirm)
	defer cancel()
	tick := time.NewTicker(codexPoll)
	defer tick.Stop()
	for {
		// Chats migrated out of the rollout are observed through the projected history.
		if src.path == "" {
			_ = n.refreshCodexAppHistory(session)
		}
		tail.mu.Lock()
		read := tail.read()
		seen := tail.asks.ReplySeen()
		stillOpen := hasCodexQuestion(tail.asks.Open(), card)
		tail.mu.Unlock()
		if read && seen {
			return nil
		}
		if read && !stillOpen {
			return refusal(proto.CodexAnswerGone, "This question closed without the selected answer.", nil)
		}
		select {
		case <-confirm.Done():
			return uncertain(errors.New("Codex did not confirm the selected answer in this conversation."))
		case <-tick.C:
		}
	}
}

// submitDesktopAnswer sends the answer while the chat's sends are held (codexdesktop.Order).
func (n *Node) submitDesktopAnswer(ctx context.Context, session string, card *codexCard, msg string, chat codexdesktop.Order, canWait, allowNative bool) error {
	// A follower start on a running turn may deliver twice. Only steer a pinned
	// live owner. Otherwise the manager retains the first answer until idle.
	var owner *codexRemote
	var turn string
	if allowNative {
		if c, t, err := n.codexOwner(session); err == nil && c.wire != nil && t.parent == "" {
			owner = c
			turn, _ = c.sendNowTurn(ctx, t)
		}
	}
	if chat.Waiting() || chat.JustStarted() || chat.Working() && turn == "" {
		if !canWait {
			return refusal("codex_busy", "Codex is still working. Wait for this turn to finish, then answer again.", nil)
		}
		if chat.Waiting() {
			return codexask.AnswerWaiting("Another delivery is using this Agent.", "delivery_busy")
		}
		return codexask.AnswerWaiting("Waiting for the current Codex turn.", "working")
	}
	// Re-read after acquiring the send lock and before writing. The owner might
	// have answered locally, or just some questions in a multi-question card.
	cards := n.codexCardsNow(ctx, session)
	i := slices.IndexFunc(cards, func(c codexCard) bool {
		return c.ix.ID == card.ix.ID && c.ix.CreatedAt.Equal(card.ix.CreatedAt)
	})
	if i < 0 {
		return refusal(screen.PromptChanged, "Codex is no longer waiting for this answer.", nil)
	}
	if cards[i].ix.QuestionSourceUnavailable || n.codexBlocked(session) {
		return codexask.AnswerWaiting("The writer changed.", "protocol_unavailable")
	}
	c, t, err := n.codexOwner(session)
	if err != nil && !errors.Is(err, errCodexNoOwner) || c != nil && t.parent != "" || turn != "" && c != owner {
		return codexask.AnswerWaiting("The writer changed.", "protocol_unavailable")
	}
	params := map[string]any{"threadId": card.desktop.thread, "clientUserMessageId": sessionexec.SendTrace(ctx),
		"input": []map[string]any{{"type": "text", "text": msg, "text_elements": []any{}}}}
	method := "turn/steer"
	switch {
	case turn != "":
		params["expectedTurnId"] = turn
	case c != nil && allowNative:
		if c != owner {
			return codexask.AnswerWaiting("The writer changed.", "protocol_unavailable")
		}
		if t.status != proto.StatusIdle && t.status != proto.StatusDone {
			return codexask.AnswerWaiting("Waiting for the current Codex turn.", "working")
		}
		// Start on this same, verified idle owner. General chat sending may
		// switch to a follower or enqueue if the owner changes.
		method = "turn/start"
	case !codexDesktopChat(*card.desktop) || !codexdesktop.CodexDesktopAvailable(card.desktop.home):
		return codexask.AnswerWaiting("No desktop writer is available.", "protocol_unavailable")
	default:
		return chat.Start(ctx, msg)
	}
	if err := owner.wire.Call(ctx, method, params, nil); err != nil {
		var rejected *nodekit.CodexError
		if errors.As(err, &rejected) && (rejected.Code == -32601 || rejected.Code == -32602) {
			return codexask.AnswerWaiting("The active Codex turn declined the request.", "protocol_unavailable")
		}
		return uncertain(err)
	}
	return nil
}
