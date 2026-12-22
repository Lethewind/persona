package ownerwords

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// SupervisorCandidate summarizes an open waiting decision card for free-text attribution
// in a shared supervisor / main conversation.
type SupervisorCandidate struct {
	id           string
	title        string
	headline     string
	reason       string
	optionLabels []string
}

// NewSupervisorCandidate constructs an immutable SupervisorCandidate.
func NewSupervisorCandidate(id, title, headline, reason string, optionLabels []string) SupervisorCandidate {
	return SupervisorCandidate{id: id, title: title, headline: headline, reason: reason, optionLabels: optionLabels}
}

// RelevantSupervisorCardIDs filters open supervisor decision candidates to those explicitly
// addressed by a free-text message. A candidate matches when:
//   - text explicitly names c.ID as a complete identifier, taking priority over all topics,
//   - text shares meaningful topic signal (non-stopword Latin tokens of length >= 4 or CJK
//     bigrams) with c.Title, c.Headline, c.Reason, or c.OptionLabels, or
//   - only a single card is open and text is a short explicit decision-reply utterance (a lone
//     option letter/number or a short explicit choice/deferral cue).
func RelevantSupervisorCardIDs(text string, candidates []SupervisorCandidate) map[string]struct{} {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || len(candidates) == 0 {
		return nil
	}
	// Do not let an ID prefix or a topic word inside a different ID claim another card.
	ids := strings.FieldsFunc(strings.ToLower(trimmed), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	})
	var named map[string]struct{}
	hasReference := false
	for _, id := range ids {
		if !strings.HasPrefix(id, "todo_") {
			continue
		}
		hasReference = true
		for _, c := range candidates {
			if strings.EqualFold(c.id, id) {
				if named == nil {
					named = map[string]struct{}{}
				}
				named[c.id] = struct{}{}
			}
		}
	}
	if hasReference {
		return named
	}
	textLatin, textCJK := SupervisorTopicSignals(trimmed)
	singleExplicit := len(candidates) == 1 && IsShortExplicitDecisionReply(trimmed)
	var selected string
	for _, c := range candidates {
		if !singleExplicit && !candidateMatchesTopic(c, textLatin, textCJK) {
			continue
		}
		// A topic common to multiple cards cannot identify the intended countdown.
		if selected != "" {
			return nil
		}
		selected = c.id
	}
	if selected == "" {
		return nil
	}
	return map[string]struct{}{selected: {}}
}

func candidateMatchesTopic(c SupervisorCandidate, textLatin, textCJK map[string]struct{}) bool {
	if len(textLatin) == 0 && len(textCJK) == 0 {
		return false
	}
	fields := make([]string, 0, 3+len(c.optionLabels))
	fields = append(fields, c.title, c.headline, c.reason)
	fields = append(fields, c.optionLabels...)
	for _, field := range fields {
		if field == "" {
			continue
		}
		latin, cjk := SupervisorTopicSignals(field)
		for tok := range latin {
			if _, hit := textLatin[tok]; hit {
				return true
			}
		}
		for bg := range cjk {
			if _, hit := textCJK[bg]; hit {
				return true
			}
		}
	}
	return false
}

var supervisorLatinStopwords = map[string]struct{}{
	"about": {}, "above": {}, "actually": {}, "after": {}, "again": {}, "against": {},
	"already": {}, "also": {}, "although": {}, "always": {}, "another": {}, "answer": {},
	"anyone": {}, "anything": {}, "around": {}, "author": {}, "back": {}, "because": {},
	"been": {}, "before": {}, "being": {}, "below": {}, "best": {}, "between": {},
	"both": {}, "card": {}, "change": {}, "check": {}, "choose": {}, "come": {},
	"context": {}, "could": {}, "decide": {}, "decision": {}, "different": {}, "does": {},
	"done": {}, "during": {}, "each": {}, "even": {}, "everyone": {}, "everything": {},
	"false": {}, "first": {}, "from": {}, "give": {}, "going": {}, "good": {},
	"have": {}, "help": {}, "here": {}, "however": {}, "instead": {}, "into": {},
	"issue": {}, "just": {}, "keep": {}, "know": {}, "later": {}, "like": {},
	"look": {}, "made": {}, "make": {}, "making": {}, "many": {}, "maybe": {},
	"might": {}, "more": {}, "most": {}, "much": {}, "must": {}, "need": {},
	"never": {}, "next": {}, "none": {}, "nothing": {}, "only": {}, "option": {},
	"options": {}, "other": {}, "over": {}, "plan": {}, "please": {}, "probably": {},
	"question": {}, "really": {}, "reply": {}, "review": {}, "same": {}, "should": {},
	"since": {}, "some": {}, "someone": {}, "something": {}, "start": {}, "still": {},
	"stop": {}, "such": {}, "sure": {}, "take": {}, "task": {}, "than": {},
	"that": {}, "their": {}, "them": {}, "then": {}, "there": {}, "these": {},
	"they": {}, "think": {}, "this": {}, "those": {}, "though": {}, "through": {},
	"time": {}, "today": {}, "true": {}, "under": {}, "until": {}, "update": {},
	"used": {}, "user": {}, "uses": {}, "using": {}, "very": {}, "wait": {},
	"want": {}, "well": {}, "were": {}, "what": {}, "when": {}, "where": {},
	"which": {}, "while": {}, "will": {}, "with": {}, "within": {}, "without": {},
	"work": {}, "would": {},
}

