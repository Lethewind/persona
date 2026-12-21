package codexdiscovery

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexmodel"
)

// VersionSWRTTL is how long a successful codex --version read stays fresh.
const VersionSWRTTL = 10 * time.Minute

// VersionSWRRetry is the short retry window after an unreadable or failed
// version probe (or a missing codex).
const VersionSWRRetry = time.Minute

// VersionSWRTimeout bounds one codex --version run.
const VersionSWRTimeout = 5 * time.Second

// VersionSWRWaitDelay bounds how long a child that keeps stdout open holds the
// answer after the context is canceled.
const VersionSWRWaitDelay = time.Second

// VersionStat states the executable for the cache stamp.
type VersionStat func(path string) (os.FileInfo, error)

// VersionSWR is the single-slot stale-while-revalidate version cache used for
// the gateway catalog probe. A version read is fresh for TTL while the
// executable stamp is unchanged; after that it is still returned at once and
// read again in the background, because a shim (volta, mise, asdf) stays the
// same file when the codex behind it is upgraded and a slow one must not hold a
// start. A failed run is retried after Retry; a run cut short by the caller's
// context keeps nothing.
//
// The shape mirrors the historical node codexVersionCache fields; all fields
// are unexported so the library adds no exported record. White-box tests live
// in package codexdiscovery.
type VersionSWR struct {
	mu      sync.Mutex
	stamp   string
	version string
	read    bool // version is what codex said, not a failed run's ""
	until   time.Time

	ttl     time.Duration
	retry   time.Duration
	timeout time.Duration
	now     func() time.Time
	stat    VersionStat
	run     VersionRunner

	flight singleflight.Group
}

// VersionSWROption configures a VersionSWR.
type VersionSWROption func(*VersionSWR)

// WithSWRClock injects the clock.
func WithSWRClock(now func() time.Time) VersionSWROption {
	return func(v *VersionSWR) { v.now = now }
}

// WithSWRStat injects the executable stat seam.
func WithSWRStat(stat VersionStat) VersionSWROption {
	return func(v *VersionSWR) { v.stat = stat }
}

// WithSWRRunner injects the version process runner.
func WithSWRRunner(run VersionRunner) VersionSWROption {
	return func(v *VersionSWR) { v.run = run }
}

// WithSWRWindows overrides the fresh TTL, failure retry and per-run timeout.
func WithSWRWindows(ttl, retry, timeout time.Duration) VersionSWROption {
	return func(v *VersionSWR) { v.ttl, v.retry, v.timeout = ttl, retry, timeout }
}

// NewVersionSWR builds the production single-slot cache with the real process
// runner (context timeout + WaitDelay) and os.Stat.
func NewVersionSWR(opts ...VersionSWROption) *VersionSWR {
	v := &VersionSWR{
		ttl:     VersionSWRTTL,
		retry:   VersionSWRRetry,
		timeout: VersionSWRTimeout,
		now:     time.Now,
		stat:    os.Stat,
		run:     DefaultVersionRunner,
	}
	for _, opt := range opts {
		opt(v)
	}
	return v
}

func (v *VersionSWR) clock() time.Time {
	if v.now != nil {
		return v.now()
	}
	return time.Now()
}

// DefaultVersionRunner executes `<exe> --version` with the caller's context and
// a one-second WaitDelay so a wrapper's child that keeps stdout open does not
// hold the answer past the timeout.
func DefaultVersionRunner(ctx context.Context, exe string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, exe, "--version")
	cmd.WaitDelay = VersionSWRWaitDelay
	return cmd.Output()
}

// Stamp names the executable identity the cache keys on: path, modification
// time and size.
func VersionStamp(exe string, st os.FileInfo) string {
	return exe + "\x00" + st.ModTime().String() + "\x00" + strconv.FormatInt(st.Size(), 10)
}

// Version returns the cached or freshly read version for exe. The returned
// string is "" when exe cannot be stated, fails, times out, or prints no
// version.
func (v *VersionSWR) Version(ctx context.Context, exe string) string {
	st, err := v.stat(exe)
	if err != nil {
		return ""
	}
	stamp := VersionStamp(exe, st)
	v.mu.Lock()
	same := v.stamp == stamp
	version, read, fresh := v.version, v.read, v.clock().Before(v.until)
	v.mu.Unlock()
	switch {
	case same && fresh:
		return version
	case same && read:
		// A shim behind an unchanged file may have been upgraded: re-read in
		// the background and give the previous version at once.
		v.flight.DoChan(stamp, func() (any, error) {
			return v.Read(context.Background(), exe, stamp), nil
		})
		return version
	}
	return v.Read(ctx, exe, stamp)
}

