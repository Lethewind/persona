// Package host runs plugins for the hub (docs/plans/plan-extensions.md "4" and "6"): it starts a plugin's program when
// something needs it and stops it when nothing does, restarts it with a backoff when it exits, speaks the plugin
// protocol with it (initialize, ping, namespaced calls over internal/rpc), and keeps the HTTP side of a plugin that
// serves one (GET /health). A plugin elsewhere is reached on its sockets instead of started.
package host

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/supervise/liveness"
	"github.com/nwverse/persona/server/internal/sysmon"

	"github.com/nwverse/persona/server/internal/i18n"
)

// States a plugin's process is in.
const (
	StateStopped  = "stopped"  // not running, and nothing needs it (not an error)
	StateStarting = "starting" // started, not ready yet
	StateRunning  = "running"
	StateError    = "error" // exited, failed to start, or not answering; it is tried again after a backoff
)

// Timings (variables: tests shorten them).
var (
	RestartFirst          = 2 * time.Second
	RestartLast           = 5 * time.Minute
	RanAWhile             = time.Minute
	ReadyWithin           = 30 * time.Second // initialize, or a first good /health for a lazily started one
	DefaultIdle           = 10 * time.Minute
	DefaultCall           = 30 * time.Second
	PingEvery             = 30 * time.Second
	PingTimeout           = 10 * time.Second
	HealthFirst           = time.Second      // /health while it is starting
	HealthEvery           = 10 * time.Second // and once it is up
	HealthTimeout         = 5 * time.Second  // for one /health answer
	StopGrace             = 5 * time.Second  // after stdin closes, and again after SIGTERM
	StrikesToKill         = 3                // timeouts or missed pings in a row before it is restarted
	LogLineMost           = 4 << 10
	RemoteRetry           = 10 * time.Second       // an attached plugin that cannot be reached is tried again this often
	OfflineGrace          = 30 * time.Second       // and is starting for this long after it went offline, then an error
	PeerExitWait          = 250 * time.Millisecond // brief wait after RPC pipe EOF to capture SIGKILL/OOM exit status
	OOMRestartFirst       = 30 * time.Second       // initial backoff after external SIGKILL / suspected OOM
	OOMRestartLast        = 30 * time.Minute       // max backoff for repeated SIGKILL / suspected OOM
	CrashWindow           = 15 * time.Minute       // sliding window for repeated OOM / crash circuit breaker
	OOMBreakerThreshold   = 3                      // SIGKILL / suspected OOM exits in CrashWindow before pausing auto-restart
	CrashBreakerThreshold = 6                      // rapid non-OOM crashes (< RanAWhile) in CrashWindow before pausing auto-restart
	BusyExpiry            = 30 * time.Minute       // a host.busy report holds for this long unless the program reports again
)

// ErrNotRunning is a call to a plugin that is not running and is not started by calls.
var ErrNotRunning = i18n.ErrEnglish("extension-status.not_running")

// Spec is how to run one plugin.
type Spec struct {
	ID, Name string

	// Command is the program (an absolute path); "" when the hub does not run it (RPCSocket / Socket elsewhere).
	Command string
	Args    []string
	Dir     string
	Env     []string // added to the hub's environment
	// StartEnv is more environment, asked at each start of the program (a credential made new each time).
	StartEnv func() []string
	// CleanEnv: the program gets only the basics of the hub's environment (PassEnv), not all of it: the hub's may
	// hold its own credentials (a database URL). An installed plugin's is clean; the hub's own and hub.json's are not.
	CleanEnv  bool
	Resources *extension.Resources // declared sandbox quotas, before enforcement defaults
	// Wrap, when set, is the command line that really runs Command and Args (a sandbox around it), and more environment
	// for that one start; asked at each start.
	Wrap func(command string, args []string) (string, []string, []string, error)
	// Prepare is Wrap with per-run resource ownership (for sealed artifacts).
	// It takes precedence over Wrap. Disposal runs on every start failure and
	// after the wrapper exits. Files are passed only to the trusted launcher;
	// its namespace setup must consume them, never retain them in the guest.
	Prepare func(command string, args []string) (string, []string, []string, []*os.File, func(), error)
	// OOMScoreAdj raises Linux /proc/<pid>/oom_score_adj for the spawned child (0: disabled, 1..1000: positive eviction priority).
	// Degrades safely with a log line if unsupported by the host OS or kernel.
	OOMScoreAdj int

	// RPC: it speaks the plugin protocol, on stdin / stdout when the hub runs it, else on RPCSocket.
	RPCBounds rpc.Limits // optional transport budgets; zero uses DefaultRPCLimits
	RPC       bool
	RPCSocket string
	// HTTP: it serves HTTP on Socket (the hub's path for a program it runs: removed before each start and after each run).
	HTTP   bool
	Socket string
	// Attached: a plugin elsewhere (Command "") that runs on its own. One that cannot be reached is tried again every
	// RemoteRetry and stays starting for OfflineGrace before it is an error; one that answers and is refused (another
	// protocol, id or version) is an error at once and tried again with the backoff. Link says how it is connected.
	Attached bool

	// Startup: it runs from the start. OnCall / OnHTTP: a call / a relayed request starts it, and it stops after
	// Idle without either. Holds (Hold) keep it running too.
	Startup, OnCall, OnHTTP bool
	Idle                    time.Duration
	CallTimeout             time.Duration

	// Init is what initialize sends, asked at each start (the configuration and secrets of the moment).
	Init func(ctx context.Context) (extension.InitializeParams, error)
	// Version, for an attached plugin that speaks the protocol, is the version it must be: before Init is asked it must
	// answer manifest as ID at Version, or it is refused and gets nothing Init makes (a token, the settings, secrets).
	Version string
	// Release is called after each run that never became ready (a start that failed or was refused, or stopped first),
	// and after every run of an attached plugin, whose program goes on elsewhere once its run ends: what Init or StartEnv
	// handed out for it must not outlive it.
	Release func()
	// Check runs before each start (a built-in program must be the hub's build); its error is the status's.
	Check func(ctx context.Context) error
	// Accept holds what the program said to what the hub expects; an error stops it.
	Accept func(extension.InitializeResult) error
	// Handle answers the program's calls; OnEvent takes its events.
	Handle  rpc.Handler
	OnEvent rpc.EventHandler
	// OnUp is called each time it becomes ready.
	OnUp func()
	// OnPaused is called once each time auto-restart pauses (the crash or suspected-OOM breaker), with the health that
	// paused it; only a manual restart starts it again, and a later pause calls this again. It runs on the
	// supervising goroutine: return quickly.
	OnPaused func(RestartHealth)

	Logf          func(string, ...any)
	PrivateOutput bool
	// Observe, when set, is told what the host sees of the plugin (docs/extensions/extensions.md "Runtime status"): every call, every
	// run, every line of its log and of the host's own about it.
	Observe Observer
}

// Observer takes what the host sees of one plugin. Its methods are called from the host's goroutines and must not
// block.
type Observer interface {
	// Call is one call: how long it took, and "" when it was answered, else the error code (the plugin's own code,
	// CodeTimeout, CodeNotRunning, CodeCanceled when the caller gave up, CodeError for one without a code).
	Call(method string, took time.Duration, code string)
	// Run is a run starting (RunStart), ending because nothing needed it (RunStop), or ending in error (RunExit,
	// detail is why; it is started again after a backoff).
	Run(event, detail string)
	// Log is a line of the program's own log (LogProgram: its stderr, or its stdout without the protocol) or of the
	// host's about it (LogHub).
	Log(source, line string)
}

// What an Observer is told.
const (
	RunStart = "start"
	RunStop  = "stop"
	RunExit  = "exit"

	LogProgram = "program"
	LogHub     = "hub"

	CodeNotRunning = "not_running"
	CodeCanceled   = "canceled"
	CodeError      = "error"
)

