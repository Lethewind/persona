// Package outboundscan detects high-confidence credentials and sensitive identifiers in outbound text.
//
//persona:layer library
package outboundscan

import (
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// High-confidence credential patterns shared by outbound screening and knowledge-base write guards.
// Each detector returns a stable category name without echoing matched secret text, and excludes obvious placeholders.
var (
	privateKeyPattern = lazyre.New(`(?i)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
	apiTokenPattern   = lazyre.New(`\b(?:` + strings.Join([]string{
		`(?i:sk-(?:proj-|live-|ant-|svcacct-)?[A-Za-z0-9_-]{16,})`,
		`(?i:(?:rk|sk)_(?:live|test)_[A-Za-z0-9]{16,})`,
		`gh[pousr]_[A-Za-z0-9]{20,}`,
		`github_pat_[A-Za-z0-9_]{20,}`,
		`A(?:KIA|SIA)[0-9A-Z]{16}`,
		`AIza[0-9A-Za-z_-]{35,}`,
		`xox[baprs]-[A-Za-z0-9-]{10,}`,
		`xapp-\d-[A-Za-z0-9-]{10,}`,
		`glpat-[A-Za-z0-9_-]{20,}`,
		`npm_[A-Za-z0-9]{30,}`,
		`hf_[A-Za-z0-9]{20,}`,
		`pypi-[A-Za-z0-9_-]{20,}`,
	}, "|") + `)\b`)
	credentialAssignmentPattern = lazyre.New(`(?i)(?:["'\x60]|\b)(?:` + strings.Join([]string{
		`password`, `passwd`, `passcode`,
		`secret[_ -]?key`, `private[_ -]?key`, `encryption[_ -]?key`, `master[_ -]?key`,
		`api[_ -]?key`, `api[_ -]?token`, `api[_ -]?secret`,
		`access[_ -]?key`, `access[_ -]?token`, `refresh[_ -]?token`,
		`auth[_ -]?token`, `bearer[_ -]?token`,
		`client[_ -]?secret`, `app[_ -]?secret`, `webhook[_ -]?secret`, `signing[_ -]?secret`,
		`db[_ -]?password`, `database[_ -]?password`,
	}, "|") + `)["'\x60]?\s*[:=]\s*["'\x60]?([^\s"',;\)\]]{6,})`)
	authHeaderCredentialPattern = lazyre.New(`(?i)(?:["'\x60]|\b)authorization["'\x60]?\s*[:=]\s*["'\x60]?(?:bearer|basic)\s+([^\s"',;\)\]]{8,})`)
	envVarRefPattern            = lazyre.New(`^\$[A-Z_][A-Z0-9_]*$`)
)

var placeholderSecretExact = map[string]bool{
	"changeme": true, "change_me": true, "placeholder": true, "example": true, "sample": true,
	"dummy": true, "fake": true, "redacted": true, "masked": true, "hidden": true,
	"secret": true, "password": true, "passwd": true, "passcode": true, "token": true,
	"apikey": true, "api_key": true, "none": true, "null": true, "empty": true,
	"unset": true, "todo": true, "tbd": true, "replace_me": true, "insert_here": true,
	"your_key": true, "your_api_key": true, "your_token": true, "your_secret": true, "your_password": true,
	"my_secret": true, "my_api_key": true, "my_token": true, "my_password": true,
}

var placeholderSecretPrefixes = []string{
	"your_", "example_", "placeholder_", "dummy_", "fake_", "redacted_", "replace_", "insert_", "changeme_",
}

func isPlaceholderSecret(raw string) bool {
	v := strings.TrimSpace(strings.Trim(raw, "\"'`.,;"))
	if v == "" {
		return true
	}
	if strings.HasPrefix(v, "<") && strings.HasSuffix(v, ">") ||
		strings.HasPrefix(v, "${") && strings.HasSuffix(v, "}") ||
		strings.HasPrefix(v, "{{") && strings.HasSuffix(v, "}}") ||
		strings.HasPrefix(v, "%") && strings.HasSuffix(v, "%") ||
		envVarRefPattern.MatchString(v) {
		return true
	}
	v = strings.TrimRight(v, "}")
	if len(v) < 6 {
		return true
	}
	if strings.Contains(v, "***") || strings.Contains(v, "...") || strings.Contains(v, "•••") {
		return true
	}
	// Strip known vendor prefix before checking repeated-char masks (for example all-x placeholders).
	body := v
	for _, pfx := range []string{"sk-proj-", "sk-live-", "sk-ant-", "sk-svcacct-", "sk-", "rk_live_", "rk_test_", "sk_live_", "sk_test_", "github_pat_", "glpat-", "npm_", "hf_", "pypi-"} {
		if len(v) > len(pfx) && strings.EqualFold(v[:len(pfx)], pfx) {
			body = v[len(pfx):]
			break
		}
	}
	if allSameFoldByte(body) {
		return true
	}
	norm := strings.ToLower(strings.ReplaceAll(body, "-", "_"))
	if placeholderSecretExact[norm] {
		return true
	}
	for _, pfx := range placeholderSecretPrefixes {
		if strings.HasPrefix(norm, pfx) {
			return true
		}
	}
	return false
}

func allSameFoldByte(s string) bool {
	if len(s) == 0 {
		return true
	}
	first := strings.ToLower(s[:1])[0]
	for i := 1; i < len(s); i++ {
		if strings.ToLower(s[i : i+1])[0] != first {
			return false
		}
	}
	return true
}

func hasNonPlaceholderToken(text string) bool {
	for _, m := range apiTokenPattern.FindAllString(text, -1) {
		if !isPlaceholderSecret(m) {
			return true
		}
	}
	return false
}

func hasNonPlaceholderAssignment(text string) bool {
	for _, re := range []*lazyre.Regexp{credentialAssignmentPattern, authHeaderCredentialPattern} {
		for _, sub := range re.FindAllStringSubmatch(text, -1) {
			if len(sub) > 1 && !isPlaceholderSecret(sub[1]) {
				return true
			}
		}
	}
	return false
}

// CredentialKinds returns the distinct high-confidence credential kinds matched in text, in deterministic order.
// It never echoes the matched secret text.
func CredentialKinds(text string) []string {
	var kinds []string
	if privateKeyPattern.MatchString(text) {
		kinds = append(kinds, "private_key")
	}
	if hasNonPlaceholderToken(text) {
		kinds = append(kinds, "api_token")
	}
	if hasNonPlaceholderAssignment(text) {
		kinds = append(kinds, "credential_assignment")
	}
	return kinds
}

// HasCredential reports whether text carries a high-confidence plaintext private key, API token, or credential assignment.
func HasCredential(text string) bool {
	return len(CredentialKinds(text)) > 0
}

// High-confidence privacy signals (credentials are checked via HasCredential; long 13-19 digit candidates are
// validated separately by hasLongNumericPIISignal so plain Snowflake/platform/chat/task IDs do not false-positive).
var outboundPrivacySignals = lazyre.New("(?i)" + strings.Join([]string{
	// Common mobile / phone numbers and US SSNs.
	`\b1[3-9](?:[ .-]?[0-9]){9}\b`,
	`\+\d(?:[ .-]?(?:\d|\(\d{2,4}\))){7,14}\b`,
	`(?:\(\d{3}\)|\b\d{3})[ .-]?\d{3}[ .-]?\d{4}\b`,
	`\b\d{3}-\d{2}-\d{4}\b`,
	// Fields that identify a particular document, account or medical record.
	`\b(?:medical records?|patient records?|medical diagnosis|lab results?|prescription|passport number|national id number|social security number|bank account number|routing number)\b`,
	`\biban\b(?:\s*[:#]?\s*\r?\n\s*|[^\n]{0,16})[a-z]{2}\d{2}(?:[ -]?[a-z0-9]){11,30}\b`,
	`病历|病歷|诊断书|診斷書|检验报告|檢驗報告|处方|處方|身份证号|身份證號|护照号码|護照號碼|银行卡号|銀行卡號|マイナンバー|診療記録|処方箋`, // i18n-ignore: matches words in an outgoing message
	// Transfer terms must be accompanied by an amount-like value.
	`(?:转账|轉帳|汇款|匯款|振込|wire transfer|bank transfer|remittance)[^\n]{0,24}[0-9一二三四五六七八九十百千万萬]`, // i18n-ignore: matches words in an outgoing message
	`[0-9一二三四五六七八九十百千万萬][^\n]{0,24}(?:转账|轉帳|汇款|匯款|振込|wire transfer|bank transfer|remittance)`, // i18n-ignore: matches words in an outgoing message
}, "|"))

// Candidate 13-19 digit numbers and 18-character Resident IDs ending in X/x (optionally grouped with spaces, dots or hyphens).
// Restrict branch 1 to trailing X/x so RE2 leftmost-first matching does not truncate 19-digit numbers at 18 digits.
var outboundLongDigitCandidate = lazyre.New(`(?i)\b[0-9](?:[ .-]?[0-9]){16}[ .-]?x\b|\b[0-9](?:[ .-]?[0-9]){12,18}\b`)

// Candidate uppercase canonical IBANs (ISO 13616) validated by country length and Mod-97-10 checksum.
var outboundIBANCandidate = lazyre.New(`\b[A-Z]{2}\d{2}(?:[ -]?[A-Z0-9]){11,30}\b`)

// Contextual financial, identity, or credential keywords around a 13-19 digit candidate.
// Avoid bare engineering words like "card", "token", or "account" that frequently appear alongside platform IDs.
var outboundNumericPIIContext = lazyre.New("(?i)" + strings.Join([]string{
	`\b(?:(?:credit|debit|bank|payment|atm)\s+card|(?:card|account|routing)\s*(?:number|num|no)|acct|visa|mastercard|unionpay|amex|discover|jcb|cvv|cvc|iban|swift|(?:bank|checking|savings?|wire|settlement|beneficiary)\s+account|account\s+holder|ssn|social\s+security|passport|national\s+id|resident\s+id|id\s+card|tax\s+id|passcode|password|secret\s+key|private\s+key|access\s+key|api[\s_-]?key|credential)\b`,
	`\b(?:card|account|routing)\s*#`,
	`银行卡|銀行卡|信用卡|借记卡|借記卡|储蓄卡|儲蓄卡|卡号|卡號|银行账|銀行帳|银行帐|銀行賬|开户行|開戶行|收款账|收款帳|收款帐|收款賬|对公账|對公帳|对公帐|對公賬|身份证|身份證|证件号|證件號|护照|護照|社保卡|医保卡|醫保卡|公积金|公積金|密码|密碼|口令|密钥|密鑰|凭证|憑證|クレジットカード|口座番号|暗証番号|パスワード`, // i18n-ignore: matches words in an outgoing message
}, "|"))

func HasSignal(normalized string) bool {
	if HasCredential(normalized) || outboundPrivacySignals.MatchString(normalized) {
		return true
	}
	if hasValidIBAN(normalized) {
		return true
	}
	return hasLongNumericPIISignal(normalized)
}

// HasHardCredentialOrID reports whether normalized carries a verifiable credential,
// Luhn-valid payment card, valid 18-digit Resident ID, or valid IBAN that must still
// fail closed even when the screening model is slow or unreachable.
func HasHardCredentialOrID(normalized string) bool {
	return HasCredential(normalized) || hasValidIBAN(normalized) || hasLongNumericPIISignal(normalized)
}

func hasLongNumericPIISignal(normalized string) bool {
	for _, span := range outboundLongDigitCandidate.FindAllStringIndex(normalized, -1) {
		compact := compactNumericCandidate(normalized[span[0]:span[1]])
		if isValidPaymentCard(compact) || isValidResidentID(compact) || hasNumericPIIContext(normalized, span[0], span[1]) {
			return true
		}
	}
	return false
}

func hasValidIBAN(normalized string) bool {
	for _, raw := range outboundIBANCandidate.FindAllString(normalized, -1) {
		if isValidIBAN(raw) {
			return true
		}
	}
	return false
}

var ibanCountryLengths = map[string]int{
	"AD": 24, "AE": 23, "AL": 28, "AT": 20, "AZ": 28, "BA": 20, "BE": 16, "BG": 22,
	"BH": 22, "BR": 29, "BY": 28, "CH": 21, "CR": 22, "CY": 28, "CZ": 24, "DE": 22,
	"DK": 18, "DO": 28, "EE": 20, "EG": 29, "ES": 24, "FI": 18, "FO": 18, "FR": 27,
	"GB": 22, "GE": 22, "GI": 23, "GL": 18, "GR": 27, "GT": 28, "HR": 21, "HU": 28,
	"IE": 22, "IL": 23, "IQ": 23, "IS": 26, "IT": 27, "JO": 30, "KW": 30, "KZ": 20,
	"LB": 28, "LC": 32, "LI": 21, "LT": 20, "LU": 20, "LV": 21, "MC": 27, "MD": 24,
	"ME": 22, "MK": 19, "MR": 27, "MT": 31, "MU": 30, "NL": 18, "NO": 15, "OM": 23,
	"PK": 24, "PL": 28, "PS": 29, "PT": 25, "QA": 29, "RO": 24, "RS": 22, "SA": 24,
	"SC": 31, "SD": 18, "SE": 24, "SI": 19, "SK": 24, "SM": 27, "ST": 25, "SV": 28,
	"TL": 23, "TN": 24, "TR": 26, "UA": 29, "VA": 22, "VG": 24, "XK": 20,
}

func isValidIBAN(raw string) bool {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c == ' ' || c == '-':
			continue
		case c >= '0' && c <= '9' || c >= 'A' && c <= 'Z':
			b.WriteByte(c)
		default:
			return false
		}
	}
	compact := b.String()
	if len(compact) < 15 || len(compact) > 34 {
		return false
	}
	wantLen, ok := ibanCountryLengths[compact[:2]]
	if !ok || len(compact) != wantLen {
		return false
	}
	if compact[2] < '0' || compact[2] > '9' || compact[3] < '0' || compact[3] > '9' {
		return false
	}
	rearranged := compact[4:] + compact[:4]
	rem := 0
	for i := 0; i < len(rearranged); i++ {
		c := rearranged[i]
		if c >= '0' && c <= '9' {
			rem = (rem*10 + int(c-'0')) % 97
		} else {
			v := int(c-'A') + 10
			rem = (rem*100 + v) % 97
		}
	}
	return rem == 1
}

