package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func syntheticLunch(start time.Time) []line {
	var xs []line
	for _, part := range []struct {
		size           int
		title, summary string
		words          []string
	}{
		{67, "温室番茄育苗", "温室东侧光照充足，适合番茄育苗。播种前先检查土壤湿度，分区摆放育苗盘。", []string{"温室番茄育苗需要光照。", "温室番茄育苗盘放在东边。", "温室番茄播种前要检查土壤湿度。"}},
		{41, "合唱节排练", "合唱节彩排定在周六下午。钢琴伴奏先到场试音，低声部随后加入。", []string{"合唱节排练是周六下午。", "合唱节钢琴伴奏先试音。", "合唱节排练低声部随后加入。"}},
		{86, "环湖骑行路线", "北岸步道施工，环湖骑行改走南岸。旧码头可以补水，返程从桥头折回。", []string{"环湖骑行路线经过旧码头。", "环湖骑行走南岸。", "环湖骑行路线在桥头折返。"}},
	} {
		for i := 0; i < part.size; i++ {
			j := len(xs)
			at := start.Add(time.Duration(j) * 30 * time.Second).UnixMilli()
			x := line{Key: hashID(fmt.Sprint("garden", j)), At: at, End: at + 30000, Session: "abcde123", Speaker: []string{"self", "A", "self", "unknown", "mixed"}[j%5], ASR: []string{"local", "ark", "qwen", "", "local"}[j%5], Text: part.words[i%3]}
			if i == 0 {
				x.Note = &digestNote{Scene: "chat", Title: part.title, Summary: part.summary, Keys: []string{x.Key}}
			}
			xs = append(xs, x)
		}
	}
	return xs
}

func journalCall(t *testing.T, s *importer, platform, state, action string, values map[string]string) *wire.View {
	t.Helper()
	req := &ext.UIRequest{UIParams: wire.UIParams{Contribution: "journal", UIVersion: 14, Placement: "nav_page", Size: "full", Platform: platform, TZ: "Asia/Shanghai", State: state, Action: action, Values: values}}
	var v *wire.View
	var err error
	if action == "" {
		v, err = s.timeline(t.Context(), req)
	} else {
		var result *wire.ActionResult
		result, err = s.timelineAction(t.Context(), req)
		if err == nil {
			if e := wire.Validate("ActionResult", result); e != nil {
				t.Fatal(e)
			}
			v = result.View
		}
	}
	if err != nil {
		t.Fatal(action, err)
	}
	if err = wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if err = wire.CheckViewJSON(encode(v)); err != nil {
		t.Fatal(err)
	}
	checkJournalNodes(t, v)
	if _, err := wire.DecodeCheckedStreamViewJSON(encode(v)); err != nil {
		t.Fatal("stream", err)
	}
	if strings.Contains(v.State, "温室") || strings.Contains(v.State, "abcde123") {
		t.Fatal("leaked content")
	}
	return v
}

