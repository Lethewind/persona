package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	channelbook "github.com/nwverse/persona/server/internal/assistant/conversation/channels"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/infoaccess"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (s *Service) claimChannelMessage(id, msg string) (bool, error) {
	admission, err := s.channels().Admit(context.Background(), id, channel.Message{ID: msg}, "", 0)
	return admission != nil, err
}

func openChannelDB(t *testing.T, dsn string) *db.DB {
	t.Helper()
	store, err := db.Open(t.Context(), dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	return store
}

func receiveDBAdmission(t *testing.T, service *Service, m channel.Message) {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ChannelReceive(t.Context(), ChannelReceive{Channel: "examplechat", Message: raw, Action: "original-owner-action"}); err != nil {
		t.Fatal(err)
	}
}

func channelReceipt(t *testing.T, store channelbook.AdmissionStore, seq int64) db.ChannelAdmission {
	t.Helper()
	row, err := store.ChannelAdmission(t.Context(), seq)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func recordChannelSend(sent *[]map[string]any) appAnswer {
	return func(p json.RawMessage) (any, error) {
		var m map[string]any
		if err := json.Unmarshal(p, &m); err != nil {
			return nil, err
		}
		*sent = append(*sent, m)
		return map[string]any{}, nil
	}
}

func exampleChannelSink(f *fakeHub, maxText int) *[]map[string]any {
	var sent []map[string]any
	f.answerApp(AppChannels, ChannelsList, func(json.RawMessage) (any, error) {
		return map[string]any{"channels": []channel.View{{ID: "examplechat", Name: "Example Chat", Kind: channel.KindIM, Source: channel.SourcePlugin,
			Installed: true, State: channel.StateConnected, Capabilities: channel.Capabilities{MaxText: maxText}}}}, nil
	})
	f.answerApp(AppChannels, ChannelsSend, recordChannelSend(&sent))
	return &sent
}

// endedRunHub is a run whose turn is over (not working) and whose transcript ends on a tool result: its last words
// are not written yet. clock moves the service's clock.
func endedRunHub(t *testing.T) (*Service, *pagedHub, *[]map[string]any, *channel.Run, func(time.Duration)) {
	t.Helper()
	f := newFakeHub().withMachine()
	h := &pagedHub{Hub: f, page: 50, full: map[string]string{}, items: []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "查一下", ClientMsgID: "examplechat-m9"},
		{ID: "t2", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu1", ToolName: "Bash"},
		{ID: "r3", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu1", Text: "ok"},
	}}
	sent := exampleChannelSink(f, 2000)
	st := &memStore{}
	s := withSettings(t, f, New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)}))
	now := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	driveChannels(s, func() time.Time { return now })
	f.setSessions("server", proto.Session{SessionID: "s1", MachineID: "server", Assistant: true})
	r := &channel.Run{ID: "examplechat_m9", Channel: "examplechat", MachineID: "server", SessionID: "s1", ReplyTo: "m9",
		MsgIDs: []string{"examplechat-m9"}, Started: now.Add(-time.Minute), Seen: true}
	s.channels().Start(r, nil)
	return s, h, sent, r, func(d time.Duration) { now = now.Add(d) }
}

func sentText(sent []map[string]any) string {
	var out []string
	for _, m := range sent {
		t, _ := m["text"].(string)
		out = append(out, t)
	}
	return strings.Join(out, "\n")
}

// hungAppCall is AppCall's part for hangChannel: the error a call ends with, or nil to answer it as usual.
func (f *fakeHub) hungAppCall(ctx context.Context, p AppCall) error {
	f.mu.Lock()
	hung := f.hungChannel
	f.mu.Unlock()
	if hung == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.AppID == AppChannels && p.Method == ChannelsSend {
		var m struct{ Channel string }
		_ = json.Unmarshal(p.Params, &m)
		if m.Channel == hung {
			<-ctx.Done()
			return ctx.Err()
		}
	}
	return nil
}

func channelAPIRequest(t *testing.T, s *Service, method, path, role, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if role != "" {
		req.Header.Set(RoleHeader, role)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

// newTextAskService: a connected text-only plugin channel "examplechat" with its ixs already asked; records notes and resolutions.
func newTextAskService(t *testing.T, ixs ...proto.Interaction) (*Service, *fakeHub, *[]map[string]any, *[]map[string]any) {
	return newTextAskServiceWithResolve(t, nil, ixs...)
}

// newTextAskServiceWithResolve is newTextAskService with a custom interactions.resolve answer (nil: always ok).
func newTextAskServiceWithResolve(t *testing.T, resolve appAnswer, ixs ...proto.Interaction) (*Service, *fakeHub, *[]map[string]any, *[]map[string]any) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.settings = &Settings{MachineID: "server", Main: "m1"}
	var notes, resolves []map[string]any
	f.answerApp(AppChannels, ChannelsList, func(json.RawMessage) (any, error) {
		return map[string]any{"channels": []channel.View{{ID: "examplechat", Name: "Example Chat", Kind: channel.KindIM, Source: channel.SourcePlugin,
			Installed: true, State: channel.StateConnected, Capabilities: channel.Capabilities{Asks: channel.AsksText}}}}, nil
	})
	f.answerApp(AppChannels, ChannelsSend, recordChannelSend(&notes))
	f.answerApp(AppInteractions, InteractionsResolve, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		resolves = append(resolves, m)
		if resolve != nil {
			return resolve(p)
		}
		return map[string]any{"ok": true}, nil
	})
	f.mu.Lock()
	f.hubCards = append(f.hubCards, ixs...)
	f.sessions["server"] = []proto.Session{{SessionID: "m1", MachineID: "server"}}
	f.mu.Unlock()
	s := newTestService(t, f)
	now := time.Now()
	var asks []*channel.Ask
	for _, ix := range ixs {
		asks = append(asks, channel.NewAsk("examplechat", ix, now))
	}
	keepAsks(t, s, asks...)
	return s, f, &notes, &resolves
}

// askInState is the channel's pending ask with id ixID as stored now (nil when it was deleted).
func askInState(s *Service, ixID string) *channel.Ask {
	var st struct {
		Asks []*channel.Ask `json:"asks"`
	}
	_, _ = s.store().Setting(context.Background(), channelbook.StateKey, &st)
	for _, a := range st.Asks {
		if a.ID == ixID {
			return a
		}
	}
	return nil
}

// noteTexts joins the note texts sent to the channel.
func noteTexts(notes *[]map[string]any) string {
	var b strings.Builder
	for _, n := range *notes {
		b.WriteString(n["text"].(string))
		b.WriteString("\n")
	}
	return b.String()
}

// sendOnceText is the text of the session.send_once call the channel made ("" when it made none).
func sendOnceText(f *fakeHub) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	text := ""
	for _, c := range f.calls {
		if c.Method != DeviceSessionSendOnce {
			continue
		}
		var p map[string]any
		_ = json.Unmarshal(c.Params, &p)
		text, _ = p["text"].(string)
	}
	return text
}

// channelServiceForKind is a connected plugin channel and an existing main conversation; sent records the sink's replies.
func channelServiceForKind(t *testing.T, kind channel.Kind) (*Service, *fakeHub, *[]map[string]any) {
	t.Helper()
	return pluginChannelService(t, kind, false)
}

func pluginChannelService(t *testing.T, kind channel.Kind, threads bool) (*Service, *fakeHub, *[]map[string]any) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.settings = &Settings{MachineID: "server", Main: "m1"}
	f.setSessions("server", proto.Session{SessionID: "m1", MachineID: "server", Assistant: true})
	var sent []map[string]any
	f.answerApp(AppChannels, ChannelsList, func(json.RawMessage) (any, error) {
		return map[string]any{"channels": []channel.View{{ID: "examplechat", Name: "Example Chat", Kind: kind,
			Source: channel.SourcePlugin, Installed: true, State: channel.StateConnected,
			Capabilities: channel.Capabilities{MaxText: 4000, Threads: threads}}}}, nil
	})
	f.answerApp(AppChannels, ChannelsSend, recordChannelSend(&sent))
	return newTestService(t, f), f, &sent
}

// channelPushService has two connected extension channels and one completed main-chat or scheduled-task turn.
func channelPushService(t *testing.T, main bool) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.ownModels = true // These tests use no model or HTTP transport.
	f.hello.Locale = "en"
	f.settings = &Settings{MachineID: "server", Main: "s1"}
	if !main {
		f.settings.Main = "main"
	}
	f.setSessions("server", proto.Session{SessionID: "s1", Assistant: true})
	f.setItems(proto.Item{ID: "q1", Role: "user", Kind: proto.KindText, Text: "Check status"},
		proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "The full answer"})
	f.answerApp(AppChannels, ChannelsList, func(json.RawMessage) (any, error) {
		var views []channel.View
		for _, id := range []string{"examplechat", "otherchat"} {
			views = append(views, channel.View{ID: id, Name: id, Source: channel.SourcePlugin, Kind: channel.KindIM,
				Installed: true, Enabled: true, State: channel.StateConnected, Capabilities: channel.Capabilities{Push: true}})
		}
		return map[string]any{"channels": views}, nil
	})
	f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) { return FeishuStatus{}, nil })
	s := newTestService(t, f)
	for _, id := range []string{"examplechat", "otherchat"} {
		setChannelFeatures(t, s, id, map[string]bool{channel.FeaturePushes: true, channel.FeatureSync: true})
	}
	if !main {
		setTasks(s, schedule.Task{ID: "task1", Title: "Status report", RunMachineID: "server", RunSessionID: "s1"})
	}
	return s, f
}

func setChannelFeatures(t *testing.T, s *Service, id string, on map[string]bool) {
	t.Helper()
	if err := s.channels().Update(t.Context(), channel.View{ID: id}, channelbook.NewChange(nil, on)); err != nil {
		t.Fatal(err)
	}
}

