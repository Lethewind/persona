package vault

import (
	"strings"
	"testing"
)

func TestDeriveTitlesOnlyWhenBlank(t *testing.T) {
	service := NewService(&memoryStore{})
	version := save(t, service, 0, Change{Subject: &Subject{"self", Person, "本人"}})
	for _, test := range []struct {
		template string
		values   map[string]string
		want     string
	}{
		{"identity", map[string]string{"name": "王晓明", "display_name": "小王"}, "王晓明"},
		{"identity", map[string]string{"display_name": "小王"}, "小王"},
		{"address", map[string]string{"address_type": "家", "detail": "示例街"}, "家"},
		{"address", map[string]string{"district": "西湖区", "detail": "示例街19号"}, "西湖区示例街19号"},
		{"bank_card", map[string]string{"bank": "民生银行", "card_type": "借记卡", "card_number": "123456789012"}, "民生银行 · 借记卡"},
		{"bank_card", map[string]string{"bank": "招商银行", "account_alias": "工资卡", "card_type": "借记卡", "card_number": "123456789012"}, "招商银行 · 工资卡"},
		{"document", map[string]string{"doc_type": "护照"}, "护照"},
		{"invoice", map[string]string{"title": "公司"}, "公司"},
		{"contact", map[string]string{"purpose": "工作", "phone": "13812345678"}, "工作"},
		{"contact", map[string]string{"phone": "13812345678"}, "138****5678"},
		{"key_contact", map[string]string{"name": "家人"}, "家人"},
		{"utility_account", map[string]string{"service_type": "电费", "provider": "电力公司"}, "电费 · 电力公司"},
		{"custom", map[string]string{"category": "爱好", "entries": "运动: 篮球"}, "爱好"},
		{"custom", map[string]string{"entries": "\n 运动：篮球\n城市: 苏州"}, "运动"},
		{"custom", map[string]string{"label_1": "编号", "value_1": "9527"}, "编号"},
		{"vehicle", map[string]string{"plate_number": "京A12345", "model": "Civic"}, "京A12345 · Civic"},
		{"vehicle", map[string]string{"plate_number": "京B00123"}, "京B00123"},
		{"vehicle", map[string]string{"model": "Civic"}, "Civic"},
		{"insurance", map[string]string{"insurer": "平安", "policy_type": "医疗险"}, "平安 · 医疗险"},
		{"membership", map[string]string{"program": "Sky", "tier": "Gold"}, "Sky · Gold"},
		{"membership", map[string]string{"program": "Sky"}, "Sky"},
		{"emergency_health", map[string]string{"blood_type": "AB"}, "紧急健康"},
	} {
		record := Record{ID: test.want, SubjectID: "self", TemplateID: test.template, Fields: test.values}
		for _, title := range []string{"  ", " 我的标题 "} {
			record.Title = title
			version = save(t, service, version, Change{Record: &record})
			state, err := service.loadAt(version)
			if err != nil {
				t.Fatal(err)
			}
			want := title
			if strings.TrimSpace(title) == "" {
				want = test.want
			}
			if got := state.Records[record.ID].Title; got != want {
				t.Errorf("%s: got %q, want %q", test.template, got, want)
			}
		}
	}
}

func TestAutoTitlesDoNotBypassMasks(t *testing.T) {
	service := NewService(&memoryStore{})
	version := save(t, service, 0, Change{Subject: &Subject{"self", Person, "本人"}})
	for template, values := range map[string]map[string]string{
		"identity":  {"name": "王晓明"},
		"address":   {"detail": "示例街19号", "city": "杭州"},
		"bank_card": {"bank": "银行", "card_number": "123456789012"},
	} {
		version = save(t, service, version, Change{Record: &Record{ID: template, SubjectID: "self", TemplateID: template, Fields: values}})
	}
	for _, query := range []string{"王晓明", "示例街", "9012"} {
		if result, err := service.Search(query, ChannelChat); err != nil || len(result.Hits) != 0 {
			t.Fatalf("chat probed auto title %q: %+v, %v", query, result, err)
		}
	}
	masked, err := service.InspectOwner(ActorOwnerUI, View{Channel: ChannelOwnerUI})
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range masked.Records {
		if record.Title == "" || strings.Contains(record.Title, "王晓明") || strings.Contains(record.Title, "示例街") {
			t.Fatalf("unsafe title %q", record.Title)
		}
	}
}

func TestExplicitTitleMatchingPreviousSuggestionIsPreserved(t *testing.T) {
	service, _, version := populated(t)
	record := Record{ID: "work", TemplateID: "contact", SubjectID: "self", Fields: map[string]string{"purpose": "工作"}}
	version = save(t, service, version, Change{Record: &record})
	record.Title, record.Fields["purpose"] = "工作", "通勤"
	version = save(t, service, version, Change{Record: &record})
	draft, err := service.PrepareDraft(Record{ID: record.ID, Fields: map[string]string{"purpose": "出差"}})
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := service.CommitDraft(draft.DraftID, version, "edit-purpose")
	if err != nil {
		t.Fatal(err)
	}
	state, err := service.loadAt(receipt.Version)
	if err != nil {
		t.Fatal(err)
	}
	if got := state.Records[record.ID]; got.Title != "工作" || got.AutoTitle || got.Fields["purpose"] != "出差" {
		t.Fatalf("field edit did not retain the explicit title: %+v", got)
	}
}

