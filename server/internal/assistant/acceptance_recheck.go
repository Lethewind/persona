package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// acceptanceRecheckStatus is a read projection of the review ledger, not separate state.
type acceptanceRecheckStatus struct {
	Reason      string    `json:"reason"`
	RequestedAt time.Time `json:"requested_at"`
	Queued      bool      `json:"queued"`
}

// deliveryRecheck belongs to the accepted review in the existing durable ledger.
// A subsequent accepted review supersedes it; ordinary reads never create a request.
type deliveryRecheck struct {
	Key      string          `json:"key"`
	At       time.Time       `json:"at"`
	Reason   string          `json:"reason"`
	Delivery *reviewDelivery `json:"delivery"`
	QueuedAt *time.Time      `json:"queued_at,omitempty"`
}

func ownerDeliveryReview(v *Supervision) *TaskReview {
	if v == nil {
		return nil
	}
	for i := len(v.Reviews) - 1; i >= 0; i-- {
		if v.Reviews[i].Verdict == reviewAccepted {
			if v.Reviews[i].UserCheck {
				return &v.Reviews[i]
			}
			return nil
		}
	}
	return nil
}

func pendingDeliveryRecheck(v *Supervision) *deliveryRecheck {
	if r := ownerDeliveryReview(v); r != nil {
		return r.DeliveryRecheck
	}
	return nil
}

