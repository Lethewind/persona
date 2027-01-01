package link

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/osproc"
)

const (
	standInSSHDirEnv = "PERSONA_TEST_STANDIN_SSH_DIR"
	standInSSHName   = "standin-ssh" // run under this name, this test binary keeps its files beside the name
)

func standInSSHDir() string {
	if filepath.Base(os.Args[0]) == standInSSHName {
		return filepath.Dir(os.Args[0])
	}
	return os.Getenv(standInSSHDirEnv)
}

func TestMain(m *testing.M) {
	if standInSSHDir() != "" && len(os.Args) > 2 && os.Args[1] == "-o" && os.Args[2] == "BatchMode=yes" {
		os.Exit(standInSSHMain(os.Args[1:]))
	}
	// A developer's own proxy must not carry these tests' dials (proxy_test.go sets one where it wants one).
	for _, name := range proxyEnv {
		_ = os.Unsetenv(name)
	}
	// Resolve the synthetic RFC 6761 test host directly to 127.0.0.1 so proxy tests never depend on external DNS.
	baseDial := (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext
	restoreDial := UseDialerForTesting(func(ctx context.Context, network, addr string) (net.Conn, error) {
		if host, port, err := net.SplitHostPort(addr); err == nil && host == proxyableTestHost {
			addr = net.JoinHostPort("127.0.0.1", port)
		}
		return baseDial(ctx, network, addr)
	})
	code := m.Run()
	restoreDial()
	os.Exit(code)
}

type standInRun struct {
	PID      int      `json:"pid"`
	Args     []string `json:"args"`
	Forward  string   `json:"forward"`
	Port     string   `json:"port"`
	Dest     string   `json:"dest"`
	BindBusy bool     `json:"bind_busy,omitempty"`
}

func isStandInBindBusy(err error) bool {
	if errors.Is(err, syscall.EADDRINUSE) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "address already in use") || strings.Contains(low, "only one usage of each socket address")
}

func standInSSHMain(args []string) int {
	dir := standInSSHDir()
	rec := standInRun{PID: os.Getpid(), Args: append([]string(nil), args...)}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-o":
			i++
		case "-L":
			if i+1 < len(args) {
				i++
				rec.Forward = args[i]
			}
		case "-p":
			if i+1 < len(args) {
				i++
				rec.Port = args[i]
			}
		case "--":
			if i+1 < len(args) {
				rec.Dest = args[i+1]
			}
			i = len(args)
		default:
			if !strings.HasPrefix(args[i], "-") && rec.Dest == "" {
				rec.Dest = args[i]
			}
		}
	}
	writeRun := func() {
		if b, err := json.Marshal(rec); err == nil {
			tmp := filepath.Join(dir, fmt.Sprintf(".run-%d-%d.tmp", time.Now().UnixNano(), rec.PID))
			final := filepath.Join(dir, fmt.Sprintf("run-%020d-%d.json", time.Now().UnixNano(), rec.PID))
			if os.WriteFile(tmp, b, 0o600) == nil {
				_ = os.Rename(tmp, final)
			}
		}
	}
	_, err := os.Stat(filepath.Join(dir, "abortive-close"))
	abortive := err == nil
	modeBytes, _ := os.ReadFile(filepath.Join(dir, "mode"))
	mode := strings.TrimSpace(string(modeBytes))
	if mode == "" {
		mode = "forward"
	}
	switch mode {
	case "bind_busy_once":
		marker := filepath.Join(dir, "bind-busy-fired")
		f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = f.Close()
			rec.BindBusy = true
			writeRun()
			localAddr, _, _ := splitForwardSpec(rec.Forward)
			fmt.Fprintf(os.Stderr, "bind [%s]: listen tcp %s: bind: address already in use\n", localAddr, localAddr)
			return 255
		}
	case "late_forward":
		writeRun()
		<-time.After(9 * time.Second) // model SSH authentication before the local forward binds
	case "auth_refused":
		writeRun()
		fmt.Fprintln(os.Stderr, "user@example.com: Permission denied (publickey).")
		return 255
	case "host_key":
		writeRun()
		fmt.Fprintln(os.Stderr, "Host key verification failed.")
		return 255
	case "ssh_unreachable":
		writeRun()
		fmt.Fprintln(os.Stderr, "ssh: connect to host example.com port 22: Operation timed out")
		return 255
	}
	localAddr, targetAddr, ok := splitForwardSpec(rec.Forward)
	if !ok {
		writeRun()
		fmt.Fprintf(os.Stderr, "Bad local forwarding specification '%s'\n", rec.Forward)
		return 255
	}
	ln, err := net.Listen("tcp", localAddr)
	if err != nil {
		rec.BindBusy = isStandInBindBusy(err)
		writeRun()
		fmt.Fprintf(os.Stderr, "bind [%s]: %v\n", localAddr, err)
		return 255
	}
	if mode != "late_forward" {
		writeRun()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return 0
			}
			return 255
		}
		switch mode {
		case "forward_refused":
			fmt.Fprintln(os.Stderr, "channel 2: open failed: administratively prohibited: open failed")
			_ = conn.Close()
		case "target_unreachable":
			fmt.Fprintln(os.Stderr, "channel 2: open failed: connect failed: Connection refused")
			_ = conn.Close()
		default:
			go pipeForwardConn(conn, targetAddr, abortive)
		}
	}
}

