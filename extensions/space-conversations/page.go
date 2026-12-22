package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// allValue is the switcher's choice for every space; a space's slug may not take it (validSlug).
	allValue = "all"
	// newValue is the switcher's choice to create a new space; a space's slug may not take it (validSlug).
	newValue = "new"
	// pickPrefix names the space in a space row's unique action id (and for pre-UI-4 clients without action values).
	pickPrefix = "pick:"
	// chatPrefix names the conversation in a recent-conversation row's unique action id.
	chatPrefix = "chat:"
	// editPrefix names the space in an edit-picker row's unique action id.
	editPrefix = "edit:"
	// startPrefix names the space in a start button's action id for apps that send no action values.
	startPrefix = "start:"
	// switchActionID is the dedicated action id for the top-level tabs/filter switcher so it never collides with pick:<slug> rows.
	switchActionID = "switch"
	// tabsMost is how many items tabs hold (All and + New space included); more spaces get a drop-down filter.
	tabsMost = 8
	// filterMost is how many choices a filter holds.
	filterMost = 100
	// fetchMost spaces are read per page, fetchParallel at a time; the rest are listed without counts.
	fetchMost     = 20
	fetchParallel = 4
	// conversationsLimit is how many conversations a page asks per space.
	conversationsLimit = 20
	// mergedMost is how many conversations the page of every space lists.
	mergedMost = 30
	// excerptLines and excerptRunes bound the SPACE.md excerpt.
	excerptLines = 8
	excerptRunes = 600
	// tabTitleMost and tabBadgeMost are the tab's title and badge bounds.
	tabTitleMost = 40
	tabBadgeMost = 8
	// startLabelMost bounds the space name embedded in the quick-start heading and button title.
	startLabelMost = 24
)

// Foreground wait budgets for non-critical or fan-out reads so space switching stays responsive
// and never exceeds the Hub's uiTimeout; tests may shorten these.
var (
	spaceMDWait       = 1200 * time.Millisecond
	launchersWait     = 1200 * time.Millisecond
	allSpaceMDBudget  = 1500 * time.Millisecond
	conversationsWait = 4 * time.Second
	siblingWait       = 1200 * time.Millisecond
)

// clock is the time relative times are written against; tests set it.
var clock = time.Now

// env is what a page needs from the request: the app's UI version (0: not said, the newest) and its time zone.
type env struct {
	ui  int
	loc *time.Location
	now time.Time
}

func envOf(r *ext.UIRequest) env {
	loc := time.Local
	if r != nil && r.TZ != "" {
		if l, err := time.LoadLocation(r.TZ); err == nil {
			loc = l
		}
	}
	e := env{loc: loc, now: clock()}
	if r != nil {
		e.ui = r.UIVersion
	}
	return e
}

// atLeast says whether the app draws UI version v; an app that does not say draws the newest.
func (e env) atLeast(v int) bool { return e.ui == 0 || e.ui >= v }

// spaceInfo is what the page read about one space.
type spaceInfo struct {
	track   Track
	fetched bool
	machine string
	total   int
	chats   []Conversation
	chatErr error
	withMD  bool
	md      string
	mdErr   error
}

// fetchAll reads conversations and SPACE.md for the overview page ("all") concurrently with bounded per-call
// and aggregate budgets so slow/offline spaces never fail or stall the page.
func fetchAll(ctx context.Context, c *Client, cache *pageCache, infos []*spaceInfo) {
	sem := make(chan struct{}, fetchParallel)
	mdBudgetCtx, cancelMD := context.WithTimeout(ctx, allSpaceMDBudget)
	defer cancelMD()
	var wg sync.WaitGroup
	for _, info := range infos {
		wg.Add(1)
		go func(info *spaceInfo) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			convCtx, cancelConv := context.WithTimeout(ctx, conversationsWait)
			info.fetched = true
			info.machine, info.total, info.chats, info.chatErr = c.SpaceConversations(convCtx, info.track.Slug, conversationsLimit)
			cancelConv()
			if info.chatErr != nil {
				log.Printf("空间对话：读取空间 %s 的对话失败：%v", info.track.Slug, info.chatErr)
			} else {
				cache.setCount(info.track.Slug, info.total, clock())
			}
		}(info)
		if info.withMD {
			wg.Add(1)
			go func(info *spaceInfo) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				info.md, info.mdErr = cache.fetchSpaceMDBounded(mdBudgetCtx, c, info.track.Slug, spaceMDWait)
			}(info)
		}
	}
	wg.Wait()
}

