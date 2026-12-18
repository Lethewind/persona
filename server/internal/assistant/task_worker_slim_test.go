//go:build !assistant_shard || assistant_task

package assistant

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPromptWorkerSlim(t *testing.T) {
	const repeated = "Explain the regression."
	const distinct = "Include the test result."
	for _, locale := range []struct {
		id, reply, filePointer, fileRequest string
	}{
		{"en", "Reply in English.", "file: <absolute path>", "Export the results as a CSV."},
		{"zh-Hans", "请用简体中文回复。", "file: <绝对路径>", "导出结果为 CSV 文件。"},
		{"ja", "日本語で回答してください。", "file: <絶対パス>", "結果を CSV ファイルで提出してください。"},
	} {
		for _, mode := range []struct {
			name     string
			readonly bool
		}{{"readonly", true}, {"writable", false}} {
			t.Run(locale.id+"/"+mode.name, func(t *testing.T) {
				render := func(slim *bool, fileRequest string) string {
					t.Helper()
					s, f, _ := taskHandoffTestFixture(t, "codex")
					f.hello.Locale = locale.id
					if slim != nil {
						setSettings(t, s, func(v *Settings) { v.PromptWorkerSlim = slim })
					}
					task := PlanTask{Title: "Inspect", Machine: "box", Cwd: "/code/app", Role: "worker", UserRequested: true,
						Readonly: mode.readonly, Prompt: "Investigate the example.\n\n1. " + repeated,
						DoneWhen: []string{repeated, distinct}}
					if !mode.readonly {
						task.Permission = "bypassPermissions"
					}
					if fileRequest != "" {
						task.DoneWhen = append(task.DoneWhen, fileRequest)
					}
					input := struct {
						PlanTask
						WorkMode string `json:"work_mode,omitempty"`
					}{PlanTask: task}
					if task.Readonly {
						input.WorkMode = "research"
					}
					args, err := json.Marshal(map[string]any{"tasks": []any{input}})
					if err != nil {
						t.Fatal(err)
					}
					return taskHandoffTestCall(t, s, f, "task_plan", args)
				}
				language := answerLanguage(locale.id)
				legacy := render(nil, "")
				off := false
				if disabled := render(&off, ""); disabled != legacy {
					t.Fatalf("explicit false differs from the default:\ndefault: %s\nfalse: %s", legacy, disabled)
				}
				assertScopedHandoff(t, legacy)
				fullFileGuide := strings.TrimSpace(prompts.RenderTaskFiles(language))
				if !strings.Contains(legacy, fullFileGuide) || strings.Count(legacy, repeated) != 1 || !strings.Contains(legacy, distinct) {
					t.Fatal("legacy prompt lost its file guide or misrendered the acceptance criteria")
				}
				if strings.Contains(legacy, "delivery_pr") == mode.readonly {
					t.Errorf("legacy %s prompt has incorrect PR delivery guidance", mode.name)
				}
				if mode.readonly {
					assertTerminalOwnTools(t, legacy)
					golden(t, "prompt_worker_legacy.readonly."+locale.id, legacy)
				}

				on := true
				slim := render(&on, "")
				t.Logf("rendered prompt bytes: disabled=%d enabled=%d", len(legacy), len(slim))
				if len(slim)*2 > len(legacy) {
					t.Fatal("expected the slim prompt to be at most half the size of the legacy prompt")
				}
				for _, forbidden := range []string{"hub.json", "/api/v1", fullFileGuide} {
					if strings.Contains(slim, forbidden) {
						t.Errorf("slim prompt contains %q", forbidden)
					}
				}
				for _, required := range []string{locale.reply, locale.filePointer, "report_to_supervisor", "todo_decisions", "wait_state", "/opt/task tools/persona-node", distinct} {
					if !strings.Contains(slim, required) {
						t.Errorf("slim prompt lacks %q", required)
					}
				}
				for _, writable := range []string{"task_spawn", "delivery_pr"} {
					if strings.Contains(slim, writable) == mode.readonly {
						t.Errorf("slim %s prompt has incorrect %s guidance", mode.name, writable)
					}
				}
				if mode.readonly {
					constraint := prompts.RenderReadonlyTaskConstraint(language)
					if !strings.Contains(legacy, constraint) || !strings.Contains(slim, constraint) {
						t.Error("read-only prompt lost the read-only constraint")
					}
				}
				if strings.Count(slim, repeated) != 1 {
					t.Error("slim prompt duplicated or removed the original criterion")
				}
				golden(t, "prompt_worker_slim."+mode.name+"."+locale.id, slim)

				if !mode.readonly {
					file := render(&on, locale.fileRequest)
					if !strings.Contains(file, fullFileGuide) {
						t.Error("explicit file delivery lost the full file guide")
					}
				}
			})
		}
	}
}

