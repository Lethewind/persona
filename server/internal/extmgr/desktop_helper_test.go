package extmgr

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/update"
)

// fakeHelperSource is a devices list with a release site behind it (devices.Devices.HelperDownload), counting the
// lookups the hub makes.
type fakeHelperSource struct {
	Devices
	file  update.File
	err   error
	asked atomic.Int32
	// arrived, hold and stop gate the lookups (holdLookups): each lookup sends a token to arrived and then waits
	// for a token from hold, or for stop to close when the test ends.
	arrived, hold, stop chan struct{}
}

func (f *fakeHelperSource) HelperDownload(ctx context.Context, _, _, _ string) ([]string, update.File, error) {
	f.asked.Add(1)
	if f.arrived != nil {
		f.arrived <- struct{}{}
	}
	if f.hold != nil {
		select {
		case <-f.hold:
		case <-ctx.Done():
			return nil, update.File{}, ctx.Err()
		case <-f.stop:
			return nil, update.File{}, context.Canceled
		}
	}
	if f.err != nil {
		return nil, update.File{}, f.err
	}
	return []string{"https://dl.example/persona-screen-windows-amd64.exe.gz"}, f.file, nil
}

// holdLookups gates src's lookups: each one sends a token to arrived and then waits for a token from hold, so a test
// can act while a run is in flight. The gate opens when the test ends.
func holdLookups(t *testing.T, src *fakeHelperSource) (arrived, hold chan struct{}) {
	t.Helper()
	src.arrived, src.hold, src.stop = make(chan struct{}, 8), make(chan struct{}, 8), make(chan struct{})
	t.Cleanup(func() { close(src.stop) })
	return src.arrived, src.hold
}

// fakeHelperViews is the same with the computers it lists (machinesNow reads them).
type fakeHelperViews struct {
	*fakeHelperSource
	mu    sync.Mutex
	views []devices.View
}

func (f *fakeHelperViews) Views() []devices.View {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]devices.View(nil), f.views...)
}

func (f *fakeHelperViews) set(id string, online bool) {
	f.setReach(id, online, online)
}

// setReach lists one computer that is online and reachable as told: the hub can lose a computer's peer and get it
// back while the computer itself never went offline.
func (f *fakeHelperViews) setReach(id string, online, reachable bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.views = []devices.View{{
		Summary: devices.Summary{ID: id, Name: id, Online: online, Reachable: reachable},
		Info:    proto.NodeInfo{OS: "windows", Arch: "amd64"},
	}}
}

// helperRig is a computer whose node answers desktop.status with an answer the test can change (nil: the unknown
// method of a node from before desktop.status) and screen.helper_install with installErr (nil: the version and the
// sha256 of the build it installed), counting the installs. Installs can be held at the node, so a test can act
// while one is in flight.
type helperRig struct {
	machine *Machine
	stop    chan struct{}

	mu         sync.Mutex
	answer     *proto.Desktop
	installErr error
	installs   int
	installSHA string
	hold       chan struct{} // when set, an install waits for a token from it before it answers
	arrived    chan struct{} // when set, one token per install that reached the node
}

func newHelperRig(t *testing.T, h *Manager, id, goos string, answer *proto.Desktop, installErr error) *helperRig {
	t.Helper()
	r := &helperRig{stop: make(chan struct{}), answer: answer, installErr: installErr, installSHA: "abc"}
	ctx, cancel := context.WithCancel(context.Background())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubSide, nodeSide := rpc.New("h", h2nW), rpc.New("n", n2hW)
	nodeSide.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		r.mu.Lock()
		switch method {
		case "desktop.status":
			d := r.answer
			r.mu.Unlock()
			if d == nil {
				return nil, &rpc.Error{Message: "unknown method " + method}
			}
			return *d, nil
		case "screen.helper_install":
			r.installs++
			err, hold, arrived, sha := r.installErr, r.hold, r.arrived, r.installSHA
			r.mu.Unlock()
			if arrived != nil {
				arrived <- struct{}{}
			}
			if hold != nil {
				select {
				case <-hold:
				case <-r.stop:
				}
			}
			if err != nil {
				return nil, err
			}
			return map[string]any{"version": "0.1.0", "sha256": sha}, nil
		}
		r.mu.Unlock()
		return nil, &rpc.Error{Message: "unknown method " + method}
	}
	go func() { _ = hubSide.Serve(ctx, n2hR) }()
	go func() { _ = nodeSide.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); close(r.stop); _ = h2nW.Close(); _ = n2hW.Close() })
	m := newMachine(h, MachineConfig{ID: id, Name: id})
	m.peer, m.online, m.info = hubSide, true, proto.NodeInfo{OS: goos, Arch: "amd64"}
	h.fleetMu.Lock()
	h.machines, h.byID[id] = append(h.machines, m), m
	h.fleetMu.Unlock()
	r.machine = m
	return r
}

