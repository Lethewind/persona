package extmgr

// A Linux or Windows computer's own desktop over VNC (docs/extensions/computer-use.md "Linux and Windows desktops").
// Unlike a Mac's live screen it needs no plugin (cua or ego): while the screen-share module is on, the manager asks
// each online Linux or Windows node whether an RFB server answers on its loopback 5900 (desktop.status: the handshake
// only, never a sign-in) and reports it as proto.Machine.Desktop. One that answers opens the hub's port relay for
// 5900 (ScreenPort), the same authorized path a Mac's Screen Sharing takes; the VNC server's own sign-in stays in
// front of the picture.

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// screenShareModule is the module the live screen belongs to (internal/modules/screen-share), by id: the core asks
// the run-time switch about it and never imports it.
const screenShareModule = "screen-share"

// desktopReported: the systems whose desktop is reported this way, Linux and Windows. A Mac's live screen is the
// plugins' (computer.go, browser.go) and stays as it is.
func desktopReported(goos string) bool { return goos == "linux" || goos == "windows" }

// desktopShown: m's desktop is reported, the screen-share module on and m a Linux or Windows computer.
func (h *Manager) desktopShown(m *Machine) bool {
	m.mu.Lock()
	goos := m.info.OS
	m.mu.Unlock()
	return desktopReported(goos) && h.modules().On(screenShareModule)
}

// desktopOf is m's proto.Machine.Desktop: nil unless it is shown (desktopShown); else what its node said last, or a
// Desktop without VNC before it was asked or while it is offline (an offline computer's desktop cannot be opened, so
// its last answer is not passed on).
func (h *Manager) desktopOf(m *Machine) *proto.Desktop {
	if !h.desktopShown(m) {
		return nil
	}
	m.mu.Lock()
	last, online := m.desktop, m.online
	m.mu.Unlock()
	d := proto.Desktop{}
	if last != nil && online {
		d = *last
		d.SecurityTypes = append([]int(nil), last.SecurityTypes...)
	}
	return &d
}

// opensScreen: d lets the app open the computer's screen over the port relay (MachineExtras.ScreenPort).
func opensScreen(d *proto.Desktop) bool { return d != nil && d.VNC }

// refreshDesktop asks m's node about its desktop now, while it is shown and m is online; the machine list goes out
// again when that changed. An older node without desktop.status has no VNC to report.
func (h *Manager) refreshDesktop(ctx context.Context, m *Machine) *proto.Desktop {
	if d := h.desktopOf(m); d == nil || !m.isOnline() {
		return d
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second) // up to ten loopback ports, 2 s each
	defer cancel()
	asked := time.Now()
	var d proto.Desktop
	oldNode := false
	if err := m.call(ctx, "desktop.status", map[string]any{}, &d); err != nil {
		if !strings.Contains(err.Error(), "unknown method") {
			return h.desktopOf(m)
		}
		oldNode = true // a node from before desktop.status has no helper to install either
		d = proto.Desktop{}
	}
	if h.keepDesktop(m, d, asked) {
		h.broadcastMachines()
	}
	if !oldNode {
		h.maybeInstallScreenHelper(ctx, m)
	}
	return h.desktopOf(m)
}

// keepDesktop stores what m's node answered unless what is kept is newer (by the node's checked; else when asked),
// as keepComputer does; true when what is kept changed.
func (h *Manager) keepDesktop(m *Machine, d proto.Desktop, asked time.Time) bool {
	when := d.Checked
	if when.IsZero() {
		when = asked
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if when.Before(m.desktopAt) {
		return false
	}
	old := m.desktop
	m.desktop, m.desktopAt = &d, when
	return old == nil || !sameDesktop(*old, d)
}

// sameDesktop: the same apart from when it was checked.
func sameDesktop(a, b proto.Desktop) bool {
	a.Checked, b.Checked = time.Time{}, time.Time{}
	return reflect.DeepEqual(a, b)
}

// getDesktop: GET /api/v1/machines/{mid}/desktop, the computer's VNC now (the machine page asks when it opens,
// so a server started since the computer connected shows up). 404 while the module is off or it is not Linux or Windows.
func (h *Manager) getDesktop(w http.ResponseWriter, r *http.Request, m *Machine) {
	d := h.refreshDesktop(r.Context(), m)
	if d == nil {
		writeErr(w, http.StatusNotFound, i18n.Err("hub-desktop.err_off"))
		return
	}
	writeJSON(w, d)
}
