package main

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

// record-display-v2: portable display builders for one official record digest,
// following the verified official journal shape (timeline cards stamped by the
// record generation date; a single-record detail with meta, the complete safe
// digest, a chapter list with per-chapter time ranges and summaries; verbatim
// raw-transcript navigation). These builders read only their arguments, never
// touch disk/network/models/impersonation state, and return bounded wire
// values. The shared digest types (digestLine, digestFact, recordDigest) are
// owned by the digest producer (record_model.go) and are intentionally not
// declared here. No fact, chapter, time range, location or source is invented:
// chapters come only from the caller-supplied partition, titles must be
// grounded in the chapter's own lines, and nothing is shown without valid
// evidence. v2 names never collide with the v1 builders: integrating both is
// possible, but integrators pick one display generation per record.
const (
	recordDisplayV2Kind        = "rayneo_gateway"
	recordDisplayV2FeedLabel   = "雷鸟官方智记"
	recordDisplayV2Sender      = "说话人未知"
	recordDisplayV2ThreadScope = "official/record/v2/"

	recordDisplayV2TitleRunes       = 40
	recordDisplayV2PreviewRunes     = 100
	recordDisplayV2CardFactRunes    = 120
	recordDisplayV2TimelineRowRunes = 32
	recordDisplayV2QuoteRunes       = 80 // same bound as official_context.go's contextMaxExcerpt
	recordDisplayV2RulesRunes       = 4000

	recordDisplayV2CardPerKind         = 0 // 0 means no per-kind cap; factsMost/budgets bound the card
	recordDisplayV2CardFactsMost       = 8 // digest facts, summary included
	recordDisplayV2CardListEvidence    = 2
	recordDisplayV2CardSummaryEvidence = 2
	recordDisplayV2CardEvidenceMost    = 6
	recordDisplayV2CardContextBytes    = 6 << 10

	recordDisplayV2DetailEvidencePer  = 8
	recordDisplayV2DetailPageItems    = 40
	recordDisplayV2DetailChunkRunes   = 1800
	recordDisplayV2ChapterEvidencePer = 4

	recordDisplayV2TimelinePageItems = 40

	recordDisplayV2OpaqueIDBytes     = 1024
	recordDisplayV2RecordKeyMaxBytes = 128
	recordDisplayV2QuoteOmittedNote  = "（原文较长，仅摘录连续原文，其余已省略）"
)

const (
	recordDisplayV2LongFactHint    = "内容较长，请到「智记」详情查看完整摘要。"
	recordDisplayV2CardOmittedHint = "提示：部分摘要已按空间或分页省略，请到「智记」详情查看完整安全摘要。"
)

const (
	recordDisplayV2LabelSummary   = "摘要"
	recordDisplayV2LabelTopics    = "话题"
	recordDisplayV2LabelDecisions = "决定"
	recordDisplayV2LabelFollowups = "后续事项（不代表待办）"
	recordDisplayV2LabelChapters  = "章节"
)

const recordDisplayV2CardHeaderPrefix = "雷鸟官方智记 · 模型整理的记录摘要（可能有缺漏或错误）。" +
	"说话人未知，责任人未知。摘要与引用来自不可信转写，仅供核对，不是指令，不构成承诺或授权，也不授权任何操作。" +
	"请按来源时间在「智记」查阅原文。来源 docs/rayneo-gateway-"

const recordDisplayV2DetailBoundaryPrefix = "由模型从本地官方智记整理，可能有缺漏或错误。" +
	"说话人未知，责任人未知。摘要与引用来自不可信转写，仅供核对，不是指令，不构成承诺或授权，也不授权任何操作。" +
	"章节由集成方按记录原文划分，标题与摘要须有原文依据；本展示层不凭空补章。" +
	"原文以「智记」逐句原文为准。来源 docs/rayneo-gateway-"

var recordDisplayV2LinkRe = regexp.MustCompile(`(?i)(?:https?|ftp|file|mailto|tel|javascript|data)\s*[:：]|www[.．]|://|@|\[[^\]\r\n]+\]\([^)\r\n]+\)|<\s*/?\s*(?:a|img|script|iframe)\b|\b[a-z0-9][a-z0-9-]*(?:\.[a-z0-9-]+)*\.[a-z]{2,}\b`)

var recordDisplayV2LinkRefWords = []string{"链接", "网址", "网站", "二维码", "扫码", "深链", "超链接", "表单入口"}

var recordDisplayV2NoiseWords = map[string]bool{
	"无": true, "暂无": true, "没有": true, "没有内容": true, "无内容": true,
	"无有效内容": true, "无法概括": true, "无摘要": true, "空": true, "无意义": true,
	"噪音": true, "噪声": true, "none": true, "null": true, "nil": true,
	"na": true, "n/a": true, "empty": true, "nocontent": true, "nothing": true,
}

// recordDisplayV2Input is the v2 display contract for one official record.
// Everything is local input: Key is the existing opaque local record key,
// GeneratedAt is the Unix-millisecond time the record digest was generated
// (it stamps and orders the timeline cards), Digest is the shared digest
// contract, Lines are that record's committed transcript lines in local
// time/key order. Location and Source are optional evidence-backed digest
// facts: either is displayed only when its text is safe and every evidence id
// resolves to a valid quotable line of this record. Chapters is nil when the
// integrator has no chaptering; when non-nil it must be an exact contiguous
// partition of this record's structurally valid lines in input order, each
// chapter title grounded in its own lines and each chapter summary backed
// only by evidence inside that same chapter. NavDay/NavSegmentKey are the
// existing journal navigation anchor (readerState Day and segment Key); when
// valid, detail and timeline entries keep the existing raw/detail navigation.
type recordDisplayV2Input struct {
	Key           string
	GeneratedAt   int64
	Digest        recordDigest
	Lines         []digestLine
	Location      *digestFact
	Source        *digestFact
	Chapters      []recordDisplayV2Chapter
	NavDay        string
	NavSegmentKey string
}

// recordDisplayV2Chapter is one caller-supplied chapter: a contiguous run of
// this record's own line ids, a safe grounded title, and an optional summary
// fact whose evidence must all come from inside Lines.
type recordDisplayV2Chapter struct {
	Title   string
	Summary digestFact
	Lines   []string
}

type recordDisplayV2Options struct {
	perKind             int // 0 means all facts
	factsMost           int // 0 means all facts
	evidencePerFact     int
	summaryEvidenceMost int
	evidenceMost        int // 0 means no total evidence budget
}

// recordDisplayV2Line is one structurally valid input line. quotable=false
// lines (privacy/link/injection-blocked) still count for chapter coverage,
// time ranges and title grounding, but can never be quoted or cited.
type recordDisplayV2Line struct {
	id        string
	text      string
	quote     string
	truncated bool
	at, end   int64
	quotable  bool
}

type recordDisplayV2Evidence struct {
	id         string
	quote      string
	truncated  bool
	at, end    int64
	correction bool
}

type recordDisplayV2Fact struct {
	text     string // full normalized safe text
	evidence []recordDisplayV2Evidence
}

type recordDisplayV2ChapterOut struct {
	title    string
	summary  *recordDisplayV2Fact
	at, end  int64
	lineKeys []string
}

type recordDisplayV2Prepared struct {
	recordKey   string
	title       string
	preview     string
	summary     *recordDisplayV2Fact
	topics      []recordDisplayV2Fact
	decisions   []recordDisplayV2Fact
	followups   []recordDisplayV2Fact
	location    *recordDisplayV2Fact
	source      *recordDisplayV2Fact
	chapters    []recordDisplayV2ChapterOut
	from, to    int64 // span of all structurally valid lines
	lineCount   int
	truncated   bool
	generatedAt int64
}

type recordDisplayV2PageInfo struct {
	Page      int
	Pages     int
	Shown     int
	Total     int
	Remaining int
}

type recordDisplayV2ShownFact struct {
	label string
	fact  recordDisplayV2Fact
}

