// Package triage decides, for every chat-day, whether the curator reads it, how much of it, and how urgently.
// Deterministic rules come first and cost nothing; what they cannot place goes to a small model that sees only the
// head and the tail of the day. It only decides what the curator reads: the hub's own archive is not touched.
//
// Precedence: the user's pins and blocks > the rules > the model's tag > the default.
package triage

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

// Actions.
const (
	Include    = "include"     // the whole day
	Window     = "window"      // only the lines around the owner's mentions and messages
	DigestOnly = "digest_only" // background: counted for the week, not digested daily
	Drop       = "drop"
	AI         = "ai" // the rules cannot tell: ask the model
)

// Rule ids used for triage routing.
const (
	RPin       = "R0_pinned"
	RBlock     = "R1_blocked"
	RDM        = "R2_dm"
	RMention   = "R3_mention"
	RActive    = "R5_owner_active"
	RSilent    = "R6_silent_group" // no longer given (3.3): replaced by RIntersect / RNoIntersect
	RAllOnly   = "R8_at_all_only"
	RHubRanked = "R9_hub_ranked" // no longer given for groups (3.3)
	MBulk      = "M1_bulk_mail"
	MMine      = "M2_owner_thread"
	MOther     = "M3_other_mail"
	MFinance   = "M4_finance_mail"
	BBot       = "B1_bot"
	GCode      = "G1_code_review"
	RSmall     = "S0_small_volume"
	RPrivate   = "P0_private"
	DMeeting   = "D1_meeting"
	DEvent     = "D2_event"
	DDoc       = "D3_doc"
	RPersona   = "C1_persona_conversation"
	// With tiers (Config.Tiers):
	RParticipant = "R4_participant" // the owner wrote in the group within engaged_days: read whole, engaged
	RBackground  = "R7_background"  // no longer given (3.3): a quiet group is read for the lines that intersect
	RNoise       = "N1_noise"       // a group whose day is only bots, alerts or one sender's broadcast: skipped
	// RIntersect: a group the user is quiet in, read for the lines whose speaker is resolved and who has dealings with
	// the user (3.3): the user's contacts, or lines naming the user, the user's projects or contacts.
	RIntersect = "R10_intersect"
	// RNoIntersect: nothing left of such a day: every speaker unresolved, or no dealings with the user.
	RNoIntersect = "N2_no_intersection"
)

// Tiers say which layers a unit may give (docs/extensions/enkeep-memory.md "Tiers"): every layer from the user's
// own conversations; in the groups the user takes part in, only what concerns the user; from the rest, entities.
const (
	TierOwn        = "own"        // the user's own conversations: DMs, Persona, the user's mail and reviews; every layer
	TierEngaged    = "engaged"    // groups the user takes part in, mention windows, other mail, documents: what concerns the user
	TierCode       = "code"       // code review and issues: the user's own judgements and practices; no progress facts or relations
	TierBackground = "background" // groups the user keeps quiet in, muted, folded or done: entities and their relations only
)

// Config is the part of the settings the rules use.
type Config struct {
	// Tiers turns on the tiers: a unit is given one, and the background groups are read for entities instead of
	// being skipped or read whole. Off: the rules as before tiers, every unit giving every layer.
	Tiers          bool
	EngagedDays    int // the owner wrote in a group within this many days: the group is one the owner takes part in
	NoiseMembers   int // unused since 3.3: a big group is not noise for being big
	ActivityDays   int
	MentionWindow  int
	AdmitAllBelow  int // tokens: a day this small is read whole, rules aside (pins and blocks still apply)
	AIMinRelevance int
	PinChats       []string
	BlockChats     []string
	BlockSenders   []string
	BulkDomains    []string
	Private        []string // lines containing any of these are never read
}

