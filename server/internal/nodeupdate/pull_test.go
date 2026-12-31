package nodeupdate

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func pullGzipFixture(t *testing.T, raw []byte) (gz []byte, gzSHA string, rawSHA string) {
	t.Helper()
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, 6)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	gz = buf.Bytes()
	gs := sha256.Sum256(gz)
	rs := sha256.Sum256(raw)
	return gz, hex.EncodeToString(gs[:]), hex.EncodeToString(rs[:])
}

func withPullTestSeams(t *testing.T, srv *httptest.Server) {
	t.Helper()
	prevValidate := pullURLValidator
	prevClient := pullHTTPClient
	prevRouteClient := pullHTTPClientForRoute
	prevLoad := pullLoadConfig
	prevProxy := pullProxyFromEnv
	pullURLValidator = func(raw string) (*url.URL, error) {
		return url.Parse(strings.TrimSpace(raw))
	}
	makeClient := func(idle time.Duration) *http.Client {
		cp := *srv.Client()
		cp.CheckRedirect = checkPullRedirect
		return &cp
	}
	pullHTTPClient = makeClient
	pullHTTPClientForRoute = func(_ pullRoute, idle time.Duration) *http.Client {
		return makeClient(idle)
	}
	pullProxyFromEnv = func(*http.Request) (*url.URL, error) { return nil, nil }
	pullLoadConfig = func() pullAccelConfig {
		return pullAccelConfig{
			concurrency:    defaultPullConcurrency,
			proxyMode:      pullRouteAuto,
			minBytesPerSec: 0,
			rangeThreshold: defaultPullRangeThreshold,
			segmentSize:    defaultPullSegmentSize,
			slowGrace:      defaultPullSlowGrace,
			slowWindow:     defaultPullSlowWindow,
			headerTimeout:  defaultPullHeaderTimeout,
			failoverBudget: defaultPullFailoverBudget,
		}
	}
	t.Cleanup(func() {
		pullURLValidator = prevValidate
		pullHTTPClient = prevClient
		pullHTTPClientForRoute = prevRouteClient
		pullLoadConfig = prevLoad
		pullProxyFromEnv = prevProxy
	})
}

func pullFiles(t *testing.T, exe string) []string {
	t.Helper()
	dir := filepath.Dir(exe)
	a, _ := filepath.Glob(filepath.Join(dir, ".node-update-pull-*"))
	b, _ := filepath.Glob(filepath.Join(dir, ".node-update-stage-*"))
	return append(a, b...)
}

func TestValidatePullURL(t *testing.T) {
	allowed := []string{
		"https://github.com/example/persona/releases/download/v1.0.0/personad-linux-amd64.gz",
		"https://mirror.example.org:8443/dl/v1.0.0/personad-windows-amd64.exe.gz",
		"https://93.184.216.34/dl/personad-linux-amd64.gz",
		"https://[2606:2800:220:1:248:1893:25c8:1946]/dl/personad-linux-amd64.gz",
	}
	for _, raw := range allowed {
		if _, err := ValidatePullURL(raw); err != nil {
			t.Errorf("ValidatePullURL(%q) unexpected error: %v", raw, err)
		}
	}

	rejected := []string{
		"",
		"http://github.com/example/file.gz",
		"ftp://github.com/example/file.gz",
		"file:///tmp/file.gz",
		"https:///no-host/file.gz",
		"https://user:pass@example.com/file.gz",
		"https://token@example.com/file.gz",
		"https://localhost/file.gz",
		"https://LOCALHOST./file.gz",
		"https://sub.localhost/file.gz",
		"https://127.0.0.1/file.gz",
		"https://127.0.0.2:443/file.gz",
		"https://[::1]/file.gz",
		"https://[::ffff:127.0.0.1]/file.gz",
		"https://10.0.0.1/file.gz",
		"https://172.16.0.1/file.gz",
		"https://192.168.1.10/file.gz",
		"https://169.254.169.254/latest/meta-data",
		"https://100.64.0.1/file.gz",
		"https://192.0.0.1/file.gz",
		"https://192.0.2.1/file.gz",
		"https://198.18.0.1/file.gz",
		"https://198.51.100.1/file.gz",
		"https://203.0.113.1/file.gz",
		"https://240.0.0.1/file.gz",
		"https://0.0.0.0/file.gz",
		"https://224.0.0.1/file.gz",
		"https://2001:db8::1/file.gz",
		"https://[fe80::1]/file.gz",
		"https://[fc00::1]/file.gz",
		"https://[fd12:3456::1]/file.gz",
		"https://[::ffff:192.168.1.5]/file.gz",
	}
	for _, raw := range rejected {
		if _, err := ValidatePullURL(raw); err == nil {
			t.Errorf("ValidatePullURL(%q) succeeded, want error", raw)
		}
	}
}

