package claude

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	termherdr "github.com/nwverse/persona/server/internal/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// This file is the W9-A2b lean seam for the node mode-restart process discovery and restart orchestration. The
// node keeps the switch-share books, the package variables tests reassign and the Node-owned effectful drivers; the
// whole discovery/decision bodies live here behind the single ModeReflowPort. The node side is a thin modePort
// adapter and same-signature wrappers, so the white-box node tests compile and exercise the identical behavior.

// ModeReflowPort is the narrow set of node capabilities the moved mode-restart bodies call. Every method is a
// one-line delegation on the node side; the port deliberately stays free of the switch-share books and Node state
// types, which cross as opaque values.
type ModeReflowPort interface {
	// Process discovery.
	AgentProcess(id string) (pid int, start string)
	Agent(id string) (host.Agent, bool)
	PaneFromMetadata(id string) string
	PaneFor(ctx context.Context, id string) (string, error)
	TranscriptPath(id string) string
	PaneForegroundProcesses(ctx context.Context, pane string) ([]herdr.Process, classic.PIDNSState, string, error)
	PaneProcesses(ctx context.Context, pane string) ([]int, error)
	ProcessTablePPIDs(ctx context.Context) (map[int]int, error)
	LiveClaudeForPID(pid int) (sessionID, kind string, ok bool)
	ProcessArgv(pid int) ([]string, error)
	ProcessAlive(pid int, start string) bool
	ProcStartMark(pid int) string
	ProcHasOpenFile(pid int, path string) bool
	ProcPIDNSOf(pid int) string
	TranslateNSPID(nsPID int, targetNS string) int
	// PaneEnvRefs returns the pane refs named by a process's own environment; the node adapter owns the
	// paneEnvOfPID package-var nil guard and delegates to enginePaneRefs.
	PaneEnvRefs(pid int) []string
	ListUserProcessArgv(fresh bool) (procs map[int][]string, complete, ok bool)
	IsClaudeCmd(argv []string) bool
	ValidID(id string) bool

	// Pane inspection for paneProcessStopped.
	PaneHost(pane string) (host.Host, host.PaneRef, error)
	ReadPane(ctx context.Context, pane, source string, lines int) (string, error)
	AllShells(names []string) bool
	TUIComposerVisible(text string) bool

	// Logging and session notifications.
	Logf(format string, args ...any)
	NotifySessions()

	// Mode-restart queue books and outcomes.
	ExpireRestart(id string, now time.Time) string
	TakeRestart(id string, now time.Time) string
	SettleRestart(id, mode string, err error, now time.Time) bool
	SetRestartFor(id, mode string, now time.Time, proc LiveProc)
	ReportModeRestart(id, mode, outcome, reason string)
	ProcessUnknownError() error
	GoTryModeRestart(id string)
	ProbeWait() time.Duration

	// The effectful restart itself stays in the node.
	RunModeRestart(ctx context.Context, id, mode string) error

	// restartInMode capabilities.
	MarkSwitching(id string) func()
	SwitchSession(ctx context.Context, id string, engine bool) (host.Agent, host.Host, host.PaneRef, error)
	OwnLauncher(id string) (string, bool)
	SwitchCwd(id string, a host.Agent) string
	StateGet(id string) (prev any, had bool)
	RanExecution(id string, prev any) any
	ResumeWith(id string) (mode, effort string)
	SwitchBusy(ctx context.Context, id string) string
	ClaudeStartSignInRefusal(ctx context.Context, launcher string, execution any) error
	SwitchBegin(id string, row proto.Session) bool
	EndSwitch(id string)
	SwitchBudget() time.Duration
	QuitAgent(ctx context.Context, id, pane string) (bool, error)
	ShellAfterQuit(ctx context.Context, id, engine string, a host.Agent, h host.Host, ref host.PaneRef) ([]string, string, error)
	SwitchStartCtx(ctx context.Context, a host.Agent, h host.Host, ref host.PaneRef, shells []string, dir, cwd string) (context.Context, context.CancelFunc)
	Start(ctx context.Context, cwd, launcher, prompt, resume, workspaceID, mode, effort, tabName, newID, agentType string, execution any) (*proto.Session, error)
	NoteModes(id, mode, effort string)
	StateRestoreLaunch(id string, prev any, had bool, launcher string)
	ClearPane(ctx context.Context, id string, a host.Agent, h host.Host, ref host.PaneRef) ([]string, string, error)
	Refusal(code, message string) error
	SwitchUnsupported(message string) error
	SwitchUnderWay() error
}

