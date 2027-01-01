package memsrc

import (
	"fmt"
	"math/bits"
	"math/rand"
	"strings"
	"testing"
)

// refRecallTokenSet is the matcher before the single-pass scan: a table scan for
// ASCII terms followed by one strings.Contains per non-ASCII term.
type refRecallTokenSet struct {
	tokens       [64]string
	needBoundary [64]bool
	asciiFirst   [256]uint64
	asciiSecond  [256]uint64
	hasASCII     bool
	nonASCIIIdx  [64]uint8
	nonASCIIN    int
}

func (s *refRecallTokenSet) add(idx int, tokLower string) {
	tokLower = strings.ToLower(tokLower)
	if idx < 0 || idx >= 64 || len(tokLower) < 2 {
		return
	}
	s.tokens[idx] = tokLower
	if !isAllASCII(tokLower) {
		s.nonASCIIIdx[s.nonASCIIN] = uint8(idx)
		s.nonASCIIN++
		return
	}
	s.hasASCII = true
	s.needBoundary[idx] = len(tokLower) <= 3 && isPureASCIIWord(tokLower)
	bit := uint64(1) << uint(idx)
	for pos, tbl := range [2]*[256]uint64{&s.asciiFirst, &s.asciiSecond} {
		b := tokLower[pos]
		tbl[b] |= bit
		if b >= 'a' && b <= 'z' {
			tbl[b-('a'-'A')] |= bit
		}
	}
}

func (s *refRecallTokenSet) matchSlice(texts []string, matched uint64) uint64 {
	for _, hay := range texts {
		if len(hay) < 2 {
			continue
		}
		if s.hasASCII {
			for i, limit := 0, len(hay)-2; i <= limit; i++ {
				for m := s.asciiFirst[hay[i]] & s.asciiSecond[hay[i+1]] &^ matched; m != 0; m &= m - 1 {
					idx := bits.TrailingZeros64(m)
					tok := s.tokens[idx]
					end := i + len(tok)
					if end > len(hay) {
						continue
					}
					if s.needBoundary[idx] && ((i > 0 && isRecallASCIIAlphaNum(hay[i-1])) || (end < len(hay) && isRecallASCIIAlphaNum(hay[end]))) {
						continue
					}
					if hasPrefixASCIIFold(hay[i+2:], tok[2:]) {
						matched |= uint64(1) << uint(idx)
					}
				}
			}
		}
		for k := 0; k < s.nonASCIIN; k++ {
			idx := int(s.nonASCIIIdx[k])
			if bit := uint64(1) << uint(idx); matched&bit == 0 && strings.Contains(hay, s.tokens[idx]) {
				matched |= bit
			}
		}
	}
	return matched
}

func refRecallMatch(qTerms []RecallQueryTerm, ents, projs, texts []string) (uint64, uint16, uint16) {
	var query, anchors refRecallTokenSet
	for i := 0; i < len(qTerms) && i < 64; i++ {
		if len(qTerms[i].Token) >= 2 {
			query.add(i, qTerms[i].Token)
		}
	}
	for i := 0; i < len(ents) && i < 16; i++ {
		if len(ents[i]) >= 2 {
			anchors.add(i, ents[i])
		}
	}
	for i := 0; i < len(projs) && i < 16; i++ {
		if len(projs[i]) >= 2 {
			anchors.add(16+i, projs[i])
		}
	}
	sm := anchors.matchSlice(texts, 0)
	return query.matchSlice(texts, 0), uint16(sm), uint16(sm >> 16)
}

func matcherTerms(tokens []string) []RecallQueryTerm {
	terms := make([]RecallQueryTerm, len(tokens))
	for i, tok := range tokens {
		terms[i].Token = tok
	}
	return terms
}

