package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	gomessage "github.com/emersion/go-message"
	gomail "github.com/emersion/go-message/mail"

	"github.com/nwverse/persona/server/extensions/mail/internal/wire"
)

// RenderMessage builds the RFC 5322 message for a send request. Sender is the
// From address, e.g. "Alice <me@example.com>".
func RenderMessage(req SendRequest, from Address) ([]byte, error) {
	return renderMessage(req, from, nil)
}

func validateRecipients(req SendRequest) error {
	if len(req.To)+len(req.Cc)+len(req.Bcc) == 0 {
		return errors.New("mail: no recipients")
	}
	for _, group := range [][]Address{req.To, req.Cc, req.Bcc} {
		if err := validateAddresses(group...); err != nil {
			return err
		}
	}
	return nil
}

func renderMessage(req SendRequest, from Address, attach func(*gomail.Writer) error) ([]byte, error) {
	if err := validateRecipients(req); err != nil {
		return nil, err
	}
	if err := validateAddresses(from); err != nil {
		return nil, err
	}
	var h gomail.Header
	h.SetDate(time.Now())
	if err := h.GenerateMessageIDWithHostname(messageIDDomain(from.Email)); err != nil {
		// A missing Message-ID is not fatal, but it breaks threading; fall back
		// to a random local id.
		h.SetMessageID(fmt.Sprintf("%d.persona", time.Now().UnixNano()))
	}
	h.SetSubject(req.Subject)
	h.SetAddressList("From", []*mail.Address{{Name: from.Name, Address: from.Email}})
	h.SetAddressList("To", toNetAddresses(req.To))
	if len(req.Cc) > 0 {
		h.SetAddressList("Cc", toNetAddresses(req.Cc))
	}
	inReplyTo := ParseMsgIDTokens(req.InReplyTo)
	if len(inReplyTo) > 0 {
		h.SetMsgIDList("In-Reply-To", inReplyTo)
	}
	if refs := parseReferences(string(req.References), inReplyTo); len(refs) > 0 {
		h.SetMsgIDList("References", refs)
	}

	var buf bytes.Buffer
	if attach != nil {
		mixed, err := gomail.CreateWriter(&buf, h)
		if err != nil {
			return nil, err
		}
		if req.HTML != "" {
			inline, err := mixed.CreateInline()
			if err != nil {
				return nil, err
			}
			if err = writeAlternative(inline, req); err != nil {
				return nil, err
			}
		} else {
			part, err := mixed.CreateSingleInline(textPartHeader())
			if err != nil {
				return nil, err
			}
			if err = writeText(part, req.Text); err != nil {
				return nil, err
			}
		}
		if err = attach(mixed); err != nil {
			return nil, err
		}
		if err = mixed.Close(); err != nil {
			return nil, err
		}
	} else if req.HTML != "" {
		inline, err := gomail.CreateInlineWriter(&buf, h)
		if err != nil {
			return nil, err
		}
		if err = writeAlternative(inline, req); err != nil {
			return nil, err
		}
	} else {
		h.SetContentType("text/plain", map[string]string{"charset": "utf-8"})
		part, err := gomail.CreateSingleInlineWriter(&buf, h)
		if err != nil {
			return nil, err
		}
		if err = writeText(part, req.Text); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

func writeText(part io.WriteCloser, text string) error {
	if _, err := io.WriteString(part, text); err != nil {
		return err
	}
	return part.Close()
}

func writeAlternative(w *gomail.InlineWriter, req SendRequest) error {
	if req.Text != "" {
		part, err := w.CreatePart(textPartHeader())
		if err != nil {
			return err
		}
		if err = writeText(part, req.Text); err != nil {
			return err
		}
	}
	html, err := w.CreatePart(htmlPartHeader())
	if err != nil {
		return err
	}
	if err = writeText(html, req.HTML); err != nil {
		return err
	}
	return w.Close()
}

// messageIDDomain is the part of a sent message's Message-ID after the @: the sender's domain, so the ID does not carry
// the host name of the machine the hub runs on. email is already lowercased by normalizeEmail before it is stored.
func messageIDDomain(email string) string {
	if i := strings.LastIndexByte(email, '@'); i >= 0 && i+1 < len(email) {
		return email[i+1:]
	}
	return "localhost"
}

func textPartHeader() gomail.InlineHeader {
	var h gomessage.Header
	h.SetContentType("text/plain", map[string]string{"charset": "utf-8"})
	return gomail.InlineHeader{Header: h}
}

func htmlPartHeader() gomail.InlineHeader {
	var h gomessage.Header
	h.SetContentType("text/html", map[string]string{"charset": "utf-8"})
	return gomail.InlineHeader{Header: h}
}

func validateAddresses(addrs ...Address) error {
	for _, a := range addrs {
		if strings.TrimSpace(a.Email) == "" {
			return errors.New("mail: empty address")
		}
		if strings.ContainsAny(a.Email, "\r\n") || strings.ContainsAny(a.Name, "\r\n") {
			return errors.New("mail: invalid address: contains CR or LF")
		}
	}
	return nil
}

func toNetAddresses(addrs []Address) []*mail.Address {
	out := make([]*mail.Address, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, &mail.Address{Name: a.Name, Address: strings.TrimSpace(a.Email)})
	}
	return out
}

// trimMsgID strips angle brackets so go-message can add them back.
func trimMsgID(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "<")
	s = strings.TrimSuffix(s, ">")
	return s
}

