package curate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestRunDailyRefusalRetryForgetSourcesEndToEnd covers P0-1:
//   - ForgetSources scans and removes uncommitted checkpoints containing stage1-refusal-retry.json.gz;
//   - forgetInDailyCheckpoints fails closed on corrupt gzip, symlinks, and leftover temp files;
//   - in-memory ForgottenSources filters Units, RefusedEntries, and RecordingRes on restore.
func TestRunDailyRefusalRetryForgetSourcesEndToEnd(t *testing.T) {
	day := "2026-12-06"
	updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)

	t.Run("ForgetSources_removes_checkpoint_with_refusal_retry_snapshot", func(t *testing.T) {
		eRef, dRef := makeSynthAssistantEntry("orchard-ref-01", "Persona 对话 · 果园拒读", updated)
		eOK, dOK := makeSynthAssistantEntry("orchard-ok-01", "Persona 对话 · 果园正常", updated)
		c, _, _, stateDir, _ := newRefusalRetryFixture(
			t, day, updated,
			[]wire.KBEntry{eRef, eOK},
			map[string]wire.KBDetail{"chats/orchard-ref-01": dRef, "chats/orchard-ok-01": dOK},
			map[string]wire.KBDayResult{
				"orchard-ok-01@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: 果园内容。"}}},
			},
			map[string]error{"orchard-ref-01": synthRefusedErr("bad_request", "Refused.")},
		)
		if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 0); !errors.Is(err, ErrDailyReadRefusedRetry) {
			t.Fatalf("attempt 1 err=%v, want ErrDailyReadRefusedRetry", err)
		}
		ckptDir := DailyCheckpointDir(stateDir, day)
		if _, err := os.Stat(refusalRetrySnapshotPath(ckptDir)); err != nil {
			t.Fatalf("expected refusal-retry snapshot before ForgetSources: %v", err)
		}
		if _, err := c.ForgetSources([]string{"orchard"}); err != nil {
			t.Fatalf("ForgetSources(orchard) failed: %v", err)
		}
		if _, err := os.Stat(ckptDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected uncommitted checkpoint holding forgotten source to be removed, stat err=%v", err)
		}
	})

	t.Run("forget_fails_closed_on_corrupt_symlink_and_temp_refusal_retry", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			fileName string
			symlink  bool
		}{
			{name: "corrupt_gzip", fileName: dailyStage1RefusalRetryFile},
			{name: "symlink", fileName: dailyStage1RefusalRetryFile, symlink: true},
			{name: "orphan_temp", fileName: dailyStage1RefusalRetryTempPrefix + "12345"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dataDir := t.TempDir()
				dir := DailyCheckpointDir(dataDir, day)
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				meta, _ := json.Marshal(DailyCheckpointMeta{Version: DailyCheckpointVersion, Day: day})
				if err := os.WriteFile(filepath.Join(dir, dailyMetaFile), meta, 0o600); err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(dir, tc.fileName)
				var outside string
				if tc.symlink {
					outside = filepath.Join(t.TempDir(), "outside.json")
					if err := os.WriteFile(outside, []byte("orchard-01"), 0o600); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(outside, target); err != nil {
						t.Skipf("symlinks unavailable: %v", err)
					}
				} else if err := os.WriteFile(target, []byte("not-gzip"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := forgetInDailyCheckpoints(dataDir, [][]byte{[]byte("orchard-")}, func(string) bool { return false }, func(string, ...any) {}); err != nil {
					t.Fatalf("forgetInDailyCheckpoints err: %v", err)
				}
				if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unverifiable checkpoint was not removed: %v", err)
				}
				if outside != "" {
					if _, err := os.Stat(outside); err != nil {
						t.Fatalf("symlink outside target must remain untouched: %v", err)
					}
				}
			})
		}
	})

	t.Run("restore_filters_in_memory_forgotten_units_refused_and_recording_res", func(t *testing.T) {
		eRefForgotten, dRefForgotten := makeSynthAssistantEntry("orchard-ref", "Persona 对话 · 被遗忘拒读", updated)
		eOKForgotten, dOKForgotten := makeSynthAssistantEntry("orchard-ok", "Persona 对话 · 被遗忘正常", updated)
		eOKKeep, dOKKeep := makeSynthAssistantEntry("harbor-ok", "Persona 对话 · 保留正常", updated)
		c, src, st, _, _ := newRefusalRetryFixture(
			t, day, updated,
			[]wire.KBEntry{eRefForgotten, eOKForgotten, eOKKeep},
			map[string]wire.KBDetail{
				"chats/orchard-ref": dRefForgotten,
				"chats/orchard-ok":  dOKForgotten,
				"chats/harbor-ok":   dOKKeep,
			},
			map[string]wire.KBDayResult{
				"orchard-ok@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: 果园旧消息。"}}},
				"harbor-ok@" + day:  {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:05 我: 港口正常消息。"}}},
			},
			map[string]error{"orchard-ref": synthRefusedErr("bad_request", "Refused.")},
		)
		if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 0); !errors.Is(err, ErrDailyReadRefusedRetry) {
			t.Fatalf("attempt 1 err=%v, want ErrDailyReadRefusedRetry", err)
		}
		// Simulate an in-flight/in-memory forgotten source prefix before attempt 2.
		st.Lock()
		if st.S.ForgottenSources == nil {
			st.S.ForgottenSources = map[string]uint64{}
		}
		st.S.ForgottenSources["orchard"] = 1
		st.Unlock()

		run, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 1)
		if err != nil {
			t.Fatalf("attempt 2 after forgetting refused source should finish cleanly: %v", err)
		}
		if got := run.Counts["read_refused_skipped"]; got != 0 {
			t.Fatalf("read_refused_skipped = %d, want 0 (forgotten refused entry filtered)", got)
		}
		if got := src.dayCallCount("orchard-ref"); got != 1 {
			t.Fatalf("forgotten refused entry must not be re-read on attempt 2, got %d calls", got)
		}
		st.Lock()
		admitted := slices.Clone(st.S.Admitted[day])
		st.Unlock()
		for _, ref := range admitted {
			if strings.Contains(ref, "orchard") {
				t.Fatalf("forgotten source leaked into Admitted: %v", admitted)
			}
		}
		if !slices.Contains(admitted, "chats/harbor-ok") {
			t.Fatalf("expected chats/harbor-ok admitted, got %v", admitted)
		}
	})
}

