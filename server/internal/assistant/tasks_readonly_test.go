//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestReadonlyTaskPlanLaunchPermissions(t *testing.T) {
	for _, permission := range []string{"", "default", "plan", "acceptEdits", "bypassPermissions"} {
		name := permission
		if name == "" {
			name = "omitted"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := readonlyTaskService(t)
				if _, err := s.toolTaskPlan(context.Background(), "readonly-chat", readonlyTaskArgs(t, readonlyTestTask(permission))); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				p := readonlyFeedPlan(t, s, "readonly-chat")
				if p.State != planStarted || p.Tasks[0].Permission != "bypassPermissions" || !p.Tasks[0].Readonly {
					t.Fatalf("saved read-only plan = %+v", p)
				}
				f.mu.Lock()
				defer f.mu.Unlock()
				if len(f.starts) != 1 || f.starts[0]["permission_mode"] != "bypassPermissions" || f.starts[0]["enforce_readonly"] != true {
					t.Fatalf("read-only launch = %v", f.starts)
				}
				prompt, _ := f.starts[0]["prompt"].(string)
				if strings.Count(prompt, "本任务只读：不改项目文件、不提交、不对外写入") != 1 {
					t.Fatalf("read-only prompt = %q", prompt)
				}
				if todo := onlyTodo(s); len(todo.Agents) != 1 {
					t.Fatalf("task did not finish dispatch: %+v", todo)
				}
			})
		})
	}
}

func TestReadonlyTaskClaudeAliasLaunchPermissions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := readonlyTaskService(t)
		f.launcherList = []proto.Launcher{{Name: "cc-grok", Agent: "claude"}}
		task := readonlyTestTask("plan")
		task.Launcher = "cc-grok"
		if _, err := s.toolTaskPlan(context.Background(), "readonly-chat", readonlyTaskArgs(t, task)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if p := readonlyFeedPlan(t, s, "readonly-chat"); p.Tasks[0].Permission != "bypassPermissions" {
			t.Fatalf("saved aliased Claude plan = %+v", p)
		}
		if len(f.starts) != 1 || f.starts[0]["permission_mode"] != "bypassPermissions" {
			t.Fatalf("aliased Claude launch = %v", f.starts)
		}
	})
}

// Waiting cards and their edits must carry the same restriction as automatic starts.
func TestReadonlyTaskWaitingPlanEdits(t *testing.T) {
	for _, health := range []bool{false, true} {
		name := "mixed"
		if health {
			name = "health"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := readonlyTaskService(t)
				conversation := "readonly-chat"
				tasks := []PlanTask{readonlyTestTask("bypassPermissions")}
				if health {
					f.hello.Assistant.MachineID, f.hello.Assistant.Machines = "box", []string{"box"}
					setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main", "box" })
					f.setSessions("box", proto.Session{SessionID: conversation, Space: SpaceHealth})
				} else {
					edit := readonlyTestTask("bypassPermissions")
					edit.Title, edit.Prompt, edit.Readonly = "Fix login", "Fix the login flow and add tests.", false
					tasks = append(tasks, edit)
				}
				if _, err := s.toolTaskPlan(context.Background(), conversation, readonlyTaskArgs(t, tasks...)); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				p := readonlyFeedPlan(t, s, conversation)
				if p.State != planOpen || p.Tasks[0].Permission != "bypassPermissions" || len(f.starts) != 0 {
					t.Fatalf("waiting plan = %+v, starts = %v", p, f.starts)
				}
				p, err := s.startPlan(context.Background(), p.ID, []PlanTask{{Permission: "acceptEdits"}}, false)
				if err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				p = readonlyFeedPlan(t, s, conversation)
				if p.State != planStarted || p.Tasks[0].Permission != "bypassPermissions" {
					t.Fatalf("edited plan = %+v", p)
				}
				if len(f.starts) != len(tasks) {
					t.Fatalf("starts = %v", f.starts)
				}
				for _, start := range f.starts {
					if start["permission_mode"] != "bypassPermissions" {
						t.Fatalf("start = %v, want Claude bypass", start)
					}
				}
			})
		})
	}
}

func TestReadonlyTaskLegacyStartAndRetry(t *testing.T) {
	for _, retry := range []bool{false, true} {
		name := "start"
		if retry {
			name = "retry"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := readonlyTaskService(t)
				ctx := context.Background()
				p := &TaskPlan{ID: "plan_legacy", Conversation: "readonly-chat", State: planOpen,
					Tasks: []PlanTask{readonlyTestTask("bypassPermissions")}}
				if retry {
					todo, err := s.createTodo(ctx, p.Tasks[0].Title, p.Tasks[0].Prompt, p.Conversation, p.ID)
					if err != nil {
						t.Fatal(err)
					}
					if err := s.failTodo(ctx, todo.ID, "Start failed"); err != nil {
						t.Fatal(err)
					}
					p.State, p.Tasks[0].TodoID = planStarted, todo.ID
				}
				if err := s.savePlan(ctx, p); err != nil {
					t.Fatal(err)
				}
				if retry {
					if _, err := s.retryTask(ctx, p.Tasks[0].TodoID); err != nil {
						t.Fatal(err)
					}
				} else if _, err := s.startPlan(ctx, p.ID, nil, false); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				saved, err := s.loadPlan(ctx, p.ID)
				if err != nil || saved.Tasks[0].Permission != "bypassPermissions" {
					t.Fatalf("legacy plan = %+v, error = %v", saved, err)
				}
				if len(f.starts) != 1 || f.starts[0]["permission_mode"] != "bypassPermissions" || len(onlyTodo(s).Agents) != 1 {
					t.Fatalf("legacy launch = %v, todo = %+v", f.starts, onlyTodo(s))
				}
				prompt, _ := f.starts[0]["prompt"].(string)
				if strings.Count(prompt, "本任务只读：不改项目文件、不提交、不对外写入") != 1 {
					t.Fatalf("legacy read-only prompt = %q", prompt)
				}
			})
		})
	}
}

