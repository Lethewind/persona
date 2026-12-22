package lark

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	pushTimeout   = 30 * time.Second
	mirrorRetry   = 30 * time.Second
	mirrorRetries = 3
)

// PushKeyed sends an ordinary push. A key keeps each piece idempotent. Only a failure worth retrying
// is returned to the caller.
func (l *Layer) PushKeyed(ctx context.Context, to assistantwire.SessionRef, title, body, key string, receipt assistantwire.LarkPushCopy) error {
	return l.chat().postPush(ctx, to, title, body, key, receipt, nil)
}

type todoReminderSend struct {
	todo         string
	private      bool
	pairing      assistantwire.LarkReminderPairing
	botAttempted bool
}

// TodoReminder retries just the Feishu copy of a claimed occurrence within the mirror's retry bounds.
// A delayed callback must not replay an ambiguous send after the provider's one-hour UUID retention.
func (l *Layer) TodoReminder(to assistantwire.SessionRef, reminder assistantwire.LarkReminder) {
	s := l.chat()
	runCtx, ok := s.beginPush()
	if !ok {
		return
	}
	defer s.t.workers.Done()
	expires := time.Now().Add(time.Hour).Round(0)
	send := &todoReminderSend{todo: reminder.Todo}
	at, scheduled := reminder.Schedule.Occurrence()
	key := ""
	if scheduled {
		// Identity is the occurrence and card index. Later reminders and other to-dos get independent keys.
		sum := sha256.Sum256([]byte(reminder.Todo + "\x00" + at.UTC().Format(time.RFC3339Nano)))
		key = "t" + hex.EncodeToString(sum[:16]) + ":"
	}
	for attempt := 0; time.Now().Before(expires); attempt++ {
		if runCtx.Err() != nil {
			return
		}
		ctx, cancel := context.WithTimeout(runCtx, pushTimeout)
		title, body, private := reminder.Copy(ctx)
		send.private = private
		err := s.postPush(ctx, to, title, body, key, assistantwire.LarkPushCopy{Delivered: reminder.Delivered}, send)
		cancel()
		if err == nil || botcard.Refused(err) {
			return
		}
		if attempt >= mirrorRetries || !scheduled {
			s.logf("bots: todo reminder: given up after %d tries: %v", attempt+1, err)
			return
		}
		if !waitPushRetry(runCtx, s.timing("mirror_retry")) || runCtx.Err() != nil || !reminder.Current() {
			return // stopped, or completed, deleted or re-armed while this occurrence waited
		}
	}
}

// pushStatus distinguishes an unknown status from an off bot. A temporary failure is never permission to post.
func (s core) pushStatus(ctx context.Context) (FeishuStatus, error) {
	st, err := s.feishuStatus(ctx)
	s.workbenchOn(st.Features, err == nil && st.Ready)
	if err != nil && s.h.Answered(err) {
		err = nil
	}
	return st, err
}

