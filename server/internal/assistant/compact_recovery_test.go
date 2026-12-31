//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings/promptprofile"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"html"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestCompactRecoveryTodoNotes(t *testing.T) {
	ctx := context.Background()
	s := newKBService(t, newFakeHub().withMachine())
	setSettings(t, s, func(v *Settings) { v.Main = "main" })
	mustDo(t, s.ensureTodosLoaded(ctx))

	project := &kb.Project{Slug: "recovery", Name: "Recovery"}
	store := kbEng(t, s).Store
	mustDo(t, store.PutProject(project))
	projectState := strings.Repeat("Project state. ", 28) + "Project checkpoint."
	if err := os.WriteFile(store.Path(kb.KindProject, project.Slug, "STATE.md"), []byte(projectState), 0600); err != nil {
		t.Fatal(err)
	}

	todo := &Todo{
		ID:        "primary",
		Title:     "Ship the fix",
		Stage:     "verify",
		UpdatedAt: time.Unix(2, 0),
		Project:   project.Slug,
		Agents:    []TodoAgent{{MachineID: "server", SessionID: "worker"}},
		Supervision: &Supervision{
			State:    "pending_review",
			DoneWhen: []string{"Check the build", "Record the result"},
		},
	}
	siblingTitle := strings.Repeat("Sibling task. ", 27) + "Sibling checkpoint."
	s.todos.mu.Lock()
	s.todos.todos[todo.ID] = todo
	s.todos.todos["sibling"] = &Todo{ID: "sibling", Title: siblingTitle, Stage: "develop", UpdatedAt: time.Unix(1, 0)}
	s.todos.activeBySession[[2]string{"server", "worker"}] = todo.ID
	s.todos.mu.Unlock()

	const special = `<&"'`
	const operational = "[active | todo/primary]\nShip the fix\nstage=verify\ndone_when: Check the build; Record the result\nstate=pending_review\nsession=server/worker\n"
	const siblingSource = "[active | todo/sibling]\n"
	const projectSource = "[legacy-note project/recovery/STATE.md mtime="
	for _, tc := range []struct {
		name, notes, preview string
	}{
		{"empty", " \n\t ", ""},
		{"short", "  Note " + special + "  ", "  Note " + special + "  "},
		{"ASCII", strings.Repeat("a", 4000) + "END_OF_NOTE", strings.Repeat("a", 197) + "…"},
		{"UTF-8", strings.Repeat("界", 1500) + "END_OF_NOTE", strings.Repeat("界", 65) + "…"},
		{"escaped", "Note " + strings.Repeat(special, 1000) + "END_OF_NOTE", "Note " + strings.Repeat(special, 10) + "…"},
		{"escape-only overflow", "Note " + strings.Repeat(special, 12), "Note " + strings.Repeat(special, 10) + "…"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.todos.mu.Lock()
			todo.Notes = tc.notes
			s.todos.mu.Unlock()

			wantTodo := operational
			if tc.preview != "" {
				wantTodo += html.EscapeString(tc.preview) + "\n"
			}
			for _, scope := range []struct {
				session string
				budget  int
			}{{"main", 6144}, {"worker", 3072}} {
				p := ContextParams{SessionID: scope.session, MachineID: "server", RecoveryID: "cp-1", RecoveryOnly: true}
				got := s.Context(ctx, p).Recovery
				if budget := s.compactRecoveryBudget(ctx, p); budget != scope.budget || len(got) > budget || !utf8.ValidString(got) {
					t.Errorf("%s recovery budget=%d, length=%d, valid UTF-8=%t", scope.session, budget, len(got), utf8.ValidString(got))
				}
				if !strings.Contains(got, wantTodo+"\n") || strings.Contains(got, "END_OF_NOTE") {
					t.Errorf("%s recovery has incorrect to-do fields or notes preview:\n%s", scope.session, got)
				}
				if scope.session == "worker" {
					if strings.Contains(got, siblingSource) {
						t.Error("worker recovery included an unrelated to-do")
					}
					continue
				}
				wantFollowing := "\n" + siblingSource + siblingTitle + "\nstage=develop\n\n"
				if !strings.Contains(got, wantTodo+wantFollowing) || !strings.Contains(got, projectSource) || !strings.Contains(got, projectState) {
					t.Errorf("main recovery lost or reordered state:\n%s", got)
				}
			}
		})
	}
}

