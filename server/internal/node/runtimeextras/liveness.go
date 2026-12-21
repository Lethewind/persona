package runtimeextras

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/supervise/liveness"
)

const (
	DefaultRuntimePingInterval = 15 * time.Second
	DefaultRuntimePingTimeout  = 5 * time.Second
	DefaultRuntimePingStrikes  = 3

	EnvRuntimeLivenessMode = "PERSONA_RUNTIME_LIVENESS_MODE"
	EnvRuntimePingInterval = "PERSONA_RUNTIME_PING_INTERVAL"
	EnvRuntimePingTimeout  = "PERSONA_RUNTIME_PING_TIMEOUT"
	EnvRuntimeStrikes      = "PERSONA_RUNTIME_STRIKES"
)

// LivenessConfig configures RuntimeProbeRunner (defaults safely to ModeObserve).
type LivenessConfig struct {
	mode                         liveness.Mode
	interval, timeout            time.Duration
	strikes, recoverSuccesses    int
	sleepGapThreshold, wakeGrace time.Duration
	clock                        func() liveness.ClockSample
}

func DefaultLivenessConfig() LivenessConfig {
	return LivenessConfig{
		mode: liveness.ModeObserve, interval: DefaultRuntimePingInterval, timeout: DefaultRuntimePingTimeout,
		strikes: DefaultRuntimePingStrikes, recoverSuccesses: liveness.DefaultRecoverSuccesses,
		sleepGapThreshold: liveness.DefaultSleepGapThreshold, wakeGrace: liveness.DefaultWakeGrace,
	}
}

func LivenessConfigFromEnv() LivenessConfig { return LivenessConfigFromLookup(os.Getenv) }

func LivenessConfigFromLookup(lookup func(string) string) LivenessConfig {
	cfg := DefaultLivenessConfig()
	if lookup == nil {
		return cfg
	}
	cfg.mode = liveness.ParseMode(lookup(EnvRuntimeLivenessMode))
	if d, err := time.ParseDuration(strings.TrimSpace(lookup(EnvRuntimePingInterval))); err == nil && d > 0 {
		cfg.interval = d
	}
	if d, err := time.ParseDuration(strings.TrimSpace(lookup(EnvRuntimePingTimeout))); err == nil && d > 0 {
		cfg.timeout = d
	}
	if n, err := strconv.Atoi(strings.TrimSpace(lookup(EnvRuntimeStrikes))); err == nil && n > 0 {
		cfg.strikes = n
	}
	return cfg
}

func (c LivenessConfig) Mode() liveness.Mode     { return c.normalized().mode }
func (c LivenessConfig) Interval() time.Duration { return c.normalized().interval }
func (c LivenessConfig) Timeout() time.Duration  { return c.normalized().timeout }
func (c LivenessConfig) Strikes() int            { return c.normalized().strikes }

func (c LivenessConfig) WithMode(mode liveness.Mode) LivenessConfig  { c.mode = mode; return c }
func (c LivenessConfig) WithInterval(d time.Duration) LivenessConfig { c.interval = d; return c }
func (c LivenessConfig) WithTimeout(d time.Duration) LivenessConfig  { c.timeout = d; return c }
func (c LivenessConfig) WithStrikes(n int) LivenessConfig            { c.strikes = n; return c }
func (c LivenessConfig) WithRecoverSuccesses(n int) LivenessConfig   { c.recoverSuccesses = n; return c }
func (c LivenessConfig) WithSleepGapThreshold(d time.Duration) LivenessConfig {
	c.sleepGapThreshold = d
	return c
}
func (c LivenessConfig) WithWakeGrace(d time.Duration) LivenessConfig { c.wakeGrace = d; return c }
func (c LivenessConfig) WithClock(fn func() liveness.ClockSample) LivenessConfig {
	c.clock = fn
	return c
}

