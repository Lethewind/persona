package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/textproto"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Accept subsequent connections too, so a retry cannot hide behind a closed listener.
func receiptSMTP(t *testing.T, ack bool) (int, *atomic.Int32, <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var attempts atomic.Int32
	messages := make(chan string, 4)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			serveSubmission(conn, ack, messages, &attempts)

		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, &attempts, messages
}

func serveSubmission(conn net.Conn, ack bool, messages chan<- string, attempts *atomic.Int32) {
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	c := textproto.NewConn(conn)
	c.PrintfLine("220 example.com ESMTP")
	for {
		line, err := c.ReadLine()
		if err != nil {
			return
		}
		// Ignore empty TCP probes. Count every SMTP greeting, including retries.
		if strings.TrimSpace(line) == "" {
			return
		}
		switch strings.Fields(line)[0] {
		case "EHLO":
			attempts.Add(1)
			c.PrintfLine("250-example.com")
			c.PrintfLine("250 AUTH PLAIN")
		case "AUTH":
			c.PrintfLine("235 ok")
		case "DATA":
			c.PrintfLine("354 send body")
			b, err := c.ReadDotBytes()
			if err != nil {
				return
			}
			messages <- string(b)
			if !ack {
				return
			} // lost DATA reply
			c.PrintfLine("250 queued")
		case "QUIT":
			return // accepted, but no 221
		default:
			c.PrintfLine("250 ok")
		}
	}
}

func outboundMailbox(t *testing.T, port int) (Mail, *imapmemserver.User, uint32) {
	t.Helper()
	return outboundMailboxWithSession(t, port, nil)
}