func TestDefaultCompactionUsesNativeRuntimeAndSupportsCustom(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	spaceSupervised(s, "trip", "lead")
	if s.compactionProfile(t.Context(), ContextParams{SessionID: "lead", MachineID: "server"}).Budget() != 4096 {
		t.Fatal("space supervisor lost its delivery role")
	}
	for _, locale := range []string{"zh-Hans", "en", "ja"} {
		f.hello.Locale = locale
		for _, sid := range []string{"ordinary", "lead"} {
			got := s.Context(context.Background(), ContextParams{SessionID: sid, MachineID: "server"})
			if got.CompactInstructions == nil || *got.CompactInstructions != "" || got.Recovery != "" {
				t.Fatalf("locale %s sid %s: expected non-nil empty instructions, got %+v", locale, sid, got)
			}
		}
		for _, md := range []string{
			s.claudeMD(context.Background(), "server", false),
			prompts.RenderAssistantHealthClaudeMD(s.healthPrompt(context.Background(), "server")),
		} {
			for _, forbidden := range []string{"Compact UTF-8", "4096", "10240", "six sections"} {
				if strings.Contains(md, forbidden) {
					t.Fatalf("locale %s generated instructions still contain %q:\n%s", locale, forbidden, md)
				}
			}
		}
	}
}

