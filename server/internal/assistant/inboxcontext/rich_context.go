package inboxcontext

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	richPersonInfoLimit      = 400
	richProjectSummaryLimit  = 450
	richProjectMax           = 3
	richProjectLogLines      = 2
	richProjectLogLineLimit  = 180
	richCasualGroupProjLimit = 6
	richTaskMax              = 5
	richTaskDetailLimit      = 120
	richRecentDoneWindow     = 72 * time.Hour
	richHistoryWindowDays    = 14
	richHistoryReadBytes     = 16 << 10
	richExtraHistoryLimit    = 900
	richExtraHistoryMaxLines = 6
)

var (
	internalIDRe = regexp.MustCompile(`\b(?:todo_[a-zA-Z0-9_-]+|session_id=[a-zA-Z0-9_-]+|ix_[a-zA-Z0-9_-]+)\b`)
	// i18n-ignore: filters archived Chinese AI self-introduction lines in KB messages
	aiSelfIntroRe = regexp.MustCompile(`我是.{0,12}(?:AI\s*助手|人工智能|Agent)|借用.{0,12}飞书账号|等我本人看到再说|得我本人来|I am an AI assistant|as an AI assistant`)
	// i18n-ignore: parses KB archived message lines with ASCII or full-width colon
	kbMsgLineRe = regexp.MustCompile(`^- (\d{2}:\d{2}) ([^:：]+)[:：]\s*(.*)$`)
	// i18n-ignore: detects media-only placeholders in archived chat lines
	mediaPlaceholderRe = regexp.MustCompile(`^(?:\[(?:图片|表情|语音|视频|文件|卡片|image|sticker|audio|video|file|card|attachment)\]\s*)+$`)
)

// ItemSnapshot holds the immutable InboxItem slice needed to assemble local rich context
// without holding the inbox mutex.
type ItemSnapshot struct {
	id           string
	source       string
	kind         string
	title        string
	sender       string
	preview      string
	contextText  string
	chatID       string
	personID     string
	replyTo      string
	linkedTodoID string
	updatedAt    time.Time
}

// NewItemSnapshot creates an ItemSnapshot from raw item fields.
func NewItemSnapshot(
	id, source, kind, title, sender, preview, contextText, chatID, personID, replyTo, linkedTodoID string,
	updatedAt time.Time,
) ItemSnapshot {
	return ItemSnapshot{
		id:           strings.TrimSpace(id),
		source:       strings.TrimSpace(source),
		kind:         strings.TrimSpace(kind),
		title:        strings.TrimSpace(title),
		sender:       strings.TrimSpace(sender),
		preview:      strings.TrimSpace(preview),
		contextText:  contextText,
		chatID:       strings.TrimSpace(chatID),
		personID:     strings.TrimSpace(personID),
		replyTo:      strings.TrimSpace(replyTo),
		linkedTodoID: strings.TrimSpace(linkedTodoID),
		updatedAt:    updatedAt,
	}
}

// TaskInput holds a bounded, read-only view of one local to-do for rich context matching.
type TaskInput struct {
	id        string
	title     string
	state     string
	detail    string
	project   string
	open      bool
	personal  bool
	concern   bool
	doneAt    time.Time
	updatedAt time.Time
}

// NewTaskInput creates a TaskInput from raw to-do fields.
func NewTaskInput(
	id, title, state, detail, project string,
	open, personal, concern bool,
	doneAt, updatedAt time.Time,
) TaskInput {
	return TaskInput{
		id:        strings.TrimSpace(id),
		title:     strings.TrimSpace(title),
		state:     strings.TrimSpace(state),
		detail:    strings.TrimSpace(detail),
		project:   strings.TrimSpace(project),
		open:      open,
		personal:  personal,
		concern:   concern,
		doneAt:    doneAt,
		updatedAt: updatedAt,
	}
}

