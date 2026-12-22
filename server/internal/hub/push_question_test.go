//go:build !hub_shard || hub_push

package hub

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Many choices: the first few, then how many more; long ones are clipped. No choices: the question alone.
func TestQuestionPushKeepsItShort(t *testing.T) {
	opts := []proto.QuestionOption{{Label: strings.Repeat("长", 40)}, {Label: "b"}, {Label: "c"}, {Label: "d"}, {Label: "e"}, {Label: "f"}}
	ix := proto.Interaction{Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "选哪个？", Options: opts}}}
	body, _ := alertOf(t, interactionPayloadIn(i18n.ZhHans, ix, "m1"))["body"].(string)
	lines := strings.Split(body, "\n")
	if len(lines) != 2 || !strings.HasSuffix(lines[1], " / d 等 2 个") || strings.Contains(lines[1], strings.Repeat("长", 21)) {
		t.Fatalf("body %q", body)
	}
	ix.Questions = []proto.Question{{Question: "随便说点什么？"}}
	if body := alertOf(t, interactionPayloadIn(i18n.ZhHans, ix, "m1"))["body"]; body != "随便说点什么？" {
		t.Fatalf("free-text question body %q", body)
	}
	ix.Cwd = "/home/user/.persona/health" // a health conversation's card says nothing of what it is about
	if body := alertOf(t, interactionPayloadIn(i18n.ZhHans, ix, "m1"))["body"]; strings.Contains(body.(string), "随便") {
		t.Fatalf("health card body %q", body)
	}
}

// A question's push says its choices and how many questions follow, so the lock screen tells what can be picked (#4293).
// English says "1 more question", not "1 more questions" (plural forms); Japanese reads its own text.
// A label with a line break stays on the choices' line; a blank question leaves no empty first line.
func TestQuestionPushBody(t *testing.T) {
	two := []proto.Question{{Question: "Where to?", Options: []proto.QuestionOption{{Label: "staging"}}}, {Question: "Tell the group?"}}
	three := append(append([]proto.Question(nil), two...), proto.Question{Question: "When?"})
	for _, c := range []struct {
		name string
		l    i18n.Lang
		ix   proto.Interaction
		want string
	}{
		{"zh-Hans shows its choices", i18n.ZhHans, proto.Interaction{ID: "ix_q", Kind: proto.IxQuestion, SessionTitle: "部署",
			Questions: []proto.Question{
				{Question: "这次部署到哪？", Options: []proto.QuestionOption{{Label: "测试环境"}, {Label: "生产环境"}}},
				{Question: "要不要通知群里？", Options: []proto.QuestionOption{{Label: "要"}, {Label: "不要"}}},
			}}, "这次部署到哪？\n测试环境 / 生产环境\n还有 1 个问题"},
		{"en one more", i18n.En, proto.Interaction{Kind: proto.IxQuestion, Questions: two}, "Where to?\nstaging\n1 more question"},
		{"en two more", i18n.En, proto.Interaction{Kind: proto.IxQuestion, Questions: three}, "Where to?\nstaging\n2 more questions"},
		{"ja one more", i18n.Ja, proto.Interaction{Kind: proto.IxQuestion, Questions: two}, "Where to?\nstaging\nほかに 1 問"},
		{"zh-Hans keeps its lines", i18n.ZhHans, proto.Interaction{Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "  ",
			Options: []proto.QuestionOption{{Label: "测试\n环境"}, {Label: "生产环境"}}}}}, "测试 环境 / 生产环境"},
	} {
		if body := alertOf(t, interactionPayloadIn(c.l, c.ix, "m1"))["body"]; body != c.want {
			t.Errorf("%s: body %q, want %q", c.name, body, c.want)
		}
	}
}

