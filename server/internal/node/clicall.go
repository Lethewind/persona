package node

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/nodecmd/localrpc"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// Only verified assistant processes and their descendants may use connectors via personad tool.
//
// The MCP server's requests (mcp.tools, mcp.call) have their own process checks (mcpAssistantOf): its PERSONA_ASSISTANT is
// repeated by every process started with the assistant's environment, an agent in an engine started from the
// assistant's Bash tool among them. Such an agent still counts as the assistant while its engine stays a descendant of
// the assistant's process (a server the Bash tool did not detach), as any program run there does.

// ancestorsMost bounds the walk up the process tree.
const ancestorsMost = 64

// errNoPeer: this system does not tell the process at the other end of a socket (peer_other.go).
var errNoPeer = localrpc.ErrNoPeer

func peerPID(c net.Conn) (int, error) { return localrpc.PeerPID(c) }
func peerSameUser(c net.Conn) bool    { return localrpc.SameUser(c) }

// assistantCaller is the assistant conversation whose process is c's peer or an ancestor of it.
func (n *Node) assistantCaller(c net.Conn) (string, bool) {
	pid, err := peerPID(c)
	if err != nil {
		return "", false
	}
	return n.assistantOf(pid, parentPID)
}

// assistantOf is the assistant conversation whose process is pid or an ancestor of it (parent gives a process's).
// It walks pid's lineage nearest-first and stops at any tracked runtime worker (closed, revoked, or unbound) so a
// descendant of a closed/unbound guest or inbox worker can never escalate to an outer assistant process.
func (n *Node) assistantOf(pid int, parent func(int) (int, error)) (string, bool) {
	id, _, ok := n.assistantOriginInLine(lineage(pid, parent), parent)
	return id, ok
}

// assistantOriginInLine distinguishes a local assistant from an attested runtime worker.
func (n *Node) assistantOriginInLine(line []int, parent func(int) (int, error)) (id string, local bool, ok bool) {
	id, rt, _ := n.assistantProcessInLine(line, parent)
	return id, id != "" && rt == nil, id != ""
}

// Both CLI and MCP callers stop at the nearest tracked worker, even when it was revoked.
func (n *Node) assistantProcessInLine(line []int, parent func(int) (int, error)) (id string, rt *runtimeConn, blocked bool) {
	localRoots := n.localAssistantRoots()
	activeBound := map[int]runtimeAssistantWorker{}
	allTracked := map[int]bool{}
	for _, w := range n.runtimes.assistantWorkers() {
		if runtimeWorkerLineageValid(w, parent) && n.runtimeWorkerBoundToSession(w.host, w.session) {
			activeBound[w.pid] = w
		}
	}
	for _, w := range n.runtimes.allAssistantWorkersWithParent(parent) {
		if w.session != "" && runtimeWorkerLineageValid(w, parent) {
			allTracked[w.pid] = true
		}
	}
	for _, p := range line {
		if id, ok := localRoots[p]; ok {
			return id, nil, false
		}
		if bw, ok := activeBound[p]; ok {
			return bw.session, bw.host, false
		}
		if allTracked[p] {
			return "", nil, true
		}
	}
	return "", nil, false
}

func assistantIn(pids []int, roots map[int]string) (string, bool) {
	return runtimeextras.FirstMapMatch(pids, roots)
}

func strictDescendant(pid, ancestor int, parent func(int) (int, error)) bool {
	return runtimeextras.StrictDescendant(pid, ancestor, ancestorsMost, parent)
}

// lineage is pid and its ancestors, nearest first, as far as parent tells: up to ancestorsMost, init not included.
func lineage(pid int, parent func(int) (int, error)) []int {
	return runtimeextras.Lineage(pid, ancestorsMost, parent)
}

// nodeLineage is this node's process and its ancestors (a variable for tests, whose runtimes run in the node's
// process).
var nodeLineage = func() []int { return lineage(os.Getpid(), parentPID) }

func (n *Node) runtimeWorkerBoundToSession(h *runtimeConn, session string) bool {
	if h == nil || !h.assistant() || session == "" {
		return false
	}
	if isGuest, _, kind, tools, _ := n.guests(nil).Resolve(session, ""); isGuest {
		if !runtimeSessionID(session) {
			return false
		}
		var owner *runtimeConn
		var known bool
		if n.runtimes != nil {
			owner, _, known = n.runtimes.belongs(session)
		}
		if known && owner != h {
			return false
		}
		if sessionassistant.CheckGuestToolsForKind(kind, tools) == nil {
			return owner == h && n.runtimeSupportsGuest(h)
		}
		return true
	}
	return n.runtimeAssistantChat(h, session)
}

func (n *Node) assistantRoots() map[int]string {
	roots := n.localAssistantRoots()
	for _, worker := range n.runtimes.assistantWorkers() {
		if _, exists := roots[worker.pid]; !exists && runtimeWorkerLineageValid(worker, parentPID) &&
			n.runtimeWorkerBoundToSession(worker.host, worker.session) {
			roots[worker.pid] = worker.session
		}
	}
	return roots
}

// localAssistantRoots are the processes this node runs for the assistant, by pid, each with the session its calls go to
// the hub with: a conversation's, the warm spare's (its MCP server lists the tools as it starts, before a conversation
// adopts it), and a Codex process's key until its thread exists (the key its MCP server says, resolveAssistantKey).
func (n *Node) localAssistantRoots() map[int]string {
	type root struct {
		id, start string
	}
	found := map[int]root{}
	// The query already excludes exited/reaped processes and copies the launch
	// identity; visitor ids keep precedence over the session or Codex key.
	for _, r := range n.Assistants().PIDRoots() {
		id := r.Session
		if id == "" {
			id = string(r.ID)
		}
		if r.Visitor != "" {
			id = r.Visitor
		} else if id == "" {
			id = r.CXKey
		}
		if id != "" {
			found[r.PID] = root{id, r.Start}
		}
	}
	n.cursor.roots.CollectLocalRoots(n.cursorACPEnabled(), func(pid int, sid, start string) {
		if _, exists := found[pid]; !exists {
			found[pid] = root{sid, start}
		}
	})
	roots := make(map[int]string, len(found))
	for pid, r := range found {
		// Read outside n.mu (it reads the system's process table). A pid whose start mark has changed since the
		// process started is another process now; without a mark at start ("" where the system does not tell) the
		// liveness above is all there is.
		if r.start != "" && procStartMarkOf(pid) != r.start {
			continue
		}
		roots[pid] = r.id
	}
	return roots
}

// mcpSession is the session and the assistant's word an MCP server's request (mcp.tools, mcp.call) goes to the hub
// with. The server's word that it is the assistant's is taken only when the node says so too (mcpAssistantOf, for the
// process at the other end of c); a request it refuses goes as an agent's, with the session it names. A request that
// does not say so is not made one. rt is the connected runtime whose assistant conversation it is (Antigravity's, whose
// MCP server is `personad mcp` too), nil for one this node runs itself.
func (n *Node) mcpSession(c net.Conn, req sockRequest) (string, bool, *runtimeConn) {
	if !req.Assistant {
		if bound, ok := n.assistantCaller(c); ok {
			// A process spawned for an assistant conversation (including an attested origin:inbox worker)
			// must never strip its session identity or origin by setting assistant=false. Keep assistant=false
			// (no privilege escalation) while locking session_id to the OS-verified conversation.
			return n.canonicalAssistantSession(bound), false, nil
		}
		return req.SessionID, false, nil
	}
	pid, err := peerPID(c)
	if id, rt, ok := n.mcpAssistantOf(pid, err, parentPID, req.SessionID); ok {
		return id, true, rt
	}
	n.logf("%s: the caller (pid %d) says it is the assistant, but its process is not one Persona runs for the assistant: answered as an agent's", req.Kind, pid)
	return req.SessionID, false, nil
}

