package lcuconfirm

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func nativeParams(t *testing.T, persist []string, risk, warning string) json.RawMessage {
	t.Helper()
	body := map[string]any{
		"mode":    "form",
		"message": "Allow Computer Use to use \"Calculator\"?",
		"requestedSchema": map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
		"_meta": map[string]any{
			"codex_approval_kind": "mcp_tool_call",
			"connector_id":        "computer-use",
			"tool_params":         map[string]any{"app": "com.apple.calculator"},
			"tool_params_display": []any{map[string]any{"name": "app", "value": "Calculator"}},
			"persist":             persist,
			"riskLevel":           risk,
			"warningSubtitle":     warning,
		},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func allow(always bool) proto.Resolution {
	yes := true
	return proto.Resolution{Allow: &yes, Always: always}
}

func deny() proto.Resolution {
	no := false
	return proto.Resolution{Allow: &no}
}

func action(t *testing.T, out map[string]any) string {
	t.Helper()
	s, _ := out["action"].(string)
	return s
}

func persist(t *testing.T, out map[string]any) string {
	t.Helper()
	meta, _ := out["_meta"].(map[string]any)
	if meta == nil {
		return ""
	}
	s, _ := meta["persist"].(string)
	return s
}

func TestNativeAppApprovalUsesThePermissionCard(t *testing.T) {
	raw := nativeParams(t, []string{"session"}, "", "")
	ix := Card(raw)
	if ix.Kind != proto.IxPermission || ix.ToolName != "操控电脑" || !strings.Contains(ix.Summary, "「Calculator」") {
		t.Fatalf("card: %+v", ix)
	}
	if ix.AlwaysLabel != "本会话允许「Calculator」" {
		t.Fatalf("session scope is the card's always: %q", ix.AlwaysLabel)
	}
	if got := Answer(raw, allow(false)); action(t, got) != "accept" || persist(t, got) != "" {
		t.Fatalf("once: %+v", got)
	}
	if got := Answer(raw, allow(true)); action(t, got) != "accept" || persist(t, got) != "session" {
		t.Fatalf("session: %+v", got)
	}
	if got := Answer(raw, deny()); action(t, got) != "decline" {
		t.Fatalf("deny: %+v", got)
	}
	if got := Answer(raw, proto.Resolution{Dismiss: true}); action(t, got) != "cancel" {
		t.Fatalf("dismiss: %+v", got)
	}
	if got := Answer(raw, proto.Resolution{}); action(t, got) != "cancel" {
		t.Fatalf("nothing answered: %+v", got)
	}
	yes := true
	if got := Answer(raw, proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant}); action(t, got) != "cancel" {
		t.Fatalf("the assistant must not approve: %+v", got)
	}
	// A raw elicitation accept, the shape the runtime itself uses, is not a permission-card answer.
	if got := Answer(raw, proto.Resolution{Action: "accept"}); action(t, got) != "cancel" {
		t.Fatalf("action alone is not an approval: %+v", got)
	}
}

func TestNativeAppBothScopesAreAQuestion(t *testing.T) {
	raw := nativeParams(t, []string{"always", "session"}, "high", "Allowing ChatGPT to use this app can monitor ChatGPT")
	ix := Card(raw)
	if ix.Kind != proto.IxQuestion || len(ix.Questions) != 1 || len(ix.Questions[0].Options) != 4 {
		t.Fatalf("once, session, always, deny: %+v", ix)
	}
	if !strings.Contains(ix.Summary, "高风险") || strings.Contains(ix.Summary, "ChatGPT") || !strings.Contains(ix.Reason, "助手") {
		t.Fatalf("warning is rewritten onto the card: %q reason %q", ix.Summary, ix.Reason)
	}
	q := ix.Questions[0].Question
	for _, c := range []struct {
		label, want, scope string
	}{
		{"允许一次", "accept", ""},
		{"本会话允许", "accept", "session"},
		{"一直允许", "accept", "always"},
		{"拒绝", "decline", ""},
		{"yes please", "cancel", ""},
	} {
		got := Answer(raw, proto.Resolution{Answers: map[string]string{q: c.label}})
		if action(t, got) != c.want || persist(t, got) != c.scope {
			t.Fatalf("%s: %+v", c.label, got)
		}
	}
}

func TestAlwaysScopeWithoutSession(t *testing.T) {
	raw := nativeParams(t, []string{"always"}, "", "")
	ix := Card(raw)
	if ix.Kind != proto.IxPermission || ix.AlwaysLabel != "一直允许「Calculator」" {
		t.Fatalf("%+v", ix)
	}
	if got := Answer(raw, allow(true)); persist(t, got) != "always" {
		t.Fatalf("%+v", got)
	}
	if got := Answer(raw, allow(false)); persist(t, got) != "" || action(t, got) != "accept" {
		t.Fatalf("once stays once: %+v", got)
	}
}

func TestNoPersistDoesNotInventAGrant(t *testing.T) {
	raw := nativeParams(t, nil, "", "")
	ix := Card(raw)
	if ix.AlwaysLabel != "" {
		t.Fatalf("no longer scope was offered: %q", ix.AlwaysLabel)
	}
	// The web card still shows "Always allow". That press must not store a grant the runtime did not offer.
	if got := Answer(raw, allow(true)); action(t, got) != "accept" || persist(t, got) != "" {
		t.Fatalf("%+v", got)
	}
}

func TestBrowserOriginAndEmptyFormAndURL(t *testing.T) {
	origin := json.RawMessage(`{"mode":"form","message":"Open this site?","requestedSchema":{"type":"object","properties":{}},"_meta":{"tool_name":"access_browser_origin","origin":"https://example.com"}}`)
	ix := Card(origin)
	if ix.Kind != proto.IxPermission || !strings.Contains(ix.Summary, "https://example.com") {
		t.Fatalf("%+v", ix)
	}
	if got := Answer(origin, allow(true)); action(t, got) != "accept" || persist(t, got) != "" {
		t.Fatalf("an origin is once: %+v", got)
	}
	if got := Answer(origin, deny()); action(t, got) != "decline" {
		t.Fatalf("%+v", got)
	}
	bad := json.RawMessage(`{"mode":"form","message":"Open this site?","_meta":{"tool_name":"access_browser_origin","origin":"file:///etc/passwd"}}`)
	if Kind(bad) == KindOrigin {
		t.Fatal("only an exact http(s) origin")
	}
	if got := Answer(bad, allow(true)); action(t, got) != "cancel" {
		t.Fatalf("a bad origin is not accepted: %+v", got)
	}

	form := json.RawMessage(`{"mode":"form","message":"Allow this?","requestedSchema":{"type":"object","properties":{}}}`)
	if Kind(form) != KindForm {
		t.Fatal(Kind(form))
	}
	if action(t, Answer(form, allow(false))) != "accept" || action(t, Answer(form, deny())) != "decline" {
		t.Fatal("empty form")
	}

	url := json.RawMessage(`{"mode":"url","message":"Confirm in the browser","url":"https://example.com/confirm","elicitationId":"e1"}`)
	ix = Card(url)
	if !strings.Contains(ix.Summary, "https://example.com/confirm") {
		t.Fatalf("%+v", ix)
	}
	got := Answer(url, allow(true))
	if action(t, got) != "accept" || got["content"] != nil || persist(t, got) != "" {
		t.Fatalf("url accept carries no invented content: %+v", got)
	}
	if action(t, Answer(url, deny())) != "decline" || action(t, Answer(url, proto.Resolution{Dismiss: true})) != "cancel" {
		t.Fatal("url deny and dismiss")
	}
}

func TestEnumAndFieldsAndUnknown(t *testing.T) {
	enum := json.RawMessage(`{"mode":"form","message":"Pick one","requestedSchema":{"type":"object","properties":{"choice":{"type":"string","enum":["alpha","beta"]}},"required":["choice"]}}`)
	ix := Card(enum)
	if ix.Kind != proto.IxQuestion || len(ix.Questions[0].Options) != 3 {
		t.Fatalf("%+v", ix)
	}
	got := Answer(enum, proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "beta"}})
	content, _ := got["content"].(map[string]any)
	if action(t, got) != "accept" || content["choice"] != "beta" {
		t.Fatalf("%+v", got)
	}
	if action(t, Answer(enum, proto.Resolution{Answers: map[string]string{"Pick one": "nope"}})) != "cancel" {
		t.Fatal("unknown label")
	}

	fields := json.RawMessage(`{"mode":"form","message":"Say the title","requestedSchema":{"type":"object","properties":{"title":{"type":"string","title":"标题"}},"required":["title"]}}`)
	ix = Card(fields)
	if ix.Kind != proto.IxPermission || len(ix.Fields) != 1 || ix.Fields[0].Key != "title" || ix.Fields[0].Optional {
		t.Fatalf("%+v", ix)
	}
	got = Answer(fields, proto.Resolution{Allow: allow(false).Allow, Values: map[string]string{"title": "hello"}})
	content, _ = got["content"].(map[string]any)
	if content["title"] != "hello" {
		t.Fatalf("%+v", got)
	}
	if action(t, Answer(fields, allow(false))) != "cancel" {
		t.Fatal("required field missing is not an accept")
	}

	other := json.RawMessage(`{"mode":"form","message":"Something nested","requestedSchema":{"type":"object","properties":{"box":{"type":"object"}}}}`)
	ix = Card(other)
	if ix.Kind != proto.IxPermission || !strings.Contains(ix.Summary, "取消") {
		t.Fatalf("%+v", ix)
	}
	if action(t, Answer(other, allow(true))) != "cancel" || action(t, Answer(other, deny())) != "decline" {
		t.Fatal("an unreadable schema is never accepted")
	}
}

