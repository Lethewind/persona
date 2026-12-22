package spaceborrow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is a Host over fixed answers that counts every card and every read it is asked for.
type fakeHost struct {
	mu        sync.Mutex
	enabled   bool
	main      bool // MainCaller's answer
	isolated  bool
	items     map[string][]proto.Item // by session id
	readErr   map[string]error
	convs     []proto.Session
	answer    func(proto.Interaction) (proto.Resolution, error)
	cards     []proto.Interaction
	reads     []map[string]any
	listCalls int
	// offAfterAsk turns the switch off while the card waits.
	offAfterAsk bool
}

func (h *fakeHost) Call(_ context.Context, device, method string, params, out any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if method != assistantwire.DeviceSessionItems {
		return errors.New("unexpected method " + method)
	}
	p := params.(map[string]any)
	h.reads = append(h.reads, p)
	id := p["session_id"].(string)
	if err := h.readErr[id]; err != nil {
		return err
	}
	raw, _ := json.Marshal(map[string]any{"items": h.items[id]})
	return json.Unmarshal(raw, out)
}

func (h *fakeHost) Lang(context.Context) i18n.Lang { return i18n.En }

func (h *fakeHost) Enabled(context.Context) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.enabled
}

func (h *fakeHost) MainCaller(_ context.Context, self string) (string, bool) {
	if !h.main || self != "main" {
		return "", false
	}
	return "mac", true
}

func (h *fakeHost) Isolated(_ context.Context, space string) bool {
	return h.isolated && space == "health"
}

func (h *fakeHost) Conversations(context.Context, string) []proto.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.listCalls++
	return h.convs
}

func (h *fakeHost) Ask(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
	h.mu.Lock()
	h.cards = append(h.cards, ix)
	if h.offAfterAsk {
		h.enabled = false
	}
	answer := h.answer
	h.mu.Unlock()
	if answer == nil {
		return proto.Resolution{Allow: new(true)}, nil
	}
	return answer(ix)
}

const secretTitle = "Blood pressure log"
const secretWord = "hypertension-reading-162"