// ResolvePersonID resolves the KB person ID for an Inbox item sender, or "" when unknown.
func ResolvePersonID(source, larkSenderID, mailFromEmail string, tags []connector.Tag) string {
	src := strings.TrimSpace(source)
	if src != "" {
		for _, tag := range tags {
			if tag.Key == connector.TagSender && strings.TrimSpace(tag.Value) != "" {
				return kb.PersonID(src, strings.TrimSpace(tag.Value))
			}
		}
	}
	if id := strings.TrimSpace(larkSenderID); id != "" {
		return kb.PersonID("lark", id)
	}
	if email := strings.ToLower(strings.TrimSpace(mailFromEmail)); email != "" {
		return kb.PersonID("mail", email)
	}
	return ""
}

// StripInternalIDs removes internal task/session/interaction identifiers from prompt context text.
func StripInternalIDs(s string) string {
	cleaned := internalIDRe.ReplaceAllString(s, "")
	cleaned = strings.ReplaceAll(cleaned, "()", "")
	cleaned = strings.ReplaceAll(cleaned, "（）", "") // i18n-ignore: strips empty full-width parentheses left after internal ID removal
	return collapseSpaces(cleaned)
}

// BuildRichContext assembles bounded, privacy-filtered local context for the automatic Inbox
// AI twin's first turn. It strictly obeys visibility exclusions, never reads people/*/summary.md
// (which can contain private DM sections), never reads other chats, avoids duplicating summaries
// already rendered by existingKB, and returns nil when no substantive enrichment exists.
func BuildRichContext(
	e *kb.Engine,
	snap ItemSnapshot,
	existingKB *prompts.KBContext,
	tasks []TaskInput,
	owner, language string,
	loc *time.Location,
	now time.Time,
	visibilityExcluded bool,
	agentSentKeys map[string]bool,
) *prompts.InboxAgentRichContext {
	if visibilityExcluded {
		return nil
	}
	if loc == nil {
		loc = time.UTC
	}
	anchor := snap.updatedAt
	if anchor.IsZero() {
		anchor = now
	}

	queryText := strings.TrimSpace(strings.Join([]string{snap.title, snap.preview, snap.contextText}, "\n"))
	broad := isBroadWorkQuery(snap.title + "\n" + snap.preview)
	tokens := extractQueryTokens(snap.title + "\n" + snap.preview)

	rc := &prompts.InboxAgentRichContext{}

	var chat *kb.Chat
	var person *kb.Person
	selectedProjectSlugs := map[string]bool{}

	if e != nil && e.Store != nil {
		if snap.chatID != "" {
			if c, ok := e.Store.Chat(snap.chatID); ok {
				chat = c
			}
		}
		person = resolveSenderPerson(e.Store, snap, chat)
		if person != nil && person.Status != "ignored" && person.Status != "self" {
			if info := formatPersonMetadata(person); info != "" {
				rc.PersonName = strings.TrimSpace(person.Name)
				rc.PersonInfo = info
			}
		}

		projects, slugs := selectRichProjects(e.Store, chat, person, existingKB, queryText, tokens)
		rc.Projects = projects
		selectedProjectSlugs = slugs

		if chat != nil && chat.ID != "" {
			rc.ExtraHistory = extractSameChatHistory(e.Store, chat.ID, snap.contextText, tokens, owner, anchor, agentSentKeys)
		}
	}

	rc.Tasks = selectRichTasks(tasks, snap.linkedTodoID, selectedProjectSlugs, tokens, anchor, broad, language)

	if rc.PersonInfo == "" && len(rc.Projects) == 0 && len(rc.Tasks) == 0 && rc.ExtraHistory == "" {
		return nil
	}

	if !anchor.IsZero() {
		rc.Now = anchor.In(loc).Format("2006-01-02 15:04 MST")
	}
	if snap.sender != "" || snap.preview != "" {
		target := snap.sender
		if snap.preview != "" {
			preview := clipRunes(collapseSpaces(StripInternalIDs(snap.preview)), 200)
			if target != "" {
				target += ": " + preview
			} else {
				target = preview
			}
		}
		rc.ReplyTarget = target
	}
	rc.ReplyTo = snap.replyTo
	return rc
}

