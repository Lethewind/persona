// Snapshot context delta rules: the <persona-context> block's section
// classification, row/inline deltas and whole-vs-delta decision. The node root
// owns live snapshot production and per-conversation delivery state; this leaf
// holds the node-free rules so white-box suites run without a *Node.
//
//persona:layer application
package assistant

import (
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
)

// SectionRows splits a section heading from its indented rows; lines indented
// deeper than the first row belong to that row. Moved verbatim from the node
// root's nodekit helper so the rule leaf has no node import.
func sectionRowsCore(text string) (head string, rows []string) {
	head, rest, _ := strings.Cut(text, "\n")
	indent := -1
	for line := range strings.SplitSeq(rest, "\n") {
		if line == "" {
			continue
		}
		n := len(line) - len(strings.TrimLeft(line, " \t"))
		if indent < 0 {
			indent = n
		}
		if n > indent && len(rows) > 0 {
			rows[len(rows)-1] += "\n" + line
			continue
		}
		rows = append(rows, line)
	}
	return head, rows
}

// RowIDs returns each row's id, ok when every row has a unique id a list of
// ids can hold ("；" separates them).
func rowIDsCore(rows []string, id func(string) string) (ids []string, ok bool) {
	taken := make(map[string]bool, len(rows))
	for _, r := range rows {
		k := id(r)
		if k == "" || taken[k] || strings.Contains(k, "；") {
			return nil, false
		}
		taken[k] = true
		ids = append(ids, k)
	}
	return ids, true
}

// MemoryRowID recognizes the stable provider ID prefix of a memory row.
func memoryRowID(row string) string {
	body, ok := strings.CutPrefix(row, "  - [")
	id, text, end := strings.Cut(body, "] ")
	if !ok || !end || id == "" || text == "" || strings.ContainsAny(id, " []\t\r\n") {
		return ""
	}
	return id
}

// snapshotSection is one top-level line of the snapshot with the indented lines under it; key is what it is about
// (the "- Lark calendar" part of "- Lark calendar today next: ..." or "- Lark calendar: ...", in Chinese).
type snapshotSection struct {
	Key  string
	Text string
}

// SnapshotSection is the exported alias of the section carrier; the carrier
// stays unexported so the application package adds no exported record count.
type SnapshotSection = snapshotSection

func snapshotSections(text string) []snapshotSection {
	var out []snapshotSection
	for line := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) && len(out) > 0 {
			out[len(out)-1].Text += "\n" + line
			continue
		}
		out = append(out, snapshotSection{Key: sectionKey(line), Text: line})
	}
	// Two sections about the same thing stay two: the later one is told apart by its place.
	count := map[string]int{}
	for i, s := range out {
		if count[s.Key]++; count[s.Key] > 1 {
			out[i].Key = s.Key + " #" + strconv.Itoa(count[s.Key])
		}
	}
	return out
}

// sectionCount is a count a heading ends with (" 3 个", three of them, in "- Lark unread chats 3": in Chinese).
var sectionCount = lazyre.New(` \d+ 个$`)

// sectionKey is a line's subject: up to the first full-width colon or parenthesis, cut before the word "today" and
// without a count at its end, so a section is the same one whatever it says: "Lark calendar today next:" and "Lark
// calendar: no more meetings today", "Following (3):" and "Following: nothing", "Lark unread chats 3 (…)" and
// "Lark unread chats 4 (…)" (all in Chinese).
func sectionKey(line string) string {
	if head, _, ok := strings.Cut(line, ": "); ok && (head == "- Projects" || head == "- Space activity") {
		return head
	}
	if strings.HasPrefix(line, "- Memory (") {
		return "- Memory"
	}
	if strings.HasPrefix(line, englishTopicsSection+" (") {
		return englishTopicsSection
	}
	if strings.HasPrefix(line, englishLeaderDecisionsSection+" (") {
		return englishLeaderDecisionsSection
	}
	if strings.HasPrefix(line, quotaSection+" (") { // its header note may change wording; the subject does not
		return quotaSection
	}
	k, _, _ := strings.Cut(line, "：")
	k, _, _ = strings.Cut(k, "（")
	k, _, _ = strings.Cut(k, "今天")
	return sectionCount.ReplaceAllString(strings.TrimSpace(k), "")
}

