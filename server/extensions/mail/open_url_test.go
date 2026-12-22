package mail

import (
	"testing"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

func TestAccountWebURL(t *testing.T) {
	cases := []struct {
		name string
		acct *MailAccount
		want string
	}{
		{"nil", nil, ""},
		{"gmail oauth", &MailAccount{Provider: ProviderGmail, Email: "me@example.com", IMAPHost: "imap.gmail.com"}, "https://mail.google.com/mail/u/?authuser=me%40example.com"},
		{"gmail workspace custom domain", &MailAccount{Provider: ProviderGmail, Email: "user@company.example", IMAPHost: "imap.gmail.com"}, "https://mail.google.com/mail/u/?authuser=user%40company.example"},
		{"gmail by domain only", &MailAccount{Provider: ProviderIMAP, Email: "Me@Gmail.com", IMAPHost: "imap.gmail.com"}, "https://mail.google.com/mail/u/?authuser=me%40gmail.com"},
		{"gmail empty email", &MailAccount{Provider: ProviderGmail}, "https://mail.google.com/mail/"},
		{"qq personal", &MailAccount{Provider: ProviderIMAP, Email: "user@qq.com", IMAPHost: "imap.qq.com"}, "https://mail.qq.com"},
		{"foxmail", &MailAccount{Provider: ProviderIMAP, Email: "user@foxmail.com", IMAPHost: "imap.qq.com"}, "https://mail.qq.com"},
		{"qq exmail", &MailAccount{Provider: ProviderIMAP, Email: "user@company.example", IMAPHost: "imap.exmail.qq.com"}, "https://exmail.qq.com"},
		{"netease 163", &MailAccount{Provider: ProviderIMAP, Email: "user@163.com", IMAPHost: "imap.163.com"}, "https://mail.163.com"},
		{"netease 126", &MailAccount{Provider: ProviderIMAP, Email: "user@126.com", IMAPHost: "imap.126.com"}, "https://mail.126.com"},
		{"netease yeah", &MailAccount{Provider: ProviderIMAP, Email: "user@yeah.net", IMAPHost: "imap.yeah.net"}, "https://mail.yeah.net"},
		{"outlook personal", &MailAccount{Provider: ProviderOutlook, Email: "user@outlook.com", IMAPHost: "outlook.office365.com"}, "https://outlook.live.com/mail/"},
		{"outlook work", &MailAccount{Provider: ProviderOutlook, Email: "user@company.example", IMAPHost: "outlook.office365.com"}, "https://outlook.office.com/mail/"},
		{"icloud", &MailAccount{Provider: ProviderIMAP, Email: "user@icloud.com", IMAPHost: "imap.mail.me.com"}, "https://www.icloud.com/mail/"},
		{"feishu cn", &MailAccount{Provider: ProviderFeishu, Email: "user@company.example", IMAPHost: "imap.feishu.cn"}, "https://mail.feishu.cn"},
		{"lark overseas", &MailAccount{Provider: ProviderFeishu, Email: "user@company.example", IMAPHost: "imap.larkoffice.com"}, "https://mail.larkoffice.com"},
		{"yahoo com", &MailAccount{Provider: ProviderIMAP, Email: "user@yahoo.com", IMAPHost: "imap.mail.yahoo.com"}, "https://mail.yahoo.com/"},
		{"yahoo jp", &MailAccount{Provider: ProviderIMAP, Email: "user@example.com", IMAPHost: "imap.mail.yahoo.co.jp"}, "https://mail.yahoo.co.jp/"},
		{"fastmail", &MailAccount{Provider: ProviderIMAP, Email: "user@example.com", IMAPHost: "imap.fastmail.com"}, "https://app.fastmail.com/"},
		{"custom unknown imap", &MailAccount{Provider: ProviderIMAP, Email: "user@selfhosted.example", IMAPHost: "mail.selfhosted.example"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AccountWebURL(tc.acct); got != tc.want {
				t.Fatalf("AccountWebURL() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMessageOpenURL(t *testing.T) {
	gmail := &MailAccount{Provider: ProviderGmail, Email: "me@example.com", IMAPHost: "imap.gmail.com"}
	if got, want := MessageOpenURL(gmail, "<CA+123/456@mail.gmail.com>"), "https://mail.google.com/mail/u/?authuser=me%40example.com#search/rfc822msgid%3ACA%2B123%2F456%40mail.gmail.com"; got != want {
		t.Fatalf("gmail exact link = %q, want %q", got, want)
	}
	if got, want := MessageOpenURL(gmail, ""), "https://mail.google.com/mail/u/?authuser=me%40example.com"; got != want {
		t.Fatalf("gmail fallback = %q, want %q", got, want)
	}
	if got, want := MessageOpenURL(gmail, "<bad\r\nid@example.com>"), "https://mail.google.com/mail/u/?authuser=me%40example.com"; got != want {
		t.Fatalf("gmail control chars fallback = %q, want %q", got, want)
	}
	qq := &MailAccount{Provider: ProviderIMAP, Email: "user@qq.com", IMAPHost: "imap.qq.com"}
	if got, want := MessageOpenURL(qq, "<abc@qq.com>"), "https://mail.qq.com"; got != want {
		t.Fatalf("qq link = %q, want %q", got, want)
	}
	custom := &MailAccount{Provider: ProviderIMAP, Email: "user@selfhosted.example", IMAPHost: "mail.selfhosted.example"}
	if got := MessageOpenURL(custom, "<abc@selfhosted.example>"); got != "" {
		t.Fatalf("custom imap link = %q, want empty", got)
	}
}

func TestPublicAccountAndMessageFromPopulateURLs(t *testing.T) {
	acct := &MailAccount{
		ID:       "acc_1",
		Name:     "Gmail",
		Email:    "me@example.com",
		Provider: ProviderGmail,
		IMAPHost: "imap.gmail.com",
		Password: "secret",
	}
	pub := PublicAccount(acct)
	if pub.Password != "" {
		t.Fatalf("PublicAccount leaked password")
	}
	if pub.WebURL != "https://mail.google.com/mail/u/?authuser=me%40example.com" {
		t.Fatalf("PublicAccount WebURL = %q", pub.WebURL)
	}

	raw := "From: Sender <sender@example.com>\r\nTo: me@example.com\r\nSubject: Hello\r\nMessage-Id: <msg-42@example.com>\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nBody text\r\n"
	buf := &imapclient.FetchMessageBuffer{
		UID: 42,
		BodySection: []imapclient.FetchBodySectionBuffer{
			{Section: &imap.FetchItemBodySection{Peek: true}, Bytes: []byte(raw)},
		},
	}
	msg := MessageFrom(acct, "INBOX", buf)
	want := "https://mail.google.com/mail/u/?authuser=me%40example.com#search/rfc822msgid%3Amsg-42%40example.com"
	if msg.OpenURL != want {
		t.Fatalf("MessageFrom OpenURL = %q, want %q", msg.OpenURL, want)
	}
}