// fetchSelected reads the chosen space's conversations, SPACE.md (cached / short-timeout), optional launchers
// (cached / short-timeout), and any uncached sibling space counts needed for tab badges in parallel.
func fetchSelected(ctx context.Context, c *Client, cache *pageCache, selected *spaceInfo, siblings []*spaceInfo, wantLaunchers bool) TrackLaunchers {
	var (
		wg        sync.WaitGroup
		launchers TrackLaunchers
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		convCtx, cancel := context.WithTimeout(ctx, conversationsWait)
		defer cancel()
		selected.fetched = true
		selected.machine, selected.total, selected.chats, selected.chatErr = c.SpaceConversations(convCtx, selected.track.Slug, conversationsLimit)
		if selected.chatErr != nil {
			log.Printf("空间对话：读取空间 %s 的对话失败：%v", selected.track.Slug, selected.chatErr)
		} else {
			cache.setCount(selected.track.Slug, selected.total, clock())
		}
	}()
	if selected.withMD {
		wg.Add(1)
		go func() {
			defer wg.Done()
			selected.md, selected.mdErr = cache.fetchSpaceMDBounded(ctx, c, selected.track.Slug, spaceMDWait)
		}()
	}
	if wantLaunchers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			launchers = cache.fetchLaunchersBounded(ctx, c)
		}()
	}
	if len(siblings) > 0 {
		sem := make(chan struct{}, fetchParallel)
		for _, info := range siblings {
			wg.Add(1)
			go func(info *spaceInfo) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				sCtx, cancel := context.WithTimeout(ctx, siblingWait)
				defer cancel()
				info.fetched = true
				info.machine, info.total, info.chats, info.chatErr = c.SpaceConversations(sCtx, info.track.Slug, 1)
				if info.chatErr != nil {
					log.Printf("空间对话：读取空间 %s 的对话计数失败：%v", info.track.Slug, info.chatErr)
				} else {
					cache.setCount(info.track.Slug, info.total, clock())
				}
			}(info)
		}
	}
	wg.Wait()
	return launchers
}

// pageView draws the space page (home, and space with its state): a switcher of the spaces, then the chosen space
// (sel), or every space when sel is "" or all, or names a space that is gone.
func pageView(ctx context.Context, c *Client, cache *pageCache, e env, sel string) (*wire.View, error) {
	if cache == nil {
		cache = &pageCache{}
	}
	tracks, err := c.Tracks(ctx)
	if err != nil {
		return nil, err
	}
	sel = strings.TrimSpace(sel)
	if sel == allValue {
		sel = ""
	}
	var selected *Track
	for i := range tracks {
		slug := strings.TrimSpace(tracks[i].Slug)
		if sel != "" && slug == sel && isSpace(tracks[i]) {
			t := tracks[i]
			t.Slug = slug
			selected = &t
			break
		}
	}
	missing := sel != "" && selected == nil

	var spaces []Track
	seenSlug := make(map[string]struct{}, len(tracks))
	for _, t := range tracks {
		slug := strings.TrimSpace(t.Slug)
		if !isActiveSpace(t) || slug == "" {
			continue
		}
		if _, dup := seenSlug[slug]; dup {
			continue
		}
		seenSlug[slug] = struct{}{}
		t.Slug = slug
		spaces = append(spaces, t)
	}
	if selected != nil && selected.Archived {
		if _, dup := seenSlug[selected.Slug]; !dup {
			// still in the switcher, so its value is one of the items
			spaces = append(spaces, *selected)
		}
	}
	if len(spaces) == 0 {
		var items []wire.Component
		if missing {
			items = append(items, secondary("这个空间已不存在。"))
		}
		items = append(items, button("new", "新建空间", nil), noSpaces())
		return &wire.View{Title: "空间对话", State: allValue, Sections: []wire.Section{{Title: "空间", Items: items}}, RefreshAfter: 60}, nil
	}

	infos := map[string]*spaceInfo{}
	var launchers TrackLaunchers
	if selected != nil {
		selInfo := &spaceInfo{track: *selected, withMD: true}
		infos[selected.Slug] = selInfo
		// Filter drop-downs (UI >= 3 with >6 spaces, or UI == 3) do not render count badges, so skip sibling fetches there.
		switcherUsesBadges := (e.atLeast(4) && len(spaces)+2 <= tabsMost) || !e.atLeast(3)
		var siblings []*spaceInfo
		if switcherUsesBadges {
			now := clock()
			for i, t := range spaces {
				if t.Slug == selected.Slug || i >= fetchMost {
					continue
				}
				info := &spaceInfo{track: t}
				infos[t.Slug] = info
				if total, ok := cache.getCount(t.Slug, now); ok {
					info.fetched = true
					info.total = total
				} else {
					siblings = append(siblings, info)
				}
			}
		}
		launchers = fetchSelected(ctx, c, cache, selInfo, siblings, !selected.Archived)
	} else {
		var batch []*spaceInfo
		for i, t := range spaces {
			if i >= fetchMost {
				continue
			}
			info := &spaceInfo{track: t, withMD: true}
			infos[t.Slug] = info
			batch = append(batch, info)
		}
		fetchAll(ctx, c, cache, batch)
	}

	value := allValue
	if selected != nil {
		value = selected.Slug
	}
	v := &wire.View{Title: "空间对话", State: value, RefreshAfter: 30}
	ids := &actionIDs{}
	switcherRows := switcher(v, e, spaces, infos, value, ids)
	if selected != nil {
		v.Title = spaceTitle(*selected)
		if len(switcherRows) > 0 {
			v.Sections = append(v.Sections, wire.Section{Items: switcherRows})
		}
		v.Sections = append(v.Sections, selectedSections(e, infos[selected.Slug], launchers, countItems(v), ids)...)
		return v, nil
	}
	v.Sections = allSections(e, spaces, infos, missing, ids)
	return v, nil
}

