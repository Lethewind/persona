package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// A PR observation may leave the poll set as soon as it commits. The claim carries the transition
// evidence needed to enqueue its wakes, including the park and the previous PR state, across that commit.
type prStatusClaim struct {
	TodoID              string
	Status              TodoPRStatus
	Previous            *TodoPRStatus
	Held                *TaskReview
	Submitted           prSubmittedReview
	CurrentHeadReviewed *bool
	Review              prActionableReview
	Check               prFailingCheck
	PreStage            string
	LegacyHold          bool
	NeedsRound          string
	ExternalOnly        bool
}

const prStatusClaimPrefix = "assistant.todo_pr_claim/"

func (c prStatusClaim) key() string {
	return prStatusClaimPrefix + c.TodoID + "/" + namedClientID(c.Status.URL+"\n"+c.Status.CheckedAt.UTC().Format(time.RFC3339Nano))
}

func (s *Service) newPRStatusClaim(t Todo, status TodoPRStatus, held *TaskReview) prStatusClaim {
	claim := prStatusClaim{
		TodoID: t.ID, Status: status, Held: held, PreStage: t.Stage,
		Submitted: status.submittedReview, CurrentHeadReviewed: status.currentHeadReviewed, Review: status.actionableReview, Check: status.failingCheck,
	}
	if needsUserWakeEligible(t) {
		claim.NeedsRound = s.needsUserRoundKey(t)
	}
	return claim
}

type prStatusClaimStore interface {
	PutSettings(context.Context, map[string]any) error
	SettingsPrefix(context.Context, string) (map[string]json.RawMessage, error)
	TakeSetting(context.Context, string, any) (bool, error)
}

func putPRStatusClaim(ctx context.Context, st Store, claim prStatusClaim, stages map[string]todoStage) error {
	db, ok := st.(prStatusClaimStore)
	if !ok {
		return errors.New("PR observation claim store unavailable")
	}
	return db.PutSettings(ctx, map[string]any{reportStagesKey: stages, claim.key(): claim})
}

func (s *Service) completePRStatusClaim(ctx context.Context, key string) error {
	st := s.store()
	claims, ok := st.(prStatusClaimStore)
	if !ok {
		return errors.New("PR observation claim store unavailable")
	}
	id, _, _ := strings.Cut(strings.TrimPrefix(key, prStatusClaimPrefix), "/")
	s.prStatusClaims.acquire(id)
	defer s.prStatusClaims.release(id)
	var claim prStatusClaim
	if found, err := st.Setting(ctx, key, &claim); err != nil || !found {
		return err
	}
	claim.Status.currentHeadReviewed = claim.CurrentHeadReviewed
	claim.Status.submittedReview, claim.Status.actionableReview, claim.Status.failingCheck = claim.Submitted, claim.Review, claim.Check
	if err := s.applyPRStatusClaim(ctx, claim); err != nil {
		return err
	}
	var retired json.RawMessage
	return s.tasks.turns.judging.Write(ctx, func(ctx context.Context) error { _, err := claims.TakeSetting(ctx, key, &retired); return err })
}

func (s *Service) replayPRStatusClaims(ctx context.Context) error {
	st, ok := s.store().(prStatusClaimStore)
	if !ok {
		return nil
	}
	claims, err := st.SettingsPrefix(ctx, prStatusClaimPrefix)
	if err != nil || len(claims) == 0 {
		return err
	}
	keys := make([]string, 0, len(claims))
	for key := range claims {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		if claimErr := s.completePRStatusClaim(ctx, key); claimErr != nil {
			err = errors.Join(err, claimErr)
		}
	}
	return err
}
