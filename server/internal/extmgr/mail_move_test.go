package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const mailMoveArgs = `{"account_id":"acc1","mailbox":"INBOX","uid":7,"uid_validity":2,"to":"archive"}`
const mailMoveSummary = `Move an email in "me@example.com" from "INBOX" to "Archive"`

const mailBatchMoveArgs = `{"account_id":"acc1","mailbox":"INBOX","uids":[7,9],"uid_validity":2,"to":"archive"}`
const mailBatchMoveSummary = `Move 2 emails in "me@example.com" from "INBOX" to "Archive"
- "Alice <alice@example.com>" — "Invoice"
- "bob@example.com" — "Weekly report"`

const mailMoveMissingArgs = `{"account_id":"acc1","mailbox":"INBOX","uid":404,"uid_validity":2,"to":"archive"}`
const mailBatchMoveMissingArgs = `{"account_id":"acc1","mailbox":"INBOX","uids":[7,404],"uid_validity":2,"to":"archive"}`

var errMailMoveMissing = errors.New("message 404 is no longer in INBOX")

type mockMailMove struct {
	Mail
	applied atomic.Int32
}

func (m *mockMailMove) PrepareMove(_ context.Context, args json.RawMessage) (string, mailwire.PreparedMove, error) {
	switch string(args) {
	case mailMoveArgs:
		return mailMoveSummary, func(context.Context) (mailwire.MoveOutcome, error) {
			m.applied.Add(1)
			return mailwire.MoveOutcome{Single: &mailwire.MoveResult{Mailbox: "Archive", UID: 8, UIDValidity: 3}}, nil
		}, nil
	case mailBatchMoveArgs:
		return mailBatchMoveSummary, func(context.Context) (mailwire.MoveOutcome, error) {
			m.applied.Add(1)
			return mailwire.MoveOutcome{Batch: &mailwire.BatchMoveResult{
				Mailbox: "Archive",
				Total:   2,
				Moved:   2,
				Results: []mailwire.BatchMoveItem{
					{UID: 7, Status: mailwire.BatchMoveMoved, DestUID: 11, DestUIDValidity: 3},
					{UID: 9, Status: mailwire.BatchMoveMoved, DestUID: 12, DestUIDValidity: 3},
				},
			}}, nil
		}, nil
	case mailMoveMissingArgs, mailBatchMoveMissingArgs:
		return "", nil, errMailMoveMissing
	default:
		panic("move arguments changed before preparing the approval: " + string(args))
	}
}

