package main

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/store"
	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	testVaultKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testDeviceID = wire.ViewerDeviceID("dev_0123456789ab")
)

type uiHarness struct {
	t       *testing.T
	host    *exttest.Host
	dataDir string
	locale  string
	viewer  wire.ViewerDeviceID
	state   string
}

func startVaultHost(t *testing.T, locale string, seed func(svc *vault.Service)) *uiHarness {
	return startVaultHostWithApp(t, newVaultApp(), locale, testVaultKey, seed)
}

func startVaultHostWithApp(t *testing.T, app *vaultApp, locale, vaultKey string, seed func(svc *vault.Service)) *uiHarness {
	t.Helper()
	var dataDir string
	host := exttest.StartWith(t, manifest, exttest.Serve(t, programWithApp(app)), func(params *wire.InitializeParams) {
		dataDir = params.Extension.DataDir
		if vaultKey != "" {
			params.Secrets = map[string]string{"vault_key": vaultKey}
		}
		params.Hub.Locale = locale
		if seed != nil {
			st, err := store.Open(dataDir, testVaultKey)
			if err != nil {
				t.Fatal(err)
			}
			seed(vault.NewService(st))
		}
	})
	return &uiHarness{t: t, host: host, dataDir: dataDir, locale: locale, viewer: testDeviceID}
}

func (h *uiHarness) render() *wire.View {
	h.t.Helper()
	params := wire.UIParams{
		Contribution: "declarative", Placement: wire.PlacementExtensionPage, Size: wire.SizeFull,
		UIVersion: 6, Locale: h.locale, ViewerDeviceID: h.viewer, State: h.state,
	}
	var view wire.View
	if err := h.host.Call("ui.render", params, &view); err != nil {
		h.t.Fatalf("ui.render failed: %v", err)
	}
	assertValidView(h.t, &view, testVaultKey[:16], string(testDeviceID))
	h.state = view.State
	return &view
}

func (h *uiHarness) act(action string, values map[string]string) (*wire.ActionResult, *wire.View) {
	h.t.Helper()
	params := wire.UIParams{
		Contribution: "declarative", Placement: wire.PlacementExtensionPage, Size: wire.SizeFull,
		UIVersion: 6, Locale: h.locale, ViewerDeviceID: h.viewer, State: h.state,
		Action: action, Values: values,
	}
	var res wire.ActionResult
	if err := h.host.Call("ui.action", params, &res); err != nil {
		h.t.Fatalf("ui.action(%q) failed: %v", action, err)
	}
	if res.View == nil {
		h.t.Fatalf("ui.action(%q) returned nil view", action)
	}
	assertValidView(h.t, res.View, testVaultKey[:16], string(testDeviceID))
	h.state = res.View.State
	return &res, res.View
}

func seedSampleVault(t *testing.T) func(*vault.Service) {
	return func(svc *vault.Service) {
		must := func(ver uint64, err error) uint64 {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
			return ver
		}
		v := uint64(0)
		v = must(svc.Save(vault.ActorOwnerUI, v, vault.Change{
			Subject: &vault.Subject{ID: "subj_self", Kind: vault.Person, Title: "Sample User"},
		}))
		v = must(svc.Save(vault.ActorOwnerUI, v, vault.Change{
			Subject: &vault.Subject{ID: "subj_org", Kind: vault.Organization, Title: "Example Corp"},
		}))
		v = must(svc.Save(vault.ActorOwnerUI, v, vault.Change{
			Record: &vault.Record{
				ID: "rec_id", TemplateID: "identity", SubjectID: "subj_self", Title: "本人姓名",
				Alias: "本人", Tags: []string{"常用"},
				Fields: map[string]string{"name": "示例收件人", "gender": "male", "alias": "小示"},
			},
		}))
		v = must(svc.Save(vault.ActorOwnerUI, v, vault.Change{
			Record: &vault.Record{
				ID: "rec_phone", TemplateID: "contact", SubjectID: "subj_self", Title: "工作手机",
				Alias: "手机", Tags: []string{"联系"},
				Fields: map[string]string{"phone": "00012345678", "purpose": "快递"},
			},
		}))
		v = must(svc.Save(vault.ActorOwnerUI, v, vault.Change{
			Record: &vault.Record{
				ID: "rec_addr", TemplateID: "address", SubjectID: "subj_org", Title: "公司地址",
				Alias: "办公", Tags: []string{"收件"}, Pinned: true,
				Fields: map[string]string{
					"recipient": "示例收件人", "phone": "00012345678",
					"province": "北京市", "city": "北京市",
					"district": "朝阳区", "detail": "示例路42号8楼",
					"postal_code": "100102",
				},
			},
		}))
		v = must(svc.Save(vault.ActorOwnerUI, v, vault.Change{
			Record: &vault.Record{
				ID: "rec_inv", TemplateID: "invoice", SubjectID: "subj_org", Title: "公司开票",
				Alias: "发票", Tags: []string{"财务"},
				Fields: map[string]string{
					"title":           "示例科技有限公司",
					"tax_id":          "TEST00001234",
					"company_address": "甲省乙市丙区示例路42号",
					"company_phone":   "00088881234",
					"bank":            "示例银行高新支行",
					"bank_account":    "6222000000009999",
				},
			},
		}))
		_ = v
	}
}

