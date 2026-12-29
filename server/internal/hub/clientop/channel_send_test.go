package clientop

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestChannelOutcomeOnlyExplicitRefusalCanRelease(t *testing.T) {
	unknown := &rpc.Error{Code: "echo_unconfirmed", Data: json.RawMessage(`{"delivered":"unknown"}`)}
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"ack", nil, db.SendStateDelivered},
		{"offline", &rpc.Error{Code: "machine_offline"}, ""},
		{"busy", &rpc.Error{Code: "busy"}, ""},
		{"busy_in_flight", &rpc.Error{Code: "busy", Data: json.RawMessage(`{"delivered":"yes"}`)}, db.SendStateUnknown},
		{"not_sent", rpc.NotSent(context.DeadlineExceeded), ""},
		{"not_written", rpc.ErrNotWritten, ""},
		{"refused", &rpc.Error{Code: "not_delivered", Data: json.RawMessage(`{"delivered":"none"}`)}, ""},
		{"dialog", &rpc.Error{Code: "dialog_open"}, ""},
		{"node_restarting_bare", &rpc.Error{Code: nodeproto.CodeRestarting, Message: nodeproto.CodeRestarting}, ""},
		{"node_restarting_none", &rpc.Error{Code: nodeproto.CodeRestarting, Data: json.RawMessage(`{"delivered":"none"}`)}, ""},
		{"node_restarting_unknown", &rpc.Error{Code: nodeproto.CodeRestarting, Data: json.RawMessage(`{"delivered":"unknown"}`)}, db.SendStateUnknown},
		{"node_restarting_yes", &rpc.Error{Code: nodeproto.CodeRestarting, Data: json.RawMessage(`{"delivered":"yes"}`)}, db.SendStateUnknown},
		{"node_restarting_ok", &rpc.Error{Code: nodeproto.CodeRestarting, Data: json.RawMessage(`{"ok":true}`)}, db.SendStateUnknown},
		{"node_restarting_queued", &rpc.Error{Code: nodeproto.CodeRestarting, Data: json.RawMessage(`{"queued":true}`)}, db.SendStateUnknown},
		{"node_restarting_dropped", errors.Join(&rpc.Error{Code: nodeproto.CodeRestarting}, rpc.ErrDropped), db.SendStateUnknown},
		{"limit_inbound_not_dispatched", rpc.NotSent(&rpc.Error{Code: rpc.CodeLimitExceeded, Data: json.RawMessage(`{"delivered":"none","not_dispatched":true}`)}), ""},
		{"limit_oversized_reply", &rpc.Error{Code: rpc.CodeLimitExceeded, Message: "rpc: outgoing reply is too large"}, db.SendStateUnknown},
		{"connection", errors.New("connection ended"), db.SendStateUnknown},
		{"deadline", context.DeadlineExceeded, db.SendStateUnknown},
		{"dropped", rpc.NotSent(rpc.ErrDropped), db.SendStateUnknown},
		{"lost_reply", unknown, db.SendStateUnknown},
		{"ambiguous", rpc.NotSent(unknown), db.SendStateUnknown},
		{"no_evidence", &rpc.Error{Code: "echo_unconfirmed"}, db.SendStateUnknown},
		{"bad_receipt", &rpc.Error{Data: json.RawMessage(`{"delivered":false}`)}, db.SendStateUnknown},
		{"accepted", &rpc.Error{Data: json.RawMessage(`{"delivered":"later"}`)}, db.SendStateUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := channelOutcome(tc.err); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestChannelRetirement(t *testing.T) {
	ctx := t.Context()
	raw := json.RawMessage(`{"session_id":"lead","retire_client_msg_id":"old"}`)
	method, params, err := ParseChannelSend(assistantwire.DeviceCall{Method: assistantwire.DeviceSessionSendOnce, Params: raw})
	if err != nil || method != "session.send" || params["retire_client_msg_id"] != "old" || params["client_msg_id"] != nil {
		t.Fatalf("retirement parsed as dispatch: %v %v", params, err)
	}
	for _, params := range []string{`{"client_msg_id":"new","retire_client_msg_id":"old"}`, `{"retire_client_msg_id":"old","text":"send"}`, `{}`} {
		if _, _, err := ParseChannelSend(assistantwire.DeviceCall{Method: assistantwire.DeviceSessionSendOnce, Params: json.RawMessage(params)}); err == nil {
			t.Fatal("invalid retirement accepted")
		}
	}
	if os.Getenv(dbtest.Env) == "" {
		t.Skip(dbtest.Env + " not set")
	}
	url, drop, err := dbtest.Own(ctx, os.Getenv(dbtest.Env))
	if err != nil {
		t.Fatal(err)
	}
	defer drop()
	open := func() *db.DB {
		d, err := db.Open(ctx, url, db.HubSet)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	d := open()
	retire := func(id, want string) {
		t.Helper()
		out, err := RetireChannelSend(ctx, d, id, "box", "lead")
		if err != nil || string(out) != want {
			t.Fatalf("%s: %s %v", id, out, err)
		}
	}
	retire("old", `{"retired":true}`)
	d.Close()
	d = open()
	defer d.Close()
	retire("old", `{"retired":true}`)
	if finish, _, err := BeginChannelSend(ctx, d, "old", "box", "lead"); finish != nil || err == nil {
		t.Fatal("retired request regained dispatch")
	}
	if _, err := RetireChannelSend(ctx, d, "old", "box", "other"); !errors.Is(err, ErrSendTarget) {
		t.Fatal("retirement crossed targets")
	}
	for _, id := range []string{"sent", "dropped", "busy"} {
		finish, _, err := BeginChannelSend(ctx, d, id, "box", "lead")
		if err != nil || finish == nil {
			t.Fatalf("first claim: %v", err)
		}
		retire(id, `{"retired":false}`)
		outcome := map[string]error{"dropped": rpc.ErrDropped, "busy": &rpc.Error{Code: "busy"}}[id]
		if err := finish(outcome); err != nil {
			t.Fatal(err)
		}
	}
	retire("sent", `{"sent_before":true}`)
	retire("dropped", `{"retired":false}`)
	retire("busy", `{"retired":true}`)
}

func TestRetireReleasedClaim(t *testing.T) {
	if os.Getenv(dbtest.Env) == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	url, drop, err := dbtest.Own(ctx, os.Getenv(dbtest.Env))
	if err != nil {
		t.Fatal(err)
	}
	defer drop()
	first, err := db.Open(ctx, url, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	// Stop after the busy refusal commits and before the owner's DELETE.
	for _, id := range []string{"released", "race", "echo", "other-token"} {
		if claim, err := first.ClaimChannelSend(ctx, id, "box", "lead"); err != nil || claim == nil {
			t.Fatalf("claim %s: %v", id, err)
		}
	}
	var token string
	if err := first.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE sent_messages SET once_release = CASE WHEN client_msg_id = 'other-token'
			THEN gen_random_uuid() ELSE once_claim END, echo = CASE WHEN client_msg_id = 'echo' THEN '{}'::jsonb END`); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT once_claim::text FROM sent_messages WHERE client_msg_id = 'released'`).Scan(&token)
	}); err != nil {
		t.Fatal(err)
	}
	first.Close()
	d, err := db.Open(ctx, url, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	retire := func(id string) bool {
		t.Helper()
		raw, err := RetireChannelSend(ctx, d, id, "box", "lead")
		if err != nil || string(raw) != `{"retired":true}` && string(raw) != `{"retired":false}` {
			t.Fatalf("retire %s: %s %v", id, raw, err)
		}
		return string(raw) == `{"retired":true}`
	}
	if _, err := RetireChannelSend(ctx, d, "released", "box", "wrong"); !errors.Is(err, ErrSendTarget) {
		t.Fatal("wrong target consumed release")
	}
	if retire("echo") || retire("other-token") {
		t.Fatal("retirement without conclusive refusal")
	}
	if !retire("released") || !retire("released") {
		t.Fatal("durable refusal stuck after restart")
	}
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM sent_messages WHERE client_msg_id = 'released' AND machine_id = 'box'
			AND session_id = 'lead' AND once_claim = $1 AND state = 'sending' AND once_release = once_claim AND echo IS NULL`, token)
		if tag.RowsAffected() != 0 {
			t.Fatal("late cleanup deleted tombstone")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if settle, _, err := BeginChannelSend(ctx, d, "released", "box", "lead"); settle != nil || err == nil {
		t.Fatal("retired send regained dispatch")
	}
	start, claimed := make(chan struct{}), make(chan bool, 1)
	go func() {
		<-start
		claim, err := d.ClaimChannelSend(ctx, "race", "box", "lead")
		if err != nil {
			t.Error(err)
		}
		claimed <- claim != nil
	}()
	close(start)
	retired := retire("race")
	if retired == <-claimed || retire("race") != retired {
		t.Fatal("retry and retirement must have exactly one durable winner")
	}
}