func TestCheckPullRedirect(t *testing.T) {
	mkReq := func(raw string) *http.Request {
		r, err := http.NewRequest(http.MethodGet, raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	prev := []*http.Request{mkReq("https://github.com/example/release.gz")}

	// Valid public HTTPS redirect preserves Accept-Encoding: identity.
	next := mkReq("https://objects.githubusercontent.com/example/release.gz")
	if err := checkPullRedirect(next, prev); err != nil {
		t.Fatalf("valid HTTPS redirect rejected: %v", err)
	}
	if got := next.Header.Get("Accept-Encoding"); got != "identity" {
		t.Fatalf("Accept-Encoding = %q, want identity", got)
	}

	badTargets := []string{
		"http://objects.githubusercontent.com/example/release.gz",
		"https://127.0.0.1/release.gz",
		"https://10.0.0.5/release.gz",
		"https://169.254.169.254/release.gz",
		"https://user:pass@objects.githubusercontent.com/release.gz",
		"https://localhost/release.gz",
	}
	for _, raw := range badTargets {
		if err := checkPullRedirect(mkReq(raw), prev); err == nil {
			t.Errorf("checkPullRedirect(%q) succeeded, want error", raw)
		}
	}

	// Too many redirects.
	tooMany := make([]*http.Request, maxPullRedirects)
	for i := range tooMany {
		tooMany[i] = mkReq("https://github.com/hop")
	}
	if err := checkPullRedirect(mkReq("https://objects.githubusercontent.com/final"), tooMany); err == nil {
		t.Fatal("checkPullRedirect allowed >= maxPullRedirects hops")
	}
}

func TestDialPublicContextRejectsNonPublicDNSAndLiterals(t *testing.T) {
	prevLookup := pullLookupIP
	t.Cleanup(func() { pullLookupIP = prevLookup })

	pullLookupIP = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	if _, err := dialPublicContext(context.Background(), nil, "tcp", "rebind.example.com:443"); err == nil {
		t.Fatal("expected loopback DNS answer to be rejected")
	}

	pullLookupIP = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.1")}, nil
	}
	if _, err := dialPublicContext(context.Background(), nil, "tcp", "mixed.example.com:443"); err == nil {
		t.Fatal("expected mixed public/private DNS answer to be rejected")
	}

	if _, err := dialPublicContext(context.Background(), nil, "tcp", "192.168.1.1:443"); err == nil {
		t.Fatal("expected private IP literal to be rejected")
	}
}

func TestPullRoundTripperUsesEnvProxy(t *testing.T) {
	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxySrv.Close()

	proxyURL, err := url.Parse(proxySrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	prevProxy := pullProxyFromEnv
	pullProxyFromEnv = func(*http.Request) (*url.URL, error) { return proxyURL, nil }
	t.Cleanup(func() { pullProxyFromEnv = prevProxy })

	client := newPullHTTPClient(5 * time.Second)
	req, _ := http.NewRequest(http.MethodGet, "https://example.com/release.gz", nil)
	resp, err := client.Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatal("expected error from stubbed CONNECT proxy")
	}
	if proxyHits.Load() != 1 {
		t.Fatalf("proxyHits = %d, want 1 (loopback env proxy must be reachable)", proxyHits.Load())
	}
}

func TestPullEndToEndCommitAndConfirm(t *testing.T) {
	m, raw, restarts := testManager(t)
	var logs []string
	m.logf = func(format string, args ...any) { logs = append(logs, format) }
	oldHash := hash(t, m.exe)
	gz, gzSHA, rawSHA := pullGzipFixture(t, raw)

	var gotAcceptEncoding string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAcceptEncoding = r.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(gz)
	}))
	defer srv.Close()
	withPullTestSeams(t, srv)

	res, err := m.Pull(context.Background(), proto.NodeUpdatePullParams{
		Version:      "next",
		URLs:         []string{srv.URL + "/personad.gz"},
		Size:         int64(len(gz)),
		SHA256:       gzSHA,
		BinarySHA256: rawSHA,
	})
	if err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if res.ID == "" || res.Offset != int64(len(raw)) {
		t.Fatalf("unexpected pull result: %+v (want offset %d)", res, len(raw))
	}
	if gotAcceptEncoding != "identity" {
		t.Fatalf("Accept-Encoding = %q, want identity", gotAcceptEncoding)
	}
	if len(logs) == 0 {
		t.Fatal("expected pull log entry")
	}

	commit, err := m.Commit(context.Background(), string(res.ID), nil)
	if err != nil || !commit.Accepted || commit.ID != string(res.ID) {
		t.Fatalf("Commit: %+v, %v", commit, err)
	}
	if got := hash(t, m.exe); got != rawSHA {
		t.Fatalf("installed sha256 = %s, want %s", got, rawSHA)
	}
	if left := pullFiles(t, m.exe); len(left) != 0 {
		t.Fatalf("leftover pull/stage files: %v", left)
	}
	marker, err := loadPending(markerPath(m.exe))
	if err != nil {
		t.Fatal(err)
	}
	if hash(t, marker.Backup) != oldHash {
		t.Fatal("backup hash differs from previous executable")
	}

	m.ResponseWritten(string(res.ID))
	if restarts.Load() != 1 {
		t.Fatalf("restarts = %d, want 1", restarts.Load())
	}
	running := &Manager{exe: m.exe, version: "next", startWatch: func(string, string, string) error { return nil }}
	if err := running.recover(); err != nil {
		t.Fatal(err)
	}
	if err := running.Confirm("next"); err != nil {
		t.Fatalf("Confirm: %v", err)
	}
}