func TestReadonlyTaskDispatchBoundary(t *testing.T) {
	for _, readonly := range []bool{false, true} {
		for _, permission := range []string{"", "default", "plan", "acceptEdits", "bypassPermissions"} {
			s, f := readonlyTaskService(t)
			task := readonlyTestTask(permission)
			task.Readonly = readonly
			if _, _, err := s.startTaskAgent(context.Background(), &task, true); err != nil {
				t.Fatal(err)
			}
			got, _ := f.starts[0]["permission_mode"].(string)
			if got != "bypassPermissions" || task.Permission != "bypassPermissions" {
				t.Fatalf("readonly=%v permission=%q: launch=%v task=%+v", readonly, permission, f.starts, task)
			}
		}
	}
}

func TestReadonlyTaskResolveStartFailureDoesNotSavePlan(t *testing.T) {
	ctx := context.Background()
	database := managerDB(t)
	var err error
	s, f := newTaskServiceOn(t, database)
	f.launcherList = []proto.Launcher{{Name: "claude", Agent: "claude"}}
	if err := s.models().PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{
		Name: "direct", Kind: "api", API: "responses", BaseURL: "https://api.example.com", Model: "m",
	}}}); err != nil {
		t.Fatal(err)
	}
	setModel(t, s, "agent.new", ModelBinding{Provider: "launcher.direct"})
	_, err = s.toolTaskPlan(ctx, "readonly-chat", readonlyTaskArgs(t, readonlyTestTask("")))
	resolutionError := i18n.T(s.lang(ctx), "assistant-models.err_api_as_launcher")
	if err == nil || !strings.Contains(err.Error(), resolutionError) {
		t.Fatalf("planning error = %v, want the launcher/model resolution failure", err)
	}
	if len(f.starts) != 0 {
		t.Fatalf("a failed resolution started agents: %v", f.starts)
	}
	rows, readErr := database.TaskPlans(ctx, "readonly-chat")
	if readErr != nil || len(rows) != 0 {
		t.Fatalf("a failed resolution saved a plan: %v, error = %v", rows, readErr)
	}
}

func TestReadonlyCodexTaskKeepsPlanSandbox(t *testing.T) {
	s, f := readonlyTaskService(t)
	f.launcherList = []proto.Launcher{{Name: "codex", Agent: "codex"}}
	task := readonlyTestTask("bypassPermissions")
	task.Launcher = "codex"
	if _, _, err := s.startTaskAgent(context.Background(), &task, true); err != nil {
		t.Fatal(err)
	}
	if got := f.starts[0]["permission_mode"]; got != "plan" || task.Permission != "plan" {
		t.Fatalf("Codex read-only launch = %v, task = %+v", f.starts, task)
	}
}

func TestReadonlyTaskUnsupportedLauncherReportsFailure(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := readonlyTaskService(t)
				f.hello.Locale = string(lang)
				f.failStart = &rpc.Error{Code: "readonly_unsupported", Message: "Node cannot enforce read-only mode"}
				ctx := context.Background()
				if _, err := s.toolTaskPlan(ctx, "readonly-chat", readonlyTaskArgs(t, readonlyTestTask(""))); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				p := readonlyFeedPlan(t, s, "readonly-chat")
				if task := p.Tasks[0]; task.ErrorCode != "readonly_unsupported" || task.Permission != "bypassPermissions" {
					t.Fatalf("unsupported task = %+v", task)
				}
				if todo := onlyTodo(s); todo.DoneAt == nil || len(todo.Agents) != 0 ||
					todo.StartError != i18n.T(lang, "rpc-errors.readonly_unsupported") {
					t.Fatalf("refusal was not localized or finished: %+v", todo)
				}
				if len(f.starts) != 1 || f.agents != 0 || len(f.checked) != 0 {
					t.Fatalf("refusal retried or probed the launcher: starts=%v agents=%d checks=%v", f.starts, f.agents, f.checked)
				}
				if health, ok := s.models().LauncherHealth(ctx, "box", "claude"); ok {
					t.Fatalf("unsupported mode poisoned launcher health: %+v", health)
				}
			})
		})
	}
}

