package main

// The six facets and the people cards (design 1, 5.0, 5.7): every entry with its text, status, counts, kinds of
// source, evidence, counter-examples, whether it is inferred and which exits it is in; pin, edit, delete (restorable).
// What the user said about themself (the first-run answers, "about me") is shown apart from what was learned from
// behaviour, and when the two disagree both are shown and the user picks one.

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const rowsPerSection = 40

func facetChoice(t tr, f entry.Facet) string {
	switch f {
	case entry.Interaction:
		return t.s("① 和 AI 交互", "① With the AI")
	case entry.Tools:
		return t.s("② AI 和工具", "② Tools")
	case entry.Judgement:
		return t.s("③ 默认判断", "③ Judgements")
	case entry.Workflow:
		return t.s("④ 处理方式", "④ Ways of work")
	case entry.World:
		return t.s("⑤ 人和事", "⑤ World")
	case entry.Persona:
		return t.s("⑥ 关于你", "⑥ About you")
	}
	return t.facetLabel(f)
}

// entrySub is an entry's one-line facts in a list.
func entrySub(t tr, e *entry.Entry, exits []string) string {
	parts := []string{t.grainLabel(e.Grain)}
	if e.Type != "" {
		parts = append(parts, e.Type)
	}
	parts = append(parts, t.f("%d 次", "%d×", e.Count))
	if len(e.Kinds) > 0 {
		parts = append(parts, t.f("%d 种来源", "%d kinds of source", len(e.Kinds)))
	}
	if len(e.Counters) > 0 {
		parts = append(parts, t.f("反例 %d", "%d against", len(e.Counters)))
	}
	if e.Inferred {
		parts = append(parts, t.s("推断", "inferred"))
	}
	if e.ReportedOnly {
		parts = append(parts, t.s("只来自转述", "reported only"))
	}
	if e.SingleSource {
		parts = append(parts, t.s("单一来源", "single source"))
	}
	if cs := e.Cats(); len(cs) > 0 {
		parts = append(parts, t.s("分类：", "categories: ")+t.categoryLabels(cs))
	}
	if len(exits) > 0 {
		parts = append(parts, t.s("在出口 ", "in exit ")+strings.Join(exits, ","))
	}
	if e.User != nil {
		parts = append(parts, t.s("你改过", "edited by you"))
	}
	if e.Last != "" {
		parts = append(parts, t.s("最近 ", "last ")+e.Last)
	}
	return strings.Join(parts, " · ")
}

func entryBadge(t tr, e *entry.Entry) *wire.Badge {
	if e.Deleted {
		return &wire.Badge{Text: t.s("已删", "deleted")}
	}
	if m := lastMark(e.Verdicts); m == "wrong" || m == "unsupported" {
		return &wire.Badge{Text: t.s("判了不对", "marked wrong"), Tone: wire.ToneDanger}
	}
	if e.Pinned {
		return &wire.Badge{Text: t.s("钉住", "pinned"), Tone: wire.TonePositive}
	}
	tone := wire.ToneNeutral
	switch e.Status {
	case entry.Stable:
		tone = wire.TonePositive
	case entry.Shifting:
		tone = wire.ToneCaution
	}
	return &wire.Badge{Text: t.statusLabel(e.Status), Tone: tone}
}

func entryRow(t tr, e *entry.Entry, exits []string, back page) wire.Component {
	p := back
	p.Open = "e:" + e.ID
	title := short(e.Shown(), 90)
	if title == "" {
		title = e.ID
	}
	return row(title, short(entrySub(t, e, exits), 1900), entryBadge(t, e), ext.Open("open:"+e.ID, "", p, short(title, 20)))
}

// selfReported: what the user wrote about themself, kept apart from what was learned from behaviour.
func selfReported(e *entry.Entry) bool {
	return e.Origin == entry.FromOnboarding || e.Origin == entry.SelfReport
}

// conflicts pairs each self-reported entry with the behaviour entries that went against it (its counters, or an
// entry that invalidated it). Both stay; the user picks one.
func conflicts(st *store.State, f entry.Facet) [][2]*entry.Entry {
	var out [][2]*entry.Entry
	for _, id := range sortedKeys(st.Entries) {
		e := st.Entries[id]
		if e.Facet != f || !selfReported(e) || e.Deleted {
			continue
		}
		var others []string
		others = append(others, e.Counters...)
		for _, x := range st.Entries {
			if x.Facet == f && !selfReported(x) && slices.Contains(x.Counters, e.ID) {
				others = append(others, x.ID)
			}
		}
		for _, o := range others {
			if x := st.Entries[o]; x != nil && x.Live() && !selfReported(x) {
				out = append(out, [2]*entry.Entry{e, x})
			}
		}
	}
	return out
}

