package agentnaming

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestBadAgentNames(t *testing.T) {
	for _, name := range []string{"", "Claude Code", "◐ Claude Code", "◑ Claude Code", "⠋ Claude Code", "persona", "guest", "example-project", "用中文工作，最后用中文汇报。 ## 需求（用户原话）", "请全程用中文工作和汇报。 ## 任务", "任务：修复导出", "/loop 检查任务", "这是一次只读技术验收。检查导出", "Task: implement export", "## Task"} {
		if !BadName(name, "/work/example-project") {
			t.Errorf("bad name not recognized: %q", name)
		}
	}
	for _, name := range []string{"修复会话标题", "Improve PDF export", "エクスポートを修正", "中文翻译", "Review the design", "Background job retries", "请求重试机制", "请求限流", "请假审批"} {
		if BadName(name, "/work/example-project") {
			t.Errorf("meaningful name rejected: %q", name)
		}
	}
	for _, name := range []string{"请求重试机制", "请求限流", "请假审批", "整理测试目录文件", "List persona hub files", "[体验测试] 只读列出测试目录的文件"} {
		if !ValidAgentName(name) {
			t.Errorf("meaningful model name rejected: %q", name)
		}
	}
	for _, name := range []string{"◐ 修复导出", "# 修复导出", "Claude Code", strings.Repeat("名", 41), "two\nlines", "<title>", "list-persona-hub-files", "list_persona_hub_files", "[体验测试] list-test-hub-files", "[体验测试]"} {
		if ValidAgentName(name) {
			t.Errorf("invalid model name accepted: %q", name)
		}
	}
	for _, tc := range []struct{ first, reply, wantLang, want, wantReason string }{
		{"[体验测试] 复测：只读列出 ~/persona-test-hub 的文件…", "只读列出测试目录的文件", "Chinese", "[体验测试] 只读列出测试目录的文件", ""},
		{"[体验测试] 复测：只读列出 ~/persona-test-hub 的文件…", "list-test-hub-files", "Chinese", "", "invalid_name"},
		{"[Test] List files in ~/persona-test-hub", "List test hub files", "English", "[Test] List test hub files", ""},
		{"[体験テスト] ~/persona-test-hub のファイルを一覧表示", "テストディレクトリのファイル一覧", "Japanese", "[体験テスト] テストディレクトリのファイル一覧", ""},
	} {
		var userMsg string
		s, _, _ := namingFixtureAN1(t, func(w http.ResponseWriter, r *http.Request) {
			var b struct{ Messages []struct{ Content string } }
			_ = json.NewDecoder(r.Body).Decode(&b)
			if len(b.Messages) > 0 {
				userMsg = b.Messages[0].Content
			}
			namingReplyAN1(w, tc.reply)
		})
		if got, reason := s.NameFromDialogue(context.Background(), tc.first, ""); got != tc.want || reason != tc.wantReason || !strings.Contains(userMsg, "<title_language>"+tc.wantLang+"</title_language>") {
			t.Fatalf("first=%q reply=%q got=(%q,%q) want=(%q,%q) msg=%q", tc.first, tc.reply, got, reason, tc.want, tc.wantReason, userMsg)
		}
	}
}

func TestAgentNameLedgerWriteFailureDoesNotPublish(t *testing.T) {
	s, f, calls := namingFixtureAN1(t, func(w http.ResponseWriter, r *http.Request) { namingReplyAN1(w, "Fix export") })
	// Admission must fail before model dispatch when the durable lease cannot be saved.
	base := s.host.Store()
	s.host.(hostAN1).SetStore(failingAgentNameStoreAN1{base})
	c := f.sessions["server"][0]
	if s.TryName(context.Background(), "server", c, time.Now()) || calls.Load() != 0 || s.DisplayName("server", c) != "" {
		t.Fatal("failed lease was dispatched or published")
	}
}

