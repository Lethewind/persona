package vault

import (
	"slices"
	"strings"
)

type Recipe struct {
	ID     string
	Fields []string
}

func Recipes() []Recipe {
	return []Recipe{
		{"delivery_full", []string{"name", "phone", "province", "city", "district", "detail"}},
		{"address_full", []string{"province", "city", "district", "detail"}},
		{"address_detail", []string{"detail"}},
		{"phone_only", []string{"phone"}},
		{"invoice_tax_id", []string{"tax_id"}},
		{"invoice_full", []string{"title", "tax_id", "company_address", "company_phone", "bank", "bank_account"}},
		{"bank_xfer", []string{"bank", "branch", "holder_name", "card_number"}},
		{"emerg_card", []string{"emergency_contact_name", "emergency_relation", "emergency_contact_phone"}},
		{"contact_card", []string{"name", "relation", "phone", "address"}},
	}
}

func (recipe Recipe) CanonicalID() string {
	switch recipe.ID {
	case "bank_xfer":
		return "bank_transfer"
	case "emerg_card":
		return "emergency_card"
	default:
		return recipe.ID
	}
}

type Selection struct {
	RecordID  string
	ProfileID string
	RecipeID  string
	Fields    []string
}

func (selection Selection) resolve(state *snapshot) ([]field, error) {
	if (selection.RecordID == "") == (selection.ProfileID == "") || (selection.RecipeID == "") == (len(selection.Fields) == 0) {
		return nil, ErrInvalid
	}
	var available []field
	var err error
	if selection.RecordID != "" {
		available, err = state.Records[selection.RecordID].fields(state.CustomTypes)
	} else {
		available, err = state.Profiles[selection.ProfileID].fields(state.Records)
	}
	if err != nil {
		return nil, err
	}
	keys := selection.Fields
	if selection.RecipeID != "" {
		for _, recipe := range Recipes() {
			if recipe.ID == selection.RecipeID || recipe.CanonicalID() == selection.RecipeID {
				keys = recipe.Fields
				break
			}
		}
	}
	order := make(map[string]int, len(keys))
	for index, key := range keys {
		order[key] = index
	}
	var result []field
	for _, item := range available {
		if selection.RecipeID != "" {
			item.spec.Key = item.spec.Semantic
		}
		if _, ok := order[item.spec.Key]; ok {
			result = append(result, item)
		}
	}
	if len(result) == 0 || len(result) != len(keys) {
		return nil, ErrInvalid
	}
	if selection.RecipeID != "" {
		slices.SortFunc(result, func(left, right field) int {
			return order[left.spec.Key] - order[right.spec.Key]
		})
	}
	return result, nil
}

func format(fields []field) string {
	if len(fields) == 1 && len(fields[0].entries) == 0 {
		return fields[0].value
	}
	var parts []string
	address := false
	for _, item := range fields {
		switch item.spec.Semantic {
		case "province", "city", "district", "detail":
			if address {
				parts[len(parts)-1] += item.value
			} else {
				parts = append(parts, item.value)
			}
			address = true
		case "name", "alias", "phone", "purpose", "email", "postal_code", "address_type":
			parts = append(parts, item.value)
		default:
			return formatLabeled(fields)
		}
	}
	return strings.Join(parts, " ")
}

func formatLabeled(fields []field) string {
	var lines []string
	for index := 0; index < len(fields); index++ {
		item := fields[index]
		if len(item.entries) > 0 {
			lines = append(lines, item.formatEntries(false))
			continue
		}
		label, value := item.spec.Label, item.value
		if slot, ok := strings.CutPrefix(item.spec.Semantic, "label_"); ok && index+1 < len(fields) && fields[index+1].spec.Key == "value_"+slot {
			index++
			label, value = item.value, fields[index].value
		}
		lines = append(lines, label+"："+value)
	}
	return strings.Join(lines, "\n")
}