func (a *app) facetPage(t tr, st *store.State, s page) ([]wire.Section, *wire.Filter) {
	f := entry.Facet(s.Facet)
	if !slices.Contains(facetsShown, f) {
		f = entry.Interaction
	}
	var choices []wire.Choice
	for _, x := range facetsShown {
		choices = append(choices, wire.Choice{Value: string(x), Title: facetChoice(t, x)})
	}
	filter := &wire.Filter{Name: "facet", Title: t.s("方面", "Facet"), Choices: choices, Value: string(f), Action: wire.Action{ID: "facet"}}
	exits := exitIndex(a.exitsDir())
	back := page{Tab: tabFacets, Facet: string(f)}
	var out []wire.Section
	head := []wire.Component{text(t.facetLabel(f))}
	if m := missingFor(t, st, f); m != "" {
		head = append(head, secondary(m))
	}
	if f == entry.Judgement || f == entry.Workflow {
		label := t.s("岔口类型", "Fork types")
		if f == entry.Workflow {
			label = t.s("事情类型", "Kinds of task")
		}
		p := back
		p.Open = "types:" + string(f)
		head = append(head, row(t.s("改名、合并", "Rename, merge ")+label, t.f("%d 种", "%d types", len(typesOf(st, f))), nil, ext.Open("open:types", "", p, label)))
	}
	const maxFacetItems = 240
	budget := maxFacetItems
	from := 0
	if f == entry.Judgement || f == entry.Workflow {
		fmt.Sscan(s.Sub, &from)
		if from < 0 {
			from = 0
		}
	}
	out = append(out, wire.Section{Items: head})
	budget -= len(head)

	// Self-report and behaviour disagree: show both, the user picks one.
	if from == 0 {
		if cs := conflicts(st, f); len(cs) > 0 {
			var items []wire.Component
			for i, c := range cs {
				if i >= 10 {
					break
				}
				items = append(items, toned(t.s("你自己说的：", "You said: ")+short(c[0].Shown(), 80), wire.ToneNeutral),
					toned(t.s("从你的做法里看到的：", "Seen in what you do: ")+short(c[1].Shown(), 80), wire.ToneCaution),
					button(t.s("以我说的为准", "Keep what I said"), "pick:"+c[0].ID+":"+c[1].ID, ""),
					button(t.s("以做法为准", "Keep what I do"), "pick:"+c[1].ID+":"+c[0].ID, ""))
			}
			out = append(out, wire.Section{Title: t.s("你说的和做的不一致：选一条", "What you said and what you do differ: pick one"),
				Footer: t.s("两条都留着；选中的钉住，另一条记成不对、撤出出口（可以再改）。不会自动覆盖。", "Both are kept; the one picked is pinned, the other is marked wrong and withdrawn from the exits (you can change it again). Nothing is overwritten by itself."), Items: items})
			budget -= len(items)
		}
	}

	var self, hand, abs []*entry.Entry
	byType := map[string][]*entry.Entry{}
	byGrain := map[entry.Grain][]*entry.Entry{}
	var deleted []*entry.Entry
	for _, e := range st.Entries {
		if e.Facet != f {
			continue
		}
		if e.Deleted {
			deleted = append(deleted, e)
			continue
		}
		if e.MergedInto != "" || e.Status == entry.Retired {
			continue
		}
		switch {
		case selfReported(e):
			self = append(self, e)
		case entry.IsAssistantNote(e.Origin):
			hand = append(hand, e)
		case e.Grain == entry.Abstract:
			abs = append(abs, e)
		case f == entry.Judgement || f == entry.Workflow:
			byType[e.Type] = append(byType[e.Type], e)
		default:
			byGrain[e.Grain] = append(byGrain[e.Grain], e)
		}
	}
	section := func(title, foot string, es []*entry.Entry) bool {
		if len(es) == 0 || budget <= 0 {
			return false
		}
		sortEntries(es)
		limit := min(rowsPerSection, budget)
		if len(es) > limit && limit > 1 {
			limit-- // reserve one slot for the "N more" caption
		}
		var items []wire.Component
		for i, e := range es {
			if i >= limit {
				items = append(items, secondary(t.f("还有 %d 条（按计数 × 来源种数排在后面）", "%d more (lower by count × kinds of source)", len(es)-i)))
				break
			}
			items = append(items, entryRow(t, e, exits[e.ID], back))
		}
		out = append(out, wire.Section{Title: fmt.Sprintf("%s（%d）", title, len(es)), Footer: foot, Items: items})
		budget -= len(items)
		return true
	}
	if from == 0 {
		section(t.s("你自己说的", "What you said yourself"), t.s("首次引导的回答和「关于我」：你说了算，直接生效，和从做法里攒出来的分开放。", "Your first-run answers and \"About me\": your word goes, in effect at once, kept apart from what is learned from what you do."), self)
		section(t.s("助手的手写记忆", "The assistant's hand-written memory"), t.s("当成你认可过的；插件从不改它的正文。", "Taken as approved by you; the curator never rewrites it."), hand)
		section(t.s("抽象", "Abstract"), t.s("过了抽象门槛：和一般人做法不同、管得住至少两类情境。", "Passed the abstract gate: differs from what most people do and governs at least two kinds of situation."), abs)
	}
	if f == entry.Judgement || f == entry.Workflow {
		kind := t.s("岔口类型：", "Fork type: ")
		if f == entry.Workflow {
			kind = t.s("事情类型：", "Kind of task: ")
		}
		var types []string
		for k := range byType {
			types = append(types, k)
		}
		sort.Slice(types, func(i, j int) bool {
			if len(byType[types[i]]) != len(byType[types[j]]) {
				return len(byType[types[i]]) > len(byType[types[j]])
			}
			return types[i] < types[j]
		})
		if from > len(types) {
			from = len(types)
		}
		next := from
		for i := from; i < len(types); i++ {
			if budget < 2 {
				break
			}
			k := types[i]
			name := k
			if name == "" {
				name = t.s("（未分类）", "(no type)")
			}
			es := byType[k]
			sort.SliceStable(es, func(i, j int) bool { return grainRank(es[i].Grain) < grainRank(es[j].Grain) })
			section(kind+name, "", es)
			next = i + 1
		}
		if next < len(types) {
			remEntries := 0
			for _, k := range types[next:] {
				remEntries += len(byType[k])
			}
			p := back
			p.Sub = fmt.Sprint(next)
			out = append(out, wire.Section{Items: []wire.Component{
				row(t.f("后面还有 %d 个类型（共 %d 条）", "%d more types (%d entries)", len(types)-next, remEntries),
					t.f("当前显示第 %d–%d 类，共 %d 类", "Showing types %d–%d of %d", from+1, next, len(types)),
					nil, ext.Open("open:facet:more", "", p, t.facetLabel(f))),
			}})
		} else if from > 0 && len(types) > 0 {
			out = append(out, wire.Section{Items: []wire.Component{
				secondary(t.f("第 %d–%d 类，共 %d 类（已到末尾）", "Types %d–%d of %d (end)", from+1, next, len(types))),
			}})
		}
	} else {
		for _, g := range []entry.Grain{entry.Class, entry.Action} {
			foot := ""
			if g == entry.Action && f == entry.Persona {
				foot = t.s("单次表现只作上两层的证据，不单独送到助手那里。", "Single moments are evidence for the two layers above and are not sent to the assistant on their own.")
			}
			section(t.grainLabel(g), foot, byGrain[g])
		}
	}
	if len(self)+len(hand)+len(abs)+len(byType)+len(byGrain[entry.Class])+len(byGrain[entry.Action]) == 0 {
		out = append(out, wire.Section{Items: []wire.Component{empty(t.s("这一面还没攒出来", "Nothing collected for this facet yet"))}})
	}
	if from == 0 && len(deleted) > 0 {
		section(t.s("删掉的（可以恢复）", "Deleted (can be restored)"), t.s("删掉的留着记号，同样的内容再抽出来会直接丢掉；恢复后记号也撤掉。", "A deleted entry leaves a mark so the same content is dropped when found again; restoring removes the mark."), deleted)
	}
	return out, filter
}

func grainRank(g entry.Grain) int {
	return map[entry.Grain]int{entry.Abstract: 0, entry.Class: 1, entry.Action: 2}[g]
}

// sortEntries orders as the exits and EntriesOf do: count × kinds of source, then the latest, then id.
func sortEntries(es []*entry.Entry) {
	sort.SliceStable(es, func(i, j int) bool {
		wi, wj := es[i].Count*max(1, len(es[i].Kinds)), es[j].Count*max(1, len(es[j].Kinds))
		if wi != wj {
			return wi > wj
		}
		if es[i].Last != es[j].Last {
			return es[i].Last > es[j].Last
		}
		return es[i].ID < es[j].ID
	})
}

// typesOf lists a facet's types with how many live entries each has: the type table's, and any an entry uses.
func typesOf(st *store.State, f entry.Facet) map[string]int {
	out := map[string]int{}
	for _, d := range st.Types[f] {
		if d.Renamed == "" {
			out[d.Name] += 0
		}
	}
	for _, e := range st.Entries {
		if e.Facet == f && e.Live() && e.Type != "" {
			out[e.Type]++
		}
	}
	return out
}

// typesPage: rename a fork type (③) or kind of task (④), or merge several into one (5.2): the open type table is the
// user's to tidy.
func (a *app) typesPage(t tr, st *store.State, f entry.Facet) *wire.View {
	ts := typesOf(st, f)
	names := sortedKeys(ts)
	// Most used first; a choice field takes at most 50 (the hub's check), the rest are listed only.
	sort.SliceStable(names, func(i, j int) bool { return ts[names[i]] > ts[names[j]] })
	var rows []wire.Component
	var choices []wire.Choice
	for i, n := range names {
		if i < 120 {
			rows = append(rows, row(n, t.f("%d 条", "%d entries", ts[n]), nil, nil))
		}
		if i < 50 {
			choices = append(choices, wire.Choice{Value: n, Title: n})
		}
	}
	if len(names) > 120 {
		rows = append(rows, secondary(t.f("还有 %d 种", "%d more", len(names)-120)))
	}
	title := t.s("岔口类型", "Fork types")
	if f == entry.Workflow {
		title = t.s("事情类型", "Kinds of task")
	}
	if len(names) == 0 {
		return &wire.View{Title: title, Sections: []wire.Section{{Items: []wire.Component{empty(t.s("还没有类型", "No types yet"))}}}}
	}
	edit := []wire.Component{
		{Type: wire.ComponentField, Name: "type_from", Label: t.s("改哪一个", "Which one"), Kind: wire.FieldKindChoice, Choices: choices, Value: names[0]},
		{Type: wire.ComponentField, Name: "type_to", Label: t.s("改成", "New name"), Kind: wire.FieldKindText},
		{Type: wire.ComponentButton, Title: t.s("改名", "Rename"), Action: &wire.Action{ID: "type:rename:" + string(f), Submit: true}},
	}
	merge := []wire.Component{
		{Type: wire.ComponentField, Name: "type_merge", Label: t.s("把这些", "These"), Kind: wire.FieldKindMultichoice, Choices: choices},
		{Type: wire.ComponentField, Name: "type_into", Label: t.s("合进", "into"), Kind: wire.FieldKindChoice, Choices: choices, Value: names[0]},
		{Type: wire.ComponentButton, Title: t.s("合并", "Merge"), Action: &wire.Action{ID: "type:merge:" + string(f), Submit: true}},
	}
	return &wire.View{Title: title, Sections: []wire.Section{{Items: rows}, {Title: t.s("改名", "Rename"), Items: edit},
		{Title: t.s("合并", "Merge"), Footer: t.s("类型从你自己的数据里长出来；改名、合并后条目跟着走，以后同类的也归到新名下。", "Types grow from your own data; renamed or merged, their entries follow and later ones go under the new name."), Items: merge}}}
}

