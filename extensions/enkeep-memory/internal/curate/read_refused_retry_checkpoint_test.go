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
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
	"github.com/nwverse/persona/sdk/go/wire"
)

type refusalRetryCountingSource struct {
	*synthRefusalSource
	mu             sync.Mutex
	targetDay      string
	targetDayCalls map[string]int
	recentCalls    int
	ownerCalls     int
}

func (s *refusalRetryCountingSource) Day(ctx context.Context, chat, day string) (wire.KBDayResult, error) {
	if day == s.targetDay {
		s.mu.Lock()
		if s.targetDayCalls == nil {
			s.targetDayCalls = map[string]int{}
		}
		s.targetDayCalls[chat]++
		s.mu.Unlock()
	}
	return s.synthRefusalSource.Day(ctx, chat, day)
}

func (s *refusalRetryCountingSource) Recent(ctx context.Context, since, until time.Time) ([]wire.KBEntry, error) {
	s.mu.Lock()
	s.recentCalls++
	s.mu.Unlock()
	return s.synthRefusalSource.Recent(ctx, since, until)
}

func (s *refusalRetryCountingSource) Owner(ctx context.Context) (wire.KBOwner, error) {
	s.mu.Lock()
	s.ownerCalls++
	s.mu.Unlock()
	return s.synthRefusalSource.Owner(ctx)
}

func (s *refusalRetryCountingSource) dayCallCount(chat string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.targetDayCalls[chat]
}

func (s *refusalRetryCountingSource) counts() (recent, owner int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.recentCalls, s.ownerCalls
}

type stubCollectorCheckpoint struct {
	mu       sync.Mutex
	saved    string
	restored string
}

func (s *stubCollectorCheckpoint) ExportDailyReadState() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return json.Marshal(map[string]string{"cursor": s.saved})
}

func (s *stubCollectorCheckpoint) ImportDailyReadState(raw []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	s.restored = m["cursor"]
	return nil
}

func (s *stubCollectorCheckpoint) Begin(*store.State, string)    {}
func (s *stubCollectorCheckpoint) End(*store.State, string, int) {}

func newRefusalRetryFixture(t *testing.T, day string, updated time.Time, extra []wire.KBEntry, extraMeta map[string]wire.KBDetail, extraDay map[string]wire.KBDayResult, dayErrs map[string]error) (*Curator, *refusalRetryCountingSource, *store.Store, string, string) {
	t.Helper()
	fxDir := t.TempDir()
	if err := os.CopyFS(fxDir, os.DirFS("../../testdata/sample")); err != nil {
		t.Fatal(err)
	}
	fx, err := kbsrc.LoadFixture(fxDir)
	if err != nil {
		t.Fatal(err)
	}
	base := &synthRefusalSource{
		Source:    fx,
		extra:     extra,
		extraMeta: extraMeta,
		extraDay:  extraDay,
		dayErrs:   dayErrs,
	}
	src := &refusalRetryCountingSource{synthRefusalSource: base, targetDay: day}
	stateDir := t.TempDir()
	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if d, perr := time.Parse("2006-01-02", day); perr == nil {
		st.Lock()
		if st.S.Cursors == nil {
			st.S.Cursors = map[string]string{}
		}
		st.S.Cursors[contactsCursor] = d.AddDate(0, 0, -1).Format("2006-01-02")
		_ = st.Save()
		st.Unlock()
	}
	oldTime := time.Date(2026, 12, 6, 1, 2, 3, 0, time.UTC)
	itemsPath := writeSynthItemsSidecar(t, stateDir, oldTime)
	cfg := Defaults()
	cfg.Mode = "shadow"
	now := time.Date(2026, 12, 7, 3, 30, 0, 0, time.UTC)
	c := &Curator{
		Src:   src,
		Model: &stub.Model{},
		St:    st,
		Cfg:   cfg,
		Loc:   time.UTC,
		Now:   func() time.Time { return now },
		Live:  &Live{},
	}
	return c, src, st, stateDir, itemsPath
}

