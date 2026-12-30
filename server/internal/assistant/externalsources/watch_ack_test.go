package externalsources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const testAckText = `Got it, I'll reply soon: "50%" & <b>ok</b>`

type watchFakeStore struct {
	*platformtest.MemStore
	mu       sync.Mutex
	calls    []string
	watches  map[w.ExternalWatchID]w.ExternalWatch
	created  []w.ExternalWatchInput
	resumed  []w.ExternalWatchID
	items    map[w.ExternalInboxItemID]string
	loadErr  error
	claim    bool
	claimErr error
	claims   []string
	audits   []db.SentAsUser
	auditErr error
	results  []string
	saveErr  error
}

func newWatchFakeStore() *watchFakeStore {
	return &watchFakeStore{MemStore: &platformtest.MemStore{}, watches: map[w.ExternalWatchID]w.ExternalWatch{}, items: map[w.ExternalInboxItemID]string{}, claim: true}
}

func (s *watchFakeStore) note(call string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call)
}

func (s *watchFakeStore) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

func (s *watchFakeStore) CreateExternalWatch(_ context.Context, id w.ExternalWatchID, in w.ExternalWatchInput, now time.Time) (w.ExternalWatch, error) {
	s.note("create")
	s.mu.Lock()
	defer s.mu.Unlock()
	s.created = append(s.created, in)
	saved := w.ExternalWatch{ID: id, ExternalWatchInput: in, Status: w.ExternalWatchActive, CreatedAt: now, UpdatedAt: now}
	s.watches[id] = saved
	return saved, nil
}

func (s *watchFakeStore) ExternalWatch(_ context.Context, id w.ExternalWatchID) (w.ExternalWatch, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	saved, ok := s.watches[id]
	return saved, ok, nil
}

func (s *watchFakeStore) ListExternalWatches(context.Context, string, w.ExternalWatchStatus) ([]w.ExternalWatch, error) {
	return nil, nil
}

func (s *watchFakeStore) ListAllExternalWatches(_ context.Context, status w.ExternalWatchStatus) ([]w.ExternalWatch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]w.ExternalWatch, 0, len(s.watches))
	for _, watch := range s.watches {
		if status != "" && watch.Status != status {
			continue
		}
		out = append(out, watch)
	}
	return out, nil
}

func (s *watchFakeStore) SetExternalWatchStatus(_ context.Context, id w.ExternalWatchID, status w.ExternalWatchStatus, _ time.Time) (w.ExternalWatch, error) {
	s.note("set_status")
	s.mu.Lock()
	defer s.mu.Unlock()
	saved := s.watches[id]
	saved.Status = status
	s.watches[id] = saved
	s.resumed = append(s.resumed, id)
	return saved, nil
}

func (s *watchFakeStore) DeleteExternalWatch(context.Context, w.ExternalWatchID) error {
	s.note("delete")
	return nil
}

func (s *watchFakeStore) LoadExternalInboxItem(_ context.Context, id w.ExternalInboxItemID) (json.RawMessage, error) {
	s.note("load")
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return nil, s.loadErr
	}
	raw, ok := s.items[id]
	if !ok {
		return nil, nil
	}
	return json.RawMessage(raw), nil
}

func (s *watchFakeStore) ClaimExternalWatchAck(_ context.Context, id w.ExternalWatchID, threadKey string, _ time.Time) (bool, error) {
	s.note("claim")
	s.mu.Lock()
	defer s.mu.Unlock()
	s.claims = append(s.claims, string(id)+"|"+threadKey)
	return s.claim, s.claimErr
}

func (s *watchFakeStore) RecordSentAsUser(_ context.Context, row db.SentAsUser) (int64, error) {
	s.note("record")
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.auditErr != nil {
		return 0, s.auditErr
	}
	s.audits = append(s.audits, row)
	return int64(len(s.audits)), nil
}

func (s *watchFakeStore) SetSentAsUserOutcome(ctx context.Context, id int64, outcome string) error {
	return s.SetSentAsUserResult(ctx, id, outcome, "")
}

func (s *watchFakeStore) SetSentAsUserResult(ctx context.Context, id int64, outcome, ref string) error {
	s.note("result")
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saveErr != nil {
		return s.saveErr
	}
	s.results = append(s.results, fmt.Sprintf("%d %s %s", id, outcome, ref))
	return nil
}

type watchHost struct {
	*fakeHost
	runCtx      context.Context
	ownerTexts  []string
	fleetOK     bool
	ownerAsked  int
	cards       []proto.Interaction
	fleetAudits []string
}

func (h *watchHost) RunCtx() context.Context {
	if h.runCtx != nil {
		return h.runCtx
	}
	return h.fakeHost.RunCtx()
}

func (h *watchHost) OwnerTurnTexts(context.Context, string, string) ([]string, bool) {
	h.ownerAsked++
	return h.ownerTexts, len(h.ownerTexts) > 0
}

func (h *watchHost) InternalFleetAutonomyCallerOK(context.Context, string, string) bool {
	return h.fleetOK
}

func (h *watchHost) AuditFleetAutonomy(ctx context.Context, _, _, _, op, _, _ string, _, _ json.RawMessage, _ string, _ json.RawMessage, class proto.DecisionClass, save func(context.Context) error) error {
	h.fleetAudits = append(h.fleetAudits, op+" "+string(class))
	return save(ctx)
}