func enableChannelPushFeishu(f *fakeHub) {
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_owner", PairedAt: time.Unix(100, 0),
			Features: FeishuFeatures{Pushes: true, Sync: true}}, nil
	})
	f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
		return map[string]any{"message_id": "om_push"}, nil
	})
}

func channelUpdateDetail(t *testing.T, rec *httptest.ResponseRecorder) channel.Detail {
	t.Helper()
	var out channel.Detail
	if err := json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != http.StatusOK || err != nil || out.Revision == "" {
		t.Fatalf("PUT = %d %s (decode: %v), want a detail with revision", rec.Code, rec.Body, err)
	}
	return out
}

// queuedRunHub: a run whose message never reached the conversation, seen working and past QueuedMost; status is the session status.
func queuedRunHub(t *testing.T, status string) (*Service, *[]map[string]any, *channel.Run) {
	t.Helper()
	s, h, sent, r, _ := endedRunHub(t)
	h.items = []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "上一轮的问题"},
		{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "上一轮的收尾话"},
	}
	now := s.channels().Now()
	r.MsgIDs, r.Probe = []string{"wechat-9"}, "全新的排队问题"
	r.Started = now.Add(-channel.QueuedMost - time.Minute)
	keepRuns(s, func() time.Time { return now }, r)
	h.Hub.(*fakeHub).setSessions("server", proto.Session{SessionID: "s1", MachineID: "server", Status: status})
	return s, sent, r
}

// feishuHub is a fake hub with the Feishu bot paired with owner (when given), recording what is posted.
func feishuHub(owner string, pairedAt time.Time) (*fakeHub, *[]map[string]any) {
	f := newFakeHub().withMachine()
	var posts []map[string]any
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: owner != "", Enabled: true, Owner: owner, PairedAt: pairedAt, Features: FeishuFeatures{Main: true, Cards: true, TopicCot: true}}, nil
	})
	f.answerApp(AppFeishu, FeishuPost, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		posts = append(posts, m)
		return map[string]any{"message_id": "om_card"}, nil
	})
	f.answerApp(AppFeishu, FeishuUpdateCard, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		m["update"] = true
		posts = append(posts, m)
		return map[string]any{}, nil
	})
	return f, &posts
}

// waitUntil waits up to 5 seconds for ok.
func waitUntil(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) { // sleep-ok: poll interval of a deadline loop; moved unchanged from channels_test.go (#22704)
		if ok() {
			return
		}
	}
	t.Fatal("timed out")
}

// pagedHub answers session.items a page at a time after the seq asked, and session.item whole: the transcript a run's answer is read from.
type pagedHub struct {
	Hub
	items []proto.Item
	page  int
	full  map[string]string
	after []int // the after_seq of each session.items asked
}

func (h *pagedHub) DeviceCall(ctx context.Context, p assistantwire.DeviceCall) (json.RawMessage, error) {
	var a struct {
		SessionID string `json:"session_id"`
		After     int    `json:"after_seq"`
		ItemID    string `json:"item_id"`
		Lazy      bool   `json:"lazy_images"`
	}
	_ = json.Unmarshal(p.Params, &a)
	switch {
	case p.Method == DeviceSessionItems && a.SessionID == "s1" && a.Lazy:
		h.after = append(h.after, a.After)
		var page []proto.Item
		for _, it := range h.items {
			if it.Seq > a.After && len(page) < h.page {
				page = append(page, it)
			}
		}
		to := a.After
		if len(page) > 0 {
			to = page[len(page)-1].Seq
		}
		return json.Marshal(map[string]any{"items": page, "more_after": to < h.items[len(h.items)-1].Seq, "to_seq": to})
	case p.Method == "session.item" && a.SessionID == "s1":
		return json.Marshal(proto.Item{ID: a.ItemID, Role: "assistant", Kind: proto.KindText, Text: h.full[a.ItemID]})
	}
	return h.Hub.DeviceCall(ctx, p)
}

// sentOnce are the client_msg_ids of the messages that went into a conversation, in order.
func sentOnce(f *fakeHub) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ids []string
	for _, c := range f.calls {
		if c.Method == DeviceSessionSendOnce {
			var p map[string]any
			_ = json.Unmarshal(c.Params, &p)
			ids = append(ids, fmt.Sprint(p["client_msg_id"]))
		}
	}
	return ids
}

// Hold the first start outside the fake's lock, as a slow node would.
type threadAdmissionHub struct {
	Hub       Hub
	starts    atomic.Int32
	entered   chan struct{}
	release   chan struct{}
	second    chan struct{}
	once      sync.Once
	failFirst bool
}

func (h *threadAdmissionHub) deviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	isStart := p.Method == DeviceAssistantSend
	if p.Method == assistantwire.DeviceChannelStart {
		var request assistantwire.ChannelStartRequest
		_ = json.Unmarshal(p.Params, &request)
		isStart = request.ID != ""
	}
	if isStart {
		switch h.starts.Add(1) {
		case 1:
			close(h.entered)
			select {
			case <-h.release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if h.failFirst {
				return nil, errors.New("synthetic start failure")
			}
		case 2:
			h.once.Do(func() { close(h.second) })
		}
	}
	raw, err := h.Hub.DeviceCall(ctx, p)
	if isStart && err == nil {
		var r struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &r)
		h.Hub.(*fakeHub).mu.Lock()
		h.Hub.(*fakeHub).sessions[p.Device] = append(h.Hub.(*fakeHub).sessions[p.Device], proto.Session{SessionID: r.SessionID, MachineID: p.Device, Assistant: true})
		h.Hub.(*fakeHub).mu.Unlock()
	}
	return raw, err
}

func admissionChannelService(t *testing.T, threads bool, store Store) (*Service, *fakeHub, *threadAdmissionHub) {
	t.Helper()
	f, h := newThreadAdmissionHub(threads)
	if store == nil {
		store = &memStore{}
	}
	s := withSettings(t, f, New(Options{Hub: &hubOver{Hub: f, deviceCall: h.deviceCall}, Store: func() Store { return store }, Logf: testLogf(t)}))
	return s, f, h
}

func newThreadAdmissionHub(threads bool) (*fakeHub, *threadAdmissionHub) {
	f := newFakeHub().withMachine()
	f.settings = &Settings{MachineID: "server", Main: "m1"}
	f.setSessions("server", proto.Session{SessionID: "m1", MachineID: "server", Assistant: true})
	f.answerApp(AppChannels, ChannelsList, func(json.RawMessage) (any, error) {
		return map[string]any{"channels": []channel.View{{ID: "examplechat", Name: "Example Chat", Kind: channel.KindIM, Source: channel.SourcePlugin, Installed: true, State: channel.StateConnected, Capabilities: channel.Capabilities{MaxText: 4000, Threads: threads, Asks: channel.AsksNone}}}}, nil
	})
	f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	h := &threadAdmissionHub{Hub: f, entered: make(chan struct{}), release: make(chan struct{}), second: make(chan struct{})}
	return f, h
}

func waitAdmissionDrained(t *testing.T, s *Service) {
	t.Helper()
	waitUntil(t, func() bool {
		st := s.store().(channelbook.AdmissionStore)
		rows, err := st.PendingChannelAdmissions(t.Context())
		notices, noticeErr := st.ChannelAdmissionNotices(t.Context())
		return err == nil && noticeErr == nil && len(rows)+len(notices) == 0
	})
}

const (
	testLegacyThreadKey = "chat_example:topic_example"
	testTopicThreadKey  = "v2:topic:12:chat_example:topic_example"
)

func testDualThreadMessage() channel.Message {
	return channel.Message{Thread: testLegacyThreadKey, ChatID: "chat_example", ChatKind: channel.ChatKindTopic, TopicID: "topic_example"}
}

// threadsChannelService: an IM plugin channel (a conversation per thread when threads) and a main conversation; sent records replies and notes.
func threadsChannelService(t *testing.T, threads bool) (*Service, *fakeHub, *[]map[string]any) {
	t.Helper()
	return pluginChannelService(t, channel.KindIM, threads)
}

// lastSendOnceSession is the conversation the latest session.send_once went to ("" when there was none).
func lastSendOnceSession(f *fakeHub) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sentOnce) == 0 {
		return ""
	}
	id, _ := f.sentOnce[len(f.sentOnce)-1]["session_id"].(string)
	return id
}

// boundThread is the conversation thread is bound to now ("" when none).
func boundThread(s *Service, thread string) string {
	return boundThreadFor(s, "examplechat", thread)
}

// threadBindingForTest is the place of a message that comes in now: it is taken, and called off before it is delivered.
func (s *Service) threadBindingForTest(ctx context.Context, id string, m channel.Message) (channelpace.Binding, error) {
	m.ID = cmp.Or(m.ID, fmt.Sprint("probe-", time.Now().UnixNano()))
	a, err := s.channels().Admit(ctx, id, m, "", 0)
	if err != nil {
		return channelpace.Binding{}, err
	}
	st := s.store().(channelbook.AdmissionStore)
	row, err := st.ChannelAdmission(ctx, lastAdmission(ctx, st))
	if err == nil {
		err = st.CancelChannelAdmissions(ctx, id, nil)
	}
	a.Deliver() // it finds the message called off, and lets the next one in its thread go
	return channelpace.NewBinding(id, row.Topic, s.channelGeneration(id), row.Generation, row.IdleTTL), err
}

// lastAdmission is the receipt of the message taken last that waits for its delivery.
func lastAdmission(ctx context.Context, st channelbook.AdmissionStore) int64 {
	rows, err := st.PendingChannelAdmissions(ctx)
	if err != nil || len(rows) == 0 {
		panic(fmt.Sprintf("no message waits for its delivery: %v", err))
	}
	return rows[len(rows)-1].Seq
}

func (s *Service) channelGeneration(id string) uint64 {
	return s.channels().GuestThread(id, channel.View{ID: id}, channel.Message{}).Generation()
}

