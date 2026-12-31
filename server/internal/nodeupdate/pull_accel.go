package nodeupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	envPullMirrors        = "PERSONA_NODE_UPDATE_MIRRORS"
	envPullConcurrency    = "PERSONA_NODE_UPDATE_PULL_CONCURRENCY"
	envPullProxyMode      = "PERSONA_NODE_UPDATE_PULL_PROXY"
	envPullMinBytesPerSec = "PERSONA_NODE_UPDATE_PULL_MIN_BYTES_PER_SEC"

	defaultPullConcurrency    = 4
	maxPullConcurrency        = 8
	defaultPullMinBytesPerSec = 128 << 10 // 128 KiB/s
	defaultPullRangeThreshold = 4 << 20   // 4 MiB
	defaultPullSegmentSize    = 2 << 20   // 2 MiB
	defaultPullSlowGrace      = 3 * time.Second
	defaultPullSlowWindow     = 7 * time.Second
	defaultPullHeaderTimeout  = 12 * time.Second
	defaultPullFailoverBudget = 60 * time.Second
	maxPullAttempts           = 12
)

type pullRoute struct {
	v string
}

var (
	pullRouteAuto   = pullRoute{v: "auto"}
	pullRouteDirect = pullRoute{v: "direct"}
	pullRouteProxy  = pullRoute{v: "proxy"}
)

type pullAccelConfig struct {
	mirrors        []string
	concurrency    int
	proxyMode      pullRoute
	minBytesPerSec int64
	rangeThreshold int64
	segmentSize    int64
	slowGrace      time.Duration
	slowWindow     time.Duration
	headerTimeout  time.Duration
	failoverBudget time.Duration
}

type pullCandidate struct {
	url      *url.URL
	route    pullRoute
	isMirror bool
}

var (
	errPullTooSlow = errors.New("pull route exceeded low-speed threshold")

	// Test seams overridden only by unit tests in this package.
	pullRangeThreshold     = int64(defaultPullRangeThreshold)
	pullSegmentSize        = int64(defaultPullSegmentSize)
	pullSlowGrace          = defaultPullSlowGrace
	pullSlowWindow         = defaultPullSlowWindow
	pullHeaderTimeout      = defaultPullHeaderTimeout
	pullFailoverBudget     = defaultPullFailoverBudget
	pullLoadConfig         = loadPullAccelConfig
	pullHTTPClientForRoute = newPullHTTPClientForRoute
)

func loadPullAccelConfig() pullAccelConfig {
	cfg := pullAccelConfig{
		concurrency:    defaultPullConcurrency,
		proxyMode:      pullRouteAuto,
		minBytesPerSec: defaultPullMinBytesPerSec,
		rangeThreshold: pullRangeThreshold,
		segmentSize:    pullSegmentSize,
		slowGrace:      pullSlowGrace,
		slowWindow:     pullSlowWindow,
		headerTimeout:  pullHeaderTimeout,
		failoverBudget: pullFailoverBudget,
	}
	if raw := strings.TrimSpace(os.Getenv(envPullMirrors)); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			if p := strings.TrimSpace(part); p != "" {
				cfg.mirrors = append(cfg.mirrors, p)
			}
		}
	}
	if raw := strings.TrimSpace(os.Getenv(envPullConcurrency)); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			cfg.concurrency = min(n, maxPullConcurrency)
		}
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv(envPullProxyMode))) {
	case pullRouteDirect.v:
		cfg.proxyMode = pullRouteDirect
	case pullRouteProxy.v:
		cfg.proxyMode = pullRouteProxy
	default:
		cfg.proxyMode = pullRouteAuto
	}
	if raw := strings.TrimSpace(os.Getenv(envPullMinBytesPerSec)); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n >= 0 {
			cfg.minBytesPerSec = n
		}
	}
	return cfg
}

func formatMirrorCandidate(mirror, origin string) string {
	mirror = strings.TrimSpace(mirror)
	if mirror == "" {
		return ""
	}
	if strings.Contains(mirror, "{url}") {
		return strings.ReplaceAll(mirror, "{url}", origin)
	}
	if strings.HasSuffix(mirror, "/") {
		return mirror + origin
	}
	return mirror + "/" + origin
}

