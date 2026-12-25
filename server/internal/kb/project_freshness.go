package kb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	projectLogWindow            = 40
	projectSummaryOutcomesMost  = 5
	projectSummaryDecisionsMost = 5
	projectSummaryPitfallsMost  = 3
	// projectPromptChatsMost is how many of a project's linked chats its rewrite reads (projectPromptChats).
	projectPromptChatsMost = 8
)

// promptChat is a linked chat a rewrite reads, with its scalar archive facts when the store has one.
type promptChat struct {
	id    string
	has   bool
	facts chatFacts
}

// projectPromptChats is the linked chats a rewrite reads: the projectPromptChatsMost summarized most recently
// (Chat.CompressedAt), newest first, the link order breaking ties and chats never summarized going last. A
// long-running project links dozens of chats over months in the order they were linked; the first eight were where it
// started, not where it stands (#15308). CompressedAt is written only when a compression succeeds (compress.go), not
// when messages arrive, so a message coming in while the model works does not reorder the input and void the
// rewrite (commitProject compares the inputs); a chat summarized meanwhile does, as its new summary would anyway.
func (e *Engine) projectPromptChats(p *Project) []promptChat {
	return e.projectPromptChatsContext(context.Background(), p)
}

func (e *Engine) projectPromptChatsContext(ctx context.Context, p *Project) []promptChat {
	chats := make([]promptChat, 0, len(p.Chats))
	for _, id := range p.Chats {
		if ctx.Err() != nil {
			return nil
		}
		pc := promptChat{id: id}
		if facts, ok := e.Store.chatFacts(id); ok {
			pc.has, pc.facts = true, facts
		}
		chats = append(chats, pc)
	}
	at := func(pc promptChat) time.Time {
		if !pc.has {
			return time.Time{}
		}
		return pc.facts.compressedAt
	}
	slices.SortStableFunc(chats, func(a, b promptChat) int { return at(b).Compare(at(a)) })
	return chats[:min(len(chats), projectPromptChatsMost)]
}

type projectFieldRecord struct {
	EffectiveInputHash string                `json:"effective_input_hash,omitempty"`
	Writer             string                `json:"writer"`
	Source             string                `json:"source"`
	ValueHash          string                `json:"value_hash"`
	SummaryHash        string                `json:"summary_hash,omitempty"`
	Cutoff             *kbwire.ProjectCutoff `json:"cutoff,omitempty"`
	TimelineHash       string                `json:"timeline_hash,omitempty"`
	BeforeRezone       *projectTimelineRange `json:"timeline_before_rezone,omitempty"`
}

type projectTimelineRange struct {
	From    int64  `json:"from"`
	Through int64  `json:"through"`
	Hash    string `json:"hash"`
}

func (rec projectFieldRecord) timelineRange() projectTimelineRange {
	return projectTimelineRange{rec.Cutoff.TimelineFrom, rec.Cutoff.TimelineThrough, rec.TimelineHash}
}

func (rec projectFieldRecord) withTimelineRange(span projectTimelineRange) projectFieldRecord {
	cutoff := *rec.Cutoff
	cutoff.TimelineFrom, cutoff.TimelineThrough = span.From, span.Through
	rec.Cutoff, rec.TimelineHash = &cutoff, span.Hash
	return rec
}

func (rec projectFieldRecord) timelineRangeIn(reader io.ReaderAt, size int64) (projectTimelineRange, bool) {
	span := rec.timelineRange()
	if hash, ok := timelineHash(reader, span.From, span.Through, size); ok && hash == span.Hash {
		return span, true
	}
	if previous := rec.BeforeRezone; previous != nil {
		if hash, ok := timelineHash(reader, previous.From, previous.Through, size); ok && hash == previous.Hash {
			return *previous, true
		}
	}
	return span, false
}