// With no connector_gate rule for it, mail_move asks first: nothing moves before the answer, an allow moves it once,
// a decline or a canceled call moves nothing.
func TestMailMoveRequiresApproval(t *testing.T) {
	for _, mode := range []struct {
		name    string
		args    string
		summary string
		want    string
	}{
		{
			name:    "single",
			args:    mailMoveArgs,
			summary: mailMoveSummary,
			want:    `{"mailbox":"Archive","uid":8,"uid_validity":3}`,
		},
		{
			name:    "batch",
			args:    mailBatchMoveArgs,
			summary: mailBatchMoveSummary,
			want:    `{"mailbox":"Archive","total":2,"moved":2,"missing":0,"failed":0,"partial":0,"unknown":0,"skipped":0,"results":[{"uid":7,"status":"moved","dest_uid":11,"dest_uid_validity":3},{"uid":9,"status":"moved","dest_uid":12,"dest_uid_validity":3}]}`,
		},
	} {
		t.Run(mode.name, func(t *testing.T) {
			for _, tc := range []struct {
				name      string
				assistant bool
				allow     bool
				cancel    bool
			}{
				{"agent denied", false, false, false},
				{"assistant approved", true, true, false},
				{"agent approved", false, true, false},
				{"assistant canceled with a late approval", true, true, true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					h := newTestManager(t)
					mail := &mockMailMove{Mail: testMail(t)}
					h.mail = mail
					ledger := newSentLedgerStore()
					h.store = ledger
					h.connectors = h.newConnectors(nil)
					h.registerConnectors()
					card := make(chan proto.Interaction, 2)
					answer := make(chan struct{})
					h.opts.Ask = func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
						card <- ix
						select {
						case <-answer:
						case <-ctx.Done():
							// A late allow must not execute a write for the canceled call.
						}
						return proto.Resolution{Allow: &tc.allow}, nil
					}
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					args := json.RawMessage(mode.args)
					done := make(chan proto.ToolResult, 1)
					go func() {
						res, handled := h.CallTool(ctx, "box", "conv1", mailwire.ToolMove, args, tc.assistant)
						if !handled {
							t.Error("mail_move was not registered for this caller")
						}
						done <- res
					}()
					select {
					case ix := <-card:
						if ix.ToolName != mailwire.ToolMove || ix.Summary != mode.summary || !bytes.Equal(ix.ToolInput, args) || ix.SessionID != "conv1" {
							t.Fatalf("approval card = %+v", ix)
						}
					case res := <-done:
						t.Fatalf("move returned without asking: %+v", res)
					case <-ctx.Done():
						t.Fatal("approval card did not appear")
					}
					if n := mail.applied.Load(); n != 0 {
						t.Fatalf("waiting for approval applied %d moves", n)
					}
					if tc.cancel {
						cancel()
					}
					close(answer)
					select {
					case res := <-done:
						if tc.allow && !tc.cancel {
							if res.IsError || mail.applied.Load() != 1 || res.Content[0].Text != mode.want {
								t.Fatalf("approved: result = %+v, moves = %d", res, mail.applied.Load())
							}
						} else if !res.IsError || mail.applied.Load() != 0 {
							t.Fatalf("no approval: result = %+v, moves = %d", res, mail.applied.Load())
						}
					case <-time.After(5 * time.Second):
						t.Fatal("move did not return after the card was answered")
					}
					if len(card) != 0 {
						t.Fatalf("expected exactly one approval card, got extra %d", len(card))
					}
					if rows := ledger.all(); len(rows) != 0 {
						t.Fatalf("move was recorded as a send: %+v", rows)
					}
				})
			}
		})
	}
}

func TestMailMoveRejectsUngatedCalls(t *testing.T) {
	for _, raw := range []string{mailMoveArgs, mailBatchMoveArgs} {
		h := newTestManager(t)
		mail := &mockMailMove{Mail: testMail(t)}
		h.mail = mail
		h.connectors = h.newConnectors(nil)
		h.registerConnectors()
		ctx := context.Background()
		args := json.RawMessage(raw)
		if res := h.connectors.Run(ctx, mailwire.ToolMove, args); !res.IsError || mail.applied.Load() != 0 {
			t.Fatalf("ungated registry call = %+v, moves = %d", res, mail.applied.Load())
		}
		if _, err := (mailFixture{h: h}).DoRef(ctx, mailwire.ToolMove, args); err == nil || mail.applied.Load() != 0 {
			t.Fatalf("ungated connector call: err = %v, moves = %d", err, mail.applied.Load())
		}
		if _, ok, err := (mailFixture{h: h}).CallJSON(ctx, mailwire.ToolMove, args); ok || err != nil {
			t.Fatalf("mail move exposed as a JSON read: ok = %v, err = %v", ok, err)
		}
	}
}

func TestMailMoveHTTPRequiresAuthentication(t *testing.T) {
	h := newTestManager(t)
	h.mail = testMail(t)
	handler := h.routes()
	for _, path := range []string{
		"/api/v1/mail/messages/acc1/0/move",
		"/api/v1/mail/messages/acc1/move",
	} {
		for _, tc := range []struct {
			token  string
			status int
		}{
			{"", http.StatusUnauthorized},
			{"invalid", http.StatusUnauthorized},
			{h.cfg.Token, http.StatusBadRequest},
		} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("%s HTTP %d %s, want %d", path, rec.Code, rec.Body, tc.status)
			}
		}
	}
}

