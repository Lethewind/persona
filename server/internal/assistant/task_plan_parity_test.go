//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol/plancheck"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskPlanSchemaStructAndDocParity(t *testing.T) {
	plancheck.Check(t, prompts.Tool("task_plan").InputSchema, reflect.TypeFor[planTaskIn](), reflect.TypeFor[TaskDistinctFrom](), machineFixed, machineFlexible, ownerStepMoney, ownerStepOutward, ownerStepIrreversible,
		func(v string) bool { return (&PlanTask{MachinePolicy: v}).normalizeMachinePolicy() == nil },
		func(v string) bool { return (&PlanTask{Role: v}).checkRole(false) == nil }, validOwnerStep, func(v string) bool { _, err := todoAudience(v); return err == nil })
}
func TestDispatchPlanTypeRoundTrip(t *testing.T) {
	plancheck.PlanTypes(t, prompts.Tool("task_plan").InputSchema, func(input string) (string, string, string) {
		var in planTaskIn
		if err := json.Unmarshal([]byte(input), &in); err != nil {
			t.Fatal(err)
		}
		in.PlanTask.TodoID = "t"
		p := planFromRow(db.TaskPlanRow{ID: "p", State: planStarted, Tasks: marshalPlanTasks([]PlanTask{in.PlanTask})})
		task := p.Tasks[0]
		task.planID = p.ID
		kindOf := func(p *TaskPlan, t *PlanTask) string {
			return dispatchcontrol.PlanKindOf(p.State, p.ID, t.planID, t.planIndex, t.TodoID, t.TaskType, p.Tasks[t.planIndex].TodoID, p.Tasks[t.planIndex].TaskType)
		}
		got := kindOf(p, &task)
		task.TaskType = "visual"
		return got, task.Tier, kindOf(p, &task)
	})
}
func TestDispatchOutcomesSwitchIndependent(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	setSettings(t, s, func(v *Settings) { v.Main = "main-1"; v.MachineID = "server" })
	plancheck.UsageSwitch(t, func(body string, targeted bool) (int, []byte) {
		rec := putAssistantSettingsReq(s, body, targeted)
		return rec.Code, rec.Body.Bytes()
	})
	if _, err := s.setDispatchMode(t.Context(), json.RawMessage(`{"mode":"live","projects":["p"],"provider":"dispatch-policy"}`)); err != nil {
		t.Fatalf("production now prepares whitelisted live mode: %v", err)
	}
}

type dispatchReportStore struct {
	*memStore
	plancheck.SampleCAS
}

func (s dispatchReportStore) ReadTodoRun(context.Context, string) (db.TodoRun, error) {
	return db.TodoRun{RunEpoch: 1}, nil
}
func TestDispatchRealSupervisionReports(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	m := memStoreOf(map[string][]byte{"assistant.dispatch_mode": []byte(`{"mode":"shadow","provider":"dispatch-policy"}`)})
	st := dispatchReportStore{m, plancheck.NewSampleCAS(m.Setting, m.PutSetting)}
	s.setStore(func() Store { return st })
	a := todo.Agents[0]
	start := time.Now().UTC()
	for i := 0; i < 3; i++ {
		current, _ := s.todoNow(todo.ID)
		if _, err := s.reportNow(t.Context(), current, a.MachineID, a.SessionID, upReportProgress, "same private finding", nil, 1, 3, start.Add(time.Duration(i)*time.Second), true); err != nil {
			t.Fatal(err)
		}
	}
	var items []proto.Item
	s.devs = &devicesOver{Devices: newFleetDevs(), callNode: func(_ context.Context, id, method string, _ json.RawMessage) (json.RawMessage, error) {
		if id != a.MachineID || method != DeviceSessionItems {
			return nil, ErrNoDevice
		}
		return json.Marshal(SessionItems{SessionID: a.SessionID, Items: items})
	}}
	plancheck.Settled(t, start, dispatchcontrol.Digest, func() (string, error) { return dispatchcontrol.Samples(t.Context(), st) }, func(page []proto.Item) {
		items = page
		s.observeSettledToolItems(t.Context(), a.MachineID, a.SessionID)
	})
	current, _ := s.todoNow(todo.ID)
	if current.Supervision.Round != 0 || len(current.Agents) != 1 || current.Agents[0].SessionID != a.SessionID || current.WaitState != nil {
		t.Fatal("observation changed execution")
	}
}