// mcpAssistantOf is the session of the assistant conversation whose MCP server is the process pid (err: why it is not
// known; parent gives a process's; session: the one the request names), or false:
//   - pid or an ancestor is a process this node runs for the assistant: that conversation's session, whatever the
//     request names;
//   - pid or an ancestor is a connected runtime that runs assistant conversations (caps.assistant): they run in the
//     runtime's processes, not the node's (assistant_runtime.go), and the runtime names their sessions, so the
//     request's, when it can be one of that runtime's assistant conversations (runtimeMayName);
//   - the system does not tell who is at the other end of a socket (errNoPeer): the request's session, if it is one
//     this node runs for the assistant, or an assistant conversation of a connected runtime that runs them.
//
// Any other caller is not the assistant. The runtime is the one that vouches (nil: a process of this node's).
func (n *Node) mcpAssistantOf(pid int, err error, parent func(int) (int, error), session string) (string, *runtimeConn, bool) {
	if errors.Is(err, errNoPeer) {
		canonical := n.canonicalAssistantSession(session)
		if n.assistantSession(canonical) {
			return canonical, nil, true
		}
		if h, _, _ := n.runtimes.belongs(session); n.runtimeAssistantChat(h, session) {
			return session, h, true
		}
		return "", nil, false
	}
	if err != nil {
		return "", nil, false
	}
	line := lineage(pid, parent)
	if id, rt, blocked := n.assistantProcessInLine(line, parent); blocked || id != "" {
		return id, rt, !blocked
	}
	if h := n.runtimes.assistantIn(line); h != nil {
		if n.runtimeMayName(h, session) {
			return session, h, true
		}
	} else if _, agy := agyConversationID(session); agy && n.runtimeHost != nil && n.runtimeHost.reconnectingAgy(line) &&
		n.runtimeAssistant(session) && n.runtimeMayName(nil, session) {
		return session, nil, true
	}
	return "", nil, false
}

// runtimeWorkerInLine returns the session of the nearest active verified assistant or guest worker of h present in
// process lineage line, ignoring any self-reported session ID.
func (n *Node) runtimeWorkerInLine(h *runtimeConn, line []int, parent func(int) (int, error)) (string, bool) {
	if h == nil || len(line) == 0 {
		return "", false
	}
	hPID := runtimeConnPID(h)
	activeBound := map[int]string{}
	for _, w := range n.runtimes.assistantWorkers() {
		if w.host != h {
			continue
		}
		if runtimeWorkerLineageValid(w, parent) && n.runtimeWorkerBoundToSession(h, w.session) {
			activeBound[w.pid] = w.session
		}
	}
	if len(activeBound) == 0 {
		return "", false
	}
	allTracked := map[int]struct{}{}
	for _, w := range n.runtimes.allAssistantWorkers() {
		if w.host != h && (hPID <= 0 || w.runtimePID != hPID) {
			continue
		}
		if runtimeWorkerLineageValid(w, parent) && w.session != "" {
			allTracked[w.pid] = struct{}{}
		}
	}
	for _, pid := range line {
		if id, ok := activeBound[pid]; ok {
			return id, true
		}
		if _, tracked := allTracked[pid]; tracked {
			return "", false
		}
	}
	return "", false
}

func runtimeConnPID(h *runtimeConn) int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	pid := h.pid
	h.mu.Unlock()
	return pid
}

func runtimeWorkerLineageValid(w runtimeAssistantWorker, parent func(int) (int, error)) bool {
	if w.procID.Start != "" {
		return w.procID.StillIs(w.pid)
	}
	return strictDescendant(w.pid, w.runtimePID, parent)
}

// closedRuntimeWorkerInLine reports whether the nearest runtime worker ancestor in line is a closed/revoked worker
// (with no closer active worker in line).
func (n *Node) closedRuntimeWorkerInLine(line []int, h *runtimeConn, parent func(int) (int, error)) (string, bool) {
	if n.runtimes == nil || len(line) == 0 {
		return "", false
	}
	hPID := runtimeConnPID(h)
	activeRoots := map[int]struct{}{}
	for _, w := range n.runtimes.assistantWorkers() {
		if h != nil && w.host != h {
			continue
		}
		if runtimeWorkerLineageValid(w, parent) {
			activeRoots[w.pid] = struct{}{}
		}
	}
	closedRoots := map[int]string{}
	for _, w := range n.runtimes.closedAssistantWorkers() {
		if h != nil && w.host != h && (hPID <= 0 || w.runtimePID != hPID) {
			continue
		}
		if runtimeWorkerLineageValid(w, parent) && w.session != "" {
			closedRoots[w.pid] = w.session
		}
	}
	if len(closedRoots) == 0 {
		return "", false
	}
	for _, pid := range line {
		if _, active := activeRoots[pid]; active {
			return "", false
		}
		if id, closed := closedRoots[pid]; closed {
			return id, true
		}
	}
	return "", false
}

// closedRuntimeWorkerCaller reports whether the process at the other end of c descends from a closed or revoked
// runtime worker (with no closer active worker ancestor).
func (n *Node) closedRuntimeWorkerCaller(c net.Conn) bool {
	if c == nil || n.runtimes == nil {
		return false
	}
	pid, err := peerPID(c)
	if err != nil {
		return false
	}
	_, closed := n.closedRuntimeWorkerInLine(lineage(pid, parentPID), nil, parentPID)
	return closed
}

// runtimeWorkerSessionInLine finds the nearest runtime assistant worker PID in line without requiring
// isAssistantSession, so revoked or partially loaded guest workers remain bound to their session.
func (n *Node) runtimeWorkerSessionInLine(line []int, h *runtimeConn, parent func(int) (int, error)) (string, *runtimeConn, bool) {
	if n.runtimes == nil || len(line) == 0 {
		return "", nil, false
	}
	hPID := runtimeConnPID(h)
	roots := map[int]string{}
	hosts := map[int]*runtimeConn{}
	for _, w := range n.runtimes.allAssistantWorkers() {
		if h != nil && w.host != h && (hPID <= 0 || w.runtimePID != hPID) {
			continue
		}
		if runtimeWorkerLineageValid(w, parent) && w.session != "" {
			if _, exists := roots[w.pid]; !exists {
				roots[w.pid] = w.session
				hosts[w.pid] = w.host
			}
		}
	}
	if len(roots) == 0 {
		return "", nil, false
	}
	for _, pid := range line {
		if id, ok := roots[pid]; ok {
			return id, hosts[pid], true
		}
	}
	return "", nil, false
}

// runtimeWorkerCaller: the process at the other end of c is session's own, when runtime rt reported the worker that
// runs it (runtime.assistant_pids, verified): one of the worker's descendants. Another process of rt's (an Agent's
// chat, another assistant conversation) does not get to name it. Without a report for session, or where the system
// does not tell who is at the other end (errNoPeer), the runtime's word stands, as in mcpAssistantOf.
func (n *Node) runtimeWorkerCaller(c net.Conn, rt *runtimeConn, session string) bool {
	matched := false
	var line []int
	for _, w := range n.runtimes.assistantWorkers() {
		if w.host != rt || w.session != session {
			continue
		}
		if !matched {
			pid, err := peerPID(c)
			if errors.Is(err, errNoPeer) {
				return true
			}
			if err != nil {
				return false
			}
			line = lineage(pid, parentPID)
			matched = true
		}
		if slices.Contains(line, w.pid) {
			return true
		}
	}
	return !matched
}