// LiveProc identifies a running Claude Code process for a session, the sink-side DTO of the node liveClaudeProc.
// Fields are unexported: the node maps it back to its own record across the seam.
type LiveProc struct {
	pid     int
	start   string
	pane    string
	panePID int
	argv    []string
}

// NewLiveProc builds a LiveProc from its identity fields.
func NewLiveProc(pid int, start, pane string, panePID int, argv []string) LiveProc {
	return LiveProc{pid: pid, start: start, pane: pane, panePID: panePID, argv: argv}
}

// PID is the process PID in this node's PID namespace.
func (p LiveProc) PID() int { return p.pid }

// Start is the process start mark.
func (p LiveProc) Start() string { return p.start }

// Pane is the terminal pane the process lives in.
func (p LiveProc) Pane() string { return p.pane }

// PanePID is the process PID in the pane host's namespace.
func (p LiveProc) PanePID() int { return p.panePID }

// Argv is the process command line.
func (p LiveProc) Argv() []string { return p.argv }

// Known reports whether any process identity was found.
func (p LiveProc) Known() bool {
	return p.pid > 0 || (p.pane != "" && p.panePID > 0)
}

// RestartGoneError is the restart-dropped signal carrying the ModeRestartReason code.
type RestartGoneError struct {
	why  string
	code string
}

// NewRestartGoneError builds a RestartGoneError.
func NewRestartGoneError(why, code string) RestartGoneError {
	return RestartGoneError{why: why, code: code}
}

func (e RestartGoneError) Error() string { return e.why }

// Code is the ModeRestartReason… code for the drop.
func (e RestartGoneError) Code() string { return e.code }

// ModeRestartMaxAge is how long a pick waits for the turn to end. Long enough for a long turn, short enough that a
// pick the owner has forgotten does not run hours later (#10296; a launcher switch's switchMaxAge is a day).
const ModeRestartMaxAge = 2 * time.Hour

// ErrRestartLater is the sentinel that a restart could not go now and must be retried. The node aliases it so its
// books and callers keep the same value.
var ErrRestartLater = errors.New("the agent is busy: the restart waits for its turn to end")

// ArgsHasPrintFlag reports whether a Claude CLI command line runs in non-interactive print mode (-p / --print)
// before "--" (for example `personad runner` running `claude -p`).
func ArgsHasPrintFlag(argv []string) bool {
	for i := 1; i < len(argv); i++ {
		if argv[i] == "--" {
			return false
		}
		if argv[i] == "-p" || argv[i] == "--print" {
			return true
		}
	}
	return false
}

// ArgvSessionID extracts the explicit session UUID from --session-id / --resume / -r arguments before "--".
// Returns "" when none is present, the value is not a valid session ID, or --fork-session is set (a forked
// process runs a new session rather than the original ID).
func ArgvSessionID(argv []string, validID func(string) bool) string {
	if len(argv) < 2 {
		return ""
	}
	var sessionID, resumeID string
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			break
		}
		if a == "--fork-session" || strings.HasPrefix(a, "--fork-session=") {
			return ""
		}
		switch {
		case a == "--session-id" && i+1 < len(argv):
			i++
			if validID(argv[i]) {
				sessionID = argv[i]
			}
		case strings.HasPrefix(a, "--session-id="):
			if v := strings.TrimPrefix(a, "--session-id="); validID(v) {
				sessionID = v
			}
		case (a == "--resume" || a == "-r") && i+1 < len(argv):
			i++
			if validID(argv[i]) {
				resumeID = argv[i]
			}
		case strings.HasPrefix(a, "--resume="):
			if v := strings.TrimPrefix(a, "--resume="); validID(v) {
				resumeID = v
			}
		case strings.HasPrefix(a, "-r="):
			if v := strings.TrimPrefix(a, "-r="); validID(v) {
				resumeID = v
			}
		}
	}
	return cmp.Or(resumeID, sessionID)
}