func (r *helperRig) installCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.installs
}

// report is the desktop.status answer from now on.
func (r *helperRig) report(d *proto.Desktop) {
	r.mu.Lock()
	r.answer = d
	r.mu.Unlock()
}

// installFailure is the screen.helper_install answer from now on (nil: the version and the build's sha256).
func (r *helperRig) installFailure(err error) {
	r.mu.Lock()
	r.installErr = err
	r.mu.Unlock()
}

// installHash is the sha256 the node reports for the build it installed, from now on ("" reports none).
func (r *helperRig) installHash(sha string) {
	r.mu.Lock()
	r.installSHA = sha
	r.mu.Unlock()
}

// holdInstalls makes each install send a token to arrived when it reaches the node and wait for a token from hold
// before it answers. Call it before the install it should hold.
func (r *helperRig) holdInstalls() (arrived, hold chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.arrived, r.hold = make(chan struct{}, 8), make(chan struct{}, 8)
	return r.arrived, r.hold
}

// helperNode is a computer whose node answers desktop.status with *answer and screen.helper_install with installErr,
// counting the installs.
func helperNode(t *testing.T, h *Manager, id, goos string, answer *proto.Desktop, installErr error) (*Machine, func() int) {
	r := newHelperRig(t, h, id, goos, answer, installErr)
	return r.machine, r.installCount
}

// helperDesktop is a desktop.status answer that advertises the video channel with helper installed (nil: none).
func helperDesktop(helper *proto.ScreenVideoHelper) *proto.Desktop {
	return &proto.Desktop{VNC: true, Port: 5900, ScreenVideo: &proto.ScreenVideo{Version: 1, Helper: helper}}
}

func currentHelperFile() update.File {
	return update.File{Name: "persona-screen-windows-amd64.exe.gz", Size: 10, SHA256: "gz-sha", BinarySHA256: "abc"}
}

func waitHelperState(t *testing.T, m *Machine, want string) screenHelperView {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if v := m.screenHelperView(); v.State == want {
			return v
		}
		if !time.Now().Before(deadline) {
			break
		}
		<-tick.C
	}
	t.Fatalf("state = %+v, want %s", m.screenHelperView(), want)
	return screenHelperView{}
}

func TestHubInstallsTheHelperWhenTheNodeHasNone(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	m, installs := helperNode(t, h, "w1", "windows", helperDesktop(nil), nil)

	h.refreshDesktop(context.Background(), m)
	if v := waitHelperState(t, m, "installed"); v.Version != "0.1.0" {
		t.Fatalf("view = %+v", v)
	}
	if installs() != 1 {
		t.Fatalf("installs = %d, want 1", installs())
	}
}

func TestHubSkipsACurrentHelper(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	answer := helperDesktop(&proto.ScreenVideoHelper{Version: "0.1.0", SHA256: "abc", Managed: "hub"})
	m, installs := helperNode(t, h, "w2", "windows", answer, nil)

	h.refreshDesktop(context.Background(), m)
	if v := waitHelperState(t, m, "installed"); v.Version != "0.1.0" {
		t.Fatalf("view = %+v", v)
	}
	if installs() != 0 {
		t.Fatalf("installs = %d, want 0", installs())
	}
}

// A reported hub helper whose hash is not the release's is upgraded: one install.
func TestHubUpgradesAHelperWithAnotherHash(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	answer := helperDesktop(&proto.ScreenVideoHelper{Version: "0.1.0", SHA256: "an-older-build", Managed: "hub"})
	m, installs := helperNode(t, h, "w2b", "windows", answer, nil)

	h.refreshDesktop(context.Background(), m)
	waitHelperState(t, m, "installed")
	if installs() != 1 {
		t.Fatalf("installs = %d, want 1", installs())
	}
}

func TestHubLeavesAnExternalHelperAlone(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	answer := helperDesktop(&proto.ScreenVideoHelper{Version: "9.9.9", SHA256: "zzz", Managed: "external"})
	m, installs := helperNode(t, h, "w3", "windows", answer, nil)

	h.refreshDesktop(context.Background(), m)
	if v := waitHelperState(t, m, "external"); v.Version != "9.9.9" {
		t.Fatalf("view = %+v", v)
	}
	if installs() != 0 {
		t.Fatalf("installs = %d, want 0", installs())
	}
}

func TestHubRecordsNoBuildAsUnavailable(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{err: devices.ErrNoHelper}
	m, installs := helperNode(t, h, "w4", "windows", helperDesktop(nil), nil)

	h.refreshDesktop(context.Background(), m)
	if v := waitHelperState(t, m, "unavailable"); v.Error == "" {
		t.Fatalf("view = %+v, want the reason", v)
	}
	if installs() != 0 {
		t.Fatalf("installs = %d, want 0", installs())
	}
}

