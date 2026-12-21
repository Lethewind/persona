package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// An Orca terminal at the phone's size (#19324): fitted while an app drives it, given back however the drive ends.

const (
	fitPane   = "pane:orca:tab1:leaf1"
	fitHandle = "term_1"
	fitShell  = 7001
)

// fitNode is an Orca node with one shell terminal (term_1 in tab1:leaf1, its shell fitShell), wired to a hub peer whose
// events are collected; the host reads the terminal's size from the fake runtime, as it reads a tty's.
func fitNode(t *testing.T) (*Node, *orcarttest.Fake, *rpc.Peer, func() []termEvent) {
	t.Helper()
	n, _, o, _, _ := orcaNode(t)
	o.SetTerminals(orcaTerm(fitHandle, "tab1", "leaf1", ""))
	o.SetProcess(fitHandle, orcarttest.ShellAtRest(fitShell))
	h := n.hosts.Get(host.Orca).(*orcaHost)
	h.termSize = func(_ context.Context, pid int) (int, int, error) {
		if pid != fitShell {
			return 0, 0, errors.New("no such process")
		}
		c, r := o.Size(fitHandle)
		return c, r, nil
	}
	old, oldAge := termhost.FitCheckEvery, orcahost.FitListAge
	termhost.FitCheckEvery, orcahost.FitListAge = 20*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { termhost.FitCheckEvery, orcahost.FitListAge = old, oldAge })
	ctx, cancel := context.WithCancel(context.Background())
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	n.peer = rpc.New("n", n2hW)
	n.peer.OnEvent = n.onTerminalEvent
	hub := rpc.New("h", h2nW)
	var mu sync.Mutex
	var got []termEvent
	hub.OnEvent = func(event string, params json.RawMessage) {
		var e termEvent
		_ = json.Unmarshal(params, &e)
		e.Event = event
		mu.Lock()
		got = append(got, e)
		mu.Unlock()
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = n.peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() {
		n.terminalUnwatch(fitPane)
		waitFor(t, "every fit given back", func() bool { return len(n.fitBook().Left()) == 0 && !fitFileThere(n) })
		cancel()
		_ = n2hW.Close()
		_ = h2nW.Close()
	})
	return n, o, hub, func() []termEvent { mu.Lock(); defer mu.Unlock(); return append([]termEvent(nil), got...) }
}

func fitFileThere(n *Node) bool {
	_, err := os.Stat(filepath.Join(n.dir, fitsFile))
	return err == nil
}

// testFitRecord is the node-test view of termhost's unexported fitRecord, with the same on-disk JSON shape.
type testFitRecord struct {
	ID   string    `json:"id"`
	Kind string    `json:"kind"`
	Pane string    `json:"pane"`
	Hold string    `json:"hold"`
	At   time.Time `json:"at"`
}

