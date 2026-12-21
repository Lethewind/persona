// Package radarview renders schedule radar rows and owns the opaque alert identifiers and acknowledgement rules shared
// by the scheduler and the read-only snapshot. It has no store or service dependency.
//
//persona:layer library
package radarview

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// ParseAckArgs rejects mixed routine edits and standalone notes before any scheduler state is read.
func ParseAckArgs(raw json.RawMessage) (taskID, note string, kind assistantwire.RadarAlertKind, occurrence time.Time, err error) {
	var in struct {
		ID       string `json:"id"`
		AckAlert string `json:"ack_alert"`
		AckNote  string `json:"ack_note"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", "", "", time.Time{}, err
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return "", "", "", time.Time{}, err
	}
	for key := range keys {
		switch key {
		case "id", "ack_alert", "ack_note":
		default:
			return "", "", "", time.Time{}, fmt.Errorf("ack_alert cannot be mixed with routine edits; send only id, ack_alert and optional ack_note")
		}
	}
	if strings.TrimSpace(in.AckAlert) == "" {
		return "", "", "", time.Time{}, fmt.Errorf("ack_note requires ack_alert")
	}
	if strings.TrimSpace(in.ID) == "" {
		return "", "", "", time.Time{}, fmt.Errorf("ack_alert requires the routine id")
	}
	kind, occurrence, ok := ParseAlertID(in.AckAlert)
	if !ok {
		return "", "", "", time.Time{}, fmt.Errorf("ack_alert must be the alert_id shown in the radar row")
	}
	return strings.TrimSpace(in.ID), strings.TrimSpace(in.AckNote), kind, occurrence, nil
}

// Observations renders unresolved schedule failures as failed job rows. AddRadar supplies the visibility filter.
func Observations(failures []assistantwire.ScheduleRadarFailure, todo func(string) (assistantwire.ScheduleRadarTodo, bool),
	links assistantwire.ScheduleRadarLinks) []prompts.MatterObservation {
	out := make([]prompts.MatterObservation, 0, len(failures))
	for _, f := range failures {
		owner, origin, title := f.Owner, cmp.Or(f.Origin, f.Owner), f.Title
		link := ""
		if f.TodoID != "" && todo != nil {
			if t, ok := todo(string(f.TodoID)); ok {
				if t.Done || t.FollowedUpAt != nil && t.FollowedUpAt.After(f.At) ||
					t.ResumedAt != nil && t.ResumedAt.After(f.At) ||
					t.ProgressAt != nil && t.ProgressAt.After(f.At) {
					continue
				}
				if t.Supervisor != "" {
					owner = t.Supervisor
				}
				if t.Origin != "" {
					origin = t.Origin
				}
				if t.Title != "" {
					title = t.Title
				}
				if links.Todo != nil {
					link = links.Todo(string(t.ID))
				}
			}
		}
		if link == "" && owner != "" && links.Conversation != nil {
			link = links.Conversation(string(f.MachineID), owner)
		}
		supervisor := owner
		if links.Name != nil {
			if name := links.Name(owner); name != "" {
				supervisor = name
			}
		}
		reason := fmt.Sprintf("%s; failed_at=%s; supervisor=%s; occurrences=%d", f.Reason,
			f.At.UTC().Format(time.RFC3339), supervisor, f.Count)
		kind := f.Kind
		if kind == "" {
			kind = assistantwire.RadarAlertFailure
		}
		reason += fmt.Sprintf("; task=%s; alert_id=%s:%d", f.TaskID, kind, f.At.Unix())
		if link != "" {
			reason += "; link=" + link
		}
		rowID := string(f.TodoID)
		if rowID == "" {
			rowID = string(f.TaskID)
		}
		out = append(out, prompts.MatterObservation{Kind: "job", ID: rowID, Owner: owner, Origin: origin,
			Title: title, State: "failed", Reason: reason, Since: f.At})
	}
	return out
}

// ParseAlertID decodes kind:unix-seconds, the opaque id rendered in a radar row.
func ParseAlertID(raw string) (assistantwire.RadarAlertKind, time.Time, bool) {
	kindText, seconds, ok := strings.Cut(strings.TrimSpace(raw), ":")
	kind := assistantwire.RadarAlertKind(kindText)
	if !ok || !kind.Valid() {
		return "", time.Time{}, false
	}
	n, err := strconv.ParseInt(seconds, 10, 64)
	if err != nil || n <= 0 {
		return "", time.Time{}, false
	}
	return kind, time.Unix(n, 0).UTC(), true
}

// NewAck records who explicitly cleared which displayed occurrence and when.
func NewAck(occurrence, now time.Time, by, note string) *assistantwire.ScheduleRadarAck {
	ack := &assistantwire.ScheduleRadarAck{At: now.UTC(), AlertAt: occurrence.UTC(), By: strings.TrimSpace(by)}
	runes := []rune(strings.TrimSpace(note))
	if len(runes) > 300 {
		runes = runes[:300]
	}
	ack.Note = string(runes)
	return ack
}

// Acknowledged reports whether the occurrence is at or before the specific alert the supervisor confirmed. The
// acknowledgement's wall-clock time is deliberately not the high-water mark: a stale alert id must not hide a
// different failure that appeared after that alert but before the supervisor acted.
func Acknowledged(ack *assistantwire.ScheduleRadarAck, at time.Time) bool {
	return ack != nil && !ack.AlertAt.IsZero() && at.Unix() <= ack.AlertAt.Unix()
}

// FailureReason maps raw provider and launcher errors to a stable, safe class.
func FailureReason(errorText string) string {
	text := strings.ToLower(errorText)
	switch {
	case strings.Contains(text, "502"), strings.Contains(text, "bad gateway"):
		return "upstream_502"
	case strings.Contains(text, "503"), strings.Contains(text, "service unavailable"):
		return "upstream_503"
	case strings.Contains(text, "504"), strings.Contains(text, "gateway timeout"):
		return "upstream_504"
	case strings.Contains(text, "timeout"), strings.Contains(text, "deadline exceeded"):
		return "timeout"
	case strings.Contains(text, "401"), strings.Contains(text, "unauthorized"), strings.Contains(text, "sign in"):
		return "authentication"
	case strings.Contains(text, "429"), strings.Contains(text, "rate limit"):
		return "rate_limited"
	default:
		return "execution_failed"
	}
}
