package main

import (
	"fmt"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
	"github.com/nwverse/persona/sdk/go/wire"
)

type uiLang struct {
	zh bool
}

func langFor(locale string) uiLang {
	return uiLang{zh: strings.HasPrefix(strings.ToLower(locale), "zh")}
}

func (l uiLang) t(zh, en string) string {
	if l.zh {
		return zh
	}
	return en
}

func (l uiLang) appTitle() string {
	return l.t("个人档案", "Personal Profile")
}

func (l uiLang) templateName(id string) string {
	switch id {
	case "identity":
		return l.t("身份信息", "Identity")
	case "contact":
		return l.t("联系方式", "Contact")
	case "address":
		return l.t("收货地址", "Address")
	case "invoice":
		return l.t("发票抬头", "Invoice")
	case "bank_card":
		return l.t("银行卡", "Bank Card")
	case "document":
		return l.t("个人证件", "Document")
	case "vehicle":
		return l.t("车辆信息", "Vehicle")
	case "insurance":
		return l.t("保险保单", "Insurance Policy")
	case "membership":
		return l.t("会员与常旅客", "Membership & Loyalty")
	case "utility_account":
		return l.t("社保与户号", "Utility & IDs")
	case "emergency_health":
		return l.t("健康与应急", "Health & Emergency")
	case "key_contact":
		return l.t("家人与联系人", "Family & Contacts")
	case "custom":
		return l.t("自定义记录", "Custom Record")
	default:
		return id
	}
}

func (l uiLang) templatePickerName(id string) string {
	if id == "contact" {
		return l.t("补充联系方式", "Extra Contact")
	}
	return l.templateName(id)
}

func (l uiLang) templatePickerSubtitle(id string) string {
	switch id {
	case "address":
		return l.t("收件人、手机号、省市区、详址与邮编", "Recipient, phone, region, street & postal code")
	case "invoice":
		return l.t("公司抬头、税号、开户行与账号", "Company title, tax ID, bank & account")
	case "contact":
		return l.t("备用手机号、工作邮箱等", "Secondary phone numbers & email addresses")
	case "document":
		return l.t("身份证、护照、驾照及到期提醒", "ID card, passport, license & expiry alerts")
	case "bank_card":
		return l.t("储蓄卡、信用卡、开户支行与卡号", "Debit, credit cards & account numbers")
	case "vehicle":
		return l.t("车牌号、车架号与年检/保险提醒", "License plate, VIN, inspection & insurance alerts")
	case "insurance":
		return l.t("险种、保单号、报案电话与续保提醒", "Policy type, number, claims phone & renewal alerts")
	case "membership":
		return l.t("航司、酒店、商超会员号与有效期", "Airline, hotel, store member IDs & expiry")
	case "utility_account":
		return l.t("社保、公积金、水电燃气户号", "Social security, utilities & meter accounts")
	case "key_contact":
		return l.t("家人、房东、医生等常用联系人", "Family, landlord, doctor & key contacts")
	case "emergency_health":
		return l.t("血型、过敏史、病史与紧急联系人", "Blood type, allergies, medical notes & SOS")
	case "custom":
		return l.t("临时记一条零散资料，自由多行键值", "Quick free-form note with key-value lines")
	default:
		return ""
	}
}

func (l uiLang) templateShort(id string) string {
	switch id {
	case "identity":
		return l.t("身份", "Identity")
	case "contact":
		return l.t("联系", "Contact")
	case "address":
		return l.t("地址", "Address")
	case "invoice":
		return l.t("发票", "Invoice")
	case "bank_card":
		return l.t("银行卡", "Bank")
	case "document":
		return l.t("证件", "Docs")
	case "vehicle":
		return l.t("车辆", "Vehicle")
	case "insurance":
		return l.t("保单", "Insurance")
	case "membership":
		return l.t("会员", "Member")
	case "utility_account":
		return l.t("户号", "Utility")
	case "emergency_health":
		return l.t("健康", "Health")
	case "key_contact":
		return l.t("联系人", "People")
	case "custom":
		return l.t("自定义", "Custom")
	default:
		return id
	}
}

func (l uiLang) templateIcon(id string) string {
	switch id {
	case "identity":
		return wire.NavIconPerson
	case "contact":
		return wire.NavIconMail
	case "address":
		return wire.NavIconLocation
	case "invoice":
		return wire.NavIconDoc
	case "bank_card":
		return wire.NavIconBank
	case "document":
		return wire.NavIconFile
	case "vehicle":
		return wire.NavIconCar
	case "insurance":
		return wire.NavIconShield
	case "membership":
		return wire.NavIconStar
	case "utility_account":
		return wire.NavIconHome
	case "emergency_health":
		return wire.NavIconHeart
	case "key_contact":
		return wire.NavIconChat
	case "custom":
		return wire.NavIconTag
	default:
		return wire.NavIconFolder
	}
}