func TestAgentNameModelAndOneShot(t *testing.T) {
	s, f, calls := namingFixtureAN1(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["model"] != "sorting" || body["max_tokens"] != float64(256) {
			t.Errorf("wrong model/budget: %+v", body)
		}
		namingReplyAN1(w, "修复 PDF 导出图片")
	})
	c := f.sessions["server"][0]
	if !s.TryName(context.Background(), "server", c, time.Now()) {
		t.Fatal("did not call model")
	}
	if got := s.DisplayName("server", c); got != "修复 PDF 导出图片" {
		t.Fatalf("shared title: %q", got)
	}
	if s.TryName(context.Background(), "server", c, time.Now()) || calls.Load() != 1 {
		t.Fatal("default generated a second name")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if call.Method == assistantwire.DeviceSessionRename || call.Method == assistantwire.DeviceSessionSend {
			t.Fatalf("background naming touched Agent input: %+v", call)
		}
	}
}

func TestAgentNameFailureCooldown(t *testing.T) {
	s, f, calls := namingFixtureAN1(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	c := f.sessions["server"][0]
	if !s.TryName(context.Background(), "server", c, time.Now()) {
		t.Fatal("first attempt missing")
	}
	for i := 0; i < 100; i++ {
		if s.TryName(context.Background(), "server", c, time.Now()) {
			t.Fatal("retry storm")
		}
	}
	if calls.Load() != 1 || s.DisplayName("server", c) != "" {
		t.Fatal("failure changed name or retried")
	}
}

// Regression test (#22224): no_dialogue must not burn permanent Failures or spam retries while session
// activity is unchanged, and must name the session once new transcript activity and dialogue arrive.
func TestAgentNameNoDialogueDefersUntilActivityWithoutBurningFailures(t *testing.T) {
	s, f, calls := namingFixtureAN1(t, func(w http.ResponseWriter, r *http.Request) { namingReplyAN1(w, "Fix PDF export") })
	f.items = nil // no user/assistant text dialogue yet

	t0 := time.Now().Truncate(time.Second)
	c := proto.Session{
		SessionID:   "s1",
		Title:       "Claude Code",
		TitleSource: proto.TitleSourcePrompt,
		Status:      proto.StatusWorking,
		Rev:         1,
		UpdatedAt:   t0,
	}
	c.SetOutputTokens(0)
	f.setSessions("server", c)

	// 1. First pass sees no_dialogue: records activity marker, keeps Failures == 0.
	if !s.TryName(context.Background(), "server", c, t0) {
		t.Fatal("first attempt should have run")
	}
	if calls.Load() != 0 {
		t.Fatalf("model should not be called on no_dialogue, calls=%d", calls.Load())
	}
	key := Key("server", c.SessionID)
	rec := ledgerRecordAN1(s, key)
	if rec.Failures != 0 || rec.LastFailure != "no_dialogue" || rec.NoDialogueRev != 1 || !rec.NoDialogueUpdatedAt.Equal(t0) {
		t.Fatalf("unexpected ledger record after no_dialogue: %+v", rec)
	}

	// 2. Repeated polls with unchanged activity are deferred (even hours later) with zero retries.
	for i := 1; i <= 5; i++ {
		if s.TryName(context.Background(), "server", c, t0.Add(time.Duration(i)*time.Hour)) {
			t.Fatalf("attempt %d retried without new session activity", i)
		}
	}

	// 3. Even if activity advances > FailureLimit times before dialogue appears, Failures stays 0
	// (never permanently blacklisted).
	for step := 2; step <= FailureLimit+2; step++ {
		c.Rev = int64(step)
		c.UpdatedAt = t0.Add(time.Duration(step) * time.Minute)
		f.setSessions("server", c)
		if !s.TryName(context.Background(), "server", c, c.UpdatedAt) {
			t.Fatalf("step %d with new Rev did not recheck", step)
		}
	}
	rec = ledgerRecordAN1(s, key)
	if rec.Failures != 0 {
		t.Fatalf("no_dialogue burned permanent Failures: %+v", rec)
	}

	// 4. Once real dialogue arrives alongside new activity, the session is named cleanly.
	f.items = []proto.Item{{Seq: 1, Role: "user", Kind: proto.KindText, Text: "Fix PDF image export"}}
	c.Rev = 100
	c.UpdatedAt = t0.Add(20 * time.Minute)
	c.SetOutputTokens(42)
	f.setSessions("server", c)
	if !s.TryName(context.Background(), "server", c, c.UpdatedAt) {
		t.Fatal("session with new dialogue was not named (permanently blacklisted)")
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 model call once dialogue arrived, got %d", calls.Load())
	}
	if got := s.DisplayName("server", c); got != "Fix PDF export" {
		t.Fatalf("expected named title, got %q", got)
	}
	rec = ledgerRecordAN1(s, key)
	if rec.Failures != 0 || rec.LastFailure != "" || rec.NoDialogueRev != 0 {
		t.Fatalf("expected no_dialogue fields cleared after naming: %+v", rec)
	}
}

// Agent session naming is counted as its own use (agent.naming), not as Sorting, while it still runs on Sorting's
// model until it is given its own.
func TestAgentNamingCountedUnderItsOwnPurpose(t *testing.T) {
	s, _, calls := namingFixtureAN1(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["model"] != "sorting" {
			t.Errorf("naming left Sorting's model: %+v", body["model"])
		}
		namingReplyAN1(w, "Fix export")
	})
	if got, reason := s.NameFromDialogue(context.Background(), "Fix the PDF export", ""); got != "Fix export" || reason != "" || calls.Load() != 1 {
		t.Fatalf("named %q (%q) after %d calls", got, reason, calls.Load())
	}
	var counted []string
	for _, l := range s.host.(hostAN1).Logs() {
		if strings.Contains(l, "model_usage purpose=") {
			counted = append(counted, l)
		}
	}
	if len(counted) != 1 || !strings.Contains(counted[0], `model_usage purpose=agent.naming `) {
		t.Fatalf("model_usage lines: %q", counted)
	}
}

