package triage

import (
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

var cfg = Config{ActivityDays: 3, MentionWindow: 2, AIMinRelevance: 60}

func lines(ss ...string) []norm.Line {
	var out []norm.Line
	for i, s := range ss {
		out = append(out, norm.Parse(i+3, s))
	}
	return out
}

func TestRules(t *testing.T) {
	owner := []string{"Psi Synthex", "Psi"}
	cases := []struct {
		name   string
		chat   Chat
		cfg    Config
		rule   string
		action string
	}{
		{"dm", Chat{Meta: kbsrc.Meta{ID: "x-1", Kind: "dm"}, Lines: lines("10:00 A: hi there")}, cfg, RDM, Include},
		{"one sender's group", Chat{Meta: kbsrc.Meta{ID: "x-2", Kind: "group", Relevance: 10}, Lines: lines("10:00 A: lunch?")}, cfg, RNoise, Drop},
		{"strangers' group", Chat{Meta: kbsrc.Meta{ID: "x-2b", Kind: "group", Relevance: 10}, Lines: lines("10:00 A: lunch?", "10:01 B: sure")}, cfg, RNoIntersect, Drop},
		{"owner spoke in the last days", Chat{Meta: kbsrc.Meta{ID: "x-3", Kind: "group"}, Lines: lines("10:00 A: lunch?"), OwnerRecently: true}, cfg, RActive, Include},
		{"ranked by the hub, one sender", Chat{Meta: kbsrc.Meta{ID: "x-4", Kind: "group", Relevance: 70}, Lines: lines("10:00 A: lunch?")}, cfg, RNoise, Drop},
		{"at-all only", Chat{Meta: kbsrc.Meta{ID: "x-5", Kind: "group"}, Lines: lines("10:00 A: @所有人 停电")}, cfg, RAllOnly, DigestOnly},
		{"noreply mail", Chat{Meta: kbsrc.Meta{ID: "mail-1", Kind: "mail", Name: "noreply@example.com"}, Lines: lines("08:00 noreply@example.com: shipped")}, cfg, MBulk, Drop},
		{"bulk domain", Chat{Meta: kbsrc.Meta{ID: "mail-2", Kind: "mail", Name: "deals@shop.example"}, Lines: lines("08:00 deals@shop.example: sale")},
			Config{ActivityDays: 3, BulkDomains: []string{"shop.example"}}, MBulk, Drop},
		{"other mail", Chat{Meta: kbsrc.Meta{ID: "mail-3", Kind: "mail", Name: "a@b.example"}, Lines: lines("08:00 A: contract")}, cfg, MOther, AI},
		{"owner's mail thread", Chat{Meta: kbsrc.Meta{ID: "mail-4", Kind: "mail", Mine: true}, Lines: lines("08:00 A: contract")}, cfg, MMine, Include},
		{"blocked", Chat{Meta: kbsrc.Meta{ID: "x-6", Kind: "dm", Name: "Spam Room"}, Lines: lines("10:00 A: hi")},
			Config{BlockChats: []string{"Spam Room"}}, RBlock, Drop},
		{"pinned", Chat{Meta: kbsrc.Meta{ID: "x-7", Kind: "group", Name: "Quiet"}, Lines: lines("10:00 A: hi")},
			Config{PinChats: []string{"x-7"}}, RPin, Include},
		{"meeting", Chat{Entity: "meetings", Meta: kbsrc.Meta{ID: "m"}, Lines: lines("decided")}, cfg, DMeeting, Include},
	}
	for _, c := range cases {
		c.chat.OwnerNames = owner
		d := Decide(c.chat, c.cfg)
		if d.Rule != c.rule || d.Action != c.action {
			t.Errorf("%s: %s %s, want %s %s", c.name, d.Rule, d.Action, c.rule, c.action)
		}
	}
}

func TestMentionWindowAndPrivate(t *testing.T) {
	var ls []string
	for i := 0; i < 20; i++ {
		ls = append(ls, "10:00 A: filler line")
	}
	ls[10] = "10:10 B: @Psi 看一下"
	ls[12] = "10:12 C: 工资条在附件"
	d := Decide(Chat{Meta: kbsrc.Meta{ID: "g", Kind: "group"}, Lines: lines(ls...), OwnerNames: []string{"Psi"}},
		Config{ActivityDays: 3, MentionWindow: 2, Private: []string{"工资"}})
	if d.Action != Window || len(d.Shown) != 5 { // 2 readable lines before, the mention, 2 readable after (the private one skipped)
		t.Fatalf("%s %d %v", d.Action, len(d.Shown), d.Shown)
	}
	if d.Shown[15] {
		t.Fatal("a private line is never shown")
	}
}

func TestSmallDay(t *testing.T) {
	ds := []Decision{{Rule: RSilent, Tokens: 100}, {Rule: MBulk, Tokens: 1e6}}
	if !SmallDay(ds, Config{AdmitAllBelow: 1000}) {
		t.Fatal("bulk mail does not count towards the size")
	}
	if SmallDay(ds, Config{AdmitAllBelow: 50}) {
		t.Fatal("above the threshold")
	}
}

// The hub names its owner "用户" by default: a group where other people talk about "用户" (end users) all day is
// not a group that mentions the owner. Only "@name" or the owner's real name counts, and generic words in the
// owner's names never match, even when the configuration adds them.
func TestOwnerMentionIgnoresGenericNames(t *testing.T) {
	quiet := []string{
		"10:00 A: 用户反馈登录慢",
		"10:01 B: 用户说页面白屏",
		"10:02 C: 这个用户量很大",
		"10:03 A: 用户体验要优化",
		"10:04 B: 老用户也受影响",
		"10:05 C: the owner of this service is on leave",
		"10:06 A: 我先看看日志",
	}
	group := func(names []string, extra ...string) Decision {
		return Decide(Chat{Meta: kbsrc.Meta{ID: "g", Kind: "group", Relevance: 10}, Lines: lines(append(slices.Clone(quiet), extra...)...),
			OwnerNames: names}, cfg)
	}
	if d := group([]string{"用户", "ownerq"}); d.Rule == RMention {
		t.Fatalf("\"用户\" five times is not a mention of the owner: %s %s", d.Rule, d.Reason)
	}
	if d := group([]string{"用户", "ownerq", "owner", "我"}); d.Rule == RMention {
		t.Fatalf("generic owner_aliases (owner, 我) never match: %s", d.Rule)
	}
	if d := group([]string{"用户", "ownerq"}, "10:07 B: @ownerq 帮忙看下"); d.Rule != RMention || d.Action != Window {
		t.Fatalf("an @-mention of the owner must count as an owner mention: %s %s", d.Rule, d.Action)
	}
	if d := group([]string{"用户", "ownerq"}, "10:07 B: 这个问题问问 ownerq 吧"); d.Rule != RMention {
		t.Fatalf("the owner's real name written out must count as an owner mention: %s", d.Rule)
	}
}

func TestPersonaConversationIncluded(t *testing.T) {
	for _, meta := range []kbsrc.Meta{
		{ID: "persona-0a1b2c3d", Source: "persona", Kind: "assistant", Mine: true},
		{ID: "persona-9f8e7d6c"}, // the id alone says it
	} {
		d := Decide(Chat{Entity: "chats", Meta: meta, Lines: lines("10:00 我: 以后先跑测试再提交", "10:01 助手: 好的")}, cfg)
		if d.Rule != RPersona || d.Action != Include || d.Score < 90 || d.Reason != "你和 Persona 助手的对话" {
			t.Errorf("%s: %s %s %.0f %q", meta.ID, d.Rule, d.Action, d.Score, d.Reason)
		}
		if len(d.Shown) != 2 {
			t.Errorf("%s: shown %v, want every line", meta.ID, d.Shown)
		}
	}
}

func TestEventsAndDocsTriage(t *testing.T) {
	tcfg := Config{ActivityDays: 3, MentionWindow: 2, AIMinRelevance: 60, Tiers: true, EngagedDays: 30}
	cases := []struct {
		name   string
		chat   Chat
		rule   string
		action string
		tier   string
	}{
		{
			name: "event with note included as engaged",
			chat: Chat{
				Entity: "events",
				Meta:   kbsrc.Meta{ID: "ev-1", Title: "周例会", Note: "确认二期发布时间表", Relevance: 10},
				Lines:  lines("标题：周例会", "备注：确认二期发布时间表"),
			},
			rule: DEvent, action: Include, tier: TierEngaged,
		},
		{
			name: "event with project in title included as engaged",
			chat: Chat{
				Entity: "events",
				Meta:   kbsrc.Meta{ID: "ev-2", Title: "Project Apollo 架构评审", Projects: []string{"project-apollo"}, Relevance: 20},
				Lines:  lines("标题：Project Apollo 架构评审"),
				Topics: []string{"Project Apollo"},
			},
			rule: DEvent, action: Include, tier: TierEngaged,
		},
		{
			name: "event 1:1 with attendee included as engaged",
			chat: Chat{
				Entity: "events",
				Meta:   kbsrc.Meta{ID: "ev-3", Title: "1:1 with Quasar", Relevance: 15},
				Lines:  lines("标题：1:1 with Quasar"),
			},
			rule: DEvent, action: Include, tier: TierEngaged,
		},
		{
			name: "pure placeholder event stays digest_only",
			chat: Chat{
				Entity: "events",
				Meta:   kbsrc.Meta{ID: "ev-4", Title: "Focus Time", Relevance: 10},
				Lines:  lines("标题：Focus Time"),
			},
			rule: DEvent, action: DigestOnly, tier: TierEngaged,
		},
		{
			name: "empty recurring standup stays digest_only even with people",
			chat: Chat{
				Entity: "events",
				Meta:   kbsrc.Meta{ID: "ev-5", Title: "Weekly Sync", People: []string{"p1", "p2"}, Relevance: 20},
				Lines:  lines("标题：Weekly Sync"),
			},
			rule: DEvent, action: DigestOnly, tier: TierEngaged,
		},
		{
			name: "doc with content included",
			chat: Chat{
				Entity: "docs",
				Meta:   kbsrc.Meta{ID: "doc-1", Title: "Design Spec", Content: "Full design details for service-a", Signals: []string{"viewed"}, Relevance: 10},
				Lines:  lines("标题：Design Spec", "正文：Full design details for service-a"),
			},
			rule: DDoc, action: Include, tier: TierEngaged,
		},
		{
			name: "doc with authored signal included",
			chat: Chat{
				Entity: "docs",
				Meta:   kbsrc.Meta{ID: "doc-2", Title: "RFC Draft", Signals: []string{"authored"}, Relevance: 10},
				Lines:  lines("标题：RFC Draft"),
			},
			rule: DDoc, action: Include, tier: TierEngaged,
		},
		{
			name: "doc with comment_mentions signal included",
			chat: Chat{
				Entity: "docs",
				Meta:   kbsrc.Meta{ID: "doc-3", Title: "Release Checklist", Signals: []string{"viewed", "comment_mentions"}, Relevance: 10},
				Lines:  lines("标题：Release Checklist"),
			},
			rule: DDoc, action: Include, tier: TierEngaged,
		},
		{
			name: "viewed-only doc without content downgraded to digest_only",
			chat: Chat{
				Entity: "docs",
				Meta:   kbsrc.Meta{ID: "doc-4", Title: "Random Wiki Link", Signals: []string{"viewed"}, Relevance: 50},
				Lines:  lines("标题：Random Wiki Link"),
			},
			rule: DDoc, action: DigestOnly, tier: TierEngaged,
		},
	}
	for _, tc := range cases {
		d := Decide(tc.chat, tcfg)
		if d.Rule != tc.rule || d.Action != tc.action || d.Tier != tc.tier {
			t.Errorf("%s: got (%s, %s, %q), want (%s, %s, %q) reason=%q",
				tc.name, d.Rule, d.Action, d.Tier, tc.rule, tc.action, tc.tier, d.Reason)
		}
	}
}

func TestFinanceBillingMailTriage(t *testing.T) {
	tcfg := Config{ActivityDays: 3, MentionWindow: 2, AIMinRelevance: 60, Tiers: true, EngagedDays: 30}
	cases := []struct {
		name   string
		chat   Chat
		cfg    Config
		rule   string
		action string
		tier   string
	}{
		{
			name: "noreply bank credit card statement included",
			chat: Chat{
				Entity: "chats",
				Meta:   kbsrc.Meta{ID: "mail-bank-1", Kind: "mail", Source: "mail", Name: "noreply@bank.example"},
				Lines:  lines("09:00 noreply@bank.example: 您的信用卡 11 月电子账单已出，最后还款日 2026-12-15"),
			},
			cfg: tcfg, rule: MFinance, action: Include, tier: TierEngaged,
		},
		{
			name: "alerts credit card statement ready included",
			chat: Chat{
				Entity: "chats",
				Meta:   kbsrc.Meta{ID: "mail-card-1", Kind: "mail", Source: "mail", Name: "alerts@card.example"},
				Lines:  lines("09:00 alerts@card.example: Your monthly credit card statement is ready. Payment due Dec 15."),
			},
			cfg: tcfg, rule: MFinance, action: Include, tier: TierEngaged,
		},
		{
			name: "notifications subscription invoice included",
			chat: Chat{
				Entity: "chats",
				Meta:   kbsrc.Meta{ID: "mail-sub-1", Kind: "mail", Source: "mail", Name: "notifications@cloud.example"},
				Lines:  lines("09:00 notifications@cloud.example: Invoice #2026-11: Your subscription renewal succeeded."),
			},
			cfg: tcfg, rule: MFinance, action: Include, tier: TierEngaged,
		},
		{
			name: "billing utility notice included",
			chat: Chat{
				Entity: "chats",
				Meta:   kbsrc.Meta{ID: "mail-util-1", Kind: "mail", Source: "mail", Name: "billing@utility.example"},
				Lines:  lines("09:00 billing@utility.example: Your monthly utility bill is ready, amount due on Dec 20."),
			},
			cfg: tcfg, rule: MFinance, action: Include, tier: TierEngaged,
		},
		{
			name: "bank OTP verification code strictly dropped",
			chat: Chat{
				Entity: "chats",
				Meta:   kbsrc.Meta{ID: "mail-otp-1", Kind: "mail", Source: "mail", Name: "noreply@bank.example"},
				Lines:  lines("09:00 noreply@bank.example: 您的银行卡登录验证码为 123456，5 分钟内有效"),
			},
			cfg: tcfg, rule: MBulk, action: Drop, tier: "",
		},
		{
			name: "non-noreply OTP code strictly dropped",
			chat: Chat{
				Entity: "chats",
				Meta:   kbsrc.Meta{ID: "mail-otp-2", Kind: "mail", Source: "mail", Name: "security@service.example"},
				Lines:  lines("09:00 security@service.example: Your one-time verification code is 654321"),
			},
			cfg: tcfg, rule: MBulk, action: Drop, tier: "",
		},
		{
			name: "bank promotional marketing strictly dropped",
			chat: Chat{
				Entity: "chats",
				Meta:   kbsrc.Meta{ID: "mail-bank-promo", Kind: "mail", Source: "mail", Name: "noreply@bank.example"},
				Lines:  lines("09:00 noreply@bank.example: 限时优惠！申请信用卡立减 200 元，开卡礼等你拿"),
			},
			cfg: tcfg, rule: MBulk, action: Drop, tier: "",
		},
		{
			name: "logistics shipping spam strictly dropped",
			chat: Chat{
				Entity: "chats",
				Meta:   kbsrc.Meta{ID: "mail-ship-1", Kind: "mail", Source: "mail", Name: "carrier@logistics.example"},
				Lines:  lines("09:00 carrier@logistics.example: Your order has shipped, tracking number 1Z00001"),
			},
			cfg: tcfg, rule: MBulk, action: Drop, tier: "",
		},
		{
			name: "user-configured BulkDomains still drops billing mail",
			chat: Chat{
				Entity: "chats",
				Meta:   kbsrc.Meta{ID: "mail-bulk-override", Kind: "mail", Source: "mail", Name: "billing@blocked.example"},
				Lines:  lines("09:00 billing@blocked.example: Invoice #100 payment due"),
			},
			cfg: Config{ActivityDays: 3, Tiers: true, BulkDomains: []string{"blocked.example"}}, rule: MBulk, action: Drop, tier: "",
		},
	}
	for _, tc := range cases {
		d := Decide(tc.chat, tc.cfg)
		if d.Rule != tc.rule || d.Action != tc.action || d.Tier != tc.tier {
			t.Errorf("%s: got (%s, %s, %q), want (%s, %s, %q) reason=%q",
				tc.name, d.Rule, d.Action, d.Tier, tc.rule, tc.action, tc.tier, d.Reason)
		}
	}
}