func countItems(v *wire.View) int {
	n := 0
	for _, s := range v.Sections {
		n += len(s.Items)
	}
	return n
}

type switchItem struct{ value, title, badge string }

// switcher sets the view's tabs (at most tabsMost items) or filter, as the app draws them, with "+ 新建空间" at the end.
// An app before UI version 3 gets rows instead, returned for the page of one space.
func switcher(v *wire.View, e env, spaces []Track, infos map[string]*spaceInfo, value string, ids *actionIDs) []wire.Component {
	items := []switchItem{{value: allValue, title: "全部"}}
	for _, t := range spaces {
		it := switchItem{value: t.Slug, title: clipRunes(spaceTitle(t), tabTitleMost)}
		if info := infos[t.Slug]; info != nil && info.fetched && info.chatErr == nil {
			it.badge = countBadge(info.total)
		}
		items = append(items, it)
	}
	items = append(items, switchItem{value: newValue, title: "+ 新建空间"})
	switchAct := wire.Action{ID: switchActionID}
	switch {
	case e.atLeast(4) && len(items) <= tabsMost:
		ids.claim(switchActionID)
		tabs := &wire.Tabs{Name: "space", Value: value, Action: switchAct}
		for _, it := range items {
			tabs.Items = append(tabs.Items, wire.Tab{Value: it.value, Title: it.title, Badge: it.badge})
		}
		v.Tabs = tabs
	case e.atLeast(3):
		ids.claim(switchActionID)
		filter := &wire.Filter{Name: "space", Title: "空间", Value: value, Action: switchAct}
		for _, it := range limitChoices(items, value) {
			filter.Choices = append(filter.Choices, wire.Choice{Value: it.value, Title: it.title})
		}
		v.Filter = filter
	default:
		if value == allValue {
			return nil
		}
		var rows []wire.Component
		for _, it := range limitChoices(items, value) {
			row := wire.Component{Type: wire.ComponentRow, Title: it.title, Value: it.badge, Action: pickAction(e, it.value, ids)}
			if it.value == value {
				row.Badge = &wire.Badge{Text: "当前"}
			}
			rows = append(rows, row)
		}
		return rows
	}
	return nil
}

// limitChoices keeps at most filterMost items, the chosen one among them.
func limitChoices(items []switchItem, value string) []switchItem {
	if len(items) <= filterMost {
		return items
	}
	out := slices.Clone(items[:filterMost])
	if !slices.ContainsFunc(out, func(it switchItem) bool { return it.value == value }) {
		if i := slices.IndexFunc(items, func(it switchItem) bool { return it.value == value }); i >= 0 {
			out[filterMost-1] = items[i]
		}
	}
	return out
}