func (s *Spec) idle() time.Duration {
	if s.Idle > 0 {
		return s.Idle
	}
	return DefaultIdle
}

func (s *Spec) callTimeout() time.Duration {
	if s.CallTimeout > 0 {
		return s.CallTimeout
	}
	return DefaultCall
}

// callTimeoutKey carries a per-call timeout override through the context to Proc.call. It lets a method whose
// contract allows longer than the protocol default (the extension mcp_tools read call, two minutes) raise the cap
// for that one call without changing Spec.CallTimeout for every other call to the same program.
type callTimeoutKey struct{}

// WithCallTimeout returns ctx carrying d as the per-call Proc.Call timeout. A non-positive d leaves ctx unchanged.
func WithCallTimeout(ctx context.Context, d time.Duration) context.Context {
	if d <= 0 {
		return ctx
	}
	return context.WithValue(ctx, callTimeoutKey{}, d)
}

func callTimeoutFromContext(ctx context.Context) (time.Duration, bool) {
	d, ok := ctx.Value(callTimeoutKey{}).(time.Duration)
	return d, ok && d > 0
}

func (s *Spec) attached() bool { return s.Attached && s.Command == "" }

// Link is how an attached plugin is connected.
type Link struct {
	Online bool
	// Since is when it came online, went offline, or was needed while it was stopped.
	Since time.Time
	// Why it is offline, also while it is still starting; "" online.
	Why string
	// Said is the version it gave when it last answered initialize as this plugin (its protocol and id), whether or not
	// the hub took it; "" once a try fails before that.
	Said string
}

// refused is an initialize answer the hub does not take: the program is there, so trying again soon changes nothing.
type refused struct{ error }

func (r refused) Unwrap() error { return r.error }

// session is one run's protocol connection.
type session struct {
	drainSeq uint64 // orders lifecycle calls under Proc.mu
	drained  bool   // guarded by Proc.mu, valid only for this run
	lifetime context.Context
	run      string // host-minted identity of callbacks from this exact process attempt
	peer     *rpc.Peer
	result   extension.InitializeResult
}

// RestartHealth summarizes recent crash / SIGKILL / suspected OOM supervision state for a managed process.
type RestartHealth struct {
	paused         bool
	killedBySignal string
	suspectedOOM   bool
	oomKills       int
	recentCrashes  int
	nextRetryAt    time.Time
	lastExitAt     time.Time
}

func (h RestartHealth) Paused() bool           { return h.paused }
func (h RestartHealth) KilledBySignal() string { return h.killedBySignal }
func (h RestartHealth) SuspectedOOM() bool     { return h.suspectedOOM }
func (h RestartHealth) OOMKills() int          { return h.oomKills }
func (h RestartHealth) RecentCrashes() int     { return h.recentCrashes }
func (h RestartHealth) NextRetryAt() time.Time { return h.nextRetryAt }
func (h RestartHealth) LastExitAt() time.Time  { return h.lastExitAt }

// Proc is one plugin as the hub runs it.
type Proc struct {
	spec    Spec
	cancel  context.CancelFunc
	done    chan struct{}
	kick    chan struct{}
	resetCh chan struct{}
	client  *http.Client // to its HTTP socket

	mu         sync.Mutex
	generation uint64 // manager-owned binding to this process run
	state      string
	err        string
	sess       *session
	ready      bool          // initialized (RPC) or answering /health (HTTP only)
	change     chan struct{} // closed and replaced whenever state, sess or ready change
	holds      int
	openHTTP   int
	calls      int // in flight
	// busy is the session count the current run last reported through host.busy (extension.EventBusy); it holds
	// until busyUntil (BusyExpiry after that report) and is cleared when the run ends.
	busy       int64
	busyUntil  time.Time
	lastUse    time.Time
	strikes    liveness.StrikeCounter
	kill       func() // ends the current run (a restart); nil between runs
	restarting bool   // set by Restart() so an active run restarts cleanly without counting as a crash
	health     RestartHealth
	// An attached plugin's Link; linkKind is what failed last (failureKind; a refusal's whole text), so one that stays
	// away is not logged each try.
	linkSince time.Time
	linkWhy   string
	linkKind  string
	said      string
}

// DefaultRPCLimits returns observe-first RPC budgets for non-source extensions (Deno sets its own RPCBounds).
func DefaultRPCLimits(id string, logf func(string, ...any)) rpc.Limits {
	return rpc.Limits{FrameBytes: 32 << 20, ConcurrentRequests: 32, PendingCalls: 64, ControlReserve: 8,
		Mode: rpc.LimitsModeFromEnv(), ControlMethods: []string{extension.MPing, extension.MDrain, extension.MInitialize, extension.MManifest},
		OnLimit: rpc.LogLimit("ext:"+id, logf)}
}

// Start runs spec until Stop or ctx ends. Nothing starts before something needs it, unless spec.Startup.
func Start(ctx context.Context, spec Spec) *Proc {
	if spec.Logf == nil {
		spec.Logf = func(string, ...any) {}
	}
	if spec.Name == "" {
		spec.Name = spec.ID
	}
	ctx, cancel := context.WithCancel(ctx)
	p := &Proc{spec: spec, cancel: cancel, done: make(chan struct{}), kick: make(chan struct{}, 1), resetCh: make(chan struct{}, 1), state: StateStopped,
		change: make(chan struct{}), linkSince: time.Now()}
	if spec.Startup {
		p.state = StateStarting // it starts right away
	}
	if spec.HTTP {
		dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", spec.Socket)
		}
		p.client = &http.Client{Transport: &http.Transport{DialContext: dial}, Timeout: 5 * time.Second}
	}
	go func() {
		defer close(p.done)
		p.loop(ctx)
	}()
	return p
}

// Stop stops the plugin and waits for its program to end. Its idle HTTP connections close too: a plugin served from
// elsewhere outlives the Proc, and its keep-alive connections would stay open for good.
func (p *Proc) Stop() {
	p.cancel()
	<-p.done
	if p.client != nil {
		p.client.CloseIdleConnections()
	}
}

type invocationRunKey struct{}

// InvocationRun identifies the trusted transport's exact process attempt, also
// during initialization. It is not a guest field or an authorization credential.
func InvocationRun(ctx context.Context) string {
	run, _ := ctx.Value(invocationRunKey{}).(string)
	return run
}

// OwnsInvocation reports whether this callback came from the initialized
// process currently serving requests. A restart creates a new run identity.
func (p *Proc) OwnsInvocation(ctx context.Context) bool {
	run := InvocationRun(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	return run != "" && ctx.Err() == nil && p.ready && p.sess != nil && p.sess.run == run
}

// BindRun cancels host work when this exact initialized process exits,
// including a restart of the same installation.
func (p *Proc) BindRun(ctx context.Context) (context.Context, context.CancelFunc, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.ready || p.sess == nil || p.sess.lifetime.Err() != nil {
		return nil, nil, false
	}
	work, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(p.sess.lifetime, cancel)
	return work, func() { stop(); cancel() }, true
}

// Generation identifies the active initialized process run, never a source claim.
func (p *Proc) Generation() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sess == nil || !p.ready {
		return 0
	}
	return p.generation
}

// Spec is what the plugin runs as.
func (p *Proc) Spec() Spec { return p.spec }

// Status is its state and, in error, why.
func (p *Proc) Status() (state, err string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state, p.err
}

// RestartHealth reports recent crash / SIGKILL / suspected OOM supervision state.
func (p *Proc) RestartHealth() RestartHealth {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.health
}

