package outboundcomposeadapt

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/larkfamily"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	urlGuardLookbackDays    = 30
	urlGuardMaxProjects     = 6
	urlGuardMaxProjectLinks = 200
	urlGuardTargetChatBytes = 128 << 10
	urlGuardMaxDBRows       = 100
)

// urlGuardLookupTimeout bounds secondary DB lookups so outbound messaging stays
// responsive and fails open on secondary-store latency or outages. Variable for tests.
var urlGuardLookupTimeout = 500 * time.Millisecond

type sendFactQueryReader interface {
	QuerySendFacts(ctx context.Context, filter db.SendFactQuery) ([]db.SentAsUser, error)
}

type recentInboxItemsReader interface {
	RecentInboxItems(ctx context.Context, sources, targetForms []string, since time.Time, limit int) ([][]byte, error)
}

// CheckMessageSendURLTruncation validates all http(s) URLs in an outbound message_send
// draft against strictly target-scoped, privacy-isolated server-side authoritative URLs:
//   - Source A: active project(s)' memory.jsonl entries with verification == "accepted"
//     (strictly scoped to non-sensitive, live projects explicitly linked to the visible
//     target chat, default account only, and disabled on restricted sessions/todos).
//   - Source B: bounded recent 30-day real messages strictly for the target chat itself
//     (target chat KB archive excluding bot/sensitive/visibility-excluded chats, target-scoped
//     inbox_items, and target+account-scoped delivered non-recalled sent_as_user rows).
//
// Never reads other chats (no sibling project chat scans), never trusts Agent-supplied
// source_facts, and fails open on secondary DB lookup timeouts or errors.
func (c *Component) CheckMessageSendURLTruncation(
	ctx context.Context,
	eng *kb.Engine,
	visCfg *assistantwire.InboxVisibilityConfig,
	sessionRestricted bool,
	machine, session, channel, target, sourceAccount, leaderProject, text string,
) error {
	if c == nil || !outboundvoice.HasOutboundHTTPURL(text) {
		return nil
	}
	if outboundvoice.PrePrepareTargetExcludedByVisibility(visCfg, channel, target) {
		return nil
	}
	if eng == nil && c.host != nil {
		eng, _ = c.host.Knowledge()
	}

	var (
		todoRestricted bool
		todoSlug       string
	)
	if c.host != nil {
		if todoCtx, ok := c.host.ActiveTodoContext(ctx, machine, session, ""); ok {
			if todoCtx.Restricted() {
				todoRestricted = true
			} else {
				todoSlug = strings.TrimSpace(todoCtx.ProjectSlug())
			}
		}
	}
	restricted := sessionRestricted || todoRestricted

	// Resolve target chat strictly by exact direct key lookup (zero full-disk scan).
	var targetChat *kb.Chat
	if eng != nil && eng.Store != nil {
		targetChat = lookupSameChatLocal(eng.Store, channel, target)
	}
	targetChatAllowed := isTargetChatAllowedForURLGuard(targetChat, visCfg, channel, target)

	// Source A: active project(s)' memory.jsonl entries with verification == "accepted".
	// Strict privacy boundaries:
	//   - Disabled when caller session or active todo is restricted.
	//   - Disabled for explicit non-default accounts (workspace memory carries no account tag).
	//   - Disabled when targetChat is unknown/unlinked/sensitive/bot/visibility-excluded so
	//     internal project URLs never leak to external or hidden chats.
	//   - Only projects explicitly linked to targetChat (targetChat.Projects or proj.Chats
	//     containing targetChat.ID) with verified live, non-ignored, non-sensitive metadata.
	var sourceA []string
	trimmedAcct := strings.TrimSpace(sourceAccount)
	if !restricted && trimmedAcct == "" && targetChatAllowed && eng != nil && eng.Store != nil {
		activeSlugs := resolveTargetLinkedProjectSlugs(eng.Store, targetChat, todoSlug, strings.TrimSpace(leaderProject))
		for _, slug := range activeSlugs {
			sourceA = append(sourceA, eng.AcceptedProjectMemoryLinks(slug, urlGuardMaxProjectLinks)...)
		}
	}

	// Source B: bounded recent 30-day real messages strictly for the target chat itself.
	now := c.now()
	since := now.Add(-urlGuardLookbackDays * 24 * time.Hour)
	lookupCtx, cancel := context.WithTimeout(ctx, urlGuardLookupTimeout)
	defer cancel()

	var sourceB []string
	// B1: Target chat's own 30-day KB archive (human/non-bot speaker lines only).
	if targetChatAllowed && eng != nil && eng.Store != nil {
		if raw := eng.Store.Since(targetChat.ID, since, urlGuardTargetChatBytes); raw != "" {
			sourceB = append(sourceB, extractHumanURLsNewestFirst(raw)...)
		}
	}
	// B2: Bounded recent 30-day DB inbox_items strictly matching target chat + account + visibility (fail-open).
	sourceB = append(sourceB, c.recentInboxItemURLs(lookupCtx, visCfg, channel, target, trimmedAcct, since)...)
	// B3: Bounded recent 30-day DB delivered non-recalled sent_as_user rows strictly matching target + account + visibility (fail-open).
	sourceB = append(sourceB, c.recentSentAsUserURLs(lookupCtx, visCfg, targetChat, channel, target, trimmedAcct, since)...)

	return outboundvoice.CheckOutboundTextURLTruncation(text, sourceA, sourceB)
}