func TestPromptWorkerSlimSettings(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			ctx := t.Context()
			f := newFakeHub().withMachine()
			f.hello.Locale = string(lang)
			store := &memStore{}
			s := newServiceOn(t, f, store)
			tool := func(args string) proto.ToolResult {
				return s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: json.RawMessage(args), MachineID: "server", SessionID: "c1"})
			}
			check := func(want bool) {
				t.Helper()
				response, view := permissionSettingsRequest(t, s, http.MethodGet, "/api/v1/assistant", s.managerIdentity(), "full", "")
				if response.Code != http.StatusOK || view.PromptWorkerSlim != want {
					t.Fatalf("profile: status=%d prompt_worker_slim=%t, want %t", response.Code, view.PromptWorkerSlim, want)
				}
				out := tool(`{"action":"get","key":"assistant.prompt_worker_slim"}`)
				if word := map[bool]string{false: "false", true: "true"}[want]; out.IsError || !strings.HasPrefix(out.Content[0].Text, word+" (effective: "+word+",") {
					t.Fatalf("read setting: %+v", out)
				}
			}
			check(false)
			if out := tool(`{"action":"set","key":"assistant.prompt_worker_slim","value":null}`); !out.IsError {
				t.Fatal("accepted null for a boolean setting")
			}
			for _, allow := range []bool{false, true} {
				done := make(chan proto.ToolResult, 1)
				go func() {
					done <- tool(`{"action":"set","key":"assistant.prompt_worker_slim","value":true}`)
				}()
				card, ok := awaitCard(s)
				if !ok {
					t.Fatal("missing settings approval")
				}
				title := i18n.T(lang, "assistant-settings_tool.title_prompt_worker_slim")
				change := i18n.T(lang, "assistant-settings_tool.change_prompt_worker_slim", i18n.Args{
					"before": i18n.T(lang, "assistant-settings_tool.off"), "after": i18n.T(lang, "assistant-settings_tool.on"),
				})
				if !strings.Contains(card.Summary, title) || cardChange(card.Summary) != change {
					t.Fatalf("unexpected approval summary: %q", card.Summary)
				}
				check(false)
				answer, _ := json.Marshal(proto.Resolution{Allow: &allow})
				if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: answer}); err != nil {
					t.Fatal(err)
				}
				select {
				case out := <-done:
					if out.IsError {
						t.Fatalf("settings tool failed: %+v", out)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("settings tool did not return after the approval was answered")
				}
				check(allow)
			}
			if reloaded := newServiceOn(t, f, store); !reloaded.promptWorkerSlimOn(ctx) {
				t.Fatal("approved setting was not persisted")
			}
			response, view := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "full", `{"prompt_worker_slim":false}`)
			if response.Code != http.StatusOK || view.PromptWorkerSlim {
				t.Fatalf("could not disable the setting through the profile: %d %s", response.Code, response.Body)
			}
			check(false)
		})
	}
}

func TestPromptWorkerSlimAgentStart(t *testing.T) {
	for _, mode := range []string{"readonly", "full"} {
		t.Run(mode, func(t *testing.T) {
			render := func(on bool) string {
				t.Helper()
				s, f, _ := taskHandoffTestFixture(t, "codex")
				f.hello.Locale = "en"
				setSettings(t, s, func(v *Settings) { v.PromptWorkerSlim = &on })
				args, _ := json.Marshal(map[string]string{
					"machine": "box", "cwd": "/code/app", "prompt": "Inspect the example.", "capability": mode,
				})
				return taskHandoffTestCall(t, s, f, "agent_start", args)
			}
			legacy := render(false)
			assertScopedHandoff(t, legacy)
			assertTerminalOwnTools(t, legacy)
			if strings.Contains(legacy, "delivery_pr") != (mode == "full") {
				t.Errorf("legacy agent_start capability %s has incorrect PR delivery guidance", mode)
			}
			got := render(true)
			if strings.Contains(got, "hub.json") || strings.Contains(got, "/api/v1") || !strings.Contains(got, "report_to_supervisor") {
				t.Fatalf("agent_start did not use scoped reporting: %s", got)
			}
			for _, instruction := range []string{"task_spawn", "delivery_pr"} {
				if strings.Contains(got, instruction) != (mode == "full") {
					t.Errorf("agent_start capability %s has incorrect %s guidance", mode, instruction)
				}
			}
		})
	}
}