// Chat is what the rules know about a unit of one day: a chat's messages, or a document, meeting, event or
// recording that changed that day. Every source goes through the same rules; the source and kind are features.
type Chat struct {
	Entity        string // chats | docs | meetings | events | recordings
	Meta          kbsrc.Meta
	Lines         []norm.Line
	OwnerRecently bool // the owner wrote in it within ActivityDays before this day
	// OwnerLast: how many days before this day the owner last wrote in the chat, within EngagedDays (0: not within).
	OwnerLast  int
	OwnerNames []string
	// Who is each line's resolved speaker (internal/speaker): entry.WhoSelf, "person:<id>" or "" (unresolved). Nil:
	// not resolved, and any named human speaker counts as resolved.
	Who map[int]string
	// Contacts are the people on the intersection list ("person:<id>").
	Contacts map[string]bool
	// Topics are names whose mention makes a line the user's business: the user's projects and their aliases, and the
	// names of the people on the intersection list.
	Topics []string
}

// Decision is the verdict on one chat-day.
type Decision struct {
	Chat   string
	Name   string
	Kind   string
	Rule   string
	Action string
	Tier   string // with tiers: TierOwn, TierEngaged or TierBackground (empty when tiers are off, or dropped)
	Score  float64
	Shown  map[int]bool // line numbers the curator may read
	Tokens int          // estimated tokens of the shown lines
	Reason string
}

var (
	noreply     = regexp.MustCompile(`(?i)no-?reply|do-?not-?reply|notifications?@|alerts?@|newsletter|mailer-daemon|marketing@|news@|bounce`)
	atAll       = regexp.MustCompile(`(?i)@(所有人|全体成员|all|everyone|here)\b?`)
	mailAddr    = regexp.MustCompile(`[A-Za-z0-9._%+-]+@([A-Za-z0-9.-]+\.[A-Za-z]{2,})`)
	defaultBulk = []string{"mailchimp.com", "sendgrid.net", "mailgun.org", "amazonses.com", "list-manage.com", "substack.com", "medium.com", "linkedin.com", "facebookmail.com", "twitter.com", "x.com", "quora.com", "pinterest.com"}

	// check event placeholder / routine recurring meeting patterns (no note/content -> DigestOnly).
	eventPlaceholderRe = regexp.MustCompile(`(?i)^\s*(?:` +
		`focus(\s+time|\s+block)?|hold|busy|block(ed)?|tentative|lunch|dinner|break|ooo|out\s+of\s+office|pto|vacation|leave|` +
		`(daily|weekly|bi-?weekly|monthly|team|staff|all[- ]hands)?\s*(standup|stand-up|sync|check[- ]?in|meeting|catch[- ]?up|huddle)|` +
		`占位|忙碌|勿扰|专注时间|午休|午餐|吃饭|休假|请假|外出|团建|` +
		`(每日|每周|双周|月度|团队|部门|组内|全员)?(例会|周会|周例会|站会|早会|晨会|同步会|对齐会|碰头会)` +
		`)\s*$`)
	eventOneOnOneRe = regexp.MustCompile(`(?i)(?:1\s*[:/on-]\s*1|one[- ]on[- ]one|一对一|\b(?:with|w/|sync\s+with)\s+[\p{L}][\p{L}\p{N}._-]{1,24}|(?:与|和)\s*[\p{L}][\p{L}\p{N}._-]{1,20}\s*(?:1[:/]1|对齐|沟通|讨论|复盘|评审|面谈|sync))`)

	// check finance/billing mail channel vs spam/OTP/logistics guards.
	mailOTPRe = regexp.MustCompile(`(?i)验证码|动态码|校验码|安全码|一次性密码|登录验证|手机验证|邮箱验证|` +
		`\b(?:verification|security|login|sign[- ]?in|one[- ]?time|auth(?:entication)?|pass)\s*code\b|\botp\b|\b2fa\b|` +
		`\byour\s+(?:security\s+|verification\s+|login\s+)?code\s+is\b|\bcode\s+expires\s+in\b`)
	mailMarketingRe = regexp.MustCompile(`(?i)限时优惠|全场.{0,6}折|立减|优惠券|代金券|促销|特惠|满减|秒杀|开卡礼|办卡送|申请信用卡|好礼相送|退订请点击|` +
		`\b(?:flash\s+sale|limited[- ]time\s+offer|special\s+offer|promo(?:tion(?:al)?)?\s+code|discount\s+code|coupon|save\s+\d+%|\d+%\s*off|black\s+friday|cyber\s+monday|pre[- ]?approved|apply\s+now|exclusive\s+deals?)\b`)
	mailLogisticsRe = regexp.MustCompile(`(?i)订单已发货|包裹已发出|快递已签收|运单号|物流更新|配送中|派送中|已出库|快件已到达|` +
		`\b(?:order\s+has\s+been\s+shipped|has\s+shipped|order\s+shipped|out\s+for\s+delivery|package\s+(?:arrived|delivered)|tracking\s+number|shipment\s+(?:update|confirmation|dispatched))\b`)
	mailFinanceStrongRe = regexp.MustCompile(`(?i)信用卡账单|电子账单|月度账单|本期账单|对账单|账单已出|账单通知|账单明细|银行账单|月结单|结单|` +
		`还款日|最后还款日|到期还款|最低还款|自动还款|还款成功|还款提醒|扣款成功|扣款失败|自动扣款|代扣通知|入账通知|入账提醒|动账提醒|账户变动|交易提醒|` +
		`电子发票|增值税发票|发票已开具|发票通知|水电费账单|电费账单|燃气账单|宽带账单|话费账单|物业费账单|房租账单|保费|续保|保单账单|缴费通知|欠费提醒|应付金额|账单金额|` +
		`订阅续费|自动续费|续费通知|续费成功|续费失败|续费提醒|会员续费|订阅账单|订阅扣款|即将续费|即将扣费|计费周期|` +
		`\b(?:monthly|credit\s+card|bank|account|billing)\s+statement\b|\bstatement\s+(?:is\s+)?(?:ready|available)\b|` +
		`\b(?:billing|payment)\s+(?:statement|summary|notice|cycle|reminder|due|failed|received|confirmed|processed|scheduled)\b|` +
		`\b(?:payment\s+due|minimum\s+payment|auto[- ]?pay|direct\s+deposit|wire\s+transfer|amount\s+due|total\s+due|bill\s+pay)\b|` +
		`\b(?:invoice|payment\s+receipt|receipt\s+for\s+your\s+payment|your\s+bill\s+(?:is\s+)?(?:ready|due|available)|utility\s+bill)\b|` +
		`\b(?:insurance\s+(?:bill|premium|renewal|policy)|tax\s+(?:document|statement|form|1099|w-?2))\b|` +
		`\b(?:subscription\s+(?:renewal|renewed|billing|invoice|receipt|payment|will\s+renew|canceled|cancelled|expiring)|auto[- ]?renew(?:al)?|upcoming\s+renewal|renewal\s+notice|recurring\s+payment|billing\s+cycle)\b|` +
		`\byour\s+(?:plan|membership|subscription)\s+(?:will\s+)?renew\b`)
	mailBillingSenderRe = regexp.MustCompile(`(?i)\b(?:billing|statements?|invoices?|payments?|billpay|cardservices?|creditcard|banking|finance|treasury|accounts?)@|@(?:[a-z0-9-]+\.)*(?:bank|credit|card|billing|payroll|finance|insurance)[a-z0-9.-]*\.[a-z]{2,}`)
	mailFinanceSoftRe   = regexp.MustCompile(`(?i)账单|发票|还款|扣款|入账|续费|保费|对账|\b(?:bill|statement|payment|charge|charged|renew(?:al)?|due\s+date|account\s+balance|amount\s+due)\b`)
)

