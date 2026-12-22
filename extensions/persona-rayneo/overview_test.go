package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Synthetic metadata distribution only. Different batch titles within each
// topic, repeated statements, short unannotated batches and filler turns.
func denseLunch(start time.Time) []line {
	topics := []struct {
		n       int
		title   string
		details []string
		facts   []string
	}{
		{82, "露台花园", []string{"基质配比", "遮阳布", "育苗温度", "陶盆", "枝条修剪", "西侧排水", "堆肥"},
			[]string{"露台花园下午日晒强，幼苗容易缺水。", "西侧排水口仍需疏通。", "决定给幼苗加一层遮阳布。"}},
		{109, "社区乐团", []string{"首场彩排", "谱架", "小号声部", "入场时间", "礼堂", "钢琴调音", "灯光", "音响", "门票"},
			[]string{"社区乐团原订周六在礼堂排练。", "礼堂地板正在翻修，排练改为周日下午。", "钢琴调音需要提前半小时。"}},
		{135, "海岛轮渡", []string{"西港", "早班船", "行李费", "售票窗口", "乘船须知", "风浪", "自行车", "码头", "末班返航", "儿童票", "退票", "甲板", "换乘"},
			[]string{"海岛轮渡从西港出发。", "末班返航时间暂定为17点，仍需确认。", "自行车每辆另收12元。"}},
	}
	var xs []line
	for _, topic := range topics {
		for j := 0; j < topic.n; j++ {
			i := len(xs)
			k := j * len(topic.details) / topic.n
			detail := topic.details[k]
			text := topic.title + "的" + detail + "有变化吗？"
			if i%4 == 1 {
				text = detail + "我再看看。"
			}
			if i%4 == 2 {
				text = topic.facts[k%3]
			}
			if i%4 == 3 {
				text = "嗯。"
			}
			xs = append(xs, line{At: start.UnixMilli() + int64(i)*2340000/326, End: start.UnixMilli() + int64(i+1)*2340000/326, Key: hashID(fmt.Sprint("dense", i)), Text: text, Session: "aa441122", Speaker: []string{"self", "A"}[i%2]})
		}
		for i, detail := range topic.details {
			anchor := len(xs) - topic.n + i*topic.n/len(topic.details)
			n := &digestNote{Title: topic.title + "的" + detail, Summary: topic.facts[0] + topic.facts[i%3], Scene: "chat"}
			for _, x := range xs[anchor : anchor+10] {
				n.Keys = append(n.Keys, x.Key)
			}
			xs[anchor].Note = n
		}
	}
	return xs
}

