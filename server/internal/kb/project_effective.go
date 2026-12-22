package kb

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
)

// Project the evidence on copies. Preserve timestamps, sources, order and
// reversals. Only adjacent identical entries and empty chat links add no detail.
func projectPromptView(in prompts.KBProjectInput) prompts.KBProjectInput {
	out := in
	out.Log = slices.Compact(slices.Clone(in.Log))
	out.Chats = nil
	for _, c := range in.Chats {
		if c.State != "" || c.StateAt != "" || strings.TrimSpace(c.Summary) != "" {
			out.Chats = append(out.Chats, c)
		}
	}
	return out
}

// Tags are a global suggestion list. They drift independently of project evidence.
// Bound the identity to the prior output, the actual writing instructions, and project inputs.
func effectiveProjectInput(p *Project, in projectInput, summary string) string {
	if !in.timelineOK || in.systemPrompt == "" || strings.TrimSpace(summary) == "" {
		return ""
	}
	v := projectPromptView(in.KBProjectInput)
	v.Summary = summary
	v.Kind = p.Kind
	v.Goal = p.Goal
	v.Tags = nil
	return evidencePosition([]any{
		"project-v1", in.systemPrompt, prompts.RenderKBProjectInput(v), v,
		p.Slug, p.Status, p.Goal, p.Note, p.MyRole,
		p.OneLine, p.LockedFields, p.Items, p.SourceURLs, p.Parent, p.Milestones,
	})
}

func canReuseProject(p *Project, in projectInput) bool {
	rec := p.FieldCoverage["summary"]
	if !p.Dirty || p.RefreshAsked || p.SummaryOrigin != OriginAgent || p.OneLineNeedsReview || taggingFieldLocked(&p.Tagging, "summary") {
		return false
	}
	if rec.Cutoff == nil || rec.Cutoff.TimelineTruncated != in.cutoff.TimelineTruncated {
		return false
	}
	// A sliding window can repeat the same bytes after a sequence of state
	// transitions. Only a complete timeline can prove an append was redundant.
	if in.cutoff.TimelineTruncated && (!sameProjectCutoff(*rec.Cutoff, in.cutoff) || rec.TimelineHash != in.timelineHash) {
		return false
	}
	return rec.Source == "kb.project" && rec.Writer == "persona" &&
		slices.EqualFunc(rec.Cutoff.Sources, in.cutoff.Sources, sameProjectEvidenceRef) &&
		rec.EffectiveInputHash != "" && rec.ValueHash == evidenceHash([]byte(in.Summary)) &&
		rec.EffectiveInputHash == effectiveProjectInput(p, in, in.Summary)
}

// After commitProject has rechecked the raw inputs under the metadata lock,
// advance coverage only for fields that covered the same evidence. Leave
// rewritten_at alone so fresh news does not have to wait another cooldown.
func reuseProjectSummary(current *Project, in projectInput) {
	summary := current.FieldCoverage["summary"]
	for _, field := range []string{"summary", "one_line"} {
		rec := current.FieldCoverage[field]
		if rec.Cutoff == nil || rec.Source != "kb.project" || rec.Writer != "persona" ||
			rec.TimelineHash != summary.TimelineHash || !sameProjectCutoff(*rec.Cutoff, *summary.Cutoff) {
			continue
		}
		if field == "one_line" && (rec.ValueHash != evidenceHash([]byte(current.OneLine)) || rec.SummaryHash != summary.ValueHash) {
			continue
		}
		rec.BeforeRezone = nil
		rec.Cutoff, rec.TimelineHash = &in.cutoff, in.timelineHash
		current.FieldCoverage[field] = rec
	}
	current.Dirty = false
}