func (s core) postPush(ctx context.Context, to assistantwire.SessionRef, title, body, key string, receipt assistantwire.LarkPushCopy, reminder *todoReminderSend) error {
	st, err := s.pushStatus(ctx)
	if err != nil {
		return err
	}
	if !st.Ready || !st.Features.Pushes {
		return nil
	}
	if reminder != nil {
		if st.Owner == "" || st.PairedAt.IsZero() {
			return nil // no complete pairing identity authorizes a reminder
		}
		if reminder.pairing.Owner == "" {
			reminder.pairing = assistantwire.LarkReminderPairing{Owner: st.Owner, PairedAt: st.PairedAt}
		} else if reminder.pairing.Owner != st.Owner || !reminder.pairing.PairedAt.Equal(st.PairedAt) {
			return nil
		}
		ctx = assistantwire.WithLarkReminderPairing(ctx, reminder.pairing)
	}
	if receipt.Started != nil {
		receipt.Started()
	}
	// The body is laid out like the bot's answers. The push's title heads the first card, the open button goes under the last.
	lang := s.botLang(ctx)
	ctx = s.sendAs(ctx, "push", to.MachineID, to.SessionID)
	cards := answerCards(ctx, lang, s.linkNamer(ctx), body, false, nil, "", nil, nil)
	head := botcard.NewCard("", "", title)
	for i, ac := range cards {
		if i == 0 {
			// The push's title heads the card, blue (only to know), its kind as a tag. The body's heading and status remain.
			ac.card.Retitle("", title, botcard.Blue)
			ac.card.Config = head.Config
			kind := "assistant-feishu_cards.tag_notice"
			if reminder != nil {
				kind = "assistant-feishu_cards.tag_todo"
			}
			ac.card.Tag(i18n.T(lang, kind), botcard.Neutral)
		}
		// A generic space notice must not identify the private to-do through its navigation metadata.
		if i == len(cards)-1 && to.SessionID != "" {
			switch {
			case reminder == nil:
				ac.card.AppendToLinks(s.openButton(ctx, to.MachineID, to.SessionID))
			case !reminder.private:
				web := s.h.TodoLink(strings.TrimRight(st.PublicURL, "/"), reminder.todo)
				ac.card.AppendToLinks(s.h.OpenLinkButton(ctx, web))
			}
		}
	}
	if (reminder == nil || !reminder.botAttempted) && s.divertAnswer(ctx, assistantwire.NoticePush(), cards) {
		if receipt.Delivered != nil {
			receipt.Delivered()
		}
		return nil
	}
	var missing []int // the pieces that did not get out (1-based): said at the end
	var again error   // the first that may get out when sent again
	for i, ac := range cards {
		k := ""
		if key != "" {
			k = key + strconv.Itoa(i)
		}
		if reminder != nil {
			reminder.botAttempted = true
		}
		mid, err := s.botPostTo(ctx, feishuTarget{}, "", ac.card, ac.fallback, k)
		if err != nil {
			s.logf("bots: push: %v", err)
			// This is the owner's own DM: only 311176 proves that recipient invalid. 230006/230013 are
			// attributed only by the explicit todo-topic send path, not as evidence about an external contact here.
			if reminder != nil && botcard.RecipientInvalidCode(err) == 311176 {
				s.h.ReportTodoRecipientInvalid(ctx, reminder.todo, 311176)
			}
			var refused *rpc.Error
			if reminder != nil && errors.As(err, &refused) && refused.Code == assistantwire.CodeChatDenied {
				return nil // the actual route definitively rejected the original pairing
			}
			if again == nil && !botcard.Refused(err) {
				again = err
			}
			if i == 0 {
				return again // nothing went out, so the turn-end mirror can still deliver the turn
			}
			missing = append(missing, i+1)
			continue
		}
		if i == 0 && receipt.Delivered != nil {
			receipt.Delivered()
		}
		if to.SessionID != "" {
			target := botTarget{Kind: targetPersona, MachineID: to.MachineID, SessionID: to.SessionID}
			if reminder != nil && !reminder.private {
				target.TodoID = reminder.todo
			}
			s.rememberBotThread(mid, target, title)
		}
	}
	if reminder == nil && len(missing) > 0 && (key == "" || again == nil) {
		s.botSay(ctx, missingPiecesNote(lang, missing))
	}
	return again
}

func (s core) divertAnswer(ctx context.Context, kind assistantwire.NoticeKind, cards []botAnswerCard) bool {
	cs, fs := answerCardParts(cards)
	return s.divertNotices(ctx, kind, cs, fs)
}

// Mirror lays out and sends a turn that ended without being asked for in Feishu.
func (l *Layer) Mirror(ctx context.Context, to assistantwire.LarkMirror, lang i18n.Lang, turn assistantwire.LarkMirrorTurn) {
	s := l.chat()
	foot := ""
	if turn.Asked != "" && to.Main {
		foot = i18n.T(lang, "assistant-feishu_cards.asked_elsewhere", i18n.Args{"asked": turn.Question})
	}
	cards := answerCards(ctx, lang, s.linkNamer(ctx), turn.Answer, false, nil, foot, nil, nil)
	s.finishMirrorCards(ctx, cards, to.SessionRef, strings.TrimSpace(oneLine(to.Label)), turn.Answer)
	// Two turns that asked and answered alike still need independent keys.
	sum := sha256.Sum256([]byte(to.MachineID + "\x00" + to.SessionID + "\x00" + turn.Turn + "\x00" + turn.Asked + "\x00" + turn.Answer))
	s.postMirror(ctx, mirrorSend{to: to, lang: lang, cards: cards, key: "m" + hex.EncodeToString(sum[:8])}, 0)
}

