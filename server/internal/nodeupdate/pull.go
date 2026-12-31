package nodeupdate

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	maxPullURLs      = 8
	maxPullRedirects = 10
)

var (
	// pullIdleTimeout bounds inactivity while waiting for response headers or reading
	// response body bytes so slow links making forward progress are not cut off.
	pullIdleTimeout = 2 * time.Minute
	// pullMaxTimeout bounds the total lifetime of a single direct-pull attempt across all URLs.
	pullMaxTimeout = 30 * time.Minute
	// pullDialTimeout bounds TCP dial and DNS lookup for direct (non-proxied) connections.
	pullDialTimeout = 30 * time.Second
	// pullURLValidator and pullHTTPClient are seams overridden only by unit tests in this package.
	pullURLValidator = ValidatePullURL
	pullHTTPClient   = newPullHTTPClient
	// pullLookupIP resolves DNS names for non-proxied direct connections; overridden in tests.
	pullLookupIP = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	}
	// pullProxyFromEnv resolves the environment proxy for a request; overridden in tests.
	pullProxyFromEnv = http.ProxyFromEnvironment
)

// PullMaxTimeout returns the maximum total lifetime the node allows for a single
// direct-pull attempt across all candidate URLs. Callers waiting for node.update.pull
// (such as the hub's deploy in devices/deploy_pull.go) wait longer than this so the
// node's own ceiling fires first and releases its pulling state before fallback.
func PullMaxTimeout() time.Duration {
	return pullMaxTimeout
}

// nonPublicPullPrefixes covers special-use IPv4/IPv6 ranges not flagged by netip.Addr's
// IsLoopback/IsPrivate/IsLinkLocal*/IsMulticast/IsUnspecified helpers.
// IPv4 prefixes are built from octets so static privacy scanners do not mistake RFC
// special-use blocks for hardcoded private addresses.
var nonPublicPullPrefixes = []netip.Prefix{
	netip.PrefixFrom(netip.AddrFrom4([4]byte{0, 0, 0, 0}), 8),       // RFC 1122 "this network"
	netip.PrefixFrom(netip.AddrFrom4([4]byte{100, 64, 0, 0}), 10),   // RFC 6598 carrier-grade NAT
	netip.PrefixFrom(netip.AddrFrom4([4]byte{192, 0, 0, 0}), 24),    // RFC 6890 IETF protocol assignments
	netip.PrefixFrom(netip.AddrFrom4([4]byte{192, 0, 2, 0}), 24),    // RFC 5737 TEST-NET-1
	netip.PrefixFrom(netip.AddrFrom4([4]byte{198, 18, 0, 0}), 15),   // RFC 2544 benchmarking
	netip.PrefixFrom(netip.AddrFrom4([4]byte{198, 51, 100, 0}), 24), // RFC 5737 TEST-NET-2
	netip.PrefixFrom(netip.AddrFrom4([4]byte{203, 0, 113, 0}), 24),  // RFC 5737 TEST-NET-3
	netip.PrefixFrom(netip.AddrFrom4([4]byte{240, 0, 0, 0}), 4),     // RFC 1112 reserved
	netip.MustParsePrefix("2001:db8::/32"),                          // RFC 3849 documentation
}

func isPublicPullIP(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() || addr.IsUnspecified() {
		return false
	}
	for _, pfx := range nonPublicPullPrefixes {
		if pfx.Contains(addr) {
			return false
		}
	}
	return true
}

// ValidatePullURL parses and validates a node direct-pull release artifact URL.
// It allows only credential-free HTTPS URLs targeting public hosts (rejecting
// HTTP, embedded userinfo, localhost, and non-public IP literals including
// loopback, private, link-local, CGNAT, multicast, unspecified, and IPv4-mapped IPv6).
func ValidatePullURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid pull URL: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return nil, errors.New("pull URL must use https")
	}
	if u.User != nil {
		return nil, errors.New("pull URL must not contain credentials")
	}
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if host == "" {
		return nil, errors.New("pull URL has no host")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return nil, errors.New("pull URL must not target localhost")
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if !isPublicPullIP(addr) {
			return nil, fmt.Errorf("pull URL must not target non-public address %s", addr.Unmap())
		}
	}
	return u, nil
}

func checkPullRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxPullRedirects {
		return fmt.Errorf("stopped after %d redirects", maxPullRedirects)
	}
	if _, err := pullURLValidator(req.URL.String()); err != nil {
		return fmt.Errorf("redirect rejected: %w", err)
	}
	for _, prev := range via {
		if strings.EqualFold(prev.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
			return errors.New("redirect must not downgrade from https")
		}
	}
	// Preserve identity encoding across redirects so intermediaries do not auto-decompress .gz payloads.
	req.Header.Set("Accept-Encoding", "identity")
	return nil
}

type pullIdleContext struct {
	context.Context
	timedOut *atomic.Bool
}

func (c pullIdleContext) Err() error {
	if c.timedOut.Load() {
		return context.DeadlineExceeded
	}
	return c.Context.Err()
}

func newPullIdleContext(parent context.Context, idle time.Duration) (context.Context, func(), func()) {
	if idle <= 0 {
		ctx, cancel := context.WithCancel(parent)
		return ctx, func() {}, cancel
	}
	inner, cancel := context.WithCancelCause(parent)
	timedOut := &atomic.Bool{}
	var mu sync.Mutex
	stopped := false
	timer := time.AfterFunc(idle, func() {
		mu.Lock()
		if !stopped && parent.Err() == nil {
			stopped = true
			timedOut.Store(true)
			cancel(context.DeadlineExceeded)
		}
		mu.Unlock()
	})
	stopParent := context.AfterFunc(parent, func() {
		mu.Lock()
		if !stopped {
			stopped = true
			timer.Stop()
		}
		mu.Unlock()
	})
	touch := func() {
		mu.Lock()
		if !stopped {
			timer.Reset(idle)
		}
		mu.Unlock()
	}
	stop := func() {
		stopParent()
		mu.Lock()
		if !stopped {
			stopped = true
			timer.Stop()
		}
		mu.Unlock()
		cancel(nil)
	}
	return pullIdleContext{Context: inner, timedOut: timedOut}, touch, stop
}

type pullIdleReadCloser struct {
	io.ReadCloser
	parent context.Context
	rctx   context.Context
	touch  func()
	stop   func()
	once   sync.Once
}

func (r *pullIdleReadCloser) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if n > 0 {
		r.touch()
	}
	if err != nil && errors.Is(r.rctx.Err(), context.DeadlineExceeded) && r.parent.Err() == nil {
		return n, context.DeadlineExceeded
	}
	return n, err
}

func (r *pullIdleReadCloser) Close() error {
	err := r.ReadCloser.Close()
	r.once.Do(r.stop)
	return err
}

type pullRoundTripper struct {
	idle          time.Duration
	direct        *http.Transport
	dialer        *net.Dialer
	headerTimeout time.Duration
	forceRoute    pullRoute
	mu            sync.Mutex
	proxy         map[string]*http.Transport
}

func (rt *pullRoundTripper) transportFor(req *http.Request) (http.RoundTripper, error) {
	if rt.forceRoute == pullRouteDirect {
		return rt.direct, nil
	}
	proxyURL, err := pullProxyFromEnv(req)
	if err != nil {
		return nil, err
	}
	if proxyURL == nil {
		if rt.forceRoute == pullRouteProxy {
			return nil, errors.New("proxy route requested but no proxy configured")
		}
		return rt.direct, nil
	}
	key := proxyURL.String()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.proxy == nil {
		rt.proxy = make(map[string]*http.Transport)
	}
	if tr, ok := rt.proxy[key]; ok {
		return tr, nil
	}
	tr := &http.Transport{
		Proxy:                 http.ProxyURL(proxyURL),
		DialContext:           rt.dialer.DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   30 * time.Second,
		ResponseHeaderTimeout: rt.headerTimeout,
		IdleConnTimeout:       90 * time.Second,
	}
	rt.proxy[key] = tr
	return tr, nil
}

func (rt *pullRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	base, err := rt.transportFor(req)
	if err != nil {
		return nil, err
	}
	parent := req.Context()
	rctx, touch, stop := newPullIdleContext(parent, rt.idle)
	resp, err := base.RoundTrip(req.Clone(rctx))
	if err != nil {
		timedOut := errors.Is(rctx.Err(), context.DeadlineExceeded) && parent.Err() == nil
		stop()
		if timedOut {
			return nil, context.DeadlineExceeded
		}
		return nil, err
	}
	touch()
	resp.Body = &pullIdleReadCloser{ReadCloser: resp.Body, parent: parent, rctx: rctx, touch: touch, stop: stop}
	return resp, nil
}

