package lark

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// --- card buttons ---

// FeishuAction is feishu.card_action: the owner pressed one of the bot's cards (the hub checked it is the owner);
// the answer is the toast and the card to show instead. Feishu waits 3 seconds for it.
func (s core) FeishuAction(ctx context.Context, p FeishuAction) (*botcard.CardResponse, error) {
	var a botcard.CardAction
	if err := json.Unmarshal(p.Event, &a); err != nil {
		return nil, badRequest(err)
	}
	resp := s.botCardAction(ctx, &a, p.Action)
	if resp != nil && resp.Card != nil {
		if c, ok := resp.Card.Data.(*botcard.Card); ok {
			s.workbenchStamp(ctx, c) // the card drawn in its place keeps its way back to the workbench
		}
	}
	return resp, nil
}

// botCardAction answers a press; action is the owner's action for the card it presses (what answers it).
func (s core) botCardAction(ctx context.Context, a *botcard.CardAction, action string) *botcard.CardResponse {
	l := s.botLang(ctx)
	switch a.Str("a") {
	case "nop": // backwards-compatibility for legacy already-sent cards whose "_open" overflow callback maps to nop
		return nil
	case "ix":
		return s.answerFromCard(ctx, a, action)
	case "rd": // a /read's answer held for the owner: post it into the group, or not (read_held.go)
		return s.readHeldAction(ctx, a)
	case "accept":
		// The hub checked the owner pressed it; marking a task verified approves nothing. The decision is the core's
		// (its acceptance ledger and decisions), and so is what the toast says.
		return s.acceptAction(ctx, a)
	case "batch_decide":
		return s.batchDecideAction(ctx, a)
	case "second_opinion":
		return s.secondOpinionAction(ctx, a)
	case "later_done": // the Handled button of a question that can wait, on a briefing card (later.go)
		ok, err := s.h.LaterHandled(ctx, a.Str("id"))
		if err != nil { // the queue (or a question's to-do) can't be read or written: the question stays, the button works again
			return toast("error", i18n.T(l, "http-status.unavailable"))
		}
		if ok {
			return toast("success", i18n.T(l, "assistant-briefing.later_handled"))
		}
		return toast("info", i18n.T(l, "assistant-feishu_cards.already_handled"))
	case "switch":
		f, _ := s.feishuFeatures(ctx)
		kind, m, sess, title := a.Str("k"), a.Str("m"), a.Str("s"), a.Str("t")
		t := botTarget{Kind: kind, MachineID: m, SessionID: sess}
		if kind == targetMain {
			t = botTarget{Kind: targetMain}
		}
		if err := s.botAllowed(l, f, t); err != nil {
			return toast("error", err.Error())
		}
		s.setBotCurrent(t)
		// The callback only carries the pressed card's own message id (no thread root, no chat beyond its id): bind
		// the card itself. A quote reply to it has it as the parent, and a topic started on it has it as the root,
		// so botTargetFor routes both to this target.
		s.rememberBotThread(a.Context.MessageID, t, title)
		return toast("success", i18n.T(l, "assistant-feishu_cards.now_to_reply", i18n.Args{"title": clip(title, 30)}))
	case "start_form":
		if f, _ := s.feishuFeatures(ctx); !f.Agents {
			return toast("error", i18n.T(l, "assistant-feishu_cards.agents_off_short"))
		}
		// A double tap and the hub's resend of a call it gave up on arrive as presses of the same list card: only the
		// first opens a form, the rest get the same toast (as the /start button below does for its own presses).
		mid := a.Context.MessageID
		var at time.Time
		if mid != "" {
			var pressed bool
			if pressed, at = s.pressOnce(mid, "form", s.timing("form_window")); pressed {
				return toast("info", i18n.T(l, "assistant-feishu_cards.start_form_opening"))
			}
		}
		// Feishu gives the callback 3 s and the post goes over the bus to the feishu app, so the /start form is
		// posted from a goroutine (as botStartAgent posts its card), quoting the pressed list card.
		s.t.workers.Add(1) // the layer's background work (Layer.Wait)
		go func() {
			defer s.t.workers.Done()
			cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if _, err := s.botPost(cctx, mid, s.startAgentCard(cctx, ""), ""); err != nil {
				s.logf("bots: start form: %v", err)
				if mid != "" {
					// Nothing opened, so a press again must go through instead of being answered with the same toast.
					s.releasePress(mid, "form", at)
				}
				// A post that failed by running out of time used up cctx, so the note gets a budget of its own.
				nctx, ncancel := context.WithTimeout(context.Background(), 10*time.Second)
				s.botNote(nctx, mid, i18n.T(s.botLang(nctx), "assistant-feishu_cards.start_form_failed", i18n.Args{"error": clip(oneLine(err.Error()), 200)}))
				ncancel()
			}
		}()
		return toast("info", i18n.T(l, "assistant-feishu_cards.start_form_opening"))
	case "start":
		if f, _ := s.feishuFeatures(ctx); !f.Agents {
			return toast("error", i18n.T(l, "assistant-feishu_cards.agents_off_short"))
		}
		machine, cwd, prompt, mode := a.Form("machine"), strings.TrimSpace(a.Form("cwd")), strings.TrimSpace(a.Form("prompt")), a.Form("mode")
		if machine == "" || cwd == "" {
			return toast("warning", i18n.T(l, "assistant-feishu_cards.pick_machine_dir"))
		}
		// A double tap, Feishu's 3 s redelivery, and the hub's own resend all arrive as presses of the same card
		// message: within the window only the first starts an agent, the rest get the same toast.
		mid := a.Context.MessageID
		var at time.Time
		if mid != "" {
			var pressed bool
			if pressed, at = s.startCardPressed(mid); pressed {
				return toast("info", i18n.T(l, "assistant-feishu_cards.starting"))
			}
		}
		s.t.workers.Add(1) // the layer's background work (Layer.Wait)
		go func() {
			defer s.t.workers.Done()
			if err := s.botStartAgent(machine, cwd, prompt, mode); err != nil && mid != "" {
				// Nothing started, so a retry press of the same card must go through. at makes this a compare-and-swap:
				// a failure arriving after the window only frees the slot if a later press has not re-stamped it.
				s.forgetStartCard(mid, at)
			}
		}()
		return toast("info", i18n.T(l, "assistant-feishu_cards.starting"))
	case "refusal": // another model for a turn the safeguards refused
		return s.refusalAction(ctx, a)
	case "nav": // a workbench button (workbench.go)
		return s.workbenchNav(ctx, a)
	case "ib": // an Inbox button of the workbench's /inbox card
		return s.workbenchInboxAction(ctx, a)
	case "stop":
		// A progress card may outlive its run when its final edit was refused.
		f, _ := s.feishuFeatures(ctx)
		t := botTarget{Kind: a.Str("k"), MachineID: a.Str("m"), SessionID: a.Str("s")}
		return s.stopAction(ctx, f, t, a.Context.ChatID, a.Context.MessageID)
	case "pvact":
		return s.runCardToastAction(ctx, botcard.PVactInFlightKey(a), a.Context.ChatID, a.Context.MessageID, 2*time.Minute, false, func(rctx context.Context) (string, string) {
			kind, text := botcard.PVactRun(rctx, a, s.h, s)
			if kind == "success" {
				s.goWorker(15*time.Second, func(fctx context.Context) { botcard.FreezePVactCard(fctx, a, s.botLang(fctx), s.appCall, s.logf) })
			}
			return kind, text
		})
	}
	return toast("info", i18n.T(l, "assistant-feishu_cards.card_expired"))
}