func (c LivenessConfig) normalized() LivenessConfig {
	if c.mode != liveness.ModeEnforce {
		c.mode = liveness.ModeObserve
	}
	if c.interval <= 0 {
		c.interval = DefaultRuntimePingInterval
	}
	if c.timeout <= 0 {
		c.timeout = DefaultRuntimePingTimeout
	}
	if c.strikes <= 0 {
		c.strikes = DefaultRuntimePingStrikes
	}
	if c.recoverSuccesses <= 0 {
		c.recoverSuccesses = liveness.DefaultRecoverSuccesses
	}
	if c.sleepGapThreshold <= 0 {
		c.sleepGapThreshold = liveness.DefaultSleepGapThreshold
	}
	if c.wakeGrace < 0 {
		c.wakeGrace = 0
	}
	return c
}

// ErrRuntimeQuarantined returns the fast-fail RPC refusal for a quarantined runtime.
// Code "runtime_away" matches apierr.IsNodeBusyRefusal and sessioncache.NodeUnavailable.
func ErrRuntimeQuarantined(label string) error {
	name := strings.TrimSpace(label)
	if name == "" {
		name = "runtime"
	}
	return &rpc.Error{
		Code:    "runtime_away",
		Message: fmt.Sprintf("%s runtime is temporarily unresponsive (quarantined)", name),
		Data:    json.RawMessage(`{"delivered":"none","reason":"runtime_quarantined"}`),
	}
}

// IsRuntimePingAlive reports whether err from runtime.ping proves the remote
// event loop or request handler executed and replied (N / N-1 compatible across
// JS companions returning "unsupported" and Go bridges returning "session_gone").
// rpc.Peer.Call only produces *rpc.Error from a remote reply frame; local
// deadline/transport failures are never *rpc.Error.
func IsRuntimePingAlive(err error) bool {
	if err == nil {
		return true
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case "timeout", "closed", "runtime_away", "node_gone", "unavailable":
			return false
		}
		return true
	}
	return false
}

// RuntimeProbeRunner probes a runtime.sock rpc.Peer directly with runtime.ping
// (independent of read gates / item flights) to detect a wedged JS event loop.
type RuntimeProbeRunner struct {
	runtime      string
	serial       int
	peer         *rpc.Peer
	cfg          LivenessConfig
	mon          *liveness.Monitor
	logf         func(string, ...any)
	onQuarantine func()
	ticks        <-chan time.Time

	mu      sync.Mutex
	started bool
	stopped bool
	cancel  context.CancelFunc
	done    chan struct{}
}

func NewRuntimeProbeRunner(runtimeName string, serial int, peer *rpc.Peer, cfg LivenessConfig, logf func(string, ...any), onQuarantine func()) *RuntimeProbeRunner {
	norm := cfg.normalized()
	monCfg := liveness.DefaultMonitorConfig().
		WithMode(norm.mode).WithThreshold(norm.strikes).WithRecoverSuccesses(norm.recoverSuccesses).
		WithExpectedMax(norm.interval + norm.timeout).WithSleepGapThreshold(norm.sleepGapThreshold).WithWakeGrace(norm.wakeGrace)
	if norm.clock != nil {
		monCfg = monCfg.WithClock(norm.clock)
	}
	return &RuntimeProbeRunner{
		runtime: runtimeName, serial: serial, peer: peer, cfg: norm,
		mon: liveness.NewMonitor(monCfg), logf: logf, onQuarantine: onQuarantine,
	}
}

func (r *RuntimeProbeRunner) WithTicks(ticks <-chan time.Time) *RuntimeProbeRunner {
	r.ticks = ticks
	return r
}

func (r *RuntimeProbeRunner) Start(ctx context.Context) {
	if r == nil || r.peer == nil {
		return
	}
	r.mu.Lock()
	if r.started || r.stopped {
		r.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	r.started, r.cancel, r.done = true, cancel, done
	r.mu.Unlock()
	go func() {
		defer close(done)
		defer cancel()
		r.loop(runCtx)
	}()
}

func (r *RuntimeProbeRunner) Stop() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.stopped = true
	cancel, done := r.cancel, r.done
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (r *RuntimeProbeRunner) Quarantined() bool {
	return r != nil && r.mon != nil && r.mon.Quarantined()
}

func (r *RuntimeProbeRunner) Snapshot() liveness.MonitorSnapshot {
	if r == nil || r.mon == nil {
		return liveness.MonitorSnapshot{}
	}
	return r.mon.Snapshot()
}

func (r *RuntimeProbeRunner) loop(ctx context.Context) {
	tickCh := r.ticks
	if tickCh == nil {
		ticker := time.NewTicker(r.cfg.interval)
		defer ticker.Stop()
		tickCh = ticker.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.peer.Done():
			return
		case <-tickCh:
			if !r.ProbeOnce(ctx) {
				return
			}
		}
	}
}

