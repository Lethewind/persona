package main

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Use the chapter's recurring vocabulary to pick a representative saved title.
// A one-off detail from the first sync batch need not name a long discussion.
func (c chapter) savedTitle() string {
	freq := vocabulary{}
	var prefix []rune
	titled := 0
	for _, n := range c.Notes {
		if n.Title == "" {
			continue
		}
		words := []rune(n.Title)
		if titled == 0 {
			prefix = words
		} else {
			k := 0
			for k < min(len(words), len(prefix)) && words[k] == prefix[k] {
				k++
			}
			prefix = prefix[:k]
		}
		titled++
		freq.add(terms(n.Title), 1)
	}
	// Prefer the common subject over a single subtopic, e.g. a shared
	// subject followed by a different qualifier in each note.
	if titled >= 3 && (strings.HasSuffix(string(prefix), "的") || strings.HasSuffix(string(prefix), "第") || strings.HasSuffix(string(prefix), "：")) {
		subject := strings.TrimRight(strings.TrimSuffix(string(prefix), "第"), " 的与和、：·-")
		if utf8.RuneCountInString(subject) >= 4 && !strings.HasPrefix(subject, "关于") {
			return subject
		}
	}
	// Distinct titles can all be informative. Prefer one that also
	// describes the transcribed conversation beyond its own batch.
	spoken := vocabulary{}
	for _, x := range c.Lines {
		spoken.add(terms(x.Text), 1)
	}
	best, title := 0, ""
	for _, n := range c.Notes {
		titleText := titlePhrase(n.Title)
		switch titleText {
		case "", "其他", "未命名", "暂无主题", "未知", "未知主题", "日常对话", "对话摘要", "零散语音", "无有效内容":
			continue
		}
		words := terms(titleText)
		if len(words) == 0 {
			continue
		}
		score := 0
		for _, w := range words {
			score += (freq[w]-1)*4 + min(12, spoken[w])
		}
		// A phrase repeated through the discussion is a better label than
		// an incidental detail with many overlapping bigrams in one turn.
		score = score*100/len(words) + min(len(words), 10)
		for _, w := range words {
			if spoken[w] >= max(3, len(c.Lines)/6) {
				score += 60
			}
		}
		if score > best {
			best, title = score, titleText
		}
	}
	return title
}

type fact struct {
	text, qualifiers string
	words            []string
	order, score     int
}

// Extract complete sentences, retaining dates, quantities, uncertainty and
// speaker attribution as written. Never join clauses into an inferred claim.
func sentences(text string) []string {
	var out []string
	start := 0
	for i, r := range text {
		switch r {
		case '。', '！', '？', '!', '?', '\n':
		case '.':
			if i+1 < len(text) && text[i+1] != ' ' {
				continue
			}
		default:
			continue
		}
		end := i + utf8.RuneLen(r)
		if s := strings.TrimSpace(text[start:end]); s != "" {
			out = append(out, s)
		}
		start = end
	}
	if s := strings.TrimSpace(text[start:]); s != "" {
		out = append(out, s)
	}
	return out
}

func newFact(s string, order int) fact {
	words := terms(s)
	// Do not treat an updated figure or a negation as the same statement.
	var qualifiers strings.Builder
	for _, r := range s {
		if unicode.IsDigit(r) || strings.ContainsRune("不未否没无或拟约可能暂一二三四五六七八九十百千万零两", r) {
			qualifiers.WriteRune(r)
		}
	}
	return fact{text: s, words: words, order: order, score: min(len(words), 16), qualifiers: qualifiers.String()}
}

func duplicate(a, b fact) bool {
	if a.text == b.text {
		return true
	}
	if a.qualifiers != b.qualifiers || min(len(a.words), len(b.words)) < 3 {
		return false
	}
	common := 0
	for _, w := range a.words {
		if _, ok := slices.BinarySearch(b.words, w); ok {
			common++
		}
	}
	return common*4 >= 3*max(len(a.words), len(b.words))
}