func evidenceHash(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func evidencePosition(value any) string {
	raw, _ := json.Marshal(value)
	return evidenceHash(raw)
}

// projectTimeline retains the model's tail and counts newer entries by append position.
// Reading a known cutoff only needs the tail and the bytes of that cutoff's window.
type projectTimeline struct {
	lines      []string
	count      int
	newer      map[string]int
	from       int64
	end        int64
	hash       string
	prefixHash string
	valid      map[string]bool
	ok         bool
}

func (s *Store) projectTimeline(p *Project, inspect bool) projectTimeline {
	out := projectTimeline{ok: true, hash: evidenceHash(nil), valid: map[string]bool{}, newer: map[string]int{}}
	f, err := os.Open(s.path(KindProject, p.Slug, "log.md"))
	if err != nil {
		out.ok = errors.Is(err, os.ErrNotExist)
		return out
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		out.ok = false
		return out
	}
	size := info.Size()
	floor := size
	cutoffs := map[string]int64{}
	if inspect {
		for _, field := range []string{"summary", "one_line"} {
			rec := p.FieldCoverage[field]
			if rec.Cutoff == nil {
				floor = 0
				continue
			}
			if span, ok := rec.timelineRangeIn(f, size); ok {
				out.valid[field] = true
				floor = min(floor, span.Through)
				cutoffs[field] = span.Through
				p.FieldCoverage[field] = rec.withTimelineRange(span)
			}
		}
	}
	// linesBack includes an empty segment after the final newline. end is
	// the exclusive byte position including the line's newline, if present.
	pos, newline := size, int64(0)
	err = linesBack(f, size, logChunk, func(line []byte) bool {
		end := pos + newline
		pos -= int64(len(line))
		if bytes.HasPrefix(line, []byte("- ")) {
			if out.end == 0 {
				out.end = end
			}
			out.count++
			for field, through := range cutoffs {
				if end > through {
					out.newer[field]++
				}
			}
			if len(out.lines) < projectLogWindow {
				out.lines = append(out.lines, withoutReplayLogMarker(string(line)))
				out.from = pos
			}
		}
		pos--
		newline = 1
		return out.count <= projectLogWindow || end > floor
	})
	slices.Reverse(out.lines)
	out.hash, out.ok = timelineHash(f, out.from, out.end, size)
	out.ok = out.ok && err == nil
	if inspect && out.ok && out.end > 0 {
		out.prefixHash, out.ok = timelineHash(f, 0, out.end, size)
	}
	return out
}

func timelineHash(f io.ReaderAt, from, end, size int64) (string, bool) {
	if from < 0 || end < from || end > size {
		return "", false
	}
	digest := sha256.New()
	copied, err := io.Copy(digest, io.NewSectionReader(f, from, end-from))
	return hex.EncodeToString(digest.Sum(nil)), err == nil && copied == end-from
}

// projectInput contains the exact model snapshot alongside the positions it can cover.
type projectInput struct {
	systemPrompt string
	reuseSummary bool
	prompts.KBProjectInput
	cutoff       kbwire.ProjectCutoff
	timelineHash string
	timelineOK   bool
}

// sameProjectEvidenceRef compares revisions. SourceID is a navigation label that can be recorded later.
func sameProjectEvidenceRef(a, b kbwire.ProjectEvidenceRef) bool {
	return a.Ref == b.Ref && a.Position == b.Position
}

func sameProjectCutoff(a, b kbwire.ProjectCutoff) bool {
	return a.TimelineFrom == b.TimelineFrom && a.TimelineThrough == b.TimelineThrough &&
		a.TimelineTruncated == b.TimelineTruncated && slices.EqualFunc(a.Sources, b.Sources, sameProjectEvidenceRef)
}

// projectMemoryResultID returns the outcome ID encoded by M2's typed decision IDs and M1's legacy inline-decision
// projection. The legacy todo/agent/turn/item tuple is deliberately not a fallback: parallel items can share it.
func projectMemoryResultID(decisionID string) string {
	if base, ok := strings.CutSuffix(decisionID, ":legacy-decision"); ok {
		return base
	}
	if i := strings.LastIndex(decisionID, "/decision/"); i >= 0 {
		return decisionID[:i]
	}
	return ""
}

func projectMemoryVerification(r ProjectMemoryRecord) (string, bool) {
	verification := r.Verification
	if verification == "" {
		verification = ProjectMemoryAgentReported
	}
	return verification, verification == ProjectMemoryAgentReported
}

func projectMemoryBy(r ProjectMemoryRecord, lang i18n.Lang) string {
	if r.Origin == OriginHuman || r.Verification == ProjectMemoryOwner {
		return i18n.T(lang, "hub-kb.memory_by_user")
	}
	if agent := oneLine(r.Agent); agent != "" {
		return i18n.T(lang, "hub-kb.memory_by_agent", i18n.Args{"agent": agent})
	}
	return i18n.T(lang, "hub-kb.memory_by_agent_unknown")
}

// projectEvidence reads the same bounded input on the read and refresh paths.
// Pending chat messages are reported separately because they were not in the prompt.
func (e *Engine) projectEvidence(p *Project, timeline projectTimeline) (projectInput, []kbwire.ProjectEvidenceRef) {
	return e.projectEvidenceContext(context.Background(), p, timeline)
}

func (e *Engine) projectEvidenceContext(ctx context.Context, p *Project, timeline projectTimeline) (projectInput, []kbwire.ProjectEvidenceRef) {
	in := projectInput{
		KBProjectInput: prompts.KBProjectInput{Owner: e.ownerName(), Pinned: p.Pinned, Name: p.Name, Kind: p.Kind, Aliases: p.Aliases, Log: timeline.lines},
		cutoff: kbwire.ProjectCutoff{
			TimelineFrom: timeline.from, TimelineThrough: timeline.end, TimelineTruncated: timeline.count > projectLogWindow,
		},
		timelineHash: timeline.hash, timelineOK: timeline.ok,
	}
	add := func(ref, id string, value any) {
		in.cutoff.Sources = append(in.cutoff.Sources, kbwire.ProjectEvidenceRef{Ref: ref, SourceID: id, Position: evidencePosition(value)})
	}
	var pending []kbwire.ProjectEvidenceRef
	if p.Pinned != "" {
		add(KindProject+"/"+p.Slug+"/meta.json#pinned", "", p.Pinned)
	}
	for _, linked := range e.projectPromptChatsContext(ctx, p) {
		if ctx.Err() != nil {
			return in, nil
		}
		cid := linked.id
		sum := e.Store.Summary(KindChat, cid)
		if len(sum) > 1500 {
			if r := []rune(sum); len(r) > 1500 {
				sum = string(r[:1500]) + "…"
			}
		}
		ref := KindChat + "/" + cid
		pc := prompts.KBProjectChat{ID: cid, Summary: sum}
		if linked.has {
			c := linked.facts
			id, _ := canonicalSourceURL(c.sourceURL)
			if id == "" {
				id = ref
			}
			pc.State = c.state
			if !c.stateAt.IsZero() {
				pc.StateAt = c.stateAt.In(e.Store.Zone()).Format("2006-01-02")
			}
			if c.state != "" || sum != "" {
				add(ref, id, pc)
			}
			if c.pending > 0 {
				pending = append(pending, kbwire.ProjectEvidenceRef{
					Ref: ref + "/messages", SourceID: id, Position: evidencePosition([]any{c.lastAt, c.pending, c.messages}),
				})
			}
		} else if sum != "" {
			add(ref, ref, pc)
		}
		in.Chats = append(in.Chats, pc)
	}
	if ctx.Err() != nil {
		return in, nil
	}
	in.Moments = e.projectMomentsForPrompt(p, 5)
	for _, moment := range in.Moments {
		ref := "moments/posts/" + moment.ID
		add(ref, ref, moment)
	}
	if memory, ok := e.ProjectMemoryForDispatch(p.Slug, projectSummaryOutcomesMost, projectSummaryDecisionsMost, projectSummaryPitfallsMost); ok {
		in.Memory = &prompts.KBProjectMemory{}
		lang := e.ownerLang()
		results := map[string]string{}
		for _, r := range memory.Outcomes {
			verification, unaccepted := projectMemoryVerification(r)
			in.Memory.Outcomes = append(in.Memory.Outcomes, prompts.KBProjectMemoryOutcome{ID: r.ID, Text: r.Conclusion,
				Links: r.Links, When: r.RecordedAt, Verification: verification, Unaccepted: unaccepted, By: projectMemoryBy(r, lang)})
			results[r.ID] = r.Conclusion
			add(KindProject+"/"+p.Slug+"/memory.jsonl#"+r.ID, r.ID, r)
		}
		for _, r := range memory.Decisions {
			verification, unaccepted := projectMemoryVerification(r)
			in.Memory.Decisions = append(in.Memory.Decisions, prompts.KBProjectMemoryDecision{ID: r.ID, Question: r.Question,
				Choice: r.Decision, Reason: r.Reason, Result: results[projectMemoryResultID(r.ID)], When: r.RecordedAt,
				Verification: verification, Unaccepted: unaccepted, By: projectMemoryBy(r, lang)})
			add(KindProject+"/"+p.Slug+"/memory.jsonl#"+r.ID, r.ID, r)
		}
		for _, r := range memory.Pitfalls {
			verification, unaccepted := projectMemoryVerification(r)
			in.Memory.Pitfalls = append(in.Memory.Pitfalls, prompts.KBProjectMemoryPitfall{Text: r.Conclusion,
				When: r.RecordedAt, Verification: verification, Unaccepted: unaccepted, By: projectMemoryBy(r, lang)})
			add(KindProject+"/"+p.Slug+"/memory.jsonl#"+r.ID, r.ID, r)
		}
	}
	return in, pending
}

func (p *Project) recordProjectField(field, text, writer, source string, in *projectInput) {
	if p.FieldCoverage == nil {
		p.FieldCoverage = map[string]projectFieldRecord{}
	}
	rec := projectFieldRecord{Writer: writer, Source: source, ValueHash: evidenceHash([]byte(text))}
	if in != nil && in.timelineOK {
		rec.Cutoff, rec.TimelineHash = &in.cutoff, in.timelineHash
	}
	p.FieldCoverage[field] = rec
}

func (e *Engine) projectFreshness(p *Project, summary string) (*kbwire.ProjectFreshness, []string) {
	return e.projectFreshnessContext(context.Background(), p, summary)
}

func (e *Engine) projectFreshnessContext(ctx context.Context, p *Project, summary string) (*kbwire.ProjectFreshness, []string) {
	known := *p
	known.FieldCoverage = make(map[string]projectFieldRecord, 2)
	for _, fv := range [2]struct{ field, value string }{{"summary", summary}, {"one_line", p.OneLine}} {
		rec := p.FieldCoverage[fv.field]
		// The file and metadata can fail independently. An old record never attests a different value.
		if rec.ValueHash != "" && rec.ValueHash == evidenceHash([]byte(fv.value)) {
			known.FieldCoverage[fv.field] = rec
		}
	}
	if basis := known.FieldCoverage["one_line"].SummaryHash; basis != "" && basis != evidenceHash([]byte(summary)) {
		known.OneLineNeedsReview = true
	}
	timeline := e.Store.projectTimeline(&known, true)
	in, pending := e.projectEvidenceContext(ctx, p, timeline)
	current := append(in.cutoff.Sources, pending...) // the input is local to this projection
	result := &kbwire.ProjectFreshness{
		TimelineEnd: timeline.end, TimelineHash: timeline.prefixHash,
		Evidence: current, Fields: map[string]kbwire.ProjectFieldFreshness{},
	}
	for _, field := range []string{"summary", "one_line"} {
		value := summary
		if field == "one_line" {
			value = p.OneLine
		}
		rec := known.FieldCoverage[field]
		view := kbwire.ProjectFieldFreshness{Writer: rec.Writer, Source: rec.Source, Cutoff: rec.Cutoff, ReviewBy: "persona"}
		if holder := heldBy(&p.Tagging, field); holder != "" {
			view.LockReason, view.ReviewBy = "field_locked", holder
		}
		if value == "" && view.LockReason == "" && len(current) == 0 && timeline.end == 0 && timeline.ok && !p.Dirty && !p.referenceOnly() {
			continue
		}
		view.UncoveredEvidenceCount, view.NeedsReview, view.ReviewReason = projectReview(field, &known, rec, timeline, current)
		result.Fields[field] = view
		result.NeedsReview = result.NeedsReview || view.NeedsReview
	}
	if len(result.Fields) == 0 {
		return nil, timeline.lines
	}
	return result, timeline.lines
}

func projectReview(field string, p *Project, rec projectFieldRecord, timeline projectTimeline, current []kbwire.ProjectEvidenceRef) (*int, bool, string) {
	if p.referenceOnly() {
		return nil, false, referenceOnly
	}
	if !timeline.ok {
		return nil, true, "coverage_unknown"
	}
	count := len(current)
	reason := "coverage_unknown"
	if rec.Cutoff == nil {
		count += timeline.count
	} else {
		count = len(current) - len(rec.Cutoff.Sources)
		for _, ref := range rec.Cutoff.Sources {
			if !slices.ContainsFunc(current, func(candidate kbwire.ProjectEvidenceRef) bool {
				return sameProjectEvidenceRef(ref, candidate)
			}) {
				count++
			}
		}
		reason = "new_evidence"
		if !timeline.valid[field] && rec.Cutoff.TimelineThrough != 0 {
			if field == "one_line" && p.OneLineNeedsReview {
				return nil, true, "summary_edited"
			}
			return nil, true, "evidence_changed"
		}
		count += timeline.newer[field]
	}
	if field == "one_line" && p.OneLineNeedsReview {
		return &count, true, "summary_edited"
	}
	if count > 0 {
		return &count, true, reason
	}
	if rec.Cutoff == nil {
		return &count, false, reason
	}
	if !slices.EqualFunc(rec.Cutoff.Sources, current, sameProjectEvidenceRef) {
		return &count, true, "evidence_changed"
	}
	return &count, false, ""
}

func (e *Engine) projectEntry(p *Project, catalog func() map[string]kbwire.ProjectSource) Entry {
	freshness, _ := e.projectFreshness(p, e.Store.Summary(KindProject, p.Slug))
	var sources []kbwire.ProjectSource
	if catalog != nil {
		sources = e.projectSources(p, catalog)
	} else if freshness != nil {
		freshness = &kbwire.ProjectFreshness{NeedsReview: freshness.NeedsReview}
	}
	return projectListEntry(p, sources, freshness)
}

func projectListEntry(p *Project, sources []kbwire.ProjectSource, freshness *kbwire.ProjectFreshness) Entry {
	en := Entry{Kind: KindProject, ID: p.Slug, Name: p.Name, OneLine: p.OneLine, Importance: p.Importance,
		Relevance: p.Relevance, Tags: p.Tags, Updated: p.Updated, Extra: p.Kind + " · " + p.Status,
		ProjectMode: p.Mode, Sources: sources,
		Freshness: freshness}
	sens, cat := SensitivityOfTagging(p.Tagging)
	applyEntrySensitivity(&en, sens, cat)
	return en
}

// projectDetail takes the summary, metadata and timeline under the digest's commit lock.
func (e *Engine) projectDetail(d *Detail) (*Project, error) {
	s := e.Store
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	raw, err := os.ReadFile(s.entityPath(KindProject, d.ID))
	if err != nil {
		return nil, ErrNotFound
	}
	d.Meta = raw
	d.Summary = s.Summary(KindProject, d.ID)
	var p Project
	if err := json.Unmarshal(raw, &p); err != nil {
		d.Log = s.projectTimeline(&Project{Slug: d.ID}, true).lines
		d.Log = d.Log[max(0, len(d.Log)-30):]
		return nil, nil // hand-edited metadata remains readable as text
	}
	if len(p.FieldCoverage) != 0 || p.OneLineNeedsReview {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(raw, &fields)
		delete(fields, "field_coverage")
		delete(fields, "one_line_needs_summary_review")
		d.Meta, _ = json.Marshal(fields)
	}
	p.Slug = d.ID
	d.ProjectMode = p.Mode
	d.Freshness, d.Log = e.projectFreshness(&p, d.Summary)
	d.Log = d.Log[max(0, len(d.Log)-30):]
	return &p, nil
}
