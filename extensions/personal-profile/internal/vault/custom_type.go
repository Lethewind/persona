package vault

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type CustomFieldSpec struct {
	Key                string      `json:"key"`
	Label              string      `json:"label"`
	Widget             FieldWidget `json:"widget"`
	Options            []string    `json:"options,omitempty"`
	ExpiryAlert        bool        `json:"expiry_alert,omitempty"`
	DefaultSensitivity Sensitivity `json:"default_sensitivity,omitempty"`
}

type CustomType struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	Icon        string            `json:"icon,omitempty"`
	Fields      []CustomFieldSpec `json:"fields"`
	CreatedAt   time.Time         `json:"created_at"`
	UpdatedAt   time.Time         `json:"updated_at"`
}

var (
	customTypeID   = regexp.MustCompile(`^ct_[a-z0-9_-]+$`)
	customFieldKey = regexp.MustCompile(`^[a-z0-9_]+$`)
)

func customCredential(s string) bool {
	return credential.MatchString(s) || keyMaterial.MatchString(s)
}

func (ct CustomType) validate() error {
	if !customTypeID.MatchString(ct.ID) || strings.TrimSpace(ct.Name) == "" || utf8.RuneCountInString(ct.Name) > 40 ||
		utf8.RuneCountInString(ct.Description) > 80 || len(ct.Fields) < 1 || len(ct.Fields) > 20 {
		return ErrInvalid
	}
	switch ct.Icon {
	case "", "folder", "car", "shield", "home", "book", "card", "star", "heart", "bag", "tag", "bolt", "cpu":
	default:
		return ErrInvalid
	}
	if customCredential(ct.ID) || customCredential(ct.Name) || customCredential(ct.Description) {
		return ErrForbidden
	}
	keys := make(map[string]bool, len(ct.Fields))
	for _, f := range ct.Fields {
		if !customFieldKey.MatchString(f.Key) || keys[f.Key] || strings.TrimSpace(f.Label) == "" || utf8.RuneCountInString(f.Label) > 40 ||
			f.DefaultSensitivity > L3 || f.ExpiryAlert && f.Widget != WidgetDate {
			return ErrInvalid
		}
		keys[f.Key] = true
		if customCredential(f.Key) || customCredential(f.Label) {
			return ErrForbidden
		}
		switch f.Widget {
		case WidgetText, WidgetTextarea, WidgetPhone, WidgetEmail, WidgetNumber, WidgetDate:
			if len(f.Options) != 0 {
				return ErrInvalid
			}
		case WidgetSelect:
			if len(f.Options) < 1 || len(f.Options) > 20 {
				return ErrInvalid
			}
			for i, option := range f.Options {
				if option == "" || strings.TrimSpace(option) != option || slices.Contains(f.Options[:i], option) {
					return ErrInvalid
				}
				if customCredential(option) {
					return ErrForbidden
				}
			}
		default:
			return ErrInvalid
		}
	}
	return nil
}

// Template keeps arbitrary keys out of built-in semantics such as address and identity summaries.
func (ct CustomType) Template() Template {
	t := Template{ID: ct.ID, Fields: make([]FieldSpec, 0, len(ct.Fields))}
	for _, f := range ct.Fields {
		spec := FieldSpec{
			Key: f.Key, Label: f.Label, Type: Text, Mask: Hidden, Semantic: "custom",
			Widget: f.Widget, Options: f.Options, ExpiryAlert: f.ExpiryAlert,
			DefaultSensitivity: cmp.Or(f.DefaultSensitivity, L2),
		}
		switch f.Widget {
		case WidgetPhone:
			spec.Type, spec.Mask = Phone, PhoneMask
		case WidgetEmail:
			spec.Type = Email
		case WidgetNumber:
			spec.Type, spec.Mask = Number, LastFour
		}
		t.Fields = append(t.Fields, spec)
	}
	return t
}

func (service *Service) SaveCustomType(actor Actor, expectedVersion uint64, ct CustomType) (uint64, error) {
	if actor != ActorOwnerUI {
		return 0, ErrForbidden
	}
	if err := ct.validate(); err != nil {
		return 0, err
	}
	state, err := service.loadAt(expectedVersion)
	if err != nil {
		return 0, err
	}
	ct.UpdatedAt = service.now().UTC()
	ct.CreatedAt = ct.UpdatedAt
	if prior, ok := state.CustomTypes[ct.ID]; ok {
		ct.CreatedAt = prior.CreatedAt
		// Default changes cannot bypass the owner's per-record disclosure controls.
		previous := make(map[string]Sensitivity, len(prior.Fields))
		for _, f := range prior.Template().Fields {
			previous[f.Key] = f.DefaultSensitivity
		}
		for _, f := range ct.Template().Fields {
			if f.DefaultSensitivity >= previous[f.Key] {
				continue
			}
			for _, r := range state.Records {
				if r.TemplateID == ct.ID && r.Fields[f.Key] != "" && r.Sensitivity == Inherit && r.FieldSensitivity[f.Key] == Inherit {
					return 0, ErrInUse
				}
			}
		}
	}
	if state.CustomTypes == nil {
		state.CustomTypes = make(map[string]CustomType)
	}
	state.CustomTypes[ct.ID] = ct
	// The previous snapshot and the new schema are valid independently. A
	// conflict here means e.g. an existing value lost its field or option.
	if err := state.validate(); err != nil {
		return 0, ErrInUse
	}
	return service.commit(state, expectedVersion, actor, "save_custom_type")
}

func (service *Service) DeleteCustomType(actor Actor, expectedVersion uint64, id string) (uint64, error) {
	if actor != ActorOwnerUI {
		return 0, ErrForbidden
	}
	if !customTypeID.MatchString(id) {
		return 0, ErrInvalid
	}
	state, err := service.loadAt(expectedVersion)
	if err != nil {
		return 0, err
	}
	if _, ok := state.CustomTypes[id]; !ok {
		return 0, ErrNotFound
	}
	for _, r := range state.Records {
		if r.TemplateID == id {
			return 0, ErrInUse
		}
	}
	delete(state.CustomTypes, id)
	delete(state.CopyPreferences, id)
	return service.commit(state, expectedVersion, actor, "delete_custom_type")
}