// cardAnswerWait is how long a press waits for its answer to go through before it says "Processing…": the hub has
// Feishu's 3 seconds, and the press came over the bus (the timing "card_answer_wait").
const cardAnswerWait = 1500 * time.Millisecond

func (s core) tryAcquireCardInFlight(key string) bool {
	if key == "" {
		return true
	}
	s.t.mu.Lock()
	defer s.t.mu.Unlock()
	if s.t.cardInFlight == nil {
		s.t.cardInFlight = map[string]bool{}
	}
	if s.t.cardInFlight[key] {
		return false
	}
	s.t.cardInFlight[key] = true
	return true
}

func (s core) releaseCardInFlight(key string) {
	if key == "" {
		return
	}
	s.t.mu.Lock()
	delete(s.t.cardInFlight, key)
	s.t.mu.Unlock()
}

// runCardToastAction executes a toast-returning card action within card_answer_wait (1500 ms) so
// slow DB/agent/node calls never hit Feishu's 3 s callback timeout. Fast completions return
// toast(kind, text) inline; slower ones return "Working on it…" and finish in a tracked worker
// with context.WithoutCancel(ctx) (preserving caller values such as verified owner-button proof),
// falling back to botNote when the card itself will not reflect the outcome.
func (s core) runCardToastAction(
	ctx context.Context,
	inFlightKey, chatID, mid string,
	bgTimeout time.Duration,
	noteOnSuccess bool,
	run func(context.Context) (kind, text string),
) *botcard.CardResponse {
	l := s.botLang(ctx)
	if !s.tryAcquireCardInFlight(inFlightKey) {
		return toast("info", i18n.T(l, "assistant-feishu_cards.working_on_it"))
	}
	type outcome struct {
		kind, text string
	}
	done := make(chan outcome, 1)
	s.t.workers.Add(1)
	go func() {
		defer s.t.workers.Done()
		defer close(done)
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bgTimeout)
		defer cancel()
		kind, text := run(rctx)
		done <- outcome{kind: kind, text: text}
	}()
	finishInline := func(o outcome, ok bool) *botcard.CardResponse {
		s.releaseCardInFlight(inFlightKey)
		if !ok {
			return toast("error", i18n.T(l, "http-status.unavailable"))
		}
		return toast(o.kind, o.text)
	}
	handoff := func() *botcard.CardResponse {
		noteTo := feishuTarget{ChatID: strings.TrimSpace(chatID)}
		noteMid := strings.TrimSpace(mid)
		s.t.workers.Add(1)
		go func() {
			defer s.t.workers.Done()
			released := false
			release := func() {
				if !released {
					released = true
					s.releaseCardInFlight(inFlightKey)
				}
			}
			defer release()
			o, ok := <-done
			release()
			if noteMid == "" {
				return
			}
			var note string
			switch {
			case !ok:
				note = i18n.T(l, "http-status.unavailable")
			case o.text == "":
				return
			case o.kind != "success" || noteOnSuccess:
				note = o.text
			default:
				return
			}
			uCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			s.botNoteTo(uCtx, noteTo, noteMid, note)
		}()
		return toast("info", i18n.T(l, "assistant-feishu_cards.working_on_it"))
	}
	timer := time.NewTimer(s.timing("card_answer_wait"))
	defer timer.Stop()
	select {
	case o, ok := <-done:
		return finishInline(o, ok)
	case <-timer.C:
		select {
		case o, ok := <-done:
			return finishInline(o, ok)
		default:
			return handoff()
		}
	case <-ctx.Done():
		select {
		case o, ok := <-done:
			return finishInline(o, ok)
		default:
			return handoff()
		}
	}
}

// acceptAction executes a single-card verification or decision press within Feishu's 3 s callback budget:
// fast completions return the toast inline; slower DB/agent deliveries return "Working on it…", keep
// running with caller context values preserved, and reply with botNoteTo if the card will not reflect the result.
func (s core) acceptAction(ctx context.Context, a *botcard.CardAction) *botcard.CardResponse {
	noteOnSuccess := a.Str("asked_at") != "" || a.Str("resp") == "explain_first"
	return s.runCardToastAction(ctx, botcard.AcceptInFlightKey(a), a.Context.ChatID, a.Context.MessageID, 2*time.Minute, noteOnSuccess, func(rctx context.Context) (string, string) {
		return s.h.AcceptAction(rctx, a)
	})
}

// stopAction executes a progress card's Stop button within Feishu's 3 s callback budget so a slow
// remote session.interrupt RPC does not trigger Feishu's gateway timeout; background duration is
// bounded to 15 s so a stalled node cannot hold the run's progress lock indefinitely.
func (s core) stopAction(ctx context.Context, f FeishuFeatures, t botTarget, chatID, mid string) *botcard.CardResponse {
	key := ""
	if trimmed := strings.TrimSpace(mid); trimmed != "" {
		key = "stop:mid:" + trimmed
	}
	return s.runCardToastAction(ctx, key, chatID, mid, 15*time.Second, false, func(rctx context.Context) (string, string) {
		return s.stopProgressCard(rctx, f, t, mid)
	})
}

// botBatchReplayWindow is how long a completed batch_decide press is remembered per (messageID, payloadDigest)
// so a rapid double-click or Feishu 3s redelivery returns an idempotent toast without overwriting the redrawn card.
const botBatchReplayWindow = 15 * time.Second

const batchDoneMaxEntries = 256

func batchReplayKey(mid string, a *botcard.CardAction) string {
	if mid == "" || a == nil {
		return ""
	}
	raw, err := json.Marshal(a.Action.Value["items"])
	if err != nil {
		raw = []byte(a.Str("items"))
	}
	sum := sha256.Sum256(raw)
	return mid + "|" + hex.EncodeToString(sum[:8])
}

// acquireBatchCard claims the card for one press. It returns "" when the press may run, or the toast text key that
// answers a press that must not (one already working, or a completed press replayed).
func (s core) acquireBatchCard(mid, replayKey string) string {
	if mid == "" {
		return ""
	}
	now := s.fbot().clock()
	window := s.timing("batch_replay_window")
	s.t.mu.Lock()
	defer s.t.mu.Unlock()
	if s.t.batchInFlight == nil {
		s.t.batchInFlight = map[string]bool{}
	}
	if s.t.batchInFlight[mid] {
		return "assistant-feishu_cards.working_on_it"
	}
	if replayKey != "" && window > 0 && len(s.t.batchDone) > 0 {
		for k, at := range s.t.batchDone {
			if now.Sub(at) >= window {
				delete(s.t.batchDone, k)
			}
		}
		if at, ok := s.t.batchDone[replayKey]; ok && now.Sub(at) < window {
			return "assistant-feishu_cards.already_handled"
		}
	}
	s.t.batchInFlight[mid] = true
	return ""
}