func customTypeNavIcon(icon string) string {
	switch icon {
	case "car":
		return wire.NavIconCar
	case "shield":
		return wire.NavIconShield
	case "home":
		return wire.NavIconHome
	case "book":
		return wire.NavIconDoc
	case "card":
		return wire.NavIconWallet
	case "star":
		return wire.NavIconStar
	case "heart":
		return wire.NavIconHeart
	case "bag":
		return wire.NavIconList
	case "tag":
		return wire.NavIconTag
	case "bolt":
		return wire.NavIconBolt
	case "cpu":
		return wire.NavIconSettings
	default:
		return wire.NavIconFolder
	}
}

func (l uiLang) templateTitlePlaceholder(id string) string {
	switch id {
	case "address":
		return l.t("例如：公司 / 家里，留空自动命名", "e.g. Work / Home — auto-named if blank")
	case "invoice":
		return l.t("例如：公司开票，留空自动命名", "e.g. Company Billing — auto-named if blank")
	case "contact":
		return l.t("例如：工作手机 / 备用邮箱，留空自动命名", "e.g. Work Phone — auto-named if blank")
	case "bank_card":
		return l.t("例如：工资卡 / 招行储蓄卡，留空自动命名", "e.g. Salary Card — auto-named if blank")
	case "document":
		return l.t("例如：本人护照 / 身份证，留空自动命名", "e.g. Passport / ID — auto-named if blank")
	case "vehicle":
		return l.t("例如：家用车，留空自动命名", "e.g. Family Car — auto-named if blank")
	case "insurance":
		return l.t("例如：车险 / 医疗险，留空自动命名", "e.g. Auto / Health Policy — auto-named if blank")
	case "membership":
		return l.t("例如：国航 / 万豪会员，留空自动命名", "e.g. Airline / Hotel Loyalty — auto-named if blank")
	case "utility_account":
		return l.t("例如：医保 / 家里电费户号，留空自动命名", "e.g. Power Meter — auto-named if blank")
	case "emergency_health":
		return l.t("例如：本人应急健康卡，留空自动命名", "e.g. Health & SOS — auto-named if blank")
	case "key_contact":
		return l.t("例如：家人 / 房东，留空自动命名", "e.g. Family / Landlord — auto-named if blank")
	case "custom":
		return l.t("例如：车牌与保险 / 航空常旅客，留空自动命名", "e.g. Vehicle / Frequent Flyer — auto-named if blank")
	default:
		return l.t("留空自动命名", "Auto-named if blank")
	}
}

