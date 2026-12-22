package signals

import (
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
)

type readRefusal struct {
	Reason           string    `json:"reason"`
	RetryAt          time.Time `json:"retry_at,omitzero"` // zero waits for a change to the listed source
	Updated          time.Time `json:"updated,omitzero"`
	Started          time.Time `json:"started,omitzero"`
	Manager          string    `json:"manager,omitempty"`
	ExecutionMachine string    `json:"execution_machine_id,omitempty"`
	Rev              int64     `json:"rev,omitempty"`
	SourceKind       string    `json:"source_kind,omitempty"`
	Live             bool      `json:"live,omitempty"`
}

func (r readRefusal) shouldSkip(s hubapi.Session, live bool, now time.Time) bool {
	return r.Reason != "" && (r.RetryAt.IsZero() || now.Before(r.RetryAt)) &&
		r.Updated.Equal(s.Updated) && r.Started.Equal(s.Started) && r.Manager == s.Manager &&
		r.ExecutionMachine == s.ExecutionMachine && r.Rev == s.Rev && r.SourceKind == s.SourceKind && r.Live == live
}

func (sd *side) recordReadRefusal(ref string, s hubapi.Session, live bool, reason string, permanent bool, now time.Time) {
	r := readRefusal{Reason: reason, Updated: s.Updated, Started: s.Started, Manager: s.Manager,
		ExecutionMachine: s.ExecutionMachine, Rev: s.Rev, SourceKind: s.SourceKind, Live: live}
	if !permanent {
		delay := 5 * time.Minute
		if reason == "identity_conflict" || reason == "not_found" {
			delay = time.Hour
		}
		r.RetryAt = now.Add(delay)
	}
	if sd.ReadRefusals == nil {
		sd.ReadRefusals = map[string]readRefusal{}
	}
	sd.ReadRefusals[ref] = r
}
