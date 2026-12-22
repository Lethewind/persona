//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestPluginChannelRecoversCommittedAdmission(t *testing.T) {
	dsn := newMigratedDatabase(t, db.ManagerSet)
	firstStore := openChannelDB(t, dsn)
	before, _, _ := admissionChannelService(t, true, firstStore)
	accepted, err := before.admitChannelMessage(t.Context(), "examplechat", channel.Message{
		ID: "queued", Thread: "topic", Text: "Recover this message.", DefaultTags: []string{"recovered"}, MachineID: "worker",
	}, "")
	if err != nil || accepted == nil {
		t.Fatalf("admission failed: %v", err)
	}
	firstStore.Close()

	store := openChannelDB(t, dsn)
	after, f, node := admissionChannelService(t, true, store)
	f.setSessions("worker")
	close(node.release)
	after.channelsReconnected(t.Context())
	waitAdmissionDrained(t, after)
	if row := channelReceipt(t, store, accepted.seq); row.State != assistantwire.ChannelDelivered || f.sent() != 1 ||
		boundThread(after, "topic") == "" || len(f.sessions["worker"]) != 1 {
		t.Fatalf("recovered receipt state %q, sent %d", row.State, f.sent())
	}
	requireChannelTags(t, after, boundThread(after, "topic"), "recovered")
}

func TestPluginChannelReplyRecoversLatestAnchorPostgres(t *testing.T) {
	dsn := newMigratedDatabase(t, db.ManagerSet)
	store := openChannelDB(t, dsn)
	before, _, node := admissionChannelService(t, true, store)
	close(node.release)
	first := channel.Message{ID: "first", ChatID: "group", TopicID: "first", Thread: "topic", Text: "Start."}
	receiveDBAdmission(t, before, first)
	waitAdmissionDrained(t, before)
	session := boundThread(before, first.Thread)
	latest := channel.Message{ID: "second", ChatID: first.ChatID, TopicID: first.ID, Thread: first.Thread, Text: "Continue."}
	receiveDBAdmission(t, before, latest)
	waitAdmissionDrained(t, before)
	for _, group := range []string{"group-a", "group-b"} {
		receiveDBAdmission(t, before, channel.Message{ID: "request-" + group, ChatID: group, ChatKind: channel.ChatKindGroup, Text: "Start."})
	}
	waitAdmissionDrained(t, before)
	store.Close()

	store = openChannelDB(t, dsn)
	after, hub, _ := admissionChannelService(t, true, store)
	registerAssistantSession(hub, session)
	after.channelsReconnected(t.Context())
	var state channelsState
	if _, err := store.Setting(t.Context(), channelsStateKey, &state); err != nil {
		t.Fatal(err)
	}
	anchor, found := state.ChannelAnchor.Lookup("server", session)
	if !found || anchor.Contribution != "examplechat" || anchor.ReplyTo != latest.ID || string(anchor.TopicID) != first.ID || string(anchor.ChatID) != first.ChatID {
		t.Fatalf("recovered channel anchor: %+v", anchor)
	}
	sent := map[string]channel.SendParams{}
	hub.answerApp(AppChannels, ChannelsSend, func(raw json.RawMessage) (any, error) {
		var reply channel.SendParams
		if err := json.Unmarshal(raw, &reply); err != nil {
			return nil, err
		}
		sent[reply.Text] = reply
		return struct{}{}, nil
	})
	result := after.mcpCall(t.Context(), "server", session, channelroute.ReplyTool, json.RawMessage(`{"text":"Result after restart"}`), true)
	if reply := sent["Result after restart"]; result.IsError || reply.ReplyTo != latest.ID || reply.Ref == "" {
		t.Fatalf("reply after restart: %+v, send: %+v", result, sent)
	}
	if result := after.mcpCall(t.Context(), "server", "m1", channelroute.ReplyTool, json.RawMessage(`{"text":"Ambiguous"}`), true); !result.IsError || len(sent) != 1 {
		t.Fatalf("unscoped reply escaped after restart: %+v, send: %+v", result, sent)
	}
	var calls sync.WaitGroup
	for _, message := range []string{"request-group-a", "request-group-b"} {
		calls.Go(func() {
			args, _ := json.Marshal(map[string]string{"text": message, "anchor": channelroute.AnchorID("examplechat", message), "ref": "final"})
			if result := after.mcpCall(t.Context(), "server", "m1", channelroute.ReplyTool, args, true); result.IsError {
				t.Errorf("reply for %s after restart: %+v", message, result)
			}
		})
	}
	calls.Wait()
	firstGroup, secondGroup := sent["request-group-a"], sent["request-group-b"]
	if firstGroup.ReplyTo != "request-group-a" || secondGroup.ReplyTo != "request-group-b" || firstGroup.Ref == secondGroup.Ref {
		t.Fatalf("cross-chat replies after restart: %+v", sent)
	}
}

