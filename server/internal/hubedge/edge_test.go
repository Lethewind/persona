//go:build unix

package hubedge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMain(m *testing.M) {
	if os.Getenv(EnvSlot) != "" {
		if os.Getenv(edgeHelperEnv) != "" {
			os.Exit(fakeSlot(helperVersion()))
		}
		os.Exit(fakeSlot(filepath.Base(os.Args[0])))
	}
	if control := os.Getenv(edgeHelperEnv); control != "" {
		if err := runEdgeHelper(control); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fakeSlot(name string) int {
	s, err := FromEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	build := int64(0)
	if n, err := strconv.Atoi(strings.TrimPrefix(name, "v")); err == nil {
		build = int64(n)
	} else if name == "bad-activate" {
		build = 2
	}
	s.Hello(name, build)
	if name == "bad-standby" {
		return 1
	}
	if name == "gate-standby" && s.Standby {
		if addr := os.Getenv("HUBEDGE_TEST_STANDBY_ADDR"); addr != "" {
			if c, err := net.DialTimeout("tcp", addr, 2*time.Second); err == nil {
				_, _ = io.ReadAll(c)
				_ = c.Close()
			}
		}
	}
	if s.Standby {
		if err := s.StandbyReady(context.Background()); err != nil {
			return 0
		}
	}
	if name == "bad-activate" {
		s.Failed("cannot migrate")
		return 1
	}
	if name == "slow-activate" {
		if addr := os.Getenv("HUBEDGE_TEST_ACTIVATED_ADDR"); addr != "" {
			if c, err := net.DialTimeout("tcp", addr, 2*time.Second); err == nil {
				_ = c.Close()
			}
		}
		<-s.Released()
		return 0
	}
	var busy atomic.Bool
	s.SetIdle(func() error {
		if busy.Load() {
			return errors.New("device \"local\": conversation_turn")
		}
		return nil
	})
	s.SetReleaseCheck(func() error {
		if os.Getenv("HUBEDGE_TEST_OFFLINE_DEVICE") == "1" {
			return errors.New("device \"remote\": device_offline")
		}
		return nil
	})
	var websockets sync.WaitGroup
	srv := &http.Server{ConnContext: func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, localKey{}, c.LocalAddr().String())
	}}
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/restart-events":
			websockets.Add(1)
			defer websockets.Done()
			c, err := websocket.Accept(w, r, nil)
			if err == nil {
				defer c.CloseNow()
				<-s.Released()
				_ = wsjson.Write(r.Context(), c, proto.NewHubRestartingEvent(3*time.Second))
				_ = c.Close(websocket.StatusGoingAway, "hub restarting")
			}
			return
		case "/crash":
			os.Exit(1)
		case "/pid":
			fmt.Fprintf(w, "%s %d %d", name, os.Getppid(), os.Getpid())
			return
		case "/refresh":
			if r.URL.Query().Get("confirm") == "1" {
				s.Confirmed()
			}
			fmt.Fprint(w, s.RefreshEdge(r.Context(), filepath.Join(filepath.Dir(os.Args[0]), "control.sock"), func(context.Context) bool {
				return r.URL.Query().Get("hold") != "1"
			}))
			return
		case "/busy":
			busy.Store(r.URL.Query().Get("on") == "1")
			fmt.Fprintf(w, "busy=%v", busy.Load())
			return
		case "/switch":
			q := r.URL.Query()
			expect, _ := strconv.ParseInt(q.Get("expect"), 10, 64)
			var err error
			if q.Get("controlled") == "1" {
				err = s.SwitchControlled(context.Background(), q.Get("to"), expect, true)
			} else if q.Get("idle") == "1" {
				err = s.SwitchIfIdle(context.Background(), q.Get("to"), "", q.Get("kind"), expect)
			} else {
				err = s.Switch(context.Background(), q.Get("to"), "", q.Get("kind"), expect)
			}
			if errors.Is(err, ErrBusy) {
				fmt.Fprint(w, "switch: busy")
				return
			}
			fmt.Fprintf(w, "switch: %v", err)
			return
		}
		fmt.Fprintf(w, "%s %s %s %s", name, s.Name, r.RemoteAddr, r.Context().Value(localKey{}))
	})
	for port := range s.sockets {
		listener, err := s.Listen("127.0.0.1:" + port)
		if err != nil {
			s.Failed(err.Error())
			return 1
		}
		go srv.Serve(listener)
	}
	s.Ready()
	<-s.Released()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
	websockets.Wait()
	return 0
}

