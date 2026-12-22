package mail

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"mime"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
	gomail "github.com/emersion/go-message/mail"
)

func TestRenderMessageChineseSubject(t *testing.T) {
	req := SendRequest{
		To:      []Address{{Name: "李四", Email: "li@example.com"}},
		Cc:      []Address{{Email: "cc@example.com"}},
		Subject: "关于下周的会议",
		Text:    "你好，这是正文。",
	}
	raw, err := RenderMessage(req, Address{Name: "张三", Email: "me@example.com"})
	if err != nil {
		t.Fatalf("RenderMessage: %v", err)
	}

	s := string(raw)
	if strings.Contains(s, "Subject: 关于") {
		t.Error("subject was written as raw UTF-8 instead of encoded-words")
	}
	if !strings.Contains(s, "Subject: =?utf-8?") {
		t.Errorf("subject is not RFC 2047 encoded:\n%s", s)
	}
	if !strings.Contains(s, "From: =?utf-8?") {
		t.Errorf("from display name is not RFC 2047 encoded:\n%s", s)
	}
	// Every line must be CRLF terminated for SMTP.
	if strings.Contains(strings.ReplaceAll(s, "\r\n", ""), "\n") {
		t.Error("message contains a bare LF")
	}

	r, err := gomail.CreateReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("CreateReader: %v", err)
	}
	defer r.Close()

	subject, err := r.Header.Subject()
	if err != nil {
		t.Fatalf("Subject: %v", err)
	}
	if subject != req.Subject {
		t.Errorf("decoded subject = %q, want %q", subject, req.Subject)
	}
	from, err := r.Header.AddressList("From")
	if err != nil || len(from) != 1 {
		t.Fatalf("From = %v, %v", from, err)
	}
	if from[0].Name != "张三" || from[0].Address != "me@example.com" {
		t.Errorf("from = %+v", from[0])
	}
	to, err := r.Header.AddressList("To")
	if err != nil || len(to) != 1 || to[0].Name != "李四" {
		t.Fatalf("to = %v, %v", to, err)
	}
	cc, err := r.Header.AddressList("Cc")
	if err != nil || len(cc) != 1 || cc[0].Address != "cc@example.com" {
		t.Fatalf("cc = %v, %v", cc, err)
	}
	// The Message-ID names the sender's domain, not the machine the hub runs on.
	if id, err := r.Header.MessageID(); err != nil || !strings.HasSuffix(id, "@example.com") {
		t.Errorf("message id = %q, %v; want it to end in @example.com", id, err)
	}

	var text string
	for {
		p, err := r.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("NextPart: %v", err)
		}
		b, _ := io.ReadAll(p.Body)
		if h, ok := p.Header.(*gomail.InlineHeader); ok {
			if ct, _, _ := h.ContentType(); strings.HasPrefix(ct, "text/plain") {
				text = string(b)
			}
		}
	}
	if text != req.Text {
		t.Errorf("text = %q, want %q", text, req.Text)
	}
}

// Text-only sends must name their charset; the default is US-ASCII.
func TestRenderMessageTextOnlyDeclaresUTF8(t *testing.T) {
	raw, err := RenderMessage(SendRequest{
		To: []Address{{Email: "li@example.com"}}, Subject: "x", Text: "你好",
	}, Address{Email: "me@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := gomail.CreateReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ct := r.Header.Get("Content-Type")
	mt, params, err := mime.ParseMediaType(ct)
	if err != nil || mt != "text/plain" || !strings.EqualFold(params["charset"], "utf-8") {
		t.Fatalf("Content-Type = %q, want text/plain; charset=utf-8", ct)
	}
	p, err := r.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(p.Body)
	if err != nil || string(b) != "你好" {
		t.Fatalf("body = %q %v, want 你好", b, err)
	}
}

func TestRenderMessageHTMLAlternativeAndThreading(t *testing.T) {
	req := SendRequest{
		To:        []Address{{Email: "li@example.com"}},
		Subject:   "Re: hi",
		Text:      "plain",
		HTML:      "<p>html</p>",
		InReplyTo: "<parent@example.com>",
	}
	raw, err := RenderMessage(req, Address{Email: "me@example.com"})
	if err != nil {
		t.Fatalf("RenderMessage: %v", err)
	}

	r, err := gomail.CreateReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("CreateReader: %v", err)
	}
	defer r.Close()

	inReplyTo, err := r.Header.MsgIDList("In-Reply-To")
	if err != nil || len(inReplyTo) != 1 || inReplyTo[0] != "parent@example.com" {
		t.Fatalf("In-Reply-To = %v, %v", inReplyTo, err)
	}
	refs, err := r.Header.MsgIDList("References")
	if err != nil || len(refs) != 1 || refs[0] != "parent@example.com" {
		t.Fatalf("References = %v, %v", refs, err)
	}

	var parts []string
	for {
		p, err := r.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("NextPart: %v", err)
		}
		h, ok := p.Header.(*gomail.InlineHeader)
		if !ok {
			continue
		}
		ct, _, _ := h.ContentType()
		b, _ := io.ReadAll(p.Body)
		parts = append(parts, ct+"="+string(b))
	}
	if len(parts) != 2 {
		t.Fatalf("parts = %v, want text/plain and text/html", parts)
	}
	if parts[0] != "text/plain=plain" || parts[1] != "text/html=<p>html</p>" {
		t.Fatalf("parts = %v", parts)
	}
}

