package extmgr

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The hub installs the Windows live-screen video helper on a node that has none or an older one. It reads the
// release's build for the node's platform with the same HelperDownload the iPhone bridge uses, hands the node the
// addresses and hashes (screen.helper_install), and the node downloads, verifies and installs it. Only Windows runs
// this helper: a Linux computer's desktop is reported the same way, but it is never asked for one.
//
// One run at a time per computer (the guard in screenHelperInstall), and the release is looked up again only when the
// facts the last check depended on changed or screenHelperCheck passed.

const screenHelperProgram = "persona-screen"

// screenHelperRetry and screenHelperGiveUp bound the retries: after a failure the hub waits, and after three
// consecutive failures it stops until the user retries or the node reconnects.
const (
	screenHelperRetry  = 10 * time.Minute
	screenHelperGiveUp = 3
)

// screenHelperCheck is how long a check that found the helper current or externally managed holds: while the facts it
// depended on (screenHelperKey) are unchanged, the release is not looked up again inside it.
const screenHelperCheck = 10 * time.Minute

// screenHelperInstall is one machine's install state, guarded by Machine.mu.
type screenHelperInstall struct {
	State    string // "", "installing", "installed", "failed", "unavailable", "external"
	Err      string
	Version  string
	Attempts int
	NextTry  time.Time
	// running: a run (the release lookup and the install it may lead to) holds the guard; run is its token. Both
	// entry points take the guard before they start anything, and finishScreenHelper writes only for the matching
	// token, so one install runs at a time and a late result cannot overwrite a newer run. running is not the
	// exposed State: a lookup that installs nothing never shows "installing".
	running bool
	run     uint64
	// CheckedKey and CheckedAt: the facts the last check that concluded "installed" or "external" depended on,
	// and when it concluded. The same facts are not checked again inside screenHelperCheck.
	CheckedKey string
	CheckedAt  time.Time
}

// screenHelperView is what the machine's helper endpoint returns.
type screenHelperView struct {
	State   string `json:"state"`
	Version string `json:"version,omitempty"`
	Error   string `json:"error,omitempty"`
}

func (m *Machine) screenHelperView() screenHelperView {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.screenHelper == nil {
		return screenHelperView{}
	}
	st := m.screenHelper
	v := screenHelperView{State: st.State, Error: st.Err}
	if st.State == "installed" || st.State == "external" {
		v.Version = st.Version // only a helper that is there has a version
	}
	return v
}

// screenHelperHost reports whether m is a Windows computer: the only system the hub installs the helper on.
func (m *Machine) screenHelperHost() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.info.OS == "windows"
}

// screenHelperKey is what a release check depended on: the hub's version, the computer's platform and the helper
// identity the node reported ("none" when it reported no helper). A change in any of them ends the check window.
func screenHelperKey(hubVersion, goos, arch string, reported *proto.ScreenVideoHelper) string {
	id := "none"
	if reported != nil {
		id = reported.Managed + "/" + reported.Version + "/" + reported.SHA256
	}
	return hubVersion + "|" + goos + "|" + arch + "|" + id
}

// startRun takes the single-flight guard for a new run and returns its token; false while a run holds it, in which
// case nothing may be started. The caller holds m.mu.
func (st *screenHelperInstall) startRun() (uint64, bool) {
	if st.running {
		return 0, false
	}
	st.running, st.run = true, st.run+1
	return st.run, true
}

// beginScreenHelperInstall exposes "installing" for the run that is about to send screen.helper_install to the node,
// and ends its check window. False when that run is no longer the current one: it must not send anything.
func (m *Machine) beginScreenHelperInstall(token uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.screenHelper
	if st == nil || !st.running || st.run != token {
		return false
	}
	st.State, st.Err = "installing", ""
	st.CheckedKey, st.CheckedAt = "", time.Time{}
	return true
}

