package nodeupdate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func parseRangeHeader(raw string, total int) (start, end int, ok bool) {
	if !strings.HasPrefix(raw, "bytes=") {
		return 0, 0, false
	}
	s, e, found := strings.Cut(strings.TrimPrefix(raw, "bytes="), "-")
	if !found {
		return 0, 0, false
	}
	sv, err1 := strconv.Atoi(s)
	ev, err2 := strconv.Atoi(e)
	if err1 != nil || err2 != nil || sv < 0 || ev < sv || ev >= total {
		return 0, 0, false
	}
	return sv, ev, true
}

func TestPullConfigFromEnv(t *testing.T) {
	t.Setenv(envPullMirrors, " https://mirror1.example.org/ , , https://mirror2.example.org/{url} ")
	t.Setenv(envPullConcurrency, "16")
	t.Setenv(envPullProxyMode, "direct")
	t.Setenv(envPullMinBytesPerSec, "153600")

	cfg := loadPullAccelConfig()
	if !slices.Equal(cfg.mirrors, []string{"https://mirror1.example.org/", "https://mirror2.example.org/{url}"}) {
		t.Fatalf("mirrors = %v", cfg.mirrors)
	}
	if cfg.concurrency != maxPullConcurrency {
		t.Fatalf("concurrency = %d, want clamped max %d", cfg.concurrency, maxPullConcurrency)
	}
	if cfg.proxyMode != pullRouteDirect {
		t.Fatalf("proxyMode = %q, want direct", cfg.proxyMode)
	}
	if cfg.minBytesPerSec != 153600 {
		t.Fatalf("minBytesPerSec = %d, want 153600", cfg.minBytesPerSec)
	}

	t.Setenv(envPullConcurrency, "0")
	t.Setenv(envPullProxyMode, "bogus")
	t.Setenv(envPullMinBytesPerSec, "0")
	cfg = loadPullAccelConfig()
	if cfg.concurrency != defaultPullConcurrency {
		t.Fatalf("invalid concurrency should keep default %d, got %d", defaultPullConcurrency, cfg.concurrency)
	}
	if cfg.proxyMode != pullRouteAuto {
		t.Fatalf("invalid proxy mode should default to auto, got %q", cfg.proxyMode)
	}
	if cfg.minBytesPerSec != 0 {
		t.Fatalf("minBytesPerSec = %d, want 0 (disabled)", cfg.minBytesPerSec)
	}
}