func isTargetChatAllowedForURLGuard(chat *kb.Chat, visCfg *assistantwire.InboxVisibilityConfig, channel, rawTarget string) bool {
	if chat == nil {
		return false
	}
	if chat.Kind == "bot" {
		return false
	}
	if sens, _ := kb.SensitivityOfTagging(chat.Tagging); sens {
		return false
	}
	if visCfg != nil {
		if chatIDExcludedByVis(visCfg, channel, chat.Source, chat.Connector, rawTarget, chat.ID, chat.SourceID) {
			return false
		}
		if visAppliesDirect(visCfg, channel, chat.Source, chat.Connector) && chat.Kind != "group" {
			return false
		}
	}
	return true
}

func visAppliesDirect(visCfg *assistantwire.InboxVisibilityConfig, channel, source, connector string) bool {
	if visCfg == nil || !visCfg.DirectChats {
		return false
	}
	if visCfg.AppliesTo(channel) || visCfg.AppliesTo(source) || visCfg.AppliesTo(connector) {
		return true
	}
	if outboundvoice.ChannelFamily(channel) == "lark" && outboundvoice.VisibilityApplies(visCfg, "larkcli", "lark") {
		return true
	}
	return false
}

func chatIDExcludedByVis(visCfg *assistantwire.InboxVisibilityConfig, channel, source, connector string, ids ...string) bool {
	if visCfg == nil || len(visCfg.Chats) == 0 {
		return false
	}
	aliases := make([]string, 0, len(ids))
	for _, id := range ids {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			aliases = append(aliases, trimmed)
		}
	}
	if len(aliases) == 0 {
		return false
	}
	if outboundvoice.AnyAliasExcludedByChats(visCfg, channel, aliases[0], aliases, nil) {
		return true
	}
	if source != "" && source != channel && outboundvoice.AnyAliasExcludedByChats(visCfg, source, aliases[0], aliases, nil) {
		return true
	}
	if connector != "" && connector != channel && connector != source && outboundvoice.AnyAliasExcludedByChats(visCfg, connector, aliases[0], aliases, nil) {
		return true
	}
	return false
}

