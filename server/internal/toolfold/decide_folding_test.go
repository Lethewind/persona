package toolfold

import (
	"errors"
	"slices"
	"testing"
)

// sizesMap gives every name the same compact definition size.
func sizesMap(names []string, perName int) map[string]int {
	m := make(map[string]int, len(names))
	for _, n := range names {
		m[n] = perName
	}
	return m
}

func namesWithExtras(core []string, extras ...string) []string {
	out := slices.Clone(core)
	return append(out, extras...)
}

// TestDecideFoldingLoadAllNeverFolds: load_all=true forces Fold=false and every tool direct even when the list is
// far over the scene budget.
func TestDecideFoldingLoadAllNeverFolds(t *testing.T) {
	names := namesWithExtras(Core(SceneMain), "inbox_move", "computer_run", "mail_send", SettingsToolName)
	in := NewInput(SceneMain, names,
		WithFolding(true), WithLoadAll(true), WithDeferring(true), WithSizes(sizesMap(names, 4000)))
	plan := Decide(in)
	if plan.Fold() {
		t.Fatal("load_all=true must set Fold=false")
	}
	for i, name := range names {
		if plan.DeferAt(i) {
			t.Errorf("load_all: %s deferred", name)
		}
	}
}

// TestDecideFoldingSmallListDoesNotFold: a permitted list whose total size is within the scene budget is output
// direct with Fold=false.
func TestDecideFoldingSmallListDoesNotFold(t *testing.T) {
	names := []string{"ask_user", "todo_list", "inbox_move"}
	in := NewInput(SceneMain, names,
		WithFolding(true), WithSizes(sizesMap(names, 100)))
	plan := Decide(in)
	if plan.Fold() {
		t.Fatal("list within budget must set Fold=false")
	}
	for i := range names {
		if plan.DeferAt(i) {
			t.Errorf("small list: %s deferred", names[i])
		}
	}
}

// TestDecideFoldingEngagesSceneCore: over budget, the scene core stays direct and every other permitted tool is
// folded; order-independent membership.
func TestDecideFoldingEngagesSceneCore(t *testing.T) {
	core := Core(SceneMain)
	extras := []string{"inbox_move", "view_show", "task_plan_withdraw", "lark_agent_reply", "conn_read",
		"mail_send", "calendar_create", "extension_foo", "secret_run", "computer_run", "model_probe",
		"a2a_send", "personal_todo_create", "conversation_rename", "repositories_list", "task_start_screen",
		"concern_report", "agent_autoname", "agent_modes", "kb_update"}
	// Shuffle the order so the result cannot depend on the core table's order.
	names := append(slices.Clone(extras), core...)
	slices.Reverse(names)
	in := NewInput(SceneMain, names,
		WithFolding(true), WithSizes(sizesMap(names, 2000)))
	plan := Decide(in)
	if !plan.Fold() {
		t.Fatal("over-budget Main list must engage folding")
	}
	coreSet := toSet(core)
	for i, name := range names {
		wantDefer := !coreSet[name]
		if got := plan.DeferAt(i); got != wantDefer {
			t.Errorf("Main folding: %s defer=%v want %v", name, got, wantDefer)
		}
	}
	if got := plan.EagerNames(); len(got) != len(core) {
		t.Errorf("EagerNames len=%d want %d", len(got), len(core))
	}
}

// An ordinary or Space conversation that supervises an open task keeps the four supervision tools direct; without
// open supervision, or when the read failed, they fold as before; Main is unchanged either way (#36518).
func TestDecideFoldingSupervisingSupplement(t *testing.T) {
	extras := []string{"inbox_move", "view_show", "mail_send", "calendar_create", "extension_foo", "kb_update", "agent_modes"}
	for _, scene := range []Scene{SceneOrdinary, SceneSpace, SceneMain} {
		names := append(append(slices.Clone(extras), SupervisingCoreTools...), Core(scene)...)
		names = slices.Compact(slices.Sorted(slices.Values(names)))
		for _, tc := range []struct {
			name       string
			opt        Option
			wantDirect bool
		}{
			{"supervising", WithSupervising(true, nil), true},
			{"not supervising", WithSupervising(false, nil), scene == SceneMain},
			{"read failed", WithSupervising(true, errSupervisingRead), scene == SceneMain},
		} {
			plan := Decide(NewInput(scene, names, WithFolding(true), WithSizes(sizesMap(names, 4000)), tc.opt))
			if !plan.Fold() {
				t.Fatalf("%s %s: over-budget list must fold", scene.Name(), tc.name)
			}
			for i, name := range names {
				switch {
				case slices.Contains(SupervisingCoreTools, name):
					if plan.DeferAt(i) == tc.wantDirect {
						t.Errorf("%s %s: %s deferred=%v, want direct=%v", scene.Name(), tc.name, name, plan.DeferAt(i), tc.wantDirect)
					}
				case slices.Contains(extras, name):
					if !plan.DeferAt(i) {
						t.Errorf("%s %s: %s must stay folded", scene.Name(), tc.name, name)
					}
				}
			}
		}
	}
}

