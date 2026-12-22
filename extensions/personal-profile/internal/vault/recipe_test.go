package vault

import (
	"errors"
	"strings"
	"testing"
)

func delivery() (map[string]Record, Profile) {
	records := map[string]Record{
		"person": {ID: "person", TemplateID: "identity", Fields: map[string]string{"name": "Sample"}},
		"phone":  {ID: "phone", TemplateID: "contact", Fields: map[string]string{"phone": "00012345678"}},
		"home": {ID: "home", TemplateID: "address", Fields: map[string]string{
			"recipient": "Other", "province": "甲省", "city": "乙市", "district": "丙区", "detail": "示例路42号",
		}},
	}
	profile := Profile{ID: "delivery", Title: "Home", Slots: map[string]Binding{
		"name": {"person", "name"}, "phone": {"phone", "phone"}, "province": {"home", "province"},
		"city": {"home", "city"}, "district": {"home", "district"}, "detail": {"home", "detail"},
	}}
	return records, profile
}

func TestRecipeAndSubsetOrder(t *testing.T) {
	records, profile := delivery()
	records["billing"] = Record{TemplateID: "invoice", Fields: map[string]string{
		"title": "Sample Co", "tax_id": "TAX-0000", "company_address": "Box 1", "company_phone": "0000",
		"bank": "Test Bank", "bank_account": "000000001234",
	}}
	profiles := map[string]Profile{profile.ID: profile}
	for _, test := range []struct {
		selection Selection
		want      string
	}{
		{Selection{ProfileID: "delivery", RecipeID: "delivery_full"}, "Sample 00012345678 甲省乙市丙区示例路42号"},
		{Selection{RecordID: "home", RecipeID: "address_full"}, "甲省乙市丙区示例路42号"},
		{Selection{RecordID: "home", RecipeID: "address_detail"}, "示例路42号"},
		{Selection{ProfileID: "delivery", RecipeID: "phone_only"}, "00012345678"},
		{Selection{RecordID: "billing", RecipeID: "invoice_tax_id"}, "TAX-0000"},
		{Selection{RecordID: "billing", RecipeID: "invoice_full"}, "抬头：Sample Co\n税号：TAX-0000\n单位地址：Box 1\n单位电话：0000\n开户行：Test Bank\n银行账号：000000001234"},
		{Selection{ProfileID: "delivery", Fields: []string{"district", "city", "province"}}, "甲省乙市丙区"},
		{Selection{ProfileID: "delivery", Fields: []string{"phone", "name"}}, "Sample 00012345678"},
		{Selection{RecordID: "home", Fields: []string{"detail", "recipient"}}, "Other 示例路42号"},
	} {
		fields, err := test.selection.resolve(&snapshot{Records: records, Profiles: profiles})
		if err != nil || format(fields) != test.want {
			t.Errorf("%+v: got %q, %v; want %q", test.selection, format(fields), err, test.want)
		}
	}
}

func TestDeliveryFromAddressAndLegacyProfile(t *testing.T) {
	service, _, version := populated(t)
	records, _ := delivery()
	home := records["home"]
	home.Title, home.SubjectID = "Home", "self"
	home.Fields["phone"] = "13812345678"
	save(t, service, version, Change{Record: &home})
	for _, test := range []struct {
		selection Selection
		want      string
	}{
		{Selection{RecordID: "home", RecipeID: "delivery_full"}, "Other 13812345678 甲省乙市丙区示例路42号"},
		{Selection{ProfileID: "delivery", RecipeID: "delivery_full"}, "Sample 00012345678 甲省乙市丙区示例路42号"},
	} {
		got, err := service.Project(test.selection, ownerView)
		if err != nil || got.Text != test.want || got.Sensitivity != L2 {
			t.Fatalf("%+v: %+v, %v", test.selection, got, err)
		}
	}
	info, err := buildRecordInfo(home, nil, "Self", false)
	if err != nil || len(info.AvailableRecipes) == 0 || info.AvailableRecipes[0].ID != "delivery_full" || info.Fields[1].Key != "phone" {
		t.Fatalf("address recipes: %+v, %v", info, err)
	}
}

func TestFlexibleEntriesAlongsideLegacyPairs(t *testing.T) {
	service, _, version := populated(t)
	record := Record{ID: "entry", SubjectID: "self", Title: "Test", TemplateID: "custom", Fields: map[string]string{
		"label_1": "旧字段", "value_1": "旧值", "entries": " 编号 : 12345\r\n\n等级：黄金\n时间: 10:00\n编号：45678",
	}}
	save(t, service, version, Change{Record: &record})
	selection := Selection{RecordID: record.ID, Fields: []string{"entries"}}
	const want = "编号：12345\n等级：黄金\n时间：10:00\n编号：45678"
	if got, err := service.Project(selection, ownerView); err != nil || got.Text != want {
		t.Fatalf("entries: %+v, %v", got, err)
	}
	if got, err := service.Project(selection, View{Channel: ChannelChat}); err != nil || got.Text != "" || strings.Count(got.Summary, "****") != 4 || strings.Contains(got.Summary, "黄金") || strings.Contains(got.Summary, "12345") {
		t.Fatalf("masked entries: %+v, %v", got, err)
	}
	selection.Fields = append(selection.Fields, "label_1", "value_1")
	if got, err := service.Project(selection, ownerView); err != nil || got.Text != "旧字段：旧值\n"+want {
		t.Fatalf("mixed entries: %+v, %v", got, err)
	}
}