func (s core) finishBatchCard(mid, replayKey string, completed bool) {
	if mid == "" {
		return
	}
	now := s.fbot().clock()
	window := s.timing("batch_replay_window")
	s.t.mu.Lock()
	defer s.t.mu.Unlock()
	delete(s.t.batchInFlight, mid)
	if !completed || replayKey == "" || window <= 0 {
		return
	}
	if s.t.batchDone == nil {
		s.t.batchDone = map[string]time.Time{}
	}
	for k, at := range s.t.batchDone {
		if now.Sub(at) >= window {
			delete(s.t.batchDone, k)
		}
	}
	if len(s.t.batchDone) >= batchDoneMaxEntries {
		var oldestKey string
		var oldestAt time.Time
		for k, at := range s.t.batchDone {
			if oldestKey == "" || at.Before(oldestAt) {
				oldestKey, oldestAt = k, at
			}
		}
		if oldestKey != "" {
			delete(s.t.batchDone, oldestKey)
		}
	}
	s.t.batchDone[replayKey] = now
}

func batchResponseCompleted(resp *botcard.CardResponse) bool {
	return resp != nil && resp.Card != nil && (resp.Toast == nil || resp.Toast.Type != "error")
}

// batchDecideAction executes a grouped batch decision confirm press within Feishu's 3s callback budget:
// fast completions return the toast and redrawn card inline; slower agent deliveries return "Working on it…"
// and edit the card in place via botUpdateCard once finished. Concurrent presses on the same card message are
// serialized, and rapid post-completion replays of the same payload return an idempotent toast without
// clobbering the redrawn card.
func (s core) batchDecideAction(ctx context.Context, a *botcard.CardAction) *botcard.CardResponse {
	l := s.botLang(ctx)
	mid := a.Context.MessageID
	replayKey := batchReplayKey(mid, a)
	if busy := s.acquireBatchCard(mid, replayKey); busy != "" {
		return toast("info", i18n.T(l, busy))
	}
	baseCtx := context.WithoutCancel(ctx)
	done := make(chan *botcard.CardResponse, 1)
	s.t.workers.Add(1)
	go func() {
		defer s.t.workers.Done()
		defer close(done)
		rctx, cancel := context.WithTimeout(baseCtx, 2*time.Minute)
		defer cancel()
		done <- s.h.BatchDecisionAction(rctx, a)
	}()
	finishAsync := func(resp *botcard.CardResponse, ok bool) {
		var completed bool
		defer func() { s.finishBatchCard(mid, replayKey, completed) }()
		if !ok || resp == nil {
			return
		}
		completed = batchResponseCompleted(resp)
		if mid == "" {
			return
		}
		uCtx, cancel := context.WithTimeout(baseCtx, 15*time.Second)
		defer cancel()
		if resp.Card != nil {
			if c, isCard := resp.Card.Data.(*botcard.Card); isCard {
				s.workbenchStamp(uCtx, c)
				if err := s.botUpdateCard(uCtx, mid, c); err == nil {
					return
				} else {
					s.logf("bots: batch decide redraw: %v", err)
				}
			}
		}
		if resp.Toast != nil && resp.Toast.Content != "" {
			s.botNote(uCtx, mid, resp.Toast.Content)
		}
	}
	handoff := func() *botcard.CardResponse {
		s.t.workers.Add(1)
		go func() {
			defer s.t.workers.Done()
			resp, ok := <-done
			finishAsync(resp, ok)
		}()
		return toast("info", i18n.T(l, "assistant-feishu_cards.working_on_it"))
	}
	timer := time.NewTimer(s.timing("card_answer_wait"))
	defer timer.Stop()
	select {
	case resp, ok := <-done:
		if ctx.Err() != nil {
			s.t.workers.Add(1)
			go func() {
				defer s.t.workers.Done()
				finishAsync(resp, ok)
			}()
			return toast("info", i18n.T(l, "assistant-feishu_cards.working_on_it"))
		}
		s.finishBatchCard(mid, replayKey, ok && batchResponseCompleted(resp))
		if !ok {
			return toast("error", i18n.T(l, "http-status.unavailable"))
		}
		return resp
	case <-timer.C:
		return handoff()
	case <-ctx.Done():
		return handoff()
	}
}

