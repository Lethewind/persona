package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type watchRunIfIntegrationHub struct {
	inboxHub
	mu              sync.Mutex
	checkCalls      int
	checkByCmd      map[string]int
	checkResult     proto.RoutineCheckResult
	checkByCmdRes   map[string]proto.RoutineCheckResult
	checkErr        error
	firstWakeErr    error
	wakeAttempts    []proto.SessionEchoParams
	wakeCalls       int
	notifyCalls     int
	notifyByWatch   map[w.ExternalWatchID]int
	failNotifyWatch map[w.ExternalWatchID]bool
	done            chan struct{}
}

func (h *watchRunIfIntegrationHub) Hello(context.Context) (w.Hello, error) {
	return w.Hello{Locale: "en", Assistant: w.Placement{MachineID: "server"}}, nil
}

func (h *watchRunIfIntegrationHub) AppCall(_ context.Context, p w.AppCall) (json.RawMessage, error) {
	if p.Method == "devices.list" {
		return json.RawMessage(`{"devices":[{"id":"server","name":"Server","online":true,"reachable":true}]}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func (h *watchRunIfIntegrationHub) DeviceCall(_ context.Context, p w.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch p.Method {
	case proto.MethodRoutineCheck:
		h.checkCalls++
		var params proto.RoutineCheckParams
		rawParams, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(rawParams, &params)
		if h.checkByCmd == nil {
			h.checkByCmd = map[string]int{}
		}
		h.checkByCmd[params.Command]++
		res, err := h.checkResult, h.checkErr
		if custom, ok := h.checkByCmdRes[params.Command]; ok {
			res = custom
		}
		if err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(res)
		return raw, nil
	case w.DeviceAssistantSend, w.DeviceSessionStart:
		var attempt proto.SessionEchoParams
		if err := json.Unmarshal(p.Params, &attempt); err != nil {
			return nil, err
		}
		h.wakeAttempts = append(h.wakeAttempts, attempt)
		if len(h.wakeAttempts) == 1 && h.firstWakeErr != nil {
			return nil, h.firstWakeErr
		}
		h.wakeCalls++
		raw, _ := json.Marshal(proto.Session{MachineID: "server", SessionID: "wake-chat-1", Status: proto.StatusIdle})
		return raw, nil
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (h *watchRunIfIntegrationHub) NotifyRequest(_ context.Context, req w.NotifyRequest) (w.NotifyResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var watchID w.ExternalWatchID
	if rest, ok := strings.CutPrefix(req.Notification.RelatedKey, "external-watch:"); ok {
		id, _, _ := strings.Cut(rest, ":")
		watchID = w.ExternalWatchID(id)
	}
	if h.failNotifyWatch[watchID] {
		return w.NotifyResult{}, errors.New("transient push failure for " + string(watchID))
	}
	h.notifyCalls++
	if watchID != "" {
		if h.notifyByWatch == nil {
			h.notifyByWatch = map[w.ExternalWatchID]int{}
		}
		h.notifyByWatch[watchID]++
	}
	return w.NotifyResult{}, nil
}

type watchRunIfIntegrationStore struct {
	*memPersonalInboxStore
	mu         sync.Mutex
	watches    map[w.ExternalWatchID]w.ExternalWatch
	watchOrder []w.ExternalWatchID
	hits       map[string]bool
	items      map[w.ExternalInboxItemID]json.RawMessage
	events     map[string]w.ExternalInboxWork
	done       map[string]bool
	readyAt    map[string]time.Time
	settled    chan string
	deferred   chan string
	feedCalls  int
}

func newWatchRunIfIntegrationStore(t *testing.T, watches ...w.ExternalWatch) *watchRunIfIntegrationStore {
	t.Helper()
	st := &watchRunIfIntegrationStore{
		memPersonalInboxStore: newMemPersonalInboxStore(t),
		watches:               map[w.ExternalWatchID]w.ExternalWatch{},
		hits:                  map[string]bool{},
		items:                 map[w.ExternalInboxItemID]json.RawMessage{},
		events:                map[string]w.ExternalInboxWork{},
		done:                  map[string]bool{},
		readyAt:               map[string]time.Time{},
		settled:               make(chan string, 16),
		deferred:              make(chan string, 16),
	}
	for _, watch := range watches {
		st.watches[watch.ID] = watch
		st.watchOrder = append(st.watchOrder, watch.ID)
	}
	return st
}

func (s *watchRunIfIntegrationStore) AppendFeed(_ context.Context, _ db.FeedRow) error {
	s.mu.Lock()
	s.feedCalls++
	s.mu.Unlock()
	return nil
}

func (s *watchRunIfIntegrationStore) FeedItem(_ context.Context, _ string) (*db.FeedRow, error) {
	return nil, nil
}

func (s *watchRunIfIntegrationStore) SaveExternalInboxItems(ctx context.Context, rows []db.InboxRow, events []w.ExternalInboxEvent, now time.Time) error {
	for _, row := range rows {
		if err := s.PutInboxItem(ctx, row.ID, row.Data, row.UpdatedAt, row.DoneAt); err != nil {
			return err
		}
		s.mu.Lock()
		s.items[w.ExternalInboxItemID(row.ID)] = row.Data
		s.mu.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ev := range events {
		if _, exists := s.events[ev.Key]; exists {
			continue
		}
		s.events[ev.Key] = w.ExternalInboxWork{ExternalInboxEvent: ev, ReceivedAt: now}
		s.readyAt[ev.Key] = now
	}
	return nil
}

func (*watchRunIfIntegrationStore) ConfiguredExternalRefs(context.Context, []w.ExternalRef) ([]w.ExternalRef, error) {
	return nil, nil
}

func (s *watchRunIfIntegrationStore) ExternalInboxCaptureRefs(_ context.Context, refs []w.ExternalRef) ([]w.ExternalRef, []w.ExternalRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var watched []w.ExternalRef
	for _, ref := range refs {
		for _, watch := range s.watches {
			if watch.Status == w.ExternalWatchActive && watch.ExternalRef == ref {
				watched = append(watched, ref)
				break
			}
		}
	}
	return nil, watched, nil
}

func (s *watchRunIfIntegrationStore) ExternalRoutingConfiguration(_ context.Context, _ []w.ExternalRef) (w.ExternalRoutingConfiguration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var watches []w.ExternalWatch
	for _, id := range s.watchOrder {
		if watch, ok := s.watches[id]; ok && watch.Status == w.ExternalWatchActive {
			watches = append(watches, watch)
		}
	}
	return w.ExternalRoutingConfiguration{Watches: watches}, nil
}

func (s *watchRunIfIntegrationStore) HasExternalWatchHit(_ context.Context, id w.ExternalWatchID, eventKey string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[string(id)+"\x00"+eventKey], nil
}

func (s *watchRunIfIntegrationStore) ClaimExternalWatchHit(_ context.Context, id w.ExternalWatchID, eventKey string, now time.Time) (w.ExternalWatch, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.watches[id]
	if !ok || cur.Status != w.ExternalWatchActive {
		return w.ExternalWatch{}, false, nil
	}
	k := string(id) + "\x00" + eventKey
	if s.hits[k] {
		return cur, false, nil
	}
	s.hits[k] = true
	cur.TriggerCount++
	cur.LastTriggeredAt = now.UTC()
	if cur.OneShot {
		cur.Status = w.ExternalWatchCompleted
	}
	s.watches[id] = cur
	return cur, true, nil
}

func (s *watchRunIfIntegrationStore) ReleaseExternalWatchHit(_ context.Context, id w.ExternalWatchID, eventKey string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := string(id) + "\x00" + eventKey
	if !s.hits[k] {
		return nil
	}
	delete(s.hits, k)
	if cur, ok := s.watches[id]; ok {
		if cur.TriggerCount > 0 {
			cur.TriggerCount--
		}
		if cur.OneShot && cur.Status == w.ExternalWatchCompleted {
			cur.Status = w.ExternalWatchActive
		}
		s.watches[id] = cur
	}
	return nil
}

func (*watchRunIfIntegrationStore) ClaimLegacyExternalInbox(context.Context, []w.ExternalInboxEvent, string, time.Time) (bool, error) {
	return false, nil
}

func (*watchRunIfIntegrationStore) AcquireExternalInboxSweepLease(context.Context, string, time.Duration) (*db.ManagerBackgroundLease, error) {
	return &db.ManagerBackgroundLease{}, nil
}

func (*watchRunIfIntegrationStore) RenewExternalInboxSweepLease(context.Context, *db.ManagerBackgroundLease, time.Duration) error {
	return nil
}

func (*watchRunIfIntegrationStore) ReleaseExternalInboxSweepLease(context.Context, *db.ManagerBackgroundLease) error {
	return nil
}

func (s *watchRunIfIntegrationStore) ReadyExternalInboxEvents(_ context.Context, now time.Time, _ int) ([]w.ExternalInboxWork, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []w.ExternalInboxWork
	for key, work := range s.events {
		if s.done[key] || s.readyAt[key].After(now) {
			continue
		}
		out = append(out, work)
	}
	return out, nil
}

func (s *watchRunIfIntegrationStore) LoadExternalInboxItem(_ context.Context, id w.ExternalInboxItemID) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.items[id], nil
}

func (*watchRunIfIntegrationStore) RecentExternalInboxOwners(context.Context, w.ExternalRef, string) ([]w.ExternalInboxDelivery, error) {
	return nil, nil
}

func (s *watchRunIfIntegrationStore) SaveExternalInboxProgress(_ context.Context, key string, when time.Time, plan *w.ExternalInboxPlan, complete bool) error {
	s.mu.Lock()
	s.readyAt[key] = when
	s.done[key] = complete
	if work, ok := s.events[key]; ok {
		if plan != nil {
			p := *plan
			if plan.Owner != nil {
				o := *plan.Owner
				p.Owner = &o
			}
			work.Plan = &p
		} else {
			work.Plan = nil
		}
		s.events[key] = work
	}
	s.mu.Unlock()
	if complete {
		select {
		case s.settled <- key:
		default:
		}
	} else {
		select {
		case s.deferred <- key:
		default:
		}
	}
	return nil
}

func TestExternalWatchRunIfZeroTokenGateEndToEnd(t *testing.T) {
	ref := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "oc_ops"}}
	watch := w.ExternalWatch{
		ID: "watch_e2e_gate",
		ExternalWatchInput: w.ExternalWatchInput{
			Title:       "Ops alert gate",
			ExternalRef: ref,
			PreFilter: w.ExternalPreFilter{
				Keywords:      []string{"disk"},
				ExcludeBots:   true,
				MatchBodyOnly: true,
			},
			OnMatch:         w.ExternalWatchActionWake,
			OneShot:         true,
			NewConversation: true,
			MachineID:       "server",
			SessionID:       "main",
			RunIf: &w.ExternalWatchRunIf{
				Command: "test -e /tmp/oncall_active",
				Timeout: 10,
				OnError: w.ExternalWatchRunIfErrorSkip,
			},
		},
		Status: w.ExternalWatchActive,
	}
	hub := &watchRunIfIntegrationHub{
		checkResult: proto.RoutineCheckResult{ExitCode: 1, Reason: "not oncall"},
	}
	st := newWatchRunIfIntegrationStore(t, watch)
	svc := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	ctx, cancel := context.WithCancel(t.Context())
	ran := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		select {
		case <-ran:
		case <-time.After(10 * time.Second):
		}
	})
	go func() {
		defer close(ran)
		svc.Run(ctx)
	}()

	waitSettled := func() {
		t.Helper()
		select {
		case <-st.settled:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for external inbox sweep to settle event")
		}
	}

	collectLark := func(cursor, title, preview, sender, senderID string) {
		t.Helper()
		if err := svc.InboxCollected(ctx, w.InboxRound{Sources: []w.InboxSource{{
			ID:       "lark",
			Migrated: true,
			Things: []connectorwire.InboxThing{{
				Thread:  "chat:oc_ops",
				Kind:    "group",
				Title:   title,
				Preview: preview,
				Sender:  sender,
				Last:    cursor,
				At:      time.Now().UTC(),
				Extra:   &connectorwire.ThingExtra{Lark: json.RawMessage(`{"account_id":1,"feed_id":"oc_ops","is_group":true,"sender_id":"` + senderID + `"}`)},
			}},
		}}}); err != nil {
			t.Fatalf("InboxCollected(%s): %v", cursor, err)
		}
		waitSettled()
	}

	// 1. Bot message and title-only keyword match are dropped before run_if even executes (0 RPC, 0 wakes).
	collectLark("ev_bot", "Ops disk alerts", "disk usage 95%", "Alert Bot", "cli_bot123")
	collectLark("ev_title_only", "Ops disk alerts", "good morning team", "Alice", "ou_alice")
	hub.mu.Lock()
	if hub.checkCalls != 0 || hub.wakeCalls != 0 {
		t.Fatalf("pre_filter failed to block bot/title-only before run_if: checkCalls=%d wakeCalls=%d", hub.checkCalls, hub.wakeCalls)
	}
	hub.mu.Unlock()

	// 2. Real body match runs run_if -> exit 1 skips silently (0 wakes, one-shot watch stays active).
	collectLark("ev_exit1", "Ops room", "disk usage 99%", "Alice", "ou_alice")
	hub.mu.Lock()
	if hub.checkCalls != 1 || hub.wakeCalls != 0 {
		t.Fatalf("exit 1 gate state: checkCalls=%d wakeCalls=%d, want 1 and 0", hub.checkCalls, hub.wakeCalls)
	}
	hub.mu.Unlock()
	st.mu.Lock()
	if cur := st.watches[watch.ID]; cur.Status != w.ExternalWatchActive || cur.TriggerCount != 0 {
		t.Fatalf("exit 1 consumed one-shot watch: %+v", cur)
	}
	st.mu.Unlock()

	// 3. RPC error under default on_error=skip also skips silently without consuming one-shot.
	hub.mu.Lock()
	hub.checkErr = errors.New("node offline")
	hub.mu.Unlock()
	collectLark("ev_err", "Ops room", "disk full now", "Bob", "ou_bob")
	hub.mu.Lock()
	if hub.checkCalls != 2 || hub.wakeCalls != 0 {
		t.Fatalf("rpc error gate state: checkCalls=%d wakeCalls=%d, want 2 and 0", hub.checkCalls, hub.wakeCalls)
	}
	hub.mu.Unlock()

	// 4. Exit 0 passes gate -> wakes conversation and completes the one-shot watch.
	hub.mu.Lock()
	hub.checkErr = nil
	hub.checkResult = proto.RoutineCheckResult{ExitCode: 0}
	hub.mu.Unlock()
	collectLark("ev_pass", "Ops room", "disk critical", "Alice", "ou_alice")
	hub.mu.Lock()
	if hub.checkCalls != 3 || hub.wakeCalls != 1 {
		t.Fatalf("exit 0 gate state: checkCalls=%d wakeCalls=%d, want 3 and 1", hub.checkCalls, hub.wakeCalls)
	}
	hub.mu.Unlock()
	st.mu.Lock()
	cur := st.watches[watch.ID]
	st.mu.Unlock()
	if cur.Status != w.ExternalWatchCompleted || cur.TriggerCount != 1 {
		t.Fatalf("exit 0 watch state = %+v, want completed with trigger_count=1", cur)
	}
}

func TestExternalWatchOneShotOriginWake(t *testing.T) {
	busDeadline := func(cause error, data string) error {
		t.Helper()
		coded := &rpc.Error{Code: devicewire.CodeDeadline, Message: context.DeadlineExceeded.Error(), Data: json.RawMessage(data)}
		wire, err := json.Marshal(buswire.EncodeDispatchError(cause, coded))
		if err != nil {
			t.Fatal(err)
		}
		var reply rpc.Error
		if err := json.Unmarshal(wire, &reply); err != nil {
			t.Fatal(err)
		}
		// The manager passes deadlines through and does not restore ErrNotSent for assistant.send.
		_, err = managerhost.FinishDeviceCall(w.DeviceAssistantSend, nil, &reply, func(e error) error { return e }, w.TracksSessionWrite)
		if errors.Is(err, rpc.ErrNotSent) {
			t.Fatal("forwarded deadline still carries the local ErrNotSent marker")
		}
		return err
	}
	beforeWrite := rpc.NotSent(context.DeadlineExceeded)
	for _, tc := range []struct {
		name     string
		err      error
		retry    bool
		fallback bool
	}{
		{"before write", beforeWrite, true, false},
		{"bus before write", busDeadline(beforeWrite, ""), true, false},
		{"bus unknown", busDeadline(beforeWrite, `{"delivered":"unknown","not_dispatched":true}`), false, false},
		{"bus none without marker", busDeadline(context.DeadlineExceeded, `{"delivered":"none"}`), false, false},
		{"bus timeout", busDeadline(context.DeadlineExceeded, ""), false, false},
		{"bus partial frame", busDeadline(errors.Join(rpc.ErrDropped, rpc.ErrNotWritten), ""), false, false},
		{"timeout", context.DeadlineExceeded, false, false},
		{"partial frame", errors.Join(rpc.ErrNotWritten, context.DeadlineExceeded), false, false},
		{"not written alone", rpc.ErrNotWritten, false, false},
		{"offline", rpc.NotSent(apierr.ErrOffline), false, true},
		{"gone", rpc.NotSent(errors.New("conversation origin is gone")), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := w.ExternalRef{Provider: "teamchat", Container: w.ExternalRefNode{Kind: "source", ID: "teamchat"}}
			watch := w.ExternalWatch{ID: "watch_alert", Status: w.ExternalWatchActive, ExternalWatchInput: w.ExternalWatchInput{
				ExternalRef: ref, OnMatch: w.ExternalWatchActionWake, OneShot: true, MachineID: "server", SessionID: "origin",
				RunIf: &w.ExternalWatchRunIf{Command: "check_ready"},
			}}
			hub := &watchRunIfIntegrationHub{firstWakeErr: tc.err}
			st := newWatchRunIfIntegrationStore(t, watch)
			ev := w.ExternalInboxEvent{Key: "event-1", InboxID: "item-1", Ref: ref, Path: []w.ExternalRef{ref}, Summary: "alert", WatchOnly: true}
			st.items[ev.InboxID], _ = json.Marshal(assistant.InboxItem{ID: string(ev.InboxID), Source: string(ref.Provider), ExternalPath: ev.Path})
			st.events[ev.Key] = w.ExternalInboxWork{ExternalInboxEvent: ev, ReceivedAt: time.Now()}

			// Make the same outbox event ready for each pass, preserving the watch and its receipt.
			sweep := func(wantDone bool) {
				t.Helper()
				st.mu.Lock()
				delete(st.done, ev.Key)
				delete(st.readyAt, ev.Key)
				st.mu.Unlock()
				svc := newService(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
				runLoopUntil(t, svc, "watch progress", func() bool {
					st.mu.Lock()
					defer st.mu.Unlock()
					_, saved := st.done[ev.Key]
					return saved
				})
				hit, _ := st.HasExternalWatchHit(t.Context(), watch.ID, ev.Key)
				st.mu.Lock()
				defer st.mu.Unlock()
				got := st.watches[watch.ID]
				if st.done[ev.Key] != wantDone || hit != wantDone {
					t.Fatalf("done=%v hit=%v, want both %v", st.done[ev.Key], hit, wantDone)
				}
				if wantDone {
					if got.Status != w.ExternalWatchCompleted || got.TriggerCount != 1 {
						t.Fatalf("watch after settlement: %+v", got)
					}
				} else if got.Status != w.ExternalWatchActive || got.TriggerCount != 0 || !st.readyAt[ev.Key].After(time.Now()) {
					t.Fatalf("expected rollback and backoff, got %+v ready at %v", got, st.readyAt[ev.Key])
				}
			}
			sweep(!tc.retry)
			if tc.retry {
				sweep(true)
			}
			sweep(true) // Replay after settlement must not wake again.

			hub.mu.Lock()
			defer hub.mu.Unlock()
			calls := hub.wakeAttempts
			if len(calls) == 0 || calls[0].SessionID != "origin" || calls[0].ClientMsgID == "" {
				t.Fatalf("missing original wake: %+v", calls)
			}
			switch {
			case tc.retry:
				if len(calls) != 2 || calls[1] != calls[0] || hub.wakeCalls != 1 {
					t.Fatalf("expected one successful retry of the same send: %+v", calls)
				}
			case tc.fallback:
				if len(calls) != 2 || calls[1].SessionID != "" || hub.wakeCalls != 1 {
					t.Fatalf("expected one new conversation: %+v", calls)
				}
			default:
				if len(calls) != 1 || hub.wakeCalls != 0 {
					t.Fatalf("ambiguous wake was repeated: %+v", calls)
				}
			}
		})
	}
}

func TestExternalWatchRunIfDeduplicatesOnOutboxRetryAndMixedDelays(t *testing.T) {
	ref := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "oc_dedup"}}
	watchImmediate := w.ExternalWatch{
		ID: "watch_imm_dedup",
		ExternalWatchInput: w.ExternalWatchInput{
			Title:       "Immediate gate",
			ExternalRef: ref,
			PreFilter:   w.ExternalPreFilter{Keywords: []string{"alert"}},
			OnMatch:     w.ExternalWatchActionNotify,
			MachineID:   "server",
			SessionID:   "main",
			RunIf:       &w.ExternalWatchRunIf{Command: "check_imm", Timeout: 10, OnError: w.ExternalWatchRunIfErrorSkip},
		},
		Status: w.ExternalWatchActive,
	}
	watchRetryFail := w.ExternalWatch{
		ID: "watch_fail_dedup",
		ExternalWatchInput: w.ExternalWatchInput{
			Title:       "Retryable gate",
			ExternalRef: ref,
			PreFilter:   w.ExternalPreFilter{Keywords: []string{"alert"}},
			OnMatch:     w.ExternalWatchActionNotify,
			MachineID:   "server",
			SessionID:   "main",
			RunIf:       &w.ExternalWatchRunIf{Command: "check_retry", Timeout: 10, OnError: w.ExternalWatchRunIfErrorSkip},
		},
		Status: w.ExternalWatchActive,
	}
	watchDelayed := w.ExternalWatch{
		ID: "watch_del_dedup",
		ExternalWatchInput: w.ExternalWatchInput{
			Title:        "Delayed gate",
			ExternalRef:  ref,
			PreFilter:    w.ExternalPreFilter{Keywords: []string{"alert"}},
			OnMatch:      w.ExternalWatchActionNotify,
			DelaySeconds: 600,
			MachineID:    "server",
			SessionID:    "main",
			RunIf:        &w.ExternalWatchRunIf{Command: "check_del", Timeout: 10, OnError: w.ExternalWatchRunIfErrorSkip},
		},
		Status: w.ExternalWatchActive,
	}

	hub := &watchRunIfIntegrationHub{
		checkResult:     proto.RoutineCheckResult{ExitCode: 0},
		failNotifyWatch: map[w.ExternalWatchID]bool{watchRetryFail.ID: true},
	}
	st := newWatchRunIfIntegrationStore(t, watchImmediate, watchRetryFail, watchDelayed)
	svc := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	ctx, cancel := context.WithCancel(t.Context())
	ran := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		select {
		case <-ran:
		case <-time.After(10 * time.Second):
		}
	})
	go func() {
		defer close(ran)
		svc.Run(ctx)
	}()

	wakeWorker := func(cursor string) {
		t.Helper()
		if err := svc.InboxCollected(ctx, w.InboxRound{Sources: []w.InboxSource{{
			ID:       "lark",
			Migrated: true,
			Things: []connectorwire.InboxThing{{
				Thread:  "chat:oc_dedup",
				Kind:    "group",
				Title:   "Ops room",
				Preview: "routine heartbeat",
				Sender:  "Bob",
				Last:    cursor,
				At:      time.Now().UTC(),
				Extra:   &connectorwire.ThingExtra{Lark: json.RawMessage(`{"account_id":1,"feed_id":"oc_dedup","is_group":true}`)},
			}},
		}}}); err != nil {
			t.Fatalf("wake InboxCollected(%s): %v", cursor, err)
		}
	}

	// Pass 1: collect alert event. Immediate watch succeeds & persists hit receipt; retryable watch fails notify -> outbox retries.
	if err := svc.InboxCollected(ctx, w.InboxRound{Sources: []w.InboxSource{{
		ID:       "lark",
		Migrated: true,
		Things: []connectorwire.InboxThing{{
			Thread:  "chat:oc_dedup",
			Kind:    "group",
			Title:   "Ops room",
			Preview: "critical alert now",
			Sender:  "Alice",
			Last:    "ev_dedup_1",
			At:      time.Now().UTC(),
			Extra:   &connectorwire.ThingExtra{Lark: json.RawMessage(`{"account_id":1,"feed_id":"oc_dedup","is_group":true}`)},
		}},
	}}}); err != nil {
		t.Fatalf("InboxCollected: %v", err)
	}
	var evKey string
	select {
	case evKey = <-st.deferred:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for pass 1 outbox retry deferral")
	}

	hub.mu.Lock()
	if hub.checkByCmd["check_imm"] != 1 || hub.checkByCmd["check_retry"] != 1 || hub.checkByCmd["check_del"] != 0 ||
		hub.notifyByWatch[watchImmediate.ID] != 1 || hub.notifyByWatch[watchRetryFail.ID] != 0 {
		t.Fatalf("pass 1 state: checks=%+v notifies=%+v", hub.checkByCmd, hub.notifyByWatch)
	}
	hub.failNotifyWatch[watchRetryFail.ID] = false
	hub.mu.Unlock()

	// Pass 2 (outbox retry before delay expires): watchImmediate must NOT re-run check_imm;
	// watchRetryFail succeeds; watchDelayed defers outbox until t0+60s.
	st.mu.Lock()
	st.readyAt[evKey] = time.Now().UTC().Add(-time.Second)
	st.mu.Unlock()
	wakeWorker("wake_retry_1")
	select {
	case <-st.deferred:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for delayed watch deferral after retry")
	}

	hub.mu.Lock()
	if hub.checkByCmd["check_imm"] != 1 || hub.checkByCmd["check_retry"] != 2 || hub.checkByCmd["check_del"] != 0 ||
		hub.notifyByWatch[watchImmediate.ID] != 1 || hub.notifyByWatch[watchRetryFail.ID] != 1 || hub.notifyByWatch[watchDelayed.ID] != 0 {
		t.Fatalf("pass 2 state: checks=%+v notifies=%+v", hub.checkByCmd, hub.notifyByWatch)
	}
	hub.mu.Unlock()

	// Pass 3 (delayed watch deadline reached): neither watchImmediate nor watchRetryFail re-runs run_if;
	// watchDelayed runs check_del once, notifies once, and outbox settles.
	st.mu.Lock()
	work := st.events[evKey]
	work.ReceivedAt = time.Now().UTC().Add(-601 * time.Second)
	st.events[evKey] = work
	st.readyAt[evKey] = time.Now().UTC().Add(-time.Second)
	st.mu.Unlock()
	wakeWorker("wake_delay_2")
	deadline := time.After(5 * time.Second)
	for {
		select {
		case settledKey := <-st.settled:
			if settledKey == evKey {
				goto settledOK
			}
		case <-deadline:
			t.Fatal("timed out waiting for delayed watch pass to settle")
		}
	}
settledOK:

	hub.mu.Lock()
	if hub.checkByCmd["check_imm"] != 1 || hub.checkByCmd["check_retry"] != 2 || hub.checkByCmd["check_del"] != 1 ||
		hub.notifyByWatch[watchImmediate.ID] != 1 || hub.notifyByWatch[watchRetryFail.ID] != 1 || hub.notifyByWatch[watchDelayed.ID] != 1 {
		t.Fatalf("pass 3 state: checks=%+v notifies=%+v", hub.checkByCmd, hub.notifyByWatch)
	}
	hub.mu.Unlock()
}

func TestExternalWatchDelayedFiresWhenResumingAdmittedHumanPlanWithEmptyGateTier(t *testing.T) {
	ref := w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "oc_human_resumed"}}
	delayedWatch := w.ExternalWatch{
		ID: "watch_resumed_delay",
		ExternalWatchInput: w.ExternalWatchInput{
			Title:        "Delayed Human Alert",
			ExternalRef:  ref,
			PreFilter:    w.ExternalPreFilter{Keywords: []string{"disk"}},
			OnMatch:      w.ExternalWatchActionNotify,
			DelaySeconds: 60,
			MachineID:    "server",
			SessionID:    "main",
			RunIf:        &w.ExternalWatchRunIf{Command: "check_human_delay", Timeout: 10, OnError: w.ExternalWatchRunIfErrorSkip},
		},
		Status: w.ExternalWatchActive,
	}
	hub := &watchRunIfIntegrationHub{
		checkResult: proto.RoutineCheckResult{ExitCode: 0},
	}
	st := newWatchRunIfIntegrationStore(t, delayedWatch)
	// Seed a Lark human group chat inbox item that was already model-triaged as TierAction:
	// externalDispatch.Gate (inbox_external_worker.go:188) intentionally returns "" for human
	// conversations (mail/Lark/chat/group), so only PendingWatches preserves delayed watch dispatch.
	itemID := w.ExternalInboxItemID("lark:chat:oc_human_resumed")
	rawItem, _ := json.Marshal(map[string]any{
		"id":            string(itemID),
		"source":        "lark",
		"kind":          "group",
		"title":         "Ops Room",
		"preview":       "disk usage critical",
		"sender":        "Alice",
		"last":          "msg-1",
		"tier":          "action",
		"triaged_at":    "msg-1",
		"triage_rev":    1,
		"triaged_by":    "model",
		"external_path": []w.ExternalRef{ref},
	})
	st.items[itemID] = rawItem
	evKey := "lark:ev_resumed_human_1"
	todoTarget := w.ExternalInboxTarget{Kind: w.ExternalTargetTodo, ID: "todo_already_delivered"}
	pending := true
	st.events[evKey] = w.ExternalInboxWork{
		ExternalInboxEvent: w.ExternalInboxEvent{
			Key:       evKey,
			Ref:       ref,
			EventID:   "msg-1",
			Path:      []w.ExternalRef{ref},
			InboxID:   itemID,
			Cursor:    "msg-1",
			Title:     "Ops Room",
			Summary:   "disk usage critical",
			Kind:      "group",
			Senders:   []string{"Alice"},
			WatchOnly: false,
		},
		ReceivedAt: time.Now().UTC().Add(-61 * time.Second),
		Plan: &w.ExternalInboxPlan{
			Admitted:       true,
			PendingWatches: &pending,
			Owner: &w.ExternalInboxDelivery{
				Target:    todoTarget,
				Scope:     todoTarget,
				Delivered: true,
			},
		},
	}
	st.readyAt[evKey] = time.Now().UTC().Add(-time.Second)

	svc := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	ctx, cancel := context.WithCancel(t.Context())
	ran := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		select {
		case <-ran:
		case <-time.After(10 * time.Second):
		}
	})
	go func() {
		defer close(ran)
		svc.Run(ctx)
	}()

	select {
	case settledKey := <-st.settled:
		if settledKey != evKey {
			t.Fatalf("settled key = %q, want %q", settledKey, evKey)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for resumed human plan with delayed watch to settle")
	}

	hub.mu.Lock()
	if hub.checkByCmd["check_human_delay"] != 1 || hub.notifyByWatch[delayedWatch.ID] != 1 {
		t.Fatalf("delayed watch missed on resumed human plan: checks=%+v notifies=%+v", hub.checkByCmd, hub.notifyByWatch)
	}
	hub.mu.Unlock()
	st.mu.Lock()
	if st.feedCalls != 0 {
		t.Fatalf("already-delivered owner plan re-delivered on resume: feedCalls=%d", st.feedCalls)
	}
	if plan := st.events[evKey].Plan; plan == nil || plan.PendingWatches == nil || *plan.PendingWatches {
		t.Fatalf("PendingWatches not explicitly cleared after completion: %+v", plan)
	}
	st.mu.Unlock()
}

func TestExternalWatchDelayedRecoversFromPreUpgradeHumanPlanWithEmptyGateTier(t *testing.T) {
	ref := w.ExternalRef{
		Provider:  "lark",
		Container: w.ExternalRefNode{Kind: "chat", ID: "oc_human_pre_upgrade"},
	}
	delayedWatch := w.ExternalWatch{
		ID: "watch_human_pre_upgrade_delay",
		ExternalWatchInput: w.ExternalWatchInput{
			Title:        "Delayed escalation after upgrade",
			ExternalRef:  ref,
			PreFilter:    w.ExternalPreFilter{Keywords: []string{"disk"}},
			OnMatch:      w.ExternalWatchActionNotify,
			DelaySeconds: 60,
			MachineID:    "node_test",
			SessionID:    "main",
			RunIf:        &w.ExternalWatchRunIf{Command: "check_pre_upgrade_delay", Timeout: 10, OnError: w.ExternalWatchRunIfErrorSkip},
		},
		Status: w.ExternalWatchActive,
	}
	hub := &watchRunIfIntegrationHub{
		checkResult: proto.RoutineCheckResult{ExitCode: 0},
	}
	st := newWatchRunIfIntegrationStore(t, delayedWatch)
	itemID := w.ExternalInboxItemID("lark:chat:oc_human_pre_upgrade")
	rawItem, _ := json.Marshal(map[string]any{
		"id":            string(itemID),
		"source":        "lark",
		"kind":          "group",
		"title":         "Ops Room",
		"preview":       "disk usage critical",
		"sender":        "Alice",
		"last":          "msg-1",
		"tier":          "action",
		"triaged_at":    "msg-1",
		"triage_rev":    1,
		"triaged_by":    "model",
		"external_path": []w.ExternalRef{ref},
	})
	st.items[itemID] = rawItem

	// Unmarshal from pre-upgrade JSON without pending_watches so PendingWatches is nil.
	var legacyPlan w.ExternalInboxPlan
	if err := json.Unmarshal([]byte(`{"admitted":true,"owner":{"target":{"id":"todo_pre_upgrade","kind":"todo"},"scope":{"id":"todo_pre_upgrade","kind":"todo"},"delivered":true}}`), &legacyPlan); err != nil {
		t.Fatalf("unmarshal legacy plan: %v", err)
	}
	evKey := "lark:ev_pre_upgrade_human_1"
	st.events[evKey] = w.ExternalInboxWork{
		ExternalInboxEvent: w.ExternalInboxEvent{
			Key:       evKey,
			Ref:       ref,
			EventID:   "msg-1",
			Path:      []w.ExternalRef{ref},
			InboxID:   itemID,
			Cursor:    "msg-1",
			Title:     "Ops Room",
			Summary:   "disk usage critical",
			Kind:      "group",
			Senders:   []string{"Alice"},
			WatchOnly: false,
		},
		ReceivedAt: time.Now().UTC().Add(-61 * time.Second),
		Plan:       &legacyPlan,
	}
	st.readyAt[evKey] = time.Now().UTC().Add(-time.Second)

	svc := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	ctx, cancel := context.WithCancel(t.Context())
	ran := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		select {
		case <-ran:
		case <-time.After(10 * time.Second):
		}
	})
	go func() {
		defer close(ran)
		svc.Run(ctx)
	}()

	select {
	case settledKey := <-st.settled:
		if settledKey != evKey {
			t.Fatalf("settled key = %q, want %q", settledKey, evKey)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for pre-upgrade human plan with delayed watch to settle")
	}

	hub.mu.Lock()
	if hub.checkByCmd["check_pre_upgrade_delay"] != 1 || hub.notifyByWatch[delayedWatch.ID] != 1 {
		t.Fatalf("pre-upgrade delayed watch missed: checks=%+v notifies=%+v", hub.checkByCmd, hub.notifyByWatch)
	}
	hub.mu.Unlock()
	st.mu.Lock()
	if st.feedCalls != 0 {
		t.Fatalf("already-delivered owner re-delivered on pre-upgrade resume: feedCalls=%d", st.feedCalls)
	}
	if plan := st.events[evKey].Plan; plan == nil || plan.PendingWatches == nil || *plan.PendingWatches {
		t.Fatalf("PendingWatches not explicitly false after completion: %+v", plan)
	}
	st.mu.Unlock()
}