// Use the source label once, as a missing header or as attribution on the last card.
func (s core) finishMirrorCards(ctx context.Context, cards []botAnswerCard, to assistantwire.SessionRef, label, answer string) {
	if len(cards) == 0 {
		return
	}
	first, last := cards[0].card, cards[len(cards)-1].card
	if first.Header == nil && label != "" {
		color := botcard.Blue
		if strings.HasPrefix(strings.TrimSpace(answer), "API Error:") {
			color = botcard.Orange
		}
		first.Header = botcard.NewCard(clip(label, 50), color, "").Header
	} else if label != "" {
		last.Note(label)
	}
	last.AppendToLinks(s.openButton(ctx, to.MachineID, to.SessionID))
}

// MirrorPost sends briefing cards already laid out by Core, using the same send and retry policy as a turn mirror.
func (l *Layer) MirrorPost(ctx context.Context, to assistantwire.LarkMirror, lang i18n.Lang, cards []*botcard.Card, fallbacks []string, key string, sent func()) {
	out := make([]botAnswerCard, len(cards))
	for i, card := range cards {
		out[i] = botAnswerCard{card: card, fallback: fallbacks[i]}
	}
	l.chat().postMirror(ctx, mirrorSend{to: to, lang: lang, cards: out, key: key, sent: sent}, 0)
}

// mirrorSend keeps the rendered cards and keys across retry attempts.
type mirrorSend struct {
	to    assistantwire.LarkMirror
	lang  i18n.Lang
	cards []botAnswerCard
	key   string
	sent  func()
	// runCtx is nonnil when a registered retry parent can hand off to the next continuation.
	runCtx context.Context
}

// The hub lists the paired DM alongside the groups. An explicit group target never selects the DM.
func mirrorGroupAllowed(st FeishuStatus, to assistantwire.LarkMirror) bool {
	chat := string(to.ThreadChatID)
	// With an older status, a new top-level post needs positive group evidence.
	known := to.ThreadID != "" || st.OwnerChatID != "" || st.HomeChat == chat || st.TopicTodoModes[chat].Valid() || st.TopicSpaces[chat] != ""
	return !to.Main && st.Ready && known && chat != "" && to.ThreadChatID != st.OwnerChatID && slices.Contains(st.Chats, chat)
}

