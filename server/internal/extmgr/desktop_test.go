package extmgr

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// desktopNode is a computer whose node answers desktop.status with *answer (an unknown method while it is nil, as an
// older node), counting the questions.
func desktopNode(t *testing.T, h *Manager, id, goos string, answer *proto.Desktop) (*Machine, func() int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubSide, nodeSide := rpc.New("h", h2nW), rpc.New("n", n2hW)
	var mu sync.Mutex
	asked := 0
	nodeSide.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		if method == "desktop.status" && answer != nil {
			asked++
			return *answer, nil
		}
		return nil, &rpc.Error{Message: "unknown method " + method}
	}
	go func() { _ = hubSide.Serve(ctx, n2hR) }()
	go func() { _ = nodeSide.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = h2nW.Close(); _ = n2hW.Close() })
	m := newMachine(h, MachineConfig{ID: id, Name: id})
	m.peer, m.online, m.info = hubSide, true, proto.NodeInfo{OS: goos}
	h.fleetMu.Lock()
	h.machines, h.byID[id] = append(h.machines, m), m
	h.fleetMu.Unlock()
	return m, func() int {
		mu.Lock()
		defer mu.Unlock()
		return asked
	}
}

// shownDesktop is machine m's desktop as the hub shows it (the report) and whether its screen port is open.
func shownDesktop(t *testing.T, h *Manager, m *Machine) (*proto.Desktop, bool) {
	t.Helper()
	x, ok := h.report().Machines[m.cfg.ID]
	if !ok || x.Desktop == nil {
		return nil, ok && x.ScreenPort
	}
	d := *x.Desktop
	d.SecurityTypes = append([]int(nil), x.Desktop.SecurityTypes...)
	return &d, x.ScreenPort
}

// A Linux computer whose loopback VNC greets is projected with its handshake and opens the screen port, with no
// plugin on; a Mac, a server that does not answer, an offline computer and the module switched off do not (#18142).
func TestLinuxDesktopVNCProjection(t *testing.T) {
	ctx := context.Background()
	tiger := proto.Desktop{VNC: true, Port: 5901, Version: "RFB 003.008", SecurityTypes: []int{19, 2}, Checked: time.Now()}

	t.Run("answering", func(t *testing.T) {
		h := newTestManager(t)
		box, asked := desktopNode(t, h, "box", "linux", &tiger)
		if d, port := shownDesktop(t, h, box); d == nil || d.VNC || port {
			t.Fatalf("before the node is asked: a Desktop without VNC, the port shut: %+v %v", d, port)
		}
		d := h.refreshDesktop(ctx, box)
		if d == nil || !d.VNC || d.Port != 5901 || d.Version != "RFB 003.008" || len(d.SecurityTypes) != 2 || asked() != 1 {
			t.Fatalf("the node's handshake: %+v (asked %d)", d, asked())
		}
		got, port := shownDesktop(t, h, box)
		if got == nil || !got.VNC || got.Port != 5901 || !port {
			t.Fatalf("the report carries it and opens the screen port: %+v %v", got, port)
		}
		if shownComputer(t, h, box) != nil || shownBrowser(t, h, box) != nil {
			t.Fatal("nothing Mac-specific comes with it")
		}
		if h.portAllowed(box, screenPort) {
			t.Fatal("the Mac-only extras behind portAllowed (clipboard, Phone Screen) stay shut")
		}

		box.mu.Lock()
		box.online = false
		box.mu.Unlock()
		if d, port := shownDesktop(t, h, box); d == nil || d.VNC || port {
			t.Fatalf("offline: no VNC, the port shut: %+v %v", d, port)
		}
		if h.refreshDesktop(ctx, box); asked() != 1 {
			t.Fatal("an offline node is not asked")
		}
	})

	t.Run("no server", func(t *testing.T) {
		h := newTestManager(t)
		box, _ := desktopNode(t, h, "box", "linux", &proto.Desktop{Checked: time.Now()})
		if d := h.refreshDesktop(ctx, box); d == nil || d.VNC {
			t.Fatalf("nothing greets: %+v", d)
		}
		if _, port := shownDesktop(t, h, box); port {
			t.Fatal("no server: the port stays shut")
		}
	})

	t.Run("older node", func(t *testing.T) {
		h := newTestManager(t)
		box, _ := desktopNode(t, h, "box", "linux", nil)
		if d := h.refreshDesktop(ctx, box); d == nil || d.VNC {
			t.Fatalf("no desktop.status: no VNC: %+v", d)
		}
	})

	t.Run("mac", func(t *testing.T) {
		h := newTestManager(t)
		mac, asked := desktopNode(t, h, "mac", "darwin", &tiger)
		if d := h.refreshDesktop(ctx, mac); d != nil || asked() != 0 {
			t.Fatalf("a Mac's live screen stays the plugins': %+v (asked %d)", d, asked())
		}
		if _, port := shownDesktop(t, h, mac); port {
			t.Fatal("a Mac's screen port is unchanged: shut without cua or ego")
		}
	})

	t.Run("module off", func(t *testing.T) {
		h := newTestManager(t)
		h.SyncModules(moduleswitch.Off(screenShareModule))
		box, asked := desktopNode(t, h, "box", "linux", &tiger)
		if d := h.refreshDesktop(ctx, box); d != nil || asked() != 0 {
			t.Fatalf("the module off: nothing reported, the node not asked: %+v (asked %d)", d, asked())
		}
		if d, port := shownDesktop(t, h, box); d != nil || port {
			t.Fatalf("the module off: %+v %v", d, port)
		}
		mux := h.routes()
		if code, _ := call(t, mux, "GET", "/api/v1/machines/box/desktop", h.cfg.Token, ""); code != 404 {
			t.Fatalf("the module off: %d", code)
		}
	})
}

