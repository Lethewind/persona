package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// observeCriterionInboxEvents reuses PR details that an Inbox collection already fetched. It never calls a model,
// sends to an Agent, enters delivery/park processing or starts a provider request. A connector without head details
// leaves the evidence unknown rather than guessing from prose; old event replays cannot expire newer proof.
func (s *Service) observeCriterionInboxEvents(ctx context.Context, items []*record.InboxItem) {
	if len(items) == 0 {
		return
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return
	}
	for _, it := range items {
		if it == nil || it.Source != "github" || it.Connector == nil {
			continue
		}
		head := strings.TrimSpace(string(it.Connector.HeadOID))
		if head == "" {
			continue
		}
		url := it.Connector.URL
		if url == "" {
			url = s.firstPRURL(it)
		}
		if url == "" {
			continue
		}
		state := assistantwire.CriterionObservedStateReview
		switch it.Connector.ThreadState {
		case "merged":
			state = assistantwire.CriterionObservedStateMerged
		case "closed":
			state = assistantwire.CriterionObservedStateClosed
		case "open", "":
			if it.Kind == "review_conflict" {
				state = assistantwire.CriterionObservedStateConflicts
			}
		default:
			continue
		}
		observedAt := it.UpdatedAt.UTC()
		if (it.Connector.ThreadState == "merged" || it.Connector.ThreadState == "closed") && it.DoneAt != nil && it.DoneAt.After(observedAt) {
			// Settling a thread copies its terminal PR state without advancing UpdatedAt. The durable DoneAt is the
			// time this terminal move was admitted, so a newer criterion recheck must not filter it as older history.
			observedAt = it.DoneAt.UTC()
		}
		if observedAt.IsZero() {
			observedAt = time.Now().UTC()
		}
		s.observeCriterionInboxPR(ctx, url, head, state, observedAt)
	}
}

func (s *Service) firstPRURL(it *record.InboxItem) string {
	prs, _, _ := s.inboxLinks().Subject(it).TaskURLs(false)
	if len(prs) > 0 {
		return prs[0]
	}
	return ""
}

func (s *Service) observeCriterionInboxPR(ctx context.Context, rawURL, head string, state assistantwire.CriterionObservedState, at time.Time) {
	s.todos.mu.RLock()
	var tasks []Todo
	for _, task := range s.todos.todos {
		if task == nil || task.DoneAt != nil || task.Supervision == nil || !criterionReferencesPR(*task, rawURL) || !inboxEventAfterProof(*task, rawURL, at) {
			continue
		}
		tasks = append(tasks, copyTodoLocked(task))
	}
	s.todos.mu.RUnlock()
	for _, task := range tasks {
		observation := assistantwire.CriterionArtifact{
			Kind: assistantwire.CriterionArtifactKindPr, URL: rawURL, CurrentHeadOid: head,
			ObservedState: state, ObservedAt: at.Format(time.RFC3339Nano),
		}
		if err := s.recordCriterionObservation(ctx, task.ID, observation); err != nil {
			s.logf("task %s: Inbox criterion observation: %v", task.ID, err)
		}
	}
}

func criterionReferencesPR(t Todo, rawURL string) bool {
	return len(criterionProofsForPR(t, rawURL)) > 0
}

type criterionProof struct {
	proofAt *time.Time
}

// criterionProofsForPR returns each authored claim that cites this PR. Goal-only tasks keep their evidence on the
// latest review rather than the formal criteria ledger.
func criterionProofsForPR(t Todo, rawURL string) []criterionProof {
	key := triageNormalizePRURL(rawURL)
	var out []criterionProof
	add := func(artifacts []assistantwire.CriterionArtifact, proofAt *time.Time) {
		for _, a := range artifacts {
			if a.Kind == assistantwire.CriterionArtifactKindPr && triageNormalizePRURL(a.URL) == key {
				out = append(out, criterionProof{proofAt: proofAt})
				return
			}
		}
	}
	if t.Supervision == nil {
		return nil
	}
	for i := range t.Supervision.Criteria {
		c := &t.Supervision.Criteria[i]
		proofAt := c.EvidenceAt
		if proofAt == nil {
			proofAt = c.At
		}
		add(c.Artifacts, proofAt)
	}
	if len(t.Supervision.Criteria) == 0 && len(t.Supervision.Reviews) > 0 {
		r := &t.Supervision.Reviews[len(t.Supervision.Reviews)-1]
		for _, check := range r.Checks {
			add(check.Artifacts, &r.At)
		}
	}
	return out
}

func inboxEventAfterProof(t Todo, rawURL string, at time.Time) bool {
	proofs := criterionProofsForPR(t, rawURL)
	if len(proofs) == 0 {
		return false
	}
	// Store the event when at least one claim can still use it. artifactViews then applies it per claim: an older
	// claim sees the change, while a newer recheck is not rewritten by history.
	for _, proof := range proofs {
		if proof.proofAt == nil || !at.Before(*proof.proofAt) {
			return true
		}
	}
	return false
}
