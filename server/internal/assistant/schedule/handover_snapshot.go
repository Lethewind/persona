package schedule

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"
)

const (
	scheduleHandoverVersion = 1
	scheduleHandoverMaxKeys = 1024
	scheduleHandoverMaxAge  = 24 * time.Hour
)

type scheduleHandoverDeletion struct {
	Session string    `json:"session"`
	At      time.Time `json:"at"`
}

type scheduleHandoverRound struct {
	Task     string    `json:"task"`
	Run      string    `json:"run,omitempty"`
	At       time.Time `json:"at"`
	Basis    string    `json:"basis,omitempty"`
	Label    string    `json:"label,omitempty"`
	Briefing bool      `json:"briefing,omitempty"`
}

type scheduleHandoverV1 struct {
	Held        map[string]time.Time                `json:"held,omitempty"`
	DeletedBy   map[string]scheduleHandoverDeletion `json:"deleted_by,omitempty"`
	Clean       map[string]string                   `json:"clean,omitempty"`
	Rounds      map[string][]scheduleHandoverRound  `json:"rounds,omitempty"`
	WaitTold    map[string]string                   `json:"wait_told,omitempty"`
	EndedRounds map[string]time.Time                `json:"ended_rounds,omitempty"`
}

// HandoverSnapshot captures the scheduler's bounded Class-C in-memory holds, deletion attribution,
// clean-round marks, active rounds, wait-told ledger, and ended-round timestamps.
func (c *Component) HandoverSnapshot(_ context.Context) (int, []byte, error) {
	if c == nil {
		return scheduleHandoverVersion, []byte("{}"), nil
	}
	now := time.Now()
	if c.sched.now != nil {
		now = c.sched.now()
	}
	cutoff := now.Add(-scheduleHandoverMaxAge)
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()

	snap := scheduleHandoverV1{}
	if len(c.sched.held) > 0 {
		snap.Held = make(map[string]time.Time)
		for _, k := range slices.Sorted(maps.Keys(c.sched.held)) {
			if len(snap.Held) >= scheduleHandoverMaxKeys {
				break
			}
			if until := c.sched.held[k]; until.After(now) {
				snap.Held[k] = until.UTC()
			}
		}
	}
	if len(c.sched.deletedBy) > 0 {
		snap.DeletedBy = make(map[string]scheduleHandoverDeletion)
		for _, k := range slices.Sorted(maps.Keys(c.sched.deletedBy)) {
			if len(snap.DeletedBy) >= scheduleHandoverMaxKeys {
				break
			}
			d := c.sched.deletedBy[k]
			if d.session != "" && !d.at.Before(cutoff) {
				snap.DeletedBy[k] = scheduleHandoverDeletion{Session: d.session, At: d.at.UTC()}
			}
		}
	}
	if len(c.sched.Clean) > 0 {
		snap.Clean = make(map[string]string)
		for _, k := range slices.Sorted(maps.Keys(c.sched.Clean)) {
			if len(snap.Clean) >= scheduleHandoverMaxKeys {
				break
			}
			if v := c.sched.Clean[k]; v != "" {
				snap.Clean[k] = v
			}
		}
	}
	if len(c.sched.rounds) > 0 {
		snap.Rounds = make(map[string][]scheduleHandoverRound)
		for _, k := range slices.Sorted(maps.Keys(c.sched.rounds)) {
			if len(snap.Rounds) >= scheduleHandoverMaxKeys {
				break
			}
			var live []scheduleHandoverRound
			for _, r := range c.sched.rounds[k] {
				if now.Sub(r.at) <= RoundTTL {
					live = append(live, scheduleHandoverRound{
						Task: r.Task, Run: r.runID, At: r.at.UTC(),
						Basis: r.basis, Label: r.label, Briefing: r.briefing,
					})
				}
			}
			if len(live) > 0 {
				snap.Rounds[k] = live
			}
		}
	}
	if len(c.sched.WaitTold) > 0 {
		snap.WaitTold = make(map[string]string)
		for _, k := range slices.Sorted(maps.Keys(c.sched.WaitTold)) {
			if len(snap.WaitTold) >= scheduleHandoverMaxKeys {
				break
			}
			if v := c.sched.WaitTold[k]; v != "" {
				snap.WaitTold[k] = v
			}
		}
	}
	if len(c.sched.EndedRounds) > 0 {
		snap.EndedRounds = make(map[string]time.Time)
		for _, k := range slices.Sorted(maps.Keys(c.sched.EndedRounds)) {
			if len(snap.EndedRounds) >= scheduleHandoverMaxKeys {
				break
			}
			if at := c.sched.EndedRounds[k]; !at.Before(cutoff) {
				snap.EndedRounds[k] = at.UTC()
			}
		}
	}
	raw, err := json.Marshal(snap)
	return scheduleHandoverVersion, raw, err
}

