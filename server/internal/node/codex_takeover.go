package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codextakeover"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	codexTakeoverPrepare = "session.codex.takeover.prepare"
	codexTakeoverCommit  = "session.codex.takeover.commit"
	takeoverPlanTTL      = 2 * time.Minute
	takeoverExitWait     = 20 * time.Second
)

type codexWriter struct {
	PID   int
	Start string
}

type codexTakeoverPlan struct {
	proto.CodexTakeover
	Token              string `json:"token"`
	Cwd                string `json:"cwd"`
	TranscriptPath     string `json:"transcript_path"`
	ContinuationPrompt string `json:"continuation_prompt"`
	id                 string
	source             codexSource
	writers            []codexWriter
	expires            time.Time
}

type codexTakeovers struct {
	mu     sync.Mutex
	plans  map[string]codexTakeoverPlan
	failed map[string]bool
	// Tests replace the OS boundary, never the confirmation and identity checks.
	writers  func(codexSource) ([]codexWriter, error)
	shared   func(context.Context, codexSource) ([]string, error)
	stop     func(context.Context, codexWriter) error
	lockHeld func(codexSource) bool
}

func takeoverRefusal(key string) error {
	return refusal("codex_takeover_"+key, i18n.Err("codex-takeover."+key).Error(), nil)
}

// probeCodexWriterLock is codexWriterLockHeldOS, indirected so tests can count OS flock probes.
var probeCodexWriterLock = codexWriterLockHeldOS

func (n *Node) codexWriterLockHeld(src codexSource) bool {
	return n.codexWriterLockHeldIn(src, nil)
}

// codexWriterLockHeldIn is codexWriterLockHeld sharing a per-pass directory listing of
// <home>/thread-writer-locks. When <thread>.lock is absent from the directory listing, the
// thread cannot hold a writer lock, avoiding per-row os.Open syscalls on every 1s list pass.
// Present lock files are still flock-probed once per pass; nil-pass callers always probe directly.
func (n *Node) codexWriterLockHeldIn(src codexSource, pass *codexListPass) bool {
	if n != nil && n.takeovers.lockHeld != nil {
		return n.takeovers.lockHeld(src)
	}
	if src.home == "" || src.thread == "" {
		return false
	}
	if pass == nil {
		return probeCodexWriterLock(src)
	}
	key := codexWriterLockKey{home: src.home, thread: src.thread}
	if held, ok := pass.writerLocks[key]; ok {
		return held
	}
	names, ok := pass.writerLockNames(src.home)
	held := false
	if !ok || names[src.thread+".lock"] {
		held = probeCodexWriterLock(src)
	}
	if pass.writerLocks == nil {
		pass.writerLocks = make(map[codexWriterLockKey]bool)
	}
	pass.writerLocks[key] = held
	return held
}

// codexLiveCannotQuit reports whether discoverCodex saw the rollout's current holder as a process that cannot be
// gracefully exited without OS signals (ordinary external terminal, Windows, or app-server).
func (n *Node) codexLiveCannotQuit(id string) bool {
	if n == nil || n.codices == nil {
		return false
	}
	n.codices.mu.Lock()
	canQuit, tracked := n.codices.liveCanQuit[id]
	n.codices.mu.Unlock()
	return tracked && !canQuit
}

// codexDesktopConflict reports whether a Codex App process could still own or write threads in src.home.
// When fresh is false and pass is non-nil, desktop bus availability is reused from the per-home list pass cache.
func (n *Node) codexDesktopConflict(src codexSource, fresh bool, pass *codexListPass) bool {
	if src.home == "" {
		return true
	}
	if !fresh && pass != nil {
		if pass.desktopBusAvailable(src.home) {
			return true
		}
	} else if codexDesktopBusAvailable(src.home) {
		return true
	}
	if n == nil || n.codices == nil {
		return false
	}
	if !fresh {
		n.codices.mu.Lock()
		conflict := n.codices.stdioHomes[src.home]
		n.codices.mu.Unlock()
		return conflict
	}
	n.codices.mu.Lock()
	checked, scan := n.codices.checked, n.codices.scan
	n.codices.mu.Unlock()
	var procs []codexProcess
	complete := true
	switch {
	case checked != nil:
		procs, complete = checked()
	case scan != nil:
		procs = scan()
	default:
		procs, complete = scanCodexProcessesChecked()
	}
	if !complete {
		return true
	}
	for _, p := range procs {
		if p.endpoint == "stdio://" && canonicalCodexHome(firstNonEmpty(p.home, n.codexHome()), n.home) == src.home {
			return true
		}
	}
	return false
}

