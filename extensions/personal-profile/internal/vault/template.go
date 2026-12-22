package vault

import "slices"

type FieldType string
type Mask string
type FieldWidget string

const (
	WidgetText     FieldWidget = "text"
	WidgetTextarea FieldWidget = "textarea"
	WidgetNumber   FieldWidget = "number"
	WidgetPhone    FieldWidget = "phone"
	WidgetEmail    FieldWidget = "email"
	WidgetDate     FieldWidget = "date"
	WidgetSelect   FieldWidget = "select"
)

const (
	Text   FieldType = "text"
	Phone  FieldType = "phone"
	Email  FieldType = "email"
	Number FieldType = "number"

	Hidden    Mask = "hidden"
	PhoneMask Mask = "phone"
	LastFour  Mask = "last_four"
)

type FieldSpec struct {
	Key                string
	Label              string
	Type               FieldType
	Semantic           string
	Mask               Mask
	DefaultSensitivity Sensitivity
	Widget             FieldWidget
	Options            []string
	ExpiryAlert        bool
}

type Template struct {
	ID     string
	Fields []FieldSpec
}

func defaultSensitivity(semantic string) Sensitivity {
	switch semantic {
	case "display_name", "alias", "title", "company_address", "account_alias", "category", "label_1", "label_2", "label_3",
		"doc_type", "bank", "card_type", "address_type", "purpose", "service_type", "provider", "relation",
		"model", "insurer", "inspection_expiry", "insurance_expiry", "policy_type", "claim_phone",
		"effective_date", "expiry_date", "program", "tier":
		return L1
	case "national_id", "passport", "bank_card", "bank_account", "card_number", "doc_number", "blood_type", "allergies", "medical_notes", "vin", "engine_number", "policy_number":
		return L3
	default:
		return L2
	}
}

func spec(key, label string, kind FieldType, mask Mask) FieldSpec {
	semantic := key
	if key == "recipient" {
		semantic = "name"
	}
	widget := FieldWidget(kind)
	switch key {
	case "note", "entries", "medical_notes", "allergies":
		widget = WidgetTextarea
	case "tax_id", "doc_number", "account_number":
		widget = WidgetNumber
	}
	return FieldSpec{Key: key, Label: label, Type: kind, Semantic: semantic, Mask: mask, DefaultSensitivity: defaultSensitivity(semantic), Widget: widget}
}

func dateSpec(key, label string, level Sensitivity, alert bool) FieldSpec {
	return FieldSpec{Key: key, Label: label, Type: Text, Semantic: key, Mask: Hidden, DefaultSensitivity: level, Widget: WidgetDate, ExpiryAlert: alert}
}

func Templates() []Template {
	catalog := BuiltinTemplates()
	for index, template := range catalog {
		catalog[index].Fields = slices.DeleteFunc(template.Fields, func(spec FieldSpec) bool {
			return spec.Key == "gender" || spec.Key == "display_name" || spec.Key == "entries"
		})
	}
	return catalog
}

