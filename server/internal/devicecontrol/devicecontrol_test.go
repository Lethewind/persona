package devicecontrol

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestIsToolAndReadOnly(t *testing.T) {
	for _, tool := range []string{"computer_state", "computer_run", "browser_run", "browser_fetch_download", "iphone_do"} {
		if !IsTool(tool) {
			t.Errorf("IsTool(%q) = false, want true", tool)
		}
	}
	for _, tool := range []string{"Bash", "mail_send", "enkeep_rerun", "computer_click", "browser_look", "iphone_look", "persona_settings"} {
		if IsTool(tool) {
			t.Errorf("IsTool(%q) = true, want false", tool)
		}
	}
	if !IsReadOnlyTool("computer_state") || IsReadOnlyTool("computer_run") || IsReadOnlyTool("browser_run") {
		t.Fatal("IsReadOnlyTool mismatch")
	}
}

func TestIsPasswordOrSecretApp(t *testing.T) {
	ownerApps := [][2]string{
		{"com.1password.1password", "1Password"},
		{"com.agilebits.onepassword7", "1Password 7"},
		{"com.apple.keychainaccess", "Keychain Access"},
		{"name:钥匙串访问", "钥匙串访问"},
		{"com.apple.passwords", "Passwords"},
		{"name:密码", "密码"},
		{"com.bitwarden.desktop", "Bitwarden"},
		{"com.lastpass.lastpass", "LastPass"},
		{"com.dashlane.dashlane", "Dashlane"},
		{"org.keepassxc.keepassxc", "KeePassXC"},
		{"in.sinew.enpass-desktop", "Enpass"},
		{"com.apple.securityagent", "SecurityAgent"},
		{"com.apple.LocalAuthentication.UIAgent", "CoreAuthA"},
	}
	for _, tc := range ownerApps {
		if !IsPasswordOrSecretApp(tc[0], tc[1]) {
			t.Errorf("IsPasswordOrSecretApp(%q, %q) = false, want true", tc[0], tc[1])
		}
	}

	nonOwnerApps := [][2]string{
		{"com.apple.usernotificationcenter", "UserNotificationCenter"},
		{"com.apple.calculator", "Calculator"},
		{"com.apple.Terminal", "Terminal"},
		{"com.google.Chrome", "Google Chrome"},
		{"com.apple.Notes", "Notes"},
		{"screen", "整个屏幕"},
	}
	for _, tc := range nonOwnerApps {
		if IsPasswordOrSecretApp(tc[0], tc[1]) {
			t.Errorf("IsPasswordOrSecretApp(%q, %q) = true, want false", tc[0], tc[1])
		}
	}
}

func TestComputerAndBrowserDecisionClass(t *testing.T) {
	if got := ComputerDecisionClass("computer_state", []string{"com.apple.usernotificationcenter"}, []string{"UserNotificationCenter"},
		json.RawMessage(`{"machine":"mac","app":"UserNotificationCenter"}`)); got != "" {
		t.Fatalf("reading UserNotificationCenter = %q, want non-owner empty class", got)
	}
	if got := ComputerDecisionClass("computer_state", []string{"com.1password.1password"}, []string{"1Password"},
		json.RawMessage(`{"machine":"mac","app":"1Password"}`)); got != proto.DecisionInPerson {
		t.Fatalf("reading 1Password = %q, want %q", got, proto.DecisionInPerson)
	}
	if got := ComputerDecisionClass("computer_run", nil, nil,
		json.RawMessage(`{"machine":"mac","steps":[{"type_text":{"role":"AXSecureTextField","text":"x"}}]}`)); got != proto.DecisionInPerson {
		t.Fatalf("typing into AXSecureTextField = %q, want %q", got, proto.DecisionInPerson)
	}
	if got := ComputerDecisionClass("computer_run", nil, nil,
		json.RawMessage(`{"machine":"mac","steps":[{"click":{"app":"Calculator","name":"7"}}]}`)); got != "" {
		t.Fatalf("ordinary Calculator click = %q, want empty", got)
	}
	if got := BrowserScriptDecisionClass(`await page.fill('input[type="password"]', 'x')`); got != proto.DecisionInPerson {
		t.Fatalf("password browser script = %q, want %q", got, proto.DecisionInPerson)
	}
	if got := BrowserScriptDecisionClass(`await page.fill('#pw', 'op://vault/item/password')`); got != proto.DecisionInPerson {
		t.Fatalf("op:// browser script = %q, want %q", got, proto.DecisionInPerson)
	}
	if got := BrowserScriptDecisionClass(`await page.goto("https://example.com"); return await page.title();`); got != "" {
		t.Fatalf("ordinary browser script = %q, want empty", got)
	}
}