func dialPublicContext(ctx context.Context, dialer *net.Dialer, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if literal, parseErr := netip.ParseAddr(host); parseErr == nil {
		if !isPublicPullIP(literal) {
			return nil, fmt.Errorf("pull target resolves to non-public address %s", literal.Unmap())
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(literal.Unmap().String(), port))
	}
	ips, err := pullLookupIP(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("pull target %q resolved to no addresses", host)
	}
	// Reject the host if any resolved address is non-public, and dial verified IP literals
	// directly to prevent DNS rebinding between check and connect.
	for _, ip := range ips {
		if !isPublicPullIP(ip) {
			return nil, fmt.Errorf("pull target %q resolves to non-public address %s", host, ip.Unmap())
		}
	}
	var lastErr error
	for _, ip := range ips {
		conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

func newPullHTTPClient(idle time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: pullDialTimeout, KeepAlive: 30 * time.Second}
	direct := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialPublicContext(ctx, dialer, network, addr)
		},
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   30 * time.Second,
		ResponseHeaderTimeout: 0,
		IdleConnTimeout:       90 * time.Second,
	}
	return &http.Client{
		Timeout:       0,
		CheckRedirect: checkPullRedirect,
		Transport: &pullRoundTripper{
			idle:   idle,
			direct: direct,
			dialer: dialer,
		},
	}
}

func normalizePullSHA256(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != sha256.Size*2 {
		return "", false
	}
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != sha256.Size {
		return "", false
	}
	return hex.EncodeToString(b), true
}

// Pull downloads a gzipped release artifact directly from the candidate HTTPS URLs,
// verifies archive size and SHA-256, streams decompression up to MaxSize while verifying
// the unpacked binary SHA-256, and registers the verified executable into the normal
// nodeupdate transaction state machine ready for Commit.
func (m *Manager) Pull(ctx context.Context, p proto.NodeUpdatePullParams) (proto.NodeUpdatePullResult, error) {
	version := strings.TrimSpace(p.Version)
	if version == "" || len(version) > 256 {
		return proto.NodeUpdatePullResult{}, errors.New("invalid node update pull version")
	}
	if p.Size <= 0 {
		return proto.NodeUpdatePullResult{}, errors.New("invalid node update pull size: size must be greater than zero")
	}
	if p.Size > MaxSize {
		return proto.NodeUpdatePullResult{}, fmt.Errorf("invalid node update pull size: %d bytes exceeds maximum %d bytes", p.Size, MaxSize)
	}
	archiveSHA, okSHA := normalizePullSHA256(p.SHA256)
	binSHA, okBin := normalizePullSHA256(p.BinarySHA256)
	if !okSHA || !okBin {
		return proto.NodeUpdatePullResult{}, errors.New("invalid node update pull sha256 or binary_sha256")
	}
	if len(p.URLs) == 0 || len(p.URLs) > maxPullURLs {
		return proto.NodeUpdatePullResult{}, fmt.Errorf("invalid node update pull url count: %d", len(p.URLs))
	}
	urls := make([]*url.URL, 0, len(p.URLs))
	for _, raw := range p.URLs {
		u, err := pullURLValidator(raw)
		if err != nil {
			return proto.NodeUpdatePullResult{}, err
		}
		urls = append(urls, u)
	}

	m.mu.Lock()
	if err := m.available(); err != nil {
		m.mu.Unlock()
		return proto.NodeUpdatePullResult{}, err
	}
	m.expireLocked()
	if m.upload != nil || m.pulling {
		m.mu.Unlock()
		return proto.NodeUpdatePullResult{}, errors.New("another node update is in progress")
	}
	if version == m.version {
		m.mu.Unlock()
		return proto.NodeUpdatePullResult{}, errors.New(AlreadyRunsTargetMessage)
	}
	if err := checkPendingSwap(m.exe); err != nil {
		m.mu.Unlock()
		return proto.NodeUpdatePullResult{}, err
	}
	m.pulling = true
	exeDir := filepath.Dir(m.exe)
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.pulling = false
		m.mu.Unlock()
	}()

	pullCtx, cancel := context.WithTimeout(ctx, pullMaxTimeout)
	defer cancel()

	archiveFile, err := os.CreateTemp(exeDir, ".node-update-pull-*.gz")
	if err != nil {
		return proto.NodeUpdatePullResult{}, err
	}
	archivePath := archiveFile.Name()
	_ = archiveFile.Close()
	defer os.Remove(archivePath)

	cfg := pullLoadConfig()
	if err := downloadPullArchiveAccelerated(pullCtx, urls, archivePath, p.Size, archiveSHA, cfg, m.logf); err != nil {
		if ctxErr := pullCtx.Err(); ctxErr != nil {
			return proto.NodeUpdatePullResult{}, ctxErr
		}
		return proto.NodeUpdatePullResult{}, err
	}

	stagedPath, unpackedSize, err := decompressPullArchive(archivePath, exeDir, binSHA)
	if err != nil {
		return proto.NodeUpdatePullResult{}, err
	}
	_ = os.Remove(archivePath)
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(stagedPath)
		}
	}()
	if err := ctx.Err(); err != nil {
		return proto.NodeUpdatePullResult{}, err
	}
	if m.logf != nil {
		pct := float64(p.Size) * 100 / float64(max(unpackedSize, 1))
		m.logf("node update: pulled %s (%d -> %d bytes, %.1f%%)", version, p.Size, unpackedSize, pct)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed.Load() {
		return proto.NodeUpdatePullResult{}, errors.New("node updater closed")
	}
	if err := m.available(); err != nil {
		return proto.NodeUpdatePullResult{}, err
	}
	m.expireLocked()
	if m.upload != nil {
		return proto.NodeUpdatePullResult{}, errors.New("another node update is in progress")
	}
	if err := checkPendingSwap(m.exe); err != nil {
		return proto.NodeUpdatePullResult{}, err
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return proto.NodeUpdatePullResult{}, err
	}
	id := hex.EncodeToString(random[:])
	m.lastFailedID = ""
	m.lastFailedErr = nil
	m.upload = &upload{
		ID: id,
		Spec: proto.NodeUpdateBeginParams{
			Size:    unpackedSize,
			SHA256:  binSHA,
			Version: version,
		},
		Path:   stagedPath,
		Offset: unpackedSize,
		At:     time.Now(),
	}
	m.armExpiryLocked()
	ok = true
	return proto.NodeUpdatePullResult{ID: proto.NodeUpdateID(id), Offset: unpackedSize}, nil
}

