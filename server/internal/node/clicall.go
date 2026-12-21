package node

import (
	"context"
	"crypto/sha256"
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
	"github.com/nwverse/persona/server/internal/nodecmd/localrpc"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// A connector's command line (personad tool, internal/toolcli) reaches the hub through the node's socket like the MCP
// server, but the node, not the caller, says whether the assistant is asking. Only an assistant's own process or a
// verified runtime worker, or one of their descendants (its Bash tool), gets the assistant's tools. Any other caller
// (an agent, a program run by hand) is refused; so is a system where the other end of a socket cannot be known.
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

// assistantOriginInLine resolves the nearest assistant conversation in process lineage line, reporting whether it
// belongs to a local assistantProc (local=true) rather than an attested runtime worker. It stops at any tracked
// runtime worker (closed, revoked, or unbound) so a descendant of a runtime worker can never escalate to an outer
// local assistant process.
func (n *Node) assistantOriginInLine(line []int, parent func(int) (int, error)) (id string, local bool, ok bool) {
	localRoots := n.localAssistantRoots()
	activeBound := map[int]string{}
	allTracked := map[int]struct{}{}
	if n.runtimes != nil {
		for _, worker := range n.runtimes.assistantWorkers() {
			if runtimeWorkerLineageValid(worker, parent) && n.runtimeWorkerBoundToSession(worker.host, worker.session) {
				activeBound[worker.pid] = worker.session
			}
		}
		for _, worker := range n.runtimes.allAssistantWorkersWithParent(parent) {
			if runtimeWorkerLineageValid(worker, parent) && worker.session != "" {
				allTracked[worker.pid] = struct{}{}
			}
		}
	}
	for _, p := range line {
		if id, ok := localRoots[p]; ok {
			return id, true, true
		}
		if id, ok := activeBound[p]; ok {
			return id, false, true
		}
		if _, tracked := allTracked[p]; tracked {
			return "", false, false
		}
	}
	return "", false, false
}

// assistantIn is the assistant conversation whose process is one of pids, the first one found.
func assistantIn(pids []int, roots map[int]string) (string, bool) {
	for _, p := range pids {
		if id, ok := roots[p]; ok {
			return id, true
		}
	}
	return "", false
}

func strictDescendant(pid, ancestor int, parent func(int) (int, error)) bool {
	if pid <= 1 || ancestor <= 1 || pid == ancestor {
		return false
	}
	return slices.Contains(lineage(pid, parent)[1:], ancestor)
}

// lineage is pid and its ancestors, nearest first, as far as parent tells: up to ancestorsMost, init not included.
func lineage(pid int, parent func(int) (int, error)) []int {
	var out []int
	for range ancestorsMost {
		out = append(out, pid)
		next, err := parent(pid)
		if err != nil || next <= 1 || next == pid {
			break
		}
		pid = next
	}
	return out
}

// nodeLineage is this node's process and its ancestors (a variable for tests, whose runtimes run in the node's
// process).
var nodeLineage = func() []int { return lineage(os.Getpid(), parentPID) }

func (n *Node) runtimeWorkerBoundToSession(h *runtimeConn, session string) bool {
	if h == nil || !h.assistant() || session == "" {
		return false
	}
	if isGuest, _, kind, tools, _ := n.guestSessionInfo(session, ""); isGuest {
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
		if checkGuestToolsForKind(kind, tools) == nil {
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
	add := func(id string, p *assistantProc) {
		// A process that has exited, or whose Wait has returned, no longer owns its pid: the system may have given it
		// to another process, which must not speak as this conversation.
		if p == nil || p.cmd == nil || p.cmd.Process == nil || !p.attributable() {
			return
		}
		if id == "" && p.cx != nil {
			id = p.cx.key
		}
		if id != "" {
			found[p.cmd.Process.Pid] = root{id, p.pidStart}
		}
	}
	n.mu.Lock()
	for id, p := range n.processes.Active() {
		add(id, p)
	}
	for _, p := range n.processes.Keys() {
		add(p.id, p)
	}
	if n.spare != nil {
		add(n.spare.id, n.spare)
	}
	n.mu.Unlock()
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
	localRoots := n.localAssistantRoots()
	type boundWorker struct {
		session string
		host    *runtimeConn
	}
	activeBound := map[int]boundWorker{}
	allTracked := map[int]struct{}{}
	if n.runtimes != nil {
		for _, w := range n.runtimes.assistantWorkers() {
			if runtimeWorkerLineageValid(w, parent) && n.runtimeWorkerBoundToSession(w.host, w.session) {
				activeBound[w.pid] = boundWorker{session: w.session, host: w.host}
			}
		}
		for _, w := range n.runtimes.allAssistantWorkersWithParent(parent) {
			if runtimeWorkerLineageValid(w, parent) && w.session != "" {
				allTracked[w.pid] = struct{}{}
			}
		}
	}
	for _, p := range line {
		if id, ok := localRoots[p]; ok {
			return id, nil, true
		}
		if bw, ok := activeBound[p]; ok {
			return bw.session, bw.host, true
		}
		if _, tracked := allTracked[p]; tracked {
			// Never fall through to an outer assistant process or runtimeMayName for any tracked runtime
			// worker (active, closed, revoked, ownership-lost, non-guest-capable, or non-assistant) that
			// did not bind above.
			return "", nil, false
		}
	}
	if h := n.runtimes.assistantIn(line); h != nil {
		if n.runtimeMayName(h, session) {
			return session, h, true
		}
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
	rtPID := runtimeConnPID(rt)
	for _, pid := range line {
		matchedSelf := false
		matchedOther := false
		for _, w := range workers {
			if w.pid != pid || (w.host != rt && (rtPID <= 0 || w.runtimePID != rtPID)) {
				continue
			}
			if same(w.session) {
				matchedSelf = true
			} else {
				matchedOther = true
			}
		}
		if matchedOther {
			return true
		}
		if matchedSelf {
			return false
		}
	}
	return false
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
	if isGuest, _, _, _, _ := n.guestSessionInfo(session, ""); isGuest {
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
	if isGuest, _, _, _, _ := n.guestSessionInfo(session, ""); isGuest && !n.runtimeSupportsGuest(h) {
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
	// guidedReference is set only by a manager preparing slim guided instructions.
	guidedReference string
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
	// cliCall already verified the assistant process; the manager still applies schedule consent.
	if tool == "schedule_routine" || tool == "schedule_followup" {
		return true
	}
	return slices.ContainsFunc(n.signedInConnectors(cwd), func(id string) bool { return strings.HasPrefix(tool, id+"_") })
}

func verifiedSessionRequiredMsg(name string) string {
	if assistantwire.IsA2ATool(name) {
		return "A2A requires a verified local session"
	}
	if name == assistantwire.ArtifactToolName {
		return webPublishVerifiedSessionRequiredMsg()
	}
	return name + " requires a verified local Persona session"
}

// cliCall runs one of an Agent's own tools (callerTools) as the Agent its pane or Codex thread names, or a connector
// call as the assistant's. The Agent's tools go to the hub as an Agent's call (assistant false), as `personad mcp`
// sends them for the same pane (hooks.go mcpCaller): the hub decides each one for that session (a task leader's
// task_plan, the decisions of the Agent's own to-do, …). A call that names no known Agent session gets the assistant's
// check below, unchanged; no Agent-side exception grants connector access.
func (n *Node) cliCall(ctx context.Context, c net.Conn, req sockRequest) proto.ToolResult {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return toolVisibilityDenied()
	}
	if n.closedRuntimeWorkerCaller(c) {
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
				if n.peer == nil {
					return proto.ErrorResult(proto.ToolErrorUnavailable, "Persona hub error: not connected", 0)
				}
				var res proto.ToolResult
				isGuest, _, guestKind, guestTools, _ := n.guestSessionInfo(auth.sessionID, n.mcpCallerCwd(c, auth.sessionID))
				if isGuest && (checkGuestToolsForKind(guestKind, guestTools) != nil || !slices.Contains(guestTools, req.Name)) {
					return toolVisibilityDenied()
				}
				mcpSID := auth.sessionID
				if isGuest {
					mcpSID = n.guestMCPSessionID(auth.sessionID)
				}
				params := map[string]any{"name": req.Name, "args": req.Args, "session_id": mcpSID,
					"assistant": false, "guest": isGuest}
				n.putMCPCallerCwd(c, params, auth.sessionID)
				n.putSourcePermission(c, params, auth.sessionID, req.Name, req.Args)
				tvOwner := n.captureToolViewOwner(auth.sessionID)
				if err := n.peer.Call(ctx, "mcp.call", params, &res); err != nil {
					return proto.ErrorResult(proto.ToolErrorUnavailable, "Persona hub error: "+err.Error(), 0)
				}
				n.stripToolViewsForOwner(tvOwner, req.Name, &res)
				return res
			}
		}
	}
	if slices.Contains(callerTools, req.Name) {
		session, assistant := "", false
		if isAsstCaller {
			// Check OS-verified assistant lineage before cliAgentCaller so an assistant or origin:inbox
			// worker can never spoof another pane or Codex thread via request parameters. Non-A2A agent
			// callerTools (task_plan, todo_decisions, …) stay unrouted here so they hit the assistant
			// refusal below (#12096) instead of borrowing a forged pane.
			if assistantwire.IsA2ATool(req.Name) || req.Name == assistantwire.ExpandEventTool || req.Name == assistantwire.AgentCommunicationTool || req.Name == "secret_store" || isOnePasswordReadTool(req.Name) || req.Name == assistantwire.ArtifactToolName || strings.HasPrefix(req.Name, "resource_") {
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
			if assistantwire.IsA2ATool(req.Name) || req.Name == assistantwire.ExpandEventTool || req.Name == assistantwire.AgentCommunicationTool || req.Name == "secret_store" || isOnePasswordReadTool(req.Name) || req.Name == assistantwire.ArtifactToolName || strings.HasPrefix(req.Name, "resource_") {
				claimed := req.SessionID
				if claimed == "" && req.CodexThreadID != "" {
					claimed = session
				}
				session, assistant = n.a2aCaller(ctx, c, req, claimed)
				if session == "" {
					return proto.ErrorResult(proto.ToolErrorUnavailable, verifiedSessionRequiredMsg(req.Name), 0)
				}
			} else if session == "" && c != nil {
				if pid, err := peerPID(c); err == nil {
					line := lineage(pid, parentPID)
					var inRuntime bool
					if session, inRuntime = n.runtimeAgentCaller(line, req, ""); !inRuntime {
						session = n.runtimeClaudeCaller(line, req.Name == "report_to_supervisor" && req.CodexThreadID == "" && req.SessionID == "")
					}
				}
			}
		}
		if session != "" {
			if n.peer == nil {
				return proto.ErrorResult(proto.ToolErrorUnavailable, "Persona hub error: not connected", 0)
			}
			if err := n.awaitStateLoaded(ctx); err != nil {
				return toolVisibilityDenied()
			}
			var res proto.ToolResult
			isGuest, _, guestKind, guestTools, _ := n.guestSessionInfo(session, n.mcpCallerCwd(c, session))
			paneGuest := !isAsstCaller && req.SessionID == "" && req.Pane != "" && session == n.paneCaller(req.Pane)
			if isGuest && ((!isAsstCaller && !paneGuest) || checkGuestToolsForKind(guestKind, guestTools) != nil || !slices.Contains(guestTools, req.Name)) {
				return toolVisibilityDenied()
			}
			mcpSID := session
			if isGuest {
				mcpSID = n.guestMCPSessionID(session)
			}
			params := assistantwire.LocalToolCallParams(req.Name, req.Args, mcpSID, assistant, isGuest)
			if assistantwire.IsResourceLaneTool(req.Name) {
				params["verified_lane_caller"] = true
			}
			if req.Name == assistantwire.ExpandEventTool {
				params["verified_event_caller"] = true
			}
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
		if req.Name == "task_spawn" {
			return proto.ErrorResult(proto.ToolErrorUnavailable, "task_spawn is not available: no Agent session is known for this pane or Codex thread", 0)
		}
	}
	if !isAsstCaller && strings.HasPrefix(req.Name, "onepassword_") {
		return proto.ErrorResult(proto.ToolErrorUnavailable, req.Name+" is not an available 1Password tool; use onepassword_vaults, onepassword_search, onepassword_item, or personad tool secret_store --from-file -", 0)
	}
	if !isAsstCaller {
		return proto.ErrorResult(proto.ToolErrorUnavailable, "这个命令只能在助手的对话里用：这个进程不是 Persona 为助手起的", 0)
	}
	session := boundAsst
	if err := n.awaitStateLoaded(ctx); err != nil {
		return toolVisibilityDenied()
	}
	if isGuest, _, _, _, _ := n.guestSessionInfo(session, n.mcpCallerCwd(c, session)); isGuest {
		return toolVisibilityDenied()
	}
	n.mu.Lock()
	cwd := ""
	p := n.processes.Session(session)
	if p != nil {
		cwd = p.cwd
	}
	n.mu.Unlock()
	if p == nil {
		if st, ok := n.state.get(session); ok && st.Cwd != "" {
			cwd = st.Cwd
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
		round := p != nil && p.toolSet == roundToolSet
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
		if id := readClaudeSessionID(n.claudeSessionFile(ancestor)); id != "" && (claimed == "" || claimed == id) && !n.isAssistantSession(id) {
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

// outermostCodexThread returns the CODEX_THREAD_ID carried by the ancestor closest to the root
// in line (empty when none carries one). Taking the outermost binding prevents a child command
// inside a Codex shell from overriding CODEX_THREAD_ID to impersonate another thread.
func outermostCodexThread(line []int) string {
	for i := len(line) - 1; i >= 0; i-- {
		if t := paneEnvOfPID(line[i])["CODEX_THREAD_ID"]; t != "" {
			return t
		}
	}
	return ""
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
	for _, a := range n.agents {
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
	if len(claudePanes) > 0 && readClaudeSessionID(n.claudeSessionFile(pid)) != "" {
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
	check := func(panes []string) string {
		if len(panes) == 0 {
			return ""
		}
		if reqPane != "" {
			if !slices.Contains(panes, reqPane) {
				return ""
			}
			if id := n.paneCaller(reqPane); id != "" && (claimed == "" || claimed == id) && !n.isAssistantSession(id) {
				return id
			}
			return ""
		}
		for _, pane := range panes {
			if id := n.paneCaller(pane); id != "" && (claimed == "" || claimed == id) && !n.isAssistantSession(id) {
				return id
			}
		}
		return ""
	}
	if id := check(n.panesOfPID(ancestor)); id != "" {
		return id
	}
	return check(n.panesForKnownPID(ancestor))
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
	checkPanes := func(panes []string) string {
		if len(panes) == 0 {
			return ""
		}
		if reqPane != "" {
			if !slices.Contains(panes, reqPane) {
				return ""
			}
			return matchPane(reqPane)
		}
		for _, pane := range panes {
			if id := matchPane(pane); id != "" {
				return id
			}
		}
		return ""
	}
	for _, ancestor := range line {
		if id := checkPanes(n.panesOfPID(ancestor)); id != "" {
			return id
		}
	}
	for _, ancestor := range line {
		if id := checkPanes(n.panesForKnownPID(ancestor)); id != "" {
			return id
		}
	}
	if reqPane != "" {
		if id := matchPane(reqPane); id != "" && n.paneMatchesHostProcesses(ctx, reqPane, line) {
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
	n.mu.Lock()
	defer n.mu.Unlock()
	if a, ok := n.agents[thread]; ok && a.Agent == "codex" {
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
	if !uuidRe.MatchString(raw) {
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
	n.assistantSkillsMu.Lock()
	defer n.assistantSkillsMu.Unlock()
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
	n.writeCLIs(cwd, n.connectorCLIs(cwd))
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
	if key == assistantPrepareDir(n.assistantDirOf(".persona/assistant")) {
		return filepath.Join(n.dir, "assistant-bin")
	}
	return filepath.Join(n.dir, "assistant-bins", fmt.Sprintf("%x", sha256.Sum256([]byte(key))))
}

// cliMark is in every command line the node writes on the assistant's PATH: one it wrote and no longer has a
// connector for goes, other files there (a plugin's gate commands) stay.
const cliMark = "# a connector's command line, on the assistant's PATH while it is signed in (node/clicall.go)"

// writeCLIs puts the signed-in connectors' command lines on the assistant's PATH (personad tool --cli <id>) and takes
// away those whose connector is not, and the built-in Telegram's tg (personad tg) it wrote before Telegram became an
// extension (#1704).
func (n *Node) writeCLIs(cwd string, clis map[string]string) {
	bin := n.assistantBin(cwd)
	want := map[string]string{}
	for name, id := range clis {
		want[name] = "#!/bin/sh\n" + cliMark + "\nexec " + shellQuote(n.bin) + " tool --cli " + shellQuote(id) + " \"$@\"\n"
	}
	entries, _ := os.ReadDir(bin)
	for _, e := range entries {
		if _, keep := want[e.Name()]; keep {
			continue
		}
		p := filepath.Join(bin, e.Name())
		if b, err := os.ReadFile(p); err == nil && (strings.Contains(string(b), cliMark) || strings.Contains(string(b), "Telegram through the hub")) {
			_ = os.Remove(p)
		}
	}
	if len(want) == 0 {
		return
	}
	_ = os.MkdirAll(bin, 0o755)
	for name, wrapper := range want {
		p := filepath.Join(bin, name)
		if cur, err := os.ReadFile(p); err == nil && string(cur) == wrapper {
			continue
		}
		_ = os.WriteFile(p, []byte(wrapper), 0o755)
	}
}
