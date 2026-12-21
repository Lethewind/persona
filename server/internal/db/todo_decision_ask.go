package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db/settingmap"
)

// decisionAskPrefix is projection.DecisionAskID's storage form. The db package cannot import the assistant projection,
// but the id is part of the durable answer contract.
const decisionAskPrefix = "todo:decision@"

// liveDecisionAsk reports whether ask names the decision this to-do still shows when the execution axis carries no
// ask id. A handoff/start transition may have moved execution to queued or running after the card was raised; that is
// not a new owner round. The acceptance book and the latest needs_user review must both still name this round. If the
// execution axis already carries another ask, the caller never consults this: a replaced question stays stale.
//
// q is the caller's transaction for a supervision commit, so the ledger and its answer fence are atomic. CheckTodoAsk
// uses the same reads without a transaction.
func liveDecisionAsk(ctx context.Context, q queryRower, settingsTable string, row TodoStateRow, lifecycle, ask string, claimedOK bool) (bool, error) {
	rawRound, ok := strings.CutPrefix(ask, decisionAskPrefix)
	if !ok || rawRound == "" || row.State.AskID != "" || row.SupervisionState != "needs_user" ||
		lifecycle == "closed" || lifecycle == "cancelled" {
		return false, nil
	}
	asked, err := time.Parse(time.RFC3339Nano, rawRound)
	if err != nil {
		return false, nil
	}
	var review struct {
		At            time.Time `json:"at"`
		Verdict       string    `json:"verdict"`
		RecheckAt     time.Time `json:"recheck_at"`
		RestateAt     time.Time `json:"restate_at"`
		OwnerResponse string    `json:"owner_response"`
		HoldReleased  bool      `json:"hold_released"`
	}
	if len(row.SupervisionReview) == 0 || string(row.SupervisionReview) == "null" {
		return false, nil
	}
	if err := json.Unmarshal(row.SupervisionReview, &review); err != nil {
		return false, err
	}
	if review.Verdict != "needs_user" || review.HoldReleased || !review.RecheckAt.IsZero() ||
		!review.RestateAt.IsZero() && review.OwnerResponse == "" || review.At.After(asked) {
		return false, nil
	}

	var raw []byte
	err = q.QueryRow(ctx, `SELECT `+settingmap.Entry("$1::text")+` FROM `+settingsTable+` WHERE key = 'assistant.acceptance'`, row.id).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) || len(raw) == 0 || string(raw) == "null" {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var a struct {
		AskedAt     time.Time `json:"asked_at"`
		AcceptedAt  time.Time `json:"accepted_at"`
		RecheckAt   time.Time `json:"recheck_at"`
		WithdrawnAt time.Time `json:"withdrawn_at"`
		Superseded  bool      `json:"superseded"`
		Conclusion  bool      `json:"conclusion"`
		Outcome     string    `json:"outcome"`
		OutsideID   string    `json:"outside_id"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return false, err
	}
	// Before delivery the card must be unanswered. The recommended option marks its in-flight claim accepted_at
	// before sending and clears it only when the send fails; the ledger commit after a successful send must accept
	// that same claimed round, not mistake it for an answer from another device.
	accepted := a.AcceptedAt.IsZero() || claimedOK && !a.AcceptedAt.IsZero()
	return a.AskedAt.Equal(asked) && accepted && a.RecheckAt.IsZero() && a.WithdrawnAt.IsZero() &&
		!a.Superseded && a.Conclusion && a.Outcome == "decide" && a.OutsideID == "", nil
}
