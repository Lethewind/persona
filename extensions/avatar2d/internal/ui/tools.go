package ui

import (
	"fmt"
	"sort"
	"unicode/utf8"
)

// The read-only assistant tools (contributes.mcp_tools): mcp_tools.call
// answers from the engine's management API. Both are access "read": they
// return names, numbers and plain sentences as JSON text, never a picture
// and never a key (the character's art does not go to the model). Tool
// errors are English as the hub expects; the engine's Chinese sentences pass
// through as data.

const (
	StatusTool = "avatar2d_status"
	PacksTool  = "avatar2d_packs"
	textMost   = 16000
)

var toolNames = []string{StatusTool, PacksTool}

// ToolNames reports the contributed read-only tool ids.
func ToolNames() []string { return append([]string(nil), toolNames...) }

func toolText(doc Doc) string {
	text, err := marshalIndentOne(redact(doc))
	if err != nil {
		// Doc only holds JSON values; marshalling cannot fail for the shapes
		// built here, but keep a safe plain fallback.
		text = fmt.Sprintf("%v", redact(doc))
	}
	if utf8.RuneCountInString(text) > textMost {
		text = runeCut(text, textMost) + "\n…(truncated)"
	}
	return text
}

func argsOf(params Doc) (Doc, *Error) {
	raw, present := params["args"]
	if !present || raw == nil {
		return Doc{}, nil
	}
	args, ok := raw.(Doc)
	if !ok {
		return nil, &Error{Code: "invalid_args", Message: "arguments must be a JSON object"}
	}
	return args, nil
}

// pyNoneS renders the "%s" of a possibly absent contribution: Python's
// params.get("contribution") is None and formats as "None".
func pyNoneS(v any) string {
	if v == nil {
		return "None"
	}
	if s, ok := v.(string); ok {
		return s
	}
	return asString(v)
}

// CallTools answers mcp_tools.call and returns {"text": ...}.
func CallTools(ext Backend, params Doc) (Doc, error) {
	rawName, namePresent := params["contribution"]
	name := asString(rawName)
	known := false
	for _, n := range toolNames {
		if namePresent && name == n {
			known = true
			break
		}
	}
	if !known {
		return nil, &Error{Code: "no_contribution", Message: "no tool " + pyNoneS(rawName)}
	}
	args, argErr := argsOf(params)
	if argErr != nil {
		return nil, argErr
	}
	if name == StatusTool {
		if len(args) > 0 {
			return nil, &Error{Code: "invalid_args", Message: "avatar2d_status takes no arguments"}
		}
		st := ext.Status()
		out := Doc{"extension": st}
		if ext.Ready() {
			engineStatus, err := engineStatusDoc(ext)
			if err != nil {
				out["engine_error"] = requestMessage(err)
			} else {
				out["engine"] = engineStatus
			}
		}
		// Cisco attribution and the codec status travel with the status tool.
		if c := codecInfo(st); c != nil {
			out["openh264"] = c
		}
		out["notice"] = OpenH264Notice
		return Doc{"text": toolText(out)}, nil
	}

	// avatar2d_packs
	unknown := []string{}
	for k := range args {
		if k != "versions" {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	if len(unknown) > 0 {
		return nil, &Error{Code: "invalid_args", Message: "unknown argument " + unknown[0]}
	}
	versions := false
	if v, present := args["versions"]; present && v != nil {
		b, ok := v.(bool)
		if !ok {
			return nil, &Error{Code: "invalid_args", Message: "versions must be true or false"}
		}
		versions = b
	}
	if !ext.Ready() {
		state := ""
		if st := ext.Status(); st != nil {
			state = asString(st["state"])
		}
		return nil, &Error{Code: "not_ready", Message: fmt.Sprintf(
			"the avatar engine is not ready yet (state %s); call avatar2d_status for the reason", state)}
	}
	path := "/packs"
	if versions {
		path += "?versions=1"
	}
	lib, err := ext.Request("GET", path, nil)
	if err != nil {
		return nil, &Error{Code: "engine_error", Message: fmt.Sprintf(
			"the avatar engine did not list its packs (%s)", requestCode(err))}
	}
	packs := packList(lib)
	if packs == nil {
		packs = []any{}
	}
	packPathInUse := false
	if lib != nil {
		packPathInUse, _ = lib["pack_path"].(bool)
	}
	return Doc{"text": toolText(Doc{
		"packs":            packs,
		"count":            len(packs),
		"pack_path_in_use": packPathInUse,
	})}, nil
}
