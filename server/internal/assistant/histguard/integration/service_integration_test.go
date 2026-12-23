package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit"
)

// memHistoryLogicalStore implements assistant.Store, conversationHistoryStore, and logicalConversationStore
// purely in memory so cross-segment history integration tests run without Postgres.
type memHistoryLogicalStore struct {
	*platformtest.MemStore
	mu          sync.Mutex
	convs       map[[2]string]*db.LogicalConversation
	histories   map[[2]string]*db.ConversationHistory
	items       map[[2]string][]logwire.Item
	putNotify   chan error
	putPageHook func(db.ConversationPage) error
	histReadCh  chan string
}

func newMemHistoryLogicalStore() *memHistoryLogicalStore {
	return &memHistoryLogicalStore{
		MemStore:  &platformtest.MemStore{},
		convs:     map[[2]string]*db.LogicalConversation{},
		histories: map[[2]string]*db.ConversationHistory{},
		items:     map[[2]string][]logwire.Item{},
	}
}

func (s *memHistoryLogicalStore) addConversation(c *db.LogicalConversation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.convs[[2]string{c.MachineID, c.SessionID}] = c
}

func (s *memHistoryLogicalStore) cloneConv(c *db.LogicalConversation) *db.LogicalConversation {
	if c == nil {
		return nil
	}
	cp := *c
	cp.Segments = slices.Clone(c.Segments)
	return &cp
}

func (s *memHistoryLogicalStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.convs[[2]string{machine, session}]; ok {
		return s.cloneConv(c), nil
	}
	for _, c := range s.convs {
		for _, seg := range c.Segments {
			if seg.MachineID == machine && seg.SessionID == session {
				return s.cloneConv(c), nil
			}
		}
	}
	return nil, nil
}

func (s *memHistoryLogicalStore) LogicalConversations(_ context.Context) ([]db.LogicalConversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.LogicalConversation, 0, len(s.convs))
	for _, c := range s.convs {
		out = append(out, *s.cloneConv(c))
	}
	return out, nil
}

func (s *memHistoryLogicalStore) AdoptConversationAliases(context.Context, string, string, string, string, string, []string) error {
	return nil
}
func (s *memHistoryLogicalStore) AcquireConversationLease(context.Context, db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	return nil, nil, errors.New("unused in read test")
}
func (s *memHistoryLogicalStore) RenewConversationLease(context.Context, *db.ConversationLease, time.Duration) (time.Time, error) {
	return time.Time{}, nil
}
func (s *memHistoryLogicalStore) ReleaseConversationLease(context.Context, *db.ConversationLease) error {
	return nil
}
func (s *memHistoryLogicalStore) CheckConversationEpoch(context.Context, string, string, int64) (*db.LogicalConversation, error) {
	return nil, nil
}
func (s *memHistoryLogicalStore) BeginConversationSwitch(context.Context, string, string, db.ConversationSwitch) error {
	return nil
}
func (s *memHistoryLogicalStore) PrepareConversationSegment(context.Context, string, string, string, logwire.Segment, db.SegmentRoute, int) error {
	return nil
}
func (s *memHistoryLogicalStore) ActivateConversationSegment(context.Context, string, string, string, int64) error {
	return nil
}
func (s *memHistoryLogicalStore) ConversationSwitch(context.Context, string, string, string) (*db.ConversationSwitch, error) {
	return nil, nil
}
func (s *memHistoryLogicalStore) ObserveConversationSource(_ context.Context, machine, session, history string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.convs {
		for i := range c.Segments {
			if c.Segments[i].MachineID == machine && c.Segments[i].SessionID == session {
				c.Segments[i].SourceHistory = history
				return nil
			}
		}
	}
	return nil
}
func (s *memHistoryLogicalStore) ObserveConversationRevision(_ context.Context, machine, session string, rev int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.convs {
		for i := range c.Segments {
			if c.Segments[i].MachineID == machine && c.Segments[i].SessionID == session {
				c.Segments[i].SourceRevision = rev
				return nil
			}
		}
	}
	return nil
}
func (s *memHistoryLogicalStore) ConversationSegmentClosed(context.Context, string) error { return nil }
func (s *memHistoryLogicalStore) EnqueueConversationInput(context.Context, string, string, string, int64, json.RawMessage) error {
	return nil
}
func (s *memHistoryLogicalStore) ConversationInputReceipt(context.Context, string, string, string, json.RawMessage) (string, error) {
	return "", nil
}
func (s *memHistoryLogicalStore) ClaimConversationInput(context.Context, string, string, int64) (*db.ConversationInput, error) {
	return nil, nil
}
func (s *memHistoryLogicalStore) ResolveConversationInput(context.Context, string, string, string, string) error {
	return nil
}

func (s *memHistoryLogicalStore) ConversationHistory(_ context.Context, machine, session string) (*db.ConversationHistory, error) {
	s.mu.Lock()
	ch := s.histReadCh
	h := s.histories[[2]string{machine, session}]
	if h == nil {
		s.mu.Unlock()
		if ch != nil {
			select {
			case ch <- session:
			default:
			}
		}
		return nil, nil
	}
	cp := *h
	cp.Coverage = slices.Clone(h.Coverage)
	if h.TailSeq != nil {
		tail := *h.TailSeq
		cp.TailSeq = &tail
	}
	s.mu.Unlock()
	if ch != nil {
		select {
		case ch <- session:
		default:
		}
	}
	return &cp, nil
}

