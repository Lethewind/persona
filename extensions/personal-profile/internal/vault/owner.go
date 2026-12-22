package vault

import (
	"cmp"
	"crypto/rand"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
)

var (
	// ErrNotFound reports that a delete or lookup targeted a missing subject, record, or profile.
	ErrNotFound = errors.New("vault item not found")
	// ErrInUse reports that an item cannot be deleted because another record or profile still references it.
	ErrInUse = errors.New("vault item is still referenced")
)

// FieldInfo describes one populated field on a record or profile for the owner UI.
// PlainValue is populated only when the owner explicitly requests Reveal on a trusted device.
type FieldInfo struct {
	Key                  string      `json:"key"`
	Label                string      `json:"label"`
	Type                 FieldType   `json:"type"`
	Semantic             string      `json:"semantic"`
	DefaultSensitivity   Sensitivity `json:"default_sensitivity"`
	OverrideSensitivity  Sensitivity `json:"override_sensitivity"`
	EffectiveSensitivity Sensitivity `json:"effective_sensitivity"`
	MaskedValue          string      `json:"masked_value"`
	PublicValue          string      `json:"-"` // Only for L1 fields on masked owner projections.
	PlainValue           string      `json:"plain_value,omitempty"`
	SourceRecordID       string      `json:"source_record_id,omitempty"`
	SourceFieldKey       string      `json:"source_field_key,omitempty"`
}

// RecordInfo is the owner UI's projected view of a single stored record.
type RecordInfo struct {
	ID               string      `json:"id"`
	TemplateID       string      `json:"template_id"`
	SubjectID        string      `json:"subject_id"`
	SubjectTitle     string      `json:"subject_title,omitempty"`
	Title            string      `json:"title"`
	Alias            string      `json:"alias,omitempty"`
	Tags             []string    `json:"tags,omitempty"`
	Pinned           bool        `json:"pinned,omitempty"`
	Sensitivity      Sensitivity `json:"sensitivity,omitempty"`
	MaxSensitivity   Sensitivity `json:"max_sensitivity"`
	Fields           []FieldInfo `json:"fields"`
	AvailableRecipes []Recipe    `json:"available_recipes,omitempty"`
	CreatedAt        time.Time   `json:"created_at"`
	UpdatedAt        time.Time   `json:"updated_at"`
}

// ProfileInfo is the owner UI's projected view of a usage profile and its resolved bindings.
type ProfileInfo struct {
	ID               string             `json:"id"`
	Title            string             `json:"title"`
	Alias            string             `json:"alias,omitempty"`
	Tags             []string           `json:"tags,omitempty"`
	Pinned           bool               `json:"pinned,omitempty"`
	Slots            map[string]Binding `json:"slots"`
	MaxSensitivity   Sensitivity        `json:"max_sensitivity"`
	Fields           []FieldInfo        `json:"fields"`
	AvailableRecipes []Recipe           `json:"available_recipes,omitempty"`
}

// OwnerState is a read-only snapshot projected for the owner UI.
type OwnerState struct {
	CustomTypes     []CustomType        `json:"custom_types,omitempty"`
	Version         uint64              `json:"version"`
	Subjects        []Subject           `json:"subjects"`
	Records         []RecordInfo        `json:"records"`
	Profiles        []ProfileInfo       `json:"profiles"`
	CopyPreferences map[string][]string `json:"copy_preferences,omitempty"`
}

// DeleteTarget identifies the single subject, record, or profile to remove.
type DeleteTarget struct {
	SubjectID string
	RecordID  string
	ProfileID string
}

// PinTarget identifies the single record or profile whose pinned state should be toggled.
type PinTarget struct {
	RecordID  string
	ProfileID string
}

// InspectOwner returns a deterministic projection of the vault for the owner UI.
// It fails closed unless actor is ActorOwnerUI and view.Channel is ChannelOwnerUI,
// and refuses Reveal unless view.ViewerDeviceID matches a trusted device identity.
func (service *Service) InspectOwner(actor Actor, view View) (OwnerState, error) {
	if actor != ActorOwnerUI || view.Channel != ChannelOwnerUI {
		return OwnerState{}, ErrForbidden
	}
	if view.Reveal && !deviceID.MatchString(view.ViewerDeviceID) {
		return OwnerState{}, ErrForbidden
	}
	state, version, err := service.load()
	if err != nil {
		return OwnerState{}, err
	}
	return state.ownerState(version, view.Reveal)
}