// runtimeCallerImpersonates: the process at the other end of c descends from an assistant worker runtime rt reported
// (runtime.assistant_pids, verified) for a conversation other than session, and from none of session's own: one
// conversation's process naming another's session. Without reported workers, without the caller's pid (errNoPeer) or
// when no reported worker is its ancestor, nothing says it is another conversation's, and the runtime's word stands.
func (n *Node) runtimeCallerImpersonates(c net.Conn, rt *runtimeConn, session string) bool {
	if rt == nil {
		return false
	}
	workers := n.runtimes.allAssistantWorkers()
	if len(workers) == 0 {
		return false
	}
	pid, err := peerPID(c)
	if err != nil {
		return false
	}
	validWorkers := make([]runtimeAssistantWorker, 0, len(workers))
	for _, w := range workers {
		if runtimeWorkerLineageValid(w, parentPID) {
			validWorkers = append(validWorkers, w)
		}
	}
	return otherAssistantWorker(validWorkers, rt, session, lineage(pid, parentPID), func(worker string) bool {
		return worker == session || n.canonicalAssistantSession(worker) == n.canonicalAssistantSession(session)
	})
}

// otherAssistantWorker: the nearest tracked worker of rt's in line (a caller and its ancestors) runs a
// conversation other than session (same tells a worker's session is session's).
func otherAssistantWorker(workers []runtimeAssistantWorker, rt *runtimeConn, session string, line []int, same func(worker string) bool) bool {
	entries := make([]runtimeextras.AssistantWorkerEntry, len(workers))
	for i, w := range workers {
		entries[i] = runtimeextras.NewAssistantWorkerEntry(w.host, w.pid, w.runtimePID, w.session)
	}
	return runtimeextras.OtherAssistantWorker(entries, rt, runtimeConnPID(rt), line, same)
}

// assistantSession: session is the one a process this node runs for the assistant goes to the hub with.
func (n *Node) assistantSession(session string) bool {
	for _, id := range n.localAssistantRoots() {
		if id == session {
			return true
		}
	}
	return false
}

// runtimeMayName: session, named by a process of runtime h (one that runs assistant conversations), can be one of
// them: not one this node runs itself, and, once a runtime lists it, h's assistant conversation (runtimeAssistantChat).
// One no runtime lists yet passes if it is shaped like a runtime's: a runtime's chat lists the tools as it starts,
// before the runtime lists it (integrations/antigravity).
func (n *Node) runtimeMayName(h *runtimeConn, session string) bool {
	if n.assistantSession(session) {
		return false
	}
	if isGuest, _, _, _, _ := n.guests(nil).Resolve(session, ""); isGuest {
		return runtimeSessionID(session) && h != nil && n.runtimeSupportsGuest(h) && n.runtimes != nil && n.runtimes.owns(h, session)
	}
	if _, _, known := n.runtimes.belongs(session); known {
		return n.runtimeAssistantChat(h, session)
	}
	return runtimeSessionID(session)
}

// runtimeAssistantChat: session is an assistant conversation that runtime h, one that runs them (caps.assistant), has.
func (n *Node) runtimeAssistantChat(h *runtimeConn, session string) bool {
	if h == nil || !h.assistant() || !n.runtimes.owns(h, session) || !n.runtimeAssistant(session) {
		return false
	}
	if isGuest, _, _, _, _ := n.guests(nil).Resolve(session, ""); isGuest && !n.runtimeSupportsGuest(h) {
		return false
	}
	return true
}

type assistantPrepareState struct {
	connectors        []string
	workGuide         bool
	workGuideFeatures nodeproto.WorkGuideFeatures
	settingsSkill     bool
	clis              map[string]string // command name → connector id
	mcpMounts         assistantwire.AssistantMCPMounts
	// trackKind is the kind of the directory's track as the manager last said it (assistant.prepare track_kind):
	// its processes' PERSONA_TRACK_KIND; "" from a manager that does not say it.
	trackKind string
	// categories is the comma-separated default information categories of the directory's track as the manager last
	// said them (assistant.prepare categories): its processes' PERSONA_CATEGORIES when categoriesKnown is true.
	categories      string
	categoriesKnown bool
	// guidedReference is set only when slim guided instructions are active; supervisionReference always holds the latest main reference.
	guidedReference, supervisionReference string
	// direct: the manager's direct prompt profile for this directory (assistant.prepare prompt_profile, direct_prompt.go).
	direct bool
}

// assistantPrepareDir gives prepare and running sessions the same key, including symlinked data directories.
func assistantPrepareDir(cwd string) string {
	if cwd == "" {
		return ""
	}
	return realPath(filepath.Clean(cwd))
}

// mayCall admits schedule tools or tools of a connector signed in as of the last assistant.prepare.
// cliCall verifies the assistant process before consulting it.
func (n *Node) mayCall(cwd, tool string) bool {
	if tool == "schedule_routine" || tool == "schedule_followup" {
		return true
	}
	return slices.ContainsFunc(n.signedInConnectors(cwd), func(id string) bool { return strings.HasPrefix(tool, id+"_") })
}

func verifiedSessionRequiredMsg(name string) string {
	return runtimeextras.VerifiedSessionRequiredMsg(name)
}

