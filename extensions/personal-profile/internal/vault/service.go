package vault

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

type SnapshotStore interface {
	Load() (payload []byte, version uint64, exists bool, err error)
	Save(expectedVersion uint64, payload []byte) (newVersion uint64, err error)
}

var ErrConflict = errors.New("vault version changed")

type Service struct {
	store     SnapshotStore
	now       func() time.Time
	draftMu   sync.Mutex
	drafts    map[string]pendingDraft
	uncertain map[string]bool
}

func NewService(store SnapshotStore) *Service {
	return &Service{store: store, now: time.Now, drafts: make(map[string]pendingDraft)}
}

type Change struct {
	Subject *Subject `json:"subject,omitempty"`
	Record  *Record  `json:"record,omitempty"`
	Profile *Profile `json:"profile,omitempty"`
}

type AuditEvent struct {
	At     time.Time `json:"at"`
	Actor  Actor     `json:"actor"`
	Action string    `json:"action"`
}

type snapshot struct {
	Schema          int                   `json:"schema"`
	Subjects        map[string]Subject    `json:"subjects"`
	Records         map[string]Record     `json:"records"`
	CustomTypes     map[string]CustomType `json:"custom_types,omitempty"`
	Profiles        map[string]Profile    `json:"profiles"`
	Audit           []AuditEvent          `json:"audit,omitempty"`
	AppliedRequests map[string]bool       `json:"applied_requests,omitempty"`
	CopyPreferences map[string][]string   `json:"copy_preferences,omitempty"`
}

func (state *snapshot) validate() error {
	if state.Schema != 1 || state.Subjects == nil || state.Records == nil || state.Profiles == nil {
		return ErrInvalid
	}
	for id, ct := range state.CustomTypes {
		if id != ct.ID || ct.validate() != nil {
			return ErrInvalid
		}
	}
	for id, fields := range state.CopyPreferences {
		keys, err := state.normalizeCopyPreference(id, fields)
		if err != nil || len(fields) == 0 || len(keys) != len(fields) {
			return ErrInvalid
		}
	}
	for id, subject := range state.Subjects {
		if id == "" || subject.ID != id || strings.TrimSpace(subject.Title) == "" || (subject.Kind != Person && subject.Kind != Organization) {
			return ErrInvalid
		}
	}
	for id, record := range state.Records {
		if id == "" || record.ID != id || strings.TrimSpace(record.Title) == "" || state.Subjects[record.SubjectID].ID == "" {
			return ErrInvalid
		}
		if _, err := record.fields(state.CustomTypes); err != nil {
			return err
		}
	}
	for id, profile := range state.Profiles {
		if id == "" || profile.ID != id || strings.TrimSpace(profile.Title) == "" {
			return ErrInvalid
		}
		if _, err := profile.fields(state.Records); err != nil {
			return err
		}
	}
	return nil
}

func (service *Service) load() (*snapshot, uint64, error) {
	payload, version, exists, err := service.store.Load()
	if err != nil {
		return nil, 0, err
	}
	if !exists {
		return &snapshot{Schema: 1, Subjects: map[string]Subject{}, Records: map[string]Record{}, Profiles: map[string]Profile{}}, version, nil
	}
	var state snapshot
	if json.Unmarshal(payload, &state) != nil || state.validate() != nil {
		return nil, 0, ErrInvalid
	}
	return &state, version, nil
}

func (service *Service) loadAt(expectedVersion uint64) (*snapshot, error) {
	state, version, err := service.load()
	if err != nil {
		return nil, err
	}
	if version != expectedVersion {
		return nil, ErrConflict
	}
	return state, nil
}

func (state *snapshot) apply(actor Actor, change Change, now time.Time) (string, error) {
	var action string
	switch {
	case change.Subject != nil && change.Record == nil && change.Profile == nil:
		state.Subjects[change.Subject.ID] = *change.Subject
		action = "save_subject"
	case change.Record != nil && change.Subject == nil && change.Profile == nil:
		record := *change.Record
		if record.Sensitivity != Inherit || len(record.FieldSensitivity) != 0 {
			return "", ErrForbidden
		}
		if actor == ActorOwnerUI {
			record.AutoTitle = false
		}
		if err := state.putRecord(actor, record, now); err != nil {
			return "", err
		}
		action = "save_record"
	case change.Profile != nil && change.Subject == nil && change.Record == nil:
		state.Profiles[change.Profile.ID] = *change.Profile
		action = "save_profile"
	default:
		return "", ErrInvalid
	}
	return action, state.validate()
}