func (h *watchHost) WaitPreparedCard(_ context.Context, ix proto.Interaction, _ approval.Operation) (approval.Outcome, error) {
	h.cards = append(h.cards, ix)
	return approval.Outcome{Text: "waiting for the owner"}, nil
}

func newWatchHost(t *testing.T, store *watchFakeStore) *watchHost {
	base := platformtest.NewBase(t)
	base.SetStore(store)
	base.SetHello(w.Hello{Locale: "en"})
	return &watchHost{fakeHost: &fakeHost{FakeBase: base}}
}

func runWatchTool(t *testing.T, h *watchHost, args string) proto.ToolResult {
	t.Helper()
	return newWatchAck(h).RunWatchTool(t.Context(), w.ToolCall{Name: WatchTool, MachineID: "server", SessionID: "main"}, json.RawMessage(args))
}

func cardAckText(t *testing.T, ix proto.Interaction) string {
	t.Helper()
	var shown struct {
		Watch struct {
			AckText string `json:"ack_text"`
		} `json:"watch"`
	}
	if err := json.Unmarshal(ix.ToolInput, &shown); err != nil {
		t.Fatalf("card tool input %s: %v", ix.ToolInput, err)
	}
	return shown.Watch.AckText
}

func TestWatchSourceCreateWithAckTextAlwaysAsksTheOwner(t *testing.T) {
	store := newWatchFakeStore()
	h := newWatchHost(t, store)
	h.ownerTexts = []string{"Watch this chat and tell me when Alice posts."}
	h.fleetOK = true
	args := `{"action":"create","title":"Alice","external_ref":{"provider":"lark","container":{"kind":"chat","id":"oc_group"}},"senders":["Alice"],"on_match":"notify","user_requested":true,"ack_text":"  ` + strings.ReplaceAll(testAckText, `"`, `\"`) + `  "}`
	res := runWatchTool(t, h, args)
	if res.IsError {
		t.Fatalf("create failed: %+v", res)
	}
	if len(store.created) != 0 || h.ownerAsked != 0 || len(h.fleetAudits) != 0 {
		t.Fatalf("an auto-reply rule skipped the card: created %d, owner asked %d, fleet audits %v", len(store.created), h.ownerAsked, h.fleetAudits)
	}
	if len(h.cards) != 1 {
		t.Fatalf("cards %d, want 1", len(h.cards))
	}
	card := h.cards[0]
	if card.DecisionClass != proto.DecisionOutward || !card.OutwardWrite || card.ToolName != WatchTool || card.Kind != proto.IxPermission {
		t.Fatalf("card %+v", card)
	}
	if got := cardAckText(t, card); got != testAckText {
		t.Fatalf("card ack_text %q, want %q", got, testAckText)
	}
	for _, want := range []string{testAckText, "Senders: Alice.", "When matched: send a direct notification", "Auto-reply limits:"} {
		if !strings.Contains(card.Summary, want) {
			t.Errorf("card summary lacks %q:\n%s", want, card.Summary)
		}
	}
}

func TestWatchSourceCreateWithoutAckTextKeepsItsPaths(t *testing.T) {
	args := `{"action":"create","external_ref":{"provider":"lark","container":{"kind":"chat","id":"oc_group"}},"on_match":"notify","user_requested":true}`

	consented := newWatchFakeStore()
	h := newWatchHost(t, consented)
	h.ownerTexts = []string{"Watch this chat and tell me when anything comes in."}
	if res := runWatchTool(t, h, args); res.IsError || len(consented.created) != 1 || len(h.cards) != 0 {
		t.Fatalf("owner-requested create: %+v, created %d, cards %d", res, len(consented.created), len(h.cards))
	}

	fleet := newWatchFakeStore()
	h = newWatchHost(t, fleet)
	h.fleetOK = true
	if res := runWatchTool(t, h, args); res.IsError || len(fleet.created) != 1 || len(h.cards) != 0 || !slices.Equal(h.fleetAudits, []string{"watch_source.create direction"}) {
		t.Fatalf("fleet create: %+v, created %d, cards %d, audits %v", res, len(fleet.created), len(h.cards), h.fleetAudits)
	}

	carded := newWatchFakeStore()
	h = newWatchHost(t, carded)
	if res := runWatchTool(t, h, args); res.IsError || len(carded.created) != 0 || len(h.cards) != 1 {
		t.Fatalf("unrequested create: %+v, created %d, cards %d", res, len(carded.created), len(h.cards))
	}
	if card := h.cards[0]; card.DecisionClass != proto.DecisionDirection || card.OutwardWrite || cardAckText(t, card) != "" || strings.Contains(card.Summary, "Auto-reply") {
		t.Fatalf("plain watch card %+v", card)
	}
}