type localKey struct{}

type testEdge struct {
	t       *testing.T
	dir     string
	url     string
	control string
	cancel  context.CancelFunc
	done    chan struct{}
	err     error
	logs    *strings.Builder
	mu      sync.Mutex
}

// binary is the test binary under name (what the fake slot does).
func (te *testEdge) binary(name string) string {
	p := filepath.Join(te.dir, name)
	if _, err := os.Lstat(p); err != nil {
		self, err := os.Executable()
		requireNoError(te.t, err)
		requireNoError(te.t, os.Symlink(self, p))
	}
	return p
}

// Unix socket paths include the run directory and must fit sun_path on macOS.
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "edge-")
	requireNoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func edgeFixture(t *testing.T, first string) (*testEdge, Options) {
	t.Helper()
	dir := socketDir(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	requireNoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	te := &testEdge{t: t, dir: dir, url: "http://" + ln.Addr().String(), control: filepath.Join(dir, "control.sock"),
		done: make(chan struct{}), logs: &strings.Builder{}}
	o := Options{Listeners: []net.Listener{ln}, Binary: te.binary(first), RunDir: filepath.Join(dir, "run"),
		Control: te.control, Version: "edge-test",
		Logf: func(f string, a ...any) {
			te.mu.Lock()
			fmt.Fprintf(te.logs, f+"\n", a...)
			te.mu.Unlock()
		},
		HoldMax: 10 * time.Second, StandbyWait: 10 * time.Second, ReleaseWait: 5 * time.Second, ActivateWait: 10 * time.Second}
	return te, o
}

func startEdge(t *testing.T, first string, tweak func(*Options)) *testEdge {
	t.Helper()
	te, o := edgeFixture(t, first)
	if tweak != nil {
		tweak(&o)
	}
	ctx, cancel := context.WithCancel(context.Background())
	te.cancel = cancel
	go func() { te.err = Run(ctx, o); close(te.done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-te.done:
		case <-time.After(15 * time.Second):
			t.Error("the edge did not stop")
		}
		if t.Failed() {
			te.mu.Lock()
			t.Logf("edge log:\n%s", te.logs.String())
			te.mu.Unlock()
		}
	})
	te.waitFor(first)
	te.waitControl(first)
	return te
}

var client = &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}

func (te *testEdge) get(path string) (string, error) {
	resp, err := client.Get(te.url + path)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

// waitFor waits until GET / is answered by the slot named name.
func (te *testEdge) waitFor(name string) string {
	te.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		body, err := te.get("/")
		if err == nil && strings.HasPrefix(body, name+" ") {
			return body
		}
		last = fmt.Sprint(body, err)
		time.Sleep(50 * time.Millisecond)
	}
	te.t.Fatalf("%s never answered; last: %s", name, last)
	return ""
}

// The edge relays to the slot and says whom: the slot sees the client's address and the one it connected to.
func TestRelaySaysWhom(t *testing.T) {
	te := startEdge(t, "v1", nil)
	body := te.waitFor("v1")
	f := strings.Fields(body)
	if len(f) != 4 || !strings.HasPrefix(f[2], "127.0.0.1:") || f[3] != strings.TrimPrefix(te.url, "http://") {
		t.Fatalf("GET / = %q, want v1 <slot> 127.0.0.1:<port> %s", body, strings.TrimPrefix(te.url, "http://"))
	}
}

