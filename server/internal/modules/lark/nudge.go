package lark

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The nudge under a card nobody answered (#6084, docs/extensions/bots.md "Nudging a card nobody answered"): a card the Lark bot
// sent (a question, a plan, a permission) that has waited nudge_after without an answer gets one short reply under it,
// "Still waiting for you: …", so it reaches the user where they answer. Like the reply reminder (the core's
// agents_reply.go) it is a sweep once a minute over what waits (the core runs it, Layer.NudgeTick), rules only, costing
// no tokens; unlike it, it follows the card into Lark and does not need the card to have been seen.
//
// One nudge per card, ever: the card's record (botCardRef) keeps when it was nudged, so a restart does not nudge again.
// None for a card answered, dismissed or expired (its record is gone), or whose agent is gone. The hub's quiet hours
// (#5806) hold a nudge back: it goes out in the first sweep after them, if the card still waits.

// nudgeOldest: a card still unnudged this long after it was due is let go (the user left it), as the reply reminder's
// replyOldest.
const nudgeOldest = 24 * time.Hour

// A send that fails for a reason that may pass is tried again, at most nudgeMaxTries times in all and only within
// nudgeRetryWindow of the first: Feishu drops a repeated key only for about an hour, so a later try could land twice.
const (
	nudgeMaxTries    = 3
	nudgeRetryWindow = time.Hour
)

// A deadline nudge is independent of the ordinary nudge_after nudge. Half the
// remaining card lifetime usually gives the owner more time than the fixed
// margin; very short cards use the margin but never nudge in their first two
// minutes. A lifetime too short for that lower bound gets no deadline nudge.
const (
	deadlineNudgeMargin = 5 * time.Minute
	deadlineNudgeMinAge = 2 * time.Minute
)

func deadlineNudgeAt(created, expires time.Time) (time.Time, bool) {
	if created.IsZero() || expires.IsZero() {
		return time.Time{}, false
	}
	half := created.Add(expires.Sub(created) / 2)
	at := half
	if margin := expires.Add(-deadlineNudgeMargin); margin.Before(at) {
		at = margin
	}
	if youngest := created.Add(deadlineNudgeMinAge); youngest.After(at) {
		at = youngest
	}
	return at, at.Before(expires)
}

type nudgeKind int

const (
	ordinaryNudge nudgeKind = iota
	deadlineNudge
)

type dueNudge struct {
	id   string
	kind nudgeKind
}

func cardProgress(c botCard, kind nudgeKind) nudgeProgress {
	if kind == deadlineNudge {
		return c.DeadlineNudge
	}
	return nudgeProgress{NudgedAt: c.NudgedAt, SkippedAt: c.SkippedAt, Tries: c.Tries, TriedAt: c.TriedAt, MessageID: c.NudgeMessageID}
}

func setCardProgress(c *botCard, kind nudgeKind, p nudgeProgress) {
	if kind == deadlineNudge {
		c.DeadlineNudge = p
		return
	}
	c.NudgedAt, c.SkippedAt, c.Tries, c.TriedAt, c.NudgeMessageID = p.NudgedAt, p.SkippedAt, p.Tries, p.TriedAt, p.MessageID
}

func deadlineNudgeDue(c botCard, now time.Time) bool {
	if c.DeadlineNudge.Settled() {
		return false
	}
	at, ok := deadlineNudgeAt(c.At, c.Ix.ExpiresAt)
	// Do not exclude an expired stored deadline here. A paused prepared card
	// can resume with a later effective deadline; nudgeCard rechecks it live.
	return ok && !now.Before(at)
}

// nudgeAfterOf is the setting in the status, in minutes: the default when the hub did not say, 0 off.
func nudgeAfterOf(st FeishuStatus) time.Duration {
	n := assistantwire.NudgeAfterDefault
	if st.NudgeAfter != nil {
		n = *st.NudgeAfter
	}
	return time.Duration(max(n, 0)) * time.Minute
}

// nudgeTick nudges the cards that waited nudge_after, outside quiet hours. With no card kept it does nothing, not even
// asking the hub for the bot's status.
func (s core) nudgeTick(ctx context.Context) {
	b := s.fbot()
	b.mu.Lock()
	s.loadBotLocked(ctx)
	idle := !b.loaded || len(b.cards) == 0
	b.mu.Unlock()
	if idle {
		return
	}
	st, err := s.feishuStatusKept(ctx)
	if err != nil || !st.Ready || st.Owner == "" {
		return
	}
	after := nudgeAfterOf(st)
	b.mu.Lock()
	if !b.loaded {
		b.mu.Unlock()
		return
	}
	now := b.clock()
	if after <= 0 {
		if b.st.NudgeOffAt.IsZero() {
			b.st.NudgeOffAt = now
			s.saveBotStateLocked()
		}
		b.mu.Unlock()
		return
	}
	turnedOn := !b.st.NudgeOffAt.IsZero() // off before: what is already due is not a burst of nudges, it is let go
	if turnedOn {
		b.st.NudgeOffAt = time.Time{}
		s.saveBotStateLocked()
	}
	var due []dueNudge
	for id, c := range b.cards {
		if c.MessageID == "" {
			continue
		}
		if deadlineNudgeDue(c, now) {
			due = append(due, dueNudge{id: id, kind: deadlineNudge})
		}
		// A card left more than a day past its ordinary wait is let go (the user left it).
		if !c.NudgeSettled() && now.Sub(c.At) >= after && now.Sub(c.At) <= after+nudgeOldest {
			due = append(due, dueNudge{id: id, kind: ordinaryNudge})
		}
	}
	slices.SortFunc(due, func(x, y dueNudge) int {
		if order := b.cards[x.id].At.Compare(b.cards[y.id].At); order != 0 {
			return order
		}
		return int(x.kind - y.kind)
	})
	if turnedOn {
		for _, d := range due {
			c := b.cards[d.id]
			p := cardProgress(c, d.kind)
			p.SkippedAt = now
			setCardProgress(&c, d.kind, p)
			s.keepBotCardLocked(d.id, &c)
		}
		b.mu.Unlock()
		return
	}
	b.mu.Unlock()
	if len(due) == 0 {
		return
	}
	quiet, err := s.nudgeQuiet(ctx)
	if err != nil {
		s.logf("bots: nudge: quiet hours: %v", err)
		return
	}
	if quiet {
		return // still due after them: the first sweep outside them nudges
	}
	for _, d := range due {
		s.nudgeCard(ctx, d.id, st.Owner, d.kind)
	}
}

// nudgeQuiet says whether the user is in their quiet hours now (the hub's, notify.quiet).
func (s core) nudgeQuiet(ctx context.Context) (bool, error) {
	var res struct {
		Quiet bool `json:"quiet"`
	}
	if err := s.appCallTo(ctx, assistantwire.AppNotify, NotifyQuietGet, map[string]any{}, &res); err != nil {
		return false, err
	}
	return res.Quiet, nil
}

// nudgeCard nudges under the card of interaction id if it still waits and this
// kind of nudge has not settled. Every send re-reads the live card, so an answer,
// withdrawal, pause, replacement or extended deadline during the sweep wins.
func (s core) nudgeCard(ctx context.Context, id, owner string, kind nudgeKind) {
	ix, waiting, _ := s.botCardLook(ctx, id)
	if !waiting || ix.Private || s.h.AgentGone(ix) { // ended, private, or its agent went away
		return
	}
	expires := ix.ExpiresAt
	if kind == deadlineNudge {
		var waiting bool
		expires, waiting = s.h.ApprovalNudgeDeadline(ix)
		if !waiting {
			return
		}
	}
	b := s.fbot()
	b.mu.Lock()
	c, ok := b.cards[id] // read again: it may have been answered while the hub was asked
	if !ok || c.MessageID == "" || differentBotCardOccurrence(c.Ix, ix) || cardProgress(c, kind).Settled() {
		b.mu.Unlock()
		return
	}
	now := b.clock()
	if kind == deadlineNudge {
		at, ok := deadlineNudgeAt(c.At, expires)
		if !ok || now.Before(at) || !now.Before(expires) {
			b.mu.Unlock()
			return
		}
	}
	p := cardProgress(c, kind)
	if !p.TriedAt.IsZero() && now.Sub(p.TriedAt) > nudgeRetryWindow {
		// Feishu drops a repeated key only for about an hour: a send tried again later could land twice.
		p.SkippedAt = now
		setCardProgress(&c, kind, p)
		s.keepBotCardLocked(id, &c)
		b.mu.Unlock()
		return
	}
	if p.TriedAt.IsZero() {
		p.TriedAt = now
	}
	p.Tries++
	p.NudgedAt = now
	setCardProgress(&c, kind, p)
	s.keepBotCardLocked(id, &c) // marked before it is sent: a restart in between loses a nudge, never doubles one
	b.mu.Unlock()
	mid, err := s.botNudge(ctx, c, ix, owner, kind)
	if err == nil {
		if mid != "" {
			ended := s.interactionEnded(ix)
			kept := false
			b.mu.Lock()
			if cur, still := b.cards[id]; still && cur.MessageID == c.MessageID && !differentBotCardOccurrence(cur.Ix, ix) && !ended {
				p := cardProgress(cur, kind)
				p.MessageID = assistantwire.ChatMessageID(mid)
				setCardProgress(&cur, kind, p)
				s.keepBotCardLocked(id, &cur)
				kept = true
			}
			b.mu.Unlock()
			if !kept {
				// The interaction ended while the nudge card was in flight: close the newly posted card immediately
				// so it never stays dangling with active buttons.
				s.botCardDone(ctx, mid, ix, i18n.T(s.botLang(ctx), "assistant-feishu_cards.handled"))
			}
		}
		s.boardChanged() // its line on the waiting-for-you board says it was nudged
		return
	}
	s.logf("bots: nudge under card %s: %v", id, err)
	// Refused (the card or its chat is gone): nothing to nudge under. Otherwise it may not have gone out, and the next
	// sweep tries again under the same key, so one that did go out lands once, up to nudgeMaxTries and nudgeRetryWindow.
	giveUp := chatRefused(err) || botcard.MessageGone(err) || p.Tries >= nudgeMaxTries
	b.mu.Lock()
	if cur, still := b.cards[id]; still && cur.MessageID == c.MessageID && !differentBotCardOccurrence(cur.Ix, ix) {
		p := cardProgress(cur, kind)
		p.NudgedAt = time.Time{}
		if giveUp {
			p.SkippedAt = b.clock()
		}
		setCardProgress(&cur, kind, p)
		s.keepBotCardLocked(id, &cur)
	}
	b.mu.Unlock()
}

// botNudge replies under c with the nudge: in a topic group in the topic, @-mentioning the owner, which is what makes
// it reach them there; in the owner's private chat a plain reply, which notifies by itself. For outbound-write
// permission approvals, it sends an actionable reminder card carrying safe recipient/preview context, a direct open
// link, and inline Allow/Deny buttons tied to the same interaction_id (returning the posted card message ID so both
// cards settle together).
func (s core) botNudge(ctx context.Context, c botCard, ix proto.Interaction, owner string, kind nudgeKind) (string, error) {
	text := s.nudgeText(ctx, ix)
	to := feishuTarget{NoDetour: true} // under the card or nowhere: a card that was withdrawn is not nudged
	if c.ChatID != "" {
		to.ChatID, to.InThread = c.ChatID, true
	}
	if isOutboundPermissionNudge(ix) {
		l := s.botLang(ctx)
		v := s.h.AskView(ctx, ix)
		sensitive := s.h.AskSensitive(ctx, ix)
		card := permissionNudgeCard(l, ix, v, owner, c.ChatID != "", sensitive, text)
		return s.botPostTo(ctx, to, c.MessageID, card, text, nudgeKey(ix.ID, kind))
	}
	if c.ChatID != "" {
		text = feishuMention(owner) + " " + text
	}
	p := targetParams(to, map[string]any{"reply_to": c.MessageID, "text": text, "uuid": nudgeKey(ix.ID, kind)})
	return "", s.appCall(ctx, FeishuText, p, nil)
}

// feishuMention is a text message's @ of the user with open id (Feishu's text syntax, which the name inside the tag
// does not matter to: it shows the user's own).
func feishuMention(openID string) string {
	return `<at user_id="` + strings.NewReplacer(`"`, "", "<", "", ">", "").Replace(openID) + `"></at>`
}

// nudgeKey is the key one kind of card nudge goes out under, so a retry after an
// error lands once. Keep the ordinary key compatible with cards sent before the
// deadline nudge existed; the two kinds must not deduplicate each other.
func nudgeKey(id string, kind nudgeKind) string {
	what := "nudge:" + id
	if kind == deadlineNudge {
		what = "deadline-nudge:" + id
	}
	sum := sha256.Sum256([]byte(what))
	return "nudge-" + hex.EncodeToString(sum[:12])
}

// maxNudgeRunes is the one-line limit of a nudge, including its task/session context.
const (
	maxNudgeRunes   = 140
	nudgeWhereRunes = 32
)

// fitNudgeLine keeps a nudge on one line and within maxNudgeRunes. clip's ellipsis is one rune, so cutting at one
// less than the limit leaves room for it. Text already inside the limit is returned unchanged.
func fitNudgeLine(s string) string {
	s = oneLine(s)
	if len([]rune(s)) <= maxNudgeRunes {
		return s
	}
	return clip(s, maxNudgeRunes-1)
}

// nudgeText is the one line: what the card asks, in the user's language, and which task or session waits when the core
// knows one. Non-outbound permissions name the tool only, never the command or path it would run on; outbound-write
// permissions may also carry non-sensitive recipient/chat and short preview context.
func (s core) nudgeText(ctx context.Context, ix proto.Interaction) string {
	l := s.botLang(ctx)
	v := s.h.AskView(ctx, ix)
	where := askWhere(v, nudgeWhereRunes)
	what := ""
	switch ix.Kind {
	case proto.IxPermission:
		if ix.ToolName != "" {
			tool := strings.TrimSpace(v.Tool)
			if tool == "" {
				tool = s.h.IxToolName(ix)
			}
			if isOutboundPermissionNudge(ix) && !s.h.AskSensitive(ctx, ix) {
				target, preview := outboundNudgeContext(ix)
				if detail := outboundNudgeDetail(target, preview); detail != "" {
					if where != "" {
						return fitNudgeLine(i18n.T(l, "assistant-feishu_cards.nudge_permission_detail_with_where",
							i18n.Args{"where": where, "tool": tool, "detail": detail}))
					}
					return fitNudgeLine(i18n.T(l, "assistant-feishu_cards.nudge_permission_detail",
						i18n.Args{"tool": tool, "detail": detail}))
				}
			}
			if where != "" {
				return fitNudgeLine(i18n.T(l, "assistant-feishu_cards.nudge_permission_with_where",
					i18n.Args{"where": where, "tool": tool}))
			}
			return fitNudgeLine(i18n.T(l, "assistant-feishu_cards.nudge_permission", i18n.Args{"tool": tool}))
		}
	case proto.IxQuestion:
		what = firstQuestion(ix)
	case proto.IxPlan:
		what = ix.Plan
	case proto.IxScreen:
		what = i18n.T(l, "assistant-feishu_cards.screen_summary")
	case proto.IxElicitation:
		if ix.Elicitation != nil {
			what = ix.Elicitation.Message
		}
	}
	what = clip(oneLine(firstLine(what)), 100)
	if what == "" {
		if where != "" {
			return fitNudgeLine(i18n.T(l, "assistant-feishu_cards.nudge_bare_with_where", i18n.Args{"where": where}))
		}
		return fitNudgeLine(i18n.T(l, "assistant-feishu_cards.nudge_bare"))
	}
	if where != "" {
		return fitNudgeLine(i18n.T(l, "assistant-feishu_cards.nudge_with_where",
			i18n.Args{"where": where, "what": what}))
	}
	return fitNudgeLine(i18n.T(l, "assistant-feishu_cards.nudge", i18n.Args{"what": what}))
}

// cardNudged: the card asking interaction id was nudged under (the waiting-for-you board marks its row).
func (s core) cardNudged(id string) bool {
	b := s.fbot()
	b.mu.Lock()
	defer b.mu.Unlock()
	s.loadBotLocked(context.Background())
	return !b.cards[id].NudgedAt.IsZero() || !b.cards[id].DeadlineNudge.NudgedAt.IsZero()
}
