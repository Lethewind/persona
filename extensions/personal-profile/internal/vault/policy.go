package vault

import (
	"errors"
	"maps"
	"regexp"
)

var (
	ErrForbidden            = errors.New("vault operation forbidden")
	ErrConfirmationRequired = errors.New("chat disclosure requires owner confirmation")
)

type Actor string
type Channel string

const (
	ActorOwnerUI   Actor = "owner_ui"
	ActorAssistant Actor = "assistant"

	ChannelOwnerUI Channel = "owner_ui"
	ChannelChat    Channel = "chat"
)

type SensitivityChange struct {
	RecordID                string
	FieldKey                string
	Level                   Sensitivity
	ConfirmedChatDisclosure bool
}

func (record Record) withSensitivity(types map[string]CustomType, actor Actor, change SensitivityChange) (Record, error) {
	if actor != ActorOwnerUI {
		return Record{}, ErrForbidden
	}
	before, err := record.fields(types)
	if err != nil || change.Level > L3 {
		return Record{}, ErrInvalid
	}
	next := record
	if change.FieldKey == "" {
		next.Sensitivity = change.Level
	} else {
		if _, ok := record.Fields[change.FieldKey]; !ok {
			return Record{}, ErrInvalid
		}
		next.FieldSensitivity = maps.Clone(record.FieldSensitivity)
		if change.Level == Inherit {
			delete(next.FieldSensitivity, change.FieldKey)
		} else {
			if next.FieldSensitivity == nil {
				next.FieldSensitivity = make(map[string]Sensitivity)
			}
			next.FieldSensitivity[change.FieldKey] = change.Level
		}
	}
	if !change.ConfirmedChatDisclosure {
		if record.Sensitivity > L1 && next.Sensitivity == L1 {
			return Record{}, ErrConfirmationRequired
		}
		for _, item := range before {
			if item.level > L1 && next.effective(item.spec) == L1 {
				return Record{}, ErrConfirmationRequired
			}
		}
	}
	return next, nil
}

type View struct {
	Channel        Channel
	Reveal         bool
	OneTimeReveal  bool
	ViewerDeviceID string
}

type Projection struct {
	RecordID    string      `json:"record_id,omitempty"`
	ProfileID   string      `json:"profile_id,omitempty"`
	Sensitivity Sensitivity `json:"sensitivity"`
	Text        string      `json:"text,omitempty"`
	Summary     string      `json:"summary,omitempty"`
}

var (
	deviceID = regexp.MustCompile(`^dev_[0-9a-f]{12}$`)
	phone    = regexp.MustCompile(`^[0-9]{11}$`)
	account  = regexp.MustCompile(`^[A-Za-z0-9-]{8,}$`)
)

func (item field) masked() string {
	if item.spec.Type == Email && item.level != L3 {
		return maskEmail(item.value)
	}
	if len(item.entries) > 0 && item.level != L3 {
		return item.formatEntries(true)
	}
	switch item.spec.Mask {
	case PhoneMask:
		if phone.MatchString(item.value) {
			return item.value[:3] + "****" + item.value[7:]
		}
	case LastFour:
		if account.MatchString(item.value) {
			return "****" + item.value[len(item.value)-4:]
		}
	}
	return "****"
}

func project(fields []field, view View) (Projection, error) {
	var level Sensitivity
	for _, item := range fields {
		level = max(level, item.level)
	}
	switch view.Channel {
	case ChannelChat:
		if level != L1 && level != L2 {
			return Projection{}, ErrForbidden
		}
		if level == L1 || view.OneTimeReveal {
			return Projection{Sensitivity: level, Text: format(fields)}, nil
		}
	case ChannelOwnerUI:
		if view.Reveal {
			if !deviceID.MatchString(view.ViewerDeviceID) {
				return Projection{}, ErrForbidden
			}
			return Projection{Sensitivity: level, Text: format(fields)}, nil
		}
	default:
		return Projection{}, ErrForbidden
	}
	return Projection{Sensitivity: level, Summary: maskedSummary(fields)}, nil
}