func (s *memHistoryLogicalStore) PutConversationPage(_ context.Context, p db.ConversationPage) error {
	s.mu.Lock()
	hook := s.putPageHook
	notify := s.putNotify
	s.mu.Unlock()
	if hook != nil {
		err := hook(p)
		if notify != nil {
			select {
			case notify <- err:
			default:
			}
		}
		return err
	}
	s.mu.Lock()
	k := [2]string{p.MachineID, p.SessionID}
	h := s.histories[k]
	if h == nil {
		h = &db.ConversationHistory{MachineID: p.MachineID, SessionID: p.SessionID}
		s.histories[k] = h
	}
	var retErr error
	if h.History != p.ExpectedHistory {
		retErr = db.ErrConversationHistoryChanged
	} else if h.History != p.History && p.FromSeq != 0 && h.History != "" {
		retErr = db.ErrConversationHistoryChanged
	} else {
		if h.History != p.History {
			h.Coverage = nil
			h.TailSeq = nil
			s.items[k] = nil
		}
		h.History = p.History
		if p.Revision > h.Revision {
			h.Revision = p.Revision
		}
		var r logwire.Range
		r.From, r.Through = p.FromSeq, p.ThroughSeq
		h.Coverage = logread.MergeRanges(h.Coverage, r)
		if p.Tail {
			end := p.ThroughSeq
			h.TailSeq = &end
		}
		for _, it := range p.Items {
			row, err := logread.Bound(it)
			if err != nil {
				retErr = err
				break
			}
			replaced := false
			for i := range s.items[k] {
				if s.items[k][i].Item.ID == row.Item.ID {
					s.items[k][i] = row
					replaced = true
					break
				}
			}
			if !replaced {
				s.items[k] = append(s.items[k], row)
			}
		}
		slices.SortFunc(s.items[k], func(a, b logwire.Item) int {
			if a.Item.Seq != b.Item.Seq {
				return a.Item.Seq - b.Item.Seq
			}
			return strings.Compare(a.Item.ID, b.Item.ID)
		})
	}
	s.mu.Unlock()
	if notify != nil {
		select {
		case notify <- retErr:
		default:
		}
	}
	return retErr
}

func (s *memHistoryLogicalStore) ConversationItems(_ context.Context, machine, session, history string, after, through, limit int, newest bool) ([]logwire.Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := [2]string{machine, session}
	h := s.histories[k]
	if h == nil || h.History != history {
		return nil, db.ErrConversationHistoryChanged
	}
	var matched []logwire.Item
	for _, row := range s.items[k] {
		if row.Item.Seq > after && row.Item.Seq <= through {
			matched = append(matched, row)
		}
	}
	if len(matched) > limit {
		if newest {
			matched = matched[len(matched)-limit:]
		} else {
			matched = matched[:limit]
		}
	}
	return matched, nil
}

