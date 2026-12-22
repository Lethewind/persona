package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/store"
	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	createArgs = `{"template_id":"address","title":"Home","fields":{"recipient":"Synthetic Person","detail":"42 Test Lane"}}`
	updateArgs = `{"record_id":"mobile","fields":{"phone":"00022224444"}}`
)

func draftRPC(test *testing.T, host *exttest.Host, method, name, args, requestID, wantCode string) string {
	test.Helper()
	params := map[string]any{"contribution": name, "args": json.RawMessage(args)}
	if method == "do" {
		params["request_id"] = requestID
	}
	var result struct{ Text, Summary string }
	err := host.Call("mcp_tools."+method, params, &result)
	if wantCode != "" {
		var refusal *ext.Error
		if !errors.As(err, &refusal) || refusal.Code != wantCode || refusal.Message == "" || result.Text != "" || result.Summary != "" {
			test.Fatalf("%s %s: expected %s, got %v", method, name, wantCode, err)
		}
		return refusal.Message
	}
	if err != nil {
		test.Fatalf("%s %s: %v", method, name, err)
	}
	if method == "describe" {
		return result.Summary
	}
	return result.Text
}

func prepare(test *testing.T, host *exttest.Host, args string, version uint64) (string, string) {
	test.Helper()
	text := draftRPC(test, host, "call", prepareTool, args, "", "")
	var draft struct {
		DraftID         string    `json:"draft_id"`
		ExpectedVersion *uint64   `json:"expected_version"`
		RecordID        string    `json:"record_id"`
		ExpiresAt       time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal([]byte(text), &draft); err != nil || draft.DraftID == "" || draft.RecordID == "" || draft.ExpectedVersion == nil || *draft.ExpectedVersion != version || time.Until(draft.ExpiresAt) < 14*time.Minute || time.Until(draft.ExpiresAt) > 15*time.Minute {
		test.Fatalf("incomplete draft metadata: %v", err)
	}
	assertRedacted(test, text)
	return fmt.Sprintf(`{"draft_id":%q,"expected_version":%d}`, draft.DraftID, version), draft.RecordID
}

func assertRedacted(test *testing.T, text string) {
	test.Helper()
	for _, secret := range []string{"Synthetic Person", "42 Test Lane", "00022224444", "000000009876", "****9876", "Private phone", testVaultKey} {
		if strings.Contains(text, secret) {
			test.Fatal("tool response disclosed private data")
		}
	}
}

func ciphertext(test *testing.T, dir string) []byte {
	test.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "vault.pv"))
	if err != nil {
		test.Fatal(err)
	}
	return raw
}

func TestPlaintextApprovalRoundTrip(test *testing.T) {
	dir := test.TempDir()
	owner, version := seedCard(test, dir)
	version, err := owner.Save(vault.ActorOwnerUI, version, vault.Change{Record: &vault.Record{
		ID: "bill", SubjectID: "subj_self", TemplateID: "invoice", Title: "报销", Fields: map[string]string{"title": "Sample Co", "tax_id": "TAX-4321"},
	}})
	if err != nil {
		test.Fatal(err)
	}
	host := lookupHost(test, dir, testVaultKey)
	before := ciphertext(test, dir)
	for index, scenario := range []struct {
		args, title, labels, text string
	}{
		{`{"record_id":"home","recipe":"delivery_full"}`, "家里收件", "delivery_full", "张小明 13812345678 浙江省杭州市西湖区示例路42号"},
		{`{"record_id":"contact","fields":["phone","email"]}`, "常用", "手机号、邮箱", "13812345678 zhang@example.com"},
		{`{"record_id":"identity","fields":["name"]}`, "身份", "姓名", "张小明"},
		{`{"record_id":"bill","fields":["title"]}`, "报销", "抬头", "Sample Co"},
		{`{"record_id":"bill","fields":["title","tax_id"]}`, "报销", "抬头、税号", "抬头：Sample Co\n税号：TAX-4321"},
	} {
		args := scenario.args
		masked := lookupCall(test, host, args, "")
		draftRPC(test, host, "call", plaintextTool, args, "", "unsupported")
		card := draftRPC(test, host, "describe", plaintextTool, args, "", "")
		for _, part := range []string{scenario.title, scenario.labels, "仅本次查看明文，不修改密级"} {
			if !strings.Contains(card, part) {
				test.Errorf("missing %q from confirmation: %s", part, card)
			}
		}
		for _, value := range []string{"张小明", "138", "5678", "example.com", "浙江", "杭州", "西湖", "示例路", "3100", "Sample Co", "4321"} {
			if strings.Contains(card, value) {
				test.Fatalf("confirmation included field content: %s", card)
			}
		}
		if got := draftRPC(test, host, "do", plaintextTool, args, fmt.Sprintf("mt_show_%d", index), ""); got != scenario.text {
			test.Errorf("unexpected approved selection: %q", got)
		}
		if after := lookupCall(test, host, args, ""); after != masked || !bytes.Equal(before, ciphertext(test, dir)) {
			test.Fatal("one-time reveal changed the file or ordinary chat policy")
		}
	}
	const delivery = `{"record_id":"home","recipe":"delivery_full"}`
	draftRPC(test, host, "describe", plaintextTool, delivery, "", "")
	if _, err := owner.SetSensitivity(vault.ActorOwnerUI, version, vault.SensitivityChange{RecordID: "home", FieldKey: "phone", Level: vault.L3}); err != nil {
		test.Fatal(err)
	}
	draftRPC(test, host, "do", plaintextTool, delivery, "mt_changed", "forbidden")
	draftRPC(test, host, "describe", plaintextTool, delivery, "", "forbidden")
}