// storedThreadBindingForTest is the thread key of channel id names now.
func (s *Service) storedThreadBindingForTest(id, key string) channelpace.Binding {
	var all map[string]storedChannelPrefs
	_, _ = s.store().Setting(context.Background(), channelbook.Key, &all)
	var topic assistantwire.ChannelTopicID
	var generation uint64
	if topics := all[id].ThreadTopics; topics != nil {
		topic = topics.Aliases[key]
		generation = topics.Entities[topic].Generation
	}
	settings, _ := s.channels().Settings(context.Background(), id)
	idle := settings.Threads(channel.View{}).ThreadIdleHours
	return channelpace.NewBinding(id, string(topic), s.channelGeneration(id), generation, channelroute.ThreadIdleTTL(idle))
}

// seedThreadBinding binds the thread key of channel id to a conversation.
func (s *Service) seedThreadBinding(id, key, machine, session string) bool {
	ref, err := s.threadBindingForTest(context.Background(), id, channel.Message{Thread: key})
	if err != nil {
		return false
	}
	_, err = s.channels().Route(context.Background(), ref, nil, channel.Target{Kind: channel.TargetConversation, MachineID: machine, SessionID: session})
	return err == nil
}

func (s *Service) channelReceive(id string, m channel.Message, action string) {
	m.Owner = new(true) // Simulate the paired owner for command and card reply fixtures.
	if err := s.channelDeliver(context.Background(), id, m, action); err != nil {
		panic(err)
	}
}

func (s *Service) channelForward(ctx context.Context, id string, m channel.Message) error {
	return s.channelDeliver(ctx, id, m, "")
}

// channelDeliver takes m and delivers it as ChannelReceive does, but waits until it is.
func (s *Service) channelDeliver(ctx context.Context, id string, m channel.Message, action string) error {
	a, err := s.channels().Admit(ctx, id, m, action, 0)
	if a != nil {
		a.Deliver()
	}
	return err
}

// event asks the assistant for extension id's event the way the manager does, params being the extension's own.
func event(s *Service, id, params string) (assistantwire.AssistantEventResult, error) {
	req, _ := json.Marshal(assistantwire.ExtensionEvent{Extension: id, Name: "Example Monitor", Params: assistantwire.UncheckedEventParams(params)})
	out, ok, err := s.extensionEventRequest(context.Background(), assistantwire.MethodExtensionEvent, req)
	if !ok {
		panic("assistant.extension_event not answered")
	}
	if err != nil {
		return assistantwire.AssistantEventResult{}, err
	}
	return out.(assistantwire.AssistantEventResult), nil
}

// trustMemStore keeps extension trusts and grants, information categories and the track registry in memory.
type trustMemStore struct {
	*infoCategoryMemStore
	tmu     sync.Mutex
	trusts  map[string]db.ExtensionTrust
	readErr error
	next    int
}

func (st *trustMemStore) ExtensionTrustOf(_ context.Context, extension string) (string, error) {
	st.tmu.Lock()
	defer st.tmu.Unlock()
	return st.trusts[extension].Trust, nil
}

func (st *trustMemStore) ExtensionTrusts(context.Context) (map[string]db.ExtensionTrust, error) {
	st.tmu.Lock()
	defer st.tmu.Unlock()
	out := map[string]db.ExtensionTrust{}
	for k, v := range st.trusts {
		v.Categories = slices.Clone(v.Categories)
		out[k] = v
	}
	return out, st.readErr
}

func setTestExtensionTrust(t *testing.T, ctx context.Context, st infoaccess.Store, ext, trust string, cats []string) {
	t.Helper()
	all, err := st.ExtensionTrusts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	revision := cmp.Or(all[ext].Revision, db.DefaultExtensionTrustRevision)
	if _, err := st.ReplaceExtensionTrust(ctx, ext, trust, cats, "user", &revision); err != nil {
		t.Fatal(err)
	}
}

func (st *trustMemStore) ReplaceExtensionTrust(_ context.Context, ext, trust string, cats []string, _ string, expected *string) (db.ExtensionTrust, error) {
	st.tmu.Lock()
	defer st.tmu.Unlock()
	current, found := st.trusts[ext]
	if !found {
		current = db.ExtensionTrust{Extension: ext, Revision: db.DefaultExtensionTrustRevision}
	}
	if expected == nil || *expected != current.Revision {
		return current, db.ErrExtensionTrustMoved
	}
	return st.keepExtensionTrust(ext, trust, cats), nil
}

func (st *trustMemStore) SetExtensionGrant(_ context.Context, ext, category string, granted bool, _ string) (db.ExtensionTrust, error) {
	st.tmu.Lock()
	defer st.tmu.Unlock()
	current := st.trusts[ext]
	cats := slices.DeleteFunc(slices.Clone(current.Categories), func(cat string) bool { return cat == category })
	if granted {
		cats = append(cats, category)
	}
	return st.keepExtensionTrust(ext, cmp.Or(current.Trust, assistantwire.ExtensionTrustThirdParty), cats), nil
}

func (st *trustMemStore) keepExtensionTrust(ext, trust string, cats []string) db.ExtensionTrust {
	if st.trusts == nil {
		st.trusts = map[string]db.ExtensionTrust{}
	}
	st.next++
	current := db.ExtensionTrust{Extension: ext, Trust: trust, Categories: slices.Clone(cats), Revision: fmt.Sprint(st.next)}
	st.trusts[ext] = current
	return current
}

func (st *trustMemStore) ForgetExtensionTrust(_ context.Context, ext string) error {
	st.tmu.Lock()
	defer st.tmu.Unlock()
	delete(st.trusts, ext)
	return nil
}

func externalSourceHTTPFixture(t *testing.T) (*Service, *repositorystore.Store) {
	t.Helper()
	database := managerDB(t)
	store := repositorystore.New(database)
	now := time.Now()
	if err := store.CreateTodo(t.Context(), db.TodoRow{ID: "todo_source", Title: "Work", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(t.Context(), settings.DirectionsKey, map[string]*directionowner.Direction{"dir_source": {At: now, By: directionowner.ByUser}}); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Hub: newFakeHub().withMachine(), Store: func() Store { return store }, Logf: testLogf(t)})
	return s, store
}

// answerAgentDoneBot pairs the bot (pushes and routine agent_done on or off) with a web address for the open button, and records posts.
func answerAgentDoneBot(ft *fleetTest, pushes bool) {
	answerAgentDoneBotFeatures(ft, FeishuFeatures{Main: true, Cards: true, Sync: true, Pushes: pushes, AgentDone: pushes})
}

func answerAgentDoneBotFeatures(ft *fleetTest, features FeishuFeatures) {
	ft.f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0), PublicURL: "https://hub.example",
			Features: features}, nil
	})
	ft.f.answerApp(AppFeishu, FeishuPost, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		return map[string]any{"message_id": "om_done"}, nil
	})
}

// runAgentDoneBubble runs fn as t's subtest name on a newFleetTest with fastDone in a synctest bubble: the finished
// push's delay and the windows that are to see no card pass on its clock, so a card posted late still lands in them.
func runAgentDoneBubble(t *testing.T, name string, fn func(t *testing.T, ft *fleetTest)) {
	t.Run(name, func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ft := newFleetTest(t)
			endFleetQueue(t, ft.s)
			fastDone(ft)
			fn(t, ft)
		})
	})
}

// driveAgentDone lists sess working and then done: the working → done transition that ends a turn.
func driveAgentDone(ft *fleetTest, sess proto.Session) {
	work := sess
	work.Status = proto.StatusWorking
	done := sess
	done.Status = proto.StatusDone
	ft.sessions("mac", work)
	ft.sessions("mac", done)
}

func agentSession() proto.Session {
	return proto.Session{SessionID: "s1", Title: "修登录", Cwd: "/code/app", Agent: "claude", PaneID: "p1",
		LastText: "改好了", UpdatedAt: time.Now()}
}

type boardEnv struct {
	t       *testing.T
	s       *Service
	f       *fakeHub
	st      *memStore
	clk     *fakeClock
	d       *fleetDevs
	lastCmd string // the message id of the owner's last /tasks

	mu        sync.Mutex
	pairedAt  time.Time
	postErr   error         // what the next sends fail with
	postDelay time.Duration // how long a send takes
	onPost    func()        // called while a send is under way
	features  FeishuFeatures
	posts     []map[string]any // feishu.post
	updates   []map[string]any // feishu.update_card
	texts     []map[string]any // feishu.text
	updateErr error            // what the next updates fail with
}

func newBoardEnv(t *testing.T) *boardEnv { return newBoardEnvOn(t, &memStore{}) }

// newBoardEnvOn is a bot and an assistant on the chat state st (a restart brings another one up on the same st).
func newBoardEnvOn(t *testing.T, st *memStore) *boardEnv {
	t.Helper()
	e := &boardEnv{t: t, f: newFakeHub().withMachine(), st: st, clk: newFakeClock(), pairedAt: time.Unix(100, 0),
		features: FeishuFeatures{Main: true, Board: true}}
	e.f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: e.pairedAt, PublicURL: testWeb, Features: e.features}, nil
	})
	record := func(list *[]map[string]any, p json.RawMessage) map[string]any {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		e.mu.Lock()
		*list = append(*list, m)
		e.mu.Unlock()
		return m
	}
	e.f.answerApp(AppFeishu, FeishuPost, func(p json.RawMessage) (any, error) {
		record(&e.posts, p)
		e.mu.Lock()
		delay, hook, fail := e.postDelay, e.onPost, e.postErr
		e.mu.Unlock()
		if hook != nil {
			hook()
		}
		time.Sleep(delay) // sleep-ok: the fake send takes the postDelay a test sets; moved unchanged from feishu_board_test.go (#22704)
		e.mu.Lock()
		defer e.mu.Unlock()
		if fail != nil {
			return nil, fail
		}
		return map[string]any{"message_id": fmt.Sprintf("om_board_%d", len(e.posts))}, nil
	})
	e.f.answerApp(AppFeishu, FeishuUpdateCard, func(p json.RawMessage) (any, error) {
		record(&e.updates, p)
		e.mu.Lock()
		defer e.mu.Unlock()
		return map[string]any{}, e.updateErr
	})
	e.f.answerApp(AppFeishu, FeishuText, func(p json.RawMessage) (any, error) { record(&e.texts, p); return map[string]any{}, nil })
	e.d = newFleetDevs()
	e.d.add("server", "srv")
	e.d.add("box", "box")
	e.d.setSessions("server", []proto.Session{{SessionID: "asm", Cwd: "/home/u/.persona/assistant"}})
	e.d.setSessions("box", []proto.Session{{SessionID: "ag1", Cwd: "/code", PaneID: "%1", Title: "登录修复"}, {SessionID: "ag2", Cwd: "/code2", PaneID: "%2"}})
	e.s = withSettings(t, e.f, New(Options{Hub: e.f, Store: func() Store { return e.st }, Logf: testLogf(t), Devices: e.d}))
	e.s.todos.loaded, e.s.todos.todos, e.s.todos.activeBySession = true, map[string]*Todo{}, map[[2]string]string{}
	e.s.setBoardTimer(t, e.clk.Now, e.clk.After)
	e.s.fleetUp.Store(true) // the fleet is up; the tests of a start before it say otherwise
	return e
}