// resolveTargetLinkedProjectSlugs returns verified live, non-ignored, non-sensitive project
// slugs explicitly linked to targetChat (prioritizing todoSlug and leaderSlug only when they
// are explicitly linked to targetChat via targetChat.Projects or proj.Chats). Missing project
// metadata fails closed and is never read.
func resolveTargetLinkedProjectSlugs(st *kb.Store, targetChat *kb.Chat, todoSlug, leaderSlug string) []string {
	if st == nil || targetChat == nil {
		return nil
	}
	var ordered []string
	addCandidate := func(slug string) {
		slug = strings.TrimSpace(slug)
		if slug == "" || slices.Contains(ordered, slug) {
			return
		}
		ordered = append(ordered, slug)
	}
	inChatProjects := func(slug string) bool {
		for _, p := range targetChat.Projects {
			if strings.TrimSpace(p) == slug {
				return true
			}
		}
		return false
	}
	// Prioritize active todo/leader slugs ONLY when explicitly linked to targetChat.
	for _, bound := range []string{todoSlug, leaderSlug} {
		bound = strings.TrimSpace(bound)
		if bound == "" {
			continue
		}
		if inChatProjects(bound) {
			addCandidate(bound)
			continue
		}
		if proj, ok := st.Project(bound); ok && proj != nil && slices.Contains(proj.Chats, targetChat.ID) {
			addCandidate(bound)
		}
	}
	for _, slug := range targetChat.Projects {
		addCandidate(slug)
	}

	var verified []string
	for _, slug := range ordered {
		if len(verified) >= urlGuardMaxProjects {
			break
		}
		proj, ok := st.Project(slug)
		if !ok || proj == nil || !proj.Live() || proj.Status == "ignored" {
			// Fail closed: never read memory.jsonl without verified live non-sensitive metadata.
			continue
		}
		if sens, _ := kb.SensitivityOfTagging(proj.Tagging); sens {
			continue
		}
		if !inChatProjects(slug) && !inChatProjects(proj.Slug) && !slices.Contains(proj.Chats, targetChat.ID) {
			continue
		}
		if !slices.Contains(verified, proj.Slug) {
			verified = append(verified, proj.Slug)
		}
	}
	return verified
}

func (c *Component) recentInboxItemURLs(
	ctx context.Context,
	visCfg *assistantwire.InboxVisibilityConfig,
	channel, target, sourceAccount string,
	since time.Time,
) []string {
	if c.host == nil || ctx.Err() != nil {
		return nil
	}
	st := c.host.Store()
	if st == nil {
		return nil
	}
	reader, ok := st.(recentInboxItemsReader)
	if !ok {
		return nil
	}
	sources := urlGuardChannelSources(channel)
	if len(sources) == 0 {
		return nil
	}
	trimmedTarget := strings.TrimSpace(target)
	if trimmedTarget == "" {
		return nil
	}
	targetForms := urlGuardTargetForms(channel, trimmedTarget, sourceAccount)
	rows, err := reader.RecentInboxItems(ctx, sources, targetForms, since, urlGuardMaxDBRows)
	if err != nil || len(rows) == 0 {
		return nil
	}

	var urls []string
	for _, raw := range rows {
		if ctx.Err() != nil {
			break
		}
		var item struct {
			Source                string            `json:"source"`
			Kind                  string            `json:"kind"`
			Account               string            `json:"account"`
			Preview               string            `json:"preview"`
			Context               string            `json:"context"`
			MergedInto            string            `json:"merged_into"`
			MergedFrom            []json.RawMessage `json:"merged_from"`
			VisibilityContentRefs []json.RawMessage `json:"visibility_content_refs"`
			ReplyContentSources   []string          `json:"reply_content_sources"`
			PreMergeTier          string            `json:"pre_merge_tier"`
			MergeTitle            string            `json:"merge_title"`
			TitleBy               string            `json:"title_by"`
			Chain                 []struct {
				Kind string `json:"kind"`
			} `json:"chain"`
			VisibilityExcluded bool `json:"visibility_excluded"`
			Lark               *struct {
				AccountID int    `json:"account_id"`
				OLAccount int    `json:"ol_account"`
				FeedID    string `json:"feed_id"`
				IsGroup   bool   `json:"is_group"`
			} `json:"lark"`
			Connector *struct {
				Thread string `json:"thread"`
				Tags   []struct {
					Key   string `json:"key"`
					Value string `json:"value"`
				} `json:"tags"`
			} `json:"connector"`
			Mail *struct {
				AccountID string `json:"account_id"`
				Thread    string `json:"thread"`
			} `json:"mail"`
		}
		if json.Unmarshal(raw, &item) != nil {
			continue
		}
		if item.VisibilityExcluded ||
			inboxItemHasMergedProvenance(
				item.Source, item.MergedInto, item.PreMergeTier, item.MergeTitle, item.TitleBy,
				item.MergedFrom, item.VisibilityContentRefs, item.ReplyContentSources, item.Chain,
			) ||
			item.Kind == "bot" || item.Kind == "bot_handoff" || item.Source == "assistant" {
			continue
		}
		if !inboxItemMatchesAccount(item.Source, item.Account, item.Lark, item.Mail, sourceAccount) {
			continue
		}
		var feedID, connThread, chatTag, mailThread string
		if item.Lark != nil {
			feedID = item.Lark.FeedID
		}
		if item.Connector != nil {
			connThread = item.Connector.Thread
			for _, tag := range item.Connector.Tags {
				if tag.Key == "chat" && strings.TrimSpace(tag.Value) != "" {
					chatTag = tag.Value
					break
				}
			}
		}
		if item.Mail != nil {
			mailThread = item.Mail.Thread
		}
		// Enforce live InboxVisibilityConfig (chats & DirectChats).
		if visCfg != nil {
			if chatIDExcludedByVis(visCfg, channel, item.Source, "", trimmedTarget, feedID, chatTag, connThread, mailThread) {
				continue
			}
			isDirect := item.Kind == "dm" || (item.Lark != nil && !item.Lark.IsGroup)
			if isDirect && visAppliesDirect(visCfg, channel, item.Source, "") {
				continue
			}
		}
		matched := matchesChatTargetScoped(feedID, trimmedTarget, sourceAccount) ||
			matchesChatTargetScoped(connThread, trimmedTarget, sourceAccount) ||
			matchesChatTargetScoped(chatTag, trimmedTarget, sourceAccount) ||
			matchesChatTargetScoped(mailThread, trimmedTarget, sourceAccount)
		if !matched {
			continue
		}
		if item.Context != "" {
			urls = append(urls, extractHumanURLsNewestFirst(item.Context)...)
		}
		if item.Preview != "" {
			urls = append(urls, textfmt.ExtractHTTPURLs(item.Preview)...)
		}
	}
	return urls
}

