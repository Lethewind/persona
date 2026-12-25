package extmgr

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// One computer_run reads the Mac's app list and window list more than once before anything is done, and each read is
// a round trip to the Mac. The reads with the same arguments, before the same thing, share one answer
// (computer_reads.go). What is read again is read of Cua Driver each time: after a card the user answered, before
// each of steps run one at a time, and protectedapps' own look again for a pid its first app list lacked.

const (
	// readsID is the fake Mac of these tests.
	readsID = "mac-reads"
	// readsApps is its app list with the pid of the window the calls go to (Calculator, pid 63), as it usually is.
	readsApps = `{"apps": [{"name": "Calculator", "bundle_id": "com.apple.calculator", "pid": 63, "running": true},` +
		` {"name": "Terminal", "bundle_id": "com.apple.Terminal", "pid": 20, "running": true}]}`
	// readsWindows is Calculator's window.
	readsWindows = `{"windows": [{"app_name": "Calculator", "pid": 63, "window_id": 3, "is_on_screen": true, "z_index": 4}]}`
)

// readsCall is one computer_run of the six shapes a call takes.
type readsCall struct {
	name, args string
	// steps is how many actions it sends (run_steps, or a script's run_script).
	steps int
}

var readsCalls = []readsCall{
	{"a step names the app", `{"machine": "mac-reads", "steps": [{"click": {"app": "Calculator", "name": "7"}}]}`, 1},
	{"the call names the app", `{"machine": "mac-reads", "app": "Calculator", "steps": [{"tool": "press_key", "args": {"key": "return"}}]}`, 1},
	{"a script", `{"machine": "mac-reads", "script": "await cua.getApp(\"Calculator\"); return 1"}`, 1},
	{"two steps naming no app", `{"machine": "mac-reads", "steps": [{"tool": "press_key", "args": {"key": "return"}}, {"tool": "press_key", "args": {"key": "space"}}]}`, 2},
	{"a pid", `{"machine": "mac-reads", "pid": 63, "steps": [{"tool": "press_key", "args": {"key": "return"}}]}`, 1},
	{"a window_id", `{"machine": "mac-reads", "window_id": 3, "steps": [{"tool": "press_key", "args": {"key": "return"}}]}`, 1},
}

// reads is the list_apps and list_windows a computer_run sent to the Mac, in order, each as "apps" or "windows" and
// its arguments: "apps{}", "windows{\"app\":\"Calculator\"}".
type reads []string

func (r reads) count(tool, args string) int {
	n := 0
	for _, c := range r {
		if c == tool+args {
			n++
		}
	}
	return n
}

// readsMac is a fake Mac with the computer-use extension on for it. apps and windows answer its list_apps and
// list_windows by how many list_apps and list_windows it was asked before.
type readsMac struct {
	h      *Manager
	ctx    context.Context
	seen   func() (statuses int, calls []computerCallSeen)
	change sync.Mutex
	apps   func(tool string, reads int) string
	other  func(reads int) string // the window list, for a Mac that changes
}

func newReadsMac(t *testing.T, config, apps, windows string) *readsMac {
	return newReadsMacBy(t, config, func(string, int) string { return apps }, func(int) string { return windows })
}

func newReadsMacBy(t *testing.T, config string, apps func(tool string, reads int) string, windows func(reads int) string) *readsMac {
	t.Helper()
	h, _ := extensionTestHub(t)
	_, seen := computerMac(t, h, readsID)
	deskOf(h)
	ctx := context.Background()
	if err := h.extensions.reg.SetEnabled(ctx, cuaExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, cuaExtensionID, json.RawMessage(config), "test"); err != nil {
		t.Fatal(err)
	}
	fakeNoLockMu.Lock()
	m := &readsMac{h: h, ctx: ctx, seen: seen, apps: apps, other: windows}
	fakeScreen[readsID] = func(tool string, reads int) string {
		m.change.Lock()
		defer m.change.Unlock()
		if tool == "list_apps" {
			return m.apps(tool, reads)
		}
		return m.other(reads)
	}
	fakeNoLockMu.Unlock()
	t.Cleanup(func() {
		fakeNoLockMu.Lock()
		delete(fakeScreen, readsID)
		fakeNoLockMu.Unlock()
	})
	return m
}

// setWindows is the Mac's window list from now on.
func (m *readsMac) setWindows(windows func(reads int) string) {
	m.change.Lock()
	m.other = windows
	m.change.Unlock()
}

