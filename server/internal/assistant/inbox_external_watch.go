package assistant

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/notifylog"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type externalWatchWakeMark struct {
	machine     string
	watchID     w.ExternalWatchID
	at          time.Time
	triggeredAt time.Time
}

func (s *Service) noteExternalWatchWake(machine, session string, watchID w.ExternalWatchID, at, triggeredAt time.Time) {
	if session == "" || watchID == "" {
		return
	}
	at = cmp.Or(at, time.Now().UTC())
	triggeredAt = cmp.Or(triggeredAt, at)
	s.inbox.watchWakes.Store(session, externalWatchWakeMark{machine: machine, watchID: watchID, at: at.UTC(), triggeredAt: triggeredAt.UTC()})
}

func (s *Service) clearExternalWatchWake(session string) {
	if session != "" {
		s.inbox.watchWakes.Delete(session)
	}
}

func (s *Service) activeExternalWatchWake(machine, session string, now time.Time) (externalWatchWakeMark, bool) {
	if session == "" {
		return externalWatchWakeMark{}, false
	}
	raw, ok := s.inbox.watchWakes.Load(session)
	if !ok {
		return externalWatchWakeMark{}, false
	}
	mark := raw.(externalWatchWakeMark)
	if !inboxread.WakeLive(mark.machine, mark.watchID, mark.at, machine, now, reportLead, schedule.RunWatchTimeout) {
		return externalWatchWakeMark{}, false
	}
	return mark, true
}

// ownerSubscribedExternalWatch reports whether (machine, session) is currently executing an
// owner-created external watch wake. An OriginTask alone is only historical provenance: the watch
// must be an active standing rule or the exact completed one-shot occurrence with a live wake.
func (s *Service) ownerSubscribedExternalWatch(ctx context.Context, machine, session string, now time.Time) bool {
	if session == "" {
		return false
	}
	store, ok := s.store().(externalWatchStore)
	if !ok {
		return false
	}
	mark, ok := s.activeExternalWatchWake(machine, session, now)
	if !ok {
		return false
	}
	watch, exists, err := store.ExternalWatch(ctx, mark.watchID)
	return err == nil && inboxread.OwnerSubscribed(watch, exists, mark.watchID, mark.triggeredAt)
}

func (s *Service) deliverExternalWatches(ctx context.Context, store externalInboxStore, now time.Time, work w.ExternalInboxWork, watches []w.ExternalWatch) error {
	var failures []error
	for _, watch := range watches {
		if ok, err := s.schedule().CheckExternalWatchWithReceipt(ctx, watch, work.Key, store.HasExternalWatchHit); err != nil || !ok {
			failures = append(failures, err)
			continue
		}
		claimedWatch, claimed, err := store.ClaimExternalWatchHit(ctx, watch.ID, work.Key, now)
		if err != nil || !claimed {
			failures = append(failures, err)
			continue
		}
		s.broadcastWatchesChanged(ctx)
		s.externalSources().AcknowledgeWatchMatch(ctx, claimedWatch, work, now)
		var deliverErr error
		switch claimedWatch.OnMatch {
		case w.ExternalWatchActionNotify:
			deliverErr = s.deliverExternalWatchNotify(ctx, claimedWatch, work, now)
		case w.ExternalWatchActionWake:
			deliverErr = s.deliverExternalWatchWake(ctx, claimedWatch, work, now)
		}
		if deliverErr != nil {
			failures = append(failures, deliverErr)
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			releaseErr := store.ReleaseExternalWatchHit(releaseCtx, claimedWatch.ID, work.Key, now)
			if releaseErr == nil {
				s.broadcastWatchesChanged(releaseCtx)
			}
			cancel()
			if releaseErr != nil {
				failures = append(failures, releaseErr)
			}
		}
	}
	return errors.Join(failures...)
}

func (s *Service) deliverExternalWatchNotify(ctx context.Context, watch w.ExternalWatch, work w.ExternalInboxWork, now time.Time) error {
	l := s.lang(ctx)
	source := inboxview.WatchSourceLabel(l, work.Ref)
	sender := inboxview.WatchSender(work.Senders)
	title := inboxview.WatchNotifyTitle(watch.Title, work.Title, source, notifylog.MaxTitleRunes)
	body := inboxview.WatchNotifyBody(l, sender, work.Title, work.Summary, work.URL, notifylog.MaxBodyRunes)

	machineID := string(watch.MachineID)
	sessionID := string(watch.SessionID)
	if watch.Space != "" && s.exitPolicy(ctx, title+"\n"+body, sessionID, watch.Space).Redacts() {
		title, body = s.redactedNotice(ctx, l, watch.Space)
	}

	notifID := "ntf_watch_" + namedClientID(string(watch.ID) + "\n" + work.Key)[:16]
	notif := Notification{
		ID:         notifID,
		Subtitle:   source,
		Title:      title,
		Body:       body,
		DeviceID:   machineID,
		SessionID:  sessionID,
		Level:      w.LevelP0,
		GateClass:  w.PushGateSubscribed,
		RelatedKey: "external-watch:" + string(watch.ID) + ":" + work.Key,
		Track:      watch.Space,
	}
	res, err := s.pushResult(withCard(ctx, cardExternalWatch), notif)
	if err != nil {
		return err
	}
	s.recordNotification(ctx, notificationEntry{
		id:         notifID,
		kind:       w.NotificationKindNotifyUser,
		source:     cardExternalWatch,
		title:      title,
		body:       body,
		at:         now,
		machineID:  machineID,
		sessionID:  sessionID,
		space:      watch.Space,
		held:       res.Held,
		heldReason: res.Reason,
	})
	return nil
}