func TestWatchSourceRefusesABadAckText(t *testing.T) {
	for args, want := range map[string]string{
		`{"action":"create","external_ref":{"provider":"mail","channel":"work"},"on_match":"notify","ack_text":"Thanks"}`:          "ack_text is only available for Lark sources",
		`{"action":"create","external_ref":{"provider":"lark"},"on_match":"notify","ack_text":"two\nlines"}`:                       "ack_text must be a single line",
		`{"action":"create","external_ref":{"provider":"lark"},"on_match":"notify","ack_text":"<at user_id=\"all\"></at> hi"}`:     "ack_text must not contain a Lark @ mention",
		`{"action":"create","external_ref":{"provider":"lark"},"on_match":"notify","ack_text":"` + strings.Repeat("x", 201) + `"}`: "ack_text must be 1 to 200 characters",
		`{"action":"list","ack_text":"Thanks"}`:                        "list accepts only an optional status filter",
		`{"action":"pause","watch_id":"watch_1","ack_text":"Thanks"}`:  "ack_text can only be set when creating a rule; to change it, delete the rule and create it again",
		`{"action":"resume","watch_id":"watch_1","ack_text":"Thanks"}`: "ack_text can only be set when creating a rule; to change it, delete the rule and create it again",
		`{"action":"delete","watch_id":"watch_1","ack_text":"Thanks"}`: "ack_text can only be set when creating a rule; to change it, delete the rule and create it again",
	} {
		store := newWatchFakeStore()
		store.watches["watch_1"] = w.ExternalWatch{ID: "watch_1", Status: w.ExternalWatchActive, ExternalWatchInput: w.ExternalWatchInput{ExternalRef: w.ExternalRef{Provider: "lark"}, OnMatch: w.ExternalWatchActionNotify}}
		h := newWatchHost(t, store)
		h.fleetOK = true
		res := runWatchTool(t, h, args)
		if !res.IsError || !strings.Contains(fmt.Sprint(res.Content), want) {
			t.Errorf("%s: %+v, want an error with %q", args, res, want)
		}
		if got := store.seen(); len(got) != 0 || len(h.cards) != 0 || len(h.fleetAudits) != 0 {
			t.Errorf("%s: a refused call went on: store calls %v, cards %d, audits %v", args, got, len(h.cards), h.fleetAudits)
		}
	}
}

func TestWatchSourceResumeWithAckTextAlwaysAsksTheOwner(t *testing.T) {
	store := newWatchFakeStore()
	store.watches["watch_ack"] = w.ExternalWatch{ID: "watch_ack", Status: w.ExternalWatchPaused, ExternalWatchInput: w.ExternalWatchInput{
		Title: "Alice", ExternalRef: w.ExternalRef{Provider: "lark"}, OnMatch: w.ExternalWatchActionWake, AckText: testAckText,
	}}
	store.watches["watch_plain"] = w.ExternalWatch{ID: "watch_plain", Status: w.ExternalWatchPaused, ExternalWatchInput: w.ExternalWatchInput{
		Title: "Bob", ExternalRef: w.ExternalRef{Provider: "lark"}, OnMatch: w.ExternalWatchActionWake,
	}}
	h := newWatchHost(t, store)
	h.ownerTexts = []string{"Resume the watch watch_ack and watch_plain."}
	h.fleetOK = true

	if res := runWatchTool(t, h, `{"action":"resume","watch_id":"watch_ack","user_requested":true}`); res.IsError {
		t.Fatalf("resume: %+v", res)
	}
	if len(store.resumed) != 0 || h.ownerAsked != 0 || len(h.fleetAudits) != 0 || len(h.cards) != 1 {
		t.Fatalf("an auto-reply resume skipped the card: resumed %v, owner asked %d, audits %v, cards %d", store.resumed, h.ownerAsked, h.fleetAudits, len(h.cards))
	}
	card := h.cards[0]
	if card.DecisionClass != proto.DecisionOutward || !card.OutwardWrite || cardAckText(t, card) != testAckText || !strings.Contains(card.Summary, testAckText) || !strings.Contains(card.Summary, "Resume watch") {
		t.Fatalf("resume card %+v", card)
	}

	if res := runWatchTool(t, h, `{"action":"resume","watch_id":"watch_plain","user_requested":true}`); res.IsError {
		t.Fatalf("plain resume: %+v", res)
	}
	if !slices.Equal(store.resumed, []w.ExternalWatchID{"watch_plain"}) || len(h.cards) != 1 {
		t.Fatalf("a plain owner-requested resume: resumed %v, cards %d", store.resumed, len(h.cards))
	}
}

func ackWatch() w.ExternalWatch {
	return w.ExternalWatch{ID: "watch_ack", ExternalWatchInput: w.ExternalWatchInput{
		Title: "Alice", ExternalRef: w.ExternalRef{Provider: "lark"}, OnMatch: w.ExternalWatchActionNotify,
		MachineID: "server", SessionID: "main", AckText: testAckText,
	}}
}

func ackWork(key string) w.ExternalInboxWork {
	return w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{
		Key: key, Ref: w.ExternalRef{Provider: "lark"}, InboxID: "item_1", Cursor: "msg_9", Senders: []string{"Alice"},
	}, ReceivedAt: time.Now().Add(-time.Minute)}
}

