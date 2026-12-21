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
	"sync"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec/assistant"
)

// Guest conversations (the hub's assistant/guest.go, docs/assistant/assistant.md ("Guest conversations")): an assistant conversation that
// answers someone else for the user. It runs on Claude Code (no other agent or runtime), never in the warm spare, and its
// process has no built-in tools (--tools "") and none of the owner's Claude Code setup (guestSettingArgs,
// guestSettingsFile: no user settings, CLAUDE.md or AGENTS.md files, rules or auto memory). It loads only Persona's MCP
// server (strict MCP config, no user's or extensions' servers), and only its own tools. The hub lists and runs only those
// for it and gives it no live snapshot; the tools it has are kept in its sessionState.Guest.

// Guest tool bounds and admission rules live in the node-free
// sessionexec/assistant core (W9-D5); these root identifiers keep the white-box
// tests and call sites unchanged.
const maxGuestTools = assistant.GuestMaxTools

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
// rooms, maxGuestTools for all other guest kinds) and checks that every entry is a plain identifier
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
// conversation"): its own directory below guestMeetingDir, and, as every guest, nothing of the owner's Claude Code
// setup in any of its processes (guestSettingArgs).
const guestMeeting = assistant.GuestMeeting

// guestDefault is the canonical runtime guest_policy.kind for non-room guests (extension, group, and handoff
// conversations) whose wire guest.kind is omitted (""). Runtimes advertising caps.guest_isolation require a non-empty
// token kind on guest_policy and echo it back in session.attest_guest.
const guestDefault = assistant.GuestDefault

// guestRuntimeKind returns the non-empty kind sent in guest_policy and registered with beginGuestStart.
// Call validateGuestRuntimePolicy before defaulting so meeting-room kind mismatches still fail closed.
func guestRuntimeKind(kind string) string {
	return assistant.GuestRuntimeKind(kind)
}

// guestMeetingDir is where the rooms' directories are, one per meeting, relative to the home as the hub names them.
var guestMeetingDir = compat.StateDir + "/guest-meeting"

type guestKey struct{}

type guestStart struct {
	tools   []string
	kind    string
	webRead *bool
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
	var wr *bool
	if webRead != nil {
		v := *webRead
		wr = &v
	}
	return context.WithValue(ctx, guestKey{}, guestStart{tools: tools, kind: kind, webRead: wr})
}

func guestFrom(ctx context.Context) []string {
	g, _ := ctx.Value(guestKey{}).(guestStart)
	return g.tools
}

func guestKindFrom(ctx context.Context) string {
	g, _ := ctx.Value(guestKey{}).(guestStart)
	return g.kind
}

func guestWebReadFrom(ctx context.Context) *bool {
	g, _ := ctx.Value(guestKey{}).(guestStart)
	return g.webRead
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
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	return p != nil || n.transcriptPath(id) != ""
}

// errGuestAgent refuses a guest conversation anything but Claude Code on the CLI.
var errGuestAgent = errors.New("a guest conversation runs on Claude Code only (its built-in tools can be taken away there)")

// assistantGuestPrepare makes a guest conversation's directory and writes only its instructions there. A meeting's room
// (kind meeting) gets a directory of its own below guestMeetingDir; the answer then says the node starts rooms
// ("kind", "start_ids": a start under a given session id), which a hub needs before it opens one: an older node
// answers neither.
func (n *Node) assistantGuestPrepare(params json.RawMessage) (any, error) {
	var a struct {
		Dir      string `json:"dir"`
		ClaudeMD string `json:"claude_md"`
		Kind     string `json:"kind"`
	}
	if err := json.Unmarshal(params, &a); err != nil || a.Dir == "" || strings.Contains(a.Dir, "..") || filepath.IsAbs(a.Dir) {
		return nil, errors.New("bad guest dir")
	}
	switch a.Kind {
	case "":
	case guestMeeting:
		if !meetingRoomDir(a.Dir) {
			return nil, errors.New("bad guest dir")
		}
	default:
		return nil, fmt.Errorf("unknown guest kind %q", a.Kind)
	}
	dir, err := n.preparedDir(a.Dir)
	if err != nil {
		return nil, err
	}
	if n.isOwnerAssistantOrSpacePath(dir) {
		return nil, errors.New("bad guest dir")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(a.ClaudeMD), 0o600); err != nil {
			return nil, err
		}
	}
	if a.Kind == guestMeeting {
		return map[string]any{
			"cwd":       dir,
			"kind":      guestMeeting,
			"start_ids": true,
			"max_tools": maxMeetingGuestTools,
			"web_read":  true,
		}, nil
	}
	return map[string]any{"cwd": dir}, nil
}