// finishScreenHelper writes the result of the run with this token and releases the guard. A result from a run that is
// no longer the current one is dropped, so a late finisher cannot overwrite a newer run.
func (h *Manager) finishScreenHelper(m *Machine, token uint64, next screenHelperInstall) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := m.screenHelper
	if cur == nil || !cur.running || cur.run != token {
		return
	}
	cur.running = false
	switch next.State {
	case "failed":
		cur.Attempts++
		cur.NextTry = time.Now().Add(screenHelperRetry)
		cur.CheckedKey, cur.CheckedAt = "", time.Time{}
	case "unavailable":
		// Nothing to give up on, but the release must not be looked up on every refresh.
		cur.NextTry = time.Now().Add(screenHelperRetry)
		cur.CheckedKey, cur.CheckedAt = "", time.Time{}
	case "installed", "external":
		cur.Attempts, cur.NextTry = 0, time.Time{}
		if next.CheckedKey != "" {
			cur.CheckedKey, cur.CheckedAt = next.CheckedKey, time.Now()
		} else {
			cur.CheckedKey, cur.CheckedAt = "", time.Time{}
		}
	}
	cur.State, cur.Err = next.State, next.Err
	cur.Version = next.Version // the view shows it for "installed" and "external" only, and only when this run has one
}

// maybeInstallScreenHelper decides, after a desktop.status answer, whether m needs the release's helper. It returns at
// once for anything but a Windows computer, while a run holds the guard, while the facts of the last "installed" or
// "external" check are unchanged inside screenHelperCheck, inside the retry window, or after the retries were given
// up. The install runs on a context of its own: the status call's ends here, long before a download does.
func (h *Manager) maybeInstallScreenHelper(_ context.Context, m *Machine) {
	d := h.desktopOf(m)
	if d == nil || !m.isOnline() || !m.screenHelperHost() {
		return
	}
	var reported *proto.ScreenVideoHelper
	if d.ScreenVideo != nil {
		reported = d.ScreenVideo.Helper
	}
	external := reported != nil && reported.Managed == "external"
	m.mu.Lock()
	st := m.screenHelper
	if st != nil && st.running {
		m.mu.Unlock() // a run is in flight: nothing starts beside it, and no report overwrites its state
		return
	}
	key := screenHelperKey(h.version, m.info.OS, m.info.Arch, reported)
	now := time.Now()
	if st != nil {
		if st.CheckedKey != "" && st.CheckedKey != key {
			st.CheckedKey, st.CheckedAt = "", time.Time{} // the facts changed: check again now
		}
		if (st.State == "installed" || st.State == "external") && st.CheckedKey == key &&
			now.Before(st.CheckedAt.Add(screenHelperCheck)) {
			m.mu.Unlock() // the same facts were checked inside the window
			return
		}
	}
	gaveUp := st != nil && st.State == "failed" && st.Attempts >= screenHelperGiveUp
	waiting := st != nil && now.Before(st.NextTry)
	if !external && (gaveUp || waiting) {
		m.mu.Unlock()
		return
	}
	if m.screenHelper == nil {
		m.screenHelper = &screenHelperInstall{}
	}
	token, ok := m.screenHelper.startRun()
	m.mu.Unlock()
	if !ok {
		return
	}
	if external {
		// A helper the hub must not replace: recorded as reported, and looked at again only when the facts change.
		h.finishScreenHelper(m, token, screenHelperInstall{State: "external", Version: reported.Version, CheckedKey: key})
		return
	}
	go h.installScreenHelper(m, token, reported, key, false)
}