func TestPlaintextRejectsSecretsAndInvalidSelections(test *testing.T) {
	dir := test.TempDir()
	owner, version := seedLookup(test, dir, testVaultKey)
	if _, err := owner.Save(vault.ActorOwnerUI, version, vault.Change{Record: &vault.Record{
		ID: "passport", SubjectID: "self", TemplateID: "document", Title: "Travel DOC-8765", Fields: map[string]string{"doc_type": "Passport", "doc_number": "DOC-8765"},
	}}); err != nil {
		test.Fatal(err)
	}
	host := lookupHost(test, dir, testVaultKey)
	before := ciphertext(test, dir)
	card := draftRPC(test, host, "describe", plaintextTool, `{"record_id":"passport","fields":["doc_type"]}`, "", "")
	if strings.Contains(card, "8765") || strings.Contains(card, "Passport") || !strings.Contains(card, "证件类型") {
		test.Fatal("confirmation leaked a value through a mixed-sensitivity record title")
	}
	for _, method := range []string{"describe", "do"} {
		for _, args := range []string{
			`{"record_id":"billing","fields":["title","bank_account"]}`, `{"record_id":"billing","recipe":"invoice_full"}`,
		} {
			message := draftRPC(test, host, method, plaintextTool, args, "mt_secret", "forbidden")
			assertRedacted(test, message)
			if !strings.Contains(message, "L3") || strings.Contains(message, "Sample Co") {
				test.Fatal("expected a value-free L3 refusal")
			}
		}
		for _, args := range []string{
			`{}`, `{"record_id":"mobile"}`, `{"record_id":" ","fields":["phone"]}`, `{"record_id":"missing","fields":["phone"]}`,
			`{"profile_id":"work","recipe":"delivery_full"}`, `{"record_id":"mobile","fields":[]}`, `{"record_id":"mobile","fields":["phone","phone"]}`,
			`{"record_id":"mobile","fields":["phone",""]}`, `{"record_id":"mobile","fields":["detail"]}`, `{"record_id":"mobile","recipe":"unknown"}`,
			`{"record_id":"mobile","fields":["phone"],"recipe":"phone_only"}`, `{"record_id":"mobile","recipe":"phone_only","fields":null}`,
			`{"record_id":"mobile","recipe":"phone_only","request_id":"approved"}`, `{"record_id":"mobile","fields":["phone"],"sensitivity":1}`,
		} {
			draftRPC(test, host, method, plaintextTool, args, "mt_invalid", "invalid_params")
		}
	}
	draftRPC(test, host, "do", plaintextTool, `{"record_id":"mobile","fields":["phone"]}`, " ", "invalid_params")
	if !bytes.Equal(before, ciphertext(test, dir)) {
		test.Fatal("rejected plaintext request modified the vault")
	}
}

func TestDraftApprovalRoundTrip(test *testing.T) {
	dir := test.TempDir()
	var recordID, args string
	test.Run("first record", func(test *testing.T) {
		host := lookupHost(test, dir, testVaultKey)
		args, recordID = prepare(test, host, createArgs, 0)
		summary := draftRPC(test, host, "describe", commitTool, args, "", "")
		assertRedacted(test, args+summary)
		for _, part := range []string{"新建", recordID, "地址", "收件人", "详细地址", "当前版本 0", "预期版本 0", "L2"} {
			if !strings.Contains(summary, part) || len([]rune(summary)) > 500 {
				test.Fatalf("incomplete approval: %q", summary)
			}
		}
		if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
			test.Fatal("preview initialized the vault")
		}
		text := draftRPC(test, host, "do", commitTool, args, "mt_first", "")
		assertRedacted(test, text)
		for _, part := range []string{recordID, "版本 1", "默认", "个人档案", "L1"} {
			if !strings.Contains(text, part) {
				test.Fatalf("incomplete receipt: %q", text)
			}
		}
		lookupCall(test, host, fmt.Sprintf(`{"record_id":%q,"recipe":"address_detail"}`, recordID), "")
	})
	if test.Failed() {
		return
	}
	host := lookupHost(test, dir, testVaultKey)
	before := ciphertext(test, dir)
	assertRedacted(test, string(before))
	text := lookupCall(test, host, fmt.Sprintf(`{"record_id":%q,"recipe":"address_detail"}`, recordID), "")
	assertRedacted(test, text)
	if !strings.Contains(text, "L2") {
		test.Fatal("new address did not use template sensitivity")
	}
	page := &uiHarness{t: test, host: host, locale: "en", viewer: testDeviceID}
	page.render()
	page.act("open_record:"+recordID, nil)
	_, revealed := page.act("reveal:on", nil)
	if !strings.Contains(viewCodeText(revealed), "42 Test Lane") {
		test.Fatal("approved value missing after restart")
	}
	draftRPC(test, host, "do", commitTool, args, "mt_other", "conflict")
	other, _ := prepare(test, host, createArgs, 1)
	draftRPC(test, host, "do", commitTool, other, "mt_first", "replay")
	if !bytes.Equal(before, ciphertext(test, dir)) {
		test.Fatal("replayed approval modified the vault")
	}
}