// Decide applies the rules to one chat-day, and with tiers gives the unit its tier.
func Decide(c Chat, cfg Config) Decision {
	d := decide(c, cfg)
	if cfg.Tiers && d.Action != Drop {
		d.Tier = tierOf(d, c)
	}
	return d
}

// tierOf is the tier of an admitted unit, by the rule that admitted it.
func tierOf(d Decision, c Chat) string {
	switch d.Rule {
	case RPin, RPersona, RDM, MMine:
		return TierOwn
	case GCode:
		return TierCode
	case BBot:
		if d.Action == Include && slices.ContainsFunc(c.Lines, func(l norm.Line) bool { return l.Speaker == norm.Me }) {
			return TierOwn // the user's own conversation with a bot
		}
		return TierBackground
	case RActive, RMention, RParticipant, RIntersect, MOther, MFinance, DMeeting, DEvent, DDoc:
		return TierEngaged
	}
	return TierBackground
}

func decide(c Chat, cfg Config) Decision {
	m := c.Meta
	d := Decision{Chat: m.ID, Name: m.Name, Kind: m.Kind, Shown: map[int]bool{}}
	lines := privateFiltered(c.Lines, cfg.Private)
	all := func() {
		for _, l := range lines {
			d.Shown[l.N] = true
		}
	}
	set := func(rule, action string, score float64, reason string) Decision {
		d.Rule, d.Action, d.Score, d.Reason = rule, action, score, reason
		if action == Include || action == AI || action == DigestOnly {
			all()
		}
		d.Tokens = tokens(lines, d.Shown)
		if score > 0 && action != Drop {
			d.Score = score + float64(m.Relevance)*0.3
		}
		return d
	}
	if BlockedChat(cfg.BlockChats, m.ID, m.Name) {
		return set(RBlock, Drop, 0, "你屏蔽了这个会话")
	}
	if listed(cfg.PinChats, m.ID, m.Name) {
		return set(RPin, Include, 100, "你钉住了这个会话")
	}
	ownerToday := 0
	mentions := []int{}
	allOnly := true
	for _, l := range lines {
		if l.Speaker == norm.Me {
			ownerToday++
		}
		if mentionsOwner(l.Body, c.OwnerNames) {
			mentions = append(mentions, l.N)
		}
		if !atAll.MatchString(l.Body) {
			allOnly = false
		}
	}
	if len(lines) == 0 {
		return set(RPrivate, Drop, 0, "当天没有可读的消息")
	}
	if blockedSender(lines, cfg.BlockSenders) && ownerToday == 0 {
		return set(RBlock, Drop, 0, "发件人在你的屏蔽名单里")
	}
	switch c.Entity {
	case "meetings", "recordings":
		return set(DMeeting, Include, 65, "会议 / 录音纪要")
	case "events":
		if m.Relevance >= cfg.AIMinRelevance || m.Importance == "P0" || m.Importance == "P1" {
			return set(DEvent, Include, 55, "重要日程")
		}
		if ok, reason := eventHasSubstance(c, lines); ok {
			return set(DEvent, Include, 48, reason)
		}
		return set(DEvent, DigestOnly, 15, "普通日程：只进周级")
	case "docs":
		hasContent := meaningfulText(m.Content) || hasLabeledLine(lines, "正文：")
		strongSig := hasStrongDocSignal(m.Signals)
		viewedOnly := isViewedOnlyDoc(m.Signals)
		switch {
		case viewedOnly && !hasContent && m.Importance != "P0" && m.Importance != "P1":
			return set(DDoc, DigestOnly, 15, "仅浏览且无正文的文档：降级防噪")
		case strongSig && hasContent:
			return set(DDoc, Include, 65, "含正文且本人参与/被提及的文档")
		case strongSig:
			return set(DDoc, Include, 58, "本人创作或被提及的文档")
		case hasContent:
			return set(DDoc, Include, 55, "含正文的文档")
		case m.Relevance >= 40 || m.Importance == "P0" || m.Importance == "P1" || m.Importance == "P2":
			return set(DDoc, Include, 55, "和你相关的文档")
		default:
			return set(DDoc, AI, 0, "文档，交给模型判断")
		}
	}
	isCode := m.Source == "github" || strings.HasPrefix(m.ID, "github-") || strings.HasPrefix(m.ID, "gh-")
	persona := m.Source == "persona" || strings.HasPrefix(m.ID, "persona-")
	switch {
	case persona:
		// The user's own conversation with the assistant: the closest thing to the user thinking aloud.
		return set(RPersona, Include, 90, "你和 Persona 助手的对话")
	case isCode:
		return set(GCode, Include, 60, "和你有关的代码评审 / issue")
	case m.Kind == "dm":
		return set(RDM, Include, 80, "私聊")
	case m.Kind == "mail":
		if ownerToday > 0 || m.Mine {
			return set(MMine, Include, 70, "你参与的邮件往来")
		}
		if !userBulkDomain(m, lines, cfg.BulkDomains) && isFinanceBillingMail(m, lines) {
			return set(MFinance, Include, 55, "账单 / 财务周期通知邮件")
		}
		if bulkMail(m, lines, cfg.BulkDomains) || isMailSpamNoise(lines) {
			return set(MBulk, Drop, 0, "群发 / 通知类邮件")
		}
		return set(MOther, AI, 0, "其他邮件，交给模型分类")
	case m.Kind == "bot":
		if ownerToday > 0 {
			return set(BBot, Include, 50, "你和机器人的对话")
		}
		return set(BBot, AI, 0, "机器人消息，交给模型判断")
	}
	// Groups.
	if cfg.Tiers {
		return groupTiered(c, cfg, lines, ownerToday, mentions, allOnly, set, &d)
	}
	if ownerToday > 0 || c.OwnerRecently {
		d2 := set(RActive, Include, 60, fmt.Sprintf("你最近 %d 天在群里发过言", cfg.ActivityDays))
		if ownerToday >= 3 {
			d2.Score += 10
		}
		return d2
	}
	if len(mentions) > 0 {
		for _, n := range mentions {
			for _, l := range lines {
				if l.N >= n-cfg.MentionWindow*2 && l.N <= n+cfg.MentionWindow*2 && within(lines, n, l.N, cfg.MentionWindow) {
					d.Shown[l.N] = true
				}
			}
		}
		return set(RMention, Window, 75, fmt.Sprintf("当天有人提到你：只读前后各 %d 条", cfg.MentionWindow))
	}
	if allOnly {
		return set(RAllOnly, DigestOnly, 20, "只有 @所有人 的通知")
	}
	return intersect(c, lines, set, &d)
}