func TestRecallMatcherAgreesWithPerTermSearch(t *testing.T) {
	ascii := []string{"a", "B", "k", "z", "id", "ID", "Ci", "1", "-", " ", "deploy"}
	other := []string{"é", "É", "ß", "\u212a", "д", "Д", "部", "署", "不", "上", "下", "中", "😀", "😁", "\xe4", "\xb8", "\xff", "\ufffd"}
	kinds := [][]string{ascii, other, append(append([]string{}, ascii...), other...)}
	counts := []int{0, 1, 2, 3, 4, 5, 6, 12, 50, 64, 70}
	r := rand.New(rand.NewSource(1))
	join := func(pool []string, n int) string {
		var sb strings.Builder
		for ; n > 0; n-- {
			sb.WriteString(pool[r.Intn(len(pool))])
		}
		return sb.String()
	}
	hits := 0
	for round := 0; round < 6000; round++ {
		texts := make([]string, 1+r.Intn(4))
		for i := range texts {
			texts[i] = join(kinds[2], r.Intn(24))
		}
		tokens := func(n int) []string {
			kind := r.Intn(len(kinds))
			out := make([]string, n)
			for i := range out {
				out[i] = join(kinds[kind], 1+r.Intn(3))
				// Byte slices of a text give long overlapping terms and split runes.
				if hay := texts[r.Intn(len(texts))]; kind == 2 && hay != "" && r.Intn(2) == 0 {
					from := r.Intn(len(hay))
					out[i] = hay[from : from+1+r.Intn(len(hay)-from)]
				}
			}
			return out
		}
		terms := matcherTerms(tokens(counts[r.Intn(len(counts))]))
		ents, projs := tokens(r.Intn(20)), tokens(r.Intn(20))
		m := NewRecallTokenMatcher(terms, ents, projs)
		gotT, gotE, gotP := m.Match(texts)
		wantT, wantE, wantP := refRecallMatch(terms, ents, projs, texts)
		if gotT != wantT || gotE != wantE || gotP != wantP {
			t.Fatalf("round %d: got %x %x %x, want %x %x %x\nterms %q\nentities %q\nprojects %q\ntexts %q",
				round, gotT, gotE, gotP, wantT, wantE, wantP, terms, ents, projs, texts)
		}
		hits += bits.OnesCount64(wantT)
	}
	if hits < 6000 {
		t.Fatalf("only %d term hits, the inputs no longer exercise the matcher", hits)
	}
}

func TestRecallMatcherTermRules(t *testing.T) {
	cases := []struct {
		name  string
		terms []string
		text  string
		want  uint64
	}{
		{"one-byte terms are ignored", []string{"a", "\u212a", "部"}, "a k 部", 0b100},
		{"two-byte rune at the end", []string{"é"}, "café", 1},
		{"four-byte runes sharing three bytes", []string{"😀", "😁"}, "ok😁", 0b10},
		{"invalid bytes in a term become U+FFFD", []string{"\xe4", "\xe4\xb8"}, "\xe4\xb8 \ufffd\ufffd", 0b10},
		{"invalid bytes in a text", []string{"部署", "署网"}, "\xe9部署\xe9\x83网", 0b01},
		{"overlapping terms", []string{"部署", "署网", "部署网关", "网关部"}, "部署网关", 0b0111},
		{"CJK head and ASCII tail", []string{"支付 service", "数据 bus"}, "数据 service 支付 service", 0b01},
		{"short words need boundaries", []string{"id", "ci", "k8s"}, "uuid 部CI署 k8s1", 0b010},
		{"ASCII terms fold case", []string{"Deploy", "gateway"}, "DEPLOY GateWay", 0b11},
		{"non-ASCII terms do not fold the text", []string{"É", "部k", "k部"}, "É 部K K部", 0},
		{"terms past the 64th are ignored", strings.Split(strings.Repeat("部署 ", 70), " "), "部署", ^uint64(0)},
	}
	// The padding never matches. With an ASCII term in the set, the same terms go through the table scan.
	for _, pad := range [][]string{nil, {"zzzz"}} {
		for _, c := range cases {
			m := NewRecallTokenMatcher(matcherTerms(append(c.terms[:len(c.terms):len(c.terms)], pad...)), nil, nil)
			if got, _, _ := m.Match([]string{"", "x", c.text}); got != c.want {
				t.Errorf("%s with padding %q: got %b, want %b", c.name, pad, got, c.want)
			}
		}
	}
}

const matcherQueryZH = "灰度发布之后延迟升高先回滚还是先看缓存配置再确认一下预算和重试的设置情况，消息队列积压时要不要直接改线上参数并且通知值班同学一起检查告警"

