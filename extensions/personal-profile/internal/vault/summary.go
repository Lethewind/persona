package vault

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var compoundSurnames = strings.Fields("欧阳 司马 上官 诸葛 司徒 司空 皇甫 慕容 宇文 长孙 夏侯 令狐 东方 独孤 南宫 万俟 闻人 赫连 澹台 公羊 宗政 濮阳 淳于 单于 太叔 申屠 公孙 仲孙 轩辕 钟离 尉迟 公冶 拓跋 百里 呼延 端木 西门 东郭 南门 羊舌 微生")

func (record Record) visibleValue(key string, limit Sensitivity) string {
	if record.effective(FieldSpec{Key: key, DefaultSensitivity: defaultSensitivity(key)}) > limit {
		return ""
	}
	return record.Fields[key]
}

func (record Record) publicName(name string) string {
	if display := cmp.Or(record.visibleValue("display_name", L1), record.visibleValue("alias", L1)); display != "" {
		return display
	}
	name = strings.TrimSpace(name)
	initial, _ := utf8.DecodeRuneInString(name)
	if unicode.Is(unicode.Latin, initial) {
		if tokens := strings.Fields(name); len(tokens) > 1 {
			return tokens[0]
		}
		return string(initial) + "*"
	}
	if !unicode.Is(unicode.Han, initial) {
		return "****"
	}
	runes := []rune(name)
	surname := string(initial)
	if len(runes) > 2 && slices.Contains(compoundSurnames, string(runes[:2])) {
		surname = string(runes[:2])
	}
	switch record.visibleValue("gender", L2) {
	case "male":
		return surname + "先生"
	case "female":
		return surname + "女士"
	default:
		return surname + "*"
	}
}

var (
	emailAddress = regexp.MustCompile(`^[^@\s]+@[\p{L}0-9.-]+$`)
	postalCode   = regexp.MustCompile(`^[0-9]{6}$`)
)

func maskEmail(value string) string {
	if !emailAddress.MatchString(value) {
		return "****"
	}
	initial, _ := utf8.DecodeRuneInString(value)
	return string(initial) + "***" + value[strings.IndexByte(value, '@'):]
}

func (record Record) publicPostalCode(value string) string {
	if code := LookupCityPostalCode(record.visibleValue("province", L2), record.visibleValue("city", L2)); code != "" {
		return code
	}
	if postalCode.MatchString(value) {
		return value[:3] + "***"
	}
	return "****"
}

func regionSummary(province, city, maskedPostal string) string {
	location := province + city
	if directCity(province) {
		location = province
	}
	code := cmp.Or(LookupCityPostalCode(province, city), maskedPostal, "****")
	if location == "" {
		return "邮编：" + code
	}
	return "地区：" + location + " 邮编：" + code
}

func maskedSummary(fields []field) string {
	var province, city, maskedPostal string
	var hasName bool
	for _, item := range fields {
		if item.level == L3 {
			continue
		}
		switch item.spec.Semantic {
		case "name":
			hasName = true
		case "province":
			province = item.value
		case "city":
			city = item.value
		case "postal_code":
			maskedPostal = item.publicValue
		}
	}
	parts := make([]string, 0, len(fields))
	hasRegion := province != "" || city != "" || maskedPostal != ""
	for _, item := range fields {
		if item.level == L3 {
			parts = append(parts, item.spec.Label+"："+item.masked())
			continue
		}
		key := item.spec.Semantic
		value := item.masked()
		switch key {
		case "name":
			value = cmp.Or(item.publicValue, value)
		case "gender", "display_name", "alias":
			if hasName {
				continue
			}
			if item.level == L1 && key != "gender" {
				value = item.value
			}
		case "province", "city", "district", "detail", "postal_code":
			if hasRegion {
				continue
			}
		case "custom":
			if item.level == L1 && item.spec.Type == Text {
				value = item.value
			}
		case "issuing_authority":
			value = item.value
		case "doc_type", "card_type", "bank", "address_type", "purpose", "service_type", "provider", "relation",
			"model", "insurer", "policy_type", "program", "tier", "expiry_date", "inspection_expiry", "insurance_expiry", "effective_date":
			if item.level == L1 {
				value = item.value
			}
		}
		parts = append(parts, item.spec.Label+"："+value)
	}
	if hasRegion {
		parts = append(parts, regionSummary(province, city, maskedPostal))
	}
	return strings.Join(parts, " ")
}
