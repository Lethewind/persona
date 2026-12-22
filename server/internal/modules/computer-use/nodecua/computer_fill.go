package nodecua

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// Secret fills in computer_run (docs/extensions/secret-providers.md "Filling an app", #20352): run_steps whose
// type_text / set_value steps carry {"secret": "op://…"} instead of the text, after the user approved the hand-off
// card. The manager staged the values here under a one-time ticket (secret.stage with fill, as a browser fill); the
// node puts each into its step's arguments only in the input it hands Cua Driver on stdin, never in a process
// argument, a log or what the call returns.
//
// So that a value lands only where the card said, a call that fills is held to:
//   - run_steps in the one app the card names: the batch's app is that bundle id, and no step, check or the batch
//     names another app, window, process or element token, or a point on the screen (a later step inherits an
//     earlier step's window, so one stray step would carry the value elsewhere). Steps name targets by role and name.
//   - a password only into a field that proves to be a password field: a probe character typed into the step's
//     target must not read back, and the field must say it holds secure text (run); only then does the password go
//     into that element, which is read once more. A one-time code or other text into a text field (fillRoles).
//   - clicks, typing, setting a value and single keys without modifiers: no shortcuts (copy, paste, select all),
//     drags or pointer moves, and no check that reads a field's value (value, value_contains), which would answer
//     what the field holds.
//
// What the call returns, and the conversation's computer results for fillScrubKeep after, has the values replaced
// (computerFillMemory). A screenshot is not: a text field (a user name) shows what it holds, a password field dots.

// computerFillMemory is each conversation's computer fills on this node, by Cua Driver session label, as
// browserFillMemory is its browser fills'.
var computerFillMemory = nodekit.NewFillMemory()

// fillStepArgs are the tools a step of a call that fills may use, and the arguments each may take.
var fillStepArgs = map[string][]string{
	"click":        {"role", "name", "nth", "action", "button", "delivery_mode"},
	"double_click": {"role", "name", "nth", "delivery_mode"},
	"right_click":  {"role", "name", "nth", "delivery_mode"},
	"type_text":    {"role", "name", "nth", "delivery_mode", "delay_ms", "text", "secret", "otp"},
	"set_value":    {"role", "name", "nth", "value", "secret", "otp"},
	"press_key":    {"key", "delivery_mode"},
}

var (
	// fillStepKeys are what a step of a call that fills may hold beside its tool: {tool, args} or {<tool>: args}.
	fillStepKeys = []string{"tool", "args", "wait_for", "expect", "timeout_ms"}
	// fillCheckKeys are what its wait_for and expect may check: never a field's value.
	fillCheckKeys = []string{"role", "name", "text", "gone", "enabled", "selected", "timeout_ms"}
	// fillBatchKeys are run_steps' own arguments in a call that fills.
	fillBatchKeys = []string{"steps", "app", "observe", "delay_ms", "delivery_mode", "foreground_fallback", "session"}
)

// fillRoles are the roles a step that fills may name, lower-cased: text fields. Cua Driver's role filter does not tell a
// password field (subrole AXSecureTextField) from another text field, so a password's field is probed and checked by
// what it lets be read back (run), not by the role a step names.
var fillRoles = []string{"textfield", "axtextfield", "securetextfield", "axsecuretextfield", "searchfield", "axsearchfield", "combobox", "axcombobox"}

// computerFill is one call's fills: the values in the order of their items.
type computerFill struct {
	sec    proto.ComputerSecretFill
	nonce  string // the placeholders' (fillPlaceholder), set by run
	values [][]byte
	// used are the values handed to steps, the one-time codes among them: hidden in what the call returns.
	used [][]byte
}

// fillPlaceholder stands in a step for its value until the input is written (fillInput), so the value is never a Go
// string; it holds no character JSON escapes.
func fillPlaceholder(nonce string, i int) string {
	return fmt.Sprintf("@@persona-fill-%s-%d@@", nonce, i)
}