func (e *boardEnv) setFeatures(f FeishuFeatures) {
	e.mu.Lock()
	e.features = f
	e.mu.Unlock()
	e.s.larkModule().ForgetStatus()
}

func (e *boardEnv) failUpdates(err error) {
	e.mu.Lock()
	e.updateErr = err
	e.mu.Unlock()
}

// tasks is the owner sending /tasks (or an alias) to the bot.
func (e *boardEnv) tasks(cmd string) {
	e.t.Helper()
	e.s.larkModule().ForgetStatus()
	before := len(sendOnces(e.f))
	cmdID := nextMessageID("om_cmd")
	e.mu.Lock()
	e.lastCmd = cmdID
	e.mu.Unlock()
	// With the bot's status as the env answers it (e.features): read first, as for any message, so the pairing is kept.
	feishuSay(e.t, e.s, e.f, nil, p2pText(cmdID, cmd, "", ""), "")
	if sent := len(sendOnces(e.f)) - before; sent != 0 { // handled: nothing sent on into a conversation
		e.t.Fatalf("%q went on into a conversation", cmd)
	}
}

// card is something waiting: a question card of an Agent's, asked age ago.
func (e *boardEnv) card(id, machine, session, question string, age time.Duration) proto.Interaction {
	ix := proto.Interaction{ID: id, MachineID: machine, SessionID: session, Kind: proto.IxQuestion,
		Questions: []proto.Question{{Question: question}}, CreatedAt: e.clk.Now().Add(-age)}
	e.add(ix)
	return ix
}

func (e *boardEnv) add(ix proto.Interaction) {
	pendCard(e.s, cardbooktest.Card{Ix: ix})
}

func (e *boardEnv) answer(ix proto.Interaction) {
	e.s.fleet.cards.TakeID(ix.ID)
}

func (e *boardEnv) announce(ix proto.Interaction) {
	e.s.InteractionAnnounced(context.Background(), InteractionAnnounced{Interaction: ix})
}

func (e *boardEnv) end(ix proto.Interaction) {
	e.answer(ix)
	e.s.InteractionEnded(context.Background(), InteractionEnded{Interaction: ix})
}

func (e *boardEnv) counts() (posts, updates int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.posts), len(e.updates)
}

func (e *boardEnv) lastUpdate() map[string]any {
	e.t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.updates) == 0 {
		e.t.Fatal("the board was not edited")
	}
	return e.updates[len(e.updates)-1]
}

func (e *boardEnv) boardID() string {
	var saved botState
	if _, err := e.st.Setting(context.Background(), botStateKey, &saved); err != nil || saved.Board == nil {
		return ""
	}
	return saved.Board.MessageID
}

func cardOf(m map[string]any) string { c, _ := m["card"].(string); return c }

func (f *fakeHub) startCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.starts)
}

func (f *fakeHub) agentCount() int { // successful session.start calls only (the fake counts failed attempts in starts)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.agents
}

// feishuAPIError is Feishu's error code as the hub puts it on the bus.
func feishuAPIError(code int) error {
	data, _ := json.Marshal(map[string]int{"code": code})
	return &rpc.Error{Code: CodeFeishuAPI, Message: fmt.Sprintf("feishu: code %d", code), Data: data}
}

// cotHub is the Feishu fake with agent messages: refused when refuse is set.
func cotHub(t *testing.T, refuse bool) (*Service, *[]map[string]any, *[]string) {
	f, posts := feishuHub("ou_a", time.Unix(100, 0))
	var calls []string
	f.answerApp(AppFeishu, FeishuCotCreate, func(json.RawMessage) (any, error) {
		calls = append(calls, "create")
		if refuse {
			return nil, feishuAPIError(99991672)
		}
		return map[string]any{"cot_id": "cot1", "message_id": "om_cot"}, nil
	})
	f.answerApp(AppFeishu, FeishuCotAppend, func(p json.RawMessage) (any, error) {
		var m struct {
			Events []botcard.CotEvent `json:"events"`
		}
		_ = json.Unmarshal(p, &m)
		for _, e := range m.Events {
			calls = append(calls, e.Type)
		}
		return map[string]any{}, nil
	})
	f.answerApp(AppFeishu, FeishuCotComplete, func(json.RawMessage) (any, error) {
		calls = append(calls, "complete")
		return map[string]any{}, nil
	})
	f.answerApp(AppFeishu, FeishuReact, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	f.answerApp(AppFeishu, FeishuUnreact, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	s := newTestService(t, f)
	driveChannels(s, time.Now)
	t.Cleanup(func() {
		for _, r := range s.channels().Runs("") {
			st, _, _ := s.channels().SinkState(r.ID, false, func() any { return nil })
			if a, ok := st.(interface{ Abort() }); ok {
				a.Abort()
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := s.larkModule().Wait(ctx); err != nil {
			t.Error("native worker did not stop during cleanup")
		}
	})
	return s, posts, &calls
}

// cotRun has the channels wait for a run whose conversation thought and called a tool for it; the run is a copy.
func cotRun(s *Service, edit ...func(*channel.Run)) *channel.Run {
	r := bareCotRun(s, edit...)
	s.channels().Arrived("", r.MachineID, r.SessionID, []proto.Item{
		{ID: "a", Seq: 1, Role: "assistant", Kind: proto.KindThinking, Text: "想一想"},
		{ID: "b", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu1", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"ls"}`)},
		{ID: "c", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu1"},
	})
	return r
}

// bareCotRun is cotRun with nothing seen of its turn; edit changes the run before it is waited for.
func bareCotRun(s *Service, edit ...func(*channel.Run)) *channel.Run {
	r := &channel.Run{ID: "fb_m1", Channel: channel.Feishu, MachineID: "server", SessionID: "c1", ReplyTo: "om_m1", Label: "Persona", Started: time.Now()}
	for _, f := range edit {
		f(r)
	}
	s.channels().Start(r, nil)
	return r
}

const (
	sourceReportDelay = 10 * time.Minute

	askSrc  = "oc_src"  // the group the request is made in (not opted in)
	askHome = "oc_home" // the home topic group
)

// askEnv is a paired bot with a home topic group; the fake hub gives the messages the bot sends there an id and a topic.
type askEnv struct {
	*threadEnv
	database    *db.DB
	home        string                    // the status's home_chat ("" for none)
	thread      string                    // the topic the home group gives a new message ("" for none)
	readable    map[string]map[string]any // messages the bot can read back, by id
	roots       int
	reportDelay *int // nil emulates a Hub from before this setting
	fullReply   bool
	dmRoots     int // new messages the bot sent into the owner's private chat
	clock       *fakeClock
}

func newAskEnv(t *testing.T, database *db.DB) *askEnv {
	t.Helper()
	// Built as newThreadEnv does, with the clock in before anything can load the todos (a restart's sweep arms a timer).
	f := newFakeHub().withMachine()
	var s *Service
	var st Store
	if database != nil {
		st = database
		s = newServiceOn(t, f, st)
	} else {
		s = newStorelessService(t, f)
	}
	clock := newFakeClock()
	clock.install(s)
	te := &threadEnv{todoEnv: &todoEnv{t: t, s: s, f: f}, features: FeishuFeatures{Main: true, Agents: true, Cards: true}}
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "mask" })
	for _, m := range []string{FeishuUnreact, FeishuUpdateCard, FeishuUserName} {
		f.answerApp(AppFeishu, m, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	}
	f.answerApp(AppFeishu, FeishuReact, func(json.RawMessage) (any, error) { return map[string]any{"reaction_id": "r1"}, nil })
	f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) { return map[string]any{"message_id": "om_post"}, nil })
	te.sessions("server", proto.Session{SessionID: "mask", Assistant: true}, proto.Session{SessionID: "c1x1x1", Assistant: true})
	te.sessions("box", proto.Session{SessionID: "agent01", Title: "修发版"})
	e := &askEnv{threadEnv: te, database: database, home: askHome, thread: "omt_home", readable: map[string]map[string]any{}, clock: clock}
	e.s.setLarkTiming("topic_lookup_wait", time.Nanosecond)
	e.f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		chats := []string{}
		if e.home != "" {
			chats = append(chats, e.home)
		}
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_owner", PairedAt: time.Unix(100, 0), Features: e.features, PublicURL: e.publicURL,
			Chats: chats, HomeChat: e.home, SourceReportDelayMinutes: e.reportDelay, SourceReportFullReply: e.fullReply}, nil
	})
	e.f.answerApp(AppFeishu, FeishuText, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		if m["chat_id"] == askHome && m["reply_to"] == nil { // a new message in the home group: it opens a topic
			e.roots++
			return map[string]any{"message_id": fmt.Sprintf("om_root%d", e.roots)}, nil
		}
		if m["chat_id"] == nil && m["reply_to"] == nil { // a new message in the owner's private chat
			e.dmRoots++
			return map[string]any{"message_id": fmt.Sprintf("om_dm%d", e.dmRoots)}, nil
		}
		return map[string]any{}, nil
	})
	e.f.answerApp(AppFeishu, FeishuMessages, func(p json.RawMessage) (any, error) {
		var m struct {
			MessageID string `json:"message_id"`
		}
		_ = json.Unmarshal(p, &m)
		if n, ok := strings.CutPrefix(m.MessageID, "om_root"); ok && e.thread != "" {
			thread := e.thread // the first topic is e.thread, the next ones have ids of their own
			if n != "1" {
				thread += "_" + n
			}
			return map[string]any{"items": []map[string]any{{"message_id": m.MessageID, "chat_id": askHome, "thread_id": thread, "msg_type": "text"}}}, nil
		}
		if it, ok := e.readable[m.MessageID]; ok {
			return map[string]any{"items": []map[string]any{it}}, nil
		}
		return map[string]any{"items": []any{}}, nil
	})
	return e
}

