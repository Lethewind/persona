package recordingext

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Wave C1b dual-launch equivalence (Tracking #36339). The standalone binary
// (cmd/recording -> ext.Main) and the built-in subcommand entry
// (recordingext.Run, re-executed as a child the way personad dispatches it)
// must be indistinguishable on the four contracts the cutover relies on:
//
//  1. the manifest probe bytes (including runtime.http:true),
//  2. the stdio initialize handshake response bytes,
//  3. the Unix-socket GET /health status and body (and the explicit 404 for
//     every route the cutover has not opened),
//  4. a clean exit after stdin EOF and after SIGTERM with HTTP drained.
//
// There is no time.Sleep: readiness is a deadline-bounded probe and every
// process result is delivered through a channel.

const (
	c1bChildEnv = "RECORDING_C1B_BUILTIN_CHILD"
	c1bArgvEnv  = "RECORDING_C1B_ARGV"

	c1bInitializeRequest = `{"id":"1","method":"initialize","params":{"protocol":1}}` + "\n"
)

// TestC1bBuiltinRunChild is the re-executed built-in entry. The parent test
// spawns the test binary with -test.run targeting this test and the marker
// env; the child then calls Run with the same normalized argv personad's
// dispatch hands it. It exits directly so the testing framework prints
// nothing to the protocol stdout.
func TestC1bBuiltinRunChild(t *testing.T) {
	if os.Getenv(c1bChildEnv) == "" {
		return
	}
	argv := []string{"recording"}
	if raw := os.Getenv(c1bArgvEnv); raw != "" {
		argv = strings.Split(raw, "\x1f")
	}
	os.Args = append([]string{"personad"}, argv...)
	if err := Run(context.Background(), ""); err != nil {
		fmt.Fprintln(os.Stderr, "c1b builtin child:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

type c1bForm struct {
	name string
	// argv is what follows the program name for this form.
	manifestArgv []string
	serveArgv    []string
}

func c1bForms() []c1bForm {
	return []c1bForm{
		{name: "standalone", manifestArgv: []string{"manifest"}, serveArgv: nil},
		// personad's dispatch leaves os.Args[1]="recording" on the normal
		// serve path and normalizes `recording manifest` to ["manifest"].
		{name: "builtin_run", manifestArgv: []string{"manifest"}, serveArgv: []string{"recording"}},
	}
}

// TestWaveC1bDualEntryParity builds the standalone binary once and compares
// every contract between it and the re-executed Run entry.
func TestWaveC1bDualEntryParity(t *testing.T) {
	setRecordingBridgeEnv(t)
	bin := buildC1bStandaloneBinary(t)

	t.Run("manifest_probe", func(t *testing.T) {
		var got [2][]byte
		for i, form := range c1bForms() {
			got[i] = c1bRunManifest(t, bin, form)
		}
		if !bytes.Equal(got[0], got[1]) {
			t.Fatalf("manifest bytes differ between standalone and builtin:\nstandalone=%q\nbuiltin=%q", got[0], got[1])
		}
		// ext.Main answers the embedded manifest through answeredManifest and
		// appends one newline. This manifest has no tags/icon, so the answered
		// form is the embedded bytes unchanged.
		want := append(append([]byte(nil), Manifest...), '\n')
		if !bytes.Equal(got[0], want) {
			t.Fatalf("manifest probe = %q, want embedded manifest + newline %q", got[0], want)
		}
		if !bytes.Contains(got[0], []byte(`"http": true`)) {
			t.Fatalf("manifest probe does not declare runtime.http true: %s", got[0])
		}
	})

	t.Run("stdio_initialize_and_http_health", func(t *testing.T) {
		var initLines [2][]byte
		var health [2]c1bHTTPResult
		var notFound [2]c1bHTTPResult
		for i, form := range c1bForms() {
			p := c1bStartServe(t, bin, form)
			c1bWaitHealth(t, p.sock)
			notReady := c1bHTTPGet(t, p.sock, "/api/v1/recordings")
			if notReady.status != http.StatusServiceUnavailable ||
				!bytes.Contains(notReady.body, []byte("recording_not_ready")) {
				t.Fatalf("%s business route before initialize = %+v, want fail-closed 503", form.name, notReady)
			}
			initLines[i] = c1bInitialize(t, p)
			health[i] = c1bHTTPGet(t, p.sock, "/health")
			unauthorized := c1bHTTPGet(t, p.sock, "/api/v1/recordings")
			if unauthorized.status != http.StatusUnauthorized {
				t.Fatalf("%s missing token status = %d, want 401", form.name, unauthorized.status)
			}
			wrongToken := c1bHTTPRequest(t, p.sock, http.MethodGet, "/api/v1/recordings", http.Header{
				"Authorization": []string{"Bearer wrong-token"},
			})
			if wrongToken.status != http.StatusUnauthorized {
				t.Fatalf("%s wrong token status = %d, want 401", form.name, wrongToken.status)
			}
			forgedRole := c1bHTTPRequest(t, p.sock, http.MethodGet, "/api/v1/recordings", http.Header{
				"Authorization":    []string{"Bearer c5c-test-token"},
				"X-Persona-Role":   []string{"owner"},
				"X-Persona-Device": []string{"forged-device"},
			})
			if forgedRole.status != http.StatusForbidden {
				t.Fatalf("%s forged role status = %d, want 403", form.name, forgedRole.status)
			}
			notFound[i] = c1bHTTPGet(t, p.sock, "/does/not/exist")
			// Keep the process alive until the shutdown subtest closes it;
			// this subtest only checks the wire contracts.
			c1bCloseStdinAndWait(t, p, 15*time.Second)
		}
		if !bytes.Equal(initLines[0], initLines[1]) {
			t.Fatalf("initialize responses differ:\nstandalone=%q\nbuiltin=%q", initLines[0], initLines[1])
		}
		if health[0].status != health[1].status || !bytes.Equal(health[0].body, health[1].body) {
			t.Fatalf("/health differs: standalone=%+v builtin=%+v", health[0], health[1])
		}
		if health[0].status != http.StatusOK || string(health[0].body) != "ok" {
			t.Fatalf("/health = %+v, want 200 \"ok\" (the SDK platform probe)", health[0])
		}
		if notFound[0].status != notFound[1].status || !bytes.Equal(notFound[0].body, notFound[1].body) {
			t.Fatalf("404 route differs: standalone=%+v builtin=%+v", notFound[0], notFound[1])
		}
		if notFound[0].status != http.StatusNotFound {
			t.Fatalf("unrouted path status = %d, want 404", notFound[0].status)
		}
		if !bytes.Contains(notFound[0].body, []byte("recording_http_not_declared")) {
			t.Fatalf("404 body = %q, want an explicit undeclared-route JSON error", notFound[0].body)
		}
	})

	t.Run("sigterm_drains_and_exits", func(t *testing.T) {
		for _, form := range c1bForms() {
			p := c1bStartServe(t, bin, form)
			c1bWaitHealth(t, p.sock)
			if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatalf("%s: SIGTERM: %v", form.name, err)
			}
			c1bWaitExitCode(t, p, 0, 15*time.Second)
		}
	})

	t.Run("missing_socket_is_a_clear_error", func(t *testing.T) {
		// The built-in Run contract must return an error instead of hanging
		// when the hub-given socket is absent (runtime.http is declared).
		p := c1bStartRaw(t, "builtin_run", bin, []string{"recording"}, "")
		code, stderr := c1bWaitExit(t, p, 15*time.Second)
		if code == 0 {
			t.Fatalf("builtin Run without socket exited 0; want non-zero")
		}
		if !strings.Contains(stderr, "PERSONA_EXTENSION_SOCKET") {
			t.Fatalf("builtin Run without socket stderr = %q, want a clear socket error", stderr)
		}

		// The standalone binary reaches the same pre-serve check inside ext.Main
		// and exits 2 with a diagnostic rather than hanging.
		s := c1bStartRaw(t, "standalone", bin, nil, "")
		code, stderr = c1bWaitExit(t, s, 15*time.Second)
		if code != 2 {
			t.Fatalf("standalone without socket exit code = %d, want 2; stderr=%s", code, stderr)
		}
		if !strings.Contains(stderr, "PERSONA_EXTENSION_SOCKET") {
			t.Fatalf("standalone without socket stderr = %q, want a clear socket diagnostic", stderr)
		}
	})
}

// c1bWaitExit waits for a process and returns its exit code and captured
// stderr. A non-zero exit is not itself a failure here; callers assert.
func c1bWaitExit(t *testing.T, p *c1bProc, timeout time.Duration) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	select {
	case err := <-p.exit:
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("%s wait: %v", p.form, err)
		}
		return code, p.stderr.String()
	case <-ctx.Done():
		_ = p.cmd.Process.Kill()
		t.Fatalf("%s did not exit within %s\nstderr=%s", p.form, timeout, p.stderr.String())
		return -1, p.stderr.String()
	}
}

type c1bHTTPResult struct {
	status int
	body   []byte
}

type c1bProc struct {
	form   string
	sock   string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr *bytes.Buffer
	exit   <-chan error
}

func buildC1bStandaloneBinary(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not available")
	}
	moduleRoot, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "recording")
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	build := exec.CommandContext(ctx, goBin, "build", "-o", bin, "./cmd/recording")
	build.Dir = moduleRoot
	build.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/recording: %v\n%s", err, out)
	}
	return bin
}