// run is one computer_run with args, refused or not; and what it read of the Mac and the steps it sent.
func (m *readsMac) run(args string) (res proto.ToolResult, read reads, steps int) {
	_, before := m.seen()
	res = m.h.callComputerTool(m.ctx, "conv-reads", "computer_run", json.RawMessage(args))
	_, after := m.seen()
	for _, c := range after[len(before):] {
		switch c.Tool {
		case "run_steps", "run_script":
			steps++
		case "list_apps", "list_windows":
			raw, _ := json.Marshal(c.Args)
			read = append(read, c.Tool[5:]+string(raw))
		}
	}
	return res, read, steps
}

// mustRun is run for a call that goes through.
func (m *readsMac) mustRun(t *testing.T, c readsCall) reads {
	t.Helper()
	res, read, steps := m.run(c.args)
	if res.IsError {
		t.Fatalf("%s: %+v", c.name, res)
	}
	if steps != c.steps {
		t.Fatalf("%s: %d steps sent, want %d", c.name, steps, c.steps)
	}
	return read
}

// Before anything is done, the app list is read once for a step, whatever the shape of the call: it was read by the
// search for a pid's app, by protectedapps' check and by the approval of apps, each on its own.
func TestComputerReadsSharedBeforeAStep(t *testing.T) {
	m := newReadsMac(t, `{"machines": ["mac-reads"], "app_approval": false}`, readsApps, readsWindows)
	for _, c := range readsCalls {
		read := m.mustRun(t, c)
		if got := read.count("apps", "{}"); got != c.steps {
			t.Errorf("%s: the app list was read %d times for %d step(s); once before each is enough: %v", c.name, got, c.steps, read)
		}
	}
}

// A call with a window_id and no pid reads the whole window list twice, and that stays: once under the call's own
// session label, to find the window's app (the owner's Stop ends that session, and then it is not read), and once
// under the manager's own label, by protectedapps' check, which no one's Stop ends. What one label was answered is
// not used for the other.
func TestComputerReadsWindowListIsReadForEachSessionLabel(t *testing.T) {
	m := newReadsMac(t, `{"machines": ["mac-reads"], "app_approval": false}`, readsApps, readsWindows)
	read := m.mustRun(t, readsCalls[5])
	if got := read.count("windows", "{}"); got != 2 {
		t.Fatalf("the window list was read %d times without arguments; twice, once for each session label: %v", got, read)
	}
	if got := read.count("apps", "{}"); got != 1 {
		t.Fatalf("the app list was read %d times; once is enough: %v", got, read)
	}
}

// Each computer_run reads for itself: nothing of one is kept for the next.
func TestComputerReadsAreNotKeptForTheNextCall(t *testing.T) {
	m := newReadsMac(t, `{"machines": ["mac-reads"], "app_approval": false}`, readsApps, readsWindows)
	c := readsCalls[0]
	m.mustRun(t, c)
	read := m.mustRun(t, c)
	if got := read.count("apps", "{}"); got != 1 {
		t.Fatalf("the second call read the app list %d times; it reads for itself: %v", got, read)
	}
}

// A card can wait for minutes: what was read before it is not what the Mac is now. The check after it reads again,
// and sees what came up while the card was up.
func TestComputerReadsAgainAfterACard(t *testing.T) {
	m := newReadsMac(t, `{"machines": ["mac-reads"], "confirm": true}`, readsApps, readsWindows)
	c := readsCalls[0]
	prompt := func(int) string {
		return `{"windows": [{"app_name": "UserNotificationCenter", "pid": 99, "is_on_screen": true}]}`
	}
	res, read, steps := m.answerCard(t, c, func() { m.setWindows(prompt) })
	if !res.IsError || !strings.Contains(res.Content[0].Text, "prompt (UserNotificationCenter) is on its screen") {
		t.Fatalf("a prompt that came up while the card was up is seen by the check after it: %+v", res)
	}
	if steps != 0 {
		t.Fatalf("%d steps were sent under a prompt", steps)
	}
	// Before the card once. After it once, and once more for pid 99, which that list lacks: protectedapps' look
	// again for a pid that came up since, which is Cua Driver's own answer each time.
	if got := read.count("apps", "{}"); got != 3 {
		t.Fatalf("the app list was read %d times; once before the card, once after it and once more for the prompt's pid: %v", got, read)
	}
	if strings.Join(read, " ") != `windows{"app":"Calculator"} apps{} windows{} apps{} windows{} apps{}` {
		t.Fatalf("the Mac is read again after the card, not answered from what was read before it: %v", read)
	}
}