func TestExpandPullCandidatesAndRoutes(t *testing.T) {
	prevProxy := pullProxyFromEnv
	prevVal := pullURLValidator
	t.Cleanup(func() {
		pullProxyFromEnv = prevProxy
		pullURLValidator = prevVal
	})
	pullURLValidator = ValidatePullURL
	proxyURL, _ := url.Parse("http://proxy.example.internal:3128")
	pullProxyFromEnv = func(*http.Request) (*url.URL, error) { return proxyURL, nil }

	origin, _ := url.Parse("https://github.com/example/app/releases/download/v1.0.0/personad.gz")
	cfg := pullAccelConfig{
		mirrors: []string{
			"https://mirror1.example.org/",
			"https://mirror2.example.org",
			"https://mirror3.example.org/fetch?u={url}",
			"http://insecure.example.org/",      // rejected
			"https://127.0.0.1/ssrf/",           // rejected
			"https://user:pass@bad.example.org", // rejected
		},
		proxyMode: pullRouteAuto,
	}
	var logs []string
	cands := expandPullCandidates([]*url.URL{origin}, cfg, func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	})
	if len(logs) != 3 {
		t.Fatalf("expected 3 rejected mirror logs, got %d: %v", len(logs), logs)
	}
	want := []string{
		"https://mirror1.example.org/https://github.com/example/app/releases/download/v1.0.0/personad.gz|direct",
		"https://mirror1.example.org/https://github.com/example/app/releases/download/v1.0.0/personad.gz|proxy",
		"https://mirror2.example.org/https://github.com/example/app/releases/download/v1.0.0/personad.gz|direct",
		"https://mirror2.example.org/https://github.com/example/app/releases/download/v1.0.0/personad.gz|proxy",
		"https://mirror3.example.org/fetch?u=https://github.com/example/app/releases/download/v1.0.0/personad.gz|direct",
		"https://mirror3.example.org/fetch?u=https://github.com/example/app/releases/download/v1.0.0/personad.gz|proxy",
		"https://github.com/example/app/releases/download/v1.0.0/personad.gz|proxy",
		"https://github.com/example/app/releases/download/v1.0.0/personad.gz|direct",
	}
	var got []string
	for _, c := range cands {
		got = append(got, c.url.String()+"|"+c.route.v)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("candidates mismatch:\n got: %v\nwant: %v", got, want)
	}

	cfg.proxyMode = pullRouteDirect
	cands = expandPullCandidates([]*url.URL{origin}, cfg, nil)
	for _, c := range cands {
		if c.route != pullRouteDirect {
			t.Fatalf("expected direct-only route, got %q", c.route)
		}
	}

	cfg.proxyMode = pullRouteProxy
	cands = expandPullCandidates([]*url.URL{origin}, cfg, nil)
	for _, c := range cands {
		if c.route != pullRouteProxy {
			t.Fatalf("expected proxy-only route, got %q", c.route)
		}
	}

	pullProxyFromEnv = func(*http.Request) (*url.URL, error) { return nil, nil }
	cands = expandPullCandidates([]*url.URL{origin}, cfg, nil)
	if len(cands) != 0 {
		t.Fatalf("expected 0 candidates in proxy-only mode without proxy, got %d", len(cands))
	}
}

func TestPullConcurrentRangeDownloadAndCommit(t *testing.T) {
	m, raw, restarts := testManager(t)
	gz, gzSHA, rawSHA := pullGzipFixture(t, raw)
	segSize := max(len(gz)/4, 1)
	secondWorker := make(chan struct{})

	var (
		rangeHits atomic.Int32
		active    atomic.Int32
		maxActive atomic.Int32
	)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := active.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer active.Add(-1)

		if start, end, ok := parseRangeHeader(r.Header.Get("Range"), len(gz)); ok {
			// The first request probes range support. Hold the first worker until a second one arrives.
			switch rangeHits.Add(1) {
			case 2:
				select {
				case <-secondWorker:
				case <-r.Context().Done():
					return
				case <-time.After(5 * time.Second):
					t.Error("timed out waiting for a concurrent range request")
					return
				}
			case 3:
				close(secondWorker)
			}
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(gz)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(gz[start : end+1])
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(gz)
	}))
	defer srv.Close()
	withPullTestSeams(t, srv)
	pullLoadConfig = func() pullAccelConfig {
		return pullAccelConfig{
			concurrency:    4,
			proxyMode:      pullRouteAuto,
			minBytesPerSec: 0,
			rangeThreshold: 1,
			segmentSize:    int64(segSize),
			slowGrace:      time.Second,
			slowWindow:     time.Second,
			headerTimeout:  5 * time.Second,
			failoverBudget: 10 * time.Second,
		}
	}

	res, err := m.Pull(context.Background(), proto.NodeUpdatePullParams{
		Version:      "next",
		URLs:         []string{srv.URL + "/personad.gz"},
		Size:         int64(len(gz)),
		SHA256:       gzSHA,
		BinarySHA256: rawSHA,
	})
	if err != nil {
		t.Fatalf("Pull(range): %v", err)
	}
	if rangeHits.Load() < 2 {
		t.Fatalf("rangeHits = %d, want >= 2", rangeHits.Load())
	}
	if maxActive.Load() < 2 {
		t.Fatalf("maxActive = %d, want concurrent workers >= 2", maxActive.Load())
	}
	commit, err := m.Commit(context.Background(), string(res.ID), nil)
	if err != nil || !commit.Accepted {
		t.Fatalf("Commit: %+v, %v", commit, err)
	}
	if got := hash(t, m.exe); got != rawSHA {
		t.Fatalf("installed sha256 = %s, want %s", got, rawSHA)
	}
	m.ResponseWritten(string(res.ID))
	if restarts.Load() != 1 {
		t.Fatalf("restarts = %d, want 1", restarts.Load())
	}
}

