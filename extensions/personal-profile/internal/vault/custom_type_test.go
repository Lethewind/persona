package vault

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/store"
)

func warrantyType() CustomType {
	return CustomType{ID: "ct_device-1", Name: "Warranty", Description: "Device coverage", Icon: "cpu", Fields: []CustomFieldSpec{
		{Key: "name", Label: "Product", Widget: WidgetText, DefaultSensitivity: L1},
		{Key: "entries", Label: "Details", Widget: WidgetTextarea},
		{Key: "serial", Label: "Serial", Widget: WidgetNumber},
		{Key: "help", Label: "Support", Widget: WidgetPhone},
		{Key: "mail", Label: "Email", Widget: WidgetEmail},
		{Key: "ends", Label: "Warranty ends", Widget: WidgetDate, ExpiryAlert: true},
		{Key: "plan", Label: "Plan", Widget: WidgetSelect, Options: []string{"Basic", "Plus"}},
		{Key: "city", Label: "Private", Widget: WidgetText, DefaultSensitivity: L3},
	}}
}

func TestCustomTypeLifecycle(t *testing.T) {
	svc, backend, v := populated(t)
	ct := warrantyType()
	if _, err := svc.SaveCustomType(ActorAssistant, v, ct); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	now := time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }
	v, err := svc.SaveCustomType(ActorOwnerUI, v, ct)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DeleteCustomType(ActorAssistant, v, ct.ID); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := svc.SaveCustomType(ActorOwnerUI, v-1, ct); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	record := Record{ID: "a", TemplateID: ct.ID, SubjectID: "self", Fields: map[string]string{
		"name": "Laptop", "entries": "First line\nSecond line", "serial": "SN00012345", "help": "13812345678", "mail": "user@example.org", "ends": "2028-02-01", "plan": "Plus", "city": "SECRET",
	}}
	v = save(t, svc, v, Change{Record: &record})
	before := bytes.Clone(backend.payload)
	for k, bad := range map[string]string{"plan": "unknown", "ends": "2027-02-29", "unexpected": "value"} {
		original := record.Fields[k]
		record.Fields[k] = bad
		if _, err := svc.Save(ActorOwnerUI, v, Change{Record: &record}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v", k, err)
		}
		if original == "" {
			delete(record.Fields, k)
		} else {
			record.Fields[k] = original
		}
	}
	for _, edit := range []func(*CustomType){
		func(c *CustomType) { c.Fields = c.Fields[1:] },
		func(c *CustomType) { c.Fields[6].Options = []string{"Basic"} },
		func(c *CustomType) { c.Fields[0].Widget = WidgetDate },
		func(c *CustomType) { c.Fields[7].DefaultSensitivity = L1 },
	} {
		next := warrantyType()
		edit(&next)
		if _, err := svc.SaveCustomType(ActorOwnerUI, v, next); !errors.Is(err, ErrInUse) {
			t.Fatalf("schema edit: %v", err)
		}
	}
	if _, err := svc.DeleteCustomType(ActorOwnerUI, v, ct.ID); !errors.Is(err, ErrInUse) || !bytes.Equal(backend.payload, before) {
		t.Fatal("unsafe edit persisted", err)
	}
	ct.Name = "Repairs"
	ct.Fields[0].Label = "Device"
	ct.Fields = append(ct.Fields, CustomFieldSpec{Key: "extra", Label: "Extra", Widget: WidgetText})
	svc.now = func() time.Time { return now.Add(time.Hour) }
	v, err = svc.SaveCustomType(ActorOwnerUI, v, ct)
	if err != nil {
		t.Fatal(err)
	}
	svc = NewService(backend)
	owner, err := svc.InspectOwner(ActorOwnerUI, View{Channel: ChannelOwnerUI})
	if err != nil || len(owner.CustomTypes) != 1 {
		t.Fatal(err)
	}
	got := owner.CustomTypes[0]
	if got.Name != "Repairs" || !got.CreatedAt.Equal(now) || !got.UpdatedAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("metadata: %+v", got)
	}
	idx := slices.IndexFunc(owner.Records, func(r RecordInfo) bool { return r.ID == "a" })
	if idx < 0 || owner.Records[idx].Title != "Laptop" || owner.Records[idx].MaxSensitivity != L3 {
		t.Fatalf("custom owner record: %+v", owner.Records)
	}
	for _, q := range []string{"Repairs", "Laptop", "2345"} {
		hits, err := svc.Search(q, ChannelChat)
		if err != nil || len(hits.Hits) != 1 {
			t.Fatalf("%s: %+v %v", q, hits, err)
		}
		summary := hits.Hits[0].Summary
		for _, want := range []string{"Device：Laptop", "****2345", "138****5678", "u***@example.org"} {
			if !strings.Contains(summary, want) {
				t.Errorf("missing %s: %s", want, summary)
			}
		}
		for _, secret := range []string{"SECRET", "First line", "SN000", "Plus", "user@"} {
			if strings.Contains(summary, secret) {
				t.Errorf("summary leaked %s", secret)
			}
		}
	}
	alerts, err := svc.ExpiryAlerts(now, 31)
	if err != nil || len(alerts) != 1 || alerts[0].FieldKey != "ends" || alerts[0].DaysLeft != 31 {
		t.Fatalf("alerts: %+v, %v", alerts, err)
	}
	sel := Selection{RecordID: "a", Fields: []string{"city"}}
	if _, err := svc.Project(sel, View{Channel: ChannelChat, OneTimeReveal: true}); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := svc.PrepareDraft(Record{ID: "a", Fields: map[string]string{"name": "Changed"}}); !errors.Is(err, ErrForbidden) {
		t.Fatal("custom draft", err)
	}
	if _, err := svc.SetSensitivity(ActorOwnerUI, v, SensitivityChange{RecordID: "a", FieldKey: "serial", Level: L1}); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatal(err)
	}
	v, err = svc.SetSensitivity(ActorOwnerUI, v, SensitivityChange{RecordID: "a", FieldKey: "ends", Level: L3})
	if err != nil {
		t.Fatal(err)
	}
	if alerts, err := svc.ExpiryAlerts(now, 31); err != nil || len(alerts) != 0 {
		t.Fatal("secret date escaped", err)
	}
	v, err = svc.Delete(ActorOwnerUI, v, DeleteTarget{RecordID: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DeleteCustomType(ActorOwnerUI, v-1, ct.ID); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err := svc.DeleteCustomType(ActorOwnerUI, v, ct.ID); err != nil || bytes.Contains(backend.payload, []byte("custom_types")) {
		t.Fatal("delete", err)
	}
}

func TestCustomTypeBoundary(t *testing.T) {
	svc := NewService(&memoryStore{})
	for _, edit := range []func(*CustomType){
		func(c *CustomType) { c.ID = "identity" }, func(c *CustomType) { c.ID = "ct_" }, func(c *CustomType) { c.ID = "ct_bad/A" },
		func(c *CustomType) { c.Name = " " }, func(c *CustomType) { c.Name = strings.Repeat("名", 41) },
		func(c *CustomType) { c.Description = strings.Repeat("字", 81) }, func(c *CustomType) { c.Icon = "x.svg" },
		func(c *CustomType) { c.Fields = nil }, func(c *CustomType) { c.Fields = make([]CustomFieldSpec, 21) },
		func(c *CustomType) { c.Fields[1].Key = "bad-key" }, func(c *CustomType) { c.Fields[1].Key = "name" },
		func(c *CustomType) { c.Fields[0].Label = "" }, func(c *CustomType) { c.Fields[0].Label = strings.Repeat("字", 41) },
		func(c *CustomType) { c.Fields[0].Widget = "bad" }, func(c *CustomType) { c.Fields[0].ExpiryAlert = true },
		func(c *CustomType) { c.Fields[0].Options = []string{"bad"} }, func(c *CustomType) { c.Fields[0].DefaultSensitivity = 4 },
		func(c *CustomType) { c.Fields[6].Options = nil }, func(c *CustomType) { c.Fields[6].Options = []string{" "} },
		func(c *CustomType) { c.Fields[6].Options = []string{"x", "x"} }, func(c *CustomType) { c.Fields[6].Options = make([]string, 21) },
	} {
		ct := warrantyType()
		edit(&ct)
		if _, err := svc.SaveCustomType(ActorOwnerUI, 0, ct); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid schema %+v: %v", ct, err)
		}
	}
	for _, bad := range []string{"password", "CVV", "OTP", "PIN", "door code", "口令", "API key"} {
		for _, edit := range []func(*CustomType){
			func(c *CustomType) { c.Name = bad }, func(c *CustomType) { c.Description = bad },
			func(c *CustomType) { c.Fields[0].Label = bad }, func(c *CustomType) { c.Fields[6].Options[0] = bad },
		} {
			ct := warrantyType()
			edit(&ct)
			if _, err := svc.SaveCustomType(ActorOwnerUI, 0, ct); !errors.Is(err, ErrForbidden) {
				t.Fatalf("%s: %v", bad, err)
			}
		}
	}
	ct := warrantyType()
	v, err := svc.SaveCustomType(ActorOwnerUI, 0, ct)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"CVV 123", "password", "PIN", "door code", "API key", "OTP"} {
		if _, _, err := svc.EditRecord(ActorOwnerUI, v, RecordEdit{TemplateID: ct.ID, Fields: map[string]string{"entries": bad}}); !errors.Is(err, ErrForbidden) {
			t.Fatalf("%s: %v", bad, err)
		}
	}
}

