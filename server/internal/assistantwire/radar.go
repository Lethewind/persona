package assistantwire

import (
	"context"
	"time"
)

// MatterWakeOptions resolves supervisor display and privacy facts when a
// matter wake entry is rendered. It is a wire-shaped argument record kept in
// the contract package so application packages do not add exported records.
type MatterWakeOptions struct {
	Web   string
	Name  func(string) string
	Route func(context.Context, string) (main, parent string, private, allowed bool)
}

type RadarTaskID string
type RadarTodoID string
type RadarMachineID string

// RadarAlertKind is the closed set of schedule radar alert categories.
type RadarAlertKind string

const (
	// RadarAlertFailure is a scheduled execution that started and failed.
	RadarAlertFailure RadarAlertKind = "failure"
	// RadarAlertMissed is an expected occurrence that never started.
	RadarAlertMissed RadarAlertKind = "missed"
)

// Valid reports whether k is a known alert category.
func (k RadarAlertKind) Valid() bool {
	return k == RadarAlertFailure || k == RadarAlertMissed
}

// ScheduleRadarFailure is one unresolved scheduled execution failure or missed occurrence.
type ScheduleRadarFailure struct {
	TaskID               RadarTaskID
	TodoID               RadarTodoID
	Title, Owner, Origin string
	MachineID            RadarMachineID
	Kind                 RadarAlertKind
	Reason               string
	At                   time.Time
	Count                int
}

// ScheduleRadarAck is the supervisor's explicit confirmation that the alerts of one kind visible at AlertAt are
// resolved. AlertAt bounds the cleared occurrences. At records when the supervisor acted.
type ScheduleRadarAck struct {
	At      time.Time `json:"at"`
	By      string    `json:"by,omitempty"`
	AlertAt time.Time `json:"alert_at,omitempty"`
	Note    string    `json:"note,omitempty"`
}

// ScheduleRadarTodo is the linked-to-do evidence needed to recognize takeover.
type ScheduleRadarTodo struct {
	ID                        RadarTodoID
	Title, Origin, Supervisor string
	Done                      bool
	FollowedUpAt, ResumedAt   *time.Time
	ProgressAt                *time.Time
}

// ScheduleRadarLinks builds the same deep links as the assistant.
type ScheduleRadarLinks struct {
	Todo         func(id string) string
	Conversation func(machine, id string) string
	Name         func(id string) string
}