// entryPage is one entry: its text (editable), facts, structure, evidence, counter-examples, members, marks and exits.
func (a *app) entryPage(t tr, st *store.State, id string) *wire.View {
	e := st.HydrateEntryView(st.Entries[id])
	if e == nil {
		return &wire.View{Title: t.s("不见了", "Gone"), Sections: []wire.Section{{Items: []wire.Component{empty(t.s("这一条不见了", "This entry is gone"))}}}}
	}
	exits := exitIndex(a.exitsDir())[e.ID]
	info := []wire.Component{
		{Type: wire.ComponentField, Name: "text", Label: t.facetLabel(e.Facet), Kind: wire.FieldKindMultiline, Value: short(e.Shown(), 1950)},
	}
	if e.User != nil {
		note := t.s("这是你改过的版本，整理不会覆盖它。", "This is your own wording; curation never overwrites it.")
		if e.Updated > e.User.At {
			note += t.s("你改过以后又有了新依据：原来的整理结果是「", " New evidence came after your edit: the curated text is \"") + short(e.Text, 80) + t.s("」。", "\".")
		}
		info = append(info, secondary(note))
	}
	facts := []string{t.grainLabel(e.Grain), t.statusLabel(e.Status)}
	if e.Type != "" {
		facts = append(facts, e.Type)
	}
	facts = append(facts, t.f("%d 次", "seen %d times", e.Count))
	if e.Chances > 0 {
		facts = append(facts, t.f("同类情境出现 %d 次", "the situation came up %d times", e.Chances))
	}
	if len(e.ActiveDays) > 0 {
		facts = append(facts, t.f("%d 个活跃天", "%d active days", len(e.ActiveDays)))
	}
	var kinds []string
	for _, k := range e.Kinds {
		kinds = append(kinds, t.sourceLabel(k, ""))
	}
	if len(kinds) > 0 {
		facts = append(facts, t.s("来源：", "sources: ")+strings.Join(kinds, "、"))
	}
	if e.First != "" {
		facts = append(facts, e.First+" → "+e.Last)
	}
	switch e.Origin {
	case entry.FromOnboarding:
		facts = append(facts, t.s("你在首次引导里说的", "from your first-run answers"))
	case entry.SelfReport:
		facts = append(facts, t.s("你在「关于我」里写的", "from your \"About me\""))
	case entry.Handwritten, entry.OriginAssistantNote:
		facts = append(facts, t.s("助手笔记线索", "assistant note clue"))
	}
	info = append(info, secondary(strings.Join(facts, " · ")))
	var flags []string
	if e.Inferred {
		flags = append(flags, t.s("推断：不是你明说的", "inferred: not said outright"))
	}
	if e.ReportedOnly {
		flags = append(flags, t.s("只来自别人的转述", "rests only on what others said"))
	}
	if e.SingleSource {
		flags = append(flags, t.s("目前只有一个来源", "one source so far"))
	}
	if cs := e.Cats(); len(cs) > 0 {
		flags = append(flags, t.f("分类「%s」：按场景用，查询点名这一类才给；你在开关页 K22 放行之前不进常驻出口", "categories (%s): used by scene, given to a look-up that names them; out of the resident exits until you let them in (K22)", t.categoryLabels(cs)))
	}
	if e.OriginSpace != "" {
		flags = append(flags, t.f("来自空间「%s」", "from the space %s", e.OriginSpace))
	}
	if e.Domain == entry.Life {
		flags = append(flags, t.s("生活类", "personal life"))
	}
	if len(flags) > 0 {
		info = append(info, toned(strings.Join(flags, " · "), wire.ToneCaution))
	}
	if len(exits) > 0 {
		var xs []string
		for _, x := range exits {
			xs = append(xs, t.exitLabel(x))
		}
		info = append(info, secondary(t.s("在出口：", "In exits: ")+strings.Join(xs, "、")))
	} else {
		info = append(info, secondary(t.s("不在任何出口里（只在这个页面上）", "In no exit (only on this page)")))
	}
	if e.Export != nil && e.Export.Text != "" {
		info = append(info, secondary(short(t.s("写给助手的说法：", "As written for the assistant: ")+e.Export.Text, 1950)))
	}
	if e.Impact.Action != "" {
		info = append(info, secondary(short(t.f("会让助手在「%s」时：%s", "Changes what the assistant does at %s: %s", e.Impact.Moment, e.Impact.Action), 1950)))
	}
	var detail []string
	add := func(zh, en, v string) {
		if v != "" {
			detail = append(detail, t.s(zh, en)+v)
		}
	}
	add("情境：", "Situation: ", e.Situation)
	add("选了：", "Chose: ", e.Choice)
	add("没选：", "Not chosen: ", e.Rejected)
	add("理由：", "Why: ", e.Why)
	add("例外：", "Except: ", e.Exception)
	add("对象：", "Object: ", e.Object)
	add("坑：", "Pitfall: ", e.Pitfall)
	add("绕法：", "Way round: ", e.Fix)
	add("一般人会：", "Most people would: ", e.Default)
	if len(e.Situations) > 0 {
		add("管的情境：", "Situations: ", strings.Join(e.Situations, "、"))
	}
	if cm := e.Commitment; cm != nil {
		add("承诺：", "Promise: ", fmt.Sprintf("%s → %s：%s", personName(st, cm.From, t), personName(st, cm.To, t), cm.What))
		add("到期：", "Due: ", cm.Due)
		add("完成：", "Done: ", cm.Done)
		if slices.Contains(e.Flags, curate.PossiblyOverdue) {
			detail = append(detail, t.s("可能逾期（插件不自动关）", "possibly overdue (never closed by the curator)"))
		}
	}
	if e.Person != "" {
		add("关于：", "About: ", personName(st, e.Person, t))
	}
	for _, sc := range e.Scopes {
		add("范围：", "Scope: ", sc.Kind+" "+sc.Name)
	}
	v := &wire.View{Title: t.facetLabel(e.Facet), Sections: []wire.Section{{Items: info}}}
	if len(detail) > 0 {
		var items []wire.Component
		for _, d := range detail {
			items = append(items, secondary(short(d, 1950)))
		}
		v.Sections = append(v.Sections, wire.Section{Items: items})
	}
	acts := []wire.Component{{Type: wire.ComponentButton, Title: t.s("按上面改过的保存", "Save the edited text"), Action: &wire.Action{ID: "act:edit:" + e.ID, Submit: true}}}
	if e.Pinned {
		acts = append(acts, button(t.s("取消钉住", "Unpin"), "act:unpin:"+e.ID, ""))
	} else {
		acts = append(acts, button(t.s("钉住", "Pin"), "act:pin:"+e.ID, ""))
	}
	if e.Deleted {
		acts = append(acts, button(t.s("恢复", "Restore"), "act:restore:"+e.ID, ""))
	} else {
		acts = append(acts, button(t.s("删掉", "Delete"), "act:delete:"+e.ID, t.s("删掉后同样的内容不再生成；可以恢复。确定？", "Deleted, the same content is not made again; it can be restored. Sure?")))
	}
	var cats []wire.Component
	for _, n := range entry.CategoryNames {
		if slices.Contains(e.Cats(), n) {
			cats = append(cats, button(t.s("去掉分类：", "Remove category: ")+t.sensitiveLabel(n), "act:"+curate.ActCatRemove+":"+e.ID+":"+n, ""))
		} else {
			cats = append(cats, button(t.s("加上分类：", "Add category: ")+t.sensitiveLabel(n), "act:"+curate.ActCatAdd+":"+e.ID+":"+n, ""))
		}
	}
	v.Sections = append(v.Sections, wire.Section{Items: acts},
		wire.Section{Title: t.s("分类", "Categories"), Footer: t.s("带分类的条目按场景用；只有你能去掉分类。", "Entries in a category are used by scene; only you can take a category off."), Items: cats},
		wire.Section{Title: t.s("对不对", "Is it right?"), Footer: t.s("点「不对」立刻撤出出口，记成反例。", "\"Wrong\" withdraws it from every exit at once and keeps it as a counter-example."),
			Items: []wire.Component{verdictSeg(t, "m:"+e.ID, lastMark(e.Verdicts), false)}})
	v.Sections = append(v.Sections, wire.Section{Title: t.s("出处", "Evidence"), Items: evidenceRows(t, st, entryEvidence(st, e))})
	if len(e.Counters) > 0 {
		var items []wire.Component
		for i, id := range e.Counters {
			if i >= 30 {
				items = append(items, secondary(t.f("还有 %d 条", "%d more", len(e.Counters)-i)))
				break
			}
			if x := st.Entries[id]; x != nil {
				items = append(items, entryRow(t, x, nil, page{Tab: tabFacets, Facet: string(x.Facet)}))
			}
		}
		if len(items) > 0 {
			v.Sections = append(v.Sections, wire.Section{Title: t.s("反例", "Counter-examples"), Items: items})
		}
	}
	if len(e.Members) > 0 {
		var items []wire.Component
		for i, id := range e.Members {
			if i >= 30 {
				items = append(items, secondary(t.f("还有 %d 条", "%d more", len(e.Members)-i)))
				break
			}
			if x := st.Entries[id]; x != nil {
				items = append(items, entryRow(t, x, nil, page{Tab: tabFacets, Facet: string(x.Facet)}))
			}
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.s("依据的下一层条目", "Resting on"), Items: items})
	}
	return v
}

