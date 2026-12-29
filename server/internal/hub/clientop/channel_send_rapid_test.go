package clientop_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/rpc"
)

func parseChannel(t *rapid.T, method string, params map[string]any, want string) map[string]any {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	got, args, err := clientop.ParseChannelSend(assistantwire.DeviceCall{Method: method, Params: raw})
	if want == "" {
		if !errors.Is(err, rpc.ErrNotSent) || got != "" || args != nil {
			t.Fatalf("invalid %s %s routed as %q %v: %v", method, raw, got, args, err)
		}
	} else if err != nil || got != want || !reflect.DeepEqual(args, params) {
		t.Fatalf("%s %s routed as %q %v: %v, want %q with original arguments", method, raw, got, args, err, want)
	}
	return args
}

func TestRapidChannelSendRouting(t *testing.T) {
	const once, again = assistantwire.DeviceSessionSendOnce, assistantwire.DeviceAssistantAnswerAgain
	rapid.Check(t, func(t *rapid.T) {
		id := "id-" + rapidString(t, "id", 8)
		text := rapidString(t, "text", 12)
		send := map[string]any{"session_id": "s", "client_msg_id": id, "text": text}
		parseChannel(t, once, send, "session.send")
		parseChannel(t, again, send, "")
		send["answer_again_after"] = "tail-" + text
		parseChannel(t, again, send, again)

		control := map[string]any{"session_id": "s", "retire_client_msg_id": id}
		parseChannel(t, once, control, "session.send")
		parseChannel(t, again, control, "")
		field := rapid.SampledFrom([]string{"client_msg_id", "text"}).Draw(t, "mixed")
		control[field] = rapid.SampledFrom([]string{"", id, text}).Draw(t, "value")
		parseChannel(t, once, control, "")

		bad := rapid.SampledFrom([]any{nil, "", false, 1.0}).Draw(t, "invalid id")
		parseChannel(t, once, map[string]any{"client_msg_id": bad}, "")
		parseChannel(t, once, map[string]any{"retire_client_msg_id": bad}, "")
		parseChannel(t, once, map[string]any{"client_msg_id": id, "retire_client_msg_id": bad}, "")
	})
}

type channelRow struct {
	machine, session, state string
	claim, release, echo    string
}

type retirementModel struct {
	ctx                  context.Context
	d                    *db.DB
	id, machine, session string
	oldToken             string
	cleanup, finish      func(error) error
	retry, retire        func() channelResult
	available            bool
	want                 channelRow
}

// Check compares the whole durable receipt after each transition. Only the
// opaque UUID of a successful retry is learned, once, after checking rotation.
func (m *retirementModel) Check(t *rapid.T) {
	t.Helper()
	var got channelRow
	err := m.d.QueryRow(m.ctx, `SELECT machine_id, session_id, state,
		coalesce(once_claim::text,''), coalesce(once_release::text,''), coalesce(echo::text,'')
		FROM sent_messages WHERE client_msg_id = $1`, m.id).Scan(
		&got.machine, &got.session, &got.state, &got.claim, &got.release, &got.echo)
	if m.want.state == "" && errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if err != nil {
		t.Fatalf("read receipt, want %+v: %v", m.want, err)
	}
	if m.want.claim == "fresh" {
		if got.claim == "" || got.claim == m.oldToken {
			t.Fatalf("retry failed to rotate claim: %+v", got)
		}
		m.want.claim = got.claim
	}
	if got != m.want {
		t.Fatalf("receipt %+v, want %+v", got, m.want)
	}
}