// fillStep is a step the node puts a value into: its place in the steps, its placeholder's number, the value, and
// whether it is a password (probed first and checked after, run).
type fillStep struct {
	at, ph    int
	value     []byte
	concealed bool
}

// steps checks run_steps' args (session label added) against the rules above and puts placeholders where values go:
// an error for the model, never a value, when a step breaks one.
func (f *computerFill) steps(args map[string]any, nonce string, now time.Time) ([]fillStep, error) {
	for _, k := range slices.Sorted(maps.Keys(args)) {
		if !slices.Contains(fillBatchKeys, k) {
			return nil, fmt.Errorf("a call that fills a secret runs steps in the one app approved: %q is not allowed (name targets by role and name)", k)
		}
	}
	if app, _ := args["app"].(string); app == "" || app != string(f.sec.App) {
		return nil, errors.New("a call that fills a secret runs in the app the user approved, given as app")
	}
	steps, ok := args["steps"].([]any)
	if !ok || len(steps) == 0 {
		return nil, errors.New("steps: a list of steps")
	}
	var fills []fillStep
	for i, raw := range steps {
		step, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("step %d: an object", i+1)
		}
		tool, a, err := fillStepOf(step)
		if err != nil {
			return nil, fmt.Errorf("step %d: %v", i+1, err)
		}
		for _, check := range []string{"wait_for", "expect"} {
			if err := fillChecks(step[check]); err != nil {
				return nil, fmt.Errorf("step %d: %s: %v", i+1, check, err)
			}
		}
		if tool == "" {
			continue
		}
		allowed := fillStepArgs[tool]
		for _, k := range slices.Sorted(maps.Keys(a)) {
			if !slices.Contains(allowed, k) {
				return nil, fmt.Errorf("step %d (%s): %q is not allowed in a call that fills a secret (name the target by role and name, in the approved app)", i+1, tool, k)
			}
		}
		ref, has := a["secret"]
		if !has {
			if _, otp := a["otp"]; otp {
				return nil, fmt.Errorf("step %d (%s): otp goes with secret", i+1, tool)
			}
			continue
		}
		v, concealed, err := f.value(i, tool, a, ref, now)
		if err != nil {
			return nil, err
		}
		key := map[string]string{"type_text": "text", "set_value": "value"}[tool]
		delete(a, "secret")
		delete(a, "otp")
		a[key] = fillPlaceholder(nonce, len(fills))
		fills = append(fills, fillStep{at: i, ph: len(fills), value: v, concealed: concealed})
	}
	if len(fills) == 0 {
		return nil, errors.New(`no step fills a secret: give {"secret": "op://…"} in a type_text or set_value step`)
	}
	return fills, nil
}

// value is the value step i (a tool's args a) fills: its item's, or the current one-time code of it; concealed for a
// password, which run probes its field for.
func (f *computerFill) value(i int, tool string, a map[string]any, ref any, now time.Time) ([]byte, bool, error) {
	if tool != "type_text" && tool != "set_value" {
		return nil, false, fmt.Errorf("step %d (%s): only type_text and set_value take a secret", i+1, tool)
	}
	if _, ok := a[map[string]string{"type_text": "text", "set_value": "value"}[tool]]; ok {
		return nil, false, fmt.Errorf("step %d (%s): give secret or text, not both", i+1, tool)
	}
	s, _ := ref.(string)
	at := slices.IndexFunc(f.sec.Items, func(it proto.BrowserSecretItem) bool { return it.Ref == s })
	if at < 0 {
		return nil, false, fmt.Errorf("step %d (%s): this reference was not approved for this call", i+1, tool)
	}
	otpArg, isBool := a["otp"].(bool)
	if _, given := a["otp"]; given && !isBool {
		return nil, false, fmt.Errorf("step %d (%s): otp is true or false", i+1, tool)
	}
	kind := f.sec.Items[at].Kind
	otp := otpArg || kind == proto.SecretKindOTP // a one-time password's secret is never filled as it is
	role, _ := a["role"].(string)
	if !slices.Contains(fillRoles, strings.ToLower(strings.TrimSpace(role))) {
		return nil, false, fmt.Errorf("step %d (%s): a secret goes only into a text field: name it with role textfield", i+1, tool)
	}
	if !otp {
		return f.values[at], kind != proto.SecretKindText, nil
	}
	code, err := nodekit.CurrentCode(f.values[at], now)
	if err != nil {
		return nil, false, fmt.Errorf("step %d (%s): %v", i+1, tool, err)
	}
	b := []byte(code)
	f.used = append(f.used, b)
	return b, false, nil
}