// TestRunDailyRefusalRetryDisablingRecordingsSwitchDropsOldRecordings covers P1-1:
// turning off K11Recordings during backoff invalidates the refusal-retry snapshot and
// ensures no recording is restored or re-read on retry.
func TestRunDailyRefusalRetryDisablingRecordingsSwitchDropsOldRecordings(t *testing.T) {
	day := "2026-12-06"
	updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)

	eRef, dRef := makeSynthAssistantEntry("persona-k11-ref", "Persona 对话 · 拒读", updated)
	eOK, dOK := makeSynthAssistantEntry("persona-k11-ok", "Persona 对话 · 正常", updated)
	recEntry := wire.KBEntry{Kind: "recordings", ID: "rec-k11-1", Name: "Morning Sync", Updated: updated}
	recDetail := wire.KBDetail{
		Kind:    "recordings",
		ID:      "rec-k11-1",
		Meta:    json.RawMessage(`{"id":"rec-k11-1","name":"Morning Sync","kind":"meeting","started_at":"2026-12-06T09:00:00Z"}`),
		Summary: "09:00 我: 讨论发布排期。",
	}

	c, baseSrc, st, _, _ := newRefusalRetryFixture(
		t, day, updated,
		[]wire.KBEntry{eRef, eOK, recEntry},
		map[string]wire.KBDetail{
			"chats/persona-k11-ref": dRef,
			"chats/persona-k11-ok":  dOK,
			"recordings/rec-k11-1":  recDetail,
		},
		map[string]wire.KBDayResult{
			"persona-k11-ok@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: 正常内容。"}}},
		},
		map[string]error{"persona-k11-ref": synthRefusedErr("bad_request", "Refused.")},
	)
	var recGetCalls atomic.Int32
	c.Src = &recordingGetCountSource{Source: baseSrc, recGetCalls: &recGetCalls}

	if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 0); !errors.Is(err, ErrDailyReadRefusedRetry) {
		t.Fatalf("attempt 1 err=%v, want ErrDailyReadRefusedRetry", err)
	}
	if recGetCalls.Load() == 0 {
		t.Fatalf("expected recording to be read on attempt 1 when K11 is enabled")
	}

	// Disable K11Recordings during backoff.
	recGetCalls.Store(0)
	st.Lock()
	if st.S.Switches == nil {
		st.S.Switches = map[string]entry.SwitchSetting{}
	}
	st.S.Switches[entry.K11Recordings] = entry.SwitchSetting{Value: "off", By: "user"}
	st.Unlock()

	run, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, DailyReadRefusalRetries)
	if err != nil {
		t.Fatalf("attempt 3 after disabling K11 failed: %v", err)
	}
	if run == nil || run.Counts["read_refused_skipped"] != 1 {
		t.Fatalf("unexpected run after disabling K11: %+v", run)
	}
	if got := recGetCalls.Load(); got != 0 {
		t.Fatalf("recording Get() called %d times after K11 disabled, want 0", got)
	}
	st.Lock()
	admitted := slices.Clone(st.S.Admitted[day])
	st.Unlock()
	for _, ref := range admitted {
		if strings.HasPrefix(ref, "recordings/") {
			t.Fatalf("disabled recording leaked into Admitted: %v", admitted)
		}
	}
}

type recordingGetCountSource struct {
	kbsrc.Source
	recGetCalls *atomic.Int32
}

func (s *recordingGetCountSource) Get(ctx context.Context, kind, id string) (wire.KBDetail, error) {
	if kind == "recordings" {
		s.recGetCalls.Add(1)
	}
	return s.Source.Get(ctx, kind, id)
}

