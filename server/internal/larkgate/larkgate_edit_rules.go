package larkgate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"strings"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"mvdan.cc/sh/v3/syntax"
)

const (
	// EditedCommandWrapPrefix opens the error-notice wrapper around an edited command.
	EditedCommandWrapPrefix = "{ "
	// EditedCommandWrapMiddle joins the edited command to its failure notice.
	EditedCommandWrapMiddle = "\n} || (__persona_rc=$?; printf '\\n%s\\n' "
	// EditedCommandWrapSuffix closes the wrapper and preserves the exit code.
	EditedCommandWrapSuffix = " >&2; exit \"$__persona_rc\")"
)

// GateBodyMax bounds an edited JSON body. It matches the proxy request body limit.
const GateBodyMax = 4 << 20

// WrapEditedCommandWithErrorNotice wraps an already-validated rewritten Bash command so that exit 0 leaves
// stdout/stderr completely unchanged, while any non-zero exit prints the owner's approved edited_text notice to
// stderr and preserves the exact exit code without exiting a persistent shell session.
func WrapEditedCommandWithErrorNotice(command, editedText string) string {
	notice := proto.EditedExecutionErrorNotice(editedText)
	if notice == "" {
		return command
	}
	return EditedCommandWrapPrefix + command + EditedCommandWrapMiddle + ShellSingleQuote(notice) + EditedCommandWrapSuffix
}

// ShellSingleQuote single-quotes s for shell embedding, escaping each apostrophe. Backslashes are preserved
// literally, which matches the edited-command wrapper's notice construction.
func ShellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// EditableTextFields accepts only a JSON object with one top-level text field. Every other field stays as raw JSON
// so mentions and ids are not reserialized or converted through float64. Duplicate keys are not an editable object.
func EditableTextFields(body string) (map[string]json.RawMessage, string, bool) {
	if !InspectableJSONObject([]byte(body)) {
		return nil, "", false
	}
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, "", false
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, "", false
		}
		name, ok := key.(string)
		if !ok || fields[name] != nil {
			return nil, "", false
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, "", false
		}
		fields[name] = raw
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, "", false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, "", false
	}
	var text string
	if err := json.Unmarshal(fields["text"], &text); err != nil || strings.TrimSpace(text) == "" {
		return nil, "", false
	}
	return fields, text, true
}

// BuildEditedLarkBody rewrites the text field of an editable body and returns the original fields, the original
// text and the re-encoded body.
func BuildEditedLarkBody(oldBody, edited string) (map[string]json.RawMessage, string, []byte, error) {
	oldFields, originalText, ok := EditableTextFields(oldBody)
	if !ok || strings.TrimSpace(edited) == "" {
		return nil, "", nil, fmt.Errorf("edited text must not be empty")
	}
	newFields := maps.Clone(oldFields)
	textJSON, err := json.Marshal(edited)
	if err != nil {
		return nil, "", nil, err
	}
	newFields["text"] = textJSON
	rewrittenBody, err := json.Marshal(newFields)
	if err != nil {
		return nil, "", nil, err
	}
	if len(rewrittenBody) > GateBodyMax {
		return nil, "", nil, fmt.Errorf("the edited body exceeds the maximum allowed size")
	}
	return oldFields, originalText, rewrittenBody, nil
}

// VerifyEditedLarkBody checks the rewritten body carries exactly the requested text and no field changes.
func VerifyEditedLarkBody(oldFields map[string]json.RawMessage, newBody, edited string) error {
	newFields, newText, ok := EditableTextFields(newBody)
	if !ok || newText != edited {
		return fmt.Errorf("the edited body does not carry the requested text")
	}
	if len(newFields) != len(oldFields) {
		return fmt.Errorf("the edited body changed a field other than text")
	}
	for key, before := range oldFields {
		if key == "text" {
			continue
		}
		after, present := newFields[key]
		if !present || !CompactJSONEqual(before, after) {
			return fmt.Errorf("the edited body changed a field other than text")
		}
	}
	return nil
}

// CompactJSONEqual reports whether two raw JSON values are equal after compacting whitespace.
func CompactJSONEqual(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	var ab, bb bytes.Buffer
	if json.Compact(&ab, a) != nil || json.Compact(&bb, b) != nil {
		return false
	}
	return bytes.Equal(ab.Bytes(), bb.Bytes())
}

// EditableSplice replaces the single literal body word at the given byte span with the shell-quoted rewritten body.
// It validates the span is exactly one plain word carrying old.Body.
func EditableSplice(command string, old LarkCall, start, end int, body string) (string, bool) {
	if start < 0 || end < start || end > len(command) {
		return "", false
	}
	segment := command[start:end]
	tree, err := syntax.NewParser().Parse(strings.NewReader(segment), "")
	if err != nil || len(tree.Stmts) != 1 {
		return "", false
	}
	stmt := tree.Stmts[0]
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || stmt.Background || stmt.Coprocess || stmt.Negated || len(stmt.Redirs) != 0 || len(call.Assigns) != 0 || len(call.Args) != 1 {
		return "", false
	}
	value, dynamic := ExecutionWord(call.Args[0])
	if dynamic || value != old.Body {
		return "", false
	}
	return command[:start] + osproc.ShellQuote(body) + command[end:], true
}
