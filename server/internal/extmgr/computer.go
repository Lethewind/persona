package extmgr

// Operating the user's Macs for the assistant through Cua Driver: the built-in plugin cua, off until the user turns
// it on, then machine by machine (docs/extensions/computer-use.md). While it is off no node is asked about cua-driver, the
// assistant has no computer_* tools and the machines carry no Computer.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/devicecontrol"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lcuconfirm"
	"github.com/nwverse/persona/server/internal/mcpwait"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/protectedapps"
	"github.com/nwverse/persona/server/internal/proto"
)

const cuaExtensionID = "cua"

// cuaConfigSchema is the settings form's canonical (English) schema, preserving the field order of the previous
// Chinese form; cuaTranslations supplies the zh-Hans/ja field titles, descriptions, confirmations and choice labels
// through the extension L10n mechanism (the zh-Hans text is the original wording).
func cuaConfigSchema() json.RawMessage {
	ct := func(key string) string { return i18n.T(i18n.En, "hub-computer.cfg_"+key) }
	q := jsonString
	return json.RawMessage(`{"type":"object","properties":{` +
		`"machines":{"type":"array","title":` + q(ct("machines_title")) + `,"description":` + q(ct("machines_description")) + `,"items":{"type":"string","format":"machine","x-os":["darwin"]},"uniqueItems":true},` +
		`"backend":{"type":"string","title":` + q(ct("backend_title")) + `,"description":` + q(ct("backend_description")) + `,"oneOf":[{"const":"cua","title":` + q(ct("backend_choice_cua")) + `},{"const":"lcu","title":` + q(ct("backend_choice_lcu")) + `},{"const":"auto","title":` + q(ct("backend_choice_auto")) + `}],"default":"cua"},` +
		`"confirm":{"type":"boolean","title":` + q(ct("confirm_title")) + `,"description":` + q(ct("confirm_description")) + `,"default":false},` +
		`"app_approval":{"type":"boolean","title":` + q(ct("app_approval_title")) + `,"description":` + q(ct("app_approval_description")) + `,"default":true},` +
		`"no_auto_lock":{"type":"array","title":` + q(ct("no_auto_lock_title")) + `,"description":` + q(ct("no_auto_lock_description")) + `,"items":{"type":"string","format":"machine","x-os":["darwin"]},"uniqueItems":true,"x-confirm":` + q(ct("no_auto_lock_confirm")) + `},` +
		`"screen_x264":{"type":"array","title":` + q(ct("screen_x264_title")) + `,"description":` + q(ct("screen_x264_description")) + `,"items":{"type":"string","format":"machine","x-os":["darwin"]},"uniqueItems":true,"x-confirm":` + q(ct("screen_x264_confirm")) + `},` +
		`"keep_awake":{"type":"boolean","title":` + q(ct("keep_awake_title")) + `,"description":` + q(ct("keep_awake_description")) + `,"default":true},` +
		`"click_sound":{"type":"string","title":` + q(ct("click_sound_title")) + `,"description":` + q(ct("click_sound_description")) + `,"oneOf":[{"const":"none","title":` + q(ct("click_sound_choice_none")) + `},{"const":"foreground","title":` + q(ct("click_sound_choice_foreground")) + `},{"const":"all","title":` + q(ct("click_sound_choice_all")) + `}],"default":"none"},` +
		`"show_cursor":{"type":"boolean","title":` + q(ct("show_cursor_title")) + `,"description":` + q(ct("show_cursor_description")) + `,"default":true}` +
		`}}`)
}

// cuaManifest is the built-in Computer use extension's manifest in English; cuaTranslations carries its name and
// description in the other languages (a built-in has no package l10n/ files, as for iphone and volc). The Chinese
// text stays the zh-Hans translation, so a Simplified Chinese UI is unchanged.
func cuaManifest(h *Manager) *extension.Manifest {
	items, _ := json.Marshal([]extension.ComputerItem{{ID: cuaExtensionID, Name: "Cua Driver"}})
	return &extension.Manifest{ManifestVersion: extension.ManifestVersion, ID: cuaExtensionID,
		Name:        i18n.T(i18n.En, "hub-computer.manifest_name"),
		Version:     h.version,
		Description: i18n.T(i18n.En, "hub-computer.manifest_description"),
		Homepage:    "https://github.com/trycua/cua", Contributes: map[string]json.RawMessage{"computer": items},
		Configuration: cuaConfigSchema(), Node: builtinNode("machines")}
}

// cuaTranslations are the manifest's name, description and settings-form text in every language but English.
func cuaTranslations() extension.Translations {
	out := extension.Translations{}
	for _, l := range []i18n.Lang{i18n.ZhHans, i18n.Ja} {
		t := func(key string) string { return i18n.T(l, "hub-computer."+key) }
		ct := func(key string) string { return i18n.T(l, "hub-computer.cfg_"+key) }
		out[l] = &extension.Translation{
			Name:        t("manifest_name"),
			Description: t("manifest_description"),
			Configuration: map[string]*extension.FieldText{
				"machines":     {Title: ct("machines_title"), Description: ct("machines_description")},
				"backend":      {Title: ct("backend_title"), Description: ct("backend_description"), Choices: map[string]string{"cua": ct("backend_choice_cua"), "lcu": ct("backend_choice_lcu"), "auto": ct("backend_choice_auto")}},
				"confirm":      {Title: ct("confirm_title"), Description: ct("confirm_description")},
				"app_approval": {Title: ct("app_approval_title"), Description: ct("app_approval_description")},
				"no_auto_lock": {Title: ct("no_auto_lock_title"), Description: ct("no_auto_lock_description"), Confirm: ct("no_auto_lock_confirm")},
				"screen_x264":  {Title: ct("screen_x264_title"), Description: ct("screen_x264_description"), Confirm: ct("screen_x264_confirm")},
				"keep_awake":   {Title: ct("keep_awake_title"), Description: ct("keep_awake_description")},
				"click_sound":  {Title: ct("click_sound_title"), Description: ct("click_sound_description"), Choices: map[string]string{"none": ct("click_sound_choice_none"), "foreground": ct("click_sound_choice_foreground"), "all": ct("click_sound_choice_all")}},
				"show_cursor":  {Title: ct("show_cursor_title"), Description: ct("show_cursor_description")},
			},
		}
	}
	return out
}

