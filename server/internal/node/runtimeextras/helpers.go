package runtimeextras

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// MergeUniqueStrings returns the non-empty unique entries of a followed by b,
// preserving first-seen order.
func MergeUniqueStrings(a, b []string) []string {
	out := make([]string, 0, len(a)+len(b))
	seen := make(map[string]struct{}, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, s := range list {
			if s == "" {
				continue
			}
			if _, ok := seen[s]; ok {
				continue
			}
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

// IsOutdatedExternalAgy reports whether an external agy companion's hash
// differs from the node's built-in companion package hash (empty hash identifies
// a legacy external companion).
func IsOutdatedExternalAgy(companionHash, builtinHash string) bool {
	return builtinHash != "" && companionHash != builtinHash
}

// CanSelfUpdateExternalAgy reports whether an external agy companion advertised
// targetPkg with a differing non-empty hash so packageOffer can converge it.
func CanSelfUpdateExternalAgy(pkgName, pkgHash, builtinHash, targetPkg string) bool {
	if builtinHash == "" || pkgName == "" {
		return false
	}
	if !runtimepkg.NameRe.MatchString(pkgName) {
		return false
	}
	if compat.RuntimePackage(pkgName) != targetPkg {
		return false
	}
	return pkgHash != "" && pkgHash != builtinHash
}

// CancelsQueuedModel reports whether a session.modes request drops the session's queued model change
// ({"cancel_queued_model": true}, docs/protocol/protocol.md "Queuing a model change"), for a runtime that queues its own.
func CancelsQueuedModel(params json.RawMessage) bool {
	var p struct {
		Cancel bool `json:"cancel_queued_model"`
	}
	return json.Unmarshal(params, &p) == nil && p.Cancel
}

// RuntimeModesResult builds the node's session.modes reply for a runtime call,
// preserving fields returned by the runtime and adding applied/changed metadata
// so callers see the effective mode rather than an empty {"ok":true}.
func RuntimeModesResult(out json.RawMessage, requestedMode, resolvedMode string) map[string]any {
	reply := map[string]any{}
	if len(out) > 0 {
		_ = json.Unmarshal(out, &reply)
	}
	reply["ok"] = true
	effectiveMode := strings.TrimSpace(resolvedMode)
	if effectiveMode == "" {
		effectiveMode = strings.TrimSpace(requestedMode)
	}
	if effectiveMode != "" {
		reply["permission_mode"] = effectiveMode
		if _, has := reply["applied"]; !has {
			reply["applied"] = "now"
		}
		if _, has := reply["changed"]; !has {
			reply["changed"] = true
		}
	}
	return reply
}

// RuntimeStartTimeoutMS returns the remaining context deadline in milliseconds (>= 1)
// so a runtime can bound pre-spawn waits and abort in-flight session creation.
func RuntimeStartTimeoutMS(ctx context.Context) int64 {
	deadline, ok := ctx.Deadline()
	if !ok {
		return 0
	}
	ms := time.Until(deadline).Milliseconds()
	if ms < 1 {
		return 1
	}
	return ms
}

// IsAgyAutoModeUnavailableErr reports whether an Antigravity runtime rejected
// permission_mode=auto because OS sandboxing or auto mode is unavailable.
func IsAgyAutoModeUnavailableErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "auto mode") &&
		(strings.Contains(msg, "not available") || strings.Contains(msg, "unavailable") || strings.Contains(msg, "unsupported") || strings.Contains(msg, "sandbox"))
}

// IsRuntimeAutoModeUnavailableErr reports whether a runtime rejected
// permission_mode=auto because auto mode is unsupported or unavailable.
func IsRuntimeAutoModeUnavailableErr(agent, cursorAgent string, err error) bool {
	if IsAgyAutoModeUnavailableErr(err) {
		return true
	}
	if err == nil || agent != cursorAgent {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "unsupported permission mode: auto")
}

// PkgHash formats a package hash prefix for logging ("none" when empty).
func PkgHash(hash string) string {
	if len(hash) > 12 {
		return hash[:12]
	}
	if hash == "" {
		return "none"
	}
	return hash
}

// EncodePackageFiles converts runtime package files to base64 wire entries.
func EncodePackageFiles(files []runtimepkg.File) []map[string]string {
	out := make([]map[string]string, len(files))
	for i, f := range files {
		out[i] = map[string]string{"path": f.Path, "data": base64.StdEncoding.EncodeToString(f.Data)}
	}
	return out
}

// HasPathOrCommandInput reports whether raw tool input is malformed or carries
// any path-like or command-like field, checked case-insensitively across nested
// JSON objects, causing unrecognized tools to fail closed.
func HasPathOrCommandInput(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return false
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return true
	}
	return valueHasPathOrCommandKey(v, 0)
}

func valueHasPathOrCommandKey(v any, depth int) bool {
	if depth > 8 {
		return true
	}
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			switch strings.ReplaceAll(strings.ToLower(k), "_", "") {
			case "filepath", "path", "targetfile", "absolutepath", "directorypath", "searchpath",
				"notebookpath", "source", "destination", "target",
				"command", "commandline", "cmd", "script":
				return true
			}
			if valueHasPathOrCommandKey(val, depth+1) {
				return true
			}
		}
	case []any:
		for _, item := range x {
			if valueHasPathOrCommandKey(item, depth+1) {
				return true
			}
		}
	}
	return false
}