func TestPluginChannelCrashReplaysTopicInOrder(t *testing.T) {
	dsn := newMigratedDatabase(t, db.ManagerSet)
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, bin, "-test.run=^TestPluginChannelAdmissionCrashHelper$")
	child.Env = append(os.Environ(), "PERSONA_CHANNEL_CRASH_TEST_DSN="+dsn)
	out, err := child.CombinedOutput()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != channelAdmissionCrashExit {
		t.Fatalf("the assistant did not crash after signing for the queue: %v\n%s", err, out)
	}
	store := openChannelDB(t, dsn)
	pending, err := store.PendingChannelAdmissions(t.Context())
	if err != nil || len(pending) != 5 {
		t.Fatalf("restore queue: %v, %v", pending, err)
	}
	topic := pending[0].Topic
	for i, want := range []string{"first", "bridge", "reset", "after", "failure"} {
		row := channelReceipt(t, store, pending[i].Seq)
		if row.State != assistantwire.ChannelAccepted || row.Topic == "" || row.Topic != topic || row.Generation != 1 || row.MessageID != want {
			t.Fatalf("queued receipt %d = %q, %q, generation %d, topic %q", i, row.MessageID, row.State, row.Generation, row.Topic)
		}
		var payload channelAdmissionPayload
		if err := json.Unmarshal(row.Payload, &payload); err != nil || payload.Message.ID != want || payload.Action != "original-owner-action" {
			t.Fatalf("pending message %q did not retain its payload and action: %v", want, err)
		}
	}

	after, f, node := admissionChannelService(t, true, store)
	close(node.release)
	var notes []string
	var notesMu sync.Mutex
	f.answerApp(AppChannels, ChannelsSend, func(raw json.RawMessage) (any, error) {
		var p struct {
			ReplyTo string `json:"reply_to"`
		}
		_ = json.Unmarshal(raw, &p)
		notesMu.Lock()
		notes = append(notes, p.ReplyTo)
		notesMu.Unlock()
		return map[string]any{}, nil
	})
	f.answerNode(DeviceSessionSendOnce, func(_ string, raw json.RawMessage) (any, error) {
		if strings.Contains(string(raw), "examplechat-failure") {
			return nil, errors.New("synthetic node refusal")
		}
		return map[string]any{}, nil
	})
	// Live ingress reaches the new process before its reconnect hook. It must
	// reserve behind the restored tail, even when an upstream retry comes first.
	receiveDBAdmission(t, after, channel.Message{ID: "bridge", Thread: testLegacyThreadKey, Text: "duplicate text"})
	arrival := testDualThreadMessage()
	arrival.Thread, arrival.ID, arrival.Text = "", "new-arrival", "New arrival."
	receiveDBAdmission(t, after, arrival)
	after.channelsReconnected(t.Context())
	waitAdmissionDrained(t, after)
	after.recoverChannelAdmissions(t.Context())
	for i, want := range []assistantwire.ChannelAdmissionState{assistantwire.ChannelDelivered, assistantwire.ChannelDelivered, assistantwire.ChannelDelivered, assistantwire.ChannelDelivered, assistantwire.ChannelFailed} {
		row := channelReceipt(t, store, pending[i].Seq)
		wantGeneration := uint64(1)
		if i >= 2 {
			wantGeneration = 2
		}
		if row.State != want || row.Generation != wantGeneration || row.Payload != nil || row.Checkpoint != nil {
			t.Fatalf("receipt %q: state %q, generation %d, payload retained %t", row.MessageID, row.State, row.Generation, row.Payload != nil)
		}
	}
	notesMu.Lock()
	gotNotes := slices.Clone(notes)
	notesMu.Unlock()
	if !slices.Equal(gotNotes, []string{"failure"}) {
		t.Fatalf("failure notices = %v", gotNotes)
	}
	if fromLegacy, fromStructured := boundThread(after, testLegacyThreadKey), boundThread(after, testTopicThreadKey); fromLegacy != "s2" || fromStructured != fromLegacy {
		t.Fatalf("topic bindings after reset = %q and %q", fromLegacy, fromStructured)
	}
	var order []string
	f.mu.Lock()
	for _, call := range f.calls {
		var params struct {
			Text        string `json:"text"`
			SessionID   string `json:"session_id"`
			ClientMsgID string `json:"client_msg_id"`
		}
		if call.Method != DeviceAssistantSend && call.Method != DeviceSessionSendOnce {
			continue
		}
		_ = json.Unmarshal(call.Params, &params)
		if call.Method == DeviceAssistantSend {
			switch {
			case strings.Contains(params.Text, "First request."):
				order = append(order, "first")
			case strings.Contains(params.Text, "Fresh request.") && !strings.Contains(params.Text, "/new"):
				order = append(order, "reset")
			default:
				order = append(order, "unexpected start")
			}
		} else {
			order = append(order, params.ClientMsgID+"@"+params.SessionID)
		}
	}
	f.mu.Unlock()
	want := []string{"first", "examplechat-bridge@s1", "reset", "examplechat-after@s2", "examplechat-failure@s2", "examplechat-new-arrival@s2"}
	if !slices.Equal(order, want) {
		t.Fatalf("node call order = %v, want %v", order, want)
	}
}