func (c *Component) recentSentAsUserURLs(
	ctx context.Context,
	visCfg *assistantwire.InboxVisibilityConfig,
	targetChat *kb.Chat,
	channel, target, sourceAccount string,
	since time.Time,
) []string {
	if c.host == nil || ctx.Err() != nil {
		return nil
	}
	st := c.host.Store()
	if st == nil {
		return nil
	}
	reader, ok := st.(sendFactQueryReader)
	if !ok {
		return nil
	}
	trimmedTarget := strings.TrimSpace(target)
	if trimmedTarget == "" {
		return nil
	}
	directExcluded := visAppliesDirect(visCfg, channel, "", "")
	if directExcluded && targetChat != nil && targetChat.Kind != "group" {
		return nil
	}
	sources := urlGuardChannelSources(channel)
	if len(sources) == 0 {
		return nil
	}
	trimmedAcct := strings.TrimSpace(sourceAccount)
	targetForms := []string{trimmedTarget}
	if threadAcct, feed, ok := parseChatThreadScoped(trimmedTarget); ok && feed != "" && feed != trimmedTarget {
		if threadAcct == "" || threadAcct == trimmedAcct || (trimmedAcct == "" && isDefaultInboxAccount("lark", threadAcct)) {
			targetForms = append(targetForms, feed)
		}
	}

	// Fail-closed multi-account isolation:
	//   - Default account ("") on Lark-family channels queries AccountScope="1" with
	//     AllowDefaultAccount=true, mapping to (= '1' OR IN ('', 'default')) in
	//     db.QuerySendFacts so primary-account Lark sends (scoped as "1" per send_settle.go)
	//     and empty/default rows are included while non-default accounts ("2", ...) stay excluded.
	//   - Default account ("") on non-Lark channels queries AccountScope="default" with
	//     AllowDefaultAccount=true (IN ('', 'default') only, excluding "1").
	//   - Explicit account requires an exact match (AllowDefaultAccount=false).
	acctScope := trimmedAcct
	allowDefault := false
	if acctScope == "" {
		allowDefault = true
		if isLarkFamilyChannel(channel) {
			acctScope = "1"
		} else {
			acctScope = "default"
		}
	}
	var filters []db.SendFactTargetFilter
	for _, src := range sources {
		for _, tgt := range targetForms {
			filters = append(filters, db.SendFactTargetFilter{
				Connector:           src,
				Target:              tgt,
				AccountScope:        acctScope,
				AllowDefaultAccount: allowDefault,
			})
		}
	}
	rows, err := reader.QuerySendFacts(ctx, db.SendFactQuery{
		Targets:         filters,
		AccountScope:    acctScope,
		Since:           since,
		DeliveredOnly:   true,
		ExcludeRecalled: true,
		NewestFirst:     true,
		Limit:           urlGuardMaxDBRows,
	})
	if err != nil || len(rows) == 0 {
		return nil
	}
	var urls []string
	// QuerySendFacts returns rows ascending after selecting NewestFirst; iterate newest-first.
	for i := len(rows) - 1; i >= 0; i-- {
		if !sentAsUserRowAllowedByVis(visCfg, directExcluded, channel, rows[i].Connector, targetChat, trimmedTarget, rows[i].Target) {
			continue
		}
		if rows[i].Text != "" {
			urls = append(urls, textfmt.ExtractHTTPURLs(rows[i].Text)...)
		}
	}
	return urls
}