var errSupervisingRead = errors.New("to-do book unavailable")

func TestDecideFoldingTaskToolsRespectVisibility(t *testing.T) {
	for _, scene := range []Scene{SceneMain, SceneOrdinary, SceneSpace} {
		t.Run(scene.Name(), func(t *testing.T) {
			for _, permitted := range [][]string{{"task_plan", "task_review"}, {"task_plan"}, {"task_review"}, nil} {
				names := namesWithExtras(permitted, "inbox_move")
				plan := Decide(NewInput(scene, names, WithFolding(true), WithSizes(sizesMap(names, SceneBudget(scene)+1))))
				if !plan.Fold() {
					t.Fatal("over-budget list must engage folding")
				}
				if got := plan.EagerNames(); !slices.Equal(got, permitted) {
					t.Errorf("eager tools = %v, want %v", got, permitted)
				}
				if got := plan.FoldedNames(); !slices.Equal(got, []string{"inbox_move"}) {
					t.Errorf("folded tools = %v, want [inbox_move]", got)
				}
			}
		})
	}
}

func TestDecideFoldingConversationSendRespectsVisibility(t *testing.T) {
	for _, scene := range []Scene{SceneMain, SceneLeader, SceneOrdinary, SceneSpace} {
		t.Run(scene.Name(), func(t *testing.T) {
			for _, want := range [][]string{{"conversation_send"}, nil} {
				names := namesWithExtras(want, "conversation_new")
				plan := Decide(NewInput(scene, names, WithFolding(true),
					WithSizes(sizesMap(names, SceneBudget(scene)+1))))
				if !plan.Fold() || !slices.Equal(plan.EagerNames(), want) {
					t.Errorf("permitted %v: folding = %v, eager = %v, want folding with eager %v",
						names, plan.Fold(), plan.EagerNames(), want)
				}
			}
		})
	}
}

// TestDecideFoldingAgentScenes marks the Agent core direct for both Agent and AgentLeader and folds the rest,
// including on the non-assistant path where the legacy rule never deferred anything.
func TestDecideFoldingAgentScenes(t *testing.T) {
	for _, scene := range []Scene{SceneAgent, SceneAgentLeader} {
		t.Run(scene.Name(), func(t *testing.T) {
			core := Core(scene)
			names := namesWithExtras(core, "todo_repositories_get", "todo_repositories_set",
				"todo_repository_links_add", "todo_repository_links_set", "agent_read", "agents_list",
				"report_to_supervisor", "task_plan", "task_review", "inbox_move", "computer_run")
			// 3000 bytes/name makes even the duplicated AgentLeader fixture (17 entries) total 51 KiB, explicitly
			// over the re-baselined AgentLeaderCoreBudget (28 KiB), so the fold engages for both scenes.
			in := NewInput(scene, names, WithFolding(true), WithSizes(sizesMap(names, 3000)))
			plan := Decide(in)
			if !plan.Fold() {
				t.Fatalf("%s over-budget list must fold", scene.Name())
			}
			coreSet := toSet(core)
			for i, name := range names {
				if got := plan.DeferAt(i); got == coreSet[name] {
					t.Errorf("%s: %s defer=%v, want defer=%v", scene.Name(), name, got, !coreSet[name])
				}
			}
		})
	}
}

// TestDecideFoldingGuestAndNarrowScenesNeverFold: Guest, Background and Aside keep Fold=false even for a large list.
func TestDecideFoldingGuestAndNarrowScenesNeverFold(t *testing.T) {
	names := []string{"ask_user", "notify_user", "inbox_move", "computer_run", "mail_send", "page"}
	for _, scene := range []Scene{SceneGuest, SceneBackground, SceneAside} {
		plan := Decide(NewInput(scene, names, WithFolding(true), WithDeferring(false),
			WithSizes(sizesMap(names, 5000))))
		if plan.Fold() {
			t.Errorf("%s must not engage the new fold", scene.Name())
		}
		for i := range names {
			if plan.DeferAt(i) {
				t.Errorf("%s legacy/guest semantics: %s must stay direct", scene.Name(), names[i])
			}
		}
	}
}

