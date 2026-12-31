package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension/host"
)

// Each unit has a unique file. Repeating a completed unit after restart fails the worker.
func serveDrainWorker() {
	dir := os.Getenv("DRAIN_WORK_DIR")
	mode := os.Getenv("DRAIN_WORK_MODE")
	checkpoint := filepath.Join(dir, "checkpoint")
	data, _ := os.ReadFile(checkpoint)
	next, _ := strconv.Atoi(string(data))
	var mu sync.Mutex
	paused, committing := false, false
	persist := func() {
		if err := os.WriteFile(checkpoint+".new", []byte(strconv.Itoa(next)), 0600); err != nil {
			panic(err)
		}
		if err := os.Rename(checkpoint+".new", checkpoint); err != nil {
			panic(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				mu.Lock()
				if !paused {
					f, err := os.OpenFile(filepath.Join(dir, strconv.Itoa(next)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
					if err != nil {
						panic(err)
					}
					f.Close()
					next++
				}
				mu.Unlock()
			}
		}
	}()
	_ = ext.Serve(ctx, os.Stdin, os.Stdout, ext.Program{ID: "worker", Version: "1.0.0",
		Drain: func(callCtx context.Context, req wire.DrainParams) (wire.DrainResult, error) {
			mu.Lock()
			switch req.Action {
			case wire.DrainActionDrain:
				paused = true
				if mode == "once" && req.Reason == "manager_shutdown" {
					mu.Unlock()
					return wire.DrainResult{}, fmt.Errorf("duplicate shutdown request")
				}
				if mode == "stall" {
					mu.Unlock()
					<-callCtx.Done()
					return wire.DrainResult{}, callCtx.Err()
				}
				if mode == "commit" && !committing {
					committing = true
					delay := 1500 * time.Millisecond
					if raw := os.Getenv("DRAIN_COMMIT_MS"); raw != "" {
						if ms, err := strconv.Atoi(raw); err == nil && ms > 0 {
							delay = time.Duration(ms) * time.Millisecond
						}
					}
					go func() {
						commit := time.NewTimer(delay)
						defer commit.Stop()
						select {
						case <-ctx.Done():
							return
						case <-commit.C:
						}
						mu.Lock()
						persist()
						committing = false
						mu.Unlock()
					}()
				} else if !committing {
					persist()
				}
			case wire.DrainActionStatus:
				if mode == "active" && (req.TimeoutMS <= 0 || req.TimeoutMS > 2000) {
					mu.Unlock()
					return wire.DrainResult{}, fmt.Errorf("invalid status timeout %d", req.TimeoutMS)
				}
			case wire.DrainActionResume:
				paused = false
				if mode == "active" {
					committing = true
				}
			}
			defer mu.Unlock()
			return wire.DrainResult{Drained: paused && !committing, SafeToCutover: !committing, Committing: committing, Resumed: !paused, Detail: strconv.Itoa(next)}, nil
		}})
}

func drainTestManager(t *testing.T) *Manager {
	h := newTestManager(t)
	h.extensions = newExtensions(t.TempDir(), nil, t.Logf)
	return h
}

func startDrainWorker(t *testing.T, h *Manager, id, dir, mode string) *host.Proc {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ps := h.extensions
	ctx := ps.processCtx
	if ctx == nil {
		ctx = t.Context()
	}
	proc := host.Start(ctx, host.Spec{ID: id, Command: self, Startup: true, RPC: true, Env: []string{
		"PERSONA_TEST_PLUGIN=drain", "DRAIN_WORK_DIR=" + dir, "DRAIN_WORK_MODE=" + mode,
	}})
	t.Cleanup(proc.Stop)
	ps.mu.Lock()
	ps.byID[id] = &hubExtension{id: id, proc: proc}
	ps.mu.Unlock()
	waitLong(t, "worker ready", proc.Ready)
	return proc
}

func waitDrainUnit(t *testing.T, dir string, n int) {
	t.Helper()
	waitLong(t, "completed work unit", func() bool { _, err := os.Stat(filepath.Join(dir, strconv.Itoa(n))); return err == nil })
}

func drainCheckpoint(t *testing.T, dir string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "checkpoint"))
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(string(b))
	if err != nil || n < 1 {
		t.Fatalf("invalid checkpoint %q", b)
	}
	return n
}

func TestDrainCheckpointRestart(t *testing.T) {
	h := drainTestManager(t)
	dir := t.TempDir()
	p := startDrainWorker(t, h, "worker", dir, "")
	waitDrainUnit(t, dir, 2)
	report := h.DrainExtensions(t.Context(), ExtensionDrainRequest{TimeoutMS: 200})
	if !report.AllSafe || !report.Drained || len(report.Extensions) != 1 {
		t.Fatalf("checkpoint: %+v", report)
	}
	n := drainCheckpoint(t, dir)
	p.Stop()
	startDrainWorker(t, h, "worker", dir, "")
	waitDrainUnit(t, dir, n+1)
	if got := h.DrainStatus(t.Context(), nil); !got.AllSafe || got.Drained {
		t.Fatalf("restarted: %+v", got)
	}
}