func resolveSenderPerson(store *kb.Store, snap ItemSnapshot, chat *kb.Chat) *kb.Person {
	if snap.personID != "" {
		if p, ok := store.Person(snap.personID); ok {
			return p
		}
	}
	if chat == nil || len(chat.People) == 0 {
		return nil
	}
	senderLower := strings.ToLower(strings.TrimSpace(snap.sender))
	var dmCandidate *kb.Person
	dmCount := 0
	for _, pid := range chat.People {
		p, ok := store.Person(pid)
		if !ok || p.Status == "ignored" || p.Status == "self" {
			continue
		}
		if senderLower != "" && strings.EqualFold(strings.TrimSpace(p.Name), senderLower) {
			return p
		}
		if chat.Kind == "dm" {
			dmCandidate = p
			dmCount++
		}
	}
	if chat.Kind == "dm" && dmCount == 1 {
		return dmCandidate
	}
	return nil
}

// formatPersonMetadata builds bounded sender metadata strictly from kb.Person structured
// fields (never reading people/*/summary.md, which may contain private DM sections).
func formatPersonMetadata(p *kb.Person) string {
	if p == nil {
		return ""
	}
	note := strings.TrimSpace(StripInternalIDs(p.Note))
	if note == "" {
		return ""
	}
	return clipRunes(note, richPersonInfoLimit)
}

func selectRichProjects(
	store *kb.Store,
	chat *kb.Chat,
	person *kb.Person,
	existingKB *prompts.KBContext,
	queryText string,
	tokens []string,
) ([]prompts.InboxAgentRichProject, map[string]bool) {
	existingNames := map[string]bool{}
	if existingKB != nil {
		for _, ep := range existingKB.Projects {
			if n := strings.ToLower(strings.TrimSpace(ep.Name)); n != "" {
				existingNames[n] = true
			}
		}
	}
	queryLower := strings.ToLower(queryText)

	type scored struct {
		proj     *kb.Project
		score    int
		existing bool
	}
	candidates := map[string]*scored{}
	addCandidate := func(slug string, bonus int) {
		p, ok := store.Project(slug)
		if !ok || p == nil || p.Status == "ignored" || p.Status == "merged" || p.MergedInto != "" {
			return
		}
		cur, exists := candidates[p.Slug]
		if !exists {
			cur = &scored{
				proj:     p,
				existing: existingNames[strings.ToLower(strings.TrimSpace(p.Name))],
			}
			candidates[p.Slug] = cur
		}
		cur.score += bonus
	}

	if chat != nil {
		casualGroup := chat.Kind == "group" && len(chat.Projects) > richCasualGroupProjLimit
		for _, slug := range chat.Projects {
			if p, ok := store.Project(slug); ok && p != nil {
				matched := projectMatchesQuery(p, queryLower, tokens)
				if casualGroup && !matched {
					continue
				}
				bonus := 4
				if matched {
					bonus += 6
				}
				addCandidate(slug, bonus)
			}
		}
	}
	if person != nil && person.Status != "ignored" && person.Status != "self" {
		for _, slug := range person.Projects {
			if p, ok := store.Project(slug); ok && p != nil && projectMatchesQuery(p, queryLower, tokens) {
				addCandidate(slug, 5)
			}
		}
	}
	for _, slug := range store.IDs(kb.KindProject) {
		if _, already := candidates[slug]; already {
			continue
		}
		if p, ok := store.Project(slug); ok && p != nil && projectMatchesQuery(p, queryLower, tokens) {
			addCandidate(slug, 6)
		}
	}

	list := make([]*scored, 0, len(candidates))
	for _, c := range candidates {
		if c.proj.Status == "active" {
			c.score++
		}
		list = append(list, c)
	}
	slices.SortFunc(list, func(a, b *scored) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		return cmp.Compare(a.proj.Slug, b.proj.Slug)
	})

	selectedSlugs := map[string]bool{}
	var out []prompts.InboxAgentRichProject
	for _, item := range list {
		selectedSlugs[item.proj.Slug] = true
		if len(out) >= richProjectMax {
			continue
		}
		recent := sanitizeProjectLogs(store.Log(item.proj.Slug, richProjectLogLines))
		var summary string
		if !item.existing {
			rawSum := strings.TrimSpace(store.Summary(kb.KindProject, item.proj.Slug))
			if rawSum == "" {
				rawSum = strings.TrimSpace(cmp.Or(item.proj.OneLine, item.proj.Goal))
			}
			if rawSum != "" {
				summary = clipLines(StripInternalIDs(rawSum), richProjectSummaryLimit)
			}
		}
		if summary == "" && len(recent) == 0 {
			continue
		}
		out = append(out, prompts.InboxAgentRichProject{
			Name:    strings.TrimSpace(item.proj.Name),
			Summary: summary,
			Recent:  recent,
		})
	}
	return out, selectedSlugs
}