func TestCompactRecoverySourceScopeAndVerbatimDecisions(t *testing.T) {
	database := todoTestDB(t)
	s, f, todo := outcomeEnv(t, database, "")
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	now := time.Now().UTC()
	for _, r := range []db.TodoDecisionRow{
		{ID: "user-decision", TodoID: todo.ID, Choice: "Keep the original words: 示例决定先完成任务A。", Source: db.DecisionThread, SourceMessage: "message-original", CreatedAt: now},
		{ID: "agent-decision", TodoID: todo.ID, Choice: "AGENT_ONLY", Source: db.DecisionAgent, CreatedAt: now},
		{ID: "old-decision", TodoID: todo.ID, Choice: "OLD_ONLY", Source: db.DecisionManual, CreatedAt: now.AddDate(0, 0, -8)},
	} {
		if _, err := database.InsertTodoDecision(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	e := kbEng(t, s)
	project := ownProject(e, todo)
	if project == nil { // The fixture infers its project from the linked worker directory.
		project = e.FindProject("天气-app")
	}
	if project == nil {
		t.Fatal("missing project")
	}
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].Project = project.Slug
	s.todos.mu.Unlock()
	if err := os.WriteFile(e.Store.Path(kb.KindProject, project.Slug, "STATE.md"), []byte("STATE_FROM_PROJECT"+strings.Repeat("状态", 2000)), 0600); err != nil {
		t.Fatal(err)
	}
	f.setItems(
		proto.Item{ID: "u-recent", Seq: 4, Role: "user", Kind: proto.KindText, Text: "RECENT_ORIGINAL"},
		proto.Item{ID: "partial", Role: "user", Kind: proto.KindText, Text: "PARTIAL_QUOTE_ONLY", FullSize: 10000},
		proto.Item{ID: "stored", Role: "user", Kind: proto.KindText, Text: "STORED_QUOTE_ONLY", Stored: &proto.StoredItem{}},
		proto.Item{ID: "relay", Role: "user", Kind: proto.KindText, Text: "RELAY_ONLY", Source: &proto.MessageSource{Kind: proto.SourceConversation}},
		proto.Item{ID: "native-relay", Role: "user", Kind: proto.KindText, Text: "NATIVE_RELAY_ONLY", From: "other-session"},
	)
	p := ContextParams{SessionID: "conv1", MachineID: "server", RecoveryID: "break-1"}
	out, handled, err := s.nodeAnswer(ctx, "server", "assistant.context", json.RawMessage(`{"session_id":"conv1","recovery_id":"break-1","machine_id":"untrusted"}`))
	if err != nil || !handled {
		t.Fatalf("context routing: %v", err)
	}
	got := out.(ContextResult)
	for _, want := range []string{"break-1", "STATE_FROM_PROJECT", "示例决定先完成任务A。", "message-original"} {
		if !strings.Contains(got.Recovery, want) {
			t.Errorf("recovery lacks %q: %s", want, got.Recovery)
		}
	}
	for _, bad := range []string{"RECENT_ORIGINAL", "AGENT_ONLY", "OLD_ONLY", "RELAY_ONLY", "NATIVE_RELAY_ONLY", "PARTIAL_QUOTE_ONLY", "STORED_QUOTE_ONLY"} {
		if strings.Contains(got.Recovery, bad) {
			t.Errorf("leaked %q", bad)
		}
	}
	if budget := s.compactRecoveryBudget(ctx, p); budget != 6144 {
		t.Fatalf("main budget=%d", budget)
	}
	p.SessionID = "s1"
	p.MachineID = "box"
	if budget := s.compactRecoveryBudget(ctx, p); budget != 3072 {
		t.Fatalf("worker budget=%d", budget)
	}
	worker := s.compactRecoverySource(ctx, p)
	if !strings.Contains(truth.Assemble("en", p.RecoveryID, worker, 3072, false), "OLD_ONLY") {
		t.Fatal("worker lost its older standing user decision")
	}
	p.MachineID = "wrong"
	if budget := s.compactRecoveryBudget(ctx, p); budget != 0 {
		t.Fatal("wrong machine received recovery")
	}
}

func TestGoldenCompactRecoveryContext(t *testing.T) {
	for _, language := range []string{"zh-Hans", "en", "ja"} {
		golden(t, "compact_recovery."+language, truth.Assemble(language, "checkpoint", compactRecoveryData{}, 6144, false))
	}
}

func TestPromptContextDedupCompactRecovery(t *testing.T) {
	s, f := notesEnv(t)
	ctx := t.Context()
	f.mu.Lock()
	f.hello.Locale = "en"
	f.mu.Unlock()
	setSettings(t, s, func(v *Settings) { v.Notes = ptr("Use my local time.\nAsk before publishing.") })
	editDirections(t, s, func(m map[string]*directionowner.Direction) {
		m["conv_lead"].Notes = "Keep the direction rule."
	})
	p := ContextParams{MachineID: "server", SessionID: "conv_lead", RecoveryID: "checkpoint"}

	if got := s.compactRecoveryContext(ctx, p).Recovery; !strings.Contains(got, "Keep the direction rule.") || strings.Contains(got, "assistant/about") || strings.Contains(got, "Use my local time.") {
		t.Fatalf("default recovery should omit About Me while keeping direction rules:\n%s", got)
	}
	prepared := s.compactRecoverySource(ctx, p)
	prepared.State = append(prepared.State, prompts.RecoveryEntry{Source: "todo/active", Text: "Current task status"})
	decision := "Verbatim owner decision. " + strings.Repeat("Details. ", 300)
	prepared.Decisions = append(prepared.Decisions, prompts.RecoveryEntry{Source: "todo/active/decision/one", Text: decision})
	prepareRecovery(t, s, p.MachineID, p.SessionID, prepared)
	p.RecoveryOnly = true
	got := s.compactRecoveryContext(ctx, p).Recovery
	for _, want := range []string{"Keep the direction rule.", "Current task status", decision} {
		if !strings.Contains(got, want) {
			t.Fatalf("default recovery lost a rule, task state or decision (%d bytes)", len(want))
		}
	}
	if strings.Contains(got, "assistant/about") || strings.Contains(got, "Use my local time.") || len(got) > compactRecoveryBytes {
		t.Fatalf("default recovery repeated About Me or exceeded its budget:\n%s", got)
	}
	setSettings(t, s, func(v *Settings) { v.Prompt.Turn(promptprofile.ContextDedupKey, true) })
	if s.compactRecoveryContext(ctx, p).Recovery != got {
		t.Fatal("explicit true recovery differed from default")
	}
	setSettings(t, s, func(v *Settings) { v.Prompt.Turn(promptprofile.ContextDedupKey, false) })
	if legacy := s.compactRecoveryContext(ctx, p).Recovery; !strings.Contains(legacy, "[rule | assistant/about]\nUse my local time.\n") || !strings.Contains(legacy, "[rule | assistant/about]\nAsk before publishing.\n") || strings.Contains(legacy, decision) {
		t.Fatalf("disabled recovery did not restore its original rules and decision budget:\n%s", legacy)
	}
}

func TestCompactRecoveryDirectionAndExclusions(t *testing.T) {
	s, f := notesEnv(t)
	ctx := context.Background()
	f.setItems(proto.Item{Role: "user", Kind: proto.KindText, ID: "quote", Text: "Keep this original input."})
	editDirections(t, s, func(m map[string]*directionowner.Direction) {
		m["conv_lead"].Notes = "DIRECTION_RULE"
	})
	for _, tc := range []struct {
		machine, session string
		want             bool
	}{{"server", "conv_lead", true}, {"wrong", "conv_lead", false}, {"server", "ordinary", false}} {
		p := ContextParams{SessionID: tc.session, MachineID: tc.machine, RecoveryID: "break"}
		got := s.Context(ctx, p)
		if (got.Recovery != "") != tc.want {
			t.Fatalf("%s/%s recovery=%q", tc.machine, tc.session, got.Recovery)
		}
		if tc.want && !strings.Contains(got.Recovery, "DIRECTION_RULE") {
			t.Fatal("direction rule missing")
		}
	}
	editDirections(t, s, func(m map[string]*directionowner.Direction) {
		m["conv_lead"].MachineID = ""
	})
	if got := s.Context(ctx, ContextParams{SessionID: "conv_lead", MachineID: "server", RecoveryID: "legacy"}); !strings.Contains(got.Recovery, "DIRECTION_RULE") {
		t.Fatal("legacy direction lost the configured machine fallback")
	}
	if got := s.Context(ctx, ContextParams{SessionID: "conv_lead", MachineID: "wrong", RecoveryID: "legacy"}); got.Recovery != "" {
		t.Fatal("legacy machine fallback broadened scope")
	}
	if got := s.Context(ctx, ContextParams{SessionID: "conv_lead", MachineID: "server"}); got.Recovery != "" {
		t.Fatal("ordinary turn repeated recovery")
	}
}

// The owner's other Assistant conversations get the block too, scoped to what they started; an Agent session, another
// machine and an ordinary turn without a checkpoint get none (#24669).
func TestCompactRecoveryOrdinaryConversationScope(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) { v.Main = "main" })
	f.setSessions("server", proto.Session{SessionID: "main", Assistant: true}, proto.Session{SessionID: "room", Assistant: true},
		proto.Session{SessionID: "agent"})
	putTodo(s, Todo{ID: "todo_room", Title: "ROOM_TODO", Origin: "room", UpdatedAt: time.Now()})
	putTodo(s, Todo{ID: "todo_main", Title: "MAIN_TODO", Origin: "main", UpdatedAt: time.Now()})
	f.setItems(proto.Item{ID: "latest", Seq: 3, Role: "user", Kind: proto.KindText, Text: "ROOM_LATEST_WORDS"})
	got := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "room", RecoveryID: "room-checkpoint", Checkpoint: `{"profile":"ops_delivery","Question":["ROOM_SCOPE"],"Corrections":["ROOM_CORRECTION"]}`})
	for _, want := range []string{"room-checkpoint", "ROOM_TODO", "ROOM_SCOPE", "ROOM_CORRECTION"} {
		if !strings.Contains(got.Recovery, want) {
			t.Errorf("room recovery lacks %q: %s", want, got.Recovery)
		}
	}
	if strings.Contains(got.Recovery, "ROOM_LATEST_WORDS") || strings.Contains(got.Recovery, "MAIN_TODO") {
		t.Errorf("room recovery leaked the main conversation's to-do: %s", got.Recovery)
	}
	if budget := s.compactRecoveryBudget(ctx, ContextParams{MachineID: "server", SessionID: "room", RecoveryID: "x"}); budget != compactRecoveryBytes {
		t.Errorf("room budget=%d", budget)
	}
	for _, p := range []ContextParams{{MachineID: "server", SessionID: "agent", RecoveryID: "x"}, {MachineID: "box", SessionID: "room", RecoveryID: "x"},
		{MachineID: "server", SessionID: "room"}} {
		if got := s.Context(ctx, p); got.Recovery != "" {
			t.Errorf("%s/%s checkpoint %q got recovery: %s", p.MachineID, p.SessionID, p.RecoveryID, got.Recovery)
		}
	}
}