func (n *Node) takeoverSource(id string) (codexSource, bool) {
	src, ok := n.codexSource(id)
	if !ok || n.codexBlocked(id) || n.isAssistantSession(id) || n.ownedAssistantSource(src.thread) {
		return codexSource{}, false
	}
	if _, live := n.agent(id); live {
		return codexSource{}, false
	}
	o := codexThreadOrigin(src)
	if (!o.cli && !o.desktop && !o.interactive()) || o.exec || o.sub || o.parent != "" || o.guardian {
		return codexSource{}, false
	}
	if o.cli && (src.path == "" || !n.codices.matchesSourceID(id, src)) {
		return codexSource{}, false
	}
	if o.desktop && src.path == "" {
		if _, hasAppRow := codexAppThreadOf(src); !hasAppRow {
			return codexSource{}, false
		}
	}
	if _, _, err := n.codexOwner(id); !errors.Is(err, errCodexNoOwner) {
		return codexSource{}, false
	}
	return src, true
}

func (n *Node) codexEncryptedFailed(id string, m quickMeta) bool {
	n.takeovers.mu.Lock()
	failed := n.takeovers.failed[id]
	n.takeovers.mu.Unlock()
	return failed || encryptedCodexFailure(m.turnErr.code+" "+m.turnErr.text)
}

func codexHomeArgv(argv []string, srcHome, defaultHome string) []string {
	return codextakeover.HomeArgv(argv, srcHome, defaultHome)
}

// takeoverHost selects an enabled terminal host.Launcher (herdr, herdr-core, Orca, tern, ...): the start's host first,
// then the engine set's. Orca resumes a Codex thread as herdr does since #17044 (resumeCodex: a new terminal in the
// worktree holding the thread's directory); before that a takeover never went to Orca, and an Orca-only computer had no
// terminal engine for it.
func (n *Node) takeoverHost(ctx context.Context) (context.Context, error) {
	if n == nil || n.hosts == nil {
		return ctx, noEngineRefusal()
	}
	var candidates []string
	if start := n.startKind(ctx); start != "" && !proto.RuntimeEngine(start) {
		candidates = append(candidates, start)
	}
	for _, kind := range n.engineChoice().Hosts {
		if kind == "" || proto.RuntimeEngine(kind) || slices.Contains(candidates, kind) {
			continue
		}
		candidates = append(candidates, kind)
	}
	var firstErr error
	for _, kind := range candidates {
		if err := n.checkStartHost(kind); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if _, err := hostCapFor[host.Launcher](n, kind); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		return withStartHost(ctx, kind), nil
	}
	if firstErr != nil {
		return ctx, firstErr
	}
	return ctx, noEngineRefusal()
}

// canContinueCodex reports whether this node can at least start a fresh session for continuation.
func (n *Node) canContinueCodex(ctx context.Context) bool {
	if n == nil || n.hosts == nil {
		return false
	}
	kind := n.startKind(ctx)
	if kind == "" {
		return false
	}
	if err := n.checkStartHost(kind); err != nil {
		return false
	}
	if proto.RuntimeEngine(kind) {
		return n.runtimes != nil
	}
	_, err := hostCapFor[host.Launcher](n, kind)
	return err == nil
}

// The listing is advisory. Preparation and commit both inspect the actual writer and lock again.
func (n *Node) codexTakeoverRow(id string, src codexSource, m quickMeta, running bool) *proto.CodexTakeover {
	return n.codexTakeoverRowIn(id, src, m, running, nil)
}

