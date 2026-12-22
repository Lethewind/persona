package vault

import (
	"bytes"
	"strings"
	"testing"
)

func TestPublicSalutation(t *testing.T) {
	for _, test := range []struct{ name, gender, display, alias, want string }{
		{"欧阳晓明", "male", "", "", "欧阳先生"}, {"司马晴", "female", "", "", "司马女士"},
		{"尉迟明", "", "", "", "尉迟*"}, {"吴芳", "", "", "", "吴*"},
		{"张琳", "female", "阿琳", "旧称呼", "阿琳"}, {"张琳", "female", "", "旧称呼", "旧称呼"},
		{"Ada Lovelace", "female", "", "", "Ada"}, {"Émile", "", "", "", "É*"},
	} {
		service := NewService(&memoryStore{})
		version := save(t, service, 0, Change{Subject: &Subject{"self", Person, "本人"}})
		values := map[string]string{"name": test.name}
		for key, value := range map[string]string{"gender": test.gender, "display_name": test.display, "alias": test.alias} {
			if value != "" {
				values[key] = value
			}
		}
		save(t, service, version, Change{Record: &Record{ID: "me", SubjectID: "self", TemplateID: "identity", Fields: values}})
		got, err := service.Project(Selection{RecordID: "me", Fields: []string{"name"}}, View{Channel: ChannelChat})
		if err != nil || got.Text != "" || !strings.Contains(got.Summary, test.want) || strings.Contains(got.Summary, test.name) {
			t.Errorf("%s: %+v, %v", test.name, got, err)
		}
		result, err := service.Search("", ChannelChat)
		if err != nil || len(result.Hits) != 1 || result.Hits[0].Summary != got.Summary {
			t.Errorf("search %s: %+v, %v", test.name, result, err)
		}
	}
}

func TestAddressSummaryKeepsOnlyCityAndPostalDefault(t *testing.T) {
	for _, test := range []struct{ province, city, postal, location, masked string }{
		{"浙江省", "杭州市", "310012", "浙江省杭州市", "310000"},
		{"北京市", "北京市", "100031", "北京市", "100000"},
		{"北京市", "海淀区", "100084", "北京市", "100000"},
		{"甲省", "乙市", "012345", "甲省乙市", "012***"},
		{"甲省", "乙市", "012x45", "甲省乙市", "****"},
	} {
		service, store, version := populated(t)
		record := Record{ID: "destination", TemplateID: "address", SubjectID: "self", Title: "目的地", Fields: map[string]string{
			"recipient": "张小明", "phone": "13812345678", "province": test.province, "city": test.city,
			"district": "隐私区", "detail": "私人街42号", "postal_code": test.postal,
		}}
		save(t, service, version, Change{Record: &record})
		before := bytes.Clone(store.payload)
		selection := Selection{RecordID: record.ID, Fields: []string{"province", "city", "district", "detail", "postal_code"}}
		got, err := service.Project(selection, View{Channel: ChannelChat})
		if err != nil || got.Text != "" || !strings.Contains(got.Summary, test.location) || !strings.Contains(got.Summary, test.masked) {
			t.Fatalf("city summary: %+v, %v", got, err)
		}
		result, err := service.Search("目的地", ChannelChat)
		if err != nil || len(result.Hits) != 1 || !strings.Contains(result.Hits[0].Summary, got.Summary) || !strings.Contains(result.Hits[0].Summary, "138****5678") {
			t.Fatalf("search: %+v, %v", result, err)
		}
		for _, secret := range []string{"北京市北京市", "海淀区", "隐私区", "私人街", "张小明", "13812345678", test.postal} {
			if strings.Contains(result.Hits[0].Summary, secret) {
				t.Errorf("%q escaped in %q", secret, result.Hits[0].Summary)
			}
		}
		if raw, err := service.Project(selection, ownerView); err != nil || !strings.Contains(raw.Text, test.postal) || !bytes.Equal(before, store.payload) {
			t.Fatalf("explicit postcode lost: %+v, %v", raw, err)
		}
	}
}