func TestDraftTemplateSchema(test *testing.T) {
	var spec wire.Manifest
	if err := json.Unmarshal(manifest, &spec); err != nil {
		test.Fatal(err)
	}
	var schema struct {
		Properties struct {
			Template struct{ Enum []string } `json:"template_id"`
			Fields   struct {
				AdditionalProperties *bool
				Properties           map[string]struct{ Type string }
			}
		}
	}
	for _, tool := range spec.Contributes.McpTools {
		if tool.ID == prepareTool {
			if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
				test.Fatal(err)
			}
		}
	}
	allowed := []string{"identity", "contact", "address", "invoice", "utility_account", "key_contact", "custom", "membership"}
	fields := schema.Properties.Fields
	if !slices.Equal(schema.Properties.Template.Enum, allowed) || fields.AdditionalProperties == nil || *fields.AdditionalProperties {
		test.Fatal("draft schema must allow only the eight chat templates and close the field set")
	}
	expected := map[string]bool{}
	for _, template := range vault.BuiltinTemplates() {
		if !slices.Contains(allowed, template.ID) {
			continue
		}
		for _, field := range template.Fields {
			if field.DefaultSensitivity != vault.L3 {
				expected[field.Key] = true
			}
		}
	}
	for key := range expected {
		if fields.Properties[key].Type != "string" {
			test.Errorf("missing string field %s", key)
		}
	}
	if len(fields.Properties) != len(expected) {
		test.Fatal("draft field set does not match the permitted templates")
	}
}

func TestDraftCardAddressAndCustomEntries(test *testing.T) {
	dir := test.TempDir()
	host := lookupHost(test, dir, testVaultKey)
	var version uint64
	save := func(input string) string {
		test.Helper()
		args, id := prepare(test, host, input, version)
		card := draftRPC(test, host, "describe", commitTool, args, "", "")
		assertRedacted(test, card)
		version++
		draftRPC(test, host, "do", commitTool, args, fmt.Sprintf("mt_save_%d", version), "")
		return id
	}
	identity := save(`{"template_id":"identity","fields":{"name":"张小明","gender":"male","display_name":"小张"}}`)
	if got := lookupCall(test, host, `{"my_card":true}`, ""); !strings.Contains(got, "小张") || strings.Contains(got, "张小明") {
		test.Fatalf("expected the requested display name: %s", got)
	}
	address := save(`{"template_id":"address","fields":{"recipient":"Synthetic Person","phone":"00022224444","province":"浙江省","city":"杭州市","district":"西湖区","detail":"42 Test Lane","postal_code":""}}`)
	if got := lookupCall(test, host, fmt.Sprintf(`{"record_id":%q,"recipe":"delivery_full"}`, address), ""); !strings.Contains(got, "000****4444") || !strings.Contains(got, "310000") {
		test.Fatalf("incomplete address summary: %s", got)
	}
	explicit := save(`{"template_id":"address","title":"Work","fields":{"city":"杭州市","postal_code":"310012"}}`)
	save(fmt.Sprintf(`{"record_id":%q,"fields":{"city":"宁波市"}}`, explicit))
	patch := save(`{"template_id":"address","fields":{"address_type":"Office"}}`)
	save(fmt.Sprintf(`{"record_id":%q,"fields":{"province":"上海市"}}`, patch))
	custom := save(`{"template_id":"custom","fields":{"entries":"Guest: Synthetic Person\nStreet：42 Test Lane\nPhone: 00022224444\nSeat: Window"}}`)
	masked := lookupCall(test, host, fmt.Sprintf(`{"record_id":%q,"fields":["entries"]}`, custom), "")
	assertRedacted(test, masked)
	if !strings.Contains(masked, "Guest：****") || !strings.Contains(masked, "Seat：****") || strings.Contains(masked, "Window") {
		test.Fatalf("unsafe or incomplete custom summary: %s", masked)
	}
	file, err := store.Open(dir, testVaultKey)
	if err != nil {
		test.Fatal(err)
	}
	state, err := vault.NewService(file).InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI, Reveal: true, ViewerDeviceID: string(testDeviceID)})
	if err != nil || state.Version != version {
		test.Fatalf("unexpected saved version: %d, %v", state.Version, err)
	}
	for _, check := range []struct{ id, title, field, value string }{
		{identity, "张小明", "gender", "male"},
		{address, "西湖区42 Test Lane", "postal_code", "310000"},
		{explicit, "Work", "postal_code", "310012"},
		{patch, "Office", "postal_code", "200000"},
		{custom, "Guest", "entries", "Guest: Synthetic Person\nStreet：42 Test Lane\nPhone: 00022224444\nSeat: Window"},
	} {
		record, ok := findRecord(state.Records, check.id)
		if !ok || record.Title != check.title || !slices.ContainsFunc(record.Fields, func(field vault.FieldInfo) bool {
			return field.Key == check.field && field.PlainValue == check.value
		}) {
			test.Errorf("unexpected saved title or %s for %s", check.field, check.id)
		}
	}
}