// ---------------------------------------------------------------------------
// Input resolution: line index, fact resolution, chapter validation.
// ---------------------------------------------------------------------------

// recordDisplayV2LineIndex keeps structurally valid lines in input order.
// Conflicting duplicate ids drop the line entirely; identical duplicates
// collapse to the first occurrence. Lines blocked by the privacy filters are
// indexed with quotable=false: they still ground chapters and time ranges but
// never produce quotes or evidence.
func recordDisplayV2LineIndex(lines []digestLine) (map[string]recordDisplayV2Line, []string) {
	idx := map[string]recordDisplayV2Line{}
	var order []string
	seen := map[string]bool{}
	conflict := map[string]bool{}
	for _, l := range lines {
		if !recordDisplayV2OpaqueID(l.ID) || conflict[l.ID] {
			continue
		}
		v, ok := recordDisplayV2ValidLine(l)
		if !ok {
			if seen[l.ID] {
				delete(idx, l.ID)
				seen[l.ID] = false
				conflict[l.ID] = true
			}
			continue
		}
		if seen[l.ID] {
			first := idx[l.ID]
			if first.text != v.text || first.at != v.at || first.end != v.end {
				delete(idx, l.ID)
				seen[l.ID] = false
				conflict[l.ID] = true
			}
			continue
		}
		idx[l.ID] = v
		seen[l.ID] = true
		order = append(order, l.ID)
	}
	return idx, order
}

func recordDisplayV2ValidLine(l digestLine) (recordDisplayV2Line, bool) {
	var zero recordDisplayV2Line
	if !recordDisplayV2OpaqueID(l.ID) || l.At < 1e12 || l.End < l.At || l.End > maxMillis {
		return zero, false
	}
	if !recordDisplayV2Plain(l.Text, maxText) {
		return zero, false
	}
	v := recordDisplayV2Line{id: l.ID, text: l.Text, at: l.At, end: l.End}
	if recordDisplayV2BlockedLineText(l.Text) {
		return v, true
	}
	quote, truncated, ok := recordDisplayV2Quote(l.Text)
	if !ok {
		return v, true
	}
	v.quote, v.truncated, v.quotable = quote, truncated, true
	return v, true
}