func routeListForCandidate(u *url.URL, isMirror bool, mode pullRoute) []pullRoute {
	req := &http.Request{Method: http.MethodGet, URL: u}
	proxyURL, err := pullProxyFromEnv(req)
	hasProxy := err == nil && proxyURL != nil
	switch mode {
	case pullRouteDirect:
		return []pullRoute{pullRouteDirect}
	case pullRouteProxy:
		if hasProxy {
			return []pullRoute{pullRouteProxy}
		}
		return nil
	default: // pullRouteAuto
		if !hasProxy {
			return []pullRoute{pullRouteDirect}
		}
		// User-configured mirrors are typically regional/direct-reachable and can be severely
		// throttled by a global overseas proxy, so try direct first then proxy. Official origin
		// URLs try proxy first then direct.
		if isMirror {
			return []pullRoute{pullRouteDirect, pullRouteProxy}
		}
		return []pullRoute{pullRouteProxy, pullRouteDirect}
	}
}

func expandPullCandidates(originURLs []*url.URL, cfg pullAccelConfig, logf func(string, ...any)) []pullCandidate {
	type dedupKey struct {
		u     string
		route pullRoute
	}
	seen := make(map[dedupKey]struct{})
	var out []pullCandidate
	add := func(u *url.URL, isMirror bool) {
		for _, route := range routeListForCandidate(u, isMirror, cfg.proxyMode) {
			k := dedupKey{u: u.String(), route: route}
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			out = append(out, pullCandidate{url: u, route: route, isMirror: isMirror})
			if len(out) >= maxPullAttempts {
				return
			}
		}
	}

	// Validated user-configured mirrors go first.
	for _, mirror := range cfg.mirrors {
		for _, origin := range originURLs {
			raw := formatMirrorCandidate(mirror, origin.String())
			if raw == "" {
				continue
			}
			u, err := pullURLValidator(raw)
			if err != nil {
				if logf != nil {
					logf("node update pull: ignoring invalid mirror candidate %q: %v", mirror, err)
				}
				continue
			}
			add(u, true)
			if len(out) >= maxPullAttempts {
				return out
			}
		}
	}

	// Official URLs from the hub follow as fallback.
	for _, origin := range originURLs {
		add(origin, false)
		if len(out) >= maxPullAttempts {
			return out
		}
	}
	return out
}

func newPullHTTPClientForRoute(route pullRoute, idle time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: pullDialTimeout, KeepAlive: 30 * time.Second}
	headerTimeout := pullHeaderTimeout
	if headerTimeout <= 0 {
		headerTimeout = defaultPullHeaderTimeout
	}
	direct := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialPublicContext(ctx, dialer, network, addr)
		},
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   headerTimeout,
		ResponseHeaderTimeout: headerTimeout,
		IdleConnTimeout:       90 * time.Second,
	}
	if route == pullRouteDirect {
		return &http.Client{
			Timeout:       0,
			CheckRedirect: checkPullRedirect,
			Transport: &pullRoundTripper{
				idle:       idle,
				direct:     direct,
				dialer:     dialer,
				forceRoute: pullRouteDirect,
			},
		}
	}
	return &http.Client{
		Timeout:       0,
		CheckRedirect: checkPullRedirect,
		Transport: &pullRoundTripper{
			idle:          idle,
			direct:        direct,
			dialer:        dialer,
			headerTimeout: headerTimeout,
			forceRoute:    route,
		},
	}
}

type pullSegment struct {
	index    int
	start    int64
	end      int64
	done     bool
	inFlight bool
}

type pullProgress struct {
	mu           sync.Mutex
	totalSize    int64
	segments     []pullSegment
	completed    int64
	sources      map[string]struct{}
	nextIndex    int
	replaceReset bool
}

func newPullProgress(totalSize, segSize int64) *pullProgress {
	if segSize <= 0 {
		segSize = defaultPullSegmentSize
	}
	var segs []pullSegment
	idx := 0
	for start := int64(0); start < totalSize; start += segSize {
		end := min(start+segSize-1, totalSize-1)
		segs = append(segs, pullSegment{index: idx, start: start, end: end})
		idx++
	}
	return &pullProgress{
		totalSize: totalSize,
		segments:  segs,
		sources:   make(map[string]struct{}),
	}
}

func (p *pullProgress) reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.segments {
		p.segments[i].done = false
		p.segments[i].inFlight = false
	}
	p.completed = 0
	p.nextIndex = 0
	p.sources = make(map[string]struct{})
}

func (p *pullProgress) allDone() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.completed >= p.totalSize
}

func (p *pullProgress) completedBytes() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.completed
}

func (p *pullProgress) usedMultipleSources() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.sources) > 1
}

