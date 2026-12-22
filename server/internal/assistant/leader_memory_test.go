//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLeaderMemoryInjectsProjectExtensionAndUserDecisions(t *testing.T) {
	ctx := context.Background()
	s, f := notesEnv(t)
	now := time.Now().UTC()
	expired := now.Add(-time.Hour)
	future := now.Add(24 * time.Hour)

	// Configure prompts/projects extension block for the direction's bound KB project (天气-app).
	f.answerApp(AppPlugins, PluginsProjectContext, func(params json.RawMessage) (any, error) {
		var p assistantwire.ProjectContextParams
		_ = json.Unmarshal(params, &p)
		var blocks []assistantwire.ExtensionContextBlock
		for _, slug := range p.Projects {
			if slug == "天气-app" {
				blocks = append(blocks, assistantwire.ExtensionContextBlock{
					Extension: "qa-proj-ext",
					Name:      "ProjectExt",
					Project:   slug,
					Text:      "- Weather release branch freezes every Friday\n- QA: STANDING PREFERENCE",
				})
			}
		}
		return assistantwire.ExtensionContextResult{Blocks: blocks}, nil
	})

	// Configure memory_sources extension with standing, project-bound, unrelated, and sensitive entries.
	s.memoryExtension = &memExtensionSource{batch: memoryExtensionBatchOf([]wire.MemoryEntriesResult{{
		Tagged: true,
		Entries: []wire.MemoryEntry{
			{ID: "qa-stand", Text: "qa: standing preference", Subjects: []string{"天气-app"}, Standing: true, Rank: 950, Status: "active"},
			{ID: "qa-proj-rule", Text: "qa: 天气 App 打包前先检查签名证书", Subjects: []string{"天气-app"}, Rank: 850, Status: "active"},
			{ID: "qa-other-proj", Text: "qa: unrelated project note", Subjects: []string{"other-app"}, Rank: 900, Status: "active"},
			{ID: "qa-secret", Text: "qa: weather private tax info", Subjects: []string{"天气-app"}, Categories: []string{categoryFinance}, OriginSpace: "qa-finance", Rank: 999, Status: "active"},
		},
	}})}

	// Ledger decisions: global, direction-project, other-project, expired, agent, and a card answered in conv1 (#25801).
	s.memoryEntries = &memEntrySource{entries: []proto.AssistantEntry{
		{ID: "d-global", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "先出方案再动手", Quote: "先出方案再动手", At: now, Scope: proto.AssistantEntryScope{Executor: "assistant", Personal: true}},
		{ID: "d-weather", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "天气版暂缓上线", Quote: "天气版暂缓上线", At: now, ExpiresAt: future, Scope: proto.AssistantEntryScope{Executor: "assistant", Project: []string{"天气-app"}, Personal: true}},
		{ID: "d-other", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "别的项目决定", Quote: "别的项目决定", At: now, Scope: proto.AssistantEntryScope{Executor: "assistant", Project: []string{"other-app"}, Personal: true}},
		{ID: "d-expired", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "已过期的暂停令", Quote: "已过期的暂停令", At: now, ExpiresAt: expired, Scope: proto.AssistantEntryScope{Executor: "assistant", Personal: true}},
		{ID: "d-agent", Type: "decision", By: "agent", Trust: "agent", Status: "active", Text: "AGENT_INFERRED_DECISION", At: now, Scope: proto.AssistantEntryScope{Executor: "assistant", Project: []string{"天气-app"}}},
		{ID: "d-card", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "CONV1_CARD_ANSWER", Quote: "B", At: now, Source: proto.AssistantEntrySource{Machine: "server", Session: "conv1", Card: "ix-1"}, Scope: proto.AssistantEntryScope{Executor: "system", Machine: []string{"server"}, Personal: true}},
	}}

	// Leader context on start / resume / compaction carries both project extension memory and scoped user decisions.
	got, direct := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "conv_lead"}).Text, s.leaderProjectMemorySectionWith(ctx, "server", "conv_lead", nil)
	for _, want := range []string{
		"Weather release branch freezes every Friday",
		"qa: 天气 App 打包前先检查签名证书",
		"先出方案再动手",
		"天气版暂缓上线",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("leader context missing %q:\n%s", want, got)
		}
	}
	for _, bad := range []string{"qa: unrelated project note", "weather private tax info", "别的项目决定", "已过期的暂停令", "AGENT_INFERRED_DECISION", "CONV1_CARD_ANSWER"} {
		if strings.Contains(got, bad) {
			t.Errorf("leader context leaked %q:\n%s", bad, got)
		}
	}
	if strings.Count(strings.ToLower(got), "qa: standing preference") != 1 || strings.Contains(strings.ToLower(direct), "qa: standing preference") {
		t.Errorf("standing entry duplicated in leader context or direct project memory:\n%s\n%s", got, direct)
	}
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" }) // conv1's card answer stayed out above; as main chat's it is global
	// Compaction recovery for leader deterministically restores direction notes, project extension block, and scoped user decisions.
	s.directions.mu.Lock()
	s.directions.m["conv_lead"].Notes = "DIRECTION_REDLINE_RULE"
	s.directions.mu.Unlock()
	rec := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "conv_lead", RecoveryID: "leader-compact-1"}).Recovery
	for _, want := range []string{
		"DIRECTION_REDLINE_RULE",
		"Weather release branch freezes every Friday",
		"qa: 天气 App 打包前先检查签名证书",
		"先出方案再动手",
		"天气版暂缓上线", "CONV1_CARD_ANSWER",
	} {
		if !strings.Contains(rec, want) {
			t.Errorf("leader compact recovery missing %q:\n%s", want, rec)
		}
	}
	for _, bad := range []string{"别的项目决定", "已过期的暂停令", "AGENT_INFERRED_DECISION", "weather private tax info"} {
		if strings.Contains(rec, bad) {
			t.Errorf("leader compact recovery leaked %q:\n%s", bad, rec)
		}
	}

	// Wrong machine gets neither leader memory section nor recovery.
	if wrong := s.Context(ctx, ContextParams{MachineID: "wrong", SessionID: "conv_lead", RecoveryID: "leader-compact-2"}); strings.Contains(wrong.Text, "Weather release branch") || wrong.Recovery != "" {
		t.Fatalf("wrong machine received leader memory: %+v", wrong)
	}
}