func TestPullFallbackFromNonRangeServer(t *testing.T) {
	m, raw, _ := testManager(t)
	gz, gzSHA, rawSHA := pullGzipFixture(t, raw)

	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		// Ignore Range and answer 200 OK with full archive.
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(gz)
	}))
	defer srv.Close()
	withPullTestSeams(t, srv)
	pullLoadConfig = func() pullAccelConfig {
		return pullAccelConfig{
			concurrency:    4,
			proxyMode:      pullRouteAuto,
			minBytesPerSec: 0,
			rangeThreshold: 1,
			segmentSize:    int64(max(len(gz)/3, 1)),
			slowGrace:      time.Second,
			slowWindow:     time.Second,
			headerTimeout:  5 * time.Second,
			failoverBudget: 10 * time.Second,
		}
	}

	res, err := m.Pull(context.Background(), proto.NodeUpdatePullParams{
		Version:      "next",
		URLs:         []string{srv.URL + "/personad.gz"},
		Size:         int64(len(gz)),
		SHA256:       gzSHA,
		BinarySHA256: rawSHA,
	})
	if err != nil {
		t.Fatalf("Pull(non-range): %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}
	_ = m.Abort(string(res.ID))
}

func TestPullCrossRouteResumePreservesSegments(t *testing.T) {
	m, raw, _ := testManager(t)
	gz, gzSHA, rawSHA := pullGzipFixture(t, raw)
	segSize := int64(max(len(gz)/4, 1))

	var mu sync.Mutex
	var firstRanges, secondRanges []string
	var firstCount int

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, end, ok := parseRangeHeader(r.Header.Get("Range"), len(gz))
		if !ok {
			http.Error(w, "need range", http.StatusBadRequest)
			return
		}
		mu.Lock()
		if r.URL.Path == "/first.gz" {
			firstRanges = append(firstRanges, r.Header.Get("Range"))
			firstCount++
			fail := firstCount > 1
			mu.Unlock()
			if fail {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		} else {
			secondRanges = append(secondRanges, r.Header.Get("Range"))
			mu.Unlock()
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(gz)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(gz[start : end+1])
	}))
	defer srv.Close()
	withPullTestSeams(t, srv)
	pullLoadConfig = func() pullAccelConfig {
		return pullAccelConfig{
			concurrency:    1, // deterministic segment order
			proxyMode:      pullRouteAuto,
			minBytesPerSec: 0,
			rangeThreshold: 1,
			segmentSize:    segSize,
			slowGrace:      time.Second,
			slowWindow:     time.Second,
			headerTimeout:  5 * time.Second,
			failoverBudget: 10 * time.Second,
		}
	}

	// Enable Range resumption across candidates by using concurrency=2 while capping server?
	// Instead, use downloadPullArchiveAccelerated directly with concurrency=2 and deterministic failure
	// on segment 2: first segment is guaranteed done before workers start.
	u1, _ := url.Parse(srv.URL + "/first.gz")
	u2, _ := url.Parse(srv.URL + "/second.gz")
	cfg := pullAccelConfig{
		concurrency:    2,
		proxyMode:      pullRouteAuto,
		minBytesPerSec: 0,
		rangeThreshold: 1,
		segmentSize:    segSize,
		slowGrace:      time.Second,
		slowWindow:     time.Second,
		headerTimeout:  5 * time.Second,
		failoverBudget: 10 * time.Second,
	}
	dest := t.TempDir() + "/out.gz"
	if err := downloadPullArchiveAccelerated(context.Background(), []*url.URL{u1, u2}, dest, int64(len(gz)), gzSHA, cfg, nil); err != nil {
		t.Fatalf("downloadPullArchiveAccelerated: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(firstRanges) < 2 {
		t.Fatalf("expected first source to serve seg 0 and fail later, got %v", firstRanges)
	}
	firstSeg := fmt.Sprintf("bytes=0-%d", segSize-1)
	if slices.Contains(secondRanges, firstSeg) {
		t.Fatalf("second source re-downloaded already completed segment %s (got %v)", firstSeg, secondRanges)
	}
	_ = m
	_ = rawSHA
}

func TestPullMixedSourceCorruptionRetriesCleanly(t *testing.T) {
	raw := bytes.Repeat([]byte("mixed-source-payload-"), 256)
	gz, gzSHA, _ := pullGzipFixture(t, raw)
	segSize := int64(max(len(gz)/4, 1))

	var mu sync.Mutex
	var firstCount int
	var secondSawSeg0 bool

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, end, ok := parseRangeHeader(r.Header.Get("Range"), len(gz))
		if !ok {
			http.Error(w, "need range", http.StatusBadRequest)
			return
		}
		mu.Lock()
		if r.URL.Path == "/poison.gz" {
			firstCount++
			fail := firstCount > 1
			mu.Unlock()
			if fail {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			corrupt := append([]byte(nil), gz[start:end+1]...)
			corrupt[0] ^= 0xff
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(gz)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(corrupt)
			return
		}
		if start == 0 {
			secondSawSeg0 = true
		}
		mu.Unlock()
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(gz)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(gz[start : end+1])
	}))
	defer srv.Close()
	withPullTestSeams(t, srv)

	u1, _ := url.Parse(srv.URL + "/poison.gz")
	u2, _ := url.Parse(srv.URL + "/clean.gz")
	cfg := pullAccelConfig{
		concurrency:    2,
		proxyMode:      pullRouteAuto,
		minBytesPerSec: 0,
		rangeThreshold: 1,
		segmentSize:    segSize,
		slowGrace:      time.Second,
		slowWindow:     time.Second,
		headerTimeout:  5 * time.Second,
		failoverBudget: 10 * time.Second,
	}
	var logs []string
	dest := t.TempDir() + "/clean.gz"
	if err := downloadPullArchiveAccelerated(context.Background(), []*url.URL{u1, u2}, dest, int64(len(gz)), gzSHA, cfg, func(f string, a ...any) {
		logs = append(logs, fmt.Sprintf(f, a...))
	}); err != nil {
		t.Fatalf("expected clean single-source retry after mixed corruption, got %v", err)
	}
	mu.Lock()
	sawSeg0 := secondSawSeg0
	mu.Unlock()
	if !sawSeg0 {
		t.Fatal("expected clean retry to re-fetch segment 0 from good source")
	}
	sawRetryLog := false
	for _, l := range logs {
		if strings.Contains(l, "retrying cleanly") {
			sawRetryLog = true
		}
	}
	if !sawRetryLog {
		t.Fatalf("expected clean retry log, got %v", logs)
	}
}

