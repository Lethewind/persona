package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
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
		n.terms.Unwatch(fitPane)
		waitFor(t, "every fit given back", func() bool { return len(termhost.BookFor(n.dir).Left()) == 0 && !fitFileThere(n) })
		cancel()
		_ = n2hW.Close()
		_ = h2nW.Close()
	})
	return n, o, hub, func() []termEvent { mu.Lock(); defer mu.Unlock(); return append([]termEvent(nil), got...) }
}

func fitFileThere(n *Node) bool {
	_, err := os.Stat(filepath.Join(n.dir, termhost.FitsFile))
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
	if err := os.WriteFile(filepath.Join(n.dir, termhost.FitsFile), b, 0o600); err != nil {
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
	n.terms.Unwatch(fitPane)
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
	if _, err := n.terminalWatch(context.Background(), fitPane, nil); !errors.Is(err, termhost.ErrNoStream) {
		t.Fatalf("watch without control = %v, want the plain view", err)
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
	n.termManager().SweepFitsOnce(context.Background())
	if c, r := o.Size(fitHandle); c != 120 || r != 40 || fitFileThere(n) {
		t.Fatalf("Orca has %dx%d, record %v", c, r, fitFileThere(n))
	}
}