// readableText makes message id one the bot reads back as a text message.
func (e *askEnv) readableText(id, text string) {
	c, _ := json.Marshal(map[string]string{"text": text})
	e.readable[id] = map[string]any{"message_id": id, "chat_id": askSrc, "msg_type": "text", "body": map[string]any{"content": string(c)}}
}

// ownerAsk is the owner's message in the group that is not opted in: "@bot <text>".
func ownerAsk(id, text string) botcard.MessageEvent {
	var ev botcard.MessageEvent
	ev.Message.MessageID, ev.Message.ChatID, ev.Message.ChatType, ev.Message.MessageType = id, askSrc, "group", "text"
	c, _ := json.Marshal(map[string]string{"text": "@_user_1 " + text})
	ev.Message.Content = string(c)
	ev.Message.Mentions = []botcard.Mention{{Key: "@_user_1", Name: "Persona", ID: botcard.UserID{OpenID: "ou_bot"}}}
	ev.Sender.SenderType, ev.Sender.SenderID.OpenID = "user", "ou_owner"
	return ev
}

// ask hands ev to the assistant the way the hub does for such a message (FeishuFromElsewhere).
func (e *askEnv) ask(ev botcard.MessageEvent) {
	e.t.Helper()
	feishuHand(e.t, e.s, e.f, ev, assistantwire.FeishuFromElsewhere)
	e.s.todos.titling.Wait()
}

// textsTo are the texts the bot wrote into chat (feishu.text with that chat_id).
func textsTo(f *fakeHub, chat string) []map[string]any {
	var out []map[string]any
	for _, p := range f.appParams(AppFeishu, FeishuText) {
		if p["chat_id"] == chat {
			out = append(out, p)
		}
	}
	return out
}

// textsToDM are the texts the bot wrote into the owner's private chat (feishu.text with no chat_id).
func textsToDM(f *fakeHub) []map[string]any {
	var out []map[string]any
	for _, p := range f.appParams(AppFeishu, FeishuText) {
		if p["chat_id"] == nil {
			out = append(out, p)
		}
	}
	return out
}

// forStores runs body in memory and, when there is a test database, on it.
func forStores(t *testing.T, body func(t *testing.T, e *askEnv, database *db.DB)) {
	t.Run("memory", func(t *testing.T) { body(t, newAskEnv(t, nil), nil) })
	t.Run("store", func(t *testing.T) {
		database := todoTestDB(t)
		body(t, newAskEnv(t, database), database)
	})
}

// outcome writes the outcome note the way a finished task's is written (todo_outcome.go).
func (e *askEnv) outcome(todoID, text string) {
	e.t.Helper()
	if e.database == nil {
		return
	}
	row := db.TodoDecisionRow{ID: "dec_o_" + todoID, TodoID: todoID, Question: "结果", Choice: text, Source: db.DecisionOutcome,
		SourceMessage: "outcome:" + todoID + ":x#o", CreatedAt: decisionNow()}
	if _, err := e.s.insertDecision(context.Background(), e.database, row); err != nil {
		e.t.Fatal(err)
	}
}

// reportsTo are the texts the bot wrote under message in chat (the reports back).
func reportsTo(f *fakeHub, chat, message string) []map[string]any {
	var out []map[string]any
	for _, p := range textsTo(f, chat) {
		if p["reply_to"] == message {
			out = append(out, p)
		}
	}
	return out
}

// notice is the line the topic is shown before a report goes out (source_report_notice): the text and the minutes.
func (e *askEnv) notice(text string) string {
	return e.said("source_report_notice", i18n.Args{"minutes": int(sourceReportDelay / time.Minute), "text": text})
}

// notices are the notice lines written into the home group's topic.
func (e *askEnv) notices() []string {
	var out []string
	for _, p := range textsTo(e.f, askHome) {
		if txt, _ := p["text"].(string); p["in_thread"] == true && strings.HasPrefix(txt, e.notice("")[:len(e.notice(""))-len("（发 /noreply 取消）")-1]) {
			out = append(out, txt)
		}
	}
	return out
}

// closeDone marks the todo done as the user does and waits for its outcome recording; nothing else finishes a task meanwhile.
func (e *askEnv) closeDone(id string) {
	e.t.Helper()
	e.must("PATCH", "/api/v1/todos/"+id, `{"done":true}`)
	e.s.tasks.outcomeRuns.Wait()
}

// topicEventIn is a reply in the topic of chat.
func topicEventIn(id, chat, thread, text string) botcard.MessageEvent {
	ev := topicEvent(id, text)
	ev.Message.ChatID, ev.Message.ThreadID = chat, thread
	return ev
}

// dmNotices are the notice lines written into the private chat as plain replies under message (the only line the bot writes
// there that tells how to stop a report is the notice).
func (e *askEnv) dmNotices(under string) []string {
	var out []string
	for _, p := range textsToDM(e.f) {
		if txt, _ := p["text"].(string); p["reply_to"] == under && p["in_thread"] == nil && strings.Contains(txt, "/noreply") {
			out = append(out, txt)
		}
	}
	return out
}

// dmReply is the owner's reply in the private chat: root started the chain, parent is the message it answers.
func dmReply(id, text, root, parent string) botcard.MessageEvent {
	var ev botcard.MessageEvent
	ev.Message.MessageID, ev.Message.ChatType, ev.Message.MessageType = id, "p2p", "text"
	ev.Message.RootID, ev.Message.ParentID = root, parent
	c, _ := json.Marshal(map[string]string{"text": text})
	ev.Message.Content = string(c)
	ev.Sender.SenderType, ev.Sender.SenderID.OpenID = "user", "ou_owner"
	return ev
}

const (
	feishuMirrorRetry   = 30 * time.Second // expected production bounds
	feishuMirrorRetries = 3
	quickMirrorRetry    = 10 * time.Millisecond
)

type mirrorWorld struct {
	f        *fakeHub
	s        *Service
	mu       sync.Mutex
	keys     []string // the uuid of each post tried
	features FeishuFeatures
}

func (w *mirrorWorld) tried() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string{}, w.keys...)
}

func (w *mirrorWorld) setFeatures(f FeishuFeatures) { w.mu.Lock(); w.features = f; w.mu.Unlock() }

// mirrorRetryHub: the main conversation's turn is synced to Feishu; fail decides each post (n from 1).
func mirrorRetryHub(t *testing.T, fail func(n int) error) *mirrorWorld {
	t.Helper()
	w := &mirrorWorld{features: FeishuFeatures{Main: true, Sync: true}}
	f, _ := feishuHub("ou_a", time.Unix(100, 0))
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0), Features: w.features}, nil
	})
	f.settings = &Settings{MachineID: "server", Main: "m1"}
	f.setSessions("server", proto.Session{SessionID: "m1", Assistant: true})
	f.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: "早报"}, proto.Item{Role: "assistant", Kind: proto.KindText, Text: "今天三件事"})
	f.answerApp(AppFeishu, FeishuPost, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		w.mu.Lock()
		k, _ := m["uuid"].(string)
		w.keys = append(w.keys, k)
		n := len(w.keys)
		w.mu.Unlock()
		if err := fail(n); err != nil {
			return nil, err
		}
		return map[string]any{"message_id": "om_card"}, nil
	})
	w.f, w.s = f, newTestService(t, f)
	w.s.setLarkTiming("mirror_retry", quickMirrorRetry)
	return w
}

var errLost = errors.New("context deadline exceeded") // sent, the reply lost on the way back

// nudgeRig is a manager with the Lark bot paired, one computer "mac" with agent "s1" and a test clock; service() restarts it on the same hub.
type nudgeRig struct {
	t   *testing.T
	f   *fakeHub
	d   *fleetDevs
	st  *memStore
	s   *Service
	now atomic.Pointer[time.Time] // the bot's clock, which goroutines of the manager read too

	mu         sync.Mutex
	after      *int // nudge_after as the hub's status says (nil: it says none)
	quiet      bool
	sendErr    error // what feishu.text fails with
	failures   int   // how many sends fail with sendErr before they go through (0: every one, while sendErr is set)
	texts      []map[string]any
	onSessions atomic.Pointer[func()] // see hookDevs
	keys       []any                  // the uuid of every send tried, failed or not
}