func TestFreeLoopbackAddrUsesDynamicRange(t *testing.T) {
	seen := make(map[string]struct{}, 8)
	for range 8 {
		addr, err := freeLoopbackAddr()
		requireNoError(t, err)
		host, portRaw, err := net.SplitHostPort(addr)
		requireNoError(t, err)
		requireEqual(t, host, "127.0.0.1")
		port, err := strconv.Atoi(portRaw)
		requireNoError(t, err)
		requireThat(t, port >= sshForwardPortMin && port <= sshForwardPortMax,
			"freeLoopbackAddr port = %d, want in [%d, %d]", port, sshForwardPortMin, sshForwardPortMax)
		seen[addr] = struct{}{}
	}
	requireThat(t, len(seen) > 1, "freeLoopbackAddr returned the same port on every probe: %v", seen)
}

func TestSSHTunnelRetriesLocalBindCollision(t *testing.T) {
	ssh := newSSHHarness(t)
	ssh.setMode("bind_busy_once")
	hub := newSSHTestHub(t, "")
	cfg := SSH{Server: "example.org", Target: hub.target}
	_, err := TestSSH(t.Context(), cfg, hub.pairingLink(hub.pin), nil, ssh.bin)
	requireNoError(t, err)
	all := ssh.allRuns()
	requireEqual(t, len(all), 2)
	requireThat(t, all[0].BindBusy, "first attempt should record bind_busy")
	requireThat(t, !all[1].BindBusy, "retry attempt should bind cleanly")
	requireEqual(t, len(ssh.runs()), 1)
	for _, run := range all {
		requireThat(t, !osproc.AliveMine(run.PID), "SSH process %d still alive after TestSSH", run.PID)
	}
}

func TestSSHDiagnosticWaitsForTheForward(t *testing.T) {
	ssh := newParallelSSHHarness(t)
	ssh.setMode("late_forward")
	hub := newSSHTestHub(t, "")
	cfg := SSH{Server: "example.org", Target: hub.target}
	expired := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		_, err := TestSSH(ctx, cfg, "", nil, ssh.bin)
		expired <- err
	}()
	_, err := TestSSH(t.Context(), cfg, hub.pairingLink(hub.pin), nil, ssh.bin)
	expiredErr := <-expired
	requireNoError(t, err)
	requireThat(t, errors.Is(expiredErr, context.DeadlineExceeded), "expired diagnostic: %v", expiredErr)
	runs := ssh.runs()
	requireEqual(t, len(runs), 2)
	for _, run := range runs {
		requireThat(t, !osproc.AliveMine(run.PID), "diagnostic left its SSH process running")
	}
}

func TestSSHDiagnosticTLSUsesRemainingDeadline(t *testing.T) {
	hub := newSSHTestHub(t, "")
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		tunnel := &sshTunnel{diagnosticDeadline: start.Add(15 * time.Second), stderr: &stderrCapture{}}
		<-time.After(4 * time.Second) // time already spent establishing the forward
		raw, peer := net.Pipe()
		defer raw.Close()
		defer peer.Close()
		server := make(chan error, 1)
		go func() {
			<-time.After(9 * time.Second)
			server <- tls.Server(peer, hub.srv.TLS).HandshakeContext(t.Context())
		}()
		client := tlsClient(pinnedTLSConfig(hub.pin), func(context.Context, string, string) (net.Conn, error) { return raw, nil }, tunnel)
		_, err := client.Transport.(*http.Transport).DialTLSContext(context.WithoutCancel(t.Context()), "tcp", "example.org:443")
		requireNoError(t, err)
		requireNoError(t, <-server)
		requireEqual(t, time.Since(start), 13*time.Second)
	})
}

func pipeForwardConn(local net.Conn, targetAddr string, abortive bool) {
	forwardConn(local, abortive, func() (net.Conn, error) { return net.DialTimeout("tcp", targetAddr, 3*time.Second) })
}

