package runtimereg

import (
	"encoding/json"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// MaxLastText bounds a runtime row's last_text preview runes.
const MaxLastText = 200

// ForkDenied extracts session ids whose runtime row explicitly set
// capabilities.fork=false.
func ForkDenied(raw json.RawMessage) map[string]bool {
	var snap struct {
		Sessions []struct {
			ID           string `json:"session_id"`
			Capabilities *struct {
				Fork *bool `json:"fork"`
			} `json:"capabilities"`
		} `json:"sessions"`
	}
	if json.Unmarshal(raw, &snap) != nil {
		return nil
	}
	var denied map[string]bool
	seen := make(map[string]bool, len(snap.Sessions))
	for _, row := range snap.Sessions {
		if seen[row.ID] {
			continue
		}
		seen[row.ID] = true
		if row.Capabilities != nil && row.Capabilities.Fork != nil && !*row.Capabilities.Fork {
			if denied == nil {
				denied = map[string]bool{}
			}
			denied[row.ID] = true
		}
	}
	return denied
}

// Modes reports whether a runtime row advertises mode chips: the runtime
// declared caps.modes, the row is not a subagent's, and its agent takes Claude
// Code's modes (claude or the runtime's own agy).
func Modes(declared bool, rt, rtAgent string, s proto.Session, subagentSep string, paseoRuntimeID string) bool {
	own := (s.Agent == rt || (rtAgent != "" && s.Agent == rtAgent)) && rt != paseoRuntimeID
	return declared && !strings.Contains(s.SessionID, subagentSep) && (s.Agent == "claude" || own)
}

// LastText bounds a runtime row's last_text, the preview: a runtime may report
// the whole reply there. The question a long reply ends with is read off the
// whole first by the caller (the manager decorates awaits).
func LastText(s *proto.Session, snippet func(string) string, askOf func(string) string) {
	if utf8.RuneCountInString(s.LastText) <= MaxLastText {
		return
	}
	if !s.AsksRead && s.Asks == "" {
		s.Asks, s.AsksRead = askOf(s.LastText), true
	}
	s.LastText = snippet(s.LastText)
}

// IsKnownUnscopedAlwaysTool reports tool names that never need a path scope
// (host built-ins and MCP tools).
func IsKnownUnscopedAlwaysTool(toolName string) bool {
	if strings.HasPrefix(toolName, "mcp__") {
		return true
	}
	switch toolName {
	case "WebSearch", "WebFetch", "Grep", "Glob", "Agent":
		return true
	}
	return false
}

// IsWindowsDriveOrUNC reports a Windows drive path or UNC prefix.
func IsWindowsDriveOrUNC(p string) bool {
	if len(p) >= 3 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		return true
	}
	return strings.HasPrefix(p, `\\`)
}

// FileRuleScope extracts the directory rule ("//abs/dir/**") for a runtime file
// tool call. It returns "" for missing, relative, traversal (".."),
// trailing-separator, bare-home, truncated, root, space-targeted, or
// symlink-escaping paths. The FS probes (Lstat/realpath) are injected so the
// core stays testable and the node keeps its real filesystem adapters.
func FileRuleScope(input json.RawMessage, home string, truncated func(string) bool, lstat func(string) (isSymlinkOrDir bool, ok bool), realPath func(string) string) string {
	var a struct {
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
	}
	if json.Unmarshal(input, &a) != nil {
		return ""
	}
	p := strings.TrimSpace(a.FilePath)
	if p == "" {
		p = strings.TrimSpace(a.NotebookPath)
	}
	if p == "" || truncated(p) {
		return ""
	}
	p = proto.ExpandHome(p, home)
	if p == "." || strings.HasSuffix(p, "/") || strings.HasSuffix(p, `\`) {
		return ""
	}
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == "." || seg == ".." {
			return ""
		}
	}
	winPath := IsWindowsDriveOrUNC(p)
	if !winPath && !filepath.IsAbs(p) {
		return ""
	}
	cleanHome := ""
	if home != "" {
		cleanHome = filepath.Clean(home)
	}
	if winPath {
		slash := strings.ReplaceAll(p, `\`, "/")
		if strings.HasPrefix(slash, "//") {
			parts := strings.Split(strings.TrimPrefix(slash, "//"), "/")
			// //server/share/dir/file requires at least 4 segments; //server/share/file's parent is the share root.
			if len(parts) < 4 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
				return ""
			}
		}
		dir := path.Dir(slash)
		if len(dir) <= 3 && strings.HasSuffix(strings.TrimSuffix(dir, "/"), ":") {
			return ""
		}
		if dir == "." || dir == "/" || path.Dir(dir) == dir {
			return ""
		}
		if cleanHome != "" {
			homeSlash := strings.TrimSuffix(strings.ReplaceAll(cleanHome, `\`, "/"), "/")
			if strings.EqualFold(strings.TrimSuffix(slash, "/"), homeSlash) || strings.EqualFold(strings.TrimSuffix(dir, "/"), homeSlash) {
				return ""
			}
		}
		if identity.InSpace(slash) || identity.InSpace(dir) {
			return ""
		}
		// On non-Windows hosts return the lexically validated Windows directory
		// key; on Windows fall through to the native Lstat/realpath checks.
		if runtime.GOOS != "windows" {
			if !strings.HasPrefix(dir, "/") {
				dir = "/" + dir
			}
			trimmed := strings.TrimSuffix(dir, "/")
			if trimmed == "" {
				return ""
			}
			return "/" + trimmed + "/**"
		}
	}
	cleanP := filepath.Clean(p)
	dir := filepath.Dir(cleanP)
	if filepath.Dir(dir) == dir {
		return ""
	}
	samePath := func(a, b string) bool {
		if runtime.GOOS == "windows" {
			return strings.EqualFold(a, b)
		}
		return a == b
	}
	if cleanHome != "" && (samePath(cleanP, cleanHome) || samePath(dir, cleanHome)) {
		return ""
	}
	if symOrDir, ok := lstat(cleanP); ok && symOrDir {
		return ""
	}
	realP := realPath(cleanP)
	realDir := realPath(dir)
	if !samePath(filepath.Dir(realP), realDir) || samePath(filepath.Dir(realDir), realDir) {
		return ""
	}
	if cleanHome != "" && samePath(realDir, realPath(cleanHome)) {
		return ""
	}
	if identity.InSpace(cleanP) || identity.InSpace(dir) || identity.InSpace(realP) || identity.InSpace(realDir) {
		return ""
	}
	slashDir := filepath.ToSlash(dir)
	if !strings.HasPrefix(slashDir, "/") {
		slashDir = "/" + slashDir
	}
	trimmed := strings.TrimSuffix(slashDir, "/")
	if trimmed == "" {
		return ""
	}
	return "/" + trimmed + "/**"
}