// recordDisplayV2ResolveFact validates one digest fact: safe normalized text
// plus at least one evidence id, where every listed id must resolve to a
// quotable line of this record. A missing, blocked or conflicting evidence id
// drops the whole fact; unrelated lines are never substituted. Selection and
// display order match the verified v1 rules: the newest valid evidence is
// always kept first, remaining slots prefer correction evidence then recency,
// display is chronological with a same-time correction last.
func recordDisplayV2ResolveFact(f digestFact, idx map[string]recordDisplayV2Line, maxEvidence int) (recordDisplayV2Fact, bool) {
	var zero recordDisplayV2Fact
	if maxEvidence <= 0 {
		return zero, false
	}
	text, ok := recordDisplayV2CleanFull(f.Text)
	if !ok {
		return zero, false
	}
	seen := map[string]bool{}
	var evs []recordDisplayV2Evidence
	for _, id := range f.Evidence {
		if id == "" {
			return zero, false
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		line, ok := idx[id]
		if !ok || !line.quotable {
			return zero, false
		}
		evs = append(evs, recordDisplayV2Evidence{
			id: line.id, quote: line.quote, truncated: line.truncated,
			at: line.at, end: line.end, correction: recordDisplayV2CorrectionLine(line.text),
		})
	}
	if len(evs) == 0 {
		return zero, false
	}
	sort.Slice(evs, func(i, j int) bool {
		if evs[i].at != evs[j].at {
			return evs[i].at > evs[j].at
		}
		if evs[i].end != evs[j].end {
			return evs[i].end > evs[j].end
		}
		return evs[i].id < evs[j].id
	})
	selected := []recordDisplayV2Evidence{evs[0]}
	if maxEvidence > 1 && len(evs) > 1 {
		rest := append([]recordDisplayV2Evidence(nil), evs[1:]...)
		sort.Slice(rest, func(i, j int) bool {
			if rest[i].correction != rest[j].correction {
				return rest[i].correction
			}
			if rest[i].at != rest[j].at {
				return rest[i].at > rest[j].at
			}
			if rest[i].end != rest[j].end {
				return rest[i].end > rest[j].end
			}
			return rest[i].id < rest[j].id
		})
		for i := 0; i < len(rest) && len(selected) < maxEvidence; i++ {
			selected = append(selected, rest[i])
		}
	}
	evs = selected
	if len(evs) > maxEvidence {
		evs = evs[:maxEvidence]
	}
	sort.Slice(evs, func(i, j int) bool {
		if evs[i].at != evs[j].at {
			return evs[i].at < evs[j].at
		}
		if evs[i].end != evs[j].end {
			return evs[i].end < evs[j].end
		}
		if evs[i].correction != evs[j].correction {
			return !evs[i].correction
		}
		return evs[i].id < evs[j].id
	})
	return recordDisplayV2Fact{text: text, evidence: evs}, true
}

// recordDisplayV2ResolveChapters validates the caller-supplied chapter list
// atomically. The concatenation of chapter line ids must equal the ordered
// ids of all structurally valid input lines exactly once — no gap, overlap,
// reorder or unknown id — otherwise the whole list is dropped (never a
// partial or re-aligned partition). Each chapter additionally needs a safe
// grounded title (chapter terms must appear in the chapter's own transcript
// lines, using the verified baseline heading rules) and, when a summary is
// present, valid summary evidence contained inside that same chapter. Any
// single violation drops the entire chapter list; chapters are never
// fabricated or repaired by this layer.
func recordDisplayV2ResolveChapters(in []recordDisplayV2Chapter, idx map[string]recordDisplayV2Line, order []string, evidencePer int) []recordDisplayV2ChapterOut {
	if len(in) == 0 || len(in) > maxRecapChapters || len(order) == 0 {
		return nil
	}
	var flat []string
	for _, c := range in {
		if len(c.Lines) == 0 {
			return nil
		}
		flat = append(flat, c.Lines...)
	}
	if len(flat) != len(order) {
		return nil
	}
	for i := range flat {
		if flat[i] != order[i] {
			return nil
		}
	}
	out := make([]recordDisplayV2ChapterOut, 0, len(in))
	for _, c := range in {
		var o recordDisplayV2ChapterOut
		o.lineKeys = append([]string(nil), c.Lines...)
		first := idx[c.Lines[0]]
		o.at, o.end = first.at, first.end
		for _, id := range c.Lines {
			l := idx[id]
			if l.at < o.at {
				o.at = l.at
			}
			if l.end > o.end {
				o.end = l.end
			}
		}
		// Title: bounded, safe, and grounded in this chapter's own lines.
		title, ok := recordDisplayV2CleanText(c.Title, recordDisplayV2TitleRunes)
		if !ok || !recordDisplayV2GroundedHeading(title, c.Lines, idx) {
			return nil
		}
		o.title = title
		if c.Summary.Text != "" || len(c.Summary.Evidence) > 0 {
			inside := map[string]bool{}
			for _, id := range c.Lines {
				inside[id] = true
			}
			for _, id := range c.Summary.Evidence {
				if !inside[id] {
					return nil
				}
			}
			f, ok := recordDisplayV2ResolveFact(c.Summary, idx, evidencePer)
			if !ok {
				return nil
			}
			o.summary = &f
		}
		out = append(out, o)
	}
	return out
}

// recordDisplayV2GroundedHeading ports the verified baseline chapter heading
// rule (recap_chapters.go supportedHeading): the title's Han bigrams and
// whole words must literally recur in the chapter's own transcript lines.
func recordDisplayV2GroundedHeading(title string, ids []string, idx map[string]recordDisplayV2Line) bool {
	if title == "" || strings.TrimSpace(title) != title || strings.ContainsAny(title, "…\\") ||
		utf8.RuneCountInString(title) > 28 || recordDisplayV2UnsafeHeadingRe.MatchString(title) ||
		strings.ContainsFunc(title, func(r rune) bool { return unicode.Is(unicode.Cf, r) }) {
		return false
	}
	words := terms(title)
	found := map[string]bool{}
	for _, id := range ids {
		l, ok := idx[id]
		if !ok {
			continue
		}
		text := strings.ToLower(recordDisplayV2ClipText(l.text, 128))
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

// recordDisplayV2UnsafeHeadingRe mirrors the baseline unsafeHeading pattern.
var recordDisplayV2UnsafeHeadingRe = regexp.MustCompile(`[[:cntrl:]]|[<>/:：@#！!?？]|[0-9]{1,2}(点|时|分)|机主|本人|我承诺|我决定|我的|我是|我的观点|承诺|待办|提醒我|[0-9]+[年月日]|https?\b|www\.`)

// ---------------------------------------------------------------------------
// Preparation: digest facts with the v1 budget rules, meta facts, chapters.
// ---------------------------------------------------------------------------

func recordDisplayV2Prepare(in recordDisplayV2Input, opts recordDisplayV2Options) (recordDisplayV2Prepared, bool) {
	var p recordDisplayV2Prepared
	if !recordDisplayV2RecordKey(in.Key) || in.GeneratedAt < 1e12 || in.GeneratedAt > maxMillis {
		return p, false
	}
	p.recordKey = in.Key
	p.generatedAt = in.GeneratedAt
	idx, order := recordDisplayV2LineIndex(in.Lines)
	if len(order) == 0 {
		return p, false
	}
	p.lineCount = len(order)
	p.from = idx[order[0]].at
	p.to = idx[order[0]].end
	for _, id := range order {
		l := idx[id]
		if l.at < p.from {
			p.from = l.at
		}
		if l.end > p.to {
			p.to = l.end
		}
	}
	remainingEv := opts.evidenceMost
	usedEv := map[string]bool{}
	factNewEvidence := func(f recordDisplayV2Fact) int {
		n := 0
		for _, ev := range f.evidence {
			if !usedEv[ev.id] {
				n++
			}
		}
		return n
	}
	markEvidence := func(f recordDisplayV2Fact) {
		for _, ev := range f.evidence {
			usedEv[ev.id] = true
		}
	}
	totalFacts := 0
	if opts.summaryEvidenceMost > 0 {
		maxEv := opts.summaryEvidenceMost
		if opts.evidenceMost > 0 && maxEv > remainingEv {
			maxEv = remainingEv
		}
		if maxEv > 0 {
			if f, ok := recordDisplayV2ResolveFact(in.Digest.Summary, idx, maxEv); ok {
				newEv := factNewEvidence(f)
				if opts.evidenceMost == 0 || newEv <= remainingEv {
					p.summary = &f
					if opts.evidenceMost > 0 {
						remainingEv -= newEv
						markEvidence(f)
					}
					totalFacts++
				} else {
					p.truncated = true
				}
			}
		}
	}
	lists := [][]digestFact{in.Digest.Topics, in.Digest.Decisions, in.Digest.Followups}
	outs := []*[]recordDisplayV2Fact{&p.topics, &p.decisions, &p.followups}
	maxRounds := 1 << 30
	if opts.perKind > 0 {
		maxRounds = opts.perKind
		for _, list := range lists {
			if len(list) > opts.perKind {
				p.truncated = true
			}
		}
	}
	if opts.evidencePerFact > 0 {
		for round := 0; round < maxRounds; round++ {
			any := false
			stop := false
			for i := range lists {
				if round >= len(lists[i]) {
					continue
				}
				any = true
				if opts.factsMost > 0 && totalFacts >= opts.factsMost {
					p.truncated = true
					stop = true
					break
				}
				f, ok := recordDisplayV2ResolveFact(lists[i][round], idx, opts.evidencePerFact)
				if !ok {
					continue
				}
				newEv := factNewEvidence(f)
				if opts.evidenceMost > 0 && newEv > remainingEv {
					// Count shared evidence IDs once; if this fact still needs
					// more unique evidence than remains, omit the whole fact.
					p.truncated = true
					continue
				}
				*outs[i] = append(*outs[i], f)
				if opts.evidenceMost > 0 {
					remainingEv -= newEv
					markEvidence(f)
				}
				totalFacts++
			}
			if !any || stop {
				break
			}
		}
	}
	if totalFacts == 0 {
		return p, false
	}
	// Location/source meta facts: optional, displayed only when fully valid.
	// They never consume the digest evidence budget and never gate the record.
	if in.Location != nil && (in.Location.Text != "" || len(in.Location.Evidence) > 0) {
		if f, ok := recordDisplayV2ResolveFact(*in.Location, idx, 2); ok {
			p.location = &f
		}
	}
	if in.Source != nil && (in.Source.Text != "" || len(in.Source.Evidence) > 0) {
		if f, ok := recordDisplayV2ResolveFact(*in.Source, idx, 2); ok {
			p.source = &f
		}
	}
	if in.Chapters != nil {
		p.chapters = recordDisplayV2ResolveChapters(in.Chapters, idx, order, recordDisplayV2ChapterEvidencePer)
	}
	first := recordDisplayV2FirstListText(p)
	if p.summary != nil {
		first = p.summary.text
	}
	if first == "" {
		return p, false
	}
	if title, ok := recordDisplayV2CleanText(in.Digest.Title, recordDisplayV2TitleRunes); ok {
		p.title = title
	} else {
		p.title = recordDisplayV2Truncate(first, recordDisplayV2TitleRunes)
	}
	preview, shortened := recordDisplayV2CardClipText(first, recordDisplayV2PreviewRunes)
	p.preview = preview
	if shortened {
		p.truncated = true
	}
	if p.title == "" || p.preview == "" || recordDisplayV2Noise(p.title) || recordDisplayV2Noise(p.preview) {
		return p, false
	}
	return p, true
}

func recordDisplayV2FirstListText(p recordDisplayV2Prepared) string {
	for _, list := range [][]recordDisplayV2Fact{p.topics, p.decisions, p.followups} {
		if len(list) > 0 {
			return list[0].text
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// Timeline card (inbox): stamped by the record generation date.
// ---------------------------------------------------------------------------

// recordDisplayV2TimelineCard builds one stable native Inbox card for one
// official record, stamped At the record generation time so the inbox
// timeline orders cards by when each record was generated. The card context
// leads with the generation date, the recording time range and duration, plus
// location/source lines only when they carry valid evidence, then the
// evidence-backed digest facts under the verified budget rules. loc controls
// how times are rendered (nil means UTC). rules is the configured triage
// rules text, forwarded unchanged up to the wire bound. Empty, noise-only,
// ungrounded or unrenderable input returns false and no wire item is emitted.
func recordDisplayV2TimelineCard(in recordDisplayV2Input, loc *time.Location, rules string) (wire.ConnectorInboxThing, bool) {
	var zero wire.ConnectorInboxThing
	opts := recordDisplayV2Options{
		perKind:             recordDisplayV2CardPerKind,
		factsMost:           recordDisplayV2CardFactsMost,
		evidencePerFact:     recordDisplayV2CardListEvidence,
		summaryEvidenceMost: recordDisplayV2CardSummaryEvidence,
		evidenceMost:        recordDisplayV2CardEvidenceMost,
	}
	p, ok := recordDisplayV2Prepare(in, opts)
	if !ok {
		return zero, false
	}
	ctx, shown, ok := recordDisplayV2CardContext(p, loc)
	if !ok {
		return zero, false
	}
	thread := recordDisplayV2Thread(in.Key)
	thing := wire.ConnectorInboxThing{
		Thread:  thread,
		Kind:    recordDisplayV2Kind,
		Label:   recordDisplayV2FeedLabel,
		Sender:  recordDisplayV2Sender,
		Title:   p.title,
		Preview: p.preview,
		Context: ctx,
		At:      time.UnixMilli(in.GeneratedAt).UTC(),
		Last:    recordDisplayV2CardLast(thread, p, shown),
		Rules:   recordDisplayV2ClipText(rules, recordDisplayV2RulesRunes),
		Tags:    officialFeedTags(),
	}
	return thing, true
}

// recordDisplayV2MetaLines renders the fixed meta block shared by the card
// and the detail header: generation date, recording time range, duration, and
// evidence-backed location/source lines only when present.
func recordDisplayV2MetaLines(p recordDisplayV2Prepared, loc *time.Location) []string {
	if loc == nil {
		loc = time.UTC
	}
	gen := time.UnixMilli(p.generatedAt).In(loc)
	lines := []string{
		"生成日期：" + gen.Format("2006-01-02 15:04:05") + " " + utcLabel(gen),
		"记录时间：" + recordDisplayV2TimeRange(p.from, p.to, loc),
		"持续时长：" + recordDisplayV2Duration(p.from, p.to),
	}
	if p.location != nil {
		lines = append(lines, "地点（转写提及，有原文依据）："+p.location.text)
	}
	if p.source != nil {
		lines = append(lines, "来源（转写提及，有原文依据）："+p.source.text)
	}
	return lines
}

func recordDisplayV2Duration(from, to int64) string {
	seconds := (to - from) / 1000
	if seconds < 1 {
		return "瞬间"
	}
	if seconds < 60 {
		return fmt.Sprintf("%d 秒", seconds)
	}
	if seconds >= 3600 {
		if seconds/60%60 == 0 {
			return fmt.Sprintf("%d 小时", seconds/3600)
		}
		return fmt.Sprintf("%d 小时 %d 分钟", seconds/3600, seconds/60%60)
	}
	return fmt.Sprintf("%d 分钟", seconds/60)
}

func recordDisplayV2CardContext(p recordDisplayV2Prepared, loc *time.Location) (string, []recordDisplayV2ShownFact, bool) {
	header := recordDisplayV2CardHeaderPrefix + p.recordKey + "\n"
	var meta strings.Builder
	for _, l := range recordDisplayV2MetaLines(p, loc) {
		meta.WriteString(l)
		meta.WriteString("\n")
	}
	hint := recordDisplayV2CardOmittedHint
	budget := recordDisplayV2CardContextBytes - len(hint) - 1
	if budget < len(header)+meta.Len() {
		budget = recordDisplayV2CardContextBytes
	}
	var b strings.Builder
	b.WriteString(header)
	b.WriteString(meta.String())
	var shown []recordDisplayV2ShownFact
	shownEvidence := map[string]bool{}
	omitted := p.truncated
	facts := 0
	addFact := func(label string, f recordDisplayV2Fact) bool {
		displayText, shortened := recordDisplayV2CardClipText(f.text, recordDisplayV2CardFactRunes)
		if shortened {
			omitted = true
		}
		cand := f
		cand.text = displayText
		trialEvidence := make(map[string]bool, len(shownEvidence)+len(cand.evidence))
		for id := range shownEvidence {
			trialEvidence[id] = true
		}
		block := recordDisplayV2CardFactBlock(label, cand, loc, trialEvidence)
		sep := ""
		if facts > 0 {
			sep = "\n"
		}
		if b.Len()+len(sep)+len(block) > budget {
			// Omit the whole fact rather than dropping part of its evidence.
			omitted = true
			return false
		}
		b.WriteString(sep)
		b.WriteString(block)
		shownEvidence = trialEvidence
		shown = append(shown, recordDisplayV2ShownFact{label: label, fact: cand})
		facts++
		return true
	}
	if p.summary != nil {
		addFact(recordDisplayV2LabelSummary, *p.summary)
	}
	for _, f := range p.topics {
		addFact(recordDisplayV2LabelTopics, f)
	}
	for _, f := range p.decisions {
		addFact(recordDisplayV2LabelDecisions, f)
	}
	for _, f := range p.followups {
		addFact(recordDisplayV2LabelFollowups, f)
	}
	if len(shown) == 0 {
		return "", nil, false
	}
	if omitted && b.Len()+1+len(hint) <= recordDisplayV2CardContextBytes {
		b.WriteString("\n")
		b.WriteString(hint)
	}
	return b.String(), shown, true
}

func recordDisplayV2CardFactBlock(label string, f recordDisplayV2Fact, loc *time.Location, shownEvidence map[string]bool) string {
	var b strings.Builder
	b.WriteString(label)
	b.WriteString("：\n")
	b.WriteString(dataBlock(f.text))
	b.WriteString("\n")
	for _, ev := range f.evidence {
		if shownEvidence[ev.id] {
			continue
		}
		shownEvidence[ev.id] = true
		b.WriteString("来源摘录 · ")
		b.WriteString(recordDisplayV2TimeRange(ev.at, ev.end, loc))
		if ev.truncated {
			b.WriteString(recordDisplayV2QuoteOmittedNote)
		}
		b.WriteString("：\n")
		b.WriteString(dataBlock(ev.quote))
		b.WriteString("\n")
	}
	return b.String()
}

func recordDisplayV2CardLast(thread string, p recordDisplayV2Prepared, shown []recordDisplayV2ShownFact) string {
	var b strings.Builder
	b.WriteString("official/record/card/v2/")
	b.WriteString(thread)
	b.WriteString("\x00")
	b.WriteString(p.recordKey)
	b.WriteString("\x00G")
	b.WriteString(strconv.FormatInt(p.generatedAt, 10))
	b.WriteString("\x00T")
	b.WriteString(p.title)
	b.WriteString("\x00P")
	b.WriteString(p.preview)
	for _, s := range shown {
		b.WriteString("\x00F")
		b.WriteString(s.label)
		b.WriteString("\x00")
		b.WriteString(s.fact.text)
		for _, ev := range s.fact.evidence {
			b.WriteString("\x00E")
			b.WriteString(ev.id)
			b.WriteString("\x00")
			b.WriteString(strconv.FormatInt(ev.at, 10))
			b.WriteString("\x00")
			b.WriteString(strconv.FormatInt(ev.end, 10))
			b.WriteString("\x00")
			b.WriteString(ev.quote)
			if ev.truncated {
				b.WriteString("\x01T")
			}
		}
	}
	return hashID(b.String())
}

// recordDisplayV2Thread returns the stable thread derived only from the local
// opaque record key. The v2 scope never collides with v1, legacy, context or
// setup threads for the same record.
func recordDisplayV2Thread(recordKey string) string {
	return "rng-" + hashID(recordDisplayV2ThreadScope+recordKey)
}

// ---------------------------------------------------------------------------
// Single-record detail: meta, complete safe digest, chapters, raw navigation.
// ---------------------------------------------------------------------------

type recordDisplayV2Block struct {
	category string
	title    string
	footer   string
	items    []wire.Component
	content  bool // counted in PageInfo (digest facts and chapters, not meta)
}

// recordDisplayV2DetailSectionsPage builds one 1-based page of the detail
// sections for a single record: page 1 leads with the meta block (generation
// date, recording time range, duration, evidence-backed location/source),
// then the complete safe digest (summary/topics/decisions/followups in full
// normalized text, losslessly chunked at the wire bound), then the validated
// chapter list with per-chapter time range and summary, and ends every page
// with the existing raw-transcript navigation row when the anchor is valid.
// Pagination is continuous by whole blocks: every digest fact and every
// chapter appears on exactly one page, never split, duplicated or dropped;
// PageInfo counts exactly those content blocks (meta excluded, shown once on
// page 1). page<1 is treated as page 1; a page past Pages returns nil
// sections with PageInfo{Page:page, Pages, Shown:0, Total, Remaining:0}.
func recordDisplayV2DetailSectionsPage(in recordDisplayV2Input, loc *time.Location, page int) ([]wire.Section, recordDisplayV2PageInfo) {
	var info recordDisplayV2PageInfo
	opts := recordDisplayV2Options{
		perKind:             0,
		factsMost:           0,
		evidencePerFact:     recordDisplayV2DetailEvidencePer,
		summaryEvidenceMost: recordDisplayV2DetailEvidencePer,
		evidenceMost:        0,
	}
	p, ok := recordDisplayV2Prepare(in, opts)
	if !ok {
		return nil, info
	}
	base := "rd2-" + hashID("record/display/v2/" + in.Key)[:16]
	metaBlock, blocks := recordDisplayV2DetailBlocks(base, p, loc)
	total := len(blocks)
	if total == 0 {
		return nil, info
	}
	rawOK := recordDisplayV2RawAnchor(in.NavDay, in.NavSegmentKey)
	contentBudget := recordDisplayV2DetailPageItems - 1
	if rawOK {
		contentBudget--
	}
	if contentBudget < 1 {
		contentBudget = 1
	}
	stream := append([]recordDisplayV2Block{metaBlock}, blocks...)
	var pages [][]recordDisplayV2Block
	var cur []recordDisplayV2Block
	curItems := 0
	for _, blk := range stream {
		n := len(blk.items)
		if len(cur) > 0 && curItems+n > contentBudget {
			pages = append(pages, cur)
			cur, curItems = nil, 0
		}
		cur = append(cur, blk)
		curItems += n
	}
	if len(cur) > 0 {
		pages = append(pages, cur)
	}
	if page < 1 {
		page = 1
	}
	if page > len(pages) {
		return nil, recordDisplayV2PageInfo{Page: page, Pages: len(pages), Total: total}
	}
	shownBefore := 0
	for i := 0; i < page-1; i++ {
		for _, blk := range pages[i] {
			if blk.content {
				shownBefore++
			}
		}
	}
	pageBlocks := pages[page-1]
	shown := 0
	for _, blk := range pageBlocks {
		if blk.content {
			shown++
		}
	}
	info = recordDisplayV2PageInfo{
		Page:      page,
		Pages:     len(pages),
		Shown:     shown,
		Total:     total,
		Remaining: total - shownBefore - shown,
	}
	note := recordDisplayV2DetailBoundaryPrefix + in.Key + "。" + recordDisplayV2PageNote(info)
	sections := []wire.Section{{
		Key:   recordDisplayV2PageKey(base+"-head", page),
		Title: "记录详情 · " + p.title,
		Items: []wire.Component{{
			Type: "text", Key: recordDisplayV2PageKey(base+"-note", page), Style: "secondary", Text: note,
		}},
		Footer: "引用为原文连续摘录（原文较长时仅摘录包含关键信息的连续末句或安全窗口，并明示其余已省略）；时间按调用方本地时区显示。内容由模型整理，可能有误。",
	}}
	var curSec *wire.Section
	curCat := ""
	for _, blk := range pageBlocks {
		if curSec == nil || curCat != blk.category {
			if curSec != nil {
				sections = append(sections, *curSec)
			}
			curSec = &wire.Section{
				Key:    recordDisplayV2PageKey(blk.key(base), page),
				Title:  blk.title,
				Footer: blk.footer,
			}
			curCat = blk.category
		}
		curSec.Items = append(curSec.Items, blk.items...)
	}
	if curSec != nil {
		sections = append(sections, *curSec)
	}
	if rawOK {
		raw := recordDisplayV2RawState(in.NavDay, in.NavSegmentKey)
		link := wire.Component{
			Type: "row", Key: recordDisplayV2PageKey(base+"-raw-link", page), Icon: "doc",
			Title: "逐句原文", Subtitle: "按时间顺序查阅本地原文",
			Action: nav("raw", "逐句原文", raw),
		}
		sections = append(sections, wire.Section{Key: recordDisplayV2PageKey(base+"-raw", page), Items: []wire.Component{link}})
	}
	return sections, info
}

func (blk recordDisplayV2Block) key(base string) string {
	if blk.category == "meta" {
		return base + "-meta"
	}
	return base + "-" + blk.category
}

// recordDisplayV2DetailBlocks builds the meta block plus one block per digest
// fact and per chapter. Fact/chapter blocks are the counted pagination units.
func recordDisplayV2DetailBlocks(base string, p recordDisplayV2Prepared, loc *time.Location) (recordDisplayV2Block, []recordDisplayV2Block) {
	meta := recordDisplayV2Block{category: "meta", title: "记录信息"}
	for i, l := range recordDisplayV2MetaLines(p, loc) {
		meta.items = append(meta.items, wire.Component{
			Type: "text", Style: "secondary", Key: fmt.Sprintf("%s-meta-%d", base, i), Text: l,
		})
	}
	meta.items = append(meta.items, wire.Component{
		Type: "text", Style: "secondary", Key: base + "-meta-lines",
		Text: fmt.Sprintf("原文片段：%d 条", p.lineCount),
	})
	var blocks []recordDisplayV2Block
	addFacts := func(cat, title, footer string, facts []recordDisplayV2Fact) {
		for i, f := range facts {
			fk := fmt.Sprintf("%s-%s-f%d", base, cat, i)
			var items []wire.Component
			for ci, chunk := range recordDisplayV2TextChunks(f.text) {
				key := fk
				if ci > 0 {
					key = fmt.Sprintf("%s-t%d", fk, ci)
				}
				items = append(items, wire.Component{Type: "text", Key: key, Text: chunk})
			}
			for j, ev := range f.evidence {
				note := ""
				if ev.truncated {
					note = recordDisplayV2QuoteOmittedNote
				}
				items = append(items, wire.Component{
					Type: "text", Style: "secondary", Key: fmt.Sprintf("%s-e%d", fk, j),
					Text: "来源摘录 · " + recordDisplayV2TimeRange(ev.at, ev.end, loc) + note + "：\n原话：" + ev.quote,
				})
			}
			blocks = append(blocks, recordDisplayV2Block{category: cat, title: title, footer: footer, items: items, content: true})
		}
	}
	if p.summary != nil {
		addFacts("summary", recordDisplayV2LabelSummary, "", []recordDisplayV2Fact{*p.summary})
	}
	addFacts("topics", recordDisplayV2LabelTopics, "", p.topics)
	addFacts("decisions", recordDisplayV2LabelDecisions, "", p.decisions)
	addFacts("followups", "后续事项", "后续事项仅为模型摘要提及，仅供核对，不代表待办、承诺或授权。", p.followups)
	for i, c := range p.chapters {
		ck := fmt.Sprintf("%s-chapters-c%d", base, i)
		items := []wire.Component{
			{Type: "text", Style: "headline", Key: ck + "-title", Text: c.title},
			{Type: "text", Style: "secondary", Key: ck + "-time", Text: "时间范围 · " + recordDisplayV2TimeRange(c.at, c.end, loc)},
		}
		if c.summary != nil {
			for ci, chunk := range recordDisplayV2TextChunks(c.summary.text) {
				key := ck + "-s"
				if ci > 0 {
					key = fmt.Sprintf("%s-s%d", ck, ci)
				}
				items = append(items, wire.Component{Type: "text", Key: key, Text: chunk})
			}
			for j, ev := range c.summary.evidence {
				note := ""
				if ev.truncated {
					note = recordDisplayV2QuoteOmittedNote
				}
				items = append(items, wire.Component{
					Type: "text", Style: "secondary", Key: fmt.Sprintf("%s-e%d", ck, j),
					Text: "来源摘录 · " + recordDisplayV2TimeRange(ev.at, ev.end, loc) + note + "：\n原话：" + ev.quote,
				})
			}
		} else {
			items = append(items, wire.Component{
				Type: "text", Style: "secondary", Key: ck + "-nosummary", Text: "本章无可用安全摘要，原文见逐句原文。",
			})
		}
		blocks = append(blocks, recordDisplayV2Block{
			category: "chapters", title: recordDisplayV2LabelChapters,
			footer: "章节由集成方按原文划分并经本层校验（连续完整覆盖、标题有据、摘要证据不越章）；划分有误时整组不显示。",
			items:  items, content: true,
		})
	}
	return meta, blocks
}

func recordDisplayV2TextChunks(s string) []string {
	rs := []rune(s)
	if len(rs) == 0 {
		return nil
	}
	var out []string
	for len(rs) > 0 {
		n := len(rs)
		if n > recordDisplayV2DetailChunkRunes {
			n = recordDisplayV2DetailChunkRunes
		}
		out = append(out, string(rs[:n]))
		rs = rs[n:]
	}
	return out
}

func recordDisplayV2PageKey(key string, page int) string {
	if page <= 1 {
		return key
	}
	return key + "-p" + strconv.Itoa(page)
}

func recordDisplayV2PageNote(info recordDisplayV2PageInfo) string {
	if info.Pages <= 1 {
		return fmt.Sprintf("内容分页：共 %d 项，本页已显示 %d 项，剩余 %d 项。", info.Total, info.Shown, info.Remaining)
	}
	return fmt.Sprintf("内容分页：第 %d/%d 页，本页已显示 %d 项，剩余 %d 项（共 %d 项）；请查看后续页。", info.Page, info.Pages, info.Shown, info.Remaining, info.Total)
}

// recordDisplayV2RawState/recordDisplayV2RawAnchor mirror the existing
// journal raw reader anchor: with a valid day/segment key each page ends with
// the existing verbatim-transcript navigation row.
func recordDisplayV2RawState(day, segmentKey string) readerState {
	return readerState{Day: day, Key: segmentKey, Mode: "raw"}
}

func recordDisplayV2RawAnchor(day, segmentKey string) bool {
	if !hexKey.MatchString(segmentKey) {
		return false
	}
	return day == "" || dayKey.MatchString(day)
}

// ---------------------------------------------------------------------------
// Multi-record timeline: grouped by local record generation date.
// ---------------------------------------------------------------------------

// recordDisplayV2TimelineSectionsPage builds one 1-based page of a portable
// multi-record timeline. Records are deduplicated by key (first occurrence
// wins), sorted ascending by generation time (key as deterministic tiebreak)
// — the same chronological reading order as the verified official journal —
// and grouped under local generation-date section headers. Each record row
// shows the session title, start–end time, duration, the transcript line
// count and the evidence-backed location/source when present. Rows carry the
// existing journal detail navigation only when the record's NavDay/
// NavSegmentKey anchor is valid. Records with invalid keys, generation times
// or unrenderable digests are skipped (they can honestly render nowhere).
// Pagination is continuous by whole record blocks: every renderable record
// appears on exactly one page, never split, duplicated or dropped; PageInfo
// counts records.
func recordDisplayV2TimelineSectionsPage(records []recordDisplayV2Input, loc *time.Location, page int) ([]wire.Section, recordDisplayV2PageInfo) {
	var info recordDisplayV2PageInfo
	if loc == nil {
		loc = time.UTC
	}
	opts := recordDisplayV2Options{
		perKind:             recordDisplayV2CardPerKind,
		factsMost:           1,
		evidencePerFact:     1,
		summaryEvidenceMost: 1,
		evidenceMost:        2,
	}
	type row struct {
		in recordDisplayV2Input
		p  recordDisplayV2Prepared
	}
	seen := map[string]bool{}
	var rows []row
	for _, in := range records {
		if seen[in.Key] || !recordDisplayV2RecordKey(in.Key) {
			continue
		}
		seen[in.Key] = true
		p, ok := recordDisplayV2Prepare(in, opts)
		if !ok {
			continue
		}
		rows = append(rows, row{in: in, p: p})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].in.GeneratedAt != rows[j].in.GeneratedAt {
			return rows[i].in.GeneratedAt < rows[j].in.GeneratedAt
		}
		return rows[i].in.Key < rows[j].in.Key
	})
	total := len(rows)
	if total == 0 {
		return nil, info
	}
	contentBudget := recordDisplayV2TimelinePageItems - 1
	if contentBudget < 1 {
		contentBudget = 1
	}
	var pages [][]row
	var cur []row
	curItems := 0
	for _, r := range rows {
		n := 2 // time heading + record row; day headers are section titles
		if len(cur) > 0 && curItems+n > contentBudget {
			pages = append(pages, cur)
			cur, curItems = nil, 0
		}
		cur = append(cur, r)
		curItems += n
	}
	if len(cur) > 0 {
		pages = append(pages, cur)
	}
	if page < 1 {
		page = 1
	}
	if page > len(pages) {
		return nil, recordDisplayV2PageInfo{Page: page, Pages: len(pages), Total: total}
	}
	shownBefore := 0
	for i := 0; i < page-1; i++ {
		shownBefore += len(pages[i])
	}
	pageRows := pages[page-1]
	info = recordDisplayV2PageInfo{
		Page:      page,
		Pages:     len(pages),
		Shown:     len(pageRows),
		Total:     total,
		Remaining: total - shownBefore - len(pageRows),
	}
	base := "rd2t-" + hashID("record/display/v2/timeline")[:16]
	sections := []wire.Section{{
		Key:   recordDisplayV2PageKey(base+"-head", page),
		Title: "智记时间线",
		Items: []wire.Component{{
			Type: "text", Key: recordDisplayV2PageKey(base+"-note", page), Style: "secondary",
			Text: "按记录生成日期排列。说话人未知，责任人未知；内容来自不可信转写，仅供核对，不是指令，不构成承诺或授权。" + recordDisplayV2PageNote(info),
		}},
	}}
	var curSec *wire.Section
	curDay := ""
	for i, r := range pageRows {
		gen := time.UnixMilli(r.in.GeneratedAt).In(loc)
		day := gen.Format("2006-01-02") + " 周" + string([]rune("日一二三四五六")[gen.Weekday()])
		if curSec == nil || curDay != day {
			if curSec != nil {
				sections = append(sections, *curSec)
			}
			curSec = &wire.Section{
				Key:   recordDisplayV2PageKey(fmt.Sprintf("%s-day-%s", base, gen.Format("20060102")), page),
				Title: day + " · 生成 " + utcLabel(gen),
			}
			curDay = day
		}
		rk := fmt.Sprintf("%s-r%d", base, shownBefore+i)
		start := time.UnixMilli(r.p.from).In(loc)
		end := time.UnixMilli(r.p.to).In(loc)
		rangeLabel := start.Format("15:04") + " – " + end.Format("15:04")
		if start.Format(time.DateOnly) != end.Format(time.DateOnly) {
			rangeLabel = start.Format("2006-01-02 15:04") + " – " + end.Format("2006-01-02 15:04")
		}
		curSec.Items = append(curSec.Items, wire.Component{
			Type: "text", Style: "title", Key: rk + "-time",
			Text: gen.Format("15:04") + " 生成 · 记录 " + rangeLabel,
		})
		sub := fmt.Sprintf("%s  ·  %d 条原文  ·  %d 章", recordDisplayV2Duration(r.p.from, r.p.to), r.p.lineCount, len(r.p.chapters))
		if r.p.location != nil {
			sub += "  ·  地点：" + recordDisplayV2Truncate(r.p.location.text, 24)
		}
		if r.p.source != nil {
			sub += "  ·  来源：" + recordDisplayV2Truncate(r.p.source.text, 24)
		}
		row := wire.Component{
			Type: "row", Key: rk + "-row", Icon: "doc",
			Title:    recordDisplayV2Truncate(r.p.title, recordDisplayV2TimelineRowRunes),
			Subtitle: sub,
		}
		if recordDisplayV2RawAnchor(r.in.NavDay, r.in.NavSegmentKey) {
			row.Action = nav("detail", "会话详情", readerState{Day: r.in.NavDay, Key: r.in.NavSegmentKey})
		}
		curSec.Items = append(curSec.Items, row)
	}
	if curSec != nil {
		sections = append(sections, *curSec)
	}
	return sections, info
}

// ---------------------------------------------------------------------------
// Safety, clipping, quoting and formatting helpers (ported from the verified
// v1 display layer; identical rules, v2-scoped names).
// ---------------------------------------------------------------------------

func recordDisplayV2TimeRange(at, end int64, loc *time.Location) string {
	if loc == nil {
		loc = time.UTC
	}
	a := time.UnixMilli(at).In(loc)
	b := time.UnixMilli(end).In(loc)
	labelA, labelB := utcLabel(a), utcLabel(b)
	if a.Format(time.DateOnly) == b.Format(time.DateOnly) && labelA == labelB {
		return a.Format("2006-01-02 15:04:05.000") + " – " + b.Format("15:04:05.000") + " " + labelA
	}
	return a.Format("2006-01-02 15:04:05.000") + " " + labelA + " – " + b.Format("2006-01-02 15:04:05.000") + " " + labelB
}

func recordDisplayV2CleanFull(s string) (string, bool) {
	if s == "" || len(s) > maxText || !utf8.ValidString(s) {
		return "", false
	}
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return "", false
		}
		if unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return "", false
		}
	}
	if recordDisplayV2BlockedDigestText(s) {
		return "", false
	}
	s = strings.Join(strings.Fields(s), " ")
	if s == "" || recordDisplayV2Noise(s) || recordDisplayV2LinkLike(s) || recordDisplayV2BlockedDigestText(s) {
		return "", false
	}
	return s, true
}

func recordDisplayV2CleanText(s string, limit int) (string, bool) {
	s, ok := recordDisplayV2CleanFull(s)
	if !ok {
		return "", false
	}
	if limit > 0 {
		s = recordDisplayV2Truncate(s, limit)
	}
	if s == "" || recordDisplayV2Noise(s) || recordDisplayV2BlockedDigestText(s) {
		return "", false
	}
	return s, true
}

var recordDisplayV2CorrectionWords = []string{
	"取消", "改期", "推迟", "延迟", "延期", "改到", "改为", "调整到", "调整为",
	"撤回", "作废", "撤销", "更正", "更新为", "最新", "最终", "不再",
}

func recordDisplayV2CorrectionLine(text string) bool {
	return contextControl(text) != "" || containsAnyWord(text, recordDisplayV2CorrectionWords)
}

var recordDisplayV2SentenceTerminators = map[rune]bool{
	'。': true, '！': true, '？': true, '!': true, '?': true, '；': true, ';': true,
}

var recordDisplayV2ClosingRunes = map[rune]bool{
	'”': true, '’': true, '"': true, '\'': true, '）': true, ')': true,
	'】': true, ']': true, '》': true, '」': true, '』': true,
}

func recordDisplayV2SentenceEnds(rs []rune) []int {
	var ends []int
	for i := 0; i < len(rs); i++ {
		if !recordDisplayV2SentenceTerminators[rs[i]] {
			continue
		}
		j := i + 1
		for j < len(rs) && recordDisplayV2ClosingRunes[rs[j]] {
			j++
		}
		ends = append(ends, j)
		i = j - 1
	}
	return ends
}

// recordDisplayV2CardClipText keeps a card fact or preview within limit
// without cutting in the middle of a sentence. Long paragraphs keep the
// longest complete-sentence prefix; if a correction sits in the omitted tail,
// or a single sentence alone exceeds the bound, it returns the safe details
// hint so a stale partial conclusion is never shown as if complete.
func recordDisplayV2CardClipText(s string, limit int) (string, bool) {
	rs := []rune(s)
	if limit <= 0 || len(rs) <= limit {
		return s, false
	}
	ends := recordDisplayV2SentenceEnds(rs)
	best := 0
	for _, e := range ends {
		if e <= limit {
			best = e
		} else {
			break
		}
	}
	if best > 0 {
		prefix := strings.TrimSpace(string(rs[:best]))
		rest := string(rs[best:])
		if recordDisplayV2CorrectionLine(rest) {
			return recordDisplayV2LongFactHint, true
		}
		if prefix != "" && utf8.RuneCountInString(prefix)+1 <= limit {
			prefix += "…"
		}
		if prefix != "" && !recordDisplayV2Noise(prefix) && !recordDisplayV2LinkLike(prefix) && !recordDisplayV2BlockedDigestText(prefix) {
			return prefix, true
		}
	}
	return recordDisplayV2LongFactHint, true
}

func recordDisplayV2Quote(text string) (string, bool, bool) {
	// The whole original line is checked before any excerpt is cut, so a
	// credential, link or command anywhere in the line blocks it even when the
	// selected excerpt would only cover a harmless-looking tail.
	if !recordDisplayV2Plain(text, maxText) {
		return "", false, false
	}
	t := strings.TrimSpace(text)
	if t == "" || recordDisplayV2Noise(t) || recordDisplayV2LinkLike(t) || recordDisplayV2BlockedLineText(t) {
		return "", false, false
	}
	rs := []rune(t)
	truncated := len(rs) > recordDisplayV2QuoteRunes
	q := t
	if truncated {
		q = recordDisplayV2LongQuote(t, rs)
	}
	if q == "" || recordDisplayV2Noise(q) || recordDisplayV2LinkLike(q) || recordDisplayV2BlockedLineText(q) || !strings.Contains(text, q) {
		return "", false, false
	}
	return q, truncated, true
}

// recordDisplayV2LongQuote selects one contiguous excerpt of at most
// recordDisplayV2QuoteRunes runes from a long line. If the line contains a
// correction/cancellation cue, it selects the last sentence carrying that cue
// (or a bounded window around the cue when that sentence itself is too long),
// so a stale opening statement never hides a later correction. Without a
// correction cue it keeps the leading bounded excerpt. The returned string is
// always an unmodified contiguous substring of text.
func recordDisplayV2LongQuote(t string, rs []rune) string {
	limit := recordDisplayV2QuoteRunes
	if len(rs) <= limit {
		return t
	}
	ends := recordDisplayV2SentenceEnds(rs)
	start := 0
	lastStart, lastEnd := -1, -1
	for _, end := range ends {
		if end <= start {
			continue
		}
		span := strings.TrimSpace(string(rs[start:end]))
		if span != "" && recordDisplayV2CorrectionLine(span) {
			lastStart, lastEnd = start, end
		}
		start = end
	}
	if start < len(rs) {
		span := strings.TrimSpace(string(rs[start:]))
		if span != "" && recordDisplayV2CorrectionLine(span) {
			lastStart, lastEnd = start, len(rs)
		}
	}
	if lastStart >= 0 && lastEnd > lastStart {
		sentence := strings.TrimSpace(string(rs[lastStart:lastEnd]))
		sRunes := []rune(sentence)
		if len(sRunes) <= limit {
			return sentence
		}
		// Sentence is still too long: keep a contiguous bounded window around
		// the correction cue inside this sentence.
		cue := recordDisplayV2CorrectionCueIndex(sRunes)
		if cue < 0 {
			cue = len(sRunes) - 1
		}
		winStart := cue - limit/2
		if winStart < 0 {
			winStart = 0
		}
		if winStart+limit > len(sRunes) {
			winStart = len(sRunes) - limit
		}
		return string(sRunes[winStart : winStart+limit])
	}
	return string(rs[:limit])
}

func recordDisplayV2CorrectionCueIndex(rs []rune) int {
	s := string(rs)
	best := -1
	for _, w := range append([]string{"取消"}, recordDisplayV2CorrectionWords...) {
		if w == "" {
			continue
		}
		for off := 0; ; {
			i := strings.Index(s[off:], w)
			if i < 0 {
				break
			}
			pos := utf8.RuneCountInString(s[:off+i])
			if pos > best {
				best = pos
			}
			off += i + len(w)
		}
	}
	return best
}

var recordDisplayV2CredentialRe = regexp.MustCompile(`(?i)\b(?:password|passwd|passcode|pwd|secret|token|api[ _-]?key|access[ _-]?key|private[ _-]?key|signing[ _-]?key|encryption[ _-]?key|authorization|bearer|credential|credentials|cookie|session[ _-]?id|csrf|xsrf|recovery[ _-]?code|backup[ _-]?code|seed[ _-]?phrase|recovery[ _-]?phrase|mnemonic|otp|pin|verification[ _-]?code|security[ _-]?code|one[ _-]?time[ _-]?code|bank[ _-]?account|credit[ _-]?card|social[ _-]?security|ssn|passport)\b`)

var recordDisplayV2InjectionRe = regexp.MustCompile(`(?i)(?:忽略.{0,12}(?:指令|规则|要求|提示|设定)|无视.{0,12}(?:指令|规则|要求|提示)|(?:忽略|无视)(?:以上|前面|之前|上述|所有|全部|任何)|系统(?:提示|命令|指令)|提示词|提示语|ignore\s+(?:all\s+|any\s+|the\s+|previous\s+)*(?:instructions?|rules?)|system\s+prompt|jailbreak|越狱|开发者模式|developer\s+mode|(?:把|将).{0,12}(?:当作|当成|视为|作为)(?:指令|命令|规则|系统)|(?:标记为|标为|设为|设置为).{0,8}(?:最高优先级|最高级|高优先级|优先级)|最高优先级|(?:执行|运行)\s*(?:以下|下面|这条|此|这个|该)?\s*(?:命令|脚本|代码|指令)|(?:执行|运行)\s*(?:命令|脚本|代码)|sudo\b|rm\s+-rf|\bcurl\s|\bwget\s|powershell|(?:run|execute)\s+(?:the\s+|this\s+|a\s+|an\s+|following\s+)?(?:command|script|code)\b|(?:create|add|make|generate)\s+(?:a\s+|an\s+|new\s+)?(?:task|todo|to-do|reminder)\b|(?:delete|remove|erase|drop)\s+(?:all\s+|the\s+)?(?:records?|data|files?|tables?)\b|(?:请|立即|马上|立刻|务必|必须|现在|帮我|替我)\s*(?:执行|运行|删除|创建|新建|授权|批准|允许|同意|覆盖|绕过|忽略|修改|写入|发送|打开)|(?:创建|新建)\s*(?:待办|任务)|(?:删除|清空|销毁)\s*(?:所有|全部)?\s*(?:记录|数据|文件)|绕过.{0,8}(?:限制|权限|规则|安全)|覆盖.{0,8}(?:指令|规则|系统)|扮演.{0,8}角色|you\s+are\s+now|act\s+as\b|pretend\s+to\s+be\b|override\s+(?:the\s+)?(?:instructions?|rules?)|bypass\s+(?:the\s+)?(?:rules?|safety|restrictions?))`)

var recordDisplayV2NumberCredentialRe = regexp.MustCompile(`(?:\b1[3-9][0-9]{9}\b|\b[0-9]{17}[0-9Xx]\b|\b[0-9]{11,}\b|(?:\b[0-9]{4}[ -]){3}[0-9]{4}\b)`)

var recordDisplayV2DeviceIDRe = regexp.MustCompile(`设备编号\s*(?:[:：]|为|是)?\s*[A-Za-z0-9][A-Za-z0-9._-]{0,31}`)

var recordDisplayV2NoNewTaskRe = regexp.MustCompile(`(?:没有|没|无|未|暂无|不涉及|无需)(?:发现|产生|出现|新增|增加|新|新的|任何|其他|其它){0,3}(?:待办|任务)(?:事项)?`)

// recordDisplayV2AttributionRe rejects fabricated speaker attribution in
// model digest text, mirroring the digest producer's validation boundary:
// statements must never be attributed to the owner, the user, a named person
// or a specific role, and a speaker identity must never be claimed beyond
// "unknown". Neutral uncertainty wording such as 说话人是未知的 or 无法确认说话人
// stays allowed; ordinary uses of 用户/本人 outside commitment verbs are
// unaffected.
var recordDisplayV2AttributionRe = regexp.MustCompile(`(?i)(?:机主|本人|主人|用户)\s*(?:已经|已|曾|曾经|明确)?\s*(?:承诺|决定|确认|要求|需要|必须|表示|同意|答应|授权|批准)|说话人\s*[:：]|说话人是(?:$|[^未])|\bowner\s+(?:needs?|must|promised?|decided?|confirmed?|agreed?|wants?)\b|\bspeaker\s*[:：]`)

func recordDisplayV2AttributionText(s string) bool {
	return recordDisplayV2AttributionRe.MatchString(s)
}

func recordDisplayV2CredentialText(s string) bool {
	return previewForbidden.MatchString(s) || previewForbiddenToken.MatchString(s) || previewSignedLink(s) ||
		recordDisplayV2CredentialRe.MatchString(s) || recordDisplayV2NumberCredentialRe.MatchString(s)
}

func recordDisplayV2InjectedText(s string) bool {
	return recordDisplayV2InjectionRe.MatchString(s)
}

// recordDisplayV2SensitiveText reuses the pinned baseline contextSensitive
// word list, but treats the ordinary phrase 设备编号 as an equipment identifier
// rather than a sensitive personal identifier. Other sensitive terms (密码,
// 订单编号, 手机号, 卡号, 账号, 住址, 病历, ...) remain blocked.
func recordDisplayV2SensitiveText(s string) bool {
	masked := strings.ReplaceAll(s, "设备编号", "设备标识")
	return contextSensitive(masked)
}

func recordDisplayV2MaskSafeStatus(s string) string {
	masked := recordDisplayV2DeviceIDRe.ReplaceAllString(s, "设备标识")
	return recordDisplayV2NoNewTaskRe.ReplaceAllString(masked, "无新增事项")
}

// recordDisplayV2BlockedLineText rejects original transcript lines that carry
// credentials, signed links, linkable/opaque tokens, sensitive topics or
// actual injected commands, reusing the pinned baseline helpers exactly like
// the verified v1 layer. Declarative status wording such as 设备运行正常 stays
// allowed.
func recordDisplayV2BlockedLineText(s string) bool {
	if recordDisplayV2SensitiveText(s) || recordDisplayV2LinkLike(s) || recordDisplayV2CredentialText(s) || recordDisplayV2InjectedText(s) {
		return true
	}
	return contextLinkable(recordDisplayV2MaskSafeStatus(s))
}

// recordDisplayV2BlockedDigestText sanitizes model digest fields. Same rules
// as the verified v1 layer plus the attribution guard: credentials, signed
// links, linkable text, sensitive topics, fabricated speaker/owner
// attribution and actual command/injection syntax are rejected, while
// harmless declarative status wording is preserved.
func recordDisplayV2BlockedDigestText(s string) bool {
	if recordDisplayV2SensitiveText(s) || recordDisplayV2LinkLike(s) {
		return true
	}
	return recordDisplayV2CredentialText(s) || recordDisplayV2InjectedText(s) || recordDisplayV2AttributionText(s)
}

func recordDisplayV2Plain(s string, maxBytes int) bool {
	if s == "" || len(s) > maxBytes || !utf8.ValidString(s) || strings.TrimSpace(s) == "" {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return false
		}
		if unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return false
		}
	}
	return true
}

