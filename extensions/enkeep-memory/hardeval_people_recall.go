package main

import (
	"cmp"
	"fmt"
	"io"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// The hub reads a memory_sources contribution completely (every memory.entries page, 200 entries a page, at most 250
// pages) into its cache before decisions_query recall scores over it. A simulation that only looks at page 1 hides
// every entry ranked below the first MaxLimit entries; on a large state that is where person:fact:<id> (rank 860)
// lands behind portraits (890) and ledger/portrait points, so it reported 0 objective person hits that the hub would
// have delivered.
const (
	hubRecallPageLimit = 200
	hubRecallPagesMost = 250
)

// collabHubPoolAllWithV05 reads every page of memory.entries the way the hub's complete read does (HubPageWith with the
// after cursor until has_more is false or the page bound is reached), with the same time-clean v0.5 extras as
// collabHubPage1WithV05. Without v0.5 extras it falls back to page 1 (the legacy collab path is unchanged).
// The answer is in the hub's batch order: entries that are not active are dropped, ids seen before are dropped (the
// first counts), then standing first and higher ranks first, stable among equals.
func collabHubPoolAllWithV05(st *store.State, ov *overview.State, f heFilter, day string, budget int, v05 heV05Options) []memsrc.Entry {
	if !v05.enabled() {
		return collabHubPage1WithV05(st, ov, f, day, budget, v05)
	}
	bundle := buildHeV05DayBundle(st, ov, f, day, asOfDayForCutoff(st, day), v05)
	return collabHubPoolFromBundle(bundle, budget)
}

func collabHubPoolFromBundle(bundle heV05DayBundle, budget int) []memsrc.Entry {
	var all []memsrc.Entry
	seen := map[string]bool{}
	after := ""
	for range hubRecallPagesMost {
		res, _, err := memsrc.HubPageWith(bundle.daySt, nil, bundle.extras, memsrc.Params{
			Contribution:  memorySourceID,
			Limit:         hubRecallPageLimit,
			After:         after,
			ResidentBytes: budget,
			AsOfDay:       bundle.asOfDay,
		})
		if err != nil {
			break
		}
		for _, e := range res.Entries {
			if seen[e.ID] || e.Status != "active" || strings.TrimSpace(e.Text) == "" {
				continue
			}
			seen[e.ID] = true
			all = append(all, e)
		}
		if !res.HasMore || res.After == "" || res.After == after {
			break
		}
		after = res.After
	}
	memsrc.ClearPagePoolCache() // the read is complete: the cached pool must not keep the day's state alive
	slices.SortStableFunc(all, func(x, y memsrc.Entry) int {
		if x.Standing != y.Standing {
			if x.Standing {
				return -1
			}
			return 1
		}
		return cmp.Compare(y.Rank, x.Rank)
	})
	return all
}

// hubVisible mirrors Hub's nonSensitiveExtensionEntries visibility gate:
// entries carrying any sensitive category or restricted origin_space are hidden in ordinary non-sensitive
// collaboration scenes while remaining tagged in the extension's single-source wire export.
func hubVisible(e memsrc.Entry) bool {
	return len(e.Categories) == 0 && strings.TrimSpace(e.OriginSpace) == ""
}

// hubRecallScoped simulates the hub's decisions_query recall over the extension's cached entries
// (memory_extension_source.go recallExtensionMemory) with strict scene-level category gating:
//   - visibility first: an entry carrying any category outside allowedCategories or restricted origin_space is never scored;
//   - an entry is a candidate when at least one query term occurs in its subjects (tags), facet, text or categories;
//   - candidates order: all terms matched first, more matched terms, then score (exact subject hits*40 + subject
//     hits*15 + matched terms*10 + rank), then rank, then the hub's assembled order (most important first);
//   - a byte budget of maxBytes over the entries' texts, skipping one that does not fit.
//
// Each tag is one decisions_query call; hits across tags are merged without repeats.
func hubRecallScoped(pool []memsrc.Entry, tags, allowedCategories []string, maxBytes int) (string, []memsrc.Entry) {
	allowed := map[string]bool{}
	for _, c := range allowedCategories {
		if c = strings.ToLower(strings.TrimSpace(c)); c != "" {
			allowed[c] = true
		}
	}
	return hubRecall(pool, tags, func(e memsrc.Entry) bool {
		return strings.TrimSpace(e.OriginSpace) == "" && hubEntryCategoriesAllowed(e, allowed)
	}, maxBytes)
}

// hubRecallAll is hubRecallScoped with hubVisible (non-sensitive, non-restricted-space visibility),
// matching Hub single-point visibility gating over the extension's single-source tagged export.
func hubRecallAll(pool []memsrc.Entry, tags []string, maxBytes int) (string, []memsrc.Entry) {
	return hubRecall(pool, tags, hubVisible, maxBytes)
}

// hubRecall is the hub's ranked decisions_query recall over pool; visible (nil: every entry) is applied before scoring.
func hubRecall(pool []memsrc.Entry, tags []string, visible func(memsrc.Entry) bool, maxBytes int) (string, []memsrc.Entry) {
	if len(tags) == 0 || maxBytes <= 0 {
		return "", nil
	}
	if hubRecallSNRFromEnvironment() {
		return hubRecallSNRMulti(pool, tags, visible, maxBytes)
	}
	type scored struct {
		e            memsrc.Entry
		fullMatch    bool
		matchedTerms int
		score        int
		order        int
	}
	matched := map[string]bool{}
	var lines []string
	var hits []memsrc.Entry
	for _, rawTag := range tags {
		terms := hubRecallTerms(rawTag)
		if len(terms) == 0 {
			continue
		}
		var cands []scored
		// The hub's assembled batch is the extension's order reversed (most important last); a later index wins ties.
		for i, e := range pool {
			if visible != nil && !visible(e) {
				continue
			}
			m, subj, exact := hubRecallScore(e, terms)
			if m == 0 {
				continue
			}
			cands = append(cands, scored{e: e, fullMatch: m == len(terms), matchedTerms: m,
				score: exact*40 + subj*15 + m*10 + e.Rank, order: len(pool) - 1 - i})
		}
		slices.SortStableFunc(cands, func(x, y scored) int {
			if x.fullMatch != y.fullMatch {
				if x.fullMatch {
					return -1
				}
				return 1
			}
			if c := cmp.Compare(y.matchedTerms, x.matchedTerms); c != 0 {
				return c
			}
			if c := cmp.Compare(y.score, x.score); c != 0 {
				return c
			}
			if c := cmp.Compare(y.e.Rank, x.e.Rank); c != 0 {
				return c
			}
			return cmp.Compare(y.order, x.order)
		})
		left := maxBytes
		for _, c := range cands {
			text := strings.TrimSpace(c.e.Text)
			if len(text) > left {
				continue
			}
			left -= len(text)
			if !matched[c.e.ID] {
				matched[c.e.ID] = true
				lines = append(lines, fmt.Sprintf("- [%s] %s", c.e.ID, text))
				hits = append(hits, c.e)
			}
			if left == 0 {
				break
			}
		}
	}
	if len(lines) == 0 {
		return "", nil
	}
	return strings.Join(lines, "\n") + "\n", hits
}

func hubRecallTerms(tag string) []string {
	var out []string
	for _, t := range strings.Fields(strings.ToLower(tag)) {
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

// hubRecallSubjects normalizes and bounds e.Subjects identically to Hub memoryExtensionEntryOf
// (whitespace collapsed, each <= MaxSubject runes, deduplicated case-insensitively, capped at MaxSubjects).
func hubRecallSubjects(e memsrc.Entry) []string {
	var tags []string
	for _, s := range e.Subjects {
		s = strings.Join(strings.Fields(s), " ")
		if s == "" || utf8.RuneCountInString(s) > memsrc.MaxSubject {
			continue
		}
		low := strings.ToLower(s)
		if slices.Contains(tags, low) {
			continue
		}
		tags = append(tags, low)
		if len(tags) == memsrc.MaxSubjects {
			break
		}
	}
	return tags
}

// hubRecallScore mirrors the hub's scoreRecallEntry: subjects are the entry's tags (whitespace collapsed, at most 16,
// each at most 80 characters, as memoryExtensionEntryOf keeps them).
func hubRecallScore(e memsrc.Entry, terms []string) (matched, subjectHits, exactSubjectHits int) {
	text := strings.ToLower(e.Text)
	facet := strings.ToLower(e.Facet)
	tags := hubRecallSubjects(e)
	cats := make([]string, len(e.Categories))
	for i, c := range e.Categories {
		cats[i] = strings.ToLower(c)
	}
	for _, term := range terms {
		inTag, exactTag := false, false
		for _, v := range tags {
			if strings.Contains(v, term) {
				inTag = true
				if v == term {
					exactTag = true
				}
			}
		}
		inFacet := facet != "" && strings.Contains(facet, term)
		inCat := false
		for _, v := range cats {
			if strings.Contains(v, term) {
				inCat = true
				break
			}
		}
		if inTag || inFacet || strings.Contains(text, term) || inCat {
			matched++
			if inTag || inFacet {
				subjectHits++
			}
			if exactTag || facet == term {
				exactSubjectHits++
			}
		}
	}
	return matched, subjectHits, exactSubjectHits
}

// --- Hub mainEntityMemorySection mirror (<= 1,536 B, memory_entity.go) ---

const (
	hubQueryMaxBytes = 4096

	// hubMainEntityMaxBytes mirrors Hub memoryMainEntityMax (memory_entity.go).
	hubMainEntityMaxBytes = 1536
)

var hubContextTagRe = regexp.MustCompile(`(?i)<(\s*/?\s*persona-context\b)`)

func hubContextBody(s string) string {
	if !strings.ContainsRune(s, '<') {
		return s
	}
	return hubContextTagRe.ReplaceAllString(s, "&lt;$1")
}

func hubOneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// normalizeHubMemoryLine mirrors Hub memory_entity.go normalizeMemoryLine.
func normalizeHubMemoryLine(text string) string {
	return strings.ToLower(hubOneLine(hubContextBody(text)))
}

// hubClipUTF8Bytes truncates s to at most maxBytes UTF-8 bytes without splitting multi-byte runes.
func hubClipUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// standingIDsAndTextsFromPool builds standing dedup sets from e.Standing entries in pool plus optional extra IDs/texts,
// mirroring Hub memory_entity.go standingMemoryIDsAndTexts.
func standingIDsAndTextsFromPool(pool []memsrc.Entry, extraIDs, extraTexts []string) (map[string]bool, map[string]bool) {
	ids := map[string]bool{}
	texts := map[string]bool{}
	for _, e := range pool {
		if !e.Standing {
			continue
		}
		if e.ID != "" {
			ids[e.ID] = true
		}
		if norm := normalizeHubMemoryLine(e.Text); norm != "" {
			texts[norm] = true
		}
	}
	for _, id := range extraIDs {
		if id = strings.TrimSpace(id); id != "" {
			ids[id] = true
		}
	}
	for _, raw := range extraTexts {
		s := strings.TrimSpace(raw)
		s = strings.TrimPrefix(s, "- ")
		if norm := normalizeHubMemoryLine(s); norm != "" {
			texts[norm] = true
		}
	}
	return ids, texts
}

// hubGenericEntityStopwords mirrors Hub memory_entity.go genericEntityStopwords 1:1.
var hubGenericEntityStopwords = map[string]bool{
	"persona": true, "assistant": true, "agent": true, "agents": true,
	"task": true, "tasks": true, "todo": true, "todos": true,
	"test": true, "tests": true, "testing": true, "doc": true, "docs": true, "document": true,
	"system": true, "model": true, "models": true, "config": true, "configuration": true,
	"tool": true, "tools": true, "plan": true, "plans": true, "report": true, "reports": true,
	"note": true, "notes": true, "project": true, "projects": true, "memory": true,
	"code": true, "deploy": true, "release": true, "issue": true, "issues": true,
	"fix": true, "bug": true, "feature": true, "data": true, "file": true, "files": true,
	"script": true, "scripts": true, "service": true, "services": true, "server": true, "client": true,
	"user": true, "users": true, "work": true, "chat": true, "message": true, "messages": true,
	"status": true, "review": true, "launch": true, "push": true, "pull": true, "merge": true,
	"build": true, "check": true, "dispatch": true, "ask": true, "reply": true,
	"workflow": true, "judgement": true, "interaction": true, "world": true, "people": true,
	"profile": true, "general": true, "global": true, "default": true, "main": true, "core": true,
	"update": true, "change": true, "list": true, "read": true, "write": true, "run": true, "start": true, "stop": true,
	"任务": true, "测试": true, "文档": true, "系统": true, "模型": true, "配置": true, "工具": true,
	"方案": true, "实验": true, "报告": true, "笔记": true, "项目": true, "助手": true, "对话": true,
	"记忆": true, "平台": true, "代码": true, "开发": true, "部署": true, "发布": true, "问题": true,
	"修复": true, "需求": true, "计划": true, "日志": true, "数据": true, "文件": true, "目录": true,
	"脚本": true, "接口": true, "服务": true, "版本": true, "用户": true, "工作": true, "沟通": true,
	"协作": true, "汇报": true, "提问": true, "派活": true, "评审": true, "验收": true, "开工": true,
	"回复": true, "排期": true, "门禁": true, "待办": true, "设置": true, "消息": true, "通知": true,
	"提醒": true, "摘要": true, "总结": true, "规则": true, "规矩": true, "原则": true, "策略": true,
	"状态": true, "进展": true, "结果": true, "决定": true, "决策": true, "背景": true, "信息": true,
	"内容": true, "方式": true, "流程": true, "时间": true, "今天": true, "明天": true, "昨天": true,
	"最近": true, "现在": true, "所有": true, "全部": true, "通用": true, "全局": true, "默认": true,
	"其他": true, "个人": true, "主要": true, "基础": true, "核心": true, "用户侧写": true,
}

func hubIsASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func hubIsASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func hubHasASCIILetter(s string) bool {
	for i := 0; i < len(s); i++ {
		if (s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z') {
			return true
		}
	}
	return false
}

func hubContainsLetter(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

func hubHighDiscriminabilitySubject(raw string) (norm string, ascii bool, ok bool) {
	norm = strings.ToLower(strings.Join(strings.Fields(raw), " "))
	if norm == "" || hubGenericEntityStopwords[norm] {
		return "", false, false
	}
	if hubIsASCIIString(norm) {
		if len(norm) < 3 || !hubHasASCIILetter(norm) {
			return "", true, false
		}
		return norm, true, true
	}
	if utf8.RuneCountInString(norm) < 2 || !hubContainsLetter(norm) {
		return "", false, false
	}
	return norm, false, true
}

func hubMatchASCIIWholeWord(textLower, termLower string) bool {
	if termLower == "" || len(termLower) > len(textLower) {
		return false
	}
	start := 0
	for {
		idx := strings.Index(textLower[start:], termLower)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(termLower)
		leftOK := pos == 0 || !hubIsASCIIAlnum(textLower[pos-1])
		rightOK := end == len(textLower) || !hubIsASCIIAlnum(textLower[end])
		if leftOK && rightOK {
			return true
		}
		start = pos + 1
	}
}

func hubMatchEntityInQuery(queryLower, subject string) (int, bool) {
	norm, ascii, ok := hubHighDiscriminabilitySubject(subject)
	if !ok {
		return 0, false
	}
	if ascii {
		if hubMatchASCIIWholeWord(queryLower, norm) {
			return len(norm), true
		}
		if slash := strings.LastIndexByte(norm, '/'); slash >= 0 && slash+1 < len(norm) {
			if repo, repoASCII, repoOK := hubHighDiscriminabilitySubject(norm[slash+1:]); repoOK && repoASCII && hubMatchASCIIWholeWord(queryLower, repo) {
				return len(repo), true
			}
		}
		return 0, false
	}
	if strings.Contains(queryLower, norm) {
		return utf8.RuneCountInString(norm), true
	}
	return 0, false
}

// hubMainEntityMemorySection mirrors Hub memory_entity.go mainEntityMemorySection (<= 1,536 B, non-sensitive only,
// standing-deduped, ordered by hitCount -> longestHit -> Rank -> Hub order).
func hubMainEntityMemorySection(
	pool []memsrc.Entry,
	visible func(memsrc.Entry) bool,
	standingIDs, standingTexts map[string]bool,
	query string,
	maxBytes int,
) (string, []memsrc.Entry, int) {
	qTrim := strings.TrimSpace(hubClipUTF8Bytes(query, hubQueryMaxBytes))
	if qTrim == "" {
		return "", nil, 0
	}
	if maxBytes <= 0 {
		maxBytes = hubMainEntityMaxBytes
	}
	queryLower := strings.ToLower(qTrim)
	type matchedEntry struct {
		entry      memsrc.Entry
		hitCount   int
		longestHit int
		order      int
	}
	var matches []matchedEntry
	for idx, e := range pool {
		if visible != nil && !visible(e) {
			continue
		}
		// Hub nonSensitiveExtensionEntries strictly excludes entries carrying any sensitive category or space.
		if len(e.Categories) > 0 || strings.TrimSpace(e.OriginSpace) != "" {
			continue
		}
		if standingIDs[e.ID] {
			continue
		}
		normText := normalizeHubMemoryLine(e.Text)
		if normText == "" || standingTexts[normText] {
			continue
		}
		hits, longest := 0, 0
		seenSubjects := map[string]bool{}
		for _, subj := range hubRecallSubjects(e) {
			if n, ok := hubMatchEntityInQuery(queryLower, subj); ok {
				if !seenSubjects[subj] {
					seenSubjects[subj] = true
					hits++
				}
				if n > longest {
					longest = n
				}
			}
		}
		if hits == 0 {
			continue
		}
		// Hub b.Entries is reversed relative to extension pool order (most important last); later index wins ties.
		matches = append(matches, matchedEntry{
			entry:      e,
			hitCount:   hits,
			longestHit: longest,
			order:      len(pool) - 1 - idx,
		})
	}
	if len(matches) == 0 {
		return "", nil, 0
	}
	slices.SortStableFunc(matches, func(x, y matchedEntry) int {
		if c := cmp.Compare(y.hitCount, x.hitCount); c != 0 {
			return c
		}
		if c := cmp.Compare(y.longestHit, x.longestHit); c != 0 {
			return c
		}
		if c := cmp.Compare(y.entry.Rank, x.entry.Rank); c != 0 {
			return c
		}
		return cmp.Compare(y.order, x.order)
	})
	left := maxBytes
	used := 0
	seenNorm := map[string]bool{}
	var lines []string
	var selected []memsrc.Entry
	for _, m := range matches {
		line := hubOneLine(hubContextBody(m.entry.Text))
		if line == "" {
			continue
		}
		norm := normalizeHubMemoryLine(line)
		if seenNorm[norm] {
			continue
		}
		if len(line) > left {
			continue
		}
		seenNorm[norm] = true
		left -= len(line)
		used += len(line)
		lines = append(lines, "  - "+line)
		selected = append(selected, m.entry)
		if left == 0 {
			break
		}
	}
	if len(lines) == 0 {
		return "", nil, 0
	}
	section := "- 本轮提及实体的相关记忆（自动带出的非敏感局部规矩与事实；本轮用得上时才用，不要转告别人）：\n" + strings.Join(lines, "\n") + "\n"
	return section, selected, used
}

// dqPoolCache keeps the decisions-query-sim arm's complete hub read for one (budget, day) at a time: a day's pool is
// built once and reused for all of that day's incidents and repeats, and dropped when the run moves to the next day,
// so a long run never holds more than one complete read (a W48-sized pool is tens of MB). Each build is logged with
// its duration, entry count and heap in use, so a slow or memory-heavy day shows up in the run's stderr.
type dqPoolCache struct {
	log    io.Writer
	key    string
	pool   []memsrc.Entry
	builds int
}

func newDQPoolCache(log io.Writer) *dqPoolCache { return &dqPoolCache{log: log} }

func (c *dqPoolCache) get(key string, build func() []memsrc.Entry) []memsrc.Entry {
	if c.builds > 0 && c.key == key {
		return c.pool
	}
	c.key, c.pool = "", nil // release the previous day's pool before building the next one
	start := time.Now()
	pool := build()
	c.key, c.pool = key, pool
	c.builds++
	if c.log != nil {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		fmt.Fprintf(c.log, "[collab] decisions-query-sim pool %s: %d entries, built in %s, heap in use %d MiB\n",
			key, len(pool), time.Since(start).Round(time.Millisecond), ms.HeapInuse>>20)
	}
	return pool
}