// TestRunDailyRefusalRetryRestartPreservesConvsrcUnverifiedAndMeta covers P1-2:
// across a simulated process restart (reopened Store + fresh real convsrc.Source),
// retryRefusedUnits seeds persisted ConversationSnapshot metadata so an unverified
// spawned conversation still enforces hasRealUserTurn and a human spawned conversation
// keeps its title and hub_origin:spawned tag without re-running Recent.
func TestRunDailyRefusalRetryRestartPreservesConvsrcUnverifiedAndMeta(t *testing.T) {
	day := "2026-12-06"
	dayStart := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)

	var (
		mu             sync.Mutex
		refuseUnverif  = true
		unverifBotMsgs = []wire.AssistantMessage{
			{Seq: 1, At: dayStart.Add(2 * time.Hour), Role: wire.AssistantRoleUser, Text: "[cron] scheduled check automated heartbeat"},
			{Seq: 2, At: dayStart.Add(2*time.Hour + time.Minute), Role: wire.AssistantRoleAssistant, Text: "All clear."},
		}
		unverifHumanMsgs = []wire.AssistantMessage{
			{Seq: 1, At: dayStart.Add(3 * time.Hour), Role: wire.AssistantRoleUser, Text: "以后所有发版脚本先跑 dry-run。"},
			{Seq: 2, At: dayStart.Add(3*time.Hour + time.Minute), Role: wire.AssistantRoleAssistant, Text: "明白。"},
		}
		okMsgs = []wire.AssistantMessage{
			{Seq: 1, At: dayStart.Add(1 * time.Hour), Role: wire.AssistantRoleUser, Text: "今天同步了发布清单。"},
			{Seq: 2, At: dayStart.Add(1*time.Hour + time.Minute), Role: wire.AssistantRoleAssistant, Text: "好的。"},
		}
	)

	// Use real convsrc.Hub + startPagedKBHub so Recent() genuinely sets unverified=true on probe timeout.
	srv := &pagedKBServer{
		convs: []map[string]any{
			{"id": "ok-1", "title": "Main Chat", "updated": dayStart.Add(1 * time.Hour), "origin": "user"},
			{"id": "sp-bot", "title": "Cron Bot SPACE:ops", "updated": dayStart.Add(2 * time.Hour), "origin": "spawned"},
			{"id": "sp-human", "title": "Human Spawn SPACE:release", "updated": dayStart.Add(3 * time.Hour), "origin": "spawned"},
		},
		convMsgs: map[string][]wire.AssistantMessage{
			"ok-1":     okMsgs,
			"sp-bot":   unverifBotMsgs,
			"sp-human": unverifHumanMsgs,
		},
	}
	hub := startPagedKBHub(t, srv)
	freshDir := t.TempDir()
	openFresh := func(r convsrc.Reader) (*Curator, *store.Store, *convsrc.Source) {
		st, err := store.Open(freshDir)
		if err != nil {
			t.Fatal(err)
		}
		st.Lock()
		if st.S.Cursors == nil {
			st.S.Cursors = map[string]string{}
		}
		if st.S.Cursors[contactsCursor] == "" {
			st.S.Cursors[contactsCursor] = "2026-12-05"
			_ = st.Save()
		}
		st.Unlock()
		cs := convsrc.With(kbsrc.Hub{H: hub}, r, time.UTC)
		cfg := Defaults()
		cfg.Mode = "shadow"
		return &Curator{
			Src:               cs,
			Model:             &stub.Model{},
			St:                st,
			Cfg:               cfg,
			Loc:               time.UTC,
			Now:               func() time.Time { return dayStart.Add(26 * time.Hour) },
			Stage1ReadTimeout: 80 * time.Millisecond,
			Live:              &Live{},
		}, st, cs
	}

	hubReader := &restartConvReader{
		convsFn: func(ctx context.Context, since, until time.Time) ([]convsrc.Conversation, error) {
			return convsrc.Hub{H: hub}.Conversations(ctx, since, until)
		},
		msgsFn: func(ctx context.Context, id string, since, until time.Time) ([]convsrc.Turn, error) {
			if id == "sp-bot" || id == "sp-human" {
				mu.Lock()
				ref := refuseUnverif
				mu.Unlock()
				if ref {
					return nil, synthRefusedErr("bad_request", "Temporarily refused.")
				}
			}
			return convsrc.Hub{H: hub}.Messages(ctx, id, since, until)
		},
	}

	cA1, _, csA1 := openFresh(&restartConvReader{
		convsFn: func(ctx context.Context, since, until time.Time) ([]convsrc.Conversation, error) {
			// Inject probe timeout during Conversations() so convsrc.Hub genuinely marks sp-bot and sp-human unverified=true.
			srv.mu.Lock()
			srv.convMsgPages = 2
			srv.convHangPage = 1
			srv.mu.Unlock()
			cs, err := convsrc.Hub{H: hub}.Conversations(ctx, since, until)
			srv.mu.Lock()
			srv.convMsgPages = 1
			srv.convHangPage = 0
			srv.mu.Unlock()
			return cs, err
		},
		msgsFn: hubReader.msgsFn,
	})
	if _, err := cA1.RunDailyWithPriorRefusals(context.Background(), day, false, 0); !errors.Is(err, ErrDailyReadRefusedRetry) {
		t.Fatalf("attempt 1 err=%v, want ErrDailyReadRefusedRetry", err)
	}
	if snap, ok := csA1.ExportConversationMeta("sp-bot"); !ok || !snap.Unverified || snap.Origin != "spawned" {
		t.Fatalf("attempt 1 expected sp-bot unverified=true origin=spawned, got ok=%v snap=%+v", ok, snap)
	}

	// Simulate FULL PROCESS RESTART: clear refusal, reopen store, build brand-new convsrc.Source (empty known map).
	mu.Lock()
	refuseUnverif = false
	mu.Unlock()
	srv.convListCalls.Store(0)
	srv.mu.Lock()
	srv.convMsgCalls = map[string]int{}
	srv.mu.Unlock()

	cA2, stA2, csA2 := openFresh(hubReader)
	run, err := cA2.RunDailyWithPriorRefusals(context.Background(), day, false, 1)
	if err != nil {
		t.Fatalf("attempt 2 after restart failed: %v", err)
	}
	if run.Counts["read_refused_skipped"] != 0 {
		t.Fatalf("attempt 2 read_refused_skipped = %d, want 0", run.Counts["read_refused_skipped"])
	}
	// Verify Recent was NOT called on attempt 2.
	if got := srv.convListCalls.Load(); got != 0 {
		t.Fatalf("attempt 2 must not call assistant.conversations, got %d", got)
	}
	// Verify ok-1 was NOT re-read on attempt 2.
	srv.mu.Lock()
	ok1Calls := srv.convMsgCalls["ok-1"]
	srv.mu.Unlock()
	if ok1Calls != 0 {
		t.Fatalf("ok-1 must not be re-read on attempt 2, got %d calls", ok1Calls)
	}
	// Verify sp-bot was REJECTED by hasRealUserTurn (NOT leaked into Admitted), while sp-human WAS admitted!
	stA2.Lock()
	admitted := slices.Clone(stA2.S.Admitted[day])
	stA2.Unlock()
	if slices.Contains(admitted, "chats/persona-sp-bot") {
		t.Fatalf("unverified automated spawned conversation leaked after restart: %v", admitted)
	}
	if !slices.Contains(admitted, "chats/persona-sp-human") {
		t.Fatalf("human spawned conversation missing after restart recovery: %v", admitted)
	}
	// Verify Get() on the restarted convsrc.Source still has Title and hub_origin:spawned!
	detail, gerr := csA2.Get(context.Background(), "chats", "persona-sp-human")
	if gerr != nil {
		t.Fatalf("restarted csA2.Get failed: %v", gerr)
	}
	if !strings.Contains(string(detail.Meta), `"hub_origin:spawned"`) || !strings.Contains(string(detail.Meta), "Human Spawn") {
		t.Fatalf("restarted conversation meta lost origin/title: %s", string(detail.Meta))
	}
}

type restartConvReader struct {
	convsFn func(ctx context.Context, since, until time.Time) ([]convsrc.Conversation, error)
	msgsFn  func(ctx context.Context, id string, since, until time.Time) ([]convsrc.Turn, error)
}

func (r *restartConvReader) Conversations(ctx context.Context, since, until time.Time) ([]convsrc.Conversation, error) {
	return r.convsFn(ctx, since, until)
}

func (r *restartConvReader) Messages(ctx context.Context, id string, since, until time.Time) ([]convsrc.Turn, error) {
	return r.msgsFn(ctx, id, since, until)
}