func (s *Service) deliverExternalWatchWake(ctx context.Context, watch w.ExternalWatch, work w.ExternalInboxWork, now time.Time) error {
	message, msgSource := inboxview.WatchWakeMessage(s.lang(ctx), answerLanguage(s.hello(ctx).Locale), watch, work)
	machine := string(watch.MachineID)
	if machine == "" {
		machine = s.settings(ctx).MachineID
	}
	key := namedClientID("external watch wake\n" + string(watch.ID) + "\n" + work.Key)
	if !watch.NewConversation && watch.SessionID != "" {
		summary, err := s.budgetExternalInboxEvent(ctx, machine, string(watch.SessionID), key, "watch matched", work.ExternalInboxEvent)
		if err != nil {
			return err
		}
		delivery := message
		delivery.Summary = summary
		params := map[string]any{
			"session_id":    string(watch.SessionID),
			"text":          prompts.MessageSourceText(prompts.RenderExternalWatchWake(delivery), msgSource),
			"resume_only":   true,
			"client_msg_id": key,
		}
		err = safetyrefusal.ErrWaits
		if !s.refusalStops(ctx, machine, string(watch.SessionID)) {
			s.noteExternalWatchWake(machine, string(watch.SessionID), watch.ID, now, watch.LastTriggeredAt)
			err = s.call(safetyrefusal.Automatic(ctx), machine, DeviceAssistantSend, params, nil)
		}
		switch {
		case err == nil:
			return nil
		case errors.Is(err, safetyrefusal.ErrWaits):
			s.clearExternalWatchWake(string(watch.SessionID))
			if s.queueRelay(string(watch.SessionID), relayMsg{From: string(watch.ID), FromTitle: firstNonEmpty(watch.Title, work.Title), Tool: noticeTool, Text: prompts.RenderExternalWatchWake(delivery),
				At: now.UTC(), ContentTaint: &proto.ContentTaint{SourceClass: proto.TaintSourceInbox}}) == 0 {
				return errors.New("the watch's message could not be queued")
			}
			s.publish(ctx)
			return nil
		case !schedule.TaskSourceDefinitelyUnsent(err, string(watch.SessionID)):
			if (errors.Is(err, rpc.ErrNotSent) || buswire.NotDispatched(err)) && !sendUnknown(err) {
				s.clearExternalWatchWake(string(watch.SessionID))
				return err
			}
			// Ambiguous delivery after the hit was durably claimed: do not risk opening a duplicate conversation.
			s.logf("inbox: external watch %s wake into %s uncertain: %v", watch.ID, short(string(watch.SessionID)), err)
			return nil
		}
		s.clearExternalWatchWake(string(watch.SessionID))
		s.logf("inbox: external watch %s originating chat %s unavailable (%v); opening a new conversation", watch.ID, short(string(watch.SessionID)), err)
	}
	sess, err := s.startSystemEvent(ctx, machine, externalInboxSystemEvent(key, "watch matched", work.ExternalInboxEvent),
		func(machine, body string) (proto.Session, error) {
			delivery := message
			delivery.Summary = body
			return s.startConversation(ctx, startParams{
				Text:      prompts.RenderExternalWatchWake(delivery),
				Source:    msgSource,
				Origin:    OriginTask,
				OriginRef: string(watch.ID),
				MachineID: machine,
				Space:     watch.Space,
				Visitor:   watch.CreatorVisitor,
				DMVisitor: watch.CreatorDMVisitor,
			})
		})
	if sess.SessionID != "" {
		s.noteExternalWatchWake(cmp.Or(sess.MachineID, machine), sess.SessionID, watch.ID, now, watch.LastTriggeredAt)
	}
	if err != nil {
		if sess.SessionID != "" || startResultUnknown(err) || sendUnknown(err) {
			// Ambiguous start after the hit was durably claimed: the node may already have created
			// the conversation, so keep the hit claimed rather than risking a duplicate wake.
			s.logf("inbox: external watch %s new conversation start uncertain: %v", watch.ID, err)
			return nil
		}
		return err
	}
	if sess.SessionID != "" {
		if label := firstNonEmpty(watch.Title, work.Title); label != "" {
			s.titleFixed(sess.MachineID, sess.SessionID, now, titleTask, label)
		}
	}
	return nil
}
