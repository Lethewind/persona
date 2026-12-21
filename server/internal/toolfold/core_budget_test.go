package toolfold

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// TestSceneCoreListsPinned pins the exact sorted core sets for each folding scene.
func TestSceneCoreListsPinned(t *testing.T) {
	want := map[Scene][]string{
		SceneMain: {
			"agent_read", "agent_send", "agents_list", "ask_user", "conversation_read", "conversation_send",
			"conversations_list", "interaction_answer", "kb_get", "kb_search", "list_followups",
			"notify_user", "schedule_followup", "supervision_finish", "task_plan", "task_review",
			"todo_get", "todo_list", "todo_update",
		},
		SceneLeader: {
			"agent_read", "agent_send", "agent_start", "agents_list", "ask_user", "conversation_read", "conversation_send",
			"conversations_list", "interaction_answer", "kb_get", "kb_search", "leader_progress",
			"list_followups", "notify_user", "schedule_followup", "supervision_finish", "task_plan",
			"task_review", "todo_create", "todo_get", "todo_list", "todo_update",
		},
		SceneOrdinary: {
			"ask_user", "conversation_read", "conversation_send", "kb_get", "kb_search", "notify_user",
			"schedule_followup", "task_plan", "task_review", "todo_get", "todo_list",
		},
		SceneSpace: {
			"ask_user", "conversation_read", "conversation_send", "decisions_query", "kb_get", "kb_search", "notify_user",
			"schedule_followup", "space_state_update", "task_plan", "task_review", "todo_get", "todo_list",
		},
		SceneAgent: {
			"agent_communication", "report_to_supervisor", "todo_bind_thread", "todo_decision_add", "todo_decisions", "todo_visual",
		},
		SceneAgentLeader: {
			"agent_communication", "report_to_supervisor", "task_plan", "task_review", "todo_bind_thread",
			"todo_decision_add", "todo_decisions", "todo_visual",
		},
	}
	for scene, wantNames := range want {
		got := Core(scene)
		if !slices.Equal(got, wantNames) {
			t.Errorf("%s core = %v, want sorted %v", scene.Name(), got, wantNames)
		}
		// Core returns a fresh sorted slice: mutating it must not change the table.
		got[0] = "mutated"
		if Core(scene)[0] == "mutated" {
			t.Errorf("%s Core returned the shared table", scene.Name())
		}
	}
	for _, scene := range []Scene{SceneBackground, SceneAside, SceneGuest} {
		if Core(scene) != nil {
			t.Errorf("%s must have no new core (existing narrow semantics)", scene.Name())
		}
	}
}

