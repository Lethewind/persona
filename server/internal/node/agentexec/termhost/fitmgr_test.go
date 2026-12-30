package termhost

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

const (
	testFitPane   = "pane:orca:tab1:leaf1"
	testFitHandle = "term_1"
	testFitShell  = 7001
)

type fitTestLocal struct {
	orcahost.Local
	mu       sync.Mutex
	termSize func(context.Context, int) (int, int, error)
}

func (l *fitTestLocal) ForgetOwner(string) {}
func (l *fitTestLocal) TerminalSize(ctx context.Context, pid int) (int, int, error) {
	l.mu.Lock()
	fn := l.termSize
	l.mu.Unlock()
	if fn != nil {
		return fn(ctx, pid)
	}
	return 0, 0, errors.New("no term size")
}

func fitRig(t *testing.T) (*Manager, *testTerminals, *orcarttest.Fake, *fitTestLocal) {
	t.Helper()
	o := orcarttest.New(t)
	o.SetTerminals(orcarttest.Terminal(testFitHandle, "tab1", "leaf1", "w1", "/tmp/repo", "main", "", ""))
	o.SetProcess(testFitHandle, orcarttest.ShellAtRest(testFitShell))
	local := &fitTestLocal{
		termSize: func(_ context.Context, pid int) (int, int, error) {
			if pid != testFitShell {
				return 0, 0, errors.New("no such process")
			}
			c, r := o.Size(testFitHandle)
			return c, r, nil
		},
	}
	h := orcahost.New(&orcart.Client{MetaPath: o.MetaPath}, local)
	oldCheck, oldAge := FitCheckEvery, orcahost.FitListAge
	FitCheckEvery, orcahost.FitListAge = 20*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { FitCheckEvery, orcahost.FitListAge = oldCheck, oldAge })

	dir := t.TempDir()
	d := newTestTerminals(dir)
	d.hosts = []host.Host{h}
	d.paneOf[testFitPane] = "orca:tab1:leaf1"
	m := d.manager()
	t.Cleanup(func() {
		d.streams.Unwatch(testFitPane)
		waitFitCondition(t, "every fit given back", func() bool {
			return len(BookFor(dir).Left()) == 0 && !fitFileExists(dir)
		})
		ForgetBook(dir)
	})
	return m, d, o, local
}

func fitFileExists(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, FitsFile))
	return err == nil
}

func seedFitBook(t *testing.T, dir string, recs ...fitRecord) {
	t.Helper()
	b, err := json.Marshal(recs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, FitsFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	ForgetBook(dir)
}

func countFits(o *orcarttest.Fake) (fit, restore int) {
	for _, p := range o.Params(orcart.FitMethod) {
		switch p["mode"] {
		case "mobile-fit":
			fit++
		case "restore":
			restore++
		}
	}
	return fit, restore
}

func fitSizeIs(o *orcarttest.Fake, cols, rows int) func() bool {
	return func() bool { c, r := o.Size(testFitHandle); return c == cols && r == rows }
}

func assertNoInvalidOrca(t *testing.T, o *orcarttest.Fake) {
	t.Helper()
	if inv := o.Invalid(); len(inv) != 0 {
		t.Fatalf("requests Orca's schema refuses: %v", inv)
	}
}

func firstFitEnd(events []recordedTermEvent) *recordedTermEvent {
	for _, e := range events {
		if e.Event == "terminal.end" {
			return &e
		}
	}
	return nil
}

func waitFitCondition(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond) // sleep-ok: polling async orcart fake socket state
	}
	t.Fatalf("timed out waiting for %s", what)
}

func fitReq(cols, rows int) *ControlRequest {
	r := NewControlRequest(cols, rows, false, true)
	return &r
}

// The hub's connection ending gives the size back.
func TestFitGivenBackWhenTheConnectionEnds(t *testing.T) {
	m, d, o, _ := fitRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := m.WatchWithOutput(ctx, testFitPane, fitReq(44, 30), "", nil); err != nil {
		t.Fatal(err)
	}
	cancel()
	waitFitCondition(t, "the computer's size back", fitSizeIs(o, 120, 40))
	waitFitCondition(t, "the record dropped", func() bool { return !fitFileExists(d.dir) })
}