// RawHerdrProcessIsClaude classifies a raw host process entry as Claude Code from argv or the host process name.
func RawHerdrProcessIsClaude(p herdr.Process, isClaudeCmd func([]string) bool) bool {
	if len(p.Argv) > 0 {
		if isClaudeCmd(p.Argv) {
			return true
		}
	}
	if host.ClaudeVersionName(p.Name) {
		return true
	}
	started := p.Argv0
	if started == "" && len(p.Argv) > 0 {
		started = p.Argv[0]
	}
	return strings.Contains(strings.ToLower(p.Name), "claude") || strings.Contains(strings.ToLower(filepath.Base(started)), "claude")
}

// ProcDescendants walks the process table from roots and returns every descendant pid. The table maps each pid to
// its parent pid (the node adapter projects its richer proc records).
func ProcDescendants(ctx context.Context, p ModeReflowPort, roots []int) []int {
	if len(roots) == 0 {
		return nil
	}
	table, err := p.ProcessTablePPIDs(ctx)
	if err != nil || len(table) == 0 {
		return nil
	}
	children := make(map[int][]int, len(table))
	for pid, ppid := range table {
		if ppid > 0 && ppid != pid {
			children[ppid] = append(children[ppid], pid)
		}
	}
	seen := make(map[int]bool, len(roots))
	queue := make([]int, 0, len(roots))
	for _, r := range roots {
		if r > 0 && !seen[r] {
			seen[r] = true
			queue = append(queue, r)
		}
	}
	var out []int
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, kid := range children[cur] {
			if kid > 0 && !seen[kid] {
				seen[kid] = true
				out = append(out, kid)
				queue = append(queue, kid)
			}
		}
	}
	return out
}

