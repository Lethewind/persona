package durablehistory

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Review thread r4979538310: a generation-switch full replacement whose new generation has an empty
// committed prefix must still atomically replace the old generation (clearing its coverage and stored
// items/navigation). The uncommitted projection items of the new generation must not be persisted.
func TestReviewRememberGenerationSwitchEmptyCommitClearsOld(t *testing.T) {
	c, _, node, st := newDeltaFixture(t)
	ctx := t.Context()

	if err := st.PutConversationPage(ctx, db.ConversationPage{
		MachineID: "pc", SessionID: "s1", History: "h-old", Revision: 100,
		FromSeq: 0, ThroughSeq: 6, Tail: true, Items: deltaItems(6),
	}); err != nil {
		t.Fatal(err)
	}
	prev, err := st.ConversationHistory(ctx, "pc", "s1")
	if err != nil || prev == nil {
		t.Fatalf("seed old generation: %v", err)
	}

	node.setAnswer(func(context.Context, Params) (any, error) {
		return Page{History: "h-new"}, nil
	})

	commitZero := 0
	fromZero, toTwo := 0, 2
	page := Page{
		History:        "h-new",
		Items:          []proto.Item{deltaNewItem(1, "proj-one"), deltaNewItem(2, "proj-two")},
		FromSeq:        &fromZero,
		ToSeq:          &toTwo,
		CommittedToSeq: &commitZero,
	}
	if err := c.Remember(ctx, st, "pc", "s1", prev, Params{SessionID: "s1"}, page, 101); err != nil {
		t.Fatalf("generation switch with empty committed prefix must persist the replacement: %v", err)
	}

	h, err := st.ConversationHistory(ctx, "pc", "s1")
	if err != nil || h == nil {
		t.Fatalf("history missing after switch: %v", err)
	}
	if h.History != "h-new" {
		t.Fatalf("history generation = %q, want h-new", h.History)
	}
	if logread.Covers(h.Coverage, 1, 6) || logread.Covers(h.Coverage, 0, 6) {
		t.Fatalf("old generation coverage must be cleared, got %+v", h.Coverage)
	}
	if n := len(st.items[searchKey{"pc", "s1"}]); n != 0 {
		t.Fatalf("old items and uncommitted projections must not be stored, got %d rows", n)
	}
	if h.TailSeq != nil {
		t.Fatalf("tail_seq must be cleared for the new uncommitted generation, got %d", *h.TailSeq)
	}
}

func seedH2ForEmptySwitch(t *testing.T, st *pageStore) *db.ConversationHistory {
	t.Helper()
	if err := st.PutConversationPage(t.Context(), db.ConversationPage{
		MachineID: "pc", SessionID: "s1", History: "h2", Revision: 200,
		FromSeq: 0, ThroughSeq: 6, Tail: true, Items: deltaItems(6),
	}); err != nil {
		t.Fatal(err)
	}
	prev, err := st.ConversationHistory(t.Context(), "pc", "s1")
	if err != nil || prev == nil {
		t.Fatalf("seed h2 generation: %v", err)
	}
	return prev
}

func assertH2Intact(t *testing.T, st *pageStore) {
	t.Helper()
	h, err := st.ConversationHistory(t.Context(), "pc", "s1")
	if err != nil || h == nil {
		t.Fatalf("h2 history missing: %v", err)
	}
	if h.History != "h2" {
		t.Fatalf("history generation = %q, want h2", h.History)
	}
	if !logread.Covers(h.Coverage, 0, 6) {
		t.Fatalf("h2 coverage must remain intact, got %+v", h.Coverage)
	}
	if h.TailSeq == nil || *h.TailSeq != 6 {
		t.Fatalf("h2 tail_seq = %v, want 6", h.TailSeq)
	}
	if n := len(st.items[searchKey{"pc", "s1"}]); n != 6 {
		t.Fatalf("h2 items = %d rows, want 6", n)
	}
}

func emptySwitchH1Page() Page {
	commitZero := 0
	fromZero, toTwo := 0, 2
	return Page{
		History:        "h1",
		Items:          []proto.Item{deltaNewItem(1, "stale-one"), deltaNewItem(2, "stale-two")},
		FromSeq:        &fromZero,
		ToSeq:          &toTwo,
		CommittedToSeq: &commitZero,
	}
}

func TestReviewRememberStaleEmptyGenerationSwitchRejected(t *testing.T) {
	c, _, node, st := newDeltaFixture(t)
	prev := seedH2ForEmptySwitch(t, st)
	node.setAnswer(func(context.Context, Params) (any, error) {
		return Page{History: "h2"}, nil
	})

	err := c.Remember(t.Context(), st, "pc", "s1", prev, Params{SessionID: "s1"}, emptySwitchH1Page(), 201)
	if !errors.Is(err, db.ErrConversationHistoryChanged) {
		t.Fatalf("stale empty generation switch err = %v, want ErrConversationHistoryChanged", err)
	}
	assertH2Intact(t, st)
}

func TestReviewRememberEmptyGenerationSwitchProbeErrorFailsClosed(t *testing.T) {
	c, _, node, st := newDeltaFixture(t)
	prev := seedH2ForEmptySwitch(t, st)
	probeErr := errors.New("node offline")
	node.setAnswer(func(context.Context, Params) (any, error) {
		return nil, probeErr
	})

	err := c.Remember(t.Context(), st, "pc", "s1", prev, Params{SessionID: "s1"}, emptySwitchH1Page(), 201)
	if !errors.Is(err, probeErr) {
		t.Fatalf("empty generation switch probe err = %v, want %v", err, probeErr)
	}
	assertH2Intact(t, st)
}

func TestReviewRememberEmptyGenerationSwitchEmptyProbeFailsClosed(t *testing.T) {
	c, _, node, st := newDeltaFixture(t)
	prev := seedH2ForEmptySwitch(t, st)
	node.setAnswer(func(context.Context, Params) (any, error) {
		return Page{History: ""}, nil
	})

	err := c.Remember(t.Context(), st, "pc", "s1", prev, Params{SessionID: "s1"}, emptySwitchH1Page(), 201)
	if !errors.Is(err, ErrGenerationUnavailable) {
		t.Fatalf("empty generation switch empty probe err = %v, want ErrGenerationUnavailable", err)
	}
	assertH2Intact(t, st)
}
