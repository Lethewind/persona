//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The plan card's "Start these directly" on a task in a folder lets the next writable tasks in that folder's subfolders
// and in its other spellings start without a card; one elsewhere still waits for Start.
func TestPlanStartsAtOnceInARememberedFolderTree(t *testing.T) {
	ctx := context.Background()
	s, _ := trustFixture(t)
	edit := func(cwd string) PlanTask { return PlanTask{Machine: "box", Cwd: cwd} }
	if s.planStartsAtOnce(ctx, []PlanTask{edit("/home/me/src/tool")}) {
		t.Fatal("nothing remembered yet, the plan started")
	}
	s.trustKinds(ctx, []PlanTask{edit("/home/me/src/tool")}) // as startPlan with remember
	for _, cwd := range []string{"/home/me/src/tool", "/home/me/src/tool/cli", "/data/home/me/src/tool", "/data/home/me/src/tool/cli/x", "/home/me/src/tool/"} {
		if !s.planStartsAtOnce(ctx, []PlanTask{edit(cwd)}) {
			t.Errorf("%s: waits for Start, want it to start", cwd)
		}
	}
	for _, task := range []PlanTask{edit("/home/me/src/other"), edit("/home/me/src/toolbox"), {Machine: "server", Cwd: "/home/me/src/tool"},
		edit("/home/me/src")} {
		if s.planStartsAtOnce(ctx, []PlanTask{task}) {
			t.Errorf("%s on %s: started, want a card", task.Cwd, task.Machine)
		}
	}
	// One task outside the tree keeps the whole plan on its card.
	if s.planStartsAtOnce(ctx, []PlanTask{edit("/home/me/src/tool/cli"), edit("/home/me/src/other")}) {
		t.Error("a plan with a task outside the remembered tree started")
	}
	// The home itself remembered on a card covers only the home.
	s.trustKinds(ctx, []PlanTask{edit("/home/me")})
	if !s.planStartsAtOnce(ctx, []PlanTask{edit("/data/home/me")}) || s.planStartsAtOnce(ctx, []PlanTask{edit("/home/me/src/other")}) {
		t.Error("the remembered home should cover itself (in either spelling) and nothing under it")
	}
}

// persona_settings tasks.trust: get lists the kinds, add and remove change one once the owner approves on the phone, a
// too-broad folder is refused, and what is covered already asks nothing.
func TestTaskTrustSettingsTool(t *testing.T) {
	ctx := context.Background()
	s, _ := trustFixture(t)
	tool := settingsToolAs(ctx, s, "c1")
	change := func(action, value string) (string, bool) {
		return tool(`{"action":"` + action + `","key":"tasks.trust","value":` + value + `}`)
	}
	approve := func(card string) {
		testGo(t, func() {
			q, ok := awaitCard(s)
			if !ok {
				t.Error("no card appeared")
				return
			}
			if cardChange(q.Summary) != card {
				t.Errorf("card %+v, want %q", q, card)
			}
			allow := true
			raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
			if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: raw}); err != nil {
				t.Error(err)
			}
		})
	}
	setSettings(t, s, func(v *Settings) { v.SettingsV2.state = labsOff })
	if out, _ := tool(`{"action":"list","category":"tasks"}`); !strings.Contains(out, "- tasks.trust [tasks] (") {
		t.Fatalf("the tasks category does not offer tasks.trust:\n%s", out)
	}
	if out, isErr := tool(`{"action":"get","key":"tasks.trust"}`); isErr || !strings.Contains(out, "No kind of task is remembered") {
		t.Fatalf("get, empty: %s", out)
	}
	for _, bad := range []string{`{"machine":"box","directory":"/"}`, `{"machine":"box","directory":"~"}`, `{"machine":"box","directory":"/data/home/me"}`,
		`{"machine":"box","directory":"/home"}`, `{"machine":"box","directory":"src/tool"}`, `{"machine":"nope","directory":"/opt/x"}`,
		`{"machine":"box","directory":"/opt/x","access":"write"}`, `"box"`} {
		if out, isErr := change("add", bad); !isErr || len(s.pendingQuestions()) != 0 {
			t.Fatalf("add %s: %s (error %v)", bad, out, isErr)
		}
	}
	approve(i18n.T(i18n.Default, "assistant-settings_tool.change_task_trust_add_edit", i18n.Args{"machine": "Box", "directory": "/home/me/src/tools"}))
	if out, isErr := change("add", `{"machine":"Box","directory":"~/src//tools/"}`); isErr || !strings.Contains(out, "Remembered") {
		t.Fatalf("add approved: %s", out)
	}
	if got := storedTrust(t, s.store().(*memStore)); !slices.Equal(got, []string{"box|/home/me/src/tools|edit"}) {
		t.Fatalf("tasks.trust = %v", got)
	}
	if !s.planStartsAtOnce(ctx, []PlanTask{{Machine: "box", Cwd: "/data/home/me/src/tools/offline-a"}}) {
		t.Fatal("a writable task under the added folder (resolved home spelling) waits for Start")
	}
	if out, _ := tool(`{"action":"get","key":"tasks.trust"}`); !strings.Contains(out, "box /home/me/src/tools (and every directory under it), edit") {
		t.Fatalf("get: %s", out)
	}
	if out, isErr := change("add", `{"machine":"box","directory":"/data/home/me/src/tools/a"}`); isErr || !strings.Contains(out, "Already remembered") || len(s.pendingQuestions()) != 0 {
		t.Fatalf("add under a remembered folder: %s", out)
	}
	if out, isErr := change("set", `{"machine":"box","directory":"/opt/x"}`); !isErr {
		t.Fatalf("set is not an action of tasks.trust: %s", out)
	}
	approve(i18n.T(i18n.Default, "assistant-settings_tool.change_task_trust_remove_edit", i18n.Args{"machine": "Box", "directory": "/home/me/src/tools"}))
	if out, isErr := change("remove", `{"machine":"box","directory":"/data/home/me/src/tools"}`); isErr || !strings.Contains(out, "Forgotten") {
		t.Fatalf("remove approved: %s", out)
	}
	if got := storedTrust(t, s.store().(*memStore)); len(got) != 0 {
		t.Fatalf("tasks.trust after remove = %v", got)
	}
	if out, isErr := change("remove", `{"machine":"box","directory":"/home/me/src/tools"}`); isErr || !strings.Contains(out, "Not remembered") || len(s.pendingQuestions()) != 0 {
		t.Fatalf("remove what is not there: %s", out)
	}
}