// answerFromCard turns a press on an interaction card into the same answer the app would give, and resolves it.
func (s core) answerFromCard(ctx context.Context, a *botcard.CardAction, action string) *botcard.CardResponse {
	l := s.botLang(ctx)
	id := a.Str("id")
	var expected *time.Time
	if raw := strings.TrimSpace(a.Str("created_at")); raw != "" {
		at, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return toast("info", i18n.T(l, "assistant-feishu_cards.card_expired"))
		}
		expected = &at
	}
	var got struct {
		Interaction proto.Interaction `json:"interaction"`
		OK          bool              `json:"ok"`
		Status      string            `json:"status"`
		Reason      string            `json:"reason"`
	}
	if err := s.appCallTo(ctx, assistantwire.AppInteractions, InteractionsGet, map[string]any{"interaction_id": id}, &got); err != nil {
		return toast("error", clip(oneLine(err.Error()), 80))
	}
	key := botcard.EndedKey(got.Status, got.Reason)
	if !got.OK && !finalStatus(got.Status) {
		return toast(botcard.EndedToastType(key), s.h.EndedText(l, key, "assistant-feishu_cards.already_handled"))
	}
	if !got.OK {
		ix := proto.Interaction{ID: id}
		if expected != nil {
			ix.CreatedAt = *expected
		}
		card, had, same := s.takeBotCardOccurrence(id, ix)
		if !same {
			return toast("info", i18n.T(l, "assistant-feishu_cards.already_handled"))
		}
		if had {
			ix = card.Ix
		}
		ended := s.h.EndedText(l, key, "assistant-channels.ended")
		if had {
			s.closeCardMessagesAsync(cardMessageIDs(card, a.Context.MessageID), ix, ended)
		}
		return &botcard.CardResponse{Toast: &botcard.Toast{Type: botcard.EndedToastType(key), Content: s.h.EndedText(l, key, "assistant-feishu_cards.already_handled")},
			Card: s.answeredCard(ctx, ix, ended).Raw()}
	}
	ix := got.Interaction
	if expected != nil && !ix.CreatedAt.Equal(*expected) {
		// The live card is a same-ID replacement, not the operation pressed here.
		// Reject before consuming an owner action or mutating either bot card.
		return toast("info", i18n.T(l, "assistant-feishu_cards.already_handled"))
	}
	type outcome struct {
		receipt assistantwire.InteractionResolveReceipt
		err     error
	}
	if a.Str("clarify") == "1" {
		question := a.Form("question")
		if !ix.CanClarify || ix.Private {
			return toast("error", i18n.T(l, "assistant-feishu_cards.unknown_action"))
		}
		if err := s.h.ValidateClarifyQuestion(question); err != nil {
			return toast("warning", err.Error())
		}
		// The callback token identifies this form delivery. Replaying it uses the
		// same owner-message ID, while a later deliberate press gets a fresh one.
		// Older callbacks without a token still have their one-use owner action;
		// never collapse every tokenless question on this card into one delivery.
		delivery := strings.TrimSpace(a.Token)
		if delivery == "" {
			delivery = strings.TrimSpace(action)
		}
		if delivery == "" {
			delivery = randomHex(8)
		}
		clientMsgID := channel.ClientMsgID(channel.Feishu, "approval-"+delivery)
		baseCtx := context.WithoutCancel(ctx)
		done := make(chan outcome, 1)
		s.t.workers.Add(1)
		go func() {
			defer s.t.workers.Done()
			defer close(done)
			rctx, cancel := context.WithTimeout(baseCtx, 2*time.Minute)
			defer cancel()
			ok, err := s.h.ClarifyInteractionAt(rctx, id, question, clientMsgID, action, a.Context.ChatID, a.Context.MessageID, expected)
			done <- outcome{assistantwire.InteractionResolveReceipt{OK: ok}, err}
		}()
		msg := a.Context.MessageID
		finishClarifyAsync := func(o outcome, ok bool) {
			if msg == "" {
				return
			}
			nctx, cancel := context.WithTimeout(baseCtx, 15*time.Second)
			defer cancel()
			switch {
			case !ok:
				s.botNote(nctx, msg, i18n.T(l, "http-status.unavailable"))
			case o.err != nil:
				s.botNote(nctx, msg, i18n.T(l, "assistant-feishu_cards.press_not_sent", i18n.Args{"error": clip(oneLine(o.err.Error()), 200)}))
			case o.receipt.OK:
				s.botNote(nctx, msg, i18n.T(l, "assistant-feishu_cards.question_sent_pending"))
			}
		}
		handoffClarify := func() *botcard.CardResponse {
			s.t.workers.Add(1)
			go func() {
				defer s.t.workers.Done()
				o, ok := <-done
				finishClarifyAsync(o, ok)
			}()
			return toast("info", i18n.T(l, "assistant-feishu_cards.working_on_it"))
		}
		timer := time.NewTimer(s.timing("card_answer_wait"))
		defer timer.Stop()
		select {
		case o, ok := <-done:
			if ctx.Err() != nil {
				s.t.workers.Add(1)
				go func() {
					defer s.t.workers.Done()
					finishClarifyAsync(o, ok)
				}()
				return toast("info", i18n.T(l, "assistant-feishu_cards.working_on_it"))
			}
			if !ok {
				return toast("error", i18n.T(l, "http-status.unavailable"))
			}
			if o.err != nil {
				return toast("error", clip(oneLine(o.err.Error()), 120))
			}
			if !o.receipt.OK {
				return toast("info", i18n.T(l, "assistant-feishu_cards.already_handled"))
			}
			return toast("success", i18n.T(l, "assistant-feishu_cards.question_sent_pending"))
		case <-timer.C:
			return handoffClarify()
		case <-ctx.Done():
			return handoffClarify()
		}
	}
	yes, no := true, false
	var r proto.Resolution
	switch {
	case a.Str("dismiss") == "1":
		r.Dismiss = true
	case ix.Kind == proto.IxQuestion && a.Str("form") == "1":
		r.Answers = map[string]string{}
		for i, q := range ix.Questions {
			ans := strings.TrimSpace(a.Form("t" + strconv.Itoa(i)))
			if ans == "" {
				ans = a.Form("q" + strconv.Itoa(i))
			}
			if ans != "" {
				r.Answers[q.Question] = ans
			}
		}
		if len(r.Answers) < len(ix.Questions) {
			return toast("warning", i18n.T(l, "assistant-feishu_cards.answer_each"))
		}
	case ix.Kind == proto.IxQuestion:
		i, _ := strconv.Atoi(a.Str("q"))
		if i < 0 || i >= len(ix.Questions) {
			return toast("error", i18n.T(l, "assistant-feishu_cards.question_mismatch"))
		}
		ans := a.Str("v")
		if a.Str("free") == "1" {
			ans = strings.TrimSpace(a.Form("text"))
		}
		if ans == "" {
			return toast("warning", i18n.T(l, "assistant-feishu_cards.write_answer"))
		}
		r.Answers = map[string]string{ix.Questions[i].Question: ans}
	case ix.Kind == proto.IxPlan && a.Str("approve") == "1":
		r.Approve, r.Mode = &yes, a.Str("mode")
	case ix.Kind == proto.IxPlan:
		r.Approve, r.Feedback = &no, strings.TrimSpace(a.Form("feedback"))
	case ix.Kind == proto.IxPermission:
		if a.Str("allow") == "1" {
			// The card may not show the complete outgoing body, so this press
			// must not record a decision. Return before consuming the card
			// occurrence; the card stays pending for review in the app.
			if permissionNeedsFullReview(ix) {
				return toast("warning", permissionReviewNote(l, ix))
			}
			if len(ix.Fields) > 0 {
				if !inlinePermissionFields(ix) || a.Str("always") == "1" {
					return toast("warning", i18n.T(l, "assistant-feishu_cards.fill_in_app"))
				}
				r.Values = make(map[string]string, len(ix.Fields))
				for i, f := range ix.Fields {
					value := a.Form("field" + strconv.Itoa(i))
					if strings.TrimSpace(value) == "" {
						if f.Optional {
							continue
						}
						return toast("warning", i18n.T(l, "hub-hub.fill_in", i18n.Args{"field": f.Label}))
					}
					r.Values[f.Key] = value
				}
			}
			if strings.TrimSpace(a.Form("deny_reason")) != "" {
				return toast("warning", i18n.T(l, "assistant-feishu_cards.deny_reason_blocks_allow"))
			}
			always := a.Str("always") == "1"
			if len(ix.SenderOptions) > 0 {
				if always {
					return toast("warning", i18n.T(l, "assistant-feishu_cards.sender_no_always"))
				}
				selected, toastResp := resolvePermissionSender(l, ix, a)
				if toastResp != nil {
					return toastResp
				}
				r.SelectedSender = selected
			} else if strings.TrimSpace(a.Str("sender")) != "" {
				return toast("error", i18n.T(l, "assistant-feishu_cards.sender_invalid"))
			}
			if always && ix.HasVoiceLintHardBlocks() {
				return toast("warning", i18n.T(l, "assistant-feishu_cards.voice_lint_ack_required"))
			}
			edited, toastResp := resolvePermissionEditedText(l, ix, a, always)
			if toastResp != nil {
				return toastResp
			}
			ack := strings.TrimSpace(a.Str("ack_hard_blocks")) == "ack" || a.Str("ack_hard_blocks") == "1"
			if ix.HasVoiceLintHardBlocks() && edited == "" && !ack {
				return toast("warning", i18n.T(l, "assistant-feishu_cards.voice_lint_ack_required"))
			}
			editReason, toastResp := resolvePermissionEditReason(l, a, true, edited != "")
			if toastResp != nil {
				return toastResp
			}
			r.Allow, r.Always, r.EditedText, r.AckHardBlocks, r.EditReason = &yes, always, edited, ack, editReason
			if ix.DraftSHA256 != "" || ix.LintReport != nil || strings.TrimSpace(ix.EditableText) != "" || (ix.MessagePreview != nil && ix.MessagePreview.Editable) {
				effective := ix.EditableText
				if edited != "" {
					effective = edited
				}
				if effective != "" {
					r.ApprovedTextSHA256 = proto.DraftSHA256(effective)
				} else if ix.DraftSHA256 != "" {
					r.ApprovedTextSHA256 = ix.DraftSHA256
				}
			}
			if r.EditedText != "" && !r.PlainAllowWithEditedText() {
				return toast("error", i18n.T(l, "assistant-feishu_cards.edited_text_invalid"))
			}
		} else if len(ix.Fields) > 0 {
			if a.Str("allow") != "0" {
				return toast("error", i18n.T(l, "assistant-feishu_cards.unknown_action"))
			}
			r.Allow = &no
		} else {
			// Deny never carries SelectedSender, EditedText, or Always.
			editReason, toastResp := resolvePermissionEditReason(l, a, false, false)
			if toastResp != nil {
				return toastResp
			}
			r.Allow = &no
			r.Message = strings.TrimSpace(a.Form("deny_reason"))
			r.EditReason = editReason
		}
	case ix.Kind == proto.IxScreen && a.Str("opt") != "":
		r.Option = a.Str("opt")
	case ix.Kind == proto.IxScreen && a.Str("typed") == "1":
		text := a.Form("text")
		if text == "" {
			return toast("warning", i18n.T(l, "assistant-feishu_cards.write_text_first"))
		}
		r.Keys, r.Text = []string{"enter"}, text
	case ix.Kind == proto.IxScreen && a.Str("keys") != "":
		r.Keys = []string{a.Str("keys")}
	default:
		return toast("error", i18n.T(l, "assistant-feishu_cards.unknown_action"))
	}
	// Keep queued questions in the ledger. Their terminal event owns the card edit,
	// even when it races ahead of the resolve response.
	if ix.CanQueueAnswer && ix.Kind == proto.IxQuestion && !r.Dismiss {
		return s.submitQuestionFromCard(ctx, ix, r, action, feishuTarget{ChatID: strings.TrimSpace(a.Context.ChatID)}, a.Context.MessageID)
	}
	// This card is closed by the answer below, not again when the interaction ends.
	// The occurrence check makes the optimistic removal a compare-and-swap: a
	// replacement announced after the lookup must stay answerable.
	card, had, same := s.takeBotCardOccurrence(id, ix)
	if !same {
		return toast("info", i18n.T(l, "assistant-feishu_cards.already_handled"))
	}
	restore := func(ctx context.Context) bool {
		if had {
			return s.botRestoreCard(ctx, id, card)
		}
		return false
	}
	how := s.h.ResolutionText(l, ix, r)
	// Screen and Codex cards act on the terminal and can take a few seconds; Feishu waits 3 s for this answer.
	baseCtx := context.WithoutCancel(ctx)
	done := make(chan outcome, 1)
	s.t.workers.Add(1)
	go func() {
		defer s.t.workers.Done()
		defer close(done)
		rctx, cancel := context.WithTimeout(baseCtx, 2*time.Minute)
		defer cancel()
		receipt, err := s.h.ResolveInteractionAt(rctx, id, r, action, expected)
		done <- outcome{receipt, err}
	}()
	msg := a.Context.MessageID
	finishResolveAsync := func(o outcome, ok bool) {
		if ok && o.err != nil {
			s.logf("bots: answer %s: %v", id, o.err)
		}
		if ok && o.err == nil && o.receipt.OK {
			cctx, cancel := context.WithTimeout(baseCtx, 15*time.Second)
			defer cancel()
			if msg != "" {
				s.botCardDone(cctx, msg, ix, how)
			}
			if had {
				for _, mid := range cardMessageIDs(card, msg) {
					s.botCardDone(cctx, mid, ix, how)
				}
			}
			return
		}
		rctx, cancel := context.WithTimeout(baseCtx, 15*time.Second)
		back := restore(rctx)
		cancel()
		nctx, ncancel := context.WithTimeout(baseCtx, 15*time.Second)
		defer ncancel()
		switch {
		case !ok:
			if msg != "" {
				s.botNote(nctx, msg, i18n.T(l, "http-status.unavailable"))
			}
		case o.err != nil:
			if msg != "" {
				s.botNote(nctx, msg, i18n.T(l, "assistant-feishu_cards.press_not_sent", i18n.Args{"error": localizeCardResolveError(l, o.err, 200)}))
			}
		case !back:
			handled := s.h.EndedText(l, o.receipt.EndedKey(), "assistant-feishu_cards.handled")
			if msg != "" {
				s.botCardDone(nctx, msg, ix, handled)
			}
			if had {
				for _, mid := range cardMessageIDs(card, msg) {
					s.botCardDone(nctx, mid, ix, handled)
				}
			}
		}
	}
	handoffResolve := func() *botcard.CardResponse {
		s.t.workers.Add(1)
		go func() {
			defer s.t.workers.Done()
			o, ok := <-done
			finishResolveAsync(o, ok)
		}()
		return toast("info", i18n.T(l, "assistant-feishu_cards.working_on_it"))
	}
	timer := time.NewTimer(s.timing("card_answer_wait"))
	defer timer.Stop()
	select {
	case o, ok := <-done:
		if ctx.Err() != nil {
			s.t.workers.Add(1)
			go func() {
				defer s.t.workers.Done()
				finishResolveAsync(o, ok)
			}()
			return toast("info", i18n.T(l, "assistant-feishu_cards.working_on_it"))
		}
		switch {
		case !ok:
			rctx, cancel := context.WithTimeout(baseCtx, 15*time.Second)
			restore(rctx)
			cancel()
			return toast("error", i18n.T(l, "http-status.unavailable"))
		case o.err != nil:
			restore(ctx)
			return toast("error", localizeCardResolveError(l, o.err, 120))
		case !o.receipt.OK:
			key := o.receipt.EndedKey()
			lost := s.h.EndedText(l, key, "assistant-feishu_cards.already_handled")
			if restore(ctx) {
				return toast(botcard.EndedToastType(key), lost)
			}
			handled := s.h.EndedText(l, key, "assistant-feishu_cards.handled")
			if had {
				s.closeCardMessagesAsync(cardMessageIDs(card, a.Context.MessageID), ix, handled)
			}
			return &botcard.CardResponse{Toast: &botcard.Toast{Type: botcard.EndedToastType(key), Content: lost},
				Card: s.answeredCard(ctx, ix, handled).Raw()}
		}
		if had {
			s.closeCardMessagesAsync(cardMessageIDs(card, a.Context.MessageID), ix, how)
		}
		return &botcard.CardResponse{Toast: &botcard.Toast{Type: "success", Content: how}, Card: s.answeredCard(ctx, ix, how).Raw()}
	case <-timer.C:
		return handoffResolve()
	case <-ctx.Done():
		return handoffResolve()
	}
}

