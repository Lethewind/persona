package a2ahop

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/proto"
)

type holdInTurnDepsStub struct {
	Deps
	quoteCalls int
	relayCalls int
}

func (d *holdInTurnDepsStub) QuoteWords(context.Context, any) any {
	d.quoteCalls++
	return "quoted"
}

func (d *holdInTurnDepsStub) RelayText(Conv, any) string {
	d.relayCalls++
	return "relayed quote"
}

func (d *holdInTurnDepsStub) PhysicalDevices() any { return nil }

func (d *holdInTurnDepsStub) QueueFind(string, func(Conv) bool) (Conv, bool) { return Conv{}, false }

func TestHoldConversationInTurnSkipsTaintedQuote(t *testing.T) {
	now := time.Now().UTC()
	book := &inturn.Book[inTurnNote]{}
	deps := &holdInTurnDepsStub{}
	eng := New(deps, nil, book)

	taintedQuote := relayMsg{
		OnceID: "msg-tainted",
		Tool:   "conversation_send",
		Text:   "check this quote",
		At:     now,
		Quote:  map[string]any{"id": "q1"},
		ContentTaint: &proto.ContentTaint{
			SourceClass: proto.TaintSourceInbox,
			Origin:      "inbox:email",
			Hops:        2,
		},
	}
	eng.HoldConversationInTurn(t.Context(), "box-1", "leader-1", taintedQuote)
	if book.HasMatching("leader-1", nil) {
		t.Fatal("tainted quote must not be held in a2aInTurn")
	}
	if eng.PendingInTurn("leader-1", nil) {
		t.Fatal("PendingInTurn must stay false for skipped tainted quote")
	}
	if deps.quoteCalls != 0 || deps.relayCalls != 0 {
		t.Fatalf("expected no quote/relay rendering for tainted quote, got quote=%d relay=%d", deps.quoteCalls, deps.relayCalls)
	}
	if taintedQuote.readyInTurn(now) {
		t.Fatal("tainted message must not be readyInTurn")
	}
	taintedPlain := relayMsg{
		OnceID:       "msg-tainted-plain",
		Tool:         "conversation_send",
		Text:         "plain tainted",
		At:           now,
		ContentTaint: taintedQuote.ContentTaint,
	}
	if taintedPlain.readyInTurn(now) {
		t.Fatal("plain tainted message must not be readyInTurn")
	}

	cleanPlain := relayMsg{OnceID: "msg-clean-plain", Tool: "conversation_send", Text: "clean", At: now}
	if !cleanPlain.readyInTurn(now) {
		t.Fatal("clean conversation_send message must be readyInTurn")
	}
	cleanQuote := relayMsg{
		OnceID: "msg-clean",
		Tool:   "conversation_send",
		Text:   "clean quote",
		At:     now,
		Quote:  map[string]any{"id": "q2"},
	}
	eng.HoldConversationInTurn(t.Context(), "box-1", "leader-1", cleanQuote)
	if !book.HasMatching("leader-1", nil) || !eng.PendingInTurn("leader-1", nil) {
		t.Fatal("clean quote must be held in a2aInTurn")
	}
	if deps.quoteCalls != 1 || deps.relayCalls != 1 {
		t.Fatalf("expected 1 quote/relay render for clean quote, got quote=%d relay=%d", deps.quoteCalls, deps.relayCalls)
	}
}
