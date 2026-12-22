package vault

type Binding struct {
	RecordID string `json:"record_id"`
	FieldKey string `json:"field_key"`
}

type Profile struct {
	ID     string             `json:"id"`
	Title  string             `json:"title"`
	Alias  string             `json:"alias,omitempty"`
	Tags   []string           `json:"tags,omitempty"`
	Pinned bool               `json:"pinned,omitempty"`
	Slots  map[string]Binding `json:"slots"`
}

func (profile Profile) fields(records map[string]Record) ([]field, error) {
	if len(profile.Slots) == 0 {
		return nil, ErrInvalid
	}
	bound := make(map[string]field, len(profile.Slots))
	for slot, binding := range profile.Slots {
		// Legacy profile slots use only built-in semantic keys.
		fields, err := records[binding.RecordID].fields(nil)
		if err != nil {
			return nil, err
		}
		for _, item := range fields {
			if item.spec.Key == binding.FieldKey && item.spec.Semantic == slot {
				item.spec.Key = slot
				bound[slot] = item
				break
			}
		}
	}
	if len(bound) != len(profile.Slots) {
		return nil, ErrInvalid
	}
	var ordered []field
	for _, template := range templates {
		for _, spec := range template.Fields {
			if item, ok := bound[spec.Semantic]; ok {
				ordered = append(ordered, item)
				delete(bound, spec.Semantic)
			}
		}
	}
	return ordered, nil
}