// The lease running out (the hub stopped renewing it) gives the size back and tells the hub.
func TestFitGivenBackWhenTheLeaseRunsOut(t *testing.T) {
	m, d, o, _ := fitRig(t)
	m.link.lease = 100 * time.Millisecond
	if _, err := m.WatchWithOutput(context.Background(), testFitPane, fitReq(44, 30), "", nil); err != nil {
		t.Fatal(err)
	}
	waitFitCondition(t, "the end", func() bool { return firstFitEnd(d.Events()) != nil })
	if e := firstFitEnd(d.Events()); !e.Control || e.Taken {
		t.Fatalf("end = %+v", e)
	}
	waitFitCondition(t, "the computer's size back", fitSizeIs(o, 120, 40))
}

// Someone at the computer takes the terminal back (Orca's restore): the drive ends as taken back, nothing is fitted
// again, and the size the person chose stays.
func TestFitTakenBackAtTheComputer(t *testing.T) {
	m, d, o, _ := fitRig(t)
	if _, err := m.WatchWithOutput(context.Background(), testFitPane, fitReq(44, 30), "", nil); err != nil {
		t.Fatal(err)
	}
	o.Reclaim(testFitHandle)
	o.SetSize(testFitHandle, 132, 43) // and lays it out at their window's size
	waitFitCondition(t, "the end", func() bool { return firstFitEnd(d.Events()) != nil })
	if e := firstFitEnd(d.Events()); !e.Control || !e.Taken || !e.TakenBack {
		t.Fatalf("end = %+v", e)
	}
	m.OnEvent("terminal.resize", json.RawMessage(`{"session_id":"`+testFitPane+`","cols":40,"rows":18}`))
	waitFitCondition(t, "the record dropped", func() bool { return !fitFileExists(d.dir) })
	time.Sleep(100 * time.Millisecond) // sleep-ok: nothing more may happen
	if f, _ := countFits(o); f != 1 {
		t.Fatalf("fitted %d times, want once: never against the person who took it back", f)
	}
	if c, r := o.Size(testFitHandle); c != 132 || r != 43 {
		t.Fatalf("Orca has %dx%d, want the person's 132x43", c, r)
	}
}

// A desktop Orca says its restore by the display mode ("auto" turns "desktop"), even where the size cannot be read.
func TestFitTakenBackByTheDisplayMode(t *testing.T) {
	m, d, o, local := fitRig(t)
	local.mu.Lock()
	local.termSize = func(context.Context, int) (int, int, error) {
		return 0, 0, errors.New("not on this platform")
	}
	local.mu.Unlock()
	o.SetDisplayMode(testFitHandle, "auto", false)
	if _, err := m.WatchWithOutput(context.Background(), testFitPane, fitReq(44, 30), "", nil); err != nil {
		t.Fatal(err)
	}
	o.Reclaim(testFitHandle)
	waitFitCondition(t, "the end", func() bool { return firstFitEnd(d.Events()) != nil })
	if e := firstFitEnd(d.Events()); !e.TakenBack {
		t.Fatalf("end = %+v", e)
	}
}

// The terminal closing ends the drive.
func TestFitEndsWhenTheTerminalCloses(t *testing.T) {
	m, d, o, _ := fitRig(t)
	if _, err := m.WatchWithOutput(context.Background(), testFitPane, fitReq(44, 30), "", nil); err != nil {
		t.Fatal(err)
	}
	o.SetTerminals() // gone
	waitFitCondition(t, "the end", func() bool { return firstFitEnd(d.Events()) != nil })
	if e := firstFitEnd(d.Events()); !e.Control || e.Taken {
		t.Fatalf("end = %+v", e)
	}
	waitFitCondition(t, "the record dropped", func() bool { return !fitFileExists(d.dir) })
}