func (n *Node) codexTakeoverRowIn(id string, src codexSource, m quickMeta, running bool, pass *codexListPass) *proto.CodexTakeover {
	o := codexThreadOriginIn(src, pass)
	if (!o.cli && !o.desktop && !o.interactive()) || o.exec || o.sub || o.parent != "" || o.guardian {
		return nil
	}
	if o.cli && (src.path == "" || !n.codices.matchesSourceID(id, src)) {
		return nil
	}
	desktop := o.desktopThread(src, pass)
	if desktop {
		if running {
			return nil
		}
		if src.path == "" {
			t, ok := codexAppThreadOfIn(src, pass)
			if !ok || t.Cwd == "" || n.codexAppHistoryPath(src, pass) == "" {
				return nil
			}
		} else if m.cwd == "" {
			if rm, ok := metaOfIn(src.home, src.path, pass); !ok || rm.cwd == "" {
				return nil
			}
		}
	}
	_, hostErr := n.takeoverHost(context.Background())
	hasShared := n.codexSharedRemoteIn(src.home, pass) != nil
	canResumeTarget := hostErr == nil || hasShared
	if !canResumeTarget && !n.canContinueCodex(context.Background()) {
		return nil
	}
	state := &proto.CodexTakeover{Running: running, CanResume: canResumeTarget, AppOwned: desktop}
	encryptedFailed := n.codexEncryptedFailed(id, m)
	var desktopAppRunning, desktopComplete bool
	if desktop {
		if pass != nil {
			desktopAppRunning = pass.desktopRunning(n, src.home)
			desktopComplete = true
		} else {
			desktopAppRunning, desktopComplete = n.codexAppRunningNow(src.home)
		}
	}
	writerLockHeld := n.codexWriterLockHeldIn(src, pass)
	decision := codextakeover.DecideRow(codextakeover.NewRowFacts(
		running, encryptedFailed, canResumeTarget, desktop,
		desktopAppRunning, desktopComplete,
		src.path == "" || src.thread != id || n.codexTurnRunning(src, m) || writerLockHeld,
		writerLockHeld,
		runtime.GOOS == "windows" || n.codexLiveCannotQuit(id),
	))
	state.Running = decision.Running()
	state.CanResume = decision.CanResume()
	state.Reason = decision.Reason()
	return state
}

func encryptedCodexFailure(text string) bool {
	return codextakeover.EncryptedFailure(text)
}

func (n *Node) prepareCodexTakeover(ctx context.Context, id string) (*codexTakeoverPlan, error) {
	plan, err := codextakeover.Prepare(ctx, id, n.codexTakeoverPorts(), codexTakeoverStore{n: n})
	if err != nil {
		return nil, err
	}
	n.takeovers.mu.Lock()
	stored := n.takeovers.plans[plan.Token]
	n.takeovers.mu.Unlock()
	return &stored, nil
}

func (n *Node) commitCodexTakeover(ctx context.Context, id, token string, confirm bool) (session *proto.Session, err error) {
	defer n.execution().Writes().Take(id)()
	defer func() {
		if err != nil && encryptedCodexFailure(err.Error()) {
			n.takeovers.mu.Lock()
			if n.takeovers.failed == nil {
				n.takeovers.failed = map[string]bool{}
			}
			n.takeovers.failed[id] = true
			n.takeovers.mu.Unlock()
			err = takeoverRefusal("continue_only")
		}
	}()
	out, err := codextakeover.Commit(ctx, id, token, confirm, n.codexTakeoverPorts(), codexTakeoverStore{n: n})
	if err != nil {
		return nil, err
	}
	if s, ok := out.(*proto.Session); ok {
		return s, nil
	}
	return nil, nil
}

func hasLeadingEnvArg(argv []string, name string) bool {
	return codextakeover.HasLeadingEnvArg(argv, name)
}

// Takeover has its own budget for joining an existing thread on the shared server.
const codexTakeoverWait = 60 * time.Second