func TestStatusTracksTheResidentEdgeFileAcrossSwitches(t *testing.T) {
	te := startEdge(t, "v1", nil)
	first := te.binary("v1")
	_, err := Switch(te.control, te.binary("v2"), first, time.Minute, nil)
	requireNoError(t, err)
	check := func(want bool) {
		t.Helper()
		st, err := Status(te.control)
		requireNoError(t, err)
		if st.EdgeReplaced != want || st.Build != 2 {
			t.Fatalf("status after switch = %+v, want edge replaced %t and serving build 2", st, want)
		}
	}
	check(false)
	next := filepath.Join(te.dir, "replacement")
	requireNoError(t, os.WriteFile(next, []byte("new image"), 0700))
	requireNoError(t, os.Rename(next, first))
	check(true)
	te.waitFor("v2")
}

// A switch moves the route to the new binary with no request refused or failed meanwhile.
func TestSwitchLosesNoRequest(t *testing.T) {
	te := startEdge(t, "v1", nil)
	finish := te.traffic(4)
	time.Sleep(200 * time.Millisecond)
	var phases []string
	done, err := Switch(te.control, te.binary("v2"), te.binary("v1"), time.Minute, func(p string) { phases = append(phases, p) })
	if err != nil {
		t.Fatalf("switch: %v", err)
	}
	if done.Build != 2 {
		t.Fatalf("serving build %d after the switch, want 2", done.Build)
	}
	time.Sleep(200 * time.Millisecond)
	failed, served := finish()
	te.waitFor("v2")
	if failed != 0 {
		t.Fatalf("%d of %d requests failed during the switch", failed, failed+served)
	}
	if strings.Join(phases, ",") != "starting,handing over,serving" {
		t.Fatalf("phases %v", phases)
	}
	st, err := Status(te.control)
	if err != nil || st.Build != 2 || st.Edge != "edge-test" || st.Proto != Proto {
		t.Fatalf("status %+v %v", st, err)
	}
}

// A binary that does not start never interrupts the one serving.
func TestSwitchToABinaryThatDoesNotStart(t *testing.T) {
	te := startEdge(t, "v1", nil)
	before := te.waitFor("v1")
	if _, err := Switch(te.control, te.binary("bad-standby"), "", time.Minute, nil); err == nil {
		t.Fatal("switching to a binary that exits: no error")
	}
	if after := te.waitFor("v1"); strings.Fields(after)[1] != strings.Fields(before)[1] {
		t.Fatalf("the slot serving changed: %q, then %q", before, after)
	}
}

// Failed preflights must leave the serving slot and its sockets intact.
func TestFailedSwitchesInARowKeepTheServingSlot(t *testing.T) {
	te := startEdge(t, "v1", func(o *Options) { o.HoldMax = 3 * time.Second })
	slot := strings.Fields(te.waitFor("v1"))[1]
	for i := 1; i <= 3; i++ {
		if _, err := Switch(te.control, te.binary("bad-standby"), "", time.Minute, nil); err == nil {
			t.Fatalf("switch %d to a binary that exits: no error", i)
		}
		if body, err := te.get("/"); err != nil || !strings.HasPrefix(body, "v1 "+slot+" ") {
			t.Fatalf("after failed switch %d: GET / = %q %v, want slot %s's v1 to answer", i, body, err, slot)
		}
		if got := te.sockets(); len(got) != 1 || !strings.HasPrefix(got[0], "slot-"+slot+"-") {
			t.Fatalf("after failed switch %d the sockets are %v, want slot %s's only", i, got, slot)
		}
	}
	if _, err := Switch(te.control, te.binary("v2"), "", time.Minute, nil); err != nil {
		t.Fatalf("switch after the failed ones: %v", err)
	}
	next := strings.Fields(te.waitFor("v2"))[1]
	if next == slot {
		t.Fatalf("v2 serves as slot %s, the name v1 had", next)
	}
	if got := te.sockets(); len(got) != 1 || !strings.HasPrefix(got[0], "slot-"+next+"-") {
		t.Fatalf("after the switch the sockets are %v, want slot %s's only", got, next)
	}
}

