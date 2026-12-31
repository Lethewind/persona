package logicalhistory

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// rewoundChat is one conversation on two computers: "here", where it began, and "there". It has a message of task supervision ("sup"),
// one of another conversation ("rel") and a later turn of the owner.
type rewoundChat struct {
	fakeHost
	t     *testing.T
	store *rewoundStore
	mu    sync.Mutex
	items map[string][]proto.Item // by computer and session
	reads func()                  // comes before each read
	// cut is what a rewind does on the computer, and what it answers.
	cut func() error
	did []string
	// waits is the signal that cannot be raised yet.
	waits string
	// looked comes once a look has read what is there, and before it writes down what is settled.
	looked func()
}

type rewoundStore struct {
	*db.DB
	held map[string]string // by computer and session
	conv *db.LogicalConversation
}

func (s *rewoundStore) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return s.conv, nil
}

func (s *rewoundStore) NodeSessionStop(_ context.Context, machine, id string) (db.NodeSession, bool, error) {
	held, ok := s.held[machine+"/"+id]
	return db.NodeSession{RewindHeld: json.RawMessage(held)}, ok, nil
}

type rewoundDevices struct {
	ports.Devices
	h *rewoundChat
}

type rewoundHub struct{ ports.Hub }

func (rewoundHub) Tell(string, any) error { return nil }

func (h *rewoundChat) Store() platform.Store                       { return h.store }
func (h *rewoundChat) PhysicalDevices() ports.Devices              { return rewoundDevices{h: h} }
func (h *rewoundChat) Hub() ports.Hub                              { return rewoundHub{} }
func (h *rewoundChat) IsMain(context.Context, string, string) bool { return true }
func (h *rewoundChat) LogicalChanged()                             {}

func (h *rewoundChat) LogicalConversation(context.Context, ports.LogicalConversationStore, string, string) (*db.LogicalConversation, error) {
	return h.store.conv, nil
}

func (rewoundDevices) Request(context.Context, string, json.RawMessage) (any, bool, error) {
	return nil, false, nil
}

func (h *rewoundChat) ReadPhysical(ctx context.Context, machine, method string, params any) (json.RawMessage, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return h.PhysicalDevices().CallNode(ctx, machine, method, raw)
}

func (d rewoundDevices) CallNode(_ context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	h := d.h
	if method == assistantwire.DeviceSessionRewind {
		return json.RawMessage(`{"ok":true}`), h.cut()
	}
	if method != assistantwire.DeviceSessionItems {
		return json.RawMessage(`{}`), nil
	}
	if h.reads != nil {
		h.reads()
	}
	var p struct {
		SessionID string `json:"session_id"`
		BeforeSeq int    `json:"before_seq"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	items, known := h.items[machine+"/"+p.SessionID]
	if !known {
		return nil, errors.New("the computer is off")
	}
	items = slices.DeleteFunc(slices.Clone(items), func(it proto.Item) bool { return p.BeforeSeq > 0 && it.Seq >= p.BeforeSeq })
	return json.Marshal(map[string]any{"history": "h1", "items": items, "has_more": false})
}

func newRewoundChat(t *testing.T) *rewoundChat {
	at := time.Now().UTC().Add(-time.Hour)
	message := func(seq int, id, text string) proto.Item {
		return proto.Item{ID: id + "#0", Seq: seq, Role: "user", Kind: proto.KindText, Text: text, TS: at.Add(time.Duration(seq) * time.Minute)}
	}
	h := &rewoundChat{fakeHost: fakeHost{platformtest.NewBase(t)}, t: t, store: &rewoundStore{openRewindDB(t), map[string]string{},
		&db.LogicalConversation{MachineID: "here", SessionID: "chat", Epoch: 1, History: "h1",
			Segments: []logwire.Segment{{ID: "seg-1", Ordinal: 1, MachineID: "here", SessionID: "chat", State: "active"}}}}}
	h.items = map[string][]proto.Item{"here/chat": {
		message(1, "own", "an owner's question"),
		message(2, "sup", prompts.RelayMessageText("a task asks", &proto.MessageSource{Kind: proto.SourceSupervision}, "relay-sup")),
		message(3, "rel", prompts.RelayMessageText("please look", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer"}, "relay-rel")),
		message(4, "late", "the owner's next question")}}
	h.manager().NoteTold(t.Context(), "chat", "relay-sup", at.Add(2*time.Minute), map[string]json.RawMessage{"one": json.RawMessage(`"one"`)})
	return h
}

// Lock and Unlock keep supervision from telling anything.
func (h *rewoundChat) Lock() {
	if f := h.looked; f != nil {
		h.looked = nil
		f()
	}
}
func (h *rewoundChat) Unlock() {}

func (h *rewoundChat) manager() *Component {
	return New(h, WithRewound(h, func(_ context.Context, _ string, signal json.RawMessage, _ time.Time) bool {
		h.did = append(h.did, "raise "+strings.Trim(string(signal), `"`))
		return string(signal) != `"`+h.waits+`"`
	}, func(_ context.Context, sender, _, id string, _ time.Time) bool {
		h.did = append(h.did, "tell "+sender+" of "+id)
		return true
	}))
}