func (state *snapshot) putRecord(actor Actor, record Record, now time.Time) error {
	prior, exists := state.Records[record.ID]
	record.CreatedAt, record.UpdatedAt = now, now
	if exists {
		if prior.TemplateID != record.TemplateID {
			return ErrInvalid
		}
		record.CreatedAt = prior.CreatedAt
		record.Sensitivity = prior.Sensitivity
		record.FieldSensitivity = maps.Clone(prior.FieldSensitivity)
		maps.DeleteFunc(record.FieldSensitivity, func(key string, _ Sensitivity) bool { return record.Fields[key] == "" })
		if len(record.FieldSensitivity) == 0 {
			record.FieldSensitivity = nil
		}
	}
	if actor == ActorAssistant && (prior.hasSecret(state.CustomTypes) || record.hasSecret(state.CustomTypes)) {
		return ErrForbidden
	}
	if record.AutoTitle || strings.TrimSpace(record.Title) == "" {
		record.Title = record.derivedTitle(state.CustomTypes, false)
		record.AutoTitle = true
	}
	state.Records[record.ID] = record
	return nil
}

func (service *Service) commit(state *snapshot, expectedVersion uint64, actor Actor, action string) (uint64, error) {
	state.Audit = append(state.Audit, AuditEvent{service.now().UTC(), actor, action})
	const auditLimit = 100
	if len(state.Audit) > auditLimit {
		state.Audit = state.Audit[len(state.Audit)-auditLimit:]
	}
	payload, err := json.Marshal(state)
	if err != nil {
		return 0, ErrInvalid
	}
	return service.store.Save(expectedVersion, payload)
}

func (service *Service) Save(actor Actor, expectedVersion uint64, change Change) (uint64, error) {
	if actor != ActorOwnerUI {
		return 0, ErrForbidden
	}
	state, err := service.loadAt(expectedVersion)
	if err != nil {
		return 0, err
	}
	action, err := state.apply(actor, change, service.now().UTC())
	if err != nil {
		return 0, err
	}
	return service.commit(state, expectedVersion, actor, action)
}

func (state *snapshot) normalizeCopyPreference(templateID string, fields []string) ([]string, error) {
	template, ok := lookupTemplate(templateID, state.CustomTypes)
	if !ok || templateID == "custom" {
		return nil, ErrInvalid
	}
	var keys []string
	for _, key := range fields {
		if !slices.ContainsFunc(template.Fields, func(f FieldSpec) bool { return f.Key == key }) {
			return nil, ErrInvalid
		}
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

// SetCopyPreference saves ordered field keys. An empty selection restores the template default.
func (service *Service) SetCopyPreference(actor Actor, expectedVersion uint64, templateID string, fields []string) (uint64, error) {
	if actor != ActorOwnerUI {
		return 0, ErrForbidden
	}
	state, err := service.loadAt(expectedVersion)
	if err != nil {
		return 0, err
	}
	keys, err := state.normalizeCopyPreference(templateID, fields)
	if err != nil {
		return 0, err
	}
	if len(keys) == 0 {
		delete(state.CopyPreferences, templateID)
	} else {
		if state.CopyPreferences == nil {
			state.CopyPreferences = make(map[string][]string)
		}
		state.CopyPreferences[templateID] = keys
	}
	return service.commit(state, expectedVersion, actor, "save_copy_preference")
}

func (service *Service) SetSensitivity(actor Actor, expectedVersion uint64, change SensitivityChange) (uint64, error) {
	if actor != ActorOwnerUI {
		return 0, ErrForbidden
	}
	state, err := service.loadAt(expectedVersion)
	if err != nil {
		return 0, err
	}
	record, err := state.Records[change.RecordID].withSensitivity(state.CustomTypes, actor, change)
	if err != nil {
		return 0, err
	}
	record.UpdatedAt = service.now().UTC()
	state.Records[record.ID] = record
	return service.commit(state, expectedVersion, actor, "set_sensitivity")
}

func (service *Service) Project(selection Selection, view View) (Projection, error) {
	state, _, err := service.load()
	if err != nil {
		return Projection{}, err
	}
	fields, err := selection.resolve(state)
	if err != nil {
		return Projection{}, err
	}
	result, err := project(fields, view)
	if err != nil {
		return Projection{}, err
	}
	result.RecordID, result.ProfileID = selection.RecordID, selection.ProfileID
	return result, nil
}