// cliCall runs one of an Agent's own tools (callerTools) as the Agent its pane or Codex thread names, or a connector
// call as the assistant's. The Agent's tools go to the hub as an Agent's call (assistant false), as `personad mcp`
// sends them for the same pane (hooks.go mcpCaller): the hub decides each one for that session (a task leader's
// task_plan, the decisions of the Agent's own to-do, …). A call that names no known Agent session gets the assistant's
// check below, unchanged; no Agent-side exception grants connector access.
func (n *Node) cliCall(ctx context.Context, c net.Conn, req sockRequest) proto.ToolResult {
	if err := n.awaitStateLoaded(ctx); err != nil || n.closedRuntimeWorkerCaller(c) {
		return toolVisibilityDenied()
	}
	boundAsst, isAsstCaller := n.assistantCaller(c)
	if !isAsstCaller && n.guestCaller(c) {
		return toolVisibilityDenied()
	}
	if !isAsstCaller && c != nil {
		if pid, err := peerPID(c); err == nil {
			if auth := n.authorizeDesktopCaller(ctx, lineage(pid, parentPID), req, req.SessionID, "cli"); auth.isDesktop {
				if auth.sessionID == "" {
					return proto.ErrorResult(proto.ToolErrorUnavailable, auth.refusalMsg, 0)
				}
				return n.callCLISession(ctx, c, req, auth.sessionID, false, false, true)
			}
		}
	}
	if slices.Contains(callerTools, req.Name) {
		session, t3Codex, assistant := "", "", false
		if isAsstCaller {
			// Check OS-verified assistant lineage before cliAgentCaller so an assistant or origin:inbox
			// worker can never spoof another pane or Codex thread via request parameters. Non-A2A agent
			// callerTools (task_plan, todo_decisions, …) stay unrouted here so they hit the assistant
			// refusal below (#12096) instead of borrowing a forged pane.
			if isVerifiedCLITool(req.Name) {
				session, assistant = n.a2aCaller(ctx, c, req, "")
				if session == "" {
					return proto.ErrorResult(proto.ToolErrorUnavailable, verifiedSessionRequiredMsg(req.Name), 0)
				}
				if assistant && req.Name == assistantwire.ArtifactToolName {
					session = n.canonicalAssistantSession(session)
				}
			}
		} else {
			session = n.cliAgentCaller(req)
			if isVerifiedCLITool(req.Name) {
				claimed := req.SessionID
				if claimed == "" && req.CodexThreadID != "" {
					claimed = session
				}
				session, assistant = n.a2aCaller(ctx, c, req, claimed)
				if session == "" {
					return proto.ErrorResult(proto.ToolErrorUnavailable, verifiedSessionRequiredMsg(req.Name), 0)
				}
			} else if line := n.peerLineage(c); len(line) > 0 {
				if t3, inT3 := n.t3codeCodexCaller(line, parentPID, req); inT3 {
					session = t3
					if t3 != "" {
						t3Codex = cmp.Or(req.CodexThreadID, outermostCodexThread(line))
					}
				} else if session == "" {
					var inRuntime bool
					if session, inRuntime = n.runtimeAgentCaller(line, req, ""); !inRuntime {
						session = n.runtimeClaudeCaller(line, req.Name == "report_to_supervisor" && req.CodexThreadID == "" && req.SessionID == "")
					}
				}
			}
		}
		if session != "" {
			res := n.callCLISession(ctx, c, req, session, assistant, isAsstCaller, false)
			if t3Codex != "" && req.Name == "report_to_supervisor" && peerSameUser(c) && res.IsError && (res.ErrorKind == proto.ToolErrorUnavailable || res.ErrorKind == proto.ToolErrorRateLimited) {
				return n.queueCLIReport(ctx, session, t3Codex, req, res)
			}
			return res
		}
		if req.Name == "task_spawn" {
			return proto.ErrorResult(proto.ToolErrorUnavailable, "task_spawn is not available: no Agent session is known for this pane or Codex thread", 0)
		}
	}
	if !isAsstCaller && strings.HasPrefix(req.Name, "onepassword_") {
		return proto.ErrorResult(proto.ToolErrorUnavailable, req.Name+" is not an available 1Password tool; use onepassword_vaults, onepassword_search, onepassword_item, or personad tool secret_store --from-file -", 0)
	}
	if !isAsstCaller {
		msg := "这个命令只能在助手的对话里用：这个进程不是 Persona 为助手起的"
		switch req.Name {
		case "kb_get", "kb_list", "kb_search", "kb_graph", "kb_relations", "kb_update":
			if id, assistant := n.a2aCaller(ctx, c, req, ""); !assistant && n.workerReportAllowed(id) && n.reportTodo(id) != "" {
				msg += `. Changing arguments won't help. Don't retry. Use personad tool kb_agent_search '{"query":"Why was rollout paused?"}' with one sentence (256 bytes max). Omit scope to search shared memory by meaning and get summary excerpts when enabled. For kb_agent_read, set path only to a value returned in paths. Ask your supervisor for missing material or updates.`
			}
		}
		return proto.ErrorResult(proto.ToolErrorUnavailable, msg, 0)
	}
	session := boundAsst
	if err := n.awaitStateLoaded(ctx); err != nil {
		return toolVisibilityDenied()
	}
	if isGuest, _, _, _, _ := n.guests(nil).Resolve(session, n.mcpCallerCwd(c, session)); isGuest {
		return toolVisibilityDenied()
	}
	ref, registered := n.Assistants().Current(session)
	cwd := ""
	if registered {
		if idn, _ := n.Assistants().Read(ref); idn.Cwd != "" {
			cwd = idn.Cwd
		}
	}
	if !registered {
		if st, ok := n.state.Get(session); ok && st.Cwd() != "" {
			cwd = st.Cwd()
		} else if s, _, ok := n.runtimes.rowOf(session); ok && s.Cwd != "" {
			cwd = s.Cwd
		} else if n.runtimeAssistant(session) {
			cwd = identity.AssistantDir(n.home)
		}
	}
	if !n.mayCall(cwd, req.Name) {
		return proto.ErrorResult(proto.ToolErrorUnavailable, req.Name+" is not available: the command line calls only the tools of the hub's connectors that are signed in", 0)
	}
	if req.Name == toolMailSaveAttachment { // writes on this machine (mailattachment.go)
		return n.saveMailAttachment(ctx, req.Args, session, true, false)
	}
	if n.peer == nil {
		return proto.ErrorResult(proto.ToolErrorUnavailable, "Persona hub error: not connected", 0)
	}
	var res proto.ToolResult
	params := map[string]any{"name": req.Name, "args": req.Args, "session_id": session, "assistant": true}
	n.putMCPCallerCwd(c, params, session)
	n.putSourcePermission(c, params, session, req.Name, req.Args)
	if origin := n.assistantOrigin(session); origin != "" {
		params["origin"] = origin
	}
	tvOwner := n.captureToolViewOwner(session)
	if err := n.peer.Call(ctx, "mcp.call", params, &res); err != nil {
		return proto.ErrorResult(proto.ToolErrorUnavailable, "Persona hub error: "+err.Error(), 0)
	}
	n.stripToolViewsForOwner(tvOwner, req.Name, &res)
	return res
}

// a2aCaller binds a shell or MCP process to a local execution session. The
// requested session alone is never sufficient to read another agent's mailbox.
func (n *Node) a2aCaller(ctx context.Context, c net.Conn, req sockRequest, claimed string) (string, bool) {
	if id, ok := n.assistantCaller(c); ok {
		n.mu.Lock()
		p := n.processes.Session(id)
		round := p != nil && p.StartedWith().ToolSet == roundToolSet
		n.mu.Unlock()
		if round && req.Name != assistantwire.ExpandEventTool {
			return "", false
		}
		return id, true
	}
	pid, err := peerPID(c)
	if err != nil {
		return "", false
	}
	return n.a2aAgentCallerCtx(ctx, pid, parentPID, req, claimed), false
}

// a2aAgentCallerOf resolves a non-assistant Agent caller from its peer process lineage and environment.
// It never grants assistant authority and never trusts a caller-supplied session_id on its own.
func (n *Node) a2aAgentCallerOf(pid int, parent func(int) (int, error), req sockRequest, claimed string) string {
	return n.a2aAgentCallerCtx(context.Background(), pid, parent, req, claimed)
}

func (n *Node) a2aAgentCallerCtx(ctx context.Context, pid int, parent func(int) (int, error), req sockRequest, claimed string) string {
	line := lineage(pid, parent)
	// A process inside a connected local runtime's tree (such as Antigravity's companion -> agy acp ->
	// mcp-proxy.mjs / run_command, or Antigravity Desktop's language_server -> run_command / mcp)
	// stays scoped to that runtime so it cannot pivot into another runtime, Codex thread, or ancestor pane.
	if id, inRuntime := n.runtimeAgentCaller(line, req, claimed); inRuntime {
		return id
	}
	envThread := outermostCodexThread(line)
	if req.CodexThreadID != "" || envThread != "" {
		if req.CodexThreadID != "" && envThread != "" && envThread != req.CodexThreadID {
			return ""
		}
		thread := envThread
		if thread == "" {
			// Request named a Codex thread whose env could not be read from the peer/ancestors
			// (for example, a restricted macOS binary). Accept only when a verified pane in the
			// caller's lineage runs this exact Codex thread — never trust the request alone and
			// never fall back to a stale pane belonging to another session.
			return n.verifiedCodexPaneCaller(ctx, line, req.Pane, req.CodexThreadID, claimed)
		}
		if id, inT3 := n.t3codeCodexThreadOf(thread, line, parent); inT3 {
			if id != "" && (claimed == "" || claimed == id || n.codexSessionMatchesThread(claimed, thread)) {
				return id
			}
			return ""
		}
		if id := n.taskCodexCaller(thread); id != "" {
			if (claimed == "" || claimed == id) && !n.isAssistantSession(id) {
				return id
			}
			return ""
		}
		if id := n.verifiedCodexPaneCaller(ctx, line, req.Pane, thread, claimed); id != "" {
			return id
		}
		if id := n.liveCodexAgentForThread(thread); id != "" && (claimed == "" || claimed == id) && !n.isAssistantSession(id) {
			return id
		}
		return ""
	}
	// Prefer a verified live Claude process in the caller's lineage over a pane
	// binding: a pane can be stale after /clear or host a nested Claude process,
	// and sourcePermission attributes permissions to the nearest live Claude PID.
	for _, ancestor := range line {
		if c, ok := n.liveClaudeForPID(ancestor); ok {
			if id, ok := n.claudeCallerSession(c, parent); ok && (claimed == "" || claimed == id || claimed == c.SessionID) {
				return id
			}
			return ""
		}
	}
	for _, ancestor := range line {
		if id := n.verifiedPaneAncestor(ancestor, req.Pane, claimed); id != "" {
			return id
		}
		if id := readClaudeSessionID(n.claudeDirsOwner().SessionFile(ancestor)); id != "" && (claimed == "" || claimed == id) && !n.isAssistantSession(id) {
			return id
		}
	}
	if req.Pane != "" {
		if id := n.paneCaller(req.Pane); id != "" && (claimed == "" || claimed == id) && !n.isAssistantSession(id) && n.paneMatchesHostProcesses(ctx, req.Pane, line) {
			return id
		}
	}
	return ""
}