// fillStepOf is a step's tool and its args: {tool, args} or {<tool>: args}; "" for a step that only checks.
func fillStepOf(step map[string]any) (string, map[string]any, error) {
	tool := ""
	var args any
	for _, k := range slices.Sorted(maps.Keys(step)) {
		v := step[k]
		switch {
		case slices.Contains(fillStepKeys, k):
		case fillStepArgs[k] != nil && tool == "":
			tool, args = k, v
		default:
			return "", nil, fmt.Errorf("%q is not allowed in a call that fills a secret: steps click, type, set values and press single keys, in the approved app", k)
		}
	}
	if t, ok := step["tool"]; ok {
		s, _ := t.(string)
		if tool != "" || fillStepArgs[s] == nil {
			return "", nil, fmt.Errorf("tool %q is not allowed in a call that fills a secret: steps click, type, set values and press single keys", s)
		}
		tool, args = s, step["args"]
	} else if _, ok := step["args"]; ok {
		return "", nil, errors.New("args goes with tool")
	}
	if tool == "" {
		return "", nil, nil
	}
	a, ok := args.(map[string]any)
	if !ok {
		if args != nil {
			return "", nil, fmt.Errorf("%s: its arguments are an object", tool)
		}
		a = map[string]any{}
		if _, wrapped := step["tool"]; wrapped {
			step["args"] = a
		} else {
			step[tool] = a
		}
	}
	return tool, a, nil
}

// fillChecks refuses a wait_for or expect (one check or a list) that names another app, window or point, or reads a
// field's value.
func fillChecks(v any) error {
	var checks []any
	switch c := v.(type) {
	case nil:
		return nil
	case map[string]any:
		checks = []any{c}
	case []any:
		checks = c
	default:
		return errors.New("a check is an object")
	}
	for _, raw := range checks {
		c, ok := raw.(map[string]any)
		if !ok {
			return errors.New("a check is an object")
		}
		for _, k := range slices.Sorted(maps.Keys(c)) {
			if !slices.Contains(fillCheckKeys, k) {
				return fmt.Errorf("%q is not allowed in a call that fills a secret (a check never reads a field's value)", k)
			}
		}
	}
	return nil
}

// fillInput is args as JSON with each placeholder replaced by its value, JSON-escaped: the input Cua Driver reads on
// stdin. The caller zeroes it.
func fillInput(args map[string]any, nonce string, fills map[int][]byte) ([]byte, error) {
	plain, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	out := plain
	for i, v := range fills {
		ph := []byte(`"` + fillPlaceholder(nonce, i) + `"`)
		if bytes.Count(out, ph) != 1 {
			clear(out)
			return nil, errors.New("computer.call: a fill's place is not in the steps once")
		}
		next := bytes.Replace(out, ph, fillJSONString(v), 1)
		clear(out)
		out = next
	}
	return out, nil
}

// fillForms are v and how JSON writes it inside a string, as this node does and as Go's encoder does (which also
// escapes < > &), when they differ from v.
func fillForms(v []byte) [][]byte {
	forms := [][]byte{v}
	quoted := fillJSONString(v)
	goQuoted, _ := json.Marshal(string(v))
	for _, q := range [][]byte{quoted, goQuoted} {
		inner := q[1 : len(q)-1]
		if !slices.ContainsFunc(forms, func(f []byte) bool { return bytes.Equal(f, inner) }) {
			forms = append(forms, inner)
		}
	}
	return forms
}

