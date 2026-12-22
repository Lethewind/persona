package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// A native date selector can reach any retained day without stepping through empty dates.
func calendar(d, today time.Time) *wire.Filter {
	f := &wire.Filter{Name: "date", Title: "日期", Value: d.Format(time.DateOnly), Action: wire.Action{ID: "date"}}
	for i := 0; i < timelineKeep; i++ {
		day := today.AddDate(0, 0, -i)
		title := day.Format("1 月 2 日") + "  周" + string([]rune("日一二三四五六")[day.Weekday()])
		if i == 0 {
			title = "今天"
		} else if i == 1 {
			title = "昨天"
		}
		f.Choices = append(f.Choices, wire.Choice{Title: title, Value: day.Format(time.DateOnly)})
	}
	return f
}
func heading(text string) wire.Component {
	return wire.Component{Type: "text", Style: "title", Text: text}
}
func timeKey(key string, index int) string {
	if key == "" {
		return fmt.Sprintf("line-%d", index)
	}
	if len(key) > 116 {
		key = hashID(key)
	}
	return "t" + key
}
func duration(g segment) string {
	seconds := (g.To - g.From) / 1000
	if seconds < 1 {
		return "瞬间"
	}
	if seconds < 60 {
		return fmt.Sprintf("%d 秒", seconds)
	}
	if seconds >= 3600 {
		if seconds/60%60 == 0 {
			return fmt.Sprintf("%d 小时", seconds/3600)
		}
		return fmt.Sprintf("%d 小时 %d 分钟", seconds/3600, seconds/60%60)
	}
	return fmt.Sprintf("%d 分钟", seconds/60)
}

// Section.More asks for a longer snapshot near the bottom. Keep the previous
// components, identities and order intact so the host can retain its scroll.
func growAtEnd(v *wire.View, what string) {
	if len(v.Sections) == 0 {
		return
	}
	last := &v.Sections[len(v.Sections)-1]
	last.More = &wire.More{Title: "继续加载" + what, Action: wire.Action{ID: "more"}}
}
func dayStream(v *wire.View, groups []segment, z *time.Location, st *readerState, title, day string) {
	if len(groups) == 0 {
		sec := part(title, prose("这一天还没有同步的转写。"))
		sec.Key = "day-empty"
		sec.Items[0].Key = "day-empty-message"
		v.Sections = []wire.Section{sec}
		return
	}
	if st.Offset >= len(groups) {
		st.Offset, st.Page = 0, 0
	}
	start := st.Offset
	// Reserve room for management and a time-range link on exceptionally busy days.
	stop := min(len(groups), start+(journalNodes-5)/3)
	end := min(stop, start+(st.Page+1)*segmentPage)
	for i := start; i < end; i++ {
		g := groups[i]
		key := timeKey(g.Key, i)
		icon, color := g.icon()
		timeBlock := heading(stamp(g.From, z))
		timeBlock.Key = key + "-time"
		next := readerState{Day: day, Key: g.Key}
		row := wire.Component{Type: "row", Key: key + "-topic", Icon: icon, IconColor: color,
			Title: short(g.headline(), 32), Subtitle: fmt.Sprintf("%s  ·  %d 条原文  ·  %s", duration(g), len(g.Lines), g.label()),
			Badge: &wire.Badge{Text: g.label(), Color: color}, Action: nav("detail", "会话详情", next)}
		sec := part("", timeBlock, row)
		sec.Key = key
		if i == start {
			sec.Title = fmt.Sprintf("%s    ·    %d 段", title, len(groups))
		}
		v.Sections = append(v.Sections, sec)
	}
	if end < stop {
		growAtEnd(v, "时间段")
	} else if stop < len(groups) {
		tail := readerState{Day: day, Offset: stop}
		row := wire.Component{Type: "row", Key: "t-continue", Title: stamp(groups[stop].From, z) + " 之后的记录", Icon: "clock", Action: nav("interval", "时间线", tail)}
		v.Sections = append(v.Sections, wire.Section{Key: "day-tail", Items: []wire.Component{row}})
	}
}