func TestTypedFieldsAndUndefinedRequired(t *testing.T) {
	typed := json.RawMessage(`{
		"mode": "form",
		"message": "Configure parameters",
		"requestedSchema": {
			"type": "object",
			"properties": {
				"ratio": {"type": "number", "title": "Ratio"},
				"count": {"type": "integer", "title": "Count"},
				"note": {"type": "string", "title": "Note"},
				"enabled": {"type": "boolean", "title": "Enabled"}
			},
			"required": ["count", "enabled"]
		}
	}`)
	for range 5 {
		ix := Card(typed)
		if ix.Kind != proto.IxPermission || len(ix.Fields) != 4 {
			t.Fatalf("card: %+v", ix)
		}
		gotKeys := []string{ix.Fields[0].Key, ix.Fields[1].Key, ix.Fields[2].Key, ix.Fields[3].Key}
		if strings.Join(gotKeys, ",") != "count,enabled,note,ratio" {
			t.Fatalf("field order = %v, want [count enabled note ratio]", gotKeys)
		}
	}

	got := Answer(typed, proto.Resolution{
		Allow:  allow(false).Allow,
		Values: map[string]string{"count": "42", "ratio": "3.5", "enabled": "true", "note": "ok"},
	})
	if action(t, got) != "accept" {
		t.Fatalf("expected accept, got %+v", got)
	}
	content, _ := got["content"].(map[string]any)
	if v, ok := content["count"].(int64); !ok || v != 42 {
		t.Fatalf("count = %#v (%T), want int64(42)", content["count"], content["count"])
	}
	if v, ok := content["ratio"].(float64); !ok || v != 3.5 {
		t.Fatalf("ratio = %#v (%T), want float64(3.5)", content["ratio"], content["ratio"])
	}
	if v, ok := content["enabled"].(bool); !ok || !v {
		t.Fatalf("enabled = %#v (%T), want true", content["enabled"], content["enabled"])
	}
	if v, ok := content["note"].(string); !ok || v != "ok" {
		t.Fatalf("note = %#v (%T), want \"ok\"", content["note"], content["note"])
	}

	optionalOmitted := Answer(typed, proto.Resolution{
		Allow:  allow(false).Allow,
		Values: map[string]string{"count": "0", "enabled": "FALSE"},
	})
	content, _ = optionalOmitted["content"].(map[string]any)
	if action(t, optionalOmitted) != "accept" || content["count"] != int64(0) || content["enabled"] != false {
		t.Fatalf("optional omitted = %+v", optionalOmitted)
	}
	if _, exists := content["ratio"]; exists {
		t.Fatalf("omitted optional ratio should not be present: %+v", content)
	}

	for _, bad := range []map[string]string{
		{"count": "abc", "enabled": "true"},
		{"count": "1.5", "enabled": "true"},
		{"count": "1", "ratio": "NaN", "enabled": "true"},
		{"count": "1", "ratio": "Inf", "enabled": "true"},
		{"count": "1", "enabled": "maybe"},
	} {
		res := Answer(typed, proto.Resolution{Allow: allow(false).Allow, Values: bad})
		if action(t, res) != "cancel" {
			t.Fatalf("bad values %v accepted: %+v", bad, res)
		}
	}

	for _, badSchema := range []json.RawMessage{
		json.RawMessage(`{"mode":"form","message":"Need secret","requestedSchema":{"type":"object","properties":{},"required":["token"]}}`),
		json.RawMessage(`{"mode":"form","message":"Pick one","requestedSchema":{"type":"object","properties":{"choice":{"type":"string","enum":["a","b"]}},"required":["choice","token"]}}`),
		json.RawMessage(`{"mode":"form","message":"Fill fields","requestedSchema":{"type":"object","properties":{"title":{"type":"string"}},"required":["title","token"]}}`),
	} {
		if Kind(badSchema) != KindOther {
			t.Fatalf("schema %s classified as %q, want %q", badSchema, Kind(badSchema), KindOther)
		}
		res := Answer(badSchema, proto.Resolution{
			Allow:   allow(false).Allow,
			Answers: map[string]string{"Pick one": "a"},
			Values:  map[string]string{"title": "hi"},
		})
		if action(t, res) != "cancel" {
			t.Fatalf("schema with undefined required key accepted: %+v", res)
		}
	}
}

