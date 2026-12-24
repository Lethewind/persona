package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Guest conversations (the hub's assistant/guest.go, docs/assistant/assistant.md ("Guest conversations")): an assistant conversation that
// answers someone else for the user. It runs on Claude Code (no other agent or runtime), never in the warm spare, and its
// process has no built-in tools (--tools "") and none of the owner's Claude Code setup (guestSettingArgs,
// guestSettingsFile: no user settings, CLAUDE.md or AGENTS.md files, rules or auto memory). It loads only Persona's MCP
// server (strict MCP config, no user's or extensions' servers), and only its own tools. The hub lists and runs only those
// for it and gives it no live snapshot; the tools it has are kept in its sessionState.Guest.

// Guest tool bounds and admission rules live in the node-free
// sessionexec/assistant core (W9-D5).
const maxMeetingGuestTools = assistant.GuestMaxMeetingTools

// meetingGuestDefaultBuiltinTools is the default read-only web search built-in exposed to Claude Code meeting
// rooms; WebFetch is added only when the hub explicitly grants guest.web_read=true.
// Local filesystem, shell, edit, agent, and skill tools remain stripped.
const (
	meetingGuestDefaultBuiltinTools = assistant.MeetingGuestDefaultBuiltinTools
	meetingGuestWebReadBuiltinTools = assistant.MeetingGuestWebReadBuiltinTools
)

var guestToolName = assistant.GuestToolNamePattern

// checkGuestToolsForKind validates tools against kind's tool-count limit (maxMeetingGuestTools for meeting
// rooms, the ordinary guest limit for all other guest kinds) and checks that every entry is a plain identifier
// (they go into --allowedTools).
func checkGuestToolsForKind(kind string, tools []string) error {
	return assistant.CheckGuestToolsForKind(kind, tools)
}

// guestParams is assistant.send's guest: the tools of Persona's it may use, its kind ("" an extension's,
// guestMeeting a meeting's room), and for meeting rooms whether read-only web built-ins are enabled.
type guestParams struct {
	Tools   []string `json:"tools"`
	Kind    string   `json:"kind,omitempty"`
	WebRead *bool    `json:"web_read,omitempty"`
}

// guestRuntimePolicy is the engine-agnostic isolation contract forwarded to an attested runtime advertising
// caps.guest_isolation on session.start and session.send (#20011).
type guestRuntimePolicy struct {
	Kind              string   `json:"kind,omitempty"`
	Tools             []string `json:"tools"`
	Cwd               string   `json:"cwd"`
	StripBuiltinTools bool     `json:"strip_builtin_tools"`
	IsolateOwnerSetup bool     `json:"isolate_owner_setup"`
}

// guestMeeting is the kind of a meeting's room conversation (docs/assistant/meeting-minutes.md "The room
// conversation"): its own directory below the guest-meeting state directory, and, as every guest, nothing of the
// owner's Claude Code setup in any of its processes (guestSettingArgs).
const guestMeeting = assistant.GuestMeeting

// guestVisitor is the runtime guest_policy.kind used to isolate a visitor session on a caps.guest_isolation runtime.
const guestVisitor = assistant.GuestVisitor

// guestVisitorAgentRoom marks beginGuestStart tokens issued for a visitor-spawned Agent (session.start) so
// attestSessionGuest persists Visitor=true without setting RuntimeAssistant=true.
const guestVisitorAgentRoom = "visitor_agent"

// guestRuntimeKind returns the non-empty kind sent in guest_policy and registered with beginGuestStart.
// Call validateGuestRuntimePolicy before defaulting so meeting-room kind mismatches still fail closed.
func guestRuntimeKind(kind string) string {
	return assistant.GuestRuntimeKind(kind)
}

// withGuest marks ctx's assistant.send as starting a guest conversation with tools.
func withGuest(ctx context.Context, tools []string) context.Context {
	return withGuestKind(ctx, tools, "")
}

// withGuestKind is withGuest for a guest of kind.
func withGuestKind(ctx context.Context, tools []string, kind string) context.Context {
	return withGuestSpec(ctx, tools, kind, nil)
}

// withGuestSpec is withGuestKind with an explicit optional web_read setting (honored for guestMeeting only).
func withGuestSpec(ctx context.Context, tools []string, kind string, webRead *bool) context.Context {
	return nodekit.WithGuestSpec(ctx, tools, kind, webRead)
}

func guestFrom(ctx context.Context) []string   { return nodekit.GuestToolsFrom(ctx) }
func guestKindFrom(ctx context.Context) string { return nodekit.GuestKindFrom(ctx) }
func guestWebReadFrom(ctx context.Context) *bool {
	return nodekit.GuestWebReadFrom(ctx)
}

func meetingWebReadAllowed(kind string, webRead *bool) bool {
	return assistant.MeetingWebReadAllowed(kind, webRead)
}

type newIDKey struct{}

// withNewID asks ctx's assistant.send for a new conversation to start it under id (new_session_id).
func withNewID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, newIDKey{}, id)
}

func newIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(newIDKey{}).(string)
	return id
}

// knowsConversation: the node has conversation id already (a process, or its transcript): a start under it is that
// conversation, not a second one. A state alone is not: a guest's is written before its first process starts, and
// one that failed to start left nothing to resume; its start asked again starts it.
func (n *Node) knowsConversation(id string) bool {
	return n.localSessionProc(id) != nil || n.transcriptPath(id) != ""
}

func (n *Node) localSessionProc(id string) *assistantProc {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.processes.Session(id)
}

// errGuestAgent refuses a guest conversation anything but Claude Code on the CLI.
var errGuestAgent = errors.New("a guest conversation runs on Claude Code only (its built-in tools can be taken away there)")

// assistantGuestPrepare makes a guest conversation's directory and writes only its instructions there. A meeting's
// room (kind meeting) gets a directory of its own below the guest-meeting state directory; the answer then says the
// node starts rooms ("kind", "start_ids": a start under a given session id), which a hub needs before it opens one:
// an older node answers neither.
func (n *Node) assistantGuestPrepare(params json.RawMessage) (any, error) {
	relDir, claudeMD, kind, err := nodekit.ParseGuestPrepare(params, guestMeeting, meetingRoomDir)
	if err != nil || filepath.IsAbs(relDir) {
		return nil, cmp.Or(err, errors.New("bad guest dir"))
	}
	dir, err := n.preparedDir(relDir)
	if err != nil {
		return nil, err
	}
	if n.isOwnerAssistantOrSpacePath(dir) {
		return nil, errors.New("bad guest dir")
	}
	if err := nodekit.WriteGuestInstructions(dir, claudeMD); err != nil {
		return nil, err
	}
	return nodekit.GuestPrepareReply(dir, kind, guestMeeting, maxMeetingGuestTools), nil
}

