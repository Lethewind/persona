package readonlycmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/shellread"
)

// SafeWorkspaceWrite runs on the executing computer. It never contributes
// to Safe, which grants no file output even for a workspace inspection.
func SafeWorkspaceWrite(raw json.RawMessage, cwd string) bool {
	words, target, ok := outputQuery(raw)
	if !ok || !workspaceFile(target, cwd) {
		return false
	}
	physical, ok := localScope(cwd)
	if !ok {
		return false
	}
	physical.strictWorkspace = true
	lexical := scope{rootHint: cwd}
	return lexical.safeReadonlySegment(words, cwd) && physical.safeReadonlySegment(words, physical.root)
}

// WorkspaceRead runs on the executing computer: every path the inspection
// names, loop operands included, must stay in cwd once links resolve.
func WorkspaceRead(raw json.RawMessage, cwd string) bool {
	physical, ok := localScope(cwd)
	if !ok {
		return false
	}
	physical.strictWorkspace = true
	return physical.evaluatePaths(raw, physical.root, nil, func(file string) bool { return workspaceFile(file, cwd) }).Allowed
}

func outputQuery(raw json.RawMessage) ([]string, string, bool) {
	value, ok := shellread.InputCommand(raw, false)
	var line string
	if !ok || json.Unmarshal(value, &line) != nil {
		return nil, "", false
	}
	words, target, ok := shellread.OutputQuery(line)
	if !ok {
		return nil, "", false
	}
	switch words[0] {
	case "cat", "jq", "wc", "grep", "rg", "head", "tail", "stat", "pwd", "ls", "git":
		return words, target, true
	}
	return nil, "", false
}

// WorkspaceShape rechecks the request without resolving a remote filesystem.
func WorkspaceShape(tool string, raw json.RawMessage, cwd string) bool {
	win := hasWindowsDrivePrefix(cwd)
	if win {
		cwd = normalizeReadonlySlash(cwd)
	}
	var target string
	var ok bool
	if tool == "Bash" {
		var words []string
		words, target, ok = outputQuery(raw)
		lexical := scope{rootHint: cwd}
		if !ok || !lexical.safeReadonlySegment(words, cwd) {
			return false
		}
	} else {
		target, ok = nativeTarget(tool, raw)
	}
	if win {
		target = normalizeReadonlySlash(target)
	}
	if cwd != "/" && strings.HasPrefix(target, strings.TrimSuffix(cwd, "/")+"/") {
		target = target[len(strings.TrimSuffix(cwd, "/"))+1:]
	}
	return ok && safeRelativeFile(target)
}

// WorkspaceTool verifies only the native tools with one unambiguous path.
func WorkspaceTool(tool string, raw json.RawMessage, cwd string) bool {
	if tool == "Bash" {
		return SafeWorkspaceWrite(raw, cwd)
	}
	target, ok := nativeTarget(tool, raw)
	return ok && workspaceFile(target, cwd)
}

func nativeTarget(tool string, raw json.RawMessage) (string, bool) {
	key := "file_path"
	switch tool {
	case "Edit", "Write", "MultiEdit":
	case "NotebookEdit":
		key = "notebook_path"
	default:
		return "", false
	}
	if !json.Valid(raw) {
		return "", false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return "", false
	}
	var target string
	found := false
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return "", false
		}
		name, ok := k.(string)
		if !ok {
			return "", false
		}
		switch strings.ToLower(name) {
		case "file_path", "notebook_path", "path", "cwd":
			if name != key || found || d.Decode(&target) != nil {
				return "", false
			}
			found = true
		default:
			if d.Decode(new(json.RawMessage)) != nil {
				return "", false
			}
		}
	}
	return target, found
}

// Reject aliases even when they currently resolve inside the workspace.
// A missing leaf is allowed only beneath an existing directory.
func workspaceFile(name, cwd string) bool {
	cwd = filepath.FromSlash(cwd)
	name = filepath.FromSlash(name)
	if !filepath.IsAbs(cwd) || cwd != filepath.Clean(cwd) || filepath.Dir(cwd) == cwd || name != filepath.Clean(name) || isUnsafeCrossOSOrUNCPath(name) || isUnsafeCrossOSOrUNCPath(cwd) {
		return false
	}
	if volume := filepath.VolumeName(name); volume != "" && (!hasWindowsDrivePrefix(volume) || !filepath.IsAbs(name)) {
		return false
	}
	root, err := filepath.EvalSymlinks(cwd)
	policy := scope{root: root}
	if err != nil || protected(policy.mask(root)) || protected(scope{rootHint: cwd}.mask(cwd)) || filepath.Dir(root) == root {
		return false
	}
	rel := name
	if filepath.IsAbs(name) {
		rel, err = filepath.Rel(cwd, name)
		if err != nil {
			return false
		}
	}
	if !safeRelativeFile(filepath.ToSlash(rel)) {
		return false
	}
	target := filepath.Join(root, rel)
	parent, err := filepath.EvalSymlinks(filepath.Dir(target))
	if err != nil || parent != filepath.Dir(target) || protected(policy.mask(target)) {
		return false
	}
	info, err := os.Lstat(target)
	return os.IsNotExist(err) || err == nil && info.Mode().IsRegular() && singleLink(target, info)
}

func safeRelativeFile(rel string) bool {
	if rel == "" || strings.TrimSpace(rel) != rel || strings.ContainsAny(rel, "\x00\r\n\\:") || !filepath.IsLocal(rel) || readonlyGuardedDir(rel) {
		return false
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") || strings.EqualFold(part, "CLAUDE.md") || strings.EqualFold(part, "AGENTS.md") || strings.EqualFold(part, "SPACE.md") {
			return false
		}
	}
	return true
}
