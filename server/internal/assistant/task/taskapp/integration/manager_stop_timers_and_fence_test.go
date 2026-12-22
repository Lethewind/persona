package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

func registerAskCard(t *testing.T, s *assistant.Service, hub *stopGateHub, ix proto.Interaction) func() {
	t.Helper()
	ready := make(chan struct{})
	var once sync.Once
	hub.hookMu.Lock()
	prev := hub.onTell
	hub.onTell = func(event string, params any) {
		if event == assistantwire.EventFleetInteraction {
			if fi, ok := params.(assistantwire.FleetInteraction); ok && fi.Interaction.ID == ix.ID {
				once.Do(func() { close(ready) })
			}
		}
		if prev != nil {
			prev(event, params)
		}
	}
	hub.hookMu.Unlock()
	askCtx, cancelAsk := context.WithCancel(t.Context())
	t.Cleanup(cancelAsk)
	go func() { _, _ = s.AskCard(askCtx, ix) }()
	waitChan(t, "AskCard registered "+ix.ID, 5*time.Second, ready)
	return cancelAsk
}

func feishuReadyStatusJSON() json.RawMessage {
	raw, _ := json.Marshal(assistantwire.FeishuStatus{
		Ready:    true,
		Enabled:  true,
		Owner:    "ou_owner",
		PairedAt: time.Unix(100, 0),
		Features: assistantwire.FeishuFeatures{Main: true, Reports: true, ReportSteps: true, Cards: true, Agents: true},
	})
	return raw
}

// TestManagerStopDisarmsReportTimersAndCancelsPostReportAsks proves that reports.go disarms pending report timers on
// stop, refuses requeueReports timers after stop, and cancels in-flight postReportAsks with the stop context.
func TestManagerStopDisarmsReportTimersAndCancelsPostReportAsks(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	t.Run("disarms_pending_timer_and_blocks_requeue", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		hub := newStopGateHub(t)
		s0 := newStopGateService(t, hub, database, nil, nil)
		todoID := createStopGateTodo(t, s0, hub, "01a27901-rpt-a", "Report timer disarm task")
		s0.Close()
		_ = todoID

		var postStopPosts atomic.Int64
		var stoppedFlag atomic.Bool
		postEntered, postRelease := make(chan struct{}), make(chan struct{})
		var enteredOnce, releaseOnce sync.Once
		rel := func() { releaseOnce.Do(func() { close(postRelease) }) }
		t.Cleanup(rel)

		ix := proto.Interaction{
			ID: "ix-rpt-requeue-1", MachineID: "box", SessionID: "01a27901-rpt-a",
			Kind: "question", Questions: []proto.Question{{Question: "Proceed with migration?", Options: []proto.QuestionOption{{Label: "Yes"}}}},
			CreatedAt: time.Now().UTC(),
		}
		hub.hookMu.Lock()
		hub.onDeviceCall = func(ctx context.Context, p assistant.DeviceCall) (bool, json.RawMessage, error) {
			if p.Method == assistantwire.DeviceInteractionsList {
				raw, _ := json.Marshal(map[string]any{"interactions": []proto.Interaction{ix}})
				return true, raw, nil
			}
			return false, nil, nil
		}
		hub.onAppCall = func(ctx context.Context, p assistant.AppCall) (bool, json.RawMessage, error) {
			if p.AppID == assistantwire.AppFeishu {
				switch p.Method {
				case assistantwire.FeishuStatusGet:
					return true, feishuReadyStatusJSON(), nil
				case assistantwire.FeishuPost:
					if stoppedFlag.Load() {
						postStopPosts.Add(1)
					}
					enteredOnce.Do(func() { close(postEntered) })
					select {
					case <-ctx.Done():
						return true, nil, ctx.Err()
					case <-postRelease:
						return true, nil, errors.New("transport failed")
					}
				}
			}
			return false, nil, nil
		}
		hub.hookMu.Unlock()

		s1 := newStopGateService(t, hub, database, &testTaskTimings{
			ReportDelay: 15 * time.Millisecond,
			ReportRetry: 15 * time.Millisecond,
		}, nil)
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))

		// Put ix into s1's live fleet interactions via AskCard and wait for registration so taskWaits is deterministic.
		cancelAsk := registerAskCard(t, s1, hub, ix)
		defer cancelAsk()
		waitRow := rr5Codex("01a27901-rpt-a", "box", "Parent", proto.StatusIdle, proto.StateNeedsYou, time.Now().UTC(), 15)
		waitRow.PendingInteractions = 1
		hub.setSessions("box", waitRow)
		rr5NodeSessions(s1, "box", waitRow)
		s1.InteractionRaised(t.Context(), assistant.InteractionRaised{Interaction: ix})
		s1.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: ix})
		waitChan(t, "sendReports FeishuPost", 8*time.Second, postEntered)

		// Stop Manager 1 while FeishuPost is in flight: post fails, requeueReports must NOT arm a retry timer.
		stopMgr()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
		stoppedFlag.Store(true)
		rel()

		// Wait long enough that a requeued 15ms retry timer would have fired multiple times if armed.
		firedAfterStop := pollUntil(120*time.Millisecond, func() bool { return postStopPosts.Load() > 0 })
		s1.Close()
		if firedAfterStop {
			t.Fatalf("report retry timer fired %d FeishuPost call(s) after BusHub.Run stopped", postStopPosts.Load())
		}
	})

	t.Run("cancels_inflight_postReportAsks", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		hub := newStopGateHub(t)
		s0 := newStopGateService(t, hub, database, nil, nil)
		_ = createStopGateTodo(t, s0, hub, "01a27901-rpt-b", "Report ask cancel task")
		s0.Close()

		askEntered, askRelease := make(chan struct{}), make(chan struct{})
		var enteredOnce, releaseOnce sync.Once
		var askCancelled atomic.Bool
		var postCount atomic.Int64
		rel := func() { releaseOnce.Do(func() { close(askRelease) }) }
		t.Cleanup(rel)

		ix := proto.Interaction{
			ID: "ix-rpt-ask-1", MachineID: "box", SessionID: "01a27901-rpt-b",
			Kind: "question", Questions: []proto.Question{{Question: "Choose option?", Options: []proto.QuestionOption{{Label: "A"}}}},
			CreatedAt: time.Now().UTC(),
		}
		hub.hookMu.Lock()
		hub.onDeviceCall = func(ctx context.Context, p assistant.DeviceCall) (bool, json.RawMessage, error) {
			if p.Method == assistantwire.DeviceInteractionsList {
				raw, _ := json.Marshal(map[string]any{"interactions": []proto.Interaction{ix}})
				return true, raw, nil
			}
			return false, nil, nil
		}
		hub.onAppCall = func(ctx context.Context, p assistant.AppCall) (bool, json.RawMessage, error) {
			if p.AppID == assistantwire.AppFeishu {
				switch p.Method {
				case assistantwire.FeishuStatusGet:
					// ReportSteps=false + Reports=true routes reportNeeds straight into postReportAsks.
					raw, _ := json.Marshal(assistantwire.FeishuStatus{
						Ready: true, Enabled: true, Owner: "ou_owner", PairedAt: time.Unix(100, 0),
						Features: assistantwire.FeishuFeatures{Main: true, Reports: true, ReportSteps: false, Cards: false, Agents: true},
					})
					return true, raw, nil
				case assistantwire.FeishuPost:
					postCount.Add(1)
					enteredOnce.Do(func() { close(askEntered) })
					select {
					case <-ctx.Done():
						askCancelled.Store(true)
						return true, nil, ctx.Err()
					case <-askRelease:
						return true, json.RawMessage(`{"message_id":"om_ask_1"}`), nil
					}
				}
			}
			return false, nil, nil
		}
		hub.hookMu.Unlock()

		s1 := newStopGateService(t, hub, database, &testTaskTimings{
			ReportDelay: 15 * time.Millisecond,
			ReportRetry: 15 * time.Millisecond,
		}, nil)
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))

		cancelAsk := registerAskCard(t, s1, hub, ix)
		defer cancelAsk()
		waitRow := rr5Codex("01a27901-rpt-b", "box", "Parent", proto.StatusIdle, proto.StateNeedsYou, time.Now().UTC(), 15)
		waitRow.PendingInteractions = 1
		hub.setSessions("box", waitRow)
		rr5NodeSessions(s1, "box", waitRow)
		s1.InteractionRaised(t.Context(), assistant.InteractionRaised{Interaction: ix})
		s1.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: ix})
		waitChan(t, "postReportAsks FeishuPost", 8*time.Second, askEntered)

		stopMgr()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
		rel()
		s1.Close()

		if !askCancelled.Load() {
			t.Fatalf("postReportAsks FeishuPost context was NOT cancelled when BusHub.Run stopped (posts=%d)", postCount.Load())
		}
	})

	t.Run("logs_pending_reports_dropped_on_stop", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		hub := newStopGateHub(t)
		var logMu sync.Mutex
		var logLines []string
		base := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}
		opts := assistant.Options{
			Hub:     hub,
			Devices: &stopGateDevices{rrDevices: &rrDevices{settleIntegrationDevices: base, rr: hub.rrHub}, sgHub: hub},
			Store:   func() assistant.Store { return database },
			Logf: func(format string, args ...any) {
				line := fmt.Sprintf(format, args...)
				logMu.Lock()
				logLines = append(logLines, line)
				logMu.Unlock()
			},
			TaskTimings: testTaskTimings{ReportDelay: time.Hour, ReportRetry: time.Hour},
		}
		s1 := assistant.New(opts)
		t.Cleanup(s1.Close)
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
		_ = createStopGateTodo(t, s1, hub, "01a27901-rpt-pend", "Pending report drop log task")
		ix := proto.Interaction{
			ID: "ix-rpt-pend-1", MachineID: "box", SessionID: "01a27901-rpt-pend",
			Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "Pending?", Options: []proto.QuestionOption{{Label: "Yes"}}}},
			CreatedAt: time.Now().UTC(),
		}
		cancelAsk := registerAskCard(t, s1, hub, ix)
		defer cancelAsk()
		waitRow := rr5Codex("01a27901-rpt-pend", "box", "Parent", proto.StatusBlocked, proto.StateNeedsYou, time.Now().UTC(), 15)
		waitRow.PendingInteractions = 1
		hub.setSessions("box", waitRow)
		rr5NodeSessions(s1, "box", waitRow)
		s1.InteractionRaised(t.Context(), assistant.InteractionRaised{Interaction: ix})
		s1.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: ix})
		// Wait briefly for taskReport to queue the pending report before stopping.
		pollUntil(200*time.Millisecond, func() bool { return false })

		stopMgr()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
		s1.Close()

		logMu.Lock()
		got := strings.Join(logLines, "\n")
		logMu.Unlock()
		if !strings.Contains(got, "stopped with ") || !strings.Contains(got, "report(s) pending (dropped)") {
			t.Fatalf("stopTaskTimers did not log pending reports dropped on stop; logs:\n%s", got)
		}
	})
}

