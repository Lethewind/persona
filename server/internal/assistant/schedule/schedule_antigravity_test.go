package schedule

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestScheduleRoutineAgyProfile(t *testing.T) {
	for _, machine := range []string{"", `"execution_machine_id":"server",`} {
		f := newFakeHubST().withMachine()
		f.launcherList = []proto.Launcher{
			{Name: "agy@backup", Agent: "agy", Source: proto.AgyProfileSource, Assistant: true,
				ProfileID: "backup", QuotaScope: "agy-profile:backup", IsolationMode: "file"},
			{Name: "agy@shell", Source: "path", Agent: "claude"},
		}
		c := newTestServiceSK(t, f)
		c.host.(*hostST).serviceHostStub = serviceHostStub{&cardApplyHost{hostSK: &hostSK{}}}
		setTasks(c)
		ctx := t.Context()
		create := json.RawMessage(`{"title":"Morning","prompt":"Check status","time":"09:00",` + machine + `"launcher":"agy@backup"}`)
		if _, err := c.ToolScheduleRoutine(ctx, "server", "", create); err != nil {
			t.Fatalf("create %s: %v", create, err)
		}
		tasks, _ := scheduleState(c)
		if len(tasks) != 1 || tasks[0].Tier != "" {
			t.Fatalf("expected one directly bound task: %+v", tasks)
		}
		task := tasks[0]
		record := modelRecordOf(t, c, "task."+task.ID)
		if record.Binding.Provider != "launcher.agy@backup" {
			t.Fatalf("saved binding: %+v", record)
		}
		restarted := newServiceOnSK(t, f, c.host.Store())
		if ex, err := restarted.TaskExecution(ctx, task, true); err != nil || ex.Launcher != "agy@backup" {
			t.Fatalf("execution: %+v, %v", ex, err)
		}
		for _, name := range []string{"agy@shell", "agy@missing", "agy@backup;echo", "agy@backup@@", "agy@backup\n", "other@backup"} {
			quoted, _ := json.Marshal(name)
			edit := json.RawMessage(`{"id":"` + task.ID + `",` + machine + `"launcher":` + string(quoted) + `}`)
			if _, err := c.ToolScheduleRoutine(ctx, "server", "", edit); err == nil {
				t.Errorf("accepted %s", edit)
			}
		}
		if got := modelRecordOf(t, c, "task."+task.ID); got.Revision != record.Revision || got.Binding != record.Binding {
			t.Fatalf("failed edit changed binding: %+v", got)
		}
	}
}

func TestScheduleRoutineAgyProfileNeedsInventory(t *testing.T) {
	f := newFakeHubST().withMachine()
	f.answerNode(assistantwire.DeviceLaunchersList, func(string, json.RawMessage) (any, error) {
		return map[string]any{}, nil
	})
	c := newTestServiceSK(t, f)
	c.host.(*hostST).serviceHostStub = serviceHostStub{&cardApplyHost{hostSK: &hostSK{}}}
	setTasks(c)
	args := json.RawMessage(`{"title":"Morning","prompt":"Check status","time":"09:00","execution_machine_id":"server","launcher":"agy@backup"}`)
	if _, err := c.ToolScheduleRoutine(t.Context(), "server", "", args); err == nil {
		t.Fatal("accepted an account without a live or cached profile")
	}
	if tasks, _ := scheduleState(c); len(tasks) != 0 {
		t.Fatalf("saved unverified task: %+v", tasks)
	}
}

func TestCheckTaskAgyProfileName(t *testing.T) {
	task := Task{Title: "Daily", Prompt: "Check status", Repeat: RepeatDaily, Time: "09:00"}
	for _, name := range []string{"agy", "my_launcher-1", "agy@backup", "agy@0", "agy@work_2-prod", "agy@" + strings.Repeat("a", 32)} {
		task.Launcher = name
		if err := CheckTask(&task, time.Now()); err != nil {
			t.Errorf("rejected %q: %v", name, err)
		}
	}
	for _, name := range []string{"agy@", "agy@native", "agy@default", "agy@Backup", "agy@_work",
		"agy@../work", "agy@a@b", "agy@a b", "agy@a\n", "agy@a\x00", "agy@a;id", "agy@$(id)",
		"agy@" + strings.Repeat("a", 33), "codex@backup", "agy@a.b"} {
		task.Launcher = name
		if err := CheckTask(&task, time.Now()); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
}

func TestTaskOtherIncompatibleLauncherKeepsRefusal(t *testing.T) {
	f := newFakeHubST().withMachine()
	f.launcherList = []proto.Launcher{{Name: "other", Agent: "dsh", Source: "zshrc"}}
	s := newTestServiceST(t, f)
	known, err := s.CheckTaskLauncher(context.Background(), "server", "other")
	if !known || err == nil {
		t.Fatalf("unsupported launcher admitted: %v %v", known, err)
	}
	if got, want := err.Error(), s.host.Models().MainChatRefusal(context.Background(), "server", "other", "").Error(); got != want {
		t.Fatalf("refusal changed: %s != %s", got, want)
	}
}

func TestTaskUnboundAntigravityKeepsRefusal(t *testing.T) {
	f := newFakeHubST().withMachine()
	f.launcherList = []proto.Launcher{{Name: "agy", Agent: "agy", Source: "zshrc"}}
	s := newTestServiceST(t, f)
	known, err := s.CheckTaskLauncher(context.Background(), "server", "agy")
	if !known || err == nil {
		t.Fatalf("unsupported launcher admitted: %v %v", known, err)
	}
	if got, want := err.Error(), s.host.Models().MainChatRefusal(context.Background(), "server", "agy", "").Error(); got != want {
		t.Fatalf("unbound refusal changed: %s != %s", got, want)
	}
}