// TestRunDailyRefusalRetryReadsOnlyRefusedConversationPermanent verifies #51034:
// when one conversation is permanently refused across scheduled daily retry attempts,
// non-refused conversations and kb.recent are read only once, only the refused
// conversation is retried, AcquireItems remains deferred until after read succeeds,
// and the refusal-retry checkpoint artifact is cleaned up on completion.
func TestRunDailyRefusalRetryReadsOnlyRefusedConversationPermanent(t *testing.T) {
	day := "2026-12-06"
	updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)
	oldTime := time.Date(2026, 12, 6, 1, 2, 3, 0, time.UTC)

	eRefused, dRefused := makeSynthAssistantEntry("persona-perm-refused", "Persona 对话 · 永久拒读", updated)
	eOK1, dOK1 := makeSynthAssistantEntry("persona-perm-ok-1", "Persona 对话 · 正常一", updated)
	eOK2, dOK2 := makeSynthAssistantEntry("persona-perm-ok-2", "Persona 对话 · 正常二", updated)

	c, src, st, stateDir, itemsPath := newRefusalRetryFixture(
		t, day, updated,
		[]wire.KBEntry{eRefused, eOK1, eOK2},
		map[string]wire.KBDetail{
			"chats/persona-perm-refused": dRefused,
			"chats/persona-perm-ok-1":    dOK1,
			"chats/persona-perm-ok-2":    dOK2,
		},
		map[string]wire.KBDayResult{
			"persona-perm-ok-1@" + day: {
				Day: day,
				Messages: []wire.KBDayMessage{
					{N: 1, Text: "18:00 我: 以后发版前一律先核对校验和。"},
					{N: 2, Text: "18:01 助手: 记住了。"},
				},
			},
			"persona-perm-ok-2@" + day: {
				Day: day,
				Messages: []wire.KBDayMessage{
					{N: 1, Text: "18:10 我: 以后日志里不要打印凭证。"},
					{N: 2, Text: "18:11 助手: 明白。"},
				},
			},
		},
		map[string]error{
			"persona-perm-refused": synthRefusedErr("bad_request", "Conversation permanently unavailable."),
		},
	)

	retryPath := filepath.Join(DailyCheckpointDir(stateDir, day), dailyStage1RefusalRetryFile)
	var ownerAfterAttempt1 int
	for prior := 0; prior < DailyReadRefusalRetries; prior++ {
		_, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, prior)
		if !errors.Is(err, ErrDailyReadRefusedRetry) {
			t.Fatalf("prior=%d: err=%v, want ErrDailyReadRefusedRetry", prior, err)
		}
		if prior == 0 {
			_, ownerAfterAttempt1 = src.counts()
		} else {
			_, ownerAfterRetry := src.counts()
			if ownerAfterRetry != ownerAfterAttempt1 {
				t.Errorf("prior=%d: refusal retry called kb.owner (got %d, want %d)", prior, ownerAfterRetry, ownerAfterAttempt1)
			}
		}
		info, serr := os.Stat(itemsPath)
		if serr != nil {
			t.Fatal(serr)
		}
		if !info.ModTime().Equal(oldTime) {
			t.Fatalf("prior=%d: items-v3.json rewritten during retry: mtime=%v, want %v", prior, info.ModTime(), oldTime)
		}
		rfi, rerr := os.Stat(retryPath)
		if rerr != nil {
			t.Fatalf("prior=%d: expected refusal-retry checkpoint %s to exist: %v", prior, dailyStage1RefusalRetryFile, rerr)
		}
		if rfi.Mode().Perm() != 0o600 {
			t.Fatalf("prior=%d: refusal-retry checkpoint mode = %o, want 0600", prior, rfi.Mode().Perm())
		}
		meta, merr := readDailyMeta(DailyCheckpointDir(stateDir, day))
		if merr != nil {
			t.Fatalf("prior=%d: readDailyMeta failed: %v", prior, merr)
		}
		if !meta.GracefulStop {
			t.Fatalf("prior=%d: expected meta.GracefulStop=true on ErrDailyReadRefusedRetry, got %+v", prior, meta)
		}
		if meta.StopReason != "read_refused_retry" {
			t.Fatalf("prior=%d: meta.StopReason = %q, want %q", prior, meta.StopReason, "read_refused_retry")
		}
	}

	// Attempt 3 accepts skip and completes the day without re-reading ok conversations.
	var s1RecentCalls, s1OwnerCalls int
	c.DailyStageHook = func(stage string) {
		if stage == DailyStageS1 {
			s1RecentCalls, s1OwnerCalls = src.counts()
		}
	}
	run, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, DailyReadRefusalRetries)
	if err != nil {
		t.Fatalf("attempt 3 failed: %v", err)
	}
	if run == nil || run.Finished == "" || run.Counts["read_refused_skipped"] != 1 {
		t.Fatalf("attempt 3 run = %+v, want finished with read_refused_skipped=1", run)
	}

	if got := src.dayCallCount("persona-perm-ok-1"); got != 1 {
		t.Errorf("persona-perm-ok-1 Day() called %d times, want 1", got)
	}
	if got := src.dayCallCount("persona-perm-ok-2"); got != 1 {
		t.Errorf("persona-perm-ok-2 Day() called %d times, want 1", got)
	}
	if got := src.dayCallCount("persona-perm-refused"); got != 3 {
		t.Errorf("persona-perm-refused Day() called %d times, want 3", got)
	}
	if s1RecentCalls != 1 {
		t.Errorf("Stage-1 kb.recent called %d times across 3 attempts, want 1", s1RecentCalls)
	}
	if s1OwnerCalls > ownerAfterAttempt1+1 {
		t.Errorf("Stage-1 kb.owner called %d times across 3 attempts, want at most %d", s1OwnerCalls, ownerAfterAttempt1+1)
	}
	if _, err := os.Stat(retryPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected refusal-retry checkpoint removed on completion, stat err=%v", err)
	}

	// Positive and negative Done assertions.
	st.Lock()
	var doneChats []string
	for _, d := range st.S.Done {
		if d != nil && d.Day == day {
			doneChats = append(doneChats, d.Chat)
		}
	}
	st.Unlock()
	if slices.ContainsFunc(doneChats, func(s string) bool { return strings.Contains(s, "persona-perm-refused") }) {
		t.Errorf("refused conversation must not be marked Done: %v", doneChats)
	}
	for _, want := range []string{"persona-perm-ok-1", "persona-perm-ok-2"} {
		if !slices.ContainsFunc(doneChats, func(s string) bool { return strings.Contains(s, want) }) {
			t.Errorf("healthy conversation %s missing from Done: %v", want, doneChats)
		}
	}
}

