// Package proactive implements self-agent-inspired passive & semi-proactive group
// trigger matching (L1 shadow / L2 confirm / L2.5 triage / L3 reply), wildcard
// dynamic groups ("*"), anti-chatter filtering, cooldown tracking, NO_REPLY detection,
// and outbound secret/path redaction.
package proactive

import (
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

// MatchResult describes which rule matched an incoming unmentioned group message or bot-join event.
type MatchResult struct {
	Rule    store.TriggerRule
	Mode    string
	Matched bool
}

// MatchRule evaluates bot.Rules against chat metadata and message text.
// Exact chat_id rules take precedence over wildcard ("*") rules.
// If no explicit rule matches and bot.DefaultShadow is enabled, a synthetic L1 shadow rule is returned
// only when HasTechnicalSignal(text) passes anti-chatter gating.
func MatchRule(bot store.BotConfig, chat feishu.ChatInfo, text string, isBotSender, isJoinEvent bool) MatchResult {
	var exact, wild []store.TriggerRule
	for _, r := range bot.Rules {
		if !r.Enabled {
			continue
		}
		if isBotSender && !r.IncludeBots {
			continue
		}
		if isJoinEvent && !r.TriggerOnJoin {
			continue
		}
		if r.ChatID == store.WildcardChatID {
			wild = append(wild, r)
		} else if r.ChatID == chat.ChatID {
			exact = append(exact, r)
		}
	}

	for _, group := range [][]store.TriggerRule{exact, wild} {
		for _, r := range group {
			if !matchesChatMeta(r, chat) {
				continue
			}
			if !isJoinEvent && strings.TrimSpace(r.Pattern) != "" {
				re, err := regexp.Compile(r.Pattern)
				if err != nil || !re.MatchString(text) {
					continue
				}
			}
			mode, _ := store.NormalizeMode(r.Mode)
			return MatchResult{Rule: r, Mode: mode, Matched: true}
		}
	}

	if !isJoinEvent && !isBotSender && bot.DefaultShadow && HasTechnicalSignal(text) {
		return MatchResult{
			Rule: store.TriggerRule{
				ID:          "default_shadow",
				Name:        "Default L1 Shadow",
				ChatID:      chat.ChatID,
				Mode:        store.ModeShadow,
				Enabled:     true,
				CooldownSec: 60,
			},
			Mode:    store.ModeShadow,
			Matched: true,
		}
	}
	return MatchResult{}
}

func matchesChatMeta(r store.TriggerRule, chat feishu.ChatInfo) bool {
	if r.ChatID != store.WildcardChatID {
		return r.ChatID == chat.ChatID
	}
	if strings.TrimSpace(r.ChatExcludePattern) != "" {
		if re, err := regexp.Compile(r.ChatExcludePattern); err == nil {
			if re.MatchString(chat.Name) || re.MatchString(chat.Description) {
				return false
			}
		}
	}
	if strings.TrimSpace(r.ChatNamePattern) != "" {
		re, err := regexp.Compile(r.ChatNamePattern)
		if err != nil || !re.MatchString(chat.Name) {
			return false
		}
	}
	if strings.TrimSpace(r.ChatDescPattern) != "" {
		re, err := regexp.Compile(r.ChatDescPattern)
		if err != nil || !re.MatchString(chat.Description) {
			return false
		}
	}
	return true
}

var (
	chatterPattern = regexp.MustCompile(`(?i)^(ok|okay|收到|好的|好哒|谢谢|感谢|辛苦|辛苦了|明白|了解|嗯|嗯嗯|哈哈|哈哈哈|thx|thanks|got it|lgtm|\+1|👍|👌)[!！。.~～\s]*$`)
	strongSignal   = regexp.MustCompile(`(?i)(error|panic|exception|timeout|failed|5xx|500|502|503|504|429|oom|crash|alert|oncall|p0|p1|trace_?id|request_?id|req_?id|session_?id|sesn[-_]|resp_0[23]|log_?id|报错|失败|超时|异常|挂了|卡住|故障|告警|排查|定位)`)
	questionSignal = regexp.MustCompile(`(?i)(为什么|怎么|为啥|啥原因|什么原因|查一下|帮看|看一下|有影响吗|\?|？)`)
	techKeyword    = regexp.MustCompile(`(?i)(api|http|grpc|rpc|pod|k8s|redis|mongo|mysql|sql|kafka|tls|grafana|nacos|sandbox|mr|pr|commit|deploy|release|prod|stg|cn-beijing|ap-southeast|模型|接口|沙箱|日志|指标|发布|泳道|线上)`)
)

// IsChatter reports whether text is trivial acknowledgement / small talk that must never wake proactive models.
func IsChatter(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" || len([]rune(s)) < 2 {
		return true
	}
	return chatterPattern.MatchString(s)
}

