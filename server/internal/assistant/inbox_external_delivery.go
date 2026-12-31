package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func (h externalDispatch) Active(ctx context.Context, prior externalDelivery) bool {
	s := h.Service
	if prior.Target.Kind == w.ExternalTargetTodo {
		t, ok := s.todoNow(string(prior.Target.ID))
		return source.ExternalTodoActive(prior, t, ok)
	}
	d, ok := s.externalDirection(ctx, prior.Target)
	return source.ExternalDirectionActive(prior, d, ok)
}

// externalDirection is target's record while it is a current direction.
func (s *Service) externalDirection(ctx context.Context, target externalTarget) (directionowner.Direction, bool) {
	d, known, _ := s.directions().Snapshot(ctx, string(target.ID))
	return d, known && d.EndedAt == nil
}

func (h externalDispatch) SendOwner(ctx context.Context, work w.ExternalInboxWork, dest *externalDelivery, route w.ExternalDeliveryRoute, save func() error) error {
	s := h.Service
	if dest.AutoTodo && route == w.ExternalDeliverySupervisorFirst {
		// The proposed to-do does not exist yet. Its direction owns the review.
		dest.Target, dest.AutoTodo = dest.Scope, false
	}
	if dest.AutoTodo {
		if err := s.makeExternalTodo(ctx, work, *dest); err != nil {
			return err
		}
		return s.recordExternalDelivery(ctx, work, *dest, true, false)
	}

	if dest.Tried {
		// After an ambiguous result or a restart, only reconcile this recipient.
		// The durable reservation must not become a write to a different Agent.
		var transcript struct{ Items []proto.Item }
		err := s.call(ctx, dest.Machine, DeviceSessionItems,
			map[string]any{"session_id": dest.Session, "turns": 10, "lazy_images": true}, &transcript)
		seen := err == nil && slices.ContainsFunc(transcript.Items, func(item proto.Item) bool {
			return item.Role == "user" && (item.ClientMsgID == work.Key ||
				strings.Contains(item.Text, "<persona_inbox_event>"+work.Key+"</persona_inbox_event>"))
		})
		return s.recordExternalDelivery(ctx, work, *dest, true, !seen)
	}
	// A refused direct send falls back to a relay under the original binding.
	review := route == w.ExternalDeliverySupervisorFirst && dest.Method != "session"
	s.resolveExternalRecipient(ctx, work.Ref, dest, route)
	var turn string
	if review && dest.Method == "relay" && work.ManualTask == "" && !work.SharedCursor {
		var err error
		turn, err = s.registerExternalReview(ctx, work, *dest)
		if err != nil || turn == "" {
			return err
		}
	}
	if dest.Method == "feed" {
		if review && work.ManualTask == "" && !work.SharedCursor {
			if err := h.Classify(ctx, work, record.TierAction); err != nil {
				return err
			}
		}
		return s.recordExternalDelivery(ctx, work, *dest, true, false)
	}
	body, err := s.budgetExternalInboxEvent(ctx, dest.Machine, dest.Session, work.Key, "forwarded", work.ExternalInboxEvent)
	if err != nil {
		return err
	}
	if body == firstNonEmpty(work.Payload, work.Summary) {
		delivery := work.ExternalInboxEvent
		delivery.Summary = body
		body = taskapp.ExternalUpdateText(delivery)
	}
	text := prompts.RenderExternalInboxUpdate(prompts.ExternalInboxUpdate{Language: answerLanguage(s.hello(ctx).Locale),
		Event: work.Key, Summary: body, URL: work.URL, Item: string(work.InboxID), ProcessingTurn: turn})
	dest.Tried = true
	if err := save(); err != nil {
		dest.Tried = false
		return err
	}
	if dest.Method == "session" {
		err := s.call(ctx, dest.Machine, DeviceSessionSend, inboxcontext.ForwardParams(dest.Session, text, work.Key), nil)
		if err != nil && writeDelivered(err) == "none" {
			// A definite refusal permits a fallback within the same owning task.
			dest.Tried = false
			return h.SendOwner(ctx, work, dest, w.ExternalDeliverySupervisorFirst, save)
		}
		return s.recordExternalDelivery(ctx, work, *dest, true, err != nil && writeDelivered(err) != "yes")
	}
	// The existing durable relay can append to a live supervisor or queue
	// the update for it. It does not start a task in another direction.
	if _, err := s.queueRelayDurable(dest.Session, relayMsg{
		From: string(dest.Target.ID), FromTitle: i18n.T(s.lang(ctx), "assistant-conversations.inbox_notice_source"),
		Tool: noticeTool, Text: text,
		At: work.ReceivedAt, OnceID: "external-inbox-" + work.Key,
	}); err != nil {
		// The queue write may have committed before its answer was lost.
		return err
	}
	s.publish(ctx)
	if c, ok := s.session(ctx, dest.Machine, dest.Session); ok && c.ReadOnlyReason != "stopped" {
		s.drainRelays(dest.Machine, []proto.Session{c})
	}
	return s.recordExternalDelivery(ctx, work, *dest, true, false)
}