// i18n-ignore: CJK topic stop-bigrams used strictly for matching owner utterances against card metadata.
var supervisorCJKStopBigrams = func() map[string]struct{} {
	stops := make(map[string]struct{})
	// i18n-ignore: Chinese input tokens shared across UI locales.
	for _, word := range strings.Fields(`一下 一些 一个 一起 不过 不能 不要 不是 之前 之后
什么 今天 他们 以及 但是 使用 你们 先看 关于 其他
决定 出现 另外 可以 可能 发生 大家 如果 对于 导致
应该 开始 或者 所以 处理 完成 实现 帮我 情况 我们
感觉 方面 时候 明天 昨天 有点 没有 准备 然后 现在
目前 直接 看看 知道 确认 继续 自己 觉得 请帮 还是
这个 这些 这样 这里 进行 通过 那个 那些 那样 那里
问题 需要 东西 事情 地方 已经 怎么 因为 选择 方案
还有 希望`) {
		stops[word] = struct{}{}
	}
	return stops
}()

// SupervisorTopicSignals extracts normalized non-stopword Latin tokens (length >= 4,
// containing at least one letter) and non-stopword CJK bigrams from text.
func SupervisorTopicSignals(text string) (latin, cjk map[string]struct{}) {
	var latBuf []rune
	var latHasLetter bool
	flushLat := func() {
		if len(latBuf) >= 4 && latHasLetter {
			tok := string(latBuf)
			if _, stop := supervisorLatinStopwords[tok]; !stop {
				if latin == nil {
					latin = map[string]struct{}{}
				}
				latin[tok] = struct{}{}
			}
		}
		latBuf = latBuf[:0]
		latHasLetter = false
	}
	var hanBuf []rune
	flushHan := func() {
		if len(hanBuf) >= 2 {
			for i := 0; i+1 < len(hanBuf); i++ {
				bg := string(hanBuf[i : i+2])
				if _, stop := supervisorCJKStopBigrams[bg]; stop {
					continue
				}
				if cjk == nil {
					cjk = map[string]struct{}{}
				}
				cjk[bg] = struct{}{}
			}
		}
		hanBuf = hanBuf[:0]
	}
	for _, r := range text {
		switch {
		case unicode.Is(unicode.Han, r):
			flushLat()
			hanBuf = append(hanBuf, r)
		case r >= 'A' && r <= 'Z':
			flushHan()
			latBuf = append(latBuf, r+'a'-'A')
			latHasLetter = true
		case r >= 'a' && r <= 'z':
			flushHan()
			latBuf = append(latBuf, r)
			latHasLetter = true
		case r >= '0' && r <= '9':
			flushHan()
			latBuf = append(latBuf, r)
		default:
			flushLat()
			flushHan()
		}
	}
	flushLat()
	flushHan()
	return latin, cjk
}

// IsShortExplicitDecisionReply reports whether a single-line utterance is a lone option
// letter/number or a short explicit choice/deferral cue suitable for handing back when a
// single decision card is open.
func IsShortExplicitDecisionReply(trimmed string) bool {
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n") {
		return false
	}
	if isLoneOptionToken(trimmed) {
		return true
	}
	runes := utf8.RuneCountInString(trimmed)
	if runes > 64 {
		return false
	}
	words := supervisorUtteranceWords(trimmed)
	if len(words) > 0 && len(words) <= 10 && isEnglishExplicitDecisionCue(words) {
		return true
	}
	return runes <= 16 && isCJKExplicitDecisionCue(trimmed)
}

func isLoneOptionToken(s string) bool {
	s = strings.TrimFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r)
	})
	if len(s) != 1 {
		return false
	}
	c := s[0]
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '1' && c <= '9')
}

func supervisorUtteranceWords(s string) []string {
	var words []string
	var buf []rune
	flush := func() {
		if len(buf) > 0 {
			words = append(words, string(buf))
			buf = buf[:0]
		}
	}
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z':
			buf = append(buf, r+'a'-'A')
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			buf = append(buf, r)
		case r == '\'' || r == '’':
		default:
			flush()
		}
	}
	flush()
	return words
}