// meetingRoomDir: rel names one room's directory, guestMeetingDir/<recording id> (in either spelling of the state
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
	var a struct {
		Dir       string `json:"dir"`
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(params, &a); err != nil || !meetingRoomDir(a.Dir) || (!validID(a.SessionID) && !runtimeSessionID(a.SessionID)) {
		return nil, errors.New("bad room")
	}
	dir := n.assistantDirOf(a.Dir)
	isRuntime := runtimeSessionID(a.SessionID)
	transcript := ""
	if !isRuntime {
		transcript = n.transcriptPath(a.SessionID)
	}
	var st sessionState
	var known bool
	if n.state != nil {
		st, known = n.state.get(a.SessionID)
	}
	listedMatched := false
	listedRowCwd := ""
	revokedMatched := false
	switch {
	case known && n.roomState(st) && foldGuestPath(st.Cwd) == foldGuestPath(dir):
	case known:
		return nil, errors.New("not this meeting's room")
	case isRuntime:
		if n.state != nil {
			if rk, rcwd, isRev := n.state.revokedGuestInfo(a.SessionID); isRev {
				if rk != guestMeeting || rcwd == "" || foldGuestPath(rcwd) != foldGuestPath(dir) {
					return nil, errors.New("not this meeting's room")
				}
				revokedMatched = true
			}
		}
		if !revokedMatched && n.runtimes != nil {
			if row, _, hasRow := n.runtimes.rowOf(a.SessionID); hasRow {
				if foldGuestPath(row.Cwd) != foldGuestPath(dir) {
					return nil, errors.New("not this meeting's room")
				}
				listedMatched = true
				listedRowCwd = row.Cwd
			} else if h, _, _ := n.runtimes.belongs(a.SessionID); h != nil {
				return nil, errors.New("not this meeting's room")
			}
		}
	case !isRuntime && transcript != "" && !strings.EqualFold(filepath.Base(filepath.Dir(transcript)), claudeProjectName(dir)):
		return nil, errors.New("not this meeting's room")
	}
	// Claude Code writes its last lines into the transcript as it exits (the last prompt, its costs): removed before
	// then, the file came back with the owner's last question in it (#4665). One still running is asked again.
	n.cancelAssistantRecovery(a.SessionID)
	if isRuntime {
		if known || listedMatched || revokedMatched {
			if n.state != nil {
				n.state.revokeGuestWithCwd(a.SessionID, guestMeeting, cmp.Or(st.Cwd, listedRowCwd, dir))
			}
			if n.runtimes != nil {
				n.runtimes.revokeGuestStartsForSession(nil, a.SessionID)
				h, _, _ := n.runtimes.belongs(a.SessionID)
				n.closeUnattestedRuntimeSession(context.Background(), h, a.SessionID)
			}
		}
	} else {
		if p := n.takeAssistant(a.SessionID); p != nil && stopAndWait([]*assistantProc{p}) > 0 {
			return nil, errors.New("the room's process is still running")
		}
		if transcript != "" {
			if err := os.Remove(transcript); err != nil && !os.IsNotExist(err) {
				return nil, err
			}
			// What Claude Code keeps beside it (tool results, subagents), and its folder for the session in the profile.
			if err := os.RemoveAll(strings.TrimSuffix(transcript, ".jsonl")); err != nil {
				return nil, err
			}
			if projects := filepath.Dir(filepath.Dir(transcript)); filepath.Base(projects) == "projects" {
				if err := os.RemoveAll(filepath.Join(filepath.Dir(projects), "session-env", a.SessionID)); err != nil {
					return nil, err
				}
			}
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
	if n.stateReady != nil {
		select {
		case <-n.stateReady:
			return nil
		default:
		}
		if n.stateMissed != nil {
			select {
			case <-n.stateMissed:
				return errors.New("session state unavailable while reloading from hub")
			default:
			}
		}
		select {
		case <-n.stateReady:
			return nil
		case <-n.stateMissed:
			return errors.New("session state unavailable while reloading from hub")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// guestDirMemo keeps guest-directory answers by working directory and root spellings by kind for one list pass.
// A nil memo uses current filesystem results.
type guestDirMemo struct {
	pass  *codexListPass
	seen  map[guestDirKey]bool
	roots map[string][][]string // by guest directory name: each state root's spelling as given and resolved, split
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
	key := guestDirKey{name, cwd}
	if m != nil {
		if v, ok := m.seen[key]; ok {
			return v
		}
		pass = m.pass
	}
	bases := pass.ownPersona(n).dirs
	var roots [][]string
	var ok bool
	if m != nil {
		roots, ok = m.roots[name]
	}
	if !ok {
		for _, r := range guestRootSpellings(bases, name, pass) {
			roots = append(roots, splitGuestPath(r))
		}
		if m != nil {
			m.roots[name] = roots
		}
	}
	clean := filepath.Clean(identity.NodePath(cwd))
	cands := [][]string{splitGuestPath(clean), splitGuestPath(pass.realPath(clean))}
	v := anyFoldPrefix(cands, roots) && check(cwd, bases, pass)
	if m != nil {
		m.seen[key] = v
	}
	return v
}

func (n *Node) guestSessionInfoLookup(id, fallbackCwd string, lookDisk bool, pass *codexListPass) (isGuest, isRoom bool, kind string, tools []string, cwd string) {
	dirs := pass.guestDirs()
	origID := id
	if parent, _, ok := strings.Cut(id, subagentSep); ok {
		id = parent
	}
	if n.state != nil {
		if id != "" {
			if rk, revoked := n.state.revokedGuestKind(id); revoked {
				return true, rk == guestMeeting || dirs.room(n, fallbackCwd), cmp.Or(rk, func() string {
					if dirs.room(n, fallbackCwd) {
						return guestMeeting
					}
					return ""
				}()), nil, strings.TrimSpace(fallbackCwd)
			}
		}
		if origID != "" && origID != id {
			if rk, revoked := n.state.revokedGuestKind(origID); revoked {
				return true, rk == guestMeeting || dirs.room(n, fallbackCwd), cmp.Or(rk, func() string {
					if dirs.room(n, fallbackCwd) {
						return guestMeeting
					}
					return ""
				}()), nil, strings.TrimSpace(fallbackCwd)
			}
		}
	}
	var st sessionState
	if n.state != nil && id != "" {
		st, _ = n.state.get(id)
	}
	var candidates []string
	addCwd := func(c string) {
		c = strings.TrimSpace(c)
		if c != "" && !slices.Contains(candidates, c) {
			candidates = append(candidates, c)
		}
	}
	addCwd(st.Cwd)
	addCwd(fallbackCwd)
	if n.runtimes != nil {
		if id != "" {
			if row, _, ok := n.runtimes.rowOf(id); ok {
				addCwd(row.Cwd)
			}
		}
		if origID != "" && origID != id {
			if row, _, ok := n.runtimes.rowOf(origID); ok {
				addCwd(row.Cwd)
			}
		}
	}
	if len(candidates) > 0 {
		cwd = candidates[0]
	}
	stKind := strings.TrimSpace(st.GuestKind)
	isRoom = stKind == guestMeeting
	isGuestDir := false
	for _, c := range candidates {
		if dirs.room(n, c) {
			isRoom = true
			cwd = c
		}
		if dirs.ext(n, c) {
			isGuestDir = true
			if !isRoom {
				cwd = c
			}
		}
	}
	kind = stKind
	if isRoom && kind == "" {
		kind = guestMeeting
	}
	isGuest = st.Guest != nil || kind != "" || isRoom || isGuestDir
	if !isGuest && n.state != nil && id != "" {
		if rv, ok := n.state.hasGuestRoomID(id); ok {
			return true, true, cmp.Or(strings.TrimSpace(rv.GuestKind), guestMeeting), nil, cmp.Or(cwd, strings.TrimSpace(rv.Cwd))
		}
	}
	if st.Guest != nil && len(st.Guest) == 0 {
		return true, isRoom, cmp.Or(kind, "revoked"), nil, cwd
	}
	tools = canonicalGuestTools(st.Guest)
	checkTranscript := func(tid string) {
		if tid == "" || !validID(tid) {
			return
		}
		if guest, room := n.guestTranscriptPathIn(n.claudeTranscript(tid, lookDisk), pass); guest {
			isGuest = true
			if room {
				isRoom = true
				if kind == "" {
					kind = guestMeeting
				}
			}
		}
	}
	if !isRoom {
		checkTranscript(id)
	}
	if n.runtimes != nil {
		t := ""
		if id != "" {
			t = n.runtimes.transcriptOf(id)
		}
		if t == "" && origID != "" && origID != id {
			t = n.runtimes.transcriptOf(origID)
		}
		if t != "" && t != id {
			if n.state != nil {
				if rk, revoked := n.state.revokedGuestKind(t); revoked {
					return true, rk == guestMeeting || isRoom, cmp.Or(rk, kind), nil, cwd
				}
				if stT, ok := n.state.get(t); ok {
					tKind := strings.TrimSpace(stT.GuestKind)
					tRoom := n.roomState(stT) || dirs.room(n, stT.Cwd)
					tGuestDir := dirs.ext(n, stT.Cwd)
					if stT.Guest != nil || tKind != "" || tRoom || tGuestDir {
						isGuest = true
						if tRoom {
							isRoom = true
						}
						if kind == "" {
							kind = cmp.Or(tKind, func() string {
								if tRoom {
									return guestMeeting
								}
								return ""
							}())
						}
						// Never borrow stT.Guest onto a distinct runtime session id: fail closed.
						tools = nil
						if cwd == "" {
							cwd = strings.TrimSpace(stT.Cwd)
						}
					}
				}
				if !isGuest {
					if rv, ok := n.state.hasGuestRoomID(t); ok {
						return true, true, cmp.Or(strings.TrimSpace(rv.GuestKind), guestMeeting), nil, cmp.Or(cwd, strings.TrimSpace(rv.Cwd))
					}
				}
			}
			if !isRoom {
				wasGuest := isGuest
				checkTranscript(t)
				if !wasGuest && isGuest {
					tools = nil
				}
			}
		}
	}
	return isGuest, isRoom, kind, tools, cwd
}

func (n *Node) validateGuestRuntimePolicy(isRoom bool, kind string, tools []string, cwd string) error {
	cwd = strings.TrimSpace(cwd)
	kind = strings.TrimSpace(kind)
	if checkGuestToolsForKind(kind, tools) != nil || (isRoom && kind != guestMeeting) || (kind != "" && !guestToolName.MatchString(kind)) ||
		cwd == "" || !filepath.IsAbs(cwd) || n.isOwnerAssistantOrSpacePath(cwd) {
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

func isOwnerStateDirCaseFolded(dir string) bool {
	return assistant.IsOwnerStateDirCaseFolded(dir)
}

// isOwnerAssistantOrSpacePath reports whether cwd (or any of its ancestors, before or after symlink/case resolution) is an
// owner assistant directory, multi-manager assistant directory, or space/track directory.
func (n *Node) isOwnerAssistantOrSpacePath(cwd string) bool {
	if cwd == "" {
		return false
	}
	candidates := guestPathCandidates(cwd)
	trackDirs := identity.TrackDirs()
	for _, cand := range candidates {
		for dir := cand; ; {
			if identity.IsAssistantDir(dir) || identity.InSpace(dir) || isOwnerStateDirCaseFolded(dir) {
				return true
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
		for td := range trackDirs {
			if pathEqualOrUnder(cand, td) {
				return true
			}
			if rtd := realPath(td); rtd != "" && pathEqualOrUnder(cand, rtd) {
				return true
			}
		}
		if n.isInsideOwnerAssistantDir(cand) {
			return true
		}
	}
	return false
}

// isInsideOwnerAssistantDir reports whether cwd is equal to or nested inside one of this node's owner assistant or
// space directories (never matching guest or guest-meeting directories).
func (n *Node) isInsideOwnerAssistantDir(cwd string) bool {
	if cwd == "" {
		return false
	}
	candidates := guestPathCandidates(cwd)
	for _, rawRoot := range n.ownPersonaOf().dirs {
		if rawRoot == "" {
			continue
		}
		for _, root := range guestPathCandidates(rawRoot) {
			foldRoot := foldGuestPath(root)
			for _, cand := range candidates {
				relPath, err := filepath.Rel(foldRoot, foldGuestPath(cand))
				if err != nil || relPath == "." || relPath == ".." || strings.HasPrefix(relPath, ".."+string(filepath.Separator)) {
					continue
				}
				first, _, _ := strings.Cut(relPath, string(filepath.Separator))
				if guestPathCaseFold() {
					first = strings.ToLower(first)
				}
				if first == "assistant" || strings.HasPrefix(first, "assistant-m-") ||
					first == identity.SpaceHealth || strings.HasPrefix(first, identity.SpaceHealth+"-m-") ||
					first == "tracks" || strings.HasPrefix(first, "tracks-m-") {
					return true
				}
			}
		}
	}
	return false
}

func pathEqualOrUnder(candidate, target string) bool {
	return assistant.PathEqualOrUnder(candidate, target)
}

// guestRootSpellings are the name directory of each state root in dirs, as given and with its links resolved.
func guestRootSpellings(dirs []string, name string, pass *codexListPass) []string {
	return assistant.GuestRootSpellings(dirs, name, guestPathResolver(pass))
}

func splitGuestPath(p string) []string { return assistant.SplitGuestPath(p) }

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
	if n.guestCaller(c) || n.closedRuntimeWorkerCaller(c) {
		return true
	}
	if n.state == nil || n.recordsLoaded() {
		return false
	}
	if !n.peerInAssistantOrRuntimeTree(c) {
		return false
	}
	if err := n.awaitStateLoaded(ctx); err != nil {
		return true
	}
	return n.guestCaller(c) || n.closedRuntimeWorkerCaller(c)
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
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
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

// Both state directory spellings produce lowercase ASCII markers. The markers
// themselves are computed by the sessionexec/assistant core.
var guestProjectSuffixes = sync.OnceValue(func() [2]struct{ exact, nested string } {
	// Keep the root identifier for any root-only reader; the classifier uses
	// the leaf's own once-value.
	current, former := "--persona-guest", formerProjectPrefix()+"-guest"
	return [2]struct{ exact, nested string }{{current, current + "-"}, {former, former + "-"}}
})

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
	excludes := assistant.ClaudeMdExcludeFiles(cwd, home, configDir, realPath, os.Getenv("CLAUDE_CONFIG_DIR"))
	s["claudeMdExcludes"] = excludes
	env, _ := s["env"].(map[string]any)
	if env == nil {
		env = map[string]any{}
	}
	env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] = "1"
	s["env"] = env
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
	for _, k := range guestSettingsKeys {
		v, ok := from[k]
		if !ok {
			continue
		}
		if env, isEnv := v.(map[string]any); isEnv && k == "env" {
			merged, _ := s["env"].(map[string]any)
			if merged == nil {
				merged = map[string]any{}
			}
			for name, value := range env {
				merged[name] = value
			}
			v = merged
		}
		s[k] = v
	}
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
	s := map[string]any{}
	if configDir != "" {
		// Anything wrong with it: none of it, as Claude Code would start without it too.
		if user, err := readLauncherSettings(filepath.Join(configDir, "settings.json"), cwd, n.home); err == nil {
			keepGuestSettings(s, user)
		}
	}
	if settings != "" {
		start, err := readLauncherSettings(settings, cwd, n.home)
		if err != nil && !os.IsNotExist(err) {
			return "", err
		}
		keepGuestSettings(s, start)
	}
	if personaHooks { // from Persona's own file: the merged one holds the launcher's hooks too
		if ours, err := readLauncherSettings(filepath.Join(n.dir, "assistant-settings.json"), cwd, n.home); err == nil && ours["hooks"] != nil {
			s["hooks"] = ours["hooks"]
		} else if err != nil && !os.IsNotExist(err) {
			return "", err
		}
	}
	guestIsolation(s, cwd, n.home, configDir)
	b, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	dir := n.dir
	if dir == "" {
		dir = filepath.Join(n.home, ".persona")
	}
	name := "assistant-guest-" + id + ".json"
	if n.guestKindOf(id) == guestMeeting {
		name = "assistant-room-" + id + ".json"
	}
	return writeSettings(dir, name, b)
}

// guestOf is conversation id's guest tools (nil: not a guest).
func (n *Node) guestOf(id string) []string {
	if id == "" || n.state == nil {
		return nil
	}
	if parent, _, ok := strings.Cut(id, subagentSep); ok {
		id = parent
	}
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
	lookupID := id
	if parent, _, ok := strings.Cut(id, subagentSep); ok {
		lookupID = parent
	}
	if st, ok := n.state.get(lookupID); ok && len(st.Guest) > 0 {
		if roomID := cmp.Or(st.GuestRoomID, n.state.provisionalGuestRoom(lookupID)); roomID != "" {
			return roomID
		}
	}
	return id
}

// guestToolAllowed reports whether toolName is permitted for a guest session (defense-in-depth on node).
func (n *Node) guestToolAllowed(id, toolName string) bool {
	isGuest, _, kind, tools, _ := n.guestSessionInfo(id, "")
	if !isGuest {
		return true
	}
	if checkGuestToolsForKind(kind, tools) != nil {
		return false
	}
	return slices.Contains(tools, compat.MCPToolIdentity(toolName))
}

// findGuestRoomSession returns an existing runtime guest room session ID created for deterministic roomID, or "".
func (n *Node) findGuestRoomSession(roomID string) string {
	if roomID == "" || n.state == nil {
		return ""
	}
	id, _, ok := n.state.byGuestRoom(roomID)
	if !ok {
		return ""
	}
	return id
}

// guestMCPAndTools are a guest conversation's process flags: Persona's MCP server alone, told it is a guest's, and
// only its tools allowed. Meeting rooms expose WebSearch by default and add WebFetch only when the hub
// explicitly requests web_read=true; ordinary guests always keep --tools empty, and local shell, file, edit,
// agent, and skill tools always remain stripped.
func (n *Node) guestMCPAndTools(id, kind string, tools []string, webRead bool, legacyMCP bool) []string {
	env := assistantMCPEnv(id, n.dir)
	env["PERSONA_GUEST"] = "1"
	mcp, _ := json.Marshal(map[string]any{"mcpServers": compat.MCPRegistrationServers(map[string]any{"persona": map[string]any{"command": n.bin, "args": []string{"mcp"}, "env": env}}, legacyMCP)})
	allowed := compat.MCPAllowedToolNames(tools, legacyMCP)
	builtins := ""
	if kind == guestMeeting {
		if webRead {
			builtins = meetingGuestWebReadBuiltinTools
			allowed = append(allowed, "WebSearch", "WebFetch")
		} else {
			builtins = meetingGuestDefaultBuiltinTools
			allowed = append(allowed, "WebSearch")
		}
	}
	return []string{"--mcp-config", string(mcp), "--strict-mcp-config", "--tools", builtins, "--allowedTools", strings.Join(allowed, ",")}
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