func (p *pullProgress) recordSource(source string) {
	p.mu.Lock()
	p.sources[source] = struct{}{}
	p.mu.Unlock()
}

func (p *pullProgress) markAllDone(source string) {
	p.mu.Lock()
	for i := range p.segments {
		p.segments[i].done = true
		p.segments[i].inFlight = false
	}
	p.completed = p.totalSize
	p.sources = map[string]struct{}{source: {}}
	p.mu.Unlock()
}

func (p *pullProgress) claimNext() (pullSegment, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.segments)
	for i := 0; i < n; i++ {
		idx := (p.nextIndex + i) % n
		seg := &p.segments[idx]
		if !seg.done && !seg.inFlight {
			seg.inFlight = true
			p.nextIndex = (idx + 1) % n
			return *seg, true
		}
	}
	return pullSegment{}, false
}

func (p *pullProgress) markDone(index int, source string) {
	p.mu.Lock()
	seg := &p.segments[index]
	if !seg.done {
		seg.done = true
		p.completed += seg.end - seg.start + 1
	}
	seg.inFlight = false
	p.sources[source] = struct{}{}
	p.mu.Unlock()
}

func (p *pullProgress) release(index int) {
	p.mu.Lock()
	seg := &p.segments[index]
	seg.inFlight = false
	p.mu.Unlock()
}

type speedSample struct {
	at    time.Time
	bytes int64
}

type pullSpeedGuard struct {
	minBytesPerSec int64
	grace          time.Duration
	window         time.Duration
	startedAt      time.Time
	bytes          atomic.Int64

	mu      sync.Mutex
	samples []speedSample
	lastBPS int64
	tripped bool
}

func newPullSpeedGuard(minBPS int64, grace, window time.Duration) *pullSpeedGuard {
	now := time.Now()
	return &pullSpeedGuard{
		minBytesPerSec: minBPS,
		grace:          grace,
		window:         window,
		startedAt:      now,
		samples:        []speedSample{{at: now, bytes: 0}},
	}
}

func (g *pullSpeedGuard) add(n int64) {
	if n > 0 {
		g.bytes.Add(n)
	}
}

func (g *pullSpeedGuard) start(ctx context.Context, cancel context.CancelCauseFunc) func() {
	if g.minBytesPerSec <= 0 {
		return func() {}
	}
	tick := min(max(g.window/10, 20*time.Millisecond), time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(tick)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				if g.check(now) {
					cancel(errPullTooSlow)
					return
				}
			}
		}
	}()
	return func() {
		cancel(nil)
		<-done
	}
}

func (g *pullSpeedGuard) check(now time.Time) bool {
	total := g.bytes.Load()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.samples = append(g.samples, speedSample{at: now, bytes: total})
	cutoff := now.Add(-g.window)
	// Keep one sample at or before cutoff as the window baseline.
	trim := 0
	for trim+1 < len(g.samples) && g.samples[trim+1].at.Before(cutoff) {
		trim++
	}
	if trim > 0 {
		g.samples = g.samples[trim:]
	}
	elapsed := now.Sub(g.startedAt)
	if elapsed < g.grace+g.window {
		return false
	}
	base := g.samples[0]
	dt := now.Sub(base.at).Seconds()
	if dt <= 0 {
		return false
	}
	bps := int64(float64(total-base.bytes) / dt)
	g.lastBPS = bps
	if bps < g.minBytesPerSec {
		g.tripped = true
		return true
	}
	return false
}

func (g *pullSpeedGuard) summary() (bps int64, tripped bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.lastBPS, g.tripped
}

func parseContentRange(header string, wantStart, wantEnd, wantTotal int64) bool {
	if !strings.HasPrefix(header, "bytes ") {
		return false
	}
	rest := strings.TrimPrefix(header, "bytes ")
	rangePart, totalPart, ok := strings.Cut(rest, "/")
	if !ok {
		return false
	}
	startStr, endStr, ok := strings.Cut(rangePart, "-")
	if !ok {
		return false
	}
	s, err1 := strconv.ParseInt(startStr, 10, 64)
	e, err2 := strconv.ParseInt(endStr, 10, 64)
	t, err3 := strconv.ParseInt(totalPart, 10, 64)
	return err1 == nil && err2 == nil && err3 == nil &&
		s == wantStart && e == wantEnd && t == wantTotal
}