func TestDenseOverview(t *testing.T) {
	s, h := fixture(t)
	s.dir = t.TempDir()
	s.models, s.host, s.cfg.Summarize = true, h, true
	calls := 0
	h.model = func(p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		calls++
		if p.Label != "rayneo-summary" || len(p.Models)+len(p.Candidates) > 0 {
			t.Fatal("recap routing")
		}
		return wire.ModelCompleteResult{StopReason: "end_turn", Text: `{"title":"整段回顾","summary":"先讨论花园的遮阳安排。\\n\\n再核对排练改期和返航时间。","scene":"chat"}`}, nil
	}
	d := todayInZone(zoneOf("Asia/Shanghai")).AddDate(0, 0, -1)
	xs := denseLunch(d.Add(12 * time.Hour))
	for _, x := range xs {
		saveSyntheticLine(t, s, x)
	}
	gs, err := s.day(d)
	if err != nil || len(gs) != 1 || len(gs[0].Notes) != 29 || len(gs[0].Lines) != 326 || duration(gs[0]) != "39 分钟" {
		t.Fatal("episode", err)
	}
	cs := gs[0].chapters()
	var sizes []int
	var keys []string
	for _, c := range cs {
		sizes = append(sizes, len(c.Lines))
		for _, x := range c.Lines {
			keys = append(keys, x.Key)
		}
	}
	if !slices.Equal(keys, gs[0].keys()) || len(cs) != 3 {
		t.Fatal("chapter sizes", sizes)
	}
	for i, title := range []string{"露台花园", "社区乐团", "海岛轮渡"} {
		if !strings.Contains(cs[i].Title, title) {
			t.Fatal("title", cs[i].Title)
		}
	}
	for _, platform := range []string{"android", "ios", "web"} {
		day := journalCall(t, s, platform, "", "date", map[string]string{"date": d.Format(time.DateOnly)})
		detail := journalCall(t, s, platform, jump(t, day, "detail"), "", nil)
		chapters := journalCall(t, s, platform, detail.State, "tab", map[string]string{"tab": "chapters"})
		back := journalCall(t, s, platform, chapters.State, "tab", map[string]string{"tab": "summary"})
		parts := back.Sections[1].Items
		var text string
		for _, c := range parts {
			text += c.Text
		}
		if len(parts) != 3 || utf8.RuneCountInString(text) > 340 || firstMore(back) != nil || calls != 0 {
			t.Fatal("overview", len(parts), calls, text)
		}
		for _, needle := range []string{"幼苗容易缺水", "排练改为周日下午", "另收12元", "暂定为17点，仍需确认"} {
			if strings.Count(text, needle) != 1 {
				t.Fatal("missing or repeated fact", needle, text)
			}
		}
		if platform == "android" {
			fixture075(t, "dense-summary", detail)
			fixture075(t, "dense-chapters", chapters)
			t.Logf("39 min / 326 turns / 29 distinct titles -> 1 episode, %v turns, %d paragraphs, %d runes: %s", sizes, len(parts), utf8.RuneCountInString(text), text)
		}
	}
	st := jump(t, readRequest(t, s, "", "date", map[string]string{"date": d.Format(time.DateOnly)}), "detail")
	recap := readPage(t, s, st, "recap")
	again := readPage(t, s, recap.State, "")
	if calls != 1 || !strings.Contains(allText(again), "排练改期和返航时间") || strings.Contains(allText(again), "另收12元") {
		t.Fatal("explicit recap not preserved")
	}
	t.Log("0 model calls from browsing; 1 on explicit recap, saved recap wins on reopen")
}

func TestWeekEdges(t *testing.T) {
	z := zoneOf("Asia/Shanghai")
	monday := time.Date(2027, 1, 4, 0, 0, 0, 0, z)
	tabs := weekTabs(monday, monday)
	if len(tabs.Items) != 2 || tabs.Items[0].Value != "2027-01-04" || tabs.Items[1].Value != "2026-12-28" || tabs.Items[1].Title != "上周" {
		t.Fatal(tabs)
	}
	prev := weekTabs(monday.AddDate(0, 0, -1), monday)
	if len(prev.Items) != 7 || prev.Items[0].Value != tabs.Items[1].Value || prev.Items[6].Value != "2027-01-03" {
		t.Fatal(prev)
	}
	oldest := monday.AddDate(0, 0, -29)
	first := weekTabs(oldest, monday)
	if len(first.Items) != 2 || first.Items[0].Value != oldest.Format(time.DateOnly) || first.Items[1].Title != "下周" {
		t.Fatal(first)
	}
	if len(calendar(monday, monday).Choices) != 30 {
		t.Fatal("date filter")
	}
	t.Log("Monday-only edge, previous year Monday-Sunday, oldest Sunday and 30 calendar choices")
}

func TestRepeatedTopicEvidence(t *testing.T) {
	xs := denseLunch(time.UnixMilli(1700000000000))
	for i := range xs {
		xs[i].Text = []string{"温室育苗的光照怎么样？", "温室西侧的几盘幼苗长得慢。", "嗯。", "先观察幼苗的长势。"}[i%4]
		if n := xs[i].Note; n != nil {
			n.Title = fmt.Sprintf("温室育苗的第%d次观察", i)
			n.Summary = "温室西侧育苗盘需要补充光照。温室西侧的育苗盘需要补充光照。"
		}
	}
	gs := splitLines(xs)
	if len(gs) != 1 || len(gs[0].chapters()) != 1 {
		t.Fatal("one topic split by titles")
	}
	if text := gs[0].summary(); strings.Count(text, "补充光照") != 1 {
		t.Fatal("repeated near-duplicate", text)
	}
	for _, s := range []string{"原定周六下午两点排练。", "原定周五下午三点排练。", "原定周五下午两点不排练。"} {
		if duplicate(newFact("原定周五下午两点排练。", 0), newFact(s, 1)) {
			t.Fatal("discarded changed time or negation", s)
		}
	}
	t.Log("29 different titles on one subject -> one chapter and one detail; changed dates and negations retained")
}