// TestRunDailyRefusalRetryDeferredVerifyRelaysMatchesSinglePass covers P1-3:
// a SpeakerRelayCand line whose corroborating user quote is in a conversation refused on
// attempt 1 must NOT be stripped before retry; when attempt 2 recovers the corroborating
// conversation, relay attribution matches a single-pass baseline verbatim.
func TestRunDailyRefusalRetryDeferredVerifyRelaysMatchesSinglePass(t *testing.T) {
	day := "2026-12-06"
	updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)
	const sharedQuote = "以后灰度发布前一律先核对开关状态"

	runScenario := func(t *testing.T, refuseFirst bool) Unit {
		t.Helper()
		eAgent := wire.KBEntry{Kind: "agents", ID: "mac/sess-relay-1", Name: "Agent Session", Updated: updated, Source: "agents"}
		dAgent := wire.KBDetail{
			Kind: "agents",
			ID:   "mac/sess-relay-1",
			Meta: json.RawMessage(`{"id":"mac/sess-relay-1","name":"Agent Session","kind":"agents","source":"agents","mine":true}`),
		}
		eUser, dUser := makeSynthAssistantEntry("persona-corroborate", "Persona 对话 · 佐证会话", updated)
		dayErrs := map[string]error{}
		if refuseFirst {
			dayErrs["persona-corroborate"] = synthRefusedErr("bad_request", "Temporarily refused.")
		}
		c, src, _, stateDir, _ := newRefusalRetryFixture(
			t, day, updated,
			[]wire.KBEntry{eAgent, eUser},
			map[string]wire.KBDetail{
				"agents/mac/sess-relay-1":   dAgent,
				"chats/persona-corroborate": dUser,
			},
			map[string]wire.KBDayResult{
				"agents/mac/sess-relay-1@" + day: {
					Day: day,
					Messages: []wire.KBDayMessage{
						{N: 1, Text: "18:00 " + srcs.SpeakerRelayCand + ": " + sharedQuote},
						{N: 2, Text: "18:01 Agent: 收到，开始执行检查。"},
					},
				},
				"persona-corroborate@" + day: {
					Day: day,
					Messages: []wire.KBDayMessage{
						{N: 1, Text: "17:55 我: " + sharedQuote},
						{N: 2, Text: "17:56 助手: 好的。"},
					},
				},
			},
			dayErrs,
		)
		if refuseFirst {
			if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 0); !errors.Is(err, ErrDailyReadRefusedRetry) {
				t.Fatalf("attempt 1 err=%v, want ErrDailyReadRefusedRetry", err)
			}
			src.synthRefusalSource.mu.Lock()
			delete(src.synthRefusalSource.dayErrs, "persona-corroborate")
			src.synthRefusalSource.mu.Unlock()
		}
		// Stop right after S1 completes so we can inspect the exact settled Unit in stage1-snapshot.json.gz.
		runCtx, cancel := context.WithCancel(context.Background())
		c.DailyStageHook = func(stage string) {
			if stage == DailyStageS1 {
				cancel()
			}
		}
		prior := -1
		if refuseFirst {
			prior = 1
		}
		if _, err := c.RunDailyWithPriorRefusals(runCtx, day, false, prior); !errors.Is(err, context.Canceled) {
			t.Fatalf("S1-cancel run err=%v, want context.Canceled", err)
		}
		cp := &dailyCheckpoint{dir: DailyCheckpointDir(stateDir, day), day: day, now: time.Now, logf: func(string, ...any) {}}
		snap, err := cp.readStage1Snapshot(schema.DailyPrompt, schema.Ruleset)
		if err != nil {
			t.Fatalf("readStage1Snapshot failed: %v", err)
		}
		for _, fu := range snap.Units {
			if fu.Ref == "agents/mac/sess-relay-1" {
				return fu.unfreeze()
			}
		}
		t.Fatalf("agents/mac/sess-relay-1 missing from frozen S1 snapshot")
		return Unit{}
	}

	baseUnit := runScenario(t, false)
	retryUnit := runScenario(t, true)
	if len(baseUnit.Lines) != len(retryUnit.Lines) || len(retryUnit.Lines) == 0 {
		t.Fatalf("relay lines mismatch: base=%+v retry=%+v", baseUnit.Lines, retryUnit.Lines)
	}
	if retryUnit.Lines[0].Speaker != norm.Me || !strings.HasPrefix(retryUnit.Lines[0].Body, relay.RelayedMark) {
		t.Fatalf("expected verified relayed line with RelayedMark, got %+v", retryUnit.Lines[0])
	}
	if retryUnit.Who[1] != entry.WhoSelf || retryUnit.WhoWhy[1] != speaker.WhyRelayed {
		t.Fatalf("expected WhoSelf/WhyRelayed attribution, got Who=%v WhoWhy=%v", retryUnit.Who, retryUnit.WhoWhy)
	}
	if baseUnit.Lines[0] != retryUnit.Lines[0] {
		t.Fatalf("retry relay line %+v != baseline %+v", retryUnit.Lines[0], baseUnit.Lines[0])
	}
}