// answerCard is one computer_run whose card is answered with allow, with the Mac as set once the card is up.
func (m *readsMac) answerCard(t *testing.T, c readsCall, meanwhile func()) (res proto.ToolResult, read reads, steps int) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		res, read, steps = m.run(c.args)
	}()
	select {
	case card := <-deskOf(m.h).ch:
		if meanwhile != nil {
			meanwhile()
		}
		yes := true
		card.answer <- proto.Resolution{Allow: &yes}
	case <-time.After(5 * time.Second):
		t.Fatal("no card")
	}
	<-done
	return res, read, steps
}

// Steps naming no app run one at a time, and each one after the first is checked on the Mac as it is then: the step
// before it may have brought a prompt up, which stops the rest.
func TestComputerReadsAgainBeforeEachStep(t *testing.T) {
	m := newReadsMac(t, `{"machines": ["mac-reads"], "app_approval": false}`, readsApps, readsWindows)
	c := readsCalls[3]
	// The first key brings a prompt up: the window list says so from the manager's second read of it on, which is
	// the one before the second step (reads is how many list_windows were asked before this one).
	m.setWindows(func(reads int) string {
		if reads > 0 {
			return `{"windows": [{"app_name": "UserNotificationCenter", "pid": 99, "is_on_screen": true}]}`
		}
		return readsWindows
	})
	res, read, steps := m.run(c.args)
	if !res.IsError || !strings.Contains(res.Content[0].Text, "Stopped before step 2 of 2") {
		t.Fatalf("a prompt the first step brought up stops the second: %+v", res)
	}
	if steps != 1 {
		t.Fatalf("%d steps were sent; the first alone", steps)
	}
	// Before the first step: windows, apps. Before the second: windows again (the prompt), apps, and apps once more
	// for the prompt's pid.
	if strings.Join(read, " ") != `windows{} apps{} windows{} apps{} apps{}` {
		t.Fatalf("the Mac is read again before the second step, not answered from what was read before the first: %v", read)
	}
}

// A pid the app list lacks may be an app that came up since the list was read, a prompt or System Settings among
// them. protectedapps reads the list once more for it, and that read is Cua Driver's own: it is never answered from
// the list read before, which is what lacked the pid. Here the window says its app by a name of its own, which is
// not one of System Settings' (the names macOS gives it are not all known): which app it is, is said by the app
// list, and only by the one read after the first.
func TestComputerReadsUnknownPidIsAskedOfTheMacAgain(t *testing.T) {
	apps := func(_ string, reads int) string {
		if reads == 0 {
			return readsApps
		}
		return `{"apps": [{"name": "Calculator", "bundle_id": "com.apple.calculator", "pid": 63, "running": true},` +
			` {"name": "Systémové nastavenia", "bundle_id": "com.apple.systempreferences", "pid": 70, "running": true}]}`
	}
	m := newReadsMacBy(t, `{"machines": ["mac-reads"], "app_approval": false}`, apps, func(int) string { return readsWindows })
	// A window of pid 70 is on the screen, over the point the call goes to; its name says nothing of System Settings.
	m.setWindows(func(int) string {
		return `{"windows": [{"app_name": "Systémové nastavenia", "pid": 70, "window_id": 7, "is_on_screen": true, "z_index": 9,` +
			` "bounds": {"x": 0, "y": 0, "width": 800, "height": 600}}]}`
	})
	res, read, steps := m.run(`{"machine": "mac-reads", "steps": [{"click": {"app": "Calculator", "x": 10, "y": 10}}]}`)
	if !res.IsError || !strings.Contains(res.Content[0].Text, "Systémové nastavenia") {
		t.Fatalf("System Settings came up since the app list was read, and is on top where this would click: refused, got %+v", res)
	}
	if steps != 0 {
		t.Fatalf("%d steps were sent", steps)
	}
	if got := read.count("apps", "{}"); got != 2 {
		t.Fatalf("the app list was read %d times: the pid the first list lacked is asked of the Mac again: %v", got, read)
	}
}