// LiveClaudeProcessInfo is the four-pass match of the live Claude Code process running session id: hooks/agent
// process, the terminal pane's foreground processes with PID-namespace translation, machine-wide session scan, and
// the host-invisible foreign-namespace fallback.
func LiveClaudeProcessInfo(ctx context.Context, p ModeReflowPort, id string) LiveProc {
	if pid, start := p.AgentProcess(id); pid > 0 {
		return NewLiveProc(pid, start, "", 0, nil)
	}
	if ctx == nil {
		return LiveProc{}
	}
	pane, paneLive := "", false
	if a, ok := p.Agent(id); ok && a.PaneID != "" {
		pane, paneLive = a.PaneID, true
	} else if metadataPane := p.PaneFromMetadata(id); metadataPane != "" {
		pane = metadataPane
	} else if p2, err := p.PaneFor(ctx, id); err == nil {
		pane = p2
	}
	transcriptPath := p.TranscriptPath(id)
	nsState := classic.PIDNSUnknown
	var herdrNS string
	var rawCandidate herdr.Process
	var rawExact bool
	if pane != "" {
		var hostPIDs []int
		rawByHost := map[int]herdr.Process{}
		if rawProcs, state, ns, err := p.PaneForegroundProcesses(ctx, pane); err == nil {
			nsState, herdrNS = state, ns
			for _, rp := range rawProcs {
				if rp.PID <= 0 {
					continue
				}
				if RawHerdrProcessIsClaude(rp, p.IsClaudeCmd) && !ArgsHasPrintFlag(rp.Argv) {
					argID := ArgvSessionID(rp.Argv, p.ValidID)
					if argID == "" || argID == id {
						// Only inspect host sessions/<pid>.json when herdr is confirmed in this node's PID namespace.
						contradicts := false
						if state == classic.PIDNSSame {
							if cID, _, ok := p.LiveClaudeForPID(rp.PID); ok && cID != id {
								contradicts = true
							}
						}
						if !contradicts {
							if argID == id && !rawExact {
								rawCandidate, rawExact = rp, true
							} else if rawCandidate.PID == 0 {
								rawCandidate = rp
							}
						}
					}
				}
				switch state {
				case classic.PIDNSForeign:
					if hp := p.TranslateNSPID(rp.PID, ns); hp > 0 {
						hostPIDs = append(hostPIDs, hp)
						rawByHost[hp] = rp
					}
				case classic.PIDNSSame:
					if p.ProcessAlive(rp.PID, "") {
						hostPIDs = append(hostPIDs, rp.PID)
						rawByHost[rp.PID] = rp
					}
				case classic.PIDNSUnknown:
					// Unknown PID namespace (for example a sibling container): never look herdr's PID up
					// in this machine's process table as if it were a host PID.
				}
			}
		} else if pids, err := p.PaneProcesses(ctx, pane); err == nil {
			hostPIDs = pids
		}
		if desc := ProcDescendants(ctx, p, hostPIDs); len(desc) > 0 {
			hostPIDs = append(hostPIDs, desc...)
		}
		// Pass 1: exact session match (verified sessions/<pid>.json, --session-id/--resume argv, or open transcript fd).
		for _, pid := range hostPIDs {
			if pid <= 0 || !p.ProcessAlive(pid, "") {
				continue
			}
			if cID, _, ok := p.LiveClaudeForPID(pid); ok {
				if cID == id {
					rp := rawByHost[pid]
					return NewLiveProc(pid, p.ProcStartMark(pid), pane, rp.PID, rp.Argv)
				}
				continue
			}
			if argv, err := p.ProcessArgv(pid); err == nil && p.IsClaudeCmd(argv) && !ArgsHasPrintFlag(argv) {
				if argID := ArgvSessionID(argv, p.ValidID); argID == id {
					rp := rawByHost[pid]
					return NewLiveProc(pid, p.ProcStartMark(pid), pane, rp.PID, argv)
				} else if argID != "" {
					continue
				}
				if transcriptPath != "" && p.ProcHasOpenFile(pid, transcriptPath) {
					rp := rawByHost[pid]
					return NewLiveProc(pid, p.ProcStartMark(pid), pane, rp.PID, argv)
				}
			}
		}
		// Pass 2: live Claude running in this session's pane without contradicting session id.
		for _, pid := range hostPIDs {
			if pid > 0 && ClaudePIDMatchesSession(p, pid, id) {
				rp := rawByHost[pid]
				return NewLiveProc(pid, p.ProcStartMark(pid), pane, rp.PID, rp.Argv)
			}
		}
	}
	// Pass 3: machine-wide live Claude scan matching session id by verified sessions/<pid>.json, --session-id/--resume, or open transcript fd.
	if found := FindLiveClaudeBySessionID(ctx, p, id, pane, herdrNS); found.Known() {
		return found
	}
	// Pass 4: host-invisible foreign PID namespace fallback when herdr itself confirmed a live Claude process in the pane.
	// When the PID namespace is unknown, require herdr's own argv to name id so an unverified process is never adopted.
	if rawCandidate.PID > 0 && pane != "" && nsState != classic.PIDNSSame && (rawExact || (paneLive && nsState == classic.PIDNSForeign)) {
		return NewLiveProc(0, "", pane, rawCandidate.PID, rawCandidate.Argv)
	}
	return LiveProc{}
}

// liveCandidate is one machine-wide scan match with its signal strength (lower is stronger).
type liveCandidate struct {
	pid  int
	argv []string
	rank int // 0 verified session file, 1 argv flag, 2 open fd
}

// FindLiveClaudeBySessionID scans this user's live processes for a Claude Code process matching session id
// via start-time-verified sessions/<pid>.json (including container inner NSpid via liveClaudeForPID),
// --session-id / --resume argv, or an open transcript fd.
func FindLiveClaudeBySessionID(ctx context.Context, p ModeReflowPort, id, wantPane, wantNS string) LiveProc {
	if !p.ValidID(id) {
		return LiveProc{}
	}
	procs, _, ok := p.ListUserProcessArgv(true)
	if !ok || len(procs) == 0 {
		return LiveProc{}
	}
	transcriptPath := p.TranscriptPath(id)
	var matches []liveCandidate
	for pid, argv := range procs {
		if pid <= 0 || !p.IsClaudeCmd(argv) || ArgsHasPrintFlag(argv) || !p.ProcessAlive(pid, "") {
			continue
		}
		if cID, kind, verified := p.LiveClaudeForPID(pid); verified {
			if cID == id && kind != "bg" {
				matches = append(matches, liveCandidate{pid: pid, argv: argv, rank: 0})
			}
			continue // start-time-verified sessions/<pid>.json is authoritative (e.g. after /clear)
		}
		if argID := ArgvSessionID(argv, p.ValidID); argID != "" {
			if argID == id {
				matches = append(matches, liveCandidate{pid: pid, argv: argv, rank: 1})
			}
			continue
		}
		if transcriptPath != "" && p.ProcHasOpenFile(pid, transcriptPath) {
			matches = append(matches, liveCandidate{pid: pid, argv: argv, rank: 2})
		}
	}
	if len(matches) == 0 {
		return LiveProc{}
	}
	// Label a matched process with the pane its own environment actually names (never blindly wantPane).
	matchedPane := func(pid int) string {
		refs := p.PaneEnvRefs(pid)
		if len(refs) == 0 {
			return ""
		}
		if wantPane != "" && slices.Contains(refs, wantPane) {
			return wantPane
		}
		return refs[0]
	}
	build := func(m liveCandidate) LiveProc {
		return NewLiveProc(m.pid, p.ProcStartMark(m.pid), matchedPane(m.pid), 0, m.argv)
	}
	if len(matches) == 1 {
		return build(matches[0])
	}
	chosen, unique := PickLiveCandidate(matches, wantPane, wantNS, p.PaneEnvRefs, p.ProcPIDNSOf)
	if !unique {
		return LiveProc{}
	}
	return build(chosen)
}