// Restart resets any crash/OOM backoff or circuit-breaker pause and starts a fresh run immediately when wanted.
func (p *Proc) Restart() {
	p.mu.Lock()
	kill := p.kill
	if kill != nil {
		p.restarting = true
	} else {
		select {
		case p.resetCh <- struct{}{}:
		default:
		}
	}
	p.health.paused = false
	p.health.nextRetryAt = time.Time{}
	p.mu.Unlock()
	if kill != nil {
		kill()
	}
	p.poke()
}

func (p *Proc) takeRestarting() bool {
	p.mu.Lock()
	r := p.restarting
	p.restarting = false
	p.mu.Unlock()
	return r
}

func (p *Proc) setHealth(h RestartHealth) {
	p.mu.Lock()
	p.health = h
	p.mu.Unlock()
}

// Link is how an attached plugin is connected.
func (p *Proc) Link() Link {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Link{Online: p.ready, Since: p.linkSince, Why: p.linkWhy, Said: p.said}
}

// Result is what the program said at initialize this run (false while not initialized).
func (p *Proc) Result() (extension.InitializeResult, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sess == nil {
		return extension.InitializeResult{}, false
	}
	return p.sess.result, true
}

func (p *Proc) setLocked(state, err string) {
	p.state, p.err = state, err
	close(p.change)
	p.change = make(chan struct{})
}

func (p *Proc) set(state, err string) {
	p.mu.Lock()
	p.setLocked(state, err)
	p.mu.Unlock()
}

func (p *Proc) poke() {
	select {
	case p.kick <- struct{}{}:
	default:
	}
}

func (p *Proc) touch() {
	p.mu.Lock()
	p.lastUse = time.Now()
	p.mu.Unlock()
	p.poke()
}

// wantedLocked says whether something needs it running now.
func (p *Proc) wantedLocked() bool {
	lazy := (p.spec.OnCall || p.spec.OnHTTP) && !p.lastUse.IsZero() && time.Since(p.lastUse) < p.spec.idle()
	return p.spec.Startup || p.holds > 0 || p.openHTTP > 0 || lazy || p.busyLocked() > 0
}

// Idle says whether nothing is using it now: no call in flight, no HTTP request or WebSocket open, and no sessions it
// reported through host.busy (a connector's hold does not count: it holds the plugin for as long as it is on).
func (p *Proc) Idle() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls == 0 && p.openHTTP == 0 && p.busyLocked() == 0
}

// Busy is how many sessions the current run says it serves (host.busy): 0 when it reported none, never reported, its
// last report is BusyExpiry old, or no run is going.
func (p *Proc) Busy() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.busyLocked()
}

func (p *Proc) busyLocked() int64 {
	if p.busy <= 0 || !time.Now().Before(p.busyUntil) {
		return 0
	}
	return p.busy
}

// busyParams is host.busy's params (extension.EventBusy): how many sessions the program serves now (0: none).
type busyParams struct {
	Sessions *int64 `json:"sessions"`
}

// reportBusy takes a host.busy from the run of runCtx: the latest count replaces the one before. A report from a run
// that already ended is dropped (the end cleared the count), and one without a count of zero or more is logged and
// dropped, keeping the count before it.
func (p *Proc) reportBusy(runCtx context.Context, params json.RawMessage) {
	var b busyParams
	if err := json.Unmarshal(params, &b); err != nil || b.Sessions == nil || *b.Sessions < 0 {
		p.note("%s ignored: sessions must be a whole number of zero or more", extension.EventBusy)
		return
	}
	p.mu.Lock()
	if runCtx.Err() != nil {
		p.mu.Unlock()
		return
	}
	p.busy, p.busyUntil = *b.Sessions, time.Now().Add(BusyExpiry)
	p.mu.Unlock()
	p.poke() // none left: a lazily started one may stop
}

// Hold keeps it running until release is called (a switched-on connector holds its plugin).
func (p *Proc) Hold() (release func()) {
	p.mu.Lock()
	p.holds++
	p.mu.Unlock()
	p.poke()
	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			p.holds--
			p.mu.Unlock()
			p.poke()
		})
	}
}

// Wait waits until it is ready or stops trying: nil once ready; ctx's error, ErrNotRunning once the Proc has stopped,
// or the run's error after it failed and nothing will start it again before a backoff.
func (p *Proc) Wait(ctx context.Context) error {
	for {
		p.mu.Lock()
		ready, state, why, ch := p.ready, p.state, p.err, p.change
		p.mu.Unlock()
		switch {
		case ready:
			return nil
		case state == StateError:
			return i18n.ErrEnglish("extension-status.host_failure", i18n.Args{"name": p.spec.Name, "err": why})
		}
		select {
		case <-p.done:
			return p.notRunningErr()
		default:
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.done:
			return p.notRunningErr()
		case <-ch:
		}
	}
}

func (p *Proc) notRunningErr() error {
	return &callFailure{
		message: i18n.ErrEnglish("extension-status.host_failure", i18n.Args{"name": p.spec.Name, "err": ErrNotRunning}),
		cause:   ErrNotRunning,
	}
}

// Changes is closed at the next change of state (a connector refreshes when its plugin comes up).
func (p *Proc) Changes() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.change
}

// Ready says whether it is ready now.
func (p *Proc) Ready() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ready
}

// Call runs a method on the program: when it is not running, a plugin started by calls is started and waited for;
// any other is ErrNotRunning. A call that times out is answered with the timeout code, and the program is
// restarted after StrikesToKill of them in a row.
func (p *Proc) Call(ctx context.Context, method string, params, out any) error {
	if p.spec.Observe == nil {
		return p.call(ctx, method, params, out)
	}
	start := time.Now()
	err := p.call(ctx, method, params, out)
	p.spec.Observe.Call(method, time.Since(start), callCode(ctx, err))
	return err
}

// callCode is how an Observer is told a call ended.
func callCode(ctx context.Context, err error) string {
	var re *rpc.Error
	switch {
	case err == nil:
		return ""
	case errors.As(err, &re) && re.Code != "":
		return re.Code
	case errors.Is(err, ErrNotRunning):
		return CodeNotRunning
	case ctx.Err() != nil:
		return CodeCanceled
	}
	return CodeError
}

// Drain probes an existing session without activating lazy programs or affecting timeout strikes.
func (p *Proc) Drain(ctx context.Context, params extension.DrainParams) (res extension.DrainResult, supported bool, err error) {
	p.mu.Lock()
	s := p.sess
	if !p.ready || s == nil || s.lifetime.Err() != nil {
		p.mu.Unlock()
		return res, false, nil
	}
	if params.Action == extension.DrainActionDrain && params.Reason == "manager_shutdown" && s.drained {
		p.mu.Unlock()
		return extension.DrainResult{Drained: true, SafeToCutover: true}, true, nil
	}
	s.drainSeq++
	seq := s.drainSeq
	if params.Action == extension.DrainActionResume {
		s.drained = false
	}
	p.mu.Unlock()
	err = s.peer.Call(ctx, extension.MDrain, params, &res)
	var remote *rpc.Error
	if errors.As(err, &remote) && (remote.Code == extension.CodeUnknownMethod || remote.Code == extension.CodeUnsupported) {
		return extension.DrainResult{}, false, nil
	}
	if err == nil && params.Action != extension.DrainActionResume {
		p.mu.Lock()
		if p.sess == s && s.drainSeq == seq {
			s.drained = res.Drained && res.SafeToCutover && !res.Committing
		}
		p.mu.Unlock()
	}
	return res, true, err
}