func newNudgeRig(t *testing.T) *nudgeRig {
	t.Helper()
	r := &nudgeRig{t: t, f: newFakeHub(), d: newFleetDevs(), st: &memStore{}}
	r.now.Store(new(time.Unix(1_800_000_000, 0).UTC()))
	r.d.add("mac", "Mac")
	r.d.setSessions("mac", []proto.Session{{SessionID: "s1", Title: "release"}})
	r.f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_owner", PairedAt: time.Unix(100, 0),
			Features: FeishuFeatures{Main: true, Cards: true}, NudgeAfter: r.after}, nil
	})
	r.f.answerApp(AppFeishu, FeishuText, func(p json.RawMessage) (any, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		var tried map[string]any
		_ = json.Unmarshal(p, &tried)
		r.keys = append(r.keys, tried["uuid"])
		if err := r.sendErr; err != nil {
			if r.failures > 0 {
				if r.failures--; r.failures == 0 {
					r.sendErr = nil // the last failure
				}
			}
			return nil, err
		}
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		r.texts = append(r.texts, m)
		return map[string]any{"message_id": "om_nudge"}, nil
	})
	r.f.answerApp(AppFeishu, FeishuUpdateCard, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	r.f.answerApp(AppNotify, NotifyQuietGet, func(json.RawMessage) (any, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return map[string]bool{"quiet": r.quiet}, nil
	})
	r.s = r.service()
	return r
}

// hookDevs is the computers d, running r.onSessions once when a session list is read: a moment in a sweep the test can answer in.
func hookDevs(d *fleetDevs, r *nudgeRig) *devsOver {
	o := overDevs(d)
	o.sessions = func(id string) ([]proto.Session, bool) {
		if f := r.onSessions.Swap(nil); f != nil {
			(*f)()
		}
		return d.Sessions(id)
	}
	o.sessionsWhere = func(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
		list, ok := o.sessions(id)
		return keptWhere(list, keep), ok
	}
	return o
}

// service is a manager on r's hub, database and computer.
func (r *nudgeRig) service() *Service {
	s := withSettings(r.t, r.f, New(Options{Hub: r.f, Store: func() Store { return r.st }, Logf: testLogf(r.t), Devices: hookDevs(r.d, r)}))
	s.setLarkNow(func() time.Time { return *r.now.Load() })
	return s
}

func (r *nudgeRig) setAfter(minutes int) {
	r.mu.Lock()
	r.after = &minutes
	r.mu.Unlock()
}

func (r *nudgeRig) setQuiet(on bool) {
	r.mu.Lock()
	r.quiet = on
	r.mu.Unlock()
}

// sent are the nudges that went out.
func (r *nudgeRig) sent() []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]map[string]any(nil), r.texts...)
}

// ask has s wait on a question and its Lark card: in the owner's DM, or in the topic of group chat (chat != "").
func (r *nudgeRig) ask(s *Service, id, chat string) proto.Interaction {
	r.t.Helper()
	ix := proto.Interaction{ID: id, MachineID: "mac", SessionID: "s1", Kind: proto.IxQuestion,
		Questions: []proto.Question{{Question: "Push it to beta?"}}}
	return r.askWith(s, ix, chat)
}

func (r *nudgeRig) askWith(s *Service, ix proto.Interaction, chat string) proto.Interaction {
	r.t.Helper()
	pendCard(s, cardbooktest.Card{Ix: ix})
	thread := "om_run"
	keepChatCard(s, ix.ID, &botCard{MessageID: "om_" + ix.ID, Thread: thread, ChatID: chat, Ix: ix, At: *r.now.Load()})
	return ix
}

func (r *nudgeRig) askExpiring(s *Service, id string, lifetime time.Duration) proto.Interaction {
	r.t.Helper()
	return r.askWith(s, proto.Interaction{ID: id, MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission,
		ToolName: "persona_settings", Summary: "Change the example setting", ExpiresAt: r.now.Load().Add(lifetime)}, "")
}

// tick moves the clock on by d and runs the sweep of s.
func (r *nudgeRig) tick(s *Service, d time.Duration) {
	r.t.Helper()
	r.now.Store(new(r.now.Load().Add(d)))
	s.larkModule().ForgetStatus() // the status is kept a few seconds of real time
	s.larkModule().NudgeTick(context.Background())
}

func (r *nudgeRig) cardOf(s *Service, id string) (botCard, bool) { return chatCard(s, id) }

func wantNudges(t *testing.T, r *nudgeRig, want int, when string) []map[string]any {
	t.Helper()
	got := r.sent()
	if len(got) != want {
		t.Fatalf("%s: %d nudges went out, want %d: %v", when, len(got), want, got)
	}
	return got
}

// askWithoutCard puts ix back among the pending ones of s, whose card is only in the database (a restart).
func (r *nudgeRig) askWithoutCard(s *Service, ix proto.Interaction) {
	pendCard(s, cardbooktest.Card{Ix: ix})
}

// serviceWithLarkOff is a manager whose `modules` setting switched the lark module off; in a build without it (-tags
// persona_without_lark, persona_core_only) the module is absent the same way.
func serviceWithLarkOff(t *testing.T) *Service {
	t.Helper()
	f := newFakeHub()
	st := &memStore{}
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, ModulesOff: []string{"lark"},
		Logf: func(string, ...any) {}}))
	if !s.larkAbsent() {
		t.Fatal("the lark module is not absent")
	}
	return s
}

// feishuPushHub pairs the bot with pushes on; FeishuPost enters entered, blocks on release, then returns fail (nil for success).
func feishuPushHub(t *testing.T, fail error) (s *Service, entered, release chan struct{}) {
	f := newFakeHub().withMachine()
	f.ownModels = true // Push delivery needs no model or HTTP fixture.
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0),
			Features: FeishuFeatures{Main: true, Cards: true, Pushes: true}}, nil
	})
	entered = make(chan struct{}, 1)
	release = make(chan struct{})
	f.answerAppBlocking(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
		entered <- struct{}{}
		<-release
		if fail != nil {
			return nil, fail
		}
		return map[string]any{"message_id": "om_push"}, nil
	})
	return newTestService(t, f), entered, release
}

// readLive has run id, which is followed, see its own message and a tool call in the conversation.
func (e *threadEnv) readLive(id string) *channel.Run {
	e.t.Helper()
	waitFor(e.t, "run "+id+" followed", func() bool { _, ok := e.s.channels().Turn(id); return ok })
	r := liveTurn(e.s, &channel.Run{ID: id}).Run()
	e.s.channels().Arrived("", r.MachineID, r.SessionID, []proto.Item{
		{ID: "m", Seq: r.Base + 1, Role: "user", Kind: proto.KindText, ClientMsgID: r.MsgIDs[0]},
		{ID: "b", Seq: r.Base + 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu1", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"lark-cli im +chat-messages-list"}`)},
		{ID: "c", Seq: r.Base + 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu1"},
	})
	return &r
}

// read hands ev over the way FeishuMessage does for a message marked FeishuFromRead.
func (e *threadEnv) read(ev botcard.MessageEvent) {
	e.t.Helper()
	feishuHand(e.t, e.s, e.f, ev, assistantwire.FeishuFromRead)
}

// said is the bot's own text for key, in the language its notes are in.
func (e *threadEnv) said(key string, args ...i18n.Args) string {
	return i18n.T(e.s.botLang(context.Background()), "assistant-feishu."+key, args...)
}

// lastNote is the text of the last note the bot wrote in the topic.
func lastNote(t *testing.T, f *fakeHub) string {
	t.Helper()
	notes := topicNotes(f)
	if len(notes) == 0 {
		t.Fatal("the bot wrote no note")
	}
	text, _ := notes[len(notes)-1]["text"].(string)
	return text
}

// fakeClock is the poster's clock and timer: nothing fires until advance runs it, in order.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []fakeTimer
}

type fakeTimer struct {
	at time.Time
	f  func()
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Unix(1_800_000_000, 0)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration, f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.timers = append(c.timers, fakeTimer{c.now.Add(d), f})
}

// advance moves the clock by d, running the timers that fall due on the way, each with the clock at its own time.
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	target := c.now.Add(d)
	c.mu.Unlock()
	for {
		c.mu.Lock()
		i := slices.IndexFunc(c.timers, func(t fakeTimer) bool { return !t.at.After(target) })
		if i < 0 {
			c.now = target
			c.mu.Unlock()
			return
		}
		t := c.timers[i]
		c.timers = slices.Delete(c.timers, i, i+1)
		if t.at.After(c.now) {
			c.now = t.at
		}
		c.mu.Unlock()
		t.f()
	}
}

func (c *fakeClock) pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.timers)
}

// waitPending waits (real time) for n timers: for the flows that run on goroutines.
func (c *fakeClock) waitPending(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for c.pending() < n {
		if time.Now().After(deadline) {
			t.Fatalf("%d timers waiting, want %d", c.pending(), n)
		}
		time.Sleep(5 * time.Millisecond) // sleep-ok: poll interval of a deadline loop; moved unchanged from feishu_thread_posts_test.go (#22704)
	}
}

func (c *fakeClock) install(s *Service) { s.tposts.now, s.tposts.after = c.Now, c.After }

const testWeb = "https://hub.example"

// postEnv is a paired bot whose chats include testChat, on the test database, with the poster on a fake clock.
type postEnv struct {
	*threadEnv
	database *db.DB
	clk      *fakeClock
	chats    []string
}

func newPostEnv(t *testing.T) *postEnv {
	t.Helper()
	database := todoTestDB(t)
	e := &postEnv{threadEnv: newThreadEnv(t, database), database: database, clk: newFakeClock(), chats: []string{"oc_private", testChat}}
	e.f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_owner", PairedAt: time.Unix(100, 0), Features: e.features,
			PublicURL: testWeb, Chats: e.chats, TopicTodoModes: e.topicModes}, nil
	})
	e.clk.install(e.s)
	return e
}

// bound is a todo bound to its own topic in the test chat, with a message of the topic known to reply to.
func (e *postEnv) bound(title, thread string) string {
	e.t.Helper()
	id := e.create(title).ID
	seedTopicAnchor(e.t, e.s, e.f, testChat, thread, "om_"+thread)
	e.must("PUT", "/api/v1/todos/"+id+"/thread", `{"channel":"feishu","chat_id":"`+testChat+`","thread_id":"`+thread+`"}`)
	return id
}

func (e *postEnv) decide(id, choice string) {
	e.t.Helper()
	e.must("POST", "/api/v1/todos/"+id+"/decisions", fmt.Sprintf(`{"question":"发哪个平台","choice":%q}`, choice))
}