// newHost is a host whose switch is on, whose caller is the main conversation in a turn the owner started, and whose
// health space has one conversation that mentions secretWord. main is the main conversation's id in the ledger: each
// test uses its own, as the ledger is the process's.
func newHost(t *testing.T, main string) (*fakeHost, Borrow) {
	t.Helper()
	h := &fakeHost{enabled: true, main: true, isolated: true, readErr: map[string]error{},
		items: map[string][]proto.Item{
			main: {{Seq: 40, Role: "user", Kind: proto.KindText, Text: "what did I note about my blood pressure?"}},
			"health-1": {
				{Seq: 1, Role: "user", Kind: proto.KindText, Text: "log " + secretWord},
				{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Noted " + secretWord},
			},
		},
		convs: []proto.Session{
			{MachineID: "mac", SessionID: "health-1", Title: secretTitle, Assistant: true, Space: "health", UpdatedAt: time.Unix(200, 0)},
			{MachineID: "mac", SessionID: "health-0", Title: "Older", Assistant: true, Space: "health", UpdatedAt: time.Unix(100, 0)},
			{MachineID: "mac", SessionID: "other-1", Title: "Main topic", Assistant: true, UpdatedAt: time.Unix(300, 0)},
		}}
	b := New(h)
	b = b.withSelf(main)
	return h, b
}

// withSelf maps the fake's "main" caller to the test's own main id.
func (b Borrow) withSelf(main string) Borrow {
	h := b.host.(*fakeHost)
	b.host = selfHost{h, main}
	return b
}

type selfHost struct {
	*fakeHost
	main string
}

func (h selfHost) MainCaller(ctx context.Context, self string) (string, bool) {
	if self != h.main {
		return "", false
	}
	return h.fakeHost.MainCaller(ctx, "main")
}

func args(t *testing.T, v map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestOffByDefaultNeverAsks(t *testing.T) {
	t.Parallel()
	h, b := newHost(t, "main-off")
	h.enabled = false
	text, handled, err := b.Read(context.Background(), "main-off", args(t, map[string]any{Arg: "health"}))
	if handled || text != "" || err != nil {
		t.Fatalf("off: handled=%v text=%q err=%v, want it left to conversation_read", handled, text, err)
	}
	if len(h.cards) != 0 || len(h.reads) != 0 || h.listCalls != 0 {
		t.Fatalf("off: cards=%d reads=%d lists=%d, want none", len(h.cards), len(h.reads), h.listCalls)
	}
	if got := withArgs([]proto.Tool{{Name: tool, InputSchema: json.RawMessage(`{"type":"object"}`)}}, false); string(got[0].InputSchema) != `{"type":"object"}` {
		t.Fatalf("off: schema changed to %s", got[0].InputSchema)
	}
}

func TestNotABorrowWithoutSpaceOrForOpenSpace(t *testing.T) {
	t.Parallel()
	h, b := newHost(t, "main-nospace")
	for _, a := range []map[string]any{{"id": "health-1"}, {Arg: "work"}, {Arg: "../health"}, {Arg: "  "}} {
		if _, handled, _ := b.Read(context.Background(), "main-nospace", args(t, a)); handled {
			t.Fatalf("%v was handled as a borrow", a)
		}
	}
	if len(h.cards) != 0 {
		t.Fatalf("cards=%d, want none", len(h.cards))
	}
}

// Every caller other than the main conversation itself (leader, worker, extension, side conversation, Inbox,
// supervision round, another conversation) is refused silently: no card, nothing read.
func TestNonMainCallersAreSilent(t *testing.T) {
	t.Parallel()
	h, b := newHost(t, "main-callers")
	h.main = false
	for _, self := range []string{"main-callers", "leader-1", "worker-1", "ext-1", ""} {
		text, handled, err := b.Read(context.Background(), self, args(t, map[string]any{Arg: "health"}))
		if handled || text != "" || err != nil {
			t.Fatalf("%q: handled=%v text=%q err=%v", self, handled, text, err)
		}
	}
	if len(h.cards) != 0 || h.listCalls != 0 {
		t.Fatalf("cards=%d lists=%d, want none", len(h.cards), h.listCalls)
	}
}

// A main-conversation turn that the owner did not start (a schedule, the evening reflection, a supervision round,
// another conversation, an extension event, a /loop run, a wake notice) is refused silently too.
func TestTurnsNotStartedByTheOwnerAreSilent(t *testing.T) {
	t.Parallel()
	starts := map[string]proto.Item{
		"injected followup": {Role: "user", Kind: proto.KindText, Injected: &proto.Injected{Kind: "followup"}},
		"source schedule":   {Role: "user", Kind: proto.KindText, Text: "evening reflection", Source: &proto.MessageSource{Kind: proto.SourceScheduledTask}},
		"supervision":       {Role: "user", Kind: proto.KindText, SupervisionUser: true},
		"other":             {Role: "user", Kind: proto.KindText, From: "leader-1"},
		"loop":              {Role: "user", Kind: proto.KindText, Text: "/loop 5m check"},
		"wake":              {Role: "user", Kind: proto.KindText, Wake: true},
		"task":              {Role: "user", Kind: proto.KindText, Task: &proto.TaskNote{}},
	}
	for name, start := range starts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			main := "main-turn-" + strings.ReplaceAll(name, " ", "-")
			h, b := newHost(t, main)
			start.Seq = 7
			h.items[main] = []proto.Item{
				{Seq: 5, Role: "user", Kind: proto.KindText, Text: "an earlier owner message"},
				start,
				{Seq: 8, Role: "user", Kind: proto.KindText, Text: "typed while it worked", Queued: true},
			}
			_, handled, err := b.Read(context.Background(), main, args(t, map[string]any{Arg: "health"}))
			if handled || err != nil || len(h.cards) != 0 {
				t.Fatalf("handled=%v err=%v cards=%d, want a silent refusal", handled, err, len(h.cards))
			}
		})
	}
	h, b := newHost(t, "main-turn-unreadable")
	h.readErr["main-turn-unreadable"] = errors.New("offline")
	if _, handled, _ := b.Read(context.Background(), "main-turn-unreadable", args(t, map[string]any{Arg: "health"})); handled || len(h.cards) != 0 {
		t.Fatalf("an unreadable turn: handled=%v cards=%d", handled, len(h.cards))
	}
}