// toolDefinitionBytes measures the compact {"name","description","inputSchema"} JSON of a built-in tool exactly
// as the design's static measurement did (English render).
func toolDefinitionBytes(t *testing.T, name string) int {
	t.Helper()
	tool := prompts.Tool(name, "en")
	raw, err := json.Marshal(struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"inputSchema"`
	}{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema})
	if err != nil {
		t.Fatalf("marshal %s: %v", name, err)
	}
	return len(raw)
}

// TestSceneCoreByteBudgets asserts every scene core stays under its pinned byte cap using the real prompt
// definitions. A growth past the cap fails the PR that grows a core silently.
func TestSceneCoreByteBudgets(t *testing.T) {
	cases := []struct {
		scene   Scene
		budget  int
		wantMax int // reviewed measurement bound in bytes, independent of the runtime cap
	}{
		{SceneMain, MainCoreBudget, 43_424},
		{SceneLeader, LeaderCoreBudget, 58_000},
		{SceneOrdinary, OrdinaryCoreBudget, 30_054},
		{SceneSpace, SpaceCoreBudget, 31_292},
		{SceneAgent, AgentCoreBudget, 13_200},
		// agent_communication measures 27,545 B with the leader tools at this head. The 28,000 B review bound is
		// the same #22464 one-off exception as the Agent hard cap; AgentLeader's 28 KiB hard cap is unchanged.
		{SceneAgentLeader, AgentLeaderCoreBudget, 28_000},
	}
	for _, tc := range cases {
		t.Run(tc.scene.Name(), func(t *testing.T) {
			total := 0
			for _, name := range Core(tc.scene) {
				b := toolDefinitionBytes(t, name)
				total += b
			}
			t.Logf("%s core: %d tools, %d compact JSON bytes (budget %d)", tc.scene.Name(), len(Core(tc.scene)), total, tc.budget)
			if total > tc.budget {
				t.Errorf("%s core is %d bytes, over budget %d", tc.scene.Name(), total, tc.budget)
			}
			if total > tc.wantMax {
				t.Errorf("%s core is %d bytes, over the reviewed maximum of %d (review the core list)", tc.scene.Name(), total, tc.wantMax)
			}
		})
	}
}

// The supervising supplement adds exactly the four supervision tools to the Ordinary and Space cores and nothing to
// any other scene (#36518).
func TestSupervisingCoreListsPinned(t *testing.T) {
	for _, scene := range []Scene{SceneOrdinary, SceneSpace} {
		got := CoreFor(scene, true)
		want := slices.Sorted(slices.Values(append(Core(scene), SupervisingCoreTools...)))
		if !slices.Equal(got, want) {
			t.Errorf("%s supervising core = %v, want %v", scene.Name(), got, want)
		}
		if !slices.Equal(CoreFor(scene, false), Core(scene)) {
			t.Errorf("%s core changed without supervision", scene.Name())
		}
	}
	for _, scene := range []Scene{SceneMain, SceneLeader, SceneAgent, SceneAgentLeader, SceneBackground, SceneAside, SceneGuest} {
		if !slices.Equal(CoreFor(scene, true), Core(scene)) {
			t.Errorf("%s takes no supervising supplement", scene.Name())
		}
	}
	for _, name := range SupervisingCoreTools {
		if !slices.Contains(Core(SceneMain), name) || !slices.Contains(Core(SceneLeader), name) {
			t.Errorf("%s is not in the Main and Leader cores the supplement copies", name)
		}
	}
}

// TestSupervisingCoreByteBudgets measures the supplement and the supplemented cores with the real definitions: the
// supplement's budget is its four tools' declarations and no more (#36518).
func TestSupervisingCoreByteBudgets(t *testing.T) {
	supplement := 0
	for _, name := range SupervisingCoreTools {
		b := toolDefinitionBytes(t, name)
		t.Logf("supervising supplement %s: %d compact JSON bytes", name, b)
		supplement += b
	}
	t.Logf("supervising supplement: %d bytes (budget %d)", supplement, SupervisingSupplementBudget)
	if supplement > SupervisingSupplementBudget {
		t.Errorf("supervising supplement is %d bytes, over its budget %d", supplement, SupervisingSupplementBudget)
	}
	for _, scene := range []Scene{SceneOrdinary, SceneSpace} {
		total := 0
		for _, name := range CoreFor(scene, true) {
			total += toolDefinitionBytes(t, name)
		}
		t.Logf("%s supervising core: %d bytes (budget %d)", scene.Name(), total, SupervisingCoreBudget(scene))
		if total > SupervisingCoreBudget(scene) {
			t.Errorf("%s supervising core is %d bytes, over budget %d", scene.Name(), total, SupervisingCoreBudget(scene))
		}
	}
}

// TestHighSensitivityNeverEntersCore asserts the hard safety contract: no built-in high-sensitivity tool is in any fixed
// core set, and the high-sensitivity table is exactly the nine declared names (no heuristic expansion).
func TestHighSensitivityNeverEntersCore(t *testing.T) {
	wantHighSensitivity := []string{
		"secret_run", "computer_run", "browser_run", "iphone_do", "cloud_host_action",
		"model_probe", "machine_redeploy", "launcher_import", "skill_import",
	}
	if len(HighSensitivityTools) != len(wantHighSensitivity) {
		t.Fatalf("high-sensitivity table has %d entries, want %d: %v", len(HighSensitivityTools), len(wantHighSensitivity), HighSensitivityTools)
	}
	for _, name := range wantHighSensitivity {
		if _, ok := HighSensitivityTools[name]; !ok {
			t.Errorf("high-sensitivity table missing %s", name)
		}
		if got := BuiltinSensitivity(name); got != SensitivityHigh {
			t.Errorf("%s must classify High, got %s", name, got)
		}
	}
	// Lookalike names must NOT be classified by substring/prefix heuristics.
	for _, name := range []string{"model_profiles_list", "machines_list", "secret_note_read", "computer_status", "browser_tabs_list"} {
		if got := BuiltinSensitivity(name); got != SensitivityNormal {
			t.Errorf("lookalike %s classified %s (name heuristic leak)", name, got)
		}
	}
	for _, scene := range AllScenes() {
		for _, name := range Core(scene) {
			if BuiltinSensitivity(name) == SensitivityHigh {
				t.Errorf("high-sensitivity tool %s must never be in Core(%s)", name, scene.Name())
			}
		}
	}
}

// TestAgentCoreEqualsCardFreeSet pins the permission equivalence from design 4.3/4.4: the AgentLeader core is the
// node's card-free AgentOwnTools set, and the plain Agent core is that set minus the leader's task_plan/task_review.
func TestAgentCoreEqualsCardFreeSet(t *testing.T) {
	wantAgentLeader := slices.Clone(assistantwire.AgentOwnTools)
	slices.Sort(wantAgentLeader)
	if got := Core(SceneAgentLeader); !slices.Equal(got, wantAgentLeader) {
		t.Errorf("AgentLeader core %v != assistantwire.AgentOwnTools %v", got, wantAgentLeader)
	}
	wantAgent := slices.DeleteFunc(slices.Clone(assistantwire.AgentOwnTools), func(name string) bool {
		return name == "task_plan" || name == "task_review"
	})
	slices.Sort(wantAgent)
	if got := Core(SceneAgent); !slices.Equal(got, wantAgent) {
		t.Errorf("Agent core %v != AgentOwnTools minus leader tools %v", got, wantAgent)
	}
}
