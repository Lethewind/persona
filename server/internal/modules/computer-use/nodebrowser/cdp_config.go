package nodebrowser

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	envBrowserCDPURL   = "PERSONA_BROWSER_CDP_URL"
	envBrowserCDPPort  = "PERSONA_BROWSER_CDP_PORT"
	cdpBackendName     = "cdp"
	cdpVersionMaxBytes = 64 << 10
	cdpWSReadLimit     = 64 << 20
)

// browserOS selects the node browser driver (tests override it to exercise Linux CDP on macOS or vice versa).
var browserOS = runtime.GOOS

// cdpLookupIPAddr resolves a loopback hostname during dialing; tests replace it to exercise DNS-rebinding defenses.
var cdpLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
	return net.DefaultResolver.LookupIPAddr(ctx, host)
}

type cdpConfig struct {
	BaseURL string
	Host    string
	Port    int
}

// loadCDPConfig parses the explicit Linux loopback CDP configuration.
// Precedence: PERSONA_BROWSER_CDP_URL overrides PERSONA_BROWSER_CDP_PORT when non-empty.
// When neither variable is set (or both are whitespace-only), configured is false and no socket is ever opened.
func loadCDPConfig() (cfg cdpConfig, configured bool, err error) {
	rawURL := strings.TrimSpace(os.Getenv(envBrowserCDPURL))
	if rawURL != "" {
		cfg, err = parseLoopbackCDPURL(rawURL)
		return cfg, true, err
	}
	rawPort := strings.TrimSpace(os.Getenv(envBrowserCDPPort))
	if rawPort != "" {
		port, err := parseCDPPort(rawPort)
		if err != nil {
			return cdpConfig{}, true, fmt.Errorf("%s must be a TCP port between 1 and 65535: %w", envBrowserCDPPort, err)
		}
		return cdpConfig{
			BaseURL: "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
			Host:    "127.0.0.1",
			Port:    port,
		}, true, nil
	}
	return cdpConfig{}, false, nil
}

func parseCDPPort(raw string) (int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, errors.New("port is required")
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != s {
		return 0, fmt.Errorf("invalid port %q (must be 1..65535)", raw)
	}
	return n, nil
}