func copyToFileAt(dst *os.File, src io.Reader, offset, want int64, guard *pullSpeedGuard) error {
	buf := make([]byte, 32<<10)
	var written int64
	for written < want {
		wantRead := min(int64(len(buf)), want-written)
		n, err := src.Read(buf[:wantRead])
		if n > 0 {
			if _, werr := dst.WriteAt(buf[:n], offset+written); werr != nil {
				return werr
			}
			written += int64(n)
			if guard != nil {
				guard.add(int64(n))
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}
	}
	if written != want {
		return fmt.Errorf("pull segment size mismatch: got %d, want %d", written, want)
	}
	// Ensure no trailing unexpected bytes remain beyond the promised segment length.
	var extra [1]byte
	if n, err := src.Read(extra[:]); n > 0 {
		return fmt.Errorf("pull segment size mismatch: exceeded expected size %d", want)
	} else if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func fetchPullSegment(ctx context.Context, client *http.Client, u *url.URL, dst *os.File, seg pullSegment, totalSize int64, guard *pullSpeedGuard) (status int, contentRange string, respBody io.ReadCloser, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, "", nil, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", seg.start, seg.end))
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", nil, err
	}
	if resp.StatusCode == http.StatusOK {
		return http.StatusOK, "", resp.Body, nil
	}
	if resp.StatusCode != http.StatusPartialContent {
		_ = resp.Body.Close()
		return resp.StatusCode, "", nil, fmt.Errorf("download: HTTP %d", resp.StatusCode)
	}
	cr := resp.Header.Get("Content-Range")
	if !parseContentRange(cr, seg.start, seg.end, totalSize) {
		_ = resp.Body.Close()
		return resp.StatusCode, cr, nil, fmt.Errorf("unexpected Content-Range %q", cr)
	}
	defer resp.Body.Close()
	want := seg.end - seg.start + 1
	if err := copyToFileAt(dst, resp.Body, seg.start, want, guard); err != nil {
		return resp.StatusCode, cr, nil, err
	}
	return http.StatusPartialContent, cr, nil, nil
}

func downloadPullSingleStream(ctx context.Context, client *http.Client, u *url.URL, dst *os.File, wantSize int64, guard *pullSpeedGuard) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download: HTTP %d", resp.StatusCode)
	}
	return copyToFileAt(dst, resp.Body, 0, wantSize, guard)
}

func downloadWithCandidate(
	parent context.Context,
	cand pullCandidate,
	dst *os.File,
	progress *pullProgress,
	cfg pullAccelConfig,
) error {
	client := pullHTTPClientForRoute(cand.route, pullIdleTimeout)
	rctx, cancel := context.WithCancelCause(parent)
	guard := newPullSpeedGuard(cfg.minBytesPerSec, cfg.slowGrace, cfg.slowWindow)
	stopGuard := guard.start(rctx, cancel)
	defer stopGuard()

	sourceKey := cand.url.String()
	useRange := cfg.concurrency > 1 && progress.totalSize >= cfg.rangeThreshold
	if !useRange && progress.completedBytes() == 0 {
		err := downloadPullSingleStream(rctx, client, cand.url, dst, progress.totalSize, guard)
		if err == nil {
			progress.markAllDone(sourceKey)
			return nil
		}
		if errors.Is(context.Cause(rctx), errPullTooSlow) {
			bps, _ := guard.summary()
			return fmt.Errorf("%w (%d KB/s < %d KB/s)", errPullTooSlow, bps/1024, cfg.minBytesPerSec/1024)
		}
		return err
	}

	probe, ok := progress.claimNext()
	if !ok {
		return nil
	}
	status, _, body, err := fetchPullSegment(rctx, client, cand.url, dst, probe, progress.totalSize, guard)
	if err != nil {
		progress.release(probe.index)
		if errors.Is(context.Cause(rctx), errPullTooSlow) {
			bps, _ := guard.summary()
			return fmt.Errorf("%w (%d KB/s < %d KB/s)", errPullTooSlow, bps/1024, cfg.minBytesPerSec/1024)
		}
		return err
	}
	if status == http.StatusOK {
		// Server ignored Range and returned the full body.
		progress.release(probe.index)
		progress.recordSource(sourceKey)
		defer body.Close()
		if copyErr := copyToFileAt(dst, body, 0, progress.totalSize, guard); copyErr != nil {
			if errors.Is(context.Cause(rctx), errPullTooSlow) {
				bps, _ := guard.summary()
				return fmt.Errorf("%w (%d KB/s < %d KB/s)", errPullTooSlow, bps/1024, cfg.minBytesPerSec/1024)
			}
			return copyErr
		}
		progress.markAllDone(sourceKey)
		return nil
	}
	progress.markDone(probe.index, sourceKey)

	workers := min(max(cfg.concurrency, 1), maxPullConcurrency)
	var (
		firstErrMu sync.Mutex
		firstErr   error
		wg         sync.WaitGroup
	)
	recordErr := func(e error) {
		firstErrMu.Lock()
		if firstErr == nil {
			firstErr = e
			cancel(e)
		}
		firstErrMu.Unlock()
	}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if rctx.Err() != nil {
					return
				}
				seg, ok := progress.claimNext()
				if !ok {
					return
				}
				segStatus, _, segBody, segErr := fetchPullSegment(rctx, client, cand.url, dst, seg, progress.totalSize, guard)
				if segBody != nil {
					_ = segBody.Close()
				}
				if segErr != nil {
					progress.release(seg.index)
					recordErr(segErr)
					return
				}
				if segStatus != http.StatusPartialContent {
					progress.release(seg.index)
					recordErr(fmt.Errorf("server stopped honoring Range (HTTP %d)", segStatus))
					return
				}
				progress.markDone(seg.index, sourceKey)
			}
		}()
	}
	wg.Wait()
	if errors.Is(context.Cause(rctx), errPullTooSlow) {
		bps, _ := guard.summary()
		return fmt.Errorf("%w (%d KB/s < %d KB/s)", errPullTooSlow, bps/1024, cfg.minBytesPerSec/1024)
	}
	if firstErr != nil {
		return firstErr
	}
	if !progress.allDone() {
		return errors.New("pull download incomplete")
	}
	return nil
}