func TestDraftExtendedTemplateRoundTrip(test *testing.T) {
	for _, entry := range []struct {
		template, fields, pick, want string
	}{
		{"membership", `{"program":"Fly","tier":"Gold","member_number":"FLY-6655","bound_phone":"00022224444","expiry_date":"2029-06-03","note":"Private"}`, `"fields":["member_number","bound_phone"]`, "****6655"},
		{"utility_account", `{"service_type":"Water","provider":"City","account_number":"UTIL-6655","note":"Private"}`, `"fields":["account_number"]`, "****6655"},
		{"key_contact", `{"name":"Synthetic Person","relation":"Parent","phone":"00022224444","alt_phone":"00011113333","address":"42 Test Lane","birthday":"1990-02-20","note":"Private"}`, `"recipe":"contact_card"`, "000****4444"},
		{"custom", `{"category":"Library","label_1":"Branch","value_1":"Private","label_2":"Shelf","value_2":"West","label_3":"Row","value_3":"Two"}`, `"fields":["value_1"]`, "****"},
	} {
		test.Run(entry.template, func(test *testing.T) {
			host := lookupHost(test, test.TempDir(), testVaultKey)
			input := fmt.Sprintf(`{"template_id":%q,"title":"Example","fields":%s}`, entry.template, entry.fields)
			args, id := prepare(test, host, input, 0)
			card := draftRPC(test, host, "describe", commitTool, args, "", "")
			receipt := draftRPC(test, host, "do", commitTool, args, "mt_"+entry.template, "")
			text := lookupCall(test, host, fmt.Sprintf(`{"record_id":%q,%s}`, id, entry.pick), "")
			combined := card + receipt + text
			assertRedacted(test, combined)
			if !strings.Contains(card, id) || !strings.Contains(receipt, id) || !strings.Contains(text, "L2") || !strings.Contains(text, entry.want) || strings.Contains(combined, "Private") || strings.Contains(combined, "UTIL-6655") {
				test.Fatal("expected a masked approval, receipt and L2 lookup for the new record")
			}
			if entry.template == "custom" && lookupCall(test, host, fmt.Sprintf(`{"record_id":%q,"fields":["category"]}`, id), "") != "Library" {
				test.Fatal("expected L1 custom category")
			}
		})
	}
}

func TestDraftRejectsOwnerOnlyTemplatesEvenWithoutSecrets(test *testing.T) {
	dir := test.TempDir()
	owner, version := seedLookup(test, dir, testVaultKey)
	host := lookupHost(test, dir, testVaultKey)
	for template, field := range map[string]string{"bank_card": "account_alias", "document": "doc_type", "emergency_health": "emergency_relation", "vehicle": "model", "insurance": "insurer"} {
		var err error
		version, err = owner.Save(vault.ActorOwnerUI, version, vault.Change{Record: &vault.Record{
			ID: template, TemplateID: template, SubjectID: "self", Title: "Example", Fields: map[string]string{field: "Example"},
		}})
		if err != nil {
			test.Fatal(err)
		}
		before := ciphertext(test, dir)
		for _, target := range []string{`"template_id":"` + template + `","title":"Example"`, `"record_id":"` + template + `"`} {
			args := fmt.Sprintf(`{%s,"fields":{%q:"Changed"}}`, target, field)
			message := draftRPC(test, host, "call", prepareTool, args, "", "forbidden")
			if !strings.Contains(message, "个人档案") || strings.Contains(message, "Changed") || !bytes.Equal(before, ciphertext(test, dir)) {
				test.Fatal("expected a safe refusal directing the owner to the vault page")
			}
		}
	}
}

func TestDraftDenialAndUIConflict(test *testing.T) {
	dir := test.TempDir()
	_, version := seedLookup(test, dir, testVaultKey)
	before := ciphertext(test, dir)
	host := lookupHost(test, dir, testVaultKey)
	args, _ := prepare(test, host, updateArgs, version)
	card := draftRPC(test, host, "describe", commitTool, args, "", "")
	assertRedacted(test, card)
	if !strings.Contains(card, "更新") || !strings.Contains(card, "000****4444") || card != draftRPC(test, host, "describe", commitTool, args, "", "") || !bytes.Equal(before, ciphertext(test, dir)) {
		test.Fatal("describe was unsafe or changed the vault without do")
	}
	page := &uiHarness{t: test, host: host, locale: "en", viewer: testDeviceID}
	page.render()
	page.act("nav:record_edit:mobile", nil)
	page.act("save_record", map[string]string{"subject_id": "self", "title": "Phone", "f_phone": "00011113333"})
	afterUI := ciphertext(test, dir)
	draftRPC(test, host, "describe", commitTool, args, "", "conflict")
	draftRPC(test, host, "do", commitTool, args, "mt_stale", "conflict")
	if !bytes.Equal(afterUI, ciphertext(test, dir)) || !strings.Contains(lookupCall(test, host, `{"record_id":"mobile","recipe":"phone_only"}`, ""), "000****3333") {
		test.Fatal("stale approval overwrote the UI edit")
	}
}

