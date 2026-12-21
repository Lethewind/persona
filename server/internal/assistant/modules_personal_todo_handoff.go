package assistant

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

func (p personalTodoPort) handoffItem(ctx context.Context, id modapi.PersonalTodoID) (modapi.PersonalTodo, error) {
	item, err := p.getItem(ctx, id)
	if err == nil && item.ScheduleOnly {
		err = modapi.ErrPersonalTodoConflict
	}
	return item, err
}

func (p personalTodoPort) HandoffOffers(ctx context.Context, id modapi.PersonalTodoID, allConversations bool) (modapi.PersonalTodoHandoffOffers, error) {
	if _, err := p.handoffItem(ctx, id); err != nil {
		return modapi.PersonalTodoHandoffOffers{}, err
	}
	cfg := p.s.settings(ctx)
	h, _ := p.s.collectHandoffTargets(ctx, cfg, nil, false)
	offers := h.Targets(allConversations)
	lang := i18n.From(ctx).Or(p.s.lang(ctx))
	offers.Presets = []assistantwire.InboxHandoffPreset{
		{ID: assistantwire.InboxHandoffPresetIDHandle,
			Title: i18n.T(lang, "assistant-personal_todo_handoff.plan_title"),
			Ask:   i18n.T(lang, "assistant-personal_todo_handoff.plan_ask")},
		{ID: assistantwire.InboxHandoffPresetIDBackground,
			Title: i18n.T(lang, "assistant-personal_todo_handoff.research_title"),
			Ask:   i18n.T(lang, "assistant-personal_todo_handoff.research_ask")},
	}
	out := modapi.PersonalTodoHandoffOffers{InboxHandoffOffers: offers}
	if main := mainHandoffTarget(cfg); main != (SessionRef{}) {
		out.Main = &main
	}
	return out, nil
}

func (p personalTodoPort) Handoff(ctx context.Context, id modapi.PersonalTodoID, in modapi.PersonalTodoHandoffRequest) (modapi.PersonalTodoHandoffResult, error) {
	text, to, op, err := personalTodoHandoffInput(id, in)
	if err != nil {
		return modapi.PersonalTodoHandoffResult{}, err
	}
	item, err := p.handoffItem(ctx, id)
	if err != nil {
		return modapi.PersonalTodoHandoffResult{}, err
	}
	store, ok := p.s.store().(personalTodoStore)
	if !ok {
		return modapi.PersonalTodoHandoffResult{}, modapi.ErrPersonalTodoUnavailable
	}

	// Only the runner delivers. Waiting requests and later retries return the same destination.
	ran := false
	result, err, _ := p.s.personalHandoffs.Do(op, func() (any, error) {
		ran = true
		return p.deliverHandoff(ctx, store, item, text, to, op)
	})
	if err != nil {
		return modapi.PersonalTodoHandoffResult{}, personalTodoError(err)
	}
	out := result.(modapi.PersonalTodoHandoffResult)
	out.Reused = out.Reused || !ran
	out.Item, err = p.Get(ctx, id)
	return out, err
}

func personalTodoHandoffInput(id modapi.PersonalTodoID, in modapi.PersonalTodoHandoffRequest) (string, db.PersonalTodoHandoff, string, error) {
	text, to, key, err := taskapp.PersonalTodoHandoffInput(in)
	if err != nil {
		return "", to, "", err
	}
	if clientID := strings.TrimSpace(string(in.ClientID)); clientID != "" {
		if validClientID(clientID) {
			clientID = strings.ToLower(clientID)
		}
		key = "client\n" + clientID
	}
	return text, to, namedClientID("personal todo handoff\n" + string(id) + "\n" + key), nil
}

func (p personalTodoPort) deliverHandoff(ctx context.Context, store personalTodoStore, item modapi.PersonalTodo, text string, to db.PersonalTodoHandoff, op string) (modapi.PersonalTodoHandoffResult, error) {
	id := string(item.ID)
	receipt, err := store.PersonalTodoHandoffReceipt(ctx, id, op)
	if err != nil {
		return modapi.PersonalTodoHandoffResult{}, err
	}
	reused := receipt != nil
	if receipt == nil {
		if to.Kind == string(modapi.PersonalTodoHandoffMain) {
			// Start empty so both an existing and a newly opened Main receive their input via send_once.
			main, _, err := p.s.handoffMainConversation(ctx, "")
			if err != nil {
				return modapi.PersonalTodoHandoffResult{}, fmt.Errorf("%w: %w", modapi.ErrPersonalTodoDelivery, err)
			}
			to.MachineID, to.SessionID = main.MachineID, main.SessionID
		}
		receipt, err = store.ReservePersonalTodoHandoff(ctx, id, op, to)
		if err != nil {
			return modapi.PersonalTodoHandoffResult{}, err
		}
	}
	session := SessionRef{MachineID: receipt.MachineID, SessionID: receipt.SessionID}
	if receipt.At != nil {
		return modapi.PersonalTodoHandoffResult{Session: session, Reused: true}, nil
	}
	if receipt.Kind != to.Kind {
		return modapi.PersonalTodoHandoffResult{}, modapi.ErrPersonalTodoConflict
	}
	if receipt.Kind == string(modapi.PersonalTodoHandoffMain) {
		lang := i18n.From(ctx).Or(p.s.lang(ctx))
		message, err := taskapp.RenderPersonalTodoHandoff(item, text, lang)
		if err != nil {
			return modapi.PersonalTodoHandoffResult{}, err
		}
		if err := p.s.sendHandoffTo(ctx, session, message, op); err != nil {
			return modapi.PersonalTodoHandoffResult{}, fmt.Errorf("%w: %w", modapi.ErrPersonalTodoDelivery, err)
		}
	}
	recorded, err := store.RecordPersonalTodoHandoff(ctx, id, op, time.Now().UTC(), handoffsMax)
	if recorded {
		p.s.todoChangedSoon()
	}
	return modapi.PersonalTodoHandoffResult{Session: session, Reused: reused || !recorded}, err
}