func (s *Service) resolveExternalRecipient(ctx context.Context, ref w.ExternalRef, dest *externalDelivery, route w.ExternalDeliveryRoute) {
	if dest.Target.Kind == w.ExternalTargetTodo {
		t, ok := s.todoNow(string(dest.Target.ID))
		if source.ExternalDirectAgentAllowed(ref, route, t, ok) {
			if r := s.resolveLatestBoundAgent(ctx, t, taskapp.LiveExternalAgent); r.found {
				dest.Method, dest.Machine, dest.Session = "session", r.session.MachineID, r.session.SessionID
				return
			}
		}
	}
	s.resolveExternalSupervisor(ctx, dest)
}

func (s *Service) resolveExternalSupervisor(ctx context.Context, dest *externalDelivery) {
	dest.Method, dest.Machine, dest.Session = "feed", "", ""
	here := s.settings(ctx)
	var (
		t              Todo
		todoFound      bool
		todoDirection  string
		supervisorLive bool
	)
	if dest.Target.Kind == w.ExternalTargetTodo {
		t, todoFound = s.todoNow(string(dest.Target.ID))
		if todoFound && source.ExternalTodoOpen(t) {
			if t.Supervision != nil && t.Supervision.Supervisor != "" {
				id := t.Supervision.Supervisor
				if c, ok := s.session(ctx, s.directionMachine(ctx, here, id), id); ok && c.Assistant {
					supervisorLive = true
				}
			}
			if id, _, found := s.directionForTodo(ctx, t); found {
				todoDirection = id
			}
		}
	}
	if dest.Target.Kind == w.ExternalTargetTodo && (!todoFound || !source.ExternalTodoOpen(t)) {
		return
	}
	directionID := dest.Target.ID
	if dest.Target.Kind == w.ExternalTargetTodo && todoFound {
		directionID = w.ExternalTargetID(t.DirectionID)
		if todoDirection != "" {
			directionID = w.ExternalTargetID(todoDirection)
		}
	}
	d, directionFound := directionowner.Direction{}, false
	if directionID != "" {
		d, directionFound = s.externalDirection(ctx, externalTarget{ID: directionID, Kind: w.ExternalTargetDirection})
	}
	facts := source.NewExternalRouteFacts(here.Main, t, todoFound, todoDirection, supervisorLive, d, directionFound)
	supervisor, proceed := source.ExternalSupervisorID(dest.Target, facts)
	if !proceed {
		return
	}
	if supervisor != "" {
		dest.Machine, dest.Session = s.directionMachine(ctx, here, supervisor), supervisor
		if dest.Machine != "" {
			dest.Method = "relay"
		}
	}
}

func (s *Service) recordExternalDelivery(ctx context.Context, work w.ExternalInboxWork, dest externalDelivery, owner, uncertain bool) error {
	id := string(dest.Target.ID)
	var t Todo
	main := ""
	leaderRef := false
	if dest.Target.Kind == w.ExternalTargetTodo {
		t, _ = s.todoNow(id)
		leaderRef = t.Origin != "" && s.isLeaderRef(t.Origin)
		if t.Origin == "" || leaderRef {
			main = s.settings(ctx).Main
		}
	}
	conversation := source.ExternalFeedConversation(dest.Target, t.Origin, leaderRef, main)
	text := taskapp.ExternalUpdateText(work.ExternalInboxEvent)
	if work.URL != "" {
		text += "\n" + work.URL
	}
	fields := map[string]string{"text": text, "from": routedFromAssistant, "inbox_item": string(work.InboxID)}
	if owner && uncertain {
		fields["text"] = i18n.T(s.lang(ctx), "assistant-tasks.route_in_doubt") + "\n\n" + text
	} else if dest.Method == "session" {
		fields["machine_id"], fields["session_id"] = dest.Machine, dest.Session
	}
	key := namedClientID("external inbox activity\n" + work.Key + "\n" + string(dest.Target.Kind) + "\n" + id)
	_, err := s.appendFeedOnce(ctx, key, conversation, feedRouted, id, fields)
	return err
}