const (
	timeSection                    = "- 现在"
	knowledgeSection               = "- 知识库"
	chineseTopicsSection           = "- 当前对话议题"
	englishTopicsSection           = "- Conversation topics"
	japaneseTopicsSection          = "- この会話のトピック"
	chineseLeaderDecisionsSection  = "- 本方向与全局的用户决定"
	englishLeaderDecisionsSection  = "- Active user decisions for this direction and global scope"
	japaneseLeaderDecisionsSection = "- この方向および共通のユーザー決定"
	quotaSection                   = "- Model allowances" // prompts/assistant/snapshot.md, #34143
	// listMark starts the snapshot's own sections; the lines before them say what the conversation is.
	listMark = "- "
)

// rowIDs identifies rows by their to-do ID, label, knowledge path, rendered topic text, or rendered decision text.
// TestSnapshotRowIDs exercises the templates that produce the section keys and rows.
var rowIDs = map[string]func(row string) string{
	"- 记忆":                         memoryRowID,
	"- Memory":                     memoryRowID,
	"- 記憶":                         memoryRowID,
	"- Agents":                     rowLabel,
	"- 优先显示的开放任务详情":                rowTodo,
	"- 这个对话派出或督办的任务":               rowTodo,
	"- 飞书未读会话":                     rowLabel,
	knowledgeSection:               rowKnowledge,
	chineseTopicsSection:           rowTopic,
	englishTopicsSection:           rowTopic,
	japaneseTopicsSection:          rowTopic,
	chineseLeaderDecisionsSection:  rowDecision,
	englishLeaderDecisionsSection:  rowDecision,
	japaneseLeaderDecisionsSection: rowDecision,
}

// rowTodoID reads the task ID after its title. The source conversation can contain its own full-width parentheses.
var rowTodoID = lazyre.New(`（(todo_[0-9A-Za-z_]+)(?:，链接 [^）\r\n]*)?(?:，来源对话：[^\r\n]*)?）：`)

func rowTodo(row string) string {
	row, _, _ = strings.Cut(row, "\n")
	if m := rowTodoID.FindStringSubmatch(row); m != nil {
		return m[1]
	}
	return ""
}

// rowLabel is the label a row starts with: "- Needs you: ..." is "Needs you", "- Done (24 hours): ..." is "Done".
func rowLabel(row string) string {
	label, ok := strings.CutPrefix(strings.TrimSpace(row), listMark)
	if !ok || !strings.Contains(label, "：") {
		return ""
	}
	label, _, _ = strings.Cut(label, "：")
	label, _, _ = strings.Cut(label, "（")
	return strings.TrimSpace(label)
}

var (
	knowledgeGroup = lazyre.New(`^  [^ -][^\r\n]*[（(][^()（）\r\n]+ ([a-z][a-z0-9_-]*)/[）)][：:]$`)
	knowledgePath  = lazyre.New(`^  - .+（([a-z][a-z0-9_-]*/[^()（）\s；]+)）$`)
	topicLine      = lazyre.New(`^\[(待处理|已交出|已了结|Needs action|Handed off|Resolved|対応が必要|引き継ぎ済み|解決済み)\] .+$`)
	topicTrailer   = lazyre.New(`^(（另有 [1-9][0-9]* 项未列出）|\(\+[1-9][0-9]* more omitted\)|（ほか [1-9][0-9]* 件省略）)$`)
)

// rowKnowledge reads an entity path from a row paired with its group heading. A mismatched group or malformed
// entity line has no ID.
func rowKnowledge(row string) string {
	group, line, _ := strings.Cut(row, "\n")
	kind := knowledgeGroup.FindStringSubmatch(group)
	path := knowledgePath.FindStringSubmatch(line)
	if kind == nil || path == nil || !strings.HasPrefix(path[1], kind[1]+"/") {
		return ""
	}
	return path[1]
}

const topicTrailerID = "omitted topics"

// rowTopic uses the complete rendered row because titles and details have no unambiguous boundary or visible ID.
// The optional count has its own identity so a new count replaces the old one.
func rowTopic(row string) string {
	line, ok := strings.CutPrefix(row, "  - ")
	if !ok {
		return ""
	}
	if topicTrailer.MatchString(line) {
		return topicTrailerID
	}
	_, body, _ := strings.Cut(line, "] ")
	if topicLine.MatchString(line) && strings.TrimSpace(body) != "" {
		return line
	}
	return ""
}

// rowDecision identifies each rendered user-decision row by its text so single-decision updates emit row-level deltas.
func rowDecision(row string) string {
	line, ok := strings.CutPrefix(row, "  - ")
	if !ok || strings.TrimSpace(line) == "" {
		return ""
	}
	return line
}