// SmallDay: when everything admitted or undecided that day is below the threshold, read it all (light users never
// need to tune anything). Blocks, bulk mail and private lines still stay out.
func SmallDay(ds []Decision, cfg Config) bool {
	if cfg.AdmitAllBelow <= 0 {
		return false
	}
	total := 0
	for _, d := range ds {
		if d.Rule != RBlock && d.Rule != MBulk && d.Rule != RPrivate {
			total += d.Tokens
		}
	}
	return total <= cfg.AdmitAllBelow
}

// Order sorts admitted chat-days by score, most valuable first (the order the daily run digests them in).
func Order(ds []Decision) {
	sort.SliceStable(ds, func(i, j int) bool { return ds[i].Score > ds[j].Score })
}

// Head is what the model sees of an undecided day: the first 20 and the last 10 lines.
func Head(lines []norm.Line, shown map[int]bool) (head []norm.Line, skipped int) {
	var vis []norm.Line
	for _, l := range lines {
		if shown[l.N] {
			vis = append(vis, l)
		}
	}
	if len(vis) <= 30 {
		return vis, 0
	}
	return append(slices.Clone(vis[:20]), vis[len(vis)-10:]...), len(vis) - 30
}

// Fingerprint is what makes a cached tag stale: the chat's signals, not its text.
func Fingerprint(c Chat, d Decision) string {
	return fmt.Sprintf("%s|%s|%d|%s|%d", d.Rule, c.Meta.Kind, c.Meta.Relevance, c.Meta.Importance, len(c.Meta.People)/10)
}

