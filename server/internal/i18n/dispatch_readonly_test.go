package i18n

import (
	"strings"
	"testing"
)

func TestReadonlyGateGuidance(t *testing.T) {
	for _, lang := range []Lang{"en", "zh-Hans", "ja"} {
		msg := T(lang, "node-dispatch-readonly.deny_gate_not_readonly", Args{"subject": "example"})
		if !strings.Contains(msg, "example") || strings.Count(msg, "report_to_supervisor") != 1 {
			t.Errorf("%s: %s", lang, msg)
		}
		if lang == "en" && strings.Count(msg, "request a writable") != 1 {
			t.Errorf("expected one request: %s", msg)
		}
	}
}

func TestCDChainGuidanceRendersInAllLanguages(t *testing.T) {
	for _, lang := range []Lang{"en", "zh-Hans", "ja"} {
		msg := T(lang, "node-dispatch-readonly.deny_cd_chain", Args{"subject": "cd"})
		if msg == "node-dispatch-readonly.deny_cd_chain" || !strings.Contains(msg, "cd") {
			t.Errorf("%s: deny_cd_chain did not render: %q", lang, msg)
		}
		if strings.Count(msg, "report_to_supervisor") != 1 {
			t.Errorf("%s: expected exactly one report_to_supervisor guidance: %s", lang, msg)
		}
	}
}

func TestReadonlyDenialAvoidsUnmountedToolNames(t *testing.T) {
	keys := []string{
		"write_denied", "deny_plan_mode", "deny_tool_not_readonly", "unavailable",
		"deny_shell_syntax", "deny_cd_chain", "deny_command_unproven",
		"deny_protected_path", "deny_gate_not_readonly",
		"retry_stopped", "supervisor_alert", "powershell_denied",
	}
	for _, lang := range []Lang{"en", "zh-Hans", "ja"} {
		for _, k := range keys {
			fullKey := "node-dispatch-readonly." + k
			msg := T(lang, fullKey, Args{"subject": "Edit"})
			if msg == fullKey {
				t.Errorf("%s: missing key %s", lang, fullKey)
			}
			for _, forbidden := range []string{"Grep", "Glob"} {
				if strings.Contains(msg, forbidden) {
					t.Errorf("%s %s must not hardcode potentially unmounted tool %q: %s", lang, k, forbidden, msg)
				}
			}
		}
	}
}
