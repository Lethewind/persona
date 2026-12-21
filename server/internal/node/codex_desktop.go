package node

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The Codex desktop App keeps a local message bus — <CODEX_HOME>/ipc/ipc.sock, on Windows the named pipe
// \\.\pipe\codex-ipc (codex_desktop_unix.go, codex_desktop_windows.go): its windows ask each other to run a turn in a
// thread one of them owns. Persona joins that bus as one more client, so a message from the phone runs in the App
// window that owns the thread — it shows in the App, and no second writer opens the rollout.
//
// Frames are a 4-byte little-endian length and a JSON object. Every request carries the version the App expects for
// its method; without it no client claims the request and the bus answers "no-client-found".

const (
	codexDesktopUnavailableKey  = "codex-desktop.control_unavailable"
	codexDesktopQueuePausedKey  = "codex-desktop.queue_paused_after_interrupt"
	codexDesktopRecoverableKey  = "codex-desktop.recoverable_resume_or_continue"
	codexDesktopContinueOnlyKey = "codex-desktop.recoverable_continue_only"
)

var errCodexDesktopQueuePaused = errors.New("codex desktop queue paused after interrupt")

// This refusal is safe to retry: no turn or settings request reached the App. Keep transport diagnostics out of
// the user-facing message, including the stale socket's path after an App update removes the bus.
func codexDesktopUnavailable(ctx context.Context) error {
	return refusal("codex_read_only", i18n.T(i18n.From(ctx), codexDesktopUnavailableKey), nil)
}

func codexDesktopQueuePausedError(ctx context.Context) error {
	return refusal("codex_read_only", i18n.T(i18n.From(ctx), codexDesktopQueuePausedKey), nil)
}

// codexDesktopLoadWait: how long a thread the App has not loaded (one a thread just created, one not opened since the
// App started) is given to load after the App is asked to open it.
var codexDesktopLoadWait = 30 * time.Second

var codexDesktopVersions = map[string]int{
	"thread-owner-discovery":                 1,
	"thread-follower-start-turn":             2,
	"thread-follower-interrupt-turn":         4,
	"thread-follower-update-thread-settings": 2, // codex_desktop_effort.go
	"thread-follower-read-model-settings":    1,
}

var errCodexDesktopNotLoaded = errors.New("Codex App 没能打开这个对话：在电脑的 Codex App 里打开它一次再发")

type codexDesktopFrame struct {
	Type            string          `json:"type"`
	RequestID       string          `json:"requestId,omitempty"`
	Method          string          `json:"method,omitempty"`
	ResultType      string          `json:"resultType,omitempty"`
	Error           string          `json:"error,omitempty"`
	HandledByClient string          `json:"handledByClientId,omitempty"`
	Result          json.RawMessage `json:"result,omitempty"`
	Params          any             `json:"params,omitempty"`
	Version         int             `json:"version,omitempty"`
	TargetClientID  string          `json:"targetClientId,omitempty"`
	Response        any             `json:"response,omitempty"`
}

type codexDesktop struct{ conn net.Conn }

func dialCodexDesktop(ctx context.Context, home string) (*codexDesktop, error) {
	conn, err := dialCodexDesktopBus(ctx, home)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	c := &codexDesktop{conn: conn}
	if _, err := c.request("initialize", map[string]any{"clientType": "persona"}, ""); err != nil {
		conn.Close()
		return nil, err
	}
	return c, nil
}

func (c *codexDesktop) close() { c.conn.Close() }

func (c *codexDesktop) write(f codexDesktopFrame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	_, err = c.conn.Write(codexdesktop.EncodeFrame(b))
	return err
}

func (c *codexDesktop) read() (codexDesktopFrame, error) {
	var f codexDesktopFrame
	payload, err := codexdesktop.ReadFramePayload(c.conn)
	if err != nil {
		return f, err
	}
	return f, json.Unmarshal(payload, &f)
}

// request sends one request and waits for its response; broadcasts are skipped, and the bus asking whether Persona
// handles someone else's request is told no at once (it would otherwise wait out its timeout for every request).
func (c *codexDesktop) request(method string, params any, target string) (codexDesktopFrame, error) {
	id := newUUID()
	if err := c.write(codexDesktopFrame{Type: "request", RequestID: id, Method: method, Params: params, Version: codexDesktopVersions[method], TargetClientID: target}); err != nil {
		return codexDesktopFrame{}, err
	}
	for {
		f, err := c.read()
		if err != nil {
			return f, err
		}
		switch f.Type {
		case "client-discovery-request":
			if err := c.write(codexDesktopFrame{Type: "client-discovery-response", RequestID: f.RequestID, Response: map[string]any{"canHandle": false}}); err != nil {
				return f, err
			}
		case "response":
			if f.RequestID != id {
				continue
			}
			if f.ResultType != "success" {
				return f, fmt.Errorf("codex app ipc %s: %s", method, f.Error)
			}
			return f, nil
		}
	}
}