func evidenceRows(t tr, st *store.State, ev []entry.Evidence) []wire.Component {
	var out []wire.Component
	for i, x := range ev {
		if i >= 12 {
			out = append(out, secondary(t.f("还有 %d 处", "%d more", len(ev)-i)))
			break
		}
		who := x.Speaker
		if x.Who == entry.WhoSelf {
			who = t.s("你", "you")
		} else if who == "" {
			who = t.s("认不出说话人", "speaker unknown")
		}
		sub := strings.Join(nonEmpty(t.sourceLabel(x.Source, ""), x.Day, who), " · ")
		if x.Reported {
			sub += t.s(" · 转述（别人说起的）", " · reported (someone else speaking of them)")
		}
		out = append(out, row("「"+short(st.QuoteOf(x), 120)+"」", sub, nil, nil))
	}
	if len(out) == 0 {
		out = append(out, secondary(t.s("没有原话", "No quote")))
	}
	return out
}

func nonEmpty(xs ...string) []string {
	var out []string
	for _, x := range xs {
		if strings.TrimSpace(x) != "" && x != " " {
			out = append(out, x)
		}
	}
	return out
}

// personName is a person's display name: the list's, else the card's, else the id.
func personName(st *store.State, who string, t tr) string {
	if who == entry.WhoSelf {
		return t.s("你", "you")
	}
	if c := st.Contacts[who]; c != nil && c.Name != "" {
		return c.Name
	}
	return strings.TrimPrefix(who, "person:")
}

// ---- people (5.7) ---------------------------------------------------------------------------------------------------

// mergeOf is the merge a person is in, if any.
func mergeOf(st *store.State, who string) *entry.PersonMerge {
	for i := range st.PersonMerges {
		if slices.Contains(st.PersonMerges[i].Persons, who) {
			return &st.PersonMerges[i]
		}
	}
	return nil
}

// cardLines are the people entries of the persons of one card (a merge counts as one).
func cardLines(st *store.State, persons []string) []*entry.Entry {
	var out []*entry.Entry
	for _, e := range st.Entries {
		if e.Facet == entry.People && slices.Contains(persons, e.Person) && e.MergedInto == "" && e.Status != entry.Retired {
			out = append(out, e)
		}
	}
	sortEntries(out)
	return out
}

// fewEvidence: a card or line resting on fewer than this many quotes says so.
const fewEvidence = 3

// peopleCardInput builds a read-only people.Input from the current snapshot state.
// Extension UI intentionally leaves ClaimsSource nil so the user always views all of their own data.
func (a *app) peopleCardInput(st *store.State, today string) people.Input {
	graphMerges := graph.PersonMergesFromGraph(st)
	if len(graphMerges) == 0 && st != nil && st.Graph == nil {
		if gh := st.GraphHotIndex(); gh != nil {
			graphMerges = gh.PersonMerges
		}
	}
	in := people.Input{
		Entries:         st.Entries,
		Contacts:        st.Contacts,
		Merges:          st.PersonMerges,
		GraphMerges:     graphMerges,
		Switches:        st.Switches,
		Rhythm:          st.Rhythm,
		QuoteOf:         st.QuoteOf,
		EvidenceOf:      st.EntryEvidence,
		MemberSummaryOf: st.MemberSummaryOf,
		QuoteHint:       st.QuoteHintLookup(),
		Today:           today,
		Names: func(p string) string {
			if ct := st.Contacts[p]; ct != nil && ct.Name != "" {
				return ct.Name
			}
			return strings.TrimPrefix(p, "person:")
		},
		Due:           map[string]bool{},
		Overdue:       map[string]bool{},
		ColdForPerson: st.ColdEntriesForPerson,
		ColdEntryByID: st.ColdEntryByID,
	}
	for _, e := range st.Entries {
		if e == nil || !e.Live() || e.Commitment == nil || e.Commitment.Done != "" {
			continue
		}
		if slices.Contains(e.Flags, curate.PossiblyOverdue) {
			in.Overdue[e.ID] = true
		} else if e.Commitment.Due != "" && today != "" && e.Commitment.Due < today {
			in.Overdue[e.ID] = true
		}
	}
	return in
}

func contactMatchesQuery(st *store.State, ct *entry.Contact, persons []string, q string) bool {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return true
	}
	check := func(s string) bool {
		return s != "" && strings.Contains(strings.ToLower(s), q)
	}
	if ct != nil {
		if check(ct.Person) || check(ct.Name) {
			return true
		}
		for _, al := range ct.Aliases {
			if check(al) {
				return true
			}
		}
	}
	for _, p := range persons {
		if check(p) {
			return true
		}
		if c2 := st.Contacts[p]; c2 != nil {
			if check(c2.Name) {
				return true
			}
			for _, al := range c2.Aliases {
				if check(al) {
					return true
				}
			}
		}
	}
	return false
}

func firstSentence(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	for _, sep := range []string{"。", "！", "？", ". ", "! ", "? ", "\n"} {
		if idx := strings.Index(s, sep); idx > 0 {
			cand := strings.TrimSpace(s[:idx+len(sep)])
			if len([]rune(cand)) >= 6 {
				return short(cand, maxRunes)
			}
		}
	}
	return short(s, maxRunes)
}

func cardRoleOrRelation(card *people.Card) string {
	if card == nil {
		return ""
	}
	for _, dim := range []string{"role", "relation", "responsibility"} {
		for _, l := range card.Parts[people.SecFacts] {
			if !l.ReportedOnly && strings.EqualFold(l.Dim, dim) && strings.TrimSpace(l.Text) != "" {
				return short(l.Text, 36)
			}
		}
	}
	return ""
}

func cardDeliveryBadge(t tr, st *store.State, card *people.Card) (*wire.Badge, string) {
	if card == nil || card.LocalOnly {
		return &wire.Badge{Text: t.s("仅插件可见", "Plugin only"), Tone: wire.ToneNeutral}, "local_only"
	}
	best := "none"
	for _, p := range card.Persons {
		d := curate.ProfileDeliveryIn(st, people.PersonID(p))
		switch d.Status {
		case "written":
			return &wire.Badge{Text: t.s("已写人物页", "Written to KB"), Tone: wire.TonePositive}, "written"
		case "readback_failed":
			best = "readback_failed"
		case "pending", "shadow":
			if best != "readback_failed" {
				best = d.Status
			}
		}
	}
	switch best {
	case "readback_failed":
		return &wire.Badge{Text: t.s("回读异常", "Readback err"), Tone: wire.ToneDanger}, best
	case "pending", "shadow":
		return &wire.Badge{Text: t.s("待确认", "Pending"), Tone: wire.ToneCaution}, best
	default:
		return &wire.Badge{Text: t.s("仅插件可见", "Plugin only"), Tone: wire.ToneNeutral}, best
	}
}

