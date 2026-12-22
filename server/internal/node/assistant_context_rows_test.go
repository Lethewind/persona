package node

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/sessionexec/assistant"
)

// The words a block tells a section's rows with (prompts/assistant/turn_context.md), as a reader of the block meets them.
const (
	rowsMark    = "（只列有变化和新增的行，没列的行照旧）"
	rowsRemoved = "  - （已移除的行："
	rowsOrder   = "  - （行现在的顺序："
	goneSection = "- 这份快照里已经没有的段落"
	deltaIntro  = "实时快照里和上一份比变了的（没列出的照旧）："
	fullIntro   = "实时快照（这条消息发出时的；之后的变化用工具查）："
	tasksHead   = "- 优先显示的开放任务详情（含个人待办；最近结束的对话任务也会列出；task_plan；问已有结果看这里，不够用 agent_read 读它的对话；要它新查、新做或改方向才用 agent_send）："
	tasksKey    = "- 优先显示的开放任务详情"
)

func deltaBlock(lines ...string) string {
	return "<persona-context>\n" + deltaIntro + "\n" + strings.Join(lines, "\n") + "\n</persona-context>"
}

// readBlock is what a conversation holds of the snapshot (section key → text) once it has read block, going only by
// what the block says: a whole snapshot starts over, a section replaces the one it had, a section told by its rows
// changes those rows, and the sections named gone are dropped. It fails on a block that cannot be followed: a row
// taken away that was never there, an order that is not of the rows it has.
func readBlock(t *testing.T, view map[string]string, block string) map[string]string {
	t.Helper()
	body, ok := strings.CutPrefix(block, "<persona-context>\n")
	body, ok2 := strings.CutSuffix(body, "\n</persona-context>")
	intro, body, _ := strings.Cut(body, "\n")
	switch {
	case !ok || !ok2:
		t.Fatalf("not a block:\n%s", block)
	case intro == fullIntro:
		view = map[string]string{}
	case intro != deltaIntro || view == nil:
		t.Fatalf("a block of changes for a conversation that has %d sections starts %q", len(view), intro)
	}
	for _, s := range snapshotSections(body) {
		head, rows := sectionRows(s.text)
		if s.key == goneSection {
			for _, r := range rows {
				key := listMark + strings.TrimPrefix(strings.TrimSpace(r), listMark)
				if _, had := view[key]; !had {
					t.Fatalf("%q is told gone and was never there:\n%s", key, block)
				}
				delete(view, key)
			}
			continue
		}
		name, unchanged := strings.CutSuffix(head, rowsMark+"：")
		switch {
		case unchanged:
			head = ""
		case len(rows) > 0 && rows[0] == "  - "+rowsMark:
			name, rows = s.key, rows[1:]
		default:
			view[s.key] = s.text
			continue
		}
		old, had := view[name]
		if inline := inlineIDs[name]; inline != nil {
			if !had {
				// A compact full block intentionally has no old index. Its changed ids are asserted directly;
				// this reader cannot reconstruct the deliberately omitted, unchanged items.
				continue
			}
			view[name] = readInline(t, old, rows, inline, block)
			continue
		}
		id := assistant.RowID(name)
		if !had || id == nil {
			t.Fatalf("%q is told by its rows and the conversation has no such rows:\n%s", name, block)
		}
		oldHead, have, _, valid := snapshotRowIDs(name, old)
		if !valid {
			t.Fatalf("%q had no uniquely keyed rows:\n%s", name, old)
		}
		if head == "" {
			head = oldHead
		}
		at := func(k string) int { return slices.IndexFunc(have, func(r string) bool { return id(r) == k }) }
		var order []string
		group := ""
		for _, r := range rows {
			if list, ok := strings.CutPrefix(r, rowsRemoved); ok {
				for k := range strings.SplitSeq(strings.TrimSuffix(list, "）"), "；") {
					i := at(k)
					if i < 0 {
						t.Fatalf("%s: row %q is removed and was never there:\n%s", name, k, block)
					}
					have = slices.Delete(have, i, i+1)
				}
			} else if list, ok := strings.CutPrefix(r, rowsOrder); ok {
				order = strings.Split(strings.TrimSuffix(list, "）"), "；")
			} else {
				if name == knowledgeSection {
					if !strings.HasPrefix(r, "  - ") {
						group = r
						continue
					}
					r = group + "\n" + r
				}
				k := id(r)
				if k == "" {
					t.Fatalf("%q sent an unkeyed row %q:\n%s", name, r, block)
				}
				if i := at(k); i >= 0 {
					have[i] = r
				} else {
					have = append(have, r)
				}
			}
		}
		if order != nil {
			sorted := make([]string, 0, len(have))
			for _, k := range order {
				if i := at(k); i >= 0 {
					sorted = append(sorted, have[i])
				}
			}
			if len(sorted) != len(have) || len(order) != len(have) {
				t.Fatalf("%s: the order %v is not of its %d rows:\n%s", name, order, len(have), block)
			}
			have = sorted
		}
		lines := []string{head}
		group = ""
		for _, r := range have {
			if name == knowledgeSection {
				heading, line, _ := strings.Cut(r, "\n")
				if heading != group {
					lines = append(lines, heading)
					group = heading
				}
				r = line
			}
			lines = append(lines, r)
		}
		view[name] = strings.Join(lines, "\n")
	}
	return view
}

