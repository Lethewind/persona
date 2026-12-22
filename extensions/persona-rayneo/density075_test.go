package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Synthetic 93-minute lunch. Small details turn over much more often than
// subjects. Batch starts and speaker changes are independent of both.
var lunchSubjects = []struct {
	minutes                          int
	subject, headline, details, fact string
}{
	{11, "社区书展", "社区书展的亲子阅读区规划", "入口指示牌 儿童绘本架 广场遮阳棚 志愿者排班", "社区书展的亲子阅读区改到北侧树荫下。"},
	{19, "古城徒步", "古城徒步路线与雨天备选方案", "城墙登高点 火车站接驳 雨衣收纳袋 旧街石板路 城南博物馆 钟楼集合点 西门停车场", "古城徒步从钟楼出发，下雨就改去博物馆。"},
	{8, "面包烘焙", "面包烘焙时的发酵温度", "全麦面粉量 酵母活性测试 烤箱下层火力", "面包烘焙的发酵温度先调低两度。"},
	{24, "河岸湿地", "河岸湿地修复与候鸟栖息地保护", "水质采样瓶 芦苇种植区 木栈道维修 观鸟遮蔽棚 河道清淤量 小船停靠点 水草覆盖率 鱼群洄游期 夜间照明灯", "河岸湿地修复要避开候鸟迁徙期。"},
	{17, "露天电影", "露天电影的放映设备与场地布置", "投影幕尺寸 音响延长线 小广场座位 消防通道宽度 充电备用箱 片尾字幕表", "露天电影的投影幕要往西移两米。"},
	{14, "陶艺工坊", "陶艺工坊的釉料选择与烧制安排", "白瓷泥含水量 拉坯转盘速度 釉面试色片 窑炉升温表 冷却架位置", "陶艺工坊周五先做试色片再决定釉料。"},
}

func noisyLunch(start time.Time, volume int, subjects int) []line {
	var rows []line
	var headlines, facts []string
	offset := 0
	for j := 0; j < subjects; j++ {
		part := lunchSubjects[j%len(lunchSubjects)]
		details := strings.Fields(part.details)
		n := volume * part.minutes / 93
		for i := range n {
			at := func(k int) int64 { return start.UnixMilli() + int64(offset)*60000 + int64(k*part.minutes*60000/n) }
			detail := details[i*len(details)/n]
			id := len(rows)
			text := []string{part.subject + "那边还得商量一下。", detail + "的事情上次提过吗？", "嗯。", detail + "我看需要再确认。", "那先等一下吧。", part.fact, "好，你接着说。", "对了，还有" + detail + "。", "我没听清，能再讲一遍吗？", detail + "大概就是这样。", "先说说" + part.subject + "吧。"}[(i+3*j)%11]
			if id%37 == 19 {
				text = "旁边那桌还要加两杯水。"
			}
			rows = append(rows, line{At: at(i), End: at(i+1) - 50, Key: hashID(fmt.Sprintf("volume%d", id)), Session: "aabbccdd", Speaker: []string{"self", "A", "unknown"}[id%3], Text: text})
			headline := detail + "的调整"
			if i%7 < 3 {
				headline = part.headline
			}
			headlines = append(headlines, headline)
			facts = append(facts, part.fact+detail+"还要再核对。")
		}
		offset += part.minutes
	}
	for i := 0; i < len(rows); i += 10 {
		scene := "chat"
		if i%130 == 40 {
			scene = "meeting"
		}
		if i%170 == 50 {
			scene = "video"
		}
		n := &digestNote{Title: headlines[i], Scene: scene, Summary: facts[i]}
		for _, x := range rows[i:min(i+10, len(rows))] {
			n.Keys = append(n.Keys, x.Key)
		}
		rows[i].Note = n
	}
	return rows
}