// claudeCallerSession is the session live claude c calls as: its T3 Code thread (t3codeThreadOf), which Persona lists
// and whose A2A tasks, to-dos and cards these are, else its own Claude session. Nothing the caller says picks it. ok is
// false for an assistant conversation either way: its authority comes only from assistantCaller.
func (n *Node) claudeCallerSession(c claudeProc, parent func(int) (int, error)) (string, bool) {
	if n.isAssistantSession(c.SessionID) {
		return "", false
	}
	if t := n.t3codeThreadOf(c, parent); t != "" {
		return t, !n.isAssistantSession(t) && !n.runtimeAssistant(t)
	}
	return c.SessionID, true
}

// runtimeClaudeCaller resolves the nearest live Claude ancestor in line: its T3 Code thread, or when allowOutside
// is true (only report_to_supervisor with no claimed session/Codex thread), its verified outside Claude session.
func (n *Node) runtimeClaudeCaller(line []int, allowOutside bool) string {
	for _, pid := range line {
		if c, ok := n.liveClaudeForPID(pid); ok {
			if id, ok := n.claudeCallerSession(c, parentPID); ok && (allowOutside || id != c.SessionID) {
				return id
			}
			return ""
		}
	}
	return ""
}

// outermostCodexThread returns the CODEX_THREAD_ID carried by the ancestor closest to the root in line.
func outermostCodexThread(line []int) string {
	return runtimeextras.OutermostEnv(line, "CODEX_THREAD_ID", paneEnvOfPID)
}

func isVerifiedCLITool(name string) bool {
	return assistantwire.IsA2ATool(name) || name == assistantwire.ExpandEventTool || name == assistantwire.AgentCommunicationTool || name == "secret_store" || isOnePasswordReadTool(name) || name == assistantwire.ArtifactToolName || strings.HasPrefix(name, "resource_")
}

func (n *Node) callCLISession(ctx context.Context, c net.Conn, req sockRequest, session string, assistant, isAsstCaller, desktop bool) proto.ToolResult {
	if n.peer == nil {
		return proto.ErrorResult(proto.ToolErrorUnavailable, "Persona hub error: not connected", 0)
	}
	if !desktop {
		if err := n.awaitStateLoaded(ctx); err != nil {
			return toolVisibilityDenied()
		}
	}
	var res proto.ToolResult
	isGuest, _, guestKind, guestTools, _ := n.guests(nil).Resolve(session, n.mcpCallerCwd(c, session))
	paneGuest := !desktop && !isAsstCaller && req.SessionID == "" && req.Pane != "" && session == n.paneCaller(req.Pane)
	if isGuest && ((!desktop && !isAsstCaller && !paneGuest) || !assistantguest.ToolAllowed(guestKind, guestTools, req.Name)) {
		return toolVisibilityDenied()
	}
	mcpSID := session
	if isGuest {
		mcpSID = n.guests(nil).MCPSessionID(session)
	}
	params := assistantwire.LocalToolCallParams(req.Name, req.Args, mcpSID, assistant, isGuest)
	if !desktop {
		if assistantwire.IsResourceLaneTool(req.Name) {
			params["verified_lane_caller"] = true
		}
		if req.Name == assistantwire.ExpandEventTool {
			params["verified_event_caller"] = true
		}
	}
	n.putMCPCallerCwd(c, params, session)
	n.putSourcePermission(c, params, session, req.Name, req.Args)
	if !desktop {
		if origin := n.assistantOrigin(session); origin != "" {
			params["origin"] = origin
		}
	}
	tvOwner := n.captureToolViewOwner(session)
	if err := n.peer.Call(ctx, "mcp.call", params, &res); err != nil {
		return proto.ErrorResult(proto.ToolErrorUnavailable, "Persona hub error: "+err.Error(), 0)
	}
	n.stripToolViewsForOwner(tvOwner, req.Name, &res)
	return res
}

func (n *Node) t3codeCodexCaller(line []int, parent func(int) (int, error), req sockRequest) (string, bool) {
	envThread := outermostCodexThread(line)
	if envThread == "" && req.CodexThreadID == "" {
		return "", false
	}
	if envThread == "" || (req.CodexThreadID != "" && envThread != req.CodexThreadID) {
		_, inT3 := n.t3codeCodexThreadOf("", line, parent)
		return "", inT3
	}
	return n.t3codeCodexThreadOf(envThread, line, parent)
}

func (n *Node) peerLineage(c net.Conn) []int {
	if c != nil {
		if pid, err := peerPID(c); err == nil {
			return lineage(pid, parentPID)
		}
	}
	return nil
}

// codexSessionMatchesThread reports whether public session id represents raw Codex thread.
func (n *Node) codexSessionMatchesThread(id, thread string) bool {
	if id == "" || !validID(thread) {
		return false
	}
	if id == thread {
		return true
	}
	if src, ok := n.codexSource(id); ok && src.thread == thread {
		return true
	}
	if r := n.codices; r != nil && strings.HasPrefix(id, "c0de-") {
		r.mu.Lock()
		legacy := r.config.LegacyHome
		homes := slices.Clone(r.config.Homes)
		for _, h := range r.byPane {
			if h != "" && !slices.Contains(homes, h) {
				homes = append(homes, h)
			}
		}
		r.mu.Unlock()
		for _, home := range homes {
			if codexSourceID(home, thread, legacy) == id {
				return true
			}
		}
	}
	return false
}

// panesForKnownPID returns known panes whose verified live process PID equals pid, without
// reading process environments (for example on macOS where SIP shells or Hardened Runtime
// binaries hide environment blocks from kern.procargs2 / ps -E).
func (n *Node) panesForKnownPID(pid int) []string {
	if pid <= 1 || slices.Contains(nodeLineage(), pid) {
		return nil
	}
	type checkedPane struct {
		pane, start string
	}
	var out []string
	add := func(pane string) {
		if pane != "" && !slices.Contains(out, pane) {
			out = append(out, pane)
		}
	}
	var codexChecks []checkedPane
	var claudePanes []string
	n.mu.Lock()
	for _, a := range n.panes.View().Agents() {
		if a.PaneID != "" && a.ForegroundPID == pid {
			add(a.PaneID)
		}
	}
	for pane, cached := range n.codexPanePIDs {
		if cached.pid == pid {
			codexChecks = append(codexChecks, checkedPane{pane: pane, start: cached.start})
		}
	}
	for pane, c := range n.panePIDs {
		if c.pid == pid {
			claudePanes = append(claudePanes, pane)
		}
	}
	n.mu.Unlock()
	if r := n.codices; r != nil {
		r.mu.Lock()
		for pane, rpid := range r.byPanePID {
			if rpid == pid {
				codexChecks = append(codexChecks, checkedPane{pane: pane, start: r.byPanePIDStart[pane]})
			}
		}
		r.mu.Unlock()
	}
	if len(codexChecks) > 0 {
		mark := procStartMarkOf(pid)
		for _, c := range codexChecks {
			if c.start == "" || (mark != "" && mark == c.start) {
				add(c.pane)
			}
		}
	}
	if len(claudePanes) > 0 && readClaudeSessionID(n.claudeDirsOwner().SessionFile(pid)) != "" {
		for _, pane := range claudePanes {
			add(pane)
		}
	}
	return out
}

