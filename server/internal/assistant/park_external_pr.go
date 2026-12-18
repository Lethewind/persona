package assistant

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistant/prwait"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

// admitPRWait applies draft/closed admission rules to a new PR-bound wait, not to one on the PR the current park (prior)
// waits on: the PR sweep owns its facts. Provider failures defer to observation; a draft terminal wait gets a warning.
func (s *Service) admitPRWait(ctx context.Context, e *ParkEvidence, prior *TaskReview) (string, error) {
	if e == nil || prior != nil && prior.Evidence != nil && prwait.SamePR(prior.Evidence.URL, e.URL) {
		return "", nil
	}
	b := prwait.NewBinding(e.URL, e.Kind, e.PREvent, e.Watch != nil)
	d := prwait.Check(ctx, b, func(c context.Context, repo string, n int) (prwait.Status, error) {
		f, ok := s.forge().(prStatusForge)
		if !ok {
			return prwait.Status{}, errPRWaitForgeUnavailable
		}
		st, err := f.PRStatus(c, repo, n)
		if err != nil {
			s.logf("PR wait admission: %s#%d status unavailable: %v", repo, n, err)
			return prwait.Status{}, err
		}
		return prwait.NewStatus(st.State, st.Draft), nil
	})
	return d.Warn(), prwait.RefusalError(d)
}

var errPRWaitForgeUnavailable = fmt.Errorf("PR status forge unavailable")

const (
	prEventMerged           = "merged"
	prEventTerminal         = "terminal"
	prEventTerminalOrReview = "terminal_or_review"
	externalPRReviewPrefix  = "external-pr@"
)

func externalPREvent(event string) bool {
	return event == prEventMerged || event == prEventTerminal || event == prEventTerminalOrReview
}

func githubParkPRURL(raw string) string {
	source := taskapp.PRObjectURL(raw) // the PR itself: not a page below it (#24499)
	if m := ciPRURL.FindStringSubmatch(source); m == nil || m[0] != source {
		return ""
	} else if _, err := strconv.Atoi(m[2]); err != nil {
		return ""
	}
	return source
}

// A PR may be the reference for a different external dependency. Only an explicit PR event enrolls the link.
func externalParkPRURL(r *TaskReview) string {
	if r == nil || r.Handoff != nil || r.Evidence == nil || !externalPREvent(parkPREvent(r)) ||
		!(r.WaitingOn == parkExternalEvent && r.Evidence.Kind == parkExternalEvent ||
			r.WaitingOn == parkSomeoneElse && r.Evidence.Kind == "merge_review" && r.Evidence.PREvent == prEventMerged) {
		return ""
	}
	if source := githubParkPRURL(r.Evidence.URL); source != "" {
		return source
	}
	source := triageNormalizePRURL(r.Evidence.URL)
	if parkwatch.SourceURL(source) && otherReviewLink(source) {
		return source
	}
	return ""
}

func parkPREvent(r *TaskReview) string {
	if r == nil || r.Evidence == nil {
		return ""
	}
	return r.Evidence.PREvent
}

// externalPRObservation travels with the park even when the task has no stage PR.
type externalPRObservation struct {
	URL                 string            `json:"url"`
	State               string            `json:"state"`
	CheckedAt           time.Time         `json:"checked_at"`
	HeadOID             string            `json:"head_oid,omitempty"`
	Conflicts           bool              `json:"conflicts,omitempty"`
	Review              prSubmittedReview `json:"review,omitzero"`
	Delivers            bool              `json:"delivers,omitempty"` // the task delivers this PR: its conflicts are the task's own
	ReadySince          time.Time         `json:"ready_since,omitzero"`
	CurrentHeadReviewed *bool             `json:"current_head_reviewed,omitempty"`
	PendingSince        time.Time         `json:"pending_since,omitzero"`
}

func (o externalPRObservation) terminalWakes(r *TaskReview) bool {
	return o.State == "merged" || o.State == "closed" && parkPREvent(r) != prEventMerged
}

func (o externalPRObservation) conflictWakes() bool {
	return o.State == "open" && o.Conflicts && o.HeadOID != "" && o.Delivers
}

func (o externalPRObservation) reviewWakes(r *TaskReview) bool {
	return o.State == "open" && r != nil && r.Evidence != nil && r.Evidence.PREvent == prEventTerminalOrReview &&
		o.HeadOID != "" && o.Review.ID > 0 && o.Review.SubmittedAt.After(r.At) && !o.Review.SubmittedAt.After(o.CheckedAt)
}

func (o externalPRObservation) wakes(r *TaskReview) bool {
	return o.terminalWakes(r) || parkPREvent(r) != prEventMerged && o.conflictWakes() || o.reviewWakes(r)
}

func (o externalPRObservation) wakesWithoutRouted(r *TaskReview, conflictRouted, reviewRouted bool) bool {
	return o.terminalWakes(r) || (parkPREvent(r) != prEventMerged && !conflictRouted && o.conflictWakes()) || (!reviewRouted && o.reviewWakes(r))
}

func externalParkAcceptsStatus(cur Todo, held *TaskReview, status TodoPRStatus) bool {
	source := externalParkPRURL(held)
	if !taskOpen(cur) || source == "" || source != triageNormalizePRURL(status.URL) || held.At.IsZero() ||
		status.CheckedAt.IsZero() || status.CheckedAt.Before(held.At) ||
		status.State != "open" && status.State != "merged" && status.State != "closed" {
		return false
	}
	p := cur.Supervision.parking()
	if p == nil || !p.At.Equal(held.At) || externalParkPRURL(p) != source ||
		parkPREvent(p) != parkPREvent(held) ||
		p.ExternalPR != nil && !status.CheckedAt.After(p.ExternalPR.CheckedAt) {
		return false
	}
	if f := prFacts(cur, status.URL); f != nil && status.CheckedAt.Before(f.CheckedAt) {
		return false
	}
	return true
}