func TestDrainCommitWindow(t *testing.T) {
	h := drainTestManager(t)
	dir := t.TempDir()
	startDrainWorker(t, h, "worker", dir, "commit")
	waitDrainUnit(t, dir, 1)
	start := time.Now()
	report := h.DrainExtensions(t.Context(), ExtensionDrainRequest{TimeoutMS: 5000})
	if !report.AllSafe || !report.Drained || report.TimedOut || time.Since(start) < 1500*time.Millisecond {
		t.Fatalf("cutover: %+v", report)
	}
	if strconv.Itoa(drainCheckpoint(t, dir)) != report.Extensions[0].Result.Detail {
		t.Fatal("commit was incomplete")
	}
}

func TestDrainDeadlineAndResume(t *testing.T) {
	h := drainTestManager(t)
	dir := t.TempDir()
	startDrainWorker(t, h, "blocked", t.TempDir(), "stall")
	startDrainWorker(t, h, "worker", dir, "")
	waitDrainUnit(t, dir, 1)
	start := time.Now()
	report := h.DrainExtensions(t.Context(), ExtensionDrainRequest{TimeoutMS: 300})
	if !report.TimedOut || report.AllSafe || len(report.Extensions) != 2 || !report.Extensions[1].Result.Drained || time.Since(start) > time.Second {
		t.Fatalf("deadline: %+v", report)
	}
	n := drainCheckpoint(t, dir)
	got := h.ResumeExtensions(t.Context(), []string{"worker"})
	if len(got.Extensions) != 1 || !got.Extensions[0].Result.Resumed {
		t.Fatalf("resume: %+v", got)
	}
	waitDrainUnit(t, dir, n+1)
}

func TestDrainOnManagerShutdown(t *testing.T) {
	h := newRunOrderTestManager(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	select {
	case <-h.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("manager start timed out")
	}
	dir := t.TempDir()
	startDrainWorker(t, h, "worker", dir, "")
	waitDrainUnit(t, dir, 1)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("manager shutdown timed out")
	}
	drainCheckpoint(t, dir)
}

func TestShutdownDrainGraceBoundsAndIdleFastPath(t *testing.T) {
	if shutdownDrainGrace != 8*time.Second {
		t.Fatalf("shutdownDrainGrace = %v, want 8s", shutdownDrainGrace)
	}
	// Must stay well below systemd TimeoutStopSec=20s so stopExtensions() still has room to close stdin / SIGTERM.
	if shutdownDrainGrace >= 20*time.Second-host.StopGrace {
		t.Fatalf("shutdownDrainGrace = %v leaves insufficient stop margin inside 20s TimeoutStopSec", shutdownDrainGrace)
	}
	h := drainTestManager(t)
	dir := t.TempDir()
	startDrainWorker(t, h, "worker", dir, "")
	waitDrainUnit(t, dir, 1)
	start := time.Now()
	report := h.DrainExtensions(t.Context(), ExtensionDrainRequest{
		Reason:    "manager_shutdown",
		TimeoutMS: int(shutdownDrainGrace.Milliseconds()),
	})
	elapsed := time.Since(start)
	if !report.AllSafe || !report.Drained || report.TimedOut {
		t.Fatalf("idle manager_shutdown drain: %+v", report)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("idle manager_shutdown drain took %v, expected fast return", elapsed)
	}
}

func TestDrainOnManagerShutdownWaitsForInFlightCommit(t *testing.T) {
	t.Setenv("DRAIN_COMMIT_MS", "4500")
	h := newRunOrderTestManager(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	select {
	case <-h.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("manager start timed out")
	}
	dir := t.TempDir()
	startDrainWorker(t, h, "worker", dir, "commit")
	waitDrainUnit(t, dir, 1)
	start := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("manager shutdown timed out")
	}
	if elapsed := time.Since(start); elapsed < 4*time.Second {
		t.Fatalf("manager shutdown returned in %v before 4.5s commit finished", elapsed)
	}
	drainCheckpoint(t, dir)
}

func drainRequest(mux http.Handler, as principal, method, path, body string) int {
	r, rec := httptest.NewRequest(method, "/api/v1/extensions/-/"+path, strings.NewReader(body)), httptest.NewRecorder()
	mux.ServeHTTP(rec, r.WithContext(withPrincipal(r.Context(), as)))
	return rec.Code
}