func (p *Proc) call(ctx context.Context, method string, params, out any) error {
	if !p.spec.RPC {
		return i18n.ErrEnglish("extension-status.no_protocol", i18n.Args{"name": p.spec.Name})
	}
	p.mu.Lock()
	s := p.sess
	lazy := p.spec.OnCall
	starting := p.state == StateStarting
	p.calls++
	p.mu.Unlock()
	defer func() { p.mu.Lock(); p.calls--; p.mu.Unlock() }()
	if lazy {
		// The call keeps it running while it waits and runs (a slow start must not look idle).
		release := p.Hold()
		defer func() { p.touch(); release() }()
		p.touch()
	}
	if s == nil {
		if !lazy && !starting {
			return p.notRunningErr()
		}
		wctx, cancel := context.WithTimeout(ctx, ReadyWithin)
		err := p.Wait(wctx)
		cancel()
		if err != nil {
			return err
		}
		p.mu.Lock()
		s = p.sess
		p.mu.Unlock()
		if s == nil {
			return p.notRunningErr()
		}
	}
	timeout := p.spec.callTimeout()
	if d, ok := callTimeoutFromContext(ctx); ok {
		timeout = d // a per-call override (e.g. the two-minute mcp_tools read bound) wins over the spec/default cap
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := s.peer.Call(cctx, method, params, out)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		p.strike(method + " timed out")
		return newCallTimeout(p.spec.Name, method, timeout)
	}
	if err == nil {
		p.mu.Lock()
		p.strikes.Reset()
		p.mu.Unlock()
	}
	return err
}

// Notify sends the program an event.
func (p *Proc) Notify(event string, params any) error {
	p.mu.Lock()
	s := p.sess
	p.mu.Unlock()
	if s == nil {
		return ErrNotRunning
	}
	return s.peer.Notify(event, params)
}

// strike counts a timeout or a missed ping; enough in a row restart the program.
func (p *Proc) strike(why string) {
	p.mu.Lock()
	kill := p.kill
	if kill == nil || p.sess == nil {
		p.mu.Unlock()
		return
	}
	n, tripped := p.strikes.RecordFailure(StrikesToKill)
	if tripped {
		p.strikes.Reset()
	}
	p.mu.Unlock()
	if tripped {
		p.note("%s, %d times in a row: restarting it", why, n)
		kill()
	}
}

// BeginHTTP is a request about to be relayed to the plugin's HTTP side: a plugin started by requests is started and
// waited for. end is called when the request is over (a WebSocket's end included).
func (p *Proc) BeginHTTP(ctx context.Context) (end func(), err error) {
	select {
	case <-p.done:
		return nil, p.notRunningErr()
	default:
	}
	p.mu.Lock()
	p.openHTTP++
	p.lastUse = time.Now()
	ready := p.ready
	p.mu.Unlock()
	p.poke()
	var once sync.Once
	end = func() {
		once.Do(func() {
			p.mu.Lock()
			p.openHTTP--
			p.lastUse = time.Now()
			p.mu.Unlock()
			p.poke()
		})
	}
	if !ready && p.spec.OnHTTP {
		wctx, cancel := context.WithTimeout(ctx, ReadyWithin)
		defer cancel()
		if err := p.Wait(wctx); err != nil {
			end()
			return nil, err
		}
	} else {
		select {
		case <-p.done:
			end()
			return nil, p.notRunningErr()
		default:
		}
	}
	return end, nil
}

// healthBodyMost is how much of a /health answer Healthy reads. The verdict is the status code alone; the body is read
// only so the connection can be reused, and one that goes on longer (or forever) costs a new connection on the next
// check instead of being read for the whole HealthTimeout.
const healthBodyMost = 4 << 10

// Healthy says whether its HTTP side answers GET /health with 200.
func (p *Proc) Healthy(ctx context.Context) bool {
	if p.client == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, HealthTimeout)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://plugin/health", nil)
	res, err := p.client.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, healthBodyMost))
	res.Body.Close()
	return res.StatusCode == http.StatusOK
}

// Client is an HTTP client to its socket.
func (p *Proc) Client() *http.Client { return p.client }

func restartConfig() liveness.RestartConfig {
	return liveness.DefaultRestartConfig().
		WithBackoff(RestartFirst, RestartLast, RanAWhile).
		WithOOMBackoff(OOMRestartFirst, OOMRestartLast).
		WithCrashWindow(CrashWindow).
		WithBreakers(OOMBreakerThreshold, CrashBreakerThreshold)
}

// loop starts the program whenever something needs it, until ctx ends.
func (p *Proc) loop(ctx context.Context) {
	attachedWait := RestartFirst
	var tracker liveness.RestartTracker
	resetBackoff := func() {
		attachedWait = RestartFirst
		tracker.Reset()
		p.setHealth(RestartHealth{})
		select {
		case <-p.resetCh:
		default:
		}
	}
	for {
		if !p.waitWanted(ctx) {
			p.set(StateStopped, "")
			return
		}
		start := time.Now()
		wasUp, err := p.runOnce(ctx, resetBackoff)
		if (!wasUp || p.spec.attached()) && p.spec.Release != nil {
			p.spec.Release()
		}
		if ctx.Err() != nil {
			p.set(StateStopped, "")
			return
		}
		if p.takeRestarting() {
			resetBackoff()
			continue
		}
		if err == nil { // nothing needed it any more
			p.run(RunStop, "")
			p.set(StateStopped, "")
			attachedWait = RestartFirst
			tracker.ResetWait()
			p.mu.Lock()
			p.health.nextRetryAt = time.Time{}
			p.mu.Unlock()
			continue
		}
		var again time.Duration
		paused := false
		var pausedHealth RestartHealth // what paused it, as OnPaused hears it
		if p.spec.attached() {
			if time.Since(start) >= RanAWhile {
				attachedWait = RestartFirst
			}
			again = attachedWait
			if errors.As(err, new(refused)) {
				attachedWait = min(attachedWait*2, RestartLast)
			} else {
				again, attachedWait = RemoteRetry, RestartFirst
			}
			p.offline(err, wasUp, again)
		} else {
			now := time.Now()
			var ce *childExitError
			isChildExit := errors.As(err, &ce)
			suspectedOOM := isChildExit && ce.SuspectedOOM
			sig := ""
			if isChildExit {
				sig = ce.Signal
			}
			dec := tracker.RecordExit(now, time.Since(start), suspectedOOM, sig, restartConfig())
			health := RestartHealth{
				paused:         dec.Paused(),
				killedBySignal: dec.Signal(),
				suspectedOOM:   dec.SuspectedOOM(),
				oomKills:       dec.OOMKills(),
				recentCrashes:  dec.RecentCrashes(),
				nextRetryAt:    dec.NextRetryAt(),
				lastExitAt:     dec.LastExitAt(),
			}
			p.setHealth(health)
			if dec.Paused() {
				paused = true
				pausedHealth = health
				if dec.SuspectedOOM() {
					pauseErr := i18n.ErrEnglish("extension-status.oom_paused", i18n.Args{
						"count":  dec.OOMKills(),
						"signal": dec.Signal(),
						"window": CrashWindow.String(),
					})
					p.set(StateError, pauseErr.Error())
					p.run(RunExit, fmt.Sprintf("killed_by_signal=%s suspected_oom=true: %s", dec.Signal(), pauseErr.Error()))
					p.note("killed_by_signal=%s suspected_oom=true (%d/%d in %s): auto-restart paused; manual restart required", dec.Signal(), dec.OOMKills(), OOMBreakerThreshold, CrashWindow)
				} else {
					pauseErr := i18n.ErrEnglish("extension-status.crash_paused", i18n.Args{
						"count":  dec.RecentCrashes(),
						"window": CrashWindow.String(),
					})
					p.set(StateError, pauseErr.Error())
					p.run(RunExit, pauseErr.Error())
					p.note("%v (auto-restart paused after %d crashes in %s; manual restart required)", err, dec.RecentCrashes(), CrashWindow)
				}
			} else {
				again = dec.Again()
				p.set(StateError, err.Error())
				if dec.SuspectedOOM() {
					p.run(RunExit, fmt.Sprintf("killed_by_signal=%s suspected_oom=true: %v", dec.Signal(), err))
					p.note("killed_by_signal=%s suspected_oom=true: %v (again in %s; %d/%d in %s)", dec.Signal(), err, again, dec.OOMKills(), OOMBreakerThreshold, CrashWindow)
				} else {
					p.run(RunExit, err.Error())
					if dec.Signal() != "" {
						p.note("killed_by_signal=%s: %v (again in %s)", dec.Signal(), err, again)
					} else {
						p.note("%v (again in %s)", err, again)
					}
				}
			}
		}
		if paused {
			if p.spec.OnPaused != nil {
				p.spec.OnPaused(pausedHealth)
			}
			select {
			case <-ctx.Done():
				p.set(StateStopped, "")
				return
			case <-p.resetCh:
				p.takeRestarting()
				resetBackoff()
				continue
			}
		}
		timer := time.NewTimer(again)
		select {
		case <-ctx.Done():
			timer.Stop()
			p.set(StateStopped, "")
			return
		case <-p.resetCh:
			timer.Stop()
			p.takeRestarting()
			resetBackoff()
			continue
		case <-timer.C:
		}
		if p.spec.attached() {
			// Nothing needs it any more: stopped, not offline, so when it is needed again it gets its grace anew
			// (runOnce) and a call waits for it instead of failing on the error it was left in.
			p.mu.Lock()
			if !p.wantedLocked() {
				p.setLocked(StateStopped, "")
			}
			p.mu.Unlock()
		}
	}
}