func parseInline(v *wire.View) []rawEntry {
	var out []rawEntry
	for _, sec := range v.Sections {
		for _, c := range sec.Items {
			if strings.HasSuffix(c.Key, "-who") {
				out = append(out, rawEntry{who: c.Text})
			} else if c.Type == "text" && strings.HasPrefix(c.Key, "t") && len(out) > 0 {
				out[len(out)-1].text += c.Text
			}
		}
	}
	return out
}
func TestJournal074Interaction(t *testing.T) {
	s, h := fixture(t)
	s.dir = t.TempDir()
	s.models, s.cfg.Summarize, s.host = true, true, h
	h.model = func(wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		t.Fatal("render tried to use model")
		return wire.ModelCompleteResult{}, nil
	}
	d := todayInZone(zoneOf("Asia/Shanghai")).AddDate(0, 0, -7)
	xs := syntheticLunch(d.Add(11*time.Hour + 30*time.Minute))
	for _, x := range xs {
		saveSyntheticLine(t, s, x)
	}
	groups, err := s.day(d)
	if err != nil || len(groups) != 1 {
		t.Fatal(len(groups), err)
	}
	cs := groups[0].chapters()
	var sizes []int
	for _, c := range cs {
		sizes = append(sizes, len(c.Lines))
	}
	if !slices.Equal(sizes, []int{67, 41, 86}) {
		t.Fatal("chapter boundaries", sizes)
	}
	for _, platform := range []string{"android", "ios", "web"} {
		t.Run(platform, func(t *testing.T) {
			call := func(state, action string, values map[string]string) *wire.View {
				return journalCall(t, s, platform, state, action, values)
			}
			date := d.Format(time.DateOnly)
			day := call("", "date", map[string]string{"date": date})
			if day.Tabs.Name != "week" || len(day.Tabs.Items) != 7 || !strings.HasPrefix(day.Tabs.Items[0].Title, "一 ") || day.Tabs.Value != date || len(day.Filter.Choices) != 30 || len(detailRows(day)) != 1 || !strings.Contains(allText(day), "1 小时 37 分钟") {
				t.Fatal("day")
			}
			if platform == "android" && day.RefreshAfter != 0 {
				t.Fatal("android stream downgrade")
			}
			if platform != "android" && !strings.HasPrefix(detailRows(day)[0].Title, "11:30    温室") {
				t.Fatal("left time")
			}
			mon := day.Tabs.Items[0].Value
			if call(day.State, "week", map[string]string{"week": mon, "date": d.AddDate(0, 0, 1).Format(time.DateOnly)}).Filter.Value != mon {
				t.Fatal("week")
			}
			summary := call(jump(t, day, "detail"), "", nil)
			if summary.Tabs.Value != "summary" || !strings.Contains(allText(summary), "11:30 – 13:07  UTC+8") || !strings.Contains(allText(summary), "钢琴伴奏先到场试音") {
				t.Fatal("summary")
			}
			chapters := call(summary.State, "tab", map[string]string{"tab": "chapters"})
			header := chapters.Sections[1].Items[0]
			if len(chapters.Sections) != 4 || header.Title != "温室番茄育苗" || header.Subtitle != "11:30 – 12:03" || header.Action.ID != "chapter" {
				t.Fatal("chapters")
			}
			preview := call(chapters.State, header.Action.ID, header.Action.Values)
			entries := parseInline(preview)
			if len(entries) != 3 || !strings.Contains(entries[0].who, "11:30:00  ·  我") || !strings.Contains(entries[1].who, "其他人 · A") || !strings.Contains(entries[1].who, "方舟") || entries[1].text != xs[1].Text {
				t.Fatal("preview")
			}
			items := preview.Sections[1].Items
			expand := items[len(items)-1]
			if expand.Title != "展开原文" {
				t.Fatal("expand")
			}
			expanded := call(preview.State, expand.Action.ID, expand.Action.Values)
			if len(parseInline(expanded)) != linePage || firstMore(expanded) == nil {
				t.Fatal("expanded")
			}
			more := call(expanded.State, firstMore(expanded).Action.ID, nil)
			if len(parseInline(more)) != linePage*2 || !reflect.DeepEqual(expanded.Sections[1].Items, more.Sections[1].Items[:len(expanded.Sections[1].Items)]) {
				t.Fatal("stream")
			}
			collapse := more.Sections[1].Items[0].Action
			closed := call(more.State, collapse.ID, collapse.Values)
			if !reflect.DeepEqual(chapters, closed) {
				t.Fatal("collapse")
			}
			back := call(closed.State, "tab", map[string]string{"tab": "summary"})
			if !reflect.DeepEqual(summary, back) || !reflect.DeepEqual(day, call(day.State, "", nil)) {
				t.Fatal("back")
			}
			if platform == "android" {
				empty := call(day.State, "date", map[string]string{"date": d.AddDate(0, 0, -1).Format(time.DateOnly)})
				fixtures(t, map[string]*wire.View{"day": day, "summary": summary, "chapters": chapters, "preview": preview, "expanded": expanded, "more": more, "empty": empty})
			}
			t.Logf("1 episode, %d turns, 97 min, chapters %v; verified SDK views and actions: 3 -> 12 -> 24 -> collapse -> back", len(xs), sizes)
		})
	}
}