// readInline is a one-line section of items (inlineIDs) after the rows a block tells of it: a changed item replaces
// its own, a new one goes first (the index lists the newest first), and the removed ones are dropped.
func readInline(t *testing.T, old string, rows []string, id func(string) string, block string) string {
	t.Helper()
	head, items, ids, ok := inlineItems(old, id)
	if !ok {
		t.Fatalf("%q is told by its items and cannot be read by them:\n%s", old, block)
	}
	_, rest, _ := strings.Cut(old, "：")
	parts := strings.Split(rest, "；")
	trailer := ""
	if len(parts) > len(ids) {
		trailer = parts[len(parts)-1]
	}
	var added []string
	for _, r := range rows {
		if list, ok := strings.CutPrefix(r, rowsRemoved); ok {
			for k := range strings.SplitSeq(strings.TrimSuffix(list, "）"), "；") {
				i := slices.Index(ids, k)
				if i < 0 {
					t.Fatalf("item %q is removed and was never there:\n%s", k, block)
				}
				ids = slices.Delete(ids, i, i+1)
			}
			continue
		}
		item := strings.TrimPrefix(r, "  - ")
		k := id(item)
		if _, known := items[k]; !known {
			added = append(added, k)
		}
		items[k] = item
	}
	var out []string
	for _, k := range append(added, ids...) {
		out = append(out, items[k])
	}
	if trailer != "" {
		out = append(out, trailer)
	}
	return head + "：" + strings.Join(out, "；")
}

// sameAsSnapshot compares every section except the deliberately compact open to-do index: a full block leaves its
// unchanged items to todo_list. Focused index tests assert the changed ids and total directly.
func sameAsSnapshot(t *testing.T, view map[string]string, snapshot, block string) {
	t.Helper()
	left := maps.Clone(view)
	for _, s := range snapshotSections(snapshot) {
		text := left[s.key]
		delete(left, s.key)
		if inlineIDs[s.key] != nil || text == s.text {
			continue
		}
		// Only rank may differ. Check each complete row, including nested lines.
		want, rows := sectionRows(s.text)
		got, have := sectionRows(text)
		slices.Sort(rows)
		slices.Sort(have)
		if assistant.RowID(s.key) == nil || want != got || !slices.Equal(rows, have) {
			t.Fatalf("got %q, want %q after block:\n%s", text, s.text, block)
		}
	}
	for key := range left {
		if inlineIDs[key] == nil {
			t.Fatalf("unexpected section %q after block:\n%s", key, block)
		}
	}
}

func snapshotOf(sections ...string) string { return strings.Join(sections, "\n") }

func tasksOf(rows ...string) string { return strings.Join(append([]string{tasksHead}, rows...), "\n") }

const (
	rowLogin  = "  - 修登录（todo_1）：在做，server session_id=aaaaaaaa：在跑测试"
	rowDocs   = "  - 写文档（todo_2，链接 http://hub.example.com/todos?id=todo_2，来源对话：「发布（准备（第一轮））：文档」（agy-origin），链接 http://hub.example.com/s/server/agy-origin）：停着：等评审"
	rowDeploy = "  - 部署：灰度（先 10%）（todo_3）：做完了（用户还没看）"
)