func TestReadonlyTaskPlanPersistsAcrossRestart(t *testing.T) {
	ctx := context.Background()
	database := managerDB(t)
	s, _ := newTaskServiceOn(t, database)
	read := readonlyTestTask("bypassPermissions")
	edit := readonlyTestTask("bypassPermissions")
	edit.Readonly = false
	if _, err := s.toolTaskPlan(ctx, "readonly-chat", readonlyTaskArgs(t, read, edit)); err != nil {
		t.Fatal(err)
	}
	p := readonlyFeedPlan(t, s, "readonly-chat")
	restarted, _ := newTaskServiceOn(t, database)
	saved, err := restarted.loadPlan(ctx, p.ID)
	if err != nil || saved.State != planOpen || saved.Tasks[0].Permission != "bypassPermissions" || saved.Tasks[1].Permission != "bypassPermissions" {
		t.Fatalf("persisted plan = %+v, error = %v", saved, err)
	}
}

func TestReadonlyTaskExitPlanModeDoesNotAskUser(t *testing.T) {
	for _, reuse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reuse=%v", reuse), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := readonlyTaskService(t)
				f.hello.Locale = "en"
				task := readonlyTestTask("")
				if reuse {
					todo, err := s.createTodo(context.Background(), "Inspect", "", "readonly-chat", "")
					if err != nil {
						t.Fatal(err)
					}
					task.ReuseTodo = todo.ID
				}
				if _, err := s.toolTaskPlan(context.Background(), "readonly-chat", readonlyTaskArgs(t, task)); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				todo := onlyTodo(s)
				if len(todo.Agents) != 1 {
					t.Fatalf("task not dispatched: %+v", todo)
				}
				if reuse && (todo.ID != task.ReuseTodo || todo.PlanID != "") {
					t.Fatalf("expected the original reused to-do, got %+v", todo)
				}
				agent := todo.Agents[0]
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				for _, resumable := range []bool{false, true} {
					r, err := s.nodeInteraction(ctx, proto.Interaction{ID: "readonly-exit", MachineID: agent.MachineID,
						SessionID: agent.SessionID, Kind: proto.IxPlan, ToolName: "ExitPlanMode", Plan: "Inspection complete.", Resumable: resumable})
					if err != nil {
						t.Fatal(err)
					}
					if r.Approve == nil || *r.Approve || r.Dismiss || r.Mode != "" || !strings.Contains(r.Feedback, "read-only") {
						t.Fatalf("read-only plan exit must be denied with completion guidance, got %+v", r)
					}
				}
				if cards := s.workCards(); len(cards) != 0 {
					t.Fatalf("pending cards: %+v", cards)
				}
				f.mu.Lock()
				defer f.mu.Unlock()
				for _, event := range f.told {
					if event.event == assistantwire.EventFleetInteraction {
						t.Fatal("read-only completion created a user approval card")
					}
				}
			})
		})
	}
}

func TestReadonlyPlanExitDoesNotSuppressOtherApprovals(t *testing.T) {
	for _, tc := range []struct {
		name                string
		readonly            bool
		machine, kind, tool string
	}{
		{"writable plan", false, "box", proto.IxPlan, "ExitPlanMode"},
		{"other machine", true, "other", proto.IxPlan, "ExitPlanMode"},
		{"tool permission", true, "box", proto.IxPermission, "Bash"},
		{"other plan tool", true, "box", proto.IxPlan, "OtherPlanTool"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, _ := readonlyTaskService(t)
				task := readonlyTestTask("bypassPermissions")
				task.Readonly = tc.readonly
				if _, err := s.toolTaskPlan(context.Background(), "readonly-chat", readonlyTaskArgs(t, task)); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if !tc.readonly {
					plan := readonlyFeedPlan(t, s, "readonly-chat")
					if _, err := s.startPlan(context.Background(), plan.ID, nil, false); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
				}
				todo := onlyTodo(s)
				if len(todo.Agents) != 1 {
					t.Fatalf("task not dispatched: %+v", todo)
				}
				ix := proto.Interaction{ID: "approval", MachineID: tc.machine, SessionID: todo.Agents[0].SessionID,
					Kind: tc.kind, OutwardWrite: tc.kind == proto.IxPermission, ToolName: tc.tool}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				done := make(chan proto.Resolution, 1)
				go func() { r, _ := s.nodeInteraction(ctx, ix); done <- r }()
				synctest.Wait()
				select {
				case r := <-done:
					t.Fatalf("approval was suppressed: %+v", r)
				default:
				}
				s.fleet.mu.Lock()
				_, pending := s.fleet.interactions[ix.ID]
				s.fleet.mu.Unlock()
				if !pending {
					t.Fatal("ordinary approval card was not registered")
				}
				approve := true
				answer := proto.Resolution{Approve: &approve}
				if tc.kind == proto.IxPermission {
					answer = proto.Resolution{Allow: &approve}
				}
				if err := s.resolve(ix.ID, answer); err != nil {
					t.Fatal(err)
				}
				r := <-done
				decision := r.Approve
				if tc.kind == proto.IxPermission {
					decision = r.Allow
				}
				if decision == nil || !*decision {
					t.Fatalf("user approval lost: %+v", r)
				}
			})
		})
	}
}