func TestDraftExpiresAtFifteenMinutes(test *testing.T) {
	run := func(test *testing.T) {
		dir := test.TempDir()
		_, version := seedLookup(test, dir, testVaultKey)
		before := ciphertext(test, dir)
		host := lookupHost(test, dir, testVaultKey)
		args, _ := prepare(test, host, updateArgs, version)
		draftRPC(test, host, "describe", commitTool, args, "", "")
		time.Sleep(15 * time.Minute)
		draftRPC(test, host, "describe", commitTool, args, "", "expired")
		draftRPC(test, host, "do", commitTool, args, "mt_expired", "expired")
		if !bytes.Equal(before, ciphertext(test, dir)) {
			test.Fatal("expired approval modified the vault")
		}
	}
	if os.Getenv("PERSONAL_PROFILE_BIN") != "" {
		run(test)
	} else {
		synctest.Test(test, run)
	}
}

func TestDraftUpdatesOnlySuppliedFields(test *testing.T) {
	dir := test.TempDir()
	owner, version := seedLookup(test, dir, testVaultKey)
	for _, change := range []vault.SensitivityChange{
		{RecordID: "office", Level: vault.L2},
		{RecordID: "office", FieldKey: "city", Level: vault.L1, ConfirmedChatDisclosure: true},
	} {
		var err error
		version, err = owner.SetSensitivity(vault.ActorOwnerUI, version, change)
		if err != nil {
			test.Fatal(err)
		}
	}
	host := lookupHost(test, dir, testVaultKey)
	args, _ := prepare(test, host, `{"record_id":"office","fields":{"detail":"42 Test Lane"}}`, version)
	card := draftRPC(test, host, "describe", commitTool, args, "", "")
	if !strings.Contains(card, "详细地址") || strings.Contains(card, "收件人") {
		test.Fatal("card did not identify the patch scope")
	}
	assertRedacted(test, card+draftRPC(test, host, "do", commitTool, args, "mt_patch", ""))
	committed := ciphertext(test, dir)
	draftRPC(test, host, "do", commitTool, args, "mt_patch", "conflict")
	state, err := owner.InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI, Reveal: true, ViewerDeviceID: string(testDeviceID)})
	record, ok := findRecord(state.Records, "office")
	if err != nil || !ok || state.Version != version+1 || record.Sensitivity != vault.L2 || record.Title != "Office" || len(record.Fields) != 5 || !bytes.Equal(committed, ciphertext(test, dir)) {
		test.Fatal("patch lost owner settings or was applied twice")
	}
	if got := lookupCall(test, host, `{"record_id":"office","fields":["city"]}`, ""); got != "乙市" {
		test.Fatal("field override lost")
	}
	projection, err := owner.Project(vault.Selection{ProfileID: "work", RecipeID: "address_full"}, vault.View{Channel: vault.ChannelOwnerUI, Reveal: true, ViewerDeviceID: string(testDeviceID)})
	if err != nil || projection.Text != "甲省乙市丙区42 Test Lane" {
		test.Fatal("partial update broke a bound profile")
	}
}

