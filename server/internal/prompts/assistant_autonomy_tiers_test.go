package prompts

import (
	"strings"
	"testing"
)

// The conservative confirmation clauses guided and model_led keep word for word, and autonomous replaces.
var tierConfirmClauses = []string{
	"- Require owner confirmation before outward or production writes, deletion, or spending.",
	"写操作会在手机上让用户确认。",
	"发信前会在手机上确认）",
	"改动须手机确认；",
	"需要用户澄清或作出没有专用流程的决定时，用 `ask_user`。",
	"模型推断、无人值守或跨轮弹确认卡；",
	"先查证、起草，再请用户确认。",
	"对外填 `owner_step: outward`，等用户点「开始」；`money`、`irreversible` 须点「开始」。",
}

// Text only the autonomous tier renders.
var tierAutonomousClauses = []string{
	"Under `autonomous`, make outward or production writes",
	"非密写操作由全托管闸门免卡执行并记审计",
	"全托管下发信免卡执行并记审计",
	"全托管下非敏感改动免卡执行并记审计",
	"全托管下只为物理解锁、登录或仅用户知道的信息用 `ask_user`。",
	"由全托管闸门免卡建并记审计",
	"再自行办结并汇报结果。",
	"对外填 `owner_step: outward`，全托管按策略开工记审计；`money`、`irreversible` 须点「开始」。",
}

func tierClaudeMD(tier, lang string, workGuide bool) string {
	return RenderAssistantClaudeMD(AssistantClaudeMD{
		ModelLed: tier != "guided", Autonomous: tier == "autonomous", WorkGuide: workGuide, Language: lang,
		PhoneTools: true,
	})
}

func TestTierClaudeMDGuidedAndModelLedKeepConfirmations(t *testing.T) {
	for _, lang := range []string{"", "English", "日本語"} {
		for _, workGuide := range []bool{false, true} {
			for _, tier := range []string{"guided", "model_led"} {
				got := tierClaudeMD(tier, lang, workGuide)
				for _, want := range tierConfirmClauses {
					if workGuide && strings.Contains(want, "owner_step") {
						continue // the work guide moves delegation into persona-work
					}
					if !strings.Contains(got, want) {
						t.Errorf("%s lang=%q workGuide=%v lost %q", tier, lang, workGuide, want)
					}
				}
				for _, bad := range tierAutonomousClauses {
					if strings.Contains(got, bad) {
						t.Errorf("%s lang=%q workGuide=%v gained autonomous text %q", tier, lang, workGuide, bad)
					}
				}
			}
		}
	}
}

func TestTierClaudeMDGuidedEqualsModelLedOutsideModelLedBlock(t *testing.T) {
	// Autonomous=false must not change anything the conservative branches render: guided and model_led differ only
	// in the model_led delegation block, never in the confirmation clauses the tiers share.
	for _, lang := range []string{"", "English", "日本語"} {
		guided, modelLed := tierClaudeMD("guided", lang, false), tierClaudeMD("model_led", lang, false)
		for _, clause := range tierConfirmClauses {
			if strings.Count(guided, clause) != strings.Count(modelLed, clause) {
				t.Errorf("lang=%q: %q renders differently in guided and model_led", lang, clause)
			}
		}
	}
}

func TestTierClaudeMDAutonomousDropsConflictingConfirmations(t *testing.T) {
	for _, lang := range []string{"", "English", "日本語"} {
		for _, workGuide := range []bool{false, true} {
			got := tierClaudeMD("autonomous", lang, workGuide)
			for _, bad := range tierConfirmClauses {
				if strings.Contains(got, bad) {
					t.Errorf("autonomous lang=%q workGuide=%v still says %q", lang, workGuide, bad)
				}
			}
			for _, want := range tierAutonomousClauses {
				if workGuide && strings.Contains(want, "开工") {
					continue
				}
				if !strings.Contains(got, want) {
					t.Errorf("autonomous lang=%q workGuide=%v lacks %q", lang, workGuide, want)
				}
			}
			// The hard limits stay.
			for _, want := range []string{"physical passwords/unlocks/logins/2FA", "privacy-space outbound",
				"escalation to `autonomous`", "someone else's PR", "external data", "personal_unlock", "only_owner_knows",
				"Require explicit approval for deletion and irreversible plans."} {
				if !strings.Contains(got, want) {
					t.Errorf("autonomous lang=%q workGuide=%v lost the hard limit %q", lang, workGuide, want)
				}
			}
		}
	}
}

const workerStopClause = "Before pushing code, deploying or releasing, sending messages or comments to other people, or merging or changing someone else's PR, stop and ask the user, unless the task %s is only that and says so.)"

func TestTierWorkerTemplates(t *testing.T) {
	for _, c := range []struct {
		name            string
		render          func(bool) string
		where, reportTo string
	}{
		{"task_worker", RenderTaskWorker, "above", "report a disagreement or blocker to your leader"},
		{"dispatch_task", func(a bool) string {
			return RenderDispatchTask(DispatchTask{From: "caller", FromMachine: "computer", Prompt: "Do X.", Autonomous: a})
		}, "below", "put a disagreement or blocker in your final reply"},
	} {
		stop := strings.Replace(workerStopClause, "%s", c.where, 1)
		guided, auto := c.render(false), c.render(true)
		if !strings.Contains(guided, stop) {
			t.Errorf("%s: the non-autonomous text lost its original stop-and-ask clause:\n%s", c.name, guided)
		}
		if strings.Contains(guided, "autonomous") {
			t.Errorf("%s: autonomous text leaked into the non-autonomous brief:\n%s", c.name, guided)
		}
		if strings.Contains(auto, "stop and ask the user") {
			t.Errorf("%s: the autonomous brief still tells the agent to stop and ask:\n%s", c.name, auto)
		}
		for _, want := range []string{c.reportTo, "Never merge or change someone else's PR", "physical passwords, unlocks, logins or 2FA"} {
			if !strings.Contains(auto, want) {
				t.Errorf("%s: the autonomous brief lacks %q:\n%s", c.name, want, auto)
			}
		}
		if c.name == "task_worker" {
			for _, want := range []string{
				"Run the checks for what you changed once, and the full affected-area suite once at the end",
				"do not re-run passing checks or benchmark unless done_when asks",
				"list other work worth doing in your done report and leave it alone",
				"For a hard-to-reproduce bug or a risky migration, check as much as you need.",
			} {
				if !strings.Contains(guided, want) || !strings.Contains(auto, want) {
					t.Errorf("%s: both tiers must carry %q:\n%s\n%s", c.name, want, guided, auto)
				}
			}
		}
		// Only the closing clause differs.
		if g, a := strings.SplitN(guided, "Before pushing code", 2)[0], strings.SplitN(auto, "Persona runs in the `autonomous` tier", 2)[0]; g != a {
			t.Errorf("%s: the tiers differ before the closing clause:\n%q\n%q", c.name, g, a)
		}
	}
}