// offline is an attached plugin's failed try or lost connection (wasUp). It stays starting for OfflineGrace after it
// went offline, then it is an error; one that answered and was refused is an error at once. A try that changes nothing
// changes nothing: no state flip, no log line, no exit told to the Observer.
func (p *Proc) offline(err error, wasUp bool, again time.Duration) {
	why, kind, refusal := err.Error(), failureKind(err), errors.As(err, new(refused))
	if refusal { // its details are the answer (another version is other news); the backoff bounds the lines
		kind = why
	}
	p.mu.Lock()
	now := time.Now()
	if wasUp {
		p.linkSince = now
	}
	if !refusal {
		p.said = ""
	}
	news := wasUp || kind != p.linkKind
	if news {
		p.linkKind, p.linkWhy = kind, why
	}
	state, msg := StateStarting, ""
	if refusal || now.Sub(p.linkSince) >= OfflineGrace {
		state, msg = StateError, p.linkWhy
	}
	if p.state != state || p.err != msg {
		p.setLocked(state, msg)
	}
	p.mu.Unlock()
	if news {
		p.run(RunExit, why)
		p.note("%v (again in %s)", err, again)
	}
}

// failureKind is what failed without its details (a message's key): tries that fail alike, a closed connection and
// then a broken pipe, are the same news.
func failureKind(err error) string {
	var m *i18n.Message
	if errors.As(err, &m) {
		return m.Key
	}
	return err.Error()
}

// waitWanted waits until something needs it; false when ctx ended first.
func (p *Proc) waitWanted(ctx context.Context) bool {
	for {
		p.mu.Lock()
		wanted := p.wantedLocked()
		p.mu.Unlock()
		if wanted {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-p.kick:
		}
	}
}

// child is a run's program, or a remote plugin's connection.
// sentStdin is an RPC program's stdin that remembers whether the hub wrote anything on it. A program built on the Go
// SDK takes a stdin closed with nothing sent on it for a hub that speaks no protocol to it (rpc: none) and serves on
// until SIGTERM (sdk/go/ext Main), so end signals one stopped before initialize at once instead of after StopGrace.
type sentStdin struct {
	*os.File
	wrote atomic.Bool
}

func (s *sentStdin) Write(b []byte) (int, error) {
	if len(b) > 0 {
		s.wrote.Store(true)
	}
	return s.File.Write(b)
}

// nothingSent reports whether ch's stdin, an RPC program's, was closed with nothing ever written on it.
func nothingSent(ch *child) bool {
	s, ok := ch.stdin.(*sentStdin)
	return ok && !s.wrote.Load()
}

type child struct {
	cmd    *exec.Cmd
	stdin  io.Closer
	stdout io.Closer
	served chan struct{}
	conn   net.Conn
	// exited is closed once the program has ended, with why in waitErr (never, for a plugin elsewhere). Closed, not
	// sent on: the run and then end both wait for it, and a value taken by the first left end waiting forever (#2277).
	exited  chan struct{}
	waitErr error
}