// pickAction chooses a space with a per-control unique action ID ("pick:<slug>" when it fits in 128 bytes, else a bounded hash id).
// UI version 4+ also carries {space} in Values; pre-UI-4 relies on the action ID unless the slug exceeds 128 bytes.
func pickAction(e env, value string, ids *actionIDs) *wire.Action {
	if ids == nil {
		ids = &actionIDs{}
	}
	id := ids.forKey("pick", value)
	if e.atLeast(4) || id != pickPrefix+strings.TrimSpace(value) {
		return action(id, map[string]string{"space": clipRunes(value, wire.StringMost)})
	}
	return action(id, nil)
}

// startAction binds the target space slug explicitly on the quick-start button: values {slug} on UI version 4+,
// or start:<slug> in the action id on older apps that drop action values (falling back to values when >128 bytes).
func startAction(e env, slug string) *wire.Action {
	if e.atLeast(4) || len(startPrefix)+len(slug) > 128 {
		return &wire.Action{ID: "start", Submit: true, Values: map[string]string{"slug": clipRunes(slug, wire.StringMost)}}
	}
	return &wire.Action{ID: startPrefix + slug, Submit: true}
}

// countBadge writes a count for a tab's badge: nothing for none, 99+ above 99.
func countBadge(n int) string {
	switch {
	case n <= 0:
		return ""
	case n > 99:
		return "99+"
	}
	return clipRunes(strconv.Itoa(n), tabBadgeMost)
}

// selectedSections draws one space in conversation-first order: a compact quick-start box (explicitly naming the
// current space, with launcher, model and effort selectors when the hub provides them, unless archived), recent
// conversations on the first screen, and a folded single-line SPACE.md summary with view/edit and archive below.
// used is how many items the view already has.
func selectedSections(e env, info *spaceInfo, launchers TrackLaunchers, used int, ids *actionIDs) []wire.Section {
	if ids == nil {
		ids = &actionIDs{}
	}
	t := info.track
	slug := t.Slug
	var sections []wire.Section
	if !t.Archived {
		label := clipRunes(spaceTitle(t), startLabelMost)
		startItems := []wire.Component{
			{
				Type:        wire.ComponentField,
				Name:        "prompt",
				Label:       "消息",
				Kind:        wire.FieldKindText,
				Placeholder: clipRunes(fmt.Sprintf("向「%s」发消息，直接开始新对话…", label), wire.StringMost),
			},
		}
		if len(launchers.Launchers) > 0 {
			defaultLabel := "跟随默认"
			if launchers.Default.Launcher != "" {
				defaultLabel = "默认（" + clipRunes(launchers.Default.Launcher, 24) + "）"
			}
			choices := []wire.Choice{{Value: "", Title: defaultLabel}}
			seenLaunchers := map[string]struct{}{"": {}}
			for _, l := range launchers.Launchers {
				if len(choices) >= filterMost {
					break
				}
				name := strings.TrimSpace(l.Name)
				if name == "" {
					continue
				}
				if _, dup := seenLaunchers[name]; dup {
					continue
				}
				seenLaunchers[name] = struct{}{}
				label := cmp.Or(strings.TrimSpace(l.DisplayName), name)
				if l.DefaultModel != "" {
					label += " · " + l.DefaultModel
				}
				choices = append(choices, wire.Choice{Value: clipRunes(name, wire.StringMost), Title: clipRunes(label, wire.StringMost)})
			}
			modelPlaceholder := "留空用默认模型，或输入模型 ID"
			if launchers.Default.Model != "" {
				modelPlaceholder = "留空默认：" + clipRunes(launchers.Default.Model, 40)
			}
			startItems = append(startItems,
				wire.Component{Type: wire.ComponentField, Name: "launcher", Label: "启动器", Kind: wire.FieldKindChoice, Choices: choices},
				wire.Component{Type: wire.ComponentField, Name: "model", Label: "模型（可选）", Kind: wire.FieldKindText, Placeholder: modelPlaceholder},
				wire.Component{Type: wire.ComponentField, Name: "effort", Label: "思考档位", Kind: wire.FieldKindChoice, Choices: []wire.Choice{
					{Value: "", Title: "默认"},
					{Value: "low", Title: "低"},
					{Value: "medium", Title: "中"},
					{Value: "high", Title: "高"},
				}},
			)
		}
		startAct := startAction(e, slug)
		ids.claim(startAct.ID)
		startItems = append(startItems, wire.Component{
			Type:   wire.ComponentButton,
			Title:  clipRunes(fmt.Sprintf("在「%s」开始新对话", label), wire.StringMost),
			Action: startAct,
		})
		sections = append(sections, wire.Section{
			Title: clipRunes(fmt.Sprintf("在「%s」新对话", label), wire.StringMost),
			Items: startItems,
		})
		used += len(startItems)
	}

	// Reserve room for the folded SPACE.md summary row and archive/restore action below the conversations.
	const aboutItems = 2
	ids.claim("edit")
	ids.claim("archive")
	ids.claim("unarchive")
	rows := []wire.Component{}
	for _, chat := range info.chats {
		if used+aboutItems+len(rows) >= wire.ItemsMost {
			break
		}
		rows = append(rows, chatRow(e, t, info.machine, chat, ids))
	}
	if len(rows) == 0 {
		if info.chatErr != nil {
			rows = append(rows, wire.Component{Type: wire.ComponentEmpty, Title: "对话暂时读不到", Detail: "请稍后下拉刷新重试。"})
		} else {
			rows = append(rows, wire.Component{Type: wire.ComponentEmpty, Title: "还没有对话"})
		}
	}
	sections = append(sections, wire.Section{Title: "最近对话", Footer: summaryLine(e, info), Items: rows})

	about := []wire.Component{
		{
			Type:     wire.ComponentRow,
			Title:    "SPACE.md",
			Subtitle: clipRunes(spaceSummaryLine(info), wire.StringMost),
			Value:    "查看 / 编辑",
			Icon:     "doc",
			Action:   action("edit", map[string]string{"slug": slug}),
		},
	}
	if t.Archived {
		about = append(about, button("unarchive", "恢复空间", map[string]string{"slug": slug}))
	} else {
		about = append(about, button("archive", "归档空间", map[string]string{"slug": slug}))
	}
	return append(sections, wire.Section{Title: "空间说明", Items: about})
}