func (s *memHistoryLogicalStore) ConversationItem(_ context.Context, machine, session, history, itemID string) (*logwire.Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := [2]string{machine, session}
	h := s.histories[k]
	if h == nil || h.History != history {
		return nil, db.ErrConversationHistoryChanged
	}
	for _, row := range s.items[k] {
		if row.Item.ID == itemID {
			cp := row
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *memHistoryLogicalStore) PutConversationSummary(_ context.Context, machine, session, history string, rev int64, summary string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.histories[[2]string{machine, session}]
	if h == nil || h.History != history || h.Revision != rev {
		return db.ErrConversationHistoryChanged
	}
	h.Summary = summary
	h.SummaryKnown = true
	return nil
}

func (s *memHistoryLogicalStore) ConversationHistoryStats(context.Context) (db.ConversationHistoryStats, error) {
	return db.ConversationHistoryStats{}, nil
}

// stubDevices implements assistant.Devices for in-memory BusHub integration tests.
type stubDevices struct {
	mu       sync.Mutex
	sessions map[string][]proto.Session
	onCall   func(machine, method string, params json.RawMessage) (json.RawMessage, error)
}

var _ assistant.Devices = (*stubDevices)(nil)

func newStubDevices(onCall func(machine, method string, params json.RawMessage) (json.RawMessage, error)) *stubDevices {
	return &stubDevices{
		sessions: map[string][]proto.Session{},
		onCall:   onCall,
	}
}

// Canonical has the one computer keep a former id beside its current one.
func (d *stubDevices) Canonical(id string) string {
	if id == "former-server" {
		return "server"
	}
	return id
}

func (d *stubDevices) PhysicalAliases(id string) []string {
	if d.Canonical(id) == "server" {
		return []string{"server", "former-server"}
	}
	return []string{id}
}

func (d *stubDevices) setSessions(machine string, rows []proto.Session) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sessions[machine] = slices.Clone(rows)
}

func (d *stubDevices) Hello(json.RawMessage)              {}
func (d *stubDevices) BusUp()                             {}
func (d *stubDevices) SetKeep(map[string][]string)        {}
func (d *stubDevices) Event(string, json.RawMessage) bool { return false }
func (d *stubDevices) Handler(next http.Handler) http.Handler {
	return next
}
func (d *stubDevices) Has(id string) bool           { return d.Canonical(id) == "server" }
func (d *stubDevices) ConnectedNodeIDs() []string   { return []string{"server"} }
func (d *stubDevices) ConnectedAt(string) time.Time { return time.Time{} }
func (d *stubDevices) Watched(string, string) bool  { return false }
func (d *stubDevices) MachineResources(string) (*proto.Machine, *proto.MetricSample, *bool) {
	return nil, nil, nil
}
func (d *stubDevices) Usage() assistantwire.UsageSummary { return assistantwire.UsageSummary{} }
func (d *stubDevices) CapacitySnapshot(context.Context) proto.CapacitySnapshot {
	return proto.CapacitySnapshot{}
}
func (d *stubDevices) UsageAccounts(context.Context) []proto.UsageAccount { return nil }
func (d *stubDevices) UsageGatewayAccounts() proto.GatewayAccounts        { return proto.GatewayAccounts{} }
func (d *stubDevices) UsageGatewaySourceForURL(string) (string, bool)     { return "", false }
func (d *stubDevices) GatewayRetryAt(string, string, time.Time) time.Time { return time.Time{} }
func (d *stubDevices) Follow(context.Context, string, string, bool) error { return nil }
func (d *stubDevices) SetAttention(link.Attention)                        {}
func (d *stubDevices) LinkRang(context.Context, string, time.Duration) bool {
	return false
}
func (d *stubDevices) HeldMessages(string, i18n.Lang) map[string][]proto.UndeliveredMessage {
	return nil
}
func (d *stubDevices) HeldRetry(context.Context, string, string) (bool, error)  { return false, nil }
func (d *stubDevices) HeldDelete(context.Context, string, string) (bool, error) { return false, nil }
func (d *stubDevices) AgentTransfer(context.Context, devices.AgentTransfer) (devices.AgentTransferResult, error) {
	return devices.AgentTransferResult{}, errors.New("unused")
}
func (d *stubDevices) Shown(string) (devices.Shown, bool) {
	return devices.Shown{}, false
}
func (d *stubDevices) List() []devices.Summary {
	return []devices.Summary{{ID: "server", Name: "Server", Home: "/home/u", Online: true, Reachable: true}}
}
func (d *stubDevices) Summary(id string) (devices.Summary, bool) {
	if d.Canonical(id) != "server" {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: "server", Name: "Server", Home: "/home/u", Online: true, Reachable: true}, true
}
func (d *stubDevices) Sessions(id string) ([]proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	rows, ok := d.sessions[d.Canonical(id)]
	return slices.Clone(rows), ok
}
func (d *stubDevices) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	rows, ok := d.Sessions(id)
	return append(dst, rows...), ok
}
func (d *stubDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	rows, ok := d.Sessions(id)
	out := rows[:0]
	for i := range rows {
		if keep(&rows[i]) {
			out = append(out, rows[i])
		}
	}
	return out, ok
}
func (d *stubDevices) Session(id, session string) (proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, row := range d.sessions[d.Canonical(id)] {
		if row.SessionID == session {
			return row, true
		}
	}
	return proto.Session{}, false
}
func (d *stubDevices) CallNode(_ context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	if d.onCall == nil {
		return nil, errors.New("unexpected node call")
	}
	return d.onCall(machine, method, params)
}
func (d *stubDevices) Request(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
	if method != devicewire.MethodCall {
		return nil, false, nil
	}
	var p devicewire.NodeCall
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, true, err
	}
	out, err := d.CallNode(ctx, p.MachineID, p.Method, p.Params)
	return out, true, err
}

type historyTestHarness struct {
	peer  *rpc.Peer
	svc   *assistant.Service
	store *memHistoryLogicalStore
	devs  *stubDevices
	logMu sync.Mutex
	logs  []string
}

func newHistoryTestHarness(t *testing.T, onCall func(machine, method string, params json.RawMessage) (json.RawMessage, error)) *historyTestHarness {
	t.Helper()
	store := newMemHistoryLogicalStore()
	h := newHistoryTestHarnessOn(t, store, onCall)
	h.store = store
	return h
}

func newHistoryTestHarnessOn(t *testing.T, store assistant.Store, onCall func(machine, method string, params json.RawMessage) (json.RawMessage, error)) *historyTestHarness {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	devs := newStubDevices(onCall)
	h := &historyTestHarness{devs: devs}
	logf := func(format string, args ...any) {
		h.logMu.Lock()
		h.logs = append(h.logs, fmt.Sprintf(format, args...))
		h.logMu.Unlock()
	}

	peerCh := make(chan *rpc.Peer, 1)
	b := assistant.NewBusHub(assistant.BusOptions{
		Hub:     "http://127.0.0.1:0",
		Deploy:  "child",
		Backoff: 10 * time.Millisecond,
		Devices: devs,
		Logf:    logf,
		HTTPClient: &http.Client{
			Transport: testkit.PipeTransport(func(w http.ResponseWriter, r *http.Request) {
				ws, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer ws.CloseNow()
				conn := bus.NewConn(ctx, ws)
				peer := rpc.New("hub", conn)
				peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
					switch method {
					case assistantwire.MethodHello:
						return assistant.Hello{
							Owner:     "owner",
							Assistant: assistantwire.Placement{MachineID: "server"},
						}, nil
					case assistant.DeviceDevicesList:
						return map[string]any{
							"devices": []assistantwire.Device{{ID: "server", Name: "Server", Online: true, Reachable: true}},
						}, nil
					default:
						return map[string]any{"ok": true}, nil
					}
				}
				select {
				case peerCh <- peer:
				default:
				}
				_ = peer.Serve(ctx, conn)
			}),
		},
	})
	svc := assistant.New(assistant.Options{
		Hub:     b,
		Devices: devs,
		Store:   func() assistant.Store { return store },
		Logf:    logf,
	})
	h.svc = svc
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = b.Serve(ctx, svc)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	waitCtx, waitCancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer waitCancel()
	if err := b.Wait(waitCtx); err != nil {
		t.Fatalf("bus wait: %v", err)
	}
	select {
	case h.peer = <-peerCh:
	case <-waitCtx.Done():
		t.Fatal("hub peer never accepted bus connection")
	}
	return h
}