func fixtures(t *testing.T, views map[string]*wire.View) {
	t.Helper()
	if out := os.Getenv("JOURNAL074_FIXTURES"); out != "" {
		for name, v := range views {
			data, e := json.MarshalIndent(v, "", "  ")
			if e != nil {
				t.Fatal(e)
			}
			if e = os.WriteFile(filepath.Join(out, "journal074-"+name+".json"), data, 0600); e != nil {
				t.Fatal(e)
			}
		}
	}
}

func TestJournal074Interval(t *testing.T) {
	s, _ := fixture(t)
	s.dir = t.TempDir()
	d := todayInZone(zoneOf("Asia/Shanghai"))
	var want []string
	for i := range 163 {
		at := d.Add(time.Hour*8 + time.Duration(i)*40*time.Second).UnixMilli()
		x := line{Key: hashID(fmt.Sprint("river", i)), Text: fmt.Sprintf("河岸步道测量样点 %d", i), Speaker: "self", Session: "1234abcd", At: at, End: at + 10000}
		saveSyntheticLine(t, s, x)
		want = append(want, x.Text)
	}
	call := func(state, action string, values map[string]string) *wire.View {
		return journalCall(t, s, "android", state, action, values)
	}
	day := call("", "", nil)
	detail := call(jump(t, day, "detail"), "", nil)
	chapters := call(detail.State, "tab", map[string]string{"tab": "chapters"})
	preview := call(chapters.State, "chapter", chapters.Sections[1].Items[0].Action.Values)
	v := call(preview.State, "expand", nil)
	var got []string
	intervals := 0
	for range 30 {
		if firstMore(v) != nil {
			v = call(v.State, "more", nil)
			continue
		}
		for _, e := range parseInline(v) {
			got = append(got, e.text)
		}
		if state, ok := pushState(v, "interval"); ok {
			next := call(state, "", nil)
			fixtures(t, map[string]*wire.View{"interval": v, "tail": next})
			intervals++
			v = next
		} else {
			break
		}
	}
	if intervals != 1 || !slices.Equal(got, want) {
		t.Fatal(intervals, len(got))
	}
	t.Logf("%d utterances preserved across %d SDK interval", len(got), intervals)
}

func TestJournal074LegacyOvernight(t *testing.T) {
	s, _ := fixture(t)
	s.dir = t.TempDir()
	today := todayInZone(zoneOf("Asia/Shanghai"))
	before := today.AddDate(0, 0, -1)
	// Legacy anonymous turns without ASR or session. The second historic
	// segment began at 23:35, in the middle of an uninterrupted recording.
	var xs []line
	for i := range 57 {
		at := today.Add(time.Duration(i-50) * time.Minute).UnixMilli()
		xs = append(xs, line{Key: hashID(fmt.Sprint("night", i)), At: at, End: at + 30000, Text: fmt.Sprintf("夜间植物观察 %d", i)})
	}
	xs[49].Note = &digestNote{Scene: "live", Title: "跨日标题", Summary: "跨日摘要", Keys: []string{xs[49].Key, xs[50].Key}}
	for _, x := range xs {
		saveSyntheticLine(t, s, x)
	}
	old := makeSegment(xs[25:50])
	path := old.annotationPath(s.archive())
	if err := writePrivate(path, map[string]any{"Label": "video", "Recap": digestNote{Keys: old.keys(), Scene: "chat", Summary: "旧版保存的总结", Title: "夜间植物观察"}}); err != nil {
		t.Fatal(err)
	}
	initial, _ := os.ReadFile(path)
	groups, err := s.day(before)
	if err != nil || len(groups) != 2 || len(groups[0].Lines) != 25 || groups[1].Override != "video" || groups[1].Recap == nil || groups[1].summary() != "旧版保存的总结" {
		t.Fatal(err, "lost old annotation")
	}
	day := readRequest(t, s, "", "date", map[string]string{"date": before.Format(time.DateOnly)})
	detail := readPage(t, s, detailRows(day)[1].Action.Push.State, "")
	if !strings.Contains(allText(detail), "媒体内容仅供回顾") || !strings.Contains(allText(detail), "旧版保存的总结") || strings.Contains(allText(detail), "跨日") {
		t.Fatal("caution or scope")
	}
	raw := readPage(t, s, jump(t, detail, "raw"), "")
	if e := parseRaw(raw)[0]; !strings.Contains(e.who, "未辨认") || strings.Contains(e.who, "转写来源") || e.text != xs[25].Text {
		t.Fatal("legacy provenance", e)
	}
	after, err := s.day(today)
	if err != nil || len(after) != 1 || len(after[0].Lines) != 7 || after[0].Override != "" || strings.Contains(after[0].summary(), "跨日") {
		t.Fatal("day spill")
	}
	final, _ := os.ReadFile(path)
	if !slices.Equal(initial, final) {
		t.Fatal("modified old annotation during read")
	}
	readPage(t, s, detail.State, "mark_meeting")
	groups, err = s.day(before)
	if err != nil || groups[1].Override != "meeting" || groups[1].Recap == nil {
		t.Fatal("lost manual edit")
	}
	t.Log("50 + 7 local-day turns, legacy segment key/recap/override intact; no invented ASR, no cross-day summaries")
}