func (n *Node) waitCodexTakeover(ctx context.Context, id, pane string) error {
	wait, cancel := context.WithTimeout(ctx, codexTakeoverWait)
	defer cancel()
	for {
		if err := n.waitCodexBox(wait, pane, codexTakeoverWait); err != nil {
			if wait.Err() != nil {
				return takeoverRefusal("not_ready")
			}
			return err
		}
		// The TUI can briefly draw an empty composer before its trust dialog.
		// Only the original thread loaded and joined on the shared server proves readiness.
		if c, thread, err := n.codexOwner(id); err == nil {
			if !thread.joined {
				if err := c.join(wait, id, false); err != nil {
					return err
				}
			}
			if route, _ := n.codexRoute(id); route == codexRouteAppServer {
				return nil
			}
		} else if !errors.Is(err, errCodexNoOwner) {
			return err
		}
		if !sleepCtx(wait, codexStartPoll) {
			return takeoverRefusal("not_ready")
		}
	}
}

func (n *Node) takeoverWriters(src codexSource) ([]codexWriter, error) {
	if n.takeovers.writers != nil {
		return n.takeovers.writers(src)
	}
	// Discovery's shared process snapshot lasts ten seconds, which is unsafe at a writer handoff.
	procSnapshot.Lock()
	procSnapshot.at = time.Time{}
	procSnapshot.Unlock()
	n.codices.mu.Lock()
	scan := n.codices.checked
	n.codices.mu.Unlock()
	if scan == nil {
		scan = scanCodexProcessesChecked
	}
	procs, complete := scan()
	files, read := scanOpenRollouts(procs)
	if !complete || !read {
		return nil, takeoverRefusal("unavailable")
	}
	disco := make([]codexdiscovery.Process, 0, len(procs))
	for _, p := range procs {
		disco = append(disco, codexDiscoveryFromProcess(p))
	}
	writers, blocked := codextakeover.CorrelateWriters(disco, files, src.home, src.thread,
		pathWithin, rolloutThreadID, procStartMark)
	if blocked != "" {
		return nil, takeoverRefusal(blocked)
	}
	out := make([]codexWriter, 0, len(writers))
	for _, w := range writers {
		out = append(out, codexWriter{PID: w.PID(), Start: w.Start()})
	}
	return out, nil
}

// codexDiscoveryFromProcess maps the node codexProcess onto the leaf discovery
// shape (the reverse of mapCodexDiscoveryProcess).
func codexDiscoveryFromProcess(p codexProcess) codexdiscovery.Process {
	return codexdiscovery.Process{
		PID:          p.pid,
		Home:         p.home,
		Endpoint:     p.endpoint,
		Pane:         p.pane,
		HerdrSession: p.herdrSession,
		Desktop:      p.desktop,
		TmuxPane:     p.tmuxPane,
		TmuxSocket:   p.tmuxSocket,
		HerdrCore:    p.herdrCore,
		TernPane:     p.ternPane,
		OrcaHandle:   p.orcaHandle,
		OrcaPane:     p.orcaPane,
	}
}

func (n *Node) sharedTakeoverCodex(ctx context.Context, src codexSource) ([]string, error) {
	socket := filepath.Join(src.home, "app-server-control", "app-server-control.sock")
	if _, err := codexSocketPath(socket); err != nil {
		dir := n.codexDaemonDir()
		if dir == "" {
			return nil, takeoverRefusal("shared_unavailable")
		}
		start, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(start, "codex", "app-server", "daemon", "start")
		cmd.Dir = dir
		cmd.Env = append(withoutEnv(os.Environ(), []string{"CODEX_HOME"}), "CODEX_HOME="+src.home)
		// Output may contain local account/configuration details; it must not reach the API.
		if err := cmd.Run(); err != nil {
			return nil, takeoverRefusal("shared_unavailable")
		}
	}
	if _, _, err := validateCodexEndpoint("unix://" + socket); err != nil {
		return nil, takeoverRefusal("shared_unavailable")
	}
	n.discoverCodex()
	argv := []string{"codex", "--remote", "unix://" + socket}
	if src.home != "" && src.home != canonicalCodexHome(n.codexHome(), n.home) {
		argv = append([]string{"CODEX_HOME=" + src.home}, argv...)
	}
	return argv, nil
}