func compactNumericCandidate(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c >= '0' && c <= '9' || c == 'X' || c == 'x' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func hasNumericPIIContext(text string, start, end int) bool {
	left := start
	sawNL, onlyHSpace := false, false
	for runes := 0; left > 0 && runes < 80; runes++ {
		r, size := utf8.DecodeLastRuneInString(text[:left])
		if r == '\n' {
			if sawNL && onlyHSpace {
				break
			}
			sawNL, onlyHSpace = true, true
		} else if r != ' ' && r != '\t' && r != '\r' {
			sawNL, onlyHSpace = false, false
		}
		left -= size
	}
	right := end
	sawNL, onlyHSpace = false, false
	for runes := 0; right < len(text) && runes < 32; runes++ {
		r, size := utf8.DecodeRuneInString(text[right:])
		if r == '\n' {
			if sawNL && onlyHSpace {
				break
			}
			sawNL, onlyHSpace = true, true
		} else if r != ' ' && r != '\t' && r != '\r' {
			sawNL, onlyHSpace = false, false
		}
		right += size
	}
	return outboundNumericPIIContext.MatchString(text[left:start] + " " + text[end:right])
}

func luhnValid(digits string) bool {
	if len(digits) < 13 || len(digits) > 19 {
		return false
	}
	sum := 0
	double := false
	for i := len(digits) - 1; i >= 0; i-- {
		c := digits[i]
		if c < '0' || c > '9' {
			return false
		}
		d := int(c - '0')
		if double {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return sum%10 == 0
}

// isValidPaymentCard checks recognized payment network IIN prefixes + lengths and the Luhn checksum.
func isValidPaymentCard(digits string) bool {
	n := len(digits)
	if n < 13 || n > 19 {
		return false
	}
	for i := 0; i < n; i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return false
		}
	}
	p2, _ := strconv.Atoi(digits[:2])
	p3, _ := strconv.Atoi(digits[:3])
	p4, _ := strconv.Atoi(digits[:4])
	recognized := false
	switch {
	case digits[0] == '4' && (n == 13 || n == 16 || n == 19):
		recognized = true // Visa
	case n == 16 && ((p2 >= 51 && p2 <= 55) || (p4 >= 2221 && p4 <= 2720)):
		recognized = true // Mastercard
	case p2 == 62 && n >= 16 && n <= 19:
		recognized = true // UnionPay
	case n == 15 && (p2 == 34 || p2 == 37):
		recognized = true // American Express
	case n >= 16 && n <= 19 && (p4 == 6011 || (p3 >= 644 && p3 <= 649) || p2 == 65):
		recognized = true // Discover
	case n >= 16 && n <= 19 && p4 >= 3528 && p4 <= 3589:
		recognized = true // JCB
	case n >= 14 && n <= 16 && ((p3 >= 300 && p3 <= 305) || p4 == 3095 || p2 == 36 || p2 == 38 || p2 == 39):
		recognized = true // Diners Club
	}
	return recognized && luhnValid(digits)
}

var residentIDProvinceCodes = map[int]bool{
	11: true, 12: true, 13: true, 14: true, 15: true,
	21: true, 22: true, 23: true,
	31: true, 32: true, 33: true, 34: true, 35: true, 36: true, 37: true,
	41: true, 42: true, 43: true, 44: true, 45: true, 46: true,
	50: true, 51: true, 52: true, 53: true, 54: true,
	61: true, 62: true, 63: true, 64: true, 65: true,
	71: true, 81: true, 82: true, 83: true,
}

var residentIDWeights = [17]int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2}

const residentIDCheckChars = "10X98765432"

// isValidResidentID validates an 18-character Resident ID: valid 6-digit region prefix,
// calendar-valid YYYYMMDD birth date, and ISO 7064:1983 MOD 11-2 checksum digit.
func isValidResidentID(s string) bool {
	if len(s) != 18 {
		return false
	}
	for i := 0; i < 17; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	last := s[17]
	if last == 'x' {
		last = 'X'
	}
	if (last < '0' || last > '9') && last != 'X' {
		return false
	}
	prov, _ := strconv.Atoi(s[:2])
	if !residentIDProvinceCodes[prov] || s[2:6] == "0000" {
		return false
	}
	year, _ := strconv.Atoi(s[6:10])
	month, _ := strconv.Atoi(s[10:12])
	day, _ := strconv.Atoi(s[12:14])
	if year < 1900 || year > 2099 || month < 1 || month > 12 || day < 1 || day > 31 {
		return false
	}
	born := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	if born.Year() != year || int(born.Month()) != month || born.Day() != day {
		return false
	}
	sum := 0
	for i := 0; i < 17; i++ {
		sum += int(s[i]-'0') * residentIDWeights[i]
	}
	return last == residentIDCheckChars[sum%11]
}