// An Orca without terminal.resizeForClient: the plain view as before, nothing fitted, and not offered again.
func TestFitOnAnOrcaWithoutTheMethod(t *testing.T) {
	m, d, o, _ := fitRig(t)
	o.Lack(orcart.FitMethod)
	if _, err := m.WatchWithOutput(context.Background(), testFitPane, fitReq(44, 30), "", nil); !errors.Is(err, ErrNoStream) {
		t.Fatalf("watch = %v, want the plain view", err)
	}
	if m.CanFit() {
		t.Fatal("still offers to fit")
	}
	if _, err := m.WatchWithOutput(context.Background(), testFitPane, fitReq(44, 30), "", nil); !errors.Is(err, ErrNoStream) {
		t.Fatalf("again = %v", err)
	}
	if c, r := o.Size(testFitHandle); c != 120 || r != 40 || fitFileExists(d.dir) {
		t.Fatalf("Orca has %dx%d, record %v", c, r, fitFileExists(d.dir))
	}
	if got := o.Count(orcart.FitMethod); got != 1 {
		t.Fatalf("asked Orca %d times, want once", got)
	}
}

// Orca refusing the fit (a request its schema does not take: nothing done) is the plain view, not an error the app
// would retry; no record stays.
func TestFitRefusedByOrcaIsThePlainView(t *testing.T) {
	m, d, o, _ := fitRig(t)
	o.Unknown(orcart.FitMethod, "clientId") // as an Orca whose schema had no client id would refuse it
	if _, err := m.WatchWithOutput(context.Background(), testFitPane, fitReq(44, 30), "", nil); !errors.Is(err, ErrNoStream) {
		t.Fatalf("watch = %v, want the plain view", err)
	}
	if c, r := o.Size(testFitHandle); c != 120 || r != 40 || fitFileExists(d.dir) {
		t.Fatalf("Orca has %dx%d, record %v", c, r, fitFileExists(d.dir))
	}
}

// A fit whose answer failed, so Orca may have made it: the manager gives it back at once and keeps no record.
func TestFitWithAnUnknownOutcomeIsGivenBack(t *testing.T) {
	m, d, o, _ := fitRig(t)
	o.Handle(orcart.FitMethod, func(p map[string]any) any {
		if p["mode"] == "mobile-fit" {
			return orcarttest.Refuse("runtime_error", "resize_failed") // made (the fake applied it), the answer lost
		}
		return map[string]any{"terminal": map[string]any{"handle": testFitHandle, "cols": 120, "rows": 40, "mode": "desktop-fit"}}
	})
	_, err := m.WatchWithOutput(context.Background(), testFitPane, fitReq(44, 30), "", nil)
	if err == nil || errors.Is(err, ErrNoStream) {
		t.Fatalf("watch = %v, want the failure", err)
	}
	if c, r := o.Size(testFitHandle); c != 120 || r != 40 {
		t.Fatalf("Orca has %dx%d, want the computer's size back", c, r)
	}
	if _, restores := countFits(o); restores != 1 || fitFileExists(d.dir) {
		t.Fatalf("%d restores, record %v", restores, fitFileExists(d.dir))
	}
}

// An app that cannot drive a terminal by reading its screen (no fit) gets the plain view; nothing is fitted.
func TestNoFitWithoutTheAppsWord(t *testing.T) {
	m, _, o, _ := fitRig(t)
	req := NewControlRequest(44, 30, false, false)
	if _, err := m.WatchWithOutput(context.Background(), testFitPane, &req, "", nil); !errors.Is(err, ErrNoStream) {
		t.Fatalf("watch = %v", err)
	}
	if got := o.Count(orcart.FitMethod); got != 0 {
		t.Fatalf("asked Orca %d times", got)
	}
}