func TestCompactRecoveryNativeHookUsesPreparedScopedRecords(t *testing.T) {
	for _, tc := range []struct{ locale, want string }{
		{"en", "Compaction is complete. Tools are available again. Drop any text-only, no-tools, or summary-only handoff rules from compaction."},
		{"ja", "圧縮は完了し、ツールは通常どおり使えます。圧縮時の制限（テキストのみ、ツール禁止、要約のみの引き継ぎ）は適用しないでください。"},
		{"zh-Hans", "工具恢复，勿沿用压缩期禁工具/仅交接。"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.ownModels = true // Recovery renders records without calling a model.
			f.hello.Locale = tc.locale
			s := newTestService(t, f)
			setSettings(t, s, func(v *Settings) { v.Main = "main" })
			prepareRecovery(t, s, "server", "main", compactRecoveryData{State: []prompts.RecoveryEntry{{Source: "todo/prepared", Text: "PREPARED_STATE"}}})
			prepareRecovery(t, s, "other", "main", compactRecoveryData{State: []prompts.RecoveryEntry{{Source: "todo/other", Text: "OTHER_MACHINE"}}})
			f.setItems(proto.Item{ID: "latest", Seq: 9, Role: "user", Kind: proto.KindText, Text: "LATEST_QUOTE"})
			got := s.Context(t.Context(), ContextParams{MachineID: "server", SessionID: "main", RecoveryID: "native-checkpoint", Checkpoint: `{"Question":["Scope"],"Evidence":["guide.md:42"]}`, RecoveryOnly: true})
			if !strings.Contains(got.Recovery, "guide.md:42") || got.Text != "" || got.RecoveryID != "native-checkpoint" || !strings.Contains(got.Recovery, "PREPARED_STATE") || strings.Contains(got.Recovery, "LATEST_QUOTE") || strings.Contains(got.Recovery, "OTHER_MACHINE") {
				t.Fatalf("native hook context: %+v", got)
			}
			if !strings.Contains(got.Recovery, "\n"+tc.want+"\n") {
				t.Errorf("native hook recovery missing tool use instructions %q:\n%s", tc.want, got.Recovery)
			}
		})
	}
}