// TestManagerStopDrainsReportLineAndCancelsModelCall proves that report_line.go goReportLine cancels its setting read
// (reportLines.Report) and model paraphrase call on stop and is drained by drainInflight before BusHub.Run returns.
func TestManagerStopDrainsReportLineAndCancelsModelCall(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	hub := newStopGateHub(t)
	s0 := newStopGateService(t, hub, database, nil, nil)
	_ = createStopGateTodo(t, s0, hub, "01a27901-rline-a", "Report line drain task")
	s0.Close()

	// Hold Setting("assistant.report_lines") inside reportLines.Report: on merge base report_line.go passes
	// context.Background() so stopTasks never cancels it; on head judging.Ctx cancels it immediately.
	entered, release := make(chan struct{}), make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	var settingCancelled atomic.Bool
	rel := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(rel)

	st1 := &holdingSettingStore{
		DB:  database,
		key: "assistant.report_lines",
		onRead: func(ctx context.Context) {
			enteredOnce.Do(func() { close(entered) })
			select {
			case <-ctx.Done():
				settingCancelled.Store(true)
			case <-release:
			}
		},
	}

	s1 := newStopGateService(t, hub, st1, nil, nil)
	stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))

	doneTool := make(chan error, 1)
	go func() {
		_, err := runAgentToolOn(t, s1, "box", "01a27901-rline-a", "report_to_supervisor", map[string]any{
			"kind": "progress", "text": "Migration step 3 completed with 0 errors",
		})
		doneTool <- err
	}()
	waitChan(t, "reportLines.Report Setting read", 8*time.Second, entered)

	stopMgr()
	waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
	rel()
	if err := <-doneTool; err != nil {
		t.Fatalf("report_to_supervisor: %v", err)
	}
	s1.Close()

	if !settingCancelled.Load() {
		t.Fatal("reportLines.Report Setting context was NOT cancelled when BusHub.Run stopped (still using context.Background)")
	}
}

type holdingSettingStore struct {
	*db.DB
	key    string
	onRead func(ctx context.Context)
}

func (s *holdingSettingStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == s.key && s.onRead != nil {
		s.onRead(ctx)
		if err := ctx.Err(); err != nil {
			return false, err
		}
	}
	return s.DB.Setting(ctx, key, out)
}

// TestManagerStopCancelsAcceptanceRetryAndReminder proves that acceptance_loop.go retryAcceptance (:143) and
// remindAcceptance (:261) cancel in-flight Feishu card posts when BusHub.Run stops instead of using context.Background.
func TestManagerStopCancelsAcceptanceRetryAndReminder(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	runCase := func(t *testing.T, reminder bool) {
		database := openIsolatedManagerDB(t)
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		hub := newStopGateHub(t)
		s0 := newStopGateService(t, hub, database, nil, nil)
		todoID := createStopGateTodo(t, s0, hub, "01a27901-acc-"+map[bool]string{false: "retry", true: "rem"}[reminder], "Acceptance loop stop task")
		s0.Close()

		now := time.Now().UTC()
		ask := map[string]any{
			"asked_at": now.Add(-10 * time.Minute).Format(time.RFC3339Nano),
			"changed":  "Deployed build 42",
			"how":      "Check live",
		}
		if reminder {
			// Prior-day ask with an existing message_id triggers remindAcceptance once past the morning briefing hour.
			ask["asked_at"] = now.Add(-48 * time.Hour).Format(time.RFC3339Nano)
			ask["message_id"] = "om_existing_1"
			// Set morning briefing routine to 00:00 so any local time of day is past briefing + grace.
			if err := database.PutSetting(t.Context(), schedule.TasksKey, []schedule.Task{{
				ID: "morning", Title: "Morning briefing", Enabled: true, Repeat: schedule.RepeatDaily, Time: "00:00",
			}}); err != nil {
				t.Fatalf("seed morning routine: %v", err)
			}
		}
		if err := database.PutSetting(t.Context(), "assistant.acceptance", map[string]any{
			todoID: ask,
		}); err != nil {
			t.Fatalf("seed assistant.acceptance: %v", err)
		}

		entered, release := make(chan struct{}), make(chan struct{})
		var enteredOnce, releaseOnce sync.Once
		var postCancelled atomic.Bool
		rel := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(rel)

		hub.hookMu.Lock()
		hub.onAppCall = func(ctx context.Context, p assistant.AppCall) (bool, json.RawMessage, error) {
			if p.AppID == assistantwire.AppFeishu {
				switch p.Method {
				case assistantwire.FeishuStatusGet:
					return true, feishuReadyStatusJSON(), nil
				case assistantwire.FeishuPost:
					enteredOnce.Do(func() { close(entered) })
					select {
					case <-ctx.Done():
						postCancelled.Store(true)
						return true, nil, ctx.Err()
					case <-release:
						return true, json.RawMessage(`{"message_id":"om_acc_1"}`), nil
					}
				}
			}
			return false, nil, nil
		}
		hub.hookMu.Unlock()

		s1 := newStopGateService(t, hub, database, &testTaskTimings{
			AcceptTick: 15 * time.Millisecond,
		}, nil)
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
		waitChan(t, "acceptance FeishuPost", 8*time.Second, entered)

		stopMgr()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
		rel()
		s1.Close()

		if !postCancelled.Load() {
			t.Fatalf("reminder=%v: acceptance FeishuPost context was NOT cancelled when BusHub.Run stopped", reminder)
		}
	}

	t.Run("retryAcceptance", func(t *testing.T) { runCase(t, false) })
	t.Run("remindAcceptance", func(t *testing.T) { runCase(t, true) })
}

// TestManagerStopCancelsParkDeployParkReplyAndPRFollowupSweeps proves that park_deploy.go (:91), park_reply.go (:38)
// and pr_followup.go (:92) cancel in-flight external calls on stop instead of running on context.Background.
func TestManagerStopCancelsParkDeployParkReplyAndPRFollowupSweeps(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	t.Run("park_deploy", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		hub := newStopGateHub(t)
		hub.hubCommit = strings.Repeat("b", 40)
		s0 := newStopGateService(t, hub, database, nil, nil)
		todoID := createStopGateTodo(t, s0, hub, "01a27901-pdep-a", "Park deploy cancel task")
		rows, err := database.ListTodoSupervision(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		parkAt := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
		for _, r := range rows {
			if r.TodoID == todoID {
				r.State = "parked"
				r.Reviews = json.RawMessage(`[{"verdict":"parked","at":"` + parkAt + `","waiting_on":"external_event","evidence":{"kind":"deploy","deploy_contains":{"environment":"local_hub","repository":"nwverse/persona","commit":"` + strings.Repeat("a", 40) + `"}}}]`)
				if err := database.PutTodoSupervision(t.Context(), r); err != nil {
					t.Fatal(err)
				}
			}
		}
		s0.Close()

		entered, release := make(chan struct{}), make(chan struct{})
		var enteredOnce, releaseOnce sync.Once
		var cancelled atomic.Bool
		rel := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(rel)

		s1 := newStopGateService(t, hub, database, &testTaskTimings{DeployTick: 15 * time.Millisecond}, nil)
		s1.SetExtensions(&stopGateGitHubExt{
			connected: true,
			onGet: func(ctx context.Context, path string, out any) (bool, error) {
				if strings.Contains(path, "/compare/") {
					enteredOnce.Do(func() { close(entered) })
					select {
					case <-ctx.Done():
						cancelled.Store(true)
						return true, ctx.Err()
					case <-release:
						return true, json.Unmarshal([]byte(`{"status":"ahead"}`), out)
					}
				}
				return true, nil
			},
		})
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
		waitChan(t, "sweepParkDeployments forge compare", 8*time.Second, entered)

		stopMgr()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
		rel()
		s1.Close()

		if !cancelled.Load() {
			t.Fatal("sweepParkDeployments forge call context was NOT cancelled when BusHub.Run stopped")
		}
	})

	t.Run("park_reply", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		hub := newStopGateHub(t)
		s0 := newStopGateService(t, hub, database, nil, nil)
		todoID := createStopGateTodo(t, s0, hub, "01a27901-prep-a", "Park reply cancel task")
		rows, err := database.ListTodoSupervision(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		parkAt := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
		sentAt := time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339Nano)
		watch := connectorwire.LarkReplyWatch{
			Source: "larkcli", Brand: "feishu", AppID: "cli_a1234567890",
			AccountOpenID: "ou_account123456", PersonOpenID: "ou_person123456",
			ChatID: "oc_chat12345678", ThreadID: "omt_thread123456", RequestMessageID: "om_msg123456789",
		}
		watchJSON, _ := json.Marshal(watch)
		contactURL := "https://applink.feishu.cn/client/thread/open?open_chat_id=oc_chat12345678&open_thread_id=omt_thread123456&message_id=om_msg123456789"
		for _, r := range rows {
			if r.TodoID == todoID {
				r.State = "parked"
				r.Reviews = json.RawMessage(`[{"verdict":"parked","at":"` + parkAt + `","waiting_on":"someone_else","evidence":{"kind":"person_reply","contact":{"name":"Alex","url":"` + contactURL + `","status":"sent","sent_at":"` + sentAt + `"},"reply":` + string(watchJSON) + `}}]`)
				if err := database.PutTodoSupervision(t.Context(), r); err != nil {
					t.Fatal(err)
				}
			}
		}
		s0.Close()

		entered, release := make(chan struct{}), make(chan struct{})
		var enteredOnce, releaseOnce sync.Once
		var cancelled atomic.Bool
		rel := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(rel)

		hub.hookMu.Lock()
		hub.onAppCall = func(ctx context.Context, p assistant.AppCall) (bool, json.RawMessage, error) {
			if p.AppID == assistantwire.AppConnectors && p.Method == assistantwire.ConnectorsLarkReply {
				enteredOnce.Do(func() { close(entered) })
				select {
				case <-ctx.Done():
					cancelled.Store(true)
					return true, nil, ctx.Err()
				case <-release:
					return true, json.RawMessage(`{}`), nil
				}
			}
			return false, nil, nil
		}
		hub.hookMu.Unlock()

		s1 := newStopGateService(t, hub, database, &testTaskTimings{DeployTick: 15 * time.Millisecond}, nil)
		s1.SetExtensions(&stopGateGitHubExt{connected: true})
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
		waitChan(t, "sweepParkRepliesBounded ConnectorsLarkReply", 8*time.Second, entered)

		stopMgr()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
		rel()
		s1.Close()

		if !cancelled.Load() {
			t.Fatal("sweepParkRepliesBounded ConnectorsLarkReply context was NOT cancelled when BusHub.Run stopped")
		}
	})

	t.Run("pr_followup", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		hub := newStopGateHub(t)
		s0 := newStopGateService(t, hub, database, nil, nil)
		todoID := createStopGateTodo(t, s0, hub, "01a27901-prfu-a", "PR followup cancel task")
		prURL := "https://github.com/org/repo/pull/888"
		if err := database.PutSetting(t.Context(), db.TodoStagesKey, map[string]any{
			todoID: map[string]any{"stage": "merge", "pr": prURL},
		}); err != nil {
			t.Fatal(err)
		}
		if code, body := resumeHTTPJSON(t, s0, http.MethodPatch, "/api/v1/todos/"+todoID, map[string]any{"done": true}); code != http.StatusOK {
			t.Fatalf("close todo: %d %s", code, body)
		}
		repoStore := repositorystore.New(database)
		if err := repoStore.UpsertPRFollowups(t.Context(), todoID, "main0001", "main0001", []string{prURL}, time.Now().UTC().Add(-time.Hour)); err != nil {
			t.Fatalf("UpsertPRFollowups: %v", err)
		}
		s0.Close()

		entered, release := make(chan struct{}), make(chan struct{})
		var enteredOnce, releaseOnce sync.Once
		var cancelled atomic.Bool
		rel := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(rel)

		s1 := newStopGateService(t, hub, repoStore, &testTaskTimings{DeployTick: 15 * time.Millisecond}, nil)
		s1.SetExtensions(&stopGateGitHubExt{
			connected: true,
			onGet: func(ctx context.Context, path string, out any) (bool, error) {
				if strings.Contains(path, "/pulls/888") {
					enteredOnce.Do(func() { close(entered) })
					select {
					case <-ctx.Done():
						cancelled.Store(true)
						return true, ctx.Err()
					case <-release:
						return true, json.Unmarshal([]byte(`{"state":"open","draft":false,"title":"PR 888"}`), out)
					}
				}
				return true, nil
			},
		})
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
		waitChan(t, "sweepPRFollowupsBounded GitHubGet", 8*time.Second, entered)

		stopMgr()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
		rel()
		s1.Close()

		if !cancelled.Load() {
			t.Fatal("sweepPRFollowupsBounded GitHubGet context was NOT cancelled when BusHub.Run stopped")
		}
	})
}