// BlockedChat reports whether a chat id or display name matches the block list.
// Callers that admit conversations outside Decide must use this same matcher.
// Unlike the legacy pin-list matcher, id comparison ignores surrounding
// whitespace and case; display-name rules are identical.
func BlockedChat(block []string, id, name string) bool {
	id = strings.TrimSpace(id)
	for _, raw := range block {
		s := strings.TrimSpace(raw)
		if s != "" && (strings.EqualFold(s, id) || chatNameMatches(s, name)) {
			return true
		}
	}
	return false
}

func listed(list []string, id, name string) bool {
	for _, s := range list {
		s = strings.TrimSpace(s)
		if s != "" && (s == id || chatNameMatches(s, name)) {
			return true
		}
	}
	return false
}

func chatNameMatches(s, name string) bool {
	return norm.Q(s) == norm.Q(name) || (len([]rune(s)) >= 4 && norm.Contains(name, s))
}

// mentionsOwner: an @-mention of one of the owner's names, or the owner's real name written out. Generic words the
// hub or the configuration may list as a name ("用户", "我", "owner") never count, whatever list they come in: they
// are in half the lines of any group (voice.Mentions).
func mentionsOwner(body string, names []string) bool { return voice.Mentions(body, names) }

// BlockedSender reports whether one speaker label matches the sender block list.
// The canonical equality and case-insensitive substring rules are shared by the
// regular triage decision, fast-path filtering and the history lane.
func BlockedSender(speaker string, block []string) bool {
	for _, raw := range block {
		b := strings.TrimSpace(raw)
		if b != "" && (norm.Q(b) == norm.Q(speaker) || strings.Contains(strings.ToLower(speaker), strings.ToLower(b))) {
			return true
		}
	}
	return false
}

