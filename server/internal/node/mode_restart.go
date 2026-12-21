package node

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// Allow All for a running Claude Code Agent that cannot reach it with shift+tab (#6476).
//
// Claude Code puts bypassPermissions in its shift+tab cycle only when it was started with a bypass flag (argsCanBypass,
// #1379): for any other process no key reaches it. Picking Allow All for such an agent (session.modes with
// permission_mode bypassPermissions while bypass_available is false) is not refused any more. The node queues a
// restart instead: once the agent's turn is over (it neither works nor waits for the user, nothing runs in the
// background a quit would end: switchBusy, the launcher switch's rule) the agent is quit with Ctrl+C and the same
// conversation resumed in the same terminal, on the launcher and model it runs on, with
// `--resume <id> --permission-mode bypassPermissions`, as a launcher switch restarts it (launcher_switch.go). Nothing
// running is interrupted: a busy agent keeps its turn, and the restart waits.
//
//   - The row says it waits (Session.bypass_pending) and keeps the mode it still runs in; the apps say the session will
//     restart to apply it.
//   - The session list starts it once the row is idle (modeRestartRow), as it runs a queued ultracode switch: it takes
//     its turn at the input as a message does (inputTurn), so a message sent meanwhile goes to the restarted agent, and
//     while it restarts the row is listed as starting (switchShare.begin): messages and the user's Resume wait for it.
//   - A draft in the box or a dialog in front puts it off (retried after modeRestartRetry, doubling); nothing is typed
//     over what someone types at the computer.
//   - Picking any other mode before it ran drops it (picking the mode it still runs in calls it off: cancelled, not
//     replaced, #11089); so does a restart that failed (the agent is resumed in the mode it had when the new start did
//     not come up), and a pick older than modeRestartMaxAge.
//   - It belongs to the claude process it was picked for (#10296): the pick keeps that process' pid and start (the
//     hooks', else its sessions/<pid>.json), and goes once that process has exited or the session runs in another one.
//     A claude that resumes the conversation later, at the computer or by Persona's Resume, was never chosen for Allow
//     All and is never restarted into it by an old pick. Where Persona cannot tell the process, the pick is refused.
//   - It lives in the node's memory, shared by a resident node's Nodes (switch_share.go): a node restart forgets it, and
//     nothing restarts the agent behind the user's back after that.
//   - What became of it (done, failed, dropped and why) goes to the manager as a session.mode_restart event, kept
//     with the session's mode changes (#10297, devices/mode_changes.go); session.modes answers applied "restart"
//     when a pick waits for one, "now" when it took effect at once.

const (
	modeRestartRetry    = 3 * time.Second
	modeRestartMaxRetry = time.Minute
	// modeRestartMaxAge: how long a pick waits for the turn to end. Long enough for a long turn, short enough that a pick
	// the owner has forgotten does not run hours later (#10296; a launcher switch's switchMaxAge is a day). The value
	// lives with the moved retry body in the claude sink so the log and the books share one source.
	modeRestartMaxAge = claude.ModeRestartMaxAge
)

// errRestartProcessUnknown: Allow All by a restart is refused where Persona cannot tell which claude process the pick
// is for, so it could not tell when that process is gone (#10296). Coded so the hub returns 409 instead of 502.
var errRestartProcessUnknown = refusal(
	proto.CodeModesProcessUnknown,
	"Persona cannot tell which Claude Code process runs this session, so it cannot restart it in Full access; check the terminal or stop and resume the session, then try again",
	map[string]any{"delivered": "none", "retryable": true},
)

// listUserProcessArgv is the machine-wide process argv scan used when locating an unmapped live Claude process;
// tests override it to avoid scanning the host's live process table.
var listUserProcessArgv = userProcessArgv

// paneForegroundProcesser is an optional host capability (herdr) that returns raw foreground process entries
// including full argv and how the host's Linux PID namespace relates to this node's.
type paneForegroundProcesser interface {
	PaneForegroundProcesses(ctx context.Context, pane host.PaneRef) ([]herdr.Process, pidNSState, string, error)
}