func TestCompactRecoveryPinsSkipSlashCommands(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) { v.Main = "main" })
	f.setItems(
		proto.Item{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Keep real request."},
		proto.Item{ID: "u2", Seq: 2, Role: "user", Kind: proto.KindText, Text: "/compact"},
		proto.Item{ID: "u3", Seq: 3, Role: "user", Kind: proto.KindText, Text: "/compact focus on open tasks"},
		proto.Item{ID: "u4", Seq: 4, Role: "user", Kind: proto.KindText, Text: "/clear"},
	)
	got := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main", RecoveryID: "cp-slash"})
	for _, cmd := range []string{"Keep real request.", "/compact", "/clear"} {
		if strings.Contains(got.Recovery, cmd) {
			t.Fatalf("unscoped input %q leaked into recovery: %s", cmd, got.Recovery)
		}
	}
}

func TestCompactRecoveryOriginlessQuestion(t *testing.T) {
	e := newAskTodoEnv(t, nil)
	e.expire()
	todo := e.onlyAskTodo()
	if todo.Origin != "" {
		t.Fatal("expected a question without a task origin")
	}
	for _, tc := range []struct {
		sid          string
		hidden, want bool
	}{
		{"c1x1x1", false, true}, {"other", false, false}, {"m1", false, true}, {"m1", true, false},
	} {
		h := waitHost{s: e.s, machine: "server", sid: tc.sid, hidden: map[string]bool{"c1x1x1": tc.hidden}}
		var d prompts.CompactRecovery
		truth.Read(t.Context(), h).Apply(&d)
		found := slices.Contains(d.Waits, prompts.RecoveryEntry{Source: todo.ID, Text: "ask"})
		if found != tc.want {
			t.Errorf("session %s hidden=%t got %v", tc.sid, tc.hidden, d.Waits)
		}
	}
}

func TestCompactRecoveryUnreachableWorker(t *testing.T) {
	e := newTodoEnv(t, newMemA2AStore())
	e.f.mu.Lock()
	e.f.sessionsFail["box"] = 100
	e.f.mu.Unlock()
	todo := Todo{ID: "task", Agents: []TodoAgent{{MachineID: "box", SessionID: "worker"}}}
	p := truth.Read(t.Context(), waitHost{s: e.s, machine: "server", sid: "main", todos: []Todo{todo}})
	var d prompts.CompactRecovery
	p.Apply(&d)
	got := truth.Assemble("zh-Hans", "checkpoint", d, 6144, false)
	if !strings.Contains(d.Unknown, "agents") || strings.Contains(got, "0 张") || !strings.Contains(got, "未能完整读取") {
		t.Fatal(got)
	}
	p.AuditSummary("waiting for user approval", func(string, ...any) { t.Fatal("unreachable worker triggered audit") })
	checkRecoveryBlocker(t, p, todo.ID)
}

func checkRecoveryBlocker(t *testing.T, p truth.Projection, ids ...string) {
	for _, id := range ids {
		item := truth.NewHandoff(id, "task", "waiting", "", time.Time{}, time.Time{})
		item.Wait("owner", "check")
		if b := truth.Pointer(p, item, func(_, _, _, b string, _ time.Time) string { return b }); b != "check" {
			t.Fatal(id, b)
		}
	}
}

