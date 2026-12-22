package vault

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/store"
)

func TestMyCardAtomicOwnerEdits(t *testing.T) {
	backend := &memoryStore{}
	service := NewService(backend)
	card, err := service.MyCard()
	if err != nil || card != (MyCard{}) || backend.payload != nil {
		t.Fatalf("empty read created data: %+v, %v", card, err)
	}
	card = MyCard{Name: "诸葛晓明", Gender: "male", Phone: "13812345678", Email: "zhang@example.com", PublicSummary: "injected", DefaultCity: "ignored"}
	if _, err := service.SaveMyCard(ActorAssistant, 0, card); !errors.Is(err, ErrForbidden) {
		t.Fatalf("assistant save: %v", err)
	}
	version, err := service.SaveMyCard(ActorOwnerUI, 0, card)
	if err != nil || version != 1 || bytes.Contains(backend.payload, []byte("injected")) || bytes.Contains(backend.payload, []byte("ignored")) {
		t.Fatalf("first save: v%d, %v", version, err)
	}
	got, err := NewService(backend).MyCard()
	if err != nil || got.Version != version || got.Name != card.Name || got.Gender != card.Gender || got.DisplayName != "" || got.Phone != card.Phone || got.Email != card.Email || got.DefaultCity != "" {
		t.Fatalf("read card: %+v, %v", got, err)
	}
	for _, want := range []string{"诸葛先生", "138****5678", "z***@example.com"} {
		if !strings.Contains(got.PublicSummary, want) {
			t.Errorf("missing %q from %q", want, got.PublicSummary)
		}
	}
	before := bytes.Clone(backend.payload)
	if _, err := service.SaveMyCard(ActorOwnerUI, 0, card); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale save: %v", err)
	}
	card.Gender = "invalid"
	if _, err := service.SaveMyCard(ActorOwnerUI, version, card); !errors.Is(err, ErrInvalid) || !bytes.Equal(before, backend.payload) {
		t.Fatalf("invalid save: %v", err)
	}
	card.Gender, card.Email, card.DisplayName = "", "", "阿明"
	version, err = service.SaveMyCard(ActorOwnerUI, version, card)
	if err != nil || version != 2 {
		t.Fatal(err)
	}
	state, err := service.loadAt(version)
	if err != nil || len(state.Subjects) != 1 || state.Subjects["subj_self"].Kind != Person || len(state.Records) != 2 || len(state.Audit) != 2 || len(state.Profiles) != 0 {
		t.Fatalf("expected two records in one snapshot: %+v, %v", state, err)
	}
	got, err = service.MyCard()
	if err != nil || got.Gender != "" || got.Email != "" || got.DisplayName != "阿明" || !strings.Contains(got.PublicSummary, "阿明") || strings.Contains(got.PublicSummary, "诸葛") {
		t.Fatalf("updated card: %+v, %v", got, err)
	}
}

func TestMyCardUsesLegacyEncryptedRecordsInPlace(t *testing.T) {
	const legacy = `{"schema":1,"subjects":{"subj_self":{"id":"subj_self","kind":"person","title":"原主体"},"other":{"id":"other","kind":"person","title":"家人"}},"records":{
		"id":{"id":"id","template_id":"identity","subject_id":"subj_self","title":"证件姓名","tags":["旧标签"],"fields":{"name":"王小明","alias":"老王"},"created_at":"2026-01-01T00:00:00Z"},
		"a":{"id":"a","template_id":"contact","subject_id":"subj_self","title":"备用","fields":{"phone":"13911111111"}},
		"z":{"id":"z","template_id":"contact","subject_id":"subj_self","title":"原手机","alias":"主号","pinned":true,"fields":{"purpose":"工作","phone":"13812345678","email":"hidden@example.com"},"sensitivity":2,"field_sensitivity":{"email":3}},
		"home":{"id":"home","template_id":"address","subject_id":"subj_self","title":"家","fields":{"province":"浙江省","city":"杭州市","district":"西湖区","detail":"测试街1号","postal_code":"310012"}},
		"relative":{"id":"relative","template_id":"identity","subject_id":"other","pinned":true,"title":"家人","fields":{"name":"李四"}},
		"old":{"id":"old","template_id":"custom","subject_id":"subj_self","title":"旧条目","fields":{"label_1":"编号","value_1":"123"}}},
		"profiles":{"p":{"id":"p","title":"组合","slots":{"name":{"record_id":"id","field_key":"name"},"phone":{"record_id":"z","field_key":"phone"}}}},"applied_requests":{"approved":true}}`
	dir, key := t.TempDir(), strings.Repeat("ab", 32)
	open := func() *Service {
		file, err := store.Open(dir, key)
		if err != nil {
			t.Fatal(err)
		}
		return NewService(file)
	}
	if _, err := open().store.Save(0, []byte(legacy)); err != nil {
		t.Fatal(err)
	}
	service := open()
	before, err := service.loadAt(1)
	if err != nil {
		t.Fatal(err)
	}
	card, err := service.MyCard()
	if err != nil || card.Name != "王小明" || card.Phone != "13812345678" || card.Email != "hidden@example.com" || card.DefaultCity != "杭州市" || !strings.Contains(card.PublicSummary, "老王") {
		t.Fatalf("legacy read: %+v, %v", card, err)
	}
	for _, private := range []string{"王小明", "李四", "西湖区", "测试街", "310012", "example.com", "1111"} {
		if strings.Contains(card.PublicSummary, private) {
			t.Errorf("public summary contains %q", private)
		}
	}
	card.Name, card.Phone, card.Gender = "王晓明", "13812349999", "male"
	version, err := service.SaveMyCard(ActorOwnerUI, card.Version, card)
	if err != nil {
		t.Fatal(err)
	}
	service = open()
	after, err := service.loadAt(version)
	if err != nil {
		t.Fatal(err)
	}
	before.Records["id"].Fields["name"], before.Records["id"].Fields["gender"], before.Records["z"].Fields["phone"] = card.Name, card.Gender, card.Phone
	for _, id := range []string{"id", "z"} {
		record := before.Records[id]
		record.UpdatedAt = after.Records[id].UpdatedAt
		before.Records[id] = record
	}
	if !reflect.DeepEqual(before.Records, after.Records) || !reflect.DeepEqual(before.Subjects, after.Subjects) || !reflect.DeepEqual(before.Profiles, after.Profiles) || !after.AppliedRequests["approved"] {
		t.Fatal("card edit changed legacy metadata, overrides, bindings or unrelated records")
	}
	if got, err := service.Project(Selection{ProfileID: "p", Fields: []string{"name", "phone"}}, ownerView); err != nil || got.Text != "王晓明 13812349999" {
		t.Fatalf("profile: %+v, %v", got, err)
	}
	card.Name, card.Phone = "不同姓名", ""
	if _, err := service.SaveMyCard(ActorOwnerUI, version, card); !errors.Is(err, ErrInvalid) {
		t.Fatalf("removed bound phone: %v", err)
	}
	if got, err := open().MyCard(); err != nil || got.Version != version || got.Name != "王晓明" || got.Phone != "13812349999" {
		t.Fatalf("partial save: %+v, %v", got, err)
	}
}