// A decline, an expired card, an answer by anyone but the owner, a remembered answer or a failed card all fail
// closed: nothing from the space comes back, not even a title, and the space is not even listed.
func TestDeclineAndExpiryFailClosed(t *testing.T) {
	t.Parallel()
	answers := map[string]func(proto.Interaction) (proto.Resolution, error){
		"declined": func(proto.Interaction) (proto.Resolution, error) { return proto.Resolution{Allow: new(false)}, nil },
		"late": func(proto.Interaction) (proto.Resolution, error) {
			return proto.Resolution{Allow: new(true), Late: true}, nil
		},
		"dismissed": func(proto.Interaction) (proto.Resolution, error) { return proto.Resolution{Dismiss: true}, nil },
		"remembered": func(proto.Interaction) (proto.Resolution, error) {
			return proto.Resolution{Allow: new(true), Remembered: true}, nil
		},
		"assistant": func(proto.Interaction) (proto.Resolution, error) {
			return proto.Resolution{Allow: new(true), AnsweredBy: proto.AnsweredByAssistant}, nil
		},
		"error": func(proto.Interaction) (proto.Resolution, error) { return proto.Resolution{}, context.DeadlineExceeded },
	}
	for name, answer := range answers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			main := "main-decline-" + name
			h, b := newHost(t, main)
			h.answer = answer
			text, handled, err := b.Read(context.Background(), main, args(t, map[string]any{Arg: "health", "id": "health-1"}))
			if !handled || !errors.Is(err, ErrDeclined) || text != "" {
				t.Fatalf("handled=%v err=%v text=%q, want ErrDeclined and nothing", handled, err, text)
			}
			if strings.Contains(err.Error(), secretTitle) || strings.Contains(err.Error(), secretWord) {
				t.Fatalf("the refusal leaks the space: %v", err)
			}
			if h.listCalls != 0 || len(h.reads) != 1 { // only the main conversation's own turn was read
				t.Fatalf("lists=%d reads=%d, want the space untouched", h.listCalls, len(h.reads))
			}
			if _, open := book.open(main); open {
				t.Fatal("a declined borrow was recorded")
			}
		})
	}
	t.Run("expired", func(t *testing.T) {
		t.Parallel()
		h, b := newHost(t, "main-decline-expired")
		var mu sync.Mutex
		base, calls := time.Now(), 0
		b.now = func() time.Time { // the card is issued at base and answered after it expired
			mu.Lock()
			defer mu.Unlock()
			calls++
			if calls == 1 {
				return base
			}
			return base.Add(cardTTL + time.Second)
		}
		text, handled, err := b.Read(context.Background(), "main-decline-expired", args(t, map[string]any{Arg: "health"}))
		if !handled || !errors.Is(err, ErrDeclined) || text != "" || h.listCalls != 0 {
			t.Fatalf("handled=%v err=%v text=%q lists=%d", handled, err, text, h.listCalls)
		}
	})
	t.Run("off while waiting", func(t *testing.T) {
		t.Parallel()
		h, b := newHost(t, "main-decline-off")
		h.offAfterAsk = true
		text, handled, err := b.Read(context.Background(), "main-decline-off", args(t, map[string]any{Arg: "health"}))
		if !handled || !errors.Is(err, ErrDeclined) || text != "" || h.listCalls != 0 {
			t.Fatalf("handled=%v err=%v text=%q lists=%d", handled, err, text, h.listCalls)
		}
	})
}

