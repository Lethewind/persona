package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskInputContextUsesDraftExecutionWithoutSaving(t *testing.T) {
	f := newFakeHubST().withMachine()
	f.sessions["remote"] = nil
	f.zshrc = map[string][]proto.Launcher{"remote": {{Name: "codex", Agent: "codex"}}}
	f.answerNode("assistant.directory", func(machine string, raw json.RawMessage) (any, error) {
		if machine != "remote" {
			t.Fatalf("directory checked on %s", machine)
		}
		return map[string]any{"cwd": "/work/project"}, nil
	})
	f.answerNode("assistant.content", func(string, json.RawMessage) (any, error) { return map[string]bool{"valid": true}, nil })
	var catalog map[string]any
	f.answerNode("skills.list", func(machine string, raw json.RawMessage) (any, error) {
		if machine != "remote" {
			t.Fatalf("catalog on %s", machine)
		}
		_ = json.Unmarshal(raw, &catalog)
		return assistantskills.Catalog{Version: 1, Complete: true}, nil
	})
	s := newTestServiceST(t, f)
	setTasks(s)
	r := request(s, "POST", "/api/v1/assistant/tasks/input-context", `{"launcher":"codex","model":"test-model","execution_machine_id":"remote","cwd":"/work/project","catalog":true}`)
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"task_input":true`) || !strings.Contains(r.Body.String(), `"machine_id":"remote"`) || catalog["cwd"] != "/work/project" || catalog["launcher"] != "codex" {
		t.Fatalf("context: %d %s %+v", r.Code, r.Body.String(), catalog)
	}
	if len(s.TasksView(context.Background(), nil)) != 0 {
		t.Fatal("discovery saved a task")
	}
	b, _ := s.host.Models().ModelRecord(context.Background(), "task.__input_draft")
	if b.Revision != 0 {
		t.Fatal("discovery saved a model override")
	}
}

// Reject invalid task routing before looking up the execution environment on the node.
func TestTaskInputContextBadRouting(t *testing.T) {
	s := newTestServiceST(t, newFakeHubST().withMachine())
	setTasks(s)
	for _, body := range []string{`{"topic_policy":"sometimes"}`, `{"topic_policy":1}`, `{"delivery":{"channel":"feishu","chat_id":"oc bad"}}`} {
		if w := request(s, "POST", "/api/v1/assistant/tasks/input-context", body); w.Code != 400 {
			t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
}

func TestTaskInputToolCannotChangeApprovedRun(t *testing.T) {
	s := newStorelessST(t, newFakeHubST())
	task := Task{ID: "job", Title: "Review", Prompt: "Example selection", PromptSelections: true, Repeat: RepeatDaily, Time: "12:00", Enabled: true, Until: time.Now().Add(-time.Hour)}
	setTasks(s, task)
	for _, edit := range []struct {
		field string
		value any
	}{
		{"title", "Updated"},
		{"time", "13:00"},
		{"model", "different-model"},
		{"fresh_each_run", true},
		{"inbox", "every"},
	} {
		t.Run(edit.field, func(t *testing.T) {
			args, _ := json.Marshal(map[string]any{"id": task.ID, edit.field: edit.value})
			if _, err := s.ToolScheduleRoutine(t.Context(), "server", "", args); !errors.Is(err, ErrTaskSelectionsOwner) {
				t.Fatalf("task run settings require owner authorization, got %v", err)
			}
			kept, _ := taskByID(s, task.ID)
			if kept.Title != task.Title || kept.Time != task.Time || !kept.PromptSelections {
				t.Fatal("refused edit changed the task")
			}
		})
	}
	if _, err := s.ToolScheduleRoutine(t.Context(), "server", "", json.RawMessage(`{"id":"job","enabled":false}`)); err != nil {
		t.Fatal(err)
	}
	disabled, _ := taskByID(s, task.ID)
	if disabled.Enabled || !disabled.PromptSelections || !disabled.Until.Equal(task.Until) {
		t.Fatal("disabling the task changed the approved run settings")
	}
	if _, err := s.ToolScheduleRoutine(t.Context(), "server", "", json.RawMessage(`{"id":"job","enabled":true}`)); !errors.Is(err, ErrTaskSelectionsOwner) {
		t.Fatalf("reactivation requires owner authorization, got %v", err)
	}
	// This is the last model-write check after the schedule lock was released.
	// The owner may have saved selections in between those operations.
	inherit := ""
	if err := s.SetTaskModel(t.Context(), task.ID, &inherit, nil, nil); !errors.Is(err, ErrTaskSelectionsOwner) {
		t.Fatalf("late model write was not refused: %v", err)
	}
}

func TestTaskInputOwnerMetadataKeepsSelections(t *testing.T) {
	f := newFakeHubST().withMachine()
	s := newTestServiceST(t, f)
	task := Task{ID: "job", Title: "Review", Prompt: `<persona-context kind="skill" ref="example">Example</persona-context>` + "\n\nReview notes",
		PromptSelections: true, Repeat: RepeatDaily, Time: "12:00", Enabled: true}
	setTasks(s, task)
	f.answerNode("assistant.directory", func(string, json.RawMessage) (any, error) {
		return map[string]string{"cwd": "/work/project"}, nil
	})
	f.answerNode("assistant.content", func(string, json.RawMessage) (any, error) { return map[string]bool{"valid": true}, nil })

	updates := []struct {
		name string
		path string
		body any
	}{
		{"existing client", "/api/v1/assistant/routines", map[string]any{"routines": []Task{task}}},
		{"omitted prompt", "/api/v1/assistant/tasks/" + task.ID, map[string]any{"title": "Updated", "repeat": task.Repeat, "time": task.Time, "enabled": true}},
	}
	for _, update := range updates {
		t.Run(update.name, func(t *testing.T) {
			body, _ := json.Marshal(update.body)
			r := request(s, "PUT", update.path, string(body))
			kept, _ := taskByID(s, task.ID)
			if r.Code != 200 || kept.Prompt != task.Prompt || !kept.PromptSelections {
				t.Fatalf("metadata edit lost the owner's selections: %d %s", r.Code, r.Body.String())
			}
		})
	}
}

func TestTaskInputPauseKeepsSourceConversation(t *testing.T) {
	f := newFakeHubST().withMachine()
	s := newTestServiceST(t, f)
	f.setDevices(assistantwire.Device{ID: "server", Online: false})
	setSettingsST(s, func(settings *settingsST) { settings.Main = "source" })
	task := Task{ID: "job", Title: "Review", Prompt: `<persona-context kind="skill" ref="review">Review</persona-context>` + "\n\nReview notes",
		PromptSelections: true, Enabled: true, Repeat: RepeatDaily, Time: "12:00", MachineID: "server", SessionID: "source"}
	setTasks(s, task)
	if !s.MayBeMain(t.Context(), task.SessionID) {
		t.Fatal("the fixture must be unable to exclude the source from main chat")
	}
	r := request(s, "PUT", "/api/v1/assistant/tasks/job", `{"enabled":false}`)
	kept, _ := taskByID(s, task.ID)
	if r.Code != 200 || kept.Enabled || kept.SessionID != task.SessionID || !kept.PromptSelections {
		t.Fatalf("pause changed the selected task's source: %d %s; stored %+v", r.Code, r.Body, kept)
	}
}

func TestTaskInputDiscoveryNeedsTargetAcknowledgement(t *testing.T) {
	f := newFakeHubST().withMachine()
	s := newTestServiceST(t, f)
	setTasks(s)
	f.answerNode("assistant.content", func(string, json.RawMessage) (any, error) { return map[string]bool{}, nil })
	f.answerNode("skills.list", func(string, json.RawMessage) (any, error) {
		t.Fatal("discovery exposed a catalog without scheduled-input support")
		return nil, nil
	})
	for _, catalog := range []bool{false, true} {
		payload, _ := json.Marshal(map[string]any{"catalog": catalog, "cwd": "/work/project"})
		w := request(s, "POST", "/api/v1/assistant/tasks/input-context", string(payload))
		var reply struct {
			Execution  TaskExecution
			TaskInput  *bool  `json:"task_input"`
			InputError string `json:"input_error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &reply); w.Code != 200 || err != nil || reply.TaskInput == nil || *reply.TaskInput || !strings.Contains(reply.InputError, "Persona") || reply.Execution.MachineID != "server" {
			t.Fatalf("discovery did not explain the unavailable picker: %d %s", w.Code, w.Body.String())
		}
	}
	w := request(s, "POST", "/api/v1/assistant/tasks", `{"title":"Ordinary","prompt":"Check notes","repeat":"interval","every_minutes":30}`)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
}