// paneMatchesHostProcesses asks the pane's terminal engine for its live foreground PIDs and checks
// whether at least one belongs to the kernel-verified caller lineage.
func (n *Node) paneMatchesHostProcesses(ctx context.Context, pane string, line []int) bool {
	if pane == "" || len(line) == 0 || n.hosts == nil {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	pids, err := n.paneProcesses(lookupCtx, pane)
	if err != nil || len(pids) == 0 {
		return false
	}
	nodeAncestors := nodeLineage()
	for _, p := range pids {
		if p > 1 && slices.Contains(line, p) && !slices.Contains(nodeAncestors, p) {
			return true
		}
	}
	return false
}

// verifiedPaneAncestor checks whether ancestor belongs to a known Agent pane (matching reqPane when
// provided, or any verified pane on ancestor when the child's environment stripped the pane variable).
func (n *Node) verifiedPaneAncestor(ancestor int, reqPane, claimed string) string {
	match := func(pane string) string {
		if id := n.paneCaller(pane); id != "" && (claimed == "" || claimed == id) && !n.isAssistantSession(id) {
			return id
		}
		return ""
	}
	if id := runtimeextras.FirstMatchingPaneSession(n.panesOfPID(ancestor), reqPane, match); id != "" {
		return id
	}
	return runtimeextras.FirstMatchingPaneSession(n.panesForKnownPID(ancestor), reqPane, match)
}

// verifiedCodexPaneCaller checks whether a verified pane in line runs the exact Codex thread.
// Unlike verifiedPaneAncestor, it refuses any pane whose session does not match thread so a
// shared Codex daemon's stale inherited pane can never be attributed to another thread.
func (n *Node) verifiedCodexPaneCaller(ctx context.Context, line []int, reqPane, thread, claimed string) string {
	if !validID(thread) {
		return ""
	}
	matchPane := func(pane string) string {
		if id := n.paneCaller(pane); id != "" && n.codexSessionMatchesThread(id, thread) && (claimed == "" || claimed == id) && !n.isAssistantSession(id) {
			return id
		}
		return ""
	}
	for _, ancestor := range line {
		if id := runtimeextras.FirstMatchingPaneSession(n.panesOfPID(ancestor), reqPane, matchPane); id != "" {
			return id
		}
	}
	for _, ancestor := range line {
		if id := runtimeextras.FirstMatchingPaneSession(n.panesForKnownPID(ancestor), reqPane, matchPane); id != "" {
			return id
		}
	}
	if reqPane != "" {
		if id := matchPane(reqPane); id != "" && n.paneMatchesHostProcesses(ctx, reqPane, line) {
			return id
		}
	}
	// HiShell denies other processes' environ. Classic herdr may report only
	// the shell PID (tty_nr is zero), even with Codex running in the pane.
	if osproc.IsHarmonyOS() && n.hosts != nil {
		lookup, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return n.harmonyCodexCaller(reqPane, thread, claimed, func(pane string) bool {
			h, ref, err := n.paneHost(pane)
			classic, ok := h.(*herdrHost)
			if err != nil || !ok {
				return false
			}
			return classic.MatchesShellLineage(lookup, ref.ID, line, nodeLineage(), agentExecutableOnDisk("codex"), processExecPath)
		})
	}
	return ""
}

// Restrict the fallback to a live Codex binding, never a cached pane, and
// check again after the herdr RPC in case the pane changed hands.
func (n *Node) harmonyCodexCaller(reqPane, thread, claimed string, verify func(string) bool) string {
	for _, pane := range n.livePanes() {
		if reqPane != "" && pane != reqPane {
			continue
		}
		id := n.sessionOfPane(pane)
		if id == "" || (claimed != "" && claimed != id) || !n.codexSessionMatchesThread(id, thread) || n.isAssistantSession(id) {
			continue
		}
		codex := n.panes.View().Agent(id).Agent == "codex"
		if codex && verify(pane) && n.sessionOfPane(pane) == id {
			return id
		}
	}
	return ""
}

// liveCodexAgentForThread resolves a live Codex agent entry directly when the Codex rollout index
// has not yet registered thread in n.codices.threads.
func (n *Node) liveCodexAgentForThread(thread string) string {
	if !validID(thread) {
		return ""
	}
	if a, ok := n.panes.View().AgentOK(thread); ok && a.Agent == "codex" {
		return thread
	}
	return ""
}

// runtimeAgentCaller binds a connected local runtime's non-assistant Agent process (e.g., Antigravity's
// mcp-proxy.mjs / personad mcp or run_command shell calling personad tool, or Antigravity Desktop's
// language_server -> run_command / direct MCP child) to the session owned by that runtime.
// It walks strictly below the runtime/host process outermost-first so a shell's runtime-injected
// conversation binding cannot be overridden by deeper child processes.
func (n *Node) runtimeAgentCaller(line []int, req sockRequest, claimed string) (string, bool) {
	h, runtimeIdx := n.runtimes.localIn(line)
	if h == nil || runtimeIdx <= 0 {
		if hosts := n.agyDesktopHostPIDs(); len(hosts) > 0 {
			h, runtimeIdx = n.runtimes.localAgyDesktopIn(line, hosts)
		}
	}
	if h == nil || runtimeIdx <= 0 {
		return "", false
	}
	id := ""
	if pinned := n.runtimes.sessionForPID(h, line[runtimeIdx]); pinned != "" {
		id = pinned
	} else {
		for i := runtimeIdx - 1; i >= 0; i-- {
			env := paneEnvOfPID(line[i])
			if len(env) == 0 {
				continue
			}
			if raw := env[agyConversationEnv]; raw != "" && h.isAgyRuntime() {
				id = n.runtimeAgySession(h, raw)
				break
			}
			if sid := runtimeEnvSessionID(env); sid != "" {
				id = sid
				break
			}
		}
	}
	// A shared MCP stdio server spawned directly by a verified desktop host process (runtimeIdx == 1,
	// no intermediate user shell) may supply a per-call conversation ID from MCP tools/call _meta.
	if req.MCPConversationID != "" {
		if !h.isAgyRuntime() || runtimeIdx != 1 {
			if id == "" {
				return "", true
			}
			if metaID := n.runtimeAgySession(h, req.MCPConversationID); metaID != id {
				return "", true
			}
		} else if id == "" {
			id = n.runtimeAgySession(h, req.MCPConversationID)
		} else if metaID := n.runtimeAgySession(h, req.MCPConversationID); metaID != id {
			return "", true
		}
	}
	owned := false
	if id != "" {
		if h.isAgyDesktopRuntime() || req.Name == "secret_store" { // a closed or historical session never gets a secret_store caller
			owned = n.runtimes.ownsLive(h, id)
		} else {
			owned = n.runtimes.owns(h, id)
		}
	}
	if !owned {
		return "", true
	}
	if n.isAssistantSession(id) || n.runtimeAssistant(id) {
		return "", true
	}
	if claimed != "" && claimed != id {
		return "", true
	}
	return id, true
}

func (h *runtimeConn) isAgyRuntime() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Runtime == agyRuntimeID || h.hello.Agent == agyAgent ||
		h.hello.Runtime == agyDesktopRuntimeID || h.hello.Agent == agyDesktopRuntimeID
}

func (n *Node) runtimeAgySession(h *runtimeConn, raw string) string {
	if !sessionassistant.UUIDPattern.MatchString(raw) {
		return ""
	}
	if h.isAgyDesktopRuntime() {
		desktopID := agyDesktopPrefix + strings.ToLower(raw)
		if n.runtimes.ownsLive(h, desktopID) {
			return desktopID
		}
		return n.runtimes.uniqueLiveSessionWithSuffix(h, "-"+strings.ToLower(raw))
	}
	standard := agyAgent + "-" + raw
	if n.runtimes.owns(h, standard) {
		return standard
	}
	return n.runtimes.uniqueSessionWithSuffix(h, "-"+raw)
}