// liveClaudeProc identifies a running Claude Code process for a session.
// Normally pid is the process's PID in this node's PID namespace (including after translating a container PID
// via Linux NSpid). When the terminal host runs in a sibling PID namespace whose processes are not visible in
// this node's /proc, pid is 0 and pane + panePID identify the live process through the terminal host's own
// pane.process_info, with argv from the host.
type liveClaudeProc struct {
	pid     int
	start   string
	pane    string
	panePID int
	argv    []string
}

func (p liveClaudeProc) known() bool {
	return p.pid > 0 || (p.pane != "" && p.panePID > 0)
}

func (p liveClaudeProc) canBypass() bool {
	if p.pid > 0 && claudeCanBypass(p.pid) {
		return true
	}
	return argsCanBypass(p.argv)
}

// modeRestart is a restart of a session in mode that waits for its turn to end, for the claude process pid (started
// at start) it was picked for, or for panePID inside pane when the host runs in a host-invisible PID namespace.
type modeRestart struct {
	mode     string
	at       time.Time
	pid      int
	start    string
	pane     string
	panePID  int
	applying bool
	retryAt  time.Time
	delay    time.Duration
}

// errRestartLater: the restart cannot go now (busy, a draft, a dialog) and waits for a later look. It is the same
// sentinel the moved try/restart body in the claude sink compares against.
var errRestartLater = claude.ErrRestartLater

// setRestart queues a restart of session id in mode for the claude process pid / start ("" drops one).
func (s *switchShare) setRestart(id, mode string, now time.Time, pid int, start string) {
	s.setRestartFor(id, mode, now, liveClaudeProc{pid: pid, start: start})
}

// setRestartFor queues a restart of session id in mode for the identified live claude process ("" drops one).
func (s *switchShare) setRestartFor(id, mode string, now time.Time, proc liveClaudeProc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if mode == "" {
		delete(s.restarts, id)
		return
	}
	if s.restarts == nil {
		s.restarts = map[string]*modeRestart{}
	}
	if r := s.restarts[id]; r != nil && r.mode == mode && r.pid == proc.pid && r.start == proc.start && r.pane == proc.pane && r.panePID == proc.panePID {
		return // already waiting: keep its place and its backoff
	}
	s.restarts[id] = &modeRestart{mode: mode, at: now, pid: proc.pid, start: proc.start, pane: proc.pane, panePID: proc.panePID}
}

// restartProcess is the claude process session id's waiting restart was picked for, 0 when none waits.
func (s *switchShare) restartProcess(id string) (pid int, start string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.restarts[id]; r != nil {
		return r.pid, r.start
	}
	return 0, ""
}

// restartTarget returns the full process identity (host pid/start or foreign-namespace pane/panePID) for session id's waiting restart.
func (s *switchShare) restartTarget(id string) (pid int, start, pane string, panePID int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.restarts[id]; r != nil {
		return r.pid, r.start, r.pane, r.panePID
	}
	return 0, "", "", 0
}

// expireRestart drops session id's restart when it was picked over modeRestartMaxAge ago and is not being carried
// out, and returns its mode ("" when nothing went).
func (s *switchShare) expireRestart(id string, now time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.restarts[id]
	if r == nil || r.applying || now.Sub(r.at) <= modeRestartMaxAge {
		return ""
	}
	delete(s.restarts, id)
	return r.mode
}

// restartApplying: session id's restart is being carried out now (taken by takeRestart, not settled yet).
func (s *switchShare) restartApplying(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.restarts[id]
	return r != nil && r.applying
}

// restartMode is the mode session id waits to be restarted in, "" when none.
func (s *switchShare) restartMode(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.restarts[id]; r != nil {
		return r.mode
	}
	return ""
}

// takeRestart marks session id's restart as being tried and returns its mode, "" when none is due now.
func (s *switchShare) takeRestart(id string, now time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.restarts[id]
	if r == nil || r.applying || now.Before(r.retryAt) {
		return ""
	}
	if now.Sub(r.at) > modeRestartMaxAge {
		delete(s.restarts, id)
		return ""
	}
	r.applying = true
	return r.mode
}

