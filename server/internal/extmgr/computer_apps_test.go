package extmgr

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCallApps(t *testing.T) {
	for _, c := range []struct {
		name, app, script, steps string
		want                     string
		whole                    bool
	}{
		{"computer_state", "", "", "", wholeScreen, true},
		{"computer_state", "Calculator", "", "", "Calculator", true},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); const b = await cua.getApp('Notes');`, "", "Calculator,Notes", true},
		{"computer_run", "", `const a = await cua.getApp(name);`, "", "", false},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); const b = await cua.getApp(other);`, "", "Calculator", false},
		{"computer_run", "", `return 1`, "", "", false},
		{"computer_run", "", "", `[{"click": {"app": "Calculator", "name": "6"}}, {"click": {"app": "Calculator", "name": "7"}}]`, "Calculator", true},
		{"computer_run", "Notes", "", `[{"tool": "press_key", "args": {"key": "return"}}]`, "Notes", true},
		{"computer_run", "", "", `[{"tool": "press_key", "args": {"key": "return"}}]`, "", false},
		// An app the call opens is one it touches, not the call's default app.
		{"computer_run", "Calculator", "", `[{"launch_app": {"name": "Terminal"}}]`, "Terminal", true},
		{"computer_run", "Calculator", "", `[{"tool": "launch_app", "args": {"name": "Terminal"}}, {"click": {"name": "7"}}]`, "Terminal,Calculator", true},
		{"computer_run", "", "", `[{"launch_app": {"bundle_id": "com.apple.Terminal"}}]`, "com.apple.Terminal", true},
		{"computer_run", "Calculator", "", `[{"launch_app": {}}, {"click": {"name": "7"}}]`, "Calculator", false},
		{"computer_run", "Calculator", "", `[{"tool": "launch_app"}]`, "", false},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); await cua.launch("Terminal");`, "", "Calculator,Terminal", true},
		{"computer_run", "", `await cua.launch('Terminal'); return 1`, "", "Terminal", true},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); await cua.launch(name);`, "", "Calculator", false},
		// JavaScript allows space and comments before the call's parentheses, and a computed callee: those calls
		// are not read, so the script's apps are unknown and it is asked about every time, however many apps of it
		// were read. An always-allowed Calculator must not make them run without a card.
		{"computer_run", "", `const a = await cua.getApp("Calculator"); const b = await cua.getApp ("Terminal"); await b.click();`, "", "Calculator", false},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); const b = await cua.getApp/*x*/("Terminal"); await b.click();`, "", "Calculator", false},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); const b = await cua["getApp"]("Terminal"); await b.click();`, "", "Calculator", false},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); await cua.launch ("Terminal");`, "", "Calculator", false},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); await cua.launch/*x*/("Terminal");`, "", "Calculator", false},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); const f = cua.launch; await f("Terminal");`, "", "Calculator", false},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); await cua.getApp("Term\u0069nal");`, "", "Calculator", false},
	} {
		apps, whole := callApps(c.name, c.app, c.script, json.RawMessage(c.steps))
		if strings.Join(apps, ",") != c.want || whole != c.whole {
			t.Errorf("%s %q %q %q: %v %v, want %q %v", c.name, c.app, c.script, c.steps, apps, whole, c.want, c.whole)
		}
	}
}

