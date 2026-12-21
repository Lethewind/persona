package modapi

import (
	"encoding/json"
	"errors"
	"time"
)

// TodoDateInput is a date or timestamp as submitted in a to-do write. Omission keeps the stored value.
// Null and empty text clear it. The manager parses the text under the rules of the field it was sent in.
type TodoDateInput struct {
	text     *string
	supplied bool
}

func (d TodoDateInput) IsZero() bool { return !d.supplied }

func (d TodoDateInput) MarshalJSON() ([]byte, error) { return json.Marshal(d.text) }

func (d *TodoDateInput) UnmarshalJSON(raw []byte) error {
	var text *string
	if err := json.Unmarshal(raw, &text); err != nil {
		return err
	}
	*d = TodoDateInput{text: text, supplied: true}
	return nil
}

// RawJSON renders the input as the raw JSON the legacy plan parser accepts: nil when the field was
// omitted, so omission stays distinct from an explicit null or empty string.
func (d TodoDateInput) RawJSON() json.RawMessage {
	if d.IsZero() {
		return nil
	}
	raw, _ := d.MarshalJSON()
	return raw
}

// PersonalTodoTime is an optional instant on the checklist wire. Absence is separate from a present timestamp,
// including an explicitly supplied year-one timestamp.
type PersonalTodoTime struct {
	at      time.Time
	present bool
}

// PersonalTodoTimeOf converts the ledger's optional time to the checklist wire.
func PersonalTodoTimeOf(at *time.Time) PersonalTodoTime {
	if at == nil {
		return PersonalTodoTime{}
	}
	return PersonalTodoTime{at: *at, present: true}
}

func (t PersonalTodoTime) IsZero() bool    { return !t.present }
func (t PersonalTodoTime) Time() time.Time { return t.at }

func (t PersonalTodoTime) MarshalJSON() ([]byte, error) {
	if !t.present {
		return []byte("null"), nil
	}
	return t.at.MarshalJSON()
}

func (t *PersonalTodoTime) UnmarshalJSON(raw []byte) error {
	var at *time.Time
	if err := json.Unmarshal(raw, &at); err != nil {
		return err
	}
	*t = PersonalTodoTimeOf(at)
	return nil
}

// PersonalTodoCompletion is the completion change in an item PATCH. The HTTP representation stays an optional boolean.
type PersonalTodoCompletion uint8

const (
	PersonalTodoCompletionUnchanged PersonalTodoCompletion = iota
	PersonalTodoComplete
	PersonalTodoReopen
)

func (c PersonalTodoCompletion) MarshalJSON() ([]byte, error) {
	switch c {
	case PersonalTodoCompletionUnchanged:
		return []byte("null"), nil
	case PersonalTodoComplete:
		return []byte("true"), nil
	case PersonalTodoReopen:
		return []byte("false"), nil
	}
	return nil, errors.New("unknown personal to-do completion change")
}

func (c *PersonalTodoCompletion) UnmarshalJSON(raw []byte) error {
	switch string(raw) {
	case "null":
		*c = PersonalTodoCompletionUnchanged
	case "true":
		*c = PersonalTodoComplete
	case "false":
		*c = PersonalTodoReopen
	default:
		return errors.New("done must be a boolean or null")
	}
	return nil
}

// DoneFlag maps the completion change to the legacy ledger's optional done flag: Complete sets
// true, Reopen sets false, and Unchanged (or any unknown value) leaves the field unset (nil).
func (c PersonalTodoCompletion) DoneFlag() *bool {
	switch c {
	case PersonalTodoComplete:
		v := true
		return &v
	case PersonalTodoReopen:
		v := false
		return &v
	default:
		return nil
	}
}