func c1bRunManifest(t *testing.T, bin string, form c1bForm) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	env := withoutRecordingHostEnv(os.Environ())
	env = append(env, "PERSONA_EXTENSION_SOCKET="+filepath.Join(t.TempDir(), "m.sock"))
	if form.name == "standalone" {
		cmd = exec.CommandContext(ctx, bin, form.manifestArgv...)
	} else {
		cmd = exec.CommandContext(ctx, os.Args[0], "-test.run=^TestC1bBuiltinRunChild$")
		env = append(env, c1bChildEnv+"=1", c1bArgvEnv+"="+strings.Join(form.manifestArgv, "\x1f"))
	}
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		stderr := ""
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = string(ee.Stderr)
		}
		t.Fatalf("%s manifest: %v\n%s", form.name, err, stderr)
	}
	return out
}

func c1bStartServe(t *testing.T, bin string, form c1bForm) *c1bProc {
	t.Helper()
	// A unix socket path holds at most 108 bytes: t.TempDir() adds the full subtest name and the runner's temp
	// number, which overflows with a longer TMPDIR (the test sandbox). Keep this path short.
	dir, err := os.MkdirTemp("", "c1b-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "r.sock")
	return c1bStartRaw(t, form.name, bin, form.serveArgv, sock)
}

func c1bStartRaw(t *testing.T, formName, bin string, argv []string, sock string) *c1bProc {
	t.Helper()
	var cmd *exec.Cmd
	env := os.Environ()
	if formName == "standalone" {
		cmd = exec.Command(bin, argv...)
	} else {
		cmd = exec.Command(os.Args[0], "-test.run=^TestC1bBuiltinRunChild$")
		env = append(env, c1bChildEnv+"=1", c1bArgvEnv+"="+strings.Join(argv, "\x1f"))
	}
	if sock != "" {
		env = append(env, "PERSONA_EXTENSION_SOCKET="+sock)
	} else {
		env = c1bDropEnv(env, "PERSONA_EXTENSION_SOCKET")
	}
	cmd.Env = env

	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("%s start: %v", formName, err)
	}
	exit := make(chan error, 1)
	go func() { exit <- cmd.Wait() }()
	p := &c1bProc{
		form: formName, sock: sock, cmd: cmd, stdin: stdin,
		stdout: bufio.NewReader(stdoutPipe), stderr: &stderr, exit: exit,
	}
	// Kill on test failure/early return; the Wait goroutine above reaps the
	// process and its buffered send never blocks. When the test already waited
	// for a clean exit, Kill is a no-op.
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return p
}

