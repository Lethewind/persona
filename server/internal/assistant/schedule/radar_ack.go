package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule/radarview"
)

// ackRadarAlert explicitly clears the task's current alert of one kind. Only its responsible supervisor may do so;
// the actor, time and displayed occurrence stay on the task for audit. Later occurrences stay visible because
// radarview compares against AlertAt, not the wall-clock acknowledgement time.
func (s *Component) ackRadarAlert(ctx context.Context, self string, args json.RawMessage) (string, error) {
	taskID, note, kind, occurrence, err := radarview.ParseAckArgs(args)
	if err != nil {
		return "", err
	}
	now := s.scheduleNow()
	if occurrence.After(now.Add(5 * time.Minute)) {
		return "", errors.New("ack_alert occurrence is in the future")
	}
	callerSpace, _ := s.host.SelfSpace(ctx, self)
	// Resolve the supervisor without the schedule lock, then reject a concurrent rebind or space change.
	task, ok := s.PeekTask(ctx, taskID)
	if !ok {
		return "", errTaskNotFound
	}
	if s.host.CrossSpaceDenied(ctx, callerSpace, task.Space) {
		return "", errors.New("this routine belongs to another space")
	}
	if target, ok := s.host.ScheduleFailureTarget(ctx, task); !ok || target == "" || target != self {
		return "", errors.New("only the supervisor responsible for this routine may acknowledge its alert")
	}
	sc, err := s.LockedSchedule(ctx)
	if err != nil {
		return "", err
	}
	index := sc.IndexLocked(taskID)
	if index < 0 || !reflect.DeepEqual(taskEditConfig(task), taskEditConfig(sc.Tasks[index])) {
		sc.Mu.Unlock()
		return "", errTaskStateChanged
	}
	tasks := cloneTasks(sc.Tasks)
	ack := radarview.NewAck(occurrence, now, self, note)
	if kind == RadarAlertMissed {
		tasks[index].RadarMissedAck = ack
	} else {
		tasks[index].RadarFailureAck = ack
	}
	err = s.SaveLocked(sc, tasks)
	sc.Mu.Unlock()
	if err != nil {
		return "", err
	}
	s.host.SnapshotOld()
	s.BroadcastSchedule()
	return "The current radar alert is acknowledged and cleared. A later occurrence can still alert.", nil
}
