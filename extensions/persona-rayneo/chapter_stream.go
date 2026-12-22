package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func (st *readerState) navigate(action string, values map[string]string) bool {
	if action == "tab" {
		if st.Mode != "" && st.Mode != "chapters" {
			return false
		}
		next := readerState{Day: st.Day, Key: st.Key}
		switch values["tab"] {
		case "chapters":
			next.Mode = "chapters"
		case "summary":
		default:
			return false
		}
		*st = next
		return true
	}
	if st.Mode != "chapters" {
		return false
	}
	key := values["chapter"]
	switch action {
	case "chapter":
		if !hexKey.MatchString(key) {
			return false
		}
		st.Chapter, st.Expanded = key, false
	case "collapse":
		if key == "" || key != st.Chapter {
			return false
		}
		st.Chapter, st.Expanded = "", false
	case "expand":
		if st.Chapter == "" || st.Expanded {
			return false
		}
		st.Expanded = true
	default:
		return false
	}
	st.Offset, st.Page = 0, 0
	return true
}

func episodeHeader(v *wire.View, g segment, z *time.Location, st readerState, warning string) {
	v.Title = "会话详情"
	v.Tabs = &wire.Tabs{Name: "tab", Value: "summary", Action: wire.Action{ID: "tab"}, Items: []wire.Tab{{Title: "总结", Value: "summary"}, {Title: "章节", Value: "chapters"}}}
	if st.Mode == "chapters" {
		v.Tabs.Value = "chapters"
	}
	head := wire.Section{Key: "episode", Title: g.label(), Items: []wire.Component{
		{Type: "text", Style: "title", Key: "episode-title", Text: short(g.headline(), wire.TitleMost)},
		{Type: "text", Style: "secondary", Key: "episode-meta", Text: metadata(g, z)},
	}}
	if g.Source != "" {
		head.Items = append(head.Items, wire.Component{Type: "text", Style: "secondary", Key: "episode-source", Text: g.Source + " 完整原文入口见“逐句原文”。"})
	}
	if g.Reason != "" {
		head.Items = append(head.Items, wire.Component{Type: "text", Style: "secondary", Key: "episode-scene", Text: g.Reason})
	}
	if playback(g.Scene) {
		head.Items = append(head.Items, wire.Component{Type: "text", Key: "episode-media", Text: "媒体内容仅供回顾，不视为你的观点或承诺。"})
	}
	if warning != "" {
		head.Items = append(head.Items, wire.Component{Type: "text", Key: "episode-warning", Text: warning})
	}
	v.Sections = []wire.Section{head}
}

func summaryStream(v *wire.View, g segment, st *readerState) {
	var parts []string
	for _, p := range g.paragraphs() {
		parts = append(parts, chunks(p)...)
	}
	if st.Offset >= len(parts) {
		st.Offset, st.Page = 0, 0
	}
	stop := min(len(parts), st.Offset+journalNodes-24)
	end := min(stop, st.Offset+(st.Page+1)*16)
	sec := wire.Section{Key: "summary"}
	for i := st.Offset; i < end; i++ {
		sec.Items = append(sec.Items, wire.Component{Type: "text", Key: fmt.Sprintf("summary-%d", i), Text: parts[i]})
	}
	if end < stop {
		sec.More = &wire.More{Title: "继续加载总结", Action: wire.Action{ID: "more"}}
	} else if end < len(parts) {
		tail := *st
		tail.Offset, tail.Page = end, 0
		sec.Items = append(sec.Items, wire.Component{Type: "row", Key: "summary-continue", Title: "继续阅读总结", Action: nav("interval", "总结", tail)})
	}
	if g.Recap != nil {
		sec.Footer = "总结由模型生成，内容可能有误。"
	} else if len(g.Notes) > 0 {
		sec.Footer = "从已有模型摘要中选取话题要点，可能有遗漏或误差。完整对话见章节和逐句原文。"
	}
	raw := readerState{Day: st.Day, Key: st.Key, Mode: "raw"}
	link := wire.Component{Type: "row", Key: "episode-raw", Icon: "doc", Title: "逐句原文", Subtitle: fmt.Sprintf("按时间顺序 · %d 条", len(g.Lines)), Action: nav("raw", "逐句原文", raw)}
	v.Sections = append(v.Sections, sec, wire.Section{Key: "raw-link", Items: []wire.Component{link}})
}