// spaceSummaryLine folds SPACE.md (or the space description) into a single plain-text line for the compact summary row.
func spaceSummaryLine(info *spaceInfo) string {
	if info.mdErr != nil {
		if errors.Is(info.mdErr, context.DeadlineExceeded) {
			return "SPACE.md 读取较慢，暂未显示（可点右侧查看 / 编辑）"
		}
		return "SPACE.md 暂时读不到（助手所在的电脑可能离线）"
	}
	title := spaceTitle(info.track)
	if line := firstLine(spaceExcerpt(info.md, title)); line != "" {
		return line
	}
	if desc := strings.TrimSpace(info.track.Description); desc != "" {
		return desc
	}
	return "SPACE.md 还没有内容"
}

// summaryLine is "N 个对话 · 最近 <when>" for a space.
func summaryLine(e env, info *spaceInfo) string {
	if info.chatErr != nil {
		return "对话暂时读不到"
	}
	line := fmt.Sprintf("%d 个对话", info.total)
	if len(info.chats) > 0 {
		if when := relativeTime(info.chats[0].Updated(), e.now, e.loc); when != "" {
			line += " · 最近 " + when
		}
	}
	return line
}

// allSections draws every space: the spaces, each opening its own page, and their conversations merged.
// "+ 新建空间" lives in the top switcher bar so it stays one tap away without taking card height here.
func allSections(e env, spaces []Track, infos map[string]*spaceInfo, missing bool, ids *actionIDs) []wire.Section {
	if ids == nil {
		ids = &actionIDs{}
	}
	var items []wire.Component
	if missing {
		items = append(items, secondary("这个空间已不存在，下面是全部空间。"))
	}
	if !e.atLeast(3) {
		ids.claim("new")
		items = append(items, button("new", "新建空间", nil))
	}
	type labeled struct {
		track   Track
		machine string
		chat    Conversation
	}
	var merged []labeled
	rowsMost := wire.ItemsMost - mergedMost - len(items)
	for _, t := range spaces {
		info := infos[t.Slug]
		if len(items) < rowsMost {
			row := wire.Component{
				Type:   wire.ComponentRow,
				Title:  spaceTitle(t),
				Icon:   "chat",
				Action: pickAction(e, t.Slug, ids),
			}
			subtitle := strings.TrimSpace(t.Description)
			if info != nil && info.mdErr == nil {
				subtitle = cmp.Or(firstLine(spaceExcerpt(info.md, spaceTitle(t))), subtitle)
			}
			row.Subtitle = clipRunes(subtitle, wire.StringMost)
			if info != nil && info.fetched && info.chatErr == nil {
				row.Value = fmt.Sprintf("%d 个对话", info.total)
			}
			items = append(items, row)
		}
		if info != nil {
			for _, chat := range info.chats {
				merged = append(merged, labeled{t, info.machine, chat})
			}
		}
	}
	slices.SortStableFunc(merged, func(a, b labeled) int { return b.chat.Updated().Compare(a.chat.Updated()) })
	rows := []wire.Component{}
	for _, m := range merged {
		if len(rows) >= mergedMost {
			break
		}
		rows = append(rows, chatRow(e, m.track, m.machine, m.chat, ids))
	}
	if len(rows) == 0 {
		rows = append(rows, wire.Component{Type: wire.ComponentEmpty, Title: "还没有对话"})
	}
	return []wire.Section{{Title: "空间", Items: items}, {Title: "最近对话 · 全部空间", Items: rows}}
}