func TestDraftRejectsPolicyCredentialsAndSubstitution(test *testing.T) {
	dir := test.TempDir()
	owner, version := seedLookup(test, dir, testVaultKey)
	version, err := owner.SetSensitivity(vault.ActorOwnerUI, version, vault.SensitivityChange{RecordID: "mobile", Level: vault.L1, ConfirmedChatDisclosure: true})
	if err != nil {
		test.Fatal(err)
	}
	before := ciphertext(test, dir)
	host := lookupHost(test, dir, testVaultKey)
	for _, args := range []string{
		`{"record_id":"mobile","fields":{"phone":"00022224444"},"sensitivity":1}`,
		`{"record_id":"mobile","fields":{"phone":"00022224444"},"field_sensitivity":{"phone":1}}`,
		`{"record_id":"mobile","fields":{"phone":"00022224444"},"confirmed_chat_disclosure":true}`,
		`{"template_id":"address","title":"Home","fields":{"detail":"42 Test Lane"},"sensitivity":null}`,
		`{"template_id":"address","fields":{"city":"杭州市"},"sensitivity":1}`,
		`{"template_id":"address","fields":{"city":"杭州市"},"title":null}`,
		`{"template_id":"identity","fields":{"gender":"unknown"}}`,
		`{"template_id":"custom","fields":{"entries":"missing delimiter"}}`,
		`{"record_id":"mobile","fields":{"sensitivity":"1"}}`,
		`{"record_id":"mobile","fields":{"phone":"one","phone":"two"}}`,
		`{"record_id":"mobile","fields":{"phone":null}}`,
		`{"record_id":"mobile","fields":{}}`,
		`{"record_id":"absent","fields":{"phone":"00022224444"}}`,
		`{"record_id":"mobile","fields":{"detail":"42 Test Lane"}}`,
		`{"template_id":"contact","title":"Test","fields":{"phone":"00022224444"},"record_id":"mobile"}`,
	} {
		assertRedacted(test, draftRPC(test, host, "call", prepareTool, args, "", "invalid_params"))
	}
	for _, key := range []string{"cvv", "otp", "pin", "door_code", "wifi_password", "password", "national_id", "passport"} {
		args := fmt.Sprintf(`{"record_id":"mobile","fields":{%q:"000000009876"}}`, key)
		assertRedacted(test, draftRPC(test, host, "call", prepareTool, args, "", "invalid_params"))
	}
	for _, args := range []string{
		`{"template_id":"bank_card","title":"Bank","fields":{"card_number":"000000009876"}}`,
		`{"template_id":"document","title":"Travel","fields":{"doc_number":"000000009876"}}`,
		`{"template_id":"emergency_health","title":"Health","fields":{"medical_notes":"Synthetic Person"}}`,
		`{"template_id":"utility_account","title":"Gas","fields":{"note":"PIN 1234"}}`,
		`{"template_id":"key_contact","title":"Office","fields":{"note":"CVV 123"}}`,
		`{"template_id":"custom","title":"Test","fields":{"label_1":"OTP","value_1":"123456"}}`,
		`{"template_id":"custom","title":"Test","fields":{"label_1":"Master passphrase","value_1":"000000009876"}}`,
		`{"template_id":"custom","title":"API key","fields":{"value_1":"000000009876"}}`,
		`{"template_id":"invoice","title":"Billing","fields":{"bank_account":"000000009876"}}`,
		`{"record_id":"billing","fields":{"title":"Changed"}}`,
		`{"record_id":"mobile","fields":{"email":"test@example.org"}}`,
		`{"template_id":"contact","title":"OTP: 123456","fields":{"phone":"00022224444"}}`,
		`{"template_id":"contact","title":"6222 0000 0000 1234","fields":{"phone":"00022224444"}}`,
		`{"template_id":"custom","title":"身份证号：11010119900101123X","fields":{"entries":"Guest: Synthetic Person"}}`,
		`{"template_id":"custom","fields":{"entries":"Guest: Synthetic Person\nPIN: 1234"}}`,
		`{"template_id":"custom","fields":{"entries":"API key: 000000009876"}}`,
		`{"template_id":"identity","fields":{"display_name":"OTP: 123456"}}`,
		`{"template_id":"bank_card","fields":{"account_alias":"Travel"}}`,
		`{"template_id":"document","fields":{"doc_type":"Passport"}}`,
		`{"template_id":"emergency_health","fields":{"emergency_relation":"Family"}}`,
		`{"record_id":"office","fields":{"detail":"42 Test Lane 门禁码 1234"}}`,
		`{"record_id":"office","fields":{"detail":"Wi-Fi password: 000000009876"}}`,
	} {
		assertRedacted(test, draftRPC(test, host, "call", prepareTool, args, "", "forbidden"))
	}
	args, _ := prepare(test, host, updateArgs, version)
	draftRPC(test, host, "call", commitTool, args, "", "unsupported")
	for _, method := range []string{"describe", "do"} {
		draftRPC(test, host, method, prepareTool, updateArgs, "mt_bad", "unsupported")
		for _, invalid := range []string{
			`{}`, `{"draft_id":"missing"}`, `{"draft_id":"missing","expected_version":null}`,
			`{"draft_id":"missing","expected_version":-1}`, `{"draft_id":"missing","expected_version":"0"}`,
			args[:len(args)-1] + `,"fields":{"bank_account":"000000009876"}}`,
			args[:len(args)-1] + `,"request_id":"approved"}`,
			args[:len(args)-1] + `,"expected_version":0}`,
		} {
			assertRedacted(test, draftRPC(test, host, method, commitTool, invalid, "mt_bad", "invalid_params"))
		}
	}
	draftRPC(test, host, "do", commitTool, args, "    ", "invalid_params")
	if !bytes.Equal(before, ciphertext(test, dir)) {
		test.Fatal("rejected input changed the vault")
	}
}

func TestDraftRequiresHostRequestID(test *testing.T) {
	app := newVaultApp()
	dir := test.TempDir()
	app.configure(test.Context(), dir, testVaultKey, "en", nil)
	result, err := app.callTool(test.Context(), json.RawMessage(`{"contribution":"personalprofile_prepare_draft","args":`+createArgs+`}`))
	if err != nil {
		test.Fatal(err)
	}
	var draft vault.Draft
	if err := json.Unmarshal([]byte(result.(wire.MCPToolCallResult).Text), &draft); err != nil {
		test.Fatal(err)
	}
	params := fmt.Sprintf(`{"contribution":%q,"args":{"draft_id":%q,"expected_version":0}`, commitTool, draft.DraftID)
	for _, suffix := range []string{`}`, `,"request_id":null}`, `,"request_id":""}`, `,"request_id":"` + strings.Repeat("a", 65) + `"}`} {
		if result, err := app.commitDraft(test.Context(), json.RawMessage(params+suffix)); err == nil || result != nil {
			test.Fatal("accepted malformed or missing host request ID")
		}
	}
	if result, err := app.describeDraft(test.Context(), json.RawMessage(params+`,"request_id":"approved"}`)); err == nil || result != nil {
		test.Fatal("describe accepted a forged request ID")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		test.Fatal("malformed host request wrote a file")
	}
}

func TestDraftFailsClosed(test *testing.T) {
	dir := test.TempDir()
	_, version := seedLookup(test, dir, testVaultKey)
	host := lookupHost(test, dir, testVaultKey)
	args, _ := prepare(test, host, updateArgs, version)
	before := ciphertext(test, dir)
	check := func(host *exttest.Host) {
		test.Helper()
		for _, message := range []string{
			draftRPC(test, host, "call", prepareTool, createArgs, "", "not_ready"),
			draftRPC(test, host, "describe", commitTool, args, "", "not_ready"),
			draftRPC(test, host, "do", commitTool, args, "mt_locked", "not_ready"),
		} {
			assertRedacted(test, message)
			if strings.Contains(message, dir) {
				test.Fatal("error disclosed data directory")
			}
		}
		if !bytes.Equal(before, ciphertext(test, dir)) {
			test.Fatal("locked request replaced ciphertext")
		}
	}
	for _, key := range []string{"", "bad", strings.Repeat("ef", 32)} {
		check(lookupHost(test, dir, key))
	}
	before[len(before)-1] ^= 1
	if err := os.WriteFile(filepath.Join(dir, "vault.pv"), before, 0o600); err != nil {
		test.Fatal(err)
	}
	check(host)
	check(lookupHost(test, dir, testVaultKey))
}