// cuaSettings is the plugin's state: On when it is on, then the machines it is on for and whether to ask first.
type cuaSettings struct {
	On       bool     `json:"-"`
	Machines []string `json:"machines"`
	Confirm  bool     `json:"confirm"`
	// KeepAwake: "Keep awake while operating or while VNC is open", on unless turned off (nil); the node holds
	// caffeinate (node/awake.go).
	KeepAwake *bool `json:"keep_awake"`
	// AppApproval: "Ask the first time an app is operated", on unless turned off (computer_apps.go).
	AppApproval *bool `json:"app_approval"`
	// NoAutoLock: the Macs "Don't auto-lock while the extension is on" is on for (computer_nolock.go).
	NoAutoLock []string `json:"no_auto_lock"`
	// ScreenX264: the Macs whose live screen may be encoded by the user's own ffmpeg with libx264 on a direct LAN
	// (#8859, docs/extensions/computer-use.md "x264 on a direct LAN (#8859)"); the hub passes it in screen.dial.
	ScreenX264 []string `json:"screen_x264"`
	// ClickSound: "Click sound", none (or empty), foreground or all; the node plays it (node/cua_extras.go).
	ClickSound string `json:"click_sound"`
	// Backend: cua (Cua Driver, the default), lcu, or auto (lcu_status.go).
	Backend string `json:"backend"`
	// ShowCursor: "Show the agent's cursor", on unless turned off (computer_cursor.go).
	ShowCursor *bool `json:"show_cursor"`
}

// cursor: Cua Driver draws the agent's cursor.
func (s cuaSettings) cursor() bool { return s.ShowCursor == nil || *s.ShowCursor }

// backend is which driver the plugin is set to. Anything but lcu and auto is Cua Driver, including an empty value
// from a hub whose settings were saved before the choice existed.
func (s cuaSettings) backend() string {
	switch s.Backend {
	case "lcu", "auto":
		return s.Backend
	default:
		return "cua"
	}
}

// awake: a Mac it operates, or whose live screen is open, is kept awake.
func (s cuaSettings) awake() bool { return s.KeepAwake == nil || *s.KeepAwake }

func (h *Manager) cua() cuaSettings { return h.machineExtension(cuaExtensionID) }

// machineExtension is a built-in plugin that is turned on per Mac (cua, ego): on or not, its Macs, whether to ask first.
func (h *Manager) machineExtension(id string) cuaSettings {
	if h.extensions == nil || h.extensions.reg == nil {
		return cuaSettings{}
	}
	// A snapshot, not the registry's shared *Extension: SetEnabled and SetConfig write its record under the
	// registry lock while tells and refreshes read it here.
	p := h.extensions.reg.Snapshot(id)
	if p == nil || !p.Record.Enabled {
		return cuaSettings{}
	}
	s := cuaSettings{On: true}
	_ = json.Unmarshal(h.extensions.reg.Config(p), &s)
	return s
}

// operable: the plugin is on, m is a Mac (the only kind Cua Driver runs on here), the computer-use module is in this
// hub's switch, and m's node advertises cua when it advertises programs at all (a trimmed node omits it; an empty
// builtin_programs list is a legacy node and keeps the call path).
func (h *Manager) operable(m *Machine) bool {
	m.mu.Lock()
	goos := m.info.OS
	m.mu.Unlock()
	return h.cua().On && goos == "darwin" && h.programModuleOn(cuaExtensionID) && h.nodeAdvertisesBuiltin(m, cuaExtensionID)
}

// computerOf is m's proto.Machine.Computer: nil unless the plugin is on and m is a Mac; else the last status the node
// gave (for every Mac while the plugin is on, so a list of switches can say how Cua Driver is on each before it is
// turned on), with Enabled when the plugin is on for m.
func (h *Manager) computerOf(m *Machine) *proto.Computer {
	s := h.cua()
	m.mu.Lock()
	darwin, last := m.info.OS == "darwin", m.computer
	m.mu.Unlock()
	if !s.On || !darwin || !h.programModuleOn(cuaExtensionID) || !h.nodeAdvertisesBuiltin(m, cuaExtensionID) {
		return nil
	}
	c := proto.Computer{}
	if last != nil {
		c = *last
	}
	c.Enabled = slices.Contains(s.Machines, m.cfg.ID)
	c.NoAutoLock = c.Enabled && slices.Contains(s.NoAutoLock, m.cfg.ID)
	c.ScreenX264 = c.Enabled && slices.Contains(s.ScreenX264, m.cfg.ID)
	return &c
}