// TestRunDailyRefusalRetryTransientRecoveryMergesDeterministically verifies that a transient
// refusal recovering on attempt 2 or 3 only re-reads the refused conversation, merges it
// cleanly with preserved units in deterministic Ref order, and finishes with 0 skips.
func TestRunDailyRefusalRetryTransientRecoveryMergesDeterministically(t *testing.T) {
	for _, recoverOnAttempt := range []int{2, 3} {
		t.Run(fmt.Sprintf("recover_on_attempt_%d", recoverOnAttempt), func(t *testing.T) {
			day := "2026-12-06"
			updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)

			eRefused, dRefused := makeSynthAssistantEntry("persona-tr-b-refused", "Persona 对话 · 临时拒读", updated)
			eOK1, dOK1 := makeSynthAssistantEntry("persona-tr-a-ok", "Persona 对话 · 正常前", updated)
			eOK2, dOK2 := makeSynthAssistantEntry("persona-tr-c-ok", "Persona 对话 · 正常后", updated)

			c, src, st, stateDir, _ := newRefusalRetryFixture(
				t, day, updated,
				[]wire.KBEntry{eRefused, eOK1, eOK2},
				map[string]wire.KBDetail{
					"chats/persona-tr-b-refused": dRefused,
					"chats/persona-tr-a-ok":      dOK1,
					"chats/persona-tr-c-ok":      dOK2,
				},
				map[string]wire.KBDayResult{
					"persona-tr-a-ok@" + day: {
						Day: day,
						Messages: []wire.KBDayMessage{
							{N: 1, Text: "18:00 我: 以后每周五备份配置。"},
							{N: 2, Text: "18:01 助手: 好的。"},
						},
					},
					"persona-tr-b-refused@" + day: {
						Day: day,
						Messages: []wire.KBDayMessage{
							{N: 1, Text: "18:05 我: 以后果酱罐一律贴熬制日期。"},
							{N: 2, Text: "18:06 助手: 记住了。"},
						},
					},
					"persona-tr-c-ok@" + day: {
						Day: day,
						Messages: []wire.KBDayMessage{
							{N: 1, Text: "18:10 我: 以后发版后核对健康检查。"},
							{N: 2, Text: "18:11 助手: 明白。"},
						},
					},
				},
				map[string]error{
					"persona-tr-b-refused": synthRefusedErr("bad_request", "Temporarily unavailable."),
				},
			)

			for prior := 0; prior < recoverOnAttempt-1; prior++ {
				if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, prior); !errors.Is(err, ErrDailyReadRefusedRetry) {
					t.Fatalf("prior=%d: err=%v, want ErrDailyReadRefusedRetry", prior, err)
				}
			}

			// Clear refusal before the target attempt.
			src.synthRefusalSource.mu.Lock()
			delete(src.synthRefusalSource.dayErrs, "persona-tr-b-refused")
			src.synthRefusalSource.mu.Unlock()

			run, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, recoverOnAttempt-1)
			if err != nil {
				t.Fatalf("recovery attempt %d failed: %v", recoverOnAttempt, err)
			}
			if got := run.Counts["read_refused_skipped"]; got != 0 {
				t.Fatalf("recovery read_refused_skipped = %d, want 0", got)
			}
			if got := src.dayCallCount("persona-tr-a-ok"); got != 1 {
				t.Errorf("persona-tr-a-ok Day() called %d times, want 1", got)
			}
			if got := src.dayCallCount("persona-tr-c-ok"); got != 1 {
				t.Errorf("persona-tr-c-ok Day() called %d times, want 1", got)
			}
			if got := src.dayCallCount("persona-tr-b-refused"); got != recoverOnAttempt {
				t.Errorf("persona-tr-b-refused Day() called %d times, want %d", got, recoverOnAttempt)
			}

			// Verify all three conversations were admitted in exact deterministic Ref order.
			st.Lock()
			admitted := slices.Clone(st.S.Admitted[day])
			st.Unlock()
			var gotTracked []string
			for _, ref := range admitted {
				if strings.HasPrefix(ref, "chats/persona-tr-") {
					gotTracked = append(gotTracked, ref)
				}
			}
			wantTracked := []string{"chats/persona-tr-a-ok", "chats/persona-tr-b-refused", "chats/persona-tr-c-ok"}
			if !slices.Equal(gotTracked, wantTracked) {
				t.Errorf("recovered admitted order = %v, want exact %v (all=%v)", gotTracked, wantTracked, admitted)
			}
			retryPath := filepath.Join(DailyCheckpointDir(stateDir, day), dailyStage1RefusalRetryFile)
			if _, err := os.Stat(retryPath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("expected refusal-retry checkpoint removed on recovery completion, stat err=%v", err)
			}
		})
	}
}