func isTopicsSection(key string) bool {
	return key == chineseTopicsSection || key == englishTopicsSection || key == japaneseTopicsSection
}

func isLeaderDecisionsSection(key string) bool {
	return key == chineseLeaderDecisionsSection || key == englishLeaderDecisionsSection || key == japaneseLeaderDecisionsSection
}

func sectionRows(text string) (string, []string) { return sectionRowsCore(text) }

// snapshotRowIDs pairs knowledge items with their group headings and validates the shape of knowledge and topic
// sections. Omitted sections, empty groups and incomplete or ambiguous lists must be sent whole.
func snapshotRowIDs(key, text string) (head string, rows, ids []string, ok bool) {
	id := rowIDs[key]
	if id == nil {
		return "", nil, nil, false
	}
	head, rows = sectionRows(text)
	if key == KnowledgeSection {
		if !strings.HasSuffix(head, "：") {
			return "", nil, nil, false
		}
		var grouped []string
		group := ""
		emptyGroup := false
		for _, row := range rows {
			if strings.HasPrefix(row, "  - ") {
				if group == "" {
					return "", nil, nil, false
				}
				grouped = append(grouped, group+"\n"+row)
				emptyGroup = false
				continue
			}
			if emptyGroup || !knowledgeGroup.MatchString(row) {
				return "", nil, nil, false
			}
			group = row
			emptyGroup = true
		}
		if len(grouped) == 0 || emptyGroup {
			return "", nil, nil, false
		}
		rows = grouped
	}
	ids, ok = rowIDsCore(rows, id)
	if ok && isTopicsSection(key) {
		trailer := slices.Index(ids, topicTrailerID)
		ok = len(rows) > 0 && (trailer == -1 || trailer > 0 && trailer == len(rows)-1)
	}
	return head, rows, ids, ok
}

// rowDelta is what changed in section key between the text a conversation has (old) and the snapshot's (text), row
// by row: the rows that are new or changed, the ids of those that are gone, and the rows' order when the reader
// could not tell it (prompts.TurnSection). ok is false when the section is not one to tell by rows: no rowIDs for
// it, or a row on either side without an id of its own.
func rowDelta(key, old, text string) (delta prompts.TurnSection, ok bool) {
	oldHead, oldRows, oldIDs, oldOK := snapshotRowIDs(key, old)
	head, rows, ids, newOK := snapshotRowIDs(key, text)
	if !oldOK || !newOK {
		return delta, false
	}
	delta = prompts.TurnSection{Partial: true, Name: key}
	if head != oldHead {
		delta.Text = head
	}
	had := make(map[string]string, len(oldRows))
	for i, k := range oldIDs {
		had[k] = oldRows[i]
	}
	has := make(map[string]bool, len(rows))
	var added []string
	lastGroup := ""
	for i, k := range ids {
		has[k] = true
		before, known := had[k]
		if !known {
			added = append(added, k)
		}
		if !known || before != rows[i] {
			row := rows[i]
			if key == KnowledgeSection {
				group, line, _ := strings.Cut(row, "\n")
				if group != lastGroup {
					delta.Rows = append(delta.Rows, group)
					lastGroup = group
				}
				row = line
			}
			delta.Rows = append(delta.Rows, row)
		}
	}
	var kept []string // the order the reader has without being told: the rows it knew, then the new ones
	for i, k := range oldIDs {
		if has[k] {
			kept = append(kept, k)
		} else {
			if k == topicTrailerID {
				k = strings.TrimPrefix(oldRows[i], "  - ")
			}
			delta.Removed = append(delta.Removed, k)
		}
	}
	// These summaries are ranked again on each snapshot. Their rows communicate the relevant paths, statuses, and decisions.
	changed := delta.Text != "" || len(delta.Rows) != 0 || len(delta.Removed) != 0
	if changed && key != KnowledgeSection && !isTopicsSection(key) && !isLeaderDecisionsSection(key) && !slices.Equal(append(kept, added...), ids) {
		delta.Order = ids
	}
	return delta, true
}

// inlineIDs are the sections whose items share the heading's line, joined by "；", each starting with an id of its
// own: the open to-do index ("todo_1「title」（link）；todo_2…", or only the ids when the snapshot is short of room).
// With 60 open to-dos it is hundreds of characters, and it changed on most messages (a title, a flag, the snapshot
// switching between ids only and ids with titles): it was told again whole each time. Of these only the items that
// came or went are told (inlineDelta); the count of all of them is a section of its own ("- 开放待办：共 N 件").
const openTodoIndexKey = "- 开放待办索引"

