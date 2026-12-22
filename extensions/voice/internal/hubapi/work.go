package hubapi

import (
	"bytes"
	"encoding/json"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/wireids"
	"time"
)

// Work phases (WorkState.Phase) and what a blocked session waits on (WorkState.On), docs/assistant/agent-work.md.
const (
	WorkWorking WorkPhase = "working"
	WorkBlocked WorkPhase = "blocked"
	WorkDone    WorkPhase = "done"

	WaitUser      = "user"      // a decision, an answer, a link to open: the hub makes a card for it
	WaitAgent     = "agent"     // another agent finishing: the hub wakes this one when it stops
	WaitExternal  = "external"  // a deploy, CI, a review, a time: the hub wakes it to check
	WaitTransient = "transient" // the model service failed for a moment: the hub sends "Continue"
)

// WorkPhase is a session's work phase. Unknown values remain raw strings on JSON round-trips.
type WorkPhase string

// Valid reports whether p is one of WorkPhases.
func (p WorkPhase) Valid() bool {
	switch p {
	case WorkWorking, WorkBlocked, WorkDone:
		return true
	default:
		return false
	}
}

// WorkState is a session's work state (Session.Work). Besides the hub's turn triage, the same object carries the
// unified conversation-work counts (#29846): the todos, native subagents, workflows and child sessions that belong to
// the conversation. A row with no triage state keeps Phase empty and carries only those counts.
type WorkState struct {
	Phase WorkPhase `json:"phase"`
	// Running, NeedsYou, Failed and DoneRecent summarize the conversation's child work, regardless of whether it came
	// from a managed todo or a runtime-native background agent. DoneRecent counts units that finished within the
	// manager's 24-hour window. They are optional and omitted when zero, so older hubs and clients stay compatible.
	Running int    `json:"running,omitempty"`
	Failed  int    `json:"failed,omitempty"`
	On      string `json:"on,omitempty"`
	// Line is one line for the lists: the conclusion when done, what it waits for when blocked.
	Line string `json:"line,omitempty"`
	// Wait / Then: what it waits for and what it will do then (agent, external).
	Wait string `json:"wait,omitempty"`
	// WakeAt is when the hub acts next on its own: sends "Continue" (transient) or wakes it to check (external, agent).
	WakeAt time.Time `json:"wake_at,omitzero"`
	// ResetsAt: the wait is for a subscription usage limit to reset (on external), at this time
	// (Session.TurnErrorResetsAt). The agent goes on after it by itself when its CLI said so, else the hub continues it
	// (WakeAt, under the auto_continue switch); on user, the card after the continues the limit kept refusing.
	ResetsAt time.Time  `json:"resets_at,omitzero"`
	Max      int        `json:"max,omitempty"`
	Agent    *WorkAgent `json:"agent,omitempty"` // the agent it waits for (on agent)
	// RetiredAt marks a todo retirement; RetiredTurnAt is the stopped turn as
	// reported by its node, when it could be read at retirement.
	RetiredAt     time.Time `json:"retired_at,omitzero"`
	RetiredTurnAt time.Time `json:"retired_turn_at,omitzero"`
	// Questions are what the user is to decide (on user), as the card asks them.
	Questions []Question `json:"questions,omitempty"`
	// TurnAt is the end of the turn this state is about (the session's updated_at then); At when it was found, By how:
	// "rule" or "model".
	TurnAt time.Time `json:"turn_at,omitzero"`
	At     time.Time `json:"at,omitzero"`
	By     string    `json:"by,omitempty"`
}

// workTime gives a zero time the same null-clearing behavior a *time.Time had.
type workTime struct {
	time.Time
}

// UnmarshalJSON clears t for null, decodes timestamps, and otherwise preserves the standard time.Time behavior.
func (t *workTime) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		t.Time = time.Time{}
		return nil
	}
	return t.Time.UnmarshalJSON(data)
}

// UnmarshalJSON preserves absent timestamp fields when a WorkState is reused and clears explicit null values.
func (w *WorkState) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	type plain WorkState
	decoded := struct {
		WakeAt        workTime `json:"wake_at"`
		ResetsAt      workTime `json:"resets_at"`
		RetiredAt     workTime `json:"retired_at"`
		RetiredTurnAt workTime `json:"retired_turn_at"`
		*plain
	}{
		WakeAt:        workTime{Time: w.WakeAt},
		ResetsAt:      workTime{Time: w.ResetsAt},
		RetiredAt:     workTime{Time: w.RetiredAt},
		RetiredTurnAt: workTime{Time: w.RetiredTurnAt},
		plain:         (*plain)(w),
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	w.WakeAt = decoded.WakeAt.Time
	w.ResetsAt = decoded.ResetsAt.Time
	w.RetiredAt = decoded.RetiredAt.Time
	w.RetiredTurnAt = decoded.RetiredTurnAt.Time
	return nil
}

// WorkAgent names another agent (WorkState.Agent).
type WorkAgent struct {
	MachineID wireids.MachineID `json:"machine_id"`
	SessionID wireids.SessionID `json:"session_id"`
	Label     string            `json:"label,omitempty"`
}