// HasTechnicalSignal filters unmentioned messages before L1 shadow or follow-up L2.5 triage.
func HasTechnicalSignal(text string) bool {
	if IsChatter(text) {
		return false
	}
	if strongSignal.MatchString(text) {
		return true
	}
	return questionSignal.MatchString(text) && techKeyword.MatchString(text)
}

// IsNoReply checks whether the model intentionally returned NO_REPLY (L2.5 triage / silent patrol).
func IsNoReply(answer string) bool {
	s := strings.TrimSpace(answer)
	if s == "" {
		return true
	}
	cleaned := strings.Trim(s, "`* \n\r\t.。!！")
	return strings.EqualFold(cleaned, "NO_REPLY") || strings.HasPrefix(strings.ToUpper(cleaned), "NO_REPLY\n")
}

// Tracker enforces per-(bot, chat, rule) cooldowns, in-flight deduplication, and first-round triage relaxation.
type Tracker struct {
	mu          sync.Mutex
	inFlight    map[string]bool
	lastReplyAt map[string]time.Time
	repliedOnce map[string]bool
	now         func() time.Time
}

// NewTracker constructs a concurrency-safe Tracker.
func NewTracker() *Tracker {
	return &Tracker{
		inFlight:    map[string]bool{},
		lastReplyAt: map[string]time.Time{},
		repliedOnce: map[string]bool{},
		now:         time.Now,
	}
}

// TryStart checks concurrency dedup and cooldown, returning a release func if admitted.
// For triage mode: first round in a chat is admitted on any non-chatter message (or join event);
// subsequent rounds require both cooldown expiry and HasTechnicalSignal.
func (t *Tracker) TryStart(botID, chatID, ruleID, mode, text string, cooldownSec int, isJoin bool) (func(replied bool), bool) {
	if !isJoin && IsChatter(text) {
		return nil, false
	}
	key := botID + "::" + chatID + "::" + ruleID
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.inFlight[key] {
		return nil, false
	}
	now := t.now()
	if mode == store.ModeTriage && t.repliedOnce[key] && !isJoin {
		if cooldownSec > 0 && now.Sub(t.lastReplyAt[key]) < time.Duration(cooldownSec)*time.Second {
			return nil, false
		}
		if !HasTechnicalSignal(text) {
			return nil, false
		}
	} else if cooldownSec > 0 {
		if last, ok := t.lastReplyAt[key]; ok && now.Sub(last) < time.Duration(cooldownSec)*time.Second {
			return nil, false
		}
	}

	t.inFlight[key] = true
	return func(replied bool) {
		t.mu.Lock()
		delete(t.inFlight, key)
		if replied {
			t.lastReplyAt[key] = t.now()
			t.repliedOnce[key] = true
		} else if mode == store.ModeShadow {
			t.lastReplyAt[key] = t.now()
		}
		t.mu.Unlock()
	}, true
}

var (
	secretPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(sk-[a-z0-9_-]{16,}|ghp_[a-z0-9]{20,}|gho_[a-z0-9]{20,}|xox[baprs]-[a-z0-9-]{16,}|cli_[a-z0-9]{16,})\b`),
		regexp.MustCompile(`(?i)(authorization\s*:\s*bearer\s+)[a-z0-9._-]{12,}`),
		regexp.MustCompile(`(?i)((?:app_secret|api_key|access_token|secret_key|password)\s*[:=]\s*["']?)[^\s"',;]{8,}`),
	}
	localPathPattern = regexp.MustCompile(`(/(?:home|Users|data00|root|tmp|var)/[^\s"'` + "`" + `<>]+)`)
)

// SanitizeOutbound strips leaked secrets and local filesystem paths before posting to a shared Feishu group.
func SanitizeOutbound(text string) string {
	out := text
	for i, re := range secretPatterns {
		if i == 0 {
			out = re.ReplaceAllString(out, "[REDACTED]")
		} else {
			out = re.ReplaceAllString(out, "${1}[REDACTED]")
		}
	}
	out = localPathPattern.ReplaceAllString(out, "[local-path]")
	return strings.TrimSpace(out)
}
