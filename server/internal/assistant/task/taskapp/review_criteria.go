package taskapp

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// SameCriterion reports whether two criterion texts match after normalizing spacing.
func SameCriterion(got, want string) bool {
	return textfmt.OneLine(got) == textfmt.OneLine(want)
}

// ResolveReviewChecks replaces selectors with the stored text before checks are applied or persisted.
// It reports whether a selector depended on the current list of criteria.
func ResolveReviewChecks(doneWhen []string, checks []assistantwire.ReviewCheck) (bool, error) {
	resolved := map[string]bool{}
	for i, check := range checks {
		if check.Index != nil {
			index := *check.Index
			if index < 1 || index > len(doneWhen) {
				return false, fmt.Errorf("check %d index %d is out of range for %d current done_when entries; nothing was written", i+1, index, len(doneWhen))
			}
			checks[i].Criterion, checks[i].Index = doneWhen[index-1], nil
			resolved[textfmt.OneLine(checks[i].Criterion)] = false
			continue
		}
		criterion := textfmt.OneLine(check.Criterion)
		prefix, truncated := strings.CutSuffix(criterion, "…")
		if !truncated {
			prefix, truncated = strings.CutSuffix(criterion, "...")
		}
		if !truncated || slices.ContainsFunc(doneWhen, func(current string) bool {
			return SameCriterion(textfmt.Clip(textfmt.OneLine(check.Criterion), 200), current)
		}) {
			continue
		}
		prefix = strings.TrimSpace(prefix)
		if prefix == "" {
			return false, fmt.Errorf("check %d criterion prefix is empty; nothing was written", i+1)
		}
		match := -1
		for j, current := range doneWhen {
			if strings.HasPrefix(textfmt.OneLine(current), prefix) {
				if match != -1 {
					return false, fmt.Errorf("check %d criterion prefix %q is ambiguous; use its done_when index; nothing was written", i+1, prefix)
				}
				match = j
			}
		}
		if match == -1 {
			return false, fmt.Errorf("check %d criterion prefix %q matches no current done_when entry; nothing was written", i+1, prefix)
		}
		checks[i].Criterion = doneWhen[match]
		resolved[textfmt.OneLine(checks[i].Criterion)] = false
	}
	if len(resolved) > 0 {
		for _, check := range checks {
			criterion := textfmt.Clip(textfmt.OneLine(check.Criterion), 200)
			if seen, ok := resolved[criterion]; ok {
				if seen {
					return false, fmt.Errorf("current done_when %q has duplicate checks; nothing was written", criterion)
				}
				resolved[criterion] = true
			}
		}
	}
	return len(resolved) > 0, nil
}

// ApplyReviewChecks records the checked criteria and preserves evidence outside the owner-returned scope.
func ApplyReviewChecks(doneWhen []string, criteria []db.TodoCriterion, checks []assistantwire.ReviewCheck, at time.Time, by string) []db.TodoCriterion {
	criteria = db.AlignTodoCriteria(doneWhen, criteria)
	pending := map[string]bool{}
	for _, c := range criteria {
		if c.ReturnPending {
			pending[c.Criterion] = true
		}
	}
	for _, check := range checks {
		for i, text := range doneWhen {
			if !SameCriterion(check.Criterion, text) {
				continue
			}
			if len(pending) > 0 && !pending[text] {
				break
			}
			state := "not_met"
			if check.Met {
				state = "met"
			}
			criteria[i] = db.TodoCriterion{Criterion: text, State: state, Evidence: check.Evidence, Artifacts: slices.Clone(check.Artifacts), At: &at, By: by, ReturnPending: pending[text], ReturnReason: criteria[i].ReturnReason}
			if len(check.Artifacts) > 0 {
				criteria[i].EvidenceAt = &at
			}
			break
		}
	}
	return criteria
}

// CompleteReviewCriteriaError refuses an ordinary acceptance whose checks do not prove every current criterion.
// Callers use it only for accepted/done reviews: cannot, cancelled, criteria-free tasks and the judge keep their rules.
// It names every problem at once, so one corrected review can pass; a single problem reads as it always has.
func CompleteReviewCriteriaError(doneWhen []string, checks []assistantwire.ReviewCheck) error {
	if len(doneWhen) == 0 {
		return nil
	}
	const everyCriterion = "supply exactly one met check with non-empty evidence for every criterion"
	var problems []reviewCriteriaProblem
	add := func(what, next string) { problems = append(problems, reviewCriteriaProblem{what, next}) }
	matched := make([]int, len(doneWhen))
	for i, check := range checks {
		criterion := textfmt.Clip(textfmt.OneLine(check.Criterion), 200)
		at, matches := -1, 0
		for j, current := range doneWhen {
			if SameCriterion(criterion, current) {
				at, matches = j, matches+1
			}
		}
		switch {
		case matches == 0:
			add(fmt.Sprintf("check %d names unknown current done_when %q", i+1, criterion), "use the current criteria and exactly one met check with non-empty evidence for each")
		case matches > 1:
			add(fmt.Sprintf("check %d criterion %q matches more than one current done_when entry", i+1, criterion), "")
		case matched[at] != 0:
			add(fmt.Sprintf("current done_when %q has duplicate checks", doneWhen[at]), everyCriterion)
		case !check.Met:
			matched[at] = i + 1
			add(fmt.Sprintf("current done_when %q is not met", doneWhen[at]), "use rework for what is missing")
		case strings.TrimSpace(check.Evidence) == "" && len(check.Artifacts) == 0:
			matched[at] = i + 1
			add(fmt.Sprintf("current done_when %q needs non-empty evidence", doneWhen[at]), "")
		default:
			matched[at] = i + 1
		}
	}
	for i, current := range doneWhen {
		if matched[i] == 0 {
			add(fmt.Sprintf("current done_when %q has no check", current), everyCriterion)
		}
	}
	switch len(problems) {
	case 0:
		return nil
	case 1:
		return fmt.Errorf("accepted: %s; nothing was written", problems[0].full())
	}
	parts := make([]string, len(problems))
	for i, p := range problems {
		parts[i] = fmt.Sprintf("(%d) %s", i+1, p.what)
	}
	return fmt.Errorf("accepted: %d problems, fix them all in one review: %s; %s (an unmet criterion is rework, not accepted); nothing was written",
		len(problems), strings.Join(parts, "; "), everyCriterion)
}

// reviewCriteriaProblem is one reason an acceptance's checks fall short, and the next step when it is the only one.
type reviewCriteriaProblem struct{ what, next string }

func (p reviewCriteriaProblem) full() string {
	if p.next == "" {
		return p.what
	}
	return p.what + "; " + p.next
}

// ModelLedReviewCriteriaError relaxes 1:1 done_when repetition in model_led mode while still
// requiring non-empty acceptance proof (a non-empty note or at least one check with evidence).
// Uncovered done_when criteria remain visible via BriefResult.unsettled() audit records.
func ModelLedReviewCriteriaError(doneWhen []string, note string, checks []assistantwire.ReviewCheck) error {
	if len(doneWhen) == 0 {
		return nil
	}
	if strings.TrimSpace(note) != "" {
		return nil
	}
	for _, check := range checks {
		if strings.TrimSpace(check.Evidence) != "" || len(check.Artifacts) > 0 {
			return nil
		}
	}
	return fmt.Errorf("accepted: provide a non-empty note or at least one check with evidence; nothing was written")
}