// fillJSONString is v (valid UTF-8 without NUL) as a JSON string, written without making it a Go string.
func fillJSONString(v []byte) []byte {
	out := make([]byte, 0, len(v)+2)
	out = append(out, '"')
	for i := 0; i < len(v); {
		c := v[i]
		switch {
		case c == '"' || c == '\\':
			out = append(out, '\\', c)
		case c < 0x20:
			out = append(out, fmt.Appendf(nil, `\u%04x`, c)...)
		case c < utf8.RuneSelf:
			out = append(out, c)
		default:
			r, n := utf8.DecodeRune(v[i:])
			if r == ' ' || r == ' ' {
				out = append(out, fmt.Appendf(nil, `\u%04x`, r)...)
			} else {
				out = append(out, v[i:i+n]...)
			}
			i += n
			continue
		}
		i++
	}
	return append(out, '"')
}

// startComputerFill takes a call's staged values (ticket) and checks they match its items.
func startComputerFill(sec proto.ComputerSecretFill) (*computerFill, error) {
	if sec.App == "" || len(sec.Items) == 0 || len(sec.Items) > proto.SecretFillMost {
		return nil, errors.New("computer.call: secrets need the app and 1 to 8 items")
	}
	values := takeFill(sec.Ticket)
	if values == nil {
		return nil, errors.New("the approved values are gone (the ticket is unknown, used or expired): call again")
	}
	if len(values) != len(sec.Items) {
		clearBytes(values)
		return nil, errors.New("computer.call: the staged values do not match the items")
	}
	return &computerFill{sec: sec, values: values}, nil
}

// stop zeroes the values and the codes.
func (f *computerFill) stop() {
	clearBytes(f.values)
	clearBytes(f.used)
}

// scrubComputer hides scrub's values in what a computer call returns: its JSON (inside its strings, escaped forms
// too) and its text, never its image.
func scrubComputer(scrub *nodekit.SecretScrubber, res *proto.ComputerResult) {
	if scrub == nil || res == nil {
		return
	}
	if len(res.Output) > 0 {
		out := scrub.Bytes(scrub.Line(res.Output))
		if json.Valid(out) {
			res.Output = out
		} else { // garbled by a value that spans JSON syntax: kept as text, scrubbed
			res.Output, res.Text = nil, string(out)
		}
	}
	res.Text = nodekit.String(scrub, res.Text)
}

// ---- running a call that fills ----

// fillProbe is what a password's field is probed with: one harmless character typed into it and read back, then
// deleted. Only a field that hides it (a password field) gets the password.
const fillProbe = "x"

// errFillStopped is a call that stopped at a password's field: what it says is for the model, never a value.
type errFillStopped struct{ why string }

func (e *errFillStopped) Error() string { return e.why }

// fillElement is one element of a window as Cua Driver reads it (get_window_state, elements).
type fillElement struct {
	Index       int    `json:"element_index"`
	Token       string `json:"element_token"`
	Role        string `json:"role"`
	Value       string `json:"value"`
	Description string `json:"value_description"`
}

// hides: the element is a field that does not let v be read back and says it holds secure text (a password field).
func (e fillElement) hides(v []byte) bool {
	return strings.Contains(strings.ToLower(e.Description), "secure") && !strings.Contains(e.Value, string(v))
}