func TestStateAndStepsJS(t *testing.T) {
	if !strings.Contains(StateJS("", ""), "cua.getState()") || strings.Contains(StateJS("", ""), "getApp") {
		t.Fatal(StateJS("", ""))
	}
	app := StateJS("Calculator", "7")
	if !strings.Contains(app, `cua.getApp("Calculator")`) || !strings.Contains(app, `"7"`) {
		t.Fatal(app)
	}
	code, err := StepsJS("Notes", json.RawMessage(`[{"click":{"app":"Calculator","role":"button","name":"7"}},{"press_key":{"key":"return"}},{"type_text":{"text":"hi\"there"}},{"launch_app":{"name":"TextEdit"}}]`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`appNamed("Calculator")`, `.click(`, `"role":"button"`, `pressKey("return")`, `appNamed("Notes")`, `typeText("hi\"there")`, `cua.launch("TextEdit")`} {
		if !strings.Contains(code, want) {
			t.Fatalf("missing %s in %s", want, code)
		}
	}
	if _, err := StepsJS("", json.RawMessage(`[]`)); err == nil {
		t.Fatal("empty steps")
	}
	bad, err := StepsJS("", json.RawMessage(`[{"explode":{"app":"Calculator"}}]`))
	if err != nil || !strings.Contains(bad, "unsupported step explode") {
		t.Fatalf("%v %s", err, bad)
	}
}

func TestStateAndStepsJSWorkWithoutTopLevelReturn(t *testing.T) {
	stepsCode, err := StepsJS("Notes", json.RawMessage(`[{"click":{"app":"Calculator","role":"button","name":"7"}},{"press_key":{"key":"return"}}]`))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"state_whole":         StateJS("", ""),
		"state_whole_query":   StateJS("", "edge"),
		"state_app":           StateJS("com.microsoft.edgemac", ""),
		"state_app_query":     StateJS("com.microsoft.edgemac", "tab"),
		"steps_multi_actions": stepsCode,
	}
	for name, js := range cases {
		if !strings.HasPrefix(js, "await (async () => {\n") || !strings.HasSuffix(js, "})();\n") {
			t.Fatalf("%s must wrap body in an immediately invoked async expression:\n%s", name, js)
		}
		for _, line := range strings.Split(js, "\n") {
			if strings.HasPrefix(line, "return ") || line == "return;" {
				t.Fatalf("%s emitted top-level return line %q:\n%s", name, line, js)
			}
		}
	}
	if !strings.Contains(cases["state_app"], "app.getAXState") {
		t.Fatalf("StateJS(app) should fall back to app.getAXState when app.getState is absent:\n%s", cases["state_app"])
	}

	nodeBin, err := exec.LookPath("node")
	if err != nil {
		return
	}
	// Evaluate generated snippets in a top-level-await script evaluator (matching LCU's js tool, where top-level
	// `return` throws `Illegal return statement` and the session persists across calls).
	payload, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	harness := `
const vm = require("node:vm");
const cases = JSON.parse(process.argv[1]);
(async () => {
  // Sanity check: top-level return fails with Illegal return statement in script/module scope.
  let topReturnErr = "";
  try {
    new vm.Script("const s = 1;\nreturn s;\n");
  } catch (e) {
    topReturnErr = String(e && e.message || e);
  }
  if (!topReturnErr.includes("Illegal return statement")) {
    throw new Error("expected Illegal return statement sanity check, got: " + topReturnErr);
  }
  const clicked = [];
  const pressed = [];
  const ctx = vm.createContext({
    cua: {
      async getState() { return "Window: Edge\nWindow: Notes"; },
      async getApp(name) {
        if (name === "com.microsoft.edgemac") {
          return { async getAXState() { return "Tab: Home\nButton: Reload"; } };
        }
        return {
          async click(a) { clicked.push([name, a]); },
          async pressKey(k) { pressed.push([name, k]); },
        };
      },
    },
  });
  // LCU supports top-level await via module/REPL-style evaluation (no function wrapper, so top-level return is illegal).
  async function evalTopLevel(code) {
    // Reject top-level return with vm.Script syntax check after replacing leading "await " for non-module script check,
    // then run as a real script expression returning the promise from await (async () => ...)().
    const expr = code.trim().replace(/^await\s+/, "");
    const script = new vm.Script(expr);
    return await script.runInContext(ctx);
  }
  // Run each snippet twice in the same persistent context to ensure no const/function redeclaration errors.
  for (let round = 0; round < 2; round++) {
    const whole = await evalTopLevel(cases.state_whole);
    if (whole !== "Window: Edge\nWindow: Notes") throw new Error("state_whole=" + JSON.stringify(whole));
    const wholeQ = await evalTopLevel(cases.state_whole_query);
    if (wholeQ !== "Window: Edge") throw new Error("state_whole_query=" + JSON.stringify(wholeQ));
    const appS = await evalTopLevel(cases.state_app);
    if (appS !== "Tab: Home\nButton: Reload") throw new Error("state_app=" + JSON.stringify(appS));
    const appQ = await evalTopLevel(cases.state_app_query);
    if (appQ !== "Tab: Home") throw new Error("state_app_query=" + JSON.stringify(appQ));
    const stepRes = await evalTopLevel(cases.steps_multi_actions);
    if (!stepRes || stepRes.ok !== true) throw new Error("steps=" + JSON.stringify(stepRes));
  }
  if (clicked.length !== 2 || pressed.length !== 2) {
    throw new Error("unexpected calls: clicked=" + JSON.stringify(clicked) + " pressed=" + JSON.stringify(pressed));
  }
})().catch((err) => { console.error(err); process.exit(1); });
`
	out, err := exec.Command(nodeBin, "-e", harness, string(payload)).CombinedOutput()
	if err != nil {
		t.Fatalf("node top-level evaluation failed: %v\n%s", err, string(out))
	}
}