func TestLeaderProjectProvenanceTailAndWholeLineBudget(t *testing.T) {
	ctx := context.Background()
	s, _ := notesEnv(t)
	on, dedup := true, memrecall.NewTurnDedup()
	setSettings(t, s, func(v *Settings) { v.MemoryApplicability = &on })
	where := &wire.MemoryWhere{Mode: "unstated", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: "qa-origin", Name: "QA Origin"}}}
	setEntry := func(text string) {
		s.memoryExtension = &memExtensionSource{batch: memoryExtensionBatchOf([]wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{ID: "qa-tail", Text: text, Subjects: []string{"天气-app"}, Status: "active", Where: where}}}})}
	}
	setEntry("qa leader rule")
	_, entries := s.leaderProjectMemoryEntriesWith(ctx, "server", "conv_lead", nil)
	if len(entries) != 1 || !strings.Contains(entries[0].Text, "qa leader rule") || !strings.Contains(entries[0].Text, "QA Origin") {
		t.Fatalf("leader provenance tail missing: %+v", entries)
	}
	setEntry(strings.Repeat("x", 1520))
	_, entries = s.leaderProjectMemoryEntriesWith(ctx, "server", "conv_lead", dedup)
	if len(entries) != 0 || dedup.Has(memoryExtensionIDPrefix+"qa-tail", normalizeMemoryLine(strings.Repeat("x", 1520))) {
		t.Fatalf("over-budget leader line was clipped, carried, or recorded: %+v", entries)
	}
}

