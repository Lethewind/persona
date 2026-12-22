package clean

import (
	"strings"
	"testing"
)

// Every fixture here is invented: no real message, name or address.

func TestOwnerTextKeepsHandTypedWords(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"太长了，说重点", "太长了，说重点"},
		{"  Shorter please.  ", "Shorter please."},
		{"帮我看看这段：\n> 引用别人的一大段话\n> 第二行", "帮我看看这段："},
		{"看下这个报错\n```\npanic: invented failure\n```", "看下这个报错"},
		{"以后别用表格<pasted_content id=\"x\">一大段粘贴的内容</pasted_content>", "以后别用表格"},
	}
	for _, c := range cases {
		got, why := OwnerText(c.in)
		if why != Kept || got != c.want {
			t.Errorf("OwnerText(%q) = %q, %q; want %q kept", c.in, got, why, c.want)
		}
	}
}

func TestOwnerTextDropsWhatTheOwnerDidNotType(t *testing.T) {
	cases := map[string]Reason{
		"":                                       Empty,
		"这周五前给你\n🤖 AI 代答":                        AIFooter,
		"Sure, Thursday works. (answered by AI)": AIFooter,
		"[转发] 某个通知的全文":                           Forward,
		"---------- Forwarded message ----------\nFrom: someone@example.com": Forward,
		"[语音] 今天下午三点开会":                                                      Voice,
		"[图片]":                                                               Attachment,
		"[文件] [图片]":                                                          Attachment,
		"/agent 帮我回一下":                                                       Slash,
		"https://example.com/a/b":                                            LinkOnly,
		"> 全是引用":                                                             Quote,
		"```\ncode only\n```":                                                Code,
		"<pasted_content>只有粘贴</pasted_content>":                              Pasted,
		strings.Repeat("很长的一段", 120):                                         TooLong,
	}
	for in, want := range cases {
		if _, why := OwnerText(in); why != want {
			t.Errorf("OwnerText(%.30q) = %q, want %q", in, why, want)
		}
	}
}

func TestParseDayLine(t *testing.T) {
	l, ok := ParseDayLine("09:05 我: 以后先说结论")
	if !ok || l.Time != "09:05" || l.Speaker != OwnerSpeaker || l.Text != "以后先说结论" {
		t.Fatalf("got %+v %v", l, ok)
	}
	l, ok = ParseDayLine("18:30 Alex Example：明天见\n第二行")
	if !ok || l.Speaker != "Alex Example" || l.Text != "明天见\n第二行" {
		t.Fatalf("multi-line, full-width colon: got %+v %v", l, ok)
	}
	if _, ok := ParseDayLine("# 2026-11-02"); ok {
		t.Fatal("a header is no message")
	}
}

func TestCopiedFrom(t *testing.T) {
	reply := "这里是助手上一条回复的正文，里面有一长段说明文字，会被复制回来当成主人的话发出去。"
	if !CopiedFrom("帮我改改："+reply, reply) {
		t.Fatal("a reply pasted back is copied")
	}
	if CopiedFrom("太长了，说重点", reply) {
		t.Fatal("a short own line is not copied")
	}
}

func TestLang(t *testing.T) {
	for in, want := range map[string]string{"太长了": "zh", "Keep it short.": "en", "短くして": "ja", "OK 好的": "zh", "123": ""} {
		if got := Lang(in); got != want {
			t.Errorf("Lang(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClip(t *testing.T) {
	if got := Clip("一二三四五六", 4); got != "一二三…" {
		t.Fatalf("got %q", got)
	}
	if got := Clip("short", 40); got != "short" {
		t.Fatalf("got %q", got)
	}
}

func TestScrubberRemovesFactsAndNames(t *testing.T) {
	s := NewScrubber("zh-Hans", []string{"王小明", "Alex Example", "Alex", "我"}, []string{"蓝鸟项目群"}, []string{"Bluebird"})
	in := "我听王小明说 Bluebird 的上线在蓝鸟项目群里定了 2026-12-08，预算 ¥3,000，占 35%，有问题 call 138 0000 0000 或发 me@example.com，见 https://example.com/x，@Alex 和 alex 都知道"
	out := s.Text(in)
	for _, leak := range []string{"王小明", "Bluebird", "蓝鸟项目群", "2026", "3,000", "35", "138", "example.com", "Alex", "alex"} {
		if strings.Contains(out, leak) {
			t.Errorf("scrubbed text still has %q: %s", leak, out)
		}
	}
	for _, ph := range []string{"【某人】", "【某项目】", "【某群】", "【数字】", "【邮箱】", "【链接】"} {
		if !strings.Contains(out, ph) {
			t.Errorf("scrubbed text lacks %s: %s", ph, out)
		}
	}
	if !strings.HasPrefix(out, "我听") {
		t.Errorf("a one-character name must not eat ordinary words: %s", out)
	}
}

func TestRuleScrubKeepsSmallStyleCounts(t *testing.T) {
	s := NewScrubber("en", []string{"Riley"}, nil, nil)
	got := s.Rule("At most 2 sentences; never mention Riley or 2026-12-08 or 45%")
	if !strings.Contains(got, "2 sentences") {
		t.Errorf("a style count is kept: %s", got)
	}
	for _, leak := range []string{"Riley", "2026", "45%"} {
		if strings.Contains(got, leak) {
			t.Errorf("rule still has %q: %s", leak, got)
		}
	}
	if !strings.Contains(got, "[someone]") {
		t.Errorf("English placeholders: %s", got)
	}
}