// installScreenHelper resolves the release's helper for m and asks its node to install it. Every way out leaves the
// state something other than "installing" (unless a newer run took the guard: then this run writes nothing).
func (h *Manager) installScreenHelper(m *Machine, token uint64, reported *proto.ScreenVideoHelper, key string, force bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	src, ok := h.opts.Devices.(helperSource)
	if !ok {
		h.finishScreenHelper(m, token, screenHelperInstall{State: "unavailable", Err: "this hub has no release source for helpers"})
		return
	}
	m.mu.Lock()
	goos, arch := m.info.OS, m.info.Arch
	m.mu.Unlock()
	urls, f, err := src.HelperDownload(ctx, goos, arch, screenHelperProgram)
	if errors.Is(err, devices.ErrNoHelper) || errors.Is(err, devices.ErrNoHelperSource) {
		h.finishScreenHelper(m, token, screenHelperInstall{State: "unavailable", Err: "the release has no persona-screen for this computer"})
		return
	}
	if err != nil {
		h.finishScreenHelper(m, token, screenHelperInstall{State: "failed", Err: err.Error()})
		return
	}
	if !force && reported != nil && reported.Managed == "hub" && reported.SHA256 == f.BinarySHA256 {
		h.finishScreenHelper(m, token, screenHelperInstall{State: "installed", Version: reported.Version, CheckedKey: key})
		return
	}
	if !m.beginScreenHelperInstall(token) {
		return // a newer run took the guard
	}
	var out struct {
		Version string `json:"version"`
		SHA256  string `json:"sha256"`
	}
	err = m.call(ctx, "screen.helper_install", map[string]any{
		"urls": urls, "size": f.Size, "sha256": f.SHA256, "binary_sha256": f.BinarySHA256,
	}, &out)
	if err != nil {
		var re *rpc.Error
		switch {
		case errors.As(err, &re) && re.Code == "externally_managed":
			h.finishScreenHelper(m, token, screenHelperInstall{State: "external", Err: err.Error(), CheckedKey: key})
		case errors.As(err, &re) && re.Code == "video_unavailable":
			// The node's screen-share module is off, or it has no helper support: nothing is given up on. It is
			// re-checked at the 10-minute cadence and does not count as an attempt.
			h.finishScreenHelper(m, token, screenHelperInstall{State: "unavailable", Err: err.Error()})
		case screenHelperUnknownMethod(err):
			h.finishScreenHelper(m, token, screenHelperInstall{
				State: "unavailable",
				Err:   "this computer's node is too old to install " + screenHelperProgram + ": " + err.Error(),
			})
		default:
			h.finishScreenHelper(m, token, screenHelperInstall{State: "failed", Err: err.Error()})
		}
		return
	}
	if !strings.EqualFold(out.SHA256, f.BinarySHA256) {
		// The node installed another build: a failure, so the backoff applies and the next desktop.status re-check
		// (the identity it reports differs, so the key differs) can install again.
		h.finishScreenHelper(m, token, screenHelperInstall{
			State: "failed",
			Err: "the node installed a different build of " + screenHelperProgram + ": sha256 " + out.SHA256 +
				", the release has " + f.BinarySHA256,
		})
		return
	}
	h.finishScreenHelper(m, token, screenHelperInstall{State: "installed", Version: out.Version, CheckedKey: key})
}

// screenHelperUnknownMethod reports an error that says the node has no such method: a node from before
// screen.helper_install, which the hub must not retry as a failure. The code is the node's own word where it sends
// one; an older node only says it in the message, as it does for desktop.status.
func screenHelperUnknownMethod(err error) bool {
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == "unknown_method" {
		return true
	}
	return strings.Contains(err.Error(), "unknown method")
}

// getDesktopHelper: GET /api/v1/machines/{mid}/desktop/helper, the Persona Screen install state for this machine.
// 404 while the module is off or it is not a Linux or Windows computer, as the desktop itself is.
func (h *Manager) getDesktopHelper(w http.ResponseWriter, _ *http.Request, m *Machine) {
	if h.desktopOf(m) == nil {
		writeErr(w, http.StatusNotFound, i18n.Err("hub-desktop.err_off"))
		return
	}
	writeJSON(w, m.screenHelperView())
}

// postDesktopHelper: POST /api/v1/machines/{mid}/desktop/helper, install or reinstall the release's helper now
// (clears the backoff, the give-up and the check window). 409 for a computer that cannot take one: the module is off
// or it is not Windows, it is offline, or an install is already running.
func (h *Manager) postDesktopHelper(w http.ResponseWriter, _ *http.Request, m *Machine) {
	d := h.desktopOf(m)
	if d == nil || !m.screenHelperHost() {
		writeErr(w, http.StatusConflict, i18n.Err("hub-desktop.err_off"))
		return
	}
	if !m.isOnline() {
		writeErr(w, http.StatusConflict, i18n.Err("hub-computer.err_offline"))
		return
	}
	var reported *proto.ScreenVideoHelper
	if d.ScreenVideo != nil {
		reported = d.ScreenVideo.Helper
	}
	m.mu.Lock()
	if m.screenHelper == nil {
		m.screenHelper = &screenHelperInstall{}
	}
	st := m.screenHelper
	token, ok := st.startRun()
	if !ok {
		m.mu.Unlock()
		writeErr(w, http.StatusConflict, i18n.Err("hub-computer.rpc_busy_install"))
		return
	}
	key := screenHelperKey(h.version, m.info.OS, m.info.Arch, reported)
	st.Attempts, st.NextTry = 0, time.Time{}
	st.CheckedKey, st.CheckedAt = "", time.Time{}
	st.State, st.Err = "installing", ""
	m.mu.Unlock()
	go h.installScreenHelper(m, token, reported, key, true)
	writeJSON(w, m.screenHelperView())
}