func c1bDropEnv(env []string, key string) []string {
	prefix := key + "="
	out := env[:0]
	for _, e := range env {
		if !strings.HasPrefix(e, prefix) {
			out = append(out, e)
		}
	}
	return out
}

func c1bInitialize(t *testing.T, p *c1bProc) []byte {
	t.Helper()
	if _, err := p.stdin.Write([]byte(c1bInitializeRequest)); err != nil {
		t.Fatalf("%s write initialize: %v", p.form, err)
	}
	line, err := c1bReadLine(t, p)
	if err != nil {
		t.Fatalf("%s read initialize response: %v\nstderr=%s", p.form, err, p.stderr.String())
	}
	var response struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(line, &response); err != nil {
		t.Fatalf("%s initialize response is not JSON: %v\n%s", p.form, err, line)
	}
	if len(response.Result) == 0 || string(response.Error) == "null" && len(response.Result) == 0 {
		t.Fatalf("%s initialize did not succeed: %s", p.form, line)
	}
	if len(response.Error) != 0 && string(response.Error) != "null" {
		t.Fatalf("%s initialize returned an error: %s", p.form, line)
	}
	return bytes.TrimRight(line, "\n")
}

func c1bReadLine(t *testing.T, p *c1bProc) ([]byte, error) {
	t.Helper()
	type read struct {
		line []byte
		err  error
	}
	ch := make(chan read, 1)
	go func() {
		line, err := p.stdout.ReadBytes('\n')
		ch <- read{line, err}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	select {
	case r := <-ch:
		return r.line, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// c1bWaitHealth polls the socket with a hard deadline. It contains no
// time.Sleep: each attempt is immediate and the wait between attempts is a
// timer selected on the deadline context.
func c1bWaitHealth(t *testing.T, sock string) {
	t.Helper()
	client := c1bUnixClient(sock)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var last error
	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://recording/health", nil)
		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
			last = fmt.Errorf("status %d", resp.StatusCode)
		} else {
			last = err
		}
		select {
		case <-ctx.Done():
			t.Fatalf("health never became ready on %s: %v", sock, last)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func c1bUnixClient(sock string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		},
	}
}

func c1bHTTPGet(t *testing.T, sock, path string) c1bHTTPResult {
	t.Helper()
	return c1bHTTPRequest(t, sock, http.MethodGet, path, nil)
}

func c1bHTTPRequest(t *testing.T, sock, method, path string, header http.Header) c1bHTTPResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, method, "http://recording"+path, nil)
	for key, values := range header {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	resp, err := c1bUnixClient(sock).Do(req)
	if err != nil {
		t.Fatalf("%s %s on %s: %v", method, path, sock, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		t.Fatal(err)
	}
	return c1bHTTPResult{status: resp.StatusCode, body: body}
}

func c1bCloseStdinAndWait(t *testing.T, p *c1bProc, timeout time.Duration) {
	t.Helper()
	if err := p.stdin.Close(); err != nil {
		t.Fatalf("%s close stdin: %v", p.form, err)
	}
	c1bWaitExitCode(t, p, 0, timeout)
}

func c1bWaitExitCode(t *testing.T, p *c1bProc, want int, timeout time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	select {
	case err := <-p.exit:
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("%s wait: %v\nstderr=%s", p.form, err, p.stderr.String())
		}
		if code != want {
			t.Fatalf("%s exit code = %d, want %d\nstderr=%s", p.form, code, want, p.stderr.String())
		}
	case <-ctx.Done():
		_ = p.cmd.Process.Kill()
		t.Fatalf("%s did not exit within %s\nstderr=%s", p.form, timeout, p.stderr.String())
	}
}