func TestLeaderKBMemoryAndLessonsSnapshotAndPrivacy(t *testing.T) {
	ctx, now := context.Background(), time.Now().UTC().Format(time.RFC3339Nano)
	s, f := notesEnv(t)
	if b1, b2 := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "conv_lead"}).Text, s.Context(ctx, ContextParams{MachineID: "server", SessionID: "conv_lead"}).Text; b1 != b2 || strings.Contains(b1, "本方向项目的决策") {
		t.Fatalf("legacy leader snapshot drifted or leaked empty section:\n%s", b1)
	}
	_ = kbEng(t, s).AppendProjectMemoryBatch("天气-app", []kb.ProjectMemoryRecord{
		{ID: "d1", TodoID: "t1", Type: kb.ProjectMemoryDecision, Question: "SDK cache", Decision: "Memory LRU", Reason: "Low latency", Verification: kb.ProjectMemoryAccepted, RecordedAt: now},
		{ID: "p1", TodoID: "t1", Type: kb.ProjectMemoryPitfall, Conclusion: "Guard nil map on cold start", Verification: kb.ProjectMemoryAccepted, RecordedAt: now},
		{ID: "l1", TodoID: "t1", Type: kb.ProjectMemoryLesson, Kind: kb.LessonRepeatedMistake, Conclusion: "Run -race before merge", Verification: kb.ProjectMemoryAccepted, Seen: 2, FirstSeenAt: now, LastSeenAt: now, RecordedAt: now},
	})
	if s1, s2 := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "conv_lead"}).Text, s.Context(ctx, ContextParams{MachineID: "server", SessionID: "conv_lead"}).Text; s1 != s2 || !strings.Contains(s1, "Memory LRU") || !strings.Contains(s1, "Guard nil map on cold start") || strings.Contains(s1, "Run -race before merge") {
		t.Fatalf("leader KB memory (task_lessons=off) mismatch:\n%s", s1)
	}
	yes := true
	setSettings(t, s, func(v *Settings) { v.TaskLessons = &yes })
	snapOn := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "conv_lead", RecoveryID: "lead-kb-rec-1"})
	for _, want := range []string{"Memory LRU", "Guard nil map on cold start", "Run -race before merge"} {
		if !strings.Contains(snapOn.Text, want) || !strings.Contains(snapOn.Recovery, want) {
			t.Fatalf("leader KB memory (task_lessons=on) missing %q\ntext=%s\nrec=%s", want, snapOn.Text, snapOn.Recovery)
		}
	}
	f.setSessions("server", proto.Session{MachineID: "server", SessionID: "conv_lead", Assistant: true, Space: SpaceHealth})
	if blocked := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "conv_lead", RecoveryID: "lead-kb-rec-2"}); strings.Contains(blocked.Text, "Memory LRU") || strings.Contains(blocked.Recovery, "Memory LRU") {
		t.Fatalf("protected leader space leaked KB memory:\ntext=%s\nrec=%s", blocked.Text, blocked.Recovery)
	}
}