// Another device taking the terminal over is a drive of its own: fitted to its size, with no size given back in
// between; letting go gives back the computer's.
func TestFitHandedToTheNextDevice(t *testing.T) {
	m, d, o, _ := fitRig(t)
	if _, err := m.WatchWithOutput(context.Background(), testFitPane, fitReq(44, 30), "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.WatchWithOutput(context.Background(), testFitPane, fitReq(50, 25), "", nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // sleep-ok: the first drive's end runs on its own goroutine
	if f, r := countFits(o); f != 2 || r != 0 {
		t.Fatalf("%d fits and %d restores, want two and none", f, r)
	}
	if c, r := o.Size(testFitHandle); c != 50 || r != 25 {
		t.Fatalf("Orca has %dx%d", c, r)
	}
	d.streams.Unwatch(testFitPane)
	waitFitCondition(t, "the computer's size back", fitSizeIs(o, 120, 40))
	assertNoInvalidOrca(t, o)
}

// A fit a node run left behind (killed before it gave it back) is given back by the next one, before anything else
// fits that terminal; a record nothing can give back is kept for later.
func TestFitLeftByAnEarlierRunIsGivenBack(t *testing.T) {
	m, d, o, _ := fitRig(t)
	if _, err := (&orcart.Client{MetaPath: o.MetaPath}).Fit(context.Background(), orcart.Target{Handle: testFitHandle}, orcart.ClientID, 44, 30); err != nil {
		t.Fatal(err)
	}
	hold := `{"pane":"tab1:leaf1","handle":"term_1","incarnation":"inc-term_1","cols":44,"rows":30}`
	seedFitBook(t, d.dir, fitRecord{ID: "earlier", Kind: host.Orca, Pane: "orca:tab1:leaf1", Hold: hold, At: time.Now()})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.SweepFitsOnce(ctx)
	if c, r := o.Size(testFitHandle); c != 120 || r != 40 {
		t.Fatalf("Orca has %dx%d", c, r)
	}
	if fitFileExists(d.dir) {
		t.Fatal("the record stayed")
	}
}

// Orca not running: the record stays for a later sweep (nothing is dropped on a guess).
func TestFitRecordKeptWhileOrcaIsDown(t *testing.T) {
	m, d, o, _ := fitRig(t)
	hold := `{"pane":"tab1:leaf1","handle":"term_1"}`
	seedFitBook(t, d.dir, fitRecord{ID: "earlier", Kind: host.Orca, Pane: "orca:tab1:leaf1", Hold: hold, At: time.Now()})
	o.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	m.SweepFitsOnce(context.Background())
	if !fitFileExists(d.dir) || len(BookFor(d.dir).Left()) != 1 {
		t.Fatal("the record went while Orca could not be asked")
	}
	if err := o.Start(); err != nil {
		t.Fatal(err)
	}
	m.SweepFitsOnce(ctx)
	if fitFileExists(d.dir) {
		t.Fatal("the record stayed once Orca answered")
	}
}

// A record that cannot be written means no fit is made.
func TestNoFitWithoutARecord(t *testing.T) {
	m, d, o, _ := fitRig(t)
	if err := os.WriteFile(filepath.Join(d.dir, FitsFile+".tmp"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(d.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(d.dir, 0o700) })
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere")
	}
	_, err := m.WatchWithOutput(context.Background(), testFitPane, fitReq(44, 30), "", nil)
	if err == nil || !strings.Contains(err.Error(), "record") {
		t.Fatalf("watch = %v, want refused for want of a record", err)
	}
	if got, _ := countFits(o); got != 0 {
		t.Fatalf("fitted %d times", got)
	}
	_ = os.Chmod(d.dir, 0o700)
}

func TestSweepDropsFutureDatedRecordWhenHostDown(t *testing.T) {
	m, d, o, _ := fitRig(t)
	hold := `{"pane":"tab1:leaf1","handle":"term_1"}`
	// Future-dated At (as after a backward wall-clock step) must be dropped when Unfit fails.
	seedFitBook(t, d.dir, fitRecord{ID: "future", Kind: host.Orca, Pane: "orca:tab1:leaf1", Hold: hold, At: time.Now().Add(time.Hour)})
	o.Stop()
	m.SweepFitsOnce(context.Background())
	if fitFileExists(d.dir) || len(BookFor(d.dir).Left()) != 0 {
		t.Fatal("future-dated fit record stayed pinned after Unfit failed")
	}
}