func (l uiLang) fieldLabel(key, zhFallback string) string {
	switch key {
	case "issue_date":
		return l.t("签发日期", "Issue Date")
	case "expiry_date":
		return l.t("到期日期", "Expiry Date")
	case "birthday":
		return l.t("生日", "Birthday")
	case "display_name":
		return l.t("对外称呼", "Display Name")
	case "gender":
		return l.t("性别", "Gender")
	case "entries":
		return l.t("记录内容", "Entries")
	}
	if l.zh && zhFallback != "" {
		return zhFallback
	}
	switch key {
	case "name":
		return l.t("姓名", "Name")
	case "alias":
		return l.t("别名", "Alias")
	case "phone":
		return l.t("手机号", "Phone")
	case "purpose":
		return l.t("用途", "Purpose")
	case "email":
		return l.t("邮箱", "Email")
	case "recipient":
		return l.t("收件人", "Recipient")
	case "province":
		return l.t("省", "Province")
	case "city":
		return l.t("市", "City")
	case "district":
		return l.t("区", "District")
	case "detail":
		return l.t("详细地址", "Street & Unit")
	case "postal_code":
		return l.t("邮编", "Postal Code")
	case "address_type":
		return l.t("地址类型", "Address Type")
	case "title":
		return l.t("抬头", "Invoice Title")
	case "tax_id":
		return l.t("税号", "Tax ID")
	case "company_address":
		return l.t("单位地址", "Company Address")
	case "company_phone":
		return l.t("单位电话", "Company Phone")
	case "bank":
		return l.t("开户行", "Bank")
	case "bank_account":
		return l.t("银行账号", "Bank Account")
	case "account_alias":
		return l.t("账户别名/用途", "Account Alias / Use")
	case "branch":
		return l.t("开户支行", "Branch")
	case "card_type":
		return l.t("卡种", "Card Type")
	case "holder_name":
		return l.t("持卡人/持证人", "Holder Name")
	case "card_number":
		return l.t("卡号", "Card Number")
	case "doc_type":
		return l.t("证件类型", "Document Type")
	case "doc_number":
		return l.t("证件号", "Document Number")
	case "issuing_authority":
		return l.t("签发机关/国家", "Issuing Authority")
	case "service_type":
		return l.t("项目类型", "Service Type")
	case "provider":
		return l.t("机构/地区", "Provider / Region")
	case "account_number":
		return l.t("账号/户号", "Account / Meter ID")
	case "note":
		return l.t("备注", "Notes")
	case "blood_type":
		return l.t("血型", "Blood Type")
	case "allergies":
		return l.t("过敏史", "Allergies")
	case "medical_notes":
		return l.t("病史/常备药", "Medical Notes")
	case "emergency_contact_name":
		return l.t("紧急联系人", "Emergency Contact")
	case "emergency_contact_phone":
		return l.t("紧急联系电话", "Emergency Phone")
	case "emergency_relation":
		return l.t("关系", "Relationship")
	case "relation":
		return l.t("关系", "Relationship")
	case "alt_phone":
		return l.t("备用电话", "Alternate Phone")
	case "address":
		return l.t("常用地址", "Address")
	case "category":
		return l.t("分类（选填）", "Category (optional)")
	case "label_1":
		return l.t("字段名 1", "Field Label 1")
	case "value_1":
		return l.t("字段值 1", "Field Value 1")
	case "label_2":
		return l.t("字段名 2", "Field Label 2")
	case "value_2":
		return l.t("字段值 2", "Field Value 2")
	case "label_3":
		return l.t("字段名 3", "Field Label 3")
	case "value_3":
		return l.t("字段值 3", "Field Value 3")
	case "plate_number":
		return l.t("车牌号", "License Plate")
	case "model":
		return l.t("车型", "Model")
	case "vin":
		return l.t("车架号 VIN", "VIN")
	case "engine_number":
		return l.t("发动机号", "Engine Number")
	case "insurer":
		return l.t("保险公司", "Insurer")
	case "inspection_expiry":
		return l.t("年检到期日", "Inspection Expiry")
	case "insurance_expiry":
		return l.t("保险到期日", "Insurance Expiry")
	case "policy_type":
		return l.t("险种", "Policy Type")
	case "insured_person":
		return l.t("被保人", "Insured Person")
	case "policy_number":
		return l.t("保单号", "Policy Number")
	case "claim_phone":
		return l.t("报案/客服电话", "Claims / Customer Service")
	case "effective_date":
		return l.t("生效日期", "Effective Date")
	case "program":
		return l.t("平台/航司/酒店", "Program")
	case "member_number":
		return l.t("会员号/卡号", "Member Number")
	case "tier":
		return l.t("等级", "Tier")
	case "bound_phone":
		return l.t("绑定手机", "Linked Phone")
	default:
		if zhFallback != "" {
			return zhFallback
		}
		return key
	}
}

func (l uiLang) fieldLabelFor(templateID, key, fallback string) string {
	if strings.HasPrefix(templateID, "ct_") && fallback != "" {
		return fallback
	}
	if key == "expiry_date" && templateID == "insurance" {
		return l.t("到期/续保日期", "Expiry / Renewal Date")
	}
	if key == "expiry_date" && templateID == "membership" {
		return l.t("有效期", "Expiry Date")
	}
	return l.fieldLabel(key, fallback)
}

func (l uiLang) fieldPlaceholder(key string) string {
	switch key {
	case "issue_date", "expiry_date", "birthday", "inspection_expiry", "insurance_expiry", "effective_date":
		return "YYYY-MM-DD"
	case "plate_number":
		return l.t("例如：沪A·88888", "e.g. ABC-1234")
	case "policy_type":
		return l.t("例如：车险 / 重疾险 / 意外险", "e.g. Auto / Health / Life")
	case "program":
		return l.t("例如：国航 / 万豪 / 山姆", "e.g. Delta / Marriott / Costco")
	case "tier":
		return l.t("例如：金卡 / 白金卡", "e.g. Gold / Platinum")
	case "postal_code":
		return l.t("留空按城市自动补全", "Auto-filled from city if blank")
	case "address_type":
		return l.t("例如：公司 / 家里", "e.g. Work / Home")
	case "doc_type":
		return l.t("例如：护照 / 身份证 / 驾照", "e.g. Passport / ID Card / Driver License")
	case "card_type":
		return l.t("例如：借记卡 / 信用卡", "e.g. Debit / Credit")
	case "account_alias":
		return l.t("例如：工资卡 / 报销卡", "e.g. Payroll / Reimbursement")
	case "service_type":
		return l.t("例如：社保 / 公积金 / 电费 / 燃气", "e.g. Social Security / Electricity / Gas")
	case "blood_type":
		return l.t("例如：O 型 Rh+", "e.g. O+")
	case "allergies":
		return l.t("例如：青霉素过敏 / 无", "e.g. Penicillin / None")
	case "relation", "emergency_relation":
		return l.t("例如：配偶 / 父母 / 同事", "e.g. Spouse / Parent / Colleague")
	case "category":
		return l.t("例如：车辆 / 保险 / 会员", "e.g. Vehicle / Insurance / Membership")
	case "entries":
		return l.t(
			"每行一条「字段名：内容」，不限行数\n例如：\n车牌号：粤B·88888\n车险单号：INS-2026-001",
			"One \"Field: Value\" per line\ne.g.\nLicense Plate: ABC-1234\nPolicy ID: INS-2026-001",
		)
	default:
		return ""
	}
}

