package inboxcontext

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ReplyGuard binds a direct reply to the reply suggestion its sender saw (expected_suggestion_version of
// POST /api/v1/inbox/{id}/reply). It only refuses sends: a request without the field has no guard (nil) and behaves as
// before. The root checks it when the request comes in and again under the item's send lock, just before the send.
type ReplyGuard struct {
	version   int
	extension bool
	refuse    ReplyRefusals
}

// ReplyRefusals are the root's errors a guard refuses a send with, so each keeps its existing status, code and sentence.
type ReplyRefusals struct {
	gone, done, stale, moved, mailMoved, hidden error
}

// NewReplyRefusals captures the root error values.
func NewReplyRefusals(gone, done, stale, moved, mailMoved, hidden error) ReplyRefusals {
	return ReplyRefusals{gone: gone, done: done, stale: stale, moved: moved, mailMoved: mailMoved, hidden: hidden}
}

type replyGuardKey struct{}

// BindReplyGuard attaches the guard of a request naming version to ctx. Zero (the field absent or null) attaches
// nothing; a negative version answers 400 and returns false.
func BindReplyGuard(ctx context.Context, w http.ResponseWriter, r *http.Request, version int, refuse ReplyRefusals) (context.Context, bool) {
	switch {
	case version < 0:
		apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish("inbox-errors.suggestion_version_invalid"))
		return ctx, false
	case version == 0:
		return ctx, true
	}
	return context.WithValue(ctx, replyGuardKey{}, &ReplyGuard{version: version, extension: IsExtensionRequest(r), refuse: refuse}), true
}

// ReplyGuardFrom is the guard on ctx, nil for none.
func ReplyGuardFrom(ctx context.Context) *ReplyGuard {
	g, _ := ctx.Value(replyGuardKey{}).(*ReplyGuard)
	return g
}

// Extension reports an extension's request, which also has to pass the fail-closed ai_visible rule.
func (g *ReplyGuard) Extension() bool { return g.extension }

// Binds reports whether a kept send of the suggestion at version may answer this request. Without a guard any may.
func (g *ReplyGuard) Binds(version int) bool { return g == nil || g.version == version }

// ReplyState is what a guard checks of the live item. The caller reads it under the Inbox's lock.
type ReplyState struct {
	filed, present, handback, moved, mail bool
	version                               int
	kind                                  string
}

// NewReplyState is a live item with no suggestion; filed says it is no longer open.
func NewReplyState(filed bool) ReplyState { return ReplyState{filed: filed} }

// Suggested adds the current suggestion; ready is false for one whose publication did not complete.
func (s ReplyState) Suggested(version int, kind string, handback, ready bool) ReplyState {
	s.present, s.version, s.kind, s.handback = ready, version, kind, handback
	return s
}

// Moved says the conversation is no longer where the suggestion was written, or that the suggestion does not say where
// that was (it cannot show nothing moved); mail picks the mail refusal.
func (s ReplyState) Moved(mail bool) ReplyState {
	s.moved, s.mail = true, mail
	return s
}

// Check is why the live item (nil: gone) no longer matches what the sender saw, or nil. hidden says the visibility
// settings now keep it from this send.
func (g *ReplyGuard) Check(s *ReplyState, hidden bool) error {
	switch {
	case s == nil:
		return g.refuse.gone
	case s.filed:
		return g.refuse.done
	case inboxsend.CheckDraftVersion(inboxsend.NewDraftVersion(s.present, s.version, s.kind, s.handback, g.version, true)).Stale():
		return g.refuse.stale
	case hidden:
		return g.refuse.hidden
	case s.moved && s.mail:
		return g.refuse.mailMoved
	case s.moved:
		return g.refuse.moved
	}
	return nil
}

// receipt names one guarded send: the suggestion it answered, the caller's id for it and what it said.
func (g *ReplyGuard) receipt(clientID, text string, changes any) string {
	moves, _ := json.Marshal(changes)
	return strconv.Itoa(g.version) + "\x00" + clientID + "\x00" + text + "\x00" + string(moves)
}

// Remember records on the item's send lease, which the caller holds, that this guarded send went out. Sending consumes
// the suggestion, so without the record a retry of a delivered reply would be refused as never sent.
func (g *ReplyGuard) Remember(l *inboxsend.Lease, clientID, text string, changes any) {
	if g != nil {
		l.Remember(g.receipt(clientID, text, changes))
	}
}

// Delivered reports whether this same guarded send already went out; the caller holds the lease.
func (g *ReplyGuard) Delivered(l *inboxsend.Lease, clientID, text string, changes any) bool {
	return g != nil && l.Remembers(g.receipt(clientID, text, changes))
}

// DeliveredAfterWait is Delivered for a caller that does not hold the lease: a send still out, which may be this
// one's first try, is waited for.
func (g *ReplyGuard) DeliveredAfterWait(l *inboxsend.Lease, clientID, text string, changes any) bool {
	l.Lock()
	defer l.Unlock()
	return g.Delivered(l, clientID, text, changes)
}

// ForAttempt is err as a reserved suggestion send records it: an item filed or gone meanwhile is a stale suggestion,
// a send known not to have gone out rather than one in doubt.
func (g *ReplyGuard) ForAttempt(reserved bool, err error) error {
	if reserved && (errors.Is(err, g.refuse.done) || errors.Is(err, g.refuse.gone)) {
		return g.refuse.stale
	}
	return err
}

// WriteStale answers a guarded reply whose suggestion is gone or replaced: 409 suggestion_stale, nothing sent. It
// reports false, writing nothing, without a guard or for another error.
func (g *ReplyGuard) WriteStale(w http.ResponseWriter, err error) bool {
	if g == nil || !errors.Is(err, g.refuse.stale) {
		return false
	}
	apierr.WriteBody(w, http.StatusConflict, map[string]any{"code": "suggestion_stale",
		"error": i18n.T(i18n.OfWriter(w), "assistant-inbox.suggestion_stale"), "retryable": false, "delivered": "none"})
	return true
}