// A slow delivery outlives Feishu's callback. An eventual error still reaches the
// person who tapped. Only interaction.ended edits the original question card.
func (s core) submitQuestionFromCard(ctx context.Context, ix proto.Interaction, r proto.Resolution, action string, target feishuTarget, messageID string) *botcard.CardResponse {
	baseCtx := context.WithoutCancel(ctx)
	done := make(chan *botcard.CardResponse, 1)
	s.t.workers.Add(1)
	go func() {
		defer s.t.workers.Done()
		defer close(done)
		cctx, cancel := context.WithTimeout(baseCtx, 2*time.Minute)
		defer cancel()
		done <- s.submitQueueableQuestion(cctx, ix, r, action)
	}()
	timer := time.NewTimer(s.timing("card_answer_wait"))
	defer timer.Stop()
	handOff := func() *botcard.CardResponse {
		s.t.workers.Add(1)
		go func() {
			defer s.t.workers.Done()
			resp, ok := <-done
			if ok && resp != nil && resp.Toast != nil && resp.Toast.Type == "error" && messageID != "" {
				nctx, cancel := context.WithTimeout(baseCtx, 15*time.Second)
				defer cancel()
				s.botNoteTo(nctx, target, messageID, resp.Toast.Content)
			}
		}()
		return toast("info", i18n.T(s.botLang(ctx), "assistant-feishu_cards.working_on_it"))
	}
	select {
	case resp, ok := <-done:
		if ctx.Err() != nil {
			if ok && resp != nil && resp.Toast != nil && resp.Toast.Type == "error" && messageID != "" {
				s.t.workers.Add(1)
				go func() {
					defer s.t.workers.Done()
					nctx, cancel := context.WithTimeout(baseCtx, 15*time.Second)
					defer cancel()
					s.botNoteTo(nctx, target, messageID, resp.Toast.Content)
				}()
			}
			return toast("info", i18n.T(s.botLang(ctx), "assistant-feishu_cards.working_on_it"))
		}
		return resp
	case <-ctx.Done():
		return handOff()
	case <-timer.C:
		return handOff()
	}
}

