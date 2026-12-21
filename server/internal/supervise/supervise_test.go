//go:build unix

package supervise

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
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
	"time"

	"github.com/nwverse/persona/server/internal/managerconf"
)

// The test binary stands in for the hub and the manager (`hub run` and persona-hub's `run`, `assistant`) when
// SUPERVISE_TEST_DIR is set: it notes each start (its pid and PERSONA_ASSISTANT_DEPLOY) in <dir>/<role>.starts and
// the program and arguments it ran as in <dir>/<role>.programs, exits with the code in <dir>/<role>.exit when that
// file shows up (taking it), stops on SIGTERM unless <dir>/<role>.stubborn is there.
func TestMain(m *testing.M) {
	dir := os.Getenv("SUPERVISE_TEST_DIR")
	if dir != "" && len(os.Args) > 1 {
		switch os.Args[1] {
		case "hub", "run":
			child(dir, "hub")
		case "assistant":
			child(dir, "assistant")
		}
	}
	os.Exit(m.Run())
}

// child is the fake hub or manager. It catches SIGTERM before it writes <role>.starts: the tests stop it as soon as
// they see that file.
func child(dir, role string) {
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	f, err := os.OpenFile(filepath.Join(dir, role+".starts"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(9)
	}
	fmt.Fprintf(f, "%d %s\n", os.Getpid(), os.Getenv("PERSONA_ASSISTANT_DEPLOY"))
	f.Close()
	if f, err := os.OpenFile(filepath.Join(dir, role+".programs"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintf(f, "%s %s\n", filepath.Base(os.Args[0]), strings.Join(os.Args[1:], " "))
		f.Close()
	}
	if _, err := os.Stat(filepath.Join(dir, role+".spawn")); err == nil { // leave something behind: a process of its own
		gc := exec.Command("sleep", "30")
		if _, err := os.Stat(filepath.Join(dir, role+".spawn-group")); err == nil { // in a group of its own (an extension)
			gc.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		}
		if gc.Start() == nil {
			_ = os.WriteFile(filepath.Join(dir, role+".grandchild"), []byte(strconv.Itoa(gc.Process.Pid)), 0o600)
		}
	}
	for {
		select {
		case <-term:
			if _, err := os.Stat(filepath.Join(dir, role+".stubborn")); err != nil {
				os.Exit(0)
			}
		case <-time.After(5 * time.Millisecond):
			exitFile := filepath.Join(dir, role+".exit")
			if b, err := os.ReadFile(exitFile); err == nil {
				_ = os.Remove(exitFile)
				code, _ := strconv.Atoi(strings.TrimSpace(string(b)))
				os.Exit(code)
			}
		}
	}
}

// syncBuffer is the supervisor's log, written from several goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type fixture struct {
	e        *env
	dir      string // the children's notes
	out      *syncBuffer
	mu       sync.Mutex
	execs    int
	execd    string // the last exec's program and arguments
	binds    []string
	bindErrs []error // what the next binds answer (nil after)
	pauses   map[string][]time.Duration
}

func newFixture(t *testing.T, hubJSON string) *fixture {
	t.Helper()
	old := []time.Duration{backoffFirst, backoffMost, steadyAfter, stopWait, bindRetry, modeRecheck, bindRetryMost}
	t.Cleanup(func() {
		backoffFirst, backoffMost, steadyAfter, stopWait, bindRetry, modeRecheck, bindRetryMost = old[0], old[1], old[2], old[3], old[4], old[5], old[6]
	})
	bindRetryMost = time.Second
	backoffFirst, backoffMost, steadyAfter, stopWait, bindRetry, modeRecheck =
		10*time.Millisecond, 40*time.Millisecond, time.Hour, 2*time.Second, 20*time.Millisecond, 20*time.Millisecond
	t.Setenv("PERSONA_LISTEN", "")
	t.Setenv(SeparateEnv, "")
	t.Setenv("PERSONA_SPLIT_PROGRAMS", "")
	home, dir := t.TempDir(), t.TempDir()
	if hubJSON != "" {
		if err := os.WriteFile(filepath.Join(home, "hub.json"), []byte(hubJSON), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f := &fixture{dir: dir, out: &syncBuffer{}, pauses: map[string][]time.Duration{}}
	f.e = &env{self: os.Args[0], home: home, out: f.out,
		paused: func(name string, d time.Duration) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.pauses[name] = append(f.pauses[name], d)
		},
		environ: append(os.Environ(), "SUPERVISE_TEST_DIR="+dir),
		execHub: func(bin string, args, _ []string) error {
			f.mu.Lock()
			f.execs++
			f.execd = filepath.Base(bin) + " " + strings.Join(args, " ")
			f.mu.Unlock()
			return nil
		},
		bind: func(_ context.Context, hubURL string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.binds = append(f.binds, hubURL)
			if len(f.bindErrs) > 0 {
				err := f.bindErrs[0]
				f.bindErrs = f.bindErrs[1:]
				return err
			}
			return nil
		}}
	return f
}

// paused is the pauses program name made so far, in order.
func (f *fixture) paused(name string) []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.pauses[name])
}