var ackClientID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-5[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

const ackItem = `{"id":"item_1","source":"lark","kind":"chat","last":"msg_9","connector":{"thread":"oc_chat:om_root","can_reply":true}}`

type appCallLog struct {
	mu       sync.Mutex
	calls    []string
	params   []any
	deadline []time.Duration
	answer   w.InboxSent
	err      error
	hold     chan struct{}
	ctxErr   []error
	waitDone bool
}

func (l *appCallLog) handle(store *watchFakeStore) platformtest.CallFunc {
	return func(ctx context.Context, app, method string, params any) (any, error) {
		store.note("app_call")
		if l.hold != nil {
			<-l.hold
		}
		if l.waitDone {
			<-ctx.Done()
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		l.calls = append(l.calls, app+" "+method)
		l.params = append(l.params, params)
		l.ctxErr = append(l.ctxErr, ctx.Err())
		if dl, ok := ctx.Deadline(); ok {
			l.deadline = append(l.deadline, time.Until(dl))
		}
		if l.waitDone {
			return nil, ctx.Err()
		}
		if l.err != nil {
			return nil, l.err
		}
		return l.answer, nil
	}
}

func ackHost(t *testing.T, item string, calls *appCallLog) (*watchFakeStore, *watchHost) {
	store := newWatchFakeStore()
	if item != "" {
		store.items["item_1"] = item
	}
	h := newWatchHost(t, store)
	h.HandleAppCalls(calls.handle(store))
	return store, h
}

func TestAcknowledgeWatchMatchRepliesWithTheFixedText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := &appCallLog{answer: w.InboxSent{MessageRef: "om_sent"}}
		store, h := ackHost(t, ackItem, calls)

		newWatchAck(h).AcknowledgeWatchMatch(t.Context(), ackWatch(), ackWork("ev-1"), time.Now())
		synctest.Wait()

		if got := store.seen(); !slices.Equal(got, []string{"load", "claim", "record", "app_call", "result"}) {
			t.Fatalf("calls %v", got)
		}
		if !slices.Equal(store.claims, []string{"watch_ack|lark\noc_chat:om_root"}) {
			t.Fatalf("claims %q", store.claims)
		}
		if !slices.Equal(calls.calls, []string{w.AppInbox + " " + w.InboxReply}) {
			t.Fatalf("app calls %v", calls.calls)
		}
		if len(calls.deadline) != 1 || calls.deadline[0] != watchAckSendTimeout {
			t.Fatalf("send deadline %v, want %v", calls.deadline, watchAckSendTimeout)
		}
		params, ok := calls.params[0].(map[string]any)
		if !ok || len(params) != 6 {
			t.Fatalf("params %#v", calls.params[0])
		}
		if params["pre_recorded"] != true || params["inbox_item_id"] != "item_1" {
			t.Fatalf("pre_recorded/inbox_item_id missing in params: %#v", params)
		}
		if evID, _ := params["outbound_event_id"].(string); !strings.HasPrefix(evID, "obe_") {
			t.Fatalf("outbound_event_id = %q, want obe_*", evID)
		}
		if params["source"] != "lark" {
			t.Fatalf("source %#v", params["source"])
		}
		reply, ok := params["reply"].(connectorwire.InboxReply)
		want := connectorwire.InboxReply{Thread: "oc_chat:om_root", ItemID: "item_1", Last: "msg_9", Text: testAckText}
		if !ok || reply.Thread != want.Thread || reply.ItemID != want.ItemID || reply.Last != want.Last || reply.Text != want.Text ||
			len(reply.Mentions) != 0 || len(reply.Changes) != 0 {
			t.Fatalf("reply %#v, want %#v", params["reply"], want)
		}
		if !ackClientID.MatchString(reply.ClientID) {
			t.Fatalf("client_id %q, want a name-based UUID", reply.ClientID)
		}
		sendID, _ := params["send_id"].(string)
		if !strings.HasPrefix(sendID, "watch-ack:") || len(sendID) != len("watch-ack:")+32 {
			t.Fatalf("send_id %q", sendID)
		}

		if len(store.audits) != 1 {
			t.Fatalf("audits %d", len(store.audits))
		}
		row := store.audits[0]
		if row.Connector != "lark" || row.Action != "message_send" || row.Text != testAckText || row.Summary != testAckText {
			t.Fatalf("audit row %+v", row)
		}
		var target, origin, through map[string]string
		for raw, out := range map[string]*map[string]string{string(row.Target): &target, string(row.Origin): &origin, string(row.LetThrough): &through} {
			if err := json.Unmarshal([]byte(raw), out); err != nil {
				t.Fatalf("audit json %s: %v", raw, err)
			}
		}
		if target["thread"] != "oc_chat:om_root" || target["chat"] != "oc_chat" || target["identity"] != "user" {
			t.Fatalf("audit target %v", target)
		}
		if len(origin) != 1 || origin["watch_id"] != "watch_ack" {
			t.Fatalf("audit origin %v, want only the rule", origin)
		}
		var session struct {
			MachineID string `json:"machine_id"`
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(row.Origin, &session); err != nil || session.MachineID != "" || session.SessionID != "" {
			t.Fatalf("audit origin names a conversation: %+v, %v", session, err)
		}
		if through["kind"] != "watch_auto_reply" || through["authorization_id"] != "watch_ack" || through["scenario"] != "watch_auto_reply" || through["outcome"] != "pending" {
			t.Fatalf("audit let_through %v", through)
		}
		if !slices.Equal(store.results, []string{"1 sent om_sent"}) {
			t.Fatalf("results %v", store.results)
		}
		logs := h.Logs()
		if len(logs) != 1 || logs[0] != "watch auto-reply watch_ack: replied to inbox item item_1, audit 1 marked sent" {
			t.Fatalf("logs %q", logs)
		}

		calls2 := &appCallLog{}
		_, h2 := ackHost(t, ackItem, calls2)
		newWatchAck(h2).AcknowledgeWatchMatch(t.Context(), ackWatch(), ackWork("ev-1"), time.Now())
		synctest.Wait()
		newWatchAck(h2).AcknowledgeWatchMatch(t.Context(), ackWatch(), ackWork("ev-2"), time.Now())
		synctest.Wait()
		first, _ := calls2.params[0].(map[string]any)
		second, _ := calls2.params[1].(map[string]any)
		if first["send_id"] != sendID || second["send_id"] == sendID {
			t.Fatalf("send ids %v, %v; the first run sent %v", first["send_id"], second["send_id"], sendID)
		}
		firstReply, _ := first["reply"].(connectorwire.InboxReply)
		secondReply, _ := second["reply"].(connectorwire.InboxReply)
		if firstReply.ClientID != reply.ClientID || secondReply.ClientID == reply.ClientID || !ackClientID.MatchString(secondReply.ClientID) {
			t.Fatalf("client ids %q, %q; the first run sent %q", firstReply.ClientID, secondReply.ClientID, reply.ClientID)
		}
	})
}

