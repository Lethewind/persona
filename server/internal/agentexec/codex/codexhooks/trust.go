package codexhooks

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/localpath"
)

// HooksListError is one path/message load error from a hooks/list entry. Its
// fields are unexported so the library record adds no exported-field ratchet.
type HooksListError struct {
	path    string
	message string
}

// Path returns the error's file path.
func (e HooksListError) Path() string { return e.path }

// Message returns the error message.
func (e HooksListError) Message() string { return e.message }

// HooksListEntry is one entry of Codex 0.172's hooks/list "data": cwd, command
// metadata, and path/message errors/warnings. Fields are unexported; the private
// wire DTO in UnmarshalJSON preserves the decoding of the raw hooks/list shape.
type HooksListEntry struct {
	cwd      string
	hooks    []json.RawMessage
	errors   []HooksListError
	warnings []string
}

// Cwd returns the entry's working directory.
func (e HooksListEntry) Cwd() string { return e.cwd }

// Hooks returns the raw hook command records.
func (e HooksListEntry) Hooks() []json.RawMessage { return e.hooks }

// Errors returns the load errors.
func (e HooksListEntry) Errors() []HooksListError { return e.errors }

// Warnings returns the load warnings.
func (e HooksListEntry) Warnings() []string { return e.warnings }

// UnmarshalJSON decodes the hooks/list entry into private fields.
func (e *HooksListEntry) UnmarshalJSON(data []byte) error {
	var wire struct {
		Cwd    string            `json:"cwd"`
		Hooks  []json.RawMessage `json:"hooks"`
		Errors []struct {
			Path    string
			Message string
		} `json:"errors"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	e.cwd, e.hooks, e.warnings = wire.Cwd, wire.Hooks, wire.Warnings
	e.errors = make([]HooksListError, len(wire.Errors))
	for i, err := range wire.Errors {
		e.errors[i] = HooksListError{path: err.Path, message: err.Message}
	}
	return nil
}

// realPath resolves symlinks as far as they exist, matching the node package's
// realPath (a nil codexListPass evaluates via filepath.EvalSymlinks).
func realPath(p string) string {
	return localpath.ResolveExisting(p, filepath.EvalSymlinks)
}

// TrustIssues returns the doctor findings for the hooks/list entries of one
// Codex home. installed says Persona's hooks.json was present and validated.
func TrustIssues(entries []HooksListEntry, home string, lang i18n.Lang, installed bool) []string {
	var issues []string
	found := false
	path := filepath.Join(home, "hooks.json")
	for _, entry := range entries {
		persona := false
		for _, raw := range entry.hooks {
			if !IsPersonaHook(raw) {
				continue
			}
			persona, found = true, true
			var hook struct {
				EventName, TrustStatus, HandlerType string
				Async, Enabled                      bool
				TimeoutSec                          int
			}
			_ = json.Unmarshal(raw, &hook)
			if hook.TrustStatus != "trusted" && hook.TrustStatus != "managed" {
				issues = append(issues, i18n.T(lang, "node-doctor.codex_hooks_trust", i18n.Args{"path": path, "status": hook.TrustStatus}))
			}
			if !hook.Enabled || !hook.Async || hook.HandlerType != "command" || hook.TimeoutSec <= 0 || hook.TimeoutSec > 5 ||
				strings.EqualFold(hook.EventName, "PermissionRequest") {
				issues = append(issues, i18n.T(lang, "node-doctor.codex_hooks_unsafe", i18n.Args{"path": path}))
			}
		}
		for _, err := range entry.errors {
			errorPath := err.path
			if !filepath.IsAbs(errorPath) {
				errorPath = filepath.Join(home, errorPath)
			}
			if realPath(errorPath) == realPath(path) || err.path == "" && persona {
				issues = append(issues, i18n.T(lang, "node-doctor.codex_hooks_load_error", i18n.Args{"path": path}))
			}
		}
		if persona && len(entry.warnings) > 0 {
			issues = append(issues, i18n.T(lang, "node-doctor.codex_hooks_load_error", i18n.Args{"path": path}))
		}
	}
	if installed && !found {
		issues = append(issues, i18n.T(lang, "node-doctor.codex_hooks_not_loaded", i18n.Args{"path": path}))
	}
	return issues
}

// IsClaudeCodexInit reports whether raw Codex app-server initialize metadata
// identifies the claude-codex adapter answering expectedClient/expectedVersion
// rather than native Codex:
//
//	<client>/<compatVersion> (<platformOs>; <cpu>) claude-codex (<client>; <clientVersion>)
//
// Accepting json.RawMessage keeps non-string or malformed wire fields from
// breaking initialize decoding while failing closed to native hook checks.
// Native Codex places the terminal name (which can come from TERM_PROGRAM or
// TERM) in the originator slot, formats its platform OS with os_info (for
// example "Mac OS 27.2.1", "Ubuntu 24.04", or "Windows 11") rather than
// claude-codex's bare lowercase platformOs ("macos", "linux", "windows"), and
// emits "arm64" on Apple Silicon where claude-codex maps arm64 to "aarch64".
// Requiring the exact adapter grammar, echoed client identity, balanced
// parentheses, and claude-codex's platform format prevents native Codex (even
// when TERM or TERM_PROGRAM is "claude-codex") and malformed strings from
// matching.
func IsClaudeCodexInit(rawUserAgent, rawPlatformOs json.RawMessage, expectedClient, expectedVersion string) bool {
	wantClient := strings.TrimSpace(expectedClient)
	if wantClient == "" || len(rawUserAgent) == 0 {
		return false
	}
	wantVersion := strings.TrimSpace(expectedVersion)
	if wantVersion == "" {
		// claude-codex substitutes "unknown" when clientInfo.version is empty.
		wantVersion = "unknown"
	}
	var userAgent string
	if json.Unmarshal(rawUserAgent, &userAgent) != nil || userAgent == "" {
		return false
	}
	var platformOs string
	hasPlatformOs := false
	if trimmed := bytes.TrimSpace(rawPlatformOs); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if json.Unmarshal(trimmed, &platformOs) != nil || platformOs == "" {
			return false
		}
		hasPlatformOs = true
	}
	for i := 0; i < len(userAgent); i++ {
		if userAgent[i] < 0x20 || userAgent[i] == 0x7f {
			return false
		}
	}
	prefix, rest, ok := strings.Cut(userAgent, " (")
	if !ok {
		return false
	}
	clientName, compatVersion, ok := strings.Cut(prefix, "/")
	if !ok || clientName != wantClient || !isUAToken(clientName) || !isUAToken(compatVersion) {
		return false
	}
	platformPart, clientGroup, ok := strings.Cut(rest, ") claude-codex (")
	if !ok || strings.ContainsAny(platformPart, "()") {
		return false
	}
	osName, cpu, ok := strings.Cut(platformPart, "; ")
	if !ok || !isLowerASCIIAlpha(osName) || !isClaudeCodexCPU(cpu) {
		return false
	}
	if hasPlatformOs && osName != platformOs {
		return false
	}
	if !balancedClientGroup(clientGroup) {
		return false
	}
	trailingClient, clientVersion, ok := strings.Cut(clientGroup[:len(clientGroup)-1], "; ")
	if !ok || trailingClient != wantClient || clientVersion != wantVersion {
		return false
	}
	return true
}

func isUAToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c == '(' || c == ')' || c == '/' || c == ';' || c == 0x7f {
			return false
		}
	}
	return true
}

func isLowerASCIIAlpha(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 'a' || s[i] > 'z' {
			return false
		}
	}
	return true
}

func isClaudeCodexCPU(s string) bool {
	if s == "" || s == "arm64" || s == "x64" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

// balancedClientGroup checks that clientGroup closes the single '(' opened
// before it on its final byte, allowing nested balanced parentheses inside
// clientVersion (for example "persona; 1.0 (dev)").
func balancedClientGroup(clientGroup string) bool {
	if clientGroup == "" {
		return false
	}
	depth := 1
	for i := 0; i < len(clientGroup); i++ {
		switch clientGroup[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 || (depth == 0 && i != len(clientGroup)-1) {
				return false
			}
		}
	}
	return depth == 0
}