// OwnerOverview projects the list, card and alerts from the same vault revision.
type OwnerOverview struct {
	OwnerState
	Card   MyCard
	Alerts []ExpiryAlert
}

func (service *Service) Overview(actor Actor, now time.Time, withinDays int) (OwnerOverview, error) {
	if actor != ActorOwnerUI {
		return OwnerOverview{}, ErrForbidden
	}
	state, version, err := service.load()
	if err != nil {
		return OwnerOverview{}, err
	}
	owner, err := state.ownerState(version, false)
	if err != nil {
		return OwnerOverview{}, err
	}
	card, err := state.myCard(version)
	if err != nil {
		return OwnerOverview{}, err
	}
	return OwnerOverview{owner, card, state.expiryAlerts(now, withinDays)}, nil
}

func (state *snapshot) ownerState(version uint64, reveal bool) (OwnerState, error) {
	out := OwnerState{Version: version, CopyPreferences: maps.Clone(state.CopyPreferences)}
	for id, fields := range out.CopyPreferences {
		out.CopyPreferences[id] = slices.Clone(fields)
	}
	out.CustomTypes = slices.SortedFunc(maps.Values(state.CustomTypes), func(a, b CustomType) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	for _, subject := range state.Subjects {
		out.Subjects = append(out.Subjects, subject)
	}
	slices.SortFunc(out.Subjects, func(left, right Subject) int {
		return cmp.Or(cmp.Compare(left.Title, right.Title), cmp.Compare(left.ID, right.ID))
	})

	for _, record := range state.Records {
		info, err := buildRecordInfo(record, state.CustomTypes, state.Subjects[record.SubjectID].Title, reveal)
		if err != nil {
			return OwnerState{}, err
		}
		out.Records = append(out.Records, info)
	}
	slices.SortFunc(out.Records, func(left, right RecordInfo) int {
		if left.Pinned != right.Pinned {
			if left.Pinned {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(left.Title, right.Title), cmp.Compare(left.ID, right.ID))
	})

	for _, profile := range state.Profiles {
		info, err := buildProfileInfo(profile, state.Records, reveal)
		if err != nil {
			return OwnerState{}, err
		}
		out.Profiles = append(out.Profiles, info)
	}
	slices.SortFunc(out.Profiles, func(left, right ProfileInfo) int {
		if left.Pinned != right.Pinned {
			if left.Pinned {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(left.Title, right.Title), cmp.Compare(left.ID, right.ID))
	})

	return out, nil
}

func buildRecordInfo(record Record, types map[string]CustomType, subjectTitle string, reveal bool) (RecordInfo, error) {
	fields, err := record.fields(types)
	if err != nil {
		return RecordInfo{}, err
	}
	info := RecordInfo{
		ID:           record.ID,
		TemplateID:   record.TemplateID,
		SubjectID:    record.SubjectID,
		SubjectTitle: subjectTitle,
		Title:        record.ownerTitle(types, reveal),
		Alias:        record.Alias,
		Tags:         slices.Clone(record.Tags),
		Pinned:       record.Pinned,
		Sensitivity:  record.Sensitivity,
		Fields:       make([]FieldInfo, 0, len(fields)),
		CreatedAt:    record.CreatedAt,
		UpdatedAt:    record.UpdatedAt,
	}
	available := make(map[string]bool, len(fields))
	for _, item := range fields {
		info.MaxSensitivity = max(info.MaxSensitivity, item.level)
		available[item.spec.Semantic] = true
		fi := FieldInfo{
			Key:                  item.spec.Key,
			Label:                item.spec.Label,
			Type:                 item.spec.Type,
			Semantic:             item.spec.Semantic,
			DefaultSensitivity:   item.spec.DefaultSensitivity,
			OverrideSensitivity:  record.FieldSensitivity[item.spec.Key],
			EffectiveSensitivity: item.level,
			MaskedValue:          item.masked(),
		}
		if reveal {
			fi.PlainValue = item.value
		} else if item.level == L1 {
			fi.PublicValue = item.value
		} else if item.level == L3 && strings.Contains(info.Title, item.value) {
			// A previously saved title may repeat a field whose level changed.
			info.Title = "****"
		}
		info.Fields = append(info.Fields, fi)
	}
	info.AvailableRecipes = matchingRecipes(available)
	return info, nil
}

func buildProfileInfo(profile Profile, records map[string]Record, reveal bool) (ProfileInfo, error) {
	fields, err := profile.fields(records)
	if err != nil {
		return ProfileInfo{}, err
	}
	info := ProfileInfo{
		ID:     profile.ID,
		Title:  profile.Title,
		Alias:  profile.Alias,
		Tags:   slices.Clone(profile.Tags),
		Pinned: profile.Pinned,
		Slots:  maps.Clone(profile.Slots),
		Fields: make([]FieldInfo, 0, len(fields)),
	}
	available := make(map[string]bool, len(fields))
	for _, item := range fields {
		info.MaxSensitivity = max(info.MaxSensitivity, item.level)
		available[item.spec.Key] = true
		binding := profile.Slots[item.spec.Key]
		source := records[binding.RecordID]
		fi := FieldInfo{
			Key:                  item.spec.Key,
			Label:                item.spec.Label,
			Type:                 item.spec.Type,
			Semantic:             item.spec.Semantic,
			DefaultSensitivity:   item.spec.DefaultSensitivity,
			OverrideSensitivity:  source.FieldSensitivity[binding.FieldKey],
			EffectiveSensitivity: item.level,
			MaskedValue:          item.masked(),
			SourceRecordID:       binding.RecordID,
			SourceFieldKey:       binding.FieldKey,
		}
		if reveal {
			fi.PlainValue = item.value
		}
		info.Fields = append(info.Fields, fi)
	}
	info.AvailableRecipes = matchingRecipes(available)
	return info, nil
}

func matchingRecipes(available map[string]bool) []Recipe {
	var matched []Recipe
	for _, recipe := range Recipes() {
		ok := true
		for _, key := range recipe.Fields {
			if !available[key] {
				ok = false
				break
			}
		}
		if ok {
			matched = append(matched, recipe)
		}
	}
	return matched
}

// Delete removes one subject, record, or profile under owner UI authorization and optimistic concurrency control.
// Referential integrity is enforced: deleting a subject still used by records or a record still bound by profiles
// returns ErrInUse without modifying the vault.
func (service *Service) Delete(actor Actor, expectedVersion uint64, target DeleteTarget) (uint64, error) {
	if actor != ActorOwnerUI {
		return 0, ErrForbidden
	}
	setCount := 0
	if target.SubjectID != "" {
		setCount++
	}
	if target.RecordID != "" {
		setCount++
	}
	if target.ProfileID != "" {
		setCount++
	}
	if setCount != 1 {
		return 0, ErrInvalid
	}
	state, err := service.loadAt(expectedVersion)
	if err != nil {
		return 0, err
	}
	var action string
	switch {
	case target.SubjectID != "":
		if _, ok := state.Subjects[target.SubjectID]; !ok {
			return 0, ErrNotFound
		}
		for _, record := range state.Records {
			if record.SubjectID == target.SubjectID {
				return 0, ErrInUse
			}
		}
		delete(state.Subjects, target.SubjectID)
		action = "delete_subject"
	case target.RecordID != "":
		if _, ok := state.Records[target.RecordID]; !ok {
			return 0, ErrNotFound
		}
		for _, profile := range state.Profiles {
			for _, binding := range profile.Slots {
				if binding.RecordID == target.RecordID {
					return 0, ErrInUse
				}
			}
		}
		delete(state.Records, target.RecordID)
		action = "delete_record"
	case target.ProfileID != "":
		if _, ok := state.Profiles[target.ProfileID]; !ok {
			return 0, ErrNotFound
		}
		delete(state.Profiles, target.ProfileID)
		action = "delete_profile"
	}
	if err := state.validate(); err != nil {
		return 0, err
	}
	return service.commit(state, expectedVersion, actor, action)
}

// TogglePin flips the pinned flag on one record or profile without exposing field plaintext or altering sensitivity.
func (service *Service) TogglePin(actor Actor, expectedVersion uint64, target PinTarget) (uint64, bool, error) {
	if actor != ActorOwnerUI {
		return 0, false, ErrForbidden
	}
	if (target.RecordID == "") == (target.ProfileID == "") {
		return 0, false, ErrInvalid
	}
	state, err := service.loadAt(expectedVersion)
	if err != nil {
		return 0, false, err
	}
	var pinned bool
	var action string
	if target.RecordID != "" {
		rec, ok := state.Records[target.RecordID]
		if !ok {
			return 0, false, ErrNotFound
		}
		rec.Pinned = !rec.Pinned
		rec.UpdatedAt = service.now().UTC()
		state.Records[target.RecordID] = rec
		pinned = rec.Pinned
		action = "pin_record"
	} else {
		prof, ok := state.Profiles[target.ProfileID]
		if !ok {
			return 0, false, ErrNotFound
		}
		prof.Pinned = !prof.Pinned
		state.Profiles[target.ProfileID] = prof
		pinned = prof.Pinned
		action = "pin_profile"
	}
	newVer, err := service.commit(state, expectedVersion, actor, action)
	if err != nil {
		return 0, false, err
	}
	return newVer, pinned, nil
}

// NeedsChatDisclosureConfirmation reports whether changing this record (when fieldKey == "")
// or one field (when fieldKey != "") to target would lower any currently L2/L3 setting to L1.
func (info RecordInfo) NeedsChatDisclosureConfirmation(fieldKey string, target Sensitivity) bool {
	if target > L3 {
		return false
	}
	if fieldKey == "" {
		if info.Sensitivity > L1 && target == L1 {
			return true
		}
		for _, f := range info.Fields {
			nextEffective := f.DefaultSensitivity
			if target != Inherit {
				nextEffective = target
			}
			if f.OverrideSensitivity != Inherit {
				nextEffective = f.OverrideSensitivity
			}
			if f.EffectiveSensitivity > L1 && nextEffective == L1 {
				return true
			}
		}
		return false
	}
	for _, f := range info.Fields {
		if f.Key != fieldKey {
			continue
		}
		nextEffective := f.DefaultSensitivity
		if info.Sensitivity != Inherit {
			nextEffective = info.Sensitivity
		}
		if target != Inherit {
			nextEffective = target
		}
		return f.EffectiveSensitivity > L1 && nextEffective == L1
	}
	return false
}

// RecordEdit contains only editable data. A masked client sends changed
// fields, leaving omitted values and sensitivity overrides in the vault.
type RecordEdit struct {
	ID         string            `json:"id"`
	TemplateID string            `json:"template_id"`
	SubjectID  string            `json:"subject_id"`
	Title      *string           `json:"title"`
	Pinned     *bool             `json:"pinned"`
	Fields     map[string]string `json:"fields"`
}

func (service *Service) EditRecord(actor Actor, expectedVersion uint64, edit RecordEdit) (string, uint64, error) {
	if actor != ActorOwnerUI {
		return "", 0, ErrForbidden
	}
	state, err := service.loadAt(expectedVersion)
	if err != nil {
		return "", 0, err
	}
	record := state.Records[edit.ID]
	if edit.ID == "" {
		record = Record{ID: "rec_" + rand.Text(), TemplateID: edit.TemplateID, Fields: map[string]string{}}
		if edit.SubjectID == "" {
			state.ensureSelf()
			record.SubjectID = selfID
		}
	} else if record.ID == "" {
		return "", 0, ErrNotFound
	} else if edit.TemplateID != "" && edit.TemplateID != record.TemplateID {
		return "", 0, ErrInvalid
	}
	if edit.SubjectID != "" {
		record.SubjectID = edit.SubjectID
	}
	if edit.Pinned != nil {
		record.Pinned = *edit.Pinned
	}
	if edit.Title != nil {
		record.Title = strings.TrimSpace(*edit.Title)
		record.AutoTitle = record.Title == ""
	}
	for key, value := range edit.Fields {
		if v := strings.TrimSpace(value); v != "" {
			record.Fields[key] = v
		} else {
			delete(record.Fields, key)
		}
	}
	if record.TemplateID == "address" && record.Fields["postal_code"] == "" {
		if code := LookupCityPostalCode(record.Fields["province"], record.Fields["city"]); code != "" {
			record.Fields["postal_code"] = code
		}
	}
	if err := state.putRecord(actor, record, service.now().UTC()); err != nil {
		return "", 0, err
	}
	if err := state.validate(); err != nil {
		return "", 0, err
	}
	version, err := service.commit(state, expectedVersion, actor, "save_record")
	return record.ID, version, err
}