// PickLiveCandidate disambiguates multiple matches by strongest signal, then target pane env, then target PID
// namespace. It is the pure ranking core of FindLiveClaudeBySessionID: a tie that leaves no unique answer returns
// unique=false.
func PickLiveCandidate(matches []liveCandidate, wantPane, wantNS string, paneRefsOf func(int) []string, nsOf func(int) string) (liveCandidate, bool) {
	bestRank := matches[0].rank
	for _, m := range matches[1:] {
		if m.rank < bestRank {
			bestRank = m.rank
		}
	}
	filtered := make([]liveCandidate, 0, len(matches))
	for _, m := range matches {
		if m.rank == bestRank {
			filtered = append(filtered, m)
		}
	}
	if len(filtered) == 1 {
		return filtered[0], true
	}
	if wantPane != "" && paneRefsOf != nil {
		var inPane []liveCandidate
		for _, m := range filtered {
			if slices.Contains(paneRefsOf(m.pid), wantPane) {
				inPane = append(inPane, m)
			}
		}
		if len(inPane) == 1 {
			return inPane[0], true
		}
	}
	if wantNS != "" {
		var inNS []liveCandidate
		for _, m := range filtered {
			if nsOf(m.pid) == wantNS {
				inNS = append(inNS, m)
			}
		}
		if len(inNS) == 1 {
			return inNS[0], true
		}
	}
	return liveCandidate{}, false
}

// ClaudePIDMatchesSession reports whether pid is a live Claude Code process that does not belong to another session.
func ClaudePIDMatchesSession(p ModeReflowPort, pid int, id string) bool {
	if pid <= 0 || !p.ProcessAlive(pid, "") {
		return false
	}
	if cID, _, verified := p.LiveClaudeForPID(pid); verified {
		return cID == id
	}
	argv, err := p.ProcessArgv(pid)
	if err != nil || !p.IsClaudeCmd(argv) || ArgsHasPrintFlag(argv) {
		return false
	}
	if argID := ArgvSessionID(argv, p.ValidID); argID != "" {
		return argID == id
	}
	return true
}

// PaneProcessStopped reports whether session id's recorded terminal pane no longer hosts a live Claude Code
// process (for example a stale herdr pane left in status "unknown" after Claude exited back to its shell,
// or a pane the host reports gone/finished). Live panes in idle/working/blocked/done states return false so
// modes_process_unknown and modes_no_composer still apply to unmapped live processes.
func PaneProcessStopped(ctx context.Context, p ModeReflowPort, id, pane string) bool {
	if pane == "" {
		return true
	}
	a, live := p.Agent(id)
	if live {
		switch a.AgentStatus {
		case proto.StatusUnknown, proto.StatusOffline, proto.StatusInterrupted:
		default:
			return false
		}
	}
	if LiveClaudeProcessInfo(ctx, p, id).Known() {
		return false
	}
	h, ref, err := p.PaneHost(pane)
	if err != nil {
		return true
	}
	f, ok := h.(host.ForegroundNamer)
	if !ok {
		return false
	}
	names, err := f.PaneForeground(ctx, ref)
	if err != nil {
		return herdr.IsPaneNotFound(err) || errors.Is(err, host.ErrNotRunning) || errors.Is(err, termherdr.ErrTerminalFinished)
	}
	if !live {
		return len(names) > 0 && p.AllShells(names)
	}
	if len(names) == 0 || !p.AllShells(names) {
		return false
	}
	text, readErr := p.ReadPane(ctx, pane, "visible", 60)
	if readErr != nil {
		return herdr.IsPaneNotFound(readErr) || errors.Is(readErr, host.ErrNotRunning) || errors.Is(readErr, termherdr.ErrTerminalFinished)
	}
	return !p.TUIComposerVisible(text) && screen.ParseDialog(text) == nil && !screen.Choosing(text)
}