// runOnce runs the plugin once: nil when it was stopped because nothing needed it, the reason otherwise.
// wasUp reports whether the run became ready before teardown cleared readiness.
func (p *Proc) runOnce(ctx context.Context, onReset func()) (wasUp bool, _ error) {
	// An attached plugin keeps the state its last try left (offline): each try is not a start of its own.
	switch st, _ := p.Status(); {
	case !p.spec.attached():
		p.set(StateStarting, "")
	case st == StateStopped: // needed again: its grace counts from now
		p.mu.Lock()
		p.linkSince, p.linkWhy, p.linkKind = time.Now(), "", ""
		p.setLocked(StateStarting, "")
		p.mu.Unlock()
	}
	runCtx, stopRun := context.WithCancel(context.WithValue(ctx, invocationRunKey{}, rand.Text()))
	killed := make(chan struct{})
	var killOnce sync.Once
	var ch *child
	var s *session
	p.mu.Lock()
	p.kill = func() {
		killOnce.Do(func() {
			stopRun()
			close(killed)
		})
	}
	p.restarting = false
	hadReset := false
	select {
	case <-p.resetCh:
		hadReset = true
	default:
	}
	p.mu.Unlock()
	if hadReset && onReset != nil {
		onReset()
	}
	defer func() {
		// Fence host callbacks and clear readiness/session before waiting for
		// child/peer cleanup so callers during slow teardown cannot observe a
		// dying run as ready or dial its closing peer.
		stopRun()
		p.mu.Lock()
		wasUp = wasUp || p.ready
		changed := p.sess != nil || p.ready
		p.sess, p.ready, p.kill = nil, false, nil
		p.strikes.Reset()
		p.busy, p.busyUntil = 0, time.Time{} // what this run served ended with it
		if changed {
			close(p.change)
			p.change = make(chan struct{})
		}
		p.mu.Unlock()
		if ch != nil {
			var peer *rpc.Peer
			if s != nil {
				peer = s.peer
			}
			p.end(ch, peer)
		}
	}()
	if p.spec.Check != nil {
		if err := p.spec.Check(runCtx); err != nil {
			return false, err
		}
	}
	var out io.Reader
	var err error
	ch, out, err = p.spawn(runCtx)
	if err != nil {
		return false, err
	}
	if !p.spec.attached() { // an attached one's run starts when it comes online (up)
		p.run(RunStart, "")
	}
	if p.spec.RPC {
		peer := rpc.New("h", writerOf(ch))
		peer.Cancels = cancelableMethods(false)
		if p.spec.RPCBounds.IsZero() {
			peer.Limits = DefaultRPCLimits(p.spec.ID, p.spec.Logf)
		} else {
			peer.Limits = p.spec.RPCBounds
		}
		if p.spec.Handle != nil {
			peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				call, cancel := context.WithCancel(context.WithValue(ctx, invocationRunKey{}, InvocationRun(runCtx)))
				stop := context.AfterFunc(runCtx, cancel)
				defer stop()
				defer cancel()
				if err := runCtx.Err(); err != nil {
					return nil, err
				}
				return p.spec.Handle(call, method, params)
			}
		}
		peer.OnEvent = func(event string, params json.RawMessage) {
			if event == extension.EventBusy { // the host's own: the hub's side never sees it
				p.reportBusy(runCtx, params)
				return
			}
			if p.spec.OnEvent != nil {
				p.spec.OnEvent(event, params)
			}
		}
		if stdout := ch.stdout; stdout != nil {
			served := make(chan struct{})
			ch.served = served
			go func() {
				defer func() {
					_ = stdout.Close()
					close(served)
				}()
				_ = peer.Serve(context.Background(), out)
			}()
		} else {
			go func() { _ = peer.Serve(context.Background(), out) }()
		}
		s = &session{peer: peer, run: InvocationRun(runCtx), lifetime: runCtx}
		if err := p.initialize(runCtx, s); err != nil {
			wasCanceled := runCtx.Err() != nil
			stopRun()
			if ch.cmd != nil && !wasCanceled && !errors.As(err, new(refused)) {
				if exitErr := p.waitChildExitBriefly(ctx, ch); exitErr != nil {
					var ce *childExitError
					if errors.As(exitErr, &ce) {
						err = exitErr
					}
				}
			}
			return false, err
		}
	}
	p.mu.Lock()
	if runCtx.Err() != nil {
		p.mu.Unlock()
		return false, runCtx.Err()
	}
	p.generation++
	p.sess = s
	p.strikes.Reset()
	p.mu.Unlock()
	if p.spec.RPC {
		p.up()
	}

	// A program the hub started that speaks only HTTP is ready once /health answers; one that never does within
	// ReadyWithin is an error, so it is restarted with a backoff instead of staying starting for good.
	var readyBy time.Time
	if p.spec.Command != "" && p.spec.HTTP && !p.spec.RPC {
		readyBy = time.Now().Add(ReadyWithin)
	}
	health := time.NewTicker(HealthFirst)
	defer health.Stop()
	ping := time.NewTicker(PingEvery)
	defer ping.Stop()
	var peerDone <-chan struct{}
	if s != nil {
		peerDone = s.peer.Done()
	}
	var misses, healthMisses liveness.StrikeCounter
	for {
		select {
		case <-ctx.Done():
			return false, nil
		case <-ch.exited:
			return false, classifyChildExit(ch.waitErr)
		case <-peerDone:
			if ch.cmd != nil {
				if exitErr := p.waitChildExitBriefly(ctx, ch); exitErr != nil {
					return false, exitErr
				}
				if ctx.Err() != nil {
					return false, nil
				}
			}
			return false, i18n.ErrEnglish("extension-status.connection_closed", i18n.Args{"err": s.peer.Err()})
		case <-killed:
			return false, i18n.ErrEnglish("extension-status.not_answering")
		case <-p.kick:
			p.mu.Lock()
			wanted := p.wantedLocked()
			if !wanted {
				ready := p.ready
				if p.sess != nil || p.ready {
					p.sess, p.ready, p.kill = nil, false, nil
					p.strikes.Reset()
					p.busy, p.busyUntil = 0, time.Time{}
					close(p.change)
					p.change = make(chan struct{})
				}
				p.mu.Unlock()
				return ready, nil
			}
			p.mu.Unlock()
		case <-health.C:
			p.mu.Lock()
			wanted := p.wantedLocked()
			if !wanted {
				ready := p.ready
				if p.sess != nil || p.ready {
					p.sess, p.ready, p.kill = nil, false, nil
					p.strikes.Reset()
					p.busy, p.busyUntil = 0, time.Time{}
					close(p.change)
					p.change = make(chan struct{})
				}
				p.mu.Unlock()
				return ready, nil
			}
			p.mu.Unlock()
			if !p.spec.HTTP {
				continue
			}
			if !p.checkHealth(runCtx, health) {
				healthMisses.Reset()
			} else if n, tripped := healthMisses.RecordFailure(StrikesToKill); tripped && p.spec.Command != "" && !p.spec.RPC {
				// A hung HTTP-only program the hub runs: end the run so it is restarted. One elsewhere has
				// nothing to restart, and a protocol one is covered by its pings.
				return false, i18n.ErrEnglish("extension-status.missed_health", i18n.Args{"count": n})
			}
			if !readyBy.IsZero() && time.Now().After(readyBy) {
				if st, _ := p.Status(); st == StateStarting {
					return false, i18n.ErrEnglish("extension-status.health_timeout", i18n.Args{"duration": ReadyWithin.String()})
				}
				readyBy = time.Time{} // it came up; later failures are the health check's
			}
		case <-ping.C:
			if s == nil {
				continue
			}
			pctx, cancel := context.WithTimeout(runCtx, PingTimeout)
			err := s.peer.Call(pctx, extension.MPing, struct{}{}, nil)
			cancel()
			if err != nil {
				if n, tripped := misses.RecordFailure(StrikesToKill); tripped {
					return false, i18n.ErrEnglish("extension-status.missed_ping", i18n.Args{"count": n})
				}
			} else {
				misses.Reset()
			}
		}
	}
}

// waitChildExitBriefly waits a short moment after RPC pipe EOF so an external SIGKILL / OOM
// termination is observed via cmd.Wait() instead of being masked as a generic connection EOF.
func (p *Proc) waitChildExitBriefly(ctx context.Context, ch *child) error {
	if ch == nil || ch.cmd == nil {
		return nil
	}
	timer := time.NewTimer(PeerExitWait)
	defer timer.Stop()
	select {
	case <-ch.exited:
		return classifyChildExit(ch.waitErr)
	case <-ctx.Done():
		return nil
	case <-timer.C:
		return nil
	}
}

// up marks the plugin ready.
func (p *Proc) up() {
	p.mu.Lock()
	p.ready = true
	p.health.nextRetryAt = time.Time{}
	p.setLocked(StateRunning, "")
	attached, away, was := p.spec.attached(), time.Since(p.linkSince), p.linkWhy
	if attached {
		p.linkSince, p.linkWhy, p.linkKind = time.Now(), "", ""
	}
	p.mu.Unlock()
	if attached {
		p.run(RunStart, "")
		if was != "" {
			p.note("connected after %s offline", away.Round(time.Second))
		}
	}
	if p.spec.OnUp != nil {
		go p.spec.OnUp()
	}
}

// checkHealth asks /health: an HTTP-only plugin is ready once it answers. A started one stays starting until then;
// one elsewhere is an error while it does not answer. It reports a missed check: no answer after it was up.
func (p *Proc) checkHealth(ctx context.Context, t *time.Ticker) (missed bool) {
	ok := p.Healthy(ctx)
	p.mu.Lock()
	state := p.state
	p.mu.Unlock()
	missed = !ok && (state == StateRunning || state == StateError)
	if p.spec.attached() && !p.spec.RPC { // its /health is its link
		switch {
		case ok && state != StateRunning:
			p.up()
			t.Reset(HealthEvery)
		case !ok:
			p.mu.Lock()
			p.ready = false
			p.mu.Unlock()
			p.offline(i18n.ErrEnglish("extension-status.socket_not_answering", i18n.Args{"path": p.spec.Socket}), state == StateRunning, RemoteRetry)
			t.Reset(RemoteRetry)
		}
		return missed
	}
	switch {
	case ok && !p.spec.RPC && state != StateRunning:
		p.up()
		t.Reset(HealthEvery)
	case ok && state == StateError:
		p.set(StateRunning, "")
	case !ok && state == StateRunning:
		p.mu.Lock()
		p.ready = p.spec.RPC
		p.setLocked(StateError, i18n.T(i18n.En, "extension-status.health_failed"))
		p.mu.Unlock()
		t.Reset(HealthFirst)
	case !ok && p.spec.Command == "" && state == StateStarting:
		p.set(StateError, i18n.T(i18n.En, "extension-status.socket_not_answering", i18n.Args{"path": p.spec.Socket}))
	}
	return missed
}