// settleRestart ends a try of session id's restart in mode: done or failed drops it, errRestartLater puts it off.
// False means the user dropped or replaced this try meanwhile; its outcome must not be reported as a completion.
func (s *switchShare) settleRestart(id, mode string, err error, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.restarts[id]
	if r == nil || r.mode != mode {
		return false // dropped or replaced meanwhile
	}
	r.applying = false
	if !errors.Is(err, errRestartLater) {
		delete(s.restarts, id)
		return true
	}
	r.delay = min(max(r.delay*2, modeRestartRetry), modeRestartMaxRetry)
	r.retryAt = now.Add(r.delay)
	return true
}

// needsModeRestart: mode can reach session id's running agent only by starting it again (Allow All for a claude whose
// process has no bypass flag).
func (n *Node) needsModeRestart(id, mode string) bool {
	if mode != proto.ModeBypass {
		return false
	}
	canBypass, _ := n.canBypassKnown(nil, id)
	return !canBypass
}

// canBypassKnown reports whether session id's running claude process was started with a bypass flag (so shift+tab can
// reach Allow All), and whether Persona identified that live process at all. When hooks have not yet reported the
// process (for example after a node restart or before the first hook), liveClaudeProcess checks sessions/<pid>.json,
// the process scan and, when ctx is non-nil, the terminal pane's foreground processes, caching the result on n.hooks
// so /proc/<pid>/cmdline is read once per process.
func (n *Node) canBypassKnown(ctx context.Context, id string) (canBypass, known bool) {
	return n.canBypassKnownIn(ctx, id, nil)
}

func (n *Node) canBypassKnownIn(ctx context.Context, id string, pass *codexListPass) (canBypass, known bool) {
	if n.hooks.CanBypass(id) {
		return true, true
	}
	if hp, hs := n.hooks.Process(id); hp > 0 && processAlive(hp, hs) {
		return false, true
	}
	var proc liveClaudeProc
	if ctx != nil {
		proc = n.liveClaudeProcessInfo(ctx, id)
	} else {
		proc.pid, proc.start = n.agentProcessIn(id, pass)
	}
	if !proc.known() {
		return false, false
	}
	if proc.pid > 0 {
		if n.hooks != nil {
			n.hooks.Agent(id, proc.pid, proc.start, time.Now())
			if n.hooks.CanBypass(id) {
				return true, true
			}
		}
		return proc.canBypass(), true
	}
	return proc.canBypass(), true
}

// restartable says why session id cannot be restarted in its terminal by the node, nil when it can: a Claude Code
// Agent in a pane of a terminal host that can start one there, on a launcher Persona can tell, in a folder Persona can
// tell (what a launcher switch needs to come back).
func (n *Node) restartable(ctx context.Context, id string) error {
	a, _, _, err := n.switchSession(ctx, id, false)
	if err != nil {
		return err
	}
	if _, known := n.ownLauncher(id); !known {
		return fmt.Errorf("Persona cannot tell which launcher session %s runs on, so it could not resume it", id)
	}
	if n.switchCwd(id, a) == "" {
		return fmt.Errorf("Persona cannot tell which folder session %s's conversation belongs to", id)
	}
	return nil
}

// queueModeRestart queues session id's restart in mode for the claude process it runs in now, and has it tried at once
// (it waits when the agent is busy). Where that process cannot be told, nothing is queued (errRestartProcessUnknown).
func (n *Node) queueModeRestart(ctx context.Context, id, mode string) error {
	return claude.QueueModeRestart(ctx, n.modeReflowPort(), id, mode)
}

// dropModeRestart drops a restart session id waits for, as a pick of another mode, picked, does, and reports whether
// a waiting restart was dropped. A pick of the mode the session runs in now calls it off and changes nothing else
// (cancelled, #11089); any other replaces it.
func (n *Node) dropModeRestart(id, picked string) bool {
	mode := n.switches().restartMode(id)
	if mode == "" {
		return false
	}
	reason := proto.ModeRestartReasonReplaced
	if now, _ := n.modesOf(id); now == picked {
		reason = proto.ModeRestartReasonCancelled
	}
	n.switches().setRestart(id, "", time.Time{}, 0, "")
	n.logf("session %s: waiting restart in permission mode %s dropped: %s picked (%s)", id, mode, picked, reason)
	n.reportModeRestart(id, mode, proto.ModeRestartDropped, reason)
	n.notifySessions()
	return true
}

