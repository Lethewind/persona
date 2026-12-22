package vault

import "cmp"

func genericTemplateTitle(templateID string) string {
	switch templateID {
	case "identity":
		return "身份信息"
	case "contact":
		return "联系方式"
	case "address":
		return "地址"
	case "invoice":
		return "发票抬头"
	case "bank_card":
		return "银行卡"
	case "document":
		return "证件"
	case "vehicle":
		return "车辆信息"
	case "insurance":
		return "保险保单"
	case "membership":
		return "会员与常旅客"
	case "utility_account":
		return "生活缴费"
	case "key_contact":
		return "重要联系人"
	case "emergency_health":
		return "紧急健康"
	case "custom":
		return "自定义"
	default:
		return ""
	}
}

func (record Record) ownerTitle(types map[string]CustomType, reveal bool) string {
	if record.AutoTitle {
		return record.derivedTitle(types, !reveal)
	}
	if !reveal && record.Title == genericTemplateTitle(record.TemplateID) {
		return record.derivedTitle(types, true)
	}
	return record.Title
}

func (record Record) derivedTitle(types map[string]CustomType, masked bool) string {
	if ct, ok := types[record.TemplateID]; ok {
		for _, spec := range ct.Template().Fields {
			if spec.Widget != WidgetText && spec.Widget != WidgetSelect {
				continue
			}
			if v := record.Fields[spec.Key]; v != "" && (!masked || record.effective(spec) == L1) {
				return v
			}
		}
		return ct.Name
	}
	values := record.Fields
	if masked {
		values = make(map[string]string)
		template, _ := lookupTemplate(record.TemplateID, types)
		for _, spec := range template.Fields {
			if record.effective(spec) == L1 || spec.Mask != Hidden {
				values[spec.Key] = record.Fields[spec.Key]
			}
		}
	}
	switch record.TemplateID {
	case "identity":
		return cmp.Or(values["name"], values["display_name"], values["alias"], "身份信息")
	case "contact":
		return cmp.Or(values["purpose"], maskedNumber(values["phone"], PhoneMask), "联系方式")
	case "address":
		street := []rune(values["district"] + values["detail"])
		return cmp.Or(values["address_type"], string(street[:min(len(street), 16)]), values["city"], "地址")
	case "invoice":
		return cmp.Or(values["title"], "发票抬头")
	case "bank_card":
		detail := cmp.Or(values["account_alias"], values["card_type"])
		if values["bank"] != "" && detail != "" && values["bank"] != detail {
			return values["bank"] + " · " + detail
		}
		return cmp.Or(values["bank"], detail, maskedNumber(values["card_number"], LastFour), "银行卡")
	case "document":
		return cmp.Or(values["doc_type"], "证件")
	case "vehicle":
		return pairedTitle(values["plate_number"], values["model"], "车辆信息")
	case "insurance":
		return pairedTitle(values["insurer"], values["policy_type"], "保险保单")
	case "membership":
		return pairedTitle(values["program"], values["tier"], "会员与常旅客")
	case "utility_account":
		return pairedTitle(values["service_type"], values["provider"], "生活缴费")
	case "key_contact":
		return cmp.Or(values["name"], values["relation"], "重要联系人")
	case "emergency_health":
		return "紧急健康"
	case "custom":
		if values["category"] != "" {
			return values["category"]
		}
		if entries, _ := parseEntries(values["entries"]); len(entries) > 0 {
			return entries[0].key
		}
		return cmp.Or(values["label_1"], values["label_2"], values["label_3"], "自定义")
	}
	return ""
}

func pairedTitle(first, second, fallback string) string {
	if first != "" && second != "" {
		return first + " · " + second
	}
	return cmp.Or(first, second, fallback)
}

func maskedNumber(value string, mask Mask) string {
	if value == "" {
		return ""
	}
	return field{spec: FieldSpec{Mask: mask}, value: value}.masked()
}