// A question push names the agent only when the hub knows it; a card from an agent it can't name never names a model
// (#18530, Principle 5): "Has a question", the words DESIGN_SYSTEM.md 5.6 gives a label that cannot name the agent.
func TestQuestionPushTitleNamesNoModelItCannotName(t *testing.T) {
	for _, c := range []struct {
		name string
		ix   proto.Interaction
		want map[i18n.Lang]string
	}{
		{"no agent", proto.Interaction{Kind: proto.IxQuestion},
			map[i18n.Lang]string{i18n.En: "Has a question", i18n.ZhHans: "在问你", i18n.Ja: "質問があります"}},
		{"unlabeled runtime", proto.Interaction{Kind: proto.IxQuestion, Agent: "antigravity"},
			map[i18n.Lang]string{i18n.En: "Has a question", i18n.ZhHans: "在问你", i18n.Ja: "質問があります"}},
		{"claude code", proto.Interaction{Kind: proto.IxQuestion, Agent: "claude"},
			map[i18n.Lang]string{i18n.En: "Claude has a question", i18n.ZhHans: "Claude 在问你", i18n.Ja: "Claudeから質問があります"}},
		{"codex", proto.Interaction{Kind: proto.IxQuestion, Agent: "codex"},
			map[i18n.Lang]string{i18n.En: "Codex has a question", i18n.ZhHans: "Codex 在问你", i18n.Ja: "Codexから質問があります"}},
		{"assistant", proto.Interaction{Kind: proto.IxQuestion, ToolName: "ask_user"},
			map[i18n.Lang]string{i18n.En: "Persona has a question", i18n.ZhHans: "Persona 在问你", i18n.Ja: "Personaから質問があります"}},
		{"assistant on claude code", proto.Interaction{Kind: proto.IxQuestion, Agent: "claude", ToolName: "ask_user"},
			map[i18n.Lang]string{i18n.En: "Persona has a question", i18n.ZhHans: "Persona 在问你", i18n.Ja: "Personaから質問があります"}},
		{"manager on a claude agent's behalf", proto.Interaction{Kind: proto.IxQuestion, Agent: "claude", ToolName: workCardTool},
			map[i18n.Lang]string{i18n.En: "Your call", i18n.ZhHans: "等你决定", i18n.Ja: "判断を待っています"}},
	} {
		for l, want := range c.want {
			if got := alertOf(t, interactionPayloadIn(l, c.ix, "m1"))["title"]; got != want {
				t.Errorf("%s (%s): title %q, want %q", c.name, l, got, want)
			}
		}
	}
	// A Claude Code permission card keeps its unnamed title: only the question names Claude.
	if got := alertOf(t, interactionPayloadIn(i18n.En, proto.Interaction{Kind: proto.IxPermission, Agent: "claude"}, "m1"))["title"]; got != "Needs your permission" {
		t.Errorf("claude permission title %q", got)
	}
}

// A P1 card is held while grading is on but still delivered while grading is off; P0 cards always interrupt.
func TestCardPushLevelHonoursGradingSwitch(t *testing.T) {
	for _, gradingOn := range []bool{false, true} {
		t.Run(map[bool]string{false: "off", true: "on"}[gradingOn], func(t *testing.T) {
			h, _ := gradingHub(t)
			if err := h.push.setPushGrading(context.Background(), gradingOn); err != nil {
				t.Fatal(err)
			}
			attempts := gradingAttempts(h)
			card := func(id string) proto.Interaction {
				return proto.Interaction{ID: id, MachineID: "m1", SessionID: "s1", Kind: proto.IxQuestion,
					Questions: []proto.Question{{Question: "Continue?"}}}
			}
			h.notifyInteractionAt("", card("ix_p1"), "box", false, assistantwire.LevelP1, "")
			wantP1 := 1
			if gradingOn {
				wantP1 = 0
			}
			if *attempts != wantP1 {
				t.Fatalf("P1 alert attempts = %d, want %d", *attempts, wantP1)
			}
			h.notifyInteractionAt("", card("ix_p0"), "box", false, assistantwire.LevelP0, "")
			if *attempts != wantP1+1 {
				t.Fatalf("P0 alert attempts = %d, want %d", *attempts, wantP1+1)
			}
			held := h.push.heldPushesView("", 0)
			if gradingOn {
				if len(held) != 1 || held[0].RelatedKey != "ix:ix_p1" || held[0].Reason != interceptReasonP1 {
					t.Fatalf("held pushes = %+v, want P1 only", held)
				}
			} else if len(held) != 0 {
				t.Fatalf("grading off held pushes = %+v", held)
			}
		})
	}
}