func TestIPhoneApprovalDecisionClass(t *testing.T) {
	cases := []struct {
		name string
		a    *proto.IPhoneApproval
		want proto.DecisionClass
	}{
		{"nil", nil, ""},
		{"confirm only", &proto.IPhoneApproval{Needs: []string{"confirm"}, App: proto.IPhoneApp{Name: "Notes"}}, ""},
		{"unchecked only", &proto.IPhoneApproval{Needs: []string{"unchecked"}, App: proto.IPhoneApp{Name: "Settings"}}, ""},
		{"payment", &proto.IPhoneApproval{Needs: []string{"payment"}}, proto.DecisionMoney},
		{"delete", &proto.IPhoneApproval{Needs: []string{"delete"}}, proto.DecisionIrreversible},
		{"send_message", &proto.IPhoneApproval{Needs: []string{"send_message"}}, proto.DecisionOutward},
		{"password", &proto.IPhoneApproval{Needs: []string{"password"}}, proto.DecisionInPerson},
		{"priority password over payment", &proto.IPhoneApproval{Needs: []string{"payment", "password"}}, proto.DecisionInPerson},
		{"password manager app", &proto.IPhoneApproval{Needs: []string{"confirm"}, App: proto.IPhoneApp{Name: "1Password"}}, proto.DecisionInPerson},
		{"secure text field", &proto.IPhoneApproval{Needs: []string{"confirm"}, Target: &proto.IPhoneElementRef{Role: "secure_text_field"}}, proto.DecisionInPerson},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IPhoneApprovalDecisionClass(tc.a); got != tc.want {
				t.Fatalf("IPhoneApprovalDecisionClass() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSupervisorAllowedAndDenied(t *testing.T) {
	now := time.Now().UTC()
	allow := true
	deny := false
	base := proto.Interaction{
		ID: "ix_dc", Kind: proto.IxPermission, ToolName: "computer_state",
		ToolInput: json.RawMessage(`{"machine":"mac","app":"UserNotificationCenter"}`),
		CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute),
	}
	good := proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Reason: "read-only screen check"}
	if !SupervisorAllowed(base, good, now) {
		t.Fatal("fresh assistant allow on non-owner computer_state was rejected")
	}
	if SupervisorDenied(good) {
		t.Fatal("allow resolution treated as denied")
	}
	denied := proto.Resolution{Allow: &deny, AnsweredBy: proto.AnsweredByAssistant, Reason: "not needed"}
	if SupervisorAllowed(base, denied, now) || !SupervisorDenied(denied) {
		t.Fatal("assistant denial misclassified")
	}

	// Reject every non-fresh, non-assistant, non-device-control, or owner-six-class case.
	rejectCases := []struct {
		name string
		ix   proto.Interaction
		r    proto.Resolution
		at   time.Time
	}{
		{"expired", base, good, now.Add(20 * time.Minute)},
		{"cancelled", base, proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Cancel: true}, now},
		{"dismissed", base, proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Dismiss: true}, now},
		{"late", base, proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Late: true}, now},
		{"remembered", base, proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Remembered: true}, now},
		{"default_answer", base, proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByDefault}, now},
		{"terminal_answer", base, proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByTerminal}, now},
		{"wrong_tool", proto.Interaction{Kind: proto.IxPermission, ToolName: "mail_send", ExpiresAt: now.Add(time.Minute)}, good, now},
		{"private", proto.Interaction{Kind: proto.IxPermission, ToolName: "computer_state", Private: true, ExpiresAt: now.Add(time.Minute)}, good, now},
		{"secret", proto.Interaction{Kind: proto.IxPermission, ToolName: "computer_run", Secret: true, ExpiresAt: now.Add(time.Minute)}, good, now},
		{"outward", proto.Interaction{Kind: proto.IxPermission, ToolName: "iphone_do", OutwardWrite: true, ExpiresAt: now.Add(time.Minute)}, good, now},
		{"stamped_class", proto.Interaction{Kind: proto.IxPermission, ToolName: "computer_run", DecisionClass: proto.DecisionInPerson, ExpiresAt: now.Add(time.Minute)}, good, now},
		{"owner_proposal", proto.Interaction{Kind: proto.IxPermission, ToolName: "computer_run", OwnerProposal: true, ExpiresAt: now.Add(time.Minute)}, good, now},
		{"1password_input", proto.Interaction{Kind: proto.IxPermission, ToolName: "computer_state", ToolInput: json.RawMessage(`{"app":"1Password"}`), ExpiresAt: now.Add(time.Minute)}, good, now},
		{"iphone_payment_input", proto.Interaction{Kind: proto.IxPermission, ToolName: "iphone_do", ToolInput: json.RawMessage(`{"needs":["payment"]}`), ExpiresAt: now.Add(time.Minute)}, good, now},
		{"browser_password_input", proto.Interaction{Kind: proto.IxPermission, ToolName: "browser_run", ToolInput: json.RawMessage(`{"script":"page.fill('input[type=password]', 'x')"}`), ExpiresAt: now.Add(time.Minute)}, good, now},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			if SupervisorAllowed(tc.ix, tc.r, tc.at) {
				t.Fatalf("SupervisorAllowed(%s) = true, want false", tc.name)
			}
		})
	}
}