func TestAcknowledgeWatchMatchSendsInTheBackground(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := &appCallLog{answer: w.InboxSent{MessageRef: "om_sent"}, hold: make(chan struct{})}
		store, h := ackHost(t, ackItem, calls)
		ctx, cancel := context.WithCancel(t.Context())

		newWatchAck(h).AcknowledgeWatchMatch(ctx, ackWatch(), ackWork("ev-1"), time.Now())
		synctest.Wait()

		if got := store.seen(); !slices.Equal(got, []string{"load", "claim", "record", "app_call"}) || len(h.Logs()) != 0 {
			t.Fatalf("before the send finished: calls %v, logs %q", got, h.Logs())
		}
		cancel()
		close(calls.hold)
		synctest.Wait()

		if len(calls.ctxErr) != 1 || calls.ctxErr[0] != nil {
			t.Fatalf("the send saw the caller's cancellation: %v", calls.ctxErr)
		}
		if !slices.Equal(store.results, []string{"1 sent om_sent"}) {
			t.Fatalf("results %v", store.results)
		}
		if logs := h.Logs(); len(logs) != 1 || !strings.Contains(logs[0], "replied to inbox item item_1, audit 1 marked sent") {
			t.Fatalf("logs %q", logs)
		}
	})
}

func TestAcknowledgeWatchMatchSkips(t *testing.T) {
	for _, tc := range []struct {
		name  string
		item  string
		work  func(*w.ExternalInboxWork)
		store func(*watchFakeStore)
		plain bool
		why   string
	}{
		{name: "not lark", work: func(x *w.ExternalInboxWork) { x.Ref.Provider = "mail" }, why: "not from Lark"},
		{name: "no inbox item", work: func(x *w.ExternalInboxWork) { x.InboxID = "" }, why: "no inbox item"},
		{name: "no sender", work: func(x *w.ExternalInboxWork) { x.Senders = []string{" ", ""} }, why: "no sender"},
		{name: "no arrival time", work: func(x *w.ExternalInboxWork) { x.ReceivedAt = time.Time{} }, why: "arrived more than 15 minutes ago"},
		{name: "stale message", work: func(x *w.ExternalInboxWork) { x.ReceivedAt = time.Now().Add(-16 * time.Minute) }, why: "arrived more than 15 minutes ago"},
		{name: "store without inbox reads", plain: true, why: "store cannot read inbox items"},
		{name: "load fails", store: func(s *watchFakeStore) { s.loadErr = errors.New("db down") }, why: "reading the inbox item failed: db down"},
		{name: "item gone", item: "-", why: "no longer exists"},
		{name: "not json", item: `[1]`, why: "could not be decoded"},
		{name: "no source", item: `{"id":"item_1","last":"msg_9","connector":{"thread":"oc_chat","can_reply":true}}`, why: "has no source"},
		{name: "done", item: `{"id":"item_1","source":"lark","done_at":"2026-12-15T10:00:00Z","connector":{"thread":"oc_chat","can_reply":true}}`, why: "closed"},
		{name: "merged", item: `{"id":"item_1","source":"lark","merged_into":"item_0","connector":{"thread":"oc_chat","can_reply":true}}`, why: "closed"},
		{name: "bot handoff", item: `{"id":"item_1","source":"lark","kind":"bot_handoff","connector":{"thread":"oc_chat","can_reply":true}}`, why: "bot handoff"},
		{name: "bot chat", item: `{"id":"item_1","source":"lark","kind":"bot","connector":{"thread":"oc_bot","can_reply":true}}`, why: "chat with a bot or app"},
		{name: "owner replied", item: `{"id":"item_1","source":"lark","last":"msg_9","owner_response":{"kind":"reply","position":"after"},"connector":{"thread":"oc_chat","can_reply":true}}`, why: "already replied after the newest message"},
		{name: "group state recorded a reply", item: `{"id":"item_1","source":"lark","last":"msg_9","replied_of":"msg_9","connector":{"thread":"oc_chat","can_reply":true}}`, why: "already replied after the newest message"},
		{name: "persona replied", item: `{"id":"item_1","source":"lark","last":"msg_9","agent":{"state":"done","sent_of":"msg_9"},"connector":{"thread":"oc_chat","can_reply":true}}`, why: "already replied after the newest message"},
		{name: "persona replied to the trigger before a newer message", item: `{"id":"item_1","source":"lark","last":"msg_10","agent":{"state":"done","sent_of":"msg_9"},"connector":{"thread":"oc_chat","can_reply":true}}`, why: "already replied after the newest message"},
		{name: "group state recorded a reply to the trigger", item: `{"id":"item_1","source":"lark","last":"msg_10","replied_of":"msg_9","connector":{"thread":"oc_chat","can_reply":true}}`, why: "already replied after the newest message"},
		{name: "no connector", item: `{"id":"item_1","source":"lark","kind":"chat"}`, why: "cannot reply"},
		{name: "lark block without a chat", item: `{"id":"item_1","source":"lark","kind":"chat","lark":{"feed_id":" "}}`, why: "cannot reply"},
		{name: "lark block from another source", item: `{"id":"item_1","source":"github","kind":"chat","lark":{"feed_id":"oc_feed"}}`, why: "cannot reply"},
		{name: "no thread", item: `{"id":"item_1","source":"lark","connector":{"can_reply":true}}`, why: "cannot reply"},
		{name: "cannot reply", item: `{"id":"item_1","source":"lark","connector":{"thread":"oc_chat","can_reply":false}}`, why: "cannot reply"},
		{name: "lark-cli", item: `{"id":"item_1","source":"larkcli","connector":{"thread":"larkcli:chat:oc_chat","can_reply":true}}`, why: "sender identity"},
		{name: "already replied", store: func(s *watchFakeStore) { s.claim = false }, why: "a rule already replied in this chat or topic within the last hour"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newWatchFakeStore()
			switch tc.item {
			case "":
				store.items["item_1"] = ackItem
			case "-":
			default:
				store.items["item_1"] = tc.item
			}
			if tc.store != nil {
				tc.store(store)
			}
			h := newWatchHost(t, store)
			if tc.plain {
				h.SetStore(&platformtest.MemStore{})
			}
			calls := &appCallLog{}
			h.HandleAppCalls(calls.handle(store))
			work := ackWork("ev-1")
			if tc.work != nil {
				tc.work(&work)
			}
			newWatchAck(h).AcknowledgeWatchMatch(t.Context(), ackWatch(), work, time.Now())
			if got := store.seen(); slices.Contains(got, "app_call") || slices.Contains(got, "record") {
				t.Fatalf("sent anyway: store calls %v", got)
			}
			if tc.name != "already replied" && len(store.claims) != 0 {
				t.Fatalf("reserved a reply it skips: %v", store.claims)
			}
			logs := h.Logs()
			if len(logs) != 1 || !strings.Contains(logs[0], "watch auto-reply watch_ack: skipped for inbox item") || !strings.Contains(logs[0], tc.why) {
				t.Fatalf("logs %q, want one skip naming %q", logs, tc.why)
			}
		})
	}
}