func TestLegacyVaultWithAllTenTemplatesSurvivesCustomTypes(t *testing.T) {
	const old = `{"schema":1,"subjects":{"me":{"id":"me","kind":"person","title":"Me"}},
    "records":{
        "a":{"id":"a","template_id":"identity","subject_id":"me","title":"Me","fields":{"name":"Old name","alias":"Old alias"}},
        "b":{"id":"b","template_id":"contact","subject_id":"me","title":"Work","fields":{"phone":"13812345678"},"field_sensitivity":{"phone":3}},
        "c":{"id":"c","template_id":"address","subject_id":"me","title":"Home","fields":{"city":"City","postal_code":"000000"}},
        "d":{"id":"d","template_id":"invoice","subject_id":"me","title":"Business","fields":{"tax_id":"0012345678"}},
        "e":{"id":"e","template_id":"bank_card","subject_id":"me","title":"Card","fields":{"card_number":"123456789"}},
        "f":{"id":"f","template_id":"document","subject_id":"me","title":"ID","fields":{"expiry_date":"2028-01-01"}},
        "g":{"id":"g","template_id":"utility_account","subject_id":"me","title":"Gas","fields":{"provider":"Town"}},
        "h":{"id":"h","template_id":"emergency_health","subject_id":"me","title":"Health","fields":{"blood_type":"A"}},
        "i":{"id":"i","template_id":"key_contact","subject_id":"me","title":"Family","fields":{"name":"Parent"}},
        "j":{"id":"j","template_id":"custom","subject_id":"me","title":"Old","fields":{"label_1":"Code","value_1":"0042","label_3":"Last","value_3":"9999","entries":"More: data"}}
    },"profiles":{"work":{"id":"work","title":"Work","slots":{"phone":{"record_id":"b","field_key":"phone"}}}},
    "applied_requests":{"prior":true},"copy_preferences":{"address":["city"]}}`
	dir := t.TempDir()
	open := func() *Service {
		f, err := store.Open(dir, strings.Repeat("cd", 32))
		if err != nil {
			t.Fatal(err)
		}
		return NewService(f)
	}
	if _, err := open().store.Save(0, []byte(old)); err != nil {
		t.Fatal(err)
	}
	before, err := open().loadAt(1)
	if err != nil || len(before.Records) != 10 || before.CustomTypes != nil {
		t.Fatal("schema 1", err)
	}
	for i, id := range []string{"ct_z", "ct_b", "ct_a"} {
		ct := warrantyType()
		ct.ID = id
		if i == 0 {
			ct.Name = "Z"
		}
		if _, err := open().SaveCustomType(ActorOwnerUI, uint64(i+1), ct); err != nil {
			t.Fatal(err)
		}
	}
	after, err := open().loadAt(4)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := after.ownerState(4, true)
	if err != nil || len(owner.Records) != 10 || len(owner.CustomTypes) != 3 || !slices.Equal([]string{owner.CustomTypes[0].ID, owner.CustomTypes[1].ID, owner.CustomTypes[2].ID}, []string{"ct_a", "ct_b", "ct_z"}) {
		t.Fatal("owner projection", err)
	}
	after.CustomTypes, after.Audit = nil, nil
	if !reflect.DeepEqual(before, after) {
		t.Fatal("legacy data changed")
	}
}