func TestBorrowRejectsHistoryBeforeApproval(t *testing.T) {
	h, b := newHost(t, "main-history")
	for _, key := range []string{"segment", "query"} {
		text, handled, err := b.Read(t.Context(), "main-history", args(t, map[string]any{Arg: "health", key: "1"}))
		if !handled || err == nil || !strings.Contains(err.Error(), key) || text != "" {
			t.Fatalf("%s: handled=%v err=%v text=%q", key, handled, err, text)
		}
	}
	if len(h.cards) != 0 || len(h.reads) != 0 || h.listCalls != 0 {
		t.Fatal("a historical borrow reached approval or the private source")
	}
}

func TestApprovedBorrowIsCappedMarkedAndAsksEveryTime(t *testing.T) {
	t.Parallel()
	h, b := newHost(t, "main-ok")
	ctx := context.Background()
	first, handled, err := b.Read(ctx, "main-ok", args(t, map[string]any{Arg: "Health", "turns": 50, "include_segments": true}))
	if !handled || err != nil {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	if !strings.HasPrefix(first, openTag) || !strings.Contains(first, closeTag) || !strings.Contains(first, `space="health"`) ||
		!strings.Contains(first, `no_memory="true"`) || !strings.Contains(first, `no_kb="true"`) || !strings.Contains(first, secretWord) {
		t.Fatalf("result is not the marked borrow:\n%s", first)
	}
	if strings.Contains(first, `"segments"`) || strings.Contains(first, `"machine_id"`) {
		t.Fatalf("borrow exposed physical sessions: %s", first)
	}
	if len(h.cards) != 1 {
		t.Fatalf("cards=%d, want 1", len(h.cards))
	}
	card := h.cards[0]
	if card.Kind != proto.IxPermission || !card.OwnerProposal || len(card.AlwaysKeys) != 0 || card.SessionID != "main-ok" ||
		!card.ExpiresAt.After(card.CreatedAt) {
		t.Fatalf("card = %+v, want a fresh owner permission card with no always-allow", card)
	}
	if !strings.Contains(card.Summary, "health") || !strings.Contains(card.Summary, "6") || !strings.Contains(card.Summary, "read-only") ||
		!strings.Contains(card.Summary, "knowledge base") || strings.Contains(card.Summary, secretTitle) {
		t.Fatalf("card summary = %q", card.Summary)
	}
	var input map[string]any
	if err := json.Unmarshal(card.ToolInput, &input); err != nil || input["turns"] != float64(MaxTurns) {
		t.Fatalf("card input = %s (%v)", card.ToolInput, err)
	}
	last := h.reads[len(h.reads)-1]
	if last["session_id"] != "health-1" || last["turns"] != MaxTurns {
		t.Fatalf("space read = %v, want the newest health conversation, %d turns", last, MaxTurns)
	}
	second, handled, err := b.Read(ctx, "main-ok", args(t, map[string]any{Arg: "health", "id": "health-0"}))
	if !handled || err != nil || len(h.cards) != 2 {
		t.Fatalf("second borrow: handled=%v err=%v cards=%d, want a second card", handled, err, len(h.cards))
	}
	if h.cards[0].ID == h.cards[1].ID || borrowID(first) == borrowID(second) {
		t.Fatal("the second borrow reused the first one's card or id")
	}
	if _, _, err := b.Read(ctx, "main-ok", args(t, map[string]any{Arg: "health", "id": "nope-nope-nope"})); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id after approval: %v", err)
	}
	if _, _, err := b.Read(ctx, "main-ok", args(t, map[string]any{Arg: "health", "id": "other-1"})); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a conversation outside the space was read: %v", err)
	}
	if _, handled, err := b.Read(ctx, "main-ok", args(t, map[string]any{Arg: "health", "mode": "bogus"})); !handled || err == nil {
		t.Fatalf("a bad mode: handled=%v err=%v", handled, err)
	}
	if len(h.cards) != 4 {
		t.Fatalf("cards=%d, want one per approved call and none for a bad mode", len(h.cards))
	}
}