var (
	matcherWordsEN = strings.Fields("deploy gateway canary rollout review pipeline latency broker schema checklist " +
		"index cache readback config staging token retry budget export snapshot quota shard replica failover metric " +
		"alert dashboard runbook incident postmortem ticket owner release branch merge rebase commit lint fixture mock " +
		"timeout backoff queue worker cursor lease session cookie header payload")
	matcherWordsZH = strings.Fields("部署 网关 灰度 回滚 评审 流水线 延迟 消息队列 表结构 检查清单 索引 缓存 配置 预发环境 重试 预算 导出 快照 先确认再执行 不要直接改线上")
)

func matcherCorpus(length int, pools ...[]string) [][]string {
	r := rand.New(rand.NewSource(3))
	out := make([][]string, 179)
	for i := range out {
		words := make([]string, length)
		for w := range words {
			pool := pools[r.Intn(len(pools))]
			words[w] = pool[r.Intn(len(pool))]
		}
		out[i] = []string{fmt.Sprintf("en-%05d", i), "service triage", strings.Join(words, " "), "project:project-3"}
	}
	return out
}

// matcherQuery returns n terms; a mixed query alternates CJK and ASCII terms.
func matcherQuery(kind string, n int) []RecallQueryTerm {
	zh, _ := TokenizeRecallQueryTerms(matcherQueryZH)
	en := matcherTerms(matcherWordsEN)
	switch kind {
	case "CJK":
		return zh[:n]
	case "ASCII":
		return en[:n]
	}
	out := make([]RecallQueryTerm, n)
	for i := range out {
		out[i] = [2][]RecallQueryTerm{zh, en}[i%2][i/2]
	}
	return out
}

// BenchmarkRecallMatcher matches one query against 179 entries, the size of a full hot index.
func BenchmarkRecallMatcher(b *testing.B) {
	texts := map[string][][]string{
		"CJK": matcherCorpus(25, matcherWordsZH), "EN": matcherCorpus(25, matcherWordsEN), "MIX": matcherCorpus(25, matcherWordsEN, matcherWordsZH),
		"EN-long": matcherCorpus(150, matcherWordsEN),
	}
	for _, kind := range []string{"CJK", "ASCII", "MIX"} {
		for _, n := range []int{1, 2, 5, 12, 50} {
			if kind == "MIX" && n == 1 {
				continue
			}
			m := NewRecallTokenMatcher(matcherQuery(kind, n), nil, nil)
			for _, lang := range []string{"CJK", "EN", "EN-long", "MIX"} {
				b.Run(fmt.Sprintf("query=%s/terms=%d/text=%s", kind, n, lang), func(b *testing.B) {
					for i := 0; i < b.N; i++ {
						for _, t := range texts[lang] {
							m.Match(t)
						}
					}
				})
			}
		}
	}
}

// BenchmarkRecallMatcherNames matches an ASCII entity name next to 12 names with a CJK head and an English tail, or next
// to French names, whose accented letters are frequent in French text.
func BenchmarkRecallMatcherNames(b *testing.B) {
	mixed := []string{"gateway"}
	for i, head := range matcherWordsZH[:12] {
		mixed = append(mixed, head+" "+matcherWordsEN[i])
	}
	french := []string{"gateway", "qualité", "clé", "mémoire", "école", "équipe"}
	wordsFR := strings.Fields("le réseau a été vérifié après la mise à jour et le délai reste élevé pour chaque requête déjà envoyée")
	for _, c := range []struct {
		name  string
		names []string
		texts [][]string
	}{
		{"mixed/text=CJK", mixed, matcherCorpus(25, matcherWordsZH)},
		{"mixed/text=EN", mixed, matcherCorpus(25, matcherWordsEN)},
		{"mixed/text=EN-long", mixed, matcherCorpus(150, matcherWordsEN)},
		{"french/text=FR", french, matcherCorpus(25, wordsFR)},
		{"french/text=FR-long", french, matcherCorpus(150, wordsFR)},
	} {
		m := NewRecallTokenMatcher(nil, c.names, nil)
		b.Run("names="+c.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				for _, t := range c.texts {
					m.Match(t)
				}
			}
		})
	}
}