// "Unavailable" is backed off like a failure: the release is not looked up again on the next refresh.
func TestHubBacksOffAfterNoBuild(t *testing.T) {
	h := newTestManager(t)
	src := &fakeHelperSource{err: devices.ErrNoHelper}
	h.opts.Devices = src
	m, installs := helperNode(t, h, "w4b", "windows", helperDesktop(nil), nil)

	for i := 0; i < 4; i++ {
		h.refreshDesktop(context.Background(), m)
		waitHelperState(t, m, "unavailable")
	}
	if src.asked.Load() != 1 {
		t.Fatalf("release lookups = %d, want 1 (the backoff must hold them)", src.asked.Load())
	}
	if installs() != 0 {
		t.Fatalf("installs = %d, want 0", installs())
	}
}

// A hub with no release source says so, and never stays at "installing".
func TestHubRecordsNoReleaseSourceAsUnavailable(t *testing.T) {
	h := newTestManager(t)
	m, installs := helperNode(t, h, "w4c", "windows", helperDesktop(nil), nil)

	h.refreshDesktop(context.Background(), m)
	if v := waitHelperState(t, m, "unavailable"); v.Error == "" {
		t.Fatalf("view = %+v, want the reason", v)
	}
	if installs() != 0 {
		t.Fatalf("installs = %d, want 0", installs())
	}
}

func TestHubBacksOffAfterAFailure(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	m, installs := helperNode(t, h, "w5", "windows", helperDesktop(nil), &rpc.Error{Code: "download_failed", Message: "boom"})

	for i := 0; i < 5; i++ {
		h.refreshDesktop(context.Background(), m)
		waitHelperState(t, m, "failed")
	}
	if got := installs(); got != 1 {
		t.Fatalf("installs = %d, want 1 (the backoff must hold the retries)", got)
	}
}

// A node that does not know screen.helper_install is unavailable, not a failure: the hub must not retry it three times.
func TestHubRecordsAnOldNodeAsUnavailable(t *testing.T) {
	for _, installErr := range []*rpc.Error{
		{Code: "unknown_method", Message: "unknown method screen.helper_install"},
		{Message: "unknown method screen.helper_install"},
	} {
		h := newTestManager(t)
		h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
		m, installs := helperNode(t, h, "w5b", "windows", helperDesktop(nil), installErr)

		for i := 0; i < 3; i++ {
			h.refreshDesktop(context.Background(), m)
			waitHelperState(t, m, "unavailable")
		}
		if v := m.screenHelperView(); v.Error == "" {
			t.Fatalf("%+v: view = %+v, want the reason", installErr, v)
		}
		if got := installs(); got != 1 {
			t.Fatalf("%+v: installs = %d, want 1", installErr, got)
		}
	}
}

// After the retries were given up, a refresh does nothing until the node reconnects or the user asks again.
func TestHubRetriesAfterAReconnect(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	m, installs := helperNode(t, h, "w5c", "windows", helperDesktop(nil), &rpc.Error{Code: "download_failed", Message: "boom"})

	h.refreshDesktop(context.Background(), m)
	waitHelperState(t, m, "failed")
	m.mu.Lock()
	m.screenHelper.Attempts, m.screenHelper.NextTry = screenHelperGiveUp, time.Now().Add(time.Hour)
	m.mu.Unlock()
	h.refreshDesktop(context.Background(), m)
	if got := installs(); got != 1 {
		t.Fatalf("installs = %d, want 1 (the give-up must hold)", got)
	}

	m.screenHelperReconnected()
	if v := m.screenHelperView(); v.State != "" || v.Error != "" {
		t.Fatalf("after the reconnect: view = %+v, want it cleared", v)
	}
	h.refreshDesktop(context.Background(), m)
	waitHelperState(t, m, "failed")
	if got := installs(); got != 2 {
		t.Fatalf("installs = %d, want 2 (the reconnect must retry)", got)
	}
}

// machinesNow clears the retry state when a computer comes back online, and only that.
func TestMachinesNowClearsTheHelperBackoffOnReconnect(t *testing.T) {
	h := newTestManager(t)
	src := &fakeHelperViews{fakeHelperSource: &fakeHelperSource{file: currentHelperFile()}}
	src.set("w", true)
	h.opts.Devices = src
	machines := h.machinesNow()
	if len(machines) != 1 {
		t.Fatalf("machines = %d, want 1", len(machines))
	}
	m := machines[0]
	seedHelperState(t, h, m, screenHelperInstall{State: "failed", Err: "boom"})

	src.set("w", false)
	h.machinesNow()
	if v := m.screenHelperView(); v.State != "failed" {
		t.Fatalf("offline: view = %+v, want the failure kept", v)
	}
	src.set("w", true)
	h.machinesNow()
	if v := m.screenHelperView(); v.State != "" {
		t.Fatalf("back online: view = %+v, want the backoff cleared", v)
	}

	seedHelperState(t, h, m, screenHelperInstall{State: "installed", Version: "0.1.0", CheckedKey: "k"})
	src.set("w", false)
	h.machinesNow()
	src.set("w", true)
	h.machinesNow()
	if v := m.screenHelperView(); v.State != "installed" || v.Version != "0.1.0" {
		t.Fatalf("an installed helper survives a reconnect: view = %+v", v)
	}
	m.mu.Lock()
	key := m.screenHelper.CheckedKey
	m.mu.Unlock()
	if key != "" {
		t.Fatalf("checked key after the reconnect = %q, want it cleared", key)
	}
}