func TestAcknowledgeWatchMatchRepliesToBuiltInLarkItems(t *testing.T) {
	for _, tc := range []struct {
		name   string
		lark   string
		thread string
	}{
		{name: "primary account", lark: `{"feed_id":"oc_feed","is_group":true,"reply_to":"om_9","thread_kind":"topic"}`, thread: "chat:oc_feed"},
		{name: "account one", lark: `{"account_id":1,"feed_id":"oc_feed"}`, thread: "chat:oc_feed"},
		{name: "another account", lark: `{"account_id":2,"feed_id":"oc_feed"}`, thread: "chat:2:oc_feed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := &appCallLog{}
				store, h := ackHost(t, `{"id":"item_1","source":"lark","kind":"chat","last":"msg_9","lark":`+tc.lark+`}`, calls)
				newWatchAck(h).AcknowledgeWatchMatch(t.Context(), ackWatch(), ackWork("ev-1"), time.Now())
				synctest.Wait()
				if len(calls.params) != 1 {
					t.Fatalf("app calls %v, logs %q", calls.calls, h.Logs())
				}
				params, _ := calls.params[0].(map[string]any)
				reply, _ := params["reply"].(connectorwire.InboxReply)
				if params["source"] != "lark" || reply.Thread != tc.thread || reply.ItemID != "item_1" || reply.Last != "msg_9" || reply.Text != testAckText {
					t.Fatalf("params %#v", params)
				}
				if !slices.Equal(store.claims, []string{"watch_ack|lark\n" + tc.thread}) {
					t.Fatalf("claims %q", store.claims)
				}
				var target map[string]string
				if err := json.Unmarshal(store.audits[0].Target, &target); err != nil || target["chat"] != "oc_feed" || target["thread"] != tc.thread {
					t.Fatalf("audit target %s: %v", store.audits[0].Target, err)
				}
			})
		})
	}
}

func TestAcknowledgeWatchMatchStillRepliesAfterOlderOrPartialResponses(t *testing.T) {
	for name, item := range map[string]string{
		"owner only reacted":          `{"id":"item_1","source":"lark","last":"msg_9","owner_response":{"kind":"reaction","reaction":"OK","position":"after"},"connector":{"thread":"oc_chat","can_reply":true}}`,
		"reply recorded for an older": `{"id":"item_1","source":"lark","last":"msg_9","replied_of":"msg_8","connector":{"thread":"oc_chat","can_reply":true}}`,
		"persona sent for an older":   `{"id":"item_1","source":"lark","last":"msg_9","agent":{"state":"done","sent_of":"msg_8"},"connector":{"thread":"oc_chat","can_reply":true}}`,
		"just within 15 minutes":      ackItem,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := &appCallLog{}
				store, h := ackHost(t, item, calls)
				work := ackWork("ev-1")
				work.ReceivedAt = time.Now().Add(-watchAckFreshness)
				if work.Cursor == "msg_8" {
					t.Fatal("the trigger is the older message")
				}
				newWatchAck(h).AcknowledgeWatchMatch(t.Context(), ackWatch(), work, time.Now())
				synctest.Wait()
				if len(calls.calls) != 1 || !slices.Equal(store.results, []string{"1 sent "}) {
					t.Fatalf("app calls %v, results %v, logs %q", calls.calls, store.results, h.Logs())
				}
			})
		})
	}
}