func TestReadonlyTaskExitPlanModeAfterRestart(t *testing.T) {
	ctx := context.Background()
	database := managerDB(t)
	for _, reuse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reuse=%v", reuse), func(t *testing.T) {
			s, _ := newTaskServiceOn(t, database)
			task := readonlyTestTask("")
			conversation := fmt.Sprintf("readonly-restart-%v", reuse)
			if reuse {
				todo, err := s.createTodo(ctx, "Inspect", "", conversation, "")
				if err != nil {
					t.Fatal(err)
				}
				task.ReuseTodo = todo.ID
			}
			if _, err := s.toolTaskPlan(ctx, conversation, readonlyTaskArgs(t, task)); err != nil {
				t.Fatal(err)
			}
			plan := readonlyFeedPlan(t, s, conversation)
			var todo Todo
			waitFor(t, "read-only agent", func() bool {
				saved, err := s.loadPlan(ctx, plan.ID)
				if err != nil || saved.Tasks[0].TodoID == "" {
					return false
				}
				todo, _ = s.todoNow(saved.Tasks[0].TodoID)
				return len(todo.Agents) == 1
			})
			if reuse && (todo.ID != task.ReuseTodo || todo.PlanID != "") {
				t.Fatalf("expected the original reused to-do, got %+v", todo)
			}
			restarted, f := newTaskServiceOn(t, database)
			callCtx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			r, err := restarted.nodeInteraction(callCtx, proto.Interaction{ID: "restart-exit", MachineID: todo.Agents[0].MachineID,
				SessionID: todo.Agents[0].SessionID, Kind: proto.IxPlan, ToolName: "ExitPlanMode", Resumable: true})
			if err != nil || r.Approve == nil || *r.Approve || r.Dismiss || r.Mode != "" {
				t.Fatalf("persisted read-only plan exit = %+v, error = %v", r, err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, event := range f.told {
				if event.event == assistantwire.EventFleetInteraction {
					t.Fatal("restart created an approval card")
				}
			}
		})
	}
}

// A topic can outlive several plans; only its current task may control plan approval.
func TestReusedWritableTaskExitPlanModeKeepsApproval(t *testing.T) {
	testReusedWritableTaskKeepsApproval(t, false)
}

func TestReusedWritableTaskReportKeepsApproval(t *testing.T) {
	testReusedWritableTaskKeepsApproval(t, true)
}

