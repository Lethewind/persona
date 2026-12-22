package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

// fakeModel answers the extension's model calls by their label, deterministically, the way a model would: it
// labels statements by their words, groups them, describes the owner's lines with one invented quote and one copied
// example (both must be refused), and writes previews.
func fakeModel(t *testing.T, p wire.ModelCompleteParams) (any, error) {
	answer := func(v any) (any, error) {
		raw, _ := json.Marshal(v)
		return wire.ModelCompleteResult{Text: string(raw), JSON: raw, Model: "fake-model", StopReason: "end_turn",
			Usage: wire.ModelUsage{InputTokens: 100, OutputTokens: 20, Requests: 1}}, nil
	}
	if len(p.Messages) != 1 || p.Messages[0].Role != "user" {
		t.Errorf("%s: every call is one user turn in a clean context, got %d messages", p.Label, len(p.Messages))
	}
	user := p.Messages[0].Content
	switch p.Label {
	case "persona.classify":
		var in []classifyIn
		if err := json.Unmarshal([]byte(user), &in); err != nil {
			t.Errorf("classify input: %v", err)
		}
		var items []map[string]any
		for _, c := range in {
			label, gen, emo, dim := "none", false, false, "other"
			switch {
			case strings.Contains(c.Said, "烦死了"):
				label, emo, dim = "style_correction", true, "length"
			case strings.Contains(c.Said, "以后") || strings.Contains(c.Said, "记住"):
				label, gen = "explicit_style", true
				dim = "format"
			case strings.Contains(c.Said, "太长") || strings.Contains(c.Said, "啰嗦"):
				label, dim = "style_correction", "length"
			case strings.Contains(c.Said, "写得好"):
				label, dim = "style_praise", "structure"
			}
			items = append(items, map[string]any{"id": c.ID, "label": label, "surface": "any", "language": "any", "dimension": dim,
				"generalizer": gen, "emotional": emo})
		}
		return answer(map[string]any{"items": items})
	case "persona.group":
		var in struct {
			Statements []groupIn `json:"statements"`
			Existing   []string  `json:"existing_rules"`
		}
		if err := json.Unmarshal([]byte(user), &in); err != nil {
			t.Errorf("group input: %v", err)
		}
		type g struct {
			rule, dim string
			match     func(string) bool
		}
		defs := []g{
			{"回答短一点，先说结论", "length", func(s string) bool { return strings.Contains(s, "太长") || strings.Contains(s, "啰嗦") }},
			{"不要用表格", "format", func(s string) bool { return strings.Contains(s, "表格") }},
			{"别说废话", "tone", func(s string) bool { return strings.Contains(s, "烦死了") }},
			{"报错先说结论", "structure", func(s string) bool { return strings.Contains(s, "报错") }},
			{"不用表情", "emoji", func(s string) bool { return strings.Contains(s, "表情") }},
		}
		var groups []map[string]any
		for _, d := range defs {
			var ev []string
			for _, st := range in.Statements {
				if d.match(st.Said) {
					ev = append(ev, st.ID)
				}
			}
			if len(ev) == 0 {
				continue
			}
			existing := -1
			for i, e := range in.Existing {
				if strings.Contains(e, d.rule) {
					existing = i
				}
			}
			groups = append(groups, map[string]any{"rule": d.rule, "dimension": d.dim, "surface": "any", "language": "any",
				"evidence": ev, "opposes": []int{}, "question": "", "existing": existing, "against": -1})
		}
		return answer(map[string]any{"groups": groups, "examples": []map[string]any{{"lang": "zh-Hans", "text": "好。先说结论：明早开会，下午空着。"}}})
	case "persona.voice":
		var in struct {
			Setting  string     `json:"setting"`
			Messages []sampleIn `json:"messages"`
		}
		if err := json.Unmarshal([]byte(user), &in); err != nil {
			t.Errorf("voice input: %v", err)
		}
		if in.Setting != "familiar" && in.Setting != "formal" {
			t.Errorf("voice call without its setting: %q", in.Setting)
		}
		copied := ""
		if len(in.Messages) > 0 {
			copied = in.Messages[0].Text
		}
		// Each setting gets one trait quoting the other setting's line: it must be refused.
		if in.Setting == "familiar" {
			return answer(map[string]any{
				"traits": []map[string]any{
					{"rule": "熟人面前句尾带“哈”", "language": "zh", "quotes": []string{"我看下哈"}},
					{"rule": "句子短，常不加标点，用空格断开", "language": "zh", "quotes": []string{"开 改到下午了", "好的我看下哈"}},
					{"rule": "同步进度一句话说完", "language": "zh", "quotes": []string{"登录联调完了"}},
				},
				"examples": []map[string]any{{"lang": "zh-Hans", "text": "行 明天上午给你"}, {"lang": "zh-Hans", "text": copied}},
				"never":    []string{"从不用感叹号"},
			})
		}
		return answer(map[string]any{
			"traits": []map[string]any{
				{"rule": "群里同步进度一句话说完，不加客套", "language": "zh", "quotes": []string{"登录联调完了", unknownLine}},
				{"rule": "英文完整，首字母大写", "language": "en", "quotes": []string{"Thanks, merged."}},
				{"rule": "句尾爱带“哈”", "language": "zh", "quotes": []string{"我看下哈"}},
			},
			"examples": []map[string]any{{"lang": "en", "text": "Done. One follow-up remains; I'll post it tomorrow."}, {"lang": "zh-Hans", "text": copied}},
			"never":    []string{"从不用表情"},
		})
	case "persona.preview":
		return wire.ModelCompleteResult{Text: "试写：" + firstRunes(user, 12), Model: "fake-model", StopReason: "end_turn",
			Usage: wire.ModelUsage{InputTokens: 50, OutputTokens: 10, Requests: 1}}, nil
	case "persona.blind":
		return wire.ModelCompleteResult{Text: "生成的一句 " + fmt.Sprint(len(user)), Model: "fake-model", StopReason: "end_turn",
			Usage: wire.ModelUsage{InputTokens: 50, OutputTokens: 10, Requests: 1}}, nil
	}
	t.Errorf("unexpected model call %q", p.Label)
	return nil, fmt.Errorf("unexpected")
}

func firstRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}
