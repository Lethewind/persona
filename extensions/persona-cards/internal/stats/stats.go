// Package stats measures how the owner writes to other people, locally and without a model: message length,
// sentence-final particles, punctuation, emoji, mixing English into Chinese, lists, and capitalization in English.
// The numbers go to the drafting model as context and onto the card's evidence, never the lines themselves.
package stats

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Line is one line the owner typed to someone, already cleaned and scrubbed.
type Line struct {
	Text    string `json:"text"`
	Date    string `json:"date"`
	Kind    string `json:"kind"`    // dm or group
	Setting string `json:"setting"` // familiar, formal, or "" when unknown
	Lang    string `json:"lang"`    // zh, en, ja
	Source  string `json:"source"`  // the chat's source (lark, wechat, …)
}

// Particles are the Chinese sentence-final particles counted.
var Particles = []string{"哈哈", "嗯", "哈", "吧", "哦", "啊", "呢", "啦", "嘛", "呀"}

// Profile is one group of lines measured.
type Profile struct {
	Lines        int                `json:"lines"`
	Days         int                `json:"days"`
	MedianRunes  int                `json:"median_runes"`
	AvgRunes     float64            `json:"avg_runes"`
	Particles    map[string]float64 `json:"particles,omitempty"` // share of zh lines ending with each
	EndPeriod    float64            `json:"end_period"`          // zh lines ending with 。
	NoEndPunct   float64            `json:"no_end_punct"`        // lines ending without any punctuation
	Exclaim      float64            `json:"exclaim"`
	Question     float64            `json:"question"`
	Ellipsis     float64            `json:"ellipsis"`
	Tilde        float64            `json:"tilde"`
	Emoji        float64            `json:"emoji"`
	MixedEnglish float64            `json:"mixed_english"` // zh lines with an English word
	List         float64            `json:"list"`
	Multiline    float64            `json:"multiline"`
	EnCapital    float64            `json:"en_capital,omitempty"` // en lines starting with a capital letter
	EnLines      int                `json:"en_lines,omitempty"`
	ZhLines      int                `json:"zh_lines,omitempty"`
}

// Compute measures lines. An empty input is an empty profile.
func Compute(lines []Line) Profile {
	p := Profile{Lines: len(lines), Particles: map[string]float64{}}
	if len(lines) == 0 {
		return p
	}
	days := map[string]bool{}
	lengths := make([]int, 0, len(lines))
	total := 0
	var zh, en, endPeriod, noEnd, exclaim, question, ellipsis, tilde, emoji, mixed, list, multi, enCap int
	particle := map[string]int{}
	for _, l := range lines {
		days[l.Date] = true
		n := utf8.RuneCountInString(l.Text)
		lengths = append(lengths, n)
		total += n
		t := strings.TrimSpace(l.Text)
		last, _ := utf8.DecodeLastRuneInString(t)
		if !unicode.IsPunct(last) && !isEmoji(last) && !unicode.IsSymbol(last) {
			noEnd++
		}
		if strings.ContainsAny(t, "!！") {
			exclaim++
		}
		if strings.ContainsAny(t, "?？") {
			question++
		}
		if strings.Contains(t, "…") || strings.Contains(t, "...") {
			ellipsis++
		}
		if strings.ContainsAny(t, "~～") {
			tilde++
		}
		if hasEmoji(t) {
			emoji++
		}
		if strings.Contains(t, "\n") {
			multi++
		}
		if isList(t) {
			list++
		}
		switch l.Lang {
		case "zh", "ja":
			zh++
			if last == '。' {
				endPeriod++
			}
			if hasEnglishWord(t) {
				mixed++
			}
			trimmed := strings.TrimRightFunc(t, func(r rune) bool { return unicode.IsPunct(r) || unicode.IsSpace(r) || isEmoji(r) })
			for _, pt := range Particles {
				if strings.HasSuffix(trimmed, pt) {
					particle[pt]++
					break
				}
			}
		case "en":
			en++
			first, _ := utf8.DecodeRuneInString(t)
			if unicode.IsUpper(first) {
				enCap++
			}
		}
	}
	sort.Ints(lengths)
	p.Days = len(days)
	p.MedianRunes = lengths[len(lengths)/2]
	p.AvgRunes = round(float64(total) / float64(len(lines)))
	share := func(k, of int) float64 {
		if of == 0 {
			return 0
		}
		return round(float64(k) / float64(of))
	}
	n := len(lines)
	p.NoEndPunct, p.Exclaim, p.Question = share(noEnd, n), share(exclaim, n), share(question, n)
	p.Ellipsis, p.Tilde, p.Emoji = share(ellipsis, n), share(tilde, n), share(emoji, n)
	p.List, p.Multiline = share(list, n), share(multi, n)
	p.ZhLines, p.EnLines = zh, en
	p.EndPeriod, p.MixedEnglish = share(endPeriod, zh), share(mixed, zh)
	p.EnCapital = share(enCap, en)
	for k, v := range particle {
		p.Particles[k] = share(v, zh)
	}
	return p
}