// The hub losing and regaining a computer's peer is not a reconnect: a computer that stays online keeps its failed
// state, its attempts and its next try when only its Reachable flag flips.
func TestMachinesNowKeepsTheHelperBackoffWhenOnlyThePeerFlips(t *testing.T) {
	h := newTestManager(t)
	src := &fakeHelperViews{fakeHelperSource: &fakeHelperSource{file: currentHelperFile()}}
	src.set("w", true)
	h.opts.Devices = src
	machines := h.machinesNow()
	if len(machines) != 1 {
		t.Fatalf("machines = %d, want 1", len(machines))
	}
	m := machines[0]
	seedHelperState(t, h, m, screenHelperInstall{State: "failed", Err: "boom"})
	m.mu.Lock()
	attempts, nextTry := m.screenHelper.Attempts, m.screenHelper.NextTry
	m.mu.Unlock()

	src.setReach("w", true, false) // online, and the hub cannot reach it
	h.machinesNow()
	src.setReach("w", true, true) // reachable again: the connection never dropped
	h.machinesNow()

	if v := m.screenHelperView(); v.State != "failed" || v.Error != "boom" {
		t.Fatalf("view = %+v, want the failure kept", v)
	}
	m.mu.Lock()
	gotAttempts, gotNextTry := m.screenHelper.Attempts, m.screenHelper.NextTry
	m.mu.Unlock()
	if gotAttempts != attempts || !gotNextTry.Equal(nextTry) {
		t.Fatalf("attempts = %d, next try = %v, want %d and %v", gotAttempts, gotNextTry, attempts, nextTry)
	}
}

// A result from an older run that arrives after a newer run started is dropped: it must not overwrite the newer run.
func TestHubDropsALateFinisherFromAnOlderRun(t *testing.T) {
	h := newTestManager(t)
	src := &fakeHelperSource{file: currentHelperFile()}
	arrived, hold := holdLookups(t, src)
	h.opts.Devices = src
	m, installs := helperNode(t, h, "w17", "windows", helperDesktop(nil), nil)

	// The refresh's run installs and concludes.
	h.refreshDesktop(context.Background(), m)
	<-arrived
	older := helperRunToken(t, m)
	hold <- struct{}{}
	waitHelperState(t, m, "installed")

	// The manual action starts a newer run, held in its release lookup.
	mux := h.routes()
	if code, _ := call(t, mux, "POST", "/api/v1/machines/w17/desktop/helper", h.cfg.Token, ""); code != 200 {
		t.Fatalf("POST = %d, want 200", code)
	}
	<-arrived
	h.finishScreenHelper(m, older, screenHelperInstall{State: "failed", Err: "late"})
	if v := m.screenHelperView(); v.State == "failed" || v.Error != "" {
		t.Fatalf("view = %+v, a late result from an older run must be dropped", v)
	}
	hold <- struct{}{}
	waitHelperState(t, m, "installed")
	if installs() != 2 {
		t.Fatalf("installs = %d, want 2", installs())
	}
}

// The check window's key covers every fact the decision depended on, and says "none" when the node reported no helper.
func TestScreenHelperKeyChangesWithTheFacts(t *testing.T) {
	hub := &proto.ScreenVideoHelper{Version: "0.1.0", SHA256: "abc", Managed: "hub"}
	base := screenHelperKey("1.0.0", "windows", "amd64", hub)
	if again := screenHelperKey("1.0.0", "windows", "amd64", hub); again != base {
		t.Fatalf("the same facts gave %q, want %q", again, base)
	}
	none := screenHelperKey("1.0.0", "windows", "amd64", nil)
	if !strings.HasSuffix(none, "|none") {
		t.Fatalf("no helper reported: key = %q, want it to end in |none", none)
	}
	for name, key := range map[string]string{
		"hub version": screenHelperKey("1.1.0", "windows", "amd64", hub),
		"goos":        screenHelperKey("1.0.0", "linux", "amd64", hub),
		"arch":        screenHelperKey("1.0.0", "windows", "arm64", hub),
		"version":     screenHelperKey("1.0.0", "windows", "amd64", &proto.ScreenVideoHelper{Version: "0.2.0", SHA256: "abc", Managed: "hub"}),
		"sha256":      screenHelperKey("1.0.0", "windows", "amd64", &proto.ScreenVideoHelper{Version: "0.1.0", SHA256: "def", Managed: "hub"}),
		"managed":     screenHelperKey("1.0.0", "windows", "amd64", &proto.ScreenVideoHelper{Version: "0.1.0", SHA256: "abc", Managed: "external"}),
		"no helper":   none,
	} {
		if key == base {
			t.Fatalf("%s: key %q equals the base key", name, key)
		}
	}
}