// TestRunDailyRefusalRetryRecoveredDocPickupAppliesFoldRules covers P1-4:
// doc pickups that recover during retryRefusedUnits still go through mentions-only filtering,
// content-hash deduplication, the 60-pickup cap, and ObsFP assignment.
func TestRunDailyRefusalRetryRecoveredDocPickupAppliesFoldRules(t *testing.T) {
	day := "2026-12-06"
	dayStart := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	olderWritten := dayStart.Add(-48 * time.Hour)
	observedOnDay := dayStart.Add(6 * time.Hour)

	makeDocEntry := func(id, title string) wire.KBEntry {
		return wire.KBEntry{
			Kind:                "docs",
			ID:                  id,
			Name:                title,
			Updated:             olderWritten,
			BodySourceUpdatedAt: observedOnDay,
			BodyState:           "ready",
			BodyBytes:           120,
		}
	}
	makeDocDetail := func(id, title, body string, signals []string) wire.KBDetail {
		meta, _ := json.Marshal(map[string]any{
			"id":      id,
			"kind":    "document",
			"name":    title,
			"title":   title,
			"signals": signals,
		})
		return wire.KBDetail{Kind: "docs", ID: id, Meta: meta, Summary: body}
	}

	eMentions := makeDocEntry("doc-mentions", "Mentions Only")
	eUnchanged := makeDocEntry("doc-unchanged", "Unchanged Pickup")
	eKeep := makeDocEntry("doc-keep", "Valid Pickup")
	eCapped := makeDocEntry("doc-capped", "Over Cap Pickup")

	dMentions := makeDocDetail("doc-mentions", "Mentions Only", "Link seen in chat.", []string{"mentions"})
	dUnchanged := makeDocDetail("doc-unchanged", "Unchanged Pickup", "Same text as previous day.", []string{"authored"})
	dKeep := makeDocDetail("doc-keep", "Valid Pickup", "Fresh actionable architectural note.", []string{"authored"})
	dCapped := makeDocDetail("doc-capped", "Over Cap Pickup", "Should be capped at 60.", []string{"authored"})

	c, _, st, _, _ := newRefusalRetryFixture(
		t, day, observedOnDay,
		nil,
		map[string]wire.KBDetail{
			"docs/doc-mentions":  dMentions,
			"docs/doc-unchanged": dUnchanged,
			"docs/doc-keep":      dKeep,
			"docs/doc-capped":    dCapped,
		},
		nil, nil,
	)

	// Seed prior docobs record for doc-unchanged with matching content hash (different fp so it is read and deduped by content hash).
	unchangedHash := docContentHash(dUnchanged, kbsrc.DecodeMeta(dUnchanged))
	st.Lock()
	if st.S.Cursors == nil {
		st.S.Cursors = map[string]string{}
	}
	st.S.Cursors[docObsKey("docs/doc-unchanged")] = "oldfp|" + unchangedHash + "|2026-12-05"
	st.Unlock()

	entries := []dailyRefusedEntry{
		{Entry: eMentions, Pickup: true, FP: entryFingerprint(eMentions)},
		{Entry: eUnchanged, Pickup: true, FP: entryFingerprint(eUnchanged), HadDocObsRec: true},
		{Entry: eKeep, Pickup: true, FP: entryFingerprint(eKeep)},
		{Entry: eCapped, Pickup: true, FP: entryFingerprint(eCapped)},
	}
	// Start at docObsPickupCap-1 (59) so doc-keep fits (60th) and doc-capped is dropped!
	recovered, stillRefused, finalPickups, err := c.retryRefusedUnits(context.Background(), day, entries, docObsPickupCap-1, nil)
	if err != nil {
		t.Fatalf("retryRefusedUnits failed: %v", err)
	}
	if len(stillRefused) != 0 {
		t.Fatalf("expected 0 stillRefused, got %+v", stillRefused)
	}
	if finalPickups != docObsPickupCap {
		t.Fatalf("finalPickups = %d, want %d", finalPickups, docObsPickupCap)
	}
	if len(recovered) != 1 || recovered[0].Ref != "docs/doc-keep" {
		t.Fatalf("recovered = %+v, want only [docs/doc-keep]", recovered)
	}
	if recovered[0].ObsFP != entryFingerprint(eKeep) || recovered[0].ObsHash == "" {
		t.Fatalf("recovered doc missing ObsFP/ObsHash: ObsFP=%q ObsHash=%q", recovered[0].ObsFP, recovered[0].ObsHash)
	}
}