func TestSnapshotLeaderDecisionsRowDelta(t *testing.T) {
	render := func(texts ...string) string {
		d := prompts.StandingMemory{}
		for _, text := range texts {
			d.Entries = append(d.Entries, prompts.MemoryEntry{Text: text})
		}
		return prompts.RenderLeaderDecisions(d)
	}
	kept := []string{"Use staged rollout for all hub upgrades", "Keep beta channel builds separate from stable", "Require targeted race tests before merge"}
	first := "- 现在：10:00\n" + render(append(kept, "Hold migration PR until backup completes")...)
	second := "- 现在：10:05\n" + render(append([]string{"Ship hotfix directly to canary"}, kept...)...)
	n := assistantNode(t)
	block1, commit1 := n.turnContext("conv-lead", contextAnswer{Text: first})
	commit1()
	view := readBlock(t, nil, block1)

	block2, commit2 := n.turnContext("conv-lead", contextAnswer{Text: second})
	commit2()
	for _, kept := range kept {
		if strings.Contains(block2, kept) {
			t.Fatalf("unchanged decision row %q should not be resent in delta:\n%s", kept, block2)
		}
	}
	if !strings.Contains(block2, "Ship hotfix directly to canary") || !strings.Contains(block2, "Hold migration PR until backup completes") {
		t.Fatalf("delta missing added or removed decision row:\n%s", block2)
	}
	view = readBlock(t, view, block2)
	for _, want := range []string{"Use staged rollout", "Keep beta channel", "Require targeted race tests", "Ship hotfix directly to canary"} {
		if !strings.Contains(view[chineseLeaderDecisionsSection], want) {
			t.Fatalf("reconstructed decisions view missing %q:\n%s", want, view[chineseLeaderDecisionsSection])
		}
	}
	if strings.Contains(view[chineseLeaderDecisionsSection], "Hold migration PR until backup completes") {
		t.Fatalf("reconstructed decisions view kept removed row:\n%s", view[chineseLeaderDecisionsSection])
	}
}

// snapshotGen makes snapshots of synthetic sections that drift from one to the next.
type snapshotGen struct {
	r        *rand.Rand
	n        int
	tasks    []string // to-do ids, in order
	rev      map[string]int
	labels   map[string]int // Agents row label → revision, 0 for none
	chats    map[string]int
	kb, misc int
	gone     map[string]bool // sections the snapshot leaves out now
	omit     bool
	noID     bool
	nextTask int
}

func newSnapshotGen(r *rand.Rand) *snapshotGen {
	return &snapshotGen{r: r, rev: map[string]int{}, labels: map[string]int{"需要你": 1, "完成未看": 1}, chats: map[string]int{"@我": 1}, gone: map[string]bool{}}
}

var genLabels = []string{"需要你", "完成未看", "在等的（hub 到时会叫醒它们，不用管）", "做完的（24 小时内）"}

