// Package promisecheck reminds a settled main or direction-lead conversation to record an explicit follow-up
// promise when the same turn produced no durable work. It is advisory: the reply is already delivered and the
// reminder grants no permission to schedule or execute anything.
//
//persona:layer application
package promisecheck

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// Matching may follow Markdown/list/narration text, but still names a concrete follow-up action.
var promisePattern = lazyre.New(`(?i)(?:我会(?:继续)?(?:跟进|盯|安排|处理|(?:再)?(?:回来)?(?:看(?:一下|看)?|查看|检查|确认))|我来(?:跟进|盯|安排|处理|看一下|查看|复查|检查|确认)|下一步我(?:去|会)|之后我会|i(?: will|'ll|’ll) (?:follow up|keep (?:watching|tracking)|monitor|take care of|schedule|create a (?:task|to-do)|implement|check|review)\b)[^。！？!?\n]*`) // i18n-ignore: matching source prose

var casualPromisePattern = lazyre.New(`(?:等会儿|稍后|回头|晚点|一会儿|待会|过会儿)[，, ]*我(?:会|再)(?:再)?(?:回来)?(?:再)?(?:看(?:一下|看)?|复查|查(?:一下|一次)?|检查|确认|跟进)[^。！？!?\n]*`) // i18n-ignore: matching source prose

// “我15点再看一下” and “15点我再看一下”; a day may precede the clock.
var clockReviewPromisePattern = lazyre.New(`(?:我(?:会|再)?(?:今天|明天|今晚|后天)?(?:在)?[0-9零一二三四五六七八九十两]{1,3}点(?:半)?(?:左右)?[，, ]*再?|[0-9零一二三四五六七八九十两]{1,3}点(?:半)?(?:左右)?[，, ]*我(?:会|再))(?:看(?:一下|看)?|复查|查一次|检查|确认)[^。！？!?\n]*`) // i18n-ignore: matching source prose

// A clock deadline needs both a speaker and a concrete action, in either time order.
const deliveryTime = `(?:最晚|在)?\s*(?:今天|今晚|明早|明天|后天)?(?:早上|上午|中午|下午|晚上)?\s*\b(?:[01]?\d|2[0-3])[:：][0-5]\d\s*` // i18n-ignore: clock deadlines
const deliveryOwner = `我(?:们)?\s*`                                                                             // i18n-ignore: first-person commitments
const deliveryModal = `(?:[会将来再]\s*)`                                                                          // i18n-ignore: future intent
const deliveryVerb = `(?:接进|接入|上线|补齐|交付|修完|核查|复查|查一次|看一下|发出|提交|检查|确认)`                                         // i18n-ignore: delivery actions

// A bare timestamp can be a history entry. Require a deadline or a future auxiliary.
const byClock = deliveryTime + `前[，, ]*` // i18n-ignore: deadline suffix
const atClock = deliveryTime + `[，, ]*`  // i18n-ignore: optional clause separator

// Capture the speaker and clock so only auxiliaries before the action signal intent.
var deliveryPromisePattern = lazyre.New(`(` +
	deliveryOwner + deliveryModal + `?` + byClock + deliveryModal + `?|` +
	byClock + deliveryOwner + deliveryModal + `?|` +
	deliveryOwner + deliveryModal + atClock + deliveryModal + `?|` +
	`(?:` + deliveryOwner + atClock + `|` + atClock + deliveryOwner + `)` + deliveryModal +
	`)(?:把[^，,；;。！？!?\n不未已]{0,60})?` + deliveryVerb + `[^，,；;：:（(）)—。！？!?\n]*`) // i18n-ignore: promised delivery

var deliveryResult = lazyre.New(`(?:已(?:经)?|未|不)(?:完成|` + deliveryVerb + `)|` + deliveryVerb + `(?:过了?|了)`) // i18n-ignore: completed or denied delivery

// A standalone frequency separated by a comma belongs to the following action.
var cadenceLead = lazyre.New(`(?:^|[，,；;])\s*(?:每天|每日|天天|每周|每星期|每小时|每月|定期)\s*[，,]\s*$`) // i18n-ignore: frequency prefix

var reportedSpeechPattern = lazyre.New(`^[\s*#\-•]*(?:[0-9]+[.、][\s]*)?(?:用户|主管|对方|别人|他人|他|她|他们|她们|原话|引用|示例|例子)[^。！？!?\n]{0,24}?(?:[：:]|说|表示|提到|问|转述)`) // i18n-ignore: attribution markers in source prose