func (s core) submitQueueableQuestion(ctx context.Context, ix proto.Interaction, r proto.Resolution, action string) *botcard.CardResponse {
	l := s.botLang(ctx)
	var occurrence *time.Time
	if !ix.CreatedAt.IsZero() {
		occurrence = &ix.CreatedAt
	}
	receipt, err := s.h.ResolveInteractionAt(ctx, ix.ID, r, action, occurrence)
	switch {
	case err != nil:
		return toast("error", localizeCardResolveError(l, err, 120))
	case !receipt.OK:
		return toast(botcard.EndedToastType(receipt.EndedKey()), s.h.EndedText(l, receipt.EndedKey(), "assistant-feishu_cards.already_handled"))
	case receipt.Status == assistantwire.InteractionResolveStatusQueued:
		return toast("info", i18n.T(l, "assistant-codex_delivery.awaiting_receipt"))
	default:
		return toast("success", s.h.ResolutionText(l, ix, r))
	}
}

// resolvePermissionSender validates the sender choice on an Allow press for a permission card with SenderOptions.
// Strictly enforces non-auto-promotion: an empty pick falls back to DefaultSender only when DefaultSender is set and
// matches an enabled option; disabled or missing defaults require an explicit pick.
func resolvePermissionSender(l i18n.Lang, ix proto.Interaction, a *botcard.CardAction) (proto.SenderKey, *botcard.CardResponse) {
	avail := availableSenderOptions(ix)
	if len(avail) == 0 {
		return "", toast("warning", i18n.T(l, "assistant-feishu_cards.sender_none_available"))
	}
	picked := strings.TrimSpace(a.Str("sender"))
	if picked == "" {
		if defOpt, ok := defaultAvailableSender(ix); ok {
			return defOpt.Key, nil
		}
		return "", toast("warning", i18n.T(l, "assistant-feishu_cards.sender_pick_first"))
	}
	for _, o := range ix.SenderOptions {
		if string(o.Key) == picked {
			if o.Disabled {
				return "", toast("error", i18n.T(l, "assistant-feishu_cards.sender_invalid"))
			}
			return o.Key, nil
		}
	}
	return "", toast("error", i18n.T(l, "assistant-feishu_cards.sender_invalid"))
}

