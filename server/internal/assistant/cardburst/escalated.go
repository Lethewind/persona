package cardburst

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Why only the owner can decide (task_review why_owner).
const (
	WhyIrreversible  = "irreversible"
	WhyVisible       = "visible_to_others"
	WhyPriority      = "priority"
	WhyAcceptance    = "acceptance"
	WhyOnlyOwnerKnow = "only_owner_knows"
)

// WhyOwners lists all known task_review why_owner values.
var WhyOwners = []string{WhyIrreversible, WhyVisible, WhyPriority, WhyAcceptance, WhyOnlyOwnerKnow}

var quietPushWhys = []string{WhyIrreversible, WhyVisible, WhyOnlyOwnerKnow}

// EscalateLevel picks P0 or P1 for ask_escalate based on why_owner and explicit p0.
func EscalateLevel(why string, p0 bool) string {
	if p0 || slices.Contains(quietPushWhys, why) {
		return assistantwire.LevelP0
	}
	return assistantwire.LevelP1
}

// DecisionPushLevel picks P1 for priority choices and P0 for everything else.
func DecisionPushLevel(why string) string {
	if why == WhyPriority {
		return assistantwire.LevelP1
	}
	return assistantwire.LevelP0
}

type persistedEscalatedCard struct {
	Todo     string    `json:"todo,omitempty"`
	At       time.Time `json:"at"`
	Explicit bool      `json:"explicit,omitempty"`
	Level    string    `json:"level,omitempty"`
	Key      string    `json:"key,omitempty"`
	WhyOwner string    `json:"why_owner,omitempty"`
	InApp    bool      `json:"in_app,omitempty"`
}

type persistedEscalatedState struct {
	IDs          map[string]persistedEscalatedCard `json:"ids,omitempty"`
	Fingerprints map[string]time.Time              `json:"fingerprints,omitempty"`
}

// EscalatedSnapshot wraps serialized persisted escalation state without exporting struct fields.
type EscalatedSnapshot struct{ state persistedEscalatedState }

// MarshalJSON implements json.Marshaler for EscalatedSnapshot.
func (s EscalatedSnapshot) MarshalJSON() ([]byte, error) { return json.Marshal(s.state) }

// UnmarshalJSON implements json.Unmarshaler for EscalatedSnapshot.
func (s *EscalatedSnapshot) UnmarshalJSON(data []byte) error {
	return json.Unmarshal(data, &s.state)
}

// RestoreEscalated filters unexpired persisted escalated IDs and fingerprints into dst maps.
func RestoreEscalated(stored EscalatedSnapshot, now time.Time, keep, fpKeep time.Duration, hasID func(string) bool, putID func(id, todo string, at time.Time, explicit bool, level, key, whyOwner string, inApp bool), hasFP func(string) bool, putFP func(string, time.Time)) {
	for id, c := range stored.state.IDs {
		if now.Sub(c.At) <= keep && !hasID(id) {
			explicit := c.Explicit || !c.InApp && (c.Level != "" || c.Key != "" || c.WhyOwner != "" || c.Todo != "")
			putID(id, c.Todo, c.At, explicit, c.Level, c.Key, c.WhyOwner, c.InApp)
		}
	}
	for fp, at := range stored.state.Fingerprints {
		if now.Sub(at) <= fpKeep && !hasFP(fp) {
			putFP(fp, at)
		}
	}
}

// PruneAndSnapshotEscalated prunes expired IDs/fingerprints and builds a persistence snapshot.
func PruneAndSnapshotEscalated(now time.Time, keep, fpKeep time.Duration, idCount, fpCount int, walkIDs func(func(id, todo string, at time.Time, explicit bool, level, key, whyOwner string, inApp bool) bool), walkFPs func(func(string, time.Time) bool)) EscalatedSnapshot {
	snap := persistedEscalatedState{}
	walkIDs(func(id, todo string, at time.Time, explicit bool, level, key, whyOwner string, inApp bool) bool {
		if now.Sub(at) > keep {
			return false
		}
		if snap.IDs == nil {
			snap.IDs = make(map[string]persistedEscalatedCard, idCount)
		}
		snap.IDs[id] = persistedEscalatedCard{Todo: todo, At: at, Explicit: explicit, Level: level, Key: key, WhyOwner: whyOwner, InApp: inApp}
		return true
	})
	walkFPs(func(fp string, at time.Time) bool {
		if now.Sub(at) > fpKeep {
			return false
		}
		if snap.Fingerprints == nil {
			snap.Fingerprints = make(map[string]time.Time, fpCount)
		}
		snap.Fingerprints[fp] = at
		return true
	})
	return EscalatedSnapshot{state: snap}
}