func TestRenderMessageRequiresRecipients(t *testing.T) {
	if _, err := RenderMessage(SendRequest{Subject: "x", Text: "y"}, Address{Email: "me@example.com"}); err == nil {
		t.Fatal("expected an error without recipients")
	}
}

func TestRenderMessageThreadingEdgeCases(t *testing.T) {
	t.Run("quoted local parts, commas, adjacent brackets, and missing in_reply_to in references", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			inReplyTo string
			refs      MessageIDs
			wantReply []string
			wantRefs  []string
		}{
			{
				name:      "quoted local part with space from bare array join",
				inReplyTo: `<p2@example.com>`,
				refs:      `"p 1"@example.com p2@example.com`,
				wantReply: []string{"p2@example.com"},
				wantRefs:  []string{`"p 1"@example.com`, "p2@example.com"},
			},
			{
				name:      "quoted local part with space in angle brackets",
				inReplyTo: `<"p 1"@example.com>`,
				refs:      `<"p 1"@example.com> <p2@example.com>`,
				wantReply: []string{`"p 1"@example.com`},
				wantRefs:  []string{`"p 1"@example.com`, "p2@example.com"},
			},
			{
				name:      "comma separated and adjacent angle bracket groups",
				inReplyTo: `<p3@example.com>`,
				refs:      `<p1@example.com>, <p2@example.com><p3@example.com>`,
				wantReply: []string{"p3@example.com"},
				wantRefs:  []string{"p1@example.com", "p2@example.com", "p3@example.com"},
			},
			{
				name:      "parent references chain appends in_reply_to when absent",
				inReplyTo: `<p2@example.com>`,
				refs:      `<p0@example.com> <p1@example.com>`,
				wantReply: []string{"p2@example.com"},
				wantRefs:  []string{"p0@example.com", "p1@example.com", "p2@example.com"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				raw, err := RenderMessage(SendRequest{
					To:         []Address{{Email: "li@example.com"}},
					Subject:    "Re: thread",
					Text:       "reply",
					InReplyTo:  tc.inReplyTo,
					References: tc.refs,
				}, Address{Email: "me@example.com"})
				if err != nil {
					t.Fatalf("RenderMessage: %v", err)
				}
				r, err := gomail.CreateReader(bytes.NewReader(raw))
				if err != nil {
					t.Fatalf("CreateReader: %v", err)
				}
				defer r.Close()
				gotReply := MsgIDs(r.Header, "In-Reply-To")
				if !slices.Equal(gotReply, tc.wantReply) {
					t.Fatalf("In-Reply-To = %q, want %q\nraw:\n%s", gotReply, tc.wantReply, raw)
				}
				gotRefs := MsgIDs(r.Header, "References")
				if !slices.Equal(gotRefs, tc.wantRefs) {
					t.Fatalf("References = %q, want %q\nraw:\n%s", gotRefs, tc.wantRefs, raw)
				}
				if !strings.Contains(string(tc.refs), `"`) {
					if strictRefs, err := r.Header.MsgIDList("References"); err != nil || !slices.Equal(strictRefs, tc.wantRefs) {
						t.Fatalf("strict MsgIDList(References) = %q (%v), want %q\nraw:\n%s", strictRefs, err, tc.wantRefs, raw)
					}
				}
			})
		}
	})

	t.Run("empty brackets and control characters are omitted instead of writing broken headers", func(t *testing.T) {
		for _, inReplyTo := range []string{"  <>  ", "   ", "bad\r\nX-Injected: yes"} {
			raw, err := RenderMessage(SendRequest{
				To:         []Address{{Email: "li@example.com"}},
				Subject:    "Re: clean",
				Text:       "body",
				InReplyTo:  inReplyTo,
				References: "<valid@example.com> <bad\r\nX-Injected: yes> <>",
			}, Address{Email: "me@example.com"})
			if err != nil {
				t.Fatalf("RenderMessage(%q): %v", inReplyTo, err)
			}
			if strings.Contains(string(raw), "X-Injected") || strings.Contains(string(raw), "In-Reply-To:") {
				t.Fatalf("unexpected broken or injected header for InReplyTo=%q:\n%s", inReplyTo, raw)
			}
			r, err := gomail.CreateReader(bytes.NewReader(raw))
			if err != nil {
				t.Fatalf("CreateReader: %v", err)
			}
			defer r.Close()
			gotRefs, err := r.Header.MsgIDList("References")
			if err != nil || !slices.Equal(gotRefs, []string{"valid@example.com"}) {
				t.Fatalf("References = %q (%v), want [valid@example.com]\nraw:\n%s", gotRefs, err, raw)
			}
		}
	})
}