// cliAgentCaller is the Agent session a command line's call of an Agent's own tool comes from: the one its Codex
// thread names when it names one, else the one in its pane (paneCaller); "" when none is known. The request's own
// session and assistant fields are never read: the node, not the caller, says whose call it is.
func (n *Node) cliAgentCaller(req sockRequest) string {
	if req.CodexThreadID != "" {
		return n.taskCodexCaller(req.CodexThreadID)
	}
	return n.paneCaller(req.Pane)
}

// Codex's shared daemon can inherit a different pane's environment. A tool's per-turn thread id takes precedence;
// resolve it to exactly one public session, including non-default Codex homes, and never fall back to a stale pane.
func (n *Node) taskCodexCaller(thread string) string {
	if n.codices == nil || !validID(thread) {
		return ""
	}
	n.codices.mu.Lock()
	defer n.codices.mu.Unlock()
	found := ""
	for id, src := range n.codices.threads {
		if src.thread == thread {
			if found != "" {
				return "" // identical raw thread ids in different Codex homes are ambiguous
			}
			found = id
		}
	}
	return found
}

// signedInConnectors are this directory's signed-in connectors as of its last assistant.prepare: whose built-in
// skills the assistant gets (assistantskills.Requires). An unprepared directory gets none.
func (n *Node) signedInConnectors(cwd string) []string {
	return n.skillSelection(cwd).Connectors
}

func (n *Node) skillSelection(cwd string) assistantskills.Selection {
	key := assistantPrepareDir(cwd)
	n.mu.Lock()
	state, prepared := n.assistantPrepared[key]
	n.mu.Unlock()
	if !prepared {
		// A resumed process may precede the first prepare after a node restart.
		// Only Persona's own installation stamp can carry the guide across it.
		state.workGuide = assistantskills.WorkGuideInstalled(filepath.Join(cwd, ".claude", "skills"))
	}
	return assistantskills.Selection{Connectors: slices.Clone(state.connectors), WorkGuide: state.workGuide,
		WorkGuideFeatures: state.workGuideFeatures, SettingsSkill: state.settingsSkill}
}

// syncRuntimeSkillDir refreshes one runtime's native skills when an Assistant starts.
func (n *Node) syncRuntimeSkillDir(cwd, dir string) {
	n.assistantState.assistantSkillsMu.Lock()
	defer n.assistantState.assistantSkillsMu.Unlock()
	if err := assistantskills.Sync(dir, assistantskills.UserDir(), n.skillSelection(cwd), n.logger.Printf); err != nil {
		n.logger.Printf("assistant: skills: %v", err)
	}
}

// syncAssistantSkills provisions native skills and connector commands during prepare. Both runtimes need the
// always-available views guide before the node selects compact instructions; the optional work guide follows selection.
func (n *Node) syncAssistantSkills(cwd string) error {
	selection := n.skillSelection(cwd)
	dirs := []string{filepath.Join(cwd, ".claude", "skills"), filepath.Join(cwd, ".agents", "skills")}
	var syncErr error
	for _, d := range dirs {
		if err := assistantskills.Sync(d, assistantskills.UserDir(), selection, n.logger.Printf); err != nil {
			syncErr = errors.Join(syncErr, err)
		}
	}
	nodeassistant.WriteCLIs(n.assistantBin(cwd), n.bin, n.connectorCLIs(cwd))
	return syncErr
}

// connectorCLIs are this directory's signed-in connectors' command lines as of its last assistant.prepare.
func (n *Node) connectorCLIs(cwd string) map[string]string {
	key := assistantPrepareDir(cwd)
	n.mu.Lock()
	defer n.mu.Unlock()
	return maps.Clone(n.assistantPrepared[key].clis)
}

// assistantBin keeps the default assistant's existing PATH; every other directory gets its own wrappers so preparing
// one manager cannot remove another's commands or change which connector a shared command name calls.
func (n *Node) assistantBin(cwd string) string {
	key := assistantPrepareDir(cwd)
	if key == assistantPrepareDir(assistantguest.AssistantDirOf(n.dir, n.home, ".persona/assistant")) {
		return filepath.Join(n.dir, "assistant-bin")
	}
	return filepath.Join(n.dir, "assistant-bins", fmt.Sprintf("%x", sha256.Sum256([]byte(key))))
}

func (n *Node) skillMachineID() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.machineID
}

func skillRuntimeView(h *runtimeConn) localext.SkillRuntime {
	if h == nil {
		return localext.NewRuntimeView("", "", false, false)
	}
	view := localext.NewRuntimeView(h.id(), h.agent(), h.assistant(), true)
	view.Serial = h.serial
	return view
}

// skillBaseFacts reads identity and session state. The owner picks a branch
// before profile selection, settings reads or a CLI probe.
func (n *Node) skillBaseFacts(in localext.SkillRequest) localext.SkillFacts {
	id := in.SessionID
	var f localext.SkillFacts
	f.Machine = in.Machine
	isGuest, _, _, _, _ := n.guests(nil).Resolve(id, in.Cwd)
	f.Guest = isGuest
	f.RuntimeAssistant = n.runtimeAssistant(id)
	f.RuntimeSessionID = runtimeSessionID(id)
	if n.state != nil {
		if st, ok := n.state.Get(id); ok {
			f.Launcher, f.HasLauncher = st.Launcher(), true
		}
	}
	if id != "" && n.runtimes != nil {
		if h, _, _ := n.runtimes.belongs(id); h != nil {
			f.OwnerRuntime = skillRuntimeView(h)
		}
	}
	f.Home = n.home
	return f
}

// fillSkillBranch resolves the effective target from plain facts and then
// reads only that branch's external facts. The decision stays in localext;
// the root performs the owner reads (profile selection, settings, shell and
// live process) the resolved branch needs.
func (n *Node) fillSkillBranch(ctx context.Context, in localext.SkillRequest, f localext.SkillFacts) (localext.SkillRequest, localext.SkillFacts, error) {
	// These descriptors belong to the requested launcher or the saved
	// candidate. Only the owner decides whether that candidate is usable.
	candidate := cmp.Or(in.Launcher, f.Launcher)
	f.AssistantRuntime = skillRuntimeView(n.assistantRuntime(candidate))
	f.RuntimeOf = skillRuntimeView(n.runtimeOf(candidate))
	if m, ok := n.managed.Launcher(candidate); ok {
		f.ManagedAgent, f.ManagedFound = m.AgentType(), true
	}
	target, err := localext.ResolveTarget(in, f)
	if err != nil {
		return in, f, err
	}
	// Keep an omitted launcher distinct from an explicit one. A runtime
	// known only by its session can supply the former but cannot vouch for
	// the latter when the recorded launcher has been cleared.
	f.Fingerprint = n.catalogFingerprint(target.Launcher)
	if target.Agy {
		// The sync is a filesystem side effect that must happen before
		// discovery; inspection is read-only and never syncs.
		f.PreparedDirectory = n.assistantDirectoryPrepared(in.Cwd)
		if localext.ShouldSyncRuntimeSkills(in.ReadOnly, f.PreparedDirectory) {
			n.assistantRuntimeSkills(in.Cwd)
		}
		return in, f, nil
	}
	f.AgentFamily, f.AgentError = n.assistantAgent(ctx, target.Launcher)
	plan := localext.PlanKind(f.AgentFamily)
	if f.AgentError == nil && plan.Claude {
		selected, perr := n.selectProfile(ctx, in.SessionID, target.Launcher, in.ConfigDir, in.SessionID != "")
		if perr != nil {
			return in, f, perr
		}
		// The normalized profile selection is part of the historical scope
		// identity, so it is written back to the request before Catalog binds
		// skill IDs.
		in.ConfigDir = selected
		f.ProfileDir = n.profiles().ConfigDir(target.Launcher, selected)
		f.OwnSettings = n.launcherOwnSettings(ctx, target.Launcher)
		f.ManagedPaths = localext.NewManagedSettingsPaths(
			claudeManagedSettings, claudeManagedSettingsDirs,
			claudeLinuxManagedSettings, claudeLinuxManagedSettingsDirs)
		f.UserOverrides = n.userSkillsOff(f.ProfileDir, in.Cwd)
	} else if f.AgentError == nil && plan.Codex {
		n.fillCodexSkillFacts(in.SessionID, in.Cwd, target.Launcher, &f)
	}
	return in, f, nil
}