// sockets are the slots' socket files in the edge's run directory.
func (te *testEdge) sockets() []string {
	te.t.Helper()
	paths, err := filepath.Glob(filepath.Join(te.dir, "run", "slot-*.sock"))
	if err != nil {
		te.t.Fatal(err)
	}
	for i := range paths {
		paths[i] = filepath.Base(paths[i])
	}
	return paths
}

// One that fails while taking over is replaced by the binary to go back to.
func TestSwitchFailingToTakeOverGoesBack(t *testing.T) {
	te := startEdge(t, "v1", nil)
	_, err := Switch(te.control, te.binary("bad-activate"), te.binary("v1"), time.Minute, nil)
	if err == nil || !strings.Contains(err.Error(), "cannot migrate") {
		t.Fatalf("switch: %v, want it to fail with the slot's reason", err)
	}
	te.waitFor("v1")
}

// The serving slot asks to be replaced (the hub's self-update): an unexpected build is refused, the right one serves.
func TestSlotAsksForTheSwitch(t *testing.T) {
	te := startEdge(t, "v1", nil)
	q := url.Values{"to": {te.binary("v2")}, "expect": {"9"}, "kind": {KindUpdate}}
	if body, err := te.get("/switch?" + q.Encode()); err != nil || !strings.Contains(body, "not 9") {
		t.Fatalf("switch to the wrong build: %q %v", body, err)
	}
	te.waitFor("v1")
	q.Set("expect", "2")
	go func() { _, _ = te.get("/switch?" + q.Encode()) }() // answered by v1 as it is released, or cut off
	te.waitFor("v2")
}

// An update not confirmed in time goes back to what RestoreUpdate says.
func TestUnconfirmedUpdateGoesBack(t *testing.T) {
	t.Parallel()
	restored := make(chan int64, 1)
	var attempts, restores atomic.Int32
	var te *testEdge
	te = startEdge(t, "v1", func(o *Options) {
		o.ConfirmWait = time.Second
		// M08 retains the restored target across a failed preflight.
		o.AdmitSwitch = func(m Msg) error {
			if m.Kind == KindRollback {
				if m.Expect != 1 {
					t.Errorf("rollback expected build %d, want 1", m.Expect)
				}
				if attempts.Add(1) == 1 {
					return errors.New("standby temporarily unavailable")
				}
			}
			return nil
		}
		o.RestoreUpdate = func(build int64, cause error) (string, bool, error) {
			restores.Add(1)
			restored <- build
			return te.binary("v1"), true, nil
		}
	})
	q := url.Values{"to": {te.binary("v2")}, "expect": {"2"}, "kind": {KindUpdate}}
	go func() { _, _ = te.get("/switch?" + q.Encode()) }()
	te.waitFor("v2")
	if b := receiveWithin(t, restored, 10*time.Second, "the unconfirmed update was not undone"); b != 2 {
		t.Fatalf("restored build %d, want 2", b)
	}
	te.waitFor("v1")
	if attempts.Load() != 2 || restores.Load() != 1 {
		t.Fatalf("rollback: %d preflights, %d restores", attempts.Load(), restores.Load())
	}
}

func TestControlledActivationSharesItsBudgetAcrossColdAndHotStarts(t *testing.T) {
	te := startEdge(t, "v1", func(o *Options) {
		o.ActivateWait = time.Nanosecond
		o.AdmitStart = func(string) (bool, error) { return true, nil }
	})
	reply, err := call(te.control, Msg{T: MsgSwitch, Binary: te.binary("v2"), Kind: KindUpdate, Expect: 2, Controlled: true},
		10*time.Second, nil)
	if err != nil || !reply.OK || reply.Build != 2 {
		t.Fatalf("controlled handoff = %+v, %v", reply, err)
	}
	te.waitFor("v2")
}