func forwardConn(local net.Conn, abortive bool, dial func() (net.Conn, error)) {
	remote, err := dial()
	if err != nil {
		fmt.Fprintf(os.Stderr, "channel 2: open failed: connect failed: %v\n", err)
		_ = local.Close()
		return
	}
	if abortive {
		if tc, ok := remote.(*net.TCPConn); ok {
			if err := tc.SetLinger(0); err != nil {
				fmt.Fprintf(os.Stderr, "set abortive close: %v\n", err)
				_ = local.Close()
				_ = remote.Close()
				return
			}
		}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(remote, local)
		if tc, ok := remote.(interface{ CloseWrite() error }); ok {
			_ = tc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(local, remote)
		if tc, ok := local.(interface{ CloseWrite() error }); ok {
			_ = tc.CloseWrite()
		}
	}()
	wg.Wait()
	_ = local.Close()
	_ = remote.Close()
}

// splitForwardSpec splits "127.0.0.1:<localPort>:<targetHost>:<targetPort>" (including bracketed IPv6 targets).
func splitForwardSpec(spec string) (localAddr, targetAddr string, ok bool) {
	const prefix = "127.0.0.1:"
	rest, found := strings.CutPrefix(spec, prefix)
	if !found {
		return "", "", false
	}
	localPort, target, found := strings.Cut(rest, ":")
	if !found || !validPort(localPort) || target == "" {
		return "", "", false
	}
	return prefix + localPort, target, true
}

type sshHarness struct {
	t   *testing.T
	dir string
	bin string
}

func newSSHHarness(t *testing.T) *sshHarness {
	t.Helper()
	exe, err := os.Executable()
	requireNoError(t, err)
	dir := t.TempDir()
	t.Setenv(standInSSHDirEnv, dir)
	h := &sshHarness{t: t, dir: dir, bin: exe}
	h.setMode("forward")
	return h
}

// newParallelSSHHarness runs t in parallel with others: the stand-in finds its files by its own name, not by the
// environment, which tests share. Windows restricts symlinks, so there the test stays sequential.
func newParallelSSHHarness(t *testing.T) *sshHarness {
	t.Helper()
	if runtime.GOOS == "windows" {
		return newSSHHarness(t)
	}
	t.Parallel()
	exe, err := os.Executable()
	requireNoError(t, err)
	dir := t.TempDir()
	h := &sshHarness{t: t, dir: dir, bin: filepath.Join(dir, standInSSHName)}
	requireNoError(t, os.Symlink(exe, h.bin))
	h.setMode("forward")
	return h
}

func (h *sshHarness) setAbortiveClose() {
	h.t.Helper()
	requireNoError(h.t, os.WriteFile(filepath.Join(h.dir, "abortive-close"), nil, 0o600))
}

func (h *sshHarness) setMode(mode string) {
	h.t.Helper()
	requireNoError(h.t, os.WriteFile(filepath.Join(h.dir, "mode"), []byte(mode+"\n"), 0o600))
}

func (h *sshHarness) allRuns() []standInRun {
	h.t.Helper()
	entries, err := os.ReadDir(h.dir)
	requireNoError(h.t, err)
	out := []standInRun{}
	for _, entry := range entries { // os.ReadDir returns entries in filename order
		name := entry.Name()
		if !strings.HasPrefix(name, "run-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(h.dir, name))
		if err != nil {
			continue
		}
		var r standInRun
		if json.Unmarshal(b, &r) == nil {
			out = append(out, r)
		}
	}
	return out
}

// runs returns stand-in SSH invocations that did not exit immediately on an OS
// loopback bind collision (which withSSHTunnel retries transparently).
func (h *sshHarness) runs() []standInRun {
	h.t.Helper()
	all := h.allRuns()
	out := make([]standInRun, 0, len(all))
	for _, r := range all {
		if !r.BindBusy {
			out = append(out, r)
		}
	}
	return out
}

func waitCondition(t *testing.T, within time.Duration, desc string, ok func() bool) {
	t.Helper()
	if ok() {
		return
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(within)
	defer timer.Stop()
	for {
		select {
		case <-ticker.C:
			if ok() {
				return
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for %s", desc)
		}
	}
}

type sshHubConn struct {
	hello     Message
	conn      *websocket.Conn
	ended     chan struct{}
	closeCode chan websocket.StatusCode
}

type sshTestHub struct {
	srv     *httptest.Server
	port    string
	target  string
	pin     string
	links   chan sshHubConn
	streams chan *websocket.Conn

	connections         atomic.Int32
	beforeInitialWrites func(connection int)
}

func newSSHTestHub(t *testing.T, prefix string) *sshTestHub {
	t.Helper()
	h := newSSHHubState()
	cert, _ := selfSigned(t, "example.com", "127.0.0.1", "::1")
	srv := httptest.NewUnstartedServer(h.handler(prefix))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	tcpAddr := srv.Listener.Addr().(*net.TCPAddr)
	h.srv = srv
	h.port = strconv.Itoa(tcpAddr.Port)
	h.target = net.JoinHostPort("127.0.0.1", h.port)
	h.pin = pinOf(srv)
	return h
}

func newSSHHubState() *sshTestHub {
	return &sshTestHub{links: make(chan sshHubConn, 16), streams: make(chan *websocket.Conn, 16)}
}

func (h *sshTestHub) handler(prefix string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case prefix + "/api/v1/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case prefix + "/api/v1/auth/tokens":
			if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer jp_pair" {
				http.Error(w, `{"error":"invalid pairing token"}`, http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"token":"jd_ssh","role":"link"}`))
		case prefix + Path:
			if r.Header.Get("Authorization") != "Bearer jd_ssh" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			var hello Message
			if _, b, err := c.Read(r.Context()); err != nil || json.Unmarshal(b, &hello) != nil || hello.Type != "hello" {
				return
			}
			connection := int(h.connections.Add(1))
			if h.beforeInitialWrites != nil {
				h.beforeInitialWrites(connection)
			}
			if err := c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"endpoints","hub_name":"home"}`)); err != nil {
				return
			}
			if err := c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"node","online":true}`)); err != nil {
				return
			}
			hc := sshHubConn{hello: hello, conn: c, ended: make(chan struct{}), closeCode: make(chan websocket.StatusCode, 1)}
			h.links <- hc
			for {
				if _, _, err := c.Read(context.Background()); err != nil {
					hc.closeCode <- websocket.CloseStatus(err)
					close(hc.ended)
					return
				}
			}
		case prefix + StreamPath:
			if r.Header.Get("Authorization") != "Bearer jd_ssh" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: StreamCompression})
			if err != nil {
				return
			}
			h.streams <- ws
		default:
			http.NotFound(w, r)
		}
	})
}

func TestSSHParseAndDefaults(t *testing.T) {
	for _, tc := range []struct {
		in, wantDest, wantPort, wantCanon, wantLogin string
	}{
		{"user@example.com", "user@example.com", "", "user@example.com", "ssh user@example.com"},
		{"user@example.com:2222", "user@example.com", "2222", "user@example.com:2222", "ssh -p 2222 user@example.com"},
		{"ssh://user@example.com:2200", "user@example.com", "2200", "user@example.com:2200", "ssh -p 2200 user@example.com"},
		{"my-hub-bastion", "my-hub-bastion", "", "my-hub-bastion", "ssh my-hub-bastion"},
		{"user@[2001:db8::1]:2222", "user@2001:db8::1", "2222", "user@[2001:db8::1]:2222", "ssh -p 2222 user@2001:db8::1"},
	} {
		dest, port, canon, err := parseSSHServer(tc.in)
		if err != nil || dest != tc.wantDest || port != tc.wantPort || canon != tc.wantCanon {
			t.Fatalf("%q -> (%q, %q, %q, %v), want (%q, %q, %q, nil)",
				tc.in, dest, port, canon, err, tc.wantDest, tc.wantPort, tc.wantCanon)
		}
		requireEqual(t, SSHLoginCommand(tc.in), tc.wantLogin)
	}
	for _, bad := range []string{"", "-oProxyCommand=bad", "user@example.com extra", "ssh://user:secret@example.com", "example.com:99999"} {
		_, _, _, err := parseSSHServer(bad)
		var se *SSHError
		requireThat(t, errors.As(err, &se) && se.Code == SSHInvalid, "parseSSHServer(%q) = %v, want SSHInvalid", bad, err)
	}

	loopLink := "persona://link?" + url.Values{
		"url": {"http://127.0.0.1:18660"}, "tls": {"18662"}, "fp": {"pin"}, "token": {"jp_1"}, "machine": {"laptop"},
	}.Encode()
	if target, always, ok := PairSSHDefaults(loopLink); !ok || target != "127.0.0.1:18662" || !always {
		t.Fatalf("loopback link defaults = (%q, %v, %v)", target, always, ok)
	}
	lanLink := "persona://link?" + url.Values{
		"url": {"http://192.0.2.10:18660"}, "tls": {"18662"}, "fp": {"pin"}, "token": {"jp_1"},
		"alt": {"https://hub.example.com:18662"},
	}.Encode()
	if target, always, ok := PairSSHDefaults(lanLink); !ok || target != "127.0.0.1:18662" || always {
		t.Fatalf("LAN link defaults = (%q, %v, %v)", target, always, ok)
	}
	proxyLink := "persona://link?" + url.Values{
		"url": {"https://hub.example.com/prefix"}, "token": {"jp_1"}, "machine": {"laptop"},
	}.Encode()
	if target, always, ok := PairSSHDefaults(proxyLink); !ok || target != "127.0.0.1:443" || always {
		t.Fatalf("proxy link defaults = (%q, %v, %v)", target, always, ok)
	}
}

func TestPairWithSSHRePairWithoutSSHUsesAndPreservesSavedTunnel(t *testing.T) {
	ssh := newSSHHarness(t)
	hub := newSSHTestHub(t, "")
	path := newConfigPath(t)
	rawLink := hub.pairingLink(hub.pin)
	saved := SSH{Server: "user@example.com:2222", Target: hub.target, Always: true}
	_, err := PairWithSSH(context.Background(), rawLink, "", "", path, &saved, ssh.bin)
	requireNoError(t, err)
	before := len(ssh.runs())
	paired, err := PairWithSSH(context.Background(), rawLink, "", "", path, nil, ssh.bin)
	requireNoError(t, err)
	stored, err := Read(path)
	requireNoError(t, err)
	requireEqual(t, len(ssh.runs()), before+1)
	for _, cfg := range []*Config{paired, stored} {
		if cfg.SSH == nil || *cfg.SSH != saved {
			t.Fatalf("SSH after re-pair = %+v, want %+v", cfg.SSH, saved)
		}
	}
}

func TestSSHPairLinkAndStreamsShareOneSSHProcess(t *testing.T) {
	ssh := newSSHHarness(t)
	hub := newSSHTestHub(t, "")
	node := newFakeNode(t)
	path := newConfigPath(t)

	// Loopback pairing link whose HTTP port is unreachable directly on another computer; target 127.0.0.1:<TLS port>
	// comes from the pairing link's tls parameter.
	rawLink := hub.pairingLink(hub.pin)

	// Pre-pair "Test connection" infers 127.0.0.1:<TLS port> and verifies the hub's pinned key over the tunnel.
	norm, err := TestSSH(context.Background(), SSH{Server: "user@example.com:2222", Always: true}, rawLink, nil, ssh.bin)
	if err != nil || norm.Target != hub.target {
		t.Fatalf("TestSSH = (%+v, %v), want target %s", norm, err, hub.target)
	}
	runsAfterTest := ssh.runs()
	requireEqual(t, len(runsAfterTest), 1)
	waitCondition(t, 3*time.Second, "TestSSH ssh cleanup", func() bool { return !osproc.AliveMine(runsAfterTest[0].PID) })

	// Pair through the SSH tunnel without passing Target explicitly.
	cfg, err := PairWithSSH(context.Background(), rawLink, "", "", path, &SSH{Server: "user@example.com:2222", Always: true}, ssh.bin)
	requireThat(t, err == nil, "PairWithSSH: %v", err)
	if cfg.Token != "jd_ssh" || cfg.SSH == nil || cfg.SSH.Server != "user@example.com:2222" || cfg.SSH.Target != hub.target || !cfg.SSH.Always {
		t.Fatalf("paired config = %+v, ssh = %+v", cfg, cfg.SSH)
	}
	runsAfterPair := ssh.runs()
	requireEqual(t, len(runsAfterPair), 2)
	pairRun := runsAfterPair[1]
	if pairRun.Port != "2222" || pairRun.Dest != "user@example.com" || !strings.HasSuffix(pairRun.Forward, ":"+hub.target) ||
		!slices.Contains(pairRun.Args, "BatchMode=yes") || !slices.Contains(pairRun.Args, "-N") {
		t.Fatalf("unexpected ssh invocation: %+v", pairRun)
	}
	waitCondition(t, 3*time.Second, "PairWithSSH ssh cleanup", func() bool { return !osproc.AliveMine(pairRun.PID) })

	// Start Run: the link and all streams opened over it must reuse one single ssh process.
	ch, cancel, done := startReportingRun(Options{Path: path, Target: node.path, SSHBin: ssh.bin}, 128)
	t.Cleanup(func() { cancel(); <-done })

	st := waitFor(t, ch, func(s Status) bool {
		return s.State == "connected" && s.Kind == KindSSH && s.HubName == "home" && s.Node == "online"
	})
	requireThat(t, st.Address == "user@example.com:2222" && st.SSH != nil && st.SSH.Always, "connected status = %+v", st)

	hc := receiveWithin(t, hub.links, 5*time.Second, "hub did not receive link")
	requireEqual(t, hc.hello.Address, "")

	// Open 3 Agent streams and round-trip distinct payloads through fakeNode.
	for i, payload := range []string{"alpha-payload\n", "bravo-payload\n", "charlie-payload\n"} {
		id := fmt.Sprintf("stream-%d", i+1)
		sendJSON(t, hc.conn, fmt.Sprintf(`{"type":"open","id":%q}`, id))
		ws := receiveWithin(t, hub.streams, 5*time.Second, "SSH stream "+id+" did not arrive")
		echoTestStream(t, ws, payload)
	}
	got := node.attachs.Load()
	requireThat(t, got == 3, "fakeNode attachs = %d, want 3", got)

	runsDuringLink := ssh.runs()
	requireEqual(t, len(runsDuringLink), 3)
	activePID := runsDuringLink[2].PID
	requireThat(t, osproc.AliveMine(activePID), "active ssh process %d is not alive while link is up", activePID)

	// Quit leaves no ssh process behind.
	cancel()
	<-done
	waitCondition(t, 3*time.Second, "quit ssh cleanup", func() bool { return !osproc.AliveMine(activePID) })
}

func TestSSHReconnectsWhenKilledAndLeavesNoProcessOnModeSwitchOrUnpair(t *testing.T) {
	testSSHReconnectLifecycle(t, newParallelSSHHarness(t), nil, nil)
}

func sshFixtureConfig(t *testing.T, hub *sshTestHub, endpoint string, always bool) string {
	t.Helper()
	path := newConfigPath(t)
	saveTestConfig(t, path, Config{
		Hub:       "h1",
		Machine:   "laptop",
		FP:        hub.pin,
		Token:     "jd_ssh",
		Endpoints: []Endpoint{{URL: endpoint, Kind: "lan"}},
		SSH:       &SSH{Server: "user@example.com", Target: hub.target, Always: always},
	})
	return path
}

func testSSHReconnectLifecycle(t *testing.T, ssh *sshHarness, beforeInitialWrites func(*sshHarness, int), onStatus func(Status)) {
	hub := newSSHTestHub(t, "")
	if beforeInitialWrites != nil {
		hub.beforeInitialWrites = func(connection int) { beforeInitialWrites(ssh, connection) }
	}
	path := sshFixtureConfig(t, hub, "https://127.0.0.1:"+hub.port, true)

	ch, cancel, done := startReportingRun(Options{Path: path, SSHBin: ssh.bin, PairCheck: 30 * time.Millisecond, Status: onStatus}, 128)
	t.Cleanup(func() { cancel(); <-done })

	st1 := waitForSSHReady(t, ch, connectedVia(KindSSH))
	runs1 := ssh.runs()
	requireEqual(t, len(runs1), 1)
	pid1 := runs1[0].PID

	// Kill the ssh child directly: Run notices, reports waiting, and reconnects with a fresh ssh process.
	requireNoError(t, osproc.Kill(pid1))
	st2 := waitForSSHReady(t, ch, func(s Status) bool { return s.State == "connected" && s.Kind == KindSSH && s.Conn > st1.Conn })
	runs2 := ssh.runs()
	if len(runs2) < 2 {
		t.Fatalf("expected a new ssh process after kill, got %d", len(runs2))
	}
	pid2 := runs2[len(runs2)-1].PID
	requireThat(t, pid2 != pid1, "reconnected with same pid %d", pid2)

	// Switching to passive mode closes the SSH tunnel cleanly.
	setTestMode(t, path, ModePassive, "127.0.0.1:0")
	waitFor(t, ch, func(s Status) bool { return s.Mode == ModePassive })
	waitCondition(t, 3*time.Second, "passive mode ssh cleanup", func() bool { return !osproc.AliveMine(pid2) })

	// Switch back to active mode, then unpair by removing link.json: no ssh process stays behind.
	setTestMode(t, path, ModeActive, "")
	waitForSSHReady(t, ch, func(s Status) bool {
		return s.Mode == ModeActive && s.State == "connected" && s.Kind == KindSSH && s.Conn > st2.Conn
	})
	runs3 := ssh.runs()
	pid3 := runs3[len(runs3)-1].PID
	requireNoError(t, os.Remove(path))
	waitFor(t, ch, inState("unpaired"))
	waitCondition(t, 3*time.Second, "unpair ssh cleanup", func() bool { return !osproc.AliveMine(pid3) })
}

// gatedDirectListener sits in front of targetAddr so tests can flip direct reachability on/off and count direct TCP
// dials while the hub itself remains reachable through the SSH tunnel.
type gatedDirectListener struct {
	url      string
	allowed  atomic.Bool
	attempts atomic.Int32
}

func newGatedDirectListener(t *testing.T, targetAddr string, startAllowed bool) *gatedDirectListener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	requireNoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	g := &gatedDirectListener{url: "https://" + ln.Addr().String()}
	g.allowed.Store(startAllowed)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go g.serve(c, func(c net.Conn) { pipeForwardConn(c, targetAddr, false) })
		}
	}()
	return g
}

// serve counts c as an attempt only when it opens with a TLS record: other programs on this machine probe local
// ports too (a node's port scan, user agent persona-ports; docs/lessons/testing.md).
func (g *gatedDirectListener) serve(c net.Conn, forward func(net.Conn)) {
	first := make([]byte, 1)
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.ReadFull(c, first); err != nil || first[0] != 0x16 {
		_ = c.Close()
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	g.attempts.Add(1)
	if !g.allowed.Load() {
		_ = c.Close()
		return
	}
	forward(&replayConn{Conn: c, r: io.MultiReader(bytes.NewReader(first), c)})
}

// replayConn is a connection whose first bytes were already read, put back in front of the rest. It embeds the
// net.Conn interface, not *net.TCPConn, whose WriteTo io.Copy would use around Read.
type replayConn struct {
	net.Conn
	r io.Reader
}

func (c *replayConn) Read(b []byte) (int, error) { return c.r.Read(b) }

func (c *replayConn) CloseWrite() error {
	if tc, ok := c.Conn.(*net.TCPConn); ok {
		return tc.CloseWrite()
	}
	return nil
}

func TestSSHRoutingOrderFallbackStickyReconnectAndDirectRecovery(t *testing.T) {
	ssh := newSSHHarness(t)
	hub := newSSHTestHub(t, "")
	direct := newGatedDirectListener(t, hub.target, true)
	path := sshFixtureConfig(t, hub, direct.url, false)
	// Pin route addresses so host/container interface churn cannot invalidate routeMemory mid-test.
	addrs := routeTestAddresses("192.0.2.5/24", "127.0.0.1/8", "2001:db8::8/64")

	// Phase 1: direct hub answers and Always is false -> direct wins without starting ssh; live SetSSH toggles routes.
	func() {
		ch1, cancel1, done1 := startReportingRun(Options{
			Path:             path,
			SSHBin:           ssh.bin,
			PairCheck:        30 * time.Millisecond,
			DirectRetryEvery: time.Hour,
			routeAddrs:       addrs,
		}, 128)
		defer func() { cancel1(); <-done1 }()

		st := waitFor(t, ch1, inState("connected"))
		if st.Kind != "lan" || st.Address != direct.url || len(ssh.runs()) != 0 {
			t.Fatalf("direct-first status = %+v, ssh runs = %d", st, len(ssh.runs()))
		}
		<-hub.links // drain first link

		// Turn Always on while connected: switches to SSH without re-pairing.
		if _, err := SetSSH(path, &SSH{Server: "user@example.com", Target: hub.target, Always: true}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, ch1, connectedVia(KindSSH))
		<-hub.links
		alwaysPID := ssh.runs()[len(ssh.runs())-1].PID

		// Turn Always off again while direct is reachable: switches back to direct and cleans up ssh.
		if _, err := SetSSH(path, &SSH{Server: "user@example.com", Target: hub.target, Always: false}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, ch1, connectedVia("lan"))
		<-hub.links
		waitCondition(t, 3*time.Second, "switch off Always ssh cleanup", func() bool { return !osproc.AliveMine(alwaysPID) })
	}()

	// Phase 2: direct is down, Always is false -> tries direct first, falls back to SSH, and sticky reconnect goes
	// straight to SSH without dialing direct first. Periodic direct probes are disabled in this phase so a slow
	// scheduler cannot fire DirectRetryEvery before the reconnect assertion runs.
	func() {
		direct.allowed.Store(false)
		direct.attempts.Store(0)
		ch2, cancel2, done2 := startReportingRun(Options{
			Path:             path,
			SSHBin:           ssh.bin,
			PairCheck:        30 * time.Millisecond,
			DirectRetryEvery: time.Hour,
			routeAddrs:       addrs,
		}, 128)
		defer func() { cancel2(); <-done2 }()

		stFallback := waitFor(t, ch2, connectedVia(KindSSH))
		firstSSHLink := <-hub.links
		afterFallbackAttempts := direct.attempts.Load()
		requireThat(t, afterFallbackAttempts >= 1, "direct was not tried before falling back to SSH (attempts = %d)", afterFallbackAttempts)

		// Drop the hub's WebSocket while direct is still down: reconnect must go straight to SSH without dialing direct first.
		_ = firstSSHLink.conn.Close(websocket.StatusGoingAway, "restart")
		waitFor(t, ch2, func(s Status) bool {
			return s.State == "connected" && s.Kind == KindSSH && s.Conn > stFallback.Conn
		})
		_ = <-hub.links
		got := direct.attempts.Load()
		requireThat(t, got == afterFallbackAttempts, "reconnect after working SSH tried direct first: attempts went from %d to %d", afterFallbackAttempts, got)
	}()

	// Phase 3: with the saved SSH route hint active and periodic DirectRetryEvery enabled, bringing direct back probes
	// direct, reconnects over LAN, closes the SSH tunnel, and restores direct-first routing (with SSH fallback if direct
	// drops again).
	direct.allowed.Store(false)
	ch3, cancel3, done3 := startReportingRun(Options{
		Path:             path,
		SSHBin:           ssh.bin,
		PairCheck:        30 * time.Millisecond,
		DirectRetryEvery: 50 * time.Millisecond,
		routeAddrs:       addrs,
	}, 128)
	t.Cleanup(func() { cancel3(); <-done3 })

	waitFor(t, ch3, connectedVia(KindSSH))
	<-hub.links
	stickyPID := ssh.runs()[len(ssh.runs())-1].PID

	direct.allowed.Store(true)
	stRecovered := waitFor(t, ch3, connectedVia("lan"))
	recoveredLink := <-hub.links
	requireEqual(t, stRecovered.Address, direct.url)
	waitCondition(t, 3*time.Second, "direct recovery ssh cleanup", func() bool { return !osproc.AliveMine(stickyPID) })

	// After direct recovery clears the SSH hint, reconnecting while direct is healthy stays on direct without spawning SSH.
	sshRunsAfterRecovery := len(ssh.runs())
	_ = recoveredLink.conn.Close(websocket.StatusGoingAway, "restart")
	stDirectAgain := waitFor(t, ch3, func(s Status) bool {
		return s.State == "connected" && s.Kind == "lan" && s.Conn > stRecovered.Conn
	})
	directAgainLink := <-hub.links
	requireEqual(t, stDirectAgain.Address, direct.url)
	requireEqual(t, len(ssh.runs()), sshRunsAfterRecovery)

	// If direct fails again after recovery, reconnect tries direct first and falls back to SSH cleanly.
	direct.allowed.Store(false)
	beforeSecondFallback := direct.attempts.Load()
	_ = directAgainLink.conn.Close(websocket.StatusGoingAway, "restart")
	waitFor(t, ch3, func(s Status) bool {
		return s.State == "connected" && s.Kind == KindSSH && s.Conn > stDirectAgain.Conn
	})
	<-hub.links
	requireThat(t, direct.attempts.Load() > beforeSecondFallback, "direct was not tried before falling back to SSH after recovery")
}

func TestSSHPreservesEndToEndTLSPinAndSystemTrust(t *testing.T) {
	ssh := newSSHHarness(t)
	hub := newSSHTestHub(t, "")

	wrongPinLink := hub.pairingLink("not-the-hubs-pin")

	if _, err := TestSSH(context.Background(), SSH{Server: "user@example.com", Always: true}, wrongPinLink, nil, ssh.bin); !errors.Is(err, errPin) {
		t.Fatalf("TestSSH with wrong pin = %v, want errPin", err)
	}
	path := newConfigPath(t)
	if _, err := PairWithSSH(context.Background(), wrongPinLink, "", "", path, &SSH{Server: "user@example.com", Always: true}, ssh.bin); !errors.Is(err, errPin) {
		t.Fatalf("PairWithSSH with wrong pin = %v, want errPin", err)
	}

	saveTestConfig(t, path, Config{
		Hub:       "h1",
		Machine:   "laptop",
		FP:        "not-the-hubs-pin",
		Token:     "jd_ssh",
		Endpoints: []Endpoint{{URL: "https://127.0.0.1:" + hub.port, Kind: "lan"}},
		SSH:       &SSH{Server: "user@example.com", Target: hub.target, Always: true},
	})
	ch, stop := runLink(t, Options{Path: path, SSHBin: ssh.bin})
	st := waitFor(t, ch, inState("waiting"))
	stop()
	requireThat(t, st.SSHError == nil && strings.Contains(st.Error, errPin.Error()), "wrong pin status = %+v, want errPin without SSHError", st)

	// Reverse-proxy hub (TrustSystem) over SSH tunnel: checks CA pool and certificate ServerName end to end.
	proxyHub := newSSHTestHub(t, "/prefix")
	restoreEmpty := UseRootsForTesting(x509.NewCertPool())
	proxyCfg := &Config{
		Hub:       "h1",
		Machine:   "laptop",
		Trust:     TrustSystem,
		Token:     "jd_ssh",
		Endpoints: []Endpoint{{URL: "https://example.com:" + proxyHub.port + "/prefix", Kind: "name"}},
		SSH:       &SSH{Server: "user@example.com", Target: proxyHub.target, Always: true},
	}
	if _, err := TestSSH(context.Background(), *proxyCfg.SSH, "", proxyCfg, ssh.bin); err == nil || !strings.Contains(err.Error(), "证书不受系统信任") {
		restoreEmpty()
		t.Fatalf("untrusted CA over SSH = %v", err)
	}
	restoreEmpty()

	testCA(t, proxyHub.srv)
	if _, err := TestSSH(context.Background(), *proxyCfg.SSH, "", proxyCfg, ssh.bin); err != nil {
		t.Fatalf("trusted CA + matching ServerName over SSH: %v", err)
	}
	wrongHostCfg := *proxyCfg
	wrongHostCfg.Endpoints = []Endpoint{{URL: "https://localhost:" + proxyHub.port + "/prefix", Kind: "name"}}
	if _, err := TestSSH(context.Background(), *wrongHostCfg.SSH, "", &wrongHostCfg, ssh.bin); err == nil || !strings.Contains(err.Error(), "证书上的域名对不上") {
		t.Fatalf("mismatched hostname over SSH = %v", err)
	}

	// A config with neither a pin nor Trust (Load refuses it, but nothing here should depend on that) is checked with
	// the system's CAs like a direct connection, never left unverified: the token must not reach an unknown server.
	restoreEmpty = UseRootsForTesting(x509.NewCertPool())
	defer restoreEmpty()
	bare := *proxyCfg
	bare.Trust = ""
	if l, err := dialSSH(context.Background(), &bare, ssh.bin); err == nil {
		l.closeNow()
		t.Fatal("dialSSH without pin or trust connected to a hub with an untrusted certificate")
	} else if !isCertError(err) {
		t.Fatalf("dialSSH without pin or trust = %v, want a certificate error", err)
	}
}

func TestSSHErrorSentences(t *testing.T) {
	ssh := newSSHHarness(t)
	const server, target = "user@example.com", "127.0.0.1:18662"
	cases := []struct{ name, mode, bin, server, wantCode, wantSubEn string }{
		{"no_ssh", "forward", filepath.Join(t.TempDir(), "does-not-exist-ssh"), server, SSHNoBinary, "no ssh command"},
		{"auth_refused", "auth_refused", ssh.bin, server, SSHAuthRefused, "refused authentication"},
		{"host_key", "host_key", ssh.bin, server + ":2222", SSHHostKey, "ssh -p 2222 user@example.com"},
		{"forward_refused", "forward_refused", ssh.bin, server, SSHForwardRefused, "AllowTcpForwarding"},
		{"target_unreachable", "target_unreachable", ssh.bin, server, SSHTargetUnreachable, target},
	}

	seenEn := map[string]string{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ssh.setMode(tc.mode)
			_, err := TestSSH(context.Background(), SSH{Server: tc.server, Target: target, Always: true}, "", nil, tc.bin)
			var se *SSHError
			if !errors.As(err, &se) || se.Code != tc.wantCode {
				t.Fatalf("TestSSH error = %v (type %T), want code %s", err, err, tc.wantCode)
			}
			enText := se.Text(i18n.En)
			zhText := se.Text(i18n.ZhHans)
			jaText := se.Text(i18n.Ja)
			if !strings.Contains(enText, tc.wantSubEn) {
				t.Fatalf("en sentence %q missing %q", enText, tc.wantSubEn)
			}
			for lang, txt := range map[string]string{"en": enText, "zh-Hans": zhText, "ja": jaText} {
				requireThat(t, txt != "" && !strings.Contains(txt, "\n"), "%s text %q must be a single non-empty line", lang, txt)
			}
			if prev, dup := seenEn[enText]; dup {
				t.Fatalf("code %s produced same sentence as %s: %q", tc.wantCode, prev, enText)
			}
			seenEn[enText] = tc.wantCode

			// Run also attaches SSHError to Status while waiting.
			path := newConfigPath(t)
			saveTestConfig(t, path, Config{
				Hub:       "h1",
				Machine:   "laptop",
				FP:        "pin",
				Token:     "jd_ssh",
				Endpoints: []Endpoint{{URL: "https://127.0.0.1:18662", Kind: "lan"}},
				SSH:       &SSH{Server: tc.server, Target: target, Always: true},
			})
			ch, stop := runLink(t, Options{Path: path, SSHBin: tc.bin})
			st := waitFor(t, ch, inState("waiting"))
			stop()
			if st.SSHError == nil || st.SSHError.Code != tc.wantCode {
				t.Fatalf("waiting status = %+v, want SSHError.Code %s", st, tc.wantCode)
			}
		})
	}
}

func (h *sshTestHub) pairingLink(pin string) string {
	return "persona://link?" + url.Values{"url": {"http://127.0.0.1:1"}, "tls": {h.port}, "fp": {pin},
		"hub": {"h1"}, "token": {"jp_pair"}, "machine": {"laptop"}}.Encode()
}

func echoTestStream(t *testing.T, ws *websocket.Conn, payload string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	defer conn.Close()
	expectBytes(t, conn, []byte(nodeHello))
	_, err := conn.Write([]byte(payload))
	requireNoError(t, err)
	expectBytes(t, conn, []byte(payload))
}
