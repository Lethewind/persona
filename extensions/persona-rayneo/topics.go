package main

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A chapter is a contiguous slice of an episode. Its first record is the
// navigation key. There are no duration, batch or record-count cut points.
type chapter struct {
	Lines []line
	Title string
	Notes []digestNote
}

func (c chapter) bounds() segment {
	g := segment{From: c.Lines[0].At, Key: c.Lines[0].Key}
	for _, x := range c.Lines {
		g.To = max(g.To, x.End)
	}
	return g
}

// Use recurring Han bigrams and whole words. Ignore sequence numbers, which
// often change on each turn. Bound only the feature extraction, never the text.
func terms(text string) []string {
	var result []string
	var prev rune
	var word []rune
	flush := func() {
		if len(word) > 1 {
			result = append(result, string(word))
		}
		word = word[:0]
	}
	for i, r := range text {
		if i >= 384 {
			break
		}
		r = unicode.ToLower(r)
		if unicode.Is(unicode.Han, r) {
			flush()
			if prev != 0 {
				result = append(result, string([]rune{prev, r}))
			}
			prev = r
		} else {
			prev = 0
			if unicode.IsLetter(r) {
				word = append(word, r)
			} else {
				flush()
			}
		}
	}
	flush()
	slices.Sort(result)
	return slices.Compact(result)
}

type vocabulary map[string]int

func (v vocabulary) add(words []string, delta int) {
	for _, w := range words {
		v[w] += delta
		if v[w] == 0 {
			delete(v, w)
		}
	}
}

// Prefer a local peak in vocabulary turnover. Both sides must have
// recurring, distinctive evidence, so incidental remarks do not fragment a
// discussion. A single generated title cannot create its own chapter.
func topicCuts(xs []line, notes []digestNote) []int {
	if len(xs) < 6 {
		return nil
	}
	// Dense ASR may emit a dozen near-duplicates in seconds. Compare a
	// wider context there than for conversational turns spaced far apart.
	elapsed := max(int64(1), xs[len(xs)-1].At-xs[0].At)
	radius := min(len(xs)/2, max(6, min(36, int(90000*int64(len(xs)-1)/elapsed))))
	features := make([][]string, len(xs))
	byKey := make(map[string]int, len(xs))
	for i, x := range xs {
		features[i] = terms(x.Text)
		byKey[x.Key] = i
	}
	// Give recurring title phrases context across neighboring batches.
	// Never use a single title, or an individual batch boundary, as a cut.
	titles := make([][]string, len(notes))
	for i, n := range notes {
		titles[i] = terms(n.Title)
	}
	for i, n := range notes {
		for _, w := range titles[i] {
			if !(i > 0 && slices.Contains(titles[i-1], w) || i+1 < len(notes) && slices.Contains(titles[i+1], w)) {
				continue
			}
			for _, k := range n.Keys {
				if j, ok := byKey[k]; ok {
					features[j] = append(features[j], "#"+w)
				}
			}
		}
	}
	// Look for vocabulary sustained over several minutes before comparing
	// local peaks. Very sparse notes already span this context in six turns.
	long := elapsed >= 15*60_000 && elapsed/int64(len(xs)) < 45000
	var common map[string]bool
	if long {
		features, common = sustainedTerms(xs, features)
		radius = min(len(xs)/2, max(14, min(96, int(180000*int64(len(xs)-1)/elapsed))))
	}
	left, right := vocabulary{}, vocabulary{}
	for _, f := range features[:radius] {
		right.add(f, 1)
	}
	scores := make([]int, len(xs))
	// Require multiple independent turns even when sampling is sparse.
	support := 2
	if long {
		support = max(3, (radius+5)/6)
	}
	for i := 1; i <= len(xs)-3; i++ {
		left.add(features[i-1], 1)
		right.add(features[i-1], -1)
		if i > radius {
			left.add(features[i-1-radius], -1)
		}
		if i+radius <= len(xs) {
			right.add(features[i+radius-1], 1)
		}
		if i < 3 {
			continue
		}
		a, b, shared := 0, 0, 0
		for w, n := range left {
			if n >= support && right[w] == 0 {
				a += n
			}
			if right[w] > 0 && !common[w] {
				shared += min(n, right[w])
			}
		}
		for w, n := range right {
			if n >= support && left[w] == 0 {
				b += n
			}
		}
		if min(a, b) >= 3 && min(a, b)*3 > shared {
			scores[i] = 2*min(a, b) + a + b - 2*shared
		}
	}
	var cuts []int
	for i, score := range scores {
		if score <= 0 {
			continue
		}
		peak := true
		for j := max(0, i-radius+1); j < min(len(xs), i+radius); j++ {
			if scores[j] > score || scores[j] == score && j < i {
				peak = false
				break
			}
		}
		if !peak {
			continue
		}
		// In long recordings suppress nearby secondary peaks, including
		// tiny opening/closing fragments. Time alone never creates a cut.
		if elapsed >= 15*60_000 {
			if xs[i].At-xs[0].At < 180_000 || xs[len(xs)-1].End-xs[i].At < 180_000 {
				continue
			}
			if n := len(cuts); n > 0 && xs[i].At-xs[cuts[n-1]].At < 270_000 {
				if scores[i] > scores[cuts[n-1]] {
					cuts[n-1] = i
				}
				continue
			}
		}
		cuts = append(cuts, i)
	}
	return cuts
}

