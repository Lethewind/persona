package vault

import (
	"errors"
	"testing"
)

func TestTemplateAllowlistAndDefaults(t *testing.T) {
	defaults := map[string]map[string]Sensitivity{
		"identity":         {"name": L2, "alias": L1, "gender": L2, "display_name": L1},
		"contact":          {"phone": L2, "purpose": L1, "email": L2},
		"address":          {"recipient": L2, "phone": L2, "province": L2, "city": L2, "district": L2, "detail": L2, "postal_code": L2, "address_type": L1},
		"invoice":          {"title": L1, "tax_id": L2, "company_address": L1, "company_phone": L2, "bank": L1, "bank_account": L3},
		"bank_card":        {"account_alias": L1, "bank": L1, "branch": L2, "card_type": L1, "holder_name": L2, "card_number": L3},
		"document":         {"doc_type": L1, "holder_name": L2, "doc_number": L3, "issuing_authority": L2, "issue_date": L2, "expiry_date": L2},
		"utility_account":  {"service_type": L1, "provider": L1, "account_number": L2, "note": L2},
		"emergency_health": {"blood_type": L3, "allergies": L3, "medical_notes": L3, "emergency_contact_name": L2, "emergency_contact_phone": L2, "emergency_relation": L2},
		"key_contact":      {"name": L2, "relation": L1, "phone": L2, "alt_phone": L2, "address": L2, "birthday": L2, "note": L2},
		"vehicle":          {"plate_number": L2, "model": L1, "vin": L3, "engine_number": L3, "insurer": L1, "inspection_expiry": L1, "insurance_expiry": L1, "note": L2},
		"insurance":        {"policy_type": L1, "insurer": L1, "insured_person": L2, "policy_number": L3, "claim_phone": L1, "effective_date": L1, "expiry_date": L1, "note": L2},
		"membership":       {"program": L1, "member_number": L2, "tier": L1, "bound_phone": L2, "expiry_date": L1, "note": L2},
		"custom":           {"category": L1, "entries": L2, "label_1": L1, "value_1": L2, "label_2": L1, "value_2": L2, "label_3": L1, "value_3": L2},
	}
	for _, template := range BuiltinTemplates() {
		for _, spec := range template.Fields {
			want := defaults[template.ID][spec.Key]
			kind, mask := Text, Hidden
			switch spec.Key {
			case "phone", "alt_phone", "company_phone", "emergency_contact_phone", "claim_phone", "bound_phone":
				kind, mask = Phone, PhoneMask
			case "bank_account", "card_number", "vin", "engine_number", "policy_number", "member_number":
				kind, mask = Number, LastFour
			case "doc_number", "account_number", "tax_id":
				mask = LastFour
			case "postal_code":
				kind = Number
			case "email":
				kind = Email
			}
			record := sampleRecord(template.ID, spec.Key)
			fields, err := record.fields(nil)
			if err != nil || want == Inherit || fields[0].level != want || spec.Label == "" || spec.Type != kind || spec.Mask != mask {
				t.Fatalf("invalid or unclassified field %s.%s: %v", template.ID, spec.Key, err)
			}
			delete(defaults[template.ID], spec.Key)
		}
	}
	for id, missing := range defaults {
		if len(missing) != 0 {
			t.Errorf("%s missing %v", id, missing)
		}
	}
	for _, semantic := range []string{"national_id", "passport", "bank_card"} {
		if defaultSensitivity(semantic) != L3 {
			t.Errorf("unprotected %s", semantic)
		}
	}
}

func sampleRecord(template, key string) Record {
	value := "2024-02-29"
	switch key {
	case "gender":
		value = "female"
	case "entries":
		value = "会员: 123456"
	}
	return Record{TemplateID: template, Fields: map[string]string{key: value}}
}

func TestOptionalGender(t *testing.T) {
	for _, gender := range []string{"male", "female", ""} {
		record := Record{TemplateID: "identity", Fields: map[string]string{"name": "王五", "gender": gender}}
		if _, err := record.fields(nil); err != nil {
			t.Fatalf("gender %q: %v", gender, err)
		}
	}
	if _, err := (Record{TemplateID: "identity", Fields: map[string]string{"gender": "other"}}).fields(nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid gender: %v", err)
	}
}

