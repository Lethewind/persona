//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// A kind handed in after the user filed the item is refused by the tool itself (the model must not be told it was
// kept): nothing on the item or on a related one changes, no row is written, and the conversation hears the refusal.
// Only a recap still saves, and the item stays filed in the store.
func TestInboxSuggestKindAfterFiling(t *testing.T) {
	h, _, it := handledHub(t)
	// Hold the item's delivery off: tellSoon sends its pending notes (and clears the wake) on a goroutine once a request
	// has answered, which the test would race with.
	delivery, _ := h.Service.inbox.telling.LoadOrStore(it.ID, &sync.Mutex{})
	delivery.(*sync.Mutex).Lock()
	t.Cleanup(delivery.(*sync.Mutex).Unlock)
	other := actionItem("lark:f2:1", time.Now())
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[other.ID] = other
	h.Service.inbox.Release()
	if code, out := inboxCall(t, h.routes(), "POST", "/api/v1/inbox/"+it.ID+"/done", `{"done":true}`); code != 200 {
		t.Fatalf("filing: %d %v", code, out)
	}
	h.Service.inbox.Hold()
	chain, seq := len(it.Chain), it.SuggestSeq
	agent, handling := it.Agent, it.Handling
	agentState, handlingState := *it.Agent, *it.Handling
	before := string(record.StateOf(it))
	h.Service.inbox.Release()
	saved := h.st.saved(it.ID)

	// A change the item would not offer and a related id: the refusal comes first, so neither leaves a trace.
	out, err := suggestTool(t, h, `{"kind":"reply","text":"late","recap":"late recap","related":["`+other.ID+`"],`+
		`"changes":[{"ref":"nope","field":"x","value":"y"}]}`)
	if err == nil || !strings.Contains(err.Error(), "already filed") {
		t.Fatalf("a late suggestion on a filed item: %q %v", out, err)
	}
	if out != "" {
		t.Fatalf("the tool said the suggestion was kept: %q", out)
	}
	h.Service.inbox.Hold()
	after := string(record.StateOf(it))
	chain2, seq2 := len(it.Chain), it.SuggestSeq
	h.Service.inbox.Release()
	if after != before || chain2 != chain || seq2 != seq || other.Related != nil {
		t.Fatalf("a refused late suggestion left a trace: chain %d→%d seq %d→%d, related %+v\nbefore %s\nafter  %s",
			chain, chain2, seq, seq2, other.Related, before, after)
	}
	if !reflect.DeepEqual(*it.Agent, agentState) || !reflect.DeepEqual(*it.Handling, handlingState) {
		t.Fatalf("agent/handling moved: %+v %+v", it.Agent, it.Handling)
	}
	if h.st.saved(it.ID) != saved {
		t.Fatal("a refused late suggestion wrote a row")
	}

	// The recap alone still saves, and the item stays filed in the store too.
	if out, err := suggestTool(t, h, `{"recap":"after filing"}`); err != nil || out != "The recap is updated." {
		t.Fatalf("recap only on a filed item: %q %v", out, err)
	}
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if it.Recap != "after filing" || len(it.Chain) != chain || it.SuggestSeq != seq || it.Agent != agent || it.Handling != handling {
		t.Fatalf("recap only: recap %q chain %d seq %d agent %+v handling %+v", it.Recap, len(it.Chain), it.SuggestSeq, it.Agent, it.Handling)
	}
	if it.Open() {
		t.Fatal("the recap-only call reopened the item")
	}
	if h.st.done[it.ID] == nil {
		t.Fatal("the recap saved the item open")
	}
}

// The old inbox_draft says the same refusal (not "not started for an inbox item"), while a conversation that is no
// item's still gets the old wording, and a failed save is still reported as a failed save rather than as filed.
func TestInboxDraftOnAFiledItem(t *testing.T) {
	h, _, it := handledHub(t)
	h.Service.inbox.Hold()
	h.Service.inbox.File(it, time.Now(), "user")
	h.Service.inbox.Release()
	if _, err := h.Service.runTool(context.Background(), "server", "s1", "inbox_draft", json.RawMessage(`{"text":"late"}`)); !errors.Is(err, errSuggestFiled) {
		t.Fatalf("inbox_draft on a filed item: %v", err)
	}
	if _, err := h.Service.runTool(context.Background(), "server", "nobody", "inbox_draft", json.RawMessage(`{"text":"hi"}`)); err == nil ||
		err.Error() != "this conversation was not started for an inbox item" {
		t.Fatalf("a conversation no item's: %v", err)
	}
}

// The item's own conversation naming the item explicitly is refused the same way (it used to be accepted and
// silently dropped), and so is a call from a conversation the item was handed to.
func TestInboxSuggestFiledNamingTheItem(t *testing.T) {
	h, _, it := handledHub(t)
	h.Service.inbox.Hold()
	h.Service.inbox.File(it, time.Now(), "user")
	h.Service.inbox.Release()
	if _, err := suggestTool(t, h, `{"item":"`+it.ID+`","kind":"reply","text":"late"}`); !errors.Is(err, errSuggestFiled) {
		t.Fatalf("own item named: %v", err)
	}
	h2, _, it2 := handoffHub(t)
	handOff(t, h2, it2)
	h2.Service.inbox.Hold()
	h2.Service.inbox.File(it2, time.Now(), "user")
	h2.Service.inbox.Release()
	if _, err := mainSuggest(h2, "m1", `{"item":"`+it2.ID+`","kind":"reply","text":"late"}`); err == nil || !strings.Contains(err.Error(), "already filed") {
		t.Fatalf("handed conversation: %v", err)
	}
}