// meetingRoomDir: rel names one room's directory, guest-meeting/<recording id> (in either spelling of the state
// directory). The pure rule lives in sessionexec/assistant.
func meetingRoomDir(rel string) bool {
	return assistant.MeetingRoomDir(rel)
}

var uuidRe = assistant.UUIDPattern

// assistantGuestDelete removes a meeting's room (assistant.guest_delete {dir, session_id}, at its transcript's cut or
// with its recording): its process, its transcript and every file saved for it in its directory. Only a room's: the
// session must be a meeting guest of this node, or (its state gone) have its transcript under the room's directory's
// project; anything else is refused. Removing what is gone already is not an error.
func (n *Node) assistantGuestDelete(params json.RawMessage) (any, error) {
	return n.assistantGuestDeleteCtx(context.Background(), params)
}

func (n *Node) assistantGuestDeleteCtx(ctx context.Context, params json.RawMessage) (any, error) {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return nil, err
	}
	rawDir, sessionID, err := nodekit.ParseGuestDelete(params, meetingRoomDir, validID, runtimeSessionID)
	if err != nil {
		return nil, err
	}
	dir := n.assistantDirOf(rawDir)
	isRuntime := runtimeSessionID(sessionID)
	transcript := ""
	if !isRuntime {
		transcript = n.transcriptPath(sessionID)
	}
	var st sessionState
	var known bool
	var revokedInfo func() (string, string, bool)
	if n.state != nil {
		st, known = n.state.get(sessionID)
		revokedInfo = func() (string, string, bool) { return n.state.revokedGuestInfo(sessionID) }
	}
	var listedInfo func() (string, bool, bool)
	if n.runtimes != nil {
		listedInfo = func() (string, bool, bool) {
			if row, _, hasRow := n.runtimes.rowOf(sessionID); hasRow {
				return row.Cwd, true, true
			}
			h, _, _ := n.runtimes.belongs(sessionID)
			return "", false, h != nil
		}
	}
	listedMatched, listedRowCwd, revokedMatched, err := nodekit.CheckGuestDeleteRoom(dir, guestMeeting, transcript, claudeProjectName(dir), isRuntime, known, n.roomState(st), st.Cwd, revokedInfo, listedInfo, foldGuestPath)
	if err != nil {
		return nil, err
	}
	// Claude Code writes its last lines into the transcript as it exits (the last prompt, its costs): removed before
	// then, the file came back with the owner's last question in it (#4665). One still running is asked again.
	n.cancelAssistantRecovery(sessionID)
	if isRuntime {
		if known || listedMatched || revokedMatched {
			if n.state != nil {
				n.state.revokeGuestWithCwd(sessionID, guestMeeting, cmp.Or(st.Cwd, listedRowCwd, dir))
			}
			if n.runtimes != nil {
				n.runtimes.revokeGuestStartsForSession(nil, sessionID)
				h, _, _ := n.runtimes.belongs(sessionID)
				n.closeUnattestedRuntimeSession(context.Background(), h, sessionID)
			}
		}
	} else {
		if p := n.takeAssistant(sessionID); p != nil && stopAndWait([]*assistantProc{p}) > 0 {
			return nil, errors.New("the room's process is still running")
		}
		if err := nodekit.RemoveClaudeTranscriptFiles(transcript, sessionID); err != nil {
			return nil, err
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	return map[string]any{"deleted": true}, nil
}

// claudeProjectName is the name Claude Code gives the projects folder of the conversations run in dir.
func claudeProjectName(dir string) string {
	return assistant.ClaudeProjectName(dir)
}

// guestKindOf is conversation id's guest kind ("" for none or an extension's guest).
func (n *Node) guestKindOf(id string) string {
	if id == "" || n.state == nil {
		return ""
	}
	st, _ := n.state.get(id)
	if n.roomState(st) {
		return guestMeeting
	}
	return st.GuestKind
}

// roomState: st is a meeting's room: its kind says so, or, a record that lost its kind (kept by a manager that did not
// store it), its directory is a room's.
func (n *Node) roomState(st sessionState) bool {
	return n.roomStateIn(st, nil)
}

func (n *Node) roomStateIn(st sessionState, pass *codexListPass) bool {
	return st.GuestKind == guestMeeting ||
		(st.GuestKind == "" || st.GuestKind == "revoked") && pass.guestDirs().room(n, st.Cwd)
}

// guestSessionInfo inspects session id (and optional fallback cwd from a runtime row) to decide whether it is a
// guest/meeting-room session and return its canonicalized policy inputs without panicking when n.state == nil.
func (n *Node) guestSessionInfo(id, fallbackCwd string) (isGuest, isRoom bool, kind string, tools []string, cwd string) {
	return n.guestSessionInfoLookup(id, fallbackCwd, true, nil)
}

func (n *Node) guestSessionInfoFast(id, fallbackCwd string) (isGuest, isRoom bool, kind string, tools []string, cwd string) {
	return n.guestSessionInfoLookup(id, fallbackCwd, false, nil)
}

// awaitStateLoaded waits for initial hub state loading to finish before evaluating guest/assistant identity
// on mutating or tool-serving RPCs. If the initial hub state load failed and reloadState is retrying, it fails
// closed until stateReady closes rather than proceeding with empty session state.
func (n *Node) awaitStateLoaded(ctx context.Context) error {
	if n == nil || n.state == nil {
		return nil
	}
	if n.state.isLoading() {
		if err := n.state.loaded(ctx); err != nil {
			return err
		}
	}
	return nodekit.AwaitStateChannels(ctx, n.stateReady, n.stateMissed)
}

// checkAgentVisitor applies the same ownership checks on dispatch and at
// the runtime boundary. A guest or meeting room cannot become an Agent.
func (n *Node) checkAgentVisitor(ctx context.Context, resume, given, cwd string, marked bool) (bool, error) {
	if resume != "" || given != "" || marked {
		if err := n.awaitStateLoaded(ctx); err != nil {
			return false, err
		}
	}
	if marked && (n.state == nil || resume != "" && !n.isVisitorSession(resume)) {
		return false, nodekit.ErrVisitorMismatch
	}
	if marked && resume == "" && given != "" {
		if st, ok := n.state.get(given); ok && (!st.Visitor || nodekit.VisitorBinding(ctx) != "") {
			return false, nodekit.ErrVisitorMismatch
		}
	}
	for _, id := range []string{resume, given} {
		if guest, room, _, _, _ := n.guestSessionInfo(id, cwd); guest {
			if room {
				return false, errRoomRecord
			}
			return false, errGuestAgent
		}
		if given == "" {
			break
		}
	}
	return resume == "" && marked || n.isVisitorSession(resume) || n.isVisitorSession(given), nil
}

// guestDirMemo keeps guest-directory answers by working directory and root spellings by kind for one list pass.
// A nil memo uses current filesystem results.
type guestDirMemo struct {
	pass *codexListPass
	seen map[guestDirKey]bool
	memo assistant.GuestDirMemo
}

type guestDirKey struct{ name, cwd string }

func (m *guestDirMemo) room(n *Node, cwd string) bool {
	return m.of(n, "guest-meeting", cwd, meetingRoomCwdIn)
}

func (m *guestDirMemo) ext(n *Node, cwd string) bool {
	return m.of(n, "guest", cwd, extensionGuestDir)
}

// of runs the full check only when cwd could be under a guest root, with links resolved on either side.
func (m *guestDirMemo) of(n *Node, name, cwd string, check func(string, []string, *codexListPass) bool) bool {
	cwd = proto.ExpandHome(strings.TrimSpace(cwd), n.home)
	if cwd == "" {
		return false
	}
	var pass *codexListPass
	var inner *assistant.GuestDirMemo
	if m != nil {
		if v, ok := m.seen[guestDirKey{name, cwd}]; ok {
			return v
		}
		pass, inner = m.pass, &m.memo
	}
	v := inner.Match(name, cwd, pass.ownPersona(n).dirs, guestPathResolver(pass), identity.NodePath, func(c string, bases []string) bool { return check(c, bases, pass) })
	if m != nil {
		m.seen[guestDirKey{name, cwd}] = v
	}
	return v
}

func (n *Node) guestSessionInfoLookup(id, fallbackCwd string, lookDisk bool, pass *codexListPass) (isGuest, isRoom bool, kind string, tools []string, cwd string) {
	dirs := pass.guestDirs()
	origID := id
	if parent, _, ok := strings.Cut(id, subagentSep); ok {
		id = parent
	}
	var revokedKind func(string) (string, bool)
	var stateOf func(string) (string, string, []string, bool, bool)
	var hasRoomID func(string) (string, string, bool)
	if n.state != nil {
		revokedKind = n.state.revokedGuestKind
		stateOf = func(sid string) (string, string, []string, bool, bool) {
			st, ok := n.state.get(sid)
			return st.Cwd, st.GuestKind, st.Guest, n.roomStateIn(st, pass), ok
		}
		hasRoomID = func(sid string) (string, string, bool) {
			rv, ok := n.state.hasGuestRoomID(sid)
			return rv.GuestKind, rv.Cwd, ok
		}
	}
	var runtimeCwd, runtimeTranscript func(string) string
	if n.runtimes != nil {
		runtimeCwd = func(sid string) string {
			if row, _, ok := n.runtimes.rowOf(sid); ok {
				return row.Cwd
			}
			return ""
		}
		runtimeTranscript = n.runtimes.transcriptOf
	}
	return assistant.ResolveGuestSessionInfo(id, origID, fallbackCwd, revokedKind, stateOf, runtimeCwd, hasRoomID, runtimeTranscript,
		func(c string) bool { return dirs.room(n, c) },
		func(c string) bool { return dirs.ext(n, c) },
		func(tid string) (bool, bool) {
			if !validID(tid) {
				return false, false
			}
			return n.guestTranscriptPathIn(n.claudeTranscript(tid, lookDisk), pass)
		})
}

func (n *Node) validateGuestRuntimePolicy(isRoom bool, kind string, tools []string, cwd string) error {
	if !assistant.ValidateGuestRuntimePolicy(isRoom, kind, tools, cwd, n.isOwnerAssistantOrSpacePath) {
		if isRoom {
			return errRoomRecord
		}
		return errGuestAgent
	}
	return nil
}

func guestPathCaseFold() bool {
	return assistant.GuestPathFold()
}

func foldGuestPath(p string) string {
	return assistant.FoldGuestPath(p)
}

func guestPathCandidates(p string) []string {
	return guestPathCandidatesIn(p, nil)
}

func guestPathResolver(pass *codexListPass) assistant.PathResolver {
	if pass == nil {
		return assistant.DefaultPathResolver()
	}
	return assistant.PathResolver{
		DiskCase: func(path string) string { return workspaceDiskCaseIn(path, pass) },
		RealPath: pass.realPath,
	}
}

func guestPathCandidatesIn(p string, pass *codexListPass) []string {
	return assistant.GuestPathCandidates(p, guestPathResolver(pass))
}

// isOwnerAssistantOrSpacePath reports whether cwd (or any of its ancestors, before or after symlink/case resolution) is an
// owner assistant directory, multi-manager assistant directory, or space/track directory.
func (n *Node) isOwnerAssistantOrSpacePath(cwd string) bool {
	trackMap := identity.TrackDirs()
	tracks := make([]string, 0, len(trackMap))
	for td := range trackMap {
		tracks = append(tracks, td)
	}
	return assistant.IsOwnerAssistantOrSpacePath(cwd, tracks, n.ownPersonaOf().dirs, identity.SpaceHealth, func(dir string) bool {
		return identity.IsAssistantDir(dir) || identity.InSpace(dir)
	}, realPath, guestPathResolver(nil))
}

// isInsideOwnerAssistantDir reports whether cwd is equal to or nested inside one of this node's owner assistant or
// space directories (never matching guest or guest-meeting directories).
func (n *Node) isInsideOwnerAssistantDir(cwd string) bool {
	return assistant.IsInsideOwnerAssistantDir(cwd, n.ownPersonaOf().dirs, identity.SpaceHealth, guestPathResolver(nil))
}

func pathEqualOrUnder(candidate, target string) bool {
	return assistant.PathEqualOrUnder(candidate, target)
}

// guestRootSpellings are the name directory of each state root in dirs, as given and with its links resolved.
func guestRootSpellings(dirs []string, name string, pass *codexListPass) []string {
	return assistant.GuestRootSpellings(dirs, name, guestPathResolver(pass))
}

// anyFoldPrefix: some path of cands is one of roots or under it, each component compared with strings.EqualFold.
func anyFoldPrefix(cands, roots [][]string) bool {
	return assistant.AnyFoldPrefix(cands, roots)
}

// guestExtensionCwd reports whether cwd is (or is nested inside) this node's extension guest directory (.persona/guest
// in any state root spelling), matching lexical, symlink-resolved, and case-folded paths on macOS/Windows.
func (n *Node) guestExtensionCwd(cwd string) bool {
	return (*guestDirMemo)(nil).ext(n, cwd)
}

func extensionGuestDir(cwd string, bases []string, pass *codexListPass) bool {
	return assistant.ExtensionGuestDir(cwd, bases, guestPathResolver(pass))
}

// checkGuestCwd verifies that a Claude or runtime guest never launches in an empty, relative, or owner-assistant/space
// working directory (where `--setting-sources project` would load owner CLAUDE.md/AGENTS.md/.claude/rules).
func (n *Node) checkGuestCwd(isRoom bool, cwd string) error {
	clean := strings.TrimSpace(cwd)
	if clean == "" || !filepath.IsAbs(clean) || n.isOwnerAssistantOrSpacePath(clean) {
		if isRoom {
			return errRoomRecord
		}
		return errGuestAgent
	}
	return nil
}

// guestCaller reports whether the unix-socket caller runs inside a guest conversation's process tree,
// including revoked or partially loaded runtime workers matched by verified PID lineage.
func (n *Node) guestCaller(c net.Conn) bool {
	if id, ok := n.assistantCaller(c); ok && id != "" {
		isGuest, _, _, _, _ := n.guestSessionInfo(id, "")
		if isGuest {
			return true
		}
	}
	if c == nil || n.runtimes == nil {
		return false
	}
	pid, err := peerPID(c)
	if err != nil {
		return false
	}
	if id, _, ok := n.runtimeWorkerSessionInLine(lineage(pid, parentPID), nil, parentPID); ok && id != "" {
		isGuest, _, _, _, _ := n.guestSessionInfo(id, "")
		return isGuest
	}
	return false
}

// peerInAssistantOrRuntimeTree reports whether the peer on c descends from any local assistant process,
// assistant-capable runtime host, or tracked/closed runtime worker.
func (n *Node) peerInAssistantOrRuntimeTree(c net.Conn) bool {
	if c == nil {
		return false
	}
	pid, err := peerPID(c)
	if err != nil {
		return false
	}
	line := lineage(pid, parentPID)
	if _, ok := assistantIn(line, n.localAssistantRoots()); ok {
		return true
	}
	if slices.ContainsFunc(line[1:], func(p int) bool { _, ok := n.liveClaudeForPID(p); return ok || len(n.panesForKnownPID(p)) > 0 }) {
		return true // an Agent's
	}
	if n.runtimes != nil {
		if n.runtimes.assistantIn(line) != nil {
			return true
		}
		if _, _, ok := n.runtimeWorkerSessionInLine(line, nil, parentPID); ok {
			return true
		}
	}
	return false
}

// guestOrUnloadedAssistantSockCaller guards sensitive launcher/secret node.sock endpoints against guest workers,
// closed/revoked runtime workers, and assistant/runtime peers whose session state has not finished loading yet,
// without blocking unrelated terminal launchers while hub state reloads.
func (n *Node) guestOrUnloadedAssistantSockCaller(ctx context.Context, c net.Conn) bool {
	if n.guestCaller(c) || n.closedRuntimeWorkerCaller(c) || n.visitorCommand(c) {
		return true
	}
	if n.state == nil || n.recordsLoaded() || !n.peerInAssistantOrRuntimeTree(c) {
		return false
	}
	if err := n.awaitStateLoaded(ctx); err != nil {
		return true
	}
	return n.guestCaller(c) || n.closedRuntimeWorkerCaller(c) || n.visitorCommand(c)
}

// visitorCommand says whether the process at c is a command in a visitor's session: not the session's own process, nor
// what starts it (personad launch, before the conversation's process is ready).
func (n *Node) visitorCommand(c net.Conn) bool {
	id, unsure := n.requestOf(c, 1)
	p := n.localSessionProc(id)
	return len(unsure) > 0 || id != "" && (p == nil || p.hasStarted())
}

// localGuestLauncherBootstrap reports whether c is the initial `personad launch` bootstrap of a local Claude guest
// process this node just spawned (such as a meeting room or extension guest using a managed launcher) before Claude
// itself has started. Runtime guest workers, closed/revoked workers, revoked or corrupted guest records, already-
// started guests, guests whose one-shot bootstrap was already consumed, and requests for another managed launcher
// than a directly managed guest's own launcher all return nil, false.
func (n *Node) localGuestLauncherBootstrap(ctx context.Context, c net.Conn, launcherName string) (*assistantProc, bool) {
	if c == nil || strings.TrimSpace(launcherName) == "" {
		return nil, false
	}
	if err := n.awaitStateLoaded(ctx); err != nil {
		return nil, false
	}
	if n.closedRuntimeWorkerCaller(c) {
		return nil, false
	}
	pid, err := peerPID(c)
	if err != nil {
		return nil, false
	}
	id, local, ok := n.assistantOriginInLine(lineage(pid, parentPID), parentPID)
	if !ok || !local || id == "" {
		return nil, false
	}
	p := n.localSessionProc(id)
	if p == nil || !p.guest || p.agent != "claude" || !p.attributable() || p.hasStarted() || p.guestLaunchDone.Load() {
		return nil, false
	}
	if isGuest, _, kind, guestTools, _ := n.guestSessionInfo(id, p.cwd); !isGuest || checkGuestToolsForKind(kind, guestTools) != nil {
		return nil, false
	}
	if p.launcher == "" || p.launcher == "claude" {
		return nil, false
	}
	if _, managed := n.managedLauncher(p.launcher); managed && launcherName != p.launcher {
		return nil, false
	}
	return p, true
}

func (n *Node) isMeetingRoomTranscriptPath(src string) bool {
	return n.isMeetingRoomTranscriptPathIn(src, nil)
}

func (n *Node) isMeetingRoomTranscriptPathIn(src string, pass *codexListPass) bool {
	_, meeting := n.guestTranscriptPathIn(src, pass)
	return meeting
}

// isGuestTranscriptPath reports whether Claude transcript file src lives inside a meeting room or extension guest
// projects directory (including nested subdirectories, case-folded paths on macOS/Windows, and custom PERSONA_HOME data dirs).
func (n *Node) isGuestTranscriptPath(src string) bool {
	return n.isGuestTranscriptPathIn(src, nil)
}

func (n *Node) isGuestTranscriptPathIn(src string, pass *codexListPass) bool {
	guest, _ := n.guestTranscriptPathIn(src, pass)
	return guest
}

// guestTranscriptPathIn reports guest and meeting-room status for the list and fork guards, using a fresh ownPersona as needed when pass is nil.
func (n *Node) guestTranscriptPathIn(src string, pass *codexListPass) (guest, meeting bool) {
	return guestTranscriptPath(src, guestPathCaseFold(), func() ownPersona { return pass.ownPersona(n) })
}

// guestTranscriptPath uses the supplied fold mode and asks for the matching project names only after the generic
// meeting check. A state root can itself contain a guest marker, so owned meetings take priority over guest suffixes.
func guestTranscriptPath(src string, fold bool, own func() ownPersona) (guest, meeting bool) {
	return assistant.GuestTranscriptPath(src, fold, func() assistant.ProjectMarkers {
		persona := own()
		return assistant.ProjectMarkers{
			MeetingProjects: persona.meetingProjects,
			GuestProjects:   persona.guestProjects,
		}
	})
}

// roomCwd: cwd is (or is nested inside) a meeting room's directory on this node, guest-meeting/<recording id> in any
// state root spelling, matching lexical, symlink-resolved, and case-folded paths on macOS/Windows.
func (n *Node) roomCwd(cwd string) bool {
	return (*guestDirMemo)(nil).room(n, cwd)
}

func meetingRoomCwdIn(cwd string, bases []string, pass *codexListPass) bool {
	return assistant.MeetingRoomCwdIn(cwd, bases, guestPathResolver(pass))
}

// errRoomRecord refuses to run a meeting's room whose record lost its tools: without them its process would get the
// assistant's.
var errRoomRecord = errors.New("this meeting's room lost its record on this computer: it does not run without it")

// guestSettingArgs are what every guest's process runs with besides its tool flags, so that only its own CLAUDE.md
// (the guest's, or a room's meeting CLAUDE.md) and what the node passes itself reach the model
// (docs/assistant/assistant.md "Guest conversations", docs/assistant/meeting-minutes.md "Nothing of the owner's Claude
// Code setup"): only the project's settings sources (never the user's: their CLAUDE.md, rules, auto memory, hooks,
// output style, plugins and permissions), and the guest's own --settings (guestSettingsFile), which carries the
// launcher's environment and excludes every CLAUDE.md, AGENTS.md and .claude/rules of the directories above the
// guest's (~/CLAUDE.md, ~/.claude/rules…), which the project source would load too.
func guestSettingArgs() []string {
	return []string{"--setting-sources", "project"}
}

// guestIsolation adds to a guest's settings s what keeps the owner's instructions out: the CLAUDE.md and AGENTS.md
// files and rules of every directory above cwd and of its profile (configDir, "" for none) excluded, no auto-memory.
// --setting-sources project still reads a directory above cwd as a project's: below the home that is
// ~/.claude/CLAUDE.md and every ~/.claude/rules file (#5786), which claudeMdExcludes takes as paths or globs. AGENTS.md
// is read in place of CLAUDE.md where the guest's directory has none of its own.
func guestIsolation(s map[string]any, cwd, home, configDir string) {
	nodekit.ApplyGuestIsolation(s, assistant.ClaudeMdExcludeFiles(cwd, home, configDir, realPath, os.Getenv("CLAUDE_CONFIG_DIR")))
}

// guestSettingsKeys are what a guest's settings keep of the start's (a launcher's own --settings merged with Persona's)
// and of its profile's own settings.json: the environment, the login and the model. Never the rest of those files:
// they are user settings files (`claude --settings ~/.claude/settings.work.json`, ~/.claude/settings.json) whose
// hooks, plugins, output style, status line or permissions would reach the guest, since flag settings load whatever
// --setting-sources says.
var guestSettingsKeys = assistant.GuestSettingsKeys

// keepGuestSettings copies from into s the keys of guestSettingsKeys, the environment merged by name as Claude Code
// ranks a settings file's env under another's. One list, one meaning: what a process that carries none of the user's
// setup — a guest conversation, the usage probe in a config directory — keeps of a settings file to sign in the way a
// start there does, since flag settings load whatever --setting-sources says (#3862, #25907).
func keepGuestSettings(s, from map[string]any) {
	nodekit.KeepGuestSettings(s, from, guestSettingsKeys)
}

// meetingRoomProfile is the profile a new room of a node with no session scope signs in with when its start names
// none: the one the assistant's conversations had before each new one got a private profile (assistant_config_dir.go
// "legacy"). A private profile is a new config directory with no login in it (no credentials, no settings.json with a
// gateway's token), and the room answered every question "Not logged in".
const meetingRoomProfile = "legacy"

// startProfile is the profile (config_dir) a start asks assistantProfileSelection for: asked, or meetingRoomProfile for
// a new conversation of guest kind guestKind that is a room and names none.
func (n *Node) startProfile(asked, guestKind string, resume bool) string {
	if !resume && asked == "" && n.sessionScope == nil && guestKind == guestMeeting {
		return meetingRoomProfile
	}
	return asked
}

// guestSettingsFile writes guest id's settings: guestSettingsKeys of its profile's settings.json (configDir's, "" for
// none), which --setting-sources project leaves out (a gateway and its token in its env, an apiKeyHelper), with those
// of settings (a file or JSON, "" for none) over them as Claude Code ranks them (env merged by name), Persona's own
// hooks when they go in --settings (personaHooks: no plugin carries them) and guestIsolation. A room's file is named
// for the room, another guest's for the guest.
func (n *Node) guestSettingsFile(id, cwd, configDir, settings string, personaHooks bool) (string, error) {
	return n.isolatedSettingsFile(id, cwd, configDir, settings, personaHooks, false)
}
func (n *Node) visitorSettingsFile(id, cwd, configDir, settings string, personaHooks bool) (string, error) {
	return n.isolatedSettingsFile(id, cwd, configDir, settings, personaHooks, true)
}

func (n *Node) isolatedSettingsFile(id, cwd, configDir, settings string, personaHooks, visitor bool) (string, error) {
	hookPath := ""
	if personaHooks {
		hookPath = filepath.Join(n.dir, map[bool]string{true: "claude-settings.json", false: "assistant-settings.json"}[visitor && !n.isAssistantSession(id)])
	}
	excludeFn := assistant.ClaudeMdExcludeFiles
	if visitor {
		excludeFn = assistant.VisitorClaudeMdExcludeFiles
	}
	b, err := nodekit.BuildIsolatedSettings(configDir, settings, hookPath, cwd, n.home, guestSettingsKeys, excludeFn(cwd, n.home, configDir, realPath, os.Getenv("CLAUDE_CONFIG_DIR")), visitor, readLauncherSettings)
	if err != nil {
		return "", err
	}
	return writeSettings(cmp.Or(n.dir, filepath.Join(n.home, ".persona")), nodekit.IsolatedSettingsName(id, visitor, n.guestKindOf(id) == guestMeeting), b)
}

func (n *Node) sessionFlag(id string, fromState func(sessionState) bool, fromProc func(*assistantProc) bool) bool {
	if n == nil || id == "" {
		return false
	}
	id, _, _ = strings.Cut(id, subagentSep)
	if n.state != nil {
		if st, ok := n.state.get(id); ok && fromState(st) {
			return true
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if p := n.processes.Session(id); p != nil && fromProc(p) {
		return true
	}
	for _, p := range n.processes.Keys() {
		if p.cx != nil && p.cx.visitorID == id {
			return true
		}
	}
	p := n.processes.Provisional(id)
	return p != nil && fromProc(p)
}

func (n *Node) isVisitorSession(id string) bool {
	return n.sessionFlag(id, func(st sessionState) bool { return st.Visitor }, func(p *assistantProc) bool { return p.visitor })
}

// visitorIn says which visitor's session a request from line (the process that asks, then its parents) is of: session; or
// unsure, those it may be of. self is a runtime's own process, whose requests are not a command's (0 none).
func (n *Node) visitorIn(line []int, self int) (session string, unsure []string) {
	at, live := n.visitorsNow()
	if !live {
		return "", nil
	}
	n.mu.Lock()
	started := n.lastPanes == nil // the terminals have yet to be listed
	n.mu.Unlock()
	if started {
		_ = n.refreshHosts(context.Background())
	}
	delete(at, self)
	line, roots := nodekit.Below(line, nodeLineage()), n.localAssistantRoots()
	for _, pid := range line {
		ids := []string{roots[pid]}
		if c, ok := n.liveClaudeForPID(pid); ok {
			ids = append(ids, c.SessionID)
		}
		for _, pane := range n.panesForKnownPID(pid) {
			ids = append(ids, n.paneCaller(pane))
		}
		if i := slices.IndexFunc(ids, n.isVisitorSession); i >= 0 {
			return ids[i], nil
		}
	}
	if id, _, ok := n.runtimeWorkerSessionInLine(line, nil, parentPID); ok && n.isVisitorSession(id) {
		return id, nil
	}
	for id := range n.state.visitors() { // a terminal of which its engine alone tells what runs there
		if a, runs := n.agent(id); runs && n.paneMatchesHostProcesses(context.Background(), a.PaneID, line) {
			return id, nil
		}
	}
	return at.Of(line)
}

// requestOf is visitorIn for the process at c, or for its parents alone (from 1).
func (n *Node) requestOf(c net.Conn, from int) (session string, unsure []string) {
	if pid, err := peerPID(c); err == nil {
		line := lineage(pid, parentPID)
		return n.visitorIn(line[min(from, len(line)):], 0)
	}
	return "", nil
}

// visitorsNow are the processes in which runtimes without isolation of their own run visitors' sessions now, and whether
// any visitor's session may be running.
func (n *Node) visitorsNow() (at nodekit.VisitorProcesses, live bool) {
	at = nodekit.VisitorProcesses{}
	for id, st := range n.state.visitors() {
		row, h, listed := n.runtimes.rowOf(id)
		listed = listed && row.Status != proto.StatusOffline
		if live = live || listed; listed && n.runtimeSupportsGuest(h) {
			continue // its worker has a process of its own
		}
		if pid, alone := nodekit.VisitorProcessRunning(n.runtimes.runsIn(id, st.VisitorProcess)); pid > 0 {
			live = true
			at.Add(pid, id, alone)
		}
		if listed {
			if at.Add(runtimeConnPID(h), id, false); h.id() == "pi-files" { // sent to by the companion; pi-web has yet to say so
				at.Add(n.runtimes.pidOf("pi-web"), id, false)
			}
		} else if !live { // a conversation runs while the node has its process; an Agent until it is known to have ended
			_, live = n.agent(id)
			live = live || n.localSessionProc(id) != nil || !nodekit.Ended(st.StopCause) && !n.isAssistantSession(id)
		}
	}
	return at, live
}

// noteVisitorProcesses keeps where each visitor's session runs, for when the node starts again.
func (n *Node) noteVisitorProcesses() {
	if s := n.state; s != nil {
		nodekit.NoteVisitorProcesses(&s.visitorNotes, s.visitors, s.update, func(st *sessionState) *string { return &st.VisitorProcess }, n.runtimes.runsIn)
	}
}

// visitors are the records of the visitors' sessions.
func (s *stateFile) visitors() map[string]sessionState {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return nodekit.Select(s.Sessions, func(st sessionState) bool { return st.Visitor })
}

// bindRequest makes req, a request for tools from c, one of the visitor's session it comes from, whatever it names; false
// when it may be of a visitor's and does not name that one.
func (n *Node) bindRequest(ctx context.Context, c net.Conn, req *sockRequest) bool {
	if req.Kind != "mcp.tools" && req.Kind != "mcp.call" && req.Kind != "cli.call" {
		return true
	} else if n.awaitStateLoaded(ctx) != nil {
		return req.Kind == "mcp.tools" // which says itself that the records are not there
	}
	id, unsure := n.requestOf(c, 0)
	if len(unsure) == 1 && req.SessionID == unsure[0] {
		id, unsure = unsure[0], nil
	}
	if id != "" {
		req.SessionID = id
		if n.paneCaller(req.Pane) != id {
			req.Pane = ""
		}
		if n.taskCodexCaller(req.CodexThreadID) != id {
			req.CodexThreadID = ""
		}
	}
	return len(unsure) == 0
}

// runtimeMayAsk says whether runtime h may ask for tools as session: inside a visitor's session, only as that one; and
// not for a session it does not run, or none, while it runs a visitor's (unnamed: that is asked too).
func (n *Node) runtimeMayAsk(ctx context.Context, h *runtimeConn, session string, unnamed bool) bool {
	if n.awaitStateLoaded(ctx) != nil {
		return false
	}
	pid := runtimeConnPID(h)
	if id, unsure := n.visitorIn(lineage(pid, parentPID), pid); len(unsure) > 0 || id != "" && !(session == id && n.runtimes.owns(h, id)) {
		return false
	}
	at, _ := n.visitorsNow()
	return !unnamed || at[pid] == nil || n.runtimes.owns(h, session)
}

func (n *Node) isRouterSession(id string) bool {
	return n.sessionFlag(id, func(st sessionState) bool { return st.SessionProfile != "" }, func(p *assistantProc) bool { return p.model.SessionProfile != assistantwire.SessionProfileDefault })
}

func (n *Node) routerMCPAttestation(id string) nodekit.RouterMCPAttestation {
	base, _, _ := strings.Cut(id, subagentSep)
	var st sessionState
	if n.state != nil {
		st, _ = n.state.get(base)
	}
	return nodekit.NewSessionProfileAttestation(st.SessionProfile, n.isRouterSession(id), st.StartOpID, st.RouterPreassignedID)
}

// guestOf is conversation id's guest tools (nil: not a guest).
func (n *Node) guestOf(id string) []string {
	if id == "" || n.state == nil {
		return nil
	}
	id, _, _ = strings.Cut(id, subagentSep)
	st, _ := n.state.get(id)
	return st.Guest
}

// guestMCPSessionID returns the session ID that Hub/Manager knows for a guest conversation: for a runtime guest room
// created under a deterministic manager new_session_id, that pre-registered room ID is returned so turn-1 MCP calls
// match before DeviceAssistantSend returns; otherwise id itself.
func (n *Node) guestMCPSessionID(id string) string {
	if id == "" || n.state == nil {
		return id
	}
	lookupID, _, _ := strings.Cut(id, subagentSep)
	if st, ok := n.state.get(lookupID); ok && len(st.Guest) > 0 {
		return cmp.Or(st.GuestRoomID, n.state.provisionalGuestRoom(lookupID), id)
	}
	return id
}

// guestToolAllowed reports whether toolName is permitted for a guest session (defense-in-depth on node).
func (n *Node) guestToolAllowed(id, toolName string) bool {
	isGuest, _, kind, tools, _ := n.guestSessionInfo(id, "")
	return !isGuest || checkGuestToolsForKind(kind, tools) == nil && slices.Contains(tools, compat.MCPToolIdentity(toolName))
}

// findGuestRoomSession returns an existing runtime guest room session ID created for deterministic roomID, or "".
func (n *Node) findGuestRoomSession(roomID string) string {
	if roomID == "" || n.state == nil {
		return ""
	}
	id, _, _ := n.state.byGuestRoom(roomID)
	return id
}

// guestMCPAndTools are a guest conversation's process flags: Persona's MCP server alone, told it is a guest's, and
// only its tools allowed. Meeting rooms expose WebSearch by default and add WebFetch only when the hub
// explicitly requests web_read=true; ordinary guests always keep --tools empty, and local shell, file, edit,
// agent, and skill tools always remain stripped.
func (n *Node) guestMCPAndTools(id, kind string, tools []string, webRead bool, legacyMCP bool) []string {
	return nodekit.GuestMCPFlags(n.bin, nodekit.AssistantMCPEnv(id, n.dir), kind, meetingGuestDefaultBuiltinTools, meetingGuestWebReadBuiltinTools, tools, webRead, kind == guestMeeting, legacyMCP)
}
func (n *Node) logVisitorWithoutIsolation(id, runtime string) {
	n.logf("%s", nodekit.VisitorUnisolatedLog(id, runtime))
}
func (n *Node) visitorRuntimeTools(ctx context.Context, id string) []string {
	return n.visitorRuntimeToolsFor(ctx, id, true)
}
func (n *Node) visitorRuntimeToolsFor(ctx context.Context, id string, asAssistant bool) []string {
	var names []string
	if res, err := n.discoverMCP(ctx, assistantwire.MCPToolsQuery{SessionID: wireids.SessionID(id), Assistant: asAssistant, WithVisibility: true}); err == nil && res.Error == "" {
		for _, tool := range res.Tools {
			names = append(names, tool.Name)
		}
	}
	return nodekit.FilterVisitorRuntimeTools(names, guestToolName.MatchString)
}

func (n *Node) sessionsBefore(capture bool) map[string]bool {
	if !capture {
		return nil
	}
	known := map[string]bool{}
	if n.state != nil {
		n.state.mu.Lock()
		for id := range n.state.Sessions {
			known[id] = true
		}
		n.state.mu.Unlock()
	}
	n.mu.Lock()
	for id := range n.agents {
		known[id] = true
	}
	for _, w := range n.codexWaiting {
		if w != nil && w.id != "" {
			known[w.id] = true
		}
	}
	n.mu.Unlock()
	if n.runtimes != nil {
		n.runtimes.mu.Lock()
		for _, h := range n.runtimes.conns {
			h.mu.Lock()
			for _, s := range h.sessions {
				known[s.SessionID] = true
			}
			h.mu.Unlock()
		}
		n.runtimes.mu.Unlock()
	}
	return known
}

func (n *Node) isKnownOwnerSession(pending *pendingGuestStart, sid string) bool {
	if sid == "" {
		return false
	}
	if n.state != nil {
		if st, ok := n.state.get(sid); ok {
			return !st.Visitor && st.Guest == nil && strings.TrimSpace(st.GuestKind) == "" && !n.roomState(st)
		}
	}
	return pending.KnownBefore(sid)
}

func (n *Node) noteUnisolatedVisitorStart(before map[string]bool, visitor bool, s *proto.Session, err error, runtime string) error {
	if !visitor || err != nil || s == nil || s.SessionID == "" {
		return err
	}
	if n.state != nil {
		if before[s.SessionID] && !n.isVisitorSession(s.SessionID) {
			return nodekit.ErrVisitorMismatch
		}
		conflict := false
		n.state.updateOrCreate(s.SessionID, sessionState{Cwd: s.Cwd, Launcher: s.Launcher, Visitor: true}, func(st *sessionState) bool {
			if conflict = !st.Visitor && before[s.SessionID]; conflict {
				return false
			}
			st.Visitor = true
			return true
		})
		if conflict {
			return nodekit.ErrVisitorMismatch
		}
	}
	n.logVisitorWithoutIsolation(s.SessionID, cmp.Or(runtime, s.Agent, s.Launcher, "unknown"))
	return nil
}

func (n *Node) beginRuntimeGuestPolicy(h *runtimeConn, params map[string]any, kind string, tools []string, launcher, cwd, roomID, expectedID string, forceDefaultMode bool) *pendingGuestStart {
	token := randHex(16)
	pending := n.runtimes.beginGuestStart(h, token, kind, tools, launcher, cwd, roomID, expectedID)
	if expectedID == "" {
		pending.SetKnownBefore(n.sessionsBefore(true))
	}
	var env map[string]string
	if forceDefaultMode {
		env = n.guestEnvForRuntime(h)
	}
	nodekit.ApplyGuestPolicyParams(params, token, guestRuntimePolicy{Kind: kind, Tools: slices.Clone(tools), Cwd: cwd, StripBuiltinTools: true, IsolateOwnerSetup: true}, env, forceDefaultMode)
	return pending
}

func (n *Node) abortUnattestedGuest(ctx context.Context, h *runtimeConn, pending *pendingGuestStart, revokeKind string) {
	if pending == nil {
		return
	}
	if sid, ok := n.runtimes.abortGuestStartIfUnattested(pending); ok && sid != "" && !n.isKnownOwnerSession(pending, sid) {
		if revokeKind != "" && n.state != nil {
			n.state.revokeGuest(sid, revokeKind)
		}
		n.closeUnattestedRuntimeSession(ctx, h, sid)
	}
}

func (n *Node) verifyAttestedGuestStart(ctx context.Context, h *runtimeConn, pending *pendingGuestStart, s proto.Session, revokeKind string) error {
	attestedID, attested := n.runtimes.attestedGuestSessionOf(pending)
	return nodekit.CheckAttestedGuestStart(attestedID, attested, s.SessionID, s.PermissionMode,
		func() (string, bool) { return n.runtimes.abortGuestStartIfUnattested(pending) },
		func(sid string) bool { return n.isKnownOwnerSession(pending, sid) },
		func(sid string) {
			if revokeKind != "" && n.state != nil {
				n.state.revokeGuest(sid, revokeKind)
			}
		},
		func(sid string) { n.closeUnattestedRuntimeSession(ctx, h, sid) })
}

// assistantDirOf is where a directory the hub names relative to HOME for the assistant (".persona/assistant",
// ".persona/health", ".persona/guest", or the former name's spelling of them, which a hub sends for older nodes) is on
// this node: in the state directory the node runs on (stateRoot), whichever spelling it came in. Joined to HOME as
// written, the former spelling recreated the former directory once its alias was gone (#1681).
func (n *Node) assistantDirOf(rel string) string {
	sub, ok := compat.StateSubpath(filepath.ToSlash(rel))
	if !ok || n.dir == "" {
		return filepath.Join(n.home, rel)
	}
	return filepath.Join(n.stateRoot(), filepath.FromSlash(sub))
}

// stateRoot is the node's state directory as its assistant's sessions run in it. A custom PERSONA_HOME is that root, the
// data_dir the hub reports the assistant's directory in (#5505). On the default layouts it is whichever of ~/.persona and
// the former state directory (compat.StateDir) is a directory rather than an alias of the other and is the node's: an
// installation still kept under the former name keeps the path Claude Code knows its sessions and memory by
// (docs/operations/rename.md), and a migrated one never gets the former directory back. n.dir as it is when it is
// neither (not made yet).
func (n *Node) stateRoot() string {
	dir := filepath.Clean(n.dir)
	if n.customDataDir() {
		return dir
	}
	want, err := os.Stat(dir)
	if err != nil {
		return dir
	}
	for _, name := range []string{".persona", compat.StateDir} {
		p := filepath.Join(n.home, name)
		if st, err := os.Lstat(p); err == nil && st.IsDir() && os.SameFile(st, want) {
			return p
		}
	}
	return dir
}

// preparedDir is assistantDirOf(rel) for assistant.prepare and assistant.guest_prepare, which make it: below the node's
// state directory only, never the state directory itself (#1681). A state directory that is not there (moved or removed
// under a running node) is refused rather than made again empty, which would split the assistant's files in two.
func (n *Node) preparedDir(rel string) (string, error) {
	dir := n.assistantDirOf(rel)
	if _, ok := compat.StateSubpath(filepath.ToSlash(rel)); ok && n.dir != "" {
		root := n.stateRoot()
		if st, err := os.Stat(root); err != nil || !st.IsDir() {
			return "", fmt.Errorf("the state directory %s is not there: not making the assistant's directory in a new one", root)
		}
	}
	return dir, nil
}

// customDataDir: the node's data directory is a root of its own (PERSONA_HOME), not one of the default ones.
func (n *Node) customDataDir() bool {
	if n.dir == "" {
		return false
	}
	d := filepath.Clean(n.dir)
	return d != filepath.Join(n.home, ".persona") && d != filepath.Join(n.home, compat.StateDir)
}

func workspaceDiskCaseIn(path string, pass *codexListPass) string {
	if pass == nil {
		return localpath.DiskCase(path)
	}
	return localpath.DiskCaseIn(path, &pass.diskNames)
}