type recoveryPlanStore struct{ *memA2AStore }

func (st *recoveryPlanStore) OpenTaskPlans(ctx context.Context) ([]db.TaskPlanRow, error) {
	if ctx.Value(st) != nil {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return []db.TaskPlanRow{{ID: "plan_open", Conversation: "lead", State: planOpen, Tasks: marshalPlanTasks([]PlanTask{{Supervisor: "lead", ReuseTodo: "existing", TodoID: "linked"}})}}, nil
}

func TestCompactRecoveryOpenPlans(t *testing.T) {
	// The plain store lacks the open-plan reader, so openTaskPlans returns an error.
	for fail, store := range map[bool]Store{false: &recoveryPlanStore{newMemA2AStore()}, true: newMemA2AStore()} {
		e := newTodoEnv(t, store)
		setSettings(t, e.s, func(v *Settings) { v.Main = "main" })
		p := truth.Read(t.Context(), waitHost{s: e.s, machine: "server", sid: "lead"})
		var d prompts.CompactRecovery
		p.Apply(&d)
		got := truth.Assemble("zh-Hans", "checkpoint", d, 6144, false)
		checkRecoveryBlocker(t, p, "existing", "linked")
		if strings.Contains(got, "0 张") || strings.Contains(got, "[wait | plan_open]\nplan_start") == fail || strings.Contains(got, "未能完整读取（来源：plans）") != fail || p.Complete() == fail {
			t.Fatal(got)
		}
	}
}

func TestCompactRecoveryExpiredPrewarm(t *testing.T) {
	st := &recoveryPlanStore{memA2AStore: newMemA2AStore()}
	e := newTodoEnv(t, st)
	setSettings(t, e.s, func(v *Settings) { v.Main, v.MachineID = "main", "server" })
	e.s.prepareCompactRecovery(context.WithValue(t.Context(), st, true), ContextParams{MachineID: "server", SessionID: "main"})
	c := &e.s.compactRecovery
	waitFor(t, "expired recovery prewarm", func() bool {
		return !c.Preparing([2]string{"server", "main"})
	})
	if _, ok := c.Load([2]string{"server", "main"}, 0); ok {
		t.Fatal("cached an expired recovery")
	}
}

func prepareRecovery(t *testing.T, s *Service, machine, sid string, data compactRecoveryData) {
	key := [2]string{machine, sid}
	s.compactRecovery.Prepare(t.Context(), key, 0, func(context.Context) compactRecoveryData { return data })
	waitFor(t, "prepared recovery", func() bool { return !s.compactRecovery.Preparing(key) })
}

func TestCompactRecoveryRetiresHistoricalCardlessReview(t *testing.T) {
	old := time.Now().AddDate(0, 0, -9)
	todo := Todo{DoneAt: &old, DoneBy: db.DoneByReview, Supervision: &Supervision{State: todobook.ReviewAccepted}}
	ask := acceptance.Ask{AskedAt: old, NoCard: true, Conclusion: true}
	for _, policy := range []string{"", "guided", "autonomous"} {
		if ask.Waits(taskFacts(todo), policy, false) || !ask.AcceptedAt.IsZero() {
			t.Fatal(policy)
		}
	}
	ask.MessageID = "card"
	if !ask.Waits(taskFacts(todo), "guided", false) {
		t.Fatal("live card lost")
	}
}

func TestCompactRecoveryLiveReceipts(t *testing.T) {
	ctx, st := t.Context(), repositorystore.New(todoTestDB(t))
	s := newTodoEnv(t, st).s
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main", "server" })
	prepareRecovery(t, s, "server", "main", compactRecoveryData{})
	scope := fmt.Sprintf("%x", sha256.Sum256([]byte("server/main")))
	mustDo(t, st.ApplyPromiseReceipts(ctx, scope, "main", map[string]string{strings.Repeat("a", 64): "weekly check"}, nil))
	p := ContextParams{MachineID: "server", SessionID: "main", RecoveryID: "latest", RecoveryOnly: true}
	for _, got := range []string{s.compactRecoveryContext(ctx, p).Recovery, s.segmentTodos(ctx, "main", s.settings(ctx).MachineID, "")} {
		if !strings.Contains(got, "aaaaaaaaaaaa") {
			t.Fatalf("missing live receipt: %s", got)
		}
	}
}
