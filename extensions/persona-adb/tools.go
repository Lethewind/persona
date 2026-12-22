package main

// tool is the connector tool descriptor shape used by tools.list/actions.list.
// It mirrors wire.ConnectorTool: extra fields are not sent so older hubs do
// not reject the descriptor. High-risk folding for connector tools is handled
// by the hub's action/approval flow rather than an exposure field here.
type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

const serialProp = "serial"

func serialSchema(desc string) map[string]any {
	return map[string]any{
		"type":        "string",
		"minLength":   1,
		"maxLength":   128,
		"description": desc,
	}
}

// readTools are exposed without an approval card.
var readTools = []tool{
	{
		Name:        "personaadb_devices",
		Description: "List adb devices known to the configured LAN jump node: serial, state (device/unauthorized/offline), model and transport. Read-only.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	},
	{
		Name:        "personaadb_mdns",
		Description: "Discover wireless-debugging endpoints advertised by phones on the node's LAN via host-side `adb mdns services`. Read-only; returns host:port candidates without connecting. Use when adb devices is empty after the phone's port changed.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	},
	{
		Name:        "personaadb_doctor",
		Description: "Diagnose the ADB path: configured node reachable, adb binary present/version, paired devices and allow-list. Read-only.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	},
	{
		Name:        "personaadb_screenshot",
		Description: "Capture the phone screen via adb exec-out screencap -p and return the saved PNG path plus dimensions. Read-only.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				serialProp: serialSchema("Optional adb serial; omit when exactly one device is online."),
			},
		},
	},
	{
		Name:        "personaadb_ui_tree",
		Description: "Dump the Android view hierarchy (uiautomator dump + cat) as XML for element coordinates and labels. Read-only; on some ROMs this briefly rebinds accessibility.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				serialProp: serialSchema("Optional adb serial; omit for the single online device."),
			},
		},
	},
	{
		Name:        "personaadb_audit",
		Description: "Read recent persona-adb audit records (time, tool, serial, confirmation, result, output hash). Local only.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 50},
			},
		},
	},
}