func seedLegacyProfileVault(t *testing.T) func(*vault.Service) {
	return func(svc *vault.Service) {
		seedSampleVault(t)(svc)
		owner, err := svc.InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Save(vault.ActorOwnerUI, owner.Version, vault.Change{
			Profile: &vault.Profile{
				ID: "prof_work_delivery", Title: "旧版公司收件", Alias: "美团快递",
				Tags: []string{"高频", "收件"}, Pinned: false,
				Slots: map[string]vault.Binding{
					"name":     {RecordID: "rec_id", FieldKey: "name"},
					"phone":    {RecordID: "rec_phone", FieldKey: "phone"},
					"province": {RecordID: "rec_addr", FieldKey: "province"},
					"city":     {RecordID: "rec_addr", FieldKey: "city"},
					"district": {RecordID: "rec_addr", FieldKey: "district"},
					"detail":   {RecordID: "rec_addr", FieldKey: "detail"},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func viewCodeText(v *wire.View) string {
	for _, s := range v.Sections {
		for _, it := range s.Items {
			if it.Type == wire.ComponentCode {
				return it.Text
			}
		}
	}
	return ""
}

func viewMarkdownText(v *wire.View, key string) string {
	for _, s := range v.Sections {
		for _, it := range s.Items {
			if it.Type == wire.ComponentMarkdown && (key == "" || it.Key == key) {
				return it.Text
			}
		}
	}
	return ""
}

func findSection(v *wire.View, key string) *wire.Section {
	for i := range v.Sections {
		if v.Sections[i].Key == key {
			return &v.Sections[i]
		}
	}
	return nil
}

func findField(v *wire.View, name string) *wire.Component {
	for i := range v.Sections {
		for j := range v.Sections[i].Items {
			it := &v.Sections[i].Items[j]
			if it.Type == wire.ComponentField && it.Name == name {
				return it
			}
		}
	}
	return nil
}

func findAction(v *wire.View, prefix string) *wire.Action {
	for _, a := range wire.Actions(v) {
		if strings.HasPrefix(a.ID, prefix) {
			return a
		}
	}
	return nil
}

func TestSplitPaneMinimalistWorkspaceAndAntiClutter(t *testing.T) {
	h := startVaultHost(t, "zh-Hans", seedSampleVault(t))
	home := h.render()

	if home.Layout != wire.LayoutSplit {
		t.Fatalf("expected split layout, got %q", home.Layout)
	}
	if home.Tabs != nil || home.Filter != nil {
		t.Fatal("split workspace must not render cluttered top tabs or filter dropdown")
	}
	if home.Search == nil {
		t.Fatal("split workspace must keep top Search bar")
	}

	// Verify PaneSide + PaneMain structure and absence of clutter/legacy profile chrome.
	var sideKeys, mainKeys []string
	for _, s := range home.Sections {
		switch s.Pane {
		case wire.PaneSide:
			sideKeys = append(sideKeys, s.Key)
		case wire.PaneMain:
			mainKeys = append(mainKeys, s.Key)
		default:
			t.Fatalf("unlocked split view section %q missing explicit pane", s.Key)
		}
	}
	if !slices.Contains(sideKeys, "side-mycard") || !slices.Contains(sideKeys, "side-pinned") || !slices.Contains(sideKeys, "side-group-everyday") || !slices.Contains(sideKeys, "side-utilities") {
		t.Fatalf("unexpected side pane sections: %v", sideKeys)
	}
	// Empty groups (finance, more) and legacy profiles MUST be omitted when empty!
	for _, absent := range []string{"side-group-finance", "side-group-more", "side-legacy-profiles"} {
		if slices.Contains(sideKeys, absent) {
			t.Fatalf("empty section %q must not appear in side pane", absent)
		}
	}
	if len(mainKeys) == 0 {
		t.Fatal("expected non-empty main pane sections")
	}

	// Verify zero badge spam and zero legacy profile chrome on normal view, and zero plaintext leak!
	body := assertValidView(t, home,
		"00012345678", "示例路42号8楼", "6222000000009999", "TEST00001234", "示例收件人",
		"使用场景", "旧版组合", "条目默认", "系统默认", "本地已加密", "(L1)", "(L2)", "(L3)", "摘要/按次",
	)
	if !strings.Contains(body, "我的名片") || !strings.Contains(body, "小示") || !strings.Contains(body, "公司地址") || !strings.Contains(body, "公司开票") {
		t.Fatalf("home view missing expected items: %s", body)
	}

	// Live search updates left pane and auto-previews top hit in right pane without leaking secrets.
	_, searchView := h.act("search", map[string]string{"q": "财务"})
	if searchView.Layout != wire.LayoutSplit {
		t.Fatal("search view must remain in split layout")
	}
	searchBody := assertValidView(t, searchView, "6222000000009999", "TEST00001234")
	if !strings.Contains(searchBody, "公司开票") {
		t.Fatalf("search for tag '财务' missed '公司开票': %s", searchBody)
	}
	if findSection(searchView, "side-search-results") == nil {
		t.Fatal("expected side-search-results in left pane")
	}

	// Clear search restores normal sidebar.
	_, cleared := h.act("clear_search", nil)
	if findSection(cleared, "side-mycard") == nil || findSection(cleared, "side-pinned") == nil {
		t.Fatal("clear_search did not restore normal side pane")
	}
}

func TestMyCardOneStepEditRevealAndDeviceGuard(t *testing.T) {
	// Empty vault opens straight to the 5-field My Card editor in PaneMain!
	h := startVaultHost(t, "zh-Hans", nil)
	initial := h.render()
	if initial.Layout != wire.LayoutSplit {
		t.Fatalf("empty vault must use split layout, got %q", initial.Layout)
	}

	// Exactly 5 natural fields, zero system metadata.
	var fieldNames []string
	for _, s := range initial.Sections {
		for _, it := range s.Items {
			if it.Type == wire.ComponentField {
				fieldNames = append(fieldNames, it.Name)
			}
		}
	}
	wantFields := []string{"name", "gender", "display_name", "phone", "email"}
	if !slices.Equal(fieldNames, wantFields) {
		t.Fatalf("My Card editor fields = %v, want %v", fieldNames, wantFields)
	}

	// Save My Card in 1 step!
	res, savedView := h.act("save_mycard", map[string]string{
		"name":         "张三",
		"gender":       "male",
		"display_name": "",
		"phone":        "13812345678",
		"email":        "zhangsan@example.com",
	})
	if res.Toast != "名片已保存" {
		t.Fatalf("save_mycard toast: got %q", res.Toast)
	}

	// Overview MUST stay masked by default and show derived public name ("张先生") + masked phone/email!
	overviewBody := assertValidView(t, savedView, "张三", "13812345678", "zhangsan@example.com")
	for _, want := range []string{"张先生", "138****5678", "z***@example.com", "对话默认摘要"} {
		if !strings.Contains(overviewBody, want) {
			t.Errorf("My Card overview missing %q", want)
		}
	}

	// Untrusted device MUST be blocked from editing populated My Card and revealing plaintext!
	h.viewer = ""
	_, editDenied := h.act("nav:mycard_edit", nil)
	editDeniedBody := assertValidView(t, editDenied, "张三", "13812345678", "zhangsan@example.com")
	if !strings.Contains(editDeniedBody, "无法确认当前设备") {
		t.Fatal("untrusted device edit of My Card must fail closed")
	}
	h.act("open_mycard", nil)
	_, revealDenied := h.act("reveal:on", nil)
	assertValidView(t, revealDenied, "张三", "13812345678", "zhangsan@example.com")

	// Trusted device reveal renders inline-code chips for My Card!
	h.viewer = testDeviceID
	_, revealed := h.act("reveal:on", nil)
	chips := viewMarkdownText(revealed, "mc-chips")
	for _, want := range []string{"`张三`", "`13812345678`", "`zhangsan@example.com`"} {
		if !strings.Contains(chips, want) {
			t.Errorf("My Card reveal chips missing %q: %q", want, chips)
		}
	}

	// Editing My Card on trusted device shows dynamic placeholder with derived greeting.
	_, editForm := h.act("nav:mycard_edit", nil)
	dispField := findField(editForm, "display_name")
	if dispField == nil || !strings.Contains(dispField.Placeholder, "张先生") {
		t.Fatalf("expected derived greeting placeholder on display_name, got %+v", dispField)
	}
}

func TestContentFirstFormsPrefillsPostalAutoFillAndSubjectHiding(t *testing.T) {
	h := startVaultHost(t, "zh-Hans", nil)
	h.render()

	// Seed My Card first.
	h.act("save_mycard", map[string]string{
		"name":   "李明",
		"gender": "male",
		"phone":  "13900001111",
		"email":  "liming@example.com",
	})

	// 1. Add Record Picker: 9 clean types, NO standalone identity!
	_, picker := h.act("side:record_new", nil)
	pickerBody := assertValidView(t, picker)
	if findAction(picker, "pick_template:identity") != nil {
		t.Fatal("standalone identity must be removed from Add Record picker")
	}
	for _, tmplID := range []string{"address", "invoice", "contact", "document", "bank_card", "utility_account", "key_contact", "emergency_health", "custom"} {
		if findAction(picker, "pick_template:"+tmplID) == nil {
			t.Errorf("picker missing template %q", tmplID)
		}
	}
	if !strings.Contains(pickerBody, "常用填表") || !strings.Contains(pickerBody, "证件、资产与亲友") {
		t.Fatal("picker must group into 2 concise sections")
	}

	// 2. Untrusted device opening new address MUST NOT leak MyCard name/phone into prefills!
	h.viewer = ""
	_, untrustedAddrForm := h.act("pick_template:address", nil)
	assertValidView(t, untrustedAddrForm, "李明", "13900001111")

	// 3. Trusted device opening new address auto-prefills recipient & phone, puts core fields FIRST,
	//    hides Subject selector (single subject), and has ZERO (L1)/(L2)/(L3) in labels!
	h.viewer = testDeviceID
	_, addrForm := h.act("nav:record_new:address", nil)
	addrFormBody := assertValidView(t, addrForm, "(L1)", "(L2)", "(L3)")
	if f := findField(addrForm, "f_recipient"); f == nil || f.Value != "李明" {
		t.Fatalf("address recipient not prefilled from My Card: %+v", f)
	}
	if f := findField(addrForm, "f_phone"); f == nil || f.Value != "13900001111" {
		t.Fatalf("address phone not prefilled from My Card: %+v", f)
	}
	if findField(addrForm, "subject_id") != nil {
		t.Fatal("subject_id selector must be hidden when len(owner.Subjects) <= 1")
	}
	coreSec := findSection(addrForm, "record-form-core")
	if coreSec == nil || len(coreSec.Items) < 2 || coreSec.Items[0].Name != "f_recipient" || coreSec.Items[len(coreSec.Items)-1].Name != "title" {
		t.Fatalf("address form must put core fields first and optional title after core fields: %+v", coreSec)
	}
	if !strings.Contains(addrFormBody, "默认按推荐密级保护，保存后可在详情页按字段调整。") {
		t.Fatal("record form missing quiet privacy footer note")
	}

	// 4. Save address with EMPTY title and BLANK postal_code -> auto-derives title AND auto-fills Shenzhen postal code 518000!
	_, savedAddr := h.act("save_record", map[string]string{
		"f_recipient":   "李明",
		"f_phone":       "13900001111",
		"f_province":    "广东省",
		"f_city":        "深圳市",
		"f_district":    "南山区",
		"f_detail":      "科技园路88号",
		"f_postal_code": "",
		"title":         "",
		"keywords":      "公司, 美团",
	})
	_, revealedAddr := h.act("reveal:on", nil)
	chips := viewMarkdownText(revealedAddr, "copy-field-chips")
	if !strings.Contains(chips, "`518000`") {
		t.Fatalf("expected auto-filled city postal code 518000, got chips: %q", chips)
	}
	if savedAddr.Title == "" {
		t.Fatal("expected auto-derived title when submitted blank")
	}

	// 5. Save address with EXPLICIT postal_code 100102 -> NEVER overwrite user-entered value!
	h.act("nav:record_new:address", nil)
	h.act("save_record", map[string]string{
		"f_recipient":   "李明",
		"f_phone":       "13900001111",
		"f_province":    "北京市",
		"f_city":        "北京市",
		"f_district":    "朝阳区",
		"f_detail":      "望京SOHO",
		"f_postal_code": "100102",
		"title":         "北京办公室",
	})
	_, revealedBj := h.act("reveal:on", nil)
	bjChips := viewMarkdownText(revealedBj, "copy-field-chips")
	if !strings.Contains(bjChips, "`100102`") || strings.Contains(bjChips, "`100000`") {
		t.Fatalf("user-entered postal_code 100102 was overwritten: %q", bjChips)
	}

	// 6. Bank card & document auto-prefill holder_name from My Card.
	_, bankForm := h.act("nav:record_new:bank_card", nil)
	if f := findField(bankForm, "f_holder_name"); f == nil || f.Value != "李明" {
		t.Fatalf("bank_card holder_name not prefilled from My Card: %+v", f)
	}
	_, docForm := h.act("nav:record_new:document", nil)
	if f := findField(docForm, "f_holder_name"); f == nil || f.Value != "李明" {
		t.Fatalf("document holder_name not prefilled from My Card: %+v", f)
	}

	// 7. Adding a second subject makes subject_id selector appear in bottom optional section!
	h.act("nav:subjects", nil)
	h.act("nav:subject_new", nil)
	h.act("save_subject", map[string]string{"title": "家人", "kind": "person"})
	_, multiSubjForm := h.act("nav:record_new:address", nil)
	if findField(multiSubjForm, "subject_id") == nil {
		t.Fatal("subject_id selector must appear when multiple subjects exist")
	}
}

func TestFastCopyPresetsInlineCodeChipsAndBacktickEscaping(t *testing.T) {
	h := startVaultHost(t, "zh-Hans", seedSampleVault(t))
	h.render()

	// Open self-contained address record -> masked by default, NO code block, NO plaintext,
	// crisp 4-choice segmented control (全套收件 / 省市区+详址 / 仅详址 / 自选字段),
	// and quiet semantic chat summary line!
	_, masked := h.act("open_pinned_record:rec_addr", nil)
	if code := viewCodeText(masked); code != "" {
		t.Fatalf("expected no code block before reveal, got %q", code)
	}
	maskedBody := assertValidView(t, masked, "00012345678", "示例路42号8楼", "示例收件人")
	if !strings.Contains(maskedBody, "对话默认摘要") || !strings.Contains(maskedBody, "北京市") || !strings.Contains(maskedBody, "100000") {
		t.Fatalf("record detail missing semantic chat summary line: %s", maskedBody)
	}
	var seg *wire.Component
	for i := range masked.Sections {
		for j := range masked.Sections[i].Items {
			if masked.Sections[i].Items[j].Type == wire.ComponentSegmented {
				seg = &masked.Sections[i].Items[j]
			}
		}
	}
	if seg == nil || len(seg.Choices) != 4 {
		t.Fatalf("expected 4-choice ComponentSegmented on self-contained address, got %+v", seg)
	}
	wantPresets := []string{"delivery_full", "address_full", "address_detail", recipeCustom}
	for i, want := range wantPresets {
		if seg.Choices[i].Value != want {
			t.Errorf("preset[%d] = %q, want %q", i, seg.Choices[i].Value, want)
		}
	}

	// Untrusted device reveal fails closed!
	h.viewer = ""
	_, denied := h.act("reveal:on", map[string]string{"viewer_device_id": string(testDeviceID)})
	assertValidView(t, denied, "00012345678", "示例路42号8楼", "示例收件人")
	if viewCodeText(denied) != "" || viewMarkdownText(denied, "copy-field-chips") != "" {
		t.Fatal("untrusted device revealed copy components")
	}

	// Malformed device ID fails closed!
	h.viewer = "dev_bad"
	_, denied2 := h.act("reveal:on", nil)
	if viewCodeText(denied2) != "" {
		t.Fatal("malformed device ID revealed code block")
	}

	// Trusted device reveal shows BOTH combined ComponentCode AND inline-code ComponentMarkdown chips!
	h.viewer = testDeviceID
	_, revealed := h.act("reveal:on", nil)
	if got := viewCodeText(revealed); got != "示例收件人 00012345678 北京市北京市朝阳区示例路42号8楼" {
		t.Fatalf("delivery_full combined code: got %q", got)
	}
	chips := viewMarkdownText(revealed, "copy-field-chips")
	for _, want := range []string{"`示例收件人`", "`00012345678`", "`100102`", "`示例路42号8楼`"} {
		if !strings.Contains(chips, want) {
			t.Errorf("inline-code chips missing %q: %q", want, chips)
		}
	}

	// Switch presets cleanly.
	_, addrFull := h.act("set_recipe", map[string]string{"recipe": "address_full"})
	if got := viewCodeText(addrFull); got != "北京市北京市朝阳区示例路42号8楼" {
		t.Fatalf("address_full: got %q", got)
	}
	_, addrDetail := h.act("set_recipe", map[string]string{"recipe": "address_detail"})
	if got := viewCodeText(addrDetail); got != "示例路42号8楼" {
		t.Fatalf("address_detail: got %q", got)
	}
	_, customView := h.act("set_recipe", map[string]string{"recipe": recipeCustom})
	if findAction(customView, "apply_fields") == nil {
		t.Fatal("custom preset must render apply_fields action")
	}
	_, subsetView := h.act("apply_fields", map[string]string{"fields": `["recipient","detail"]`})
	if got := viewCodeText(subsetView); got != "示例收件人 示例路42号8楼" {
		t.Fatalf("custom subset: got %q", got)
	}

	// Stale rv:true when device disappears MUST fail closed!
	h.viewer = ""
	stripped := h.render()
	assertValidView(t, stripped, "00012345678", "示例路42号8楼", "示例收件人")
	if viewCodeText(stripped) != "" {
		t.Fatal("stale rv:true leaked plaintext without trusted device")
	}

	// Hide plaintext immediately re-masks.
	h.viewer = testDeviceID
	h.act("reveal:on", nil)
	_, hidden := h.act("reveal:off", nil)
	if viewCodeText(hidden) != "" || viewMarkdownText(hidden, "copy-field-chips") != "" {
		t.Fatal("reveal:off left plaintext copy components visible")
	}

	// Verify backtick escaping helper produces valid CommonMark inline code.
	if got := markdownInlineCode("a`b``c"); got != "```a`b``c```" {
		t.Fatalf("markdownInlineCode inner backticks: got %q", got)
	}
	if got := markdownInlineCode("`edge`"); got != "`` `edge` ``" {
		t.Fatalf("markdownInlineCode edge backticks: got %q", got)
	}
}

func TestCustomMultilineRecordAndLegacyCustomEdit(t *testing.T) {
	// Seed a legacy 0.1.x custom record using label_1..2 / value_1..2.
	h := startVaultHost(t, "zh-Hans", func(svc *vault.Service) {
		v, err := svc.Save(vault.ActorOwnerUI, 0, vault.Change{
			Subject: &vault.Subject{ID: "subj_self", Kind: vault.Person, Title: "本人"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Save(vault.ActorOwnerUI, v, vault.Change{
			Record: &vault.Record{
				ID: "rec_legacy_custom", TemplateID: "custom", SubjectID: "subj_self", Title: "旧版车档",
				Fields: map[string]string{
					"category": "车辆",
					"label_1":  "车牌号", "value_1": "粤B·88888",
					"label_2": "车险单号", "value_2": "INS-2026-001",
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
	})
	h.render()

	// 1. Editing legacy 0.1.x custom record pre-populates the multiline f_entries textarea!
	_, editForm := h.act("nav:record_edit:rec_legacy_custom", nil)
	entriesField := findField(editForm, "f_entries")
	if entriesField == nil || entriesField.Kind != wire.FieldKindMultiline {
		t.Fatalf("custom form must use FieldKindMultiline f_entries, got %+v", entriesField)
	}
	if !strings.Contains(entriesField.Value, "车牌号：粤B·88888") || !strings.Contains(entriesField.Value, "车险单号：INS-2026-001") {
		t.Fatalf("legacy custom record did not pre-populate multiline entries: %q", entriesField.Value)
	}
	if findField(editForm, "f_label_1") != nil {
		t.Fatal("old 6-box label_1..3 fields must be replaced by f_entries")
	}

	// 2. Creating new custom record rejects credentials & malformed lines, and saves arbitrary N lines + backticks safely!
	h.act("nav:record_new:custom", nil)
	_, credRejected := h.act("save_record", map[string]string{
		"f_category": "网络",
		"f_entries":  "WiFi密码：secret123",
	})
	if !strings.Contains(assertValidView(t, credRejected), "不允许保存密码") {
		t.Fatal("custom multiline record must reject credentials")
	}
	_, badLine := h.act("save_record", map[string]string{
		"f_entries": "没有冒号的一行",
	})
	if !strings.Contains(assertValidView(t, badLine), "字段名：内容") {
		t.Fatal("malformed custom entry line must show format guidance")
	}

	_, customDetail := h.act("save_record", map[string]string{
		"f_category": "航空",
		"f_entries":  "国航金卡：CA998877\n东航常旅客：MU`12345`\n座位偏好：靠窗\n餐食偏好：低脂",
		"title":      "",
	})
	assertValidView(t, customDetail, "CA998877", "MU`12345`")
	_, customRevealed := h.act("reveal:on", nil)
	code := viewCodeText(customRevealed)
	if !strings.Contains(code, "国航金卡：CA998877") || !strings.Contains(code, "餐食偏好：低脂") {
		t.Fatalf("custom multiline code block unexpected: %q", code)
	}
	chips := viewMarkdownText(customRevealed, "copy-field-chips")
	if !strings.Contains(chips, "`CA998877`") || !strings.Contains(chips, "`` MU`12345` ``") {
		t.Fatalf("custom multiline inline chips unexpected: %q", chips)
	}
}

func TestLegacyProfilesReadOnlyTailAndDeleteGuard(t *testing.T) {
	h := startVaultHost(t, "zh-Hans", seedLegacyProfileVault(t))
	home := h.render()

	// Legacy profile appears quietly in tail section; NO create/edit profile actions exist anywhere.
	if findSection(home, "side-legacy-profiles") == nil {
		t.Fatal("expected side-legacy-profiles section when legacy profiles exist")
	}
	if findAction(home, "nav:profile_new") != nil || findAction(home, "nav:profile_edit") != nil {
		t.Fatal("legacy profile creation/editing must be completely removed")
	}

	// Open legacy profile -> read-only detail with copy & delete only!
	_, profDetail := h.act("open_profile:prof_work_delivery", nil)
	assertValidView(t, profDetail, "00012345678", "示例路42号8楼")
	if findAction(profDetail, "nav:profile_edit") != nil {
		t.Fatal("legacy profile detail must be read-only (no edit button)")
	}
	_, profRevealed := h.act("reveal:on", nil)
	if got := viewCodeText(profRevealed); got != "示例收件人 00012345678 北京市北京市朝阳区示例路42号8楼" {
		t.Fatalf("legacy profile reveal output: got %q", got)
	}

	// Referential integrity: cannot delete record while bound by legacy profile.
	h.act("open_record:rec_phone", nil)
	_, inUse := h.act("delete_record:rec_phone", nil)
	if !strings.Contains(assertValidView(t, inUse), "旧版组合引用") {
		t.Fatal("expected referential integrity notice for record bound by legacy profile")
	}

	// Deleting legacy profile removes tail section completely!
	_, profDetail2 := h.act("open_profile:prof_work_delivery", nil)
	delAct := findAction(profDetail2, "delete_profile:")
	if delAct == nil || delAct.Confirm == "" {
		t.Fatal("delete_profile must carry Confirm dialog")
	}
	res, afterDel := h.act("delete_profile:prof_work_delivery", nil)
	if res.Toast != "旧版组合已删除" {
		t.Fatalf("delete_profile toast: got %q", res.Toast)
	}
	if findSection(afterDel, "side-legacy-profiles") != nil {
		t.Fatal("legacy profile section must disappear once all legacy profiles are deleted")
	}
}

func TestSensitivityManagementHumanFriendlyAndRequiresConfirmationForL1(t *testing.T) {
	h := startVaultHost(t, "zh-Hans", seedSampleVault(t))
	h.render()

	h.act("open_record:rec_inv", nil)
	_, sensView := h.act("nav:sensitivity:rec_inv", nil)
	sensBody := assertValidView(t, sensView, "6222000000009999", "TEST00001234")
	for _, want := range []string{"对话直出", "摘要与按次授权（推荐）", "仅本机可见"} {
		if !strings.Contains(sensBody, want) {
			t.Errorf("sensitivity sub-view missing human-friendly label %q", want)
		}
	}

	// Lowering L2/L3 to L1 MUST require explicit confirmation mentioning model context & chat history!
	recL1 := findAction(sensView, "set_sens_confirm:rec_inv::1")
	if recL1 == nil || !strings.Contains(recL1.Confirm, "模型上下文") || !strings.Contains(recL1.Confirm, "聊天历史") {
		t.Fatalf("record L1 action must require explicit chat disclosure confirmation: %+v", recL1)
	}
	taxL1 := findAction(sensView, "set_sens_confirm:rec_inv:tax_id:1")
	if taxL1 == nil || !strings.Contains(taxL1.Confirm, "模型上下文") {
		t.Fatalf("tax_id L2->L1 action must require confirmation: %+v", taxL1)
	}
	bankL1 := findAction(sensView, "set_sens_confirm:rec_inv:bank_account:1")
	if bankL1 == nil || !strings.Contains(bankL1.Confirm, "模型上下文") {
		t.Fatalf("bank_account L3->L1 action must require confirmation: %+v", bankL1)
	}
	// Raising L1->L2 or lowering L3->L2 does NOT need chat disclosure confirmation.
	if titleL2 := findAction(sensView, "set_sens:rec_inv:title:2"); titleL2 == nil || titleL2.Confirm != "" {
		t.Fatalf("title L1->L2 should not need confirmation: %+v", titleL2)
	}
	if bankL2 := findAction(sensView, "set_sens:rec_inv:bank_account:2"); bankL2 == nil || bankL2.Confirm != "" {
		t.Fatalf("bank_account L3->L2 should not need confirmation: %+v", bankL2)
	}

	// Direct unconfirmed bypass MUST be rejected by vault.Service!
	_, blocked := h.act("set_sens:rec_inv:tax_id:1", nil)
	if !strings.Contains(assertValidView(t, blocked), "必须经过二次确认") {
		t.Fatal("unconfirmed L2->L1 attempt was not rejected")
	}

	// Raise title L1->L2, then resetting to Inherit (back to L1) MUST require confirmation!
	_, raised := h.act("set_sens:rec_inv:title:2", nil)
	if resetTitle := findAction(raised, "set_sens_confirm:rec_inv:title:0"); resetTitle == nil || !strings.Contains(resetTitle.Confirm, "模型上下文") {
		t.Fatalf("clearing L2 override on default-L1 title must require confirmation: %+v", resetTitle)
	}

	// Confirmed downgrade of tax_id to L1 persists while bank_account stays L3!
	res, lowered := h.act("set_sens_confirm:rec_inv:tax_id:1", nil)
	if res.Toast == "" {
		t.Fatal("expected toast on sensitivity update")
	}
	if !strings.Contains(assertValidView(t, lowered), "对话直出 · 已调整") {
		t.Fatal("expected human-friendly updated badge after confirmed downgrade")
	}

	st, err := store.Open(h.dataDir, testVaultKey)
	if err != nil {
		t.Fatal(err)
	}
	svc := vault.NewService(st)
	proj, err := svc.Project(vault.Selection{RecordID: "rec_inv", RecipeID: "invoice_tax_id"}, vault.View{Channel: vault.ChannelChat})
	if err != nil || proj.Text != "TEST00001234" || proj.Sensitivity != vault.L1 {
		t.Fatalf("expected tax_id to be L1: %+v, %v", proj, err)
	}
	if _, err := svc.Project(vault.Selection{RecordID: "rec_inv", Fields: []string{"bank_account"}}, vault.View{Channel: vault.ChannelChat}); !errors.Is(err, vault.ErrForbidden) {
		t.Fatalf("bank_account must remain L3 forbidden in chat, got %v", err)
	}
}

func TestFullCRUDVersionConflictAndDeleteGuards(t *testing.T) {
	h := startVaultHost(t, "en", nil)
	h.render()

	// 1. Create a contact record (auto-creates default Myself subject in 1 step).
	h.act("side:record_new", nil)
	h.act("pick_template:contact", nil)
	res, recView := h.act("save_record", map[string]string{
		"title":    "Primary Mobile",
		"keywords": "mobile, daily, shipping",
		"pinned":   "true",
		"f_phone":  "00099998888",
	})
	if res.Toast != "Record saved" {
		t.Fatalf("save_record toast: got %q", res.Toast)
	}
	var st pageState
	if err := json.Unmarshal([]byte(recView.State), &st); err != nil || st.ID == "" {
		t.Fatalf("expected saved record ID in state: %q", recView.State)
	}
	recID := st.ID

	// 2. Edit record requires trusted device (fail-closed without viewer_device_id).
	h.viewer = ""
	_, editBlocked := h.act("nav:record_edit:"+recID, nil)
	rawEditBlocked := assertValidView(t, editBlocked, "00099998888")
	if !strings.Contains(rawEditBlocked, "Device not verified") {
		t.Fatal("edit record form must fail closed on untrusted device")
	}

	// Edit record on trusted device & verify keywords round-trip!
	h.viewer = testDeviceID
	h.act("back:record:"+recID, nil)
	_, editForm := h.act("nav:record_edit:"+recID, nil)
	if kw := findField(editForm, "keywords"); kw == nil || kw.Value != "mobile, daily, shipping" {
		t.Fatalf("keywords did not round-trip cleanly: %+v", kw)
	}
	staleEditState := editForm.State

	// Concurrent write bumps vault version -> stale edit MUST hit optimistic conflict!
	stObj, err := store.Open(h.dataDir, testVaultKey)
	if err != nil {
		t.Fatal(err)
	}
	svc := vault.NewService(stObj)
	curOwner, err := svc.InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Save(vault.ActorOwnerUI, curOwner.Version, vault.Change{
		Subject: &vault.Subject{ID: "subj_org", Kind: vault.Organization, Title: "Acme Inc"},
	}); err != nil {
		t.Fatal(err)
	}

	h.state = staleEditState
	_, conflictView := h.act("save_record", map[string]string{
		"subject_id": "subj_self",
		"title":      "Stale Overwrite Attempt",
		"f_phone":    "00011112222",
	})
	if !strings.Contains(assertValidView(t, conflictView), "changed in another request") {
		t.Fatal("stale form submit was not rejected with version conflict notice")
	}
	proj, err := svc.Project(vault.Selection{RecordID: recID, RecipeID: "phone_only"}, vault.View{
		Channel: vault.ChannelOwnerUI, Reveal: true, ViewerDeviceID: string(testDeviceID),
	})
	if err != nil || proj.Text != "00099998888" {
		t.Fatalf("stale write overwrote phone: %+v, %v", proj, err)
	}

	// Re-submit on refreshed state succeeds!
	_, updatedRec := h.act("save_record", map[string]string{
		"subject_id": "subj_self",
		"title":      "Updated Mobile",
		"keywords":   "work-phone, work",
		"pinned":     "false",
		"f_phone":    "00077776666",
	})
	if !strings.Contains(updatedRec.Title, "Updated Mobile") {
		t.Fatalf("expected updated record title, got %q", updatedRec.Title)
	}

	// Toggle pin & delete record.
	res, _ = h.act("toggle_pin_record:"+recID, nil)
	if res.Toast != "Pinned" {
		t.Fatalf("toggle_pin_record toast: got %q", res.Toast)
	}
	res, _ = h.act("delete_record:"+recID, nil)
	if res.Toast != "Record deleted" {
		t.Fatalf("delete_record toast: got %q", res.Toast)
	}

	// Subjects CRUD & Delete via Security & Settings.
	h.act("side:security", nil)
	h.act("nav:subjects", nil)
	h.act("nav:subject_new", nil)
	res, subjList := h.act("save_subject", map[string]string{"title": "Family", "kind": "person"})
	if res.Toast != "Subject saved" {
		t.Fatalf("save_subject toast: got %q", res.Toast)
	}
	if !strings.Contains(assertValidView(t, subjList), "Family") {
		t.Fatal("saved subject missing from subjects view")
	}
	res, _ = h.act("delete_subject:subj_org", nil)
	if res.Toast != "Subject deleted" {
		t.Fatalf("delete_subject toast: got %q", res.Toast)
	}

	// Unknown action returns RPC invalid error.
	var rpcErr *ext.Error
	err = h.host.Call("ui.action", wire.UIParams{
		Contribution: "declarative", Placement: wire.PlacementExtensionPage, Size: wire.SizeFull,
		UIVersion: 6, Action: "unsupported_action", ViewerDeviceID: testDeviceID,
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != "invalid" {
		t.Fatalf("unknown action: got %v, want invalid", err)
	}
}

func TestBilingualViewsAndRecipeLabelsWithinLimits(t *testing.T) {
	for _, locale := range []string{"zh-Hans", "en"} {
		t.Run(locale, func(t *testing.T) {
			h := startVaultHost(t, locale, seedLegacyProfileVault(t))
			h.render()
			h.act("open_mycard", nil)
			h.act("reveal:on", nil)
			h.act("nav:mycard_edit", nil)
			h.act("open_profile:prof_work_delivery", nil)
			h.act("reveal:on", nil)
			h.act("open_record:rec_inv", nil)
			h.act("reveal:on", nil)
			h.act("set_recipe", map[string]string{"recipe": recipeCustom})
			h.act("nav:sensitivity:rec_inv", nil)
			h.act("back:record:rec_inv", nil)
			h.act("nav:record_edit:rec_inv", nil)
			h.act("side:record_new", nil)
			h.act("side:security", nil)
			h.act("nav:subjects", nil)
			h.act("nav:subject_edit:subj_self", nil)
		})
	}
	ids := []string{recipeAll, recipeCustom, "bank_transfer", "emergency_card"}
	for _, rc := range vault.Recipes() {
		ids = append(ids, rc.ID)
	}
	for _, loc := range []string{"zh-Hans", "en"} {
		l := langFor(loc)
		for _, id := range ids {
			label := l.recipeLabel(id)
			if label == id || len([]rune(label)) > 12 {
				t.Errorf("locale %s recipe %s label %q invalid or exceeds 12 runes", loc, id, label)
			}
		}
		for _, tmpl := range vault.BuiltinTemplates() {
			if name := l.templateName(tmpl.ID); name == tmpl.ID || name == "" {
				t.Errorf("locale %s template %s missing localized name", loc, tmpl.ID)
			}
			for _, f := range tmpl.Fields {
				if lbl := l.fieldLabelFor(tmpl.ID, f.Key, f.Label); lbl == f.Key || lbl == "" {
					t.Errorf("locale %s template %s field %s missing localized label", loc, tmpl.ID, f.Key)
				}
			}
		}
	}
	if got := parseTags("高频，收件、快递; 高频, work"); !slices.Equal(got, []string{"高频", "收件", "快递", "work"}) {
		t.Fatalf("parseTags: got %v", got)
	}
}

func TestSecuritySettingsEnableChangeDisablePassphrase(t *testing.T) {
	const (
		pass1 = "alpha-vault-passphrase-1"
		pass2 = "beta-vault-passphrase-2"
	)

	// 1. Empty vault: security panel safely guides user to create first record before enabling passphrase.
	emptyH := startVaultHost(t, "zh-Hans", nil)
	emptyH.render()
	_, emptySec := emptyH.act("side:security", nil)
	rawEmptySec := assertValidView(t, emptySec, pass1, pass2)
	if !strings.Contains(rawEmptySec, "去新建第一条记录") {
		t.Fatalf("empty vault security panel should guide record creation first: %s", rawEmptySec)
	}

	// 2. Seeded vault in key mode -> Enable -> verify old vault_key cannot open -> Change -> Disable -> verify vault_key works again!
	h := startVaultHost(t, "zh-Hans", seedSampleVault(t))
	h.render()
	_, secView := h.act("side:security", nil)
	secBody := assertValidView(t, secView, pass1, pass2)
	for _, want := range []string{"免密模式", "轮换全新数据密钥", "历史托管密钥将永久失效", "主密码无法找回", "离线备份"} {
		if !strings.Contains(secBody, want) {
			t.Errorf("security view missing warning text %q", want)
		}
	}
	enableAct := findAction(secView, "enable_passphrase")
	if enableAct == nil || enableAct.Confirm == "" {
		t.Fatalf("enable_passphrase action must carry confirmation warning: %+v", enableAct)
	}

	// Missing ack_rotate / short / mismatched rejected.
	_, noAck := h.act("enable_passphrase", map[string]string{
		"new_passphrase": pass1, "confirm_passphrase": pass1, "ack_rotate": "false",
	})
	if !strings.Contains(assertValidView(t, noAck, pass1), "请先勾选确认") {
		t.Fatal("enable_passphrase without ack_rotate must be rejected")
	}
	_, shortView := h.act("enable_passphrase", map[string]string{
		"new_passphrase": "short", "confirm_passphrase": "short", "ack_rotate": "true",
	})
	if !strings.Contains(assertValidView(t, shortView, "short"), "至少需要 8 个") {
		t.Fatal("short passphrase must be rejected")
	}
	_, mismatchView := h.act("enable_passphrase", map[string]string{
		"new_passphrase": pass1, "confirm_passphrase": pass2, "ack_rotate": "true",
	})
	if !strings.Contains(assertValidView(t, mismatchView, pass1, pass2), "不一致") {
		t.Fatal("mismatched passphrase confirmation must be rejected")
	}

	// Valid enable succeeds, rotates DEK, invalidates old vault_key, never echoes passphrase!
	res, enabledView := h.act("enable_passphrase", map[string]string{
		"new_passphrase": pass1, "confirm_passphrase": pass1, "ack_rotate": "true",
	})
	if res.Toast != "主密码已启用" {
		t.Fatalf("enable_passphrase toast: got %q", res.Toast)
	}
	enabledBody := assertValidView(t, enabledView, pass1, pass2)
	if !strings.Contains(enabledBody, "Argon2id 主密码保护已启用") || !strings.Contains(enabledBody, "立即锁定") {
		t.Fatalf("expected enabled passphrase state: %s", enabledBody)
	}
	if _, err := store.Open(h.dataDir, testVaultKey); !errors.Is(err, store.ErrPassphraseRequired) {
		t.Fatalf("old vault_key opened passphrase vault: err=%v", err)
	}
	probe, err := store.Probe(h.dataDir)
	if err != nil || probe.KeyMode != store.KeyModePassphrase {
		t.Fatalf("probe after enable: %+v, err=%v", probe, err)
	}

	// Change passphrase.
	_, badCur := h.act("change_passphrase", map[string]string{
		"change_current_passphrase": "wrong-current-pass",
		"change_new_passphrase":     pass2,
		"change_confirm_passphrase": pass2,
	})
	if !strings.Contains(assertValidView(t, badCur, "wrong-current-pass", pass1, pass2), "当前主密码不正确") {
		t.Fatal("change_passphrase with wrong current passphrase must fail")
	}
	res, changedView := h.act("change_passphrase", map[string]string{
		"change_current_passphrase": pass1,
		"change_new_passphrase":     pass2,
		"change_confirm_passphrase": pass2,
	})
	if res.Toast != "主密码已更新" {
		t.Fatalf("change_passphrase toast: got %q", res.Toast)
	}
	assertValidView(t, changedView, pass1, pass2)

	// Lock, verify pass1 fails and pass2 unlocks!
	h.act("side:lock_now", nil)
	_, oldPassFail := h.act("unlock", map[string]string{"passphrase": pass1})
	if !strings.Contains(assertValidView(t, oldPassFail, pass1, pass2), "主密码不正确") {
		t.Fatal("old passphrase should fail after change_passphrase")
	}
	h.act("unlock", map[string]string{"passphrase": pass2})

	// Disable passphrase.
	h.act("side:security", nil)
	_, badDis := h.act("disable_passphrase", map[string]string{
		"disable_current_passphrase": pass1, "ack_disable": "true",
	})
	if !strings.Contains(assertValidView(t, badDis, pass1, pass2), "当前主密码不正确") {
		t.Fatal("disable_passphrase with wrong current passphrase must fail")
	}
	res, disabledView := h.act("disable_passphrase", map[string]string{
		"disable_current_passphrase": pass2, "ack_disable": "true",
	})
	if res.Toast != "已切回免密模式" {
		t.Fatalf("disable_passphrase toast: got %q", res.Toast)
	}
	assertValidView(t, disabledView, pass1, pass2)

	probe, err = store.Probe(h.dataDir)
	if err != nil || probe.KeyMode != store.KeyModeVaultKey {
		t.Fatalf("probe after disable: %+v, err=%v", probe, err)
	}
	st, err := store.Open(h.dataDir, testVaultKey)
	if err != nil {
		t.Fatalf("vault_key open failed after disable_passphrase: %v", err)
	}
	owner, err := vault.NewService(st).InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI})
	if err != nil || len(owner.Records) != 4 {
		t.Fatalf("records after round-trip: len=%d, err=%v", len(owner.Records), err)
	}

	// 3. Disable passphrase without vault_key configured guides user to configure vault_key first!
	noKeyApp := newVaultApp()
	var noKeyDir string
	noKeyHost := exttest.StartWith(t, manifest, exttest.Serve(t, programWithApp(noKeyApp)), func(params *wire.InitializeParams) {
		params.Granted.Secrets = nil
		noKeyDir = params.Extension.DataDir
		st, err := store.Open(noKeyDir, testVaultKey)
		if err != nil {
			t.Fatal(err)
		}
		seedSampleVault(t)(vault.NewService(st))
		if _, err := st.EnablePassphrase(pass1); err != nil {
			t.Fatal(err)
		}
		params.Hub.Locale = "en"
	})
	noKeyH := &uiHarness{t: t, host: noKeyHost, dataDir: noKeyDir, locale: "en", viewer: testDeviceID}
	noKeyH.render()
	noKeyH.act("unlock", map[string]string{"passphrase": pass1})
	_, noKeySec := noKeyH.act("side:security", nil)
	noKeyBody := assertValidView(t, noKeySec, pass1)
	if !strings.Contains(noKeyBody, "Valid vault_key not configured") || findAction(noKeySec, "disable_passphrase") != nil {
		t.Fatalf("security panel without vault_key must block disable_passphrase: %s", noKeyBody)
	}
	_, forcedDis := noKeyH.act("disable_passphrase", map[string]string{
		"disable_current_passphrase": pass1, "ack_disable": "true",
	})
	if !strings.Contains(assertValidView(t, forcedDis, pass1), "64-character hexadecimal vault_key") {
		t.Fatal("direct disable_passphrase RPC without vault_key must fail with guidance")
	}
}

func TestAutoLockReplacesRevealedPage(test *testing.T) {
	app := newVaultApp()
	now := time.Now()
	app.now = func() time.Time { return now }
	page := startVaultHostWithApp(test, app, "zh-Hans", testVaultKey, seedSampleVault(test))
	if err := app.enablePassphrase("test-idle-passphrase"); err != nil {
		test.Fatal(err)
	}
	page.act("open_pinned_record:rec_addr", nil)
	_, revealed := page.act("reveal:on", nil)
	if !strings.Contains(viewCodeText(revealed), "00012345678") {
		test.Fatal("expected plaintext before auto-lock")
	}
	now = now.Add(15 * time.Minute)
	for _, action := range []string{"reveal:off", "back:home", "open_mycard", "lock_now", "refresh"} {
		page.state = revealed.State
		_, view := page.act(action, nil)
		body := assertValidView(test, view, "00012345678", "示例路42号8楼", "公司地址")
		if view.State != "" || findAction(view, "unlock") == nil || !strings.Contains(body, "已自动锁定") {
			test.Fatalf("%s did not replace the stale page with an auto-lock prompt", action)
		}
	}
}

func TestRefreshPreservesSessionAndReplacementLocksOldStore(test *testing.T) {
	app := newVaultApp()
	page := startVaultHostWithApp(test, app, "en", testVaultKey, seedSampleVault(test))
	const passphrase = "test-reload-passphrase"
	if err := app.enablePassphrase(passphrase); err != nil {
		test.Fatal(err)
	}
	page.act("open_record:rec_phone", nil)
	before, _ := app.snapshot()
	_, view := page.act("refresh", nil)
	after, _ := app.snapshot()
	if after.status != vaultReady || after.service != before.service || before.store.IsLocked() || findAction(view, "reveal:on") == nil {
		test.Error("refresh discarded the unlocked record page or its session")
	}
	for _, replace := range []string{"reload", "configure"} {
		old, _ := app.snapshot()
		if old.status != vaultReady {
			test.Fatal("expected an unlocked session before replacement")
		}
		if replace == "reload" {
			app.reload(test.Context())
		} else {
			app.configure(test.Context(), page.dataDir, testVaultKey, "en", nil)
		}
		if !old.store.IsLocked() {
			test.Errorf("%s retained the old KEK", replace)
		}
		if _, err := old.service.InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI}); !errors.Is(err, store.ErrLocked) {
			test.Errorf("%s left the old session readable: %v", replace, err)
		}
		page.act("unlock", map[string]string{"passphrase": passphrase})
	}
}

func TestRenderAfterConcurrentLock(test *testing.T) {
	app := newVaultApp()
	now := time.Now()
	app.now = func() time.Time { return now }
	startVaultHostWithApp(test, app, "en", testVaultKey, seedSampleVault(test))
	if err := app.enablePassphrase("test-concurrent-passphrase"); err != nil {
		test.Fatal(err)
	}
	open, _ := app.snapshot()
	now = now.Add(15 * time.Minute)
	app.snapshot()
	view := app.renderState(open, &ext.UIRequest{}, pageState{Screen: screenRecord, ID: "rec_phone", Reveal: true}, langFor("en"))
	body := assertValidView(test, view, "00012345678", "Vault unavailable", "Could not access local storage")
	if view.State != "" || findAction(view, "unlock") == nil || !strings.Contains(body, "auto-locked") {
		test.Fatal("render racing with auto-lock did not return an unlock prompt")
	}
}

func TestPassphraseRotationDirectorySyncWarning(test *testing.T) {
	const first, second = "first-test-passphrase", "second-test-passphrase"
	dir := test.TempDir()
	seedLookup(test, dir, testVaultKey)
	file, err := store.OpenWithDirSync(dir, testVaultKey, func(*os.File) error { return errors.New("simulated sync failure") })
	if err != nil {
		test.Fatal(err)
	}
	app := newVaultApp()
	app.vaultKey = testVaultKey
	app.state = openResult{status: vaultReady, store: file, service: vault.NewService(file)}
	now := time.Now()
	app.now = func() time.Time { return now }
	rotate := func(action string, values map[string]string, active, invalidated string, passphraseMode bool) {
		test.Helper()
		now = now.Add(time.Minute)
		app.autoLocked = true
		result, err := app.action(test.Context(), &ext.UIRequest{UIParams: wire.UIParams{Action: action, Values: values}})
		if err != nil {
			test.Fatal(err)
		}
		body := assertValidView(test, result.View, first, second, testVaultKey, "simulated sync failure", "原主密码仍有效", "未变更", "未被覆盖")
		var state pageState
		if err := json.Unmarshal([]byte(result.View.State), &state); err != nil || state.Screen != screenSecurity || state.NoticeTone != wire.ToneCaution {
			test.Errorf("%s: expected a security warning, got %+v, %v", action, state, err)
		}
		for _, part := range []string{active, invalidated, "目录同步", "立即", "备份"} {
			if !strings.Contains(state.Notice, part) || !strings.Contains(body, part) {
				test.Errorf("%s: missing %q from warning %q", action, part, state.Notice)
			}
		}
		wantActive := time.Time{}
		if passphraseMode {
			wantActive = now
		}
		if (findAction(result.View, "lock_now") != nil) != passphraseMode || app.autoLocked || !app.lastActive.Equal(wantActive) {
			test.Errorf("%s: wrong security mode or activity after rotation", action)
		}
	}
	rotate("enable_passphrase", map[string]string{
		"ack_rotate": "true", "new_passphrase": first, "confirm_passphrase": first,
	}, "主密码已生效", "旧 vault_key 已失效", true)
	if _, err := store.Open(dir, testVaultKey); !errors.Is(err, store.ErrPassphraseRequired) {
		test.Fatalf("expected passphrase mode on disk, got %v", err)
	}
	rotate("change_passphrase", map[string]string{
		"change_current_passphrase": first, "change_new_passphrase": second, "change_confirm_passphrase": second,
	}, "新主密码已生效", "旧主密码已失效", true)
	if _, err := store.OpenWithPassphrase(dir, first); !errors.Is(err, store.ErrInvalidKey) {
		test.Fatalf("expected rejection of the old passphrase, got %v", err)
	}
	rotate("disable_passphrase", map[string]string{
		"ack_disable": "true", "disable_current_passphrase": second,
	}, "免密模式已生效", "旧主密码已失效", false)
	if _, err := store.Open(dir, testVaultKey); err != nil {
		test.Fatal(err)
	}
}

func TestHomeDocumentExpiryAlertsNeverLeakL3(t *testing.T) {
	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	app := newVaultApp()
	app.now = func() time.Time { return fixedNow }

	const (
		secretExpired  = "E99998888"
		secretSoon     = "110101199001019999"
		secretUpcoming = "DL88887777"
		secretFar      = "C77776666"
	)

	seedDocs := func(svc *vault.Service) {
		must := func(v uint64, err error) uint64 {
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		v := uint64(0)
		v = must(svc.SaveMyCard(vault.ActorOwnerUI, v, vault.MyCard{Name: "陈明", Gender: "male"}))
		v = must(svc.Save(vault.ActorOwnerUI, v, vault.Change{
			Record: &vault.Record{
				ID: "doc_expired", TemplateID: "document", SubjectID: "subj_self", Title: "旧护照",
				Fields: map[string]string{
					"doc_type": "护照", "holder_name": "示例人", "doc_number": secretExpired,
					"expiry_date": "2026-05-27", // -5 days
				},
			},
		}))
		v = must(svc.Save(vault.ActorOwnerUI, v, vault.Change{
			Record: &vault.Record{
				ID: "doc_soon", TemplateID: "document", SubjectID: "subj_self", Title: "居民身份证",
				Fields: map[string]string{
					"doc_type": "身份证", "holder_name": "示例人", "doc_number": secretSoon,
					"expiry_date": "2026-06-16", // +15 days
				},
			},
		}))
		v = must(svc.Save(vault.ActorOwnerUI, v, vault.Change{
			Record: &vault.Record{
				ID: "doc_upcoming", TemplateID: "document", SubjectID: "subj_self", Title: "驾驶证",
				Fields: map[string]string{
					"doc_type": "驾照", "holder_name": "示例人", "doc_number": secretUpcoming,
					"expiry_date": "2026-07-31", // +60 days
				},
			},
		}))
		_ = must(svc.Save(vault.ActorOwnerUI, v, vault.Change{
			Record: &vault.Record{
				ID: "doc_far", TemplateID: "document", SubjectID: "subj_self", Title: "港澳通行证",
				Fields: map[string]string{
					"doc_type": "通行证", "holder_name": "示例人", "doc_number": secretFar,
					"expiry_date": "2026-09-29", // +120 days (outside 90-day window)
				},
			},
		}))
	}

	h := startVaultHostWithApp(t, app, "zh-Hans", testVaultKey, seedDocs)
	home := h.render()
	body := assertValidView(t, home, secretExpired, secretSoon, secretUpcoming, secretFar)

	// Finance group in left pane surfaces badges ONLY on the 3 expiring/expired documents (NOT doc_far)!
	finSec := findSection(home, "side-group-finance")
	if finSec == nil || len(finSec.Items) != 4 {
		t.Fatalf("expected 4 document rows in side-group-finance, got %+v", finSec)
	}
	badgedCount := 0
	for _, it := range finSec.Items {
		if it.Badge != nil {
			badgedCount++
			if strings.Contains(it.Key, "doc_far") {
				t.Fatalf("non-expiring doc_far should not have a badge: %+v", it.Badge)
			}
		}
	}
	if badgedCount != 3 {
		t.Fatalf("expected badges on exactly 3 expiring/expired documents, got %d", badgedCount)
	}

	// Main pane overview also renders compact expiry alerts section.
	alertSec := findSection(home, "home-expiry-alerts")
	if alertSec == nil || len(alertSec.Items) != 3 {
		t.Fatalf("expected 3 alerts in home-expiry-alerts, got %+v", alertSec)
	}
	if alertSec.Items[0].Badge == nil || alertSec.Items[0].Badge.Tone != wire.ToneDanger || alertSec.Items[0].Badge.Text != "已过期 5 天" {
		t.Fatalf("expired badge mismatch: %+v", alertSec.Items[0].Badge)
	}
	if alertSec.Items[1].Badge == nil || alertSec.Items[1].Badge.Tone != wire.ToneCaution || alertSec.Items[1].Badge.Text != "剩余 15 天" {
		t.Fatalf("30-day soon badge mismatch: %+v", alertSec.Items[1].Badge)
	}
	if alertSec.Items[2].Badge == nil || alertSec.Items[2].Badge.Tone != wire.ToneCaution || alertSec.Items[2].Badge.Text != "剩余 60 天" {
		t.Fatalf("90-day upcoming badge mismatch: %+v", alertSec.Items[2].Badge)
	}
	if !strings.Contains(body, "2026-05-27") || !strings.Contains(body, "2026-06-16") || !strings.Contains(body, "2026-07-31") {
		t.Fatal("expiry dates missing from view")
	}

	// Clicking an expiry alert row opens that document's detail view with masked doc_number and expiry badge.
	_, detail := h.act("open_expiry_record:doc_expired", nil)
	detailBody := assertValidView(t, detail, secretExpired)
	if !strings.Contains(detailBody, "旧护照") || !strings.Contains(detailBody, "已过期 5 天") || !strings.Contains(detailBody, "****8888") {
		t.Fatalf("document detail view mismatch: %s", detailBody)
	}

	// Verify English rendering of expiry badges.
	h.locale = "en"
	h.act("open_mycard", nil)
	enHome := h.render()
	enBody := assertValidView(t, enHome, secretExpired, secretSoon, secretUpcoming, secretFar)
	if !strings.Contains(enBody, "Expired 5d ago") || !strings.Contains(enBody, "15d left") || !strings.Contains(enBody, "60d left") {
		t.Fatalf("English expiry badges missing: %s", enBody)
	}
}

func TestPhase2TemplatesCRUDRevealRecipesAndDowngradeGuard(t *testing.T) {
	h := startVaultHost(t, "zh-Hans", nil)
	h.render()

	// 1. Bank card: create, L3 masked by default, trusted reveal renders 4-line bank_xfer code block + chips!
	h.act("side:record_new", nil)
	_, bankForm := h.act("pick_template:bank_card", nil)
	assertValidView(t, bankForm)
	_, bankDetail := h.act("save_record", map[string]string{
		"title":           "工资储蓄卡",
		"f_account_alias": "工资卡",
		"f_bank":          "招商银行",
		"f_branch":        "高新支行",
		"f_card_type":     "借记卡",
		"f_holder_name":   "示例持卡人",
		"f_card_number":   "6225880100004321",
	})
	bankMaskedBody := assertValidView(t, bankDetail, "6225880100004321")
	if !strings.Contains(bankMaskedBody, "****4321") || !strings.Contains(bankMaskedBody, "银行转账") {
		t.Fatalf("bank card detail missing masked last-4 or bank_xfer label: %s", bankMaskedBody)
	}
	if code := viewCodeText(bankDetail); code != "" {
		t.Fatalf("bank card must not show code block before reveal: %q", code)
	}
	h.viewer = ""
	_, bankDenied := h.act("reveal:on", nil)
	assertValidView(t, bankDenied, "6225880100004321")
	h.viewer = testDeviceID
	_, bankRevealed := h.act("reveal:on", nil)
	wantBankXfer := "开户行：招商银行\n开户支行：高新支行\n持卡人：示例持卡人\n卡号：6225880100004321"
	if got := viewCodeText(bankRevealed); got != wantBankXfer {
		t.Fatalf("bank_xfer revealed block:\ngot:  %q\nwant: %q", got, wantBankXfer)
	}
	if !strings.Contains(viewMarkdownText(bankRevealed, "copy-field-chips"), "`6225880100004321`") {
		t.Fatal("bank card reveal missing inline-code card number chip")
	}

	// 2. Document: invalid date rejected, valid YYYY-MM-DD saved, L3->L1 downgrade requires explicit confirmation!
	h.act("nav:record_new:document", nil)
	_, badDateView := h.act("save_record", map[string]string{
		"title":         "本人护照",
		"f_doc_type":    "护照",
		"f_holder_name": "示例人",
		"f_doc_number":  "E12345678",
		"f_expiry_date": "2030/05/01",
	})
	if !strings.Contains(assertValidView(t, badDateView), "YYYY-MM-DD") {
		t.Fatal("invalid document date format must show YYYY-MM-DD notice")
	}
	_, docDetail := h.act("save_record", map[string]string{
		"title":         "本人护照",
		"f_doc_type":    "护照",
		"f_holder_name": "示例人",
		"f_doc_number":  "E12345678",
		"f_issue_date":  "2020-05-01",
		"f_expiry_date": "2030-05-01",
	})
	assertValidView(t, docDetail, "E12345678")
	var docState pageState
	_ = json.Unmarshal([]byte(docDetail.State), &docState)
	_, docSens := h.act("nav:sensitivity:"+docState.ID, nil)
	docL1 := findAction(docSens, "set_sens_confirm:"+docState.ID+":doc_number:1")
	if docL1 == nil || !strings.Contains(docL1.Confirm, "模型上下文") {
		t.Fatalf("doc_number L3->L1 must require explicit chat disclosure confirm: %+v", docL1)
	}
	_, unconfirmedDoc := h.act("set_sens:"+docState.ID+":doc_number:1", nil)
	if !strings.Contains(assertValidView(t, unconfirmedDoc, "E12345678"), "必须经过二次确认") {
		t.Fatal("unconfirmed doc_number L3->L1 must be rejected")
	}

	// 3. Utility account appears under 证件与金融.
	h.act("nav:record_new:utility_account", nil)
	_, utilDetail := h.act("save_record", map[string]string{
		"title":            "家里电费户号",
		"f_service_type":   "电费",
		"f_provider":       "国网示例电力",
		"f_account_number": "900123456789",
	})
	utilBody := assertValidView(t, utilDetail, "900123456789")
	if !strings.Contains(utilBody, "家里电费户号") || findSection(utilDetail, "side-group-finance") == nil {
		t.Fatal("utility account missing from side-group-finance")
	}

	// 4. Emergency & health: L3 medical fields masked by default, emerg_card preset works!
	h.act("nav:record_new:emergency_health", nil)
	_, healthDetail := h.act("save_record", map[string]string{
		"title":                     "紧急健康卡",
		"f_blood_type":              "O型Rh+",
		"f_allergies":               "青霉素过敏",
		"f_medical_notes":           "随身常备抗过敏药",
		"f_emergency_contact_name":  "林医生",
		"f_emergency_contact_phone": "00013800001",
		"f_emergency_relation":      "家人",
	})
	healthBody := assertValidView(t, healthDetail, "O型Rh+", "青霉素过敏", "随身常备抗过敏药", "00013800001")
	if !strings.Contains(healthBody, "紧急联络") {
		t.Fatalf("emergency_health detail missing emerg_card label: %s", healthBody)
	}
	h.act("reveal:on", nil)
	_, emergBlock := h.act("set_recipe", map[string]string{"recipe": "emerg_card"})
	wantEmerg := "紧急联系人：林医生\n关系：家人\n紧急联系电话：00013800001"
	if got := viewCodeText(emergBlock); got != wantEmerg {
		t.Fatalf("emerg_card output:\ngot:  %q\nwant: %q", got, wantEmerg)
	}

	// 5. Key contact: appears in 亲友与补充 & contact_card recipe works!
	h.act("nav:record_new:key_contact", nil)
	_, contactDetail := h.act("save_record", map[string]string{
		"title":      "社区物业",
		"f_name":     "王经理",
		"f_relation": "物业",
		"f_phone":    "00013900002",
		"f_address":  "示例小区1栋服务中心",
		"f_birthday": "1985-08-20",
	})
	contactBody := assertValidView(t, contactDetail, "00013900002", "示例小区1栋服务中心")
	if !strings.Contains(contactBody, "联系人名片") || findSection(contactDetail, "side-group-more") == nil {
		t.Fatalf("key_contact detail missing contact_card label or side-group-more: %s", contactBody)
	}
	h.act("reveal:on", nil)
	_, contactCard := h.act("set_recipe", map[string]string{"recipe": "contact_card"})
	wantContact := "姓名：王经理\n关系：物业\n手机号：00013900002\n常用地址：示例小区1栋服务中心"
	if got := viewCodeText(contactCard); got != wantContact {
		t.Fatalf("contact_card output:\ngot:  %q\nwant: %q", got, wantContact)
	}
}

func TestDeclarativeBuiltinAndCustomTypeWidgets(t *testing.T) {
	now := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	app := newVaultApp()
	app.now = func() time.Time { return now }
	ct := vault.CustomType{
		ID:          "ct_device",
		Name:        "设备与保修",
		Description: "序列号与保修到期提醒",
		Icon:        "cpu",
		Fields: []vault.CustomFieldSpec{
			{Key: "f_1", Label: "设备名", Widget: vault.WidgetText, DefaultSensitivity: vault.L1},
			{Key: "f_2", Label: "延保档位", Widget: vault.WidgetSelect, Options: []string{"标准", "AppleCare+"}, DefaultSensitivity: vault.L1},
			{Key: "f_3", Label: "保修到期", Widget: vault.WidgetDate, ExpiryAlert: true, DefaultSensitivity: vault.L1},
			{Key: "f_4", Label: "备注说明", Widget: vault.WidgetTextarea, DefaultSensitivity: vault.L2},
		},
	}

	h := startVaultHostWithApp(t, app, "zh-Hans", testVaultKey, func(svc *vault.Service) {
		seedSampleVault(t)(svc)
		o, err := svc.InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.SaveCustomType(vault.ActorOwnerUI, o.Version, ct); err != nil {
			t.Fatal(err)
		}
	})
	h.render()

	// 1. Picker lists vehicle, insurance, membership, bank_card updated subtitle, and custom types.
	_, picker := h.act("side:record_new", nil)
	pickerBody := assertValidView(t, picker, "L3 高敏", "60s 自动清除")
	for _, want := range []string{"车辆信息", "保险保单", "会员与常旅客", "储蓄卡、信用卡、开户支行与卡号", "自定义类型", "设备与保修"} {
		if !strings.Contains(pickerBody, want) {
			t.Fatalf("picker missing %q: %s", want, pickerBody)
		}
	}

	// 2. Insurance form smart-prefills insured_person from My Card.
	_, insForm := h.act("pick_template:insurance", nil)
	assertValidView(t, insForm)
	if f := findField(insForm, "f_insured_person"); f == nil || f.Value != "示例收件人" {
		t.Fatalf("expected insured_person prefilled from My Card, got %+v", f)
	}

	// 3. Vehicle record with BOTH inspection_expiry & insurance_expiry renders valid unique expiry alerts.
	h.act("nav:record_new:vehicle", nil)
	_, vehDetail := h.act("save_record", map[string]string{
		"f_plate_number":      "沪A·88888",
		"f_model":             "Model Y",
		"f_vin":               "LSVTEST0000123456",
		"f_inspection_expiry": "2026-06-20",
		"f_insurance_expiry":  "2026-07-01",
	})
	assertValidView(t, vehDetail, "LSVTEST0000123456")

	// 4. Custom type form renders FieldKindChoice / FieldKindDate / FieldKindMultiline and saves cleanly!
	_, ctForm := h.act("nav:record_new:ct_device", nil)
	assertValidView(t, ctForm)
	if f := findField(ctForm, "f_f_2"); f == nil || f.Kind != wire.FieldKindChoice || len(f.Choices) != 3 {
		t.Fatalf("expected select widget as FieldKindChoice with 3 choices, got %+v", f)
	}
	if f := findField(ctForm, "f_f_3"); f == nil || f.Kind != wire.FieldKindDate {
		t.Fatalf("expected date widget as FieldKindDate, got %+v", f)
	}
	if f := findField(ctForm, "f_f_4"); f == nil || f.Kind != wire.FieldKindMultiline {
		t.Fatalf("expected textarea widget as FieldKindMultiline, got %+v", f)
	}

	_, ctDetail := h.act("save_record", map[string]string{
		"f_f_1": "MacBook Pro",
		"f_f_2": "AppleCare+",
		"f_f_3": "2026-06-15",
		"f_f_4": "官网购入发票已存",
	})
	ctDetailBody := assertValidView(t, ctDetail, "官网购入发票已存")
	for _, want := range []string{"设备与保修", "MacBook Pro", "AppleCare+", "2026-06-15"} {
		if !strings.Contains(ctDetailBody, want) {
			t.Fatalf("custom type detail missing %q: %s", want, ctDetailBody)
		}
	}

	// 5. Home expiry alerts include BOTH vehicle alerts AND custom type alert with zero duplicate action IDs!
	_, home := h.act("open_mycard", nil)
	homeBody := assertValidView(t, home, "LSVTEST0000123456")
	alertSec := findSection(home, "home-expiry-alerts")
	if alertSec == nil || len(alertSec.Items) < 3 {
		t.Fatalf("expected >=3 expiry alerts on home (2 vehicle + 1 custom), got %+v", alertSec)
	}
	if !strings.Contains(homeBody, "年检到期日") || !strings.Contains(homeBody, "保险到期日") || !strings.Contains(homeBody, "保修到期") {
		t.Fatalf("home expiry alerts missing vehicle/custom labels: %s", homeBody)
	}
}