// posts are the lines the bot said (feishu.text) so far.
func (e *postEnv) posts() []map[string]any { return topicNotes(e.f) }

func (e *postEnv) onlyPost(t *testing.T) map[string]any {
	t.Helper()
	got := e.posts()
	if len(got) != 1 {
		t.Fatalf("%d lines said, want 1: %v", len(got), got)
	}
	return got[0]
}

func textOf(p map[string]any) string { s, _ := p["text"].(string); return s }

func mustContain(t *testing.T, what, got string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Fatalf("%s missing %q: %q", what, w, got)
		}
	}
}

const (
	testChat   = "oc_test"
	testThread = "omt_test"
)

// threadEnv is a paired bot on a fake hub with the assistant's machine "server" (main conversation m1, another
// conversation c1x1x1) and a machine "box" with one agent (agent01).
type threadEnv struct {
	*todoEnv
	features    FeishuFeatures
	publicURL   string // the hub's web address the status carries ("" for none)
	topicModes  map[string]assistantwire.TopicTodoMode
	topicSpaces map[string]string
	chats       []string
}

func newThreadEnv(t *testing.T, st Store) *threadEnv {
	t.Helper()
	return withFeishuThread(newTodoEnv(t, st))
}

func withFeishuThread(env *todoEnv) *threadEnv {
	t := env.t
	t.Helper()
	e := &threadEnv{todoEnv: env, features: FeishuFeatures{Main: true, Agents: true, Cards: true},
		topicModes: map[string]assistantwire.TopicTodoMode{testChat: assistantwire.TopicAlwaysTodo},
		chats:      []string{"oc_private", testChat}}
	setSettings(t, e.s, func(v *Settings) { v.MachineID, v.Main = "server", "m1" })
	empty := func(json.RawMessage) (any, error) { return map[string]any{}, nil }
	e.f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_owner", PairedAt: time.Unix(100, 0), Features: e.features,
			PublicURL: e.publicURL, Chats: e.chats, TopicTodoModes: e.topicModes, TopicSpaces: e.topicSpaces}, nil
	})
	e.f.answerApp(AppFeishu, FeishuReact, func(json.RawMessage) (any, error) { return map[string]any{"reaction_id": "r1"}, nil })
	e.f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) { return map[string]any{"message_id": "om_post"}, nil })
	for _, m := range []string{FeishuUnreact, FeishuText, FeishuUpdateCard, FeishuMessages, FeishuUserName} {
		e.f.answerApp(AppFeishu, m, empty)
	}
	e.sessions("server", proto.Session{SessionID: "m1", Assistant: true}, proto.Session{SessionID: "c1x1x1", Assistant: true})
	e.sessions("box", proto.Session{SessionID: "agent01", Title: "修发版"})
	return e
}

// topicTodo makes a todo and binds it to the topic.
func (e *threadEnv) topicTodo(title string) string {
	e.t.Helper()
	id := e.create(title).ID
	e.must("PUT", "/api/v1/todos/"+id+"/thread", `{"channel":"feishu","chat_id":"`+testChat+`","thread_id":"`+testThread+`","title":"t"}`)
	return id
}

// topicEvent is a reply in the topic (from the owner: the hub checks who); rootEvent is the message that starts it.
func topicEvent(id, text string) botcard.MessageEvent {
	var ev botcard.MessageEvent
	ev.Message.MessageID, ev.Message.ChatID, ev.Message.ChatType, ev.Message.ThreadID = id, testChat, "group", testThread
	ev.Message.RootID, ev.Message.ParentID = "om_root", "om_root"
	ev.Message.MessageType = "text"
	c, _ := json.Marshal(map[string]string{"text": text})
	ev.Message.Content = string(c)
	ev.Sender.SenderType, ev.Sender.SenderID.OpenID = "user", "ou_owner"
	return ev
}

func rootEvent(id, text string) botcard.MessageEvent {
	ev := topicEvent(id, text)
	ev.Message.RootID, ev.Message.ParentID = "", ""
	return ev
}

// deliver hands ev to the handler the way FeishuMessage does once it has taken it.
func (e *threadEnv) deliver(ev botcard.MessageEvent) {
	e.t.Helper()
	feishuSay(e.t, e.s, e.f, nil, ev, "")
	e.s.todos.titling.Wait() // the model naming a to-do a topic opened (the fake has none to ask: the title stays)
}

// handoff is a message sent on to a conversation.
type handoff struct{ machine, session, text string }

func handoffs(f *fakeHub) []handoff {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []handoff
	for _, c := range f.calls {
		if c.Method != DeviceSessionSendOnce {
			continue
		}
		var p map[string]any
		_ = json.Unmarshal(c.Params, &p)
		sid, _ := p["session_id"].(string)
		text, _ := p["text"].(string)
		out = append(out, handoff{c.Device, sid, text})
	}
	return out
}

// onlyHandoff is the one message sent on.
func onlyHandoff(t *testing.T, f *fakeHub) handoff {
	t.Helper()
	got := handoffs(f)
	if len(got) != 1 {
		t.Fatalf("%d messages sent on, want 1: %+v", len(got), got)
	}
	return got[0]
}

// topicNotes are the notes the bot wrote, by their params.
func topicNotes(f *fakeHub) []map[string]any { return f.appParams(AppFeishu, FeishuText) }

func decisionsOf(t *testing.T, database *db.DB, todo string) []db.TodoDecisionRow {
	t.Helper()
	list, err := database.ListTodoDecisions(context.Background(), todo, true)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// todoReminderHub is a paired fake Feishu transport with pushes on and a public web address. Every posted card gets a
// distinct message id, so the reply route of one card can be exercised without a real Feishu request.
func todoReminderHub(t *testing.T) (*fakeHub, *Service, *[]map[string]any) {
	t.Helper()
	f, posts := feishuHub("ou_a", time.Unix(100, 0))
	f.ownModels = true // Reminder delivery does not need a model HTTP fixture.
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0), PublicURL: "https://hub.example.com",
			Features: FeishuFeatures{Main: true, Cards: true, Pushes: true}}, nil
	})
	f.settings = &Settings{MachineID: "server", Main: "m1"}
	f.setSessions("server", proto.Session{SessionID: "m1", MachineID: "server", Assistant: true},
		proto.Session{SessionID: "health1", MachineID: "server", Assistant: true, Space: SpaceHealth})
	n := 0
	f.answerApp(AppFeishu, FeishuPost, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		*posts = append(*posts, m)
		n++
		return map[string]any{"message_id": fmt.Sprintf("om_%d", n)}, nil
	})
	f.answerApp(AppFeishu, FeishuReact, func(json.RawMessage) (any, error) { return map[string]any{"reaction_id": "r1"}, nil })
	return f, newTestService(t, f), posts
}

// withWebBot answers the feishu status with publicURL as the hub's web address (feishuHub leaves it empty).
func withWebBot(f *fakeHub, publicURL string) {
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0), PublicURL: publicURL,
			Features: FeishuFeatures{Main: true, Cards: true}}, nil
	})
}

var workbenchOnFeatures = FeishuFeatures{Main: true, Agents: true, Pushes: true, Reports: true, Workbench: true}

// askCards are the cards as the module lays them out, beside the port: the layer's own methods for these tests.
type askCards interface {
	AskCard(ctx context.Context, ix proto.Interaction) *botcard.Card
	AnsweredCard(ctx context.Context, ix proto.Interaction, how string) *botcard.Card
}

// interactionCard is the card asking ix, as the chat would post it.
func (s *Service) interactionCard(ctx context.Context, ix proto.Interaction) *botcard.Card {
	return s.larkModule().(askCards).AskCard(ctx, ix)
}

// feishuInteraction: a new card (interaction.announced), posted before it returns.
func (s *Service) feishuInteraction(ix proto.Interaction) { s.larkModule().AskAnnounced(ix) }

// feishuCardWanted: the bot posts a card for ix.
func (s *Service) feishuCardWanted(ctx context.Context, ix proto.Interaction) bool {
	return s.larkModule().AskWanted(ctx, ix)
}

// newLarkBatchDecisionEnv: an in-memory Service with n supervised tasks, each with an active agent, for -race tests of Feishu batch decision cards.
func newLarkBatchDecisionEnv(t *testing.T, n int) (*Service, *fakeHub, []Todo) {
	t.Helper()
	s, f := newQuietServiceOn(t, nil)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	f.judge = `{"verdict":"done","reason":"The example change is reviewed."}`

	for start := 0; start < n; start += 8 {
		end := min(start+8, n)
		tasks := make([]map[string]any, 0, end-start)
		for i := start; i < end; i++ {
			tasks = append(tasks, map[string]any{
				"title":          fmt.Sprintf("Task %d", i+1),
				"prompt":         fmt.Sprintf("Implement task %d and add tests.", i+1),
				"machine":        "box",
				"cwd":            fmt.Sprintf("/code/app-%d", i+1),
				"readonly":       true,
				"why":            "The example project is on this computer.",
				"done_when":      []string{"Tests pass"},
				"expect_minutes": 30,
			})
		}
		args, err := json.Marshal(map[string]any{"tasks": tasks})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.toolTaskPlan(context.Background(), "conv1", args); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "all task agent links", func() bool {
		s.todos.mu.RLock()
		defer s.todos.mu.RUnlock()
		linked := 0
		for _, td := range s.todos.todos {
			if len(td.Agents) == 1 {
				linked++
			}
		}
		return linked == n
	})
	var todos []Todo
	s.todos.mu.RLock()
	for _, td := range s.todos.todos {
		if len(td.Agents) == 1 {
			todos = append(todos, *td)
		}
	}
	s.todos.mu.RUnlock()
	if len(todos) != n {
		t.Fatalf("got %d linked todos, want %d", len(todos), n)
	}
	return s, f, todos
}