// QueueModeRestart queues session id's restart in mode for the claude process it runs in now, and has it tried at once
// (it waits when the agent is busy). Where that process cannot be told, nothing is queued (errRestartProcessUnknown).
func QueueModeRestart(ctx context.Context, p ModeReflowPort, id, mode string) error {
	proc := LiveClaudeProcessInfo(ctx, p, id)
	if !proc.Known() {
		p.Logf("session %s: restart in permission mode %s refused: its claude process is not known", id, mode)
		return p.ProcessUnknownError()
	}
	// The Allow All pick queues a restart that later quits this process and resumes the same launcher/profile.
	// Run the same pre-start sign-in gate synchronously here, before the restart is queued and before anything
	// is quit, so an authoritative signed-out profile answers session.modes with the structured 409 and its
	// sign-in guidance instead of queueing a restart whose asynchronous failure would carry an empty reason.
	own, known := p.OwnLauncher(id)
	if !known {
		p.Logf("session %s: restart in permission mode %s refused: its launcher is not known", id, mode)
		return p.ProcessUnknownError()
	}
	prev, _ := p.StateGet(id)
	execution := p.RanExecution(id, prev)
	if err := p.ClaudeStartSignInRefusal(ctx, own, execution); err != nil {
		return err
	}
	p.SetRestartFor(id, mode, time.Now(), proc)
	if proc.PID() > 0 {
		p.Logf("session %s: restart in permission mode %s waits for the agent's turn to end (claude %d)", id, mode, proc.PID())
	} else {
		p.Logf("session %s: restart in permission mode %s waits for the agent's turn to end (pane %s pid %d)", id, mode, proc.Pane(), proc.PanePID())
	}
	p.NotifySessions()
	p.GoTryModeRestart(id)
	return nil
}

// TryModeRestart tries session id's queued restart, when one is due (takeRestart), and settles it.
func TryModeRestart(p ModeReflowPort, id string) {
	if mode := p.ExpireRestart(id, time.Now()); mode != "" {
		why := fmt.Sprintf("picked over %v ago", ModeRestartMaxAge)
		p.Logf("session %s: restart in permission mode %s dropped: %s", id, mode, why)
		p.ReportModeRestart(id, mode, proto.ModeRestartDropped, proto.ModeRestartReasonExpired)
		p.NotifySessions()
		return
	}
	mode := p.TakeRestart(id, time.Now())
	if mode == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), p.ProbeWait())
	defer cancel()
	err := p.RunModeRestart(ctx, id, mode)
	if !p.SettleRestart(id, mode, err, time.Now()) {
		return
	}
	var gone RestartGoneError
	switch {
	case err == nil:
		p.Logf("session %s: restarted in permission mode %s", id, mode)
		p.ReportModeRestart(id, mode, proto.ModeRestartDone, "")
	case errors.Is(err, ErrRestartLater):
	case errors.As(err, &gone):
		p.Logf("session %s: restart in permission mode %s dropped: %v", id, mode, err)
		p.ReportModeRestart(id, mode, proto.ModeRestartDropped, gone.Code())
	default:
		p.Logf("session %s: restart in permission mode %s dropped: %v", id, mode, err)
		p.ReportModeRestart(id, mode, proto.ModeRestartFailed, RestartFailure(err))
	}
	p.NotifySessions()
}