// run carries out a call's steps (fills, as steps placed them): the steps between passwords in one run_steps each, and
// each password alone, after its field is probed: fillProbe is typed into the step's target and read back; a field
// that shows it (or does not say it holds secure text) has it deleted and the call stops, the password never sent.
// Else the probe is deleted and the password goes into that element (by its token, not looked up again), which is
// read once more; a field that shows the password is emptied and the call stops. observe goes with the last run.
func (f *computerFill) run(invoke func(tool string, input []byte) (*proto.ComputerResult, error), args map[string]any, nonce string,
	fills []fillStep) (*proto.ComputerResult, error) {
	f.nonce = nonce
	steps, _ := args["steps"].([]any)
	base := map[string]any{}
	for k, v := range args {
		if k != "steps" && k != "observe" {
			base[k] = v
		}
	}
	byStep := map[int]fillStep{}
	for _, fs := range fills {
		byStep[fs.at] = fs
	}
	var outs []json.RawMessage
	var last *proto.ComputerResult
	call := func(tool string, a map[string]any, values map[int][]byte) (*proto.ComputerResult, error) {
		in, err := fillInput(a, nonce, values)
		if err != nil {
			return nil, err
		}
		defer clear(in)
		return invoke(tool, in)
	}
	runSteps := func(list []any, observe bool, values map[int][]byte) (*proto.ComputerResult, error) {
		a := maps.Clone(base)
		a["steps"] = list
		if o, ok := args["observe"]; ok && observe {
			a["observe"] = o
		}
		res, err := call("run_steps", a, values)
		if err != nil {
			return nil, err
		}
		if !fillRunOK(res) {
			return res, &errFillStopped{why: "a step failed"}
		}
		return res, nil
	}
	var pending []any
	pendingValues := map[int][]byte{}
	flush := func(final bool) error {
		if len(pending) == 0 {
			return nil
		}
		res, err := runSteps(pending, final, pendingValues)
		if res != nil {
			outs, last = append(outs, res.Output), res
		}
		pending, pendingValues = nil, map[int][]byte{}
		return err
	}
	for i, s := range steps {
		fs, fill := byStep[i]
		if !fill || !fs.concealed {
			pending = append(pending, s)
			if fill {
				pendingValues[fs.ph] = fs.value
			}
			continue
		}
		if err := flush(false); err != nil {
			return f.stopped(outs, last, err)
		}
		res, err := f.password(s.(map[string]any), fs, runSteps, call, base)
		if res != nil {
			outs, last = append(outs, res.Output), res
		}
		if err != nil {
			return f.stopped(outs, last, err)
		}
	}
	if err := flush(true); err != nil {
		return f.stopped(outs, last, err)
	}
	return fillResult(outs, last), nil
}

// password fills one password step s: probe, read, delete the probe, fill by token, read again.
func (f *computerFill) password(s map[string]any, fs fillStep, runSteps func([]any, bool, map[int][]byte) (*proto.ComputerResult, error),
	call func(string, map[string]any, map[int][]byte) (*proto.ComputerResult, error), base map[string]any) (*proto.ComputerResult, error) {
	tool, a, _ := fillStepOf(s)
	target := map[string]any{"text": fillProbe}
	for _, k := range []string{"role", "name", "nth", "delivery_mode"} {
		if v, ok := a[k]; ok {
			target[k] = v
		}
	}
	probe := map[string]any{"type_text": target}
	for _, k := range []string{"wait_for", "timeout_ms"} {
		if v, ok := s[k]; ok {
			probe[k] = v
		}
	}
	res, err := runSteps([]any{probe}, false, nil)
	if err != nil {
		return res, err
	}
	pid, window, index, ok := fillTarget(res)
	if !ok {
		return nil, &errFillStopped{why: "Persona could not tell which field the password's step names, so it did not type the password"}
	}
	read := func() (fillElement, error) {
		out, err := call("get_window_state", map[string]any{"session": base["session"], "pid": pid, "window_id": window,
			"tree_format": "elements", "include_screenshot": false}, nil)
		if err != nil {
			return fillElement{}, err
		}
		return fillElementAt(out, index)
	}
	el, readErr := read()
	if el.Token != "" { // the probe goes, whatever the field is
		_, _ = runSteps([]any{map[string]any{"press_key": map[string]any{"element_token": el.Token, "key": "delete"}}}, false, nil)
	}
	switch {
	case readErr != nil || el.Token == "":
		return nil, &errFillStopped{why: "Persona could not read back the password's field, so it did not type the password (a test character \"" + fillProbe + "\" may be left in that field)"}
	case !el.hides([]byte(fillProbe)):
		return nil, &errFillStopped{why: "the password's field is not a password field (a test character typed into it could be read back, and was deleted), so the password was not typed: name the app's password field"}
	}
	key := map[string]string{"type_text": "text", "set_value": "value"}[tool]
	put := map[string]any{"element_token": el.Token, key: fillPlaceholder(f.nonce, fs.ph)}
	for _, k := range []string{"delivery_mode", "delay_ms"} {
		if v, ok := a[k]; ok {
			put[k] = v
		}
	}
	step := map[string]any{tool: put}
	if v, ok := s["expect"]; ok {
		step["expect"] = v
	}
	filled, err := runSteps([]any{step}, false, map[int][]byte{fs.ph: fs.value})
	after, readErr := read()
	if readErr != nil || !after.hides(fs.value) {
		token := after.Token
		if token == "" {
			token = el.Token
		}
		if token != "" {
			_, _ = runSteps([]any{map[string]any{"set_value": map[string]any{"element_token": token, "value": ""}}}, false, nil)
		}
		return filled, &errFillStopped{why: "the password did not stay hidden in its field (it could be read back or not checked), so Persona emptied the field and stopped"}
	}
	return filled, err
}