func testReusedWritableTaskKeepsApproval(t *testing.T, report bool) {
	for _, backend := range []string{"memory", "database", "restart"} {
		for _, retired := range []string{"released", "dismissed"} {
			t.Run(backend+"/"+retired, func(t *testing.T) {
				ctx := context.Background()
				var store Store
				if backend != "memory" {
					store = taskRecoveryDatabase(t)
				}
				s, f := newTaskServiceOn(t, store)
				f.ownModels = true
				f.hello.Locale = "en"
				setSettings(t, s, func(v *Settings) { v.Main = "reuse-chat" })
				e := &todoEnv{t: t, s: s, f: f}
				todo, err := s.createTodo(ctx, "Inspect and then fix", "", "reuse-chat", "")
				if err != nil {
					t.Fatal(err)
				}
				task := readonlyTestTask("")
				task.ReuseTodo = todo.ID
				if _, err := s.toolTaskPlan(ctx, "reuse-chat", readonlyTaskArgs(t, task)); err != nil {
					t.Fatal(err)
				}
				oldPlan := readonlyFeedPlan(t, s, "reuse-chat")
				waitFor(t, "readonly task dispatch", func() bool {
					cur, _ := s.todoNow(todo.ID)
					s.tasks.mu.Lock()
					defer s.tasks.mu.Unlock()
					return len(cur.Agents) == 1 && !s.tasks.reusing[todo.ID]
				})
				cur, _ := s.todoNow(todo.ID)
				oldAgent := cur.Agents[0]
				if retired == "dismissed" {
					e.must("DELETE", "/api/v1/todos/"+todo.ID+"/agents/"+oldAgent.MachineID+"/"+oldAgent.SessionID, "")
				} else {
					other := e.create("Another task")
					f.listSession(oldAgent.MachineID, oldAgent.SessionID)
					e.must("PUT", "/api/v1/todos/"+other.ID+"/agents/"+oldAgent.MachineID+"/"+oldAgent.SessionID, "")
				}
				task.Readonly, task.Permission, task.Continues, task.ContinuesWhy = false, "bypassPermissions", todo.ID, "The inspection is done; fix what it found."
				result, err := s.toolTaskPlan(ctx, "reuse-chat", readonlyTaskArgs(t, task))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.startPlan(ownerStart(ctx), planIDRe.FindString(result), nil, false); err != nil {
					t.Fatal(err)
				}
				var agent TodoAgent
				waitFor(t, "writable task dispatch", func() bool {
					cur, _ := s.todoNow(todo.ID)
					for _, a := range cur.Agents {
						if a.active() && a.SessionID != oldAgent.SessionID {
							agent = a
							return true
						}
					}
					return false
				})
				cur, _ = s.todoNow(todo.ID)
				if cur.PlanID != "" {
					t.Fatalf("expected a reused topic to-do without PlanID, got %+v", cur)
				}
				if _, err := s.loadPlan(ctx, oldPlan.ID); err != nil {
					t.Fatalf("historical plan was lost: %v", err)
				}
				if backend == "restart" {
					s, f = newTaskServiceOn(t, store)
					f.hello.Locale = "en"
					setSettings(t, s, func(v *Settings) { v.Main = "reuse-chat" })
				}
				callCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				ix := proto.Interaction{ID: "reused-writable-exit", MachineID: agent.MachineID,
					SessionID: agent.SessionID, Kind: proto.IxPlan, ToolName: "ExitPlanMode", Resumable: true}
				if report {
					ix.Kind, ix.ToolName = proto.IxPermission, "mcp__persona__report_to_supervisor"
				}
				done := make(chan proto.Resolution, 1)
				go func() {
					r, err := s.nodeInteraction(callCtx, ix)
					if err != nil {
						t.Error(err)
					}
					done <- r
				}()
				waitFor(t, "writable plan approval card", func() bool {
					select {
					case r := <-done:
						t.Fatalf("writable reused session was auto-resolved: %+v", r)
					default:
					}
					s.fleet.mu.Lock()
					defer s.fleet.mu.Unlock()
					return s.fleet.interactions[ix.ID] != nil
				})
				approve := true
				resolution := proto.Resolution{Approve: &approve}
				if report {
					resolution = proto.Resolution{Allow: &approve}
				}
				if err := s.resolve(ix.ID, resolution); err != nil {
					t.Fatal(err)
				}
				r := <-done
				got, _ := json.Marshal(r)
				want, _ := json.Marshal(resolution)
				if string(got) != string(want) {
					t.Fatalf("writable user approval was lost: %+v", r)
				}
				e.s = s
				e.must("DELETE", "/api/v1/todos/"+todo.ID+"/agents/"+agent.MachineID+"/"+agent.SessionID, "")
				task.Readonly = true
				if _, err := s.toolTaskPlan(ctx, "reuse-chat", readonlyTaskArgs(t, task)); err != nil {
					t.Fatal(err)
				}
				writableSession := agent.SessionID
				waitFor(t, "new readonly task dispatch", func() bool {
					cur, _ := s.todoNow(todo.ID)
					for _, a := range cur.Agents {
						if a.active() && a.SessionID != writableSession {
							agent = a
							return true
						}
					}
					return false
				})
				if backend == "restart" {
					s, f = newTaskServiceOn(t, store)
					f.hello.Locale = "en"
					setSettings(t, s, func(v *Settings) { v.Main = "reuse-chat" })
				}
				denyCtx, stop := context.WithTimeout(ctx, time.Second)
				defer stop()
				ix.ID, ix.MachineID, ix.SessionID = "reused-readonly-exit", agent.MachineID, agent.SessionID
				r, err = s.nodeInteraction(denyCtx, ix)
				if report {
					raw, _ := json.Marshal(r)
					if err != nil || string(raw) != `{"allow":true}` {
						t.Fatalf("current readonly report was not allowed once: %s, error = %v", raw, err)
					}
				} else if err != nil || r.Approve == nil || *r.Approve || !strings.Contains(r.Feedback, "read-only") || r.Mode != "" {
					t.Fatalf("current readonly task lost its restriction: %+v, error = %v", r, err)
				}
				if cards := s.workCards(); len(cards) != 0 {
					t.Fatalf("current readonly task created approval cards: %+v", cards)
				}
			})
		}
	}
}

// A read-only task for pi or agy is refused when it is planned, naming the launchers on that computer that take
// a read-only task: nothing is saved or started, and no other launcher is put in its place (#8316).
func TestReadonlyTaskPlanRefusesLaunchersWithoutReadonly(t *testing.T) {
	for _, launcher := range []string{"pi", "agy"} {
		t.Run(launcher, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := readonlyTaskService(t)
				f.hello.Locale = string(i18n.En)
				f.launcherList = readonlyEngineLaunchers()
				ctx := context.Background()
				task := readonlyTestTask("")
				task.Launcher = launcher
				_, err := s.toolTaskPlan(ctx, "readonly-chat", readonlyTaskArgs(t, task))
				var re *rpc.Error
				if !errors.As(err, &re) || re.Code != "readonly_unsupported" {
					t.Fatalf("read-only %s plan: error = %v, want readonly_unsupported", launcher, err)
				}
				if !strings.HasPrefix(err.Error(), "task 1: "+launcher+" on box ") || !strings.Contains(err.Error(), "readonly false") ||
					!strings.HasSuffix(err.Error(), "launchers: claude, codex, cursor") {
					t.Fatalf("refusal does not name the launcher, the way out and the read-only launchers: %v", err)
				}
				var data map[string]string
				if json.Unmarshal(re.Data, &data) != nil || data["launcher"] != launcher || data["launchers"] != "claude, codex, cursor" ||
					data["delivered"] != "none" {
					t.Fatalf("refusal data = %s", re.Data)
				}
				synctest.Wait()
				if _, plans, err := s.feed(ctx, "readonly-chat", time.Time{}); err != nil || len(plans) != 0 {
					t.Fatalf("a refused plan was saved: %v, error = %v", plans, err)
				}
				f.mu.Lock()
				defer f.mu.Unlock()
				if len(f.starts) != 0 {
					t.Fatalf("a refused read-only task started: %v", f.starts)
				}
			})
		})
	}
}