func assertLockedDrafts(test *testing.T, host *exttest.Host, pending string) {
	test.Helper()
	assertToolLocked(test, host, "call", prepareTool, createArgs)
	for _, method := range []string{"call", "describe", "do"} {
		assertToolLocked(test, host, method, commitTool, pending)
		assertToolLocked(test, host, method, plaintextTool, `{"record_id":"mobile","recipe":"phone_only"}`)
	}
}

func TestDraftIdleLockBeforeCommit(test *testing.T) {
	app := newVaultApp()
	now := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	app.now = func() time.Time { return now }
	page := startVaultHostWithApp(test, app, "zh-Hans", testVaultKey, nil)
	args, _ := prepare(test, page.host, createArgs, 0)
	draftRPC(test, page.host, "describe", commitTool, args, "", "")
	draftRPC(test, page.host, "do", commitTool, args, "mt_initial", "")
	page.render()
	page.act("nav:security", nil)
	page.act("enable_passphrase", map[string]string{
		"new_passphrase": "test-idle-passphrase", "confirm_passphrase": "test-idle-passphrase", "ack_rotate": "true",
	})
	pending, _ := prepare(test, page.host, createArgs, 2)
	draftRPC(test, page.host, "describe", commitTool, pending, "", "")
	before := ciphertext(test, page.dataDir)
	now = now.Add(15 * time.Minute)
	assertToolLocked(test, page.host, "do", commitTool, pending)
	if !app.wasAutoLocked() || !bytes.Equal(before, ciphertext(test, page.dataDir)) {
		test.Fatal("commit failed to enforce idle locking before writing")
	}
}

type pausedStore struct {
	*store.Store
	beforeLoad, beforeSave func()
}

func (file *pausedStore) Load() ([]byte, uint64, bool, error) {
	if file.beforeLoad != nil {
		file.beforeLoad()
	}
	return file.Store.Load()
}

func (file *pausedStore) Save(version uint64, payload []byte) (uint64, error) {
	if file.beforeSave != nil {
		file.beforeSave()
	}
	return file.Store.Save(version, payload)
}

func TestDraftPostalPrefillConflictsWithConcurrentEdit(test *testing.T) {
	dir := test.TempDir()
	owner, version := seedLookup(test, dir, testVaultKey)
	open := openVault(test.Context(), dir, testVaultKey, nil)
	loads := 0
	open.service = vault.NewService(&pausedStore{Store: open.store, beforeLoad: func() {
		loads++
		if loads == 2 {
			_, err := owner.Save(vault.ActorOwnerUI, version, vault.Change{Record: &vault.Record{
				ID: "office", SubjectID: "self", TemplateID: "address", Title: "Office", Fields: map[string]string{
					"recipient": "Sample", "province": "浙江省", "city": "杭州市", "district": "西湖区", "detail": "示例路42号", "postal_code": "310012",
				},
			}})
			if err != nil {
				test.Fatal(err)
			}
		}
	}})
	result, err := open.prepareDraft(wire.MCPToolArguments(`{"record_id":"office","fields":{"city":"杭州市"}}`))
	var refusal *ext.Error
	if result != nil || !errors.As(err, &refusal) || refusal.Code != "conflict" {
		test.Fatalf("offered to replace a concurrently saved postal code: %v", err)
	}
}