var inlineIDs = map[string]func(item string) string{
	openTodoIndexKey: inlineTodo,
}

// inlineTodoID is the id an index item starts with.
var inlineTodoID = lazyre.New(`^todo_[0-9A-Za-z_]+`)

func inlineTodo(item string) string { return inlineTodoID.FindString(item) }

// inlineItems are a one-line section's heading (up to its first "："), its items by id, their ids in order, and the
// text after them with no id (the index's "其余用 todo_list 查"). ok is false when an item between them has no id, or
// an id comes twice: a title holding "；" splits an item, and then the section is told whole.
func inlineItems(text string, id func(string) string) (head string, items map[string]string, ids []string, ok bool) {
	head, rest, found := strings.Cut(text, "：")
	if !found || strings.Contains(text, "\n") {
		return "", nil, nil, false
	}
	items = map[string]string{}
	parts := strings.Split(rest, "；")
	for i, p := range parts {
		k := id(p)
		if k == "" {
			if i == len(parts)-1 && i > 0 {
				break // the trailer
			}
			return "", nil, nil, false
		}
		if _, dup := items[k]; dup {
			return "", nil, nil, false
		}
		items[k] = p
		ids = append(ids, k)
	}
	return head, items, ids, true
}

// inlineDelta is what changed in a one-line section of items with ids (inlineIDs) between old and text: the items that
// are new, and while both are rendered the same way (the same heading) the ones whose text changed, with the ids of
// those gone. Which order they are in is not told: the index has none worth a list of every id. skip: nothing came,
// went or changed but the way it is rendered, which the conversation need not hear again. ok is false when either
// side cannot be read by its items.
func inlineDelta(key, old, text string) (delta prompts.TurnSection, skip, ok bool) {
	id := inlineIDs[key]
	if id == nil {
		return delta, false, false
	}
	oldHead, had, oldIDs, oldOK := inlineItems(old, id)
	head, has, ids, newOK := inlineItems(text, id)
	if !oldOK || !newOK {
		return delta, false, false
	}
	delta = prompts.TurnSection{Partial: true, Name: key}
	for _, k := range ids {
		if before, known := had[k]; !known || oldHead == head && before != has[k] {
			delta.Rows = append(delta.Rows, "  - "+has[k])
		}
	}
	for _, k := range oldIDs {
		if _, still := has[k]; !still {
			delta.Removed = append(delta.Removed, k)
		}
	}
	return delta, len(delta.Rows) == 0 && len(delta.Removed) == 0, true
}

// changedSection is how section s goes to a conversation that has old of it: by rows where that is shorter (the
// two are rendered to compare), else whole, which replaces all the conversation had of it. skip: it need not go at all
// (for example, when only a digest's ranking changed).
func changedSection(s SnapshotSection, old string) (section prompts.TurnSection, skip bool) {
	whole := prompts.TurnSection{Text: s.Text}
	delta, skip, ok := inlineDelta(s.Key, old, s.Text)
	if !ok {
		delta, ok = rowDelta(s.Key, old, s.Text)
		skip = delta.Text == "" && len(delta.Rows) == 0 && len(delta.Removed) == 0
	}
	if ok && (skip || turnSectionLen(delta) < turnSectionLen(whole)) {
		return delta, skip
	}
	return whole, false
}

func turnSectionLen(s prompts.TurnSection) int {
	return len(prompts.RenderTurnContext(prompts.TurnContext{Sections: []prompts.TurnSection{s}}))
}

// contextDelta is the block for a message and what the conversation will have seen once it is sent. A full block
// starts over, except that the open to-do index is omitted without a baseline and otherwise goes through inlineDelta:
// its count and todo_list guidance are already a section of their own. Other sections are sent whole; a block of
// changes keeps the existing row and inline deltas, the time always, and the names of sections that are gone.
func contextDelta(seen map[string]string, snapshot string) (string, map[string]string) {
	return contextDeltaMode(seen, seen == nil, snapshot)
}