func TestCommittedUpdateKeepsServingWhileItConfirms(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		restored := 0
		e, active, stop := superviseUpdate(t, time.Second, func(build int64, cause error) (string, bool, error) {
			restored++
			if build != 2 || cause != nil {
				t.Errorf("RestoreUpdate(%d, %v), want (2, nil)", build, cause)
			}
			return "", false, ErrUpdateCommitted
		})
		defer stop()
		<-time.After(2 * time.Second)
		synctest.Wait()
		if restored != 1 || e.current() != active || active.released.Load() || e.confirmBy != nil {
			t.Fatal("the Edge stopped serving after the committed candidate missed its confirmation deadline")
		}
		active.msgs <- Msg{T: MsgConfirmed}
		synctest.Wait()
		if e.current() != active || len(active.msgs) != 0 {
			t.Fatal("the Edge did not accept the live candidate's late confirmation")
		}
	})
}

func TestActivationTimeoutKeepsCandidateAcrossTheCommitBoundary(t *testing.T) {
	for _, ready := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			p := &proc{hello: Msg{Build: 2}, msgs: make(chan Msg, 1), exited: make(chan struct{})}
			checked := make(chan struct{})
			blocked := errors.New("rollback is prohibited by the install journal")
			e := &edge{ctx: t.Context(), o: Options{
				Logf: func(string, ...any) {}, ClaimActivationRollback: func(build int64, controlled bool) error {
					if build != 2 || !controlled {
						t.Errorf("wrong candidate: %d, controlled=%t", build, controlled)
					}
					close(checked)
					return blocked
				},
			}}
			done := make(chan error, 1)
			go func() { done <- e.awaitActivation(p, true, nil) }()
			<-checked
			synctest.Wait()
			select {
			case err := <-done:
				t.Fatalf("Edge abandoned a live candidate: %v", err)
			default:
			}
			if ready {
				p.msgs <- Msg{T: MsgReady}
			} else {
				p.msgs <- Msg{T: MsgFailed, Reason: "commit outcome unknown"}
				close(p.exited)
			}
			err := <-done
			if ready && err != nil || !ready && !(errors.Is(err, errUpdateRecovery) && errors.Is(err, blocked)) {
				t.Fatalf("late activation result (ready=%t): %v", ready, err)
			}
		})
	}
}

// The slot's confirmation disarms the Edge watchdog past its original deadline.
func TestConfirmedUpdateStays(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const confirmWait = 2 * time.Second
		in, out := io.Pipe()
		defer in.Close()
		defer out.Close()
		slot := &Slot{out: &lineWriter{w: out}}
		restored := false
		e, active, stop := superviseUpdate(t, confirmWait, func(int64, error) (string, bool, error) {
			restored = true
			return "", false, nil
		})
		defer stop()
		go active.readControl(in, active.exited)

		slot.Confirmed()
		synctest.Wait()
		if e.confirmBy == nil {
			t.Fatal("confirmation before readiness disarmed the watchdog")
		}
		slot.Ready()
		slot.Confirmed()
		synctest.Wait()
		<-time.After(confirmWait + time.Nanosecond)
		synctest.Wait()
		if restored || e.current() != active {
			t.Fatal("the confirmed slot did not stay active past its watchdog deadline")
		}
	})
}