func TestScopedLedgerUserDecisionsDirectionScopeStalenessCompletedTodoAndCountCap(t *testing.T) {
	ctx := context.Background()
	s, _ := notesEnv(t)
	now := time.Now().UTC()
	staleAt := now.Add(-15 * 24 * time.Hour)
	doneAt := now.Add(-time.Hour)

	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })

	// Seed todos in memory: one open on another direction, one completed on conv_lead's project, one open on conv_lead, and one project-less main task.
	s.todos.mu.Lock()
	if s.todos.todos == nil {
		s.todos.todos = map[string]*Todo{}
	}
	s.todos.todos["todo_other"] = &Todo{ID: "todo_other", Title: "Other task", Project: "other-app", Supervision: &Supervision{Supervisor: "conv_other"}}
	s.todos.todos["todo_done"] = &Todo{ID: "todo_done", Title: "Finished weather task", Project: "天气-app", DoneAt: &doneAt, Supervision: &Supervision{Supervisor: "conv_lead"}}
	s.todos.todos["todo_open_lead"] = &Todo{ID: "todo_open_lead", Title: "Active weather task", Project: "天气-app", Supervision: &Supervision{Supervisor: "conv_lead"}}
	s.todos.todos["todo_noproj_other"] = &Todo{ID: "todo_noproj_other", Title: "Main one-off task without project", Supervision: &Supervision{Supervisor: "conv1"}}
	s.todos.mu.Unlock()

	s.memoryEntries = &memEntrySource{entries: []proto.AssistantEntry{
		// Old unscoped global decision without standing tag -> must expire (>14d) in both leader and main snapshots.
		{ID: "d-stale-global", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "STALE_UNSCOPED_DECISION", Quote: "STALE_UNSCOPED_DECISION", At: staleAt, Scope: proto.AssistantEntryScope{Executor: "assistant", Personal: true}},
		// Old explicitly marked standing rule -> must persist indefinitely.
		{ID: "d-standing", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "STANDING_GLOBAL_RULE", Quote: "STANDING_GLOBAL_RULE", At: staleAt, Tag: []string{"standing"}, Scope: proto.AssistantEntryScope{Executor: "assistant", Personal: true}},
		// Old project-scoped decision on conv_lead's project -> must expire (>14d).
		{ID: "d-stale-lead", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "STALE_LEADER_PROJECT_DECISION", Quote: "STALE_LEADER_PROJECT_DECISION", At: staleAt, Scope: proto.AssistantEntryScope{Executor: "assistant", Project: []string{"天气-app"}, Personal: true}},
		// Fresh task-specific card answered in main for a project-less main task -> must NOT leak to conv_lead.
		{ID: "d-main-task-card", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "MAIN_ONE_OFF_TASK_CARD", Quote: "Merge", At: now, Tag: []string{"todo:todo_noproj_other"}, Source: proto.AssistantEntrySource{Machine: "server", Session: "conv1", Card: "ix-main-task"}, Scope: proto.AssistantEntryScope{Executor: "system", Machine: []string{"server"}, Personal: true}},
		// Fresh direction-tagged decision for another direction -> must NOT leak to conv_lead.
		{ID: "d-other-dir", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "OTHER_DIRECTION_DECISION", Quote: "Skip", At: now, Tag: []string{"direction:conv_other"}, Source: proto.AssistantEntrySource{Machine: "server", Session: "conv1", Card: "ix-other-dir"}, Scope: proto.AssistantEntryScope{Executor: "system", Machine: []string{"server"}, Personal: true}},
		// Fresh decision linked to a completed todo on conv_lead's project -> must be filtered automatically.
		{ID: "d-done-todo", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "COMPLETED_TODO_DECISION", Quote: "Ship it", At: now, Tag: []string{"todo:todo_done"}, Source: proto.AssistantEntrySource{Machine: "server", Session: "conv1", Card: "ix-done"}, Scope: proto.AssistantEntryScope{Executor: "system", Machine: []string{"server"}, Project: []string{"天气-app"}, Personal: true}},
		// Fresh decision linked to an open todo on conv_lead's project answered in main -> must appear in conv_lead.
		{ID: "d-open-todo", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "OPEN_LEAD_TODO_DECISION", Quote: "Hold release", At: now, Tag: []string{"todo:todo_open_lead", "direction:conv_lead"}, Source: proto.AssistantEntrySource{Machine: "server", Session: "conv1", Card: "ix-open"}, Scope: proto.AssistantEntryScope{Executor: "system", Machine: []string{"server"}, Project: []string{"天气-app"}, Personal: true}},
	}}

	check := func(who, got string, want, bad []string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("%s decisions missing %q:\n%s", who, w, got)
			}
		}
		for _, b := range bad {
			if strings.Contains(got, b) {
				t.Errorf("%s decisions leaked %q:\n%s", who, b, got)
			}
		}
	}
	check("leader", s.leaderDecisionsSection(ctx, "server", "conv_lead"), []string{"STANDING_GLOBAL_RULE", "OPEN_LEAD_TODO_DECISION"},
		[]string{"STALE_UNSCOPED_DECISION", "STALE_LEADER_PROJECT_DECISION", "MAIN_ONE_OFF_TASK_CARD", "OTHER_DIRECTION_DECISION", "COMPLETED_TODO_DECISION"})

	// Main chat snapshot also expires stale unscoped decisions and completed-todo decisions, while keeping standing rules.
	var mainTexts []string
	for _, e := range s.scopedLedgerUserDecisions(ctx, "server", "conv1", true, "", leaderDecisionsMax) {
		mainTexts = append(mainTexts, e.Text)
	}
	check("main", strings.Join(mainTexts, "\n"), []string{"STANDING_GLOBAL_RULE", "MAIN_ONE_OFF_TASK_CARD", "OPEN_LEAD_TODO_DECISION"},
		[]string{"STALE_UNSCOPED_DECISION", "STALE_LEADER_PROJECT_DECISION", "COMPLETED_TODO_DECISION"})

	// Count cap keeps at most leaderDecisionsMaxCount newest decisions even when byte budget has room.
	var many []proto.AssistantEntry
	for i := range leaderDecisionsMaxCount + 5 {
		many = append(many, proto.AssistantEntry{ID: proto.AssistantEntryID("d-cap-" + string(rune('a'+i))), Type: "decision", By: "user",
			Trust: "user_verbatim", Status: "active", Text: "CAP_ITEM_" + string(rune('A'+i)), Quote: "CAP_ITEM_" + string(rune('A'+i)),
			At: now.Add(time.Duration(i) * time.Second), Scope: proto.AssistantEntryScope{Executor: "assistant", Personal: true}})
	}
	s.memoryEntries = &memEntrySource{entries: many}
	capped := s.scopedLedgerUserDecisions(ctx, "server", "conv_lead", false, "天气-app", 10_000)
	if len(capped) != leaderDecisionsMaxCount {
		t.Fatalf("capped decision count = %d, want %d", len(capped), leaderDecisionsMaxCount)
	}
	if !strings.Contains(capped[0].Text, "CAP_ITEM_Q") {
		t.Fatalf("expected newest entry first, got %q", capped[0].Text)
	}
}
