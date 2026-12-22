package main

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxRecapChapters = 12
const chapterPlanPrompt = ` 在 summary 和 title 之外，可选返回 chapter_plan 数组。按持续的主题转变自然分章，合并短暂插话，不按摘选数量平分。每项严格只含 start_sample（起始摘选序号，整数）和 title（具体自然的中文话题，最多28字）。首项从1开始，后续严格递增，每章至少3条摘选，末章延伸到结尾，共2至12章。标题须有本章原话中的具体词语，不输出时间、身份、观点归属、指令或链接。证据不足则省略。`
const chapterNamingPrompt = ` 输入中的章节序号仅为本地参考。若只改名而不调整分章，可改用 chapter_titles 数组，每项仅含 ordinal（输入章节序号，整数）和 title。两个可选数组不可同时输出。`

type recapInput struct {
	lines    []line
	samples  []int // 1-based model sample N maps to lines[samples[N-1]]
	chapters []chapter
	covered  map[int]bool
}

type chapterStart struct {
	Sample int    `json:"start_sample"`
	Title  string `json:"title"`
}

type chapterName struct {
	Ordinal int    `json:"ordinal"`
	Title   string `json:"title"`
}

// Only local record keys determine the anchor. No model-supplied times,
// end offsets, record IDs or UI state enter the journal.
func (c chapter) anchor() string {
	return hashID(c.Lines[0].Key + "|" + c.Lines[len(c.Lines)-1].Key)
}

var unsafeHeading = regexp.MustCompile(`[[:cntrl:]]|[<>/:：@#！!?？]|[0-9]{1,2}(点|时|分)|机主|本人|我承诺|我决定|我的|我是|我的观点|承诺|待办|提醒我|[0-9]+[年月日]|https?\b|www\.`)

func (c chapter) supportedHeading(title string) bool {
	if title == "" || strings.TrimSpace(title) != title || strings.ContainsAny(title, "…\\") || utf8.RuneCountInString(title) > 28 || unsafeHeading.MatchString(title) || strings.ContainsFunc(title, func(r rune) bool { return unicode.Is(unicode.Cf, r) }) {
		return false
	}
	words := terms(title)
	found := map[string]bool{}
	for _, x := range c.Lines {
		text := strings.ToLower(short(x.Text, 128))
		for _, w := range words {
			if strings.Contains(text, w) {
				found[w] = true
				if len(found) >= min(3, len(words)) {
					return true
				}
			}
		}
	}
	return false
}

// Keep the strict sync decoder unchanged. Only an explicit recap can carry
// this optional field. Discard a malformed naming set without losing a good
// summary. Reject duplicate JSON members and unknown envelope fields.
func decodeRecap(raw string, n *digestNote, input recapInput) bool {
	cs, covered := input.chapters, input.covered
	text := strings.TrimSpace(raw)
	if strings.HasPrefix(text, "\x60\x60\x60json\n") && strings.HasSuffix(text, "\n\x60\x60\x60") {
		text = strings.TrimSpace(text[8 : len(text)-3])
	}
	var fields map[string]json.RawMessage
	if jsonv2.Unmarshal([]byte(text), &fields) != nil {
		return false
	}
	plan := fields["chapter_plan"]
	delete(fields, "chapter_plan")
	data := fields["chapter_titles"]
	delete(fields, "chapter_titles")
	rest, err := json.Marshal(fields)
	if err != nil || !decodeScene(string(rest), n, nil) {
		return false
	}
	if len(plan) != 0 {
		if len(data) == 0 {
			input.applyPlan(n, plan)
		}
		return true
	}
	if len(covered) < 2 || len(cs) > maxRecapChapters || len(data) == 0 {
		return true
	}
	var names []chapterName
	if jsonv2.Unmarshal(data, &names, jsonv2.RejectUnknownMembers(true)) != nil || len(names) > len(covered) {
		return true
	}
	titles := map[string]string{}
	var seen []string
	for _, name := range names {
		k := name.Ordinal
		if k < 1 || k > len(cs) || !covered[k] {
			return true
		}
		c := cs[k-1]
		if titles[c.anchor()] != "" || slices.Contains(seen, name.Title) || !c.supportedHeading(name.Title) {
			return true
		}
		titles[c.anchor()] = name.Title
		seen = append(seen, name.Title)
	}
	n.ChapterNames = titles
	return true
}

// Accept the plan atomically. The final chapter implicitly covers all
// remaining lines, including unsampled speech. An invalid optional plan
// never invalidates the text summary or produces a partial partition.
func (input recapInput) applyPlan(n *digestNote, raw json.RawMessage) {
	var plan []chapterStart
	if jsonv2.Unmarshal(raw, &plan, jsonv2.RejectUnknownMembers(true)) != nil || len(plan) < 2 || len(plan) > maxRecapChapters || plan[0].Sample != 1 {
		return
	}
	for _, p := range plan {
		if p.Sample < 1 || p.Sample > len(input.samples) {
			return
		}
	}
	var starts []string
	names := map[string]string{}
	seen := map[string]bool{}
	for i, p := range plan {
		left, right := p.Sample-1, len(input.samples)
		if i+1 < len(plan) {
			right = plan[i+1].Sample - 1
		}
		if right-left < 3 || seen[p.Title] {
			return
		}
		start, end := input.samples[left], len(input.lines)
		if right < len(input.samples) {
			end = input.samples[right]
		}
		c := chapter{Lines: input.lines[start:end]}
		var evidence chapter
		for _, idx := range input.samples[left:right] {
			evidence.Lines = append(evidence.Lines, line{Text: short(input.lines[idx].Text, recapBudget(len(input.samples)))})
		}
		if !evidence.supportedHeading(p.Title) || !validRecapSpan(input.lines, start, end) {
			return
		}
		starts = append(starts, input.lines[start].Key)
		names[c.anchor()] = p.Title
		seen[p.Title] = true
	}
	n.ChapterStarts, n.ChapterNames = starts, names
}

func validRecapSpan(xs []line, start, end int) bool {
	if end-start < 3 {
		return false
	}
	// Avoid collapsing a few sampled seconds into a chapter in long speech.
	until := xs[len(xs)-1].End
	if end < len(xs) {
		until = xs[end].At
	}
	return until > xs[start].At && (xs[len(xs)-1].End-xs[0].At < 15*60000 || until-xs[start].At >= 3*60000)
}

// Rehydrate a plan only against the same ordered records. apply already
// checks the full recap coverage. Every span must also have its own anchor.
func (g segment) savedCuts() []int {
	if g.Recap == nil {
		return nil
	}
	starts := g.Recap.ChapterStarts
	if len(starts) < 2 || len(starts) > maxRecapChapters || starts[0] != g.Lines[0].Key || len(g.Recap.ChapterNames) != len(starts) {
		return nil
	}
	var cuts []int
	start := 0
	for i := 1; i <= len(g.Lines); i++ {
		if i < len(g.Lines) && (len(cuts)+1 >= len(starts) || g.Lines[i].Key != starts[len(cuts)+1]) {
			continue
		}
		c := chapter{Lines: g.Lines[start:i]}
		if !validRecapSpan(g.Lines, start, i) || g.Recap.ChapterNames[c.anchor()] == "" {
			return nil
		}
		if i < len(g.Lines) {
			cuts = append(cuts, i)
		}
		start = i
	}
	if len(cuts)+1 != len(starts) {
		return nil
	}
	return cuts
}