func sentAsUserRowAllowedByVis(
	visCfg *assistantwire.InboxVisibilityConfig,
	directExcluded bool,
	channel, connector string,
	targetChat *kb.Chat,
	trimmedTarget string,
	rawTarget json.RawMessage,
) bool {
	if visCfg == nil {
		return true
	}
	var meta struct {
		Chat           string `json:"chat"`
		ResolvedTarget string `json:"resolved_target"`
		Conversation   string `json:"conversation"`
		Ref            string `json:"ref"`
		Thread         string `json:"thread"`
		TargetKind     string `json:"target_kind"`
		ChatScope      string `json:"chat_scope"`
	}
	parsed := len(rawTarget) > 0 && json.Unmarshal(rawTarget, &meta) == nil
	if parsed {
		var threadFeed string
		if _, f, ok := parseChatThreadScoped(meta.Thread); ok {
			threadFeed = f
		}
		if chatIDExcludedByVis(visCfg, channel, connector, "", trimmedTarget, meta.Chat, meta.ResolvedTarget, meta.Conversation, meta.Ref, meta.Thread, threadFeed) {
			return false
		}
	} else if chatIDExcludedByVis(visCfg, channel, connector, "", trimmedTarget) {
		return false
	}
	if directExcluded || visAppliesDirect(visCfg, channel, connector, "") {
		if !parsed {
			return false
		}
		if meta.TargetKind == "group" || meta.ChatScope == "group" {
			return true
		}
		if meta.TargetKind == "" && meta.ChatScope == "" && targetChat != nil && targetChat.Kind == "group" {
			return true
		}
		return false
	}
	return true
}

func inboxItemMatchesAccount(
	source, account string,
	lark *struct {
		AccountID int    `json:"account_id"`
		OLAccount int    `json:"ol_account"`
		FeedID    string `json:"feed_id"`
		IsGroup   bool   `json:"is_group"`
	},
	mail *struct {
		AccountID string `json:"account_id"`
		Thread    string `json:"thread"`
	},
	wantAccount string,
) bool {
	want := strings.TrimSpace(wantAccount)
	effAcct := strings.TrimSpace(account)
	isNonDefaultLark := false
	if lark != nil {
		if lark.OLAccount > 1 {
			isNonDefaultLark = true
			if effAcct == "" || isDefaultInboxAccount(source, effAcct) {
				effAcct = strconv.Itoa(lark.OLAccount)
			}
		} else if lark.AccountID > 1 {
			isNonDefaultLark = true
			if effAcct == "" || isDefaultInboxAccount(source, effAcct) {
				effAcct = strconv.Itoa(lark.AccountID)
			}
		}
	}
	if mail != nil && strings.TrimSpace(mail.AccountID) != "" {
		effAcct = strings.TrimSpace(mail.AccountID)
	}
	if want != "" {
		// Explicit account requested: fail closed, require exact non-empty match.
		if effAcct == "" {
			return false
		}
		if effAcct == want {
			return true
		}
		if lark != nil {
			if lark.OLAccount > 0 && strconv.Itoa(lark.OLAccount) == want {
				return true
			}
			if lark.AccountID > 0 && strconv.Itoa(lark.AccountID) == want {
				return true
			}
		}
		return false
	}
	// Default account requested: reject items belonging to an explicit non-default account.
	if isNonDefaultLark {
		return false
	}
	return effAcct == "" || isDefaultInboxAccount(source, effAcct)
}