func (g *snapshotGen) next() string {
	r := g.r
	g.n++
	for range r.IntN(3) { // a few changes each time
		switch r.IntN(12) {
		case 0, 1, 2: // a task's row changes
			if len(g.tasks) > 0 {
				g.rev[g.tasks[r.IntN(len(g.tasks))]]++
			}
		case 3: // a new task, anywhere
			g.nextTask++
			id := fmt.Sprintf("todo_%04x", g.nextTask)
			g.tasks = slices.Insert(g.tasks, r.IntN(len(g.tasks)+1), id)
		case 4: // one goes
			if len(g.tasks) > 0 {
				i := r.IntN(len(g.tasks))
				g.tasks = slices.Delete(g.tasks, i, i+1)
			}
		case 5: // they change places
			r.Shuffle(len(g.tasks), func(i, j int) { g.tasks[i], g.tasks[j] = g.tasks[j], g.tasks[i] })
		case 6, 7: // an Agents row appears, changes or goes
			l := genLabels[r.IntN(len(genLabels))]
			if g.labels[l] > 0 && r.IntN(3) == 0 {
				g.labels[l] = 0
			} else {
				g.labels[l] = g.n
			}
		case 8: // so does a chats row
			l := []string{"@我", "其他"}[r.IntN(2)]
			if g.chats[l] > 0 && r.IntN(2) == 0 {
				g.chats[l] = 0
			} else {
				g.chats[l] = g.n
			}
		case 9:
			g.kb, g.misc = g.kb+r.IntN(2), g.misc+r.IntN(2)
		case 10: // a section goes or comes back
			k := []string{"tasks", "agents", "chats", "kb", "followups", "plans"}[r.IntN(6)]
			g.gone[k] = !g.gone[k]
		case 11:
			g.omit, g.noID = r.IntN(4) == 0, r.IntN(4) == 0
		}
	}
	out := []string{"**这是主对话**：示例用户平时都在这里找你。", fmt.Sprintf("- 现在：2026-11-01 周日 15:%02d（UTC）", g.n%60), "- 在线的电脑：服务器（server）"}
	if !g.gone["agents"] {
		sec := fmt.Sprintf("- Agents：需要你 %d 个，完成未看 %d 个，工作中 %d 个（详情用 agents_list）", g.labels["需要你"]%3, g.labels["完成未看"]%3, g.n%4)
		for _, l := range genLabels {
			if g.labels[l] > 0 {
				sec += fmt.Sprintf("\n  - %s：示例 Agent %d（server，session_id=%08x）：第 %d 版；还在等", l, g.labels[l], g.labels[l], g.labels[l])
			}
		}
		out = append(out, sec)
	}
	if !g.gone["tasks"] {
		switch {
		case g.omit:
			out = append(out, fmt.Sprintf("%s%d 个，这份快照放不下，没列出来，要看用 todo_list", tasksHead, len(g.tasks)))
		case len(g.tasks) > 0:
			sec := tasksHead
			for i, id := range g.tasks {
				row := fmt.Sprintf("\n  - 示例任务：%s（第 %d 步）（%s，链接 http://hub.example.com/todos?id=%s）：在做；督办：正常：第 %d 版", id[5:], i%3, id, id, g.rev[id])
				if g.noID && i == 0 {
					row = fmt.Sprintf("\n  - 没有编号的任务：第 %d 版", g.rev[id])
				}
				sec += row
			}
			out = append(out, sec)
		}
	}
	if !g.gone["chats"] {
		if g.chats["@我"]+g.chats["其他"] == 0 {
			out = append(out, "- 飞书：没有未读（免打扰的不算）")
		} else {
			sec := fmt.Sprintf("- 飞书未读会话 %d 个（免打扰的不算；用 lark_chats / lark_messages 看）", 1+(g.chats["@我"]+g.chats["其他"])%5)
			for _, l := range []string{"@我", "其他"} {
				if g.chats[l] > 0 {
					sec += fmt.Sprintf("\n  - %s：示例群（%d 条）：第 %d 条预览", l, g.chats[l], g.chats[l])
				}
			}
			out = append(out, sec)
		}
	}
	if !g.gone["kb"] {
		out = append(out, fmt.Sprintf("- 知识库（kb_get 看详情）：\n  重点项目（知识库 projects/）：\n  - 示例项目 [P1 相关高] 第 %d 版（projects/a）\n  - 另一个项目 [P2 相关中] 没变（projects/b）", g.kb))
	}
	if !g.gone["plans"] {
		out = append(out, fmt.Sprintf("- 等用户点「开始」的计划（主对话里的卡片，用户点了才开工）：11-01 15:00 示例计划 %d", g.misc))
	}
	if !g.gone["followups"] {
		out = append(out, "- 已安排的跟进：没有")
	}
	return strings.Join(out, "\n")
}

// A conversation that was compacted, and a node that restarted, send the whole snapshot next, rows and all; in
// between, a changed row goes alone.
func TestTurnContextIsWholeAfterCompactionAndRestart(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	now := "- 现在：2026-11-01 周日 15:04（Asia/Shanghai）"
	first := snapshotOf(now, tasksOf(rowLogin, rowDocs, rowDeploy))
	changed := strings.Replace(rowLogin, "在跑测试", "测试过了", 1)
	second := snapshotOf(now, tasksOf(changed, rowDocs, rowDeploy))
	send := func(n *Node, snapshot string) string {
		block, commit := n.turnContext(id, contextAnswer{Text: snapshot})
		commit()
		return block
	}
	wholeBlock := func(snapshot string) string {
		return "<persona-context>\n" + fullIntro + "\n" + snapshot + "\n</persona-context>"
	}

	n := assistantNode(t)
	if block := send(n, first); block != wholeBlock(first) {
		t.Fatalf("a new conversation:\n%s", block)
	}
	if block, want := send(n, second), deltaBlock(now, tasksKey+rowsMark+"：", changed); block != want {
		t.Fatalf("a changed row:\n%s\nwant\n%s", block, want)
	}
	n.contextCompacted(id)
	if block := send(n, first); block != wholeBlock(first) {
		t.Fatalf("after a compaction:\n%s", block)
	}
	if block := send(assistantNode(t), second); block != wholeBlock(second) {
		t.Fatalf("after a node restart:\n%s", block)
	}
	// A message that did not go out (no commit) leaves the conversation where it was: the row is told again.
	if block, _ := n.turnContext(id, contextAnswer{Text: second}); !strings.Contains(block, changed) {
		t.Fatalf("an unsent block:\n%s", block)
	}
	if block, want := send(n, second), deltaBlock(now, tasksKey+rowsMark+"：", changed); block != want {
		t.Fatalf("the row after an unsent block:\n%s\nwant\n%s", block, want)
	}
}