// RestartInMode quits session id's agent and resumes it in the same terminal, on its own launcher and model, in mode.
// A start that does not come up is followed by one in the mode it had, as a failed launcher switch comes back.
func RestartInMode(ctx context.Context, p ModeReflowPort, id, mode string) error {
	defer p.MarkSwitching(id)()
	a, h, ref, err := p.SwitchSession(ctx, id, false)
	if err != nil {
		return err
	}
	own, known := p.OwnLauncher(id)
	cwd := p.SwitchCwd(id, a)
	if !known || cwd == "" {
		return p.SwitchUnsupported("Persona cannot tell the launcher or the folder to resume it with")
	}
	prev, had := p.StateGet(id)
	resumeMode, effort := p.ResumeWith(id)
	execution := p.RanExecution(id, prev)
	// The last look before the first Ctrl+C.
	if why := p.SwitchBusy(ctx, id); why != "" {
		return ErrRestartLater
	}
	// The Allow All restart resumes the same profile after quitting this process. Run the same
	// pre-start sign-in gate here, before the quit, so an authoritative signed-out profile leaves
	// the running session untouched instead of destroying it and then refusing the resume.
	if err := p.ClaudeStartSignInRefusal(ctx, own, execution); err != nil {
		return err
	}
	row := proto.Session{SessionID: id, Cwd: cwd, Launcher: own, Agent: "claude", Status: proto.StatusIdle, Starting: true,
		StartedByPersona: had, UpdatedAt: time.Now().UTC(), WorkspaceID: a.WorkspaceID, PermissionMode: resumeMode, BypassPending: true}
	if !p.SwitchBegin(id, row) {
		return p.SwitchUnderWay()
	}
	defer func() {
		p.EndSwitch(id)
		p.NotifySessions()
	}()
	// From the first Ctrl+C on, on its own clock: the agent is never left half restarted.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.SwitchBudget())
	defer cancel()
	p.Logf("session %s: restarting in %s on launcher %s in %s", id, mode, own, a.PaneID)
	if quit, err := p.QuitAgent(wctx, id, a.PaneID); err != nil || !quit {
		return p.Refusal(proto.CodeSwitchNotStopped, fmt.Sprintf("the agent did not quit (%v); it runs on as before", err))
	}
	shells, dir, err := p.ShellAfterQuit(wctx, id, "claude", a, h, ref)
	if err != nil {
		return p.Refusal(proto.CodeSwitchFailedStopped, fmt.Sprintf("the agent quit, but its terminal did not come back to a shell prompt: %v", err))
	}
	start := func(mode string, shells []string, dir string) error {
		sctx, cancel := p.SwitchStartCtx(wctx, a, h, ref, shells, dir, cwd)
		defer cancel()
		_, err := p.Start(sctx, cwd, own, "", id, a.WorkspaceID, mode, effort, "", "", "claude", execution)
		return err
	}
	startErr := start(mode, shells, dir)
	if startErr == nil {
		p.NoteModes(id, mode, "")
		return nil
	}
	p.Logf("session %s: the agent did not come up in %s: %v", id, mode, startErr)
	p.StateRestoreLaunch(id, prev, had, own)
	if shells, dir, err = p.ClearPane(wctx, id, a, h, ref); err == nil {
		err = start(resumeMode, shells, dir)
		p.StateRestoreLaunch(id, prev, had, own)
	}
	if err != nil {
		return p.Refusal(proto.CodeSwitchFailedStopped, fmt.Sprintf("the agent did not come up in %s (%v), nor again as before (%v); it has stopped", mode, startErr, err))
	}
	return p.Refusal(proto.CodeSwitchFailed, fmt.Sprintf("the agent did not come up in %s (%v); it runs as before", mode, startErr))
}

// RestartFailure is the ModeRestartReason… of a restart that did not work, "" for one the node cannot name.
func RestartFailure(err error) string {
	var re *rpc.Error
	if !errors.As(err, &re) {
		return ""
	}
	switch re.Code {
	case proto.CodeSwitchNotStopped:
		return proto.ModeRestartReasonNotStopped
	case proto.CodeSwitchFailed:
		return proto.ModeRestartReasonStartFailed
	case proto.CodeSwitchFailedStopped:
		return proto.ModeRestartReasonStopped
	case proto.CodeClaudeNotLoggedIn:
		// The synchronous pick gate normally answers this before the restart is queued; this covers the narrow race
		// where the probe failed open at pick time or the profile signed out while the restart waited for the turn.
		return proto.ModeRestartReasonClaudeNotLoggedIn
	}
	return ""
}
