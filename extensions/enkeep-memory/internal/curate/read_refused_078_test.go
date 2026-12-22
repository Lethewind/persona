package curate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// synthRefusalSource wraps a base kbsrc.Source and injects controlled per-chat Day errors
// (explicit read refusals or transient errors) for synthetic 0.7.8 regression tests.
type synthRefusalSource struct {
	kbsrc.Source
	mu        sync.Mutex
	extra     []wire.KBEntry
	extraMeta map[string]wire.KBDetail
	extraDay  map[string]wire.KBDayResult
	dayErrs   map[string]error
	dayCalls  map[string]int
}

func (s *synthRefusalSource) Recent(ctx context.Context, since, until time.Time) ([]wire.KBEntry, error) {
	base, err := s.Source.Recent(ctx, since, until)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]wire.KBEntry(nil), base...)
	out = append(out, s.extra...)
	return out, nil
}

func (s *synthRefusalSource) Get(ctx context.Context, kind, id string) (wire.KBDetail, error) {
	s.mu.Lock()
	d, ok := s.extraMeta[kind+"/"+id]
	s.mu.Unlock()
	if ok {
		return d, nil
	}
	return s.Source.Get(ctx, kind, id)
}

func (s *synthRefusalSource) Day(ctx context.Context, chat, day string) (wire.KBDayResult, error) {
	s.mu.Lock()
	if s.dayCalls == nil {
		s.dayCalls = map[string]int{}
	}
	s.dayCalls[chat]++
	derr, hasErr := s.dayErrs[chat]
	dres, hasRes := s.extraDay[chat+"@"+day]
	s.mu.Unlock()
	if hasErr {
		return wire.KBDayResult{}, derr
	}
	if hasRes {
		return dres, nil
	}
	return s.Source.Day(ctx, chat, day)
}

func makeSynthAssistantEntry(id, title string, updated time.Time) (wire.KBEntry, wire.KBDetail) {
	meta, _ := json.Marshal(map[string]any{
		"id":     id,
		"source": "persona",
		"kind":   "assistant",
		"name":   title,
		"mine":   true,
	})
	return wire.KBEntry{
		Kind:    "chats",
		ID:      id,
		Name:    title,
		Updated: updated,
		Source:  "persona",
		Extra:   "assistant",
	}, wire.KBDetail{
		Kind: "chats",
		ID:   id,
		Meta: meta,
	}
}

func synthRefusedErr(code, msg string) error {
	return fmt.Errorf("%w (%s): %w", convsrc.ErrReadRefused, code, &ext.Error{Code: code, Message: msg})
}