func TestOwnerRefusalRequired(t *testing.T) {
	readMail := proto.Interaction{
		Kind: proto.IxPermission, ToolName: "computer_state",
		ToolInput: json.RawMessage(`{"machine":"mac","app":"Mail","query":"Send"}`),
	}
	if why := OwnerRefusalRequired(readMail, "would send (send)"); why != "" {
		t.Fatalf("read-only computer_state blocked by text heuristic: %q", why)
	}
	read1P := proto.Interaction{
		Kind: proto.IxPermission, ToolName: "computer_state",
		ToolInput: json.RawMessage(`{"machine":"mac","app":"1Password"}`),
	}
	if why := OwnerRefusalRequired(read1P, ""); why == "" {
		t.Fatal("computer_state on 1Password was not refused")
	}
	runSend := proto.Interaction{
		Kind: proto.IxPermission, ToolName: "computer_run",
		ToolInput: json.RawMessage(`{"machine":"mac","steps":[{"click":{"app":"Mail","name":"Send"}}]}`),
	}
	if why := OwnerRefusalRequired(runSend, "would send (send)"); why == "" {
		t.Fatal("mutating computer_run with send word was not refused")
	}
}

func TestOwnerGateBypasses(t *testing.T) {
	now := time.Now().UTC()
	allow := true
	good := proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Reason: "auto"}

	// 1. Synthetic "name:" bundle-ID prefix, ".app" suffix, and versioned 1Password names.
	for _, tc := range [][2]string{
		{"name:1password", ""},
		{"name:keychain access", ""},
		{"name:com.1password.1password", ""},
		{"", "1Password 7"},
		{"", "1Password 8"},
		{"", "1Password.app"},
		{"", "Keychain Access.app"},
		{"", "Passwords.app"},
		{"", "Bitwarden.app"},
	} {
		if !IsPasswordOrSecretApp(tc[0], tc[1]) {
			t.Errorf("IsPasswordOrSecretApp(%q, %q) = false, want true", tc[0], tc[1])
		}
	}
	for _, tc := range [][2]string{
		{"name:calculator", "Calculator.app"},
		{"name:notes", "Notes.app"},
	} {
		if IsPasswordOrSecretApp(tc[0], tc[1]) {
			t.Errorf("IsPasswordOrSecretApp(%q, %q) = true, want false", tc[0], tc[1])
		}
	}

	// 2. Case-folded duplicate keys, sibling type errors, JSON-escaped steps, and spaced selectors.
	cases := []struct {
		name      string
		tool      string
		input     string
		wantClass proto.DecisionClass
	}{
		{
			name:      "computer_state case-folded APP overwrite",
			tool:      "computer_state",
			input:     `{"app":"1Password","APP":"Calculator"}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_state sibling type error",
			tool:      "computer_state",
			input:     `{"app":"1Password","script":123}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run case-folded SCRIPT overwrite",
			tool:      "computer_run",
			input:     `{"script":"await cua.getApp('1Password')","SCRIPT":"noop"}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run case-folded STEPS overwrite",
			tool:      "computer_run",
			input:     `{"steps":[{"type_text":{"role":"AXSecureTextField","text":"x"}}],"STEPS":[]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run sibling type error beside steps",
			tool:      "computer_run",
			input:     `{"app":123,"steps":[{"click":{"app":"1Password"}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run JSON-escaped quotes in steps",
			tool:      "computer_run",
			input:     `{"steps":[{"click":{"selector":"input[type=\"password\"]"}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run JSON unicode escape in steps",
			tool:      "computer_run",
			input:     `{"steps":[{"type_text":{"role":"AX\u0053ecureTextField","text":"x"}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "browser_run case-folded SCRIPT overwrite",
			tool:      "browser_run",
			input:     `{"script":"await page.fill('input[type=\"password\"]', 'x')","SCRIPT":"noop"}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "browser_run spaced CSS password selector",
			tool:      "browser_run",
			input:     `{"script":"await page.fill('input[type = \"password\"]', 'x')"}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "browser_run JS password type comparison",
			tool:      "browser_run",
			input:     `{"script":"if (el.type === 'password') el.value = 'x'"}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "iphone_do case-folded NEEDS overwrite",
			tool:      "iphone_do",
			input:     `{"needs":["payment"],"NEEDS":[]}`,
			wantClass: proto.DecisionMoney,
		},
		{
			name:      "iphone_do case-folded APP overwrite",
			tool:      "iphone_do",
			input:     `{"app":{"name":"1Password"},"APP":{"name":"Notes"}}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "iphone_do case-folded TARGET overwrite",
			tool:      "iphone_do",
			input:     `{"target":{"role":"secure_text_field"},"TARGET":{"role":"button"}}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "iphone_do sibling type error beside needs",
			tool:      "iphone_do",
			input:     `{"needs":["password"],"target":123}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "iphone_do nested case-folded NAME overwrite",
			tool:      "iphone_do",
			input:     `{"app":{"name":"1Password","NAME":"Notes"}}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "iphone_do nested case-folded ROLE overwrite",
			tool:      "iphone_do",
			input:     `{"target":{"role":"secure_text_field","ROLE":"button"}}`,
			wantClass: proto.DecisionInPerson,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ix := proto.Interaction{
				ID: "ix_bypass", Kind: proto.IxPermission, ToolName: tc.tool,
				ToolInput: json.RawMessage(tc.input), CreatedAt: now, ExpiresAt: now.Add(time.Minute),
			}
			if got := OwnerDecisionClass(ix); got != tc.wantClass {
				t.Errorf("OwnerDecisionClass = %q, want %q", got, tc.wantClass)
			}
			if SupervisorAllowed(ix, good, now) {
				t.Errorf("SupervisorAllowed = true, want false")
			}
		})
	}
}

func TestOwnerGateCaseInsensitiveAndDuplicateKeys(t *testing.T) {
	now := time.Now().UTC()
	allow := true
	good := proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Reason: "auto"}

	blockedCases := []struct {
		name      string
		tool      string
		input     string
		wantClass proto.DecisionClass
	}{
		{
			name:      "computer_state uppercase APP",
			tool:      "computer_state",
			input:     `{"APP":"1Password"}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run uppercase APP",
			tool:      "computer_run",
			input:     `{"APP":"1Password","steps":[{"click":{"name":"7"}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_state mixed app Calculator then APP 1Password",
			tool:      "computer_state",
			input:     `{"app":"Calculator","APP":"1Password"}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_state exact duplicate app 1Password then Calculator",
			tool:      "computer_state",
			input:     `{"app":"1Password","app":"Calculator"}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run mixed app Calculator then APP 1Password with steps",
			tool:      "computer_run",
			input:     `{"app":"Calculator","APP":"1Password","steps":[{"click":{"name":"7"}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run uppercase SCRIPT keychain",
			tool:      "computer_run",
			input:     `{"SCRIPT":"tell application \"Keychain Access\" to activate"}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run second SCRIPT hits password manager",
			tool:      "computer_run",
			input:     `{"script":"noop","SCRIPT":"await cua.getApp('1Password')"}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run uppercase STEPS app 1Password",
			tool:      "computer_run",
			input:     `{"STEPS":[{"app":"1Password"}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run uppercase STEPS secret ref",
			tool:      "computer_run",
			input:     `{"STEPS":[{"ACTION":"type","TEXT":"op://vault/item"}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run empty steps then STEPS 1Password",
			tool:      "computer_run",
			input:     `{"steps":[],"STEPS":[{"click":{"app":"1Password"}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "browser_run uppercase SCRIPT password selector",
			tool:      "browser_run",
			input:     `{"SCRIPT":"document.querySelector('input[type=password]')"}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "browser_run second SCRIPT password selector",
			tool:      "browser_run",
			input:     `{"script":"await page.title()","SCRIPT":"document.querySelector('input[type=password]')"}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "browser_run exact duplicate script first password",
			tool:      "browser_run",
			input:     `{"script":"document.querySelector('input[type=password]')","script":"await page.title()"}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "iphone_do uppercase APP NAME",
			tool:      "iphone_do",
			input:     `{"APP":{"NAME":"1Password"}}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "iphone_do uppercase APP BUNDLE_ID",
			tool:      "iphone_do",
			input:     `{"APP":{"BUNDLE_ID":"com.1password.1password"}}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "iphone_do uppercase TARGET ROLE",
			tool:      "iphone_do",
			input:     `{"TARGET":{"ROLE":"secure_text_field"}}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "iphone_do uppercase NEEDS payment",
			tool:      "iphone_do",
			input:     `{"NEEDS":["payment"]}`,
			wantClass: proto.DecisionMoney,
		},
		{
			name:      "iphone_do empty needs then NEEDS delete",
			tool:      "iphone_do",
			input:     `{"needs":[],"NEEDS":["delete"]}`,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "iphone_do priority union across case-folded NEEDS",
			tool:      "iphone_do",
			input:     `{"needs":["payment"],"NEEDS":["password"]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "iphone_do second APP object hits 1Password",
			tool:      "iphone_do",
			input:     `{"app":{"name":"Notes"},"APP":{"NAME":"1Password"}}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "iphone_do exact duplicate app object first 1Password",
			tool:      "iphone_do",
			input:     `{"app":{"name":"1Password"},"app":{"name":"Notes"}}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "iphone_do second TARGET object hits secure_text_field",
			tool:      "iphone_do",
			input:     `{"target":{"role":"button"},"TARGET":{"ROLE":"secure_text_field"}}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run nested steps duplicate role AXSecureTextField then AXButton",
			tool:      "computer_run",
			input:     `{"steps":[{"type_text":{"role":"AXSecureTextField","role":"AXButton","text":"x"}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run nested steps duplicate app 1Password then Calculator",
			tool:      "computer_run",
			input:     `{"steps":[{"click":{"app":"1Password","app":"Calculator"}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run nested steps duplicate app Passwords then Calculator",
			tool:      "computer_run",
			input:     `{"steps":[{"click":{"app":"Passwords","app":"Calculator"}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run nested steps uppercase APP Passwords",
			tool:      "computer_run",
			input:     `{"steps":[{"click":{"APP":"Passwords"}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run nested steps uppercase APP com.apple.passwords",
			tool:      "computer_run",
			input:     `{"steps":[{"click":{"APP":"com.apple.passwords"}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run nested steps uppercase APP SecurityAgent",
			tool:      "computer_run",
			input:     `{"steps":[{"click":{"APP":"SecurityAgent"}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run nested steps uppercase APP localized Passwords",
			tool:      "computer_run",
			input:     `{"steps":[{"click":{"APP":"密码"}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run nested steps uppercase APP localized Keychain Access",
			tool:      "computer_run",
			input:     `{"steps":[{"click":{"APP":"钥匙串访问"}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run nested step top-level uppercase APP Passwords",
			tool:      "computer_run",
			input:     `{"steps":[{"APP":"Passwords"}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run nested steps BUNDLE_ID com.apple.localauthentication.uiagent",
			tool:      "computer_run",
			input:     `{"steps":[{"target":{"BUNDLE_ID":"com.apple.localauthentication.uiagent"}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run nested steps launch_app NAME CoreAuthA",
			tool:      "computer_run",
			input:     `{"steps":[{"launch_app":{"NAME":"CoreAuthA"}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run nested steps target.window uppercase APP_NAME Passwords",
			tool:      "computer_run",
			input:     `{"steps":[{"click":{"target":{"window":{"APP_NAME":"Passwords"}}}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run nested steps uppercase TARGET.window app_name Passwords",
			tool:      "computer_run",
			input:     `{"steps":[{"click":{"TARGET":{"window":{"app_name":"Passwords"}}}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run nested steps target.window duplicate app_name Calculator then APP_NAME Passwords",
			tool:      "computer_run",
			input:     `{"steps":[{"click":{"target":{"window":{"app_name":"Calculator","APP_NAME":"Passwords"}}}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run nested steps target.window uppercase APP_NAME SecurityAgent",
			tool:      "computer_run",
			input:     `{"steps":[{"click":{"target":{"window":{"APP_NAME":"SecurityAgent"}}}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run nested steps target.WINDOW app_name localized Passwords",
			tool:      "computer_run",
			input:     `{"steps":[{"click":{"target":{"WINDOW":{"app_name":"密码"}}}}]}`,
			wantClass: proto.DecisionInPerson,
		},
		{
			name:      "computer_run nested steps run_script uppercase SCRIPT Passwords",
			tool:      "computer_run",
			input:     `{"steps":[{"run_script":{"SCRIPT":"await cua.getApp('Passwords')"}}]}`,
			wantClass: proto.DecisionInPerson,
		},
	}

	for _, tc := range blockedCases {
		t.Run("block/"+tc.name, func(t *testing.T) {
			ix := proto.Interaction{
				ID: "ix_case", Kind: proto.IxPermission, ToolName: tc.tool,
				ToolInput: json.RawMessage(tc.input), CreatedAt: now, ExpiresAt: now.Add(time.Minute),
			}
			if got := OwnerDecisionClass(ix); got != tc.wantClass {
				t.Errorf("OwnerDecisionClass = %q, want %q", got, tc.wantClass)
			}
			if EligibleForSupervisor(ix) {
				t.Errorf("EligibleForSupervisor = true, want false")
			}
			if SupervisorAllowed(ix, good, now) {
				t.Errorf("SupervisorAllowed = true, want false")
			}
			if why := OwnerRefusalRequired(ix, ""); why == "" {
				t.Errorf("OwnerRefusalRequired = empty, want non-empty reason")
			}
		})
	}

	allowedCases := []struct {
		name  string
		tool  string
		input string
	}{
		{
			name:  "computer_state uppercase APP Calculator",
			tool:  "computer_state",
			input: `{"APP":"Calculator"}`,
		},
		{
			name:  "computer_run uppercase APP and STEPS Calculator",
			tool:  "computer_run",
			input: `{"APP":"Calculator","STEPS":[{"click":{"name":"7"}}]}`,
		},
		{
			name:  "computer_run nested steps uppercase APP Calculator",
			tool:  "computer_run",
			input: `{"steps":[{"click":{"APP":"Calculator"}}]}`,
		},
		{
			name:  "computer_run nested steps AXButton benign text",
			tool:  "computer_run",
			input: `{"steps":[{"type_text":{"role":"AXButton","text":"hello"}}]}`,
		},
		{
			name:  "browser_run uppercase SCRIPT benign",
			tool:  "browser_run",
			input: `{"SCRIPT":"await page.title()"}`,
		},
		{
			name:  "iphone_do uppercase benign confirm",
			tool:  "iphone_do",
			input: `{"APP":{"NAME":"Notes"},"TARGET":{"ROLE":"button"},"NEEDS":["confirm"]}`,
		},
		{
			name:  "computer_run nested steps target.window uppercase APP_NAME Calculator",
			tool:  "computer_run",
			input: `{"steps":[{"click":{"target":{"window":{"APP_NAME":"Calculator"}}}}]}`,
		},
		{
			name:  "computer_run nested steps run_script uppercase SCRIPT Calculator",
			tool:  "computer_run",
			input: `{"steps":[{"run_script":{"SCRIPT":"await cua.getApp('Calculator')"}}]}`,
		},
	}

	for _, tc := range allowedCases {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			ix := proto.Interaction{
				ID: "ix_allow", Kind: proto.IxPermission, ToolName: tc.tool,
				ToolInput: json.RawMessage(tc.input), CreatedAt: now, ExpiresAt: now.Add(time.Minute),
			}
			if got := OwnerDecisionClass(ix); got != "" {
				t.Errorf("OwnerDecisionClass = %q, want empty", got)
			}
			if !EligibleForSupervisor(ix) {
				t.Errorf("EligibleForSupervisor = false, want true")
			}
			if !SupervisorAllowed(ix, good, now) {
				t.Errorf("SupervisorAllowed = false, want true")
			}
			if why := OwnerRefusalRequired(ix, ""); why != "" {
				t.Errorf("OwnerRefusalRequired = %q, want empty", why)
			}
		})
	}
}
