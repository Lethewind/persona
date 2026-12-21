package supervisequeue

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestReadonlyStopTextFormatsClosedCodes(t *testing.T) {
	text := ReadonlyStopText(i18n.En, assistantwire.NewReadonlyStopDetails("PowerShell", "write_denied"))
	if !strings.Contains(text, "PowerShell") || !strings.Contains(text, "mutating tool") {
		t.Fatalf("unexpected formatted text: %q", text)
	}
	unknown := ReadonlyStopText(i18n.En, assistantwire.NewReadonlyStopDetails("rm -rf /", "raw_secret"))
	if strings.Contains(unknown, "rm -rf") || strings.Contains(unknown, "raw_secret") {
		t.Fatalf("uncontrolled values leaked into alert text: %q", unknown)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, reason := range []string{"deny_cd_chain", "deny_tool_not_readonly", "deny_plan_mode", "unavailable"} {
			rendered := ReadonlyStopText(lang, assistantwire.NewReadonlyStopDetails("EnterPlanMode", reason))
			if strings.Contains(rendered, "node-dispatch-readonly.") || strings.Contains(rendered, "unknown category") || strings.Contains(rendered, "未知类别") || strings.Contains(rendered, "不明な分類") {
				t.Fatalf("%s %s fell back or missed translation: %q", lang, reason, rendered)
			}
		}
	}
}