// contextDeltaMode is contextDelta with full stated separately: after a compaction seen can hold only the last open
// to-do index, kept as a comparison baseline even though the model no longer has the old blocks. next always retains
// the raw index so a later block of changes can still be compared with it.
func contextDeltaMode(seen map[string]string, full bool, snapshot string) (string, map[string]string) {
	sections := snapshotSections(snapshot)
	if len(sections) == 0 {
		return "", seen
	}
	next := make(map[string]string, len(sections))
	c := prompts.TurnContext{Full: full}
	for _, s := range sections {
		old, known := seen[s.Key]
		switch {
		case full && inlineIDs[s.Key] != nil:
			// A restart has no baseline: do not call every current item new. With one, only actual changes go out.
			if known && old != s.Text {
				if delta, skip, ok := inlineDelta(s.Key, old, s.Text); ok && !skip {
					c.Sections = append(c.Sections, delta)
				}
			}
		case full || !known:
			c.Sections = append(c.Sections, prompts.TurnSection{Text: s.Text})
		case old != s.Text:
			if section, skip := changedSection(s, old); !skip {
				c.Sections = append(c.Sections, section)
			} else if rowIDs[s.Key] != nil {
				// A silent rerank leaves the reader in the previous order. Compare the next real edit against that order.
				s.Text = old
			}
		case s.Key == TimeSection:
			c.Sections = append(c.Sections, prompts.TurnSection{Text: s.Text})
		}
		next[s.Key] = s.Text
	}
	if !full {
		for k, v := range seen {
			if _, still := next[k]; still {
				continue
			}
			if name, listed := strings.CutPrefix(k, ListMark); listed {
				c.Gone = append(c.Gone, name)
			} else {
				next[k] = v
			}
		}
	}
	slices.Sort(c.Gone)
	return prompts.RenderTurnContext(c), next
}

// ContextDeltaMode is the exported entry point for the node root's
// turnContext delivery state: full states a restart/compaction baseline,
// otherwise seen is the conversation's last delivered section map.
func ContextDeltaMode(seen map[string]string, full bool, snapshot string) (string, map[string]string) {
	return contextDeltaMode(seen, full, snapshot)
}

// SectionKey is the exported subject classifier.
func SectionKey(line string) string { return sectionKey(line) }

// SectionRowsText is the exported heading/rows splitter.
func SectionRowsText(text string) (string, []string) { return sectionRows(text) }

// SnapshotRowIDs is the exported row-id pairing/validation rule.
func SnapshotRowIDs(key, text string) (head string, rows, ids []string, ok bool) {
	return snapshotRowIDs(key, text)
}

// InlineItems is the exported one-line section item parser.
func InlineItems(text string, id func(string) string) (head string, items map[string]string, ids []string, ok bool) {
	return inlineItems(text, id)
}

// InlineID returns the item-id function for a one-line section key.
func InlineID(key string) func(string) string { return inlineIDs[key] }

// RowID returns the row-id function for a section key.
func RowID(key string) func(string) string { return rowIDs[key] }

// OpenTodoIndexKey is the one-line open-to-do index section key.
const OpenTodoIndexKey = openTodoIndexKey

// ListMark starts the snapshot's own sections.
const ListMark = listMark

// TimeSection is the always-present clock section key.
const TimeSection = timeSection

// QuotaSection is the model allowance section key.
const QuotaSection = quotaSection

// ChineseLeaderDecisionsSection is the zh-Hans decisions section key.
const ChineseLeaderDecisionsSection = chineseLeaderDecisionsSection

// EnglishLeaderDecisionsSection is the English decisions section key.
const EnglishLeaderDecisionsSection = englishLeaderDecisionsSection

// JapaneseLeaderDecisionsSection is the Japanese decisions section key.
const JapaneseLeaderDecisionsSection = japaneseLeaderDecisionsSection

// ChineseTopicsSection is the zh-Hans topics section key.
const ChineseTopicsSection = chineseTopicsSection

// EnglishTopicsSection is the English topics section key.
const EnglishTopicsSection = englishTopicsSection

// JapaneseTopicsSection is the Japanese topics section key.
const JapaneseTopicsSection = japaneseTopicsSection

// KnowledgeSection is the knowledge base section key.
const KnowledgeSection = knowledgeSection

// SnapshotSections splits a snapshot into its top-level sections.
func SnapshotSections(text string) []SnapshotSection { return snapshotSections(text) }

// ContextDelta is the nil-baseline entry point: a full block starts over.
func ContextDelta(seen map[string]string, snapshot string) (string, map[string]string) {
	return contextDelta(seen, snapshot)
}

// InlineTodo reads the to-do id an inline index item starts with.
func InlineTodo(item string) string { return inlineTodo(item) }

// RowIDMap exposes the section-key to row-id classifier table to the node root
// shim and its white-box reader.
func RowIDMap() map[string]func(row string) string { return rowIDs }

// TopicTrailerID is the synthetic identity of the omitted-topics trailer row.
const TopicTrailerID = topicTrailerID
