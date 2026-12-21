package promisecheck

import (
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

var listMarker = lazyre.New(`^(?:[0-9]+[.)、]\s*|[-*]\s+)(.+)$`) // i18n-ignore: list punctuation

var listOwner = lazyre.New(`(?i)(?:接下来|下一步|下面|随后|之后|后续)[，, ]*我(?:们)?(?:这样|按|来|会|将|安排|处理|跟进|做)|\b(?:next|then|after that)[, ]+(?:i|we)(?:['’]ll|\s+(?:will|shall))\b|我(?:们)?(?:接下来|将|会|来|负责|待办|要|的待办|的下一步|补做|继续|计划|还需|再)|待我|\b(?:i|we)(?:['’]ll| will| need to| plan to)\b|\b(?:my|our) (?:next steps|to-do)\b|私(?:たち)?が|こちらで`) // i18n-ignore: first-person commitments

// Match who is assigned the work. A beneficiary or collaborator can also
// appear in a first-person promise.
var userChecklist = lazyre.New(`(?i)[你您](?:要|需要|可以|来|的待办|自己|自行)|请[你您]|用户(?:需|待办|自行)|出行前待办|\byou (?:should|need|can|may|must)\b|\byour checklist\b|\bnext steps for you\b|あなたが|ユーザー(?:が|のタスク)`) // i18n-ignore: user assignments

var reportedPlan = lazyre.New(`(?i)主管(?:建议|汇报|表示|计划|报告)|(?:对方|他人)计划|agent\s*报告|\b(?:supervisor|agent) (?:reported|suggested|plans)\b|上司(?:の報告|が提案)`) // i18n-ignore: attributed plans

var listExcluded = lazyre.New(`(?i)(?:安排|处理|跟进|做)(?:过了?|了)|复盘|回顾|下面[，, ]*我(?:们)?按[^，,；;。！？!?\n]*(?:总结|梳理|介绍|分析)|排查结果|故障原因|打分说明|评分标准|评估维度|评分细则|操作指南|操作说明|建议[你您]|建议如下|\b(?:rubric|scoring guide|evaluation criteria|instructions|recommendations|suggestions)\b|方案对比|备选方案|以下方案|列(?:出)?方案|选项|对比(?:以下|备选|方案)|已上线|已接入|已完成|已处理|今日完成|做完|\b(?:options?|alternatives?|comparison|completed|done|finished|example|not)\b|選択肢|比較|案[A-ZＡ-Ｚ]|完了|済み|しません|[?？]`) // i18n-ignore: non-commitment headings

var timedListLead = lazyre.New(`(?i)^(?:(?:接下来|下一步|后续)(?:分[一二两三四五六七八九十0-9]+步|安排|计划|推进|要做)|怎么修|什么时候上|修复排期|收尾节奏|next steps\b|rollout plan\b|fix schedule\b)`)                                   // i18n-ignore: delivery plan headings
var timedListItem = lazyre.New(`(?i)今天|今晚|明早|明天|后天|(?:^|[^\d])(?:[01]?\d|2[0-3])(?:[:：][0-5]\d\b|点)|下一版|前[（(:：]|\b(?:today|tonight|tomorrow|next (?:release|version)|\d{1,2}\s*(?:am|pm))\b`) // i18n-ignore: delivery anchors

// Strip numbered points before looking for hours. Bare month-day dates must
// introduce an item or follow a scheduling preposition.
var numberedPoint = lazyre.New(`(?:第|这|那)\s*\d+\s*点|\d+点\s*(?:原因|说明|问题|建议|区别|注意|结论|改动|要点)`)                                           // i18n-ignore: numbered facts
var listDate = lazyre.New(`(?i)(?:^|截至|截止|于|\b(?:by|on) )(?:0?[1-9]|1[0-2])-(?:0?[1-9]|[12]\d|3[01])(?:$|[日号前：:,， ]|上线|提交|交付|核查|复查)`) // i18n-ignore: delivery dates
var durationRange = lazyre.New(`(?i)\d+-\d+\s*(?:分钟|小时|秒|天|步|项|行|days?|hours?|minutes?|seconds?)`)                                    // i18n-ignore: durations and ranges

func eligibleListText(text string) bool {
	return !userChecklist.MatchString(text) && !reportedSpeechPattern.MatchString(text) &&
		!reportedPlan.MatchString(text) && !listExcluded.MatchString(text) &&
		!conditionalPromisePattern.MatchString(text) && !promiseNegated(text)
}

// A schedule heading alone can introduce facts. Require anchors on two distinct items.
func hasTimedItems(block []string) bool {
	var first string
	for _, item := range block {
		text := numberedPoint.ReplaceAllString(promiseUnquoted(item), " ")
		if !timedListItem.MatchString(text) && !listDate.MatchString(durationRange.ReplaceAllString(text, " ")) {
			continue
		}
		if first != "" && item != first {
			return true
		}
		first = item
	}
	return false
}

func reminderTurn(items []proto.Item) bool {
	for _, it := range items {
		source := it.Source
		if source == nil && it.Role == "user" && it.Kind == proto.KindText {
			source = prompts.DeliveredSource(it.Text)
		}
		if it.From == "promise_check" || source != nil && source.ConversationID == "promise_check" {
			return true
		}
		// Notices carry no sender ID. Only our two reminder templates suppress a new check.
		if source == nil || source.Kind != proto.SourceNotice {
			continue
		}
		_, end := compat.FindLeadingContextBlocks(it.Text)
		body := strings.TrimSpace(it.Text[end:])
		for _, lang := range i18n.Langs {
			if body == strings.TrimSpace(prompts.RenderPromiseCheckReminder(string(lang))) || body == prompts.RenderCadenceCheck(string(lang)) {
				return true
			}
		}
	}
	return false
}

// Only an adjacent, unquoted lead-in can own a block. Never carry ownership
// across a different heading, a quotation or a code fence.
func splitListPromises(reply string) ([]string, string) {
	lines := strings.Split(reply, "\n")
	var result, block []string
	var rows []int
	unique := make(map[string]bool)
	owned, timed, fenced := false, false, false
	flush := func() {
		if len(block) >= 2 && (owned || timed && hasTimedItems(block)) {
			// Exclude exactly the accepted rows before sentence splitting can
			// strip numbering or punctuation from a recurring list item.
			for i, item := range block {
				lines[rows[i]] = ""
				if !unique[item] {
					unique[item] = true
					result = append(result, item)
				}
			}
		}
		block, rows = nil, nil
		owned, timed = false, false
	}
	for row, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			fenced = !fenced
			flush()
			continue
		}
		if fenced || strings.HasPrefix(line, ">") || strings.HasPrefix(raw, "    ") || strings.HasPrefix(raw, "\t") {
			flush()
			continue
		}
		if match := listMarker.FindStringSubmatch(line); match != nil {
			if owned || timed {
				item := strings.ToLower(strings.Join(strings.Fields(match[1]), " "))
				if owned || eligibleListText(item) && !deliveryResult.MatchString(item) {
					block = append(block, item)
					rows = append(rows, row)
				}
			}
			continue
		}
		flush()
		lead := strings.ToLower(promiseUnquoted(line))
		eligible := eligibleListText(strings.ToLower(line))
		owned = eligible && listOwner.MatchString(lead)
		timed = eligible && !owned && timedListLead.MatchString(strings.TrimLeft(lead, "#* _"))
	}
	flush()
	if len(result) < 2 {
		return result, reply
	}
	return result, strings.Join(lines, "\n")
}