// starts are the starts of role: pid and PERSONA_ASSISTANT_DEPLOY each.
func (f *fixture) starts(role string) [][2]string {
	b, _ := os.ReadFile(filepath.Join(f.dir, role+".starts"))
	var out [][2]string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "" {
			continue
		}
		pid, deploy, _ := strings.Cut(l, " ")
		out = append(out, [2]string{pid, deploy})
	}
	return out
}

// stop makes role exit with code.
func (f *fixture) stop(t *testing.T, role string, code int) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, role+".exit"), []byte(strconv.Itoa(code)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// running runs fn (the supervisor) until stop is called, which cancels it and waits for it to return.
func running(t *testing.T, fn func(ctx context.Context) error) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- fn(ctx) }()
	return func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(15 * time.Second):
			t.Fatal("the supervisor did not return")
			return nil
		}
	}
}

// Not a service: the supervisor becomes the hub (exec), as the container was before; it starts nothing itself.
func TestChildModeIsTheHubAsBefore(t *testing.T) {
	for _, hubJSON := range []string{"", `{"token":"t"}`, `{"assistant":{"mode":"child"}}`, `{"assistant":{"mode":"service","external":true}}`} {
		f := newFixture(t, hubJSON)
		if err := f.e.hubContainer(context.Background()); err != nil || f.execs != 1 || len(f.starts("hub")) != 0 || len(f.binds) != 0 ||
			f.execd != filepath.Base(os.Args[0])+" hub run" {
			t.Fatalf("%s: err %v, execs %d %q, starts %v, binds %v", hubJSON, err, f.execs, f.execd, f.starts("hub"), f.binds)
		}
	}
}