// postMirror sends each card with a stable key. If the first fails temporarily, the same cards go again
// within the retry budget. Later pieces that fail are named at the end.
func (s core) postMirror(ctx context.Context, m mirrorSend, attempt int) {
	kind := "task"
	if m.to.Main {
		kind = "sync"
	}
	ctx = s.sendAs(ctx, kind, m.to.MachineID, m.to.SessionID)
	chatID, threadID := string(m.to.ThreadChatID), string(m.to.ThreadID)
	group := chatID != ""
	postTo := feishuTarget{ChatID: chatID, InThread: group && threadID != "", NoDetour: group}
	replyTo := ""
	if group {
		st, err := s.feishuStatusKept(ctx)
		if err != nil || !mirrorGroupAllowed(st, m.to) {
			s.logf("bots: mirror to group %s unavailable (%v)", chatID, err)
			return
		}
		if postTo.InThread {
			replyTo = s.topicMessage(ctx, chatID, threadID)
			if replyTo == "" && strings.HasPrefix(threadID, "om_") {
				replyTo = threadID
			}
			if replyTo == "" {
				s.logf("bots: mirror to thread %s/%s: no anchor message known to reply to", chatID, threadID)
				return
			}
		}
	} else if !m.to.Main && s.divertAnswer(ctx, assistantwire.NoticeTask(), m.cards) {
		// A scheduled task's result can go to a notifications companion. Main turns stay in the chat where a reply continues them.
		if m.sent != nil {
			m.sent()
		}
		return
	}
	target := botTarget{Kind: targetPersona, MachineID: m.to.MachineID, SessionID: m.to.SessionID}
	var missing []int
	for i, ac := range m.cards {
		mid, err := s.botPostTo(ctx, postTo, replyTo, ac.card, ac.fallback, m.key+strconv.Itoa(i))
		if err != nil {
			s.logf("bots: mirror: %v", err)
			if group && botcard.MessageGone(err) {
				s.forgetTopicMessage(ctx, chatID, threadID, replyTo)
				return
			}
			if i == 0 {
				// The rest would read as an answer without its beginning.
				if botcard.Refused(err) || attempt >= mirrorRetries {
					s.logf("bots: mirror: given up after %d tries", attempt+1)
					return
				}
				s.retryMirror(m, attempt+1)
				return
			}
			missing = append(missing, i+1)
			continue
		}
		s.rememberBotThread(mid, target, m.to.Label) // a reply to any of them goes to this conversation
		if group && threadID != "" {
			s.rememberTopicMessage(ctx, chatID, threadID, mid)
		}
		if group && i == 0 {
			// A top-level send returns a root ID. Keep all later cards and notes under it.
			s.rememberTopicSession(ctx, chatID, cmp.Or(threadID, mid), target, m.to.Label)
			replyTo, postTo.InThread = cmp.Or(replyTo, mid), true
		}
		if i == 0 && m.sent != nil {
			m.sent()
		}
		if group && replyTo == "" {
			s.logf("bots: group mirror missing root message ID")
			return // success acknowledged, but no parent for the remaining cards
		}
	}
	if len(missing) > 0 {
		s.botNoteTo(ctx, postTo, replyTo, missingPiecesNote(m.lang, missing))
	}
}

// beginPush binds a background push to the layer's lifetime and Wait barrier.
// Registration comes first: Wait either tracks the push or a canceled push rolls back without invoking callbacks.
func (s core) beginPush() (context.Context, bool) {
	ctx := s.runBaseCtx()
	s.t.workers.Add(1)
	if ctx.Err() != nil {
		s.t.workers.Done()
		return ctx, false
	}
	return ctx, true
}