// ProbeOnce runs one runtime.ping probe; returns false when the loop should exit.
func (r *RuntimeProbeRunner) ProbeOnce(ctx context.Context) bool {
	if r == nil || r.peer == nil {
		return false
	}
	select {
	case <-ctx.Done():
		return false
	case <-r.peer.Done():
		return false
	default:
	}
	before := r.mon.Now()
	probeCtx, cancel := context.WithTimeout(ctx, r.cfg.timeout)
	err := r.peer.Call(probeCtx, "runtime.ping", struct{}{}, nil)
	cancel()
	if ctx.Err() != nil {
		return false
	}
	if errors.Is(err, rpc.ErrSuspended) {
		r.mon.RecordSkipped()
		return true
	}
	// Do NOT exit on rpc.ErrNotSent: a wedged runtime that stops reading runtime.sock
	// fills the socket send buffer and causes writeWire to fail with NotSent(DeadlineExceeded).
	// True connection teardown wraps rpc.ErrClosed or closes r.peer.Done().
	if errors.Is(err, rpc.ErrClosed) || errors.Is(err, io.EOF) {
		return false
	}
	select {
	case <-r.peer.Done():
		return false
	default:
	}
	var tr liveness.Transition
	if IsRuntimePingAlive(err) {
		tr = r.mon.RecordSuccessSince(before, r.cfg.timeout)
	} else {
		tr = r.mon.RecordFailureSince(before, r.cfg.timeout)
	}
	r.logTransition(tr)
	if tr.ActionQuarantine() && r.onQuarantine != nil {
		r.onQuarantine()
	}
	return true
}

func (r *RuntimeProbeRunner) logTransition(tr liveness.Transition) {
	if r.logf == nil {
		return
	}
	logger := causaltrace.NewLogfAdapter(r.logf, "runtime")
	if tr.SleepGap() {
		logger.Info("runtime liveness",
			slog.String("runtime", r.runtime),
			slog.Int("serial", r.serial),
			slog.String("event", "sleep_gap"),
			slog.String("mode", tr.Mode().String()),
			slog.String("from", tr.From().String()),
			slog.String("to", tr.To().String()),
			slog.Bool("wake_grace", tr.InWakeGrace()),
		)
	}
	switch {
	case tr.WouldQuarantine():
		logger.Warn("runtime liveness",
			slog.String("runtime", r.runtime),
			slog.Int("serial", r.serial),
			slog.String("event", "would_quarantine"),
			slog.String("mode", tr.Mode().String()),
			slog.Int("strikes", tr.Strikes()),
			slog.Duration("false_alive_duration", tr.FalseAliveDuration()),
		)
	case tr.ActionQuarantine():
		logger.Warn("runtime liveness",
			slog.String("runtime", r.runtime),
			slog.Int("serial", r.serial),
			slog.String("event", "quarantined"),
			slog.String("mode", tr.Mode().String()),
			slog.String("from", tr.From().String()),
			slog.String("to", tr.To().String()),
			slog.Int("strikes", tr.Strikes()),
		)
	case tr.Recovered():
		logger.Info("runtime liveness",
			slog.String("runtime", r.runtime),
			slog.Int("serial", r.serial),
			slog.String("event", "recovered"),
			slog.String("mode", tr.Mode().String()),
			slog.String("from", tr.From().String()),
			slog.String("to", tr.To().String()),
			slog.Duration("false_alive_duration", tr.FalseAliveDuration()),
			slog.Duration("stall_duration", tr.StallDuration()),
		)
	case tr.Changed() && !tr.SleepGap():
		logger.Info("runtime liveness",
			slog.String("runtime", r.runtime),
			slog.Int("serial", r.serial),
			slog.String("event", "transition"),
			slog.String("mode", tr.Mode().String()),
			slog.String("from", tr.From().String()),
			slog.String("to", tr.To().String()),
			slog.Int("strikes", tr.Strikes()),
		)
	}
}