func pressBatchCard(t *testing.T, s *Service, val map[string]any, messageID string) *botcard.CardResponse {
	t.Helper()
	var a botcard.CardAction
	a.Operator.OpenID = "ou_owner"
	a.Action.Value = val
	a.Context.MessageID = messageID
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.FeishuAction(context.Background(), FeishuAction{Event: raw})
	if err != nil {
		t.Fatalf("FeishuAction: %v", err)
	}
	if resp == nil {
		t.Fatal("FeishuAction returned nil response")
	}
	return resp
}

type (
	botBoardRef  = assistantwire.ChatBoardRef
	CompanionBot = assistantwire.CompanionBot
)

// boardProbe is what the module's layer lets a test reach of the board.
type boardProbe interface {
	SetBoardTimer(now func() time.Time, after func(time.Duration, func()), done func())
	HoldBoard() (release func())
	RefreshBoard()
	NoticesState() (n int, waiting bool)
	NoticesPolled()
}

func (s *Service) boardProbe(t testing.TB) boardProbe {
	t.Helper()
	p, ok := s.larkModule().(boardProbe)
	if !ok {
		t.Skip("the lark module is not in this build")
	}
	return p
}

// setBoardTimer makes the board's clock and timer the fake ones.
func (s *Service) setBoardTimer(t testing.TB, now func() time.Time, after func(time.Duration, func())) {
	t.Helper()
	s.boardProbe(t).SetBoardTimer(now, after, nil)
}

// botStateKey is the chat's state, the settings row the module keeps it in.
const botStateKey = "bots.feishu.state"

// botState is the chat's state as it is stored (the module's chat_state.go): what these tests read and seed of it.
type botState struct {
	Current botTarget              `json:"current"`
	Threads map[string]*botThread  `json:"threads,omitempty"`
	Runs    []map[string]any       `json:"runs,omitempty"`
	Seen    []string               `json:"seen,omitempty"`
	Cards   map[string]*botCardRef `json:"cards,omitempty"`
	Pairing *string                `json:"pairing,omitempty"`
	Topics  map[string]*struct {
		MessageID string    `json:"message_id"`
		At        time.Time `json:"at"`
	} `json:"topics,omitempty"`
	Board      *botBoardRef   `json:"board,omitempty"`
	Companions []CompanionBot `json:"companions,omitempty"`
	NudgeOffAt time.Time      `json:"nudge_off_at,omitzero"`
}

// botThread is a message the bot posted for a target, as the chat's state keeps it.
type botThread struct {
	Target botTarget `json:"target"`
	Title  string    `json:"title,omitempty"`
	At     time.Time `json:"at"`
}

// botCardRef is a card kept in the chat's state.
type botCardRef = assistantwire.ChatCardRef

// setLarkNow sets the chat's clock (nil: the time now).
func (s *Service) setLarkNow(now func() time.Time) {
	s.lark.mu.Lock()
	defer s.lark.mu.Unlock()
	s.lark.now = now
}

// chatCard is the card asking interaction id in the chat's records.
func chatCard(s *Service, id string) (botCard, bool) {
	var c botCard
	ok := false
	s.larkModule().Book(context.Background(), func(b assistantwire.ChatBook) { c, ok = b.Card(id) })
	return c, ok
}

// keepChatCard records the card asking interaction id (nil forgets it).
func keepChatCard(s *Service, id string, c *botCard) {
	s.larkModule().Book(context.Background(), func(b assistantwire.ChatBook) { b.KeepCard(id, c) })
}

// updateChatCard changes a card and its persisted ref through the module's production write path.
func updateChatCard(s *Service, id string, update func(*botCard)) {
	s.larkModule().Book(context.Background(), func(b assistantwire.ChatBook) {
		card, ok := b.Card(id)
		if !ok {
			return
		}
		update(&card)
		b.KeepCard(id, &card)
	})
}

// chatCardRef is the card asking interaction id as the chat's state keeps it.
func chatCardRef(s *Service, id string) (botCardRef, bool) {
	var ref botCardRef
	ok := false
	s.larkModule().Book(context.Background(), func(b assistantwire.ChatBook) { ref, ok = b.CardRef(id) })
	return ref, ok
}

// feishuSay hands ev to the chat as the hub does (feishu.message), action the owner's action ("" none), returning once handled; st replaces the bot's status from then on.
func feishuSay(t testing.TB, s *Service, f *fakeHub, st *FeishuStatus, ev botcard.MessageEvent, action string) {
	t.Helper()
	if st != nil {
		cur := *st
		f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) { return cur, nil })
		s.larkModule().ForgetStatus()
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FeishuMessage(context.Background(), FeishuMessage{Event: raw, Action: action}); err != nil {
		t.Fatalf("feishu.message %s: %v", ev.Message.MessageID, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.larkModule().Wait(ctx); err != nil {
		t.Fatalf("the chat did not handle %s: %v", ev.Message.MessageID, err)
	}
}

// botSay is the owner's text message mid in the bot's private chat, replying to parent in the thread rooted at root,
// handed over with the bot's switches ff (the status's owner and pairing kept): feishuSay.
func botSay(t testing.TB, s *Service, f *fakeHub, ff FeishuFeatures, mid, text, root, parent string) {
	t.Helper()
	feishuSay(t, s, f, withFeatures(f, ff), p2pText(mid, text, root, parent), "")
}

// withFeatures is the status the fake answers now, with the bot's switches ff.
func withFeatures(f *fakeHub, ff FeishuFeatures) *FeishuStatus {
	var st FeishuStatus
	f.mu.Lock()
	answer := f.apps[AppFeishu+" "+FeishuStatusGet]
	f.mu.Unlock()
	if answer != nil {
		if v, err := answer(nil); err == nil {
			raw, _ := json.Marshal(v)
			_ = json.Unmarshal(raw, &st)
		}
	}
	st.Features = ff
	return &st
}

// p2pText is a text message mid in the bot's private chat, replying to parent in the thread rooted at root.
func p2pText(mid, text, root, parent string) botcard.MessageEvent {
	var ev botcard.MessageEvent
	ev.Message.MessageID, ev.Message.ChatType, ev.Message.MessageType = mid, "p2p", "text"
	ev.Message.RootID, ev.Message.ParentID = root, parent
	content, _ := json.Marshal(map[string]string{"text": text})
	ev.Message.Content = string(content)
	ev.Sender.SenderType = "user"
	return ev
}

// seedTopicAnchor makes id the owner's latest message in topic (chat, thread), unbound yet; the "no to-do" hint it draws is dropped from the fake's record.
func seedTopicAnchor(t testing.TB, s *Service, f *fakeHub, chat, thread, id string) {
	t.Helper()
	st := withFeatures(f, FeishuFeatures{})
	var ev botcard.MessageEvent
	ev.Message.MessageID, ev.Message.ChatID, ev.Message.ChatType, ev.Message.ThreadID = id, chat, "group", thread
	ev.Message.RootID, ev.Message.ParentID = "om_root", "om_root"
	ev.Message.MessageType, ev.Message.Content = "text", `{"text":"seed"}`
	ev.Sender.SenderType, ev.Sender.SenderID.OpenID = "user", st.Owner
	feishuSay(t, s, f, nil, ev, "")
	if got := s.larkModule().TopicAnchor(context.Background(), chat, thread); got != id {
		t.Fatalf("the topic's anchor is %q, want %q", got, id)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.appCalls = slices.DeleteFunc(f.appCalls, func(c AppCall) bool {
		var p map[string]any
		_ = json.Unmarshal(c.Params, &p)
		return c.AppID == AppFeishu && c.Method == FeishuText && p["reply_to"] == id
	})
}

// botCommandCard is the card a command (text, message mid) posts in the private chat with the bot's switches ff (nil:
// the status the fake answers, as it is): its JSON and the text it goes as when refused.
func botCommandCard(t testing.TB, s *Service, f *fakeHub, ff *FeishuFeatures, mid, text string) (card, fallback string) {
	t.Helper()
	before := len(f.appParams(AppFeishu, FeishuPost))
	if ff != nil {
		botSay(t, s, f, *ff, mid, text, "", "")
	} else {
		feishuSay(t, s, f, nil, p2pText(mid, text, "", ""), "")
	}
	posts := f.appParams(AppFeishu, FeishuPost)
	if len(posts) != before+1 {
		t.Fatalf("%s posted %d cards, want 1", text, len(posts)-before)
	}
	card, _ = posts[len(posts)-1]["card"].(string)
	fallback, _ = posts[len(posts)-1]["fallback"].(string)
	return card, fallback
}

// feishuHand hands ev over as the hub does a message it marked as from (assistantwire.FeishuFrom*: a /read, an /ai
// from elsewhere), and returns once the chat handled it.
func feishuHand(t testing.TB, s *Service, f *fakeHub, ev botcard.MessageEvent, from string) {
	t.Helper()
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FeishuMessage(context.Background(), FeishuMessage{Event: raw, From: from}); err != nil {
		t.Fatalf("feishu.message %s: %v", ev.Message.MessageID, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.larkModule().Wait(ctx); err != nil {
		t.Fatalf("the chat did not handle %s: %v", ev.Message.MessageID, err)
	}
}

// messagesSaid numbers the messages the tests hand the chat (nextMessageID): each is a message of its own, also for a
// chat that restarted on the same store (it remembers the messages it took).
var messagesSaid atomic.Int64

// nextMessageID is a new message id starting with prefix.
func nextMessageID(prefix string) string { return fmt.Sprintf("%s_%d", prefix, messagesSaid.Add(1)) }

func testSourcePermission(session, name string, args json.RawMessage, class string) proto.SourcePermission {
	return proto.SourcePermission{At: time.Now().UTC(), Session: session, Generation: "synthetic-process-1", Class: class, Digest: proto.SourceCallDigest(name, args)}
}

type sourceSyncFixture struct {
	ExtensionTools
	health []connectorwire.SyncIncident
	err    error
}

func (f *sourceSyncFixture) SourceSyncIncidents(context.Context) ([]connectorwire.SyncIncident, error) {
	return f.health, f.err
}