// Time-prefixed owner updates and concrete later arrangements also commit to future work.
var deferredPromisePattern = lazyre.New(`(?:白天|明早|之后)[，, ]*(?:(?:我把|我来)[^。！？!?\n]{0,120}(?:发给你|告诉你)[^。！？!?\n]*|(?:我)?再安排[^。！？!?\n]{1,120})`) // i18n-ignore: matching source prose

// A specific day/deadline plus a review verb. Today still needs a clock time.
var timedReviewPromisePattern = lazyre.New(`(?:最晚)?(?:明天(?:早上|上午|中午|下午|晚上)?(?:[0-9零一二三四五六七八九十两]{1,3}点(?:半)?)?|今天(?:早上|上午|中午|下午|晚上)?[0-9零一二三四五六七八九十两]{1,3}点(?:半)?)[，, ]*我(?:会|再)(?:复查|查一次|看一下)[^。！？!?\n]*`) // i18n-ignore: matching source prose

// A deadline immediately followed by the submission verb is not a condition.
var conditionalPromisePattern = lazyre.New(`(?i)如果|假如|要是|倘若|万一|只要|除非|前提(?:[^交]|$)|若|\b(?:if|unless|provided)\b`) // i18n-ignore: conditional source prose

// Periods inside file names, versions and decimal numbers are data.
var sentenceEnd = lazyre.New(`[。！!]|\.(?:\s|$)`) // i18n-ignore: sentence punctuation

func untrackedPromises(reply string) []string {
	var found []string
	fence := false
	for _, raw := range strings.Split(reply, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			fence = !fence
			continue
		}
		if fence || strings.HasPrefix(line, ">") || strings.HasPrefix(raw, "    ") || strings.HasPrefix(raw, "\t") {
			continue
		}
		line = promiseUnquoted(line)
		if reportedSpeechPattern.MatchString(line) || reportedPlan.MatchString(line) {
			continue
		}
		for _, sentence := range sentenceEnd.Split(line, -1) {
			sentence = strings.TrimSpace(sentence)
			lower := strings.ToLower(sentence)
			if conditionalPromisePattern.MatchString(lower) || strings.ContainsAny(sentence, "?？") || promiseNegated(lower) { // i18n-ignore: conditional/question punctuation in source prose
				continue
			}
			for _, match := range sentencePromises(sentence) {
				if match == "" {
					continue
				}
				// Preserve the deferred-promise negation/result-state guard for any pattern on the sentence.
				for _, word := range []string{"不会发给你", "不发给你", "未发给你", "不会告诉你", "不告诉你", "未告诉你", "发给你了", "告诉你了", "安排好了"} { // i18n-ignore: source prose indicating no future commitment
					if strings.Contains(match, word) {
						match = ""
						break
					}
				}
				key := strings.ToLower(strings.Join(strings.Fields(match), " "))
				if key != "" && !slices.Contains(found, key) {
					found = append(found, key)
				}
			}
		}
	}
	return found
}

// Keep adjacent reports and requests out of the delivery decision.
// Check the remaining prose independently, including its own cadence clock.
func sentencePromises(sentence string) []string {
	var matches []string
	start := 0
	for _, span := range deliveryPromisePattern.FindAllStringSubmatchIndex(sentence, -1) {
		before, match := sentence[start:span[0]], sentence[span[0]:span[1]]
		start = span[1]
		if split := strings.LastIndexAny(before, "，,；;"); split >= 0 { // i18n-ignore: clause punctuation
			if lead := cadenceLead.FindStringIndex(before); lead != nil {
				split = lead[0]
			}
			matches = append(matches, ordinaryPromise(before[:split]))
			before = before[split:]
		}
		prefix := strings.TrimSpace(before)
		if userChecklist.MatchString(prefix) || strings.HasSuffix(prefix, "帮") || strings.HasSuffix(prefix, "替") || deliveryResult.MatchString(match) { // i18n-ignore: delegated work
			continue
		}
		if strings.HasSuffix(strings.TrimSpace(match), "了") && !strings.ContainsAny(sentence[span[2]:span[3]], "会将") { // i18n-ignore: completed verb and object
			continue
		}
		clause := strings.TrimSpace(strings.TrimLeft(before, "，,；; ") + match)                   // i18n-ignore: clause punctuation
		if (cadence(clause) != "" || strings.Contains(clause, "します")) && ownedFollowUp(clause) { // i18n-ignore: Japanese affirmative
			match = clause
		}
		matches = append(matches, match)
	}
	tail := strings.TrimLeft(sentence[start:], "，,；; ") // i18n-ignore: clause punctuation
	if tail != "" {
		matches = append(matches, ordinaryPromise(tail))
	}
	return matches
}