func TestMyCardRefreshesOnlyAutomaticTitles(t *testing.T) {
	service := NewService(&memoryStore{})
	version, err := service.SaveMyCard(ActorOwnerUI, 0, MyCard{Name: "张明", Phone: "13812345678"})
	if err != nil {
		t.Fatal(err)
	}
	state, err := service.loadAt(version)
	if err != nil {
		t.Fatal(err)
	}
	identity := state.primaryRecord("identity")
	identity.Fields["name"] = "张晓明"
	version = save(t, service, version, Change{Record: &identity})
	version, err = service.SaveMyCard(ActorOwnerUI, version, MyCard{Name: "张小明", Phone: "13912349999"})
	if err != nil {
		t.Fatal(err)
	}
	state, err = service.loadAt(version)
	if err != nil {
		t.Fatal(err)
	}
	if got := state.primaryRecord("identity"); got.Title != "张明" || got.AutoTitle {
		t.Fatalf("owner-supplied title changed: %+v", got)
	}
	if got := state.primaryRecord("contact"); got.Title != "139****9999" || !got.AutoTitle {
		t.Fatalf("automatic title not refreshed: %+v", got)
	}
}

func TestMaskedOwnerTitlesDistinguishDocumentsCardsAndLegacyGenericTitles(t *testing.T) {
	service := NewService(&memoryStore{})
	version := save(t, service, 0, Change{Subject: &Subject{"self", Person, "本人"}})
	for _, rec := range []Record{
		{ID: "doc_id", SubjectID: "self", TemplateID: "document", Fields: map[string]string{"doc_type": "居民身份证", "doc_number": "110101199001014444"}},
		{ID: "doc_pass", SubjectID: "self", TemplateID: "document", Fields: map[string]string{"doc_type": "护照", "doc_number": "E12345678"}},
		{ID: "doc_legacy", SubjectID: "self", TemplateID: "document", Title: "证件", Fields: map[string]string{"doc_type": "驾驶证", "doc_number": "D12345678"}},
		{ID: "doc_custom", SubjectID: "self", TemplateID: "document", Title: "旧护照", Fields: map[string]string{"doc_type": "护照", "doc_number": "E99998888"}},
		{ID: "card_alias", SubjectID: "self", TemplateID: "bank_card", Fields: map[string]string{"bank": "招商银行", "account_alias": "工资卡", "card_type": "借记卡", "card_number": "6225880100004321"}},
		{ID: "card_type", SubjectID: "self", TemplateID: "bank_card", Fields: map[string]string{"bank": "招商银行", "card_type": "储蓄卡", "card_number": "6225880100001111"}},
		{ID: "addr_work", SubjectID: "self", TemplateID: "address", Fields: map[string]string{"address_type": "公司", "detail": "秘密街道88号"}},
		{ID: "util_power", SubjectID: "self", TemplateID: "utility_account", Fields: map[string]string{"service_type": "电费", "provider": "国家电网", "account_number": "900123456789"}},
		{ID: "kc_spouse", SubjectID: "self", TemplateID: "key_contact", Fields: map[string]string{"name": "林某某", "relation": "配偶", "phone": "13812345678"}},
	} {
		version = save(t, service, version, Change{Record: &rec})
	}
	masked, err := service.InspectOwner(ActorOwnerUI, View{Channel: ChannelOwnerUI})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range masked.Records {
		got[r.ID] = r.Title
	}
	want := map[string]string{
		"doc_id":     "居民身份证",
		"doc_pass":   "护照",
		"doc_legacy": "驾驶证",
		"doc_custom": "旧护照",
		"card_alias": "招商银行 · 工资卡",
		"card_type":  "招商银行 · 储蓄卡",
		"addr_work":  "公司",
		"util_power": "电费 · 国家电网",
		"kc_spouse":  "配偶",
	}
	for id, expected := range want {
		if got[id] != expected {
			t.Errorf("%s: masked title = %q, want %q", id, got[id], expected)
		}
	}
	// Raising doc_type to L2 must hide it from the masked title immediately.
	if _, err := service.SetSensitivity(ActorOwnerUI, version, SensitivityChange{RecordID: "doc_id", FieldKey: "doc_type", Level: L2}); err != nil {
		t.Fatal(err)
	}
	masked, err = service.InspectOwner(ActorOwnerUI, View{Channel: ChannelOwnerUI})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range masked.Records {
		if r.ID == "doc_id" && r.Title != "证件" {
			t.Fatalf("raised doc_type leaked into masked title: %q", r.Title)
		}
	}
}