func TestDrainRoutesAndCLI(t *testing.T) {
	h := drainTestManager(t)
	mux := http.NewServeMux()
	h.extensionRoutes(mux)
	admin, owner := principal{Admin: true, Role: roleFull}, principal{Owner: true, Role: roleFull}
	for _, tc := range []struct {
		method, path string
		as           principal
		want         int
	}{{"POST", "drain", admin, 403}, {"GET", "drain-status", admin, 403}, {"GET", "drain", owner, 405}, {"POST", "drain-status", owner, 405}} {
		if code := drainRequest(mux, tc.as, tc.method, tc.path, "{}"); code != tc.want {
			t.Fatalf("%+v: %d", tc, code)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if assistantwire.NamedManager(r) != assistantwire.AssistantID {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+h.cfg.Token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), principal{Owner: true, Role: roleFull})))
	}))
	defer srv.Close()
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_LISTEN", "")
	config := fmt.Sprintf(`{"listen":%q,"token":%q}`, strings.TrimPrefix(srv.URL, "http://"), h.cfg.Token)
	if err := os.WriteFile(filepath.Join(home, "hub.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	startDrainWorker(t, h, "worker", t.TempDir(), "active")
	for _, action := range []string{"", "--status", "--resume"} {
		args := []string{"drain", "--manager", assistantwire.AssistantID, "--timeout", "2s", "--id", "worker", "--json"}
		if action != "" {
			args = append(args, action)
		}
		var out, diagnostic bytes.Buffer
		if err := ExtensionCommand(t.Context(), args, nil, &out, &diagnostic); err != nil {
			t.Fatal(err)
		}
		if action == "--status" && diagnostic.Len() != 0 {
			t.Fatalf("read-only command printed target %q", diagnostic.String())
		}
		var report ExtensionDrainReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil || len(report.Extensions) != 1 || report.AllSafe != (action != "--resume") || report.Extensions[0].Result.Resumed != (action == "--resume") {
			t.Fatalf("response %s: %v", out.String(), err)
		}
	}
	if _, err := checkExtensionArgs([]string{"drain", "--manager", "  "}); err == nil {
		t.Fatal("empty manager could select another owner")
	}
	if _, err := checkExtensionArgs([]string{"drain", "--status", "--resume"}); err == nil {
		t.Fatal("accepted conflicting actions")
	}
}

func TestInvalidDrainRequests(t *testing.T) {
	h := drainTestManager(t)
	mux := http.NewServeMux()
	h.extensionRoutes(mux)
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "drain", `{"action":"other"}`},
		{"POST", "drain", `{"action":"drain","extension_id":"worker"}`},
		{"POST", "drain", `{"recording_writer":"legacy"}`},
		{"POST", "drain", `{"timeout_ms":-1}`},
		{"POST", "drain", `{"timeout_ms":600001}`},
		{"GET", "drain-status?timeout_ms=bad", ""},
		{"GET", "drain-status?timeout_ms=-1", ""},
		{"GET", "drain-status?timeout_ms=600001", ""},
	} {
		if code := drainRequest(mux, principal{Owner: true, Role: roleFull}, tc.method, tc.path, tc.body); code != http.StatusBadRequest {
			t.Errorf("%s %s returned %d", tc.path, tc.body, code)
		}
	}
}

func TestDrainConcurrentResume(t *testing.T) {
	h := drainTestManager(t)
	dir := t.TempDir()
	startDrainWorker(t, h, "worker", dir, "commit")
	waitDrainUnit(t, dir, 1)
	done := make(chan ExtensionDrainReport, 1)
	go func() { done <- h.DrainExtensions(t.Context(), ExtensionDrainRequest{TimeoutMS: 5000}) }()
	waitLong(t, "commit in progress", func() bool {
		status := h.DrainStatus(t.Context(), nil)
		return len(status.Extensions) == 1 && status.Extensions[0].Result.Committing
	})
	resumed := h.ResumeExtensions(t.Context(), nil)
	report := <-done
	if resumed.AllSafe || len(resumed.Extensions) != 1 || !resumed.Extensions[0].Result.Resumed {
		t.Fatalf("resume during commit: %+v", resumed)
	}
	if !report.AllSafe || report.Drained || report.TimedOut {
		t.Fatalf("late status: %+v", report)
	}
	waitDrainUnit(t, dir, drainCheckpoint(t, dir)+1)
}

func TestShutdownSkipsPreDrainedWorker(t *testing.T) {
	h := drainTestManager(t)
	startDrainWorker(t, h, "worker", t.TempDir(), "once")
	before := h.DrainExtensions(t.Context(), ExtensionDrainRequest{})
	after := h.DrainExtensions(t.Context(), ExtensionDrainRequest{Reason: "manager_shutdown"})
	if !before.Drained || !after.Drained || len(after.Extensions) != 1 || !after.Extensions[0].Supported {
		t.Fatalf("before %+v after %+v", before, after)
	}
}

