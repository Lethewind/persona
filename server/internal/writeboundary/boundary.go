// Package writeboundary checks the main assistant's local write requests against the delegated-work boundary.
//
//persona:layer application
package writeboundary

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
)

const (
	ModeOff     = "off"
	ModeConfirm = "confirm"
	ModeEnforce = "enforce"
)

type Action = uint8

const (
	// Pass leaves the tool to the existing permission policy.
	Pass Action = iota
	// Allow recognizes a write whose targets are all inside the assistant's writable roots.
	Allow
	Confirm
	Deny
)

type Decision struct {
	action Action
	kind   string
	target string
	reason string
}

func (d Decision) Action() Action { return d.action }
func (d Decision) Kind() string   { return d.kind }
func (d Decision) Target() string { return d.target }
func (d Decision) Reason() string { return d.reason }

// AsDenied converts a decision that cannot be shown as a confirmation into a refusal.
func (d Decision) AsDenied() Decision {
	d.action = Deny
	return d
}

// WithReason is d with another reason for the model, for a caller that knows better why the boundary refuses.
func (d Decision) WithReason(reason string) Decision {
	d.reason = reason
	return d
}

type Boundary struct {
	mode       string
	home       string
	roots      []string
	osConfined bool
}

func New(mode, home string, writableRoots []string) Boundary {
	if mode == "" || mode == ModeOff {
		return Boundary{}
	}
	return Boundary{mode: mode, home: home, roots: CanonicalRoots(home, writableRoots)}
}

// WithOSConfinement marks whether the caller runs under a verified OS write sandbox.
func (b Boundary) WithOSConfinement(confined bool) Boundary {
	if b.active() {
		b.osConfined = confined && ossandbox.Supported()
	}
	return b
}

func (b Boundary) active() bool { return b.mode != "" && b.mode != ModeOff }

func (b Boundary) violation(kind, target string) Decision {
	switch {
	case target == "":
		target = "an unspecified write target"
	case len(target) > 256:
		target = strings.ToValidUTF8(target[:256], "") + "…"
	}
	action := Deny
	if b.mode == ModeConfirm {
		action = Confirm
	}
	const guide = "Use agent_send to ask an existing Agent or task_plan to delegate the work."
	return Decision{action: action, kind: kind, target: target,
		reason: fmt.Sprintf("The main conversation cannot perform this local operation (%s: %q). %s", kind, target, guide)}
}

// ToolKind recognizes native shell and file-write tools. MCP tool names retain their
// namespace and stay under their own permission logic.
func ToolKind(name string) string {
	switch strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_") {
	case "bash", "powershell", "run_command", "execute_command", "exec_command", "shell", "send_command_input", "terminal":
		return "shell"
	case "edit", "write", "multiedit", "notebookedit", "edit_file", "write_file", "write_to_file", "replace_file_content", "multi_replace_file_content", "notebook_edit", "apply_patch":
		return "file"
	default:
		return ""
	}
}

// CheckTool evaluates file-write and shell inputs; shell tools pass only under verified OS confinement.
func (b Boundary) CheckTool(name, cwd string, raw json.RawMessage) Decision {
	if !b.active() {
		return Decision{}
	}
	if kind := ToolKind(name); kind == "shell" {
		if b.osConfined {
			return Decision{}
		}
		return b.violation("shell write boundary requires OS sandbox confinement", name)
	} else if kind != "file" {
		return Decision{}
	}
	var input map[string]json.RawMessage
	if json.Unmarshal(raw, &input) != nil {
		return b.violation("unverified file path", name)
	}
	var paths []string
	if !collectPaths(input, &paths, 0) {
		return b.violation("unverified file path", name)
	}
	return b.CheckPaths(cwd, paths)
}

func collectPaths(input map[string]json.RawMessage, paths *[]string, depth int) bool {
	if depth > 8 {
		return false
	}
	for _, field := range []string{"file_path", "filePath", "path", "notebook_path", "notebookPath", "absolute_path", "absolutePath", "AbsolutePath", "target_file", "targetFile", "TargetFile"} {
		if raw, ok := input[field]; ok {
			var path string
			if json.Unmarshal(raw, &path) != nil || path == "" {
				return false
			}
			*paths = append(*paths, path)
		}
	}
	for _, field := range []string{"paths", "files", "edits", "changes"} {
		if raw, ok := input[field]; ok {
			var entries []json.RawMessage
			if json.Unmarshal(raw, &entries) != nil {
				return false
			}
			for _, entry := range entries {
				var path string
				if json.Unmarshal(entry, &path) == nil && path != "" {
					*paths = append(*paths, path)
					continue
				}
				var object map[string]json.RawMessage
				if json.Unmarshal(entry, &object) != nil || !collectPaths(object, paths, depth+1) {
					return false
				}
			}
		}
	}
	return true
}

// CheckPaths is also used for Codex, which reports a list of paths separately from the approval request.
func (b Boundary) CheckPaths(cwd string, paths []string) Decision {
	if !b.active() {
		return Decision{}
	}
	if len(paths) == 0 {
		return b.violation("unverified file path", "")
	}
	for _, path := range paths {
		if _, ok := b.writablePath(cwd, path, false); !ok {
			d := b.violation("file write outside writable roots", path)
			return d.WithReason(b.outsideRootsReason(d.Reason()))
		}
	}
	return Decision{action: Allow}
}

// outsideRootsReason appends the writable roots to an outside-roots refusal so the model can move
// the write or delegate it instead of retrying the same path. The list is the same one
// writablePath checks against.
func (b Boundary) outsideRootsReason(reason string) string {
	if len(b.roots) == 0 {
		return reason
	}
	const maxRoots, maxRootLength = 8, 200
	var listed []string
	for _, root := range b.roots[:min(len(b.roots), maxRoots)] {
		if len(root) > maxRootLength {
			root = strings.ToValidUTF8(root[:maxRootLength], "") + "…"
		}
		listed = append(listed, root)
	}
	more := ""
	if len(b.roots) > maxRoots {
		more = fmt.Sprintf(" and %d more", len(b.roots)-maxRoots)
	}
	return fmt.Sprintf("%s Writable directories: %s%s.", reason, strings.Join(listed, ", "), more)
}
