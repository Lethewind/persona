package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/notifylog"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	// pushDeliveryFailedTool marks the manager's follow-up note sent to wake a conversation after a notify_user
	// push finishes with zero accepted devices. Refused in turn, it leaves delivery without emitting another push.
	pushDeliveryFailedTool = "push_delivery_failed"
	// maxFeishuFallbackBodyRunes bounds the body summary included in a P0 Feishu bot fallback DM.
	maxFeishuFallbackBodyRunes = 400
	// maxFollowupBodyExcerptRunes bounds the notification excerpt included in a conversation follow-up note.
	maxFollowupBodyExcerptRunes = 160
)

func (s *Service) deliveryFollowupTurnSent(session string) func() {
	return s.notifs.followups.MarkTurnSent(session, time.Now().UTC())
}
func (s *Service) deliveryFollowupTurnStarted(session string, newTurn bool) {
	s.notifs.followups.TurnStarted(session, newTurn)
}
func (s *Service) clearDeliveryFollowupTurn(session string) { s.notifs.followups.ClearTurn(session) }
func (s *Service) inDeliveryFollowupTurn(session string) bool {
	return s.notifs.followups.InTurn(session, time.Now().UTC())
}
func (s *Service) markNotificationFeishuCopied(notifID string) {
	s.notifs.followups.MarkFeishuCopied(notifID, time.Now().UTC())
}
func (s *Service) notificationFeishuCopied(notifID string) bool {
	return s.notifs.followups.FeishuCopied(notifID, time.Now().UTC())
}

func (s *Service) pushDeliveryFailedAsync(ctx context.Context, ev PushDeliveryFailed) {
	s.notifs.deliveryWG.Add(1)
	go func() {
		defer s.notifs.deliveryWG.Done()
		s.notifyLog().PushDeliveryFailed(ctx, ev)
	}()
}

func (s *Service) dispatchDeliveryFailureFollowupAsync(ctx context.Context, id assistantwire.NotificationID) {
	if id == "" {
		return
	}
	s.notifs.deliveryWG.Add(1)
	go func() {
		defer s.notifs.deliveryWG.Done()
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		s.processNotificationDeliveryFailure(wctx, id)
	}()
}

// waitPushDeliveryFailed waits for any in-flight asynchronous push.delivery_failed handlers (tests).
func (s *Service) waitPushDeliveryFailed() {
	s.notifs.deliveryWG.Wait()
}

// processNotificationDeliveryFailure executes the owner-decided post-failure actions for notification id:
//  1. For P0 pushes, attempt one Feishu bot private DM via the already-configured Feishu bot (no duplicate sends)
//     and record the fallback result on the durable notification record.
//  2. For notify_user notifications originating in a conversation, unless P0 Feishu fallback already reached the owner
//     or this notification was sent in a follow-up-woken turn, post a localized follow-up note and wake the
//     conversation at most once.
func (s *Service) processNotificationDeliveryFailure(ctx context.Context, id assistantwire.NotificationID) {
	if id == "" {
		return
	}
	now := time.Now().UTC()

	// Step 1: P0 Feishu bot DM fallback (at most once per notification).
	var (
		doFallback bool
		fbRec      assistantwire.NotificationRecord
		fbKey      string
	)
	s.notifs.mu.Lock()
	if err := s.notifyLog().LoadLocked(ctx); err != nil {
		s.notifs.mu.Unlock()
		s.logf("assistant: load notifications for delivery follow-up: %v", err)
		return
	}
	idx := slices.IndexFunc(s.notifs.items, func(x assistantwire.NotificationRecord) bool { return x.ID == id })
	if idx < 0 {
		s.notifs.mu.Unlock()
		return
	}
	rec := s.notifs.items[idx]
	if rec.DeliveryFailed && rec.PushLevel == assistantwire.LevelP0 && rec.FallbackStatus == "" {
		key := notifylog.P0FallbackKey(rec.ID, rec.PushID)
		if s.notifs.followups.ClaimP0Fallback(key, now) {
			doFallback = true
			fbRec = rec
			fbKey = key
		}
	}
	s.notifs.mu.Unlock()

	if doFallback {
		status, fbReason := s.runP0FeishuFallback(ctx, fbRec, fbKey)
		s.notifs.mu.Lock()
		if err := s.notifyLog().LoadLocked(ctx); err == nil {
			if i := slices.IndexFunc(s.notifs.items, func(x assistantwire.NotificationRecord) bool { return x.ID == id }); i >= 0 {
				s.notifs.items[i].FallbackChannel = channel.Feishu
				s.notifs.items[i].FallbackStatus = status
				s.notifs.items[i].FallbackReason = fbReason
				if err := s.notifyLog().SaveLocked(ctx, time.Now().UTC()); err != nil {
					s.logf("assistant: save notifications after P0 Feishu fallback: %v", err)
				}
			}
		}
		s.notifs.mu.Unlock()
		s.broadcastEvent(ctx, assistantwire.NotificationsChangedEvent{Type: assistantwire.EventNotificationsChanged})
	}

	// Step 2: Originating conversation follow-up note & wake once (with loop prevention).
	var (
		doFollowup bool
		wakeRec    assistantwire.NotificationRecord
	)
	s.notifs.mu.Lock()
	if err := s.notifyLog().LoadLocked(ctx); err != nil {
		s.notifs.mu.Unlock()
		return
	}
	idx = slices.IndexFunc(s.notifs.items, func(x assistantwire.NotificationRecord) bool { return x.ID == id })
	if idx >= 0 {
		r := &s.notifs.items[idx]
		eligible := r.DeliveryFailed &&
			r.Kind == assistantwire.NotificationKindNotifyUser &&
			r.SessionID != "" &&
			!r.DeliveryFollowupSent &&
			!r.DeliverySuppressWake &&
			r.FallbackStatus != assistantwire.PushFallbackSent
		if eligible {
			r.DeliveryFollowupSent = true
			wakeRec = *r
			doFollowup = true
			if err := s.notifyLog().SaveLocked(ctx, time.Now().UTC()); err != nil {
				s.logf("assistant: save notifications before delivery follow-up: %v", err)
			}
		}
	}
	s.notifs.mu.Unlock()

	if !doFollowup {
		return
	}
	s.broadcastEvent(ctx, assistantwire.NotificationsChangedEvent{Type: assistantwire.EventNotificationsChanged})

	text := prompts.RenderPushDeliveryFailed(prompts.PushDeliveryFailed{
		Language:       answerLanguage(s.hello(ctx).Locale),
		NotificationID: string(wakeRec.ID),
		Title:          strings.TrimSpace(wakeRec.Title),
		BodyExcerpt:    clip(oneLine(wakeRec.Body), maxFollowupBodyExcerptRunes),
		Outcome:        string(wakeRec.DeliveryOutcome),
		Reason:         strings.TrimSpace(wakeRec.DeliveryReason),
		FallbackFailed: wakeRec.FallbackStatus == assistantwire.PushFallbackFailed,
		FallbackReason: strings.TrimSpace(wakeRec.FallbackReason),
	})
	s.relayOrQueueOn(ctx, string(wakeRec.MachineID), string(wakeRec.SessionID), relayMsg{
		From:      string(wakeRec.ID),
		FromTitle: "Persona",
		Tool:      pushDeliveryFailedTool,
		Text:      text,
		OnceID:    "pushfail:" + string(wakeRec.ID),
		At:        time.Now().UTC(),
	})
}