// seedFitFile writes records to the node's fit file and evicts the cached book so the next access reloads from disk,
// modelling a fresh process that finds a record an earlier run left.
func seedFitFile(t *testing.T, n *Node, recs ...testFitRecord) {
	t.Helper()
	b, err := json.Marshal(recs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(n.dir, fitsFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	termhost.ForgetBook(n.dir)
}

// fits counts the mobile-fit and restore requests Orca got.
func fits(o *orcarttest.Fake) (fit, restore int) {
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

func fitControl(cols, rows int) *termControl { return &termControl{Cols: cols, Rows: rows, Fit: true} }

func sizeIs(o *orcarttest.Fake, cols, rows int) func() bool {
	return func() bool { c, r := o.Size(fitHandle); return c == cols && r == rows }
}

func noInvalid(t *testing.T, o *orcarttest.Fake) {
	t.Helper()
	if inv := o.Invalid(); len(inv) != 0 {
		t.Fatalf("requests Orca's schema refuses: %v", inv)
	}
}

func endOf(events []termEvent) *termEvent {
	for _, e := range events {
		if e.Event == "terminal.end" {
			return &e
		}
	}
	return nil
}

// Driving the terminal fits it to the app's grid under Persona's client id and records the fit on disk; the hub
// letting go gives the computer's size back and drops the record, with no end to report.
func TestFitOrcaTerminalAndGiveBackOnUnwatch(t *testing.T) {
	n, o, _, events := fitNode(t)
	res, err := n.terminalWatch(context.Background(), fitPane, fitControl(44, 30))
	if err != nil {
		t.Fatal(err)
	}
	if res["fitted"] != true || res["control"] != true || res["cols"] != 44 || res["rows"] != 30 {
		t.Fatalf("watch = %v", res)
	}
	if c, r := o.Size(fitHandle); c != 44 || r != 30 || o.FitOwner(fitHandle) != orcart.ClientID {
		t.Fatalf("Orca has %dx%d, fit owned by %q", c, r, o.FitOwner(fitHandle))
	}
	if !fitFileThere(n) {
		t.Fatal("no record of the fit on disk")
	}
	n.terminalUnwatch(fitPane)
	waitFor(t, "the computer's size back", sizeIs(o, 120, 40))
	waitFor(t, "the record dropped", func() bool { return !fitFileThere(n) })
	if f, r := fits(o); f != 1 || r != 1 {
		t.Fatalf("%d fits and %d restores, want one each", f, r)
	}
	if e := endOf(events()); e != nil {
		t.Fatalf("letting go on the hub's word is not an end to report: %+v", e)
	}
	noInvalid(t, o)
}

// One fit per drive: a new size from the app (the keyboard, a rotation) does not fit the terminal again.
func TestFitIsOncePerDrive(t *testing.T) {
	n, o, hub, _ := fitNode(t)
	if _, err := n.terminalWatch(context.Background(), fitPane, fitControl(44, 30)); err != nil {
		t.Fatal(err)
	}
	_ = hub.Notify("terminal.resize", map[string]any{"session_id": fitPane, "cols": 40, "rows": 18})
	_ = hub.Notify("terminal.input", map[string]any{"session_id": fitPane, "text": "ls\r"})
	time.Sleep(100 * time.Millisecond) // sleep-ok: nothing may happen; give the events their time to arrive
	if f, _ := fits(o); f != 1 {
		t.Fatalf("%d fits, want one", f)
	}
	if c, r := o.Size(fitHandle); c != 44 || r != 30 {
		t.Fatalf("Orca has %dx%d", c, r)
	}
	if w := o.Writes(); len(w) != 0 {
		t.Fatalf("a fitted terminal took input through its drive: %v", w)
	}
}

// The hub asking to watch the terminal without driving it (the driver left, another app still reads it): the size
// goes back, and the answer is the plain view's.
func TestFitGivenBackWhenTheHubOnlyWatches(t *testing.T) {
	n, o, _, _ := fitNode(t)
	if _, err := n.terminalWatch(context.Background(), fitPane, fitControl(44, 30)); err != nil {
		t.Fatal(err)
	}
	if _, err := n.terminalWatch(context.Background(), fitPane, nil); !errors.Is(err, errNoTermStream) {
		t.Fatalf("watch without control = %v, want the plain view", err)
	}
	waitFor(t, "the computer's size back", sizeIs(o, 120, 40))
}

// The hub's connection ending gives the size back.
func TestFitGivenBackWhenTheConnectionEnds(t *testing.T) {
	n, o, _, _ := fitNode(t)
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := n.terminalWatch(ctx, fitPane, fitControl(44, 30)); err != nil {
		t.Fatal(err)
	}
	cancel()
	waitFor(t, "the computer's size back", sizeIs(o, 120, 40))
	waitFor(t, "the record dropped", func() bool { return !fitFileThere(n) })
}

// The lease running out (the hub stopped renewing it) gives the size back and tells the hub.
func TestFitGivenBackWhenTheLeaseRunsOut(t *testing.T) {
	old := termLease
	termLease = 100 * time.Millisecond
	t.Cleanup(func() { termLease = old })
	n, o, _, events := fitNode(t)
	if _, err := n.terminalWatch(context.Background(), fitPane, fitControl(44, 30)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the end", func() bool { return endOf(events()) != nil })
	if e := endOf(events()); !e.Control || e.Taken {
		t.Fatalf("end = %+v", e)
	}
	waitFor(t, "the computer's size back", sizeIs(o, 120, 40))
}

// Keepalives hold the drive past the lease.
func TestFitHeldByKeepalives(t *testing.T) {
	old := termLease
	termLease = 300 * time.Millisecond
	t.Cleanup(func() { termLease = old })
	n, o, hub, events := fitNode(t)
	if _, err := n.terminalWatch(context.Background(), fitPane, fitControl(44, 30)); err != nil {
		t.Fatal(err)
	}
	for range 8 {
		_ = hub.Notify("terminal.keepalive", map[string]any{"session_ids": []string{fitPane}})
		time.Sleep(100 * time.Millisecond) // sleep-ok: renewing the lease on the hub's pace, shortened
	}
	if e := endOf(events()); e != nil {
		t.Fatalf("ended while renewed: %+v", e)
	}
	if c, r := o.Size(fitHandle); c != 44 || r != 30 {
		t.Fatalf("Orca has %dx%d", c, r)
	}
}

// Someone at the computer takes the terminal back (Orca's restore): the drive ends as taken back, nothing is fitted
// again, and the size the person chose stays.
func TestFitTakenBackAtTheComputer(t *testing.T) {
	n, o, hub, events := fitNode(t)
	if _, err := n.terminalWatch(context.Background(), fitPane, fitControl(44, 30)); err != nil {
		t.Fatal(err)
	}
	o.Reclaim(fitHandle)
	o.SetSize(fitHandle, 132, 43) // and lays it out at their window's size
	waitFor(t, "the end", func() bool { return endOf(events()) != nil })
	if e := endOf(events()); !e.Control || !e.Taken || !e.TakenBack {
		t.Fatalf("end = %+v", e)
	}
	_ = hub.Notify("terminal.resize", map[string]any{"session_id": fitPane, "cols": 40, "rows": 18})
	waitFor(t, "the record dropped", func() bool { return !fitFileThere(n) })
	time.Sleep(100 * time.Millisecond) // sleep-ok: nothing more may happen
	if f, _ := fits(o); f != 1 {
		t.Fatalf("fitted %d times, want once: never against the person who took it back", f)
	}
	if c, r := o.Size(fitHandle); c != 132 || r != 43 {
		t.Fatalf("Orca has %dx%d, want the person's 132x43", c, r)
	}
}

// A desktop Orca says its restore by the display mode ("auto" turns "desktop"), even where the size cannot be read.
func TestFitTakenBackByTheDisplayMode(t *testing.T) {
	n, o, _, events := fitNode(t)
	n.hosts.Get(host.Orca).(*orcaHost).termSize = func(context.Context, int) (int, int, error) {
		return 0, 0, errors.New("not on this platform")
	}
	o.SetDisplayMode(fitHandle, "auto", false)
	if _, err := n.terminalWatch(context.Background(), fitPane, fitControl(44, 30)); err != nil {
		t.Fatal(err)
	}
	o.Reclaim(fitHandle)
	waitFor(t, "the end", func() bool { return endOf(events()) != nil })
	if e := endOf(events()); !e.TakenBack {
		t.Fatalf("end = %+v", e)
	}
}

// The terminal closing ends the drive.
func TestFitEndsWhenTheTerminalCloses(t *testing.T) {
	n, o, _, events := fitNode(t)
	if _, err := n.terminalWatch(context.Background(), fitPane, fitControl(44, 30)); err != nil {
		t.Fatal(err)
	}
	o.SetTerminals() // gone
	waitFor(t, "the end", func() bool { return endOf(events()) != nil })
	if e := endOf(events()); !e.Control || e.Taken {
		t.Fatalf("end = %+v", e)
	}
	waitFor(t, "the record dropped", func() bool { return !fitFileThere(n) })
}

// The machine's engine set changing ends every drive and gives the size back through the host that fitted it.
func TestFitGivenBackWhenTheEngineSwitches(t *testing.T) {
	n, o, _, events := fitNode(t)
	if _, err := n.terminalWatch(context.Background(), fitPane, fitControl(44, 30)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.engLists.Wait)
	if err := n.useEngine(t.Context(), proto.EngineHerdrCore); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the computer's size back", sizeIs(o, 120, 40))
	waitFor(t, "the terminal end event", func() bool { return endOf(events()) != nil })
	if e := endOf(events()); !e.Control {
		t.Fatalf("end = %+v", e)
	}
}

// An Orca without terminal.resizeForClient: the plain view as before, nothing fitted, and not offered again.
func TestFitOnAnOrcaWithoutTheMethod(t *testing.T) {
	n, o, _, _ := fitNode(t)
	o.Lack(orcart.FitMethod)
	if _, err := n.terminalWatch(context.Background(), fitPane, fitControl(44, 30)); !errors.Is(err, errNoTermStream) {
		t.Fatalf("watch = %v, want the plain view", err)
	}
	if n.canFit() {
		t.Fatal("still offers to fit")
	}
	if _, err := n.terminalWatch(context.Background(), fitPane, fitControl(44, 30)); !errors.Is(err, errNoTermStream) {
		t.Fatalf("again = %v", err)
	}
	if c, r := o.Size(fitHandle); c != 120 || r != 40 || fitFileThere(n) {
		t.Fatalf("Orca has %dx%d, record %v", c, r, fitFileThere(n))
	}
	if got := o.Count(orcart.FitMethod); got != 1 {
		t.Fatalf("asked Orca %d times, want once", got)
	}
}

// Orca refusing the fit (a request its schema does not take: nothing done) is the plain view, not an error the app
// would retry; no record stays.
func TestFitRefusedByOrcaIsThePlainView(t *testing.T) {
	n, o, _, _ := fitNode(t)
	o.Unknown(orcart.FitMethod, "clientId") // as an Orca whose schema had no client id would refuse it
	if _, err := n.terminalWatch(context.Background(), fitPane, fitControl(44, 30)); !errors.Is(err, errNoTermStream) {
		t.Fatalf("watch = %v, want the plain view", err)
	}
	if c, r := o.Size(fitHandle); c != 120 || r != 40 || fitFileThere(n) {
		t.Fatalf("Orca has %dx%d, record %v", c, r, fitFileThere(n))
	}
}

// A fit whose answer failed, so Orca may have made it: the node gives it back at once and keeps no record.
func TestFitWithAnUnknownOutcomeIsGivenBack(t *testing.T) {
	n, o, _, _ := fitNode(t)
	o.Handle(orcart.FitMethod, func(p map[string]any) any {
		if p["mode"] == "mobile-fit" {
			return orcarttest.Refuse("runtime_error", "resize_failed") // made (the fake applied it), the answer lost
		}
		return map[string]any{"terminal": map[string]any{"handle": fitHandle, "cols": 120, "rows": 40, "mode": "desktop-fit"}}
	})
	_, err := n.terminalWatch(context.Background(), fitPane, fitControl(44, 30))
	if err == nil || errors.Is(err, errNoTermStream) {
		t.Fatalf("watch = %v, want the failure", err)
	}
	if c, r := o.Size(fitHandle); c != 120 || r != 40 {
		t.Fatalf("Orca has %dx%d, want the computer's size back", c, r)
	}
	if _, restores := fits(o); restores != 1 || fitFileThere(n) {
		t.Fatalf("%d restores, record %v", restores, fitFileThere(n))
	}
}

// An app that cannot drive a terminal by reading its screen (no fit) gets the plain view; nothing is fitted.
func TestNoFitWithoutTheAppsWord(t *testing.T) {
	n, o, _, _ := fitNode(t)
	if _, err := n.terminalWatch(context.Background(), fitPane, &termControl{Cols: 44, Rows: 30}); !errors.Is(err, errNoTermStream) {
		t.Fatalf("watch = %v", err)
	}
	if got := o.Count(orcart.FitMethod); got != 0 {
		t.Fatalf("asked Orca %d times", got)
	}
}

// Orca's own phone app has the terminal at its size: attach_busy, unless the user said take it over.
func TestFitAsksBeforeTakingItFromOrcasPhone(t *testing.T) {
	n, o, _, _ := fitNode(t)
	o.SetDisplayMode(fitHandle, "", true)
	_, err := n.terminalWatch(context.Background(), fitPane, fitControl(44, 30))
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "attach_busy" {
		t.Fatalf("watch = %v, want attach_busy", err)
	}
	if got, _ := fits(o); got != 0 || fitFileThere(n) {
		t.Fatalf("fitted %d times, record %v", got, fitFileThere(n))
	}
	if _, err := n.terminalWatch(context.Background(), fitPane, &termControl{Cols: 44, Rows: 30, Fit: true, Takeover: true}); err != nil {
		t.Fatal(err)
	}
	if c, _ := o.Size(fitHandle); c != 44 {
		t.Fatalf("not fitted on takeover: %d columns", c)
	}
}

// Another device taking the terminal over is a drive of its own: fitted to its size, with no size given back in
// between; letting go gives back the computer's.
func TestFitHandedToTheNextDevice(t *testing.T) {
	n, o, _, _ := fitNode(t)
	if _, err := n.terminalWatch(context.Background(), fitPane, fitControl(44, 30)); err != nil {
		t.Fatal(err)
	}
	if _, err := n.terminalWatch(context.Background(), fitPane, fitControl(50, 25)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // sleep-ok: the first drive's end runs on its own goroutine
	if f, r := fits(o); f != 2 || r != 0 {
		t.Fatalf("%d fits and %d restores, want two and none", f, r)
	}
	if c, r := o.Size(fitHandle); c != 50 || r != 25 {
		t.Fatalf("Orca has %dx%d", c, r)
	}
	n.terminalUnwatch(fitPane)
	waitFor(t, "the computer's size back", sizeIs(o, 120, 40))
	noInvalid(t, o)
}

// A fit a node run left behind (killed before it gave it back) is given back by the next one, before anything else
// fits that terminal; a record nothing can give back is kept for later.
func TestFitLeftByAnEarlierRunIsGivenBack(t *testing.T) {
	n, o, _, _ := fitNode(t)
	if _, err := (&orcart.Client{MetaPath: o.MetaPath}).Fit(context.Background(), orcart.Target{Handle: fitHandle}, orcart.ClientID, 44, 30); err != nil {
		t.Fatal(err)
	}
	hold := `{"pane":"tab1:leaf1","handle":"term_1","incarnation":"inc-term_1","cols":44,"rows":30}`
	seedFitFile(t, n, testFitRecord{ID: "earlier", Kind: host.Orca, Pane: "orca:tab1:leaf1", Hold: hold, At: time.Now()})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n.sweepFitsOnce(ctx)
	if c, r := o.Size(fitHandle); c != 120 || r != 40 {
		t.Fatalf("Orca has %dx%d", c, r)
	}
	if fitFileThere(n) {
		t.Fatal("the record stayed")
	}
}

// The sweep reaches Orca even when the machine's engine set no longer holds it.
func TestFitLeftBehindIsGivenBackWithoutOrcaInTheEngineSet(t *testing.T) {
	n, o, _, _ := fitNode(t)
	if _, err := (&orcart.Client{MetaPath: o.MetaPath}).Fit(context.Background(), orcart.Target{Handle: fitHandle}, orcart.ClientID, 44, 30); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ORCA_USER_DATA_PATH", filepath.Dir(o.MetaPath)) // where the fresh client finds this runtime
	n.hosts = host.NewRegistry()
	n.eng.name = proto.EngineHerdr
	hold := `{"pane":"tab1:leaf1","handle":"term_1"}`
	seedFitFile(t, n, testFitRecord{ID: "earlier", Kind: host.Orca, Pane: "orca:tab1:leaf1", Hold: hold, At: time.Now()})
	n.sweepFitsOnce(context.Background())
	if c, r := o.Size(fitHandle); c != 120 || r != 40 || fitFileThere(n) {
		t.Fatalf("Orca has %dx%d, record %v", c, r, fitFileThere(n))
	}
}

// Orca not running: the record stays for a later sweep (nothing is dropped on a guess).
func TestFitRecordKeptWhileOrcaIsDown(t *testing.T) {
	n, o, _, _ := fitNode(t)
	hold := `{"pane":"tab1:leaf1","handle":"term_1"}`
	seedFitFile(t, n, testFitRecord{ID: "earlier", Kind: host.Orca, Pane: "orca:tab1:leaf1", Hold: hold, At: time.Now()})
	o.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	n.sweepFitsOnce(context.Background())
	if !fitFileThere(n) || len(n.fitBook().Left()) != 1 {
		t.Fatal("the record went while Orca could not be asked")
	}
	if err := o.Start(); err != nil {
		t.Fatal(err)
	}
	n.sweepFitsOnce(ctx)
	if fitFileThere(n) {
		t.Fatal("the record stayed once Orca answered")
	}
}

// A record that cannot be written means no fit is made.
func TestNoFitWithoutARecord(t *testing.T) {
	n, o, _, _ := fitNode(t)
	if err := os.WriteFile(filepath.Join(n.dir, fitsFile+".tmp"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(n.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(n.dir, 0o700) })
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere")
	}
	_, err := n.terminalWatch(context.Background(), fitPane, fitControl(44, 30))
	if err == nil || !strings.Contains(err.Error(), "record") {
		t.Fatalf("watch = %v, want refused for want of a record", err)
	}
	if got, _ := fits(o); got != 0 {
		t.Fatalf("fitted %d times", got)
	}
	_ = os.Chmod(n.dir, 0o700)
}
