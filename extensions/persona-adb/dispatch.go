package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
)

// toolArgs is the union of all tool argument shapes.
type toolArgs struct {
	Serial            string   `json:"serial"`
	Command           string   `json:"command"`
	Argv              []string `json:"argv"`
	X                 int      `json:"x"`
	Y                 int      `json:"y"`
	X2                int      `json:"x2"`
	Y2                int      `json:"y2"`
	DurationMs        int      `json:"duration_ms"`
	KeyCode           int      `json:"key_code"`
	Text              string   `json:"text"`
	Address           string   `json:"address"`
	LongPressMs       int      `json:"long_press_ms"`
	TryKey279First    bool     `json:"try_key279_first"`
	UseADBKeyboard    *bool    `json:"use_adbkeyboard"`
	PasteX            int      `json:"paste_x"`
	PasteY            int      `json:"paste_y"`
	ClipboardExternal bool     `json:"clipboard_external"`
	Path              string   `json:"path"`
	Reinstall         *bool    `json:"reinstall"`
	TimeoutS          int      `json:"timeout_seconds"`
	Limit             int      `json:"limit"`
}

func parseArgs(raw json.RawMessage) (toolArgs, error) {
	var a toolArgs
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return a, fmt.Errorf("invalid arguments: %w", err)
		}
	}
	return a, nil
}

// callTool executes a tool after the confirmation gate has passed (or cards
// are disabled). confirmed records whether an approval card authorized it.
func (a *hubApp) callTool(ctx context.Context, name string, raw json.RawMessage, confirmed bool) (string, error) {
	args, err := parseArgs(raw)
	if err != nil {
		return "", err
	}
	start := time.Now()
	rec := auditEntry{Time: nowRFC3339(), Tool: name, Confirmed: confirmed, ConfirmMode: confirmMode(confirmed, a.cfg.confirmationRequired())}

	var result any
	var callErr error
	switch name {
	case "personaadb_devices":
		result = a.listDevices(ctx)
	case "personaadb_mdns":
		result, callErr = a.mdns(ctx)
	case "personaadb_doctor":
		result = a.doctor(ctx)
	case "personaadb_audit":
		limit := args.Limit
		if limit == 0 {
			limit = 50
		}
		result = map[string]any{"records": a.audit.tail(limit)}
	case "personaadb_screenshot":
		result, callErr = a.screenshot(ctx, args)
	case "personaadb_ui_tree":
		result, callErr = a.uiTree(ctx, args)
	case "personaadb_shell":
		result, callErr = a.runShell(ctx, args)
	case "personaadb_tap":
		result, callErr = a.simpleCall(ctx, args.Serial, adbwire.Call{Op: "tap", X: args.X, Y: args.Y})
	case "personaadb_swipe":
		result, callErr = a.simpleCall(ctx, args.Serial, adbwire.Call{Op: "swipe", X: args.X, Y: args.Y, X2: args.X2, Y2: args.Y2, DurationMs: args.DurationMs})
	case "personaadb_key":
		result, callErr = a.simpleCall(ctx, args.Serial, adbwire.Call{Op: "key", KeyCode: args.KeyCode})
	case "personaadb_text":
		result, callErr = a.inputText(ctx, args)
	case "personaadb_install":
		result, callErr = a.install(ctx, args)
	case "personaadb_connect":
		result, callErr = a.connect(ctx, args)
	case "personaadb_disconnect":
		result, callErr = a.disconnect(ctx, args)
	default:
		callErr = fmt.Errorf("unknown tool %q", name)
	}

	rec.DurationMS = time.Since(start).Milliseconds()
	rec.OK = callErr == nil && resultOK(result)
	switch r := result.(type) {
	case adbwire.TextResult:
		rec.ExitCode = r.ExitCode
		rec.Error = r.Error
		if rec.Serial == "" {
			rec.Serial = args.Serial
		}
	case adbwire.Result:
		rec.ExitCode = r.ExitCode
		rec.Error = r.Error
		rec.OutBytes = len(r.Stdout) + len(r.Stderr)
		if rec.OutBytes > 0 {
			rec.OutSHA256 = hashBytes([]byte(r.Stdout + r.Stderr))
		}
		if rec.Serial == "" {
			rec.Serial = args.Serial
		}
	}
	if callErr != nil {
		rec.Error = firstNonEmpty(rec.Error, callErr.Error())
	}
	rec.Op = opForTool(name)
	rec.Argv = auditArgv(name, args)
	a.audit.append(rec)

	if callErr != nil {
		return "", callErr
	}
	return renderResult(name, result), nil
}

func confirmMode(confirmed, required bool) string {
	switch {
	case confirmed:
		return "card"
	case required:
		return "rejected_or_direct"
	default:
		return "cards_disabled"
	}
}