// controllableFence simulates dbpools.WriterLeaseFence lapsing on a late renewal and renewing on a later success.
type controllableFence struct {
	mu             sync.Mutex
	ctx            context.Context
	cancel         context.CancelCauseFunc
	lapseAfterNext func() bool
}

func newControllableFence() *controllableFence {
	f := &controllableFence{}
	f.ctx, f.cancel = context.WithCancelCause(context.Background())
	return f
}

func (f *controllableFence) Context() context.Context {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lapseAfterNext != nil && f.ctx.Err() == nil && f.lapseAfterNext() {
		old := f.ctx
		f.ctx, f.cancel = context.WithCancelCause(context.Background())
		f.cancel(fmt.Errorf("%w: fence lapsed after check", db.ErrWriterLeaseLost))
		f.lapseAfterNext = nil
		return old
	}
	return f.ctx
}

func (f *controllableFence) setLapseAfterNext(pred func() bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lapseAfterNext = pred
}

func (f *controllableFence) lapse() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancel(fmt.Errorf("%w: fence lapsed", db.ErrWriterLeaseLost))
}

func (f *controllableFence) renew() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ctx.Err() != nil {
		f.ctx, f.cancel = context.WithCancelCause(context.Background())
	}
}

// TestWriterLeaseFenceCancelsTaskSupervisionModelNodeAndCardCalls proves that task supervision's outbound model, node
// and card calls bind to s.writerLease.Bind (#36004) while a transient fence lapse defers work instead of treating it
// as a permanent stop (reports and receipt rechecks recover once the fence renews).
func TestWriterLeaseFenceCancelsTaskSupervisionModelNodeAndCardCalls(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	t.Run("model_call_cancelled_by_real_lease_fence", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		sess, err := dbpools.StartWriterLeaseSession(t.Context(), database, "mgr-fence-test", 15*time.Second, 20*time.Millisecond, time.Second, nil, safeTestLogf(t))
		if err != nil {
			t.Fatalf("StartWriterLeaseSession: %v", err)
		}
		t.Cleanup(sess.StopAndRelease)

		hub := newStopGateHub(t)
		parentID := "01a27901-wlf-model"
		modelEntered, modelRelease := make(chan struct{}), make(chan struct{})
		var modelEnteredOnce, modelReleaseOnce sync.Once
		var modelCancelled atomic.Bool
		relModel := func() { modelReleaseOnce.Do(func() { close(modelRelease) }) }
		t.Cleanup(relModel)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), "Fence test report") {
				modelEnteredOnce.Do(func() { close(modelEntered) })
				select {
				case <-r.Context().Done():
					modelCancelled.Store(true)
					return
				case <-modelRelease:
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content": []any{map[string]any{"type": "text", "text": "Fenced summary."}}, "stop_reason": "end_turn",
			})
		}))
		t.Cleanup(srv.Close)
		hub.resumeFakeHub.mu.Lock()
		hub.hello.Models.AI.BaseURL = srv.URL
		hub.resumeFakeHub.mu.Unlock()

		s1 := newStopGateService(t, hub, database, nil, sess.Fence())
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
		_ = createStopGateTodo(t, s1, hub, parentID, "Writer lease fence model task")

		if _, err := runAgentToolOn(t, s1, "box", parentID, "report_to_supervisor", map[string]any{
			"kind": "progress", "text": "Fence test report",
		}); err != nil {
			t.Fatalf("report_to_supervisor: %v", err)
		}
		waitChan(t, "fenced model call", 8*time.Second, modelEntered)

		sess.TriggerLost()
		if !pollUntil(3*time.Second, modelCancelled.Load) {
			t.Fatal("in-flight task-supervision model call was NOT cancelled when WriterLeaseFence ended")
		}
		relModel()
		stopMgr()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
		s1.Close()
	})

	t.Run("node_read_cancelled_by_lapse_and_resumes_after_renewal", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		fence := newControllableFence()
		hub := newStopGateHub(t)
		parentID, peer1, peer2, peer3 := "01a27901-wlf-np", "01a27901-wlf-n1", "01a27901-wlf-n2", "01a27901-wlf-n3"
		t0 := time.Now().UTC().Add(-2 * time.Minute)
		hub.setConnectedAt("box", t0)
		hub.setSessions("box",
			rr5Codex(parentID, "box", "Parent", proto.StatusIdle, proto.StateIdle, t0, 10),
			rr5Codex(peer1, "box", "Peer1", proto.StatusIdle, proto.StateIdle, t0, 10),
			rr5Codex(peer2, "box", "Peer2", proto.StatusIdle, proto.StateIdle, t0, 10),
			rr5Codex(peer3, "box", "Peer3", proto.StatusIdle, proto.StateIdle, t0, 10),
		)
		for _, id := range []string{parentID, peer1, peer2, peer3} {
			hub.setItems(id, closedCodexItems(t0, id+"-t0", "Ready.")...)
		}

		entered, release := make(chan struct{}), make(chan struct{})
		var enteredOnce, releaseOnce sync.Once
		rel := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(rel)
		var cancelMu sync.Mutex
		var cancelCause error
		var blockPeer1 atomic.Bool
		blockPeer1.Store(true)
		var lapsed atomic.Bool
		var unfencedDuringLapse, postRenewReads atomic.Int64
		var countRenew atomic.Bool

		hub.hookMu.Lock()
		hub.onDeviceCall = func(ctx context.Context, p assistant.DeviceCall) (bool, json.RawMessage, error) {
			if p.Method != assistantwire.DeviceSessionItems {
				return false, nil, nil
			}
			var params struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(p.Params, &params)
			if blockPeer1.Load() && params.SessionID == peer1 {
				enteredOnce.Do(func() { close(entered) })
				select {
				case <-ctx.Done():
					cancelMu.Lock()
					cancelCause = context.Cause(ctx)
					cancelMu.Unlock()
					return true, nil, ctx.Err()
				case <-release:
					return false, nil, nil
				}
			}
			if lapsed.Load() && ctx.Err() == nil {
				unfencedDuringLapse.Add(1)
			}
			if countRenew.Load() && params.SessionID == peer3 && ctx.Err() == nil {
				postRenewReads.Add(1)
			}
			return false, nil, nil
		}
		hub.hookMu.Unlock()

		s1 := newStopGateService(t, hub, database, nil, fence)
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
		todoID := createStopGateTodo(t, s1, hub, parentID, "Writer lease fence node task")
		hub.setSessions("box",
			rr5Codex(parentID, "box", "Parent", proto.StatusIdle, proto.StateIdle, t0, 10),
			rr5Codex(peer1, "box", "Peer1", proto.StatusIdle, proto.StateIdle, t0, 10),
			rr5Codex(peer2, "box", "Peer2", proto.StatusIdle, proto.StateIdle, t0, 10),
			rr5Codex(peer3, "box", "Peer3", proto.StatusIdle, proto.StateIdle, t0, 10),
		)

		// 1. In-flight DeviceSessionItems (markRound via PUT .../agents/...) cancels with db.ErrWriterLeaseLost on lapse.
		putDone := make(chan int, 1)
		go func() {
			code, _ := resumeHTTPJSON(t, s1, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box/"+peer1, nil)
			putDone <- code
		}()
		waitChan(t, "in-flight markRound DeviceSessionItems", 8*time.Second, entered)
		blockPeer1.Store(false)
		lapsed.Store(true)
		fence.lapse()
		if !pollUntil(3*time.Second, func() bool { cancelMu.Lock(); defer cancelMu.Unlock(); return cancelCause != nil }) {
			t.Fatal("in-flight DeviceSessionItems was NOT cancelled when writer lease fence lapsed")
		}
		cancelMu.Lock()
		if !errors.Is(cancelCause, db.ErrWriterLeaseLost) {
			t.Errorf("in-flight DeviceSessionItems cancel cause = %v, want db.ErrWriterLeaseLost", cancelCause)
		}
		cancelMu.Unlock()
		rel()
		if code := <-putDone; code != http.StatusOK {
			t.Fatalf("PUT peer1: %d", code)
		}

		// 2. New node read during lapse sends 0 unfenced RPCs.
		if code, body := resumeHTTPJSON(t, s1, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box/"+peer2, nil); code != http.StatusOK {
			t.Fatalf("PUT peer2: %d %s", code, body)
		}
		if pollUntil(200*time.Millisecond, func() bool { return unfencedDuringLapse.Load() > 0 }) {
			t.Fatalf("%d unfenced DeviceSessionItems RPC(s) went out while the fence was lapsed", unfencedDuringLapse.Load())
		}

		// 3. After fence renewal, subsequent node reads succeed again (lapse did not permanently stop supervision).
		lapsed.Store(false)
		countRenew.Store(true)
		fence.renew()
		if code, body := resumeHTTPJSON(t, s1, http.MethodPut, "/api/v1/todos/"+todoID+"/agents/box/"+peer3, nil); code != http.StatusOK {
			t.Fatalf("PUT peer3: %d %s", code, body)
		}
		if !pollUntil(5*time.Second, func() bool { return postRenewReads.Load() > 0 }) {
			t.Fatal("markRound DeviceSessionItems did not resume after writer lease fence renewed")
		}
		stopMgr()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
		s1.Close()
	})

	t.Run("report_card_cancelled_by_lapse_and_delivered_after_renewal", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		fence := newControllableFence()
		hub := newStopGateHub(t)
		parentID := "01a27901-wlf-card"

		entered := make(chan struct{})
		var enteredOnce sync.Once
		var blockFirst atomic.Bool
		blockFirst.Store(true)
		var lapsed atomic.Bool
		var unfencedWhileLapsed atomic.Int64
		var mu sync.Mutex
		var cancelCause error
		var delivered []string

		hub.hookMu.Lock()
		hub.onAppCall = func(ctx context.Context, p assistant.AppCall) (bool, json.RawMessage, error) {
			if p.AppID != assistantwire.AppFeishu {
				return false, nil, nil
			}
			switch p.Method {
			case assistantwire.FeishuStatusGet:
				return true, feishuReadyStatusJSON(), nil
			case assistantwire.FeishuPost:
				var m struct {
					Card string `json:"card"`
				}
				_ = json.Unmarshal(p.Params, &m)
				if lapsed.Load() && ctx.Err() == nil {
					unfencedWhileLapsed.Add(1)
				}
				if blockFirst.Load() {
					enteredOnce.Do(func() { close(entered) })
					<-ctx.Done()
					mu.Lock()
					cancelCause = context.Cause(ctx)
					mu.Unlock()
					return true, nil, ctx.Err()
				}
				if ctx.Err() != nil {
					return true, nil, ctx.Err()
				}
				mu.Lock()
				delivered = append(delivered, m.Card)
				mu.Unlock()
				return true, json.RawMessage(`{"message_id":"om_wlf_delivered"}`), nil
			}
			return false, nil, nil
		}
		hub.hookMu.Unlock()

		s1 := newStopGateService(t, hub, database, &testTaskTimings{
			ReportDelay: 20 * time.Millisecond,
			ReportRetry: 40 * time.Millisecond,
		}, fence)
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
		_ = createStopGateTodo(t, s1, hub, parentID, "Fence lapse report deferral task")

		ix1 := proto.Interaction{
			ID: "ix-wlf-lapse-1", MachineID: "box", SessionID: parentID,
			Kind: "question", Questions: []proto.Question{{Question: "First question?", Options: []proto.QuestionOption{{Label: "Yes"}}}},
			CreatedAt: time.Now().UTC(),
		}
		cancelAsk1 := registerAskCard(t, s1, hub, ix1)
		defer cancelAsk1()
		waitRow := rr5Codex(parentID, "box", "Parent", proto.StatusIdle, proto.StateNeedsYou, time.Now().UTC(), 15)
		waitRow.PendingInteractions = 1
		hub.setSessions("box", waitRow)
		rr5NodeSessions(s1, "box", waitRow)
		s1.InteractionRaised(t.Context(), assistant.InteractionRaised{Interaction: ix1})
		s1.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: ix1})
		waitChan(t, "first report card FeishuPost", 8*time.Second, entered)

		// Lapse the fence while the report card is in flight.
		blockFirst.Store(false)
		lapsed.Store(true)
		fence.lapse()
		if !pollUntil(3*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return cancelCause != nil }) {
			t.Fatal("in-flight report FeishuPost was NOT cancelled by writer lease fence lapse")
		}
		mu.Lock()
		if !errors.Is(cancelCause, db.ErrWriterLeaseLost) {
			t.Errorf("in-flight report cancel cause = %v, want db.ErrWriterLeaseLost", cancelCause)
		}
		mu.Unlock()

		// Across several retry intervals while lapsed, 0 unfenced posts may go out.
		if pollUntil(250*time.Millisecond, func() bool { return unfencedWhileLapsed.Load() > 0 }) {
			t.Fatalf("%d report post(s) went out unfenced while fence was lapsed", unfencedWhileLapsed.Load())
		}

		// Renew the fence: the deferred report must now reach the chat instead of having been dropped.
		lapsed.Store(false)
		fence.renew()
		if !pollUntil(5*time.Second, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(delivered) > 0
		}) {
			t.Fatal("deferred report batch was dropped during transient fence lapse and never delivered after renewal")
		}
		stopMgr()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
		s1.Close()
	})

	t.Run("receipt_recheck_survives_transient_lapse", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		fence := newControllableFence()
		hub := newStopGateHub(t)
		parentID := "01a27901-wlf-rcpt"
		s0 := newStopGateService(t, hub, database, nil, nil)
		todoID := createStopGateTodo(t, s0, hub, parentID, "Fence lapse receipt recheck task")
		s0.Close()

		// Seed a due receipt recheck whose mismatched LinkedAt lets runReceiptRecheck claim and complete it once it runs.
		rec := schedule.ReceiptRecheckFor("box", parentID)
		rec.TodoID = todoID
		rec.LinkedAt = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		doc := schedule.DelayedWaitDoc{
			Revision: 1,
			Waits: []schedule.DelayedWait{{
				ID:      "rcpt-wlf-lapse-1",
				Kind:    schedule.DelayedReceiptRecheck,
				At:      time.Now().UTC().Add(30 * time.Millisecond),
				Receipt: rec,
			}},
		}
		if err := database.PutSetting(t.Context(), schedule.DelayedWaitsKey, doc); err != nil {
			t.Fatalf("seed delayed_waits: %v", err)
		}

		// Lapse the fence before the recheck timer fires (the manager is still running and holds its Postgres lease).
		fence.lapse()
		s1 := newStopGateService(t, hub, database, nil, fence)
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))

		// Wait for the due receipt recheck to fire and complete instead of dropping on the lapsed fence.
		if !pollUntil(5*time.Second, func() bool {
			var cur schedule.DelayedWaitDoc
			ok, err := database.Setting(t.Context(), schedule.DelayedWaitsKey, &cur)
			return err == nil && ok && len(cur.Waits) == 0
		}) {
			t.Fatal("receipt recheck firing during transient fence lapse was dropped (delayed_waits still pending)")
		}
		fence.renew()
		stopMgr()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
		s1.Close()
	})
}