// stopped is a call that stopped: what ran before it, and why, as an error (Cua Driver's own, or Persona's words).
func (f *computerFill) stopped(outs []json.RawMessage, last *proto.ComputerResult, err error) (*proto.ComputerResult, error) {
	var why *errFillStopped
	if !errors.As(err, &why) {
		return nil, err
	}
	if why.why == "a step failed" { // Cua Driver said which: its answer goes back as it is
		return fillResult(outs, last), nil
	}
	ran := ""
	if len(outs) > 0 {
		done, _ := json.Marshal(outs)
		ran = " Before it: " + nodekit.ClipText(string(done), 4000)
	}
	return nil, errors.New("Stopped at a password: " + why.why + "; nothing after it ran." + ran)
}

// fillResult is the answer of a call that ran in several run_steps: each one's JSON in order (one: itself), the last
// screenshot.
func fillResult(outs []json.RawMessage, last *proto.ComputerResult) *proto.ComputerResult {
	res := &proto.ComputerResult{}
	if last != nil {
		res.Image = last.Image
	}
	switch len(outs) {
	case 0:
	case 1:
		res.Output = outs[0]
	default:
		res.Output, _ = json.Marshal(map[string]any{"ok": true, "runs": outs})
	}
	return res
}

// fillRunOK: run_steps answered and every step ran.
func fillRunOK(res *proto.ComputerResult) bool {
	var r struct {
		OK         *bool `json:"ok"`
		FailedStep any   `json:"failed_step"`
	}
	return res != nil && json.Unmarshal(res.Output, &r) == nil && r.OK != nil && *r.OK && r.FailedStep == nil
}

// fillTarget is where run_steps' last step acted: its window and the element's index in it ("[2] AXTextField …").
func fillTarget(res *proto.ComputerResult) (pid, window, index int, ok bool) {
	var r struct {
		Steps []struct {
			Target struct {
				Element string `json:"element"`
				Window  struct {
					PID      int `json:"pid"`
					WindowID int `json:"window_id"`
				} `json:"window"`
			} `json:"target"`
		} `json:"steps"`
	}
	if res == nil || json.Unmarshal(res.Output, &r) != nil || len(r.Steps) == 0 {
		return 0, 0, 0, false
	}
	t := r.Steps[len(r.Steps)-1].Target
	n, err := fmt.Sscanf(t.Element, "[%d]", &index)
	return t.Window.PID, t.Window.WindowID, index, err == nil && n == 1 && t.Window.PID > 0 && t.Window.WindowID > 0
}

// fillElementAt is element index of a get_window_state read.
func fillElementAt(res *proto.ComputerResult, index int) (fillElement, error) {
	var r struct {
		Elements []fillElement `json:"elements"`
	}
	if res == nil || json.Unmarshal(res.Output, &r) != nil {
		return fillElement{}, errors.New("unreadable window")
	}
	for _, e := range r.Elements {
		if e.Index == index {
			return e, nil
		}
	}
	return fillElement{}, errors.New("no such element")
}