// TestRunDailyRefusalRetryDirtyRecordingBaselinePreservesNewMark covers P1-5 & R2-P2-08:
// a terminal recording producing a ClearDirty=true resolution with a non-empty cursor on
// attempt 1 must NEVER clear a newer dirty mark or write its stale cursor if the recording
// was re-dirtied during backoff (in-process via MarkRecordingsDirtyDurable, or across Store reopen).
func TestRunDailyRefusalRetryDirtyRecordingBaselinePreservesNewMark(t *testing.T) {
	day := "2026-12-06"
	updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)

	eRef, dRef := makeSynthAssistantEntry("persona-rec-ref", "Persona 对话 · 拒读", updated)
	eOK, dOK := makeSynthAssistantEntry("persona-rec-ok", "Persona 对话 · 正常", updated)
	// Terminal body_state (restricted_l4, body_bytes=0) genuinely produces a recordingDirtyResolution
	// with ClearDirty=true and a non-empty bodystate:restricted_l4:... cursor.
	recEntry := wire.KBEntry{Kind: "recordings", ID: "rec-dirty-1", Name: "Restricted Recap", Updated: updated, BodyState: "restricted_l4"}
	recDetailTerminal := wire.KBDetail{
		Kind: "recordings",
		ID:   "rec-dirty-1",
		Meta: json.RawMessage(`{"id":"rec-dirty-1","name":"Restricted Recap","kind":"meeting","started_at":"2026-12-06T09:00:00Z","body_state":"restricted_l4","body_bytes":0}`),
	}

	assertSnapshotHasTerminalRecRes := func(t *testing.T, stateDir string) {
		t.Helper()
		cp := &dailyCheckpoint{dir: DailyCheckpointDir(stateDir, day), day: day, now: time.Now, logf: func(string, ...any) {}}
		payload, err := readStage1EnvelopeFile(cp.dir, refusalRetrySnapshotPath(cp.dir), dailyStage1RefusalRetryVersion)
		if err != nil {
			t.Fatalf("read refusal-retry envelope failed: %v", err)
		}
		var snap dailyStage1RefusalRetrySnapshot
		if err := json.Unmarshal(payload, &snap); err != nil {
			t.Fatalf("unmarshal refusal-retry snapshot failed: %v", err)
		}
		found := false
		for _, r := range snap.RecordingRes {
			if r.ID == "rec-dirty-1" && r.ClearDirty && strings.HasPrefix(r.Cursor, "bodystate:restricted_l4:") {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected snapshot RecordingRes to contain terminal rec-dirty-1 (ClearDirty=true, bodystate cursor), got %+v", snap.RecordingRes)
		}
	}

	t.Run("same_process_redirty_during_backoff_preserved_when_reread_refused", func(t *testing.T) {
		c, src, st, stateDir, _ := newRefusalRetryFixture(
			t, day, updated,
			[]wire.KBEntry{eRef, eOK, recEntry},
			map[string]wire.KBDetail{
				"chats/persona-rec-ref":  dRef,
				"chats/persona-rec-ok":   dOK,
				"recordings/rec-dirty-1": recDetailTerminal,
			},
			map[string]wire.KBDayResult{
				"persona-rec-ok@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: 正常内容。"}}},
			},
			map[string]error{"persona-rec-ref": synthRefusedErr("bad_request", "Refused.")},
		)
		var recCalls atomic.Int32
		c.Src = &recordingGetCountSource{Source: src, recGetCalls: &recCalls}
		st.Lock()
		MarkRecordingDirty(st.S, "rec-dirty-1", "kb.changed")
		_ = st.Save()
		st.Unlock()

		// Attempt 1 reads rec-dirty-1 (producing ClearDirty=true + bodystate cursor) and returns ErrDailyReadRefusedRetry.
		if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 0); !errors.Is(err, ErrDailyReadRefusedRetry) {
			t.Fatalf("attempt 1 err=%v, want ErrDailyReadRefusedRetry", err)
		}
		if got := recCalls.Load(); got != 1 {
			t.Fatalf("attempt 1 rec-dirty-1 Get() calls = %d, want 1", got)
		}
		assertSnapshotHasTerminalRecRes(t, stateDir)

		// During backoff, a NEW kb.changed arrives via MarkRecordingsDirtyDurable;
		// re-read on attempt 3 is refused, so attempt 1's stale resolution MUST NOT clear dirty or write cursor.
		if err := st.MarkRecordingsDirtyDurable(map[string]string{"rec-dirty-1": "kb.changed"}); err != nil {
			t.Fatalf("MarkRecordingsDirtyDurable failed: %v", err)
		}
		var retryRecCalls atomic.Int32
		c.Src = &recordingGetErrSource{
			Source:   src,
			errForID: map[string]error{"rec-dirty-1": synthRefusedErr("bad_request", "Refused.")},
			calls:    &retryRecCalls,
		}

		if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, DailyReadRefusalRetries); err != nil {
			t.Fatalf("attempt 3 failed: %v", err)
		}
		if got := retryRecCalls.Load(); got != 1 {
			t.Fatalf("expected targeted re-read of re-dirtied rec-dirty-1 once, got %d calls", got)
		}
		st.Lock()
		stillDirty := st.S.DirtyRecordings["rec-dirty-1"]
		cur := st.S.Cursors[RecordingCursorKey("rec-dirty-1")]
		st.Unlock()
		if stillDirty == "" {
			t.Fatalf("new dirty mark for rec-dirty-1 was wrongfully cleared by stale attempt-1 resolution")
		}
		if cur != "" {
			t.Fatalf("stale attempt-1 cursor %q was wrongfully committed for re-dirtied rec-dirty-1", cur)
		}
	})

	t.Run("reopened_store_unverifiable_dirty_mark_preserved", func(t *testing.T) {
		c1, src, st1, stateDir, _ := newRefusalRetryFixture(
			t, day, updated,
			[]wire.KBEntry{eRef, eOK, recEntry},
			map[string]wire.KBDetail{
				"chats/persona-rec-ref":  dRef,
				"chats/persona-rec-ok":   dOK,
				"recordings/rec-dirty-1": recDetailTerminal,
			},
			map[string]wire.KBDayResult{
				"persona-rec-ok@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: 正常内容。"}}},
			},
			map[string]error{"persona-rec-ref": synthRefusedErr("bad_request", "Refused.")},
		)
		st1.Lock()
		MarkRecordingDirty(st1.S, "rec-dirty-1", "kb.changed")
		_ = st1.Save()
		st1.Unlock()

		if _, err := c1.RunDailyWithPriorRefusals(context.Background(), day, false, 0); !errors.Is(err, ErrDailyReadRefusedRetry) {
			t.Fatalf("attempt 1 err=%v, want ErrDailyReadRefusedRetry", err)
		}
		assertSnapshotHasTerminalRecRes(t, stateDir)

		// Reopen Store (new Store instance ID, simulating restart) while rec-dirty-1 is still dirty
		// and unavailable on re-read: attempt 1's stale resolution must NOT clear it or write stale cursor.
		st2, err := store.Open(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		var restartRecCalls atomic.Int32
		cfg := Defaults()
		cfg.Mode = "shadow"
		c2 := &Curator{
			Src: &recordingGetErrSource{
				Source:   src,
				errForID: map[string]error{"rec-dirty-1": synthRefusedErr("bad_request", "Refused.")},
				calls:    &restartRecCalls,
			},
			Model: &stub.Model{},
			St:    st2,
			Cfg:   cfg,
			Loc:   time.UTC,
			Now:   c1.Now,
			Live:  &Live{},
		}
		if _, err := c2.RunDailyWithPriorRefusals(context.Background(), day, false, DailyReadRefusalRetries); err != nil {
			t.Fatalf("attempt 3 after restart failed: %v", err)
		}
		if got := restartRecCalls.Load(); got != 1 {
			t.Fatalf("expected targeted re-read of unverifiable dirty rec-dirty-1 once after restart, got %d calls", got)
		}
		st2.Lock()
		stillDirty := st2.S.DirtyRecordings["rec-dirty-1"]
		cur := st2.S.Cursors[RecordingCursorKey("rec-dirty-1")]
		st2.Unlock()
		if stillDirty == "" {
			t.Fatalf("unverifiable dirty mark for rec-dirty-1 was wrongfully cleared after restart")
		}
		if cur != "" {
			t.Fatalf("stale attempt-1 cursor %q was wrongfully committed after restart", cur)
		}
	})
}

type recordingGetErrSource struct {
	kbsrc.Source
	errForID map[string]error
	calls    *atomic.Int32
}

func (s *recordingGetErrSource) Get(ctx context.Context, kind, id string) (wire.KBDetail, error) {
	if kind == "recordings" {
		if s.calls != nil {
			s.calls.Add(1)
		}
		if err, ok := s.errForID[id]; ok {
			return wire.KBDetail{}, err
		}
	}
	return s.Source.Get(ctx, kind, id)
}