// A desktop follower can only start a turn. Starting over a live turn can
// deliver twice, so wait for the App's own turn record after its interrupt.
func (n *Node) sendCodexDesktopFollowup(ctx context.Context, id string, src codexSource, text string, images []proto.Image, steer bool) error {
	if steer && !n.steerBlocked(id) {
		if working, _ := n.codexDesktopTurnState(ctx, src); working {
			err := interruptForSteer(ctx, func(ctx context.Context) (bool, error) {
				return false, n.interruptCodexDesktop(ctx, src)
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
	if !codexDesktopAvailable(src.home) {
		return codexDesktopUnavailable(ctx)
	}
	paths, err := n.saveImages(images)
	if err != nil {
		return refusal("bad_image", err.Error(), nil)
	}
	clientID, _ := ctx.Value(sendTraceKey{}).(string)
	if clientID == "" {
		clientID = newUUID()
		ctx = context.WithValue(ctx, sendTraceKey{}, clientID)
	}
	msg := codexDesktopMessage{text: text, paths: paths, clientID: clientID}
	// Serialize both native-queue and legacy-bus delivery per thread (codex_desktop_queue.go), and while the App runs a
	// turn on the legacy bus hold the message until the turn ends so it is never steered into the running turn.
	return n.sendOrHoldCodexDesktop(ctx, src, msg)
}

// startCodexDesktopTurn asks the window owning src's thread to run a turn with input, as the App's own composer does.
func (n *Node) startCodexDesktopTurn(ctx context.Context, src codexSource, input []map[string]any) error {
	return n.cdxDriver().StartCodexDesktopTurn(ctx, toCdxSource(src), cdxTurnInputsFromMaps(input))
}

// interruptCodexDesktop stops the turn running in a thread the Codex App owns, as the App's own stop button does
// (thread-follower-interrupt-turn, mode "user-stop": the turn and the subagents it started). A thread no App window has
// loaded runs no turn there, and it is not opened to be stopped.
func (n *Node) interruptCodexDesktop(ctx context.Context, src codexSource) error {
	return n.cdxDriver().InterruptCodexDesktop(ctx, toCdxSource(src))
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
	projects    map[string]codexAppProject
	sidebar     []string // the threads of both lists that are valid ids, sorted: what codexAppThreads looks up

	order []string // the App's projects in its sidebar's order (project-order)

	folderOnce  sync.Once
	folderIndex codexdesktop.FolderIndex // folder → name/place projection, built once
}

// codexAppProject is the Desktop App project shape; the authoritative reader and
// type live in agentexec/codex/appdb so the persistence core is node-free.
type codexAppProject = appdb.CodexAppProject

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
	built := codexdesktop.BuildAppState(snapshot, codexAppSidebarMax)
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

func pathWithin(dir, root string) bool { return codexdesktop.PathWithin(dir, root) }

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

// folderKey: Windows paths do not tell case apart (see pathWithin).
func folderKey(p string) string { return codexdesktop.FolderKey(p) }

// inNoProject: the App keeps chat thread in no project (its sidebar's chats outside every project).
func (a *codexAppState) inNoProject(thread string) bool { return a != nil && a.projectless[thread] }

// listed: the thread is one of the App's sidebar chats (put in a project, or a chat without one). Other tools that
// run the App's own codex binary write "Codex Desktop" rollouts too; the App does not list those.
func (a *codexAppState) listed(thread string) bool {
	return a != nil && (a.assigned[thread] != "" || a.projectless[thread])
}

// placeCodexDesktop puts an App thread in its sidebar project — a subagent in its parent's (`group`) — and, for recent
// ones, gives it its state. A subagent's finished turn is not something to read on its own: it is idle.
func (n *Node) placeCodexDesktop(s *proto.Session, src codexSource, group string, subagent bool) {
	n.placeCodexDesktopIn(s, src, group, subagent, nil)
}

// placeCodexDesktopIn is placeCodexDesktop with the App's state looked up once per home in a list pass (codexListPass).
func (n *Node) placeCodexDesktopIn(s *proto.Session, src codexSource, group string, subagent bool, pass *codexListPass) {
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

// slotCodexDesktop numbers each project's threads newest first (thread ids are time-ordered), as the App lists them.
func slotCodexDesktop(list []proto.Session) { codexdesktop.SlotSessions(list) }

type codexTurnMark struct {
	size        int64
	status      string
	interrupted bool
	offset      int64
	mtime       time.Time
}

const codexDesktopTurnLineMax = 1 << 20

// codexDesktopTurnZstMax caps total decompressed bytes scanned from a .jsonl.zst rollout (var so tests can shorten it).
var codexDesktopTurnZstMax int64 = 64 << 20

// codexDesktopTurn follows turn boundaries across the rollout. Cold uncompressed reads scan backward from EOF
// until the latest task boundary; subsequent reads scan only appended complete lines from the saved offset.
func (n *Node) codexDesktopTurn(path string) string {
	s, _ := n.codexDesktopTurnInfo(path)
	return s
}

// codexDesktopTurnInfo follows turn boundaries across the rollout and reports whether the latest
// completed turn ended as interrupted (`turn_aborted`).
func (n *Node) codexDesktopTurnInfo(path string) (string, bool) {
	var c codexTurnMark
	v, ok := codexTurnMarks.Load(path)
	if ok {
		c = v.(codexTurnMark)
	}
	status, interrupted, off, size, mtime, store := codexdesktop.ScanRolloutTurn(
		path, ok, c.size, c.mtime, c.status, c.interrupted, c.offset,
		proto.StatusWorking, proto.StatusDone, proto.StatusUnknown,
		codexDesktopTurnLineMax, codexDesktopTurnZstMax, eachLineBack, codexRolloutReader,
	)
	if store {
		codexTurnMarks.Store(path, codexTurnMark{size: size, status: status, interrupted: interrupted, offset: off, mtime: mtime})
	}
	return status, interrupted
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

// codexOrigin is where a rollout's thread came from, from its first line (session_meta): the Codex App writes
// originator "Codex Desktop" or "codex_work_desktop" (source "vscode" for its chats, "exec" for its background runs, a thread_spawn object for
// subagents), the Codex CLI "codex-tui" / "cli", `codex exec` and the SDKs over it "codex_exec" / "codex_sdk_*" with
// source "exec" (their subagents keep the originator). Only the App's threads go through its IPC bus.
type codexOrigin struct {
	desktop  bool
	userChat bool // a desktop UI thread explicitly classified as user-created
	// persona: a chat Persona started in the App (originator codexAppClient, codexapp_new.go), which the App lists
	// without a record in its state; desktop too, so its subagents are the App's as well.
	persona bool
	cli     bool
	// exec: a one-shot run a program started (`codex exec`, an SDK, the App's background runs) or a subagent of one:
	// nobody's conversation, not listed in Agents (programRun).
	exec         bool
	sub          bool
	agentCreated bool // thread_source == "agent_created_thread" (#19545)
	// guardian: an approval review, a subagent of source {"subagent": {"other": "guardian"}} that Codex runs on a tool
	// call before the call runs. Its rollout holds only the review's request and assessment: not listed (#5486).
	guardian   bool
	originator string // session_meta.payload.originator
	source     string // string form of session_meta.payload.source ("" when an object)
	root       string // session_id identifies the shared root on newer Codex versions
	parent     string // the thread that spawned this subagent
	// started holds when the thread began, the session_meta line's time (Session.StartedAt), made once for every row
	// of the thread: a hierarchy is never written once set, so the rows share it. Nil when the line has no time.
	started *proto.SessionHierarchy
}

// interactive reports whether a rollout represents a user-facing interactive thread rather than an automated
// one-shot run (exec/SDK), subagent, guardian review, or unattributed non-interactive record.
func (o codexOrigin) interactive() bool {
	return codexdesktop.InteractiveClass(o.exec, o.sub, o.guardian, o.parent, o.cli, o.desktop, o.originator, o.source)
}

const codexOriginsMax = 32768

type codexOriginEntry struct {
	origin codexOrigin
	valid  bool // true once session_meta parsed; the first line never changes
	size   int64
	mtime  time.Time
}

var codexOrigins = struct {
	sync.Mutex
	m *lru[string, codexOriginEntry]
}{m: newLRU[string, codexOriginEntry](codexOriginsMax)}

// codexOriginOpen is how readCodexOrigin opens a rollout (tests wrap it to count opens).
var codexOriginOpen = os.Open

func readCodexOrigin(path string) codexOrigin {
	return readCodexOriginIn(path, nil)
}

func readCodexOriginIn(path string, pass *codexListPass) codexOrigin {
	return readCodexOriginHeader(path, pass, true)
}

func readCodexOriginHeader(path string, pass *codexListPass, useCache bool) codexOrigin {
	if path == "" {
		return codexOrigin{}
	}
	var entry codexOriginEntry
	var ok bool
	if useCache {
		codexOrigins.Lock()
		entry, ok = codexOrigins.m.get(path)
		codexOrigins.Unlock()
		if ok && entry.valid {
			return entry.origin
		}
	}
	var st os.FileInfo
	if ok {
		var err error
		st, err = pass.stat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				codexOrigins.Lock()
				if cur, exists := codexOrigins.m.peek(path); exists && !cur.valid {
					codexOrigins.m.delete(path)
				}
				codexOrigins.Unlock()
			}
			return codexOrigin{}
		}
		if st.Size() == entry.size && st.ModTime().Equal(entry.mtime) {
			return codexOrigin{}
		}
	}
	f, err := codexOriginOpen(path)
	if err != nil {
		return codexOrigin{}
	}
	defer f.Close()
	// Stat before reading so a write that lands after a partial/empty read cannot be negative-cached.
	if info, statErr := f.Stat(); statErr == nil {
		st = info
	}
	storeNegative := func() codexOrigin {
		if useCache && st != nil {
			codexOrigins.Lock()
			if cur, exists := codexOrigins.m.peek(path); !exists || !cur.valid {
				codexOrigins.m.put(path, codexOriginEntry{size: st.Size(), mtime: st.ModTime()})
			}
			codexOrigins.Unlock()
		}
		return codexOrigin{}
	}
	reader, closeReader, err := codexRolloutReader(f)
	if err != nil {
		return storeNegative()
	}
	defer closeReader()
	br := codexLineReaders.Get().(*bufio.Reader)
	br.Reset(io.LimitReader(reader, codexHeaderLineMax))
	line, readErr := br.ReadBytes('\n')
	br.Reset(nil)
	codexLineReaders.Put(br)
	if readErr != nil && len(line) == 0 {
		return storeNegative()
	}
	h, ok := codexdesktop.ParseOriginHeader(line, codexAppClient, codexSourceObject)
	if !ok {
		return storeNegative()
	}
	o := codexOrigin{
		desktop: h.Desktop(), persona: h.Persona(), cli: h.CLI(), exec: h.Exec(),
		sub: h.Sub(), userChat: h.UserChat(), agentCreated: h.AgentCreated(), guardian: h.Guardian(),
		originator: h.Originator(), source: h.Source(), parent: h.Parent(), root: h.Root(),
		started: h.Started(),
	}
	if useCache {
		codexOrigins.Lock()
		codexOrigins.m.put(path, codexOriginEntry{origin: o, valid: true})
		codexOrigins.Unlock()
	}
	return o
}

// codexSourceObject reads a thread's source when it is an object, a subagent's ({"subagent": …}): the thread that
// spawned it (thread_spawn's parent_thread_id), or an approval review ({"other": "guardian"}). A rollout's session_meta
// and the App's database row hold the same object.
func codexSourceObject(raw json.RawMessage) (parent string, guardian, sub bool) {
	return codexdesktop.ParseCodexSourceObject(raw)
}

// codexThreadOrigin is where src's thread came from: its rollout's first line, or, once the App moved the rollout into
// its database and deleted it, the database row (codexAppThread.origin, #8191). Without either it says nothing.
func codexThreadOrigin(src codexSource) codexOrigin {
	return codexThreadOriginIn(src, nil)
}

func codexThreadOriginIn(src codexSource, pass *codexListPass) codexOrigin {
	if t, ok := codexAppThreadOfIn(src, pass); ok {
		return t.origin()
	}
	return readCodexOriginIn(src.path, pass)
}

// codexAppOrigin reports whether src is a user-facing Codex App thread (not exec, subagent, or guardian review).
func codexAppOrigin(src codexSource) bool {
	return codexAppOriginIn(src, nil)
}

func (o codexOrigin) isAppOrigin() bool {
	return codexdesktop.AppOriginClass(o.desktop, o.exec, o.sub, o.guardian, o.parent)
}

func codexAppOriginIn(src codexSource, pass *codexListPass) bool {
	return codexThreadOriginIn(src, pass).isAppOrigin()
}

// A shared app-server can stamp the node's initialize name on an App-created chat (#10438).
func (o codexOrigin) sharedAppStamp() bool {
	return codexdesktop.SharedStampClass(o.originator, o.source, codexAssistantClient, o.sub)
}

// Use the usual desktop safeguards for a desktop origin or an ambiguous stamp
// corroborated by the same home's sidebar.
func (o codexOrigin) desktopThread(src codexSource, pass *codexListPass) bool {
	return o.desktop || o.sharedAppStamp() && pass.appState(src.home).listed(src.thread)
}

// codexAppRunningNow reports whether the Codex desktop App is currently running for home (either via its live IPC bus
// or as a desktop App / bundled stdio app-server process), and whether process inspection completed cleanly.
func (n *Node) codexAppRunningNow(home string) (running, complete bool) {
	if home != "" && codexDesktopAvailable(home) {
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

// codexDesktopChatIn is codexDesktopChat with sidebar state read once per home in a list pass (codexListPass).
func codexDesktopChatIn(src codexSource, pass *codexListPass) bool {
	if src.path == "" { // its rollout is gone: one the App's sidebar lists and its database has (codex_appdb.go), not a subagent
		t, ok := codexAppThreadOfIn(src, pass)
		return codexdesktop.NewChatFacts(true, ok, ok && t.origin().sub, false, false, false,
			false, false, false, false, false, false, false, false, false, "", "").Eligible()
	}
	o := readCodexOriginIn(src.path, pass)
	db, dbOK := pass.appThreads(src.home)[src.thread]
	facts := codexdesktop.NewChatFacts(
		false, false, false,
		o.exec, o.sub, o.parent != "",
		o.persona, o.userChat, o.desktop, o.sharedAppStamp(), o.source == "vscode", pass.appState(src.home).listed(src.thread),
		dbOK, dbOK && db.origin().sub, dbOK && db.origin().exec, db.Source, db.Originator,
	)
	return facts.Eligible()
}

// owner: the App window that owns the thread.
func (c *codexDesktop) owner(thread string) (codexDesktopFrame, error) {
	f, err := c.request("thread-owner-discovery", map[string]any{"hostId": "local", "conversationId": thread}, "")
	if err == nil && f.HandledByClient == "" {
		err = errCodexDesktopNotLoaded
	}
	return f, err
}

// codexdesktop host bridge: adapters that bind the codexdesktop Driver to the
// live Node collaborators and redirect the engine's node-bound leaf seams.

// cdxDriverStore keeps one engine Driver per live Node without touching
// node.go. Entries live for the process lifetime; Nodes are long-lived and
// white-box tests create only a bounded number.
var cdxDriverStore sync.Map // map[*Node]*codexdesktop.Driver

// cdxDriver returns the engine driver bound to this Node's collaborators.
func (n *Node) cdxDriver() *codexdesktop.Driver {
	if v, ok := cdxDriverStore.Load(n); ok {
		return v.(*codexdesktop.Driver)
	}
	h := &codexDesktopHost{n: n}
	d := codexdesktop.NewDriver(codexdesktop.NewDeps(
		h, &n.mu, n.home,
		&cdxQueueCache{n: n},
		&cdxWithdrawals{w: &n.codexWithdrawals},
		&cdxEchoLog{l: &n.echoes},
		&cdxCardStore{n: n},
		&cdxRegistry{r: n.codices},
		&cdxState{s: n.state},
	))
	actual, _ := cdxDriverStore.LoadOrStore(n, d)
	return actual.(*codexdesktop.Driver)
}

// installCdxSeams redirects the engine's node-bound leaf seams at the node
// implementations. Closures dereference the node package vars at call time so
// post-install test reassignment is observed.
func init() {
	codexdesktop.QuerySQLite = querySQLite
	codexdesktop.CodexSQLiteStamp = codexSQLiteStamp
	codexdesktop.CodexRolloutReader = codexRolloutReader
	codexdesktop.StartCodexStdio = func(ctx context.Context, cli, home, dir string) (*codexdesktop.CodexStdio, error) {
		s, err := startCodexStdio(ctx, cli, home, dir)
		if err != nil || s == nil {
			return nil, err
		}
		return codexdesktop.NewCodexStdio(func(ctx context.Context, method string, params, out any) error {
			return cdxRPCError(s.call(ctx, method, params, out))
		}, s.close), nil
	}
	codexdesktop.CodexAppCLI = func() (string, error) { return codexAppCLI() }
	codexdesktop.BundledCodexCLIs = func() []string { return bundledCodexCLIs() }
	codexdesktop.ReadCodexHomeModelEfforts = func(home string) (map[string]codexdesktop.CodexModelEfforts, bool) {
		raw, ok := readCodexHomeModelEfforts(home)
		if !ok {
			return nil, false
		}
		out := make(map[string]codexdesktop.CodexModelEfforts, len(raw))
		for model, e := range raw {
			out[model] = codexdesktop.NewCodexModelEfforts(e.levels, e.def, e.tiers)
		}
		return out, true
	}
	codexdesktop.CodexAppThreads = func(home string) map[string]codexdesktop.AppThread {
		return mapCdxAppThreads(codexAppThreads(home))
	}
	codexdesktop.CodexAppThreadOf = func(src codexdesktop.Source) (codexdesktop.AppThread, bool) {
		return mapCdxAppThread(codexAppThreadOf(toNodeSource(src)))
	}
	codexdesktop.CodexAppThreadOfIn = func(src codexdesktop.Source, pass *codexdesktop.CodexListPass) (codexdesktop.AppThread, bool) {
		return mapCdxAppThread(codexAppThreadOfIn(toNodeSource(src), cdxNodePass(pass)))
	}
	codexdesktop.CodexPaginatedThreadOf = func(src codexdesktop.Source) (codexdesktop.AppThread, bool) {
		return mapCdxAppThread(codexPaginatedThreadOf(toNodeSource(src)))
	}
	codexdesktop.CodexDesktopProjectSnapshot = codexDesktopProjectSnapshot
	codexdesktop.ScanCodexProcesses = func() []codexdesktop.Process {
		return mapCdxProcesses(scanCodexProcesses())
	}
	codexdesktop.ProcessExecPath = processExecPath
	codexdesktop.PrepareDesktopChild = prepareDesktopChild
	codexdesktop.KillGroupOnCancel = killGroupOnCancel
	codexdesktop.CodexStartProgram = codexStartProgram
	codexdesktop.AgentExecutableOnDisk = agentExecutableOnDisk
	codexdesktop.DesktopSeedEnv = desktopSeedEnv
	codexdesktop.WithoutGoneRollout = func(src codexdesktop.Source, pass *codexdesktop.CodexListPass) codexdesktop.Source {
		return toCdxSource(withoutGoneRollout(toNodeSource(src), cdxNodePass(pass)))
	}
	codexdesktop.InterruptForSteer = interruptForSteer

	// Test-overridable node platform/package vars, dereferenced at call time.
	codexdesktop.CodexDesktopQueueCLI = func(home string) string { return codexDesktopQueueCLI(home) }
	codexdesktop.OpenCodexThread = func(thread string) error { return openCodexThread(thread) }
	codexdesktop.CodexDesktopLoadWaitFor = func() time.Duration { return codexDesktopLoadWait }
	codexdesktop.OpenCodexQueueThread = func(ctx context.Context, cli string, src codexdesktop.Source) error {
		return openCodexQueueThread(ctx, cli, toNodeSource(src))
	}
	codexdesktop.CodexQueueDesktopWriter = func(ctx context.Context, app string, src codexdesktop.Source) bool {
		return codexQueueDesktopWriter(ctx, app, toNodeSource(src))
	}
	codexdesktop.CodexHistoryLastTurn = func(ctx context.Context, src codexdesktop.Source) (string, string, bool) {
		return codexHistoryLastTurn(ctx, toNodeSource(src))
	}
	codexdesktop.CodexNativeQueueQuery = func(ctx context.Context, db, q string, into any) error {
		return codexNativeQueueQuery(ctx, db, q, into)
	}
	codexdesktop.CodexOriginOpen = func(path string) (*os.File, error) { return codexOriginOpen(path) }
	codexdesktop.SessionRouteFrom = sessionRouteFrom
	codexdesktop.ChatEligible = func(src codexdesktop.Source) bool {
		return codexDesktopChat(toNodeSource(src))
	}
}

// ---- conversion helpers ----

func toCdxSource(s codexSource) codexdesktop.Source {
	return codexdesktop.NewSource(s.home, s.thread, s.path)
}

func toNodeSource(s codexdesktop.Source) codexSource {
	return codexSource{home: s.Home(), thread: s.Thread(), path: s.Path()}
}

func cdxQuickMeta(m quickMeta) codexdesktop.QuickMeta {
	return codexdesktop.NewQuickMeta(m.model, m.effort, m.modelAt, m.effortAt, m.turnOpen, m.turnClosed)
}

// cdxTurnInputsFromMaps adapts the node white-box map input shape (text /
// localImage elements) to the engine's typed TurnInput slice. The engine package
// stays free of map[string]any; the map reading lives at this node boundary.
func cdxTurnInputsFromMaps(in []map[string]any) []codexdesktop.TurnInput {
	out := make([]codexdesktop.TurnInput, 0, len(in))
	for _, item := range in {
		switch item["type"] {
		case "text":
			text, _ := item["text"].(string)
			out = append(out, codexdesktop.NewTextTurnInput(text))
		case "localImage":
			path, _ := item["path"].(string)
			out = append(out, codexdesktop.NewImageTurnInput(path))
		}
	}
	return out
}

func mapCdxAppThread(t codexAppThread, ok bool) (codexdesktop.AppThread, bool) {
	if !ok {
		return codexdesktop.AppThread{}, false
	}
	return codexdesktop.NewAppThread(t.ID, t.RolloutPath, t.Title, t.Cwd, t.Source, t.Originator,
		t.UpdatedAtMs, t.AttachedParent, t.ThreadSource, t.Paginated, t.Model, t.Effort), true
}

func mapCdxAppThreads(in map[string]codexAppThread) map[string]codexdesktop.AppThread {
	out := make(map[string]codexdesktop.AppThread, len(in))
	for id, t := range in {
		out[id], _ = mapCdxAppThread(t, true)
	}
	return out
}

func mapCdxProcesses(in []codexProcess) []codexdesktop.Process {
	out := make([]codexdesktop.Process, 0, len(in))
	for _, p := range in {
		out = append(out, codexdesktop.NewProcess(p.pid, p.home, p.desktop, p.endpoint))
	}
	return out
}

func toCdxCard(c *codexCard) codexdesktop.QuestionCard {
	var src codexdesktop.Source
	if c.desktop != nil {
		src = toCdxSource(*c.desktop)
	}
	var callID string
	var at time.Time
	var questions []codexdesktop.Question
	if c.ask != nil {
		callID = c.ask.CallID
		at = c.ask.At
		for _, q := range c.ask.Questions {
			questions = append(questions, codexdesktop.NewQuestion(q.Index, q.Question))
		}
	}
	return *codexdesktop.NewQuestionCard(src, c.ix.ID, c.ix.CreatedAt, c.ix.QuestionSourceUnavailable,
		callID, at, questions)
}

// ---- Host implementation ----

type codexDesktopHost struct{ n *Node }

func (h *codexDesktopHost) Logf(format string, args ...any) { h.n.logf(format, args...) }
func (h *codexDesktopHost) NotifyCodex()                    { h.n.notifyCodex() }
func (h *codexDesktopHost) NotifySessionsSoon()             { _ = h.n.notifySessionsSoon() }

func (h *codexDesktopHost) NotifyEcho(sessionID, clientID string, rec codexdesktop.EchoRecord) {
	// Re-fetch the full node record so the hub notification keeps the text and
	// identity the narrow engine DTO does not carry.
	if r, ok := h.n.echoes.record(sessionID, clientID); ok {
		h.n.notifyEcho(r)
		return
	}
	h.n.notifyEcho(echoRecord{
		SessionID:   sessionID,
		ClientMsgID: clientID,
		Line:        rec.Line(),
		Withdrawn:   rec.Withdrawn(),
	})
}

func (h *codexDesktopHost) Owner(id string) (codexdesktop.Remote, codexdesktop.ThreadInfo, error) {
	c, t, err := h.n.codexOwner(id)
	if err != nil {
		return nil, codexdesktop.ThreadInfo{}, cdxOwnerErr(err)
	}
	return newCdxRemote(c), cdxThreadInfo(t), nil
}

func (h *codexDesktopHost) OwnerCtx(ctx context.Context, id string) (codexdesktop.Remote, codexdesktop.ThreadInfo, error) {
	c, t, err := h.n.codexOwnerCtx(ctx, id)
	if err != nil {
		return nil, codexdesktop.ThreadInfo{}, cdxOwnerErr(err)
	}
	return newCdxRemote(c), cdxThreadInfo(t), nil
}

// cdxOwnerErr maps the node no-owner sentinel to the engine's distinct sentinel
// so the Driver's errors.Is checks classify it correctly across the bridge.
func cdxOwnerErr(err error) error {
	if errors.Is(err, errCodexNoOwner) {
		return codexdesktop.ErrNoOwner
	}
	return err
}

func cdxThreadInfo(t remoteThread) codexdesktop.ThreadInfo {
	return codexdesktop.NewThreadInfo(t.id, t.parent, t.status, t.turn, t.ended, t.interrupted)
}

func (h *codexDesktopHost) InputTurn(ctx context.Context, id string) (func(), error) {
	return h.n.inputTurn(ctx, id)
}

func (h *codexDesktopHost) PaneForRoute(id string, route proto.SessionRouteRef) (string, error) {
	return h.n.paneForRoute(id, route)
}

func (h *codexDesktopHost) LastCodexRow(id string) (proto.Session, bool) {
	return h.n.lastCodexRow(id)
}

func (h *codexDesktopHost) MetaOf(id string) codexdesktop.QuickMeta {
	m := h.n.metaOf(id)
	return codexdesktop.NewQuickMeta(m.model, m.effort, m.modelAt, m.effortAt, m.turnOpen, m.turnClosed)
}

func (h *codexDesktopHost) CodexHome() string { return h.n.codexHome() }
func (h *codexDesktopHost) CodexPublicID(home, raw string) string {
	return h.n.codexPublicID(home, raw)
}
func (h *codexDesktopHost) CodexBlocked(id string) bool { return h.n.codexBlocked(id) }
func (h *codexDesktopHost) SteerBlocked(id string) bool { return h.n.steerBlocked(id) }
func (h *codexDesktopHost) DesktopQuestionUnavailable(id string) bool {
	return h.n.desktopQuestionUnavailable(id)
}

func (h *codexDesktopHost) NativeQuestionVisible(row proto.Session, _ any) bool {
	return h.n.nativeQuestionVisible(row, h.n.ownPersonaOf)
}

func (h *codexDesktopHost) OwnPersonaOf() any { return h.n.ownPersonaOf() }

func (h *codexDesktopHost) CodexCardsNow(ctx context.Context, session string) []codexdesktop.QuestionCard {
	cards := h.n.codexCardsNow(ctx, session)
	out := make([]codexdesktop.QuestionCard, 0, len(cards))
	for i := range cards {
		out = append(out, toCdxCard(&cards[i]))
	}
	return out
}

func (h *codexDesktopHost) CodexAppHistoryFile(src codexdesktop.Source) string {
	return h.n.codexAppHistoryFile(toNodeSource(src))
}

func (h *codexDesktopHost) RefreshCodexAppHistory(session string) error {
	return h.n.refreshCodexAppHistory(session)
}

func (h *codexDesktopHost) CodexSourceArchived(id string, src codexdesktop.Source, pass codexdesktop.ListPass) bool {
	return h.n.codexSourceArchived(id, toNodeSource(src), cdxNodePass(pass))
}

func (h *codexDesktopHost) TranscriptFile(id string) (codexdesktop.TranscriptFileHandle, error) {
	f, err := h.n.file(id)
	if err != nil {
		return nil, err
	}
	return cdxTranscriptFile{f: f}, nil
}

func (h *codexDesktopHost) RefreshTranscript(id string, fh codexdesktop.TranscriptFileHandle) error {
	if tf, ok := fh.(cdxTranscriptFile); ok && tf.f != nil {
		return h.n.refresh(id, tf.f)
	}
	return nil
}

func (h *codexDesktopHost) Echoed(id string, fh codexdesktop.TranscriptFileHandle, items []proto.Item) []proto.Item {
	if tf, ok := fh.(cdxTranscriptFile); ok && tf.f != nil {
		return h.n.echoed(id, tf.f, items)
	}
	return items
}

func (h *codexDesktopHost) SaveImages(images []proto.Image) ([]string, error) {
	return h.n.saveImages(images)
}

func (h *codexDesktopHost) Execution() *sessionexec.Directory { return h.n.execution() }

func (h *codexDesktopHost) WithSendTrace(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, sendTraceKey{}, id)
}

func (h *codexDesktopHost) SendTrace(ctx context.Context) string {
	id, _ := ctx.Value(sendTraceKey{}).(string)
	return id
}

func (h *codexDesktopHost) OnceID(ctx context.Context) assistantwire.RelayOnceID {
	return runtimeextras.OnceIDFrom(ctx)
}

func (h *codexDesktopHost) CodexAppPick(id string) (codexdesktop.AppPick, bool) {
	h.n.mu.Lock()
	defer h.n.mu.Unlock()
	if p := h.n.modes[id].App; p != nil {
		return codexdesktop.NewAppPick(p.model, p.modelAt, p.effort, p.hasEffort, p.effortAt), true
	}
	return codexdesktop.AppPick{}, false
}

func (h *codexDesktopHost) ModifyCodexAppPick(id string, fn func(codexdesktop.AppPick) codexdesktop.AppPick) {
	h.n.mu.Lock()
	defer h.n.mu.Unlock()
	if h.n.modes == nil {
		h.n.modes = map[string]sessionModes{}
	}
	var cur codexdesktop.AppPick
	if p := h.n.modes[id].App; p != nil {
		cur = codexdesktop.NewAppPick(p.model, p.modelAt, p.effort, p.hasEffort, p.effortAt)
	}
	next := fn(cur)
	m := h.n.modes[id]
	m.App = &codexAppPick{
		model:     next.Model(),
		modelAt:   next.ModelAt(),
		effort:    next.Effort(),
		hasEffort: next.HasEffort(),
		effortAt:  next.EffortAt(),
	}
	h.n.modes[id] = m
}

func (h *codexDesktopHost) AppModelMeta(home, model string) (codexdesktop.CodexModelEfforts, bool) {
	e, ok := h.n.codexAppModelMeta(home, model)
	if !ok {
		return codexdesktop.CodexModelEfforts{}, false
	}
	return codexdesktop.NewCodexModelEfforts(e.levels, e.def, e.tiers), true
}

func (h *codexDesktopHost) AppThreads(home string) map[string]codexdesktop.AppThread {
	return mapCdxAppThreads(codexAppThreads(home))
}

func (h *codexDesktopHost) AppThreadOf(src codexdesktop.Source, pass codexdesktop.ListPass) (codexdesktop.AppThread, bool) {
	return mapCdxAppThread(codexAppThreadOfIn(toNodeSource(src), cdxNodePass(pass)))
}

// ---- pass adapter ----

type cdxListPass struct{ p *codexListPass }

func (a *cdxListPass) AppThreads(home string) map[string]codexdesktop.AppThread {
	if a == nil || a.p == nil {
		// A nil node pass reads the global App database/cache, exactly as
		// (*codexListPass).appThreads does.
		return mapCdxAppThreads(codexAppThreads(home))
	}
	return mapCdxAppThreads(a.p.appThreads(home))
}

func (a *cdxListPass) DirNames(home string) ([]string, error) {
	if a == nil || a.p == nil {
		return nil, nil
	}
	return a.p.dirNames(home)
}

func (a *cdxListPass) AppState(home string) *codexdesktop.AppStateView {
	if a == nil || a.p == nil {
		return nil
	}
	st := a.p.appState(home)
	if st == nil {
		return nil
	}
	return codexdesktop.NewAppStateView(st.unread, st.projectless, st.assigned, st.projects, st.order, st.sidebar)
}

func (a *cdxListPass) Stat(path string) (os.FileInfo, error) {
	if a == nil || a.p == nil {
		return os.Stat(path)
	}
	return a.p.stat(path)
}

func (a *cdxListPass) PaginatedThreadOf(src codexdesktop.Source) (codexdesktop.AppThread, bool) {
	if a == nil || a.p == nil {
		return codexdesktop.AppThread{}, false
	}
	return mapCdxAppThread(a.p.paginatedThreadOf(toNodeSource(src)))
}

func (a *cdxListPass) HistoryLastTurns(home string) map[string]string {
	if a == nil || a.p == nil {
		return nil
	}
	return a.p.historyLastTurns(home)
}

func (a *cdxListPass) DesktopQueueCLI(home string) string {
	if a == nil || a.p == nil {
		return codexDesktopQueueCLI(home)
	}
	return a.p.desktopQueueCLI(home)
}

// wrapCdxPass wraps a node pass for the engine. A nil node pass still gets an
// adapter: its methods reproduce the nil-receiver fallbacks (global App DB /
// disk state) the node pass has.
func wrapCdxPass(p *codexListPass) *codexdesktop.CodexListPass {
	return codexdesktop.NewListPass(&cdxListPass{p: p})
}

// cdxNodePass recovers the node pass from an engine-wrapped pass. It accepts
// both the concrete wrapper and the interface form.
func cdxNodePass(p codexdesktop.ListPass) *codexListPass {
	if p == nil {
		return nil
	}
	if cp, ok := p.(*codexdesktop.CodexListPass); ok {
		p = cp.Inner()
	}
	if a, ok := p.(*cdxListPass); ok {
		return a.p
	}
	return nil
}

// ---- remote adapter ----

type cdxRemote struct{ inner *codexRemote }

func newCdxRemote(c *codexRemote) codexdesktop.Remote {
	if c == nil {
		return nil
	}
	c.cdxWrapOnce.Do(func() { c.cdxWrap = &cdxRemote{inner: c} })
	return c.cdxWrap
}

func cdxRemoteOf(r codexdesktop.Remote) *codexRemote {
	if c, ok := r.(*cdxRemote); ok {
		return c.inner
	}
	return nil
}

func (c *cdxRemote) WireCall(ctx context.Context, method string, params any, out any) error {
	if c == nil || c.inner == nil || c.inner.wire == nil {
		return errors.New("codexdesktop: no app-server wire")
	}
	return cdxRPCError(c.inner.wire.call(ctx, method, params, out))
}

// cdxRPCError translates the node JSON-RPC error shapes into the engine's
// private classified RPC error, which the Driver matches with errors.As.
func cdxRPCError(err error) error {
	if err == nil {
		return nil
	}
	var appErr *codexAppServerError
	if errors.As(err, &appErr) {
		return codexdesktop.NewRPCError(appErr.Code, appErr.Message)
	}
	var wireErr *codexError
	if errors.As(err, &wireErr) {
		return codexdesktop.NewRPCError(wireErr.Code, wireErr.Message)
	}
	return err
}

func (c *cdxRemote) HasWire() bool { return c != nil && c.inner != nil && c.inner.wire != nil }
func (c *cdxRemote) Context() context.Context {
	if c == nil || c.inner == nil {
		return context.Background()
	}
	return c.inner.ctx
}
func (c *cdxRemote) SpecHome() string {
	if c == nil || c.inner == nil {
		return ""
	}
	return c.inner.spec.Home
}

func (c *cdxRemote) ThreadView(id string) (codexdesktop.ThreadInfo, bool) {
	if c == nil || c.inner == nil {
		return codexdesktop.ThreadInfo{}, false
	}
	c.inner.mu.Lock()
	defer c.inner.mu.Unlock()
	t, ok := c.inner.threads[id]
	if !ok {
		return codexdesktop.ThreadInfo{}, false
	}
	return cdxThreadInfo(t), true
}

func (c *cdxRemote) TurnState(ctx context.Context, id string) (string, bool, bool) {
	if c == nil || c.inner == nil {
		return "", false, false
	}
	return c.inner.turnState(ctx, id)
}

func (c *cdxRemote) ApplyQueueStart(threadID, turnID string) {
	if c == nil || c.inner == nil {
		return
	}
	c.inner.mu.Lock()
	defer c.inner.mu.Unlock()
	if live, ok := c.inner.threads[threadID]; ok {
		live.interrupted = false
		live.externalTurn = false
		live.status = proto.StatusWorking
		if turnID != "" {
			live.turn = turnID
			live.personaTurn = turnID
		}
		live.revision++
		c.inner.threads[threadID] = live
	}
}

// ---- transcript handle ----

type cdxTranscriptFile struct{ f *transcript.File }

func (h cdxTranscriptFile) LoadedItems() ([]proto.Item, error) {
	if h.f == nil {
		return nil, nil
	}
	items, _ := h.f.LoadedItems()
	return items, nil
}

// ---- queue text cache ----

type cdxQueueCache struct{ n *Node }

func (a *cdxQueueCache) Remember(threadID string, texts []string, now time.Time) {
	a.n.codexQueues.Remember(threadID, texts, now)
}
func (a *cdxQueueCache) Append(threadID, text string, now time.Time, ttl time.Duration) {
	a.n.codexQueues.Append(threadID, text, now, ttl)
}
func (a *cdxQueueCache) Cached(threadID string, now time.Time, ttl time.Duration) ([]string, bool) {
	return a.n.codexQueues.Cached(threadID, now, ttl)
}
func (a *cdxQueueCache) Refresh(threadID string, remote codexdesktop.Remote, snap codexdesktop.QueueSnapshotFunc, after codexdesktop.QueueAfterFunc) {
	cr := cdxRemoteOf(remote)
	if cr == nil {
		return
	}
	a.n.codexQueues.Refresh(threadID, cr,
		func(c *codexRemote, tid string) ([]string, []string, error) {
			return snap(&cdxRemote{inner: c}, tid)
		},
		func(c *codexRemote, ids []string) {
			after(&cdxRemote{inner: c}, ids)
		},
	)
}

// ---- withdrawal tracker ----

type cdxWithdrawals struct{ w *codexqueue.Withdrawals }

func (a *cdxWithdrawals) NoteQueued(sessionID, home, threadID, clientID string, source int, now time.Time) {
	a.w.NoteQueued(sessionID, home, threadID, clientID, source, now)
}
func (a *cdxWithdrawals) MarkConsumed(sessionID, clientID string, now time.Time) {
	a.w.MarkConsumed(sessionID, clientID, now)
}
func (a *cdxWithdrawals) MarkWithdrawn(sessionID, clientID string, now time.Time) bool {
	return a.w.MarkWithdrawn(sessionID, clientID, now)
}
func (a *cdxWithdrawals) DropTracking(sessionID, clientID string) {
	a.w.DropTracking(sessionID, clientID)
}

func (a *cdxWithdrawals) ObserveSnapshot(sessionID, home, threadID string, clientIDs []string, source int, authoritative bool, now time.Time, within time.Duration, hasExpected func(string, string) bool) []codexdesktop.Candidate {
	raw := a.w.ObserveSnapshot(sessionID, home, threadID, clientIDs, source, authoritative, now, within, hasExpected)
	out := make([]codexdesktop.Candidate, 0, len(raw))
	for _, c := range raw {
		out = append(out, c) // codexqueue.Candidate implements codexdesktop.Candidate
	}
	return out
}

func (a *cdxWithdrawals) VerifyDeparture(cand codexdesktop.Candidate, looks []time.Duration,
	checkTranscript func(string, string) (bool, bool, bool),
	checkQueue func(codexdesktop.Candidate) (bool, bool),
	matchedLine func(string, string) bool, onWithdraw func(string, string)) {
	nc, _ := cand.(codexqueue.Candidate)
	a.w.VerifyDeparture(nc, looks, checkTranscript,
		func(c codexqueue.Candidate) (bool, bool) { return checkQueue(c) },
		matchedLine, onWithdraw)
}

func (a *cdxWithdrawals) MergeWithdrawn(sessionID string, keep map[string]time.Time, matchedLine func(string, string) bool, now time.Time) []wireids.ClientMsgID {
	return a.w.MergeWithdrawn(sessionID, keep, matchedLine, now)
}

// ---- echo log ----

type cdxEchoLog struct{ l *echoLog }

func (a *cdxEchoLog) Record(sessionID, clientID string) (codexdesktop.EchoRecord, bool) {
	r, ok := a.l.record(sessionID, clientID)
	return codexdesktop.NewEchoRecord(r.Line, r.Withdrawn), ok
}
func (a *cdxEchoLog) Forget(sessionID, clientID string) { a.l.forget(sessionID, clientID) }
func (a *cdxEchoLog) MarkQueuedWithdrawn(sessionID, clientID string, now time.Time) (codexdesktop.EchoRecord, bool, bool) {
	r, marked, matched := a.l.markQueuedWithdrawn(sessionID, clientID, now)
	return codexdesktop.NewEchoRecord(r.Line, r.Withdrawn), marked, matched
}
func (a *cdxEchoLog) HasExpected(sessionID, clientID string) bool {
	return a.l.hasExpected(sessionID, clientID)
}
func (a *cdxEchoLog) WithdrawnQueuedMap(sessionID string, now time.Time, keep time.Duration) map[string]time.Time {
	return a.l.withdrawnQueuedMap(sessionID, now, keep)
}

// ---- card store + question tail ----

type cdxCardStore struct{ n *Node }

func (a *cdxCardStore) Tail(sessionID, path string) codexdesktop.QuestionTail {
	t := a.n.cx.tail(sessionID, path)
	if t == nil {
		return nil
	}
	return &cdxQuestionTail{t: t}
}

type cdxQuestionTail struct{ t *codexTail }

func (q *cdxQuestionTail) Lock()      { q.t.mu.Lock() }
func (q *cdxQuestionTail) Unlock()    { q.t.mu.Unlock() }
func (q *cdxQuestionTail) Read() bool { return q.t.read() }
func (q *cdxQuestionTail) OpenQuestions() []codexdesktop.CodexAsk {
	asks := q.t.asks.Open()
	out := make([]codexdesktop.CodexAsk, 0, len(asks))
	for _, a := range asks {
		out = append(out, codexdesktop.NewCodexAsk(a.CallID, a.At))
	}
	return out
}
func (q *cdxQuestionTail) ExpectReply(msg string) { q.t.asks.ExpectReply(msg) }
func (q *cdxQuestionTail) ReplySeen() bool        { return q.t.asks.ReplySeen() }

// ---- registry ----

type cdxRegistry struct{ r *codexRegistry }

func (a *cdxRegistry) Lock() {
	if a.r != nil {
		a.r.mu.Lock()
	}
}
func (a *cdxRegistry) Unlock() {
	if a.r != nil {
		a.r.mu.Unlock()
	}
}

func (a *cdxRegistry) Threads() map[string]codexdesktop.Source {
	out := map[string]codexdesktop.Source{}
	if a.r == nil {
		return out
	}
	for id, s := range a.r.threads {
		out[id] = toCdxSource(s)
	}
	return out
}

func (a *cdxRegistry) LegacyHome() string {
	if a.r == nil {
		return ""
	}
	return a.r.config.LegacyHome
}

func (a *cdxRegistry) Scan() []codexdesktop.Process {
	if a.r == nil || a.r.scan == nil {
		return nil
	}
	return mapCdxProcesses(a.r.scan())
}

func (a *cdxRegistry) Checked() ([]codexdesktop.Process, bool) {
	if a.r == nil || a.r.checked == nil {
		return nil, false
	}
	ps, ok := a.r.checked()
	return mapCdxProcesses(ps), ok
}

// ---- session state ----

type cdxState struct{ s *stateFile }

func (a *cdxState) Loaded(ctx context.Context) error {
	if a.s == nil {
		return nil
	}
	return a.s.loaded(ctx)
}

func (a *cdxState) Get(id string) (codexdesktop.DesktopPending, bool) {
	if a.s == nil {
		return codexdesktop.DesktopPending{}, false
	}
	v, ok := a.s.get(id)
	if !ok {
		return codexdesktop.DesktopPending{}, false
	}
	return codexdesktop.NewDesktopPending(v.DesktopPendingModel, v.DesktopPendingEffort), true
}

func (a *cdxState) Update(id string, fn func(*codexdesktop.DesktopPending) bool) {
	if a.s == nil {
		return
	}
	a.s.update(id, func(v *sessionState) bool {
		p := codexdesktop.NewDesktopPending(v.DesktopPendingModel, v.DesktopPendingEffort)
		if !fn(&p) {
			return false
		}
		v.DesktopPendingModel = p.DesktopPendingModel()
		v.DesktopPendingEffort = p.DesktopPendingEffort()
		return true
	})
}