func TestOriginURLChoiceAndStepsHardening(t *testing.T) {
	t.Run("spoofed_or_malformed_origins_fail_closed", func(t *testing.T) {
		for _, badOrigin := range []string{
			"https://trusted.example.com@evil.example",
			"https://user:pass@example.com",
			"https://:443",
			"https://example.com:0",
			"https://example.com:70000",
			"https://example.com:abc",
			"https://example.com\u202e",
		} {
			body, _ := json.Marshal(map[string]any{
				"mode":            "form",
				"message":         "Open this site?",
				"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}},
				"_meta":           map[string]any{"tool_name": "access_browser_origin", "origin": badOrigin},
			})
			if Kind(body) != KindOther {
				t.Fatalf("bad origin %q classified as %q, want %q", badOrigin, Kind(body), KindOther)
			}
			if got := Answer(body, allow(true)); action(t, got) != "cancel" {
				t.Fatalf("bad origin %q accepted: %+v", badOrigin, got)
			}
		}
		validPort := json.RawMessage(`{"mode":"form","message":"Open this site?","requestedSchema":{"type":"object","properties":{}},"_meta":{"tool_name":"access_browser_origin","origin":"https://example.com:8443"}}`)
		if Kind(validPort) != KindOrigin || action(t, Answer(validPort, allow(false))) != "accept" {
			t.Fatalf("valid origin with port rejected: kind=%s", Kind(validPort))
		}
	})

	t.Run("invalid_url_elicitations_fail_closed", func(t *testing.T) {
		for _, badURL := range []string{
			"",
			"   ",
			"javascript:alert(1)",
			"file:///etc/passwd",
			"https://",
			"https://example.com/path with spaces",
			"https://example.com/\u202econfirm",
		} {
			body, _ := json.Marshal(map[string]any{
				"mode":    "url",
				"message": "Confirm in the browser",
				"url":     badURL,
			})
			if Kind(body) != KindOther {
				t.Fatalf("bad url %q classified as %q, want %q", badURL, Kind(body), KindOther)
			}
			if got := Answer(body, allow(true)); action(t, got) != "cancel" {
				t.Fatalf("bad url %q accepted: %+v", badURL, got)
			}
		}
	})

	t.Run("cancel_flag_multi_answer_map_and_ambiguous_enums", func(t *testing.T) {
		raw := nativeParams(t, []string{"session"}, "", "")
		yes := true
		if got := Answer(raw, proto.Resolution{Allow: &yes, Cancel: true}); action(t, got) != "cancel" {
			t.Fatalf("Resolution.Cancel must cancel: %+v", got)
		}

		enum := json.RawMessage(`{"mode":"form","message":"Pick one","requestedSchema":{"type":"object","properties":{"choice":{"type":"string","enum":["alpha","beta"]}},"required":["choice"]}}`)
		for range 16 {
			got := Answer(enum, proto.Resolution{Answers: map[string]string{"q1": "alpha", "q2": "拒绝"}})
			if action(t, got) != "cancel" {
				t.Fatalf("multi-key Answers must fail closed instead of picking randomly: %+v", got)
			}
		}

		for _, badEnum := range [][]string{
			{"alpha", ""},
			{" alpha", "beta"},
			{"alpha", "alpha"},
			{"alpha", "拒绝"},
		} {
			body, _ := json.Marshal(map[string]any{
				"mode":    "form",
				"message": "Pick one",
				"requestedSchema": map[string]any{
					"type":       "object",
					"properties": map[string]any{"choice": map[string]any{"type": "string", "enum": badEnum}},
					"required":   []string{"choice"},
				},
			})
			if Kind(body) != KindOther {
				t.Fatalf("bad enum %v classified as %q, want %q", badEnum, Kind(body), KindOther)
			}
			if got := Answer(body, proto.Resolution{Allow: &yes, Values: map[string]string{"choice": "anything"}}); action(t, got) != "cancel" {
				t.Fatalf("bad enum %v accepted via fallback: %+v", badEnum, got)
			}
		}
	})

	t.Run("multi_action_steps_rejected", func(t *testing.T) {
		for _, badSteps := range []string{
			`[{"click":{"app":"Calculator"},"launch_app":{"name":"TextEdit"}}]`,
			`[{"tool":"click","args":{"app":"Calculator"},"launch_app":{"name":"TextEdit"}}]`,
			`[{"tool":"","click":{"app":"Calculator"}}]`,
		} {
			if _, err := StepsJS("Notes", json.RawMessage(badSteps)); err == nil {
				t.Fatalf("ambiguous step %s was accepted", badSteps)
			}
		}
	})
}