func writeSynthItemsSidecar(t *testing.T, stateDir string, oldTime time.Time) string {
	t.Helper()
	itemsPath := filepath.Join(stateDir, "items-v3.json")
	origContent := []byte(`{"it-synth-1":{"id":"it-synth-1","class":"fact","status":"active","text":"synthetic fact"}}`)
	if err := os.WriteFile(itemsPath, origContent, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(itemsPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	return itemsPath
}

// TestRunFastSkipsRefusedConversationAndAdvancesOthers078 verifies that a single refused conversation
// does not fail RunFast, logs only the conversation ID and fixed error code (never message text or
// platform error prose), advances other conversations' FastSeen cursors while leaving the refused one
// unmarked so it is retried after recovery, and keeps sticky non-zero skip visibility in Live.
func TestRunFastSkipsRefusedConversationAndAdvancesOthers078(t *testing.T) {
	day := "2026-12-06"
	now := time.Date(2026, 12, 6, 20, 35, 0, 0, time.UTC)

	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../testdata/sample")); err != nil {
		t.Fatal(err)
	}
	fx, err := kbsrc.LoadFixture(dir)
	if err != nil {
		t.Fatal(err)
	}

	const secretBody = "SYNTH_SECRET_CORRECTION_BODY_DO_NOT_LOG"
	const platformMsg = "SYNTH_PLATFORM_REFUSAL_PROSE_MUST_NOT_LOG"
	eRefused, dRefused := makeSynthAssistantEntry("persona-seg-refused-1", "Persona 对话 · 分段甲", now)
	eGood, dGood := makeSynthAssistantEntry("persona-root-ok-1", "Persona 对话 · 正常主对话", now)

	src := &synthRefusalSource{
		Source: fx,
		extra:  []wire.KBEntry{eRefused, eGood},
		extraMeta: map[string]wire.KBDetail{
			"chats/persona-seg-refused-1": dRefused,
			"chats/persona-root-ok-1":     dGood,
		},
		extraDay: map[string]wire.KBDayResult{
			"persona-root-ok-1@" + day: {
				Day: day,
				Messages: []wire.KBDayMessage{
					{N: 1, Text: "20:20 我: " + secretBody + " 我说过了，以后一律先给月季浇透，别再施肥"},
					{N: 2, Text: "20:21 助手: 收到，直接执行。"},
				},
			},
			"persona-seg-refused-1@" + day: {
				Day: day,
				Messages: []wire.KBDayMessage{
					{N: 1, Text: "20:30 我: 我说过了，发布前一律先跑冒烟检查"},
					{N: 2, Text: "20:31 助手: 明白。"},
				},
			},
		},
		dayErrs: map[string]error{
			"persona-seg-refused-1": synthRefusedErr("bad_request", platformMsg),
		},
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var logMu sync.Mutex
	var logs []string
	m := &stub.Model{}
	live := &Live{}
	c := &Curator{
		Src:   src,
		Model: m,
		St:    st,
		Cfg:   Defaults(),
		Loc:   time.UTC,
		Now:   func() time.Time { return now },
		Live:  live,
		Logf: func(format string, args ...any) {
			logMu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			logMu.Unlock()
		},
	}

	ctx := context.Background()
	n, err := c.RunFast(ctx)
	if err != nil {
		t.Fatalf("RunFast should skip refused conversation instead of failing: %v", err)
	}
	if n != 1 {
		t.Fatalf("RunFast digested %d conversation(s), want 1 (persona-root-ok-1)", n)
	}

	// Verify cursor advancement: good conversation advanced, refused conversation NOT marked processed.
	seen, _ := c.St.FastSeenOverlay()
	if seen["chats/persona-root-ok-1@"+day] != 2 {
		t.Fatalf("good conversation FastSeen = %d, want 2 (all=%v)", seen["chats/persona-root-ok-1@"+day], seen)
	}
	if _, marked := seen["chats/persona-seg-refused-1@"+day]; marked {
		t.Fatalf("refused conversation must NOT be marked in FastSeen: %v", seen)
	}

	// Verify Live skip visibility.
	rr := live.ReadRefused()
	if rr.FastDay != day || rr.FastSkipped != 1 {
		t.Fatalf("Live.ReadRefused() = %+v, want FastDay=%s FastSkipped=1", rr, day)
	}

	// Verify content-free logs contain the conversation ID, fixed error code, and skip count,
	// and NEVER message body or platform prose.
	logMu.Lock()
	joined := strings.Join(logs, "\n")
	logMu.Unlock()
	for _, want := range []string{"persona-seg-refused-1", "(code=bad_request)", "skipped 1 refused"} {
		if !strings.Contains(joined, want) {
			t.Errorf("logs missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, secretBody) {
		t.Errorf("logs leaked message body:\n%s", joined)
	}
	if strings.Contains(joined, platformMsg) {
		t.Errorf("logs leaked platform error text (must log error code only):\n%s", joined)
	}

	// Second RunFast while still refused (0 new lines in good conv): succeeds, logs 0 correction + 1 refused.
	logMu.Lock()
	logs = nil
	logMu.Unlock()
	n2, err := c.RunFast(ctx)
	if err != nil || n2 != 0 {
		t.Fatalf("second RunFast = (%d, %v), want (0, nil)", n2, err)
	}
	logMu.Lock()
	joined2 := strings.Join(logs, "\n")
	logMu.Unlock()
	if !strings.Contains(joined2, "skipped 1 refused conversation(s)") {
		t.Errorf("0-correction RunFast must still report refused skip count in logs: %s", joined2)
	}

	// Once platform stops refusing persona-seg-refused-1, next RunFast retries and digests it cleanly;
	// sticky skip visibility preserves the prior non-zero count rather than overwriting with 0.
	src.mu.Lock()
	delete(src.dayErrs, "persona-seg-refused-1")
	src.mu.Unlock()
	n3, err := c.RunFast(ctx)
	if err != nil || n3 != 1 {
		t.Fatalf("recovery RunFast = (%d, %v), want (1, nil)", n3, err)
	}
	seenAfter, _ := c.St.FastSeenOverlay()
	if seenAfter["chats/persona-seg-refused-1@"+day] != 2 {
		t.Fatalf("recovered conversation FastSeen = %d, want 2", seenAfter["chats/persona-seg-refused-1@"+day])
	}
	if got := live.ReadRefused(); got.FastDay != day || got.FastSkipped != 1 {
		t.Fatalf("0-skip recovery run must not overwrite prior FastSkipped, got %+v", got)
	}
}

// TestRunFastPropagatesTransientError078 verifies timeouts and network/transport errors are NOT swallowed.
func TestRunFastPropagatesTransientError078(t *testing.T) {
	now := time.Date(2026, 12, 6, 20, 40, 0, 0, time.UTC)

	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../testdata/sample")); err != nil {
		t.Fatal(err)
	}
	fx, err := kbsrc.LoadFixture(dir)
	if err != nil {
		t.Fatal(err)
	}
	e1, d1 := makeSynthAssistantEntry("persona-net-err-1", "Persona 对话 · 网络异常", now)
	src := &synthRefusalSource{
		Source:    fx,
		extra:     []wire.KBEntry{e1},
		extraMeta: map[string]wire.KBDetail{"chats/persona-net-err-1": d1},
		dayErrs:   map[string]error{"persona-net-err-1": context.DeadlineExceeded},
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &Curator{Src: src, Model: &stub.Model{}, St: st, Cfg: Defaults(), Loc: time.UTC, Now: func() time.Time { return now }}
	if _, err := c.RunFast(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RunFast transient error = %v, want context.DeadlineExceeded", err)
	}
	seen, _ := c.St.FastSeenOverlay()
	if len(seen) != 0 {
		t.Fatalf("FastSeen must stay empty on transient error: %v", seen)
	}
}

// TestRunDailySkipsRefusedConversationAndPreservesOthers078 verifies that RunDaily skips a single
// refused conversation when skips are allowed, records the normal conversation positively in Done and
// Funnel while leaving the refused one absent from Done, emits code-only content-free logs, surfaces
// clear skipped-read wording in run.Report, and keeps sticky skip visibility in Live.
func TestRunDailySkipsRefusedConversationAndPreservesOthers078(t *testing.T) {
	day := "2026-12-06"
	now := time.Date(2026, 12, 7, 3, 30, 0, 0, time.UTC)

	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../testdata/sample")); err != nil {
		t.Fatal(err)
	}
	fx, err := kbsrc.LoadFixture(dir)
	if err != nil {
		t.Fatal(err)
	}

	const secretBody = "SYNTH_DAILY_BODY_MUST_NOT_APPEAR_IN_LOGS"
	const platformMsg = "SYNTH_DAILY_PLATFORM_PROSE_MUST_NOT_LOG"
	eRefused, dRefused := makeSynthAssistantEntry("persona-seg-daily-1", "Persona 对话 · 被拒分段", time.Date(2026, 12, 6, 20, 30, 0, 0, time.UTC))
	eGood, dGood := makeSynthAssistantEntry("persona-root-daily-1", "Persona 对话 · 正常日对话", time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC))
	src := &synthRefusalSource{
		Source: fx,
		extra:  []wire.KBEntry{eRefused, eGood},
		extraMeta: map[string]wire.KBDetail{
			"chats/persona-seg-daily-1":  dRefused,
			"chats/persona-root-daily-1": dGood,
		},
		extraDay: map[string]wire.KBDayResult{
			"persona-root-daily-1@" + day: {
				Day: day,
				Messages: []wire.KBDayMessage{
					{N: 1, Text: "18:00 我: " + secretBody + " 以后发版前一律先核对校验和。"},
					{N: 2, Text: "18:01 助手: 记住了。"},
				},
			},
		},
		dayErrs: map[string]error{
			"persona-seg-daily-1": synthRefusedErr("bad_request", platformMsg),
		},
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := Defaults()
	cfg.Mode = "shadow"
	var logMu sync.Mutex
	var logs []string
	live := &Live{}
	c := &Curator{
		Src:   src,
		Model: &stub.Model{},
		St:    st,
		Cfg:   cfg,
		Loc:   time.UTC,
		Now:   func() time.Time { return now },
		Live:  live,
		Logf: func(format string, args ...any) {
			logMu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			logMu.Unlock()
		},
	}

	run, err := c.RunDaily(context.Background(), day, false)
	if err != nil {
		t.Fatalf("RunDaily should succeed after skipping refused conversation, got err: %v", err)
	}
	if run == nil || run.Finished == "" {
		t.Fatalf("expected completed run, got %+v", run)
	}
	if got := run.Counts["read_refused_skipped"]; got != 1 {
		t.Fatalf("run.Counts[read_refused_skipped] = %d, want 1", got)
	}
	for _, wantNote := range []string{"不会自动补读", "平台分段的内容已包含在所属对话里不丢", "enkeep_rerun"} {
		if !strings.Contains(run.Report, wantNote) {
			t.Errorf("dailyReport missing skipped-read notice %q:\n%s", wantNote, run.Report)
		}
	}
	if strings.Contains(run.Report, "下次会重试") {
		t.Errorf("dailyReport must not claim auto-retry on daily skip:\n%s", run.Report)
	}
	if rr := live.ReadRefused(); rr.DailyDay != day || rr.DailySkipped != 1 {
		t.Fatalf("Live.ReadRefused() = %+v, want DailyDay=%s DailySkipped=1", rr, day)
	}
	// A subsequent 0-skip daily/rerun must not overwrite the recorded non-zero skip count.
	live.SetReadRefused("daily", "2026-12-05", 0)
	if rr := live.ReadRefused(); rr.DailyDay != day || rr.DailySkipped != 1 {
		t.Fatalf("SetReadRefused(..., 0) overwrote prior skip count: %+v", rr)
	}
	if snap := live.Snapshot(); snap == nil || snap.Daily == nil || snap.Daily.ReadRefusedSkipped != 1 {
		t.Fatalf("Snapshot.Daily.ReadRefusedSkipped not published: %+v", snap)
	}

	// Positive AND negative Done/Funnel assertions: good conversation was admitted & marked Done,
	// while the refused conversation was never marked Done.
	st.Lock()
	funnelAdmitted := st.S.Funnel[day].Admitted
	goodDoneFound := false
	for k, d := range st.S.Done {
		if d == nil {
			continue
		}
		if strings.Contains(d.Chat, "persona-seg-daily-1") {
			st.Unlock()
			t.Fatalf("refused conversation must NOT be marked Done: key=%s done=%+v", k, d)
		}
		if strings.Contains(d.Chat, "persona-root-daily-1") && d.Day == day {
			goodDoneFound = true
		}
	}
	st.Unlock()
	if funnelAdmitted < 1 {
		t.Fatalf("Funnel[%s].Admitted = %d, want >= 1", day, funnelAdmitted)
	}
	if !goodDoneFound {
		t.Fatalf("positive assertion failed: normal conversation persona-root-daily-1 was not written to Done")
	}

	logMu.Lock()
	joined := strings.Join(logs, "\n")
	logMu.Unlock()
	for _, want := range []string{"persona-seg-daily-1", "(code=bad_request)", "refused_skipped=1", "read_refused_skipped=1"} {
		if !strings.Contains(joined, want) {
			t.Errorf("daily logs missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, secretBody) {
		t.Errorf("daily logs leaked message body:\n%s", joined)
	}
	if strings.Contains(joined, platformMsg) {
		t.Errorf("daily logs leaked platform error text (must log error code only):\n%s", joined)
	}
}

// TestRunDailyProportionalRefusalGuard078 verifies the proportional refusal guard: when refusedSkipped >= 3 and
// refusedSkipped > len(units), RunDaily fails before acquiring Done/Items even when prior retries
// already reached DailyReadRefusalRetries, leaves the day unmarked, and never rewrites items-v3.json.
func TestRunDailyProportionalRefusalGuard078(t *testing.T) {
	day := "2026-12-06"
	now := time.Date(2026, 12, 7, 3, 30, 0, 0, time.UTC)
	updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)
	oldTime := time.Date(2026, 12, 6, 1, 2, 3, 0, time.UTC)

	for _, tc := range []struct {
		name     string
		refused  int
		normal   int
		wantFail bool
	}{
		{name: "3_refused_0_normal_fails", refused: 3, normal: 0, wantFail: true},
		{name: "3_refused_1_normal_fails", refused: 3, normal: 1, wantFail: true},
		{name: "3_refused_2_normal_fails", refused: 3, normal: 2, wantFail: true},
		{name: "3_refused_3_normal_passes", refused: 3, normal: 3, wantFail: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fxDir := t.TempDir()
			if err := os.CopyFS(fxDir, os.DirFS("../../testdata/sample")); err != nil {
				t.Fatal(err)
			}
			fx, err := kbsrc.LoadFixture(fxDir)
			if err != nil {
				t.Fatal(err)
			}

			src := &synthRefusalSource{
				Source:    fx,
				extraMeta: map[string]wire.KBDetail{},
				extraDay:  map[string]wire.KBDayResult{},
				dayErrs:   map[string]error{},
			}
			for i := 1; i <= tc.refused; i++ {
				id := fmt.Sprintf("persona-prop-refused-%d", i)
				e, d := makeSynthAssistantEntry(id, fmt.Sprintf("Persona 对话 · 被拒%d", i), updated)
				src.extra = append(src.extra, e)
				src.extraMeta["chats/"+id] = d
				src.dayErrs[id] = synthRefusedErr("bad_request", "This conversation is temporarily unavailable.")
			}
			for i := 1; i <= tc.normal; i++ {
				id := fmt.Sprintf("persona-prop-ok-%d", i)
				e, d := makeSynthAssistantEntry(id, fmt.Sprintf("Persona 对话 · 正常%d", i), updated)
				src.extra = append(src.extra, e)
				src.extraMeta["chats/"+id] = d
				src.extraDay[id+"@"+day] = wire.KBDayResult{
					Day: day,
					Messages: []wire.KBDayMessage{
						{N: 1, Text: fmt.Sprintf("18:%02d 我: 以后发版前一律先核对清单 %d。", i, i)},
						{N: 2, Text: fmt.Sprintf("18:%02d 助手: 好的。", i)},
					},
				}
			}

			stateDir := t.TempDir()
			st, err := store.Open(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			itemsPath := writeSynthItemsSidecar(t, stateDir, oldTime)
			cfg := Defaults()
			cfg.Mode = "shadow"
			c := &Curator{
				Src:   src,
				Model: &stub.Model{},
				St:    st,
				Cfg:   cfg,
				Loc:   time.UTC,
				Now:   func() time.Time { return now },
			}

			run, runErr := c.RunDailyWithPriorRefusals(context.Background(), day, false, DailyReadRefusalRetries)
			if tc.wantFail {
				if runErr == nil {
					t.Fatalf("expected proportional refusal error, got nil (run=%+v)", run)
				}
				if errors.Is(runErr, ErrDailyReadRefusedRetry) {
					t.Fatalf("proportional refusal guard must return a plain error (not ErrDailyReadRefusedRetry): %v", runErr)
				}
				if len(st.S.Runs) != 0 {
					t.Fatalf("day must not be recorded as ran on proportional refusal failure: %+v", st.S.Runs)
				}
				info, err := os.Stat(itemsPath)
				if err != nil {
					t.Fatal(err)
				}
				if !info.ModTime().Equal(oldTime) {
					t.Fatalf("items-v3.json was rewritten on proportional refusal failure: mtime=%v, want %v", info.ModTime(), oldTime)
				}
				return
			}
			if runErr != nil {
				t.Fatalf("control case (3 refused, 3 normal) failed unexpectedly: %v", runErr)
			}
			if run == nil || run.Counts["read_refused_skipped"] != 3 {
				t.Fatalf("control case run.Counts[read_refused_skipped] = %+v, want 3", run)
			}
		})
	}
}

// TestRunDailyRetryBeforeSkip078 verifies retry-before-skip behavior: the first DailyReadRefusalRetries (2) scheduled daily
// attempts encountering any refusal return ErrDailyReadRefusedRetry before acquiring Done/Items (leaving
// the day unrecorded and items-v3.json untouched); the 3rd attempt accepts partial skips and completes
// the day; and if the refusal clears mid-retry, the next attempt reads all conversations with 0 skips.
func TestRunDailyRetryBeforeSkip078(t *testing.T) {
	day := "2026-12-06"
	now := time.Date(2026, 12, 7, 3, 30, 0, 0, time.UTC)
	updated := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)
	oldTime := time.Date(2026, 12, 6, 1, 2, 3, 0, time.UTC)

	setup := func(t *testing.T) (*Curator, *synthRefusalSource, *store.Store, string) {
		t.Helper()
		fxDir := t.TempDir()
		if err := os.CopyFS(fxDir, os.DirFS("../../testdata/sample")); err != nil {
			t.Fatal(err)
		}
		fx, err := kbsrc.LoadFixture(fxDir)
		if err != nil {
			t.Fatal(err)
		}
		eRefused, dRefused := makeSynthAssistantEntry("persona-rr2-refused", "Persona 对话 · 临时拒读", updated)
		eGood, dGood := makeSynthAssistantEntry("persona-rr2-ok", "Persona 对话 · 正常对话", updated)
		src := &synthRefusalSource{
			Source: fx,
			extra:  []wire.KBEntry{eRefused, eGood},
			extraMeta: map[string]wire.KBDetail{
				"chats/persona-rr2-refused": dRefused,
				"chats/persona-rr2-ok":      dGood,
			},
			extraDay: map[string]wire.KBDayResult{
				"persona-rr2-ok@" + day: {
					Day: day,
					Messages: []wire.KBDayMessage{
						{N: 1, Text: "18:00 我: 以后发版前一律先核对校验和。"},
						{N: 2, Text: "18:01 助手: 记住了。"},
					},
				},
				"persona-rr2-refused@" + day: {
					Day: day,
					Messages: []wire.KBDayMessage{
						{N: 1, Text: "18:05 我: 以后果酱罐一律贴熬制日期。"},
						{N: 2, Text: "18:06 助手: 好的。"},
					},
				},
			},
			dayErrs: map[string]error{
				"persona-rr2-refused": synthRefusedErr("bad_request", "Conversation history is not ready yet."),
			},
		}
		stateDir := t.TempDir()
		st, err := store.Open(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		itemsPath := writeSynthItemsSidecar(t, stateDir, oldTime)
		cfg := Defaults()
		cfg.Mode = "shadow"
		c := &Curator{
			Src:   src,
			Model: &stub.Model{},
			St:    st,
			Cfg:   cfg,
			Loc:   time.UTC,
			Now:   func() time.Time { return now },
			Live:  &Live{},
		}
		return c, src, st, itemsPath
	}

	t.Run("two_retries_then_accept_on_third", func(t *testing.T) {
		c, _, st, itemsPath := setup(t)
		for prior := 0; prior < DailyReadRefusalRetries; prior++ {
			_, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, prior)
			if !errors.Is(err, ErrDailyReadRefusedRetry) {
				t.Fatalf("prior=%d: err=%v, want ErrDailyReadRefusedRetry", prior, err)
			}
			if len(st.S.Runs) != 0 {
				t.Fatalf("prior=%d: day must not be marked ran before accepting skips", prior)
			}
			info, err := os.Stat(itemsPath)
			if err != nil {
				t.Fatal(err)
			}
			if !info.ModTime().Equal(oldTime) {
				t.Fatalf("prior=%d: items-v3.json rewritten during retry: mtime=%v, want %v", prior, info.ModTime(), oldTime)
			}
		}

		// 3rd attempt (prior == DailyReadRefusalRetries): accepts skip and completes day.
		run, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, DailyReadRefusalRetries)
		if err != nil {
			t.Fatalf("3rd attempt should accept skips, got err=%v", err)
		}
		if run == nil || run.Finished == "" || run.Counts["read_refused_skipped"] != 1 {
			t.Fatalf("3rd attempt run = %+v, want finished with read_refused_skipped=1", run)
		}
	})

	t.Run("refusal_clears_mid_retry_reads_all_with_zero_skips", func(t *testing.T) {
		c, src, st, _ := setup(t)
		if _, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 0); !errors.Is(err, ErrDailyReadRefusedRetry) {
			t.Fatalf("attempt 1 err=%v, want ErrDailyReadRefusedRetry", err)
		}
		// Refusal clears before attempt 2.
		src.mu.Lock()
		delete(src.dayErrs, "persona-rr2-refused")
		src.mu.Unlock()

		run, err := c.RunDailyWithPriorRefusals(context.Background(), day, false, 1)
		if err != nil {
			t.Fatalf("attempt 2 after refusal cleared failed: %v", err)
		}
		if got := run.Counts["read_refused_skipped"]; got != 0 {
			t.Fatalf("attempt 2 read_refused_skipped = %d, want 0", got)
		}
		st.Lock()
		admitted := st.S.Funnel[day].Admitted
		st.Unlock()
		if admitted < 2 {
			t.Fatalf("expected both conversations admitted after refusal cleared, got Funnel[%s].Admitted=%d", day, admitted)
		}
	})
}

// TestRunDailyReadFailureDoesNotRewriteItemsSidecar078 verifies that when RunDaily fails during the
// read stage (transient error or ErrAway), AcquireItems is never called and items-v3.json is never rewritten.
func TestRunDailyReadFailureDoesNotRewriteItemsSidecar078(t *testing.T) {
	day := "2026-12-06"
	now := time.Date(2026, 12, 7, 3, 30, 0, 0, time.UTC)

	for _, tc := range []struct {
		name      string
		dayErr    error
		wantMatch error
	}{
		{name: "transient_timeout", dayErr: context.DeadlineExceeded, wantMatch: context.DeadlineExceeded},
		{name: "assistant_away", dayErr: fmt.Errorf("%w: computer offline", convsrc.ErrAway), wantMatch: ErrModelDown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fxDir := t.TempDir()
			if err := os.CopyFS(fxDir, os.DirFS("../../testdata/sample")); err != nil {
				t.Fatal(err)
			}
			fx, err := kbsrc.LoadFixture(fxDir)
			if err != nil {
				t.Fatal(err)
			}
			e1, d1 := makeSynthAssistantEntry("persona-fail-1", "Persona 对话 · 异常", time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC))
			src := &synthRefusalSource{
				Source:    fx,
				extra:     []wire.KBEntry{e1},
				extraMeta: map[string]wire.KBDetail{"chats/persona-fail-1": d1},
				dayErrs:   map[string]error{"persona-fail-1": tc.dayErr},
			}

			stateDir := t.TempDir()
			st, err := store.Open(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			oldTime := time.Date(2026, 12, 6, 1, 2, 3, 0, time.UTC)
			itemsPath := writeSynthItemsSidecar(t, stateDir, oldTime)
			if !st.HasItemsSidecar() {
				t.Fatal("expected HasItemsSidecar() == true")
			}

			c := &Curator{
				Src:   src,
				Model: &stub.Model{},
				St:    st,
				Cfg:   Defaults(),
				Loc:   time.UTC,
				Now:   func() time.Time { return now },
			}
			_, runErr := c.RunDaily(context.Background(), day, false)
			if !errors.Is(runErr, tc.wantMatch) {
				t.Fatalf("RunDaily err = %v, want %v", runErr, tc.wantMatch)
			}
			info, err := os.Stat(itemsPath)
			if err != nil {
				t.Fatal(err)
			}
			if !info.ModTime().Equal(oldTime) {
				t.Fatalf("items-v3.json was rewritten on read-stage failure: mtime=%v, want unchanged %v", info.ModTime(), oldTime)
			}
		})
	}
}
