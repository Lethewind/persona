package kb

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/prompts"
)

// commitProject checks the frozen model input and writes both files under the same persistence lock.
// Observers run after both writes, so a callback that forgets a source cannot be followed by a stale write.
func (e *Engine) commitProject(snapshot *Project, input projectInput, d projectDigest) (err error) {
	s := e.Store
	s.metaMu.Lock()
	var current *Project
	var summaryChanged, metadataChanged bool
	defer func() {
		s.metaMu.Unlock()
		if metadataChanged {
			e.index(KindProject, current.Slug, current.Name, current.Tagging, current.OneLine, current.Updated)
		}
		if summaryChanged {
			s.notify(KindProject, snapshot.Slug, "summary")
		}
		if metadataChanged {
			s.notify(KindProject, snapshot.Slug, "metadata")
		}
	}()
	var ok bool
	current, ok = s.Project(snapshot.Slug)
	if !ok {
		return nil
	}
	if current.referenceOnly() {
		return ErrReferenceOnly
	}
	before, _ := json.Marshal(current)
	frozen, _ := json.Marshal(snapshot)
	// Compare source snapshots in the same instruction language. A preference change
	// while the model works is not a change to the source data it read.
	currentInput := e.projectInput(current)
	currentInput.Language = input.Language
	if !bytes.Equal(before, frozen) || !sameProjectCutoff(currentInput.cutoff, input.cutoff) ||
		currentInput.timelineHash != input.timelineHash || currentInput.timelineOK != input.timelineOK ||
		prompts.RenderKBProjectInput(currentInput.KBProjectInput) != prompts.RenderKBProjectInput(input.KBProjectInput) {
		return nil
	}
	if input.reuseSummary {
		if !canReuseProject(current, input) {
			return nil
		}
		reuseProjectSummary(current, input)
		if err = s.writeProjectReplayMetadata(current); err != nil {
			return err
		}
		metadataChanged = true
		return nil
	}
	wroteOneLine := oneLine(d.OneLine) != "" && !taggingFieldLocked(&current.Tagging, "one_line")
	if wroteOneLine {
		current.OneLine = oneLine(d.OneLine)
	}
	if d.Goal != "" && !taggingFieldLocked(&current.Tagging, "goal") {
		current.Goal = oneLine(d.Goal)
	}
	if role := []rune(oneLine(d.MyRole)); len(role) > 0 && !taggingFieldLocked(&current.Tagging, "my_role") {
		if len(role) > 80 {
			role = role[:80]
		}
		current.MyRole = string(role)
	}
	if (d.Kind == "short" || d.Kind == "long") && !taggingFieldLocked(&current.Tagging, "project_kind") {
		current.Kind = d.Kind
	}
	// A finished project stays finished through a rewrite: only news revives it (evolveProject), and FinishProjects
	// may have finished it on the sources' facts (#9427).
	if (d.Status == "active" || d.Status == "paused" || d.Status == "done") && current.Status != "ignored" && current.Status != "done" && !taggingFieldLocked(&current.Tagging, "status") {
		current.Status = d.Status
	}
	protected := current.Tagging
	now := e.now().UTC()
	applyTags(&current.Tagging, d.Importance, int(d.Relevance), d.Tags, now)
	if taggingFieldLocked(&protected, "importance") {
		current.Importance = protected.Importance
	}
	if taggingFieldLocked(&protected, "relevance") {
		current.Relevance = protected.Relevance
	}
	if taggingFieldLocked(&protected, "tags") {
		current.Tags = protected.Tags
	}
	if kw := cleanKeywords(d.Keywords); len(kw) > 0 && !taggingFieldLocked(&current.Tagging, "keywords") {
		current.Keywords = kw
	}
	current.Dirty, current.RefreshAsked = false, false
	current.Updated, current.RewrittenAt = now, now
	summary := input.Summary
	if strings.TrimSpace(d.Summary) != "" && !taggingFieldLocked(&current.Tagging, "summary") {
		path := s.path(KindProject, current.Slug, "summary.md")
		body := stripLeadingH1(d.Summary)
		limit := projectSummaryLimit(current.Kind)
		if size := utf8.RuneCountInString(body); size > limit {
			e.logf("event=project_summary_truncated project=%q kind=%q runes=%d limit=%d", current.Slug, current.Kind, size, limit)
			body = clip(body, limit-1) // Reserve one rune for the ellipsis.
		}
		next := []byte(strings.TrimSpace("# "+current.Name+"\n\n"+body) + "\n")
		old, _, err := readRegularFileStrict(path)
		if err != nil {
			return err
		}
		if err := s.beginUnkeyedSummaryWrite(KindProject, current.Slug); err != nil {
			return err
		}
		if !bytes.Equal(old, next) {
			if err = writeFile(path, next); err != nil {
				return err
			}
			summaryChanged = true
			if !wroteOneLine && current.OneLine != "" {
				current.OneLineNeedsReview = true
			}
		}
		summary = string(next)
		current.SummaryOrigin = OriginAgent
		current.recordProjectField("summary", summary, "persona", "kb.project", &input)
		rec := current.FieldCoverage["summary"]
		rec.EffectiveInputHash = effectiveProjectInput(current, input, summary)
		current.FieldCoverage["summary"] = rec
	}
	if wroteOneLine {
		current.recordProjectField("one_line", current.OneLine, "persona", "kb.project", &input)
		rec := current.FieldCoverage["one_line"]
		rec.SummaryHash = evidenceHash([]byte(summary))
		current.FieldCoverage["one_line"] = rec
		current.OneLineNeedsReview = false
	}
	if err = s.writeProjectReplayMetadata(current); err != nil {
		return err
	}
	metadataChanged = true
	return nil
}

// stripLeadingH1 removes a redundant top-level "# ..." heading from a model-generated summary body
// so commitProject does not emit duplicate H1 headers above the project's canonical title.
func stripLeadingH1(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "# ") {
		return s
	}
	_, rest, ok := strings.Cut(s, "\n")
	if !ok {
		return ""
	}
	return strings.TrimSpace(rest)
}