// TestCloseBoundsWaitTaskTimers proves Nit 1: Service.Close bounds waitTaskTimers with shutdown's timeout instead of
// hanging indefinitely when a receipt recheck callback ignores context cancellation.
func TestCloseBoundsWaitTaskTimers(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	hub := newStopGateHub(t)
	parentID := "01a27901-clb-a"
	s0 := newStopGateService(t, hub, database, nil, nil)
	todoID := createStopGateTodo(t, s0, hub, parentID, "Close timeout bound task")
	s0.Close()

	// Seed a due receipt recheck whose link mismatches so runReceiptRecheck claims and calls completeReceiptRecheck.
	rec := schedule.ReceiptRecheckFor("box", parentID)
	rec.TodoID = todoID
	rec.LinkedAt = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	doc := schedule.DelayedWaitDoc{
		Revision: 1,
		Waits: []schedule.DelayedWait{{
			ID:      "rcpt-close-bound-1",
			Kind:    schedule.DelayedReceiptRecheck,
			At:      time.Now().UTC().Add(20 * time.Millisecond),
			Receipt: rec,
		}},
	}
	if err := database.PutSetting(t.Context(), schedule.DelayedWaitsKey, doc); err != nil {
		t.Fatalf("seed delayed_waits: %v", err)
	}

	// Block the receipt recheck callback after ClaimDelayedWait (ignoring ctx.Done()) so waitTaskTimers MUST time out.
	st1 := &uninterruptibleWaitsStore{DB: database}
	entered, release := st1.armAfterClaim()
	t.Cleanup(release)

	s1 := newStopGateService(t, hub, st1, nil, nil)
	runCtx, cancelRun := context.WithCancel(t.Context())
	runDone := make(chan struct{})
	go func() { defer close(runDone); s1.Run(runCtx) }()
	waitChan(t, "stuck receipt recheck callback", 8*time.Second, entered)

	// Call s1.Close() while the recheck callback is stuck ignoring ctx.Done().
	closeDone := make(chan struct{})
	go func() { defer close(closeDone); s1.Close() }()
	tm := time.NewTimer(5 * time.Second)
	defer tm.Stop()
	select {
	case <-closeDone:
	case <-tm.C:
		release()
		cancelRun()
		<-runDone
		t.Fatal("Service.Close hung past 5s waiting unboundedly on waitTaskTimers")
	}
	release()
	cancelRun()
	<-runDone
}