// programs are the programs and arguments role ran as, one a start.
func (f *fixture) programs(role string) []string {
	b, _ := os.ReadFile(filepath.Join(f.dir, role+".programs"))
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// split puts the test binary as personad, persona-hub and persona-manager in a directory of its own, personad the
// supervisor's self, each answering `version -v` with builds[name] ("persona 1.0 abc" when not there).
func (f *fixture) split(t *testing.T, builds map[string]string) {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"personad", "persona-hub", "persona-manager"} {
		if err := os.Symlink(os.Args[0], filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	f.e.self = filepath.Join(dir, "personad")
	f.e.version = func(_ context.Context, p string) (string, error) {
		if b, ok := builds[filepath.Base(p)]; ok {
			return b, nil
		}
		return "persona 1.0 abc", nil
	}
}

// The image's programs of the same build: the hub runs as `persona-hub run` and the built-in manager as
// `persona-manager assistant`, side by side, or the hub alone (exec) when it starts the manager itself.
func TestSplitPrograms(t *testing.T) {
	f := newFixture(t, `{"assistant":{"mode":"service"}}`)
	f.split(t, nil)
	stop := running(t, f.e.hubContainer)
	waitFor(t, "both started", func() bool { return len(f.starts("hub")) == 1 && len(f.starts("assistant")) == 1 })
	_ = stop()
	if h, m := f.programs("hub"), f.programs("assistant"); len(h) != 1 || h[0] != "persona-hub run" || len(m) != 1 || m[0] != "persona-manager assistant" {
		t.Fatalf("hub %v, manager %v", h, m)
	}

	f = newFixture(t, `{"assistant":{"mode":"child"}}`)
	f.split(t, nil)
	if err := f.e.hubContainer(context.Background()); err != nil || f.execd != "persona-hub run" {
		t.Fatalf("%v %q", err, f.execd)
	}

	f = newFixture(t, `{"assistant":{"mode":"service"}}`)
	f.split(t, nil)
	stop = running(t, func(ctx context.Context) error { return f.e.managerOnly(ctx, "http://hub:18660") })
	waitFor(t, "the manager", func() bool { return len(f.starts("assistant")) == 1 })
	_ = stop()
	if m := f.programs("assistant"); len(m) != 1 || m[0] != "persona-manager assistant" {
		t.Fatalf("manager %v", m)
	}
}

// PERSONA_SPLIT_PROGRAMS=0 keeps both on personad, and asks nothing of the others; one of another build is passed
// over, saying why.
func TestSplitProgramsOff(t *testing.T) {
	f := newFixture(t, `{"assistant":{"mode":"service"}}`)
	f.split(t, nil)
	asked := false
	f.e.version = func(context.Context, string) (string, error) { asked = true; return "persona 1.0 abc", nil }
	t.Setenv("PERSONA_SPLIT_PROGRAMS", "0")
	stop := running(t, f.e.hubContainer)
	waitFor(t, "both started", func() bool { return len(f.starts("hub")) == 1 && len(f.starts("assistant")) == 1 })
	_ = stop()
	if h, m := f.programs("hub"), f.programs("assistant"); len(h) != 1 || h[0] != "personad hub run" || len(m) != 1 || m[0] != "personad assistant" || asked {
		t.Fatalf("hub %v, manager %v, asked %v", h, m, asked)
	}

	t.Setenv("PERSONA_SPLIT_PROGRAMS", "")
	f = newFixture(t, `{"assistant":{"mode":"service"}}`)
	f.split(t, map[string]string{"persona-manager": "persona 0.9 old"})
	stop = running(t, f.e.hubContainer)
	waitFor(t, "both started", func() bool { return len(f.starts("hub")) == 1 && len(f.starts("assistant")) == 1 })
	_ = stop()
	if h, m := f.programs("hub"), f.programs("assistant"); len(h) != 1 || h[0] != "persona-hub run" || len(m) != 1 || m[0] != "personad assistant" ||
		!strings.Contains(f.out.String(), "persona-manager is another build") || !strings.Contains(f.out.String(), "running personad assistant instead") {
		t.Fatalf("hub %v, manager %v\n%s", h, m, f.out.String())
	}
}

// Service mode: the hub and the built-in manager (deploy service, bound first at the hub's loopback address) side by
// side; whichever stops starts again, and the other is left running; a stop stops both.
func TestServiceModeRunsBothAndRestartsOnlyTheOneThatStopped(t *testing.T) {
	f := newFixture(t, `{"listen":":18765","assistant":{"mode":"service"}}`)
	stop := running(t, f.e.hubContainer)
	waitFor(t, "both started", func() bool { return len(f.starts("hub")) == 1 && len(f.starts("assistant")) == 1 })
	if m := f.starts("assistant")[0]; m[1] != "service" {
		t.Fatalf("manager deploy %q", m[1])
	}
	hubPID := f.starts("hub")[0][0]

	f.stop(t, "assistant", 1)
	waitFor(t, "the manager again", func() bool { return len(f.starts("assistant")) == 2 })
	if h := f.starts("hub"); len(h) != 1 || h[0][0] != hubPID {
		t.Fatalf("the hub was restarted too: %v", h)
	}
	mgrPID := f.starts("assistant")[1][0]
	f.stop(t, "hub", 0) // even a clean exit (an admin's restart): started again
	waitFor(t, "the hub again", func() bool { return len(f.starts("hub")) == 2 })
	if m := f.starts("assistant"); len(m) != 2 || m[1][0] != mgrPID {
		t.Fatalf("the manager was restarted too: %v", m)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	for _, pid := range []string{f.starts("hub")[1][0], mgrPID} {
		n, _ := strconv.Atoi(pid)
		if syscall.Kill(n, 0) == nil {
			t.Errorf("pid %d still runs after the stop", n)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.binds) != 2 || f.binds[0] != "http://127.0.0.1:18765" {
		t.Fatalf("binds %v (one before each start of the manager)", f.binds)
	}
	log := f.out.String()
	if !strings.Contains(log, "manager stopped (exit status 1): starting it again in 10ms; the other runs on") {
		t.Fatalf("log:\n%s", log)
	}
}

// A program that keeps stopping waits longer each time, up to backoffMost.
func TestBackoffGrows(t *testing.T) {
	f := newFixture(t, `{"assistant":{"mode":"service"}}`)
	stop := running(t, f.e.hubContainer)
	for i := 1; i <= 4; i++ {
		waitFor(t, "the manager", func() bool { return len(f.starts("assistant")) == i })
		f.stop(t, "assistant", 3)
	}
	waitFor(t, "the manager again", func() bool { return len(f.starts("assistant")) == 5 })
	_ = stop()
	ms := time.Millisecond
	if got, want := f.paused("manager"), []time.Duration{10 * ms, 20 * ms, 40 * ms, 40 * ms}; !slices.Equal(got, want) {
		t.Fatalf("pauses %v, want %v (doubling up to backoffMost)", got, want)
	}
}

// A binding that fails is said and tried again; the manager starts once it works, the hub runs all along.
func TestBindingRetried(t *testing.T) {
	f := newFixture(t, `{"assistant":{"mode":"service"}}`)
	f.bindErrs = []error{errors.New("the hub did not answer"), errors.New("still not")}
	stop := running(t, f.e.hubContainer)
	// Both: the hub starts alongside the bindings, and its child records that start on its own time (#18811).
	waitFor(t, "both started", func() bool { return len(f.starts("hub")) == 1 && len(f.starts("assistant")) == 1 })
	_ = stop()
	if h := f.starts("hub"); len(h) != 1 {
		t.Fatalf("hub starts %v", h)
	}
	if log := f.out.String(); strings.Count(log, "manager: the hub did not answer; trying again") != 1 || !strings.Contains(log, "still not") {
		t.Fatalf("log:\n%s", log)
	}
}

// The built-in manager in a container of its own: the hub's container runs the hub alone.
func TestSeparateManager(t *testing.T) {
	f := newFixture(t, `{"assistant":{"mode":"service"}}`)
	t.Setenv(SeparateEnv, "separate")
	stop := running(t, f.e.hubContainer)
	waitFor(t, "the hub", func() bool { return len(f.starts("hub")) == 1 })
	time.Sleep(100 * time.Millisecond)
	_ = stop()
	if len(f.starts("assistant")) != 0 || len(f.binds) != 0 {
		t.Fatalf("a manager here: %v %v", f.starts("assistant"), f.binds)
	}
}

// --manager-only: waits while the hub starts its own child, then runs the built-in manager bound to --hub.
func TestManagerOnly(t *testing.T) {
	f := newFixture(t, `{"assistant":{"mode":"child"}}`)
	stop := running(t, func(ctx context.Context) error { return f.e.managerOnly(ctx, "http://hub:18660") })
	time.Sleep(100 * time.Millisecond)
	if len(f.starts("assistant")) != 0 {
		t.Fatal("started in child mode")
	}
	if err := os.WriteFile(filepath.Join(f.e.home, "hub.json"), []byte(`{"assistant":{"mode":"service"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the manager", func() bool { return len(f.starts("assistant")) == 1 })
	_ = stop()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.binds) != 1 || f.binds[0] != "http://hub:18660" || len(f.starts("hub")) != 0 ||
		!strings.Contains(f.out.String(), "assistant.mode is not service") {
		t.Fatalf("binds %v, hub %v\n%s", f.binds, f.starts("hub"), f.out.String())
	}
}

// A program that does not stop on SIGTERM is killed after stopWait.
func TestStubbornProgramKilled(t *testing.T) {
	f := newFixture(t, `{"assistant":{"mode":"service"}}`)
	stopWait = 200 * time.Millisecond
	if err := os.WriteFile(filepath.Join(f.dir, "assistant.stubborn"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stop := running(t, f.e.hubContainer)
	waitFor(t, "both", func() bool { return len(f.starts("hub")) == 1 && len(f.starts("assistant")) == 1 })
	began := time.Now()
	_ = stop()
	if time.Since(began) < stopWait || !strings.Contains(f.out.String(), "manager did not stop within 200ms: killing it") {
		t.Fatalf("took %s\n%s", time.Since(began), f.out.String())
	}
}

// The hub's address on this machine is managerconf.LocalHubURL of its listen address (the hub and the manager use it
// too); the supervisor takes the default one for a listen address without a port as well.
func TestLoopback(t *testing.T) {
	for listen, want := range map[string]string{"": "http://127.0.0.1:18660", ":18765": "http://127.0.0.1:18765",
		"0.0.0.0:19000": "http://127.0.0.1:19000", "[::]:19001": "http://127.0.0.1:19001", "[fd00::20]:19002": "http://[fd00::20]:19002"} {
		if got := managerconf.LocalHubURL(listen); got != want {
			t.Errorf("LocalHubURL %q: %s, want %s", listen, got, want)
		}
		if got := loopback(listen); got != want {
			t.Errorf("%q: %s, want %s", listen, got, want)
		}
	}
	for _, listen := range []string{":", "192.0.2.1:", "[::]:"} {
		if got := loopback(listen); got != "http://127.0.0.1:18660" {
			t.Errorf("%q: %s, want the default address", listen, got)
		}
	}
}

// The hub starts again with another mode in hub.json (manager-mode, then an admin's restart of the hub): the
// supervisor stops everything and says why, so that the container starts again and decides anew.
func TestModeChangeStopsTheSupervisor(t *testing.T) {
	f := newFixture(t, `{"assistant":{"mode":"service"}}`)
	done := make(chan error, 1)
	go func() { done <- f.e.hubContainer(context.Background()) }()
	waitFor(t, "both", func() bool { return len(f.starts("hub")) == 1 && len(f.starts("assistant")) == 1 })
	if err := os.WriteFile(filepath.Join(f.e.home, "hub.json"), []byte(`{"assistant":{"mode":"child"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.stop(t, "hub", 0)
	select {
	case err := <-done:
		if !errors.Is(err, errChanged) || !errors.Is(err, ErrStopped) || len(f.starts("hub")) != 1 ||
			!strings.Contains(f.out.String(), "assistant.mode or listen address changed") {
			t.Fatalf("err %v, hub starts %d\n%s", err, len(f.starts("hub")), f.out.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the supervisor did not stop")
	}
	pid, _ := strconv.Atoi(f.starts("assistant")[0][0])
	if syscall.Kill(pid, 0) == nil {
		t.Fatal("the manager still runs")
	}
}

// A binding that keeps failing waits longer each time.
func TestBindRetryGrows(t *testing.T) {
	f := newFixture(t, `{"assistant":{"mode":"service"}}`)
	f.bindErrs = []error{errors.New("e1"), errors.New("e2"), errors.New("e3")}
	stop := running(t, f.e.hubContainer)
	waitFor(t, "the manager", func() bool { return len(f.starts("assistant")) == 1 })
	_ = stop()
	ms := time.Millisecond
	if got, want := f.paused("manager"), []time.Duration{20 * ms, 40 * ms, 80 * ms}; !slices.Equal(got, want) {
		t.Fatalf("pauses %v, want %v (bindRetry, doubling)", got, want)
	}
}

// A program that ran steadily for steadyAfter starts again after the first pause, not a grown one.
func TestBackoffResetsAfterASteadyRun(t *testing.T) {
	f := newFixture(t, `{"assistant":{"mode":"service"}}`)
	steadyAfter = 150 * time.Millisecond
	stop := running(t, f.e.hubContainer)
	waitFor(t, "the manager", func() bool { return len(f.starts("assistant")) == 1 })
	f.stop(t, "assistant", 1) // quick: 10ms, then 20ms
	waitFor(t, "the manager again", func() bool { return len(f.starts("assistant")) == 2 })
	time.Sleep(250 * time.Millisecond) // steady now
	f.stop(t, "assistant", 1)
	waitFor(t, "the manager a third time", func() bool { return len(f.starts("assistant")) == 3 })
	_ = stop()
	if got, want := f.paused("manager"), []time.Duration{backoffFirst, backoffFirst}; !slices.Equal(got, want) {
		t.Fatalf("pauses %v, want %v (the first pause again after a steady run)", got, want)
	}
}

// What a program leaves behind when it stops (a process of its own) is killed with its session: in its process group,
// or (on Linux) in a group of its own, as an extension's program is.
func TestLeftoversKilled(t *testing.T) {
	t.Run("group", func(t *testing.T) { testLeftoversKilled(t, false) })
	t.Run("own group", func(t *testing.T) {
		if self, _ := os.Readlink("/proc/self"); runtime.GOOS != "linux" || self != strconv.Itoa(os.Getpid()) {
			t.Skip("sessionMembers lists a session's processes on Linux only, with this pid namespace's /proc")
		}
		testLeftoversKilled(t, true)
	})
}

func testLeftoversKilled(t *testing.T, ownGroup bool) {
	f := newFixture(t, `{"assistant":{"mode":"service"}}`)
	if err := os.WriteFile(filepath.Join(f.dir, "assistant.spawn"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if ownGroup {
		if err := os.WriteFile(filepath.Join(f.dir, "assistant.spawn-group"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stop := running(t, f.e.hubContainer)
	defer func() { _ = stop() }()
	var gc int
	waitFor(t, "the manager's own process", func() bool {
		b, err := os.ReadFile(filepath.Join(f.dir, "assistant.grandchild"))
		gc, _ = strconv.Atoi(string(b))
		return err == nil && gc > 0
	})
	f.stop(t, "assistant", 1)
	waitFor(t, "what it left behind gone", func() bool { return gone(gc) })
}

// gone: pid has ended. A zombie counts: whatever adopted it may never reap it (a container whose first process
// doesn't), and its state in /proc says so where there is one; this test process reaps it when it adopted it (as the
// first process of a pid namespace, or a subreaper).
func gone(pid int) bool {
	var ws syscall.WaitStatus
	_, _ = syscall.Wait4(pid, &ws, syscall.WNOHANG, nil)
	if syscall.Kill(pid, 0) != nil {
		return true
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	s := string(b)
	f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
	return len(f) > 0 && f[0] == "Z"
}

// bindBuiltin: waits for the hub's health first; a code it made and did not trade is voided, one traded is not.
func TestBindBuiltinGlue(t *testing.T) {
	defer func(m func(context.Context) (string, error), v func(context.Context, string) error,
		b func(context.Context, string, string, func(context.Context) (string, error)) (bool, error)) {
		mintCode, voidCode, bindBuiltin = m, v, b
	}(mintCode, voidCode, bindBuiltin)
	var healthy bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/health" || !healthy {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	var voided []string
	mintCode = func(context.Context) (string, error) { return "mi_c1", nil }
	voidCode = func(_ context.Context, c string) error { voided = append(voided, c); return nil }
	e := &env{home: t.TempDir(), out: &syncBuffer{}}
	old := healthWait
	defer func() { healthWait = old }()
	healthWait = 50 * time.Millisecond
	bindBuiltin = func(ctx context.Context, _, _ string, code func(context.Context) (string, error)) (bool, error) {
		t.Fatal("bound before the hub answered")
		return false, nil
	}
	if err := e.bindBuiltin(context.Background(), srv.URL); err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("hub not healthy: %v", err)
	}
	healthy = true
	bindBuiltin = func(ctx context.Context, _, hubURL string, code func(context.Context) (string, error)) (bool, error) {
		if _, err := code(ctx); err != nil || hubURL != srv.URL {
			t.Errorf("code %v, hub %s", err, hubURL)
		}
		return false, errors.New("the hub did not trade it")
	}
	if err := e.bindBuiltin(context.Background(), srv.URL); err == nil || len(voided) != 1 || voided[0] != "mi_c1" {
		t.Fatalf("not traded: %v, voided %v", err, voided)
	}
	bindBuiltin = func(ctx context.Context, _, _ string, code func(context.Context) (string, error)) (bool, error) {
		_, _ = code(ctx)
		return true, nil
	}
	if err := e.bindBuiltin(context.Background(), srv.URL); err != nil || len(voided) != 1 {
		t.Fatalf("traded: %v, voided %v", err, voided)
	}
	bindBuiltin = func(context.Context, string, string, func(context.Context) (string, error)) (bool, error) {
		return false, nil // the binding works: no code made
	}
	if err := e.bindBuiltin(context.Background(), srv.URL); err != nil || len(voided) != 1 {
		t.Fatalf("kept: %v, voided %v", err, voided)
	}
}

// hub.json that can't be read once the hub stopped: the supervisor stops and says that, not that the mode changed.
func TestUnreadableHubFileStopsTheSupervisor(t *testing.T) {
	f := newFixture(t, `{"assistant":{"mode":"service"}}`)
	done := make(chan error, 1)
	go func() { done <- f.e.hubContainer(context.Background()) }()
	waitFor(t, "both", func() bool { return len(f.starts("hub")) == 1 && len(f.starts("assistant")) == 1 })
	if err := os.WriteFile(filepath.Join(f.e.home, "hub.json"), []byte(`{"assistant":`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.stop(t, "hub", 1)
	select {
	case err := <-done:
		log := f.out.String()
		if !errors.Is(err, errUnreadable) || !errors.Is(err, ErrStopped) || errors.Is(err, errChanged) ||
			!strings.Contains(log, "hub.json can't be read after the hub stopped") || strings.Contains(log, "changed") {
			t.Fatalf("err %v\n%s", err, log)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the supervisor did not stop")
	}
}

// --manager-only reads hub.json again before each start: a hub gone back to its own child (whose new token stopped
// this manager) is waited for, not bound to again and again; back in service mode, the manager starts again.
func TestManagerOnlyWaitsAgainAfterTheModeChanged(t *testing.T) {
	f := newFixture(t, `{"assistant":{"mode":"service"}}`)
	stop := running(t, func(ctx context.Context) error { return f.e.managerOnly(ctx, "http://hub:18660") })
	defer func() { _ = stop() }()
	waitFor(t, "the manager", func() bool { return len(f.starts("assistant")) == 1 })
	if err := os.WriteFile(filepath.Join(f.e.home, "hub.json"), []byte(`{"assistant":{"mode":"child"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.stop(t, "assistant", 2)
	waitFor(t, "the wait said", func() bool { return strings.Contains(f.out.String(), "assistant.mode is not service") })
	time.Sleep(100 * time.Millisecond)
	f.mu.Lock()
	binds := len(f.binds)
	f.mu.Unlock()
	if n := len(f.starts("assistant")); n != 1 || binds != 1 {
		t.Fatalf("in child mode: starts %d, binds %d\n%s", n, binds, f.out.String())
	}
	if err := os.WriteFile(filepath.Join(f.e.home, "hub.json"), []byte(`{"assistant":{"mode":"service"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the manager again", func() bool { return len(f.starts("assistant")) == 2 })
}

// The programs get the hub's shutdown budget and a second more to stop: hub.json's shutdown_timeout_seconds, or the
// hub's default.
func TestStopWaitFollowsTheHubsShutdownBudget(t *testing.T) {
	if got, want := (hubFile{}).stopWait(), stopWait; got != want {
		t.Fatalf("default: %s, want %s", got, want)
	}
	if got := (hubFile{ShutdownTimeout: 20}).stopWait(); got != 21*time.Second {
		t.Fatalf("20 s budget: %s", got)
	}
	f := newFixture(t, `{"shutdown_timeout_seconds":1,"assistant":{"mode":"service"}}`)
	stopWait = time.Hour // not this one
	if err := os.WriteFile(filepath.Join(f.dir, "assistant.stubborn"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stop := running(t, f.e.hubContainer)
	waitFor(t, "both", func() bool { return len(f.starts("hub")) == 1 && len(f.starts("assistant")) == 1 })
	_ = stop()
	if log := f.out.String(); !strings.Contains(log, "manager did not stop within 2s: killing it") {
		t.Fatalf("log:\n%s", log)
	}
}

// env.logf is called concurrently by supervised program goroutines; it must be race-free even when
// callers pass a standard non-thread-safe io.Writer such as *bytes.Buffer to Run().
func TestEnvLogfConcurrentSafeOnPlainBuffer(t *testing.T) {
	var buf bytes.Buffer
	e := &env{out: &buf}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 50 {
				e.logf("worker %d line %d", id, i)
			}
		}(g)
	}
	wg.Wait()
	if buf.Len() == 0 {
		t.Fatal("expected log output")
	}
	// Nil out writer must not panic.
	(&env{}).logf("ignored %d", 1)
}

// External caller deadline or custom cancel cause must not be misclassified as ErrStopped.
func TestSuperviseCallerDeadlineNotErrStopped(t *testing.T) {
	f := newFixture(t, `{"assistant":{"mode":"service"}}`)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := f.e.supervise(ctx, []*program{{
		name: "mgr",
		before: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		},
	}})
	if err != nil {
		t.Fatalf("supervise on caller deadline = %v, want nil (not ErrStopped)", err)
	}

	parentCtx, parentCancel := context.WithCancelCause(context.Background())
	parentCancel(errors.New("external shutdown signal"))
	err = f.e.supervise(parentCtx, []*program{{name: "mgr"}})
	if err != nil {
		t.Fatalf("supervise on caller custom cancel cause = %v, want nil (not ErrStopped)", err)
	}
}

// waitHealthy must honor its `most` budget even when the server hangs without responding,
// and must not follow HTTP redirects to other endpoints.
func TestWaitHealthyBoundsHungRequestAndDoesNotFollowRedirect(t *testing.T) {
	// Part A: hung server must not stall waitHealthy for the 5s client timeout when most is 60ms.
	hung := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer hung.Close()

	start := time.Now()
	err := waitHealthy(context.Background(), hung.URL, 60*time.Millisecond)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("waitHealthy on hung server returned nil")
	}
	if elapsed > time.Second {
		t.Fatalf("waitHealthy took %s for 60ms budget (exceeded budget on hung request)", elapsed)
	}

	// Part B: 302 redirect to a 200 OK target must not be followed.
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/v1/health", http.StatusFound)
	}))
	defer redir.Close()

	if err := waitHealthy(context.Background(), redir.URL, 60*time.Millisecond); err == nil {
		t.Fatal("waitHealthy followed redirect and returned nil")
	}
	if n := targetHits.Load(); n != 0 {
		t.Fatalf("waitHealthy followed redirect to target %d times, want 0", n)
	}
}

// If bindBuiltin invokes the mint callback more than once, every un-traded code must be voided.
func TestBindBuiltinVoidsAllUntradedMintedCodes(t *testing.T) {
	defer func(m func(context.Context) (string, error), v func(context.Context, string) error,
		b func(context.Context, string, string, func(context.Context) (string, error)) (bool, error)) {
		mintCode, voidCode, bindBuiltin = m, v, b
	}(mintCode, voidCode, bindBuiltin)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	e := &env{home: t.TempDir(), out: &bytes.Buffer{}}
	var seq int
	mintCode = func(context.Context) (string, error) {
		seq++
		return "mi_c" + string(rune('0'+seq)), nil
	}
	var voided []string
	voidCode = func(_ context.Context, c string) error {
		voided = append(voided, c)
		return nil
	}

	// Case 1: two codes minted, neither traded -> both voided.
	bindBuiltin = func(ctx context.Context, _, _ string, code func(context.Context) (string, error)) (bool, error) {
		_, _ = code(ctx)
		_, _ = code(ctx)
		return false, errors.New("trade failed")
	}
	if err := e.bindBuiltin(context.Background(), srv.URL); err == nil {
		t.Fatal("expected bindBuiltin error")
	}
	if !slices.Equal(voided, []string{"mi_c1", "mi_c2"}) {
		t.Fatalf("voided on failure = %v, want [mi_c1 mi_c2]", voided)
	}

	// Case 2: two codes minted, only second traded -> first still voided, second kept.
	voided = nil
	bindBuiltin = func(ctx context.Context, _, _ string, code func(context.Context) (string, error)) (bool, error) {
		_, _ = code(ctx)
		_, _ = code(ctx)
		return true, nil
	}
	if err := e.bindBuiltin(context.Background(), srv.URL); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !slices.Equal(voided, []string{"mi_c3"}) {
		t.Fatalf("voided when second traded = %v, want [mi_c3]", voided)
	}
}

func TestManagerOnlyRespectsStopWaitBudget(t *testing.T) {
	for _, tc := range []struct {
		config   int
		override string
		want     time.Duration
	}{
		{0, "", 22 * time.Second}, {5, "invalid", 22 * time.Second}, {35, "0", 36 * time.Second}, {35, "25", 25 * time.Second},
	} {
		t.Run(fmt.Sprintf("config-%d-env-%s", tc.config, tc.override), func(t *testing.T) {
			t.Setenv("PERSONA_MANAGER_STOP_WAIT_SECONDS", tc.override)
			f := newFixture(t, fmt.Sprintf(`{"shutdown_timeout_seconds":%d,"assistant":{"mode":"service"}}`, tc.config))
			stop := running(t, func(ctx context.Context) error { return f.e.managerOnly(ctx, "http://hub:18660") })
			waitFor(t, "manager start", func() bool { return len(f.starts("assistant")) > 0 })
			_ = stop()
			if f.e.stop != tc.want {
				t.Fatalf("stop wait %s, want %s", f.e.stop, tc.want)
			}
		})
	}
}