func blockedSender(lines []norm.Line, block []string) bool {
	if len(block) == 0 {
		return false
	}
	for _, l := range lines {
		if l.Speaker == norm.Me {
			continue
		}
		if !BlockedSender(l.Speaker, block) {
			return false
		}
	}
	return true
}

func bulkMail(m kbsrc.Meta, lines []norm.Line, extra []string) bool {
	hay := strings.ToLower(m.ID + " " + m.Name)
	for _, l := range lines {
		hay += " " + strings.ToLower(l.Speaker)
	}
	if noreply.MatchString(hay) {
		return true
	}
	domains := append(slices.Clone(defaultBulk), extra...)
	for _, a := range mailAddr.FindAllStringSubmatch(hay, -1) {
		for _, dm := range domains {
			dm = strings.ToLower(strings.TrimSpace(dm))
			if dm != "" && (a[1] == dm || strings.HasSuffix(a[1], "."+dm)) {
				return true
			}
		}
	}
	for _, dm := range extra {
		dm = strings.ToLower(strings.TrimSpace(dm))
		if dm != "" && strings.Contains(hay, dm) {
			return true
		}
	}
	return false
}

// userBulkDomain reports whether the mail matches an explicitly user-configured BulkDomains entry.
func userBulkDomain(m kbsrc.Meta, lines []norm.Line, extra []string) bool {
	if len(extra) == 0 {
		return false
	}
	hay := strings.ToLower(m.ID + " " + m.Name)
	for _, l := range lines {
		hay += " " + strings.ToLower(l.Speaker)
	}
	for _, a := range mailAddr.FindAllStringSubmatch(hay, -1) {
		for _, dm := range extra {
			dm = strings.ToLower(strings.TrimSpace(dm))
			if dm != "" && (a[1] == dm || strings.HasSuffix(a[1], "."+dm)) {
				return true
			}
		}
	}
	for _, dm := range extra {
		dm = strings.ToLower(strings.TrimSpace(dm))
		if dm != "" && strings.Contains(hay, dm) {
			return true
		}
	}
	return false
}

// isFinanceBillingMail identifies structured bank, credit card, bill, invoice, statement, payment, or recurring
// subscription cycle notifications (even from noreply/alerts/notifications addresses), while strictly excluding
// OTP/verification codes, promotional marketing, and pure shipping/logistics notifications.
func isFinanceBillingMail(m kbsrc.Meta, lines []norm.Line) bool {
	var senderB, bodyB strings.Builder
	senderB.WriteString(m.ID)
	senderB.WriteByte(' ')
	senderB.WriteString(m.Name)
	if m.Title != "" && m.Title != m.Name {
		bodyB.WriteString(m.Title)
		bodyB.WriteByte('\n')
	}
	for _, l := range lines {
		if l.Speaker != "" {
			senderB.WriteByte(' ')
			senderB.WriteString(l.Speaker)
		}
		bodyB.WriteString(l.Body)
		bodyB.WriteByte('\n')
	}
	senderHay := senderB.String()
	text := m.Name + "\n" + bodyB.String()
	if mailOTPRe.MatchString(text) || mailMarketingRe.MatchString(text) {
		return false
	}
	if mailLogisticsRe.MatchString(text) && !mailFinanceStrongRe.MatchString(text) {
		return false
	}
	if mailFinanceStrongRe.MatchString(text) {
		return true
	}
	return mailBillingSenderRe.MatchString(senderHay) && mailFinanceSoftRe.MatchString(text)
}

// isMailSpamNoise catches verification/OTP codes and shipping/logistics notifications even when the sender address
// does not contain noreply/alerts.
func isMailSpamNoise(lines []norm.Line) bool {
	var bodyB strings.Builder
	for _, l := range lines {
		bodyB.WriteString(l.Body)
		bodyB.WriteByte('\n')
	}
	body := bodyB.String()
	return mailOTPRe.MatchString(body) || mailLogisticsRe.MatchString(body)
}

