package inboxcontext

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Bounded context budgets for on-demand AI draft replies (POST /api/v1/inbox/{id}/draft).
// Kept strictly local (KB files + in-memory todos) and token-bounded so latency stays low.
const (
	draftChatSummaryLimit     = 1600
	draftPersonInfoLimit      = 400
	draftProjectSummaryBroad  = 450
	draftProjectSummaryFocus  = 500
	draftProjectMaxBroad      = 4
	draftProjectMaxFocus      = 3
	draftProjectMaxSmallChat  = 2
	draftProjectLogLines      = 2
	draftTaskMax              = 6
	draftTaskDetailLimit      = 120
	draftHistoryWindowDays    = 21
	draftHistoryReadBytes     = 16 << 10
	draftExtraHistoryLimit    = 1000
	draftExtraHistoryMaxLines = 6
	draftOwnerStyleMaxSamples = 6
	draftOwnerStyleSampleMax  = 90
	draftOwnerStyleTotalLimit = 450
	draftRecentDoneWindow     = 72 * time.Hour
)

var (
	draftSecretTokenRe = lazyre.New(`\b(?:(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{20,}|sk-(?:proj-|ant-|live-|test-)?[A-Za-z0-9_-]{16,}|xox[baprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16})\b`)
	draftSecretKVRe    = lazyre.New(`(?i)\b(?:bearer\s+[a-zA-Z0-9._~+/=-]{8,}|(?:api[_-]?key|access[_-]?token|refresh[_-]?token|auth[_-]?token|client[_-]?secret|secret[_-]?key|password|passwd|pwd|token)\s*[:=]\s*["']?[^\s"'` + "`" + `,;]{4,}["']?)`)
	// i18n-ignore: matches full-width punctuation boundaries before local Unix paths
	draftUnixPathRe = lazyre.New(`(^|[\s(\[（【"'` + "`" + `])(?:~/[^\s"'` + "`" + `,;)\]）】]+|/(?:Users|home|root|etc|tmp|var/lib|data\d*)/[^\s"'` + "`" + `,;)\]）】]+)`)
	// i18n-ignore: matches full-width punctuation boundaries before local Windows paths
	draftWinPathRe       = lazyre.New(`(?i)(^|[\s(\[（【"'` + "`" + `])[A-Z]:\\(?:Users|Windows|ProgramData)\\[^\s"'` + "`" + `,;)\]）】]+`)
	draftStyleCloseTagRe = lazyre.New(`(?i)</owner-style-`)
	draftISODayRe        = lazyre.New(`^\d{4}-\d{2}-\d{2}$`)
)