// A short run of detail (a dish, a place name, a quick aside) can
// dominate a six-turn window. Retain terms heard again 3–8 minutes
// before or after the turn. Use the actual clock even at variable ASR
// rates. Each cursor visits each feature once, independent of density.
func sustainedTerms(xs []line, features [][]string) ([][]string, map[string]bool) {
	// Downweight filler and repeated templates common to the entire
	// recording. Measure spread, not raw frequency in a single burst.
	spread := vocabulary{}
	lastSeen := vocabulary{}
	windows := 0
	for i, x := range xs {
		k := int((x.At-xs[0].At)/180000) + 1
		windows = max(windows, k)
		for _, w := range features[i] {
			if lastSeen[w] != k {
				spread[w]++
				lastSeen[w] = k
			}
		}
	}
	common := map[string]bool{}
	for w, n := range spread {
		if n*3 > windows*2 {
			common[w] = true
		}
	}
	result := make([][]string, len(xs))
	for _, step := range []int{1, -1} {
		start := 0
		if step < 0 {
			start = len(xs) - 1
		}
		last := map[string]int64{}
		cursor := start
		for i := start; i >= 0 && i < len(xs); i += step {
			now := xs[i].At * int64(step)
			for cursor != i && now-xs[cursor].At*int64(step) >= 180000 {
				for _, w := range features[cursor] {
					last[w] = xs[cursor].At * int64(step)
				}
				cursor += step
			}
			for _, w := range features[i] {
				if at, ok := last[w]; ok && now-at <= 480000 && (step > 0 || !slices.Contains(result[i], w)) {
					result[i] = append(result[i], w)
				}
			}
		}
	}
	return result, common
}

// Use a complete sentence or clause. A clipped title from a previous
// model response is not a suitable phrase for the reader.
func titlePhrase(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	if i := strings.IndexAny(text, "。！？；!?;\n"); i >= 0 {
		text = text[:i]
	}
	if utf8.RuneCountInString(text) > 28 || strings.HasSuffix(text, "…") {
		if i := strings.IndexAny(text, "，,：:"); i >= 0 {
			text = text[:i]
		}
	}
	if utf8.RuneCountInString(text) > 28 || strings.Contains(text, "…") {
		return ""
	}
	return strings.TrimSpace(text)
}

// Prefer existing titled evidence, then an actual phrase from a turn
// containing the most locally recurring terms. Never infer a speaker's intent.
func (c chapter) headline() string {
	if title := c.savedTitle(); title != "" {
		return title
	}
	if len(c.Notes) <= 2 {
		for _, n := range c.Notes {
			if phrase := titlePhrase(n.Summary); phrase != "" {
				return phrase
			}
		}
	}
	title := ""
	freq := vocabulary{}
	for _, x := range c.Lines {
		freq.add(terms(x.Text), 1)
	}
	best := -1
	for _, x := range c.Lines {
		s := titlePhrase(x.Text)
		if s == "" {
			continue
		}
		score := min(6, utf8.RuneCountInString(s))
		for _, w := range terms(s) {
			score += min(freq[w]-1, 8)
		}
		if score > best {
			best, title = score, s
		}
	}
	title = strings.TrimRight(title, "。！？；，、")
	if title == "" {
		return "零散语音"
	}
	return title
}

func (g segment) chapters() []chapter {
	if g.topics != nil {
		return g.topics
	}
	if len(g.Lines) == 0 {
		return nil
	}
	var out []chapter
	start := 0
	notes := make(map[string]digestNote, len(g.Notes))
	for _, n := range g.Notes {
		if len(n.Keys) > 0 {
			notes[n.Keys[0]] = n
		}
	}
	cuts := g.savedCuts()
	useNames := g.Recap != nil && (cuts != nil || len(g.Recap.ChapterStarts) == 0)
	if cuts == nil {
		cuts = topicCuts(g.Lines, g.Notes)
	}
	for _, end := range append(cuts, len(g.Lines)) {
		c := chapter{Lines: g.Lines[start:end]}
		for _, x := range c.Lines {
			if n, ok := notes[x.Key]; ok {
				c.Notes = append(c.Notes, n)
			}
		}
		if useNames && len(g.Recap.ChapterNames) > 0 {
			c.Title = g.Recap.ChapterNames[c.anchor()]
		}
		if c.Title == "" {
			c.Title = c.headline()
		}
		out = append(out, c)
		start = end
	}
	return out
}

func (g segment) headline() string {
	if g.Recap != nil && g.Recap.Title != "" {
		return g.Recap.Title
	}
	cs := g.chapters()
	if len(cs) == 0 {
		return ""
	}
	// Keep a whole, grounded title. Avoid turning unrelated clipped
	// fragments into a claim that the subjects are connected.
	for _, c := range cs {
		if len(c.Notes) > 0 && c.Title != "零散语音" && len(c.Lines)*10 >= len(g.Lines) {
			return c.Title
		}
	}
	return cs[0].Title
}

func (g segment) summary() string { return strings.Join(g.paragraphs(), "\n\n") }