func TestDrainSkipsStartingAndHTTPOnly(t *testing.T) {
	h := drainTestManager(t)
	starting := host.Start(t.Context(), host.Spec{ID: "starting", Startup: true, RPC: true, Check: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }})
	defer starting.Stop()
	socket := filepath.Join(shortTempDir(t), "worker.sock")
	ctx, cancel := context.WithCancel(t.Context())
	serve, err := ext.BindHTTP(ctx, socket, http.NotFoundHandler())
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- serve() }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	httpOnly := host.Start(t.Context(), host.Spec{ID: "http", Startup: true, HTTP: true, Socket: socket, Attached: true})
	defer httpOnly.Stop()
	waitLong(t, "HTTP worker ready", httpOnly.Ready)
	h.extensions.byID["starting"] = &hubExtension{proc: starting}
	h.extensions.byID["http"] = &hubExtension{proc: httpOnly}
	report := h.DrainExtensions(t.Context(), ExtensionDrainRequest{TimeoutMS: 200})
	if state, _ := starting.Status(); state != host.StateStarting || !report.AllSafe || len(report.Extensions) != 1 || report.Extensions[0].ID != "http" || report.Extensions[0].Supported {
		t.Fatalf("state=%s report=%+v", state, report)
	}
}

func TestResumeRejectsIncompleteReports(t *testing.T) {
	for _, report := range []ExtensionDrainReport{
		{AllSafe: true, TimedOut: true},
		{AllSafe: true, Extensions: []ExtensionDrainItem{{Error: "unavailable"}}},
		{AllSafe: true, Extensions: []ExtensionDrainItem{{Supported: true}}},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, report) }))
		client := extensionClient{cfg: &Config{Listen: strings.TrimPrefix(srv.URL, "http://")}}
		err := client.drain(t.Context(), extensionInvocation{options: []string{"--resume"}}, new(bytes.Buffer))
		srv.Close()
		if err == nil {
			t.Fatalf("accepted incomplete resume: %+v", report)
		}
	}
}

// A program that was asked to drain takes no more work, so whatever meets the apply that asked, the program is stopped
// or takes work again. An apply over another runtime than the present one, as a late sandbox retry is, leaves this alone.
func TestAnApplyLeavesNoDrainedProgram(t *testing.T) {
	h, _ := extensionTestHub(t)
	ps := h.extensions
	self, _ := os.Executable()
	dir := declarativePackage(t, fmt.Sprintf(`{"manifest_version":1,"id":"worker","name":"W","version":"1.0.0","engines":{"plugin_protocol":1},"runtime":{"command":{%q:"run"}},
		"activation_events":["on_startup"],"upgrade":{"writer_drain":true},"contributes":{"connectors":[{"id":"worker","name":"W","capabilities":["status"]}]}}`, runtime.GOOS+"-"+runtime.GOARCH))
	if err := os.WriteFile(filepath.Join(dir, "run"), fmt.Appendf(nil, "#!/bin/sh\nDRAIN_WORK_DIR=$(mktemp -d '%s/XXXXXX') PERSONA_TEST_PLUGIN=drain exec '%s'\n", dir, self), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := ps.reg.AddDevContext(t.Context(), dir, nil, nil); err != nil {
		t.Fatal(err)
	}
	try := func(rt rapid.TB, over, meets string) {
		var now *hubExtension
		waitLong(t, "the program", func() bool { now = ps.runtimeAt("worker"); return now != nil && now.proc != nil && now.proc.Ready() })
		old := map[string]*hubExtension{"the present": now, "a past": {id: "worker"}}[over]
		unlock, done := ps.lockRuntime("worker"), make(chan struct{})
		go func() { defer close(done); ps.applyOver(t.Context(), "worker", old) }()
		waitLong(t, "the apply", func() bool { ps.mu.Lock(); defer ps.mu.Unlock(); return ps.runtimeLocks["worker"].refs > 1 })
		swap := &packageSwapDrain{ps: ps, barriers: []string{"worker"}}
		switch meets {
		case "a package swap":
			ps.holdPackageSwap("worker", ps.reg.SnapshotExact("worker"))
		case "another apply":
			ps.applyRuntime(t.Context(), "worker", nil)
		}
		unlock()
		<-done
		swap.Abort()
		res, runs, err := now.proc.Drain(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus})
		if runs && (err != nil || res.Drained) || !runs && over == "a past" && meets != "another apply" {
			rt.Fatalf("over %s runtime, met by %s: runs %v, %+v, %v", over, meets, runs, res, err)
		}
	}
	try(t, "a past", "nothing") // the case this was found with
	rapid.Check(t, func(rt *rapid.T) {
		try(rt, rapid.SampledFrom([]string{"any", "the present", "a past"}).Draw(rt, "over"),
			rapid.SampledFrom([]string{"nothing", "a package swap", "another apply"}).Draw(rt, "meets"))
	})
}
