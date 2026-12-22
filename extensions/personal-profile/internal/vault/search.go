package vault

import (
	"cmp"
	"slices"
	"strings"
)

type Hit struct {
	RecordID   string   `json:"record_id,omitempty"`
	ProfileID  string   `json:"profile_id,omitempty"`
	TemplateID string   `json:"template_id,omitempty"`
	Title      string   `json:"title,omitempty"`
	Pinned     bool     `json:"pinned"`
	FieldKeys  []string `json:"field_keys,omitempty"`
	Summary    string   `json:"summary"`
}

type SearchResult struct {
	Version uint64 `json:"version"`
	Hits    []Hit  `json:"hits"`
}

func matches(query, title, alias string, tags []string, fields []field) bool {
	contains := func(value string) bool { return strings.Contains(strings.ToLower(value), query) }
	if contains(title) || contains(alias) || slices.ContainsFunc(tags, contains) {
		return true
	}
	for _, item := range fields {
		switch item.spec.Semantic {
		case "custom", "model", "insurer", "policy_type", "program", "tier":
			if item.level == L1 && contains(item.value) {
				return true
			}
		case "alias", "display_name", "account_alias", "category", "province", "city", "district":
			if item.level != L3 && contains(item.value) {
				return true
			}
		}
		if (item.spec.Mask != Hidden || item.spec.Type == Email) && contains(item.masked()) {
			return true
		}
	}
	return false
}

func (service *Service) Search(query string, channel Channel) (SearchResult, error) {
	if channel != ChannelChat && channel != ChannelOwnerUI {
		return SearchResult{}, ErrForbidden
	}
	state, version, err := service.load()
	if err != nil {
		return SearchResult{}, err
	}
	result := SearchResult{Version: version}
	query = strings.ToLower(strings.TrimSpace(query))
	add := func(hit Hit, alias string, tags []string, fields []field) {
		if channel == ChannelChat {
			fields = slices.DeleteFunc(fields, func(item field) bool { return item.level == L3 })
		}
		ct, custom := state.CustomTypes[hit.TemplateID]
		if len(fields) == 0 || (!matches(query, hit.Title, alias, tags, fields) && !strings.Contains(strings.ToLower(ct.Name), query)) {
			return
		}
		if custom {
			for _, item := range fields {
				hit.FieldKeys = append(hit.FieldKeys, item.spec.Key)
			}
		}
		if channel == ChannelChat {
			hit.Title = ""
		}
		hit.Summary = maskedSummary(fields)
		result.Hits = append(result.Hits, hit)
	}
	for _, record := range state.Records {
		fields, err := record.fields(state.CustomTypes)
		if err != nil {
			return SearchResult{}, err
		}
		title := record.ownerTitle(state.CustomTypes, false)
		if channel == ChannelChat && record.AutoTitle {
			title = ""
		}
		add(Hit{RecordID: record.ID, TemplateID: record.TemplateID, Title: title, Pinned: record.Pinned}, record.Alias, record.Tags, fields)
	}
	for _, profile := range state.Profiles {
		fields, err := profile.fields(state.Records)
		if err != nil {
			return SearchResult{}, err
		}
		add(Hit{ProfileID: profile.ID, Title: profile.Title, Pinned: profile.Pinned}, profile.Alias, profile.Tags, fields)
	}
	slices.SortFunc(result.Hits, func(left, right Hit) int {
		if left.Pinned != right.Pinned {
			if left.Pinned {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(left.ProfileID, right.ProfileID), cmp.Compare(left.RecordID, right.RecordID))
	})
	return result, nil
}
