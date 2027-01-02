package voice

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/prompts"
)

// A snapshot's lines (recentOf, roomRecent) are what making every text speakable and then cutting gives, and only the
// kept ones are made speakable.

// everyRecentOf is recentOf making every text speakable.
func everyRecentOf(l i18n.Lang, items []proto.Item) []prompts.VoiceLine {
	var out []prompts.VoiceLine
	for _, it := range items {
		switch {
		case it.Kind == proto.KindText && (it.Role == "user" || it.Role == "assistant"):
			if line := recentLine(l, it.Role, it.Text); line != nil {
				out = append(out, *line)
			}
		case it.Kind == proto.KindToolUse && it.ToolName != "":
			name := it.ToolName
			if n := len(out); n > 0 && out[n-1].Role == "tool" {
				names := strings.Split(out[n-1].Text, ", ")
				if !slices.Contains(names, name) && len(names) < 5 {
					out[n-1].Text += ", " + name
				}
				continue
			}
			out = append(out, prompts.VoiceLine{Role: "tool", Text: name})
		}
	}
	if len(out) > recentMost {
		out = out[len(out)-recentMost:]
	}
	return out
}

// everyRoomRecent is roomRecent making every text speakable.
func everyRoomRecent(l i18n.Lang, items []proto.Item) []prompts.VoiceLine {
	var out []prompts.VoiceLine
	answering := false
	for _, it := range items {
		if it.Kind != proto.KindText {
			continue
		}
		switch it.Role {
		case "user":
			answering = it.Source == nil && it.Injected == nil && it.From == "" && !prompts.IsMeetingRoomSpeech(it.Text)
		case "assistant":
		default:
			continue
		}
		if !answering {
			continue
		}
		if line := recentLine(l, it.Role, it.Text); line != nil {
			out = append(out, *line)
		}
	}
	if len(out) > recentMost {
		out = out[len(out)-recentMost:]
		for len(out) > 0 && out[0].Role != "user" {
			out = out[1:]
		}
	}
	return out
}

func sameRecent(t *testing.T, l i18n.Lang, items []proto.Item) {
	t.Helper()
	// DeepEqual: nil and empty are not the same.
	if got, want := recentOf(l, items), everyRecentOf(l, items); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: recentOf of %+v:\n%#v\nwant:\n%#v", l, items, got, want)
	}
	if got, want := roomRecent(l, items), everyRoomRecent(l, items); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: roomRecent of %+v:\n%#v\nwant:\n%#v", l, items, got, want)
	}
}

var recentLangs = []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja}

const (
	blankText   = " \n"
	ruleText    = "---" // nothing of it is spoken
	fenceText   = "```go\nx := 1\n```"
	contextText = "<persona-context kind=\"notes\">x</persona-context>"
)

func saidItems(role string, texts ...string) []proto.Item {
	var out []proto.Item
	for _, text := range texts {
		out = append(out, proto.Item{Kind: proto.KindText, Role: role, Text: text})
	}
	return out
}

func toolItems(names ...string) []proto.Item {
	var out []proto.Item
	for _, name := range names {
		out = append(out, proto.Item{Kind: proto.KindToolUse, Role: "assistant", ToolName: name})
	}
	return out
}

// chatItems are n texts by turns, the user's first.
func chatItems(n int) []proto.Item {
	var out []proto.Item
	for i := range n {
		out = append(out, saidItems([]string{"user", "assistant"}[i%2], fmt.Sprintf("**%d** in `hub.go:%d`", i, i))...)
	}
	return out
}

func TestRecentLinesSame(t *testing.T) {
	speech := prompts.RenderMeetingRoomSpeech(prompts.MeetingRoomSpeech{Question: "Q"})
	row := slices.Concat(toolItems("Bash", "Read"), saidItems("assistant", blankText, ruleText), toolItems("", "Bash"),
		saidItems("user", contextText), []proto.Item{{Kind: proto.KindToolResult, ToolName: "Bash", Text: "ok"}, {Kind: proto.KindText, Role: "system", Text: "s"}},
		toolItems("Edit"))
	notOwner := func(it proto.Item) []proto.Item {
		it.Kind, it.Role, it.Text = proto.KindText, "user", "heard"
		return slices.Concat(chatItems(4), []proto.Item{it}, saidItems("assistant", "left out", "as well"), chatItems(3))
	}
	for name, items := range map[string][]proto.Item{
		"none":                       nil,
		"no items":                   {},
		"nothing spoken":             slices.Concat(saidItems("user", blankText, contextText), saidItems("assistant", ruleText), toolItems("")),
		"12 lines":                   chatItems(12),
		"13 lines":                   chatItems(13),
		"14 lines":                   chatItems(14),
		"fences":                     slices.Concat(chatItems(4), toolItems("Bash"), saidItems("assistant", fenceText), toolItems("Read"), chatItems(10)),
		"a row in the last place":    slices.Concat(chatItems(14), row),
		"a row 12th from the end":    slices.Concat(chatItems(4), row, chatItems(11)),
		"a row 13th from the end":    slices.Concat(chatItems(4), row, chatItems(12)),
		"a row first, 12 lines":      slices.Concat(row, chatItems(11)),
		"a row first, 13 lines":      slices.Concat(row, chatItems(12)),
		"rows on both sides of 12":   slices.Concat(row, chatItems(1), row, chatItems(11)),
		"more than five names":       slices.Concat(chatItems(4), toolItems("A", "B", "A", "C", "D", "E", "F", "B"), chatItems(11)),
		"a name with a comma":        slices.Concat(chatItems(4), toolItems("a, b", "b", "c", "a, b", "d", "e"), chatItems(11)),
		"calls without a name":       slices.Concat(chatItems(4), toolItems(""), chatItems(5), toolItems(""), chatItems(6)),
		"a result with a name":       slices.Concat(chatItems(10), []proto.Item{{Kind: proto.KindToolResult, ToolName: "Bash", Text: "ok"}}, chatItems(5)),
		"source":                     notOwner(proto.Item{Source: &proto.MessageSource{Kind: proto.SourceMeeting}}),
		"from":                       notOwner(proto.Item{From: "other"}),
		"injected":                   notOwner(proto.Item{Injected: &proto.Injected{}}),
		"room speech":                slices.Concat(chatItems(4), saidItems("user", speech), saidItems("assistant", "left out"), chatItems(3)),
		"replies first, cut":         slices.Concat(chatItems(1), saidItems("assistant", "1", "2", "3"), chatItems(10)),
		"replies only, cut":          slices.Concat(chatItems(1), saidItems("assistant", slices.Repeat([]string{"r"}, 13)...)),
		"replies first, 12 lines":    slices.Concat(saidItems("user", ruleText), saidItems("assistant", "1", "2"), chatItems(10)),
		"replies first, 13 lines":    slices.Concat(saidItems("user", ruleText), saidItems("assistant", "1", "2"), chatItems(11)),
		"unspoken texts before 12":   slices.Concat(saidItems("user", ruleText, blankText), chatItems(12)),
		"unspoken texts among 12/13": slices.Concat(chatItems(3), saidItems("user", ruleText), saidItems("assistant", blankText), chatItems(10)),
	} {
		t.Run(name, func(t *testing.T) {
			for _, l := range recentLangs {
				sameRecent(t, l, items)
			}
		})
	}
}

