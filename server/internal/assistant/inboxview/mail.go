package inboxview

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// MailPreviewText also handles older mail extensions and stored snippets.
// Once folded onto one line and clipped, a MIME part has no reliable
// header/body separator. Hide it rather than guessing where the text starts.
func MailPreviewText(s string) string {
	t := strings.TrimSpace(s)
	if !strings.HasPrefix(t, "--") {
		return s
	}
	// Check just the prefix even when the source supplied a full message.
	t = t[:min(len(t), 128)]
	i := strings.IndexAny(t, " \t\r\n")
	if i <= 2 || i > 72 { // two dashes followed by a boundary of at most 70 bytes
		return s
	}
	if field, _, ok := strings.Cut(strings.TrimSpace(t[i:]), ":"); ok {
		switch strings.ToLower(strings.TrimSpace(field)) {
		case "content-type", "content-transfer-encoding", "content-disposition", "mime-version":
			return ""
		}
	}
	return s
}

// SourcePreview looks up the origin only when the text resembles a MIME part.
// A chat message may be quoting the very same example.
func SourcePreview(text string, fromMail func() bool) string {
	if clean := MailPreviewText(text); clean != text && fromMail() {
		return clean
	}
	return text
}

// CleanMailMessages leaves the stored batch intact and copies only when necessary.
func CleanMailMessages(messages []assistantwire.InboxChainMessage) []assistantwire.InboxChainMessage {
	var clean []assistantwire.InboxChainMessage
	for i, m := range messages {
		if MailPreviewText(m.Text) == m.Text {
			continue
		}
		if clean == nil {
			clean = slices.Clone(messages)
		}
		clean[i].Text = ""
	}
	if clean == nil {
		return messages
	}
	return clean
}

// MailAddresses renders the recipient list used by both summary and full body context.
func MailAddresses(addrs []assistantwire.MailAddress) string {
	emails := make([]string, len(addrs))
	for i, addr := range addrs {
		emails[i] = addr.Email
	}
	return strings.Join(emails, ", ")
}

// MailMessages are the mails of a batch (those not in the item before) for its received entry.
func MailMessages(unseen []assistantwire.InboxMailSummary, had []uint32, limit int) []assistantwire.InboxChainMessage {
	var out []assistantwire.InboxChainMessage
	for _, m := range unseen {
		if slices.Contains(had, m.UID) {
			continue
		}
		sender := m.From.Name
		if sender == "" {
			sender = m.From.Email
		}
		msg := assistantwire.InboxChainMessage{Sender: sender, Text: textfmt.Clip(textfmt.OneLine(MailPreviewText(m.Snippet)), limit)}
		if d, err := time.Parse(time.RFC3339, m.Date); err == nil {
			d = d.UTC()
			msg.At = &d
		}
		out = append(out, msg)
	}
	return out
}