func meaningfulText(s string) bool {
	t := strings.ToLower(strings.TrimSpace(s))
	switch t {
	case "", "-", "--", "none", "n/a", "na", "tbd", "无", "暂无", "空":
		return false
	}
	return true
}

func hasLabeledLine(lines []norm.Line, prefixes ...string) bool {
	for _, l := range lines {
		b := strings.TrimSpace(l.Body)
		for _, p := range prefixes {
			if rest, ok := strings.CutPrefix(b, p); ok && meaningfulText(rest) {
				return true
			}
		}
	}
	return false
}

func hasStrongDocSignal(signals []string) bool {
	for _, s := range signals {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "authored", "mentions", "comment_mentions":
			return true
		}
	}
	return false
}

func isViewedOnlyDoc(signals []string) bool {
	if len(signals) == 0 {
		return false
	}
	seenViewed := false
	for _, s := range signals {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "":
			continue
		case "viewed":
			seenViewed = true
		default:
			return false
		}
	}
	return seenViewed
}

// eventHasSubstance decides whether a normal calendar event carries real attendee/project context or non-empty
// note/content worth daily inclusion (TierEngaged), while keeping pure placeholders and empty routine syncs in
// DigestOnly.
func eventHasSubstance(c Chat, lines []norm.Line) (bool, string) {
	m := c.Meta
	if meaningfulText(m.Note) || meaningfulText(m.Content) || hasLabeledLine(lines, "备注：", "正文：") {
		return true, "含备注或正文的日程"
	}
	title := strings.TrimSpace(m.Title)
	if title == "" {
		title = strings.TrimSpace(m.Name)
	}
	if title == "" || eventPlaceholderRe.MatchString(title) {
		return false, ""
	}
	if len(m.Projects) > 0 {
		return true, "关联项目的日程"
	}
	if len(c.Topics) > 0 && voice.Mentions(title, c.Topics) {
		return true, "标题含项目或联系人的日程"
	}
	for _, att := range m.Attendees {
		if att = strings.TrimSpace(att); att != "" && !voice.Generic(att) && voice.Mentions(title, []string{att}) {
			return true, "标题含参会人的日程"
		}
	}
	if eventOneOnOneRe.MatchString(title) {
		return true, "含参会人的一对一日程"
	}
	if len(m.People) > 0 {
		return true, "含参会人的日程"
	}
	return false, ""
}

// PrivateLine reports whether one line body contains any configured privacy
// keyword. Empty keywords are ignored. Callers that admit lines outside the
// main Decide path must use this same predicate so filtering cannot diverge.
func PrivateLine(body string, private []string) bool {
	for _, p := range private {
		if p != "" && norm.Contains(body, p) {
			return true
		}
	}
	return false
}

func privateFiltered(lines []norm.Line, private []string) []norm.Line {
	if len(private) == 0 {
		return lines
	}
	out := lines[:0:0]
	for _, l := range lines {
		if !PrivateLine(l.Body, private) {
			out = append(out, l)
		}
	}
	return out
}

// within: line b is at most w messages away from line a (by position, not by file line number, since a message
// may span several file lines).
func within(lines []norm.Line, a, b, w int) bool {
	ia, ib := -1, -1
	for i, l := range lines {
		if l.N == a {
			ia = i
		}
		if l.N == b {
			ib = i
		}
	}
	if ia < 0 || ib < 0 {
		return false
	}
	d := ia - ib
	if d < 0 {
		d = -d
	}
	return d <= w
}

func tokens(lines []norm.Line, shown map[int]bool) int {
	t := 0
	for _, l := range lines {
		if shown[l.N] {
			t += norm.Tokens(l.Speaker+": "+l.Body) + 4
		}
	}
	return t
}