// The manual action clears the backoff and the give-up, and reinstalls even a helper that is already current.
func TestHubPostForcesTheInstallAndClearsTheBackoff(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	answer := helperDesktop(&proto.ScreenVideoHelper{Version: "0.1.0", SHA256: "abc", Managed: "hub"})
	m, installs := helperNode(t, h, "w6", "windows", answer, nil)
	h.refreshDesktop(context.Background(), m)
	waitHelperState(t, m, "installed")
	if installs() != 0 {
		t.Fatalf("installs = %d, want 0 (the helper is current)", installs())
	}

	// The hub has given up: a refresh does nothing.
	m.mu.Lock()
	m.screenHelper.State, m.screenHelper.Err = "failed", "boom"
	m.screenHelper.Attempts, m.screenHelper.NextTry = screenHelperGiveUp, time.Now().Add(time.Hour)
	m.mu.Unlock()
	h.refreshDesktop(context.Background(), m)
	if installs() != 0 {
		t.Fatalf("installs = %d, want 0 (the give-up must hold)", installs())
	}

	mux := h.routes()
	if code, _ := call(t, mux, "POST", "/api/v1/machines/w6/desktop/helper", h.cfg.Token, ""); code != 200 {
		t.Fatalf("POST = %d, want 200", code)
	}
	waitHelperState(t, m, "installed")
	if got := installs(); got != 1 {
		t.Fatalf("installs = %d, want 1 (POST forces the install)", got)
	}
	if code, out := call(t, mux, "GET", "/api/v1/machines/w6/desktop/helper", h.cfg.Token, ""); code != 200 || out["state"] != "installed" {
		t.Fatalf("GET = %d %v, want 200 and the installed state", code, out)
	}
}

func TestHubSkipsTheHelperWhenTheModuleIsOff(t *testing.T) {
	h := newTestManagerWithModules(t, moduleswitch.Off("screen-share"))
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	m, installs := helperNode(t, h, "w7", "windows", helperDesktop(nil), nil)

	h.refreshDesktop(context.Background(), m)
	if installs() != 0 || m.screenHelperView().State != "" {
		t.Fatalf("installs = %d, view = %+v", installs(), m.screenHelperView())
	}
}

// The endpoints are part of the desktop: 404 with the module off, and POST must not install either.
func TestHubHelperRoutesHonourTheModuleGate(t *testing.T) {
	h := newTestManagerWithModules(t, moduleswitch.Off("screen-share"))
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	m, installs := helperNode(t, h, "w8", "windows", helperDesktop(nil), nil)
	mux := h.routes()

	if code, _ := call(t, mux, "GET", "/api/v1/machines/w8/desktop/helper", h.cfg.Token, ""); code != 404 {
		t.Fatalf("GET with the module off = %d, want 404", code)
	}
	if code, _ := call(t, mux, "POST", "/api/v1/machines/w8/desktop/helper", h.cfg.Token, ""); code != 409 {
		t.Fatalf("POST with the module off = %d, want 409", code)
	}
	if installs() != 0 || m.screenHelperView().State != "" {
		t.Fatalf("installs = %d, view = %+v", installs(), m.screenHelperView())
	}
}

// The helper is a Windows program: a Linux computer is never asked, and never gets a state.
func TestHubSkipsTheHelperOnALinuxComputer(t *testing.T) {
	h := newTestManager(t)
	src := &fakeHelperSource{file: currentHelperFile()}
	h.opts.Devices = src
	m, installs := helperNode(t, h, "l1", "linux", helperDesktop(nil), nil)

	h.refreshDesktop(context.Background(), m)
	if installs() != 0 || m.screenHelperView().State != "" || src.asked.Load() != 0 {
		t.Fatalf("installs = %d, view = %+v, release lookups = %d", installs(), m.screenHelperView(), src.asked.Load())
	}
	mux := h.routes()
	if code, _ := call(t, mux, "POST", "/api/v1/machines/l1/desktop/helper", h.cfg.Token, ""); code != 409 {
		t.Fatalf("POST for a Linux computer = %d, want 409", code)
	}
	if installs() != 0 || src.asked.Load() != 0 {
		t.Fatalf("POST installed on Linux: installs = %d, lookups = %d", installs(), src.asked.Load())
	}
}