func normalizeCardLineEndings(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

// resolvePermissionEditedText extracts and validates an optional edited_text form value on an Allow press.
// Unchanged text yields "" so Resolution.EditedText is only populated when the user actually edited the draft.
// When the rendered card carried an edited_text input ("edit_input":"1"), missing/null/blank values are rejected
// as edited_text_empty instead of silently falling back to the original draft; cards that omitted the input
// (e.g. > maxEditInputRunes or legacy non-edit cards) pass through untouched.
func resolvePermissionEditedText(l i18n.Lang, ix proto.Interaction, a *botcard.CardAction, always bool) (string, *botcard.CardResponse) {
	raw, hasEdit := a.Action.FormValue["edited_text"]
	expectEditInput := a.Str("edit_input") == "1"
	if ix.EditableText == "" {
		if hasEdit && raw != nil && strings.TrimSpace(a.Form("edited_text")) != "" {
			return "", toast("error", i18n.T(l, "assistant-feishu_cards.edited_text_invalid"))
		}
		return "", nil
	}
	if !expectEditInput && !hasEdit {
		return "", nil
	}
	if !hasEdit || raw == nil {
		return "", toast("warning", i18n.T(l, "assistant-feishu_cards.edited_text_empty"))
	}
	edited := a.Form("edited_text")
	if !utf8.ValidString(edited) {
		return "", toast("error", i18n.T(l, "assistant-feishu_cards.edited_text_invalid"))
	}
	if normalizeCardLineEndings(edited) == normalizeCardLineEndings(ix.EditableText) {
		return "", nil
	}
	if strings.TrimSpace(edited) == "" {
		return "", toast("warning", i18n.T(l, "assistant-feishu_cards.edited_text_empty"))
	}
	if always {
		return "", toast("warning", i18n.T(l, "assistant-feishu_cards.edited_no_always"))
	}
	if ix.ToolName == "message_send" && len(edited) > maxCardOutboundMessageBytes {
		return "", toast("warning", i18n.T(l, "assistant-feishu_cards.edited_text_too_long"))
	}
	return edited, nil
}

func resolvePermissionEditReason(l i18n.Lang, a *botcard.CardAction, isAllow, hasEditedText bool) (proto.VoiceLintEditReason, *botcard.CardResponse) {
	raw := strings.TrimSpace(a.Str("edit_reason"))
	if raw == "" {
		return "", nil
	}
	reason := proto.VoiceLintEditReason(raw)
	if !reason.Valid() {
		return "", toast("error", i18n.T(l, "assistant-feishu_cards.edit_reason_invalid"))
	}
	if isAllow && !hasEditedText {
		return "", toast("warning", i18n.T(l, "assistant-feishu_cards.edit_reason_requires_edit"))
	}
	return reason, nil
}

// localizeCardResolveError maps known raw backend permission/outbound Go error strings to friendly localized
// Feishu toast messages instead of surfacing raw English Go errors to end users.
func localizeCardResolveError(l i18n.Lang, err error, maxRunes int) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(i18n.Localize(err, l))
	low := strings.ToLower(strings.TrimSpace(i18n.Localize(err, i18n.En)))
	switch {
	case strings.Contains(low, "selected_sender is invalid or unavailable"),
		strings.Contains(low, "selected sender is unavailable"):
		return i18n.T(l, "assistant-feishu_cards.sender_invalid")
	case strings.Contains(low, "edited message text must not be blank"):
		return i18n.T(l, "assistant-feishu_cards.edited_text_empty")
	case strings.Contains(low, "edited message text exceeds the 16000"):
		return i18n.T(l, "assistant-feishu_cards.edited_text_too_long")
	case strings.Contains(low, "edited_text requires an editable permission card"),
		strings.Contains(low, "edited message text must be valid utf-8"),
		strings.Contains(low, "invalid mention in message_send"):
		return i18n.T(l, "assistant-feishu_cards.edited_text_invalid")
	case strings.Contains(low, "voice_lint_ack_required"),
		strings.Contains(low, "review and confirm the highlighted warnings"),
		strings.Contains(low, "review and acknowledge the highlighted fact warnings"):
		return i18n.T(l, "assistant-feishu_cards.voice_lint_ack_required")
	case strings.Contains(low, "approved_text_mismatch"),
		strings.Contains(low, "approved text did not match the latest draft"),
		strings.Contains(low, "approved text did not match the draft on this card"):
		return i18n.T(l, "assistant-feishu_cards.approved_text_mismatch")
	case strings.Contains(low, "invalid_edit_reason"),
		strings.Contains(low, "edit reason is invalid"),
		strings.Contains(low, "invalid edit reason"):
		return i18n.T(l, "assistant-feishu_cards.edit_reason_invalid")
	case strings.Contains(low, "permission resolution requires allow"):
		return i18n.T(l, "assistant-feishu_cards.unknown_action")
	}
	return clip(oneLine(msg), maxRunes)
}

// differentBotCardOccurrence distinguishes two occurrence-bearing cards under
// one runtime ID. A zero timestamp is the legacy ID-only form and retains its
// old behavior; newly written ledger entries always carry the timestamp.
func differentBotCardOccurrence(a, b proto.Interaction) bool {
	return !a.CreatedAt.IsZero() && !b.CreatedAt.IsZero() &&
		(!a.CreatedAt.Equal(b.CreatedAt) || a.MachineID != "" && b.MachineID != "" && a.MachineID != b.MachineID || a.SessionID != "" && b.SessionID != "" && a.SessionID != b.SessionID)
}

// takeBotCardOccurrence removes id's ledger entry only if it still represents
// expected. same is false when a same-ID replacement arrived after the lookup.
func (s core) takeBotCardOccurrence(id string, expected proto.Interaction) (card botCard, had, same bool) {
	b := s.fbot()
	b.mu.Lock()
	defer b.mu.Unlock()
	s.loadBotLocked(context.Background())
	card, had = b.cards[id]
	if had && differentBotCardOccurrence(card.Ix, expected) {
		return card, true, false
	}
	s.keepBotCardLocked(id, nil)
	return card, had, true
}

// botRestoreCard puts back the card of interaction id, closed optimistically for an answer that did not go through,
// unless the hub says it is no longer pending: it ended while the answer was out, and its interaction.ended found no
// card to close, so putting it back would leave a card waiting that nothing answers (#5012). When that cannot be
// asked either, the card is put back, as before. A different occurrence, live or already in the ledger, is never
// overwritten. It reports whether the card waits again.
func (s core) botRestoreCard(ctx context.Context, id string, card botCard) bool {
	var got struct {
		OK          bool              `json:"ok"`
		Interaction proto.Interaction `json:"interaction"`
	}
	if err := s.appCallTo(ctx, assistantwire.AppInteractions, InteractionsGet, map[string]any{"interaction_id": id}, &got); err == nil {
		if !got.OK || differentBotCardOccurrence(card.Ix, got.Interaction) {
			return false
		}
	}
	b := s.fbot()
	b.mu.Lock()
	defer b.mu.Unlock()
	s.loadBotLocked(ctx)
	if current, ok := b.cards[id]; ok && differentBotCardOccurrence(card.Ix, current.Ix) {
		return false
	}
	s.keepBotCardLocked(id, &card)
	return true
}

// botStartCardWindow is how long a repeat press of the same /start card is ignored: a double tap, Feishu's 3 s
// redelivery, and the hub's ~2 s resend all fall inside it. It is deliberately shorter than botStartAgent's
// 2-minute timeout: if the first start is still running when the window ends, the owner pressing again is a
// deliberate manual retry and may start a second agent. The transport retries above arrive at ~2-3 s, while the
// slot is held for the whole outstanding call, so they can never reach that second start (the timing
// "start_card_window").
const botStartCardWindow = 60 * time.Second

// botFormWindow is how long a repeat press of the same card's "Start new agent" button is ignored: a double tap and
// the hub's ~2-3 s resend fall inside it. Much shorter than botStartCardWindow: two agents started from the same form
// are a duplicate, while asking the form open again a few seconds later is the owner wanting another one (the timing
// "form_window").
const botFormWindow = 10 * time.Second

// botPressMost is how long a press is remembered at most: the longest window, after which the sweep drops it so the map
// cannot grow without bound. A press kind with a longer window than these two must be added here, or its live slots get
// swept away.
func (s core) botPressMost() time.Duration {
	return max(s.timing("start_card_window"), s.timing("form_window"), s.timing("second_opinion_window"))
}