func Test075TopicDensity(t *testing.T) {
	for _, volume := range []int{785, 330, 1550} {
		rows := noisyLunch(time.UnixMilli(1800000000000), volume, 6)
		gs := splitLines(rows)
		if len(gs) != 1 {
			t.Fatalf("isolated scene guesses made %d events", len(gs))
		}
		g := gs[0]
		cs := g.chapters()
		var sizes []int
		var names []string
		for _, c := range cs {
			b := c.bounds()
			sizes = append(sizes, int((b.To-b.From+30000)/60000))
			names = append(names, c.Title)
		}
		p := g.paragraphs()
		t.Logf("93min %d turns / %d batches -> %d chapters, minutes %v, titles %v; day %s; overview %d paragraphs / %d chars", len(rows), len(g.Notes), len(cs), sizes, names, g.headline(), len(p), utf8.RuneCountInString(g.summary()))
		for i, c := range cs {
			if i >= len(lunchSubjects) || c.Title != lunchSubjects[i].headline || sizes[i] < lunchSubjects[i].minutes-2 || sizes[i] > lunchSubjects[i].minutes+2 {
				t.Error("title or range", c.Title, sizes[i])
			}
		}
		if len(cs) != 6 || len(p) != 6 || strings.Contains(g.headline(), "…") {
			t.Error("fragmentation or incomplete title")
		}
	}
}

func Test075BeyondSix(t *testing.T) {
	for _, count := range []int{6, 9} {
		xs := noisyLunch(time.UnixMilli(1800000000000), 785, count)
		for i := range xs {
			xs[i].Note = nil
		}
		cs := makeSegment(xs).chapters()
		t.Logf("without any summaries: %d subjects -> %d chapters", count, len(cs))
		if len(cs) != count {
			t.Error("lost sustained topics")
		}
	}
}

func Test075IsolatedSceneVotes(t *testing.T) {
	xs := evening075(time.UnixMilli(1800000000000))
	for i, x := range xs {
		if x.Note == nil {
			continue
		}
		switch {
		case i == 61 || i == 201:
			x.Note.Scene = "meeting"
		case i > 61 && i < 201:
			xs[i].Note = nil
		default:
			x.Note.Scene = "chat"
		}
	}
	if gs := splitLines(xs); len(gs) != 1 {
		t.Fatal("distant single labels were joined into a scene", len(gs))
	}
}

func Test075AnchoredPlan(t *testing.T) {
	_, h := fixture(t)
	rows := noisyLunch(time.UnixMilli(1800000000000), 785, 6)
	g := makeSegment(rows)
	calls := 0
	h.model = func(p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		calls++
		var turns []map[string]string
		if p.Label != "rayneo-summary" || p.MaxTokens != 900 || p.TimeoutSeconds != 18 || !strings.Contains(p.System, "chapter_plan") || json.Unmarshal([]byte(p.Messages[0].Content), &turns) != nil || len(turns) != 160 {
			t.Fatal("unbounded or wrong model call")
		}
		for i, turn := range turns {
			if turn["摘选序号"] != fmt.Sprint(i+1) || turn["转写"] != rows[i*(len(rows)-1)/159].Text {
				t.Fatal("sample mismatch", i)
			}
		}
		return wire.ModelCompleteResult{StopReason: "end_turn", Text: `{"summary":"整理了午餐中的讨论。","chapter_plan":[{"start_sample":1,"title":"社区书展的阅读区"},{"start_sample":21,"title":"古城徒步与面包烘焙"},{"start_sample":67,"title":"河岸湿地保护"},{"start_sample":109,"title":"露天电影与陶艺工坊"}]}`}, nil
	}
	n, ok := recap(t.Context(), h, g)
	if !ok || calls != 1 || len(n.ChapterStarts) != 4 {
		t.Fatal("valid plan ignored", ok, calls, n.ChapterStarts)
	}
	g.apply(annotation{Recap: n, Label: "meeting"})
	cs := g.chapters()
	if len(cs) != 4 || g.Override != "meeting" {
		t.Fatal("reopen", len(cs))
	}
	var all []line
	for i, sample := range []int{1, 21, 67, 109} {
		idx := (sample - 1) * (len(rows) - 1) / 159
		if cs[i].Lines[0].Key != rows[idx].Key || cs[i].bounds().From != rows[idx].At {
			t.Fatal("wrong boundary", i)
		}
		all = append(all, cs[i].Lines...)
	}
	if !slices.Equal(all, rows) {
		t.Fatal("lost text or provenance")
	}
	t.Logf("one manual call: 160 anchored samples -> 4 chapters covering all %d original records", len(all))
	h.model = func(p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		calls++
		return wire.ModelCompleteResult{StopReason: "end_turn", Text: `{"summary":"补充说明。","chapter_titles":[{"ordinal":1,"title":"社区书展的选址"}]}`}, nil
	}
	renamed, ok := recap(t.Context(), h, g)
	if !ok || calls != 2 || !slices.Equal(renamed.ChapterStarts, n.ChapterStarts) || len(renamed.ChapterNames) != 4 {
		t.Fatal("renaming lost previous start keys")
	}
	n.ChapterStarts[1] = "stale"
	if len(g.chapters()) != 6 {
		t.Fatal("stale plan did not revert to local")
	}
}