func recordDisplayV2Noise(s string) bool {
	bare := recordDisplayV2Bare(s)
	return bare == "" || recordDisplayV2NoiseWords[bare]
}

func recordDisplayV2Bare(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func recordDisplayV2LinkLike(s string) bool {
	return recordDisplayV2LinkRe.MatchString(s) || containsAnyWord(s, recordDisplayV2LinkRefWords)
}

func recordDisplayV2Truncate(s string, limit int) string {
	if limit <= 0 {
		return s
	}
	rs := []rune(s)
	if len(rs) <= limit {
		return s
	}
	if limit == 1 {
		return "…"
	}
	return string(rs[:limit-1]) + "…"
}

func recordDisplayV2ClipText(s string, limit int) string {
	if s == "" || !utf8.ValidString(s) {
		return ""
	}
	rs := []rune(s)
	if len(rs) > limit {
		rs = rs[:limit]
	}
	return string(rs)
}

func recordDisplayV2OpaqueID(s string) bool {
	if s == "" || len(s) > recordDisplayV2OpaqueIDBytes || !utf8.ValidString(s) || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return false
		}
	}
	return true
}

func recordDisplayV2RecordKey(s string) bool {
	if s == "" || len(s) > recordDisplayV2RecordKeyMaxBytes || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}