// rewind asks for a rewind to before item id, which answers with what cut says.
func (h *rewoundChat) rewind(id string, answer error) {
	h.t.Helper()
	h.cut = func() error {
		if e, ok := errors.AsType[*rpc.Error](answer); !ok || e.Code == "rewind_failed" {
			h.mu.Lock()
			defer h.mu.Unlock()
			items := h.items["here/chat"]
			h.items["here/chat"] = items[:slices.IndexFunc(items, func(it proto.Item) bool { return it.ID == id+"#0" })]
		}
		return answer
	}
	if _, err := h.manager().Rewind(h.t.Context(), "here", devicewire.NodeCall{MachineID: "here", Method: assistantwire.DeviceSessionRewind,
		Params: json.RawMessage(`{"session_id":"chat","target_item_id":"` + id + `#0","restore":"conversation","reason":"rewind"}`)}); !errors.Is(err, answer) {
		h.t.Fatalf("rewind: %v, want %v", err, answer)
	}
}

// goOn starts a second segment, on computer machine: after a switch there, or after the owner cleared the conversation.
func (h *rewoundChat) goOn(machine string, cleared bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	end := len(h.items["here/chat"])
	h.items[machine+"/next"] = []proto.Item{{ID: "new#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "a fresh start", TS: time.Now().UTC()}}
	conv := *h.store.conv
	conv.Epoch, conv.History = 2, "h2"
	conv.Segments = []logwire.Segment{{ID: "seg-1", Ordinal: 1, MachineID: "here", SessionID: "chat", State: "retired", FrozenEnd: &end},
		{ID: "seg-2", Ordinal: 2, MachineID: machine, SessionID: "next", State: "active", Offset: end}}
	if cleared {
		conv.ClearFloorOrdinal, conv.ClearFloorSeq = 2, &end
	}
	h.store.conv = &conv
}

func (h *rewoundChat) unsettled() (all map[string]map[string]any) {
	h.t.Helper()
	if _, err := h.store.Setting(h.t.Context(), "assistant.rewinds", &all); err != nil {
		h.t.Fatal(err)
	}
	return all
}

// settles has a manager that starts now look at the rewinds, asked for ago before, and checks what it did.
func (h *rewoundChat) settles(ago time.Duration, want ...string) {
	h.t.Helper()
	all := h.unsettled()
	for _, r := range all {
		r["asked"] = time.Now().UTC().Add(-ago)
	}
	if err := h.store.PutSetting(h.t.Context(), "assistant.rewinds", all); err != nil {
		h.t.Fatal(err)
	}
	h.did = nil
	h.manager().SettleRewinds(h.t.Context())
	if slices.Sort(h.did); !slices.Equal(h.did, want) {
		h.t.Fatalf("did %q, want %q", h.did, want)
	}
}

// A message no rewind took out is not taken for rewound when the owner clears the conversation right after: the rewind was refused, or it
// began at a later turn, or nobody knows whether it did anything.
func TestAClearedConversationIsNotRewound(t *testing.T) {
	refused := &rpc.Error{Code: "rewind_busy", Message: "The running turn did not stop in time."}
	for name, ask := range map[string]func(h *rewoundChat){
		"refused":      func(h *rewoundChat) { h.rewind("sup", refused) },
		"a later turn": func(h *rewoundChat) { h.rewind("late", nil) },
		"not known": func(h *rewoundChat) {
			h.rewind("sup", errors.New("the connection was lost"))
			h.mu.Lock()
			defer h.mu.Unlock()
			h.items["here/chat"] = newRewoundChat(t).items["here/chat"] // it never got there
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newRewoundChat(t)
			ask(h)
			if left := h.unsettled(); (len(left) != 0) != (name == "not known") {
				t.Fatalf("written down: %v", left)
			}
			h.goOn("here", true)
			h.settles(time.Minute)
			h.settles(time.Hour)
			if left := h.unsettled(); len(left) != 0 {
				t.Fatalf("not settled: %v", left)
			}
		})
	}
}

// What a rewind did take out is raised and told after the owner cleared the conversation too. A refused one right after it takes nothing
// off what an earlier one, whose answer was lost, left to settle.
func TestARewindBeforeAClearIsSettled(t *testing.T) {
	for name, lost := range map[string]error{"no answer": errors.New("the connection was lost"),
		"failed after it rewound": &rpc.Error{Code: "rewind_failed", Message: "Could not verify the history."}} {
		t.Run(name, func(t *testing.T) {
			h := newRewoundChat(t)
			h.rewind("sup", lost)
			h.items["here/chat"] = append(h.items["here/chat"], proto.Item{ID: "sup#0", Seq: 9, Role: "user", Kind: proto.KindText, Text: "another", TS: time.Now().UTC()})
			h.rewind("sup", &rpc.Error{Code: "rewind_mismatch", Message: "The conversation changed."})
			h.goOn("here", true)
			h.settles(time.Minute, "raise one", "tell peer of relay-rel")
			h.settles(time.Minute)
		})
	}
}

// A preview says that what goes is told again only when it is: by a manager that does it, and of a supervision message with a record. One
// told before the manager kept records, or longer ago than it keeps them, has none.
func TestAPreviewSaysWhatIsToldAgain(t *testing.T) {
	none, sup, rel := map[string]toldSignal{}, `{"target_item_id":"sup#0","turns":3,"supervision":1,"relayed":1}`, `{"target_item_id":"rel#0","turns":2,"relayed":1}`
	record := func(message string, ago time.Duration) map[string]toldSignal {
		return map[string]toldSignal{"one": {Message: message, At: time.Now().UTC().Add(-ago), Signal: json.RawMessage(`"one"`)}}
	}
	for name, c := range map[string]struct {
		told map[string]toldSignal // nil for the record of "sup"
		raw  string
		want bool
	}{
		"a supervision message with its record":  {nil, sup, true},
		"a message of another conversation":      {none, rel, true},
		"neither":                                {nil, `{"target_item_id":"late#0","turns":1}`, false},
		"told before there were records":         {none, sup, false},
		"told before the oldest record":          {record("relay-other", time.Minute), sup, false},
		"a newer message told everything since":  {record("relay-other", 2*time.Hour), sup, false},
		"one from before the records beside one": {record("relay-newer", time.Minute), `{"target_item_id":"sup#0","turns":4,"supervision":2}`, false},
		"one without signals beside one":         {record("relay-newer", 2*time.Hour), `{"target_item_id":"sup#0","turns":4,"supervision":2}`, true},
		"an item that is not found":              {nil, `{"target_item_id":"gone#0","turns":1,"supervision":1}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newRewoundChat(t)
			if strings.Contains(c.raw, "supervision") { // the count and the conversation agree
				h.items["here/chat"] = append(h.items["here/chat"], proto.Item{ID: "newer#0", Seq: 5, Role: "user", Kind: proto.KindText, TS: time.Now().UTC(),
					Text: prompts.RelayMessageText("a task asks again", &proto.MessageSource{Kind: proto.SourceSupervision}, "relay-newer")})
			}
			if c.told != nil {
				if err := h.store.PutSetting(t.Context(), toldKey, c.told); err != nil {
					t.Fatal(err)
				}
			}
			for manager, want := range map[*Component]bool{h.manager(): c.want, New(h): false} {
				var got assistantwire.RewindPreview
				raw := manager.PublicRewindPreview(t.Context(), assistantwire.DeviceSessionRewindPreview, "here", "chat", h.store.conv.Segments[0], json.RawMessage(c.raw))
				if err := json.Unmarshal(raw, &got); err != nil || got.ToldAgain != want {
					t.Errorf("%s, want %t: %v", raw, want, err)
				}
			}
		})
	}
}

// A request of a group chat or of a client outside has no conversation to tell, and an old relay no id to settle it by. A preview does
// not promise that they are told again, not even beside one that is.
func TestAPreviewPromisesNothingOfAMessageNobodyIsToldOf(t *testing.T) {
	message := func(kind, conversation, id string) string {
		return prompts.RelayMessageText("please look", &proto.MessageSource{Kind: kind, ConversationID: conversation, Title: "Persona"}, id)
	}
	const id = proto.A2ADeliveryPrefix + "task-0"
	for name, c := range map[string]struct {
		text, target string
		want         bool
	}{
		"a group's request":               {message(proto.SourceConversation, "", id), "a2a", false},
		"a conversation's request":        {message(proto.SourceConversation, "peer", id), "a2a", true},
		"a relay without an id":           {message(proto.SourceConversation, "peer", ""), "a2a", false},
		"a side conversation":             {message(proto.SourceSideConversation, "peer", ""), "a2a", false},
		"a group's request beside others": {message(proto.SourceConversation, "", id), "rel", false},
		"after a supervision message":     {message(proto.SourceConversation, "", id), "sup", false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newRewoundChat(t)
			it := proto.Item{ID: "a2a#0", Seq: 5, Role: "user", Kind: proto.KindText, TS: time.Now().UTC(), Text: c.text}
			if strings.Contains(c.text, id) {
				it.ClientMsgID = id
			}
			h.items["here/chat"] = append(h.items["here/chat"], it)
			preview := map[string]any{"target_item_id": c.target + "#0", "turns": 1, "relayed": 1}
			if c.target == "sup" {
				preview["supervision"] = 1
			}
			raw, _ := json.Marshal(preview)
			var got assistantwire.RewindPreview
			raw = h.manager().PublicRewindPreview(t.Context(), assistantwire.DeviceSessionRewindPreview, "here", "chat", h.store.conv.Segments[0], raw)
			if err := json.Unmarshal(raw, &got); err != nil || got.ToldAgain != c.want {
				t.Fatalf("%s, want %t: %v", raw, c.want, err)
			}
			if c.target != "a2a" {
				return
			}
			h.rewind("a2a", nil) // the promise is what is written down to settle
			if written := len(h.unsettled()) != 0; written != c.want {
				t.Fatalf("written down: %t, want %t", written, c.want)
			}
		})
	}
}

// After a switch the preview names an item as the conversation shows it, and the record is found under that name.
func TestAPreviewAfterASwitchSaysWhatIsToldAgain(t *testing.T) {
	h := newRewoundChat(t)
	h.goOn("there", false)
	sup := h.items["here/chat"][1]
	sup.Seq = 2
	h.items["there/next"] = append(h.items["there/next"], sup)
	var got assistantwire.RewindPreview
	raw := h.manager().PublicRewindPreview(t.Context(), assistantwire.DeviceSessionRewindPreview, "here", "chat", h.store.conv.Segments[1], json.RawMessage(`{"target_item_id":"sup#0","turns":1,"supervision":1}`))
	if err := json.Unmarshal(raw, &got); err != nil || !got.ToldAgain || string(got.TargetItemID) != proto.SegmentItemID("seg-2", "sup#0") {
		t.Fatalf("%s: %v", raw, err)
	}
}

// Each signal of a message is settled for itself: one that was raised is not raised again while one beside it cannot be yet.
func TestASignalIsNotRaisedAgainBesideOneThatWaits(t *testing.T) {
	h := newRewoundChat(t)
	h.manager().NoteTold(t.Context(), "chat", "relay-sup", time.Now().UTC(), map[string]json.RawMessage{"two": json.RawMessage(`"two"`)})
	h.rewind("sup", nil)
	h.waits = "two"
	h.settles(time.Minute, "raise one", "raise two", "tell peer of relay-rel")
	h.settles(time.Minute, "raise two")
	h.waits = ""
	h.settles(time.Minute, "raise two")
	h.settles(time.Minute)
}

// What the computer holds to send it once more is looked for where the conversation is now, and not taken for settled while it waits. When
// the computer gives it up, it is gone.
func TestAHeldMessageIsWaitedFor(t *testing.T) {
	const both = `[{"id":"a","text":"x","once_id":"relay-sup"},{"id":"b","text":"y","once_id":"relay-rel"}]`
	for name, holder := range map[string]string{"here": "here/chat", "on another computer": "there/next"} {
		t.Run(name, func(t *testing.T) {
			h := newRewoundChat(t)
			h.rewind("sup", nil)
			if name != "here" {
				h.goOn("there", false)
			}
			h.store.held[holder] = both
			h.settles(time.Minute)
			h.settles(time.Hour)
			h.store.held[holder] = strings.Replace(both, `"relay-sup"`, `"relay-sup","refused":"file_unavailable"`, 1)
			h.settles(time.Hour, "raise one")
			delete(h.store.held, holder)
			h.settles(time.Hour, "tell peer of relay-rel")
			if left := h.unsettled(); len(left) != 0 {
				t.Fatalf("not settled: %v", left)
			}
		})
	}
}

// An A2A delivery has its relay id as client_msg_id, and no once_id.
func TestAHeldA2AMessageIsWaitedFor(t *testing.T) {
	const id = proto.A2ADeliveryPrefix + "task-0"
	h := newRewoundChat(t)
	peer := &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer"}
	h.items["here/chat"][2].Text, h.items["here/chat"][2].ClientMsgID = prompts.RelayMessageText("please look", peer, id), id
	h.rewind("rel", nil)
	h.store.held["here/chat"] = `[{"id":"a","text":"x","client_msg_id":"` + id + `"}]`
	h.settles(time.Minute)
	h.settles(time.Hour)
	h.store.held["here/chat"] = `[{"id":"a","text":"x","client_msg_id":"` + id + `","refused":"file_unavailable"}]`
	h.settles(time.Hour, "tell peer of "+id)
}

// A rewind nobody could settle for 30 days is dropped, but not one that is asked for while that is found out.
func TestAnOldRewindTakesNoNewOneWithIt(t *testing.T) {
	h := newRewoundChat(t)
	h.rewind("rel", nil)
	items := newRewoundChat(t).items["here/chat"]
	delete(h.items, "here/chat") // the computer is off
	asked := false
	h.reads = func() {
		if !asked {
			asked = true
			h.items["here/chat"] = items
			h.rewind("sup", errors.New("the connection was lost"))
			delete(h.items, "here/chat")
		}
	}
	h.settles(31 * 24 * time.Hour)
	if left := h.unsettled(); len(left) != 1 {
		t.Fatalf("the new one: %v", left)
	}
	h.settles(31 * 24 * time.Hour)
	if left := h.unsettled(); len(left) != 0 {
		t.Fatalf("an old one: %v", left)
	}
}

// A rewind that did nothing is given up after a while. One that is asked for right then, and does take the messages out, loses none.
func TestARewindWhileAnOldOneIsGivenUp(t *testing.T) {
	h := newRewoundChat(t)
	h.rewind("sup", errors.New("the connection was lost"))
	h.items = newRewoundChat(t).items // it never got there
	h.looked = func() { h.rewind("sup", nil) }
	h.settles(rewindSettles + time.Minute)
	if len(h.unsettled()) != 1 {
		t.Fatal("what the second one took out is forgotten")
	}
	h.settles(time.Minute, "raise one", "tell peer of relay-rel")
	h.settles(time.Minute)
	if left := h.unsettled(); len(left) != 0 {
		t.Fatalf("not settled: %v", left)
	}
}