func superviseUpdate(t *testing.T, wait time.Duration, restore func(int64, error) (string, bool, error)) (*edge, *proc, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	active := &proc{hello: Msg{Build: 2}, msgs: make(chan Msg, 1), exited: make(chan struct{}), out: &lineWriter{w: io.Discard}}
	e := &edge{ctx: ctx, active: active, gate: make(chan struct{}), confirmBuild: 2, restoreBuild: 2, confirmBy: time.NewTimer(wait),
		o: Options{Logf: func(string, ...any) {}, ReleaseWait: defaultReleaseWait, RestoreUpdate: restore}}
	done := make(chan error, 1)
	go func() { done <- e.supervise() }()
	return e, active, func() {
		cancel()
		close(active.exited)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

// A crashed slot restarts on the other slot name.
func TestCrashedSlotStartsAgain(t *testing.T) {
	t.Parallel()
	te := startEdge(t, "v1", nil)
	before := strings.Fields(te.waitFor("v1"))[1]
	_, _ = te.get("/crash")
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if body, err := te.get("/"); err == nil && strings.HasPrefix(body, "v1 ") && strings.Fields(body)[1] != before {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("no new slot after the crash")
}

// Queued connections must survive repeated handovers under load.
func TestSwitchesUnderLoad(t *testing.T) {
	te := startEdge(t, "v1", nil)
	finish := te.traffic(16)
	for i := 0; i < 6; i++ {
		to := "v2"
		if i%2 == 1 {
			to = "v1"
		}
		if _, err := Switch(te.control, te.binary(to), "", time.Minute, nil); err != nil {
			t.Fatalf("switch %d: %v", i, err)
		}
	}
	failed, served := finish()
	if failed != 0 || served == 0 {
		t.Fatalf("%d failed, %d served across 6 switches", failed, served)
	}
	t.Logf("%d requests across 6 switches, none failed", served)
}

func (te *testEdge) traffic(workers int) func() (int32, int32) {
	var failed, served atomic.Int32
	stop := make(chan struct{})
	var wg sync.WaitGroup
	stopWorkers := sync.OnceFunc(func() { close(stop); wg.Wait() })
	te.t.Cleanup(stopWorkers)
	for range workers {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if body, err := te.get("/"); err != nil || !strings.HasPrefix(body, "v") {
					failed.Add(1)
					te.t.Logf("%q %v", body, err)
				} else {
					served.Add(1)
				}
			}
		})
	}
	return func() (int32, int32) {
		stopWorkers()
		return failed.Load(), served.Load()
	}
}

// Only what cannot have done anything on the released slot is replayed on the next one.
func TestReplayable(t *testing.T) {
	for sent, want := range map[string]bool{
		"":                               true,
		"\x16\x03\x01\x02\x00":           true, // TLS ClientHello: the slot never answered, so no request ran
		"GET /api/v1/ws HTTP/1.1\r\n":    true,
		"HEAD / HTTP/1.1\r\n":            true,
		"OPTIONS / HTTP/1.1\r\n":         true,
		"POST /api/v1/send HTTP/1.1\r\n": false,
		"DELETE /x HTTP/1.1\r\n":         false,
		"PUT /x HTTP/1.1\r\n":            false,
	} {
		if got := replayable([]byte(sent)); got != want {
			t.Errorf("replayable(%q) = %v, want %v", sent, got, want)
		}
	}
}

// An early HTTP response can half-close before the client finishes its upload.
func TestRelayPassesTheSlotsHalfCloseOn(t *testing.T) {
	client, edgeClient := tcpPair(t)
	edgeUp, slot := tcpPair(t)
	r := &relay{client: edgeClient, up: edgeUp}
	go r.fromClient()
	go r.toClient(func() net.Conn { return nil })

	slotRead := make(chan string, 1)
	go func() {
		_, _ = slot.Write([]byte("answer"))
		_ = slot.CloseWrite()
		b, _ := io.ReadAll(slot)
		slotRead <- string(b)
	}()
	_ = client.SetDeadline(time.Now().Add(10 * time.Second))
	if b, err := io.ReadAll(client); err != nil || string(b) != "answer" {
		t.Fatalf("the client read %q, %v; want the answer, then the slot's half-close", b, err)
	}
	if _, err := client.Write([]byte("tail")); err != nil {
		t.Fatal(err)
	}
	_ = client.CloseWrite()
	if got := receiveWithin(t, slotRead, 10*time.Second, "the slot never saw the client's half-close"); got != "tail" {
		t.Errorf("after its half-close the slot read %q, want %q", got, "tail")
	}
}

