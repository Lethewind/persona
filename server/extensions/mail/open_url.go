package mail

import (
	"net/url"
	"strings"
)

// AccountWebURL returns the provider's webmail URL for a mail account when known,
// or an empty string for unknown custom IMAP servers.
func AccountWebURL(a *MailAccount) string {
	if a == nil {
		return ""
	}
	email := strings.ToLower(strings.TrimSpace(a.Email))
	host := strings.ToLower(strings.TrimSpace(a.IMAPHost))
	domain := emailDomain(email)

	if isGmailWebmail(a, domain) {
		if email != "" {
			return "https://mail.google.com/mail/u/?authuser=" + url.QueryEscape(email)
		}
		return "https://mail.google.com/mail/"
	}

	if a.Provider == ProviderFeishu || host == "imap.feishu.cn" || host == "imap.larkoffice.com" {
		if strings.Contains(host, "feishu.cn") {
			return "https://mail.feishu.cn"
		}
		return "https://mail.larkoffice.com"
	}

	if a.Provider == ProviderOutlook || isOutlookHost(host) || isPersonalOutlookDomain(domain) {
		if isPersonalOutlookDomain(domain) || host == "imap-mail.outlook.com" {
			return "https://outlook.live.com/mail/"
		}
		return "https://outlook.office.com/mail/"
	}

	switch {
	case host == "imap.exmail.qq.com":
		return "https://exmail.qq.com"
	case host == "imap.qq.com" || domain == "qq.com" || domain == "foxmail.com" || domain == "vip.qq.com":
		return "https://mail.qq.com"
	case host == "imap.mail.me.com" || domain == "icloud.com" || domain == "me.com" || domain == "mac.com":
		return "https://www.icloud.com/mail/"
	case host == "imap.163.com" || domain == "163.com":
		return "https://mail.163.com"
	case host == "imap.126.com" || domain == "126.com":
		return "https://mail.126.com"
	case host == "imap.yeah.net" || domain == "yeah.net":
		return "https://mail.yeah.net"
	case host == "imap.vip.163.com" || domain == "vip.163.com":
		return "https://vip.163.com"
	case host == "imap.vip.126.com" || domain == "vip.126.com":
		return "https://vip.126.com"
	case host == "imap.188.com" || domain == "188.com":
		return "https://www.188.com"
	case host == "imap.mail.yahoo.co.jp" || domain == "yahoo.co.jp":
		return "https://mail.yahoo.co.jp/"
	case host == "imap.mail.yahoo.com" || domain == "yahoo.com":
		return "https://mail.yahoo.com/"
	case host == "imap.fastmail.com" || domain == "fastmail.com" || domain == "fastmail.fm":
		return "https://app.fastmail.com/"
	case host == "imap.zoho.com" || host == "imappro.zoho.com" || domain == "zoho.com":
		return "https://mail.zoho.com/"
	case host == "imap.zoho.com.cn" || host == "imappro.zoho.com.cn" || domain == "zoho.com.cn":
		return "https://mail.zoho.com.cn/"
	case host == "imap.yandex.com" || host == "imap.yandex.ru" || domain == "yandex.com" || domain == "yandex.ru":
		return "https://mail.yandex.com/"
	default:
		return ""
	}
}

// MessageOpenURL returns a browser URL that opens the message directly when the
// provider supports Message-ID web deep links (such as Gmail), or falls back to
// the account's webmail URL when known.
func MessageOpenURL(a *MailAccount, messageID MailMessageID) string {
	if a == nil {
		return ""
	}
	base := AccountWebURL(a)
	if base == "" {
		return ""
	}
	email := strings.ToLower(strings.TrimSpace(a.Email))
	domain := emailDomain(email)
	if isGmailWebmail(a, domain) {
		if bare := bareMessageID(messageID.String()); bare != "" {
			// Gmail decodes '+' as a space in #search fragments, so percent-encode '+' as %2B and spaces as %20.
			query := strings.ReplaceAll(url.QueryEscape("rfc822msgid:"+bare), "+", "%20")
			return base + "#search/" + query
		}
	}
	return base
}

func isGmailWebmail(a *MailAccount, domain string) bool {
	return isGmailAccount(a) || domain == "gmail.com" || domain == "googlemail.com"
}

func isOutlookHost(imapHost string) bool {
	return imapHost == "outlook.office365.com" || imapHost == "imap-mail.outlook.com"
}

func isPersonalOutlookDomain(domain string) bool {
	return domain == "outlook.com" || domain == "hotmail.com" || domain == "live.com" || domain == "msn.com"
}

func emailDomain(email string) string {
	at := strings.LastIndex(email, "@")
	if at < 0 || at+1 >= len(email) {
		return ""
	}
	return email[at+1:]
}

func bareMessageID(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">") && len(s) >= 2 {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if s == "" {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return s
}
