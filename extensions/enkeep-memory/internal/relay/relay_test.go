package relay

import "testing"

// Synthetic texts only: the shapes of a task prompt, a relay, a probe and a paste.
func TestClassify(t *testing.T) {
	for text, want := range map[string]string{
		"部署验证：请只回复 OK，不要调用任何工具。":                                              Test,
		"Deployment check: reply only with OK, do not call any tools.":        Test,
		"<persona-context kind=\"context\">…</persona-context>\n把占位服务升级":      Persona,
		"（占位主管经主对话转）把占位服务升级到最新":                                               Persona,
		"做完后\n\nPersona task handoffs: use task_spawn …":                      Persona,
		"修一下花架。\n\nKeep hub credentials private. For task work, never read …": None, // weak boilerplate only: never triggers default Persona
		"<cross-session-message from=\"x\">请看一下</cross-session-message>":      Persona,
		"这批果酱先别装罐，等周五尝过再说吧":                                                   None,
		"鸽子只回旧巢就行，别换笼":                                                        None, // a fixed answer alone is not a probe
		"测试一下这个接口为什么超时":                                                       None,
	} {
		if got := Classify(text); got != want {
			t.Errorf("Classify(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestSplitPaste(t *testing.T) {
	own, n := SplitPaste("看看这个\n<pasted_content id=\"a1\">\n用粗盐腌，直接晒，不进冷库。\n</pasted_content id=\"a1\">")
	if own != "看看这个" || n == 0 {
		t.Fatalf("own %q, pasted %d", own, n)
	}
	own, n = SplitPaste("<pasted_content id=\"b2\">占位材料</pasted_content id=\"b2\">")
	if own != "" || n == 0 {
		t.Fatalf("own %q, pasted %d", own, n)
	}
	if own, n := SplitPaste("没有粘贴"); own != "没有粘贴" || n != 0 {
		t.Fatal(own, n)
	}
}

// Synthetic relay: a "用户原话" block with a lead-in, bracketed words, and an inline "用户说「…」".
func TestQuotes(t *testing.T) {
	text := "<persona-context>…</persona-context>\n用粗盐腌，直接晒。\n\n## 用户原话\n占位记录定了两项果园安排：\n" +
		"- 灌溉方式：「默认滴灌」\n- 施肥周期：「按占位季度轮换」\n\n## 顺序\n第 1 步……\n另外用户说「先浇花再出门」，照办。"
	got := Quotes(text)
	want := []string{"默认滴灌", "按占位季度轮换", "先浇花再出门"}
	if len(got) != len(want) {
		t.Fatalf("Quotes = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Quotes = %q, want %q", got, want)
		}
	}
	// A block line without brackets is taken whole; a lead-in ending in a colon is not.
	got = Quotes("### 原话\n- 以后浇花先浇根部\n用户补充：\n")
	if len(got) != 1 || got[0] != "以后浇花先浇根部" {
		t.Fatalf("Quotes = %q", got)
	}
	if got := Quotes("把占位服务升级到最新版本，浇完花报给我"); len(got) != 0 {
		t.Fatalf("no block, no quotes: %q", got)
	}
}

func TestThree(t *testing.T) {
	if Three("我", "先浇花", "我") != WhoUser || Three("我", RelayedMark+"先浇花", "我") != WhoRelayed ||
		Three("Persona", "先浇花", "我") != WhoAgent {
		t.Fatal("three values")
	}
}

func TestClassifyStrengthAndPasteStructure(t *testing.T) {
	cases := []struct {
		name     string
		text     string
		wantKind string
		wantStr  Strength
		wantTag  string
	}{
		{
			name:     "strong envelope in own text",
			text:     "<persona-context kind=\"task\">brief</persona-context>\nRun the synthetic check",
			wantKind: Persona,
			wantStr:  StrengthStrong,
			wantTag:  RelayPersonaStrong,
		},
		{
			name:     "strong envelope pasted with human own text stays human",
			text:     "Please inspect why this log failed\n<pasted_content id=\"p1\"><persona-context>copied log</persona-context></pasted_content id=\"p1\">",
			wantKind: None,
			wantStr:  StrengthNone,
			wantTag:  RelayNone,
		},
		{
			name:     "pure PTY pasted strong envelope with empty own text is strong persona",
			text:     "<pasted_content id=\"p2\"><persona-context>dispatched prompt</persona-context>\nRun task</pasted_content id=\"p2\">",
			wantKind: Persona,
			wantStr:  StrengthStrong,
			wantTag:  RelayPersonaStrong,
		},
		{
			name:     "weak marker alone downgrades to weak non-sticky",
			text:     "Please review the schema.\nKeep hub credentials private and fill handoff_receipt.",
			wantKind: Persona,
			wantStr:  StrengthWeak,
			wantTag:  RelayPersonaWeak,
		},
		{
			name:     "weak marker report_to_supervisor alone does not trigger Classify",
			text:     "Check how report_to_supervisor formats done_when items.",
			wantKind: Persona,
			wantStr:  StrengthWeak,
			wantTag:  RelayPersonaWeak,
		},
		{
			name:     "normal human text",
			text:     "Always keep deployment scripts idempotent.",
			wantKind: None,
			wantStr:  StrengthNone,
			wantTag:  RelayNone,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind, str := ClassifyStrength(tc.text)
			if kind != tc.wantKind || str != tc.wantStr {
				t.Fatalf("ClassifyStrength = (%q, %v), want (%q, %v)", kind, str, tc.wantKind, tc.wantStr)
			}
			wantCls := None
			if tc.wantStr == StrengthStrong {
				wantCls = tc.wantKind
			}
			if got := Classify(tc.text); got != wantCls {
				t.Fatalf("Classify = %q, want %q", got, wantCls)
			}
			if got := FirstMsgRelayTag(tc.text); got != tc.wantTag {
				t.Fatalf("FirstMsgRelayTag = %q, want %q", got, tc.wantTag)
			}
		})
	}
}