// mailMoveRules is a test manager whose connector_gate has rules, and an Ask that records every card it is shown
// and declines it.
func mailMoveRules(t *testing.T, rules []connector.Rule) (*Manager, *mockMailMove, *sentLedgerStore, *atomic.Int32) {
	t.Helper()
	h := newTestManager(t)
	mail := &mockMailMove{Mail: testMail(t)}
	h.mail = mail
	ledger := newSentLedgerStore()
	h.store = ledger
	h.connectors = h.newConnectors(rules)
	h.registerConnectors()
	asked := &atomic.Int32{}
	no := false
	h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
		asked.Add(1)
		return proto.Resolution{Allow: &no}, nil
	}
	return h, mail, ledger, asked
}

// A rule that allows mail_move (all of mail's actions, or mail_move by name) lets the move through without a card:
// it is prepared and applied once, in the same call (#38350).
func TestMailMoveAllowedByRuleMovesOnce(t *testing.T) {
	for _, rule := range []connector.Rule{
		{Connector: "mail", Action: "*", Decision: connector.Allow},
		{Connector: "mail", Action: mailwire.ToolMove, Decision: connector.Allow},
	} {
		for _, mode := range []struct{ name, args, want string }{
			{"single", mailMoveArgs, `{"mailbox":"Archive","uid":8,"uid_validity":3}`},
			{"batch", mailBatchMoveArgs, `{"mailbox":"Archive","total":2,"moved":2,"missing":0,"failed":0,"partial":0,"unknown":0,"skipped":0,"results":[{"uid":7,"status":"moved","dest_uid":11,"dest_uid_validity":3},{"uid":9,"status":"moved","dest_uid":12,"dest_uid_validity":3}]}`},
		} {
			for _, assistant := range []bool{true, false} {
				t.Run(rule.Action+"/"+mode.name+"/assistant="+strconv.FormatBool(assistant), func(t *testing.T) {
					h, mail, ledger, asked := mailMoveRules(t, []connector.Rule{rule})
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					res, handled := h.CallTool(ctx, "box", "conv1", mailwire.ToolMove, json.RawMessage(mode.args), assistant)
					if !handled {
						t.Fatal("mail_move was not registered for this caller")
					}
					if res.IsError || len(res.Content) != 1 || res.Content[0].Text != mode.want {
						t.Fatalf("allowed move = %+v", res)
					}
					if n := mail.applied.Load(); n != 1 {
						t.Fatalf("allowed move applied %d times, want once", n)
					}
					if n := asked.Load(); n != 0 {
						t.Fatalf("allowed move showed %d approval cards", n)
					}
					if rows := ledger.all(); len(rows) != 0 {
						t.Fatalf("move was recorded as a send: %+v", rows)
					}
				})
			}
		}
	}
}

// A rule that denies mail_move refuses it before anything is prepared or asked.
func TestMailMoveDeniedByRuleDoesNotMove(t *testing.T) {
	for _, rule := range []connector.Rule{
		{Connector: "mail", Action: "*", Decision: connector.Deny},
		{Connector: "mail", Action: mailwire.ToolMove, Decision: connector.Deny},
	} {
		for _, raw := range []string{mailMoveArgs, mailBatchMoveArgs} {
			h, mail, _, asked := mailMoveRules(t, []connector.Rule{rule})
			res, _ := h.CallTool(context.Background(), "box", "conv1", mailwire.ToolMove, json.RawMessage(raw), true)
			if !res.IsError || res.ErrorKind != proto.ToolErrorDeclined || mail.applied.Load() != 0 || asked.Load() != 0 {
				t.Fatalf("%s denied move = %+v, moves = %d, cards = %d", rule.Action, res, mail.applied.Load(), asked.Load())
			}
		}
	}
}

