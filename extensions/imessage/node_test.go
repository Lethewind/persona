package main

// node_test.go exercises the shipped program itself (slice T16271-E1 step 12): build this module's binary and run
// it as the node starts it (`imessage node`) over the extension JSON-lines protocol, then assert the program writes
// nothing to stderr on successful calls. The in-process parity and serve tests cover the Mac reader with mac=true;
// this subprocess test covers main.go's dispatch, the embedded manifest's id/version and the connector namespace
// wiring through the real ext protocol. On a Linux build runtime.GOOS is not darwin, so connector.list answers the
// non-Mac empty list (the same branch the built-in takes off a Mac); the reader path itself is covered with the
// synthetic home in internal/imessage's tests.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// protoFrame is the subset of the extension JSON-lines frame the test reads and writes.
type protoFrame struct {
	ID     string          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func packageDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Dir(file)
}

// buildNodeBinary builds the real main package into a temp file with the Go toolchain running the tests.
func buildNodeBinary(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("the Go toolchain is not on PATH; cannot build the node binary for the stderr test")
	}
	bin := filepath.Join(t.TempDir(), "imessage")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, goBin, "build", "-o", bin, ".")
	cmd.Dir = packageDir(t)
	var buildOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buildOut, &buildOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("go build node binary: %v\n%s", err, buildOut.String())
	}
	return bin
}

func TestUsageOnUnknownArgument(t *testing.T) {
	bin := buildNodeBinary(t)
	// E2 made the no-argument invocation the hub connector program (covered by TestHubProgramProtocolAndStatus);
	// only arguments the dispatcher does not know are usage errors.
	for _, args := range [][]string{{"hub"}, {"--help"}, {"bogus"}} {
		cmd := exec.Command(bin, args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err == nil {
			t.Errorf("args %v: expected exit 2, got success", args)
			continue
		}
		var exitErr *exec.ExitError
		if !asExitError(err, &exitErr) || exitErr.ExitCode() != 2 {
			t.Errorf("args %v: err=%v, want exit code 2", args, err)
		}
		if got := stderr.String(); got != "usage: imessage [node|manifest]\n" {
			t.Errorf("args %v: stderr = %q, want %q", args, got, "usage: imessage [node|manifest]\n")
		}
	}
}

func asExitError(err error, target **exec.ExitError) bool {
	for err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			*target = ee
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// protoSession is a minimal sequential JSON-lines client over the program's stdin/stdout.
type protoSession struct {
	cmd     *exec.Cmd
	stdin   *os.File
	scanner *bufio.Scanner
	stderr  *bytes.Buffer
}

func startNode(t *testing.T, bin, home string) *protoSession {
	t.Helper()
	cmd := exec.Command(bin, "node")
	cmd.Dir = packageDir(t)
	cmd.Env = append(os.Environ(), "HOME="+home)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start node binary: %v", err)
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 64*1024*1024)
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return &protoSession{cmd: cmd, stdin: stdin.(*os.File), scanner: scanner, stderr: stderr}
}

func (s *protoSession) call(t *testing.T, id, method string, params any) protoFrame {
	t.Helper()
	rawParams, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	frame := protoFrame{ID: id, Method: method, Params: rawParams}
	line, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	line = append(line, '\n')
	if _, err := s.stdin.Write(line); err != nil {
		t.Fatalf("write %s: %v", method, err)
	}
	if !s.scanner.Scan() {
		t.Fatalf("read %s response: scanner ended: %v; stderr: %s", method, s.scanner.Err(), s.stderr.String())
	}
	var resp protoFrame
	if err := json.Unmarshal(s.scanner.Bytes(), &resp); err != nil {
		t.Fatalf("decode %s response %q: %v", method, s.scanner.Text(), err)
	}
	if resp.ID != id {
		t.Fatalf("%s: response id %q, want %q", method, resp.ID, id)
	}
	return resp
}

func (s *protoSession) closeAndWait(t *testing.T) {
	t.Helper()
	_ = s.stdin.Close()
	done := make(chan error, 1)
	go func() { done <- s.cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("node program exited with %v; stderr: %s", err, s.stderr.String())
		}
	case <-time.After(10 * time.Second):
		_ = s.cmd.Process.Kill()
		t.Fatalf("node program did not exit after stdin closed; stderr: %s", s.stderr.String())
	}
}

func TestNodeProgramProtocolAndEmptyStderr(t *testing.T) {
	bin := buildNodeBinary(t)
	home := filepath.Join(packageDir(t), "testdata", "home")
	s := startNode(t, bin, home)

	// The handshake: protocol 1, and the id/version from the embedded manifest.
	init := s.call(t, "1", "initialize", map[string]any{"protocol": 1})
	if init.Error != nil {
		t.Fatalf("initialize error: %+v; stderr: %s", init.Error, s.stderr.String())
	}
	var initResult struct {
		Protocol int    `json:"protocol"`
		ID       string `json:"id"`
		Version  string `json:"version"`
	}
	if err := json.Unmarshal(init.Result, &initResult); err != nil {
		t.Fatal(err)
	}
	if initResult.Protocol != 1 || initResult.ID != "imessage" || initResult.Version != "1.0.0" {
		t.Fatalf("initialize result = %+v", initResult)
	}

	// A successful connector.list through the namespace adapter. On the Linux test host the program is not a Mac,
	// so the answer is the empty connector list; on the darwin build the same call returns the reader status.
	list := s.call(t, "2", "connector.list", map[string]any{})
	if list.Error != nil {
		t.Fatalf("connector.list error: %+v; stderr: %s", list.Error, s.stderr.String())
	}
	var listResult struct {
		Connectors []json.RawMessage `json:"connectors"`
	}
	if err := json.Unmarshal(list.Result, &listResult); err != nil {
		t.Fatalf("list result %s: %v", list.Result, err)
	}
	if len(listResult.Connectors) != 0 {
		// On a darwin host running this test (or a future mac CI) the synthetic HOME is used and the healthy
		// reader answers one entry; either shape is a successful call.
		t.Logf("connector.list returned %d entries: %s", len(listResult.Connectors), list.Result)
	}

	// A content call off a non-Mac is a coded protocol error frame, not a process error or a stderr line.
	chats := s.call(t, "3", "connector.chats", map[string]any{"id": "imessage", "limit": 2})
	if chats.Error == nil || chats.Error.Message != "no connector imessage on this machine" {
		t.Fatalf("connector.chats = %+v, want the non-Mac error", chats.Error)
	}

	s.closeAndWait(t)
	if got := strings.TrimSpace(s.stderr.String()); got != "" {
		t.Fatalf("the node program wrote to stderr on successful calls:\n%s", s.stderr.String())
	}
}
