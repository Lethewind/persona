package fleetstate

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// InteractionSnapshot is the immutable, lock-free fact set for one interaction at
// the moment its completion is decided. The root fleet owns the live pending
// map and its locks; it builds a snapshot under fleet.mu and never hands the
// live *pending across the boundary. A snapshot is a value: its maps are owned
// copies, so mutating the source pending (or a map it shared) after capture
// cannot change the transition computed from the snapshot.
//
// The identity fields name the exact occurrence being completed. The same
// interaction ID can be admitted more than once (a runtime reuses an ID, or a
// hook card is replaced after its terminal dialog); two snapshots with the same
// ID but different CreatedAt are different occurrences and must not be merged.
// The stateful guard that removes only the exact held pointer stays in the
// assistant root; this type only freezes the facts the pure transition reads.
//
// Fields stay unexported and are built through NewInteractionSnapshot so the
// package adds no exported-field record; consumers read the projected result.
type InteractionSnapshot struct {
	id        string
	machineID string
	sessionID string
	createdAt time.Time

	kind       string
	toolName   string
	noHandBack bool

	expired        bool
	claimed        bool
	hasLocal       bool
	answeredBy     string
	answeredReason string
	answers        map[string]string

	// deliveryCode is AnswerDelivery.Code() frozen at capture; the queued ->
	// gone correction is applied by Complete.
	deliveryCode string
}

// InteractionFinish is the completion-specific state of one pending card. Build
// it with NewInteractionFinish while fleet.mu is held. Answers is copied by
// NewInteractionSnapshot; the caller keeps ownership of its own map.
type InteractionFinish struct {
	expired        bool
	claimed        bool
	hasLocal       bool
	answeredBy     string
	answeredReason string
	answers        map[string]string
	deliveryCode   string
}

// NewInteractionFinish freezes the completion flags and answer provenance of
// one pending entry. The three booleans are, in order: expired (ended by its
// deadline unanswered), claimed (an answer was taken for the hook waiter), and
// hasLocal (a manager-local resolver acts on the answer).
func NewInteractionFinish(expired, claimed, hasLocal bool, answeredBy, answeredReason string, answers map[string]string, deliveryCode string) InteractionFinish {
	return InteractionFinish{
		expired:        expired,
		claimed:        claimed,
		hasLocal:       hasLocal,
		answeredBy:     answeredBy,
		answeredReason: answeredReason,
		answers:        answers,
		deliveryCode:   deliveryCode,
	}
}

// NewInteractionSnapshot freezes one interaction's identity and the completion
// facts read from its pending entry. The Answers map is defensively copied so
// the snapshot is isolated from later mutations of the source.
func NewInteractionSnapshot(ix proto.Interaction, finish InteractionFinish) InteractionSnapshot {
	snap := InteractionSnapshot{
		id:             ix.ID,
		machineID:      ix.MachineID,
		sessionID:      ix.SessionID,
		createdAt:      ix.CreatedAt,
		kind:           ix.Kind,
		toolName:       ix.ToolName,
		noHandBack:     ix.NoHandBack,
		expired:        finish.expired,
		claimed:        finish.claimed,
		hasLocal:       finish.hasLocal,
		answeredBy:     finish.answeredBy,
		answeredReason: finish.answeredReason,
		deliveryCode:   finish.deliveryCode,
	}
	if len(finish.answers) > 0 {
		snap.answers = make(map[string]string, len(finish.answers))
		for key, value := range finish.answers {
			snap.answers[key] = value
		}
	}
	return snap
}

// ID reports the interaction ID of the frozen occurrence.
func (s InteractionSnapshot) ID() string { return s.id }

// CreatedAt reports the occurrence timestamp; it distinguishes same-ID
// occurrences and is carried into the resolved event.
func (s InteractionSnapshot) CreatedAt() time.Time { return s.createdAt }

// InteractionCompletion is the pure result of completing one frozen
// occurrence. It carries every decision the lock-free finish path needs: the
// resolved wire event, the optional dismiss resolution for an expired ask_user
// question, and whether the screen must be resynced after hook expiry. The root
// still performs task-plan escalation and all notifications/IO as side effects
// outside the fleet lock.
type InteractionCompletion struct {
	resolved     assistantwire.FleetResolved
	dismiss      *proto.Resolution
	resyncScreen bool

	// Terminal flags frozen for the owner-question bookkeeping; they never
	// re-read the live pending entry.
	claimed    bool
	expired    bool
	answeredBy string
}

// Resolved is the fleet_resolved wire event for this completion.
func (c InteractionCompletion) Resolved() assistantwire.FleetResolved { return c.resolved }

// Dismiss is the optional resolution used to turn an expired ask_user question
// into a to-do; nil when the completion does not dismiss the card. The returned
// pointer is freshly allocated per Complete and is safe for the root to refine
// (for example to the in-chat reason) before broadcasting.
func (c InteractionCompletion) Dismiss() *proto.Resolution { return c.dismiss }

// ResyncScreen reports whether hook expiry needs the screen resynced.
func (c InteractionCompletion) ResyncScreen() bool { return c.resyncScreen }

// Claimed reports whether an answer was claimed for the hook waiter.
func (c InteractionCompletion) Claimed() bool { return c.claimed }

// Expired reports whether the completion ended by expiry.
func (c InteractionCompletion) Expired() bool { return c.expired }

// AnsweredBy reports who resolved the occurrence.
func (c InteractionCompletion) AnsweredBy() string { return c.answeredBy }

// Complete applies the single event's pure completion transition to the
// snapshot. It is deterministic and has no IO, clock or lock access, so it can
// be exercised directly under -race. Calling it repeatedly on the same snapshot
// returns equal results; completion is idempotent at the projection boundary.
func (s InteractionSnapshot) Complete() InteractionCompletion {
	done := assistantwire.FleetResolved{
		ID:             assistantwire.FleetResolvedID(s.id),
		CreatedAt:      s.createdAt,
		AnsweredBy:     s.answeredBy,
		AnswerDelivery: s.deliveryCode,
	}
	// A queued answer whose card is finishing is reported as gone rather than
	// still queued: the delivery did not land before the interaction ended.
	if done.AnswerDelivery == proto.AnswerQueued {
		done.AnswerDelivery = proto.CodexAnswerGone
	}
	if done.AnsweredBy != "" {
		done.Reason = s.answeredReason
		if len(s.answers) > 0 {
			// Hand the event its own map so a caller mutating the resolved event
			// cannot reach back into the immutable snapshot.
			done.Answers = make(map[string]string, len(s.answers))
			for key, value := range s.answers {
				done.Answers[key] = value
			}
		}
	}

	var dismiss *proto.Resolution
	if s.expired && s.toolName == "ask_user" {
		// The assistant's question becomes a to-do (ask_todo.go): its card says so.
		dismiss = &proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}
	}

	// A hook permission/question that expired without a local resolver and that
	// still hands the session back needs the screen resynced after expiry.
	resyncScreen := s.expired && !s.hasLocal && !s.noHandBack &&
		(s.kind == proto.IxPermission || s.kind == proto.IxQuestion && s.toolName == "AskUserQuestion")

	return InteractionCompletion{
		resolved:     done,
		dismiss:      dismiss,
		resyncScreen: resyncScreen,
		claimed:      s.claimed,
		expired:      s.expired,
		answeredBy:   s.answeredBy,
	}
}