func TestRejectInvalidBindingsAndSelections(t *testing.T) {
	records, profile := delivery()
	for _, selection := range []Selection{
		{}, {RecordID: "missing", Fields: []string{"name"}}, {ProfileID: "missing", RecipeID: "phone_only"},
		{RecordID: "person", ProfileID: "delivery", RecipeID: "phone_only"}, {RecordID: "person"},
		{RecordID: "phone", RecipeID: "delivery_full"}, {RecordID: "home", RecipeID: "unknown"},
		{RecordID: "person", Fields: []string{"name", "name"}}, {RecordID: "home", Fields: []string{"name"}},
		{ProfileID: "delivery", Fields: []string{"unknown"}}, {RecordID: "phone", RecipeID: "phone_only", Fields: []string{"phone"}},
	} {
		if _, err := selection.resolve(&snapshot{Records: records, Profiles: map[string]Profile{profile.ID: profile}}); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted %+v: %v", selection, err)
		}
	}
	for _, binding := range []Binding{{"gone", "name"}, {"person", "alias"}, {"phone", "phone"}} {
		profile.Slots["name"] = binding
		if _, err := profile.fields(records); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted bad binding %+v", binding)
		}
	}
	profile.Slots["name"] = Binding{"home", "recipient"}
	fields, err := profile.fields(records)
	if err != nil || fields[0].value != "Other" {
		t.Fatalf("recipient must fill the name slot: %v", err)
	}
}

func TestCardRecipesRespectFieldOrderAndChannel(t *testing.T) {
	service, _, version := populated(t)
	for _, test := range []struct {
		template string
		recipe   string
		catalog  string
		values   map[string]string
		level    Sensitivity
		want     string
	}{
		{"bank_card", "bank_transfer", "bank_xfer", map[string]string{
			"bank": "示例银行", "branch": "南区", "holder_name": "张三", "card_number": "000000009876",
		}, L3, "开户行：示例银行\n开户支行：南区\n持卡人：张三\n卡号：000000009876"},
		{"emergency_health", "emergency_card", "emerg_card", map[string]string{
			"emergency_contact_name": "李四", "emergency_relation": "兄弟", "emergency_contact_phone": "00012345678", "allergies": "secret",
		}, L2, "紧急联系人：李四\n关系：兄弟\n紧急联系电话：00012345678"},
		{"key_contact", "contact_card", "contact_card", map[string]string{
			"name": "张三", "relation": "家人", "phone": "00012345678", "address": "示例路",
		}, L2, "姓名：张三\n关系：家人\n手机号：00012345678\n常用地址：示例路"},
	} {
		record := Record{ID: test.template, SubjectID: "self", Title: "Test", TemplateID: test.template, Fields: test.values}
		version = save(t, service, version, Change{Record: &record})
		profile := Profile{ID: test.recipe, Title: "Test", Slots: map[string]Binding{}}
		for key := range test.values {
			profile.Slots[key] = Binding{record.ID, key}
		}
		version = save(t, service, version, Change{Profile: &profile})
		for _, selection := range []Selection{
			{RecordID: record.ID, RecipeID: test.recipe},
			{RecordID: record.ID, RecipeID: test.catalog},
			{ProfileID: profile.ID, RecipeID: test.recipe},
		} {
			got, err := service.Project(selection, ownerView)
			if err != nil || got.Text != test.want || got.Sensitivity != test.level {
				t.Fatalf("%+v owner: %+v, %v", selection, got, err)
			}
			if got, err := service.Project(selection, View{Channel: ChannelOwnerUI, Reveal: true}); !errors.Is(err, ErrForbidden) || got != (Projection{}) {
				t.Fatalf("untrusted reveal: %+v, %v", got, err)
			}
			got, err = service.Project(selection, View{Channel: ChannelChat, Reveal: true, ViewerDeviceID: device})
			if test.level == L3 {
				if !errors.Is(err, ErrForbidden) || got != (Projection{}) {
					t.Fatalf("secret recipe escaped: %+v, %v", got, err)
				}
			} else if err != nil || got.Sensitivity != L2 || got.Text != "" || !strings.Contains(got.Summary, "000****5678") {
				t.Fatalf("private recipe: %+v, %v", got, err)
			}
		}
	}
}

func TestCustomPairsUseOnlySelectedFields(t *testing.T) {
	service, _, version := populated(t)
	record := Record{ID: "entry", SubjectID: "self", Title: "Test", TemplateID: "custom", Fields: map[string]string{
		"category": "会员", "label_1": "编号", "value_1": "0123", "label_2": "等级", "value_3": "备注",
	}}
	save(t, service, version, Change{Record: &record})
	for _, test := range []struct {
		keys []string
		want string
	}{
		{[]string{"category", "value_1", "label_1", "label_2", "value_3"}, "分类：会员\n编号：0123\n字段名 2：等级\n字段值 3：备注"},
		{[]string{"category", "value_1"}, "分类：会员\n字段值 1：0123"},
		{[]string{"value_1"}, "0123"},
	} {
		got, err := service.Project(Selection{RecordID: record.ID, Fields: test.keys}, ownerView)
		if err != nil || got.Text != test.want {
			t.Fatalf("%v: %+v, %v", test.keys, got, err)
		}
	}
	got, err := service.Project(Selection{RecordID: record.ID, Fields: []string{"category", "label_1"}}, View{Channel: ChannelChat})
	if err != nil || got.Sensitivity != L1 || got.Text != "分类：会员\n字段名 1：编号" {
		t.Fatalf("unselected private value escaped: %+v, %v", got, err)
	}
}