// reportModeRestart tells the manager what became of session id's restart in mode and why (a ModeRestartReason… code,
// #10297): kept with the session's mode changes.
func (n *Node) reportModeRestart(id, mode, outcome, reason string) {
	if n.peer == nil {
		return
	}
	_ = n.peer.Notify(proto.EventModeRestart, proto.ModeRestartEvent{SessionID: id, Mode: mode, Outcome: outcome, Reason: reason})
}

// restartGoneError: the claude a restart was picked for is gone (restartGone), so it is dropped, not failed: why in
// words for the log, and as a ModeRestartReason… code. It is the sink type the moved try body matches on.
type restartGoneError = claude.RestartGoneError

// agentProcess is the claude process session id runs in: as its hooks last reported it, else as the sessions/<pid>.json
// of a running claude with that session open says, else the process scan's record or cached pane pid; 0 when none can tell.
func (n *Node) agentProcess(id string) (pid int, start string) {
	return n.agentProcessIn(id, nil)
}

func (n *Node) agentProcessIn(id string, pass *codexListPass) (pid int, start string) {
	if pid, start := n.hooks.Process(id); pid > 0 && processAlive(pid, start) {
		return pid, start
	}
	if c, ok := n.liveClaudeByIDIn(id, pass); ok {
		return c.pid, claudeFileStart(c.ProcStart)
	}
	if r, ok := n.sessionRun(id); ok && r.PID > 0 && processAlive(r.PID, r.Start) {
		return r.PID, r.Start
	}
	n.mu.Lock()
	a, ok := n.agents[id]
	var cached int
	if ok && a.PaneID != "" {
		cached = n.panePIDs[a.PaneID].pid
	}
	n.mu.Unlock()
	if cached > 0 && n.claudePIDMatchesSession(cached, id) {
		return cached, procStartMark(cached)
	}
	return 0, ""
}

// liveClaudeProcess is agentProcess, falling back to the terminal host's live foreground processes,
// Linux PID-namespace translation (NSpid), pane metadata/descendants, and machine-wide session-ID scan
// (--session-id / --resume / open transcript fd) when hooks and session files do not identify the running
// claude process yet.
func (n *Node) liveClaudeProcess(ctx context.Context, id string) (pid int, start string) {
	proc := n.liveClaudeProcessInfo(ctx, id)
	return proc.pid, proc.start
}

var listProcessTable = listProcs

// argsHasPrintFlag reports whether a Claude CLI command line runs in non-interactive print mode (-p / --print)
// before "--" (for example `personad runner` running `claude -p`).
func argsHasPrintFlag(argv []string) bool { return claude.ArgsHasPrintFlag(argv) }

// argvSessionID extracts the explicit session UUID from --session-id / --resume / -r arguments before "--".
// Returns "" when none is present, the value is not a valid session ID, or --fork-session is set (a forked
// process runs a new session rather than the original ID).
func argvSessionID(argv []string) string { return claude.ArgvSessionID(argv, validID) }

func rawHerdrProcessIsClaude(p herdr.Process) bool {
	return claude.RawHerdrProcessIsClaude(p, isClaudeCmd)
}

func (n *Node) paneForegroundProcesses(ctx context.Context, pane string) ([]herdr.Process, pidNSState, string, error) {
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return nil, pidNSUnknown, "", err
	}
	fp, ok := h.(paneForegroundProcesser)
	if !ok {
		return nil, pidNSUnknown, "", host.ErrUnsupported
	}
	return fp.PaneForegroundProcesses(ctx, ref)
}