// When the move cannot be prepared (the message is gone), an allowed move fails with the same error the approval
// path gives, moves nothing and asks nothing.
func TestMailMoveAllowedPrepareFailure(t *testing.T) {
	for _, raw := range []string{mailMoveMissingArgs, mailBatchMoveMissingArgs} {
		h, mail, _, asked := mailMoveRules(t, nil)
		asking, _ := h.CallTool(context.Background(), "box", "conv1", mailwire.ToolMove, json.RawMessage(raw), true)
		for _, rule := range []connector.Rule{
			{Connector: "mail", Action: "*", Decision: connector.Allow},
			{Connector: "mail", Action: mailwire.ToolMove, Decision: connector.Allow},
		} {
			h.connectors = h.newConnectors([]connector.Rule{rule})
			h.registerConnectors()
			res, _ := h.CallTool(context.Background(), "box", "conv1", mailwire.ToolMove, json.RawMessage(raw), true)
			if !res.IsError || len(res.Content) != 1 || !strings.Contains(res.Content[0].Text, errMailMoveMissing.Error()) {
				t.Fatalf("%s allowed move that cannot be prepared = %+v", rule.Action, res)
			}
			if !reflect.DeepEqual(res, asking) {
				t.Fatalf("%s allowed move failed with %+v, the approval path with %+v", rule.Action, res, asking)
			}
		}
		if mail.applied.Load() != 0 || asked.Load() != 0 {
			t.Fatalf("unpreparable move: moves = %d, cards = %d", mail.applied.Load(), asked.Load())
		}
	}
}

// Preparing in place is for the one write the gate lets through: never a second write on the same call, never after
// the approval path prepared (and spent) the move, never once the call is canceled, never for a replayed move.
func TestMailMovePreparesInPlaceOnlyOnce(t *testing.T) {
	h := newTestManager(t)
	mail := &mockMailMove{Mail: testMail(t)}
	h.mail = mail
	args := json.RawMessage(mailMoveArgs)

	fresh := context.WithValue(context.Background(), mailMoveKey{}, newMailMoveCall())
	if _, err := h.applyMail(fresh, mail, mailwire.ToolMove, args); err != nil || mail.applied.Load() != 1 {
		t.Fatalf("in-place move: err = %v, moves = %d", err, mail.applied.Load())
	}
	if _, err := h.applyMail(fresh, mail, mailwire.ToolMove, args); err == nil || mail.applied.Load() != 1 {
		t.Fatalf("second write on one call: err = %v, moves = %d", err, mail.applied.Load())
	}

	described := context.WithValue(context.Background(), mailMoveKey{}, newMailMoveCall())
	if _, _, err := describeMail(described, mail, mailwire.ToolMove, args); err != nil {
		t.Fatal(err)
	}
	if _, err := h.applyMail(described, mail, mailwire.ToolMove, args); err != nil || mail.applied.Load() != 2 {
		t.Fatalf("approved move: err = %v, moves = %d", err, mail.applied.Load())
	}
	if _, err := h.applyMail(described, mail, mailwire.ToolMove, args); err == nil || mail.applied.Load() != 2 {
		t.Fatalf("replayed approved move: err = %v, moves = %d", err, mail.applied.Load())
	}

	sealed := newMailMoveCall()
	sealed.seal()
	if _, err := h.applyMail(context.WithValue(context.Background(), mailMoveKey{}, sealed), mail, mailwire.ToolMove, args); err == nil || mail.applied.Load() != 2 {
		t.Fatalf("move after the gate asked: err = %v, moves = %d", err, mail.applied.Load())
	}
	if _, err := h.applyMail(context.WithValue(context.Background(), mailMoveKey{}, &mailMoveCall{}), mail, mailwire.ToolMove, args); err == nil || mail.applied.Load() != 2 {
		t.Fatalf("move on a zero call: err = %v, moves = %d", err, mail.applied.Load())
	}

	canceled, cancel := context.WithCancel(context.WithValue(context.Background(), mailMoveKey{}, newMailMoveCall()))
	cancel()
	if _, err := h.applyMail(canceled, mail, mailwire.ToolMove, args); err == nil || mail.applied.Load() != 2 {
		t.Fatalf("canceled move: err = %v, moves = %d", err, mail.applied.Load())
	}
}