func (a *app) peopleTab(t tr, st *store.State, s page) ([]wire.Section, *wire.Search) {
	var out []wire.Section
	today := latestActiveDay(st)
	if today == "" && a.c != nil {
		today = a.localDay()
	}
	focusLimit := people.DefaultFocusLimit
	autoEnabled := false
	tripped := false
	breakerWarn := ""
	if a.c != nil {
		cfg := a.cfg()
		focusLimit = cfg.FocusLimit()
		autoEnabled = slices.Contains(cfg.AutoApplyKinds, "person_card")
		tripped = a.c.AutoApplyTripped("person_card")
		if tripped {
			breakerWarn = a.c.AutoApplyBreakerWarning("person_card")
		}
	}

	// Intentionally unfiltered under claims_read=on: extension UI displays the user's own data.
	in := a.peopleCardInput(st, today)
	if loader := st.NewColdPersonLoader(); loader != nil {
		defer loader.Close()
		in.ColdForPerson = loader.ForPerson
	}
	idx := people.NewCardIndex(in)
	focusList := people.FocusRoster(st.Contacts, focusLimit, today)
	allRanked := people.Ranked(st.Contacts)

	// Deduplicate Focus cards and compute truthful KB writeback counters.
	focusKeys := map[string]bool{}
	type focusItem struct {
		ct   *entry.Contact
		card *people.Card
		st   string
		b    *wire.Badge
	}
	var focusItems []focusItem
	writtenCount, pendingCount := 0, 0
	for _, ct := range focusList {
		if ct == nil {
			continue
		}
		card := idx.BuildCard(ct.Person)
		if card == nil || focusKeys[card.Person] {
			continue
		}
		focusKeys[card.Person] = true
		for _, p := range card.Persons {
			focusKeys[p] = true
		}
		badge, status := cardDeliveryBadge(t, st, card)
		switch status {
		case "written":
			writtenCount++
		case "pending", "shadow":
			pendingCount++
		}
		focusItems = append(focusItems, focusItem{ct: ct, card: card, st: status, b: badge})
	}

	// Top honest status bar & quick actions.
	autoState := onOff(t, map[bool]string{true: "on", false: "off"}[autoEnabled && !tripped])
	statusLine := t.f("重点画像 %d 人 · 已写入知识库人物页 %d 人 · 待确认 %d 人 · 自动写回：%s",
		"%d focus · %d written to KB person pages · %d pending · auto-writeback: %s",
		len(focusItems), writtenCount, pendingCount, autoState)
	head := []wire.Component{
		text(statusLine),
		secondary(t.s(
			"客观事实与承诺供通用召回；人物综合画像与原话评价通过 relationships 私密通道严格按场景隔离，绝不外泄到对外草稿、派活或锁屏。",
			"Objective facts and commitments serve general recall; comprehensive portraits and your words use the relationships scene-gated channel and never leak into outbound drafts, dispatch, or lockscreen.")),
		button(t.s("立即同步人物页", "Sync person pages now"), "people:sync", ""),
		{Type: wire.ComponentButton, Title: t.s("添加人物 / 绑定别名", "Add person / bind alias"),
			Action: ext.Open("open:people:manage", "", page{Tab: tabPeople, Open: "people:manage"}, t.s("添加人物与别名", "People & aliases"))},
	}
	if tripped && breakerWarn != "" {
		head = append(head, toned(breakerWarn, wire.ToneDanger))
	}
	if !entry.On(st.Switches, entry.K14People) {
		head = append(head, toned(t.s("画像卡整块已关（K14）：只留在这里，不写进知识库和收件箱。", "People cards are off as a whole (K14): kept here only, not written to the knowledge base or the inbox."), wire.ToneCaution))
	}
	if !entry.On(st.Switches, entry.K15Inferred) {
		head = append(head, toned(t.s("推断侧写已关（K15）：卡上只留事实、你说过的评价和承诺。", "Inferred profiles are off (K15): cards keep facts, what you said and commitments only."), wire.ToneCaution))
	}
	out = append(out, wire.Section{Items: head})

	// Group 1 · Focus people portraits.
	const maxFocusRows = 50
	var focusRows []wire.Component
	var mergeChoices []wire.Choice
	focusMatched := 0
	for _, item := range focusItems {
		card := item.card
		if len(mergeChoices) < 40 && mergeOf(st, item.ct.Person) == nil {
			mergeChoices = append(mergeChoices, wire.Choice{Value: item.ct.Person, Title: card.Name})
		}
		if !contactMatchesQuery(st, item.ct, card.Persons, s.Query) {
			continue
		}
		focusMatched++
		if len(focusRows) >= maxFocusRows {
			continue
		}
		title := card.Name
		if len(card.Aliases) > 0 {
			title = fmt.Sprintf("%s（%s）", title, short(strings.Join(card.Aliases, " / "), 24))
		}
		var subParts []string
		if role := cardRoleOrRelation(card); role != "" {
			subParts = append(subParts, role)
		}
		summary := card.PortraitSummary
		if summary == "" && entry.On(st.Switches, entry.K15Inferred) {
			summary = people.BuildPortraitSummary(card, t.code())
		}
		if sent := firstSentence(summary, 70); sent != "" {
			subParts = append(subParts, sent)
		}
		lineTotal := 0
		for _, sec := range people.Sections {
			lineTotal += len(card.Parts[sec])
		}
		subParts = append(subParts, t.f("条目 %d", "%d items", lineTotal))
		focusRows = append(focusRows, row(
			title,
			short(strings.Join(subParts, " · "), 300),
			item.b,
			ext.Open("open:card:"+hashKey(card.Person), "", page{Tab: tabPeople, Open: "card:" + card.Person}, card.Name),
		))
	}
	if focusMatched > maxFocusRows {
		focusRows = append(focusRows, secondary(t.f("还有 %d 位重点人物（可用上方搜索框过滤）", "%d more focus contacts (use search above)", focusMatched-maxFocusRows)))
	}
	if len(focusRows) == 0 {
		if strings.TrimSpace(s.Query) != "" {
			focusRows = append(focusRows, empty(t.s("重点人物里没有匹配的人", "No matching focus contact")))
		} else {
			focusRows = append(focusRows, empty(t.s("重点人物名单还是空的：接一个消息来源或点击「添加人物 / 绑定别名」开始", "Focus roster is empty: connect a message source or tap \"Add person / bind alias\"")))
		}
	}
	out = append(out, wire.Section{
		Title: t.f("重点人物画像 · Focus（%d）", "Focus people portraits (%d)", len(focusItems)),
		Footer: t.s("按近 60 天互动分自动选入前 25 人（可在扩展设置调整上限），加上你手动加入的重点人物。",
			"Auto-selected top contacts over the last 60 days (configurable limit) plus people you promoted manually."),
		Items: focusRows,
	})

	// Group 2 · Other intersection contacts (Standard), folded to top 30 + search + one-tap Promote to Focus.
	// Resolve group keys and display names in O(1) via CardIndex and only assemble full Card views for the
	// rendered top maxStandardRows contacts, avoiding O(N*M) full-entry scans across hundreds of standard contacts.
	const maxStandardRows = 30
	seenStd := map[string]bool{}
	var stdRows []wire.Component
	stdTotal, stdMatched := 0, 0
	for _, ct := range allRanked {
		if ct == nil || focusKeys[ct.Person] || seenStd[ct.Person] {
			continue
		}
		persons, _, _, _ := idx.ExpandGroup(ct.Person)
		if len(persons) == 0 {
			continue
		}
		key := persons[0]
		if focusKeys[key] || seenStd[key] {
			continue
		}
		seenStd[key] = true
		for _, p := range persons {
			seenStd[p] = true
		}
		stdTotal++
		dispName := idx.DisplayName(ct.Person)
		if len(mergeChoices) < 40 && mergeOf(st, ct.Person) == nil {
			mergeChoices = append(mergeChoices, wire.Choice{Value: ct.Person, Title: dispName})
		}
		if !contactMatchesQuery(st, ct, persons, s.Query) {
			continue
		}
		stdMatched++
		if stdMatched > maxStandardRows {
			continue
		}
		card := idx.BuildCard(ct.Person)
		if card == nil {
			continue
		}
		var ties []string
		for _, k := range people.Ties {
			if n := ct.Ties[k]; n > 0 {
				ties = append(ties, t.tieLabel(k)+fmt.Sprintf(" %d", n))
			}
		}
		lineTotal := 0
		for _, sec := range people.Sections {
			lineTotal += len(card.Parts[sec])
		}
		subParts := []string{}
		if len(ties) > 0 {
			subParts = append(subParts, strings.Join(ties, " · "))
		}
		subParts = append(subParts, t.f("条目 %d", "%d items", lineTotal))
		stdRows = append(stdRows,
			row(card.Name, short(strings.Join(subParts, " · "), 240), nil,
				ext.Open("open:card:"+hashKey(card.Person), "", page{Tab: tabPeople, Open: "card:" + card.Person}, card.Name)),
			button(t.s("加入重点 · ", "Add to Focus · ")+short(card.Name, 16), "people:focus:"+card.Person, ""),
		)
	}
	if stdMatched > maxStandardRows {
		stdRows = append(stdRows, secondary(t.f("折叠显示前 %d 位，另外还有 %d 位（请使用上方搜索框按姓名或别名查找）",
			"Showing first %d; %d more folded (use search above by name or alias)", maxStandardRows, stdMatched-maxStandardRows)))
	}
	if len(stdRows) > 0 {
		out = append(out, wire.Section{
			Title: t.f("其他交集联系人 · Standard（%d）", "Other contacts · Standard (%d)", stdTotal),
			Footer: t.s("仅保留基础事实与互动计数；点「加入重点」可立即升为重点人物并生成深度画像。",
				"Keeps basic facts and interaction counts; tap \"Add to Focus\" to promote for deep portrait curation."),
			Items: stdRows,
		})
	}

	// Merge cards, split merges, add removed contacts.
	var merge []wire.Component
	if len(mergeChoices) >= 2 {
		merge = append(merge,
			wire.Component{Type: wire.ComponentField, Name: "merge_people", Label: t.s("这几张卡是同一个人", "These cards are one person"), Kind: wire.FieldKindMultichoice, Choices: mergeChoices},
			wire.Component{Type: wire.ComponentField, Name: "merge_name", Label: t.s("叫什么（可不填）", "Name (optional)"), Kind: wire.FieldKindText},
			wire.Component{Type: wire.ComponentButton, Title: t.s("合成一个人", "Merge into one person"), Action: &wire.Action{ID: "people:merge", Submit: true}})
	}
	for _, m := range st.PersonMerges {
		var names []string
		for _, p := range m.Persons {
			names = append(names, personName(st, p, t))
		}
		merge = append(merge, row(strings.Join(names, " + "), m.At, nil, nil), button(t.s("拆开", "Split"), "people:split:"+m.ID, ""))
	}
	var addChoices []wire.Choice
	known := map[string]bool{}
	for _, e := range st.Entries {
		if e.Facet == entry.People && e.Person != "" && !people.On(st.Contacts, e.Person) && !known[e.Person] {
			known[e.Person] = true
		}
	}
	for who, c := range st.Contacts {
		if c.Manual == people.Removed {
			known[who] = true
		}
	}
	for _, who := range sortedKeys(known) {
		if len(addChoices) >= 40 {
			break
		}
		addChoices = append(addChoices, wire.Choice{Value: who, Title: personName(st, who, t)})
	}
	if len(addChoices) > 0 {
		merge = append(merge,
			wire.Component{Type: wire.ComponentField, Name: "add_person", Label: t.s("加到名单", "Add to the list"), Kind: wire.FieldKindChoice, Choices: addChoices, Value: addChoices[0].Value},
			wire.Component{Type: wire.ComponentButton, Title: t.s("加上", "Add"), Action: &wire.Action{ID: "people:add", Submit: true}})
	}
	if len(merge) > 0 {
		out = append(out, wire.Section{Title: t.s("合并、拆开、加人", "Merge, split, add"), Items: merge})
	}
	search := &wire.Search{
		Value:       s.Query,
		Placeholder: t.s("搜索姓名、别名或人物 ID", "Search name, alias, or person ID"),
		Action:      wire.Action{ID: "people:search"},
	}
	return out, search
}