func TestTaskTrustSettingsToolWindows(t *testing.T) {
	ctx := context.Background()
	s, f := trustFixture(t)
	f.devices = append(f.devices, Device{ID: "win", Name: "Bell", Home: `C:\Users\alice`, HomeReal: `D:\Profiles\alice`, Online: true, Reachable: true})
	tool := settingsToolAs(ctx, s, "c1")
	change := func(action, value string) (string, bool) {
		return tool(`{"action":"` + action + `","key":"tasks.trust","value":` + value + `}`)
	}
	approve := func(card string) {
		testGo(t, func() {
			q, ok := awaitCard(s)
			if !ok {
				t.Error("no card appeared")
				return
			}
			if cardChange(q.Summary) != card {
				t.Errorf("card %+v, want %q", q, card)
			}
			allow := true
			raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
			if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: raw}); err != nil {
				t.Error(err)
			}
		})
	}

	for _, bad := range []string{
		`{"machine":"win","directory":"C:\\"}`,
		`{"machine":"win","directory":"C:/"}`,
		`{"machine":"win","directory":"C:\\Users"}`,
		`{"machine":"win","directory":"C:/Program Files"}`,
		`{"machine":"win","directory":"C:\\Users\\ALICE"}`,
		`{"machine":"win","directory":"d:/profiles/alice/"}`,
		`{"machine":"win","directory":"~"}`,
		`{"machine":"win","directory":"~/.."}`,
		`{"machine":"win","directory":"\\\\server\\share\\work"}`,
		`{"machine":"win","directory":"C:work"}`,
		`{"machine":"win","directory":"\\work"}`,
		`{"machine":"win","directory":"C:\\Users\\alice\\*"}`,
	} {
		if out, isErr := change("add", bad); !isErr || len(s.pendingQuestions()) != 0 {
			t.Fatalf("add %s: %s (error %v)", bad, out, isErr)
		}
	}

	approve(i18n.T(i18n.Default, "assistant-settings_tool.change_task_trust_add_edit", i18n.Args{"machine": "Bell", "directory": `C:\Users\alice\src\tools`}))
	if out, isErr := change("add", `{"machine":"Bell","directory":"~/src//tools/"}`); isErr || !strings.Contains(out, "Remembered") {
		t.Fatalf("add ~/src//tools/ approved: %s", out)
	}
	if got := storedTrust(t, s.store().(*memStore)); !slices.Equal(got, []string{`win|C:\Users\alice\src\tools|edit`}) {
		t.Fatalf("tasks.trust = %v", got)
	}
	for _, cwd := range []string{`C:\Users\alice\src\tools`, `c:/users/ALICE/src/tools/sub`, `D:\Profiles\alice\src\tools\sub`} {
		if !s.planStartsAtOnce(ctx, []PlanTask{{Machine: "win", Cwd: cwd}}) {
			t.Fatalf("task in %s waits for Start, want it covered", cwd)
		}
	}
	if s.planStartsAtOnce(ctx, []PlanTask{{Machine: "win", Cwd: `C:\Users\alice\src\toolbox`}}) {
		t.Fatal("sibling directory started without asking")
	}
	if out, _ := tool(`{"action":"get","key":"tasks.trust"}`); !strings.Contains(out, `win C:\Users\alice\src\tools (and every directory under it), edit`) {
		t.Fatalf("get: %s", out)
	}
	if out, isErr := change("add", `{"machine":"win","directory":"d:/profiles/ALICE/src/tools/a"}`); isErr || !strings.Contains(out, "Already remembered") || len(s.pendingQuestions()) != 0 {
		t.Fatalf("add under remembered Windows folder: %s", out)
	}
	approve(i18n.T(i18n.Default, "assistant-settings_tool.change_task_trust_remove_edit", i18n.Args{"machine": "Bell", "directory": `C:\users\ALICE\src\tools`}))
	if out, isErr := change("remove", `{"machine":"win","directory":"c:/users/ALICE/src/tools"}`); isErr || !strings.Contains(out, "Forgotten") {
		t.Fatalf("remove approved: %s", out)
	}
	if got := storedTrust(t, s.store().(*memStore)); len(got) != 0 {
		t.Fatalf("tasks.trust after remove = %v", got)
	}
}