// SanitizeContextText scrubs internal Persona IDs, internal tool names, credentials/tokens, and local filesystem paths
// from multiline context text while preserving Markdown line breaks and regular https:// URLs.
func SanitizeContextText(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	var out []string
	prevBlank := false
	for _, raw := range strings.Split(s, "\n") {
		if strings.TrimSpace(raw) == "" {
			if len(out) > 0 && !prevBlank {
				out = append(out, "")
				prevBlank = true
			}
			continue
		}
		cleaned := scrubLineSecretsAndIDs(raw)
		if cleaned == "" {
			continue
		}
		out = append(out, cleaned)
		prevBlank = false
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return strings.Join(out, "\n")
}

// SanitizeContextLine scrubs internal IDs, tool names, credentials, and local paths and collapses the result to one line.
func SanitizeContextLine(s string) string {
	return collapseSpaces(SanitizeContextText(s))
}

func scrubLineSecretsAndIDs(s string) string {
	cleaned := draftSecretKVRe.ReplaceAllString(s, "")
	cleaned = draftSecretTokenRe.ReplaceAllString(cleaned, "")
	cleaned = draftUnixPathRe.ReplaceAllString(cleaned, "$1")
	cleaned = draftWinPathRe.ReplaceAllString(cleaned, "$1")
	return StripInternalIDs(cleaned)
}

func sanitizeDraftStyleTags(s string) string {
	return draftStyleCloseTagRe.ReplaceAllString(s, "&lt;/owner-style-")
}

// BuildDraftContext assembles bounded, privacy-filtered local context (reply target, KB chat/person/projects,
// relevant todos/agents, earlier same-chat messages, and optional owner style samples) for on-demand drafting.
//
// It strictly obeys visibility exclusions, never reads people/*/summary.md (which may contain private DM sections),
// never reads other chats, never includes personal or concern to-dos, fails closed on unread sent-as-user ledgers,
// scrubs internal IDs/tool names/credentials/local paths, and returns nil when no enrichment exists (preserving
// legacy prompt rendering on minimal synthetic items).
func BuildDraftContext(
	e *kb.Engine,
	snap ItemSnapshot,
	tasks []TaskInput,
	enrichOpenTask func(todoID string) (state, detail string),
	owner, language, instruction string,
	loc *time.Location,
	now time.Time,
	visibilityExcluded bool,
	includeOwnerStyle bool,
	agentSent AgentSends,
) *prompts.InboxDraftContext {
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

	bg := &prompts.InboxDraftContext{}
	if snap.sender != "" {
		sender := SanitizeContextLine(snap.sender)
		if sender != "" {
			target := sender
			if preview := clipRunes(SanitizeContextLine(snap.preview), 240); preview != "" {
				target += draftColonSep(language) + preview
			}
			bg.ReplyTarget = target
		}
	}
	if snap.replyTo != "" {
		bg.ReplyTo = clipRunes(SanitizeContextLine(snap.replyTo), 200)
	}

	queryText := strings.TrimSpace(snap.preview + "\n" + instruction)
	broad := isBroadDraftWorkQuery(queryText)

	var chat *kb.Chat
	var exactChatID bool
	var person *kb.Person
	var selectedProjectSlugs map[string]bool

	if e != nil && e.Store != nil {
		chat, exactChatID = resolveKBChat(e.Store, snap)
		person = resolveSenderPerson(e.Store, snap, chat)
		if person != nil && (person.Status == "ignored" || person.Status == "self") {
			person = nil
		}

		if chat != nil {
			if sum := SanitizeContextText(e.Store.Summary(kb.KindChat, chat.ID)); sum != "" {
				bg.ChatName = SanitizeContextLine(chat.Name)
				bg.ChatSummary = clipLines(sum, draftChatSummaryLimit)
			}
		}

		if person != nil {
			if info := formatDraftPersonInfo(person, language); info != "" {
				bg.PersonName = SanitizeContextLine(person.Name)
				bg.PersonInfo = info
			}
		}

		projects, slugs := selectDraftProjects(e.Store, chat, person, queryText, snap.contextText, anchor, broad, language)
		bg.Projects = projects
		selectedProjectSlugs = slugs

		if chat != nil && chat.ID != "" && !agentSent.unread && !anchor.IsZero() {
			wantStyle := includeOwnerStyle && exactChatID && chat.Kind != "bot"
			extraHistory, ownerStyle := extractDraftHistoryAndStyle(
				e.Store, chat.ID, snap.contextText, queryText, owner, language, anchor, wantStyle, agentSent,
			)
			bg.ExtraHistory = extraHistory
			bg.OwnerStyle = ownerStyle
		}
	}

	bg.Tasks = selectDraftTasks(tasks, enrichOpenTask, snap.linkedTodoID, selectedProjectSlugs, queryText, anchor, broad, language)

	// Only attach timestamp anchor when there is actual target/KB/task background, keeping minimal synthetic
	// items (without Sender, ReplyTo, KB, or tasks) identical to legacy prompt rendering.
	hasData := bg.ReplyTarget != "" || bg.ReplyTo != "" || bg.ChatSummary != "" || bg.PersonInfo != "" ||
		len(bg.Projects) > 0 || len(bg.Tasks) > 0 || bg.ExtraHistory != "" || len(bg.OwnerStyle) > 0
	if !hasData {
		return nil
	}
	if !snap.updatedAt.IsZero() {
		bg.Now = formatDraftTime(snap.updatedAt, loc, language)
	}
	return bg
}

// FilterOwnerStyleSamples removes archived AI self-introductions, third-person disclaimers, and media placeholders
// from style samples before injecting them into a reply-drafting prompt.
func FilterOwnerStyleSamples(samples []string) []string {
	if len(samples) == 0 {
		return nil
	}
	out := make([]string, 0, len(samples))
	for _, s := range samples {
		t := strings.TrimSpace(s)
		if t == "" || isDraftNoisePlaceholder(t) || aiSelfIntroRe.MatchString(t) {
			continue
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// RenderDraftInputWithStyle attaches owner style samples and/or cold-start profile tags to d and renders both the
// enriched draft user prompt and the base memory-retrieval query (without background or style samples).
func RenderDraftInputWithStyle(
	d *prompts.InboxDraft,
	item prompts.InboxItem,
	bg *prompts.InboxDraftContext,
	language, instruction string,
	styleSamples []string,
	styleProfile string,
	newTag func([]string, ...string) string,
	newProfileTag func(string, []string, string) string,
) (input, memoryQuery string) {
	memoryQuery = prompts.RenderInboxDraftInput(prompts.InboxDraftInput{
		Language:    language,
		Item:        item,
		Instruction: instruction,
	})
	draftIn := prompts.InboxDraftInput{
		Language:    language,
		Item:        item,
		Background:  bg,
		Instruction: instruction,
	}
	if len(styleSamples) > 0 {
		styleTag := newTag(styleSamples, styleProfile)
		d.OwnerStyleTag = styleTag
		draftIn.OwnerStyleSamples = styleSamples
		draftIn.OwnerStyleTag = styleTag
		if draftIn.Background != nil {
			draftIn.Background.OwnerStyle = nil
		}
	}
	if styleProfile != "" {
		profileTag := newProfileTag(d.OwnerStyleTag, styleSamples, styleProfile)
		d.OwnerStyleProfileTag = profileTag
		draftIn.OwnerStyleProfile = styleProfile
		draftIn.OwnerStyleProfileTag = profileTag
	}
	return prompts.RenderInboxDraftInput(draftIn), memoryQuery
}

// PromptOwner returns the owner name for an Inbox prompt, falling back to the language-appropriate default.
func PromptOwner(owner, language string) string {
	if owner = strings.TrimSpace(owner); owner != "" {
		return owner
	}
	switch language {
	case "日本語": // i18n-ignore: native prompt language identifier
		return "ユーザー" // i18n-ignore: the owner's name inside a Japanese model prompt, not interface text
	case "":
		return "用户" // i18n-ignore: the legacy prompt's owner word, kept byte for byte
	default:
		return "the user"
	}
}

// RuleTier computes the fallback Inbox tier when no model verdict is available.
func RuleTier(
	hasConnector bool,
	connRuleTier string,
	fromExtension, builtinSource bool,
	kind string,
	larkAtMe bool,
	docNotice, momentNotice string,
	mailDirect bool,
) string {
	if hasConnector {
		switch {
		case connRuleTier != "":
			return connRuleTier
		case fromExtension || !builtinSource:
			return ""
		}
		return string(connector.TierNoise)
	}
	switch kind {
	case "mention":
		if larkAtMe {
			return string(connector.TierAction)
		}
		return string(connector.TierFYI)
	case "dm":
		return string(connector.TierAction)
	case "doc":
		if docNotice == "mention" {
			return string(connector.TierAction)
		}
		return string(connector.TierFYI)
	case "moment":
		if strings.HasPrefix(momentNotice, "atIn") {
			return string(connector.TierAction)
		}
		return string(connector.TierFYI)
	case "group":
		return string(connector.TierFYI)
	case "mail":
		if mailDirect {
			return string(connector.TierFYI)
		}
	}
	return string(connector.TierNoise)
}

func draftColonSep(language string) string {
	if language == "" || language == "日本語" { // i18n-ignore: native prompt language identifier
		return "：" // i18n-ignore: CJK full-width separator in localized model prompt
	}
	return ": "
}

// formatDraftPersonInfo extracts compact identity/relationship facts from Person structured metadata without
// reading people/<id>/summary.md's embedded private DM section (preventing DM leakage into group chats).
func formatDraftPersonInfo(p *kb.Person, language string) string {
	var parts []string
	if v := SanitizeContextLine(p.Pinned); v != "" {
		parts = append(parts, v)
	}
	if v := SanitizeContextLine(p.Note); v != "" {
		parts = append(parts, v)
	}
	var meta []string
	if imp := strings.TrimSpace(p.Importance); imp != "" {
		meta = append(meta, imp)
	}
	if len(p.Tags) > 0 {
		tags := p.Tags
		if len(tags) > 6 {
			tags = tags[:6]
		}
		var cleanTags []string
		for _, t := range tags {
			if ct := SanitizeContextLine(t); ct != "" {
				cleanTags = append(cleanTags, ct)
			}
		}
		if len(cleanTags) > 0 {
			meta = append(meta, strings.Join(cleanTags, " / "))
		}
	}
	if len(meta) > 0 {
		if language == "" || language == "日本語" { // i18n-ignore: native prompt language identifier
			parts = append(parts, "（"+strings.Join(meta, " · ")+"）") // i18n-ignore: CJK parentheses in localized model prompt
		} else {
			parts = append(parts, "("+strings.Join(meta, " · ")+")")
		}
	}
	return clipRunes(strings.Join(parts, " "), draftPersonInfoLimit)
}

func formatDraftTime(t time.Time, loc *time.Location, language string) string {
	if loc == nil {
		loc = time.UTC
	}
	lt := t.In(loc)
	switch language {
	case "日本語": // i18n-ignore: native prompt language identifier
		wd := [...]string{"日", "月", "火", "水", "木", "金", "土"}[lt.Weekday()] // i18n-ignore: prompt weekday for model
		return fmt.Sprintf("%s (%s)", lt.Format("2006-01-02 15:04"), wd)
	case "":
		wd := [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}[lt.Weekday()] // i18n-ignore: prompt weekday for model
		return fmt.Sprintf("%s (%s)", lt.Format("2006-01-02 15:04"), wd)
	default:
		return lt.Format("2006-01-02 15:04 (Mon)")
	}
}

var broadDraftWorkMarkers = []string{
	// i18n-ignore: matches open-ended work-status questions across Chinese, English, and Japanese
	"最近在做", "在做什么", "做什么工作", "忙什么", "最近忙", "近期工作", "最近进展",
	// i18n-ignore: matches open-ended work-status questions in Chinese
	"工作进展", "项目进展", "周报", "同步下进度", "同步一下进度", "盘一下",
	"what are you working on", "recent work", "status update", "progress update", "weekly update", "weekly report",
	// i18n-ignore: matches open-ended work-status questions in Japanese
	"最近の仕事", "最近の進捗", "何をしている", "週報",
}

func isBroadDraftWorkQuery(text string) bool {
	lower := strings.ToLower(text)
	for _, m := range broadDraftWorkMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

func selectDraftProjects(
	store *kb.Store,
	chat *kb.Chat,
	person *kb.Person,
	queryText, contextText string,
	anchor time.Time,
	broad bool,
	language string,
) ([]prompts.InboxDraftProject, map[string]bool) {
	chatProjects := map[string]bool{}
	if chat != nil {
		for _, slug := range chat.Projects {
			chatProjects[slug] = true
		}
	}
	personProjects := map[string]bool{}
	if person != nil && person.Status != "ignored" && person.Status != "self" {
		for _, slug := range person.Projects {
			personProjects[slug] = true
		}
	}

	queryLower := strings.ToLower(queryText)
	contextLower := strings.ToLower(contextText)
	queryTokens := extractQueryTokens(queryText)

	type scored struct {
		p          *kb.Project
		score      int
		directHit  bool
		contextHit bool
	}
	var cands []scored
	for _, p := range store.Projects() {
		if p == nil || p.Status == "ignored" || p.Status == "merged" || p.MergedInto != "" {
			continue
		}
		inChat := chatProjects[p.Slug]
		inPerson := personProjects[p.Slug]
		directHit := projectMatchesDraftText(p, queryLower, queryTokens)
		contextHit := !directHit && projectMatchesDraftText(p, contextLower, nil)

		if !broad && !directHit && !contextHit && !inChat && !inPerson {
			continue
		}
		// In noisy multi-topic groups (many linked projects) with no keyword hit and not a broad work query,
		// avoid dragging unrelated work projects into casual banter.
		if !broad && !directHit && !contextHit && len(chatProjects) > 3 {
			continue
		}

		score := 0
		if directHit {
			score += 100
		}
		if contextHit {
			score += 45
		}
		if inChat {
			score += 30
		}
		if inPerson {
			score += 15
		}
		score += draftImportanceWeight(p.Importance)
		score += p.Relevance / 10
		if !anchor.IsZero() && !p.Updated.IsZero() && anchor.Sub(p.Updated) <= 7*24*time.Hour && anchor.Sub(p.Updated) >= -24*time.Hour {
			score += 15
		}
		if (p.Status == "done" || p.Status == "paused") && !directHit {
			score -= 25
		}
		if score > 0 {
			cands = append(cands, scored{p: p, score: score, directHit: directHit, contextHit: contextHit})
		}
	}
	if len(cands) == 0 {
		return nil, nil
	}
	slices.SortFunc(cands, func(a, b scored) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		if c := b.p.Updated.Compare(a.p.Updated); c != 0 {
			return c
		}
		return cmp.Compare(a.p.Slug, b.p.Slug)
	})

	maxProjects := draftProjectMaxSmallChat
	sumLimit := draftProjectSummaryFocus
	switch {
	case broad:
		maxProjects = draftProjectMaxBroad
		sumLimit = draftProjectSummaryBroad
	case cands[0].directHit || cands[0].contextHit:
		maxProjects = draftProjectMaxFocus
	}

	fallbackSep := "; "
	if language == "" || language == "日本語" { // i18n-ignore: native prompt language identifier
		fallbackSep = "；" // i18n-ignore: CJK semicolon in localized model prompt
	}

	out := make([]prompts.InboxDraftProject, 0, min(len(cands), maxProjects))
	slugs := map[string]bool{}
	for _, c := range cands {
		if len(out) >= maxProjects {
			break
		}
		sum := SanitizeContextText(store.Summary(kb.KindProject, c.p.Slug))
		if sum == "" {
			var fallback []string
			for _, raw := range []string{c.p.OneLine, c.p.Goal, c.p.MyRole} {
				if v := SanitizeContextLine(raw); v != "" {
					fallback = append(fallback, v)
				}
			}
			sum = strings.Join(fallback, fallbackSep)
		}
		if sum != "" {
			sum = clipLines(sum, sumLimit)
		}
		logs := store.Log(c.p.Slug, draftProjectLogLines)
		var recent []string
		for _, l := range logs {
			if cleaned := SanitizeContextLine(l); cleaned != "" {
				recent = append(recent, clipRunes(cleaned, 160))
			}
		}
		if sum == "" && len(recent) == 0 {
			continue
		}
		out = append(out, prompts.InboxDraftProject{
			Name:    cmp.Or(SanitizeContextLine(c.p.Name), c.p.Slug),
			Summary: sum,
			Recent:  recent,
		})
		slugs[c.p.Slug] = true
		if c.p.Name != "" {
			slugs[strings.ToLower(strings.TrimSpace(c.p.Name))] = true
		}
	}
	return out, slugs
}

func draftImportanceWeight(imp string) int {
	switch strings.ToUpper(strings.TrimSpace(imp)) {
	case "P0":
		return 20
	case "P1":
		return 12
	case "P2":
		return 6
	default:
		return 0
	}
}

func projectMatchesDraftText(p *kb.Project, textLower string, queryTokens []string) bool {
	if textLower == "" {
		return false
	}
	names := make([]string, 0, 2+len(p.Aliases)+len(p.Keywords))
	names = append(names, p.Name, p.Slug)
	names = append(names, p.Aliases...)
	names = append(names, p.Keywords...)
	for _, raw := range names {
		term := strings.ToLower(strings.TrimSpace(raw))
		if utf8.RuneCountInString(term) < 2 {
			continue
		}
		if containsTerm(textLower, term) {
			return true
		}
	}
	if len(queryTokens) > 0 {
		hay := strings.ToLower(p.Name + " " + p.Slug + " " + p.OneLine + " " +
			strings.Join(p.Aliases, " ") + " " + strings.Join(p.Keywords, " ") + " " + strings.Join(p.Tags, " "))
		for _, tok := range queryTokens {
			if containsTerm(hay, tok) {
				return true
			}
		}
	}
	return false
}

func selectDraftTasks(
	tasks []TaskInput,
	enrichOpenTask func(todoID string) (state, detail string),
	linkedTodoID string,
	projectSlugs map[string]bool,
	queryText string,
	anchor time.Time,
	broad bool,
	language string,
) []prompts.InboxDraftTask {
	if len(tasks) == 0 {
		return nil
	}

	queryTokens := extractQueryTokens(queryText)
	queryLower := strings.ToLower(queryText)

	type scored struct {
		t     TaskInput
		score int
	}
	var cands []scored
	for _, t := range tasks {
		if t.personal || t.concern || t.title == "" {
			continue
		}
		if !t.open {
			if t.doneAt.IsZero() || anchor.IsZero() || anchor.Sub(t.doneAt) > draftRecentDoneWindow || t.doneAt.After(anchor.Add(24*time.Hour)) {
				continue
			}
		}

		score := 0
		if linkedTodoID != "" && t.id == linkedTodoID {
			score += 120
		}
		if t.project != "" && (projectSlugs[t.project] || projectSlugs[strings.ToLower(t.project)]) {
			score += 60
		}
		hay := strings.ToLower(t.title + " " + t.detail + " " + t.project)
		for _, tok := range queryTokens {
			if containsTerm(hay, tok) {
				score += 50
				break
			}
		}
		if score == 0 && utf8.RuneCountInString(t.title) >= 4 && strings.Contains(queryLower, strings.ToLower(t.title)) {
			score += 50
		}
		if broad {
			if t.open {
				score += 30
			} else {
				score += 18
			}
		}
		if score == 0 {
			continue
		}
		if t.open {
			score += 10
		}
		cands = append(cands, scored{t: t, score: score})
	}
	if len(cands) == 0 {
		return nil
	}
	slices.SortFunc(cands, func(a, b scored) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		if c := b.t.updatedAt.Compare(a.t.updatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.t.id, b.t.id)
	})

	out := make([]prompts.InboxDraftTask, 0, min(len(cands), draftTaskMax))
	for _, c := range cands {
		if len(out) >= draftTaskMax {
			break
		}
		t := c.t
		title := clipRunes(SanitizeContextLine(t.title), 80)
		if title == "" {
			continue
		}
		rawState := t.state
		detail := t.detail
		if t.open && enrichOpenTask != nil {
			if liveState, liveLast := enrichOpenTask(t.id); liveState != "" || liveLast != "" {
				if liveState != "" {
					rawState = liveState
				}
				if liveLast != "" {
					detail = liveLast
				}
			}
		}
		state := draftTaskStateLabel(rawState, t.open, language)
		detail = clipRunes(SanitizeContextLine(detail), draftTaskDetailLimit)
		out = append(out, prompts.InboxDraftTask{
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

func draftTaskStateLabel(rawState string, open bool, language string) string {
	norm := strings.ToLower(strings.TrimSpace(rawState))
	switch norm {
	case "", "open", "active":
		return defaultTaskStateLabel(open, language)
	case "working", "running":
		switch language {
		case "日本語": // i18n-ignore: native prompt language identifier
			return "作業中" // i18n-ignore: model prompt task state label
		case "":
			return "进行中" // i18n-ignore: model prompt task state label
		default:
			return "working"
		}
	case "waiting", "waiting_user", "blocked", "needs_user":
		switch language {
		case "日本語": // i18n-ignore: native prompt language identifier
			return "確認待ち" // i18n-ignore: model prompt task state label
		case "":
			return "等待确认" // i18n-ignore: model prompt task state label
		default:
			return "waiting"
		}
	case "not_started", "queued", "idle":
		switch language {
		case "日本語": // i18n-ignore: native prompt language identifier
			return "待機中" // i18n-ignore: model prompt task state label
		case "":
			return "待处理" // i18n-ignore: model prompt task state label
		default:
			return "pending"
		}
	case "interrupted", "stopped", "paused":
		switch language {
		case "日本語": // i18n-ignore: native prompt language identifier
			return "一時停止" // i18n-ignore: model prompt task state label
		case "":
			return "已暂停" // i18n-ignore: model prompt task state label
		default:
			return "paused"
		}
	case "failed", "timed_out":
		switch language {
		case "日本語": // i18n-ignore: native prompt language identifier
			return "要確認" // i18n-ignore: model prompt task state label
		case "":
			return "待排查" // i18n-ignore: model prompt task state label
		default:
			return "needs attention"
		}
	case "done", "completed":
		return defaultTaskStateLabel(false, language)
	default:
		if clean := SanitizeContextLine(rawState); clean != "" {
			return clipRunes(clean, 32)
		}
		return defaultTaskStateLabel(open, language)
	}
}

func extractDraftHistoryAndStyle(
	store *kb.Store,
	chatID, itemContext, queryText, ownerName, language string,
	anchor time.Time,
	wantStyle bool,
	agentSent AgentSends,
) (extraHistory string, style []string) {
	since := store.Since(chatID, anchor.AddDate(0, 0, -draftHistoryWindowDays), draftHistoryReadBytes)
	if strings.TrimSpace(since) == "" {
		return "", nil
	}
	entries := parseKBSinceEntries(since)
	if len(entries) == 0 {
		return "", nil
	}
	isAgentSent := func(en kbChatEntry) bool {
		return agentSent.matches(en.text)
	}

	// 1. Collect owner's own recent messages in this chat as style/tone samples (skipped when ownerstyle already supplied them).
	if wantStyle {
		seenStyle := map[string]bool{}
		styleRunes := 0
		for i := len(entries) - 1; i >= 0 && len(style) < draftOwnerStyleMaxSamples; i-- {
			en := entries[i]
			if !isOwnerSender(en.sender, ownerName) || isAgentSent(en) {
				continue
			}
			sample := cleanDraftOwnerStyleSample(en.text)
			if sample == "" || seenStyle[sample] {
				continue
			}
			rlen := utf8.RuneCountInString(sample)
			if styleRunes+rlen > draftOwnerStyleTotalLimit {
				continue
			}
			seenStyle[sample] = true
			style = append(style, sanitizeDraftStyleTags(sample))
			styleRunes += rlen
		}
		slices.Reverse(style)
	}

	// 2. Supplement earlier messages from THIS same chat when:
	//    (a) query mentions a distinctive term not present in the earlier lines of itemContext, or
	//    (b) itemContext is sparse (< 4 message lines, e.g. connector history fetch failed/502).
	earlierContext := stripLastLine(itemContext)
	earlierLower := strings.ToLower(earlierContext)
	var missingKeywords []string
	for _, tok := range extractQueryTokens(queryText) {
		if !containsTerm(earlierLower, tok) {
			missingKeywords = append(missingKeywords, tok)
		}
	}

	ctxLineCount := countContextMessages(itemContext)
	var picked []kbChatEntry
	if len(missingKeywords) > 0 {
		for _, en := range entries {
			if isAgentSent(en) || entryAlreadyInContext(en.text, itemContext) || isDraftNoisePlaceholder(en.text) || aiSelfIntroRe.MatchString(en.text) {
				continue
			}
			low := strings.ToLower(en.text)
			matched := false
			for _, kw := range missingKeywords {
				if containsTerm(low, kw) {
					matched = true
					break
				}
			}
			if matched {
				picked = append(picked, en)
			}
		}
		if len(picked) > draftExtraHistoryMaxLines {
			picked = picked[len(picked)-draftExtraHistoryMaxLines:]
		}
	}
	if len(picked) == 0 && ctxLineCount < 4 {
		for i := len(entries) - 1; i >= 0 && len(picked) < 5; i-- {
			en := entries[i]
			if isAgentSent(en) || entryAlreadyInContext(en.text, itemContext) || isDraftNoisePlaceholder(en.text) || aiSelfIntroRe.MatchString(en.text) {
				continue
			}
			picked = append(picked, en)
		}
		slices.Reverse(picked)
	}
	if len(picked) == 0 {
		return "", style
	}

	sep := draftColonSep(language)
	var b strings.Builder
	usedRunes := 0
	for _, en := range picked {
		cleanText := sanitizeDraftStyleTags(clipRunes(SanitizeContextLine(en.text), 200))
		if cleanText == "" {
			continue
		}
		stamp := en.clock
		if draftISODayRe.MatchString(en.day) {
			stamp = en.day[5:10] + " " + en.clock
		}
		sender := SanitizeContextLine(en.sender)
		if sender == "" {
			sender = en.sender
		}
		line := fmt.Sprintf("[%s] %s%s%s", stamp, sender, sep, cleanText)
		addRunes := utf8.RuneCountInString(line)
		if b.Len() > 0 {
			addRunes++ // '\n'
		}
		if usedRunes+addRunes > draftExtraHistoryLimit {
			break
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(line)
		usedRunes += addRunes
	}
	return strings.TrimSpace(b.String()), style
}

func isOwnerSender(sender, ownerName string) bool {
	s := strings.TrimSpace(sender)
	if s == "我" || strings.EqualFold(s, "me") { // i18n-ignore: KB archive owner marker
		return true
	}
	return ownerName != "" && strings.EqualFold(s, strings.TrimSpace(ownerName))
}

func cleanDraftOwnerStyleSample(text string) string {
	raw := collapseSpaces(text)
	if raw == "" || isDraftNoisePlaceholder(raw) || aiSelfIntroRe.MatchString(raw) {
		return ""
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return ""
	}
	s := SanitizeContextLine(raw)
	if s == "" || isDraftNoisePlaceholder(s) || aiSelfIntroRe.MatchString(s) {
		return ""
	}
	rc := utf8.RuneCountInString(s)
	if rc < 2 || rc > draftOwnerStyleSampleMax {
		return ""
	}
	return s
}

func isDraftNoisePlaceholder(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return true
	}
	return mediaPlaceholderRe.MatchString(s)
}

func stripLastLine(s string) string {
	s = strings.TrimSpace(s)
	idx := strings.LastIndexByte(s, '\n')
	if idx < 0 {
		return ""
	}
	return s[:idx]
}

func countContextMessages(ctx string) int {
	n := 0
	for _, line := range strings.Split(ctx, "\n") {
		l := strings.TrimSpace(line)
		if l == "" ||
			strings.HasPrefix(l, "飞书会话：") || strings.HasPrefix(l, "（已编辑）") || // i18n-ignore: Chinese connector context metadata prefix
			strings.HasPrefix(l, "Lark chat:") || strings.HasPrefix(l, "(edited)") ||
			strings.HasPrefix(l, "（編集済み）") { // i18n-ignore: Japanese connector context metadata prefix
			continue
		}
		if strings.HasPrefix(l, "[") || strings.Contains(l, "：") || strings.Contains(l, ": ") { // i18n-ignore: message speaker separator
			n++
		}
	}
	return n
}

func entryAlreadyInContext(text, itemContext string) bool {
	first := collapseSpaces(text)
	if utf8.RuneCountInString(first) < 4 {
		return false
	}
	probe := clipRunes(first, 40)
	if probe == "" {
		return false
	}
	if strings.Contains(itemContext, probe) {
		return true
	}
	return strings.Contains(normalizeForContains(itemContext), normalizeForContains(probe))
}