func TestToolLockDuringAccess(test *testing.T) {
	dir := test.TempDir()
	seedLookup(test, dir, testVaultKey)
	app := newVaultApp()
	app.configure(test.Context(), dir, testVaultKey, "en", nil)
	const passphrase = "test-lock-during-access"
	if err := app.enablePassphrase(passphrase); err != nil {
		test.Fatal(err)
	}
	before := ciphertext(test, dir)
	for _, scenario := range []struct {
		name, method, tool, args string
	}{
		{"expiry", "call", "personalprofile_lookup", `{"expiring_within_days":30}`},
		{"search", "call", "personalprofile_lookup", `{"query":"work"}`},
		{"my card", "call", "personalprofile_lookup", `{"my_card":true}`},
		{"describe plaintext", "describe", plaintextTool, `{"record_id":"mobile","recipe":"phone_only"}`},
		{"show plaintext", "do", plaintextTool, `{"record_id":"mobile","recipe":"phone_only"}`},
		{"projection", "call", "personalprofile_lookup", `{"record_id":"mobile","recipe":"phone_only"}`},
		{"prepare", "call", prepareTool, createArgs},
		{"describe", "describe", commitTool, ""},
		{"commit load", "do", commitTool, ""},
		{"commit save", "do", commitTool, ""},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			file := &pausedStore{Store: app.state.store}
			app.state.service = vault.NewService(file)
			args := scenario.args
			if scenario.tool == commitTool {
				draft, err := app.state.service.PrepareDraft(vault.Record{ID: "mobile", Fields: map[string]string{"phone": "00022224444"}})
				if err != nil {
					test.Fatal(err)
				}
				args = fmt.Sprintf(`{"draft_id":%q,"expected_version":%d}`, draft.DraftID, draft.ExpectedVersion)
			}
			params := map[string]any{"contribution": scenario.tool, "args": json.RawMessage(args)}
			if scenario.method == "do" {
				params["request_id"] = "mt_race"
			}
			raw, err := json.Marshal(params)
			if err != nil {
				test.Fatal(err)
			}
			started, resume := make(chan struct{}), make(chan struct{})
			pause := func() { close(started); <-resume }
			if scenario.name == "commit save" {
				file.beforeSave = pause
			} else {
				file.beforeLoad = pause
			}
			done := make(chan error, 1)
			go func() {
				result, err := app.mcpTools()(test.Context(), scenario.method, raw)
				if result != nil {
					test.Error("locked tool returned data")
				}
				done <- err
			}()
			select {
			case err := <-done:
				test.Fatalf("tool did not reach storage: %v", err)
			case <-started:
				app.lockNow()
				close(resume)
			}
			var refusal *ext.Error
			if err := <-done; !errors.As(err, &refusal) || refusal.Code != "locked" || !strings.Contains(refusal.Message, "输入主密码解锁") {
				test.Errorf("expected unlock guidance, got %v", err)
			}
			if _, err := app.unlock(passphrase); err != nil {
				test.Fatal(err)
			}
		})
	}
	if !bytes.Equal(before, ciphertext(test, dir)) {
		test.Fatal("interrupted tool modified the vault")
	}
}

type lostAckStore struct {
	*store.Store
	saves int
}

func (file *lostAckStore) Save(version uint64, payload []byte) (uint64, error) {
	file.saves++
	if _, err := file.Store.Save(version, payload); err != nil {
		return 0, err
	}
	return 0, errors.New("lost acknowledgement: 000000009876")
}

func TestDraftUncertainSaveRequiresReconciliation(test *testing.T) {
	dir := test.TempDir()
	_, version := seedLookup(test, dir, testVaultKey)
	file, err := store.Open(dir, testVaultKey)
	if err != nil {
		test.Fatal(err)
	}
	fault := &lostAckStore{Store: file}
	app := &vaultApp{state: openResult{service: vault.NewService(fault), status: vaultReady}}
	prog := legacyProgram()
	prog.Namespaces[ext.MCPToolsNamespace] = app.mcpTools()
	host := exttest.Start(test, manifest, exttest.Serve(test, prog))
	args, _ := prepare(test, host, updateArgs, version)
	draftRPC(test, host, "describe", commitTool, args, "", "")
	message := draftRPC(test, host, "do", commitTool, args, "mt_lost", "uncertain")
	assertRedacted(test, message)
	if !strings.Contains(message, "核对") || !strings.Contains(message, "勿自动重试") {
		test.Fatal("uncertain result did not require reconciliation")
	}
	draftRPC(test, host, "do", commitTool, args, "mt_lost", "conflict")
	other, _ := prepare(test, host, createArgs, version+1)
	draftRPC(test, host, "do", commitTool, other, "mt_lost", "replay")
	if fault.saves != 1 || !strings.Contains(lookupCall(test, host, `{"record_id":"mobile","recipe":"phone_only"}`, ""), "000****4444") {
		test.Fatal("ambiguous save was retried or could not be reconciled")
	}
}

func TestEverydayOneTimePlaintext(t *testing.T) {
	dir := t.TempDir()
	h := everydayHost(t, dir)
	before := ciphertext(t, dir)
	for _, tc := range []struct{ id, key, value string }{
		{"car", "plate_number", "京A12345"}, {"policy", "insured_person", "Private insured"},
		{"club", "member_number", "MEM-0001234"}, {"lease", "mail", "agent@example.org"},
	} {
		args := fmt.Sprintf(`{"record_id":%q,"fields":[%q]}`, tc.id, tc.key)
		masked := lookupCall(t, h, args, "")
		card := draftRPC(t, h, "describe", plaintextTool, args, "", "")
		if !strings.Contains(masked, "L2") || strings.Contains(masked+card, tc.value) || strings.Contains(card, "9999") {
			t.Fatalf("unmasked %s: %s %s", tc.id, masked, card)
		}
		if got := draftRPC(t, h, "do", plaintextTool, args, "mt_show_"+tc.id, ""); got != tc.value || lookupCall(t, h, args, "") != masked {
			t.Errorf("one-time reveal failed for %s", tc.id)
		}
	}
	for key, id := range map[string]string{"vin": "car", "engine_number": "car", "policy_number": "policy", "private_id": "lease"} {
		args := fmt.Sprintf(`{"record_id":%q,"fields":[%q]}`, id, key)
		lookupCall(t, h, args, "forbidden")
		for _, method := range []string{"describe", "do"} {
			draftRPC(t, h, method, plaintextTool, args, "mt_secret", "forbidden")
		}
	}
	draftRPC(t, h, "call", prepareTool, `{"record_id":"lease","fields":{"building":"New"}}`, "", "forbidden")
	if !bytes.Equal(before, ciphertext(t, dir)) {
		t.Fatal("lookup changed encrypted state")
	}
}