const channelAdmissionCrashExit = 42

func TestPluginChannelAdmissionCrashHelper(t *testing.T) {
	dsn := os.Getenv("PERSONA_CHANNEL_CRASH_TEST_DSN")
	if dsn == "" {
		return
	}
	s, _, node := admissionChannelService(t, true, openChannelDB(t, dsn))
	receiveDBAdmission(t, s, channel.Message{ID: "first", Thread: testLegacyThreadKey, Text: "First request."})
	waitChannelTestSignal(t, node.entered)
	m := testDualThreadMessage()
	m.ID, m.Text = "bridge", "Bridge request."
	receiveDBAdmission(t, s, m)
	m.Thread, m.ID, m.Text = "", "reset", "/new Fresh request."
	receiveDBAdmission(t, s, m)
	m.ID, m.Text = "after", "After the reset."
	receiveDBAdmission(t, s, m)
	m.ID, m.Text = "failure", "Fail with an explicit receipt."
	receiveDBAdmission(t, s, m)
	os.Exit(channelAdmissionCrashExit) // no worker or database cleanup in the old assistant
}

func TestPluginChannelAdmissionRollsBackReceiptAndAliases(t *testing.T) {
	freshDatabases(t) // adds a constraint that refuses a write
	dsn := newMigratedDatabase(t, db.ManagerSet)
	store := openChannelDB(t, dsn)
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	s, _, node := admissionChannelService(t, true, store)
	if _, err := conn.Exec(t.Context(), "ALTER TABLE settings ADD CONSTRAINT refuse_channel_state CHECK (key <> 'channels.state')"); err != nil {
		t.Fatal(err)
	}
	m := channel.Message{ID: "retry", Text: "Try again.", Thread: "topic"}
	raw, _ := json.Marshal(m)
	request := ChannelReceive{Channel: "examplechat", Message: raw}
	var retry *rpc.Error
	if err := s.ChannelReceive(t.Context(), request); !errors.As(err, &retry) || retry.Code != CodeTryAgain {
		t.Fatalf("rolled-back receipt was acknowledged: %v", err)
	}
	if seen, err := store.HasChannelAdmission(t.Context(), request.Channel, m.ID); err != nil || seen {
		t.Fatalf("failed acceptance left a receipt: %t, %v", seen, err)
	}
	var prefs map[string]*channelPrefs
	if found, err := store.Setting(t.Context(), channelsKey, &prefs); err != nil || found {
		t.Fatalf("failed acceptance left an alias: %t, %v", found, err)
	}
	if _, err := conn.Exec(t.Context(), "ALTER TABLE settings DROP CONSTRAINT refuse_channel_state"); err != nil {
		t.Fatal(err)
	}
	if err := s.ChannelReceive(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	waitChannelTestSignal(t, node.entered)
	close(node.release)
	waitAdmissionDrained(t, s)
}

func TestPluginChannelReplaysDeliveryCheckpoint(t *testing.T) {
	for _, kind := range []string{"first turn after reset", "continuation"} {
		t.Run(kind, func(t *testing.T) {
			dsn := newMigratedDatabase(t, db.ManagerSet)
			store := openChannelDB(t, dsn)
			blocked := &blockedChannelSettlement{channelAdmissionStore: store, reached: make(chan int64, 1)}
			f, node := newThreadAdmissionHub(true)
			close(node.release)
			hub := &channelReceiptTestHub{threadAdmissionHub: node, results: make(map[string]json.RawMessage)}
			service := func(st Store) *Service {
				return withSettings(t, f, New(Options{Hub: &hubOver{Hub: f, deviceCall: hub.deviceCall}, Store: func() Store { return st }, Logf: testLogf(t)}))
			}
			registerAssistantSession(f, "prior")
			if err := store.PutSetting(t.Context(), channelsKey, map[string]channelPrefs{
				"examplechat": {Threads: map[string]*channelThread{
					"topic": {MachineID: "server", SessionID: "prior", At: time.Now()},
				}},
			}); err != nil {
				t.Fatal(err)
			}
			before := service(blocked)
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			before.running.Store(&ctx)
			m := channel.Message{ID: "one", Thread: "topic", Text: "A follow-up."}
			want, generation := "prior", uint64(1)
			if kind == "first turn after reset" {
				m.Text, want, generation = "/new A first turn.", "s1", 2
			}
			receiveDBAdmission(t, before, m)
			var seq int64
			select {
			case seq = <-blocked.reached:
			case <-time.After(5 * time.Second):
				t.Fatal("the node did not take the message")
			}
			stop()
			waitAdmissionDrained(t, before)
			row := channelReceipt(t, store, seq)
			if row.State != assistantwire.ChannelAccepted || row.Generation != generation || len(row.Checkpoint) == 0 {
				t.Fatalf("interrupted commit left receipt %q, generation %d, checkpoint=%t", row.State, row.Generation, len(row.Checkpoint) > 0)
			}

			after := service(openChannelDB(t, dsn))
			after.channelsReconnected(t.Context())
			waitAdmissionDrained(t, after)
			row = channelReceipt(t, store, seq)
			if row.State != assistantwire.ChannelDelivered || row.Generation != generation || boundThread(after, "topic") != want {
				t.Fatalf("recovered receipt %q, generation %d, binding %q", row.State, row.Generation, boundThread(after, "topic"))
			}
			if runs := after.channelRuns("examplechat"); len(runs) != 1 || runs[0].SessionID != want || runs[0].ReplyTo != m.ID {
				t.Fatalf("recovered run: %+v", runs)
			}
			after.chans.mu.Lock()
			anchor, found := after.chans.st.ChannelAnchor.Lookup("server", want)
			after.chans.mu.Unlock()
			if !found || anchor.ReplyTo != m.ID || anchor.TopicID != "" {
				t.Fatalf("recovered checkpoint anchor: %+v", anchor)
			}
			receiveDBAdmission(t, after, m)
			waitAdmissionDrained(t, after)
			f.mu.Lock()
			executions := len(f.sends) + len(f.sentOnce)
			f.mu.Unlock()
			hub.mu.Lock()
			replays := hub.replays
			hub.mu.Unlock()
			if executions != 1 || replays != 1 {
				t.Fatalf("node executions = %d, receipt replays = %d", executions, replays)
			}
		})
	}
}

type blockedChannelSettlement struct {
	channelAdmissionStore
	reached chan int64
}

func (s *blockedChannelSettlement) UpdateChannelAdmission(ctx context.Context, row db.ChannelAdmission, settings map[string]any, expected map[string]int64) (bool, error) {
	if row.State != assistantwire.ChannelDelivered {
		return s.channelAdmissionStore.UpdateChannelAdmission(ctx, row, settings, expected)
	}
	s.reached <- row.Seq
	<-ctx.Done()
	return false, ctx.Err()
}

// The node/hub survive an assistant restart and return the authoritative
// response only when the same execution identity is reused.
type channelReceiptTestHub struct {
	threadAdmissionHub *threadAdmissionHub
	mu                 sync.Mutex
	results            map[string]json.RawMessage
	replays            int
}

func (h *channelReceiptTestHub) deviceCall(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
	var key string
	switch call.Method {
	case assistantwire.DeviceChannelStart:
		var p assistantwire.ChannelStartRequest
		_ = json.Unmarshal(call.Params, &p)
		if p.ID != "" {
			key = p.Epoch + "/" + string(p.ID)
		}
	case DeviceSessionSendOnce:
		var p struct {
			ID string `json:"client_msg_id"`
		}
		_ = json.Unmarshal(call.Params, &p)
		key = p.ID
	}
	if key == "" {
		return h.threadAdmissionHub.deviceCall(ctx, call)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	key = call.Device + "/" + key
	if raw, ok := h.results[key]; ok {
		h.replays++
		return raw, nil
	}
	raw, err := h.threadAdmissionHub.deviceCall(ctx, call)
	if err == nil {
		h.results[key] = raw
	}
	return raw, err
}

func waitChannelTestSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal("the channel worker did not reach its checkpoint")
	}
}

