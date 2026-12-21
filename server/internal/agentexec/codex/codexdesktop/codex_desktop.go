package codexdesktop

import (
	"bufio"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// The Codex desktop App keeps a local message bus — <CODEX_HOME>/ipc/ipc.sock, on Windows the named pipe
// \\.\pipe\codex-ipc (codex_desktop_unix.go, codex_desktop_windows.go): its windows ask each other to run a turn in a
// thread one of them owns. Persona joins that bus as one more client, so a message from the phone runs in the App
// window that owns the thread — it shows in the App, and no second writer opens the rollout.
//
// Frames are a 4-byte little-endian length and a JSON object. Every request carries the version the App expects for
// its method; without it no client claims the request and the bus answers "no-client-found".

const codexDesktopTimeout = 60 * time.Second

const (
	codexDesktopUnavailableKey  = "codex-desktop.control_unavailable"
	codexDesktopQueuePausedKey  = "codex-desktop.queue_paused_after_interrupt"
	codexDesktopRecoverableKey  = "codex-desktop.recoverable_resume_or_continue"
	codexDesktopContinueOnlyKey = "codex-desktop.recoverable_continue_only"
)

var errCodexDesktopQueuePaused = errors.New("codex desktop queue paused after interrupt")

// This refusal is safe to retry: no turn or settings request reached the App. Keep transport diagnostics out of
// the user-facing message, including the stale socket's path after an App update removes the bus.
func CodexDesktopUnavailable(ctx context.Context) error {
	return refusal("codex_read_only", i18n.T(i18n.From(ctx), codexDesktopUnavailableKey), nil)
}

func codexDesktopQueuePausedError(ctx context.Context) error {
	return refusal("codex_read_only", i18n.T(i18n.From(ctx), codexDesktopQueuePausedKey), nil)
}

// CodexDesktopLoadWait: how long a thread the App has not loaded (one a thread just created, one not opened since the
// App started) is given to load after the App is asked to open it.
var CodexDesktopLoadWait = 30 * time.Second

// CodexDesktopLoadWaitFor resolves the open-and-wait deadline at call time so a
// host can bridge its own test-overridable timing variable.
var CodexDesktopLoadWaitFor = func() time.Duration { return CodexDesktopLoadWait }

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

// Wire params for the desktop IPC methods. JSON tags and omission behavior
// mirror the node payloads exactly.

type codexInitializeParams struct {
	ClientType string `json:"clientType"`
}

type codexDiscoveryResponse struct {
	CanHandle bool `json:"canHandle"`
}

type codexOwnerDiscoveryParams struct {
	HostID         string `json:"hostId"`
	ConversationID string `json:"conversationId"`
}

type codexStopParams struct {
	ConversationID string `json:"conversationId"`
	Mode           string `json:"mode"`
}

type codexTurnStartRequest struct {
	ThreadID            string      `json:"threadId"`
	ClientUserMessageID string      `json:"clientUserMessageId"`
	Input               []TurnInput `json:"input"`
}

type codexTurnStartParams struct {
	ConversationID string `json:"conversationId"`
	TurnStart      struct {
		Request codexTurnStartRequest `json:"request"`
		Context struct{}              `json:"context"`
	} `json:"turnStart"`
}

func dialCodexDesktop(ctx context.Context, home string) (*codexDesktop, error) {
	conn, err := dialCodexDesktopBus(ctx, home)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	c := &codexDesktop{conn: conn}
	if _, err := c.request("initialize", codexInitializeParams{ClientType: codexAssistantClient}, ""); err != nil {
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
	_, err = c.conn.Write(EncodeFrame(b))
	return err
}

func (c *codexDesktop) read() (codexDesktopFrame, error) {
	var f codexDesktopFrame
	payload, err := ReadFramePayload(c.conn)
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
			if err := c.write(codexDesktopFrame{Type: "client-discovery-response", RequestID: f.RequestID, Response: codexDiscoveryResponse{CanHandle: false}}); err != nil {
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
func (n *Driver) SendCodexDesktopFollowup(ctx context.Context, id string, src Source, text string, images []proto.Image, steer bool) error {
	if steer && !n.steerBlocked(id) {
		if working, _ := n.codexDesktopTurnState(ctx, src); working {
			err := InterruptForSteer(ctx, func(ctx context.Context) (bool, error) {
				return false, n.InterruptCodexDesktop(ctx, src)
			}, func(ctx context.Context) bool {
				busy, mark := n.codexDesktopTurnState(ctx, src)
				return !busy && mark != ""
			})
			if err != nil {
				return err
			}
		}
	}
	return n.SendCodexDesktop(ctx, src, text, images)
}

// SendCodexDesktop runs a turn in a thread the Codex App has loaded.
func (n *Driver) SendCodexDesktop(ctx context.Context, src Source, text string, images []proto.Image) error {
	// Refuse before saving attachments or holding a message behind a running turn on an unavailable App.
	if !CodexDesktopAvailable(src.home) {
		return CodexDesktopUnavailable(ctx)
	}
	paths, err := n.saveImages(images)
	if err != nil {
		return refusal("bad_image", err.Error(), nil)
	}
	clientID := n.sendTrace(ctx)
	if clientID == "" {
		clientID = newUUID()
		ctx = n.withSendTrace(ctx, clientID)
	}
	msg := Message{text: text, paths: paths, clientID: clientID}
	// Serialize both native-queue and legacy-bus delivery per thread (codex_desktop_queue.go), and while the App runs a
	// turn on the legacy bus hold the message until the turn ends so it is never steered into the running turn.
	return n.SendOrHoldCodexDesktop(ctx, src, msg)
}

// StartCodexDesktopTurn asks the window owning src's thread to run a turn with input, as the App's own composer does.
func (n *Driver) StartCodexDesktopTurn(ctx context.Context, src Source, input []TurnInput) error {
	ctx, cancel := context.WithTimeout(ctx, codexDesktopTimeout)
	defer cancel()
	c, err := dialCodexDesktop(ctx, src.home)
	if err != nil {
		// The App may have restarted between the routing decision and delivery of a held message.
		if missingCodexDesktopBus(err) {
			if cli := CodexDesktopQueueCLI(src.home); cli != "" {
				return n.EnqueueCodexDesktop(ctx, cli, src, input)
			}
		}
		return CodexDesktopUnavailable(ctx)
	}
	defer c.close()
	owner, err := c.loadedOwner(ctx, src.thread)
	if err != nil {
		return err
	}
	clientID := n.sendTrace(ctx)
	if clientID == "" {
		clientID = newUUID()
	}
	turn := codexTurnStartParams{ConversationID: src.thread}
	turn.TurnStart.Request = codexTurnStartRequest{
		ThreadID:            src.thread,
		ClientUserMessageID: clientID,
		Input:               input,
	}
	if _, err := c.request("thread-follower-start-turn", turn, owner.HandledByClient); err != nil {
		// The owner took the request: whether the turn started is not known.
		return uncertain(err)
	}
	n.notifyCodex()
	return nil
}

// InterruptCodexDesktop stops the turn running in a thread the Codex App owns, as the App's own stop button does
// (thread-follower-interrupt-turn, mode "user-stop": the turn and the subagents it started). A thread no App window has
// loaded runs no turn there, and it is not opened to be stopped.
func (n *Driver) InterruptCodexDesktop(ctx context.Context, src Source) error {
	ctx, cancel := context.WithTimeout(ctx, codexDesktopTimeout)
	defer cancel()
	c, err := dialCodexDesktop(ctx, src.home)
	if err != nil {
		return CodexDesktopUnavailable(ctx)
	}
	defer c.close()
	owner, err := c.owner(src.thread)
	if err != nil {
		return refusal("codex_read_only", "没有可停止的已观察轮次", nil)
	}
	stop := codexStopParams{ConversationID: src.thread, Mode: "user-stop"}
	if _, err := c.request("thread-follower-interrupt-turn", stop, owner.HandledByClient); err != nil {
		return err
	}
	n.notifyCodex()
	return nil
}

// The Codex App's threads are listed like its sidebar: grouped by its projects, newest first, and those of the last
// few days with a state like herdr's — working while a turn runs; after it, done ("Unread") while the App's sidebar
// still marks the thread unread, idle once it was looked at in the App (or, as for any agent, in Persona).
// A process holding the rollout open only ever said "unknown", which the phone folds away with the quiet ones.
const codexDesktopRecent = 72 * time.Hour

type codexAppStateCache struct {
	stamp    string
	revision uint64
	state    *AppStateView
}

var codexAppStates sync.Map // home → codexAppStateCache

func LoadCodexAppState(home string) *AppStateView {
	snapshot, snapshotErr := CodexDesktopProjectSnapshot(home)
	if v, ok := codexAppStates.Load(home); ok {
		c := v.(codexAppStateCache)
		if snapshotErr != nil || c.stamp == snapshot.Stamp() && c.revision == snapshot.Revision() {
			return c.state
		}
	}
	if snapshot.Projects() == nil {
		return nil
	}
	built := BuildAppState(snapshot, codexAppSidebarMax)
	s := &AppStateView{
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
func (a *AppStateView) project(thread, cwd string) (id, name string) {
	if a == nil {
		return "", ""
	}
	return MatchProject(a.assigned, a.projects, thread, cwd)
}

// FolderName: the App's name for the project whose folder is root (a real path, as codexProjectRoot gives a
// repository's root); "" when no project of the App has that folder. The pure projection lives in
func (a *AppStateView) FolderName(root string) string {
	if a == nil || root == "" {
		return ""
	}
	a.folders()
	return a.folderIndex.Name(root)
}

// FolderPlace: where the App's sidebar lists the project whose folder is root (as for FolderName), from 1 down its
// project-order; 0 when no project with that folder is in the order.
func (a *AppStateView) FolderPlace(root string) int {
	if a == nil || root == "" {
		return 0
	}
	a.folders()
	return a.folderIndex.Place(root)
}

// folders reads the projects' folders once: real paths, as codexProjectRoot gives a repository's root.
func (a *AppStateView) folders() {
	a.folderOnce.Do(func() {
		a.folderIndex = NewFolderIndex(a.order, a.projects)
	})
}

// listed: the thread is one of the App's sidebar chats (put in a project, or a chat without one). Other tools that
// run the App's own codex binary write "Codex Desktop" rollouts too; the App does not list those.
func (a *AppStateView) listed(thread string) bool {
	return a != nil && (a.assigned[thread] != "" || a.projectless[thread])
}

// PlaceCodexDesktop puts an App thread in its sidebar project — a subagent in its parent's (`group`) — and, for recent
// ones, gives it its state. A subagent's finished turn is not something to read on its own: it is idle.
func (n *Driver) PlaceCodexDesktop(s *proto.Session, src Source, group string, subagent bool) {
	n.PlaceCodexDesktopIn(s, src, group, subagent, nil)
}

// PlaceCodexDesktopIn is PlaceCodexDesktop with the App's state looked up once per home in a list pass (CodexListPass).
func (n *Driver) PlaceCodexDesktopIn(s *proto.Session, src Source, group string, subagent bool, pass *CodexListPass) {
	app := pass.AppState(src.home)
	s.SpaceKind = "codex_app"
	if pid, name := app.project(group, s.Cwd); pid != "" && name != "" && (app == nil || !app.projectless[group]) {
		s.SpaceID, s.SpaceName = "codex-app:"+pid, name
	} else {
		s.SpaceID, s.SpaceName = "codex-app:chats", "Codex 对话"
	}
	if src.path == "" || s.UpdatedAt.IsZero() || time.Since(s.UpdatedAt) >= codexDesktopRecent {
		return
	}
	s.Status = n.CodexDesktopTurn(src.path)
	unread := app != nil && app.unread[src.thread]
	placement := ResolvePlacement(s.Status, subagent, app != nil, unread,
		n.codexSourceArchived(s.SessionID, src, pass), s.Capabilities != nil && s.Capabilities.Send)
	s.Status = placement.Status()
	if placement.EnableInterrupt() {
		// Stopped from the phone as with the App's stop button (InterruptCodexDesktop); a subagent stops with its chat.
		s.Capabilities.Interrupt = true
	}
}

// SlotCodexDesktop numbers each project's threads newest first (thread ids are time-ordered), as the App lists them.
func SlotCodexDesktop(list []proto.Session) { SlotSessions(list) }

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

// CodexDesktopTurn follows turn boundaries across the rollout. Cold uncompressed reads scan backward from EOF
// until the latest task boundary; subsequent reads scan only appended complete lines from the saved offset.
func (n *Driver) CodexDesktopTurn(path string) string {
	s, _ := n.codexDesktopTurnInfo(path)
	return s
}

// codexDesktopTurnInfo follows turn boundaries across the rollout and reports whether the latest
// completed turn ended as interrupted (`turn_aborted`).
func (n *Driver) codexDesktopTurnInfo(path string) (string, bool) {
	var c codexTurnMark
	v, ok := codexTurnMarks.Load(path)
	if ok {
		c = v.(codexTurnMark)
	}
	status, interrupted, off, size, mtime, store := ScanRolloutTurn(
		path, ok, c.size, c.mtime, c.status, c.interrupted, c.offset,
		proto.StatusWorking, proto.StatusDone, proto.StatusUnknown,
		codexDesktopTurnLineMax, codexDesktopTurnZstMax, eachLineBack, CodexRolloutReader,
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

// CodexOriginOpen is how readCodexOrigin opens a rollout (tests wrap it to count opens).
var CodexOriginOpen = os.Open

func readCodexOrigin(path string) codexOrigin {
	return readCodexOriginIn(path, nil)
}

func readCodexOriginIn(path string, pass *CodexListPass) codexOrigin {
	return readCodexOriginHeader(path, pass, true)
}

func readCodexOriginHeader(path string, pass *CodexListPass, useCache bool) codexOrigin {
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
		st, err = pass.Stat(path)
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
	f, err := CodexOriginOpen(path)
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
	reader, closeReader, err := CodexRolloutReader(f)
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
	h, ok := ParseOriginHeader(line, codexAppClient, CodexSourceObject)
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

// CodexSourceObject reads a thread's source when it is an object, a subagent's ({"subagent": …}): the thread that
// spawned it (thread_spawn's parent_thread_id), or an approval review ({"other": "guardian"}). A rollout's session_meta
// and the App's database row hold the same object.
func CodexSourceObject(raw json.RawMessage) (parent string, guardian, sub bool) {
	return ParseCodexSourceObject(raw)
}

// codexThreadOrigin is where src's thread came from: its rollout's first line, or, once the App moved the rollout into
// its database and deleted it, the database row (codexAppThread.origin, #8191). Without either it says nothing.
func codexThreadOrigin(src Source) codexOrigin {
	return codexThreadOriginIn(src, nil)
}

func codexThreadOriginIn(src Source, pass *CodexListPass) codexOrigin {
	if t, ok := CodexAppThreadOfIn(src, pass); ok {
		return t.origin()
	}
	return readCodexOriginIn(src.path, pass)
}

// CodexThreadOrigin is the exported entry for codexThreadOrigin.
func CodexThreadOrigin(src Source) Origin { return codexThreadOrigin(src) }

// CodexThreadOriginIn is the exported list-pass entry for codexThreadOriginIn.
func CodexThreadOriginIn(src Source, pass *CodexListPass) Origin {
	return codexThreadOriginIn(src, pass)
}

// ReadCodexOrigin is the exported entry for readCodexOrigin.
func ReadCodexOrigin(path string) Origin { return readCodexOrigin(path) }

// ReadCodexOriginIn is the exported list-pass entry for readCodexOriginIn.
func ReadCodexOriginIn(path string, pass *CodexListPass) Origin {
	return readCodexOriginIn(path, pass)
}

// ReadCodexOriginHeader is the exported entry for readCodexOriginHeader.
func ReadCodexOriginHeader(path string, pass *CodexListPass, useCache bool) Origin {
	return readCodexOriginHeader(path, pass, useCache)
}

// CodexAppOrigin reports whether src is a user-facing Codex App thread (not exec, subagent, or guardian review).
func CodexAppOrigin(src Source) bool {
	return codexAppOriginIn(src, nil)
}

func (o codexOrigin) isAppOrigin() bool {
	return AppOriginClass(o.desktop, o.exec, o.sub, o.guardian, o.parent)
}

func codexAppOriginIn(src Source, pass *CodexListPass) bool {
	return codexThreadOriginIn(src, pass).isAppOrigin()
}

// A shared app-server can stamp the node's initialize name on an App-created chat (#10438).
func (o codexOrigin) sharedAppStamp() bool {
	return SharedStampClass(o.originator, o.source, codexAssistantClient, o.sub)
}

// CodexAppRunningNow reports whether the Codex desktop App is currently running for home (either via its live IPC bus
// or as a desktop App / bundled stdio app-server process), and whether process inspection completed cleanly.
func (n *Driver) CodexAppRunningNow(home string) (running, complete bool) {
	if home != "" && CodexDesktopAvailable(home) {
		return true, true
	}
	return n.CodexDesktopProcessRunning(home)
}

func (n *Driver) CodexDesktopProcessRunning(home string) (running, complete bool) {
	if n.codices == nil {
		return false, true
	}
	// Checked is the preferred snapshot: the registry's checked scanner when one
	// is installed (complete=false means inspection was incomplete), otherwise
	// the plain scan treated as complete.
	procs, listed := n.codices.Checked()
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

// CodexTurnRunning reports whether src's rollout currently shows an unfinished turn.
func (n *Driver) CodexTurnRunning(src Source, m QuickMeta) bool {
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
	return n.CodexDesktopTurn(src.path) == proto.StatusWorking
}

// CodexDesktopChat identifies an App chat independently of whether the App still exposes its control bus.
// An unavailable bus must not turn an App chat into a CLI session or invite a second writer.
func CodexDesktopChat(src Source) bool { return CodexDesktopChatIn(src, nil) }

// ChatEligible is the chat-classification predicate the Driver uses on the
// answer/send fallback. The node bridge overrides it with the node predicate,
// whose nil list pass lazily loads sidebar/state-DB corroboration from disk.
var ChatEligible = CodexDesktopChat

// CodexDesktopChatIn is CodexDesktopChat with sidebar state read once per home in a list pass (CodexListPass).
func CodexDesktopChatIn(src Source, pass *CodexListPass) bool {
	if src.path == "" { // its rollout is gone: one the App's sidebar lists and its database has (codex_appdb.go), not a subagent
		t, ok := CodexAppThreadOfIn(src, pass)
		return NewChatFacts(true, ok, ok && t.origin().sub, false, false, false,
			false, false, false, false, false, false, false, false, false, "", "").Eligible()
	}
	o := readCodexOriginIn(src.path, pass)
	db, dbOK := pass.AppThreads(src.home)[src.thread]
	facts := NewChatFacts(
		false, false, false,
		o.exec, o.sub, o.parent != "",
		o.persona, o.userChat, o.desktop, o.sharedAppStamp(), o.source == "vscode", pass.AppState(src.home).listed(src.thread),
		dbOK, dbOK && db.origin().sub, dbOK && db.origin().exec, db.source, db.originator,
	)
	return facts.Eligible()
}

// loadedOwner is the App window that owns the thread, the App asked to open it when none does: it loads a thread it is
// asked to open (codex://threads/<id>, in front — opened in the background it does not), then its window owns it. An
// opener that cannot ask (no codex:// handler) skips the wait. Refused (codex_desktop_not_loaded) when no window does.
func (c *codexDesktop) loadedOwner(ctx context.Context, thread string) (codexDesktopFrame, error) {
	owner, err := c.owner(thread)
	if err != nil && OpenCodexThread(thread) == nil {
		deadline := time.Now().Add(CodexDesktopLoadWaitFor())
		for err != nil && time.Now().Before(deadline) && ctx.Err() == nil {
			time.Sleep(time.Second)
			owner, err = c.owner(thread)
		}
	}
	if err != nil {
		return owner, refusal("codex_desktop_not_loaded", errCodexDesktopNotLoaded.Error(), nil)
	}
	return owner, nil
}

// owner: the App window that owns the thread.
func (c *codexDesktop) owner(thread string) (codexDesktopFrame, error) {
	f, err := c.request("thread-owner-discovery", codexOwnerDiscoveryParams{HostID: "local", ConversationID: thread}, "")
	if err == nil && f.HandledByClient == "" {
		err = errCodexDesktopNotLoaded
	}
	return f, err
}

// maxFrameBytes caps one Codex desktop bus frame payload.
const maxFrameBytes uint32 = 64 << 20

// EncodeFrame prefixes payload with the bus's 4-byte little-endian length.
func EncodeFrame(payload []byte) []byte {
	buf := make([]byte, 4+len(payload))
	binary.LittleEndian.PutUint32(buf[:4], uint32(len(payload)))
	copy(buf[4:], payload)
	return buf
}

// ReadFramePayload reads one length-prefixed frame payload. A zero or
// oversize length is rejected without allocating the body.
func ReadFramePayload(r io.Reader) ([]byte, error) {
	var head [4]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return nil, err
	}
	n := binary.LittleEndian.Uint32(head[:])
	if n == 0 || n > maxFrameBytes {
		return nil, fmt.Errorf("codex app ipc: bad frame length %d", n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	return b, nil
}

// ChatFacts are the already-resolved facts the desktop-chat eligibility
// decision needs. The node package reads the rollout origin, sidebar state and
// active state-DB row; this package only applies the classification. Fields
// are unexported; NewChatFacts constructs the bundle.
type ChatFacts struct {
	pathGone bool // the rollout path no longer exists

	goneFound bool // a state-DB thread row exists for the gone path
	goneSub   bool // that row's origin is a subagent

	exec      bool
	sub       bool
	parentSet bool

	persona      bool
	userChat     bool
	desktop      bool
	sharedStamp  bool // shared app-server stamped with the assistant client
	originVSCode bool // the rollout origin source is the string "vscode"

	listed bool // the sidebar lists the thread

	dbFound      bool // an active state-DB row corroborates the thread
	dbSub        bool
	dbExec       bool
	dbSource     string
	dbOriginator string
}

// NewChatFacts builds the classification facts.
func NewChatFacts(
	pathGone, goneFound, goneSub bool,
	exec, sub, parentSet bool,
	persona, userChat, desktop, sharedStamp, originVSCode, listed bool,
	dbFound, dbSub, dbExec bool, dbSource, dbOriginator string,
) ChatFacts {
	return ChatFacts{
		pathGone: pathGone, goneFound: goneFound, goneSub: goneSub,
		exec: exec, sub: sub, parentSet: parentSet,
		persona: persona, userChat: userChat, desktop: desktop, sharedStamp: sharedStamp, originVSCode: originVSCode, listed: listed,
		dbFound: dbFound, dbSub: dbSub, dbExec: dbExec, dbSource: dbSource, dbOriginator: dbOriginator,
	}
}

// Eligible reports whether a source is a user-facing Codex App chat rather
// than an exec/SDK run, subagent, guardian review or unattributed record.
func (f ChatFacts) Eligible() bool {
	if f.pathGone {
		// Its rollout is gone: only a sidebar-listed database thread, not a subagent.
		return f.goneFound && !f.goneSub
	}
	if f.exec || f.sub || f.parentSet {
		return false
	}
	if f.persona || f.userChat {
		return true
	}
	if (f.desktop || f.sharedStamp) && f.listed {
		return true
	}
	// An unarchived Desktop thread in state_<n>.sqlite (paginated, projectless)
	// can still have its rollout on disk without thread_source and without an
	// assignment. Corroborate it with the active state-DB row.
	if f.desktop && f.originVSCode {
		return f.dbFound && !f.dbSub && !f.dbExec && strings.TrimSpace(f.dbSource) == "vscode" &&
			(f.dbOriginator == "" || f.dbOriginator == "Codex Desktop" || f.dbOriginator == "codex_work_desktop")
	}
	return false
}

// Origin is the classified provenance of one Codex rollout's session_meta
// header. It is an alias of the internal classifier so the node package reads
// the facts only through the accessors below; the underlying fields stay
// unexported.
type Origin = codexOrigin

// Accessors for the classified facts.

func (o Origin) Desktop() bool      { return o.desktop }
func (o Origin) Persona() bool      { return o.persona }
func (o Origin) CLI() bool          { return o.cli }
func (o Origin) Exec() bool         { return o.exec }
func (o Origin) Sub() bool          { return o.sub }
func (o Origin) UserChat() bool     { return o.userChat }
func (o Origin) AgentCreated() bool { return o.agentCreated }
func (o Origin) Guardian() bool     { return o.guardian }
func (o Origin) Originator() string { return o.originator }
func (o Origin) Source() string     { return o.source }
func (o Origin) Parent() string     { return o.parent }
func (o Origin) Root() string       { return o.root }
func (o Origin) Started() *proto.SessionHierarchy {
	return o.started
}

// SourceObjectParser reads a thread source that is a JSON object: the spawned
// parent (thread_spawn.parent_thread_id) and whether it is a guardian review or
// a subagent. The node injects nodekit's parser.
type SourceObjectParser func(raw json.RawMessage) (parent string, guardian, sub bool)

// ParseOriginHeader decodes and classifies the first session_meta line of a
// rollout. appClient is the originator name Persona starts desktop chats with.
// It returns ok=false when the line is not a session_meta record; the caller
// applies its negative-cache policy.
func ParseOriginHeader(line []byte, appClient string, parseSource SourceObjectParser) (Origin, bool) {
	var m struct {
		Timestamp string `json:"timestamp"`
		Type      string `json:"type"`
		Payload   struct {
			Originator   string          `json:"originator"`
			Parent       string          `json:"parent_thread_id"`
			SessionID    string          `json:"session_id"`
			ThreadSource string          `json:"thread_source"`
			Source       json.RawMessage `json:"source"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &m) != nil || m.Type != "session_meta" {
		return Origin{}, false
	}
	o := Origin{
		desktop:    m.Payload.Originator == "Codex Desktop" || m.Payload.Originator == "codex_work_desktop" || m.Payload.Originator == appClient,
		persona:    m.Payload.Originator == appClient,
		cli:        m.Payload.Originator == "codex-tui" || m.Payload.Originator == "codex_cli_rs",
		originator: m.Payload.Originator,
	}
	if at, err := time.Parse(time.RFC3339Nano, m.Timestamp); err == nil && !at.IsZero() {
		o.started = &proto.SessionHierarchy{StartedAt: at.UTC()}
	}
	var source string
	if json.Unmarshal(m.Payload.Source, &source) != nil {
		source = "" // an object: a subagent
	}
	o.source = source
	o.exec = source == "exec" || m.Payload.Originator == "codex_exec" || strings.HasPrefix(m.Payload.Originator, "codex_sdk")
	o.userChat = o.desktop && source == "vscode" && m.Payload.ThreadSource == "user"
	o.agentCreated = m.Payload.ThreadSource == "agent_created_thread"
	var spawned string
	if parseSource != nil {
		spawned, o.guardian, o.sub = parseSource(m.Payload.Source)
	}
	o.parent = firstNonEmpty(m.Payload.Parent, spawned)
	o.sub = o.sub || o.parent != "" || source == "subagent" || m.Payload.ThreadSource == "subagent"
	if o.sub {
		o.root = m.Payload.SessionID
	}
	if o.sub || o.agentCreated || o.exec {
		if o.started != nil {
			o.started.AgentIntroduced = true
		} else {
			o.started = &proto.SessionHierarchy{AgentIntroduced: true}
		}
	}
	return o, true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// InteractiveClass reports whether classified origin facts describe a
// user-facing interactive thread rather than an exec/SDK run, subagent,
// guardian review or unattributed record.
func InteractiveClass(exec, sub, guardian bool, parent string, cli, desktop bool, originator, source string) bool {
	if exec || sub || guardian || parent != "" {
		return false
	}
	return cli || desktop || originator != "" || source == "cli" || source == "vscode"
}

// AppOriginClass reports the usual desktop safeguards: a desktop origin that
// is not an exec run, subagent, spawned child or guardian review.
func AppOriginClass(desktop, exec, sub, guardian bool, parent string) bool {
	return desktop && !exec && !sub && parent == "" && !guardian
}

// SharedStampClass reports a shared app-server stamped with the assistant
// client name on a non-subagent vscode source (#10438).
func SharedStampClass(originator, source, client string, sub bool) bool {
	return originator == client && source == "vscode" && !sub
}

// AppThreadOrigin classifies an App database row's provenance without opening
// its rollout. It ports node's codexAppThread.computeOrigin: the row source is
// the rollout session_meta source, a plain string ("vscode", "exec") or a
// subagent object. It names neither root nor start time.
func AppThreadOrigin(t AppThread) Origin {
	return appThreadCodexOrigin(t)
}

// origin keeps the moved bodies' lowercase codexOrigin surface for an App row.
func (t AppThread) origin() codexOrigin { return appThreadCodexOrigin(t) }

func appThreadCodexOrigin(t AppThread) codexOrigin {
	threadSource := strings.TrimSpace(t.threadSource)
	source := strings.TrimSpace(t.source)
	o := codexOrigin{
		desktop:      true,
		agentCreated: threadSource == "agent_created_thread",
		exec:         source == "exec" || t.originator == "codex_exec" || strings.HasPrefix(t.originator, "codex_sdk"),
		sub:          threadSource == "subagent",
	}
	if !strings.HasPrefix(source, "{") {
		o.sub = o.sub || source == "subagent"
		return o
	}
	var sub bool
	o.parent, o.guardian, sub = CodexSourceObject(json.RawMessage(source))
	o.sub = o.sub || sub
	return o
}

// The model and effort a chat of the Codex App runs its next turn with, changed from the phone (#5575) as with the
// App's own picker: the window that owns the chat is asked over the App's bus (codex_desktop.go) to update the thread's
// settings for its next turn (thread-follower-update-thread-settings), so a running turn goes on as it was, and the
// App's picker shows the new model and effort too. The change counts once the window's read-model-settings shows it.
//
// The levels offered are what the chat's model takes on the App's own codex (model/list), as for a thread on an
// app-server (codex_effort.go); the phone's choice is shown until a turn starts after it, whose record then tells.

// codexThreadSettings is the threadSettings object of
// thread-follower-update-thread-settings. Empty fields are omitted exactly as
// the conditional map writes were.
type codexThreadSettings struct {
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

type codexUpdateSettingsParams struct {
	ConversationID string              `json:"conversationId"`
	ThreadSettings codexThreadSettings `json:"threadSettings"`
}

type codexConversationParams struct {
	ConversationID string `json:"conversationId"`
}

// CodexDesktopEffortRow lets the phone change the model and effort of a chat of the Codex App (SetCodexDesktopSettings)
// as on a thread of an app-server (codexEffortRow): capabilities.model, the levels its model takes, which the apps take
// for effort without capabilities.modes (that would offer the permission mode too), and the model / effort its next turn
// runs with — the phone's choice until a turn starts after it, else what the rollout's last turn ran with (m: its meta),
// else what the App's database keeps for the chat (#6501).
func (n *Driver) CodexDesktopEffortRow(s *proto.Session, src Source, m QuickMeta) {
	n.CodexDesktopEffortRowIn(s, src, m, nil)
}

func (n *Driver) CodexDesktopEffortRowIn(s *proto.Session, src Source, m QuickMeta, pass *CodexListPass) {
	if s.Capabilities != nil {
		s.Capabilities.Model = proto.Bool(true)
	}
	app := pass.AppThreads(src.home)[src.thread]
	if s.Model == "" {
		s.Model = app.model
	}
	p := n.codexAppPickOf(s.SessionID)
	if p != nil && p.model != "" && p.modelAt.After(m.modelAt) {
		s.Model = p.model
	}
	model := firstNonEmpty(s.Model, m.model)
	levels := codexEffortLevels
	if meta, found := n.appModelMeta(src.home, model); found {
		levels = meta.levels
	}
	if len(levels) == 0 {
		s.Efforts, s.Effort = nil, ""
		return
	}
	effort := firstNonEmpty(m.effort, app.effort)
	if p != nil && p.hasEffort && p.effortAt.After(m.effortAt) {
		effort = p.effort
	}
	s.Efforts, s.Effort = levels, effort
}

func (n *Driver) codexAppPickOf(id string) *AppPick {
	if n.h == nil {
		return nil
	}
	p, ok := n.h.CodexAppPick(id)
	if !ok {
		return nil
	}
	return &p
}

// CodexAppPickOf is the exported entry returning the node-facing AppPick DTO.
func (n *Driver) CodexAppPickOf(id string) (AppPick, bool) {
	if n.h == nil {
		return AppPick{}, false
	}
	return n.h.CodexAppPick(id)
}

func (n *Driver) setCodexAppPick(id, model string, setModel bool, effort string, setEffort, dropEmptyEffort bool) {
	if n.h == nil {
		return
	}
	n.h.ModifyCodexAppPick(id, func(cur AppPick) AppPick {
		now := time.Now()
		next := cur
		if setModel {
			next.model, next.modelAt = model, now
		}
		if setEffort {
			next.effort, next.hasEffort, next.effortAt = effort, true, now
		} else if dropEmptyEffort && next.hasEffort && next.effort == "" {
			next.hasEffort, next.effortAt = false, time.Time{}
		}
		return next
	})
}

// CodexDesktopModes is session.modes for a chat of the Codex App: its model and effort. Permission modes remain the
// App's to change.
func (n *Driver) CodexDesktopModes(ctx context.Context, id string, src Source, model, mode, effort string) error {
	if mode != "" {
		return fmt.Errorf("Codex 的会话在手机上只能改思考强度和模型，权限模式要在电脑上改")
	}
	model, effort = strings.TrimSpace(model), strings.TrimSpace(effort)
	if model == "" && effort == "" {
		return nil
	}
	if _, _, err := n.codexOwner(id); err == nil {
		return refusal("codex_read_only", "这个会话没有终端或启动器控制能力，请在原 app-server 中操作", nil)
	} else if !errors.Is(err, errCodexNoOwner) {
		return refusal("codex_read_only", err.Error(), nil)
	}
	var pending DesktopPending
	if n.state != nil {
		if err := n.state.Loaded(ctx); err != nil {
			return err
		}
		pending, _ = n.state.Get(id)
	}
	wantedEffort := cmp.Or(effort, pending.desktopPendingEffort)
	if model != "" && effort == "" && pending.desktopPendingEffort != "" {
		if meta, known := n.appModelMeta(src.home, model); known && !slices.Contains(meta.levels, pending.desktopPendingEffort) {
			// Changing the model supersedes an initial effort that the new model cannot use, just as a normal model
			// change reconciles the current effort. The UI may choose its new effort in a subsequent request.
			wantedEffort = reconcileCodexEffort(meta)
		}
	}
	// A partial change also resolves the rest of the original setup before acknowledging it. Otherwise the first
	// message could replay older settings or reconcile its effort against a model the change never read back.
	if err := n.SetCodexDesktopSettings(ctx, id, src,
		cmp.Or(model, pending.desktopPendingModel), wantedEffort); err != nil {
		return err
	}
	if n.state != nil && (pending.desktopPendingModel != "" || pending.desktopPendingEffort != "") {
		n.state.Update(id, func(cur *DesktopPending) bool {
			if cur.desktopPendingModel != pending.desktopPendingModel || cur.desktopPendingEffort != pending.desktopPendingEffort {
				return false
			}
			cur.desktopPendingModel, cur.desktopPendingEffort = "", ""
			return true
		})
	}
	return nil
}

// SetCodexDesktopSettings sets the model and/or effort of the next turn of a chat of the Codex App, in the App window
// that owns it (the App is asked to open it first, as for a message). It is set once the window reads it back; the
// running turn, if any, goes on with its own.
func (n *Driver) SetCodexDesktopSettings(ctx context.Context, id string, src Source, model, effort string) error {
	model, effort = strings.TrimSpace(model), strings.TrimSpace(effort)
	if model == "" && effort == "" {
		return nil
	}
	if !CodexDesktopBusAvailable(src.home) {
		return CodexDesktopUnavailable(ctx)
	}
	if model != "" && !proto.ValidModelID(model) {
		return fmt.Errorf("invalid model %q", model)
	}
	m := n.metaOf(id)
	app := CodexAppThreads(src.home)[src.thread]
	prev := n.codexAppPickOf(id)
	curModel := firstNonEmpty(m.model, app.model)
	if prev != nil && prev.model != "" && prev.modelAt.After(m.modelAt) {
		curModel = prev.model
	}
	curEffort := firstNonEmpty(m.effort, app.effort)
	clearedByPick := false
	if prev != nil && prev.hasEffort && prev.effortAt.After(m.effortAt) {
		curEffort = prev.effort
		clearedByPick = prev.effort == ""
	}
	targetModel := cmp.Or(model, curModel)

	sendEffort := effort
	hasSendEffort := effort != ""
	clearPickedEffort := false
	if effort != "" {
		levels := codexEffortLevels
		if meta, found := n.appModelMeta(src.home, targetModel); found {
			levels = meta.levels
		}
		if len(levels) == 0 {
			return fmt.Errorf("这个会话的模型不支持设置思考强度")
		}
		if !slices.Contains(levels, effort) {
			return fmt.Errorf("这个会话的模型不支持思考强度 %s（可选：%s）", effort, strings.Join(levels, " / "))
		}
	} else if meta, known := n.appModelMeta(src.home, model); known {
		if len(meta.levels) == 0 {
			clearPickedEffort = true
		} else if clearedByPick || (curEffort != "" && !slices.Contains(meta.levels, curEffort)) {
			sendEffort = reconcileCodexEffort(meta)
			hasSendEffort = sendEffort != ""
		}
	}

	ts := codexThreadSettings{}
	if model != "" {
		ts.Model = model
	}
	if hasSendEffort {
		ts.Effort = sendEffort
	}

	what := "思考强度"
	if model != "" {
		what = "模型"
	}
	ctx, cancel := context.WithTimeout(ctx, codexDesktopTimeout)
	defer cancel()
	c, err := dialCodexDesktop(ctx, src.home)
	if err != nil {
		return CodexDesktopUnavailable(ctx)
	}
	defer c.close()
	owner, err := c.loadedOwner(ctx, src.thread)
	if err != nil {
		return err
	}
	f, err := c.request("thread-follower-update-thread-settings", codexUpdateSettingsParams{ConversationID: src.thread, ThreadSettings: ts}, owner.HandledByClient)
	if err != nil {
		if f.Type == "response" { // the window answered: it did not take it
			return refusal("codex_refused", what+"没有改成：Codex App 回复「"+f.Error+"」", nil)
		}
		return fmt.Errorf("%s可能没有改成：和电脑上的 Codex App 断开了（%v），会话里显示的是它现在的设置", what, err)
	}
	var updated struct {
		Applied bool `json:"applied"`
	}
	if json.Unmarshal(f.Result, &updated) != nil || !updated.Applied {
		return refusal("codex_refused", "Codex App 没有接受这个"+what, nil)
	}
	f, err = c.request("thread-follower-read-model-settings", codexConversationParams{ConversationID: src.thread}, owner.HandledByClient)
	var read struct {
		Settings *struct {
			Model           *string `json:"model"`
			ReasoningEffort *string `json:"reasoningEffort"`
		} `json:"settings"`
	}
	if err != nil || json.Unmarshal(f.Result, &read) != nil || read.Settings == nil {
		return fmt.Errorf("%s可能没有改成：Codex App 没有读回设置", what)
	}
	if model != "" && (read.Settings.Model == nil || *read.Settings.Model != model) {
		return fmt.Errorf("模型可能没有改成：Codex App 读回的模型不是 %s", model)
	}
	if hasSendEffort && (read.Settings.ReasoningEffort == nil || *read.Settings.ReasoningEffort != sendEffort) {
		return fmt.Errorf("思考强度可能没有改成：Codex App 读回的设置不是 %s", sendEffort)
	}
	switch {
	case clearPickedEffort:
		n.setCodexAppPick(id, model, model != "", "", true, false)
	case hasSendEffort:
		n.setCodexAppPick(id, model, model != "", sendEffort, true, false)
	case read.Settings.ReasoningEffort != nil && strings.TrimSpace(*read.Settings.ReasoningEffort) != "":
		n.setCodexAppPick(id, model, model != "", strings.TrimSpace(*read.Settings.ReasoningEffort), true, false)
	default:
		n.setCodexAppPick(id, model, model != "", "", false, clearedByPick)
	}
	n.notifyCodex()
	return nil
}

// codexReplyText builds the reply envelope Codex's own clients send for a
// card's questions. It ports node's codexReplyText over the typed card DTO.
func codexReplyText(card *QuestionCard, r proto.Resolution) (string, error) {
	ask := &codexask.ReplyAsk{CallID: card.ask.CallID}
	for _, q := range card.ask.Questions {
		ask.Questions = append(ask.Questions, codexask.ReplyQuestion{Index: q.index, Question: q.question})
	}
	return codexask.ReplyText(ask, r)
}

// hasCodexQuestion reports whether one of the open asks is this card's exact
// occurrence (call id and time). It ports node's hasCodexQuestion.
func hasCodexQuestion(open []CodexAsk, card *QuestionCard) bool {
	occurrences := make([]codexask.QuestionOccurrence, len(open))
	for i, ask := range open {
		occurrences[i] = codexask.QuestionOccurrence{CallID: ask.callID, At: ask.at}
	}
	return codexask.HasQuestion(occurrences, card.ask.CallID, card.ask.At)
}

// A desktop transport receipt can mean only that the App queued the input. The
// reply to this exact question appearing in its own transcript confirms delivery.
func (n *Driver) CodexReplyDesktop(ctx context.Context, session string, card *QuestionCard, r proto.Resolution, canWait, allowNative bool) error {
	msg, err := codexReplyText(card, r)
	if err != nil {
		return err
	}
	src := *card.desktop
	row, knownRow := n.lastCodexRow(session)
	if !knownRow || !n.nativeQuestionVisible(row, n.ownPersonaOf) || row.IsSubagent || row.ParentThreadID != "" || row.Capabilities == nil || !row.Capabilities.AnswerQuestions {
		return refusal("codex_read_only", "This session cannot answer native questions.", nil)
	}
	c, owner, ownerErr := n.codexOwner(session)
	if c != nil && owner.parent != "" {
		return refusal("codex_read_only", "This question has no unambiguous writable owner.", nil)
	}
	if n.desktopQuestionUnavailable(session) {
		if canWait {
			return codexAnswerWaiting("The question source is temporarily unavailable.", "transcript_unavailable")
		}
		return refusal("codex_read_only", "This question has no unambiguous writable owner.", nil)
	}
	if n.codexBlocked(session) || ownerErr != nil && !errors.Is(ownerErr, errCodexNoOwner) {
		if canWait {
			return codexAnswerWaiting("The question has no unambiguous writable owner right now.", "protocol_unavailable")
		}
		return refusal("codex_read_only", "This question has no unambiguous writable owner.", nil)
	}
	if c == nil && (!ChatEligible(src) || !CodexDesktopAvailable(src.home)) {
		if canWait {
			return codexAnswerWaiting("The Codex App is unavailable.", "protocol_unavailable")
		}
		return CodexDesktopUnavailable(ctx)
	}
	path := src.path
	if path == "" {
		path = n.codexAppHistoryFile(src)
	}
	tail := n.cx.tail(session, path)
	if tail == nil {
		return codexAnswerWaiting("The conversation record is unavailable.", "transcript_unavailable")
	}

	// The session typing lock serializes receipt watchers. The desktop send lock
	// is needed only through submission, so other sends can proceed while we wait.
	tail.Lock()
	readable := tail.Read()
	open := hasCodexQuestion(tail.OpenQuestions(), card)
	tail.ExpectReply(msg)
	tail.Unlock()
	defer func() {
		tail.Lock()
		tail.ExpectReply("")
		tail.Unlock()
	}()
	if !readable {
		return codexAnswerWaiting("The conversation record is unavailable.", "transcript_unavailable")
	}
	if !open {
		return refusal(screen.PromptChanged, "Codex is no longer waiting for this answer.", nil)
	}

	t := DesktopQueue.ThreadFor(src)
	// All transport retries of this occurrence carry the same client message ID.
	ctx = n.withSendTrace(ctx, fmt.Sprintf("%s-%d", card.ix.ID, card.ix.CreatedAt.UnixNano()))
	err = n.submitDesktopQuestion(ctx, session, t, card, msg, canWait, allowNative)
	if err != nil && !maybeDelivered(err) {
		return err
	}

	// This stays bounded even for older managers that give the node no deadline.
	wait, cancel := context.WithTimeout(ctx, codexConfirm)
	defer cancel()
	tick := time.NewTicker(codexPoll)
	defer tick.Stop()
	for {
		// Chats migrated out of the rollout are observed through the projected history.
		if src.path == "" {
			_ = n.refreshCodexAppHistory(session)
		}
		tail.Lock()
		read := tail.Read()
		seen := tail.ReplySeen()
		stillOpen := hasCodexQuestion(tail.OpenQuestions(), card)
		tail.Unlock()
		if read && seen {
			return nil
		}
		if read && !stillOpen {
			return refusal(proto.CodexAnswerGone, "This question closed without the selected answer.", nil)
		}
		select {
		case <-wait.Done():
			return uncertain(errors.New("Codex did not confirm the selected answer in this conversation."))
		case <-tick.C:
		}
	}
}

func (n *Driver) submitDesktopQuestion(ctx context.Context, session string, t *Thread, card *QuestionCard, msg string, canWait, allowNative bool) error {
	t.send.Lock()
	defer t.send.Unlock()
	src := *card.desktop
	working, mark := n.codexDesktopTurnState(ctx, src)
	// A follower start on a running turn may deliver twice. Only steer a pinned
	// live owner. Otherwise the manager retains the first answer until idle.
	var owner codexRemote
	var turn string
	if allowNative {
		if c, thread, err := n.codexOwner(session); err == nil && c != nil && c.HasWire() && thread.parent == "" {
			owner = c
			turn, _ = n.codexTurnStateForSendNow(ctx, c, thread)
		}
	}
	if len(t.held) != 0 || t.recentlyStarted(mark) || (working && turn == "") {
		if canWait {
			return codexAnswerWaiting("Waiting for the Codex App to receive this answer.", "native_unavailable")
		}
		return refusal("codex_busy", "Codex is still working. Wait for this turn to finish, then answer again.", nil)
	}
	// Re-read after acquiring the send lock and before writing. The owner might
	// have answered locally, or just some questions in a multi-question card.
	for _, current := range n.codexCardsNow(ctx, session) {
		if current.ix.ID != card.ix.ID || !current.ix.CreatedAt.Equal(card.ix.CreatedAt) {
			continue
		}
		if current.ix.QuestionSourceUnavailable || n.codexBlocked(session) {
			return codexAnswerWaiting("The writer changed.", "protocol_unavailable")
		}
		c, thread, routeErr := n.codexOwner(session)
		if routeErr != nil && !errors.Is(routeErr, errCodexNoOwner) || c != nil && thread.parent != "" || turn != "" && c != owner {
			return codexAnswerWaiting("The writer changed.", "protocol_unavailable")
		}
		method := "turn/steer"
		messageID := n.sendTrace(ctx)
		params := codexQuestionSteerParams{
			ThreadID:            src.thread,
			Input:               SteerInput(msg),
			ClientUserMessageID: messageID,
		}
		if turn != "" {
			params.ExpectedTurnID = turn
		} else if c != nil && allowNative {
			if c != owner || (thread.status != proto.StatusIdle && thread.status != proto.StatusDone) {
				return codexAnswerWaiting("Waiting for the current Codex turn.", "native_unavailable")
			}
			// Start on this same, verified idle owner. General chat sending may
			// switch to a follower or enqueue if the owner changes.
			method = "turn/start"
		} else {
			if !ChatEligible(src) || !CodexDesktopAvailable(src.home) {
				return codexAnswerWaiting("No desktop writer is available.", "protocol_unavailable")
			}
			return t.start(ctx, n, []Message{{text: msg}}, mark)
		}
		err := owner.WireCall(ctx, method, params, nil)
		if err != nil {
			var rejected *codexError
			if errors.As(err, &rejected) && (rejected.Code == -32601 || rejected.Code == -32602) {
				return codexAnswerWaiting("The active Codex turn declined the request.", "protocol_unavailable")
			}
			return uncertain(err)
		}
		return nil
	}
	return refusal(screen.PromptChanged, "Codex is no longer waiting for this answer.", nil)
}