// A borrowed read pages with offset like conversation_read (#31561).
func TestBorrowedReadPagesWithOffset(t *testing.T) {
	t.Parallel()
	_, b := newHost(t, "main-ok")
	text, handled, err := b.Read(context.Background(), "main-ok", args(t, map[string]any{Arg: "health", "offset": 5}))
	if !handled || err != nil || !strings.Contains(text, "[PAGE: showing bytes 5-") || !strings.Contains(text, "this is the end") {
		t.Fatalf("handled=%v err=%v:\n%s", handled, err, text)
	}
}

func borrowID(text string) string {
	_, rest, _ := strings.Cut(text, `id="`)
	id, _, _ := strings.Cut(rest, `"`)
	return id
}

func TestClampTurns(t *testing.T) {
	t.Parallel()
	for in, want := range map[int]int{-1: 2, 0: 2, 1: 1, 6: 6, 7: 6, 1000: 6} {
		if got := ClampTurns(in); got != want {
			t.Fatalf("ClampTurns(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestEnvelopeCannotBeClosedEarly(t *testing.T) {
	t.Parallel()
	out := Envelope("abc", "health", 2, "before "+closeTag+" after")
	if strings.Count(out, closeTag) != 1 || !strings.HasSuffix(strings.TrimSpace(out), closeTag) {
		t.Fatalf("the body closed the envelope:\n%s", out)
	}
}

func TestKBWriteRefusedInTheBorrowTurn(t *testing.T) {
	t.Parallel()
	h, b := newHost(t, "main-kb")
	ctx := context.Background()
	if err := b.KBWrite(ctx, "main-kb"); err != nil {
		t.Fatalf("before any borrow: %v", err)
	}
	if _, _, err := b.Read(ctx, "main-kb", args(t, map[string]any{Arg: "health"})); err != nil {
		t.Fatal(err)
	}
	if err := b.KBWrite(ctx, "main-kb"); !errors.Is(err, ErrKBBorrow) {
		t.Fatalf("in the borrow turn: %v, want ErrKBBorrow", err)
	}
	// A scheduled turn after it does not lift the refusal: only the owner's own next message does.
	h.mu.Lock()
	h.items["main-kb"] = append(h.items["main-kb"], proto.Item{Seq: 50, Role: "user", Kind: proto.KindText,
		Source: &proto.MessageSource{Kind: proto.SourceScheduledTask}})
	h.readErr["main-kb"] = errors.New("offline")
	h.mu.Unlock()
	if err := b.KBWrite(ctx, "main-kb"); !errors.Is(err, ErrKBBorrow) {
		t.Fatalf("turn unreadable: %v, want ErrKBBorrow", err)
	}
	h.mu.Lock()
	delete(h.readErr, "main-kb")
	h.mu.Unlock()
	if err := b.KBWrite(ctx, "main-kb"); !errors.Is(err, ErrKBBorrow) {
		t.Fatalf("after a scheduled turn: %v, want ErrKBBorrow", err)
	}
	h.mu.Lock()
	h.items["main-kb"] = append(h.items["main-kb"], proto.Item{Seq: 60, Role: "user", Kind: proto.KindText, Text: "thanks, next topic"})
	h.mu.Unlock()
	if err := b.KBWrite(ctx, "main-kb"); err != nil {
		t.Fatalf("after the owner's next message: %v", err)
	}
	if err := b.KBWrite(ctx, "main-kb"); err != nil {
		t.Fatalf("the refusal came back: %v", err)
	}
}

// A borrow turn is skipped whole: the owner's question, the borrowed result and the reply, and the scheduled turn that
// followed it, until the owner's next message; by the envelope alone (after a restart) or by the ledger alone (the
// envelope cut away).
func TestWithoutSkipsWholeBorrowTurns(t *testing.T) {
	t.Parallel()
	items := func(envelope bool) []proto.Item {
		result := "plain tool output " + secretWord
		if envelope {
			result = Envelope("x1", "health", 2, secretWord)
		}
		return []proto.Item{
			{Seq: 10, Role: "user", Kind: proto.KindText, Text: "plan my week"},
			{Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Here is a plan"},
			{Seq: 20, Role: "user", Kind: proto.KindText, Text: "check my health notes"},
			{Seq: 21, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: tool},
			{Seq: 22, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: result},
			{Seq: 23, Role: "assistant", Kind: proto.KindText, Text: "Your notes say " + secretWord},
			{Seq: 24, Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceScheduledTask}, Text: "evening"},
			{Seq: 25, Role: "assistant", Kind: proto.KindText, Text: "Reflection mentions " + secretWord},
			{Seq: 30, Role: "user", Kind: proto.KindText, Text: "book a table"},
			{Seq: 31, Role: "assistant", Kind: proto.KindText, Text: "Booked"},
		}
	}
	seqs := func(items []proto.Item) []int {
		var out []int
		for _, it := range items {
			out = append(out, it.Seq)
		}
		return out
	}
	want := "[10 11 30 31]"
	if got := seqs(Without("main-without-envelope", items(true))); fmtInts(got) != want {
		t.Fatalf("by envelope: kept %v, want %s", got, want)
	}
	book.add(record{id: "r1", session: "main-without-ledger", start: 20, at: time.Now()})
	if got := seqs(Without("main-without-ledger", items(false))); fmtInts(got) != want {
		t.Fatalf("by ledger: kept %v, want %s", got, want)
	}
	// A page that starts inside the borrow turn: skipped up to the owner's next message.
	book.add(record{id: "r2", session: "main-without-page", start: 20, at: time.Now()})
	if got := seqs(Without("main-without-page", items(false)[4:])); fmtInts(got) != "[30 31]" {
		t.Fatalf("mid-turn page: kept %v", got)
	}
	// Once the owner's next message was seen, a later page from it on is whole again.
	if got := seqs(Without("main-without-page", items(false)[8:])); fmtInts(got) != "[30 31]" {
		t.Fatalf("after the turn: kept %v", got)
	}
	plain := items(false)
	if got := Without("main-without-none", plain); &got[0] != &plain[0] || len(got) != len(plain) {
		t.Fatal("nothing to skip, but the items were copied")
	}
}

func fmtInts(v []int) string {
	raw, _ := json.Marshal(v)
	return strings.ReplaceAll(string(raw), ",", " ")
}

func TestWithArgsAddsBorrowSpaceOnlyToConversationRead(t *testing.T) {
	t.Parallel()
	tools := []proto.Tool{
		{Name: tool, InputSchema: json.RawMessage(`{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}}`)},
		{Name: "kb_update", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}
	got := withArgs(tools, true)
	var schema struct {
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(got[0].InputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	if _, ok := schema.Properties[Arg]; !ok || len(schema.Properties) != 2 || len(schema.Required) != 1 {
		t.Fatalf("schema = %s", got[0].InputSchema)
	}
	if string(got[1].InputSchema) != `{"type":"object"}` || string(tools[0].InputSchema) == string(got[0].InputSchema) {
		t.Fatal("another tool, or the caller's slice, was changed")
	}
	if again := withArgs(got, true); string(again[0].InputSchema) != string(got[0].InputSchema) {
		t.Fatal("adding twice changed the schema")
	}
}

func TestArgsFollowTheSwitch(t *testing.T) {
	t.Parallel()
	h, b := newHost(t, "main-args")
	tools := []proto.Tool{{Name: tool, InputSchema: json.RawMessage(`{"type":"object"}`)}}
	h.enabled = false
	if got := b.Args(context.Background(), tools); string(got[0].InputSchema) != `{"type":"object"}` {
		t.Fatalf("off: schema changed to %s", got[0].InputSchema)
	}
	h.enabled = true
	got, want := b.Args(context.Background(), tools), withArgs(tools, true)
	if string(got[0].InputSchema) != string(want[0].InputSchema) || !strings.Contains(string(got[0].InputSchema), `"`+Arg+`"`) {
		t.Fatalf("on: schema = %s, want %s", got[0].InputSchema, want[0].InputSchema)
	}
}

func TestOwnerInput(t *testing.T) {
	t.Parallel()
	if !OwnerInput(proto.Item{Role: "user", Kind: proto.KindText, Text: "hello"}) {
		t.Fatal("the owner's message was not theirs")
	}
	if !OwnerInput(proto.Item{Role: "user", Kind: proto.KindImage}) {
		t.Fatal("the owner's picture was not theirs")
	}
	for _, it := range []proto.Item{
		{Role: "assistant", Kind: proto.KindText},
		{Role: "user", Kind: proto.KindToolResult, ToolUseID: "t"},
		{Role: "user", Kind: proto.KindText, Queued: true},
		{Role: "user", Kind: proto.KindText, Compact: &proto.Compact{}},
	} {
		if OwnerInput(it) {
			t.Fatalf("%+v counted as the owner's message", it)
		}
	}
}

// A page of a conversation with no borrow recorded and no envelope comes back as it is, before its owner's messages
// are looked for: no allocation, and the ledger stays empty.
func TestWithoutUnborrowedPageIsFree(t *testing.T) { // not parallel: AllocsPerRun
	const session = "main-without-free"
	page := []proto.Item{
		{Seq: 1, Role: "user", Kind: proto.KindText, Text: "plan my week"},
		{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Here is a plan"},
		{Seq: 3, Role: "user", Kind: proto.KindText, Text: "book a table"},
		{Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Booked"},
	}
	if allocs := testing.AllocsPerRun(100, func() {
		if got := Without(session, page); &got[0] != &page[0] || len(got) != len(page) {
			t.Fatal("nothing to skip, but the items were copied")
		}
	}); allocs != 0 {
		t.Fatalf("an unborrowed page cost %v allocations, want 0", allocs)
	}
	if len(book.records(session)) > 0 {
		t.Fatal("an unborrowed page left a record")
	}
}

// With a borrow recorded the owner's messages are still found: the next one ends the borrow turn, and a page after it
// is whole again; an envelope alone still skips its turn.
func TestWithoutWithARecordStillClosesTheTurn(t *testing.T) {
	t.Parallel()
	const session = "main-without-close"
	book.add(record{id: "c1", session: session, start: 20, at: time.Now()})
	page := []proto.Item{
		{Seq: 20, Role: "user", Kind: proto.KindText, Text: "check my health notes"},
		{Seq: 21, Role: "assistant", Kind: proto.KindText, Text: "Your notes say " + secretWord},
		{Seq: 30, Role: "user", Kind: proto.KindText, Text: "book a table"},
		{Seq: 31, Role: "assistant", Kind: proto.KindText, Text: "Booked"},
	}
	if got := Without(session, page); len(got) != 2 || got[0].Seq != 30 {
		t.Fatalf("kept %+v, want the turn from 30", got)
	}
	if _, open := book.open(session); open {
		t.Fatal("the owner's next message did not end the borrow turn")
	}
	if rs := book.records(session); len(rs) != 1 || rs[0].end != 30 {
		t.Fatalf("records %+v, want the turn ended at 30", rs)
	}
	later := page[2:]
	if got := Without(session, later); &got[0] != &later[0] || len(got) != len(later) {
		t.Fatal("a page after the ended turn was not whole")
	}
	enveloped := append(append([]proto.Item(nil), page[:1]...),
		proto.Item{Seq: 22, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: Envelope("x2", "health", 2, secretWord)})
	enveloped = append(enveloped, page[2:]...)
	if got := Without("main-without-close-envelope", enveloped); len(got) != 2 || got[0].Seq != 30 {
		t.Fatalf("by envelope: kept %+v, want the turn from 30", got)
	}
	if len(book.records("main-without-close-envelope")) > 0 {
		t.Fatal("an envelope alone left a record")
	}
}

func BenchmarkWithoutUnborrowedPage(b *testing.B) {
	page := make([]proto.Item, 0, 200)
	for i := range 100 {
		page = append(page,
			proto.Item{Seq: 2*i + 1, Role: "user", Kind: proto.KindText, Text: "a question about the week"},
			proto.Item{Seq: 2*i + 2, Role: "assistant", Kind: proto.KindText, Text: "an answer about the week"})
	}
	b.ReportAllocs()
	for b.Loop() {
		Without("main-without-bench", page)
	}
}