// An offline computer cannot be installed on.
func TestHubPostRefusesAnOfflineComputer(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	m, installs := helperNode(t, h, "w9", "windows", helperDesktop(nil), nil)
	m.mu.Lock()
	m.online = false
	m.mu.Unlock()

	mux := h.routes()
	if code, _ := call(t, mux, "POST", "/api/v1/machines/w9/desktop/helper", h.cfg.Token, ""); code != 409 {
		t.Fatalf("POST for an offline computer = %d, want 409", code)
	}
	if installs() != 0 || m.screenHelperView().State != "" {
		t.Fatalf("installs = %d, view = %+v", installs(), m.screenHelperView())
	}
}

// A node from before desktop.status predates the helper too: it is not asked for one.
func TestHubSkipsTheHelperOnANodeWithoutDesktopStatus(t *testing.T) {
	h := newTestManager(t)
	src := &fakeHelperSource{file: currentHelperFile()}
	h.opts.Devices = src
	m, installs := helperNode(t, h, "w10", "windows", nil, nil)

	h.refreshDesktop(context.Background(), m)
	if installs() != 0 || m.screenHelperView().State != "" || src.asked.Load() != 0 {
		t.Fatalf("installs = %d, view = %+v, release lookups = %d", installs(), m.screenHelperView(), src.asked.Load())
	}
}

// seedHelperState writes a concluded run the way the hub does, for a test that needs a state without a node behind it.
func seedHelperState(t *testing.T, h *Manager, m *Machine, next screenHelperInstall) {
	t.Helper()
	m.mu.Lock()
	if m.screenHelper == nil {
		m.screenHelper = &screenHelperInstall{}
	}
	token, ok := m.screenHelper.startRun()
	m.mu.Unlock()
	if !ok {
		t.Fatal("a run is already in flight")
	}
	h.finishScreenHelper(m, token, next)
}

// helperRunToken is the token of the run that is in flight.
func helperRunToken(t *testing.T, m *Machine) uint64 {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.screenHelper == nil || !m.screenHelper.running {
		t.Fatal("no run is in flight")
	}
	return m.screenHelper.run
}

// helperCheckWindow reads, under m.mu, whether a run is in flight and the facts the last concluded check depended on.
func helperCheckWindow(m *Machine) (running bool, key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.screenHelper == nil {
		return false, ""
	}
	return m.screenHelper.running, m.screenHelper.CheckedKey
}

func waitHelperVersion(t *testing.T, m *Machine, want string) screenHelperView {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if v := m.screenHelperView(); v.Version == want {
			return v
		}
		if !time.Now().Before(deadline) {
			break
		}
		<-tick.C
	}
	t.Fatalf("view = %+v, want version %s", m.screenHelperView(), want)
	return screenHelperView{}
}

// A manual install while one is running is refused: 409, and no second release lookup or node install.
func TestHubPostWhileInstallingAnswersConflict(t *testing.T) {
	h := newTestManager(t)
	src := &fakeHelperSource{file: currentHelperFile()}
	arrived, hold := holdLookups(t, src)
	h.opts.Devices = src
	m, installs := helperNode(t, h, "w11", "windows", helperDesktop(nil), nil)

	h.refreshDesktop(context.Background(), m)
	<-arrived // the refresh's run holds the guard, inside its release lookup
	mux := h.routes()
	if code, _ := call(t, mux, "POST", "/api/v1/machines/w11/desktop/helper", h.cfg.Token, ""); code != 409 {
		t.Fatalf("POST while an install runs = %d, want 409", code)
	}
	hold <- struct{}{}
	waitHelperState(t, m, "installed")
	if installs() != 1 || src.asked.Load() != 1 {
		t.Fatalf("installs = %d, release lookups = %d, want 1 and 1", installs(), src.asked.Load())
	}
}

// A refresh that reports an external helper while an install is running must not overwrite the running install.
func TestHubExternalReportDoesNotOverwriteARunningInstall(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	rig := newHelperRig(t, h, "w12", "windows", helperDesktop(nil), nil)
	arrived, hold := rig.holdInstalls()

	h.refreshDesktop(context.Background(), rig.machine)
	<-arrived // the node has the install in hand: the state is "installing" and the run holds the guard
	waitHelperState(t, rig.machine, "installing")

	rig.report(helperDesktop(&proto.ScreenVideoHelper{Version: "9.9.9", SHA256: "zzz", Managed: "external"}))
	h.refreshDesktop(context.Background(), rig.machine)
	if v := rig.machine.screenHelperView(); v.State != "installing" {
		t.Fatalf("view = %+v, want the running install kept", v)
	}
	hold <- struct{}{}
	if v := waitHelperState(t, rig.machine, "installed"); v.Version != "0.1.0" {
		t.Fatalf("view = %+v, want the installed helper", v)
	}
	if rig.installCount() != 1 {
		t.Fatalf("installs = %d, want 1", rig.installCount())
	}
}