func deliveryRecheckKey(at time.Time, delivery *reviewDelivery) string {
	var keyDelivery *reviewDelivery
	if delivery != nil {
		cp := *delivery
		// Key on the substantive snapshot: metadata bumps (RepoRevision/Stage) and the
		// audit-only OwnerAttestation (its facts are top-level fields) must not drift the key.
		if cp.DeliverySnapshot {
			cp.RepoRevision, cp.Stage, cp.OwnerAttestation = nil, nil, nil
		}
		keyDelivery = &cp
	}
	raw, _ := json.Marshal(struct {
		At       time.Time
		Delivery *reviewDelivery
	}{at.UTC(), keyDelivery})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func deliveryChangeReason(before, after *reviewDelivery) string {
	if before == nil || after == nil {
		return "delivery"
	}
	bStage, aStage := before.Stage != nil, after.Stage != nil
	var bPR, aPR string
	var bPRs, aPRs []string
	if before.Stage != nil {
		bPR, bPRs = before.Stage.PR, before.Stage.PRs
	}
	if after.Stage != nil {
		aPR, aPRs = after.Stage.PR, after.Stage.PRs
	}
	return taskapp.DeliveryChangeReason(before.CompletionMode, before.Gate, before.DeliverySnapshot, before.DeliveryPRs, before.DeliveryIssues, before.PRHeads, before.RepoRevision, bStage, bPR, bPRs,
		after.CompletionMode, after.Gate, after.DeliverySnapshot, after.DeliveryPRs, after.DeliveryIssues, after.PRHeads, after.RepoRevision, aStage, aPR, aPRs)
}

func (s *Service) currentRecheckDelivery(ctx context.Context, t Todo) (*reviewDelivery, error) {
	brief, _ := s.committedBriefOfTodo(t.ID)
	links, issues, excluded, revision, err := s.todoLinkedDeliveryRefs(ctx, t.ID, t.PRURL)
	if err != nil {
		return nil, err
	}
	prs := deliveryPRURLs(t, links, excluded)
	return s.deliveryProof(ctx, t, brief.CompletionModeNow, revision, prs, issues)
}

func (s *Service) attestationForAnswer(ctx context.Context, t Todo, a *acceptAsk, label, id string) *assistantwire.TodoOwnerAttestation { // #33743
	if a == nil || a.ByDefault {
		return nil
	}
	i := slices.IndexFunc(a.Options, func(o DecisionOption) bool { return o.Label == label })
	if i < 0 || !taskapp.AnswerAttests(ctx.Value(ownerDecisionCardKey{}) == true, a.ByDefault, a.WhyOwner, a.Options[i]) {
		return nil
	}
	p, err := s.currentRecheckDelivery(ctx, t)
	if err != nil || p == nil {
		return nil
	}
	at := taskapp.BuildAttestation(id, projection.DecisionAskID(a.AskedAt), decisionText(label), a.WhyOwner, string(p.CompletionMode), p.Gate, p.DeliveryPRs, p.DeliveryIssues, p.PRHeads, p.RepoRevision, time.Now().UTC())
	return &at
}

func (s *Service) liftingAttestation(t Todo, p *reviewDelivery) *assistantwire.TodoOwnerAttestation {
	a, ok := s.askCopy(t.ID)
	if !ok || a.Answer == nil || a.Answer.Attestation == nil || p == nil || t.ReopenedAt != nil && a.Answer.Attestation.AttestedAt.Before(*t.ReopenedAt) {
		return nil
	}
	at := a.Answer.Attestation
	if taskapp.AttestationMatches(*at, string(p.CompletionMode), p.Gate, p.DeliveryPRs, p.DeliveryIssues, p.PRHeads, p.RepoRevision) {
		return at
	}
	return nil
}

func (s *Service) finishAcceptanceAttestation(ctx context.Context, id string, askedAt time.Time, a *acceptAsk, receipt decisionAnswerReceipt) (acceptResult, error) {
	receipt.Delivery = decisionAnswerNone
	if err := s.updateDecisionAnswerDelivery(ctx, id, askedAt, receipt); err != nil {
		return acceptResult{}, err
	}
	s.signal(superviseSignal{Todo: id, Kind: sigCheck, Report: checkDecidedReport, Key: "acceptance_attested@" + a.AskedAt.UTC().Format(time.RFC3339Nano), Detail: receipt.Choice, Decision: s.signalDecision(ctx, a)})
	return acceptSucceeded(), nil
}

var (
	errAcceptDeliveryHost  = i18n.Err("assistant-reports.accept_delivery_host")
	errAcceptDeliveryQuery = i18n.Err("assistant-reports.accept_delivery_query")
)

func (s *Service) resolveOwnerPassDelivery(ctx context.Context, t Todo, saved *reviewDelivery) (*reviewDelivery, error) {
	current, err := s.currentRecheckDelivery(ctx, t)
	if err != nil {
		return nil, err
	}
	_, tracksLinks := s.store().(todoRepositoryStore)
	legacyIncomplete := saved == nil || saved.Gate == "" || saved.Stage == nil || !saved.DeliverySnapshot || (tracksLinks && saved.RepoRevision == nil)

	if !legacyIncomplete {
		switch deliveryChangeReason(saved, current) {
		case "":
			// Substantive delivery is unchanged. Refresh RepoRevision and Stage for the closure
			// transaction guard so non-substantive metadata updates (such as PR title refreshes or
			// reference-link edits) do not block Pass while concurrent writes remain guarded.
			resolved := *current
			resolved.Gate = saved.Gate
			return &resolved, nil
		case "repository":
			return nil, db.ErrTodoRepositoryRevision
		default:
			return nil, db.ErrTodoDeliveryChanged
		}
	}

	// Legacy or schema-upgraded review record (missing VerifiedDelivery, Gate, Stage, DeliverySnapshot, or RepoRevision).
	// If any preserved fields already indicate a substantive or policy change, reject immediately without forge I/O.
	if saved != nil {
		if saved.CompletionMode != current.CompletionMode || (saved.Gate != "" && !taskapp.DeliveryGateCovers(saved.Gate, current.Gate)) {
			return nil, db.ErrTodoDeliveryChanged
		}
		if saved.Stage != nil && current.Stage != nil &&
			(saved.Stage.PR != current.Stage.PR || !slices.Equal(saved.Stage.PRs, current.Stage.PRs)) {
			return nil, db.ErrTodoDeliveryChanged
		}
		if saved.DeliverySnapshot {
			if !slices.Equal(saved.DeliveryPRs, current.DeliveryPRs) || !slices.Equal(saved.DeliveryIssues, current.DeliveryIssues) {
				return nil, db.ErrTodoRepositoryRevision
			}
			if taskapp.PRHeadsChanged(saved.PRHeads, current.PRHeads) {
				return nil, db.ErrTodoDeliveryChanged
			}
		} else if saved.Stage != nil && tracksLinks && saved.RepoRevision != nil && current.RepoRevision != nil && *saved.RepoRevision != *current.RepoRevision {
			if current == nil || len(current.DeliveryIssues) > 0 || !taskapp.LegacyStageCovers(saved.Stage.PR, saved.Stage.PRs, current.DeliveryPRs) {
				return nil, db.ErrTodoRepositoryRevision
			}
		}
	}

	// A pre-snapshot proof whose Gate, Stage, and RepoRevision still match needs no external forge check.
	if saved != nil && saved.Gate != "" && saved.Stage != nil &&
		(!tracksLinks || (saved.RepoRevision != nil && current.RepoRevision != nil && *saved.RepoRevision == *current.RepoRevision)) {
		resolved := *current
		resolved.Gate = saved.Gate
		return &resolved, nil
	}

	// Re-verify legacy tasks lacking proof fields live against the current delivery gate and mode.
	qualified, err := s.qualifyDelivery(ctx, t)
	if err != nil {
		var lookupErr *deliveryLookupError
		if errors.As(err, &lookupErr) {
			return nil, lookupErr.owner
		}
		return nil, db.ErrTodoDeliveryChanged
	}
	return qualified, nil
}

func (s *Service) checkLocalDelivery(ctx context.Context, id string, proof *reviewDelivery) error {
	if s.todoDB() != nil {
		return nil
	}
	t, ok := s.todoNow(id)
	if !ok {
		return db.ErrTodoNotFound
	}
	current, err := s.currentRecheckDelivery(ctx, t)
	if err != nil {
		return err
	}
	if deliveryChangeReason(proof, current) != "" {
		return db.ErrTodoDeliveryChanged
	}
	return nil
}

func (s *Service) requestAcceptanceRecheck(ctx context.Context, id string) error {
	t, ok := s.todoNow(id)
	if !ok {
		return db.ErrTodoNotFound
	}
	review := ownerDeliveryReview(t.Supervision)
	if review == nil || t.DoneAt != nil {
		return nil
	}
	current, err := s.currentRecheckDelivery(ctx, t)
	if err != nil {
		return err
	}
	at := review.At
	key := deliveryRecheckKey(at, current)
	proofGuard := current.guard(db.TodoReviewGuard{})
	_, _, err = s.updateSupervisionGuarded(ctx, id, func(cur Todo) bool {
		r := ownerDeliveryReview(cur.Supervision)
		return cur.DoneAt == nil && r != nil && r.At.Equal(at)
	}, func(v *Supervision) bool {
		r := ownerDeliveryReview(v)
		if r.DeliveryRecheck != nil && r.DeliveryRecheck.Key == key {
			return false
		}
		r.DeliveryRecheck = &deliveryRecheck{Key: key, At: time.Now().UTC(), Reason: deliveryChangeReason(r.VerifiedDelivery, current), Delivery: current}
		return true
	}, db.TodoSupervisionGuard{Delivery: &proofGuard})
	if err != nil {
		return err
	}
	return s.enqueueAcceptanceRecheck(ctx, id)
}

const sigAcceptanceRecheck = "acceptance_recheck"

func (s *Service) enqueueAcceptanceRecheck(ctx context.Context, id string) error {
	t, ok := s.todoNow(id)
	if !ok || t.DoneAt != nil {
		return nil
	}
	pending := pendingDeliveryRecheck(t.Supervision)
	if pending == nil || t.Supervision.Supervisor == "" {
		return nil
	}
	if !s.signalReplacing(nil, superviseSignal{Todo: id, Kind: sigAcceptanceRecheck, Key: pending.Key, At: pending.At, To: t.Supervision.Supervisor}) {
		return nil
	}
	key := pending.Key
	_, _, err := s.updateSupervisionGuarded(ctx, id, func(cur Todo) bool {
		p := pendingDeliveryRecheck(cur.Supervision)
		return cur.DoneAt == nil && p != nil && p.Key == key
	}, func(v *Supervision) bool {
		r := ownerDeliveryReview(v)
		if r.DeliveryRecheck.QueuedAt != nil {
			return false
		}
		next := *r.DeliveryRecheck
		at := time.Now().UTC()
		next.QueuedAt = &at
		r.DeliveryRecheck = &next
		return true
	})
	return err
}

// A ledger write can precede its outbox write across a crash or a temporary refusal.
// Reconciliation resumes that request; the existing durable signal fingerprint prevents a second delivery.
func (s *Service) sweepAcceptanceRechecks(ctx context.Context) {
	for _, t := range s.todosWhere(ctx, "*", func(t *Todo) bool { return t.DoneAt == nil && pendingDeliveryRecheck(t.Supervision) != nil }) {
		if err := s.requestAcceptanceRecheck(ctx, t.ID); err != nil {
			s.logf("task %s: retry acceptance recheck: %v", t.ID, err)
		}
	}
}

func (s *Service) acceptanceRecheckDigestEntry(ctx context.Context, g superviseSignal, web string) (prompts.SuperviseEntry, bool, bool) {
	t, ok := s.todoNow(g.Todo)
	if !ok || t.DoneAt != nil {
		return prompts.SuperviseEntry{}, false, false
	}
	p := pendingDeliveryRecheck(t.Supervision)
	if p == nil || p.Key != g.Key {
		return prompts.SuperviseEntry{}, false, false
	}
	e := prompts.SuperviseEntry{ID: t.ID, Title: t.Title, Kind: sigReview, Link: todoLink(web, t.ID), DoneWhen: t.Supervision.DoneWhen,
		Detail: prompts.RenderAcceptanceRecheck(prompts.AcceptanceRecheck{Language: answerLanguage(string(s.botLang(ctx))), TodoID: t.ID, Key: p.Key, Reason: p.Reason})}
	s.setEntryTaskContext(ctx, t, web, &e)
	return e, true, false
}

func (s *Service) confirmAcceptanceRecheck(ctx context.Context, t Todo, key string) error {
	p := pendingDeliveryRecheck(t.Supervision)
	stale := errors.New(i18n.T(s.lang(ctx), "assistant-reports.acceptance_recheck_stale", nil))
	if p == nil || key == "" || key != p.Key {
		return stale
	}
	current, err := s.currentRecheckDelivery(ctx, t)
	if err != nil {
		return err
	}
	review := ownerDeliveryReview(t.Supervision)
	if deliveryRecheckKey(review.At, current) != p.Key {
		if err := s.requestAcceptanceRecheck(ctx, t.ID); err != nil {
			return err
		}
		return stale
	}
	return nil
}
