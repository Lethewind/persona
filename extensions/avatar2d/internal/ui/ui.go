// Package ui implements the pack management page and read-only assistant tools.
package ui

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// Doc is the JSON object shape used everywhere in this package.
type Doc = map[string]any

// ID is the ui contribution id ("contributes.ui[].id").
const ID = "packs"

// DocsURL is the owner guide linked from the page.
const DocsURL = "https://github.com/nwverse/persona-extensions/blob/main/docs/extensions/avatar2d.md"

// OpenH264Notice is Cisco's required attribution. It must stay byte-for-byte
// identical to codec.Notice; this package is stdlib-only so it cannot import
// internal/codec.
const OpenH264Notice = "OpenH264 Video Codec provided by Cisco Systems, Inc."

// openH264Version is the codec release the bundled downloader verifies. It is
// only used as a display fallback when Status does not report a version.
const openH264Version = "2.7.0"

const (
	warningsShown = 5
	mib           = 1024 * 1024
)

// Error is the protocol error answer: Code is the machine code the hub and the
// model branch on, Message is the (English for tool errors) sentence.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string {
	if e == nil {
		return "ui error"
	}
	return e.Message
}

// RequestError is returned by Backend.Request for a failed management call.
// Status is the HTTP status (0 when the socket could not be reached), Code the
// engine's "error" field (or http_<status>/unreachable) and Message the
// engine's plain sentence.
type RequestError struct {
	Status  int
	Code    string
	Message string
}

func (e *RequestError) Error() string {
	if e == nil {
		return "request error"
	}
	return e.Message
}

// Backend is what the page and tools read of the running extension.
type Backend interface {
	// Status returns the extension/supervisor status document.
	Status() Doc
	// Ready reports whether the management engine is serving a ready state.
	Ready() bool
	// Retry starts the OpenH264 preparation/install again.
	Retry()
	// Invalidate asks the hub to redraw the page after a state change.
	Invalidate()
	// Settings returns the parsed settings (pack_path, listen, quality, ...).
	Settings() Doc
	// Request performs one management API call against the engine.
	Request(method, path string, body Doc) (Doc, error)
}

// Handle dispatches the three protocol methods this package owns:
// ui.render, ui.action and mcp_tools.call. The returned value is the result
// object; a *Error carries the protocol error code and message.
func Handle(ext Backend, method string, params Doc) (any, error) {
	if params == nil {
		params = Doc{}
	}
	switch method {
	case "ui.render", "render":
		if err := checkContribution(params); err != nil {
			return nil, err
		}
		return Render(ext, params), nil
	case "ui.action", "action":
		if err := checkContribution(params); err != nil {
			return nil, err
		}
		return Action(ext, params), nil
	case "mcp_tools.call", "call":
		return CallTools(ext, params)
	case "mcp_tools.describe", "mcp_tools.do":
		return nil, &Error{Code: "no_contribution", Message: "avatar2d has no write tools"}
	default:
		return nil, &Error{Code: "unknown_method", Message: "unknown method " + method}
	}
}

func checkContribution(params Doc) error {
	// Python: (params.get("contribution") or ID) != ID.
	if raw := params["contribution"]; truthy(raw) {
		if got := asString(raw); got != ID {
			return &Error{Code: "no_contribution", Message: "no contribution " + got}
		}
	}
	return nil
}

// -- small value helpers, mirroring the Python coercions used by pages and tools

func asString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	case float64:
		// JSON numbers decode as float64; an integral value must not print
		// a trailing ".0" where Python's json gave an int.
		if t == math.Trunc(t) && math.Abs(t) < 1e15 {
			return fmt.Sprintf("%d", int64(t))
		}
		return fmt.Sprintf("%v", t)
	case int:
		return fmt.Sprintf("%d", t)
	case int64:
		return fmt.Sprintf("%d", t)
	default:
		return fmt.Sprint(t)
	}
}

// asFloat accepts every JSON-ish number except bool.
func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int8:
		return float64(n), true
	case int16:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint8:
		return float64(n), true
	case uint16:
		return float64(n), true
	case uint32:
		return float64(n), true
	case uint64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

// asInt returns the integer value of a number (integral floats accepted),
// never for bool.
func asInt(v any) (int, bool) {
	if _, ok := v.(bool); ok {
		return 0, false
	}
	f, ok := asFloat(v)
	if !ok {
		return 0, false
	}
	return int(f), true
}