// An open item is unaffected by the filed guard: the same call that a filed item refuses is kept on it.
func TestInboxSuggestKindOnAnOpenItemStillKept(t *testing.T) {
	h, _, it := handledHub(t)
	if _, err := suggestTool(t, h, `{"kind":"conclusion","text":"只是通知","outcome":"fyi"}`); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if it.Suggestion == nil || it.Suggestion.Kind != SuggestConclusion || it.Tier != record.TierFYI {
		t.Fatalf("open item: %+v", it.Suggestion)
	}
}

// When several reasons refuse a hand-in at once, the conversation hears the same one as ever.
func TestInboxSuggestionRefusalOrder(t *testing.T) {
	turn := func(it *record.InboxItem) { it.Agent.ProcessingTurn = "newer" }
	hidden := func(it *record.InboxItem) { it.VisibilityExcluded = true }
	filed := func(it *record.InboxItem) { it.Done(time.Now(), "user") }
	waiting := func(it *record.InboxItem) {
		it.Agent.Pending = []record.InboxNote{{Name: prompts.NoteNewMessages, Text: "More"}}
	}
	first := func(x *suggesting) error { return cmp.Or(x.same(t.Context()), x.check()) }
	again := func(x *suggesting) error { return x.again(t.Context()) }
	hears := func(name, session string, ask func(*suggesting) error, want error, changes ...func(*record.InboxItem)) {
		t.Run(name, func(t *testing.T) {
			h, _, it := handledHub(t)
			h.Service.inbox.Hold()
			it.Agent.ProcessingTurn, it.Handoffs = "turn", []InboxHandoff{{MachineID: "server", SessionID: "s2", At: time.Now()}}
			h.Service.inbox.Release()
			x := &suggesting{s: h.Service, session: session, in: assist.SuggestIn{Item: it.ID, Kind: SuggestConclusion, Outcome: "done", Text: "Done", ProcessingTurn: "turn"}}
			if err := x.find(t.Context()); err != nil || (x.from != nil) != (session == "s2") {
				t.Fatalf("the item is not found: %v, from %v", err, x.from)
			}
			h.Service.inbox.Hold()
			for _, change := range changes {
				change(it)
			}
			h.Service.inbox.Release()
			if err := ask(x); !errors.Is(err, want) {
				t.Fatalf("refused with %v, want %v", err, want)
			}
		})
	}
	hears("first look: turn before hidden", "s1", first, errStaleInboxTurn, turn, hidden, filed)
	hears("first look: hidden before new messages", "s1", first, record.ErrCannotReply, hidden, waiting, filed)
	hears("first look: new messages before filed", "s1", first, errStaleInboxTurn, waiting, filed)
	hears("again: another conversation before filed", "s1", again, errNotProcessing, func(it *record.InboxItem) { it.Agent.SessionID = "s9" }, turn, filed)
	hears("again: turn before filed", "s1", again, errStaleInboxTurn, turn, filed, hidden)
	hears("again: filed before new messages", "s1", again, errSuggestFiled, filed, waiting, hidden)
	hears("again: new messages wait for the last look", "s1", again, nil, waiting)
	hears("again: a handed item that was filed", "s2", again, errSuggestFiled, filed, hidden)
}

// Done goes before unreadable, and no model reads an item that is quarantined and leaves while its visibility is read.
func TestInboxDraftableRefusalOrder(t *testing.T) {
	h, _, it := handledHub(t)
	unread := &assistantwire.InboxVisibilityConfig{Sources: []string{"example"}, DirectChats: true}
	it.Source = "example"
	_, open := h.Service.draftable(it.ID, unread, true)
	it.Done(time.Now(), "user")
	if _, done := h.Service.draftable(it.ID, unread, true); !errors.Is(open, record.ErrCannotReply) || !errors.Is(done, record.ErrItemDone) {
		t.Fatalf("open: %v, done: %v", open, done)
	}
	it.Source, it.DoneAt, it.DoneBy = "lark", nil, ""
	h.setConfig(func(c *assistantwire.InboxConfig) { c.ReplyPolicy = replyPolicyTestConfig() })
	model, calls := captureModel(t, `{"category":"ordinary_coordination"}`)
	h.in.setModel(model)
	reads := 0
	h.in.configHook = func() {
		if reads++; reads == 2 { // the visibility's, after the policy's
			h.Service.inbox.Hold()
			it.VisibilityExcluded = true
			delete(h.Service.inbox.look().Items(), it.ID)
			h.Service.inbox.Release()
		}
	}
	if _, _, err := draftReplyWithAgent(h.Service, t.Context(), it.ID, inboxcontext.NewDraftAgentRequest("Answer", "", "", "", "", "")); err == nil || len(calls()) != 0 || reads < 2 {
		t.Fatalf("after %d reads: %v, %d model calls", reads, err, len(calls()))
	}
}