func opForTool(name string) string {
	return strings.TrimPrefix(name, "personaadb_")
}

func auditArgv(name string, a toolArgs) []string {
	switch name {
	case "personaadb_shell":
		if len(a.Argv) > 0 {
			return append([]string{"shell"}, a.Argv...)
		}
		return []string{"shell", a.Command}
	case "personaadb_install":
		return []string{"install", a.Path}
	case "personaadb_connect":
		return []string{"connect", a.Address}
	default:
		return nil
	}
}

func resultOK(v any) bool {
	switch r := v.(type) {
	case adbwire.TextResult:
		return r.OK
	case adbwire.Result:
		return r.OK
	case adbwire.DevicesResult:
		return r.OK
	case adbwire.MDNSResult:
		return r.OK
	default:
		return true
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// ---- device-routed call helpers ----

func (a *hubApp) routeCall(ctx context.Context, serial string, call adbwire.Call) (string, adbwire.Result, error) {
	a.mu.RLock()
	machine := a.cfg.machine()
	a.mu.RUnlock()
	if machine == "" {
		return "", adbwire.Result{}, errors.New("no ADB jump node configured")
	}
	authorized, err := a.authorizeSerial(ctx, serial)
	if err != nil {
		return machine, adbwire.Result{OK: false, Error: "device_error", Message: err.Error()}, err
	}
	call.Serial = authorized
	owner := fmt.Sprintf("call-%d", time.Now().UnixNano())
	if isWriteOp(call.Op) {
		if !a.leases.acquire(authorized, owner) {
			return machine, adbwire.Result{OK: false, Error: "device_busy", Message: "another persona-adb call holds the device lease; wait or cancel it"}, errors.New("device busy")
		}
		defer a.leases.release(authorized, owner)
	}
	res := a.nodeCall(ctx, machine, call)
	return machine, res, nil
}

// routeCallText is routeCall for Op=text but decodes the structured
// TextResult so the path/steps/menu/readback trace reaches the agent.
func (a *hubApp) routeCallText(ctx context.Context, serial string, call adbwire.Call) (string, adbwire.TextResult, error) {
	a.mu.RLock()
	machine := a.cfg.machine()
	a.mu.RUnlock()
	if machine == "" {
		return "", adbwire.TextResult{Result: adbwire.Result{OK: false, Error: "no_machine", Message: "no ADB jump node configured"}}, errors.New("no ADB jump node configured")
	}
	authorized, err := a.authorizeSerial(ctx, serial)
	if err != nil {
		return machine, adbwire.TextResult{Result: adbwire.Result{OK: false, Error: "device_error", Message: err.Error()}}, err
	}
	call.Serial = authorized
	owner := fmt.Sprintf("call-%d", time.Now().UnixNano())
	if isWriteOp(call.Op) {
		if !a.leases.acquire(authorized, owner) {
			return machine, adbwire.TextResult{Result: adbwire.Result{OK: false, Error: "device_busy", Message: "another persona-adb call holds the device lease; wait or cancel it"}}, errors.New("device busy")
		}
		defer a.leases.release(authorized, owner)
	}
	res := a.nodeCallText(ctx, machine, call)
	return machine, res, nil
}

func isWriteOp(op string) bool {
	switch op {
	case "shell", "tap", "swipe", "key", "longpress", "text", "install", "connect", "disconnect":
		return true
	default:
		return false
	}
}

func (a *hubApp) simpleCall(ctx context.Context, serial string, call adbwire.Call) (any, error) {
	_, res, err := a.routeCall(ctx, serial, call)
	if err != nil && res.Error == "device_busy" {
		return res, nil
	}
	return res, err
}

func (a *hubApp) runShell(ctx context.Context, args toolArgs) (any, error) {
	timeoutS := args.TimeoutS
	if timeoutS <= 0 {
		a.mu.RLock()
		timeoutS = a.cfg.timeoutS()
		a.mu.RUnlock()
	}
	call := adbwire.Call{Op: "shell", TimeoutSeconds: timeoutS}
	if len(args.Argv) > 0 {
		call.Args = args.Argv
	} else {
		if strings.TrimSpace(args.Command) == "" {
			return adbwire.Result{OK: false, Error: "bad_args", Message: "command or argv is required"}, nil
		}
		// A single command string is passed as one shell token; the node runs
		// `adb shell <command>` and the device shell interprets it.
		call.Args = []string{args.Command}
	}
	_, res, err := a.routeCall(ctx, args.Serial, call)
	if err != nil {
		return res, nil
	}
	return res, nil
}

func (a *hubApp) screenshot(ctx context.Context, args toolArgs) (any, error) {
	_, res, err := a.routeCall(ctx, args.Serial, adbwire.Call{Op: "screenshot"})
	if err != nil {
		return res, nil
	}
	if !res.OK {
		return res, nil
	}
	// Save the PNG into the hub data dir so the conversation can attach it.
	a.mu.RLock()
	hub := a.hub
	a.mu.RUnlock()
	_ = hub
	png, decErr := base64.StdEncoding.DecodeString(res.DataB64)
	if decErr != nil {
		return adbwire.Result{OK: false, Error: "decode_failed", Message: decErr.Error()}, nil
	}
	dir := a.filesDir("screenshots")
	if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
		return adbwire.Result{OK: false, Error: "save_failed", Message: mkErr.Error()}, nil
	}
	serial := args.Serial
	name := fmt.Sprintf("%s-%s.png", sanitize(serial), time.Now().Format("20060102-150405"))
	path := filepath.Join(dir, name)
	if wErr := os.WriteFile(path, png, 0o600); wErr != nil {
		return adbwire.Result{OK: false, Error: "save_failed", Message: wErr.Error()}, nil
	}
	return map[string]any{
		"ok": true, "path": path, "bytes": len(png),
		"sha256": hashBytes(png), "kind": "png",
	}, nil
}

func (a *hubApp) uiTree(ctx context.Context, args toolArgs) (any, error) {
	_, res, err := a.routeCall(ctx, args.Serial, adbwire.Call{Op: "ui_tree"})
	if err != nil {
		return res, nil
	}
	if res.OK {
		dir := a.filesDir("uitree")
		_ = os.MkdirAll(dir, 0o700)
		path := filepath.Join(dir, fmt.Sprintf("%s-%s.xml", sanitize(args.Serial), time.Now().Format("20060102-150405")))
		_ = os.WriteFile(path, []byte(res.Stdout), 0o600)
		res.Stdout = clipForModel(res.Stdout, 20000)
	}
	return res, nil
}

func (a *hubApp) inputText(ctx context.Context, args toolArgs) (any, error) {
	if strings.TrimSpace(args.Text) == "" {
		return adbwire.Result{OK: false, Error: "bad_args", Message: "text is empty"}, nil
	}
	useKB := true
	if args.UseADBKeyboard != nil {
		useKB = *args.UseADBKeyboard
	}
	call := adbwire.Call{
		Op: "text", Text: args.Text, X: args.X, Y: args.Y,
		DurationMs:        args.LongPressMs,
		TryKey279First:    args.TryKey279First,
		UseADBKeyboard:    &useKB,
		PasteX:            args.PasteX,
		PasteY:            args.PasteY,
		ClipboardExternal: args.ClipboardExternal,
	}
	_, res, err := a.routeCallText(ctx, args.Serial, call)
	if err != nil {
		return res, nil
	}
	return res, nil
}

func (a *hubApp) install(ctx context.Context, args toolArgs) (any, error) {
	if strings.TrimSpace(args.Path) == "" {
		return adbwire.Result{OK: false, Error: "bad_args", Message: "path is required"}, nil
	}
	reinstall := true
	if args.Reinstall != nil {
		reinstall = *args.Reinstall
	}
	_, res, err := a.routeCall(ctx, args.Serial, adbwire.Call{Op: "install", Path: args.Path, Reinstall: reinstall})
	if err != nil {
		return res, nil
	}
	return res, nil
}

// nodeOnlyCall forwards a device-independent node op (connect/disconnect).
// It must not go through authorizeSerial, which resolves an empty serial
// against the online device set and would reject connect when zero devices
// are currently listed (the exact situation wireless reconnect fixes).
func (a *hubApp) nodeOnlyCall(ctx context.Context, call adbwire.Call) (adbwire.Result, error) {
	a.mu.RLock()
	machine := a.cfg.machine()
	a.mu.RUnlock()
	if machine == "" {
		return adbwire.Result{OK: false, Error: "no_machine", Message: "no ADB jump node configured"}, nil
	}
	return a.nodeCall(ctx, machine, call), nil
}

func (a *hubApp) mdns(ctx context.Context) (any, error) {
	a.mu.RLock()
	machine := a.cfg.machine()
	a.mu.RUnlock()
	if machine == "" {
		return adbwire.MDNSResult{Result: adbwire.Result{OK: false, Error: "no_machine", Message: "no ADB jump node configured"}}, nil
	}
	return a.nodeCallMDNS(ctx, machine, adbwire.Call{Op: "mdns"}), nil
}

func (a *hubApp) connect(ctx context.Context, args toolArgs) (any, error) {
	address := strings.TrimSpace(args.Address)
	if address == "" {
		return adbwire.Result{OK: false, Error: "bad_args", Message: "address (host:port) is required"}, nil
	}
	return a.nodeOnlyCall(ctx, adbwire.Call{Op: "connect", Address: address})
}

func (a *hubApp) disconnect(ctx context.Context, args toolArgs) (any, error) {
	// disconnect takes no serial in the node op; allow serial-targeted
	// `adb disconnect <ip:port>` through shell when provided.
	if strings.TrimSpace(args.Serial) != "" && strings.Contains(args.Serial, ":") {
		return a.nodeOnlyCall(ctx, adbwire.Call{Op: "shell", Args: []string{"disconnect", args.Serial}})
	}
	res, _ := a.nodeOnlyCall(ctx, adbwire.Call{Op: "disconnect"})
	a.leases = newLeaseTable()
	return res, nil
}

func (a *hubApp) doctor(ctx context.Context) any {
	a.mu.RLock()
	cfg := a.cfg
	a.mu.RUnlock()
	out := map[string]any{"machine": cfg.machine(), "configured": cfg.machine() != ""}
	if cfg.machine() == "" {
		out["state"] = "not_configured"
		return out
	}
	devices := a.listDevices(ctx)
	out["adb_path"] = devices.ADBPath
	out["adb_version"] = devices.ADBVersion
	out["devices"] = devices.Devices
	out["ok"] = devices.OK
	if !devices.OK {
		out["error"] = devices.Error
		out["message"] = devices.Message
	}
	return out
}

// ---- confirmation actions ----

var dangerPatterns = []struct {
	category string
	re       *regexp.Regexp
}{
	{"uninstall", regexp.MustCompile(`(?i)\bpm\s+uninstall\b|\badb\s+uninstall\b`)},
	{"clear_data", regexp.MustCompile(`(?i)\bpm\s+clear\b`)},
	{"delete_file", regexp.MustCompile(`(?i)\brm\s+-[rRf]|\brm\s+.*\*/`)},
	{"system_security", regexp.MustCompile(`(?i)\bsettings\s+put\s+secure\b|\bpm\s+grant\b|\bappops\b|\bime\s+(set|enable)\b|\blocksettings\b`)},
	{"install", regexp.MustCompile(`(?i)\binstall\b`)},
	{"reboot", regexp.MustCompile(`(?i)\breboot\b|\bsetprop\b`)},
}

// classifyDanger returns the matched categories for a shell command. This is
// intentionally coarse (false positives are acceptable; the card shows the
// full command). It is NOT a filter: unmatched commands still run.
func classifyDanger(command string) []string {
	var cats []string
	for _, p := range dangerPatterns {
		if p.re.MatchString(command) {
			cats = append(cats, p.category)
		}
	}
	return cats
}

func (a *hubApp) describeAction(ctx context.Context, name string, raw json.RawMessage) (map[string]any, error) {
	args, err := parseArgs(raw)
	if err != nil {
		return nil, err
	}
	if name == "" {
		name = "personaadb_shell"
	}
	summary := fmt.Sprintf("ADB write action %s.", name)
	cats := []string{}
	if name == "personaadb_shell" {
		cats = classifyDanger(args.Command)
		if len(cats) == 0 {
			cats = classifyDanger(strings.Join(args.Argv, " "))
		}
		if len(cats) > 0 {
			summary = fmt.Sprintf("ADB command matches sensitive categories %v:\n%s", cats, clipForModel(args.Command, 500))
		} else {
			summary = "ADB shell command will run directly on the phone (no high-risk pattern matched; review the command):\n" + clipForModel(args.Command, 500)
		}
	}
	if name == "personaadb_install" {
		cats = []string{"install"}
		summary = "Install APK on the phone from the node path: " + args.Path
	}
	if name == "personaadb_disconnect" {
		cats = []string{"disconnect"}
		summary = "Disconnect wireless ADB endpoints and release the device lease."
	}
	return map[string]any{
		"action":     map[string]any{"name": name, "visible": "owner"},
		"summary":    summary,
		"categories": cats,
	}, nil
}

func (a *hubApp) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	// The hub only routes here after the owner approved the card.
	text, err := a.callTool(ctx, name, raw, true)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text, "request_id": requestID}, nil
}

// ---- rendering / fs helpers ----

func (a *hubApp) filesDir(sub string) string {
	// Data dir is captured at Init; fall back to a local .persona-adb dir.
	a.mu.RLock()
	dir := a.dataDir
	a.mu.RUnlock()
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "persona-adb")
	}
	return filepath.Join(dir, sub)
}

func sanitize(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "nodefault"
	}
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() > 64 {
		return b.String()[:64]
	}
	return b.String()
}

func clipForModel(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "\n…[truncated]"
}

func renderResult(name string, v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}
