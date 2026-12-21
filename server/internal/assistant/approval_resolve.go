package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/proto"
)

// The resolve/terminal orchestration moved to approvaldurable/resolve_flow.go
// (#34788). The Service methods below stay as thin delegates so the many root
// callers and white-box tests keep their names and signatures; the port adapter
// is resolvePort in approvaldurable_wire.go.

// resolvePreparedAnswer claims once, rechecks and applies through the retained
// owner operation, then records the honest terminal outcome. In particular it
// never treats clarification, a proxy answer or a remembered grant as Allow.
func (s *Service) resolvePreparedAnswer(ctx context.Context, p *pending, r proto.Resolution, remember bool, authorization *standingResolution) error {
	return s.resolvePreparedAnswerAt(ctx, p, r, remember, authorization, nil)
}

func (s *Service) resolvePreparedAnswerAt(ctx context.Context, p *pending, r proto.Resolution, remember bool, authorization *standingResolution, expected *interactionExpectation) error {
	return resolveFlow.ResolvePreparedAnswerAt(resolvePortFor(s), ctx, p, r, remember, authorization != nil, expected.matches)
}

func preparedSourceFacts(p *pending) string {
	if p == nil {
		return ""
	}
	return approvaldurable.SourceFacts(p.prepared)
}

// endPreparedByID routes a lifecycle ending through the prepared card's one
// terminal boundary. False means the card is not prepared and keeps its old path.
func (s *Service) endPreparedByID(id, status, text string) bool {
	return s.endPreparedByIDWithBy(id, status, text, "")
}

func (s *Service) endPreparedByIDWithBy(id, status, text, by string) bool {
	s.fleet.mu.Lock()
	p := s.fleet.interactions[id]
	prepared := p != nil && p.prepared != nil
	s.fleet.mu.Unlock()
	if !prepared {
		return false
	}
	s.endPreparedIfBy(p, status, "", text, nil, by)
	return true
}

// endPrepared is expiry/cancellation outside resolve. It loses to a final claim
// already made, and reports the terminal result only if the card had clarified.
// The result reports whether this call actually won and finished the card.
func (s *Service) endPrepared(p *pending, status, text string) bool {
	return s.endPreparedIf(p, status, text, nil)
}

// endPreparedIf arbitrates with an in-flight question and rechecks guard after
// that attempt finishes. A stale decision/pause timer therefore cannot end a
// card whose state changed while its callback was waiting.
func (s *Service) endPreparedIf(p *pending, status, text string, guard func(*approvaldurable.Prepared) bool) bool {
	return s.endPreparedIfBy(p, status, "", text, guard, "")
}

// endPreparedIfBy is the terminal claim boundary. reason is the synthetic
// Dismiss.Reason (e.g. caller_gone) that drives the structured HTTP 410 receipt;
// an empty reason keeps the ordinary outcome metadata.
func (s *Service) endPreparedIfBy(p *pending, status, reason, text string, guard func(*approvaldurable.Prepared) bool, by string) bool {
	return resolveFlow.EndPreparedIfBy(resolvePortFor(s), p, status, reason, text, guard, by)
}

// finishPrepared publishes one terminal state and hands the original caller its
// result if it is still waiting. The durable result journal is updated before
// the card disappears, so a restart cannot silently lose the outcome.
func (s *Service) finishPrepared(p *pending, status string) error {
	return resolveFlow.FinishPrepared(resolvePortFor(s), p, status)
}

// notifyInteractionEnded fans one terminal resolution out to the channels, the
// card burst tracker and the soon-to-resolve interaction projection (#35658
// consolidation). The durable FinishPrepared port makes the same three calls;
// this root helper also serves the non-live withdrawal callback path.
func (s *Service) notifyInteractionEnded(ix proto.Interaction, r proto.Resolution, status string) {
	s.channelsEnded(ix, &r)
	s.cardBurstTracker().OnResolved(s.cardBurstScope(context.Background(), ix), ix, r, status)
	s.interactionResolvedSoon(context.Background(), InteractionResolved{Interaction: ix, Resolution: r, Status: status})
}