// Read runs `exe --version` and keeps what it says for stamp: a version for
// TTL, a failed run for Retry (a version read before for stamp stays meanwhile).
// A run cut short by ctx keeps nothing: the caller gave up, codex said nothing.
func (v *VersionSWR) Read(ctx context.Context, exe, stamp string) string {
	if v.run == nil {
		v.run = DefaultVersionRunner
	}
	runCtx, cancel := context.WithTimeout(ctx, v.timeout)
	defer cancel()
	out, err := v.run(runCtx, exe)
	if err != nil && ctx.Err() != nil {
		return ""
	}
	now := v.clock()
	v.mu.Lock()
	defer v.mu.Unlock()
	if err != nil {
		if v.stamp == stamp && v.read {
			v.until = now.Add(v.retry)
			return v.version
		}
		v.stamp, v.version, v.read = stamp, "", false
		v.until = now.Add(v.retry)
		return ""
	}
	version := codexmodel.ParseVersion(string(out))
	v.stamp, v.version, v.read = stamp, version, true
	v.until = now.Add(v.ttl)
	return version
}

// Reset drops every cached slot.
func (v *VersionSWR) Reset() {
	v.mu.Lock()
	v.stamp, v.version, v.read, v.until = "", "", false, time.Time{}
	v.mu.Unlock()
}

// Until returns the current fresh-until instant (white-box assertions).
func (v *VersionSWR) Until() time.Time {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.until
}

// SetUntil moves the fresh-until instant (white-box TTL expiry).
func (v *VersionSWR) SetUntil(until time.Time) {
	v.mu.Lock()
	v.until = until
	v.mu.Unlock()
}

// ExecutableLookup resolves an executable name to its path (the node binds
// agentExecutable, which may run a login shell).
type ExecutableLookup func(name string) (string, error)

// CodexProbe combines the absent-executable backoff gate with the stale-while-
// revalidate version cache: it is the node-free form of the historical
// codexVersion/codexVersionAt pair.
type CodexProbe struct {
	versions *VersionSWR
	missing  *MissingGate
	lookup   ExecutableLookup
}

// CodexProbeOption configures a CodexProbe.
type CodexProbeOption func(*CodexProbe)

// WithProbeSWR injects a configured version cache.
func WithProbeSWR(v *VersionSWR) CodexProbeOption {
	return func(p *CodexProbe) { p.versions = v }
}

// WithProbeMissing injects a configured missing gate.
func WithProbeMissing(g *MissingGate) CodexProbeOption {
	return func(p *CodexProbe) { p.missing = g }
}

// NewCodexProbe builds the production probe over lookup.
func NewCodexProbe(lookup ExecutableLookup, opts ...CodexProbeOption) *CodexProbe {
	p := &CodexProbe{
		versions: NewVersionSWR(),
		missing:  NewMissingGate(VersionSWRRetry, time.Now),
		lookup:   lookup,
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// Lookup returns this computer's codex executable and its version. A fresh
// missing-codex verdict answers ("", "") without resolving again.
func (p *CodexProbe) Lookup(ctx context.Context) (exe, version string) {
	if p.missing.Missing() {
		return "", ""
	}
	exe, err := p.lookup("codex")
	if err != nil {
		p.missing.MarkMissing()
		return "", ""
	}
	return exe, p.VersionAt(ctx, exe)
}

// VersionAt returns the cached/read version for an already-resolved exe.
func (p *CodexProbe) VersionAt(ctx context.Context, exe string) string {
	return p.versions.Version(ctx, exe)
}

// Versions exposes the SWR cache for white-box control.
func (p *CodexProbe) Versions() *VersionSWR { return p.versions }

// Missing exposes the absent gate for white-box control.
func (p *CodexProbe) Missing() *MissingGate { return p.missing }

// Reset clears both caches (test isolation).
func (p *CodexProbe) Reset() {
	p.versions.Reset()
	p.missing.Reset()
}

// MissingGate remembers that no codex executable was found until Retry passes:
// agentExecutable may run a login shell for it, so the lookup must not repeat
// the resolution on every start.
type MissingGate struct {
	mu    sync.Mutex
	until time.Time
	retry time.Duration
	now   func() time.Time
}

// NewMissingGate builds the absent-executable backoff gate.
func NewMissingGate(retry time.Duration, now func() time.Time) *MissingGate {
	if retry == 0 {
		retry = VersionSWRRetry
	}
	if now == nil {
		now = time.Now
	}
	return &MissingGate{retry: retry, now: now}
}

// Missing reports whether a missing codex verdict is still fresh.
func (g *MissingGate) Missing() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.now().Before(g.until)
}

// MarkMissing records a fresh absent verdict.
func (g *MissingGate) MarkMissing() {
	g.mu.Lock()
	g.until = g.now().Add(g.retry)
	g.mu.Unlock()
}

// Expire moves the verdict into the past (white-box retry).
func (g *MissingGate) Expire() {
	g.mu.Lock()
	g.until = g.now().Add(-time.Second)
	g.mu.Unlock()
}

// Reset clears the verdict.
func (g *MissingGate) Reset() {
	g.mu.Lock()
	g.until = time.Time{}
	g.mu.Unlock()
}