type uninterruptibleWaitsStore struct {
	*db.DB
	mu           sync.Mutex
	armOnClaim   bool
	holdNextRead bool
	entered      chan struct{}
	release      chan struct{}
}

func (s *uninterruptibleWaitsStore) armAfterClaim() (<-chan struct{}, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armOnClaim = true
	s.holdNextRead = false
	s.entered = make(chan struct{})
	s.release = make(chan struct{})
	rel := s.release
	var once sync.Once
	return s.entered, func() { once.Do(func() { close(rel) }) }
}

func (s *uninterruptibleWaitsStore) maybeArm(key string, v any) {
	if key != schedule.DelayedWaitsKey {
		return
	}
	raw, _ := json.Marshal(v)
	if !strings.Contains(string(raw), `"claim":"`) {
		return
	}
	s.mu.Lock()
	if s.armOnClaim {
		s.armOnClaim = false
		s.holdNextRead = true
	}
	s.mu.Unlock()
}

func (s *uninterruptibleWaitsStore) CompareSetting(ctx context.Context, key string, expected int64, v any) (bool, error) {
	ok, err := s.DB.CompareSetting(ctx, key, expected, v)
	if err == nil && ok {
		s.maybeArm(key, v)
	}
	return ok, err
}

func (s *uninterruptibleWaitsStore) PutSetting(ctx context.Context, key string, v any) error {
	err := s.DB.PutSetting(ctx, key, v)
	if err == nil {
		s.maybeArm(key, v)
	}
	return err
}

func (s *uninterruptibleWaitsStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	match := s.holdNextRead && key == schedule.DelayedWaitsKey
	var entered, release chan struct{}
	if match {
		s.holdNextRead = false
		entered, release = s.entered, s.release
	}
	s.mu.Unlock()
	if match {
		close(entered)
		<-release // deliberately ignores ctx.Done() to test Close's drain timeout
		return false, context.Canceled
	}
	return s.DB.Setting(ctx, key, out)
}

// TestManagerStopDrainsPruneQuietPublishSessions proves Nit 2: task_turns.go pruneTurns runs publishSessions via
// Judging.Go so drainInflight waits for it before BusHub.Run returns.
func TestManagerStopDrainsPruneQuietPublishSessions(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	hub := newStopGateHub(t)
	parentID := "01a27901-pq-a"
	t0 := time.Now().UTC().Add(-2 * time.Minute)
	hub.setConnectedAt("box", t0)
	hub.setSessions("box", rr5Codex(parentID, "box", "Parent", proto.StatusIdle, proto.StateIdle, t0, 10))
	hub.setItems(parentID, closedCodexItems(t0, "pq-t0", "Ready.")...)

	s1 := newStopGateService(t, hub, database, &testTaskTimings{
		QuietMarkKeep: time.Nanosecond,
	}, nil)
	todoID := createStopGateTodo(t, s1, hub, parentID, "Prune quiet publish drain task")
	_ = todoID

	// Record a silent turn end so quiet.marks has an entry for box/parentID.
	now := time.Now().UTC()
	hub.setConnectedAt("box", now)
	working := rr5Codex(parentID, "box", "Parent", proto.StatusWorking, proto.StateWorking, now, 11)
	hub.setSessions("box", working)
	rr5NodeSessions(s1, "box", working)
	s1.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})

	// Silent turn: user message only, no assistant reply or tool call.
	endAt := now.Add(20 * time.Millisecond)
	hub.setItems(parentID,
		proto.Item{ID: "u-pq-silent", Role: "user", Kind: proto.KindText, Text: "Do work", TS: now},
		proto.Item{ID: "end-pq-silent", Kind: "turn_duration", TS: endAt, TurnDuration: &proto.TurnDuration{TurnID: "pq-silent"}},
	)
	doneRow := rr5Codex(parentID, "box", "Parent", proto.StatusIdle, proto.StateIdle, endAt, 12)
	hub.setSessions("box", doneRow)
	rr5NodeSessions(s1, "box", doneRow)

	// Install Tell watcher AFTER rr5NodeSessions and BEFORE TurnEnded; wait specifically until markQuietTurn publishes
	// TurnErrorNoOutput for parentID so the quiet mark is guaranteed to exist before BusHub.Run runs pruneTurns.
	var quietMarked atomic.Bool
	hub.hookMu.Lock()
	hub.onTell = func(event string, params any) {
		if event == "fleet.sessions" {
			raw, _ := json.Marshal(params)
			if strings.Contains(string(raw), proto.TurnErrorNoOutput) {
				quietMarked.Store(true)
			}
		}
	}
	hub.hookMu.Unlock()
	s1.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})

	if !pollUntil(5*time.Second, quietMarked.Load) {
		t.Fatal("silent turn never marked quiet or published TurnErrorNoOutput")
	}

	// Arm a hold on the next fleet.sessions Tell (from pruneTurns -> judging.Go -> publishSessions).
	entered, release := make(chan struct{}), make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	rel := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(rel)
	hub.hookMu.Lock()
	hub.onTell = func(event string, params any) {
		if event == "fleet.sessions" {
			enteredOnce.Do(func() { close(entered) })
			<-release
		}
	}
	hub.hookMu.Unlock()

	stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
	waitChan(t, "pruneTurns publishSessions Tell", 8*time.Second, entered)

	// Stop Manager 1 while publishSessions is held: BusHub.Run must NOT return until publishSessions is released.
	stopMgr()
	tm := time.NewTimer(1500 * time.Millisecond)
	defer tm.Stop()
	select {
	case <-stopped:
		rel()
		t.Fatal("BusHub.Run returned while pruneTurns publishSessions goroutine was still running (undrained)")
	case <-tm.C:
	}
	rel()
	waitChan(t, "Manager 1 BusHub.Run stop after release", 8*time.Second, stopped)
	s1.Close()
}

type holdAfterPutSupervisionStore struct {
	*db.DB
	todoID      string
	armed       atomic.Bool
	entered     chan struct{}
	release     chan struct{}
	enteredOnce sync.Once
}

func (s *holdAfterPutSupervisionStore) PutTodoSupervision(ctx context.Context, r db.TodoSupervisionRow) error {
	err := s.DB.PutTodoSupervision(ctx, r)
	if err == nil && r.TodoID == s.todoID && s.armed.CompareAndSwap(true, false) {
		s.enteredOnce.Do(func() { close(s.entered) })
		<-s.release
	}
	return err
}