// groupTiered places a group's day with tiers on: the user's own groups are read whole; a mention is read around it;
// the rest is read for entities only, and skipped whole when the day is nothing but feeds, alerts or a big crowd's
// chatter. A group the owner muted, folded away or marked done counts as one the owner keeps quiet in, unless the
// owner wrote in it that day or was named.
func groupTiered(c Chat, cfg Config, lines []norm.Line, ownerToday int, mentions []int, allOnly bool,
	set func(rule, action string, score float64, reason string) Decision, d *Decision) Decision {
	m := c.Meta
	flagged := m.Muted || m.Collapsed || m.Done
	switch {
	case ownerToday > 0:
		out := set(RActive, Include, 60, "你今天在群里发过言")
		if ownerToday >= 3 {
			out.Score += 10
		}
		return out
	case !flagged && c.OwnerRecently:
		return set(RActive, Include, 60, fmt.Sprintf("你最近 %d 天在群里发过言", cfg.ActivityDays))
	case len(mentions) > 0:
		for _, n := range mentions {
			for _, l := range lines {
				if l.N >= n-cfg.MentionWindow*2 && l.N <= n+cfg.MentionWindow*2 && within(lines, n, l.N, cfg.MentionWindow) {
					d.Shown[l.N] = true
				}
			}
		}
		return set(RMention, Window, 75, fmt.Sprintf("当天有人提到你：只读前后各 %d 条", cfg.MentionWindow))
	case !flagged && c.OwnerLast > 0:
		return set(RParticipant, Include, 45, fmt.Sprintf("你 %d 天前在群里发过言", c.OwnerLast))
	case allOnly:
		return set(RAllOnly, DigestOnly, 20, "只有 @所有人 的通知")
	}
	return intersect(c, lines, set, d)
}

// intersect places a group's day the user kept quiet in (3.3). Chit-chat is not dropped for being chit-chat; only two
// kinds of line are: a speaker that cannot be resolved, and a line with no dealings with the user (its speaker is
// neither the user nor on the intersection list, and it names neither the user, the user's projects nor anyone on
// the list). Bots, alerts, pushes and one sender's announcements are still dropped whole.
func intersect(c Chat, lines []norm.Line, set func(rule, action string, score float64, reason string) Decision, d *Decision) Decision {
	if why := noise(c, lines); why != "" {
		return set(RNoise, Drop, 0, why)
	}
	for _, l := range lines {
		if Intersects(c, l) {
			d.Shown[l.N] = true
		}
	}
	if len(d.Shown) == 0 {
		return set(RNoIntersect, Drop, 0, "说话人认不出，或和你没有交集")
	}
	return set(RIntersect, Window, 30, fmt.Sprintf("你没发言：只读认得出说话人、和你有交集的 %d 条", len(d.Shown)))
}

// Intersects says whether a line of a group the user is quiet in is kept: its speaker resolved, and the speaker the
// user or on the intersection list, or the line naming the user, a project of the user's or someone on the list.
func Intersects(c Chat, l norm.Line) bool {
	if l.Speaker == norm.Me {
		return true
	}
	if l.Speaker == "" || l.Speaker == "?" || l.Speaker == voice.Ghost || l.Speaker == voice.AI || voice.Automated(l.Speaker) {
		return false
	}
	who := l.Speaker
	if c.Who != nil {
		who = c.Who[l.N]
		if who == "" {
			return false // unresolved: never put on anyone, never kept from a group the user is quiet in
		}
		if who == entry.WhoSelf || c.Contacts[who] {
			return true
		}
	}
	if mentionsOwner(l.Body, c.OwnerNames) {
		return true
	}
	for _, t := range c.Topics {
		if voice.Mentions(l.Body, []string{t}) {
			return true
		}
	}
	return false
}

// noise says why a quiet group's day is noise, or "": nothing but automated senders, or a single sender (a feed, an
// alert stream, an announcement). A big group is no longer noise for being big (3.3): its lines go through intersect.
func noise(c Chat, lines []norm.Line) string {
	senders := map[string]bool{}
	humans := map[string]bool{}
	for _, l := range lines {
		if l.Speaker == "" || l.Speaker == norm.Me {
			continue
		}
		senders[l.Speaker] = true
		if !voice.Automated(l.Speaker) {
			humans[l.Speaker] = true
		}
	}
	switch {
	case len(humans) == 0:
		return "只有机器人、报警或推送"
	case len(senders) == 1:
		return "只有一个人在发：推送、报警或公告"
	}
	return ""
}