// Inside the check window a current helper is checked once: four refreshes, one release lookup, no install. A changed
// identity is checked at once, and the manual action installs even though the helper is current.
func TestHubChecksACurrentHelperOncePerWindow(t *testing.T) {
	h := newTestManager(t)
	src := &fakeHelperSource{file: currentHelperFile()}
	arrived, hold := holdLookups(t, src)
	h.opts.Devices = src
	answer := helperDesktop(&proto.ScreenVideoHelper{Version: "0.1.0", SHA256: "abc", Managed: "hub"})
	rig := newHelperRig(t, h, "w13", "windows", answer, nil)
	m := rig.machine

	// The first refresh looks the release up and concludes the helper is current.
	h.refreshDesktop(context.Background(), m)
	<-arrived
	hold <- struct{}{}
	waitHelperState(t, m, "installed")
	_, checked := helperCheckWindow(m)
	if checked == "" {
		t.Fatal("the first check recorded no facts: there is no window to stay inside")
	}

	// Three more inside the window: no run starts, the facts stay as they were, no lookup, no install. The lookups are
	// held, so a run a broken throttle started would still be in flight here.
	for i := 0; i < 3; i++ {
		h.refreshDesktop(context.Background(), m)
	}
	if running, key := helperCheckWindow(m); running || key != checked {
		t.Fatalf("inside the window: a run is in flight = %v, checked key = %q, want no run and %q", running, key, checked)
	}
	if src.asked.Load() != 1 || rig.installCount() != 0 {
		t.Fatalf("lookups = %d, installs = %d, want 1 and 0", src.asked.Load(), rig.installCount())
	}

	// The node reports another build: the facts changed, so the check runs at once.
	rig.report(helperDesktop(&proto.ScreenVideoHelper{Version: "0.1.1", SHA256: "abc", Managed: "hub"}))
	h.refreshDesktop(context.Background(), m)
	<-arrived
	hold <- struct{}{}
	waitHelperVersion(t, m, "0.1.1")
	if src.asked.Load() != 2 || rig.installCount() != 0 {
		t.Fatalf("after the new identity: lookups = %d, installs = %d, want 2 and 0", src.asked.Load(), rig.installCount())
	}

	// The manual action installs even though the helper is current.
	mux := h.routes()
	if code, _ := call(t, mux, "POST", "/api/v1/machines/w13/desktop/helper", h.cfg.Token, ""); code != 200 {
		t.Fatalf("POST = %d, want 200", code)
	}
	<-arrived
	hold <- struct{}{}
	waitHelperState(t, m, "installed")
	if src.asked.Load() != 3 || rig.installCount() != 1 {
		t.Fatalf("after POST: lookups = %d, installs = %d, want 3 and 1", src.asked.Load(), rig.installCount())
	}
}

// A version belongs to a helper that is there: when a later run reports an externally managed helper (the node
// answers externally_managed, which passes no version), the view must not keep the version of the build the hub
// installed before.
func TestHubDropsTheInstalledVersionWhenTheNodeReportsExternal(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	rig := newHelperRig(t, h, "w18", "windows", helperDesktop(nil), nil)

	h.refreshDesktop(context.Background(), rig.machine)
	if v := waitHelperState(t, rig.machine, "installed"); v.Version != "0.1.0" {
		t.Fatalf("view = %+v, want the hub-installed version", v)
	}

	// The manual action asks again, and the node says the helper is managed elsewhere.
	rig.installFailure(&rpc.Error{Code: "externally_managed", Message: "PERSONA_SCREEN_HELPER names the helper"})
	mux := h.routes()
	if code, _ := call(t, mux, "POST", "/api/v1/machines/w18/desktop/helper", h.cfg.Token, ""); code != 200 {
		t.Fatalf("POST = %d, want 200", code)
	}
	if v := waitHelperState(t, rig.machine, "external"); v.Version != "" {
		t.Fatalf("view = %+v, want no version for a helper the hub does not own", v)
	}
}