func TestReadonlyTaskPlanStartsClaudeAndCodex(t *testing.T) {
	for _, tc := range []struct{ launcher, mode string }{{"claude", "bypassPermissions"}, {"codex", "plan"}, {"cursor", "plan"}} {
		checkEnginePlan(t, tc.launcher, true, "", tc.mode)
	}
}

func TestWritableTaskPlanStartsEveryEngine(t *testing.T) {
	for _, launcher := range []string{"claude", "codex", "pi", "cursor", "agy"} {
		checkEnginePlan(t, launcher, false, "", "")
	}
	checkEnginePlan(t, "claude", false, "workspace", "acceptEdits")
}

func checkEnginePlan(t *testing.T, launcher string, readonly bool, capability, want string) {
	t.Run(launcher+capability, func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, f := readonlyTaskService(t)
			f.launcherList = readonlyEngineLaunchers()
			task := readonlyTestTask("")
			task.Launcher, task.Readonly, task.Capability = launcher, readonly, capability
			chat := "writable-chat"
			if readonly {
				chat = "readonly-chat"
			}
			if _, err := s.toolTaskPlan(t.Context(), chat, readonlyTaskArgs(t, task)); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			p := readonlyFeedPlan(t, s, chat)
			if got := p.Tasks[0]; got.Launcher != launcher || want != "" && got.Permission != want || readonly && p.State != planStarted || !readonly && p.State != planOpen {
				t.Fatalf("unexpected plan: %+v", p)
			}
			if !readonly {
				if _, err := s.startPlan(t.Context(), p.ID, nil, false); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
			}
			if got := readonlyFeedPlan(t, s, chat).Tasks[0]; got.Error != "" || got.ErrorCode != "" {
				t.Fatalf("start failed: %+v", got)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.starts) != 1 || f.starts[0]["launcher"] != launcher || want != "" && f.starts[0]["permission_mode"] != want {
				t.Fatalf("unexpected launch: %v", f.starts)
			}
		})
	})
}

// A read-only task that reaches its start on one of them (a plan saved before #8316, a card edited to one) is refused
// the same way before the node is asked: the task fails with readonly_unsupported and the node gets no start.
func TestReadonlyTaskStartRefusesLaunchersWithoutReadonly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := readonlyTaskService(t)
		f.hello.Locale = string(i18n.En)
		f.launcherList = readonlyEngineLaunchers()
		ctx := context.Background()
		p := &TaskPlan{ID: "plan_card_pi", Conversation: "readonly-chat", State: planOpen, Tasks: []PlanTask{readonlyTestTask("plan")}}
		if err := s.savePlan(ctx, p); err != nil {
			t.Fatal(err)
		}
		if _, err := s.startPlan(ctx, p.ID, []PlanTask{{Launcher: "pi"}}, false); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		saved, err := s.loadPlan(ctx, p.ID)
		if err != nil || saved.Tasks[0].ErrorCode != "readonly_unsupported" || !strings.HasSuffix(saved.Tasks[0].Error, "launchers: claude, codex, cursor") {
			t.Fatalf("read-only pi start = %+v, error = %v", saved, err)
		}
		if todo := onlyTodo(s); todo.DoneAt == nil || todo.StartError != i18n.T(i18n.En, "rpc-errors.readonly_unsupported") {
			t.Fatalf("refused start did not fail its task: %+v", todo)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.starts) != 0 {
			t.Fatalf("the node was asked to start a read-only pi: %v", f.starts)
		}
	})
}

// A launcher whose agent the computer's list does not say is not refused on a guess: the start goes to the node, whose
// readonly_unsupported stays the last guard (TestReadonlyTaskUnsupportedLauncherReportsFailure).
func TestReadonlyTaskPlanUnknownLauncherGoesToNode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := readonlyTaskService(t)
		f.launcherList = nil // the list can't be read
		task := readonlyTestTask("")
		task.Launcher = "pi"
		if _, err := s.toolTaskPlan(context.Background(), "readonly-chat", readonlyTaskArgs(t, task)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.starts) != 1 || f.starts[0]["launcher"] != "pi" || f.starts[0]["permission_mode"] != "plan" {
			t.Fatalf("start = %v, want the node asked for a read-only pi", f.starts)
		}
	})
}

// A start an engine runtime runs is the runtime's to refuse (Paseo holds a read-only start to its Claude Code providers,
// caps.readonly): a read-only task on its pi provider is not refused when it is planned, and goes to the engine.
func TestReadonlyTaskPlanOnEngineRuntimeGoesToEngine(t *testing.T) {
	s, f := paseoFitHub(t)
	f.hostLaunchers["pbox"] = append(f.hostLaunchers["pbox"], proto.Launcher{Name: "pi-paseo", Source: "paseo", Agent: "pi"})
	task := readonlyTestTask("")
	task.Machine, task.Cwd, task.Launcher = "pbox", "~/code/app", "pi-paseo"
	if _, err := s.toolTaskPlan(context.Background(), "readonly-chat", readonlyTaskArgs(t, task)); err != nil {
		t.Fatalf("a read-only task on an engine's provider was refused before the engine: %v", err)
	}
	waitFor(t, "read-only start on Paseo", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.starts) == 1 && f.starts[0]["launcher"] == "pi-paseo"
	})
}