// TestAgentWaitSweepDoesNotRaceShutdownDrain proves Scope 5: concurrent watch/stop (startAgentWaitSweep ->
// agentWaitWg.Add) racing BusHub.Run shutdown drainInflight (agentWaitWg.Wait) with a real ParkWatchRow never races
// under -race and never launches a post-stop sweepAgentWaits wake RPC.
func TestAgentWaitSweepDoesNotRaceShutdownDrain(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	hub := newStopGateHub(t)
	parentID := "01a27901-awrace-a"
	s0 := newStopGateService(t, hub, database, nil, nil)
	todoID := createStopGateTodo(t, s0, hub, parentID, "AgentWaitWg shutdown race task")
	s0.Close()

	for range 8 {
		parkAtTime := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
		untilTime := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
		rows, err := database.ListTodoSupervision(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.TodoID == todoID {
				r.State = "parked"
				r.Reviews = json.RawMessage(`[{"verdict":"parked","at":"` + parkAtTime.Format(time.RFC3339Nano) + `","until":"` + untilTime.Format(time.RFC3339Nano) + `","waiting_on":"external_event","evidence":{"kind":"external_event","watch":{"machine":"box","command":"true","trigger":"exit_code","exit_code":0}},"agent_wait":{"machine":"box","session":"` + parentID + `"}}]`)
				if err := database.PutTodoSupervision(t.Context(), r); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := database.PutParkWatch(t.Context(), db.ParkWatchRow{
			TodoID:    todoID,
			ParkAt:    parkAtTime,
			Machine:   "box",
			Command:   "true",
			Condition: json.RawMessage(`{"trigger":"exit_code","exit_code":0}`),
			Until:     untilTime,
			NextAt:    time.Now().UTC().Add(time.Hour),
		}); err != nil {
			t.Fatalf("PutParkWatch: %v", err)
		}

		var postStopWakes atomic.Int64
		var stopStarted atomic.Bool
		hub.hookMu.Lock()
		hub.onDeviceCall = func(ctx context.Context, p assistant.DeviceCall) (bool, json.RawMessage, error) {
			if stopStarted.Load() && (p.Method == assistantwire.DeviceSessionSend || p.Method == assistantwire.DeviceSessionSendOnce) {
				postStopWakes.Add(1)
				return true, json.RawMessage(`{"ok":true}`), nil
			}
			return false, nil, nil
		}
		hub.hookMu.Unlock()

		st1 := &holdAfterPutSupervisionStore{
			DB:      database,
			todoID:  todoID,
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		st1.armed.Store(true)
		var relOnce sync.Once
		rel := func() { relOnce.Do(func() { close(st1.release) }) }

		s1 := newStopGateService(t, hub, st1, nil, nil)
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
		liveRow := rr5Codex(parentID, "box", "Parent", proto.StatusIdle, proto.StateIdle, time.Now().UTC(), 12)
		hub.setSessions("box", liveRow)
		rr5NodeSessions(s1, "box", liveRow)

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = resumeHTTPJSON(t, s1, http.MethodPost, "/api/v1/todos/"+todoID+"/watch/stop", map[string]any{"park_at": parkAtTime.Format(time.RFC3339Nano)})
		}()
		waitChan(t, "StopLedger PutTodoSupervision", 8*time.Second, st1.entered)

		stopStarted.Store(true)
		stopMgr()
		rel()
		waitChan(t, "BusHub.Run stop", 8*time.Second, stopped)
		wg.Wait()
		if n := postStopWakes.Load(); n > 0 {
			s1.Close()
			t.Fatalf("startAgentWaitSweep launched sweepAgentWaits after stop and sent %d post-stop wake RPC(s)", n)
		}
		s1.Close()
	}
}

// TestAdv36768R2LapseDuringInflightAskPostDoesNotDoubleTheCard verifies on real Postgres 18 that when a writer-lease
// fence lapse interrupts an in-flight decision card (AskPost), renewing the fence never posts that decision card a
// second time and never re-posts the report card; meanwhile any subsequent unattempted decision in the same batch is
// deferred and delivered as ask-only without re-posting the report card.
func TestAdv36768R2LapseDuringInflightAskPostDoesNotDoubleTheCard(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	t.Run("inflight_ask_not_doubled", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		fence := newControllableFence()
		hub := newStopGateHub(t)
		parentID := "01a27901-r2ask-1"
		ix := proto.Interaction{
			ID: "ix-r2-nodouble-1", MachineID: "box", SessionID: parentID,
			Kind:      proto.IxQuestion,
			Questions: []proto.Question{{Question: "Which branch to target?", Options: []proto.QuestionOption{{Label: "main"}}}},
			CreatedAt: time.Now().UTC(),
		}

		var askPosts, reportPosts atomic.Int64
		askEntered := make(chan struct{})
		var askOnce sync.Once
		hub.hookMu.Lock()
		hub.onAppCall = func(ctx context.Context, p assistant.AppCall) (bool, json.RawMessage, error) {
			if p.AppID == assistantwire.AppInteractions && p.Method == assistantwire.InteractionsGet {
				raw, _ := json.Marshal(map[string]any{"ok": true, "interaction": ix})
				return true, raw, nil
			}
			if p.AppID != assistantwire.AppFeishu {
				return false, nil, nil
			}
			switch p.Method {
			case assistantwire.FeishuStatusGet:
				// Cards: false so AskAnnounced does not post ahead of sendReports -> postReportAsks.
				raw, _ := json.Marshal(assistantwire.FeishuStatus{
					Ready: true, Enabled: true, Owner: "ou_owner", PairedAt: time.Unix(100, 0),
					Features: assistantwire.FeishuFeatures{Main: true, Reports: true, ReportSteps: true},
				})
				return true, raw, nil
			case assistantwire.FeishuPost:
				var m struct {
					Card string `json:"card"`
				}
				_ = json.Unmarshal(p.Params, &m)
				if strings.Contains(m.Card, `"a":"ix"`) {
					n := askPosts.Add(1)
					if n == 1 {
						askOnce.Do(func() { close(askEntered) })
						<-ctx.Done()
						return true, nil, ctx.Err()
					}
				} else {
					reportPosts.Add(1)
				}
				return true, json.RawMessage(`{"message_id":"om_r2_ask1"}`), nil
			}
			return false, nil, nil
		}
		hub.hookMu.Unlock()

		s1 := newStopGateService(t, hub, database, &testTaskTimings{
			ReportDelay: 20 * time.Millisecond,
			ReportRetry: 40 * time.Millisecond,
		}, fence)
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
		_ = createStopGateTodo(t, s1, hub, parentID, "R2 in-flight ask lapse task")

		cancelAsk := registerAskCard(t, s1, hub, ix)
		defer cancelAsk()
		waitRow := rr5Codex(parentID, "box", "Parent", proto.StatusBlocked, proto.StateNeedsYou, time.Now().UTC(), 15)
		waitRow.PendingInteractions = 1
		hub.setSessions("box", waitRow)
		rr5NodeSessions(s1, "box", waitRow)
		s1.InteractionRaised(t.Context(), assistant.InteractionRaised{Interaction: ix})
		s1.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: ix})

		waitChan(t, "in-flight decision AskPost", 8*time.Second, askEntered)
		fence.lapse()
		// Wait briefly for the cancelled AskPost to unwind before renewing the fence.
		pollUntil(120*time.Millisecond, func() bool { return false })
		fence.renew()

		// Across several report retry intervals after renewal, neither the decision card nor the report card may repost.
		if pollUntil(1500*time.Millisecond, func() bool { return askPosts.Load() > 1 || reportPosts.Load() > 1 }) {
			t.Errorf("lapse during in-flight AskPost doubled cards after renewal: askPosts=%d reportPosts=%d (want 1, 1)",
				askPosts.Load(), reportPosts.Load())
		}
		if got := askPosts.Load(); got != 1 {
			t.Errorf("decision card posts = %d, want 1", got)
		}
		if got := reportPosts.Load(); got != 1 {
			t.Errorf("report card posts = %d, want 1", got)
		}

		stopMgr()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
		s1.Close()
	})

	t.Run("unattempted_ask_deferred_as_ask_only", func(t *testing.T) {
		database := openIsolatedManagerDB(t)
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
			t.Fatal(err)
		}
		fence := newControllableFence()
		hub := newStopGateHub(t)
		agent1, agent2 := "01a27901-r2ask-a", "01a27901-r2ask-b"
		ix1 := proto.Interaction{
			ID: "ix-r2-batch-1", MachineID: "box", SessionID: agent1,
			Kind:      proto.IxQuestion,
			Questions: []proto.Question{{Question: "First decision question?", Options: []proto.QuestionOption{{Label: "Yes"}}}},
			CreatedAt: time.Now().UTC(),
		}
		ix2 := proto.Interaction{
			ID: "ix-r2-batch-2", MachineID: "box", SessionID: agent2,
			Kind:      proto.IxQuestion,
			Questions: []proto.Question{{Question: "Second decision question?", Options: []proto.QuestionOption{{Label: "Yes"}}}},
			CreatedAt: time.Now().UTC(),
		}

		var ask1Posts, ask2Posts, reportPosts atomic.Int64
		firstAskEntered := make(chan struct{})
		var firstAskOnce sync.Once
		hub.hookMu.Lock()
		hub.onAppCall = func(ctx context.Context, p assistant.AppCall) (bool, json.RawMessage, error) {
			if p.AppID == assistantwire.AppInteractions && p.Method == assistantwire.InteractionsGet {
				var req struct {
					ID string `json:"interaction_id"`
				}
				_ = json.Unmarshal(p.Params, &req)
				ix := ix1
				if req.ID == ix2.ID {
					ix = ix2
				}
				raw, _ := json.Marshal(map[string]any{"ok": true, "interaction": ix})
				return true, raw, nil
			}
			if p.AppID != assistantwire.AppFeishu {
				return false, nil, nil
			}
			switch p.Method {
			case assistantwire.FeishuStatusGet:
				// Cards: false so both decisions go through sendReports -> postReportAsks in one batch.
				raw, _ := json.Marshal(assistantwire.FeishuStatus{
					Ready: true, Enabled: true, Owner: "ou_owner", PairedAt: time.Unix(100, 0),
					Features: assistantwire.FeishuFeatures{Main: true, Reports: true, ReportSteps: true},
				})
				return true, raw, nil
			case assistantwire.FeishuPost:
				var m struct {
					Card string `json:"card"`
				}
				_ = json.Unmarshal(p.Params, &m)
				switch {
				case strings.Contains(m.Card, ix1.ID) && strings.Contains(m.Card, `"a":"ix"`):
					if ask1Posts.Add(1) == 1 {
						firstAskOnce.Do(func() { close(firstAskEntered) })
						<-ctx.Done()
						return true, nil, ctx.Err()
					}
				case strings.Contains(m.Card, ix2.ID) && strings.Contains(m.Card, `"a":"ix"`):
					if ask2Posts.Add(1) == 1 {
						var wasFirst bool
						firstAskOnce.Do(func() { wasFirst = true; close(firstAskEntered) })
						if wasFirst {
							<-ctx.Done()
							return true, nil, ctx.Err()
						}
					}
				default:
					reportPosts.Add(1)
				}
				return true, json.RawMessage(`{"message_id":"om_r2_batch"}`), nil
			}
			return false, nil, nil
		}
		hub.hookMu.Unlock()

		s1 := newStopGateService(t, hub, database, &testTaskTimings{
			ReportDelay: 60 * time.Millisecond,
			ReportRetry: 40 * time.Millisecond,
		}, fence)
		stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
		// Create two tasks so one report batch carries two decisions.
		t0 := time.Now().UTC().Add(-2 * time.Minute)
		hub.setConnectedAt("box", t0)
		hub.setSessions("box",
			rr5Codex(agent1, "box", "Agent1", proto.StatusIdle, proto.StateIdle, t0, 10),
			rr5Codex(agent2, "box", "Agent2", proto.StatusIdle, proto.StateIdle, t0, 10),
		)
		hub.setItems(agent1, closedCodexItems(t0, agent1+"-t0", "Ready.")...)
		hub.setItems(agent2, closedCodexItems(t0, agent2+"-t0", "Ready.")...)
		for _, pair := range [][2]string{{agent1, "R2 batch task 1"}, {agent2, "R2 batch task 2"}} {
			if _, err := runToolOn(t, s1, "server", "main0001", "agent_send", map[string]any{
				"machine": "box", "session_id": pair[0], "text": "Work",
				"task": map[string]any{"title": pair[1], "done_when": []string{"done"}},
			}); err != nil {
				t.Fatalf("agent_send %s: %v", pair[0], err)
			}
		}

		cancel1 := registerAskCard(t, s1, hub, ix1)
		defer cancel1()
		cancel2 := registerAskCard(t, s1, hub, ix2)
		defer cancel2()
		r1 := rr5Codex(agent1, "box", "Agent1", proto.StatusBlocked, proto.StateNeedsYou, time.Now().UTC(), 15)
		r1.PendingInteractions = 1
		r2 := rr5Codex(agent2, "box", "Agent2", proto.StatusBlocked, proto.StateNeedsYou, time.Now().UTC(), 15)
		r2.PendingInteractions = 1
		hub.setSessions("box", r1, r2)
		rr5NodeSessions(s1, "box", r1, r2)
		s1.InteractionRaised(t.Context(), assistant.InteractionRaised{Interaction: ix1})
		s1.InteractionRaised(t.Context(), assistant.InteractionRaised{Interaction: ix2})
		s1.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: ix1})
		s1.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: ix2})

		waitChan(t, "first decision AskPost in batch", 8*time.Second, firstAskEntered)
		fence.lapse()
		pollUntil(120*time.Millisecond, func() bool { return false })
		fence.renew()

		// The second (never-attempted) decision must still be delivered after renewal, while neither decision doubles
		// and the report card is not re-posted.
		if !pollUntil(5*time.Second, func() bool { return ask1Posts.Load() == 1 && ask2Posts.Load() == 1 }) {
			t.Fatalf("after renewal: ask1=%d ask2=%d report=%d, want 1, 1, 1", ask1Posts.Load(), ask2Posts.Load(), reportPosts.Load())
		}
		if pollUntil(300*time.Millisecond, func() bool { return ask1Posts.Load() > 1 || ask2Posts.Load() > 1 || reportPosts.Load() > 1 }) {
			t.Errorf("deferred ask-only retry doubled cards: ask1=%d ask2=%d report=%d, want 1, 1, 1",
				ask1Posts.Load(), ask2Posts.Load(), reportPosts.Load())
		}

		stopMgr()
		waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
		s1.Close()
	})
}

