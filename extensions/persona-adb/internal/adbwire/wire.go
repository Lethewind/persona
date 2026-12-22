// Package adbwire defines the small JSON protocol between the hub program and
// the node program that runs on a LAN Persona machine. The hub never talks to
// adb directly: it sends one request per connector call through hub.nodes.call
// ("connector.call") and the node executes the local adb binary.
//
// The wire deliberately carries argv arrays (never a shell string) so that the
// node can exec adb without an intermediate shell.
package adbwire

// Call is one node-side operation. Op values are the node connector method
// suffixes; the hub maps agent tool names to them.
type Call struct {
	// Op is one of: ping, devices, connect, disconnect, shell, screenshot,
	// ui_tree, tap, key, swipe, longpress, text, install.
	Op string `json:"op"`
	// Serial targets one device. Empty means the node's default adb target.
	Serial string `json:"serial,omitempty"`
	// Address is the host:port endpoint for Op=connect (wireless debugging).
	Address string `json:"address,omitempty"`
	// Args are the raw arguments for Op=shell (the shell command tokens).
	// For structured ops they are ignored; use the typed fields instead.
	Args []string `json:"args,omitempty"`
	// Text for Op=text (UTF-8).
	Text string `json:"text,omitempty"`
	// X/Y coordinates for tap/swipe/longpress.
	X int `json:"x,omitempty"`
	Y int `json:"y,omitempty"`
	// X2/Y2 end coordinates for swipe.
	X2 int `json:"x2,omitempty"`
	Y2 int `json:"y2,omitempty"`
	// DurationMs for swipe/long-press.
	DurationMs int `json:"duration_ms,omitempty"`
	// KeyCode for Op=key.
	KeyCode int `json:"key_code,omitempty"`
	// TimeoutSeconds bounds the adb process. Zero uses the node default.
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
	// MaxOutputBytes truncates stdout/stderr capture. Zero uses the default.
	MaxOutputBytes int `json:"max_output_bytes,omitempty"`
	// Path is a local file path for install/push (Op=install).
	Path string `json:"path,omitempty"`
	// Reinstall keeps app data on install (-r).
	Reinstall bool `json:"reinstall,omitempty"`
	// TryKey279First / UseADBKeyboard tune the text fallback chain.
	TryKey279First bool  `json:"try_key279_first,omitempty"`
	UseADBKeyboard *bool `json:"use_adbkeyboard,omitempty"`
	// PasteX/PasteY is a screenshot-derived coordinate for the Paste item when
	// the ROM floating toolbar is absent from the uiautomator tree.
	PasteX int `json:"paste_x,omitempty"`
	PasteY int `json:"paste_y,omitempty"`
	// ClipboardExternal skips the node-side `cmd clipboard set` because the
	// caller wrote the clipboard through another channel.
	ClipboardExternal bool `json:"clipboard_external,omitempty"`
}

// Result is the node's answer. Binary payloads (screenshots) are returned as
// base64 in DataB64 so the connector JSON channel stays text-only.
type Result struct {
	OK bool `json:"ok"`
	// ExitCode is adb's exit status; -1 when the process could not start.
	ExitCode int `json:"exit_code"`
	// Stdout and Stderr are UTF-8 lossy decoded and truncated.
	Stdout string `json:"stdout,omitempty"`
	Stderr string `json:"stderr,omitempty"`
	// DataB64 carries binary output (screencap PNG).
	DataB64 string `json:"data_b64,omitempty"`
	// DataKind is "png" for screenshots.
	DataKind string `json:"data_kind,omitempty"`
	// Truncated reports output cut by MaxOutputBytes.
	Truncated bool `json:"truncated,omitempty"`
	// Error is a machine-readable node error code (not_running, adb_missing,
	// timeout, bad_args, device_unauthorized, …).
	Error string `json:"error,omitempty"`
	// Message is a human-readable, safe error description.
	Message string `json:"message,omitempty"`
}

// TextStep is one recorded step of the text-input flow.
type TextStep struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// MenuTarget is a tapped Paste-menu coordinate.
type MenuTarget struct {
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Label  string `json:"label,omitempty"`
	Source string `json:"source,omitempty"`
}

// TextResult is the structured outcome of Op=text. It embeds Result so the
// hub can decode it directly while preserving the diagnostic trace that used
// to be dropped by decoding into a plain Result.
type TextResult struct {
	Result
	Clipboard string      `json:"clipboard_method,omitempty"`
	Path      string      `json:"path"` // menu|key279|adbkeyboard|failed
	Menu      *MenuTarget `json:"menu,omitempty"`
	// Readback is the focused field text observed after the paste attempt.
	Readback string     `json:"readback,omitempty"`
	Steps    []TextStep `json:"steps,omitempty"`
}

// Device is one `adb devices -l` row.
type Device struct {
	Serial    string `json:"serial"`
	State     string `json:"state"`
	Model     string `json:"model,omitempty"`
	Product   string `json:"product,omitempty"`
	Device    string `json:"device,omitempty"`
	Transport string `json:"transport,omitempty"`
}

// DevicesResult is the answer to Op=devices.
type DevicesResult struct {
	Result
	Devices []Device `json:"devices,omitempty"`
	// ADBPath is the resolved adb executable actually used.
	ADBPath string `json:"adb_path,omitempty"`
	// ADBVersion is the first line of `adb version`.
	ADBVersion string `json:"adb_version,omitempty"`
}

// ClipboardWrite is the node-side clipboard step result.
type ClipboardWrite struct {
	Method string `json:"method"`
}

// MDNSService is one wireless-debugging endpoint advertised by a phone over
// mDNS (_adb-tls-connect._tcp or _adb-tls-pairing._tcp).
type MDNSService struct {
	Name    string `json:"name,omitempty"`
	Type    string `json:"type,omitempty"`
	Address string `json:"address"` // host:port
}

// MDNSResult is the answer to Op=mdns (host-side `adb mdns services`).
type MDNSResult struct {
	Result
	Services []MDNSService `json:"services,omitempty"`
}