func TestJournal074HighVolumeAndScenes(t *testing.T) {
	xs := syntheticLunch(time.Now())
	var many []line
	for i, x := range xs {
		for j := range 9 {
			y := x
			y.Key = hashID(fmt.Sprintf("%d-%d", i, j))
			y.At += int64(j) * 3000
			y.End = y.At + 3000
			y.Note = nil
			many = append(many, y)
		}
	}
	for i := 0; i < len(many); i += 10 {
		n := &digestNote{Title: fmt.Sprintf("第%d次测量", i/10), Scene: "chat", Summary: fmt.Sprintf("记录 %d", i)}
		if i == 240 || i == 510 {
			n.Scene = "meeting"
		}
		for _, x := range many[i:min(i+10, len(many))] {
			n.Keys = append(n.Keys, x.Key)
		}
		many[i].Note = n
	}
	gs := splitLines(many)
	if len(gs) != 1 {
		t.Fatal("batch or duration split", len(gs))
	}
	var sizes []int
	var order []string
	for _, c := range gs[0].chapters() {
		sizes = append(sizes, len(c.Lines))
		for _, x := range c.Lines {
			order = append(order, x.Key)
		}
	}
	if !slices.Equal(sizes, []int{603, 369, 774}) || !slices.Equal(order, gs[0].keys()) {
		t.Fatal("topic cuts", sizes)
	}
	// An interior label made under the 120-line reader stays scoped.
	edited := episodes(many, map[string]annotation{many[120].Key: {Label: "live"}})
	if len(edited) != 3 || len(edited[1].Lines) != 120 || edited[1].Override != "live" || edited[2].Override != "" {
		t.Fatal("legacy count scope")
	}
	t.Logf("97 min / %d turns / %d summaries -> 1 episode, chapters %v, ordered keys identical", len(many), len(gs[0].Notes), sizes)
	for i := range xs {
		xs[i].Note = nil
	}
	xs[10].Text = "欢迎来到直播间"
	xs[30].Text = "本期视频我们来介绍植物"
	xs[60].Text = "今天的例会"
	for i := 70; i < len(xs); i++ {
		xs[i].Session = "ccddffee"
	}
	for i := 110; i < len(xs); i++ {
		xs[i].At += 360000
		xs[i].End += 360000
	}
	gs = splitLines(xs)
	if len(gs) != 6 || gs[1].Scene != "live" || gs[2].Scene != "video" || gs[3].Scene != "meeting" || gs[4].Key != xs[70].Key || gs[5].Key != xs[110].Key {
		t.Fatal("scene/session/gap", len(gs))
	}
}

