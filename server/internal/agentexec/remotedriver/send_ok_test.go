package remotedriver

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestSendOmitsOKFieldSucceeds pins the ARK P2 fix: a successful
// session.send reply that omits ok (for example {"queued":true}) must be
// accepted; only an explicit ok:false is MessageSendFailed. This matches the
// node reference handling in runtimes_calls.go and protocol.md.
func TestSendOmitsOKFieldSucceeds(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		want    proto.MessageSendStatus
	}{
		{name: "okless queued object", payload: `{"queued":true}`, want: proto.MessageSendProcessing},
		{name: "okless bare success", payload: `{}`, want: proto.MessageSendDelivered},
		{name: "explicit ok true", payload: `{"ok":true}`, want: proto.MessageSendDelivered},
		{name: "explicit ok true queued", payload: `{"ok":true,"queued":true}`, want: proto.MessageSendProcessing},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn := newFakeConn()
			conn.handler = func(_ context.Context, _ string, _ any, out any) error {
				return json.Unmarshal([]byte(tc.payload), out)
			}
			d := New(conn, allCaps())
			status, err := d.Send(context.Background(), testBinding(), agentexec.Delivery{Text: "go"})
			if err != nil {
				t.Fatalf("Send: %v", err)
			}
			if status != tc.want {
				t.Fatalf("status = %q, want %q", status, tc.want)
			}
		})
	}
}

// TestSendExplicitOKFalseFails keeps the rejection path strict.
func TestSendExplicitOKFalseFails(t *testing.T) {
	conn := newFakeConn()
	conn.handler = func(_ context.Context, _ string, _ any, out any) error {
		return json.Unmarshal([]byte(`{"ok":false,"error":"busy"}`), out)
	}
	d := New(conn, allCaps())
	status, err := d.Send(context.Background(), testBinding(), agentexec.Delivery{Text: "go"})
	if err == nil {
		t.Fatal("explicit ok:false must return an error")
	}
	if status != proto.MessageSendFailed {
		t.Fatalf("status = %q, want %q", status, proto.MessageSendFailed)
	}
}