// peopleManagePage renders the subpage for creating plugin-local Focus contacts and binding aliases (Open: "people:manage").
func (a *app) peopleManagePage(t tr, st *store.State) *wire.View {
	v := &wire.View{Title: t.s("添加人物 / 绑定别名", "Add person / bind alias")}
	createItems := []wire.Component{
		{Type: wire.ComponentField, Name: "local_name", Label: t.s("姓名 / 称呼", "Name"), Kind: wire.FieldKindText, Placeholder: t.s("例如：user-local", "e.g. user-local")},
		{Type: wire.ComponentField, Name: "local_aliases", Label: t.s("别名（逗号或换行分隔，可选）", "Aliases (comma or newline separated, optional)"), Kind: wire.FieldKindText, Placeholder: t.s("昵称、英文名、拼音", "nickname, handle, pinyin")},
		{Type: wire.ComponentButton, Title: t.s("新建插件内重点人物", "Create plugin-local Focus contact"), Action: &wire.Action{ID: "people:create_local", Submit: true}},
	}
	v.Sections = append(v.Sections, wire.Section{
		Title: t.s("新建插件内人物（LocalOnly）", "Create plugin-local contact (LocalOnly)"),
		Footer: t.s("适用于尚未进入知识库但经常提及的人；自动加入重点画像，不写回知识库人物页。",
			"For people frequently mentioned but not yet in the Knowledge Base; joins Focus roster without writing to KB person pages."),
		Items: createItems,
	})

	var choices []wire.Choice
	for _, ct := range people.Ranked(st.Contacts) {
		if ct == nil {
			continue
		}
		if len(choices) >= 50 {
			break
		}
		label := ct.Name
		if label == "" {
			label = strings.TrimPrefix(ct.Person, "person:")
		}
		choices = append(choices, wire.Choice{Value: ct.Person, Title: label})
	}
	if len(choices) > 0 {
		aliasItems := []wire.Component{
			{Type: wire.ComponentField, Name: "alias_person", Label: t.s("选择人物", "Person"), Kind: wire.FieldKindChoice, Choices: choices, Value: choices[0].Value},
			{Type: wire.ComponentField, Name: "alias_text", Label: t.s("新增别名", "Alias to add"), Kind: wire.FieldKindText, Placeholder: t.s("例如：老王、Alex", "e.g. Alex, nickname")},
			{Type: wire.ComponentButton, Title: t.s("绑定别名", "Bind alias"), Action: &wire.Action{ID: "people:alias_form", Submit: true}},
		}
		v.Sections = append(v.Sections, wire.Section{
			Title: t.s("为已有人物绑定别名", "Bind alias to existing contact"),
			Footer: t.s("绑定后，日常对话、转述识别与按名召回都会把该别名归并到同一人物画像下。",
				"Once bound, mentions, reported quotes, and retrieval by name all resolve to the same person portrait."),
			Items: aliasItems,
		})
	}
	return v
}

// formatReportedAttribution formats the mandatory reported-speech attribution tag:
// "[转述 · 来自 <说话人> · <来源> <日期>]" (EN: "[Reported · from <Speaker> · <Source> <Date>]").
func formatReportedAttribution(t tr, st *store.State, e *entry.Entry) string {
	if e == nil {
		return t.s("[转述 · 来源未知]", "[Reported · unknown source]")
	}
	var speakers []string
	src, day := "", ""
	for _, ev := range st.EntryEvidence(e) {
		sp := strings.TrimSpace(ev.ReportedBy)
		if sp == "" {
			sp = strings.TrimSpace(ev.Speaker)
		}
		if sp == "" && ev.Who != "" && ev.Who != entry.WhoSelf {
			sp = personName(st, ev.Who, t)
		}
		if sp != "" && !slices.Contains(speakers, sp) {
			speakers = append(speakers, sp)
		}
		if src == "" {
			if strings.TrimSpace(ev.Ref) != "" {
				src = strings.TrimSpace(ev.Ref)
			} else if ev.Source != "" {
				src = t.sourceLabel(ev.Source, "")
			}
		}
		if day == "" && strings.TrimSpace(ev.Day) != "" {
			day = strings.TrimSpace(ev.Day)
		}
	}
	whoLabel := strings.Join(speakers, t.s("、", ", "))
	if whoLabel == "" {
		whoLabel = t.s("他人", "someone else")
	}
	srcDay := strings.TrimSpace(strings.Join(nonEmpty(src, day), " "))
	if srcDay == "" {
		return t.f("[转述 · 来自 %s]", "[Reported · from %s]", whoLabel)
	}
	return t.f("[转述 · 来自 %s · %s]", "[Reported · from %s · %s]", whoLabel, srcDay)
}

func formatRhythmSummary(t tr, r *people.Rhythm) string {
	if r == nil || r.Days == 0 {
		return ""
	}
	parts := []string{t.f("私聊 %d 天", "%d DM days", r.Days)}
	if r.ByUser+r.ByThem > 0 {
		parts = append(parts, t.f("你先发起 %d / 对方先发起 %d", "you started %d / they started %d", r.ByUser, r.ByThem))
	}
	if len(r.UserGaps) > 0 {
		parts = append(parts, t.f("你中位回复 %d 分钟", "your median reply %dm", medianInt(r.UserGaps)))
	}
	if len(r.TheirGaps) > 0 {
		parts = append(parts, t.f("对方中位回复 %d 分钟", "their median reply %dm", medianInt(r.TheirGaps)))
	}
	return t.s("互动节奏：", "Rhythm: ") + strings.Join(parts, " · ")
}

func medianInt(xs []int) int {
	if len(xs) == 0 {
		return 0
	}
	cp := slices.Clone(xs)
	sort.Ints(cp)
	return cp[len(cp)/2]
}