// A read that failed is not kept: the next read of the same list is asked of the Mac again, and goes by what it
// answers then.
func TestComputerReadsFailedReadIsNotKept(t *testing.T) {
	apps := func(_ string, reads int) string {
		if reads == 0 {
			return "" // answered nothing
		}
		return readsApps
	}
	m := newReadsMacBy(t, `{"machines": ["mac-reads"], "app_approval": false}`, apps, func(int) string { return readsWindows })
	res, read, _ := m.run(readsCalls[5].args) // a window_id: the app list is read for the window's pid
	if res.IsError {
		t.Fatalf("the app list answered nothing once and was read again: %+v", res)
	}
	if got := read.count("apps", "{}"); got != 2 {
		t.Fatalf("the app list was read %d times: a read that failed is not kept, so it is asked again: %v", got, read)
	}
}

// The app list of a Mac does not always have the pid of the window a call goes to. Then protectedapps reads the list
// once more for that pid, for an app that came up since, and that read is not shared: for each step, the app list
// is read twice, the first by the search for the pid's app or by the approval of apps and the check, and the second
// by protectedapps for the pid. The window list is read as it is for a list that has the pid (once before each
// step, and twice for a call with a window_id, under each session label).
func TestComputerReadsWhenTheAppListLacksThePid(t *testing.T) {
	// The app list has neither pid 63 nor pid 99, and says so each time it is read.
	apps := `{"apps": [{"name": "Terminal", "bundle_id": "com.apple.Terminal", "pid": 20, "running": true}]}`
	m := newReadsMac(t, `{"machines": ["mac-reads"], "app_approval": false}`, apps, readsWindows)
	for _, c := range readsCalls {
		read := m.mustRun(t, c)
		want := 2 * c.steps
		if got := read.count("apps", "{}"); got != want {
			t.Errorf("%s: the app list was read %d times, want %d (once, and once more for the pid the list lacks, before each step): %v",
				c.name, got, want, read)
		}
	}
}

// While System Settings is open, keys that name no app and no place go to whichever app is frontmost, and are refused
// when that is System Settings. Its window's pid is not in the first app list (it came up since): protectedapps reads
// the list once more for it, that read is Cua Driver's own, and the list it gets says which app is in front.
func TestComputerReadsFrontmostAppIsReadOfTheMac(t *testing.T) {
	apps := func(_ string, reads int) string {
		if reads == 0 {
			return readsApps
		}
		return `{"apps": [{"name": "Calculator", "bundle_id": "com.apple.calculator", "pid": 63, "running": true},` +
			` {"name": "System Settings", "bundle_id": "com.apple.systempreferences", "pid": 70, "running": true, "active": true}]}`
	}
	m := newReadsMacBy(t, `{"machines": ["mac-reads"], "app_approval": false}`, apps, func(int) string {
		return `{"windows": [{"app_name": "Calculator", "pid": 63, "window_id": 3, "is_on_screen": true, "z_index": 4},` +
			` {"app_name": "System Settings", "pid": 70, "window_id": 7, "is_on_screen": true, "z_index": 1}]}`
	})
	res, read, steps := m.run(`{"machine": "mac-reads", "steps": [{"tool": "press_key", "args": {"key": "return"}}]}`)
	if !res.IsError || !strings.Contains(res.Content[0].Text, "System Settings") {
		t.Fatalf("System Settings is the app in front, as the app list read again says: the keys are refused, got %+v", res)
	}
	if steps != 0 {
		t.Fatalf("%d steps were sent", steps)
	}
	if got := read.count("apps", "{}"); got != 2 {
		t.Fatalf("the app list was read %d times: once, and once more for the pid the first list lacks: %v", got, read)
	}
}

// newEpoch on a nil screenReads is a no-op, so non-computer_run paths in callComputerToolFrom never panic.
func TestComputerReadsNilNewEpoch(t *testing.T) {
	var r *screenReads
	r.newEpoch()
}

// Secret fills show a hand-off card after resolving the app with list_apps, and then check the Mac again with
// protectedLook after the card is answered: the post-card check must read list_apps from Cua Driver again, never
// reusing the pre-card read.
func TestComputerReadsSecretFillReadsAgainAfterCard(t *testing.T) {
	f := newComputerFillHarness(t)
	out := f.run(`{"machine": "mac", "app": "Example Sign In", "steps": ` + computerFillTestSteps + `, "observe": {}}`)
	if out.IsError {
		t.Fatalf("fill: %+v", out)
	}
	_, calls := f.seen()
	appsReads := 0
	for _, c := range calls {
		if c.Tool == "list_apps" {
			appsReads++
		}
	}
	if appsReads != 2 {
		t.Fatalf("list_apps was read %d times across a secret-fill card, want 2 (before and after the card): %+v", appsReads, calls)
	}
}