// Keep space for three maximum-size turns even with every header visible.
const chapterWindow = 32

func chapterStream(v *wire.View, g segment, z *time.Location, st *readerState) error {
	cs := g.chapters()
	if st.Start >= len(cs) {
		return invalidPage()
	}
	stop := min(len(cs), st.Start+chapterWindow)
	end := min(stop, st.Start+(st.ListPage+1)*12)
	found := false
	for _, c := range cs[st.Start:end] {
		b := c.bounds()
		key := "c" + b.Key
		open := st.Chapter == b.Key
		a := &wire.Action{ID: "chapter", Values: map[string]string{"chapter": b.Key}}
		if open {
			a.ID = "collapse"
			found = true
		}
		topic := wire.Component{Key: key + "-topic", Type: "row", Title: c.Title, Subtitle: span(b, z), Action: a}
		sec := wire.Section{Key: key, Items: []wire.Component{topic}}
		if open {
			// Reserve a row for each topic and both possible interval links.
			budget := journalNodes - 2 - len(v.Sections[0].Items) - 2*(end-st.Start) - 3
			if err := inlineLines(&sec, c.Lines, z, st, budget); err != nil {
				return err
			}
		}
		v.Sections = append(v.Sections, sec)
	}
	if !found && st.Chapter != "" {
		return invalidPage()
	}
	if end < stop && !st.Expanded {
		growAtEnd(v, "章节")
	} else if end < len(cs) {
		tail := readerState{Day: st.Day, Key: st.Key, Mode: "chapters", Start: end}
		link := wire.Component{Type: "row", Key: "chapter-continue", Title: stamp(cs[end].Lines[0].At, z) + " 起的章节", Action: nav("interval", "章节", tail)}
		v.Sections = append(v.Sections, wire.Section{Key: "chapter-tail", Items: []wire.Component{link}})
	}
	return nil
}

func inlineLines(sec *wire.Section, xs []line, z *time.Location, st *readerState, budget int) error {
	if st.Offset >= len(xs) {
		return invalidPage()
	}
	end := min(len(xs), 3)
	if st.Expanded {
		end = min(len(xs), st.Offset+(st.Page+1)*linePage)
	}
	sec.Footer = "「我」为声纹估计，其他人仅为录音内的匿名标记。未标转写来源的旧记录无法追溯模型。"
	for i := st.Offset; i < end; i++ {
		x := xs[i]
		pieces := chunks(x.Text)
		if 1+len(pieces) > budget {
			tail := *st
			tail.Offset, tail.Page = i, 0
			sec.Items = append(sec.Items, wire.Component{Type: "row", Key: sec.Key + "-continue", Title: time.UnixMilli(x.At).In(z).Format("15:04:05") + " 起的原文", Action: nav("interval", "章节原文", tail)})
			return nil
		}
		budget -= 1 + len(pieces)
		name := strings.Replace(speaker(x.Speaker), "others · ", "其他人 · ", 1)
		who := time.UnixMilli(x.At).In(z).Format("15:04:05") + "  ·  " + name
		appendUtterance(sec, x, who, pieces, timeKey(x.Key, i))
	}
	if end < len(xs) {
		if st.Expanded {
			sec.More = &wire.More{Title: "继续加载原文", Action: wire.Action{ID: "more"}}
		} else {
			button := tap("expand", "展开原文")
			button.Key = sec.Key + "-expand"
			sec.Items = append(sec.Items, button)
		}
	}
	return nil
}

func appendUtterance(sec *wire.Section, x line, who string, pieces []string, key string) {
	if label := asrLabel(x.ASR); label != "" {
		who += "  ·  转写来源：" + label
	}
	sec.Items = append(sec.Items, wire.Component{Key: key + "-who", Type: "text", Style: "headline", Text: who})
	for j, text := range pieces {
		body := prose(text)
		body.Key = fmt.Sprintf("%s-b%d", key, j)
		sec.Items = append(sec.Items, body)
	}
}