// waitPushRetry waits for the next attempt without detaching it from shutdown.
func waitPushRetry(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

// retryMirror consumes the same bounded retry slots for status transport failures as for failed posts.
func (s core) retryMirror(m mirrorSend, attempt int) {
	if m.runCtx == nil {
		ctx, ok := s.beginPush()
		if !ok {
			return
		}
		m.runCtx = ctx
	} else {
		if m.runCtx.Err() != nil {
			return
		}
		// Register the child before the parent's deferred Done so the wait barrier never observes a gap.
		s.t.workers.Add(1)
	}
	runCtx := m.runCtx
	go func() {
		defer s.t.workers.Done()
		if !waitPushRetry(runCtx, s.timing("mirror_retry")) {
			return
		}
		ctx, cancel := context.WithTimeout(runCtx, pushTimeout)
		defer cancel()
		st, err := s.pushStatus(ctx)
		if err != nil {
			s.logf("bots: mirror retry status: %v", err)
			if attempt < mirrorRetries {
				s.retryMirror(m, attempt+1)
			}
			return
		}
		if runCtx.Err() != nil {
			return
		}
		f := st.Features
		group := m.to.ThreadChatID != ""
		if group && !mirrorGroupAllowed(st, m.to) {
			return
		}
		if !st.Ready || m.to.Main && !f.Sync || !m.to.Main && !group && !f.Pushes {
			return
		}
		if m.to.StillDue(ctx, f.Pushes || group) {
			s.postMirror(ctx, m, attempt)
		}
	}()
}

// AgentDone posts the one Feishu card for a background Agent's finished turn. High-priority endings
// (failed, blocked, or awaiting a reply) go out whenever pushes are on; ordinary completions stay
// off the bot DM unless agent_done is explicitly enabled too.
func (l *Layer) AgentDone(to assistantwire.SessionRef, view func(context.Context) (assistantwire.LarkAgentDone, bool)) {
	s := l.chat()
	runCtx, ok := s.beginPush()
	if !ok {
		return
	}
	defer s.t.workers.Done()
	ctx, cancel := context.WithTimeout(s.sendAs(runCtx, "agent_done", to.MachineID, to.SessionID), pushTimeout)
	defer cancel()
	f, ready := s.feishuFeatures(ctx)
	if !ready || !f.Pushes || runCtx.Err() != nil {
		return
	}
	v, ok := view(ctx)
	if !ok || runCtx.Err() != nil {
		return
	}
	// A normal completion (not failed, blocked, or asking the owner) stays off the bot DM by default
	// so routine background completions do not drown out interruptions; when opted in via agent_done
	// it joins the window's digest card. It also closes any open blocked-card episode so a later
	// block starts a fresh card.
	if !v.Failed && !v.Blocked && !v.AwaitsReply {
		l.blocks.retire(to)
		if !f.AgentDone {
			return
		}
		l.digestAgentDone(ctx, to, v)
		return
	}
	// A genuine failure must never be coalesced or delayed: post the red card immediately and close
	// the session's waiting-card episode.
	if v.Failed {
		l.blocks.retire(to)
		l.postAgentDoneCard(ctx, to, v)
		return
	}
	// Blocked / awaiting-reply endings repeat for a stuck supervisor: identical repeats edit one
	// card in place; the first and any changed state post immediately.
	l.blocks.wait(ctx, to, v)
}

// postAgentDoneCard sends the ordinary full agent_done card immediately and binds its reply thread.
// Failures use this helper; the coalescer keeps its own post path so it can retain the returned card ID.
func (l *Layer) postAgentDoneCard(ctx context.Context, to assistantwire.SessionRef, v assistantwire.LarkAgentDone) {
	s := l.chat()
	card, fallback := agentDoneCard(s.botLang(ctx), v, s.openButton(ctx, to.MachineID, to.SessionID))
	mid, err := s.botPost(ctx, "", card, fallback)
	if err != nil {
		s.logf("bots: agent done: %v", err)
		return
	}
	// A reply to the card talks to that agent, as with one picked with /agents.
	s.rememberBotThread(mid, botTarget{Kind: targetAgent, MachineID: to.MachineID, SessionID: to.SessionID}, v.ThreadTitle)
}

// agentDoneClip bounds the result text in a background agent's finished card; the rest is read in the app, so the
// notice is always one card. agentDoneLead is about how much of it shows open, the rest folded under it.
const (
	agentDoneClip = 1000
	agentDoneLead = 300
)

// agentDoneState is a finished turn's card from Core's structured outcome flags: its title without
// the push's status mark (stripped only when that structured state is active), the header's colour
// and the tag that says the state — failed or cut off red, blocked or asking the owner orange, done
// green.
func agentDoneState(v assistantwire.LarkAgentDone) (title, color, tag string) {
	switch {
	case v.Failed:
		return strings.TrimSpace(strings.TrimPrefix(v.Head, "⚠️")), botcard.Red, "assistant-feishu_cards.agent_tag_failed"
	case v.Blocked:
		return strings.TrimSpace(strings.TrimPrefix(v.Head, "⏳")), botcard.Orange, "assistant-feishu_cards.agent_tag_blocked"
	case v.AwaitsReply:
		return v.Head, botcard.Orange, "assistant-feishu_cards.agent_tag_asks"
	}
	return v.Head, botcard.Green, "assistant-feishu_cards.agent_tag_done"
}

// leadAndRest cuts Markdown at the first paragraph break past n runes outside code: what shows open and what is folded
// ("" when there is no such break). A fenced block closes only on a line with its opener's character, a run at least
// as long and nothing but whitespace after it (CommonMark), so a shorter look-alike inside it stays code (#12498).
func leadAndRest(md string, n int) (lead, rest string) {
	lines := strings.Split(md, "\n")
	runes, fence := 0, "" // fence: the open block's opening run, "" outside code
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if fence != "" {
			if run := fenceRun(t); run != "" && run[0] == fence[0] && len(run) >= len(fence) && len(run) == len(t) {
				fence = ""
			}
		} else if run := fenceRun(t); run != "" {
			fence = run
		} else if t == "" && runes >= n && i < len(lines)-1 {
			if r := strings.TrimSpace(strings.Join(lines[i+1:], "\n")); r != "" {
				return strings.TrimSpace(strings.Join(lines[:i], "\n")), r
			}
		}
		runes += len([]rune(line))
	}
	return md, ""
}