// actionTools require the approval-card dance when require_confirmation is on.
var actionTools = []tool{
	{
		Name:        "personaadb_shell",
		Description: "Run one adb shell command on the phone through the LAN node. Pass the command tokens as argv (preferred) or a single command string for shell features. No command filtering; dangerous intent is confirmed separately. Timeout and output are bounded.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"command"},
			"properties": map[string]any{
				serialProp: serialSchema("Optional adb serial."),
				"command": map[string]any{
					"type": "string", "minLength": 1, "maxLength": 8192,
					"description": "The shell command line, e.g. 'input tap 540 1200' or 'pm list packages'.",
				},
				"argv": map[string]any{
					"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 64,
					"description": "Optional exact argv after 'adb shell'; safer than command for simple commands.",
				},
				"timeout_seconds": map[string]any{"type": "integer", "minimum": 1, "maximum": 300},
			},
		},
	},
	{
		Name:        "personaadb_tap",
		Description: "Tap a coordinate on the phone screen (adb shell input tap). Write action.",
		InputSchema: map[string]any{
			"type": "object", "required": []string{"x", "y"},
			"properties": map[string]any{
				serialProp: serialSchema("Optional adb serial."),
				"x":        map[string]any{"type": "integer", "minimum": 0, "maximum": 100000},
				"y":        map[string]any{"type": "integer", "minimum": 0, "maximum": 100000},
			},
		},
	},
	{
		Name:        "personaadb_swipe",
		Description: "Swipe between two coordinates (adb shell input swipe). Write action.",
		InputSchema: map[string]any{
			"type": "object", "required": []string{"x1", "y1", "x2", "y2"},
			"properties": map[string]any{
				serialProp:    serialSchema("Optional adb serial."),
				"x1":          map[string]any{"type": "integer", "minimum": 0},
				"y1":          map[string]any{"type": "integer", "minimum": 0},
				"x2":          map[string]any{"type": "integer", "minimum": 0},
				"y2":          map[string]any{"type": "integer", "minimum": 0},
				"duration_ms": map[string]any{"type": "integer", "minimum": 1, "maximum": 10000, "default": 300},
			},
		},
	},
	{
		Name:        "personaadb_key",
		Description: "Send one Android keyevent code, e.g. 4 BACK, 66 ENTER, 279 PASTE (279 is a no-op on some custom fields). Write action.",
		InputSchema: map[string]any{
			"type": "object", "required": []string{"key_code"},
			"properties": map[string]any{
				serialProp: serialSchema("Optional adb serial."),
				"key_code": map[string]any{"type": "integer", "minimum": 0, "maximum": 10000},
			},
		},
	},
	{
		Name:        "personaadb_text",
		Description: "Type UTF-8 text into the field at x,y using the verified path: write phone clipboard, long-press the field, locate and tap the system Paste menu from the UI tree, with keyevent/ADBKeyboard fallbacks. Returns the path used and step trace. Write action.",
		InputSchema: map[string]any{
			"type": "object", "required": []string{"text", "x", "y"},
			"properties": map[string]any{
				serialProp:           serialSchema("Optional adb serial."),
				"text":               map[string]any{"type": "string", "minLength": 1, "maxLength": 20000},
				"x":                  map[string]any{"type": "integer", "minimum": 0},
				"y":                  map[string]any{"type": "integer", "minimum": 0},
				"long_press_ms":      map[string]any{"type": "integer", "minimum": 500, "maximum": 3000},
				"try_key279_first":   map[string]any{"type": "boolean", "default": false},
				"use_adbkeyboard":    map[string]any{"type": "boolean", "default": true},
				"paste_x":            map[string]any{"type": "integer", "minimum": 0, "description": "Optional screenshot-derived X center of the Paste item when the ROM floating menu is invisible to uiautomator."},
				"paste_y":            map[string]any{"type": "integer", "minimum": 0, "description": "Optional screenshot-derived Y center of the Paste item."},
				"clipboard_external": map[string]any{"type": "boolean", "default": false, "description": "Set true when the clipboard was already written through another channel; skips cmd clipboard set, which returns 'No shell command implementation' on some HyperOS builds."},
			},
		},
	},
	{
		Name:        "personaadb_install",
		Description: "Install an APK that already exists on the jump node's filesystem (adb install -r optional). High-risk: confirmation always required unless the owner disabled cards.",
		InputSchema: map[string]any{
			"type": "object", "required": []string{"path"},
			"properties": map[string]any{
				serialProp:  serialSchema("Optional adb serial."),
				"path":      map[string]any{"type": "string", "minLength": 1, "maxLength": 4096, "description": "Absolute APK path on the configured node machine."},
				"reinstall": map[string]any{"type": "boolean", "default": true},
			},
		},
	},
	{
		Name:        "personaadb_connect",
		Description: "Connect to a wireless debugging endpoint on the node (adb connect host:port). Use after the phone's wireless-debugging port changes; pairing is done once by the owner with adb pair on the node. Write/state-changing action.",
		InputSchema: map[string]any{
			"type": "object", "required": []string{"address"},
			"properties": map[string]any{
				"address": map[string]any{"type": "string", "minLength": 9, "maxLength": 128, "description": "host:port shown under the phone's Wireless debugging screen, e.g. 192.168.1.20:37123."},
			},
		},
	},
	{
		Name:        "personaadb_disconnect",
		Description: "Disconnect wireless adb endpoints on the node (adb disconnect) and release the device lease. Emergency stop for one device or all.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				serialProp: serialSchema("Optional serial; omit to disconnect all wireless endpoints."),
			},
		},
	},
}

func allTools() []tool {
	out := make([]tool, 0, len(readTools)+len(actionTools))
	out = append(out, readTools...)
	out = append(out, actionTools...)
	return out
}

func isWriteTool(name string) bool {
	for _, t := range actionTools {
		if t.Name == name {
			return true
		}
	}
	return false
}