func TestPullLowSpeedBreakerSwitchesAndFailsFast(t *testing.T) {
	raw := bytes.Repeat([]byte("breaker-test-data-"), 512)
	gz, gzSHA, rawSHA := pullGzipFixture(t, raw)

	var slowHits, fastHits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow.gz", "/slow2.gz":
			slowHits.Add(1)
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			// Send the first byte immediately, then pace the stream at about 40 B/s.
			drip := time.NewTicker(25 * time.Millisecond)
			defer drip.Stop()
			for i := range gz {
				if i > 0 {
					select {
					case <-r.Context().Done():
						return
					case <-drip.C:
					}
				}
				_, err := w.Write(gz[i : i+1])
				if err != nil {
					return
				}
				if fl != nil {
					fl.Flush()
				}
			}
		case "/fast.gz":
			fastHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(gz)
		}
	}))
	defer srv.Close()
	withPullTestSeams(t, srv)

	fastCfg := func() pullAccelConfig {
		return pullAccelConfig{
			concurrency:    1,
			proxyMode:      pullRouteAuto,
			minBytesPerSec: 100 << 10, // 100 KiB/s
			rangeThreshold: defaultPullRangeThreshold,
			segmentSize:    defaultPullSegmentSize,
			slowGrace:      40 * time.Millisecond,
			slowWindow:     120 * time.Millisecond,
			headerTimeout:  2 * time.Second,
			failoverBudget: 5 * time.Second,
		}
	}
	pullLoadConfig = fastCfg

	t.Run("switches-to-fast-candidate", func(t *testing.T) {
		m, _, _ := testManager(t)
		start := time.Now()
		res, err := m.Pull(context.Background(), proto.NodeUpdatePullParams{
			Version:      "next",
			URLs:         []string{srv.URL + "/slow.gz", srv.URL + "/fast.gz"},
			Size:         int64(len(gz)),
			SHA256:       gzSHA,
			BinarySHA256: rawSHA,
		})
		if err != nil {
			t.Fatalf("Pull(breaker switch): %v", err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("breaker took too long: %s", elapsed)
		}
		if slowHits.Load() < 1 || fastHits.Load() != 1 {
			t.Fatalf("hits slow=%d fast=%d", slowHits.Load(), fastHits.Load())
		}
		_ = m.Abort(string(res.ID))
	})

	t.Run("all-slow-fails-fast-for-hub-fallback", func(t *testing.T) {
		m, _, _ := testManager(t)
		start := time.Now()
		_, err := m.Pull(context.Background(), proto.NodeUpdatePullParams{
			Version:      "next",
			URLs:         []string{srv.URL + "/slow.gz", srv.URL + "/slow2.gz"},
			Size:         int64(len(gz)),
			SHA256:       gzSHA,
			BinarySHA256: rawSHA,
		})
		if err == nil || !errors.Is(err, errPullTooSlow) {
			t.Fatalf("expected errPullTooSlow, got %v", err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("all-slow pull took too long: %s", elapsed)
		}
		if m.upload != nil || m.pulling {
			t.Fatalf("dirty state after failed pull: upload=%v pulling=%v", m.upload != nil, m.pulling)
		}
		if left := pullFiles(t, m.exe); len(left) != 0 {
			t.Fatalf("leftover files: %v", left)
		}
	})
}

func TestPullMirrorAutoTriesDirectBeforeProxy(t *testing.T) {
	raw := bytes.Repeat([]byte("mirror-direct-first-"), 128)
	gz, gzSHA, rawSHA := pullGzipFixture(t, raw)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(gz)
	}))
	defer srv.Close()
	withPullTestSeams(t, srv)

	proxyURL, _ := url.Parse("http://proxy.example.internal:3128")
	pullProxyFromEnv = func(*http.Request) (*url.URL, error) { return proxyURL, nil }

	var routes []pullRoute
	pullHTTPClientForRoute = func(route pullRoute, idle time.Duration) *http.Client {
		routes = append(routes, route)
		cp := *srv.Client()
		cp.CheckRedirect = checkPullRedirect
		return &cp
	}
	pullLoadConfig = func() pullAccelConfig {
		return pullAccelConfig{
			mirrors:        []string{srv.URL + "/"},
			concurrency:    1,
			proxyMode:      pullRouteAuto,
			minBytesPerSec: 0,
			rangeThreshold: defaultPullRangeThreshold,
			segmentSize:    defaultPullSegmentSize,
			slowGrace:      time.Second,
			slowWindow:     time.Second,
			headerTimeout:  5 * time.Second,
			failoverBudget: 10 * time.Second,
		}
	}

	m, _, _ := testManager(t)
	res, err := m.Pull(context.Background(), proto.NodeUpdatePullParams{
		Version:      "next",
		URLs:         []string{"https://github.com/example/app/releases/download/v1.0.0/personad.gz"},
		Size:         int64(len(gz)),
		SHA256:       gzSHA,
		BinarySHA256: rawSHA,
	})
	if err != nil {
		t.Fatalf("Pull(mirror direct-first): %v", err)
	}
	if len(routes) == 0 || routes[0] != pullRouteDirect {
		t.Fatalf("first attempted route for mirror = %v, want [direct ...]", routes)
	}
	_ = m.Abort(string(res.ID))
}
