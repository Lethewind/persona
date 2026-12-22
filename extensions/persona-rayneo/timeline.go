package main

import (
	"context"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"os"
	"slices"
	"strings"
	"time"
	_ "time/tzdata"
)

type readerState struct {
	Day, Key, Mode string
	Page           int
	Offset         int `json:",omitempty"`
	Editing        bool
	Binding        string
	Chapter        string `json:",omitempty"`
	Expanded       bool   `json:",omitempty"`
	Start          int    `json:",omitempty"`
	ListPage       int    `json:",omitempty"`
	DigestPage     int    `json:",omitempty"`
}

func (st readerState) valid() bool {
	if st.Start < 0 || st.Start > 1000000 || st.ListPage < 0 || st.ListPage > 100000 || st.DigestPage < 0 || st.DigestPage > 100000 || st.Page < 0 || st.Page > 100000 || st.Offset < 0 || st.Offset > 1000000 {
		return false
	}
	if st.Key != "" && !hexKey.MatchString(st.Key) {
		return false
	}
	if st.Mode == "chapters" {
		return st.Key != "" && (st.Chapter == "" || hexKey.MatchString(st.Chapter)) && (!st.Expanded || st.Chapter != "") && (st.Expanded || st.Offset == 0)
	}
	return st.Chapter == "" && !st.Expanded && st.Start == 0 && st.ListPage == 0
}

// A native stream counts the root and sections too. Leave a margin
// below the 300-node topology limit for host decoration.
const journalNodes = wire.ItemsMost - 5
const segmentPage = 8
const linePage = 12