// paneFromMetadata looks up a pane belonging to session id across cached terminal layouts, pane bindings,
// and persisted state when n.agents[id] has not mapped it yet.
func (n *Node) paneFromMetadata(id string) string {
	if !validID(id) {
		return ""
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, layout := range n.layouts {
		for _, p := range layout.panes {
			if p.PaneID != "" && (p.SessionID() == id || p.Tokens[personaTabToken] == id || n.panes[p.PaneID] == id) {
				return p.PaneID
			}
		}
	}
	for pane, sid := range n.panes {
		if sid == id && pane != "" {
			return pane
		}
	}
	if n.state != nil {
		if st, ok := n.state.get(id); ok && st.Pane != "" {
			for _, layout := range n.layouts {
				for _, p := range layout.panes {
					if p.PaneID == st.Pane {
						return st.Pane
					}
				}
			}
		}
	}
	return ""
}

func (n *Node) procDescendants(ctx context.Context, roots []int) []int {
	return claude.ProcDescendants(ctx, n.modeReflowPort(), roots)
}

func (n *Node) liveClaudeProcessInfo(ctx context.Context, id string) liveClaudeProc {
	p := claude.LiveClaudeProcessInfo(ctx, n.modeReflowPort(), id)
	return liveClaudeProc{pid: p.PID(), start: p.Start(), pane: p.Pane(), panePID: p.PanePID(), argv: p.Argv()}
}

// findLiveClaudeBySessionID scans this user's live processes for a Claude Code process matching session id
// via start-time-verified sessions/<pid>.json (including container inner NSpid via liveClaudeForPID),
// --session-id / --resume argv, or an open transcript fd.
func (n *Node) findLiveClaudeBySessionID(id, wantPane, wantNS string) liveClaudeProc {
	found := claude.FindLiveClaudeBySessionID(context.Background(), n.modeReflowPort(), id, wantPane, wantNS)
	return liveClaudeProc{pid: found.PID(), start: found.Start(), pane: found.Pane(), panePID: found.PanePID(), argv: found.Argv()}
}

// claudePIDMatchesSession reports whether pid is a live Claude Code process that does not belong to another session.
func (n *Node) claudePIDMatchesSession(pid int, id string) bool {
	return claude.ClaudePIDMatchesSession(n.modeReflowPort(), pid, id)
}

// paneProcessStopped reports whether session id's recorded terminal pane no longer hosts a live Claude Code
// process (for example a stale herdr pane left in status "unknown" after Claude exited back to its shell,
// or a pane the host reports gone/finished). Live panes in idle/working/blocked/done states return false so
// modes_process_unknown and modes_no_composer still apply to unmapped live processes.
func (n *Node) paneProcessStopped(ctx context.Context, id, pane string) bool {
	return claude.PaneProcessStopped(ctx, n.modeReflowPort(), id, pane)
}

// restartGone says why session id's waiting restart no longer belongs to a running agent, "" while it does: the claude
// process it was picked for has exited, or the hooks report the session in another process (a resume) since. code is
// the same as a ModeRestartReason….
func (n *Node) restartGone(id string) (why, code string) {
	pid, start, pane, panePID := n.switches().restartTarget(id)
	if pid <= 0 {
		if pane == "" || panePID <= 0 {
			return "it was not picked for a known claude process", proto.ModeRestartReasonProcessUnknown
		}
		if a, ok := n.agent(id); !ok || a.PaneID != pane {
			return fmt.Sprintf("claude %d in %s, the process it was picked for, has exited", panePID, pane), proto.ModeRestartReasonProcessExited
		}
		if hp, hs := n.hooks.Process(id); hp > 0 && processAlive(hp, hs) {
			return fmt.Sprintf("the session runs in claude %d now, not in pane %s pid %d it was picked for", hp, pane, panePID), proto.ModeRestartReasonProcessReplaced
		}
		return "", ""
	}
	if !processAlive(pid, start) {
		return fmt.Sprintf("claude %d, the process it was picked for, has exited", pid), proto.ModeRestartReasonProcessExited
	}
	if hp, hs := n.hooks.Process(id); hp > 0 && (hp != pid || hs != "" && start != "" && hs != start) {
		return fmt.Sprintf("the session runs in claude %d now, not in claude %d it was picked for", hp, pid), proto.ModeRestartReasonProcessReplaced
	}
	return "", ""
}

// restartGoneCtx checks restartGone and, for a host-invisible foreign-namespace process tracked by pane+panePID,
// confirms through the terminal host that panePID is still running in pane.
func (n *Node) restartGoneCtx(ctx context.Context, id string) (why, code string) {
	if why, code := n.restartGone(id); why != "" {
		return why, code
	}
	pid, _, pane, panePID := n.switches().restartTarget(id)
	if pid > 0 || pane == "" || panePID <= 0 {
		return "", ""
	}
	procs, _, _, err := n.paneForegroundProcesses(ctx, pane)
	if err != nil {
		if herdr.IsPaneNotFound(err) || errors.Is(err, host.ErrNotRunning) || errors.Is(err, errTerminalFinished) {
			return fmt.Sprintf("claude %d in %s, the process it was picked for, has exited", panePID, pane), proto.ModeRestartReasonProcessExited
		}
		return "", ""
	}
	for _, p := range procs {
		if p.PID == panePID && rawHerdrProcessIsClaude(p) {
			return "", ""
		}
	}
	return fmt.Sprintf("claude %d in %s, the process it was picked for, has exited", panePID, pane), proto.ModeRestartReasonProcessExited
}

// dropGoneRestart drops session id's waiting restart when its process is gone (restartGone), and says whether it did.
// One being carried out is left alone: quitting that process is the restart's own first step (runModeRestart checks
// before it).
func (n *Node) dropGoneRestart(id string) bool {
	if n.switches().restartApplying(id) {
		return false
	}
	why, code := n.restartGone(id)
	if why == "" {
		return false
	}
	mode := n.switches().restartMode(id)
	n.switches().setRestart(id, "", time.Time{}, 0, "")
	n.reportModeRestart(id, mode, proto.ModeRestartDropped, code)
	n.logf("session %s: waiting restart in another permission mode dropped: %s", id, why)
	return true
}

// modeRestartRow marks a row whose agent waits for a restart in Allow All, and starts it once the row is idle.
func (n *Node) modeRestartRow(s *proto.Session) {
	mode := n.switches().restartMode(s.SessionID)
	if mode == "" {
		return
	}
	if s.PermissionMode == mode && s.BypassAvailable {
		n.switches().setRestart(s.SessionID, "", time.Time{}, 0, "") // in it already (set at the computer)
		n.reportModeRestart(s.SessionID, mode, proto.ModeRestartDone, proto.ModeRestartReasonAlreadyIn)
		return
	}
	if n.dropGoneRestart(s.SessionID) { // the claude it was picked for is gone (#10296)
		go n.notifySessions()
		return
	}
	s.BypassPending = mode == proto.ModeBypass
	if s.PaneID != "" && !s.Starting && (s.Status == proto.StatusIdle || s.Status == proto.StatusDone) {
		go n.tryModeRestart(s.SessionID)
	}
}

// tryModeRestart tries session id's queued restart, when one is due (takeRestart), and settles it.
func (n *Node) tryModeRestart(id string) {
	claude.TryModeRestart(n.modeReflowPort(), id)
}

// runModeRestart restarts session id in mode when its turn is over, holding the input as a message does.
func (n *Node) runModeRestart(ctx context.Context, id, mode string) error {
	unlock, err := n.inputTurn(ctx, id)
	if err != nil {
		return errRestartLater
	}
	defer unlock()
	if n.switches().restartMode(id) != mode {
		return nil // dropped while it waited for the input
	}
	if why, code := n.restartGoneCtx(ctx, id); why != "" {
		return claude.NewRestartGoneError(why, code) // the claude it was picked for is gone: a later one is never restarted by it (#10296)
	}
	if why := n.switchBusy(ctx, id); why != "" {
		return errRestartLater
	}
	pane, err := n.paneFor(ctx, id)
	if err != nil {
		return err
	}
	if err := n.checkPaneFor(ctx, pane, "claude", sendOpts{}); err != nil {
		return errRestartLater // a draft or a dialog: nothing typed over it
	}
	return n.restartInMode(ctx, id, mode)
}

// restartInMode quits session id's agent and resumes it in the same terminal, on its own launcher and model, in mode.
// A start that does not come up is followed by one in the mode it had, as a failed launcher switch comes back.
func (n *Node) restartInMode(ctx context.Context, id, mode string) error {
	return claude.RestartInMode(ctx, n.modeReflowPort(), id, mode)
}

// modesAnswer is session.modes' answer once it took a pick (#10297): applied "restart" when a restart into it
// waits for the turn to end, "resume" when recorded on a stopped session for its next Resume, "now" otherwise.
func (n *Node) modesAnswer(id, mode, applied string) map[string]any {
	out := map[string]any{"ok": true}
	if applied != "" {
		out["applied"] = applied
		return out
	}
	if mode == "" {
		return out
	}
	out["applied"] = "now"
	if n.switches().restartMode(id) == mode {
		out["applied"] = "restart"
	}
	return out
}

// restartFailure is the ModeRestartReason… of a restart that did not work, "" for one the node cannot name.
func restartFailure(err error) string { return claude.RestartFailure(err) }

// --- ModeReflowPort Node adapter (moved in from mode_reflow_w9b_port.go to keep the node root file count flat) ---
// modePort is the Node side of the lean ModeReflowPort seam: every method is a thin delegation to the Node or to a
// node-owned package variable the white-box tests reassign. It keeps the moved mode-restart bodies in
// agentexec/claude/modereflow_w9b.go without exposing the switch-share books or Node state types across the seam.
type modePort struct{ n *Node }

func (n *Node) modeReflowPort() claude.ModeReflowPort { return modePort{n: n} }

func (p modePort) AgentProcess(id string) (int, string) { return p.n.agentProcess(id) }

func (p modePort) Agent(id string) (host.Agent, bool) { return p.n.agent(id) }

func (p modePort) PaneFromMetadata(id string) string { return p.n.paneFromMetadata(id) }

func (p modePort) PaneFor(ctx context.Context, id string) (string, error) {
	return p.n.paneFor(ctx, id)
}

func (p modePort) TranscriptPath(id string) string { return p.n.transcriptPath(id) }

func (p modePort) PaneForegroundProcesses(ctx context.Context, pane string) ([]herdr.Process, classic.PIDNSState, string, error) {
	return p.n.paneForegroundProcesses(ctx, pane)
}

func (p modePort) PaneProcesses(ctx context.Context, pane string) ([]int, error) {
	return p.n.paneProcesses(ctx, pane)
}

func (p modePort) ProcessTablePPIDs(ctx context.Context) (map[int]int, error) {
	if listProcessTable == nil {
		return nil, nil
	}
	table, err := listProcessTable(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[int]int, len(table))
	for pid, pr := range table {
		out[pid] = pr.ppid
	}
	return out, nil
}

func (p modePort) LiveClaudeForPID(pid int) (string, string, bool) {
	c, ok := p.n.liveClaudeForPID(pid)
	return c.SessionID, c.Kind, ok
}

func (p modePort) ProcessArgv(pid int) ([]string, error) { return processArgv(pid) }

func (p modePort) ProcessAlive(pid int, start string) bool { return processAlive(pid, start) }

func (p modePort) ProcStartMark(pid int) string { return procStartMark(pid) }

func (p modePort) ProcHasOpenFile(pid int, path string) bool { return procHasOpenFile(pid, path) }

func (p modePort) ProcPIDNSOf(pid int) string { return procPIDNSOf(pid) }

func (p modePort) TranslateNSPID(nsPID int, targetNS string) int {
	return translateNSPID(nsPID, targetNS)
}

func (p modePort) PaneEnvRefs(pid int) []string {
	if paneEnvOfPID == nil {
		return nil
	}
	return p.n.enginePaneRefs(paneEnvOfPID(pid))
}

func (p modePort) ListUserProcessArgv(fresh bool) (map[int][]string, bool, bool) {
	if listUserProcessArgv == nil {
		return nil, false, false
	}
	return listUserProcessArgv(fresh)
}

func (p modePort) IsClaudeCmd(argv []string) bool { return isClaudeCmd(argv) }

func (p modePort) ValidID(id string) bool { return validID(id) }

func (p modePort) PaneHost(pane string) (host.Host, host.PaneRef, error) { return p.n.paneHost(pane) }

func (p modePort) ReadPane(ctx context.Context, pane, source string, lines int) (string, error) {
	return p.n.readPane(ctx, pane, source, lines)
}

func (p modePort) AllShells(names []string) bool { return allShells(names) }

func (p modePort) TUIComposerVisible(text string) bool { return tuiComposerVisible(text) }

func (p modePort) Logf(format string, args ...any) { p.n.logf(format, args...) }

func (p modePort) NotifySessions() { p.n.notifySessions() }

func (p modePort) ExpireRestart(id string, now time.Time) string {
	return p.n.switches().expireRestart(id, now)
}

func (p modePort) TakeRestart(id string, now time.Time) string {
	return p.n.switches().takeRestart(id, now)
}

func (p modePort) SettleRestart(id, mode string, err error, now time.Time) bool {
	return p.n.switches().settleRestart(id, mode, err, now)
}

func (p modePort) SetRestartFor(id, mode string, now time.Time, proc claude.LiveProc) {
	p.n.switches().setRestartFor(id, mode, now, liveClaudeProc{
		pid:     proc.PID(),
		start:   proc.Start(),
		pane:    proc.Pane(),
		panePID: proc.PanePID(),
		argv:    proc.Argv(),
	})
}

func (p modePort) ReportModeRestart(id, mode, outcome, reason string) {
	p.n.reportModeRestart(id, mode, outcome, reason)
}

func (p modePort) ProcessUnknownError() error { return errRestartProcessUnknown }

func (p modePort) GoTryModeRestart(id string) { go p.n.tryModeRestart(id) }

func (p modePort) ProbeWait() time.Duration { return switchProbeWait }

func (p modePort) RunModeRestart(ctx context.Context, id, mode string) error {
	return p.n.runModeRestart(ctx, id, mode)
}

func (p modePort) MarkSwitching(id string) func() { return p.n.markSwitching(id) }

func (p modePort) SwitchSession(ctx context.Context, id string, engine bool) (host.Agent, host.Host, host.PaneRef, error) {
	return p.n.switchSession(ctx, id, engine)
}

func (p modePort) OwnLauncher(id string) (string, bool) { return p.n.ownLauncher(id) }

func (p modePort) SwitchCwd(id string, a host.Agent) string { return p.n.switchCwd(id, a) }

func (p modePort) StateGet(id string) (any, bool) {
	prev, had := p.n.state.get(id)
	return prev, had
}

func (p modePort) RanExecution(id string, prev any) any {
	return p.n.ranExecution(id, prev.(sessionState))
}

func (p modePort) ResumeWith(id string) (string, string) {
	r := p.n.resumeWith(id, sendOpts{})
	return r.mode, r.effort
}

func (p modePort) SwitchBusy(ctx context.Context, id string) string { return p.n.switchBusy(ctx, id) }

func (p modePort) ClaudeStartSignInRefusal(ctx context.Context, launcher string, execution any) error {
	return p.n.claudeStartSignInRefusal(ctx, launcher, execution.(modelExecution))
}

func (p modePort) SwitchBegin(id string, row proto.Session) bool {
	return p.n.switches().begin(id, row)
}

func (p modePort) EndSwitch(id string) {
	if serving := p.n.switches().end(id); serving != nil && serving != p.n {
		serving.notifySessions()
	}
}

func (p modePort) SwitchBudget() time.Duration { return switchBudget }

func (p modePort) QuitAgent(ctx context.Context, id, pane string) (bool, error) {
	return p.n.quitAgent(ctx, id, pane)
}

func (p modePort) ShellAfterQuit(ctx context.Context, id, engine string, a host.Agent, h host.Host, ref host.PaneRef) ([]string, string, error) {
	return p.n.shellAfterQuit(ctx, id, engine, a, h, ref)
}

func (p modePort) SwitchStartCtx(ctx context.Context, a host.Agent, h host.Host, ref host.PaneRef, shells []string, dir, cwd string) (context.Context, context.CancelFunc) {
	return switchStartCtx(ctx, a, h, ref, shells, dir, cwd)
}

func (p modePort) Start(ctx context.Context, cwd, launcher, prompt, resume, workspaceID, mode, effort, tabName, newID, agentType string, execution any) (*proto.Session, error) {
	return p.n.start(ctx, cwd, launcher, prompt, resume, workspaceID, mode, effort, tabName, newID, agentType, execution.(modelExecution))
}

func (p modePort) NoteModes(id, mode, effort string) { p.n.noteModes(id, mode, effort) }

func (p modePort) StateRestoreLaunch(id string, prev any, had bool, launcher string) {
	p.n.state.restoreLaunch(id, prev.(sessionState), had, launcher)
}

func (p modePort) ClearPane(ctx context.Context, id string, a host.Agent, h host.Host, ref host.PaneRef) ([]string, string, error) {
	return p.n.clearPane(ctx, id, a, h, ref)
}

func (p modePort) Refusal(code, message string) error { return refusal(code, message, nil) }

func (p modePort) SwitchUnsupported(message string) error { return switchUnsupported(message) }

func (p modePort) SwitchUnderWay() error { return switchUnderWay() }