type judgeOutcomeCountingStore struct {
	*db.DB
	mu      sync.Mutex
	samples []db.JudgeSample
}

func (s *judgeOutcomeCountingStore) AddJudgeOutcome(ctx context.Context, at time.Time, sample db.JudgeSample) error {
	s.mu.Lock()
	s.samples = append(s.samples, sample)
	s.mu.Unlock()
	return s.DB.AddJudgeOutcome(ctx, at, sample)
}

func (s *judgeOutcomeCountingStore) autoFailureSamples() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, sm := range s.samples {
		if sm.Operation == "done_auto" && sm.Result != "ok" {
			n++
		}
	}
	return n
}

// TestWriterLeaseLapseDuringDoneJudgmentDefersWithoutCountingFailure verifies that when a completion-judgment model
// call fails with db.ErrWriterLeaseLost during a transient writer-lease lapse (supervision not stopped),
// autoFinishTaskMode does not bump JudgeFailures, does not set JudgeError, does not record a CloseAuto failure sample,
// and cleanly judges the turn once the fence renews.
func TestWriterLeaseLapseDuringDoneJudgmentDefersWithoutCountingFailure(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	fence := newControllableFence()
	hub := newStopGateHub(t)
	parentID := "01a27901-dlapse-1"

	judgeEntered := make(chan struct{})
	var judgeEnteredOnce sync.Once
	var blockFirstJudge atomic.Bool
	blockFirstJudge.Store(true)
	var judgeCalls atomic.Int64

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "Implemented and verified.") {
			judgeCalls.Add(1)
			if blockFirstJudge.Load() {
				judgeEnteredOnce.Do(func() { close(judgeEntered) })
				<-r.Context().Done()
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content": []any{map[string]any{"type": "text", "text": `{"verdict":"done","reason":"verified after renewal"}`}}, "stop_reason": "end_turn",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"content": []any{map[string]any{"type": "text", "text": `{}`}}, "stop_reason": "end_turn",
		})
	}))
	t.Cleanup(srv.Close)
	hub.resumeFakeHub.mu.Lock()
	hub.hello.Models.AI.BaseURL = srv.URL
	hub.resumeFakeHub.mu.Unlock()

	st1 := &judgeOutcomeCountingStore{DB: database}
	s1 := newStopGateService(t, hub, st1, nil, fence)
	stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
	todoID := createStopGateTodo(t, s1, hub, parentID, "Done judge lapse task")

	// Start and finish a work turn so autoFinishTaskMode calls the done judge model.
	now := time.Now().UTC()
	hub.setConnectedAt("box", now)
	working := rr5Codex(parentID, "box", "Parent", proto.StatusWorking, proto.StateWorking, now, 11)
	hub.setSessions("box", working)
	rr5NodeSessions(s1, "box", working)
	s1.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})

	t1 := now.Add(time.Second)
	hub.setItems(parentID, closedCodexItems(t1, "dlapse-t1", "Implemented and verified.")...)
	idle := rr5Codex(parentID, "box", "Parent", proto.StatusIdle, proto.StateIdle, t1, 12)
	hub.setSessions("box", idle)
	rr5NodeSessions(s1, "box", idle)

	waitChan(t, "done judge model call", 8*time.Second, judgeEntered)
	blockFirstJudge.Store(false)
	fence.lapse()

	// Wait for the lapsed judgment pass to finish and let supervision sweeps run while lapsed.
	type turnRow struct {
		State         string          `json:"state"`
		Judged        json.RawMessage `json:"judged"`
		JudgeFailures int             `json:"judge_failures"`
		JudgeError    string          `json:"judge_error"`
	}
	type turnsDoc struct {
		Turns map[string]turnRow `json:"turns"`
	}
	checkTurn := func() (turnRow, bool) {
		var doc turnsDoc
		ok, err := database.Setting(t.Context(), "assistant.task_turns", &doc)
		if err != nil || !ok {
			return turnRow{}, false
		}
		row, exists := doc.Turns[todoID]
		return row, exists
	}
	// Wait past taskDoneRetryAfter (3s) while lapsed: immediateRetry, JudgeFailures++ and CloseAuto failure recording
	// must all be skipped on a transient writer-lease lapse.
	pollUntil(4*time.Second, func() bool {
		row, ok := checkTurn()
		return (ok && (row.JudgeFailures > 0 || row.JudgeError != "")) || st1.autoFailureSamples() > 0
	})
	row, ok := checkTurn()
	if !ok {
		t.Fatal("task_turns entry missing for todo")
	}
	if row.JudgeFailures != 0 || row.JudgeError != "" {
		t.Fatalf("transient writer-lease lapse counted a done-judge failure: judge_failures=%d judge_error=%q", row.JudgeFailures, row.JudgeError)
	}
	if n := st1.autoFailureSamples(); n != 0 {
		t.Fatalf("transient writer-lease lapse recorded %d CloseAuto failure sample(s), want 0", n)
	}

	// Renew the fence: the unjudged turn must now be judged cleanly and reach pending_review.
	fence.renew()
	if code, body := resumeHTTPJSON(t, s1, http.MethodPost, "/api/v1/todos/"+todoID+"/done-check", map[string]any{"apply": true}); code != http.StatusOK {
		t.Fatalf("POST done-check after fence renewal: %d %s", code, body)
	}
	if !pollUntil(5*time.Second, func() bool {
		return readStaleTodo(t, s1, todoID).Supervision.State == "pending_review"
	}) {
		cur := readStaleTodo(t, s1, todoID)
		t.Fatalf("turn was not judged after fence renewed: state=%q judgeCalls=%d", cur.Supervision.State, judgeCalls.Load())
	}

	stopMgr()
	waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
	s1.Close()
}

// TestAdv36768R3SlowChatDoesNotDropUntriedDecision verifies on real Postgres 18 that during normal running (no lease
// lapse, no stop), a slow chat where the report card takes 55s and the first decision card times out does not silently
// drop the remaining untried decision card in the same batch: every decision card gets its own 30s stop-only context
// and is still tried.
func TestAdv36768R3SlowChatDoesNotDropUntriedDecision(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	fence := newControllableFence()
	hub := newStopGateHub(t)
	agent1, agent2 := "01a27901-r3slow-a", "01a27901-r3slow-b"
	ix1 := proto.Interaction{
		ID: "ix-r3-slow-1", MachineID: "box", SessionID: agent1,
		Kind:      proto.IxQuestion,
		Questions: []proto.Question{{Question: "Slow batch decision A?", Options: []proto.QuestionOption{{Label: "Yes"}}}},
		CreatedAt: time.Now().UTC(),
	}
	ix2 := proto.Interaction{
		ID: "ix-r3-slow-2", MachineID: "box", SessionID: agent2,
		Kind:      proto.IxQuestion,
		Questions: []proto.Question{{Question: "Slow batch decision B?", Options: []proto.QuestionOption{{Label: "Yes"}}}},
		CreatedAt: time.Now().UTC(),
	}

	var ask1Posts, ask2Posts, reportPosts atomic.Int64
	var firstAsk atomic.Bool
	firstAskEntered := make(chan struct{})
	firstAskDone := make(chan struct{})
	var firstEnteredOnce, firstDoneOnce sync.Once

	hub.hookMu.Lock()
	hub.onAppCall = func(ctx context.Context, p assistant.AppCall) (bool, json.RawMessage, error) {
		if p.AppID == assistantwire.AppInteractions && p.Method == assistantwire.InteractionsGet {
			var req struct {
				ID string `json:"interaction_id"`
			}
			_ = json.Unmarshal(p.Params, &req)
			ix := ix1
			if req.ID == ix2.ID {
				ix = ix2
			}
			raw, _ := json.Marshal(map[string]any{"ok": true, "interaction": ix})
			return true, raw, nil
		}
		if p.AppID != assistantwire.AppFeishu {
			return false, nil, nil
		}
		switch p.Method {
		case assistantwire.FeishuStatusGet:
			// Cards: false so both decisions route through sendReports -> postReportAsks in one batch.
			raw, _ := json.Marshal(assistantwire.FeishuStatus{
				Ready: true, Enabled: true, Owner: "ou_owner", PairedAt: time.Unix(100, 0),
				Features: assistantwire.FeishuFeatures{Main: true, Reports: true, ReportSteps: true},
			})
			return true, raw, nil
		case assistantwire.FeishuPost:
			var m struct {
				Card string `json:"card"`
			}
			_ = json.Unmarshal(p.Params, &m)
			isAsk1 := strings.Contains(m.Card, ix1.ID) && strings.Contains(m.Card, `"a":"ix"`)
			isAsk2 := strings.Contains(m.Card, ix2.ID) && strings.Contains(m.Card, `"a":"ix"`)
			switch {
			case isAsk1 || isAsk2:
				if isAsk1 {
					ask1Posts.Add(1)
				} else {
					ask2Posts.Add(1)
				}
				if firstAsk.CompareAndSwap(false, true) {
					firstEnteredOnce.Do(func() { close(firstAskEntered) })
					<-ctx.Done()
					firstDoneOnce.Do(func() { close(firstAskDone) })
					return true, nil, ctx.Err()
				}
				return true, json.RawMessage(`{"message_id":"om_r3_slow_ask2"}`), nil
			default:
				reportPosts.Add(1)
				timer := time.NewTimer(55 * time.Second)
				defer timer.Stop()
				select {
				case <-ctx.Done():
					return true, nil, ctx.Err()
				case <-timer.C:
					return true, json.RawMessage(`{"message_id":"om_r3_slow_report"}`), nil
				}
			}
		}
		return false, nil, nil
	}
	hub.hookMu.Unlock()

	s1 := newStopGateService(t, hub, database, &testTaskTimings{
		ReportDelay: 60 * time.Millisecond,
		ReportRetry: 40 * time.Millisecond,
	}, fence)
	stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
	t0 := time.Now().UTC().Add(-2 * time.Minute)
	hub.setConnectedAt("box", t0)
	hub.setSessions("box",
		rr5Codex(agent1, "box", "Agent1", proto.StatusIdle, proto.StateIdle, t0, 10),
		rr5Codex(agent2, "box", "Agent2", proto.StatusIdle, proto.StateIdle, t0, 10),
	)
	hub.setItems(agent1, closedCodexItems(t0, agent1+"-t0", "Ready.")...)
	hub.setItems(agent2, closedCodexItems(t0, agent2+"-t0", "Ready.")...)
	for _, pair := range [][2]string{{agent1, "R3 slow task A"}, {agent2, "R3 slow task B"}} {
		if _, err := runToolOn(t, s1, "server", "main0001", "agent_send", map[string]any{
			"machine": "box", "session_id": pair[0], "text": "Work",
			"task": map[string]any{"title": pair[1], "done_when": []string{"done"}},
		}); err != nil {
			t.Fatalf("agent_send %s: %v", pair[0], err)
		}
	}

	cancel1 := registerAskCard(t, s1, hub, ix1)
	defer cancel1()
	cancel2 := registerAskCard(t, s1, hub, ix2)
	defer cancel2()
	r1 := rr5Codex(agent1, "box", "Agent1", proto.StatusBlocked, proto.StateNeedsYou, time.Now().UTC(), 15)
	r1.PendingInteractions = 1
	r2 := rr5Codex(agent2, "box", "Agent2", proto.StatusBlocked, proto.StateNeedsYou, time.Now().UTC(), 15)
	r2.PendingInteractions = 1
	hub.setSessions("box", r1, r2)
	rr5NodeSessions(s1, "box", r1, r2)
	s1.InteractionRaised(t.Context(), assistant.InteractionRaised{Interaction: ix1})
	s1.InteractionRaised(t.Context(), assistant.InteractionRaised{Interaction: ix2})
	s1.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: ix1})
	s1.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: ix2})

	waitChan(t, "first decision AskPost after slow report card", 70*time.Second, firstAskEntered)
	waitChan(t, "first decision AskPost timeout", 40*time.Second, firstAskDone)

	if !pollUntil(5*time.Second, func() bool { return ask1Posts.Load() >= 1 && ask2Posts.Load() >= 1 }) {
		t.Fatalf("slow chat dropped untried decision: ask1=%d ask2=%d report=%d (want 1, 1, 1)",
			ask1Posts.Load(), ask2Posts.Load(), reportPosts.Load())
	}
	if ask1Posts.Load() != 1 || ask2Posts.Load() != 1 || reportPosts.Load() != 1 {
		t.Errorf("unexpected post counts after slow chat: ask1=%d ask2=%d report=%d (want 1, 1, 1)",
			ask1Posts.Load(), ask2Posts.Load(), reportPosts.Load())
	}

	stopMgr()
	waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
	s1.Close()
}