func verifyPullArchiveFile(path string, wantSize int64, wantSHA string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() != wantSize {
		return fmt.Errorf("pull archive size mismatch: got %d, want %d", st.Size(), wantSize)
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return err
	}
	if n != wantSize {
		return fmt.Errorf("pull archive size mismatch: got %d, want %d", n, wantSize)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != wantSHA {
		return errors.New("pull archive sha256 mismatch")
	}
	return nil
}

func downloadPullArchiveAccelerated(
	ctx context.Context,
	originURLs []*url.URL,
	dest string,
	wantSize int64,
	wantSHA string,
	cfg pullAccelConfig,
	logf func(string, ...any),
) error {
	candidates := expandPullCandidates(originURLs, cfg, logf)
	if len(candidates) == 0 {
		return errors.New("no eligible direct pull routes available")
	}
	dst, err := os.OpenFile(dest, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer dst.Close()

	progress := newPullProgress(wantSize, cfg.segmentSize)
	var (
		lastErr       error
		lastGood      *pullCandidate
		failoverSpent time.Duration
	)
	for i := range candidates {
		cand := candidates[i]
		if err := ctx.Err(); err != nil {
			return err
		}
		if i > 0 && cfg.failoverBudget > 0 && failoverSpent >= cfg.failoverBudget {
			if logf != nil {
				logf("node update pull: failover budget (%s) exhausted; falling back", cfg.failoverBudget)
			}
			break
		}
		began := time.Now()
		err := downloadWithCandidate(ctx, cand, dst, progress, cfg)
		if err == nil {
			lastGood = &cand
			lastErr = nil
			break
		}
		failoverSpent += time.Since(began)
		lastErr = err
		if logf != nil {
			logf("node update pull: %s (%s) failed: %v (retained %d/%d bytes)",
				cand.url.String(), cand.route, err, progress.completedBytes(), wantSize)
		}
	}
	if lastErr != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		return lastErr
	}
	if err := verifyPullArchiveFile(dest, wantSize, wantSHA); err != nil {
		// If segments were mixed across multiple candidates and the assembled file failed
		// SHA-256 verification, retry once cleanly from the last candidate that completed.
		if progress.usedMultipleSources() && lastGood != nil && ctx.Err() == nil {
			if logf != nil {
				logf("node update pull: mixed-source archive checksum mismatch; retrying cleanly from %s (%s)",
					lastGood.url.String(), lastGood.route)
			}
			if err := dst.Truncate(0); err != nil {
				return err
			}
			progress.reset()
			if retryErr := downloadWithCandidate(ctx, *lastGood, dst, progress, cfg); retryErr != nil {
				return retryErr
			}
			return verifyPullArchiveFile(dest, wantSize, wantSHA)
		}
		return err
	}
	return nil
}