// sectionDeltaBefore is contextDelta as it was before rows were told apart (#9078): a changed section whole, with
// the section keys of then. The measurement below compares against it.
func sectionDeltaBefore(seen map[string]string, snapshot string) (string, map[string]string) {
	key := func(line string) string {
		k, _, _ := strings.Cut(line, "：")
		k, _, _ = strings.Cut(k, "今天")
		return strings.TrimSpace(k)
	}
	next := map[string]string{}
	for k, v := range seen {
		next[k] = v
	}
	c := prompts.TurnContext{Full: seen == nil}
	for _, s := range snapshotSections(snapshot) {
		head, _, _ := strings.Cut(s.text, "\n")
		k := key(head)
		if seen == nil || k == timeSection || seen[k] != s.text {
			c.Sections = append(c.Sections, prompts.TurnSection{Text: s.text})
		}
		next[k] = s.text
	}
	return prompts.RenderTurnContext(c), next
}

// shapedSnapshots is a synthetic main conversation's snapshots, rendered by the real templates: tasks to-dos with
// an agent each, of which one says something new before every message, one more now and then; the working agents'
// plans move on every third message; every eighth a task ends and a new one starts, and an agent needs the user.
func shapedSnapshots(messages, tasks int) []string {
	say := []string{"读完了相关代码，在写实现", "实现写好了，在跑单元测试", "测试过了，在整理提交说明", "开了 PR，在等检查跑完", "检查过了，在看评审意见"}
	type task struct{ id, rev int }
	var open []task
	for i := range tasks {
		open = append(open, task{id: i + 1})
	}
	nextID := tasks + 1
	var out []string
	for m := range messages {
		if m > 0 {
			open[m%len(open)].rev++
			if m%4 == 0 {
				open[(m+3)%len(open)].rev++
			}
			if m%8 == 0 {
				open = append([]task{{id: nextID}}, open[:len(open)-1]...)
				nextID++
			}
		}
		s := prompts.Snapshot{Now: time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC).Add(time.Duration(m) * 7 * time.Minute), Zone: "UTC",
			Machines: []prompts.SnapshotMachine{{Name: "服务器", ID: "server", Online: true}}, OpenTodosLoaded: true, OpenTodosTotal: len(open)}
		for i, t := range open {
			id := fmt.Sprintf("todo_%016x", t.id)
			session := fmt.Sprintf("%08x", 0xa0000000+t.id)
			title := fmt.Sprintf("示例任务 %d：整理第 %d 个模块的接口和文档", t.id, t.id)
			s.Tasks = append(s.Tasks, prompts.SnapshotTask{ID: id, Title: title, State: "在做", Health: "正常", DoneWhen: 2, Machine: "server", Session: session,
				Link: "http://hub.example.com/todos?id=" + id, Last: say[t.rev%len(say)], Plan: &prompts.SnapshotAgentPlan{Done: t.rev % 6, Total: 6, Current: "第 " + fmt.Sprint(t.rev%6+1) + " 步"}})
			s.OpenTodos = append(s.OpenTodos, prompts.SnapshotOpenTodo{ID: id, Title: title})
			a := prompts.SnapshotAgent{Label: title, Machine: "server", Session: session, Link: "http://hub.example.com/s/server/" + session}
			switch {
			case i == 0 && m%8 >= 6:
				a.Line = "等你确认：先合并还是先补测试"
				s.Needs = append(s.Needs, a)
			case i%4 == 3:
				a.Line = "在等检查跑完"
				s.Waiting = append(s.Waiting, a)
			default:
				a.Plan = &prompts.SnapshotAgentPlan{Done: m / 3 % 6, Total: 6, Current: "第 " + fmt.Sprint(m/3%6+1) + " 步"}
				s.Working = append(s.Working, a)
			}
		}
		out = append(out, prompts.RenderSnapshot(s))
	}
	return out
}