func isDefaultInboxAccount(source, acct string) bool {
	switch strings.ToLower(strings.TrimSpace(acct)) {
	case "", "default", "1", "primary":
		return true
	case "feishu", "lark":
		src := strings.ToLower(strings.TrimSpace(source))
		return larkfamily.IsSource(src) || src == "feishu" || src == ""
	default:
		return false
	}
}

func urlGuardTargetForms(channel, target, sourceAccount string) []string {
	var forms []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !slices.Contains(forms, s) {
			forms = append(forms, s)
		}
	}
	add(target)
	addScopedForms := func(baseFeed string) {
		add("chat:" + baseFeed)
		if sourceAccount != "" {
			add("chat:" + sourceAccount + ":" + baseFeed)
		} else {
			add("chat:1:" + baseFeed)
			add("chat:default:" + baseFeed)
		}
	}
	if threadAcct, feed, ok := parseChatThreadScoped(target); ok && feed != "" {
		if threadAcct == "" || threadAcct == sourceAccount || (sourceAccount == "" && isDefaultInboxAccount("lark", threadAcct)) {
			add(feed)
			addScopedForms(feed)
		}
	} else {
		addScopedForms(target)
	}
	for _, src := range urlGuardChannelSources(channel) {
		add(src + ":chat:" + target)
	}
	return forms
}

// parseChatThreadScoped parses "chat:<feed>", "chat:<acct>:<feed>", or "<conn>:chat:<feed>[:<msg>]".
// Unlike larkfamily.Chat, it returns the explicit account prefix (if any) so foreign account
// prefixes cannot be silently stripped to collide with default-account targets.
func parseChatThreadScoped(raw string) (threadAcct, feed string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", false
	}
	if rest, hasChat := strings.CutPrefix(s, "chat:"); hasChat && rest != "" {
		if a, f, two := strings.Cut(rest, ":"); two {
			if f == "" {
				return "", "", false
			}
			return a, f, true
		}
		return "", rest, true
	}
	if chat := outboundvoice.MessageTarget(s); chat != "" {
		return "", chat, true
	}
	return "", "", false
}

func matchesChatTargetScoped(candidate, target, wantAccount string) bool {
	cand := strings.TrimSpace(candidate)
	if cand == "" {
		return false
	}
	wantAcct := strings.TrimSpace(wantAccount)
	tgtAcct, tgtFeed, tgtParsed := parseChatThreadScoped(target)
	if !tgtParsed {
		tgtFeed = target
	}
	if candAcct, candFeed, candParsed := parseChatThreadScoped(cand); candParsed {
		// Enforce explicit thread account prefix isolation.
		if candAcct != "" {
			if wantAcct != "" {
				if candAcct != wantAcct {
					return false
				}
			} else if tgtAcct != "" {
				if candAcct != tgtAcct {
					return false
				}
			} else if !isDefaultInboxAccount("lark", candAcct) {
				return false
			}
		}
		return candFeed == target || (tgtFeed != "" && candFeed == tgtFeed)
	}
	return cand == target || (tgtFeed != "" && cand == tgtFeed)
}