func outboundMailboxWithSession(t *testing.T, port int, wrap func(*imapserver.Conn, imapserver.Session) imapserver.Session) (Mail, *imapmemserver.User, uint32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mem := imapmemserver.New()
	user := imapmemserver.NewUser("me@example.com", "secret")
	mem.AddUser(user)
	for _, box := range []string{"INBOX", "Archive", "Sent"} {
		if err := user.Create(box, nil); err != nil {
			t.Fatal(err)
		}
	}
	raw := "From: sender@example.com\r\nSubject: Notes\r\nContent-Type: multipart/mixed; boundary=part\r\n\r\n" +
		"--part\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=notes.pdf\r\nContent-Transfer-Encoding: base64\r\n\r\nYWJj\r\n--part--\r\n"
	for range 3 {
		if _, err := user.Append("INBOX", strings.NewReader(raw), &imap.AppendOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	status, err := user.Status("INBOX", &imap.StatusOptions{UIDValidity: true})
	if err != nil {
		t.Fatal(err)
	}
	srv := imapserver.New(&imapserver.Options{InsecureAuth: true, Caps: imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapMove: {}}, NewSession: func(conn *imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
		session := mem.NewSession()
		if wrap != nil {
			session = wrap(conn, session)
		}
		return session, nil, nil
	}})
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	m := testMail(t)
	account := fmt.Sprintf(`{"id":"acc1","email":"me@example.com","username":"me@example.com","password":"secret","provider":"imap","auth":"password","imap_host":"127.0.0.1","imap_port":%d,"imap_security":"none","smtp_host":"127.0.0.1","smtp_port":%d,"smtp_security":"none"}`, ln.Addr().(*net.TCPAddr).Port, port)
	if _, err := m.ImportAccount([]byte(account)); err != nil {
		t.Fatal(err)
	}
	return m, user, status.UIDValidity
}

const receiptSend = `{"account_id":"acc1","to":[{"email":"to@example.com"}],"bcc":[{"email":"blind@example.com"}],"subject":"Report","text":"See notes"}`

func prepareMailCard(t *testing.T, h *Manager, tool, args string) (proto.Interaction, approval.Operation) {
	t.Helper()
	var card proto.Interaction
	var op approval.Operation
	h.opts.AskPrepared = func(_ context.Context, ix proto.Interaction, action approval.Operation) (approval.Outcome, error) {
		card, op = ix, action
		return approval.Outcome{Clarifying: true, Text: approval.WaitingText}, nil
	}
	result := h.callConnector(t.Context(), asker{machine: "box", session: "thread"}, tool, json.RawMessage(args))
	if result.IsError || card.ID == "" || op.Durable == nil || card.ToolName != tool || string(card.ToolInput) != args {
		t.Fatalf("approval missing or changed: %+v %+v", card, result)
	}
	return card, op
}

func TestMailSendAttachmentTargetsNeedSeparateApproval(t *testing.T) {
	port, attempts, messages := receiptSMTP(t, true)
	h := newTestManager(t)
	h.mail, _, _ = outboundMailbox(t, port)
	h.connectors = h.newConnectors([]connector.Rule{{Connector: "mail", Action: "*", Decision: connector.Allow}})
	h.registerConnectors()
	ctx := t.Context()
	msg, err := h.mail.GetMessage(ctx, "acc1", 1, "INBOX")
	if err != nil || len(msg.Attachments) != 1 {
		t.Fatalf("read attachment: %v %v", msg, err)
	}
	args := strings.TrimSuffix(receiptSend, "}") + fmt.Sprintf(`,"html":"<b>Notes</b>","attachments":[{"account_id":"acc1","mailbox":"INBOX","uid":1,"attachment_id":%q,"filename":"notes.pdf"}]}`, msg.Attachments[0].ID)
	if _, err := h.mail.SendSummary(json.RawMessage(strings.Replace(args, `"acc1","mailbox"`, `"other","mailbox"`, 1))); err == nil {
		t.Fatal("cross-account attachment accepted")
	}
	if res, _ := h.mail.CallApprovedSend(ctx, json.RawMessage(args), nil); !res.IsError {
		t.Fatal("plain send grant released attachment")
	}
	yes := true
	for _, changed := range []string{
		strings.Replace(args, "notes.pdf", "other.pdf", 1),
		strings.Replace(args, msg.Attachments[0].ID.String(), "1-"+strings.Repeat("0", 64), 1),
	} {
		res, _ := h.mail.CallApprovedSend(ctx, json.RawMessage(changed), func(context.Context, string, json.RawMessage) bool { return true })
		if !res.IsError || attempts.Load() != 0 {
			t.Fatal("a mismatched attachment reached SMTP")
		}
	}
	for _, allow := range []bool{false, true} {
		card, op := prepareMailCard(t, h, mailwire.ToolSend, args)
		if !card.Private || !strings.Contains(card.Summary, "blind@example.com") {
			t.Fatalf("send card: %+v", card)
		}
		// Even replacing the private card buffer after detach cannot redirect a send.
		copy(card.ToolInput, strings.Replace(args, "to@example.com", "no@example.com", 1))
		var asked int
		h.opts.Ask = func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
			asked++
			if ix.ID == card.ID || !ix.Private || !ix.OutwardWrite || !strings.Contains(ix.Summary, "notes.pdf") || !strings.Contains(ix.Summary, "to@example.com") || !strings.Contains(ix.Summary, "blind@example.com") || string(ix.ToolInput) != args {
				t.Fatalf("attachment card: %+v", ix)
			}
			return proto.Resolution{Allow: &allow}, nil
		}
		_, err := op.Apply(ctx, proto.Resolution{Allow: &yes})
		if (err == nil) != allow || asked != 1 {
			t.Fatalf("allow %v: asked %d, err %v", allow, asked, err)
		}
		if _, err := op.Apply(ctx, proto.Resolution{Allow: &yes}); !errors.Is(err, approval.ErrNotApplied) || asked != 1 {
			t.Fatalf("duplicate applied: %v", err)
		}
		if !allow && attempts.Load() != 0 {
			t.Fatal("sent after attachment refusal")
		}
	}
	if attempts.Load() != 1 {
		t.Fatalf("submissions: %d", attempts.Load())
	}
	raw := <-messages
	if !strings.Contains(raw, "notes.pdf") || !strings.Contains(raw, "YWJj") || strings.Contains(raw, "blind@example.com") {
		t.Fatalf("wrong MIME or Bcc leak: %s", raw)
	}
}