// TestRunDailyRefusalRetryProportionalGuardAndCleanup verifies the proportional refusal guard
// stays accurate, non-retry fatal failures clean up the refusal-retry checkpoint, and dry runs
// never read or write checkpoint state.
func TestRunDailyRefusalRetryProportionalGuardAndCleanup(t *testing.T) {
	day := "2026-12-06"
	updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)
	oldTime := time.Date(2026, 12, 6, 1, 2, 3, 0, time.UTC)

	t.Run("proportional_guard_fails_immediately_and_cleans_up", func(t *testing.T) {
		var extra []wire.KBEntry
		meta := map[string]wire.KBDetail{}
		dayRes := map[string]wire.KBDayResult{}
		errs := map[string]error{}
		for i := 1; i <= 3; i++ {
			id := fmt.Sprintf("persona-pg-ref-%d", i)
			e, d := makeSynthAssistantEntry(id, fmt.Sprintf("Persona 对话 · 被拒%d", i), updated)
			extra = append(extra, e)
			meta["chats/"+id] = d
			errs[id] = synthRefusedErr("bad_request", "Refused.")
		}
		for i := 1; i <= 2; i++ {
			id := fmt.Sprintf("persona-pg-ok-%d", i)
			e, d := makeSynthAssistantEntry(id, fmt.Sprintf("Persona 对话 · 正常%d", i), updated)
			extra = append(extra, e)
			meta["chats/"+id] = d
			dayRes[id+"@"+day] = wire.KBDayResult{
				Day:      day,
				Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: 正常内容。"}},
			}
		}
		c, _, st, stateDir, itemsPath := newRefusalRetryFixture(t, day, updated, extra, meta, dayRes, errs)
		_, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 0)
		if err == nil || errors.Is(err, ErrDailyReadRefusedRetry) {
			t.Fatalf("expected plain proportional guard error, got %v", err)
		}
		if !strings.Contains(err.Error(), "units refused by the platform") || !strings.Contains(err.Error(), "day left open") {
			t.Fatalf("proportional guard error = %q, want explicit refusal guard wording", err.Error())
		}
		if len(st.S.Runs) != 0 {
			t.Fatalf("day must remain unmarked on proportional guard failure: %+v", st.S.Runs)
		}
		info, serr := os.Stat(itemsPath)
		if serr != nil {
			t.Fatal(serr)
		}
		if !info.ModTime().Equal(oldTime) {
			t.Fatalf("items-v3.json rewritten on proportional guard failure")
		}
		retryPath := filepath.Join(DailyCheckpointDir(stateDir, day), dailyStage1RefusalRetryFile)
		if _, err := os.Stat(retryPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected no refusal-retry checkpoint after proportional guard failure, stat err=%v", err)
		}
	})

	t.Run("fatal_error_on_retry_cleans_up_refusal_retry_checkpoint", func(t *testing.T) {
		eRef, dRef := makeSynthAssistantEntry("persona-fatal-ref", "Persona 对话 · 拒读后超时", updated)
		eOK, dOK := makeSynthAssistantEntry("persona-fatal-ok", "Persona 对话 · 正常", updated)
		c, src, _, stateDir, _ := newRefusalRetryFixture(
			t, day, updated,
			[]wire.KBEntry{eRef, eOK},
			map[string]wire.KBDetail{"chats/persona-fatal-ref": dRef, "chats/persona-fatal-ok": dOK},
			map[string]wire.KBDayResult{
				"persona-fatal-ok@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: 正常内容。"}}},
			},
			map[string]error{"persona-fatal-ref": synthRefusedErr("bad_request", "Refused.")},
		)
		if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 0); !errors.Is(err, ErrDailyReadRefusedRetry) {
			t.Fatalf("attempt 1 err=%v, want ErrDailyReadRefusedRetry", err)
		}
		retryPath := filepath.Join(DailyCheckpointDir(stateDir, day), dailyStage1RefusalRetryFile)
		if _, err := os.Stat(retryPath); err != nil {
			t.Fatalf("expected refusal-retry checkpoint after attempt 1: %v", err)
		}
		// Simulate fatal non-retry error on retry attempt.
		src.synthRefusalSource.mu.Lock()
		src.synthRefusalSource.dayErrs["persona-fatal-ref"] = context.DeadlineExceeded
		src.synthRefusalSource.mu.Unlock()
		if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 1); !errors.Is(err, ErrDailyStage1ReadTimeout) {
			t.Fatalf("attempt 2 err=%v, want ErrDailyStage1ReadTimeout", err)
		}
		if _, err := os.Stat(retryPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected refusal-retry checkpoint removed on non-retry fatal failure, stat err=%v", err)
		}
	})

	t.Run("dry_run_never_touches_refusal_retry_checkpoint", func(t *testing.T) {
		eRef, dRef := makeSynthAssistantEntry("persona-dry-ref", "Persona 对话 · dry 拒读", updated)
		eOK, dOK := makeSynthAssistantEntry("persona-dry-ok", "Persona 对话 · dry 正常", updated)
		c, _, _, stateDir, _ := newRefusalRetryFixture(
			t, day, updated,
			[]wire.KBEntry{eRef, eOK},
			map[string]wire.KBDetail{"chats/persona-dry-ref": dRef, "chats/persona-dry-ok": dOK},
			map[string]wire.KBDayResult{
				"persona-dry-ok@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: 正常内容。"}}},
			},
			map[string]error{"persona-dry-ref": synthRefusedErr("bad_request", "Refused.")},
		)
		if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, true, 0); err != nil {
			t.Fatalf("dry run failed: %v", err)
		}
		if _, err := os.Stat(DailyCheckpointDir(stateDir, day)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("dry run must not create checkpoint directory, stat err=%v", err)
		}
	})

	t.Run("corrupt_refusal_retry_snapshot_falls_back_cleanly", func(t *testing.T) {
		eRef, dRef := makeSynthAssistantEntry("persona-corrupt-ref", "Persona 对话 · 损坏快照", updated)
		eOK, dOK := makeSynthAssistantEntry("persona-corrupt-ok", "Persona 对话 · 正常", updated)
		c, src, _, stateDir, _ := newRefusalRetryFixture(
			t, day, updated,
			[]wire.KBEntry{eRef, eOK},
			map[string]wire.KBDetail{"chats/persona-corrupt-ref": dRef, "chats/persona-corrupt-ok": dOK},
			map[string]wire.KBDayResult{
				"persona-corrupt-ok@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: 正常内容。"}}},
			},
			map[string]error{"persona-corrupt-ref": synthRefusedErr("bad_request", "Refused.")},
		)
		if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 0); !errors.Is(err, ErrDailyReadRefusedRetry) {
			t.Fatalf("attempt 1 err=%v, want ErrDailyReadRefusedRetry", err)
		}
		retryPath := filepath.Join(DailyCheckpointDir(stateDir, day), dailyStage1RefusalRetryFile)
		if err := os.WriteFile(retryPath, []byte("not-gzip"), 0o600); err != nil {
			t.Fatal(err)
		}
		run, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, DailyReadRefusalRetries)
		if err != nil {
			t.Fatalf("fallback run after corrupt snapshot failed: %v", err)
		}
		if run == nil || run.Counts["read_refused_skipped"] != 1 {
			t.Fatalf("fallback run = %+v, want read_refused_skipped=1", run)
		}
		if got := src.dayCallCount("persona-corrupt-ok"); got != 2 {
			t.Errorf("expected full re-read on corrupt snapshot (2 calls), got %d", got)
		}
		if _, err := os.Stat(retryPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected corrupt refusal-retry snapshot removed, stat err=%v", err)
		}
	})
}