// slimOutputs renders what the three prompt-slimming switches shape (effective = stored || autonomous): the main
// conversation's prepared instructions and supervision policy, a supervision wakeup, a worker's first instruction and
// compaction recovery.
func slimOutputs(t *testing.T, policy string, runtime, dedup, worker *bool) [4]string {
	t.Helper()
	set := func(v *Settings) {
		v.OrchestrationPolicy, v.PromptRuntimeSlim, v.PromptContextDedup, v.PromptWorkerSlim = policy, runtime, dedup, worker
	}
	f := claudeMDHub(Device{ID: "server", Name: "Server", Kind: "local"})
	s := newTestService(t, f)
	s.knowledge = newKnowledge(s, &knowledge.Options{Dir: "<hub>/data"})
	f.setSessions("server", proto.Session{SessionID: "main-1", MachineID: "server", Assistant: true})
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server"; set(v) })
	if _, err := s.prepare(t.Context(), "server"); err != nil {
		t.Fatal(err)
	}
	main, _ := json.Marshal([]any{f.prepared[len(f.prepared)-1], s.settings(t.Context()).supervisionPolicyFor(supervisionrole.RoleMain())})
	entry := prompts.SuperviseEntry{ID: "todo_one", Title: "Update the build", Kind: sigIdle, Detail: "The worker left a checkpoint",
		DoneWhen: []string{"Build passes"}, Asked: "Use the updated build inputs.", Last: "Latest worker answer", LastAt: time.Unix(200, 0)}
	digest := s.renderQueuedDigest(t.Context(), "main-1", []prompts.SuperviseEntry{entry, entry})
	ws, wf, _ := taskHandoffTestFixture(t, "codex")
	wf.hello.Locale = "en"
	setSettings(t, ws, set)
	args, _ := json.Marshal(map[string]any{"tasks": []any{PlanTask{Title: "Inspect", Machine: "box", Cwd: "/code/app", Role: "worker",
		UserRequested: true, Permission: "bypassPermissions", Prompt: "Investigate the example.", DoneWhen: []string{"Explain the regression."}}}})
	rs, _ := notesEnv(t)
	setSettings(t, rs, func(v *Settings) { v.Notes = new("Use my local time."); set(v) })
	recovery := rs.compactRecoveryContext(t.Context(), ContextParams{MachineID: "server", SessionID: "conv_lead", RecoveryID: "checkpoint"}).Recovery
	return [4]string{string(main), digest, taskHandoffTestCall(t, ws, wf, "task_plan", args), recovery}
}

// Under guided (and a stored retired model_led) with the switches unset or false every output is byte for byte the
// default; a switch stored true takes effect alone; autonomous turns all three on whatever is stored.
func TestPromptSlimTierByteParityAndOr(t *testing.T) {
	off, on := new(false), new(true)
	pristine := slimOutputs(t, "", nil, nil, nil)
	for _, policy := range []string{orchestrationGuided, " MODEL_LED "} {
		if slimOutputs(t, policy, nil, nil, nil) != pristine || slimOutputs(t, policy, off, off, off) != pristine {
			t.Errorf("%q with the switches unset or false differs from the default", policy)
		}
	}
	changed := func(o [4]string) (d [4]bool) {
		for i := range o {
			d[i] = o[i] != pristine[i]
		}
		return d
	}
	for _, tc := range []struct {
		name                 string
		runtime, dedup, slim *bool
		want                 [4]bool
	}{
		{"runtime", on, nil, nil, [4]bool{true, false, false, false}},
		{"dedup", nil, on, nil, [4]bool{false, true, false, true}},
		{"worker", nil, nil, on, [4]bool{false, false, true, false}},
	} {
		if got := changed(slimOutputs(t, orchestrationGuided, tc.runtime, tc.dedup, tc.slim)); got != tc.want {
			t.Errorf("%s stored true under guided changed %v, want %v", tc.name, got, tc.want)
		}
	}
	// Autonomous also changes its own policy text, so the main and worker outputs are compared by size.
	all := slimOutputs(t, orchestrationGuided, on, on, on)
	for _, saved := range []*bool{nil, off} {
		if got := slimOutputs(t, orchestrationAutonomous, saved, saved, saved); got[1] != all[1] || got[3] != all[3] ||
			got[0] == pristine[0] || len(got[2])*2 > len(pristine[2]) {
			t.Errorf("autonomous with the switches stored %v did not turn all three on", saved)
		}
	}
}