func TestRecentLinesSameRandom(t *testing.T) {
	r := rand.New(rand.NewPCG(12, 13))
	texts := []string{blankText, ruleText, contextText, fenceText, "```", "hi", "你好 **b**", "| a | b |\n|---|---|\n| 1 | 2 |", "\xff\x00",
		strings.Repeat("長い long ", 50), prompts.RenderMeetingRoomSpeech(prompts.MeetingRoomSpeech{Question: "Q"})}
	names := []string{"Bash", "Read", "Edit", "Grep", "Glob", "Write", "a, b", "b", ", ", ""}
	for n := range 3000 {
		items, textOf10 := make([]proto.Item, r.IntN(45)), 1+r.IntN(9)
		for i := range items {
			it := proto.Item{Kind: proto.KindToolUse, ToolName: names[r.IntN(len(names))]}
			if r.IntN(10) < textOf10 {
				it = proto.Item{Kind: proto.KindText, Role: []string{"user", "assistant", "assistant", "system"}[r.IntN(4)], Text: texts[r.IntN(len(texts))]}
			}
			switch r.IntN(20) {
			case 0:
				it.Source = &proto.MessageSource{Kind: proto.SourceMeeting}
			case 1:
				it.From = "other"
			case 2:
				it.Injected = &proto.Injected{}
			case 3:
				it.Kind = proto.KindToolResult
			}
			items[i] = it
		}
		sameRecent(t, recentLangs[n%len(recentLangs)], items)
	}
}

// What is before the kept lines costs next to nothing, however much it is.
func TestRecentLinesWork(t *testing.T) {
	kept := slices.Concat(chatItems(7), toolItems("Bash"), chatItems(recentMost-8))
	long := slices.Concat(chatItems(300), toolItems(slices.Repeat([]string{"Bash", "Read"}, 750)...), kept)
	for name, f := range map[string]func(i18n.Lang, []proto.Item) []prompts.VoiceLine{"recentOf": recentOf, "roomRecent": roomRecent} {
		short := testing.AllocsPerRun(20, func() { f(i18n.En, kept) })
		if got := testing.AllocsPerRun(20, func() { f(i18n.En, long) }); got > short*3/2 {
			t.Errorf("%s: %v allocations for %d items, %v for the last %d", name, got, len(long), short, len(kept))
		}
	}
}

// workItems are a working agent's n items: a text every sixth, tool calls and their results between.
func workItems(n int) []proto.Item {
	long := strings.Repeat("The retry in `internal/hub.go:120` is **fixed**, see [the log](https://example.com/log).\n- 测试都过了\n", 8)
	out := make([]proto.Item, n)
	for i := range out {
		switch {
		case i%(n/3) == 0:
			out[i] = proto.Item{Kind: proto.KindText, Role: "user", Text: "帮我看一下 the retry"}
		case i%6 == 5:
			out[i] = proto.Item{Kind: proto.KindText, Role: "assistant", Text: long}
		case i%2 == 1:
			out[i] = proto.Item{Kind: proto.KindToolUse, ToolName: []string{"Bash", "Read", "Edit"}[i%3]}
		default:
			out[i] = proto.Item{Kind: proto.KindToolResult, Text: long}
		}
	}
	return out
}

func BenchmarkRecentLines(b *testing.B) {
	for _, c := range []struct {
		name  string
		items []proto.Item
	}{
		{"work30", workItems(30)}, {"work120", workItems(120)}, {"work300", workItems(300)},
		{"chat30", chatItems(30)}, {"chat120", chatItems(120)}, {"chat300", chatItems(300)},
		// Nothing to save: every text is kept or has nothing to say, or there is none.
		{"chat2", chatItems(2)}, {"chat12", chatItems(12)}, {"unspoken300", saidItems("user", slices.Repeat([]string{ruleText}, 300)...)},
		{"tools300", toolItems(slices.Repeat([]string{"Bash", "Read", "Edit"}, 100)...)},
	} {
		b.Run("conversation/"+c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				recentOf(i18n.ZhHans, c.items)
			}
		})
		b.Run("room/"+c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				roomRecent(i18n.ZhHans, c.items)
			}
		})
	}
}