func Test075PlanValidation(t *testing.T) {
	xs := syntheticLunch(time.UnixMilli(1800000000000))
	input := recapInput{lines: xs}
	for i := range 160 {
		input.samples = append(input.samples, i*(len(xs)-1)/159)
	}
	first := `{"start_sample":1,"title":"温室番茄育苗"}`
	second := `{"start_sample":58,"title":"合唱节排练"}`
	for _, plan := range []string{
		"", first, second + "," + first,
		first + "," + first, first + "," + second + "," + second,
		first + "," + second + `,{"start_sample":50,"title":"合唱节彩排"}`,
		first + `,{"start_sample":4,"title":"温室番茄光照"}`,
		first + `,{"start_sample":57,"title":"合唱节彩排","end":130}`,
		first + `,{"start_sample":77,"title":"完全无关的词"}`,
		first + `,{"start_sample":58,"title":"合唱节排练 18:00"}`,
		first + `,{"start_sample":-9223372036854775807,"title":"合唱节排练"}`,
		first + `,{"start_sample":161,"title":"环湖骑行"}`,
		first + `,{"start_sample":159,"title":"环湖骑行"}`,
		first + `,{"start_sample":57.5,"title":"合唱节彩排"}`,
	} {
		var n digestNote
		text := `{"summary":"保留概要","chapter_plan":[` + plan + `]}`
		if !decodeRecap(text, &n, input) || n.Summary != "保留概要" || n.ChapterNames != nil || n.ChapterStarts != nil || decodeScene(text, &n, nil) {
			t.Fatal("unsafe plan", plan)
		}
	}
}

func Test075BackgroundChatter(t *testing.T) {
	for _, volume := range []int{330, 785, 1550} {
		xs := noisyLunch(time.UnixMilli(1800000000000), volume, 6)
		// Recurring incidental phrases, scattered over the whole recording.
		fillers := []string{"再加一杯水。", "先等等。", "是不是这个意思？", "旁边还有位置吗？", "我没听清。", "我们慢慢来。", "你觉得怎么样？", "我之前好像听到过。", "先别着急。", "不是那个。", "嗯。", "这个可以。", "那就明天再说。", "今天有点晚了。", "这个不知道。", "好啊。", "唉。", "不太确定。", "还记得吗？", "你刚才说什么？", "再聊一会儿吧。", "要不要换个地方？", "先说完吧。", "附近我没去过。"}
		seed := uint32(75)
		for i := range xs {
			seed = seed*1664525 + 1013904223
			xs[i].Text = fillers[(seed>>8)%uint32(len(fillers))]
			xs[i].Note = nil
		}
		cs := makeSegment(xs).chapters()
		t.Logf("random filler %d turns -> %d chapters", len(xs), len(cs))
		if len(cs) > 2 {
			t.Errorf("random filler produced %d chapters", len(cs))
		}
	}
}