// A client that neither sends nor half-closes after the slot's half-close does not hold the relay open.
func TestRelayHalfCloseLingerIsBounded(t *testing.T) {
	_, edgeClient := tcpPair(t)
	edgeUp, slot := tcpPair(t)
	r := &relay{client: edgeClient, up: edgeUp, linger: 100 * time.Millisecond}
	go r.fromClient()
	go r.toClient(func() net.Conn { return nil })

	_, _ = slot.Write([]byte("answer"))
	_ = slot.CloseWrite()
	_ = slot.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadAll(slot); err != nil {
		t.Fatalf("the slot's read ended with %v, want EOF once the linger is over", err)
	}
}

// tcpPair is both ends of a loopback TCP connection.
func tcpPair(t *testing.T) (*net.TCPConn, *net.TCPConn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	requireNoError(t, err)
	defer ln.Close()
	a, err := net.Dial("tcp", ln.Addr().String())
	requireNoError(t, err)
	b, err := ln.Accept()
	requireNoError(t, err)
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	return a.(*net.TCPConn), b.(*net.TCPConn)
}

// A failed restoration leaves the install journal in control of recovery.
func TestUpdateRestoreFailureStopsEdge(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"activation-slot", "activation-control", "confirmation"} {
		t.Run(mode, func(t *testing.T) {
			failure := errors.New("fixture recovery preimage missing")
			var calls atomic.Int32
			te := startEdge(t, "v1", func(o *Options) {
				o.ConfirmWait = time.Second
				o.RestoreUpdate = func(build int64, cause error) (string, bool, error) {
					calls.Add(1)
					if build != 0 || (cause == nil) != (mode == "confirmation") {
						t.Errorf("wrong recovery identity/cause: build=%d cause=%v", build, cause)
					}
					return "/must-not-restart", true, failure
				}
			})
			to := "bad-activate"
			if mode == "confirmation" {
				to = "v2"
			}
			binary := te.binary(to)
			triggered := make(chan struct{})
			go func() {
				defer close(triggered)
				if mode == "activation-control" {
					_, _ = call(te.control, Msg{T: MsgSwitch, Binary: binary, Kind: KindUpdate}, 10*time.Second, nil)
				} else {
					q := url.Values{"to": {binary}, "kind": {KindUpdate}, "expect": {}}
					_, _ = te.get("/switch?" + q.Encode())
				}
			}()
			receiveWithin(t, te.done, 8*time.Second, "edge did not stop after failed restoration")
			if !errors.Is(te.err, failure) {
				t.Fatalf("edge continued after failed restore: %v", te.err)
			}
			receiveWithin(t, triggered, time.Second, "switch caller did not finish")
			if calls.Load() != 1 {
				t.Fatal("replayed failed restoration", calls.Load())
			}
		})
	}
}