func (s *Service) applyExternalParkPRStatus(ctx context.Context, t Todo, held *TaskReview, status TodoPRStatus, delivers, conflictRouted, reviewRouted bool, wake func(superviseSignal)) (bool, error) {
	source := externalParkPRURL(held)
	if source == "" || source != triageNormalizePRURL(status.URL) || held.At.IsZero() ||
		status.CheckedAt.IsZero() || status.CheckedAt.Before(held.At) ||
		status.State != "open" && status.State != "merged" && status.State != "closed" {
		return false, nil
	}
	observation := externalPRObservation{URL: source, State: status.State, CheckedAt: status.CheckedAt,
		HeadOID: status.HeadOID, Conflicts: status.Conflicts, Delivers: delivers, Review: status.submittedReview}
	hint := ""
	if status.State == "closed" { // closed unmerged: name the linked PRs that may continue it (#14049)
		hint = s.closedPRSuccessors(ctx, t, status.URL)
	}
	if t.Supervision.externalPRWakeFrom(held, status) {
		wake(superviseSignal{Todo: t.ID, Kind: sigReview, Key: reviewKey(t.Supervision), Detail: hint})
		return true, nil
	}
	s.todos.writing.Lock()
	defer s.todos.writing.Unlock()
	v, changed, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
		p := v.parking()
		cur, ok := s.todoNow(t.ID)
		if !ok || !taskOpen(cur) || p == nil || !p.At.Equal(held.At) || externalParkPRURL(p) != source ||
			parkPREvent(p) != parkPREvent(held) ||
			p.ExternalPR != nil && !status.CheckedAt.After(p.ExternalPR.CheckedAt) {
			return false
		}
		if f := prFacts(cur, status.URL); f != nil && status.CheckedAt.Before(f.CheckedAt) {
			return false
		}
		if status.State == "open" && !status.Draft && status.HeadOID != "" && status.currentHeadReviewed != nil {
			observation.CurrentHeadReviewed = status.currentHeadReviewed
			observation.ReadySince = status.CheckedAt
			if prev := p.ExternalPR; prev != nil && prev.HeadOID == observation.HeadOID && !prev.ReadySince.IsZero() {
				observation.ReadySince = prev.ReadySince
			}
		}
		p.ExternalPR = &observation
		if observation.wakesWithoutRouted(p, conflictRouted, reviewRouted) {
			v.State = reviewPending
		}
		return true
	})
	if err != nil {
		return false, err
	}
	if changed && v.State == reviewPending {
		wake(superviseSignal{Todo: t.ID, Kind: sigReview, Key: reviewKey(&v), Detail: hint})
		return true, nil
	}
	return false, nil
}

func (v *Supervision) externalPRWakeFrom(held *TaskReview, status TodoPRStatus) bool {
	r := v.externalPRWake()
	return r != nil && held != nil && r.At.Equal(held.At) && r.ExternalPR.CheckedAt.Equal(status.CheckedAt)
}

func (v *Supervision) externalPRWake() *TaskReview {
	if v == nil || v.State != reviewPending || v.PendingSince == nil || len(v.Reviews) == 0 {
		return nil
	}
	r := &v.Reviews[len(v.Reviews)-1]
	if r.ExternalPR != nil && r.ExternalPR.PendingSince.Equal(v.PendingSince.Truncate(time.Microsecond)) {
		return r
	}
	return nil
}

func (v *Supervision) externalPRConflictWoke(prURL, headOID string) bool {
	r := v.externalPRWake()
	if r == nil || r.ExternalPR == nil || r.ExternalPR.State != "open" || !r.ExternalPR.Conflicts || headOID == "" || !r.ExternalPR.Delivers && r.ExternalPR.reviewWakes(r) {
		return false // whether the wake told this conflict (detail), also one saved before Delivers; a review wake without Delivers told only the review
	}
	return r.ExternalPR.HeadOID == headOID && normalizePRKey(r.ExternalPR.URL) == normalizePRKey(prURL)
}

func (o externalPRObservation) detail(r *TaskReview) string {
	if o.State == "open" {
		hasReview := o.reviewWakes(r)
		hasConflict := o.conflictWakes()
		switch {
		case hasConflict && hasReview:
			return fmt.Sprintf("The bound PR has merge conflicts at head %s and a new review (%s#pullrequestreview-%d). Reassess the task against its criteria.", o.HeadOID, o.URL, o.Review.ID)
		case hasReview:
			return fmt.Sprintf("A new review was submitted on the bound PR: %s#pullrequestreview-%d. Reassess the task against its criteria.", o.URL, o.Review.ID)
		default: // a conflict, also one recorded before an observation said whether the task delivers the PR
			return fmt.Sprintf("The bound PR has merge conflicts at head %s: %s. Reassess the task against its criteria.", o.HeadOID, o.URL)
		}
	}
	return fmt.Sprintf("The bound PR is %s: %s. Reassess the task against its criteria.", o.State, o.URL)
}

func (g superviseSignal) externalPRReview() bool {
	return g.Kind == sigReview && strings.HasPrefix(g.Key, externalPRReviewPrefix)
}