// TestRunDailyRefusalRetryTimeoutRetryAndUnverifiedDegradation covers P2-2:
// retryRefusedUnits retries a timed-out regular unit once (recovering cleanly) and
// degrades an assistant:unverified unit that times out twice (logging unverified_skipped=1).
func TestRunDailyRefusalRetryTimeoutRetryAndUnverifiedDegradation(t *testing.T) {
	day := "2026-12-06"
	updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)

	eReg, dReg := makeSynthAssistantEntry("persona-to-reg", "Persona 对话 · 单次超时恢复", updated)
	eUnv, dUnv := makeSynthAssistantEntry("persona-to-unv", "Persona 对话 · 未核验超时", updated)
	eUnv.Extra = "assistant:unverified"

	c, baseSrc, _, _, _ := newRefusalRetryFixture(
		t, day, updated,
		nil,
		map[string]wire.KBDetail{
			"chats/persona-to-reg": dReg,
			"chats/persona-to-unv": dUnv,
		},
		map[string]wire.KBDayResult{
			"persona-to-reg@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: 超时一次后恢复。"}}},
		},
		nil,
	)
	var regCalls atomic.Int32
	c.Src = &flakyTimeoutDaySource{
		Source: baseSrc,
		dayFn: func(ctx context.Context, chat, day string) (wire.KBDayResult, error) {
			switch chat {
			case "persona-to-reg":
				if regCalls.Add(1) == 1 {
					return wire.KBDayResult{}, context.DeadlineExceeded
				}
				return baseSrc.Day(ctx, chat, day)
			case "persona-to-unv":
				return wire.KBDayResult{}, context.DeadlineExceeded
			default:
				return baseSrc.Day(ctx, chat, day)
			}
		},
	}
	var logMu sync.Mutex
	var logs []string
	c.Logf = func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}

	s1Ctx := withStage1ReadBudget(context.Background(), day, 500*time.Millisecond)
	recovered, stillRefused, _, err := c.retryRefusedUnits(s1Ctx, day, []dailyRefusedEntry{
		{Entry: eReg},
		{Entry: eUnv},
	}, 0, nil)
	if err != nil {
		t.Fatalf("retryRefusedUnits should recover regular unit and degrade unverified timeout, got err=%v", err)
	}
	if len(stillRefused) != 0 {
		t.Fatalf("expected 0 stillRefused, got %+v", stillRefused)
	}
	if len(recovered) != 1 || recovered[0].Ref != "chats/persona-to-reg" {
		t.Fatalf("recovered = %+v, want [chats/persona-to-reg]", recovered)
	}
	if regCalls.Load() != 2 {
		t.Fatalf("expected persona-to-reg called twice (timeout + retry), got %d", regCalls.Load())
	}
	logMu.Lock()
	joined := strings.Join(logs, "\n")
	logMu.Unlock()
	if !strings.Contains(joined, "unverified_skipped=1") {
		t.Fatalf("expected unverified_skipped=1 in logs, got:\n%s", joined)
	}
}

type flakyTimeoutDaySource struct {
	kbsrc.Source
	dayFn func(ctx context.Context, chat, day string) (wire.KBDayResult, error)
}

func (s *flakyTimeoutDaySource) Day(ctx context.Context, chat, day string) (wire.KBDayResult, error) {
	return s.dayFn(ctx, chat, day)
}