// Agent session naming switched off in Settings › Models (agent.naming): the background pass, a desktop start and a
// requested name stop before they read a dialogue, ask a model or count a failure, so switched back on, the session
// is named as before.
func TestAgentNamingSwitchedOffAsksNothingAndComesBack(t *testing.T) {
	ctx := context.Background()
	s, f, calls := namingFixtureAN1(t, func(w http.ResponseWriter, r *http.Request) { namingReplyAN1(w, "Fix PDF export") })
	switchOff := func(ids ...string) {
		t.Helper()
		if err := s.host.Store().PutSetting(ctx, models.PurposeDisabledKey, ids); err != nil {
			t.Fatal(err)
		}
	}
	switchOff(assistantwire.PurposeAgentNaming)
	c := f.sessions["server"][0]
	now := time.Now().Truncate(time.Second)
	for i := range FailureLimit + 1 { // each try past the last one's backoff
		if s.TryName(ctx, "server", c, now.Add(time.Duration(i)*2*time.Hour)) {
			t.Fatalf("try %d went ahead while switched off", i)
		}
	}
	s.SessionsChanged(assistantwire.DeviceSessions{MachineID: "server", Sessions: f.sessions["server"]})
	s.NameDesktopStart("server", assistantwire.StartedSession{SessionID: "s2", NameFrom: "Fix the PDF export"})
	s.agentNames.runs.Wait()
	_, err := s.requestAgentName(ctx, "server", "s1")
	var refusal *agentNameRefusal
	if !errors.As(err, &refusal) || refusal.code != "model_switched_off" || refusal.status != http.StatusConflict {
		t.Fatalf("requested name while switched off: %v", err)
	}
	f.mu.Lock()
	nodeCalls := len(f.calls)
	f.mu.Unlock()
	if calls.Load() != 0 || nodeCalls != 0 {
		t.Fatalf("switched off, yet %d model call(s) and %d node call(s): %+v", calls.Load(), nodeCalls, f.calls)
	}
	for _, sid := range []string{"s1", "s2"} {
		if r := ledgerRecordAN1(s, Key("server", sid)); r.Failures != 0 || r.LastFailure != "" || !r.NextAttempt.IsZero() {
			t.Fatalf("%s's record changed while switched off: %+v", sid, r)
		}
	}

	switchOff()
	if !s.TryName(ctx, "server", c, now.Add(24*time.Hour)) || calls.Load() != 1 || s.DisplayName("server", c) != "Fix PDF export" {
		t.Fatalf("switched back on: %d model call(s), name %q, record %+v", calls.Load(), s.DisplayName("server", c),
			ledgerRecordAN1(s, Key("server", "s1")))
	}
}