// readonlyCompanionService is readonlyTaskService with settings kept, so a tier can resolve to agy.
func readonlyCompanionService(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub()
	f.sessions["box"] = nil
	f.ownModels = true
	s := newServiceOn(t, f, &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}})
	saveTiers(t, s, map[string]models.ModelTier{
		"simple":   {Launcher: "agy"},
		"agy-auto": {Launcher: "agy", PermissionMode: "auto"},
	})
	return s, f
}

func TestReadonlyAgyTaskStartsOnCompanion(t *testing.T) {
	for _, tc := range []struct {
		name      string
		task      func(*PlanTask)
		launchers []proto.Launcher
		prompt    bool // assistant.readonly_mode prompt
		away      bool // the node answers a start naming agy with agy_companion_offline
		refused   bool // readonly_unsupported when planned
		mode      string
	}{
		{name: "agy launcher companion fails closed", task: func(p *PlanTask) { p.Launcher = "agy" }, launchers: companionLaunchers(), refused: true},
		{name: "simple tier companion fails closed", task: func(p *PlanTask) { p.Tier = "simple" }, launchers: companionLaunchers(), refused: true},
		{name: "prompt mode companion still fails closed", task: func(p *PlanTask) { p.Launcher = "agy" }, launchers: companionLaunchers(), prompt: true, refused: true},
		{name: "no companion", task: func(p *PlanTask) { p.Launcher = "agy" }, launchers: paneLaunchers(), refused: true},
		{name: "shell wrapper with companion", task: func(p *PlanTask) { p.Launcher = "agy-wrapper" }, launchers: agyWrapperLaunchers("path"), refused: true},
		{name: "herdr named", task: func(p *PlanTask) { p.Launcher, p.Host = "agy", proto.EngineHerdr }, launchers: companionLaunchers(),
			refused: true},
		{name: "companion went away", task: func(p *PlanTask) { p.Launcher = "agy" }, launchers: companionLaunchers(), away: true,
			refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := readonlyCompanionService(t)
				f.launcherList = tc.launchers
				if tc.prompt {
					setSettings(t, s, func(v *Settings) { v.ReadonlyMode = readonlyPrompt })
				}
				if tc.away {
					f.refuseHost = map[string]error{proto.HostAgy: companionAwayErr}
				}
				task := readonlyTestTask("")
				tc.task(&task)
				_, err := s.toolTaskPlan(context.Background(), "readonly-chat", readonlyTaskArgs(t, task))
				synctest.Wait()
				if tc.refused {
					var re *rpc.Error
					if !errors.As(err, &re) || re.Code != "readonly_unsupported" {
						t.Fatalf("read-only agy plan: %v, want readonly_unsupported", err)
					}
					if hosts := startHosts(f); len(hosts) != 0 {
						t.Fatalf("a refused read-only agy task started: %q", hosts)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				f.mu.Lock()
				starts := append([]map[string]any(nil), f.starts...)
				f.mu.Unlock()
				if len(starts) != 1 || starts[0]["launcher"] != "agy" || starts[0]["host"] != proto.HostAgy ||
					starts[0]["permission_mode"] != tc.mode {
					t.Fatalf("read-only agy start = %v, want one on the companion in %s", starts, tc.mode)
				}
				prompt, _ := starts[0]["prompt"].(string)
				if strings.Count(prompt, prompts.RenderReadonlyTaskConstraint("")) != 1 {
					t.Fatalf("read-only agy prompt missing single read-only constraint: %q", prompt)
				}
				if todo := onlyTodo(s); tc.away != (todo.StartError != "" && todo.DoneAt != nil) {
					t.Fatalf("to-do = %+v (companion away: %v)", todo, tc.away)
				}
			})
		})
	}
}