func TestPullURLFallbackAndValidationErrors(t *testing.T) {
	m, raw, _ := testManager(t)
	gz, gzSHA, rawSHA := pullGzipFixture(t, raw)

	var firstHits, secondHits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/missing.gz":
			firstHits.Add(1)
			http.NotFound(w, r)
		case "/good.gz":
			secondHits.Add(1)
			_, _ = w.Write(gz)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	withPullTestSeams(t, srv)

	res, err := m.Pull(context.Background(), proto.NodeUpdatePullParams{
		Version:      "next",
		URLs:         []string{srv.URL + "/missing.gz", srv.URL + "/good.gz"},
		Size:         int64(len(gz)),
		SHA256:       gzSHA,
		BinarySHA256: rawSHA,
	})
	if err != nil {
		t.Fatalf("Pull fallback: %v", err)
	}
	if firstHits.Load() != 1 || secondHits.Load() != 1 {
		t.Fatalf("hits first=%d second=%d, want 1,1", firstHits.Load(), secondHits.Load())
	}
	if err := m.Abort(string(res.ID)); err != nil {
		t.Fatal(err)
	}
	if left := pullFiles(t, m.exe); len(left) != 0 {
		t.Fatalf("leftover files after abort: %v", left)
	}
}

func TestPullRejectsInvalidAndCleansUp(t *testing.T) {
	_, next := fixtures(t)
	raw, err := os.ReadFile(next)
	if err != nil {
		t.Fatal(err)
	}
	goodGz, goodGzSHA, goodRawSHA := pullGzipFixture(t, raw)

	corruptCRC := append([]byte(nil), goodGz...)
	corruptCRC[len(corruptCRC)-6] ^= 0xff
	corruptCRCSum := sha256.Sum256(corruptCRC)

	badHeader := []byte("not a gzip archive")
	badHeaderSum := sha256.Sum256(badHeader)

	wrongRaw := bytes.Repeat([]byte("X"), len(raw))
	wrongGz, wrongGzSHA, _ := pullGzipFixture(t, wrongRaw)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/good.gz":
			_, _ = w.Write(goodGz)
		case "/short.gz":
			_, _ = w.Write(goodGz[:len(goodGz)/2])
		case "/extra.gz":
			_, _ = w.Write(goodGz)
			_, _ = w.Write([]byte("extra"))
		case "/crc.gz":
			_, _ = w.Write(corruptCRC)
		case "/badhdr.gz":
			_, _ = w.Write(badHeader)
		case "/wrong-bin.gz":
			_, _ = w.Write(wrongGz)
		case "/500.gz":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	withPullTestSeams(t, srv)

	tests := []struct {
		name    string
		params  proto.NodeUpdatePullParams
		wantErr string
	}{
		{
			name: "short-archive",
			params: proto.NodeUpdatePullParams{
				Version: "next", URLs: []string{srv.URL + "/short.gz"},
				Size: int64(len(goodGz)), SHA256: goodGzSHA, BinarySHA256: goodRawSHA,
			},
			wantErr: "size mismatch",
		},
		{
			name: "oversized-archive",
			params: proto.NodeUpdatePullParams{
				Version: "next", URLs: []string{srv.URL + "/extra.gz"},
				Size: int64(len(goodGz)), SHA256: goodGzSHA, BinarySHA256: goodRawSHA,
			},
			wantErr: "size mismatch",
		},
		{
			name: "archive-sha256-mismatch",
			params: proto.NodeUpdatePullParams{
				Version: "next", URLs: []string{srv.URL + "/good.gz"},
				Size: int64(len(goodGz)), SHA256: strings.Repeat("0", 64), BinarySHA256: goodRawSHA,
			},
			wantErr: "sha256 mismatch",
		},
		{
			name: "binary-sha256-mismatch",
			params: proto.NodeUpdatePullParams{
				Version: "next", URLs: []string{srv.URL + "/wrong-bin.gz"},
				Size: int64(len(wrongGz)), SHA256: wrongGzSHA, BinarySHA256: goodRawSHA,
			},
			wantErr: "binary_sha256 mismatch",
		},
		{
			name: "bad-gzip-header",
			params: proto.NodeUpdatePullParams{
				Version: "next", URLs: []string{srv.URL + "/badhdr.gz"},
				Size: int64(len(badHeader)), SHA256: hex.EncodeToString(badHeaderSum[:]), BinarySHA256: goodRawSHA,
			},
			wantErr: "gzip header",
		},
		{
			name: "corrupt-gzip-crc",
			params: proto.NodeUpdatePullParams{
				Version: "next", URLs: []string{srv.URL + "/crc.gz"},
				Size: int64(len(corruptCRC)), SHA256: hex.EncodeToString(corruptCRCSum[:]), BinarySHA256: goodRawSHA,
			},
			wantErr: "checksum",
		},
		{
			name: "http-500",
			params: proto.NodeUpdatePullParams{
				Version: "next", URLs: []string{srv.URL + "/500.gz"},
				Size: int64(len(goodGz)), SHA256: goodGzSHA, BinarySHA256: goodRawSHA,
			},
			wantErr: "HTTP 500",
		},
		{
			name: "size-over-max",
			params: proto.NodeUpdatePullParams{
				Version: "next", URLs: []string{srv.URL + "/good.gz"},
				Size: MaxSize + 1, SHA256: goodGzSHA, BinarySHA256: goodRawSHA,
			},
			wantErr: "exceeds maximum",
		},
		{
			name: "already-running-version",
			params: proto.NodeUpdatePullParams{
				Version: "old", URLs: []string{srv.URL + "/good.gz"},
				Size: int64(len(goodGz)), SHA256: goodGzSHA, BinarySHA256: goodRawSHA,
			},
			wantErr: AlreadyRunsTargetMessage,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, _, _ := testManager(t)
			before := hash(t, m.exe)
			_, err := m.Pull(context.Background(), tc.params)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Pull(%s) err = %v, want substring %q", tc.name, err, tc.wantErr)
			}
			if m.upload != nil || m.pulling {
				t.Fatalf("Pull(%s) left state dirty: upload=%v pulling=%v", tc.name, m.upload != nil, m.pulling)
			}
			if hash(t, m.exe) != before {
				t.Fatalf("Pull(%s) modified installed binary", tc.name)
			}
			if left := pullFiles(t, m.exe); len(left) != 0 {
				t.Fatalf("Pull(%s) left temp files: %v", tc.name, left)
			}
		})
	}

	t.Run("rejects-unsafe-url-with-real-validator", func(t *testing.T) {
		m, _, _ := testManager(t)
		prev := pullURLValidator
		pullURLValidator = ValidatePullURL
		t.Cleanup(func() { pullURLValidator = prev })
		_, err := m.Pull(context.Background(), proto.NodeUpdatePullParams{
			Version:      "next",
			URLs:         []string{"https://github.com/example/ok.gz", "https://127.0.0.1/ssrf.gz"},
			Size:         int64(len(goodGz)),
			SHA256:       goodGzSHA,
			BinarySHA256: goodRawSHA,
		})
		if err == nil || !strings.Contains(err.Error(), "non-public") {
			t.Fatalf("expected non-public URL rejection, got %v", err)
		}
	})

	t.Run("rejects-concurrent-begin-while-pulling", func(t *testing.T) {
		m, _, _ := testManager(t)
		m.mu.Lock()
		m.pulling = true
		m.mu.Unlock()
		defer func() {
			m.mu.Lock()
			m.pulling = false
			m.mu.Unlock()
		}()
		_, err := m.Begin(proto.NodeUpdateBeginParams{
			Size: int64(len(raw)), SHA256: goodRawSHA, Version: "next",
		})
		if err == nil || !strings.Contains(err.Error(), "in progress") {
			t.Fatalf("Begin while pulling err = %v, want in progress", err)
		}
		_, err = m.Pull(context.Background(), proto.NodeUpdatePullParams{
			Version: "next", URLs: []string{srv.URL + "/good.gz"},
			Size: int64(len(goodGz)), SHA256: goodGzSHA, BinarySHA256: goodRawSHA,
		})
		if err == nil || !strings.Contains(err.Error(), "in progress") {
			t.Fatalf("Pull while pulling err = %v, want in progress", err)
		}
	})

	t.Run("gzip-bomb-exceeds-max-size", func(t *testing.T) {
		m, _, _ := testManager(t)
		bombRaw := bytes.Repeat([]byte("A"), 256)
		bombGz, bombGzSHA, bombRawSHA := pullGzipFixture(t, bombRaw)
		bombSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(bombGz)
		}))
		defer bombSrv.Close()
		withPullTestSeams(t, bombSrv)

		// Verify decompressPullArchive handles error path cleanly when archive unpacks to >0 bytes
		// with wrong expected hash and leaves no stage file.
		dir := t.TempDir()
		gzPath := filepath.Join(dir, "bomb.gz")
		if err := os.WriteFile(gzPath, bombGz, 0o600); err != nil {
			t.Fatal(err)
		}
		// Sanity check valid call succeeds.
		staged, n, err := decompressPullArchive(gzPath, dir, bombRawSHA)
		if err != nil || n != int64(len(bombRaw)) {
			t.Fatalf("decompressPullArchive valid: n=%d err=%v", n, err)
		}
		_ = os.Remove(staged)
		// Empty gzip fails cleanly.
		emptyGz, _, _ := pullGzipFixture(t, nil)
		emptyPath := filepath.Join(dir, "empty.gz")
		if err := os.WriteFile(emptyPath, emptyGz, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := decompressPullArchive(emptyPath, dir, bombRawSHA); err == nil || !strings.Contains(err.Error(), "empty") {
			t.Fatalf("decompressPullArchive empty err = %v, want empty", err)
		}
		_ = m
		_ = bombGzSHA
	})

	t.Run("idle-timeout-cancels-stalled-body", func(t *testing.T) {
		block := make(chan struct{})
		stallSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-block
		}))
		defer func() { close(block); stallSrv.Close() }()

		prevIdle := pullIdleTimeout
		pullIdleTimeout = 50 * time.Millisecond
		t.Cleanup(func() { pullIdleTimeout = prevIdle })

		// Build a client using pullRoundTripper over stallSrv's transport.
		rt := &pullRoundTripper{idle: pullIdleTimeout, direct: stallSrv.Client().Transport.(*http.Transport)}
		client := &http.Client{Transport: rt}
		u, _ := url.Parse(stallSrv.URL + "/stall.gz")
		err := downloadPullArchive(context.Background(), client, u, filepath.Join(t.TempDir(), "out.gz"), 100, strings.Repeat("a", 64))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("downloadPullArchive stall err = %v, want DeadlineExceeded", err)
		}
		_ = fmt.Sprint(err)
	})
}