// chatRow is a conversation of space t, labeled with the space and opening the native chat.
func chatRow(e env, t Track, machine string, chat Conversation, ids *actionIDs) wire.Component {
	if ids == nil {
		ids = &actionIDs{}
	}
	return wire.Component{
		Type:     wire.ComponentRow,
		Title:    clipRunes(cmp.Or(strings.TrimSpace(chat.Title), strings.TrimSpace(chat.SessionID), "未命名对话"), wire.StringMost),
		Subtitle: clipRunes(strings.TrimSpace(chat.LastText), wire.StringMost),
		Value:    relativeTime(chat.Updated(), e.now, e.loc),
		Icon:     "chat",
		Badge:    &wire.Badge{Text: clipRunes(spaceTitle(t), tabTitleMost)},
		Action:   action(ids.forKey("chat", chat.SessionID), map[string]string{"slug": t.Slug, "sid": chat.SessionID, "mid": cmp.Or(chat.MachineID, machine)}),
	}
}

var (
	managedBlock = regexp.MustCompile(`(?s)<!--\s*persona:managed:[^>]*?:begin\s*-->.*?<!--\s*persona:managed:[^>]*?:end\s*-->`)
	htmlComment  = regexp.MustCompile(`(?s)<!--.*?-->`)
)

// spaceExcerpt is the start of a SPACE.md for the page: without Persona's managed blocks and other HTML comments,
// without a leading "# title" that only repeats the space's title, at most excerptLines lines that are not blank and
// excerptRunes characters.
func spaceExcerpt(md, title string) string {
	md = managedBlock.ReplaceAllString(md, "")
	md = htmlComment.ReplaceAllString(md, "")
	if i := strings.Index(md, "<!--"); i >= 0 { // a comment never closed hides the rest
		md = md[:i]
	}
	var out []string
	kept, blank, first := 0, false, true
	for _, line := range strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n") {
		line = strings.TrimRight(line, " \t")
		if strings.TrimSpace(line) == "" {
			blank = len(out) > 0
			continue
		}
		if first {
			first = false
			if h, ok := strings.CutPrefix(strings.TrimSpace(line), "# "); ok && strings.TrimSpace(h) == strings.TrimSpace(title) {
				continue
			}
		}
		if kept == excerptLines {
			break
		}
		if blank {
			out = append(out, "")
			blank = false
		}
		out = append(out, line)
		kept++
	}
	return strings.TrimSpace(clipRunes(strings.Join(out, "\n"), excerptRunes))
}

// firstLine is an excerpt's first line as plain words, for a row's subtitle.
func firstLine(excerpt string) string {
	line, _, _ := strings.Cut(excerpt, "\n")
	return strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#>*-+ "))
}

// relativeTime writes t against now: 刚刚, N 分钟前, N 小时前, 昨天, N 天前, else the date (MM-DD); "" for no time.
func relativeTime(t, now time.Time, loc *time.Location) string {
	if t.IsZero() {
		return ""
	}
	if loc == nil {
		loc = time.Local
	}
	d := now.Sub(t)
	days := dayNumber(now.In(loc)) - dayNumber(t.In(loc))
	switch {
	case d < time.Minute:
		return "刚刚"
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟前", int(d/time.Minute))
	case days == 0 || d < 6*time.Hour:
		return fmt.Sprintf("%d 小时前", int(d/time.Hour))
	case days == 1:
		return "昨天"
	case days < 7:
		return fmt.Sprintf("%d 天前", days)
	}
	return t.In(loc).Format("01-02")
}

// dayNumber counts calendar days, so two times on the same date in a zone share it.
func dayNumber(t time.Time) int {
	y, m, d := t.Date()
	return int(time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400)
}