// Pause the old owner between recording refusal and deleting its row.
// Other starting states differ from a transferable refusal in one fact.
func (m *retirementModel) seed(t *rapid.T, start string) {
	if start == "missing" {
		return
	}
	finish, prior, err := clientop.BeginChannelSend(m.ctx, m.d, m.id, m.machine, m.session)
	if err != nil || finish == nil || prior != nil {
		t.Fatalf("initial claim: %s %v", prior, err)
	}
	if start == "released" {
		m.cleanup = finish
	}
	if err := m.d.QueryRow(m.ctx, `SELECT once_claim::text FROM sent_messages WHERE client_msg_id = $1`, m.id).Scan(&m.oldToken); err != nil {
		t.Fatal(err)
	}
	row := channelRow{machine: m.machine, session: m.session, state: "sending", claim: m.oldToken, release: m.oldToken}
	switch start {
	case "active":
		row.release = ""
	case "legacy":
		row.claim, row.release = "", ""
	case "unbound":
		row.claim = ""
	case "mismatch":
		row.release = fmt.Sprintf("00000000-0000-0000-0000-%012x", rapid.Uint32().Draw(t, "stale token"))
	case "echo":
		row.echo = "{}"
	case "unknown", "later", "delivered":
		row.state = start
	}
	err = m.d.Transaction(m.ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(m.ctx, `UPDATE sent_messages SET state = $2,
			once_claim = nullif($3,'')::uuid, once_release = nullif($4,'')::uuid,
			echo = nullif($5,'')::jsonb WHERE client_msg_id = $1`, m.id, row.state, row.claim, row.release, row.echo)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	m.want = row
}

type channelResult struct {
	finish func(error) error
	raw    json.RawMessage
	err    error
}

func (m *retirementModel) calls(t *rapid.T, machine, session string) (retry, retire func() channelResult) {
	const once = assistantwire.DeviceSessionSendOnce
	send := parseChannel(t, once, map[string]any{
		"session_id": session, "client_msg_id": m.id, "text": rapidString(t, "body", 8),
	}, "session.send")
	control := parseChannel(t, once, map[string]any{
		"session_id": session, "retire_client_msg_id": m.id,
	}, "session.send")
	retry = func() channelResult {
		finish, raw, err := clientop.BeginChannelSend(m.ctx, m.d, send["client_msg_id"].(string), machine, send["session_id"].(string))
		return channelResult{finish, raw, err}
	}
	retire = func() channelResult {
		raw, err := clientop.RetireChannelSend(m.ctx, m.d, control["retire_client_msg_id"].(string), machine, control["session_id"].(string))
		return channelResult{nil, raw, err}
	}
	return retry, retire
}

func (r channelResult) expect(t *rapid.T, dispatch bool, reply, code string) {
	t.Helper()
	var failure *rpc.Error
	ok := r.err == nil
	if code != "" {
		ok = errors.As(r.err, &failure) && failure.Code == code
	}
	if !ok || (r.finish != nil) != dispatch || string(r.raw) != reply {
		t.Fatalf("dispatch=%v reply=%s err=%v, want dispatch=%v reply=%s code=%q", r.finish != nil, r.raw, r.err, dispatch, reply, code)
	}
}

func (m *retirementModel) WrongTarget(t *rapid.T) {
	machine, session := m.machine, m.session
	if rapid.Bool().Draw(t, "wrong machine") {
		machine += "-other"
	} else {
		session += "-other"
	}
	retry, retire := m.calls(t, machine, session)
	if r := retire(); !errors.Is(r.err, clientop.ErrSendTarget) || r.raw != nil {
		t.Fatalf("wrong target retired: %s %v", r.raw, r.err)
	}
	m.Check(t)
	retry().expect(t, false, "", "client_msg_id_reused")
	m.Check(t)
}

func (m *retirementModel) LateCleanup(t *rapid.T) {
	if m.cleanup == nil {
		t.Skip()
	}
	if err := m.cleanup(rpc.ErrNotSent); err != nil {
		t.Fatal(err)
	}
	m.Check(t)
	err := m.d.Transaction(m.ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(m.ctx, `DELETE FROM sent_messages WHERE client_msg_id = $1 AND machine_id = $2
			AND session_id = $3 AND once_claim = $4 AND state = 'sending' AND once_release = once_claim AND echo IS NULL`,
			m.id, m.machine, m.session, m.oldToken)
		if err == nil && tag.RowsAffected() != 0 {
			return fmt.Errorf("late cleanup affected %d rows", tag.RowsAffected())
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	m.Check(t)
}

// The reference machine consumes at most one right to replace a row.
// Only a missing key or a proven refusal starts with that right.
func (m *retirementModel) observeRetry(t *rapid.T, r channelResult) {
	switch {
	case m.available:
		r.expect(t, true, "", "")
		m.available = false
		m.finish = r.finish
		m.want = channelRow{machine: m.machine, session: m.session, state: "sending", claim: "fresh"}
	case m.want.machine == "":
		r.expect(t, false, "", "client_msg_id_reused")
	case m.want.state == "delivered":
		r.expect(t, false, `{"sent_before":true}`, "")
	default:
		r.expect(t, false, "", assistantwire.CodeChannelSendInDoubt)
	}
}

func (m *retirementModel) observeRetirement(t *rapid.T, r channelResult) {
	if m.available {
		m.available = false
		address, _ := json.Marshal([]string{m.machine, m.session})
		m.want = channelRow{session: string(address), state: "sending"}
	}
	switch {
	case m.want.machine == "":
		r.expect(t, false, `{"retired":true}`, "")
	case m.want.state == "delivered":
		r.expect(t, false, `{"sent_before":true}`, "")
	default:
		r.expect(t, false, `{"retired":false}`, "")
	}
}

func (m *retirementModel) Retry(t *rapid.T) {
	m.observeRetry(t, m.retry())
}

func (m *retirementModel) Retire(t *rapid.T) {
	m.observeRetirement(t, m.retire())
}

func (m *retirementModel) Settle(t *rapid.T) {
	if m.finish == nil {
		t.Skip()
	}
	var outcome error
	m.want.state = "delivered"
	if rapid.Bool().Draw(t, "lost reply") {
		outcome = rpc.ErrDropped
		m.want.state = "unknown"
	}
	if err := m.finish(outcome); err != nil {
		t.Fatal(err)
	}
	m.finish = nil
}

func (m *retirementModel) compete(t *rapid.T) {
	switch rapid.SampledFrom([]string{"retry", "retire", "parallel"}).Draw(t, "first") {
	case "retry":
		m.Retry(t)
		m.Check(t)
		m.Retire(t)
	case "retire":
		m.Retire(t)
		m.Check(t)
		m.Retry(t)
	case "parallel":
		// Both replies and the final row must fit the same serial order.
		done := make(chan channelResult, 1)
		go func() { done <- m.retry() }()
		fenced, sent := m.retire(), <-done
		if sent.finish != nil {
			m.observeRetry(t, sent)
			m.observeRetirement(t, fenced)
		} else {
			m.observeRetirement(t, fenced)
			m.observeRetry(t, sent)
		}
	}
	m.Check(t)
}

func TestRapidChannelRetirement(t *testing.T) {
	if os.Getenv(dbtest.Env) == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	url, drop, err := dbtest.Own(ctx, os.Getenv(dbtest.Env))
	if err != nil {
		t.Fatal(err)
	}
	defer drop()
	d, err := db.Open(ctx, url, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var seq int
	rapid.Check(t, func(t *rapid.T) {
		seq++
		m := retirementModel{
			ctx: ctx, d: d, id: fmt.Sprintf("send-%d-%s", seq, rapidString(t, "key", 6)),
			machine: "box-" + rapidString(t, "machine", 6),
			session: "lead-\"" + rapidString(t, "session", 6),
		}
		start := rapid.SampledFrom([]string{
			"released", "missing", "active", "mismatch", "legacy", "unbound", "echo", "delivered", "later", "unknown",
		}).Draw(t, "start")
		m.available = start == "missing" || start == "released"
		m.seed(t, start)
		m.Check(t)
		if start != "missing" {
			m.WrongTarget(t)
		}
		m.retry, m.retire = m.calls(t, m.machine, m.session)
		m.compete(t)
		if start == "released" {
			m.LateCleanup(t)
		}
		m.Retire(t)
		m.Check(t)
		m.Retry(t)
		m.Check(t)
		t.Repeat(rapid.StateMachineActions(&m))
	})
}
