package main

// tool descriptor shape used by tools.list/actions.list.
type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

const pathProp = "path"

func pathSchema(desc string) map[string]any {
	return map[string]any{
		"type":        "string",
		"minLength":   1,
		"maxLength":   4096,
		"description": desc,
	}
}

// readTools are exposed without an approval card.
var readTools = []tool{
	{
		Name:        "personaalipan_doctor",
		Description: "Health and login state of the native official web/Open Platform backends: web login, Open Platform app credentials and OAuth state. Read-only.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	},
	{
		Name:        "personaalipan_login_start",
		Description: "Start the official web-protocol QR login (passport direct, one App scan): creates a QR PNG under the extension data dir and returns its path. Then poll login_poll. Does not block.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	},
	{
		Name:        "personaalipan_login_poll",
		Description: "Poll the in-flight web QR login status (waiting_scan/scanned/success/expired/canceled). On confirmation the official token is stored 0600. Read-only.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"timeout_seconds": map[string]any{"type": "integer", "minimum": 1, "maximum": 60, "description": "Optional bounded wait for the CLI to finish token exchange."},
			},
		},
	},
	{
		Name:        "personaalipan_open_login_start",
		Description: "Start formal Aliyun Drive Open Platform OAuth (PKCE QR) authorization using the configured alipan_app_id secret. Returns a QR PNG path; poll open_login_poll. Needed to create private permanent shares via openFile/createShare. Read-only.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	},
	{
		Name:        "personaalipan_open_login_poll",
		Description: "Poll the Open Platform OAuth QR status and exchange the auth code for tokens on success. Read-only.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"timeout_seconds": map[string]any{"type": "integer", "minimum": 1, "maximum": 60},
			},
		},
	},
	{
		Name:        "personaalipan_whoami",
		Description: "Return the active Alipan account nickname and user id. Read-only.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	},
	{
		Name:        "personaalipan_ls",
		Description: "List a remote Alipan directory (default root /) with parsed name/type/size/modified. Read-only.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				pathProp: pathSchema("Remote directory path, e.g. /persona-alipan-测试. Defaults to /."),
				"detail": map[string]any{
					"type": "boolean", "default": false,
					"description": "Use the verbose table (file id, raw size, SHA1).",
				},
			},
		},
	},
	{
		Name:        "personaalipan_share_list",
		Description: "List existing shares via the native /adrive/v3/share_link/list endpoint. Returns URL, name, expiration and status; the extraction code is included only in this local result. Read-only.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	},
	{
		Name:        "personaalipan_audit",
		Description: "Read recent persona-alipan audit records (time, tool, target, confirmation, result, output hash). Tokens and share codes are never recorded. Local only.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 50},
			},
		},
	},
}

// actionTools are state-changing and go through the approval-card flow when
// require_confirmation is on.
var actionTools = []tool{
	{
		Name:        "personaalipan_mkdir",
		Description: "Create a remote directory via the official web API (idempotent multi-level path). Write action; no deletion in v1.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{pathProp},
			"properties": map[string]any{
				pathProp: pathSchema("Full remote directory path to create, e.g. /persona-alipan-测试/sub."),
			},
		},
	},
	{
		Name:        "personaalipan_upload",
		Description: "Recursively upload a local file or folder to a remote directory with chunked parts and rapid-upload pre-check. Reports local vs uploaded file count and bytes. Server auto-rename never overwrites. Write action.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"local_path", "remote_dir"},
			"properties": map[string]any{
				"local_path": map[string]any{
					"type": "string", "minLength": 1, "maxLength": 4096,
					"description": "Absolute local file or directory path on the hub machine.",
				},
				"remote_dir":      pathSchema("Existing remote target directory, e.g. /persona-alipan-测试."),
				"timeout_seconds": map[string]any{"type": "integer", "minimum": 60, "maximum": 3600},
			},
		},
	},
	{
		Name:        "personaalipan_share_create",
		Description: "Create a private permanent share with a 4-char extraction code. Uses the formal Open Platform route when alipan_app_id secret + open-platform OAuth are configured; otherwise the web route, which some accounts are gated from with share_client_gate. Returns URL and code; the code is not written to the audit log.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"path"},
			"properties": map[string]any{
				"path": pathSchema("Remote folder or file path to share. Folders are recommended."),
				"password": map[string]any{
					"type": "string", "minLength": 4, "maxLength": 4,
					"pattern":     "[A-Za-z0-9]{4}",
					"description": "Optional 4-char custom extraction code; omit to generate a random one.",
				},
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