// GET …/desktop asks the node again, so a VNC server started since the computer connected shows up when the page opens.
func TestDesktopRouteAsksTheNode(t *testing.T) {
	h := newTestManager(t)
	answer := proto.Desktop{VNC: true, Port: 15900, Version: "RFB 003.008", SecurityTypes: []int{2}, Checked: time.Now()}
	_, asked := desktopNode(t, h, "box", "linux", &answer)
	mux := h.routes()
	code, out := call(t, mux, "GET", "/api/v1/machines/box/desktop", h.cfg.Token, "")
	if code != 200 || out["vnc"] != true || out["port"] != float64(15900) || out["version"] != "RFB 003.008" || asked() != 1 {
		t.Fatalf("%d %v (asked %d)", code, out, asked())
	}
	if code, _ := call(t, mux, "GET", "/api/v1/machines/nope/desktop", h.cfg.Token, ""); code != 404 {
		t.Fatalf("an unknown machine: %d", code)
	}
}

// keepDesktop keeps the newest answer, as keepComputer does.
func TestKeepDesktopKeepsTheNewest(t *testing.T) {
	h := newTestManager(t)
	m := newMachine(h, MachineConfig{ID: "box", Name: "box"})
	early, late := time.Now(), time.Now().Add(time.Second)
	if !h.keepDesktop(m, proto.Desktop{VNC: true}, late) || h.keepDesktop(m, proto.Desktop{}, early) {
		t.Fatal("the late answer to the early question is dropped")
	}
	if !m.desktop.VNC {
		t.Fatalf("%+v", m.desktop)
	}
	if h.keepDesktop(m, proto.Desktop{VNC: true}, late.Add(time.Second)) {
		t.Fatal("the same again is no change")
	}
}

// A Windows computer is reported the same way: its node probes its own loopback, and a VNC server that greets there
// (TightVNC, TigerVNC or UltraVNC on 5900, offering VNC Authentication) opens the screen port with no plugin on. A Mac
// keeps its live screen on the plugins (the "mac" case above).
func TestWindowsDesktopVNCProjection(t *testing.T) {
	ctx := context.Background()
	h := newTestManager(t)
	tight := proto.Desktop{
		VNC: true, Port: 5900, Version: "RFB 003.008", SecurityTypes: []int{2},
		ScreenVideo: &proto.ScreenVideo{Version: 1, Codecs: []string{"h264"}, Permission: "granted"},
		Checked:     time.Now(),
	}
	box, asked := desktopNode(t, h, "win", "windows", &tight)
	if d, port := shownDesktop(t, h, box); d == nil || d.VNC || port {
		t.Fatalf("before the node is asked: a Desktop without VNC, the port shut: %+v %v", d, port)
	}
	d := h.refreshDesktop(ctx, box)
	if d == nil || !d.VNC || d.Port != 5900 || d.Version != "RFB 003.008" || len(d.SecurityTypes) != 1 || d.SecurityTypes[0] != 2 || asked() != 1 {
		t.Fatalf("the node's handshake: %+v (asked %d)", d, asked())
	}
	got, port := shownDesktop(t, h, box)
	if got == nil || !got.VNC || got.Port != 5900 || !port {
		t.Fatalf("the report carries it and opens the screen port: %+v %v", got, port)
	}
	if got.ScreenVideo == nil || got.ScreenVideo.Version != 1 || got.ScreenVideo.Permission != "granted" {
		t.Fatalf("the report carries the hardware video channel the node advertises: %+v", got.ScreenVideo)
	}
	if shownComputer(t, h, box) != nil || shownBrowser(t, h, box) != nil {
		t.Fatal("nothing Mac-specific comes with it")
	}
	if h.portAllowed(box, screenPort) {
		t.Fatal("the Mac-only extras behind portAllowed (clipboard, Phone Screen) stay shut")
	}
}