func nativeAppParams(t *testing.T, appID, appName string, persist []string, risk, message string) json.RawMessage {
	t.Helper()
	if message == "" {
		message = "Allow Computer Use to use \"" + appName + "\"?"
	}
	body := map[string]any{
		"mode":    "form",
		"message": message,
		"requestedSchema": map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
		"_meta": map[string]any{
			"codex_approval_kind": "mcp_tool_call",
			"connector_id":        "computer-use",
			"tool_params":         map[string]any{"app": appID},
			"tool_params_display": []any{map[string]any{"name": "app", "value": appName}},
			"persist":             persist,
			"riskLevel":           risk,
		},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestAutonomousAssistantAnswerAndHardRedlines(t *testing.T) {
	yes := true
	autoAllow := proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}

	t.Run("allows_non_redline_autonomous_answers_without_unrequested_persist", func(t *testing.T) {
		// 1. Ordinary native app (2-option): Allow=true (even if Always=true) must accept once without persist.
		calc2 := nativeAppParams(t, "com.apple.calculator", "Calculator", []string{"always"}, "", "")
		got := Answer(calc2, proto.Resolution{Allow: &yes, Always: true, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"})
		if action(t, got) != "accept" || persist(t, got) != "" {
			t.Fatalf("2-option native autonomous = %+v, want accept without persist", got)
		}

		// 2. Developer terminal (4-option): Allow=true without Answers maps to accept({}) once, no persist.
		term4 := nativeAppParams(t, "com.apple.terminal", "Terminal", []string{"always", "session"}, "", "")
		got = Answer(term4, autoAllow)
		if action(t, got) != "accept" || persist(t, got) != "" {
			t.Fatalf("4-option terminal autonomous without Answers = %+v, want accept without persist", got)
		}

		// 3. 4-option native app with explicit valid label maps by label.
		ix := Card(term4)
		q := ix.Questions[0].Question
		got = Answer(term4, proto.Resolution{
			AnsweredBy: proto.AnsweredByAssistant,
			Reason:     "autonomous",
			Answers:    map[string]string{q: "允许一次"},
		})
		if action(t, got) != "accept" || persist(t, got) != "" {
			t.Fatalf("4-option terminal autonomous with label = %+v, want accept once", got)
		}

		// 4. Valid browser origin.
		origin := json.RawMessage(`{"mode":"form","message":"Open this site?","requestedSchema":{"type":"object","properties":{}},"_meta":{"tool_name":"access_browser_origin","origin":"https://example.com"}}`)
		if got := Answer(origin, autoAllow); action(t, got) != "accept" || persist(t, got) != "" {
			t.Fatalf("origin autonomous = %+v, want accept", got)
		}

		// 5. Empty form (no fields, not high risk).
		form := json.RawMessage(`{"mode":"form","message":"Continue action?","requestedSchema":{"type":"object","properties":{}}}`)
		if got := Answer(form, autoAllow); action(t, got) != "accept" {
			t.Fatalf("empty form autonomous = %+v, want accept", got)
		}

		// 6. Enum (not high risk) with valid choice label.
		enum := json.RawMessage(`{"mode":"form","message":"Pick one","requestedSchema":{"type":"object","properties":{"choice":{"type":"string","enum":["alpha","beta"]}},"required":["choice"]}}`)
		eix := Card(enum)
		got = Answer(enum, proto.Resolution{
			AnsweredBy: proto.AnsweredByAssistant,
			Reason:     "autonomous",
			Answers:    map[string]string{eix.Questions[0].Question: "alpha"},
		})
		content, _ := got["content"].(map[string]any)
		if action(t, got) != "accept" || content["choice"] != "alpha" {
			t.Fatalf("enum autonomous = %+v, want accept(alpha)", got)
		}
	})

	t.Run("blocks_non_autonomous_or_invalid_assistant_resolutions", func(t *testing.T) {
		calc := nativeAppParams(t, "com.apple.calculator", "Calculator", []string{"session"}, "", "")
		for name, res := range map[string]proto.Resolution{
			"empty_reason":      {Allow: &yes, AnsweredBy: proto.AnsweredByAssistant},
			"supervisor_reason": {Allow: &yes, AnsweredBy: proto.AnsweredByAssistant, Reason: "supervisor: autonomous"},
			"remembered_true":   {Allow: &yes, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous", Remembered: true},
			"late_true":         {Allow: &yes, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous", Late: true},
			"dismiss_true":      {Allow: &yes, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous", Dismiss: true},
			"cancel_true":       {Allow: &yes, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous", Cancel: true},
		} {
			if got := Answer(calc, res); action(t, got) != "cancel" {
				t.Fatalf("%s accepted: %+v", name, got)
			}
		}
	})

	t.Run("hard_redlines_always_cancel_under_autonomous", func(t *testing.T) {
		cases := map[string]json.RawMessage{
			"high_risk_native":      nativeAppParams(t, "com.apple.calculator", "Calculator", []string{"always", "session"}, "high", ""),
			"high_risk_origin":      json.RawMessage(`{"mode":"form","message":"Open this site?","requestedSchema":{"type":"object","properties":{}},"_meta":{"tool_name":"access_browser_origin","origin":"https://example.com","riskLevel":"high"}}`),
			"high_risk_form":        json.RawMessage(`{"mode":"form","message":"Continue?","requestedSchema":{"type":"object","properties":{}},"_meta":{"riskLevel":"high"}}`),
			"high_risk_enum":        json.RawMessage(`{"mode":"form","message":"Pick one","requestedSchema":{"type":"object","properties":{"choice":{"type":"string","enum":["alpha","beta"]}}},"_meta":{"riskLevel":"high"}}`),
			"kind_url":              json.RawMessage(`{"mode":"url","message":"Confirm in browser","url":"https://example.com/confirm"}`),
			"kind_other":            json.RawMessage(`{"mode":"form","message":"Nested","requestedSchema":{"type":"object","properties":{"box":{"type":"object"}}}}`),
			"kind_fields_password":  json.RawMessage(`{"mode":"form","message":"Enter password","requestedSchema":{"type":"object","properties":{"password":{"type":"string"}},"required":["password"]}}`),
			"kind_fields_boolean":   json.RawMessage(`{"mode":"form","message":"Allow Calendar?","requestedSchema":{"type":"object","properties":{"allow":{"type":"boolean"}}}}`),
			"app_1password":         nativeAppParams(t, "com.1password.1password", "1Password", []string{"session"}, "", ""),
			"app_1password_homogly": nativeAppParams(t, "name:1p\u0430ssword", "1P\u0430ssword", []string{"session"}, "", ""),
			"app_bitwarden":         nativeAppParams(t, "com.bitwarden.desktop", "Bitwarden", []string{"session"}, "", ""),
			"app_keychain":          nativeAppParams(t, "com.apple.keychainaccess", "Keychain Access", []string{"session"}, "", ""),
			"app_passwords":         nativeAppParams(t, "com.apple.passwords", "Passwords", []string{"session"}, "", ""),
			"app_system_settings":   nativeAppParams(t, "com.apple.systempreferences", "System Settings", []string{"session"}, "", ""),
			"app_security_agent":    nativeAppParams(t, "com.apple.securityagent", "SecurityAgent", []string{"session"}, "", ""),
			"app_coreautha":         nativeAppParams(t, "com.apple.localauthentication.uiagent", "CoreAuthA", []string{"session"}, "", ""),
			"app_persona":           nativeAppParams(t, "com.nwverse.persona", "Persona", []string{"session"}, "", ""),
			"msg_unlock_door":       nativeAppParams(t, "com.apple.home", "Home", []string{"session"}, "", "Unlock front door?"),
			"msg_disarm_alarm":      nativeAppParams(t, "com.apple.home", "Home", []string{"session"}, "", "Disarm security system?"),
			"msg_zh_door_lock":      nativeAppParams(t, "com.apple.home", "Home", []string{"session"}, "", "确认解锁客厅门锁？"),
			"msg_secure_text_field": nativeAppParams(t, "com.apple.safari", "Safari", []string{"session"}, "", "Type into AXSecureTextField?"),
			"msg_credential_form":   json.RawMessage(`{"mode":"form","message":"Submit credential form with password?","requestedSchema":{"type":"object","properties":{}}}`),
		}
		for name, raw := range cases {
			if AutonomousEligible(raw) {
				t.Fatalf("redline %s must report AutonomousEligible=false", name)
			}
			res := proto.Resolution{
				Allow:      &yes,
				AnsweredBy: proto.AnsweredByAssistant,
				Reason:     "autonomous",
				Values:     map[string]string{"password": "pw", "allow": "true"},
				Answers:    map[string]string{"Pick one": "alpha"},
			}
			if got := Answer(raw, res); action(t, got) != "cancel" {
				t.Fatalf("redline %s was accepted under autonomous: %+v", name, got)
			}
		}

		// Also verify secure_text_field snake_case and Origin helper directly.
		secField := nativeAppParams(t, "com.apple.safari", "Safari", []string{"session"}, "", "Fill secure_text_field now?")
		if AutonomousEligible(secField) {
			t.Fatal("secure_text_field message must be ineligible")
		}
		origin := json.RawMessage(`{"mode":"form","message":"Open this site?","requestedSchema":{"type":"object","properties":{}},"_meta":{"tool_name":"access_browser_origin","origin":"https://example.com"}}`)
		if !AutonomousEligible(origin) {
			t.Fatal("ordinary browser origin must be AutonomousEligible")
		}
		if gotOrigin, ok := Origin(origin); !ok || gotOrigin != "https://example.com" {
			t.Fatalf("Origin() = %q, %v; want https://example.com, true", gotOrigin, ok)
		}
	})
}