func settledTakeoverTranscript(ctx context.Context, path string, busy error) error {
	return codextakeover.SettledTranscript(ctx, path, busy)
}

// Only bounded plain conversation excerpts cross into the new Agent. Tool arguments,
// system instructions, and encrypted compacted input are not copied into its prompt.
func codexContinuation(path string) ([]prompts.CodexContinuationMessage, error) {
	return codextakeover.Continuation(path)
}

func (n *Node) codexTakeoverCall(ctx context.Context, method string, params json.RawMessage) (any, error) {
	var p struct {
		SessionID   string `json:"session_id"`
		Token       string `json:"token"`
		ConfirmStop bool   `json:"confirm_stop"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	if method == codexTakeoverPrepare {
		return n.prepareCodexTakeover(ctx, p.SessionID)
	}
	s, err := n.commitCodexTakeover(ctx, p.SessionID, p.Token, p.ConfirmStop)
	return map[string]any{"session": s}, err
}

// leafSource maps the node codexSource onto the leaf SourceInfo.
func leafSource(src codexSource) codextakeover.SourceInfo {
	return codextakeover.SourceInfo{Home: src.home, Thread: src.thread, Path: src.path}
}

func nodeSource(src codextakeover.SourceInfo) codexSource {
	return codexSource{home: src.Home, thread: src.Thread, path: src.Path}
}

func leafWriters(ws []codexWriter) []codextakeover.WriterInfo {
	out := make([]codextakeover.WriterInfo, 0, len(ws))
	for _, w := range ws {
		out = append(out, codextakeover.NewWriterInfo(w.PID, w.Start))
	}
	return out
}

// codexTakeoverStore adapts the node plans map to the leaf PlanStore. The node
// keeps codexTakeoverPlan (with its codexSource/codexWriter private fields and
// JSON tags) for the white-box tests; the leaf Plan carries the same data in
// leaf types and is converted at the boundary.
type codexTakeoverStore struct{ n *Node }

func (s codexTakeoverStore) Put(p codextakeover.Plan, now time.Time, ttl time.Duration) {
	n := s.n
	n.takeovers.mu.Lock()
	defer n.takeovers.mu.Unlock()
	if n.takeovers.plans == nil {
		n.takeovers.plans = map[string]codexTakeoverPlan{}
	}
	src := nodeSource(p.Source())
	ws := make([]codexWriter, 0, len(p.Writers()))
	for _, w := range p.Writers() {
		ws = append(ws, codexWriter{PID: w.PID, Start: w.Start})
	}
	plan := codexTakeoverPlan{
		CodexTakeover:      p.CodexTakeover,
		Token:              p.Token,
		Cwd:                p.Cwd,
		TranscriptPath:     p.TranscriptPath,
		ContinuationPrompt: p.ContinuationPrompt,
		id:                 p.ID(),
		source:             src,
		writers:            ws,
		expires:            p.Expires(),
	}
	for token, old := range n.takeovers.plans {
		if now.After(old.expires) || old.id == p.ID() {
			delete(n.takeovers.plans, token)
		}
	}
	n.takeovers.plans[p.Token] = plan
}

func (s codexTakeoverStore) Consume(token string) (codextakeover.Plan, bool) {
	n := s.n
	n.takeovers.mu.Lock()
	defer n.takeovers.mu.Unlock()
	p, ok := n.takeovers.plans[token]
	if ok {
		delete(n.takeovers.plans, token) // one confirmation authorizes one attempt
	}
	if !ok {
		return codextakeover.Plan{}, false
	}
	return codextakeover.NewPlan(p.CodexTakeover, p.Token, p.Cwd, p.TranscriptPath, p.ContinuationPrompt,
		p.id, leafSource(p.source), leafWriters(p.writers), p.expires), true
}

// codexTakeoverPorts binds the Node's live collaborators to the leaf engine.
func (n *Node) codexTakeoverPorts() codextakeover.TakeoverPorts {
	return codextakeover.TakeoverPorts{
		Refusal:  takeoverRefusal,
		NewToken: newUUID,
		Now:      time.Now,
		TTL:      takeoverPlanTTL,
		Source:   n.leafTakeoverSource,
		SourceMatches: func(id string, src codextakeover.SourceInfo) bool {
			return n.codices.matchesSourceID(id, nodeSource(src))
		},
		Host:              n.takeoverHost,
		CanContinue:       n.canContinueCodex,
		SharedRemote:      func(home string) any { return n.codexSharedRemote(home) },
		HasShared:         func(home string) bool { return n.codexSharedRemote(home) != nil },
		StatMeta:          n.leafStatCwd,
		AppThread:         n.leafAppThread,
		RefreshAppHistory: n.refreshCodexAppHistory,
		AppHistoryPath:    func(src codextakeover.SourceInfo) string { return n.codexAppHistoryPath(nodeSource(src), nil) },
		Row:               n.leafTakeoverRow,
		Writers:           n.leafTakeoverWriters,
		WriterLockHeld:    func(src codextakeover.SourceInfo) bool { return n.codexWriterLockHeld(nodeSource(src)) },
		LiveCannotQuit:    n.codexLiveCannotQuit,
		TurnRunning:       n.leafTurnRunning,
		RemoteConnecting:  n.codexRemoteConnecting,
		PrepareQuit:       n.leafPrepareQuit,
		StopPreconfigured: func() bool { return n.takeovers.stop != nil },
		Continuation:      n.leafContinuation,

		DesktopConflict:  n.leafDesktopConflict,
		AppRunningNow:    n.codexAppRunningNow,
		SharedArgv:       n.leafSharedArgv,
		HasLeadingEnvArg: hasLeadingEnvArg,
		StopWriter:       n.leafStopWriter,
		SettledTranscript: func(ctx context.Context, path string) error {
			return settledTakeoverTranscript(ctx, path, takeoverRefusal("writer_busy"))
		},
		RestoreArchived: n.restoreArchivedCodex,
		CodexPath:       n.codexPath,
		ColdResume:      n.leafColdResume,
		ColdSession:     n.leafColdSession,
		LauncherFor:     n.leafLauncherFor,
		WorkspaceFor:    n.leafWorkspaceFor,
		HomeArgv:        n.leafHomeArgv,
		ResumeCodex:     n.leafResumeCodex,
		AgentPane:       n.leafAgentPane,
		WaitTakeover:    n.waitCodexTakeover,
		PutState:        n.leafPutState,
		SessionFor:      n.leafSessionFor,

		DefaultHome:   func() string { return n.codexHome() },
		NodeHome:      func() string { return n.home },
		StartKind:     n.startKind,
		ResumeTabName: n.resumeTabName,

		RemoteSpecID: func(remote any) string {
			if r, ok := remote.(*codexRemote); ok {
				return r.spec.ID
			}
			return ""
		},
		ColdFallbackSession: n.leafColdFallback,
	}
}

func (n *Node) leafTakeoverSource(id string) (codextakeover.SourceInfo, bool) {
	src, ok := n.takeoverSource(id)
	return leafSource(src), ok
}

func (n *Node) leafStatCwd(path string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	return n.meta(path, st).cwd, nil
}

func (n *Node) leafAppThread(src codextakeover.SourceInfo) (string, bool) {
	t, ok := codexAppThreadOf(nodeSource(src))
	return t.Cwd, ok
}

func (n *Node) leafTakeoverRow(id string, src codextakeover.SourceInfo, transcriptPath string) *proto.CodexTakeover {
	var m quickMeta
	if transcriptPath != "" {
		if st, err := os.Stat(transcriptPath); err == nil {
			m = n.meta(transcriptPath, st)
		}
	}
	return n.codexTakeoverRowIn(id, nodeSource(src), m, false, nil)
}

func (n *Node) leafTakeoverWriters(src codextakeover.SourceInfo) ([]codextakeover.WriterInfo, error) {
	ws, err := n.takeoverWriters(nodeSource(src))
	return leafWriters(ws), err
}

func (n *Node) leafTurnRunning(src codextakeover.SourceInfo) bool {
	s := nodeSource(src)
	var m quickMeta
	if src.Path != "" {
		if st, err := os.Stat(src.Path); err == nil {
			m = n.meta(src.Path, st)
		}
	}
	return n.codexTurnRunning(s, m)
}

func (n *Node) leafPrepareQuit(ctx context.Context, w codextakeover.WriterInfo) (func() error, error) {
	return n.prepareCodexWriterQuit(ctx, codexWriter{PID: w.PID, Start: w.Start})
}

func (n *Node) leafContinuation(path string) (string, error) {
	messages, err := codexContinuation(path)
	if err != nil {
		return "", err
	}
	return prompts.RenderCodexContinuation(prompts.CodexContinuation{Path: path, Messages: messages}), nil
}

func (n *Node) leafDesktopConflict(src codextakeover.SourceInfo) bool {
	s := nodeSource(src)
	o := readCodexOrigin(s.path)
	return o.desktopThread(s, nil) && n.codexDesktopConflict(s, true, nil)
}

func (n *Node) leafSharedArgv(ctx context.Context, src codextakeover.SourceInfo) ([]string, error) {
	shared := n.takeovers.shared
	if shared == nil {
		shared = n.sharedTakeoverCodex
	}
	return shared(ctx, nodeSource(src))
}

func (n *Node) leafStopWriter(ctx context.Context, w codextakeover.WriterInfo) error {
	stop := n.takeovers.stop
	if stop == nil {
		stop = n.stopCodexWriter
	}
	return stop(ctx, codexWriter{PID: w.PID, Start: w.Start})
}

func (n *Node) leafColdResume(ctx context.Context, remote any, id string, src codextakeover.SourceInfo, cwd string) error {
	r, ok := remote.(*codexRemote)
	if !ok || r == nil {
		return takeoverRefusal("shared_unavailable")
	}
	return r.coldResume(ctx, id, nodeSource(src), cwd)
}

func (n *Node) leafColdSession(id string) *proto.Session {
	for _, s := range n.codexSessions(map[string]bool{}) {
		if s.SessionID == id {
			out := s
			return &out
		}
	}
	return nil
}

func (n *Node) leafLauncherFor(kind string) (any, error) {
	return n.launcherFor(kind)
}

func (n *Node) leafWorkspaceFor(ctx context.Context, launch any, cwd string) (string, error) {
	l, _ := launch.(host.Launcher)
	return n.workspaceFor(ctx, l, cwd)
}

func (n *Node) leafHomeArgv(argv []string, home string) []string {
	return codexHomeArgv(argv, home, canonicalCodexHome(n.codexHome(), n.home))
}

func (n *Node) leafResumeCodex(ctx context.Context, launch any, id string, st codextakeover.SessionState, argv []string, prompt, ws, tabName string) error {
	l, _ := launch.(host.Launcher)
	return n.resumeCodex(ctx, l, id, sessionState{Launcher: st.Launcher, Cwd: st.Cwd}, argv, prompt, ws, tabName)
}

func (n *Node) leafAgentPane(id string) (string, bool) {
	a, ok := n.agent(id)
	return a.PaneID, ok
}

func (n *Node) leafPutState(id string, st codextakeover.SessionState) {
	n.state.put(id, sessionState{Launcher: st.Launcher, Cwd: st.Cwd, Pane: st.Pane})
}

func (n *Node) leafSessionFor(id string) *proto.Session {
	a, ok := n.agent(id)
	if !ok {
		return nil
	}
	return n.sessionFor(id, a)
}

func (n *Node) leafColdFallback(id, thread, cwd, instanceID string) *proto.Session {
	return &proto.Session{
		SessionID:        id,
		Agent:            "codex",
		SourceKind:       "codex_app_server",
		SourceInstanceID: instanceID,
		SourceThreadID:   thread,
		Cwd:              cwd,
		Status:           proto.StatusDone,
		Attached:         true,
		Capabilities:     &proto.SessionCapabilities{Read: true, Send: true, Attach: true, Approve: true},
	}
}