// Shutdown during activation or confirmation must never start rollback.
func TestShutdownDuringUpdateHandoverDoesNotRestoreUpdate(t *testing.T) {
	t.Run("cancel_during_activation_handover", func(t *testing.T) {
		sigLn, err := net.Listen("tcp", "127.0.0.1:0")
		requireNoError(t, err)
		t.Cleanup(func() { _ = sigLn.Close() })
		activated := make(chan struct{})
		go func() {
			if c, err := sigLn.Accept(); err == nil {
				_ = c.Close()
				close(activated)
			}
		}()
		t.Setenv("HUBEDGE_TEST_ACTIVATED_ADDR", sigLn.Addr().String())

		var restoreCalls atomic.Int32
		te := startEdge(t, "v1", func(o *Options) {
			o.RestoreUpdate = func(build int64, cause error) (string, bool, error) {
				restoreCalls.Add(1)
				return "", false, fmt.Errorf("unexpected restore during shutdown (build=%d cause=%v)", build, cause)
			}
		})

		binary := te.binary("slow-activate")
		switchDone := make(chan struct{})
		go func() {
			defer close(switchDone)
			_, _ = call(te.control, Msg{T: MsgSwitch, Binary: binary, Kind: KindUpdate, Expect: 0}, 10*time.Second, nil)
		}()

		receiveWithin(t, activated, 10*time.Second, "slow-activate slot did not enter activation")

		// Gracefully stop the edge while handover is awaiting MsgReady.
		te.cancel()

		receiveWithin(t, te.done, 10*time.Second, "edge did not exit during handover")
		requireNoError(t, te.err)
		receiveWithin(t, switchDone, 5*time.Second, "control switch call did not finish")
		if got := restoreCalls.Load(); got != 0 {
			t.Fatalf("RestoreUpdate called %d times during graceful edge shutdown, want 0", got)
		}
		te.mu.Lock()
		logText := te.logs.String()
		te.mu.Unlock()
		if strings.Contains(logText, "going back to") {
			t.Fatalf("edge attempted rollback during graceful shutdown:\n%s", logText)
		}
	})

	t.Run("unconfirmed_with_canceled_ctx", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var restoreCalls atomic.Int32
		e := &edge{
			ctx:          ctx,
			confirmBuild: 42,
			confirmBy:    time.NewTimer(time.Hour),
			o: Options{
				Logf: func(string, ...any) {},
				RestoreUpdate: func(int64, error) (string, bool, error) {
					restoreCalls.Add(1)
					return "", false, errors.New("unexpected restore")
				},
			},
		}
		if err := e.unconfirmed(); err != nil {
			t.Fatalf("unconfirmed with canceled ctx returned %v, want nil", err)
		}
		if got := restoreCalls.Load(); got != 0 {
			t.Fatalf("RestoreUpdate called %d times when ctx already canceled, want 0", got)
		}
	})
}

func TestSwitchDeployForwardsAllowClientIncompatToAdmitSwitch(t *testing.T) {
	var seen []bool
	var mu sync.Mutex
	te := startEdge(t, "v1", func(o *Options) {
		o.AdmitStart = func(string) (bool, error) { return false, nil }
		o.AdmitSwitch = func(m Msg) error {
			mu.Lock()
			seen = append(seen, m.AllowClientIncompat)
			mu.Unlock()
			if !m.AllowClientIncompat {
				return errors.New("client_compat_warning")
			}
			return nil
		}
	})
	st, err := Status(te.control)
	if err != nil || !st.RecoveryGate || !st.ClientCompatOverride {
		t.Fatalf("status = %+v, err = %v, want RecoveryGate=true ClientCompatOverride=true", st, err)
	}
	if _, err := Switch(te.control, te.binary("v2"), "", time.Minute, nil); err == nil || !strings.Contains(err.Error(), "client_compat_warning") {
		t.Fatalf("default Switch err = %v, want client_compat_warning", err)
	}
	if _, err := SwitchDeploy(te.control, te.binary("v2"), "", true, time.Minute, nil); err != nil {
		t.Fatalf("SwitchDeploy(allowClientIncompat=true) err = %v", err)
	}
	te.waitFor("v2")
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || seen[0] || !seen[1] {
		t.Fatalf("AdmitSwitch saw AllowClientIncompat=%v, want [false true]", seen)
	}
}

// The HTTP accept loop starts before the control listener; a serving slot alone does not make Switch ready.
func (te *testEdge) waitControl(version string) {
	te.t.Helper()
	deadline := time.NewTimer(20 * time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for {
		status, err := Status(te.control)
		if err == nil && status.Proto == Proto && status.Version == version {
			return
		}
		select {
		case <-deadline.C:
			te.t.Fatalf("control never became ready for %s; last status: %+v, error: %v", version, status, err)
		case <-poll.C:
		}
	}
}
