package schedule

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
)

type radarAckTestHost struct {
	Host
	target    string
	onLookup  func()
	denySpace bool
	snapshots int
	cas       *ackCASStore
}

type ackCASStore struct {
	platform.Store
	saved []Task
}

func (s *ackCASStore) SettingWithRevision(context.Context, string, any) (int64, bool, error) {
	return 2, true, nil
}
func (s *ackCASStore) CompareSettingRevision(_ context.Context, _ string, rev int64, value any) (int64, bool, error) {
	s.saved = cloneTasks(value.([]Task))
	return rev + 1, true, nil
}

func (h *radarAckTestHost) Store() platform.Store {
	if h.cas != nil {
		return h.cas
	}
	return nil
}
func (h *radarAckTestHost) Publish(context.Context)               {}
func (h *radarAckTestHost) Event(context.Context, map[string]any) {}
func (h *radarAckTestHost) SnapshotOld()                          { h.snapshots++ }
func (h *radarAckTestHost) SelfSpace(context.Context, string) (string, bool) {
	return "space_example", true
}
func (h *radarAckTestHost) CrossSpaceDenied(context.Context, string, string) bool {
	return h.denySpace
}
func (h *radarAckTestHost) ScheduleFailureTarget(context.Context, Task) (string, bool) {
	if h.onLookup != nil {
		h.onLookup()
	}
	return h.target, true
}

func TestRoutineToolAcknowledgesAlertWithAudit(t *testing.T) {
	occurred := time.Date(2030, 1, 2, 4, 0, 0, 0, time.UTC)
	now := occurred.Add(time.Hour)
	host := &radarAckTestHost{target: "conv_supervisor"}
	component := &Component{host: host}
	component.sched.Loaded = true
	component.sched.Tasks = []Task{{ID: "routine_ack", Title: "Example", Enabled: true}}
	component.sched.now = func() time.Time { return now }

	alertID := string(RadarAlertFailure) + ":" + strconv.FormatInt(occurred.Unix(), 10)
	args := []byte(`{"id":"routine_ack","ack_alert":"` + alertID + `","ack_note":"resolved through the replacement run"}`)
	if _, err := component.ToolScheduleRoutine(context.Background(), "machine_example", "conv_other", args); err == nil {
		t.Fatal("a non-supervisor conversation acknowledged the alert")
	}
	out, err := component.ToolScheduleRoutine(context.Background(), "machine_example", "conv_supervisor", args)
	if err != nil || out == "" {
		t.Fatalf("acknowledge: %q %v", out, err)
	}
	ack := component.sched.Tasks[0].RadarFailureAck
	if ack == nil || ack.By != "conv_supervisor" || !ack.At.Equal(now) ||
		!ack.AlertAt.Equal(occurred) || ack.Note != "resolved through the replacement run" {
		t.Fatalf("persisted ack=%+v", ack)
	}
	if host.snapshots != 1 {
		t.Fatalf("live snapshot invalidations=%d, want 1", host.snapshots)
	}
}

func newRadarAckComponent(target string) (*Component, *radarAckTestHost) {
	host := &radarAckTestHost{target: target}
	component := &Component{host: host}
	component.sched.Loaded = true
	component.sched.Tasks = []Task{{ID: "routine_ack", Title: "Example", Enabled: true}}
	component.sched.now = func() time.Time { return time.Date(2030, 1, 2, 5, 0, 0, 0, time.UTC) }
	return component, host
}