func isAllowedLoopbackHost(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

// parseLoopbackCDPURL enforces strict loopback-only HTTP discovery URLs:
// http://127.0.0.1:<port>, http://localhost:<port>, or http://[::1]:<port> only.
func parseLoopbackCDPURL(raw string) (cdpConfig, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return cdpConfig{}, errors.New("loopback CDP URL is empty")
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return cdpConfig{}, errors.New("loopback CDP URL must not contain whitespace")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return cdpConfig{}, fmt.Errorf("invalid loopback CDP URL: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "http") {
		return cdpConfig{}, fmt.Errorf("loopback CDP URL must use http:// (got %q)", u.Scheme)
	}
	if u.User != nil {
		return cdpConfig{}, errors.New("loopback CDP URL must not contain userinfo")
	}
	if u.Opaque != "" {
		return cdpConfig{}, errors.New("loopback CDP URL must include an explicit loopback host and port")
	}
	if u.Path != "" && u.Path != "/" {
		return cdpConfig{}, fmt.Errorf("loopback CDP URL must not include a path (%q)", u.Path)
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" || strings.ContainsAny(trimmed, "?#") {
		return cdpConfig{}, errors.New("loopback CDP URL must not include a query or fragment")
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		return cdpConfig{}, errors.New("loopback CDP URL requires an explicit host and port (http://127.0.0.1:<port>, http://localhost:<port>, or http://[::1]:<port>)")
	}
	port, err := parseCDPPort(portStr)
	if err != nil {
		return cdpConfig{}, fmt.Errorf("loopback CDP URL: %w", err)
	}
	host = strings.ToLower(host)
	if !isAllowedLoopbackHost(host) {
		return cdpConfig{}, fmt.Errorf("loopback CDP URL only allows 127.0.0.1, localhost, or [::1] (got %q)", host)
	}
	return cdpConfig{
		BaseURL: "http://" + net.JoinHostPort(host, strconv.Itoa(port)),
		Host:    host,
		Port:    port,
	}, nil
}

// validateLoopbackWSURL ensures a /json/version webSocketDebuggerUrl points strictly to a loopback ws:// endpoint
// under /devtools/, with no query, fragment, userinfo, whitespace, path traversal, or cross-port pivot.
// When expectedPort > 0, the WebSocket port must equal expectedPort.
func validateLoopbackWSURL(raw string, expectedPort int) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("CDP /json/version did not provide webSocketDebuggerUrl")
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return nil, errors.New("CDP webSocketDebuggerUrl must not contain whitespace")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid CDP webSocketDebuggerUrl: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "ws") {
		return nil, fmt.Errorf("CDP webSocketDebuggerUrl must use ws:// (got %q)", u.Scheme)
	}
	if u.User != nil || u.Opaque != "" {
		return nil, errors.New("CDP webSocketDebuggerUrl must not contain userinfo or opaque host")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" || strings.ContainsAny(trimmed, "?#") {
		return nil, errors.New("CDP webSocketDebuggerUrl must not include a query or fragment")
	}
	if !strings.HasPrefix(u.Path, "/devtools/") {
		return nil, fmt.Errorf("CDP webSocketDebuggerUrl path must start with /devtools/ (got %q)", u.Path)
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == ".." || seg == "." {
			return nil, errors.New("CDP webSocketDebuggerUrl path must not contain dot segments")
		}
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		return nil, errors.New("CDP webSocketDebuggerUrl must include an explicit loopback host and port")
	}
	port, err := parseCDPPort(portStr)
	if err != nil {
		return nil, fmt.Errorf("CDP webSocketDebuggerUrl: %w", err)
	}
	host = strings.ToLower(host)
	if !isAllowedLoopbackHost(host) {
		return nil, fmt.Errorf("CDP webSocketDebuggerUrl host must be loopback (got %q)", host)
	}
	if expectedPort > 0 && port != expectedPort {
		return nil, fmt.Errorf("CDP webSocketDebuggerUrl port %d does not match configured port %d", port, expectedPort)
	}
	u.Scheme = "ws"
	u.Host = net.JoinHostPort(host, strconv.Itoa(port))
	return u, nil
}

// dialLoopback resolves hostnames and enforces that EVERY resolved IP satisfies ip.IsLoopback() before dialing by
// literal IP, blocking SSRF, DNS rebinding, and /etc/hosts hijacking of localhost.
func dialLoopback(ctx context.Context, network, addr string) (net.Conn, error) {
	switch network {
	case "tcp", "tcp4", "tcp6":
	default:
		return nil, fmt.Errorf("loopback CDP only allows TCP connections (got %q)", network)
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("loopback CDP dial address %q: %w", addr, err)
	}
	port, err := parseCDPPort(portStr)
	if err != nil {
		return nil, fmt.Errorf("loopback CDP dial port: %w", err)
	}
	host = strings.ToLower(strings.TrimSpace(host))
	if !isAllowedLoopbackHost(host) {
		return nil, fmt.Errorf("refusing non-loopback CDP dial host %q", host)
	}
	portNorm := strconv.Itoa(port)
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}

	if ip := net.ParseIP(host); ip != nil {
		if !ip.IsLoopback() {
			return nil, fmt.Errorf("refusing non-loopback CDP IP %s", ip.String())
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), portNorm))
	}

	addrs, err := cdpLookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve loopback CDP host %q: %w", host, err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("loopback CDP host %q resolved to no addresses", host)
	}
	for _, a := range addrs {
		if a.IP == nil || !a.IP.IsLoopback() {
			return nil, fmt.Errorf("refusing loopback CDP host %q: resolved to non-loopback IP %v", host, a.IP)
		}
	}
	var lastErr error
	for _, a := range addrs {
		conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(a.IP.String(), portNorm))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

// newLoopbackHTTPClient returns an HTTP client pinned to loopback TCP with proxies and redirects disabled.
func newLoopbackHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialLoopback,
			ForceAttemptHTTP2:     false,
			MaxIdleConns:          4,
			IdleConnTimeout:       30 * time.Second,
			ResponseHeaderTimeout: 10 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("redirects are not allowed for loopback CDP")
		},
	}
}