func (l uiLang) fieldDetail(spec vault.FieldSpec) string {
	if spec.ExpiryAlert || spec.Key == "expiry_date" {
		return l.t("填写后将在到期前 90 天自动提醒。", "Enables a 90-day reminder before expiry.")
	}
	return ""
}

func (l uiLang) genderLabel(g string) string {
	switch g {
	case "male":
		return l.t("男", "Male")
	case "female":
		return l.t("女", "Female")
	default:
		return l.t("未填写", "Not specified")
	}
}

func (l uiLang) subjectKindLabel(kind vault.SubjectKind) string {
	switch kind {
	case vault.Organization:
		return l.t("组织 / 公司", "Organization")
	default:
		return l.t("个人", "Person")
	}
}

// recipeLabel returns a compact label (always <= 12 runes so it fits wire.ComponentSegmented).
func (l uiLang) recipeLabel(id string) string {
	switch id {
	case "delivery_full":
		return l.t("全套收件", "Delivery")
	case "address_full":
		return l.t("省市区+详址", "Region+st")
	case "address_detail":
		return l.t("仅详址", "Street only")
	case "phone_only":
		return l.t("仅手机号", "Phone only")
	case "invoice_full":
		return l.t("全套开票", "Full invoice")
	case "invoice_tax_id":
		return l.t("仅税号", "Tax ID")
	case "bank_xfer", "bank_transfer":
		return l.t("银行转账", "Bank xfer")
	case "emerg_card", "emergency_card":
		return l.t("紧急联络", "Emergency")
	case "contact_card":
		return l.t("联系人名片", "Contact card")
	case recipeAll:
		return l.t("全部字段", "All fields")
	case recipeCustom:
		return l.t("自选字段", "Custom")
	default:
		return id
	}
}

func (l uiLang) sensitivityTone(level vault.Sensitivity) string {
	switch level {
	case vault.L1:
		return wire.TonePositive
	case vault.L3:
		return wire.ToneDanger
	default:
		return wire.ToneCaution
	}
}

// sensitivityName returns a human-friendly description for the dedicated Sensitivity sub-view.
func (l uiLang) sensitivityName(level vault.Sensitivity) string {
	switch level {
	case vault.L1:
		return l.t("对话直出", "Direct in chat")
	case vault.L2:
		return l.t("摘要与按次授权（推荐）", "Summary & ask (recommended)")
	case vault.L3:
		return l.t("仅本机可见", "Local only")
	default:
		return l.t("跟随默认", "Default")
	}
}

func (l uiLang) sensitivityShort(level vault.Sensitivity) string {
	switch level {
	case vault.L1:
		return l.t("对话直出", "Direct")
	case vault.L2:
		return l.t("摘要/按次", "Summary")
	case vault.L3:
		return l.t("仅本机", "Local only")
	default:
		return l.t("默认", "Default")
	}
}

func (l uiLang) sensitivityBadge(level vault.Sensitivity, overridden bool) wire.Badge {
	text := l.sensitivityShort(level)
	if overridden {
		text += l.t(" · 已调整", " · Custom")
	}
	return wire.Badge{
		Text: text,
		Tone: l.sensitivityTone(level),
	}
}

func (l uiLang) confirmChatDisclosure(targetName string) string {
	return l.t(
		fmt.Sprintf("设为「对话直出」后，助手可在对话中直接读取并展示原文，原文将进入模型上下文与聊天历史。确认将「%s」调整为对话直出吗？", targetName),
		fmt.Sprintf("Allowing direct chat access lets the assistant read and display plaintext in chat, entering model context and chat history. Confirm enabling direct chat access for %q?", targetName),
	)
}
