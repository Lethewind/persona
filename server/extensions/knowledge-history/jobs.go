package kbhistory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/nwverse/persona/server/extensions/knowledge-history/bgjobwire"
)

// JobSnapshots reads the same plan and checkpoint facts as the status tool.
// It never refreshes a plan, opens a connector or parses display text.
func (s *Driver) JobSnapshots(ctx context.Context) []bgjobwire.JobSnapshot {
	cfg := s.host.HistorySettings(ctx)
	if !cfg.On() {
		return []bgjobwire.JobSnapshot{{State: bgjobwire.StateUnavailable, Expected: true, ReasonCode: "intentional_stop"}}
	}
	e, err := s.host.Assets(ctx)
	if err != nil {
		return nil
	}
	data := e.DataDir()
	status := readStatus(data)
	lease, _ := readLease(data)
	stop, stopped := readStop(e)
	sel := e.Selection()
	d := historyDriver{data: data}
	out := make([]bgjobwire.JobSnapshot, 0, len(cfg.Sources))
	for _, src := range cfg.Sources {
		if ctx.Err() != nil {
			return nil
		}
		why, p := d.historyBlock(src, nil, e, sel)
		st := status[src.Name]
		// Without connector metadata historyBlock only proves that the listed
		// chats finished. A terminal observation stops the watcher permanently.
		now := time.Now()
		j := jobSnapshot(why, st, stopped, lease.Heartbeat, now, stop)
		if j.State == bgjobwire.StateCompleted && anchorsPending(data, src.Name, p, sel) {
			j = jobSnapshot("", st, stopped, lease.Heartbeat, now, stop)
		}
		j.JobKey = src.Name
		if p != nil {
			j.ApprovedAt = p.ApprovedAt()
		}
		out = append(out, j)
	}
	return out
}

func anchorsPending(data, source string, p Plan, sel Rules) bool {
	if p == nil || sel == nil {
		return false
	}
	personal := false
	for _, r := range planReading(p, sel) {
		if !r.need.Whole {
			personal = true
			break
		}
	}
	u := unlistedNeed(sel, source)
	if !personal && !u.Read {
		return false
	}
	// The loader synthesizes an unfinished cache for a missing file. Sources
	// without anchor search may never create one.
	if _, err := os.Stat(historyAnchorsPath(data, source)); errors.Is(err, os.ErrNotExist) {
		return false
	}
	summary, err := loadHistoryAnchorsSummary(data, source)
	if err != nil || !summary.Done {
		return true
	}
	return u.Read && len(summary.unlistedChats(p)) > 0
}

func jobSnapshot(block string, st sourceStatus, stopped bool, heartbeat, now time.Time, provenance ...stopRecord) bgjobwire.JobSnapshot {
	var stop stopRecord
	if len(provenance) > 0 {
		stop = provenance[0]
	}
	if block == "done" {
		switch st.State {
		case "running", "resting", "quiet", "retry_wait", "paused", "stopped":
			block = ""
		}
		if stopped {
			block = ""
		}
	}
	cursor := fmt.Sprintf("calls=%d,read=%d,written=%d,def=%d,err=%d", st.Calls, st.Read, st.Written, st.Deferred, st.ErrorChats)
	j := bgjobwire.JobSnapshot{State: bgjobwire.StateUnknown, ReasonCode: block, Cursor: cursor, Summary: cursor}
	if st.LastCall != nil && st.LastCall.At.After(heartbeat) {
		heartbeat = st.LastCall.At
	}
	if !heartbeat.IsZero() {
		j.ProgressAt = &heartbeat
	}
	switch block {
	case "not_approved", "widened":
		j.State = bgjobwire.StateWaitingConfirmation
		j.ActionHint = "Review the current plan and its approval."
	case "no_plan", "needs_search_index":
	case "plan_unreadable", "selection_unavailable", "error":
		j.State = bgjobwire.StateFailed
	case "done":
		j.State = bgjobwire.StateCompleted
	case "deferred":
		j.State = bgjobwire.StateResting
		next := st.Until
		if next.IsZero() {
			next = now.Truncate(time.Minute).Add(time.Minute)
		}
		j.ResumeAt = &next
	case "":
		j.ReasonCode = st.State
		switch {
		case stopped || st.State == "stopped":
			j.State = bgjobwire.StatePaused
			if stopped {
				j.ReasonCode = "stop_file"
			}
			switch {
			case stopped && stop.By != "driver":
				// An explicit stop tool or a hand-written STOP file is an
				// intentional owner/administrator action, not a broken chain.
				j.Expected = true
				j.ReasonCode = "intentional_stop"
			case stopped:
				j.ReasonCode = "driver_self_stop"
				if stop.Code != "" {
					j.ReasonCode += ":" + stop.Code
				}
			case st.LastStop != nil && st.LastStop.Code == "asked":
				// The STOP file was removed after an explicit user stop, but
				// the driver has not restarted yet.
				j.Expected = true
				j.ReasonCode = "intentional_stop"
			case st.LastStop != nil:
				j.ReasonCode = "driver_self_stop"
				if st.LastStop.Code != "" {
					j.ReasonCode += ":" + st.LastStop.Code
				}
			default:
				j.ReasonCode = "driver_self_stop"
			}
			if !stop.At.IsZero() {
				j.Since = &stop.At
			} else if st.LastStop != nil && !st.LastStop.At.IsZero() {
				j.Since = &st.LastStop.At
			} else if !st.Since.IsZero() {
				j.Since = &st.Since
			}
		case st.State == "resting" || st.State == "quiet" || st.State == "retry_wait" || st.State == "paused" && !st.Until.IsZero():
			j.State = bgjobwire.StateResting
			if !st.Until.IsZero() {
				j.ResumeAt = &st.Until
			}
		case st.State == "running":
			j.State = bgjobwire.StateRunning
		case st.State == "error" || st.State == "unavailable":
			j.State = bgjobwire.StateFailed
		case st.State == "paused":
			j.State = bgjobwire.StatePaused
		case st.State == "" || st.State == "idle":
			// A freshly resumed source can still be idle. The manager counts
			// consecutive observations so a restart does not renew this grace.
			j.ReasonCode = "idle"
		}
	}
	return j
}