func round(f float64) float64 { return float64(int(f*100+0.5)) / 100 }

func isList(t string) bool {
	for _, line := range strings.Split(t, "\n") {
		s := strings.TrimSpace(line)
		if strings.HasPrefix(s, "- ") || strings.HasPrefix(s, "• ") || strings.HasPrefix(s, "* ") {
			return true
		}
		if len(s) > 2 && s[0] >= '1' && s[0] <= '9' && (s[1] == '.' || s[1] == ')' || strings.HasPrefix(s[1:], "、")) {
			return true
		}
	}
	return false
}

func hasEnglishWord(t string) bool {
	run := 0
	for _, r := range t {
		if r < utf8.RuneSelf && unicode.IsLetter(r) {
			run++
			if run >= 2 {
				return true
			}
			continue
		}
		run = 0
	}
	return false
}

func isEmoji(r rune) bool {
	return r >= 0x1F300 && r <= 0x1FAFF || r >= 0x2600 && r <= 0x27BF
}

func hasEmoji(t string) bool {
	for _, r := range t {
		if isEmoji(r) {
			return true
		}
	}
	return strings.Contains(t, "[") && strings.Contains(t, "]") && strings.ContainsAny(t, "笑哭赞捂脸")
}

// Summary is the profile in one compact line of numbers for the drafting model (shares are 0–1).
func (p Profile) Summary() string {
	if p.Lines == 0 {
		return "no lines"
	}
	var parts []string
	parts = append(parts, fmt.Sprintf("lines=%d days=%d median_len=%d avg_len=%.1f", p.Lines, p.Days, p.MedianRunes, p.AvgRunes))
	parts = append(parts, fmt.Sprintf("no_end_punct=%.2f exclaim=%.2f question=%.2f ellipsis=%.2f tilde=%.2f emoji=%.2f list=%.2f multiline=%.2f",
		p.NoEndPunct, p.Exclaim, p.Question, p.Ellipsis, p.Tilde, p.Emoji, p.List, p.Multiline))
	if p.ZhLines > 0 {
		keys := make([]string, 0, len(p.Particles))
		for k := range p.Particles {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		var ps []string
		for _, k := range keys {
			ps = append(ps, fmt.Sprintf("%s=%.2f", k, p.Particles[k]))
		}
		parts = append(parts, fmt.Sprintf("zh_lines=%d end_with_period=%.2f mixed_english=%.2f final_particles{%s}", p.ZhLines, p.EndPeriod, p.MixedEnglish, strings.Join(ps, " ")))
	}
	if p.EnLines > 0 {
		parts = append(parts, fmt.Sprintf("en_lines=%d starts_capitalized=%.2f", p.EnLines, p.EnCapital))
	}
	return strings.Join(parts, "; ")
}