func (s *Service) makeExternalTodo(ctx context.Context, work w.ExternalInboxWork, dest externalDelivery) error {
	id := string(dest.Target.ID)
	if st := s.todoDB(); st != nil {
		if reader, ok := st.(interface {
			GetTodo(context.Context, string) (*db.TodoRow, error)
		}); ok {
			row, err := reader.GetTodo(ctx, id)
			switch {
			case err == nil:
				_, _ = s.applyTodoRow(ctx, id, *row, nil)
				return nil
			case !errors.Is(err, db.ErrTodoNotFound):
				return err
			}
		}
	}
	if _, exists := s.todoNow(id); exists {
		return nil
	}
	d, directionOK := s.externalDirection(ctx, dest.Scope)
	title := source.ExternalTodoTitle(work, inboxTodoTitleMax)
	create, err := source.ExternalTodoCreate(directionOK, title != "")
	if err != nil || !create {
		return err
	}
	origin := source.ExternalTodoOrigin(d, dest.Scope)
	_, err = s.createTaskTodoAs(ctx, id, title, taskapp.ExternalUpdateText(work.ExternalInboxEvent), origin,
		"", d.Project, string(work.InboxID), "", string(dest.Scope.ID))
	return err
}

func (h externalDispatch) OfferTodo(ctx context.Context, work w.ExternalInboxWork) error {
	return h.inbox.sources.OfferTodo(ctx, work, source.ExternalTodoTitle(work, inboxTodoTitleMax), time.Now().UTC())
}

func (h externalDispatch) Classify(ctx context.Context, work w.ExternalInboxWork, tier string) error {
	return h.inbox.sources.Judge(ctx, work, tier)
}

func (s *Service) renderExternalUpdate(ctx context.Context, work w.ExternalInboxEvent) string {
	return s.renderExternalUpdateBody(ctx, work, taskapp.ExternalUpdateText(work))
}

func (s *Service) renderExternalUpdateBody(ctx context.Context, work w.ExternalInboxEvent, body string) string {
	return prompts.RenderExternalInboxUpdate(prompts.ExternalInboxUpdate{Language: answerLanguage(s.hello(ctx).Locale),
		Event: work.Key, Summary: body, URL: work.URL})
}

func (s *Service) budgetExternalInboxEvent(ctx context.Context, machine, session, key, status string, work w.ExternalInboxEvent) (string, error) {
	return s.budgetSystemEvent(ctx, machine, session, externalInboxSystemEvent(key, status, work))
}

func externalInboxSystemEvent(key, status string, work w.ExternalInboxEvent) systemEvent {
	return systemEvent{
		budget: eventExternalBytes, key: key, title: work.Title, source: string(work.Ref.Provider), status: status,
		link: work.URL, payload: firstNonEmpty(work.Payload, work.Summary),
	}
}

type InboxExternalReview = w.InboxExternalReview

// Persist the grant before queuing the relay. A retry cannot extend its deadline.
func (s *Service) registerExternalReview(ctx context.Context, work w.ExternalInboxWork, dest externalDelivery) (string, error) {
	return s.inbox.sources.RegisterReview(ctx, work, w.SessionRef{MachineID: dest.Machine, SessionID: dest.Session}, time.Now().UTC())
}

func (s *Service) expireExternalReviews(ctx context.Context, now time.Time) error {
	return s.inbox.sources.ExpireReviews(ctx, now)
}

// Recheck after any policy or task lookup that released the book lock.
func authorizeExternalReview(ctx context.Context, it *record.InboxItem, session string, in assist.SuggestIn, now time.Time) error {
	if !it.Open() || it.ExternalRouteOf != it.Last || !it.ReviewPending() ||
		!inboxreconcile.MatchesReview(it.ExternalReview, it.ExternalAsked, it.Last, it.ExternalReviewGen, now) {
		return errStaleInboxTurn
	}
	if err := inboxreconcile.CheckReviewDecision(it.ExternalReview, toolCallerMachine(ctx), session, in.ProcessingTurn, in.Kind == SuggestConclusion && !in.Handback,
		in.Summary, in.Recap, in.Note, it.Urgent, it.OwnerOK(), in.Outcome == "done" || it.Kind == "dm" || record.ItemOffers(it).CanReply == w.InboxOfferedTrue); err != nil {
		return errSuggestion{err.Error()}
	}
	return nil
}