func isChoiceOrdinalWord(w string) bool {
	if len(w) == 1 {
		c := w[0]
		return (c >= 'a' && c <= 'z') || (c >= '1' && c <= '9')
	}
	switch w {
	case "first", "second", "third", "fourth", "one", "two", "three", "four":
		return true
	}
	return false
}

func wordsContainPhrase(words []string, phrase ...string) bool {
	if len(phrase) == 0 || len(words) < len(phrase) {
		return false
	}
	for i := 0; i <= len(words)-len(phrase); i++ {
		ok := true
		for j, p := range phrase {
			if words[i+j] != p {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

var englishDeferralPhrases = [][]string{
	{"let", "me", "think"}, {"think", "it", "over"}, {"hold", "on"}, {"hold", "off"},
	{"wait", "on", "that"}, {"wait", "on", "this"}, {"wait", "a", "sec"}, {"wait", "a", "second"},
	{"wait", "a", "moment"}, {"wait", "a", "bit"}, {"wait", "please"},
	{"pause", "default"}, {"pause", "the", "default"}, {"pause", "that"}, {"pause", "this"}, {"pause", "it"},
	{"not", "yet"}, {"skip", "that"}, {"skip", "this"}, {"skip", "it"},
	{"cancel", "that"}, {"cancel", "this"}, {"cancel", "it"},
	{"defer", "that"}, {"defer", "this"}, {"defer", "it"},
	{"postpone", "that"}, {"postpone", "this"}, {"postpone", "it"},
	{"dont", "proceed"}, {"do", "not", "proceed"},
}

func isEnglishExplicitDecisionCue(words []string) bool {
	for i := 0; i+1 < len(words); i++ {
		if words[i] == "option" && isChoiceOrdinalWord(words[i+1]) {
			return true
		}
	}
	if len(words) <= 6 {
		for i, w := range words {
			next := -1
			switch w {
			case "choose", "pick", "select", "take", "use", "prefer":
				next = i + 1
			case "go":
				if i+1 < len(words) && words[i+1] == "with" {
					next = i + 2
				}
			}
			if next >= 0 && next < len(words) {
				if words[next] == "the" || words[next] == "option" {
					next++
				}
				if next < len(words) && isChoiceOrdinalWord(words[next]) {
					return true
				}
			}
		}
		if wordsContainPhrase(words, "first", "one") ||
			wordsContainPhrase(words, "second", "one") ||
			wordsContainPhrase(words, "third", "one") {
			return true
		}
	}
	for _, phrase := range englishDeferralPhrases {
		if wordsContainPhrase(words, phrase...) {
			return true
		}
	}
	if len(words) <= 2 {
		for _, w := range words {
			switch w {
			case "wait", "pause", "skip", "cancel", "defer", "postpone":
				return true
			}
		}
	}
	return false
}

// i18n-ignore: CJK choice and deferral cues matched against owner utterances in supervisor conversations.
var cjkDeferralCues = strings.Fields(`暂缓 先等等 先等一下 等一下 等等 稍等 先暂停 暂停默认 先别 先不要
先不动 先不执行 再想想 我想想 考虑一下 再考虑 晚点再说 晚点决定 先跳过 跳过这个
取消这个`)

// i18n-ignore: short standalone CJK choice/deferral utterances.
var cjkShortExactCues = strings.Fields(`第一个 第二个 第三个 第四个 第1个 第2个 第3个 第4个 跳过 取消
暂停 别动`)

func isCJKExplicitDecisionCue(s string) bool {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsPunct(r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	compact := b.String()
	if compact == "" {
		return false
	}
	// i18n-ignore: CJK explicit option selection prefixes ("选A", "选第一个", "选项1").
	for _, prefix := range []string{"选项", "选"} {
		if idx := strings.Index(compact, prefix); idx >= 0 {
			if hasCJKChoiceSuffix(compact[idx+len(prefix):]) {
				return true
			}
		}
	}
	for _, cue := range cjkDeferralCues {
		if strings.Contains(compact, cue) {
			return true
		}
	}
	if utf8.RuneCountInString(compact) <= 6 {
		for _, cue := range cjkShortExactCues {
			if strings.Contains(compact, cue) {
				return true
			}
		}
	}
	return false
}

// i18n-ignore: CJK option ordinal suffixes after "选" / "选项".
func hasCJKChoiceSuffix(rest string) bool {
	if rest == "" {
		return false
	}
	r, size := utf8.DecodeRuneInString(rest)
	if (r >= 'a' && r <= 'z') || (r >= '1' && r <= '9') {
		return true
	}
	if r == '第' && len(rest) > size {
		next, _ := utf8.DecodeRuneInString(rest[size:])
		switch next {
		case '1', '2', '3', '4', '5', '6', '7', '8', '9', '一', '二', '三', '四', '五':
			return true
		}
	}
	return false
}