// RecordTemplates is the subset supported by the declarative v18 editor.
func RecordTemplates() []Template {
	return []Template{
		{"identity", []FieldSpec{
			spec("name", "姓名", Text, Hidden),
			spec("gender", "性别", Text, Hidden),
			spec("display_name", "称呼", Text, Hidden),
			spec("alias", "别名", Text, Hidden),
		}},
		{"contact", []FieldSpec{
			spec("phone", "手机号", Phone, PhoneMask),
			spec("purpose", "用途", Text, Hidden),
			spec("email", "邮箱", Email, Hidden),
		}},
		{"address", []FieldSpec{
			spec("recipient", "收件人", Text, Hidden),
			spec("phone", "手机号", Phone, PhoneMask),
			spec("province", "省", Text, Hidden),
			spec("city", "市", Text, Hidden),
			spec("district", "区", Text, Hidden),
			spec("detail", "详细地址", Text, Hidden),
			spec("postal_code", "邮编", Number, Hidden),
			spec("address_type", "地址类型", Text, Hidden),
		}},
		{"invoice", []FieldSpec{
			spec("title", "抬头", Text, Hidden),
			spec("tax_id", "税号", Text, LastFour),
			spec("company_address", "单位地址", Text, Hidden),
			spec("company_phone", "单位电话", Phone, PhoneMask),
			spec("bank", "开户行", Text, Hidden),
			spec("bank_account", "银行账号", Number, LastFour),
		}},
		{"bank_card", []FieldSpec{
			spec("account_alias", "账户别名/用途", Text, Hidden),
			spec("bank", "开户行", Text, Hidden),
			spec("branch", "开户支行", Text, Hidden),
			spec("card_type", "卡种", Text, Hidden),
			spec("holder_name", "持卡人", Text, Hidden),
			spec("card_number", "卡号", Number, LastFour),
		}},
		{"document", []FieldSpec{
			spec("doc_type", "证件类型", Text, Hidden),
			spec("holder_name", "持证人", Text, Hidden),
			spec("doc_number", "证件号", Text, LastFour),
			spec("issuing_authority", "签发机关/国家", Text, Hidden),
			dateSpec("issue_date", "签发日期 YYYY-MM-DD", L2, false),
			dateSpec("expiry_date", "到期日期 YYYY-MM-DD", L2, true),
		}},
		{"utility_account", []FieldSpec{
			spec("service_type", "项目类型", Text, Hidden),
			spec("provider", "机构/地区", Text, Hidden),
			spec("account_number", "账号/户号", Text, LastFour),
			spec("note", "备注", Text, Hidden),
		}},
		{"emergency_health", []FieldSpec{
			spec("blood_type", "血型", Text, Hidden),
			spec("allergies", "过敏史", Text, Hidden),
			spec("medical_notes", "病史/常备药", Text, Hidden),
			spec("emergency_contact_name", "紧急联系人", Text, Hidden),
			spec("emergency_contact_phone", "紧急联系电话", Phone, PhoneMask),
			spec("emergency_relation", "关系", Text, Hidden),
		}},
		{"key_contact", []FieldSpec{
			spec("name", "姓名", Text, Hidden),
			spec("relation", "关系", Text, Hidden),
			spec("phone", "手机号", Phone, PhoneMask),
			spec("alt_phone", "备用电话", Phone, PhoneMask),
			spec("address", "常用地址", Text, Hidden),
			dateSpec("birthday", "生日 YYYY-MM-DD", L2, false),
			spec("note", "备注", Text, Hidden),
		}},
		{"custom", []FieldSpec{
			spec("category", "分类", Text, Hidden),
			spec("label_1", "字段名 1", Text, Hidden),
			spec("value_1", "字段值 1", Text, Hidden),
			spec("label_2", "字段名 2", Text, Hidden),
			spec("value_2", "字段值 2", Text, Hidden),
			spec("label_3", "字段名 3", Text, Hidden),
			spec("value_3", "字段值 3", Text, Hidden),
			spec("entries", "自定义字段", Text, Hidden),
		}},
	}
}

// BuiltinTemplates returns the complete catalog for record storage, the bundle and MCP.
func BuiltinTemplates() []Template {
	return append(RecordTemplates(),
		Template{"vehicle", []FieldSpec{
			spec("plate_number", "车牌号", Text, Hidden),
			spec("model", "车型", Text, Hidden),
			spec("vin", "车架号 VIN", Number, LastFour),
			spec("engine_number", "发动机号", Number, LastFour),
			spec("insurer", "保险公司", Text, Hidden),
			dateSpec("inspection_expiry", "年检到期日", L1, true),
			dateSpec("insurance_expiry", "保险到期日", L1, true),
			spec("note", "备注", Text, Hidden),
		}},
		Template{"insurance", []FieldSpec{
			spec("policy_type", "险种", Text, Hidden),
			spec("insurer", "保险公司", Text, Hidden),
			spec("insured_person", "被保人", Text, Hidden),
			spec("policy_number", "保单号", Number, LastFour),
			spec("claim_phone", "报案/客服电话", Phone, PhoneMask),
			dateSpec("effective_date", "生效日期", L1, false),
			dateSpec("expiry_date", "到期/续保日期", L1, true),
			spec("note", "备注", Text, Hidden),
		}},
		Template{"membership", []FieldSpec{
			spec("program", "平台/航司/酒店", Text, Hidden),
			spec("member_number", "会员号/卡号", Number, LastFour),
			spec("tier", "等级", Text, Hidden),
			spec("bound_phone", "绑定手机", Phone, PhoneMask),
			dateSpec("expiry_date", "有效期", L1, true),
			spec("note", "备注", Text, Hidden),
		}},
	)
}

var templates = BuiltinTemplates()

func lookupTemplate(id string, types map[string]CustomType) (Template, bool) {
	if ct, ok := types[id]; ok {
		return ct.Template(), true
	}
	for _, template := range templates {
		if template.ID == id {
			return template, true
		}
	}
	return Template{}, false
}