// fenceRun is the run of three or more backticks or tildes a trimmed line starts with, "" when it starts none.
func fenceRun(t string) string {
	if !strings.HasPrefix(t, "```") && !strings.HasPrefix(t, "~~~") {
		return ""
	}
	end := 3
	for end < len(t) && t[end] == t[0] {
		end++
	}
	return t[:end]
}

// sanitizeAgentDoneBody strips leading single-line heading, blockquote, and GitHub alert markers from
// single-line LastText snippets so Feishu CardKit does not render a 200-char summary as an oversized heading.
func sanitizeAgentDoneBody(text string) string {
	if strings.Contains(text, "\n") {
		return text
	}
	s := strings.TrimSpace(text)
	for {
		prev := s
		// Strip ATX heading markers (# through ###### followed by whitespace).
		trimmed := strings.TrimLeft(s, "#")
		if len(trimmed) < len(s) && len(s)-len(trimmed) <= 6 && (trimmed == "" || trimmed[0] == ' ' || trimmed[0] == '\t') {
			s = strings.TrimSpace(trimmed)
		}
		if strings.HasPrefix(s, ">") {
			s = strings.TrimSpace(strings.TrimPrefix(s, ">"))
		}
		upper := strings.ToUpper(s)
		for _, marker := range []string{"[!NOTE]", "[!TIP]", "[!IMPORTANT]", "[!WARNING]", "[!CAUTION]"} {
			if strings.HasPrefix(upper, marker) {
				s = strings.TrimSpace(s[len(marker):])
				break
			}
		}
		if s == prev {
			break
		}
	}
	return s
}

// agentDoneCard is a background agent's finished card and its plain-text fallback: the push's view,
// and open (the conversation's button, nil without a web address) as its one button.
func agentDoneCard(l i18n.Lang, v assistantwire.LarkAgentDone, open botcard.Button) (*botcard.Card, string) {
	clean := sanitizeAgentDoneBody(v.Text)
	title, color, tag := agentDoneState(v)
	note := func(clipped bool) string {
		n := i18n.T(l, "assistant-feishu_cards.agent_done_note", i18n.Args{"place": v.Place})
		if v.Secondary != "" {
			n = v.Secondary + "\n" + n
		}
		if clipped {
			n = i18n.T(l, "assistant-feishu_cards.only_beginning") + "\n" + n
		}
		return n
	}
	limit := agentDoneClip
	hint := i18n.T(l, "assistant-feishu_cards.agent_done_reply_hint")
	if open != nil {
		open["type"] = botcard.Primary // the one thing to do with it, besides replying
	}
	var (
		card    *botcard.Card
		body    string
		clipped bool
	)
	for { // a chart-laden answer can render wide: halve the body until the card fits Feishu's limit
		body = clip(clean, limit)
		clipped = len([]rune(clean)) > limit
		lead, rest := leadAndRest(body, agentDoneLead)
		card = botcard.NewCard(title, color, title).Subtitle(dotJoin(i18n.T(l, "assistant-feishu_cards.agent_done_note", i18n.Args{"place": v.Place}), v.Secondary)).
			Tag(i18n.T(l, tag), color).Markdown(botcard.CardMarkdown(lead)).
			Panel(i18n.T(l, "assistant-feishu_cards.agent_done_more"), false, botcard.CardMarkdown(rest))
		meta := []string{botcard.EscapeMarkdown(hint)}
		if clipped {
			meta = append([]string{botcard.EscapeMarkdown(i18n.T(l, "assistant-feishu_cards.only_beginning"))}, meta...)
		}
		card.Meta(meta...).Buttons(open)
		if len(card.JSON()) <= assistantwire.AnswerCardMaxBytes || limit <= agentDoneClip/8 {
			break
		}
		limit /= 2
	}
	fallback := fallbackText.Replace(v.Head) + "\n\n" + fallbackText.Replace(body) + "\n" + fallbackText.Replace(note(clipped)) +
		"\n" + fallbackText.Replace(hint)
	return card, strings.TrimSpace(fallback)
}