// Aligning read-only companion agy tasks with Claude must keep Codex read-only tasks in plan (hard sandbox under
// sandbox mode, default under prompt mode), leave writable agy tasks unchanged, and let retryOn target companion agy.
func TestReadonlyAgyKeepsCodexSandboxAndWritableRegression(t *testing.T) {
	t.Run("codex readonly keeps sandbox", func(t *testing.T) {
		for _, tc := range []struct {
			readonlyMode string
			wantPerm     string
		}{
			{readonlySandbox, "plan"},
			{readonlyPrompt, "default"},
		} {
			t.Run(tc.readonlyMode, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s, f := readonlyCompanionService(t)
					f.launcherList = append(companionLaunchers(), proto.Launcher{Name: "codex", Agent: "codex"})
					setSettings(t, s, func(v *Settings) { v.ReadonlyMode = tc.readonlyMode })
					task := readonlyTestTask("")
					task.Launcher = "codex"
					if _, err := s.toolTaskPlan(context.Background(), "readonly-chat", readonlyTaskArgs(t, task)); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					f.mu.Lock()
					starts := append([]map[string]any(nil), f.starts...)
					f.mu.Unlock()
					if len(starts) != 1 || starts[0]["launcher"] != "codex" || starts[0]["permission_mode"] != tc.wantPerm {
						t.Fatalf("codex readonly (%s) start = %v, want permission_mode=%s", tc.readonlyMode, starts, tc.wantPerm)
					}
					prompt, _ := starts[0]["prompt"].(string)
					if strings.Count(prompt, prompts.RenderReadonlyTaskConstraint("")) != 1 {
						t.Fatalf("codex readonly prompt missing single read-only constraint: %q", prompt)
					}
				})
			})
		}
	})

	t.Run("writable agy keeps configured permission without readonly constraint", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFakeHub()
			f.sessions["box"] = nil
			f.ownModels = true
			f.launcherList = companionLaunchers()
			st := &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}
			s := newServiceOn(t, f, st)
			saveTiers(t, s, map[string]models.ModelTier{"agy-edits": {Launcher: "agy", PermissionMode: "acceptEdits"}}) // not auto: its card cannot confirm it
			task := readonlyTestTask("")
			task.Readonly, task.Tier = false, "agy-edits"
			ctx := context.Background()
			if _, err := s.toolTaskPlan(ctx, "writable-chat", readonlyTaskArgs(t, task)); err != nil {
				t.Fatal(err)
			}
			var planID string
			st.planMu.Lock()
			for id := range st.plans {
				planID = id
			}
			st.planMu.Unlock()
			if planID == "" {
				t.Fatal("writable agy plan was not saved")
			}
			if _, err := s.startPlan(ctx, planID, nil, false); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			f.mu.Lock()
			starts := append([]map[string]any(nil), f.starts...)
			f.mu.Unlock()
			if len(starts) != 1 || starts[0]["launcher"] != "agy" || starts[0]["host"] != proto.HostAgy ||
				starts[0]["permission_mode"] != "acceptEdits" {
				t.Fatalf("writable agy start = %v, want companion acceptEdits", starts)
			}
			prompt, _ := starts[0]["prompt"].(string)
			if strings.Contains(prompt, prompts.RenderReadonlyTaskConstraint("")) {
				t.Fatalf("writable agy task unexpectedly received read-only constraint: %q", prompt)
			}
		})
	})

	t.Run("retryOn readonly task onto companion agy", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			host      string
			launchers []proto.Launcher
			refused   bool
		}{
			{
				name: "companion connected", launchers: companionLaunchers(), refused: true,
			},
			{name: "no companion", launchers: paneLaunchers(), refused: true},
			{name: "explicit herdr", host: proto.EngineHerdr, launchers: companionLaunchers(), refused: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, f := readonlyCompanionService(t)
				f.launcherList = tc.launchers
				m := Device{ID: "box", Name: "Box"}
				task := readonlyTestTask("plan")
				task.Launcher, task.Host = "claude", tc.host
				err := s.retryOn(context.Background(), &task, m, retryWith{launcher: "agy"})
				if tc.refused {
					var re *rpc.Error
					if !errors.As(err, &re) || re.Code != "readonly_unsupported" {
						t.Fatalf("retryOn = %v, want readonly_unsupported", err)
					}
					return
				}
				if err != nil {
					t.Fatalf("retryOn companion agy failed: %v", err)
				}
				if task.Launcher != "agy" || task.Permission != "bypassPermissions" {
					t.Fatalf("retried task = %+v, want launcher=agy permission=bypassPermissions", task)
				}
			})
		}
	})
}

// A read-only task_plan naming runtime="cursor" (without channel or launcher) while the default model config
// points to claude/native:claude must resolve to cursor/native:cursor and start in plan mode — never fail with
// a misleading channel_unavailable error.
func TestReadonlyTaskPlanCursorByRuntimeWithDefaultClaudeChannel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := readonlyTaskService(t)
		f.hello.Locale = string(i18n.En)
		f.launcherList = readonlyEngineLaunchers()
		ctx := context.Background()
		raw, err := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title":    "Inspect repository",
				"prompt":   "Read the package layout and summarize it.",
				"machine":  "box",
				"cwd":      "/code/app",
				"runtime":  "cursor",
				"readonly": true,
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.toolTaskPlan(ctx, "readonly-cursor-chat", raw); err != nil {
			t.Fatalf("toolTaskPlan(runtime=cursor, readonly=true) failed: %v", err)
		}
		synctest.Wait()
		p := readonlyFeedPlan(t, s, "readonly-cursor-chat")
		if got := p.Tasks[0]; p.State != planStarted || got.Runtime != "cursor" || got.Permission != "plan" || got.Error != "" {
			t.Fatalf("read-only cursor plan = %+v, want state=started runtime=cursor permission=plan", p)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.starts) != 1 || f.starts[0]["launcher"] != "cursor" || f.starts[0]["permission_mode"] != "plan" {
			t.Fatalf("read-only cursor start = %v, want launcher=cursor permission_mode=plan", f.starts)
		}
	})
}