// pressOnce reports whether message mid's button kind was already pressed within window, and records this press
// either way. A true answer means the caller must not do the thing again. The returned time is the timestamp this
// press stored (or the existing one for a duplicate), for releasePress's compare-and-swap.
func (s core) pressOnce(mid, kind string, window time.Duration) (bool, time.Time) {
	b := s.fbot()
	now := b.clock()
	b.mu.Lock()
	defer b.mu.Unlock()
	key := mid + kind
	if at, ok := b.pressAt[key]; ok && now.Sub(at) < window {
		return true, at
	}
	if b.pressAt == nil {
		b.pressAt = map[string]time.Time{}
	}
	for k, at := range b.pressAt { // forget presses past the longest window so the map cannot grow without bound
		if now.Sub(at) >= s.botPressMost() {
			delete(b.pressAt, k)
		}
	}
	b.pressAt[key] = now
	return false, now
}

// releasePress releases message mid's button kind slot after what the press was for failed, so pressing again retries
// it instead of being answered with a bare "Starting" / "Opening the start form". It only deletes the slot this press
// stamped (at): if the window passed and a later manual press re-stamped it while the first one was still hung, that
// newer slot must survive the first press's late failure.
func (s core) releasePress(mid, kind string, at time.Time) {
	b := s.fbot()
	b.mu.Lock()
	defer b.mu.Unlock()
	key := mid + kind
	if cur, ok := b.pressAt[key]; ok && cur.Equal(at) {
		delete(b.pressAt, key)
	}
}

// startCardPressed is pressOnce for the /start card's Start button (botStartCardWindow).
func (s core) startCardPressed(mid string) (bool, time.Time) {
	return s.pressOnce(mid, "start", s.timing("start_card_window"))
}

// forgetStartCard is releasePress for the /start card's Start button.
func (s core) forgetStartCard(mid string, at time.Time) {
	s.releasePress(mid, "start", at)
}

// startAgy uses the reply target's computer without resuming or switching its session.
func (s core) startAgy(ctx context.Context, f FeishuFeatures, id, task string, target botTarget) {
	l := s.botLang(ctx)
	if !f.Agents {
		s.botNote(ctx, id, i18n.T(l, "assistant-feishu_cards.agents_off"))
		return
	}
	if task == "" {
		s.botNote(ctx, id, "/agy <"+i18n.T(l, "assistant-feishu_cards.what_to_do")+">")
		return
	}
	rt, err := s.resolveBotTarget(ctx, target)
	if err != nil {
		s.botNote(ctx, id, i18n.Localize(err, l))
		return
	}
	d, ok := s.h.Device(ctx, rt.Machine)
	if !ok {
		s.botNote(ctx, id, i18n.T(l, "assistant-feishu_cards.no_such_machine"))
		return
	}
	if !d.Online {
		s.botNote(ctx, id, i18n.T(l, "assistant-tasks.route_offline"))
		return
	}
	// Read the machine's verdicts without a session or a live model listing.
	cat, err := s.h.SessionModelCatalog(ctx, assistantwire.ChatModelQuery{
		Target: botTarget{Kind: targetPersona, MachineID: d.ID}, Lang: string(l),
	})
	if err != nil || !slices.ContainsFunc(cat.Choices, func(v proto.CombinationVerdict) bool {
		return v.Spec.Runtime == "agy" && v.Spec.Channel == proto.NativeChannel("agy") &&
			(v.Level == proto.CombinationAllowed || v.Level == proto.CombinationNotice)
	}) {
		s.botNote(ctx, id, i18n.T(l, "assistant-models.err_run_unavailable", i18n.Args{"launcher": "Antigravity"}))
		return
	}
	s.startAgentOn(ctx, d, map[string]any{
		"host": proto.HostAgy, "launcher": "agy", "runtime": "agy", "machine_id": d.ID,
		"cwd": proto.ExpandHome(rt.Session.Cwd, d.Home), "prompt": task,
	})
}

// botStartAgent starts a coding agent from the /start card and points the chat at it; mode is the form's permission
// mode (the workbench's field), "" the launcher's own. A non-nil error was already told to the owner as a note; it
// means no agent was started.
func (s core) botStartAgent(machine, cwd, prompt, mode string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	l := s.botLang(ctx)
	d, ok := s.h.Device(ctx, machine)
	if !ok {
		s.botSay(ctx, i18n.T(l, "assistant-feishu_cards.no_such_machine"))
		return assistantwire.ErrNoDevice
	}
	cwd = proto.ExpandHome(cwd, d.Home)
	params := map[string]any{"cwd": cwd, "prompt": prompt} // agents_start.go
	if slices.Contains(proto.PermissionModes, mode) {
		params["permission_mode"] = mode
	}
	return s.startAgentOn(ctx, d, params)
}

func (s core) startAgentOn(ctx context.Context, d assistantwire.Device, params map[string]any) error {
	l := s.botLang(ctx)
	prompt, _ := params["prompt"].(string)
	cwd, _ := params["cwd"].(string)
	pinned := params["host"] == proto.HostAgy
	if err := s.h.ApplyModel(ctx, "agent.new", params); err != nil {
		s.botSay(ctx, i18n.T(l, "assistant-feishu_cards.cannot_start", i18n.Args{"error": err.Error()}))
		return err
	}
	if pinned && (params["launcher"] != "agy" || params["runtime"] != "agy" || params["host"] != proto.HostAgy) {
		err := i18n.Err("assistant-models.err_run_unavailable", i18n.Args{"launcher": "Antigravity"})
		s.botSay(ctx, i18n.Localize(err, l))
		return err
	}
	var res struct{ Session proto.Session }
	var err error
	if res.Session, err = s.h.StartAgent(ctx, d.ID, params); err != nil {
		s.botSay(ctx, i18n.T(l, "assistant-feishu_cards.cannot_start", i18n.Args{"error": clip(oneLine(err.Error()), 200)}))
		return err
	}
	if cwd == "" {
		cwd = res.Session.Cwd
	}
	t := botTarget{Kind: targetAgent, MachineID: d.ID, SessionID: res.Session.SessionID}
	preferTab := s.h.UseHerdrTabName(ctx)
	label, secondary := s.h.SessionNamesAs(res.Session, preferTab)
	if label == "" || label == "." {
		label = cwd
	}
	label += " · " + d.Name
	s.setBotCurrent(t)
	c := botcard.NewCard(i18n.T(l, "assistant-feishu_cards.started"), botcard.Blue, i18n.T(l, "assistant-feishu_cards.started")).Subtitle(dotJoin(label, secondary)).
		Markdown(i18n.T(l, "assistant-feishu_cards.started_body", i18n.Args{"machine": botcard.EscapeMarkdown(d.Name), "dir": botcard.Code(cwd)}))
	if prompt != "" {
		c.Note(i18n.T(l, "assistant-feishu_cards.started_working"))
	}
	mid, err := s.botPost(ctx, "", c.AppendToLinks(s.openButton(ctx, d.ID, res.Session.SessionID)), "")
	if err != nil {
		s.logf("bots: started note: %v", err)
	}
	s.rememberBotThread(mid, t, label)
	if prompt != "" && mid != "" {
		botcard.FollowStart(ctx, &botMessage{s: s, id: mid}, t, label)
	}
	return nil
}
