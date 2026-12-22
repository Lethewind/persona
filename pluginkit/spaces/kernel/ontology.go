package kernel

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// Safety is the host policy a provider requires for an operation on an entity.
type Safety string

const (
	ActionRead    Safety = "read"
	ActionConfirm Safety = "confirm"
	ActionDeny    Safety = "deny"
)

// Action describes an operation on the declaring type. It is provider metadata,
// never part of a stored entity or a command supplied by a client.
type Action struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Safety  Safety `json:"safety"`
	Confirm string `json:"confirm,omitempty"`
}

// Check validates a declaration. The host must still authorize the invocation
// and obtain consent for each confirm action, even if its prompt is valid.
func (a Action) Check() error {
	if !validKey(a.Key) || !actionLabel(a.Name, MaxName) {
		return errors.New("操作的名称或代号不合法")
	}
	if (a.Safety == ActionConfirm || a.Confirm != "") && !actionLabel(a.Confirm, 200) {
		return errors.New("操作的确认文案不合法")
	}
	switch a.Safety {
	case ActionRead, ActionConfirm, ActionDeny:
		return nil
	}
	return errors.New("没有说明操作需要的权限")
}

func actionLabel(s string, limit int) bool {
	if !utf8.ValidString(s) || !inRunes(s, 1, limit) || strings.TrimSpace(s) == "" {
		return false
	}
	// The provider action schema excludes C0 and C1 control characters and DEL.
	for _, r := range s {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			return false
		}
	}
	return true
}

// Phase is the read-only phase of an entity, empty for a type without a flow.
func (w *World) Phase(e *Entity) Phase {
	if t := w.typeOf(e); t != nil {
		if st, ok := t.Stage(e.Status); ok {
			return st.Phase
		}
	}
	return ""
}

// AttentionDays includes dates through the seventh day after today.
const AttentionDays = 7

// Attention identifies the relevant date of an open entry.
// A negative DaysLeft means every set date is in the past.
type Attention struct {
	Prop     Prop
	Day      string
	DaysLeft int
}

// Attention evaluates needs_attention without reserving a property name.
// It picks the earliest date today or later, or the latest date if
// they have all passed. A past start does not make an ongoing trip overdue.
// The bool reports whether attention is due. A later date is still returned
// with false so ordinary reads can display it. Supply the owner's local time.
// Compare civil days to avoid DST drift.
func (w *World) Attention(e *Entity, now time.Time) (Attention, bool) {
	if ph := w.Phase(e); ph != Todo && ph != Doing {
		return Attention{}, false
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	var ahead, past Attention
	for _, p := range w.typeOf(e).Props {
		if p.Kind != KindDate {
			continue
		}
		s, _ := w.Value(e, p.Key).(string)
		d, err := time.Parse(time.DateOnly, s)
		if err != nil {
			continue
		}
		days := int((d.Unix() - today.Unix()) / 86400)
		switch {
		case days >= 0 && (ahead.Day == "" || days < ahead.DaysLeft):
			ahead = Attention{Prop: p, Day: s, DaysLeft: days}
		case days < 0 && (past.Day == "" || days > past.DaysLeft):
			past = Attention{Prop: p, Day: s, DaysLeft: days}
		}
	}
	if ahead.Day != "" {
		return ahead, ahead.DaysLeft <= AttentionDays
	}
	return past, past.Day != ""
}