// refreshComputer asks m's node what it has of Cua Driver now, when the plugin is on for m; the machine list goes out
// again when that changed.
func (h *Manager) refreshComputer(ctx context.Context, m *Machine) *proto.Computer {
	if c := h.computerOf(m); c == nil || !m.isOnline() {
		return c
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	asked := time.Now()
	var c proto.Computer
	if err := m.callBuiltin(ctx, "computer.status", map[string]any{"backend": h.cua().backend()}, &c); err != nil {
		if !strings.Contains(err.Error(), "unknown method") {
			return h.computerOf(m)
		}
		c = proto.Computer{Note: i18n.T(i18n.Default, "hub-computer.note_outdated")}
	}
	if h.keepComputer(m, c, asked) {
		h.broadcastMachines()
	}
	return h.computerOf(m)
}

// keepComputer stores what m's node answered, unless what is kept is newer: by when the node answered (its checked,
// set last), so a status asked after an install but answered before it does not undo it; an older node's answers,
// which have none, by when they were asked. True when what is kept changed.
func (h *Manager) keepComputer(m *Machine, c proto.Computer, asked time.Time) bool {
	when := c.Checked
	if when.IsZero() {
		when = asked
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if when.Before(m.computerAt) {
		return false
	}
	old := m.computer
	m.computer, m.computerAt = &c, when
	return old == nil || !sameComputer(*old, c)
}

// sameComputer: the same apart from when it was checked; the job and the displays by value.
func sameComputer(a, b proto.Computer) bool {
	a.Checked, b.Checked = time.Time{}, time.Time{}
	return reflect.DeepEqual(a, b)
}

// computerChanged: the plugin was turned on or off, or its machines changed: ask the Macs again (every one while it is
// on: the settings' list says how Cua Driver is on each).
func (h *Manager) computerChanged(ctx context.Context) {
	for _, m := range h.machinesNow() {
		if c := h.computerOf(m); c != nil && m.isOnline() {
			go h.refreshComputer(ctx, m)
		}
		go h.tellNoLock(ctx, m) // on, or off again (also once the plugin is off)
		go h.tellCursor(ctx, m)
	}
	h.broadcastMachines()
}

// getComputer: GET /api/v1/machines/{mid}/computer, what the machine has of Cua Driver now (the machine page asks
// when it opens). 404 while the plugin is off or it is not a Mac.
func (h *Manager) getComputer(w http.ResponseWriter, r *http.Request, m *Machine) {
	c := h.refreshComputer(r.Context(), m)
	if c == nil {
		writeErr(w, http.StatusNotFound, i18n.Err("hub-computer.err_off"))
		return
	}
	writeJSON(w, i18n.ComputerStatus(h.requestLang(r), c))
}

// putComputer: PUT /api/v1/machines/{mid}/computer {"enabled"?, "no_auto_lock"?, "screen_x264"?}, the machine page's
// switches: they go into the plugin's machines and per-Mac lists.
func (h *Manager) putComputer(w http.ResponseWriter, r *http.Request, m *Machine) {
	var in struct {
		Enabled *bool `json:"enabled"`
		// "Don't auto-lock while the extension is on" for this Mac (the app asked first).
		NoAutoLock *bool `json:"no_auto_lock"`
		// x264 for this Mac's live screen (#8859; the app asked first).
		ScreenX264 *bool `json:"screen_x264"`
	}
	if err := decodeJSONBody(w, r, &in, 4<<10); err != nil {
		h.writeComputerBodyErr(w, r, err)
		return
	}
	if !h.operable(m) {
		writeErr(w, http.StatusNotFound, i18n.Err("hub-computer.err_off"))
		return
	}
	if in.Enabled != nil {
		if err := h.setExtensionMachine(r.Context(), cuaExtensionID, m.cfg.ID, *in.Enabled); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
	}
	if in.NoAutoLock != nil {
		if err := h.setExtensionList(r.Context(), cuaExtensionID, "no_auto_lock", m.cfg.ID, *in.NoAutoLock); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		h.logf("[%s] no auto lock %v", m.cfg.ID, *in.NoAutoLock)
	}
	if in.ScreenX264 != nil {
		if err := h.setExtensionList(r.Context(), cuaExtensionID, "screen_x264", m.cfg.ID, *in.ScreenX264); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		h.logf("[%s] live screen x264 %v", m.cfg.ID, *in.ScreenX264)
	}
	writeJSON(w, i18n.ComputerStatus(h.requestLang(r), h.refreshComputer(r.Context(), m)))
}

// setExtensionMachine turns a per-Mac plugin on or off for a machine: its config's machines (the machine page's switch,
// the same as the plugin page's).
func (h *Manager) setExtensionMachine(ctx context.Context, extension, machine string, on bool) error {
	return h.setExtensionList(ctx, extension, "machines", machine, on)
}

// setExtensionList puts machine in, or takes it out of, the plugin's machine list key.
func (h *Manager) setExtensionList(ctx context.Context, extension, key, machine string, on bool) error {
	reg := h.extensions.reg
	p := reg.Snapshot(extension)
	if p == nil {
		return i18n.ErrEnglish("hub-computer.err_no_extension", i18n.Args{"extension": extension})
	}
	cfg := map[string]any{}
	saved, revision := reg.ConfigSnapshot(p)
	_ = json.Unmarshal(p.Schema.Effective(saved), &cfg)
	var list []string
	if raw, err := json.Marshal(cfg[key]); err == nil {
		_ = json.Unmarshal(raw, &list)
	}
	list = slices.DeleteFunc(list, func(id string) bool { return id == machine })
	if on {
		list = append(list, machine)
	}
	cfg[key] = list
	raw, _ := json.Marshal(cfg)
	_, err := reg.SaveConfig(ctx, extension, raw, "app", true, revision)
	return err
}

// postComputerJob: POST /api/v1/machines/{mid}/computer/{install|grant|cancel}, the machine page's "Install Cua
// Driver", "Grant access" and "Cancel". The node runs the job in the background; its state comes back as Computer.job
// (the page asks again while it runs). Also "Lock" (lock: the node sleeps the display now) and the app's word that it
// is unlocking the Mac over its live screen (unlocking: only logged, who and which Mac; the password goes to the Mac
// alone), #1507 a-2.
func (h *Manager) postComputerJob(w http.ResponseWriter, r *http.Request, m *Machine) {
	action := r.PathValue("action")
	if action != "install" && action != "grant" && action != "cancel" && action != "lock" && action != "unlocking" {
		writeErr(w, http.StatusNotFound, i18n.ErrEnglish("hub-computer.err_unknown_action"))
		return
	}
	if c := h.computerOf(m); c == nil || !c.Enabled {
		writeErr(w, http.StatusNotFound, i18n.Err("hub-computer.err_not_enabled"))
		return
	}
	if action == "unlocking" {
		who := principalOf(r.Context()).Name
		if who == "" {
			who = "the hub's token"
		}
		h.logf("[%s] unlocked over its live screen from %s", m.cfg.ID, who)
		writeJSON(w, i18n.ComputerStatus(h.requestLang(r), h.computerOf(m)))
		return
	}
	if !m.isOnline() {
		writeErr(w, http.StatusConflict, i18n.Err("hub-computer.err_offline"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	asked := time.Now()
	var c proto.Computer
	if err := m.callBuiltin(ctx, "computer."+action, map[string]any{"backend": h.cua().backend()}, &c); err != nil {
		if strings.Contains(err.Error(), "unknown method") {
			err = i18n.Err("hub-computer." + map[bool]string{true: "err_outdated_lock", false: "err_outdated_install"}[action == "lock"])
		}
		h.writeComputerErr(w, r, http.StatusConflict, err)
		return
	}
	h.logf("[%s] computer %s", m.cfg.ID, action)
	if h.keepComputer(m, c, asked) {
		h.broadcastMachines()
	}
	writeJSON(w, i18n.ComputerStatus(h.requestLang(r), h.computerOf(m)))
}

// writeComputerErr localizes recognized node text only at the HTTP boundary, after RPC has erased Go error types.
// Keep apierr's status/code/retry metadata and the original error for clients with no language preference.
func (h *Manager) writeComputerErr(w http.ResponseWriter, r *http.Request, status int, err error) {
	l := h.requestLang(r)
	body := apierr.Body(status, "", err)
	body["error"] = i18n.ComputerText(l, i18n.Localize(err, l))
	writeErrorBody(w, status, body)
}

func (h *Manager) writeComputerBodyErr(w http.ResponseWriter, r *http.Request, err error) {
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		writeErrCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge,
			i18n.ErrEnglish("hub-computer.err_body_large", i18n.Args{"limit": large.Limit}))
		return
	}
	writeErr(w, http.StatusBadRequest, i18n.ErrEnglish("hub-computer.err_bad_body", i18n.Args{"err": err.Error()}))
}

// ---- the assistant's tools ----
// Tool diagnostics below are model instructions and raw runtime output, not client interface copy.

// computerTools are the assistant's tools while the plugin is on for some machine and at least one configured Mac
// can serve cua (module on and not a trimmed node that omits the program).
func (h *Manager) computerTools() []proto.Tool {
	if !h.programModuleOn(cuaExtensionID) {
		return nil
	}
	s := h.cua()
	if !s.On || len(s.Machines) == 0 {
		return nil
	}
	if !h.builtinProgramAvailableOnConfigured(cuaExtensionID, s.Machines) {
		return nil
	}
	return []proto.Tool{mcpTool("computer_state"), mcpTool("computer_run")}
}

func isComputerTool(name string) bool { return name == "computer_state" || name == "computer_run" }

// computerMost: the most of a tool's JSON the model gets back (a window's tree runs long; it can narrow with query).
const computerMost = 60000

var computerInputGuard = protectedapps.NewInputGuard()

// callComputerTool runs computer_state or computer_run for the assistant's conversation sessionID.
func (h *Manager) callComputerTool(ctx context.Context, sessionID, name string, args json.RawMessage) proto.ToolResult {
	return h.callComputerToolFrom(ctx, "", sessionID, name, args)
}

func (h *Manager) callComputerToolFrom(ctx context.Context, callerMachine, sessionID, name string, args json.RawMessage) proto.ToolResult {
	var a struct {
		Machine     string           `json:"machine"`
		App         string           `json:"app"`
		Query       string           `json:"query"`
		Screenshot  *bool            `json:"screenshot"`
		Diff        bool             `json:"diff"`
		ZoomRegion  *proto.ImageRect `json:"zoom_region"`
		ObserveDiff bool             `json:"observe_diff"`
		Script      string           `json:"script"`
		Steps       json.RawMessage  `json:"steps"`
		Observe     json.RawMessage  `json:"observe"`
		TimeoutMS   int              `json:"timeout_ms"`
		// PID and WindowID name the process and window when app has more than one (computer_window.go, #7591).
		PID      int `json:"pid"`
		WindowID int `json:"window_id"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return proto.TextResult("bad arguments: "+err.Error(), true)
	}
	if a.ZoomRegion != nil && (a.ZoomRegion.X < 0 || a.ZoomRegion.Y < 0 || a.ZoomRegion.Width <= 0 || a.ZoomRegion.Height <= 0) {
		return proto.TextResult("bad zoom_region: x and y must be >= 0 and width and height must be > 0", true)
	}
	m, err := h.computerMachine(a.Machine)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	var reads *screenReads      // what this call read of the screen is read once (computer_reads.go)
	if name == "computer_run" { // a fill's references: computer_secrets.go
		if a.Script != "" && len(h.scriptSecretRefs(a.Script)) > 0 {
			return proto.TextResult(`Nothing was filled: a script cannot take secret references; give steps, with {"secret": "op://…"} in a type_text or set_value step`, true)
		}
		refs, err := stepSecretRefs(a.Steps)
		if err != nil {
			return proto.TextResult("Nothing was filled: "+err.Error(), true)
		}
		if len(refs) > 0 {
			var b struct {
				Delay int `json:"delay_ms"`
			}
			_ = json.Unmarshal(args, &b)
			return h.callComputerWithSecrets(ctx, m, sessionID, computerFillCall{app: a.App, pid: a.PID, win: a.WindowID,
				steps: a.Steps, observe: a.Observe, delay: b.Delay}, refs)
		}
		reads = newScreenReads(h, m)
		ctx = reads.with(ctx)
	}
	session := cuaConversationLabel(sessionID)
	lcu := h.callBackend(m) == "lcu"
	if a.PID != 0 || a.WindowID != 0 {
		switch {
		case lcu:
			return proto.TextResult("pid and window_id are Cua Driver's: this machine's computer-use backend is LCU; name the app", true)
		case a.Script != "":
			return proto.TextResult("pid and window_id go with steps, not a script (a script names its apps with cua.getApp(\"…\"))", true)
		}
		// The app they are, for the checks and approvals below, which go by app: never the model's word for it.
		if a.App, a.PID, err = h.computerTarget(ctx, m, session, sessionID, a.App, a.PID, a.WindowID); err != nil {
			return proto.TextResult(err.Error(), true)
		}
	}
	declined := func(what string, r proto.Resolution) proto.ToolResult {
		h.logf("[%s] %s %s (%s)", m.cfg.ID, name, refusalWord(r.Outcome()), what)
		return notApprovedResolution(r)
	}
	by := h.callerAsker(callerMachine, sessionID, m.cfg.ID)
	apps, whole := callApps(name, a.App, a.Script, a.Steps)
	if name == "computer_state" {
		if _, ok, r := h.approveAppsResolution(ctx, m, by, name, apps, whole, args, nil); !ok {
			return declined("look", r)
		}
		shot := a.Screenshot == nil || *a.Screenshot
		return h.computerState(ctx, m, session, sessionID, a.App, a.Query, shot, a.PID, a.WindowID, a.Diff, a.ZoomRegion)
	}
	var tool string
	in := map[string]any{}
	switch {
	case a.Script != "" && len(a.Steps) > 0:
		return proto.TextResult("give script or steps, not both", true)
	case a.Script != "":
		if lcu {
			tool, in["code"] = "js", a.Script
			if a.TimeoutMS > 0 {
				in["timeout_ms"] = a.TimeoutMS
			}
		} else {
			tool, in["script"] = "run_script", a.Script
			if a.TimeoutMS > 0 {
				in["timeout_ms"] = a.TimeoutMS
			}
		}
	case len(a.Steps) > 0:
		if lcu {
			code, err := lcuconfirm.StepsJS(a.App, a.Steps)
			if err != nil {
				return proto.TextResult(err.Error(), true)
			}
			tool, in["code"] = "js", code
		} else {
			tool, in["steps"] = "run_steps", a.Steps
			if res := h.pinSteps(ctx, m, session, sessionID, a.App, a.PID, a.WindowID, a.Steps, in); res != nil {
				return *res
			}
			if len(a.Observe) > 0 {
				in["observe"] = a.Observe
			}
		}
	default:
		return proto.TextResult("give script (run_script) or steps (run_steps)", true)
	}
	if tool == "run_script" {
		if res := h.scriptProcesses(ctx, m, session, sessionID, a.Script); res != nil {
			return *res
		}
	}
	// Never System Settings or a permission prompt (#4336, #7560, computer_protected.go), before any card.
	if a.Script != "" && !whole {
		h.logf("[%s] computer_run refused: a script whose apps cannot all be read", m.cfg.ID)
		return proto.TextResult(protectedapps.UnreadableScript, true)
	}
	var known []protectedapps.App
	var lastLook *protectedapps.Look
	// guard checks this call, or one of its steps alone, on the Mac as it is now (protectedapps.Look.Check). LCU asks
	// before touching any app, and those questions are refused for these (computer_lcu.go): it only checks names here.
	guard := func(string, map[string]any) protectedapps.Verdict { return protectedapps.Verdict{} }
	if lcu {
		for _, x := range h.appsOn(ctx, m, apps, nil) {
			if protectedApp(x) {
				h.logf("[%s] computer_run refused: protected app %s", m.cfg.ID, strings.TrimPrefix(x.BundleID, "name:"))
				return proto.TextResult(refusedText(m.name(), "it would operate "+x.Name), true)
			}
		}
	} else {
		guard = func(tool string, in map[string]any) protectedapps.Verdict {
			raw, _ := json.Marshal(in)
			look := h.protectedLook(ctx, m, nil)
			lastLook = look
			v := look.Check(m.name(), tool, raw)
			known = look.Apps()
			return v
		}
	}
	refuse := func(v protectedapps.Verdict) proto.ToolResult {
		h.logf("[%s] computer_run refused (%s): %s", m.cfg.ID, v.Rule, v.App)
		return proto.TextResult(v.Why, true)
	}
	if v := guard(tool, in); v.Why != "" {
		return refuse(v)
	}
	// A declined card must not advance the input history. Scope it to this
	// machine as well as the conversation, including when labels coincide.
	key := ""
	if sessionID != "" {
		// The driver label is abbreviated and may collide across conversations.
		key = cuaKey(m.cfg.ID, sessionID)
	}
	rawIn, err := json.Marshal(in)
	if err != nil {
		return proto.TextResult("invalid computer input", true)
	}
	if v := computerInputGuard.CheckCallDryRun(m.name(), key, tool, rawIn, lastLook); v.Why != "" {
		return refuse(v)
	}
	what := computerSummary(h.userLang(), m.name(), tool, a.Script, a.Steps)
	asked, ok, r := h.approveAppsResolution(ctx, m, by, name, apps, whole, args, known)
	if ok && h.cua().Confirm && !asked {
		class := devicecontrol.ComputerDecisionClass(name, nil, apps, args)
		r, _ = h.approveCardWithClass(ctx, by, name, what, args, class, false)
		ok = r.Allow != nil && *r.Allow
	}
	if !ok {
		return declined(computerLogWhat(tool, a.Script, a.Steps), r)
	}
	if asked || h.cua().Confirm { // a card may have waited minutes: look again
		reads.newEpoch() // at the Mac as it is now, not as it was before the card
		if v := guard(tool, in); v.Why != "" {
			return refuse(v)
		}
	}
	if v := computerInputGuard.CheckCall(m.name(), key, tool, rawIn, lastLook); v.Why != "" {
		return refuse(v)
	}
	start := time.Now()
	var res *proto.ComputerResult
	var stopped string
	var callMore map[string]any
	if !lcu && a.ObserveDiff {
		callMore = map[string]any{"diff": true}
	}

	if !lcu && tool == "run_steps" && unnamedSteps(a.App, a.Steps) && !lastLook.CanBatch(a.Steps) {
		oneByOne := func(step json.RawMessage) protectedapps.Verdict {
			reads.newEpoch() // the step before it ran: the screen may have changed
			return guard("run_steps", map[string]any{"steps": []json.RawMessage{step}})
		}
		res, stopped, err = h.runStepsOneByOne(ctx, m, session, sessionID, a.Steps, a.Observe, callMore, oneByOne)
	} else {
		res, err = h.computerCallMore(ctx, m, session, sessionID, tool, in, callMore)
	}
	h.logf("[%s] computer_run for %s: %s, %v, %s", m.cfg.ID, convID(sessionID), computerLogWhat(tool, a.Script, a.Steps),
		time.Since(start).Round(time.Millisecond), map[bool]string{true: "failed", false: "ok"}[err != nil || stopped != ""])
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	if stopped != "" {
		return proto.TextResult(stopped, true)
	}
	return computerResult(res)
}

// computerMachine is the machine the assistant named, when the plugin is on for it, it is a Mac and it is online.
func (h *Manager) computerMachine(name string) (*Machine, error) {
	m := h.machineByName(strings.TrimSpace(name))
	if m == nil {
		return nil, fmt.Errorf("no machine %q (machines: %s)", name, h.computerMachineIDs())
	}
	if c := h.computerOf(m); c == nil || !c.Enabled {
		return nil, fmt.Errorf("operating %s is not turned on (on for: %s); the user turns it on on the machine's page in the app", m.cfg.ID, h.computerMachineIDs())
	}
	if !m.isOnline() {
		return nil, fmt.Errorf("%s is offline", m.cfg.ID)
	}
	return m, nil
}

func (h *Manager) computerMachineIDs() string {
	ids := h.cua().Machines
	if len(ids) == 0 {
		return "none"
	}
	return strings.Join(ids, ", ")
}

// computerInspectCapable: m's node supports single-hop computer.inspect (nodeproto.ComputerInspect).
func (m *Machine) computerInspectCapable() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.info.Protocol > 0 && slices.Contains(m.info.Capabilities, nodeproto.ComputerInspect)
}

func visualCallOptions(diff bool, zoomRegion *proto.ImageRect) map[string]any {
	if !diff && zoomRegion == nil {
		return nil
	}
	more := make(map[string]any, 2)
	if diff {
		more["diff"] = true
	}
	if zoomRegion != nil {
		more["zoom_region"] = zoomRegion
	}
	return more
}

func inspectAmbiguousResult(app string, amb *proto.ComputerInspectAmbiguous) proto.ToolResult {
	pick := windowPick{
		Processes:  amb.Processes,
		Candidates: make([]windowCandidate, 0, len(amb.Candidates)),
	}
	for _, c := range amb.Candidates {
		pick.Candidates = append(pick.Candidates, windowCandidate{
			PID:          c.PID,
			WindowID:     c.WindowID,
			App:          c.App,
			Title:        c.Title,
			Width:        c.Width,
			Height:       c.Height,
			CurrentSpace: c.CurrentSpace,
		})
	}
	return ambiguousWindows(app, "computer_state", pick, false)
}

// computerState: one window of app (its accessibility tree, and its screenshot), or without app the whole screen and
// the apps and windows on it. When the node announces nodeproto.ComputerInspect (and backend is not LCU), merges the
// 2-3 hop lookup+read into a single computer.inspect RPC with automatic fallback to legacy multi-hop RPCs.
func (h *Manager) computerState(ctx context.Context, m *Machine, session, conversation, app, query string, shot bool, pid, windowID int, diff bool, zoomRegion *proto.ImageRect) proto.ToolResult {
	if h.callBackend(m) == "lcu" {
		res, err := h.computerCall(ctx, m, session, conversation, "js", map[string]any{"code": lcuconfirm.StateJS(app, query)})
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		if !shot {
			res.Image = nil
		}
		return computerResult(res)
	}

	if m.computerInspectCapable() {
		req := proto.ComputerInspectRequest{
			Session:    session,
			Backend:    h.callBackend(m),
			App:        app,
			PID:        pid,
			WindowID:   windowID,
			Query:      query,
			Screenshot: shot,
			Diff:       diff,
			ZoomRegion: zoomRegion,
			KeepAwake:  h.cua().awake(),
		}
		res, err := h.computerInspect(ctx, m, session, conversation, req)
		if err == nil {
			if res.Ambiguous != nil {
				return inspectAmbiguousResult(app, res.Ambiguous)
			}
			if !shot {
				res.Image = nil
			}
			return computerResult(res)
		}
		if !errors.Is(err, errComputerInspectUnsupported) {
			return proto.TextResult(err.Error(), true)
		}
		// Node returned unknown method: seamlessly fall back to legacy multi-hop path below.
	}

	visualMore := visualCallOptions(diff, zoomRegion)
	if app == "" && pid == 0 && windowID == 0 {
		tree, err := h.computerCall(ctx, m, session, conversation, "get_accessibility_tree", map[string]any{})
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		out := computerResult(tree)
		if shot {
			desk, err := h.computerCallMore(ctx, m, session, conversation, "get_desktop_state", map[string]any{}, visualMore)
			if err != nil {
				return proto.TextResult(err.Error(), true)
			}
			appendVisualMeta(&out, desk)
		}
		return out
	}
	// The window: the one given; of an app with several processes (or of the process given), the one chosen
	// (computer_window.go); else the one Cua Driver's own lookup picks (the app's frontmost). Then its state under the
	// same session label, so its element tokens work in computer_run.
	if windowID == 0 {
		pick, err := h.chooseWindow(ctx, m, session, conversation, app, pid)
		switch {
		case err != nil && pid != 0:
			return proto.TextResult(err.Error(), true)
		case err != nil: // the windows not read (an LCU machine on auto, say): Cua Driver's own lookup, as before
		case len(pick.Candidates) > 0:
			return ambiguousWindows(app, "computer_state", pick, false)
		case pick.Processes > 1 || pid != 0 && pick.WindowID != 0:
			pid, windowID = pick.PID, pick.WindowID
		case pid != 0:
			return proto.TextResult(fmt.Sprintf("pid %d (%s) has no window to read", pid, app), true)
		}
	}
	if windowID == 0 {
		script := "const a = await cua.getApp(" + jsString(app) + "); return {pid: a.pid, window_id: a.windowId};"
		found, err := h.computerCall(ctx, m, session, conversation, "run_script", map[string]any{"script": script})
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		var r struct {
			OK    bool `json:"ok"`
			Value struct {
				PID      int `json:"pid"`
				WindowID int `json:"window_id"`
			} `json:"value"`
		}
		if json.Unmarshal(found.Output, &r) != nil || !r.OK || r.Value.WindowID == 0 {
			res := computerResult(found)
			res.IsError = true
			return res
		}
		pid, windowID = r.Value.PID, r.Value.WindowID
	}
	in := map[string]any{"pid": pid, "window_id": windowID, "include_screenshot": shot}
	if query != "" {
		in["query"] = query
	}
	state, err := h.computerCallMore(ctx, m, session, conversation, "get_window_state", in, visualMore)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	return computerResult(state)
}

// callBackend is what this call should drive. Explicit lcu always does. auto does once a status has come back saying
// the Mac is on LCU; until then the node is told auto and decides itself, and the hub still speaks Cua Driver's tools
// (the node translates them when it picks LCU).
func (h *Manager) callBackend(m *Machine) string {
	switch h.cua().backend() {
	case "lcu":
		return "lcu"
	case "auto":
		if c := h.computerOf(m); c != nil && c.Backend == "lcu" {
			return "lcu"
		}
		return "auto"
	default:
		return "cua"
	}
}

// computerCallOnce runs one computer-use tool on m's node, as it is (computerCall handles a session that ended).
func (h *Manager) computerCallOnce(ctx context.Context, m *Machine, session, conversation, tool string, args map[string]any) (*proto.ComputerResult, error) {
	return h.computerCallWith(ctx, m, session, conversation, tool, args, nil)
}

// computerCallWith is computerCallOnce with more of computer.call's params (a fill's secrets, computer_secrets.go).
func (h *Manager) computerCallWith(ctx context.Context, m *Machine, session, conversation, tool string, args, more map[string]any) (*proto.ComputerResult, error) {
	var res proto.ComputerResult
	s := h.cua()
	backend := h.callBackend(m)
	params := map[string]any{
		"session": session, "conversation": conversation, "tool": tool, "args": args,
		"backend": backend, "keep_awake": s.awake(), "click_sound": s.ClickSound,
	}
	for k, v := range more {
		params[k] = v
	}
	capable := m.mcpWaitCapable()
	if callID := mcpwait.CallFrom(ctx); capable && proto.ValidMCPWaitCallID(callID) {
		params["call_id"] = callID
	}
	if !capable {
		// The old target cannot echo call_id with a nested elicitation. While it owns the RPC, say only that the wait
		// state is unknown; resolution restores whatever manager-owned card or base state is still open.
		defer mcpwait.Push(ctx, proto.MCPWaitUnknown)()
	}
	if err := m.callBuiltin(ctx, "computer.call", params, &res); err != nil {
		if backend == "lcu" && strings.Contains(err.Error(), "is not a tool") {
			return nil, errors.New(i18n.T(h.userLang(), "hub-computer.err_outdated_lcu"))
		}
		return nil, err
	}
	return &res, nil
}

// computerVisualHint returns a compact visual-delta line when Unchanged or DirtyRect metadata is present, and ""
// otherwise so results without visual-delta fields remain byte-for-byte identical.
func computerVisualHint(r *proto.ComputerResult) string {
	if r == nil {
		return ""
	}
	if r.Unchanged {
		return "[visual: unchanged]"
	}
	if r.DirtyRect != nil {
		if r.FullWidth > 0 && r.FullHeight > 0 {
			return fmt.Sprintf("[visual: dirty_rect=(%d,%d,%d,%d) full=%dx%d]",
				r.DirtyRect.X, r.DirtyRect.Y, r.DirtyRect.Width, r.DirtyRect.Height, r.FullWidth, r.FullHeight)
		}
		return fmt.Sprintf("[visual: dirty_rect=(%d,%d,%d,%d)]",
			r.DirtyRect.X, r.DirtyRect.Y, r.DirtyRect.Width, r.DirtyRect.Height)
	}
	return ""
}

// appendVisualMeta appends a desktop screenshot's visual delta hint and optional image payload onto an existing
// tool result (used by the legacy full-screen fallback path).
func appendVisualMeta(out *proto.ToolResult, r *proto.ComputerResult) {
	if r == nil {
		return
	}
	if hint := computerVisualHint(r); hint != "" {
		if len(out.Content) > 0 && out.Content[0].Type == "text" {
			if out.Content[0].Text == "" {
				out.Content[0].Text = hint
			} else {
				out.Content[0].Text += "\n" + hint
			}
		} else {
			out.Content = append([]proto.Content{{Type: "text", Text: hint}}, out.Content...)
		}
	}
	if !r.Unchanged && r.Image != nil {
		out.Content = append(out.Content, proto.Content{Type: "image", Data: r.Image.Data, MimeType: r.Image.Mime})
	}
}

// computerResult is a tool's answer for the model: its JSON (cut at computerMost), optional compact visual-delta
// metadata, then its screenshot (omitted when Unchanged is true).
func computerResult(r *proto.ComputerResult) proto.ToolResult {
	text := r.Text
	if len(r.Output) > 0 {
		text = string(r.Output)
	}
	if len(text) > computerMost {
		cut := computerMost
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + fmt.Sprintf("\n… (%d more bytes: narrow it with query)", len(text)-cut)
	}
	out := proto.TextResult(text, false)
	appendVisualMeta(&out, r)
	return out
}

// computerSummary is what the confirmation card says, in l: on which Mac, a script's first line or the steps' actions.
// script != "" covers Cua Driver's run_script and LCU's js (tool name differs; a.Script is still passed).
func computerSummary(l i18n.Lang, machine, tool, script string, steps json.RawMessage) string {
	if script != "" {

		line, _, _ := strings.Cut(strings.TrimSpace(script), "\n")
		return i18n.T(l, "hub-computer.confirm_script", i18n.Args{"machine": machine, "line": line})
	}
	return i18n.T(l, "hub-computer.confirm_steps", i18n.Args{"machine": machine,
		"steps": strings.Join(stepActions(steps), i18n.T(l, "hub-computer.list_sep"))})
}

// computerLogWhat is the log's account of a run: the kind and the actions, never what is typed or clicked.
func computerLogWhat(tool, script string, steps json.RawMessage) string {
	if script != "" {
		return fmt.Sprintf("run_script (%d bytes)", len(script))
	}
	return "run_steps [" + strings.Join(stepActions(steps), " ") + "]"
}

// stepActions are the tools of run_steps' steps: {"tool": "click", …} or {"click": {…}}; a check alone is "check".
func stepActions(steps json.RawMessage) []string {
	var list []map[string]json.RawMessage
	_ = json.Unmarshal(steps, &list)
	out := make([]string, 0, len(list))
	for _, s := range list {
		var tool string
		if raw, ok := s["tool"]; ok {
			_ = json.Unmarshal(raw, &tool)
		}
		for k := range s {
			if tool == "" && k != "args" && k != "wait_for" && k != "expect" && k != "tool" {
				tool = k
			}
		}
		if tool == "" {
			tool = "check"
		}
		out = append(out, tool)
	}
	return out
}

// jsString is s as a JavaScript string literal.
func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