// T7 exercises the production prepared_approvals claim across a manager restart.
// A missing DATA reply is uncertain. A missing QUIT reply after 250 is a receipt.
func TestMailOutboundReceiptsPostgres(t *testing.T) {
	store := storagePostgres(t)
	ctx := t.Context()
	for _, ack := range []bool{false, true} {
		t.Run(fmt.Sprintf("queued=%v", ack), func(t *testing.T) {
			port, attempts, messages := receiptSMTP(t, ack)
			m, _, _ := outboundMailbox(t, port)
			open := func() *Manager {
				h := newTestManager(t)
				h.store = store
				h.mail = m
				h.connectors = h.newConnectors(nil)
				h.registerConnectors()
				return h
			}
			card, op := prepareMailCard(t, open(), mailwire.ToolSend, receiptSend)
			key := "prep:" + card.ID + ":" + card.CreatedAt.UTC().Format(time.RFC3339Nano)
			d := op.Durable.WithIdempotencyToken(key)
			envelope, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.SavePreparedApproval(ctx, card.ID, card.CreatedAt, card.ExpiresAt, d.Family(), d.ToolName(), d.MachineID(), d.SessionID(), key, envelope); err != nil {
				t.Fatal(err)
			}
			state, created, expires, saved, ok, err := store.GetPreparedApproval(ctx, card.ID)
			if err != nil || !ok || state != db.PreparedApprovalPending {
				t.Fatalf("load receipt: %s %v", state, err)
			}
			var restored approval.Durable
			if err := json.Unmarshal(saved, &restored); err != nil {
				t.Fatal(err)
			}
			if restored.InteractionID() != card.ID || restored.IdempotencyToken() != key || restored.SessionID() != "thread" || restored.MachineID() != "box" {
				t.Fatal("operation identity changed")
			}
			yes := true
			answer := proto.Resolution{Allow: &yes}
			h := open()
			if _, err := h.ExecuteDurableApproval(ctx, restored.WithExpiresAt(time.Now().Add(-time.Minute)), answer); !errors.Is(err, approval.ErrNotApplied) {
				t.Fatalf("expired approval: %v", err)
			}
			expiredID := card.ID + ":expired"
			if err := store.SavePreparedApproval(ctx, expiredID, created, time.Now().UTC().Add(-time.Minute), d.Family(), d.ToolName(), d.MachineID(), d.SessionID(), key+":expired", envelope); err != nil {
				t.Fatal(err)
			}
			if claimed, _, err := store.ClaimPreparedApprovalExecution(ctx, expiredID, created, expires); err != nil || claimed || attempts.Load() != 0 {
				t.Fatalf("expired claim: %v %v", claimed, err)
			}
			if claimed, _, err := store.ClaimPreparedApprovalExecution(ctx, card.ID, created, time.Now()); err != nil || !claimed {
				t.Fatalf("claim: %v %v", claimed, err)
			}
			_, applyErr := h.ExecuteDurableApproval(ctx, restored, answer)
			if attempts.Load() != 1 {
				t.Fatalf("attempts=%d, err=%v", attempts.Load(), applyErr)
			}
			if applyErr != nil && ack {
				t.Fatal(applyErr)
			}
			raw := <-messages
			msg, err := mail.ReadMessage(strings.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			id := strings.Trim(msg.Header.Get("Message-ID"), "<>")
			if !strings.HasSuffix(id, "@example.com") {
				t.Fatalf("invalid id: %q", id)
			}
			terminal := db.PreparedApprovalCompleted
			if !ack {
				terminal = db.PreparedApprovalFailed
				if applyErr == nil || !strings.Contains(applyErr.Error(), "maybe_sent") || !strings.Contains(applyErr.Error(), id) {
					t.Fatalf("uncertain receipt: %v", applyErr)
				}
			}
			if err := store.FinishPreparedApproval(ctx, card.ID, created, terminal); err != nil {
				t.Fatal(err)
			}
			if claimed, state, err := store.ClaimPreparedApprovalExecution(ctx, card.ID, created, time.Now()); err != nil || claimed || state != terminal {
				t.Fatalf("duplicate claim: %v %s %v", claimed, state, err)
			}
			rows, err := store.SentAsUsersForInteractions(ctx, []string{card.ID}, created.Add(-time.Second))
			if err != nil {
				t.Fatal(err)
			}
			if ack {
				if len(rows) != 1 || rows[0].MessageRef != id || objectOf(t, rows[0].Origin)["session_id"] != "thread" || objectOf(t, rows[0].LetThrough)["interaction_id"] != card.ID {
					t.Fatalf("ledger: %+v", rows)
				}
			} else if len(rows) != 0 {
				t.Fatal("uncertain send recorded as delivered")
			}

			// Inbox retries use their original send ID, even through a new manager.
			for range 2 {
				_, err := open().sendInboxOnce(ctx, card.ID, "mail", func(ctx context.Context) error {
					return m.Send(ctx, mailwire.SendRequest{AccountID: "acc1", To: []mailwire.Address{{Email: "friend@example.com"}}, Text: "reply"})
				})
				if (err == nil) != ack {
					t.Fatalf("inbox: %v", err)
				}
			}
			want := db.SendStateUnknown
			if ack {
				want = db.SendStateDelivered
			}
			if state, err := store.SendState(ctx, "inbox:"+card.ID); err != nil || state != want || attempts.Load() != 2 {
				t.Fatalf("state=%s err=%v, attempts=%d", state, err, attempts.Load())
			}
		})
	}
}

func TestMailMoveApprovalsConsumeOnce(t *testing.T) {
	h := newTestManager(t)
	m, user, validity := outboundMailbox(t, 0)
	h.mail = m
	h.connectors = h.newConnectors(nil)
	h.registerConnectors()
	yes := true
	for i, target := range []string{`"uid":1`, `"uids":[2,2,3]`} {
		args := fmt.Sprintf(`{"account_id":"acc1","mailbox":"INBOX",%s,"uid_validity":%d,"to_mailbox":"Archive"}`, target, validity)
		card, op := prepareMailCard(t, h, mailwire.ToolMove, args)
		if !strings.Contains(card.Summary, "Archive") || !strings.Contains(card.Summary, "Notes") {
			t.Fatalf("preview: %s", card.Summary)
		}
		if _, err := op.Apply(t.Context(), proto.Resolution{Allow: &yes}); err != nil {
			t.Fatal(err)
		}
		if _, err := op.Apply(t.Context(), proto.Resolution{Allow: &yes}); !errors.Is(err, approval.ErrNotApplied) {
			t.Fatalf("duplicate: %v", err)
		}
		status, err := user.Status("Archive", &imap.StatusOptions{NumMessages: true})
		if err != nil || *status.NumMessages != uint32(1+2*i) {
			t.Fatalf("unexpected move count: %+v %v", status, err)
		}
	}
}

func TestMailLiveApprovalConsumedOnUncertainSend(t *testing.T) {
	port, attempts, _ := receiptSMTP(t, false)
	h := newTestManager(t)
	h.mail, _, _ = outboundMailbox(t, port)
	h.connectors = h.newConnectors(nil)
	h.registerConnectors()
	_, op := prepareMailCard(t, h, mailwire.ToolSend, receiptSend)
	yes := true
	answer := proto.Resolution{Allow: &yes}
	if _, err := op.Apply(t.Context(), answer); err == nil || !strings.Contains(err.Error(), "maybe_sent") {
		t.Fatalf("expected uncertain delivery, got %v", err)
	}
	if _, err := op.Apply(t.Context(), answer); !errors.Is(err, approval.ErrNotApplied) || attempts.Load() != 1 {
		t.Fatalf("second application: %v, attempts=%d", err, attempts.Load())
	}
}