// TestStage1RefusalRetrySnapshotHardeningAndBounds covers P2-3, P2-4, P2-5, P2-8:
//   - P2-3: mergeDailyUnitsByRef & dedupeRefusedEntries (unique ref, success-wins);
//   - P2-4: Forced, Since, Until, SourceConfigHash, and empty Entry Kind/ID validation;
//   - P2-5: hardlink (Nlink > 1) and symlink directory rejection on read and write;
//   - P2-8: symmetric write/read byte cap (errStage1SnapshotTooLarge) with clean degradation.
func TestStage1RefusalRetrySnapshotHardeningAndBounds(t *testing.T) {
	day := "2026-12-06"
	since := "2026-12-06T00:00:00Z"
	until := "2026-12-07T00:00:00Z"

	t.Run("unique_ref_merge_and_success_wins", func(t *testing.T) {
		preserved := []Unit{
			{Ref: "chats/b", Lines: []norm.Line{{N: 1, Body: "old-b"}}},
			{Ref: "chats/a", Lines: []norm.Line{{N: 1, Body: "a"}}},
		}
		recovered := []Unit{
			{Ref: "chats/b", Lines: []norm.Line{{N: 1, Body: "new-b"}}},
			{Ref: "chats/c", Lines: []norm.Line{{N: 1, Body: "c"}}},
		}
		merged := mergeDailyUnitsByRef(preserved, recovered)
		gotRefs := []string{merged[0].Ref, merged[1].Ref, merged[2].Ref}
		if !slices.Equal(gotRefs, []string{"chats/a", "chats/b", "chats/c"}) {
			t.Fatalf("merged refs = %v, want [chats/a chats/b chats/c]", gotRefs)
		}
		if merged[1].Lines[0].Body != "new-b" {
			t.Fatalf("expected recovered unit to overwrite stale preserved unit, got %q", merged[1].Lines[0].Body)
		}
		still := dedupeRefusedEntries([]dailyRefusedEntry{
			{Entry: wire.KBEntry{Kind: "chats", ID: "b"}},
			{Entry: wire.KBEntry{Kind: "chats", ID: "d"}},
			{Entry: wire.KBEntry{Kind: "chats", ID: "d"}},
		}, merged)
		if len(still) != 1 || still[0].Entry.ID != "d" {
			t.Fatalf("dedupeRefusedEntries = %+v, want only [chats/d]", still)
		}
	})

	t.Run("metadata_forced_bounds_and_source_hash_validation", func(t *testing.T) {
		dir := t.TempDir()
		cp := &dailyCheckpoint{dir: dir, day: day, now: time.Now, logf: func(string, ...any) {}}
		baseExp := stage1RefusalRetryExpectation{
			PromptVersion:    schema.DailyPrompt,
			Ruleset:          schema.Ruleset,
			Forced:           false,
			Since:            since,
			Until:            until,
			SourceConfigHash: "cfg-hash-1",
		}
		snap := dailyStage1RefusalRetrySnapshot{
			PromptVersion:    baseExp.PromptVersion,
			Ruleset:          baseExp.Ruleset,
			Forced:           baseExp.Forced,
			Since:            baseExp.Since,
			Until:            baseExp.Until,
			SourceConfigHash: baseExp.SourceConfigHash,
			Owner:            []string{},
			Units:            []dailyFrozenUnit{freezeDailyUnit(Unit{Ref: "chats/ok-1", Entity: "chats", Day: day})},
			RefusedEntries:   []dailyRefusedEntry{{Entry: wire.KBEntry{Kind: "chats", ID: "ref-1"}}},
		}
		if err := cp.writeStage1RefusalRetrySnapshot(snap); err != nil {
			t.Fatalf("writeStage1RefusalRetrySnapshot failed: %v", err)
		}
		if _, err := cp.readStage1RefusalRetrySnapshot(baseExp); err != nil {
			t.Fatalf("expected matching expectation to succeed, got %v", err)
		}
		badCases := []struct {
			name string
			exp  stage1RefusalRetryExpectation
		}{
			{"forced_mismatch", stage1RefusalRetryExpectation{PromptVersion: baseExp.PromptVersion, Ruleset: baseExp.Ruleset, Forced: true, Since: since, Until: until, SourceConfigHash: "cfg-hash-1"}},
			{"since_mismatch", stage1RefusalRetryExpectation{PromptVersion: baseExp.PromptVersion, Ruleset: baseExp.Ruleset, Forced: false, Since: "2026-12-06T01:00:00Z", Until: until, SourceConfigHash: "cfg-hash-1"}},
			{"until_mismatch", stage1RefusalRetryExpectation{PromptVersion: baseExp.PromptVersion, Ruleset: baseExp.Ruleset, Forced: false, Since: since, Until: "2026-12-07T01:00:00Z", SourceConfigHash: "cfg-hash-1"}},
			{"source_config_mismatch", stage1RefusalRetryExpectation{PromptVersion: baseExp.PromptVersion, Ruleset: baseExp.Ruleset, Forced: false, Since: since, Until: until, SourceConfigHash: "cfg-hash-2"}},
		}
		for _, tc := range badCases {
			if _, err := cp.readStage1RefusalRetrySnapshot(tc.exp); err == nil {
				t.Errorf("%s: expected mismatch error, got nil", tc.name)
			}
		}
		// Empty Entry.Kind or Entry.ID must also be rejected.
		snap.RefusedEntries = []dailyRefusedEntry{{Entry: wire.KBEntry{Kind: "chats", ID: ""}}}
		if err := cp.writeStage1RefusalRetrySnapshot(snap); err != nil {
			t.Fatal(err)
		}
		if _, err := cp.readStage1RefusalRetrySnapshot(baseExp); err == nil {
			t.Fatalf("expected empty refused entry ID to be rejected")
		}
	})

	t.Run("hardlink_and_symlink_dir_rejected", func(t *testing.T) {
		dir := t.TempDir()
		cp := &dailyCheckpoint{dir: dir, day: day, now: time.Now, logf: func(string, ...any) {}}
		exp := stage1RefusalRetryExpectation{
			PromptVersion: schema.DailyPrompt, Ruleset: schema.Ruleset,
			Since: since, Until: until, SourceConfigHash: "cfg-h",
		}
		snap := dailyStage1RefusalRetrySnapshot{
			PromptVersion: exp.PromptVersion, Ruleset: exp.Ruleset,
			Since: since, Until: until, SourceConfigHash: "cfg-h",
			Owner:          []string{},
			RefusedEntries: []dailyRefusedEntry{{Entry: wire.KBEntry{Kind: "chats", ID: "ref-1"}}},
		}
		if err := cp.writeStage1RefusalRetrySnapshot(snap); err != nil {
			t.Fatal(err)
		}
		p := refusalRetrySnapshotPath(dir)
		linkPath := filepath.Join(t.TempDir(), "hardlink.gz")
		if err := os.Link(p, linkPath); err != nil {
			t.Skipf("hardlinks unavailable: %v", err)
		}
		if _, err := cp.readStage1RefusalRetrySnapshot(exp); err == nil {
			t.Fatalf("expected hardlinked snapshot (Nlink > 1) to be rejected on read")
		}
		if err := cp.writeStage1RefusalRetrySnapshot(snap); err == nil {
			t.Fatalf("expected hardlinked existing snapshot (Nlink > 1) to be rejected on write")
		}
		// Symlinked checkpoint directory must also be rejected without following.
		realDir := t.TempDir()
		symDir := filepath.Join(t.TempDir(), "sym-ckpt")
		if err := os.Symlink(realDir, symDir); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		symCP := &dailyCheckpoint{dir: symDir, day: day, now: time.Now, logf: func(string, ...any) {}}
		if err := symCP.writeStage1RefusalRetrySnapshot(snap); err == nil {
			t.Fatalf("expected symlinked checkpoint dir to be rejected on write")
		}
	})

	t.Run("symmetric_write_size_cap_degrades_cleanly", func(t *testing.T) {
		orig := maxDailyStage1SnapshotBytes
		maxDailyStage1SnapshotBytes = 256
		t.Cleanup(func() { maxDailyStage1SnapshotBytes = orig })

		updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)
		eRef, dRef := makeSynthAssistantEntry("persona-big-ref", "Persona 对话 · 拒读", updated)
		eOK, dOK := makeSynthAssistantEntry("persona-big-ok", "Persona 对话 · 超大正常", updated)
		c, src, _, stateDir, _ := newRefusalRetryFixture(
			t, day, updated,
			[]wire.KBEntry{eRef, eOK},
			map[string]wire.KBDetail{"chats/persona-big-ref": dRef, "chats/persona-big-ok": dOK},
			map[string]wire.KBDayResult{
				"persona-big-ok@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: " + strings.Repeat("长内容", 80)}}},
			},
			map[string]error{"persona-big-ref": synthRefusedErr("bad_request", "Refused.")},
		)
		var logMu sync.Mutex
		var logs []string
		c.Logf = func(format string, args ...any) {
			logMu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			logMu.Unlock()
		}
		if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 0); !errors.Is(err, ErrDailyReadRefusedRetry) {
			t.Fatalf("attempt 1 err=%v, want ErrDailyReadRefusedRetry", err)
		}
		retryPath := refusalRetrySnapshotPath(DailyCheckpointDir(stateDir, day))
		if _, err := os.Stat(retryPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("oversized refusal-retry snapshot must not be left on disk, stat err=%v", err)
		}
		logMu.Lock()
		joined := strings.Join(logs, "\n")
		logMu.Unlock()
		if !strings.Contains(joined, "too_large=true") {
			t.Fatalf("expected explicit too_large=true degradation log, got:\n%s", joined)
		}
		// Subsequent attempt degrades cleanly to a full Stage-1 read and completes.
		if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, DailyReadRefusalRetries); err != nil {
			t.Fatalf("degraded fallback attempt failed: %v", err)
		}
		if got := src.dayCallCount("persona-big-ok"); got != 2 {
			t.Fatalf("expected degraded full re-read (2 calls), got %d", got)
		}
	})
}