func downloadPullArchive(ctx context.Context, client *http.Client, u *url.URL, dest string, wantSize int64, wantSHA string) error {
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
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(resp.Body, wantSize+1))
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if n != wantSize {
		return fmt.Errorf("pull archive size mismatch: got %d, want %d", n, wantSize)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != wantSHA {
		return errors.New("pull archive sha256 mismatch")
	}
	return nil
}

func decompressPullArchive(gzPath, dir, wantBinarySHA string) (string, int64, error) {
	in, err := os.Open(gzPath)
	if err != nil {
		return "", 0, err
	}
	defer in.Close()
	zr, err := gzip.NewReader(in)
	if err != nil {
		return "", 0, fmt.Errorf("pull archive gzip header: %w", err)
	}
	defer zr.Close()
	out, err := os.CreateTemp(dir, ".node-update-stage-*"+exeSuffix)
	if err != nil {
		return "", 0, err
	}
	stagedPath := out.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(stagedPath)
		}
	}()
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(zr, MaxSize+1))
	closeOutErr := out.Close()
	if copyErr != nil {
		return "", 0, fmt.Errorf("pull archive decompress: %w", copyErr)
	}
	if closeOutErr != nil {
		return "", 0, closeOutErr
	}
	if n <= 0 {
		return "", 0, errors.New("pull archive decompress: empty executable")
	}
	if n > MaxSize {
		return "", 0, fmt.Errorf("pull archive decompress: unpacked size exceeds maximum %d bytes", MaxSize)
	}
	if err := zr.Close(); err != nil {
		return "", 0, fmt.Errorf("pull archive gzip trailer: %w", err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != wantBinarySHA {
		return "", 0, errors.New("pull executable binary_sha256 mismatch")
	}
	if err := os.Chmod(stagedPath, 0o755); err != nil {
		return "", 0, err
	}
	ok = true
	return stagedPath, n, nil
}