// parseReferences splits a References value into message ids and appends any valid
// In-Reply-To ids not already present (RFC 5322 §3.6.4).
func parseReferences(refs string, inReplyTo []string) []string {
	out := ParseMsgIDTokens(refs)
	for _, id := range inReplyTo {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

type Draft = wire.Draft

func ParseSend(args json.RawMessage) (Draft, error) {
	var d Draft
	if err := json.Unmarshal(args, &d); err != nil {
		return Draft{}, fmt.Errorf("invalid arguments: %w", err)
	}
	if d.AccountID == "" {
		return Draft{}, errors.New("mail: no account")
	}
	if err := validateRecipients(d.SendRequest); err != nil {
		return Draft{}, err
	}
	if strings.ContainsAny(d.Subject, "\r\n") {
		return Draft{}, errors.New("mail: invalid subject")
	}
	for _, f := range d.Attachments {
		if _, err := attachmentIndex(f.ID.String()); err != nil {
			return Draft{}, err
		}
		if f.AccountID != d.AccountID || f.Mailbox == "" || f.UID == 0 ||
			strings.TrimSpace(f.Filename) == "" || strings.ContainsAny(f.Filename, "\r\n") {
			return Draft{}, errors.New("mail: invalid attachment reference")
		}
	}
	return d, nil
}

func SendSummary(d Draft) string {
	return fmt.Sprintf("Send mail to %s: %s", SendRecipients(d.SendRequest), d.Subject)
}

func AttachmentTargets(d Draft) string {
	var files []string
	for _, f := range d.Attachments {
		part, _, _ := strings.Cut(f.ID.String(), "-")
		files = append(files, fmt.Sprintf("%s (%s / %s / %d / %s)", strconv.QuoteToGraphic(f.Filename),
			strconv.QuoteToGraphic(f.AccountID.String()), strconv.QuoteToGraphic(f.Mailbox), f.UID, part))
	}
	return strings.Join(files, ", ")
}

func (s *IMAP) writeAttachments(ctx context.Context, d Draft, w *gomail.Writer) error {
	left := int64(MaxAttachmentBytes)
	for _, f := range d.Attachments {
		_, err := s.ReadAttachment(ctx, d.AccountID.String(), f.UID, f.Mailbox, f.ID.String(), left, func(a Attachment, r io.ReadSeeker) error {
			if a.Filename != f.Filename {
				return errAttachmentNotFound
			}
			left -= a.Size
			var h gomail.AttachmentHeader
			h.SetFilename(a.Filename)
			h.SetContentType(a.Mime, nil)
			part, err := w.CreateAttachment(h)
			if err != nil {
				return err
			}
			if _, err = io.Copy(part, r); err != nil {
				return err
			}
			return part.Close()
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func SendRecipients(req SendRequest) string {
	var parts []string
	if len(req.To) > 0 {
		parts = append(parts, FormatAddresses(req.To))
	}
	if len(req.Cc) > 0 {
		parts = append(parts, "cc: "+FormatAddresses(req.Cc))
	}
	if len(req.Bcc) > 0 {
		parts = append(parts, "bcc: "+FormatAddresses(req.Bcc))
	}
	return strings.Join(parts, "; ")
}

func FormatAddresses(addrs []Address) string {
	parts := make([]string, 0, len(addrs))
	for _, a := range addrs {
		if a.Name != "" {
			parts = append(parts, fmt.Sprintf("%s <%s>", a.Name, a.Email))
		} else {
			parts = append(parts, a.Email)
		}
	}
	return strings.Join(parts, ", ")
}

// Deliver renders exactly once. The same bytes supply the transport, the
// Message-ID receipt and the optional Sent copy.
func (s *IMAP) Deliver(ctx context.Context, d Draft, deliver func(context.Context, *MailAccount, []string, []byte) error) (string, error) {
	req := d.SendRequest
	a, err := s.host.Account(req.AccountID.String())
	if err != nil {
		return "", err
	}
	from := Address{Name: a.Name, Email: a.Email}
	if a.Name == "" || a.Name == a.Email {
		from.Name = ""
	}
	var attach func(*gomail.Writer) error
	if len(d.Attachments) > 0 {
		attach = func(w *gomail.Writer) error { return s.writeAttachments(ctx, d, w) }
	}
	raw, err := renderMessage(req, from, attach)
	if err != nil {
		return "", err
	}
	var rcpts []string
	for _, list := range [][]Address{req.To, req.Cc, req.Bcc} {
		for _, addr := range list {
			rcpts = append(rcpts, strings.TrimSpace(addr.Email))
		}
	}

	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := deliver(ctx, a, rcpts, raw); err != nil {
		if errors.Is(err, ErrMaybeSent) {
			return messageIDOf(raw), err
		}
		return "", err
	}
	// Gmail and Exchange file what they send in Sent themselves.
	if a.Provider != ProviderGmail && a.Provider != ProviderOutlook {
		s.appendToSent(ctx, a, raw)
	}
	return messageIDOf(raw), nil
}

// messageIDOf is the Message-ID of a rendered message, as its header has it but without the angle brackets: read back
// from the message handed to the transport, so it is the one Persona wrote, not a promise about what a provider makes
// of it. Empty when the header is missing.
func messageIDOf(raw []byte) string {
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return ""
	}
	return trimMsgID(m.Header.Get("Message-Id"))
}

// appendToSent copies the sent message into the account's Sent mailbox. Failures
// are logged but not returned: the mail itself was delivered.
func (s *IMAP) appendToSent(ctx context.Context, a *MailAccount, raw []byte) {
	ctx, cancel := context.WithTimeout(ctx, NetworkTimeout)
	defer cancel()
	sent, err := s.SentMailbox(ctx, a)
	if err != nil {
		s.host.Logf("mail: find sent mailbox for %s: %v", a.Email, err)
		return
	}
	if sent == "" {
		return
	}
	err = s.withConn(ctx, a, "save to "+sent, func(c *imapclient.Client) error {
		cmd := c.Append(sent, int64(len(raw)), &imap.AppendOptions{
			Flags: []imap.Flag{imap.FlagSeen},
			Time:  time.Now(),
		})
		if _, err := cmd.Write(raw); err != nil {
			return err
		}
		if err := cmd.Close(); err != nil {
			return err
		}
		_, err := cmd.Wait()
		return err
	})
	if err != nil {
		s.host.Logf("mail: append to %s for %s: %v", sent, a.Email, err)
	}
}

// sentMailbox finds the Sent mailbox name, preferring SPECIAL-USE \Sent.
func (s *IMAP) SentMailbox(ctx context.Context, a *MailAccount) (string, error) {
	var out string
	err := s.withConn(ctx, a, "find sent mailbox", func(c *imapclient.Client) error {
		out = ""
		data, err := c.List("", "*", ListOptionsFor(c.Caps(), nil)).Collect()
		if err != nil {
			return err
		}
		for _, ld := range data {
			if !isSelectableMailbox(ld) {
				continue
			}
			if HasAttr(ld.Attrs, imap.MailboxAttrSent) {
				out = ld.Mailbox
				return nil
			}
		}
		for _, ld := range data {
			if !isSelectableMailbox(ld) {
				continue
			}
			if RoleOf(ld.Mailbox, ld.Attrs) == RoleSent {
				out = ld.Mailbox
				return nil
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return out, nil
}