// persona_settings get reports effective, source and stored; switching the tier never rewrites what is stored.
func TestPromptSlimPersonaSettingsAndStoredValues(t *testing.T) {
	store := &memStore{}
	s := newServiceOn(t, newFakeHub().withMachine(), store)
	off, on := new(false), new(true)
	get := func(key string) string {
		out := s.Tool(t.Context(), ToolCall{Name: "persona_settings", Arguments: json.RawMessage(`{"action":"get","key":"` + key + `"}`), MachineID: "server", SessionID: "c1"})
		return out.Content[0].Text
	}
	for _, tc := range []struct {
		policy string
		saved  *bool
		want   string
	}{
		{orchestrationAutonomous, nil, "true (effective: true, source: orchestration_policy=autonomous, stored: unset)"},
		{orchestrationAutonomous, off, "true (effective: true, source: orchestration_policy=autonomous, stored: false)"},
		{orchestrationAutonomous, on, "true (effective: true, source: setting+orchestration_policy=autonomous, stored: true)"},
		{orchestrationGuided, on, "true (effective: true, source: setting, stored: true)"},
		{orchestrationGuided, off, "false (effective: false, source: setting, stored: false)"},
		{orchestrationGuided, nil, "false (effective: false, source: default, stored: unset)"},
	} {
		setSettings(t, s, func(v *Settings) {
			v.OrchestrationPolicy, v.PromptRuntimeSlim, v.PromptContextDedup, v.PromptWorkerSlim = tc.policy, tc.saved, tc.saved, tc.saved
		})
		for _, key := range []string{"assistant.prompt_runtime_slim", "assistant.prompt_context_dedup", "assistant.prompt_worker_slim"} {
			if got := get(key); got != tc.want {
				t.Fatalf("%s under %s stored %v = %q, want %q", key, tc.policy, tc.saved, got, tc.want)
			}
		}
	}
	// Under autonomous a set still writes the stored value, and the reply says the switch stays on.
	setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy, v.PromptWorkerSlim = orchestrationAutonomous, on })
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- s.Tool(t.Context(), ToolCall{Name: "persona_settings", Arguments: json.RawMessage(`{"action":"set","key":"assistant.prompt_worker_slim","value":false}`), MachineID: "server", SessionID: "c1"})
	}()
	if card, ok := awaitCard(s); !ok {
		t.Fatal("no approval card")
	} else if _, err := s.Action(t.Context(), Action{Op: "answer", InteractionID: card.ID, Answer: json.RawMessage(`{"allow":true}`)}); err != nil {
		t.Fatal(err)
	}
	if out := <-done; out.IsError || !strings.Contains(out.Content[0].Text, "stays in effect") || *s.settings(t.Context()).PromptWorkerSlim {
		t.Fatalf("set false under autonomous = %+v", out)
	}
	setSettings(t, s, func(v *Settings) {
		v.OrchestrationPolicy, v.PromptRuntimeSlim, v.PromptContextDedup, v.PromptWorkerSlim = "", off, on, nil
	})
	for _, body := range []string{`{"orchestration_policy":"autonomous","confirm_autonomous":true}`, `{"orchestration_policy":"guided"}`} {
		res, v := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "full", body)
		auto := strings.Contains(body, "autonomous")
		var raw map[string]any
		_, _ = store.Setting(t.Context(), settingsKey, &raw)
		if res.Code != http.StatusOK || v.PromptRuntimeSlim != auto || !v.PromptContextDedup || v.PromptWorkerSlim != auto ||
			raw["prompt_runtime_slim"] != false || raw["prompt_context_dedup"] != true || raw["prompt_worker_slim"] != nil {
			t.Fatalf("PUT %s = %d view %v/%v/%v stored %v", body, res.Code, v.PromptRuntimeSlim, v.PromptContextDedup, v.PromptWorkerSlim, raw)
		}
	}
}

// TestPromptWorkerSlimRoleWiring pins the placement-level role decision through the real task_plan
// path. It kills a mutation that drops the work_mode gate (m3). The undeclared-mode acceptance case
// is intentionally not asserted here: per the F1 ruling it keeps the legacy execute behaviour.
func TestPromptWorkerSlimRoleWiring(t *testing.T) {
	render := func(workMode string) string {
		t.Helper()
		s, f, _ := taskHandoffTestFixture(t, "codex")
		f.hello.Locale = "zh-Hans"
		on := true
		setSettings(t, s, func(v *Settings) { v.PromptWorkerSlim = &on })
		task := PlanTask{Title: "实现任务", Machine: "box", Cwd: "/code/app", Role: "worker", UserRequested: true,
			Permission: "bypassPermissions", Prompt: "实现 issue 并开本单 PR。", DoneWhen: []string{"测试通过"}}
		input := struct {
			PlanTask
			WorkMode string `json:"work_mode,omitempty"`
		}{PlanTask: task, WorkMode: workMode}
		args, err := json.Marshal(map[string]any{"tasks": []any{input}})
		if err != nil {
			t.Fatal(err)
		}
		return taskHandoffTestCall(t, s, f, "task_plan", args)
	}
	if got := render("research"); strings.Contains(got, "delivery_pr") {
		t.Fatalf("writable research task must omit delivery_pr at the task_plan wiring:\n%s", got)
	}
	got := render("execute")
	if !strings.Contains(got, "delivery_pr") || !strings.Contains(got, "本任务自己交付 PR 的完整链接") {
		t.Fatalf("writable execute task must show the scoped full-URL sentence:\n%s", got)
	}
}