func TestRoutineToolAckArgumentAndSpaceGuards(t *testing.T) {
	alertID := "failure:1893556800"
	for _, tc := range []struct {
		name string
		args string
	}{
		{"mixed edit", `{"id":"routine_ack","ack_alert":"` + alertID + `","enabled":false}`},
		{"note alone", `{"id":"routine_ack","ack_note":"done"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			component, _ := newRadarAckComponent("conv_supervisor")
			if _, err := component.ToolScheduleRoutine(context.Background(), "machine_example", "conv_supervisor", []byte(tc.args)); err == nil {
				t.Fatal("invalid acknowledgement was accepted")
			}
			if component.sched.Tasks[0].RadarFailureAck != nil || !component.sched.Tasks[0].Enabled {
				t.Fatal("rejected acknowledgement changed the task")
			}
		})
	}
	component, host := newRadarAckComponent("conv_supervisor")
	host.denySpace = true
	args := []byte(`{"id":"routine_ack","ack_alert":"` + alertID + `"}`)
	if _, err := component.ToolScheduleRoutine(context.Background(), "machine_example", "conv_supervisor", args); err == nil {
		t.Fatal("cross-space acknowledgement was accepted")
	}
	if component.sched.Tasks[0].RadarFailureAck != nil {
		t.Fatal("cross-space acknowledgement persisted")
	}
}

func TestRoutineToolAcknowledgementUsesTaskCAS(t *testing.T) {
	component, host := newRadarAckComponent("conv_supervisor")
	host.cas = &ackCASStore{}
	component.sched.tasksRev = 7
	args := []byte(`{"id":"routine_ack","ack_alert":"missed:1893556800"}`)
	if _, err := component.ToolScheduleRoutine(context.Background(), "machine_example", "conv_supervisor", args); err != nil {
		t.Fatal(err)
	}
	if len(host.cas.saved) != 1 || host.cas.saved[0].RadarMissedAck == nil || component.sched.tasksRev != 8 {
		t.Fatalf("CAS saved=%+v rev=%d", host.cas.saved, component.sched.tasksRev)
	}
}

func TestTaskEditRuntimePreservesRadarAcks(t *testing.T) {
	ack := &RadarAck{At: time.Date(2030, 1, 2, 5, 0, 0, 0, time.UTC), AlertAt: time.Date(2030, 1, 2, 4, 0, 0, 0, time.UTC)}
	before := Task{ID: "routine_ack", Title: "Example", RadarFailureAck: ack}
	current := before
	edited := before
	if err := MergeTaskEditRuntime(&edited, before, current); err != nil {
		t.Fatal(err)
	}
	if edited.RadarFailureAck != ack || taskEditConfig(before).RadarFailureAck != nil {
		t.Fatalf("ack was not treated as preserved runtime state: %+v", edited.RadarFailureAck)
	}
}

func TestRoutineToolAcknowledgesMissedOccurrence(t *testing.T) {
	component, _ := newRadarAckComponent("conv_supervisor")
	args := []byte(`{"id":"routine_ack","ack_alert":"missed:1893556800"}`)
	if _, err := component.ToolScheduleRoutine(context.Background(), "machine_example", "conv_supervisor", args); err != nil {
		t.Fatal(err)
	}
	if component.sched.Tasks[0].RadarMissedAck == nil || component.sched.Tasks[0].RadarFailureAck != nil {
		t.Fatalf("wrong ack category: %+v", component.sched.Tasks[0])
	}
}

func TestRoutineToolAckRechecksBindingAfterUnlockedLookup(t *testing.T) {
	for _, field := range []string{"todo", "space", "machine", "session", "deleted"} {
		t.Run(field, func(t *testing.T) {
			component, host := newRadarAckComponent("conv_supervisor")
			host.onLookup = func() {
				sc := &component.sched
				if !sc.Mu.TryLock() {
					t.Fatal("supervisor lookup held the schedule lock")
				}
				defer sc.Mu.Unlock()
				switch field {
				case "todo":
					sc.Tasks[0].TodoID = "new_task"
				case "space":
					sc.Tasks[0].Space = "other_space"
				case "machine":
					sc.Tasks[0].MachineID = "other_machine"
				case "session":
					sc.Tasks[0].SessionID = "other_session"
				case "deleted":
					sc.Tasks = nil
				}
			}
			args := []byte(`{"id":"routine_ack","ack_alert":"missed:1893556800"}`)
			_, err := component.ToolScheduleRoutine(t.Context(), "machine_example", "conv_supervisor", args)
			if err != errTaskStateChanged || host.snapshots != 0 || len(component.sched.Tasks) > 0 && component.sched.Tasks[0].RadarMissedAck != nil {
				t.Fatalf("stale lookup committed an acknowledgement: %v %+v", err, component.sched.Tasks)
			}
		})
	}
}