func TestJournal074MaxTurnsAndSummary(t *testing.T) {
	s, _ := fixture(t)
	s.dir = t.TempDir()
	var want []string
	d := todayInZone(zoneOf("Asia/Shanghai"))
	for i := range 8 {
		at := d.Add(time.Duration(i+1) * time.Minute).UnixMilli()
		text := fmt.Sprintf("%02d", i) + strings.Repeat("x", maxText-2)
		saveSyntheticLine(t, s, line{At: at, End: at + 30000, Key: hashID(fmt.Sprint("large", i)), Text: text})
		want = append(want, text)
	}
	v := readPage(t, s, "", "")
	v = readPage(t, s, jump(t, v, "detail"), "")
	v = readRequest(t, s, v.State, "tab", map[string]string{"tab": "chapters"})
	v = readRequest(t, s, v.State, "chapter", v.Sections[1].Items[0].Action.Values)
	if len(parseInline(v)) != 3 {
		t.Fatal("max preview")
	}
	v = readPage(t, s, v.State, "expand")
	var got []string
	for range 5 {
		for _, x := range parseInline(v) {
			got = append(got, x.text)
		}
		state, ok := pushState(v, "interval")
		if !ok {
			break
		}
		v = readPage(t, s, state, "")
	}
	if !slices.Equal(got, want) {
		t.Fatal("max-size content", len(got))
	}
	gs, err := s.day(d)
	if err != nil {
		t.Fatal(err)
	}
	g := gs[0]
	g.Recap = &digestNote{Summary: strings.Repeat("紫色花盆。", 1500) + "末尾保留", Keys: g.keys()}
	if err = s.annotate(s.archive(), g, "", g.Recap); err != nil {
		t.Fatal(err)
	}
	v = readPage(t, s, jump(t, readPage(t, s, "", ""), "detail"), "")
	if !strings.Contains(allText(v), "末尾保留") {
		t.Fatal("summary clipped")
	}
	t.Log("8 × 65536-byte original utterances reconstructed byte-for-byte; long summary tail retained")
}

func TestJournal074LongRecapAndTimezone(t *testing.T) {
	_, h := fixture(t)
	var xs []line
	for i := range 14501 {
		xs = append(xs, line{Key: hashID(fmt.Sprint(i)), Text: fmt.Sprintf("合成记录 %d", i)})
	}
	g := segment{Key: xs[0].Key, Lines: xs}
	calls := 0
	h.model = func(p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		calls++
		var items []map[string]string
		if len(p.Models)+len(p.Candidates) != 0 || p.Label != "rayneo-summary" || json.Unmarshal([]byte(p.Messages[0].Content), &items) != nil || len(items) != 160 || items[0]["转写"] != xs[0].Text || items[159]["转写"] != xs[len(xs)-1].Text {
			t.Fatal("unbounded or rerouted")
		}
		return wire.ModelCompleteResult{StopReason: "end_turn", Text: `{"summary":"合成首尾内容","scene":"unknown"}`}, nil
	}
	n, ok := recap(t.Context(), h, g)
	if !ok || calls != 1 || len(encode(n)) > 1024 || !strings.Contains(n.Summary, "摘选") {
		t.Fatal("recap")
	}
	g.apply(annotation{Recap: n})
	if g.Recap == nil {
		t.Fatal("hash coverage")
	}
	g.Recap = nil
	g.Lines = g.Lines[:len(xs)-1]
	g.apply(annotation{Recap: n})
	if g.Recap != nil {
		t.Fatal("stale recap")
	}
	z := zoneOf("Asia/Kathmandu")
	d := time.Date(2026, 3, 2, 0, 0, 0, 0, z)
	if utcLabel(d) != "UTC+5:45" {
		t.Fatal(utcLabel(d))
	}
	for offset := range 30 {
		selected := d.AddDate(0, 0, -offset)
		v := &wire.View{Sections: []wire.Section{}, Tabs: weekTabs(selected, d), Filter: calendar(selected, d)}
		if wire.CheckView(v) != nil || v.Tabs.Value != v.Filter.Value {
			t.Fatal(offset)
		}
		for _, item := range v.Tabs.Items {
			if !slices.ContainsFunc(v.Filter.Choices, func(c wire.Choice) bool { return c.Value == item.Value }) {
				t.Fatal("week outside retention")
			}
		}
	}
}

func checkJournalNodes(t *testing.T, v *wire.View) {
	t.Helper()
	count := 1
	ids := map[string]bool{}
	key := func(k string) {
		if k == "" || ids[k] {
			t.Fatal("empty or duplicate stream key", k)
		}
		ids[k] = true
		count++
	}
	for _, sec := range v.Sections {
		key(sec.Key)
		for _, c := range sec.Items {
			key(c.Key)
		}
	}
	if count > 295 {
		t.Fatal("native topology overflow", count)
	}
}