// TestDecideFoldingPageRoutineKeepsPageDirect: the PageRoutine special case survives the scene-core policy.
func TestDecideFoldingPageRoutineKeepsPageDirect(t *testing.T) {
	names := namesWithExtras(Core(SceneOrdinary), PageToolName, "inbox_move", "mail_send", "calendar_create",
		"extension_foo", "conn_read", "lark_chats", "task_list", "task_create")
	plan := Decide(NewInput(SceneOrdinary, names, WithFolding(true), WithPageRoutine(true),
		WithSizes(sizesMap(names, 2000))))
	if !plan.Fold() {
		t.Fatal("fixture should fold")
	}
	i := slices.Index(names, PageToolName)
	if plan.DeferAt(i) {
		t.Error("page routine: page must stay direct under the folding policy")
	}
}

// TestDecideFoldingSettingsAndKernelOverridesApply: the special cases adjust the scene-core base too.
func TestDecideFoldingSettingsAndKernelOverridesApply(t *testing.T) {
	names := []string{
		"ask_user", "task_plan", "agent_start", "todo_list", "todo_get", "todo_update", SettingsToolName,
		"task_list", "task_get", "task_create", "task_update", "agent_archive", "direction_name",
	}
	plan := Decide(NewInput(SceneMain, names, WithFolding(true), WithTaskKernel(true),
		WithSizes(sizesMap(names, 4000))))
	if !plan.Fold() {
		t.Fatal("fixture should fold")
	}
	mark := func(name string) bool {
		return plan.DeferAt(slices.Index(names, name))
	}
	if !mark(SettingsToolName) {
		t.Errorf("%s must be deferred", SettingsToolName)
	}
	for _, name := range []string{"task_plan", "task_list", "task_get", "task_create", "task_update"} {
		if mark(name) {
			t.Errorf("TaskKernel: %s must be eager", name)
		}
	}
	for _, name := range []string{"agent_start", "todo_list", "todo_get", "todo_update", "agent_archive", "direction_name"} {
		if !mark(name) {
			t.Errorf("TaskKernel: %s must be deferred", name)
		}
	}
}

// TestDecideFoldingKeepsHighSensitivityFolded documents the folding boundary: high-sensitivity tools are folded
// like other non-core tools and remain discoverable through Search; the scene exclusion is a separate policy.
func TestDecideFoldingKeepsHighSensitivityFolded(t *testing.T) {
	names := namesWithExtras(Core(SceneMain), "secret_run", "computer_run", "model_probe", "inbox_move")
	plan := Decide(NewInput(SceneMain, names, WithFolding(true), WithSizes(sizesMap(names, 3000))))
	if !plan.Fold() {
		t.Fatal("fixture should fold")
	}
	for _, s2 := range []string{"secret_run", "computer_run", "model_probe"} {
		i := slices.Index(names, s2)
		if !plan.DeferAt(i) {
			t.Errorf("high-sensitivity tool %s should stay folded in this scene", s2)
		}
	}
}

// TestNewInputDefaultsAndOptions pins the constructor/option wiring the assistant adapter uses.
func TestNewInputDefaultsAndOptions(t *testing.T) {
	in := NewInput(SceneSpace, []string{"a"})
	if in.scene != SceneSpace || len(in.names) != 1 || in.folding || in.loadAll || in.taskKernel {
		t.Fatalf("zero options changed defaults: %+v", in)
	}
	in = NewInput(SceneAgent, []string{"a"}, WithFolding(true), WithLoadAll(true), WithTaskKernel(true),
		WithPageRoutine(true), WithLeader(true), WithGuide(true), WithCleanRound(true),
		WithDeferring(true), WithSizes(map[string]int{"a": 1}), WithSensitivity(BuiltinSensitivity))
	if !in.folding || !in.loadAll || !in.taskKernel || !in.pageRoutine || !in.leader ||
		!in.guide || !in.cleanRound || !in.deferring || in.sizes["a"] != 1 || in.sensitivity("secret_run") != SensitivityHigh {
		t.Fatalf("options not applied: %+v", in)
	}
}