// cardPage renders one person's complete v0.5 7-block portrait card (Open: "card:<who>"):
//  1. Head card (tier, aliases + bind form, interaction ties & rhythm, KB writeback status, Focus/Sync/Undo);
//  2. Comprehensive 2–4 sentence portrait summary ("for reference only");
//  3. Facts, identity, relation & shared focus;
//  4. Communication & decision style (Inferred profile · "for reference only" + communication tip);
//  5. My own words about them (UserEval);
//  6. Bidirectional commitments (with overdue highlight);
//  7. Reported mentions independent section (folded by default; mandatory [转述 · 来自 <说话人> · <来源> <日期>]).
func (a *app) cardPage(t tr, st *store.State, s page, who string) *wire.View {
	today := latestActiveDay(st)
	if today == "" && a.c != nil {
		today = a.localDay()
	}
	// Intentionally unfiltered under claims_read=on: extension UI displays the user's own data.
	in := a.peopleCardInput(st, today)
	card := people.BuildCard(in, who)
	persons := []string{who}
	m := mergeOf(st, who)
	if card != nil && len(card.Persons) > 0 {
		persons = card.Persons
	} else if m != nil {
		persons = m.Persons
	}
	var names []string
	for _, p := range persons {
		names = append(names, personName(st, p, t))
	}
	title := strings.Join(names, " + ")
	if card != nil && card.Name != "" {
		title = card.Name
	}
	v := &wire.View{Title: title}

	// ---- Head card ----
	var head []wire.Component
	focusLimit := people.DefaultFocusLimit
	if a.c != nil {
		focusLimit = a.cfg().FocusLimit()
	}
	isFocus := false
	for _, ct := range people.FocusRoster(st.Contacts, focusLimit, today) {
		if ct != nil && slices.Contains(persons, ct.Person) {
			isFocus = true
			break
		}
	}
	tierText := t.s("常规联系人（Standard）", "Standard contact")
	if card != nil && card.LocalOnly {
		tierText = t.s("重点人物 · 仅插件内（LocalOnly）", "Focus · Plugin-local only")
	} else if isFocus {
		tierText = t.s("重点人物画像（Focus）", "Focus portrait")
	}
	head = append(head, secondary(tierText))

	if card != nil && len(card.Aliases) > 0 {
		head = append(head, secondary(t.s("已绑定别名：", "Aliases: ")+strings.Join(card.Aliases, "、")))
	}
	if c := st.Contacts[who]; c != nil {
		var ties []string
		for _, k := range people.Ties {
			if n := c.Ties[k]; n > 0 {
				ties = append(ties, t.tieLabel(k)+fmt.Sprintf(" %d", n))
			}
		}
		if len(ties) > 0 {
			head = append(head, secondary(strings.Join(ties, " · ")+" · "+c.First+" → "+c.Last))
		}
	}
	if card != nil {
		if rl := formatRhythmSummary(t, card.Rhythm); rl != "" {
			head = append(head, secondary(rl))
		}
	}

	var undoAppliedID string
	for _, p := range persons {
		head = append(head, profileDeliveryLine(t, st, p, len(persons) > 1))
		if d := curate.ProfileDeliveryIn(st, people.PersonID(p)); d.Status == "written" && d.Applied != "" && undoAppliedID == "" {
			undoAppliedID = d.Applied
		}
	}
	if isFocus {
		head = append(head, button(t.s("移出重点画像", "Remove from Focus"), "people:unfocus:"+who, ""))
	} else {
		head = append(head, button(t.s("加入重点画像", "Promote to Focus"), "people:focus:"+who, ""))
	}
	if card == nil || !card.LocalOnly {
		head = append(head, button(t.s("立即同步人物页", "Sync person page"), "people:sync:"+who, ""))
	}
	if undoAppliedID != "" {
		head = append(head, button(t.s("撤销本次人物页写回", "Undo KB writeback"), "people:undo:"+undoAppliedID,
			t.s("撤销最近一次写回该人物页的内容？确定？", "Undo the last writeback to this person page? Sure?")))
	}
	if people.On(st.Contacts, who) {
		head = append(head, button(t.s("移出名单", "Remove from the list"), "people:remove:"+who, t.s("移出后不再给他整理画像；卡上已有的留着。确定？", "Removed, no card is curated for them any more; what is there stays. Sure?")))
	} else {
		head = append(head, button(t.s("加到名单", "Add to the list"), "people:addone:"+who, ""))
	}
	if m != nil {
		head = append(head, button(t.s("拆开这几张卡", "Split these cards"), "people:split:"+m.ID, ""))
	}
	head = append(head,
		wire.Component{Type: wire.ComponentField, Name: "alias_text", Label: t.s("快速绑定别名", "Bind alias"), Kind: wire.FieldKindText, Placeholder: t.s("昵称、英文名或缩写", "nickname, handle, or short name")},
		wire.Component{Type: wire.ComponentButton, Title: t.s("绑定别名", "Bind alias"), Action: &wire.Action{ID: "people:alias:" + who, Submit: true}},
	)
	v.Sections = append(v.Sections, wire.Section{Title: t.s("人物档案与写回状态", "Profile & KB writeback status"), Items: head})

	// ---- Comprehensive 2–4 sentence portrait summary ----
	summary := ""
	if card != nil {
		summary = strings.TrimSpace(card.PortraitSummary)
		if summary == "" && entry.On(st.Switches, entry.K15Inferred) {
			summary = strings.TrimSpace(people.BuildPortraitSummary(card, t.code()))
		}
	}
	var sumItems []wire.Component
	if summary != "" {
		sumItems = append(sumItems, text(short(summary, 1200)))
	} else {
		sumItems = append(sumItems, secondary(t.s("证据仍在积累中，攒够后会生成 2–4 句综合画像总览。",
			"Evidence is still accumulating; a 2–4 sentence summary will appear once enough facts and signals settle.")))
	}
	v.Sections = append(v.Sections, wire.Section{
		Title: t.s("综合画像总览（仅供参考）", "Portrait summary (for reference only)"),
		Footer: t.s("仅在插件页与 relationships 私有通道可见，不直接写入对外草稿。",
			"Visible only here and via the relationships scene-gated channel; never pasted into outbound drafts."),
		Items: sumItems,
	})

	all := cardLines(st, persons)
	exits := exitIndex(a.exitsDir())
	back := page{Tab: tabPeople, Open: "card:" + who}
	const maxCardRows = 180
	budget := maxCardRows
	var reported []*entry.Entry

	// Helper to collect rows for a slice of parts while separating ReportedOnly entries into their own section.
	collectPartRows := func(part string) []wire.Component {
		var items []wire.Component
		if part == entry.PartInferred && !entry.On(st.Switches, entry.K15Inferred) {
			items = append(items, secondary(t.s("推断侧写已关（K15）。", "Inferred profiles are off (K15).")))
		}
		if part == entry.PartInferred && card != nil && strings.TrimSpace(card.Advice) != "" && entry.On(st.Switches, entry.K15Inferred) {
			items = append(items, toned(t.s("沟通建议：", "Communication tip: ")+short(card.Advice, 400), wire.ToneNeutral))
		}
		skipped := 0
		for _, e := range all {
			if e.Part != part || e.Deleted {
				continue
			}
			if e.ReportedOnly {
				reported = append(reported, e)
				continue
			}
			if budget <= 0 {
				skipped++
				continue
			}
			r := entryRow(t, e, exits[e.ID], back)
			if e.Type != "" {
				if dl := t.peopleDimLabel(e.Type); dl != e.Type {
					r.Subtitle = dl + " · " + r.Subtitle
				}
			}
			if n := st.EntryEvidenceCount(e); part == entry.PartInferred && n < fewEvidence {
				r.Subtitle += t.f(" · 证据少（%d 条）", " · little evidence (%d)", n)
			}
			if part == entry.PartUserEval {
				r.Subtitle += t.s(" · 只在你自己的理解里", " · for your own understanding only")
			}
			if part == entry.PartCommitment && e.Commitment != nil {
				dir := t.s("我答应对方", "you owe them")
				if e.Commitment.To == entry.WhoSelf {
					dir = t.s("对方答应我", "they owe you")
				}
				r.Subtitle = dir + " · " + r.Subtitle
				if slices.Contains(e.Flags, curate.PossiblyOverdue) || (e.Commitment.Done == "" && e.Commitment.Due != "" && today != "" && e.Commitment.Due < today) {
					r.Badge = &wire.Badge{Text: t.s("可能逾期", "Possibly overdue"), Tone: wire.ToneDanger}
				}
			}
			items = append(items, r)
			budget--
		}
		if skipped > 0 {
			items = append(items, secondary(t.f("还有 %d 条（按计数 × 来源种数排在后面）", "%d more (lower by count × kinds of source)", skipped)))
		}
		if len(items) == 0 {
			items = append(items, secondary(t.s("还没有", "None yet")))
		}
		return items
	}

	// ---- Facts, identity, relation & shared focus ----
	v.Sections = append(v.Sections, wire.Section{
		Title: t.s("事实 · 身份关系与共同事项", "Facts · identity, relation & shared focus"),
		Items: collectPartRows(entry.PartFact),
	})

	// ---- Communication & decision style (Inferred profile · for reference only) ----
	v.Sections = append(v.Sections, wire.Section{
		Title: t.s("推断的侧写 · 沟通与决策风格（仅供参考）", "Inferred profile · communication & decision style (for reference only)"),
		Footer: t.s("一律标「仅供参考」并附证据数；不构成客观定论，也不直接发给对方。",
			"Always marked for reference only with evidence counts; never treated as hard fact or sent externally."),
		Items: collectPartRows(entry.PartInferred),
	})

	// ---- My own words about them ----
	v.Sections = append(v.Sections, wire.Section{
		Title: t.s("我的原话评价", "What you said about them (your words)"),
		Items: collectPartRows(entry.PartUserEval),
	})

	// ---- Bidirectional commitments ----
	v.Sections = append(v.Sections, wire.Section{
		Title: t.s("双向承诺", "Commitments"),
		Footer: t.s("到期前进周报；过期没完成证据的标「可能逾期」，不自动关。",
			"Due ones go into the weekly report; past due with no sign of being done they are marked possibly overdue, never closed by themselves."),
		Items: collectPartRows(entry.PartCommitment),
	})

	// ---- Independent reported-mentions section (mandatory speaker/source/date attribution) ----
	if len(reported) > 0 && s.Show != "reported" {
		p := s
		p.Show = "reported"
		v.Sections = append(v.Sections, wire.Section{
			Title: t.s("他人转述线索 · 只来自转述（默认折叠）", "Reported mentions · Reported by others only (folded)"),
			Footer: t.s("仅来自第三方的转述默认折叠，绝不当作本人客观事实；展开后每条强制标明说话人、来源与日期。",
				"Third-party reports are folded by default and never treated as direct facts; unfolding shows speaker, source, and date."),
			Items: []wire.Component{row(
				t.f("别人说起他的 %d 条线索：点开查看（带说话人出处）", "%d lines others said about them: open to see with speaker attribution", len(reported)),
				"", nil, ext.Open("open:reported", "", p, title),
			)},
		})
	} else if len(reported) > 0 {
		var repItems []wire.Component
		for i, e := range reported {
			if i >= 40 {
				repItems = append(repItems, secondary(t.f("还有 %d 条转述线索", "%d more reported clues", len(reported)-i)))
				break
			}
			attr := formatReportedAttribution(t, st, e)
			r := entryRow(t, e, exits[e.ID], back)
			r.Title = short(attr+" "+e.Shown(), 130)
			r.Subtitle = short(attr+" · "+r.Subtitle, 300)
			r.Badge = &wire.Badge{Text: t.s("他人转述", "Reported"), Tone: wire.ToneCaution}
			repItems = append(repItems, r)
		}
		p := s
		p.Show = ""
		repItems = append(repItems, row(t.s("收起转述线索", "Fold reported mentions"), "", nil, ext.Open("open:reported:fold", "", p, title)))
		v.Sections = append(v.Sections, wire.Section{
			Title: t.f("他人转述线索（%d · 强制标明来源）", "Reported mentions (%d · attributed)", len(reported)),
			Footer: t.s("以上内容均来自第三方转述而非本人直接言行，已强制标注 [转述 · 来自 <说话人> · <来源> <日期>]。",
				"All items above came from third-party reports rather than direct interaction, tagged with speaker, source, and date."),
			Items: repItems,
		})
	} else {
		v.Sections = append(v.Sections, wire.Section{
			Title: t.s("他人转述线索", "Reported mentions"),
			Items: []wire.Component{secondary(t.s("暂无仅来自他人转述的线索。", "No third-party reported mentions."))},
		})
	}

	return v
}