// truthy mirrors Python truthiness for the "a or b" chains.
func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case float64:
		return t != 0
	case int:
		return t != 0
	case int64:
		return t != 0
	case []any:
		return len(t) > 0
	case Doc:
		return len(t) > 0
	default:
		f, ok := asFloat(v)
		if ok {
			return f != 0
		}
		return true
	}
}

// runeCut truncates to at most n Unicode code points (Python s[:n]).
func runeCut(s string, n int) string {
	if n < 0 {
		n = 0
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}

func shortID(packID string) string {
	sum := sha256.Sum256([]byte(packID))
	return hex.EncodeToString(sum[:])[:12]
}

// pyQuote replicates urllib.parse.quote(pack_id, safe=""): letters, digits
// and _.-~ stay; everything else is percent-encoded as UTF-8 bytes.
func pyQuote(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 128 && (('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z') ||
			('0' <= r && r <= '9') || r == '_' || r == '.' || r == '-' || r == '~') {
			b.WriteRune(r)
		} else {
			for _, c := range []byte(string(r)) {
				fmt.Fprintf(&b, "%%%02X", c)
			}
		}
	}
	return b.String()
}

// requestMessage extracts the engine's plain sentence from a Request error.
func requestMessage(err error) string {
	if err == nil {
		return ""
	}
	var re *RequestError
	if errors.As(err, &re) && re.Message != "" {
		return re.Message
	}
	var ue *Error
	if errors.As(err, &ue) && ue.Message != "" {
		return ue.Message
	}
	return err.Error()
}

func requestCode(err error) string {
	if err == nil {
		return ""
	}
	var re *RequestError
	if errors.As(err, &re) && re.Code != "" {
		return re.Code
	}
	var ue *Error
	if errors.As(err, &ue) && ue.Code != "" {
		return ue.Code
	}
	return "unreachable"
}

func requestStatus(err error) int {
	var re *RequestError
	if errors.As(err, &re) {
		return re.Status
	}
	return 0
}

// sortedKeys returns the sorted keys of a Doc (deterministic replacement for
// Python's insertion-ordered dict when the first map key is requested).
func sortedKeys(d Doc) []string {
	keys := make([]string, 0, len(d))
	for k := range d {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// codecDoc returns a nested OpenH264 status document under "openh264",
// accepting "codec" as an alias.
func codecDoc(st Doc) Doc {
	for _, k := range []string{"openh264", "codec"} {
		if d, ok := st[k].(Doc); ok {
			return d
		}
	}
	return nil
}

// codecInfo normalizes the OpenH264 status. It accepts the nested
// {"openh264": {...}} shape as well as the Go supervisor's flat shape
// (openh264_version plus state/phase; the error reason lives in "error").
func codecInfo(st Doc) Doc {
	if c := codecDoc(st); c != nil {
		return c
	}
	version := asString(st["openh264_version"])
	phase := asString(st["phase"])
	if version == "" && phase != "openh264" && phase != "codec" {
		return nil
	}
	c := Doc{}
	if version != "" {
		c["version"] = version
	}
	state := asString(st["state"])
	switch {
	case state == "ready":
		c["state"] = "ready"
	case state == "error":
		c["state"] = "error"
	case state == "installing" || (state == "starting" && phase == "openh264"):
		c["state"] = "downloading"
	case state == "starting":
		// codec.Load has succeeded before the engine finishes starting.
		c["state"] = "ready"
	}
	if r := reasonOf(st["error"]); r != "" {
		c["error"] = r
	}
	return c
}

// reasonOf pulls a plain reason out of a string error or a structured
// {message|reason|error} document.
func reasonOf(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case Doc:
		for _, k := range []string{"message", "reason", "error"} {
			switch ev := t[k].(type) {
			case string:
				if ev != "" {
					return ev
				}
			case Doc:
				if r := reasonOf(ev); r != "" {
					return r
				}
			}
		}
	}
	return ""
}

var secretKeyRe = regexp.MustCompile(`(?i)(^|_)(key|token|secret|password|authorization)$`)

// redact removes every field named like a credential at any depth. "key_set"
// and "keys" stay: the regex anchors the credential word at the end.
func redact(value any) any {
	switch t := value.(type) {
	case Doc:
		out := Doc{}
		for k, v := range t {
			if secretKeyRe.MatchString(k) {
				continue
			}
			out[k] = redact(v)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, v := range t {
			out[i] = redact(v)
		}
		return out
	default:
		return value
	}
}

// marshalIndentOne matches json.dumps(doc, ensure_ascii=False, indent=1,
// sort_keys=True): one-space indent, sorted map keys, UTF-8 left intact and
// no HTML escaping.
func marshalIndentOne(v any) (string, error) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}