func TestCustomEntriesRejectInvalidLinesAndCredentials(t *testing.T) {
	service, store, version := populated(t)
	for _, input := range []string{"no separator", ": value", "empty： ", "ok: 1\nbad"} {
		record := Record{TemplateID: "custom", Fields: map[string]string{"entries": input}}
		if _, err := record.fields(nil); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted %q: %v", input, err)
		}
	}
	for _, input := range []string{"CVV：123", "PiN: 1234", "备注: otp 000000", "door-code: 0000", "验证码：123", "密码: x", "服务：password", "API key: x", "Passphrase: x", "令牌: x"} {
		record := Record{ID: "custom", TemplateID: "custom", Title: "Test", SubjectID: "self", Fields: map[string]string{"entries": "a: b\n" + input + "\nc: d"}}
		if _, err := service.Save(ActorOwnerUI, version, Change{Record: &record}); !errors.Is(err, ErrForbidden) {
			t.Fatalf("owner accepted %q: %v", input, err)
		}
		record.ID = ""
		if _, err := service.PrepareDraft(record); !errors.Is(err, ErrForbidden) {
			t.Fatalf("draft accepted %q: %v", input, err)
		}
	}
	if store.version != version {
		t.Fatal("invalid entries were persisted")
	}
}

func TestCalendarFieldsRejectInvalidDates(t *testing.T) {
	service, store, version := populated(t)
	for key, template := range map[string]string{"issue_date": "document", "expiry_date": "document", "birthday": "key_contact"} {
		record := Record{ID: key, TemplateID: template, SubjectID: "self", Title: "Test", Fields: map[string]string{key: "2024-02-29"}}
		version = save(t, service, version, Change{Record: &record})
		for _, value := range []string{"2023-02-29", "2024-04-31", "2024-00-01", "2024-1-01", "2024-01-1", "2024/01/01", " 2024-01-01", "2024-01-01T00:00:00Z"} {
			record.Fields[key] = value
			if _, err := service.Save(ActorOwnerUI, version, Change{Record: &record}); !errors.Is(err, ErrInvalid) || store.version != version {
				t.Fatalf("invalid %s %q: %v", key, value, err)
			}
		}
	}
	if _, err := service.PrepareDraft(Record{ID: "birthday", Fields: map[string]string{"birthday": "2025-02-29"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("draft accepted an invalid birthday: %v", err)
	}
}

func TestCustomFieldsRejectCredentials(t *testing.T) {
	service, store, version := populated(t)
	for _, key := range []string{"category", "label_1", "value_1", "label_2", "value_2", "label_3", "value_3"} {
		for _, value := range []string{"CVV", "cVc2", "OTP: 123456", "pin", "password", "PassCode", "门禁密码", "Wi-Fi 密码", "Wi-Fi key", "验证码"} {
			record := Record{ID: "entry", SubjectID: "self", TemplateID: "custom", Title: "Test", Fields: map[string]string{key: value}}
			if _, err := service.Save(ActorOwnerUI, version, Change{Record: &record}); !errors.Is(err, ErrForbidden) {
				t.Fatalf("owner %s: %v", key, err)
			}
			record.ID = ""
			if draft, err := service.PrepareDraft(record); !errors.Is(err, ErrForbidden) || draft != (Draft{}) {
				t.Fatalf("draft %s: %v", key, err)
			}
		}
	}
	if store.version != version {
		t.Fatal("rejected credentials changed the vault")
	}
	if _, err := (Record{TemplateID: "custom", Fields: map[string]string{"value_4": "extra"}}).fields(nil); !errors.Is(err, ErrInvalid) {
		t.Fatal("custom accepted an unregistered slot")
	}
}

func TestRejectInvalidRecordFields(t *testing.T) {
	for _, record := range []Record{
		{TemplateID: "custom", Fields: map[string]string{"name": "sample"}},
		{TemplateID: "identity"},
		{TemplateID: "identity", Fields: map[string]string{"name": "  "}},
		{TemplateID: "identity", Fields: map[string]string{"name": "sample"}, Sensitivity: 4},
		{TemplateID: "identity", Fields: map[string]string{"name": "sample"}, FieldSensitivity: map[string]Sensitivity{"alias": L1}},
		{TemplateID: "identity", Fields: map[string]string{"name": "sample"}, FieldSensitivity: map[string]Sensitivity{"name": 4}},
	} {
		if _, err := record.fields(nil); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted invalid record: %+v", record)
		}
	}
	for _, key := range []string{"cvv", "otp", "pin", "door_code", "wifi_password", "password"} {
		for _, template := range Templates() {
			if _, err := (Record{TemplateID: template.ID, Fields: map[string]string{key: "sample"}}).fields(nil); !errors.Is(err, ErrInvalid) {
				t.Errorf("accepted %s.%s", template.ID, key)
			}
		}
	}
}
