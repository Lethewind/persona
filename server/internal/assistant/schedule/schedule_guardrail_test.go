package schedule

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestGuardrailSkipIsConditionSkippedNotFailure(t *testing.T) {
	run := guardrailSkippedRun(ScheduleRun{Status: RunOK, Manual: false}, "weekly quota guardrail")
	if run.Status != RunSkipped || !run.ConditionSkipped {
		t.Fatalf("run = %+v, want a condition skip", run)
	}
	if run.Error != "weekly quota guardrail" {
		t.Fatalf("error = %q", run.Error)
	}
}

func TestRearmGuardrailOneOffForBoundedHold(t *testing.T) {
	until := time.Date(2026, 12, 21, 1, 10, 0, 0, time.UTC)
	oneOff := Task{ID: "follow-up", Repeat: RepeatOnce, Enabled: false, At: time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)}
	if !rearmGuardrailOneOff(&oneOff, until) {
		t.Fatal("one-off was not re-armed")
	}
	if !oneOff.Enabled || !oneOff.At.Equal(until) {
		t.Fatalf("one-off = %+v, want enabled at %s", oneOff, until)
	}

	periodic := Task{ID: "routine", Repeat: RepeatDaily, Enabled: true}
	if rearmGuardrailOneOff(&periodic, until) {
		t.Fatal("a periodic task must keep its normal cursor, not be re-armed as a one-off")
	}
}

type guardrailModelsHost struct {
	*busyModelsHost
	launcher string
}

type guardrailDevices struct{ models.DeviceLayer }

func (guardrailDevices) UsageQuotaDocuments() []devices.UsageQuotaDocument {
	doc := json.RawMessage(`{"schema":"quota/1","pools":[{"id":"example","provider":"example","pool_kind":"metered","launchers":["claude"],"guardrail":{"mode":"soft_tiered","level":"pause_background","paused_workloads":["background_routine"]}}]}`)
	return []devices.UsageQuotaDocument{devices.NewUsageQuotaDocument("example", "claude", doc, time.Now(), false)}
}
func (*guardrailModelsHost) PhysicalDeviceLayer() models.DeviceLayer { return guardrailDevices{} }
func (*guardrailModelsHost) Logf(string, ...any)                     {}
func (h *guardrailModelsHost) TaskModelOn(context.Context, string, assistantwire.ModelBinding) (assistantwire.ModelBinding, error) {
	return assistantwire.ModelBinding{Provider: models.LauncherProvider(h.launcher)}, nil
}

type guardrailRunHost struct {
	*busyScheduleHost
	mh      *guardrailModelsHost
	checked bool
}

func (*guardrailRunHost) NodeLayer() bool { return false }
func (h *guardrailRunHost) Call(ctx context.Context, machine, method string, params, out any) error {
	if method == proto.MethodRoutineCheck {
		h.checked = true
		h.mh.launcher = "claude"
		out.(*proto.RoutineCheckResult).ExitCode = 0
		return nil
	}
	return h.busyScheduleHost.Call(ctx, machine, method, params, out)
}

func TestRunTaskOnceGuardrail(t *testing.T) {
	for _, tc := range []struct {
		name                                  string
		once, manual, refresh, enabled, moved bool
	}{
		{name: "periodic skip"},
		{name: "one-off hold", once: true},
		{name: "manual run", once: true, manual: true},
		{name: "run if replaces model", refresh: true},
		{name: "concurrently enabled", once: true, enabled: true},
		{name: "concurrently moved", once: true, moved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC()
			task := Task{ID: "job", Title: "Follow up", Prompt: "Check progress", Repeat: RepeatDaily, At: now, MachineID: "mac", SessionID: "chat-1", Enabled: true}
			if tc.once {
				task.Repeat = RepeatOnce
				task.Enabled = false
			}
			c, h, b := newBusyScheduleHarness(t, task.ID, proto.Session{MachineID: "mac", SessionID: task.SessionID, Status: proto.StatusIdle, State: proto.StateIdle})
			mh := &guardrailModelsHost{busyModelsHost: &busyModelsHost{store: b.MemStore(), taskID: task.ID}, launcher: "claude"}
			host := &guardrailRunHost{busyScheduleHost: h, mh: mh}
			c.host = host
			h.models = models.New(mh)
			if tc.refresh {
				mh.launcher = "codex"
				task.RunIf = &RoutineCheck{RoutineCheckParams: proto.RoutineCheckParams{Command: "true"}}
			}
			stored := task
			if tc.moved {
				stored.At = now.Add(time.Hour)
			}
			if tc.enabled {
				stored.Enabled = true
			}
			c.sched.Tasks = []Task{stored}
			before := time.Now()
			result := c.runTaskOnce(task, now, now, tc.manual, false, 0, &scheduledDispatchTracker{ctx: t.Context()})
			if result.err != nil || !result.handled || host.checked != tc.refresh || h.pushCount() != 0 {
				t.Fatalf("handled=%t checked=%t pushes=%d err=%v", result.handled, host.checked, h.pushCount(), result.err)
			}
			if tc.manual {
				if h.sendCount() != 1 || result.sess.SessionID != task.SessionID {
					t.Fatalf("manual sends=%d session=%q", h.sendCount(), result.sess.SessionID)
				}
				return
			}
			runs := busyTaskRuns(c, task.ID)
			if h.sendCount() != 0 || h.startConvCalls.Load() != 0 {
				t.Fatal("paused task attempted delivery")
			}
			if !tc.once {
				if len(runs) != 1 || runs[0].Status != RunSkipped || !runs[0].ConditionSkipped || runs[0].Error == "" {
					t.Fatalf("expected condition skip, got %+v", runs)
				}
				return
			}
			got := c.sched.Tasks[0]
			if len(runs) != 0 {
				t.Fatalf("held task recorded a run: %+v", runs)
			}
			if tc.moved || tc.enabled {
				if got.Enabled != stored.Enabled || !got.At.Equal(stored.At) {
					t.Fatalf("overwrote edited occurrence: %+v", got)
				}
			} else if !got.Enabled || got.At.Before(before.Add(10*time.Minute)) || got.At.After(time.Now().Add(10*time.Minute)) {
				t.Fatalf("expected ten-minute hold, got %+v", got)
			}
		})
	}
}