// Select a few complementary facts instead of concatenating the batch
// abstracts. Score topical support and concrete details, then restore time order.
func (c chapter) highlights(previous []fact) []fact {
	var candidates []fact
	seen := map[string]bool{}
	topic := terms(c.Title)
	for _, n := range c.Notes {
		for _, s := range sentences(n.Summary) {
			if strings.Trim(s, " 。！？!?…-·.") == "" {
				continue
			}
			if seen[s] || utf8.RuneCountInString(s) > 160 {
				continue
			}
			seen[s] = true
			f := newFact(s, len(candidates))
			for _, w := range topic {
				if _, ok := slices.BinarySearch(f.words, w); ok {
					f.score += 2
				}
			}
			if strings.ContainsAny(s, "0123456789") {
				f.score += 4
			}
			if strings.Contains(s, "改为") || strings.Contains(s, "确定") || strings.Contains(s, "决定") || strings.Contains(s, "仍需") {
				f.score += 5
			}
			candidates = append(candidates, f)
		}
	}
	var selected []fact
	remaining := 180
	for len(selected) < 3 {
		best, score := -1, -1
		for i, f := range candidates {
			if f.score < 0 || utf8.RuneCountInString(f.text)+1 > remaining {
				continue
			}
			if slices.ContainsFunc(previous, func(other fact) bool { return duplicate(f, other) }) ||
				slices.ContainsFunc(selected, func(other fact) bool { return duplicate(f, other) }) {
				candidates[i].score = -1
				continue
			}
			value := f.score
			for _, other := range selected {
				if f.order >= other.order-1 && f.order <= other.order+1 {
					value -= 3
				}
			}
			if value > score {
				best, score = i, value
			}
		}
		if best < 0 {
			break
		}
		remaining -= utf8.RuneCountInString(candidates[best].text) + 1
		selected = append(selected, candidates[best])
		candidates[best].score = -1
	}
	slices.SortFunc(selected, func(a, b fact) int { return a.order - b.order })
	return selected
}

// Combine later evidence on a recurring subject, including corrections.
// Favor substantive topics while keeping their original order of appearance.
// Chapter navigation and the underlying notes always retain full coverage.
func overviewTopics(cs []chapter) []chapter {
	type subject struct {
		chapter
		first, size int
	}
	var subjects []subject
	byTitle := map[string]int{}
	for i, c := range cs {
		j, ok := byTitle[c.Title]
		if !ok {
			j = len(subjects)
			byTitle[c.Title] = j
			subjects = append(subjects, subject{chapter: chapter{Title: c.Title}, first: i})
		}
		s := &subjects[j]
		s.Notes = append(s.Notes, c.Notes...)
		if len(c.Lines) > len(s.Lines) {
			s.Lines = c.Lines
		}
		s.size += len(c.Lines)
	}
	if len(subjects) > 6 {
		slices.SortStableFunc(subjects, func(a, b subject) int { return b.size - a.size })
		subjects = subjects[:6]
		slices.SortFunc(subjects, func(a, b subject) int { return a.first - b.first })
	}
	result := make([]chapter, 0, len(subjects))
	for _, s := range subjects {
		result = append(result, s.chapter)
	}
	return result
}

func (g segment) paragraphs() []string {
	if g.Recap != nil {
		return strings.Split(g.Recap.Summary, "\n")
	}
	var out []string
	var previous []fact
	for _, c := range overviewTopics(g.chapters()) {
		selected := c.highlights(previous)
		previous = append(previous, selected...)

		if len(selected) == 0 {
			if len(c.Notes) > 0 && len(previous) > 0 {
				continue
			}
			var quotes []string
			for _, i := range []int{0, len(c.Lines) / 2, len(c.Lines) - 1} {
				q := "「" + short(c.Lines[i].Text, 64) + "」"
				if !slices.Contains(quotes, q) {
					quotes = append(quotes, q)
				}
			}
			out = append(out, "原话摘录 · "+strings.Join(quotes, " "))
			continue
		}
		var paragraph strings.Builder
		for _, f := range selected {
			paragraph.WriteString(f.text)
			last, _ := utf8.DecodeLastRuneInString(f.text)
			if !strings.ContainsRune("。！？!?.”", last) {
				paragraph.WriteString("。")
			}
		}
		out = append(out, paragraph.String())
	}
	return out
}