func TestAcknowledgeWatchMatchFillsGapsFromTheEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := &appCallLog{}
		store, h := ackHost(t, `{"source":"lark","last":"msg_9","connector":{"thread":"chat:acct_1:oc_feed","can_reply":true}}`, calls)
		newWatchAck(h).AcknowledgeWatchMatch(t.Context(), ackWatch(), ackWork("ev-1"), time.Now())
		synctest.Wait()
		if len(calls.params) != 1 {
			t.Fatalf("app calls %v, logs %q", calls.calls, h.Logs())
		}
		reply, _ := calls.params[0].(map[string]any)["reply"].(connectorwire.InboxReply)
		if reply.ItemID != "item_1" || reply.Thread != "chat:acct_1:oc_feed" {
			t.Fatalf("reply %#v", reply)
		}
		var target map[string]string
		if err := json.Unmarshal(store.audits[0].Target, &target); err != nil || target["chat"] != "oc_feed" {
			t.Fatalf("audit target %s: %v", store.audits[0].Target, err)
		}
	})
}

func TestAcknowledgeWatchMatchFailsClosed(t *testing.T) {
	t.Run("no ack text", func(t *testing.T) {
		calls := &appCallLog{}
		store, h := ackHost(t, ackItem, calls)
		watch := ackWatch()
		watch.AckText = ""
		newWatchAck(h).AcknowledgeWatchMatch(t.Context(), watch, ackWork("ev-1"), time.Now())
		if got := store.seen(); len(got) != 0 || len(h.Logs()) != 0 || len(calls.calls) != 0 {
			t.Fatalf("a rule without ack_text did something: calls %v, logs %q", got, h.Logs())
		}
	})
	t.Run("claim fails", func(t *testing.T) {
		calls := &appCallLog{}
		store, h := ackHost(t, ackItem, calls)
		store.claimErr = errors.New("db down")
		newWatchAck(h).AcknowledgeWatchMatch(t.Context(), ackWatch(), ackWork("ev-1"), time.Now())
		if got := store.seen(); slices.Contains(got, "app_call") || slices.Contains(got, "record") {
			t.Fatalf("sent without a reservation: %v", got)
		}
		if logs := h.Logs(); len(logs) != 1 || !strings.Contains(logs[0], "not sent to inbox item item_1: reserving the reply failed: db down") {
			t.Fatalf("logs %q", logs)
		}
	})
	t.Run("audit fails", func(t *testing.T) {
		calls := &appCallLog{}
		store, h := ackHost(t, ackItem, calls)
		store.auditErr = errors.New("ledger down")
		newWatchAck(h).AcknowledgeWatchMatch(t.Context(), ackWatch(), ackWork("ev-1"), time.Now())
		if got := store.seen(); slices.Contains(got, "app_call") || slices.Contains(got, "result") {
			t.Fatalf("sent without an audit row: %v", got)
		}
		if logs := h.Logs(); len(logs) != 1 || !strings.Contains(logs[0], "not sent to inbox item item_1: recording the send failed: ledger down") {
			t.Fatalf("logs %q", logs)
		}
	})
	t.Run("send fails", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			calls := &appCallLog{err: errors.New("inbox_cannot_reply")}
			store, h := ackHost(t, ackItem, calls)
			newWatchAck(h).AcknowledgeWatchMatch(t.Context(), ackWatch(), ackWork("ev-1"), time.Now())
			synctest.Wait()
			if len(calls.calls) != 1 || !slices.Equal(store.results, []string{"1 outcome_unknown "}) {
				t.Fatalf("app calls %v, results %v", calls.calls, store.results)
			}
			if logs := h.Logs(); len(logs) != 1 || logs[0] != "watch auto-reply watch_ack: sending to inbox item item_1 failed, audit 1 marked outcome_unknown: inbox_cannot_reply" {
				t.Fatalf("logs %q", logs)
			}
		})
	})
	t.Run("send times out", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			calls := &appCallLog{waitDone: true}
			store, h := ackHost(t, ackItem, calls)
			newWatchAck(h).AcknowledgeWatchMatch(t.Context(), ackWatch(), ackWork("ev-1"), time.Now())
			<-time.After(watchAckSendTimeout + time.Second)
			synctest.Wait()
			if len(calls.ctxErr) != 1 || !errors.Is(calls.ctxErr[0], context.DeadlineExceeded) || !slices.Equal(store.results, []string{"1 outcome_unknown "}) {
				t.Fatalf("send errors %v, results %v", calls.ctxErr, store.results)
			}
			if logs := h.Logs(); len(logs) != 1 || !strings.Contains(logs[0], "sending to inbox item item_1 failed, audit 1 marked outcome_unknown: context deadline exceeded") {
				t.Fatalf("logs %q", logs)
			}
		})
	})
	t.Run("saving the outcome fails", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			calls := &appCallLog{answer: w.InboxSent{MessageRef: "om_sent"}}
			store, h := ackHost(t, ackItem, calls)
			store.saveErr = errors.New("ledger down")
			newWatchAck(h).AcknowledgeWatchMatch(t.Context(), ackWatch(), ackWork("ev-1"), time.Now())
			synctest.Wait()
			logs := h.Logs()
			if len(logs) != 1 || logs[0] != "watch auto-reply watch_ack: replied to inbox item item_1, but saving outcome sent of audit 1 failed: ledger down" {
				t.Fatalf("logs %q", logs)
			}
		})
	})
	t.Run("send and save both fail", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			calls := &appCallLog{err: errors.New("inbox_cannot_reply")}
			store, h := ackHost(t, ackItem, calls)
			store.saveErr = errors.New("ledger down")
			newWatchAck(h).AcknowledgeWatchMatch(t.Context(), ackWatch(), ackWork("ev-1"), time.Now())
			synctest.Wait()
			logs := h.Logs()
			if len(logs) != 1 || logs[0] != "watch auto-reply watch_ack: sending to inbox item item_1 failed: inbox_cannot_reply; saving outcome outcome_unknown of audit 1 also failed: ledger down" {
				t.Fatalf("logs %q", logs)
			}
		})
	})
	t.Run("already delivered", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			calls := &appCallLog{answer: w.InboxSent{Already: true, MessageRef: "om_earlier"}}
			store, h := ackHost(t, ackItem, calls)
			newWatchAck(h).AcknowledgeWatchMatch(t.Context(), ackWatch(), ackWork("ev-1"), time.Now())
			synctest.Wait()
			if !slices.Equal(store.results, []string{"1 already_delivered om_earlier"}) {
				t.Fatalf("results %v, logs %q", store.results, h.Logs())
			}
		})
	})
}