// entryEvidence is what an entry rests on as the page shows it: its own quotes, or for a class or abstract entry (which
// carry none of their own) the quotes of the entries under it, a level at a time.
func entryEvidence(st *store.State, e *entry.Entry) []entry.Evidence {
	if evs := st.EntryEvidence(e); len(evs) > 0 {
		return evs
	}
	var out []entry.Evidence
	seen := map[string]bool{e.ID: true}
	level := e.Members
	for len(level) > 0 && len(out) < 12 {
		var next []string
		for _, id := range level {
			m := st.Entries[id]
			if m == nil || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, st.EntryEvidence(m)...)
			next = append(next, m.Members...)
		}
		level = next
	}
	return out
}

// profileNotice is what the people tab says of the cards reaching the knowledge base, as the hub's probe and the
// privacy release stand.
func (a *app) profileNotice(t tr, st *store.State) []wire.Component {
	released := a.c != nil && a.c.ProfilesReleased()
	failed, written := 0, 0
	targets := map[string]bool{}
	for _, p := range st.Proposals {
		if p.Kind != "person_card" || targets[p.Target] {
			continue
		}
		targets[p.Target] = true
		switch d := curate.ProfileDeliveryIn(st, strings.TrimPrefix(p.Target, "people/")); d.Status {
		case "readback_failed":
			failed++
		case "written":
			written++
		}
	}
	// Two things gate what reaches people pages: the hub taking profiles at all (probed), and the hub's privacy filter
	// that gives the inbox and the Lark agent only facts and commitments (curate.ProfileViewsWritten). Without the
	// filter only facts and commitments are written; evaluations and inferences stay here, never in the pinned facts.
	held := toned(t.s("你的评价和推断的侧写目前只在插件页能看：hub 还没有让收件箱和飞书 agent 只读到事实和承诺的隐私过滤，在那之前不写进人物页，助手查人物页时也拿不到。",
		"Your evaluations and the inferred profile are on the plugin page only: until the hub has the privacy filter that gives the inbox and the Lark agent only facts and commitments, they are not written to people pages, and the assistant does not get them when it looks a person up."), wire.ToneCaution)
	views := curate.ProfileViewsWritten()
	switch {
	case !released:
		return []wire.Component{toned(t.s("目前写进知识库人物页的只有卡上的事实（等 hub 支持分区块的人物画像）；你的评价和推断的侧写只在插件页能看，助手查人物页时还拿不到。",
			"For now only a card's facts are written to the knowledge base's people pages (waiting for the hub to take sectioned people profiles); your evaluations and the inferred profile can be seen only on the plugin page, and the assistant does not get them when it looks a person up."), wire.ToneCaution)}
	case failed > 0:
		return []wire.Component{toned(t.f("这个 hub 收了 %d 份人物画像却回读不到，当作还不支持，第二天再试；评价和侧写仍只在插件页能看。",
			"This hub took %d people profiles and does not show them when read back, so it is taken as not supporting them; tried again the next day. Evaluations and the inferred profile stay on the plugin page.", failed), wire.ToneCaution)}
	case !views:
		return []wire.Component{secondary(t.s("hub 已支持人物画像：卡上的事实和承诺按提议流程写进人物页，每条带出处。",
			"The hub takes people profiles: a card's facts and commitments are written to people pages through the proposals, each with where it comes from.")), held}
	case written == 0:
		return []wire.Component{secondary(t.s("hub 已支持人物画像：卡会按提议流程分四部分（事实、你的原话、推断、承诺）写进人物页，写进去并回读到之后这句说明就不再显示。",
			"The hub takes people profiles now: cards are written to people pages in four parts (facts, your words, inferences, commitments) through the proposals; this note goes once one is written and read back."))}
	}
	return []wire.Component{secondary(t.s("画像卡分四部分（事实、你的原话、推断、承诺）写进人物页，每条带出处；推断标「仅供参考」。",
		"Cards are written to people pages in four parts (facts, your words, inferences, commitments), each line with where it comes from; inferences are marked as reference only."))}
}

// profileDeliveryLine says whether a person entry's card reached its person page.
func profileDeliveryLine(t tr, st *store.State, person string, named bool) wire.Component {
	pid := people.PersonID(person)
	d := curate.ProfileDeliveryIn(st, pid)
	var text string
	tone := wire.ToneCaution
	switch d.Status {
	case "written":
		text, tone = t.f("已写进人物页并回读确认（%s，%s）", "Written to the person page and read back (%s, %s)", d.Day, d.Applied), ""
	case "blocked":
		text = t.s("还没写进人物页：等 hub 支持人物画像，评价和侧写目前只在插件页能看", "Not on the person page yet: waiting for the hub to take people profiles; evaluations and the inferred profile are on the plugin page only")
	case "readback_failed":
		text = t.s("写过但 hub 回读不到，当作还不支持，等 hub 升级再试", "Written, but the hub does not show it when read back: taken as not supported, tried again after a hub upgrade")
	case "shadow":
		text = t.s("影子期：只提议，不写进人物页", "Shadow period: proposed only, not written")
	case "pending":
		text = t.s("等你在提议里确认后写进人物页", "Waiting for you to accept the proposal")
	case "undone":
		text = t.f("写过，已撤销（%s）", "Written, then undone (%s)", d.Day)
	case "rejected":
		text = t.s("你没让写进人物页", "You chose not to write it")
	default:
		text, tone = t.s("还没有可写进人物页的画像", "No profile to write yet"), ""
	}
	if named {
		text = personName(st, person, t) + "：" + text
	}
	if tone == "" {
		return secondary(text)
	}
	return toned(text, tone)
}