func (h *historyTestHarness) callNode(t *testing.T, machine, method string, params any, out any) {
	t.Helper()
	rawParams, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err = h.peer.Call(ctx, devicewire.MethodCall, devicewire.NodeCall{
		MachineID: machine,
		Method:    method,
		Params:    rawParams,
	}, out)
	if err != nil {
		t.Fatalf("%s(%s): %v", method, string(rawParams), err)
	}
}

func makeSegment(id string, ordinal int, machine, session, engine, sourceHistory string, offset int, frozenEnd *int, state string) logwire.Segment {
	var seg logwire.Segment
	seg.ID = id
	seg.Ordinal = ordinal
	seg.MachineID = machine
	seg.SessionID = session
	seg.Engine = engine
	seg.SourceHistory = sourceHistory
	seg.Offset = offset
	seg.FrozenEnd = frozenEnd
	seg.State = state
	return seg
}

func TestRetiredFrozenSegmentServesItemsAndFullItemFromDurableStore(t *testing.T) {
	var retiredNodeCalls atomic.Int32
	h := newHistoryTestHarness(t, func(_ string, method string, raw json.RawMessage) (json.RawMessage, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.SessionID == "side-chat" {
			retiredNodeCalls.Add(1)
			return nil, fmt.Errorf("unexpected live node %s call on retired frozen segment", method)
		}
		return json.RawMessage(`{"items":[],"history":"h2","from_seq":0,"to_seq":2}`), nil
	})

	frozenEnd := 6
	conv := &db.LogicalConversation{
		MachineID: "server",
		SessionID: "side-chat",
		Epoch:     2,
		Revision:  999,
		History:   "logical-h1",
		Segments: []logwire.Segment{
			makeSegment("seg-1", 1, "server", "side-chat", "agy", "h1", 0, &frozenEnd, "retired"),
			makeSegment("seg-2", 2, "server", "target-chat", "codex", "h2", 6, nil, "active"),
		},
	}
	h.store.addConversation(conv)
	if err := h.store.PutConversationPage(t.Context(), db.ConversationPage{
		MachineID: "server", SessionID: "side-chat", History: "h1", Revision: 100,
		FromSeq: 0, ThroughSeq: 6, Tail: true,
		Items: []proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "earlier question"},
			{ID: "img2", Seq: 2, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Data: "eA=="}},
			{ID: "a6", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "earlier answer"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutConversationSummary(t.Context(), "server", "side-chat", "h1", 100, "retired summary"); err != nil {
		t.Fatal(err)
	}

	// Phase 1: retired segment still listed on the node with a drifted Rev and dirty notification.
	h.devs.setSessions("server", []proto.Session{
		{SessionID: "side-chat", Cwd: "/home/u/.persona/assistant", Assistant: true, Rev: 150},
		{SessionID: "target-chat", Cwd: "/home/u/.persona/assistant", Assistant: true, Rev: 999},
	})
	h.svc.NodeEvent("server", "session.items", json.RawMessage(`{"session_id":"side-chat"}`))

	var page struct {
		Items []proto.Item `json:"items"`
	}
	h.callNode(t, "server", assistant.DeviceSessionItems, map[string]any{"session_id": "side-chat", "before_seq": 7, "limit": 80, "lazy_images": true}, &page)
	if len(page.Items) != 3 || page.Items[0].ID != "u1" || page.Items[2].ID != "a6" {
		t.Fatalf("retired frozen page = %+v", page.Items)
	}

	var item proto.Item
	h.callNode(t, "server", "session.item", map[string]any{"session_id": "side-chat", "item_id": "a6"}, &item)
	if item.ID != "a6" || item.Text != "earlier answer" || !item.RetiredSegment {
		t.Fatalf("retired frozen full item = %+v", item)
	}

	var image proto.Image
	h.callNode(t, "server", "session.image", map[string]any{"session_id": "side-chat", "item_id": "img2"}, &image)
	if image.Mime != "image/png" || image.Data != "eA==" {
		t.Fatalf("retired frozen image = %+v", image)
	}

	// Phase 2: retired physical root disappears from physicalDevices while logicalDevices still projects
	// side-chat at the active tail's growing Rev=999. Full item and image reads must still stay on Postgres.
	h.devs.setSessions("server", []proto.Session{
		{SessionID: "target-chat", Cwd: "/home/u/.persona/assistant", Assistant: true, Rev: 999},
	})
	var unlistedItem proto.Item
	h.callNode(t, "server", "session.item", map[string]any{"session_id": "side-chat", "item_id": "a6"}, &unlistedItem)
	if unlistedItem.ID != "a6" || unlistedItem.Text != "earlier answer" {
		t.Fatalf("unlisted retired full item = %+v", unlistedItem)
	}
	if got := retiredNodeCalls.Load(); got != 0 {
		t.Fatalf("retired frozen segment hit live node %d time(s), want 0", got)
	}
}

func TestLogicalBackwardPagingTurnsAndLimitNeverSkipUnreadSegmentItems(t *testing.T) {
	seg2Items := []proto.Item{
		{ID: "1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "seg2 question 1"},
		{ID: "2#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "seg2 answer 1"},
		{ID: "3#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "seg2 question 2"},
		{ID: "4#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "seg2 answer 2"},
		{ID: "7#0", Seq: 7, Role: "user", Kind: proto.KindText, Text: "supervision 1", Injected: &proto.Injected{Kind: proto.InjectedSystem, State: "supervise"}},
		{ID: "8#0", Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "supervision reply 1"},
		{ID: "9#0", Seq: 9, Role: "user", Kind: proto.KindText, Text: "supervision 2", Injected: &proto.Injected{Kind: proto.InjectedSystem, State: "supervise"}},
		{ID: "10#0", Seq: 10, Role: "assistant", Kind: proto.KindText, Text: "supervision reply 2"},
		{ID: "11#0", Seq: 11, Role: "user", Kind: proto.KindText, Text: "latest question"},
		{ID: "12#0", Seq: 12, Role: "assistant", Kind: proto.KindText, Text: "latest answer"},
	}
	var seg1NodeReads atomic.Int32
	var mu sync.Mutex
	var seg2BeforeSeqs []int

	h := newHistoryTestHarness(t, func(_ string, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method != assistant.DeviceSessionItems {
			return nil, fmt.Errorf("unexpected method %s", method)
		}
		var p struct {
			SessionID string `json:"session_id"`
			Before    *int   `json:"before_seq"`
			Turns     int    `json:"turns"`
			Limit     int    `json:"limit"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.SessionID == "side-chat" {
			seg1NodeReads.Add(1)
			return nil, errors.New("must not query retired seg1 while seg2 has unread items")
		}
		if p.Before != nil {
			mu.Lock()
			seg2BeforeSeqs = append(seg2BeforeSeqs, *p.Before)
			mu.Unlock()
		}
		// Mimic runtime-sdk items.js: omit from_seq and count every role=user text item (including supervision) as a turn.
		var before []proto.Item
		for _, it := range seg2Items {
			if p.Before != nil && *p.Before > 0 && it.Seq >= *p.Before {
				continue
			}
			before = append(before, it)
		}
		start := 0
		if p.Turns > 0 {
			turns := 0
			for i := len(before) - 1; i >= 0; i-- {
				if before[i].Role == "user" && before[i].Kind == proto.KindText {
					turns++
					if turns == min(p.Turns, 10) {
						start = i
						break
					}
				}
			}
		} else if len(before) > 2 {
			start = len(before) - 2
		}
		out := append([]proto.Item(nil), before[start:]...)
		hasMore := start > 0
		to := 0
		if len(out) > 0 {
			to = out[len(out)-1].Seq
		}
		return json.Marshal(map[string]any{
			"items":    out,
			"has_more": hasMore,
			"history":  "h2",
			"to_seq":   to,
		})
	})

	frozenEnd := 6
	h.store.addConversation(&db.LogicalConversation{
		MachineID: "server",
		SessionID: "side-chat",
		Epoch:     2,
		Revision:  200,
		History:   "logical-h1",
		Segments: []logwire.Segment{
			makeSegment("seg-1", 1, "server", "side-chat", "agy", "h1", 0, &frozenEnd, "retired"),
			makeSegment("seg-2", 2, "server", "target-chat", "agy", "h2", 6, nil, "active"),
		},
	})
	if err := h.store.PutConversationPage(t.Context(), db.ConversationPage{
		MachineID: "server", SessionID: "side-chat", History: "h1", Revision: 100,
		FromSeq: 0, ThroughSeq: 6, Tail: true,
		Items: []proto.Item{
			{ID: "1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "old segment question"},
			{ID: "6#0", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "old segment answer"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	h.devs.setSessions("server", []proto.Session{
		{SessionID: "target-chat", Cwd: "/home/u/.persona/assistant", Assistant: true, Rev: 200},
	})

	// Case A: turns=2 before logical seq 17 (seg2 seq 11) must page backward inside seg2 past supervision rounds.
	var turnsPage struct {
		Items   []proto.Item `json:"items"`
		HasMore *bool        `json:"has_more"`
	}
	h.callNode(t, "server", assistant.DeviceSessionItems, map[string]any{
		"session_id": "side-chat", "before_seq": 17, "turns": 2, "lazy_images": true,
	}, &turnsPage)
	mu.Lock()
	gotBefores := slices.Clone(seg2BeforeSeqs)
	mu.Unlock()
	if len(gotBefores) < 2 {
		t.Fatalf("expected inner backward paging inside seg2, got before_seqs=%v", gotBefores)
	}
	if seg1NodeReads.Load() != 0 {
		t.Fatalf("must not jump into retired seg1 while seg2 has unread turns; reads=%d", seg1NodeReads.Load())
	}
	var gotTexts []string
	for _, it := range turnsPage.Items {
		gotTexts = append(gotTexts, it.Text)
	}
	if !slices.Contains(gotTexts, "seg2 answer 1") || !slices.Contains(gotTexts, "seg2 answer 2") {
		t.Fatalf("lost seg2 answers during backward paging: got %v", gotTexts)
	}
	if turnsPage.HasMore == nil || !*turnsPage.HasMore {
		t.Fatalf("expected has_more=true while seg1 remains unread, got %+v", turnsPage.HasMore)
	}

	// Case B: limit-based backward page with source omitting from_seq and returning has_more=true must neither
	// jump into seg1 nor report has_more=false.
	var limitPage struct {
		Items   []proto.Item `json:"items"`
		HasMore *bool        `json:"has_more"`
	}
	h.callNode(t, "server", assistant.DeviceSessionItems, map[string]any{
		"session_id": "side-chat", "before_seq": 17, "limit": 80, "lazy_images": true,
	}, &limitPage)
	if limitPage.HasMore == nil || !*limitPage.HasMore {
		t.Fatalf("expected has_more=true when source returned has_more=true without from_seq")
	}
	for _, it := range limitPage.Items {
		if it.Seq <= 6 {
			t.Fatalf("leaked seg1 item %+v while skipping unread seg2 items", it)
		}
	}
}

func TestHistoryRememberRotationWakesSyncWithoutPersistLogSpam(t *testing.T) {
	h := newHistoryTestHarness(t, func(_ string, method string, _ json.RawMessage) (json.RawMessage, error) {
		if method != assistant.DeviceSessionItems {
			return nil, fmt.Errorf("unexpected method %s", method)
		}
		return json.Marshal(map[string]any{
			"history":  "h1:projected:deadbeef",
			"from_seq": 3,
			"to_seq":   4,
			"items": []proto.Item{
				{ID: "a4", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "after rotation"},
			},
		})
	})

	if err := h.store.PutConversationPage(t.Context(), db.ConversationPage{
		MachineID: "server", SessionID: "chat-rot", History: "h1", Revision: 100,
		FromSeq: 0, ThroughSeq: 3, Tail: true,
		Items: []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "initial"}},
	}); err != nil {
		t.Fatal(err)
	}
	h.devs.setSessions("server", []proto.Session{
		{SessionID: "chat-rot", Cwd: "/home/u/.persona/assistant", Assistant: true, Rev: 101},
	})
	h.svc.NodeEvent("server", "session.items", json.RawMessage(`{"session_id":"chat-rot"}`))

	histReads := make(chan string, 8)
	h.store.mu.Lock()
	h.store.histReadCh = histReads
	h.store.mu.Unlock()

	var page struct {
		History string       `json:"history"`
		Items   []proto.Item `json:"items"`
	}
	h.callNode(t, "server", assistant.DeviceSessionItems, map[string]any{
		"session_id": "chat-rot", "after_seq": 3, "lazy_images": true,
	}, &page)
	if page.History != "h1:projected:deadbeef" || len(page.Items) != 1 {
		t.Fatalf("rotated read = %+v", page)
	}

	// Expect at least two ConversationHistory reads for chat-rot: the initial read in historyCall
	// and the reload inside PersistWithRetry after historyRemember rejects the rotated partial page.
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for got := 0; got < 2; {
		select {
		case sid := <-histReads:
			if sid == "chat-rot" {
				got++
			}
		case <-deadline.C:
			t.Fatalf("timed out waiting for PersistWithRetry reload (saw %d reads, want >= 2)", got)
		}
	}
	h.logMu.Lock()
	joined := strings.Join(h.logs, "\n")
	h.logMu.Unlock()
	if strings.Contains(joined, "persist history page:") {
		t.Fatalf("unexpected persist history page log spam:\n%s", joined)
	}
}

func TestHistoryRememberRetriesSameGenerationRevisionCollision(t *testing.T) {
	h := newHistoryTestHarness(t, func(_ string, method string, _ json.RawMessage) (json.RawMessage, error) {
		if method != assistant.DeviceSessionItems {
			return nil, fmt.Errorf("unexpected method %s", method)
		}
		return json.Marshal(map[string]any{
			"history":  "h1",
			"from_seq": 0,
			"to_seq":   4,
			"items": []proto.Item{
				{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "older question"},
				{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "older answer"},
			},
		})
	})

	if err := h.store.PutConversationPage(t.Context(), db.ConversationPage{
		MachineID: "server", SessionID: "chat-retry", History: "h1", Revision: 100,
		FromSeq: 5, ThroughSeq: 10, Tail: true,
		Items: []proto.Item{{ID: "a10", Seq: 10, Role: "assistant", Kind: proto.KindText, Text: "tail"}},
	}); err != nil {
		t.Fatal(err)
	}
	h.devs.setSessions("server", []proto.Session{
		{SessionID: "chat-retry", Cwd: "/home/u/.persona/assistant", Assistant: true, Rev: 100},
	})

	var attempts atomic.Int32
	retriedRev := make(chan int64, 4)
	h.store.mu.Lock()
	h.store.putPageHook = func(p db.ConversationPage) error {
		n := attempts.Add(1)
		if n == 1 {
			// Simulate another writer advancing stored revision to 200 right before this backfill commits.
			h.store.mu.Lock()
			h.store.histories[[2]string{"server", "chat-retry"}].Revision = 200
			h.store.mu.Unlock()
			return db.ErrConversationHistoryChanged
		}
		retriedRev <- p.Revision
		return nil
	}
	h.store.mu.Unlock()

	var page struct {
		Items []proto.Item `json:"items"`
	}
	h.callNode(t, "server", assistant.DeviceSessionItems, map[string]any{
		"session_id": "chat-retry", "before_seq": 5, "limit": 80, "lazy_images": true,
	}, &page)
	if len(page.Items) != 2 {
		t.Fatalf("backfill read items = %+v", page.Items)
	}

	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	select {
	case rev := <-retriedRev:
		if rev != 200 {
			t.Fatalf("retried PutConversationPage revision = %d, want 200", rev)
		}
	case <-deadline.C:
		t.Fatalf("timed out waiting for same-generation retry (attempts=%d)", attempts.Load())
	}

	h.logMu.Lock()
	joined := strings.Join(h.logs, "\n")
	h.logMu.Unlock()
	if strings.Contains(joined, "persist history page:") {
		t.Fatalf("unexpected persist history page log after successful retry:\n%s", joined)
	}
}

func TestLogicalBackwardPagingShortCircuitsAutomatedOnlySession(t *testing.T) {
	// Build 12 automated scheduled-task turns in active seg2 (zero human prompts).
	var seg2Items []proto.Item
	for turn := 1; turn <= 12; turn++ {
		base := (turn - 1) * 2
		seg2Items = append(seg2Items,
			proto.Item{ID: fmt.Sprintf("u%d#0", turn), Seq: base + 1, Role: "user", Kind: proto.KindText,
				Source: &proto.MessageSource{Kind: proto.SourceScheduledTask}, Text: fmt.Sprintf("<scheduled-task>tick %d</scheduled-task>", turn)},
			proto.Item{ID: fmt.Sprintf("a%d#0", turn), Seq: base + 2, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("handled %d", turn)},
		)
	}
	var seg2Calls atomic.Int32
	var seg1Calls atomic.Int32

	h := newHistoryTestHarness(t, func(_ string, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method != assistant.DeviceSessionItems {
			return nil, fmt.Errorf("unexpected method %s", method)
		}
		var p struct {
			SessionID string `json:"session_id"`
			Before    *int   `json:"before_seq"`
			Turns     int    `json:"turns"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.SessionID == "cron-chat" {
			seg1Calls.Add(1)
			return nil, errors.New("must not jump into retired seg1 while seg2 has unread items")
		}
		seg2Calls.Add(1)
		// Mimic runtime-sdk/lib/items.js: 0 human prompts found -> fall back to last automated user turn only.
		var before []proto.Item
		for _, it := range seg2Items {
			if p.Before != nil && *p.Before > 0 && it.Seq >= *p.Before {
				continue
			}
			before = append(before, it)
		}
		start := 0
		for i := len(before) - 1; i >= 0; i-- {
			if before[i].Role == "user" && before[i].Kind == proto.KindText {
				start = i
				break
			}
		}
		out := append([]proto.Item(nil), before[start:]...)
		to := 0
		if len(out) > 0 {
			to = out[len(out)-1].Seq
		}
		return json.Marshal(map[string]any{
			"items":    out,
			"has_more": start > 0,
			"history":  "h2",
			"to_seq":   to,
		})
	})

	frozenEnd := 4
	h.store.addConversation(&db.LogicalConversation{
		MachineID: "server",
		SessionID: "cron-chat",
		Epoch:     2,
		Revision:  100,
		History:   "logical-cron",
		Segments: []logwire.Segment{
			makeSegment("seg-1", 1, "server", "cron-chat", "agy", "h1", 0, &frozenEnd, "retired"),
			makeSegment("seg-2", 2, "server", "cron-seg2", "agy", "h2", 4, nil, "active"),
		},
	})
	h.devs.setSessions("server", []proto.Session{
		{SessionID: "cron-seg2", Cwd: "/home/u/.persona/assistant", Assistant: true, Rev: 100},
	})

	var page struct {
		Items   []proto.Item `json:"items"`
		HasMore *bool        `json:"has_more"`
	}
	h.callNode(t, "server", assistant.DeviceSessionItems, map[string]any{
		"session_id": "cron-chat", "turns": 5, "lazy_images": true,
	}, &page)

	if got := seg2Calls.Load(); got != 1 {
		t.Fatalf("automated-only session issued %d backward RPCs, want 1 (must not fan out 8x)", got)
	}
	if got := seg1Calls.Load(); got != 0 {
		t.Fatalf("automated-only session jumped into retired seg1 %d times, want 0", got)
	}
	if len(page.Items) != 2 || page.HasMore == nil || !*page.HasMore {
		t.Fatalf("unexpected page: len=%d has_more=%v", len(page.Items), page.HasMore)
	}
}

func TestAgyLazyImageHistoryPageServesFromPostgresWithoutLazyImages(t *testing.T) {
	const (
		agyCLI     = "agy-11111111-2222-4333-8444-555555555555"
		agyDesktop = "desktop-agy-11111111-2222-4333-8444-555555555555"
		claudeSID  = "22222222-3333-4444-8555-666666666666"
		agyTrunc   = "agy-33333333-4444-4555-8666-777777777777"
		agyTool    = "agy-44444444-5555-4666-8777-888888888888"
	)

	var mu sync.Mutex
	nodeCalls := map[string]int{}
	h := newHistoryTestHarness(t, func(_ string, method string, raw json.RawMessage) (json.RawMessage, error) {
		var p struct {
			SessionID string `json:"session_id"`
			ItemID    string `json:"item_id"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		nodeCalls[method+":"+p.SessionID]++
		mu.Unlock()
		switch method {
		case assistant.DeviceSessionItems:
			return json.Marshal(map[string]any{
				"items": []proto.Item{
					{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hydrated"},
					{ID: "img2", Seq: 2, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Data: "aHlkcmF0ZWQ="}},
				},
				"has_more": false,
				"history":  "h1",
				"to_seq":   2,
			})
		case "session.image":
			return json.Marshal(proto.Image{Mime: "image/png", Data: "bGl2ZS1ieXRlcw=="})
		case "session.item":
			return json.Marshal(proto.Item{ID: p.ItemID, Seq: 2, Role: "user", Kind: proto.KindToolResult, Text: "full-tool-output"})
		default:
			return nil, fmt.Errorf("unexpected method %s", method)
		}
	})

	h.devs.setSessions("server", []proto.Session{
		{SessionID: agyCLI, Cwd: "/work", Assistant: true, Rev: 10},
		{SessionID: agyDesktop, Cwd: "/work", Assistant: true, Rev: 10},
		{SessionID: claudeSID, Cwd: "/work", Assistant: true, Rev: 10},
		{SessionID: agyTrunc, Cwd: "/work", Assistant: true, Rev: 10},
		{SessionID: agyTool, Cwd: "/work", Assistant: true, Rev: 10},
	})

	seedLazy := func(sid string, items []proto.Item) {
		t.Helper()
		if err := h.store.PutConversationPage(t.Context(), db.ConversationPage{
			MachineID: "server", SessionID: sid, History: "h1", Revision: 10,
			FromSeq: 0, ThroughSeq: len(items), Tail: true, Items: items,
		}); err != nil {
			t.Fatal(err)
		}
	}

	lazyItems := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "look at this"},
		{ID: "img2", Seq: 2, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Data: "", Lazy: true}},
		{ID: "a3", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "looks good"},
	}
	seedLazy(agyCLI, lazyItems)
	seedLazy(agyDesktop, lazyItems)
	seedLazy(claudeSID, lazyItems)
	// Antigravity image row that is ALSO incomplete for a non-lazy-image reason (FullSize > 0).
	seedLazy(agyTrunc, []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "look"},
		{ID: "img2", Seq: 2, Role: "user", Kind: proto.KindImage, FullSize: 9000, Image: &proto.Image{Mime: "image/png", Data: "", Lazy: true}},
	})
	// Antigravity non-image incomplete tool_result row: session.item must still bypass Postgres.
	seedLazy(agyTool, []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "run"},
		{ID: "tr2", Seq: 2, Role: "user", Kind: proto.KindToolResult, Text: "truncated", FullSize: 90000},
	})

	callCount := func(method, sid string) int {
		mu.Lock()
		defer mu.Unlock()
		return nodeCalls[method+":"+sid]
	}

	// 1. CLI and Desktop Antigravity sessions with lazy images hit Postgres directly even when lazy_images=false.
	for _, sid := range []string{agyCLI, agyDesktop} {
		var page struct {
			Items   []proto.Item `json:"items"`
			History string       `json:"history"`
		}
		h.callNode(t, "server", assistant.DeviceSessionItems, map[string]any{"session_id": sid, "turns": 15}, &page)
		if got := callCount(assistant.DeviceSessionItems, sid); got != 0 {
			t.Fatalf("%s bypassed Postgres %d time(s) for lazy image with lazy_images=false, want 0", sid, got)
		}
		if len(page.Items) != 3 || page.Items[1].Image == nil || !page.Items[1].Image.Lazy || page.Items[1].Image.Data != "" {
			t.Fatalf("%s unexpected durable page: %+v", sid, page.Items)
		}
	}

	// 2. session.image for a lazy Antigravity image still bypasses Postgres to fetch live bytes.
	var img proto.Image
	h.callNode(t, "server", "session.image", map[string]any{"session_id": agyCLI, "item_id": "img2"}, &img)
	if got := callCount("session.image", agyCLI); got != 1 || img.Data != "bGl2ZS1ieXRlcw==" {
		t.Fatalf("session.image calls=%d img=%+v", got, img)
	}

	// 3. Non-Antigravity (Claude) incomplete lazy image with lazy_images=false STILL bypasses Postgres to hydrate bytes.
	var claudePage struct {
		Items []proto.Item `json:"items"`
	}
	h.callNode(t, "server", assistant.DeviceSessionItems, map[string]any{"session_id": claudeSID, "turns": 15}, &claudePage)
	if got := callCount(assistant.DeviceSessionItems, claudeSID); got != 1 {
		t.Fatalf("claude session nodeCalls=%d, want 1 (must bypass Postgres to hydrate image)", got)
	}
	if len(claudePage.Items) != 2 || claudePage.Items[1].Image == nil || claudePage.Items[1].Image.Data != "aHlkcmF0ZWQ=" {
		t.Fatalf("claude hydrated page = %+v", claudePage.Items)
	}

	// 4. Antigravity image row incomplete for a non-lazy reason (FullSize > 0) STILL bypasses Postgres.
	var truncPage struct {
		Items []proto.Item `json:"items"`
	}
	h.callNode(t, "server", assistant.DeviceSessionItems, map[string]any{"session_id": agyTrunc, "turns": 15}, &truncPage)
	if got := callCount(assistant.DeviceSessionItems, agyTrunc); got != 1 {
		t.Fatalf("agy truncated image row nodeCalls=%d, want 1", got)
	}

	// 5. Antigravity non-image incomplete row STILL bypasses Postgres on session.item hydration.
	var fullItem proto.Item
	h.callNode(t, "server", "session.item", map[string]any{"session_id": agyTool, "item_id": "tr2"}, &fullItem)
	if got := callCount("session.item", agyTool); got != 1 || fullItem.Text != "full-tool-output" {
		t.Fatalf("agy incomplete non-image item calls=%d item=%+v", got, fullItem)
	}
}