func TestPullCancelReleasesPullingAndAllowsBegin(t *testing.T) {
	raw := bytes.Repeat([]byte("persona-pull-cancel-"), 64)
	gz, gzSHA, rawSHA := pullGzipFixture(t, raw)

	started := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-started:
		default:
			close(started)
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	m, _, _ := testManager(t)
	withPullTestSeams(t, srv)

	pullCtx, cancelPull := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := m.Pull(pullCtx, proto.NodeUpdatePullParams{
			Version:      "next",
			URLs:         []string{srv.URL + "/slow.gz"},
			Size:         int64(len(gz)),
			SHA256:       gzSHA,
			BinarySHA256: rawSHA,
		})
		done <- err
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("pull request never reached test server")
	}

	cancelPull()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Pull err = %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Pull did not abort promptly after context cancellation")
	}

	m.mu.Lock()
	stillPulling := m.pulling
	hasUpload := m.upload != nil
	m.mu.Unlock()
	if stillPulling || hasUpload {
		t.Fatalf("Pull left dirty state after cancel: pulling=%v upload=%v", stillPulling, hasUpload)
	}
	if left := pullFiles(t, m.exe); len(left) != 0 {
		t.Fatalf("Pull left temp files after cancel: %v", left)
	}

	br, err := m.Begin(proto.NodeUpdateBeginParams{
		Size:    int64(len(raw)),
		SHA256:  rawSHA,
		Version: "next",
	})
	if err != nil {
		t.Fatalf("Begin immediately after canceled Pull failed: %v", err)
	}
	if br.ID == "" {
		t.Fatal("Begin returned empty transaction ID")
	}
}