func (n *Node) fillCodexSkillFacts(id, cwd, launcher string, f *localext.SkillFacts) {
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p != nil && p.Alive() && p.Codex() != nil {
		start := p.StartedWith()
		f.CodexLive, f.CodexLauncher, f.CodexCwd, f.CodexCaller = true, start.Launcher, start.Cwd, p.Codex()
	}
	f.RealCwd = n.realDir(cwd)
	if f.HasLiveCodex(launcher, cwd) {
		return
	}
	f.Shell, f.ShellError = interactiveShell()
	if f.ShellError == nil {
		f.ShellFlag = shellFlag(f.Shell)
		f.LauncherCommand = n.launcherCommand(launcher)
	}
}

// skillCatalogFor builds the request's base facts and fills the resolved
// branch. It is the two-phase entry used by assistant selection and the
// explicit skills.list/inspect catalog reads.
func (n *Node) skillCatalogFor(ctx context.Context, in localext.SkillRequest) (localext.SkillRequest, localext.SkillFacts, error) {
	f := n.skillBaseFacts(in)
	return n.fillSkillBranch(ctx, in, f)
}

func (n *Node) selectedSkills(ctx context.Context, id, cwd, launcher, text string, execution modelExecution) ([]assistantskills.Entry, error) {
	hasMentions, err := localext.HasMentions(text)
	if err != nil {
		return nil, localext.SelectionError(err)
	}
	if !hasMentions {
		return nil, nil
	}
	owner := localext.OwnerFromContext(ctx)
	in := localext.NewRequest(owner, n.skillMachineID(), id, cwd, launcher, execution.ConfigDir)
	in, f, err := n.skillCatalogFor(ctx, in)
	if err != nil {
		return nil, localext.SelectionError(err)
	}
	return localext.SelectMentionsRequest(ctx, in, f, text)
}

func (n *Node) sessionSkillCatalog(ctx context.Context, owner, id string) (assistantskills.Catalog, error) {
	f, err := n.prepareSessionFacts(ctx, owner, id)
	if err != nil {
		return assistantskills.Catalog{}, localext.SelectionError(err)
	}
	return localext.SessionCatalog(ctx, owner, id, f)
}

func (n *Node) sessionSelectedSkills(ctx context.Context, id, text string) ([]assistantskills.Entry, error) {
	hasMentions, err := localext.HasMentions(text)
	if err != nil {
		return nil, localext.SelectionError(err)
	}
	if !hasMentions {
		return nil, nil
	}
	owner := localext.OwnerFromContext(ctx)
	f, err := n.prepareSessionFacts(ctx, owner, id)
	if err != nil {
		return nil, localext.SelectionError(err)
	}
	return localext.SelectSessionMentions(ctx, id, text, f)
}

// sessionBaseFacts reads the session/pane/thread identity facts without any
// profile, settings or process probe.
func (n *Node) sessionBaseFacts(ctx context.Context, owner, id string) localext.SkillFacts {
	in := localext.NewRequest(owner, n.skillMachineID(), id, "", "", "")
	f := n.skillBaseFacts(in)
	f.AssistantSession = n.isAssistantSession(id)
	if c, t, err := n.codexOwnerCtx(ctx, id); err == nil && c != nil {
		f.ThreadOK, f.ThreadCwd, f.ThreadHome, f.ThreadGen, f.ThreadCaller =
			true, t.cwd, c.spec.Home, c.generation, c.wire
		return f
	}
	if a, ok := n.agent(id); ok {
		f.PaneLive, f.PaneAgent, f.PaneCwd, f.PaneID = true, a.Agent, a.Cwd, a.PaneID
	}
	f.PendingSwitch = n.switching().Pending(id) != nil
	if h, _, err := n.paneHost(f.PaneID); err == nil && h != nil {
		f.PaneKind, f.PaneKindOK = h.Kind(), true
	}
	if f.PaneLive && f.Launcher == "" {
		f.InferredLauncher = n.inferLauncher(id)
	}
	return f
}

// prepareSessionFacts decides the session source in memory and fills branch
// facts only for the live Claude pane that asks for a catalog.
func (n *Node) prepareSessionFacts(ctx context.Context, owner, id string) (localext.SkillFacts, error) {
	f := n.sessionBaseFacts(ctx, owner, id)
	plan := localext.PlanSession(owner, id, f)
	if !plan.Pane {
		return f, nil
	}
	// A live pane can be in a guest directory even when the saved row is not.
	f.Guest, _, _, _, _ = n.guests(nil).Resolve(id, f.PaneCwd)
	in := localext.NewRequest(owner, f.Machine, id, f.PaneCwd, plan.Launcher, "")
	in, f, err := n.fillSkillBranch(ctx, in, f)
	f.SelectedConfigDir = in.ConfigDir
	return f, err
}

func (n *Node) skillsList(ctx context.Context, raw json.RawMessage) (any, error) {
	var req struct {
		localext.SkillRequest
		Catalog bool `json:"catalog"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	if req.Catalog {
		in, f, err := n.skillCatalogFor(ctx, req.SkillRequest)
		if err != nil {
			return nil, err
		}
		return localext.Catalog(ctx, in, f)
	}
	cwd := req.Cwd
	if cwd == "" {
		cwd = assistantguest.AssistantDirOf(n.dir, n.home, ".persona/assistant")
		key := assistantPrepareDir(cwd)
		n.mu.Lock()
		if _, prepared := n.assistantPrepared[key]; !prepared && len(n.assistantPrepared) == 1 {
			for dir := range n.assistantPrepared {
				cwd = dir
			}
		}
		n.mu.Unlock()
	}
	return localext.ListSkills(n.skillSelection(cwd)), nil
}

func (n *Node) inspectSkillRPC(ctx context.Context, in assistantwire.SkillInspectRequest) (assistantwire.SkillInspection, error) {
	req, refusal := localext.PlanInspection(in)
	if refusal != nil {
		return *refusal, nil
	}
	var f localext.SkillFacts
	switch in.Scope {
	case assistantwire.SkillInspectCLI:
		var err error
		req, f, err = n.skillCatalogFor(ctx, req)
		if err != nil {
			return localext.EmptyInspection(assistantwire.SkillInspectUnavailable), nil
		}
	case assistantwire.SkillInspectShared:
		f.Selection = n.skillSelection(in.Cwd)
	}
	return localext.Inspect(ctx, in, req, f), nil
}

func (n *Node) applyAgentSkills(_ context.Context, p nodeproto.AgentSkillsApply) (nodeproto.AgentSkillsApplied, error) {
	applied, skipped, err := localext.ApplyAgentSkills(p, n.pluginRoot())
	if err != nil {
		return nodeproto.AgentSkillsApplied{}, err
	}
	if skipped != nil {
		n.logger.Printf("agent skills: %v", skipped)
	}
	return applied, nil
}

func init() {
	nodeRequest("skills.list", (*Node).skillsList)
	nodeRPC(assistantwire.DeviceSkillInspect, (*Node).inspectSkillRPC)
	nodeRPC(nodeproto.MethodAgentSkillsApply, (*Node).applyAgentSkills)
}