// The first time an app is operated on a Mac the phone is asked; "Always allow" keeps it (by bundle id) until removed.
// Developer terminals may also be explicitly remembered by the user and later revoked; password managers, Keychain,
// System Settings, system prompts and Persona are asked every time with no "Always allow". A script whose apps cannot
// all be read is refused (#4336).
func TestComputerAppsAreAskedOnce(t *testing.T) {
	h, _ := extensionTestHub(t)
	h.opts.AssistantMachine = func() string { return "assistant-box" } // where the assistant's conversations run
	ctx := context.Background()
	mux := h.routes()
	_, seen := computerMac(t, h, "mac")
	deskOf(h) // the cards wait on the phone (the hub's queue) until answered
	if err := h.extensions.reg.SetEnabled(ctx, cuaExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, cuaExtensionID, json.RawMessage(`{"machines": ["mac"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	run := func(steps string) chan proto.ToolResult {
		out := make(chan proto.ToolResult, 1)
		go func() {
			out <- h.callComputerTool(ctx, "conv1234", "computer_run", json.RawMessage(`{"machine": "mac", "steps": `+steps+`}`))
		}()
		return out
	}
	calc := `[{"click": {"app": "Calculator", "name": "6"}}]`

	deskOf(h)
	done := run(calc)
	card := answerCard(t, h, true, true)
	if !strings.Contains(card.Summary, "「Calculator」") || card.AlwaysLabel != "以后操作「Calculator」不再问" {
		t.Fatalf("asked about Calculator, with 一直允许: %+v", card)
	}
	// In the conversation that operates the Mac: there the chat shows the card (#2558).
	if card.SessionID != "conv1234" || card.MachineID != "assistant-box" {
		t.Fatalf("card of %s/%s, not the assistant's conversation", card.MachineID, card.SessionID)
	}
	if res := <-done; res.IsError {
		t.Fatalf("%+v", res)
	}
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if res := h.callComputerTool(short, "conv1234", "computer_run", json.RawMessage(`{"machine": "mac", "steps": `+calc+`}`)); res.IsError {
		t.Fatalf("always allowed: not asked again: %+v", res)
	}
	// Calculator is allowed, but a call in it that opens Terminal still asks about Terminal on first use,
	// offering AlwaysLabel; declining Always keeps asking on the next call.
	for _, args := range []string{
		`{"machine": "mac", "app": "Calculator", "steps": [{"launch_app": {"name": "Terminal"}}]}`,
		`{"machine": "mac", "script": "const a = await cua.getApp(\"Calculator\"); await cua.launch(\"Terminal\"); return 1"}`,
	} {
		done := make(chan proto.ToolResult, 1)
		go func() { done <- h.callComputerTool(ctx, "conv1234", "computer_run", json.RawMessage(args)) }()
		if card := answerCard(t, h, true, false); !strings.Contains(card.Summary, "「Terminal」") || strings.Contains(card.Summary, "Calculator") || card.AlwaysLabel != "以后操作「Terminal」不再问" {
			t.Fatalf("%s: asked about Terminal alone, with 一直允许: %+v", args, card)
		}
		if res := <-done; res.IsError {
			t.Fatalf("%+v", res)
		}
	}
	// A script that hides the Terminal call from the literal reader: its apps are unknown, so it is refused before
	// any card (it could open System Settings by a computed name, #4336), even though Calculator is always allowed.
	for _, script := range []string{
		`const a = await cua.getApp("Calculator"); const b = await cua.getApp ("Terminal"); await b.click();`,
		`const a = await cua.getApp("Calculator"); await cua.launch ("Terminal");`,
		`const a = await cua.getApp(name); return 1`,
	} {
		args := `{"machine": "mac", "script": ` + strconv.Quote(script) + `}`
		_, before := seen()
		if res := h.callComputerTool(short, "conv1234", "computer_run", json.RawMessage(args)); !res.IsError ||
			!strings.Contains(res.Content[0].Text, "cua.getApp") {
			t.Fatalf("%s: an unreadable script is refused and told how to name its apps: %+v", script, res)
		}
		if _, after := seen(); len(after) != len(before) {
			t.Fatalf("%s: refused before anything ran on the Mac: %+v", script, after[len(before):])
		}
	}
	code, out := call(t, mux, "GET", "/api/v1/machines/mac/computer/apps", h.cfg.Token, "")
	apps, _ := out["apps"].([]any)
	if code != 200 || len(apps) != 1 || apps[0].(map[string]any)["bundle_id"] != "com.apple.calculator" || apps[0].(map[string]any)["name"] != "Calculator" {
		t.Fatalf("kept by bundle id: %d %v", code, out)
	}

	// Terminal can be explicitly remembered via Always allow, skips subsequent cards, and asks again once revoked.
	term := `[{"click": {"app": "Terminal", "name": "x"}}]`
	done = run(term)
	if card = answerCard(t, h, true, true); card.AlwaysLabel != "以后操作「Terminal」不再问" {
		t.Fatalf("terminal first ask should offer Always allow: %+v", card)
	}
	if res := <-done; res.IsError {
		t.Fatalf("%+v", res)
	}
	if res := h.callComputerTool(short, "conv1234", "computer_run", json.RawMessage(`{"machine": "mac", "steps": `+term+`}`)); res.IsError {
		t.Fatalf("remembered terminal should not ask again: %+v", res)
	}
	if code, out := call(t, mux, "DELETE", "/api/v1/machines/mac/computer/apps/revoke/com.apple.Terminal?expected_manager=assistant", h.cfg.Token, ""); code != 200 || len(out["apps"].([]any)) != 1 {
		t.Fatalf("revoke terminal: %d %v", code, out)
	}
	done = run(term)
	if card = answerCard(t, h, true, false); !strings.Contains(card.Summary, "「Terminal」") {
		t.Fatalf("revoked terminal should ask again: %+v", card)
	}
	if res := <-done; res.IsError {
		t.Fatalf("%+v", res)
	}
	if code, out := call(t, mux, "DELETE", "/api/v1/machines/mac/computer/apps/com.apple.calculator", h.cfg.Token, ""); code != 200 || len(out["apps"].([]any)) != 0 {
		t.Fatalf("removed: %d %v", code, out)
	}
	done = run(calc)
	answerCard(t, h, true, false)
	<-done

	if err := h.extensions.reg.SetConfig(ctx, cuaExtensionID, json.RawMessage(`{"machines": ["mac"], "app_approval": false}`), "test"); err != nil {
		t.Fatal(err)
	}
	_, before := seen()
	if res := h.callComputerTool(short, "conv1234", "computer_run", json.RawMessage(`{"machine": "mac", "steps": `+term+`}`)); res.IsError {
		t.Fatalf("turned off: nothing asked: %+v", res)
	}
	// The looks: whether Terminal runs as several processes (#7591), then at the apps and windows (#4336).
	if _, after := seen(); len(after) != len(before)+4 || after[len(before)].Tool != "list_windows" || after[len(after)-1].Tool != "run_steps" {
		t.Fatalf("turned off: no card, only the look at the apps and windows (#4336), then the call: %+v", after[len(before):])
	}
}

func TestComputerStateWholeScreenAllowedWithoutCardAndSensitiveBlocked(t *testing.T) {
	h, st := extensionTestHub(t)
	ctx := context.Background()
	_, _ = computerMac(t, h, "mac")
	if err := h.extensions.reg.SetEnabled(ctx, cuaExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, cuaExtensionID, json.RawMessage(`{"machines": ["mac"]}`), "test"); err != nil {
		t.Fatal(err)
	}

	asked := 0
	var gotCard proto.Interaction
	h.opts.Ask = func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
		asked++
		gotCard = ix
		no := false
		return proto.Resolution{Allow: &no}, nil
	}

	// 1. Read-only whole-screen computer_state runs without popping an approval card and records audit.
	res := h.callComputerTool(ctx, "conv-screen", "computer_state", json.RawMessage(`{"machine": "mac"}`))
	if res.IsError {
		t.Fatalf("whole-screen computer_state failed: %+v", res)
	}
	if asked != 0 {
		t.Fatalf("whole-screen computer_state popped %d approval card(s), want 0 (card=%+v)", asked, gotCard)
	}
	foundAudit := false
	for _, row := range st.audits() {
		if row.plugin == cuaExtensionID && row.action == "computer_state_screen_allowed" {
			foundAudit = true
			var detail map[string]any
			if err := json.Unmarshal(row.detail, &detail); err != nil {
				t.Fatalf("invalid audit detail: %v", err)
			}
			if detail["machine_id"] != "mac" || detail["tool"] != "computer_state" || detail["bundle_id"] != "screen" {
				t.Fatalf("unexpected whole-screen audit detail: %+v", detail)
			}
		}
	}
	if !foundAudit {
		t.Fatalf("whole-screen computer_state did not write audit row: %+v", st.audits())
	}

	// 2. Redline: computer_state targeting sensitive apps must still ask with no AlwaysLabel,
	// and password/keychain/system-prompt targets must stamp DecisionInPerson and reject assistant bypass.
	yes := true
	for _, tc := range []struct {
		app          string
		wantInPerson bool
	}{
		{"1Password", true},
		{"Keychain Access", true},
		{"Passwords", true},
		{"SecurityAgent", true},
		{"CoreAuthA", true},
		{"System Settings", false},
		{"Persona", false},
	} {
		asked = 0
		gotCard = proto.Interaction{}
		h.opts.Ask = func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
			asked++
			gotCard = ix
			if tc.wantInPerson {
				// Attempt autonomous bypass — must be rejected for DecisionInPerson.
				return proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}, nil
			}
			no := false
			return proto.Resolution{Allow: &no}, nil
		}
		res = h.callComputerTool(ctx, "conv-screen", "computer_state", json.RawMessage(`{"machine": "mac", "app": `+strconv.Quote(tc.app)+`}`))
		if !res.IsError {
			t.Fatalf("computer_state targeting sensitive app %q was allowed without owner approval: %+v", tc.app, res)
		}
		if asked != 1 {
			t.Fatalf("computer_state targeting %q asked %d times, want 1", tc.app, asked)
		}
		if gotCard.AlwaysLabel != "" {
			t.Fatalf("computer_state targeting %q offered AlwaysLabel=%q, want empty", tc.app, gotCard.AlwaysLabel)
		}
		if tc.wantInPerson && gotCard.DecisionClass != proto.DecisionInPerson {
			t.Fatalf("computer_state targeting %q DecisionClass=%q, want %q", tc.app, gotCard.DecisionClass, proto.DecisionInPerson)
		}
	}
}

func TestDeveloperTerminalsRememberedAndSensitiveAppsNeverRemembered(t *testing.T) {
	terminals := []approvedApp{
		{BundleID: "com.apple.terminal", Name: "Terminal"},
		{BundleID: "com.googlecode.iterm2", Name: "iTerm2"},
		{BundleID: "dev.warp.warp-stable", Name: "Warp"},
		{BundleID: "com.mitchellh.ghostty", Name: "Ghostty"},
		{BundleID: "io.alacritty", Name: "Alacritty"},
		{BundleID: "net.kovidgoyal.kitty", Name: "kitty"},
		{BundleID: "com.github.wez.wezterm", Name: "WezTerm"},
		{BundleID: "name:终端", Name: "终端"},
	}
	for _, app := range terminals {
		if askedEveryTime(app) {
			t.Errorf("developer terminal %+v should no longer be askedEveryTime", app)
		}
	}

	neverRemembered := []approvedApp{
		{BundleID: "com.1password.1password", Name: "1Password"},
		{BundleID: "com.agilebits.onepassword7", Name: "1Password"},
		{BundleID: "com.bitwarden.desktop", Name: "Bitwarden"},
		{BundleID: "com.lastpass.lastpass", Name: "LastPass"},
		{BundleID: "com.dashlane.dashlane", Name: "Dashlane"},
		{BundleID: "org.keepassxc.keepassxc", Name: "KeePassXC"},
		{BundleID: "in.sinew.enpass-desktop", Name: "Enpass"},
		{BundleID: "com.apple.passwords", Name: "Passwords"},
		{BundleID: "com.apple.keychainaccess", Name: "Keychain Access"},
		{BundleID: "com.apple.systempreferences", Name: "System Settings"},
		{BundleID: "com.apple.settings", Name: "系统设置"},
		{BundleID: "com.apple.securityagent", Name: "SecurityAgent"},
		{BundleID: "com.apple.localauthentication.uiagent", Name: "CoreAuthA"},
		{BundleID: "name:persona", Name: "Persona"},
		// Unicode homoglyph spoofing (Cyrillic 'а' U+0430 and invisible zero-width space U+200B).
		{BundleID: "name:1p\u0430ssword", Name: "1P\u0430ssword"},
		{BundleID: "name:keychain\u200b access", Name: "Keychain\u200b Access"},
		{BundleID: "name:system\u200b settings", Name: "System\u200b Settings"},
		{BundleID: "name:security\u200bagent", Name: "Security\u200bAgent"},
	}
	for _, app := range neverRemembered {
		if !askedEveryTime(app) {
			t.Errorf("sensitive app %+v must remain askedEveryTime=true", app)
		}
	}
}