// initialize sends initialize and holds the answer to the spec.
func (p *Proc) initialize(ctx context.Context, s *session) error {
	if p.spec.attached() && p.spec.Version != "" {
		if err := p.sameProgram(ctx, s); err != nil {
			return err
		}
	}
	params := extension.InitializeParams{Protocol: extension.Protocol}
	if p.spec.Init != nil {
		var err error
		if params, err = p.spec.Init(ctx); err != nil {
			return err
		}
		params.Protocol = extension.Protocol
	}
	ictx, cancel := context.WithTimeout(ctx, ReadyWithin)
	defer cancel()
	var res extension.InitializeResult
	if err := s.peer.Call(ictx, extension.MInitialize, params, &res); err != nil {
		if p.spec.PrivateOutput {
			return ErrNotRunning
		}
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == extension.CodeWrongProtocol {
			return refused{i18n.Err("extension-status.wrong_protocol", i18n.Args{"err": re.Message})}
		}
		return i18n.Err("extension-status.not_ready", i18n.Args{"err": err.Error()})
	}
	said := ""
	if res.Protocol == extension.Protocol && (res.ID == params.Extension.ID || params.Extension.ID == "") {
		said = res.Version // another program's version says nothing about this one
	}
	p.mu.Lock()
	p.said = said
	p.mu.Unlock()
	if res.Protocol != extension.Protocol {
		return refused{i18n.Err("extension-status.protocol_version", i18n.Args{"current": res.Protocol, "required": extension.Protocol})}
	}
	if res.ID != params.Extension.ID && params.Extension.ID != "" {
		return refused{i18n.ErrEnglish("extension-status.wrong_id", i18n.Args{"current": res.ID, "required": params.Extension.ID})}
	}
	if res.Version != params.Extension.Version && params.Extension.Version != "" {
		return refused{i18n.ErrEnglish("extension-status.wrong_version", i18n.Args{"current": res.Version, "required": params.Extension.Version})}
	}
	if p.spec.Accept != nil {
		if err := p.spec.Accept(res); err != nil {
			return refused{err}
		}
	}
	s.result = res
	if res.UIPageCancellation == 1 {
		s.peer.Cancels = cancelableMethods(true)
	}
	return nil
}

// Keep archive reads enabled when a program also negotiates page cancellation.
// A timed-out archive mutation may already have taken effect.
func cancelableMethods(pages bool) map[string]bool {
	methods := map[string]bool{
		"connector.archive.changes": true,
		"connector.archive.history": true,
		"connector.archive.media":   true,
	}
	if pages {
		methods["ui.page.mount"] = true
		methods["ui.page.event"] = true
		methods["ui.page.resume"] = true
	}
	return methods
}

// sameProgram asks an attached plugin which program it is (manifest) before initialize hands it anything: one that
// says another id or version, or will not say, is refused.
func (p *Proc) sameProgram(ctx context.Context, s *session) error {
	mctx, cancel := context.WithTimeout(ctx, ReadyWithin)
	defer cancel()
	var m extension.Manifest
	err := s.peer.Call(mctx, extension.MManifest, struct{}{}, &m)
	said := ""
	if err == nil && m.ID == p.spec.ID {
		said = m.Version // another program's version (or the one before this, when it will not say) says nothing
	}
	p.mu.Lock()
	p.said = said
	p.mu.Unlock()
	if err != nil {
		var re *rpc.Error
		if errors.As(err, &re) { // it is there and answered
			return refused{i18n.Err("extension-status.not_ready", i18n.Args{"err": "manifest: " + re.Message})}
		}
		return i18n.Err("extension-status.not_ready", i18n.Args{"err": err.Error()})
	}
	if m.ID != p.spec.ID {
		return refused{i18n.ErrEnglish("extension-status.wrong_id", i18n.Args{"current": m.ID, "required": p.spec.ID})}
	}
	if m.Version != p.spec.Version {
		return refused{i18n.ErrEnglish("extension-status.wrong_version", i18n.Args{"current": m.Version, "required": p.spec.Version})}
	}
	return nil
}

// spawn starts the program (or connects to the plugin elsewhere): what to write to and read from.
func (p *Proc) spawn(ctx context.Context) (*child, io.Reader, error) {
	if p.spec.Command == "" {
		ch := &child{exited: make(chan struct{})}
		if !p.spec.RPC {
			return ch, nil, nil
		}
		var d net.Dialer
		dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		conn, err := d.DialContext(dctx, "unix", p.spec.RPCSocket)
		cancel()
		if err != nil {
			return nil, nil, i18n.Err("extension-status.socket_connect", i18n.Args{"path": p.spec.RPCSocket, "err": err.Error()})
		}
		ch.conn = conn
		return ch, conn, nil
	}
	if p.spec.HTTP {
		if err := os.MkdirAll(filepath.Dir(p.spec.Socket), 0o700); err != nil {
			return nil, nil, err
		}
		_ = os.Remove(p.spec.Socket) // left by a run that was killed
	}
	if _, err := os.Stat(p.spec.Command); err != nil && filepath.IsAbs(p.spec.Command) {
		return nil, nil, i18n.Err("extension-status.program_missing", i18n.Args{"name": p.spec.Name, "path": p.spec.Command})
	}
	name, args := p.spec.Command, p.spec.Args
	var wrapEnv []string
	var files []*os.File
	var dispose func()
	started := false
	defer func() {
		if !started && dispose != nil {
			dispose()
		}
	}()
	if p.spec.Prepare != nil {
		var err error
		name, args, wrapEnv, files, dispose, err = p.spec.Prepare(name, args)
		if err != nil {
			return nil, nil, i18n.Err("extension-status.sandbox_start", i18n.Args{"name": p.spec.Name, "err": err.Error()})
		}
	} else if p.spec.Wrap != nil {
		var err error
		if name, args, wrapEnv, err = p.spec.Wrap(name, args); err != nil {
			return nil, nil, i18n.Err("extension-status.sandbox_start", i18n.Args{"name": p.spec.Name, "err": err.Error()})
		}
	}
	cmd := exec.Command(name, args...)
	cmd.ExtraFiles = files
	cmd.Dir = p.spec.Dir
	cmd.Env = p.spec.launchEnv(os.Environ(), wrapEnv, sysmon.CgroupMemoryLimit)
	cmd.SysProcAttr = osproc.GroupAttr() // so stopping it takes its children too
	ch := &child{cmd: cmd, exited: make(chan struct{})}
	// The log and RPC pipes are ours, not cmd.StderrPipe/StdinPipe/StdoutPipe: Wait closes those once the program
	// exits, dropping whatever is still buffered in them (crash logs, final RPC replies/events, or initialize
	// refusals) and racing with active readers/writers. Ours stay open until read to EOF or closed by end().
	logs, logsW, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	cmd.Stderr = logsW
	var out io.Reader
	var inR, inW, outR, outW *os.File
	if p.spec.RPC {
		inR, inW, err = os.Pipe()
		if err != nil {
			logs.Close()
			logsW.Close()
			return nil, nil, err
		}
		outR, outW, err = os.Pipe()
		if err != nil {
			logs.Close()
			logsW.Close()
			inR.Close()
			inW.Close()
			return nil, nil, err
		}
		cmd.Stdin = inR
		cmd.Stdout = outW
		ch.stdin, ch.stdout, out = &sentStdin{File: inW}, outR, outR
	} else {
		cmd.Stdout = logsW
	}
	err = cmd.Start()
	logsW.Close() // the program holds its own copy now; with ours open the reader never sees EOF
	if inR != nil {
		inR.Close()
	}
	if outW != nil {
		outW.Close()
	}
	if err != nil {
		logs.Close()
		if inW != nil {
			inW.Close()
		}
		if outR != nil {
			outR.Close()
		}
		return nil, nil, i18n.Err("extension-status.program_start", i18n.Args{"name": p.spec.Name, "err": err.Error()})
	}
	started = true
	if p.spec.OOMScoreAdj > 0 && cmd.Process != nil {
		if err := applyProcessOOMScoreAdj(cmd.Process.Pid, p.spec.OOMScoreAdj); err != nil {
			p.note("oom_score_adj %d not applied (degraded): %v", p.spec.OOMScoreAdj, err)
		}
	}
	go p.logLines(logs)
	go func() {
		ch.waitErr = cmd.Wait()
		if dispose != nil {
			dispose()
		}
		close(ch.exited)
	}()
	return ch, out, nil
}