type bodySkipHookSource struct {
	*refusalRetryCountingSource
	onDay func(chat string)
}

func (s *bodySkipHookSource) Day(ctx context.Context, chat, day string) (wire.KBDayResult, error) {
	if s.onDay != nil {
		s.onDay(chat)
	}
	return s.refusalRetryCountingSource.Day(ctx, chat, day)
}

// TestRunDailyRefusalRetryPreservesBodyStateSkipsAndCollector verifies that body_state_skipped
// counts and collector checkpoint state progress cleanly across all 3 attempts (P2-1, P2-7, P2-9),
// including re-exporting updated collector state on attempt 2 and preserving body_state_skipped
// exactly once across a subsequent Stage-2 resume from stage1-snapshot.json.gz.
func TestRunDailyRefusalRetryPreservesBodyStateSkipsAndCollector(t *testing.T) {
	day := "2026-12-06"
	updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)
	eRef1, dRef1 := makeSynthAssistantEntry("persona-meta-ref-1", "Persona 对话 · 拒读一", updated)
	eRef2, dRef2 := makeSynthAssistantEntry("persona-meta-ref-2", "Persona 对话 · 拒读二", updated)
	eOK, dOK := makeSynthAssistantEntry("persona-meta-ok", "Persona 对话 · 正常", updated)
	c, baseSrc, _, stateDir, _ := newRefusalRetryFixture(
		t, day, updated,
		[]wire.KBEntry{eRef1, eRef2, eOK},
		map[string]wire.KBDetail{
			"chats/persona-meta-ref-1": dRef1,
			"chats/persona-meta-ref-2": dRef2,
			"chats/persona-meta-ok":    dOK,
		},
		map[string]wire.KBDayResult{
			"persona-meta-ok@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "18:00 我: 正常内容。"}}},
			"persona-meta-ref-1@" + day: {
				Day:      day,
				Messages: []wire.KBDayMessage{{N: 1, Text: "18:05 我: 第二轮恢复的内容。"}},
			},
		},
		map[string]error{
			"persona-meta-ref-1": synthRefusedErr("bad_request", "Temporarily refused."),
			"persona-meta-ref-2": synthRefusedErr("bad_request", "Permanently refused."),
		},
	)
	var skippedOnce sync.Once
	c.Src = &bodySkipHookSource{
		refusalRetryCountingSource: baseSrc,
		onDay: func(chat string) {
			if chat == "persona-meta-ok" {
				skippedOnce.Do(func() {
					c.recordBodyStateSkip("docs/synth-pending", "pending_sync")
				})
			}
		},
	}
	coll := &stubCollectorCheckpoint{saved: "cursor-v1"}
	c.Collect = coll

	// Attempt 1: exports cursor-v1 and records body_state_skipped:pending_sync=1.
	if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 0); !errors.Is(err, ErrDailyReadRefusedRetry) {
		t.Fatalf("attempt 1 err=%v, want ErrDailyReadRefusedRetry", err)
	}

	// Attempt 2: ref-1 recovers, ref-2 still refused; collector advances to cursor-v2 and MUST be re-exported.
	baseSrc.synthRefusalSource.mu.Lock()
	delete(baseSrc.synthRefusalSource.dayErrs, "persona-meta-ref-1")
	baseSrc.synthRefusalSource.mu.Unlock()
	coll.mu.Lock()
	coll.saved = "cursor-v2"
	coll.mu.Unlock()
	if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 1); !errors.Is(err, ErrDailyReadRefusedRetry) {
		t.Fatalf("attempt 2 err=%v, want ErrDailyReadRefusedRetry", err)
	}
	coll.mu.Lock()
	afterAttempt2Restored := coll.restored
	coll.saved = "should-not-overwrite-v2"
	coll.mu.Unlock()
	if afterAttempt2Restored != "cursor-v1" {
		t.Fatalf("attempt 2 restored cursor = %q, want %q", afterAttempt2Restored, "cursor-v1")
	}

	// Attempt 3: interrupt right after S1 completes (so stage1-snapshot.json.gz is written),
	// then resume S2 to prove body_state_skipped:pending_sync is restored exactly once (count == 1).
	runCtx, cancel := context.WithCancel(context.Background())
	c.DailyStageHook = func(stage string) {
		if stage == DailyStageS1 {
			cancel()
		}
	}
	if _, err := c.RunDailyWithPriorRefusals(runCtx, day, false, DailyReadRefusalRetries); !errors.Is(err, context.Canceled) {
		t.Fatalf("attempt 3 S1-cancel err=%v, want context.Canceled", err)
	}
	coll.mu.Lock()
	afterAttempt3Restored := coll.restored
	coll.mu.Unlock()
	if afterAttempt3Restored != "cursor-v2" {
		t.Fatalf("attempt 3 restored cursor = %q, want %q (re-exported on attempt 2)", afterAttempt3Restored, "cursor-v2")
	}
	if _, err := os.Stat(snapshotPath(DailyCheckpointDir(stateDir, day))); err != nil {
		t.Fatalf("expected formal stage1-snapshot.json.gz after S1 completion: %v", err)
	}

	// Resume from formal stage1-snapshot.json.gz and verify body_state_skipped:pending_sync == 1 (neither 0 nor 2).
	c.DailyStageHook = nil
	run, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, DailyReadRefusalRetries)
	if err != nil {
		t.Fatalf("Stage-2 resume after S1 failed: %v", err)
	}
	if run == nil || run.Counts["read_refused_skipped"] != 1 {
		t.Fatalf("resumed run = %+v, want read_refused_skipped=1", run)
	}
	if got := run.Counts["body_state_skipped:pending_sync"]; got != 1 {
		t.Fatalf("resumed run body_state_skipped:pending_sync = %d, want exactly 1 (counts=%v)", got, run.Counts)
	}
}