// inboxItemHasMergedProvenance reports whether an inbox item is a merged member, an active
// merged survivor, or an undone/legacy survivor whose stored context/preview may still retain
// text from other chats, sources, accounts, or visibility-excluded members.
func inboxItemHasMergedProvenance(
	source, mergedInto, preMergeTier, mergeTitle, titleBy string,
	mergedFrom, visContentRefs []json.RawMessage,
	replyContentSources []string,
	chain []struct {
		Kind string `json:"kind"`
	},
) bool {
	if mergedInto != "" || len(mergedFrom) > 0 || len(visContentRefs) > 0 ||
		preMergeTier != "" || mergeTitle != "" || titleBy == "merged" {
		return true
	}
	if len(replyContentSources) > 1 {
		return true
	}
	trimmedSrc := strings.TrimSpace(source)
	for _, src := range replyContentSources {
		if s := strings.TrimSpace(src); s != "" && s != trimmedSrc {
			return true
		}
	}
	for _, entry := range chain {
		if entry.Kind == "merged" {
			return true
		}
	}
	return false
}

func isLarkFamilyChannel(channel string) bool {
	ch := strings.ToLower(strings.TrimSpace(channel))
	return larkfamily.IsSource(ch) || ch == "feishu" || ch == "larkx"
}

func urlGuardChannelSources(channel string) []string {
	ch := strings.ToLower(strings.TrimSpace(channel))
	if ch == "" {
		return nil
	}
	if larkfamily.IsSource(ch) || ch == "feishu" {
		out := slices.Clone(larkfamily.Connectors())
		if !slices.Contains(out, ch) {
			out = append(out, ch)
		}
		return out
	}
	out := []string{ch}
	if canon := canonicalKBSource(ch); canon != "" && canon != ch {
		out = append(out, canon)
	}
	return out
}

// extractHumanURLsNewestFirst extracts URLs from a chat transcript newest-message-first,
// skipping lines authored by bot/assistant speakers (matching context.go's speaker filter).
func extractHumanURLsNewestFirst(raw string) []string {
	if !textfmt.HasHTTPURL(raw) {
		return nil
	}
	type msgBlock struct {
		bot  bool
		text strings.Builder
	}
	var blocks []msgBlock
	open := false
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, "## ") || strings.TrimSpace(line) == "…" {
			open = false
			continue
		}
		if strings.HasPrefix(line, "- ") {
			body := strings.TrimSpace(line[2:])
			if len(body) >= 6 && body[2] == ':' && body[5] == ' ' {
				body = strings.TrimSpace(body[6:])
			}
			bot := false
			if idx := strings.Index(body, ":"); idx > 0 && !strings.HasPrefix(body[idx:], "://") && utf8.RuneCountInString(body[:idx]) <= 48 {
				sender := strings.ToLower(strings.TrimSpace(body[:idx]))
				if isBotSenderName(sender) {
					bot = true
				} else {
					body = strings.TrimSpace(body[idx+1:])
				}
			}
			blocks = append(blocks, msgBlock{bot: bot})
			blocks[len(blocks)-1].text.WriteString(body)
			open = true
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if open && len(blocks) > 0 {
			blocks[len(blocks)-1].text.WriteByte('\n')
			blocks[len(blocks)-1].text.WriteString(trimmed)
		} else {
			// Plain non-bulleted context line (e.g., "Alice: see https://...").
			bot := false
			body := trimmed
			if idx := strings.Index(body, ":"); idx > 0 && !strings.HasPrefix(body[idx:], "://") && utf8.RuneCountInString(body[:idx]) <= 48 &&
				!strings.HasPrefix(strings.ToLower(body[:idx]), "http") {
				sender := strings.ToLower(strings.TrimSpace(body[:idx]))
				if isBotSenderName(sender) {
					bot = true
				}
			}
			blocks = append(blocks, msgBlock{bot: bot})
			blocks[len(blocks)-1].text.WriteString(body)
		}
	}
	var out []string
	for i := len(blocks) - 1; i >= 0; i-- {
		if blocks[i].bot {
			continue
		}
		txt := blocks[i].text.String()
		if !textfmt.HasHTTPURL(txt) {
			continue
		}
		out = append(out, textfmt.ExtractHTTPURLs(txt)...)
	}
	return out
}