// TestAdv36768R4LapseBetweenHeldCheckAndSendDefersDecision verifies on real Postgres 18 that when the writer-lease
// fence lapses after postReportAsks checks Held() and before AskPost's own send binds the fence (so DoSend refuses
// with ErrSendNotStarted before anything goes over the wire), the refused decision card and any remaining unattempted
// decision cards in the batch are deferred as ask-only and posted exactly once after the lease renews, without
// re-posting the report card.
func TestAdv36768R4LapseBetweenHeldCheckAndSendDefersDecision(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	fence := newControllableFence()
	hub := newStopGateHub(t)
	agent1, agent2 := "01a27901-r4race-a", "01a27901-r4race-b"
	ix1 := proto.Interaction{
		ID: "ix-r4-between-1", MachineID: "box", SessionID: agent1,
		Kind:      proto.IxQuestion,
		Questions: []proto.Question{{Question: "R4 window decision A?", Options: []proto.QuestionOption{{Label: "Yes"}}}},
		CreatedAt: time.Now().UTC(),
	}
	ix2 := proto.Interaction{
		ID: "ix-r4-between-2", MachineID: "box", SessionID: agent2,
		Kind:      proto.IxQuestion,
		Questions: []proto.Question{{Question: "R4 window decision B?", Options: []proto.QuestionOption{{Label: "Yes"}}}},
		CreatedAt: time.Now().UTC(),
	}

	var ask1Posts, ask2Posts, reportPosts atomic.Int64
	var reportPosted, lapsedInWindow atomic.Bool
	windowEntered := make(chan struct{})
	var windowOnce sync.Once

	fence.setLapseAfterNext(func() bool {
		if !reportPosted.Load() {
			return false
		}
		if !strings.Contains(string(debug.Stack()), "postReportAsks") {
			return false
		}
		lapsedInWindow.Store(true)
		windowOnce.Do(func() { close(windowEntered) })
		return true
	})

	hub.hookMu.Lock()
	hub.onAppCall = func(ctx context.Context, p assistant.AppCall) (bool, json.RawMessage, error) {
		if p.AppID == assistantwire.AppInteractions && p.Method == assistantwire.InteractionsGet {
			var req struct {
				ID string `json:"interaction_id"`
			}
			_ = json.Unmarshal(p.Params, &req)
			ix := ix1
			if req.ID == ix2.ID {
				ix = ix2
			}
			raw, _ := json.Marshal(map[string]any{"ok": true, "interaction": ix})
			return true, raw, nil
		}
		if p.AppID != assistantwire.AppFeishu {
			return false, nil, nil
		}
		switch p.Method {
		case assistantwire.FeishuStatusGet:
			// Cards: false so both decisions route through sendReports -> postReportAsks in one batch.
			raw, _ := json.Marshal(assistantwire.FeishuStatus{
				Ready: true, Enabled: true, Owner: "ou_owner", PairedAt: time.Unix(100, 0),
				Features: assistantwire.FeishuFeatures{Main: true, Reports: true, ReportSteps: true},
			})
			return true, raw, nil
		case assistantwire.FeishuPost:
			var m struct {
				Card string `json:"card"`
			}
			_ = json.Unmarshal(p.Params, &m)
			switch {
			case strings.Contains(m.Card, ix1.ID) && strings.Contains(m.Card, `"a":"ix"`):
				ask1Posts.Add(1)
				return true, json.RawMessage(`{"message_id":"om_r4_ask1"}`), nil
			case strings.Contains(m.Card, ix2.ID) && strings.Contains(m.Card, `"a":"ix"`):
				ask2Posts.Add(1)
				return true, json.RawMessage(`{"message_id":"om_r4_ask2"}`), nil
			default:
				reportPosts.Add(1)
				reportPosted.Store(true)
				return true, json.RawMessage(`{"message_id":"om_r4_report"}`), nil
			}
		}
		return false, nil, nil
	}
	hub.hookMu.Unlock()

	s1 := newStopGateService(t, hub, database, &testTaskTimings{
		ReportDelay: 60 * time.Millisecond,
		ReportRetry: 40 * time.Millisecond,
	}, fence)
	stopMgr, stopped, _ := startBusHubRun(t, s1, helloHub(t))
	t0 := time.Now().UTC().Add(-2 * time.Minute)
	hub.setConnectedAt("box", t0)
	hub.setSessions("box",
		rr5Codex(agent1, "box", "Agent1", proto.StatusIdle, proto.StateIdle, t0, 10),
		rr5Codex(agent2, "box", "Agent2", proto.StatusIdle, proto.StateIdle, t0, 10),
	)
	hub.setItems(agent1, closedCodexItems(t0, agent1+"-t0", "Ready.")...)
	hub.setItems(agent2, closedCodexItems(t0, agent2+"-t0", "Ready.")...)
	for _, pair := range [][2]string{{agent1, "R4 race task A"}, {agent2, "R4 race task B"}} {
		if _, err := runToolOn(t, s1, "server", "main0001", "agent_send", map[string]any{
			"machine": "box", "session_id": pair[0], "text": "Work",
			"task": map[string]any{"title": pair[1], "done_when": []string{"done"}},
		}); err != nil {
			t.Fatalf("agent_send %s: %v", pair[0], err)
		}
	}

	cancel1 := registerAskCard(t, s1, hub, ix1)
	defer cancel1()
	cancel2 := registerAskCard(t, s1, hub, ix2)
	defer cancel2()
	r1 := rr5Codex(agent1, "box", "Agent1", proto.StatusBlocked, proto.StateNeedsYou, time.Now().UTC(), 15)
	r1.PendingInteractions = 1
	r2 := rr5Codex(agent2, "box", "Agent2", proto.StatusBlocked, proto.StateNeedsYou, time.Now().UTC(), 15)
	r2.PendingInteractions = 1
	hub.setSessions("box", r1, r2)
	rr5NodeSessions(s1, "box", r1, r2)
	s1.InteractionRaised(t.Context(), assistant.InteractionRaised{Interaction: ix1})
	s1.InteractionRaised(t.Context(), assistant.InteractionRaised{Interaction: ix2})
	s1.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: ix1})
	s1.InteractionAnnounced(t.Context(), assistant.InteractionAnnounced{Interaction: ix2})

	waitChan(t, "lapse between postReportAsks Held() check and DoSend", 8*time.Second, windowEntered)
	// Wait briefly while lapsed so the refused AskPost unwinds and defers before renewal.
	pollUntil(250*time.Millisecond, func() bool { return false })
	if ask1Posts.Load() != 0 || ask2Posts.Load() != 0 {
		t.Fatalf("decision card reached FeishuPost while fence was lapsed: ask1=%d ask2=%d", ask1Posts.Load(), ask2Posts.Load())
	}

	fence.renew()
	if !pollUntil(3*time.Second, func() bool { return ask1Posts.Load() == 1 && ask2Posts.Load() == 1 }) {
		t.Fatalf("decision card refused before send by lapse was dropped after renewal: ask1=%d ask2=%d report=%d (want 1, 1, 1)",
			ask1Posts.Load(), ask2Posts.Load(), reportPosts.Load())
	}
	if pollUntil(500*time.Millisecond, func() bool { return ask1Posts.Load() > 1 || ask2Posts.Load() > 1 || reportPosts.Load() > 1 }) {
		t.Errorf("deferred ask-only retry doubled cards: ask1=%d ask2=%d report=%d (want 1, 1, 1)",
			ask1Posts.Load(), ask2Posts.Load(), reportPosts.Load())
	}

	stopMgr()
	waitChan(t, "Manager 1 BusHub.Run stop", 8*time.Second, stopped)
	s1.Close()
}