func transcript(v *wire.View, g segment, z *time.Location, st *readerState) {
	v.Title = "逐句原文"
	lines := slices.Clone(g.Lines)
	slices.SortFunc(lines, compareLine)
	if st.Offset >= len(lines) {
		st.Offset, st.Page = 0, 0
	}
	top := part(fmt.Sprintf("%s   ·   %d 条原文", g.label(), len(lines)), heading(span(g, z)))
	top.Key = "raw-head"
	top.Items[0].Key = "raw-time"
	v.Sections = []wire.Section{top}
	start := st.Offset
	end := min(len(lines), start+(st.Page+1)*linePage)
	used := 2 + len(top.Items) // root and header section
	// Keep each utterance together. A new section every few minutes breaks up
	// long recordings while preserving stable anchors when more is appended.
	var blockTime int64
	for i := start; i < end; i++ {
		x := lines[i]
		key := timeKey(x.Key, i)
		pieces := chunks(x.Text)
		newBlock := i == start || x.At-blockTime >= 180000 || (i-start)%linePage == 0
		if newBlock {
			used++
		}
		if used+1+len(pieces)+2 > journalNodes {
			// Above the host's absolute limit (e.g. imported 64 KiB utterances).
			tail := *st
			tail.Offset, tail.Page = i, 0
			v.Sections = append(v.Sections, part("", wire.Component{Type: "row", Key: "t-continue", Title: time.UnixMilli(x.At).In(z).Format("15:04:05") + " 起的原文", Icon: "clock", Action: nav("interval", "逐句原文", tail)}))
			v.Sections[len(v.Sections)-1].Key = "raw-tail"
			return
		}
		if newBlock {
			blockTime = x.At
			v.Sections = append(v.Sections, wire.Section{Key: "raw-" + key})
		}
		sec := &v.Sections[len(v.Sections)-1]
		who := speaker(x.Speaker) + "    ·    " + time.UnixMilli(x.At).In(z).Format("15:04:05")
		appendUtterance(sec, x, who, pieces, key)
		used += 1 + len(pieces)
	}
	if end < len(lines) {
		growAtEnd(v, "原文")
	} else {
		v.Sections[len(v.Sections)-1].Footer = "「我」为声纹估计。others 为录音内的匿名说话人。每行标注转写来源；未标来源的旧记录无法追溯模型。时间和文字可能有误。"
	}
}

func weekTabs(d, today time.Time) *wire.Tabs {
	monday := d.AddDate(0, 0, -(int(d.Weekday())+6)%7)
	oldest := today.AddDate(0, 0, 1-timelineKeep)
	t := &wire.Tabs{Name: "week", Action: wire.Action{ID: "week"}, Value: d.Format(time.DateOnly)}
	for i, day := range []rune("一二三四五六日") {
		date := monday.AddDate(0, 0, i)
		if !date.Before(oldest) && !date.After(today) {
			t.Items = append(t.Items, wire.Tab{Title: string(day) + " " + date.Format("2"), Value: date.Format(time.DateOnly)})
		}
	}
	// Tabs require at least two choices. On a one-day edge week the
	// second choice jumps into the adjacent available week.
	if len(t.Items) == 1 {
		title, adjacent := "上周", d.AddDate(0, 0, -7)
		if d.Equal(oldest) {
			title, adjacent = "下周", d.AddDate(0, 0, 7)
		}
		t.Items = append(t.Items, wire.Tab{Title: title, Value: adjacent.Format(time.DateOnly)})
	}
	return t
}

func utcLabel(t time.Time) string {
	_, offset := t.Zone()
	sign := "+"
	if offset < 0 {
		sign = "-"
		offset = -offset
	}
	name := fmt.Sprintf("UTC%s%d", sign, offset/3600)
	if offset%3600 != 0 {
		name += fmt.Sprintf(":%02d", offset/60%60)
	}
	return name
}

func metadata(g segment, z *time.Location) string {
	a, b := time.UnixMilli(g.From).In(z), time.UnixMilli(g.To).In(z)
	label := span(g, z) + "  " + utcLabel(a)
	if a.YearDay() != b.YearDay() || a.Year() != b.Year() || utcLabel(a) != utcLabel(b) {
		label = a.Format("15:04") + " " + utcLabel(a) + " – " + b.Format("2006年1月2日 15:04") + " " + utcLabel(b)
	}
	return a.Format("2006年1月2日") + " · " + label
}

// The Android streaming renderer supports a narrower set of styles and
// icons than wire.View. Keep the same stable identities across both transports.
func fitJournal(v *wire.View, platform string) {
	for i := range v.Sections {
		sec := &v.Sections[i]
		// Standard hosts have no time column. Place the time at the left
		// of each tappable topic instead of stacking two full-height rows.
		// Only dayStream topics fold their time into the title. Digest cards
		// also open "detail" but keep their own time heading and row.
		if (platform == "ios" || platform == "web" || platform == "mac") && v.Filter != nil && len(sec.Items) == 2 &&
			sec.Items[0].Type == "text" && strings.HasSuffix(sec.Items[0].Key, "-time") &&
			sec.Items[1].Type == "row" && strings.HasSuffix(sec.Items[1].Key, "-topic") &&
			sec.Items[1].Action != nil && sec.Items[1].Action.ID == "detail" {
			row := sec.Items[1]
			row.Title = sec.Items[0].Text + "    " + row.Title
			row.Icon, row.IconColor = "", ""
			if row.Badge != nil && row.Badge.Text != "" {
				row.Subtitle = strings.TrimSuffix(row.Subtitle, "  ·  "+row.Badge.Text)
			}
			sec.Items = []wire.Component{row}
		}
		for j := range sec.Items {
			c := &sec.Items[j]
			if platform == "android" {
				c.Icon, c.IconColor = "", ""
				if c.Badge != nil {
					c.Badge.Color = ""
				}
				switch c.Style {
				case "title":
					c.Style = ""
				case "headline":
					c.Style = "secondary"
				}
			}
		}
	}
}