func ordinaryPromise(sentence string) string {
	match := promisePattern.FindString(sentence)
	if (cadence(sentence) != "" || strings.Contains(sentence, "します")) && ownedFollowUp(sentence) { // i18n-ignore: Japanese affirmative
		match = sentence
	}
	if match == "" {
		match = casualPromisePattern.FindString(sentence)
	}
	if match == "" {
		match = clockReviewPromisePattern.FindString(sentence)
	}
	if match == "" {
		match = timedReviewPromisePattern.FindString(sentence)
	}
	if match == "" {
		match = deferredPromisePattern.FindString(sentence)
	}
	return match
}

// promiseNegated rejects an explicit refusal of the follow-up itself without treating a later “but I won't merge”
// clause as a refusal to follow up. The Chinese patterns cover the auxiliaries this matcher accepts.
func promiseNegated(lower string) bool {
	for _, marker := range []string{"我不会", "我不跟进", "我不再", "我会不", "我再不", "i will not", "i won't", "i’ll not", "i'll not", "i never"} { // i18n-ignore: negated source prose
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// Quoted examples are source data, not the assistant's own commitment.
func promiseUnquoted(line string) string {
	var out strings.Builder
	var close rune
	for _, ch := range line {
		if close != 0 {
			if ch == close {
				close = 0
			}
			continue
		}
		switch ch {
		case '`', '"':
			close = ch
		case '“':
			close = '”'
		case '「':
			close = '」'
		case '『':
			close = '』'
		default:
			out.WriteRune(ch)
		}
	}
	return out.String()
}

func promiseActionInTurn(items []proto.Item) bool {
	return actionCount(items, false) > 0
}

// Count each successful call once, even when a transcript repeats its result.
// A plan can cover several items. Starting a worker alone only suppresses
// the legacy advisory.
func actionCount(items []proto.Item, list bool) int {
	total := 0
	for _, call := range successfulCalls(items) {
		name, input := toolCall(call)
		total += carrierUnits(name, input, list)
	}
	return total
}

func successfulCalls(items []proto.Item) []proto.Item {
	calls := map[string]proto.Item{}
	seen := map[string]bool{}
	var out []proto.Item
	for _, it := range items {
		if it.ToolUseID == "" || seen[it.ToolUseID] {
			continue
		}
		switch it.Kind {
		case proto.KindToolUse:
			calls[it.ToolUseID] = it
		case proto.KindToolResult:
			if call, ok := calls[it.ToolUseID]; ok && !it.IsError {
				seen[it.ToolUseID] = true
				out = append(out, call)
			}
		}
	}
	return out
}

func carrierUnits(name string, input json.RawMessage, list bool) int {
	switch name {
	case "task_spawn", "agent_start":
		if !list {
			return 1
		}
	case "task_create", "todo_create", "schedule_followup", "schedule_routine", "ask_user":
		return 1
	case "task_plan":
		var plan struct{ Tasks []json.RawMessage }
		if list && json.Unmarshal(input, &plan) == nil {
			return max(1, len(plan.Tasks))
		}
		return 1
	case "todo_update":
		var a struct{ Remind string }
		// Editing a title or clearing a reminder creates no new follow-up.
		if json.Unmarshal(input, &a) == nil && strings.TrimSpace(a.Remind) != "" {
			return 1
		}
	case "task_review":
		var a struct{ Verdict, Until string }
		if json.Unmarshal(input, &a) == nil && (a.Verdict == "needs_user" || a.Verdict == "parked" && strings.TrimSpace(a.Until) != "") {
			return 1
		}
	case "agent_send":
		if agentSendHasTask(input) {
			return 1
		}
	}
	return 0
}

// agentSendHasTask mirrors givenTask: an empty task object is a plain reply, while malformed or unknown task fields
// stay hand-offs so a real dispatch is not mistaken for prose.
func agentSendHasTask(raw json.RawMessage) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return false
	}
	var a struct {
		Task json.RawMessage `json:"task"`
	}
	if json.Unmarshal(raw, &a) != nil || len(a.Task) == 0 || string(a.Task) == "null" {
		return false
	}
	var t struct {
		Title         string   `json:"title"`
		DoneWhen      []string `json:"done_when"`
		ExpectMinutes int      `json:"expect_minutes"`
	}
	d := json.NewDecoder(strings.NewReader(string(a.Task)))
	d.DisallowUnknownFields()
	if err := d.Decode(&t); err != nil {
		return true
	}
	if strings.TrimSpace(t.Title) != "" || t.ExpectMinutes > 0 {
		return true
	}
	for _, line := range t.DoneWhen {
		if strings.TrimSpace(line) != "" {
			return true
		}
	}
	return false
}