func (s *Service) runP0FeishuFallback(ctx context.Context, rec assistantwire.NotificationRecord, key string) (assistantwire.PushFallbackStatus, string) {
	if s.notificationFeishuCopied(string(rec.ID)) {
		s.logf("assistant: P0 Feishu fallback skipped duplicate send for %s (already copied to Feishu)", rec.ID)
		return assistantwire.PushFallbackSent, ""
	}
	if s.larkAbsent() {
		return assistantwire.PushFallbackNotConfigured, ""
	}
	st, err := s.chat().Status(ctx)
	if err != nil {
		if errors.Is(err, larkhost.ErrNoChannel) || answered(err) {
			return assistantwire.PushFallbackNotConfigured, ""
		}
		reason := clip(oneLine(err.Error()), notifylog.MaxBodyRunes)
		s.logf("assistant: P0 Feishu fallback status failed (%s): %v", rec.ID, err)
		return assistantwire.PushFallbackFailed, reason
	}
	if !st.Ready || strings.TrimSpace(st.Owner) == "" {
		return assistantwire.PushFallbackNotConfigured, ""
	}
	card, fallback := s.p0FeishuFallbackCard(ctx, rec)
	postCtx := feishuSendAs(ctx, "push_fallback", string(rec.MachineID), string(rec.SessionID))
	if _, err := s.chat().Post(postCtx, larkhost.Target{}, "", card, fallback, key); err != nil {
		reason := clip(oneLine(err.Error()), notifylog.MaxBodyRunes)
		s.logf("assistant: P0 Feishu fallback post failed (%s): %v", rec.ID, err)
		return assistantwire.PushFallbackFailed, reason
	}
	return assistantwire.PushFallbackSent, ""
}

func (s *Service) p0FeishuFallbackCard(ctx context.Context, rec assistantwire.NotificationRecord) (*botcard.Card, string) {
	l := s.botLang(ctx)
	title := clip(strings.TrimSpace(rec.Title), notifylog.MaxTitleRunes)
	if title == "" {
		title = i18n.T(l, "assistant-notify.feishu_fallback_tag")
	}
	bodySummary := clip(strings.TrimSpace(rec.Body), maxFeishuFallbackBodyRunes)
	note := i18n.T(l, "assistant-notify.feishu_fallback_note")
	if reason := strings.TrimSpace(rec.DeliveryReason); reason != "" {
		note = i18n.T(l, "assistant-notify.feishu_fallback_note_reason", i18n.Args{"reason": reason})
	}
	card := botcard.NewCard(title, botcard.Red, title).
		Tag(i18n.T(l, "assistant-notify.feishu_fallback_tag"), botcard.Red)
	if bodySummary != "" {
		card.Markdown(botcard.CardMarkdown(bodySummary))
	}
	card.Meta(botcard.EscapeMarkdown(note))
	if rec.SessionID != "" {
		if btn := s.openButton(ctx, string(rec.MachineID), string(rec.SessionID)); btn != nil {
			card.Buttons(btn)
		}
	}
	parts := []string{title}
	if bodySummary != "" {
		parts = append(parts, bodySummary)
	}
	parts = append(parts, note)
	return card, strings.Join(parts, "\n\n")
}