// Keep only the adapter for private delivery and cache state in the manager test binary.
func channelManagerForGroups(t *testing.T, gate *grouptest.AdmissionGate, aliases bool) grouptest.ChannelManager {
	t.Helper()
	s, f, node := admissionChannelService(t, true, gate)
	if aliases {
		s.devs = grouptest.Inventory("server", "m1").Fleet("server", "old-server")
	}
	t.Cleanup(func() { _ = s.forgetChannelTurns("examplechat") })
	admit := func(id, thread string, tags ...string) grouptest.PendingTurn {
		t.Helper()
		a, err := s.admitChannelMessage(t.Context(), "examplechat", channel.Message{ID: id, Thread: thread, Text: "Request " + id, DefaultTags: tags}, "")
		if err != nil || a == nil {
			t.Fatalf("admit %q: %v", id, err)
		}
		d := &channelDelivery{store: a.store, sequence: a.seq, key: a.reservation.Key()}
		return grouptest.PendingTurn{Sequence: a.seq, Settle: func() error { return s.deliverChannelAdmission(t.Context(), d) }, Dispatch: func() {
			d.row = channelReceipt(t, gate, d.sequence)
			run, err := s.executeChannelAdmission(t.Context(), s.storedThreadBindingForTest("examplechat", thread), d)
			if err != nil || run == nil || run.MachineID != "server" || run.SessionID != "s1" || node.starts.Load() != 1 {
				t.Fatalf("first turn did not reach the node once: run=%+v err=%v starts=%d", run, err, node.starts.Load())
			}
			d.result = &channelDeliveryResult{state: assistantwire.ChannelDelivered, run: run}
		}}
	}
	return grouptest.ChannelManager{
		Handler: s, Admit: admit, Release: node.release, Entered: node.entered, Starts: &node.starts, Cached: s.tags.Cached, Changed: errChannelAdmissionChanged,
		Configure: func(groups []assistantwire.ConversationGroup) {
			setSettings(t, s, func(p *Settings) {
				p.ConversationGroups = slices.Clone(groups)
				p.ConversationTagFilters = []string{"old"}
			})
		},
		ProfileLocked: func() bool {
			if !s.prefs.change.TryLock() {
				return true
			}
			s.prefs.change.Unlock()
			return false
		},
		RetryCause: func(err error) error {
			var retry channelDeliveryRetry
			if errors.As(err, &retry) {
				return retry.error
			}
			return nil
		},
		Deletion: func(machine, id string) any {
			return deletedConversation{Machine: machine, ID: id, At: time.Now().UTC()}
		},
		CheckCheckpoint: func(before, after, payload string) {
			var oldCP, newCP channelDeliveryCheckpoint
			var p channelAdmissionPayload
			if json.Unmarshal([]byte(before), &oldCP) != nil || json.Unmarshal([]byte(after), &newCP) != nil || json.Unmarshal([]byte(payload), &p) != nil || oldCP.Turn == nil || newCP.Turn == nil || oldCP.Turn.Start == nil || newCP.Turn.Start == nil {
				t.Fatal("missing or unreadable first-turn checkpoint")
			}
			if !slices.Equal(p.Message.DefaultTags, []string{"new", "ordinary", "other"}) || !slices.Equal(newCP.Turn.Start.DefaultTags, p.Message.DefaultTags) || oldCP.Turn.Start.ID != newCP.Turn.Start.ID || oldCP.Turn.Start.ID == "" {
				t.Fatal("rename did not fence both old-format inputs and preserve execution identity")
			}
		},
		SeedThread: func() {
			registerAssistantSession(f, "s1")
			if !s.seedThreadBinding("examplechat", "topic", "server", "s1") {
				t.Fatal("could not seed the bound conversation")
			}
			if err := admit("older", "topic").Settle(); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, func() bool { _, live := s.channelRunByID("examplechat_older"); return live != nil })
		},
		CheckRuns: func(fold bool, checkOwner func(*channel.Run)) {
			if runs := s.channelRuns("examplechat"); len(runs) != 1 {
				t.Fatalf("retry left %d reply owners in memory, want one", len(runs))
			} else {
				checkOwner(&runs[0])
			}
			if got := boundThread(s, "topic"); got != "s1" {
				t.Errorf("in-memory binding = %q, want s1", got)
			}
			if fold {
				waitUntil(t, func() bool {
					s.chans.mu.Lock()
					defer s.chans.mu.Unlock()
					return s.chans.live["examplechat_older"] == nil
				})
			}
			waitUntil(t, func() bool {
				_, live := s.channelRunByID("examplechat_lost")
				return live != nil
			})

			f.mu.Lock()
			defer f.mu.Unlock()
			var ids []string
			for _, call := range f.sentOnce {
				id, _ := call["client_msg_id"].(string)
				ids = append(ids, id)
			}
			if fold && (node.starts.Load() != 0 || !slices.Equal(ids, []string{"examplechat-older", "examplechat-lost"})) || !fold && (node.starts.Load() != 1 || len(ids) != 0) {
				t.Fatalf("duplicate or missing node dispatch: starts=%d continuation IDs=%v", node.starts.Load(), ids)
			}
		},
	}
}
func TestChannelDefaultsPostgresRename(t *testing.T) {
	grouptest.CheckDefaultsRename(t, channelManagerForGroups)
}
func TestChannelSettlementPostgresLostCommitAndRead(t *testing.T) {
	grouptest.CheckLostSettlement(t, channelManagerForGroups)
}
func TestChannelDefaultsPostgresDeletionWins(t *testing.T) {
	grouptest.CheckDeletionWins(t, channelManagerForGroups)
}