func projectMatchesQuery(p *kb.Project, queryLower string, tokens []string) bool {
	if queryLower == "" {
		return false
	}
	terms := make([]string, 0, 2+len(p.Aliases)+len(p.Keywords))
	terms = append(terms, p.Name, p.Slug)
	terms = append(terms, p.Aliases...)
	terms = append(terms, p.Keywords...)
	for _, term := range terms {
		t := strings.ToLower(strings.TrimSpace(term))
		if utf8.RuneCountInString(t) < 2 {
			continue
		}
		if strings.Contains(queryLower, t) {
			return true
		}
	}
	nameLower := strings.ToLower(p.Name + " " + p.Slug)
	hits := 0
	for _, tok := range tokens {
		if strings.Contains(nameLower, tok) {
			hits++
		}
	}
	return hits >= 1 && len(tokens) > 0
}

func sanitizeProjectLogs(lines []string) []string {
	if len(lines) == 0 {
		return nil
	}
	var out []string
	for _, raw := range lines {
		line := strings.TrimSpace(StripInternalIDs(raw))
		if line == "" {
			continue
		}
		out = append(out, clipRunes(line, richProjectLogLineLimit))
	}
	return out
}

func selectRichTasks(
	tasks []TaskInput,
	linkedTodoID string,
	selectedProjectSlugs map[string]bool,
	tokens []string,
	anchor time.Time,
	broad bool,
	language string,
) []prompts.InboxAgentRichTask {
	if len(tasks) == 0 {
		return nil
	}
	type scoredTask struct {
		task  TaskInput
		score int
	}
	var candidates []scoredTask
	for _, t := range tasks {
		if t.personal || t.concern || t.title == "" {
			continue
		}
		if linkedTodoID != "" && t.id == linkedTodoID {
			continue
		}
		if !t.open {
			if t.doneAt.IsZero() || anchor.IsZero() || anchor.Sub(t.doneAt) > richRecentDoneWindow || t.doneAt.After(anchor.Add(5*time.Minute)) {
				continue
			}
		}

		score := 0
		if t.open {
			score += 2
		}
		if t.project != "" && selectedProjectSlugs[t.project] {
			score += 6
		}
		haystack := strings.ToLower(t.title + " " + t.detail)
		for _, tok := range tokens {
			if strings.Contains(haystack, tok) {
				score += 4
			}
		}

		minScore := 4
		if broad && t.open && len(selectedProjectSlugs) == 0 {
			minScore = 2
		}
		if score < minScore {
			continue
		}
		candidates = append(candidates, scoredTask{task: t, score: score})
	}

	slices.SortFunc(candidates, func(a, b scoredTask) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		if a.task.open != b.task.open {
			if a.task.open {
				return -1
			}
			return 1
		}
		if !a.task.updatedAt.Equal(b.task.updatedAt) {
			if a.task.updatedAt.After(b.task.updatedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.task.title, b.task.title)
	})

	if len(candidates) > richTaskMax {
		candidates = candidates[:richTaskMax]
	}
	out := make([]prompts.InboxAgentRichTask, 0, len(candidates))
	for _, c := range candidates {
		title := clipRunes(StripInternalIDs(c.task.title), 100)
		if title == "" {
			continue
		}
		state := c.task.state
		if state == "" {
			state = defaultTaskStateLabel(c.task.open, language)
		}
		detail := clipRunes(collapseSpaces(StripInternalIDs(c.task.detail)), richTaskDetailLimit)
		out = append(out, prompts.InboxAgentRichTask{
			Title:  title,
			State:  state,
			Detail: detail,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func defaultTaskStateLabel(open bool, language string) string {
	switch language {
	case "日本語": // i18n-ignore: matches prompts language selector for Japanese
		if open {
			return "進行中" // i18n-ignore: model prompt task state label matched to template language
		}
		return "直近完了" // i18n-ignore: model prompt task state label matched to template language
	case "":
		if open {
			return "进行中" // i18n-ignore: model prompt task state label matched to template language
		}
		return "近期完成" // i18n-ignore: model prompt task state label matched to template language
	default:
		if open {
			return "in progress"
		}
		return "recently completed"
	}
}

func extractSameChatHistory(
	store *kb.Store,
	chatID, itemContext string,
	tokens []string,
	owner string,
	anchor time.Time,
	agentSentKeys map[string]bool,
) string {
	if store == nil || chatID == "" || anchor.IsZero() {
		return ""
	}
	raw := store.Since(chatID, anchor.AddDate(0, 0, -richHistoryWindowDays), richHistoryReadBytes)
	if strings.TrimSpace(raw) == "" {
		return ""
	}

	existingNorm := normalizeForContains(itemContext)
	type histLine struct {
		day     string
		hhmm    string
		sender  string
		text    string
		score   int
		ordinal int
	}
	var parsed []histLine
	curDay := ""
	ordinal := 0
	for _, rawLine := range strings.Split(raw, "\n") {
		line := strings.TrimSpace(rawLine)
		if day, ok := strings.CutPrefix(line, "## "); ok {
			curDay = strings.TrimSpace(day)
			continue
		}
		m := kbMsgLineRe.FindStringSubmatch(line)
		if len(m) != 4 {
			continue
		}
		hhmm, sender, body := m[1], strings.TrimSpace(m[2]), strings.TrimSpace(m[3])
		if body == "" || mediaPlaceholderRe.MatchString(body) || aiSelfIntroRe.MatchString(body) {
			continue
		}
		if len(agentSentKeys) > 0 && agentSentKeys[normalizeForContains(body)] {
			continue
		}
		bodyNorm := normalizeForContains(body)
		if bodyNorm != "" && len(bodyNorm) >= 6 && strings.Contains(existingNorm, bodyNorm) {
			continue
		}
		cleanBody := clipRunes(collapseSpaces(StripInternalIDs(body)), 160)
		if cleanBody == "" {
			continue
		}
		score := 1
		bodyLower := strings.ToLower(cleanBody)
		for _, tok := range tokens {
			if strings.Contains(bodyLower, tok) {
				score += 3
			}
		}
		if owner != "" && strings.EqualFold(sender, owner) {
			score++
		}
		parsed = append(parsed, histLine{
			day:     curDay,
			hhmm:    hhmm,
			sender:  sender,
			text:    cleanBody,
			score:   score,
			ordinal: ordinal,
		})
		ordinal++
	}
	if len(parsed) == 0 {
		return ""
	}

	// Select top richExtraHistoryMaxLines: prioritize token-matched lines, then newest lines.
	selected := make([]histLine, 0, min(len(parsed), richExtraHistoryMaxLines))
	used := map[int]bool{}
	if len(tokens) > 0 {
		byScore := append([]histLine(nil), parsed...)
		slices.SortFunc(byScore, func(a, b histLine) int {
			if c := cmp.Compare(b.score, a.score); c != 0 {
				return c
			}
			return cmp.Compare(b.ordinal, a.ordinal)
		})
		for _, h := range byScore {
			if h.score <= 1 || len(selected) >= richExtraHistoryMaxLines {
				break
			}
			selected = append(selected, h)
			used[h.ordinal] = true
		}
	}
	for i := len(parsed) - 1; i >= 0 && len(selected) < richExtraHistoryMaxLines; i-- {
		if !used[parsed[i].ordinal] {
			selected = append(selected, parsed[i])
			used[parsed[i].ordinal] = true
		}
	}
	slices.SortFunc(selected, func(a, b histLine) int { return cmp.Compare(a.ordinal, b.ordinal) })

	var b strings.Builder
	for _, h := range selected {
		var entry string
		if h.day != "" {
			entry = h.day + " " + h.hhmm + " " + h.sender + ": " + h.text
		} else {
			entry = h.hhmm + " " + h.sender + ": " + h.text
		}
		if b.Len() > 0 && utf8.RuneCountInString(b.String())+1+utf8.RuneCountInString(entry) > richExtraHistoryLimit {
			break
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(entry)
	}
	return b.String()
}

func isBroadWorkQuery(s string) bool {
	lower := strings.ToLower(s)
	for _, cue := range []string{
		"progress", "status", "update", "weekly", "sync", "roadmap", "todo", "tasks",
		"进展", "进度", "同步", "周报", "待办", "近况", "排期", "汇总", // i18n-ignore: matches broad status/progress query cues in Chinese
		"進捗", "状況", "共有", "週報", "タスク", // i18n-ignore: matches broad status/progress query cues in Japanese
	} {
		if strings.Contains(lower, cue) {
			return true
		}
	}
	return false
}

func extractQueryTokens(s string) []string {
	lower := strings.ToLower(s)
	seen := map[string]bool{}
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) == 0 {
			return
		}
		tok := string(cur)
		cur = cur[:0]
		isCJK := false
		for _, r := range tok {
			if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
				isCJK = true
				break
			}
		}
		minLen := 3
		if isCJK {
			minLen = 2
		}
		if utf8.RuneCountInString(tok) < minLen || isStopToken(tok) || seen[tok] {
			return
		}
		seen[tok] = true
		out = append(out, tok)
	}
	for _, r := range lower {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' {
			cur = append(cur, r)
		} else {
			flush()
		}
	}
	flush()
	if len(out) > 16 {
		out = out[:16]
	}
	return out
}

func isStopToken(tok string) bool {
	switch tok {
	case "the", "and", "for", "with", "that", "this", "from", "have", "please", "thanks", "hello", "check", "about", "what", "when", "can", "you",
		"你好", "谢谢", "请问", "帮忙", "麻烦", "一下", "我们", "今天", "明天", "这个", "那个": // i18n-ignore: CJK stop words excluded from query token matching
		return true
	}
	return false
}

func normalizeForContains(s string) string {
	return strings.ToLower(collapseSpaces(s))
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func clipLines(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var out []string
	used := 0
	for _, raw := range strings.Split(s, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		n := utf8.RuneCountInString(line)
		if used > 0 && used+1+n > maxRunes {
			break
		}
		if used == 0 && n > maxRunes {
			return clipRunes(line, maxRunes)
		}
		out = append(out, line)
		if used > 0 {
			used++
		}
		used += n
	}
	return strings.Join(out, "\n")
}