// A check that installs nothing never shows "installing": that state means an install is on its way to the node.
func TestHubNoOpCheckNeverShowsInstalling(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  *fakeHelperSource
		want string
	}{
		{"current helper", &fakeHelperSource{file: currentHelperFile()}, "installed"},
		{"no build for this computer", &fakeHelperSource{err: devices.ErrNoHelper}, "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arrived, hold := holdLookups(t, tc.src)
			h := newTestManager(t)
			h.opts.Devices = tc.src
			answer := helperDesktop(&proto.ScreenVideoHelper{Version: "0.1.0", SHA256: "abc", Managed: "hub"})
			m, installs := helperNode(t, h, "w14", "windows", answer, nil)

			h.refreshDesktop(context.Background(), m)
			<-arrived // the check is in flight
			if v := m.screenHelperView(); v.State == "installing" {
				t.Fatalf("view = %+v: a check that installs nothing must not show installing", v)
			}
			hold <- struct{}{}
			waitHelperState(t, m, tc.want)
			if installs() != 0 {
				t.Fatalf("installs = %d, want 0", installs())
			}
		})
	}
}

// video_unavailable: the node's screen-share module is off, or it has no helper support. That is "unavailable", not a
// failure to retry three times.
func TestHubRecordsVideoUnavailableAsUnavailable(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	m, installs := helperNode(t, h, "w15", "windows", helperDesktop(nil),
		&rpc.Error{Code: "video_unavailable", Message: "screen sharing is off"})

	for i := 0; i < 3; i++ {
		h.refreshDesktop(context.Background(), m)
		waitHelperState(t, m, "unavailable")
	}
	if v := m.screenHelperView(); v.Error == "" {
		t.Fatalf("view = %+v, want the reason", v)
	}
	if got := installs(); got != 1 {
		t.Fatalf("installs = %d, want 1 (unavailable is not retried)", got)
	}
}

// The version belongs to a helper that is there: it is shown for "installed" and "external" only, and a reconnect
// clears it with the retry state.
func TestHubHidesTheVersionUnlessInstalled(t *testing.T) {
	h := newTestManager(t)
	m, _ := helperNode(t, h, "w16", "windows", helperDesktop(nil), nil)
	for _, state := range []string{"installed", "external"} {
		m.mu.Lock()
		m.screenHelper = &screenHelperInstall{State: state, Version: "0.1.0"}
		m.mu.Unlock()
		if v := m.screenHelperView(); v.Version != "0.1.0" {
			t.Fatalf("state %q: view = %+v, want the version", state, v)
		}
	}
	for _, state := range []string{"failed", "unavailable", ""} {
		m.mu.Lock()
		m.screenHelper = &screenHelperInstall{State: state, Err: "boom", Version: "0.1.0"}
		m.mu.Unlock()
		if v := m.screenHelperView(); v.Version != "" {
			t.Fatalf("state %q: view = %+v, want no version", state, v)
		}
	}
	m.mu.Lock()
	m.screenHelper = &screenHelperInstall{State: "failed", Err: "boom", Version: "0.1.0"}
	m.mu.Unlock()
	m.screenHelperReconnected()
	m.mu.Lock()
	version := m.screenHelper.Version
	m.mu.Unlock()
	if version != "" {
		t.Fatalf("after the reconnect: version = %q, want it cleared", version)
	}
	if v := m.screenHelperView(); v != (screenHelperView{}) {
		t.Fatalf("after the reconnect: view = %+v, want it cleared", v)
	}
}

// The node reports the build it installed. One that is not the release's is a failure, not an install: the backoff
// applies, and the next desktop.status re-check (the identity it reports differs, so the key differs) can install
// again.
func TestHubFailsAnInstallThatReportsAnotherBuild(t *testing.T) {
	for _, sha := range []string{"a-different-build", ""} {
		h := newTestManager(t)
		h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
		rig := newHelperRig(t, h, "w19", "windows", helperDesktop(nil), nil)
		rig.installHash(sha)

		h.refreshDesktop(context.Background(), rig.machine)
		v := waitHelperState(t, rig.machine, "failed")
		if !strings.Contains(v.Error, "different build") {
			t.Fatalf("sha256 %q: view = %+v, want the error to name the different build", sha, v)
		}
		if got := rig.installCount(); got != 1 {
			t.Fatalf("sha256 %q: installs = %d, want 1", sha, got)
		}
	}
}

// The node reports the release's own build, in lower case as it normalises it and in upper case: that is an install.
func TestHubRecordsTheInstallThatReportsTheReleaseBuild(t *testing.T) {
	file := currentHelperFile()
	for _, sha := range []string{file.BinarySHA256, strings.ToUpper(file.BinarySHA256)} {
		h := newTestManager(t)
		h.opts.Devices = &fakeHelperSource{file: file}
		rig := newHelperRig(t, h, "w20", "windows", helperDesktop(nil), nil)
		rig.installHash(sha)

		h.refreshDesktop(context.Background(), rig.machine)
		if v := waitHelperState(t, rig.machine, "installed"); v.Version != "0.1.0" {
			t.Fatalf("sha256 %q: view = %+v, want version 0.1.0", sha, v)
		}
		if got := rig.installCount(); got != 1 {
			t.Fatalf("sha256 %q: installs = %d, want 1", sha, got)
		}
	}
}