func writerOf(ch *child) io.Writer {
	if ch.conn != nil {
		return ch.conn
	}
	if w, ok := ch.stdin.(io.Writer); ok {
		return w
	}
	return io.Discard
}

// end stops a run: closes stdin (a program exits when the hub goes away), then SIGTERM, then SIGKILL, to its whole
// process group. A program that does not speak the protocol, or that was sent nothing yet, gets SIGTERM right away.
func (p *Proc) end(ch *child, peer *rpc.Peer) {
	if ch.conn != nil {
		if peer != nil {
			peer.Close(rpc.ErrClosed)
		}
		_ = ch.conn.Close()
	}
	if ch.cmd == nil || ch.cmd.Process == nil {
		if peer != nil {
			peer.Close(rpc.ErrClosed)
		}
		return // a plugin elsewhere owns its socket
	}
	if p.spec.HTTP && p.spec.Socket != "" {
		defer p.removeSocket() // once the program is gone: a killed one leaves its socket file behind
	}
	pid := ch.cmd.Process.Pid
	exited := false
	select {
	case <-ch.exited:
		exited = true
	default:
	}
	if exited {
		if ch.stdin != nil {
			_ = ch.stdin.Close()
		}
		_ = osproc.StopGroup(pid, false) // its children, if it left any
		p.drainStdout(ch, peer)
		return
	}
	if peer != nil {
		peer.Close(rpc.ErrClosed)
	}
	if ch.stdin != nil {
		_ = ch.stdin.Close()
		// Stopped before anything was sent (before initialize): to the program that close is no stop, so SIGTERM now.
		if !nothingSent(ch) {
			timer := time.NewTimer(StopGrace)
			select {
			case <-ch.exited:
				timer.Stop()
				_ = osproc.StopGroup(pid, false) // its children, if it left any
				p.drainStdout(ch, peer)
				return
			case <-timer.C:
			}
		}
	}
	_ = osproc.StopGroup(pid, false)
	timer := time.NewTimer(StopGrace)
	select {
	case <-ch.exited:
		timer.Stop()
	case <-timer.C:
		_ = osproc.StopGroup(pid, true)
		<-ch.exited
	}
	p.drainStdout(ch, peer)
}

// drainStdout lets peer.Serve finish reading any replies or events already buffered in the exited child's stdout pipe
// before closing the peer or forcing the read end shut if a descendant kept the write end open.
func (p *Proc) drainStdout(ch *child, peer *rpc.Peer) {
	if ch.served != nil {
		timer := time.NewTimer(StopGrace)
		defer timer.Stop()
		select {
		case <-ch.served:
		case <-timer.C:
			if ch.stdout != nil {
				_ = ch.stdout.Close()
			}
			if peer != nil {
				peer.Close(rpc.ErrClosed)
			}
			<-ch.served
		}
	} else if ch.stdout != nil {
		_ = ch.stdout.Close()
	}
	if peer != nil {
		peer.Close(rpc.ErrClosed)
	}
}

// removeSocket removes the HTTP socket of a program the hub ran, so none is left on disk after its run.
func (p *Proc) removeSocket() {
	if err := os.Remove(p.spec.Socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		p.note("removing %s: %v", p.spec.Socket, err)
	}
}

// logLines keeps what the program writes (its own log), a line at a time, each cut to LogLineMost. It owns the read
// end and is its only reader, so it reads to EOF whatever comes: the rest of a line too long to keep is dropped, not
// left in the pipe for the program to block on.
func (p *Proc) logLines(r io.ReadCloser) {
	defer r.Close()
	keep := LogLineMost + 256 // a little past the cut, so trailing spaces do not count as a longer line
	br := bufio.NewReaderSize(r, 64<<10)
	var line []byte
	dropped := false
	for {
		chunk, err := br.ReadSlice('\n')
		if len(line) == 0 {
			chunk = bytes.TrimLeftFunc(chunk, unicode.IsSpace)
		}
		if room := keep - len(line); len(chunk) > room {
			chunk, dropped = chunk[:room], true
		}
		line = append(line, chunk...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue // the same line goes on
		}
		p.logLine(line, dropped)
		line, dropped = line[:0], false
		if err == nil {
			continue
		}
		if !errors.Is(err, io.EOF) && !errors.Is(err, os.ErrClosed) {
			p.note("reading its output: %v", err)
		}
		return
	}
}

// logLine passes on one line of the program's log; dropped means some of it was not kept.
func (p *Proc) logLine(raw []byte, dropped bool) {
	if p.spec.PrivateOutput {
		return
	}
	line := strings.TrimSpace(string(raw))
	if line == "" {
		return
	}
	if dropped || len(line) > LogLineMost {
		cut := min(len(line), LogLineMost)
		for cut > 0 && cut < len(line) && !utf8.RuneStart(line[cut]) { // not inside a character
			cut--
		}
		line = line[:cut] + "…"
	}
	p.spec.Logf("plugin %s: %s", p.spec.ID, line)
	if p.spec.Observe != nil {
		p.spec.Observe.Log(LogProgram, line)
	}
}

// note is a line of the host's own about the plugin: in the hub's log, and its Observer's.
func (p *Proc) note(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	p.spec.Logf("plugin %s: %s", p.spec.ID, line)
	if p.spec.Observe != nil {
		p.spec.Observe.Log(LogHub, line)
	}
}

// run tells the Observer about a run.
func (p *Proc) run(event, detail string) {
	if p.spec.Observe != nil {
		p.spec.Observe.Run(event, detail)
	}
}

const (
	containerMemoryEnv = "PERSONA_CONTAINER_MEMORY_LIMIT_BYTES"
	extensionMemoryEnv = "PERSONA_EXTENSION_MEMORY_LIMIT_BYTES"
)

func (s *Spec) launchEnv(base, wrapEnv []string, containerLimit func() int64) []string {
	if s.CleanEnv {
		base = basics(base)
	}
	updates := slices.Clone(s.Env)
	if s.StartEnv != nil {
		updates = append(updates, s.StartEnv()...)
	}
	env := identity.Environment(base, append(updates, wrapEnv...)...)
	// Reserve both names even when a limit is absent. Filter after alias expansion
	// so inherited or configured legacy keys cannot supply a canonical value.
	env = slices.DeleteFunc(env, func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		name, _ := compat.EnvNames(key)
		return name == containerMemoryEnv || name == extensionMemoryEnv
	})
	if runtime.GOOS == "linux" && (s.Wrap != nil || s.Prepare != nil) {
		if limit := containerLimit(); limit > 0 {
			env = append(env, containerMemoryEnv+"="+strconv.FormatInt(limit, 10))
		}
		if r := s.Resources; r != nil && r.MemoryMB > 0 {
			env = append(env, extensionMemoryEnv+"="+strconv.FormatInt(int64(r.MemoryMB)*1024*1024, 10))
		}
	}
	return env
}

// PassEnv are the variables of the hub's environment a plugin with a clean environment still gets: where things are,
// the locale and time zone, and how to reach the network (proxies, certificates).
var PassEnv = []string{"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE", "TZ", "TMPDIR",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "no_proxy", "all_proxy",
	"SSL_CERT_FILE", "SSL_CERT_DIR"}

func basics(env []string) []string {
	var out []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		for _, pass := range PassEnv {
			if k == pass {
				out = append(out, kv)
				break
			}
		}
	}
	return out
}