// HandoverRestore restores schedule_mem state from a verified handover snapshot payload.
func (c *Component) HandoverRestore(_ context.Context, version int, payload []byte) error {
	if c == nil || len(payload) == 0 {
		return nil
	}
	if version != scheduleHandoverVersion {
		return fmt.Errorf("schedule_mem: unsupported version %d", version)
	}
	var snap scheduleHandoverV1
	if err := json.Unmarshal(payload, &snap); err != nil {
		return err
	}
	now := time.Now()
	if c.sched.now != nil {
		now = c.sched.now()
	}
	cutoff := now.Add(-scheduleHandoverMaxAge)
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()

	if len(snap.Held) > 0 {
		if c.sched.held == nil {
			c.sched.held = make(map[string]time.Time, len(snap.Held))
		}
		for k, until := range snap.Held {
			if until.After(now) {
				c.sched.held[k] = until.UTC()
			}
		}
	}
	if len(snap.DeletedBy) > 0 {
		if c.sched.deletedBy == nil {
			c.sched.deletedBy = make(map[string]taskDeletion, len(snap.DeletedBy))
		}
		for k, d := range snap.DeletedBy {
			if d.Session != "" && !d.At.Before(cutoff) {
				c.sched.deletedBy[k] = taskDeletion{session: d.Session, at: d.At.UTC()}
			}
		}
	}
	if len(snap.Clean) > 0 {
		if c.sched.Clean == nil {
			c.sched.Clean = make(map[string]string, len(snap.Clean))
		}
		for k, v := range snap.Clean {
			if v != "" {
				c.sched.Clean[k] = v
			}
		}
	}
	if len(snap.Rounds) > 0 {
		if c.sched.rounds == nil {
			c.sched.rounds = make(map[string][]schedRound, len(snap.Rounds))
		}
		for k, list := range snap.Rounds {
			var live []schedRound
			for _, r := range list {
				if r.Task != "" && now.Sub(r.At) <= RoundTTL {
					live = append(live, schedRound{
						Task: r.Task, runID: r.Run, at: r.At.UTC(),
						basis: r.Basis, label: r.Label, briefing: r.Briefing,
					})
				}
			}
			if len(live) > 0 {
				c.sched.rounds[k] = live
			}
		}
	}
	if len(snap.WaitTold) > 0 {
		if c.sched.WaitTold == nil {
			c.sched.WaitTold = make(map[string]string, len(snap.WaitTold))
		}
		for k, v := range snap.WaitTold {
			if v != "" {
				c.sched.WaitTold[k] = v
			}
		}
	}
	if len(snap.EndedRounds) > 0 {
		if c.sched.EndedRounds == nil {
			c.sched.EndedRounds = make(map[string]time.Time, len(snap.EndedRounds))
		}
		for k, at := range snap.EndedRounds {
			if !at.Before(cutoff) {
				c.sched.EndedRounds[k] = at.UTC()
			}
		}
	}
	return nil
}