func TestSummaryIgnoresSecretContextAndPrivateSalutations(t *testing.T) {
	service, _, version := populated(t)
	record := Record{ID: "identity", TemplateID: "identity", SubjectID: "self", Title: "owner", Fields: map[string]string{
		"name": "李小明", "gender": "male", "display_name": "私密称呼", "alias": "本地别名",
	}}
	version = save(t, service, version, Change{Record: &record})
	for key, level := range map[string]Sensitivity{"gender": L3, "display_name": L2, "alias": L3} {
		var err error
		version, err = service.SetSensitivity(ActorOwnerUI, version, SensitivityChange{RecordID: record.ID, FieldKey: key, Level: level})
		if err != nil {
			t.Fatal(err)
		}
	}
	result, err := service.Search("owner", ChannelChat)
	if err != nil || len(result.Hits) != 1 || result.Hits[0].Summary != "姓名：李*" {
		t.Fatalf("sensitive context leaked: %+v, %v", result, err)
	}
}

func TestEmailSummary(t *testing.T) {
	for value, want := range map[string]string{"zhang@example.com": "z***@example.com", "李小明@domain.cn": "李***@domain.cn", "missing": "****", "@domain.cn": "****", "a@b@c": "****", "a@b.cn secret": "****"} {
		service, _, version := populated(t)
		save(t, service, version, Change{Record: &Record{ID: "email", TemplateID: "contact", SubjectID: "self", Fields: map[string]string{"email": value}}})
		got, err := service.Project(Selection{RecordID: "email", Fields: []string{"email"}}, View{Channel: ChannelChat})
		if err != nil || got.Summary != "邮箱："+want {
			t.Errorf("%q: %+v, %v", value, got, err)
		}
	}
}

func TestPostalSubsetUsesOnlyNonSecretCityContext(t *testing.T) {
	service, _, version := populated(t)
	version = save(t, service, version, Change{Record: &Record{
		ID: "postal", TemplateID: "address", SubjectID: "self", Fields: map[string]string{"city": "杭州市", "postal_code": "311121"},
	}})
	profile := Profile{ID: "postal-only", Title: "邮编组合", Slots: map[string]Binding{
		"postal_code": {RecordID: "postal", FieldKey: "postal_code"},
	}}
	version = save(t, service, version, Change{Profile: &profile})
	check := func(want string) {
		t.Helper()
		for _, selection := range []Selection{
			{RecordID: "postal", Fields: []string{"postal_code"}},
			{ProfileID: profile.ID, Fields: []string{"postal_code"}},
		} {
			got, err := service.Project(selection, View{Channel: ChannelChat})
			if err != nil || got.Summary != "邮编："+want || got.Text != "" {
				t.Fatalf("postal-only summary: %+v, %v", got, err)
			}
			raw, err := service.Project(selection, ownerView)
			if err != nil || raw.Text != "311121" {
				t.Fatalf("explicit postal code lost: %+v, %v", raw, err)
			}
		}
		result, err := service.Search(profile.Title, ChannelChat)
		if err != nil || len(result.Hits) != 1 || result.Hits[0].Summary != "邮编："+want {
			t.Fatalf("postal-only preview: %+v, %v", result, err)
		}
	}
	check("310000")
	if _, err := service.SetSensitivity(ActorOwnerUI, version, SensitivityChange{RecordID: "postal", FieldKey: "city", Level: L3}); err != nil {
		t.Fatal(err)
	}
	check("311***")
}

func TestRaisedTagFieldsAreMaskedInSummary(t *testing.T) {
	service, _, version := populated(t)
	version = save(t, service, version, Change{Record: &Record{
		ID: "doc", SubjectID: "self", TemplateID: "document", Title: "MyDoc",
		Fields: map[string]string{"doc_type": "护照", "doc_number": "E12345678"},
	}})
	hit, err := service.Search("MyDoc", ChannelOwnerUI)
	if err != nil || len(hit.Hits) != 1 || !strings.Contains(hit.Hits[0].Summary, "护照") {
		t.Fatalf("default L1 doc_type missing from summary: %+v, %v", hit, err)
	}
	if _, err := service.SetSensitivity(ActorOwnerUI, version, SensitivityChange{RecordID: "doc", FieldKey: "doc_type", Level: L2}); err != nil {
		t.Fatal(err)
	}
	hit, err = service.Search("MyDoc", ChannelOwnerUI)
	if err != nil || len(hit.Hits) != 1 || strings.Contains(hit.Hits[0].Summary, "护照") {
		t.Fatalf("raised L2 doc_type leaked in summary: %+v, %v", hit, err)
	}
}