func TestSentMailboxSkipsUnselectableMailboxes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		listLines []string
		want      string
	}{
		{
			name: "skips noselect special-use sent for selectable special-use sent",
			listLines: []string{
				`* LIST (\Noselect \Sent) "/" "Sent"`,
				`* LIST (\Sent) "/" "Sent/Mail"`,
			},
			want: "Sent/Mail",
		},
		{
			name: "skips nonexistent and noselect role-matched sent folders",
			listLines: []string{
				`* LIST (\NonExistent) "/" "Sent"`,
				`* LIST (\Noselect) "/" "Sent Messages"`,
				`* LIST () "/" "Sent Items"`,
			},
			want: "Sent Items",
		},
		{
			name: "returns empty when only unselectable sent exists",
			listLines: []string{
				`* LIST (\Noselect \Sent) "/" "Sent"`,
				`* LIST () "/" "INBOX"`,
			},
			want: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			a := &MailAccount{ID: "sent-test", Username: "u", Password: "p", IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "none"}
			var wg sync.WaitGroup
			dial := func(context.Context, string) (net.Conn, error) {
				client, peer := net.Pipe()
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer peer.Close()
					fmt.Fprint(peer, "* OK [CAPABILITY IMAP4rev1] ready\r\n")
					scanner := bufio.NewScanner(peer)
					for scanner.Scan() {
						fields := strings.Fields(scanner.Text())
						if len(fields) < 2 {
							continue
						}
						switch fields[1] {
						case "CAPABILITY":
							fmt.Fprint(peer, "* CAPABILITY IMAP4rev1\r\n")
						case "LOGIN":
						case "LIST":
							for _, line := range tc.listLines {
								fmt.Fprintf(peer, "%s\r\n", line)
							}
						case "LOGOUT":
							fmt.Fprint(peer, "* BYE closing\r\n")
							fmt.Fprintf(peer, "%s OK bye\r\n", fields[0])
							return
						default:
							t.Errorf("unexpected IMAP command %q", fields[1])
							return
						}
						fmt.Fprintf(peer, "%s OK done\r\n", fields[0])
					}
				}()
				return client, nil
			}
			host := newReaderHost(t, a)
			host.dial = func(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
				return DialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil)
			}
			s := NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: 100 * time.Millisecond})
			defer func() {
				if host.cached.client != nil {
					host.cached.client.Close()
				}
				wg.Wait()
			}()

			got, err := s.SentMailbox(ctx, a)
			if err != nil {
				t.Fatalf("SentMailbox: %v", err)
			}
			if got != tc.want {
				t.Fatalf("SentMailbox = %q, want %q", got, tc.want)
			}
		})
	}
}