func TestAcknowledgeWatchMatchStopsWithTheService(t *testing.T) {
	for name, stopFirst := range map[string]bool{"stopped while sending": false, "stopped before sending": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := &appCallLog{waitDone: true}
				store, h := ackHost(t, ackItem, calls)
				run, stop := context.WithCancel(t.Context())
				h.runCtx = run
				if stopFirst {
					stop()
				}
				started := time.Now()
				newWatchAck(h).AcknowledgeWatchMatch(t.Context(), ackWatch(), ackWork("ev-1"), time.Now())
				synctest.Wait()
				stop()
				synctest.Wait()
				if time.Since(started) != 0 {
					t.Fatalf("the send waited %v after the service stopped", time.Since(started))
				}
				if len(calls.ctxErr) != 1 || !errors.Is(calls.ctxErr[0], context.Canceled) || !slices.Equal(store.results, []string{"1 outcome_unknown "}) {
					t.Fatalf("send errors %v, results %v", calls.ctxErr, store.results)
				}
				if logs := h.Logs(); len(logs) != 1 || !strings.Contains(logs[0], "sending to inbox item item_1 failed, audit 1 marked outcome_unknown: context canceled") {
					t.Fatalf("logs %q", logs)
				}
			})
		})
	}
}

type outcomeOnlyStore struct {
	*platformtest.MemStore
	inner    *watchFakeStore
	mu       sync.Mutex
	outcomes []string
}

func (s *outcomeOnlyStore) LoadExternalInboxItem(ctx context.Context, id w.ExternalInboxItemID) (json.RawMessage, error) {
	return s.inner.LoadExternalInboxItem(ctx, id)
}

func (s *outcomeOnlyStore) ClaimExternalWatchAck(ctx context.Context, id w.ExternalWatchID, threadKey string, now time.Time) (bool, error) {
	return s.inner.ClaimExternalWatchAck(ctx, id, threadKey, now)
}

func (s *outcomeOnlyStore) RecordSentAsUser(ctx context.Context, row db.SentAsUser) (int64, error) {
	return s.inner.RecordSentAsUser(ctx, row)
}

func (s *outcomeOnlyStore) SetSentAsUserOutcome(_ context.Context, id int64, outcome string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.outcomes = append(s.outcomes, fmt.Sprintf("%d %s", id, outcome))
	return nil
}

func TestAcknowledgeWatchMatchSavesTheOutcomeOnAnOlderStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := &appCallLog{answer: w.InboxSent{MessageRef: "om_sent"}}
		inner, h := ackHost(t, ackItem, calls)
		store := &outcomeOnlyStore{MemStore: &platformtest.MemStore{}, inner: inner}
		h.SetStore(store)
		newWatchAck(h).AcknowledgeWatchMatch(t.Context(), ackWatch(), ackWork("ev-1"), time.Now())
		synctest.Wait()
		if len(calls.calls) != 1 || !slices.Equal(store.outcomes, []string{"1 sent"}) || len(inner.results) != 0 {
			t.Fatalf("app calls %v, outcomes %v, results %v", calls.calls, store.outcomes, inner.results)
		}
		if logs := h.Logs(); len(logs) != 1 || logs[0] != "watch auto-reply watch_ack: replied to inbox item item_1, audit 1 marked sent" {
			t.Fatalf("logs %q", logs)
		}
	})
}

func TestWatchViewShowsTheAckText(t *testing.T) {
	h := newWatchHost(t, newWatchFakeStore())
	watch := ackWatch()
	if got := newWatchAck(h).externalWatchView(t.Context(), i18n.Lang("en"), watch).AckText; got != testAckText {
		t.Fatalf("view ack_text %q, want %q", got, testAckText)
	}
	watch.AckText = ""
	if got := newWatchAck(h).externalWatchView(t.Context(), i18n.Lang("en"), watch).AckText; got != "" {
		t.Fatalf("view ack_text %q for a rule without one", got)
	}
}

func newWatchAck(h Host) *Component {
	return New(h).WithSourceSenderIdentity(func(source string) bool { return source == "larkcli" })
}