func TestChannelSettlementPostgresFirstInsertRolledBack(t *testing.T) {
	store := openChannelDB(t, newMigratedDatabase(t, db.ManagerSet))
	s, _, _ := admissionChannelService(t, true, store)
	c := &s.chans
	c.mu.Lock()
	// A lost COMMIT on the very first insert can leave no row. Missing state
	// after an existing revision, on the other hand, cannot prove rollback.
	c.settlement = &channelSettlementFence{before: 1}
	c.stLoaded = false
	blocked := !s.recoverChannelSettlementLocked(t.Context()) && c.settlement != nil && !c.stLoaded
	c.settlement = &channelSettlementFence{before: 0}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	onError := !s.recoverChannelSettlementLocked(cancelled) && c.settlement != nil && !c.stLoaded
	s.loadChannelStateLocked(t.Context())
	recovered := c.stLoaded && c.settlement == nil && len(c.st.Runs) == 0 && len(c.st.ChannelAnchor) == 0
	c.mu.Unlock()
	if !blocked || !onError || !recovered {
		t.Fatalf("missing prior row blocked=%t, failed read blocked=%t, first rollback recovered=%t", blocked, onError, recovered)
	}
	next, err := s.admitChannelMessage(t.Context(), "examplechat", channel.Message{
		ID: "after-rollback", Thread: "topic", Text: "Next message", MachineID: "worker",
	}, "")
	if err != nil || next == nil {
		t.Fatalf("next admission after rollback: %v", err)
	}
}