func nav(id, title string, state readerState) *wire.Action {
	return &wire.Action{ID: id, Push: &wire.Push{State: ext.EncodeState(state), Title: title}}
}
func tap(id, title string) wire.Component {
	return wire.Component{Type: "button", Title: title, Action: &wire.Action{ID: id}}
}
func prose(v string) wire.Component { return wire.Component{Type: "text", Text: v} }
func part(title string, items ...wire.Component) wire.Section {
	return wire.Section{Title: title, Items: items}
}
func zoneOf(tz string) *time.Location {
	if tz != "" && tz != "Local" {
		if z, e := time.LoadLocation(tz); e == nil {
			return z
		}
	}
	return time.FixedZone("UTC+8", 28800)
}
func stamp(ms int64, z *time.Location) string { return time.UnixMilli(ms).In(z).Format("15:04") }
func span(g segment, z *time.Location) string {
	a, b := stamp(g.From, z), stamp(g.To, z)
	if a == b {
		start, end := time.UnixMilli(g.From).In(z), time.UnixMilli(g.To).In(z)
		a, b = start.Format("15:04:05"), end.Format("15:04:05")
		if a == b {
			return a
		}
	}
	return a + " – " + b
}
func (g segment) label() string {
	if g.Scene == "unknown" {
		return sceneNames[g.Scene]
	}
	if g.Override != "" {
		return sceneNames[g.Scene]
	}
	return "疑似" + sceneNames[g.Scene]
}
func (g segment) icon() (string, string) {
	switch g.Scene {
	case "live", "video", "media":
		return "video", "purple"
	case "meeting":
		return "calendar", "blue"
	case "solo":
		return "person", "teal"
	case "chat":
		return "chat", "teal"
	}
	return "clock", "gray"
}
func speaker(tag string) string {
	switch tag {
	case "self":
		return "我"
	case "unknown", "":
		return "未辨认"
	case "mixed":
		return "多人重叠"
	}
	return "others · " + tag
}
func chunks(text string) []string {
	var res []string
	rs := []rune(text)
	for len(rs) > 0 {
		n := min(960, len(rs))
		res = append(res, string(rs[:n]))
		rs = rs[n:]
	}
	return res
}
func asrLabel(id string) string {
	switch id {
	case "qwen":
		return "千问 3.1"
	case "ark":
		return "方舟"
	case "local":
		return "本机"
	}
	return ""
}
func indexOf(gs []segment, k string) int {
	return slices.IndexFunc(gs, func(g segment) bool { return g.Key == k })
}
func (s *importer) timeline(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	return s.reader(ctx, r, false)
}
func (s *importer) timelineAction(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	v, err := s.reader(ctx, r, true)
	if err != nil {
		return nil, err
	}
	if r != nil && r.Hub != nil && s.timelineActive && (r.Action == "purge" || r.Action == "recap" || strings.HasPrefix(r.Action, "mark_")) {
		_ = r.Hub.Invalidate("journal")
	}
	return &wire.ActionResult{View: v}, nil
}
func invalidPage() error {
	return &ext.Error{Code: "invalid", Message: "页面已变化，请返回智记重新打开。"}
}
func (s *importer) reader(ctx context.Context, r *ext.UIRequest, act bool) (*wire.View, error) {
	v := &wire.View{Title: "智记", NoCache: true}
	if r != nil {
		defer fitJournal(v, r.Platform)
	}
	if r == nil || s.readerArchive() == "" || !(s.cfg.Import || s.cfg.Gateway) {
		v.Sections = []wire.Section{{Key: "unbound", Title: "尚未连接智记", Items: []wire.Component{{Key: "unbound-message", Type: "text", Text: "请在雷鸟扩展中配置官方智记，或选择手机并开启设备转写。"}}}}
		return v, nil
	}
	z := zoneOf(r.TZ)
	now := time.Now().In(z)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, z)
	oldest := today.AddDate(0, 0, 1-timelineKeep)
	st := readerState{}
	if r.DecodeState(&st) != nil || !st.valid() {
		return nil, invalidPage()
	}
	d := today
	if st.Day != "" {
		var err error
		d, err = time.ParseInLocation(time.DateOnly, st.Day, z)
		if err != nil || d.Before(oldest) || d.After(today) {
			return nil, invalidPage()
		}
	}
	a := ""
	if act {
		a = r.Action
	}
	switch a {
	case "earlier", "later", "today", "date", "week":
		if st.Key != "" || st.Mode != "" {
			return nil, invalidPage()
		}
		switch a {
		case "date", "week":
			day, err := time.ParseInLocation(time.DateOnly, r.Values[a], z)
			if err != nil || day.Before(oldest) || day.After(today) {
				return nil, invalidPage()
			}
			d = day
		case "earlier":
			if d.After(oldest) {
				d = d.AddDate(0, 0, -1)
			}
		case "later":
			if d.Before(today) {
				d = d.AddDate(0, 0, 1)
			}
		case "today":
			d = today
		}
		st.Page, st.Offset = 0, 0
		st.Day = d.Format(time.DateOnly)
		if d.Equal(today) {
			st.Day = ""
		}
	case recordDigestJournalNextID, recordDigestJournalPrevID:
		if !s.cfg.Gateway || !s.digest.enabled.Load() || st.Key == "" || st.Mode != "" || len(r.Values) != 0 {
			return nil, invalidPage()
		}
		if a == recordDigestJournalNextID {
			st.DigestPage = min(st.DigestPage+1, 100000)
		} else {
			st.DigestPage = max(st.DigestPage-1, 0)
		}
		a = ""
	case "more", "next", "prev":
		// A stale action from before the upgrade must never shrink the list.
		if st.Mode == "manage" || st.Key == "" && st.Mode != "" || st.Key != "" && st.Mode != "raw" && st.Mode != "" && st.Mode != "chapters" {
			return nil, invalidPage()
		}
		if st.Mode == "chapters" && !st.Expanded {
			st.ListPage = min(st.ListPage+1, 100000)
		} else if a != "prev" {
			st.Page = min(st.Page+1, 100000)
		}
	case "tab", "chapter", "collapse", "expand":
		if st.Key == "" || !st.navigate(a, r.Values) {
			return nil, invalidPage()
		}
		a = ""
	case "", "refresh":
	case "purge":
		if s.cfg.Gateway || st.Key != "" || st.Mode != "manage" {
			return nil, invalidPage()
		}
		s.journal.mu.Lock()
		base := s.readerArchive()
		if base == "" || st.Binding != hashID(base) {
			s.journal.mu.Unlock()
			return nil, invalidPage()
		}
		e := os.RemoveAll(base)
		s.journal.mu.Unlock()
		if e != nil {
			return nil, invalidPage()
		}
		v.Sections = []wire.Section{{Key: "purged", Items: []wire.Component{{Key: "purged-message", Type: "text", Text: "当前设备的时间线副本已清除。知识库文档未改动。"}}}}
		return v, nil
	default:
		if st.Key == "" || st.Mode != "" {
			return nil, invalidPage()
		}
	}
	base := s.readerArchive()
	var groups []segment
	var e error
	if s.cfg.Gateway {
		groups, e = s.readerDay(d)
	} else {
		groups, e = s.day(d)
	}
	if e != nil || base != s.readerArchive() {
		return nil, invalidPage()
	}
	// The official memory portal supplies a stable Session for every clip.
	// Gateway records must be shown at that native session granularity. The
	// five-minute episode split remains useful for device-only timelines and
	// internal processing, but it made one official all-day record appear as
	// several unrelated cards.
	if s.cfg.Gateway {
		// A state token issued before the native-session grouping may still
		// contain the old five-minute segment key. Resolve it to the portal
		// Session before replacing the groups, so an already-open page does not
		// fail with a misleading "页面已变化" response.
		if st.Key != "" {
			for _, raw := range groups {
				if raw.Key == st.Key && len(raw.Lines) > 0 && raw.Lines[0].Session != "" {
					st.Key = raw.Lines[0].Session
					break
				}
			}
		}
		groups = gatewaySessions(groups)
	}
	if st.Mode == "manage" && st.Key == "" {
		v.Title = "时间线管理"
		if s.cfg.Gateway {
			v.Sections = []wire.Section{{Key: "retention", Title: "官方智记", Items: []wire.Component{{Key: "gateway-copy", Type: "text", Text: "按日显示最近 30 天已导入的官方转写。关闭官方导入恢复设备视图，已保存内容不会被删除。"}}}}
			return v, nil
		}
		del := tap("purge", "清除当前设备的时间线")
		del.Key = "purge"
		del.Action.Confirm = "清除此设备的时间线、概要和标注？知识库中的资料仍保留。"
		v.Sections = []wire.Section{part("本地保存", prose("插件仅保留当前绑定设备近 30 天的时间线副本，包含逐句文字，不保存音频。清除副本与删除知识库文档互相独立。"), del)}
		v.Sections[0].Key = "storage"
		v.Sections[0].Items[0].Key = "retention"
	} else if st.Key == "" {
		if st.Mode != "" {
			return nil, invalidPage()
		}
		// Android streams reject refresh_after. Sync and edits invalidate
		// the journal through the SDK, including on manual import.
		if r.Platform != "android" {
			v.RefreshAfter = 120
		}
		dayTitle := d.Format("2006年1月2日")
		if d.Equal(today) {
			dayTitle = "今天  ·  " + dayTitle
		} else if d.Equal(today.AddDate(0, 0, -1)) {
			dayTitle = "昨天  ·  " + dayTitle
		}
		v.Filter = calendar(d, today)
		v.Tabs = weekTabs(d, today)
		dayTitle += "  ·  " + utcLabel(d)
		if s.cfg.Gateway && s.digest.enabled.Load() {
			for i := range groups {
				if in, ok := s.recordDigestDisplayInputFor(groups[i].Key); ok && in.Digest.Title != "" {
					groups[i].Recap = &digestNote{Title: in.Digest.Title, Summary: in.Digest.Summary.Text, Coverage: "本地模型推导"}
				}
			}
		}
		dayStream(v, groups, z, &st, dayTitle, d.Format(time.DateOnly))
		if r.Platform == "android" {
			v.Sections[0].Title = "时间线  ·  " + utcLabel(d)
		}
		if s.cfg.Gateway {
			v.Title = "智记 · 官方转写"
			v.Sections[0].Title = "官方转写 · " + dayTitle
			if ts := s.recordDigestTimelineSections(r, z, d.Format(time.DateOnly), groups); len(ts) > 0 {
				v.Sections = append(v.Sections, ts...)
			}
		}
		manage := part("", wire.Component{Key: "t-manage", Type: "row", Title: "时间线管理", Icon: "settings", Action: nav("manage", "时间线管理", readerState{Mode: "manage", Binding: hashID(base)})})
		manage.Key = "manage"
		v.Sections = append(v.Sections, manage)
	} else {
		i := indexOf(groups, st.Key)
		if i < 0 {
			return nil, invalidPage()
		}
		g := groups[i]
		if s.cfg.Gateway && s.digest.enabled.Load() {
			if in, ok := s.recordDigestDisplayInputFor(g.Key); ok && in.Digest.Title != "" {
				g.Recap = &digestNote{Title: in.Digest.Title, Summary: in.Digest.Summary.Text, Coverage: "本地模型推导"}
			}
		}
		if s.cfg.Gateway && (a == "edit_scene" || strings.HasPrefix(a, "mark_") || a == "recap") {
			return nil, invalidPage()
		}
		canModel := !s.cfg.Gateway && s.cfg.Summarize && s.models
		warning := ""
		if a == "edit_scene" {
			st.Editing = !st.Editing
		} else if a == "recap" {
			if !canModel {
				return nil, invalidPage()
			}
			if n, ok := recap(ctx, s.host, g); ok && s.annotate(base, g, "", n) == nil {
				st.Offset, st.Page = 0, 0
				g.apply(annotation{Label: g.Override, Recap: n})
			} else {
				warning = "暂未生成新概要，已保留原文和已有概要。"
			}
		} else if strings.HasPrefix(a, "mark_") {
			st.Editing = false
			id := strings.TrimPrefix(a, "mark_")
			if id == "auto" {
				id = ""
			} else if !validScene(id) {
				return nil, invalidPage()
			}
			if s.annotate(base, g, id, nil) != nil {
				return nil, invalidPage()
			}
			g = makeSegment(g.Lines)
			g.apply(annotation{Label: id, Recap: groups[i].Recap})
			if id == "" {
				// Clearing a legacy label can rejoin the surrounding episode.
				updated, err := s.readerDay(d)
				if err != nil {
					return nil, invalidPage()
				}
				for _, part := range updated {
					if slices.ContainsFunc(part.Lines, func(x line) bool { return x.Key == st.Key }) {
						st.Key, g = part.Key, part
						break
					}
				}
			}
		} else if a != "" && a != "more" && a != "next" && a != "prev" && a != "refresh" {
			return nil, invalidPage()
		}
		if st.Mode == "raw" {
			transcript(v, g, z, &st)
		} else if st.Mode == "" || st.Mode == "chapters" {
			g.topics = g.chapters()
			episodeHeader(v, g, z, st, warning)
			if st.Mode == "chapters" {
				if err := chapterStream(v, g, z, &st); err != nil {
					return nil, err
				}
			} else {
				summaryStream(v, g, &st)
				if s.cfg.Gateway {
					v.Sections = append(v.Sections, s.recordDigestJournalSections(r, &st, g, groups)...)
				} else {
					var options []wire.Component
					if canModel {
						b := tap("recap", "重新总结整段")
						b.Action.Confirm = "将这段转写交给已配置的信息处理模型重新总结、划分话题并整理章节标题？长会话会按时间抽取片段。可能产生模型费用，不会创建待办。"
						options = append(options, b)
					}
					if !st.Editing {
						options = append(options, wire.Component{Type: "row", Icon: "tag", Title: "校正场景", Subtitle: g.label(), Action: &wire.Action{ID: "edit_scene"}})
					} else {
						options = append(options, tap("edit_scene", "收起场景选项"))
						if g.Override != "" {
							options = append(options, tap("mark_auto", "恢复自动判断"))
						}
						for _, k := range []string{"live", "video", "media", "chat", "meeting", "solo", "unknown"} {
							if k != g.Override {
								options = append(options, tap("mark_"+k, "标为"+sceneNames[k]))
							}
						}
					}
					for j := range options {
						options[j].Key = "option-" + options[j].Action.ID
					}
					sec := part("", options...)
					sec.Key = "options"
					if st.Editing {
						sec.Footer = "标注只影响时间线和后续场景判断，不会改写原文或撤回已有事项。"
					}
					v.Sections = append(v.Sections, sec)
				}
			}
		} else {
			return nil, invalidPage()
		}
	}
	if base != s.readerArchive() {
		return nil, invalidPage()
	}
	v.State = ext.EncodeState(st)
	return v, nil
}
